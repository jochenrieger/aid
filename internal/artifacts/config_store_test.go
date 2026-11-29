package artifacts

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"
	"testing"

	"github.com/jochenrieger/aid/internal/artifactscan"
)

func TestConfigReadSaveMigrationAndPreviewInvalidation(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	codeDir := filepath.Join(home, "code")
	stateDir := filepath.Join(base, "state")
	if err := os.MkdirAll(codeDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		t.Fatal(err)
	}

	wsDir := filepath.Join(home, "custom-work")
	if err := os.MkdirAll(wsDir, 0700); err != nil {
		t.Fatal(err)
	}

	svc := New(Config{
		StateDirectory: stateDir,
		WorkspaceRoots: func() []string { return []string{wsDir} },
		environment:    []string{"HOME=" + home},
	})
	defer svc.Close()

	// 1. Fresh home with no config file returns workspace-derived defaults and revision "empty".
	view := svc.ReadConfig(t.Context())
	if !view.Available || !view.Writable || !view.Persistent || view.Exists || view.Revision != "empty" || view.LegacySource {
		t.Fatalf("unexpected initial view: %+v", view)
	}
	if view.ConfigPath != artifactscan.PrimaryConfigPath(home) {
		t.Fatalf("expected primary config path %q, got %q", artifactscan.PrimaryConfigPath(home), view.ConfigPath)
	}
	if len(view.WorkspaceRoots) != 1 || view.WorkspaceRoots[0] != wsDir {
		t.Fatalf("expected workspaceRoots [%s], got %v", wsDir, view.WorkspaceRoots)
	}
	if len(view.Config.Roots) == 0 || view.Config.Roots[0].Path != wsDir {
		t.Fatalf("expected workspace-derived first root %q, got %+v", wsDir, view.Config.Roots)
	}

	// 2. Saving from "empty" writes ~/.config/aid/artifacts.json with 0600 perms.
	nextCfg := view.Config
	nextCfg.Roots = append([]ConfigRoot{{Path: codeDir, Mode: "discover", MaxDepth: 6}}, nextCfg.Roots...)
	nextCfg.Exclude = []string{"scratch-out", "*.bak"}
	nextCfg.Harnesses = []string{"claude", "t3"}
	saved, err := svc.SaveConfig(t.Context(), "empty", nextCfg)
	if err != nil {
		t.Fatalf("SaveConfig from empty: %v", err)
	}
	if !saved.Exists || saved.LegacySource || saved.Revision == "empty" || saved.Revision == "" {
		t.Fatalf("unexpected saved view: %+v", saved)
	}
	info, err := os.Stat(artifactscan.PrimaryConfigPath(home))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("expected 0600 primary artifacts.json, got err=%v info=%v", err, info)
	}

	// 3. Optimistic concurrency rejects stale revision with ErrConfigConflict.
	if _, err := svc.SaveConfig(t.Context(), "empty", nextCfg); !errors.Is(err, ErrConfigConflict) {
		t.Fatalf("expected ErrConfigConflict for stale revision, got %v", err)
	}

	// 4. Invalid config (credentials root / invalid exclude) fails with ErrConfigInvalid.
	badCfg := nextCfg
	badCfg.Roots = []ConfigRoot{{Path: filepath.Join(home, ".ssh"), Mode: "discover", MaxDepth: 4}}
	if _, err := svc.SaveConfig(t.Context(), saved.Revision, badCfg); !errors.Is(err, ErrConfigInvalid) {
		t.Fatalf("expected ErrConfigInvalid for .ssh root, got %v", err)
	}
	badEx := nextCfg
	badEx.Exclude = []string{"nested/bad"}
	if _, err := svc.SaveConfig(t.Context(), saved.Revision, badEx); !errors.Is(err, ErrConfigInvalid) {
		t.Fatalf("expected ErrConfigInvalid for slash in exclude, got %v", err)
	}

	// 5. Preview root policy honors saved exclude patterns.
	policy := svc.loadPreviewRoots(uint32(os.Getuid()))
	if previewLiveSupported {
		if !policy.valid {
			t.Fatal("expected valid previewRootPolicy after save")
		}
		if _, ok := policy.matchMember(indexedMember{
			path:       filepath.Join(codeDir, "proj", "shot.png"),
			bundlePath: filepath.Join(codeDir, "proj"),
		}); !ok {
			t.Fatal("expected non-excluded member under codeDir to match preview policy")
		}
		if _, ok := policy.matchMember(indexedMember{
			path:       filepath.Join(codeDir, "scratch-out", "shot.png"),
			bundlePath: filepath.Join(codeDir, "scratch-out"),
		}); ok {
			t.Fatal("expected excluded directory member to be refused by preview policy")
		}
		if _, ok := policy.matchMember(indexedMember{
			path:       filepath.Join(codeDir, "proj", "dump.bak"),
			bundlePath: filepath.Join(codeDir, "proj"),
		}); ok {
			t.Fatal("expected excluded glob member to be refused by preview policy")
		}
	}
}

