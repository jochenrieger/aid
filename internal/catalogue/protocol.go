package catalogue

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

type FleetSource struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}
type Request struct {
	Schema        string       `json:"schema"`
	WorkspaceRoot string       `json:"workspaceRoot"`
	ExtraRoots    []string     `json:"extraRoots,omitempty"`
	ExplicitPaths []string     `json:"explicitPaths,omitempty"`
	Fleet         any          `json:"fleet"`
	FleetSource   *FleetSource `json:"fleetSource"`
	Previous      Object       `json:"previous"`
}

const maxExtraRoots = 16
const maxExplicitPaths = 512

func (r Request) allRoots() []string {
	roots := make([]string, 0, 1+len(r.ExtraRoots))
	if r.WorkspaceRoot != "" {
		roots = append(roots, r.WorkspaceRoot)
	}
	roots = append(roots, r.ExtraRoots...)
	return roots
}

func withinAny(roots []string, p string) bool {
	for _, root := range roots {
		if within(root, p) {
			return true
		}
	}
	return false
}

func owningRoot(roots []string, p string) string {
	for _, root := range roots {
		if within(root, p) {
			return root
		}
	}
	return ""
}

var generationRE = regexp.MustCompile(`\A[0-9a-f]{32}\z`)
var digestRE = regexp.MustCompile(`\A[0-9a-f]{64}\z`)

