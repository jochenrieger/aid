package artifactscan

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func isolateGitTestEnv(t *testing.T, homeDir string) {
	t.Helper()
	_ = os.MkdirAll(homeDir, 0700)
	t.Setenv("HOME", homeDir)
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
}

func runGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	fakeHome := filepath.Join(filepath.Dir(dir), ".synthetic-git-home")
	_ = os.MkdirAll(fakeHome, 0700)
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	filtered := make([]string, 0, len(os.Environ()))
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.EqualFold(k, "HOME") {
			continue
		}
		filtered = append(filtered, kv)
	}
	cmd.Env = append(sanitizeGitEnv(filtered, filepath.Dir(dir)),
		"HOME="+fakeHome,
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Synthetic",
		"GIT_AUTHOR_EMAIL=synthetic@example.invalid",
		"GIT_COMMITTER_NAME=Synthetic",
		"GIT_COMMITTER_EMAIL=synthetic@example.invalid",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func initTestRepo(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, dir, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("synthetic repo\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, dir, "add", "README.md")
	runGitTest(t, dir, "commit", "-m", "initial")
}

func initSyntheticMainGitDir(t *testing.T, f *fixture, mainRepo string) string {
	t.Helper()
	gitCommon := filepath.Join(mainRepo, ".git")
	if err := os.MkdirAll(filepath.Join(gitCommon, "objects"), 0700); err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(gitCommon, "HEAD"), "ref: refs/heads/main\n")
	return gitCommon
}

func initSyntheticWorktreeAdmin(t *testing.T, f *fixture, gitdir, backPointer string) {
	t.Helper()
	if err := os.MkdirAll(gitdir, 0700); err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(gitdir, "gitdir"), backPointer+"\n")
	f.write(filepath.Join(gitdir, "HEAD"), "ref: refs/heads/feat-wt\n")
	f.write(filepath.Join(gitdir, "commondir"), "../..\n")
}

func runCLI(t *testing.T, f *fixture, args ...string) (int, string, string) {
	t.Helper()
	opts := f.o
	if !anchoredGitSupported() && opts.git == nil {
		opts.git = systemGit
	}
	var out, errOut bytes.Buffer
	fullArgs := append([]string{"--config", f.config, "--state-dir", f.state}, args...)
	code := Run(context.Background(), fullArgs, &out, &errOut, opts)
	return code, out.String(), errOut.String()
}

func loadSavedInventory(t *testing.T, f *fixture) object {
	t.Helper()
	inv, err := readInventory(context.Background(), filepath.Join(f.state, "inventory.json"))
	if err != nil {
		t.Fatalf("readInventory failed: %v", err)
	}
	return inv
}

func findBundleBySuffix(inv object, suffixPath string) object {
	for _, v := range arr(inv["bundles"]) {
		b := obj(v)
		if strings.HasSuffix(text(b["path"]), suffixPath) {
			return b
		}
	}
	return nil
}

func TestAgentTmpLayoutProvenanceDetection(t *testing.T) {
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	devRoot := filepath.Join(f.base, "dev")
	repo := filepath.Join(devRoot, "demo")
	initTestRepo(t, repo)
	f.write(filepath.Join(repo, ".gitignore"), ".agent-tmp/\n")
	runGitTest(t, repo, "add", ".gitignore")
	runGitTest(t, repo, "commit", "-m", "ignore agent-tmp")

	// Create a genuine Git branch matching feat-demo, while leaving unmatched-slug
	// without any Git branch ref (Finding 2: unmatched task slug must not attach branch).
	runGitTest(t, repo, "branch", "feat-demo")
	featOID := runGitTest(t, repo, "rev-parse", "refs/heads/feat-demo")

	// Create all .agent-tmp/ conventions:
	f.write(filepath.Join(repo, ".agent-tmp/ephemeral/run-1/shot.png"), "pngdata")
	f.write(filepath.Join(repo, ".agent-tmp/ephemeral/loose.png"), "pngdata2")
	f.write(filepath.Join(repo, ".agent-tmp/task/feat-demo/evidence.png"), "evidence")
	f.write(filepath.Join(repo, ".agent-tmp/task/unmatched-slug/evidence.png"), "evidence2")
	f.write(filepath.Join(repo, ".agent-tmp/scratch/probe.mjs"), "console.log('hi');")

	f.configure([]any{object{"path": fsDecode(devRoot), "mode": "discover", "max_depth": num(7)}}, nil)
	code, _, errOut := runCLI(t, f, "scan")
	if code != 0 {
		t.Fatalf("scan failed (%d): %s", code, errOut)
	}
	inv := loadSavedInventory(t, f)

	ephemRun := findBundleBySuffix(inv, "/.agent-tmp/ephemeral/run-1")
	if ephemRun == nil {
		t.Fatalf("missing .agent-tmp/ephemeral/run-1 bundle")
	}
	prov := obj(ephemRun["provenance"])
	if text(prov["source"]) != "agent-tmp-layout" || text(prov["declared_lifespan"]) != "ephemeral" || intValue(prov["default_ttl_hours"]) != 24 {
		t.Fatalf("unexpected ephemeral run provenance: %#v", prov)
	}
	if text(obj(ephemRun["signals"])["suggested_lifespan"]) != "ephemeral" {
		t.Fatalf("expected suggested_lifespan ephemeral, got %#v", ephemRun["signals"])
	}

	ephemLoose := findBundleBySuffix(inv, "/.agent-tmp/ephemeral")
	if ephemLoose == nil {
		t.Fatalf("missing .agent-tmp/ephemeral loose file-group bundle")
	}
	if text(obj(ephemLoose["provenance"])["declared_lifespan"]) != "ephemeral" || intValue(obj(ephemLoose["provenance"])["default_ttl_hours"]) != 24 {
		t.Fatalf("unexpected ephemeral loose provenance: %#v", ephemLoose["provenance"])
	}

	taskBundle := findBundleBySuffix(inv, "/.agent-tmp/task/feat-demo")
	if taskBundle == nil {
		t.Fatalf("missing .agent-tmp/task/feat-demo bundle")
	}
	tProv := obj(taskBundle["provenance"])
	if text(tProv["source"]) != "agent-tmp-layout" || text(tProv["declared_lifespan"]) != "task" ||
		intValue(tProv["default_ttl_hours"]) != 168 || text(tProv["branch"]) != "feat-demo" ||
		text(tProv["head_oid"]) != featOID {
		t.Fatalf("unexpected matched task provenance: %#v", tProv)
	}
	if text(obj(taskBundle["signals"])["suggested_lifespan"]) != "task" {
		t.Fatalf("expected suggested_lifespan task, got %#v", taskBundle["signals"])
	}

	unmatchedTask := findBundleBySuffix(inv, "/.agent-tmp/task/unmatched-slug")
	if unmatchedTask == nil {
		t.Fatalf("missing .agent-tmp/task/unmatched-slug bundle")
	}
	uProv := obj(unmatchedTask["provenance"])
	if text(uProv["source"]) != "agent-tmp-layout" || text(uProv["declared_lifespan"]) != "task" {
		t.Fatalf("unexpected unmatched task provenance: %#v", uProv)
	}
	if uProv["branch"] != nil || uProv["head_oid"] != nil {
		t.Fatalf("unmatched task slug must not attach branch or head_oid: %#v", uProv)
	}

	scratchBundle := findBundleBySuffix(inv, "/.agent-tmp/scratch")
	if scratchBundle == nil {
		t.Fatalf("missing .agent-tmp/scratch bundle")
	}
	sProv := obj(scratchBundle["provenance"])
	if text(sProv["source"]) != "agent-tmp-layout" || text(sProv["declared_lifespan"]) != "task" || intValue(sProv["default_ttl_hours"]) != 336 {
		t.Fatalf("unexpected scratch provenance: %#v", sProv)
	}
}

func TestArtifactManifestValidationAndSafetyGates(t *testing.T) {
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	devRoot := filepath.Join(f.base, "dev")
	repo := filepath.Join(devRoot, "manifest-repo")
	initTestRepo(t, repo)

	// 1. Valid manifest inside untracked artifacts folder
	validDir := filepath.Join(repo, "artifacts/valid-run")
	f.write(filepath.Join(validDir, "shot.png"), "png")
	f.write(filepath.Join(validDir, ".artifact.json"), `{
		"schema": "agent-artifacts.provenance/v1",
		"lifespan": "ephemeral",
		"purpose": "390px mobile drawer check for PR #24",
		"branch": "feat/plan-032",
		"ttl_hours": 48
	}`)

	// 2. Oversized manifest (>4096 bytes) -> ignored with warning
	bigDir := filepath.Join(repo, "artifacts/oversized")
	f.write(filepath.Join(bigDir, "shot.png"), "png")
	f.write(filepath.Join(bigDir, ".artifact.json"), `{"schema":"agent-artifacts.provenance/v1","lifespan":"ephemeral","purpose":"`+strings.Repeat("a", 4100)+`"}`)

	// 3. Symlink .artifact.json -> refused and ignored with warning
	symDir := filepath.Join(repo, "artifacts/symlinked")
	f.write(filepath.Join(symDir, "shot.png"), "png")
	outsideManifest := filepath.Join(f.base, "outside-manifest.json")
	f.write(outsideManifest, `{"schema":"agent-artifacts.provenance/v1","lifespan":"ephemeral","purpose":"sneaky"}`)
	if err := os.Symlink(outsideManifest, filepath.Join(symDir, ".artifact.json")); err != nil {
		t.Fatal(err)
	}

	// 4. Unknown field, trailing data, and explicit JSON null fields (Finding 9) -> rejected with warning
	unknownFieldDir := filepath.Join(repo, "artifacts/unknown-field")
	f.write(filepath.Join(unknownFieldDir, "shot.png"), "png")
	f.write(filepath.Join(unknownFieldDir, ".artifact.json"), `{"schema":"agent-artifacts.provenance/v1","lifespan":"ephemeral","purpose":"ok","extra":true}`)

	trailingDir := filepath.Join(repo, "artifacts/trailing")
	f.write(filepath.Join(trailingDir, "shot.png"), "png")
	f.write(filepath.Join(trailingDir, ".artifact.json"), `{"schema":"agent-artifacts.provenance/v1","lifespan":"ephemeral","purpose":"ok"} {}`)

	nullBranchDir := filepath.Join(repo, "artifacts/null-branch")
	f.write(filepath.Join(nullBranchDir, "shot.png"), "png")
	f.write(filepath.Join(nullBranchDir, ".artifact.json"), `{"schema":"agent-artifacts.provenance/v1","lifespan":"task","purpose":"ok","branch":null}`)

	nullTTLDir := filepath.Join(repo, "artifacts/null-ttl")
	f.write(filepath.Join(nullTTLDir, "shot.png"), "png")
	f.write(filepath.Join(nullTTLDir, ".artifact.json"), `{"schema":"agent-artifacts.provenance/v1","lifespan":"ephemeral","purpose":"ok","ttl_hours":null}`)

	// 5. Protected baseline folder with invalid manifest -> NEVER opened, NO warning, NO provenance (Finding 5)
	protDir := filepath.Join(repo, "artifacts/baselines")
	f.write(filepath.Join(protDir, "ref.png"), "png")
	f.write(filepath.Join(protDir, ".artifact.json"), `{not valid json at all!`)

	// 6. Git-tracked bundle with invalid manifest -> NEVER opened, NO warning, NO provenance (Finding 5)
	trackedDir := filepath.Join(repo, "artifacts/tracked-run")
	f.write(filepath.Join(trackedDir, "committed.png"), "png")
	f.write(filepath.Join(trackedDir, ".artifact.json"), `{also malformed json!`)
	runGitTest(t, repo, "add", "artifacts/tracked-run/committed.png")
	runGitTest(t, repo, "commit", "-m", "track committed.png")

	// 7. Custom mode:"protected" root with symlinked .artifact.json -> NEVER opened, NO warning, NO provenance (Finding 5)
	customProtRoot := filepath.Join(f.base, "custom-protected")
	f.write(filepath.Join(customProtRoot, "keep.png"), "png")
	if err := os.Symlink(outsideManifest, filepath.Join(customProtRoot, ".artifact.json")); err != nil {
		t.Fatal(err)
	}

	f.configure([]any{
		object{"path": fsDecode(devRoot), "mode": "discover", "max_depth": num(7)},
		object{"path": fsDecode(customProtRoot), "mode": "protected", "max_depth": num(4)},
	}, nil)
	code, _, errOut := runCLI(t, f, "scan")
	if code != 0 {
		t.Fatalf("scan failed (%d): %s", code, errOut)
	}
	inv := loadSavedInventory(t, f)

	// Scan must still complete cleanly despite invalid manifests (non-fatal warnings only)
	if !flag(obj(inv["scan"])["complete"]) {
		t.Fatalf("invalid manifests must not mark scan incomplete: %#v", inv["scan"])
	}
	warnings := arr(obj(inv["scan"])["warnings"])
	if len(warnings) != 6 {
		t.Fatalf("expected exactly 6 non-fatal warnings for the 6 invalid non-protected manifests, got %d: %#v", len(warnings), warnings)
	}
	// None of the protected bundles may have had .artifact.json opened or warned on (Finding 5)
	for _, wv := range warnings {
		w := text(wv)
		if strings.Contains(w, "baselines") || strings.Contains(w, "tracked-run") || strings.Contains(w, "custom-protected") {
			t.Fatalf("protected bundle manifest was opened and produced warning: %s", w)
		}
	}

	// Valid manifest attached
	vb := findBundleBySuffix(inv, "/artifacts/valid-run")
	if vb == nil {
		t.Fatal("missing valid-run bundle")
	}
	vp := obj(vb["provenance"])
	if text(vp["source"]) != "manifest" || text(vp["declared_lifespan"]) != "ephemeral" ||
		text(vp["purpose"]) != "390px mobile drawer check for PR #24" ||
		text(vp["branch"]) != "feat/plan-032" || intValue(vp["ttl_hours"]) != 48 {
		t.Fatalf("unexpected valid manifest provenance: %#v", vp)
	}
	if text(obj(vb["signals"])["suggested_lifespan"]) != "ephemeral" {
		t.Fatalf("expected suggested_lifespan ephemeral, got %#v", vb["signals"])
	}

	// Invalid manifests ignored (no provenance attached)
	for _, suf := range []string{
		"/artifacts/oversized",
		"/artifacts/symlinked",
		"/artifacts/unknown-field",
		"/artifacts/trailing",
		"/artifacts/null-branch",
		"/artifacts/null-ttl",
	} {
		b := findBundleBySuffix(inv, suf)
		if b == nil {
			t.Fatalf("missing bundle %s", suf)
		}
		if b["provenance"] != nil {
			t.Fatalf("invalid manifest should be ignored for %s, got %#v", suf, b["provenance"])
		}
	}

	// Protected bundles stay protected and publish NO provenance
	for _, suf := range []string{"/artifacts/baselines", "/artifacts/tracked-run", "/custom-protected"} {
		pb := findBundleBySuffix(inv, suf)
		if pb == nil || !flag(pb["protected"]) || pb["provenance"] != nil || bundleAllowsCleanupOrTask(pb) {
			t.Fatalf("protected bundle %s must have protected=true and provenance=nil: %#v", suf, pb)
		}
	}

	// Foreign UID manifest refusal tested directly via readBoundedFileAt
	foreignUID := *f.o.UID + 1
	if _, found, err := readBoundedFileAt(context.Background(), validDir, provenanceManifestFile, foreignUID, maxProvenanceManifestBytes); !found || err == nil || !strings.Contains(err.Error(), "foreign-owned") {
		t.Fatalf("expected foreign-owned refusal, got found=%v err=%v", found, err)
	}
}

func TestRegisterCLIConfinementFlockAndGates(t *testing.T) {
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	devRoot := filepath.Join(f.base, "dev")
	repo := filepath.Join(devRoot, "reg-repo")
	initTestRepo(t, repo)
	runGitTest(t, repo, "branch", "feat/mobile-drawer")
	drawerOID := runGitTest(t, repo, "rev-parse", "refs/heads/feat/mobile-drawer")

	protRoot := filepath.Join(f.home, ".codex/.tmp")
	f.write(filepath.Join(protRoot, "secret.png"), "x")

	shallowRoot := filepath.Join(f.base, "shallow-root")
	f.write(filepath.Join(shallowRoot, "direct.png"), "direct-file")
	f.write(filepath.Join(shallowRoot, "subdir/nested.png"), "nested-file")

	depthZeroRoot := filepath.Join(f.base, "depth-zero")
	f.write(filepath.Join(depthZeroRoot, "flat-bundle/a.png"), "flat")
	f.write(filepath.Join(depthZeroRoot, "deep-bundle/sub/b.png"), "deep")
	f.write(filepath.Join(depthZeroRoot, "a/nested-dir/c.png"), "too-deep")

	f.configure([]any{
		object{"path": fsDecode(devRoot), "mode": "discover", "max_depth": num(7)},
		object{"path": fsDecode(protRoot), "mode": "protected", "max_depth": num(4)},
		object{"path": fsDecode(shallowRoot), "mode": "shallow", "max_depth": num(1)},
		object{"path": fsDecode(depthZeroRoot), "mode": "bundles", "max_depth": num(0)},
	}, nil)

	// Valid untracked artifact directory inside .agent-tmp/ephemeral/ (also tests Finding 8
	// provenance preservation over layout/manifest provenance across rescans).
	targetDir := filepath.Join(repo, ".agent-tmp/ephemeral/verify-run")
	f.write(filepath.Join(targetDir, "shot.png"), "pngbytes")
	f.write(filepath.Join(targetDir, ".artifact.json"), `{"schema":"agent-artifacts.provenance/v1","lifespan":"ephemeral","purpose":"manifest purpose should be overridden by register"}`)

	code, out, errOut := runCLI(t, f, "register", targetDir, "--lifespan", "task", "--purpose", "Mobile drawer verification", "--ttl", "48h", "--branch", "feat/mobile-drawer")
	if code != 0 {
		t.Fatalf("register failed (%d): %s", code, errOut)
	}
	decoded, err := decodeJSON(context.Background(), []byte(out))
	if err != nil {
		t.Fatalf("invalid register JSON output: %v\n%s", err, out)
	}
	res := obj(decoded)
	if !flag(res["registered"]) || flag(res["cleanup_authorized"]) {
		t.Fatalf("unexpected register output: %#v", res)
	}
	regID := text(res["id"])
	if regID == "" {
		t.Fatalf("missing id in register response")
	}

	// Verify atomic publication into decisions.json, inventory.json and report.html
	for _, name := range []string{"decisions.json", "inventory.json", "report.html"} {
		if _, err := os.Stat(filepath.Join(f.state, name)); err != nil {
			t.Fatalf("missing published %s: %v", name, err)
		}
	}
	inv := loadSavedInventory(t, f)
	b := findBundleBySuffix(inv, "/.agent-tmp/ephemeral/verify-run")
	if b == nil || text(b["id"]) != regID {
		t.Fatalf("registered bundle missing in inventory: %#v", b)
	}
	if text(obj(b["assessment"])["evidence_kind"]) != "tool-event" ||
		text(obj(b["assessment"])["suggested_lifespan"]) != "task" ||
		text(obj(b["assessment"])["suggested_ttl"]) != "48h" {
		t.Fatalf("unexpected registered assessment: %#v", b["assessment"])
	}
	if text(obj(b["provenance"])["source"]) != "register" ||
		text(obj(b["provenance"])["declared_lifespan"]) != "task" ||
		text(obj(b["provenance"])["purpose"]) != "Mobile drawer verification" ||
		text(obj(b["provenance"])["branch"]) != "feat/mobile-drawer" ||
		text(obj(b["provenance"])["head_oid"]) != drawerOID ||
		intValue(obj(b["provenance"])["ttl_hours"]) != 48 {
		t.Fatalf("unexpected registered provenance: %#v", b["provenance"])
	}

	// Subsequent full scan MUST preserve registered provenance over both .agent-tmp layout
	// and .artifact.json manifest (Finding 8).
	code, _, errOut = runCLI(t, f, "scan")
	if code != 0 {
		t.Fatalf("scan after register failed: %s", errOut)
	}
	inv2 := loadSavedInventory(t, f)
	b2 := findBundleBySuffix(inv2, "/.agent-tmp/ephemeral/verify-run")
	if b2 == nil ||
		text(obj(b2["provenance"])["source"]) != "register" ||
		text(obj(b2["provenance"])["declared_lifespan"]) != "task" ||
		text(obj(b2["provenance"])["purpose"]) != "Mobile drawer verification" ||
		text(obj(b2["provenance"])["branch"]) != "feat/mobile-drawer" ||
		text(obj(b2["provenance"])["head_oid"]) != drawerOID ||
		intValue(obj(b2["provenance"])["ttl_hours"]) != 48 ||
		text(obj(b2["assessment"])["purpose"]) != "Mobile drawer verification" {
		t.Fatalf("scan did not preserve registered provenance/assessment over layout+manifest: %#v", b2)
	}

	// Finding 1: Shallow root allows direct regular files ONLY (refuses dirs and nested files)
	if code, _, errOut := runCLI(t, f, "register", filepath.Join(shallowRoot, "direct.png"), "--lifespan", "ephemeral", "--purpose", "shallow direct file"); code != 0 {
		t.Fatalf("expected shallow direct file registration to succeed, got code=%d err=%s", code, errOut)
	}
	if code, _, _ := runCLI(t, f, "register", filepath.Join(shallowRoot, "subdir"), "--lifespan", "ephemeral", "--purpose", "shallow dir"); code == 0 {
		t.Fatal("expected refusal for directory inside shallow root")
	}
	if code, _, _ := runCLI(t, f, "register", filepath.Join(shallowRoot, "subdir/nested.png"), "--lifespan", "ephemeral", "--purpose", "shallow nested file"); code == 0 {
		t.Fatal("expected refusal for nested file inside shallow root")
	}

	// Finding 1: Explicit max_depth: 0 is honored (not rewritten to 8)
	if code, _, errOut := runCLI(t, f, "register", filepath.Join(depthZeroRoot, "flat-bundle"), "--lifespan", "ephemeral", "--purpose", "depth 0 flat"); code != 0 {
		t.Fatalf("expected flat dir at depth 0 to register, got code=%d err=%s", code, errOut)
	}
	if code, _, _ := runCLI(t, f, "register", filepath.Join(depthZeroRoot, "deep-bundle"), "--lifespan", "ephemeral", "--purpose", "depth 0 with subdir"); code == 0 {
		t.Fatal("expected refusal for bundle exceeding max_depth 0 due to subdirectory")
	}
	if code, _, _ := runCLI(t, f, "register", filepath.Join(depthZeroRoot, "a/nested-dir"), "--lifespan", "ephemeral", "--purpose", "nested beyond max_depth 0"); code == 0 {
		t.Fatal("expected refusal for nested target exceeding root max_depth 0")
	}

	// Finding 1: Refusal on Git-tracked bundle for ALL lifespans (ephemeral, task, AND keep)
	trackedDir := filepath.Join(repo, "_temp/tracked-dir")
	f.write(filepath.Join(trackedDir, "keep.png"), "tracked")
	runGitTest(t, repo, "add", "_temp/tracked-dir/keep.png")
	runGitTest(t, repo, "commit", "-m", "add tracked")
	for _, ls := range []string{"ephemeral", "task", "keep"} {
		if code, _, errOut := runCLI(t, f, "register", trackedDir, "--lifespan", ls, "--purpose", "bad"); code == 0 {
			t.Fatalf("expected refusal on Git-tracked %s registration", ls)
		} else if !strings.Contains(errOut, "Git-tracked") {
			t.Fatalf("unexpected error for tracked %s refusal: %s", ls, errOut)
		}
	}

	// Finding 1: Case-insensitive volume canonical basename check (Darwin APFS/HFS+)
	if runtime.GOOS == "darwin" {
		altCase := filepath.Join(repo, "README.MD")
		if _, err := os.Lstat(altCase); err == nil {
			if code, _, errOut := runCLI(t, f, "register", altCase, "--lifespan", "ephemeral", "--purpose", "case bypass"); code == 0 {
				t.Fatalf("case-insensitive spelling README.MD bypassed Git-tracked refusal!")
			} else if !strings.Contains(errOut, "Git-tracked") {
				t.Fatalf("expected Git-tracked refusal for README.MD, got: %s", errOut)
			}
		}
	}

	// Finding 1: Refusal to register a Git repository root itself
	if code, _, errOut := runCLI(t, f, "register", repo, "--lifespan", "ephemeral", "--purpose", "repo root"); code == 0 {
		t.Fatalf("expected refusal for registering Git repo root")
	} else if !strings.Contains(errOut, "Git repository root") {
		t.Fatalf("unexpected error for repo root refusal: %s", errOut)
	}

	// Outside configured scan roots
	outsideDir := filepath.Join(f.base, "outside/run")
	f.write(filepath.Join(outsideDir, "a.png"), "x")
	if code, _, _ := runCLI(t, f, "register", outsideDir, "--lifespan", "ephemeral", "--purpose", "outside"); code == 0 {
		t.Fatal("expected refusal for outside-root target")
	}

	// Symlink target
	symTarget := filepath.Join(repo, "_temp/link-run")
	if err := os.Symlink(targetDir, symTarget); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := runCLI(t, f, "register", symTarget, "--lifespan", "ephemeral", "--purpose", "symlink"); code == 0 {
		t.Fatal("expected refusal for symlink target")
	}

	// Protected root target
	if code, _, _ := runCLI(t, f, "register", protRoot, "--lifespan", "ephemeral", "--purpose", "protected"); code == 0 {
		t.Fatal("expected refusal for protected root target")
	}

	// Sensitive path (.env)
	envFile := filepath.Join(repo, ".env.local")
	f.write(envFile, "SECRET=1")
	if code, _, _ := runCLI(t, f, "register", envFile, "--lifespan", "keep", "--purpose", "sensitive"); code == 0 {
		t.Fatal("expected refusal for sensitive .env path")
	}

	// State lock contention
	unlock, err := lockState(filepath.Join(f.state, ".lock"))
	if err != nil {
		t.Fatal(err)
	}
	code, _, errOut = runCLI(t, f, "register", targetDir, "--lifespan", "ephemeral", "--purpose", "locked")
	unlock()
	if code == 0 || !strings.Contains(errOut, "state lock") {
		t.Fatalf("expected flock refusal, got code=%d err=%s", code, errOut)
	}

	// Finding 8: Partial publication failure on register reports decisions-partially-published
	faultFix := newFixture(t)
	faultDev := filepath.Join(faultFix.base, "dev")
	faultRepo := filepath.Join(faultDev, "fault-repo")
	initTestRepo(t, faultRepo)
	faultTarget := filepath.Join(faultRepo, "artifacts/partial-run")
	faultFix.write(filepath.Join(faultTarget, "shot.png"), "png")
	faultFix.configure([]any{object{"path": fsDecode(faultDev), "mode": "discover", "max_depth": num(7)}}, nil)
	if code, _, errOut := runCLI(t, faultFix, "scan"); code != 0 {
		t.Fatalf("initial faultFix scan failed: %s", errOut)
	}
	faultFix.o.fault = func(op, path string) error {
		if op == "rename" && strings.HasSuffix(path, "inventory.json") {
			return fmt.Errorf("injected inventory rename fault")
		}
		return nil
	}
	code, _, errOut = runCLI(t, faultFix, "register", faultTarget, "--lifespan", "ephemeral", "--purpose", "partial publish test")
	if code == 0 || !strings.Contains(errOut, "decisions-partially-published") {
		t.Fatalf("expected non-zero exit with decisions-partially-published, got code=%d err=%s", code, errOut)
	}
}

