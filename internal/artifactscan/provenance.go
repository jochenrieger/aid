package artifactscan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

func isAgentTmpSubCollection(parentName, childName string) bool {
	return parentName == ".agent-tmp" && (childName == "ephemeral" || childName == "task" || childName == "scratch")
}

func validBoundedProvenanceText(s string, maxBytes int, forbidControl bool) bool {
	if !utf8.ValidString(s) || len(s) > maxBytes || strings.ContainsRune(s, 0) {
		return false
	}
	if forbidControl {
		for i := 0; i < len(s); i++ {
			if s[i] < 0x20 || s[i] == 0x7f {
				return false
			}
		}
	}
	return true
}

// agentTmpLayoutProvenance detects the upstream .agent-tmp/ scratch convention:
//   - .agent-tmp/ephemeral[/...] -> declared_lifespan: "ephemeral", default_ttl_hours: 24
//   - .agent-tmp/task/<branch-or-slug>[/...] -> declared_lifespan: "task", default_ttl_hours: 168, branch: "<branch-or-slug>" (later filtered to matched Git branches)
//   - .agent-tmp/scratch[/...] -> declared_lifespan: "task", default_ttl_hours: 336
func agentTmpLayoutProvenance(path, project string) object {
	clean := filepath.Clean(path)
	var rel string
	if project != "" {
		if r, ok := exactLexicalRelative(filepath.Clean(project), clean); ok && r != "." {
			rel = r
		}
	}
	var tail []string
	if rel != "" {
		segs := strings.Split(rel, "/")
		if len(segs) >= 2 && segs[0] == ".agent-tmp" {
			tail = segs[1:]
		}
	}
	if len(tail) == 0 {
		segs := strings.Split(strings.TrimPrefix(clean, "/"), "/")
		for i := len(segs) - 1; i >= 0; i-- {
			if segs[i] == ".agent-tmp" && i+1 < len(segs) {
				tail = segs[i+1:]
				break
			}
		}
	}
	if len(tail) == 0 {
		return nil
	}
	switch tail[0] {
	case "ephemeral":
		return object{
			"source":            "agent-tmp-layout",
			"declared_lifespan": "ephemeral",
			"default_ttl_hours": num(24),
		}
	case "task":
		p := object{
			"source":            "agent-tmp-layout",
			"declared_lifespan": "task",
			"default_ttl_hours": num(168),
		}
		if len(tail) >= 2 {
			slug := fsDecode(tail[1])
			if !asciiBlank(slug) && !hasASCIIEdgeSpace(slug) && validBoundedProvenanceText(slug, maxBranchNameBytes, true) {
				p["branch"] = slug
			}
		}
		return p
	case "scratch":
		return object{
			"source":            "agent-tmp-layout",
			"declared_lifespan": "task",
			"default_ttl_hours": num(336),
		}
	default:
		return nil
	}
}

var allowedManifestKeys = map[string]bool{
	"schema":    true,
	"lifespan":  true,
	"purpose":   true,
	"branch":    true,
	"ttl_hours": true,
}

// checkStrictManifestJSON verifies strict JSON syntax, exact key allowlist, no
// duplicate keys, and no trailing tokens before value extraction.
func checkStrictManifestJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("malformed JSON: %w", err)
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return fmt.Errorf("manifest must be a JSON object")
	}
	seenKeys := map[string]bool{}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return fmt.Errorf("malformed object key: %w", err)
		}
		key, ok := keyTok.(string)
		if !ok {
			return fmt.Errorf("manifest key must be a string")
		}
		if !allowedManifestKeys[key] {
			return fmt.Errorf("unknown manifest field: %s", key)
		}
		if seenKeys[key] {
			return fmt.Errorf("duplicate manifest field: %s", key)
		}
		seenKeys[key] = true
		var val any
		if err := dec.Decode(&val); err != nil {
			return fmt.Errorf("malformed value for %s: %w", key, err)
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("unterminated JSON object: %w", err)
	}
	if d, ok := endTok.(json.Delim); !ok || d != '}' {
		return fmt.Errorf("expected closing brace")
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("trailing data after JSON object")
	}
	return nil
}

// parseProvenanceManifest strictly validates a bounded .artifact.json payload.
// Explicit JSON null values for typed fields are strictly rejected.
func parseProvenanceManifest(ctx context.Context, data []byte) (object, error) {
	if len(data) == 0 || len(data) > maxProvenanceManifestBytes {
		return nil, fmt.Errorf("manifest size out of range (1..%d bytes)", maxProvenanceManifestBytes)
	}
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return nil, fmt.Errorf("manifest must be valid UTF-8 without NUL bytes")
	}
	if err := checkStrictManifestJSON(data); err != nil {
		return nil, err
	}
	decoded, err := decodeJSON(ctx, data)
	if err != nil {
		return nil, err
	}
	m, ok := decoded.(object)
	if !ok {
		return nil, fmt.Errorf("manifest must be a JSON object")
	}
	if text(m["schema"]) != provenanceManifestSchema {
		return nil, fmt.Errorf("manifest schema must be %s", provenanceManifestSchema)
	}
	lifespan, ok := m["lifespan"].(string)
	if !ok || !provenanceLifespans[lifespan] {
		return nil, fmt.Errorf("manifest lifespan must be ephemeral, task or keep")
	}
	purpose, ok := m["purpose"].(string)
	if !ok || pyBlank(purpose) || !validBoundedProvenanceText(purpose, maxPurposeBytes, false) {
		return nil, fmt.Errorf("manifest purpose must be non-blank UTF-8 within %d bytes", maxPurposeBytes)
	}
	prov := object{
		"source":            "manifest",
		"declared_lifespan": lifespan,
		"purpose":           strings.TrimSpace(purpose),
	}
	if rawBranch, exists := m["branch"]; exists {
		branch, ok := rawBranch.(string)
		if !ok || asciiBlank(branch) || hasASCIIEdgeSpace(branch) || !validBoundedProvenanceText(branch, maxBranchNameBytes, true) {
			return nil, fmt.Errorf("manifest branch must be non-blank UTF-8 within %d bytes without control characters or leading/trailing ASCII whitespace", maxBranchNameBytes)
		}
		prov["branch"] = branch
	}
	if rawTTL, exists := m["ttl_hours"]; exists {
		z, ok := integer(rawTTL)
		if !ok || !z.IsInt64() || z.Int64() < 1 || z.Int64() > 8760 {
			return nil, fmt.Errorf("manifest ttl_hours must be an integer from 1 to 8760")
		}
		prov["ttl_hours"] = num(int(z.Int64()))
	}
	return prov, nil
}

