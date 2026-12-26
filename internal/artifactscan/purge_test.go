//go:build darwin || linux

package artifactscan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type purgeFixture struct {
	t        *testing.T
	base     string
	home     string
	devRoot  string
	shallow  string
	trashDir string
	cfgPath  string
	stateDir string
	repoDir  string
	uid      uint32
	now      time.Time
}

func newPurgeFixture(t *testing.T) *purgeFixture {
	t.Helper()
	// Use a clean disposable temp dir whose parent is NOT under ~/.t3/userdata
	// (we also pass synthetic Home = filepath.Join(base, "home") so
	// ownerManagedProtectedLocations(home) never overlaps our test temp tree).
	rawBase := t.TempDir()
	base, err := filepath.EvalSymlinks(rawBase)
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	devRoot := filepath.Join(home, "dev")
	shallow := filepath.Join(home, "scratch-shallow")
	trashDir := filepath.Join(home, ".Trash")
	cfgDir := filepath.Join(home, ".config", "agent-artifacts")
	stateDir := filepath.Join(home, ".local", "share", "agent-artifacts")
	repoDir := filepath.Join(devRoot, "demo-repo")

	for _, dir := range []string{home, devRoot, shallow, trashDir, cfgDir, stateDir, repoDir} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	// Initialize a real local Git repository inside devRoot.
	runGitCmd(t, repoDir, "init", "-q")
	runGitCmd(t, repoDir, "config", "user.email", "synthetic@example.invalid")
	runGitCmd(t, repoDir, "config", "user.name", "Synthetic Test")
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("hello\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, repoDir, "add", "README.md")
	runGitCmd(t, repoDir, "commit", "-q", "-m", "initial")

	cfgPath := filepath.Join(cfgDir, "roots.json")
	cfgBytes, err := json.MarshalIndent(map[string]any{
		"schema": rootSchema,
		"roots": []any{
			map[string]any{"path": devRoot, "mode": "discover", "max_depth": 8},
			map[string]any{"path": shallow, "mode": "shallow", "max_depth": 0},
		},
		"limits": map[string]any{"max_files": 10000, "max_seconds": 60},
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, append(cfgBytes, '\n'), 0600); err != nil {
		t.Fatal(err)
	}

	return &purgeFixture{
		t:        t,
		base:     base,
		home:     home,
		devRoot:  devRoot,
		shallow:  shallow,
		trashDir: trashDir,
		cfgPath:  cfgPath,
		stateDir: stateDir,
		repoDir:  repoDir,
		uid:      uint32(os.Getuid()),
		now:      time.Date(2026, 11, 22, 16, 0, 0, 0, time.UTC),
	}
}

func runGitCmd(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = sanitizeGitEnv(os.Environ(), filepath.Dir(dir))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
}

func testNoCGORenameNoReplace(srcAnchor *dirAnchor, srcParentPath, srcName string, dstAnchor *dirAnchor, dstDirPath, dstName string) error {
	if _, err := dstAnchor.root.Lstat(dstName); err == nil {
		return os.ErrExist
	} else if !os.IsNotExist(err) {
		return err
	}
	return os.Rename(filepath.Join(srcParentPath, srcName), filepath.Join(dstDirPath, dstName))
}

func (f *purgeFixture) opts() Options {
	uid := f.uid
	o := Options{
		Home:     f.home,
		UID:      &uid,
		TrashDir: f.trashDir,
		now:      func() time.Time { return f.now },
		lsof: func(context.Context, uint32) ([]byte, error) {
			return []byte("p100\ncsynthetic\nfcwd\nD0x1000001\ni1\nn/\n"), nil
		},
	}
	if !anchoredGitSupported() {
		// On darwin && !cgo builds, anchored posix_spawn git intentionally fails
		// closed; inject systemGit in synthetic test fixtures so non-Git-spawn
		// purge gate tests still exercise live Git checks under CGO_ENABLED=0.
		o.git = systemGit
	}
	if !trashAtomicRenameSupported() {
		// On darwin && !cgo builds, production TrashSink intentionally fails
		// closed (tested explicitly in TestPurgeTrashSinkRefusesENOTSUPAndNoCGOWithoutOverwrite).
		// Inject a test-only rename helper here so non-TrashSink gate and CLI tests
		// remain runnable under scripts/verify.sh (CGO_ENABLED=0).
		o.renameAt = testNoCGORenameNoReplace
	}
	return o
}

func (f *purgeFixture) writeFileAged(path string, content []byte, age time.Duration) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0600); err != nil {
		f.t.Fatal(err)
	}
	ts := f.now.Add(-age)
	if err := os.Chtimes(path, ts, ts); err != nil {
		f.t.Fatal(err)
	}
}

func (f *purgeFixture) scan() object {
	f.t.Helper()
	var out, errOut bytes.Buffer
	code := Run(context.Background(), []string{"--config", f.cfgPath, "--state-dir", f.stateDir, "scan"}, &out, &errOut, f.opts())
	if code != 0 {
		f.t.Fatalf("scan failed (%d): %s", code, errOut.String())
	}
	inv, err := readInventory(context.Background(), filepath.Join(f.stateDir, "inventory.json"))
	if err != nil {
		f.t.Fatal(err)
	}
	return inv
}

func (f *purgeFixture) findBundle(inv object, match func(object) bool) object {
	f.t.Helper()
	for _, v := range arr(inv["bundles"]) {
		b := obj(v)
		if match(b) {
			return b
		}
	}
	f.t.Fatalf("bundle not found in inventory (%d bundles)", len(arr(inv["bundles"])))
	return nil
}

func (f *purgeFixture) decideEphemeral(id, digest string) {
	f.t.Helper()
	err := ApplyDecisions(context.Background(), ApplyDecisionsRequest{
		ConfigPath: f.cfgPath,
		StateDir:   f.stateDir,
		Decisions: []DecisionInput{
			{ID: id, Digest: digest, Choice: "ephemeral", Reason: "Temporary verification output"},
		},
		Now: func() time.Time { return f.now },
	}, f.opts())
	if err != nil {
		f.t.Fatalf("ApplyDecisions failed: %v", err)
	}
}

func TestPurgeMovesVerifiedDirectoryFileGroupAndSingleFileToTrash(t *testing.T) {
	f := newPurgeFixture(t)

	// 1. Directory bundle inside repo _temp/run-1
	dirBundlePath := filepath.Join(f.repoDir, "artifacts", "run-1")
	f.writeFileAged(filepath.Join(dirBundlePath, "shot-1.png"), []byte("png-1"), 20*time.Minute)
	f.writeFileAged(filepath.Join(dirBundlePath, "nested", "shot-2.png"), []byte("png-2"), 20*time.Minute)
	// Pre-populate collision in Trash to verify collision-safe naming!
	if err := os.WriteFile(filepath.Join(f.trashDir, "run-1"), []byte("existing-trash-item"), 0600); err != nil {
		t.Fatal(err)
	}

	// 2. File-group bundle of loose screenshots at repo root (repo root MUST remain intact!).
	fg1 := filepath.Join(f.repoDir, "shot-a.png")
	fg2 := filepath.Join(f.repoDir, "shot-b.png")
	f.writeFileAged(fg1, []byte("fg-a"), 30*time.Minute)
	f.writeFileAged(fg2, []byte("fg-b"), 30*time.Minute)

	// 3. Single files bundle in shallow root.
	singleFile := filepath.Join(f.shallow, "loose-debug.log")
	f.writeFileAged(singleFile, []byte("log-data"), 40*time.Minute)

	inv := f.scan()
	dirB := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dirBundlePath && text(b["kind"]) == "directory" })
	fgB := f.findBundle(inv, func(b object) bool { return text(b["path"]) == f.repoDir && text(b["kind"]) == "file-group" })
	fileB := f.findBundle(inv, func(b object) bool { return text(b["path"]) == singleFile && text(b["kind"]) == "files" })

	for _, b := range []object{dirB, fgB, fileB} {
		f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))
	}

	res, err := Purge(context.Background(), PurgeRequest{
		ConfigPath: f.cfgPath,
		StateDir:   f.stateDir,
		Targets: []PurgeTarget{
			{ID: text(dirB["id"]), Digest: text(dirB["metadata_digest"])},
			{ID: text(fgB["id"]), Digest: text(fgB["metadata_digest"])},
			{ID: text(fileB["id"]), Digest: text(fileB["metadata_digest"])},
		},
		Confirm: true,
		Actor:   "ui",
	}, f.opts())
	if err != nil {
		t.Fatalf("Purge failed: %v", err)
	}
	if res.MovedCount != 3 || res.RefusedCount != 0 || res.Sink != "trash" {
		t.Fatalf("unexpected purge result: %+v", res)
	}
	if !strings.HasPrefix(res.Summary, "Moved 3 items (") || !strings.HasSuffix(res.Summary, ") to Trash") {
		t.Fatalf("dishonest or unexpected summary: %q", res.Summary)
	}
	if strings.Contains(strings.ToLower(res.Summary), "freed") || strings.Contains(strings.ToLower(res.Summary), "reclaimed") {
		t.Fatalf("forbidden space-reclaim wording in summary: %q", res.Summary)
	}

	// Verify original paths are gone, while repo root and README.md and pre-existing Trash item are untouched.
	for _, gone := range []string{dirBundlePath, fg1, fg2, singleFile} {
		if _, err := os.Lstat(gone); !os.IsNotExist(err) {
			t.Fatalf("moved target still exists: %s (err=%v)", gone, err)
		}
	}
	if data, err := os.ReadFile(filepath.Join(f.repoDir, "README.md")); err != nil || string(data) != "hello\n" {
		t.Fatalf("repo root or tracked file was disturbed: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(f.trashDir, "run-1")); err != nil || string(data) != "existing-trash-item" {
		t.Fatalf("pre-existing Trash item was overwritten: %v", err)
	}
	// Verify directory bundle moved atomically under collision-safe name with full contents.
	dirDest := res.Results[0].Destinations[0]
	if dirDest == "run-1" || !strings.HasPrefix(dirDest, "run-1-") {
		t.Fatalf("expected collision-safe Trash name for run-1, got %q", dirDest)
	}
	if got, err := os.ReadFile(filepath.Join(f.trashDir, dirDest, "nested", "shot-2.png")); err != nil || string(got) != "png-2" {
		t.Fatalf("moved directory contents missing in Trash: %v %q", err, string(got))
	}
	// Verify file-group & single file in Trash.
	for _, dst := range append(res.Results[1].Destinations, res.Results[2].Destinations...) {
		if _, err := os.Stat(filepath.Join(f.trashDir, dst)); err != nil {
			t.Fatalf("expected file in Trash %s: %v", dst, err)
		}
	}

	// Verify purge-log.jsonl exists with mode 0600 and valid structured JSONL.
	logPath := filepath.Join(f.stateDir, "purge-log.jsonl")
	logInfo, err := os.Lstat(logPath)
	if err != nil || logInfo.Mode().Perm() != 0600 {
		t.Fatalf("purge-log.jsonl missing or bad mode: %v %v", err, logInfo)
	}
	logBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	logLines := bytes.Split(bytes.TrimSpace(logBytes), []byte{'\n'})
	if len(logLines) < 3 {
		t.Fatalf("expected planned + planned-move + completed JSONL records, got %d:\n%s", len(logLines), string(logBytes))
	}
	var plannedEntry, logEntry map[string]any
	if err := json.Unmarshal(logLines[0], &plannedEntry); err != nil {
		t.Fatalf("invalid planned purge-log.jsonl line: %v", err)
	}
	if err := json.Unmarshal(logLines[len(logLines)-1], &logEntry); err != nil {
		t.Fatalf("invalid completed purge-log.jsonl line: %v", err)
	}
	if plannedEntry["phase"] != "planned" || plannedEntry["batch_id"] != res.BatchID {
		t.Fatalf("unexpected planned purge-log entry: %+v", plannedEntry)
	}
	seenPlannedDirDest := false
	for _, rawLine := range logLines[1 : len(logLines)-1] {
		var pm map[string]any
		if err := json.Unmarshal(rawLine, &pm); err != nil {
			t.Fatalf("invalid planned-move line: %v", err)
		}
		if pm["phase"] == "planned-move" && pm["destination"] == dirDest {
			seenPlannedDirDest = true
		}
	}
	if !seenPlannedDirDest {
		t.Fatalf("planned-move records missing exact collision-safe destination %q:\n%s", dirDest, string(logBytes))
	}
	if logEntry["phase"] != "completed" || logEntry["batch_id"] != res.BatchID || logEntry["actor"] != "ui" || logEntry["sink"] != "trash" {
		t.Fatalf("unexpected completed purge-log entry: %+v", logEntry)
	}

	// Verify inventory.json removed all 3 bundles and decisions.json recorded "purged".
	invAfter, err := readInventory(context.Background(), filepath.Join(f.stateDir, "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(arr(invAfter["bundles"])) != 0 || intValue(obj(invAfter["totals"])["bundles"]) != 0 {
		t.Fatalf("expected 0 bundles in inventory after purge, got %d", len(arr(invAfter["bundles"])))
	}
	decAfter, err := readDecisions(context.Background(), filepath.Join(f.stateDir, "decisions.json"))
	if err != nil {
		t.Fatal(err)
	}
	rec := obj(obj(decAfter["records"])[text(dirB["id"])])
	if obj(rec["purged"]) == nil || text(obj(rec["purged"])["batch_id"]) != res.BatchID {
		t.Fatalf("decisions.json missing purged receipt: %+v", rec)
	}

	// Rescanning after purge must NOT mark the purged record as stale/bundle-absent.
	f.scan()
	decRescan, err := readDecisions(context.Background(), filepath.Join(f.stateDir, "decisions.json"))
	if err != nil {
		t.Fatal(err)
	}
	recAfterScan := obj(obj(decRescan["records"])[text(dirB["id"])])
	if flag(recAfterScan["stale"]) || text(recAfterScan["stale_reason"]) == "bundle-absent" {
		t.Fatalf("purged record reappeared as stale bundle-absent after rescan: %+v", recAfterScan)
	}

	// Restoring the directory from Trash and rescanning must require a fresh decision (never auto purge_ready).
	if err := os.Rename(filepath.Join(f.trashDir, dirDest), dirBundlePath); err != nil {
		t.Fatal(err)
	}
	invRestored := f.scan()
	restoredB := f.findBundle(invRestored, func(b object) bool { return text(b["path"]) == dirBundlePath })
	if text(restoredB["lifecycle_state"]) == "purge_ready" {
		t.Fatalf("restored bundle auto-re-entered purge_ready without fresh decision: %+v", restoredB)
	}
}

func TestPurgeRefusesProtectedAndOverridesStaleEphemeralAndMigratedV1CleanupCandidate(t *testing.T) {
	f := newPurgeFixture(t)

	// 1. Protected bundle (baselines directory) with a migrated v1 cleanup-candidate decision in decisions.json.
	baselineDir := filepath.Join(f.repoDir, "artifacts", "baselines")
	f.writeFileAged(filepath.Join(baselineDir, "gold.png"), []byte("gold"), 30*time.Minute)

	// 2. Normal bundle that becomes protected AFTER scan via updated roots.json.
	laterProtectedDir := filepath.Join(f.repoDir, "artifacts", "later-protected")
	f.writeFileAged(filepath.Join(laterProtectedDir, "shot.png"), []byte("shot"), 30*time.Minute)

	inv := f.scan()
	baseB := f.findBundle(inv, func(b object) bool { return text(b["path"]) == baselineDir })
	laterB := f.findBundle(inv, func(b object) bool { return text(b["path"]) == laterProtectedDir })

	// Hand-write a v1 decisions.json with legacy cleanup-candidate on BOTH bundles!
	v1Dec := map[string]any{
		"schema": decisionSchemaV1,
		"records": map[string]any{
			text(baseB["id"]): map[string]any{
				"path":   baselineDir,
				"digest": text(baseB["metadata_digest"]),
				"stale":  false,
				"decision": map[string]any{
					"choice": "cleanup-candidate",
					"reason": "Legacy v1 cleanup candidate on protected baseline",
					"date":   timestamp(f.now.Add(-time.Hour)),
					"digest": text(baseB["metadata_digest"]),
				},
			},
			text(laterB["id"]): map[string]any{
				"path":   laterProtectedDir,
				"digest": text(laterB["metadata_digest"]),
				"stale":  false,
				"decision": map[string]any{
					"choice": "ephemeral",
					"reason": "Saved before roots.json protected this path",
					"date":   timestamp(f.now.Add(-time.Hour)),
					"digest": text(laterB["metadata_digest"]),
				},
			},
		},
	}
	v1Bytes, _ := json.MarshalIndent(v1Dec, "", "  ")
	if err := os.WriteFile(filepath.Join(f.stateDir, "decisions.json"), v1Bytes, 0600); err != nil {
		t.Fatal(err)
	}

	// Update roots.json to add laterProtectedDir as a protected root.
	cfgBytes, _ := json.MarshalIndent(map[string]any{
		"schema": rootSchema,
		"roots": []any{
			map[string]any{"path": f.devRoot, "mode": "discover", "max_depth": 8},
			map[string]any{"path": laterProtectedDir, "mode": "protected", "max_depth": 8},
		},
		"limits": map[string]any{"max_files": 10000, "max_seconds": 60},
	}, "", "  ")
	if err := os.WriteFile(f.cfgPath, cfgBytes, 0600); err != nil {
		t.Fatal(err)
	}

	res, err := Purge(context.Background(), PurgeRequest{
		ConfigPath: f.cfgPath,
		StateDir:   f.stateDir,
		Targets: []PurgeTarget{
			{ID: text(baseB["id"]), Digest: text(baseB["metadata_digest"])},
			{ID: text(laterB["id"]), Digest: text(laterB["metadata_digest"])},
		},
		Confirm: true,
	}, f.opts())
	if err != nil {
		t.Fatalf("Purge returned unexpected top-level err: %v", err)
	}
	if res.MovedCount != 0 || res.RefusedCount != 2 {
		t.Fatalf("expected 0 moved, 2 refused; got %+v", res)
	}
	if res.Results[0].ErrorCode != "purge-not-eligible" {
		t.Fatalf("protected baseline with v1 cleanup-candidate: got %q want purge-not-eligible", res.Results[0].ErrorCode)
	}
	if res.Results[1].ErrorCode != "path-protected" {
		t.Fatalf("later-protected bundle with saved ephemeral: got %q want path-protected", res.Results[1].ErrorCode)
	}
	// Both directories MUST remain untouched on disk.
	if _, err := os.Stat(filepath.Join(baselineDir, "gold.png")); err != nil {
		t.Fatal("protected baseline file disappeared")
	}
	if _, err := os.Stat(filepath.Join(laterProtectedDir, "shot.png")); err != nil {
		t.Fatal("later-protected file disappeared")
	}
}

func TestPurgeRefusesPostScanGitTrackedMember(t *testing.T) {
	f := newPurgeFixture(t)
	dirPath := filepath.Join(f.repoDir, "artifacts", "tracked-after-scan")
	member := filepath.Join(dirPath, "shot.png")
	f.writeFileAged(member, []byte("png"), 30*time.Minute)

	inv := f.scan()
	b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dirPath })
	f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

	// Track the file in Git AFTER scan & decision!
	runGitCmd(t, f.repoDir, "add", member)

	res, err := Purge(context.Background(), PurgeRequest{
		ConfigPath: f.cfgPath,
		StateDir:   f.stateDir,
		Targets:    []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
		Confirm:    true,
	}, f.opts())
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if res.MovedCount != 0 || res.Results[0].ErrorCode != "git-tracked-or-uncertain" {
		t.Fatalf("expected git-tracked-or-uncertain, got %+v", res.Results[0])
	}
	if _, err := os.Stat(member); err != nil {
		t.Fatal("Git-tracked member was moved")
	}
}

