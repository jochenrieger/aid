package production

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"
)

func nativeBundle(t *testing.T, w *world, revision string) string {
	t.Helper()
	root := w.bundle(revision)
	var m Manifest
	if err := json.Unmarshal(w.bytes(filepath.Join(root, "manifest.json")), &m); err != nil {
		t.Fatal(err)
	}
	m.Files = slices.DeleteFunc(m.Files, func(f ManifestFile) bool { return strings.HasPrefix(f.Path, "tools/") })
	if err := os.RemoveAll(filepath.Join(root, "tools")); err != nil {
		t.Fatal(err)
	}
	// Distinguish Artifacts module evidence from core binaries in the injected
	// metadata adapter, including after the bytes have been privately copied.
	data := nativeFixtureBinary(revision)
	data = append(append(data[:len(data)-40], []byte("standalone-artifacts")...), []byte(revision)...)
	put(t, filepath.Join(root, "bin/agent-artifacts"), data, 0755)
	m.Files = append(m.Files, ManifestFile{"bin/agent-artifacts", sha(data), int64(len(data)), "0755"})
	writeManifest(t, root, m)
	return root
}

func writeManifest(t *testing.T, root string, m Manifest) {
	t.Helper()
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(root, "manifest.json"), data, 0644)
	for _, name := range []string{".", "bin"} {
		if err := os.Chmod(filepath.Join(root, name), 0755); err != nil {
			t.Fatal(err)
		}
	}
}

func artifactEntryPath(w *world) string {
	return filepath.Join(w.h.Paths.Runtime, "entries/agent-artifacts")
}

func TestArtifactsNativeLayoutMetadataAndHeaderOrdering(t *testing.T) {
	nativeExportAvailable(t)
	for _, scenario := range []string{"valid", "empty modules", "nil modules", "module error", "fourth header", "fourth hash", "fourth mode", "fourth version", "mixed", "extra directory", "missing", "duplicate"} {
		t.Run(scenario, func(t *testing.T) {
			w := newWorld(t)
			bundle := nativeBundle(t, w, revA)
			var m Manifest
			json.Unmarshal(w.bytes(filepath.Join(bundle, "manifest.json")), &m)
			switch scenario {
			case "fourth header":
				data := w.bytes(filepath.Join(bundle, "bin/agent-artifacts"))
				data[4] = 7
				put(t, filepath.Join(bundle, "bin/agent-artifacts"), data, 0755)
				m.Files[3].SHA256 = sha(data)
			case "fourth hash":
				m.Files[3].SHA256 = strings.Repeat("0", 64)
			case "fourth mode":
				os.Chmod(filepath.Join(bundle, "bin/agent-artifacts"), 0644)
			case "mixed":
				put(t, filepath.Join(bundle, "tools/agent-artifacts/report.html"), []byte("extra"), 0644)
			case "extra directory":
				mkdir(t, filepath.Join(bundle, "tools"), 0755)
			case "missing":
				os.Remove(filepath.Join(bundle, "bin/agent-artifacts"))
			case "duplicate":
				m.Files[0] = m.Files[3]
			}
			writeManifest(t, bundle, m)
			modules := w.h.BuildModules
			w.h.BuildModules = func(name string) (map[string]string, error) {
				file, err := os.Open(name)
				if err != nil {
					t.Fatal(err)
				}
				defer file.Close()
				info, err := file.Stat()
				if err != nil {
					t.Fatal(err)
				}
				data := make([]byte, info.Size())
				if _, err := file.ReadAt(data, 0); err != nil {
					t.Fatal(err)
				}
				if bytes.Contains(data, []byte("standalone-artifacts")) {
					if scenario == "nil modules" {
						return nil, nil
					}
					if scenario == "module error" {
						return nil, errors.New("unavailable")
					}
					return map[string]string{}, nil
				}
				return modules(name)
			}
			probes := 0
			run := w.h.Run
			w.h.Run = func(ctx context.Context, c Command) Result {
				probes++
				if c.Directory == nil || c.Executable == nil || !slices.Equal(c.Env, []string{}) {
					t.Fatal("untrusted probe lost its private anchor/environment")
				}
				if filepath.Base(c.Binary) == "agent-artifacts" {
					if !slices.Equal(c.Args, []string{"version"}) {
						t.Fatal("standalone CLI was asked for core metadata", c.Args)
					}
					if scenario == "fourth version" {
						return Result{Stdout: "0.1.0 · " + revB[:12]}
					}
				}
				return run(ctx, c)
			}
			_, err := w.op.verifyBundle(t.Context(), bundle)
			valid := scenario == "valid" || scenario == "empty modules"
			if (err == nil) != valid {
				t.Fatal("native metadata result", err)
			}
			if slices.Contains([]string{"fourth header", "fourth hash", "fourth mode", "mixed", "extra directory", "missing", "duplicate"}, scenario) && probes != 0 {
				t.Fatal("binary executed before whole payload/header validation")
			}
		})
	}
}