func validateProvenanceObject(v any) (object, error) {
	m, ok := v.(object)
	if !ok {
		return nil, fmt.Errorf("Malformed provenance object")
	}
	source, ok := m["source"].(string)
	if !ok || !provenanceSources[source] {
		return nil, fmt.Errorf("Malformed provenance source")
	}
	lifespan, ok := m["declared_lifespan"].(string)
	if !ok || !provenanceLifespans[lifespan] {
		return nil, fmt.Errorf("Malformed provenance declared_lifespan")
	}
	out := object{
		"source":            source,
		"declared_lifespan": lifespan,
	}
	if pVal, exists := m["purpose"]; exists && pVal != nil {
		p, ok := pVal.(string)
		if !ok || pyBlank(p) || !validBoundedProvenanceText(p, maxPurposeBytes, false) {
			return nil, fmt.Errorf("Malformed provenance purpose")
		}
		out["purpose"] = p
	}
	if bVal, exists := m["branch"]; exists && bVal != nil {
		b, ok := bVal.(string)
		if !ok || asciiBlank(b) || hasASCIIEdgeSpace(b) || !validBoundedProvenanceText(b, maxBranchNameBytes, true) {
			return nil, fmt.Errorf("Malformed provenance branch")
		}
		out["branch"] = b
	}
	if oidVal, exists := m["head_oid"]; exists && oidVal != nil {
		oid, ok := oidVal.(string)
		if !ok || !isValidLowerGitHexOID(oid) {
			return nil, fmt.Errorf("Malformed provenance head_oid")
		}
		out["head_oid"] = oid
	}
	if dVal, exists := m["default_ttl_hours"]; exists && dVal != nil {
		z, ok := integer(dVal)
		if !ok || !z.IsInt64() || z.Int64() < 1 || z.Int64() > 8760 {
			return nil, fmt.Errorf("Malformed provenance default_ttl_hours")
		}
		out["default_ttl_hours"] = num(int(z.Int64()))
	}
	if tVal, exists := m["ttl_hours"]; exists && tVal != nil {
		z, ok := integer(tVal)
		if !ok || !z.IsInt64() || z.Int64() < 1 || z.Int64() > 8760 {
			return nil, fmt.Errorf("Malformed provenance ttl_hours")
		}
		out["ttl_hours"] = num(int(z.Int64()))
	}
	return out, nil
}

// readBundleProvenance resolves layout provenance (.agent-tmp/) and optional
// .artifact.json sidecar manifest for a non-protected candidate bundle.
// Protected bundles MUST never have sidecar manifests opened, read, or published.
// layoutDerivedBranch is true whenever provenance["branch"] came from the
// .agent-tmp/task/<slug> layout (including when .artifact.json omits branch and
// inherits the layout slug) so callers ALWAYS verify it against Git refs or
// prior verified branch evidence.
func readBundleProvenance(ctx context.Context, f candidateFS, bundlePath, bundleKind, project string, protected bool, protectedLocations []string, uid uint32) (object, bool, string) {
	if protected || protectedReason(bundlePath, protectedLocations) != "" {
		return nil, false, ""
	}
	layoutProv := agentTmpLayoutProvenance(bundlePath, project)
	layoutHasBranch := layoutProv != nil && text(layoutProv["branch"]) != ""
	if bundleKind == "files" {
		return layoutProv, layoutHasBranch, ""
	}
	reader, ok := f.(smallFileReader)
	if !ok {
		return layoutProv, layoutHasBranch, ""
	}
	data, found, err := reader.ReadSmallFile(ctx, bundlePath, provenanceManifestFile, uid, maxProvenanceManifestBytes)
	if err != nil {
		if ctx.Err() != nil {
			return layoutProv, layoutHasBranch, ""
		}
		if found {
			return layoutProv, layoutHasBranch, fmt.Sprintf("Ignored invalid %s in %s: %v", provenanceManifestFile, fsDecode(bundlePath), err)
		}
		return layoutProv, layoutHasBranch, ""
	}
	if !found {
		return layoutProv, layoutHasBranch, ""
	}
	manifestProv, err := parseProvenanceManifest(ctx, data)
	if err != nil {
		return layoutProv, layoutHasBranch, fmt.Sprintf("Ignored invalid %s in %s: %v", provenanceManifestFile, fsDecode(bundlePath), err)
	}
	inheritedBranch := false
	if layoutProv != nil {
		if _, hasBranch := manifestProv["branch"]; !hasBranch && layoutProv["branch"] != nil {
			manifestProv["branch"] = layoutProv["branch"]
			inheritedBranch = true
		}
		if _, hasTTL := manifestProv["ttl_hours"]; !hasTTL && layoutProv["default_ttl_hours"] != nil {
			manifestProv["default_ttl_hours"] = layoutProv["default_ttl_hours"]
		}
	}
	return manifestProv, inheritedBranch, ""
}

