// Package artifacts manages AID's private artifact metadata inventory and
// bounded read-only previews of indexed non-sensitive members. It never serves
// the collector's HTML report or accepts arbitrary filesystem paths.
package artifacts

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"time"
	"unicode/utf8"
)

const InventorySchemaV1 = "agent-artifacts.inventory/v1"
const InventorySchema = "agent-artifacts.inventory/v2"
const FileLimit = 64 << 20
const ResponseLimit = (8 << 20) - (4 << 10)

var errInvalid = errors.New("inventory-invalid")

type object = map[string]any

func text(v any) bool    { s, ok := v.(string); return ok && len(s) <= 64<<10 }
func boolean(v any) bool { _, ok := v.(bool); return ok }
func integer(v any) bool {
	n, ok := v.(json.Number)
	if !ok {
		return false
	}
	_, err := strconv.ParseInt(string(n), 10, 64)
	return err == nil
}
func natural(v any) bool {
	if !integer(v) {
		return false
	}
	n, _ := v.(json.Number).Int64()
	return n >= 0
}
func unsignedNatural(v any) bool {
	n, ok := v.(json.Number)
	if !ok {
		return false
	}
	_, err := strconv.ParseUint(string(n), 10, 64)
	return err == nil
}

// indexedMember holds the private server-side lookup metadata retained for
// bounded read-only previews. It is never emitted in HTTP inventory responses.
type indexedMember struct {
	bundlePath         string
	bundleKind         string
	path               string
	relativePath       string
	fileType           string
	dev                uint64
	ino                uint64
	size               int64
	mtimeNS            int64
	bundleProtected    bool
	nonPreviewablePath bool
}

type bundleMemberMeta struct {
	path           string
	kind           string
	metadataDigest string
}

// rawJSONStringHasLoneSurrogate reports whether a raw JSON string literal
// contains an unpaired UTF-16 surrogate escape (\uD800..\uDFFF) or is not a
// valid JSON string literal. Checking raw bytes before encoding/json decoding
// prevents silent replacement of lone surrogates with U+FFFD.
func rawJSONStringHasLoneSurrogate(raw json.RawMessage) bool {
	b := bytes.TrimSpace(raw)
	if len(b) < 2 || b[0] != '"' || b[len(b)-1] != '"' {
		return true
	}
	parseHex4 := func(s []byte) (uint16, bool) {
		if len(s) < 4 {
			return 0, false
		}
		v, err := strconv.ParseUint(string(s[:4]), 16, 16)
		if err != nil {
			return 0, false
		}
		return uint16(v), true
	}
	for i := 1; i < len(b)-1; i++ {
		if b[i] != '\\' {
			continue
		}
		i++
		if i >= len(b)-1 {
			return true
		}
		if b[i] != 'u' {
			continue
		}
		r, ok := parseHex4(b[i+1 : len(b)-1])
		if !ok {
			return true
		}
		i += 4
		if r >= 0xd800 && r <= 0xdbff {
			if i+6 < len(b)-1 && b[i+1] == '\\' && b[i+2] == 'u' {
				low, ok := parseHex4(b[i+3 : len(b)-1])
				if ok && low >= 0xdc00 && low <= 0xdfff {
					i += 6
					continue
				}
			}
			return true
		}
		if r >= 0xdc00 && r <= 0xdfff {
			return true
		}
	}
	return false
}

// rawInventorySurrogateFlags inspects raw JSON bundle and member path literals
// using case-sensitive map decoding so lone surrogate escapes are detected
// before encoding/json converts them to U+FFFD.
func rawInventorySurrogateFlags(data []byte) ([][]bool, bool) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		return nil, false
	}
	var rawBundles []json.RawMessage
	if err := json.Unmarshal(top["bundles"], &rawBundles); err != nil {
		return nil, false
	}
	flags := make([][]bool, len(rawBundles))
	for bi, rb := range rawBundles {
		var bMap map[string]json.RawMessage
		if err := json.Unmarshal(rb, &bMap); err != nil {
			return nil, false
		}
		bundleBad := rawJSONStringHasLoneSurrogate(bMap["path"])
		var rawMembers []json.RawMessage
		if err := json.Unmarshal(bMap["members"], &rawMembers); err != nil {
			return nil, false
		}
		mFlags := make([]bool, len(rawMembers))
		for mi, rm := range rawMembers {
			if bundleBad {
				mFlags[mi] = true
				continue
			}
			var mMap map[string]json.RawMessage
			if err := json.Unmarshal(rm, &mMap); err != nil {
				return nil, false
			}
			if rawJSONStringHasLoneSurrogate(mMap["path"]) || rawJSONStringHasLoneSurrogate(mMap["relative_path"]) {
				mFlags[mi] = true
			}
		}
		flags[bi] = mFlags
	}
	return flags, true
}

