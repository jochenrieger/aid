package artifactscan

import (
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

//go:embed report.html
var reportTemplate string

const jsonFileLimit = 64 << 20

var publishSizeLimit = jsonFileLimit

const placeholder = "__AGENT_ARTIFACTS_DATA__"

func exists(p string) bool { _, e := os.Lstat(p); return e == nil || !os.IsNotExist(e) }
func rejectSymlink(p string) error {
	i, e := os.Lstat(p)
	if e == nil && i.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("Refusing symlink output: %s", p)
	}
	if e != nil && !os.IsNotExist(e) {
		return e
	}
	return nil
}
func readJSON(ctx context.Context, p, schema string) (object, error) {
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	if e := rejectSymlink(p); e != nil {
		return nil, fmt.Errorf("Refusing symlink state/config file: %s", p)
	}
	f, e := openPrivate(p)
	if e != nil {
		return nil, fmt.Errorf("Cannot read valid JSON from %s: %w", p, e)
	}
	defer f.Close()
	i, e := f.Stat()
	if e != nil {
		return nil, e
	}
	if i.Size() > jsonFileLimit {
		return nil, fmt.Errorf("JSON size limit exceeded in %s", p)
	}
	var b bytes.Buffer
	bounded := io.LimitReader(f, jsonFileLimit+1)
	buf := make([]byte, 32768)
	for {
		if e = ctx.Err(); e != nil {
			return nil, e
		}
		n, err := bounded.Read(buf)
		b.Write(buf[:n])
		if err != nil {
			if err != io.EOF {
				return nil, fmt.Errorf("Cannot read valid JSON from %s: %w", p, err)
			}
			break
		}
	}
	if b.Len() > jsonFileLimit {
		return nil, fmt.Errorf("JSON size limit exceeded in %s", p)
	}
	v, e := decodeJSON(ctx, b.Bytes())
	if e != nil {
		return nil, fmt.Errorf("Cannot read valid JSON from %s: %w", p, e)
	}
	m, ok := v.(object)
	if !ok || (schema != "" && text(m["schema"]) != schema) {
		return nil, fmt.Errorf("Invalid schema in %s; expected %s", p, schema)
	}
	return m, nil
}
func atomicWrite(ctx context.Context, p string, b []byte, fault func(string, string) error) error {
	check := func(step string) error {
		if e := ctx.Err(); e != nil {
			return e
		}
		if fault != nil {
			if e := fault(step, p); e != nil {
				return e
			}
		}
		return ctx.Err()
	}
	if e := check("before-open"); e != nil {
		return e
	}
	if e := rejectSymlink(p); e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(p), "."+filepath.Base(p)+"-")
	if e != nil {
		return e
	}
	temporary := f.Name()
	defer os.Remove(temporary)
	defer f.Close()
	for len(b) > 0 {
		if e = check("write"); e != nil {
			return e
		}
		n := len(b)
		if n > 32768 {
			n = 32768
		}
		w, e := f.Write(b[:n])
		if e != nil {
			return e
		}
		if w != n {
			return io.ErrShortWrite
		}
		b = b[n:]
	}
	if e = check("sync"); e != nil {
		return e
	}
	if e = f.Sync(); e != nil {
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	if e = check("rename"); e != nil {
		return e
	}
	if e = rejectSymlink(p); e != nil {
		return e
	}
	if e = os.Rename(temporary, p); e != nil {
		return e
	}
	syncParent := func() error {
		if fault != nil {
			if e := fault("sync-directory", p); e != nil {
				return e
			}
		}
		dir, e := openDirectory(filepath.Dir(p))
		if e != nil {
			return e
		}
		defer dir.Close()
		return dir.Sync()
	}
	if e = syncParent(); e != nil {
		return fmt.Errorf("%s was replaced but its directory sync failed: %w", filepath.Base(p), errors.Join(errReplacedAfterRename, e))
	}
	if e = check("after-rename"); e != nil {
		return fmt.Errorf("%s was replaced before failure: %w", filepath.Base(p), errors.Join(errReplacedAfterRename, e))
	}
	return nil
}
func validBoundedStateString(s string) bool {
	return utf8.ValidString(s) && len(s) <= maxStateStringBytes && !strings.ContainsRune(s, 0)
}