// applyProvenanceToSignals enriches bundle heuristic signals with factual
// provenance notes while never overriding protected, incomplete, tracked or
// Git-uncertain refuse gates.
func applyProvenanceToSignals(signals, provenance object, protected, complete bool) {
	if signals == nil || provenance == nil {
		return
	}
	declared := text(provenance["declared_lifespan"])
	gitSummary := text(signals["git_summary"])
	if !protected && complete && gitSummary != "has-tracked" && gitSummary != "uncertain" {
		switch declared {
		case "ephemeral":
			signals["suggested_lifespan"] = "ephemeral"
		case "task":
			signals["suggested_lifespan"] = "task"
		case "keep":
			signals["suggested_lifespan"] = "review"
		}
	}
	reasons := arr(signals["suggestion_reasons"])
	var note string
	switch text(provenance["source"]) {
	case "manifest":
		note = "declared " + declared + " via " + provenanceManifestFile
	case "agent-tmp-layout":
		note = "declared " + declared + " via .agent-tmp layout"
	case "register":
		note = "registered as " + declared
	}
	if note != "" {
		dup := false
		for _, r := range reasons {
			if text(r) == note {
				dup = true
				break
			}
		}
		if !dup {
			reasons = append(reasons, note)
		}
	}
	if br := text(provenance["branch"]); br != "" {
		brNote := "linked branch " + br
		dup := false
		for _, r := range reasons {
			if text(r) == brNote {
				dup = true
				break
			}
		}
		if !dup {
			reasons = append(reasons, brNote)
		}
	}
	if len(reasons) > 8 {
		reasons = reasons[:8]
	}
	signals["suggestion_reasons"] = reasons
}

// isInsideDiscoverDirectoryBundle reports whether a regular file whose parent
// directory segments relative to a discover root are relSegs lies inside a
// directory that scan.go emits as a directory bundle (e.g. .agent-tmp/task/<slug>,
// .agent-tmp/ephemeral/<run>, artifacts/<run>, tmp/..., etc.).
func isInsideDiscoverDirectoryBundle(relSegs []string) bool {
	for i := 0; i < len(relSegs); i++ {
		seg := relSegs[i]
		if !artifactDirs[seg] {
			continue
		}
		if collections[seg] {
			j := i
			for j+1 < len(relSegs) {
				next := relSegs[j+1]
				if collections[next] || isAgentTmpSubCollection(relSegs[j], next) {
					j++
					continue
				}
				return true
			}
			return false
		}
		if seg == "artifacts" || seg == ".artifacts" {
			j := i
			for j+1 < len(relSegs) {
				next := relSegs[j+1]
				if collections[next] {
					j++
					continue
				}
				return true
			}
			return false
		}
		return true
	}
	return false
}

