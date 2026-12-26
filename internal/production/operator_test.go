package production

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/macho"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/buildinfo"
	"github.com/jochenrieger/aid/internal/control"
	"github.com/jochenrieger/aid/internal/platform"
)

const revA = "aaaaaaaaaaaa1111111111111111111111111111"
const revB = "bbbbbbbbbbbb2222222222222222222222222222"
const privateSentinel = "synthetic-private-content-must-never-appear"

type world struct {
	t                                *testing.T
	h                                *Host
	op                               *Operator
	base, tools, tmp, catalogue      string
	sourceHead                       string
	out                              bytes.Buffer
	time                             time.Time
	calls                            []string
	loaded                           map[Job]bool
	removedAt                        map[Job]time.Time
	health                           *Health
	supervisor                       *ControlStatus
	held                             bool
	epoch                            int
	supervisorPID                    int
	aliveUntil                       time.Time
	linger                           time.Duration
	ghost, portTaken, ignoreShutdown bool
	holdState                        string
	badCapabilities                  Job
	legacy                           bool
	selectedCapabilities             bool
	socketRevision                   string
	dashboardPID                     int
	faults                           map[string]int
	failReady                        Job
	failBoot                         Job
}

func mkdir(t *testing.T, p string, mode os.FileMode) {
	t.Helper()
	if e := os.MkdirAll(p, mode); e != nil {
		t.Fatal(e)
	}
	if e := os.Chmod(p, mode); e != nil {
		t.Fatal(e)
	}
}
func put(t *testing.T, p string, data []byte, mode os.FileMode) {
	t.Helper()
	mkdir(t, filepath.Dir(p), 0700)
	if e := os.WriteFile(p, data, mode); e != nil {
		t.Fatal(e)
	}
	if e := os.Chmod(p, mode); e != nil {
		t.Fatal(e)
	}
}
func newWorld(t *testing.T) *world {
	t.Helper()
	base, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	w := &world{t: t, base: base, time: time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC), loaded: map[Job]bool{}, faults: map[string]int{}}
	home := filepath.Join(base, "home")
	mkdir(t, home, 0700)
	w.tools = filepath.Join(base, "tools")
	mkdir(t, w.tools, 0755)
	w.tmp = filepath.Join(base, "tmp")
	mkdir(t, w.tmp, 0700)
	w.catalogue = filepath.Join(base, "catalogue")
	mkdir(t, w.catalogue, 0700)
	for _, n := range []string{"tailscale", "python3", "git", "go"} {
		put(t, filepath.Join(w.tools, n), []byte("synthetic never executed"), 0700)
	}
	account := Account{os.Getuid(), home, "synthetic"}
	h := &Host{Platform: "darwin", Arch: "arm64", Account: account, Paths: AccountLayout(account), PID: 4242, Root: filepath.Join(base, "checkout"), Environment: map[string]string{"LANG": "en_GB.UTF-8", "HOME": "/not-used", "AID_GO": filepath.Join(w.tools, "go")}, TemporaryRoots: []string{w.tmp}}
	mkdir(t, h.Root, 0700)
	put(t, filepath.Join(h.Root, "go.mod"), []byte("module github.com/jochenrieger/aid\n\ngo 1.26\n"), 0600)
	for _, name := range licenseFiles {
		put(t, filepath.Join(h.Root, name), []byte("synthetic license text\n"), 0600)
	}
	put(t, filepath.Join(h.Root, "scripts", "go.sh"), []byte("synthetic injected compiler wrapper"), 0700)
	mkdir(t, filepath.Dir(h.Paths.Runtime), 0755)
	mkdir(t, h.Paths.State, 0700)
	mkdir(t, filepath.Join(h.Paths.State, "control", "receipts"), 0700)
	for _, n := range []string{"auth.token", "names.json", "work-preferences.json", "installation.json"} {
		put(t, filepath.Join(h.Paths.State, n), []byte(privateSentinel), 0600)
	}
	h.Now = func() time.Time { return w.time }
	h.Sleep = func(ctx context.Context, d time.Duration) error { w.time = w.time.Add(d); return ctx.Err() }
	h.TempDir = func(context.Context) (string, error) { return w.tmp, nil }
	// Model the trusted platform adapter with the exact production proof. The
	// authored directory stands in for /private/tmp; production has no override.
	h.ProtectedTempBase = func(ctx context.Context) (string, error) {
		proof := []temporaryDirectoryProof{{0, os.ModeDir | 0755, true}, {0, os.ModeDir | 0755, true}, {0, os.ModeDir | os.ModeSticky | 0777, true}}
		if err := validateProtectedTemporaryProof(account.UID, os.Getuid(), os.Geteuid(), proof); err != nil {
			return "", err
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if !privateDirectory(w.tmp, account.UID) || !safeExportParent(w.tmp, account.UID) {
			return "", refusal("synthetic platform base changed")
		}
		return w.tmp, nil
	}
	h.ProcessExists = func(pid int) bool {
		if pid == 4242 {
			return true
		}
		return pid == w.supervisorPID && w.time.Before(w.aliveUntil)
	}
	h.ProbePort = func(context.Context) bool { return w.health == nil && !w.portTaken }
	h.Health = func(context.Context) *Health { return w.health }
	h.Hold = func(context.Context, string, string) Hold {
		w.calls = append(w.calls, "hold")
		state := w.holdState
		if state == "" {
			state = "held"
			if w.supervisor != nil || w.ghost {
				state = "busy"
			}
		}
		if state != "held" {
			return Hold{State: state}
		}
		w.held = true
		return Hold{State: "held", Alive: func() bool { return w.held }, Release: func() error { w.calls = append(w.calls, "hold end"); w.held = false; return nil }}
	}
	h.Fault = func(point string) error {
		if n := w.faults[point]; n != 0 {
			if n > 0 {
				w.faults[point]--
			}
			return fmt.Errorf("injected %s", point)
		}
		return nil
	}
	h.BuildModules = func(string) (map[string]string, error) {
		return map[string]string{validatorModule: validatorVersion}, nil
	}
	h.SourceRootVerified = true
	h.Run = w.run
	w.h = h
	w.op = &Operator{Host: h, Out: &w.out}
	return w
}
func (w *world) run(_ context.Context, c Command) Result {
	if len(c.Args) == 0 {
		w.t.Fatal("unexpected empty command")
	}
	if c.Binary == filepath.Join(w.h.Root, "scripts", "go.sh") {
		w.calls = append(w.calls, "build "+strings.Join(c.Args, " "))
		if strings.Join(c.Args[:4], " ") != "build -mod=readonly -buildvcs=true -trimpath" || c.Dir != w.h.Root {
			w.t.Fatal("unbounded source build", c.Args)
		}
		for _, entry := range []string{"GOTOOLCHAIN=local", "GOENV=off", "GOWORK=off", "GOOS=darwin", "GOARCH=" + w.h.Arch, "CGO_ENABLED=1", "MACOSX_DEPLOYMENT_TARGET=15.0"} {
			if !slices.Contains(c.Env, entry) {
				w.t.Fatal("build environment not fixed", entry)
			}
		}
		revision := w.sourceHead
		if revision == "" {
			revision = revA
		}
		if c.Args[5] != "/dev/fd/3" || len(c.ExtraFiles) != 1 || c.ExtraFiles[0] == nil {
			w.t.Fatal("source output was not descriptor-bound")
		}
		data := sourceFixtureBinary(w.t, revision, "go1.26.12")
		if err := c.ExtraFiles[0].Truncate(int64(len(data))); err != nil {
			w.t.Fatal(err)
		}
		if _, err := c.ExtraFiles[0].WriteAt(data, 0); err != nil {
			w.t.Fatal(err)
		}
		return Result{}
	}
	if c.Binary == "/usr/bin/git" {
		w.calls = append(w.calls, "git "+strings.Join(c.Args, " "))
		switch strings.Join(c.Args, " ") {
		case "rev-parse --show-toplevel":
			return Result{Stdout: w.h.Root}
		case "symbolic-ref --quiet HEAD":
			return Result{Stdout: "refs/heads/main"}
		case "rev-parse HEAD", "rev-parse refs/heads/main":
			revision := w.sourceHead
			if revision == "" {
				revision = revA
			}
			return Result{Stdout: revision}
		case "show -s --format=%cI HEAD":
			return Result{Stdout: "2026-10-15T12:00:00Z"}
		case "status --porcelain":
			return Result{}
		}
		w.t.Fatalf("unexpected source command: %v", c.Args)
	}
	if c.Binary == "/bin/launchctl" {
		w.calls = append(w.calls, "launchctl "+strings.Join(c.Args, " "))
		var job Job
		for _, j := range jobs {
			if strings.HasSuffix(c.Args[len(c.Args)-1], j.Label()) || strings.HasSuffix(c.Args[len(c.Args)-1], j.Label()+".plist") {
				job = j
			}
		}
		if job == "" {
			w.t.Fatal("non-AID launchctl target")
		}
		if c.Args[0] == "bootout" {
			if job == Control && !w.held {
				w.t.Fatal("control bootout without held lock")
			}
			if w.loaded[job] {
				if w.removedAt == nil {
					w.removedAt = map[Job]time.Time{}
				}
				w.removedAt[job] = w.time
			}
			delete(w.loaded, job)
			if job == Dashboard {
				w.health = nil
			}
			return Result{}
		}
		kick := c.Args[0] == "kickstart"
		if kick {
			if job != Dashboard || len(c.Args) != 4 || !slices.Equal(c.Args[1:3], []string{"-k", "-p"}) {
				w.t.Fatal("invalid kickstart", c.Args)
			}
			if !w.loaded[job] {
				return Result{Code: 113}
			}
			w.health = nil
		} else if c.Args[0] != "bootstrap" {
			w.t.Fatal("forbidden launchctl action")
		}
		if w.held {
			w.t.Fatal("bootstrap with live hold helper")
		}
		if w.failBoot == job {
			w.failBoot = ""
			return Result{Code: 5}
		}
		// Like launchd, refuse a bootstrap while the removal of the same job
		// is still in progress (EINPROGRESS, launchctl exit 5).
		if at, ok := w.removedAt[job]; ok && w.time.Sub(at) < 500*time.Millisecond {
			w.t.Fatalf("bootstrap of %s %s after its bootout; launchd is still removing it", job, w.time.Sub(at))
		}
		if w.loaded[job] && !kick {
			return Result{Code: 5}
		}
		w.loaded[job] = true
		s, _, e := w.op.readDefinition(job, w.h.Paths.Definition(job))
		if e != nil {
			w.t.Fatal(e)
		}
		var result Result
		if job == Dashboard {
			w.dashboardPID++
			if kick {
				result.Stdout = itoa(w.dashboardPID) + "\n"
			}
		}
		if w.failReady == job {
			w.failReady = ""
			return result
		}
		if job == Dashboard {
			modified := false
			w.health = &Health{Revision: s.Revision(), Modified: &modified}
		} else {
			w.epoch++
			w.supervisorPID = 5000 + w.epoch
			w.aliveUntil = w.time.Add(time.Hour)
			w.supervisor = &ControlStatus{Schema: "aid.controls/v1", Availability: "ok", Epoch: fmt.Sprintf("e-%d", w.epoch)}
			put(w.t, filepath.Join(w.h.Paths.State, "control", "supervisor.json"), []byte(fmt.Sprintf(`{"schema":"aid.control.epoch/v1","epoch":%q,"pid":%d}`, w.supervisor.Epoch, w.supervisorPID)), 0600)
		}
		return result
	}
	if c.Args[0] == "--help" {
		w.calls = append(w.calls, "collector help")
		return Result{}
	}
	var rev string
	if c.Args[0] == "version" || c.Args[0] == "capabilities" || c.Args[0] == "provenance" {
		var data []byte
		var e error
		if c.Executable != nil {
			info, err := c.Executable.Stat()
			if err != nil {
				w.t.Fatal(err)
			}
			data = make([]byte, info.Size())
			_, e = c.Executable.ReadAt(data, 0)
		} else {
			data, e = os.ReadFile(c.Binary)
		}
		if e != nil || len(data) < 40 {
			w.t.Fatalf("unexpected synthetic binary %s", c.Binary)
		}
		rev = string(data[len(data)-40:])
		if !revisionPattern.MatchString(rev) {
			w.t.Fatal("invalid fixture revision")
		}
	}
	switch c.Args[0] {
	case "provenance":
		b, _ := json.Marshal(buildinfo.ReadCatalogue())
		return Result{Stdout: string(b) + "\n"}
	case "version":
		w.calls = append(w.calls, "version "+filepath.Base(c.Binary))
		return Result{Stdout: "1.0.0 · " + rev[:12] + "\n"}
	case "capabilities":
		name := filepath.Base(c.Binary)
		w.calls = append(w.calls, "capabilities "+name)
		if Job(name) == w.badCapabilities || w.badCapabilities == Control && name == "aid-control" {
			return Result{Code: 1, Stderr: "arbitrary failure with " + privateSentinel}
		}
		if w.legacy && rev == revA {
			if name == "dashboard" {
				return Result{Code: 1, Stderr: "AID: usage: dashboard serve [options] | history clear [--state-dir DIR] [--yes] | version\n"}
			}
			return Result{Code: 2, Stderr: legacyControlUsage}
		}
		r := rev[:12]
		versions, modes := []int{1, 2}, []string{"none", "external"}
		if w.selectedCapabilities {
			versions, modes = []int{1, 2, 3}, []string{"none", "external", "bundled"}
		}
		if w.socketRevision != "" && rev >= w.socketRevision {
			versions = append(versions, 4)
		}
		b, _ := json.Marshal(Capabilities{"aid.capabilities/1", name, &r, versions, modes, true, w.selectedCapabilities})
		return Result{Stdout: string(b) + "\n"}
	case "status":
		w.calls = append(w.calls, "status")
		if w.supervisor == nil {
			return Result{Code: 1, Stdout: `{"schema":"aid.controls/v1","availability":"unavailable","reason":"supervisor_absent"}`}
		}
		b, _ := json.Marshal(w.supervisor)
		return Result{Stdout: string(b)}
	case "shutdown":
		w.calls = append(w.calls, "shutdown")
		if !w.ignoreShutdown {
			w.aliveUntil = w.time.Add(w.linger)
			w.supervisor = nil
		}
		return Result{}
	default:
		w.t.Fatalf("unexpected synthetic command %s %v", c.Binary, c.Args)
	}
	return Result{Code: 1}
}
func (w *world) bundle(rev string) string {
	w.t.Helper()
	root := filepath.Join(w.base, "bundle-"+rev[:12])
	mkdir(w.t, root, 0700)
	m := Manifest{Schema: "aid.release/1", Version: "1.0.0", Revision: rev, BuiltAt: w.time.Format(time.RFC3339), Go: "go1.27.1"}
	m.Platform.OS = "darwin"
	m.Platform.Arch = "arm64"
	m.Platform.MinimumMacOS = "15.0"
	m.Capabilities.DefinitionVersions = []int{1, 2}
	m.Capabilities.CatalogueModes = []string{"none", "external"}
	if w.selectedCapabilities {
		m.Capabilities.DefinitionVersions = []int{1, 2, 3}
		m.Capabilities.CatalogueModes = []string{"none", "external", "bundled"}
	}
	if w.socketRevision != "" && rev >= w.socketRevision {
		m.Capabilities.DefinitionVersions = append(m.Capabilities.DefinitionVersions, 4)
	}
	m.Provenance.CatalogueEngine = buildinfo.ReadCatalogue().Engine()
	m.Provenance.SchemaValidator = "github.com/santhosh-tekuri/jsonschema/v6@v6.0.3"
	for _, name := range []string{"bin/aid", "bin/dashboard", "bin/aid-control", "tools/agent-artifacts/agent-artifacts", "tools/agent-artifacts/agent_artifacts.py", "tools/agent-artifacts/report.html"} {
		data := []byte("synthetic collector")
		mode := "0644"
		perm := os.FileMode(0644)
		if strings.HasPrefix(name, "bin/") {
			data = nativeFixtureBinary(rev)
			mode = "0755"
			perm = 0755
		} else if strings.HasSuffix(name, "/agent-artifacts") {
			mode = "0755"
			perm = 0755
		}
		put(w.t, filepath.Join(root, name), data, perm)
		sum := sha256.Sum256(data)
		m.Files = append(m.Files, ManifestFile{name, hex.EncodeToString(sum[:]), int64(len(data)), mode})
	}
	b, _ := json.Marshal(m)
	put(w.t, filepath.Join(root, "manifest.json"), b, 0644)
	for _, dir := range []string{".", "bin", "tools", "tools/agent-artifacts"} {
		if err := os.Chmod(filepath.Join(root, dir), 0755); err != nil {
			w.t.Fatal(err)
		}
	}
	return root
}
func (w *world) runOpts(opts Options) error {
	w.t.Helper()
	e := w.op.Run(context.Background(), opts)
	if strings.Contains(w.out.String(), privateSentinel) || e != nil && strings.Contains(e.Error(), privateSentinel) {
		w.t.Fatal("private output escaped")
	}
	if w.held {
		w.t.Fatal("hold leaked")
	}
	return e
}
func (w *world) install() {
	w.t.Helper()
	opts := Options{Command: "install", Bundle: w.bundle(revA), Path: w.tools, PathSet: true, Mode: "external", Catalogue: w.catalogue}
	if e := w.runOpts(opts); e != nil {
		w.t.Fatal(e, w.out.String())
	}
}
func (w *world) spec(j Job) Spec {
	w.t.Helper()
	s, _, e := w.op.readDefinition(j, w.h.Paths.Definition(j))
	if e != nil {
		w.t.Fatal(e)
	}
	return s
}
func (w *world) bytes(p string) []byte {
	w.t.Helper()
	data, e := os.ReadFile(p)
	if e != nil {
		w.t.Fatal(e)
	}
	return data
}
func (w *world) update(job Job) error {
	w.time = w.time.Add(time.Second)
	return w.runOpts(Options{Command: "update", Job: job, Bundle: w.bundle(revB)})
}
func (w *world) launched() bool {
	for _, c := range w.calls {
		if strings.HasPrefix(c, "launchctl") {
			return true
		}
	}
	return false
}

