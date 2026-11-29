package production

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSlice1BundleBenignFilesSafeModesSymlinkParentAndMinMacOS(t *testing.T) {
	requireNativeReleaseDirectory(t)

	t.Run("benign DS_Store README LICENSE and safe 0640/0750 masks accepted", func(t *testing.T) {
		w := newWorld(t)
		bundle := w.bundle(revA)
		put(t, filepath.Join(bundle, ".DS_Store"), []byte("finder metadata"), 0644)
		put(t, filepath.Join(bundle, "bin", ".DS_Store"), []byte("finder metadata"), 0644)
		put(t, filepath.Join(bundle, "README.md"), []byte("# AID\n"), 0644)
		put(t, filepath.Join(bundle, "LICENSE"), []byte("MIT\n"), 0644)
		if err := os.Chmod(filepath.Join(bundle, "manifest.json"), 0640); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(bundle, "bin", "aid"), 0750); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(bundle, "bin"), 0750); err != nil {
			t.Fatal(err)
		}
		// Symlinked Downloads-style parent pointing to the bundle.
		downloadsLink := filepath.Join(w.base, "downloads-link")
		if err := os.Symlink(filepath.Dir(bundle), downloadsLink); err != nil {
			t.Fatal(err)
		}
		linkedBundle := filepath.Join(downloadsLink, filepath.Base(bundle))
		if _, err := w.op.verifyBundle(context.Background(), linkedBundle); err != nil {
			t.Fatalf("expected bundle with benign files, 0640/0750 modes and symlinked parent to verify: %v", err)
		}
	})

	t.Run("benign filename as symlink is still rejected", func(t *testing.T) {
		w := newWorld(t)
		bundle := w.bundle(revA)
		if err := os.Symlink("/etc/hosts", filepath.Join(bundle, "README.md")); err != nil {
			t.Fatal(err)
		}
		if _, err := w.op.verifyBundle(context.Background(), bundle); err == nil {
			t.Fatal("symlinked README.md inside bundle was accepted")
		}
	})

	t.Run("MinimumMacOS uses versionAtLeast", func(t *testing.T) {
		for _, tc := range []struct {
			min  string
			want bool
		}{
			{"15.0", true},
			{"15.0.1", true},
			{"15.4", true},
			{"26.0", true},
			{"14.9", false},
			{"invalid", false},
		} {
			w := newWorld(t)
			bundle := w.bundle(revA)
			manifestPath := filepath.Join(bundle, "manifest.json")
			var m Manifest
			if err := json.Unmarshal(w.bytes(manifestPath), &m); err != nil {
				t.Fatal(err)
			}
			m.Platform.MinimumMacOS = tc.min
			raw, _ := json.Marshal(m)
			if err := os.WriteFile(manifestPath, raw, 0644); err != nil {
				t.Fatal(err)
			}
			_, err := w.op.verifyBundle(context.Background(), bundle)
			if (err == nil) != tc.want {
				t.Fatalf("MinimumMacOS=%q: got err=%v, want ok=%t", tc.min, err, tc.want)
			}
		}
	})
}

