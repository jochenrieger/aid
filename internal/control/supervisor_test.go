//go:build unix

package control

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/platform"
)

// Everything here is synthetic: temporary directories, fake children, fake
// probes, a fake manager observer and a fake peer inspector. No process is
// started, no engine, registry or network is touched.

type fakeChild struct {
	mu         sync.Mutex
	pid        int
	start      time.Time
	exited     chan struct{}
	done       bool
	success    bool
	verified   bool
	groupGone  bool
	groupKnown bool
	listens    bool
	signals    []syscall.Signal
	// onSignal decides what a delivered signal does.
	onSignal func(c *fakeChild, sig syscall.Signal)
}

func (c *fakeChild) PID() int                { return c.pid }
func (c *fakeChild) Start() time.Time        { return c.start }
func (c *fakeChild) Exited() <-chan struct{} { return c.exited }
func (c *fakeChild) Success() bool           { c.mu.Lock(); defer c.mu.Unlock(); return c.success }
func (c *fakeChild) exit(success, groupGone bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.done {
		c.done, c.success, c.groupGone = true, success, groupGone
		close(c.exited)
	}
}
func (c *fakeChild) Signal(sig syscall.Signal) error {
	c.mu.Lock()
	if c.done {
		c.mu.Unlock()
		return errExited
	}
	if !c.verified {
		c.mu.Unlock()
		return errUnverified
	}
	c.signals = append(c.signals, sig)
	hook := c.onSignal
	c.mu.Unlock()
	if hook != nil {
		hook(c, sig)
	}
	return nil
}
func (c *fakeChild) GroupGone() (bool, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.done {
		return false, true
	}
	return c.groupGone, c.groupKnown
}
func (c *fakeChild) Listens(family, address string, port int) (bool, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.listens && !c.done && family == "IPv4" && address == "127.0.0.1" && port == 39110, true
}
func (c *fakeChild) sent() []syscall.Signal {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]syscall.Signal(nil), c.signals...)
}

type fakeProcesses struct {
	mu       sync.Mutex
	launches []launch
	children []*fakeChild
	// prepare shapes the next child; fail refuses the spawn.
	prepare func(l launch, c *fakeChild)
	fail    bool
	absent  map[int]bool
}

func (p *fakeProcesses) Spawn(l launch) (child, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fail {
		return nil, errors.New("spawn refused")
	}
	c := &fakeChild{pid: 4000 + len(p.children), start: time.Unix(1700000000, int64(len(p.children))), exited: make(chan struct{}), verified: true, groupKnown: true, listens: true,
		onSignal: func(c *fakeChild, _ syscall.Signal) { c.exit(false, true) }}
	if p.prepare != nil {
		p.prepare(l, c)
	}
	p.launches, p.children = append(p.launches, l), append(p.children, c)
	return c, nil
}
func (p *fakeProcesses) GroupAbsent(pgid int) (bool, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.absent[pgid], true
}
func (p *fakeProcesses) ProcessAbsent(pid int, _ int64) (bool, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.children {
		if c.pid == pid {
			c.mu.Lock()
			done := c.done
			c.mu.Unlock()
			return done, true
		}
	}
	return p.absent[pid], true
}
func (p *fakeProcesses) count() int { p.mu.Lock(); defer p.mu.Unlock(); return len(p.launches) }
func (p *fakeProcesses) child(i int) *fakeChild {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.children[i]
}
func (p *fakeProcesses) launch(i int) launch { p.mu.Lock(); defer p.mu.Unlock(); return p.launches[i] }

// fakeProber answers occupancy and readiness from the same table; a
// missing URL is positively vacant. gets counts the readiness requests per
// URL: an occupancy check never adds one.
type fakeProber struct {
	mu      sync.Mutex
	results map[string]probeResult
	gets    map[string]int
	onProbe func()
}

func (p *fakeProber) answer(url string) probeResult {
	if p.onProbe != nil {
		p.onProbe()
	}
	if result, ok := p.results[url]; ok {
		return result
	}
	return probeResult{Known: true}
}

func (p *fakeProber) Occupy(_ context.Context, e Endpoint) occupancy {
	p.mu.Lock()
	defer p.mu.Unlock()
	result := p.answer(e.URL)
	return occupancy{Occupied: result.Occupied, Known: result.Known, Pinned: result.Pinned}
}

func (p *fakeProber) Ready(_ context.Context, e Endpoint) probeResult {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.gets == nil {
		p.gets = map[string]int{}
	}
	p.gets[e.URL]++
	return p.answer(e.URL)
}

func (p *fakeProber) requests(url string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.gets[url]
}
func (p *fakeProber) set(url string, r probeResult) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.results[url] = r
}

type fakeObserver struct {
	mu   sync.Mutex
	next ddevObservation
	// onObserve runs before every observation, outside the lock.
	onObserve func()
	// project, when set, shapes the observation of one name and root.
	project func(name, root string, o *ddevObservation)
	asked   []string
}

func (o *fakeObserver) Observe(_ context.Context, name, root string) ddevObservation {
	o.mu.Lock()
	hook := o.onObserve
	o.mu.Unlock()
	if hook != nil {
		hook()
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.asked = append(o.asked, name+"@"+root)
	out := o.next
	out.Containers = append([]ddevContainer(nil), o.next.Containers...)
	if o.project != nil {
		o.project(name, root, &out)
	}
	return out
}
func (o *fakeObserver) targets() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.asked...)
}
func (o *fakeObserver) set(mutate func(*ddevObservation)) {
	o.mu.Lock()
	defer o.mu.Unlock()
	mutate(&o.next)
}

type fakePeers struct {
	start      time.Time
	executable string
	uid        int64
}

func (p fakePeers) PeerPID(*net.UnixConn) (int, platform.Outcome) { return os.Getpid(), platform.Found }
func (p fakePeers) Identity(int) (platform.RawIdentity, platform.Outcome) {
	return platform.RawIdentity{UID: p.uid, Start: p.start}, platform.Found
}
func (p fakePeers) Executable(int) ([]byte, platform.Outcome) {
	return []byte(p.executable), platform.Found
}

const (
	commandURL = "http://127.0.0.1:39110/"
	webURL     = "https://synthetic-project.ddev.site/"
	viteURL    = "https://vite.synthetic-project.ddev.site/@vite/client"
)

type harness struct {
	t         *testing.T
	stateDir  string
	root      string
	processes *fakeProcesses
	prober    *fakeProber
	observer  *fakeObserver
	peers     fakePeers
	s         *Supervisor
}