func nullableText(v any) bool { return v == nil || text(v) }
func oneOf(v any, choices ...string) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	for _, c := range choices {
		if s == c {
			return true
		}
	}
	return false
}
func stringsList(v any) bool {
	a, ok := v.([]any)
	if !ok || len(a) > 100000 {
		return false
	}
	for _, s := range a {
		if !text(s) {
			return false
		}
	}
	return true
}

// project validates required metadata and emits only known metadata fields.
// Unknown properties (including any embedded contents) never reach HTTP.
func project(v any, required map[string]func(any) bool, optional map[string]func(any) bool) (object, bool) {
	o, ok := v.(map[string]any)
	if !ok {
		return nil, false
	}
	out := object{}
	for key, valid := range required {
		value, exists := o[key]
		if !exists || !valid(value) {
			return nil, false
		}
		out[key] = value
	}
	for key, valid := range optional {
		if value, exists := o[key]; exists {
			if !valid(value) {
				return nil, false
			}
			out[key] = value
		}
	}
	return out, true
}

func timestampText(v any) bool {
	s, ok := v.(string)
	if !ok || s == "" || len(s) > 128 {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, s)
	return err == nil
}

func staleReasonText(v any) bool {
	return oneOf(v, "members-added", "members-removed", "member-modified", "bundle-absent", "scan-incomplete", "bundle-protected")
}

func lifecycleStateText(v any) bool {
	return oneOf(v, "needs_review", "purge_ready", "expiring_soon", "active_task", "kept", "preserve", "deferred", "protected")
}

func branchStatusText(v any) bool {
	return oneOf(v, "open", "merged-or-gone", "unknown")
}

func boundedReasonText(v any) bool {
	s, ok := v.(string)
	return ok && len(s) <= 512 && utf8.ValidString(s)
}

func ttlHoursInt(v any) bool {
	if !natural(v) {
		return false
	}
	n, _ := v.(json.Number).Int64()
	return n >= 1 && n <= 8760
}

