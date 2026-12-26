package production

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func link(t *testing.T, target, name string) {
	t.Helper()
	mkdir(t, filepath.Dir(name), 0755)
	if err := os.Symlink(target, name); err != nil {
		t.Fatal(err)
	}
}

// brew creates BASE/Cellar/tool/VERSION/bin and points BASE/opt/tool at it, as
// Homebrew does, and returns both spellings of the tool directory.
func brew(t *testing.T, base, version string) (stable, versioned string) {
	t.Helper()
	versioned = filepath.Join(base, "Cellar", "tool", version, "bin")
	mkdir(t, versioned, 0755)
	opt := filepath.Join(base, "opt", "tool")
	if err := os.RemoveAll(opt); err != nil {
		t.Fatal(err)
	}
	link(t, "../Cellar/tool/"+version, opt)
	return filepath.Join(opt, "bin"), versioned
}

func (w *world) pathIssues() (jobs [][]PathIssue, asJSON, text string) {
	w.t.Helper()
	w.out.Reset()
	if err := w.runOpts(Options{Command: "status", JSON: true}); err != nil {
		w.t.Fatal(err)
	}
	asJSON = w.out.String()
	var report Status
	if err := json.Unmarshal([]byte(asJSON), &report); err != nil {
		w.t.Fatal(err)
	}
	for _, job := range report.Jobs {
		jobs = append(jobs, job.PathIssues)
	}
	w.out.Reset()
	if err := w.runOpts(Options{Command: "status"}); err != nil {
		w.t.Fatal(err)
	}
	return jobs, asJSON, w.out.String()
}

func TestDeclaredPathSurvivesHomebrewUpgrade(t *testing.T) {
	requireNativeReleaseDirectory(t)
	for _, version := range []int{2, 4} {
		t.Run("definition v"+itoa(version), func(t *testing.T) { testHomebrewUpgrade(t, version) })
	}
}

func testHomebrewUpgrade(t *testing.T, version int) {
	w := newWorld(t)
	if version == 4 {
		w.selectedCapabilities, w.socketRevision = true, revA
		w.stubSocketReadiness()
	}
	stable, old := brew(t, w.base, "1.0")
	if err := w.runOpts(Options{Command: "install", Bundle: w.bundle(revA), Path: stable + "/:" + w.tools, PathSet: true, Mode: "none", NoTailscale: true}); err != nil {
		t.Fatal(err)
	}
	if got := w.spec(Dashboard).Version; got != version {
		t.Fatalf("dashboard definition v%d", got)
	}
	for _, j := range jobs {
		if got := w.spec(j).Env["PATH"]; got != stable+":"+w.tools {
			t.Fatalf("%s stored %q", j, got)
		}
	}

	_, current := brew(t, w.base, "2.0")
	if err := os.RemoveAll(filepath.Dir(old)); err != nil {
		t.Fatal(err)
	}
	issues, asJSON, text := w.pathIssues()
	if len(issues[0])+len(issues[1]) != 0 || strings.Contains(asJSON, "pathIssues") || strings.Contains(text, "PATH warnings") {
		t.Fatalf("upgrade reported as a problem: %s%s", asJSON, text)
	}

	if err := os.RemoveAll(filepath.Dir(current)); err != nil {
		t.Fatal(err)
	}
	issues, _, text = w.pathIssues()
	want := []PathIssue{{Entry: stable, Reason: "PATH entry does not exist"}}
	for i, j := range jobs {
		if !slices.Equal(issues[i], want) || !strings.Contains(text, string(j)+": PATH warnings: PATH entry does not exist: "+stable+"; run aid service restart "+string(j)+` --path "$PATH"`) {
			t.Fatalf("%s: missing entry not reported: %+v\n%s", j, issues[i], text)
		}
	}
}

func TestDeclaredPathPrefersStableHomebrewSpelling(t *testing.T) {
	w := newWorld(t)
	stable, versioned := brew(t, w.base, "1.0")
	for _, tc := range []struct{ list, want string }{
		{versioned + ":" + w.tools + ":" + stable, stable + ":" + w.tools},
		{stable + ":" + versioned + ":" + stable, stable},
		{versioned, versioned},
	} {
		w.out.Reset()
		got, err := w.op.declaredPath(tc.list)
		if err != nil || got != tc.want {
			t.Fatalf("%s: got %q, %v", tc.list, got, err)
		}
		warned := strings.Contains(w.out.String(), "Warning: "+versioned+" is versioned") && strings.Contains(w.out.String(), filepath.Join(w.base, "bin")+" or "+stable+" instead")
		if warned != (tc.want == versioned) {
			t.Fatalf("%s: unexpected warning state: %s", tc.list, w.out.String())
		}
	}
}