func TestSlice1PortAndPurgeLifecycle(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := newWorld(t)
	var probedPorts []int
	var healthPorts []int
	w.h.ProbePortAt = func(ctx context.Context, port int) bool {
		probedPorts = append(probedPorts, port)
		if w.loaded[Dashboard] {
			return port != w.spec(Dashboard).effectivePort()
		}
		return w.h.ProbePort(ctx)
	}
	w.h.HealthAt = func(ctx context.Context, port int) *Health {
		healthPorts = append(healthPorts, port)
		return w.h.Health(ctx)
	}

	opts, err := ParseOptions([]string{"install", "--bundle", w.bundle(revA), "--path", w.tools + ":/nonexistent/path/entry", "--port", "3145", "--no-tailscale"})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.runOpts(opts); err != nil {
		t.Fatalf("install on custom port with missing PATH entry failed: %v", err)
	}
	if !strings.Contains(w.out.String(), "Warning: skipping PATH entry does not exist") {
		t.Fatalf("expected missing PATH warning, got: %s", w.out.String())
	}
	if !strings.Contains(w.out.String(), "http://127.0.0.1:3145/") {
		t.Fatalf("expected custom port in output, got: %s", w.out.String())
	}
	if got := w.spec(Dashboard).effectivePort(); got != 3145 {
		t.Fatalf("expected persisted dashboard port 3145, got %d", got)
	}
	if len(probedPorts) == 0 || probedPorts[0] != 3145 {
		t.Fatalf("expected port 3145 to be probed, got %v", probedPorts)
	}
	if len(healthPorts) == 0 || healthPorts[len(healthPorts)-1] != 3145 {
		t.Fatalf("expected health check on port 3145, got %v", healthPorts)
	}

	// Restart with a new port updates the LaunchAgent plist cleanly.
	restartOpts, err := ParseOptions([]string{"restart", "dashboard", "--port", "3146"})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.runOpts(restartOpts); err != nil {
		t.Fatalf("restart with --port failed: %v", err)
	}
	if got := w.spec(Dashboard).effectivePort(); got != 3146 {
		t.Fatalf("expected updated dashboard port 3146, got %d", got)
	}

	// Same-revision update with a new --port applies the port change.
	updatePortOpts, err := ParseOptions([]string{"update", "dashboard", "--bundle", w.bundle(revA), "--port", "3147"})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.runOpts(updatePortOpts); err != nil {
		t.Fatalf("same-revision update with --port failed: %v", err)
	}
	if got := w.spec(Dashboard).effectivePort(); got != 3147 {
		t.Fatalf("expected same-revision update port 3147, got %d", got)
	}

	// Place a foreign file in ~/.local/bin and a customized Artifacts roots.json
	// to verify --purge removes owned entries and preserves foreign/custom files.
	binDir := filepath.Join(w.h.Account.Home, ".local", "bin")
	foreign := filepath.Join(binDir, "other-tool")
	put(t, foreign, []byte("keep me"), 0755)
	cfgDir := filepath.Join(w.h.Account.Home, ".config", "agent-artifacts")
	mkdir(t, cfgDir, 0700)
	rootsFile := filepath.Join(cfgDir, "roots.json")
	put(t, rootsFile, []byte(`{"custom":true}`), 0600)

	purgeOpts, err := ParseOptions([]string{"remove", "--purge"})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.runOpts(purgeOpts); err != nil {
		t.Fatalf("remove --purge failed: %v", err)
	}
	for _, gone := range []string{
		w.h.Paths.Definition(Dashboard),
		w.h.Paths.Definition(Control),
		w.h.Paths.State,
		w.h.Paths.Runtime,
		filepath.Join(binDir, "aid"),
	} {
		if exists(gone) {
			t.Fatalf("expected %s to be purged, still exists", gone)
		}
	}
	if !exists(foreign) {
		t.Fatal("remove --purge deleted a foreign file in ~/.local/bin")
	}
	if !exists(rootsFile) {
		t.Fatal("remove --purge deleted a customized Artifacts roots.json profile")
	}
}

