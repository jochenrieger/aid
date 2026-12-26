package production

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
	"time"
)

// answeringFixtureWait is the deadline for a fixture that must answer or exit
// on its own. It matches the production probe deadline: the first exec of a
// freshly written fixture can take more than a second under full-suite and
// race load. Scenarios that test an expiring deadline keep their short ones.
const answeringFixtureWait = probeTimeout

// This authored helper models e53d0dd's command ordering: version returns
// immediately, but unknown commands resolve their default state directory
// before dispatch. Resolving that path does not open or initialize state.
func legacyControlHelper(t *testing.T, directory, revision string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("authored POSIX command fixture")
	}
	helper := filepath.Join(directory, "synthetic-legacy-control")
	script := `#!/bin/sh
command=$1
shift
if [ "$command" = version ]; then
  printf '0.9.0 · ` + revision + `\n'
  exit 0
fi
state_dir=
while [ "$#" -gt 0 ]; do
  case "$1" in
    --state-dir) state_dir=$2; shift 2 ;;
    *) exit 2 ;;
  esac
done
if [ -z "$state_dir" ]; then
  if [ -z "$HOME" ]; then
    printf '%s\n' 'aid-control: $HOME is not defined' >&2
    exit 1
  fi
  state_dir="$HOME/Library/Application Support/ai-dashboard"
fi
case "$command" in
  capabilities) /bin/cat "$0.usage" >&2; exit 2 ;;
  *) printf 'unexpected synthetic command\n' >&2; exit 99 ;;
esac
`
	put(t, helper, []byte(script), 0700)
	put(t, helper+".usage", []byte(legacyControlUsage), 0600)
	return helper
}

func TestLegacyControlCapabilitiesResolveDefaultStateBeforeDispatch(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := newWorld(t)
	w.install()
	s := w.spec(Control)
	helper := legacyControlHelper(t, w.base, s.Revision())
	// The old CLI's metadata command works without HOME, while an unknown
	// command fails before it can emit the exact legacy usage evidence.
	version := runCommand(context.Background(), Command{Binary: helper, Args: []string{"version"}, Env: []string{}, Dir: "/", Timeout: probeTimeout})
	if !success(version) || version.Stdout != "0.9.0 · "+s.Revision()+"\n" {
		t.Fatal("legacy version dispatch changed", version)
	}
	withoutHome := runCommand(context.Background(), Command{Binary: helper, Args: []string{"capabilities"}, Env: []string{}, Dir: "/", Timeout: probeTimeout})
	if withoutHome.Err != nil || withoutHome.Code != 1 || withoutHome.Stdout != "" || withoutHome.Stderr != "aid-control: $HOME is not defined\n" {
		t.Fatal("helper did not reproduce legacy default-state failure", withoutHome)
	}
	run := w.h.Run
	probes := 0
	w.h.Run = func(ctx context.Context, c Command) Result {
		if c.Binary != s.Binary(Control) {
			return run(ctx, c)
		}
		if len(c.Args) != 1 || c.Dir != "/" || c.Timeout != probeTimeout || c.StdoutLimit != 0 {
			t.Fatal("legacy probe changed its request or bounds", c)
		}
		switch c.Args[0] {
		case "version":
			if c.Env == nil || len(c.Env) != 0 {
				t.Fatal("version probe gained an environment", c)
			}
		case "capabilities":
			probes++
			if len(c.Env) != 1 || c.Env[0] != "HOME="+w.h.Account.Home {
				t.Fatal("capability probe did not use only verified account HOME", c)
			}
		default:
			t.Fatal("unexpected legacy command", c)
		}
		c.Binary = helper
		// This test deliberately substitutes its authored shell fixture, not
		// the production command's held native-copy directory/executable.
		c.Directory, c.Executable = nil, nil
		return runCommand(ctx, c)
	}
	// Neither a caller's ambient HOME nor an unvalidated definition HOME is
	// a source for this metadata-only request.
	s.Env["HOME"] = "/synthetic-untrusted-definition-home"
	c, e := w.op.probeCapabilities(context.Background(), Control, s)
	if e != nil || probes != 1 || c.Revision == nil || *c.Revision != s.Revision() || len(c.DefinitionVersions) != 1 || c.DefinitionVersions[0] != 1 || len(c.CatalogueModes) != 1 || c.CatalogueModes[0] != "external" || c.OptionalTailscale {
		t.Fatal("legacy capabilities not established", c, e)
	}
	if !bytes.Equal(w.bytes(filepath.Join(w.h.Paths.State, "installation.json")), []byte(privateSentinel)) {
		t.Fatal("metadata probe changed state")
	}
}