func TestGitBranchMergedExpiryHelper(t *testing.T) {
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	devRoot := filepath.Join(f.base, "dev")
	repo := filepath.Join(devRoot, "branch-repo")
	initTestRepo(t, repo)

	// 1. feat/merged -> merged into main
	runGitTest(t, repo, "checkout", "-b", "feat/merged")
	f.write(filepath.Join(repo, "merged.txt"), "merged feature\n")
	runGitTest(t, repo, "add", "merged.txt")
	runGitTest(t, repo, "commit", "-m", "feat merged")
	mergedOID := runGitTest(t, repo, "rev-parse", "HEAD")

	// 2. feat/open -> stays unmerged
	runGitTest(t, repo, "checkout", "main")
	runGitTest(t, repo, "checkout", "-b", "feat/open")
	f.write(filepath.Join(repo, "open.txt"), "open feature\n")
	runGitTest(t, repo, "add", "open.txt")
	runGitTest(t, repo, "commit", "-m", "feat open")
	openOID := runGitTest(t, repo, "rev-parse", "HEAD")

	// 3. feat/deleted-merged -> merged into main, then local branch deleted (verified by head_oid)
	runGitTest(t, repo, "checkout", "main")
	runGitTest(t, repo, "checkout", "-b", "feat/deleted-merged")
	f.write(filepath.Join(repo, "deleted-merged.txt"), "deleted after merge\n")
	runGitTest(t, repo, "add", "deleted-merged.txt")
	runGitTest(t, repo, "commit", "-m", "feat deleted merged")
	deletedMergedOID := runGitTest(t, repo, "rev-parse", "HEAD")

	// 4. feat/deleted-unmerged -> never merged, then deleted locally
	runGitTest(t, repo, "checkout", "main")
	runGitTest(t, repo, "checkout", "-b", "feat/deleted-unmerged")
	f.write(filepath.Join(repo, "deleted-unmerged.txt"), "deleted unmerged\n")
	runGitTest(t, repo, "add", "deleted-unmerged.txt")
	runGitTest(t, repo, "commit", "-m", "feat deleted unmerged")
	deletedUnmergedOID := runGitTest(t, repo, "rev-parse", "HEAD")

	// 5. feat/remote-open -> local branch deleted, but remote tracking ref exists & unmerged
	runGitTest(t, repo, "remote", "add", "origin", "https://example.invalid/origin.git")
	runGitTest(t, repo, "checkout", "main")
	runGitTest(t, repo, "checkout", "-b", "feat/remote-open")
	f.write(filepath.Join(repo, "remote-open.txt"), "remote open\n")
	runGitTest(t, repo, "add", "remote-open.txt")
	runGitTest(t, repo, "commit", "-m", "feat remote open")
	remoteOpenOID := runGitTest(t, repo, "rev-parse", "HEAD")
	runGitTest(t, repo, "update-ref", "refs/remotes/origin/feat/remote-open", remoteOpenOID)

	// 6. feat/remote-merged -> local branch deleted, remote tracking ref exists & merged
	runGitTest(t, repo, "checkout", "main")
	runGitTest(t, repo, "checkout", "-b", "feat/remote-merged")
	f.write(filepath.Join(repo, "remote-merged.txt"), "remote merged\n")
	runGitTest(t, repo, "add", "remote-merged.txt")
	runGitTest(t, repo, "commit", "-m", "feat remote merged")
	remoteMergedOID := runGitTest(t, repo, "rev-parse", "HEAD")
	runGitTest(t, repo, "update-ref", "refs/remotes/origin/feat/remote-merged", remoteMergedOID)

	// Switch back to main, merge the merged branches, delete local refs for deleted/remote tests
	runGitTest(t, repo, "checkout", "main")
	runGitTest(t, repo, "merge", "--no-ff", "feat/merged", "-m", "merge feat/merged")
	runGitTest(t, repo, "merge", "--no-ff", "feat/deleted-merged", "-m", "merge feat/deleted-merged")
	runGitTest(t, repo, "merge", "--no-ff", "feat/remote-merged", "-m", "merge feat/remote-merged")
	runGitTest(t, repo, "branch", "-D", "feat/deleted-merged")
	runGitTest(t, repo, "branch", "-D", "feat/deleted-unmerged")
	runGitTest(t, repo, "branch", "-D", "feat/remote-open")
	runGitTest(t, repo, "branch", "-D", "feat/remote-merged")

	// Create artifact bundles for each case
	f.write(filepath.Join(repo, "artifacts/b-merged/shot.png"), "1")
	f.write(filepath.Join(repo, "artifacts/b-deleted-merged/shot.png"), "2")
	f.write(filepath.Join(repo, "artifacts/b-deleted-no-oid/shot.png"), "3")
	f.write(filepath.Join(repo, "artifacts/b-deleted-unmerged-oid/shot.png"), "4")
	f.write(filepath.Join(repo, "artifacts/b-deleted-missing-oid/shot.png"), "5")
	f.write(filepath.Join(repo, "artifacts/b-remote-open/shot.png"), "6")
	f.write(filepath.Join(repo, "artifacts/b-remote-merged/shot.png"), "7")
	f.write(filepath.Join(repo, "artifacts/b-open/shot.png"), "8")
	f.write(filepath.Join(repo, "artifacts/b-main/shot.png"), "9")
	f.write(filepath.Join(repo, "artifacts/b-wrong-repo/shot.png"), "10")

	// Ambiguous default branch repo 1: only "develop"
	ambigRepo := filepath.Join(devRoot, "ambig-repo")
	if err := os.MkdirAll(ambigRepo, 0700); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, ambigRepo, "init", "-b", "develop")
	f.write(filepath.Join(ambigRepo, "README.md"), "develop only\n")
	runGitTest(t, ambigRepo, "add", "README.md")
	runGitTest(t, ambigRepo, "commit", "-m", "init develop")
	f.write(filepath.Join(ambigRepo, "artifacts/b-ambig/shot.png"), "11")

	// Ambiguous default branch repo 2: BOTH main and master without origin/HEAD (Finding 2)
	bothRepo := filepath.Join(devRoot, "both-main-master")
	initTestRepo(t, bothRepo)
	runGitTest(t, bothRepo, "branch", "master")
	runGitTest(t, bothRepo, "branch", "feat/both")
	bothOID := runGitTest(t, bothRepo, "rev-parse", "refs/heads/feat/both")
	f.write(filepath.Join(bothRepo, "artifacts/b-both/shot.png"), "12")

	// Detached HEAD repo (Finding 2)
	detachedRepo := filepath.Join(devRoot, "detached-repo")
	initTestRepo(t, detachedRepo)
	runGitTest(t, detachedRepo, "branch", "feat/detached")
	detOID := runGitTest(t, detachedRepo, "rev-parse", "HEAD")
	runGitTest(t, detachedRepo, "checkout", "--detach", detOID)
	f.write(filepath.Join(detachedRepo, "artifacts/b-detached/shot.png"), "13")

	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	f.o.now = func() time.Time { return now }
	f.configure([]any{object{"path": fsDecode(devRoot), "mode": "discover", "max_depth": num(7)}}, nil)

	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("initial scan failed: %s", errOut)
	}
	inv := loadSavedInventory(t, f)

	ttl30 := 30
	mkDec := func(suffix, decRepo, branchName, headOID string) DecisionInput {
		b := findBundleBySuffix(inv, suffix)
		if b == nil {
			t.Fatalf("missing initial bundle %s", suffix)
		}
		return DecisionInput{
			ID:      text(b["id"]),
			Digest:  text(b["metadata_digest"]),
			Choice:  "task",
			TTLDays: &ttl30,
			Reason:  suffix,
			Branch:  &DecisionBranch{Repo: fsDecode(decRepo), BranchName: branchName, HeadOID: headOID},
		}
	}
	err := ApplyDecisions(context.Background(), ApplyDecisionsRequest{
		ConfigPath: f.config,
		StateDir:   f.state,
		Now:        f.o.now,
		Decisions: []DecisionInput{
			mkDec("/artifacts/b-merged", repo, "feat/merged", mergedOID),
			mkDec("/artifacts/b-deleted-merged", repo, "feat/deleted-merged", deletedMergedOID),
			mkDec("/artifacts/b-deleted-no-oid", repo, "feat/deleted-merged", ""),
			mkDec("/artifacts/b-deleted-unmerged-oid", repo, "feat/deleted-unmerged", deletedUnmergedOID),
			mkDec("/artifacts/b-deleted-missing-oid", repo, "feat/never-existed", "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"),
			mkDec("/artifacts/b-remote-open", repo, "feat/remote-open", remoteOpenOID),
			mkDec("/artifacts/b-remote-merged", repo, "feat/remote-merged", remoteMergedOID),
			mkDec("/artifacts/b-open", repo, "feat/open", openOID),
			mkDec("/artifacts/b-main", repo, "main", ""),
			// Finding 3: mismatched decision.branch.repo pointing to a different repo
			mkDec("/artifacts/b-wrong-repo", ambigRepo, "feat/merged", mergedOID),
			mkDec("/artifacts/b-ambig", ambigRepo, "feat/other", ""),
			mkDec("/artifacts/b-both", bothRepo, "feat/both", bothOID),
			mkDec("/artifacts/b-detached", detachedRepo, "feat/detached", detOID),
		},
	}, f.o)
	if err != nil {
		t.Fatalf("ApplyDecisions failed: %v", err)
	}

	// Re-run scan to evaluate local branch expiry
	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("second scan failed: %s", errOut)
	}
	inv2 := loadSavedInventory(t, f)

	check := func(suffix, wantStatus, wantLifecycle string) {
		t.Helper()
		b := findBundleBySuffix(inv2, suffix)
		if b == nil {
			t.Fatalf("missing %s", suffix)
		}
		if text(b["branch_status"]) != wantStatus || text(b["lifecycle_state"]) != wantLifecycle {
			t.Fatalf("%s: got branch_status=%q lifecycle=%q (reason=%q), want status=%q lifecycle=%q",
				suffix, text(b["branch_status"]), text(b["lifecycle_state"]), text(b["branch_status_reason"]), wantStatus, wantLifecycle)
		}
	}
	check("/artifacts/b-merged", "merged-or-gone", "purge_ready")
	check("/artifacts/b-deleted-merged", "merged-or-gone", "purge_ready")
	check("/artifacts/b-deleted-no-oid", "unknown", "active_task")
	check("/artifacts/b-deleted-unmerged-oid", "unknown", "active_task")
	check("/artifacts/b-deleted-missing-oid", "unknown", "active_task")
	check("/artifacts/b-remote-open", "open", "active_task")
	check("/artifacts/b-remote-merged", "merged-or-gone", "purge_ready")
	check("/artifacts/b-open", "open", "active_task")
	check("/artifacts/b-main", "open", "active_task")
	check("/artifacts/b-wrong-repo", "unknown", "active_task")
	check("/artifacts/b-ambig", "unknown", "active_task")
	check("/artifacts/b-both", "unknown", "active_task")
	check("/artifacts/b-detached", "unknown", "active_task")

	// Finding 3: Replacing a merged-or-gone task decision MUST immediately clear
	// stale branch_status and branch_status_reason so it never inherits purge_ready.
	bMergedNow := findBundleBySuffix(inv2, "/artifacts/b-merged")
	err = ApplyDecisions(context.Background(), ApplyDecisionsRequest{
		ConfigPath: f.config,
		StateDir:   f.state,
		Now:        f.o.now,
		Decisions: []DecisionInput{
			{
				ID:      text(bMergedNow["id"]),
				Digest:  text(bMergedNow["metadata_digest"]),
				Choice:  "task",
				TTLDays: &ttl30,
				Reason:  "reassigned to open branch",
				Branch:  &DecisionBranch{Repo: fsDecode(repo), BranchName: "feat/open", HeadOID: openOID},
			},
		},
	}, f.o)
	if err != nil {
		t.Fatalf("ApplyDecisions replace failed: %v", err)
	}
	inv3 := loadSavedInventory(t, f)
	bReassigned := findBundleBySuffix(inv3, "/artifacts/b-merged")
	if bReassigned["branch_status"] != nil || bReassigned["branch_status_reason"] != nil || text(bReassigned["lifecycle_state"]) != "active_task" {
		t.Fatalf("stale branch_status survived ApplyDecisions replacement: %#v", bReassigned)
	}

	// Also verify CLI decide clears stale branch_status immediately on a merged-or-gone bundle
	bDelMergedNow := findBundleBySuffix(inv3, "/artifacts/b-deleted-merged")
	if text(bDelMergedNow["branch_status"]) != "merged-or-gone" {
		t.Fatalf("expected b-deleted-merged to still be merged-or-gone before CLI decide, got %#v", bDelMergedNow["branch_status"])
	}
	if code, _, errOut := runCLI(t, f, "decide", text(bDelMergedNow["id"]), "--choice", "keep", "--reason", "keep after all"); code != 0 {
		t.Fatalf("CLI decide failed (%d): %s", code, errOut)
	}
	inv4 := loadSavedInventory(t, f)
	bKept := findBundleBySuffix(inv4, "/artifacts/b-deleted-merged")
	if bKept["branch_status"] != nil || bKept["branch_status_reason"] != nil || text(bKept["lifecycle_state"]) != "kept" {
		t.Fatalf("stale branch_status survived CLI decide: %#v", bKept)
	}
}

func TestGitNoLazyFetchAndProtocolHardening(t *testing.T) {
	// Finding 3 & Review v2 Finding 9: sanitizeGitEnv MUST set GIT_NO_LAZY_FETCH=1,
	// GIT_TERMINAL_PROMPT=0, GIT_ALLOW_PROTOCOL=, GIT_OPTIONAL_LOCKS=0, preserve
	// HOME and isolated GIT_CONFIG_GLOBAL=/dev/null + GIT_CONFIG_NOSYSTEM=1, and
	// strip arbitrary GIT_* overrides.
	env := sanitizeGitEnv([]string{
		"PATH=/usr/bin",
		"HOME=/tmp/isolated-home",
		"GIT_ALLOW_PROTOCOL=file:https",
		"GIT_NO_LAZY_FETCH=0",
		"GIT_SSH_COMMAND=evil",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
	}, "/tmp/synthetic-ceiling")
	got := map[string]string{}
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			got[k] = v
		}
	}
	if got["GIT_NO_LAZY_FETCH"] != "1" || got["GIT_TERMINAL_PROMPT"] != "0" || got["GIT_OPTIONAL_LOCKS"] != "0" {
		t.Fatalf("missing required Git hardening env vars: %#v", got)
	}
	if v, ok := got["GIT_ALLOW_PROTOCOL"]; !ok || v != "" {
		t.Fatalf("expected empty GIT_ALLOW_PROTOCOL, got ok=%v val=%q", ok, v)
	}
	if got["HOME"] != "/tmp/isolated-home" || got["GIT_CONFIG_GLOBAL"] != "/dev/null" || got["GIT_CONFIG_NOSYSTEM"] != "1" || got["GIT_CEILING_DIRECTORIES"] != "/tmp/synthetic-ceiling" {
		t.Fatalf("expected isolated HOME/GIT_CONFIG_*/ceiling preservation, got %#v", got)
	}
	if _, leaked := got["GIT_SSH_COMMAND"]; leaked {
		t.Fatalf("expected GIT_SSH_COMMAND to be stripped: %#v", got)
	}
	// Arbitrary non-/dev/null GIT_CONFIG_GLOBAL must still be stripped.
	env2 := sanitizeGitEnv([]string{"GIT_CONFIG_GLOBAL=/etc/evil.gitconfig", "GIT_CONFIG_NOSYSTEM=0"}, "")
	for _, kv := range env2 {
		if strings.HasPrefix(kv, "GIT_CONFIG_GLOBAL=") || strings.HasPrefix(kv, "GIT_CONFIG_NOSYSTEM=") {
			t.Fatalf("arbitrary GIT_CONFIG_* override was not stripped: %s", kv)
		}
	}

	// Partial-clone / promisor repo with missing commit object must NOT lazy-fetch
	// from a local file:// promisor remote and must fail closed to "unknown".
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	upstream := filepath.Join(f.base, "upstream")
	initTestRepo(t, upstream)
	runGitTest(t, upstream, "checkout", "-b", "feat/promisor")
	f.write(filepath.Join(upstream, "promisor.txt"), "promisor content\n")
	runGitTest(t, upstream, "add", "promisor.txt")
	runGitTest(t, upstream, "commit", "-m", "promisor commit")
	promisorOID := runGitTest(t, upstream, "rev-parse", "HEAD")
	runGitTest(t, upstream, "checkout", "main")
	runGitTest(t, upstream, "merge", "--no-ff", "feat/promisor", "-m", "merge promisor")

	devRoot := filepath.Join(f.base, "dev")
	cloneRepo := filepath.Join(devRoot, "partial-clone")
	initTestRepo(t, cloneRepo)
	// Configure cloneRepo as a promisor pointing at upstream, without fetching promisorOID
	runGitTest(t, cloneRepo, "remote", "add", "origin", upstream)
	runGitTest(t, cloneRepo, "config", "remote.origin.promisor", "true")
	runGitTest(t, cloneRepo, "config", "extensions.partialclone", "origin")
	runGitTest(t, cloneRepo, "config", "core.repositoryformatversion", "1")

	ctx := context.Background()
	opts := f.o
	if !anchoredGitSupported() && opts.git == nil {
		opts.git = systemGit
	}
	checker := newBranchExpiryChecker(ctx, opts, 30)
	defer checker.Close()
	status, _ := checker.checkBranch(cloneRepo, "feat/promisor", promisorOID)
	if status != "unknown" {
		t.Fatalf("partial clone with missing promisor commit must fail closed to unknown without lazy fetch, got %q", status)
	}
	// Verify the commit object was NOT fetched into cloneRepo's object database
	cmd := exec.Command("git", "-C", cloneRepo, "cat-file", "-e", promisorOID+"^{commit}")
	cmd.Env = append(sanitizeGitEnv(os.Environ(), f.home), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	if err := cmd.Run(); err == nil {
		t.Fatalf("Git lazy-fetched promisor object %s during branch expiry check!", promisorOID)
	}
}