func TestInstallUpdateRollbackRetentionAndEnvironment(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := newWorld(t)
	w.install()
	for _, j := range jobs {
		s := w.spec(j)
		if s.Version != 2 || s.Env["HOME"] != w.h.Account.Home || s.Env["PATH"] != w.tools || s.Mode != "external" {
			t.Fatalf("spec: %+v", s)
		}
	}
	original := w.bytes(w.h.Paths.Definition(Dashboard))
	private := w.bytes(filepath.Join(w.h.Paths.State, "auth.token"))
	control := w.bytes(w.h.Paths.Definition(Control))
	operator := w.bytes(filepath.Join(w.h.Paths.Runtime, "operator", "aid"))
	if e := w.update(Dashboard); e != nil {
		t.Fatal(e)
	}
	if !bytes.Equal(control, w.bytes(w.h.Paths.Definition(Control))) {
		t.Fatal("dashboard update changed control")
	}
	if !bytes.Equal(original, w.bytes(w.h.Paths.Previous(Dashboard))) {
		t.Fatal("previous not verbatim")
	}
	if !bytes.Equal(operator, w.bytes(filepath.Join(w.h.Paths.Runtime, "operator", "aid.previous"))) {
		t.Fatal("previous operator changed")
	}
	if e := w.runOpts(Options{Command: "rollback", Job: Dashboard}); e != nil {
		t.Fatal(e)
	}
	if !bytes.Equal(original, w.bytes(w.h.Paths.Definition(Dashboard))) {
		t.Fatal("rollback did not restore bytes")
	}
	if !bytes.Equal(private, w.bytes(filepath.Join(w.h.Paths.State, "auth.token"))) {
		t.Fatal("auth changed")
	}
	if w.spec(Dashboard).Env["PATH"] != w.tools {
		t.Fatal("installed PATH was not retained")
	}
}