func TestUnsafeDeclaredPathIsRefusedByEveryOperation(t *testing.T) {
	requireNativeReleaseDirectory(t)
	for name, prepare := range map[string]func(*world, string) string{
		"link in world-writable directory": func(w *world, dir string) string {
			link(t, w.tools, filepath.Join(dir, "open", "bin"))
			mkdir(t, filepath.Join(dir, "open"), 0777)
			return filepath.Join(dir, "open", "bin")
		},
		"link below group-writable ancestor": func(w *world, dir string) string {
			link(t, w.tools, filepath.Join(dir, "shared", "own", "bin"))
			mkdir(t, filepath.Join(dir, "shared"), 0775)
			return filepath.Join(dir, "shared", "own", "bin")
		},
		"second link in world-writable directory": func(w *world, dir string) string {
			link(t, w.tools, filepath.Join(dir, "open", "bin"))
			mkdir(t, filepath.Join(dir, "open"), 0777)
			link(t, "open/bin", filepath.Join(dir, "bin"))
			return filepath.Join(dir, "bin")
		},
		"dangling link in world-writable directory": func(w *world, dir string) string {
			link(t, "missing", filepath.Join(dir, "open", "bin"))
			mkdir(t, filepath.Join(dir, "open"), 0777)
			return filepath.Join(dir, "open", "bin")
		},
		"link leaving a world-writable directory": func(w *world, dir string) string {
			mkdir(t, filepath.Join(dir, "open", "inner"), 0755)
			mkdir(t, filepath.Join(dir, "open"), 0777)
			mkdir(t, filepath.Join(dir, "real"), 0755)
			link(t, "open/inner/../../real", filepath.Join(dir, "bin"))
			return filepath.Join(dir, "bin")
		},
		"link into temporary directory": func(w *world, dir string) string {
			mkdir(t, filepath.Join(w.tmp, "bin"), 0755)
			link(t, filepath.Join(w.tmp, "bin"), filepath.Join(dir, "bin"))
			return filepath.Join(dir, "bin")
		},
		"dangling link into runtime": func(w *world, dir string) string {
			link(t, filepath.Join(w.h.Paths.Runtime, "missing", "bin"), filepath.Join(dir, "bin"))
			return filepath.Join(dir, "bin")
		},
		"link through a file": func(w *world, dir string) string {
			put(t, filepath.Join(dir, "file"), []byte("x"), 0644)
			mkdir(t, filepath.Join(dir, "real"), 0755)
			link(t, "file/../real", filepath.Join(dir, "bin"))
			return filepath.Join(dir, "bin")
		},
		"link through temporary directory": func(w *world, dir string) string {
			link(t, w.tools, filepath.Join(w.tmp, "hop"))
			if err := os.Chmod(w.tmp, 0700); err != nil {
				t.Fatal(err)
			}
			link(t, filepath.Join(w.tmp, "hop"), filepath.Join(dir, "bin"))
			return filepath.Join(dir, "bin")
		},
		"link out of temporary directory": func(w *world, dir string) string {
			link(t, w.tools, filepath.Join(w.tmp, "bin"))
			if err := os.Chmod(w.tmp, 0700); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(w.tmp, "bin")
		},
		"link into runtime": func(w *world, dir string) string {
			link(t, w.h.Paths.Runtime, filepath.Join(dir, "bin"))
			return filepath.Join(dir, "bin")
		},
		"link into checkout": func(w *world, dir string) string {
			link(t, w.h.Root, filepath.Join(dir, "bin"))
			return filepath.Join(dir, "bin")
		},
		"world-writable target": func(w *world, dir string) string {
			mkdir(t, filepath.Join(dir, "target"), 0777)
			link(t, "target", filepath.Join(dir, "bin"))
			return filepath.Join(dir, "bin")
		},
		"cycle": func(w *world, dir string) string {
			link(t, "b", filepath.Join(dir, "a"))
			link(t, "a", filepath.Join(dir, "b"))
			return filepath.Join(dir, "a")
		},
		"parent segment": func(w *world, dir string) string {
			return w.tools + "/../tools"
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			dir := filepath.Join(w.base, "case")
			mkdir(t, dir, 0755)
			mkdir(t, w.h.Paths.Runtime, 0700)
			unsafe := prepare(w, dir) + ":" + w.tools
			bundle := w.bundle(revA)
			if err := w.runOpts(Options{Command: "install", Bundle: bundle, Path: unsafe, PathSet: true, Mode: "none", NoTailscale: true}); err == nil || !strings.Contains(err.Error(), "PATH entry") || w.launched() {
				t.Fatalf("install: %v", err)
			}
			w.install()
			before := w.bytes(w.h.Paths.Definition(Dashboard))
			for _, opts := range []Options{
				{Command: "update", Bundle: w.bundle(revB), Path: unsafe, PathSet: true},
				{Command: "restart", Job: Dashboard, Path: unsafe, PathSet: true},
			} {
				w.calls = nil
				if err := w.runOpts(opts); err == nil || !strings.Contains(err.Error(), "PATH entry") || w.launched() {
					t.Fatalf("%s: %v", opts.Command, err)
				}
			}
			if string(before) != string(w.bytes(w.h.Paths.Definition(Dashboard))) {
				t.Fatal("refused operation changed the definition")
			}
		})
	}
}