func TestHarnessProtectionStateDirAndCategoryRouting(t *testing.T) {
	f := newFixture(t)
	devRoot := filepath.Join(f.base, "dev")
	customHarness := filepath.Join(devRoot, "custom-harness-store")
	catHarness := filepath.Join(devRoot, "category-harness-store")
	f.write(filepath.Join(customHarness, "tmp-shot.png"), "harness-data")
	f.write(filepath.Join(catHarness, "cat-shot.png"), "cat-harness-data")

	// Configure ordinary discover root overlapping BOTH custom harness_roots AND category:"harness"
	cfg := object{
		"schema": rootSchema,
		"roots": []any{
			object{"path": fsDecode(devRoot), "mode": "discover", "max_depth": num(7)},
			object{"path": fsDecode(catHarness), "mode": "bundles", "category": "harness", "harness": "custom-cat", "bucket": "cache", "kind": "bucket", "max_depth": num(4)},
		},
		"harness_roots": []any{
			object{"path": fsDecode(customHarness), "harness": "custom-hr", "bucket": "tmp", "kind": "bucket"},
		},
	}
	b, err := encodeJSON(context.Background(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.config, b, 0600); err != nil {
		t.Fatal(err)
	}

	// Finding 4 & 6: Scan succeeds; category:"harness" and harness_roots appear in harness_rollups,
	// NEVER as unprotected bundles; any overlapping discovered path is forced protected:true.
	code, _, errOut := runCLI(t, f, "scan")
	if code != 0 {
		t.Fatalf("scan failed (%d): %s", code, errOut)
	}
	inv := loadSavedInventory(t, f)

	// Verify both custom harness entries are present in harness_rollups as protected
	seenRollup := map[string]bool{}
	for _, rv := range arr(inv["harness_rollups"]) {
		r := obj(rv)
		if !flag(r["protected"]) {
			t.Fatalf("harness rollup must be protected: %#v", r)
		}
		seenRollup[text(r["harness"])+":"+text(r["bucket"])] = true
	}
	if !seenRollup["custom-hr:tmp"] || !seenRollup["custom-cat:cache"] {
		t.Fatalf("missing custom harness rollups: %#v", seenRollup)
	}

	// Verify overlapping bundles (if discovered under devRoot) are forced protected:true
	for _, bv := range arr(inv["bundles"]) {
		bundle := obj(bv)
		p := text(bundle["path"])
		if strings.Contains(p, "custom-harness-store") || strings.Contains(p, "category-harness-store") {
			if !flag(bundle["protected"]) {
				t.Fatalf("bundle overlapping configured harness root MUST be protected: %#v", bundle)
			}
		}
	}

	// Finding 4: register MUST refuse targets inside configured harness_roots and category:"harness"
	for _, target := range []string{
		filepath.Join(customHarness, "tmp-shot.png"),
		filepath.Join(catHarness, "cat-shot.png"),
	} {
		if code, _, _ := runCLI(t, f, "register", target, "--lifespan", "ephemeral", "--purpose", "harness bypass"); code == 0 {
			t.Fatalf("expected register refusal for configured harness path %s", target)
		}
	}

	// Finding 4: --state-dir MUST refuse overlapping a configured harness_roots entry even when
	// that harness root is absent from ordinary roots.
	isolatedHarness := filepath.Join(f.base, "isolated-harness")
	if err := os.MkdirAll(isolatedHarness, 0700); err != nil {
		t.Fatal(err)
	}
	cfg2 := object{
		"schema": rootSchema,
		"roots": []any{
			object{"path": fsDecode(devRoot), "mode": "discover", "max_depth": num(4)},
		},
		"harness_roots": []any{
			object{"path": fsDecode(isolatedHarness), "harness": "isolated", "bucket": "data", "kind": "bucket"},
		},
	}
	b2, _ := encodeJSON(context.Background(), cfg2, true)
	cfg2Path := filepath.Join(f.base, "roots-harness-state.json")
	if err := os.WriteFile(cfg2Path, b2, 0600); err != nil {
		t.Fatal(err)
	}
	badState := filepath.Join(isolatedHarness, "state")
	var out, errBuf bytes.Buffer
	opts := f.o
	if !anchoredGitSupported() && opts.git == nil {
		opts.git = systemGit
	}
	if code := Run(context.Background(), []string{"--config", cfg2Path, "--state-dir", badState, "scan"}, &out, &errBuf, opts); code == 0 {
		t.Fatalf("expected --state-dir inside configured harness_roots to be refused")
	} else if !strings.Contains(errBuf.String(), "harness") && !strings.Contains(errBuf.String(), "protected") {
		t.Fatalf("unexpected error for harness --state-dir refusal: %s", errBuf.String())
	}
}

func TestWorktreeOrphanClassificationNoSubprocess(t *testing.T) {
	f := newFixture(t)
	uid := *f.o.UID
	ctx := context.Background()

	// 1. Registered worktree with absolute paths and verified main Git common dir + admin HEAD/commondir
	mainAbs := filepath.Join(f.base, "main-abs")
	initSyntheticMainGitDir(t, f, mainAbs)
	wtAbs := filepath.Join(f.base, "worktrees/wt-abs")
	gitdirAbs := filepath.Join(mainAbs, ".git/worktrees/wt-abs")
	if err := os.MkdirAll(wtAbs, 0700); err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(wtAbs, ".git"), "gitdir: "+gitdirAbs+"\n")
	initSyntheticWorktreeAdmin(t, f, gitdirAbs, filepath.Join(wtAbs, ".git"))
	if got := classifyWorktreeNoSubprocess(ctx, wtAbs, uid); got != "registered" {
		t.Fatalf("absolute registered worktree: got %q, want registered", got)
	}

	// 2. Registered worktree with Git 2.48+ relative gitdir AND relative back-pointer
	mainRel := filepath.Join(f.base, "main-rel")
	initSyntheticMainGitDir(t, f, mainRel)
	wtRel := filepath.Join(f.base, "worktrees/wt-rel")
	gitdirRel := filepath.Join(mainRel, ".git/worktrees/wt-rel")
	if err := os.MkdirAll(gitdirRel, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(wtRel, 0700); err != nil {
		t.Fatal(err)
	}
	relToGitdir, err := filepath.Rel(wtRel, gitdirRel)
	if err != nil {
		t.Fatal(err)
	}
	relBack, err := filepath.Rel(gitdirRel, filepath.Join(wtRel, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(wtRel, ".git"), "gitdir: "+relToGitdir+"\n")
	initSyntheticWorktreeAdmin(t, f, gitdirRel, relBack)
	if got := classifyWorktreeNoSubprocess(ctx, wtRel, uid); got != "registered" {
		t.Fatalf("relative registered worktree: got %q, want registered", got)
	}

	// 3. Orphaned worktree (target gitdir deleted)
	wtOrphanMissing := filepath.Join(f.base, "worktrees/wt-orphan-missing")
	if err := os.MkdirAll(wtOrphanMissing, 0700); err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(wtOrphanMissing, ".git"), "gitdir: "+filepath.Join(f.base, "gone-repo/.git/worktrees/wt1")+"\n")
	if got := classifyWorktreeNoSubprocess(ctx, wtOrphanMissing, uid); got != "orphaned" {
		t.Fatalf("missing gitdir orphan: got %q, want orphaned", got)
	}

	// 4. Orphaned worktree (back-pointer points elsewhere)
	wtOrphanWrong := filepath.Join(f.base, "worktrees/wt-orphan-wrong")
	gitdirWrong := filepath.Join(mainAbs, ".git/worktrees/wt-wrong")
	if err := os.MkdirAll(wtOrphanWrong, 0700); err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(wtOrphanWrong, ".git"), "gitdir: "+gitdirWrong+"\n")
	initSyntheticWorktreeAdmin(t, f, gitdirWrong, filepath.Join(wtAbs, ".git"))
	if got := classifyWorktreeNoSubprocess(ctx, wtOrphanWrong, uid); got != "orphaned" {
		t.Fatalf("mismatched back-pointer orphan: got %q, want orphaned", got)
	}

	// 5. Unknown: unmounted /Volumes/ target
	wtUnmounted := filepath.Join(f.base, "worktrees/wt-unmounted")
	if err := os.MkdirAll(wtUnmounted, 0700); err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(wtUnmounted, ".git"), "gitdir: /Volumes/SyntheticUnmountedDrive-99999/repo/.git/worktrees/wt1\n")
	if got := classifyWorktreeNoSubprocess(ctx, wtUnmounted, uid); got != "unknown" {
		t.Fatalf("unmounted /Volumes target: got %q, want unknown", got)
	}

	// 6. Unknown: symlinked .git pointer file
	wtSym := filepath.Join(f.base, "worktrees/wt-sym")
	if err := os.MkdirAll(wtSym, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(wtAbs, ".git"), filepath.Join(wtSym, ".git")); err != nil {
		t.Fatal(err)
	}
	if got := classifyWorktreeNoSubprocess(ctx, wtSym, uid); got != "unknown" {
		t.Fatalf("symlink .git: got %q, want unknown", got)
	}

	// 7. Finding 7: Forged admin directory (not under <git-common-dir>/worktrees/<id> with HEAD + objects)
	wtForged := filepath.Join(f.base, "worktrees/wt-forged")
	forgedAdmin := filepath.Join(f.base, "fake-admin/not-worktrees/wt-forged")
	if err := os.MkdirAll(forgedAdmin, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(wtForged, 0700); err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(wtForged, ".git"), "gitdir: "+forgedAdmin+"\n")
	f.write(filepath.Join(forgedAdmin, "gitdir"), filepath.Join(wtForged, ".git")+"\n")
	if got := classifyWorktreeNoSubprocess(ctx, wtForged, uid); got != "unknown" {
		t.Fatalf("forged admin gitdir must be unknown (never registered), got %q", got)
	}

	// 8. Finding 7: Relative back-pointer containing symlink segment before ".."
	// Must NOT be collapsed by filepath.Clean before anchored no-follow traversal!
	wtSymBack := filepath.Join(f.base, "worktrees/wt-sym-back")
	gitdirSymBack := filepath.Join(mainAbs, ".git/worktrees/wt-sym-back")
	if err := os.MkdirAll(gitdirSymBack, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(wtSymBack, 0700); err != nil {
		t.Fatal(err)
	}
	decoyDir := filepath.Join(f.base, "decoy-dir")
	if err := os.MkdirAll(decoyDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(decoyDir, filepath.Join(gitdirSymBack, "sym-hop")); err != nil {
		t.Fatal(err)
	}
	relFromGitdir, err := filepath.Rel(gitdirSymBack, filepath.Join(wtSymBack, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(wtSymBack, ".git"), "gitdir: "+gitdirSymBack+"\n")
	initSyntheticWorktreeAdmin(t, f, gitdirSymBack, "sym-hop/../"+relFromGitdir)
	if got := classifyWorktreeNoSubprocess(ctx, wtSymBack, uid); got != "unknown" {
		t.Fatalf("symlink-before-dotdot back-pointer must be unknown, got %q", got)
	}

	// 9. Review v2 Finding 7: Incomplete admin directory (missing HEAD, missing commondir,
	// or commondir pointing elsewhere) MUST NOT return registered.
	wtMissingHead := filepath.Join(f.base, "worktrees/wt-missing-head")
	gdMissingHead := filepath.Join(mainAbs, ".git/worktrees/wt-missing-head")
	_ = os.MkdirAll(wtMissingHead, 0700)
	_ = os.MkdirAll(gdMissingHead, 0700)
	f.write(filepath.Join(wtMissingHead, ".git"), "gitdir: "+gdMissingHead+"\n")
	f.write(filepath.Join(gdMissingHead, "gitdir"), filepath.Join(wtMissingHead, ".git")+"\n")
	f.write(filepath.Join(gdMissingHead, "commondir"), "../..\n")
	if got := classifyWorktreeNoSubprocess(ctx, wtMissingHead, uid); got != "unknown" {
		t.Fatalf("admin gitdir missing HEAD must be unknown (never registered), got %q", got)
	}

	wtMissingCommon := filepath.Join(f.base, "worktrees/wt-missing-common")
	gdMissingCommon := filepath.Join(mainAbs, ".git/worktrees/wt-missing-common")
	_ = os.MkdirAll(wtMissingCommon, 0700)
	_ = os.MkdirAll(gdMissingCommon, 0700)
	f.write(filepath.Join(wtMissingCommon, ".git"), "gitdir: "+gdMissingCommon+"\n")
	f.write(filepath.Join(gdMissingCommon, "gitdir"), filepath.Join(wtMissingCommon, ".git")+"\n")
	f.write(filepath.Join(gdMissingCommon, "HEAD"), "ref: refs/heads/feat\n")
	if got := classifyWorktreeNoSubprocess(ctx, wtMissingCommon, uid); got != "unknown" {
		t.Fatalf("admin gitdir missing commondir must be unknown (never registered), got %q", got)
	}

	wtWrongCommon := filepath.Join(f.base, "worktrees/wt-wrong-common")
	gdWrongCommon := filepath.Join(mainAbs, ".git/worktrees/wt-wrong-common")
	_ = os.MkdirAll(wtWrongCommon, 0700)
	_ = os.MkdirAll(gdWrongCommon, 0700)
	f.write(filepath.Join(wtWrongCommon, ".git"), "gitdir: "+gdWrongCommon+"\n")
	f.write(filepath.Join(gdWrongCommon, "gitdir"), filepath.Join(wtWrongCommon, ".git")+"\n")
	f.write(filepath.Join(gdWrongCommon, "HEAD"), "ref: refs/heads/feat\n")
	f.write(filepath.Join(gdWrongCommon, "commondir"), filepath.Join(mainRel, ".git")+"\n")
	if got := classifyWorktreeNoSubprocess(ctx, wtWrongCommon, uid); got != "unknown" {
		t.Fatalf("admin gitdir with mismatched commondir must be unknown, got %q", got)
	}

	// 10. Review v3 Finding 7: Malformed worktree HEAD (e.g. "ref: garbage")
	// MUST fail parseGitHead validation and return unknown (never registered).
	wtBadHead := filepath.Join(f.base, "worktrees/wt-bad-head")
	gdBadHead := filepath.Join(mainAbs, ".git/worktrees/wt-bad-head")
	_ = os.MkdirAll(wtBadHead, 0700)
	_ = os.MkdirAll(gdBadHead, 0700)
	f.write(filepath.Join(wtBadHead, ".git"), "gitdir: "+gdBadHead+"\n")
	f.write(filepath.Join(gdBadHead, "gitdir"), filepath.Join(wtBadHead, ".git")+"\n")
	f.write(filepath.Join(gdBadHead, "HEAD"), "ref: garbage\n")
	f.write(filepath.Join(gdBadHead, "commondir"), "../..\n")
	if got := classifyWorktreeNoSubprocess(ctx, wtBadHead, uid); got != "unknown" {
		t.Fatalf("admin gitdir with malformed HEAD 'ref: garbage' must be unknown, got %q", got)
	}
}

func TestHarnessRollupsAgeBucketsExclusionsAndBudgets(t *testing.T) {
	f := newFixture(t)
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	f.o.now = func() time.Time { return now }

	// Populate synthetic harness sub-buckets under f.home + synthetic SharedTemp
	fakeTmp := filepath.Join(f.base, "fake-tmp")
	f.o.SharedTemp = fakeTmp

	setAge := func(p string, daysAgo int) {
		t.Helper()
		ts := now.Add(-time.Duration(daysAgo) * 24 * time.Hour)
		if err := os.Chtimes(p, ts, ts); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Codex .tmp with age buckets + strictly excluded secrets/DBs/WAL/SHM/journal/transcripts
	codexTmp := filepath.Join(f.home, ".codex/.tmp")
	pNew := filepath.Join(codexTmp, "run-new/out.png")
	pMid := filepath.Join(codexTmp, "run-mid/out.png")
	pOld := filepath.Join(codexTmp, "run-old/out.png")
	f.write(pNew, strings.Repeat("a", 100))
	f.write(pMid, strings.Repeat("b", 200))
	f.write(pOld, strings.Repeat("c", 300))
	setAge(pNew, 2)
	setAge(pMid, 15)
	setAge(pOld, 45)
	// Strictly excluded internals including SQLite WAL/SHM/journal variants (Finding 6)
	f.write(filepath.Join(codexTmp, "auth.json"), `{"token":"secret"}`)
	f.write(filepath.Join(codexTmp, "settings.json"), `{}`)
	f.write(filepath.Join(codexTmp, "transcript.jsonl"), `{"msg":"private"}`)
	f.write(filepath.Join(codexTmp, "state.db"), "sqlite")
	f.write(filepath.Join(codexTmp, "state.db-wal"), "wal")
	f.write(filepath.Join(codexTmp, "state.db-shm"), "shm")
	f.write(filepath.Join(codexTmp, "state.db-journal"), "journal")
	f.write(filepath.Join(codexTmp, "cache.sqlite3"), "sqlite3")
	f.write(filepath.Join(codexTmp, "cache.sqlite3-wal"), "wal3")
	f.write(filepath.Join(codexTmp, "cache.sqlite3-shm"), "shm3")
	f.write(filepath.Join(codexTmp, "cache.sqlite3-journal"), "journal3")
	f.write(filepath.Join(codexTmp, "data.sqlite-wal"), "wal2")
	f.write(filepath.Join(codexTmp, "skills/custom/SKILL.md"), "skill")
	f.write(filepath.Join(codexTmp, "plugins/p/index.js"), "plugin")

	// 2. T3 Antigravity brain bucket: only scratch/ and media files outside .system_generated
	agBrain := filepath.Join(f.home, ".t3/userdata/providers/antigravity/prov1/antigravity-acp/brain/conv-1")
	f.write(filepath.Join(agBrain, "shot.png"), strings.Repeat("p", 120))
	f.write(filepath.Join(agBrain, "scratch/probe.py"), strings.Repeat("s", 80))
	f.write(filepath.Join(agBrain, "plan.md"), "excluded non-scratch markdown")
	f.write(filepath.Join(agBrain, ".system_generated/logs/transcript.jsonl"), "excluded transcript")
	f.write(filepath.Join(agBrain, ".system_generated/shot.png"), "excluded system png")

	// 3. T3 worktrees bucket (nested <project>/<wt> layout) with 1 verified registered + 1 orphaned
	mainRepo := filepath.Join(f.base, "real-repo")
	initSyntheticMainGitDir(t, f, mainRepo)
	wtReg := filepath.Join(f.home, ".t3/worktrees/demo/t3-reg")
	wtOrph := filepath.Join(f.home, ".t3/worktrees/demo/t3-orph")
	gitdirReg := filepath.Join(mainRepo, ".git/worktrees/t3-reg")
	f.write(filepath.Join(wtReg, ".git"), "gitdir: "+gitdirReg+"\n")
	initSyntheticWorktreeAdmin(t, f, gitdirReg, filepath.Join(wtReg, ".git"))
	f.write(filepath.Join(wtReg, "work.txt"), strings.Repeat("r", 50))
	f.write(filepath.Join(wtOrph, ".git"), "gitdir: "+filepath.Join(f.base, "deleted/.git/worktrees/t3-orph")+"\n")
	f.write(filepath.Join(wtOrph, "leftover.bin"), strings.Repeat("o", 400))

	// 4. Synthetic shared temp with prefix grouping
	f.write(filepath.Join(fakeTmp, ".aid-cache-1/item.bin"), strings.Repeat("x", 150))
	f.write(filepath.Join(fakeTmp, ".aid-cache-2/item.bin"), strings.Repeat("y", 250))
	f.write(filepath.Join(fakeTmp, "playwright-run1/trace.zip"), strings.Repeat("z", 500))

	code, _, errOut := runCLI(t, f, "scan")
	if code != 0 {
		t.Fatalf("scan failed (%d): %s", code, errOut)
	}
	inv := loadSavedInventory(t, f)

	// Project bundles must NOT contain harness buckets
	for _, bv := range arr(inv["bundles"]) {
		p := text(obj(bv)["path"])
		if strings.Contains(p, "/.codex/") || strings.Contains(p, "/.t3/") {
			t.Fatalf("harness path leaked into project bundles: %s", p)
		}
	}

	rollups := arr(inv["harness_rollups"])
	if len(rollups) != 4 {
		t.Fatalf("expected 4 harness rollups (codex tmp, t3 brain, t3 worktrees, system-temp), got %d: %#v", len(rollups), rollups)
	}
	byKey := map[string]object{}
	for _, rv := range rollups {
		r := obj(rv)
		if !flag(r["protected"]) {
			t.Fatalf("harness rollup MUST be protected: %#v", r)
		}
		byKey[text(r["harness"])+":"+text(r["bucket"])] = r
	}

	// Verify codex:tmp excluded all secrets/DBs/WAL/SHM/journal/transcripts/skills/plugins
	codexR := byKey["codex:tmp"]
	if codexR == nil || intValue(codexR["files"]) != 3 || intValue(codexR["bytes"]) != 600 || !flag(codexR["complete"]) {
		t.Fatalf("codex:tmp unexpected totals (leaked excluded files?): %#v", codexR)
	}
	ages := obj(codexR["age_buckets"])
	if intValue(obj(ages["under_7d"])["bytes"]) != 100 ||
		intValue(obj(ages["days_7_30"])["bytes"]) != 200 ||
		intValue(obj(ages["over_30d"])["bytes"]) != 300 {
		t.Fatalf("codex:tmp age buckets mismatch: %#v", ages)
	}

	// Verify t3:antigravity-brain counted ONLY shot.png (120) + scratch/probe.py (80) = 2 files, 200 bytes
	brainR := byKey["t3:antigravity-brain"]
	if brainR == nil || intValue(brainR["files"]) != 2 || intValue(brainR["bytes"]) != 200 {
		t.Fatalf("t3:antigravity-brain leaked non-media/non-scratch files: %#v", brainR)
	}

	// Verify t3:worktrees classified 1 registered + 1 orphaned
	wtR := byKey["t3:worktrees"]
	if wtR == nil {
		t.Fatal("missing t3:worktrees rollup")
	}
	wt := obj(wtR["worktrees"])
	if intValue(wt["registered"]) != 1 || intValue(wt["orphaned"]) != 1 || intValue(wt["unknown"]) != 0 {
		t.Fatalf("t3:worktrees unexpected counts: %#v", wt)
	}
	if intValue(wt["orphaned_bytes"]) < 400 {
		t.Fatalf("t3:worktrees unexpected orphaned_bytes: %#v", wt)
	}

	// Verify system-temp:shared-tmp grouped .aid-cache-* and playwright-*
	tmpR := byKey["system-temp:shared-tmp"]
	if tmpR == nil || intValue(tmpR["files"]) != 3 || intValue(tmpR["bytes"]) != 900 {
		t.Fatalf("system-temp:shared-tmp unexpected totals: %#v", tmpR)
	}
	topNames := map[string]int{}
	for _, tdv := range arr(tmpR["top_dirs"]) {
		td := obj(tdv)
		topNames[text(td["name"])] = intValue(td["bytes"])
	}
	if topNames["playwright-*"] != 500 || topNames[".aid-cache-*"] != 400 {
		t.Fatalf("shared-tmp prefix grouping mismatch: %#v", topNames)
	}

	// Finding 6: Unreadable subdirectory MUST mark rollup complete:false with warning
	if os.Geteuid() != 0 {
		unreadableDir := filepath.Join(f.base, "unreadable-bucket")
		sub := filepath.Join(unreadableDir, "locked-sub")
		f.write(filepath.Join(sub, "hidden.png"), "hidden")
		if err := os.Chmod(sub, 0000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(sub, 0700) })

		r, ok := collectSingleHarnessBucket(context.Background(), harnessBucketSpec{
			harness: "test",
			bucket:  "unreadable",
			path:    unreadableDir,
			kind:    "bucket",
		}, *f.o.UID, f.o.now, now.Add(30*time.Second))
		if !ok || flag(r["complete"]) || len(arr(r["warnings"])) == 0 {
			t.Fatalf("unreadable harness subdir must set complete=false and emit warning: ok=%v rollup=%#v", ok, r)
		}
	}

	// Finding 6: Incremental directory entry budget stops early and marks complete:false with warning
	boundedDir := filepath.Join(f.base, "bounded-bucket")
	for i := 0; i < 15; i++ {
		f.write(filepath.Join(boundedDir, fmt.Sprintf("f-%02d.png", i)), "x")
	}
	br, ok := collectSingleHarnessBucketWithLimits(context.Background(), harnessBucketSpec{
		harness: "test",
		bucket:  "bounded",
		path:    boundedDir,
		kind:    "bucket",
	}, *f.o.UID, f.o.now, now.Add(30*time.Second), 5, 5)
	if !ok || flag(br["complete"]) || len(arr(br["warnings"])) == 0 || intValue(br["files"]) > 5 {
		t.Fatalf("expected harness budget truncation at <=5 files with complete=false and warning, got ok=%v rollup=%#v", ok, br)
	}
}

func TestReviewV2RegisterNestedRepoCaseRenameAndBundlesDirectFile(t *testing.T) {
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)

	// 1. Review v2 Finding 1: Directory under a bundles root containing a nested
	// Git repository with tracked files (both standalone and nested inside an outer repo)
	// MUST be refused for ephemeral, task, AND keep lifespans.
	outerRepo := filepath.Join(f.base, "outer-repo")
	initTestRepo(t, outerRepo)
	bundlesRoot := filepath.Join(outerRepo, "bundles-root")
	parentBundle := filepath.Join(bundlesRoot, "parent-bundle")
	f.write(filepath.Join(parentBundle, "untracked.png"), "untracked")
	nestedRepo := filepath.Join(parentBundle, "nested-repo")
	initTestRepo(t, nestedRepo)
	f.write(filepath.Join(nestedRepo, "tracked.txt"), "tracked in nested repo\n")
	runGitTest(t, nestedRepo, "add", "tracked.txt")
	runGitTest(t, nestedRepo, "commit", "-m", "track nested file")

	// Also prepare a clean bundles root for Finding 4 (direct file under bundles root).
	cleanBundles := filepath.Join(f.base, "clean-bundles")
	directFile := filepath.Join(cleanBundles, "direct-bundle-shot.png")
	f.write(directFile, "png-direct-bytes")

	// Also prepare a repo under discover root for Finding 2 (case-only rename on macOS).
	devRoot := filepath.Join(f.base, "dev")
	caseRepo := filepath.Join(devRoot, "case-repo")
	initTestRepo(t, caseRepo)
	caseOrig := filepath.Join(caseRepo, "case-target.png")
	f.write(caseOrig, "tracked-png")
	runGitTest(t, caseRepo, "add", "case-target.png")
	runGitTest(t, caseRepo, "commit", "-m", "track case-target.png")

	f.configure([]any{
		object{"path": fsDecode(bundlesRoot), "mode": "bundles", "max_depth": num(7)},
		object{"path": fsDecode(cleanBundles), "mode": "bundles", "max_depth": num(4)},
		object{"path": fsDecode(devRoot), "mode": "discover", "max_depth": num(7)},
	}, nil)

	// Finding 1 assertions:
	for _, ls := range []string{"ephemeral", "task", "keep"} {
		if code, _, errOut := runCLI(t, f, "register", parentBundle, "--lifespan", ls, "--purpose", "nested repo bypass"); code == 0 {
			t.Fatalf("expected refusal registering bundle containing nested Git repo for lifespan=%s", ls)
		} else if !strings.Contains(errOut, "nested Git repository") {
			t.Fatalf("unexpected error for nested Git repo (%s): %s", ls, errOut)
		}
	}

	// Finding 2 assertions (case-only rename on case-insensitive volume, e.g. macOS APFS/HFS+):
	if runtime.GOOS == "darwin" {
		upperPath := filepath.Join(caseRepo, "CASE-TARGET.PNG")
		if err := os.Rename(caseOrig, upperPath); err != nil {
			t.Fatal(err)
		}
		// Verify volume is case-insensitive before asserting case-only rename tracking.
		infoUpper, err1 := os.Lstat(upperPath)
		infoLower, err2 := os.Lstat(caseOrig)
		if err1 == nil && err2 == nil && os.SameFile(infoUpper, infoLower) {
			for _, ls := range []string{"ephemeral", "task", "keep"} {
				if code, _, errOut := runCLI(t, f, "register", upperPath, "--lifespan", ls, "--purpose", "case rename bypass"); code == 0 {
					t.Fatalf("case-only renamed tracked file CASE-TARGET.PNG bypassed register refusal for lifespan=%s", ls)
				} else if !strings.Contains(errOut, "Git-tracked") {
					t.Fatalf("expected Git-tracked refusal for case-only renamed file (%s), got: %s", ls, errOut)
				}
			}
			// Scanner must also classify the case-only renamed file as tracked & protected.
			if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
				t.Fatalf("scan after case-only rename failed: %s", errOut)
			}
			invCase := loadSavedInventory(t, f)
			foundCase := false
			for _, bv := range arr(invCase["bundles"]) {
				b := obj(bv)
				for _, mv := range arr(b["members"]) {
					if strings.HasSuffix(text(obj(mv)["path"]), "/CASE-TARGET.PNG") {
						foundCase = true
						if !flag(b["protected"]) || zero(obj(b["git"])["tracked"]) {
							t.Fatalf("scanner failed to classify case-only renamed file as tracked: %#v", b)
						}
					}
				}
			}
			if !foundCase {
				// Tracked files may be omitted from untracked discovery; verify directly via classifier.
				opts := f.o
				if !anchoredGitSupported() && opts.git == nil {
					opts.git = systemGit
				}
				cl := newClassifier(context.Background(), systemFS{}, time.Now, time.Now(), 30, *f.o.UID, opts.git)
				defer cl.Close()
				counts, _, _, cerr := cl.classify([]any{object{"path": fsDecode(upperPath)}})
				if cerr != nil || intValue(counts["tracked"]) != 1 {
					t.Fatalf("classifier failed to mark case-only renamed file as tracked: counts=%#v err=%v", counts, cerr)
				}
			}
		}
	}

	// Finding 4 assertions: Register a direct file under a bundles root, record a
	// decision, run a full scan, and verify the registration stays active (NOT
	// bundle-absent) with its provenance, assessment, and decision intact.
	code, out, errOut := runCLI(t, f, "register", directFile, "--lifespan", "task", "--purpose", "Direct bundles file")
	if code != 0 {
		t.Fatalf("register direct file under bundles root failed (%d): %s", code, errOut)
	}
	decoded, err := decodeJSON(context.Background(), []byte(out))
	if err != nil {
		t.Fatalf("invalid register JSON: %v", err)
	}
	regID := text(obj(decoded)["id"])
	if regID == "" {
		t.Fatalf("missing registered ID")
	}
	if code, _, errOut := runCLI(t, f, "decide", regID, "--choice", "task", "--reason", "Keep for task", "--ttl", "7d"); code != 0 {
		t.Fatalf("decide on registered bundles direct file failed (%d): %s", code, errOut)
	}
	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("full scan after direct-file bundles register failed (%d): %s", code, errOut)
	}
	inv := loadSavedInventory(t, f)
	var matched object
	for _, bv := range arr(inv["bundles"]) {
		b := obj(bv)
		if text(b["id"]) == regID {
			matched = b
			break
		}
	}
	if matched == nil {
		t.Fatalf("registered direct bundles file ID %s disappeared after full scan; bundles=%#v", regID, inv["bundles"])
	}
	if text(matched["stale_reason"]) != "" || text(matched["review_state"]) != "decided" {
		t.Fatalf("registered direct bundles file became stale after full scan: %#v", matched)
	}
	if text(obj(matched["provenance"])["source"]) != "register" ||
		text(obj(matched["provenance"])["purpose"]) != "Direct bundles file" ||
		text(obj(matched["decision"])["choice"]) != "task" {
		t.Fatalf("registered direct bundles file lost provenance or decision after rescan: %#v", matched)
	}
}