func validateRegisterTarget(ctx context.Context, pathArg string, c config, home string, uid uint32) (canonicalPath string, isDir bool, isDirectRootFile bool, matchedRoot rootSpec, remainingDepth int, targetAnchor *dirAnchor, err error) {
	if pyBlank(pathArg) {
		return "", false, false, rootSpec{}, 0, nil, fmt.Errorf("register path must not be empty")
	}
	raw, err := fsEncode(pathArg)
	if err != nil {
		return "", false, false, rootSpec{}, 0, nil, err
	}
	raw, err = absolute(raw, home)
	if err != nil {
		return "", false, false, rootSpec{}, 0, nil, err
	}
	// Map platform /tmp alias to canonical sharedTemp (e.g. /private/tmp on macOS)
	// without following arbitrary user symlinks.
	if c.sharedTemp != "" && c.sharedTemp != "/tmp" {
		if raw == "/tmp" {
			raw = c.sharedTemp
		} else if strings.HasPrefix(raw, "/tmp/") {
			raw = filepath.Join(c.sharedTemp, strings.TrimPrefix(raw, "/tmp/"))
		}
	}
	for _, part := range strings.Split(raw, "/") {
		if !safeEntry(part) {
			return "", false, false, rootSpec{}, 0, nil, fmt.Errorf("Refusing sensitive or credentials path: %s", raw)
		}
	}
	if reason := protectedReason(raw, c.protected); reason != "" {
		return "", false, false, rootSpec{}, 0, nil, fmt.Errorf("Refusing protected path (%s): %s", reason, raw)
	}
	if err := ctx.Err(); err != nil {
		return "", false, false, rootSpec{}, 0, nil, err
	}
	parentDir := filepath.Dir(raw)
	baseName := filepath.Base(raw)
	if parentDir == raw || baseName == "" || baseName == "." || baseName == ".." {
		return "", false, false, rootSpec{}, 0, nil, fmt.Errorf("Invalid register path: %s", raw)
	}
	parentAnchor, err := openCanonicalAnchoredDir(parentDir)
	if err != nil {
		return "", false, false, rootSpec{}, 0, nil, fmt.Errorf("Cannot safely traverse register path (missing or symlink): %w", err)
	}
	leafInfo, err := parentAnchor.lstatChildInfo(baseName)
	if err != nil {
		parentAnchor.Close()
		return "", false, false, rootSpec{}, 0, nil, fmt.Errorf("Cannot stat register target %s: %w", raw, err)
	}
	leafMeta, err := fileMetadata(leafInfo)
	if err != nil {
		parentAnchor.Close()
		return "", false, false, rootSpec{}, 0, nil, fmt.Errorf("Cannot inspect register target %s: %w", raw, err)
	}
	if leafMeta.Mode&os.ModeSymlink != 0 {
		parentAnchor.Close()
		return "", false, false, rootSpec{}, 0, nil, fmt.Errorf("Refusing symlink register target: %s", raw)
	}
	if leafMeta.UID != uid {
		parentAnchor.Close()
		return "", false, false, rootSpec{}, 0, nil, fmt.Errorf("Refusing foreign-owned register target: %s", raw)
	}
	if !leafMeta.Mode.IsDir() && !leafMeta.Mode.IsRegular() {
		parentAnchor.Close()
		return "", false, false, rootSpec{}, 0, nil, fmt.Errorf("Register target must be a regular file or directory: %s", raw)
	}

	// Resolve exact on-disk canonical spelling of the leaf name before any
	// protection or Git tracking checks (prevents case-insensitive volume bypass
	// and fails closed on ambiguous hard-linked Unicode aliases when getattrlistat
	// is unavailable).
	canonBase, err := parentAnchor.canonicalChild(baseName, leafInfo)
	if err != nil {
		parentAnchor.Close()
		return "", false, false, rootSpec{}, 0, nil, fmt.Errorf("Cannot canonicalize register target %s: %w", raw, err)
	}
	if !safeEntry(canonBase) {
		parentAnchor.Close()
		return "", false, false, rootSpec{}, 0, nil, fmt.Errorf("Refusing sensitive or credentials path: %s", canonBase)
	}

	var checkAnchor *dirAnchor
	if leafMeta.Mode.IsDir() {
		parentAnchor.Close()
		dirAnc, err := openCanonicalAnchoredDir(raw)
		if err != nil {
			return "", false, false, rootSpec{}, 0, nil, fmt.Errorf("Cannot open register target directory: %w", err)
		}
		dirMeta, err := fileMetadata(dirAnc.info)
		if err != nil || !dirMeta.Mode.IsDir() || dirMeta.UID != uid {
			dirAnc.Close()
			return "", false, false, rootSpec{}, 0, nil, fmt.Errorf("Register target directory failed ownership check: %s", raw)
		}
		if _, gitErr := dirAnc.lstatChildInfo(".git"); gitErr == nil {
			dirAnc.Close()
			return "", false, false, rootSpec{}, 0, nil, fmt.Errorf("Refusing to register a Git repository root: %s", dirAnc.canonicalFullPath())
		} else if !os.IsNotExist(gitErr) {
			dirAnc.Close()
			return "", false, false, rootSpec{}, 0, nil, fmt.Errorf("Cannot verify register target directory: %w", gitErr)
		}
		checkAnchor = dirAnc
		isDir = true
		canonicalPath = dirAnc.canonicalFullPath()
	} else {
		checkAnchor = parentAnchor
		isDir = false
		canonicalPath = filepath.Join(parentAnchor.canonicalFullPath(), canonBase)
	}

	for _, part := range strings.Split(canonicalPath, "/") {
		if !safeEntry(part) {
			checkAnchor.Close()
			return "", false, false, rootSpec{}, 0, nil, fmt.Errorf("Refusing sensitive or credentials path: %s", canonicalPath)
		}
	}
	if reason := protectedReason(canonicalPath, c.protected); reason != "" {
		checkAnchor.Close()
		return "", false, false, rootSpec{}, 0, nil, fmt.Errorf("Refusing protected register target (%s): %s", reason, canonicalPath)
	}

	// Verify the target does not lie inside any configured protected root or harness root.
	for _, r := range c.roots {
		if r.mode != "protected" {
			continue
		}
		rAnchor, err := openAnchoredDir(r.path)
		if err != nil {
			continue
		}
		idx := checkAnchor.ancestorIndex(rAnchor.info)
		rAnchor.Close()
		if idx >= 0 {
			checkAnchor.Close()
			return "", false, false, rootSpec{}, 0, nil, fmt.Errorf("Refusing register target inside protected root: %s", r.path)
		}
	}
	for _, hr := range c.harnessRoots {
		hrAnchor, err := openAnchoredDir(hr.path)
		if err != nil {
			continue
		}
		idx := checkAnchor.ancestorIndex(hrAnchor.info)
		hrAnchor.Close()
		if idx >= 0 {
			checkAnchor.Close()
			return "", false, false, rootSpec{}, 0, nil, fmt.Errorf("Refusing register target inside configured harness root: %s", hr.path)
		}
	}

	// Verify target lies strictly inside a configured non-protected scan root and
	// respects its mode (shallow restricts to direct regular files) and max_depth.
	var depthErr error
	var shallowErr error
	for _, r := range c.roots {
		if r.mode == "protected" {
			continue
		}
		rAnchor, err := openAnchoredDir(r.path)
		if err != nil {
			continue
		}
		idx := checkAnchor.ancestorIndex(rAnchor.info)
		rAnchor.Close()
		if idx < 0 {
			continue
		}
		relSegs := checkAnchor.canonicalRelativeFrom(idx)
		if isDir && len(relSegs) == 0 {
			checkAnchor.Close()
			return "", false, false, rootSpec{}, 0, nil, fmt.Errorf("Refusing to register the scan root directory itself: %s", r.path)
		}
		if r.mode == "shallow" {
			if isDir || len(relSegs) > 0 {
				shallowErr = fmt.Errorf("Shallow scan root %s allows direct regular files only (no directories or nested paths)", r.path)
				continue
			}
			return canonicalPath, false, true, r, 0, checkAnchor, nil
		}
		if r.mode == "bundles" && !isDir && len(relSegs) > 0 {
			depthErr = fmt.Errorf("Nested files under bundles root %s belong to their enclosing directory bundle; register the directory instead", r.path)
			continue
		}
		if r.mode == "discover" && !isDir && isInsideDiscoverDirectoryBundle(relSegs) {
			depthErr = fmt.Errorf("File %s lies inside a directory bundle; register the enclosing bundle directory instead", canonicalPath)
			continue
		}
		// For discover and bundles roots, parentDepth is the depth of the target's
		// parent directory relative to the scan root (0 for immediate children).
		var parentDepth int
		if isDir {
			parentDepth = len(relSegs) - 1
		} else {
			parentDepth = len(relSegs)
		}
		if parentDepth > r.depth {
			depthErr = fmt.Errorf("Register target exceeds configured max_depth (%d) of root %s", r.depth, r.path)
			continue
		}
		remDepth := r.depth - parentDepth
		return canonicalPath, isDir, !isDir && len(relSegs) == 0, r, remDepth, checkAnchor, nil
	}
	checkAnchor.Close()
	if shallowErr != nil {
		return "", false, false, rootSpec{}, 0, nil, shallowErr
	}
	if depthErr != nil {
		return "", false, false, rootSpec{}, 0, nil, depthErr
	}
	return "", false, false, rootSpec{}, 0, nil, fmt.Errorf("Register target must lie within a configured non-protected scan root: %s", raw)
}