// newHarness builds a private synthetic state directory and checkout. The
// socket path must stay short, so the directory lives directly below /tmp.
func newHarness(t *testing.T) *harness {
	t.Helper()
	base, err := os.MkdirTemp("/tmp", "aidc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	base, _ = filepath.EvalSymlinks(base)
	h := &harness{t: t, stateDir: filepath.Join(base, "state"), root: filepath.Join(base, "checkout"),
		processes: &fakeProcesses{absent: map[int]bool{}}, prober: &fakeProber{results: map[string]probeResult{}},
		observer: &fakeObserver{}, peers: fakePeers{start: time.Unix(1700000000, 5), executable: "/synthetic/bin/aid-control", uid: int64(os.Getuid())}}
	for _, directory := range []string{h.stateDir, h.root, filepath.Join(h.root, "app"), filepath.Join(h.root, ".ddev", "commands", "web"), filepath.Join(base, "bin")} {
		if err = os.MkdirAll(directory, 0700); err != nil {
			t.Fatal(err)
		}
	}
	h.write("app/package.json", `{"scripts":{"dev":"node scripts/dev.mjs"}}`, 0600)
	h.write(".ddev/config.yaml", "name: synthetic-project\ntype: php\n", 0600)
	h.write(".ddev/commands/web/vite", "#!/bin/sh\n", 0700)
	h.write("../bin/server", "#!/bin/sh\n", 0700)
	h.write("../bin/ddev", "synthetic manager binary\n", 0700)
	h.write("../bin/helper", "synthetic helper\n", 0700)
	previous := managerBuild
	managerBuild = func(io.ReaderAt) (string, string, error) { return ddevCommand, ddevVersion, nil }
	t.Cleanup(func() { managerBuild = previous })
	h.observer.next = ddevObservation{Engine: "engine-a", DockerHost: "unix:///synthetic/engine.sock", Registered: true, Declared: true, VersionVerified: true, LocalOnly: true, HelpersPresent: true}
	return h
}

func (h *harness) write(relative, content string, mode os.FileMode) {
	h.t.Helper()
	if err := os.WriteFile(filepath.Join(h.root, relative), []byte(content), mode); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) bin(name string) string { return filepath.Join(filepath.Dir(h.root), "bin", name) }

func (h *harness) commandEnrollment() Enrollment {
	return Enrollment{Schema: EnrollmentSchema, RecordKey: "synthetic/record", SurfaceID: "gallery", Label: "Synthetic gallery", Manager: ManagerCommand,
		Root: h.root, Cwd: filepath.Join(h.root, "app"),
		Command:   &CommandRecipe{Executable: h.bin("server"), Args: []string{"dev"}, Env: map[string]string{"PATH": "/usr/bin:/bin"}},
		Inputs:    []string{"app/package.json"},
		Readiness: []Endpoint{{ID: "web", URL: commandURL, Phase: PhaseCommand, Open: true}}, StartSeconds: 1, StopSeconds: 1}
}

func (h *harness) ddevEnrollment() Enrollment {
	return Enrollment{Schema: EnrollmentSchema, RecordKey: "synthetic/ddev-record", SurfaceID: "web", Label: "Synthetic site", Manager: ManagerDDEV,
		Root: h.root, Cwd: h.root,
		DDEV:         &DDEVRecipe{Executable: h.bin("ddev"), Name: "synthetic-project", Version: ddevVersion, Path: "/usr/bin:/bin", Vite: true, Prerequisites: []string{h.bin("helper")}},
		Inputs:       []string{".ddev/config.yaml", ".ddev/commands/web/vite"},
		Readiness:    []Endpoint{{ID: "web", URL: webURL, Phase: PhaseEnvironment, Open: true}, {ID: "vite", URL: viteURL, Phase: PhaseVite}},
		StartSeconds: 2, StopSeconds: 2}
}

func (h *harness) enroll(e Enrollment) string {
	h.t.Helper()
	data, _ := json.Marshal(e)
	file := filepath.Join(filepath.Dir(h.root), "enrollment.json")
	if err := os.WriteFile(file, data, 0600); err != nil {
		h.t.Fatal(err)
	}
	record, err := Enroll(h.stateDir, file, time.Now())
	if err != nil {
		h.t.Fatalf("enroll: %v", err)
	}
	return record.ID
}

func (h *harness) supervise() *Supervisor {
	h.t.Helper()
	s, err := NewSupervisor(Config{StateDir: h.stateDir, Peers: h.peers, Processes: h.processes, Prober: h.prober, DDEV: h.observer,
		Home: "/synthetic/home", User: "synthetic", TempDir: "/tmp", Tick: 5 * time.Millisecond, Poll: 2 * time.Millisecond, Grace: 40 * time.Millisecond})
	if err != nil {
		h.t.Fatalf("supervisor: %v", err)
	}
	h.s = s
	return s
}

func (h *harness) entry(id string) Entry {
	for _, item := range h.s.View(context.Background()).Enrollments {
		if item.ID == id {
			return item
		}
	}
	h.t.Fatalf("no entry %s", id)
	return Entry{}
}

func (h *harness) act(id, action string) (Envelope, error) {
	item := h.entry(id)
	return h.s.Act(context.Background(), Action{ID: id, Action: action, Epoch: h.s.epoch, Revision: item.Revision, RunID: item.RunID})
}

func (h *harness) await(id string, what string, condition func(Entry) bool) Entry {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		item := h.entry(id)
		if condition(item) {
			return item
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out waiting for %s: %+v", what, item)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func settled(state string) func(Entry) bool {
	return func(e Entry) bool { return e.State == state && (e.CanStart || e.CanStop || state != StateRunning) }
}

func reasonOf(err error) string {
	var refused *Error
	if errors.As(err, &refused) {
		return string(refused.Code) + "/" + refused.Reason
	}
	return ""
}

func (h *harness) receiptExists(id string) bool {
	_, err := os.Lstat(receiptPath(ControlDirectory(h.stateDir), id))
	return err == nil
}

func (h *harness) ready(urls ...string) {
	for _, url := range urls {
		h.prober.set(url, probeResult{Ready: true, Occupied: true, Known: true})
	}
}

func (h *harness) vacant(urls ...string) {
	for _, url := range urls {
		h.prober.set(url, probeResult{Known: true})
	}
}

func TestCommandStartStopOwnsExactlyItsGroup(t *testing.T) {
	h := newHarness(t)
	id := h.enroll(h.commandEnrollment())
	h.supervise()
	if item := h.entry(id); !item.CanStart || item.CanStop || item.State != StateStopped || item.URL != "" {
		t.Fatalf("initial entry: %+v", item)
	}
	h.processes.prepare = func(_ launch, c *fakeChild) {
		h.ready(commandURL)
		c.onSignal = func(c *fakeChild, _ syscall.Signal) { h.vacant(commandURL); c.exit(false, true) }
	}
	stale := h.entry(id)
	envelope, err := h.act(id, ActionStart)
	if err != nil || envelope.Enrollments[0].State != StateStarting || envelope.Enrollments[0].RunID == "" || envelope.Enrollments[0].CanStart {
		t.Fatalf("accepted start: %v %+v", err, envelope.Enrollments)
	}
	if !h.receiptExists(id) {
		t.Fatal("the intent must be stored before the answer")
	}
	// A replay of the accepted action and a start during the transition
	// never spawn a second process.
	if _, err = h.s.Act(context.Background(), Action{ID: id, Action: ActionStart, Epoch: h.s.epoch, Revision: stale.Revision, RunID: stale.RunID}); reasonOf(err) != "conflict/stale_request" {
		t.Fatalf("replay: %v", err)
	}
	running := h.await(id, "running", settled(StateRunning))
	if running.Readiness != ReadinessReady || running.URL != commandURL || !running.CanStop || running.CanStart {
		t.Fatalf("running entry: %+v", running)
	}
	if _, err = h.act(id, ActionStart); reasonOf(err) != "conflict/not_permitted" {
		t.Fatalf("second start: %v", err)
	}
	if h.processes.count() != 1 {
		t.Fatalf("spawned %d processes", h.processes.count())
	}
	started := h.processes.launch(0)
	if started.Path != h.bin("server") || len(started.Args) != 1 || started.Args[0] != "dev" || started.Dir != filepath.Join(h.root, "app") {
		t.Fatalf("launch: %+v", started)
	}
	// The environment is the enrolled one plus the fixed identity values;
	// nothing ambient leaks in.
	t.Setenv("AID_SYNTHETIC_SECRET", "must-not-leak")
	if joined := strings.Join(started.Env, "\n"); joined != "HOME=/synthetic/home\nLOGNAME=synthetic\nPATH=/usr/bin:/bin\nTMPDIR=/tmp\nUSER=synthetic" {
		t.Fatalf("environment: %q", joined)
	}
	if _, err = h.act(id, ActionStop); err != nil {
		t.Fatalf("stop: %v", err)
	}
	stopped := h.await(id, "stopped", settled(StateStopped))
	if !stopped.CanStart || stopped.URL != "" || stopped.Reason != "" {
		t.Fatalf("stopped entry: %+v", stopped)
	}
	if sent := h.processes.child(0).sent(); len(sent) != 1 || sent[0] != syscall.SIGTERM {
		t.Fatalf("signals: %v", sent)
	}
	if h.receiptExists(id) {
		t.Fatal("a proven stop removes the receipt")
	}
	if err = h.s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

func TestStaleEpochRevisionAndRunAreRefused(t *testing.T) {
	h := newHarness(t)
	id := h.enroll(h.commandEnrollment())
	h.supervise()
	item := h.entry(id)
	for name, action := range map[string]Action{
		"epoch":    {ID: id, Action: ActionStart, Epoch: "e-other", Revision: item.Revision},
		"revision": {ID: id, Action: ActionStart, Epoch: h.s.epoch, Revision: item.Revision + 1},
		"run":      {ID: id, Action: ActionStart, Epoch: h.s.epoch, Revision: item.Revision, RunID: "r-other"},
	} {
		if envelope, err := h.s.Act(context.Background(), action); reasonOf(err) != "conflict/stale_request" || len(envelope.Enrollments) != 1 {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := h.s.Act(context.Background(), Action{ID: "en-unknown", Action: ActionStart, Epoch: h.s.epoch}); reasonOf(err) != "not_found/unknown_enrollment" {
		t.Fatalf("unknown: %v", err)
	}
	if _, err := h.s.Act(context.Background(), Action{ID: id, Action: "restart", Epoch: h.s.epoch}); reasonOf(err) != "invalid/invalid_request" {
		t.Fatalf("invalid: %v", err)
	}
	if _, err := h.act(id, ActionStop); reasonOf(err) != "conflict/not_permitted" {
		t.Fatalf("stop without a run: %v", err)
	}
	if h.processes.count() != 0 || h.receiptExists(id) {
		t.Fatal("a refused action must leave no trace")
	}
}

func TestBusyPortIsExternalAndNeverStopped(t *testing.T) {
	h := newHarness(t)
	id := h.enroll(h.commandEnrollment())
	h.supervise()
	h.ready(commandURL)
	if _, err := h.act(id, ActionStart); err != nil {
		t.Fatal(err)
	}
	external := h.await(id, "external", settled(StateExternal))
	if external.CanStop || external.CanStart || external.Reason != ReasonStartedOutside || h.processes.count() != 0 || h.receiptExists(id) {
		t.Fatalf("external entry: %+v", external)
	}
	if _, err := h.act(id, ActionStop); reasonOf(err) != "conflict/not_permitted" {
		t.Fatalf("stop of an external server: %v", err)
	}
	// The background observation reports it too and offers the URL.
	h.s.startLoop()
	h.await(id, "external with url", func(e Entry) bool { return e.State == StateExternal && e.URL == commandURL })
}

func TestSetupDriftBlocksStart(t *testing.T) {
	h := newHarness(t)
	id := h.enroll(h.commandEnrollment())
	h.supervise()
	h.write("app/package.json", `{"scripts":{"dev":"something else"}}`, 0600)
	if _, err := h.act(id, ActionStart); err != nil {
		t.Fatal(err)
	}
	blocked := h.await(id, "blocked", func(e Entry) bool { return e.Reason == ReasonSetupNeedsReview })
	if blocked.CanStart || blocked.State != StateStopped || h.processes.count() != 0 || h.receiptExists(id) {
		t.Fatalf("drifted entry: %+v", blocked)
	}
	// Renewing the enrollment is the only way back.
	h.enroll(h.commandEnrollment())
	h.s.reload(false)
	h.s.observeIdle(h.s.entries[id], h.s.entries[id].generation)
	if renewed := h.entry(id); !renewed.CanStart || renewed.Reason != "" {
		t.Fatalf("renewed entry: %+v", renewed)
	}
}

func TestLeaderExitWithDescendantsIsUnresolvedAndNeverSignalled(t *testing.T) {
	h := newHarness(t)
	id := h.enroll(h.commandEnrollment())
	h.supervise()
	h.processes.prepare = func(_ launch, c *fakeChild) { h.ready(commandURL) }
	h.act(id, ActionStart)
	h.await(id, "running", settled(StateRunning))
	leader := h.processes.child(0)
	// The leader ends by itself; its group does not empty.
	leader.exit(false, false)
	h.s.startLoop()
	unknown := h.await(id, "unknown", settled(StateUnknown))
	if unknown.CanStart || unknown.CanStop || unknown.Reason != ReasonOwnershipUnknown || !h.receiptExists(id) || len(leader.sent()) != 0 {
		t.Fatalf("unresolved entry: %+v signals %v", unknown, leader.sent())
	}
	if _, err := h.act(id, ActionStart); reasonOf(err) != "conflict/not_permitted" {
		t.Fatalf("start over an unresolved run: %v", err)
	}
	// Reconciliation refuses until absence is proven, and adopts nothing.
	if err := h.s.Reconcile(id); reasonOf(err) != "conflict/ownership_unknown" {
		t.Fatalf("reconcile with a live group: %v", err)
	}
	h.processes.absent[leader.pid] = true
	if err := h.s.Reconcile(id); reasonOf(err) != "conflict/ownership_unknown" {
		t.Fatalf("reconcile with an occupied endpoint: %v", err)
	}
	h.vacant(commandURL)
	if err := h.s.Reconcile(id); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if cleared := h.entry(id); cleared.State != StateStopped || !cleared.CanStart || h.receiptExists(id) {
		t.Fatalf("reconciled entry: %+v", cleared)
	}
}

func TestUnverifiedLeaderIsNotSignalled(t *testing.T) {
	h := newHarness(t)
	id := h.enroll(h.commandEnrollment())
	h.supervise()
	h.processes.prepare = func(_ launch, c *fakeChild) { h.ready(commandURL); c.verified = false }
	h.act(id, ActionStart)
	h.await(id, "running", settled(StateRunning))
	h.act(id, ActionStop)
	failed := h.await(id, "stop failure", func(e Entry) bool { return e.Reason == ReasonStopTimeout && e.CanStop })
	if failed.State != StateFailed || len(h.processes.child(0).sent()) != 0 || !h.receiptExists(id) {
		t.Fatalf("entry: %+v", failed)
	}
	if err := h.s.Close(); err == nil {
		t.Fatal("the supervisor must not close while it owns a run")
	}
}

func TestKillOnlyAfterTermAndPortStillBusyIsNotStopped(t *testing.T) {
	h := newHarness(t)
	id := h.enroll(h.commandEnrollment())
	h.supervise()
	h.processes.prepare = func(_ launch, c *fakeChild) {
		h.ready(commandURL)
		c.onSignal = func(c *fakeChild, sig syscall.Signal) {
			if sig == syscall.SIGKILL {
				c.exit(false, true)
			}
		}
	}
	h.act(id, ActionStart)
	h.await(id, "running", settled(StateRunning))
	h.act(id, ActionStop)
	// The group is gone but the port still answers: somebody else's.
	after := h.await(id, "external", settled(StateExternal))
	if sent := h.processes.child(0).sent(); len(sent) != 2 || sent[0] != syscall.SIGTERM || sent[1] != syscall.SIGKILL {
		t.Fatalf("signals: %v", sent)
	}
	if after.CanStop || after.CanStart {
		t.Fatalf("entry: %+v", after)
	}
}

func TestStartTimeoutKeepsStopAuthority(t *testing.T) {
	h := newHarness(t)
	id := h.enroll(h.commandEnrollment())
	h.supervise()
	h.act(id, ActionStart)
	failed := h.await(id, "start timeout", func(e Entry) bool { return e.Reason == ReasonStartTimeout })
	if failed.State != StateFailed || !failed.CanStop || failed.CanStart || failed.URL != "" || failed.Readiness != ReadinessFailed {
		t.Fatalf("entry: %+v", failed)
	}
	h.act(id, ActionStop)
	h.await(id, "stopped", settled(StateStopped))
}

func TestAnswerWithoutOwnedListenerIsNotRunReadiness(t *testing.T) {
	h := newHarness(t)
	id := h.enroll(h.commandEnrollment())
	h.supervise()
	// Another process took the port after the preflight: the endpoint
	// answers, but no member of the owned group listens on it.
	h.processes.prepare = func(_ launch, c *fakeChild) { h.ready(commandURL); c.listens = false }
	h.act(id, ActionStart)
	separate := h.await(id, "unattributed", func(e Entry) bool { return e.Reason == ReasonEndpointUnattributed })
	if separate.State != StateRunning || separate.Readiness == ReadinessReady || separate.URL != "" || !separate.CanStop {
		t.Fatalf("entry: %+v", separate)
	}
	// Once the owned group holds the listener, the run is ready.
	h.processes.child(0).mu.Lock()
	h.processes.child(0).listens = true
	h.processes.child(0).mu.Unlock()
	h.s.startLoop()
	h.await(id, "ready", func(e Entry) bool { return e.Readiness == ReadinessReady && e.URL == commandURL && e.Reason == "" })
}

func TestIntentFailureSpawnsNothing(t *testing.T) {
	h := newHarness(t)
	id := h.enroll(h.commandEnrollment())
	h.supervise()
	receipts := filepath.Join(ControlDirectory(h.stateDir), receiptsName)
	os.Chmod(receipts, 0500)
	defer os.Chmod(receipts, 0700)
	if _, err := h.act(id, ActionStart); reasonOf(err) != "unavailable/persist_failed" {
		t.Fatalf("start without a durable intent: %v", err)
	}
	if item := h.entry(id); item.State != StateStopped || item.RunID != "" || h.processes.count() != 0 {
		t.Fatalf("entry: %+v", item)
	}
}

func TestRestartNeverRecoversAuthority(t *testing.T) {
	h := newHarness(t)
	id := h.enroll(h.commandEnrollment())
	first := h.supervise()
	h.processes.prepare = func(_ launch, c *fakeChild) { h.ready(commandURL) }
	h.act(id, ActionStart)
	h.await(id, "running", settled(StateRunning))
	// A second supervisor cannot take the state while the first holds it.
	if _, err := NewSupervisor(first.config); err == nil || !strings.Contains(err.Error(), "already-running") {
		t.Fatalf("second owner: %v", err)
	}
	// The first one ends unexpectedly: its lock goes, its receipt stays.
	syscall.Flock(int(first.lock.Fd()), syscall.LOCK_UN)
	first.lock.Close()
	second := h.supervise()
	if second.epoch == first.epoch {
		t.Fatal("a restart must begin a new epoch")
	}
	lost := h.entry(id)
	if lost.State != StateUnknown || lost.Reason != ReasonOwnershipUnknown || lost.CanStart || lost.CanStop {
		t.Fatalf("entry after restart: %+v", lost)
	}
	for _, action := range []string{ActionStart, ActionStop} {
		if _, err := h.act(id, action); reasonOf(err) != "conflict/not_permitted" {
			t.Fatalf("%s after restart: %v", action, err)
		}
	}
	if h.processes.count() != 1 || len(h.processes.child(0).sent()) != 0 {
		t.Fatal("a restart must neither spawn nor signal")
	}
}

func container(id byte, service, state, health string) ddevContainer {
	return ddevContainer{ID: strings.Repeat(string(rune('a'+id)), 64), Service: service, State: state, Health: health}
}

// scriptedManager makes the fake manager behave: start creates containers,
// stop removes them, vite stays up.
func (h *harness) scriptedManager() {
	h.processes.prepare = func(l launch, c *fakeChild) {
		switch l.Args[len(l.Args)-1] {
		case "start":
			h.observer.set(func(o *ddevObservation) {
				o.Containers = []ddevContainer{container(0, "web", "running", "healthy"), container(1, "db", "running", "healthy")}
			})
			h.ready(webURL)
			c.exit(true, true)
		case "vite":
			h.ready(viteURL)
		case "stop":
			h.observer.set(func(o *ddevObservation) { o.Containers = nil })
			h.vacant(webURL, viteURL)
			c.exit(true, true)
		}
	}
}

func TestDDEVStartViteAndStopUseOnlyTheFixedRecipe(t *testing.T) {
	h := newHarness(t)
	id := h.enroll(h.ddevEnrollment())
	h.supervise()
	h.scriptedManager()
	t.Setenv("DOCKER_HOST", "tcp://remote.example:2375")
	t.Setenv("DOCKER_CONTEXT", "remote")
	if _, err := h.act(id, ActionStart); err != nil {
		t.Fatal(err)
	}
	running := h.await(id, "running", settled(StateRunning))
	if running.URL != webURL || running.Readiness != ReadinessReady || len(running.Phases) != 2 || running.Phases[0].State != StateRunning || running.Phases[1].Readiness != ReadinessReady {
		t.Fatalf("running entry: %+v", running)
	}
	if len(running.Notes) != 1 || running.Notes[0] != noteHooksSkipped {
		t.Fatalf("notes: %v", running.Notes)
	}
	h.act(id, ActionStop)
	stopped := h.await(id, "stopped", settled(StateStopped))
	if !stopped.CanStart || h.receiptExists(id) {
		t.Fatalf("stopped entry: %+v", stopped)
	}
	want := [][]string{{"--skip-hooks", "start"}, {"--skip-hooks", "vite"}, {"--skip-hooks", "stop"}}
	if h.processes.count() != len(want) {
		t.Fatalf("manager invocations: %d", h.processes.count())
	}
	for i, arguments := range want {
		started := h.processes.launch(i)
		if started.Path != h.bin("ddev") || strings.Join(started.Args, " ") != strings.Join(arguments, " ") || started.Dir != h.root {
			t.Fatalf("invocation %d: %+v", i, started)
		}
		environment := strings.Join(started.Env, "\n")
		if !strings.Contains(environment, "DOCKER_HOST=unix:///synthetic/engine.sock") || strings.Contains(environment, "remote") || strings.Contains(environment, "DOCKER_CONTEXT") || !strings.Contains(environment, "DDEV_NO_INSTRUMENTATION=true") {
			t.Fatalf("invocation %d environment: %q", i, environment)
		}
	}
	// Vite was ended by its owned group before the manager stop.
	if sent := h.processes.child(1).sent(); len(sent) != 1 || sent[0] != syscall.SIGTERM {
		t.Fatalf("vite signals: %v", sent)
	}
}

func TestDDEVAdmissionRefusesEverythingButProvenAbsence(t *testing.T) {
	cases := map[string]struct {
		mutate func(*ddevObservation)
		state  string
		reason string
	}{
		"engine unverified": {func(o *ddevObservation) { o.Code = "engine-listener-unverified" }, StateFailed, ReasonEngineUnverified},
		"no binding":        {func(o *ddevObservation) { o.DockerHost = "" }, StateFailed, ReasonEngineUnverified},
		"not registered":    {func(o *ddevObservation) { o.Registered = false }, StateFailed, ReasonAdmissionIncomplete},
		"name not declared": {func(o *ddevObservation) { o.Declared = false }, StateFailed, ReasonAdmissionIncomplete},
		"label conflict":    {func(o *ddevObservation) { o.Conflict = true }, StateFailed, ReasonAdmissionIncomplete},
		"bound to all":      {func(o *ddevObservation) { o.LocalOnly = false }, StateFailed, ReasonAdmissionIncomplete},
		"other version":     {func(o *ddevObservation) { o.VersionVerified = false }, StateFailed, ReasonPrerequisiteMissing},
		"helper missing":    {func(o *ddevObservation) { o.HelpersPresent = false }, StateFailed, ReasonPrerequisiteMissing},
		"already running":   {func(o *ddevObservation) { o.Containers = []ddevContainer{container(0, "web", "running", "healthy")} }, StateExternal, ReasonStartedOutside},
		"auxiliary container": {func(o *ddevObservation) {
			o.Containers = []ddevContainer{{ID: strings.Repeat("c", 64), Service: "web", State: "exited", OneOff: true}}
		}, StateFailed, ReasonAdmissionIncomplete},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			id := h.enroll(h.ddevEnrollment())
			h.supervise()
			h.observer.set(test.mutate)
			if _, err := h.act(id, ActionStart); err != nil {
				t.Fatal(err)
			}
			refused := h.await(id, test.state, func(e Entry) bool { return e.State == test.state && e.Reason == test.reason })
			if refused.CanStop || h.processes.count() != 0 || h.receiptExists(id) {
				t.Fatalf("entry: %+v, invocations %d", refused, h.processes.count())
			}
		})
	}
}

func TestDDEVStopRefusesReplacedContainersAndEngine(t *testing.T) {
	for name, replace := range map[string]func(*ddevObservation){
		"container": func(o *ddevObservation) { o.Containers[0] = container(7, "web", "running", "healthy") },
		"engine":    func(o *ddevObservation) { o.Engine = "engine-b" },
		"identity":  func(o *ddevObservation) { o.Registered = false },
		"coverage":  func(o *ddevObservation) { o.Code = "engine-deadline" },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			enrollment := h.ddevEnrollment()
			enrollment.DDEV.Vite, enrollment.Readiness, enrollment.Inputs = false, enrollment.Readiness[:1], enrollment.Inputs[:1]
			id := h.enroll(enrollment)
			h.supervise()
			h.scriptedManager()
			h.act(id, ActionStart)
			h.await(id, "running", settled(StateRunning))
			h.observer.set(replace)
			h.act(id, ActionStop)
			unknown := h.await(id, "unknown", settled(StateUnknown))
			if unknown.Reason != ReasonOwnershipUnknown || unknown.CanStart || unknown.CanStop || !h.receiptExists(id) {
				t.Fatalf("entry: %+v", unknown)
			}
			if h.processes.count() != 1 {
				t.Fatalf("the manager stop ran without a verified binding: %d invocations", h.processes.count())
			}
		})
	}
}

// One read during which the engine's processes changed says nothing about the
// run: it is read again and costs neither the start nor the Stop.
func TestDDEVReadsAChangedEngineAgain(t *testing.T) {
	h := newHarness(t)
	enrollment := h.ddevEnrollment()
	enrollment.DDEV.Vite, enrollment.Readiness, enrollment.Inputs = false, enrollment.Readiness[:1], enrollment.Inputs[:1]
	id := h.enroll(enrollment)
	reads := 0
	h.observer.project = func(_, _ string, o *ddevObservation) {
		if reads++; reads%2 == 1 {
			*o = ddevObservation{Code: "engine-listener-changed"}
		}
	}
	h.supervise()
	h.scriptedManager()
	h.act(id, ActionStart)
	h.await(id, "running", settled(StateRunning))
	h.act(id, ActionStop)
	h.await(id, "stopped", func(e Entry) bool { return e.State == StateStopped && e.CanStart })
}

func TestDDEVFailedStartGrantsNoAuthority(t *testing.T) {
	h := newHarness(t)
	id := h.enroll(h.ddevEnrollment())
	h.supervise()
	// The manager fails and leaves a container behind.
	h.processes.prepare = func(_ launch, c *fakeChild) {
		h.observer.set(func(o *ddevObservation) { o.Containers = []ddevContainer{container(0, "db", "running", "healthy")} })
		c.exit(false, true)
	}
	h.act(id, ActionStart)
	partial := h.await(id, "unknown", settled(StateUnknown))
	if partial.CanStop || partial.CanStart || !h.receiptExists(id) || h.processes.count() != 1 {
		t.Fatalf("entry: %+v", partial)
	}
	// Reconciliation needs the containers gone, proven on a complete read.
	if err := h.s.Reconcile(id); reasonOf(err) != "conflict/ownership_unknown" {
		t.Fatalf("reconcile with a container: %v", err)
	}
	h.observer.set(func(o *ddevObservation) { o.Containers = nil })
	if err := h.s.Reconcile(id); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	// A clean failure, by contrast, leaves nothing and stays startable.
	h.processes.prepare = func(_ launch, c *fakeChild) { c.exit(false, true) }
	h.act(id, ActionStart)
	failed := h.await(id, "failed", func(e Entry) bool { return e.State == StateFailed && e.Reason == ReasonStartFailed })
	if !failed.CanStart || failed.CanStop || h.receiptExists(id) {
		t.Fatalf("entry: %+v", failed)
	}
}

func TestDDEVViteFailureIsPartialAndStoppable(t *testing.T) {
	h := newHarness(t)
	id := h.enroll(h.ddevEnrollment())
	h.supervise()
	h.scriptedManager()
	scripted := h.processes.prepare
	h.processes.prepare = func(l launch, c *fakeChild) {
		if l.Args[len(l.Args)-1] == "vite" {
			c.exit(false, true)
			return
		}
		scripted(l, c)
	}
	h.act(id, ActionStart)
	partial := h.await(id, "partial", func(e Entry) bool { return e.Reason == ReasonPartial })
	if partial.State != StateFailed || !partial.CanStop || partial.CanStart || partial.Phases[0].State != StateRunning || partial.Phases[1].State != StateFailed {
		t.Fatalf("entry: %+v", partial)
	}
	h.act(id, ActionStop)
	h.await(id, "stopped", func(e Entry) bool { return e.State == StateStopped && e.CanStart })
}

func TestDDEVUnsettledViteDoesNotBlockEnvironmentStop(t *testing.T) {
	h := newHarness(t)
	id := h.enroll(h.ddevEnrollment())
	h.supervise()
	h.scriptedManager()
	scripted := h.processes.prepare
	h.processes.prepare = func(l launch, c *fakeChild) {
		scripted(l, c)
		if l.Args[len(l.Args)-1] == "vite" {
			c.verified = false
		}
	}
	h.act(id, ActionStart)
	h.await(id, "running", settled(StateRunning))
	h.act(id, ActionStop)
	unknown := h.await(id, "unknown", settled(StateUnknown))
	if h.processes.count() != 3 || unknown.Phases[0].State != StateStopped || unknown.Phases[1].State != StateUnknown || len(h.processes.child(1).sent()) != 0 || !h.receiptExists(id) {
		t.Fatalf("entry: %+v, invocations %d", unknown, h.processes.count())
	}
}

func TestClientVerifiesTheSupervisorBeforeAnyRequest(t *testing.T) {
	h := newHarness(t)
	id := h.enroll(h.commandEnrollment())
	client := newClient(h.stateDir, h.peers)
	if view := client.View(context.Background()); view.Availability != AvailabilityUnavailable || view.Reason != ReasonSupervisorAbsent || view.Enrollments == nil {
		t.Fatalf("no supervisor: %+v", view)
	}
	s := h.supervise()
	s.config.Source = &boundSource{proof: boundTestContext, records: []Installed{s.entries[id].record}}
	s.refreshSource(true)
	served := make(chan error, 1)
	go func() { served <- s.Serve() }()
	deadline := time.Now().Add(5 * time.Second)
	var view Envelope
	for view = client.View(context.Background()); view.Availability != AvailabilityOK && time.Now().Before(deadline); view = client.View(context.Background()) {
		time.Sleep(2 * time.Millisecond)
	}
	if view.Availability != AvailabilityOK || view.Epoch != s.epoch || len(view.Enrollments) != 1 || view.Schema != Schema {
		t.Fatalf("view: %+v", view)
	}
	if info, err := os.Lstat(filepath.Join(ControlDirectory(h.stateDir), socketName)); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("socket mode: %v %v", info, err)
	}
	h.processes.prepare = func(_ launch, c *fakeChild) { h.ready(commandURL) }
	item := view.Enrollments[0]
	if _, err := client.Act(context.Background(), Action{ID: id, Action: ActionStart, Epoch: view.Epoch, Revision: item.Revision, RunID: item.RunID}); reasonOf(err) != "unavailable/source_unavailable" || h.processes.count() != 0 {
		t.Fatal("unbound action accepted", err)
	}
	accepted, proof, err := client.ActBound(context.Background(), boundTestContext, Action{ID: id, Action: ActionStart, Epoch: view.Epoch, Revision: item.Revision, RunID: item.RunID})
	if err != nil || proof != boundTestContext || accepted.Enrollments[0].State != StateStarting {
		t.Fatalf("act: %v %+v", err, accepted)
	}
	conflicted, _, err := client.ActBound(context.Background(), boundTestContext, Action{ID: id, Action: ActionStart, Epoch: view.Epoch, Revision: item.Revision, RunID: item.RunID})
	if reasonOf(err) != "conflict/stale_request" || len(conflicted.Enrollments) != 1 {
		t.Fatalf("replay over the socket: %v", err)
	}
	if _, err = client.Act(context.Background(), Action{ID: "NOT VALID", Action: ActionStart, Epoch: view.Epoch}); reasonOf(err) != "invalid/invalid_request" {
		t.Fatalf("invalid action: %v", err)
	}
	// A listener that is not the process of the epoch receipt gets nothing.
	for name, other := range map[string]fakePeers{
		"start":      {start: time.Unix(1, 1), executable: h.peers.executable, uid: h.peers.uid},
		"executable": {start: h.peers.start, executable: "/synthetic/other", uid: h.peers.uid},
		"user":       {start: h.peers.start, executable: h.peers.executable, uid: h.peers.uid + 1},
	} {
		if view := newClient(h.stateDir, other).View(context.Background()); view.Reason != ReasonSupervisorUnverified || len(view.Enrollments) != 0 {
			t.Fatalf("%s: %+v", name, view)
		}
	}
	if view := newClient(h.stateDir, nil).View(context.Background()); view.Reason != ReasonPeerUnsupported {
		t.Fatalf("no peer verification: %+v", view)
	}
	// Shutdown is refused while a run is owned and happens after it stops.
	h.await(id, "running", settled(StateRunning))
	if _, err = client.Shutdown(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if client.View(context.Background()).Availability != AvailabilityOK {
		t.Fatal("the supervisor ended while it owned a run")
	}
	h.processes.child(0).onSignal = func(c *fakeChild, _ syscall.Signal) { h.vacant(commandURL); c.exit(false, true) }
	if _, err = client.Shutdown(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-served:
		if err != nil {
			t.Fatalf("serve: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the supervisor did not end after its runs stopped")
	}
	<-s.Done()
	deadline = time.Now().Add(5 * time.Second)
	for client.View(context.Background()).Reason != ReasonSupervisorAbsent {
		if time.Now().After(deadline) {
			t.Fatalf("after shutdown: %+v", client.View(context.Background()))
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestSocketPathOfAnotherKindStopsTheStart(t *testing.T) {
	h := newHarness(t)
	h.enroll(h.commandEnrollment())
	s := h.supervise()
	if err := os.WriteFile(filepath.Join(ControlDirectory(h.stateDir), socketName), []byte("not a socket"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.Serve(); !errors.Is(err, errUnsafe) {
		t.Fatalf("serve over a foreign path: %v", err)
	}
}

func (h *harness) storedReceipt(id string) receipt {
	h.t.Helper()
	stored, err := readReceipt(ControlDirectory(h.stateDir), id)
	if err != nil {
		h.t.Fatalf("receipt: %v", err)
	}
	return stored
}

// A crash between a spawn and its record must leave durable evidence that an
// unrecorded child may live. The receipt on disk at the moment of every
// spawn is exactly what such a crash would leave behind.
func TestEverySpawnIsAnnouncedDurablyFirst(t *testing.T) {
	h := newHarness(t)
	id := h.enroll(h.ddevEnrollment())
	h.supervise()
	h.scriptedManager()
	scripted := h.processes.prepare
	atSpawn := map[string]receipt{}
	h.processes.prepare = func(l launch, c *fakeChild) {
		atSpawn[l.Args[len(l.Args)-1]], _ = readReceipt(ControlDirectory(h.stateDir), id)
		scripted(l, c)
	}
	if accepted := h.storedReceiptAfterStart(id); accepted.Stage != stageAccepted || accepted.Pending != "" {
		t.Fatalf("receipt after acceptance: %+v", accepted)
	}
	h.await(id, "running", settled(StateRunning))
	h.act(id, ActionStop)
	h.await(id, "stopped", settled(StateStopped))
	for label, children := range map[string]int{"start": 0, "vite": 1, "stop": 2} {
		stored := atSpawn[label]
		if stored.Pending != label || len(stored.Children) != children || (children == 0) != (stored.Stage == stageIntent) {
			t.Errorf("receipt at the %s spawn: %+v", label, stored)
		}
	}
}

func (h *harness) storedReceiptAfterStart(id string) receipt {
	h.t.Helper()
	// The first admission observation holds the transition until the
	// acceptance receipt was read.
	h.observer.mu.Lock()
	if _, err := h.act(id, ActionStart); err != nil {
		h.observer.mu.Unlock()
		h.t.Fatal(err)
	}
	stored := h.storedReceipt(id)
	h.observer.mu.Unlock()
	return stored
}

func TestReconcileNeedsACompleteSpawnRecord(t *testing.T) {
	directory := func(h *harness) string { return ControlDirectory(h.stateDir) }
	refused := map[string]func(h *harness, id string){
		// A crash after the spawn and before its record leaves this.
		"intent without a process record": func(h *harness, id string) {
			writeReceipt(directory(h), receipt{ID: id, RunID: "r-old", Epoch: "e-old", Stage: stageIntent, Manager: ManagerCommand})
		},
		"later spawn announced and not recorded": func(h *harness, id string) {
			writeReceipt(directory(h), receipt{ID: id, RunID: "r-old", Epoch: "e-old", Stage: stageOwned, Manager: ManagerCommand, Pending: PhaseVite, Children: []childReceipt{{Phase: "start", PID: 4999}}})
		},
		"unreadable receipt": func(h *harness, id string) {
			os.WriteFile(receiptPath(directory(h), id), []byte("{not json"), 0600)
		},
		"receipt of another kind": func(h *harness, id string) {
			os.Mkdir(receiptPath(directory(h), id), 0700)
		},
	}
	for name, prepare := range refused {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			id := h.enroll(h.commandEnrollment())
			os.MkdirAll(filepath.Join(directory(h), receiptsName), 0700)
			prepare(h, id)
			// Every endpoint is vacant and every recorded process is gone:
			// only the missing record stands in the way.
			h.processes.absent[4999] = true
			h.supervise()
			if err := h.s.Reconcile(id); reasonOf(err) != "conflict/ownership_unknown" {
				t.Fatalf("reconcile: %v", err)
			}
			if item := h.entry(id); item.CanStart || item.State != StateUnknown || !h.receiptExists(id) {
				t.Fatalf("entry: %+v", item)
			}
		})
	}
	// An accepted action that never reached a spawn has nothing to hide.
	h := newHarness(t)
	id := h.enroll(h.commandEnrollment())
	writeReceipt(directory(h), receipt{ID: id, RunID: "r-old", Epoch: "e-old", Stage: stageAccepted, Manager: ManagerCommand})
	h.supervise()
	if item := h.entry(id); item.CanStart || item.State != StateUnknown {
		t.Fatalf("entry before reconcile: %+v", item)
	}
	if err := h.s.Reconcile(id); err != nil {
		t.Fatalf("reconcile of a never-spawned run: %v", err)
	}
	if item := h.entry(id); !item.CanStart || h.receiptExists(id) {
		t.Fatalf("entry: %+v", item)
	}
}

func TestReconcileChecksTheManagerInvocationItself(t *testing.T) {
	h := newHarness(t)
	id := h.enroll(h.ddevEnrollment())
	// Every manager receipt records the engine of its run; a receipt without
	// one cannot prove absence on that engine and stays unknown.
	writeReceipt(ControlDirectory(h.stateDir), receipt{ID: id, RunID: "r-old", Epoch: "e-old", Stage: stageOwned, Manager: ManagerDDEV, Children: []childReceipt{{Phase: "start", PID: 4000}}})
	h.supervise()
	h.processes.absent[4000] = true
	if err := h.s.Reconcile(id); reasonOf(err) != "conflict/ownership_unknown" {
		t.Fatalf("reconcile without a recorded engine: %v", err)
	}
	h.processes.absent[4000] = false
	writeReceipt(ControlDirectory(h.stateDir), receipt{ID: id, RunID: "r-old", Epoch: "e-old", Stage: stageOwned, Manager: ManagerDDEV, Engine: "engine-a", Children: []childReceipt{{Phase: "start", PID: 4000}}})
	// No container exists, yet the recorded invocation may still run.
	if err := h.s.Reconcile(id); reasonOf(err) != "conflict/ownership_unknown" {
		t.Fatalf("reconcile over a live manager invocation: %v", err)
	}
	h.processes.absent[4000] = true
	if err := h.s.Reconcile(id); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
}

func TestManagerThatCannotBeEndedKeepsItsRecord(t *testing.T) {
	for _, phase := range []string{"start", "stop"} {
		t.Run(phase, func(t *testing.T) {
			h := newHarness(t)
			enrollment := h.ddevEnrollment()
			enrollment.StartSeconds, enrollment.StopSeconds = 1, 1
			enrollment.DDEV.Vite, enrollment.Readiness, enrollment.Inputs = false, enrollment.Readiness[:1], enrollment.Inputs[:1]
			id := h.enroll(enrollment)
			h.supervise()
			h.scriptedManager()
			scripted := h.processes.prepare
			h.processes.prepare = func(l launch, c *fakeChild) {
				if l.Args[len(l.Args)-1] != phase {
					scripted(l, c)
					return
				}
				// The invocation hangs and its identity cannot be verified,
				// so it is never signalled. It leaves no container.
				c.verified = false
				h.observer.set(func(o *ddevObservation) { o.Containers = nil })
			}
			h.act(id, ActionStart)
			if phase == "stop" {
				h.await(id, "running", settled(StateRunning))
				h.act(id, ActionStop)
			}
			stuck := h.await(id, "unknown", settled(StateUnknown))
			hanging := h.processes.child(h.processes.count() - 1)
			select {
			case <-hanging.Exited():
				t.Fatal("the synthetic invocation ended")
			default:
			}
			if stuck.CanStart || stuck.CanStop || !h.receiptExists(id) || len(hanging.sent()) != 0 || !strings.HasSuffix(stuck.Reason, "_timeout") {
				t.Fatalf("entry: %+v", stuck)
			}
			if _, err := h.act(id, ActionStart); reasonOf(err) != "conflict/not_permitted" {
				t.Fatalf("start over a live manager invocation: %v", err)
			}
			if err := h.s.Reconcile(id); reasonOf(err) != "conflict/ownership_unknown" {
				t.Fatalf("reconcile over a live manager invocation: %v", err)
			}
			hanging.exit(false, true)
			if err := h.s.Reconcile(id); err != nil {
				t.Fatalf("reconcile after its end: %v", err)
			}
		})
	}
}

func TestReplacedManagerBinaryIsNeverExecuted(t *testing.T) {
	replace := func(h *harness) { h.write("../bin/ddev", "replacement binary\n", 0700) }
	t.Run("before stop", func(t *testing.T) {
		h := newHarness(t)
		id := h.enroll(h.ddevEnrollment())
		h.supervise()
		h.scriptedManager()
		h.act(id, ActionStart)
		h.await(id, "running", settled(StateRunning))
		replace(h)
		h.act(id, ActionStop)
		unknown := h.await(id, "unknown", settled(StateUnknown))
		if h.processes.count() != 2 || unknown.CanStart || !h.receiptExists(id) {
			t.Fatalf("stop ran a changed executable: %d invocations, %+v", h.processes.count(), unknown)
		}
	})
	t.Run("before vite", func(t *testing.T) {
		h := newHarness(t)
		id := h.enroll(h.ddevEnrollment())
		h.supervise()
		h.scriptedManager()
		scripted := h.processes.prepare
		h.processes.prepare = func(l launch, c *fakeChild) {
			scripted(l, c)
			replace(h)
		}
		h.act(id, ActionStart)
		partial := h.await(id, "partial", func(e Entry) bool { return e.Reason == ReasonPartial })
		if h.processes.count() != 1 || !partial.CanStop {
			t.Fatalf("vite ran a changed executable: %d invocations, %+v", h.processes.count(), partial)
		}
	})
	// A command stop signals the owned group and executes nothing, so
	// changed project code does not stand in its way.
	t.Run("command stop is not blocked by drift", func(t *testing.T) {
		h := newHarness(t)
		id := h.enroll(h.commandEnrollment())
		h.supervise()
		h.processes.prepare = func(_ launch, c *fakeChild) {
			h.ready(commandURL)
			c.onSignal = func(c *fakeChild, _ syscall.Signal) { h.vacant(commandURL); c.exit(false, true) }
		}
		h.act(id, ActionStart)
		h.await(id, "running", settled(StateRunning))
		h.write("app/package.json", `{"changed":true}`, 0600)
		h.write("../bin/server", "changed\n", 0700)
		h.act(id, ActionStop)
		h.await(id, "stopped", settled(StateStopped))
		if h.processes.count() != 1 {
			t.Fatalf("invocations: %d", h.processes.count())
		}
	})
}

func TestNoDurableAnnouncementNoSpawn(t *testing.T) {
	h := newHarness(t)
	id := h.enroll(h.commandEnrollment())
	h.supervise()
	receipts := filepath.Join(ControlDirectory(h.stateDir), receiptsName)
	// The acceptance was stored; the store fails before the spawn.
	h.prober.onProbe = func() { os.Chmod(receipts, 0500) }
	defer os.Chmod(receipts, 0700)
	h.act(id, ActionStart)
	blocked := h.await(id, "settled", func(e Entry) bool { return e.State != StateStarting })
	if h.processes.count() != 0 || blocked.CanStart || blocked.State != StateUnknown {
		t.Fatalf("spawned %d, entry %+v", h.processes.count(), blocked)
	}
}

// Many tabs, duplicate requests and background observation at once: one
// owner, one process per run, and no action applied twice.
func TestConcurrentActionsHaveOneOwner(t *testing.T) {
	h := newHarness(t)
	id := h.enroll(h.commandEnrollment())
	h.supervise()
	h.s.startLoop()
	h.processes.prepare = func(_ launch, c *fakeChild) {
		h.ready(commandURL)
		c.onSignal = func(c *fakeChild, _ syscall.Signal) { h.vacant(commandURL); c.exit(false, true) }
	}
	storm := func(action string) int {
		item := h.entry(id)
		var group sync.WaitGroup
		var mu sync.Mutex
		accepted := 0
		for i := 0; i < 24; i++ {
			group.Add(1)
			go func() {
				defer group.Done()
				_, err := h.s.Act(context.Background(), Action{ID: id, Action: action, Epoch: h.s.epoch, Revision: item.Revision, RunID: item.RunID})
				h.s.View(context.Background())
				if err == nil {
					mu.Lock()
					accepted++
					mu.Unlock()
				} else if code := reasonOf(err); !strings.HasPrefix(code, "conflict/") {
					t.Errorf("refusal: %v", err)
				}
			}()
		}
		group.Wait()
		return accepted
	}
	for round := 1; round <= 5; round++ {
		if accepted := storm(ActionStart); accepted != 1 {
			t.Fatalf("round %d: %d starts accepted", round, accepted)
		}
		h.await(id, "running", settled(StateRunning))
		if accepted := storm(ActionStop); accepted != 1 {
			t.Fatalf("round %d: %d stops accepted", round, accepted)
		}
		h.await(id, "stopped", func(e Entry) bool { return e.State == StateStopped && e.CanStart })
		if h.processes.count() != round {
			t.Fatalf("round %d: %d processes", round, h.processes.count())
		}
		if sent := h.processes.child(round - 1).sent(); len(sent) != 1 {
			t.Fatalf("round %d: signals %v", round, sent)
		}
	}
	if err := h.s.Close(); err != nil {
		t.Fatal(err)
	}
}

// The native reader's view of one recorded process, synthetic.
type scriptedPeers struct {
	fakePeers
	outcome platform.Outcome
}

func (p scriptedPeers) Identity(int) (platform.RawIdentity, platform.Outcome) {
	return platform.RawIdentity{UID: p.uid, Start: p.start}, p.outcome
}

func TestProcessAbsenceNeedsAVerifiedIdentity(t *testing.T) {
	live := time.Unix(1700000000, 77)
	placeholder := time.Time{}.UnixNano() // what an older record stored for "never read"
	if startStamp(time.Time{}) != 0 || startStamp(live) != live.UnixNano() || placeholder >= 0 {
		t.Fatalf("recorded form: zero=%d live=%d placeholder=%d", startStamp(time.Time{}), startStamp(live), placeholder)
	}
	cases := map[string]struct {
		current       time.Time
		outcome       platform.Outcome
		recorded      int64
		absent, known bool
	}{
		"gone":                                 {live, platform.Gone, live.UnixNano(), true, true},
		"gone, identity never recorded":        {live, platform.Gone, 0, true, true},
		"same process":                         {live, platform.Found, live.UnixNano(), false, true},
		"verified reuse of the number":         {live, platform.Found, live.UnixNano() - 5, true, true},
		"live, identity never recorded":        {live, platform.Found, 0, false, true},
		"live, placeholder of an older record": {live, platform.Found, placeholder, false, true},
		"live, negative record":                {live, platform.Found, -1, false, true},
		"live, current identity unreadable":    {time.Time{}, platform.Found, live.UnixNano(), false, true},
		"reader refused":                       {live, platform.Denied, live.UnixNano(), false, false},
		"reader failed":                        {live, platform.Failed, live.UnixNano(), false, false},
	}
	for name, test := range cases {
		p := systemProcesses{peers: scriptedPeers{fakePeers{start: test.current, uid: 501}, test.outcome}}
		if absent, known := p.ProcessAbsent(4000, test.recorded); absent != test.absent || known != test.known {
			t.Errorf("%s: absent=%v known=%v", name, absent, known)
		}
	}
	if absent, known := (systemProcesses{}).ProcessAbsent(1, 0); absent || known {
		t.Error("a system process number was decided")
	}
}

// nativeAbsence answers reconciliation as the real reader would.
type nativeAbsence struct {
	*fakeProcesses
	peers platform.PeerInspector
}

func (p nativeAbsence) ProcessAbsent(pid int, start int64) (bool, bool) {
	return systemProcesses{peers: p.peers}.ProcessAbsent(pid, start)
}

func TestMissingStartIdentityNeverClearsALiveManager(t *testing.T) {
	h := newHarness(t)
	enrollment := h.ddevEnrollment()
	enrollment.StartSeconds = 1
	id := h.enroll(enrollment)
	h.supervise()
	// The invocation's start identity cannot be read at the spawn, so it is
	// never signalled; it hangs past the deadline and leaves no container.
	h.processes.prepare = func(_ launch, c *fakeChild) { c.start, c.verified = time.Time{}, false }
	h.act(id, ActionStart)
	h.await(id, "unknown", settled(StateUnknown))
	stored := h.storedReceipt(id)
	if len(stored.Children) != 1 || stored.Children[0].Start != 0 || stored.Children[0].PID != h.processes.child(0).pid {
		t.Fatalf("a missing identity must be recorded as zero: %+v", stored.Children)
	}
	// Later the reader works and finds a process with that number.
	reader := scriptedPeers{fakePeers{start: time.Unix(1700000000, 77), uid: h.peers.uid}, platform.Found}
	h.s.config.Processes = nativeAbsence{h.processes, reader}
	if err := h.s.Reconcile(id); reasonOf(err) != "conflict/ownership_unknown" {
		t.Fatalf("reconcile cleared a manager that may still run: %v", err)
	}
	// The same holds for a record an earlier build wrote with a placeholder.
	stored.Children[0].Start = time.Time{}.UnixNano()
	if err := writeReceipt(ControlDirectory(h.stateDir), stored); err != nil {
		t.Fatal(err)
	}
	if err := h.s.Reconcile(id); reasonOf(err) != "conflict/ownership_unknown" || h.entry(id).CanStart || !h.receiptExists(id) {
		t.Fatalf("reconcile cleared a placeholder record: %v", err)
	}
	// Only the process's proven end clears it.
	reader.outcome = platform.Gone
	h.s.config.Processes = nativeAbsence{h.processes, reader}
	if err := h.s.Reconcile(id); err != nil {
		t.Fatalf("reconcile after the process ended: %v", err)
	}
	if !h.entry(id).CanStart || h.receiptExists(id) {
		t.Fatalf("entry: %+v", h.entry(id))
	}
}

func TestVerifiedPIDReuseClearsARecordedManager(t *testing.T) {
	h := newHarness(t)
	id := h.enroll(h.ddevEnrollment())
	recorded := time.Unix(1700000000, 5)
	writeReceipt(ControlDirectory(h.stateDir), receipt{ID: id, RunID: "r-old", Epoch: "e-old", Stage: stageUnresolved, Manager: ManagerDDEV, Engine: "engine-a",
		Children: []childReceipt{{Phase: "start", PID: 4000, Start: startStamp(recorded)}}})
	h.supervise()
	same := scriptedPeers{fakePeers{start: recorded, uid: h.peers.uid}, platform.Found}
	h.s.config.Processes = nativeAbsence{h.processes, same}
	if err := h.s.Reconcile(id); reasonOf(err) != "conflict/ownership_unknown" {
		t.Fatalf("reconcile over the recorded process itself: %v", err)
	}
	other := scriptedPeers{fakePeers{start: recorded.Add(time.Hour), uid: h.peers.uid}, platform.Found}
	h.s.config.Processes = nativeAbsence{h.processes, other}
	if err := h.s.Reconcile(id); err != nil {
		t.Fatalf("reconcile after a verified reuse of the number: %v", err)
	}
}
