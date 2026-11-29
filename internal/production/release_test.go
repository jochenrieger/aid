package production

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jochenrieger/aid/internal/buildinfo"
	"github.com/jochenrieger/aid/internal/toolavailability"
)

func TestOptionalCollectorNeverRunsUnbackedDeveloperFrontends(t *testing.T) {
	requireNativeReleaseDirectory(t)
	for _, native := range []bool{false, true} {
		for _, backing := range []string{"absent", "empty", "missing-git", "missing-python", "complete", "alias"} {
			t.Run(fmt.Sprintf("native=%t/%s", native, backing), func(t *testing.T) {
				w := newWorld(t)
				if native {
					installNative(t, w)
				} else {
					w.install()
				}
				s := w.spec(Dashboard)
				s.Env["PATH"] = "/usr/bin"
				w.h.Environment["DEVELOPER_DIR"] = "/unrelated-working-selection"
				if backing == "alias" {
					s.Env["PATH"] = "/aliases"
				}
				metadata := toolavailability.Metadata{
					Stat: func(path string) (fs.FileMode, error) {
						if native && strings.HasSuffix(path, "/python3") {
							t.Fatal("native optional collector consulted Python")
						}
						path = strings.Replace(path, "/aliases/", "/usr/bin/", 1)
						if path == "/usr/bin/python3" || path == "/usr/bin/git" {
							return 0755, nil
						}
						for _, name := range []string{"git", "python3"} {
							present := backing == "complete" || backing == "missing-git" && name == "python3" || backing == "missing-python" && name == "git"
							if path == "/Library/Developer/CommandLineTools/usr/bin/"+name && present {
								return 0755, nil
							}
						}
						if strings.HasPrefix(path, "/unrelated-working-selection/") {
							t.Fatal("operator caller's selection leaked into job proof")
						}
						return 0, fs.ErrNotExist
					},
					Lstat: func(path string) (fs.FileMode, error) {
						if path == "/Library/Developer/CommandLineTools" && backing != "absent" {
							return fs.ModeDir | 0755, nil
						}
						return 0, fs.ErrNotExist
					},
					Readlink: func(path string) (string, error) {
						if backing == "alias" && path == "/aliases" {
							return "/usr/bin", nil
						}
						return "", fs.ErrNotExist
					},
				}
				w.calls = nil
				w.out.Reset()
				w.op.optionalCollectorWithMetadata(context.Background(), s, metadata)
				helped := false
				for _, call := range w.calls {
					if call != "collector help" {
						t.Fatal("availability ran an unexpected command", call)
					}
					helped = true
				}
				expected := backing == "complete" || native && backing == "missing-python"
				if helped != expected || strings.Contains(w.out.String(), "Artifacts scanning unavailable") == expected {
					t.Fatal("wrong optional preflight result", w.calls, w.out.String())
				}
				if !w.loaded[Dashboard] || !w.loaded[Control] {
					t.Fatal("optional availability disturbed running core jobs")
				}
			})
		}
	}
}

func TestSelectedUpdateRefusesUnsupportedOldReleaseBeforeEitherJob(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := setupWorld(t, "bundled")
	if err := w.apply(7); err != nil {
		t.Fatal(err)
	}
	old := newWorld(t)
	bundle := old.bundle(revB)
	// This target really describes an older, v2-only native payload. The
	// injected metadata runner answers for that revision accordingly.
	run := w.h.Run
	w.h.Run = func(ctx context.Context, c Command) Result {
		if len(c.Args) == 1 && c.Args[0] == "capabilities" {
			result := run(ctx, c)
			var caps Capabilities
			if strictJSON([]byte(result.Stdout), &caps) == nil && caps.Revision != nil && *caps.Revision == revB[:12] {
				caps.DefinitionVersions = []int{1, 2}
				caps.CatalogueModes = []string{"none", "external"}
				raw, _ := json.Marshal(caps)
				return Result{Stdout: string(raw) + "\n"}
			}
			return result
		}
		return run(ctx, c)
	}
	w.calls = nil
	if err := w.runOpts(Options{Command: "update", Bundle: bundle}); err == nil || w.launched() {
		t.Fatal("unsupported update dropped selector or changed a job", err)
	}
}