func TestHoldHelperBoundsOwnedChildAndRelease(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("authored POSIX helper fixtures")
	}
	for _, scenario := range []string{"silent", "held", "ignores EOF", "oversized", "unsafe", "missing"} {
		t.Run(scenario, func(t *testing.T) {
			base, e := filepath.EvalSymlinks(t.TempDir())
			if e != nil {
				t.Fatal(e)
			}
			helper := filepath.Join(base, "helper")
			script := "#!/bin/sh\n"
			switch scenario {
			case "silent":
				script += "read -r line\n"
			case "held":
				script += "printf 'held\\n'\nwhile read -r line; do :; done\n"
			case "ignores EOF":
				script += "printf 'held\\n'\nwhile :; do :; done\n"
			case "oversized":
				script += "printf '%0200d\\n' 0\n"
			case "unsafe":
				script += "printf 'not-held\\n'\n"
			case "missing":
				script += "printf 'missing\\n'\nexit 3\n"
			}
			put(t, helper, []byte(script), 0700)
			answerWait := answeringFixtureWait
			if scenario == "silent" {
				answerWait = time.Second
			}
			begin := time.Now()
			h := holdHelper(context.Background(), helper, "/synthetic/state", answerWait, 100*time.Millisecond)
			expected := map[string]string{"silent": "silent", "held": "held", "ignores EOF": "held", "oversized": "unsafe", "unsafe": "unsafe", "missing": "missing"}[scenario]
			if h.State != expected {
				t.Fatal(h.State, expected)
			}
			if h.State == "held" {
				if !h.Alive() {
					t.Fatal("held child already ended")
				}
				if e = h.Release(); e != nil {
					t.Fatal(e)
				}
				if h.Alive() {
					t.Fatal("child survived release")
				}
				if e = h.Release(); e != nil {
					t.Fatal("release not idempotent")
				}
			}
			if time.Since(begin) > answerWait+2*time.Second {
				t.Fatal("helper lifetime unbounded")
			}
		})
	}
}
func TestCommandOutputAndTimeoutBoundsNeverEchoRawOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("authored POSIX command fixtures")
	}
	base, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	for _, scenario := range []string{"stdout", "stderr", "timeout", "exit"} {
		t.Run(scenario, func(t *testing.T) {
			helper := filepath.Join(base, scenario)
			script := "#!/bin/sh\n"
			switch scenario {
			case "stdout":
				script += "printf '%020000d' 0\n"
			case "stderr":
				script += "printf '%020000d' 0 >&2\n"
			case "timeout":
				script += "read -r line\nwhile :; do :; done\n"
			case "exit":
				script += "printf 'synthetic-raw-error' >&2\nexit 7\n"
			}
			put(t, helper, []byte(script), 0700)
			timeout := answeringFixtureWait
			if scenario == "timeout" {
				timeout = 50 * time.Millisecond
			}
			result := runCommand(context.Background(), Command{Binary: helper, Args: []string{"fixture"}, Env: []string{}, Dir: "/", Timeout: timeout})
			if len(result.Stdout) > ProbeLimit || len(result.Stderr) > ProbeLimit {
				t.Fatal("output bound exceeded")
			}
			if scenario != "exit" && result.Err == nil {
				t.Fatal("bound failure not recorded")
			}
			if scenario == "exit" && (result.Code != 7 || result.Err != nil) {
				t.Fatal(result)
			}
			if strings.Contains(commandFailure("fixture", result).Error(), "synthetic-raw-error") {
				t.Fatal("raw output escaped")
			}
		})
	}
}

func TestControlStatusCapturesOnlyBoundedSyntheticHelperOutput(t *testing.T) {
	requireNativeReleaseDirectory(t)
	if runtime.GOOS == "windows" {
		t.Skip("authored POSIX command fixtures")
	}
	valid := indentedControlEnvelope(t, syntheticControlEnvelope(49))
	atLimit := valid + strings.Repeat(" ", ControlStatusLimit-len(valid))
	for _, scenario := range []struct {
		name, stdout, stderr string
		accepted             bool
	}{
		{"49 entries", valid, "", true},
		{"exact stdout boundary", atLimit, "", true},
		{"exceeded stdout boundary", atLimit + " ", "", false},
		{"truncated JSON", valid[:ProbeLimit], "", false},
		{"malformed JSON", valid + `{}`, "", false},
		{"exact stderr boundary", valid, strings.Repeat("x", ProbeLimit), true},
		{"exceeded stderr boundary", valid, strings.Repeat("x", ProbeLimit+1), false},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			w := newWorld(t)
			helper := filepath.Join(w.base, "synthetic-status-helper")
			put(t, helper, []byte("#!/bin/sh\n/bin/cat \"$0.stderr\" >&2\nexec /bin/cat \"$0.stdout\"\n"), 0700)
			put(t, helper+".stdout", []byte(scenario.stdout), 0600)
			put(t, helper+".stderr", []byte(scenario.stderr), 0600)
			var capture Result
			w.h.Run = func(ctx context.Context, c Command) Result {
				capture = runCommand(ctx, c)
				return capture
			}
			got := w.op.statusControl(context.Background(), helper)
			if len(capture.Stdout) > ControlStatusLimit || len(capture.Stderr) > ProbeLimit {
				t.Fatal("capture exceeded a byte bound")
			}
			if scenario.accepted {
				if got.Availability != "ok" || got.Epoch != "synthetic-epoch" || capture.Err != nil || capture.Code != 0 || capture.Stdout != scenario.stdout || capture.Stderr != scenario.stderr {
					t.Fatal("valid helper status was not captured and verified")
				}
			} else if got.Availability != "error" || got.Reason != "no verified answer" {
				t.Fatal("unverified helper status accepted", got)
			}
			if (len(scenario.stdout) > ControlStatusLimit || len(scenario.stderr) > ProbeLimit) && capture.Err == nil {
				t.Fatal("capture limit failure not recorded")
			}
		})
	}
}