func TestPurgeRefusesNewlyAddedSiblingInsideDirectoryBundle(t *testing.T) {
	f := newPurgeFixture(t)
	dirPath := filepath.Join(f.repoDir, "artifacts", "extra-sibling")
	f.writeFileAged(filepath.Join(dirPath, "a.png"), []byte("a"), 30*time.Minute)

	inv := f.scan()
	b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dirPath })
	f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

	// Drop a new untracked sibling AFTER scan.
	f.writeFileAged(filepath.Join(dirPath, "unexpected.png"), []byte("new"), 30*time.Minute)

	res, err := Purge(context.Background(), PurgeRequest{
		ConfigPath: f.cfgPath,
		StateDir:   f.stateDir,
		Targets:    []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
		Confirm:    true,
	}, f.opts())
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if res.MovedCount != 0 || res.Results[0].ErrorCode != "bundle-changed-since-scan" {
		t.Fatalf("expected bundle-changed-since-scan, got %+v", res.Results[0])
	}
}

func TestPurgeRefusesDigestMismatch(t *testing.T) {
	f := newPurgeFixture(t)
	dirPath := filepath.Join(f.repoDir, "artifacts", "digest-check")
	f.writeFileAged(filepath.Join(dirPath, "a.png"), []byte("a"), 30*time.Minute)

	inv := f.scan()
	b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dirPath })
	f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

	res, err := Purge(context.Background(), PurgeRequest{
		ConfigPath: f.cfgPath,
		StateDir:   f.stateDir,
		Targets:    []PurgeTarget{{ID: text(b["id"]), Digest: strings.Repeat("0", 64)}},
		Confirm:    true,
	}, f.opts())
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if res.MovedCount != 0 || res.Results[0].ErrorCode != "digest-mismatch" {
		t.Fatalf("expected digest-mismatch, got %+v", res.Results[0])
	}
}

func TestPurgeRefusesBundleWithShortenedMemberList(t *testing.T) {
	f := newPurgeFixture(t)
	dir := filepath.Join(f.repoDir, "artifacts", "huge-run")
	for i := range maxBundleMembers + 1 {
		f.writeFileAged(filepath.Join(dir, fmt.Sprintf("shot-%05d.png", i)), []byte("x"), time.Hour)
	}
	cfg, err := os.ReadFile(f.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.cfgPath, bytes.Replace(cfg, []byte("10000"), []byte("100000"), 1), 0600); err != nil {
		t.Fatal(err)
	}
	b := f.findBundle(f.scan(), func(b object) bool { return text(b["path"]) == dir })
	id, metaDigest := text(b["id"]), text(b["metadata_digest"])
	f.decideEphemeral(id, metaDigest)
	refused := func(want string) {
		t.Helper()
		for _, dryRun := range []bool{true, false} {
			res, err := Purge(t.Context(), PurgeRequest{ConfigPath: f.cfgPath, StateDir: f.stateDir, Targets: []PurgeTarget{{ID: id, Digest: metaDigest}}, DryRun: dryRun, Confirm: !dryRun}, f.opts())
			if err != nil || res.MovedFiles != 0 || len(res.Results) != 1 || res.Results[0].ErrorCode != want {
				t.Fatalf("dry run %v: %v %+v", dryRun, err, res)
			}
		}
		if left, err := os.ReadDir(dir); err != nil || len(left) != maxBundleMembers+1 {
			t.Fatalf("files moved: %d left, %v", len(left), err)
		}
	}
	refused("bundle-too-large")
	if res, err := Purge(t.Context(), PurgeRequest{ConfigPath: f.cfgPath, StateDir: f.stateDir, AllPurgeReady: true, DryRun: true}, f.opts()); err != nil || len(res.Results) != 0 {
		t.Fatalf("whole queue includes the bundle: %v %+v", err, res)
	}

	// Without the mark, the short list no longer matches the digest.
	saved := filepath.Join(f.stateDir, "inventory.json")
	inv, err := readInventory(t.Context(), saved)
	if err != nil {
		t.Fatal(err)
	}
	b = f.findBundle(inv, func(b object) bool { return text(b["id"]) == id })
	delete(b, "members_truncated")
	b["files"] = num(len(arr(b["members"])))
	raw, _ := encodeJSON(t.Context(), inv, false)
	if err := os.WriteFile(saved, raw, 0600); err != nil {
		t.Fatal(err)
	}
	refused("digest-mismatch")
}

func TestPurgeRefusesUIDMismatch(t *testing.T) {
	f := newPurgeFixture(t)
	dirPath := filepath.Join(f.repoDir, "artifacts", "uid-check")
	f.writeFileAged(filepath.Join(dirPath, "a.png"), []byte("a"), 30*time.Minute)

	inv := f.scan()
	b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dirPath })
	f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

	o := f.opts()
	otherUID := f.uid + 999
	o.targetUID = &otherUID
	res, err := Purge(context.Background(), PurgeRequest{
		ConfigPath: f.cfgPath,
		StateDir:   f.stateDir,
		Targets:    []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
		Confirm:    true,
	}, o)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if res.MovedCount != 0 || res.Results[0].ErrorCode != "uid-mismatch" {
		t.Fatalf("expected uid-mismatch, got %+v", res.Results[0])
	}
}

func TestPurgeRefusesHardLinkNlinkGreaterThanOne(t *testing.T) {
	f := newPurgeFixture(t)
	dirPath := filepath.Join(f.repoDir, "artifacts", "hardlink-dir")
	member := filepath.Join(dirPath, "a.png")
	f.writeFileAged(member, []byte("a"), 30*time.Minute)
	single := filepath.Join(f.shallow, "hardlink-single.log")
	f.writeFileAged(single, []byte("log"), 30*time.Minute)

	inv := f.scan()
	dirB := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dirPath })
	fileB := f.findBundle(inv, func(b object) bool { return text(b["path"]) == single })
	f.decideEphemeral(text(dirB["id"]), text(dirB["metadata_digest"]))
	f.decideEphemeral(text(fileB["id"]), text(fileB["metadata_digest"]))

	// Create hard links (Nlink becomes 2).
	if err := os.Link(member, filepath.Join(f.base, "hardlink-alias-1.png")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(single, filepath.Join(f.base, "hardlink-alias-2.log")); err != nil {
		t.Fatal(err)
	}

	res, err := Purge(context.Background(), PurgeRequest{
		ConfigPath: f.cfgPath,
		StateDir:   f.stateDir,
		Targets: []PurgeTarget{
			{ID: text(dirB["id"]), Digest: text(dirB["metadata_digest"])},
			{ID: text(fileB["id"]), Digest: text(fileB["metadata_digest"])},
		},
		Confirm: true,
	}, f.opts())
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if res.MovedCount != 0 || res.Results[0].ErrorCode != "hard-link-refused" || res.Results[1].ErrorCode != "hard-link-refused" {
		t.Fatalf("expected hard-link-refused for both, got %+v", res.Results)
	}
}

func TestPurgeRefusesSensitiveAndDisqualifyingFilenames(t *testing.T) {
	cases := []struct {
		name     string
		filename string
	}{
		{"dotenv", ".env.local"},
		{"credentials", "credentials.json"},
		{"token", "api_token.log"},
		{"secret-key", "service.key"},
		{"lockfile", "state.lock"},
		{"nested-git", ".git"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sub := newPurgeFixture(t)
			dirPath := filepath.Join(sub.repoDir, "artifacts", "disqual-"+tc.name)
			sub.writeFileAged(filepath.Join(dirPath, "ok.png"), []byte("ok"), 30*time.Minute)
			inv := sub.scan()
			b := sub.findBundle(inv, func(b object) bool { return text(b["path"]) == dirPath })
			sub.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

			// Drop disqualifying entry inside the directory bundle.
			sub.writeFileAged(filepath.Join(dirPath, tc.filename), []byte("disqual"), 30*time.Minute)

			res, err := Purge(context.Background(), PurgeRequest{
				ConfigPath: sub.cfgPath,
				StateDir:   sub.stateDir,
				Targets:    []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
				Confirm:    true,
			}, sub.opts())
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			// Note: top-level .git in a directory bundle returns path-protected (Git repo root guard),
			// while sensitive/credential/lock entries return refuse-disqualified-member.
			wantCode := "refuse-disqualified-member"
			if tc.filename == ".git" {
				wantCode = "path-protected"
			}
			if res.MovedCount != 0 || res.Results[0].ErrorCode != wantCode {
				t.Fatalf("%s: got %+v want %s", tc.name, res.Results[0], wantCode)
			}
		})
	}
}

func TestPurgeRefusesOutsideRootScanRootAndRepoRoot(t *testing.T) {
	f := newPurgeFixture(t)
	outsideDir := filepath.Join(f.base, "outside-root", "run-1")
	outsideFile := filepath.Join(outsideDir, "a.png")
	f.writeFileAged(outsideFile, []byte("out"), 30*time.Minute)

	// Synthesize inventory records pointing at:
	// 1. outside configured roots
	// 2. scan root itself (f.devRoot)
	// 3. Git repo root itself (f.repoDir)
	makeSyntheticBundle := func(id, bundlePath, filePath string) object {
		info, err := os.Lstat(filePath)
		if err != nil {
			t.Fatal(err)
		}
		m, err := fileMetadata(info)
		if err != nil {
			t.Fatal(err)
		}
		rel, _ := filepath.Rel(bundlePath, filePath)
		members := []any{
			object{
				"path":          filePath,
				"relative_path": rel,
				"type":          "png",
				"dev":           json.Number(fmt.Sprintf("%d", m.Dev)),
				"ino":           json.Number(fmt.Sprintf("%d", m.Ino)),
				"size":          json.Number(fmt.Sprintf("%d", m.Size)),
				"mtime_ns":      json.Number(fmt.Sprintf("%d", m.NS)),
			},
		}
		dig, _ := digest(context.Background(), members)
		return object{
			"id": id, "path": bundlePath, "project": nil, "kind": "directory",
			"files": num(1), "bytes": num(int(m.Size)), "newest_mtime": timestamp(f.now.Add(-30 * time.Minute)),
			"types": object{"png": num(1)}, "git": object{"tracked": num(0), "ignored": num(0), "untracked": num(1), "not_repo": num(0), "unknown": num(0)},
			"protected": false, "protection_reasons": []any{}, "complete": true,
			"metadata_digest": dig, "members": members,
			"assessment": nil, "decision": nil, "review_state": "new", "lifecycle_state": "needs_review",
		}
	}

	bOutside := makeSyntheticBundle("aa-outside00000001", outsideDir, outsideFile)
	repoFile := filepath.Join(f.repoDir, "README.md")
	bScanRoot := makeSyntheticBundle("aa-scanroot0000002", f.devRoot, repoFile)
	bRepoRoot := makeSyntheticBundle("aa-reporoot0000003", f.repoDir, repoFile)

	inv := object{
		"schema":    inventorySchema,
		"state_dir": f.stateDir,
		"scan": object{
			"started_at": timestamp(f.now), "completed_at": timestamp(f.now),
			"duration_seconds": json.Number("0.1"), "complete": true, "roots": []any{}, "warnings": []any{},
		},
		"totals":  object{"files": num(3), "bytes": num(30), "bundles": num(3), "protected_bundles": num(0)},
		"bundles": []any{bOutside, bScanRoot, bRepoRoot},
	}
	dec := object{"schema": decisionSchema, "records": object{}}
	for _, b := range []object{bOutside, bScanRoot, bRepoRoot} {
		obj(dec["records"])[text(b["id"])] = object{
			"path": b["path"], "digest": b["metadata_digest"], "member_count": b["files"], "stale": false,
			"decision": object{"choice": "ephemeral", "reason": "Synthetic test", "date": timestamp(f.now.Add(-time.Hour)), "digest": b["metadata_digest"]},
		}
	}
	invBytes, _ := encodeJSON(context.Background(), inv, true)
	decBytes, _ := encodeJSON(context.Background(), dec, true)
	if err := os.WriteFile(filepath.Join(f.stateDir, "inventory.json"), invBytes, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.stateDir, "decisions.json"), decBytes, 0600); err != nil {
		t.Fatal(err)
	}

	res, err := Purge(context.Background(), PurgeRequest{
		ConfigPath: f.cfgPath,
		StateDir:   f.stateDir,
		Targets: []PurgeTarget{
			{ID: text(bOutside["id"]), Digest: text(bOutside["metadata_digest"])},
			{ID: text(bScanRoot["id"]), Digest: text(bScanRoot["metadata_digest"])},
			{ID: text(bRepoRoot["id"]), Digest: text(bRepoRoot["metadata_digest"])},
		},
		Confirm: true,
	}, f.opts())
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if res.MovedCount != 0 || res.RefusedCount != 3 {
		t.Fatalf("expected 0 moved, 3 refused; got %+v", res)
	}
	if res.Results[0].ErrorCode != "path-outside-root" {
		t.Fatalf("outside root: got %q want path-outside-root", res.Results[0].ErrorCode)
	}
	if res.Results[1].ErrorCode != "path-protected" {
		t.Fatalf("scan root itself: got %q want path-protected", res.Results[1].ErrorCode)
	}
	if res.Results[2].ErrorCode != "path-protected" {
		t.Fatalf("repo root itself: got %q want path-protected", res.Results[2].ErrorCode)
	}
}

func TestPurgeCooldownFiveMinutesAndExplicitOverride(t *testing.T) {
	f := newPurgeFixture(t)
	recentDir := filepath.Join(f.repoDir, "artifacts", "recent-run")
	f.writeFileAged(filepath.Join(recentDir, "shot.png"), []byte("fresh"), 2*time.Minute)

	inv := f.scan()
	b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == recentDir })
	f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

	// Default (OverrideCooldown: false) refuses with recently-modified.
	res1, err := Purge(context.Background(), PurgeRequest{
		ConfigPath: f.cfgPath,
		StateDir:   f.stateDir,
		Targets:    []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
		Confirm:    true,
	}, f.opts())
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if res1.MovedCount != 0 || res1.Results[0].ErrorCode != "recently-modified" {
		t.Fatalf("expected recently-modified, got %+v", res1.Results[0])
	}

	// Explicit OverrideCooldown: true moves cleanly.
	res2, err := Purge(context.Background(), PurgeRequest{
		ConfigPath:       f.cfgPath,
		StateDir:         f.stateDir,
		Targets:          []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
		Confirm:          true,
		OverrideCooldown: true,
	}, f.opts())
	if err != nil {
		t.Fatalf("override purge err: %v", err)
	}
	if res2.MovedCount != 1 || res2.Results[0].Outcome != "moved" {
		t.Fatalf("expected moved with cooldown override, got %+v", res2)
	}
}

