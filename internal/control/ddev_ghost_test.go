//go:build unix

package control

import (
	"strings"
	"syscall"
	"testing"
	"time"
)

// The owned lifecycle of the prepared Ghost form, with the synthetic manager,
// observer, prober and children of the other DDEV tests. No DDEV, engine,
// Ghost or Node process is started.

func newGhostHarness(t *testing.T) *ddevHarness {
	t.Helper()
	h := newDDEVHarness(t)
	h.source.set(h.ddevDeclared(ghostFacts(), ghostSurface()), nil)
	return h
}

// scriptedGhost makes the fake manager behave: start creates healthy
// containers and the environment's check answers, stop removes them. ghost
// shapes the Ghost child, which by default stays up without answering.
func (h *ddevHarness) scriptedGhost(ghost func(c *fakeChild)) {
	h.processes.prepare = func(l launch, c *fakeChild) {
		switch l.Args[len(l.Args)-1] {
		case "start":
			h.observer.set(func(o *ddevObservation) {
				o.Containers = []ddevContainer{container(0, "web", "running", "healthy"), container(1, "db", "running", "healthy")}
			})
			h.ready(ghostEnvURL)
			c.exit(true, true)
		case ghostCommand:
			if ghost != nil {
				ghost(c)
			}
		case "stop":
			h.observer.set(func(o *ddevObservation) { o.Containers = nil })
			h.vacant(ghostEnvURL, ghostURL)
			c.exit(true, true)
		}
	}
}

func exited(c *fakeChild) bool {
	select {
	case <-c.Exited():
		return true
	default:
		return false
	}
}

func TestGhostStartsAfterTheEnvironmentAndOpensOnlyWhileReady(t *testing.T) {
	h := newGhostHarness(t)
	h.supervise()
	var ghost *fakeChild
	ghostEndedFirst := false
	h.scriptedGhost(func(c *fakeChild) { ghost = c })
	scripted := h.processes.prepare
	h.processes.prepare = func(l launch, c *fakeChild) {
		if l.Args[len(l.Args)-1] == "stop" {
			ghostEndedFirst = ghost != nil && exited(ghost)
		}
		scripted(l, c)
	}
	initial := h.entry(h.web)
	if !initial.CanStart || len(initial.Phases) != 2 || initial.Phases[1].ID != PhaseGhost || initial.Phases[1].Label != "Ghost server" || !hasNote(initial, noteHooksSkipped) {
		t.Fatalf("initial: %+v", initial)
	}
	if _, err := h.do(h.web, ActionStart); err != nil {
		t.Fatal(err)
	}
	// The environment is ready, Ghost is not: still starting, nothing opens,
	// and the owned child is on record before it can answer.
	starting := h.await(h.web, "ghost starting", func(e Entry) bool {
		return h.processes.count() == 2 && len(e.Phases) == 2 && e.Phases[1].State == StateStarting
	})
	if starting.State != StateStarting || starting.URL != "" || starting.CanStart || starting.Phases[0].State != StateRunning || starting.Phases[0].Readiness != ReadinessReady {
		t.Fatalf("starting: %+v", starting)
	}
	h.awaitThat("the ghost child on record", func() bool {
		for _, recorded := range h.receipt(h.web).Children {
			if recorded.Phase == PhaseGhost && recorded.Group && recorded.PID == ghost.PID() {
				return true
			}
		}
		return false
	})
	if _, err := h.do(h.web, ActionStop); reasonOf(err) != "conflict/busy" {
		t.Fatalf("stop while ghost starts: %v", err)
	}
	if err := h.s.Close(); err == nil {
		t.Fatal("close while ghost starts")
	}
	h.ready(ghostURL)
	running := h.await(h.web, "running", settled(StateRunning))
	if running.URL != webURL || running.Readiness != ReadinessReady || running.Phases[1].State != StateRunning || running.Phases[1].Readiness != ReadinessReady {
		t.Fatalf("running: %+v", running)
	}
	// Ghost's own route stops answering: the run is not ready and does not
	// open, although the environment still answers.
	h.vacant(ghostURL)
	lost := h.await(h.web, "ghost not ready", func(e Entry) bool { return e.Readiness == ReadinessFailed && e.Phases[1].Readiness == ReadinessFailed })
	if lost.URL != "" || lost.State != StateRunning || !lost.CanStop || lost.Phases[0].Readiness != ReadinessReady {
		t.Fatalf("lost: %+v", lost)
	}
	h.ready(ghostURL)
	h.await(h.web, "ghost ready again", func(e Entry) bool { return e.Readiness == ReadinessReady && e.URL == webURL })

	h.do(h.web, ActionStop)
	h.await(h.web, "stopped", settled(StateStopped))
	if got := strings.Join(h.arguments(), "|"); got != "--skip-hooks start|--skip-hooks ghost-start-prepared|--skip-hooks stop" {
		t.Fatalf("invocations: %s", got)
	}
	if sent := ghost.sent(); len(sent) != 1 || sent[0] != syscall.SIGTERM || !ghostEndedFirst {
		t.Fatalf("ghost was not ended before the manager stop: %v %v", sent, ghostEndedFirst)
	}
	if h.receiptExists(h.web) || h.sessions.count() != 0 {
		t.Fatal("receipt kept or session used")
	}
	launched := h.processes.launch(1)
	if launched.Path != h.bin("ddev") || launched.Dir != h.root || !strings.Contains(strings.Join(launched.Env, "\n"), "DOCKER_HOST=unix:///synthetic/engine.sock") {
		t.Fatalf("ghost launch: %+v", launched)
	}
}