func TestReviewV2AuthoritativeOriginHeadDefaultRef(t *testing.T) {
	// Review v2 Finding 3: When refs/remotes/origin/HEAD resolves unambiguously
	// to refs/remotes/origin/main, a local-only merge into refs/heads/main (NOT
	// present in refs/remotes/origin/main) MUST NEVER transition task bundles
	// to merged-or-gone (on either the existing-branch or deleted-branch head_oid path).
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	devRoot := filepath.Join(f.base, "dev")
	repo := filepath.Join(devRoot, "origin-auth-repo")
	initTestRepo(t, repo)

	baseOID := runGitTest(t, repo, "rev-parse", "HEAD")
	// Set refs/remotes/origin/main at baseOID and refs/remotes/origin/HEAD -> refs/remotes/origin/main
	runGitTest(t, repo, "update-ref", "refs/remotes/origin/main", baseOID)
	runGitTest(t, repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")

	// Branch 1: merged into local main ONLY (still exists locally)
	runGitTest(t, repo, "checkout", "-b", "feat/local-only-open")
	f.write(filepath.Join(repo, "local1.txt"), "local 1\n")
	runGitTest(t, repo, "add", "local1.txt")
	runGitTest(t, repo, "commit", "-m", "local 1")
	oid1 := runGitTest(t, repo, "rev-parse", "HEAD")

	// Branch 2: merged into local main ONLY, then local branch deleted (head_oid path)
	runGitTest(t, repo, "checkout", "main")
	runGitTest(t, repo, "checkout", "-b", "feat/local-only-deleted")
	f.write(filepath.Join(repo, "local2.txt"), "local 2\n")
	runGitTest(t, repo, "add", "local2.txt")
	runGitTest(t, repo, "commit", "-m", "local 2")
	oid2 := runGitTest(t, repo, "rev-parse", "HEAD")

	runGitTest(t, repo, "checkout", "main")
	runGitTest(t, repo, "merge", "--no-ff", "feat/local-only-open", "-m", "merge local1 into local main only")
	runGitTest(t, repo, "merge", "--no-ff", "feat/local-only-deleted", "-m", "merge local2 into local main only")
	runGitTest(t, repo, "branch", "-D", "feat/local-only-deleted")
	localMainHead := runGitTest(t, repo, "rev-parse", "refs/heads/main")

	f.write(filepath.Join(repo, "artifacts/b-local-open/shot.png"), "1")
	f.write(filepath.Join(repo, "artifacts/b-local-deleted/shot.png"), "2")

	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	f.o.now = func() time.Time { return now }
	f.configure([]any{object{"path": fsDecode(devRoot), "mode": "discover", "max_depth": num(7)}}, nil)

	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("initial scan failed: %s", errOut)
	}
	inv := loadSavedInventory(t, f)
	b1 := findBundleBySuffix(inv, "/artifacts/b-local-open")
	b2 := findBundleBySuffix(inv, "/artifacts/b-local-deleted")
	ttl30 := 30
	if err := ApplyDecisions(context.Background(), ApplyDecisionsRequest{
		ConfigPath: f.config,
		StateDir:   f.state,
		Now:        f.o.now,
		Decisions: []DecisionInput{
			{ID: text(b1["id"]), Digest: text(b1["metadata_digest"]), Choice: "task", TTLDays: &ttl30, Reason: "r1", Branch: &DecisionBranch{Repo: fsDecode(repo), BranchName: "feat/local-only-open", HeadOID: oid1}},
			{ID: text(b2["id"]), Digest: text(b2["metadata_digest"]), Choice: "task", TTLDays: &ttl30, Reason: "r2", Branch: &DecisionBranch{Repo: fsDecode(repo), BranchName: "feat/local-only-deleted", HeadOID: oid2}},
		},
	}, f.o); err != nil {
		t.Fatalf("ApplyDecisions failed: %v", err)
	}

	// Scan while origin/main is still at baseOID (local main is ahead):
	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("scan before origin/main update failed: %s", errOut)
	}
	invBefore := loadSavedInventory(t, f)
	got1 := findBundleBySuffix(invBefore, "/artifacts/b-local-open")
	got2 := findBundleBySuffix(invBefore, "/artifacts/b-local-deleted")
	if text(got1["branch_status"]) != "open" || text(got1["lifecycle_state"]) != "active_task" {
		t.Fatalf("local-only merge MUST stay open when absent from origin/main: %#v", got1)
	}
	if text(got2["branch_status"]) != "unknown" || text(got2["lifecycle_state"]) != "active_task" {
		t.Fatalf("deleted local-only merge MUST stay unknown when absent from origin/main: %#v", got2)
	}

	// Advance refs/remotes/origin/main to localMainHead -> now both MUST become merged-or-gone + purge_ready.
	runGitTest(t, repo, "update-ref", "refs/remotes/origin/main", localMainHead)
	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("scan after origin/main update failed: %s", errOut)
	}
	invAfter := loadSavedInventory(t, f)
	after1 := findBundleBySuffix(invAfter, "/artifacts/b-local-open")
	after2 := findBundleBySuffix(invAfter, "/artifacts/b-local-deleted")
	if text(after1["branch_status"]) != "merged-or-gone" || text(after1["lifecycle_state"]) != "purge_ready" {
		t.Fatalf("expected merged-or-gone + purge_ready after origin/main advanced: %#v", after1)
	}
	if text(after2["branch_status"]) != "merged-or-gone" || text(after2["lifecycle_state"]) != "purge_ready" {
		t.Fatalf("expected deleted head_oid merged-or-gone + purge_ready after origin/main advanced: %#v", after2)
	}
}

func TestReviewV2LayoutBranchPreservationAndManifestInheritedValidation(t *testing.T) {
	// Review v2 Finding 5(a) & 5(b):
	// (a) .agent-tmp/task/<branch> scanned while <branch> exists retains verified
	//     branch + head_oid after <branch> is merged and deleted, transitioning to merged-or-gone.
	// (b) .artifact.json omitting "branch" inside .agent-tmp/task/<unmatched-slug>
	//     validates the inherited layout slug and drops it instead of linking an unmatched slug.
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	devRoot := filepath.Join(f.base, "dev")
	repo := filepath.Join(devRoot, "layout-persist-repo")
	initTestRepo(t, repo)
	f.write(filepath.Join(repo, ".gitignore"), ".agent-tmp/\n")
	runGitTest(t, repo, "add", ".gitignore")
	runGitTest(t, repo, "commit", "-m", "ignore agent-tmp")

	// Create branch feat-done with a commit
	runGitTest(t, repo, "checkout", "-b", "feat-done")
	f.write(filepath.Join(repo, "done.txt"), "done\n")
	runGitTest(t, repo, "add", "done.txt")
	runGitTest(t, repo, "commit", "-m", "feat done")
	doneOID := runGitTest(t, repo, "rev-parse", "HEAD")
	runGitTest(t, repo, "checkout", "main")

	// (a) Layout bundle for real branch feat-done
	f.write(filepath.Join(repo, ".agent-tmp/task/feat-done/shot.png"), "png1")
	// (b) Layout bundle for unmatched slug WITH .artifact.json omitting "branch"
	f.write(filepath.Join(repo, ".agent-tmp/task/not-a-real-branch/shot.png"), "png2")
	f.write(filepath.Join(repo, ".agent-tmp/task/not-a-real-branch/.artifact.json"), `{
		"schema": "agent-artifacts.provenance/v1",
		"lifespan": "task",
		"purpose": "manifest omitting branch should not attach unmatched layout slug"
	}`)

	f.configure([]any{object{"path": fsDecode(devRoot), "mode": "discover", "max_depth": num(7)}}, nil)

	// Scan 1: feat-done exists -> records branch + head_oid; not-a-real-branch drops inherited slug.
	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("scan 1 failed: %s", errOut)
	}
	inv1 := loadSavedInventory(t, f)
	bDone1 := findBundleBySuffix(inv1, "/.agent-tmp/task/feat-done")
	if bDone1 == nil || text(obj(bDone1["provenance"])["branch"]) != "feat-done" || text(obj(bDone1["provenance"])["head_oid"]) != doneOID || text(bDone1["branch_status"]) != "open" {
		t.Fatalf("scan 1 feat-done mismatch: %#v", bDone1)
	}
	bUnmatched := findBundleBySuffix(inv1, "/.agent-tmp/task/not-a-real-branch")
	if bUnmatched == nil || text(obj(bUnmatched["provenance"])["source"]) != "manifest" || obj(bUnmatched["provenance"])["branch"] != nil {
		t.Fatalf("manifest omitting branch must not attach unmatched layout slug: %#v", bUnmatched)
	}

	// Merge feat-done into main and delete feat-done locally
	runGitTest(t, repo, "merge", "--no-ff", "feat-done", "-m", "merge feat-done")
	runGitTest(t, repo, "branch", "-D", "feat-done")

	// Scan 2: feat-done ref is gone, MUST preserve prior verified branch + head_oid and mark merged-or-gone!
	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("scan 2 failed: %s", errOut)
	}
	inv2 := loadSavedInventory(t, f)
	bDone2 := findBundleBySuffix(inv2, "/.agent-tmp/task/feat-done")
	if bDone2 == nil ||
		text(obj(bDone2["provenance"])["branch"]) != "feat-done" ||
		text(obj(bDone2["provenance"])["head_oid"]) != doneOID ||
		text(bDone2["branch_status"]) != "merged-or-gone" {
		t.Fatalf("scan 2 lost verified layout branch/head_oid or failed merged-or-gone transition: %#v", bDone2)
	}
}