func TestPurgeRefusesActiveProcessCwdOpenFDAndGitLockfiles(t *testing.T) {
	f := newPurgeFixture(t)
	dirPath := filepath.Join(f.repoDir, "artifacts", "in-use-dir")
	member := filepath.Join(dirPath, "shot.png")
	f.writeFileAged(member, []byte("active"), 30*time.Minute)

	inv := f.scan()
	b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dirPath })
	f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

	// 1. Active process cwd inside target directory.
	oCwd := f.opts()
	oCwd.lsof = func(context.Context, uint32) ([]byte, error) {
		return []byte(fmt.Sprintf("p4242\ncbash\nfcwd\nn%s\n", dirPath)), nil
	}
	resCwd, err := Purge(context.Background(), PurgeRequest{
		ConfigPath: f.cfgPath, StateDir: f.stateDir,
		Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
		Confirm: true,
	}, oCwd)
	if err != nil || resCwd.MovedCount != 0 || resCwd.Results[0].ErrorCode != "target-in-use" {
		t.Fatalf("cwd in-use: err=%v res=%+v", err, resCwd)
	}

	// 2. Active process open file descriptor on member inside target.
	oFD := f.opts()
	oFD.lsof = func(context.Context, uint32) ([]byte, error) {
		return []byte(fmt.Sprintf("p4243\ncnode\nf7\nn%s\n", member)), nil
	}
	resFD, err := Purge(context.Background(), PurgeRequest{
		ConfigPath: f.cfgPath, StateDir: f.stateDir,
		Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
		Confirm: true,
	}, oFD)
	if err != nil || resFD.MovedCount != 0 || resFD.Results[0].ErrorCode != "target-in-use" {
		t.Fatalf("fd in-use: err=%v res=%+v", err, resFD)
	}

	// 3. Active .git/index.lock -> repo-git-locked.
	indexLock := filepath.Join(f.repoDir, ".git", "index.lock")
	if err := os.WriteFile(indexLock, []byte("lock"), 0600); err != nil {
		t.Fatal(err)
	}
	resIdx, err := Purge(context.Background(), PurgeRequest{
		ConfigPath: f.cfgPath, StateDir: f.stateDir,
		Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
		Confirm: true,
	}, f.opts())
	_ = os.Remove(indexLock)
	if err != nil || resIdx.MovedCount != 0 || resIdx.Results[0].ErrorCode != "repo-git-locked" {
		t.Fatalf("index.lock: err=%v res=%+v", err, resIdx)
	}

	// 4. Active .git/HEAD.lock -> repo-git-locked.
	headLock := filepath.Join(f.repoDir, ".git", "HEAD.lock")
	if err := os.WriteFile(headLock, []byte("lock"), 0600); err != nil {
		t.Fatal(err)
	}
	resHead, err := Purge(context.Background(), PurgeRequest{
		ConfigPath: f.cfgPath, StateDir: f.stateDir,
		Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
		Confirm: true,
	}, f.opts())
	_ = os.Remove(headLock)
	if err != nil || resHead.MovedCount != 0 || resHead.Results[0].ErrorCode != "repo-git-locked" {
		t.Fatalf("HEAD.lock: err=%v res=%+v", err, resHead)
	}
}

func TestPurgeFailsClosedWhenProcessCheckUnavailable(t *testing.T) {
	f := newPurgeFixture(t)
	dirPath := filepath.Join(f.repoDir, "artifacts", "lsof-fail-closed")
	f.writeFileAged(filepath.Join(dirPath, "shot.png"), []byte("x"), 30*time.Minute)

	inv := f.scan()
	b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dirPath })
	f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

	cases := []struct {
		name string
		fn   func(context.Context, uint32) ([]byte, error)
	}{
		{"missing-or-exit-error", func(context.Context, uint32) ([]byte, error) { return nil, errors.New("exit status 1") }},
		{"timeout", func(context.Context, uint32) ([]byte, error) { return nil, context.DeadlineExceeded }},
		{"empty-output", func(context.Context, uint32) ([]byte, error) { return []byte(""), nil }},
		{"unparseable-output", func(context.Context, uint32) ([]byte, error) { return []byte("!!!garbage\n"), nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := f.opts()
			o.lsof = tc.fn
			res, err := Purge(context.Background(), PurgeRequest{
				ConfigPath: f.cfgPath, StateDir: f.stateDir,
				Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
				Confirm: true,
			}, o)
			if err != nil || res.MovedCount != 0 || res.Results[0].ErrorCode != "process-check-unavailable" {
				t.Fatalf("%s: err=%v res=%+v", tc.name, err, res)
			}
		})
	}
}

func TestPurgeRefusesCrossVolumeEXDEVWithoutCopyDelete(t *testing.T) {
	f := newPurgeFixture(t)
	dirPath := filepath.Join(f.repoDir, "artifacts", "exdev-dir")
	member := filepath.Join(dirPath, "shot.png")
	f.writeFileAged(member, []byte("keep-safe"), 30*time.Minute)

	inv := f.scan()
	b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dirPath })
	f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

	o := f.opts()
	o.renameAt = func(*dirAnchor, string, string, *dirAnchor, string, string) error {
		return syscall.EXDEV
	}
	res, err := Purge(context.Background(), PurgeRequest{
		ConfigPath: f.cfgPath, StateDir: f.stateDir,
		Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
		Confirm: true,
	}, o)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if res.MovedCount != 0 || res.Results[0].ErrorCode != "cross-volume-refused" {
		t.Fatalf("expected cross-volume-refused, got %+v", res.Results[0])
	}
	if data, err := os.ReadFile(member); err != nil || string(data) != "keep-safe" {
		t.Fatalf("EXDEV refusal disturbed original file: %v", err)
	}
	entries, _ := os.ReadDir(f.trashDir)
	if len(entries) != 0 {
		t.Fatalf("EXDEV refusal left files in Trash: %d", len(entries))
	}
}

func TestPurgeSymlinkMatrixAcrossFilesFileGroupAndDirectory(t *testing.T) {
	victimDir := filepath.Join(t.TempDir(), "victim")
	if err := os.MkdirAll(victimDir, 0700); err != nil {
		t.Fatal(err)
	}
	victimFile := filepath.Join(victimDir, "precious.txt")
	if err := os.WriteFile(victimFile, []byte("precious"), 0600); err != nil {
		t.Fatal(err)
	}

	kinds := []string{"files", "file-group", "directory"}
	scenarios := []string{"ancestor-symlink", "target-symlink", "toctou-swap-before-move", "hidden-child-symlink"}

	for _, kind := range kinds {
		for _, scenario := range scenarios {
			if scenario == "hidden-child-symlink" && kind != "directory" {
				continue
			}
			t.Run(kind+"/"+scenario, func(t *testing.T) {
				f := newPurgeFixture(t)
				var bundlePath, memberPath, ancestorToSwap string

				switch kind {
				case "files":
					// Use a non-shallow bundles root with a nested subdir for ancestor test, or shallow root.
					subRoot := filepath.Join(f.home, "shallow-sub")
					if err := os.MkdirAll(subRoot, 0700); err != nil {
						t.Fatal(err)
					}
					// Update config so subRoot is shallow and also allow nested parent for ancestor swap.
					nestedRoot := filepath.Join(f.home, "nested-files-root")
					ancestorToSwap = filepath.Join(nestedRoot, "anc")
					if err := os.MkdirAll(ancestorToSwap, 0700); err != nil {
						t.Fatal(err)
					}
					if scenario == "ancestor-symlink" {
						memberPath = filepath.Join(ancestorToSwap, "solo.log")
					} else {
						memberPath = filepath.Join(f.shallow, "solo.log")
					}
					bundlePath = memberPath
					f.writeFileAged(memberPath, []byte("solo"), 30*time.Minute)
					if scenario == "ancestor-symlink" {
						// Configure nestedRoot as discover root and synthesize a files bundle inside anc/.
						cfgBytes, _ := json.MarshalIndent(map[string]any{
							"schema": rootSchema,
							"roots": []any{
								map[string]any{"path": f.devRoot, "mode": "discover", "max_depth": 8},
								map[string]any{"path": f.shallow, "mode": "shallow", "max_depth": 0},
								map[string]any{"path": nestedRoot, "mode": "discover", "max_depth": 8},
							},
						}, "", "  ")
						if err := os.WriteFile(f.cfgPath, cfgBytes, 0600); err != nil {
							t.Fatal(err)
						}
					}
				case "file-group":
					ancestorToSwap = filepath.Join(f.repoDir, "fg-parent")
					if err := os.MkdirAll(ancestorToSwap, 0700); err != nil {
						t.Fatal(err)
					}
					bundlePath = ancestorToSwap
					memberPath = filepath.Join(ancestorToSwap, "shot-1.png")
					f.writeFileAged(memberPath, []byte("fg1"), 30*time.Minute)
					f.writeFileAged(filepath.Join(ancestorToSwap, "shot-2.png"), []byte("fg2"), 30*time.Minute)
				case "directory":
					ancestorToSwap = filepath.Join(f.repoDir, "artifacts")
					bundlePath = filepath.Join(ancestorToSwap, "sym-run")
					memberPath = filepath.Join(bundlePath, "shot-1.png")
					f.writeFileAged(memberPath, []byte("dir1"), 30*time.Minute)
				}

				// Build clean inventory + ephemeral decision for this exact bundle.
				var b object
				if kind == "files" && scenario == "ancestor-symlink" {
					info, err := os.Lstat(memberPath)
					if err != nil {
						t.Fatal(err)
					}
					m, _ := fileMetadata(info)
					members := []any{object{
						"path": memberPath, "relative_path": filepath.Base(memberPath), "type": "log",
						"dev": json.Number(fmt.Sprintf("%d", m.Dev)), "ino": json.Number(fmt.Sprintf("%d", m.Ino)),
						"size": json.Number(fmt.Sprintf("%d", m.Size)), "mtime_ns": json.Number(fmt.Sprintf("%d", m.NS)),
					}}
					dig, _ := digest(context.Background(), members)
					b = object{
						"id": bundleID("files", memberPath), "path": memberPath, "project": nil, "kind": "files",
						"files": num(1), "bytes": num(int(m.Size)), "newest_mtime": timestamp(f.now.Add(-30 * time.Minute)),
						"types": object{"log": num(1)}, "git": object{"tracked": num(0), "ignored": num(0), "untracked": num(0), "not_repo": num(1), "unknown": num(0)},
						"protected": false, "protection_reasons": []any{}, "complete": true,
						"metadata_digest": dig, "members": members, "assessment": nil, "decision": nil,
						"review_state": "new", "lifecycle_state": "needs_review",
					}
					inv := object{
						"schema": inventorySchema, "state_dir": f.stateDir,
						"scan":    object{"started_at": timestamp(f.now), "completed_at": timestamp(f.now), "duration_seconds": json.Number("0.1"), "complete": true, "roots": []any{}, "warnings": []any{}},
						"totals":  object{"files": num(1), "bytes": num(int(m.Size)), "bundles": num(1), "protected_bundles": num(0)},
						"bundles": []any{b},
					}
					invBytes, _ := encodeJSON(context.Background(), inv, true)
					if err := os.WriteFile(filepath.Join(f.stateDir, "inventory.json"), invBytes, 0600); err != nil {
						t.Fatal(err)
					}
				} else {
					inv := f.scan()
					b = f.findBundle(inv, func(cand object) bool { return text(cand["path"]) == bundlePath && text(cand["kind"]) == kind })
				}
				f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

				o := f.opts()
				switch scenario {
				case "ancestor-symlink":
					if err := os.RemoveAll(ancestorToSwap); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(victimDir, ancestorToSwap); err != nil {
						t.Fatal(err)
					}
				case "target-symlink":
					if kind == "directory" {
						if err := os.RemoveAll(bundlePath); err != nil {
							t.Fatal(err)
						}
						if err := os.Symlink(victimDir, bundlePath); err != nil {
							t.Fatal(err)
						}
					} else {
						if err := os.Remove(memberPath); err != nil {
							t.Fatal(err)
						}
						if err := os.Symlink(victimFile, memberPath); err != nil {
							t.Fatal(err)
						}
					}
				case "toctou-swap-before-move":
					o.beforeMove = func(_ string, targetPath string) error {
						if kind == "directory" {
							if err := os.RemoveAll(targetPath); err != nil {
								return err
							}
							return os.Symlink(victimDir, targetPath)
						}
						if err := os.Remove(targetPath); err != nil {
							return err
						}
						return os.Symlink(victimFile, targetPath)
					}
				case "hidden-child-symlink":
					if err := os.Symlink(victimFile, filepath.Join(bundlePath, "hidden-link.png")); err != nil {
						t.Fatal(err)
					}
				}

				res, err := Purge(context.Background(), PurgeRequest{
					ConfigPath: f.cfgPath, StateDir: f.stateDir,
					Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
					Confirm: true,
				}, o)
				if err != nil {
					t.Fatalf("unexpected err: %v", err)
				}
				if res.MovedCount != 0 || res.Results[0].ErrorCode != "target-symlink" {
					t.Fatalf("%s/%s: got %+v want target-symlink", kind, scenario, res.Results[0])
				}
				// Victim file MUST remain untouched!
				if data, err := os.ReadFile(victimFile); err != nil || string(data) != "precious" {
					t.Fatalf("victim file was harmed during symlink test: %v", err)
				}
			})
		}
	}
}

func TestPurgePartialBatchSafetyAndAuditLog(t *testing.T) {
	f := newPurgeFixture(t)
	goodDir := filepath.Join(f.repoDir, "artifacts", "good-batch")
	badDir := filepath.Join(f.repoDir, "artifacts", "recent-batch")
	f.writeFileAged(filepath.Join(goodDir, "a.png"), []byte("good-bytes"), 30*time.Minute)
	f.writeFileAged(filepath.Join(badDir, "b.png"), []byte("recent-bytes"), 1*time.Minute)

	inv := f.scan()
	goodB := f.findBundle(inv, func(b object) bool { return text(b["path"]) == goodDir })
	badB := f.findBundle(inv, func(b object) bool { return text(b["path"]) == badDir })
	f.decideEphemeral(text(goodB["id"]), text(goodB["metadata_digest"]))
	f.decideEphemeral(text(badB["id"]), text(badB["metadata_digest"]))

	res, err := Purge(context.Background(), PurgeRequest{
		ConfigPath: f.cfgPath, StateDir: f.stateDir,
		Targets: []PurgeTarget{
			{ID: text(badB["id"]), Digest: text(badB["metadata_digest"])},
			{ID: text(goodB["id"]), Digest: text(goodB["metadata_digest"])},
		},
		Confirm: true,
		Actor:   "ui",
	}, f.opts())
	if err != nil {
		t.Fatalf("partial batch err: %v", err)
	}
	if res.MovedCount != 1 || res.RefusedCount != 1 {
		t.Fatalf("expected 1 moved, 1 refused; got %+v", res)
	}
	if res.Results[0].Outcome != "refused" || res.Results[0].ErrorCode != "recently-modified" {
		t.Fatalf("expected first refused recently-modified, got %+v", res.Results[0])
	}
	if res.Results[1].Outcome != "moved" {
		t.Fatalf("expected second moved, got %+v", res.Results[1])
	}
	if _, err := os.Stat(filepath.Join(badDir, "b.png")); err != nil {
		t.Fatal("refused bundle was moved")
	}
	if _, err := os.Lstat(goodDir); !os.IsNotExist(err) {
		t.Fatal("moved bundle still exists")
	}
	invAfter, err := readInventory(context.Background(), filepath.Join(f.stateDir, "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(arr(invAfter["bundles"])) != 1 || text(obj(arr(invAfter["bundles"])[0])["id"]) != text(badB["id"]) {
		t.Fatalf("expected only refused bundle remaining in inventory, got %+v", invAfter["bundles"])
	}
}

func TestPurgeCLIDryRunAndConfirmDigestFlow(t *testing.T) {
	f := newPurgeFixture(t)
	dirPath := filepath.Join(f.repoDir, "artifacts", "cli-purge-run")
	f.writeFileAged(filepath.Join(dirPath, "shot.png"), []byte("cli-png-data"), 30*time.Minute)

	inv := f.scan()
	b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dirPath })
	f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

	// 1. --dry-run makes zero filesystem changes and emits confirm_digest.
	var dryOut, dryErr bytes.Buffer
	code := Run(context.Background(), []string{"--config", f.cfgPath, "--state-dir", f.stateDir, "purge", "--dry-run", "--all-purge-ready"}, &dryOut, &dryErr, f.opts())
	if code != 0 {
		t.Fatalf("dry-run failed (%d): %s", code, dryErr.String())
	}
	var dryRes PurgeResult
	if err := json.Unmarshal(dryOut.Bytes(), &dryRes); err != nil {
		t.Fatalf("dry-run invalid json: %v\n%s", err, dryOut.String())
	}
	if !dryRes.DryRun || dryRes.MovedCount != 0 || dryRes.EligibleCount != 1 || dryRes.ConfirmDigest == "" || dryRes.Summary != "Moved 0 items to Trash (dry run)" {
		t.Fatalf("unexpected dry-run result: %+v", dryRes)
	}
	if _, err := os.Stat(filepath.Join(dirPath, "shot.png")); err != nil {
		t.Fatal("dry-run modified filesystem")
	}
	if _, err := os.Lstat(filepath.Join(f.stateDir, "purge-log.jsonl")); !os.IsNotExist(err) {
		t.Fatal("dry-run wrote purge-log.jsonl")
	}

	// 2. Wrong --confirm-digest fails with exit code 1 and makes zero moves.
	var badOut, badErr bytes.Buffer
	code = Run(context.Background(), []string{"--config", f.cfgPath, "--state-dir", f.stateDir, "purge", "--confirm-digest", strings.Repeat("f", 64), "--all-purge-ready"}, &badOut, &badErr, f.opts())
	if code == 0 || !strings.Contains(badErr.String(), "confirm-digest-mismatch") {
		t.Fatalf("wrong confirm-digest expected failure, got code=%d err=%s", code, badErr.String())
	}
	if _, err := os.Stat(filepath.Join(dirPath, "shot.png")); err != nil {
		t.Fatal("wrong confirm-digest moved files")
	}

	// 3. Exact --confirm-digest moves cleanly and reports honest "Moved 1 item (...) to Trash".
	var execOut, execErr bytes.Buffer
	code = Run(context.Background(), []string{"--config", f.cfgPath, "--state-dir", f.stateDir, "purge", "--confirm-digest", dryRes.ConfirmDigest, "--all-purge-ready"}, &execOut, &execErr, f.opts())
	if code != 0 {
		t.Fatalf("confirmed purge failed (%d): %s", code, execErr.String())
	}
	var execRes PurgeResult
	if err := json.Unmarshal(execOut.Bytes(), &execRes); err != nil {
		t.Fatalf("confirmed purge invalid json: %v\n%s", err, execOut.String())
	}
	if execRes.MovedCount != 1 || !strings.HasPrefix(execRes.Summary, "Moved 1 item (") || !strings.HasSuffix(execRes.Summary, ") to Trash") {
		t.Fatalf("unexpected confirmed purge result: %+v", execRes)
	}
	if _, err := os.Lstat(dirPath); !os.IsNotExist(err) {
		t.Fatal("confirmed CLI purge did not move directory")
	}
}