func TestBundleVerificationRejectsBeforeExecutionAndActivation(t *testing.T) {
	for _, scenario := range []string{"checksum", "size", "unlisted", "unlisted directory", "nonregular", "symlink", "duplicate", "missing modified", "modified", "architecture", "native architecture", "missing file", "manifest traversal", "mode", "setuid", "owner"} {
		t.Run(scenario, func(t *testing.T) {
			w := newWorld(t)
			bundle := w.bundle(revA)
			manifest := filepath.Join(bundle, "manifest.json")
			data := w.bytes(manifest)
			var m Manifest
			if e := json.Unmarshal(data, &m); e != nil {
				t.Fatal(e)
			}
			switch scenario {
			case "checksum":
				p := filepath.Join(bundle, "bin", "aid")
				b := w.bytes(p)
				b[len(b)-1] = '0'
				put(t, p, b, 0755)
			case "size":
				m.Files[0].Size++
			case "unlisted":
				put(t, filepath.Join(bundle, "extra"), []byte("extra"), 0600)
			case "unlisted directory":
				mkdir(t, filepath.Join(bundle, "extra"), 0755)
			case "nonregular":
				p := filepath.Join(bundle, "bin", "aid")
				if err := os.Remove(p); err != nil {
					t.Fatal(err)
				}
				mkdir(t, p, 0755)
			case "symlink":
				p := filepath.Join(bundle, "tools", "agent-artifacts", "report.html")
				os.Remove(p)
				if e := os.Symlink(filepath.Join(bundle, "bin", "aid"), p); e != nil {
					t.Fatal(e)
				}
			case "duplicate":
				data = bytes.Replace(data, []byte(`"modified":false`), []byte(`"modified":true,"modified":false`), 1)
			case "missing modified":
				data = bytes.Replace(data, []byte(`"modified":false,`), nil, 1)
			case "modified":
				m.Modified = true
			case "architecture":
				m.Platform.Arch = "amd64"
			case "native architecture":
				p := filepath.Join(bundle, "bin", "aid")
				b := w.bytes(p)
				b[4] = 7
				put(t, p, b, 0755) // Update hash so executable validation, not checksum, must refuse.
				sum := sha(b)
				m.Files[0].SHA256 = sum
			case "missing file":
				os.Remove(filepath.Join(bundle, "bin", "aid"))
			case "manifest traversal":
				m.Files[0].Path = "../outside"
			case "mode":
				os.Chmod(filepath.Join(bundle, "bin", "aid"), 0775)
			case "setuid":
				os.Chmod(filepath.Join(bundle, "bin", "aid"), 0755|os.ModeSetuid)
			case "owner":
				w.h.Account.UID++
			}
			if scenario != "duplicate" && scenario != "missing modified" {
				data, _ = json.Marshal(m)
			}
			if err := os.WriteFile(manifest, data, 0644); err != nil {
				t.Fatal(err)
			}
			// Mutations above may use the private fixture writer. Restore only
			// directory modes so each case reaches its intended failing proof.
			for _, dir := range []string{".", "bin", "tools", "tools/agent-artifacts"} {
				if err := os.Chmod(filepath.Join(bundle, dir), 0755); err != nil {
					t.Fatal(err)
				}
			}
			if _, e := w.op.verifyBundle(context.Background(), bundle); e == nil {
				t.Fatal("bundle accepted")
			}
			for _, c := range w.calls {
				if strings.HasPrefix(c, "version") || strings.HasPrefix(c, "launchctl") {
					t.Fatal("executed binary before input verification", c)
				}
			}
		})
	}
}
func TestStableOperatorReplacementFailureKeepsCurrentAndReportsSyncUncertainty(t *testing.T) {
	requireNativeReleaseDirectory(t)
	for _, point := range []string{"operator-previous-copy", "operator-previous-sync", "operator-rename", "operator-sync"} {
		t.Run(point, func(t *testing.T) {
			w := newWorld(t)
			w.install()
			current := filepath.Join(w.h.Paths.Runtime, "operator", "aid")
			original := w.bytes(current)
			w.faults[point] = 1
			e := w.update(Dashboard)
			if e == nil {
				t.Fatal("fault accepted")
			}
			got := w.bytes(current)
			if point == "operator-sync" {
				if bytes.Equal(original, got) || !strings.Contains(e.Error(), "durability is uncertain") {
					t.Fatal("post-rename uncertainty hidden", e)
				}
			} else if !bytes.Equal(original, got) {
				t.Fatal("sole current moved before successful replacement")
			}
			if w.spec(Dashboard).Revision() != revB[:12] {
				t.Fatal("entry failure lied about activation")
			}
		})
	}
}
func TestReleaseRenameAndCorruptRollbackAreRefused(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := newWorld(t)
	w.install()
	old := w.bytes(w.h.Paths.Definition(Dashboard))
	w.calls = nil
	w.faults["release-rename"] = 1
	if e := w.update(Dashboard); e == nil || w.launched() || !bytes.Equal(old, w.bytes(w.h.Paths.Definition(Dashboard))) {
		t.Fatal("rename failure activated")
	}
	w.time = w.time.Add(2e9)
	if e := w.runOpts(Options{Command: "update", Job: Dashboard, Bundle: filepath.Join(w.base, "bundle-"+revB[:12])}); e != nil {
		t.Fatal(e)
	}
	previous, _, e := w.op.readDefinition(Dashboard, w.h.Paths.Previous(Dashboard))
	if e != nil {
		t.Fatal(e)
	}
	p := previous.Binary(Dashboard)
	b := w.bytes(p)
	b[len(b)-1] = '0'
	put(t, p, b, 0700)
	w.calls = nil
	if e := w.runOpts(Options{Command: "rollback", Job: Dashboard}); e == nil || w.launched() {
		t.Fatal("corrupt rollback target was executed or activated", e)
	}
}

