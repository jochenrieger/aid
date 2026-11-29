//go:build unix

package control

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// Declared commands on the supervisor, with a synthetic resolver and
// synthetic sessions. No shell, anchor or process is started.

type fakeSession struct {
	mu        sync.Mutex
	pid       int
	exited    chan struct{}
	done      chan struct{}
	exitedSet bool
	doneSet   bool
	clean     bool
	// verified false makes every signal fail verification.
	verified bool
	// listening holds "family address port" keys.
	listening map[string]bool
	signals   []syscall.Signal
	onSignal  func(c *fakeSession, sig syscall.Signal)
	// onListens runs before a listener question is answered.
	onListens func()
}

func (c *fakeSession) PID() int                       { return c.pid }
func (c *fakeSession) Start() time.Time               { return time.Unix(1700000100, int64(c.pid)) }
func (c *fakeSession) CommandExited() <-chan struct{} { return c.exited }
func (c *fakeSession) Done() <-chan struct{}          { return c.done }
func (c *fakeSession) Clean() bool                    { c.mu.Lock(); defer c.mu.Unlock(); return c.clean }

// commandExit ends the command only; the session lives on.
func (c *fakeSession) commandExit() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.exitedSet {
		c.exitedSet = true
		close(c.exited)
	}
}

// end ends the anchor, with or without its report of an empty session.
func (c *fakeSession) end(clean bool) {
	c.commandExit()
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.doneSet {
		c.doneSet, c.clean = true, clean
		close(c.done)
	}
}

func (c *fakeSession) Signal(sig syscall.Signal) error {
	c.mu.Lock()
	if c.doneSet {
		c.mu.Unlock()
		return errExited
	}
	if !c.verified {
		c.mu.Unlock()
		return errUnverified
	}
	repeated := false
	for _, sent := range c.signals {
		repeated = repeated || sent == sig
	}
	if !repeated {
		c.signals = append(c.signals, sig)
	}
	hook := c.onSignal
	c.mu.Unlock()
	if hook != nil && !repeated {
		hook(c, sig)
	}
	return nil
}

func (c *fakeSession) Listens(family, address string, port int) (bool, bool) {
	c.mu.Lock()
	hook := c.onListens
	c.mu.Unlock()
	if hook != nil {
		hook()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.listening[family+" "+address+" "+itoa(port)] && !c.doneSet, true
}

func (c *fakeSession) listen(keys ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, key := range keys {
		c.listening[key] = true
	}
}

func (c *fakeSession) sent() []syscall.Signal {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]syscall.Signal(nil), c.signals...)
}

func (c *fakeSession) trust(verified bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.verified = verified
}

type fakeSessions struct {
	mu      sync.Mutex
	specs   []anchorSpec
	made    []*fakeSession
	prepare func(c *fakeSession)
	// gate, when set, holds every Anchor call until it is closed; entered
	// reports that a call has begun.
	gate    chan struct{}
	entered chan struct{}
	absent  map[int]bool
}

func (p *fakeSessions) Anchor(spec anchorSpec) (session, error) {
	p.mu.Lock()
	gate, entered := p.gate, p.entered
	p.mu.Unlock()
	if gate != nil {
		entered <- struct{}{}
		<-gate
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	c := &fakeSession{pid: 6000 + len(p.made), exited: make(chan struct{}), done: make(chan struct{}), verified: true, listening: map[string]bool{},
		onSignal: func(c *fakeSession, _ syscall.Signal) { c.end(true) }}
	if p.prepare != nil {
		p.prepare(c)
	}
	p.specs, p.made = append(p.specs, spec), append(p.made, c)
	return c, nil
}

func (p *fakeSessions) SessionAbsent(sid int, _ int64) (bool, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.absent[sid], true
}

func (p *fakeSessions) count() int { p.mu.Lock(); defer p.mu.Unlock(); return len(p.made) }
func (p *fakeSessions) session(i int) *fakeSession {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.made[i]
}

type fakeSource struct {
	mu      sync.Mutex
	records []Installed
	err     error
	// onResolve runs at the start of every resolution, outside the lock.
	onResolve func()
}

func (f *fakeSource) Resolve() ([]Installed, error) {
	f.mu.Lock()
	hook := f.onResolve
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Installed(nil), f.records...), f.err
}

func (f *fakeSource) set(records []Installed, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.records, f.err = records, err
}

func (f *fakeSource) hook(onResolve func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.onResolve = onResolve
}

const (
	devOpenURL   = "http://localhost:39160"
	devHealthURL = "http://localhost:39160/api/health"
	prodURL      = "http://127.0.0.1:39161/"
	devListener  = "IPv4 127.0.0.1 39160"
)

type sourceHarness struct {
	*harness
	source   *fakeSource
	sessions *fakeSessions
	dev      string
	prod     string
}

// declared builds the records of the synthetic project's two surfaces: a
// development server on localhost with a separate health address, and a
// locally built production server. Deadlines are shortened for the tests.
func (h *harness) declared(devCommand string) []Installed {
	records := projectRecords(catalogueProject{id: "project:gallery", recordKey: "project:gallery@gallery", root: h.root}, declaredManifest{name: "gallery", catalogueID: "gallery", usable: true, surfaces: []declaredSurface{
		{id: "dev", url: devOpenURL, up: devCommand, health: []string{"/api/health"}},
		{id: "production", url: prodURL, up: "./scripts/build-and-serve.sh", health: []string{"/"}},
	}})
	for i := range records {
		records[i].StartSeconds, records[i].StopSeconds = 1, 1
	}
	return records
}

func newSourceHarness(t *testing.T) *sourceHarness {
	t.Helper()
	h := &sourceHarness{harness: newHarness(t), source: &fakeSource{}, sessions: &fakeSessions{absent: map[int]bool{}}}
	h.source.set(h.declared("cd app && pnpm dev"), nil)
	h.dev, h.prod = EnrollmentID("project:gallery@gallery", "dev"), EnrollmentID("project:gallery@gallery", "production")
	return h
}