func TestOrdinaryCommandsKeepProbeOutputLimit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("authored POSIX command fixtures")
	}
	w := newWorld(t)
	helper := filepath.Join(w.base, "synthetic-probe-helper")
	put(t, helper, []byte("#!/bin/sh\nexec /bin/cat \"$0.stdout\"\n"), 0700)
	for _, size := range []int{ProbeLimit, ProbeLimit + 1} {
		put(t, helper+".stdout", bytes.Repeat([]byte("x"), size), 0600)
		for _, command := range []string{"version", "capabilities", "--help", "shutdown"} {
			w.h.Run = func(ctx context.Context, c Command) Result {
				if c.StdoutLimit != 0 || c.Timeout != probeTimeout {
					t.Fatal("ordinary command received a status allowance or changed deadline", c)
				}
				return runCommand(ctx, c)
			}
			result := w.op.command(context.Background(), helper, command)
			if len(result.Stdout) > ProbeLimit || (size == ProbeLimit) != success(result) {
				t.Fatalf("%s did not retain the %d-byte probe bound", command, ProbeLimit)
			}
		}
	}
}
func TestOperationLocksStaleClaimsAndOwnedUnlock(t *testing.T) {
	if runtime.GOOS == "darwin" && !nativeExportSupported() {
		t.Skip("lock takeover requires a runtime directory with verified ACLs")
	}
	w := newWorld(t)
	if e := w.op.runtimeDirectory(true); e != nil {
		t.Fatal(e)
	}
	p := filepath.Join(w.h.Paths.Runtime, "operation.lock")
	put(t, p, []byte("9999\n"), 0600)
	mkdir(t, w.h.Paths.Stage(), 0700)
	put(t, filepath.Join(w.h.Paths.Stage(), "leftover"), []byte("temporary"), 0600)
	unlock, e := w.op.takeLock()
	if e != nil {
		t.Fatal(e)
	}
	if exists(w.h.Paths.Stage()) {
		t.Fatal("stale stage retained")
	}
	if _, e = w.op.takeLock(); e == nil {
		t.Fatal("live lock taken")
	}
	// A release must not remove another operator's lock record.
	put(t, p, []byte("8888\n"), 0600)
	unlock()
	if !exists(p) {
		t.Fatal("unlocked someone else's record")
	}
	put(t, p+".claim", []byte("7777\n"), 0600)
	if _, e = w.op.takeLock(); e == nil || !strings.Contains(e.Error(), "claim") {
		t.Fatal("leftover claim taken over", e)
	}
	os.Remove(p + ".claim")
	// The live check under claim must observe a competing takeover.
	calls := 0
	w.h.ProcessExists = func(pid int) bool {
		calls++
		if calls == 1 {
			put(t, p, []byte("6666\n"), 0600)
			return false
		}
		return pid == 6666
	}
	if _, e = w.op.takeLock(); e == nil || !bytes.Equal(w.bytes(p), []byte("6666\n")) {
		t.Fatal("competing live lock removed", e)
	}
}
func TestEnvironmentAndFilesystemBoundaries(t *testing.T) {
	for _, scenario := range []string{"relative path", "empty path entry", "writable path", "checkout path", "temporary path", "runtime path", "state symlink", "runtime symlink", "wrong state mode", "docker environment", "LANG fallback", "linked PATH", "linked temporary"} {
		t.Run(scenario, func(t *testing.T) {
			good := scenario == "LANG fallback" || scenario == "linked PATH" || scenario == "linked temporary" ||
				scenario == "empty path entry" || scenario == "docker environment"
			if good {
				requireNativeReleaseDirectory(t)
			}
			w := newWorld(t)
			opts := Options{Command: "install", Bundle: w.bundle(revA), Path: w.tools, PathSet: true, Mode: "none", NoTailscale: true}
			switch scenario {
			case "relative path":
				opts.Path = "relative"
			case "empty path entry":
				opts.Path = w.tools + ":"
			case "writable path":
				os.Chmod(w.tools, 0775)
			case "checkout path":
				opts.Path = w.h.Root
			case "temporary path":
				opts.Path = w.tmp
			case "runtime path":
				mkdir(t, w.h.Paths.Runtime, 0700)
				opts.Path = w.h.Paths.Runtime
			case "state symlink":
				os.RemoveAll(w.h.Paths.State)
				if e := os.Symlink(w.catalogue, w.h.Paths.State); e != nil {
					t.Fatal(e)
				}
			case "runtime symlink":
				if e := os.Symlink(w.catalogue, w.h.Paths.Runtime); e != nil {
					t.Fatal(e)
				}
			case "wrong state mode":
				os.Chmod(w.h.Paths.State, 0755)
			case "docker environment":
				w.h.Environment["DOCKER_CONTEXT"] = "colima"
			case "LANG fallback":
				w.h.Environment["LANG"] = "bad\nlocale"
			case "linked PATH":
				link := filepath.Join(w.base, "tools-link")
				if e := os.Symlink(w.tools, link); e != nil {
					t.Fatal(e)
				}
				opts.Path = link + ":" + w.tools
			case "linked temporary":
				link := filepath.Join(w.base, "tmp-link")
				if e := os.Symlink(w.tmp, link); e != nil {
					t.Fatal(e)
				}
				w.h.TempDir = func(context.Context) (string, error) { return link, nil }
			}
			e := w.runOpts(opts)
			if good {
				if e != nil {
					t.Fatal(e)
				}
				s := w.spec(Dashboard)
				// The link and its target are one entry, kept as first declared.
				wantPath := w.tools
				if scenario == "linked PATH" {
					wantPath = filepath.Join(w.base, "tools-link")
				}
				if s.Env["PATH"] != wantPath || s.Env["TMPDIR"] != w.tmp {
					t.Fatal("validated environment not pinned")
				}
				if scenario == "LANG fallback" && s.Env["LANG"] != "en_US.UTF-8" {
					t.Fatal("locale not sanitized")
				}
				if scenario == "docker environment" && !strings.Contains(w.out.String(), "Warning: DOCKER_CONTEXT") {
					t.Fatal("docker env warning not logged", w.out.String())
				}
			} else if e == nil || w.launched() {
				t.Fatal("unsafe input activated", e)
			}
		})
	}
}
func TestHostErrorsDoNotInvokeRealFallbacks(t *testing.T) {
	w := newWorld(t)
	w.h.TempDir = func(context.Context) (string, error) { return "", errors.New("synthetic unavailable") }
	if e := w.runOpts(Options{Command: "install", Bundle: w.bundle(revA), Path: w.tools, PathSet: true, Mode: "none"}); e == nil || w.launched() {
		t.Fatal("missing injected host operation fell back")
	}
}