// DecodeRequest bounds the wire before decoding and rejects trailing JSON.
func DecodeRequest(input io.Reader) (Request, error) {
	var r Request
	b, err := io.ReadAll(io.LimitReader(input, StateLimit+1024*1024+1))
	if err != nil || len(b) > StateLimit+1024*1024 || !utf8.Valid(b) {
		return r, errors.New("request refused")
	}
	var raw map[string]json.RawMessage
	d := json.NewDecoder(bytes.NewReader(b))
	if err = d.Decode(&raw); err != nil || raw == nil {
		return r, errors.New("request refused")
	}
	var rest any
	if d.Decode(&rest) != io.EOF {
		return r, errors.New("request refused")
	}
	required := []string{"schema", "workspaceRoot", "fleet", "fleetSource", "previous"}
	allowed := map[string]bool{"schema": true, "workspaceRoot": true, "extraRoots": true, "explicitPaths": true, "fleet": true, "fleetSource": true, "previous": true}
	for _, k := range required {
		if _, ok := raw[k]; !ok {
			return r, errors.New("request refused")
		}
	}
	for k := range raw {
		if !allowed[k] {
			return r, errors.New("request refused")
		}
	}
	if len(raw["previous"]) > StateLimit || len(b)-len(raw["previous"]) > 1024*1024 {
		return r, errors.New("request refused")
	}
	delete(raw, "previous")
	remaining, _ := json.Marshal(raw)
	if len(remaining) > 1024*1024 {
		return r, errors.New("request refused")
	}
	d = json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	d.DisallowUnknownFields()
	if err = d.Decode(&r); err != nil {
		return r, errors.New("request refused")
	}
	return r, nil
}
func snapshotRoots(p Object, fallbackRoot string) []string {
	roots := []string{fallbackRoot}
	if extra, ok := p["roots"].([]any); ok && len(extra) > 0 {
		seen := map[string]bool{fallbackRoot: true}
		for _, v := range extra {
			if s, ok := v.(string); ok && s != "" && filepath.IsAbs(s) && filepath.Clean(s) == s && !seen[s] {
				seen[s] = true
				roots = append(roots, s)
			}
		}
	}
	return roots
}
func validPrevious(p Object, roots []string) bool {
	if p == nil {
		return true
	}
	if len(roots) == 0 {
		return false
	}
	root := roots[0]
	if p["schema"] != SnapshotSchema || p["root"] != root || !generationRE.MatchString(str(p["generation"])) || safeSize(p) > StateLimit {
		return false
	}
	// Validate the previous snapshot strictly against the roots recorded inside
	// that snapshot so a newly added parent root cannot reinterpret or authorize
	// cached paths from an unrelated root.
	prevRoots := snapshotRoots(p, root)
	if _, err := time.Parse(time.RFC3339, str(p["collected_at"])); err != nil {
		return false
	}
	rows, ok := p["records"].([]any)
	if !ok || len(rows) > 8192 {
		return false
	}
	cache, ok := p["_cache"].(map[string]any)
	if !ok || len(cache) > 4096 {
		return false
	}
	if _, ok := p["coverage"].(map[string]any); !ok {
		return false
	}
	for path, c := range cache {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path || !withinAny(prevRoots, path) {
			return false
		}
		m, ok := c.(map[string]any)
		if !ok {
			return false
		}
		if _, ok = m["identity"].(map[string]any); !ok {
			return false
		}
		s, ok := m["sources"].(map[string]any)
		if !ok {
			return false
		}
		if _, ok = m["available"].(bool); !ok {
			return false
		}
		for _, key := range []string{"manifest", "tools", "status"} {
			v, ok := s[key].(map[string]any)
			if !ok {
				return false
			}
			if _, ok = v["errors"].([]any); !ok {
				return false
			}
			for _, msg := range arr(v["errors"]) {
				if s, ok := msg.(string); !ok || len([]rune(s)) > 240 {
					return false
				}
			}
			if value, ok := v["value"]; ok {
				if _, ok = value.(map[string]any); !ok {
					return false
				}
			}
		}
	}
	for _, v := range rows {
		r, ok := v.(map[string]any)
		if !ok || r["kind"] != "project" && r["kind"] != "tool" {
			return false
		}
		for _, key := range []string{"id", "record_key", "name", "work_context"} {
			if _, ok := r[key].(string); !ok {
				return false
			}
		}
		for _, key := range []string{"declared", "observed", "provenance"} {
			if _, ok := r[key].(map[string]any); !ok {
				return false
			}
		}
		if !withinAny(prevRoots, str(obj(r["provenance"])["project_path"])) {
			return false
		}
	}
	return previousDetails(p, root, prevRoots)
}
func (e *Engine) validRequest(ctx context.Context, r Request) bool {
	if r.Schema != RequestSchema || !utf8.ValidString(r.WorkspaceRoot) || !filepath.IsAbs(r.WorkspaceRoot) || filepath.Clean(r.WorkspaceRoot) != r.WorkspaceRoot || safeSize(r.Previous) > StateLimit {
		return false
	}
	if len(r.ExtraRoots) > maxExtraRoots || len(r.ExplicitPaths) > maxExplicitPaths {
		return false
	}
	roots := r.allRoots()
	for i, rt := range r.ExtraRoots {
		if !utf8.ValidString(rt) || !filepath.IsAbs(rt) || filepath.Clean(rt) != rt || rt == "/" {
			return false
		}
		for j, other := range roots {
			if j == i+1 {
				continue
			}
			if within(other, rt) || within(rt, other) {
				return false
			}
		}
	}
	seenExplicit := map[string]bool{}
	for _, p := range r.ExplicitPaths {
		if !utf8.ValidString(p) || !filepath.IsAbs(p) || filepath.Clean(p) != p || seenExplicit[p] || !withinAny(roots, p) {
			return false
		}
		seenExplicit[p] = true
	}
	if r.Fleet == nil {
		if r.FleetSource != nil {
			return false
		}
	} else {
		if _, ok := r.Fleet.(map[string]any); !ok {
			return false
		}
		if r.FleetSource == nil || r.FleetSource.Path != filepath.Join(r.WorkspaceRoot, "fleet.yml") || !digestRE.MatchString(r.FleetSource.SHA256) {
			return false
		}
	}
	rest := r
	rest.Previous = nil
	if safeSize(rest) > 1024*1024 {
		return false
	}
	if !validPrevious(r.Previous, roots) {
		return false
	}
	if r.Previous != nil && safeSize(e.directory(r.Previous)) > 4*1024*1024 {
		return false
	}
	if ctx.Err() == nil {
		for _, rt := range roots {
			resolved, err := e.resolve(ctx, rt)
			if err != nil || resolved != rt {
				return false
			}
		}
	}
	return true
}
func (e *Engine) Collect(ctx context.Context, r Request) (result Result, err error) {
	validated := false
	defer func() {
		if recovered := recover(); recovered != nil {
			code := "collection-failed"
			if f, ok := recovered.(collectionFailure); ok {
				code = string(f)
			}
			var previous Object
			if validated {
				previous = r.Previous
			}
			result, err = e.failure(ctx, code, previous)
		}
	}()
	if !e.validRequest(ctx, r) {
		return e.failure(ctx, "request-invalid", nil)
	}
	validated = true
	e.check(ctx)
	snapshot := e.build(ctx, r, e.stamp())
	directory := e.directory(snapshot)
	e.check(ctx)
	if safeSize(snapshot) > StateLimit || safeSize(directory) > 4*1024*1024 {
		fail("cache-budget")
	}
	result = Result{Schema: ResultSchema, Snapshot: snapshot, Directory: directory}
	if safeSize(result) > 40*1024*1024 {
		fail("cache-budget")
	}
	return result, nil
}
func Collect(ctx context.Context, r Request) (Result, error) {
	e, err := New(Options{})
	if err != nil {
		return Result{Schema: ResultSchema, Failure: &Failure{"validator-unavailable", messages["validator-unavailable"]}}, &StatusError{1, "validator-unavailable"}
	}
	return e.Collect(ctx, r)
}

