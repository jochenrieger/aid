package production

import (
	"bytes"
	"context"
	"debug/macho"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/buildinfo"
)

// Only repository-owned immutable source data is copied. All account, runtime,
// state, process and compiler behavior remains synthetic and locally injected.
func sourceFixture(t *testing.T, w *world) {
	t.Helper()
	for _, name := range []string{"go.mod", "go.sum"} {
		b, err := os.ReadFile(filepath.Join("../..", name))
		if err != nil {
			t.Fatal(err)
		}
		put(t, filepath.Join(w.h.Root, name), b, 0600)
	}
	for _, name := range collectorFiles {
		put(t, filepath.Join(w.h.Root, "tools/agent-artifacts", name), []byte("synthetic optional collector"), 0700)
	}
}

func nativeExportAvailable(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("native exclusive publication requires macOS")
	}
	d, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	// A missing source gives ENOENT on a supported boundary, never a fallback.
	if err := exclusiveRename(d, "missing", "output"); err != nil && strings.Contains(err.Error(), "unsupported") {
		t.Skip("native exclusive publication requires cgo")
	}
}

func TestPrepareV3CapabilitiesAndLegacyNativeBundlesRemainUsable(t *testing.T) {
	nativeExportAvailable(t)
	w := newWorld(t)
	w.selectedCapabilities = true
	sourceFixture(t, w)
	output := filepath.Join(w.base, "selected-export")
	if err := w.op.Prepare(t.Context(), output); err != nil {
		t.Fatal(err)
	}
	m, err := w.op.verifyBundle(t.Context(), output)
	if err != nil || !slices.Equal(m.Capabilities.DefinitionVersions, []int{1, 2, 3}) || !slices.Equal(m.Capabilities.CatalogueModes, []string{"none", "external", "bundled"}) {
		t.Fatal("v3 native payload/manifest disagreed", err, m.Capabilities)
	}
	if err := w.runOpts(Options{Command: "install", Bundle: output, Path: w.tools, PathSet: true, Mode: "none"}); err != nil {
		t.Fatal(err)
	}
	if w.spec(Dashboard).Version != 2 {
		t.Fatal("legacy install silently selected v3")
	}
	legacy := newWorld(t)
	if _, err := legacy.op.verifyBundle(t.Context(), legacy.bundle(revA)); err != nil {
		t.Fatal("previous valid native bundle accidentally broken", err)
	}
}

func TestPayloadCapabilitiesAcceptV3AndRejectUnknownDuplicatePromises(t *testing.T) {
	r := revA[:12]
	for _, versions := range [][]int{{1, 2}, {1, 2, 3}, {1, 2, 3, 4}, {1, 2, 3, 5}, {1, 3, 3}, {4}} {
		c := Capabilities{"aid.capabilities/1", "dashboard", &r, versions, []string{"none", "external", "bundled"}, true, true}
		raw, _ := json.Marshal(c)
		_, err := parsePayloadCapabilities(Result{Stdout: string(raw) + "\n"}, "dashboard", r)
		valid := slices.Equal(versions, []int{1, 2}) || slices.Equal(versions, []int{1, 2, 3}) || slices.Equal(versions, []int{1, 2, 3, 4})
		if (err == nil) != valid {
			t.Fatal(versions, err)
		}
	}
}