func TestDefinitionAndRecoveryFaultsRestoreBothCapturedFiles(t *testing.T) {
	requireNativeReleaseDirectory(t)
	for _, job := range jobs {
		for _, point := range []string{"previous-copy", "temp-write", "definition-rename", "definition-sync", "bootstrap", "readiness"} {
			t.Run(string(job)+"/"+point, func(t *testing.T) {
				w := newWorld(t)
				w.install()
				before := w.bytes(w.h.Paths.Definition(job))
				w.faults[point] = 1
				if e := w.update(job); e == nil {
					t.Fatal("fault accepted")
				}
				if !bytes.Equal(before, w.bytes(w.h.Paths.Definition(job))) {
					t.Fatal("starting definition not restored")
				}
				if exists(w.h.Paths.Previous(job)) {
					t.Fatal("absent previous not restored")
				}
				if !w.loaded[job] {
					t.Fatal("starting job left down")
				}
			})
		}
	}
}
func TestRestartRecoveryNeverSubstitutesPrevious(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := newWorld(t)
	w.install()
	if e := w.update(Control); e != nil {
		t.Fatal(e)
	}
	current := w.bytes(w.h.Paths.Definition(Control))
	previous := w.bytes(w.h.Paths.Previous(Control))
	w.faults["readiness"] = 1
	if e := w.runOpts(Options{Command: "restart", Job: Control}); e == nil {
		t.Fatal("fault accepted")
	}
	if !bytes.Equal(current, w.bytes(w.h.Paths.Definition(Control))) || !bytes.Equal(previous, w.bytes(w.h.Paths.Previous(Control))) {
		t.Fatal("restart changed captured definitions")
	}
}
func TestSupervisorProofAndCombinedPreflight(t *testing.T) {
	requireNativeReleaseDirectory(t)
	for _, scenario := range []string{"receipt", "epoch", "late shutdown", "silent", "busy", "missing", "capability"} {
		t.Run(scenario, func(t *testing.T) {
			w := newWorld(t)
			w.install()
			current := w.bytes(w.h.Paths.Definition(Dashboard))
			control := w.bytes(w.h.Paths.Definition(Control))
			w.calls = nil
			switch scenario {
			case "receipt":
				put(t, filepath.Join(w.h.Paths.State, "control", "receipts", "unresolved.json"), []byte("opaque"), 0600)
			case "epoch":
				put(t, filepath.Join(w.h.Paths.State, "control", "supervisor.json"), []byte(`{"schema":"aid.control.epoch/v1","epoch":"stale","pid":5001}`), 0600)
			case "late shutdown":
				w.linger = 21 * time.Second
			case "silent":
				w.supervisor = nil
				w.holdState = "silent"
			case "busy":
				w.supervisor = nil
				w.holdState = "busy"
			case "missing":
				w.supervisor = nil
				w.holdState = "missing"
			case "capability":
				w.badCapabilities = Control
			}
			job := Control
			if scenario == "receipt" || scenario == "epoch" || scenario == "capability" {
				job = ""
			}
			if e := w.update(job); e == nil {
				t.Fatal("unsafe change accepted")
			}
			if !bytes.Equal(current, w.bytes(w.h.Paths.Definition(Dashboard))) || !bytes.Equal(control, w.bytes(w.h.Paths.Definition(Control))) {
				t.Fatal("refused operation changed a definition")
			}
			if w.launched() {
				t.Fatal("refused preflight/gate invoked launchctl")
			}
		})
	}
}
func TestRemoveRefusalAndPartialInstallCleanup(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := newWorld(t)
	w.install()
	put(t, filepath.Join(w.h.Paths.State, "control", "receipts", "owned"), []byte("opaque"), 0600)
	w.calls = nil
	if e := w.runOpts(Options{Command: "remove"}); e == nil || w.launched() {
		t.Fatal("busy remove mutated jobs")
	}
	os.Remove(filepath.Join(w.h.Paths.State, "control", "receipts", "owned"))
	retained := w.spec(Control).Release
	if e := w.runOpts(Options{Command: "remove"}); e != nil {
		t.Fatal(e)
	}
	for _, j := range jobs {
		if exists(w.h.Paths.Definition(j)) {
			t.Fatal("definition retained")
		}
	}
	for _, p := range []string{retained, w.h.Paths.State, filepath.Join(w.h.Paths.Runtime, "operator", "aid"), w.h.Paths.Log(Control)} {
		if !exists(p) {
			t.Fatal("retention violated", p)
		}
	}
	// The dashboard-only interrupted install needs no supervisor action.
	w2 := newWorld(t)
	w2.install()
	os.Remove(w2.h.Paths.Definition(Control))
	w2.supervisor = nil
	w2.calls = nil
	if e := w2.runOpts(Options{Command: "remove"}); e != nil {
		t.Fatal(e)
	}
	for _, c := range w2.calls {
		if c == "shutdown" || c == "hold" || strings.Contains(c, "bootout gui/") && strings.HasSuffix(c, Control.Label()) {
			t.Fatal("missing supervisor definition touched")
		}
	}
}
func TestInstallSyncAndReadinessFailures(t *testing.T) {
	for _, point := range []string{"install-dashboard-sync", "install-control-sync", "readiness", "bootstrap"} {
		t.Run(point, func(t *testing.T) {
			w := newWorld(t)
			w.faults[point] = 1
			e := w.runOpts(Options{Command: "install", Bundle: w.bundle(revA), Path: w.tools, PathSet: true, Mode: "none", NoTailscale: true})
			if e == nil {
				t.Fatal("failure accepted")
			}
			for _, j := range jobs {
				if exists(w.h.Paths.Definition(j)) {
					t.Fatal("definition retained", j, e)
				}
			}
			if w.launched() && strings.HasPrefix(point, "install-") {
				t.Fatal("job started after failed write")
			}
		})
	}
}
func TestConflictAndPartialActivationAreExplicit(t *testing.T) {
	requireNativeReleaseDirectory(t)
	t.Run("dashboard port conflict", func(t *testing.T) {
		w := newWorld(t)
		w.install()
		old := w.bytes(w.h.Paths.Definition(Dashboard))
		w.portTaken = true
		if e := w.update(Dashboard); e == nil {
			t.Fatal("conflict accepted")
		}
		if !bytes.Equal(old, w.bytes(w.h.Paths.Definition(Dashboard))) {
			t.Fatal("conflict changed definition")
		}
	})
	t.Run("control activation fails after dashboard", func(t *testing.T) {
		w := newWorld(t)
		w.install()
		w.failBoot = Control
		e := w.update("")
		if e == nil || !strings.Contains(e.Error(), "updated dashboard stays") || w.spec(Dashboard).Revision() != revB[:12] || w.spec(Control).Revision() != revA[:12] {
			t.Fatal("partial outcome", e)
		}
	})
	t.Run("restore continues failing", func(t *testing.T) {
		w := newWorld(t)
		w.install()
		w.faults["definition-sync"] = 1
		w.faults["restore"] = -1
		e := w.update(Control)
		if e == nil || !strings.Contains(e.Error(), "Recovery incomplete") || !strings.Contains(e.Error(), "target definition") {
			t.Fatal(e)
		}
	})
}
func TestStatusIsReadOnlyAndBoundedJSON(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := newWorld(t)
	w.install()
	w.calls = nil
	w.out.Reset()
	before := w.bytes(w.h.Paths.Definition(Dashboard))
	lock := filepath.Join(w.h.Paths.Runtime, "operation.lock")
	if e := w.runOpts(Options{Command: "status", JSON: true}); e != nil {
		t.Fatal(e)
	}
	var report Status
	if json.Unmarshal(w.out.Bytes(), &report) != nil || report.Schema != "aid.service-status/1" || len(report.Jobs) != 2 || report.Receipts == nil || *report.Receipts != 0 {
		t.Fatal(w.out.String())
	}
	if w.launched() || exists(lock) || !bytes.Equal(before, w.bytes(w.h.Paths.Definition(Dashboard))) {
		t.Fatal("status mutated runtime")
	}
}