// --- Cross-family review v1 regression tests (Findings 1 through 10) ---

func TestPurgeRevalidatesAncestryDirectoryWalkAndPostMoveIdentityAtMoveBoundary(t *testing.T) {
	t.Run("parent-relocated-after-prep", func(t *testing.T) {
		f := newPurgeFixture(t)
		parentDir := filepath.Join(f.repoDir, "artifacts")
		dirPath := filepath.Join(parentDir, "relocate-run")
		f.writeFileAged(filepath.Join(dirPath, "shot.png"), []byte("data"), 30*time.Minute)
		outside := filepath.Join(f.home, "outside-moved")

		inv := f.scan()
		b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dirPath })
		f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

		o := f.opts()
		o.beforeBundleReverify = func(string) {
			_ = os.Rename(parentDir, outside)
			_ = os.Symlink(outside, parentDir)
		}
		res, err := Purge(context.Background(), PurgeRequest{
			ConfigPath: f.cfgPath, StateDir: f.stateDir,
			Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
			Confirm: true,
		}, o)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if res.MovedCount != 0 || res.Results[0].ErrorCode != "target-symlink" {
			t.Fatalf("expected target-symlink on relocated parent, got %+v", res.Results[0])
		}
		if _, err := os.Stat(filepath.Join(outside, "relocate-run", "shot.png")); err != nil {
			t.Fatalf("relocated parent contents were disturbed: %v", err)
		}
	})

	t.Run("dir-new-file-and-empty-subdir-and-symlink-and-git-after-prep", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			mutate   func(dir string)
			wantCode string
		}{
			{
				name: "new-file",
				mutate: func(dir string) {
					_ = os.WriteFile(filepath.Join(dir, "unexpected.txt"), []byte("new"), 0600)
				},
				wantCode: "bundle-changed-since-scan",
			},
			{
				name: "new-empty-subdir",
				mutate: func(dir string) {
					_ = os.Mkdir(filepath.Join(dir, "empty-subdir"), 0700)
				},
				wantCode: "bundle-changed-since-scan",
			},
			{
				name: "new-symlink",
				mutate: func(dir string) {
					_ = os.Symlink("/etc/hosts", filepath.Join(dir, "sneaky-link"))
				},
				wantCode: "target-symlink",
			},
			{
				name: "new-git-dir",
				mutate: func(dir string) {
					_ = os.Mkdir(filepath.Join(dir, ".git"), 0700)
				},
				wantCode: "path-protected",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newPurgeFixture(t)
				dirPath := filepath.Join(f.repoDir, "artifacts", "race-"+tc.name)
				f.writeFileAged(filepath.Join(dirPath, "shot.png"), []byte("orig"), 30*time.Minute)

				inv := f.scan()
				b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dirPath })
				f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

				o := f.opts()
				o.beforeBundleReverify = func(string) { tc.mutate(dirPath) }
				res, err := Purge(context.Background(), PurgeRequest{
					ConfigPath: f.cfgPath, StateDir: f.stateDir,
					Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
					Confirm: true,
				}, o)
				if err != nil {
					t.Fatalf("unexpected err: %v", err)
				}
				if res.MovedCount != 0 || res.Results[0].ErrorCode != tc.wantCode {
					t.Fatalf("%s: got %+v want %s", tc.name, res.Results[0], tc.wantCode)
				}
				if _, err := os.Stat(filepath.Join(dirPath, "shot.png")); err != nil {
					t.Fatalf("%s: target file should remain untouched: %v", tc.name, err)
				}
			})
		}
	})

	t.Run("post-git-and-lsof-race-window-mutations-refused-at-final-rename-boundary", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			mutate   func(f *purgeFixture, dirPath string)
			wantCode string
		}{
			{
				name: "parent-relocated-after-git-and-lsof",
				mutate: func(f *purgeFixture, dirPath string) {
					parentDir := filepath.Dir(dirPath)
					outside := filepath.Join(f.home, "outside-post-lsof")
					_ = os.Rename(parentDir, outside)
					_ = os.Symlink(outside, parentDir)
				},
				wantCode: "target-symlink",
			},
			{
				name: "descendant-added-after-git-and-lsof",
				mutate: func(_ *purgeFixture, dirPath string) {
					_ = os.WriteFile(filepath.Join(dirPath, "late-file.txt"), []byte("late"), 0600)
				},
				wantCode: "bundle-changed-since-scan",
			},
			{
				name: "empty-subdir-added-after-git-and-lsof",
				mutate: func(_ *purgeFixture, dirPath string) {
					_ = os.Mkdir(filepath.Join(dirPath, "late-empty"), 0700)
				},
				wantCode: "bundle-changed-since-scan",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newPurgeFixture(t)
				dirPath := filepath.Join(f.repoDir, "artifacts", "final-race-"+tc.name)
				f.writeFileAged(filepath.Join(dirPath, "shot.png"), []byte("orig"), 30*time.Minute)

				inv := f.scan()
				b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dirPath })
				f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

				o := f.opts()
				o.beforeFinalMoveReverify = func(string) { tc.mutate(f, dirPath) }
				res, err := Purge(context.Background(), PurgeRequest{
					ConfigPath: f.cfgPath, StateDir: f.stateDir,
					Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
					Confirm: true,
				}, o)
				if err != nil {
					t.Fatalf("unexpected err: %v", err)
				}
				if res.MovedCount != 0 || res.Results[0].ErrorCode != tc.wantCode {
					t.Fatalf("%s: got %+v want %s", tc.name, res.Results[0], tc.wantCode)
				}
			})
		}
	})

	t.Run("post-move-directory-rewalk-catches-extra-descendant-in-trash", func(t *testing.T) {
		f := newPurgeFixture(t)
		dirPath := filepath.Join(f.repoDir, "artifacts", "dir-trash-rewalk")
		f.writeFileAged(filepath.Join(dirPath, "shot.png"), []byte("orig"), 30*time.Minute)

		inv := f.scan()
		b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dirPath })
		f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

		o := f.opts()
		baseRename := o.renameAt
		if baseRename == nil {
			baseRename = renameNoReplaceAnchored
		}
		o.renameAt = func(srcA *dirAnchor, srcP, srcN string, dstA *dirAnchor, dstP, dstN string) error {
			if err := baseRename(srcA, srcP, srcN, dstA, dstP, dstN); err != nil {
				return err
			}
			// Simulate a descendant injected concurrently right as the directory landed in Trash.
			return os.WriteFile(filepath.Join(dstP, dstN, "injected-after-walk.txt"), []byte("race"), 0600)
		}
		res, err := Purge(context.Background(), PurgeRequest{
			ConfigPath: f.cfgPath, StateDir: f.stateDir,
			Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
			Confirm: true,
		}, o)
		if !errors.Is(err, ErrPartialPublication) {
			t.Fatalf("expected ErrPartialPublication on post-move dir rewalk mismatch, got err=%v", err)
		}
		if res.MovedCount != 0 || res.Results[0].Outcome != "refused" || res.Results[0].ErrorCode != "post-move-identity-mismatch" {
			t.Fatalf("expected refused post-move-identity-mismatch without move credit, got %+v", res)
		}
	})

	t.Run("post-move-identity-mismatch-halts-batch-and-preserves-inventory-and-decisions", func(t *testing.T) {
		f := newPurgeFixture(t)
		file1 := filepath.Join(f.shallow, "anomaly-1.log")
		file2 := filepath.Join(f.shallow, "anomaly-2.log")
		f.writeFileAged(file1, []byte("original-1"), 30*time.Minute)
		f.writeFileAged(file2, []byte("original-2"), 30*time.Minute)

		inv := f.scan()
		b1 := f.findBundle(inv, func(b object) bool { return text(b["path"]) == file1 })
		b2 := f.findBundle(inv, func(b object) bool { return text(b["path"]) == file2 })
		f.decideEphemeral(text(b1["id"]), text(b1["metadata_digest"]))
		f.decideEphemeral(text(b2["id"]), text(b2["metadata_digest"]))

		o := f.opts()
		o.renameAt = func(_ *dirAnchor, _, _ string, _ *dirAnchor, dstDir, dstName string) error {
			// Simulate a race where a different inode ends up at dstName in Trash.
			return os.WriteFile(filepath.Join(dstDir, dstName), []byte("swapped"), 0600)
		}
		res, err := Purge(context.Background(), PurgeRequest{
			ConfigPath: f.cfgPath, StateDir: f.stateDir,
			Targets: []PurgeTarget{
				{ID: text(b1["id"]), Digest: text(b1["metadata_digest"])},
				{ID: text(b2["id"]), Digest: text(b2["metadata_digest"])},
			},
			Confirm: true,
		}, o)
		var pubErr *PublicationError
		if !errors.Is(err, ErrPartialPublication) || !errors.As(err, &pubErr) || pubErr.InventoryCommitted {
			t.Fatalf("expected ErrPartialPublication with InventoryCommitted=false, got err=%v", err)
		}
		if res.MovedCount != 0 || res.MovedFiles != 0 || res.MovedBytes != 0 {
			t.Fatalf("mismatched item must NOT be credited in moved totals: %+v", res)
		}
		if res.Results[0].Outcome != "refused" || res.Results[0].ErrorCode != "post-move-identity-mismatch" || len(res.Results[0].Destinations) != 1 || len(res.Results[0].AnomalyDestinations) != 1 {
			t.Fatalf("bundle 1 should be refused post-move-identity-mismatch with destination and anomaly_destinations recorded, got %+v", res.Results[0])
		}
		wantAnomalyPath := filepath.Join(f.trashDir, res.Results[0].Destinations[0])
		if res.Results[0].AnomalyDestinations[0] != wantAnomalyPath {
			t.Fatalf("expected anomaly destination %q, got %q", wantAnomalyPath, res.Results[0].AnomalyDestinations[0])
		}
		if res.Results[1].Outcome != "refused" || res.Results[1].ErrorCode != "batch-halted-after-anomaly" {
			t.Fatalf("bundle 2 must be halted after anomaly, got %+v", res.Results[1])
		}
		// Bundle 2 MUST remain untouched on disk!
		if _, statErr := os.Stat(file2); statErr != nil {
			t.Fatalf("bundle 2 must NOT be moved after bundle 1 anomaly: %v", statErr)
		}
		// Bundle 1 MUST NOT be removed from inventory.json or marked purged in decisions.json!
		invAfter, err := readInventory(context.Background(), filepath.Join(f.stateDir, "inventory.json"))
		if err != nil || len(arr(invAfter["bundles"])) != 2 {
			t.Fatalf("bundle 1 must NOT be removed from inventory.json on anomaly, err=%v count=%d", err, len(arr(invAfter["bundles"])))
		}
		decAfter, err := readDecisions(context.Background(), filepath.Join(f.stateDir, "decisions.json"))
		if err != nil {
			t.Fatal(err)
		}
		if rec := obj(obj(decAfter["records"])[text(b1["id"])]); rec != nil && rec["purged"] != nil {
			t.Fatalf("bundle 1 must NOT be marked purged in decisions.json on anomaly: %+v", rec)
		}
		logRaw, lerr := os.ReadFile(filepath.Join(f.stateDir, "purge-log.jsonl"))
		if lerr != nil || !strings.Contains(string(logRaw), "post-move-identity-mismatch") {
			t.Fatalf("expected anomaly recorded in purge-log.jsonl, err=%v raw=%s", lerr, string(logRaw))
		}
	})
}

func TestPurgeTrashSinkRefusesENOTSUPAndNoCGOWithoutOverwrite(t *testing.T) {
	t.Run("enotsup-refused-without-overwrite", func(t *testing.T) {
		f := newPurgeFixture(t)
		singleFile := filepath.Join(f.shallow, "enotsup.log")
		f.writeFileAged(singleFile, []byte("keep-src"), 30*time.Minute)
		existingTrash := filepath.Join(f.trashDir, "enotsup.log")
		if err := os.WriteFile(existingTrash, []byte("keep-trash"), 0600); err != nil {
			t.Fatal(err)
		}

		inv := f.scan()
		b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == singleFile })
		f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

		o := f.opts()
		o.renameAt = func(*dirAnchor, string, string, *dirAnchor, string, string) error {
			return syscall.ENOTSUP
		}
		res, err := Purge(context.Background(), PurgeRequest{
			ConfigPath: f.cfgPath, StateDir: f.stateDir,
			Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
			Confirm: true,
		}, o)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if res.MovedCount != 0 || res.Results[0].ErrorCode != "trash-atomic-rename-unsupported" {
			t.Fatalf("expected trash-atomic-rename-unsupported, got %+v", res.Results[0])
		}
		if data, err := os.ReadFile(singleFile); err != nil || string(data) != "keep-src" {
			t.Fatalf("source disturbed: %v", err)
		}
		if data, err := os.ReadFile(existingTrash); err != nil || string(data) != "keep-trash" {
			t.Fatalf("existing Trash item overwritten: %v", err)
		}
	})

	if !trashAtomicRenameSupported() {
		t.Run("no-cgo-darwin-fails-closed", func(t *testing.T) {
			f := newPurgeFixture(t)
			singleFile := filepath.Join(f.shallow, "nocgo.log")
			f.writeFileAged(singleFile, []byte("keep-nocgo"), 30*time.Minute)

			inv := f.scan()
			b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == singleFile })
			f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

			o := f.opts()
			o.renameAt = nil // Use real production renameNoReplaceAnchored
			res, err := Purge(context.Background(), PurgeRequest{
				ConfigPath: f.cfgPath, StateDir: f.stateDir,
				Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
				Confirm: true,
			}, o)
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if res.MovedCount != 0 || res.Results[0].ErrorCode != "trash-atomic-rename-unsupported" {
				t.Fatalf("no-cgo build must fail closed with trash-atomic-rename-unsupported, got %+v", res.Results[0])
			}
			if data, err := os.ReadFile(singleFile); err != nil || string(data) != "keep-nocgo" {
				t.Fatalf("source disturbed in no-cgo build: %v", err)
			}
		})
	}
}

func TestPurgeCaseInsensitiveAPFSGitTrackingAndPerBundleMoveBoundaryChecks(t *testing.T) {
	t.Run("case-insensitive-git-index-alias", func(t *testing.T) {
		f := newPurgeFixture(t)
		dirPath := filepath.Join(f.repoDir, "artifacts", "CaseRun")
		member := filepath.Join(dirPath, "Shot.png")
		f.writeFileAged(member, []byte("case-data"), 30*time.Minute)

		inv := f.scan()
		b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dirPath })
		f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

		// Stage a case-folded alias in the Git index (simulates APFS case-alias tracking).
		blobCmd := exec.Command("git", "-C", f.repoDir, "hash-object", "-w", member)
		blobCmd.Env = sanitizeGitEnv(os.Environ(), filepath.Dir(f.repoDir))
		blobOut, err := blobCmd.Output()
		if err != nil {
			t.Fatalf("git hash-object failed: %v", err)
		}
		blobOID := strings.TrimSpace(string(blobOut))
		runGitCmd(t, f.repoDir, "update-index", "--add", "--cacheinfo", "100644", blobOID, "artifacts/caserun/shot.png")

		res, err := Purge(context.Background(), PurgeRequest{
			ConfigPath: f.cfgPath, StateDir: f.stateDir,
			Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
			Confirm: true,
		}, f.opts())
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if res.MovedCount != 0 || res.Results[0].ErrorCode != "git-tracked-or-uncertain" {
			t.Fatalf("expected case-folded Git alias refusal, got %+v", res.Results[0])
		}
	})

	t.Run("per-bundle-git-add-and-lockfile-after-bundle-1", func(t *testing.T) {
		f := newPurgeFixture(t)
		dir1 := filepath.Join(f.repoDir, "artifacts", "batch-1")
		dir2 := filepath.Join(f.repoDir, "artifacts", "batch-2")
		dir3 := filepath.Join(f.repoDir, "artifacts", "batch-3")
		f.writeFileAged(filepath.Join(dir1, "a.png"), []byte("a"), 30*time.Minute)
		f.writeFileAged(filepath.Join(dir2, "b.png"), []byte("b"), 30*time.Minute)
		f.writeFileAged(filepath.Join(dir3, "c.png"), []byte("c"), 30*time.Minute)

		inv := f.scan()
		b1 := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dir1 })
		b2 := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dir2 })
		b3 := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dir3 })
		for _, b := range []object{b1, b2, b3} {
			f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))
		}

		indexLock := filepath.Join(f.repoDir, ".git", "index.lock")
		defer os.Remove(indexLock)

		o := f.opts()
		o.beforeBundleReverify = func(bundleID string) {
			if bundleID == text(b2["id"]) {
				runGitCmd(t, f.repoDir, "add", filepath.Join("artifacts", "batch-2", "b.png"))
			}
			if bundleID == text(b3["id"]) {
				_ = os.WriteFile(indexLock, []byte("locked"), 0600)
			}
		}

		res, err := Purge(context.Background(), PurgeRequest{
			ConfigPath: f.cfgPath, StateDir: f.stateDir,
			Targets: []PurgeTarget{
				{ID: text(b1["id"]), Digest: text(b1["metadata_digest"])},
				{ID: text(b2["id"]), Digest: text(b2["metadata_digest"])},
				{ID: text(b3["id"]), Digest: text(b3["metadata_digest"])},
			},
			Confirm: true,
		}, o)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if res.MovedCount != 1 || res.RefusedCount != 2 {
			t.Fatalf("expected 1 moved, 2 refused; got %+v", res)
		}
		if res.Results[0].Outcome != "moved" || res.Results[1].ErrorCode != "git-tracked-or-uncertain" || res.Results[2].ErrorCode != "repo-git-locked" {
			t.Fatalf("unexpected per-bundle outcomes: %+v", res.Results)
		}
	})
}

