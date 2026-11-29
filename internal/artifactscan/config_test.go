package artifactscan

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type fixture struct {
	t                               *testing.T
	base, home, root, state, config string
	o                               Options
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	if e := platformAvailable(); e != nil {
		t.Skip(e)
	}
	base, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	f := &fixture{t: t, base: base, home: filepath.Join(base, "home"), root: filepath.Join(base, "runs"), state: filepath.Join(base, "state"), config: filepath.Join(base, "roots.json")}
	for _, p := range []string{f.home, f.root} {
		if e = os.MkdirAll(p, 0700); e != nil {
			t.Fatal(e)
		}
	}
	uid := uint32(os.Getuid())
	f.o = Options{Home: f.home, UID: &uid}
	f.configure([]any{object{"path": fsDecode(f.root), "mode": "bundles"}}, nil)
	return f
}
func (f *fixture) configure(roots []any, limits object) {
	f.t.Helper()
	v := object{"schema": rootSchema, "roots": roots}
	if limits != nil {
		v["limits"] = limits
	}
	f.write(f.config, encoded(f.t, v))
}
func (f *fixture) write(p, s string) {
	f.t.Helper()
	if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
		f.t.Fatal(e)
	}
	if e := os.WriteFile(p, []byte(s), 0600); e != nil {
		f.t.Fatal(e)
	}
}
func (f *fixture) file(p string) string {
	f.t.Helper()
	p = filepath.Join(f.root, p)
	f.write(p, "synthetic artifact")
	return p
}
func TestConfigDefaultsDuplicatesAndProtected(t *testing.T) {
	f := newFixture(t)
	f.configure([]any{object{"path": f.root, "mode": "bundles", "max_depth": num(2)}, object{"path": f.root, "mode": "protected", "max_depth": num(7)}, object{"path": filepath.Join(f.home, ".codex/sessions/missing"), "mode": "bundles"}}, nil)
	c, e := loadConfig(context.Background(), f.config, f.home)
	if e != nil {
		t.Fatal(e)
	}
	if len(c.roots) != 2 || c.roots[0].mode != "protected" || c.roots[0].depth != 2 || c.roots[1].mode != "protected" || c.roots[1].depth != 8 || c.maxFiles.Int64() != 100000 || c.seconds != 90 {
		t.Fatalf("%+v", c)
	}
}
func TestConfigOrderedValidationAndLimits(t *testing.T) {
	for _, v := range []struct{ json, error string }{{`{"schema":"bad"}`, "schema"}, {`{"schema":"agent-artifacts.roots/v1","roots":[]}`, "nonempty"}, {`{"schema":"agent-artifacts.roots/v1","roots":[{}]}`, "valid mode"}} {
		t.Run(v.error, func(t *testing.T) {
			f := newFixture(t)
			f.write(f.config, v.json)
			if _, e := loadConfig(context.Background(), f.config, f.home); e == nil || !strings.Contains(e.Error(), v.error) {
				t.Fatal(e)
			}
		})
	}
	for _, field := range []string{"max_depth", "max_files", "max_seconds"} {
		for _, bad := range []any{true, num(0), num(-1), "x"} {
			if field == "max_depth" && bad == num(0) {
				continue
			}
			t.Run(field+encoded(t, bad), func(t *testing.T) {
				f := newFixture(t)
				r := object{"path": f.root, "mode": "bundles"}
				limits := object{}
				if field == "max_depth" {
					r[field] = bad
				} else {
					limits[field] = bad
				}
				f.configure([]any{r}, limits)
				if _, e := loadConfig(context.Background(), f.config, f.home); e == nil {
					t.Fatal("accepted invalid limit")
				}
			})
		}
	}
}
func TestConfigSymlinkSensitiveMissingAndOverlap(t *testing.T) {
	f := newFixture(t)
	alias := filepath.Join(f.base, "alias")
	if e := os.Symlink(f.root, alias); e != nil {
		t.Fatal(e)
	}
	for _, root := range []string{alias, filepath.Join(alias, "nested"), filepath.Join(f.base, ".ssh/cache"), filepath.Join(f.base, ".env-hidden/nested")} {
		f.configure([]any{object{"path": root, "mode": "bundles"}}, nil)
		if _, e := loadConfig(context.Background(), f.config, f.home); e == nil {
			t.Fatal(root)
		}
	}
	f.configure([]any{object{"path": filepath.Join(f.root, "missing"), "mode": "bundles"}}, nil)
	c, e := loadConfig(context.Background(), f.config, f.home)
	if e != nil {
		t.Fatal(e)
	}
	if c.roots[0].path != filepath.Join(f.root, "missing") {
		t.Fatal(c)
	}
	for _, mode := range []string{"bundles", "shallow"} {
		c.roots = []rootSpec{{f.root, mode, 8}}
		_, e := validateState(context.Background(), filepath.Join(f.root, "state"), f.home, c, *f.o.UID)
		if (e == nil) != (mode == "shallow") {
			t.Fatal(mode, e)
		}
		if _, e = validateState(context.Background(), f.root, f.home, c, *f.o.UID); e == nil {
			t.Fatal("equal overlap")
		}
	}
	c.roots = []rootSpec{{filepath.Join(f.state, "child"), "shallow", 8}}
	if _, e = validateState(context.Background(), f.state, f.home, c, *f.o.UID); e == nil {
		t.Fatal("state ancestor overlap")
	}
}