// These are authored protocol values, never a saved host response. Use the
// current envelope types so their indentation overhead stays under test.
func syntheticControlEnvelope(count int) control.Envelope {
	envelope := control.Envelope{Schema: control.Schema, Availability: "ok", Epoch: "synthetic-epoch", ObservedAt: "2026-10-15T12:00:00Z", Enrollments: []control.Entry{}}
	for i := 0; i < count; i++ {
		entry := control.Entry{
			ID: fmt.Sprintf("synthetic-%03d", i), RecordKey: fmt.Sprintf("project:synthetic-%03d@synthetic", i), SurfaceID: "development",
			Label: "Synthetic development server", Manager: "command", State: "stopped", Readiness: "unchecked", Revision: 1,
			ChangedAt: envelope.ObservedAt, CanStart: true, URL: "http://127.0.0.1:12345/", Phases: []control.Phase{}, Notes: []string{},
		}
		for phase := 0; phase < control.MaxPhases; phase++ {
			entry.Phases = append(entry.Phases, control.Phase{ID: fmt.Sprintf("phase-%d", phase), Label: "Synthetic phase", State: "stopped", Readiness: "unchecked"})
		}
		for note := 0; note < control.MaxNotes; note++ {
			entry.Notes = append(entry.Notes, "Synthetic bounded explanatory note.")
		}
		envelope.Enrollments = append(envelope.Enrollments, entry)
	}
	return envelope
}