func (h *sourceHarness) supervise() *Supervisor {
	h.t.Helper()
	s, err := NewSupervisor(Config{StateDir: h.stateDir, Peers: h.peers, Processes: h.processes, Prober: h.prober, DDEV: h.observer, Source: h.source, Sessions: h.sessions,
		Home: "/synthetic/home", User: "synthetic", TempDir: "/tmp", Path: "/synthetic/tools:/usr/bin", Lang: "en_US.UTF-8",
		Tick: 5 * time.Millisecond, Poll: 2 * time.Millisecond, Grace: 40 * time.Millisecond})
	if err != nil {
		h.t.Fatalf("supervisor: %v", err)
	}
	h.s = s
	return s
}

func (h *sourceHarness) has(id string) bool {
	for _, item := range h.s.View(context.Background()).Enrollments {
		if item.ID == id {
			return true
		}
	}
	return false
}

func (h *sourceHarness) awaitThat(what string, condition func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// answering makes the development server's health address answer on the
// given pinned loopback address.
func (h *sourceHarness) answering(pinned string) {
	h.prober.set(devHealthURL, probeResult{Ready: true, Occupied: true, Known: true, Pinned: pinned})
}

// serving prepares every new session to hold the development server's
// listener, and a signal to end the session with all addresses vacant.
func (h *sourceHarness) serving() {
	h.sessions.prepare = func(c *fakeSession) {
		c.listen(devListener)
		h.answering("127.0.0.1")
		c.onSignal = func(c *fakeSession, _ syscall.Signal) {
			h.vacant(devHealthURL, devOpenURL)
			c.end(true)
		}
	}
}

func TestDeclaredCommandRunsInAnOwnedSessionAndStops(t *testing.T) {
	h := newSourceHarness(t)
	h.supervise()
	h.serving()
	h.sessions.gate, h.sessions.entered = make(chan struct{}), make(chan struct{}, 1)
	if dev, prod := h.entry(h.dev), h.entry(h.prod); !dev.CanStart || dev.CanStop || dev.Label != "dev" || dev.Manager != ManagerCommand || dev.RecordKey != "project:gallery@gallery" ||
		dev.Phases[0].Label != "Local server" || !prod.CanStart {
		t.Fatalf("initial entries: %+v %+v", dev, prod)
	}
	// Ambient values, including hostile dispatch settings, never reach the
	// anchor.
	t.Setenv("AID_SYNTHETIC_SECRET", "must-not-leak")
	t.Setenv("COREPACK_ENABLE_NETWORK", "1")
	t.Setenv("pnpm_config_pm_on_fail", "download")
	t.Setenv("pnpm_config_verify_deps_before_run", "install")
	envelope, err := h.act(h.dev, ActionStart)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	<-h.sessions.entered
	// The root is reserved from the accepted start on, through the build:
	// the project's other surface cannot start, and says why.
	if starting := h.entry(h.dev); starting.State != StateStarting || !starting.CanStop || starting.RunID == "" || len(envelope.Enrollments) != 2 {
		t.Fatalf("starting entry: %+v", starting)
	}
	if prod := h.entry(h.prod); prod.CanStart || prod.Reason != ReasonRootBusy || prod.State != StateStopped {
		t.Fatalf("sibling during the start: %+v", prod)
	}
	if _, err = h.act(h.prod, ActionStart); reasonOf(err) != "conflict/root_busy" {
		t.Fatalf("sibling start: %v", err)
	}
	// The receipt names the root and how the run is owned, and no command.
	stored, err := readReceipt(ControlDirectory(h.stateDir), h.dev)
	if err != nil || stored.Root != h.root || stored.Kind != kindSession || stored.RecordKey != "project:gallery@gallery" || stored.SurfaceID != "dev" {
		t.Fatalf("receipt: %v %+v", err, stored)
	}
	if raw, _ := os.ReadFile(receiptPath(ControlDirectory(h.stateDir), h.dev)); strings.Contains(string(raw), "pnpm") || strings.Contains(string(raw), "39160") {
		t.Fatalf("the receipt holds configuration: %s", raw)
	}
	close(h.sessions.gate)
	running := h.await(h.dev, "running", settled(StateRunning))
	// "Open local" is the surface's address, not the health address.
	if running.Readiness != ReadinessReady || running.URL != devOpenURL || !running.CanStop || running.CanStart {
		t.Fatalf("running entry: %+v", running)
	}
	// The declared text reaches the shell unchanged, from the root, with
	// the captured search path, the fixed dispatch guards and nothing ambient.
	spec := h.sessions.specs[0]
	if spec.Dir != h.root || spec.Command != "cd app && pnpm dev" ||
		strings.Join(spec.Env, "\n") != "COREPACK_ENABLE_NETWORK=0\nHOME=/synthetic/home\nLANG=en_US.UTF-8\nLOGNAME=synthetic\nPATH=/synthetic/tools:/usr/bin\nTMPDIR=/tmp\nUSER=synthetic\npnpm_config_pm_on_fail=error\npnpm_config_verify_deps_before_run=error" {
		t.Fatalf("anchor spec: %+v", spec)
	}
	if h.processes.count() != 0 || h.sessions.count() != 1 {
		t.Fatalf("spawned %d direct children and %d sessions", h.processes.count(), h.sessions.count())
	}
	if prod := h.entry(h.prod); prod.CanStart || prod.Reason != ReasonRootBusy {
		t.Fatalf("sibling while running: %+v", prod)
	}
	if _, err = h.act(h.dev, ActionStop); err != nil {
		t.Fatalf("stop: %v", err)
	}
	stopped := h.await(h.dev, "stopped", settled(StateStopped))
	if !stopped.CanStart || stopped.URL != "" || stopped.Reason != "" || h.receiptExists(h.dev) {
		t.Fatalf("stopped entry: %+v", stopped)
	}
	if sent := h.sessions.session(0).sent(); len(sent) != 1 || sent[0] != syscall.SIGTERM {
		t.Fatalf("signals: %v", sent)
	}
	if prod := h.entry(h.prod); !prod.CanStart || prod.Reason != "" {
		t.Fatalf("sibling after the stop: %+v", prod)
	}
	if err = h.s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

func TestStopDuringStartCancelsThatSameRun(t *testing.T) {
	// replayed reports that the accepted Stop cannot be sent twice.
	stop := func(t *testing.T, h *sourceHarness) {
		t.Helper()
		before := h.entry(h.dev)
		envelope, err := h.act(h.dev, ActionStop)
		if err != nil {
			t.Fatalf("stop during the start: %v", err)
		}
		for _, item := range envelope.Enrollments {
			if item.ID == h.dev && (item.State != StateStopping || item.RunID != before.RunID || item.CanStop || item.CanStart) {
				t.Fatalf("accepted stop: %+v", item)
			}
		}
		if _, err = h.s.Act(context.Background(), Action{ID: h.dev, Action: ActionStop, Epoch: h.s.epoch, Revision: before.Revision, RunID: before.RunID}); reasonOf(err) != "conflict/stale_request" {
			t.Fatalf("replayed stop: %v", err)
		}
	}
	settledStopped := func(t *testing.T, h *sourceHarness) {
		t.Helper()
		stopped := h.await(h.dev, "stopped", settled(StateStopped))
		if !stopped.CanStart || stopped.URL != "" || h.receiptExists(h.dev) || !h.entry(h.prod).CanStart {
			t.Fatalf("after the cancelled start: %+v", stopped)
		}
	}
	t.Run("before anything is spawned", func(t *testing.T) {
		h := newSourceHarness(t)
		h.supervise()
		h.serving()
		reached, release := make(chan struct{}, 1), make(chan struct{})
		h.source.hook(func() {
			// Hold the start at its last declaration check.
			if h.entry(h.dev).State == StateStarting {
				select {
				case reached <- struct{}{}:
					<-release
				default:
				}
			}
		})
		if _, err := h.act(h.dev, ActionStart); err != nil {
			t.Fatalf("start: %v", err)
		}
		<-reached
		stop(t, h)
		close(release)
		settledStopped(t, h)
		if h.sessions.count() != 0 {
			t.Fatal("a cancelled start reached the spawn")
		}
	})
	t.Run("while the anchor starts", func(t *testing.T) {
		h := newSourceHarness(t)
		h.supervise()
		// The server would be ready at once: only the cancellation keeps
		// the late start from publishing it as running.
		h.serving()
		h.sessions.gate, h.sessions.entered = make(chan struct{}), make(chan struct{}, 1)
		states := make(chan string, 1)
		if _, err := h.act(h.dev, ActionStart); err != nil {
			t.Fatalf("start: %v", err)
		}
		<-h.sessions.entered
		stop(t, h)
		go func() {
			seen := ""
			for h.receiptExists(h.dev) {
				if state := h.entry(h.dev).State; state == StateRunning || state == StateStarting {
					seen = state
				}
			}
			states <- seen
		}()
		close(h.sessions.gate)
		settledStopped(t, h)
		if seen := <-states; seen != "" {
			t.Fatalf("a cancelled start was published as %s", seen)
		}
		if sent := h.sessions.session(0).sent(); len(sent) != 1 || sent[0] != syscall.SIGTERM {
			t.Fatalf("the session of the cancelled start was not ended: %v", sent)
		}
	})
	t.Run("while readiness is being established", func(t *testing.T) {
		h := newSourceHarness(t)
		h.supervise()
		// The health address answers and the owned listener exists: the
		// start holds a positive result in hand when Stop is accepted.
		h.serving()
		serving := h.sessions.prepare
		reached, release := make(chan struct{}, 1), make(chan struct{})
		h.sessions.prepare = func(c *fakeSession) {
			serving(c)
			c.onListens = func() {
				select {
				case reached <- struct{}{}:
					<-release
				default:
				}
			}
		}
		if _, err := h.act(h.dev, ActionStart); err != nil {
			t.Fatalf("start: %v", err)
		}
		<-reached
		stop(t, h)
		states := make(chan string, 1)
		go func() {
			seen := ""
			for h.receiptExists(h.dev) {
				if state := h.entry(h.dev).State; state == StateRunning || state == StateStarting {
					seen = state
				}
			}
			states <- seen
		}()
		close(release)
		settledStopped(t, h)
		if seen := <-states; seen != "" {
			t.Fatalf("a late result was published as %s", seen)
		}
		if sent := h.sessions.session(0).sent(); len(sent) != 1 || sent[0] != syscall.SIGTERM {
			t.Fatalf("signals: %v", sent)
		}
	})
}

func TestCommandThatEndsWithSurvivorsIsCleanedUpOrUnresolved(t *testing.T) {
	h := newSourceHarness(t)
	h.supervise()
	// A failed build whose children live on: the command is gone, the
	// session is not.
	h.sessions.prepare = func(c *fakeSession) { c.commandExit() }
	if _, err := h.act(h.dev, ActionStart); err != nil {
		t.Fatalf("start: %v", err)
	}
	failed := h.await(h.dev, "a failed start", settled(StateFailed))
	if failed.Reason != ReasonStartFailed || !failed.CanStart || failed.CanStop || h.receiptExists(h.dev) || failed.Phases[0].State != StateFailed {
		t.Fatalf("failed start: %+v", failed)
	}
	if sent := h.sessions.session(0).sent(); len(sent) != 1 || sent[0] != syscall.SIGTERM {
		t.Fatalf("the survivors were not ended: %v", sent)
	}
	// The anchor is lost without its report: nothing holds the session ID
	// any more, so nothing is signalled and nothing is called stopped.
	h.sessions.prepare = func(c *fakeSession) { c.end(false) }
	if _, err := h.act(h.dev, ActionStart); err != nil {
		t.Fatalf("second start: %v", err)
	}
	unknown := h.await(h.dev, "an unresolved run", settled(StateUnknown))
	if unknown.Reason != ReasonOwnershipUnknown || unknown.CanStart || unknown.CanStop || !h.receiptExists(h.dev) || len(h.sessions.session(1).sent()) != 0 {
		t.Fatalf("lost anchor: %+v %v", unknown, h.sessions.session(1).sent())
	}
	if prod := h.entry(h.prod); prod.CanStart || prod.Reason != ReasonOwnershipUnknown {
		t.Fatalf("sibling of an unresolved run: %+v", prod)
	}
	if _, err := h.act(h.prod, ActionStart); reasonOf(err) != "conflict/ownership_unknown" || h.sessions.count() != 2 {
		t.Fatalf("start beside an unresolved run: %v", err)
	}
	// The operator's reconciliation needs the anchor gone and the session
	// empty.
	if err := h.s.Reconcile(h.dev); reasonOf(err) != "conflict/ownership_unknown" {
		t.Fatalf("reconcile with a live session: %v", err)
	}
	h.sessions.absent[h.sessions.session(1).PID()] = true
	if err := h.s.Reconcile(h.dev); err != nil || h.receiptExists(h.dev) || !h.entry(h.dev).CanStart || !h.entry(h.prod).CanStart {
		t.Fatalf("reconcile: %v", err)
	}
}

func TestStartTimeoutAndUnverifiedMembersKeepStopAuthority(t *testing.T) {
	h := newSourceHarness(t)
	h.supervise()
	if _, err := h.act(h.dev, ActionStart); err != nil {
		t.Fatalf("start: %v", err)
	}
	// The session runs but never answers within the deadline.
	late := h.await(h.dev, "a start timeout", func(e Entry) bool { return e.State == StateFailed && e.CanStop })
	if late.Reason != ReasonStartTimeout || late.CanStart || !h.receiptExists(h.dev) || h.entry(h.prod).CanStart {
		t.Fatalf("timed out start: %+v", late)
	}
	// A member that cannot be verified is not signalled, and the run is
	// not called stopped.
	owned := h.sessions.session(0)
	owned.trust(false)
	if _, err := h.act(h.dev, ActionStop); err != nil {
		t.Fatalf("stop: %v", err)
	}
	stuck := h.await(h.dev, "a stop timeout", func(e Entry) bool { return e.State == StateFailed && e.Reason == ReasonStopTimeout })
	if !stuck.CanStop || stuck.CanStart || !h.receiptExists(h.dev) || len(owned.sent()) != 0 || h.entry(h.prod).CanStart {
		t.Fatalf("unverified stop: %+v %v", stuck, owned.sent())
	}
	if err := h.s.Close(); err == nil {
		t.Fatal("the supervisor ended while it owned a run")
	}
	// TERM is ignored: KILL follows, each once.
	owned.trust(true)
	owned.onSignal = func(c *fakeSession, sig syscall.Signal) {
		if sig == syscall.SIGKILL {
			c.end(true)
		}
	}
	if _, err := h.act(h.dev, ActionStop); err != nil {
		t.Fatalf("second stop: %v", err)
	}
	h.await(h.dev, "stopped", settled(StateStopped))
	if sent := owned.sent(); len(sent) != 2 || sent[0] != syscall.SIGTERM || sent[1] != syscall.SIGKILL || h.receiptExists(h.dev) {
		t.Fatalf("signals: %v", sent)
	}
}

func TestReadinessNeedsTheOwnedListenerOnThePinnedAddress(t *testing.T) {
	h := newSourceHarness(t)
	// This test waits for an unattributed start to finish its readiness
	// window. Leave time for receipt fsyncs under the parallel race gate.
	records := h.declared("cd app && pnpm dev")
	records[0].StartSeconds = 3
	h.source.set(records, nil)
	h.supervise()
	// localhost answered on the IPv6 loopback address; the owned session
	// listens on the IPv4 one only. Somebody else answers.
	h.sessions.prepare = func(c *fakeSession) {
		c.listen(devListener)
		h.answering("::1")
	}
	h.s.startLoop()
	if _, err := h.act(h.dev, ActionStart); err != nil {
		t.Fatalf("start: %v", err)
	}
	running := h.await(h.dev, "running", settled(StateRunning))
	if running.Readiness != ReadinessUnchecked || running.Reason != ReasonEndpointUnattributed || running.URL != "" || !running.CanStop {
		t.Fatalf("unattributed answer: %+v", running)
	}
	// The session's own listener on exactly the pinned address is readiness.
	h.sessions.session(0).listen("IPv6 ::1 39160")
	ready := h.await(h.dev, "ready", func(e Entry) bool { return e.Readiness == ReadinessReady })
	if ready.URL != devOpenURL || ready.Reason != "" {
		t.Fatalf("attributed answer: %+v", ready)
	}
}

func TestOccupiedProjectAddressRefusesTheStart(t *testing.T) {
	h := newSourceHarness(t)
	h.supervise()
	h.s.startLoop()
	// Another surface's address is held by somebody else.
	h.prober.set(prodURL, probeResult{Occupied: true, Known: true, Pinned: "127.0.0.1"})
	if _, err := h.act(h.dev, ActionStart); err != nil {
		t.Fatalf("start: %v", err)
	}
	refused := h.await(h.dev, "a refused start", settled(StateFailed))
	if refused.Reason != ReasonPortBusy || h.sessions.count() != 0 || h.receiptExists(h.dev) {
		t.Fatalf("refused start: %+v", refused)
	}
	// What holds the surface's own address was started outside: it is
	// shown, never stopped and never adopted.
	external := h.await(h.prod, "external", settled(StateExternal))
	if external.CanStart || external.CanStop || external.Reason != ReasonStartedOutside {
		t.Fatalf("external entry: %+v", external)
	}
	// An address whose state cannot be established refuses as well.
	h.vacant(prodURL)
	h.prober.set(devOpenURL, probeResult{})
	h.await(h.prod, "stopped", settled(StateStopped))
	if _, err := h.act(h.prod, ActionStart); err != nil {
		t.Fatalf("start: %v", err)
	}
	if undecided := h.await(h.prod, "an undecided admission", settled(StateFailed)); undecided.Reason != ReasonAdmissionIncomplete || h.sessions.count() != 0 {
		t.Fatalf("undecided admission: %+v", undecided)
	}
}

func TestChangedDeclarationRefusesTheShownStart(t *testing.T) {
	h := newSourceHarness(t)
	h.supervise()
	shown := h.entry(h.dev)
	// The declaration changes after the row was shown.
	h.source.set(h.declared("cd app && pnpm dev --host 0.0.0.0"), nil)
	envelope, err := h.s.Act(context.Background(), Action{ID: h.dev, Action: ActionStart, Epoch: h.s.epoch, Revision: shown.Revision, RunID: shown.RunID})
	if reasonOf(err) != "conflict/stale_request" || h.sessions.count() != 0 || h.receiptExists(h.dev) {
		t.Fatalf("stale start: %v", err)
	}
	refreshed := h.entry(h.dev)
	if refreshed.Revision <= shown.Revision || !refreshed.CanStart || len(envelope.Enrollments) != 2 {
		t.Fatalf("refreshed row: %+v", refreshed)
	}
	// The declaration changes between the accepted start and the spawn.
	h.source.hook(func() {
		if h.entry(h.dev).State == StateStarting {
			h.source.set(h.declared("cd app && pnpm dev --port 39199"), nil)
		}
	})
	if _, err = h.act(h.dev, ActionStart); err != nil {
		t.Fatalf("start: %v", err)
	}
	h.await(h.dev, "stopped", settled(StateStopped))
	if h.sessions.count() != 0 || h.receiptExists(h.dev) {
		t.Fatal("a changed declaration was executed")
	}
	// The row then shows the current declaration under a new binding.
	h.source.hook(nil)
	h.serving()
	h.awaitThat("the current declaration", func() bool {
		h.s.refreshSource(true)
		item := h.entry(h.dev)
		return item.Revision > refreshed.Revision && item.CanStart && item.Reason == ""
	})
	if _, err = h.act(h.dev, ActionStart); err != nil {
		t.Fatalf("start of the current declaration: %v", err)
	}
	h.await(h.dev, "running", settled(StateRunning))
	if command := h.sessions.specs[0].Command; command != "cd app && pnpm dev --port 39199" {
		t.Fatalf("executed %q", command)
	}
}

func TestLostDeclarationDisablesStartAndKeepsOwnedStop(t *testing.T) {
	h := newSourceHarness(t)
	h.supervise()
	h.serving()
	if _, err := h.act(h.dev, ActionStart); err != nil {
		t.Fatalf("start: %v", err)
	}
	h.await(h.dev, "running", settled(StateRunning))
	// The source as a whole fails.
	h.source.set(nil, errors.New("source-catalogue-missing"))
	h.s.refreshSource(true)
	if dev, prod := h.entry(h.dev), h.entry(h.prod); !dev.CanStop || dev.State != StateRunning || prod.CanStart || prod.Reason != ReasonSourceUnavailable {
		t.Fatalf("failed source: %+v %+v", dev, prod)
	}
	if _, err := h.act(h.prod, ActionStart); reasonOf(err) != "conflict/not_permitted" {
		t.Fatalf("start without a source: %v", err)
	}
	// The source returns, without the surfaces: the idle one leaves, the
	// owned one stays with its Stop and with the declaration it started.
	h.source.set(nil, nil)
	h.s.refreshSource(true)
	if h.has(h.prod) {
		t.Fatal("an undeclared idle surface stayed")
	}
	last := h.entry(h.dev)
	if !last.CanStop || last.State != StateRunning || last.URL != devOpenURL {
		t.Fatalf("owned run without a declaration: %+v", last)
	}
	if _, err := h.act(h.dev, ActionStop); err != nil {
		t.Fatalf("stop: %v", err)
	}
	h.awaitThat("the settled run to leave", func() bool {
		h.s.refreshSource(true)
		return !h.has(h.dev)
	})
	if h.receiptExists(h.dev) || len(h.sessions.session(0).sent()) != 1 {
		t.Fatal("the owned run was not stopped")
	}
	// A surface that returns never repeats a binding that was shown.
	h.source.set(h.declared("cd app && pnpm dev"), nil)
	h.s.refreshSource(true)
	if again := h.entry(h.dev); again.Revision <= last.Revision || !again.CanStart {
		t.Fatalf("returned surface: %+v after revision %d", again, last.Revision)
	}
}

func TestReceiptsReserveTheirRootWhateverIsDeclaredNow(t *testing.T) {
	prepare := func(t *testing.T) (*sourceHarness, string) {
		h := newSourceHarness(t)
		directory, err := ensureDirectories(h.stateDir)
		if err != nil {
			t.Fatal(err)
		}
		return h, directory
	}
	blocked := func(t *testing.T, h *sourceHarness) {
		t.Helper()
		if dev := h.entry(h.dev); dev.CanStart || dev.Reason != ReasonOwnershipUnknown {
			t.Fatalf("surface beside an open receipt: %+v", dev)
		}
		if _, err := h.act(h.dev, ActionStart); reasonOf(err) != "conflict/ownership_unknown" || h.sessions.count() != 0 {
			t.Fatalf("start beside an open receipt: %v", err)
		}
	}
	t.Run("a run of a surface that was renamed", func(t *testing.T) {
		h, directory := prepare(t)
		orphan := EnrollmentID("project:gallery@gallery", "old-name")
		stale := receiptOf(Installed{ID: orphan, Enrollment: Enrollment{RecordKey: "project:gallery@gallery", SurfaceID: "old-name", Manager: ManagerCommand, Root: h.root}, source: &sourceSpec{}})
		stale.RunID, stale.Epoch, stale.Stage, stale.Children = "r-earlier", "e-earlier", stageOwned, []childReceipt{{Phase: PhaseCommand, PID: 5000, Start: 1, Session: true}}
		if err := writeReceipt(directory, stale); err != nil {
			t.Fatal(err)
		}
		h.supervise()
		h.s.startLoop()
		held := h.entry(orphan)
		if held.State != StateUnknown || held.CanStart || held.CanStop || held.SurfaceID != "old-name" || held.Reason != ReasonOwnershipUnknown {
			t.Fatalf("orphaned run: %+v", held)
		}
		blocked(t, h)
		// No authority comes from the receipt; only proven absence ends it.
		if _, err := h.act(orphan, ActionStop); reasonOf(err) != "conflict/not_permitted" {
			t.Fatalf("stop of an orphaned run: %v", err)
		}
		if err := h.s.Reconcile(orphan); reasonOf(err) != "conflict/ownership_unknown" {
			t.Fatalf("reconcile with a live session: %v", err)
		}
		h.sessions.absent[5000] = true
		if err := h.s.Reconcile(orphan); err != nil {
			t.Fatalf("reconcile: %v", err)
		}
		h.awaitThat("the reconciled orphan to leave", func() bool { return !h.has(orphan) })
		if !h.entry(h.dev).CanStart {
			t.Fatal("the root stayed reserved")
		}
	})
	t.Run("a manager run without its enrollment", func(t *testing.T) {
		h, directory := prepare(t)
		orphan := EnrollmentID("project:old@old", "dev")
		stale := receipt{ID: orphan, RunID: "r-earlier", Epoch: "e-earlier", Stage: stageOwned, Manager: ManagerDDEV, Root: h.root, Kind: kindManager, RecordKey: "project:old@old", SurfaceID: "dev"}
		if err := writeReceipt(directory, stale); err != nil {
			t.Fatal(err)
		}
		h.supervise()
		// The receipt names a manager and no recipe: the run is listed with
		// the one phase every such run has, and nothing can act on it.
		held := h.entry(orphan)
		if held.State != StateUnknown || held.CanStart || held.CanStop || held.Manager != ManagerDDEV || len(held.Phases) != 1 || held.Phases[0].ID != PhaseEnvironment {
			t.Fatalf("orphaned manager run: %+v", held)
		}
		blocked(t, h)
		if err := h.s.Reconcile(orphan); err == nil || !h.has(orphan) {
			t.Fatalf("a manager run was settled without its recipe: %v", err)
		}
		blocked(t, h)
	})
	t.Run("a receipt that cannot be read", func(t *testing.T) {
		h, directory := prepare(t)
		path := receiptPath(directory, "en-unreadable")
		if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
			t.Fatal(err)
		}
		h.supervise()
		blocked(t, h)
		if err := h.s.Reconcile("en-unreadable"); err == nil {
			t.Fatal("an unreadable receipt was reconciled")
		}
		// Only the operator's removal of the file lifts the reservation.
		os.Remove(path)
		h.s.refreshSource(true)
		if !h.entry(h.dev).CanStart {
			t.Fatal("the reservation outlived the receipt")
		}
	})
	t.Run("a run of an earlier enrolled command", func(t *testing.T) {
		h, directory := prepare(t)
		enrolled := h.enroll(h.commandEnrollment())
		// A receipt of the earlier version: no root, no kind.
		earlier := receipt{ID: enrolled, RunID: "r-earlier", Epoch: "e-earlier", Stage: stageOwned, Manager: ManagerCommand, Children: []childReceipt{{Phase: PhaseCommand, PID: 4990, Group: true}}}
		if err := writeReceipt(directory, earlier); err != nil {
			t.Fatal(err)
		}
		h.supervise()
		h.s.startLoop()
		held := h.entry(enrolled)
		if held.State != StateUnknown || held.CanStart || held.CanStop {
			t.Fatalf("earlier run: %+v", held)
		}
		blocked(t, h)
		h.processes.absent[4990] = true
		if err := h.s.Reconcile(enrolled); err != nil {
			t.Fatalf("reconcile: %v", err)
		}
		// Settled, the enrolled command record starts nothing any more.
		h.awaitThat("the retired enrollment to leave", func() bool { return !h.has(enrolled) })
		if !h.entry(h.dev).CanStart {
			t.Fatal("the root stayed reserved")
		}
		if _, err := os.Lstat(filepath.Join(directory, enrollmentsName, enrolled+".json")); err != nil {
			t.Fatal("the enrollment record was removed")
		}
	})
}

func TestViewBoundNeverCutsOffAnOwnedStop(t *testing.T) {
	h := newSourceHarness(t)
	s := h.supervise()
	entryOf := func(id, root string) *entry {
		record := Installed{ID: id, Enrollment: Enrollment{RecordKey: "project:" + id, SurfaceID: "dev", Label: "dev", Manager: ManagerCommand, Root: root}}
		return &entry{record: record, state: StateUnknown, readiness: ReadinessUnchecked, changedAt: time.Now(), revision: 1}
	}
	s.mu.Lock()
	s.entries = map[string]*entry{}
	// As many unresolved runs as a view holds, and one owned run.
	for i := 0; i < MaxEnrollments; i++ {
		id := fmt.Sprintf("en-orphan-%03d", i)
		s.entries[id] = entryOf(id, "/synthetic/"+id)
		s.entries[id].origin, s.entries[id].unresolved = originOrphan, true
	}
	owned := entryOf("en-owned", "/synthetic/owned")
	owned.run, owned.state = &run{record: owned.record}, StateRunning
	s.entries["en-owned"] = owned
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.entries = map[string]*entry{}
		s.mu.Unlock()
	}()
	// Map order varies: every view has to hold the owned run.
	for attempt := 0; attempt < 20; attempt++ {
		view := s.View(context.Background())
		stoppable := false
		for _, item := range view.Enrollments {
			stoppable = stoppable || (item.ID == "en-owned" && item.CanStop)
		}
		if !stoppable || len(view.Enrollments) != MaxEnrollments {
			t.Fatalf("the owned Stop was cut off from a view of %d", len(view.Enrollments))
		}
	}
}