func TestValidateStateRequiresPrivateMode(t *testing.T) {
	f := newFixture(t)
	if err := os.Mkdir(f.state, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := validateState(t.Context(), f.state, f.home, config{}, *f.o.UID); err == nil || !strings.Contains(err.Error(), "0700") {
		t.Fatal("nonprivate state directory", err)
	}
	if err := os.Chmod(f.state, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := validateState(t.Context(), f.state, f.home, config{}, *f.o.UID); err != nil {
		t.Fatal(err)
	}
}

func TestDarwinCaseVariantsRemainProtected(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Darwin exclusion policy")
	}
	f := newFixture(t)
	state := filepath.Join(f.base, "MyState")
	c := config{roots: []rootSpec{{path: filepath.Join(f.base, "mystate"), mode: "shallow"}}}
	if _, err := validateState(t.Context(), state, f.home, c, *f.o.UID); err == nil {
		t.Fatal("allowed case-variant scan root to overlap state")
	}
	protected := filepath.Join(f.home, ".CODEX", "Sessions", "child")
	if protectedReason(protected, protectedLocations(f.home)) == "" || safeEntry(".SSH") || safeEntry(".ENV.local") {
		t.Fatal("a case variant escaped an exclusion")
	}
}

func TestDefaultRootsForWorkspacesAndAutoDetect(t *testing.T) {
	f := newFixture(t)
	// Empty home: no ~/dev or ~/.agent-runtime/runs hardcoded.
	roots := DefaultRootsForWorkspaces(f.home, "/private/tmp", nil)
	for _, r := range roots {
		if r.Path == filepath.Join(f.home, "dev") || r.Path == filepath.Join(f.home, ".agent-runtime", "runs") {
			t.Fatalf("unexpected hardcoded default root %q in empty home", r.Path)
		}
	}

	// Auto-detect ~/code and ~/Projects when present.
	codeDir := filepath.Join(f.home, "code")
	projDir := filepath.Join(f.home, "Projects")
	if err := os.MkdirAll(codeDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(projDir, 0700); err != nil {
		t.Fatal(err)
	}
	detected := DefaultRootsForWorkspaces(f.home, "/private/tmp", nil)
	if len(detected) < 2 || detected[0].Path != projDir || detected[0].Mode != "discover" || detected[1].Path != codeDir || detected[1].Mode != "discover" {
		t.Fatalf("expected detected Projects then code, got %+v", detected[:min(4, len(detected))])
	}

	// Explicit Work workspace roots override home auto-detection.
	ws := filepath.Join(f.base, "custom-work")
	if err := os.MkdirAll(ws, 0700); err != nil {
		t.Fatal(err)
	}
	fromWS := DefaultRootsForWorkspaces(f.home, "/private/tmp", []string{ws})
	if len(fromWS) == 0 || fromWS[0].Path != ws || fromWS[0].Mode != "discover" {
		t.Fatalf("expected explicit workspace root first, got %+v", fromWS)
	}
	for _, r := range fromWS {
		if r.Path == codeDir || r.Path == projDir {
			t.Fatalf("auto-detected folder %q should not appear when explicit workspace roots were supplied", r.Path)
		}
	}
}

func TestResolveDefaultConfigPath(t *testing.T) {
	f := newFixture(t)
	primary := PrimaryConfigPath(f.home)
	legacy := LegacyConfigPath(f.home)

	p, isLegacy := ResolveDefaultConfigPath(f.home)
	if p != primary || isLegacy {
		t.Fatalf("empty home: got (%q, %v), want (%q, false)", p, isLegacy, primary)
	}
	f.write(legacy, `{}`)
	p, isLegacy = ResolveDefaultConfigPath(f.home)
	if p != legacy || !isLegacy {
		t.Fatalf("legacy only: got (%q, %v), want (%q, true)", p, isLegacy, legacy)
	}
	f.write(primary, `{}`)
	p, isLegacy = ResolveDefaultConfigPath(f.home)
	if p != primary || isLegacy {
		t.Fatalf("both present: got (%q, %v), want (%q, false)", p, isLegacy, primary)
	}
}

func TestCustomExcludeAndHarnessFiltering(t *testing.T) {
	f := newFixture(t)
	// Create two bundles and an excluded directory/file under f.root.
	f.write(filepath.Join(f.root, "keep-run", "shot.png"), "png")
	f.write(filepath.Join(f.root, "skip-dir", "shot.png"), "png")
	f.write(filepath.Join(f.root, "keep-run", "ignored.bak"), "backup")
	// Create two built-in harness locations: claude + codex.
	f.write(filepath.Join(f.home, ".claude", "file-history", "s1", "a.txt"), "hi\n")
	f.write(filepath.Join(f.home, ".codex", "generated_images", "img.png"), "png")

	cfgObj := object{
		"schema":    rootSchema,
		"roots":     []any{object{"path": fsDecode(f.root), "mode": "bundles"}},
		"exclude":   []any{"skip-dir", "*.bak"},
		"harnesses": []any{"claude"},
	}
	f.write(f.config, encoded(t, cfgObj))

	var out strings.Builder
	var errBuf strings.Builder
	code := Run(t.Context(), []string{"--config", f.config, "--state-dir", f.state, "scan"}, &out, &errBuf, f.o)
	if code != 0 {
		t.Fatalf("scan failed (%d): %s", code, errBuf.String())
	}
	invRaw, err := os.ReadFile(filepath.Join(f.state, "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	invStr := string(invRaw)
	if !strings.Contains(invStr, "keep-run") || strings.Contains(invStr, "skip-dir") || strings.Contains(invStr, "ignored.bak") {
		t.Fatalf("exclude rules not applied cleanly:\n%s", invStr)
	}
	if !strings.Contains(invStr, `"harness": "claude"`) || strings.Contains(invStr, `"harness": "codex"`) {
		t.Fatalf("harness filter not applied cleanly:\n%s", invStr)
	}
}

func TestEditableConfigRoundTripAndValidation(t *testing.T) {
	f := newFixture(t)
	existing := []byte(`{
  "schema": "agent-artifacts.roots/v1",
  "roots": [{"path": "` + fsDecode(f.root) + `", "mode": "bundles", "max_depth": 6}],
  "harness_roots": [{"harness": "custom", "bucket": "logs", "path": "` + fsDecode(filepath.Join(f.base, "custom-h")) + `", "kind": "bucket"}]
}`)
	cfg := EditableConfig{
		Roots:      []DefaultRoot{{Path: f.root, Mode: "bundles", MaxDepth: 5}},
		Exclude:    []string{"dist", "*.tmp"},
		Harnesses:  []string{"claude", "t3"},
		MaxFiles:   50000,
		MaxSeconds: 45,
	}
	encodedBytes, err := ValidateAndEncodeConfig(t.Context(), cfg, existing, f.home, f.state, *f.o.UID)
	if err != nil {
		t.Fatalf("ValidateAndEncodeConfig: %v", err)
	}
	if !strings.Contains(string(encodedBytes), `"harness_roots"`) {
		t.Fatalf("expected existing custom harness_roots to be preserved:\n%s", encodedBytes)
	}
	roundTrip, err := ParseEditableConfig(t.Context(), encodedBytes, f.home)
	if err != nil {
		t.Fatalf("ParseEditableConfig: %v", err)
	}
	if len(roundTrip.Roots) != 1 || roundTrip.Roots[0].MaxDepth != 5 || len(roundTrip.Exclude) != 2 || len(roundTrip.Harnesses) != 2 || roundTrip.MaxFiles != 50000 || roundTrip.MaxSeconds != 45 {
		t.Fatalf("unexpected roundTrip: %+v", roundTrip)
	}

	// Invalid exclusion (path separator), unknown harness, and state-dir overlap must all fail.
	badEx := cfg
	badEx.Exclude = []string{"a/b"}
	if _, err := ValidateAndEncodeConfig(t.Context(), badEx, nil, f.home, f.state, *f.o.UID); err == nil {
		t.Fatal("expected path separator in exclude to fail")
	}
	badH := cfg
	badH.Harnesses = []string{"unknown-tool"}
	if _, err := ValidateAndEncodeConfig(t.Context(), badH, nil, f.home, f.state, *f.o.UID); err == nil {
		t.Fatal("expected unknown harness to fail")
	}
	badOverlap := cfg
	badOverlap.Roots = []DefaultRoot{{Path: f.state, Mode: "bundles", MaxDepth: 4}}
	if _, err := ValidateAndEncodeConfig(t.Context(), badOverlap, nil, f.home, f.state, *f.o.UID); err == nil {
		t.Fatal("expected state overlap to fail")
	}

	// Preserve inline legacy category=="harness" entries and fractional max_seconds.
	inlineExisting := []byte(`{
  "schema": "agent-artifacts.roots/v1",
  "roots": [
    {"path": "` + fsDecode(f.root) + `", "mode": "bundles", "max_depth": 6},
    {"path": "` + fsDecode(filepath.Join(f.base, "inline-h")) + `", "mode": "protected", "category": "harness", "harness": "custom", "bucket": "b1", "kind": "bucket"}
  ],
  "limits": {"max_files": 50000, "max_seconds": 0.25}
}`)
	parsedInline, err := ParseEditableConfig(t.Context(), inlineExisting, f.home)
	if err != nil {
		t.Fatalf("ParseEditableConfig inline: %v", err)
	}
	if !parsedInline.HasCustomHarnessRoots || parsedInline.MaxSeconds != 0.25 {
		t.Fatalf("expected HasCustomHarnessRoots=true and MaxSeconds=0.25, got %+v", parsedInline)
	}
	reEncoded, err := ValidateAndEncodeConfig(t.Context(), parsedInline, inlineExisting, f.home, f.state, *f.o.UID)
	if err != nil {
		t.Fatalf("ValidateAndEncodeConfig inline: %v", err)
	}
	if !strings.Contains(string(reEncoded), `"category": "harness"`) || !strings.Contains(string(reEncoded), `"max_seconds": 0.25`) {
		t.Fatalf("expected inline harness entry and fractional max_seconds preserved:\n%s", reEncoded)
	}

	// ParsePreviewPolicy protects harness_roots, inline harness entries, and .claude/worktrees.
	spec, err := ParsePreviewPolicy(t.Context(), reEncoded, f.home, f.state)
	if err != nil {
		t.Fatalf("ParsePreviewPolicy: %v", err)
	}
	wantInline := filepath.Join(f.base, "inline-h")
	wantClaudeWT := filepath.Join(f.home, ".claude", "worktrees")
	var hasInline, hasClaudeWT bool
	for _, p := range spec.ProtectedRoots {
		if p == wantInline {
			hasInline = true
		}
		if p == wantClaudeWT {
			hasClaudeWT = true
		}
	}
	if !hasInline || !hasClaudeWT {
		t.Fatalf("ParsePreviewPolicy missing protection: inline=%v claudeWT=%v protected=%v", hasInline, hasClaudeWT, spec.ProtectedRoots)
	}
}

func TestExcludeStopsLivePurgeAndProjectScan(t *testing.T) {
	f := newFixture(t)
	// 1. Scan a normal bundle, mark ephemeral, then add an exclusion before purge.
	shot := filepath.Join(f.root, "scratch-out", "shot.png")
	f.write(shot, "png")
	oldTime := time.Now().Add(-2 * time.Hour)
	_ = os.Chtimes(shot, oldTime, oldTime)

	var out, errBuf strings.Builder
	if code := Run(t.Context(), []string{"--config", f.config, "--state-dir", f.state, "scan"}, &out, &errBuf, f.o); code != 0 {
		t.Fatalf("scan failed: %s", errBuf.String())
	}
	invRaw, err := os.ReadFile(filepath.Join(f.state, "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	dec, err := decodeJSON(t.Context(), invRaw)
	if err != nil {
		t.Fatal(err)
	}
	bundles := arr(obj(dec)["bundles"])
	if len(bundles) != 1 {
		t.Fatalf("expected 1 bundle, got %d", len(bundles))
	}
	b := obj(bundles[0])
	bid := text(b["id"])
	digest := text(b["metadata_digest"])
	if err := ApplyDecisions(t.Context(), ApplyDecisionsRequest{
		ConfigPath: f.config,
		StateDir:   f.state,
		Decisions:  []DecisionInput{{ID: bid, Digest: digest, Choice: "ephemeral", Reason: "test"}},
	}, f.o); err != nil {
		t.Fatalf("ApplyDecisions: %v", err)
	}
	// Now add "scratch-out" to exclude WITHOUT rescanning.
	f.write(f.config, encoded(t, object{
		"schema":  rootSchema,
		"roots":   []any{object{"path": fsDecode(f.root), "mode": "bundles"}},
		"exclude": []any{"scratch-out"},
	}))
	trashDir := filepath.Join(f.base, "trash")
	if err := os.MkdirAll(trashDir, 0700); err != nil {
		t.Fatal(err)
	}
	purgeOpts := f.o
	purgeOpts.TrashDir = trashDir
	res, err := Purge(t.Context(), PurgeRequest{
		ConfigPath: f.config,
		StateDir:   f.state,
		Targets:    []PurgeTarget{{ID: bid, Digest: digest}},
		Confirm:    true,
		Actor:      "ui",
	}, purgeOpts)
	if err != nil {
		t.Fatalf("Purge returned error: %v", err)
	}
	if res.MovedCount != 0 || res.RefusedCount != 1 || res.Results[0].ErrorCode != "refuse-excluded-path" {
		t.Fatalf("expected refuse-excluded-path, got %+v", res)
	}

	// 2. ValidateProjectPath accepts a valid Git repo in a discover root, and
	// rejects an identically valid Git repo inside an excluded directory.
	goodProj := filepath.Join(f.root, "active", "my-repo")
	exclProj := filepath.Join(f.root, "scratch-out", "my-repo")
	for _, repo := range []string{goodProj, exclProj} {
		for _, sub := range []string{".git/objects", ".git/refs"} {
			if err := os.MkdirAll(filepath.Join(repo, sub), 0700); err != nil {
				t.Fatal(err)
			}
		}
		f.write(filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/main\n")
	}
	f.write(f.config, encoded(t, object{
		"schema":  rootSchema,
		"roots":   []any{object{"path": fsDecode(f.root), "mode": "discover"}},
		"exclude": []any{"scratch-out"},
	}))
	if _, err := ValidateProjectPath(t.Context(), f.config, goodProj, f.o); err != nil {
		t.Fatalf("expected valid non-excluded project to pass ValidateProjectPath: %v", err)
	}
	if _, err := ValidateProjectPath(t.Context(), f.config, exclProj, f.o); err == nil || !strings.Contains(err.Error(), "excluded") {
		t.Fatalf("expected ValidateProjectPath to reject excluded project with excluded error, got %v", err)
	}
}