func TestConfigMigratesFromLegacyRootsOnFirstSave(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	codeDir := filepath.Join(home, "code")
	stateDir := filepath.Join(base, "state")
	for _, d := range []string{codeDir, stateDir, filepath.Join(home, ".config", "agent-artifacts")} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	legacyPath := artifactscan.LegacyConfigPath(home)
	legacyContent := `{"schema":"agent-artifacts.roots/v1","roots":[{"path":"` + codeDir + `","mode":"bundles","max_depth":5}],"limits":{"max_files":50000,"max_seconds":45}}`
	if err := os.WriteFile(legacyPath, []byte(legacyContent), 0600); err != nil {
		t.Fatal(err)
	}

	svc := New(Config{
		StateDirectory: stateDir,
		environment:    []string{"HOME=" + home},
	})
	defer svc.Close()

	// Reads legacy file and flags legacySource=true.
	view := svc.ReadConfig(t.Context())
	if !view.Available || !view.Exists || !view.LegacySource || view.ConfigPath != legacyPath {
		t.Fatalf("expected legacy view, got %+v", view)
	}
	if len(view.Config.Roots) != 1 || view.Config.Roots[0].Path != codeDir || view.Config.Limits.MaxFiles != 50000 {
		t.Fatalf("unexpected legacy parsed config: %+v", view.Config)
	}

	// Saving migrates to ~/.config/aid/artifacts.json, leaving legacy untouched and switching service configFile.
	updated := view.Config
	updated.Exclude = []string{"tmp-out"}
	saved, err := svc.SaveConfig(t.Context(), view.Revision, updated)
	if err != nil {
		t.Fatalf("SaveConfig migrating from legacy: %v", err)
	}
	primaryPath := artifactscan.PrimaryConfigPath(home)
	if saved.ConfigPath != primaryPath || saved.LegacySource || !slices.Equal(saved.Config.Exclude, []string{"tmp-out"}) {
		t.Fatalf("unexpected migrated saved view: %+v", saved)
	}
	if svc.currentConfigFile() != primaryPath {
		t.Fatalf("service configFile did not switch to primary: %q", svc.currentConfigFile())
	}
	// Legacy file still intact on disk.
	if got, err := os.ReadFile(legacyPath); err != nil || string(got) != legacyContent {
		t.Fatalf("legacy file was altered: err=%v got=%q", err, string(got))
	}
}

func TestConfigFixtureModeInMemorySave(t *testing.T) {
	svc := New(Config{
		Fixture:        "healthy",
		WorkspaceRoots: func() []string { return []string{"/Users/demo/code"} },
	})
	defer svc.Close()

	view := svc.ReadConfig(context.Background())
	if !view.Available || !view.Writable || view.Persistent || view.Revision != "fixture-0" {
		t.Fatalf("unexpected fixture view: %+v", view)
	}
	cfg := view.Config
	cfg.Exclude = []string{"*.tmp"}
	saved, err := svc.SaveConfig(context.Background(), view.Revision, cfg)
	if err != nil {
		t.Fatalf("fixture SaveConfig: %v", err)
	}
	if saved.Revision != "fixture-1" || !slices.Equal(saved.Config.Exclude, []string{"*.tmp"}) {
		t.Fatalf("unexpected fixture saved view: %+v", saved)
	}
	if _, err := svc.SaveConfig(context.Background(), "fixture-0", cfg); !errors.Is(err, ErrConfigConflict) {
		t.Fatalf("expected fixture conflict, got %v", err)
	}
}