// Revision is supplied by the owner's reproducible build command, never inferred
// from Git or another application at runtime.
var Revision = "development"

func Capabilities() Object {
	return Object{"schema": "cag.catalogue-capabilities/1", "binary": "aid-catalogue", "revision": Revision, "protocols": []any{RequestSchema, ResultSchema}, "snapshotSchema": SnapshotSchema, "directorySchema": DirectorySchema, "harness": "0.11.0", "commands": vals("capabilities", "collect"), "platforms": vals("darwin/arm64", "darwin/amd64")}
}

// Serve is the fixed native protocol. It writes only bounded result JSON.
func Serve(ctx context.Context, args []string, input io.Reader, output io.Writer) int {
	if len(args) == 1 && args[0] == "capabilities" {
		if json.NewEncoder(output).Encode(Capabilities()) != nil {
			return 1
		}
		return 0
	}
	var result Result
	var err error
	if len(args) != 1 || args[0] != "collect" {
		result = Result{Schema: ResultSchema, Failure: &Failure{"request-invalid", messages["request-invalid"]}}
		err = &StatusError{2, "request-invalid"}
	} else {
		var r Request
		r, err = DecodeRequest(input)
		if err != nil {
			result = Result{Schema: ResultSchema, Failure: &Failure{"request-invalid", messages["request-invalid"]}}
			err = &StatusError{2, "request-invalid"}
		} else {
			result, err = Collect(ctx, r)
		}
	}
	if json.NewEncoder(output).Encode(result) != nil {
		return 1
	}
	return ExitCode(err)
}

// CaptureFailure applies the same safe last-good result contract to a bounded
// adapter capture failure. It does not read or resolve fleetSource evidence.
func (e *Engine) CaptureFailure(ctx context.Context, root string, previous Object, code string) (result Result, err error) {
	validated := false
	defer func() {
		if recovered := recover(); recovered != nil {
			failureCode := "collection-failed"
			if f, ok := recovered.(collectionFailure); ok {
				failureCode = string(f)
			}
			var retained Object
			if validated {
				retained = previous
			}
			result, err = e.failure(ctx, failureCode, retained)
		}
	}()
	if code != "fleet-source-malformed" && code != "fleet-source-unavailable" && code != "collection-failed" {
		return e.failure(ctx, "request-invalid", nil)
	}
	request := Request{Schema: RequestSchema, WorkspaceRoot: root, Previous: previous}
	if !e.validRequest(ctx, request) {
		return e.failure(ctx, "request-invalid", nil)
	}
	validated = true
	e.check(ctx)
	return e.failure(ctx, code, previous)
}