func registeredAssessmentValue(lifespan string) string {
	switch lifespan {
	case "ephemeral":
		return "Temporary artifact registered as ephemeral for short-lived use."
	case "task":
		return "Task-scoped artifact registered for active work."
	case "keep":
		return "Artifact registered as keep for ongoing retention."
	default:
		return "Registered artifact."
	}
}

const nestedRepoReadDirBatch = 128

type nestedRepoBudget struct {
	deadline   time.Time
	now        func() time.Time
	maxEntries int
	seen       int
}

func (b *nestedRepoBudget) check(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if b != nil {
		if b.now != nil && !b.deadline.IsZero() && b.now().After(b.deadline) {
			return fmt.Errorf("register preflight time budget exceeded while inspecting %s", path)
		}
		if b.maxEntries > 0 && b.seen > b.maxEntries {
			return fmt.Errorf("register preflight entry budget (%d) exceeded while inspecting %s", b.maxEntries, path)
		}
	}
	return nil
}

// containsNestedGitRepo incrementally walks an anchored directory tree without
// following symlinks using chunked ReadDir(128) under explicit time, depth, and
// entry budgets, reporting whether any subdirectory contains a nested .git marker.
func containsNestedGitRepo(ctx context.Context, anchor *dirAnchor, relPrefix string, depth, maxDepth int, uid uint32, budget *nestedRepoBudget) (string, bool, error) {
	if err := budget.check(ctx, relPrefix); err != nil {
		return "", false, err
	}
	if depth > maxDepth {
		return "", false, nil
	}
	dir, err := anchor.openFreshDir()
	if err != nil {
		return "", false, err
	}
	defer dir.Close()
	for {
		if err := budget.check(ctx, relPrefix); err != nil {
			return "", false, err
		}
		batch, rerr := dir.ReadDir(nestedRepoReadDirBatch)
		for _, entry := range batch {
			if budget != nil {
				budget.seen++
			}
			if err := budget.check(ctx, relPrefix); err != nil {
				return "", false, err
			}
			name := entry.Name()
			if entry.Type()&os.ModeSymlink != 0 || !safeEntry(name) || prune[name] {
				continue
			}
			m, lerr := anchor.lstatChild(name)
			if lerr != nil {
				if os.IsNotExist(lerr) {
					continue
				}
				return "", false, lerr
			}
			if m.Mode&os.ModeSymlink != 0 || !m.Mode.IsDir() || m.UID != uid {
				continue
			}
			childRel := name
			if relPrefix != "" {
				childRel = relPrefix + "/" + name
			}
			childAnc, oerr := anchor.openChildDir(name)
			if oerr != nil {
				if os.IsNotExist(oerr) {
					continue
				}
				return "", false, oerr
			}
			if _, gerr := childAnc.lstatChildInfo(".git"); gerr == nil {
				childAnc.Close()
				return childRel, true, nil
			} else if !os.IsNotExist(gerr) {
				childAnc.Close()
				return "", false, gerr
			}
			nestedRel, found, nerr := containsNestedGitRepo(ctx, childAnc, childRel, depth+1, maxDepth, uid, budget)
			childAnc.Close()
			if nerr != nil || found {
				return nestedRel, found, nerr
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return "", false, rerr
		}
	}
	return "", false, nil
}

func runRegister(ctx context.Context, a arguments, c config, state string, inventory, decisions object, invInfo os.FileInfo, prevDecisionsRaw []byte, hadPrevDecisions bool, out io.Writer, o Options) error {
	lifespan := a.values["--lifespan"]
	purpose := strings.TrimSpace(a.values["--purpose"])
	branchName := a.values["--branch"]

	canonicalPath, isDir, isDirectRootFile, matchedRoot, remainingDepth, targetAnchor, err := validateRegisterTarget(ctx, a.id, c, o.Home, *o.UID)
	if err != nil {
		return err
	}
	defer targetAnchor.Close()

	nowFn := o.now
	if nowFn == nil {
		nowFn = time.Now
	}
	maxSeconds := c.seconds
	if maxSeconds <= 0 {
		maxSeconds = float64(DefaultMaxSeconds)
	}
	maxEntries := DefaultMaxFiles
	if c.maxFiles != nil && c.maxFiles.Sign() > 0 && c.maxFiles.IsInt64() {
		if v := c.maxFiles.Int64(); v < int64(maxEntries) {
			maxEntries = int(v)
		} else if v <= 1_000_000 {
			maxEntries = int(v)
		}
	}

	// Refuse directory targets that contain any nested Git repository so
	// tracked files inside nested repos can never be misclassified against
	// an outer repository's index, enforcing scan time/entry/depth budgets.
	if isDir {
		preflightBudget := &nestedRepoBudget{
			deadline:   nowFn().Add(time.Duration(maxSeconds * float64(time.Second))),
			now:        nowFn,
			maxEntries: maxEntries,
		}
		if nestedRel, hasNested, nerr := containsNestedGitRepo(ctx, targetAnchor, "", 0, remainingDepth, *o.UID, preflightBudget); nerr != nil {
			return fmt.Errorf("Cannot inspect subdirectories of %s: %w", canonicalPath, nerr)
		} else if hasNested {
			return fmt.Errorf("Refusing to register directory containing a nested Git repository (%s): %s", nestedRel, canonicalPath)
		}
	}

	// Determine the bundle parent path for direct file grouping under bundles
	// roots (using matchedRoot.path matched by directory inode so case-differing
	// root configs on macOS emit the exact same bundle ID and digest as scan.go).
	isDirectBundlesFile := !isDir && matchedRoot.mode == "bundles" && isDirectRootFile
	isLooseDiscoverFile := !isDir && matchedRoot.mode == "discover"
	groupBaseDir := filepath.Dir(canonicalPath)
	if isDirectBundlesFile {
		groupBaseDir = matchedRoot.path
	}

	// Scan the single targeted bundle using anchored candidate traversal.
	scanOpts := o
	if isDir {
		scanOpts.fs = newAnchoredCandidateFS(canonicalPath, targetAnchor)
	} else {
		scanOpts.fs = newAnchoredCandidateFS(groupBaseDir, targetAnchor)
	}
	sc := newScanner(ctx, c, scanOpts)
	defer sc.git.Close()

	// Find enclosing Git repository (if any) outside the anchored target and
	// canonicalize its on-disk path spelling so Git index lookups match exact
	// case-sensitive paths even on case-insensitive volumes. Never set
	// sc.activeRepo so every member resolves its own nearest enclosing Git repo.
	targetDir := canonicalPath
	if !isDir {
		targetDir = filepath.Dir(canonicalPath)
	}
	enclosingRepo, err := newClassifier(ctx, o.fs, o.now, sc.begin, c.seconds, *o.UID, o.git).nearest(targetDir)
	if err != nil {
		return fmt.Errorf("Cannot inspect Git repository for %s: %w", canonicalPath, err)
	}
	if enclosingRepo != "" {
		if repoAnc, rerr := openCanonicalAnchoredDir(enclosingRepo); rerr == nil {
			enclosingRepo = repoAnc.canonicalFullPath()
			repoAnc.Close()
		}
	}
	sc.git.fs = o.fs

	rootObj := object{
		"path":           fsDecode(matchedRoot.path),
		"mode":           matchedRoot.mode,
		"max_depth":      num(matchedRoot.depth),
		"status":         "complete",
		"files":          num(0),
		"errors":         []any{},
		"excluded_count": num(0),
	}
	sc.roots = append(sc.roots, rootObj)
	if isDir {
		if err := sc.candidate(canonicalPath, rootObj, remainingDepth, false); err != nil {
			return err
		}
	} else if isDirectBundlesFile || isLooseDiscoverFile {
		// Direct regular files under bundles roots and loose files under discover
		// roots are grouped into file-group bundles during full scan. Build that
		// exact file-group candidate so registered ID and metadata_digest match
		// full rescans without becoming bundle-absent.
		targetInGroup := filepath.Join(groupBaseDir, filepath.Base(canonicalPath))
		tm, err := sc.member(targetInGroup, groupBaseDir, rootObj)
		if err != nil {
			return err
		}
		if tm == nil {
			return fmt.Errorf("Register target produced no eligible regular files: %s", canonicalPath)
		}
		splitByDay := isDirectBundlesFile && (matchedRoot.path == "/private/tmp" || (c.sharedTemp != "" && matchedRoot.path == c.sharedTemp))
		targetKey := memberGroupKind(tm)
		if splitByDay {
			targetKey += ":" + memberDay(tm)
		}
		entries, err := sc.entries(groupBaseDir, rootObj)
		if err != nil {
			return err
		}
		groupMembers := []any{}
		for _, entry := range entries {
			child := filepath.Join(groupBaseDir, entry.Name())
			m, ok, err := sc.entry(child, entry, rootObj)
			if err != nil {
				return err
			}
			if !ok || !m.Mode.IsRegular() {
				continue
			}
			member, err := sc.memberFromMeta(child, groupBaseDir, m, rootObj)
			if err != nil {
				return err
			}
			if member == nil {
				continue
			}
			k := memberGroupKind(member)
			if splitByDay {
				k += ":" + memberDay(member)
			}
			if k == targetKey {
				groupMembers = append(groupMembers, member)
			}
		}
		// At a discover-mode Git repo outside artifactDirs collections, full scan
		// discovers loose files via git ls-files --others --exclude-standard and
		// matchUntrackedRepoFile, excluding gitignored and tracked siblings. Filter
		// siblings identically while always retaining the explicitly targeted file
		// so tracked targets still fail the Git-tracked gate.
		if isLooseDiscoverFile && enclosingRepo != "" {
			inArtifactCollection := false
			if relFromRepo, ok := exactLexicalRelative(enclosingRepo, groupBaseDir); ok && relFromRepo != "." {
				for _, seg := range strings.Split(relFromRepo, "/") {
					if artifactDirs[seg] {
						inArtifactCollection = true
						break
					}
				}
			}
			if !inArtifactCollection {
				targetDecoded := fsDecode(targetInGroup)
				filtered := make([]any, 0, len(groupMembers))
				for _, mv := range groupMembers {
					mObj := obj(mv)
					mp := text(mObj["path"])
					if mp == targetDecoded {
						filtered = append(filtered, mv)
						continue
					}
					rawPath, _ := fsEncode(mp)
					if relFromRepo, ok := exactLexicalRelative(enclosingRepo, rawPath); !ok || relFromRepo == "." || !matchUntrackedRepoFile(strings.Split(relFromRepo, "/")) {
						continue
					}
					sibCounts, _, _, cerr := sc.git.classify([]any{mv})
					if cerr != nil {
						return cerr
					}
					if !zero(sibCounts["untracked"]) && zero(sibCounts["tracked"]) && zero(sibCounts["ignored"]) && zero(sibCounts["unknown"]) {
						filtered = append(filtered, mv)
					}
				}
				groupMembers = filtered
			}
		}
		sc.groupLooseFiles(groupBaseDir, groupMembers, rootObj, splitByDay)
	} else {
		if err := sc.loose(canonicalPath, rootObj); err != nil {
			return err
		}
	}
	if len(sc.candidates) == 0 {
		return fmt.Errorf("Register target produced no eligible regular files: %s", canonicalPath)
	}
	cand := sc.candidates[0]
	expectedCandPath := canonicalPath
	if cand.kind == "file-group" && (isDirectBundlesFile || isLooseDiscoverFile) {
		expectedCandPath = groupBaseDir
	}
	if cand.path != expectedCandPath {
		return fmt.Errorf("Register target resolved to unexpected candidate path: %s", cand.path)
	}
	if len(cand.members) == 0 {
		return fmt.Errorf("Register target contains no owned regular files: %s", canonicalPath)
	}

	sort.SliceStable(cand.members, func(i, j int) bool {
		return pyLess(text(obj(cand.members[i])["relative_path"]), text(obj(cand.members[j])["relative_path"]))
	})
	counts, reasons, gitErrors, err := sc.git.classify(cand.members)
	if err != nil {
		return err
	}
	for _, r := range c.roots {
		if r.mode == "protected" && (within(cand.path, r.path) || (cand.kind != "files" && cand.kind != "file-group" && within(r.path, cand.path))) {
			reasons = append(reasons, "overlaps configured owner-managed storage")
			break
		}
	}
	for _, m := range cand.members {
		mp, _ := fsEncode(text(obj(m)["path"]))
		if r := protectedReason(mp, c.protected); r != "" {
			reasons = append(reasons, r)
		}
	}
	reasons = uniqueStrings(reasons)
	gitErrors = uniqueStrings(gitErrors)

	uniquePhys := map[string]any{}
	types := object{}
	for _, v := range cand.members {
		m := obj(v)
		uniquePhys[physicalKey(m)] = m["size"]
		t := text(m["type"])
		if types[t] == nil {
			types[t] = num(0)
		}
		types[t] = num(intValue(types[t]) + 1)
	}
	dig, err := digest(ctx, cand.members)
	if err != nil {
		return err
	}
	var projectVal any
	if enclosingRepo != "" {
		projectVal = fsDecode(enclosingRepo)
	}
	protected := len(reasons) > 0
	bundleComplete := cand.complete && zero(counts["unknown"]) && len(gitErrors) == 0 && !sc.limited
	newestDate, newestNS, hasNewest, err := newestInfo(cand.members)
	if err != nil {
		return err
	}
	now := o.now().UTC()
	prov := object{
		"source":            "register",
		"declared_lifespan": lifespan,
		"purpose":           purpose,
	}
	if branchName != "" {
		prov["branch"] = branchName
		if enclosingRepo != "" {
			if oid, found := lookupRepoBranchOID(ctx, enclosingRepo, branchName, o, c.seconds); found {
				prov["head_oid"] = oid
			}
		}
	}
	if a.hasTTL {
		hours := int(a.ttlDur / time.Hour)
		if hours >= 1 && hours <= 8760 {
			prov["ttl_hours"] = num(hours)
		}
	}
	signals := computeSignals(cand.path, cand.kind, enclosingRepo, types, counts, protected, bundleComplete, len(cand.members), newestNS, hasNewest, now, c.sharedTemp)
	applyProvenanceToSignals(signals, prov, protected, bundleComplete)

	reviewState := "new"
	lifecycleState := "needs_review"
	if protected {
		reviewState = "protected"
		lifecycleState = "protected"
	}
	id := candidateID(cand)
	targetBundle := object{
		"id":                 id,
		"path":               fsDecode(cand.path),
		"project":            projectVal,
		"kind":               cand.kind,
		"files":              num(len(cand.members)),
		"bytes":              physicalSum(uniquePhys),
		"newest_mtime":       newestDate,
		"types":              types,
		"git":                counts,
		"protected":          protected,
		"protection_reasons": stringsArray(reasons),
		"complete":           bundleComplete,
		"metadata_digest":    dig,
		"members":            cand.members,
		"signals":            signals,
		"provenance":         prov,
		"assessment":         nil,
		"decision":           nil,
		"review_state":       reviewState,
		"lifecycle_state":    lifecycleState,
	}

	// Refuse registration on protected, Git-tracked, incomplete, or Git-uncertain
	// bundles regardless of --lifespan (including keep).
	if !bundleAllowsCleanupOrTask(targetBundle) {
		return fmt.Errorf("Refusing %s registration on protected, Git-tracked, incomplete or Git-uncertain bundle %s", lifespan, id)
	}

	// Build or update inventory cleanly.
	if inventory == nil {
		inventory = object{
			"schema":    inventorySchema,
			"state_dir": fsDecode(state),
			"scan": object{
				"started_at":       timestamp(now),
				"completed_at":     timestamp(now),
				"duration_seconds": json.Number("0"),
				"complete":         false,
				"roots":            []any{},
				"warnings":         []any{"Inventory initialized from targeted registration; run scan for full coverage."},
			},
			"totals": object{
				"files":             num(0),
				"bytes":             num(0),
				"bundles":           num(0),
				"protected_bundles": num(0),
			},
			"bundles": []any{},
		}
	} else {
		inventory = clone(inventory)
		inventory["schema"] = inventorySchema
	}

	updatedBundles := []any{}
	replaced := false
	for _, v := range arr(inventory["bundles"]) {
		b := obj(v)
		if text(b["id"]) == id {
			updatedBundles = append(updatedBundles, targetBundle)
			replaced = true
		} else {
			updatedBundles = append(updatedBundles, clone(b))
		}
	}
	if !replaced {
		updatedBundles = append(updatedBundles, targetBundle)
	}
	sort.SliceStable(updatedBundles, func(i, j int) bool {
		a, b := obj(updatedBundles[i]), obj(updatedBundles[j])
		pa, pb := text(a["path"]), text(b["path"])
		if pa != pb {
			return pyLess(pa, pb)
		}
		return pyLess(text(a["id"]), text(b["id"]))
	})

	physTotal := map[string]any{}
	protectedTotal := 0
	for _, v := range updatedBundles {
		b := obj(v)
		if flag(b["protected"]) {
			protectedTotal++
		}
		for _, mv := range arr(b["members"]) {
			m := obj(mv)
			physTotal[physicalKey(m)] = m["size"]
		}
	}
	inventory["bundles"] = updatedBundles
	inventory["totals"] = object{
		"files":             num(len(physTotal)),
		"bytes":             physicalSum(physTotal),
		"bundles":           num(len(updatedBundles)),
		"protected_bundles": num(protectedTotal),
	}

	// Write explicit tool-event assessment + declared provenance into decisions.json.
	records := obj(decisions["records"])
	decisions["schema"] = decisionSchema
	record := obj(records[id])
	if record == nil || flag(record["stale"]) || record["digest"] != dig {
		record = object{
			"path":         targetBundle["path"],
			"digest":       dig,
			"member_count": targetBundle["files"],
			"stale":        false,
			"assessment":   nil,
			"decision":     nil,
		}
	} else {
		record["member_count"] = targetBundle["files"]
		delete(record, "stale_reason")
	}
	if targetBundle["project"] != nil {
		record["project"] = targetBundle["project"]
	}
	basisParts := []string{"Registered via agent-artifacts register with declared lifespan " + lifespan + "."}
	if branchName != "" {
		basisParts = append(basisParts, "Linked branch: "+branchName+".")
	}
	if ttlRaw := a.values["--ttl"]; ttlRaw != "" {
		basisParts = append(basisParts, "Suggested TTL: "+ttlRaw+".")
	}
	assessment := object{
		"purpose":            purpose,
		"value":              registeredAssessmentValue(lifespan),
		"recreation":         "unique-or-unknown",
		"basis":              strings.Join(basisParts, " "),
		"evidence_kind":      "tool-event",
		"source":             "agent-artifacts register",
		"suggested_lifespan": lifespan,
		"date":               timestamp(now),
		"digest":             dig,
	}
	if ttlRaw := a.values["--ttl"]; ttlRaw != "" {
		assessment["suggested_ttl"] = ttlRaw
	}
	record["assessment"] = assessment
	record["provenance"] = prov
	records[id] = record

	if err := reconcileWithOptions(ctx, inventory, decisions, now, reconcileOptions{
		clearBranchStatusIDs: map[string]bool{id: true},
	}); err != nil {
		return err
	}
	if err := publishState(ctx, state, inventory, decisions, prevDecisionsRaw, hadPrevDecisions, o); err != nil {
		var pubErr *PublicationError
		if errors.As(err, &pubErr) && pubErr.DecisionsCommitted {
			if !pubErr.InventoryCommitted {
				pubErr.SupersededInventory = invInfo
			}
			return fmt.Errorf("%w: %w", ErrPartialPublication, pubErr)
		}
		return err
	}
	summary := object{
		"id":                 id,
		"path":               targetBundle["path"],
		"registered":         true,
		"provenance":         prov,
		"record":             records[id],
		"cleanup_authorized": false,
	}
	encoded, err := encodeJSON(ctx, summary, true)
	if err != nil {
		return err
	}
	_, err = out.Write(encoded)
	return err
}

// isPermissionError reports whether err wraps a permission refusal.
func isPermissionError(err error) bool {
	return err != nil && (os.IsPermission(err) || errors.Is(err, os.ErrPermission))
}