// validBoundedPathString accepts bounded WTF-8 path strings produced by
// fsDecode (valid UTF-8 plus U+DC80..U+DCFF filesystem surrogate escapes, with
// no NUL and byte length <= maxStateStringBytes).
func validBoundedPathString(s string) bool {
	if len(s) > maxStateStringBytes {
		return false
	}
	if _, err := fsEncode(s); err != nil {
		return false
	}
	for len(s) > 0 {
		r, n := cpAt(s)
		if (r == utf8.RuneError && n == 1) || r == 0 {
			return false
		}
		s = s[n:]
	}
	return true
}
func validateAssessment(v any, requireSchema bool) (object, error) {
	return validateAssessmentMode(v, requireSchema, false)
}
func validateAssessmentMode(v any, requireSchema, isV1 bool) (object, error) {
	m, ok := v.(object)
	if !ok || (requireSchema && text(m["schema"]) != assessmentSchema) {
		return nil, fmt.Errorf("Assessment file requires schema %s", assessmentSchema)
	}
	for _, k := range assessmentKeys {
		s, ok := m[k].(string)
		if !ok || pyBlank(s) {
			return nil, fmt.Errorf("Assessment needs nonempty purpose, value, recreation, basis, evidence_kind and source")
		}
		if !isV1 && !validBoundedStateString(s) {
			return nil, fmt.Errorf("Assessment field %s exceeds %d UTF-8 bytes or contains invalid characters", k, maxStateStringBytes)
		}
	}
	if !recreations[text(m["recreation"])] || !evidence[text(m["evidence_kind"])] {
		return nil, fmt.Errorf("Invalid assessment recreation or evidence_kind")
	}
	if text(m["recreation"]) == "verified-deterministic" && (text(m["evidence_kind"]) == "no-evidence" || text(m["evidence_kind"]) == "filename-inference") {
		return nil, fmt.Errorf("Verified deterministic recreation requires evidence beyond filenames")
	}
	result := object{}
	for _, k := range assessmentKeys {
		result[k] = m[k]
	}
	if !isV1 {
		if sl, exists := m["suggested_lifespan"]; exists && sl != nil {
			s, ok := sl.(string)
			if !ok || !assessmentLifespans[s] {
				return nil, fmt.Errorf("Invalid assessment suggested_lifespan")
			}
			result["suggested_lifespan"] = s
		}
		if st, exists := m["suggested_ttl"]; exists && st != nil {
			s, ok := st.(string)
			if !ok || len(s) > maxDurationSpecBytes {
				return nil, fmt.Errorf("Invalid assessment suggested_ttl")
			}
			if _, err := parseDurationSpec(s); err != nil {
				return nil, fmt.Errorf("Invalid assessment suggested_ttl: %w", err)
			}
			result["suggested_ttl"] = s
		}
	}
	return result, nil
}
func isString(v any) bool  { _, ok := v.(string); return ok }
func isInteger(v any) bool { _, ok := integer(v); return ok }
func validTimestamp(v any) bool {
	s, ok := v.(string)
	if !ok || s == "" || len(s) > 128 {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, s)
	return err == nil
}
func validateDecisionBranch(v any) (object, error) {
	m, ok := v.(object)
	if !ok {
		return nil, fmt.Errorf("Malformed decision branch")
	}
	repo, rok := m["repo"].(string)
	branchName, nok := m["branch_name"].(string)
	headOID, hok := m["head_oid"].(string)
	if !rok || !nok || !hok || pyBlank(repo) || asciiBlank(branchName) || hasASCIIEdgeSpace(branchName) {
		return nil, fmt.Errorf("Malformed decision branch fields")
	}
	if !validBoundedPathString(repo) || !validBoundedStateString(branchName) || !validBoundedStateString(headOID) {
		return nil, fmt.Errorf("Decision branch field exceeds %d UTF-8 bytes or contains invalid characters", maxStateStringBytes)
	}
	return object{"repo": repo, "branch_name": branchName, "head_oid": headOID}, nil
}
func validateDecisionsObject(ctx context.Context, v object, source string) (object, error) {
	schema := text(v["schema"])
	if schema != decisionSchema && schema != decisionSchemaV1 {
		return nil, fmt.Errorf("Invalid schema in %s; expected %s or %s", source, decisionSchema, decisionSchemaV1)
	}
	isV1 := schema == decisionSchemaV1
	records, ok := v["records"].(object)
	if !ok {
		return nil, fmt.Errorf("Malformed decisions records")
	}
	for _, id := range sortedKeys(records) {
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		record, ok := records[id].(object)
		if !ok || !isString(record["digest"]) {
			return nil, fmt.Errorf("Malformed decision record")
		}
		if stale, ok := record["stale"]; ok {
			if _, ok = stale.(bool); !ok {
				return nil, fmt.Errorf("Malformed stale decision flag")
			}
		}
		if !isV1 {
			if !validBoundedStateString(text(record["digest"])) {
				return nil, fmt.Errorf("Decision record.digest exceeds %d UTF-8 bytes or contains invalid characters", maxStateStringBytes)
			}
			if p, exists := record["path"]; exists && p != nil {
				if !isString(p) || !validBoundedPathString(text(p)) {
					return nil, fmt.Errorf("Decision record.path exceeds %d UTF-8 bytes or contains invalid characters", maxStateStringBytes)
				}
			}
			if proj, exists := record["project"]; exists && proj != nil {
				if !isString(proj) || !validBoundedPathString(text(proj)) {
					return nil, fmt.Errorf("Decision record.project exceeds %d UTF-8 bytes or contains invalid characters", maxStateStringBytes)
				}
			}
			if sr, exists := record["stale_reason"]; exists && sr != nil && (!isString(sr) || !staleReasons[text(sr)]) {
				return nil, fmt.Errorf("Malformed stale_reason")
			}
			if mc, exists := record["member_count"]; exists && mc != nil {
				n, ok := integer(mc)
				if !ok || n.Sign() < 0 {
					return nil, fmt.Errorf("Malformed record member_count")
				}
			}
			if pv, exists := record["provenance"]; exists && pv != nil {
				if _, err := validateProvenanceObject(pv); err != nil {
					return nil, err
				}
			}
			if purged, exists := record["purged"]; exists && purged != nil {
				pm, ok := purged.(object)
				if !ok {
					return nil, fmt.Errorf("Malformed record purged metadata")
				}
				batchID, bok := pm["batch_id"].(string)
				sink, sok := pm["sink"].(string)
				dests, dok := pm["destinations"].([]any)
				if !bok || pyBlank(batchID) || !validBoundedStateString(batchID) ||
					!validTimestamp(pm["timestamp"]) ||
					!sok || (sink != "trash" && sink != "quarantine") ||
					!dok || len(dests) == 0 || len(dests) > 100000 {
					return nil, fmt.Errorf("Malformed record purged metadata")
				}
				for _, dv := range dests {
					ds, ok := dv.(string)
					if !ok || pyBlank(ds) || !validBoundedPathString(ds) {
						return nil, fmt.Errorf("Malformed record purged destination")
					}
				}
			}
			if partial, exists := record["partial_purge"]; exists && partial != nil {
				pm, ok := partial.(object)
				if !ok {
					return nil, fmt.Errorf("Malformed record partial_purge metadata")
				}
				batchID, bok := pm["batch_id"].(string)
				sink, sok := pm["sink"].(string)
				if !bok || pyBlank(batchID) || !validBoundedStateString(batchID) ||
					!validTimestamp(pm["timestamp"]) ||
					!sok || (sink != "trash" && sink != "quarantine") {
					return nil, fmt.Errorf("Malformed record partial_purge metadata")
				}
			}
		}
		if a := record["assessment"]; a != nil {
			if _, e := validateAssessmentMode(a, false, isV1); e != nil {
				return nil, e
			}
			assessment := obj(a)
			if !isString(assessment["digest"]) || !isString(assessment["date"]) {
				return nil, fmt.Errorf("Malformed saved assessment")
			}
			if !isV1 {
				if !validBoundedStateString(text(assessment["digest"])) || !validBoundedStateString(text(assessment["date"])) {
					return nil, fmt.Errorf("Saved assessment field exceeds %d UTF-8 bytes or contains invalid characters", maxStateStringBytes)
				}
			}
			if assessment["digest"] != record["digest"] {
				return nil, fmt.Errorf("Assessment and record digests disagree")
			}
		}
		if d := record["decision"]; d != nil {
			if err := validateSavedDecision(d, record, isV1); err != nil {
				return nil, err
			}
		}
	}
	return v, nil
}