func TestPurgeLsofHardeningPIDOnlyDevInoAndSnapshotFreshness(t *testing.T) {
	t.Run("pid-only-lsof-fails-closed", func(t *testing.T) {
		f := newPurgeFixture(t)
		dirPath := filepath.Join(f.repoDir, "artifacts", "pid-only")
		f.writeFileAged(filepath.Join(dirPath, "shot.png"), []byte("x"), 30*time.Minute)

		inv := f.scan()
		b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dirPath })
		f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

		o := f.opts()
		o.lsof = func(context.Context, uint32) ([]byte, error) {
			return []byte("p100\nczsh\np101\ncnode\n"), nil
		}
		res, err := Purge(context.Background(), PurgeRequest{
			ConfigPath: f.cfgPath, StateDir: f.stateDir,
			Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
			Confirm: true,
		}, o)
		if err != nil || res.MovedCount != 0 || res.Results[0].ErrorCode != "process-check-unavailable" {
			t.Fatalf("PID-only lsof must fail closed with process-check-unavailable, err=%v res=%+v", err, res)
		}
	})

	t.Run("dev-ino-match-and-escaped-name-conservatism", func(t *testing.T) {
		f := newPurgeFixture(t)
		dirPath := filepath.Join(f.repoDir, "artifacts", "dev-ino-run")
		member := filepath.Join(dirPath, "shot.png")
		f.writeFileAged(member, []byte("x"), 30*time.Minute)
		id, _, err := statPathIdentity(member)
		if err != nil {
			t.Fatal(err)
		}

		inv := f.scan()
		b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dirPath })
		f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

		// 1. Match strictly by (dev, ino) even when lsof path is an alias/unrelated spelling.
		o := f.opts()
		o.lsof = func(context.Context, uint32) ([]byte, error) {
			return []byte(fmt.Sprintf("p200\ncnode\nf4r\nD0x%x\ni%d\nn/aliased/unknown/path\n", uint32(id.dev), id.ino)), nil
		}
		res, err := Purge(context.Background(), PurgeRequest{
			ConfigPath: f.cfgPath, StateDir: f.stateDir,
			Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
			Confirm: true,
		}, o)
		if err != nil || res.MovedCount != 0 || res.Results[0].ErrorCode != "target-in-use" {
			t.Fatalf("dev/ino lsof match must refuse target-in-use, err=%v res=%+v", err, res)
		}

		// 2. Conservative refusal when escaped lsof name (\x0a) shares target's parent directory.
		o.lsof = func(context.Context, uint32) ([]byte, error) {
			return []byte(fmt.Sprintf("p200\ncnode\nf4r\nn%s/escaped\\x0aname\n", filepath.Dir(dirPath))), nil
		}
		resEsc, err := Purge(context.Background(), PurgeRequest{
			ConfigPath: f.cfgPath, StateDir: f.stateDir,
			Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
			Confirm: true,
		}, o)
		if err != nil || resEsc.MovedCount != 0 || resEsc.Results[0].ErrorCode != "target-in-use" {
			t.Fatalf("escaped lsof name in parent must refuse target-in-use, err=%v res=%+v", err, resEsc)
		}
	})

	t.Run("stale-snapshot-refreshed-at-move-boundary", func(t *testing.T) {
		f := newPurgeFixture(t)
		dir1 := filepath.Join(f.repoDir, "artifacts", "lsof-b1")
		dir2 := filepath.Join(f.repoDir, "artifacts", "lsof-b2")
		f.writeFileAged(filepath.Join(dir1, "a.png"), []byte("a"), 30*time.Minute)
		f.writeFileAged(filepath.Join(dir2, "b.png"), []byte("b"), 30*time.Minute)

		inv := f.scan()
		b1 := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dir1 })
		b2 := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dir2 })
		f.decideEphemeral(text(b1["id"]), text(b1["metadata_digest"]))
		f.decideEphemeral(text(b2["id"]), text(b2["metadata_digest"]))

		curTime := f.now
		calls := 0
		o := f.opts()
		o.now = func() time.Time { return curTime }
		o.beforeBundleReverify = func(bundleID string) {
			if bundleID == text(b2["id"]) {
				curTime = curTime.Add(5 * time.Second)
			}
		}
		o.lsof = func(context.Context, uint32) ([]byte, error) {
			calls++
			if calls >= 2 {
				return []byte(fmt.Sprintf("p300\ncnode\nfcwd\nn%s\n", dir2)), nil
			}
			return []byte("p100\ncsynthetic\nfcwd\nn/\n"), nil
		}
		res, err := Purge(context.Background(), PurgeRequest{
			ConfigPath: f.cfgPath, StateDir: f.stateDir,
			Targets: []PurgeTarget{
				{ID: text(b1["id"]), Digest: text(b1["metadata_digest"])},
				{ID: text(b2["id"]), Digest: text(b2["metadata_digest"])},
			},
			Confirm: true,
		}, o)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if calls < 2 || res.MovedCount != 1 || res.Results[0].Outcome != "moved" || res.Results[1].ErrorCode != "target-in-use" {
			t.Fatalf("expected fresh move-boundary lsof check to refuse bundle 2 (calls=%d): %+v", calls, res)
		}
	})
}

func TestPurgePreMoveIntentDisconnectResilienceAndPartialPublication(t *testing.T) {
	t.Run("pre-move-intent-failure-aborts-before-any-rename", func(t *testing.T) {
		f := newPurgeFixture(t)
		singleFile := filepath.Join(f.shallow, "intent-abort.log")
		f.writeFileAged(singleFile, []byte("keep"), 30*time.Minute)

		inv := f.scan()
		b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == singleFile })
		f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

		o := f.opts()
		o.auditAppendFault = func(phase string) error {
			if phase == "planned" {
				return errors.New("injected pre-move intent write failure")
			}
			return nil
		}
		_, err := Purge(context.Background(), PurgeRequest{
			ConfigPath: f.cfgPath, StateDir: f.stateDir,
			Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
			Confirm: true,
		}, o)
		if !errors.Is(err, ErrStateUnavailable) {
			t.Fatalf("expected ErrStateUnavailable, got %v", err)
		}
		if _, statErr := os.Stat(singleFile); statErr != nil {
			t.Fatalf("pre-move intent failure must abort before moving any file: %v", statErr)
		}
	})

	t.Run("post-move-ctx-cancel-still-writes-receipt-and-state", func(t *testing.T) {
		f := newPurgeFixture(t)
		dir1 := filepath.Join(f.repoDir, "artifacts", "cancel-1")
		dir2 := filepath.Join(f.repoDir, "artifacts", "cancel-2")
		f.writeFileAged(filepath.Join(dir1, "a.png"), []byte("a"), 30*time.Minute)
		f.writeFileAged(filepath.Join(dir2, "b.png"), []byte("b"), 30*time.Minute)

		inv := f.scan()
		b1 := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dir1 })
		b2 := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dir2 })
		f.decideEphemeral(text(b1["id"]), text(b1["metadata_digest"]))
		f.decideEphemeral(text(b2["id"]), text(b2["metadata_digest"]))

		ctx, cancel := context.WithCancel(context.Background())
		o := f.opts()
		baseSink := &TrashSink{trashDir: f.trashDir, uid: f.uid, now: o.now, renameAt: o.renameAt}
		o.PurgeSink = cancelAfterFirstMoveSink{inner: baseSink, cancel: cancel}

		res, err := Purge(ctx, PurgeRequest{
			ConfigPath: f.cfgPath, StateDir: f.stateDir,
			Targets: []PurgeTarget{
				{ID: text(b1["id"]), Digest: text(b1["metadata_digest"])},
				{ID: text(b2["id"]), Digest: text(b2["metadata_digest"])},
			},
			Confirm: true,
		}, o)
		if err != nil {
			t.Fatalf("disconnect-resilient accounting should complete cleanly, got err=%v", err)
		}
		if res.MovedCount != 1 || res.Results[0].Outcome != "moved" || res.Results[1].ErrorCode != "request-cancelled" {
			t.Fatalf("unexpected outcomes after mid-batch cancel: %+v", res)
		}
		logRaw, err := os.ReadFile(filepath.Join(f.stateDir, "purge-log.jsonl"))
		if err != nil || !strings.Contains(string(logRaw), `"phase":"planned"`) || !strings.Contains(string(logRaw), `"phase":"completed"`) {
			t.Fatalf("expected planned + completed audit records despite cancel, err=%v raw=%s", err, string(logRaw))
		}
		invAfter, err := readInventory(context.Background(), filepath.Join(f.stateDir, "inventory.json"))
		if err != nil || len(arr(invAfter["bundles"])) != 1 {
			t.Fatalf("expected updated inventory with 1 remaining bundle, err=%v inv=%+v", err, invAfter)
		}
	})

	t.Run("post-move-audit-and-pre-decisions-failures-return-partial-publication-and-cli-prints-result", func(t *testing.T) {
		for _, mode := range []string{"completed-audit-fail", "pre-decisions-fail"} {
			t.Run(mode, func(t *testing.T) {
				f := newPurgeFixture(t)
				singleFile := filepath.Join(f.shallow, mode+".log")
				f.writeFileAged(singleFile, []byte("moved-data"), 30*time.Minute)

				inv := f.scan()
				b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == singleFile })
				f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

				var dryOut, dryErr bytes.Buffer
				if code := Run(context.Background(), []string{"--config", f.cfgPath, "--state-dir", f.stateDir, "purge", "--dry-run", "--all-purge-ready"}, &dryOut, &dryErr, f.opts()); code != 0 {
					t.Fatalf("dry-run failed: %s", dryErr.String())
				}
				var dryRes PurgeResult
				if err := json.Unmarshal(dryOut.Bytes(), &dryRes); err != nil {
					t.Fatal(err)
				}

				o := f.opts()
				if mode == "completed-audit-fail" {
					o.auditAppendFault = func(phase string) error {
						if phase == "completed" {
							return errors.New("disk full on completed audit")
						}
						return nil
					}
				} else {
					o.fault = func(step, name string) error {
						if step == "before-open" && filepath.Base(name) == "decisions.json" {
							return errors.New("pre-decisions write failure")
						}
						return nil
					}
				}

				// Direct executor call must return ErrPartialPublication with populated result.
				directRes, directErr := Purge(context.Background(), PurgeRequest{
					ConfigPath: f.cfgPath, StateDir: f.stateDir,
					Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
					Confirm: true,
				}, o)
				if !errors.Is(directErr, ErrPartialPublication) || directRes.MovedCount != 1 || len(directRes.Results[0].MovedMembers) != 1 {
					t.Fatalf("%s direct: expected ErrPartialPublication + MovedCount=1, got err=%v res=%+v", mode, directErr, directRes)
				}

				// Now run CLI on a second fresh fixture to verify CLI prints PurgeResult JSON on stdout before non-zero exit.
				f2 := newPurgeFixture(t)
				file2 := filepath.Join(f2.shallow, mode+"-cli.log")
				f2.writeFileAged(file2, []byte("moved-cli"), 30*time.Minute)
				inv2 := f2.scan()
				b2 := f2.findBundle(inv2, func(b object) bool { return text(b["path"]) == file2 })
				f2.decideEphemeral(text(b2["id"]), text(b2["metadata_digest"]))

				var dryOut2, dryErr2 bytes.Buffer
				if code := Run(context.Background(), []string{"--config", f2.cfgPath, "--state-dir", f2.stateDir, "purge", "--dry-run", "--all-purge-ready"}, &dryOut2, &dryErr2, f2.opts()); code != 0 {
					t.Fatalf("dry-run2 failed: %s", dryErr2.String())
				}
				var dryRes2 PurgeResult
				if err := json.Unmarshal(dryOut2.Bytes(), &dryRes2); err != nil {
					t.Fatal(err)
				}
				o2 := f2.opts()
				o2.auditAppendFault = o.auditAppendFault
				o2.fault = o.fault

				var cliOut, cliErr bytes.Buffer
				code := Run(context.Background(), []string{"--config", f2.cfgPath, "--state-dir", f2.stateDir, "purge", "--confirm-digest", dryRes2.ConfirmDigest, "--all-purge-ready"}, &cliOut, &cliErr, o2)
				if code == 0 {
					t.Fatalf("%s: expected non-zero CLI exit code", mode)
				}
				if !strings.Contains(cliErr.String(), "publication stopped after") {
					t.Fatalf("%s: expected publication error on stderr, got %s", mode, cliErr.String())
				}
				var printed PurgeResult
				if err := json.Unmarshal(cliOut.Bytes(), &printed); err != nil {
					t.Fatalf("%s: CLI must print PurgeResult JSON on post-move failure, err=%v out=%q", mode, err, cliOut.String())
				}
				if printed.MovedCount != 1 || len(printed.Results) != 1 || len(printed.Results[0].MovedMembers) != 1 {
					t.Fatalf("%s: expected moved result in CLI JSON, got %+v", mode, printed)
				}
			})
		}
	})
}

type cancelAfterFirstMoveSink struct {
	inner  PurgeSink
	cancel context.CancelFunc
}

func (s cancelAfterFirstMoveSink) Name() string { return s.inner.Name() }
func (s cancelAfterFirstMoveSink) MoveToTrash(ctx context.Context, target PurgeTargetSpec) (string, error) {
	dst, err := s.inner.MoveToTrash(ctx, target)
	if err == nil && s.cancel != nil {
		s.cancel()
	}
	return dst, err
}

func TestPurgeRefusesNestedScanRootsAndEmptySubdirectories(t *testing.T) {
	f := newPurgeFixture(t)
	dirPath := filepath.Join(f.repoDir, "artifacts", "outer-dir")
	nestedRoot := filepath.Join(dirPath, "nested-scan-root")
	f.writeFileAged(filepath.Join(dirPath, "a.png"), []byte("a"), 30*time.Minute)
	f.writeFileAged(filepath.Join(nestedRoot, "b.png"), []byte("b"), 30*time.Minute)

	// Scan before registering nestedRoot so outer-dir is scanned as a directory bundle.
	inv := f.scan()
	b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dirPath })
	f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

	// Now register nestedRoot as a configured scan root in roots.json.
	cfgBytes, _ := json.MarshalIndent(map[string]any{
		"schema": rootSchema,
		"roots": []any{
			map[string]any{"path": f.devRoot, "mode": "discover", "max_depth": 8},
			map[string]any{"path": nestedRoot, "mode": "discover", "max_depth": 4},
			map[string]any{"path": f.shallow, "mode": "shallow", "max_depth": 0},
		},
		"limits": map[string]any{"max_files": 10000, "max_seconds": 60},
	}, "", "  ")
	if err := os.WriteFile(f.cfgPath, append(cfgBytes, '\n'), 0600); err != nil {
		t.Fatal(err)
	}

	res, err := Purge(context.Background(), PurgeRequest{
		ConfigPath: f.cfgPath, StateDir: f.stateDir,
		Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
		Confirm: true,
	}, f.opts())
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if res.MovedCount != 0 || res.Results[0].ErrorCode != "path-protected" {
		t.Fatalf("directory enclosing a nested configured scan root must be refused path-protected, got %+v", res.Results[0])
	}

	// Empty subdirectory check on a separate normal directory bundle.
	dir2 := filepath.Join(f.repoDir, "artifacts", "empty-sub-check")
	f.writeFileAged(filepath.Join(dir2, "keep.png"), []byte("k"), 30*time.Minute)
	inv2 := f.scan()
	b2 := f.findBundle(inv2, func(b object) bool { return text(b["path"]) == dir2 })
	f.decideEphemeral(text(b2["id"]), text(b2["metadata_digest"]))
	if err := os.MkdirAll(filepath.Join(dir2, "extra-empty", "deep-empty"), 0700); err != nil {
		t.Fatal(err)
	}
	res2, err := Purge(context.Background(), PurgeRequest{
		ConfigPath: f.cfgPath, StateDir: f.stateDir,
		Targets: []PurgeTarget{{ID: text(b2["id"]), Digest: text(b2["metadata_digest"])}},
		Confirm: true,
	}, f.opts())
	if err != nil || res2.MovedCount != 0 || res2.Results[0].ErrorCode != "bundle-changed-since-scan" {
		t.Fatalf("newly added empty subdirectory must be refused bundle-changed-since-scan, err=%v res=%+v", err, res2)
	}
}