func indentedControlEnvelope(t *testing.T, envelope control.Envelope) string {
	t.Helper()
	data, err := json.MarshalIndent(envelope, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return string(data) + "\n"
}

func TestControlStatusProtocolEnvelopeFitsOutputBound(t *testing.T) {
	// IPC accepts at most 512 KiB including its final newline. At the current
	// maximum entry/phase/note counts, fill string data to that compact bound.
	// Strings are not expanded by indentation, so this covers its largest
	// structural overhead as well as a compact response at the protocol limit.
	const protocolLimit = 512 << 10
	envelope := syntheticControlEnvelope(control.MaxEnrollments)
	response := struct {
		Version  int              `json:"v"`
		Envelope control.Envelope `json:"envelope"`
	}{1, envelope}
	compact, err := json.Marshal(response)
	if err != nil || len(compact)+1 >= protocolLimit {
		t.Fatal("synthetic compact envelope does not leave padding space", err)
	}
	envelope.Enrollments[0].Message = strings.Repeat("x", protocolLimit-len(compact)-1)
	response.Envelope = envelope
	compact, err = json.Marshal(response)
	if err != nil || len(compact)+1 != protocolLimit {
		t.Fatal("synthetic IPC response is not at its byte boundary", err)
	}
	pretty := indentedControlEnvelope(t, envelope)
	if len(pretty) <= protocolLimit || len(pretty) > ControlStatusLimit {
		t.Fatalf("indented protocol boundary response has %d bytes", len(pretty))
	}
	t.Logf("compact IPC boundary: %d bytes; indented CLI envelope: %d bytes", len(compact)+1, len(pretty))
}

func TestControlStatusLargeEnvelopeAndStrictBoundaries(t *testing.T) {
	requireNativeReleaseDirectory(t)
	valid := indentedControlEnvelope(t, syntheticControlEnvelope(49))
	if len(valid) <= ProbeLimit || len(valid) >= ControlStatusLimit {
		t.Fatal("synthetic status must exercise the larger output allowance")
	}
	t.Logf("synthetic 49-entry status: %d bytes", len(valid))
	atLimit := valid + strings.Repeat(" ", ControlStatusLimit-len(valid))
	for _, scenario := range []struct {
		name     string
		result   Result
		accepted bool
	}{
		{"49 entries", Result{Stdout: valid}, true},
		{"exact stdout boundary", Result{Stdout: atLimit}, true},
		{"exceeded stdout boundary", Result{Stdout: atLimit + " "}, false},
		{"exact stderr boundary", Result{Stdout: valid, Stderr: strings.Repeat("x", ProbeLimit)}, true},
		{"exceeded stderr boundary", Result{Stdout: valid, Stderr: strings.Repeat("x", ProbeLimit+1)}, false},
		{"malformed", Result{Stdout: valid[:len(valid)-2]}, false},
		{"truncated", Result{Stdout: valid[:ProbeLimit]}, false},
		{"duplicate nested member", Result{Stdout: strings.Replace(valid, `"id": "synthetic-000"`, `"id": "synthetic-000", "id": "duplicate"`, 1)}, false},
		{"trailing JSON", Result{Stdout: valid + `{}`}, false},
		{"wrong schema", Result{Stdout: strings.Replace(valid, control.Schema, "aid.controls/v2", 1)}, false},
		{"nonzero ok", Result{Code: 1, Stdout: valid}, false},
		{"capture failure with complete prefix", Result{Stdout: valid, Err: fmt.Errorf("synthetic capture failure")}, false},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			w := newWorld(t)
			binary := filepath.Join(w.base, "synthetic-control")
			put(t, binary, []byte("synthetic trusted fixture, never executed"), 0700)
			w.h.Run = func(_ context.Context, c Command) Result {
				if c.Binary != binary || strings.Join(c.Args, " ") != "status --state-dir "+w.h.Paths.State || c.Dir != "/" || c.Env == nil || len(c.Env) != 0 || c.Timeout != probeTimeout || c.StdoutLimit != ControlStatusLimit {
					t.Fatal("status command contract changed", c)
				}
				return scenario.result
			}
			got := w.op.statusControl(context.Background(), binary)
			if scenario.accepted {
				if got.Availability != "ok" || got.Epoch != "synthetic-epoch" || got.Reason != "" {
					t.Fatal("valid bounded status rejected", got)
				}
			} else if got.Availability != "error" || got.Reason != "no verified answer" {
				t.Fatal("unverified status accepted", got)
			}
		})
	}
}
func TestAbsentOptionalToolsAndStateDoNotBlockCore(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := newWorld(t)
	os.Remove(filepath.Join(w.tools, "python3"))
	os.Remove(filepath.Join(w.tools, "git"))
	os.RemoveAll(w.h.Paths.State)
	if e := w.runOpts(Options{Command: "install", Bundle: w.bundle(revA), Path: w.tools, PathSet: true, Mode: "none", NoTailscale: true}); e != nil {
		t.Fatal(e)
	}
	if !privateDirectory(w.h.Paths.State, w.h.Account.UID) || exists(filepath.Join(w.h.Paths.State, "auth.token")) {
		t.Fatal("operator created authentication state")
	}
	if !strings.Contains(w.out.String(), "Artifacts scanning unavailable") || w.spec(Dashboard).Catalogue != "" || w.spec(Dashboard).Tailscale != "" {
		t.Fatal("optional state", w.out.String())
	}
}

func TestMissingOldRuntimePathsAllowExplicitRepairAndRemoval(t *testing.T) {
	requireNativeReleaseDirectory(t)
	for _, operation := range []string{"restart", "update", "remove"} {
		for _, missing := range []string{"tailscale", "tmp", "catalogue"} {
			t.Run(operation+"/"+missing, func(t *testing.T) {
				w := newWorld(t)
				w.install()
				before := w.bytes(w.h.Paths.Definition(Dashboard))
				switch missing {
				case "tailscale":
					if err := os.Remove(filepath.Join(w.tools, "tailscale")); err != nil {
						t.Fatal(err)
					}
				case "tmp":
					if err := os.Remove(w.tmp); err != nil {
						t.Fatal(err)
					}
					w.tmp = filepath.Join(w.base, "replacement-tmp")
					mkdir(t, w.tmp, 0700)
				case "catalogue":
					if err := os.Remove(w.catalogue); err != nil {
						t.Fatal(err)
					}
				}
				w.calls = nil
				opts := Options{Command: operation, Job: Dashboard, NoTailscale: true, TailscaleSet: true}
				if operation == "update" {
					w.time = w.time.Add(time.Second)
					opts.Bundle = w.bundle(revB)
				}
				if operation == "remove" {
					opts = Options{Command: "remove"}
				}
				err := w.runOpts(opts)
				if missing == "catalogue" && operation != "remove" {
					if err == nil || w.launched() || !bytes.Equal(before, w.bytes(w.h.Paths.Definition(Dashboard))) {
						t.Fatal("missing requested catalogue did not refuse without changing topology", err)
					}
					return
				}
				if err != nil {
					t.Fatal("old runtime path blocked repair/removal", err)
				}
				if operation == "remove" {
					for _, j := range jobs {
						if exists(w.h.Paths.Definition(j)) {
							t.Fatal("definition retained", j)
						}
					}
				} else {
					s := w.spec(Dashboard)
					if s.Tailscale != "" || s.Mode != "external" || s.Catalogue != w.catalogue || s.Env["TMPDIR"] != w.tmp {
						t.Fatal("repair changed unrelated topology or kept old temporary directory", s)
					}
				}
			})
		}
	}
}

func TestMissingOldOptionalPathsDoNotBypassSupervisorSafety(t *testing.T) {
	requireNativeReleaseDirectory(t)
	for _, unsafe := range []string{"receipt", "epoch", "busy", "binary"} {
		t.Run(unsafe, func(t *testing.T) {
			w := newWorld(t)
			w.install()
			if err := os.Remove(filepath.Join(w.tools, "tailscale")); err != nil {
				t.Fatal(err)
			}
			before := w.bytes(w.h.Paths.Definition(Control))
			switch unsafe {
			case "receipt":
				put(t, filepath.Join(w.h.Paths.State, "control", "receipts", "run.json"), []byte("synthetic receipt"), 0600)
			case "epoch":
				w.supervisor.Epoch = "mismatch"
			case "busy":
				w.supervisor = nil
				w.ghost = true
			case "binary":
				put(t, w.spec(Control).Binary(Control), []byte("modified synthetic binary"), 0700)
			}
			w.calls = nil
			if err := w.runOpts(Options{Command: "remove"}); err == nil || w.launched() || !bytes.Equal(before, w.bytes(w.h.Paths.Definition(Control))) {
				t.Fatal("unsafe supervisor was removed", err, w.calls)
			}
			for _, call := range w.calls {
				if call == "shutdown" {
					t.Fatal("unsafe supervisor received shutdown", w.calls)
				}
			}
		})
	}
}

func TestRepairFailureRestoresTrustedStartingDefinitionWithMissingOptionalTool(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := newWorld(t)
	w.install()
	before := w.bytes(w.h.Paths.Definition(Dashboard))
	if err := os.Remove(filepath.Join(w.tools, "tailscale")); err != nil {
		t.Fatal(err)
	}
	w.faults["definition-sync"] = 1
	err := w.runOpts(Options{Command: "restart", Job: Dashboard, TailscaleSet: true, NoTailscale: true})
	if err == nil || !strings.Contains(err.Error(), "Starting definitions restored") || !bytes.Equal(before, w.bytes(w.h.Paths.Definition(Dashboard))) || !w.loaded[Dashboard] {
		t.Fatal("repair recovery lost its verified starting definition", err)
	}
}