// validateSavedDecision checks one saved decision object against its record.
func validateSavedDecision(d any, record object, isV1 bool) error {
	decision, ok := d.(object)
	if !ok || !choices[text(decision["choice"])] || !isString(decision["reason"]) || !isString(decision["date"]) || !isString(decision["digest"]) {
		return fmt.Errorf("Malformed saved decision")
	}
	if decision["digest"] != record["digest"] {
		return fmt.Errorf("Decision and record digests disagree")
	}
	if isV1 {
		return nil
	}
	if !validBoundedStateString(text(decision["reason"])) {
		return fmt.Errorf("Saved decision.reason exceeds %d UTF-8 bytes or contains invalid characters", maxStateStringBytes)
	}
	if !validBoundedStateString(text(decision["date"])) {
		return fmt.Errorf("Saved decision.date exceeds %d UTF-8 bytes or contains invalid characters", maxStateStringBytes)
	}
	if !validBoundedStateString(text(decision["digest"])) {
		return fmt.Errorf("Saved decision.digest exceeds %d UTF-8 bytes or contains invalid characters", maxStateStringBytes)
	}
	if exp, exists := decision["expires_at"]; exists && exp != nil && !validTimestamp(exp) {
		return fmt.Errorf("Malformed saved decision expires_at")
	}
	if rev, exists := decision["revisit_at"]; exists && rev != nil && !validTimestamp(rev) {
		return fmt.Errorf("Malformed saved decision revisit_at")
	}
	if br, exists := decision["branch"]; exists && br != nil {
		if _, err := validateDecisionBranch(br); err != nil {
			return err
		}
	}
	return nil
}
func readDecisions(ctx context.Context, p string) (object, error) {
	if !exists(p) {
		return object{"schema": decisionSchema, "records": object{}}, nil
	}
	v, e := readJSON(ctx, p, "")
	if e != nil {
		return nil, e
	}
	return validateDecisionsObject(ctx, v, p)
}
func readDecisionsAnchored(ctx context.Context, anchor *dirAnchor, uid uint32) (object, []byte, bool, error) {
	raw, _, err := anchor.readFileChecked(ctx, "decisions.json", uid, jsonFileLimit, true)
	if err != nil {
		if os.IsNotExist(err) {
			return object{"schema": decisionSchema, "records": object{}}, nil, false, nil
		}
		return nil, nil, false, fmt.Errorf("Cannot read valid JSON from decisions.json: %w", err)
	}
	decoded, err := decodeJSON(ctx, raw)
	if err != nil {
		return nil, nil, false, fmt.Errorf("Cannot read valid JSON from decisions.json: %w", err)
	}
	v, ok := decoded.(object)
	if !ok {
		return nil, nil, false, fmt.Errorf("Invalid schema in decisions.json; expected %s or %s", decisionSchema, decisionSchemaV1)
	}
	validated, err := validateDecisionsObject(ctx, v, "decisions.json")
	if err != nil {
		return nil, nil, false, err
	}
	return validated, raw, true, nil
}
func readInventory(ctx context.Context, p string) (object, error) {
	v, e := readJSON(ctx, p, "")
	if e != nil {
		return nil, e
	}
	schema := text(v["schema"])
	if schema != inventorySchema && schema != inventorySchemaV1 {
		return nil, fmt.Errorf("Invalid schema in %s; expected %s or %s", p, inventorySchema, inventorySchemaV1)
	}
	return validateInventory(ctx, v)
}
func readInventoryAnchored(ctx context.Context, anchor *dirAnchor, uid uint32) (object, os.FileInfo, bool, error) {
	raw, info, err := anchor.readFileChecked(ctx, "inventory.json", uid, jsonFileLimit, true)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, false, nil
		}
		return nil, nil, false, fmt.Errorf("Cannot read valid JSON from inventory.json: %w", err)
	}
	decoded, err := decodeJSON(ctx, raw)
	if err != nil {
		return nil, nil, false, fmt.Errorf("Cannot read valid JSON from inventory.json: %w", err)
	}
	v, ok := decoded.(object)
	if !ok {
		return nil, nil, false, fmt.Errorf("Invalid schema in inventory.json; expected %s or %s", inventorySchema, inventorySchemaV1)
	}
	schema := text(v["schema"])
	if schema != inventorySchema && schema != inventorySchemaV1 {
		return nil, nil, false, fmt.Errorf("Invalid schema in inventory.json; expected %s or %s", inventorySchema, inventorySchemaV1)
	}
	validated, err := validateInventory(ctx, v)
	if err != nil {
		return nil, nil, false, err
	}
	return validated, info, true, nil
}
func checkAnchoredStateSymlinks(anchor *dirAnchor) error {
	for _, name := range []string{"inventory.json", "decisions.json", "decisions.previous.json", "report.html", "purge-log.jsonl", "purge-log.jsonl.1"} {
		m, err := anchor.lstatChild(name)
		if err == nil && m.Mode&os.ModeSymlink != 0 {
			return fmt.Errorf("Refusing symlink output: %s", name)
		}
		if err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func validateSignals(v any) error {
	m, ok := v.(object)
	if !ok {
		return fmt.Errorf("Malformed inventory bundle signals")
	}
	if !signalCategories[text(m["category"])] || !signalGitSummaries[text(m["git_summary"])] || !signalLifespans[text(m["suggested_lifespan"])] {
		return fmt.Errorf("Malformed inventory bundle signal values")
	}
	age, ok := integer(m["age_days"])
	if !ok || age.Sign() < 0 {
		return fmt.Errorf("Malformed inventory bundle signal age_days")
	}
	reasons, ok := m["suggestion_reasons"].([]any)
	if !ok || len(reasons) > 32 {
		return fmt.Errorf("Malformed inventory bundle suggestion_reasons")
	}
	for _, r := range reasons {
		if !isString(r) {
			return fmt.Errorf("Malformed inventory bundle suggestion_reasons")
		}
	}
	return nil
}

func validateInventory(ctx context.Context, v object) (object, error) {
	var e error
	bundles, ok := v["bundles"].([]any)
	if !ok || obj(v["scan"]) == nil || obj(v["totals"]) == nil {
		return nil, fmt.Errorf("Malformed inventory")
	}
	if ps, exists := obj(v["scan"])["project_scans"]; exists && ps != nil {
		psm, ok := ps.(object)
		if !ok {
			return nil, fmt.Errorf("Malformed inventory project_scans")
		}
		for _, k := range sortedKeys(psm) {
			if !isString(psm[k]) {
				return nil, fmt.Errorf("Malformed inventory project_scans")
			}
		}
	}
	ids := map[string]bool{}
	for _, b := range bundles {
		if e = ctx.Err(); e != nil {
			return nil, e
		}
		m, ok := b.(object)
		valid := ok
		for _, k := range []string{"id", "path", "kind", "metadata_digest", "review_state"} {
			valid = valid && isString(m[k])
		}
		for _, k := range []string{"files", "bytes"} {
			valid = valid && isInteger(m[k])
		}
		for _, k := range []string{"types", "git"} {
			valid = valid && obj(m[k]) != nil
		}
		for _, k := range []string{"complete", "protected"} {
			_, ok := m[k].(bool)
			valid = valid && ok
		}
		for _, k := range []string{"protection_reasons", "members"} {
			_, ok := m[k].([]any)
			valid = valid && ok
		}
		id := text(m["id"])
		if !valid || ids[id] {
			return nil, fmt.Errorf("Malformed inventory bundle")
		}
		ids[id] = true
		if !bundleKinds[text(m["kind"])] || !set("new changed decided protected")[text(m["review_state"])] {
			return nil, fmt.Errorf("Malformed inventory kind or review state")
		}
		if ls, exists := m["lifecycle_state"]; exists && ls != nil {
			if !lifecycleStates[text(ls)] {
				return nil, fmt.Errorf("Malformed inventory lifecycle_state")
			}
		}
		if sr, exists := m["stale_reason"]; exists && sr != nil {
			if !staleReasons[text(sr)] {
				return nil, fmt.Errorf("Malformed inventory stale_reason")
			}
		}
		if sig, exists := m["signals"]; exists && sig != nil {
			if err := validateSignals(sig); err != nil {
				return nil, err
			}
		}
		if pv, exists := m["provenance"]; exists && pv != nil {
			if _, err := validateProvenanceObject(pv); err != nil {
				return nil, err
			}
		}
		if bs, exists := m["branch_status"]; exists && bs != nil {
			if !isString(bs) || !branchStatuses[text(bs)] {
				return nil, fmt.Errorf("Malformed inventory branch_status")
			}
		}
		if br, exists := m["branch_status_reason"]; exists && br != nil {
			if !isString(br) || !validBoundedProvenanceText(text(br), maxPurposeBytes, false) {
				return nil, fmt.Errorf("Malformed inventory branch_status_reason")
			}
		}
		for _, k := range gitKinds {
			n, ok := integer(obj(m["git"])[k])
			if !ok || n.Sign() < 0 {
				return nil, fmt.Errorf("Malformed inventory Git classification")
			}
		}
		for _, v := range arr(m["members"]) {
			if e = ctx.Err(); e != nil {
				return nil, e
			}
			member, ok := v.(object)
			valid := ok
			for _, k := range []string{"path", "relative_path", "type"} {
				valid = valid && isString(member[k])
			}
			for _, k := range []string{"dev", "ino", "size", "mtime_ns"} {
				valid = valid && isInteger(member[k])
			}
			if !valid {
				return nil, fmt.Errorf("Malformed inventory member metadata")
			}
		}
		truncated := false
		if raw, exists := m["members_truncated"]; exists {
			if truncated, ok = raw.(bool); !ok {
				return nil, fmt.Errorf("Malformed inventory bundle")
			}
		}
		n, _ := integer(m["files"])
		size, _ := integer(m["bytes"])
		stored := int64(len(arr(m["members"])))
		if truncated {
			physical, ok := integer(m["physical_files"])
			roots, isMap := m["root_files"].(object)
			ok = ok && isMap && physical.Sign() >= 0 && physical.Cmp(n) <= 0
			for _, v := range roots {
				count, valid := integer(v)
				ok = ok && valid && count.Sign() >= 0 && count.Cmp(n) <= 0
			}
			if !ok {
				return nil, fmt.Errorf("Malformed inventory totals")
			}
		}
		if !n.IsInt64() || size.Sign() < 0 || (truncated && n.Int64() <= stored) || (!truncated && n.Int64() != stored) {
			return nil, fmt.Errorf("Malformed inventory totals")
		}
	}
	if hr, exists := v["harness_rollups"]; exists && hr != nil {
		if err := validateHarnessRollups(ctx, hr); err != nil {
			return nil, err
		}
	}
	return v, nil
}
func bundleAllowsCleanupOrTask(b object) bool {
	if flag(b["protected"]) || !flag(b["complete"]) {
		return false
	}
	git := obj(b["git"])
	if git == nil || !zero(git["unknown"]) || !zero(git["tracked"]) {
		return false
	}
	return true
}

func decisionChoiceAllowed(b object, canonicalChoice string) bool {
	if canonicalChoice == "keep" || canonicalChoice == "defer" {
		return true
	}
	return bundleAllowsCleanupOrTask(b)
}

// undoKey holds, per decisions.json record, the one decision a write replaced.
// It is read only by undo; any malformed or foreign value just means "no undo"
// so it can never block reading saved state.
const undoKey = "decision_undo"

// undoRestore returns the record's saved undo entry when it can revert the
// decision write identified by writeID: the record is current for the bundle,
// its decision still carries that write ID, and the undo entry was written by
// that same write. It returns nil otherwise.
func undoRestore(record, b object, writeID string) object {
	if writeID == "" || record == nil || flag(record["stale"]) || record["purged"] != nil || record["digest"] != b["metadata_digest"] {
		return nil
	}
	d := obj(record["decision"])
	undo, ok := record[undoKey].(object)
	if d == nil || !ok || !isString(d["write_id"]) || text(d["write_id"]) != writeID || !isString(undo["write_id"]) || text(undo["write_id"]) != writeID {
		return nil
	}
	prev, has := undo["decision"]
	if !has {
		return nil
	}
	if prev != nil {
		// A predecessor is only ever a current, non-stale decision, so any
		// stale marker means the entry is not ours.
		p, isObj := prev.(object)
		if !isObj || validateSavedDecision(prev, record, false) != nil {
			return nil
		}
		if _, has := p["stale"]; has {
			return nil
		}
		if _, has := p["stale_reason"]; has {
			return nil
		}
	}
	return undo
}

func newWriteID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "dw-" + hex.EncodeToString(b[:]), nil
}

func computeLifecycleState(b object, now time.Time) string {
	if flag(b["protected"]) {
		return "protected"
	}
	if text(b["review_state"]) == "changed" {
		return "needs_review"
	}
	d := obj(b["decision"])
	if d == nil || flag(d["stale"]) || text(d["digest"]) == "" || d["digest"] != b["metadata_digest"] {
		return "needs_review"
	}
	choice, ok := normalizeChoice(text(d["choice"]))
	if !ok {
		return "needs_review"
	}
	switch choice {
	case "keep":
		return "kept"
	case "defer":
		if rev := text(d["revisit_at"]); rev != "" {
			if rt, err := time.Parse(time.RFC3339Nano, rev); err == nil && !now.UTC().Before(rt.UTC()) {
				return "needs_review"
			}
		}
		return "deferred"
	case "preserve", "ephemeral", "task":
		if !flag(b["complete"]) {
			return "needs_review"
		}
		git := obj(b["git"])
		if git == nil || !zero(git["unknown"]) || !zero(git["tracked"]) {
			return "needs_review"
		}
		switch choice {
		case "preserve":
			return "preserve"
		case "ephemeral":
			return "purge_ready"
		case "task":
			if text(b["branch_status"]) == "merged-or-gone" {
				return "purge_ready"
			}
			if exp := text(d["expires_at"]); exp != "" {
				if et, err := time.Parse(time.RFC3339Nano, exp); err == nil {
					nowUTC := now.UTC()
					etUTC := et.UTC()
					if !nowUTC.Before(etUTC) {
						return "purge_ready"
					}
					if etUTC.Sub(nowUTC) <= 48*time.Hour {
						return "expiring_soon"
					}
				}
			}
			return "active_task"
		}
	}
	return "needs_review"
}

func relocateV1Fields(m object, keys []string) {
	present := make([]string, 0, len(keys))
	for _, key := range keys {
		if _, exists := m[key]; exists {
			present = append(present, key)
		}
	}
	if len(present) == 0 {
		return
	}
	bucketName := "v1_legacy_fields"
	if _, exists := m[bucketName]; exists {
		for n := 2; ; n++ {
			candidate := fmt.Sprintf("v1_legacy_fields_%d", n)
			if _, taken := m[candidate]; !taken {
				bucketName = candidate
				break
			}
		}
	}
	legacy := object{}
	for _, key := range present {
		legacy[key] = m[key]
		delete(m, key)
	}
	m[bucketName] = legacy
}

func migrateV1Decisions(decisions object) {
	if text(decisions["schema"]) != decisionSchemaV1 {
		return
	}
	records := obj(decisions["records"])
	for _, id := range sortedKeys(records) {
		record := obj(records[id])
		if record == nil {
			continue
		}
		// In v1, these v2 reserved keys had no lifecycle meaning. Relocate all
		// colliding keys unconditionally so v1 extensions can never activate v2
		// expiry, revisit, branch, suggestion, purged, or staleness behavior.
		relocateV1Fields(record, []string{"stale_reason", "member_count", "project", "purged", "partial_purge"})
		if a := obj(record["assessment"]); a != nil {
			relocateV1Fields(a, []string{"suggested_lifespan", "suggested_ttl", "stale_reason"})
		}
		if d := obj(record["decision"]); d != nil {
			relocateV1Fields(d, []string{"expires_at", "revisit_at", "branch", "stale_reason"})
			if canonical, ok := normalizeChoice(text(d["choice"])); ok && canonical != text(d["choice"]) {
				d["choice"] = canonical
			}
		}
	}
	decisions["schema"] = decisionSchema
}

// exactLexicalRelative reports whether candidate lies lexically at or strictly
// beneath root using exact byte-for-byte path comparison without folding case,
// trimming trailing separators, or collapsing traversal segments.
func exactLexicalRelative(root, candidate string) (string, bool) {
	if root == "" || candidate == "" {
		return "", false
	}
	if candidate == root {
		return ".", true
	}
	prefix := root
	if !strings.HasSuffix(prefix, string(filepath.Separator)) {
		prefix += string(filepath.Separator)
	}
	if !strings.HasPrefix(candidate, prefix) {
		return "", false
	}
	rel := strings.TrimPrefix(candidate, prefix)
	if rel == "" {
		return "", false
	}
	for _, seg := range strings.Split(rel, string(filepath.Separator)) {
		if seg == "" || seg == "." || seg == ".." {
			return "", false
		}
	}
	return rel, true
}

type reconcileOptions struct {
	markFullAbsent        bool
	completedScopeProject string
	scopeAnchor           *dirAnchor
	confirmedAbsent       map[string]bool
	clearBranchStatus     bool
	clearBranchStatusIDs  map[string]bool
}

func reconcile(ctx context.Context, inventory, decisions object, now time.Time) error {
	return reconcileWithOptions(ctx, inventory, decisions, now, reconcileOptions{markFullAbsent: true})
}

func reconcileExisting(ctx context.Context, inventory, decisions object, now time.Time) error {
	return reconcileWithOptions(ctx, inventory, decisions, now, reconcileOptions{})
}

func reconcileWithScope(ctx context.Context, inventory, decisions object, now time.Time, completedScopeProject string, scopeAnchor *dirAnchor, confirmedAbsent map[string]bool) error {
	return reconcileWithOptions(ctx, inventory, decisions, now, reconcileOptions{
		markFullAbsent:        completedScopeProject == "",
		completedScopeProject: completedScopeProject,
		scopeAnchor:           scopeAnchor,
		confirmedAbsent:       confirmedAbsent,
	})
}

func reconcileWithOptions(ctx context.Context, inventory, decisions object, now time.Time, opts reconcileOptions) error {
	migrateV1Decisions(decisions)
	decisions["schema"] = decisionSchema
	present := map[string]bool{}
	bundles := arr(inventory["bundles"])
	records := obj(decisions["records"])
	scanComplete := flag(obj(inventory["scan"])["complete"])
	for _, v := range bundles {
		present[text(obj(v)["id"])] = true
	}
	for id, v := range records {
		if e := ctx.Err(); e != nil {
			return e
		}
		record := obj(v)
		if !present[id] {
			if record["purged"] != nil {
				continue
			}
			absent := opts.confirmedAbsent[id]
			if !absent {
				if opts.completedScopeProject != "" {
					inScope := true
					if recProj, err := fsEncode(text(record["project"])); err == nil && recProj != "" && recProj != opts.completedScopeProject {
						inScope = false
					}
					if inScope {
						if recPath, err := fsEncode(text(record["path"])); err == nil && recPath != "" {
							if rel, ok := exactLexicalRelative(opts.completedScopeProject, recPath); ok && (rel == "." || !opts.scopeAnchor.hasNestedGitMarker(opts.completedScopeProject, rel)) {
								absent = true
							}
						}
					}
				} else if opts.markFullAbsent {
					absent = scanComplete
				}
			}
			if absent {
				record["stale"] = true
				record["stale_reason"] = "bundle-absent"
			}
		}
	}
	projectStale := func(b, record object, sr string, protected bool) {
		b["stale_reason"] = sr
		for _, k := range []string{"assessment", "decision"} {
			if m := obj(record[k]); m != nil {
				c := clone(m)
				c["stale"] = true
				c["stale_reason"] = sr
				b[k] = c
			}
		}
		if !protected {
			b["review_state"] = "changed"
		}
	}
	for _, v := range bundles {
		if e := ctx.Err(); e != nil {
			return e
		}
		b := obj(v)
		id := text(b["id"])
		b["assessment"] = nil
		b["decision"] = nil
		delete(b, "stale_reason")
		if opts.clearBranchStatus || opts.clearBranchStatusIDs[id] {
			delete(b, "branch_status")
			delete(b, "branch_status_reason")
		}
		protected := flag(b["protected"])
		tracked := !zero(obj(b["git"])["tracked"])
		complete := flag(b["complete"])
		gitUncertain := !zero(obj(b["git"])["unknown"])
		b["review_state"] = "new"
		if protected {
			b["review_state"] = "protected"
			delete(b, "branch_status")
			delete(b, "branch_status_reason")
		}
		record := obj(records[id])
		if record == nil {
			if prov := obj(b["provenance"]); prov == nil || text(prov["declared_lifespan"]) != "task" || text(prov["branch"]) == "" {
				delete(b, "branch_status")
				delete(b, "branch_status_reason")
			}
			b["lifecycle_state"] = computeLifecycleState(b, now)
			continue
		}
		decision := obj(record["decision"])
		choice := ""
		choiceOK := false
		if decision != nil {
			choice, choiceOK = normalizeChoice(text(decision["choice"]))
		}
		needsCoverage := (decision != nil && choice != "keep" && choice != "defer") || (decision == nil && record["assessment"] != nil)
		if !complete {
			// A partial observation must never permanently stale or mutate
			// the persisted decisions.json record. Project conservatively in
			// memory so a later complete scan restoring the original digest
			// recovers the saved decision cleanly.
			if flag(record["stale"]) {
				sr := text(record["stale_reason"])
				if !staleReasons[sr] {
					sr = "member-modified"
				}
				projectStale(b, record, sr, protected)
			} else if decision != nil && (!choiceOK || ((protected || tracked) && choice != "keep" && choice != "defer")) {
				projectStale(b, record, "bundle-protected", protected)
			} else if record["digest"] != b["metadata_digest"] || needsCoverage {
				projectStale(b, record, "scan-incomplete", protected)
			} else {
				b["assessment"] = record["assessment"]
				b["decision"] = record["decision"]
				if !protected && decision != nil {
					b["review_state"] = "decided"
				}
			}
			b["lifecycle_state"] = computeLifecycleState(b, now)
			continue
		}
		if _, ok := record["path"]; !ok {
			record["path"] = b["path"]
		}
		if _, ok := record["project"]; !ok && b["project"] != nil {
			record["project"] = b["project"]
		}
		if decision != nil && choiceOK && choice != text(decision["choice"]) {
			decision["choice"] = choice
		}
		invalidReason := ""
		if record["purged"] != nil {
			// A previously purged bundle reappearing (e.g. restored from Trash)
			// must require a fresh human decision rather than auto-re-entering purge_ready.
			invalidReason = "member-modified"
		}
		if invalidReason == "" && decision != nil {
			if !choiceOK || ((protected || tracked) && choice != "keep" && choice != "defer") {
				invalidReason = "bundle-protected"
			}
		}
		if invalidReason == "" && record["digest"] != b["metadata_digest"] {
			if prevCount, ok := integer(record["member_count"]); ok && prevCount.IsInt64() {
				curCount := intValue(b["files"])
				switch {
				case curCount > int(prevCount.Int64()):
					invalidReason = "members-added"
				case curCount < int(prevCount.Int64()):
					invalidReason = "members-removed"
				default:
					invalidReason = "member-modified"
				}
			} else {
				invalidReason = "member-modified"
			}
		}
		if invalidReason != "" {
			record["stale"] = true
			record["stale_reason"] = invalidReason
		}
		if flag(record["stale"]) {
			sr := text(record["stale_reason"])
			if !staleReasons[sr] {
				sr = "member-modified"
				record["stale_reason"] = sr
			}
			projectStale(b, record, sr, protected)
		} else if gitUncertain && needsCoverage {
			projectStale(b, record, "scan-incomplete", protected)
		} else {
			record["member_count"] = b["files"]
			delete(record, "stale_reason")
			b["assessment"] = record["assessment"]
			b["decision"] = record["decision"]
			if recProv := obj(record["provenance"]); recProv != nil && !protected {
				if text(recProv["source"]) == "register" || b["provenance"] == nil {
					b["provenance"] = clone(recProv)
					applyProvenanceToSignals(obj(b["signals"]), obj(b["provenance"]), protected, complete)
				}
			}
			if !protected && decision != nil {
				b["review_state"] = "decided"
			}
			if decision != nil && choice != "task" {
				delete(b, "branch_status")
				delete(b, "branch_status_reason")
			}
		}
		if flag(record["stale"]) {
			delete(b, "branch_status")
			delete(b, "branch_status_reason")
		}
		b["lifecycle_state"] = computeLifecycleState(b, now)
	}
	return ctx.Err()
}

// ValidateProjectPath verifies that projectPath is a clean absolute non-symlink
// Git repository root within a configured discover root and returns its
// canonical path.
func ValidateProjectPath(ctx context.Context, configPath, projectPath string, o Options) (string, error) {
	if err := platformAvailable(); err != nil {
		return "", fmt.Errorf("%w: %v", ErrStateUnavailable, err)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if o.Home == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("%w: %v", ErrConfigUnavailable, err)
		}
		o.Home = home
	}
	if o.UID == nil {
		uid := uint32(os.Getuid())
		o.UID = &uid
	}
	cfgPath, err := fsEncode(configPath)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrConfigUnavailable, err)
	}
	cfgPath, err = absolute(cfgPath, o.Home)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrConfigUnavailable, err)
	}
	c, err := loadConfig(ctx, cfgPath, o.Home)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrConfigUnavailable, err)
	}
	canonical, _, _, anchor, err := validateProjectPath(ctx, projectPath, c, *o.UID)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidProject, err)
	}
	anchor.Close()
	return canonical, nil
}