func TestPurgePartialFileGroupHonestReportingAndDryRunMemberPaths(t *testing.T) {
	f := newPurgeFixture(t)
	fg1 := filepath.Join(f.repoDir, "shot-a.png")
	fg2 := filepath.Join(f.repoDir, "shot-b.png")
	f.writeFileAged(fg1, []byte("aaaa"), 30*time.Minute)
	f.writeFileAged(fg2, []byte("bbbbbb"), 30*time.Minute)

	inv := f.scan()
	fgB := f.findBundle(inv, func(b object) bool { return text(b["path"]) == f.repoDir && text(b["kind"]) == "file-group" })
	f.decideEphemeral(text(fgB["id"]), text(fgB["metadata_digest"]))

	// Dry run must list exact individual member paths before confirmation.
	dryRes, err := Purge(context.Background(), PurgeRequest{
		ConfigPath: f.cfgPath, StateDir: f.stateDir,
		Targets: []PurgeTarget{{ID: text(fgB["id"]), Digest: text(fgB["metadata_digest"])}},
		DryRun:  true,
	}, f.opts())
	if err != nil || len(dryRes.Results) != 1 || len(dryRes.Results[0].MemberPaths) != 2 {
		t.Fatalf("dry-run must expose exact file-group member_paths, err=%v res=%+v", err, dryRes)
	}

	// Execute purge where member #2 fails with EXDEV after member #1 already moved to Trash.
	o := f.opts()
	o.beforeMove = func(_ string, targetPath string) error {
		if targetPath == fg2 {
			return syscall.EXDEV
		}
		return nil
	}
	res, err := Purge(context.Background(), PurgeRequest{
		ConfigPath: f.cfgPath, StateDir: f.stateDir,
		Targets: []PurgeTarget{{ID: text(fgB["id"]), Digest: text(fgB["metadata_digest"])}},
		Confirm: true,
	}, o)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if res.PartialCount != 1 || res.MovedFiles != 1 || res.MovedBytes != 4 || res.RefusedCount != 0 {
		t.Fatalf("partial file-group accounting must be honest: %+v", res)
	}
	if !strings.Contains(res.Summary, "1 file") || !strings.Contains(res.Summary, "partial bundle") || strings.Contains(res.Summary, "0 items") {
		t.Fatalf("partial file-group summary dishonest: %q", res.Summary)
	}
	r := res.Results[0]
	if r.Outcome != "partial" || r.MovedFiles != 1 || r.MovedBytes != 4 || len(r.MovedMembers) != 1 || len(r.RefusedMembers) != 1 {
		t.Fatalf("partial file-group outcome missing member details: %+v", r)
	}
	if r.MovedMembers[0].Source != fg1 || r.MovedMembers[0].Destination == "" || r.RefusedMembers[0].Source != fg2 {
		t.Fatalf("unexpected source->destination mapping: moved=%+v refused=%+v", r.MovedMembers, r.RefusedMembers)
	}
	// Remaining inventory must only contain fg2 and mark decision stale so it cannot auto-re-purge.
	invAfter, err := readInventory(context.Background(), filepath.Join(f.stateDir, "inventory.json"))
	if err != nil || len(arr(invAfter["bundles"])) != 1 {
		t.Fatalf("unexpected inventory after partial file-group: err=%v inv=%+v", err, invAfter)
	}
	remB := obj(arr(invAfter["bundles"])[0])
	if len(arr(remB["members"])) != 1 || text(obj(arr(remB["members"])[0])["path"]) != fg2 || text(remB["lifecycle_state"]) == "purge_ready" {
		t.Fatalf("remaining file-group member should require fresh review, got %+v", remB)
	}
	logRaw, err := os.ReadFile(filepath.Join(f.stateDir, "purge-log.jsonl"))
	if err != nil || !strings.Contains(string(logRaw), `"moved_members"`) || !strings.Contains(string(logRaw), fg1) {
		t.Fatalf("audit log missing per-member source->destination mapping: err=%v raw=%s", err, string(logRaw))
	}
}

func TestPurgeCLIConfirmDigestBindsOptionsAndSelectionMode(t *testing.T) {
	f := newPurgeFixture(t)
	dirPath := filepath.Join(f.repoDir, "artifacts", "digest-bind-run")
	f.writeFileAged(filepath.Join(dirPath, "shot.png"), []byte("x"), 30*time.Minute)

	inv := f.scan()
	b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dirPath })
	f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

	var dryOut, dryErr bytes.Buffer
	if code := Run(context.Background(), []string{"--config", f.cfgPath, "--state-dir", f.stateDir, "purge", "--dry-run", "--all-purge-ready"}, &dryOut, &dryErr, f.opts()); code != 0 {
		t.Fatalf("dry-run failed: %s", dryErr.String())
	}
	var dryRes PurgeResult
	if err := json.Unmarshal(dryOut.Bytes(), &dryRes); err != nil {
		t.Fatal(err)
	}

	// Changing selection mode (--ids instead of --all-purge-ready) must invalidate digest.
	var out1, err1 bytes.Buffer
	code1 := Run(context.Background(), []string{"--config", f.cfgPath, "--state-dir", f.stateDir, "purge", "--confirm-digest", dryRes.ConfirmDigest, "--ids", text(b["id"])}, &out1, &err1, f.opts())
	if code1 == 0 || !strings.Contains(err1.String(), "confirm-digest-mismatch") {
		t.Fatalf("changing selection mode should fail confirm-digest-mismatch: code=%d err=%s", code1, err1.String())
	}

	// Adding --override-cooldown without re-running --dry-run must invalidate digest.
	var out2, err2 bytes.Buffer
	code2 := Run(context.Background(), []string{"--config", f.cfgPath, "--state-dir", f.stateDir, "purge", "--confirm-digest", dryRes.ConfirmDigest, "--all-purge-ready", "--override-cooldown"}, &out2, &err2, f.opts())
	if code2 == 0 || !strings.Contains(err2.String(), "confirm-digest-mismatch") {
		t.Fatalf("changing --override-cooldown should fail confirm-digest-mismatch: code=%d err=%s", code2, err2.String())
	}
}

func TestPurgeDryRunCreatesZeroLockFile(t *testing.T) {
	f := newPurgeFixture(t)
	dirPath := filepath.Join(f.repoDir, "artifacts", "zero-write-dry")
	f.writeFileAged(filepath.Join(dirPath, "shot.png"), []byte("x"), 30*time.Minute)

	inv := f.scan()
	b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dirPath })
	f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

	lockPath := filepath.Join(f.stateDir, ".lock")
	_ = os.Remove(lockPath)
	if _, err := os.Lstat(lockPath); !os.IsNotExist(err) {
		t.Fatalf("could not remove .lock before dry-run test: %v", err)
	}

	res, err := Purge(context.Background(), PurgeRequest{
		ConfigPath:    f.cfgPath,
		StateDir:      f.stateDir,
		AllPurgeReady: true,
		DryRun:        true,
	}, f.opts())
	if err != nil || !res.DryRun || res.EligibleCount != 1 {
		t.Fatalf("dry-run failed: err=%v res=%+v", err, res)
	}
	if _, err := os.Lstat(lockPath); !os.IsNotExist(err) {
		t.Fatalf("dry-run must NEVER create .lock file on disk (err=%v)", err)
	}
}

// --- Cross-family review v2 regression tests (Findings 2, 3, 5, 7) ---

func TestPurgeRefusesAPFSUnicodeNFCNFDGitAliases(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("APFS Unicode NFC/NFD alias test requires macOS")
	}
	// Test both file NFC/NFD alias (caf\u00e9.png vs cafe\u0301.png) and directory
	// NFC/NFD alias (caf\u00e9/ vs cafe\u0301/) on APFS (and via git update-index).
	t.Run("file-nfc-tracked-nfd-targeted", func(t *testing.T) {
		f := newPurgeFixture(t)
		nfdName := "cafe\u0301.png"
		nfcName := "caf\u00e9.png"
		dirPath := filepath.Join(f.repoDir, "artifacts", "unicode-file-run")
		memberNFD := filepath.Join(dirPath, nfdName)
		f.writeFileAged(memberNFD, []byte("unicode-file"), 30*time.Minute)

		inv := f.scan()
		b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dirPath })
		f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

		// Stage NFC spelling into the Git index.
		blobCmd := exec.Command("git", "-C", f.repoDir, "hash-object", "-w", memberNFD)
		blobCmd.Env = sanitizeGitEnv(os.Environ(), filepath.Dir(f.repoDir))
		blobOut, err := blobCmd.Output()
		if err != nil {
			t.Fatalf("git hash-object failed: %v", err)
		}
		blobOID := strings.TrimSpace(string(blobOut))
		runGitCmd(t, f.repoDir, "update-index", "--add", "--cacheinfo", "100644", blobOID, "artifacts/unicode-file-run/"+nfcName)

		res, err := Purge(context.Background(), PurgeRequest{
			ConfigPath: f.cfgPath, StateDir: f.stateDir,
			Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
			Confirm: true,
		}, f.opts())
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if res.MovedCount != 0 || res.Results[0].ErrorCode != "git-tracked-or-uncertain" {
			t.Fatalf("NFC/NFD file alias must be refused git-tracked-or-uncertain, got %+v", res.Results[0])
		}
	})

	t.Run("dir-nfc-tracked-nfd-targeted", func(t *testing.T) {
		f := newPurgeFixture(t)
		nfdDir := "cafe\u0301"
		nfcDir := "caf\u00e9"
		dirPath := filepath.Join(f.repoDir, "artifacts", nfdDir)
		member := filepath.Join(dirPath, "shot.png")
		f.writeFileAged(member, []byte("unicode-dir"), 30*time.Minute)

		inv := f.scan()
		b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dirPath })
		f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

		// Stage a tracked file inside the NFC directory spelling.
		blobCmd := exec.Command("git", "-C", f.repoDir, "hash-object", "-w", member)
		blobCmd.Env = sanitizeGitEnv(os.Environ(), filepath.Dir(f.repoDir))
		blobOut, err := blobCmd.Output()
		if err != nil {
			t.Fatalf("git hash-object failed: %v", err)
		}
		blobOID := strings.TrimSpace(string(blobOut))
		runGitCmd(t, f.repoDir, "update-index", "--add", "--cacheinfo", "100644", blobOID, "artifacts/"+nfcDir+"/tracked-sibling.txt")

		res, err := Purge(context.Background(), PurgeRequest{
			ConfigPath: f.cfgPath, StateDir: f.stateDir,
			Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
			Confirm: true,
		}, f.opts())
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if res.MovedCount != 0 || res.Results[0].ErrorCode != "git-tracked-or-uncertain" {
			t.Fatalf("NFC/NFD directory alias must be refused git-tracked-or-uncertain, got %+v", res.Results[0])
		}
	})
}

func TestPurgeLsofSlowCollectionAndPerFileGroupMemberRefresh(t *testing.T) {
	t.Run("slow-lsof-exceeding-2s-rejected", func(t *testing.T) {
		f := newPurgeFixture(t)
		dirPath := filepath.Join(f.repoDir, "artifacts", "slow-lsof-run")
		f.writeFileAged(filepath.Join(dirPath, "shot.png"), []byte("x"), 30*time.Minute)

		inv := f.scan()
		b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dirPath })
		f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

		curTime := f.now
		o := f.opts()
		o.now = func() time.Time { return curTime }
		o.lsof = func(context.Context, uint32) ([]byte, error) {
			// Simulate lsof collection taking 3 seconds (> 2s maxProcessSnapshotAge).
			curTime = curTime.Add(3 * time.Second)
			return []byte("p100\ncsynthetic\nfcwd\nD0x1000001\ni1\nn/\n"), nil
		}
		res, err := Purge(context.Background(), PurgeRequest{
			ConfigPath: f.cfgPath, StateDir: f.stateDir,
			Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
			Confirm: true,
		}, o)
		if err != nil || res.MovedCount != 0 || res.Results[0].ErrorCode != "process-check-unavailable" {
			t.Fatalf("lsof taking > 2s must fail closed process-check-unavailable, err=%v res=%+v", err, res)
		}
	})

	t.Run("file-group-refreshes-lsof-before-member-2", func(t *testing.T) {
		f := newPurgeFixture(t)
		fg1 := filepath.Join(f.repoDir, "shot-a.png")
		fg2 := filepath.Join(f.repoDir, "shot-b.png")
		f.writeFileAged(fg1, []byte("aaaa"), 30*time.Minute)
		f.writeFileAged(fg2, []byte("bbbbbb"), 30*time.Minute)

		inv := f.scan()
		fgB := f.findBundle(inv, func(b object) bool { return text(b["path"]) == f.repoDir && text(b["kind"]) == "file-group" })
		f.decideEphemeral(text(fgB["id"]), text(fgB["metadata_digest"]))

		member1Moved := false
		lsofCallsAfterMove := 0
		o := f.opts()
		baseRename := o.renameAt
		if baseRename == nil {
			baseRename = renameNoReplaceAnchored
		}
		o.renameAt = func(srcA *dirAnchor, srcP, srcN string, dstA *dirAnchor, dstP, dstN string) error {
			err := baseRename(srcA, srcP, srcN, dstA, dstP, dstN)
			if err == nil && srcN == "shot-a.png" {
				member1Moved = true
			}
			return err
		}
		o.lsof = func(context.Context, uint32) ([]byte, error) {
			if member1Moved {
				lsofCallsAfterMove++
				return []byte(fmt.Sprintf("p400\nceditor\nf5w\nn%s\n", fg2)), nil
			}
			return []byte("p100\ncsynthetic\nfcwd\nD0x1000001\ni1\nn/\n"), nil
		}

		res, err := Purge(context.Background(), PurgeRequest{
			ConfigPath: f.cfgPath, StateDir: f.stateDir,
			Targets: []PurgeTarget{{ID: text(fgB["id"]), Digest: text(fgB["metadata_digest"])}},
			Confirm: true,
		}, o)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if lsofCallsAfterMove == 0 || res.PartialCount != 1 || res.MovedFiles != 1 || res.Results[0].Outcome != "partial" || res.Results[0].ErrorCode != "target-in-use" {
			t.Fatalf("member #2 becoming active after member #1 must trigger fresh lsof and refuse member #2 (callsAfter=%d): %+v", lsofCallsAfterMove, res)
		}
		if _, err := os.Stat(fg2); err != nil {
			t.Fatalf("active member #2 must remain untouched: %v", err)
		}
	})
}

func TestPurgeRefusesHardLinkedAuditLogOutsideStateDir(t *testing.T) {
	f := newPurgeFixture(t)
	singleFile := filepath.Join(f.shallow, "hardlink-audit.log")
	f.writeFileAged(singleFile, []byte("keep-safe"), 30*time.Minute)

	inv := f.scan()
	b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == singleFile })
	f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

	outsideFile := filepath.Join(f.base, "outside-precious.txt")
	if err := os.WriteFile(outsideFile, []byte("ORIGINAL-OUTSIDE\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outsideFile, filepath.Join(f.stateDir, "purge-log.jsonl")); err != nil {
		t.Fatal(err)
	}

	_, err := Purge(context.Background(), PurgeRequest{
		ConfigPath: f.cfgPath, StateDir: f.stateDir,
		Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
		Confirm: true,
	}, f.opts())
	if !errors.Is(err, ErrStateUnavailable) {
		t.Fatalf("hard-linked purge-log.jsonl must fail with ErrStateUnavailable, got %v", err)
	}
	if data, err := os.ReadFile(outsideFile); err != nil || string(data) != "ORIGINAL-OUTSIDE\n" {
		t.Fatalf("outside hard-linked file was modified: err=%v data=%q", err, string(data))
	}
	if _, err := os.Stat(singleFile); err != nil {
		t.Fatalf("candidate file must NOT be moved when audit log is hard-linked: %v", err)
	}
}

func TestPurgePreMoveAuditRecordsExactCollisionRenamedDestination(t *testing.T) {
	f := newPurgeFixture(t)
	singleFile := filepath.Join(f.shallow, "collide-audit.log")
	f.writeFileAged(singleFile, []byte("moved-payload"), 30*time.Minute)
	// Pre-populate Trash collision so collisionSafeTrashName picks a suffixed name on retry!
	if err := os.WriteFile(filepath.Join(f.trashDir, "collide-audit.log"), []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}

	inv := f.scan()
	b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == singleFile })
	f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

	o := f.opts()
	o.auditAppendFault = func(phase string) error {
		if phase == "completed" {
			return errors.New("injected completed audit failure")
		}
		return nil
	}
	res, err := Purge(context.Background(), PurgeRequest{
		ConfigPath: f.cfgPath, StateDir: f.stateDir,
		Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
		Confirm: true,
	}, o)
	if !errors.Is(err, ErrPartialPublication) || res.MovedCount != 1 || len(res.Results[0].Destinations) != 1 {
		t.Fatalf("expected ErrPartialPublication + moved destination, got err=%v res=%+v", err, res)
	}
	actualDest := res.Results[0].Destinations[0]
	if actualDest == "collide-audit.log" {
		t.Fatalf("expected collision-renamed destination, got %q", actualDest)
	}
	logRaw, lerr := os.ReadFile(filepath.Join(f.stateDir, "purge-log.jsonl"))
	if lerr != nil {
		t.Fatal(lerr)
	}
	foundExactDest := false
	for _, line := range bytes.Split(bytes.TrimSpace(logRaw), []byte{'\n'}) {
		var rec map[string]any
		if json.Unmarshal(line, &rec) == nil && rec["phase"] == "planned-move" && rec["destination"] == actualDest && rec["source"] == singleFile {
			foundExactDest = true
		}
	}
	if !foundExactDest {
		t.Fatalf("pre-move purge-log.jsonl must already contain exact collision-renamed destination %q:\n%s", actualDest, string(logRaw))
	}
}