func sha(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }

func TestPrepareReleaseAllowsBenignHomeAndRuntimeACLs(t *testing.T) {
	nativeExportAvailable(t)
	for _, source := range []bool{false, true} {
		for _, runtimeACL := range []bool{false, true} {
			t.Run(fmt.Sprintf("source=%v/runtimeACL=%v", source, runtimeACL), func(t *testing.T) {
				w := newWorld(t)
				if source {
					sourceFixture(t, w)
				}
				input := w.bundle(revA)
				addFixtureACL(t, w.h.Account.Home, "everyone deny delete")
				before := fixtureACLEntries(t, w.h.Account.Home)
				if err := w.op.runtimeDirectory(true); err != nil {
					t.Fatal(err)
				}
				if runtimeACL {
					addFixtureACL(t, w.h.Paths.Runtime, "everyone deny delete")
					t.Cleanup(func() {
						_ = os.Chmod(w.h.Paths.Runtime, 0700)
					})
				}
				runtimeBefore := fixtureACLEntries(t, w.h.Paths.Runtime)
				release, _, err := w.op.prepareRelease(context.Background(), Options{Source: source, Bundle: input})
				if err != nil {
					t.Fatal("benign macOS ACL blocked release preparation:", err)
				}
				if _, err := w.op.verifyReleaseMode(context.Background(), release, false, true); err != nil {
					t.Fatal(err)
				}
				if before != fixtureACLEntries(t, w.h.Account.Home) || runtimeBefore != fixtureACLEntries(t, w.h.Paths.Runtime) || w.launched() || exists(w.h.Paths.Definition(Dashboard)) || exists(w.h.Paths.Definition(Control)) {
					t.Fatal("preparation changed existing ACLs or activated a job")
				}
			})
		}
	}
}

func TestSourceRejectsInconsistentCompiler(t *testing.T) {
	nativeExportAvailable(t)
	w := newWorld(t)
	sourceFixture(t, w)
	run := w.h.Run
	w.h.Run = func(ctx context.Context, cmd Command) Result {
		r := run(ctx, cmd)
		if cmd.Binary == filepath.Join(w.h.Root, "scripts/go.sh") && cmd.Args[len(cmd.Args)-1] == "./cmd/agent-artifacts" {
			data := sourceFixtureBinary(t, revA, "go1.26.13")
			if _, err := cmd.ExtraFiles[0].WriteAt(data, 0); err != nil {
				t.Fatal(err)
			}
		}
		return r
	}
	output := filepath.Join(w.base, "output")
	if err := w.op.Prepare(context.Background(), output); err == nil || !strings.Contains(err.Error(), "disagree on the Go compiler version") || exists(output) {
		t.Fatal("mixed compiler release", err)
	}
}