// Every failure of the Ghost phase leaves the owned environment running with
// its Stop, which ends what this run owns and nothing else.
func TestGhostFailuresAreAPartialRunWithItsStop(t *testing.T) {
	partialThenStop := func(h *ddevHarness, invocations string) Entry {
		h.t.Helper()
		partial := h.await(h.web, "partial", func(e Entry) bool { return e.Reason == ReasonPartial && e.CanStop })
		if partial.State != StateFailed || partial.URL != "" || partial.Phases[0].State != StateRunning || partial.Phases[1].State != StateFailed {
			h.t.Fatalf("partial: %+v", partial)
		}
		h.do(h.web, ActionStop)
		stopped := h.await(h.web, "stopped", settled(StateStopped))
		if got := strings.Join(h.arguments(), "|"); got != invocations || h.receiptExists(h.web) {
			h.t.Fatalf("invocations: %s", got)
		}
		return stopped
	}
	full := "--skip-hooks start|--skip-hooks ghost-start-prepared|--skip-hooks stop"

	t.Run("refused by preflight", func(t *testing.T) {
		h := newGhostHarness(t)
		h.supervise()
		h.scriptedGhost(func(c *fakeChild) { c.exit(false, true) })
		h.do(h.web, ActionStart)
		partialThenStop(h, full)
	})
	t.Run("deadline", func(t *testing.T) {
		previous := ghostDeadline
		ghostDeadline = 30 * time.Millisecond
		t.Cleanup(func() { ghostDeadline = previous })
		h := newGhostHarness(t)
		h.supervise()
		var ghost *fakeChild
		h.scriptedGhost(func(c *fakeChild) { ghost = c })
		h.do(h.web, ActionStart)
		partialThenStop(h, full)
		if sent := ghost.sent(); len(sent) != 1 || sent[0] != syscall.SIGTERM {
			t.Fatalf("ghost signals: %v", sent)
		}
	})
	t.Run("command changed while the environment started", func(t *testing.T) {
		h := newGhostHarness(t)
		h.supervise()
		h.scriptedGhost(nil)
		scripted := h.processes.prepare
		h.processes.prepare = func(l launch, c *fakeChild) {
			scripted(l, c)
			if l.Args[len(l.Args)-1] == "start" {
				// The reviewed command's content changed: a new digest in
				// both the admission and the declarations.
				changed := ghostFacts()
				changed.Digest = inputsB
				h.observer.set(func(o *ddevObservation) { o.Inputs = inputsB })
				h.source.set(h.ddevDeclared(changed, ghostSurface()), nil)
			}
		}
		h.do(h.web, ActionStart)
		partialThenStop(h, "--skip-hooks start|--skip-hooks stop")
	})
	t.Run("command removed before the start", func(t *testing.T) {
		h := newGhostHarness(t)
		h.supervise()
		h.scriptedGhost(nil)
		missing := ghostFacts()
		missing.GhostPrepared, missing.Digest = false, inputsB
		h.whileBusy(h.web, func() { h.source.set(h.ddevDeclared(missing, ghostSurface()), nil) })
		h.observer.set(func(o *ddevObservation) { o.Inputs = inputsB })
		h.do(h.web, ActionStart)
		h.await(h.web, "refused", func(e Entry) bool { return !e.CanStop && e.State == StateStopped })
		if h.processes.count() != 0 || h.receiptExists(h.web) {
			t.Fatalf("invocations: %v", h.arguments())
		}
	})
	t.Run("exit after ready", func(t *testing.T) {
		h := newGhostHarness(t)
		h.supervise()
		var ghost *fakeChild
		h.scriptedGhost(func(c *fakeChild) { ghost = c; h.ready(ghostURL) })
		h.do(h.web, ActionStart)
		h.await(h.web, "running", settled(StateRunning))
		ghost.exit(false, true)
		failed := h.await(h.web, "ghost exited", func(e Entry) bool { return e.Reason == ReasonPartial && e.CanStop })
		if failed.State != StateFailed || failed.Phases[1].State != StateFailed || failed.Phases[1].Reason != ReasonExited || failed.URL != "" {
			t.Fatalf("failed: %+v", failed)
		}
		h.do(h.web, ActionStop)
		h.await(h.web, "stopped", settled(StateStopped))
		if got := strings.Join(h.arguments(), "|"); got != full || len(ghost.sent()) != 0 || h.receiptExists(h.web) {
			t.Fatalf("invocations %s, signals %v", got, ghost.sent())
		}
	})
}