func TestSlice1PurgeRemovesDefaultProfileAndRejectsUnsafeOrUnrecognizedTargets(t *testing.T) {
	requireNativeReleaseDirectory(t)

	t.Run("removes unmodified AID-created artifacts.json and preserves unowned legacy roots.json", func(t *testing.T) {
		w := newWorld(t)
		installNative(t, w)
		primary := filepath.Join(w.h.Account.Home, ".config", "aid", "artifacts.json")
		if !exists(primary) {
			t.Fatal("expected native install to create artifacts.json")
		}
		// Pre-existing legacy profile without an ownership receipt must be preserved even if bytes match defaults.
		def, err := w.op.artifactDefaults()
		if err != nil {
			t.Fatal(err)
		}
		legacy := filepath.Join(w.h.Account.Home, ".config", "agent-artifacts", "roots.json")
		put(t, legacy, def, 0600)
		if err := w.runOpts(Options{Command: "remove", Purge: true}); err != nil {
			t.Fatalf("remove --purge failed: %v", err)
		}
		if exists(primary) {
			t.Fatal("expected unmodified AID-created artifacts.json to be purged")
		}
		if !exists(legacy) {
			t.Fatal("expected unowned legacy roots.json without receipt to be preserved")
		}
	})

	t.Run("preserves replaced artifacts.json even with identical default bytes", func(t *testing.T) {
		w := newWorld(t)
		installNative(t, w)
		primary := filepath.Join(w.h.Account.Home, ".config", "aid", "artifacts.json")
		raw := w.bytes(primary)
		if err := os.Remove(primary); err != nil {
			t.Fatal(err)
		}
		// New file with identical bytes has a distinct inode; purge must preserve it.
		put(t, primary, raw, 0600)
		if err := w.runOpts(Options{Command: "remove", Purge: true}); err != nil {
			t.Fatalf("remove --purge failed: %v", err)
		}
		if !exists(primary) {
			t.Fatal("expected replaced artifacts.json with different inode to be preserved")
		}
	})

	t.Run("preserves widened-mode artifacts.json and purges unmodified profile under symlinked .config", func(t *testing.T) {
		w := newWorld(t)
		installNative(t, w)
		primary := filepath.Join(w.h.Account.Home, ".config", "aid", "artifacts.json")
		if err := os.Chmod(primary, 0644); err != nil {
			t.Fatal(err)
		}
		if err := w.runOpts(Options{Command: "remove", Purge: true}); err != nil {
			t.Fatalf("remove --purge failed: %v", err)
		}
		if !exists(primary) {
			t.Fatal("expected widened-mode 0644 artifacts.json to be preserved")
		}

		w2 := newWorld(t)
		realCfg := filepath.Join(w2.base, "real-config")
		mkdir(t, realCfg, 0700)
		if err := os.Symlink(realCfg, filepath.Join(w2.h.Account.Home, ".config")); err != nil {
			t.Fatal(err)
		}
		installNative(t, w2)
		linkedPrimary := filepath.Join(realCfg, "aid", "artifacts.json")
		if !exists(linkedPrimary) {
			t.Fatal("expected install under symlinked .config to create artifacts.json")
		}
		if err := w2.runOpts(Options{Command: "remove", Purge: true}); err != nil {
			t.Fatalf("remove --purge with symlinked .config failed: %v", err)
		}
		if exists(linkedPrimary) {
			t.Fatal("expected unmodified AID-created artifacts.json under symlinked .config to be purged")
		}
	})

	t.Run("refuses symlinked state directory before removing LaunchAgents", func(t *testing.T) {
		w := newWorld(t)
		w.install()
		unrelated := filepath.Join(w.base, "unrelated-user-data")
		mkdir(t, unrelated, 0700)
		sentinel := filepath.Join(unrelated, "keep.txt")
		put(t, sentinel, []byte("precious"), 0600)
		if err := os.RemoveAll(w.h.Paths.State); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(unrelated, w.h.Paths.State); err != nil {
			t.Fatal(err)
		}
		if err := w.runOpts(Options{Command: "remove", Purge: true}); err == nil {
			t.Fatal("purge succeeded on symlinked state directory")
		}
		if !exists(sentinel) {
			t.Fatal("purge deleted unrelated target through symlink")
		}
		if !exists(w.h.Paths.Definition(Dashboard)) || !exists(w.h.Paths.Definition(Control)) {
			t.Fatal("purge removed LaunchAgents despite preflight failure")
		}
	})

	t.Run("refuses non-empty state directory without AID markers", func(t *testing.T) {
		w := newWorld(t)
		w.install()
		if err := os.RemoveAll(w.h.Paths.State); err != nil {
			t.Fatal(err)
		}
		mkdir(t, w.h.Paths.State, 0700)
		sentinel := filepath.Join(w.h.Paths.State, "notes.txt")
		put(t, sentinel, []byte("user data"), 0600)
		if err := w.runOpts(Options{Command: "remove", Purge: true}); err == nil {
			t.Fatal("purge succeeded on unrecognized state directory")
		}
		if !exists(sentinel) {
			t.Fatal("purge deleted unrecognized state directory")
		}
	})

	t.Run("refuses unrelated runtime directory before creating subdirs or lock and rejects symlink markers", func(t *testing.T) {
		w := newWorld(t)
		mkdir(t, w.h.Paths.Runtime, 0700)
		sentinel := filepath.Join(w.h.Paths.Runtime, "user-file.txt")
		put(t, sentinel, []byte("keep me"), 0600)
		// Even a symlink named "releases" must not count as a genuine AID marker.
		if err := os.Symlink(w.base, filepath.Join(w.h.Paths.Runtime, "releases")); err != nil {
			t.Fatal(err)
		}
		if err := w.runOpts(Options{Command: "remove", Purge: true}); err == nil {
			t.Fatal("purge succeeded on unrelated runtime directory")
		}
		if !exists(sentinel) {
			t.Fatal("purge deleted unrelated runtime directory")
		}
		if exists(filepath.Join(w.h.Paths.Runtime, "definitions")) || exists(filepath.Join(w.h.Paths.Runtime, "operation.lock")) {
			t.Fatal("purge created runtime subdirectories or lock before validating runtime ownership")
		}
	})

	t.Run("refuses runtime directory containing only a generic logs subdirectory", func(t *testing.T) {
		w := newWorld(t)
		mkdir(t, w.h.Paths.Runtime, 0700)
		mkdir(t, filepath.Join(w.h.Paths.Runtime, "logs"), 0700)
		sentinel := filepath.Join(w.h.Paths.Runtime, "logs", "other.log")
		put(t, sentinel, []byte("keep me"), 0600)
		if err := w.runOpts(Options{Command: "remove", Purge: true}); err == nil {
			t.Fatal("purge succeeded with only a generic logs subdirectory")
		}
		if !exists(sentinel) {
			t.Fatal("purge deleted unrelated logs directory")
		}
	})

	t.Run("refuses purge when unexpected supervisor is still running without a control definition", func(t *testing.T) {
		w := newWorld(t)
		w.install()
		if err := os.Remove(w.h.Paths.Definition(Control)); err != nil {
			t.Fatal(err)
		}
		if err := w.runOpts(Options{Command: "remove", Purge: true}); err == nil || !strings.Contains(err.Error(), "unexpected supervisor") {
			t.Fatalf("expected refusal when unexpected supervisor is running, got %v", err)
		}
		if !exists(w.h.Paths.State) || !exists(w.h.Paths.Runtime) {
			t.Fatal("purge deleted state or runtime while supervisor was still running")
		}
	})
}