func TestPreviewPolicyEnforcesHarnessRootsAndDynamicDefaultConfigPath(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	codeDir := filepath.Join(home, "code")
	harnessSub := filepath.Join(codeDir, "protected-harness")
	claudeWT := filepath.Join(home, ".claude", "worktrees", "wt1")
	stateDir := filepath.Join(base, "state")
	for _, d := range []string{harnessSub, claudeWT, stateDir} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}

	svc := New(Config{
		StateDirectory: stateDir,
		environment:    []string{"HOME=" + home},
	})
	defer svc.Close()

	// Start with legacy roots.json on disk, then create ~/.config/aid/artifacts.json
	// externally: currentConfigFile() must follow the new primary immediately.
	legacyPath := artifactscan.LegacyConfigPath(home)
	if err := os.MkdirAll(filepath.Dir(legacyPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPath, []byte(`{"schema":"agent-artifacts.roots/v1","roots":[{"path":"`+codeDir+`","mode":"discover","max_depth":7}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if got := svc.currentConfigFile(); got != legacyPath {
		t.Fatalf("expected legacy path %q, got %q", legacyPath, got)
	}

	primaryPath := artifactscan.PrimaryConfigPath(home)
	if err := os.MkdirAll(filepath.Dir(primaryPath), 0700); err != nil {
		t.Fatal(err)
	}
	primaryBody := `{
  "schema": "agent-artifacts.roots/v1",
  "roots": [{"path": "` + home + `", "mode": "discover", "max_depth": 7}],
  "harness_roots": [{"harness": "custom", "bucket": "b1", "path": "` + harnessSub + `", "kind": "bucket"}]
}`
	if err := os.WriteFile(primaryPath, []byte(primaryBody), 0600); err != nil {
		t.Fatal(err)
	}
	if got := svc.currentConfigFile(); got != primaryPath {
		t.Fatalf("expected dynamic switch to primary %q, got %q", primaryPath, got)
	}

	if previewLiveSupported {
		policy := svc.loadPreviewRoots(uint32(os.Getuid()))
		if !policy.valid {
			t.Fatal("expected valid preview policy")
		}
		// Control: ordinary file under home/code IS previewable.
		if _, ok := policy.matchMember(indexedMember{
			path:       filepath.Join(codeDir, "demo", "shot.png"),
			bundlePath: filepath.Join(codeDir, "demo"),
		}); !ok {
			t.Fatal("expected ordinary file under allowed home root to be previewable")
		}
		if _, ok := policy.matchMember(indexedMember{
			path:       filepath.Join(harnessSub, "shot.png"),
			bundlePath: harnessSub,
		}); ok {
			t.Fatal("expected harness_roots path inside allowed root to be refused by preview policy")
		}
		if _, ok := policy.matchMember(indexedMember{
			path:       filepath.Join(claudeWT, "shot.png"),
			bundlePath: claudeWT,
		}); ok {
			t.Fatal("expected .claude/worktrees path inside allowed root to be refused by preview policy")
		}
	}
}

func TestConfigReadRefusesFIFOWithoutBlocking(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("unix FIFO test")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	cfgDir := filepath.Join(home, ".config", "aid")
	stateDir := filepath.Join(base, "state")
	for _, d := range []string{cfgDir, stateDir} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	fifoPath := filepath.Join(cfgDir, "artifacts.json")
	if err := syscall.Mkfifo(fifoPath, 0600); err != nil {
		t.Fatal(err)
	}
	svc := New(Config{
		StateDirectory: stateDir,
		environment:    []string{"HOME=" + home},
	})
	defer svc.Close()

	view := svc.ReadConfig(t.Context())
	if view.Available || view.Writable || view.Reason == nil || *view.Reason != "artifacts-config-unsafe" {
		t.Fatalf("expected FIFO to fail fast as artifacts-config-unsafe, got %+v", view)
	}
}