func TestBuildModulesValidatesMainModuleAndGoVersion(t *testing.T) {
	for _, scenario := range []string{"accepted", "validator replaced", "duplicate", "wrong root", "old Go"} {
		t.Run(scenario, func(t *testing.T) {
			validator := &debug.Module{Path: validatorModule, Version: validatorVersion}
			info := &debug.BuildInfo{GoVersion: "go1.27.1", Main: debug.Module{Path: aidModulePath}, Deps: []*debug.Module{validator}}
			switch scenario {
			case "validator replaced":
				validator.Replace = &debug.Module{Path: "./validator", Version: "(devel)"}
			case "duplicate":
				info.Deps = append(info.Deps, validator)
			case "wrong root":
				info.Main.Path = "another/module"
			case "old Go":
				info.GoVersion = "go1.25.9"
			}
			modules, err := buildModulesFrom(info)
			accepted := err == nil && modules[validatorModule] == validatorVersion
			if accepted != (scenario == "accepted") {
				t.Fatal("module validation", scenario, modules, err)
			}
		})
	}
}

// The Darwin EADDRINUSE + ECONNREFUSED branch requires privileged launchd
// TIME_WAIT sockets and is exercised end-to-end by the hosted macOS CI job.
func TestProbePortAddress(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	defer l.Close()

	if probePortAddress(context.Background(), addr) || probePortBindAddress(context.Background(), addr) {
		t.Fatal("actively listening port reported as free")
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if probePortAddress(cancelled, addr) {
		t.Fatal("cancelled context reported listening port as free")
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if !probePortAddress(context.Background(), addr) || !probePortBindAddress(context.Background(), addr) {
		t.Fatal("closed port reported as occupied")
	}
}