func TestPurgeV3ReviewRegressions(t *testing.T) {
	t.Run("mutations-after-planned-move-wal-fsync-refused-before-rename", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			mutate   func(f *purgeFixture, dirPath string)
			wantCode string
		}{
			{
				name: "parent-relocated-after-wal-fsync",
				mutate: func(f *purgeFixture, dirPath string) {
					parentDir := filepath.Dir(dirPath)
					outside := filepath.Join(f.home, "outside-after-wal")
					_ = os.Rename(parentDir, outside)
					_ = os.Symlink(outside, parentDir)
				},
				wantCode: "target-symlink",
			},
			{
				name: "new-descendant-after-wal-fsync",
				mutate: func(_ *purgeFixture, dirPath string) {
					_ = os.WriteFile(filepath.Join(dirPath, "post-wal.txt"), []byte("late"), 0600)
				},
				wantCode: "bundle-changed-since-scan",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newPurgeFixture(t)
				dirPath := filepath.Join(f.repoDir, "artifacts", "wal-race-"+tc.name)
				f.writeFileAged(filepath.Join(dirPath, "shot.png"), []byte("orig"), 30*time.Minute)

				inv := f.scan()
				b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dirPath })
				f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

				renameCalls := 0
				mutated := false
				o := f.opts()
				baseRename := o.renameAt
				if baseRename == nil {
					baseRename = renameNoReplaceAnchored
				}
				o.afterPlannedMove = func(_, _, _ string) {
					if !mutated {
						mutated = true
						tc.mutate(f, dirPath)
					}
				}
				o.renameAt = func(srcA *dirAnchor, srcP, srcN string, dstA *dirAnchor, dstP, dstN string) error {
					renameCalls++
					return baseRename(srcA, srcP, srcN, dstA, dstP, dstN)
				}
				res, err := Purge(context.Background(), PurgeRequest{
					ConfigPath: f.cfgPath, StateDir: f.stateDir,
					Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
					Confirm: true,
				}, o)
				if err != nil {
					t.Fatalf("unexpected err: %v", err)
				}
				if renameCalls != 0 || res.MovedCount != 0 || res.Results[0].ErrorCode != tc.wantCode {
					t.Fatalf("%s: expected 0 renames and %s, got renameCalls=%d res=%+v", tc.name, tc.wantCode, renameCalls, res.Results[0])
				}
			})
		}
	})

	t.Run("lsof-freshness-enforced-after-wal-fsync-and-collision-retry", func(t *testing.T) {
		f := newPurgeFixture(t)
		singleFile := filepath.Join(f.shallow, "retry-lsof.log")
		f.writeFileAged(singleFile, []byte("keep-on-retry"), 30*time.Minute)

		inv := f.scan()
		b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == singleFile })
		f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

		curTime := f.now
		attempt := 0
		retryCollided := false
		lsofCalls := 0
		o := f.opts()
		o.now = func() time.Time { return curTime }
		o.lsof = func(context.Context, uint32) ([]byte, error) {
			lsofCalls++
			if retryCollided {
				return []byte(fmt.Sprintf("p555\nceditor\nf4w\nn%s\n", singleFile)), nil
			}
			return []byte("p100\ncsynthetic\nfcwd\nD0x1000001\ni1\nn/\n"), nil
		}
		o.renameAt = func(_ *dirAnchor, _, _ string, _ *dirAnchor, _, _ string) error {
			attempt++
			if attempt == 1 {
				// Simulate EEXIST collision on first attempt plus >2s elapsed before retry.
				retryCollided = true
				curTime = curTime.Add(3 * time.Second)
				return syscall.EEXIST
			}
			t.Fatalf("attempt 2 renameFn must NOT run after lsof became target-in-use on retry")
			return nil
		}
		res, err := Purge(context.Background(), PurgeRequest{
			ConfigPath: f.cfgPath, StateDir: f.stateDir,
			Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
			Confirm: true,
		}, o)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if lsofCalls < 2 || attempt != 1 || res.MovedCount != 0 || res.Results[0].ErrorCode != "target-in-use" {
			t.Fatalf("expected lsof refresh on collision retry to refuse target-in-use (lsofCalls=%d attempt=%d): %+v", lsofCalls, attempt, res.Results[0])
		}
		if _, statErr := os.Stat(singleFile); statErr != nil {
			t.Fatalf("source must remain untouched after retry refusal: %v", statErr)
		}
	})

	t.Run("file-group-rechecks-git-and-lockfile-before-every-member", func(t *testing.T) {
		for _, mode := range []string{"git-add-member-2", "git-lockfile-before-member-2"} {
			t.Run(mode, func(t *testing.T) {
				f := newPurgeFixture(t)
				fg1 := filepath.Join(f.repoDir, "fg-a.png")
				fg2 := filepath.Join(f.repoDir, "fg-b.png")
				f.writeFileAged(fg1, []byte("aaaa"), 30*time.Minute)
				f.writeFileAged(fg2, []byte("bbbbbb"), 30*time.Minute)

				inv := f.scan()
				fgB := f.findBundle(inv, func(b object) bool { return text(b["path"]) == f.repoDir && text(b["kind"]) == "file-group" })
				f.decideEphemeral(text(fgB["id"]), text(fgB["metadata_digest"]))

				indexLock := filepath.Join(f.repoDir, ".git", "index.lock")
				defer os.Remove(indexLock)

				o := f.opts()
				baseRename := o.renameAt
				if baseRename == nil {
					baseRename = renameNoReplaceAnchored
				}
				o.renameAt = func(srcA *dirAnchor, srcP, srcN string, dstA *dirAnchor, dstP, dstN string) error {
					err := baseRename(srcA, srcP, srcN, dstA, dstP, dstN)
					if err == nil && srcN == "fg-a.png" {
						if mode == "git-add-member-2" {
							runGitCmd(t, f.repoDir, "add", "fg-b.png")
						} else {
							_ = os.WriteFile(indexLock, []byte("locked"), 0600)
						}
					}
					return err
				}
				res, err := Purge(context.Background(), PurgeRequest{
					ConfigPath: f.cfgPath, StateDir: f.stateDir,
					Targets: []PurgeTarget{{ID: text(fgB["id"]), Digest: text(fgB["metadata_digest"])}},
					Confirm: true,
				}, o)
				if err != nil {
					t.Fatalf("%s: unexpected err: %v", mode, err)
				}
				wantCode := "git-tracked-or-uncertain"
				if mode == "git-lockfile-before-member-2" {
					wantCode = "repo-git-locked"
				}
				if res.PartialCount != 1 || res.MovedFiles != 1 || res.Results[0].Outcome != "partial" || res.Results[0].ErrorCode != wantCode {
					t.Fatalf("%s: expected partial move with %s, got %+v", mode, wantCode, res)
				}
				if _, statErr := os.Stat(fg2); statErr != nil {
					t.Fatalf("%s: member #2 must remain untouched: %v", mode, statErr)
				}
			})
		}
	})

	t.Run("deadline-exceeded-stops-next-bundle-with-request-timeout-and-finishes-accounting", func(t *testing.T) {
		f := newPurgeFixture(t)
		dir1 := filepath.Join(f.repoDir, "artifacts", "timeout-1")
		dir2 := filepath.Join(f.repoDir, "artifacts", "timeout-2")
		f.writeFileAged(filepath.Join(dir1, "a.png"), []byte("a"), 30*time.Minute)
		f.writeFileAged(filepath.Join(dir2, "b.png"), []byte("b"), 30*time.Minute)

		inv := f.scan()
		b1 := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dir1 })
		b2 := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dir2 })
		f.decideEphemeral(text(b1["id"]), text(b1["metadata_digest"]))
		f.decideEphemeral(text(b2["id"]), text(b2["metadata_digest"]))

		ctx := &testDeadlineContext{Context: context.Background(), done: make(chan struct{})}
		o := f.opts()
		baseRename := o.renameAt
		if baseRename == nil {
			baseRename = renameNoReplaceAnchored
		}
		o.renameAt = func(srcA *dirAnchor, srcP, srcN string, dstA *dirAnchor, dstP, dstN string) error {
			err := baseRename(srcA, srcP, srcN, dstA, dstP, dstN)
			if err == nil && srcN == "timeout-1" {
				// Deterministically expire the caller's execution deadline right after bundle 1 moves.
				ctx.expire()
			}
			return err
		}
		res, err := Purge(ctx, PurgeRequest{
			ConfigPath: f.cfgPath, StateDir: f.stateDir,
			Targets: []PurgeTarget{
				{ID: text(b1["id"]), Digest: text(b1["metadata_digest"])},
				{ID: text(b2["id"]), Digest: text(b2["metadata_digest"])},
			},
			Confirm: true,
		}, o)
		if err != nil {
			t.Fatalf("expected clean post-move accounting on deadline exceeded, got err=%v", err)
		}
		if res.MovedCount != 1 || res.Results[0].Outcome != "moved" || res.Results[1].Outcome != "refused" || res.Results[1].ErrorCode != "request-timeout" {
			t.Fatalf("expected bundle 1 moved and bundle 2 request-timeout, got %+v", res)
		}
		if _, statErr := os.Stat(filepath.Join(dir2, "b.png")); statErr != nil {
			t.Fatalf("bundle 2 must remain untouched after timeout: %v", statErr)
		}
		invAfter, ierr := readInventory(context.Background(), filepath.Join(f.stateDir, "inventory.json"))
		if ierr != nil || len(arr(invAfter["bundles"])) != 1 {
			t.Fatalf("expected inventory updated cleanly with 1 remaining bundle, err=%v count=%d", ierr, len(arr(invAfter["bundles"])))
		}
	})
}

type testDeadlineContext struct {
	context.Context
	done    chan struct{}
	expired atomic.Bool
}

func (c *testDeadlineContext) expire() {
	if c.expired.CompareAndSwap(false, true) {
		close(c.done)
	}
}

func (c *testDeadlineContext) Done() <-chan struct{} { return c.done }
func (c *testDeadlineContext) Err() error {
	if c.expired.Load() {
		return context.DeadlineExceeded
	}
	return nil
}

func TestPurgeV4ReviewRegressions(t *testing.T) {
	t.Run("git-aging-lsof-past-2s-fails-closed-without-refreshing-lsof-after-git", func(t *testing.T) {
		f := newPurgeFixture(t)
		dirPath := filepath.Join(f.repoDir, "artifacts", "git-ages-lsof")
		f.writeFileAged(filepath.Join(dirPath, "shot.png"), []byte("orig"), 30*time.Minute)

		inv := f.scan()
		b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dirPath })
		f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

		curTime := f.now
		lsofCalls := 0
		lsofCallsAfterGit := 0
		gitAged := false
		renameCalls := 0
		o := f.opts()
		o.now = func() time.Time { return curTime }
		o.lsof = func(context.Context, uint32) ([]byte, error) {
			lsofCalls++
			if gitAged {
				lsofCallsAfterGit++
			}
			return []byte("p100\ncsynthetic\nfcwd\nD0x1000001\ni1\nn/\n"), nil
		}
		o.afterGitVerify = func(string) {
			gitAged = true
			curTime = curTime.Add(3 * time.Second)
		}
		o.renameAt = func(*dirAnchor, string, string, *dirAnchor, string, string) error {
			renameCalls++
			return nil
		}
		res, err := Purge(context.Background(), PurgeRequest{
			ConfigPath: f.cfgPath, StateDir: f.stateDir,
			Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
			Confirm: true,
		}, o)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if renameCalls != 0 || lsofCallsAfterGit != 0 || res.MovedCount != 0 || res.Results[0].ErrorCode != "process-check-unavailable" {
			t.Fatalf("expected fail-closed process-check-unavailable without refreshing lsof after Git (renameCalls=%d lsofCalls=%d afterGit=%d): %+v", renameCalls, lsofCalls, lsofCallsAfterGit, res.Results[0])
		}
	})

	t.Run("parent-relocated-outside-root-during-final-directory-walk-refused", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			relocate func(parentDir, outside string)
			wantCode string
		}{
			{
				name: "parent-moved-away-enoent",
				relocate: func(parentDir, outside string) {
					_ = os.Rename(parentDir, outside)
				},
				wantCode: "bundle-changed-since-scan",
			},
			{
				name: "parent-replaced-with-new-dir",
				relocate: func(parentDir, outside string) {
					_ = os.Rename(parentDir, outside)
					_ = os.Mkdir(parentDir, 0700)
				},
				wantCode: "bundle-changed-since-scan",
			},
			{
				name: "parent-replaced-with-symlink",
				relocate: func(parentDir, outside string) {
					_ = os.Rename(parentDir, outside)
					_ = os.Symlink(outside, parentDir)
				},
				wantCode: "target-symlink",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newPurgeFixture(t)
				parentDir := filepath.Join(f.repoDir, "artifacts")
				dirPath := filepath.Join(parentDir, "walk-relocate-"+tc.name)
				f.writeFileAged(filepath.Join(dirPath, "shot.png"), []byte("keep-safe"), 30*time.Minute)
				outside := filepath.Join(f.home, "outside-during-walk-"+tc.name)

				inv := f.scan()
				b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dirPath })
				f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

				renameCalls := 0
				relocated := false
				o := f.opts()
				o.afterDirWalk = func(string) {
					if !relocated {
						relocated = true
						tc.relocate(parentDir, outside)
					}
				}
				o.renameAt = func(*dirAnchor, string, string, *dirAnchor, string, string) error {
					renameCalls++
					return nil
				}
				res, err := Purge(context.Background(), PurgeRequest{
					ConfigPath: f.cfgPath, StateDir: f.stateDir,
					Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
					Confirm: true,
				}, o)
				if err != nil {
					t.Fatalf("%s: unexpected err: %v", tc.name, err)
				}
				if renameCalls != 0 || res.MovedCount != 0 || res.Results[0].ErrorCode != tc.wantCode {
					t.Fatalf("%s: expected 0 renames and %s, got renameCalls=%d res=%+v", tc.name, tc.wantCode, renameCalls, res.Results[0])
				}
				if _, statErr := os.Stat(filepath.Join(outside, filepath.Base(dirPath), "shot.png")); statErr != nil {
					t.Fatalf("%s: relocated directory contents disturbed: %v", tc.name, statErr)
				}
			})
		}
	})

	t.Run("verify-entry-outlasting-lsof-age-or-ctx-deadline-refused-before-rename", func(t *testing.T) {
		t.Run("lsof-expired-during-verify-entry", func(t *testing.T) {
			f := newPurgeFixture(t)
			singleFile := filepath.Join(f.shallow, "leaf-lsof-expire.log")
			f.writeFileAged(singleFile, []byte("keep"), 30*time.Minute)

			inv := f.scan()
			b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == singleFile })
			f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

			curTime := f.now
			renameCalls := 0
			o := f.opts()
			o.now = func() time.Time { return curTime }
			o.afterVerifyEntryBeforeMove = func(_, _ string) {
				curTime = curTime.Add(3 * time.Second)
			}
			o.renameAt = func(*dirAnchor, string, string, *dirAnchor, string, string) error {
				renameCalls++
				return nil
			}
			res, err := Purge(context.Background(), PurgeRequest{
				ConfigPath: f.cfgPath, StateDir: f.stateDir,
				Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
				Confirm: true,
			}, o)
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if renameCalls != 0 || res.MovedCount != 0 || res.Results[0].ErrorCode != "process-check-unavailable" {
				t.Fatalf("expected 0 renames and process-check-unavailable, got renameCalls=%d res=%+v", renameCalls, res.Results[0])
			}
		})

		t.Run("ctx-deadline-expired-during-verify-entry", func(t *testing.T) {
			f := newPurgeFixture(t)
			singleFile := filepath.Join(f.shallow, "leaf-ctx-expire.log")
			f.writeFileAged(singleFile, []byte("keep"), 30*time.Minute)

			inv := f.scan()
			b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == singleFile })
			f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

			ctx := &testDeadlineContext{Context: context.Background(), done: make(chan struct{})}
			renameCalls := 0
			o := f.opts()
			o.afterVerifyEntryBeforeMove = func(_, _ string) {
				ctx.expire()
			}
			o.renameAt = func(*dirAnchor, string, string, *dirAnchor, string, string) error {
				renameCalls++
				return nil
			}
			res, err := Purge(ctx, PurgeRequest{
				ConfigPath: f.cfgPath, StateDir: f.stateDir,
				Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
				Confirm: true,
			}, o)
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if renameCalls != 0 || res.MovedCount != 0 || res.Results[0].ErrorCode != "request-timeout" {
				t.Fatalf("expected 0 renames and request-timeout, got renameCalls=%d res=%+v", renameCalls, res.Results[0])
			}
		})
	})

	t.Run("shared-post-move-budget-is-bound-even-for-deadlineless-cli-context", func(t *testing.T) {
		f := newPurgeFixture(t)
		dir1 := filepath.Join(f.repoDir, "artifacts", "cli-post-move-budget-1")
		dir2 := filepath.Join(f.repoDir, "artifacts", "cli-post-move-budget-2")
		f.writeFileAged(filepath.Join(dir1, "shot.png"), []byte("payload-1"), 30*time.Minute)
		f.writeFileAged(filepath.Join(dir2, "shot.png"), []byte("payload-2"), 30*time.Minute)

		inv := f.scan()
		b1 := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dir1 })
		b2 := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dir2 })
		f.decideEphemeral(text(b1["id"]), text(b1["metadata_digest"]))
		f.decideEphemeral(text(b2["id"]), text(b2["metadata_digest"]))

		var verifyDeadline, acctDeadline, lsofAfterMoveDeadline time.Time
		var sawVerify, sawAcct, sawLsofAfterMove bool
		beforePurge := time.Now()
		o := f.opts()
		o.onPostMoveContext = func(stage string, pCtx context.Context) {
			dl, ok := pCtx.Deadline()
			if !ok {
				t.Errorf("post-move stage %q received a deadline-less context", stage)
				return
			}
			if stage == "verify" {
				sawVerify = true
				verifyDeadline = dl
			}
			if stage == "accounting" {
				sawAcct = true
				acctDeadline = dl
			}
		}
		o.lsof = func(lsofCtx context.Context, _ uint32) ([]byte, error) {
			if sawVerify {
				if dl, ok := lsofCtx.Deadline(); ok {
					sawLsofAfterMove = true
					lsofAfterMoveDeadline = dl
				} else {
					t.Errorf("lsof after first move MUST receive a reserve-bounded deadline")
				}
			}
			return []byte("p100\ncsynthetic\nfcwd\nD0x1000001\ni1\nn/\n"), nil
		}
		// Pass a deadline-less context.Background() (simulating CLI main.go).
		res, err := Purge(context.Background(), PurgeRequest{
			ConfigPath: f.cfgPath, StateDir: f.stateDir,
			Targets: []PurgeTarget{
				{ID: text(b1["id"]), Digest: text(b1["metadata_digest"])},
				{ID: text(b2["id"]), Digest: text(b2["metadata_digest"])},
			},
			Confirm: true,
		}, o)
		if err != nil || res.MovedCount != 2 {
			t.Fatalf("expected clean 2-bundle move under bounded post-move context, err=%v res=%+v", err, res)
		}
		if !sawVerify || !sawAcct || !sawLsofAfterMove {
			t.Fatalf("expected verify, accounting, and post-move lsof stages observed: verify=%v acct=%v lsof=%v", sawVerify, sawAcct, sawLsofAfterMove)
		}
		wantReserveDeadline := acctDeadline.Add(-postMoveAccountingReserve)
		if !verifyDeadline.Equal(wantReserveDeadline) {
			t.Fatalf("verify deadline MUST equal acctDeadline - 5s reserve: got verify=%v want=%v (acct=%v)", verifyDeadline, wantReserveDeadline, acctDeadline)
		}
		if !lsofAfterMoveDeadline.Equal(wantReserveDeadline) {
			t.Fatalf("post-move lsof deadline MUST equal acctDeadline - 5s reserve: got lsof=%v want=%v (acct=%v)", lsofAfterMoveDeadline, wantReserveDeadline, acctDeadline)
		}
		if remaining := acctDeadline.Sub(beforePurge); remaining <= 0 || remaining > postMoveTotalBudget+2*time.Second {
			t.Fatalf("post-move accounting deadline out of expected 20s budget window: %v", remaining)
		}
	})
}