// A bounded acquisition unit: the dependency can return a different, static
// authored directory. It performs no scheduling mutation or reviewer overlay.
func TestReleaseDirectoryAcquisitionRetainsValidatedIdentity(t *testing.T) {
	nativeExportAvailable(t)
	w := newWorld(t)
	parent := filepath.Join(w.base, "acquisition-parent")
	other := filepath.Join(w.base, "other-empty-directory")
	mkdir(t, parent, 0700)
	mkdir(t, other, 0700)
	for _, result := range []string{"matching", "different", "error"} {
		t.Run(result, func(t *testing.T) {
			called := false
			acquire := func(root *os.Root, name string) (*os.Root, error) {
				if name == filepath.Base(parent) {
					called = true
					if result == "different" {
						return os.OpenRoot(other)
					}
					if result == "error" {
						return nil, fmt.Errorf("authored acquisition error")
					}
				}
				return acquireReleaseRoot(root, name)
			}
			d, err := openReleaseDirectoryWith(parent, func(d *releaseDirectoryAnchor) bool { return exportDirectorySafe(d, w.h.Account.UID) }, acquire)
			if !called {
				t.Fatal("initial acquisition seam was not reached")
			}
			if result != "matching" {
				if err == nil {
					d.close()
					t.Fatal("different or failed acquisition was admitted")
				}
				for _, name := range []string{parent, other} {
					entries, e := os.ReadDir(name)
					if e != nil || len(entries) != 0 {
						t.Fatal("refused acquisition created entries", e)
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer d.close()
			actual, e := d.file.Stat()
			named, e2 := os.Stat(parent)
			if e != nil || e2 != nil || !os.SameFile(d.identity, actual) || !os.SameFile(actual, named) {
				t.Fatal("returned identity is not the held validated object")
			}
			child, e := createStageDirectory(d.root, "child")
			if e != nil {
				t.Fatal(e)
			}
			defer child.close()
			if child.removeEmpty() != nil {
				t.Fatal("normal held-parent creation/cleanup failed")
			}
		})
	}
}

func TestPrepareIsReproducibleAndDoesNotEnterRuntime(t *testing.T) {
	nativeExportAvailable(t)
	w := newWorld(t)
	sourceFixture(t, w)
	var manifests [][]byte
	for i := 0; i < 2; i++ {
		output := filepath.Join(w.base, fmt.Sprintf("export-%d", i))
		if err := w.op.Prepare(context.Background(), output); err != nil {
			t.Fatal(err)
		}
		m, err := w.op.verifyBundle(context.Background(), output)
		if err != nil {
			t.Fatal(err)
		}
		if m.BuiltAt != "2026-10-15T12:00:00Z" || m.Platform.Arch != "arm64" || slices.Contains(m.Capabilities.CatalogueModes, "bundled") {
			t.Fatal(m)
		}
		manifests = append(manifests, w.bytes(filepath.Join(output, "manifest.json")))
		w.time = w.time.Add(24 * time.Hour)
	}
	if !bytes.Equal(manifests[0], manifests[1]) {
		t.Fatal("stage path or clock changed manifest")
	}
	if exists(w.h.Paths.Runtime) || exists(w.h.Paths.Agents) || w.launched() {
		t.Fatal("prepare touched runtime or launchd")
	}
	if !bytes.Equal(w.bytes(filepath.Join(w.h.Paths.State, "auth.token")), []byte(privateSentinel)) {
		t.Fatal("prepare changed state")
	}
	builds := 0
	for _, c := range w.calls {
		if strings.HasPrefix(c, "build ") {
			builds++
		}
	}
	if builds != 8 {
		t.Fatal("expected two four-binary builds", builds)
	}
}

func TestPrepareOutputRefusalsRunNoBuild(t *testing.T) {
	for _, scenario := range []string{"relative", "unclean", "checkout", "runtime", "state", "case variant of state", "agents", "existing empty", "existing file", "symlink", "parent writable", "ancestor writable", "missing parent", "unsupported host", "unsupported arch", "root account", "wrong layout"} {
		t.Run(scenario, func(t *testing.T) {
			w := newWorld(t)
			output := filepath.Join(w.base, "export")
			switch scenario {
			case "relative":
				output = "relative"
			case "unclean":
				output = w.base + "/a/../export"
			case "checkout":
				output = filepath.Join(w.h.Root, "export")
			case "runtime":
				output = filepath.Join(w.h.Paths.Runtime, "export")
			case "state":
				output = filepath.Join(w.h.Paths.State, "export")
			case "case variant of state":
				output = filepath.Join(strings.ToUpper(w.h.Paths.State), "export")
			case "agents":
				output = filepath.Join(w.h.Paths.Agents, "export")
			case "existing empty":
				mkdir(t, output, 0755)
			case "existing file":
				put(t, output, []byte("preserve"), 0644)
			case "symlink":
				if err := os.Symlink(w.tools, output); err != nil {
					t.Fatal(err)
				}
			case "parent writable":
				if err := os.Chmod(w.base, 0777); err != nil {
					t.Fatal(err)
				}
			case "ancestor writable":
				mkdir(t, filepath.Join(w.base, "exports"), 0700)
				output = filepath.Join(w.base, "exports", "output")
				if err := os.Chmod(w.base, 0777); err != nil {
					t.Fatal(err)
				}
			case "missing parent":
				output = filepath.Join(w.base, "absent", "export")
			case "unsupported host":
				w.h.Platform = "linux"
			case "unsupported arch":
				w.h.Arch = "riscv64"
			case "root account":
				w.h.Account.UID = 0
			case "wrong layout":
				w.h.Paths.Runtime = filepath.Join(w.base, "wrong")
			}
			if err := w.op.Prepare(context.Background(), output); err == nil {
				t.Fatal("unsafe output accepted")
			}
			for _, c := range w.calls {
				if strings.HasPrefix(c, "build ") {
					t.Fatal("refusal built source")
				}
			}
			if scenario == "existing empty" {
				entries, err := os.ReadDir(output)
				if err != nil || len(entries) != 0 {
					t.Fatal("existing empty destination changed")
				}
			}
		})
	}
}

func TestPrepareAtomicExportFaultsAndCompetingDestination(t *testing.T) {
	nativeExportAvailable(t)
	for _, scenario := range []string{"source-manifest-rename", "source-manifest-sync", "export-convert", "export-file-sync", "export-directory-sync", "export-rename", "export-sync", "competing empty", "competing nonempty", "build failure", "parent replaced", "cancelled"} {
		t.Run(scenario, func(t *testing.T) {
			w := newWorld(t)
			sourceFixture(t, w)
			parent := filepath.Join(w.base, "exports")
			mkdir(t, parent, 0700)
			output := filepath.Join(parent, "prepared")
			if strings.HasPrefix(scenario, "export-") || strings.HasPrefix(scenario, "source-manifest-") {
				w.faults[scenario] = 1
			}
			fault := w.h.Fault
			var competing os.FileInfo
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			w.h.Fault = func(point string) error {
				if point == "export-rename" {
					entries, err := os.ReadDir(parent)
					if err != nil {
						t.Fatal(err)
					}
					for _, entry := range entries {
						if strings.HasPrefix(entry.Name(), ".aid-release-") {
							info, err := os.Stat(filepath.Join(parent, entry.Name()))
							if err != nil || info.Mode().Perm() != 0700 {
								t.Fatal("export conversion exposed private stage")
							}
							payload, err := os.Stat(filepath.Join(parent, entry.Name(), "bundle"))
							if err != nil || payload.Mode().Perm() != 0755 {
								t.Fatal("payload lacks explicit export mode")
							}
						}
					}
					if scenario == "cancelled" {
						cancel()
					}
					if strings.HasPrefix(scenario, "competing") {
						mkdir(t, output, 0755)
						competing, _ = os.Lstat(output)
						if scenario == "competing nonempty" {
							put(t, filepath.Join(output, "keep"), []byte("preserve"), 0600)
						}
					}
					if scenario == "parent replaced" {
						if err := os.Rename(parent, parent+"-old"); err != nil {
							t.Fatal(err)
						}
						mkdir(t, parent, 0700)
					}
				}
				return fault(point)
			}
			if scenario == "build failure" {
				run := w.h.Run
				w.h.Run = func(ctx context.Context, c Command) Result {
					if strings.HasSuffix(c.Binary, "/scripts/go.sh") {
						return Result{Code: 1, Stderr: privateSentinel}
					}
					return run(ctx, c)
				}
			}
			err := w.op.Prepare(ctx, output)
			if err == nil || strings.Contains(err.Error(), privateSentinel) {
				t.Fatal("failure missing or raw output leaked", err)
			}
			published := scenario == "export-sync"
			if published {
				if _, err := w.op.verifyBundle(context.Background(), output); err != nil {
					t.Fatal("sync uncertainty did not leave a complete bundle", err)
				}
			}
			if competing != nil {
				now, err := os.Lstat(output)
				if err != nil || !os.SameFile(competing, now) {
					t.Fatal("competing destination replaced")
				}
			} else if exists(output) != published {
				t.Fatal("partial output appeared", scenario)
			}
			for _, dir := range []string{parent, parent + "-old"} {
				if !exists(dir) {
					continue
				}
				entries, _ := os.ReadDir(dir)
				for _, entry := range entries {
					if strings.HasPrefix(entry.Name(), ".aid-release-") {
						t.Fatal("private stage leaked")
					}
				}
			}
		})
	}
}

func exportWrapper(t *testing.T, parent string) string {
	t.Helper()
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".aid-release-") {
			return filepath.Join(parent, entry.Name())
		}
	}
	t.Fatal("private export wrapper was not created")
	return ""
}

func TestPrepareEarlyObservedDirectoryDriftRefusesAndRetainsForeignEntries(t *testing.T) {
	nativeExportAvailable(t)
	for _, phase := range []string{"temp-dir", "compiler", "source-manifest-rename", "export-convert", "export-file-sync", "export-directory-sync", "module-read", "export-rename"} {
		for _, target := range []string{"parent", "wrapper", "payload", "bin"} {
			for _, replacement := range []string{"symlink", "directory", "move-only"} {
				t.Run(phase+"/"+target+"/"+replacement, func(t *testing.T) {
					w := newWorld(t)
					sourceFixture(t, w)
					parent := filepath.Join(w.base, "export-parent")
					mkdir(t, parent, 0700)
					output := filepath.Join(parent, "prepared")
					foreign := filepath.Join(w.h.Paths.State, "foreign")
					mkdir(t, foreign, 0700)
					// A populated replacement mirrors the expected payload layout so
					// accidental compiler/copy/chmod writes cannot hide behind ENOENT.
					for _, dir := range []string{"bundle/bin", "bundle/tools/agent-artifacts", "bin", "tools/agent-artifacts"} {
						mkdir(t, filepath.Join(foreign, dir), 0700)
					}
					for _, name := range []string{"keep", "aid", "manifest.json", "bin/aid", "bundle/bin/aid", "tools/agent-artifacts/report.html", "bundle/tools/agent-artifacts/report.html"} {
						put(t, filepath.Join(foreign, name), []byte(privateSentinel), 0600)
					}
					before := map[string]os.FileInfo{}
					if err := filepath.WalkDir(foreign, func(p string, d fs.DirEntry, e error) error {
						if e != nil {
							return e
						}
						info, e := os.Lstat(p)
						if e != nil {
							return e
						}
						before[p] = info
						return nil
					}); err != nil {
						t.Fatal(err)
					}
					var victim, moved string
					mutated := false
					mutate := func() {
						if mutated {
							return
						}
						mutated = true
						wrapper := exportWrapper(t, parent)
						switch target {
						case "parent":
							victim = parent
						case "wrapper":
							victim = wrapper
						case "payload":
							victim = filepath.Join(wrapper, "bundle")
						case "bin":
							victim = filepath.Join(wrapper, "bundle/bin")
						case "artifacts":
							victim = filepath.Join(wrapper, "bundle/tools/agent-artifacts")
						}
						moved = victim + "-moved"
						if err := os.Rename(victim, moved); err != nil {
							t.Fatal(err)
						}
						switch replacement {
						case "symlink":
							if err := os.Symlink(foreign, victim); err != nil {
								t.Fatal(err)
							}
						case "directory":
							if err := os.Rename(foreign, victim); err != nil {
								t.Fatal(err)
							}
						}
					}
					fault := w.h.Fault
					w.h.Fault = func(point string) error {
						if point == phase {
							mutate()
						}
						return fault(point)
					}
					temp := w.h.ProtectedTempBase
					w.h.ProtectedTempBase = func(ctx context.Context) (string, error) {
						if phase == "temp-dir" {
							mutate()
						}
						return temp(ctx)
					}
					run := w.h.Run
					builds := 0
					w.h.Run = func(ctx context.Context, c Command) Result {
						if slices.Contains([]string{"version", "provenance", "capabilities"}, c.Args[0]) && (c.Directory == nil || c.Executable == nil) {
							t.Fatal("stage probe lost its held directory/executable")
						}
						if strings.HasSuffix(c.Binary, "scripts/go.sh") {
							builds++
							if c.Args[5] != "/dev/fd/3" || len(c.ExtraFiles) != 1 {
								t.Fatal("compiler output reverted to a mutable path")
							}
							if phase == "compiler" {
								mutate()
							}
						}
						return run(ctx, c)
					}
					modules := w.h.BuildModules
					w.h.BuildModules = func(p string) (map[string]string, error) {
						if !strings.HasPrefix(p, "/dev/fd/") {
							t.Fatal("stage module evidence used a mutable binary pathname")
						}
						if phase == "module-read" {
							mutate()
						}
						return modules(p)
					}
					err := w.op.Prepare(context.Background(), output)
					if !mutated {
						t.Fatal("replacement boundary was not reached")
					}
					if err == nil || strings.Contains(w.out.String(), "Prepared native") {
						t.Fatal("changed identity produced a stale success", err, w.out.String())
					}
					if phase == "temp-dir" && builds != 0 || phase == "compiler" && builds != 1 {
						t.Fatal("observed drift did not stop subsequent compilation", builds)
					}
					where := foreign
					if replacement == "directory" {
						where = victim
					}
					for original, info := range before {
						name, e := filepath.Rel(foreign, original)
						if e != nil {
							t.Fatal(e)
						}
						p := filepath.Join(where, name)
						now, e := os.Lstat(p)
						if e != nil || !os.SameFile(info, now) || info.Mode() != now.Mode() {
							t.Fatal("foreign identity or mode changed", phase, target, replacement, name, e)
						}
						if !info.IsDir() {
							b, e := os.ReadFile(p)
							if e != nil || string(b) != privateSentinel {
								t.Fatal("foreign bytes changed", name, e)
							}
						}
					}
					if e := filepath.WalkDir(where, func(p string, d fs.DirEntry, e error) error {
						if e != nil {
							return e
						}
						n, e := filepath.Rel(where, p)
						if e != nil {
							return e
						}
						if _, ok := before[filepath.Join(foreign, n)]; !ok {
							t.Fatalf("unexpected write in foreign tree: %s", n)
						}
						return nil
					}); e != nil {
						t.Fatal(e)
					}
					if replacement != "move-only" {
						if _, e := os.Lstat(victim); e != nil {
							t.Fatal("replacement was deleted", e)
						}
					}
					if _, e := os.Lstat(filepath.Join(moved, "keep")); e == nil {
						t.Fatal("foreign replacement entered the owned stage")
					}
				})
			}
		}
	}
}

func TestPrepareObservedPrivateReplacementRefusesAndRetainsEntries(t *testing.T) {
	nativeExportAvailable(t)
	for _, target := range []string{"wrapper", "payload"} {
		t.Run(target, func(t *testing.T) {
			w := newWorld(t)
			sourceFixture(t, w)
			parent := filepath.Join(w.base, "exports")
			mkdir(t, parent, 0700)
			output := filepath.Join(parent, "out")
			var victim string
			fault := w.h.Fault
			w.h.Fault = func(point string) error {
				if point == "export-rename" {
					victim = exportWrapper(t, parent)
					if target == "payload" {
						victim = filepath.Join(victim, "bundle")
					}
					if err := os.Rename(victim, victim+"-moved"); err != nil {
						t.Fatal(err)
					}
					put(t, filepath.Join(victim, "foreign-file"), []byte(privateSentinel), 0600)
				}
				return fault(point)
			}
			if err := w.op.Prepare(context.Background(), output); err == nil {
				t.Fatal("replacement accepted")
			}
			if exists(output) {
				t.Fatal("unverified replacement was published")
			}
			b, e := os.ReadFile(filepath.Join(victim, "foreign-file"))
			if e != nil || string(b) != privateSentinel {
				t.Fatal("cleanup deleted replacement contents", e)
			}
			if strings.Contains(w.out.String(), "Prepared native") {
				t.Fatal("failed cleanup logged success")
			}
		})
	}
}

func TestPrepareUnsafeInitialScratchTopologyRefusedBeforeCompiler(t *testing.T) {
	nativeExportAvailable(t)
	w := newWorld(t)
	sourceFixture(t, w)
	alias := filepath.Join(w.base, "temporary-alias")
	if err := os.Symlink(w.h.Paths.State, alias); err != nil {
		t.Fatal(err)
	}
	w.h.ProtectedTempBase = func(context.Context) (string, error) { return alias, nil }
	if err := w.op.Prepare(context.Background(), filepath.Join(w.base, "out")); err == nil {
		t.Fatal("protected daily state was accepted as compiler scratch")
	}
	for _, c := range w.calls {
		if strings.HasPrefix(c, "build ") {
			t.Fatal("compiler ran with a daily-state temporary directory")
		}
	}
	if !bytes.Equal(w.bytes(filepath.Join(w.h.Paths.State, "auth.token")), []byte(privateSentinel)) {
		t.Fatal("compiler temporary validation changed daily state")
	}
}

func commandEnvironment(c Command, key string) string {
	for _, entry := range c.Env {
		if value, ok := strings.CutPrefix(entry, key+"="); ok {
			return value
		}
	}
	return ""
}

// These are real native metadata fixtures, with injected module evidence and
// synthetic Git/account state. They are not clean-main AID release acceptance.
func metadataFixtureProgram(t *testing.T) []byte {
	t.Helper()
	proof, err := json.Marshal(buildinfo.ReadCatalogue())
	if err != nil {
		t.Fatal(err)
	}
	return []byte(fmt.Sprintf(`package main
import("fmt";"os";"path/filepath")
func main(){if len(os.Args)!=2{os.Exit(9)};switch os.Args[1]{
case "version":fmt.Println("1.0.0 · aaaaaaaaaaaa")
case "provenance":fmt.Println(%q)
case "capabilities":fmt.Printf("{\"schema\":\"aid.capabilities/1\",\"binary\":%%q,\"revision\":\"aaaaaaaaaaaa\",\"definitionVersions\":[1,2],\"catalogueModes\":[\"none\",\"external\"],\"optionalTailscale\":true}\n",filepath.Base(os.Args[0]))
default:os.Exit(8)}}`, string(proof)))
}

func nativeMetadataFixture(t *testing.T) []byte {
	t.Helper()
	nativeExportAvailable(t)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(base, "main.go")
	put(t, source, metadataFixtureProgram(t), 0600)
	output := filepath.Join(base, "metadata-fixture")
	r := runCommand(context.Background(), Command{Binary: filepath.Join(runtime.GOROOT(), "bin/go"), Args: []string{"build", "-trimpath", "-o", output, source}, Env: []string{"PATH=/usr/bin:/bin", "HOME=" + base, "GOENV=off", "GOWORK=off", "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local", "CGO_ENABLED=0", "GOCACHE=" + filepath.Join(base, "cache"), "GOMODCACHE=" + filepath.Join(base, "modules")}, Dir: base, Timeout: 2 * time.Minute})
	if !success(r) {
		t.Fatal("native metadata fixture build failed", commandFailure("fixture build", r))
	}
	b, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestNativeAnchoredArtifactsProbeAllowsOnlyStateFreeVersion(t *testing.T) {
	nativeExportAvailable(t)
	w := newWorld(t)
	dir := filepath.Join(w.base, "native-artifacts-probe")
	put(t, filepath.Join(dir, "agent-artifacts"), nativeMetadataFixture(t), 0700)
	directory, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer directory.Close()
	executable, err := os.Open(filepath.Join(dir, "agent-artifacts"))
	if err != nil {
		t.Fatal(err)
	}
	defer executable.Close()
	for _, args := range [][]string{{"version"}, {"provenance"}, {"capabilities"}, {"scan"}, {"version", "extra"}, nil} {
		r := runCommand(t.Context(), Command{Binary: filepath.Join(dir, "agent-artifacts"), Args: args, Env: []string{}, Dir: "/", Directory: directory, Executable: executable})
		if slices.Equal(args, []string{"version"}) {
			if !success(r) || strings.TrimSpace(r.Stdout) != "1.0.0 · aaaaaaaaaaaa" || r.Stderr != "" {
				t.Fatal("native Artifacts version probe refused", r.Err)
			}
		} else if r.Err == nil || r.Stdout != "" || r.Stderr != "" {
			t.Fatal("stateful/core/extra-argument Artifacts probe reached executable", args)
		}
	}
}

func TestPrepareProtectedTemporaryRootsIgnoreStaticLinksAndMovedExternalBasesWithRealCompiler(t *testing.T) {
	nativeExportAvailable(t)
	w := newWorld(t)
	sourceFixture(t, w)
	for _, name := range nativeBinaries {
		put(t, filepath.Join(w.h.Root, "cmd", name, "main.go"), metadataFixtureProgram(t), 0600)
	}
	buildBase, modBase := filepath.Join(w.h.Account.Home, ".cache/ai-dashboard/go/build"), filepath.Join(w.h.Account.Home, ".cache/ai-dashboard/go/mod")
	mkdir(t, buildBase, 0755)
	mkdir(t, modBase, 0700)
	target := filepath.Join(w.h.Paths.State, "auth.token")
	links := map[string]string{
		filepath.Join(buildBase, "trim.txt"):                         target,
		filepath.Join(buildBase, "README"):                           target,
		filepath.Join(buildBase, "00"):                               w.h.Paths.State,
		filepath.Join(buildBase, "01", strings.Repeat("a", 64)+"-a"): target,
		filepath.Join(modBase, "cache", "download"):                  w.h.Paths.State,
		filepath.Join(modBase, "cache", "lock"):                      target,
	}
	before := map[string]os.FileInfo{}
	for name, destination := range links {
		mkdir(t, filepath.Dir(name), 0700)
		if err := os.Symlink(destination, name); err != nil {
			t.Fatal(err)
		}
		before[name], _ = os.Lstat(name)
	}
	// Preparation refuses even safe nonempty overrides before compiler effects.
	w.h.Environment["AID_GOCACHE"] = buildBase
	if err := w.op.Prepare(context.Background(), filepath.Join(w.base, "refused-output")); err == nil {
		t.Fatal("nonempty override accepted")
	}
	for _, call := range w.calls {
		if strings.HasPrefix(call, "build ") {
			t.Fatal("override reached compiler")
		}
	}
	delete(w.h.Environment, "AID_GOCACHE")
	// Exercise the actual platform proof and native compiler, not the synthetic
	// adapter. Caller TMPDIR/getconf and old cache bases are never ancestors.
	w.h.ProtectedTempBase = func(ctx context.Context) (string, error) { return nativeProtectedTempBase(ctx, w.h.Account.UID) }
	oldTemp := filepath.Join(w.base, "caller-selected-temp")
	mkdir(t, oldTemp, 0700)
	w.h.Environment["TMPDIR"] = oldTemp
	w.h.TempDir = func(context.Context) (string, error) {
		t.Fatal("preparation consulted the service temporary-base provider")
		return oldTemp, nil
	}
	cacheAncestor := filepath.Join(w.h.Account.Home, ".cache")
	stateBefore, err := os.ReadDir(w.h.Paths.State)
	if err != nil {
		t.Fatal(err)
	}
	w.h.Environment["AID_GO"] = filepath.Join(runtime.GOROOT(), "bin/go")
	wrapper, err := filepath.Abs("../../scripts/go.sh")
	if err != nil {
		t.Fatal(err)
	}
	run := w.h.Run
	var caches, scratch []string
	defer func() {
		// Safety net if a test assertion fails mid-build before Prepare returns.
		for _, name := range caches {
			if filepath.Dir(name) == "/private/tmp" && strings.HasPrefix(filepath.Base(name), ".aid-cache-") && privateDirectory(name, w.h.Account.UID) {
				if err := os.RemoveAll(name); err != nil {
					t.Error(err)
				}
			}
		}
	}()
	builds := 0
	w.h.Run = func(ctx context.Context, c Command) Result {
		if c.Binary == filepath.Join(w.h.Root, "scripts/go.sh") {
			builds++
			if builds == 1 {
				// Ordinary external ancestor move at the last compiler boundary.
				// No generated operation name is modified.
				for _, external := range []string{oldTemp, cacheAncestor} {
					if err := os.Rename(external, external+"-held"); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(w.h.Paths.State, external); err != nil {
						t.Fatal(err)
					}
				}
			}
			if filepath.Dir(commandEnvironment(c, "TMPDIR")) != "/private/tmp" {
				t.Fatal("compiler scratch depends on caller temp ancestry")
			}
			for _, key := range []string{"AID_GOCACHE", "AID_GOMODCACHE"} {
				value := commandEnvironment(c, key)
				if filepath.Dir(value) != "/private/tmp" || !strings.HasPrefix(filepath.Base(value), ".aid-cache-") || !privateDirectory(value, w.h.Account.UID) {
					t.Fatal("existing cache contents became compiler write endpoints", key)
				}
				caches = append(caches, value)
			}
			scratch = append(scratch, commandEnvironment(c, "TMPDIR"))
			c.Binary = wrapper
			return runCommand(ctx, c)
		}
		if c.Directory != nil {
			return runCommand(ctx, c)
		}
		return run(ctx, c)
	}
	for operation := 0; operation < 2; operation++ {
		out := filepath.Join(w.base, fmt.Sprintf("native-fixture-out-%d", operation))
		if err := w.op.Prepare(context.Background(), out); err != nil {
			t.Fatal("successful real compiler preparation failed its cleanup/metadata boundary", err)
		}
		if _, err := w.op.verifyBundle(context.Background(), out); err != nil {
			t.Fatal(err)
		}
	}
	if builds != 8 {
		t.Fatal("expected eight real native fixture compilations", builds)
	}
	if caches[0] == caches[8] || caches[1] == caches[9] {
		t.Fatal("operations reused a cache child")
	}
	for _, name := range caches {
		if exists(name) {
			t.Fatal("completed compiler cache was retained unexpectedly", name)
		}
	}
	for _, name := range scratch {
		if exists(name) {
			t.Fatal("completed compiler scratch was retained unexpectedly")
		}
	}
	for name, original := range before {
		heldName := cacheAncestor + "-held" + strings.TrimPrefix(name, cacheAncestor)
		after, e := os.Lstat(heldName)
		destination, e2 := os.Readlink(heldName)
		if e != nil || e2 != nil || !os.SameFile(original, after) || destination != links[name] {
			t.Fatal("existing cache entry was modified", name, e, e2)
		}
	}
	stateAfter, err := os.ReadDir(w.h.Paths.State)
	if err != nil || len(stateBefore) != len(stateAfter) {
		t.Fatal("compiler created a protected-state cache child", err)
	}
	for i := range stateBefore {
		if stateBefore[i].Name() != stateAfter[i].Name() {
			t.Fatal("protected state entries changed")
		}
	}
	if !bytes.Equal(w.bytes(target), []byte(privateSentinel)) {
		t.Fatal("external base redirected a real compiler write")
	}
	t.Logf("native darwin/%s: eight offline fixture builds, private /private/tmp scratch/caches, external temp/cache ancestor moves ignored; successful exports verified", runtime.GOARCH)
	if exists(w.h.Paths.Runtime) || exists(w.h.Paths.Agents) || w.launched() {
		t.Fatal("contributor cache strategy entered activation")
	}
}

func TestExternalMetadataCopiesRefuseDriftWithoutExecutingReplacement(t *testing.T) {
	native := nativeMetadataFixture(t)
	for _, phase := range []string{"stable", "version", "modules", "provenance", "capabilities"} {
		for _, target := range []string{"parent", "bundle", "bin", "file", "in-place file"} {
			if phase == "stable" && target != "bundle" {
				continue
			}
			t.Run(phase+"/"+target, func(t *testing.T) {
				w := newWorld(t)
				bundle := w.bundle(revA)
				container := filepath.Join(w.base, "download-container")
				mkdir(t, container, 0700)
				selected := filepath.Join(container, "payload")
				if err := os.Rename(bundle, selected); err != nil {
					t.Fatal(err)
				}
				bundle = selected
				var m Manifest
				if err := json.Unmarshal(w.bytes(filepath.Join(bundle, "manifest.json")), &m); err != nil {
					t.Fatal(err)
				}
				originals := map[string]os.FileInfo{}
				for i := range m.Files {
					f := &m.Files[i]
					if strings.HasPrefix(f.Path, "bin/") {
						put(t, filepath.Join(bundle, f.Path), native, 0755)
						f.SHA256 = sha(native)
						f.Size = int64(len(native))
						originals[filepath.Base(f.Path)], _ = os.Stat(filepath.Join(bundle, f.Path))
					}
				}
				raw, _ := json.Marshal(m)
				put(t, filepath.Join(bundle, "manifest.json"), raw, 0644)
				for _, d := range []string{".", "bin", "tools", "tools/agent-artifacts"} {
					if err := os.Chmod(filepath.Join(bundle, d), 0755); err != nil {
						t.Fatal(err)
					}
				}
				binInfo, _ := os.Stat(filepath.Join(bundle, "bin"))
				marker := filepath.Join(w.base, "unchecked-replacement-executed")
				mutated := false
				var replacement string
				mutate := func() {
					if mutated || phase == "stable" {
						return
					}
					mutated = true
					victim := bundle
					switch target {
					case "parent":
						victim = container
					case "bin":
						victim = filepath.Join(bundle, "bin")
					case "file", "in-place file":
						victim = filepath.Join(bundle, "bin/aid")
					}
					if target != "in-place file" {
						if err := os.Rename(victim, victim+"-held"); err != nil {
							t.Fatal(err)
						}
					}
					replacement = filepath.Join(bundle, "bin/aid")
					if target == "bin" {
						replacement = filepath.Join(victim, "aid")
					}
					if target == "file" || target == "in-place file" {
						replacement = victim
					}
					put(t, replacement, []byte("#!/bin/sh\nprintf exercised > '"+marker+"'\nexit 7\n"), 0755)
				}
				w.h.BuildModules = func(p string) (map[string]string, error) {
					if !strings.HasPrefix(p, "/dev/fd/") {
						t.Fatal("module proof reopened the input pathname")
					}
					f, err := os.Open(p)
					if err != nil {
						t.Fatal(err)
					}
					// /dev/fd duplicates the descriptor offset. Module parsing uses
					// ReaderAt, so compare from offset zero as the parser does.
					data, err := io.ReadAll(io.NewSectionReader(f, 0, binaryLimit))
					f.Close()
					if err != nil || sha(data) != sha(native) {
						t.Fatal("module proof was not read from the verified copy", err)
					}
					if phase == "modules" {
						mutate()
					}
					return map[string]string{validatorModule: validatorVersion}, nil
				}
				run := w.h.Run
				w.h.Run = func(ctx context.Context, c Command) Result {
					if len(c.Args) == 1 && slices.Contains([]string{"version", "provenance", "capabilities"}, c.Args[0]) {
						if c.Directory == nil || c.Executable == nil {
							t.Fatal("external metadata used an unchecked pathname")
						}
						di, e := c.Directory.Stat()
						fi, e2 := c.Executable.Stat()
						if e != nil || e2 != nil || os.SameFile(di, binInfo) || os.SameFile(fi, originals[filepath.Base(c.Binary)]) {
							t.Fatal("external execution was not a private copied native object")
						}
						if c.Args[0] == phase {
							mutate()
						}
						return runCommand(ctx, c)
					}
					return run(ctx, c)
				}
				_, err := w.op.verifyBundle(context.Background(), bundle)
				if phase == "stable" {
					if err != nil {
						t.Fatal("stable complete native fixture refused", err)
					}
				} else if !mutated || err == nil {
					t.Fatal("observed external drift accepted", err)
				}
				if exists(marker) {
					t.Fatal("unchecked replacement script executed")
				}
				if replacement != "" && !exists(replacement) {
					t.Fatal("input replacement was deleted")
				}
			})
		}
	}
}

func TestInstalledMetadataCopiesRetainLegacyAndSourceAbsentBehavior(t *testing.T) {
	native := nativeMetadataFixture(t)
	for _, legacy := range []bool{false, true} {
		for _, drift := range []bool{false, true} {
			t.Run(fmt.Sprintf("legacy=%v/drift=%v", legacy, drift), func(t *testing.T) {
				w := newWorld(t)
				w.install()
				s := w.spec(Control)
				var m Manifest
				if err := json.Unmarshal(w.bytes(filepath.Join(s.Release, "manifest.json")), &m); err != nil {
					t.Fatal(err)
				}
				originals := map[string]os.FileInfo{}
				for i := range m.Files {
					f := &m.Files[i]
					if strings.HasPrefix(f.Path, "bin/") {
						put(t, filepath.Join(s.Release, f.Path), native, 0700)
						f.SHA256 = sha(native)
						f.Size = int64(len(native))
						originals[filepath.Base(f.Path)], _ = os.Stat(filepath.Join(s.Release, f.Path))
					}
				}
				raw, _ := json.Marshal(m)
				put(t, filepath.Join(s.Release, "manifest.json"), raw, 0600)
				if legacy {
					s.Version = 1
					if err := os.Remove(filepath.Join(s.Release, "manifest.json")); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.RemoveAll(w.h.Root); err != nil {
					t.Fatal(err)
				}
				w.h.SourceRootVerified = false
				marker := filepath.Join(w.base, "installed-replacement-executed")
				mutated := false
				mutate := func() {
					if !drift || mutated {
						return
					}
					mutated = true
					if err := os.Rename(s.Release, s.Release+"-held"); err != nil {
						t.Fatal(err)
					}
					put(t, filepath.Join(s.Release, "bin/aid-control"), []byte("#!/bin/sh\nprintf exercised > '"+marker+"'\nexit 7\n"), 0700)
				}
				w.h.BuildModules = func(p string) (map[string]string, error) {
					if !strings.HasPrefix(p, "/dev/fd/") {
						t.Fatal("installed module metadata reopened source path")
					}
					if !legacy {
						mutate()
					}
					return map[string]string{validatorModule: validatorVersion}, nil
				}
				run := w.h.Run
				w.h.Run = func(ctx context.Context, c Command) Result {
					if len(c.Args) == 1 && slices.Contains([]string{"version", "provenance", "capabilities"}, c.Args[0]) {
						if c.Directory == nil || c.Executable == nil {
							t.Fatal("installed metadata used a pathname fallback")
						}
						info, e := c.Executable.Stat()
						if e != nil || os.SameFile(info, originals[filepath.Base(c.Binary)]) {
							t.Fatal("installed metadata did not use a copied native object", e)
						}
						if legacy {
							mutate()
						}
						return runCommand(ctx, c)
					}
					if c.Binary == "/usr/bin/git" || strings.HasSuffix(c.Binary, "scripts/go.sh") {
						t.Fatal("source-absent target required contributor tools")
					}
					return run(ctx, c)
				}
				err := w.op.verifyInstalledRelease(context.Background(), s)
				if drift {
					if err == nil || !mutated {
						t.Fatal("installed input drift was accepted", err)
					}
				} else {
					if err != nil {
						t.Fatal("stable installed native fixture refused", err)
					}
					if _, err := w.op.probeCapabilities(context.Background(), Control, s); err != nil {
						t.Fatal("source-absent installed capability negotiation failed", err)
					}
				}
				if exists(marker) {
					t.Fatal("installed unchecked replacement script executed")
				}
			})
		}
	}
}

func TestReleaseAccessWithoutHeldInputHasNoPathFallback(t *testing.T) {
	w := newWorld(t)
	view := releaseAccess{}
	if _, err := view.read("manifest.json", manifestLimit, w.h.Account.UID); err == nil {
		t.Fatal("unbound read accepted")
	}
	if _, err := view.stat("bin/aid"); err == nil {
		t.Fatal("unbound stat accepted")
	}
	if f, err := view.open("bin/aid"); err == nil {
		f.Close()
		t.Fatal("unbound open accepted")
	}
	if view.directorySafe("bin") || view.modulePath("aid") != "" || success(view.command(context.Background(), w.op, "aid", "version")) || len(w.calls) != 0 {
		t.Fatal("unbound release view executed or resolved a path")
	}
}

// ACLs are created only on authored fixtures. These helpers neither strip ACLs
// nor change an existing permission state on any real runtime/platform path.
func addFixtureACL(t *testing.T, name, acl string) {
	t.Helper()
	r := runCommand(context.Background(), Command{Binary: "/bin/chmod", Args: []string{"+a", acl, name}, Env: []string{}, Dir: "/", Timeout: probeTimeout})
	if !success(r) {
		t.Fatal("authored ACL setup failed", commandFailure("chmod", r))
	}
	if strings.Contains(acl, "deny delete") {
		// DENY DELETE also prevents testing.TempDir from removing this
		// authored object. Remove only the exact fixture entry after assertions.
		t.Cleanup(func() {
			r := runCommand(context.Background(), Command{Binary: "/bin/chmod", Args: []string{"-a", acl, name}, Env: []string{}, Dir: "/", Timeout: probeTimeout})
			if !success(r) {
				t.Error("authored ACL cleanup failed", commandFailure("chmod", r))
			}
		})
	}
}
func fixtureACLListing(t *testing.T, name string) string {
	t.Helper()
	r := runCommand(context.Background(), Command{Binary: "/bin/ls", Args: []string{"-led", name}, Env: []string{}, Dir: "/", Timeout: probeTimeout})
	if !success(r) {
		t.Fatal("authored ACL listing failed", commandFailure("ls", r))
	}
	return r.Stdout
}

func fixtureACLEntries(t *testing.T, name string) string {
	t.Helper()
	// The first ls line includes directory times and link counts, which normal
	// child creation may change. Compare the complete ACL lines independently.
	_, entries, _ := strings.Cut(fixtureACLListing(t, name), "\n")
	return entries
}

func assertTreeHasNoACL(t *testing.T, root string) {
	t.Helper()
	if err := filepath.WalkDir(root, func(name string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		f, err := os.Open(name)
		if err != nil {
			return err
		}
		empty := nativeDirectoryHasNoACL(f)
		f.Close()
		if !empty {
			return fmt.Errorf("nonempty ACL on authored tree entry %s", name)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareAllowsOnlyNonInheritingDenyDeleteAncestors(t *testing.T) {
	nativeExportAvailable(t)
	for _, target := range []string{"empty", "intermediate", "parent"} {
		t.Run(target, func(t *testing.T) {
			w := newWorld(t)
			sourceFixture(t, w)
			ancestor := filepath.Join(w.base, "export-ancestor")
			parent := filepath.Join(ancestor, "parent")
			mkdir(t, parent, 0700)
			keep := filepath.Join(parent, "unknown.keep")
			put(t, keep, []byte(privateSentinel), 0600)
			aclTarget := parent
			if target == "intermediate" {
				aclTarget = ancestor
			}
			if target != "empty" {
				addFixtureACL(t, aclTarget, "everyone deny delete")
			}
			before := fixtureACLEntries(t, aclTarget)
			out := filepath.Join(parent, "output")
			if err := w.op.Prepare(context.Background(), out); err != nil {
				t.Fatal(err)
			}
			if _, err := w.op.verifyBundle(context.Background(), out); err != nil {
				t.Fatal(err)
			}
			assertTreeHasNoACL(t, out)
			entries, err := os.ReadDir(parent)
			if err != nil || len(entries) != 2 || entries[0].Name() != "output" || entries[1].Name() != "unknown.keep" {
				t.Fatal("wrapper cleanup changed existing entries or retained staging", err)
			}
			if before != fixtureACLEntries(t, aclTarget) || !bytes.Equal(w.bytes(keep), []byte(privateSentinel)) {
				t.Fatal("ancestor ACL or unknown entry changed")
			}
			if exists(w.h.Paths.Runtime) || exists(w.h.Paths.Agents) || w.launched() || !bytes.Equal(w.bytes(filepath.Join(w.h.Paths.State, "auth.token")), []byte(privateSentinel)) {
				t.Fatal("export entered runtime or changed state")
			}
		})
	}
}

func TestNativeSafeAncestorACLClassifier(t *testing.T) {
	nativeExportAvailable(t)
	// Authored native-endian kauth_filesec/kauth_ace encodings from the SDK's
	// public sys/kauth.h layout. These malformed cases never become disk ACLs.
	type header struct {
		Magic        uint32
		Owner, Group [16]byte
		Count, Flags uint32
	}
	type ace struct {
		Principal     [16]byte
		Flags, Rights uint32
	}
	deny := ace{Principal: [16]byte{0x12, 0x34, 0x56, 0x78, 0x90, 0xab, 0x4c, 0xde, 0x8f, 0x01, 2, 3, 4, 5, 6, 7}, Flags: 2, Rights: 1 << 4}
	encode := func(h header, entries ...ace) []byte {
		var b bytes.Buffer
		if err := binary.Write(&b, binary.NativeEndian, h); err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if err := binary.Write(&b, binary.NativeEndian, e); err != nil {
				t.Fatal(err)
			}
		}
		return b.Bytes()
	}
	h := header{Magic: 0x012cc16d, Count: 1}
	check := func(name string, data []byte, want bool) {
		t.Helper()
		if got := nativeSafeAncestorACLRepresentation(data); got != want {
			t.Fatalf("%s: safe = %v, want %v", name, got, want)
		}
	}
	valid := encode(h, deny)
	check("exact deny delete", valid, true)
	check("empty", encode(header{Magic: h.Magic}), true)
	// A different UUID is equally acceptable, without account lookup.
	other := deny
	other.Principal[15] ^= 0xff
	check("another UUID", encode(h, other), true)
	unaligned := append([]byte{0}, valid...)
	check("unaligned buffer", unaligned[1:], true)
	for size := 0; size < len(valid); size++ {
		check(fmt.Sprintf("truncated %d", size), valid[:size], false)
	}
	check("oversized", append(bytes.Clone(valid), 0), false)
	bad := h
	bad.Magic ^= 1
	check("magic", encode(bad, deny), false)
	for _, count := range []uint32{0, 2, 3, ^uint32(0)} {
		bad = h
		bad.Count = count
		check(fmt.Sprintf("count %d", count), encode(bad, deny), false)
	}
	bad = h
	bad.Count = 2
	check("multiple deny", encode(bad, deny, deny), false)
	allow := deny
	allow.Flags = 1
	check("mixed", encode(bad, deny, allow), false)
	for _, kind := range []uint32{0, 1, 3, 4, 15} {
		e := deny
		e.Flags = kind
		check(fmt.Sprintf("entry kind %d", kind), encode(h, e), false)
	}
	for bit := uint(0); bit < 32; bit++ {
		bad = h
		bad.Flags = 1 << bit
		check(fmt.Sprintf("ACL flag %d", bit), encode(bad, deny), false)
		bad.Count = 0
		check(fmt.Sprintf("empty ACL flag %d", bit), encode(bad), false)
		if bit != 1 {
			e := deny
			e.Flags |= 1 << bit
			check(fmt.Sprintf("entry flag %d", bit), encode(h, e), false)
		}
		if bit != 4 {
			e := deny
			e.Rights |= 1 << bit
			check(fmt.Sprintf("right %d", bit), encode(h, e), false)
		}
	}
	deny.Rights = 0
	check("no rights", encode(h, deny), false)
	// Retrieval errors refuse independently of the in-memory classifier.
	f, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !nativeDirectoryHasSafeAncestorACL(f) {
		t.Fatal("absent ACL refused")
	}
	f.Close()
	if nativeDirectoryHasSafeAncestorACL(f) {
		t.Fatal("invalid descriptor retrieval error admitted")
	}
}

func TestPrepareAllowsUserACLsButRefusesWorldWritableAncestors(t *testing.T) {
	nativeExportAvailable(t)
	t.Run("macOS user folder ACL succeeds", func(t *testing.T) {
		w := newWorld(t)
		sourceFixture(t, w)
		ancestor := filepath.Join(w.base, "export-ancestor")
		parent := filepath.Join(ancestor, "parent")
		mkdir(t, parent, 0700)
		addFixtureACL(t, parent, "everyone deny delete")
		out := filepath.Join(parent, "output")
		if err := w.op.Prepare(context.Background(), out); err != nil {
			t.Fatal("user-folder ACL blocked Prepare:", err)
		}
		if _, err := w.op.verifyBundle(context.Background(), out); err != nil {
			t.Fatal("prepared bundle under ACL parent failed verify:", err)
		}
	})
	t.Run("world-writable parent refused before compiler", func(t *testing.T) {
		w := newWorld(t)
		sourceFixture(t, w)
		parent := filepath.Join(w.base, "world-writable-parent")
		mkdir(t, parent, 0777)
		run := w.h.Run
		w.h.Run = func(ctx context.Context, c Command) Result {
			if c.Binary == filepath.Join(w.h.Root, "scripts/go.sh") {
				t.Fatal("compiler ran under world-writable export parent")
			}
			return run(ctx, c)
		}
		if err := w.op.Prepare(context.Background(), filepath.Join(parent, "output")); err == nil {
			t.Fatal("world-writable export parent accepted")
		}
	})
}

func TestReleaseInputsAllowBenignACLsAndRefuseWorldWritable(t *testing.T) {
	nativeExportAvailable(t)
	t.Run("Downloads-style ACL on bundle passes verification", func(t *testing.T) {
		w := newWorld(t)
		root := w.bundle(revA)
		addFixtureACL(t, root, "everyone deny delete")
		if _, err := w.op.verifyBundle(context.Background(), root); err != nil {
			t.Fatal("benign ACL on bundle rejected:", err)
		}
	})
	t.Run("world-writable bundle file rejected before execution", func(t *testing.T) {
		w := newWorld(t)
		root := w.bundle(revA)
		if err := os.Chmod(filepath.Join(root, "bin", "aid"), 0777); err != nil {
			t.Fatal(err)
		}
		w.h.Run = func(context.Context, Command) Result {
			t.Fatal("world-writable binary executed")
			return Result{}
		}
		if _, err := w.op.verifyBundle(context.Background(), root); err == nil {
			t.Fatal("world-writable binary accepted")
		}
	})
}

func TestPrivateStageRefusesWorldWritableParentAndRetainsUnknownEntries(t *testing.T) {
	nativeExportAvailable(t)
	w := newWorld(t)
	worldDir := filepath.Join(w.base, "world-writable")
	mkdir(t, worldDir, 0777)
	parent, err := os.OpenRoot(worldDir)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	if d, err := createStageDirectory(parent, "must-not-exist"); err == nil {
		d.close()
		t.Fatal("world-writable parent accepted for private stage")
	}
	if exists(filepath.Join(worldDir, "must-not-exist")) {
		t.Fatal("refused world-writable parent had construction effects")
	}
}

func TestProtectedTemporaryAncestryProof(t *testing.T) {
	valid := []temporaryDirectoryProof{{0, os.ModeDir | 0755, true}, {0, os.ModeDir | 0755, true}, {0, os.ModeDir | os.ModeSticky | 0777, true}}
	if err := validateProtectedTemporaryProof(501, 501, 501, valid); err != nil {
		t.Fatal(err)
	}
	// Non-empty ACL on /private/tmp does not invalidate root-owned sticky ancestry.
	withACL := append([]temporaryDirectoryProof(nil), valid...)
	withACL[2].aclEmpty = false
	if err := validateProtectedTemporaryProof(501, 501, 501, withACL); err != nil {
		t.Fatal("benign ACL on /private/tmp rejected:", err)
	}
	for i := range valid {
		for _, change := range []string{"owner", "writable", "not directory", "symlink", "sticky"} {
			t.Run(fmt.Sprintf("%d/%s", i, change), func(t *testing.T) {
				proof := append([]temporaryDirectoryProof(nil), valid...)
				switch change {
				case "owner":
					proof[i].uid = 501
				case "writable":
					proof[i].mode ^= 0020
				case "not directory":
					proof[i].mode &^= os.ModeDir
				case "symlink":
					proof[i].mode |= os.ModeSymlink
				case "sticky":
					proof[i].mode ^= os.ModeSticky
				}
				if err := validateProtectedTemporaryProof(501, 501, 501, proof); err == nil {
					t.Fatal("unsafe ancestry proof accepted")
				}
			})
		}
	}
	for _, ids := range [][3]int{{0, 0, 0}, {501, 501, 0}, {501, 0, 501}, {502, 501, 501}} {
		if err := validateProtectedTemporaryProof(ids[0], ids[1], ids[2], valid); err == nil {
			t.Fatal("unsafe credentials accepted")
		}
	}
	if validateProtectedTemporaryProof(501, 501, 501, valid[:2]) == nil {
		t.Fatal("partial ancestry accepted")
	}
}

func TestNativeProtectedTemporaryAncestryAndACL(t *testing.T) {
	nativeExportAvailable(t)
	system, err := NewSystem()
	if err != nil {
		t.Fatal(err)
	}
	base, err := system.ProtectedTempBase(context.Background())
	if err != nil || base != "/private/tmp" {
		t.Fatal("native protected base proof failed", base, err)
	}
	if _, err := nativeProtectedTempBase(context.Background(), os.Getuid()+1); err == nil {
		t.Fatal("foreign account accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := nativeProtectedTempBase(ctx, os.Getuid()); err == nil {
		t.Fatal("cancelled proof accepted")
	}
	fixture := t.TempDir()
	file, err := os.Open(fixture)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if !nativeDirectoryHasNoACL(file) {
		t.Fatal("empty authored ACL not recognized")
	}
	r := runCommand(context.Background(), Command{Binary: "/bin/chmod", Args: []string{"+a", "user:" + system.Account.Name + " allow readattr", fixture}, Env: []string{}, Dir: "/", Timeout: probeTimeout})
	if !success(r) {
		t.Fatal("authored ACL fixture could not be created", commandFailure("chmod", r))
	}
	if nativeDirectoryHasNoACL(file) {
		t.Fatal("nonempty ACL accepted as empty")
	}
}

func TestPrepareFreshPrivateScratchAndEffectiveContributorCaches(t *testing.T) {
	nativeExportAvailable(t)
	w := newWorld(t)
	sourceFixture(t, w)
	var identities []os.FileInfo
	var names []string
	for operation := 0; operation < 2; operation++ {
		var scratch string
		builds := 0
		run := w.run
		w.h.Run = func(ctx context.Context, c Command) Result {
			if c.Binary == filepath.Join(w.h.Root, "scripts/go.sh") {
				builds++
				name := commandEnvironment(c, "TMPDIR")
				info, err := os.Lstat(name)
				if err != nil || filepath.Dir(name) != w.tmp || !strings.HasPrefix(filepath.Base(name), ".aid-build-") || !privateDirectory(name, w.h.Account.UID) {
					t.Fatal("compiler did not receive fresh private scratch", err)
				}
				if scratch == "" {
					scratch = name
					names = append(names, name)
					identities = append(identities, info)
				} else if scratch != name {
					t.Fatal("one operation changed scratch between binaries")
				}
				for _, key := range []string{"AID_GOCACHE", "AID_GOMODCACHE"} {
					value := commandEnvironment(c, key)
					if filepath.Dir(value) != w.tmp || !strings.HasPrefix(filepath.Base(value), ".aid-cache-") || !privateDirectory(value, w.h.Account.UID) {
						t.Fatal("effective cache default did not select a fresh private child", key)
					}
				}
			}
			return run(ctx, c)
		}
		if err := w.op.Prepare(context.Background(), filepath.Join(w.base, fmt.Sprintf("out-%d", operation))); err != nil {
			t.Fatal(err)
		}
		if builds != 4 || exists(scratch) {
			t.Fatal("scratch was not shared within this build and removed empty afterward")
		}
	}
	// Names must differ even when the filesystem reuses a deleted inode.
	if len(identities) != 2 || names[0] == names[1] {
		t.Fatal("operations reused a scratch namespace")
	}
	// Also keep two live roots to prove distinct held identities, not just names.
	a, err := w.op.sourceScratch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	b, err := w.op.sourceScratch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	if os.SameFile(a.identity, b.identity) || a.path == b.path {
		t.Fatal("live scratch identities were reused")
	}
	if a.removeEmpty() != nil || b.removeEmpty() != nil {
		t.Fatal("empty scratch cleanup failed")
	}
}

func TestPrepareCleansTemporaryCachesOnSuccessFailureAndRefusesSymlinks(t *testing.T) {
	nativeExportAvailable(t)

	countLeftoverCaches := func(dir string) []string {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var leftover []string
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".aid-cache-") {
				leftover = append(leftover, entry.Name())
			}
		}
		return leftover
	}

	t.Run("populated caches including read-only mod dirs cleaned on success", func(t *testing.T) {
		w := newWorld(t)
		sourceFixture(t, w)
		run := w.run
		w.h.Run = func(ctx context.Context, c Command) Result {
			if c.Binary == filepath.Join(w.h.Root, "scripts/go.sh") {
				gocache := commandEnvironment(c, "AID_GOCACHE")
				gomodcache := commandEnvironment(c, "AID_GOMODCACHE")
				put(t, filepath.Join(gocache, "00", "entry-a"), []byte("obj"), 0600)
				put(t, filepath.Join(gocache, "README"), []byte("go cache"), 0644)
				roDir := filepath.Join(gomodcache, "cache", "mod")
				if !exists(roDir) {
					put(t, filepath.Join(roDir, "mod.zip"), []byte("zip"), 0444)
					if err := os.Chmod(roDir, 0555); err != nil {
						t.Fatal(err)
					}
				}
			}
			return run(ctx, c)
		}
		if err := w.op.Prepare(context.Background(), filepath.Join(w.base, "out-ok")); err != nil {
			t.Fatal(err)
		}
		if leftover := countLeftoverCaches(w.tmp); len(leftover) != 0 {
			t.Fatalf("leftover cache dirs after success: %v", leftover)
		}
	})

	t.Run("populated caches cleaned on compiler failure", func(t *testing.T) {
		w := newWorld(t)
		sourceFixture(t, w)
		run := w.run
		w.h.Run = func(ctx context.Context, c Command) Result {
			if c.Binary == filepath.Join(w.h.Root, "scripts/go.sh") {
				gocache := commandEnvironment(c, "AID_GOCACHE")
				put(t, filepath.Join(gocache, "01", "partial"), []byte("partial"), 0600)
				return Result{Code: 1, Stderr: "synthetic build failure"}
			}
			return run(ctx, c)
		}
		if err := w.op.Prepare(context.Background(), filepath.Join(w.base, "out-fail")); err == nil {
			t.Fatal("failed build succeeded")
		}
		if leftover := countLeftoverCaches(w.tmp); len(leftover) != 0 {
			t.Fatalf("leftover cache dirs after failure: %v", leftover)
		}
	})

	t.Run("symlink injected inside cache refuses traversal and preserves target", func(t *testing.T) {
		w := newWorld(t)
		sourceFixture(t, w)
		sentinel := filepath.Join(w.h.Paths.State, "auth.token")
		var tampered string
		run := w.run
		w.h.Run = func(ctx context.Context, c Command) Result {
			if c.Binary == filepath.Join(w.h.Root, "scripts/go.sh") && tampered == "" {
				tampered = commandEnvironment(c, "AID_GOCACHE")
				if err := os.Symlink(sentinel, filepath.Join(tampered, "sneaky")); err != nil {
					t.Fatal(err)
				}
			}
			return run(ctx, c)
		}
		err := w.op.Prepare(context.Background(), filepath.Join(w.base, "out-symlink"))
		if err == nil || !strings.Contains(err.Error(), "compiler cache retained") {
			t.Fatalf("expected cache cleanup refusal on symlink, got: %v", err)
		}
		if !bytes.Equal(w.bytes(sentinel), []byte(privateSentinel)) {
			t.Fatal("symlink target outside cache was affected")
		}
	})

	t.Run("populated caches and scratch cleaned on cancellation during compilation", func(t *testing.T) {
		w := newWorld(t)
		sourceFixture(t, w)
		ctx, cancel := context.WithCancel(context.Background())
		run := w.run
		w.h.Run = func(callCtx context.Context, c Command) Result {
			if c.Binary == filepath.Join(w.h.Root, "scripts/go.sh") {
				gocache := commandEnvironment(c, "AID_GOCACHE")
				gomodcache := commandEnvironment(c, "AID_GOMODCACHE")
				put(t, filepath.Join(gocache, "02", "cancel-obj"), []byte("obj"), 0600)
				put(t, filepath.Join(gomodcache, "cache", "item"), []byte("mod"), 0444)
				cancel()
				return Result{Code: -1, Err: context.Canceled}
			}
			return run(callCtx, c)
		}
		if err := w.op.Prepare(ctx, filepath.Join(w.base, "out-cancel")); err == nil {
			t.Fatal("cancelled build succeeded")
		}
		if leftover := countLeftoverCaches(w.tmp); len(leftover) != 0 {
			t.Fatalf("leftover cache dirs after cancellation: %v", leftover)
		}
		entries, err := os.ReadDir(w.tmp)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".aid-build-") {
				t.Fatalf("leftover build scratch dir after cancellation: %s", entry.Name())
			}
		}
	})
}

func TestPrepareEffectiveCacheRefusalsPrecedeCompilerEffects(t *testing.T) {
	nativeExportAvailable(t)
	for _, key := range []string{"AID_GOCACHE", "AID_GOMODCACHE"} {
		for _, scenario := range []string{"state", "runtime", "definitions", "checkout", "ancestor", "protected child", "case variant", "linked leaf", "linked ancestor", "linked missing ancestor", "relative", "control", "file ancestor", "writable ancestor"} {
			t.Run(key+"/"+scenario, func(t *testing.T) {
				w := newWorld(t)
				sourceFixture(t, w)
				value := filepath.Join(w.base, "cache")
				switch scenario {
				case "state":
					value = w.h.Paths.State
				case "runtime":
					value = w.h.Paths.Runtime
				case "definitions":
					value = w.h.Paths.Agents
				case "checkout":
					value = w.h.Root
				case "ancestor":
					value = w.h.Account.Home
				case "protected child":
					value = filepath.Join(w.h.Paths.State, "not-created/cache")
				case "case variant":
					value = filepath.Join(strings.ToUpper(w.h.Paths.State), "not-created/cache")
				case "linked leaf", "linked ancestor", "linked missing ancestor":
					target := w.h.Paths.State
					if scenario == "linked missing ancestor" {
						target = w.h.Paths.Runtime
					}
					if err := os.Symlink(target, value); err != nil {
						t.Fatal(err)
					}
					if scenario != "linked leaf" {
						value = filepath.Join(value, "missing/cache")
					}

				case "relative":
					value = "cache"
				case "control":
					value += "\ninvalid"
				case "file ancestor":
					put(t, value, []byte(privateSentinel), 0600)
					value = filepath.Join(value, "cache")
				case "writable ancestor":
					mkdir(t, value, 0777)
					value = filepath.Join(value, "cache")
				}
				w.h.Environment[key] = value
				if err := w.op.Prepare(context.Background(), filepath.Join(w.base, "out")); err == nil || strings.Contains(err.Error(), privateSentinel) {
					t.Fatal("unsafe effective cache accepted or leaked output", err)
				}
				for _, call := range w.calls {
					if strings.HasPrefix(call, "build ") {
						t.Fatal("compiler invoked before cache refusal")
					}
				}
				if exists(w.h.Paths.Runtime) || exists(w.h.Paths.Agents) || exists(filepath.Join(w.h.Paths.State, "not-created")) || w.launched() {
					t.Fatal("unsafe cache validation wrote protected paths")
				}
			})
		}
	}
	for _, key := range []string{"AID_GOCACHE", "AID_GOMODCACHE"} {
		w := newWorld(t)
		sourceFixture(t, w)
		value := filepath.Join(w.base, "contributor-cache", key)
		mkdir(t, filepath.Dir(value), 0700)
		if key == "AID_GOCACHE" {
			mkdir(t, value, 0700)
		}
		w.h.Environment[key] = value
		if err := w.op.Prepare(context.Background(), filepath.Join(w.base, "out")); err == nil {
			t.Fatal("even a previously safe caller-selected cache base must refuse")
		}
		for _, call := range w.calls {
			if strings.HasPrefix(call, "build ") {
				t.Fatal("compiler ran with a nonempty override")
			}
		}
	}
}

func TestSourceScratchBaseRefusalsAndBoundedFailureCleanup(t *testing.T) {
	nativeExportAvailable(t)
	for _, target := range []string{"state", "runtime", "definitions", "checkout", "ancestor", "mode"} {
		t.Run("base/"+target, func(t *testing.T) {
			w := newWorld(t)
			base := map[string]string{"state": w.h.Paths.State, "runtime": w.h.Paths.Runtime, "definitions": w.h.Paths.Agents, "checkout": w.h.Root, "ancestor": w.base, "mode": w.tmp}[target]
			mkdir(t, base, 0700)
			if target == "mode" {
				if err := os.Chmod(base, 0755); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.ReadDir(base)
			if err != nil {
				t.Fatal(err)
			}
			w.h.ProtectedTempBase = func(context.Context) (string, error) {
				if target == "mode" {
					return "", refusal("synthetic platform permissions proof refused")
				}
				return base, nil
			}
			if scratch, err := w.op.sourceScratch(context.Background()); err == nil {
				scratch.close()
				t.Fatal("unsafe scratch base accepted")
			}
			after, err := os.ReadDir(base)
			if err != nil || len(before) != len(after) {
				t.Fatal("base refusal created scratch", err)
			}
		})
	}
	for _, scenario := range []string{"empty failure", "partial failure", "moved", "symlink replacement", "empty replacement", "populated replacement", "base moved", "base symlink replacement", "base empty replacement"} {
		t.Run("cleanup/"+scenario, func(t *testing.T) {
			w := newWorld(t)
			sourceFixture(t, w)
			var scratch string
			var replacementName string
			var replacement os.FileInfo
			builds := 0
			run := w.h.Run
			w.h.Run = func(ctx context.Context, c Command) Result {
				if c.Binary != filepath.Join(w.h.Root, "scripts/go.sh") {
					return run(ctx, c)
				}
				builds++
				scratch = commandEnvironment(c, "TMPDIR")
				switch scenario {
				case "partial failure":
					put(t, filepath.Join(scratch, "go-build/unknown/keep"), []byte(privateSentinel), 0600)
				case "moved", "symlink replacement", "empty replacement", "populated replacement":
					if err := os.Rename(scratch, scratch+"-moved"); err != nil {
						t.Fatal(err)
					}
					if scenario == "symlink replacement" {
						if err := os.Symlink(w.h.Paths.State, scratch); err != nil {
							t.Fatal(err)
						}
					} else if scenario != "moved" {
						mkdir(t, scratch, 0700)
						if scenario == "populated replacement" {
							put(t, filepath.Join(scratch, "keep"), []byte(privateSentinel), 0600)
						}
					}
					replacementName = scratch
					replacement, _ = os.Lstat(scratch)
				case "base moved", "base symlink replacement", "base empty replacement":
					if err := os.Rename(w.tmp, w.tmp+"-moved"); err != nil {
						t.Fatal(err)
					}
					if scenario == "base symlink replacement" {
						if err := os.Symlink(w.h.Paths.State, w.tmp); err != nil {
							t.Fatal(err)
						}
					} else if scenario == "base empty replacement" {
						mkdir(t, w.tmp, 0700)
					}
					replacementName = w.tmp
					replacement, _ = os.Lstat(w.tmp)
				}
				if scenario != "empty failure" && scenario != "partial failure" {
					// Successful injected compilation must still stop before a second
					// build when scratch drift is observed afterward.
					return run(ctx, c)
				}
				return Result{Code: 1, Stderr: privateSentinel}
			}
			if err := w.op.Prepare(context.Background(), filepath.Join(w.base, "out")); err == nil || strings.Contains(err.Error(), privateSentinel) {
				t.Fatal("failure leaked raw output or was accepted", err)
			}
			if builds != 1 || exists(filepath.Join(w.base, "out")) {
				t.Fatal("build failure continued or published")
			}
			if scenario == "empty failure" && exists(scratch) {
				t.Fatal("empty matching scratch was not cleaned")
			}
			if scenario == "partial failure" && !bytes.Equal(w.bytes(filepath.Join(scratch, "go-build/unknown/keep")), []byte(privateSentinel)) {
				t.Fatal("partial compiler scratch was recursively removed")
			}
			if replacement != nil {
				after, err := os.Lstat(replacementName)
				if err != nil || !os.SameFile(replacement, after) {
					t.Fatal("observed scratch replacement removed", err)
				}
			}
			if !bytes.Equal(w.bytes(filepath.Join(w.h.Paths.State, "auth.token")), []byte(privateSentinel)) {
				t.Fatal("scratch cleanup followed replacement")
			}
		})
	}
}

func TestPrepareFinalPublicationPreservesCompetingDestinations(t *testing.T) {
	nativeExportAvailable(t)
	for _, kind := range []string{"empty directory", "nonempty directory", "file", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			w := newWorld(t)
			sourceFixture(t, w)
			out := filepath.Join(w.base, "out")
			var before os.FileInfo
			w.h.Fault = func(point string) error {
				if point != "export-publish" {
					return nil
				}
				switch kind {
				case "empty directory":
					mkdir(t, out, 0755)
				case "nonempty directory":
					put(t, filepath.Join(out, "keep"), []byte(privateSentinel), 0600)
				case "file":
					put(t, out, []byte(privateSentinel), 0600)
				case "symlink":
					if err := os.Symlink(w.h.Paths.State, out); err != nil {
						t.Fatal(err)
					}
				}
				before, _ = os.Lstat(out)
				return nil
			}
			err := w.op.Prepare(context.Background(), out)
			if err == nil || before == nil || strings.Contains(w.out.String(), "Prepared native") {
				t.Fatal("final destination competition was not refused", err)
			}
			after, e := os.Lstat(out)
			if e != nil || !os.SameFile(before, after) || before.Mode() != after.Mode() {
				t.Fatal("competing destination identity/mode changed", e)
			}
			switch kind {
			case "empty directory":
				entries, e := os.ReadDir(out)
				if e != nil || len(entries) != 0 {
					t.Fatal("empty competitor changed", e)
				}
			case "nonempty directory":
				if !bytes.Equal(w.bytes(filepath.Join(out, "keep")), []byte(privateSentinel)) {
					t.Fatal("directory competitor bytes changed")
				}
			case "file":
				if !bytes.Equal(w.bytes(out), []byte(privateSentinel)) {
					t.Fatal("file competitor bytes changed")
				}
			case "symlink":
				target, e := os.Readlink(out)
				if e != nil || target != w.h.Paths.State {
					t.Fatal("symlink competitor changed", e)
				}
			}
			if !bytes.Equal(w.bytes(filepath.Join(w.h.Paths.State, "auth.token")), []byte(privateSentinel)) {
				t.Fatal("competition changed daily state")
			}
		})
	}
}

func TestPrepareFinalParentMoveUsesHeldParentAndReportsRetainedPublication(t *testing.T) {
	nativeExportAvailable(t)
	for _, replacement := range []string{"none", "empty directory", "populated directory", "file", "symlink"} {
		t.Run(replacement, func(t *testing.T) {
			w := newWorld(t)
			sourceFixture(t, w)
			parent := filepath.Join(w.base, "exports")
			mkdir(t, parent, 0700)
			out := filepath.Join(parent, "out")
			moved := parent + "-held"
			var before os.FileInfo
			w.h.Fault = func(point string) error {
				if point != "export-publish" {
					return nil
				}
				if err := os.Rename(parent, moved); err != nil {
					t.Fatal(err)
				}
				switch replacement {
				case "empty directory":
					mkdir(t, parent, 0700)
				case "populated directory":
					put(t, filepath.Join(parent, "keep"), []byte(privateSentinel), 0600)
				case "file":
					put(t, parent, []byte(privateSentinel), 0600)
				case "symlink":
					if err := os.Symlink(w.h.Paths.State, parent); err != nil {
						t.Fatal(err)
					}
				}
				before, _ = os.Lstat(parent)
				return nil
			}
			err := w.op.Prepare(context.Background(), out)
			if err == nil || !strings.Contains(err.Error(), "published") || !strings.Contains(err.Error(), "retained") || strings.Contains(w.out.String(), "Prepared native") {
				t.Fatal("moved-parent outcome was not honest", err)
			}
			if _, err := w.op.verifyBundle(context.Background(), filepath.Join(moved, "out")); err != nil {
				t.Fatal("original parent's complete publication was not retained", err)
			}
			if before != nil {
				after, e := os.Lstat(parent)
				if e != nil || !os.SameFile(before, after) || before.Mode() != after.Mode() {
					t.Fatal("replacement parent changed", e)
				}
			}
			if replacement == "empty directory" || replacement == "populated directory" {
				entries, e := os.ReadDir(parent)
				want := 0
				if replacement == "populated directory" {
					want = 1
				}
				if e != nil || len(entries) != want {
					t.Fatal("operation wrote into replacement parent", e)
				}
			}
			if replacement == "file" && !bytes.Equal(w.bytes(parent), []byte(privateSentinel)) {
				t.Fatal("replacement parent file changed")
			}
			if !bytes.Equal(w.bytes(filepath.Join(w.h.Paths.State, "auth.token")), []byte(privateSentinel)) || exists(filepath.Join(w.h.Paths.State, "out")) {
				t.Fatal("parent replacement redirected publication into state")
			}
		})
	}
}

func TestPrepareCancellationStopsFurtherBuildOrPublicationAndRetainsPublishedOutput(t *testing.T) {
	nativeExportAvailable(t)
	for _, phase := range []string{"before", "before compiler", "during compiler", "final verify", "immediately before publish", "after publish", "after publish sync failure"} {
		t.Run(phase, func(t *testing.T) {
			w := newWorld(t)
			sourceFixture(t, w)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			builds, probesAfterCancel := 0, 0
			inFinalVerify, reached := false, false
			if phase == "before" {
				reached = true
				cancel()
			}
			if phase == "before compiler" {
				w.h.ProtectedTempBase = func(context.Context) (string, error) { reached = true; cancel(); return w.tmp, nil }
			}
			run := w.h.Run
			w.h.Run = func(ctx context.Context, c Command) Result {
				if c.Binary == filepath.Join(w.h.Root, "scripts/go.sh") {
					builds++
					if ctx.Err() != nil {
						t.Fatal("new compiler invocation followed observed cancellation")
					}
					if phase == "during compiler" {
						reached = true
						cancel()
					}
				}
				if c.Directory != nil && ctx.Err() != nil {
					probesAfterCancel++
				}
				if phase == "final verify" && inFinalVerify && c.Directory != nil && filepath.Base(c.Binary) == "aid-control" && slices.Equal(c.Args, []string{"capabilities"}) {
					reached = true
					cancel()
				}
				return run(ctx, c)
			}
			w.h.Fault = func(point string) error {
				if point == "export-rename" {
					inFinalVerify = true
				}
				if point == "export-publish" && phase == "immediately before publish" {
					reached = true
					cancel()
				}
				if point == "export-sync" && strings.HasPrefix(phase, "after publish") {
					reached = true
					cancel()
					if phase == "after publish sync failure" {
						return fmt.Errorf("synthetic sync failure")
					}
				}
				return nil
			}
			out := filepath.Join(w.base, "out")
			err := w.op.Prepare(ctx, out)
			published := strings.HasPrefix(phase, "after publish")
			if !reached || err == nil || exists(out) != published || strings.Contains(w.out.String(), "Prepared native") {
				t.Fatal("cancellation outcome incorrect", phase, err)
			}
			if probesAfterCancel != 0 {
				t.Fatal("new native probe followed observed cancellation")
			}
			wantBuilds := 4
			if phase == "before" || phase == "before compiler" {
				wantBuilds = 0
			}
			if phase == "during compiler" {
				wantBuilds = 1
			}
			if builds != wantBuilds {
				t.Fatal("cancellation did not stop subsequent builds", builds)
			}
			if published {
				if !strings.Contains(err.Error(), "published") || !strings.Contains(err.Error(), "retained") {
					t.Fatal("postpublication failure hid retained output", err)
				}
				if _, e := w.op.verifyBundle(context.Background(), out); e != nil {
					t.Fatal("cancellation removed or damaged published output", e)
				}
			}
		})
	}
}

func TestNativeDirectoryOnlyRemovalRefusesFileSymlinkAndPopulatedDirectory(t *testing.T) {
	nativeExportAvailable(t)
	base := t.TempDir()
	parent, err := os.Open(base)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	for _, kind := range []string{"file", "symlink", "populated-directory"} {
		name := filepath.Join(base, kind)
		switch kind {
		case "file":
			put(t, name, []byte(privateSentinel), 0600)
		case "symlink":
			if err := os.Symlink("file", name); err != nil {
				t.Fatal(err)
			}
		case "populated-directory":
			put(t, filepath.Join(name, "keep"), []byte(privateSentinel), 0600)
		}
		before, err := os.Lstat(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := removeStageDirectory(parent, kind); err == nil {
			t.Fatal("kernel removed a replacement", kind)
		}
		after, err := os.Lstat(name)
		if err != nil || !os.SameFile(before, after) {
			t.Fatal("replacement identity changed", kind, err)
		}
	}
}

func TestPrepareNeverDeletesUnknownStageEntriesOrLogsStalePublication(t *testing.T) {
	nativeExportAvailable(t)
	for _, scenario := range []string{"unknown-stage-file", "published-output-moved", "published-parent-replaced", "published-wrapper-replaced"} {
		t.Run(scenario, func(t *testing.T) {
			w := newWorld(t)
			sourceFixture(t, w)
			parent := filepath.Join(w.base, "exports")
			mkdir(t, parent, 0700)
			output := filepath.Join(parent, "out")
			var protected string
			fault := w.h.Fault
			w.h.Fault = func(point string) error {
				if point == "source-manifest-rename" && scenario == "unknown-stage-file" {
					protected = filepath.Join(exportWrapper(t, parent), "bundle", "unrelated-entry")
					put(t, protected, []byte(privateSentinel), 0600)
					return fmt.Errorf("synthetic build refusal")
				}
				if point == "export-sync" {
					switch scenario {
					case "published-output-moved":
						if err := os.Rename(output, output+"-moved"); err != nil {
							t.Fatal(err)
						}
						protected = filepath.Join(output, "unrelated-entry")
						put(t, protected, []byte(privateSentinel), 0600)
					case "published-parent-replaced":
						if err := os.Rename(parent, parent+"-moved"); err != nil {
							t.Fatal(err)
						}
						protected = filepath.Join(parent, "unrelated-entry")
						put(t, protected, []byte(privateSentinel), 0600)
					case "published-wrapper-replaced":
						wrapper := exportWrapper(t, parent)
						if err := os.Rename(wrapper, wrapper+"-moved"); err != nil {
							t.Fatal(err)
						}
						protected = filepath.Join(wrapper, "unrelated-entry")
						put(t, protected, []byte(privateSentinel), 0600)
					}
				}
				return fault(point)
			}
			if err := w.op.Prepare(context.Background(), output); err == nil {
				t.Fatal("changed identity reported success")
			}
			if protected == "" {
				t.Fatal("boundary was not exercised")
			}
			b, err := os.ReadFile(protected)
			if err != nil || string(b) != privateSentinel {
				t.Fatal("unrelated replacement/entry was removed", err)
			}
			if strings.Contains(w.out.String(), "Prepared native") {
				t.Fatal("stale success was logged")
			}
		})
	}
}

func TestNativeDescriptorCompilerAndProbeSurviveDirectoryMoves(t *testing.T) {
	nativeExportAvailable(t)
	if !goVersionAtLeast(runtime.Version(), minGoMajor, minGoMinor) {
		t.Fatal("native plumbing test requires Go 1.26+")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	original, foreign := filepath.Join(base, "owned"), filepath.Join(base, "foreign")
	mkdir(t, original, 0700)
	mkdir(t, foreign, 0700)
	put(t, filepath.Join(original, "marker"), []byte("owned"), 0600)
	put(t, filepath.Join(foreign, "marker"), []byte(privateSentinel), 0600)
	foreignScript := []byte("#!/bin/sh\nprintf foreign > foreign-executed\n")
	put(t, filepath.Join(foreign, "aid"), foreignScript, 0700)
	file, err := os.OpenFile(filepath.Join(original, "aid"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	directory, err := os.Open(original)
	if err != nil {
		t.Fatal(err)
	}
	defer directory.Close()
	source := filepath.Join(base, "main.go")
	program := `package main
import("fmt";"os";"strings";"time")
func main(){b,e:=os.ReadFile("marker");if e!=nil{os.Exit(9)};switch string(b){case "flood":fmt.Print(strings.Repeat("bounded-output-",2048));case "stderr":fmt.Fprint(os.Stderr,strings.Repeat("bounded-error-",2048));case "timeout":time.Sleep(time.Minute);case "exit":fmt.Fprint(os.Stderr,"synthetic-private-content-must-never-appear");os.Exit(7);default:fmt.Println(string(b))}}
`
	put(t, source, []byte(program), 0600)
	if err := os.Rename(original, original+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(foreign, original); err != nil {
		t.Fatal(err)
	}
	cache := os.Getenv("GOCACHE")
	if !filepath.IsAbs(cache) {
		cache = filepath.Join(base, "cache")
	}
	env := []string{"PATH=/usr/bin:/bin", "HOME=" + base, "GOENV=off", "GOWORK=off", "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local", "GOCACHE=" + cache, "GOMODCACHE=" + filepath.Join(base, "modules"), "GOOS=darwin", "GOARCH=" + runtime.GOARCH, "CGO_ENABLED=0"}
	result := runCommand(context.Background(), Command{Binary: filepath.Join(runtime.GOROOT(), "bin/go"), Args: []string{"build", "-mod=readonly", "-trimpath", "-o", "/dev/fd/3", source}, Env: env, Dir: base, ExtraFiles: []*os.File{file}, Timeout: time.Minute})
	if !success(result) {
		t.Fatal("pinned compiler cannot write the inherited regular-file output", commandFailure("compiler", result))
	}
	if err := file.Chmod(0700); err != nil {
		t.Fatal(err)
	}
	if err := file.Sync(); err != nil {
		t.Fatal(err)
	}
	image, err := macho.NewFile(file)
	if err != nil {
		t.Fatal("compiler did not write native bytes to held output", err)
	}
	image.Close()
	for _, mode := range []string{"owned", "flood", "stderr", "timeout", "exit"} {
		if err := os.WriteFile(filepath.Join(original+"-moved", "marker"), []byte(mode), 0600); err != nil {
			t.Fatal(err)
		}
		probe := Command{Binary: filepath.Join(original, "aid"), Args: []string{"version"}, Env: []string{"PATH=/nonexistent", "HOME=" + base}, Dir: "/", Directory: directory, Executable: file, Timeout: answeringFixtureWait}
		if mode == "timeout" {
			probe.Timeout = 50 * time.Millisecond
		}
		start := time.Now()
		r := runCommand(context.Background(), probe)
		if time.Since(start) > probe.Timeout+2*time.Second || len(r.Stdout) > ProbeLimit || len(r.Stderr) > ProbeLimit {
			t.Fatal("anchored native probe exceeded its time/output bound", mode)
		}
		switch mode {
		case "owned":
			if !success(r) || r.Stdout != "owned\n" || r.Stderr != "" {
				t.Fatal("probe followed replacement rather than held cwd", r.Code, r.Err)
			}
		case "exit":
			if r.Code != 7 || r.Err != nil || strings.Contains(commandFailure("native fixture", r).Error(), privateSentinel) {
				t.Fatal("native exit/raw-output handling changed")
			}
		default:
			if r.Err == nil {
				t.Fatal("unbounded native fixture accepted", mode)
			}
		}
	}
	if exists(filepath.Join(foreign, "foreign-executed")) {
		t.Fatal("native probe executed replacement")
	}
	b, err := os.ReadFile(filepath.Join(foreign, "marker"))
	if err != nil || string(b) != privateSentinel {
		t.Fatal("foreign cwd data changed", err)
	}
	if err := os.Rename(filepath.Join(original+"-moved", "aid"), filepath.Join(original+"-moved", "aid-original")); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(original+"-moved", "aid"), foreignScript, 0700)
	r := runCommand(context.Background(), Command{Binary: filepath.Join(original, "aid"), Args: []string{"version"}, Directory: directory, Executable: file, Timeout: time.Second})
	if r.Err == nil || exists(filepath.Join(original+"-moved", "foreign-executed")) {
		t.Fatal("changed executable identity was launched")
	}
	// The original descriptor remains a readable native object after every move.
	if _, err := io.Copy(io.Discard, io.NewSectionReader(file, 0, binaryLimit)); err != nil {
		t.Fatal(err)
	}
	if after, err := os.Getwd(); err != nil || after != cwd {
		t.Fatal("native child launch changed the parent working directory", err)
	}
}

func TestBundleMetadataIsBoundToManifestAndModules(t *testing.T) {
	for _, scenario := range []string{"engine string", "engine commit", "validator", "wrong module", "missing module", "proof mismatch", "proof duplicate", "capability mismatch", "label version", "manifest mode", "directory mode", "unsupported arch"} {
		t.Run(scenario, func(t *testing.T) {
			w := newWorld(t)
			bundle := w.bundle(revA)
			var m Manifest
			if err := json.Unmarshal(w.bytes(filepath.Join(bundle, "manifest.json")), &m); err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "engine string":
				m.Provenance.CatalogueEngine = "arbitrary-nonempty"
			case "engine commit":
				m.Provenance.CatalogueEngine = strings.Replace(m.Provenance.CatalogueEngine, buildinfo.ReadCatalogue().OwnerRevision, revB, 1)
			case "validator":
				m.Provenance.SchemaValidator = "github.com/santhosh-tekuri/jsonschema/v6@v6.0.2"
			case "wrong module", "missing module":
				w.h.BuildModules = func(string) (map[string]string, error) {
					modules := map[string]string{validatorModule: validatorVersion}
					if scenario == "wrong module" {
						modules[validatorModule] = "replaced"
					}
					if scenario == "missing module" {
						delete(modules, validatorModule)
					}
					return modules, nil
				}
			case "unsupported arch":
				w.h.Arch = "riscv64"
			}
			b, _ := json.Marshal(m)
			if err := os.WriteFile(filepath.Join(bundle, "manifest.json"), b, 0644); err != nil {
				t.Fatal(err)
			}
			if scenario == "manifest mode" {
				os.Chmod(filepath.Join(bundle, "manifest.json"), 0664)
			}
			if scenario == "directory mode" {
				os.Chmod(filepath.Join(bundle, "bin"), 0775)
			}
			run := w.h.Run
			w.h.Run = func(ctx context.Context, c Command) Result {
				if c.Args[0] == "provenance" && scenario == "proof mismatch" {
					return Result{Stdout: `{}`}
				}
				if c.Args[0] == "provenance" && scenario == "proof duplicate" {
					return Result{Stdout: `{"schema":"wrong","schema":"aid.catalogue-provenance/1"}`}
				}
				if c.Args[0] == "capabilities" && scenario == "capability mismatch" {
					r := run(ctx, c)
					r.Stdout = strings.Replace(r.Stdout, `"external"`, `"bundled"`, 1)
					return r
				}
				if c.Args[0] == "version" && scenario == "label version" {
					return Result{Stdout: "9.9.9 · " + revA[:12]}
				}
				return run(ctx, c)
			}
			if _, err := w.op.verifyBundle(context.Background(), bundle); err == nil {
				t.Fatal("metadata mismatch accepted")
			}
		})
	}
}

func TestLegacyInstalledSourceMarkersAreNotExternalInput(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := newWorld(t)
	w.install()
	s := w.spec(Dashboard)
	var m Manifest
	if err := json.Unmarshal(w.bytes(filepath.Join(s.Release, "manifest.json")), &m); err != nil {
		t.Fatal(err)
	}
	m.Provenance.CatalogueEngine = sourceCatalogueProvenance
	m.Provenance.SchemaValidator = sourceSchemaProvenance
	b, _ := json.Marshal(m)
	put(t, filepath.Join(s.Release, "manifest.json"), b, 0600)
	if err := w.op.verifyInstalledRelease(context.Background(), s); err != nil {
		t.Fatal("old installed source release lost rollback trust", err)
	}
	if _, err := w.op.verifyBundle(context.Background(), s.Release); err == nil {
		t.Fatal("legacy marker accepted as bundle")
	}
	if err := w.update(Dashboard); err != nil {
		t.Fatal(err)
	}
	if err := w.runOpts(Options{Command: "rollback", Job: Dashboard}); err != nil {
		t.Fatal("old source rollback failed", err)
	}
}

func TestPreparedAndSourceActivationParityRetainsOperatorWithoutOptionalTools(t *testing.T) {
	nativeExportAvailable(t)
	source := newWorld(t)
	sourceFixture(t, source)
	output := filepath.Join(source.base, "download")
	if err := source.op.Prepare(context.Background(), output); err != nil {
		t.Fatal(err)
	}
	prepared := source.bytes(filepath.Join(output, "manifest.json"))
	if err := source.runOpts(Options{Command: "install", Source: true, Path: source.tools, PathSet: true, Mode: "none", NoTailscale: true}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(prepared, source.bytes(filepath.Join(source.spec(Dashboard).Release, "manifest.json"))) {
		t.Fatal("source activation and prepared payload differ")
	}
	target := newWorld(t)
	if err := os.RemoveAll(target.h.Root); err != nil {
		t.Fatal(err)
	}
	target.h.SourceRootVerified = false
	// Empty, owned PATH is valid. It contains no Python, Node, Go, compiler,
	// Git or Tower. Target operations use only bounded release binary probes.
	for _, name := range []string{"python3", "git", "tailscale"} {
		if err := os.Remove(filepath.Join(target.tools, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := target.runOpts(Options{Command: "install", Bundle: output, Path: target.tools, PathSet: true, Mode: "none", NoTailscale: true}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(prepared, target.bytes(filepath.Join(target.spec(Dashboard).Release, "manifest.json"))) {
		t.Fatal("bundle activation changed manifest")
	}
	if err := os.RemoveAll(output); err != nil {
		t.Fatal(err)
	}
	if err := target.update(Dashboard); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(target.base, "bundle-"+revB[:12])); err != nil {
		t.Fatal(err)
	}
	if err := target.runOpts(Options{Command: "status", JSON: true}); err != nil {
		t.Fatal(err)
	}
	if err := target.runOpts(Options{Command: "rollback", Job: Dashboard}); err != nil {
		t.Fatal(err)
	}
	if err := target.op.prune(); err != nil {
		t.Fatal(err)
	}
	if err := target.runOpts(Options{Command: "remove"}); err != nil {
		t.Fatal(err)
	}
	operator := filepath.Join(target.h.Paths.Runtime, "operator", "aid")
	if err := target.op.version(context.Background(), operator, revB[:12]); err != nil {
		t.Fatal("retained operator lost after pruning or download removal", err)
	}
	if !exists(operator+".previous") || !bytes.Equal(target.bytes(filepath.Join(target.h.Paths.State, "auth.token")), []byte(privateSentinel)) {
		t.Fatal("retention or state changed")
	}
	for _, c := range target.calls {
		if strings.HasPrefix(c, "build ") || strings.HasPrefix(c, "git ") || c == "collector help" {
			t.Fatal("target required optional contributor tools", c)
		}
	}
}

func TestNativeExclusiveRenameNeverOverwritesEmptyDestination(t *testing.T) {
	nativeExportAvailable(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mkdir(t, filepath.Join(dir, "stage"), 0700)
	mkdir(t, filepath.Join(dir, "output"), 0755)
	before, err := os.Stat(filepath.Join(dir, "output"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := exclusiveRename(d, "stage", "output"); err == nil {
		t.Fatal("empty destination overwritten")
	}
	after, err := os.Stat(filepath.Join(dir, "output"))
	if err != nil || !os.SameFile(before, after) || !exists(filepath.Join(dir, "stage")) {
		t.Fatal("rename refusal changed directory identity")
	}
}

func TestSourceCapabilityAgreementRequiresEveryNativeHeaderFirst(t *testing.T) {
	nativeExportAvailable(t)
	for _, scenario := range []string{"header", "disagreement"} {
		t.Run(scenario, func(t *testing.T) {
			w := newWorld(t)
			sourceFixture(t, w)
			run := w.h.Run
			probes := 0
			w.h.Run = func(ctx context.Context, c Command) Result {
				result := run(ctx, c)
				if c.Binary == filepath.Join(w.h.Root, "scripts/go.sh") && strings.HasSuffix(c.Args[len(c.Args)-1], "/aid-control") && scenario == "header" {
					if len(c.ExtraFiles) != 1 {
						t.Fatal("compiler output is not held")
					}
					if _, err := c.ExtraFiles[0].WriteAt([]byte{7}, 4); err != nil {
						t.Fatal(err)
					}
				}
				if slices.Contains([]string{"version", "provenance", "capabilities"}, c.Args[0]) {
					probes++
				}
				if c.Args[0] == "capabilities" && filepath.Base(c.Binary) == "aid" && scenario == "disagreement" {
					result.Stdout = strings.Replace(result.Stdout, `"definitionVersions":[1,2]`, `"definitionVersions":[1]`, 1)
				}
				return result
			}
			output := filepath.Join(w.base, "output")
			if err := w.op.Prepare(context.Background(), output); err == nil || exists(output) {
				t.Fatal("unsupported source capability/header was exported", err)
			}
			if scenario == "header" && probes != 0 {
				t.Fatal("source metadata executed before checking all native headers")
			}
			if scenario == "disagreement" && probes == 0 {
				t.Fatal("capability agreement was not tested")
			}
		})
	}
}

// Optional contributor check against explicit, privately built native payloads.
// It executes metadata commands only. A dirty build stays dirty and is never
// installed or passed off as the parent's clean-main bundle acceptance.
func TestNativeReleaseBinaryMetadata(t *testing.T) {
	dir := os.Getenv("AID_R1_NATIVE_BINARIES")
	if dir == "" {
		t.Skip("explicit native payload fixture directory was not supplied")
	}
	if runtime.GOOS != "darwin" {
		t.Skip("native Mach-O execution requires macOS")
	}
	directory, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer directory.Close()
	for _, name := range nativeBinaries {
		binary := filepath.Join(dir, name)
		modules, err := readBuildModules(binary)
		if err != nil || modules == nil || name != "agent-artifacts" && modules[validatorModule] != validatorVersion {
			t.Fatal("actual binary module proof", name, modules, err)
		}
		image, err := macho.Open(binary)
		if err != nil {
			t.Fatal(err)
		}
		cpu := macho.CpuArm64
		if runtime.GOARCH == "amd64" {
			cpu = macho.CpuAmd64
		}
		if image.Cpu != cpu || image.Type != macho.TypeExec {
			t.Fatal("actual binary has wrong native architecture")
		}
		image.Close()
		executable, err := os.Open(binary)
		if err != nil {
			t.Fatal(err)
		}
		defer executable.Close()
		for _, anchored := range []bool{false, true} {
			for _, command := range artifactMetadataCommands(name) {
				probe := Command{Binary: binary, Args: []string{command}, Env: []string{"PATH=/nonexistent", "HOME=" + dir}, Dir: dir, Timeout: probeTimeout}
				if anchored {
					probe.Directory = directory
					probe.Executable = executable
				}
				r := runCommand(context.Background(), probe)
				if !success(r) || r.Stderr != "" {
					t.Fatal("actual metadata probe required optional tools", name, command)
				}
				switch command {
				case "provenance":
					var p buildinfo.CatalogueInfo
					if strictJSON([]byte(r.Stdout), &p) != nil || p != buildinfo.ReadCatalogue() {
						t.Fatal("actual immutable proof drift", name)
					}
				case "capabilities":
					var c Capabilities
					if strictJSON([]byte(r.Stdout), &c) != nil || c.Binary != name || !slices.Equal(c.DefinitionVersions, []int{1, 2, 3, 4}) || !slices.Equal(c.CatalogueModes, []string{"none", "external", "bundled"}) {
						t.Fatal("actual capabilities drift", name)
					}
				case "version":
					if !strings.HasPrefix(r.Stdout, buildinfo.Read().Version+" · ") {
						t.Fatal("actual build label unavailable", name)
					}
				}
			}
		}
	}
	// Exercise actual immutable module evidence and execution from the same
	// private-copy route used for external/installed release verification.
	w := newWorld(t)
	w.h.Run = runCommand
	// Supplied native directories contain the binaries directly, unlike bundles.
	// Give this fixture the normal bin shape without changing the supplied input.
	fixture := filepath.Join(w.base, "native-input")
	for _, name := range nativeBinaries {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		put(t, filepath.Join(fixture, "bin", name), data, 0700)
	}
	input, closeInput, err := w.op.openReleaseInput(fixture, []string{"bin/aid", "bin/dashboard", "bin/aid-control", "bin/agent-artifacts"})
	if err != nil {
		t.Fatal(err)
	}
	defer closeInput()
	var files []ManifestFile
	for _, name := range nativeBinaries {
		data, err := input.read("bin/"+name, binaryLimit, w.h.Account.UID)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, ManifestFile{Path: "bin/" + name, SHA256: sha(data), Size: int64(len(data))})
	}
	probes, closeProbes, err := w.op.snapshotBinaries(context.Background(), input, files)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := closeProbes(); err != nil {
			t.Error(err)
		}
	}()
	for _, name := range nativeBinaries {
		view := releaseAccess{stage: input, untrusted: true, probes: probes}
		modules, err := readBuildModules(view.modulePath(name))
		if err != nil || modules == nil || name != "agent-artifacts" && modules[validatorModule] != validatorVersion {
			t.Fatal("actual copied module proof", name, err)
		}
		for _, command := range artifactMetadataCommands(name) {
			r := probes.commandEnv(context.Background(), w.op, name, command, []string{"PATH=/nonexistent", "HOME=" + w.h.Account.Home})
			if !success(r) || r.Stderr != "" {
				t.Fatal("actual private-copy native metadata failed", name, command, r.Err)
			}
		}
	}
}

// The coordinator supplies clean-main bundles after reviewed landing. Only
// copied downloads and a synthetic account are changed. Metadata executes the
// actual native payloads; launchd, readiness, receipts and Hold remain injected.
func TestNativePreparedBundleTargetLifecycle(t *testing.T) {
	current := os.Getenv("AID_R1_PREPARED_BUNDLE")
	if current == "" {
		t.Skip("parent clean-main prepared bundle was not supplied")
	}
	if runtime.GOOS != "darwin" {
		t.Skip("native target execution requires macOS")
	}
	w := newWorld(t)
	w.h.BuildModules = readBuildModules
	run := w.h.Run
	w.h.Run = func(ctx context.Context, c Command) Result {
		if len(c.Args) == 1 && slices.Contains([]string{"version", "provenance", "capabilities"}, c.Args[0]) {
			c.Env = []string{"PATH=/nonexistent", "HOME=" + w.h.Account.Home}
			return runCommand(ctx, c)
		}
		return run(ctx, c)
	}
	copyBundle := func(source, name string) (string, Manifest) {
		t.Helper()
		m, err := w.op.verifyBundle(context.Background(), source)
		if err != nil {
			t.Fatal("explicit native bundle refused", err)
		}
		root := filepath.Join(w.base, name)
		mkdir(t, root, 0700)
		for _, f := range append(slices.Clone(m.Files), ManifestFile{Path: "manifest.json", Mode: "0644"}) {
			data, err := os.ReadFile(filepath.Join(source, f.Path))
			if err != nil {
				t.Fatal(err)
			}
			perm := os.FileMode(0644)
			if f.Mode == "0755" {
				perm = 0755
			}
			put(t, filepath.Join(root, f.Path), data, perm)
		}
		for _, dir := range artifactPayloadDirectories(m) {
			if err := os.Chmod(filepath.Join(root, dir), 0755); err != nil {
				t.Fatal(err)
			}
		}
		return root, m
	}
	currentCopy, currentManifest := copyBundle(current, "current-download")
	if slices.Contains(currentManifest.Capabilities.DefinitionVersions, 4) {
		w.stubSocketReadiness()
	}
	initialToken := w.bytes(filepath.Join(w.h.Paths.State, "auth.token"))
	if !currentManifest.nativeArtifacts() {
		t.Fatal("G2 native lifecycle requires a four-binary current bundle")
	}
	initial, initialManifest := currentCopy, currentManifest
	previous := os.Getenv("AID_R1_PREVIOUS_BUNDLE")
	if previous == "" {
		t.Skip("legacy bundle not supplied; legacy-to-native rollback acceptance is unverified")
	}
	if previous != "" {
		initial, initialManifest = copyBundle(previous, "previous-download")
		if initialManifest.nativeArtifacts() {
			t.Fatal("G2 lifecycle requires a retained legacy three-binary bundle")
		}
		if initialManifest.Revision == currentManifest.Revision {
			t.Fatal("native update fixture needs distinct clean revisions")
		}
	}
	if err := os.RemoveAll(w.h.Root); err != nil {
		t.Fatal(err)
	}
	w.h.SourceRootVerified = false
	for _, name := range []string{"python3", "git", "tailscale"} {
		if err := os.Remove(filepath.Join(w.tools, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.runOpts(Options{Command: "install", Bundle: initial, Path: w.tools, PathSet: true, Mode: "none", NoTailscale: true}); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(initial); err != nil {
		t.Fatal(err)
	}
	if previous != "" {
		w.time = w.time.Add(2 * time.Second)
		if err := w.runOpts(Options{Command: "update", Job: Dashboard, Bundle: currentCopy}); err != nil {
			t.Fatal(err)
		}
		entry := w.bytes(artifactEntryPath(w))
		w.time = w.time.Add(time.Second)
		if err := w.runOpts(Options{Command: "update", Job: Control, Bundle: currentCopy}); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(entry, w.bytes(artifactEntryPath(w))) || exists(artifactEntryPath(w)+".previous") {
			t.Fatal("control-only native update promoted standalone CLI")
		}
		if err := os.RemoveAll(currentCopy); err != nil {
			t.Fatal(err)
		}
		if err := w.runOpts(Options{Command: "rollback", Job: Dashboard}); err != nil {
			t.Fatal(err)
		}
		if w.spec(Dashboard).Revision() != initialManifest.Revision[:12] {
			t.Fatal("native rollback did not restore previous payload")
		}
	} else {
		t.Log("second clean revision not supplied; native update/rollback acceptance remains pending")
	}
	if err := w.runOpts(Options{Command: "status", JSON: true}); err != nil {
		t.Fatal(err)
	}
	if err := w.op.prune(); err != nil {
		t.Fatal(err)
	}
	if err := w.runOpts(Options{Command: "remove"}); err != nil {
		t.Fatal(err)
	}
	// The synthetic jobs are stopped. Remove recovery references and prove the
	// native release itself can be pruned without breaking the stable CLI.
	for _, job := range jobs {
		if exists(w.h.Paths.Previous(job)) {
			if err := os.Remove(w.h.Paths.Previous(job)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.op.prune(); err != nil {
		t.Fatal(err)
	}
	remaining, err := os.ReadDir(w.h.Paths.Releases())
	if err != nil || len(remaining) != 0 {
		t.Fatal("unreferenced releases retained", err)
	}
	artifactOldStateReplay(t, w, artifactEntryPath(w))
	if err := w.op.version(context.Background(), filepath.Join(w.h.Paths.Runtime, "operator", "aid"), currentManifest.Revision[:12]); err != nil {
		t.Fatal("native retained operator unavailable after downloads, pruning and remove", err)
	}
	if !bytes.Equal(w.bytes(filepath.Join(w.h.Paths.State, "auth.token")), initialToken) {
		t.Fatal("native bundle lifecycle changed private state")
	}
	for _, c := range w.calls {
		if strings.HasPrefix(c, "build ") || strings.HasPrefix(c, "git ") || c == "collector help" {
			t.Fatal("native target required optional tools", c)
		}
	}
}

func TestContributorOutputExcludesAliasedDirectories(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "Source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(base, "alias")
	if err := os.Symlink(source, alias); err != nil {
		t.Fatal(err)
	}
	if !contributorPathsOverlap(source, filepath.Join(alias, "missing", "output")) {
		t.Fatal("export output overlaps the source through a directory alias")
	}
	if runtime.GOOS == "darwin" && !contributorPathsOverlap(source, filepath.Join(base, "source", "output")) {
		t.Fatal("case-variant output overlaps the source")
	}
}