func TestSourceUsesPinnedWrapperAndImmutableCatalogueProvenance(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := newWorld(t)
	sourceFixture(t, w)
	for _, name := range collectorFiles {
		put(t, filepath.Join(w.h.Root, "tools", "agent-artifacts", name), []byte("synthetic source collector"), 0700)
	}
	opts := Options{Command: "install", Source: true, Path: w.tools, PathSet: true, Mode: "none", NoTailscale: true}
	if err := w.runOpts(opts); err != nil {
		t.Fatal(err)
	}
	release := w.spec(Dashboard).Release
	var m Manifest
	if err := json.Unmarshal(w.bytes(filepath.Join(release, "manifest.json")), &m); err != nil || m.Go != "go1.26.12" || m.Provenance.CatalogueEngine != buildinfo.ReadCatalogue().Engine() || m.Provenance.SchemaValidator != validatorPin || m.Revision != revA {
		t.Fatal("source provenance", err, m)
	}
	if _, err := w.op.verifyReleaseMode(context.Background(), release, false, true); err != nil {
		t.Fatal("source/bundle proof differs", err)
	}
	builds := 0
	for _, call := range w.calls {
		if strings.HasPrefix(call, "build ") {
			builds++
		}
	}
	if builds != 4 {
		t.Fatal("source did not build all four native binaries", builds)
	}
	// Releases prepared by older operators recorded the preparer's compiler.
	m.Go = "go1.27.1"
	historical, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(release, "manifest.json"), historical, 0600)
	if err := w.op.verifyInstalledRelease(t.Context(), w.spec(Dashboard)); err != nil {
		t.Fatal("historical source release refused", err)
	}
	w.sourceHead = revB
	w.time = w.time.Add(2e9)
	if err := w.runOpts(Options{Command: "update", Job: Dashboard, Source: true}); err != nil {
		t.Fatal(err)
	}
	if w.spec(Dashboard).Revision() != revB[:12] {
		t.Fatal("source update not activated")
	}
}
func TestSourceCleanCheckoutAndBuildLabelsAreRequired(t *testing.T) {
	for _, scenario := range []string{"dirty", "modified binary", "build failure", "source changed"} {
		t.Run(scenario, func(t *testing.T) {
			w := newWorld(t)
			sourceFixture(t, w)
			for _, name := range collectorFiles {
				put(t, filepath.Join(w.h.Root, "tools", "agent-artifacts", name), []byte("synthetic source collector"), 0700)
			}
			run := w.h.Run
			heads := 0
			w.h.Run = func(ctx context.Context, c Command) Result {
				if c.Binary == "/usr/bin/git" {
					key := strings.Join(c.Args, " ")
					if scenario == "dirty" && key == "status --porcelain" {
						return Result{Stdout: " M source.go"}
					}
					if scenario == "source changed" && key == "rev-parse HEAD" {
						heads++
						if heads > 2 {
							return Result{Stdout: revB}
						}
					}
				}
				if scenario == "modified binary" && c.Args[0] == "version" {
					return Result{Stdout: "0.1.0 · " + revA[:12] + " (modified)"}
				}
				if scenario == "build failure" && strings.HasSuffix(c.Binary, "scripts/go.sh") {
					return Result{Code: 1, Stderr: privateSentinel}
				}
				return run(ctx, c)
			}
			if err := w.runOpts(Options{Command: "install", Source: true, Path: w.tools, PathSet: true, Mode: "none"}); err == nil || w.launched() {
				t.Fatal("source refusal activated", err)
			}
		})
	}
	t.Run("non-main clean branch or tag is accepted", func(t *testing.T) {
		requireNativeReleaseDirectory(t)
		w := newWorld(t)
		sourceFixture(t, w)
		run := w.h.Run
		w.h.Run = func(ctx context.Context, c Command) Result {
			if c.Binary == "/usr/bin/git" && strings.Join(c.Args, " ") == "symbolic-ref --quiet HEAD" {
				return Result{Stdout: "refs/heads/release-tag"}
			}
			return run(ctx, c)
		}
		if err := w.runOpts(Options{Command: "install", Source: true, Path: w.tools, PathSet: true, Mode: "none", NoTailscale: true}); err != nil {
			t.Fatal("clean non-main source checkout rejected:", err)
		}
	})
}