func lowerHexOIDText(v any) bool {
	s, ok := v.(string)
	if !ok || (len(s) != 40 && len(s) != 64) {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func provenanceObject(v any) (object, bool) {
	p, ok := project(v,
		map[string]func(any) bool{
			"source":            func(x any) bool { return oneOf(x, "agent-tmp-layout", "manifest", "register") },
			"declared_lifespan": func(x any) bool { return oneOf(x, "ephemeral", "task", "keep") },
		},
		map[string]func(any) bool{
			"purpose":           boundedReasonText,
			"branch":            func(x any) bool { s, ok := x.(string); return ok && len(s) > 0 && len(s) <= 256 && utf8.ValidString(s) },
			"head_oid":          lowerHexOIDText,
			"default_ttl_hours": ttlHoursInt,
			"ttl_hours":         ttlHoursInt,
		},
	)
	if !ok {
		return nil, false
	}
	return p, true
}

func projectAgeBucket(v any) (object, bool) {
	return project(v, map[string]func(any) bool{"files": natural, "bytes": natural}, nil)
}

func projectHarnessRollups(v any) ([]any, bool) {
	rawList, ok := v.([]any)
	if !ok || len(rawList) > 200 {
		return nil, false
	}
	ids := map[string]bool{}
	out := make([]any, 0, len(rawList))
	for _, item := range rawList {
		r, valid := project(item,
			map[string]func(any) bool{
				"id":        text,
				"harness":   text,
				"bucket":    text,
				"path":      text,
				"protected": func(x any) bool { b, ok := x.(bool); return ok && b },
				"files":     natural,
				"bytes":     natural,
				"complete":  boolean,
				"warnings": func(x any) bool {
					a, ok := x.([]any)
					return ok && len(a) <= 100 && stringsList(x)
				},
			},
			nil,
		)
		if !valid {
			return nil, false
		}
		id := r["id"].(string)
		if id == "" || ids[id] {
			return nil, false
		}
		ids[id] = true
		rawMap := item.(map[string]any)
		rawAges, ok := rawMap["age_buckets"].(map[string]any)
		if !ok {
			return nil, false
		}
		ages := object{}
		for _, k := range []string{"under_7d", "days_7_30", "over_30d"} {
			ab, ok := projectAgeBucket(rawAges[k])
			if !ok {
				return nil, false
			}
			ages[k] = ab
		}
		r["age_buckets"] = ages
		rawTop, ok := rawMap["top_dirs"].([]any)
		if !ok || len(rawTop) > 10 {
			return nil, false
		}
		topDirs := make([]any, 0, len(rawTop))
		for _, tdv := range rawTop {
			td, ok := project(tdv,
				map[string]func(any) bool{"name": text, "path": text, "files": natural, "bytes": natural},
				map[string]func(any) bool{"worktree_status": func(x any) bool { return oneOf(x, "registered", "orphaned", "unknown") }},
			)
			if !ok {
				return nil, false
			}
			topDirs = append(topDirs, td)
		}
		r["top_dirs"] = topDirs
		if rawWT, exists := rawMap["worktrees"]; exists && rawWT != nil {
			wt, ok := project(rawWT, map[string]func(any) bool{
				"registered":     natural,
				"orphaned":       natural,
				"unknown":        natural,
				"orphaned_bytes": natural,
			}, nil)
			if !ok {
				return nil, false
			}
			r["worktrees"] = wt
		}
		out = append(out, r)
	}
	return out, true
}

func branchObject(v any) (object, bool) {
	b, ok := project(v, map[string]func(any) bool{"repo": text, "branch_name": text, "head_oid": text}, nil)
	if !ok || b["repo"].(string) == "" || b["branch_name"].(string) == "" {
		return nil, false
	}
	return b, true
}

func review(v any, assessment bool) (any, bool) {
	if v == nil {
		return nil, true
	}
	required := map[string]func(any) bool{"date": text, "digest": text}
	optional := map[string]func(any) bool{"stale": boolean, "stale_reason": staleReasonText}
	if assessment {
		for _, k := range []string{"purpose", "value", "recreation", "basis", "evidence_kind", "source"} {
			required[k] = text
		}
		optional["suggested_lifespan"] = func(x any) bool {
			return oneOf(x, "ephemeral", "task", "keep", "preserve", "defer", "review")
		}
		optional["suggested_ttl"] = func(x any) bool {
			s, ok := x.(string)
			return ok && len(s) <= 64
		}
	} else {
		required["choice"], required["reason"] = text, text
		optional["expires_at"] = timestampText
		optional["revisit_at"] = timestampText
	}
	o, ok := project(v, required, optional)
	if !ok {
		return nil, false
	}
	if assessment {
		ok = oneOf(o["recreation"], "verified-deterministic", "programmatically-repeatable", "recoverable-copy", "unique-or-unknown") && oneOf(o["evidence_kind"], "project-source", "tool-event", "assistant-report", "user-judgment", "filename-inference", "no-evidence")
		return o, ok
	}
	if rawMap := v.(map[string]any); rawMap["branch"] != nil {
		br, valid := branchObject(rawMap["branch"])
		if !valid {
			return nil, false
		}
		o["branch"] = br
	}
	// write_id names the decision write for Undo; a foreign or oversized value
	// is dropped rather than failing the bundle.
	if id, isString := v.(map[string]any)["write_id"].(string); isString && id != "" && len(id) <= 128 && utf8.ValidString(id) {
		o["write_id"] = id
	}
	if o["choice"] == "cleanup-candidate" {
		o["choice"] = "ephemeral"
	}
	ok = oneOf(o["choice"], "ephemeral", "task", "keep", "preserve", "defer")
	return o, ok
}

func numberZero(v any) bool {
	switch n := v.(type) {
	case json.Number:
		i, err := n.Int64()
		return err == nil && i == 0
	case int:
		return n == 0
	case int64:
		return n == 0
	case float64:
		return n == 0
	default:
		return false
	}
}

func computeLifecycleState(b object, now time.Time) string {
	if prot, _ := b["protected"].(bool); prot {
		return "protected"
	}
	if rs, _ := b["review_state"].(string); rs == "changed" {
		return "needs_review"
	}
	d, _ := b["decision"].(map[string]any)
	if d == nil {
		return "needs_review"
	}
	if stale, _ := d["stale"].(bool); stale {
		return "needs_review"
	}
	digest, _ := d["digest"].(string)
	metaDigest, _ := b["metadata_digest"].(string)
	if digest == "" || digest != metaDigest {
		return "needs_review"
	}
	choice, _ := d["choice"].(string)
	if choice == "cleanup-candidate" {
		choice = "ephemeral"
	}
	switch choice {
	case "keep":
		return "kept"
	case "defer":
		if rev, _ := d["revisit_at"].(string); rev != "" {
			if rt, err := time.Parse(time.RFC3339Nano, rev); err == nil && !now.UTC().Before(rt.UTC()) {
				return "needs_review"
			}
		}
		return "deferred"
	case "preserve", "ephemeral", "task":
		if complete, _ := b["complete"].(bool); !complete {
			return "needs_review"
		}
		git, _ := b["git"].(map[string]any)
		if git == nil || !numberZero(git["unknown"]) || !numberZero(git["tracked"]) {
			return "needs_review"
		}
		switch choice {
		case "preserve":
			return "preserve"
		case "ephemeral":
			return "purge_ready"
		case "task":
			if bs, _ := b["branch_status"].(string); bs == "merged-or-gone" {
				return "purge_ready"
			}
			if exp, _ := d["expires_at"].(string); exp != "" {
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

func refreshLifecycleStates(inv object, now time.Time) bool {
	if inv == nil {
		return false
	}
	bundles, _ := inv["bundles"].([]any)
	changed := false
	for _, item := range bundles {
		b, ok := item.(map[string]any)
		if !ok {
			continue
		}
		next := computeLifecycleState(b, now)
		if prev, _ := b["lifecycle_state"].(string); prev != next {
			b["lifecycle_state"] = next
			changed = true
		}
	}
	return changed
}

func compact(data []byte) (json.RawMessage, error) {
	_, out, _, _, _, err := compactAtWithIndex(data, time.Now().UTC())
	return out, err
}

func compactAtWithIndex(data []byte, now time.Time) (object, json.RawMessage, map[string][]indexedMember, map[string]bundleMemberMeta, bool, error) {
	if len(data) > FileLimit || !utf8.Valid(data) {
		return nil, nil, nil, nil, false, errInvalid
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var input any
	if d.Decode(&input) != nil {
		return nil, nil, nil, nil, false, errInvalid
	}
	if d.Decode(new(any)) != io.EOF {
		return nil, nil, nil, nil, false, errInvalid
	}
	top, ok := project(input, map[string]func(any) bool{"schema": text}, map[string]func(any) bool{"state_dir": text})
	if !ok || (top["schema"] != InventorySchema && top["schema"] != InventorySchemaV1) {
		return nil, nil, nil, nil, false, errInvalid
	}
	src := input.(map[string]any)
	totals, ok := project(src["totals"], map[string]func(any) bool{"files": natural, "bytes": natural, "bundles": natural, "protected_bundles": natural}, nil)
	if !ok {
		return nil, nil, nil, nil, false, errInvalid
	}
	scan, ok := project(src["scan"], map[string]func(any) bool{"started_at": text, "completed_at": text, "complete": boolean, "warnings": stringsList}, nil)
	if !ok {
		return nil, nil, nil, nil, false, errInvalid
	}
	rawScan := src["scan"].(map[string]any)
	duration, ok := rawScan["duration_seconds"].(json.Number)
	if !ok {
		return nil, nil, nil, nil, false, errInvalid
	}
	seconds, err := duration.Float64()
	if err != nil || seconds < 0 {
		return nil, nil, nil, nil, false, errInvalid
	}
	scan["duration_seconds"] = duration
	roots, ok := rawScan["roots"].([]any)
	if !ok || len(roots) > 1000 {
		return nil, nil, nil, nil, false, errInvalid
	}
	rootRows := []any{}
	for _, root := range roots {
		r, valid := project(root, map[string]func(any) bool{"path": text, "mode": text, "max_depth": natural, "status": text, "files": natural, "errors": stringsList, "excluded_count": natural}, nil)
		if !valid || !oneOf(r["mode"], "discover", "bundles", "shallow", "protected") || !oneOf(r["status"], "complete", "incomplete") {
			return nil, nil, nil, nil, false, errInvalid
		}
		rootRows = append(rootRows, r)
	}
	scan["roots"] = rootRows
	if rawPS, exists := rawScan["project_scans"]; exists && rawPS != nil {
		psMap, ok := rawPS.(map[string]any)
		if !ok || len(psMap) > 10000 {
			return nil, nil, nil, nil, false, errInvalid
		}
		projectedPS := object{}
		for k, v := range psMap {
			if !text(k) || !text(v) {
				return nil, nil, nil, nil, false, errInvalid
			}
			projectedPS[k] = v
		}
		scan["project_scans"] = projectedPS
	}
	bundles, ok := src["bundles"].([]any)
	if !ok || len(bundles) > 100000 {
		return nil, nil, nil, nil, false, errInvalid
	}
	rows := []any{}
	ids := map[string]bool{}
	hasTimed := false
	memberIndex := make(map[string][]indexedMember, len(bundles))
	bundleMeta := make(map[string]bundleMemberMeta, len(bundles))
	hasUnicodeEscape := bytes.Contains(data, []byte(`\u`))
	var surrogateFlags [][]bool
	var hasSurrogateFlags bool
	if hasUnicodeEscape {
		surrogateFlags, hasSurrogateFlags = rawInventorySurrogateFlags(data)
	}
	for bi, value := range bundles {
		b, valid := project(value,
			map[string]func(any) bool{"id": text, "path": text, "kind": text, "files": natural, "bytes": natural, "metadata_digest": text, "complete": boolean, "protected": boolean, "protection_reasons": stringsList, "review_state": text},
			map[string]func(any) bool{"project": nullableText, "newest_mtime": nullableText, "lifecycle_state": lifecycleStateText, "stale_reason": staleReasonText, "members_truncated": boolean, "branch_status": branchStatusText, "branch_status_reason": boundedReasonText},
		)
		if !valid || !oneOf(b["kind"], "files", "file-group", "directory", "protected") || !oneOf(b["review_state"], "new", "changed", "decided", "protected") {
			return nil, nil, nil, nil, false, errInvalid
		}
		id := b["id"].(string)
		if id == "" || ids[id] {
			return nil, nil, nil, nil, false, errInvalid
		}
		ids[id] = true
		bundlePath := b["path"].(string)
		bundleKind := b["kind"].(string)
		bundleProtected := b["protected"].(bool)
		raw := value.(map[string]any)
		if rawSig, exists := raw["signals"]; exists && rawSig != nil {
			sig, valid := project(rawSig, map[string]func(any) bool{
				"category":           text,
				"git_summary":        text,
				"age_days":           natural,
				"suggested_lifespan": text,
				"suggestion_reasons": stringsList,
			}, nil)
			if !valid ||
				!oneOf(sig["category"], "screenshots", "recordings", "scripts", "playwright", "runtime-logs", "task-bundle", "temp", "mixed") ||
				!oneOf(sig["git_summary"], "all-untracked", "all-ignored", "mixed-untracked-ignored", "has-tracked", "outside-repo", "uncertain") ||
				!oneOf(sig["suggested_lifespan"], "ephemeral", "task", "review", "protected") ||
				len(sig["suggestion_reasons"].([]any)) > 32 {
				return nil, nil, nil, nil, false, errInvalid
			}
			b["signals"] = sig
		}
		if rawProv, exists := raw["provenance"]; exists && rawProv != nil {
			prov, valid := provenanceObject(rawProv)
			if !valid {
				return nil, nil, nil, nil, false, errInvalid
			}
			b["provenance"] = prov
		}
		git, valid := project(raw["git"], map[string]func(any) bool{"tracked": natural, "ignored": natural, "untracked": natural, "not_repo": natural, "unknown": natural}, nil)
		if !valid {
			return nil, nil, nil, nil, false, errInvalid
		}
		b["git"] = git
		types, valid := raw["types"].(map[string]any)
		if !valid || len(types) > 10000 {
			return nil, nil, nil, nil, false, errInvalid
		}
		for k, v := range types {
			if !text(k) || !natural(v) {
				return nil, nil, nil, nil, false, errInvalid
			}
		}
		b["types"] = types
		members, valid := raw["members"].([]any)
		if !valid {
			return nil, nil, nil, nil, false, errInvalid
		}
		files, _ := b["files"].(json.Number).Int64()
		truncated, _ := b["members_truncated"].(bool)
		if stored := int64(len(members)); (truncated && files <= stored) || (!truncated && files != stored) {
			return nil, nil, nil, nil, false, errInvalid
		}
		memberRows := []any{}
		indexed := make([]indexedMember, len(members))
		for i, member := range members {
			m, valid := project(member, map[string]func(any) bool{"path": text, "relative_path": text, "type": text, "dev": unsignedNatural, "ino": unsignedNatural, "size": natural, "mtime_ns": integer}, nil)
			if !valid {
				return nil, nil, nil, nil, false, errInvalid
			}
			dev, err1 := strconv.ParseUint(string(m["dev"].(json.Number)), 10, 64)
			ino, err2 := strconv.ParseUint(string(m["ino"].(json.Number)), 10, 64)
			size, err3 := m["size"].(json.Number).Int64()
			mtimeNS, err4 := m["mtime_ns"].(json.Number).Int64()
			if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
				return nil, nil, nil, nil, false, errInvalid
			}
			nonPreviewable := false
			if hasUnicodeEscape {
				if !hasSurrogateFlags || bi >= len(surrogateFlags) || i >= len(surrogateFlags[bi]) {
					nonPreviewable = true
				} else {
					nonPreviewable = surrogateFlags[bi][i]
				}
			}
			indexed[i] = indexedMember{
				bundlePath:         bundlePath,
				bundleKind:         bundleKind,
				path:               m["path"].(string),
				relativePath:       m["relative_path"].(string),
				fileType:           m["type"].(string),
				dev:                dev,
				ino:                ino,
				size:               size,
				mtimeNS:            mtimeNS,
				bundleProtected:    bundleProtected,
				nonPreviewablePath: nonPreviewable,
			}
			if i < 20 {
				memberRows = append(memberRows, object{"relative_path": m["relative_path"], "type": m["type"], "size": m["size"]})
			}
		}
		memberIndex[id] = indexed
		bundleMeta[id] = bundleMemberMeta{
			path:           bundlePath,
			kind:           bundleKind,
			metadataDigest: b["metadata_digest"].(string),
		}
		b["members"], b["members_total"] = memberRows, files
		for _, field := range []string{"assessment", "decision"} {
			record, valid := review(raw[field], field == "assessment")
			if !valid {
				return nil, nil, nil, nil, false, errInvalid
			}
			b[field] = record
		}
		if dm, ok := b["decision"].(map[string]any); ok {
			if dm["expires_at"] != nil || dm["revisit_at"] != nil {
				hasTimed = true
			}
		}
		b["lifecycle_state"] = computeLifecycleState(b, now)
		rows = append(rows, b)
	}
	top["totals"], top["scan"], top["bundles"] = totals, scan, rows
	if rawHR, exists := src["harness_rollups"]; exists && rawHR != nil {
		hr, valid := projectHarnessRollups(rawHR)
		if !valid {
			return nil, nil, nil, nil, false, errInvalid
		}
		top["harness_rollups"] = hr
	}
	out, err := json.Marshal(top)
	// Previews of the file lists are the first thing to give up for size.
	for _, keep := range []int{5, 0} {
		if err != nil || len(out) <= ResponseLimit {
			break
		}
		for _, row := range rows {
			b := row.(object)
			members := b["members"].([]any)
			b["members"] = members[:min(len(members), keep)]
		}
		out, err = json.Marshal(top)
	}
	if err != nil {
		return nil, nil, nil, nil, false, errInvalid
	}
	if len(out) > ResponseLimit {
		return nil, nil, nil, nil, false, errors.New("inventory-response-limit")
	}
	return top, out, memberIndex, bundleMeta, hasTimed, nil
}