func TestReviewV2HarnessDiscoveryPartialCoverageAndUnreadableConfiguredBucket(t *testing.T) {
	// Review v2 Finding 6:
	// 1. Provider discovery entry cap, read error, and expired deadline emit complete:false rollup + warning.
	// 2. Unreadable configured harness bucket emits complete:false rollup + warning instead of silent omission.
	f := newFixture(t)
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	f.o.now = func() time.Time { return now }
	uid := *f.o.UID
	ctx := context.Background()

	// 1a. Provider discovery cap: 3 providers with maxProviders=2
	agCap := filepath.Join(f.base, "ag-providers-cap")
	for _, name := range []string{"prov-a", "prov-b", "prov-c"} {
		f.write(filepath.Join(agCap, name, "antigravity-acp/brain/conv-1/shot.png"), "x")
	}
	specs, partial := discoverAntigravityBrainBuckets(ctx, agCap, uid, f.o.now, now.Add(30*time.Second), 2)
	if len(specs) != 2 || partial == nil || flag(partial["complete"]) || len(arr(partial["warnings"])) == 0 {
		t.Fatalf("expected 2 discovered specs + complete:false partial rollup on cap, got specs=%d partial=%#v", len(specs), partial)
	}

	// 1b. Provider discovery expired deadline
	_, partialExpired := discoverAntigravityBrainBuckets(ctx, agCap, uid, f.o.now, now.Add(-time.Second), 10)
	if partialExpired == nil || flag(partialExpired["complete"]) || len(arr(partialExpired["warnings"])) == 0 {
		t.Fatalf("expected complete:false partial rollup on expired deadline, got %#v", partialExpired)
	}

	// 1c. Unreadable providers directory + 2. Unreadable configured harness bucket
	if os.Geteuid() != 0 {
		agUnreadable := filepath.Join(f.base, "ag-providers-locked")
		if err := os.MkdirAll(agUnreadable, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(agUnreadable, 0000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(agUnreadable, 0700) })
		_, partialLocked := discoverAntigravityBrainBuckets(ctx, agUnreadable, uid, f.o.now, now.Add(30*time.Second), 10)
		if partialLocked == nil || flag(partialLocked["complete"]) || len(arr(partialLocked["warnings"])) == 0 {
			t.Fatalf("expected complete:false partial rollup for unreadable providers dir, got %#v", partialLocked)
		}

		// Configured harness_roots entry that is unreadable MUST still appear in harness_rollups with complete:false
		devRoot := filepath.Join(f.base, "dev")
		_ = os.MkdirAll(devRoot, 0700)
		lockedBucket := filepath.Join(f.base, "locked-configured-harness")
		if err := os.MkdirAll(lockedBucket, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(lockedBucket, 0000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(lockedBucket, 0700) })

		cfg := object{
			"schema": rootSchema,
			"roots": []any{
				object{"path": fsDecode(devRoot), "mode": "discover", "max_depth": num(4)},
			},
			"harness_roots": []any{
				object{"path": fsDecode(lockedBucket), "harness": "custom-locked", "bucket": "cache", "kind": "bucket"},
			},
		}
		rawCfg, _ := encodeJSON(ctx, cfg, true)
		if err := os.WriteFile(f.config, rawCfg, 0600); err != nil {
			t.Fatal(err)
		}
		if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
			t.Fatalf("scan with unreadable configured harness bucket failed (%d): %s", code, errOut)
		}
		inv := loadSavedInventory(t, f)
		var lockedRollup object
		for _, rv := range arr(inv["harness_rollups"]) {
			r := obj(rv)
			if text(r["harness"]) == "custom-locked" && text(r["bucket"]) == "cache" {
				lockedRollup = r
				break
			}
		}
		if lockedRollup == nil || !flag(lockedRollup["protected"]) || flag(lockedRollup["complete"]) || len(arr(lockedRollup["warnings"])) == 0 {
			t.Fatalf("unreadable configured harness bucket MUST emit protected complete:false rollup with warning, got %#v", lockedRollup)
		}
	}
}

func TestReviewV2RegisterStructuredPartialPublicationError(t *testing.T) {
	// Review v2 Finding 8: runRegister must preserve the typed *PublicationError
	// (including SupersededInventory) for errors.As while still matching errors.Is(err, ErrPartialPublication).
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	devRoot := filepath.Join(f.base, "dev")
	repo := filepath.Join(devRoot, "pub-repo")
	initTestRepo(t, repo)
	target := filepath.Join(repo, "artifacts/pub-run")
	f.write(filepath.Join(target, "shot.png"), "png")
	f.configure([]any{object{"path": fsDecode(devRoot), "mode": "discover", "max_depth": num(7)}}, nil)

	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("initial scan failed: %s", errOut)
	}

	ctx := context.Background()
	c, err := loadConfig(ctx, f.config, f.home)
	if err != nil {
		t.Fatal(err)
	}
	stateAnchor, err := openAnchoredDir(f.state)
	if err != nil {
		t.Fatal(err)
	}
	defer stateAnchor.Close()
	decisions, prevDecRaw, hadPrevDec, err := readDecisionsAnchored(ctx, stateAnchor, *f.o.UID)
	if err != nil {
		t.Fatal(err)
	}
	inventory, invInfo, invExists, err := readInventoryAnchored(ctx, stateAnchor, *f.o.UID)
	if err != nil || !invExists || invInfo == nil {
		t.Fatalf("expected existing inventory with FileInfo, err=%v exists=%v info=%v", err, invExists, invInfo)
	}
	opts := f.o
	if !anchoredGitSupported() && opts.git == nil {
		opts.git = systemGit
	}
	if opts.now == nil {
		opts.now = time.Now
	}
	if opts.fs == nil {
		opts.fs = systemFS{}
	}
	opts.fault = func(op, path string) error {
		if op == "rename" && strings.HasSuffix(path, "inventory.json") {
			return fmt.Errorf("injected inventory rename failure")
		}
		return nil
	}
	opts.publish = func(ctx context.Context, p string, b []byte) error {
		return stateAnchor.atomicWriteChecked(ctx, filepath.Base(p), b, opts.fault, nil)
	}
	args, err := parseArgs([]string{"register", target, "--lifespan", "ephemeral", "--purpose", "structured partial publication"})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	regErr := runRegister(ctx, args, c, f.state, inventory, decisions, invInfo, prevDecRaw, hadPrevDec, &out, opts)
	if regErr == nil {
		t.Fatal("expected partial publication error from runRegister")
	}
	if !errors.Is(regErr, ErrPartialPublication) {
		t.Fatalf("expected errors.Is(err, ErrPartialPublication), got %v", regErr)
	}
	var pubErr *PublicationError
	if !errors.As(regErr, &pubErr) {
		t.Fatalf("expected errors.As(err, &pubErr) to succeed, got %v", regErr)
	}
	if !pubErr.DecisionsCommitted || pubErr.InventoryCommitted || pubErr.Failed != "inventory.json" {
		t.Fatalf("unexpected PublicationError fields: %+v", pubErr)
	}
	if pubErr.SupersededInventory == nil || !os.SameFile(pubErr.SupersededInventory, invInfo) {
		t.Fatalf("expected PublicationError.SupersededInventory to match prior invInfo, got %v", pubErr.SupersededInventory)
	}
}

func TestReviewV3DefaultRefFailClosedDirectAndLookupError(t *testing.T) {
	// Review v3 Finding 1:
	// 1. Direct (non-symbolic) refs/remotes/origin/HEAD must fail closed to "unknown"
	//    instead of falling back to local main and expiring on an unpushed local merge.
	// 2. A lookup error on symbolic-ref refs/remotes/origin/HEAD must fail closed to
	//    "unknown" instead of falling back to local main.
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	devRoot := filepath.Join(f.base, "dev")
	repo := filepath.Join(devRoot, "direct-origin-head")
	initTestRepo(t, repo)

	baseOID := runGitTest(t, repo, "rev-parse", "HEAD")
	// Create a direct (non-symbolic) refs/remotes/origin/HEAD at baseOID
	runGitTest(t, repo, "update-ref", "refs/remotes/origin/HEAD", baseOID)

	// Merge feat/local-merged into local main ONLY
	runGitTest(t, repo, "checkout", "-b", "feat/local-merged")
	f.write(filepath.Join(repo, "f.txt"), "feature\n")
	runGitTest(t, repo, "add", "f.txt")
	runGitTest(t, repo, "commit", "-m", "feat commit")
	featOID := runGitTest(t, repo, "rev-parse", "HEAD")
	runGitTest(t, repo, "checkout", "main")
	runGitTest(t, repo, "merge", "--no-ff", "feat/local-merged", "-m", "merge locally")

	f.write(filepath.Join(repo, "artifacts/b-direct-head/shot.png"), "png")
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	f.o.now = func() time.Time { return now }
	f.configure([]any{object{"path": fsDecode(devRoot), "mode": "discover", "max_depth": num(7)}}, nil)

	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("scan 1 failed: %s", errOut)
	}
	inv := loadSavedInventory(t, f)
	b := findBundleBySuffix(inv, "/artifacts/b-direct-head")
	ttl30 := 30
	if err := ApplyDecisions(context.Background(), ApplyDecisionsRequest{
		ConfigPath: f.config,
		StateDir:   f.state,
		Now:        f.o.now,
		Decisions: []DecisionInput{
			{ID: text(b["id"]), Digest: text(b["metadata_digest"]), Choice: "task", TTLDays: &ttl30, Reason: "direct head test", Branch: &DecisionBranch{Repo: fsDecode(repo), BranchName: "feat/local-merged", HeadOID: featOID}},
		},
	}, f.o); err != nil {
		t.Fatalf("ApplyDecisions failed: %v", err)
	}
	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("scan 2 failed: %s", errOut)
	}
	inv2 := loadSavedInventory(t, f)
	got := findBundleBySuffix(inv2, "/artifacts/b-direct-head")
	if text(got["branch_status"]) != "unknown" || text(got["lifecycle_state"]) != "active_task" {
		t.Fatalf("direct refs/remotes/origin/HEAD must fail closed to unknown + active_task, got %#v", got)
	}

	// Part 2: Remove refs/remotes/origin/HEAD, but inject a lookup error on symbolic-ref
	// refs/remotes/origin/HEAD and verify branchExpiryChecker fails closed to "unknown".
	runGitTest(t, repo, "update-ref", "-d", "refs/remotes/origin/HEAD")
	opts := f.o
	opts.git = func(ctx context.Context, r string, args []string, input []byte) (gitResult, error) {
		if len(args) >= 3 && args[0] == "symbolic-ref" && args[2] == "refs/remotes/origin/HEAD" {
			return gitResult{}, fmt.Errorf("injected symbolic-ref I/O failure")
		}
		return systemGit(ctx, r, args, input)
	}
	checker := newBranchExpiryChecker(context.Background(), opts, 30)
	defer checker.Close()
	status, _ := checker.checkBranch(repo, "feat/local-merged", featOID)
	if status != "unknown" {
		t.Fatalf("origin/HEAD lookup error must fail closed to unknown (never merged-or-gone), got %q", status)
	}
}

func TestReviewV3APFSUnicodeNormalizationTrackedAlias(t *testing.T) {
	// Review v3 Finding 2: On macOS APFS, tracking NFC café.png and passing NFD
	// cafe\u0301.png MUST be detected as Git-tracked by both register and classifier.
	if runtime.GOOS != "darwin" {
		t.Skip("APFS Unicode normalization alias test applies on macOS")
	}
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	devRoot := filepath.Join(f.base, "dev")
	repo := filepath.Join(devRoot, "unicode-repo")
	initTestRepo(t, repo)

	nfcName := "caf\u00e9.png"
	nfdName := "cafe\u0301.png"
	nfcPath := filepath.Join(repo, nfcName)
	nfdPath := filepath.Join(repo, nfdName)
	f.write(nfcPath, "tracked-unicode-png")
	runGitTest(t, repo, "add", nfcName)
	runGitTest(t, repo, "commit", "-m", "track NFC cafe.png")

	infoNFC, err1 := os.Lstat(nfcPath)
	infoNFD, err2 := os.Lstat(nfdPath)
	if err1 != nil || err2 != nil || !os.SameFile(infoNFC, infoNFD) {
		t.Skip("filesystem does not normalize NFC/NFD aliases to the same inode")
	}

	f.configure([]any{object{"path": fsDecode(devRoot), "mode": "discover", "max_depth": num(7)}}, nil)
	for _, ls := range []string{"ephemeral", "task", "keep"} {
		if code, _, errOut := runCLI(t, f, "register", nfdPath, "--lifespan", ls, "--purpose", "unicode alias bypass"); code == 0 {
			t.Fatalf("NFD alias %q bypassed Git-tracked refusal for lifespan=%s", nfdName, ls)
		} else if !strings.Contains(errOut, "Git-tracked") {
			t.Fatalf("expected Git-tracked refusal for NFD alias (%s), got: %s", ls, errOut)
		}
	}

	opts := f.o
	if !anchoredGitSupported() && opts.git == nil {
		opts.git = systemGit
	}
	cl := newClassifier(context.Background(), systemFS{}, time.Now, time.Now(), 30, *f.o.UID, opts.git)
	defer cl.Close()
	counts, _, _, err := cl.classify([]any{object{"path": fsDecode(nfdPath)}})
	if err != nil || intValue(counts["tracked"]) != 1 {
		t.Fatalf("classifier failed to classify NFD alias as tracked: counts=%#v err=%v", counts, err)
	}
}

func TestReviewV3NestedRepoPreflightBudget(t *testing.T) {
	// Review v3 Finding 3: containsNestedGitRepo must read incrementally and
	// fail closed cleanly when entry or time budget is exceeded.
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	bundlesRoot := filepath.Join(f.base, "budget-bundles")
	bigBundle := filepath.Join(bundlesRoot, "big-dir")
	for i := 0; i < 20; i++ {
		f.write(filepath.Join(bigBundle, fmt.Sprintf("item-%02d.png", i)), "x")
	}

	anchor, err := openAnchoredDir(bigBundle)
	if err != nil {
		t.Fatal(err)
	}
	defer anchor.Close()

	// Entry budget exceeded
	_, _, err = containsNestedGitRepo(context.Background(), anchor, "", 0, 4, *f.o.UID, &nestedRepoBudget{
		maxEntries: 5,
	})
	if err == nil || !strings.Contains(err.Error(), "entry budget") {
		t.Fatalf("expected entry budget error from containsNestedGitRepo, got %v", err)
	}

	// Time budget exceeded
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	_, _, err = containsNestedGitRepo(context.Background(), anchor, "", 0, 4, *f.o.UID, &nestedRepoBudget{
		deadline: now.Add(-time.Second),
		now:      func() time.Time { return now },
	})
	if err == nil || !strings.Contains(err.Error(), "time budget") {
		t.Fatalf("expected time budget error from containsNestedGitRepo, got %v", err)
	}

	// End-to-end register honors configured max_files budget on preflight
	f.configure([]any{object{"path": fsDecode(bundlesRoot), "mode": "bundles", "max_depth": num(4)}}, object{"max_files": num(5)})
	if code, _, errOut := runCLI(t, f, "register", bigBundle, "--lifespan", "ephemeral", "--purpose", "over budget"); code == 0 {
		t.Fatalf("expected register refusal when preflight exceeds max_files budget")
	} else if !strings.Contains(errOut, "entry budget") {
		t.Fatalf("unexpected error for preflight budget refusal: %s", errOut)
	}
}

func TestReviewV3CaseDifferingBundlesRootAndInnerDiscoverFile(t *testing.T) {
	// Review v3 Finding 4(a) & 4(b):
	// (a) Direct file under a differently-cased bundles root config on macOS
	//     survives full scan without becoming bundle-absent.
	// (b) Registering an individual file inside .agent-tmp/task/<slug> is cleanly
	//     refused so it never writes an orphan files ID that disappears on rescan.
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	devRoot := filepath.Join(f.base, "dev")
	repo := filepath.Join(devRoot, "inner-file-repo")
	initTestRepo(t, repo)
	f.write(filepath.Join(repo, ".gitignore"), ".agent-tmp/\n")
	runGitTest(t, repo, "add", ".gitignore")
	runGitTest(t, repo, "commit", "-m", "ignore agent-tmp")
	innerTaskFile := filepath.Join(repo, ".agent-tmp/task/feat-inner/shot.png")
	f.write(innerTaskFile, "png")

	bundlesActual := filepath.Join(f.base, "clean-bundles-case")
	directFile := filepath.Join(bundlesActual, "direct.png")
	f.write(directFile, "png-direct")
	bundlesConfigPath := bundlesActual
	if runtime.GOOS == "darwin" {
		alt := filepath.Join(f.base, "Clean-Bundles-Case")
		if infoA, err1 := os.Lstat(bundlesActual); err1 == nil {
			if infoB, err2 := os.Lstat(alt); err2 == nil && os.SameFile(infoA, infoB) {
				bundlesConfigPath = alt
			}
		}
	}

	f.configure([]any{
		object{"path": fsDecode(devRoot), "mode": "discover", "max_depth": num(7)},
		object{"path": fsDecode(bundlesConfigPath), "mode": "bundles", "max_depth": num(4)},
	}, nil)

	// (b) Individual file inside .agent-tmp/task/<slug> must be refused cleanly
	if code, _, errOut := runCLI(t, f, "register", innerTaskFile, "--lifespan", "task", "--purpose", "inner file"); code == 0 {
		t.Fatalf("expected refusal when registering individual file inside .agent-tmp/task/<slug>")
	} else if !strings.Contains(errOut, "directory bundle") {
		t.Fatalf("unexpected error for inner directory-bundle file refusal: %s", errOut)
	}

	// (a) Direct file under differently-cased bundles root survives full scan
	code, out, errOut := runCLI(t, f, "register", directFile, "--lifespan", "ephemeral", "--purpose", "Case bundles root direct file")
	if code != 0 {
		t.Fatalf("register direct file under differently-cased bundles root failed (%d): %s", code, errOut)
	}
	decoded, err := decodeJSON(context.Background(), []byte(out))
	if err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	regID := text(obj(decoded)["id"])
	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("full scan after case-differing bundles register failed (%d): %s", code, errOut)
	}
	inv := loadSavedInventory(t, f)
	var found object
	for _, bv := range arr(inv["bundles"]) {
		b := obj(bv)
		if text(b["id"]) == regID {
			found = b
			break
		}
	}
	if found == nil || text(found["stale_reason"]) != "" || text(obj(found["provenance"])["source"]) != "register" {
		t.Fatalf("direct file registration under differently-cased bundles root did not survive rescan: id=%s found=%#v", regID, found)
	}
}

func TestReviewV3TaskFolderReuseDoesNotInheritOldMergedOID(t *testing.T) {
	// Review v3 Finding 5: Replacing files inside .agent-tmp/task/<slug> after
	// the old branch merged and deleted changes metadata_digest and MUST NOT
	// inherit the old merged head_oid.
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	devRoot := filepath.Join(f.base, "dev")
	repo := filepath.Join(devRoot, "reuse-task-repo")
	initTestRepo(t, repo)
	f.write(filepath.Join(repo, ".gitignore"), ".agent-tmp/\n")
	runGitTest(t, repo, "add", ".gitignore")
	runGitTest(t, repo, "commit", "-m", "ignore agent-tmp")

	runGitTest(t, repo, "checkout", "-b", "feat-reuse")
	f.write(filepath.Join(repo, "work.txt"), "old branch work\n")
	runGitTest(t, repo, "add", "work.txt")
	runGitTest(t, repo, "commit", "-m", "old branch commit")
	runGitTest(t, repo, "checkout", "main")

	taskFile := filepath.Join(repo, ".agent-tmp/task/feat-reuse/shot.png")
	f.write(taskFile, "original-bytes-v1")
	f.configure([]any{object{"path": fsDecode(devRoot), "mode": "discover", "max_depth": num(7)}}, nil)

	// Scan 1 while feat-reuse exists -> captures branch + head_oid
	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("scan 1 failed: %s", errOut)
	}
	inv1 := loadSavedInventory(t, f)
	b1 := findBundleBySuffix(inv1, "/.agent-tmp/task/feat-reuse")
	if b1 == nil || text(obj(b1["provenance"])["branch"]) != "feat-reuse" || text(obj(b1["provenance"])["head_oid"]) == "" {
		t.Fatalf("scan 1 did not capture feat-reuse branch/head_oid: %#v", b1)
	}

	// Merge and delete feat-reuse, then REUSE the folder with brand-new artifacts
	runGitTest(t, repo, "merge", "--no-ff", "feat-reuse", "-m", "merge feat-reuse")
	runGitTest(t, repo, "branch", "-D", "feat-reuse")
	f.write(taskFile, "brand-new-replacement-artifact-contents-for-new-work")

	// Scan 2: metadata_digest changed -> MUST NOT inherit old merged head_oid!
	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("scan 2 failed: %s", errOut)
	}
	inv2 := loadSavedInventory(t, f)
	b2 := findBundleBySuffix(inv2, "/.agent-tmp/task/feat-reuse")
	if b2 == nil {
		t.Fatal("missing reused task bundle on scan 2")
	}
	prov2 := obj(b2["provenance"])
	if prov2["branch"] != nil || prov2["head_oid"] != nil || text(b2["branch_status"]) == "merged-or-gone" {
		t.Fatalf("reused task folder with changed digest inherited old merged branch/OID: %#v", b2)
	}
}

func TestReviewV3HarnessRollupCap200AndValidInventoryPublication(t *testing.T) {
	// Review v3 Finding 6: >200 discovered harness provider buckets MUST stay
	// within maxHarnessRollups (200), include a complete:false warning rollup,
	// and pass full validateInventory + publication cleanly.
	f := newFixture(t)
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	f.o.now = func() time.Time { return now }

	agProviders := filepath.Join(f.home, ".t3/userdata/providers/antigravity")
	for i := 0; i < 205; i++ {
		brainFile := filepath.Join(agProviders, fmt.Sprintf("prov-%03d", i), "antigravity-acp/brain/conv-1/shot.png")
		f.write(brainFile, "x")
	}
	// Also populate a fixed codex bucket so fixed + discovered exceeds 200
	f.write(filepath.Join(f.home, ".codex/.tmp/run/shot.png"), "y")

	code, _, errOut := runCLI(t, f, "scan")
	if code != 0 {
		t.Fatalf("scan with >200 harness provider entries failed (%d): %s", code, errOut)
	}
	inv := loadSavedInventory(t, f)
	rollups := arr(inv["harness_rollups"])
	if len(rollups) > 200 {
		t.Fatalf("harness_rollups exceeded 200 limit: got %d", len(rollups))
	}
	hasIncompleteWarning := false
	for _, rv := range rollups {
		r := obj(rv)
		if !flag(r["complete"]) && len(arr(r["warnings"])) > 0 {
			hasIncompleteWarning = true
			break
		}
	}
	if !hasIncompleteWarning {
		t.Fatalf("expected at least one complete:false rollup with warning when >200 providers exist")
	}
	if _, err := validateInventory(context.Background(), inv); err != nil {
		t.Fatalf("validateInventory failed on capped harness_rollups: %v", err)
	}
}