// ApplyDecisions validates and commits one or more bundle decisions atomically
// under the private state .lock flock using fd-anchored atomic writes.
func ApplyDecisions(ctx context.Context, req ApplyDecisionsRequest, o Options) error {
	if err := platformAvailable(); err != nil {
		return fmt.Errorf("%w: %v", ErrStateUnavailable, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(req.Decisions) == 0 || len(req.Decisions) > maxBatchItems {
		return fmt.Errorf("%w: decisions batch must contain 1..%d items", ErrInvalidDecision, maxBatchItems)
	}
	seenIDs := make(map[string]bool, len(req.Decisions))
	normalized := make([]DecisionInput, 0, len(req.Decisions))
	for _, item := range req.Decisions {
		if item.ID == "" || item.Digest == "" {
			return fmt.Errorf("%w: bundle id and digest are required", ErrInvalidDecision)
		}
		if seenIDs[item.ID] {
			return fmt.Errorf("%w: duplicate bundle id %s", ErrInvalidDecision, item.ID)
		}
		seenIDs[item.ID] = true
		if item.Choice == "undo" {
			if item.UndoOf == "" || !validBoundedStateString(item.UndoOf) || item.TTLDays != nil || item.RevisitDays != nil || item.Branch != nil || item.Reason != "" {
				return fmt.Errorf("%w: undo requires only the reverted decision date", ErrInvalidDecision)
			}
			normalized = append(normalized, item)
			continue
		}
		if item.UndoOf != "" {
			return fmt.Errorf("%w: undoOf is valid only for undo", ErrInvalidDecision)
		}
		choice, ok := normalizeChoice(item.Choice)
		if !ok {
			return fmt.Errorf("%w: invalid choice %q", ErrInvalidDecision, item.Choice)
		}
		if item.TTLDays != nil {
			if choice != "task" || *item.TTLDays < 1 || *item.TTLDays > 365 {
				return fmt.Errorf("%w: ttlDays is valid only for task decisions (1..365)", ErrInvalidDecision)
			}
		}
		if item.RevisitDays != nil {
			if choice != "defer" || *item.RevisitDays < 1 || *item.RevisitDays > 365 {
				return fmt.Errorf("%w: revisitDays is valid only for defer decisions (1..365)", ErrInvalidDecision)
			}
		}
		reason := strings.TrimSpace(item.Reason)
		if reason == "" {
			reason = defaultDecisionReason(choice)
		}
		if !utf8.ValidString(reason) || len(reason) > maxReasonBytes || strings.ContainsRune(reason, 0) {
			return fmt.Errorf("%w: reason exceeds %d UTF-8 bytes or contains invalid characters", ErrInvalidDecision, maxReasonBytes)
		}
		if item.Branch != nil {
			if choice != "task" {
				return fmt.Errorf("%w: branch is valid only for task decisions", ErrInvalidDecision)
			}
			if pyBlank(item.Branch.Repo) || asciiBlank(item.Branch.BranchName) || hasASCIIEdgeSpace(item.Branch.BranchName) ||
				!validBoundedPathString(item.Branch.Repo) || !validBoundedStateString(item.Branch.BranchName) || !validBoundedStateString(item.Branch.HeadOID) {
				return fmt.Errorf("%w: branch requires valid bounded repo, branch_name and head_oid", ErrInvalidDecision)
			}
		}
		item.Choice = choice
		item.Reason = reason
		normalized = append(normalized, item)
	}
	if o.Home == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("%w: %v", ErrStateUnavailable, err)
		}
		o.Home = home
	}
	if o.UID == nil {
		uid := uint32(os.Getuid())
		o.UID = &uid
	}
	if req.Now != nil {
		o.now = req.Now
	} else if o.now == nil {
		o.now = time.Now
	}
	if o.fs == nil {
		o.fs = systemFS{}
	}
	var c config
	if req.ConfigPath != "" {
		cfgPath, err := fsEncode(req.ConfigPath)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrConfigUnavailable, err)
		}
		cfgPath, err = absolute(cfgPath, o.Home)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrConfigUnavailable, err)
		}
		if exists(cfgPath) {
			c, err = loadConfig(ctx, cfgPath, o.Home)
			if err != nil {
				return fmt.Errorf("%w: %v", ErrConfigUnavailable, err)
			}
		}
	}
	stateArg := req.StateDir
	if stateArg == "" {
		stateArg = filepath.Join(o.Home, ".local/share/agent-artifacts")
	}
	stateRaw, err := fsEncode(stateArg)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrStateUnavailable, err)
	}
	state, err := validateState(ctx, stateRaw, o.Home, c, *o.UID)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrStateUnavailable, err)
	}
	stateAnchor, err := openAnchoredDir(state)
	if err != nil {
		if os.IsNotExist(err) {
			return ErrNoInventory
		}
		return fmt.Errorf("%w: %v", ErrStateUnavailable, err)
	}
	defer stateAnchor.Close()
	stateMeta, err := fileMetadata(stateAnchor.info)
	if err != nil || !stateMeta.Mode.IsDir() || stateMeta.UID != *o.UID || stateMeta.Mode&(os.ModePerm|os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0700 {
		return fmt.Errorf("%w: state directory must be mode 0700 owned by current user", ErrStateUnavailable)
	}
	unlock, err := stateAnchor.lockState(*o.UID)
	if err != nil {
		return err
	}
	defer unlock()
	if err := checkAnchoredStateSymlinks(stateAnchor); err != nil {
		return fmt.Errorf("%w: %v", ErrStateUnavailable, err)
	}
	inventory, invInfo, invExists, err := readInventoryAnchored(ctx, stateAnchor, *o.UID)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrStateUnavailable, err)
	}
	if !invExists {
		return ErrNoInventory
	}
	decisions, prevDecisionsRaw, hadPrevDecisions, err := readDecisionsAnchored(ctx, stateAnchor, *o.UID)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrStateUnavailable, err)
	}
	now := o.now().UTC()
	if err := reconcileExisting(ctx, inventory, decisions, now); err != nil {
		return err
	}
	byID := make(map[string]object, len(arr(inventory["bundles"])))
	for _, v := range arr(inventory["bundles"]) {
		b := obj(v)
		byID[text(b["id"])] = b
	}
	records := obj(decisions["records"])
	// Validate every item before mutating any record so a single failure writes nothing.
	for _, item := range normalized {
		b := byID[item.ID]
		if b == nil {
			return fmt.Errorf("%w: %s", ErrBundleNotFound, item.ID)
		}
		if item.Digest != text(b["metadata_digest"]) {
			return fmt.Errorf("%w: %s", ErrDigestMismatch, item.ID)
		}
		if item.Choice == "undo" {
			undo := undoRestore(obj(records[item.ID]), b, item.UndoOf)
			if undo == nil {
				return fmt.Errorf("%w: %s", ErrUndoUnavailable, item.ID)
			}
			// The restored decision must still be one the bundle allows now.
			if prev := obj(undo["decision"]); prev != nil {
				choice, ok := normalizeChoice(text(prev["choice"]))
				if !ok || !decisionChoiceAllowed(b, choice) {
					return fmt.Errorf("%w: %s", ErrDecisionNotAllowed, item.ID)
				}
			}
			continue
		}
		if !decisionChoiceAllowed(b, item.Choice) {
			return fmt.Errorf("%w: %s", ErrDecisionNotAllowed, item.ID)
		}
	}
	decisions["schema"] = decisionSchema
	for _, item := range normalized {
		b := byID[item.ID]
		record := obj(records[item.ID])
		if item.Choice == "undo" {
			undo := undoRestore(record, b, item.UndoOf)
			if prev := obj(undo["decision"]); prev != nil {
				record["decision"] = clone(prev)
			} else {
				record["decision"] = nil
			}
			delete(record, undoKey)
			continue
		}
		// The decision this write replaces, kept so one undo can restore it.
		var previous any
		if record != nil && !flag(record["stale"]) && record["purged"] == nil && record["digest"] == b["metadata_digest"] {
			if d := obj(record["decision"]); d != nil && !flag(d["stale"]) && d["digest"] == b["metadata_digest"] {
				previous = clone(d)
			}
		}
		if record == nil || flag(record["stale"]) || record["purged"] != nil || record["digest"] != b["metadata_digest"] {
			record = object{
				"path":         b["path"],
				"digest":       b["metadata_digest"],
				"member_count": b["files"],
				"stale":        false,
				"assessment":   nil,
				"decision":     nil,
			}
		} else {
			record["member_count"] = b["files"]
			delete(record, "stale_reason")
			delete(record, "purged")
			delete(record, "partial_purge")
		}
		if b["project"] != nil {
			record["project"] = b["project"]
		}
		writeID, err := newWriteID()
		if err != nil {
			return fmt.Errorf("%w: %v", ErrStateUnavailable, err)
		}
		dec := object{
			"choice":   item.Choice,
			"reason":   item.Reason,
			"date":     timestamp(now),
			"digest":   b["metadata_digest"],
			"write_id": writeID,
		}
		if item.Choice == "task" && item.TTLDays != nil {
			dec["expires_at"] = timestamp(now.Add(time.Duration(*item.TTLDays) * 24 * time.Hour))
		}
		if item.Choice == "defer" && item.RevisitDays != nil {
			dec["revisit_at"] = timestamp(now.Add(time.Duration(*item.RevisitDays) * 24 * time.Hour))
		}
		if item.Branch != nil {
			dec["branch"] = object{
				"repo":        item.Branch.Repo,
				"branch_name": item.Branch.BranchName,
				"head_oid":    item.Branch.HeadOID,
			}
		}
		record["decision"] = dec
		record[undoKey] = object{"write_id": writeID, "decision": previous}
		records[item.ID] = record
	}
	if err := reconcileWithOptions(ctx, inventory, decisions, now, reconcileOptions{
		clearBranchStatusIDs: seenIDs,
	}); err != nil {
		return err
	}
	if o.publish == nil {
		o.publish = func(ctx context.Context, p string, b []byte) error {
			return stateAnchor.atomicWriteChecked(ctx, filepath.Base(p), b, o.fault, nil)
		}
	}
	if err := publishState(ctx, state, inventory, decisions, prevDecisionsRaw, hadPrevDecisions, o); err != nil {
		var pubErr *PublicationError
		if errors.As(err, &pubErr) && pubErr.DecisionsCommitted {
			if !pubErr.InventoryCommitted {
				pubErr.SupersededInventory = invInfo
			}
			return pubErr
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return fmt.Errorf("%w: %v", ErrStateUnavailable, err)
	}
	return nil
}
func renderReport(ctx context.Context, inventory object, template string) ([]byte, error) {
	if strings.Count(template, placeholder) != 1 {
		return nil, fmt.Errorf("Missing or invalid report template")
	}
	report := clone(inventory)
	bundles := []any{}
	for _, v := range arr(inventory["bundles"]) {
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		b := clone(obj(v))
		members := arr(b["members"])
		b["members_total"] = b["files"]
		if len(members) > 20 {
			members = members[:20]
		}
		b["members"] = members
		bundles = append(bundles, b)
	}
	report["bundles"] = bundles
	b, e := encodeJSON(ctx, report, false)
	if e != nil {
		return nil, e
	}
	data := strings.NewReplacer("&", `\u0026`, "<", `\u003c`, ">", `\u003e`).Replace(string(b))
	if e = ctx.Err(); e != nil {
		return nil, e
	}
	return []byte(strings.Replace(template, placeholder, data, 1)), nil
}