// A Ghost child whose group outlives its Stop is never assumed gone: the
// environment is still stopped, the run stays unresolved with its receipt,
// and only proven absence of exactly the recorded group clears it.
func TestUnsettledGhostKeepsItsReceiptUntilProvenAbsent(t *testing.T) {
	h := newGhostHarness(t)
	h.supervise()
	var ghost *fakeChild
	h.scriptedGhost(func(c *fakeChild) {
		ghost = c
		h.ready(ghostURL)
		c.onSignal = func(c *fakeChild, sig syscall.Signal) {
			if sig == syscall.SIGKILL {
				// The leader ends; its group does not.
				c.exit(false, false)
			}
		}
	})
	h.do(h.web, ActionStart)
	h.await(h.web, "running", settled(StateRunning))
	h.do(h.web, ActionStop)
	unknown := h.await(h.web, "unresolved", settled(StateUnknown))
	if unknown.CanStop || unknown.CanStart || unknown.Reason != ReasonOwnershipUnknown || unknown.Phases[0].State != StateStopped || unknown.Phases[1].State != StateUnknown {
		t.Fatalf("unknown: %+v", unknown)
	}
	if got := strings.Join(h.arguments(), "|"); got != "--skip-hooks start|--skip-hooks ghost-start-prepared|--skip-hooks stop" {
		t.Fatalf("invocations: %s", got)
	}
	stored := h.receipt(h.web)
	recorded := false
	for _, child := range stored.Children {
		recorded = recorded || (child.Phase == PhaseGhost && child.Group && child.PID == ghost.PID())
	}
	if stored.Stage != stageUnresolved || !recorded || stored.Kind != kindManager || stored.Purpose != purposeStart {
		t.Fatalf("receipt: %+v", stored)
	}
	if err := h.s.Reconcile(h.web); err == nil || !h.receiptExists(h.web) {
		t.Fatal("reconciled while the ghost group may live")
	}
	h.processes.mu.Lock()
	if h.processes.absent == nil {
		h.processes.absent = map[int]bool{}
	}
	h.processes.absent[ghost.PID()] = true
	h.processes.mu.Unlock()
	if err := h.s.Reconcile(h.web); err != nil || h.receiptExists(h.web) {
		t.Fatalf("reconcile: %v", err)
	}
	if after := h.entry(h.web); after.State != StateStopped || !after.CanStart {
		t.Fatalf("after: %+v", after)
	}
	if h.processes.count() != 3 {
		t.Fatalf("reconciliation executed something: %v", h.arguments())
	}
}