// The target belongs to root and is fine; the link and its directory do not
// belong to the inspected account.
func TestSymlinkOfAnotherAccountIsUnsafe(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	link(t, "/usr/bin", filepath.Join(base, "bin"))
	got := InspectDeclaredPath(filepath.Join(base, "bin")+":/usr/bin", os.Getuid()+1, nil)
	if len(got.Issues) != 1 || !strings.Contains(got.Issues[0].Reason, "another account could replace") || got.Sanitized != "/usr/bin" {
		t.Fatalf("foreign symlink accepted: %+v", got)
	}
}

func TestStartupPathReportsMissingAndRemovesUnsafeEntries(t *testing.T) {
	w := newWorld(t)
	stable, _ := brew(t, w.base, "1.0")
	missing := filepath.Join(w.base, "gone", "bin")
	open := filepath.Join(w.base, "open")
	mkdir(t, open, 0777)
	// Only this account can write to the temporary directory, so nothing but the
	// forbidden root rejects the dangling link (including one with trailing "..").
	dangling := filepath.Join(w.base, "dangling")
	link(t, filepath.Join(w.tmp, "gone", "bin"), dangling)
	escaping := filepath.Join(w.base, "escaping")
	link(t, filepath.Join(w.tmp, "gone")+"/../../../usr/bin", escaping)
	list := strings.Join([]string{stable, missing, open, filepath.Join(open, "gone"), dangling, escaping, "", w.tools}, ":")
	var lines []string
	record := func(line string) { lines = append(lines, line) }

	if got, want := w.h.startupPath(list, record), strings.Join([]string{stable, missing, w.tools}, ":"); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	want := []string{
		"Warning: PATH entry does not exist: " + missing,
		"Warning: PATH entry is world-writable: " + open + " (ignored)",
		"Warning: PATH entry does not exist: " + filepath.Join(open, "gone") + " (ignored)",
		"Warning: PATH entry is inside the checkout, runtime or a temporary directory: " + dangling + " (ignored)",
		"Warning: PATH entry is inside the checkout, runtime or a temporary directory: " + escaping + " (ignored)",
		"Warning: empty PATH entry (ignored)",
	}
	if !slices.Equal(lines, want) {
		t.Fatalf("unexpected log: %q", lines)
	}

	// A link repointed after installation is no longer searched.
	if err := os.Remove(filepath.Join(w.base, "opt", "tool")); err != nil {
		t.Fatal(err)
	}
	mkdir(t, filepath.Join(open, "bin"), 0777)
	link(t, open, filepath.Join(w.base, "opt", "tool"))
	if got := w.h.startupPath(stable+":"+w.tools, record); got != w.tools {
		t.Fatalf("repointed link kept: %q", got)
	}
}