// oversizedReport replaces report.html when the full page would be too large.
const oversizedReport = "<!doctype html><meta charset=\"utf-8\"><title>Artifact report</title><p>The scan results are too large for this page. Open Artifacts in AID or run <code>agent-artifacts list --all</code>.</p>\n"

// shortenMembers replaces long member lists by a sample. The bundle keeps its
// exact totals and digest, and members_truncated makes every purge refuse it.
// What setTotals needs from the full list is recorded: physical_files counts
// hard links once, root_files counts the files in each root inside the bundle.
func shortenMembers(bundles, roots []any, limit int) {
	for i, v := range bundles {
		b := obj(v)
		members := arr(b["members"])
		if len(members) <= sampleMembers || (len(members) <= limit && !flag(b["protected"])) {
			continue
		}
		b = clone(b)
		path, _ := fsEncode(text(b["path"]))
		physical, perDir, rootFiles := map[string]bool{}, map[string]int{}, object{}
		for _, m := range members {
			physical[physicalKey(obj(m))] = true
			raw, _ := fsEncode(text(obj(m)["path"]))
			perDir[filepath.Dir(raw)]++
		}
		for _, r := range roots {
			root := obj(r)
			if p, _ := fsEncode(text(root["path"])); within(p, path) {
				rootFiles[text(root["path"])] = num(filesInRoot(perDir, p, text(root["mode"])))
			}
		}
		b["physical_files"], b["root_files"] = num(len(physical)), rootFiles
		b["members"], b["members_truncated"] = members[:sampleMembers:sampleMembers], true
		bundles[i] = b
	}
}