func TestReviewV4BrokenTaskRefStderrFailClosed(t *testing.T) {
	// Review v4 Finding 1: A broken loose ref causes Git for-each-ref to exit 0
	// while omitting the ref and writing a warning to stderr. AID must capture
	// stderr and fail closed to "unknown" (NEVER expire via old head_oid).
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	devRoot := filepath.Join(f.base, "dev")
	repo := filepath.Join(devRoot, "broken-ref-repo")
	initTestRepo(t, repo)

	runGitTest(t, repo, "checkout", "-b", "feat/broken")
	f.write(filepath.Join(repo, "feat.txt"), "feature\n")
	runGitTest(t, repo, "add", "feat.txt")
	runGitTest(t, repo, "commit", "-m", "feat commit")
	featOID := runGitTest(t, repo, "rev-parse", "HEAD")
	runGitTest(t, repo, "checkout", "main")
	runGitTest(t, repo, "merge", "--no-ff", "feat/broken", "-m", "merge feat/broken")

	f.write(filepath.Join(repo, "artifacts/b-broken/shot.png"), "png")
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	f.o.now = func() time.Time { return now }
	f.configure([]any{object{"path": fsDecode(devRoot), "mode": "discover", "max_depth": num(7)}}, nil)

	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("scan 1 failed: %s", errOut)
	}
	inv := loadSavedInventory(t, f)
	b := findBundleBySuffix(inv, "/artifacts/b-broken")
	ttl30 := 30
	if err := ApplyDecisions(context.Background(), ApplyDecisionsRequest{
		ConfigPath: f.config,
		StateDir:   f.state,
		Now:        f.o.now,
		Decisions: []DecisionInput{
			{ID: text(b["id"]), Digest: text(b["metadata_digest"]), Choice: "task", TTLDays: &ttl30, Reason: "broken ref test", Branch: &DecisionBranch{Repo: fsDecode(repo), BranchName: "feat/broken", HeadOID: featOID}},
		},
	}, f.o); err != nil {
		t.Fatalf("ApplyDecisions failed: %v", err)
	}

	// Corrupt the loose ref file so git for-each-ref warns on stderr and omits it
	brokenRefFile := filepath.Join(repo, ".git/refs/heads/feat/broken")
	if err := os.WriteFile(brokenRefFile, []byte("not-a-valid-oid\n"), 0600); err != nil {
		t.Fatal(err)
	}

	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("scan 2 failed: %s", errOut)
	}
	inv2 := loadSavedInventory(t, f)
	got := findBundleBySuffix(inv2, "/artifacts/b-broken")
	if got == nil || text(got["branch_status"]) != "unknown" || text(got["lifecycle_state"]) != "active_task" {
		t.Fatalf("broken loose ref must fail closed to branch_status=unknown + active_task (never merged-or-gone), got %#v", got)
	}
}

func TestReviewV4DiscoverRepoRootLooseFileExcludesGitignoredSibling(t *testing.T) {
	// Review v4 Finding 2: Registering untracked a.png beside gitignored b.png
	// at a discover-mode repo root must exclude b.png so full scan keeps the
	// registration active (NOT stale members-removed).
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	devRoot := filepath.Join(f.base, "dev")
	repo := filepath.Join(devRoot, "loose-ignore-repo")
	initTestRepo(t, repo)
	f.write(filepath.Join(repo, ".gitignore"), "b.png\n")
	runGitTest(t, repo, "add", ".gitignore")
	runGitTest(t, repo, "commit", "-m", "ignore b.png")

	aPath := filepath.Join(repo, "a.png")
	bPath := filepath.Join(repo, "b.png")
	f.write(aPath, "untracked-png-a")
	f.write(bPath, "gitignored-png-b")

	f.configure([]any{object{"path": fsDecode(devRoot), "mode": "discover", "max_depth": num(7)}}, nil)
	code, out, errOut := runCLI(t, f, "register", aPath, "--lifespan", "task", "--purpose", "Untracked repo root screenshot")
	if code != 0 {
		t.Fatalf("register a.png failed (%d): %s", code, errOut)
	}
	decoded, err := decodeJSON(context.Background(), []byte(out))
	if err != nil {
		t.Fatal(err)
	}
	regID := text(obj(decoded)["id"])
	if code, _, errOut := runCLI(t, f, "decide", regID, "--choice", "task", "--reason", "Keep untracked shot", "--ttl", "7d"); code != 0 {
		t.Fatalf("decide failed (%d): %s", code, errOut)
	}
	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("full scan failed (%d): %s", code, errOut)
	}
	inv := loadSavedInventory(t, f)
	var matched object
	for _, bv := range arr(inv["bundles"]) {
		b := obj(bv)
		if text(b["id"]) == regID {
			matched = b
			break
		}
	}
	if matched == nil {
		t.Fatalf("registered loose repo root bundle %s missing after full scan", regID)
	}
	if text(matched["stale_reason"]) != "" || text(matched["review_state"]) != "decided" || intValue(matched["files"]) != 1 {
		t.Fatalf("expected active 1-file registration without members-removed staleness, got %#v", matched)
	}
	if text(obj(matched["provenance"])["source"]) != "register" || text(obj(matched["decision"])["choice"]) != "task" {
		t.Fatalf("lost provenance or decision after rescan: %#v", matched)
	}
}

type countingLstatFS struct {
	candidateFS
	calls int
}

func (c *countingLstatFS) Lstat(ctx context.Context, p string) (metadata, error) {
	c.calls++
	return c.candidateFS.Lstat(ctx, p)
}

func TestReviewV4UnicodeAliasRespectsDeadlineAndCtx(t *testing.T) {
	// Review v4 Finding 3: matchesTrackedAlias must abort immediately and fail
	// closed to tracked when ctx is cancelled, deadline is expired, or the
	// shared per-repo alias-stat cap is reached.
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	baseFS := &countingLstatFS{candidateFS: systemFS{}}
	mkRepo := func() *gitRepo {
		return &gitRepo{
			tracked:     map[string]bool{"caf\u00e9.png": true},
			trackedFold: map[string][]string{"caf\u00e9.png": {"caf\u00e9.png"}},
			nonASCII:    []string{"caf\u00e9.png"},
			byDepth:     map[int][]string{0: {"caf\u00e9.png"}},
		}
	}

	// 1. Expired scan deadline
	clExpired := newClassifier(context.Background(), baseFS, func() time.Time { return now }, now.Add(-60*time.Second), 10, 501, nil)
	r1 := mkRepo()
	if !clExpired.matchesTrackedAlias("/synthetic", r1, "/synthetic/cafe\u0301.png", "cafe\u0301.png") {
		t.Fatal("expected matchesTrackedAlias to fail closed (true) on expired deadline")
	}
	if baseFS.calls != 0 || !r1.aliasStatCapped {
		t.Fatalf("expired deadline must abort immediately with 0 Lstat calls, got calls=%d capped=%v", baseFS.calls, r1.aliasStatCapped)
	}

	// 2. Cancelled context
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	clCancelled := newClassifier(cancelCtx, baseFS, func() time.Time { return now }, now, 30, 501, nil)
	r2 := mkRepo()
	if !clCancelled.matchesTrackedAlias("/synthetic", r2, "/synthetic/cafe\u0301.png", "cafe\u0301.png") {
		t.Fatal("expected matchesTrackedAlias to fail closed (true) on cancelled ctx")
	}
	if baseFS.calls != 0 {
		t.Fatalf("cancelled ctx must abort immediately with 0 Lstat calls, got calls=%d", baseFS.calls)
	}

	// 3. Shared per-repo stat cap reached
	clCapped := newClassifier(context.Background(), baseFS, func() time.Time { return now }, now, 30, 501, nil)
	r3 := mkRepo()
	r3.aliasStats = maxTrackedAliasStatCap
	if !clCapped.matchesTrackedAlias("/synthetic", r3, "/synthetic/cafe\u0301.png", "cafe\u0301.png") {
		t.Fatal("expected matchesTrackedAlias to fail closed (true) when shared stat cap is reached")
	}
	if baseFS.calls != 0 || !r3.aliasStatCapped {
		t.Fatalf("capped repo must abort immediately with 0 Lstat calls, got calls=%d capped=%v", baseFS.calls, r3.aliasStatCapped)
	}
}

func TestReviewV4HarnessTruncationNoDuplicateIDCollision(t *testing.T) {
	// Review v4 Finding 4: With >200 configured buckets including a bucket
	// explicitly configured as harness="harness", bucket="rollup-limit" at <home>,
	// the synthetic truncation row must pick a non-colliding ID and pass validateHarnessRollups.
	f := newFixture(t)
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	resolvedHome, err := resolveMissing(f.home)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(resolvedHome, 0700); err != nil {
		t.Fatal(err)
	}

	specs := make([]harnessBucketSpec, 0, 205)
	// Deliberately place a colliding user-configured bucket first so it is retained in rollups[:199].
	specs = append(specs, harnessBucketSpec{
		harness: "harness",
		bucket:  "rollup-limit",
		path:    resolvedHome,
		kind:    "bucket",
	})
	for i := 0; i < 204; i++ {
		dir := filepath.Join(f.base, fmt.Sprintf("cfg-harness-%03d", i))
		f.write(filepath.Join(dir, "shot.png"), "x")
		specs = append(specs, harnessBucketSpec{
			harness: "custom",
			bucket:  fmt.Sprintf("b-%03d", i),
			path:    dir,
			kind:    "bucket",
		})
	}
	c := config{
		harnessRoots:         specs,
		hasCustomHarnessList: true,
		seconds:              30,
	}
	rollups := collectHarnessRollups(context.Background(), c, f.home, "", false, *f.o.UID, func() time.Time { return now }, now, 30)
	if len(rollups) != maxHarnessRollups {
		t.Fatalf("expected exactly %d rollups, got %d", maxHarnessRollups, len(rollups))
	}
	if err := validateHarnessRollups(context.Background(), rollups); err != nil {
		t.Fatalf("validateHarnessRollups failed (duplicate ID collision?): %v", err)
	}
	foundLimitRow := false
	for _, rv := range rollups {
		r := obj(rv)
		if !flag(r["complete"]) && text(r["harness"]) == "harness" && strings.HasPrefix(text(r["bucket"]), "rollup-limit") {
			foundLimitRow = true
			break
		}
	}
	if !foundLimitRow {
		t.Fatal("expected non-colliding incomplete rollup-limit warning row")
	}
}

func TestReviewV4WorktreeHeadRefFormatValidation(t *testing.T) {
	// Review v4 Finding 5: Malformed worktree HEAD ref names violating
	// git-check-ref-format MUST fail parseGitHead and classify as "unknown".
	badRefs := []string{
		"ref: refs/heads/not valid\n",
		"ref: refs/heads/topic.lock\n",
		"ref: refs/heads/a..b\n",
		"ref: refs/heads/.hidden\n",
		"ref: refs/heads/a@{b}\n",
		"ref: refs/heads/bad~1\n",
		"ref: refs/heads/bad^1\n",
		"ref: refs/heads/bad:ref\n",
		"ref: refs/heads/bad?\n",
		"ref: refs/heads/bad*\n",
		"ref: refs/heads/bad[0]\n",
		"ref: refs/heads/trailing.\n",
		"ref: refs/heads/trailing/\n",
		"ref: refs/heads//double\n",
	}
	f := newFixture(t)
	uid := *f.o.UID
	ctx := context.Background()
	mainRepo := filepath.Join(f.base, "main-refcheck")
	initSyntheticMainGitDir(t, f, mainRepo)

	for i, bad := range badRefs {
		if _, err := parseGitHead([]byte(bad)); err == nil {
			t.Fatalf("parseGitHead accepted malformed ref %q", bad)
		}
		wtDir := filepath.Join(f.base, fmt.Sprintf("worktrees/wt-badref-%d", i))
		gdDir := filepath.Join(mainRepo, fmt.Sprintf(".git/worktrees/wt-badref-%d", i))
		_ = os.MkdirAll(wtDir, 0700)
		_ = os.MkdirAll(gdDir, 0700)
		f.write(filepath.Join(wtDir, ".git"), "gitdir: "+gdDir+"\n")
		f.write(filepath.Join(gdDir, "gitdir"), filepath.Join(wtDir, ".git")+"\n")
		f.write(filepath.Join(gdDir, "HEAD"), bad)
		f.write(filepath.Join(gdDir, "commondir"), "../..\n")
		if got := classifyWorktreeNoSubprocess(ctx, wtDir, uid); got != "unknown" {
			t.Fatalf("malformed HEAD %q classified as %q, want unknown", bad, got)
		}
	}
}

func TestReviewV4PreflightEntryCapExactBoundary(t *testing.T) {
	// Review v4 Finding 6: max_files: 1 must accept a 1-file directory and refuse a 2-file directory.
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	bundlesRoot := filepath.Join(f.base, "exact-cap-bundles")
	oneFileDir := filepath.Join(bundlesRoot, "one-file")
	twoFileDir := filepath.Join(bundlesRoot, "two-files")
	f.write(filepath.Join(oneFileDir, "a.png"), "one")
	f.write(filepath.Join(twoFileDir, "a.png"), "one")
	f.write(filepath.Join(twoFileDir, "b.png"), "two")

	f.configure([]any{object{"path": fsDecode(bundlesRoot), "mode": "bundles", "max_depth": num(4)}}, object{"max_files": num(1)})

	if code, _, errOut := runCLI(t, f, "register", oneFileDir, "--lifespan", "ephemeral", "--purpose", "exact boundary 1 file"); code != 0 {
		t.Fatalf("max_files: 1 must accept a 1-file directory, got code=%d err=%s", code, errOut)
	}
	if code, _, errOut := runCLI(t, f, "register", twoFileDir, "--lifespan", "ephemeral", "--purpose", "over boundary 2 files"); code == 0 {
		t.Fatal("max_files: 1 must refuse a 2-file directory")
	} else if !strings.Contains(errOut, "entry budget") {
		t.Fatalf("expected entry budget refusal for 2-file directory, got: %s", errOut)
	}
}

func TestReviewV5DanglingSymbolicTaskRefFailClosed(t *testing.T) {
	// Review v5 Finding 1: A dangling symbolic task ref is omitted by for-each-ref
	// with exit 0 and empty stderr. Branch expiry MUST explicitly verify absence
	// via symbolic-ref + show-ref and fail closed to "unknown" (NEVER merged-or-gone).
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	devRoot := filepath.Join(f.base, "dev")
	repo := filepath.Join(devRoot, "dangling-symref-repo")
	initTestRepo(t, repo)

	runGitTest(t, repo, "checkout", "-b", "feat/dangling")
	f.write(filepath.Join(repo, "d.txt"), "dangling feature\n")
	runGitTest(t, repo, "add", "d.txt")
	runGitTest(t, repo, "commit", "-m", "dangling feat commit")
	featOID := runGitTest(t, repo, "rev-parse", "HEAD")
	runGitTest(t, repo, "checkout", "main")
	runGitTest(t, repo, "merge", "--no-ff", "feat/dangling", "-m", "merge feat/dangling")

	f.write(filepath.Join(repo, "artifacts/b-dangling/shot.png"), "png")
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	f.o.now = func() time.Time { return now }
	f.configure([]any{object{"path": fsDecode(devRoot), "mode": "discover", "max_depth": num(7)}}, nil)

	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("scan 1 failed: %s", errOut)
	}
	inv := loadSavedInventory(t, f)
	b := findBundleBySuffix(inv, "/artifacts/b-dangling")
	ttl30 := 30
	if err := ApplyDecisions(context.Background(), ApplyDecisionsRequest{
		ConfigPath: f.config,
		StateDir:   f.state,
		Now:        f.o.now,
		Decisions: []DecisionInput{
			{ID: text(b["id"]), Digest: text(b["metadata_digest"]), Choice: "task", TTLDays: &ttl30, Reason: "dangling symref test", Branch: &DecisionBranch{Repo: fsDecode(repo), BranchName: "feat/dangling", HeadOID: featOID}},
		},
	}, f.o); err != nil {
		t.Fatalf("ApplyDecisions failed: %v", err)
	}

	// Replace refs/heads/feat/dangling with a dangling symbolic ref
	runGitTest(t, repo, "symbolic-ref", "refs/heads/feat/dangling", "refs/heads/nonexistent")

	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("scan 2 failed: %s", errOut)
	}
	inv2 := loadSavedInventory(t, f)
	got := findBundleBySuffix(inv2, "/artifacts/b-dangling")
	if got == nil || text(got["branch_status"]) != "unknown" || text(got["lifecycle_state"]) != "active_task" {
		t.Fatalf("dangling symbolic ref must fail closed to branch_status=unknown + active_task (never merged-or-gone), got %#v", got)
	}
}

func TestReviewV5HardLinkedGitignoredSiblingExcluded(t *testing.T) {
	// Review v5 Finding 2: Hard-linked gitignored sibling b.png sharing (dev, ino)
	// with untracked target a.png MUST be excluded during register so full scan
	// matches the exact 1-file membership without becoming stale.
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	devRoot := filepath.Join(f.base, "dev")
	repo := filepath.Join(devRoot, "hardlink-ignore-repo")
	initTestRepo(t, repo)
	f.write(filepath.Join(repo, ".gitignore"), "b.png\n")
	runGitTest(t, repo, "add", ".gitignore")
	runGitTest(t, repo, "commit", "-m", "ignore b.png")

	aPath := filepath.Join(repo, "a.png")
	bPath := filepath.Join(repo, "b.png")
	f.write(aPath, "hardlinked-png-bytes")
	if err := os.Link(aPath, bPath); err != nil {
		t.Fatal(err)
	}

	f.configure([]any{object{"path": fsDecode(devRoot), "mode": "discover", "max_depth": num(7)}}, nil)
	code, out, errOut := runCLI(t, f, "register", aPath, "--lifespan", "task", "--purpose", "Hard-linked sibling test")
	if code != 0 {
		t.Fatalf("register a.png failed (%d): %s", code, errOut)
	}
	decoded, err := decodeJSON(context.Background(), []byte(out))
	if err != nil {
		t.Fatal(err)
	}
	regID := text(obj(decoded)["id"])
	if code, _, errOut := runCLI(t, f, "decide", regID, "--choice", "task", "--reason", "Keep a.png", "--ttl", "7d"); code != 0 {
		t.Fatalf("decide failed (%d): %s", code, errOut)
	}
	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("full scan failed (%d): %s", code, errOut)
	}
	inv := loadSavedInventory(t, f)
	var matched object
	for _, bv := range arr(inv["bundles"]) {
		b := obj(bv)
		if text(b["id"]) == regID {
			matched = b
			break
		}
	}
	if matched == nil || text(matched["stale_reason"]) != "" || text(matched["review_state"]) != "decided" || intValue(matched["files"]) != 1 {
		t.Fatalf("hard-linked gitignored sibling broke rescan parity: %#v", matched)
	}
	members := arr(matched["members"])
	if len(members) != 1 || !strings.HasSuffix(text(obj(members[0])["path"]), "/a.png") {
		t.Fatalf("expected only a.png in bundle members, got %#v", members)
	}
}

func TestReviewV5ParseGitHeadPreservesTrailingUnicodeWhitespace(t *testing.T) {
	// Review v5 Finding 3: parseGitHead must NOT call strings.TrimSpace, so
	// trailing Unicode whitespace like U+00A0 is preserved verbatim in refSegs.
	segs, err := parseGitHead([]byte("ref: refs/heads/topic\u00a0\n"))
	if err != nil {
		t.Fatalf("unexpected error for ref with U+00A0: %v", err)
	}
	if len(segs) != 3 || segs[0] != "refs" || segs[1] != "heads" || segs[2] != "topic\u00a0" {
		t.Fatalf("parseGitHead stripped trailing U+00A0 instead of preserving verbatim: %q", segs)
	}
	// Trailing ASCII space (0x20) is invalid in Git refs and must still be rejected.
	if _, err := parseGitHead([]byte("ref: refs/heads/topic \n")); err == nil {
		t.Fatal("parseGitHead must reject trailing ASCII space in ref name")
	}
}

