package artifactscan

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCLIUsageHelpVersionDoNotInitialize(t *testing.T) {
	for _, args := range [][]string{nil, {"--help"}, {"version"}, {"bogus"}, {"decide", "x", "--choice", "delete", "--reason", "x"}, {"list", "--config", "bad"}, {"scan", "extra"}} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			base := t.TempDir()
			home := filepath.Join(base, "absent")
			var out, err bytes.Buffer
			code := Run(context.Background(), args, &out, &err, Options{Home: home})
			good := len(args) > 0 && (args[0] == "--help" || args[0] == "version")
			if (code == 0) != good {
				t.Fatal(code, out.String(), err.String())
			}
			if exists(home) {
				t.Fatal("introspection initialized home")
			}
			if good && out.Len() == 0 {
				t.Fatal("empty output")
			}
		})
	}
}
func TestCLIListShowFileAssessmentAndErrorOrder(t *testing.T) {
	f := newFixture(t)
	f.file("task/a.sql")
	b := onlyBundle(t, f.scan())
	id := text(b["id"])
	for _, args := range [][]string{{"list"}, {"list", "--all", "--json"}, {"show", id}, {"show", id, "--json"}, {"report"}} {
		if code, out, err := f.run(args...); code != 0 || out == "" {
			t.Fatal(args, code, err)
		}
	}
	assessment := filepath.Join(f.base, "assessment.json")
	v := object{"schema": assessmentSchema, "purpose": "Test", "value": "Unknown", "recreation": "unique-or-unknown", "basis": "Explicit judgment", "evidence_kind": "user-judgment", "source": "synthetic fixture"}
	f.write(assessment, encoded(t, v))
	if code, _, err := f.run("assess", id, "--file", assessment); code != 0 {
		t.Fatal(code, err)
	}
	if code, _, err := f.run("assess", id, "--file", assessment, "--purpose", "conflict"); code != 1 || !strings.Contains(err, "not both") {
		t.Fatal(code, err)
	}
	if code, _, err := f.run("assess", "absent", "--file", assessment, "--purpose", "conflict"); code != 1 || !strings.Contains(err, "Unknown bundle ID") {
		t.Fatal(code, err)
	}
	v["recreation"] = "verified-deterministic"
	v["evidence_kind"] = "filename-inference"
	f.write(assessment, encoded(t, v))
	if code, _, err := f.run("assess", id, "--file", assessment); code != 1 || !strings.Contains(err, "requires evidence") {
		t.Fatal(code, err)
	}
	if code, _, err := f.run("decide", id, "--choice", "keep", "--reason", "\x1c\u0085"); code != 1 || !strings.Contains(err, "must not be empty") {
		t.Fatal(code, err)
	}
}
func TestCLIExternalCancellationPublishesNothing(t *testing.T) {
	f := newFixture(t)
	f.file("task/a.sql")
	f.scan()
	original, _ := os.ReadFile(filepath.Join(f.state, "inventory.json"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out, err bytes.Buffer
	code := Run(ctx, []string{"--config", f.config, "--state-dir", f.state, "scan"}, &out, &err, f.o)
	if code != 1 || out.Len() != 0 || !strings.Contains(err.String(), "canceled") {
		t.Fatal(code, out.String(), err.String())
	}
	after, _ := os.ReadFile(filepath.Join(f.state, "inventory.json"))
	if !bytes.Equal(original, after) {
		t.Fatal("cancelled scan published")
	}
	unlock, e := lockState(filepath.Join(f.state, ".lock"))
	if e != nil {
		t.Fatal("lock leaked", e)
	}
	unlock()
}

func TestCLIInitRootsPrintAndMigrate(t *testing.T) {
	f := newFixture(t)
	absentHome := filepath.Join(f.base, "absent-home")
	t.Setenv("TMPDIR", "")
	var out, errOut bytes.Buffer
	code := Run(context.Background(), []string{"init-roots", "--print"}, &out, &errOut, Options{Home: absentHome, UID: f.o.UID})
	if code != 0 || errOut.Len() != 0 {
		t.Fatalf("init-roots --print failed: %d %s", code, errOut.String())
	}
	if exists(absentHome) {
		t.Fatal("init-roots --print created home directory")
	}
	printed := obj(decode(t, out.String()))
	if text(printed["schema"]) != rootSchema {
		t.Fatalf("unexpected printed schema: %s", out.String())
	}
	for _, rv := range arr(printed["roots"]) {
		p := text(obj(rv)["path"])
		for _, noisy := range []string{absentHome, filepath.Join(absentHome, "Desktop"), filepath.Join(absentHome, "Downloads"), filepath.Join(absentHome, "Documents")} {
			if p == noisy {
				t.Fatalf("noisy personal root %q remained in DefaultRoots", p)
			}
		}
	}

	// Reject missing or conflicting flags.
	for _, args := range [][]string{{"init-roots"}, {"init-roots", "--print", "--migrate"}} {
		out.Reset()
		errOut.Reset()
		if c := Run(context.Background(), args, &out, &errOut, f.o); c != 2 {
			t.Fatalf("%v returned %d, want 2", args, c)
		}
	}

	// Migrate creates config when absent with backup == null.
	target := filepath.Join(f.base, "new-config", "roots.json")
	out.Reset()
	errOut.Reset()
	if c := Run(context.Background(), []string{"--config", target, "init-roots", "--migrate"}, &out, &errOut, f.o); c != 0 {
		t.Fatalf("initial migrate failed: %d %s", c, errOut.String())
	}
	if !exists(target) {
		t.Fatal("migrated config missing")
	}
	if exists(filepath.Join(filepath.Dir(target), "roots.previous.json")) {
		t.Fatal("unexpected backup on fresh create")
	}

	// Second migrate on already-migrated config is a no-op (idempotent, no backup created).
	out.Reset()
	errOut.Reset()
	if c := Run(context.Background(), []string{"--config", target, "init-roots", "--migrate"}, &out, &errOut, f.o); c != 0 {
		t.Fatalf("idempotent migrate failed: %d %s", c, errOut.String())
	}
	secondSummary := obj(decode(t, out.String()))
	if flag(secondSummary["changed"]) || flag(secondSummary["migrated"]) {
		t.Fatalf("expected idempotent no-op, got: %s", out.String())
	}
	if exists(filepath.Join(filepath.Dir(target), "roots.previous.json")) {
		t.Fatal("idempotent migrate unexpectedly wrote backup")
	}

	// Migrate preserves custom roots & limits while removing legacy personal shallow roots and adding missing defaults.
	customRoot := filepath.Join(f.base, "custom-projects")
	legacyCfg := object{
		"schema": rootSchema,
		"roots": []any{
			object{"path": filepath.Join(f.home, "dev"), "mode": "discover", "max_depth": num(5)},
			object{"path": customRoot, "mode": "discover", "max_depth": num(4)},
			object{"path": f.home, "mode": "shallow", "max_depth": num(0)},
			object{"path": filepath.Join(f.home, "Desktop"), "mode": "shallow", "max_depth": num(0)},
			object{"path": filepath.Join(f.home, "Downloads"), "mode": "shallow", "max_depth": num(0)},
			object{"path": filepath.Join(f.home, "Documents"), "mode": "shallow", "max_depth": num(0)},
		},
		"limits": object{"max_files": num(50000), "max_seconds": num(45)},
	}
	legacyBytes := encoded(t, legacyCfg)
	f.write(target, legacyBytes)
	out.Reset()
	errOut.Reset()
	if c := Run(context.Background(), []string{"--config", target, "init-roots", "--migrate"}, &out, &errOut, f.o); c != 0 {
		t.Fatalf("legacy migrate failed: %d %s", c, errOut.String())
	}
	backupPath := filepath.Join(filepath.Dir(target), "roots.previous.json")
	backupBytes, err := os.ReadFile(backupPath)
	if err != nil || string(backupBytes) != legacyBytes {
		t.Fatalf("backup mismatch: %v", err)
	}
	migratedRaw, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	migratedObj := obj(decode(t, string(migratedRaw)))
	if intValue(obj(migratedObj["limits"])["max_files"]) != 50000 || intValue(obj(migratedObj["limits"])["max_seconds"]) != 45 {
		t.Fatalf("custom limits were not preserved: %s", string(migratedRaw))
	}
	foundCustom, foundCustomDevDepth := false, false
	for _, rv := range arr(migratedObj["roots"]) {
		r := obj(rv)
		p := text(r["path"])
		if p == fsDecode(customRoot) {
			foundCustom = true
		}
		if p == fsDecode(filepath.Join(f.home, "dev")) && intValue(r["max_depth"]) == 5 {
			foundCustomDevDepth = true
		}
		for _, noisy := range []string{f.home, filepath.Join(f.home, "Desktop"), filepath.Join(f.home, "Downloads"), filepath.Join(f.home, "Documents")} {
			if p == fsDecode(noisy) {
				t.Fatalf("legacy personal shallow root %q was not removed", p)
			}
		}
	}
	if !foundCustom || !foundCustomDevDepth {
		t.Fatalf("custom roots were not preserved: %s", string(migratedRaw))
	}

	// Re-running migrate must NOT clobber roots.previous.json!
	out.Reset()
	errOut.Reset()
	if c := Run(context.Background(), []string{"--config", target, "init-roots", "--migrate"}, &out, &errOut, f.o); c != 0 {
		t.Fatalf("post-migration idempotent check failed: %d %s", c, errOut.String())
	}
	backupAfter, _ := os.ReadFile(backupPath)
	if string(backupAfter) != legacyBytes {
		t.Fatal("idempotent second migrate clobbered roots.previous.json")
	}

	// Refuse invalid existing config without overwriting.
	badConfig := filepath.Join(f.base, "bad-config", "roots.json")
	f.write(badConfig, `{"schema":"bad"}`)
	out.Reset()
	errOut.Reset()
	if c := Run(context.Background(), []string{"--config", badConfig, "init-roots", "--migrate"}, &out, &errOut, f.o); c != 1 || !strings.Contains(errOut.String(), "Refusing to migrate") {
		t.Fatalf("expected refusal on invalid config: %d %s", c, errOut.String())
	}
	if got, _ := os.ReadFile(badConfig); string(got) != `{"schema":"bad"}` {
		t.Fatal("invalid config was overwritten")
	}

	// Migrate creates multi-level nested config directory via anchored mkdirat (no os.MkdirAll).
	nestedTarget := filepath.Join(f.base, "deep-a", "deep-b", "roots.json")
	out.Reset()
	errOut.Reset()
	if c := Run(context.Background(), []string{"--config", nestedTarget, "init-roots", "--migrate"}, &out, &errOut, f.o); c != 0 {
		t.Fatalf("nested anchored migrate failed: %d %s", c, errOut.String())
	}
	if !exists(nestedTarget) {
		t.Fatal("nested migrated config missing")
	}

	// Lock contention on .roots.lock refuses cleanly without touching roots.json.
	lockAnchor, err := openAnchoredDir(filepath.Dir(target))
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := lockAnchor.lockFile(".roots.lock", *f.o.UID)
	if err != nil {
		lockAnchor.Close()
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	if c := Run(context.Background(), []string{"--config", target, "init-roots", "--migrate"}, &out, &errOut, f.o); c != 1 || !strings.Contains(errOut.String(), "roots lock") {
		unlock()
		lockAnchor.Close()
		t.Fatalf("expected roots lock contention refusal: %d %s", c, errOut.String())
	}
	unlock()
	lockAnchor.Close()

	// Concurrent edit to roots.json before rename must refuse and preserve concurrent edit.
	concConfig := filepath.Join(f.base, "conc-config", "roots.json")
	f.write(concConfig, legacyBytes)
	concOpts := f.o
	concOpts.fault = func(step, name string) error {
		if step == "rename" && name == "roots.json" {
			f.write(concConfig, `{"schema":"agent-artifacts.roots/v1","roots":[{"path":"/concurrent","mode":"shallow","max_depth":0}]}`)
		}
		return nil
	}
	out.Reset()
	errOut.Reset()
	if c := Run(context.Background(), []string{"--config", concConfig, "init-roots", "--migrate"}, &out, &errOut, concOpts); c != 1 || !strings.Contains(errOut.String(), "changed concurrently") {
		t.Fatalf("expected concurrent modification refusal: %d %s", c, errOut.String())
	}
	if got, _ := os.ReadFile(concConfig); !strings.Contains(string(got), "/concurrent") {
		t.Fatalf("concurrent edit was overwritten: %s", string(got))
	}

	// Refuse symlink target and symlink ancestor.
	linkDir := filepath.Join(f.base, "link-dir")
	if err := os.Symlink(filepath.Dir(target), linkDir); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	if c := Run(context.Background(), []string{"--config", filepath.Join(linkDir, "roots.json"), "init-roots", "--migrate"}, &out, &errOut, f.o); c != 1 || !strings.Contains(errOut.String(), "symlink") {
		t.Fatalf("expected symlink ancestor refusal: %d %s", c, errOut.String())
	}
}

func TestCLIScopedProjectScan(t *testing.T) {
	f := newFixture(t)
	devRoot := filepath.Join(f.base, "dev")
	extraRoot := filepath.Join(f.base, "extra-runs")
	repoA := filepath.Join(devRoot, "repo-a")
	nestedRepo := filepath.Join(repoA, "nested-repo")
	nestedInTemp := filepath.Join(repoA, "_temp", "nested-in-temp")
	repoB := filepath.Join(devRoot, "repo-b")
	nonRepoDir := filepath.Join(devRoot, "plain-dir")
	emptyGitRepo := filepath.Join(devRoot, "empty-git-decoy")
	for _, d := range []string{extraRoot, nonRepoDir, filepath.Join(emptyGitRepo, ".git")} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range []string{repoA, nestedRepo, nestedInTemp, repoB} {
		makeGitRepo(t, r)
	}
	f.write(filepath.Join(repoA, "_temp", "a1.png"), "aaa")
	f.write(filepath.Join(nestedInTemp, "inside.png"), "iii")
	f.write(filepath.Join(repoA, "outputs", "o1.png"), "ooo")
	f.write(filepath.Join(nestedRepo, "_temp", "n1.png"), "nnn")
	f.write(filepath.Join(repoB, "_temp", "b1.png"), "bbbb")
	f.write(filepath.Join(extraRoot, "run-1", "out.log"), "ccccc")

	f.o.git = func(ctx context.Context, r string, args []string, input []byte) (gitResult, error) {
		switch args[0] {
		case "ls-files":
			if len(args) > 1 && args[1] == "--others" && r == nestedInTemp {
				return gitResult{output: []byte("inside.png\x00"), code: 0}, nil
			}
			// Simulate outer git index tracking a file inside a nested repo,
			// causing outer `ls-files --others` to recurse into nested-in-temp
			// and return a brand-new .log file (distinct "logs" bundle ID, so
			// mergeProjectScan cannot hide it via ID deduplication):
			// HasGitAncestor must filter this path out of repoA's scoped discovery!
			if len(args) > 1 && args[1] == "--others" && r == repoA {
				return gitResult{output: []byte("_temp/nested-in-temp/only-from-outer-git.log\x00"), code: 0}, nil
			}
			return gitResult{output: nil, code: 0}, nil
		case "rev-parse":
			if len(args) > 1 && args[1] == "--show-toplevel" {
				return gitResult{output: []byte(r + "\n"), code: 0}, nil
			}
			return gitResult{output: []byte(r + "/.git\n"), code: 0}, nil
		case "check-ignore":
			return gitResult{output: nil, code: 1}, nil
		}
		return gitResult{}, nil
	}
	clock := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	f.o.now = func() time.Time { return clock }

	f.configure([]any{
		object{"path": devRoot, "mode": "discover", "max_depth": num(7)},
		object{"path": extraRoot, "mode": "bundles", "max_depth": num(4)},
	}, nil)

	// Refuse --project before any full inventory exists.
	if code, _, errOut := f.run("scan", "--project", repoA); code != 1 || !strings.Contains(errOut, "No full inventory exists") {
		t.Fatalf("expected missing full inventory refusal: %d %s", code, errOut)
	}

	// Run full scan (set mtimes to clock so live age is deterministic).
	for _, fp := range []string{
		filepath.Join(repoA, "_temp", "a1.png"),
		filepath.Join(nestedInTemp, "inside.png"),
		filepath.Join(repoA, "outputs", "o1.png"),
		filepath.Join(nestedRepo, "_temp", "n1.png"),
		filepath.Join(repoB, "_temp", "b1.png"),
		filepath.Join(extraRoot, "run-1", "out.log"),
	} {
		_ = os.Chtimes(fp, clock, clock)
	}
	full := f.scan()
	fullCompletedAt := text(obj(full["scan"])["completed_at"])
	// Verify human-readable list prints unverified hint AND live age after advancing clock 5 days without rescanning!
	clock = clock.Add(5 * 24 * time.Hour)
	if code, listOut, errOut := f.run("list"); code != 0 || !strings.Contains(listOut, "hint:") || !strings.Contains(listOut, "(unverified)") || !strings.Contains(listOut, "age:5d") {
		t.Fatalf("list output missing unverified hint or live age: %d %q %q", code, listOut, errOut)
	}
	var repoBID, nestedID, nestedInTempID, repoAOutputsID, repoATempID string
	for _, bv := range arr(full["bundles"]) {
		b := obj(bv)
		switch text(b["project"]) {
		case fsDecode(repoB):
			repoBID = text(b["id"])
		case fsDecode(nestedRepo):
			nestedID = text(b["id"])
		case fsDecode(nestedInTemp):
			nestedInTempID = text(b["id"])
		case fsDecode(repoA):
			if strings.HasSuffix(text(b["path"]), "/outputs") {
				repoAOutputsID = text(b["id"])
			}
			if strings.HasSuffix(text(b["path"]), "/_temp") {
				repoATempID = text(b["id"])
			}
		}
	}
	if repoBID == "" || nestedID == "" || nestedInTempID == "" || repoAOutputsID == "" || repoATempID == "" {
		t.Fatalf("missing expected initial bundle IDs: %s", encoded(t, full["bundles"]))
	}
	// Verify show recomputes live signals.age_days against o.now() (5 days after scan!).
	if code, showOut, errOut := f.run("show", repoAOutputsID, "--json"); code != 0 {
		t.Fatalf("show failed: %d %s", code, errOut)
	} else {
		shown := obj(decode(t, showOut))
		if intValue(obj(shown["signals"])["age_days"]) != 5 {
			t.Fatalf("show did not recompute live age_days: %s", encoded(t, shown["signals"]))
		}
	}
	for _, id := range []string{repoBID, nestedID, nestedInTempID, repoAOutputsID} {
		if code, _, errOut := f.run("decide", id, "--choice", "keep", "--reason", "Retain "+id); code != 0 {
			t.Fatalf("decide %s failed: %d %s", id, code, errOut)
		}
	}

	// Modify repo-a only (and drop a brand-new .log file inside nested-in-temp
	// whose distinct "logs" bundle ID would survive merge if not filtered by
	// HasGitAncestor!), advance clock, and run scoped scan.
	f.write(filepath.Join(repoA, "_temp", "a2.png"), "dddddd")
	f.write(filepath.Join(nestedInTemp, "only-from-outer-git.log"), "nested-only")
	clock = clock.Add(5 * time.Minute)
	code, out, errOut := f.run("scan", "--project", repoA)
	if code != 0 {
		t.Fatalf("scoped project scan failed: %d %s", code, errOut)
	}
	if !strings.Contains(out, fsDecode(repoA)) {
		t.Fatalf("scoped scan output missing project: %s", out)
	}
	merged, err := readInventory(context.Background(), filepath.Join(f.state, "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, bv := range arr(merged["bundles"]) {
		for _, mv := range arr(obj(bv)["members"]) {
			if strings.Contains(text(obj(mv)["path"]), "only-from-outer-git.log") {
				t.Fatalf("outer scoped Git-first discovery crossed nested .git ancestor boundary: %s", encoded(t, bv))
			}
		}
	}
	if text(obj(merged["scan"])["completed_at"]) != fullCompletedAt {
		t.Fatalf("full scan completed_at changed on scoped scan: got %q want %q", text(obj(merged["scan"])["completed_at"]), fullCompletedAt)
	}
	if text(obj(obj(merged["scan"])["project_scans"])[fsDecode(repoA)]) != timestamp(clock) {
		t.Fatalf("project_scans missing repo-a timestamp: %s", encoded(t, merged["scan"]))
	}
	// Verify repo-a/_temp does NOT contain nested-in-temp/inside.png (walk stopped at nested repo boundary!).
	for _, bv := range arr(merged["bundles"]) {
		b := obj(bv)
		if text(b["id"]) == repoATempID {
			for _, mv := range arr(b["members"]) {
				if strings.Contains(text(obj(mv)["path"]), "nested-in-temp") {
					t.Fatalf("scoped scan walk crossed into nested repo inside _temp: %s", encoded(t, b))
				}
			}
		}
	}
	// Verify repo-b, nested-repo, and nested-in-temp all stayed present and decided!
	foundNested := false
	foundNestedInTemp := false
	for _, bv := range arr(merged["bundles"]) {
		b := obj(bv)
		if text(b["id"]) == repoBID && text(b["review_state"]) != "decided" {
			t.Fatalf("repo-b decision lost after repo-a scoped scan: %s", encoded(t, b))
		}
		if text(b["id"]) == nestedID {
			foundNested = true
			if text(b["review_state"]) != "decided" {
				t.Fatalf("nested-repo decision lost after outer scoped scan: %s", encoded(t, b))
			}
		}
		if text(b["id"]) == nestedInTempID {
			foundNestedInTemp = true
			if text(b["review_state"]) != "decided" {
				t.Fatalf("nested-in-temp decision lost after outer scoped scan: %s", encoded(t, b))
			}
			hasInside := false
			for _, mv := range arr(b["members"]) {
				if strings.HasSuffix(text(obj(mv)["path"]), "/inside.png") {
					hasInside = true
				}
			}
			if !hasInside {
				t.Fatalf("nested-in-temp bundle lost inside.png after outer scoped scan: %s", encoded(t, b))
			}
		}
	}
	if !foundNested {
		t.Fatal("scoped scan of outer repo dropped nested repository bundle")
	}
	if !foundNestedInTemp {
		t.Fatal("scoped scan of outer repo dropped nested-in-temp repository bundle")
	}

	// Partial scoped scan (budget-only max_files=1) must mark containing root incomplete AND preserve unobserved bundles in repo-a!
	f.configure([]any{
		object{"path": devRoot, "mode": "discover", "max_depth": num(7)},
		object{"path": extraRoot, "mode": "bundles", "max_depth": num(4)},
	}, object{"max_files": num(1), "max_seconds": num(30)})
	clock = clock.Add(5 * time.Minute)
	if code, _, errOut := f.run("scan", "--project", repoA); code != 0 {
		t.Fatalf("partial scoped scan failed: %d %s", code, errOut)
	}
	partial, err := readInventory(context.Background(), filepath.Join(f.state, "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	if flag(obj(partial["scan"])["complete"]) {
		t.Fatalf("partial scoped scan left scan.complete=true: %s", encoded(t, partial["scan"]))
	}
	devRootStatus := ""
	for _, rv := range arr(obj(partial["scan"])["roots"]) {
		r := obj(rv)
		if text(r["path"]) == fsDecode(devRoot) {
			devRootStatus = text(r["status"])
		}
	}
	if devRootStatus != "incomplete" {
		t.Fatalf("containing discover root status=%q, want incomplete", devRootStatus)
	}
	foundUnobserved := false
	for _, bv := range arr(partial["bundles"]) {
		b := obj(bv)
		if text(b["id"]) == repoAOutputsID {
			foundUnobserved = true
			if text(b["review_state"]) != "decided" {
				t.Fatalf("unobserved bundle decision was invalidated on partial scoped scan: %s", encoded(t, b))
			}
		}
	}
	if !foundUnobserved {
		t.Fatal("partial scoped scan dropped unobserved bundle for project")
	}

	// Refusal cases for --project (including non-repo dir, empty decoy .git, and symlink .git).
	linkRepo := filepath.Join(devRoot, "repo-link")
	if err := os.Symlink(repoA, linkRepo); err != nil {
		t.Fatal(err)
	}
	symlinkGitRepo := filepath.Join(devRoot, "symlink-git-repo")
	if err := os.MkdirAll(symlinkGitRepo, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(repoA, ".git"), filepath.Join(symlinkGitRepo, ".git")); err != nil {
		t.Fatal(err)
	}
	plainFile := filepath.Join(devRoot, "file.txt")
	f.write(plainFile, "hi")
	for _, tc := range []struct {
		name string
		arg  string
	}{
		{"empty", ""},
		{"relative", "repo-a"},
		{"unclean", repoA + "/."},
		{"outside discover root", extraRoot},
		{"symlink target", linkRepo},
		{"not a directory", plainFile},
		{"not a git repo", nonRepoDir},
		{"empty .git decoy", emptyGitRepo},
		{"symlink .git", symlinkGitRepo},
		{"credentials path", filepath.Join(devRoot, ".ssh")},
	} {
		t.Run("refuse_"+tc.name, func(t *testing.T) {
			if c, _, _ := f.run("scan", "--project="+tc.arg); c != 1 {
				t.Fatalf("expected refusal for %s (%q), got %d", tc.name, tc.arg, c)
			}
		})
	}
}

func TestCLIScopedProjectScanCanonicalizesCaseSpelling(t *testing.T) {
	f := newFixture(t)
	devRoot := filepath.Join(f.base, "dev")
	repo := filepath.Join(devRoot, "MyRepo")
	makeGitRepo(t, repo)
	f.write(filepath.Join(repo, "_temp", "shot.png"), "aaa")

	altCase := filepath.Join(f.base, "DEV", "myrepo")
	infoReal, err1 := os.Stat(repo)
	infoAlt, err2 := os.Stat(altCase)
	if err1 != nil || err2 != nil || !os.SameFile(infoReal, infoAlt) {
		t.Skip("filesystem is case-sensitive")
	}

	f.o.git = func(ctx context.Context, r string, args []string, input []byte) (gitResult, error) {
		switch args[0] {
		case "ls-files":
			return gitResult{output: nil, code: 0}, nil
		case "rev-parse":
			if len(args) > 1 && args[1] == "--show-toplevel" {
				return gitResult{output: []byte(r + "\n"), code: 0}, nil
			}
			return gitResult{output: []byte(r + "/.git\n"), code: 0}, nil
		case "check-ignore":
			return gitResult{output: nil, code: 1}, nil
		}
		return gitResult{}, nil
	}
	f.configure([]any{object{"path": devRoot, "mode": "discover", "max_depth": num(7)}}, nil)
	full := f.scan()
	orig := onlyBundle(t, full)
	origID := text(orig["id"])
	if code, _, errOut := f.run("decide", origID, "--choice", "keep", "--reason", "Retain"); code != 0 {
		t.Fatalf("decide failed: %d %s", code, errOut)
	}

	if code, _, errOut := f.run("scan", "--project", altCase); code != 0 {
		t.Fatalf("different-case scoped scan failed: %d %s", code, errOut)
	}
	merged, err := readInventory(context.Background(), filepath.Join(f.state, "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	after := onlyBundle(t, merged)
	if text(after["id"]) != origID || text(after["path"]) != text(orig["path"]) || text(after["project"]) != text(orig["project"]) || text(after["review_state"]) != "decided" {
		t.Fatalf("case-variant scoped scan did not canonicalize cleanly: got %s want id=%s path=%s", encoded(t, after), origID, text(orig["path"]))
	}
}

func TestCLIDecideLifespanTTLRevisitAndBranch(t *testing.T) {
	f := newFixture(t)
	devRoot := filepath.Join(f.base, "dev")
	repo := filepath.Join(devRoot, "demo-repo")
	makeGitRepo(t, repo)
	f.write(filepath.Join(repo, "_temp", "shot.png"), "aaa")
	clock := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	f.o.now = func() time.Time { return clock }
	f.o.git = func(ctx context.Context, r string, args []string, input []byte) (gitResult, error) {
		switch args[0] {
		case "ls-files":
			return gitResult{output: nil, code: 0}, nil
		case "rev-parse":
			if len(args) > 1 && args[1] == "--show-toplevel" {
				return gitResult{output: []byte(r + "\n"), code: 0}, nil
			}
			if len(args) > 1 && args[1] == "--verify" {
				return gitResult{output: []byte("0123456789abcdef0123456789abcdef01234567\n"), code: 0}, nil
			}
			return gitResult{output: []byte(r + "/.git\n"), code: 0}, nil
		case "symbolic-ref":
			return gitResult{output: []byte("feat/plan-032-demo\n"), code: 0}, nil
		case "check-ignore":
			return gitResult{output: nil, code: 1}, nil
		}
		return gitResult{}, nil
	}
	f.configure([]any{object{"path": devRoot, "mode": "discover", "max_depth": num(6)}}, nil)
	b := onlyBundle(t, f.scan())
	id := text(b["id"])

	// Invalid flag combinations fail with exit code 2.
	for _, args := range [][]string{
		{"decide", id, "--choice", "ephemeral", "--ttl", "7d", "--reason", "bad"},
		{"decide", id, "--choice", "keep", "--revisit", "7d", "--reason", "bad"},
		{"decide", id, "--choice", "keep", "--branch", "--reason", "bad"},
		{"decide", id, "--choice", "task", "--ttl", "0d", "--reason", "bad"},
		{"decide", id, "--choice", "task", "--ttl", "366d", "--reason", "bad"},
		{"decide", id, "--choice", "task", "--ttl", "bad", "--reason", "bad"},
	} {
		if code, _, _ := f.run(args...); code != 2 {
			t.Fatalf("%v returned %d, want 2", args, code)
		}
	}

	// Valid task decision with --ttl 7d --branch captures branch via descriptor-anchored Git.
	if code, _, errOut := f.run("decide", id, "--choice", "task", "--ttl", "7d", "--branch", "--reason", "Active branch verification"); code != 0 {
		t.Fatalf("decide task --branch failed: %d %s", code, errOut)
	}
	code, out, errOut := f.run("show", id, "--json")
	if code != 0 {
		t.Fatalf("show failed: %d %s", code, errOut)
	}
	shown := obj(decode(t, out))
	dec := obj(shown["decision"])
	br := obj(dec["branch"])
	if text(shown["lifecycle_state"]) != "active_task" || text(dec["choice"]) != "task" ||
		text(dec["expires_at"]) != timestamp(clock.Add(7*24*time.Hour)) ||
		text(br["repo"]) != fsDecode(repo) || text(br["branch_name"]) != "feat/plan-032-demo" ||
		text(br["head_oid"]) != "0123456789abcdef0123456789abcdef01234567" {
		t.Fatalf("unexpected task decision with branch: %s", out)
	}

	// Symlinked refs/heads/main inside repo causes --branch to fail closed.
	outsideRef := filepath.Join(f.base, "outside-ref")
	f.write(outsideRef, "0123456789abcdef0123456789abcdef01234567\n")
	if err := os.Symlink(outsideRef, filepath.Join(repo, ".git", "refs", "heads", "main")); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := f.run("decide", id, "--choice", "task", "--branch", "--reason", "Must refuse symlinked ref"); code != 1 || !strings.Contains(errOut, "HEAD ref") {
		t.Fatalf("decide --branch accepted symlinked ref: %d %s", code, errOut)
	}
	_ = os.Remove(filepath.Join(repo, ".git", "refs", "heads", "main"))

	// Valid defer decision with --revisit 24h.
	if code, _, errOut := f.run("decide", id, "--choice", "defer", "--revisit", "24h", "--reason", "Check tomorrow"); code != 0 {
		t.Fatalf("decide defer --revisit failed: %d %s", code, errOut)
	}
	code, out, _ = f.run("show", id, "--json")
	shown = obj(decode(t, out))
	if text(shown["lifecycle_state"]) != "deferred" || text(obj(shown["decision"])["revisit_at"]) != timestamp(clock.Add(24*time.Hour)) {
		t.Fatalf("unexpected defer decision: %s", out)
	}

	// --branch on a bundle outside any Git repository must fail explicitly and write nothing.
	f2 := newFixture(t)
	f2.file("nonrepo/shot.png")
	nonRepoBundle := onlyBundle(t, f2.scan())
	nonRepoID := text(nonRepoBundle["id"])
	beforeDec, _ := os.ReadFile(filepath.Join(f2.state, "decisions.json"))
	if code, _, errOut := f2.run("decide", nonRepoID, "--choice", "task", "--branch", "--reason", "No repo"); code != 1 || !strings.Contains(errOut, "Git repository") {
		t.Fatalf("expected explicit error for --branch on non-repo bundle: %d %s", code, errOut)
	}
	afterDec, _ := os.ReadFile(filepath.Join(f2.state, "decisions.json"))
	if !bytes.Equal(beforeDec, afterDec) {
		t.Fatal("--branch failure on non-repo bundle mutated decisions.json")
	}
}

func TestCLIBatchDecideAndAssessAtomicityAndStdin(t *testing.T) {
	f := newFixture(t)
	clock := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	f.o.now = func() time.Time { return clock }
	f.file("a/one.png")
	f.file("b/two.png")
	f.file("c/baselines/three.png")
	inv := f.scan()
	var idA, digA, idB, digB, idProt string
	for _, bv := range arr(inv["bundles"]) {
		b := obj(bv)
		p := text(b["path"])
		switch {
		case strings.HasSuffix(p, "/a"):
			idA, digA = text(b["id"]), text(b["metadata_digest"])
		case strings.HasSuffix(p, "/b"):
			idB, digB = text(b["id"]), text(b["metadata_digest"])
		case strings.HasSuffix(p, "/c"):
			idProt = text(b["id"])
		}
	}

	// assess --batch atomicity: one bad digest writes zero changes.
	badAssess := filepath.Join(f.base, "bad-assess.json")
	f.write(badAssess, encoded(t, object{
		"schema": assessmentBatchSchema,
		"assessments": []any{
			object{"id": idA, "digest": digA, "purpose": "A", "value": "Low", "recreation": "programmatically-repeatable", "basis": "Script", "evidence_kind": "project-source", "source": "test"},
			object{"id": idB, "digest": "wrong", "purpose": "B", "value": "Low", "recreation": "programmatically-repeatable", "basis": "Script", "evidence_kind": "project-source", "source": "test"},
		},
	}))
	beforeDec, _ := os.ReadFile(filepath.Join(f.state, "decisions.json"))
	if code, _, errOut := f.run("assess", "--batch", badAssess); code != 1 || !strings.Contains(errOut, "Digest mismatch") {
		t.Fatalf("expected batch digest mismatch failure: %d %s", code, errOut)
	}
	afterBad, _ := os.ReadFile(filepath.Join(f.state, "decisions.json"))
	if !bytes.Equal(beforeDec, afterBad) {
		t.Fatal("failed assess --batch mutated decisions.json")
	}

	// assess --stdin succeeds atomically and stores optional suggested_lifespan + suggested_ttl.
	f.o.Stdin = strings.NewReader(encoded(t, object{
		"schema": assessmentBatchSchema,
		"assessments": []any{
			object{"id": idA, "digest": digA, "purpose": "Shot A", "value": "Low", "recreation": "programmatically-repeatable", "basis": "Re-run", "evidence_kind": "project-source", "source": "agent", "suggested_lifespan": "ephemeral"},
			object{"id": idB, "digest": digB, "purpose": "Shot B", "value": "Temp", "recreation": "programmatically-repeatable", "basis": "Re-run", "evidence_kind": "project-source", "source": "agent", "suggested_lifespan": "task", "suggested_ttl": "7d"},
		},
	}))
	if code, out, errOut := f.run("assess", "--stdin"); code != 0 || !strings.Contains(out, `"count": 2`) {
		t.Fatalf("assess --stdin failed: %d %s %s", code, out, errOut)
	}
	f.o.Stdin = nil

	// decide --batch atomicity: protected bundle refusing ephemeral writes zero changes.
	badDecide := filepath.Join(f.base, "bad-decide.json")
	f.write(badDecide, encoded(t, object{
		"schema": decisionBatchSchema,
		"decisions": []any{
			object{"id": idA, "digest": digA, "choice": "ephemeral", "reason": "Temp shot"},
			object{"id": idProt, "choice": "ephemeral", "reason": "Should fail"},
		},
	}))
	beforeDec2, _ := os.ReadFile(filepath.Join(f.state, "decisions.json"))
	if code, _, errOut := f.run("decide", "--batch", badDecide); code != 1 || !strings.Contains(errOut, "keep/defer only") {
		t.Fatalf("expected protected batch refusal: %d %s", code, errOut)
	}
	afterBad2, _ := os.ReadFile(filepath.Join(f.state, "decisions.json"))
	if !bytes.Equal(beforeDec2, afterBad2) {
		t.Fatal("failed decide --batch mutated decisions.json")
	}

	// decide --stdin with legacy cleanup-candidate alias + task TTL succeeds once under lock.
	f.o.Stdin = strings.NewReader(encoded(t, object{
		"schema": decisionBatchSchema,
		"decisions": []any{
			object{"id": idA, "digest": digA, "choice": "cleanup-candidate", "reason": "One-off shot"},
			object{"id": idB, "digest": digB, "choice": "task", "ttl": "14d", "reason": "PR #12"},
		},
	}))
	if code, out, errOut := f.run("decide", "--stdin"); code != 0 || !strings.Contains(out, `"count": 2`) {
		t.Fatalf("decide --stdin failed: %d %s %s", code, out, errOut)
	}
	f.o.Stdin = nil

	// Verify both decisions and prior assessments survived in inventory.json.
	updated, err := readInventory(t.Context(), filepath.Join(f.state, "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, bv := range arr(updated["bundles"]) {
		b := obj(bv)
		switch text(b["id"]) {
		case idA:
			if text(b["lifecycle_state"]) != "purge_ready" || text(obj(b["decision"])["choice"]) != "ephemeral" || text(obj(b["assessment"])["suggested_lifespan"]) != "ephemeral" {
				t.Fatalf("unexpected bundle A: %s", encoded(t, b))
			}
		case idB:
			if text(b["lifecycle_state"]) != "active_task" || text(obj(b["assessment"])["suggested_ttl"]) != "7d" {
				t.Fatalf("unexpected bundle B: %s", encoded(t, b))
			}
		}
	}
}

func TestCLIListFilters(t *testing.T) {
	f := newFixture(t)
	devRoot := filepath.Join(f.base, "dev")
	repoAlpha := filepath.Join(devRoot, "alpha")
	repoBeta := filepath.Join(devRoot, "beta")
	makeGitRepo(t, repoAlpha)
	makeGitRepo(t, repoBeta)

	clock := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	f.o.now = func() time.Time { return clock }

	oldShot := filepath.Join(repoAlpha, "screenshots", "old.png")
	newScript := filepath.Join(repoBeta, "outputs", "probe.py")
	protFile := filepath.Join(repoAlpha, "artifacts", "baselines", "ref.png")
	f.write(oldShot, "old-png")
	f.write(newScript, "new-py")
	f.write(protFile, "ref-png")
	_ = os.Chtimes(oldShot, clock.Add(-10*24*time.Hour), clock.Add(-10*24*time.Hour))
	_ = os.Chtimes(newScript, clock.Add(-2*24*time.Hour), clock.Add(-2*24*time.Hour))
	_ = os.Chtimes(protFile, clock.Add(-1*24*time.Hour), clock.Add(-1*24*time.Hour))

	f.o.git = func(ctx context.Context, r string, args []string, input []byte) (gitResult, error) {
		switch args[0] {
		case "ls-files":
			return gitResult{output: nil, code: 0}, nil
		case "rev-parse":
			if len(args) > 1 && args[1] == "--show-toplevel" {
				return gitResult{output: []byte(r + "\n"), code: 0}, nil
			}
			return gitResult{output: []byte(r + "/.git\n"), code: 0}, nil
		case "check-ignore":
			return gitResult{output: nil, code: 1}, nil
		}
		return gitResult{}, nil
	}
	f.configure([]any{object{"path": devRoot, "mode": "discover", "max_depth": num(6)}}, nil)
	inv := f.scan()
	var idShot, idScript string
	for _, bv := range arr(inv["bundles"]) {
		b := obj(bv)
		if strings.HasSuffix(text(b["path"]), "/screenshots") {
			idShot = text(b["id"])
		}
		if strings.HasSuffix(text(b["path"]), "/outputs") {
			idScript = text(b["id"])
		}
	}
	if idShot == "" || idScript == "" {
		t.Fatalf("missing bundles: %s", encoded(t, inv["bundles"]))
	}
	if code, _, errOut := f.run("decide", idShot, "--choice", "ephemeral", "--reason", "Old shots"); code != 0 {
		t.Fatalf("decide ephemeral failed: %d %s", code, errOut)
	}
	if code, _, errOut := f.run("decide", idScript, "--choice", "task", "--ttl", "7d", "--reason", "Active script"); code != 0 {
		t.Fatalf("decide task failed: %d %s", code, errOut)
	}

	listIDs := func(args ...string) []string {
		t.Helper()
		code, out, errOut := f.run(append([]string{"list", "--json"}, args...)...)
		if code != 0 {
			t.Fatalf("list %v failed: %d %s", args, code, errOut)
		}
		var ids []string
		for _, v := range arr(decode(t, out)) {
			ids = append(ids, text(obj(v)["id"]))
		}
		return ids
	}

	if got := listIDs("--scope", "purge-ready"); len(got) != 1 || got[0] != idShot {
		t.Fatalf("--scope purge-ready: got %v want [%s]", got, idShot)
	}
	if got := listIDs("--scope", "task"); len(got) != 1 || got[0] != idScript {
		t.Fatalf("--scope task: got %v want [%s]", got, idScript)
	}
	if got := listIDs("--scope", "protected"); len(got) != 1 {
		t.Fatalf("--scope protected: got %v want 1", got)
	}
	if got := listIDs("--scope", "all", "--project", "BETA"); len(got) != 1 || got[0] != idScript {
		t.Fatalf("--project BETA: got %v want [%s]", got, idScript)
	}
	if got := listIDs("--scope", "all", "--older-than", "5d"); len(got) != 1 || got[0] != idShot {
		t.Fatalf("--older-than 5d: got %v want [%s]", got, idShot)
	}
	if got := listIDs("--scope", "all", "--category", "scripts"); len(got) != 1 || got[0] != idScript {
		t.Fatalf("--category scripts: got %v want [%s]", got, idScript)
	}
	// Reject invalid filter values with exit code 2.
	for _, args := range [][]string{
		{"list", "--scope", "bogus"},
		{"list", "--category", "bogus"},
		{"list", "--older-than", "7h"},
	} {
		if code, _, _ := f.run(args...); code != 2 {
			t.Fatalf("%v returned %d, want 2", args, code)
		}
	}
}

func TestCLIBatchReadsStdinBeforeAcquiringStateLock(t *testing.T) {
	f := newFixture(t)
	f.file("task/a.png")
	f.scan()

	// 1. With .lock already held, invalid batch stdin fails on JSON parse rather than lock contention.
	unlock, err := lockState(filepath.Join(f.state, ".lock"))
	if err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"decide", "assess"} {
		f.o.Stdin = strings.NewReader("{not-valid-json")
		code, _, errOut := f.run(cmd, "--stdin")
		f.o.Stdin = nil
		if code != 1 || !strings.Contains(errOut, "Cannot read valid JSON from stdin") || strings.Contains(errOut, "state lock") {
			unlock()
			t.Fatalf("%s --stdin under held lock did not read stdin first: code=%d err=%s", cmd, code, errOut)
		}
	}
	unlock()

	// 2. While decide --stdin is blocked reading a stalled pipe, .lock remains unheld for other writers.
	pr, pw := io.Pipe()
	opts := f.o
	opts.Stdin = pr
	done := make(chan int, 1)
	go func() {
		var out, errBuf bytes.Buffer
		done <- Run(context.Background(), []string{"--config", f.config, "--state-dir", f.state, "decide", "--stdin"}, &out, &errBuf, opts)
	}()
	// Give the goroutine a moment to enter readBatchInput on the pipe, then verify .lock is free.
	time.Sleep(30 * time.Millisecond)
	unlock2, err := lockState(filepath.Join(f.state, ".lock"))
	if err != nil {
		_ = pw.Close()
		<-done
		t.Fatalf("stalled stdin held state lock: %v", err)
	}
	unlock2()
	_, _ = pw.Write([]byte(`{"schema":"wrong"}`))
	_ = pw.Close()
	if code := <-done; code != 1 {
		t.Fatalf("expected invalid schema exit 1, got %d", code)
	}
}