func TestMissingRequestedRuntimePathsRefuseBeforeStopping(t *testing.T) {
	requireNativeReleaseDirectory(t)
	for _, missing := range []string{"tailscale", "tmp"} {
		t.Run(missing, func(t *testing.T) {
			w := newWorld(t)
			w.install()
			before := w.bytes(w.h.Paths.Definition(Dashboard))
			path := w.tmp
			if missing == "tailscale" {
				path = filepath.Join(w.tools, "tailscale")
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			w.calls = nil
			if err := w.runOpts(Options{Command: "restart", Job: Dashboard}); err == nil || w.launched() || !bytes.Equal(before, w.bytes(w.h.Paths.Definition(Dashboard))) {
				t.Fatal("unavailable requested runtime was activated", err)
			}
		})
	}
}

// sourceFixtureBinary adds a readable inline Go build-info section to the
// synthetic Mach-O and retains the revision trailer used by the probe fixture.
func sourceFixtureBinary(t *testing.T, revision, compiler string) []byte {
	t.Helper()
	blob := make([]byte, 32)
	copy(blob, "\xff Go buildinf:")
	blob[14], blob[15] = 8, 2
	blob = binary.AppendUvarint(blob, uint64(len(compiler)))
	blob = append(blob, compiler...)
	blob = append(blob, make([]byte, 16)...) // empty module string and linker padding

	loadSize := uint32(binary.Size(macho.Segment64{}) + binary.Size(macho.Section64{}))
	offset := uint32(32) + loadSize
	section := macho.Section64{Addr: 0x1000, Size: uint64(len(blob)), Offset: offset}
	copy(section.Name[:], "__go_buildinfo")
	copy(section.Seg[:], "__DATA")
	segment := macho.Segment64{Cmd: macho.LoadCmdSegment64, Len: loadSize, Name: section.Seg, Addr: section.Addr, Offset: uint64(offset), Memsz: section.Size, Filesz: section.Size, Nsect: 1}
	header := macho.FileHeader{Magic: macho.Magic64, Cpu: macho.CpuArm64, Type: macho.TypeExec, Ncmd: 1, Cmdsz: loadSize}
	var buf bytes.Buffer
	for _, field := range []any{header, uint32(0), segment, section} {
		if err := binary.Write(&buf, binary.LittleEndian, field); err != nil {
			t.Fatal(err)
		}
	}
	buf.Write(blob)
	buf.WriteString(revision)
	return buf.Bytes()
}

func nativeFixtureBinary(revision string) []byte {
	data := make([]byte, 32)
	binary.LittleEndian.PutUint32(data, 0xfeedfacf)
	binary.LittleEndian.PutUint32(data[4:], 0x0100000c)
	binary.LittleEndian.PutUint32(data[12:], 2)
	return append(data, []byte(revision)...)
}

func TestOptionalTailscaleAndCatalogueChoicesSurviveUpdate(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := newWorld(t)
	if err := w.runOpts(Options{Command: "install", Bundle: w.bundle(revA), Path: w.tools, PathSet: true, Mode: "none", NoTailscale: true}); err != nil {
		t.Fatal(err)
	}
	if err := w.update(Dashboard); err != nil {
		t.Fatal(err)
	}
	s := w.spec(Dashboard)
	if s.Tailscale != "" || s.Mode != "none" || s.Catalogue != "" || s.Env["PATH"] != w.tools {
		t.Fatal("update changed saved environment/topology", s)
	}
}
func TestLateShutdownWithinBoundAndMissingLockAtFirstInstall(t *testing.T) {
	requireNativeReleaseDirectory(t)
	t.Run("late within bound", func(t *testing.T) {
		w := newWorld(t)
		w.install()
		w.linger = 19 * time.Second
		if err := w.update(Control); err != nil {
			t.Fatal(err)
		}
		if w.spec(Control).Revision() != revB[:12] {
			t.Fatal("late shutdown not activated")
		}
	})
	t.Run("first install missing lock", func(t *testing.T) {
		w := newWorld(t)
		first := true
		hold := w.h.Hold
		w.h.Hold = func(ctx context.Context, binary, state string) Hold {
			if first {
				first = false
				return Hold{State: "missing"}
			}
			return hold(ctx, binary, state)
		}
		w.install()
	})
	t.Run("install retained supervisor", func(t *testing.T) {
		w := newWorld(t)
		run := w.h.Run
		w.h.Run = func(ctx context.Context, c Command) Result {
			r := run(ctx, c)
			if c.Binary == "/bin/launchctl" && c.Args[0] == "bootstrap" && strings.HasSuffix(c.Args[2], Dashboard.Label()+".plist") {
				w.ignoreShutdown = true
				w.health = nil
			}
			return r
		}
		err := w.runOpts(Options{Command: "install", Bundle: w.bundle(revA), Path: w.tools, PathSet: true, Mode: "none"})
		if err == nil || !strings.Contains(err.Error(), "supervisor stays") || exists(w.h.Paths.Definition(Dashboard)) || !exists(w.h.Paths.Definition(Control)) || w.supervisor == nil {
			t.Fatal("retained supervisor lost", err)
		}
	})
}
func TestLogRotationAndPruningUseOnlyOwnedUnreferencedReleases(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := newWorld(t)
	w.install()
	controlLog := w.h.Paths.Log(Control)
	put(t, w.h.Paths.Log(Dashboard), bytes.Repeat([]byte("x"), LogLimit+1), 0600)
	put(t, controlLog, bytes.Repeat([]byte("y"), LogLimit+1), 0600)
	stray := filepath.Join(w.h.Paths.Releases(), "cccccccccccc.20260101T000000Z")
	mkdir(t, stray, 0700)
	foreign := filepath.Join(w.h.Paths.Releases(), "foreign-directory")
	mkdir(t, foreign, 0700)
	if err := w.update(Dashboard); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(w.h.Paths.Log(Dashboard) + ".previous")
	if err != nil || info.Size() != LogLimit+1 {
		t.Fatal("dashboard rotation", err)
	}
	if exists(controlLog+".previous") || exists(stray) || !exists(foreign) {
		t.Fatal("rotation/pruning exceeded scope")
	}
}

func TestBundleInstallDoesNotTreatCallerHomeAsASourceCheckout(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := newWorld(t)
	w.h.Root = w.h.Account.Home
	w.h.SourceRootVerified = false
	tools := filepath.Join(w.h.Account.Home, "tools", "bin")
	mkdir(t, tools, 0700)
	if err := w.runOpts(Options{Command: "install", Bundle: w.bundle(revA), Path: tools, PathSet: true, Mode: "none", NoTailscale: true}); err != nil {
		t.Fatal("bundle install required a source checkout", err)
	}
	for _, call := range w.calls {
		if strings.HasPrefix(call, "git ") || strings.HasPrefix(call, "build ") {
			t.Fatal("bundle input invoked source tools", call)
		}
	}
}
func TestRecoveryRefusesToDrainRunsAcceptedByTheNewSupervisor(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := newWorld(t)
	w.install()
	run := w.h.Run
	w.h.Run = func(ctx context.Context, c Command) Result {
		result := run(ctx, c)
		if c.Binary == "/bin/launchctl" && c.Args[0] == "bootstrap" && strings.HasSuffix(c.Args[2], Control.Label()+".plist") && w.spec(Control).Revision() == revB[:12] {
			put(t, filepath.Join(w.h.Paths.State, "control", "receipts", "late-run.json"), []byte("synthetic new run"), 0600)
		}
		return result
	}
	w.faults["readiness"] = 1
	err := w.update(Control)
	if err == nil || !strings.Contains(err.Error(), "stays under the new definition") || w.spec(Control).Revision() != revB[:12] || w.supervisor == nil || !exists(filepath.Join(w.h.Paths.State, "control", "receipts", "late-run.json")) {
		t.Fatal("new owned run was drained or hidden", err)
	}
}

func requireNativeReleaseDirectory(t *testing.T) {
	t.Helper()
	if reader, _ := platform.SystemDirectoryReader(); reader == nil {
		t.Skip("release integration requires native no-follow directory handles")
	}
}

func TestInstallWithoutNativeReleaseDirectoryRefusesBeforeActivation(t *testing.T) {
	if reader, _ := platform.SystemDirectoryReader(); reader != nil {
		t.Skip("requires a build without native directory handles")
	}
	w := newWorld(t)
	err := w.runOpts(Options{Command: "install", Bundle: w.bundle(revA), Path: w.tools, PathSet: true, Mode: "none", NoTailscale: true})
	want := "release directory component could not be opened without links"
	if runtime.GOOS == "darwin" {
		want = "runtime directory ACL cleanup failed"
	}
	if err == nil || !strings.Contains(err.Error(), want) || w.launched() {
		t.Fatal("install must refuse before job activation without native directory proof", err)
	}
}

func TestTailscaleFallsBackToAppStoreApplication(t *testing.T) {
	requireNativeReleaseDirectory(t)

	t.Run("fallback used when tailscale absent from PATH", func(t *testing.T) {
		w := newWorld(t)
		if err := os.Remove(filepath.Join(w.tools, "tailscale")); err != nil {
			t.Fatal(err)
		}
		appPath := filepath.Join(w.base, "Applications", "Tailscale.app", "Contents", "MacOS", "Tailscale")
		put(t, appPath, []byte("synthetic app store tailscale"), 0755)
		w.h.TailscaleApplication = appPath
		if err := w.runOpts(Options{Command: "install", Bundle: w.bundle(revA), Path: w.tools, PathSet: true, Mode: "none"}); err != nil {
			t.Fatal(err)
		}
		if got := w.spec(Dashboard).Tailscale; got != appPath {
			t.Fatalf("Tailscale = %q, want %q", got, appPath)
		}
	})

	t.Run("no-tailscale suppresses App Store fallback", func(t *testing.T) {
		w := newWorld(t)
		if err := os.Remove(filepath.Join(w.tools, "tailscale")); err != nil {
			t.Fatal(err)
		}
		appPath := filepath.Join(w.base, "Applications", "Tailscale.app", "Contents", "MacOS", "Tailscale")
		put(t, appPath, []byte("synthetic app store tailscale"), 0755)
		w.h.TailscaleApplication = appPath
		if err := w.runOpts(Options{Command: "install", Bundle: w.bundle(revA), Path: w.tools, PathSet: true, Mode: "none", NoTailscale: true}); err != nil {
			t.Fatal(err)
		}
		if got := w.spec(Dashboard).Tailscale; got != "" {
			t.Fatalf("Tailscale = %q, want empty", got)
		}
	})

	t.Run("PATH tailscale takes precedence over App Store fallback", func(t *testing.T) {
		w := newWorld(t)
		appPath := filepath.Join(w.base, "Applications", "Tailscale.app", "Contents", "MacOS", "Tailscale")
		put(t, appPath, []byte("synthetic app store tailscale"), 0755)
		w.h.TailscaleApplication = appPath
		if err := w.runOpts(Options{Command: "install", Bundle: w.bundle(revA), Path: w.tools, PathSet: true, Mode: "none"}); err != nil {
			t.Fatal(err)
		}
		want := filepath.Join(w.tools, "tailscale")
		if got := w.spec(Dashboard).Tailscale; got != want {
			t.Fatalf("Tailscale = %q, want %q", got, want)
		}
	})

	t.Run("symlinked or writable App Store fallback is not selected implicitly", func(t *testing.T) {
		for _, tc := range []string{"symlink", "writable"} {
			t.Run(tc, func(t *testing.T) {
				w := newWorld(t)
				if err := os.Remove(filepath.Join(w.tools, "tailscale")); err != nil {
					t.Fatal(err)
				}
				appPath := filepath.Join(w.base, "Applications", "Tailscale.app", "Contents", "MacOS", "Tailscale")
				if tc == "symlink" {
					target := filepath.Join(w.base, "other", "Tailscale")
					put(t, target, []byte("redirected"), 0755)
					mkdir(t, filepath.Dir(appPath), 0755)
					if err := os.Symlink(target, appPath); err != nil {
						t.Fatal(err)
					}
				} else {
					put(t, appPath, []byte("writable"), 0775)
				}
				w.h.TailscaleApplication = appPath
				if err := w.runOpts(Options{Command: "install", Bundle: w.bundle(revA), Path: w.tools, PathSet: true, Mode: "none"}); err != nil {
					t.Fatal(err)
				}
				if got := w.spec(Dashboard).Tailscale; got != "" {
					t.Fatalf("unsafe fallback %s was selected: %q", tc, got)
				}
			})
		}
	})
}

func TestSameRevisionUpdateRepairsStaleOrMissingOperator(t *testing.T) {
	requireNativeReleaseDirectory(t)
	for _, scenario := range []string{"stale bytes", "non-executable mode", "missing binary", "missing user link"} {
		t.Run(scenario, func(t *testing.T) {
			w := newWorld(t)
			w.install()
			bundle := w.bundle(revA)
			expected := w.bytes(filepath.Join(w.spec(Dashboard).Release, "bin", "aid"))
			opPath := filepath.Join(w.h.Paths.Runtime, "operator", "aid")
			linkPath := filepath.Join(w.h.Account.Home, ".local", "bin", "aid")
			switch scenario {
			case "stale bytes":
				put(t, opPath, []byte("stale operator binary"), 0700)
			case "non-executable mode":
				put(t, opPath, []byte("non-executable entry"), 0600)
				put(t, opPath+".previous", []byte("prior operator"), 0700)
			case "missing binary":
				if err := os.Remove(opPath); err != nil {
					t.Fatal(err)
				}
			case "missing user link":
				if err := os.Remove(linkPath); err != nil {
					t.Fatal(err)
				}
			}
			w.calls = nil
			w.out.Reset()
			if err := w.runOpts(Options{Command: "update", Bundle: bundle}); err != nil {
				t.Fatalf("same-revision repair failed: %v", err)
			}
			if w.launched() {
				t.Fatal("same-revision operator repair restarted a job")
			}
			if !bytes.Equal(w.bytes(opPath), expected) {
				t.Fatal("retained operator binary was not repaired")
			}
			if info, err := os.Lstat(opPath); err != nil || info.Mode().Perm() != 0700 {
				t.Fatalf("retained operator mode not repaired to 0700: info=%v err=%v", info, err)
			}
			if target, err := os.Readlink(linkPath); err != nil || target != opPath {
				t.Fatalf("operator user link not repaired: target=%q err=%v", target, err)
			}
			if scenario == "non-executable mode" && string(w.bytes(opPath+".previous")) != "prior operator" {
				t.Fatal("repair retained non-executable bytes over the prior operator")
			}
			// Once repaired, another same-revision update reports already-at-revision.
			if err := w.runOpts(Options{Command: "update", Bundle: bundle}); err == nil || !strings.Contains(err.Error(), "already at") {
				t.Fatalf("expected already-at-revision refusal after repair, got: %v", err)
			}
		})
	}
}

func TestUpdateControlRefusalAfterDashboardPromotesOperatorAndRecovers(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := newWorld(t)
	w.install()
	opPath := filepath.Join(w.h.Paths.Runtime, "operator", "aid")
	prevOpPath := opPath + ".previous"
	originalOp := w.bytes(opPath)
	bundle := w.bundle(revB)
	expectedOp := w.bytes(filepath.Join(bundle, "bin", "aid"))
	receipt := filepath.Join(w.h.Paths.State, "control", "receipts", "late-run.json")
	// Inject a run receipt right after Dashboard bootstraps, before Control's gate.
	origRun := w.h.Run
	w.h.Run = func(ctx context.Context, c Command) Result {
		r := origRun(ctx, c)
		if c.Binary == "/bin/launchctl" && len(c.Args) == 3 && c.Args[0] == "bootstrap" && strings.HasSuffix(c.Args[2], Dashboard.Label()+".plist") {
			put(t, receipt, []byte("open-run"), 0600)
		}
		return r
	}
	w.time = w.time.Add(time.Second)
	err := w.runOpts(Options{Command: "update", Bundle: bundle})
	if err == nil || !strings.Contains(err.Error(), "updated dashboard stays") || !strings.Contains(err.Error(), "resolve the supervisor and retry update") {
		t.Fatalf("expected clear recoverable partial error, got: %v", err)
	}
	if w.spec(Dashboard).Revision() != revB[:12] || w.spec(Control).Revision() != revA[:12] {
		t.Fatalf("unexpected job revisions: dashboard=%s control=%s", w.spec(Dashboard).Revision(), w.spec(Control).Revision())
	}
	if !bytes.Equal(w.bytes(opPath), expectedOp) {
		t.Fatal("retained operator was not promoted to match the updated dashboard")
	}
	if !bytes.Equal(w.bytes(prevOpPath), originalOp) {
		t.Fatal("previous operator was not preserved on partial update")
	}
	// Resolve the receipt and retry update: Dashboard stays untouched, Control completes,
	// and aid.previous must still retain the original pre-update operator (revA).
	if err := os.Remove(receipt); err != nil {
		t.Fatal(err)
	}
	w.calls = nil
	w.time = w.time.Add(time.Second)
	if err := w.runOpts(Options{Command: "update", Bundle: bundle}); err != nil {
		t.Fatalf("recovery retry failed: %v", err)
	}
	if w.spec(Control).Revision() != revB[:12] {
		t.Fatalf("control did not complete recovery: %s", w.spec(Control).Revision())
	}
	if !bytes.Equal(w.bytes(prevOpPath), originalOp) {
		t.Fatal("recovery retry overwrote aid.previous with the current operator")
	}
	for _, call := range w.calls {
		if strings.HasPrefix(call, "launchctl ") && strings.Contains(call, Dashboard.Label()) {
			t.Fatal("recovery retry unnecessarily restarted already-updated dashboard")
		}
	}
}

func TestParseOptionsActionableErrorsAndTrailingSlashes(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "missing service subcommand"},
		{[]string{"bogus"}, "unknown service subcommand"},
		{[]string{"install", "--bogus", "x"}, "unknown flag --bogus"},
		{[]string{"install", "--source", "--source", "--path", "/usr/bin"}, "duplicate flag --source"},
		{[]string{"install", "--source=true", "--path", "/usr/bin"}, "does not take a value"},
		{[]string{"install", "--path"}, "requires a value"},
		{[]string{"install", "--source", "--bundle", "/b", "--path", "/usr/bin"}, "cannot be used together"},
		{[]string{"install", "--path", "/usr/bin"}, "requires either --bundle DIR or --source"},
		{[]string{"install", "--source"}, "install requires --path LIST"},
		{[]string{"restart"}, "requires a job argument"},
		{[]string{"remove", "dashboard"}, "does not take a job argument"},
		{[]string{"update", "control", "--source", "--no-tailscale"}, "apply only to dashboard"},
		{[]string{"install", "--bundle", "/a//b", "--path", "/usr/bin"}, "--bundle must be a clean absolute directory path"},
		{[]string{"install", "--bundle", "/a/../b", "--path", "/usr/bin"}, "--bundle must be a clean absolute directory path"},
	} {
		_, err := ParseOptions(tc.args)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("args %v: got err=%v, want substring %q", tc.args, err, tc.want)
		}
	}
	opts, err := ParseOptions([]string{"install", "--bundle", "/synthetic/bundle/", "--path", "/usr/bin", "--catalogue-mode", "external", "--work-catalogue", "/synthetic/cat/"})
	if err != nil || opts.Bundle != "/synthetic/bundle" || opts.Catalogue != "/synthetic/cat" {
		t.Fatalf("trailing slash normalization failed: opts=%+v err=%v", opts, err)
	}
}