func TestReviewV6DanglingNonOriginRemoteRefFailClosed(t *testing.T) {
	// Review v6 Finding 1: A configured non-origin remote (upstream) whose ONLY
	// ref is a dangling symbolic task ref MUST fail closed to "unknown" (NEVER
	// entering the head_oid fallback and marking merged-or-gone).
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	devRoot := filepath.Join(f.base, "dev")
	repo := filepath.Join(devRoot, "upstream-dangling-repo")
	initTestRepo(t, repo)

	runGitTest(t, repo, "remote", "add", "upstream", "https://example.invalid/upstream.git")
	runGitTest(t, repo, "checkout", "-b", "feat/dangling")
	f.write(filepath.Join(repo, "u.txt"), "upstream feature\n")
	runGitTest(t, repo, "add", "u.txt")
	runGitTest(t, repo, "commit", "-m", "upstream feat commit")
	featOID := runGitTest(t, repo, "rev-parse", "HEAD")
	runGitTest(t, repo, "checkout", "main")
	runGitTest(t, repo, "merge", "--no-ff", "feat/dangling", "-m", "merge feat/dangling")
	runGitTest(t, repo, "branch", "-D", "feat/dangling")
	// Create ONLY a dangling symbolic ref under refs/remotes/upstream/
	runGitTest(t, repo, "symbolic-ref", "refs/remotes/upstream/feat/dangling", "refs/heads/missing")

	f.write(filepath.Join(repo, "artifacts/b-upstream/shot.png"), "png")
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	f.o.now = func() time.Time { return now }
	f.configure([]any{object{"path": fsDecode(devRoot), "mode": "discover", "max_depth": num(7)}}, nil)

	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("scan 1 failed: %s", errOut)
	}
	inv := loadSavedInventory(t, f)
	b := findBundleBySuffix(inv, "/artifacts/b-upstream")
	ttl30 := 30
	if err := ApplyDecisions(context.Background(), ApplyDecisionsRequest{
		ConfigPath: f.config,
		StateDir:   f.state,
		Now:        f.o.now,
		Decisions: []DecisionInput{
			{ID: text(b["id"]), Digest: text(b["metadata_digest"]), Choice: "task", TTLDays: &ttl30, Reason: "upstream dangling ref", Branch: &DecisionBranch{Repo: fsDecode(repo), BranchName: "feat/dangling", HeadOID: featOID}},
		},
	}, f.o); err != nil {
		t.Fatalf("ApplyDecisions failed: %v", err)
	}

	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("scan 2 failed: %s", errOut)
	}
	inv2 := loadSavedInventory(t, f)
	got := findBundleBySuffix(inv2, "/artifacts/b-upstream")
	if got == nil || text(got["branch_status"]) != "unknown" || text(got["lifecycle_state"]) != "active_task" {
		t.Fatalf("dangling ref under non-origin remote upstream must fail closed to unknown + active_task, got %#v", got)
	}

	// Also remove the remote config entry so upstream exists ONLY as a loose dir
	// under .git/refs/remotes/upstream/ -> must still fail closed to unknown!
	runGitTest(t, repo, "remote", "remove", "upstream")
	runGitTest(t, repo, "symbolic-ref", "refs/remotes/ghost/feat/dangling", "refs/heads/missing")
	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("scan 3 failed: %s", errOut)
	}
	inv3 := loadSavedInventory(t, f)
	got3 := findBundleBySuffix(inv3, "/artifacts/b-upstream")
	if got3 == nil || text(got3["branch_status"]) != "unknown" || text(got3["lifecycle_state"]) != "active_task" {
		t.Fatalf("dangling ref under unconfigured loose remote dir must fail closed to unknown + active_task, got %#v", got3)
	}
}

func TestReviewV6APFSAmbiguousHardLinkedUnicodeAlias(t *testing.T) {
	// Review v6 Finding 2: With gitignored bé.png hard-linked to untracked café.png
	// in the same directory, registering NFD cafe\u0301.png must:
	// - under darwin && cgo (getattrlistat): resolve unambiguously to café.png,
	//   exclude gitignored bé.png, and survive full scan;
	// - under !cgo fallback: fail closed cleanly instead of picking bé.png.
	if runtime.GOOS != "darwin" {
		t.Skip("APFS Unicode normalization hard-link alias test applies on macOS")
	}
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	devRoot := filepath.Join(f.base, "dev")
	repo := filepath.Join(devRoot, "apfs-hardlink-unicode")
	initTestRepo(t, repo)

	beNFC := "b\u00e9.png"
	cafeNFC := "caf\u00e9.png"
	cafeNFD := "cafe\u0301.png"
	f.write(filepath.Join(repo, ".gitignore"), beNFC+"\n")
	runGitTest(t, repo, "add", ".gitignore")
	runGitTest(t, repo, "commit", "-m", "ignore be.png")

	bePath := filepath.Join(repo, beNFC)
	cafeNFCPath := filepath.Join(repo, cafeNFC)
	cafeNFDPath := filepath.Join(repo, cafeNFD)
	f.write(bePath, "shared-hardlink-unicode-bytes")
	if err := os.Link(bePath, cafeNFCPath); err != nil {
		t.Fatal(err)
	}

	infoNFC, err1 := os.Lstat(cafeNFCPath)
	infoNFD, err2 := os.Lstat(cafeNFDPath)
	if err1 != nil || err2 != nil || !os.SameFile(infoNFC, infoNFD) {
		t.Skip("filesystem does not normalize NFC/NFD aliases to the same inode")
	}

	f.configure([]any{object{"path": fsDecode(devRoot), "mode": "discover", "max_depth": num(7)}}, nil)
	code, out, errOut := runCLI(t, f, "register", cafeNFDPath, "--lifespan", "task", "--purpose", "APFS hard-link alias")

	if anchoredGitSupported() {
		// darwin && cgo: getattrlistat resolves NFD cafe\u0301.png -> NFC café.png unambiguously
		if code != 0 {
			t.Fatalf("CGO_ENABLED=1 register via getattrlistat failed (%d): %s", code, errOut)
		}
		decoded, err := decodeJSON(context.Background(), []byte(out))
		if err != nil {
			t.Fatal(err)
		}
		regID := text(obj(decoded)["id"])
		if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
			t.Fatalf("full scan after APFS hard-link register failed (%d): %s", code, errOut)
		}
		inv := loadSavedInventory(t, f)
		var matched object
		for _, bv := range arr(inv["bundles"]) {
			b := obj(bv)
			if text(b["id"]) == regID {
				matched = b
				break
			}
		}
		if matched == nil || text(matched["stale_reason"]) != "" || intValue(matched["files"]) != 1 {
			t.Fatalf("expected active 1-file bundle for café.png after rescan, got %#v", matched)
		}
		members := arr(matched["members"])
		if len(members) != 1 || !strings.HasSuffix(text(obj(members[0])["path"]), "/"+cafeNFC) {
			t.Fatalf("expected only %s (excluding gitignored %s), got %#v", cafeNFC, beNFC, members)
		}
	} else {
		// CGO_ENABLED=0 fallback: ambiguous hard-linked non-ASCII siblings MUST fail closed
		if code == 0 {
			t.Fatalf("CGO_ENABLED=0 fallback must fail closed on ambiguous hard-linked Unicode siblings, got out=%s", out)
		}
		if !strings.Contains(errOut, "ambiguous") {
			t.Fatalf("expected ambiguous canonicalization error in CGO_ENABLED=0 fallback, got: %s", errOut)
		}
	}
}

func TestReviewV6BranchTrailingUnicodeWhitespacePreserved(t *testing.T) {
	// Review v6 Finding 3: When branch "topic" is merged into main while branch
	// "topic\u00a0" (trailing NBSP) is open, BOTH `decide --branch` (captureRepoBranch)
	// and `register --branch topic\u00a0` MUST preserve \u00a0 verbatim and evaluate
	// "topic\u00a0" as "open" (NEVER stripping \u00a0 to evaluate merged "topic").
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	devRoot := filepath.Join(f.base, "dev")
	repo := filepath.Join(devRoot, "nbsp-branch-repo")
	initTestRepo(t, repo)

	// 1. Create and merge "topic" into main
	runGitTest(t, repo, "checkout", "-b", "topic")
	f.write(filepath.Join(repo, "merged.txt"), "merged topic\n")
	runGitTest(t, repo, "add", "merged.txt")
	runGitTest(t, repo, "commit", "-m", "topic merged")
	runGitTest(t, repo, "checkout", "main")
	runGitTest(t, repo, "merge", "--no-ff", "topic", "-m", "merge topic")

	// 2. Create and stay checked out on OPEN branch "topic\u00a0"
	nbspBranch := "topic\u00a0"
	runGitTest(t, repo, "checkout", "-b", nbspBranch)
	f.write(filepath.Join(repo, "open.txt"), "open nbsp topic\n")
	runGitTest(t, repo, "add", "open.txt")
	runGitTest(t, repo, "commit", "-m", "topic nbsp open")

	f.write(filepath.Join(repo, "artifacts/b-decide/shot.png"), "png1")
	regDir := filepath.Join(repo, "artifacts/b-register")
	f.write(filepath.Join(regDir, "shot.png"), "png2")

	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	f.o.now = func() time.Time { return now }
	f.configure([]any{object{"path": fsDecode(devRoot), "mode": "discover", "max_depth": num(7)}}, nil)

	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("initial scan failed: %s", errOut)
	}
	inv := loadSavedInventory(t, f)
	bDec := findBundleBySuffix(inv, "/artifacts/b-decide")
	if bDec == nil {
		t.Fatal("missing b-decide")
	}

	// (a) `decide --branch` captures currently checked-out "topic\u00a0" verbatim
	if code, _, errOut := runCLI(t, f, "decide", text(bDec["id"]), "--choice", "task", "--reason", "keep nbsp branch", "--ttl", "7d", "--branch"); code != 0 {
		t.Fatalf("decide --branch failed (%d): %s", code, errOut)
	}
	// (b) `register --branch topic\u00a0` stores "topic\u00a0" verbatim
	if code, _, errOut := runCLI(t, f, "register", regDir, "--lifespan", "task", "--purpose", "nbsp register", "--branch", nbspBranch); code != 0 {
		t.Fatalf("register --branch topic\\u00a0 failed (%d): %s", code, errOut)
	}

	// Rescan to evaluate branch expiry on both bundles
	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("rescan failed (%d): %s", code, errOut)
	}
	inv2 := loadSavedInventory(t, f)

	gotDec := findBundleBySuffix(inv2, "/artifacts/b-decide")
	if gotDec == nil || text(obj(obj(gotDec["decision"])["branch"])["branch_name"]) != nbspBranch {
		t.Fatalf("decide --branch did not preserve trailing U+00A0 verbatim: %#v", gotDec)
	}
	if text(gotDec["branch_status"]) != "open" || text(gotDec["lifecycle_state"]) != "active_task" {
		t.Fatalf("open branch topic\\u00a0 must evaluate as open + active_task (never merged topic): %#v", gotDec)
	}

	gotReg := findBundleBySuffix(inv2, "/artifacts/b-register")
	if gotReg == nil || text(obj(gotReg["provenance"])["branch"]) != nbspBranch {
		t.Fatalf("register --branch did not preserve trailing U+00A0 verbatim: %#v", gotReg)
	}
	if text(gotReg["branch_status"]) != "open" {
		t.Fatalf("registered open branch topic\\u00a0 must evaluate as open (never merged topic): %#v", gotReg)
	}
}

func TestReviewV7SlashRemoteNestedLooseAndUnreadableRemotesDir(t *testing.T) {
	// Review v7 Finding 1:
	// (a) Configured remote containing "/" (team/upstream) whose ONLY ref is a
	//     dangling symbolic task ref fails closed to "unknown".
	// (b) Unconfigured nested loose dir refs/remotes/org/sub/feat/dangling fails
	//     closed to "unknown".
	// (c) Unreadable entry under refs/remotes/ fails closed to "unknown" instead
	//     of silently skipping stat/open errors.
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	devRoot := filepath.Join(f.base, "dev")
	repo := filepath.Join(devRoot, "slash-remote-repo")
	initTestRepo(t, repo)

	runGitTest(t, repo, "remote", "add", "team/upstream", "https://example.invalid/team-upstream.git")
	runGitTest(t, repo, "checkout", "-b", "feat/dangling")
	f.write(filepath.Join(repo, "s.txt"), "slash remote feature\n")
	runGitTest(t, repo, "add", "s.txt")
	runGitTest(t, repo, "commit", "-m", "slash remote feat")
	featOID := runGitTest(t, repo, "rev-parse", "HEAD")
	runGitTest(t, repo, "checkout", "main")
	runGitTest(t, repo, "merge", "--no-ff", "feat/dangling", "-m", "merge feat/dangling")
	runGitTest(t, repo, "branch", "-D", "feat/dangling")
	runGitTest(t, repo, "symbolic-ref", "refs/remotes/team/upstream/feat/dangling", "refs/heads/missing")

	f.write(filepath.Join(repo, "artifacts/b-slash/shot.png"), "png")
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	f.o.now = func() time.Time { return now }
	f.configure([]any{object{"path": fsDecode(devRoot), "mode": "discover", "max_depth": num(7)}}, nil)

	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("scan 1 failed: %s", errOut)
	}
	inv := loadSavedInventory(t, f)
	b := findBundleBySuffix(inv, "/artifacts/b-slash")
	ttl30 := 30
	if err := ApplyDecisions(context.Background(), ApplyDecisionsRequest{
		ConfigPath: f.config,
		StateDir:   f.state,
		Now:        f.o.now,
		Decisions: []DecisionInput{
			{ID: text(b["id"]), Digest: text(b["metadata_digest"]), Choice: "task", TTLDays: &ttl30, Reason: "slash remote test", Branch: &DecisionBranch{Repo: fsDecode(repo), BranchName: "feat/dangling", HeadOID: featOID}},
		},
	}, f.o); err != nil {
		t.Fatalf("ApplyDecisions failed: %v", err)
	}

	// (a) Configured remote team/upstream with dangling ref -> unknown
	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("scan (a) failed: %s", errOut)
	}
	invA := loadSavedInventory(t, f)
	gotA := findBundleBySuffix(invA, "/artifacts/b-slash")
	if gotA == nil || text(gotA["branch_status"]) != "unknown" || text(gotA["lifecycle_state"]) != "active_task" {
		t.Fatalf("(a) configured remote team/upstream dangling ref must be unknown, got %#v", gotA)
	}

	// (b) Remove configured remote and create unconfigured nested loose ref refs/remotes/org/sub/feat/dangling -> unknown
	runGitTest(t, repo, "remote", "remove", "team/upstream")
	_ = os.RemoveAll(filepath.Join(repo, ".git/refs/remotes/team"))
	runGitTest(t, repo, "symbolic-ref", "refs/remotes/org/sub/feat/dangling", "refs/heads/missing")
	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("scan (b) failed: %s", errOut)
	}
	invB := loadSavedInventory(t, f)
	gotB := findBundleBySuffix(invB, "/artifacts/b-slash")
	if gotB == nil || text(gotB["branch_status"]) != "unknown" || text(gotB["lifecycle_state"]) != "active_task" {
		t.Fatalf("(b) unconfigured nested loose remote dangling ref must be unknown, got %#v", gotB)
	}

	// (c) Unreadable entry under refs/remotes/ fails closed to unknown
	if os.Geteuid() != 0 {
		_ = os.RemoveAll(filepath.Join(repo, ".git/refs/remotes/org"))
		lockedRemoteDir := filepath.Join(repo, ".git/refs/remotes/locked-remote")
		if err := os.MkdirAll(lockedRemoteDir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(lockedRemoteDir, 0000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(lockedRemoteDir, 0700) })

		if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
			t.Fatalf("scan (c) failed: %s", errOut)
		}
		invC := loadSavedInventory(t, f)
		gotC := findBundleBySuffix(invC, "/artifacts/b-slash")
		if gotC == nil || text(gotC["branch_status"]) != "unknown" || text(gotC["lifecycle_state"]) != "active_task" {
			t.Fatalf("(c) unreadable subdir under refs/remotes/ must fail closed to unknown, got %#v", gotC)
		}
	}
}

func TestReviewV7CanonicalChildFallbackAmbiguousCaseFoldHardLinks(t *testing.T) {
	// Review v7 Finding 2: In the non-cgo fallback (without getattrlistat), a
	// non-exact query MUST check ALL entries sharing expected's (dev, ino) FIRST
	// and fail closed when 2+ hard links share (dev, ino), even if one of them
	// case-folds to the query!
	if anchoredGitSupported() && runtime.GOOS == "darwin" {
		t.Skip("non-cgo fallback ambiguity test runs under CGO_ENABLED=0 or non-darwin")
	}
	f := newFixture(t)
	dir := filepath.Join(f.base, "casefold-hardlinks")
	aPath := filepath.Join(dir, "alpha.png")
	bPath := filepath.Join(dir, "beta.png")
	f.write(aPath, "shared-hardlink-bytes")
	if err := os.Link(aPath, bPath); err != nil {
		t.Fatal(err)
	}
	infoA, err := os.Lstat(aPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	// Exact query "alpha.png" succeeds verbatim.
	if got, err := canonicalChildName(root, "alpha.png", infoA); err != nil || got != "alpha.png" {
		t.Fatalf("exact match failed: got=%q err=%v", got, err)
	}
	// Non-exact query "ALPHA.PNG" case-folds to "alpha.png", but because "beta.png"
	// shares the same (dev, ino) in the same directory, the non-cgo fallback MUST
	// fail closed with an ambiguity error instead of guessing "alpha.png".
	if got, err := canonicalChildName(root, "ALPHA.PNG", infoA); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("non-cgo fallback must reject ambiguous hard-linked non-exact query ALPHA.PNG, got=%q err=%v", got, err)
	}
}

func TestReviewV8SlashRemoteUnmergedAndDanglingBesideMergedOrigin(t *testing.T) {
	// Review v8 Finding 1:
	// (a) No local branch "topic", merged refs/remotes/origin/topic, and unmerged
	//     refs/remotes/team/upstream/topic (remote name contains "/") -> must
	//     evaluate as "open" + "active_task" (NEVER "merged-or-gone").
	// (b) No local branch "topic", merged refs/remotes/origin/topic, and dangling
	//     refs/remotes/team/upstream/topic -> must probe unresolved remotes before
	//     returning merged-or-gone and fail closed to "unknown" + "active_task".
	// (c) Same dangling ref after removing remote config entry (unconfigured loose
	//     ref under refs/remotes/team/upstream/topic) -> still "unknown".
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	devRoot := filepath.Join(f.base, "dev")
	repo := filepath.Join(devRoot, "slash-remote-v8-repo")
	initTestRepo(t, repo)

	runGitTest(t, repo, "remote", "add", "origin", "https://example.invalid/origin.git")
	runGitTest(t, repo, "remote", "add", "team/upstream", "https://example.invalid/team-upstream.git")

	// Create and merge "topic" into main, then record merged refs/remotes/origin/topic
	runGitTest(t, repo, "checkout", "-b", "topic")
	f.write(filepath.Join(repo, "merged.txt"), "merged topic\n")
	runGitTest(t, repo, "add", "merged.txt")
	runGitTest(t, repo, "commit", "-m", "topic merged")
	mergedOID := runGitTest(t, repo, "rev-parse", "HEAD")
	runGitTest(t, repo, "checkout", "main")
	runGitTest(t, repo, "merge", "--no-ff", "topic", "-m", "merge topic")
	mainOID := runGitTest(t, repo, "rev-parse", "HEAD")
	runGitTest(t, repo, "update-ref", "refs/remotes/origin/main", mainOID)
	runGitTest(t, repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	runGitTest(t, repo, "update-ref", "refs/remotes/origin/topic", mergedOID)

	// Create an UNMERGED commit and point refs/remotes/team/upstream/topic at it,
	// then delete the local branch so only remote refs exist for "topic".
	runGitTest(t, repo, "checkout", "topic")
	f.write(filepath.Join(repo, "unmerged.txt"), "unmerged slash remote tip\n")
	runGitTest(t, repo, "add", "unmerged.txt")
	runGitTest(t, repo, "commit", "-m", "unmerged slash remote work")
	unmergedOID := runGitTest(t, repo, "rev-parse", "HEAD")
	runGitTest(t, repo, "checkout", "main")
	runGitTest(t, repo, "update-ref", "refs/remotes/team/upstream/topic", unmergedOID)
	runGitTest(t, repo, "branch", "-D", "topic")

	f.write(filepath.Join(repo, "artifacts/b-v8/shot.png"), "png")
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	f.o.now = func() time.Time { return now }
	f.configure([]any{object{"path": fsDecode(devRoot), "mode": "discover", "max_depth": num(7)}}, nil)

	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("scan 1 failed: %s", errOut)
	}
	inv := loadSavedInventory(t, f)
	b := findBundleBySuffix(inv, "/artifacts/b-v8")
	if b == nil {
		t.Fatal("missing b-v8 bundle")
	}
	ttl30 := 30
	if err := ApplyDecisions(context.Background(), ApplyDecisionsRequest{
		ConfigPath: f.config,
		StateDir:   f.state,
		Now:        f.o.now,
		Decisions: []DecisionInput{
			{ID: text(b["id"]), Digest: text(b["metadata_digest"]), Choice: "task", TTLDays: &ttl30, Reason: "slash remote unmerged vs dangling", Branch: &DecisionBranch{Repo: fsDecode(repo), BranchName: "topic", HeadOID: mergedOID}},
		},
	}, f.o); err != nil {
		t.Fatalf("ApplyDecisions failed: %v", err)
	}

	// (a) Merged origin/topic + unmerged team/upstream/topic -> open + active_task
	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("scan (a) failed: %s", errOut)
	}
	invA := loadSavedInventory(t, f)
	gotA := findBundleBySuffix(invA, "/artifacts/b-v8")
	if gotA == nil || text(gotA["branch_status"]) != "open" || text(gotA["lifecycle_state"]) != "active_task" {
		t.Fatalf("(a) unmerged refs/remotes/team/upstream/topic beside merged origin/topic must be open + active_task, got %#v", gotA)
	}

	// (b) Merged origin/topic + dangling team/upstream/topic -> unknown + active_task
	runGitTest(t, repo, "update-ref", "-d", "refs/remotes/team/upstream/topic")
	runGitTest(t, repo, "symbolic-ref", "refs/remotes/team/upstream/topic", "refs/heads/missing")
	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("scan (b) failed: %s", errOut)
	}
	invB := loadSavedInventory(t, f)
	gotB := findBundleBySuffix(invB, "/artifacts/b-v8")
	if gotB == nil || text(gotB["branch_status"]) != "unknown" || text(gotB["lifecycle_state"]) != "active_task" {
		t.Fatalf("(b) dangling refs/remotes/team/upstream/topic beside merged origin/topic must fail closed to unknown + active_task, got %#v", gotB)
	}

	// (c) Unconfigured loose dangling refs/remotes/team/upstream/topic beside merged origin/topic -> unknown + active_task
	runGitTest(t, repo, "remote", "remove", "team/upstream")
	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("scan (c) failed: %s", errOut)
	}
	invC := loadSavedInventory(t, f)
	gotC := findBundleBySuffix(invC, "/artifacts/b-v8")
	if gotC == nil || text(gotC["branch_status"]) != "unknown" || text(gotC["lifecycle_state"]) != "active_task" {
		t.Fatalf("(c) unconfigured loose dangling refs/remotes/team/upstream/topic beside merged origin/topic must fail closed to unknown + active_task, got %#v", gotC)
	}
}