// encodeInventory encodes the inventory in its bounded stored form. If it is
// still too large, the longest member lists go first.
func encodeInventory(ctx context.Context, inventory object) ([]byte, error) {
	stored := clone(inventory)
	bundles := slices.Clone(arr(inventory["bundles"]))
	stored["bundles"] = bundles
	for limit := maxBundleMembers; ; limit /= 2 {
		shortenMembers(bundles, arr(obj(inventory["scan"])["roots"]), limit)
		b, e := encodeJSON(ctx, stored, false)
		if e != nil || len(b) <= publishSizeLimit {
			return b, e
		}
		if limit <= sampleMembers {
			return nil, fmt.Errorf("JSON size limit exceeded in inventory.json (%d bundles need %d MiB, limit %d MiB). The earlier results are unchanged. Add exclusions or scan fewer folders in the Artifacts settings", len(bundles), (len(b)+1<<20-1)>>20, publishSizeLimit>>20)
		}
	}
}

func publishState(ctx context.Context, state string, inventory, decisions object, prevDecisionsRaw []byte, hadPrevDecisions bool, o Options) error {
	template := reportTemplate
	if o.template != nil {
		template = *o.template
	}
	if strings.Count(template, placeholder) != 1 {
		return fmt.Errorf("Missing or invalid report template")
	}
	if text(decisions["schema"]) != decisionSchema {
		return fmt.Errorf("Invalid schema in decisions.json; expected %s", decisionSchema)
	}
	if _, e := validateDecisionsObject(ctx, decisions, "decisions.json"); e != nil {
		return e
	}
	if _, e := validateInventory(ctx, inventory); e != nil {
		return e
	}
	if e := ctx.Err(); e != nil {
		return e
	}
	// Pre-encode and size-validate every output before writing any file so
	// encoding, template, or size failures leave disk state completely untouched.
	if hadPrevDecisions && len(prevDecisionsRaw) > publishSizeLimit {
		return fmt.Errorf("JSON size limit exceeded in decisions.previous.json")
	}
	decisionsBytes, e := encodeJSON(ctx, decisions, true)
	if e != nil {
		return e
	}
	if len(decisionsBytes) > publishSizeLimit {
		return fmt.Errorf("JSON size limit exceeded in decisions.json")
	}
	inventoryBytes, e := encodeInventory(ctx, inventory)
	if e != nil {
		return e
	}
	reportBytes, e := renderReport(ctx, inventory, template)
	if e != nil {
		return e
	}
	if len(reportBytes) > publishSizeLimit {
		reportBytes = []byte(oversizedReport)
	}
	if e := ctx.Err(); e != nil {
		return e
	}

	written := []string{}
	decisionsCommitted := false
	inventoryCommitted := false
	write := func(name string, b []byte) error {
		if e := ctx.Err(); e != nil {
			return &PublicationError{DecisionsCommitted: decisionsCommitted, InventoryCommitted: inventoryCommitted, Written: append([]string{}, written...), Failed: name, Err: e}
		}
		if e := o.publish(ctx, filepath.Join(state, name), b); e != nil {
			decCommitted := decisionsCommitted || (name == "decisions.json" && errors.Is(e, errReplacedAfterRename))
			invCommitted := inventoryCommitted || (name == "inventory.json" && errors.Is(e, errReplacedAfterRename))
			return &PublicationError{DecisionsCommitted: decCommitted, InventoryCommitted: invCommitted, Written: append([]string{}, written...), Failed: name, Err: e}
		}
		written = append(written, name)
		if name == "decisions.json" {
			decisionsCommitted = true
		}
		if name == "inventory.json" {
			inventoryCommitted = true
		}
		return nil
	}
	if hadPrevDecisions {
		if e = write("decisions.previous.json", prevDecisionsRaw); e != nil {
			return e
		}
	}
	if e = write("decisions.json", decisionsBytes); e != nil {
		return e
	}
	if e = write("inventory.json", inventoryBytes); e != nil {
		return e
	}
	return write("report.html", reportBytes)
}