func TestOwnedRunsOfAllManagersShareOneEnvelopeOfStops(t *testing.T) {
	h := newSourceHarness(t)
	legacy := h.enroll(h.ddevEnrollment())
	records := []Installed{}
	for i := 0; i < MaxEnrollments; i++ {
		name := fmt.Sprintf("p%03d", i)
		record := projectRecords(catalogueProject{id: "project:" + name, recordKey: "project:" + name + "@" + name, root: "/synthetic/" + name}, declaredManifest{name: name, catalogueID: name, usable: true, surfaces: []declaredSurface{
			{id: "dev", url: fmt.Sprintf("http://127.0.0.1:%d/", 39200+i), up: "pnpm dev", health: []string{"/"}},
		}})[0]
		record.StartSeconds, record.StopSeconds = 1, 1
		records = append(records, record)
	}
	h.source.set(records, nil)
	s := h.supervise()
	last := records[MaxEnrollments-1].ID
	// One owned legacy DDEV run and 127 owned declared commands fill the
	// envelope; the last declared command is idle.
	s.mu.Lock()
	s.entries[legacy].run, s.entries[legacy].state = &run{record: s.entries[legacy].record}, StateRunning
	for _, record := range records[:MaxEnrollments-1] {
		s.entries[record.ID].run, s.entries[record.ID].state = &run{record: record}, StateRunning
	}
	start := Action{ID: last, Action: ActionStart, Epoch: s.epoch, Revision: s.entries[last].revision, RunID: s.entries[last].runID}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.entries = map[string]*entry{}
		s.mu.Unlock()
		s.Close()
	}()
	receipts := func() int {
		names, _ := os.ReadDir(filepath.Join(s.directory, receiptsName))
		return len(names)
	}
	before := receipts()

	// Concurrent requests for the one place that does not exist.
	refused := make(chan error, 8)
	for i := 0; i < cap(refused); i++ {
		go func() {
			_, err := s.Act(context.Background(), start)
			refused <- err
		}()
	}
	for i := 0; i < cap(refused); i++ {
		if err := <-refused; reasonOf(err) != string(CodeConflict)+"/"+ReasonNotPermitted {
			t.Fatalf("a start beyond the envelope answered %v", err)
		}
	}
	if h.sessions.count() != 0 || receipts() != before {
		t.Fatalf("a refused start left %d sessions and %d new receipts", h.sessions.count(), receipts()-before)
	}
	view := s.View(context.Background())
	stoppable := 0
	for _, item := range view.Enrollments {
		if item.CanStop {
			stoppable++
		}
	}
	if stoppable != MaxEnrollments || len(view.Enrollments) != MaxEnrollments {
		t.Fatalf("%d of %d owned Stops are in a view of %d", stoppable, MaxEnrollments, len(view.Enrollments))
	}

	// One run ends: its place is taken exactly once.
	s.mu.Lock()
	s.entries[records[0].ID].run, s.entries[records[0].ID].state = nil, StateStopped
	s.mu.Unlock()
	if _, err := s.Act(context.Background(), start); err != nil {
		t.Fatalf("the start into the freed place was refused: %v", err)
	}
	s.mu.Lock()
	again := Action{ID: records[0].ID, Action: ActionStart, Epoch: s.epoch, Revision: s.entries[records[0].ID].revision, RunID: s.entries[records[0].ID].runID}
	stop := Action{ID: last, Action: ActionStop, Epoch: s.epoch, Revision: s.entries[last].revision, RunID: s.entries[last].runID}
	s.mu.Unlock()
	if _, err := s.Act(context.Background(), again); reasonOf(err) != string(CodeConflict)+"/"+ReasonNotPermitted {
		t.Fatalf("a start accepted while another is in progress answered %v", err)
	}
	if _, err := s.Act(context.Background(), stop); err != nil {
		t.Fatalf("stop during the start: %v", err)
	}
	s.work.Wait()
}