func nullableText(v any) bool {
	if v == nil {
		return true
	}
	_, ok := v.(string)
	return ok
}
func boundedStrings(v any, max int) bool {
	a, ok := v.([]any)
	if !ok || len(a) > max {
		return false
	}
	for _, item := range a {
		s, ok := item.(string)
		if !ok || len([]rune(s)) > 240 {
			return false
		}
	}
	return true
}
func validTimestamp(v any) bool {
	if v == nil {
		return true
	}
	s, ok := v.(string)
	if !ok {
		return false
	}
	_, err := time.Parse(time.RFC3339, s)
	return err == nil
}
func validFingerprint(v any) bool {
	if v == nil {
		return true
	}
	m, ok := v.(map[string]any)
	if !ok || !digestRE.MatchString(str(m["sha256"])) {
		return false
	}
	return signedInteger(m["mtime_ns"]) && nonnegativeInteger(m["size"])
}
func nonnegativeInteger(v any) bool {
	if v == nil {
		return false
	}
	switch x := v.(type) {
	case int:
		return x >= 0
	case int64:
		return x >= 0
	case float64:
		return x >= 0 && x == float64(int64(x))
	case json.Number:
		i, err := x.Int64()
		return err == nil && i >= 0
	}
	return false
}
func sourceProvenanceValid(m Object) bool {
	if !nullableText(m["path"]) || !nullableText(m["branch"]) || !nullableText(m["revision"]) || !validTimestamp(m["metadata_at"]) || !validTimestamp(m["checked_at"]) {
		return false
	}
	if m["sha256"] != nil && !digestRE.MatchString(str(m["sha256"])) {
		return false
	}
	if m["mtime_ns"] != nil && !signedInteger(m["mtime_ns"]) {
		return false
	}
	return validFingerprint(m["attempt"])
}
func previousDetails(p Object, root string, allowedRoots []string) bool {
	for _, v := range obj(p["coverage"]) {
		if !nonnegativeInteger(v) {
			return false
		}
	}
	fleet, ok := p["fleet"].(map[string]any)
	if !ok || !nonnegativeInteger(fleet["exclusions"]) {
		return false
	}
	if fleet["path"] != nil && fleet["path"] != filepath.Join(root, "fleet.yml") {
		return false
	}
	if fleet["sha256"] != nil && !digestRE.MatchString(str(fleet["sha256"])) {
		return false
	}
	for path, raw := range obj(p["_cache"]) {
		c := obj(raw)
		if !validTimestamp(c["discovered_at"]) {
			return false
		}
		identity := obj(c["identity"])
		if _, ok := identity["git"].(bool); !ok {
			return false
		}
		for _, key := range []string{"canonical_path", "common_dir", "branch", "revision"} {
			if !nullableText(identity[key]) {
				return false
			}
		}
		if err, ok := identity["errors"]; ok && !boundedStrings(err, 12) {
			return false
		}
		for _, key := range []string{"manifest", "tools", "status"} {
			s := obj(obj(c["sources"])[key])
			relative := map[string]string{"manifest": "PROJECT.yml", "tools": "TOOLS.yml", "status": "docs/STATUS.md"}[key]
			if s["path"] != filepath.Join(path, relative) || !sourceProvenanceValid(s) {
				return false
			}
			if _, ok := s["stale"].(bool); !ok {
				return false
			}
			if !boundedStrings(s["errors"], 12) {
				return false
			}
			if s["sha256"] != nil {
				if _, ok := s["value"].(map[string]any); !ok {
					return false
				}
			}
		}
	}
	contexts := map[string]bool{"personal": true, "customer": true, "agency_internal": true, "mixed": true, "unknown": true}
	statuses := map[string]bool{"active": true, "parked": true, "to-review": true, "retired": true, "not-involved": true}
	for _, raw := range arr(p["records"]) {
		r := obj(raw)
		kind := str(r["kind"])
		id := str(r["id"])
		if !strings.HasPrefix(id, kind+":") || !contexts[str(r["work_context"])] || r["status"] != nil && !statuses[str(r["status"])] {
			return false
		}
		if kind == "project" && r["owner_id"] != nil || kind == "tool" && (!strings.HasPrefix(str(r["owner_id"]), "project:")) {
			return false
		}
		pr := obj(r["provenance"])
		path := str(pr["project_path"])
		owner := owningRoot(allowedRoots, path)
		if owner == "" {
			return false
		}
		relative, err := filepath.Rel(owner, path)
		expectedKeyRel := relative
		if owner != root {
			expectedKeyRel = "/" + digest([]byte(owner))[:8] + "/" + relative
		}
		if err != nil || pr["relative_path"] != relative || r["record_key"] != id+"@"+expectedKeyRel {
			return false
		}
		if !validTimestamp(pr["discovered_at"]) || !validTimestamp(pr["metadata_at"]) || !nullableText(pr["source_revision"]) || !nullableText(pr["source_branch"]) {
			return false
		}
		if _, ok := pr["stale"].(bool); !ok {
			return false
		}
		if _, ok := pr["provisional_id"].(bool); !ok {
			return false
		}
		if pr["validation"] != "valid" && pr["validation"] != "invalid" && pr["validation"] != "incomplete" {
			return false
		}
		if !boundedStrings(pr["errors"], 12) || !boundedStrings(pr["warnings"], 100) {
			return false
		}
		sources, ok := pr["sources"].([]any)
		if !ok || len(sources) < 1 || len(sources) > 2 {
			return false
		}
		for _, s := range sources {
			m, ok := s.(map[string]any)
			if !ok || !sourceProvenanceValid(m) {
				return false
			}
		}
		o := obj(r["observed"])
		for _, k := range []string{"available", "git", "capabilities_verified"} {
			if _, ok := o[k].(bool); !ok {
				return false
			}
		}
		if !nullableText(o["branch"]) || !nullableText(o["revision"]) || !boundedStrings(o["status_errors"], 12) {
			return false
		}
		if _, ok := o["pulse"].(map[string]any); !ok {
			return false
		}
		if _, ok := o["checkouts"].([]any); !ok {
			return false
		}
		for _, c := range arr(o["checkouts"]) {
			m, ok := c.(map[string]any)
			if !ok || !withinAny(allowedRoots, str(m["path"])) || !nullableText(m["branch"]) || !nullableText(m["revision"]) {
				return false
			}
			if _, ok := m["available"].(bool); !ok {
				return false
			}
		}
	}
	return true
}

func signedInteger(v any) bool {
	switch x := v.(type) {
	case int, int64:
		return true
	case float64:
		return x == float64(int64(x))
	case json.Number:
		_, err := x.Int64()
		return err == nil
	}
	return false
}