func TestArtifactsLegacyNativeLifecycleAndNoDataMigration(t *testing.T) {
	nativeExportAvailable(t)
	w := newWorld(t)
	w.install()
	if exists(artifactEntryPath(w)) || exists(filepath.Join(w.h.Account.Home, ".config")) {
		t.Fatal("legacy install performed native migration")
	}
	// These opaque bytes must never be parsed, changed or required for migration.
	private := map[string][]byte{}
	for _, name := range []string{"inventory.json", "decisions.json", "decisions.previous.json", "report.html"} {
		file := filepath.Join(w.h.Account.Home, ".local/share/agent-artifacts", name)
		private[file] = []byte(privateSentinel + name)
		put(t, file, private[file], 0600)
	}
	bundle := nativeBundle(t, w, revB)
	w.time = w.time.Add(time.Second)
	if err := w.runOpts(Options{Command: "update", Job: Dashboard, Bundle: bundle}); err != nil {
		t.Fatal(err)
	}
	entry := w.bytes(artifactEntryPath(w))
	profile := filepath.Join(w.h.Account.Home, ".config/aid/artifacts.json")
	profileBytes := w.bytes(profile)
	if !bytes.Equal(entry, w.bytes(filepath.Join(bundle, "bin/agent-artifacts"))) {
		t.Fatal("entry did not copy verified native payload")
	}
	w.time = w.time.Add(time.Second)
	if err := w.runOpts(Options{Command: "update", Job: Control, Bundle: bundle}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(entry, w.bytes(artifactEntryPath(w))) || exists(artifactEntryPath(w)+".previous") {
		t.Fatal("control-only update advanced entry")
	}
	if err := os.RemoveAll(w.h.Root); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(bundle); err != nil {
		t.Fatal(err)
	}
	if err := w.runOpts(Options{Command: "rollback", Job: Dashboard}); err != nil {
		t.Fatal(err)
	}
	if w.spec(Dashboard).Revision() != revA[:12] || !exists(filepath.Join(w.spec(Dashboard).Release, "tools/agent-artifacts/agent_artifacts.py")) {
		t.Fatal("legacy dashboard lost its own immutable collector")
	}
	if err := w.runOpts(Options{Command: "remove"}); err != nil {
		t.Fatal(err)
	}
	for _, j := range jobs {
		os.Remove(w.h.Paths.Previous(j))
	}
	if err := w.op.prune(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(entry, w.bytes(artifactEntryPath(w))) || !bytes.Equal(profileBytes, w.bytes(profile)) {
		t.Fatal("rollback/prune/remove changed retained CLI or profile")
	}
	for file, data := range private {
		if !bytes.Equal(data, w.bytes(file)) {
			t.Fatal("migration changed saved scan data")
		}
	}
}

func installNative(t *testing.T, w *world) {
	t.Helper()
	if err := w.runOpts(Options{Command: "install", Bundle: nativeBundle(t, w, revA), Path: w.tools, PathSet: true, Mode: "none", NoTailscale: true}); err != nil {
		t.Fatal(err)
	}
}

func TestArtifactsEntryFailureOrderingAndSameRevisionRepair(t *testing.T) {
	nativeExportAvailable(t)
	points := []string{"artifacts-current-write", "artifacts-current-file-sync", "artifacts-previous-write", "artifacts-previous-file-sync", "artifacts-previous-copy", "artifacts-previous-sync", "artifacts-rename", "artifacts-sync", "artifacts-link-agent-artifacts", "artifacts-link-sync", "artifacts-profile-create"}
	for _, point := range points {
		t.Run(point, func(t *testing.T) {
			w := newWorld(t)
			installNative(t, w)
			current := artifactEntryPath(w)
			original := w.bytes(current)
			if strings.HasPrefix(point, "artifacts-link") {
				os.Remove(filepath.Join(w.h.Account.Home, ".local/bin/agent-artifacts"))
			}
			if point == "artifacts-profile-create" {
				os.Remove(filepath.Join(w.h.Account.Home, ".config/aid/artifacts.json"))
			}
			bundle := nativeBundle(t, w, revB)
			w.time = w.time.Add(time.Second)
			w.faults[point] = 1
			err := w.runOpts(Options{Command: "update", Job: Dashboard, Bundle: bundle})
			if err == nil || !strings.Contains(err.Error(), "dashboard definition remains") || w.spec(Dashboard).Revision() != revB[:12] {
				t.Fatal("post-activation entry outcome hidden", err)
			}
			beforeRename := !slices.Contains([]string{"artifacts-sync", "artifacts-link-agent-artifacts", "artifacts-link-sync", "artifacts-profile-create"}, point)
			if bytes.Equal(w.bytes(current), original) != beforeRename {
				t.Fatal("current entry ordering violated", point)
			}
			if slices.Contains([]string{"artifacts-previous-sync", "artifacts-sync", "artifacts-link-sync"}, point) && !strings.Contains(err.Error(), "durability is uncertain") {
				t.Fatal("post-rename durability uncertainty hidden", err)
			}
			w.calls = nil
			if err := w.runOpts(Options{Command: "update", Job: Dashboard, Bundle: bundle}); err != nil && !strings.Contains(err.Error(), "already at") {
				t.Fatal("explicit retry failed", err)
			}
			if w.launched() || !bytes.Equal(w.bytes(current), w.bytes(filepath.Join(bundle, "bin/agent-artifacts"))) {
				t.Fatal("same-revision finalization restarted job or lost payload")
			}
			if !exists(filepath.Join(w.h.Account.Home, ".local/bin/agent-artifacts")) || !exists(filepath.Join(w.h.Account.Home, ".config/aid/artifacts.json")) {
				t.Fatal("safe retry did not finish migration")
			}
			for _, call := range w.calls {
				if strings.HasPrefix(call, "build ") {
					t.Fatal("same-revision finalization rebuilt source")
				}
			}
			if beforeRename && !bytes.Equal(original, w.bytes(current+".previous")) {
				t.Fatal("separately retained previous bytes lost")
			}
		})
	}
}

func TestArtifactsCurrentDashboardControlDueAndPartialSecondJob(t *testing.T) {
	nativeExportAvailable(t)
	for _, scenario := range []string{"current dashboard", "second job failure", "readiness"} {
		t.Run(scenario, func(t *testing.T) {
			w := newWorld(t)
			installNative(t, w)
			bundle := nativeBundle(t, w, revB)
			w.time = w.time.Add(time.Second)
			if scenario == "current dashboard" {
				if err := w.runOpts(Options{Command: "update", Job: Dashboard, Bundle: bundle}); err != nil {
					t.Fatal(err)
				}
				os.Remove(artifactEntryPath(w))
				w.time = w.time.Add(time.Second)
			} else if scenario == "second job failure" {
				w.failBoot = Control
			} else {
				w.failReady = Dashboard
			}
			w.calls = nil
			err := w.runOpts(Options{Command: "update", Bundle: bundle})
			if scenario == "current dashboard" {
				if err != nil || !bytes.Equal(w.bytes(artifactEntryPath(w)), w.bytes(filepath.Join(bundle, "bin/agent-artifacts"))) {
					t.Fatal("current dashboard did not finalize while control due", err)
				}
				for _, c := range w.calls {
					if strings.HasPrefix(c, "launchctl ") && strings.Contains(c, Dashboard.Label()) {
						t.Fatal("current dashboard restarted")
					}
				}
			} else if scenario == "second job failure" {
				if err == nil || !strings.Contains(err.Error(), "updated dashboard stays") || !bytes.Equal(w.bytes(artifactEntryPath(w)), w.bytes(filepath.Join(bundle, "bin/agent-artifacts"))) {
					t.Fatal("partial second-job outcome lost native CLI", err)
				}
			} else if err == nil || exists(artifactEntryPath(w)+".previous") || w.spec(Dashboard).Revision() != revA[:12] {
				t.Fatal("failed readiness changed entries", err)
			}
		})
	}
}

func TestArtifactsLinksUseOnlyExactCurrentOperationOwnership(t *testing.T) {
	nativeExportAvailable(t)
	for _, scenario := range []string{"absent", "stable", "owned source", "unknown checkout", "foreign", "regular", "symlink ancestor", "competing"} {
		t.Run(scenario, func(t *testing.T) {
			w := newWorld(t)
			directory := filepath.Join(w.h.Account.Home, ".local/bin")
			mkdir(t, directory, 0700)
			stable := artifactEntryPath(w)
			w.op.artifactSourceVerified = scenario == "owned source"
			for _, name := range []string{"agent-artifacts", "agent-artifacts-install"} {
				target := filepath.Join(w.h.Root, "tools/agent-artifacts", name)
				switch scenario {
				case "absent", "symlink ancestor", "competing":
					continue
				case "stable":
					target = stable
				case "foreign":
					target = "/missing/foreign/tools/agent-artifacts/" + name
				case "regular":
					put(t, filepath.Join(directory, name), []byte("foreign"), 0600)
					continue
				}
				if err := os.Symlink(target, filepath.Join(directory, name)); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "symlink ancestor" {
				os.Rename(filepath.Dir(directory), filepath.Dir(directory)+"-real")
				os.Symlink(filepath.Dir(directory)+"-real", filepath.Dir(directory))
			}
			if scenario == "competing" {
				w.h.Fault = func(point string) error {
					if point == "artifacts-link-agent-artifacts" {
						put(t, filepath.Join(directory, "agent-artifacts"), []byte("competing"), 0600)
					}
					return nil
				}
			}
			_, err := w.op.artifactLinks()
			if scenario == "competing" {
				if err == nil {
					t.Fatal("unsafe link mutation accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(directory, "agent-artifacts")
			got, _ := os.Readlink(link)
			if slices.Contains([]string{"absent", "stable", "owned source", "symlink ancestor"}, scenario) {
				if got != stable {
					t.Fatal("unstable native CLI link", got)
				}
				if scenario != "stable" && exists(filepath.Join(directory, "agent-artifacts-install")) {
					t.Fatal("owned installer link retained")
				}
			} else if !strings.Contains(w.out.String(), "foreign; left untouched") {
				t.Fatal("foreign/dangling entry not reported")
			}
		})
	}
}

func TestArtifactsProfilePreservesOriginalDefaultsAndExistingProblems(t *testing.T) {
	nativeExportAvailable(t)
	w := newWorld(t)
	caller := filepath.Join(w.base, "caller-temp")
	missing := filepath.Join(w.base, "missing-temp")
	if err := os.Symlink(missing, caller); err != nil {
		t.Fatal(err)
	}
	w.h.Environment["TMPDIR"] = caller + "/child"
	data, err := w.op.artifactDefaults()
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Schema string
		Roots  []struct {
			Path, Mode string
			MaxDepth   int `json:"max_depth"`
		}
		Limits map[string]int
	}
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	home := w.h.Account.Home
	// Empty home must not hardcode personal ~/dev or ~/.agent-runtime/runs paths.
	expected := []string{"/private/tmp", missing + "/child", home + "/.t3/userdata/browser-artifacts", home + "/.t3/userdata/attachments", home + "/.codex/generated_images", home + "/.codex/visualizations", home + "/.codex/.tmp", home + "/.claude/file-history"}
	if len(config.Roots) != len(expected) || config.Schema != "agent-artifacts.roots/v1" || config.Limits["max_files"] != 100000 || config.Limits["max_seconds"] != 90 {
		t.Fatalf("generalized limits/roots mismatch: got %+v", config)
	}
	for i, root := range config.Roots {
		mode, depth := "shallow", 0
		if i == 0 {
			mode, depth = "bundles", 4
		}
		if i >= 2 {
			mode, depth = "protected", 12
		}
		if root.Path != expected[i] || root.Mode != mode || root.MaxDepth != depth {
			t.Fatal("generalized root order/default changed", i, root)
		}
	}
	// Auto-detect conventional workspace folders and ~/.agent-runtime/runs when present.
	mkdir(t, filepath.Join(home, "code"), 0700)
	mkdir(t, filepath.Join(home, ".agent-runtime", "runs"), 0700)
	detectedData, err := w.op.artifactDefaults()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(detectedData, []byte(home+"/code")) || !bytes.Contains(detectedData, []byte(home+"/.agent-runtime/runs")) || bytes.Contains(detectedData, []byte(home+"/dev")) {
		t.Fatalf("expected ~/code and ~/.agent-runtime/runs auto-detection without ~/dev, got %s", detectedData)
	}
	if created, err := w.op.artifactProfile(); err != nil || !created {
		t.Fatal(created, err)
	}
	profile := filepath.Join(home, ".config/aid/artifacts.json")
	info, _ := os.Stat(profile)
	if info.Mode().Perm() != 0600 {
		t.Fatal("profile not private")
	}
	put(t, profile, []byte("opaque existing malformed profile"), 0666)
	if created, err := w.op.artifactProfile(); err != nil || created || string(w.bytes(profile)) != "opaque existing malformed profile" {
		t.Fatal("existing profile repaired/read", created, err)
	}
	// Pre-existing legacy profile must also be left untouched without creating a new primary file.
	os.Remove(profile)
	legacy := filepath.Join(home, ".config/agent-artifacts/roots.json")
	put(t, legacy, []byte("opaque legacy profile"), 0600)
	if created, err := w.op.artifactProfile(); err != nil || created || exists(profile) || string(w.bytes(legacy)) != "opaque legacy profile" {
		t.Fatal("legacy profile not preserved", created, err)
	}
	os.Remove(legacy)
	os.Symlink("/missing/profile", profile)
	if created, err := w.op.artifactProfile(); err != nil || created {
		t.Fatal("existing symlink profile changed", err)
	}
	delete(w.h.Environment, "TMPDIR")
	data, err = w.op.artifactDefaults()
	if err != nil || bytes.Contains(data, []byte(missing)) {
		t.Fatal("unset caller TMPDIR added a root", err)
	}
	// Relative TMPDIR must resolve links before processing .., rather than
	// letting filepath.Join clean the caller's unresolved path first.
	if err := os.Symlink(filepath.Join(w.base, "other", "deep"), filepath.Join(w.h.Root, "temp-link")); err != nil {
		t.Fatal(err)
	}
	w.h.Environment["TMPDIR"] = "temp-link/../sibling"
	data, err = w.op.artifactDefaults()
	if err != nil || !bytes.Contains(data, []byte(filepath.Join(w.base, "other", "sibling"))) {
		t.Fatal("relative caller TMPDIR resolution changed", err)
	}
}

func TestArtifactsUnsafeRetainedEntriesAndCompetingReplacement(t *testing.T) {
	nativeExportAvailable(t)
	for _, scenario := range []string{"current symlink", "previous foreign", "previous unsafe mode", "competing current"} {
		t.Run(scenario, func(t *testing.T) {
			w := newWorld(t)
			installNative(t, w)
			current := artifactEntryPath(w)
			switch scenario {
			case "current symlink":
				os.Remove(current)
				os.Symlink("/missing/foreign", current)
			case "previous foreign":
				put(t, current+".previous", []byte("foreign executable"), 0700)
			case "previous unsafe mode":
				put(t, current+".previous", w.bytes(current), 0777)
			case "competing current":
				w.h.Fault = func(point string) error {
					if point == "artifacts-rename" {
						os.Remove(current)
						put(t, current, []byte("competing"), 0700)
					}
					return nil
				}
			}
			bundle := nativeBundle(t, w, revB)
			w.time = w.time.Add(time.Second)
			if err := w.runOpts(Options{Command: "update", Job: Dashboard, Bundle: bundle}); err == nil {
				t.Fatal("foreign/unsafe entry replaced")
			}
			if scenario == "competing current" && string(w.bytes(current)) != "competing" {
				t.Fatal("competing current overwritten")
			}
		})
	}
}

func TestArtifactsCompleteNoopStoppedAndRepairRequiresFullRevisionAndReadiness(t *testing.T) {
	nativeExportAvailable(t)
	w := newWorld(t)
	installNative(t, w)
	bundle := filepath.Join(w.base, "bundle-"+revA[:12])
	w.health = nil
	w.calls = nil
	if err := w.runOpts(Options{Command: "update", Job: Dashboard, Bundle: bundle}); err == nil || !strings.Contains(err.Error(), "already at") || w.launched() {
		t.Fatal("complete stopped installation lost ordinary no-op", err)
	}
	current := artifactEntryPath(w)
	old := w.bytes(current)
	os.Remove(current)
	if err := w.runOpts(Options{Command: "update", Job: Dashboard, Bundle: bundle}); err == nil || !strings.Contains(err.Error(), "readiness") || exists(current) || w.launched() {
		t.Fatal("repair without fresh readiness", err)
	}
	modified := false
	w.health = &Health{Revision: revA[:12], Modified: &modified}
	var manifest Manifest
	if err := json.Unmarshal(w.bytes(filepath.Join(bundle, "manifest.json")), &manifest); err != nil {
		t.Fatal(err)
	}
	manifest.Revision = revA[:12] + strings.Repeat("f", 28)
	writeManifest(t, bundle, manifest)
	if err := w.runOpts(Options{Command: "update", Job: Dashboard, Bundle: bundle}); err == nil || exists(current) || w.launched() {
		t.Fatal("short revision collision authorized finalization", err)
	}
	manifest.Revision = revA
	writeManifest(t, bundle, manifest)
	if err := w.runOpts(Options{Command: "update", Job: Dashboard, Bundle: bundle}); err != nil || !bytes.Equal(old, w.bytes(current)) || w.launched() {
		t.Fatal("explicit current repair failed", err)
	}
}

func TestArtifactsSourceOwnershipDoesNotPersistIntoBundleOperation(t *testing.T) {
	nativeExportAvailable(t)
	w := newWorld(t)
	sourceFixture(t, w)
	canonicalRoot := w.h.Root
	callerDirectory := filepath.Join(canonicalRoot, "subdirectory")
	mkdir(t, callerDirectory, 0700)
	w.h.Root = callerDirectory
	w.h.Environment["TMPDIR"] = "relative-caller-temp"
	run := w.h.Run
	w.h.Run = func(ctx context.Context, c Command) Result {
		if c.Binary == "/usr/bin/git" && slices.Equal(c.Args, []string{"rev-parse", "--show-toplevel"}) {
			return Result{Stdout: canonicalRoot}
		}
		return run(ctx, c)
	}
	directory := filepath.Join(w.h.Account.Home, ".local/bin")
	mkdir(t, directory, 0700)
	for _, name := range []string{"agent-artifacts", "agent-artifacts-install"} {
		if err := os.Symlink(filepath.Join(canonicalRoot, "tools/agent-artifacts", name), filepath.Join(directory, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.runOpts(Options{Command: "install", Source: true, Path: w.tools, PathSet: true, Mode: "none", NoTailscale: true}); err != nil {
		t.Fatal(err)
	}
	if target, err := os.Readlink(filepath.Join(directory, "agent-artifacts")); err != nil || target != artifactEntryPath(w) || exists(filepath.Join(directory, "agent-artifacts-install")) {
		t.Fatal("explicit source migration failed", err)
	}
	profile := w.bytes(filepath.Join(w.h.Account.Home, ".config/aid/artifacts.json"))
	if !bytes.Contains(profile, []byte(filepath.Join(callerDirectory, "relative-caller-temp"))) {
		t.Fatal("source-root verification changed original caller TMPDIR resolution")
	}
	// Even this same Host's old source proof gives a later bundle no ownership.
	os.Remove(filepath.Join(directory, "agent-artifacts"))
	legacy := filepath.Join(w.h.Root, "tools/agent-artifacts/agent-artifacts")
	os.Symlink(legacy, filepath.Join(directory, "agent-artifacts"))
	w.time = w.time.Add(time.Second)
	if err := w.runOpts(Options{Command: "update", Job: Dashboard, Bundle: nativeBundle(t, w, revB)}); err != nil {
		t.Fatal(err)
	}
	if target, err := os.Readlink(filepath.Join(directory, "agent-artifacts")); err != nil || target != legacy {
		t.Fatal("bundle reused prior source authority", err)
	}
}

func TestArtifactsStagedReplacementAndCancellationKeepCurrent(t *testing.T) {
	nativeExportAvailable(t)
	for _, scenario := range []string{"replacement", "checksum", "cancel"} {
		t.Run(scenario, func(t *testing.T) {
			w := newWorld(t)
			installNative(t, w)
			old := w.bytes(artifactEntryPath(w))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var foreign string
			w.h.Fault = func(point string) error {
				if point != "artifacts-rename" {
					return nil
				}
				if scenario == "cancel" {
					cancel()
					return nil
				}
				directory := filepath.Dir(artifactEntryPath(w))
				entries, err := os.ReadDir(directory)
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range entries {
					if !strings.HasPrefix(entry.Name(), ".aid-artifacts-") {
						continue
					}
					foreign = filepath.Join(directory, entry.Name())
					if scenario == "replacement" {
						os.Remove(foreign)
						put(t, foreign, []byte("competing stage"), 0700)
					} else {
						data := w.bytes(foreign)
						data[0] ^= 1
						if err := os.WriteFile(foreign, data, 0700); err != nil {
							t.Fatal(err)
						}
					}
				}
				return nil
			}
			if _, err := w.op.promoteArtifacts(ctx, nativeFixtureBinary(revB)); err == nil || !bytes.Equal(old, w.bytes(artifactEntryPath(w))) {
				t.Fatal("unsafe staged payload replaced sole current", err)
			}
			if scenario == "replacement" && string(w.bytes(foreign)) != "competing stage" {
				t.Fatal("unknown competing stage removed")
			}
		})
	}
}

func TestArtifactsReadOnlyRestartAndControlNeverFinalizeMissingEntry(t *testing.T) {
	nativeExportAvailable(t)
	for _, operation := range []string{"status", "restart", "control"} {
		t.Run(operation, func(t *testing.T) {
			w := newWorld(t)
			installNative(t, w)
			profile := filepath.Join(w.h.Account.Home, ".config/aid/artifacts.json")
			link := filepath.Join(w.h.Account.Home, ".local/bin/agent-artifacts")
			for _, name := range []string{profile, link, artifactEntryPath(w)} {
				if err := os.Remove(name); err != nil {
					t.Fatal(err)
				}
			}
			opts := Options{Command: operation, Job: Dashboard}
			if operation == "control" {
				opts = Options{Command: "update", Job: Control, Bundle: nativeBundle(t, w, revB)}
				w.time = w.time.Add(time.Second)
			}
			if err := w.runOpts(opts); err != nil {
				t.Fatal(err)
			}
			if exists(profile) || exists(link) || exists(artifactEntryPath(w)) {
				t.Fatal("unrelated operation finalized Artifacts")
			}
		})
	}
}

func TestArtifactsNativePreviousSurvivesRollbackPruneAndRemove(t *testing.T) {
	nativeExportAvailable(t)
	w := newWorld(t)
	installNative(t, w)
	current := artifactEntryPath(w)
	old := w.bytes(current)
	w.time = w.time.Add(time.Second)
	bundle := nativeBundle(t, w, revB)
	if err := w.runOpts(Options{Command: "update", Job: Dashboard, Bundle: bundle}); err != nil {
		t.Fatal(err)
	}
	latest := w.bytes(current)
	check := func() {
		t.Helper()
		if !bytes.Equal(latest, w.bytes(current)) || !bytes.Equal(old, w.bytes(current+".previous")) {
			t.Fatal("retained native current/previous bytes changed")
		}
	}
	check()
	if err := w.runOpts(Options{Command: "rollback", Job: Dashboard}); err != nil {
		t.Fatal(err)
	}
	check()
	if err := w.runOpts(Options{Command: "remove"}); err != nil {
		t.Fatal(err)
	}
	for _, j := range jobs {
		if exists(w.h.Paths.Previous(j)) {
			if err := os.Remove(w.h.Paths.Previous(j)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.op.prune(); err != nil {
		t.Fatal(err)
	}
	check()
}

func TestArtifactsProfileRefusesUnsafeParentsAndPreservesConcurrentFile(t *testing.T) {
	nativeExportAvailable(t)
	for _, scenario := range []string{"linked ancestor", "writable parent", "competing profile"} {
		t.Run(scenario, func(t *testing.T) {
			w := newWorld(t)
			config := filepath.Join(w.h.Account.Home, ".config")
			profile := filepath.Join(config, "aid/artifacts.json")
			if scenario == "linked ancestor" {
				os.Symlink(w.h.Root, config)
			}
			if scenario == "writable parent" {
				mkdir(t, config, 0777)
			}
			if scenario == "competing profile" {
				w.h.Fault = func(point string) error {
					if point == "artifacts-profile-create" {
						put(t, profile, []byte("concurrent profile"), 0644)
					}
					return nil
				}
			}
			created, err := w.op.artifactProfile()
			switch scenario {
			case "competing profile":
				if err != nil || created || string(w.bytes(profile)) != "concurrent profile" {
					t.Fatal("concurrent profile overwritten", err)
				}
			case "linked ancestor":
				if err != nil || !created || !exists(profile) {
					t.Fatal("benign symlinked config ancestor rejected", err, created)
				}
			default:
				if err == nil || created || exists(profile) {
					t.Fatal("unsafe profile parent written", err)
				}
			}
		})
	}
}

func TestArtifactsStandaloneEmptyDependencyMetadataIsValid(t *testing.T) {
	modules, err := buildModulesFrom(&debug.BuildInfo{GoVersion: "go1.27.1", Main: debug.Module{Path: "github.com/jochenrieger/aid"}})
	if err != nil || modules == nil || len(modules) != 0 {
		t.Fatal(modules, err)
	}
}

func artifactMetadataCommands(name string) []string {
	if name == "agent-artifacts" {
		return []string{"version"}
	}
	return []string{"version", "provenance", "capabilities"}
}

func artifactPayloadDirectories(m Manifest) []string {
	if m.nativeArtifacts() {
		return []string{".", "bin"}
	}
	return []string{".", "bin", "tools", "tools/agent-artifacts"}
}

// Authored old-format private state, with no scan and no candidate access.
// The explicit clean-main payload lifecycle calls this after downloads/source,
// jobs, release payloads and definitions are gone. It exercises the actual CLI,
// not the injected launchd/metadata adapter or just its version command.
func artifactOldStateReplay(t *testing.T, w *world, binary string) {
	t.Helper()
	config := filepath.Join(w.base, "old-roots.json")
	state := filepath.Join(w.base, "old-artifacts-state")
	mkdir(t, state, 0700)
	root := filepath.Join(w.base, "never-scanned-candidate")
	raw, err := json.Marshal(map[string]any{"schema": "agent-artifacts.roots/v1", "roots": []any{map[string]any{"path": root, "mode": "shallow", "max_depth": 0}}, "limits": map[string]int{"max_files": 100000, "max_seconds": 90}})
	if err != nil {
		t.Fatal(err)
	}
	put(t, config, raw, 0600)
	const id = "old-format-synthetic-id"
	const inventory = `{"schema":"agent-artifacts.inventory/v1","scan":{},"totals":{},"bundles":[{"id":"old-format-synthetic-id","path":"/synthetic/old/bundle","kind":"directory","metadata_digest":"old-member-digest","review_state":"new","files":1,"bytes":2,"types":{"sql":1},"git":{"tracked":0,"ignored":0,"untracked":0,"not_repo":1,"unknown":0},"complete":true,"protected":false,"protection_reasons":[],"members":[{"path":"/synthetic/old/bundle/a.sql","relative_path":"a.sql","type":"sql","dev":9007199254740993,"ino":4,"size":2,"mtime_ns":1720000000000000001}]}]}`
	put(t, filepath.Join(state, "inventory.json"), []byte(inventory), 0600)
	put(t, filepath.Join(state, "decisions.json"), []byte(`{"schema":"agent-artifacts.decisions/v1","records":{"old-format-synthetic-id":{"path":"/synthetic/old/bundle","digest":"old-member-digest","stale":false,"assessment":null,"decision":{"choice":"defer","reason":"old explicit review","date":"2026-10-15T12:00:00Z","digest":"old-member-digest"}}}}`), 0600)
	for _, args := range [][]string{
		{"list"}, {"list", "--all", "--json"}, {"show", id, "--json"}, {"report"},
		{"assess", id, "--purpose", "Synthetic output", "--value", "Unknown", "--recreation", "unique-or-unknown", "--basis", "Explicit judgment", "--evidence-kind", "user-judgment", "--source", "synthetic fixture"},
		{"decide", id, "--choice", "cleanup-candidate", "--reason", "Explicit authored review"},
	} {
		commandArgs := append([]string{"--config", config, "--state-dir", state}, args...)
		r := runCommand(t.Context(), Command{Binary: binary, Args: commandArgs, Env: []string{"PATH=/nonexistent", "HOME=" + w.h.Account.Home}, Dir: w.base})
		if !success(r) || r.Stderr != "" {
			t.Fatal("retained native CLI failed old-state command", args[0], r.Code, r.Stderr, r.Err)
		}
		if len(args) == 1 && args[0] == "list" {
			if r.Stdout != "" {
				t.Fatal("default list included an already decided record")
			}
			continue
		}
		if r.Stdout == "" {
			t.Fatal("old-state command returned no result", args[0])
		}
		if args[0] == "list" || args[0] == "show" {
			type savedDecision struct {
				Choice, Reason, Date, Digest string
			}
			type savedBundle struct {
				ID             string `json:"id"`
				ReviewState    string `json:"review_state"`
				Decision       savedDecision
				RetainedRecord struct{ Decision savedDecision } `json:"retained_record"`
			}
			var bundle savedBundle
			if args[0] == "list" {
				var bundles []savedBundle
				if err := json.Unmarshal([]byte(r.Stdout), &bundles); err != nil || len(bundles) != 1 {
					t.Fatal("all-record list lost the old bundle", err)
				}
				bundle = bundles[0]
			} else if err := json.Unmarshal([]byte(r.Stdout), &bundle); err != nil {
				t.Fatal("show returned invalid old bundle", err)
			}
			want := savedDecision{"defer", "old explicit review", "2026-10-15T12:00:00Z", "old-member-digest"}
			if bundle.ID != id || bundle.ReviewState != "decided" || bundle.Decision != want || (args[0] == "show" && bundle.RetainedRecord.Decision != want) {
				t.Fatal("old bundle or decision was not preserved", args[0], bundle)
			}
			if !strings.Contains(r.Stdout, "9007199254740993") || !strings.Contains(r.Stdout, "1720000000000000001") {
				t.Fatal("old exact metadata integers were lost", args[0])
			}
		}
		if args[0] == "decide" && !strings.Contains(r.Stdout, `"cleanup_authorized": false`) {
			t.Fatal("decision changed cleanup authority")
		}
	}
	if !exists(filepath.Join(state, "report.html")) || !exists(filepath.Join(state, "decisions.previous.json")) || exists(root) {
		t.Fatal("old-state replay did not retain report/previous decisions or touched candidate root")
	}
}