func TestStartupTailscaleIgnoresRepointedLink(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := newWorld(t)
	stable, versioned := brew(t, w.base, "1.0")
	put(t, filepath.Join(versioned, "tailscale"), []byte("synthetic"), 0755)
	if err := os.Remove(filepath.Join(w.tools, "tailscale")); err != nil {
		t.Fatal(err)
	}
	if err := w.runOpts(Options{Command: "install", Bundle: w.bundle(revA), Path: stable + ":" + w.tools, PathSet: true, Mode: "none"}); err != nil {
		t.Fatal(err)
	}
	spec := w.spec(Dashboard)
	if spec.Tailscale != filepath.Join(stable, "tailscale") {
		t.Fatalf("discovered %q", spec.Tailscale)
	}
	var lines []string
	start := func() string {
		lines = nil
		record := func(line string) { lines = append(lines, line) }
		return w.h.startupTailscale(spec.Tailscale, w.h.startupPath(spec.Env["PATH"], record), record)
	}
	if got := start(); got != spec.Tailscale || len(lines) != 0 {
		t.Fatalf("safe CLI: %q %q", got, lines)
	}

	open := filepath.Join(w.base, "open")
	put(t, filepath.Join(open, "bin", "tailscale"), []byte("planted"), 0755)
	mkdir(t, open, 0777)
	mkdir(t, filepath.Join(open, "bin"), 0777)
	opt := filepath.Join(w.base, "opt", "tool")
	if err := os.Remove(opt); err != nil {
		t.Fatal(err)
	}
	link(t, open, opt)
	if got := start(); got != os.DevNull || executable(got) || len(lines) != 2 || !strings.Contains(lines[1], "Warning: Tailscale CLI ") {
		t.Fatalf("repointed CLI: %q %q", got, lines)
	}

	// The PATH directory is safe, but its link leads to the same tool.
	leaf := filepath.Join(w.tools, "tailscale")
	link(t, filepath.Join(open, "bin", "tailscale"), leaf)
	if got := start(); got != os.DevNull {
		t.Fatalf("PATH search returned the unsafe tool: %q", got)
	}
	// A symlinked application fallback must be rejected, matching install.
	app := filepath.Join(w.base, "app", "Tailscale")
	put(t, app, []byte("synthetic"), 0755)
	appLink := filepath.Join(w.base, "app-link", "Tailscale")
	link(t, app, appLink)
	w.h.TailscaleApplication = appLink
	if got := start(); got != os.DevNull {
		t.Fatalf("symlinked application fallback accepted: %q", got)
	}
	w.h.TailscaleApplication = app
	if got := start(); got != app {
		t.Fatalf("no fallback to the application: %q", got)
	}
}

func TestCellarAlternative(t *testing.T) {
	for path, want := range map[string]string{
		"/opt/homebrew/Cellar/ddev/1.25.5/bin":      "/opt/homebrew/bin or /opt/homebrew/opt/ddev/bin",
		"/usr/local/Cellar/unbound/1.2/sbin":        "/usr/local/sbin or /usr/local/opt/unbound/sbin",
		"/opt/homebrew/Cellar/gnu-sed/4/libexec/gn": "/opt/homebrew/opt/gnu-sed/libexec/gn",
		"/opt/homebrew/Cellar/ddev/1.25.5":          "/opt/homebrew/opt/ddev",
		"/opt/homebrew/Cellar/ddev":                 "",
		"/opt/homebrew/Cellar":                      "",
		"/Cellar/ddev/1.25.5/bin":                   "",
		"/opt/homebrew/opt/ddev/bin":                "",
	} {
		if got := cellarAlternative(path); got != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
}

func TestApplicationsDirectoryKeepsItsDefaultMode(t *testing.T) {
	info, err := os.Lstat("/Applications")
	if err != nil {
		t.Skip("macOS only")
	}
	if got, _ := owner(info); got != 0 || info.Mode().Perm() != 0775 {
		t.Skip("not the default /Applications")
	}
	if replaceable("/Applications/Synthetic.app/bin", os.Getuid()) {
		t.Fatal("standard /Applications treated as replaceable")
	}
}

func TestCheckStartupPathScrubsTheEnvironment(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("the root account is not checked")
	}
	open := filepath.Join(t.TempDir(), "open")
	mkdir(t, open, 0777)
	t.Setenv("PATH", "/usr/bin:/nonexistent-aid-path:"+open+":/bin")
	var lines []string
	CheckStartupPath(func(line string) { lines = append(lines, line) })
	if got := os.Getenv("PATH"); got != "/usr/bin:/nonexistent-aid-path:/bin" || len(lines) != 2 {
		t.Fatalf("PATH %q, log %q", got, lines)
	}
}

// An upgrade can point two declared entries at one directory. That is still
// the declared PATH; only a missing or unsafe entry blocks apply-setup.
func TestApplySetupAcceptsRepointedPathEntries(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := setupWorld(t, "external")
	stable, _ := brew(t, w.base, "1.0")
	alias := filepath.Join(w.base, "opt", "alias")
	link(t, w.tools, alias)
	for _, j := range jobs {
		if err := w.runOpts(Options{Command: "restart", Job: j, Path: stable + ":" + alias, PathSet: true}); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := w.apply(7); err == nil || !strings.Contains(err.Error(), "declared PATH no longer validates") {
		t.Fatalf("missing entry: %v", err)
	}
	link(t, stable, alias)
	if err := w.apply(7); err != nil {
		t.Fatal(err)
	}
	if got := w.spec(Control).Env["PATH"]; got != stable+":"+alias {
		t.Fatalf("PATH changed to %q", got)
	}
}