// The runtime drain ends an owned Ghost run, child first, and never an
// external Ghost project.
func TestGhostDrainStopsOnlyTheOwnedRun(t *testing.T) {
	t.Run("owned", func(t *testing.T) {
		h := newGhostHarness(t)
		h.supervise()
		var ghost *fakeChild
		h.scriptedGhost(func(c *fakeChild) { ghost = c; h.ready(ghostURL) })
		h.do(h.web, ActionStart)
		h.await(h.web, "running", settled(StateRunning))
		h.s.StopAll()
		h.await(h.web, "stopped", settled(StateStopped))
		if got := strings.Join(h.arguments(), "|"); got != "--skip-hooks start|--skip-hooks ghost-start-prepared|--skip-hooks stop" || len(ghost.sent()) != 1 || h.receiptExists(h.web) {
			t.Fatalf("invocations %s, signals %v", got, ghost.sent())
		}
		if err := h.s.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
	})
	t.Run("external", func(t *testing.T) {
		h := newGhostHarness(t)
		h.runningElsewhere("healthy")
		h.supervise()
		h.await(h.web, "external", func(e Entry) bool { return e.State == StateExternal && e.CanStop })
		h.s.StopAll()
		time.Sleep(20 * time.Millisecond)
		if h.processes.count() != 0 || h.entry(h.web).State != StateExternal {
			t.Fatal("the drain reached an external Ghost project")
		}
	})
}

// An external Ghost project is ready and opens only while both of its checks
// answer: PHP alone is not Ghost. Observation never takes ownership, and the
// exact Stop stays available whatever the checks say.
func TestExternalGhostIsReadyOnlyWithBothChecks(t *testing.T) {
	h := newGhostHarness(t)
	h.runningElsewhere("healthy")
	h.supervise()
	// observed waits for two further environment checks, so that at least
	// one whole observation after the change has been applied.
	observed := func() Entry {
		t.Helper()
		from := h.prober.requests(ghostEnvURL)
		h.awaitThat("two observations", func() bool { return h.prober.requests(ghostEnvURL) >= from+2 })
		return h.entry(h.web)
	}
	notReady := func(what string) {
		t.Helper()
		e := observed()
		if e.State != StateExternal || e.Readiness != ReadinessFailed || e.URL != "" || !e.CanStop || e.CanStart {
			t.Fatalf("%s: %+v", what, e)
		}
	}
	notReady("no check answers")
	h.ready(ghostEnvURL)
	notReady("ghost route absent")
	h.prober.set(ghostURL, probeResult{Known: true, Occupied: true})
	notReady("ghost route occupied without answering")
	h.ready(ghostURL)
	h.await(h.web, "both ready", func(e Entry) bool { return e.Readiness == ReadinessReady && e.URL == webURL && e.CanStop })
	h.vacant(ghostURL)
	notReady("ghost route down")
	h.ready(ghostURL)
	h.await(h.web, "ghost recovered", func(e Entry) bool { return e.Readiness == ReadinessReady && e.URL == webURL })
	h.vacant(ghostEnvURL)
	notReady("environment lost")
	h.ready(ghostEnvURL)
	h.await(h.web, "environment recovered", func(e Entry) bool { return e.Readiness == ReadinessReady && e.URL == webURL })

	// Observation and the drain create no ownership, receipt or invocation.
	h.vacant(ghostEnvURL, ghostURL)
	notReady("both down")
	h.s.StopAll()
	notReady("after the drain")
	h.s.mu.Lock()
	observedEntry := h.s.entries[h.web]
	owned := observedEntry.run != nil || observedEntry.busy
	h.s.mu.Unlock()
	if owned || h.receiptExists(h.web) || h.processes.count() != 0 || h.sessions.count() != 0 {
		t.Fatalf("observation took ownership or executed: %v", h.arguments())
	}

	// The explicit Stop of the unhealthy project is the fixed manager stop.
	h.processes.prepare = func(l launch, c *fakeChild) {
		h.observer.set(func(o *ddevObservation) { o.Containers = nil })
		c.exit(true, true)
	}
	if _, err := h.do(h.web, ActionStop); err != nil {
		t.Fatalf("stop: %v", err)
	}
	h.await(h.web, "stopped", settled(StateStopped))
	if got := strings.Join(h.arguments(), "|"); got != "--skip-hooks stop" || h.receiptExists(h.web) {
		t.Fatalf("invocations: %s", got)
	}
}