func TestOperatorLinkAndPruningNeverTargetAnEphemeralRelease(t *testing.T) {
	requireNativeReleaseDirectory(t)
	for _, scenario := range []string{"absent", "foreign link", "regular file", "symlinked ancestor"} {
		t.Run(scenario, func(t *testing.T) {
			w := newWorld(t)
			directory := filepath.Join(w.h.Account.Home, ".local", "bin")
			mkdir(t, directory, 0700)
			link := filepath.Join(directory, "aid")
			switch scenario {
			case "foreign link":
				if err := os.Symlink("/synthetic/foreign", link); err != nil {
					t.Fatal(err)
				}
			case "regular file":
				put(t, link, []byte("unrelated"), 0700)
			case "symlinked ancestor":
				os.Remove(directory)
				if err := os.Symlink(w.tools, directory); err != nil {
					t.Fatal(err)
				}
			}
			err := w.runOpts(Options{Command: "install", Bundle: w.bundle(revA), Path: w.tools, PathSet: true, Mode: "none", NoTailscale: true})
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "regular file" {
				if string(w.bytes(link)) != "unrelated" {
					t.Fatal("foreign file replaced")
				}
				return
			}
			target, err := os.Readlink(link)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "foreign link" {
				if target != "/synthetic/foreign" {
					t.Fatal("foreign link replaced")
				}
				return
			}
			if target != filepath.Join(w.h.Paths.Runtime, "operator", "aid") {
				t.Fatal("link names prunable release", target)
			}
			if err = w.update(Dashboard); err != nil {
				t.Fatal(err)
			}
			if err = w.runOpts(Options{Command: "remove"}); err != nil {
				t.Fatal(err)
			}
			if _, err = os.Stat(link); err != nil {
				t.Fatal("stable operator link broken by removal", err)
			}
		})
	}
}

func TestAlreadyCurrentSourceUpdateDoesNotBuildOrPublish(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := newWorld(t)
	w.install()
	w.calls = nil
	if err := w.runOpts(Options{Command: "update", Source: true}); err == nil || !strings.Contains(err.Error(), "already at") {
		t.Fatal(err)
	}
	for _, call := range w.calls {
		if strings.HasPrefix(call, "build ") || strings.HasPrefix(call, "launchctl ") {
			t.Fatal("already-current update mutated runtime", call)
		}
	}
	entries, err := os.ReadDir(w.h.Paths.Releases())
	if err != nil || len(entries) != 1 {
		t.Fatal("published redundant release", err)
	}
}

func TestSourceValidatorProvenanceMatchesBuiltModuleEvidence(t *testing.T) {
	requireNativeReleaseDirectory(t)
	for _, version := range []string{validatorVersion, "v6.0.2", "replaced"} {
		t.Run(version, func(t *testing.T) {
			w := newWorld(t)
			sourceFixture(t, w)
			for _, name := range collectorFiles {
				put(t, filepath.Join(w.h.Root, "tools", "agent-artifacts", name), []byte("synthetic source collector"), 0700)
			}
			w.h.BuildModules = func(string) (map[string]string, error) {
				return map[string]string{validatorModule: version}, nil
			}
			err := w.runOpts(Options{Command: "install", Source: true, Path: w.tools, PathSet: true, Mode: "none", NoTailscale: true})
			if version != validatorVersion {
				if err == nil || w.launched() {
					t.Fatal("unreviewed validator pin activated", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var manifest Manifest
			if json.Unmarshal(w.bytes(filepath.Join(w.spec(Dashboard).Release, "manifest.json")), &manifest) != nil || manifest.Provenance.SchemaValidator != validatorPin {
				t.Fatal("built validator pin not recorded")
			}
		})
	}
	w := newWorld(t)
	bundle := w.bundle(revA)
	path := filepath.Join(bundle, "manifest.json")
	var manifest Manifest
	if json.Unmarshal(w.bytes(path), &manifest) != nil {
		t.Fatal("fixture manifest")
	}
	manifest.Provenance.SchemaValidator = sourceSchemaProvenance
	data, _ := json.Marshal(manifest)
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := w.op.verifyBundle(context.Background(), bundle); err == nil {
		t.Fatal("source validator marker accepted as prebuilt provenance")
	}
}

func TestWrongSourceProjectIsRefusedBeforeBuild(t *testing.T) {
	w := newWorld(t)
	put(t, filepath.Join(w.h.Root, "go.mod"), []byte("module example.local/another-project\n\ngo 1.27.1\n"), 0600)
	if err := w.runOpts(Options{Command: "install", Source: true, Path: w.tools, PathSet: true, Mode: "none"}); err == nil {
		t.Fatal("wrong source project accepted")
	}
	for _, call := range w.calls {
		if strings.HasPrefix(call, "build ") {
			t.Fatal("built another project")
		}
	}
}