func TestInspectDeclaredPathReportsIssuesAndSanitizes(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	good := filepath.Join(base, "good")
	writable := filepath.Join(base, "writable")
	checkout := filepath.Join(base, "repo")
	checkoutBin := filepath.Join(checkout, "bin")
	filePath := filepath.Join(base, "notadir")
	tmpDir := filepath.Join(base, "tmp")
	tmpBin := filepath.Join(tmpDir, "bin")
	colonDir := filepath.Join(base, "dir:injected")
	colonLink := filepath.Join(base, "colon-link")
	mkdir(t, good, 0755)
	mkdir(t, writable, 0775)
	mkdir(t, checkoutBin, 0755)
	mkdir(t, tmpBin, 0755)
	mkdir(t, colonDir, 0755)
	if err := os.Symlink(colonDir, colonLink); err != nil {
		t.Fatal(err)
	}
	put(t, filePath, []byte("x"), 0644)

	raw := strings.Join([]string{
		"relative/bin",
		filepath.Join(base, "missing"),
		writable,
		filePath,
		tmpBin,
		checkoutBin,
		colonLink,
		good,
		good,
	}, ":")
	result := InspectDeclaredPath(raw, os.Getuid(), []string{tmpDir, checkout})
	if result.Sanitized != good || len(result.Valid) != 1 || result.Overflow {
		t.Fatalf("unexpected sanitized result: %+v", result)
	}
	if len(result.Issues) != 6 || len(result.Skipped) != 1 {
		t.Fatalf("expected 6 issues and 1 skipped missing entry, got %d issues (%+v) and %d skipped (%+v)", len(result.Issues), result.Issues, len(result.Skipped), result.Skipped)
	}
	op := &Operator{Host: &Host{Account: Account{UID: os.Getuid()}, TemporaryRoots: []string{tmpDir}}}
	if _, err := op.declaredPath(colonLink); err == nil {
		t.Fatal("declaredPath accepted symlink resolving to a directory name containing ':'")
	}
}