func TestReviewV8ForeignOwnedLooseRemotesDirFailsClosed(t *testing.T) {
	// Review v8 Finding 2: Loose-ref enumeration MUST verify UID == currentUID
	// and non-symlink directory status on <common-dir>/refs and
	// <common-dir>/refs/remotes themselves, failing closed to "unknown"
	// (disabling head_oid fallback) on foreign ownership or symlinked dirs.
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	devRoot := filepath.Join(f.base, "dev")
	repo := filepath.Join(devRoot, "foreign-remotes-dir-repo")
	initTestRepo(t, repo)

	runGitTest(t, repo, "checkout", "-b", "feat/deleted")
	f.write(filepath.Join(repo, "f.txt"), "feature work\n")
	runGitTest(t, repo, "add", "f.txt")
	runGitTest(t, repo, "commit", "-m", "feature commit")
	featOID := runGitTest(t, repo, "rev-parse", "HEAD")
	runGitTest(t, repo, "checkout", "main")
	runGitTest(t, repo, "merge", "--no-ff", "feat/deleted", "-m", "merge feat/deleted")
	runGitTest(t, repo, "branch", "-D", "feat/deleted")

	remotesDir := filepath.Join(repo, ".git", "refs", "remotes")
	if err := os.MkdirAll(remotesDir, 0700); err != nil {
		t.Fatal(err)
	}

	opts := f.o
	if !anchoredGitSupported() && opts.git == nil {
		opts.git = systemGit
	}

	// Baseline: matching UID allows head_oid fallback to verify merged-or-gone.
	baseChecker := newBranchExpiryChecker(context.Background(), opts, 10)
	defer baseChecker.Close()
	if status, reason := baseChecker.checkBranch(repo, "feat/deleted", featOID); status != "merged-or-gone" {
		t.Fatalf("baseline with owned refs/remotes expected merged-or-gone, got %q (%s)", status, reason)
	}

	// Direct check: foreign UID rejected on refs/remotes anchor itself AND on
	// collectOwnedLooseRemoteRefs.
	foreignUID := *f.o.UID + 1
	remAnc, err := openAnchoredDir(remotesDir)
	if err != nil {
		t.Fatalf("openAnchoredDir(refs/remotes) failed: %v", err)
	}
	if verr := verifyAnchoredDirOwned(remAnc, foreignUID, "loose remote refs directory"); verr == nil {
		remAnc.Close()
		t.Fatalf("verifyAnchoredDirOwned must reject foreign UID on refs/remotes directory")
	}
	remAnc.Close()
	var dummyLoose []string
	if err := collectOwnedLooseRemoteRefs(context.Background(), filepath.Join(repo, ".git"), foreignUID, func(string) {}, &dummyLoose); err == nil {
		t.Fatalf("collectOwnedLooseRemoteRefs must reject foreign UID on refs/remotes directory")
	}

	// End-to-end checkBranch: repo marker verified, then foreign UID encountered
	// on refs/remotes during inspectRepo -> must fail closed to "unknown" and
	// MUST disable the merged head_oid fallback.
	foreignChecker := newBranchExpiryChecker(context.Background(), opts, 10)
	defer foreignChecker.Close()
	if err := foreignChecker.cl.ensureRepoVerified(repo); err != nil {
		t.Fatalf("ensureRepoVerified failed: %v", err)
	}
	foreignChecker.cl.uid = foreignUID
	if status, reason := foreignChecker.checkBranch(repo, "feat/deleted", featOID); status != "unknown" {
		t.Fatalf("foreign-owned refs/remotes must fail closed to unknown (disabling head_oid fallback), got %q (%s)", status, reason)
	}

	// Symlinked refs/remotes directory also fails closed to "unknown".
	altRemotes := filepath.Join(f.base, "alt-remotes")
	if err := os.MkdirAll(altRemotes, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(remotesDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(altRemotes, remotesDir); err != nil {
		t.Fatal(err)
	}
	symChecker := newBranchExpiryChecker(context.Background(), opts, 10)
	defer symChecker.Close()
	if status, reason := symChecker.checkBranch(repo, "feat/deleted", featOID); status != "unknown" {
		t.Fatalf("symlinked refs/remotes must fail closed to unknown, got %q (%s)", status, reason)
	}
}

func TestReviewV9AmbiguousSuffixCannotProveMergeOrSupplyOID(t *testing.T) {
	// Review v9 Finding 1:
	// (a) Deleted "topic" with unmerged recorded head_oid alongside merged
	//     refs/remotes/origin/release/topic (under configured remote "origin")
	//     MUST stay "unknown" + "active_task" (NEVER "merged-or-gone"), AND
	//     `register --branch topic` MUST NOT record origin/release/topic's OID.
	// (b) Stale merged head_oid for deleted "topic2" alongside an unmerged
	//     unconfigured remote ref refs/remotes/foo/bar/topic2 MUST be blocked
	//     as "unknown" + "active_task" (NEVER "merged-or-gone").
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	devRoot := filepath.Join(f.base, "dev")
	repo := filepath.Join(devRoot, "suffix-separation-v9")
	initTestRepo(t, repo)

	runGitTest(t, repo, "remote", "add", "origin", "https://example.invalid/origin.git")

	// Create and merge release/topic into main -> refs/remotes/origin/release/topic
	runGitTest(t, repo, "checkout", "-b", "release/topic")
	f.write(filepath.Join(repo, "rel-topic.txt"), "merged release topic\n")
	runGitTest(t, repo, "add", "rel-topic.txt")
	runGitTest(t, repo, "commit", "-m", "release topic merged")
	releaseTopicOID := runGitTest(t, repo, "rev-parse", "HEAD")
	runGitTest(t, repo, "checkout", "main")
	runGitTest(t, repo, "merge", "--no-ff", "release/topic", "-m", "merge release/topic")
	runGitTest(t, repo, "branch", "-D", "release/topic")

	// Create and merge topic2 into main (stale merged head_oid for part b)
	runGitTest(t, repo, "checkout", "-b", "topic2")
	f.write(filepath.Join(repo, "topic2-merged.txt"), "merged topic2\n")
	runGitTest(t, repo, "add", "topic2-merged.txt")
	runGitTest(t, repo, "commit", "-m", "topic2 merged")
	mergedTopic2OID := runGitTest(t, repo, "rev-parse", "HEAD")
	runGitTest(t, repo, "checkout", "main")
	runGitTest(t, repo, "merge", "--no-ff", "topic2", "-m", "merge topic2")

	// Point origin/main + origin/HEAD at main, and origin/release/topic at merged release/topic
	mainOID := runGitTest(t, repo, "rev-parse", "HEAD")
	runGitTest(t, repo, "update-ref", "refs/remotes/origin/main", mainOID)
	runGitTest(t, repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	runGitTest(t, repo, "update-ref", "refs/remotes/origin/release/topic", releaseTopicOID)

	// Create unmerged commit on topic, then delete local topic (only origin/release/topic remains)
	runGitTest(t, repo, "checkout", "-b", "topic")
	f.write(filepath.Join(repo, "topic-unmerged.txt"), "unmerged topic\n")
	runGitTest(t, repo, "add", "topic-unmerged.txt")
	runGitTest(t, repo, "commit", "-m", "topic unmerged")
	unmergedTopicOID := runGitTest(t, repo, "rev-parse", "HEAD")
	runGitTest(t, repo, "checkout", "main")
	runGitTest(t, repo, "branch", "-D", "topic")

	// Create unmerged commit on unconfigured remote ref refs/remotes/foo/bar/topic2, delete local topic2
	runGitTest(t, repo, "checkout", "topic2")
	f.write(filepath.Join(repo, "topic2-unmerged.txt"), "unmerged foo/bar/topic2\n")
	runGitTest(t, repo, "add", "topic2-unmerged.txt")
	runGitTest(t, repo, "commit", "-m", "topic2 unmerged on unconfigured remote")
	unmergedFooBarTopic2OID := runGitTest(t, repo, "rev-parse", "HEAD")
	runGitTest(t, repo, "checkout", "main")
	runGitTest(t, repo, "update-ref", "refs/remotes/foo/bar/topic2", unmergedFooBarTopic2OID)
	runGitTest(t, repo, "branch", "-D", "topic2")

	f.write(filepath.Join(repo, "artifacts/b-topic-unmerged/shot.png"), "png1")
	f.write(filepath.Join(repo, "artifacts/b-topic2-blocked/shot.png"), "png2")
	regDir := filepath.Join(repo, "artifacts/b-reg-topic")
	f.write(filepath.Join(regDir, "shot.png"), "png3")

	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	f.o.now = func() time.Time { return now }
	f.configure([]any{object{"path": fsDecode(devRoot), "mode": "discover", "max_depth": num(7)}}, nil)

	// Register --branch topic MUST NOT inherit refs/remotes/origin/release/topic's OID
	if code, _, errOut := runCLI(t, f, "register", regDir, "--lifespan", "task", "--purpose", "ambiguous suffix oid test", "--branch", "topic"); code != 0 {
		t.Fatalf("register --branch topic failed (%d): %s", code, errOut)
	}
	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("scan 1 failed: %s", errOut)
	}
	inv := loadSavedInventory(t, f)
	bTopic := findBundleBySuffix(inv, "/artifacts/b-topic-unmerged")
	bTopic2 := findBundleBySuffix(inv, "/artifacts/b-topic2-blocked")
	bReg := findBundleBySuffix(inv, "/artifacts/b-reg-topic")
	if bTopic == nil || bTopic2 == nil || bReg == nil {
		t.Fatalf("missing test bundles: %#v %#v %#v", bTopic, bTopic2, bReg)
	}
	if gotOID := text(obj(bReg["provenance"])["head_oid"]); gotOID != "" {
		t.Fatalf("register --branch topic must NOT record origin/release/topic OID (%s), got %q", releaseTopicOID, gotOID)
	}

	ttl30 := 30
	if err := ApplyDecisions(context.Background(), ApplyDecisionsRequest{
		ConfigPath: f.config,
		StateDir:   f.state,
		Now:        f.o.now,
		Decisions: []DecisionInput{
			{ID: text(bTopic["id"]), Digest: text(bTopic["metadata_digest"]), Choice: "task", TTLDays: &ttl30, Reason: "unmerged topic beside merged origin/release/topic", Branch: &DecisionBranch{Repo: fsDecode(repo), BranchName: "topic", HeadOID: unmergedTopicOID}},
			{ID: text(bTopic2["id"]), Digest: text(bTopic2["metadata_digest"]), Choice: "task", TTLDays: &ttl30, Reason: "stale merged topic2 beside unmerged foo/bar/topic2", Branch: &DecisionBranch{Repo: fsDecode(repo), BranchName: "topic2", HeadOID: mergedTopic2OID}},
		},
	}, f.o); err != nil {
		t.Fatalf("ApplyDecisions failed: %v", err)
	}

	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("scan 2 failed: %s", errOut)
	}
	inv2 := loadSavedInventory(t, f)

	gotTopic := findBundleBySuffix(inv2, "/artifacts/b-topic-unmerged")
	if gotTopic == nil || text(gotTopic["branch_status"]) != "unknown" || text(gotTopic["lifecycle_state"]) != "active_task" {
		t.Fatalf("(a) deleted topic with unmerged head_oid + merged origin/release/topic must be unknown + active_task, got %#v", gotTopic)
	}
	gotTopic2 := findBundleBySuffix(inv2, "/artifacts/b-topic2-blocked")
	if gotTopic2 == nil || text(gotTopic2["branch_status"]) != "unknown" || text(gotTopic2["lifecycle_state"]) != "active_task" {
		t.Fatalf("(b) stale merged head_oid + unmerged unconfigured foo/bar/topic2 must be blocked as unknown + active_task, got %#v", gotTopic2)
	}
}

func TestReviewV9PackedNestedFeatureHeadRefBlocksExpiry(t *testing.T) {
	// Review v9 Finding 2: A packed unmerged ref refs/remotes/team/upstream/feature/HEAD
	// under an UNCONFIGURED remote MUST NOT be dropped by a blanket "/HEAD" suffix
	// filter and MUST block expiry of a stale merged head_oid for "feature/HEAD"
	// (returning "unknown" + "active_task", NEVER "merged-or-gone").
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	devRoot := filepath.Join(f.base, "dev")
	repo := filepath.Join(devRoot, "packed-feature-head-v9")
	initTestRepo(t, repo)

	// Create and merge feature/HEAD into main to produce a stale merged head_oid
	runGitTest(t, repo, "checkout", "-b", "feature/HEAD")
	f.write(filepath.Join(repo, "fh-merged.txt"), "merged feature/HEAD\n")
	runGitTest(t, repo, "add", "fh-merged.txt")
	runGitTest(t, repo, "commit", "-m", "feature/HEAD merged")
	mergedOID := runGitTest(t, repo, "rev-parse", "HEAD")
	runGitTest(t, repo, "checkout", "main")
	runGitTest(t, repo, "merge", "--no-ff", "feature/HEAD", "-m", "merge feature/HEAD")

	// Advance feature/HEAD with an unmerged commit, store under unconfigured
	// refs/remotes/team/upstream/feature/HEAD, delete local branch, and pack all refs!
	runGitTest(t, repo, "checkout", "feature/HEAD")
	f.write(filepath.Join(repo, "fh-unmerged.txt"), "unmerged feature/HEAD\n")
	runGitTest(t, repo, "add", "fh-unmerged.txt")
	runGitTest(t, repo, "commit", "-m", "feature/HEAD unmerged")
	unmergedOID := runGitTest(t, repo, "rev-parse", "HEAD")
	runGitTest(t, repo, "checkout", "main")
	runGitTest(t, repo, "update-ref", "refs/remotes/team/upstream/feature/HEAD", unmergedOID)
	runGitTest(t, repo, "branch", "-D", "feature/HEAD")
	runGitTest(t, repo, "pack-refs", "--all", "--prune")

	f.write(filepath.Join(repo, "artifacts/b-feature-head/shot.png"), "png")
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	f.o.now = func() time.Time { return now }
	f.configure([]any{object{"path": fsDecode(devRoot), "mode": "discover", "max_depth": num(7)}}, nil)

	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("scan 1 failed: %s", errOut)
	}
	inv := loadSavedInventory(t, f)
	b := findBundleBySuffix(inv, "/artifacts/b-feature-head")
	if b == nil {
		t.Fatal("missing b-feature-head bundle")
	}
	ttl30 := 30
	if err := ApplyDecisions(context.Background(), ApplyDecisionsRequest{
		ConfigPath: f.config,
		StateDir:   f.state,
		Now:        f.o.now,
		Decisions: []DecisionInput{
			{ID: text(b["id"]), Digest: text(b["metadata_digest"]), Choice: "task", TTLDays: &ttl30, Reason: "packed feature/HEAD test", Branch: &DecisionBranch{Repo: fsDecode(repo), BranchName: "feature/HEAD", HeadOID: mergedOID}},
		},
	}, f.o); err != nil {
		t.Fatalf("ApplyDecisions failed: %v", err)
	}

	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("scan 2 failed: %s", errOut)
	}
	inv2 := loadSavedInventory(t, f)
	got := findBundleBySuffix(inv2, "/artifacts/b-feature-head")
	if got == nil || text(got["branch_status"]) != "unknown" || text(got["lifecycle_state"]) != "active_task" {
		t.Fatalf("packed unmerged refs/remotes/team/upstream/feature/HEAD must block expiry as unknown + active_task, got %#v", got)
	}
}

func TestReviewV9LayoutBranchLookupUsesConfiguredSlashRemote(t *testing.T) {
	// Review v9 Finding 3: Automatic .agent-tmp/task/<slug> layout lookup MUST
	// match exact configured remotes including names containing "/" (such as
	// team/upstream -> refs/remotes/team/upstream/topic) instead of splitting at
	// the first "/", and MUST NOT match ambiguous suffix refs like origin/release/other.
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	devRoot := filepath.Join(f.base, "dev")
	repo := filepath.Join(devRoot, "layout-slash-remote-v9")
	initTestRepo(t, repo)

	runGitTest(t, repo, "remote", "add", "origin", "https://example.invalid/origin.git")
	runGitTest(t, repo, "remote", "add", "team/upstream", "https://example.invalid/team-upstream.git")

	// Create topic commit, store ONLY under refs/remotes/team/upstream/topic, delete local branch
	runGitTest(t, repo, "checkout", "-b", "topic")
	f.write(filepath.Join(repo, "topic.txt"), "slash remote topic\n")
	runGitTest(t, repo, "add", "topic.txt")
	runGitTest(t, repo, "commit", "-m", "slash remote topic commit")
	topicOID := runGitTest(t, repo, "rev-parse", "HEAD")
	runGitTest(t, repo, "checkout", "main")
	runGitTest(t, repo, "update-ref", "refs/remotes/team/upstream/topic", topicOID)
	runGitTest(t, repo, "branch", "-D", "topic")

	// Also add an unrelated nested ref refs/remotes/origin/release/other (not a remote for "other")
	mainOID := runGitTest(t, repo, "rev-parse", "HEAD")
	runGitTest(t, repo, "update-ref", "refs/remotes/origin/release/other", mainOID)

	f.write(filepath.Join(repo, ".agent-tmp/task/topic/shot.png"), "png1")
	f.write(filepath.Join(repo, ".agent-tmp/task/other/shot.png"), "png2")

	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	f.o.now = func() time.Time { return now }
	f.configure([]any{object{"path": fsDecode(devRoot), "mode": "discover", "max_depth": num(7)}}, nil)

	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("scan failed: %s", errOut)
	}
	inv := loadSavedInventory(t, f)

	bTopic := findBundleBySuffix(inv, "/.agent-tmp/task/topic")
	if bTopic == nil {
		t.Fatal("missing .agent-tmp/task/topic bundle")
	}
	provTopic := obj(bTopic["provenance"])
	if text(provTopic["branch"]) != "topic" || text(provTopic["head_oid"]) != topicOID {
		t.Fatalf("layout .agent-tmp/task/topic must auto-link branch=topic head_oid=%s via configured remote team/upstream, got prov=%#v", topicOID, provTopic)
	}

	bOther := findBundleBySuffix(inv, "/.agent-tmp/task/other")
	if bOther == nil {
		t.Fatal("missing .agent-tmp/task/other bundle")
	}
	provOther := obj(bOther["provenance"])
	if text(provOther["branch"]) != "" || text(provOther["head_oid"]) != "" {
		t.Fatalf("layout .agent-tmp/task/other must NOT link to ambiguous origin/release/other, got prov=%#v", provOther)
	}

	// Review v10 Medium: Configured remote ending in "." (e.g. "team/upstream.")
	// is valid in Git (refs/remotes/team/upstream./dot-topic) and MUST work across
	// layout discovery, register --branch OID capture, and branch expiry.
	runGitTest(t, repo, "remote", "add", "team/upstream.", "https://example.invalid/team-upstream-dot.git")
	runGitTest(t, repo, "checkout", "-b", "dot-topic")
	f.write(filepath.Join(repo, "dot-topic.txt"), "trailing dot remote topic\n")
	runGitTest(t, repo, "add", "dot-topic.txt")
	runGitTest(t, repo, "commit", "-m", "dot remote topic commit")
	dotTopicOID := runGitTest(t, repo, "rev-parse", "HEAD")
	runGitTest(t, repo, "checkout", "main")
	runGitTest(t, repo, "update-ref", "refs/remotes/team/upstream./dot-topic", dotTopicOID)
	runGitTest(t, repo, "branch", "-D", "dot-topic")

	f.write(filepath.Join(repo, ".agent-tmp/task/dot-topic/shot.png"), "png3")
	regDotDir := filepath.Join(repo, "artifacts/b-reg-dot-topic")
	f.write(filepath.Join(regDotDir, "shot.png"), "png4")

	if code, _, errOut := runCLI(t, f, "register", regDotDir, "--lifespan", "task", "--purpose", "trailing dot remote oid test", "--branch", "dot-topic"); code != 0 {
		t.Fatalf("register --branch dot-topic failed (%d): %s", code, errOut)
	}
	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("scan with team/upstream. failed: %s", errOut)
	}
	invDot := loadSavedInventory(t, f)

	bDotLayout := findBundleBySuffix(invDot, "/.agent-tmp/task/dot-topic")
	if bDotLayout == nil {
		t.Fatal("missing .agent-tmp/task/dot-topic bundle")
	}
	provDotLayout := obj(bDotLayout["provenance"])
	if text(provDotLayout["branch"]) != "dot-topic" || text(provDotLayout["head_oid"]) != dotTopicOID {
		t.Fatalf("layout .agent-tmp/task/dot-topic must auto-link via team/upstream., got prov=%#v", provDotLayout)
	}
	if text(bDotLayout["branch_status"]) != "open" {
		t.Fatalf("unmerged refs/remotes/team/upstream./dot-topic must evaluate as open, got %#v", bDotLayout)
	}

	bDotReg := findBundleBySuffix(invDot, "/artifacts/b-reg-dot-topic")
	if bDotReg == nil || text(obj(bDotReg["provenance"])["head_oid"]) != dotTopicOID {
		t.Fatalf("register --branch dot-topic must capture head_oid=%s via team/upstream., got %#v", dotTopicOID, bDotReg)
	}

	// Merge dotTopicOID into main -> refs/remotes/team/upstream./dot-topic is now merged -> merged-or-gone
	runGitTest(t, repo, "merge", "--no-ff", dotTopicOID, "-m", "merge dot-topic")
	if code, _, errOut := runCLI(t, f, "scan"); code != 0 {
		t.Fatalf("post-merge scan with team/upstream. failed: %s", errOut)
	}
	invDotMerged := loadSavedInventory(t, f)
	bDotMerged := findBundleBySuffix(invDotMerged, "/.agent-tmp/task/dot-topic")
	if bDotMerged == nil || text(bDotMerged["branch_status"]) != "merged-or-gone" {
		t.Fatalf("merged refs/remotes/team/upstream./dot-topic must evaluate as merged-or-gone, got %#v", bDotMerged)
	}
}