func TestPurgeV5ReviewDirMutationDuringPostWalkRecheckRefused(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(dirPath string)
	}{
		{
			name: "git-dir-added-to-root-during-ancestry-recheck",
			mutate: func(dirPath string) {
				_ = os.Mkdir(filepath.Join(dirPath, ".git"), 0700)
			},
		},
		{
			name: "new-file-added-to-root-during-ancestry-recheck",
			mutate: func(dirPath string) {
				_ = os.WriteFile(filepath.Join(dirPath, "late-root.txt"), []byte("late"), 0600)
			},
		},
		{
			name: "git-dir-added-to-nested-subdir-during-ancestry-recheck",
			mutate: func(dirPath string) {
				_ = os.Mkdir(filepath.Join(dirPath, "nested", ".git"), 0700)
			},
		},
		{
			name: "new-file-added-to-nested-subdir-during-ancestry-recheck",
			mutate: func(dirPath string) {
				_ = os.WriteFile(filepath.Join(dirPath, "nested", "late-nested.txt"), []byte("late"), 0600)
			},
		},
		{
			name: "existing-file-modified-in-place-during-ancestry-recheck",
			mutate: func(dirPath string) {
				// Modify nested/child.png in-place (same byte length!) without
				// touching its parent directory metadata.
				f, err := os.OpenFile(filepath.Join(dirPath, "nested", "child.png"), os.O_WRONLY, 0)
				if err == nil {
					_, _ = f.WriteAt([]byte("CHILX"), 0)
					_ = f.Close()
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPurgeFixture(t)
			dirPath := filepath.Join(f.repoDir, "artifacts", "postwalk-"+tc.name)
			f.writeFileAged(filepath.Join(dirPath, "root.png"), []byte("root"), 30*time.Minute)
			f.writeFileAged(filepath.Join(dirPath, "nested", "child.png"), []byte("child"), 30*time.Minute)

			inv := f.scan()
			b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dirPath })
			f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

			renameCalls := 0
			mutated := false
			o := f.opts()
			o.afterDirWalk = func(string) {
				if !mutated {
					mutated = true
					// Advance slightly if needed and mutate directory during post-walk ancestry recheck.
					tc.mutate(dirPath)
				}
			}
			o.renameAt = func(*dirAnchor, string, string, *dirAnchor, string, string) error {
				renameCalls++
				return nil
			}
			res, err := Purge(context.Background(), PurgeRequest{
				ConfigPath: f.cfgPath, StateDir: f.stateDir,
				Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
				Confirm: true,
			}, o)
			if err != nil {
				t.Fatalf("%s: unexpected err: %v", tc.name, err)
			}
			if renameCalls != 0 || res.MovedCount != 0 || res.Results[0].ErrorCode != "bundle-changed-since-scan" {
				t.Fatalf("%s: expected 0 renames and bundle-changed-since-scan, got renameCalls=%d res=%+v", tc.name, renameCalls, res.Results[0])
			}
		})
	}
}

func TestPurgeV6PostMoveAccountingReserveStopsNextBundleAndPublishesCleanly(t *testing.T) {
	f := newPurgeFixture(t)
	dir1 := filepath.Join(f.repoDir, "artifacts", "reserve-1")
	dir2 := filepath.Join(f.repoDir, "artifacts", "reserve-2")
	f.writeFileAged(filepath.Join(dir1, "a.png"), []byte("aaaa"), 30*time.Minute)
	f.writeFileAged(filepath.Join(dir2, "b.png"), []byte("bbbb"), 30*time.Minute)

	inv := f.scan()
	b1 := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dir1 })
	b2 := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dir2 })
	f.decideEphemeral(text(b1["id"]), text(b1["metadata_digest"]))
	f.decideEphemeral(text(b2["id"]), text(b2["metadata_digest"]))

	curTime := f.now
	b2RenameCalls := 0
	o := f.opts()
	o.now = func() time.Time { return curTime }
	baseRename := o.renameAt
	if baseRename == nil {
		baseRename = renameNoReplaceAnchored
	}
	o.renameAt = func(srcA *dirAnchor, srcP, srcN string, dstA *dirAnchor, dstP, dstN string) error {
		if srcN == "reserve-2" {
			b2RenameCalls++
		}
		return baseRename(srcA, srcP, srcN, dstA, dstP, dstN)
	}
	o.beforeBundleReverify = func(bundleID string) {
		if bundleID == text(b2["id"]) {
			// Advance logical clock past postMoveDeadline - postMoveAccountingReserve
			// right after bundle 1 moved under deadline-less context.Background().
			curTime = curTime.Add(postMoveTotalBudget - postMoveAccountingReserve + time.Second)
		}
	}
	res, err := Purge(context.Background(), PurgeRequest{
		ConfigPath: f.cfgPath, StateDir: f.stateDir,
		Targets: []PurgeTarget{
			{ID: text(b1["id"]), Digest: text(b1["metadata_digest"])},
			{ID: text(b2["id"]), Digest: text(b2["metadata_digest"])},
		},
		Confirm: true,
	}, o)
	if err != nil {
		t.Fatalf("expected Phase 3 audit and publication to succeed cleanly with reserve left, got err=%v", err)
	}
	if b2RenameCalls != 0 || res.MovedCount != 1 || res.Results[0].Outcome != "moved" || res.Results[1].Outcome != "refused" || res.Results[1].ErrorCode != "request-timeout" {
		t.Fatalf("expected bundle 1 moved and bundle 2 refused request-timeout with 0 renames, b2Renames=%d res=%+v", b2RenameCalls, res)
	}
	if _, statErr := os.Stat(filepath.Join(dir2, "b.png")); statErr != nil {
		t.Fatalf("bundle 2 must remain untouched: %v", statErr)
	}
	logRaw, lerr := os.ReadFile(filepath.Join(f.stateDir, "purge-log.jsonl"))
	if lerr != nil || !strings.Contains(string(logRaw), `"phase":"completed"`) {
		t.Fatalf("expected completed audit log written cleanly, err=%v raw=%s", lerr, string(logRaw))
	}
	invAfter, ierr := readInventory(context.Background(), filepath.Join(f.stateDir, "inventory.json"))
	if ierr != nil || len(arr(invAfter["bundles"])) != 1 {
		t.Fatalf("expected inventory published cleanly with 1 remaining bundle, err=%v count=%d", ierr, len(arr(invAfter["bundles"])))
	}
}

func TestPurgeV7DirMutationDuringMemberSweepCaughtByPostMemberDirRecheck(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(dirPath string)
	}{
		{
			name: "new-file-in-root-during-member-sweep",
			mutate: func(dirPath string) {
				_ = os.WriteFile(filepath.Join(dirPath, "added-during-sweep.txt"), []byte("race"), 0600)
			},
		},
		{
			name: "new-file-in-nested-subdir-during-member-sweep",
			mutate: func(dirPath string) {
				_ = os.WriteFile(filepath.Join(dirPath, "nested", "added-during-sweep.txt"), []byte("race"), 0600)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPurgeFixture(t)
			dirPath := filepath.Join(f.repoDir, "artifacts", "sweep-"+tc.name)
			f.writeFileAged(filepath.Join(dirPath, "root.png"), []byte("root"), 30*time.Minute)
			f.writeFileAged(filepath.Join(dirPath, "nested", "child.png"), []byte("child"), 30*time.Minute)

			inv := f.scan()
			b := f.findBundle(inv, func(b object) bool { return text(b["path"]) == dirPath })
			f.decideEphemeral(text(b["id"]), text(b["metadata_digest"]))

			renameCalls := 0
			o := f.opts()
			o.afterMemberSweep = func(p string) {
				tc.mutate(p)
			}
			o.renameAt = func(*dirAnchor, string, string, *dirAnchor, string, string) error {
				renameCalls++
				return nil
			}
			res, err := Purge(context.Background(), PurgeRequest{
				ConfigPath: f.cfgPath, StateDir: f.stateDir,
				Targets: []PurgeTarget{{ID: text(b["id"]), Digest: text(b["metadata_digest"])}},
				Confirm: true,
			}, o)
			if err != nil {
				t.Fatalf("%s: unexpected err: %v", tc.name, err)
			}
			if renameCalls != 0 || res.MovedCount != 0 || res.Results[0].ErrorCode != "bundle-changed-since-scan" {
				t.Fatalf("%s: expected 0 renames and bundle-changed-since-scan, got renameCalls=%d res=%+v", tc.name, renameCalls, res.Results[0])
			}
		})
	}
}

func TestPurgeV8ReserveCtxStopsVerifyEntryAndPlannedMove(t *testing.T) {
	t.Run("verifyEntryBeforeMove-stops-on-expired-ctx-before-sweep", func(t *testing.T) {
		f := newPurgeFixture(t)
		dirPath := filepath.Join(f.repoDir, "artifacts", "v8-sweep-ctx")
		f.writeFileAged(filepath.Join(dirPath, "a.png"), []byte("a"), 30*time.Minute)
		f.writeFileAged(filepath.Join(dirPath, "sub", "b.png"), []byte("b"), 30*time.Minute)

		parentAnchor, err := openAnchoredDir(filepath.Dir(dirPath))
		if err != nil {
			t.Fatal(err)
		}
		defer parentAnchor.Close()

		dirInfo, err := os.Lstat(dirPath)
		if err != nil {
			t.Fatal(err)
		}
		dm, err := fileMetadata(dirInfo)
		if err != nil {
			t.Fatal(err)
		}
		expCtx := &testDeadlineContext{Context: context.Background(), done: make(chan struct{})}
		expCtx.expire()

		spec := PurgeTargetSpec{
			SourcePath: dirPath,
			ParentPath: filepath.Dir(dirPath),
			EntryName:  filepath.Base(dirPath),
			IsDir:      true,
			Dev:        dm.Dev,
			Ino:        dm.Ino,
			UID:        dm.UID,
			expectedDirs: []expectedDirSnapshot{{
				rel: "", dev: dm.Dev, ino: dm.Ino, uid: dm.UID,
				mode: dm.Mode, nlink: dm.Nlink, mtimeNS: dm.NS, ctimeNS: dm.CtimeNS,
			}},
			expectedDirMembers: map[string]expectedMemberMeta{"a.png": {rel: "a.png"}},
		}
		if err := verifyEntryBeforeMove(expCtx, parentAnchor, spec); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected verifyEntryBeforeMove to stop with context.DeadlineExceeded, got %v", err)
		}
	})

	t.Run("planned-move-audit-stops-on-expired-reserve-ctx", func(t *testing.T) {
		f := newPurgeFixture(t)
		singleFile := filepath.Join(f.shallow, "v8-planned-ctx.log")
		f.writeFileAged(singleFile, []byte("keep"), 30*time.Minute)

		fi, err := os.Lstat(singleFile)
		if err != nil {
			t.Fatal(err)
		}
		fm, err := fileMetadata(fi)
		if err != nil {
			t.Fatal(err)
		}

		renameCalls := 0
		auditCalls := 0
		sink := &TrashSink{
			trashDir: f.trashDir,
			uid:      f.uid,
			now:      func() time.Time { return f.now },
			renameAt: func(*dirAnchor, string, string, *dirAnchor, string, string) error {
				renameCalls++
				return nil
			},
		}
		expCtx := &testDeadlineContext{Context: context.Background(), done: make(chan struct{})}
		expCtx.expire()

		spec := PurgeTargetSpec{
			SourcePath: singleFile,
			ParentPath: filepath.Dir(singleFile),
			EntryName:  filepath.Base(singleFile),
			IsDir:      false,
			Dev:        fm.Dev,
			Ino:        fm.Ino,
			Size:       fm.Size,
			MtimeNS:    fm.NS,
			UID:        fm.UID,
			beforeRenameAttempt: func(attemptCtx context.Context, _ string) error {
				auditCalls++
				return attemptCtx.Err()
			},
		}
		_, err = sink.MoveToTrash(expCtx, spec)
		if !errors.Is(err, context.DeadlineExceeded) || renameCalls != 0 || auditCalls != 0 {
			t.Fatalf("expected expired reserve ctx to stop before planned-move/rename (err=%v renames=%d audits=%d)", err, renameCalls, auditCalls)
		}
	})

	t.Run("planned-move-receives-reserve-bounded-ctx-after-first-move", func(t *testing.T) {
		f := newPurgeFixture(t)
		file1 := filepath.Join(f.shallow, "v8-res-1.log")
		file2 := filepath.Join(f.shallow, "v8-res-2.log")
		f.writeFileAged(file1, []byte("one"), 30*time.Minute)
		f.writeFileAged(file2, []byte("two"), 30*time.Minute)

		inv := f.scan()
		b1 := f.findBundle(inv, func(b object) bool { return text(b["path"]) == file1 })
		b2 := f.findBundle(inv, func(b object) bool { return text(b["path"]) == file2 })
		f.decideEphemeral(text(b1["id"]), text(b1["metadata_digest"]))
		f.decideEphemeral(text(b2["id"]), text(b2["metadata_digest"]))

		var acctDeadline, b2MoveCtxDeadline time.Time
		var sawB2MoveCtx bool
		o := f.opts()
		baseSink := &TrashSink{trashDir: f.trashDir, uid: f.uid, now: func() time.Time { return f.now }, renameAt: o.renameAt}
		o.onPostMoveContext = func(stage string, pCtx context.Context) {
			if stage == "accounting" {
				acctDeadline, _ = pCtx.Deadline()
			}
		}
		o.PurgeSink = moveCtxCaptureSink{
			inner: baseSink,
			onMove: func(callCtx context.Context, spec PurgeTargetSpec) {
				if spec.SourcePath == file2 {
					if dl, ok := callCtx.Deadline(); ok {
						sawB2MoveCtx = true
						b2MoveCtxDeadline = dl
					}
				}
			},
		}
		res, err := Purge(context.Background(), PurgeRequest{
			ConfigPath: f.cfgPath, StateDir: f.stateDir,
			Targets: []PurgeTarget{
				{ID: text(b1["id"]), Digest: text(b1["metadata_digest"])},
				{ID: text(b2["id"]), Digest: text(b2["metadata_digest"])},
			},
			Confirm: true,
		}, o)
		if err != nil || res.MovedCount != 2 {
			t.Fatalf("expected clean 2-bundle move, err=%v res=%+v", err, res)
		}
		if !sawB2MoveCtx || !b2MoveCtxDeadline.Equal(acctDeadline.Add(-postMoveAccountingReserve)) {
			t.Fatalf("bundle 2 MoveToTrash (and planned-move/verifyEntryBeforeMove) MUST receive reserve-bounded ctx: saw=%v got=%v want=%v", sawB2MoveCtx, b2MoveCtxDeadline, acctDeadline.Add(-postMoveAccountingReserve))
		}
	})
}

type moveCtxCaptureSink struct {
	inner  PurgeSink
	onMove func(ctx context.Context, spec PurgeTargetSpec)
}

func (s moveCtxCaptureSink) Name() string { return s.inner.Name() }
func (s moveCtxCaptureSink) MoveToTrash(ctx context.Context, spec PurgeTargetSpec) (string, error) {
	if s.onMove != nil {
		s.onMove(ctx, spec)
	}
	return s.inner.MoveToTrash(ctx, spec)
}

func TestAppendPurgeAuditLogStopsBeforeSyncOnCtxExpiry(t *testing.T) {
	for _, stopStage := range []string{"before-fstat", "before-file-sync", "before-dir-sync"} {
		t.Run(stopStage, func(t *testing.T) {
			f := newPurgeFixture(t)
			stateAnchor, err := openAnchoredDir(f.stateDir)
			if err != nil {
				t.Fatal(err)
			}
			defer stateAnchor.Close()

			expCtx := &testDeadlineContext{Context: context.Background(), done: make(chan struct{})}
			var reached []string
			prevHook := testAppendPurgeAuditLogHook
			testAppendPurgeAuditLogHook = func(stage string) {
				reached = append(reached, stage)
				if stage == stopStage {
					expCtx.expire()
				}
			}
			defer func() { testAppendPurgeAuditLogHook = prevHook }()

			err = appendPurgeAuditLog(expCtx, stateAnchor, f.uid, []byte(`{"phase":"planned-move"}`))
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("%s: expected context.DeadlineExceeded, got %v", stopStage, err)
			}
			if stopStage == "before-fstat" {
				if len(reached) != 1 || reached[0] != "before-fstat" {
					t.Fatalf("expiring before-fstat MUST NOT reach after-fstat or later stages: %v", reached)
				}
				info, statErr := os.Stat(filepath.Join(f.stateDir, "purge-log.jsonl"))
				if statErr != nil {
					t.Fatalf("expected created audit log file: %v", statErr)
				}
				if info.Size() != 0 {
					t.Fatalf("expiring before-fstat MUST NOT write payload, got %d bytes", info.Size())
				}
			}
			if stopStage == "before-file-sync" {
				sawAfterFstat := false
				for _, s := range reached {
					if s == "after-fstat" {
						sawAfterFstat = true
					}
					if s == "before-dir-sync" {
						t.Fatalf("expiring before-file-sync MUST NOT reach before-dir-sync: %v", reached)
					}
				}
				if !sawAfterFstat {
					t.Fatalf("expected normal before-file-sync run to pass through after-fstat, got %v", reached)
				}
			}
		})
	}
}