// An installation made by another product or build line is not this operator's
// to change: every operation refuses before it touches a job or the runtime,
// also when only the supervisor is unrecognised.
func TestUnrecognisedInstallationIsRefusedBeforeAnyChange(t *testing.T) {
	nativeExportAvailable(t)
	w := newWorld(t)
	installNative(t, w)
	next, same := w.bundle("cccccccccccc3333333333333333333333333333"), nativeBundle(t, w, revB)
	w.time = w.time.Add(time.Second)
	if err := w.runOpts(Options{Command: "update", Job: Dashboard, Bundle: same}); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(w.spec(Control).Release, "manifest.json")
	var m Manifest
	if err := json.Unmarshal(w.bytes(manifest), &m); err != nil {
		t.Fatal(err)
	}
	m.Provenance.CatalogueEngine = "example.test/other/catalogue@builtin"
	data, _ := json.Marshal(m)
	put(t, manifest, data, 0600)
	// An update to the dashboard's own revision would repair this entry.
	if err := os.Remove(artifactEntryPath(w)); err != nil {
		t.Fatal(err)
	}
	snapshot := func() string {
		t.Helper()
		var state strings.Builder
		for _, root := range []string{w.h.Paths.Runtime, w.h.Paths.Definition(Dashboard), w.h.Paths.Definition(Control)} {
			if err := filepath.WalkDir(root, func(file string, entry os.DirEntry, err error) error {
				if err == nil && !entry.IsDir() {
					state.WriteString(file + " " + sourceHash(w.bytes(file)) + "\n")
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		return state.String()
	}
	before := snapshot()
	for _, opts := range []Options{
		{Command: "update", Bundle: next},
		{Command: "update", Bundle: same},
		{Command: "restart", Job: Control},
		{Command: "remove"},
	} {
		w.calls = nil
		w.time = w.time.Add(time.Second)
		err := w.runOpts(opts)
		if err == nil || w.launched() || slices.Contains(w.calls, "shutdown") || snapshot() != before {
			t.Fatalf("%s changed an unrecognised installation: %v", opts.Command, err)
		}
	}
}