func TestSlice1RepairInstallPreflightsAndRestoresOnFailure(t *testing.T) {
	requireNativeReleaseDirectory(t)

	t.Run("bad bundle fails preflight without removing surviving dashboard", func(t *testing.T) {
		w := newWorld(t)
		w.install()
		// Simulate partial install by removing control plist only.
		if err := os.Remove(w.h.Paths.Definition(Control)); err != nil {
			t.Fatal(err)
		}
		origDash := w.bytes(w.h.Paths.Definition(Dashboard))
		err := w.runOpts(Options{
			Command:     "install",
			Repair:      true,
			Bundle:      filepath.Join(w.base, "missing-bundle"),
			Path:        w.tools,
			PathSet:     true,
			Mode:        "none",
			NoTailscale: true,
		})
		if err == nil {
			t.Fatal("expected bad bundle repair to fail")
		}
		if string(w.bytes(w.h.Paths.Definition(Dashboard))) != string(origDash) {
			t.Fatal("surviving dashboard definition was disturbed despite preflight failure")
		}
	})

	t.Run("activation failure restores captured surviving dashboard definition", func(t *testing.T) {
		w := newWorld(t)
		w.install()
		if err := os.Remove(w.h.Paths.Definition(Control)); err != nil {
			t.Fatal(err)
		}
		origDash := w.bytes(w.h.Paths.Definition(Dashboard))
		w.h.Fault = func(point string) error {
			if point == "install-dashboard-sync" {
				return refusal("synthetic activation write failure")
			}
			return nil
		}
		err := w.runOpts(Options{
			Command:     "install",
			Repair:      true,
			Bundle:      w.bundle(revB),
			Path:        w.tools,
			PathSet:     true,
			Mode:        "none",
			NoTailscale: true,
		})
		if err == nil || !strings.Contains(err.Error(), "restored") {
			t.Fatalf("expected failure with surviving restoration message, got %v", err)
		}
		if string(w.bytes(w.h.Paths.Definition(Dashboard))) != string(origDash) {
			t.Fatal("surviving dashboard definition was not restored after activation failure")
		}
	})
}

func TestSlice1OperatorLinkMigratesCheckoutSymlink(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := newWorld(t)
	binDir := filepath.Join(w.h.Account.Home, ".local", "bin")
	mkdir(t, binDir, 0700)
	checkoutAid := filepath.Join(w.h.Root, "bin", "aid")
	link := filepath.Join(binDir, "aid")
	if err := os.Symlink(checkoutAid, link); err != nil {
		t.Fatal(err)
	}
	w.h.SourceRootVerified = true
	if err := w.op.ensureOperatorLink(); err != nil {
		t.Fatalf("ensureOperatorLink failed migrating checkout symlink: %v", err)
	}
	got, err := os.Readlink(link)
	want := filepath.Join(w.h.Paths.Runtime, "operator", "aid")
	if err != nil || got != want {
		t.Fatalf("expected link migrated to %q, got %q (err=%v)", want, got, err)
	}
}

func TestSlice1ResolveSourceGoIgnoresUnsafePathEntries(t *testing.T) {
	w := newWorld(t)
	unsafeDir := filepath.Join(w.base, "world-writable-go")
	put(t, filepath.Join(unsafeDir, "go"), []byte("#!/bin/sh\n"), 0755)
	if err := os.Chmod(unsafeDir, 0777); err != nil {
		t.Fatal(err)
	}
	delete(w.h.Environment, "AID_GO")
	w.h.Environment["PATH"] = unsafeDir
	got, err := w.op.resolveSourceGo()
	if err == nil && strings.HasPrefix(got, unsafeDir) {
		t.Fatalf("resolveSourceGo accepted go from world-writable directory: %s", got)
	}
	// Explicit AID_GO pointing at a world-writable directory must also be refused.
	w.h.Environment["AID_GO"] = filepath.Join(unsafeDir, "go")
	if _, err := w.op.resolveSourceGo(); err == nil {
		t.Fatal("resolveSourceGo accepted explicit AID_GO from world-writable directory")
	}
}