// The surface's own address is a counting homepage; only the explicitly
// declared health address may ever receive a request. Start admission,
// Stop settlement and idle presence are occupancy alone.
func TestOccupancyPathsNeverRequestTheHomepage(t *testing.T) {
	h := newSourceHarness(t)
	h.supervise()
	t.Cleanup(func() {
		h.s.mu.Lock()
		h.s.closing = true
		h.s.mu.Unlock()
		h.s.finished.Do(func() {
			close(h.s.done)
			h.s.work.Wait()
			h.s.lock.Close()
		})
	})
	h.prober.set(devOpenURL, probeResult{Ready: true, Occupied: true, Known: true, Pinned: "127.0.0.1"})
	h.answering("127.0.0.1")
	// Admission against addresses somebody else holds: both refusals are
	// decided without a single request.
	if _, err := h.act(h.prod, ActionStart); err != nil {
		t.Fatalf("start: %v", err)
	}
	if busy := h.await(h.prod, "a refused start", settled(StateFailed)); busy.Reason != ReasonPortBusy {
		t.Fatalf("refused start: %+v", busy)
	}
	if _, err := h.act(h.dev, ActionStart); err != nil {
		t.Fatalf("start: %v", err)
	}
	if outside := h.await(h.dev, "an outside run", settled(StateExternal)); outside.Reason != ReasonStartedOutside || h.sessions.count() != 0 {
		t.Fatalf("outside run: %+v", outside)
	}
	if n := h.prober.requests(devOpenURL) + h.prober.requests(devHealthURL) + h.prober.requests(prodURL); n != 0 {
		t.Fatalf("admission sent %d requests", n)
	}
	// Idle presence: the explicit health address is checked, the homepage
	// never; a vacant explicit health address is not requested either.
	h.s.startLoop()
	h.awaitThat("an idle health check", func() bool { return h.prober.requests(devHealthURL) > 0 })
	if ready := h.await(h.dev, "external and ready", func(e Entry) bool { return e.Readiness == ReadinessReady }); ready.State != StateExternal {
		t.Fatalf("idle presence: %+v", ready)
	}
	// Failed health on an occupied address is failed readiness, never ready.
	h.prober.set(devHealthURL, probeResult{Occupied: true, Known: true, Pinned: "127.0.0.1"})
	if failed := h.await(h.dev, "failed readiness", func(e Entry) bool { return e.Readiness == ReadinessFailed }); failed.State != StateExternal || failed.URL != "" {
		t.Fatalf("failed health: %+v", failed)
	}
	// An address that is neither held nor vacant is unknown, not stopped.
	h.prober.set(devOpenURL, probeResult{})
	h.prober.set(devHealthURL, probeResult{})
	h.await(h.dev, "unknown presence", settled(StateUnknown))
	if h.prober.requests(devOpenURL) != 0 || h.prober.requests(prodURL) != 0 {
		t.Fatalf("idle presence requested the homepage: %d %d", h.prober.requests(devOpenURL), h.prober.requests(prodURL))
	}
}

func TestOwnedStopSettlesOnOccupancyAlone(t *testing.T) {
	h := newSourceHarness(t)
	h.supervise()
	h.serving()
	if _, err := h.act(h.dev, ActionStart); err != nil {
		t.Fatalf("start: %v", err)
	}
	h.await(h.dev, "running", settled(StateRunning))
	before := h.prober.requests(devHealthURL)
	if _, err := h.act(h.dev, ActionStop); err != nil {
		t.Fatalf("stop: %v", err)
	}
	h.await(h.dev, "stopped", settled(StateStopped))
	if h.prober.requests(devHealthURL) != before || h.prober.requests(devOpenURL) != 0 {
		t.Fatalf("stop settlement sent requests: %d after %d", h.prober.requests(devHealthURL), before)
	}
}

// A surface without declared health starts as running with readiness
// unchecked once its own address is held inside the owned session: Stop
// is available, Open is withheld and nothing is requested.
func TestMissingHealthRunsUncheckedWithOwnedStop(t *testing.T) {
	h := newSourceHarness(t)
	records := projectRecords(catalogueProject{id: "project:gallery", recordKey: "project:gallery@gallery", root: h.root}, declaredManifest{name: "gallery", catalogueID: "gallery", usable: true,
		surfaces: []declaredSurface{{id: "dev", url: devOpenURL, up: "pnpm dev"}}})
	if len(records) != 1 || len(records[0].Readiness) != 0 {
		t.Fatalf("records: %+v", records)
	}
	records[0].StartSeconds, records[0].StopSeconds = 1, 1
	h.source.set(records, nil)
	h.supervise()
	t.Cleanup(func() {
		h.s.mu.Lock()
		h.s.closing = true
		h.s.mu.Unlock()
		h.s.finished.Do(func() {
			close(h.s.done)
			h.s.work.Wait()
			h.s.lock.Close()
		})
	})
	pinned := "127.0.0.1"
	h.sessions.prepare = func(c *fakeSession) {
		c.listen(devListener)
		// The homepage would answer; it is never asked.
		h.prober.set(devOpenURL, probeResult{Ready: true, Occupied: true, Known: true, Pinned: pinned})
		c.onSignal = func(c *fakeSession, _ syscall.Signal) {
			h.vacant(devOpenURL)
			c.end(true)
		}
	}
	if _, err := h.act(h.dev, ActionStart); err != nil {
		t.Fatalf("start: %v", err)
	}
	running := h.await(h.dev, "running", settled(StateRunning))
	if running.Readiness != ReadinessUnchecked || running.Reason != "" || running.URL != "" || !running.CanStop || strings.Join(running.Notes, "|") != noteNoHealth {
		t.Fatalf("running without health: %+v", running)
	}
	// Owned observations keep it so.
	h.s.startLoop()
	time.Sleep(20 * h.s.config.Tick)
	if watched := h.entry(h.dev); watched.State != StateRunning || watched.Readiness != ReadinessUnchecked || watched.URL != "" {
		t.Fatalf("watched without health: %+v", watched)
	}
	if _, err := h.act(h.dev, ActionStop); err != nil {
		t.Fatalf("stop: %v", err)
	}
	h.await(h.dev, "stopped", settled(StateStopped))
	if h.prober.requests(devOpenURL) != 0 {
		t.Fatalf("the homepage received %d requests", h.prober.requests(devOpenURL))
	}
	// A listener that is not the session's is no attribution: the start
	// ends as running and unattributed, never as ready or as a timeout.
	pinned = "::1"
	if _, err := h.act(h.dev, ActionStart); err != nil {
		t.Fatalf("start: %v", err)
	}
	if unattributed := h.await(h.dev, "unattributed", settled(StateRunning)); unattributed.Reason != ReasonEndpointUnattributed || unattributed.Readiness != ReadinessUnchecked || unattributed.URL != "" {
		t.Fatalf("unattributed listener: %+v", unattributed)
	}
	h.s.StopAll()
	h.await(h.dev, "second run stopped", settled(StateStopped))
}
