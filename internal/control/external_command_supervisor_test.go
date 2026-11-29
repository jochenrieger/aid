//go:build unix

package control

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/platform"
)

// Every native read, probe and clock tick here is synthetic: the external
// control, the prober and the clock are the helper's fakes, and nothing of
// the host is inspected or signalled. Observation runs on demand, so every
// revision a test reads is decided by the test.

const (
	leafPID    = 4100
	leafParent = 4000
	leafTerm   = "TERM 4100/41/7"
	leafKill   = "KILL 4100/41/7"
)

type leafHarness struct {
	*ddevHarness
	control *fakeExternalControl
	clock   *fakeExternalClock
	x       *externalCommands
	dev     string
	prod    string
	// chains answers the injected directory walker; catalogue, when set,
	// is the source's reader of the current catalogue roots.
	chainMu   sync.Mutex
	chains    map[string][]fileIdentity
	catalogue *fakeCatalogue
}

// fakeCatalogue is the fake source together with the current catalogue
// roots below a root.
type fakeCatalogue struct {
	*fakeSource
	mu    sync.Mutex
	roots []string
	known bool
	asked int
}

func (c *fakeCatalogue) catalogueBoundaries(string) ([]string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked++
	return append([]string{}, c.roots...), c.known
}

func newLeafHarness(t *testing.T) *leafHarness {
	t.Helper()
	h := &leafHarness{ddevHarness: newDDEVHarness(t), control: newFakeExternalControl(), clock: &fakeExternalClock{now: time.Unix(1800000000, 0)}}
	h.source.set(h.declared("cd app && pnpm dev"), nil)
	h.dev, h.prod = h.sourceHarness.dev, h.sourceHarness.prod
	// The helper probes through the supervisor's own prober, so both see
	// the same endpoints.
	h.x = newExternalCommands(h.control, h.prober, fakeExternalUID, []int{90}, [][]byte{[]byte("/synthetic/aid/bin/aid-control")})
	h.x.exactUnbound = h.control.exactLoopbackFree
	h.x.clock = h.clock
	h.x.root = func(path string) (fileIdentity, bool) {
		return fileIdentity{Device: 16777230, Inode: 900}, path == h.root
	}
	h.chains = map[string][]fileIdentity{}
	h.x.walk = func(_ context.Context, root string, names []string) ([]fileIdentity, string) {
		h.chainMu.Lock()
		defer h.chainMu.Unlock()
		chain, ok := h.chains[root+"/"+strings.Join(names, "/")]
		if !ok {
			return nil, externalDirectoryUnverified
		}
		return append([]fileIdentity{}, chain...), ""
	}
	return h
}

// supervise starts a supervisor without its background loop.
func (h *leafHarness) supervise() *Supervisor {
	h.t.Helper()
	var source sourceResolver = h.source
	if h.catalogue != nil {
		h.catalogue.fakeSource = h.source
		source = h.catalogue
	}
	s, err := NewSupervisor(Config{StateDir: h.stateDir, Peers: h.peers, Processes: h.processes, Prober: h.prober, DDEV: h.observer, Source: source, Sessions: h.sessions,
		Resolver: h.resolver, ExternalCommands: h.x, Home: "/synthetic/home", User: "synthetic", TempDir: "/tmp", Path: "/synthetic/tools:/usr/bin", Lang: "en_US.UTF-8",
		Tick: 5 * time.Millisecond, Poll: 2 * time.Millisecond, Grace: 40 * time.Millisecond})
	if err != nil {
		h.t.Fatalf("supervisor: %v", err)
	}
	h.s = s
	h.t.Cleanup(func() {
		s.mu.Lock()
		s.closing = true
		s.mu.Unlock()
		s.finished.Do(func() {
			close(s.done)
			s.work.Wait()
			s.lock.Close()
		})
	})
	return s
}

// observe runs one idle observation of an entry, as the loop would.
func (h *leafHarness) observe(id string) Entry {
	h.t.Helper()
	h.s.mu.Lock()
	e := h.s.entries[id]
	generation := e.generation
	h.s.mu.Unlock()
	h.s.observeIdle(e, generation)
	return h.entry(id)
}

// serveElsewhere runs the development server from a terminal: a
// package-manager parent without a listener and the leaf server in the root.
func (h *leafHarness) serveElsewhere() {
	h.control.add(platform.ExternalProcess{Identity: externalIdentity(leafParent, 40), Executable: []byte("/synthetic/bin/node"),
		CWD: []byte(h.root), CWDDevice: 16777230, CWDInode: 900, Children: 1})
	h.control.add(platform.ExternalProcess{Identity: externalIdentity(leafPID, 41), Executable: []byte("/synthetic/bin/node"),
		CWD: []byte(h.root), CWDDevice: 16777230, CWDInode: 900,
		Listeners: []platform.RawListener{{Family: "IPv4", Address: "127.0.0.1", Port: 39160}}})
	h.prober.set(devOpenURL, probeResult{Known: true, Occupied: true, Ready: true, Pinned: "127.0.0.1"})
	h.answering("127.0.0.1")
}

// serveNested runs the development server from a terminal with the leaf
// working in a directory below the root, which the injected walker proves.
func (h *leafHarness) serveNested(rel string) {
	h.serveElsewhere()
	chain := []fileIdentity{{Device: 16777230, Inode: 900}}
	for i := range strings.Split(rel, "/") {
		chain = append(chain, fileIdentity{Device: 16777230, Inode: uint64(910 + i)})
	}
	h.chainMu.Lock()
	h.chains[h.root+"/"+rel] = chain
	h.chainMu.Unlock()
	h.control.update(leafPID, func(p *platform.ExternalProcess) {
		p.CWD, p.CWDInode = []byte(h.root+"/"+rel), chain[len(chain)-1].Inode
	})
}

// endsOnTerm makes the leaf end on TERM and leave its endpoints vacant.
func (h *leafHarness) endsOnTerm() {
	h.control.onSignal = func(f *fakeExternalControl, id platform.ExternalIdentity, _ platform.ExternalSignal) {
		delete(f.procs, id.PID)
		h.vacant(devOpenURL, devHealthURL)
	}
}

func (h *leafHarness) calls() int {
	h.control.mu.Lock()
	defer h.control.mu.Unlock()
	return h.control.calls
}

// holdInspect blocks the first native inspection made while id is busy,
// which is the accepted operation's fresh proof.
func (h *leafHarness) holdInspect(id string) (entered, release chan struct{}) {
	entered, release = make(chan struct{}), make(chan struct{})
	held := false
	h.control.onInspect = func(int) {
		h.s.mu.Lock()
		busy := h.s.entries[id] != nil && h.s.entries[id].busy
		h.s.mu.Unlock()
		if busy && !held {
			held = true
			close(entered)
			<-release
		}
	}
	return entered, release
}

func (h *leafHarness) verified() Entry {
	h.t.Helper()
	item := h.observe(h.dev)
	if item.State != StateExternal || !item.CanStop {
		h.t.Fatalf("not verified: %+v", item)
	}
	return item
}

func TestExplicitStopOfATerminalStartedCommandServer(t *testing.T) {
	h := newLeafHarness(t)
	h.serveElsewhere()
	h.supervise()
	shown := h.verified()
	// The ordinary running state: no "Stop unavailable" reason and no hook
	// note, readiness and Open as probed.
	if shown.Reason != "" || shown.Message != "" || shown.Readiness != ReadinessReady || shown.URL != devOpenURL || shown.CanStart || shown.RunID != "" ||
		hasNote(shown, noteStopSkipsHooks) {
		t.Fatalf("shown: %+v", shown)
	}
	h.s.mu.Lock()
	observed := h.s.entries[h.dev]
	owned := observed.run != nil || observed.busy || observed.canStop()
	h.s.mu.Unlock()
	if owned || h.receiptExists(h.dev) {
		t.Fatal("an observation created ownership or a receipt")
	}
	// An observed server blocks neither a sibling's start, the drain nor
	// Close, and the drain never reaches it.
	if prod := h.entry(h.prod); !prod.CanStart {
		t.Fatalf("sibling: %+v", prod)
	}
	h.s.StopAll()
	time.Sleep(10 * time.Millisecond)
	if len(h.control.signals()) != 0 || h.entry(h.dev).State != StateExternal {
		t.Fatal("the drain reached an external server")
	}
	var during receipt
	h.control.onSignal = func(f *fakeExternalControl, id platform.ExternalIdentity, _ platform.ExternalSignal) {
		during, _ = readReceipt(ControlDirectory(h.stateDir), h.dev)
		delete(f.procs, id.PID)
		h.vacant(devOpenURL, devHealthURL)
	}
	if _, err := h.act(h.dev, ActionStop); err != nil {
		t.Fatalf("stop: %v", err)
	}
	// This supervisor has no background loop. Join the one accepted
	// Stop so receipt fsync latency cannot race the test's polling window.
	h.s.work.Wait()
	stopped := h.entry(h.dev)
	if stopped.State != StateStopped || stopped.CanStop || stopped.Reason != "" || h.receiptExists(h.dev) {
		t.Fatalf("stopped: %+v", stopped)
	}
	if got := h.control.signals(); len(got) != 1 || got[0] != leafTerm {
		t.Fatalf("signals: %v", got)
	}
	if during.Purpose != purposeExternalStop || during.Kind != kindLeaf || during.Manager != ManagerCommand || during.Stage != stageAccepted || during.Root != h.root ||
		during.Process == nil || during.Process.PID != leafPID || during.Process.Unique != 41 || len(during.Endpoints) != 1 || !during.Endpoints[0].Occupied ||
		during.Endpoints[0].Address != "127.0.0.1" || len(during.Children) != 0 {
		t.Fatalf("intent: %+v", during)
	}
	if h.sessions.count() != 0 || h.processes.count() != 0 {
		t.Fatal("an external Stop spawned something")
	}
	// Discovery, reconfirmation and settlement are occupancy alone; only
	// the declared health address was ever requested.
	if n := h.prober.requests(devOpenURL); n != 0 {
		t.Fatalf("the homepage received %d requests", n)
	}
	if err := h.s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

// A declared port spelled with leading zeros names the same listener. The
// source accepts it, the proof offers Stop, and the intent receipt keeps the
// URL as declared with its numeric port, so the offered Stop signals.
func TestExternalCommandStopOfALeadingZeroPort(t *testing.T) {
	h := newLeafHarness(t)
	const address = "http://localhost:039160"
	const health = "http://localhost:039160/api/health"
	records := projectRecords(catalogueProject{id: "project:gallery", recordKey: "project:gallery@gallery", root: h.root},
		declaredManifest{name: "gallery", catalogueID: "gallery", usable: true,
			surfaces: []declaredSurface{{id: "dev", url: address, up: "pnpm dev", health: []string{"/api/health"}}}})
	if len(records) != 1 {
		t.Fatalf("source refused the declaration: %v", records)
	}
	h.source.set(records, nil)
	h.serveElsewhere()
	for _, u := range []string{address, health} {
		h.prober.set(u, probeResult{Known: true, Occupied: true, Ready: true, Pinned: "127.0.0.1"})
	}
	h.supervise()
	h.verified()
	var during receipt
	h.control.onSignal = func(f *fakeExternalControl, id platform.ExternalIdentity, _ platform.ExternalSignal) {
		during, _ = readReceipt(ControlDirectory(h.stateDir), h.dev)
		delete(f.procs, id.PID)
		h.vacant(address, health)
	}
	if _, err := h.act(h.dev, ActionStop); err != nil {
		t.Fatalf("stop: %v", err)
	}
	stopped := h.await(h.dev, "stop settled", func(e Entry) bool { return e.State != StateStopping })
	if stopped.State != StateStopped || h.receiptExists(h.dev) {
		t.Fatalf("stopped: %+v; signals: %v", stopped, h.control.signals())
	}
	if got := h.control.signals(); len(got) != 1 || got[0] != leafTerm {
		t.Fatalf("signals: %v", got)
	}
	if len(during.Endpoints) == 0 {
		t.Fatalf("intent: %+v", during)
	}
	for _, endpoint := range during.Endpoints {
		if !strings.HasPrefix(endpoint.URL, address) || endpoint.Port != 39160 {
			t.Fatalf("intent endpoint: %+v", endpoint)
		}
	}
}

// Another program holding the port on separate concrete addresses, as a
// tailnet listener does, neither prevents the Stop nor is touched by it.
func TestExternalCommandStopBesideAnOwnerOfSeparateAddresses(t *testing.T) {
	h := newLeafHarness(t)
	h.serveElsewhere()
	tailnet := externalIdentity(4300, 60)
	h.control.add(platform.ExternalProcess{Identity: tailnet, Executable: []byte("/synthetic/Applications/Tailscale"), CWD: []byte("/"), CWDDevice: 1, CWDInode: 2,
		Listeners: []platform.RawListener{{Family: "IPv4", Address: "100.64.0.7", Port: 39160}, {Family: "IPv6", Address: "fd7a:115c:a1e0::7", Port: 39160}}})
	h.endsOnTerm()
	h.supervise()
	h.verified()
	if _, err := h.act(h.dev, ActionStop); err != nil {
		t.Fatalf("stop: %v", err)
	}
	stopped := h.await(h.dev, "stop settled", func(e Entry) bool { return e.State != StateStopping })
	if stopped.State != StateStopped || h.receiptExists(h.dev) {
		t.Fatalf("stopped: %+v", stopped)
	}
	if got := h.control.signals(); len(got) != 1 || got[0] != leafTerm {
		t.Fatalf("signals: %v", got)
	}
	if h.control.checkLocked(tailnet) != platform.ExternalOK {
		t.Fatal("the separate owner was touched")
	}
}

func TestReceiptOfAnExternalCommandStopHoldsNoConfiguration(t *testing.T) {
	h := newLeafHarness(t)
	h.serveElsewhere()
	h.supervise()
	h.verified()
	// The server survives, so the receipt stays to be read.
	if _, err := h.act(h.dev, ActionStop); err != nil {
		t.Fatal(err)
	}
	h.await(h.dev, "failed", func(e Entry) bool { return e.State == StateFailed })
	raw, err := os.ReadFile(receiptPath(ControlDirectory(h.stateDir), h.dev))
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"pnpm", "/synthetic/bin/node", "PATH", "HOME"} {
		if strings.Contains(string(raw), private) {
			t.Fatalf("the receipt holds %q: %s", private, raw)
		}
	}
}

func TestExternalCommandStopNeedsAVerifiedLeaf(t *testing.T) {
	for name, shape := range map[string]func(h *leafHarness){
		"no external control": func(h *leafHarness) { h.x = nil },
		"native refusal":      func(h *leafHarness) { h.control.inspect[leafPID] = platform.ExternalDenied },
		"live child":          func(h *leafHarness) { h.control.update(leafPID, func(p *platform.ExternalProcess) { p.Children = 1 }) },
		"another directory": func(h *leafHarness) {
			h.control.update(leafPID, func(p *platform.ExternalProcess) { p.CWD = []byte(filepath.Join(h.root, "app")) })
		},
		"another user": func(h *leafHarness) {
			h.control.update(leafPID, func(p *platform.ExternalProcess) { p.Identity.UID = fakeExternalUID + 1 })
		},
		"partial census": func(h *leafHarness) { h.control.census[39160] = platform.ExternalLimited },
	} {
		t.Run(name, func(t *testing.T) {
			h := newLeafHarness(t)
			h.serveElsewhere()
			shape(h)
			h.supervise()
			item := h.observe(h.dev)
			if item.State != StateExternal || item.CanStop || item.Reason != ReasonStartedOutside || item.Message != messages[ReasonStartedOutside] {
				t.Fatalf("entry: %+v", item)
			}
			if _, err := h.act(h.dev, ActionStop); reasonOf(err) != "conflict/not_permitted" {
				t.Fatalf("stop: %v", err)
			}
			if len(h.control.signals()) != 0 || h.receiptExists(h.dev) {
				t.Fatal("an unverified server was signalled or recorded")
			}
		})
	}
}

func TestExternalCommandProofBindsTheShownRevision(t *testing.T) {
	t.Run("an unchanged target keeps its revision and renews its proof", func(t *testing.T) {
		h := newLeafHarness(t)
		h.serveElsewhere()
		h.supervise()
		shown := h.verified()
		h.clock.advance(20 * time.Second)
		again := h.observe(h.dev)
		h.clock.advance(20 * time.Second)
		// 40 seconds after the first proof, the renewed one is still fresh.
		if again.Revision != shown.Revision || !h.entry(h.dev).CanStop {
			t.Fatalf("again: %+v shown %d", again, shown.Revision)
		}
	})
	t.Run("a changed target advances the revision", func(t *testing.T) {
		h := newLeafHarness(t)
		h.serveElsewhere()
		h.supervise()
		shown := h.verified()
		// A second listener: nothing visible changes until the proof refreshes.
		h.clock.advance(20 * time.Second)
		h.control.update(leafPID, func(p *platform.ExternalProcess) {
			p.Listeners = append(p.Listeners, platform.RawListener{Family: "IPv4", Address: "127.0.0.1", Port: 39170})
		})
		later := h.observe(h.dev)
		if later.Revision == shown.Revision || later.State != shown.State || later.Readiness != shown.Readiness || !later.CanStop {
			t.Fatalf("later: %+v", later)
		}
		if _, err := h.s.Act(context.Background(), Action{ID: h.dev, Action: ActionStop, Epoch: h.s.epoch, Revision: shown.Revision}); reasonOf(err) != "conflict/stale_request" {
			t.Fatalf("stale stop: %v", err)
		}
		if len(h.control.signals()) != 0 {
			t.Fatal("a stale binding signalled")
		}
	})
	t.Run("an expired proof offers no Stop and advances the revision", func(t *testing.T) {
		h := newLeafHarness(t)
		h.serveElsewhere()
		h.supervise()
		shown := h.verified()
		h.clock.advance(externalProofAge + time.Second)
		before := h.calls()
		if item := h.entry(h.dev); item.CanStop {
			t.Fatalf("expired proof offers Stop: %+v", item)
		}
		if _, err := h.act(h.dev, ActionStop); reasonOf(err) != "conflict/not_permitted" || h.calls() != before {
			t.Fatalf("stop with an expired proof: %v", err)
		}
		h.s.mu.Lock()
		h.s.expireLeavesLocked()
		h.s.mu.Unlock()
		expired := h.entry(h.dev)
		if expired.Revision == shown.Revision || expired.CanStop || expired.Reason != ReasonStartedOutside {
			t.Fatalf("expired: %+v", expired)
		}
		if renewed := h.observe(h.dev); renewed.Revision == expired.Revision || !renewed.CanStop || renewed.Reason != "" {
			t.Fatalf("renewed: %+v", renewed)
		}
	})
	t.Run("a stale observation cannot replace an accepted operation", func(t *testing.T) {
		h := newLeafHarness(t)
		h.serveElsewhere()
		h.supervise()
		h.verified()
		h.s.mu.Lock()
		e := h.s.entries[h.dev]
		generation := e.generation
		h.s.mu.Unlock()
		entered, release := h.holdInspect(h.dev)
		h.act(h.dev, ActionStop)
		<-entered
		// An observation begun before the acceptance settles meanwhile.
		h.s.apply(e, generation, func() { e.state, e.leaf = StateExternal, nil })
		if item := h.entry(h.dev); item.State != StateStopping {
			t.Fatalf("a stale observation replaced the operation: %+v", item)
		}
		h.endsOnTerm()
		close(release)
		h.await(h.dev, "stopped", settled(StateStopped))
	})
}

func TestExternalCommandStopIsCheckedBeforeAnyRead(t *testing.T) {
	t.Run("closing", func(t *testing.T) {
		h := newLeafHarness(t)
		h.serveElsewhere()
		h.supervise()
		h.verified()
		before := h.calls()
		h.s.mu.Lock()
		h.s.closing = true
		h.s.mu.Unlock()
		if _, err := h.act(h.dev, ActionStop); reasonOf(err) != "conflict/not_permitted" || h.calls() != before || h.receiptExists(h.dev) {
			t.Fatalf("stop while closing: %v", err)
		}
	})
	t.Run("capacity", func(t *testing.T) {
		h := newLeafHarness(t)
		h.serveElsewhere()
		h.supervise()
		shown := h.verified()
		before := h.calls()
		h.s.mu.Lock()
		for i := 0; i < MaxEnrollments; i++ {
			id := fmt.Sprintf("en-held-%d", i)
			h.s.entries[id] = &entry{record: Installed{ID: id, Enrollment: Enrollment{Root: fmt.Sprintf("/synthetic/elsewhere/%d", i)}}, busy: true, state: StateStarting}
		}
		offered := h.s.externalStopLocked(h.s.entries[h.dev])
		h.s.mu.Unlock()
		if offered != ReasonNotPermitted {
			t.Fatalf("Stop offered beyond capacity: %q", offered)
		}
		if _, err := h.s.Act(context.Background(), Action{ID: h.dev, Action: ActionStop, Epoch: h.s.epoch, Revision: shown.Revision}); reasonOf(err) != "conflict/not_permitted" || h.calls() != before {
			t.Fatalf("stop beyond capacity: %v", err)
		}
		h.s.mu.Lock()
		for i := 0; i < MaxEnrollments; i++ {
			delete(h.s.entries, fmt.Sprintf("en-held-%d", i))
		}
		h.s.mu.Unlock()
	})
	t.Run("unresolved root", func(t *testing.T) {
		h := newLeafHarness(t)
		h.serveElsewhere()
		directory, err := ensureDirectories(h.stateDir)
		if err != nil {
			t.Fatal(err)
		}
		if err = writeReceipt(directory, receipt{ID: h.prod, RunID: "r-0123456789abcdef", Epoch: "e-earlier", Stage: stageUnresolved, Manager: ManagerCommand, Kind: kindSession,
			Root: h.root, RecordKey: "project:gallery@gallery", SurfaceID: "production"}); err != nil {
			t.Fatal(err)
		}
		h.supervise()
		item := h.observe(h.dev)
		before := h.calls()
		if item.CanStop {
			t.Fatalf("Stop offered at a reserved root: %+v", item)
		}
		if _, err = h.act(h.dev, ActionStop); reasonOf(err) != "conflict/ownership_unknown" || h.calls() != before {
			t.Fatalf("stop at a reserved root: %v", err)
		}
	})
}

func TestAcceptedExternalCommandStopIsOneBusyOperation(t *testing.T) {
	h := newLeafHarness(t)
	h.serveElsewhere()
	h.supervise()
	h.verified()
	entered, release := h.holdInspect(h.dev)
	accepted, err := h.act(h.dev, ActionStop)
	if err != nil {
		t.Fatalf("stop: %v", err)
	}
	<-entered
	var shown Entry
	for _, item := range accepted.Enrollments {
		if item.ID == h.dev {
			shown = item
		}
	}
	if shown.State != StateStopping || shown.CanStop || shown.RunID == "" {
		t.Fatalf("accepted: %+v", shown)
	}
	// The same click again, and a fresh one: one operation only.
	if _, err = h.s.Act(context.Background(), Action{ID: h.dev, Action: ActionStop, Epoch: h.s.epoch, Revision: shown.Revision - 1}); reasonOf(err) != "conflict/stale_request" {
		t.Fatalf("repeated click: %v", err)
	}
	if _, err = h.act(h.dev, ActionStop); reasonOf(err) != "conflict/busy" {
		t.Fatalf("second click: %v", err)
	}
	if _, err = h.act(h.prod, ActionStart); reasonOf(err) != "conflict/root_busy" {
		t.Fatalf("start beside an explicit stop: %v", err)
	}
	if err = h.s.Close(); err == nil {
		t.Fatal("close during an explicit stop")
	}
	h.s.StopAll()
	h.endsOnTerm()
	close(release)
	h.await(h.dev, "stopped", settled(StateStopped))
	if got := h.control.signals(); len(got) != 1 || got[0] != leafTerm {
		t.Fatalf("signals: %v", got)
	}
	if err = h.s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	// Close released the lock only after the work ended: Hold now succeeds.
	lock, err := Hold(h.stateDir)
	if err != nil {
		t.Fatalf("hold after close: %v", err)
	}
	lock.Close()
}

func TestExternalCommandStopRefusesDriftBeforeAnySignal(t *testing.T) {
	for name, change := range map[string]func(h *leafHarness){
		"declaration edited": func(h *leafHarness) { h.source.set(h.declared("pnpm dev --port 39160"), nil) },
		"process replaced": func(h *leafHarness) {
			h.control.update(leafPID, func(p *platform.ExternalProcess) { p.Identity = externalIdentity(leafPID, 99) })
		},
		"exec drift": func(h *leafHarness) {
			h.control.update(leafPID, func(p *platform.ExternalProcess) { p.Identity.Version = 8 })
		},
		"child started": func(h *leafHarness) {
			h.control.update(leafPID, func(p *platform.ExternalProcess) { p.Children = 1 })
		},
		"listener moved": func(h *leafHarness) {
			h.control.update(leafPID, func(p *platform.ExternalProcess) { p.Listeners = nil })
			h.control.add(platform.ExternalProcess{Identity: externalIdentity(4200, 42), Executable: []byte("/synthetic/bin/node"),
				CWD: []byte(h.root), CWDDevice: 16777230, CWDInode: 900,
				Listeners: []platform.RawListener{{Family: "IPv4", Address: "127.0.0.1", Port: 39160}}})
		},
		"root replaced": func(h *leafHarness) {
			h.x.root = func(string) (fileIdentity, bool) { return fileIdentity{Device: 16777230, Inode: 901}, true }
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newLeafHarness(t)
			h.serveElsewhere()
			h.supervise()
			h.verified()
			h.whileBusy(h.dev, func() { change(h) })
			if _, err := h.act(h.dev, ActionStop); err != nil {
				t.Fatalf("stop: %v", err)
			}
			refused := h.await(h.dev, "refused", func(e Entry) bool { return e.State != StateStopping })
			if len(h.control.signals()) != 0 || h.receiptExists(h.dev) || refused.Reason != ReasonStaleRequest || refused.State != StateExternal {
				t.Fatalf("refused: %+v signals %v", refused, h.control.signals())
			}
		})
	}
	t.Run("no durable intent", func(t *testing.T) {
		h := newLeafHarness(t)
		h.serveElsewhere()
		h.supervise()
		h.verified()
		receipts := filepath.Join(ControlDirectory(h.stateDir), receiptsName)
		os.Chmod(receipts, 0500)
		defer os.Chmod(receipts, 0700)
		if _, err := h.act(h.dev, ActionStop); err != nil {
			t.Fatalf("stop: %v", err)
		}
		refused := h.await(h.dev, "refused", func(e Entry) bool { return e.State != StateStopping })
		if len(h.control.signals()) != 0 || refused.Reason != ReasonPersistFailed || refused.State != StateExternal {
			t.Fatalf("refused: %+v signals %v", refused, h.control.signals())
		}
	})
	t.Run("declaration removed keeps the frozen target", func(t *testing.T) {
		h := newLeafHarness(t)
		h.serveElsewhere()
		h.supervise()
		h.verified()
		h.endsOnTerm()
		h.whileBusy(h.dev, func() { h.source.set(nil, nil) })
		h.act(h.dev, ActionStop)
		h.awaitThat("the stopped entry is settled", func() bool {
			h.s.mu.Lock()
			defer h.s.mu.Unlock()
			e := h.s.entries[h.dev]
			return e != nil && !e.busy
		})
		if got := h.control.signals(); len(got) != 1 || got[0] != leafTerm || h.receiptExists(h.dev) || h.entry(h.dev).State != StateStopped {
			t.Fatalf("signals %v", got)
		}
	})
}

func TestExternalCommandStopOutcomes(t *testing.T) {
	for name, c := range map[string]struct {
		shape   func(h *leafHarness)
		state   string
		reason  string
		signals []string
	}{
		"survivor": {func(h *leafHarness) {}, StateFailed, ReasonStopTimeout, []string{leafTerm, leafKill}},
		"replacement": {func(h *leafHarness) {
			// The leaf ends; another process holds the address at once.
			h.control.onSignal = func(f *fakeExternalControl, id platform.ExternalIdentity, _ platform.ExternalSignal) {
				delete(f.procs, id.PID)
			}
		}, StateFailed, ReasonStopFailed, []string{leafTerm}},
		"signal refused": {func(h *leafHarness) { h.control.signal[leafPID] = platform.ExternalDenied }, StateUnknown, ReasonOwnershipUnknown, nil},
		"new child after TERM": {func(h *leafHarness) {
			h.control.onSignal = func(f *fakeExternalControl, id platform.ExternalIdentity, _ platform.ExternalSignal) {
				f.procs[id.PID].Children = 1
			}
		}, StateUnknown, ReasonOwnershipUnknown, []string{leafTerm}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newLeafHarness(t)
			h.serveElsewhere()
			h.supervise()
			h.verified()
			c.shape(h)
			if _, err := h.act(h.dev, ActionStop); err != nil {
				t.Fatalf("stop: %v", err)
			}
			settledEntry := h.await(h.dev, "settled", func(e Entry) bool { return e.State != StateStopping })
			if settledEntry.State != c.state || settledEntry.Reason != c.reason || settledEntry.CanStop || settledEntry.CanStart {
				t.Fatalf("settled: %+v", settledEntry)
			}
			if got := h.control.signals(); strings.Join(got, ",") != strings.Join(c.signals, ",") {
				t.Fatalf("signals: %v", got)
			}
			stored := h.receipt(h.dev)
			if stored.Stage != stageUnresolved || stored.Kind != kindLeaf || stored.Purpose != purposeExternalStop || stored.Reason != c.reason {
				t.Fatalf("receipt: %+v", stored)
			}
			// The root stays reserved; nothing is retried by the drain.
			if _, err := h.act(h.prod, ActionStart); reasonOf(err) != "conflict/ownership_unknown" {
				t.Fatalf("start at the reserved root: %v", err)
			}
			h.s.StopAll()
			if got := h.control.signals(); len(got) != len(c.signals) {
				t.Fatalf("signals after the drain: %v", got)
			}
		})
	}
}

func TestExternalCommandStopReceiptReconcilesOnlyByAbsence(t *testing.T) {
	for name, declaration := range map[string]func(h *leafHarness){
		"declaration edited":  func(h *leafHarness) { h.source.set(h.declared("pnpm dev --port 39160"), nil) },
		"declaration removed": func(h *leafHarness) { h.source.set(nil, nil) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newLeafHarness(t)
			h.serveElsewhere()
			h.supervise()
			h.verified()
			// The server survives; a restart follows.
			h.act(h.dev, ActionStop)
			h.await(h.dev, "failed", func(e Entry) bool { return e.State == StateFailed })
			if err := h.s.Close(); err != nil {
				t.Fatalf("close: %v", err)
			}
			declaration(h)
			h.supervise()
			restored := h.entry(h.dev)
			if restored.State != StateUnknown || restored.CanStop || restored.CanStart {
				t.Fatalf("after restart: %+v", restored)
			}
			if h.has(h.prod) {
				if _, err := h.act(h.prod, ActionStart); reasonOf(err) != "conflict/ownership_unknown" {
					t.Fatalf("a start at the reserved root: %v", err)
				}
			}
			if err := h.s.Reconcile(h.dev); reasonOf(err) != "conflict/ownership_unknown" {
				t.Fatalf("reconcile while the server lives: %v", err)
			}
			if got := h.control.signals(); len(got) != 2 {
				t.Fatalf("a restart or reconciliation signalled: %v", got)
			}
			// It ends by itself; another program on the address still counts.
			h.kill(leafPID)
			if err := h.s.Reconcile(h.dev); reasonOf(err) != "conflict/ownership_unknown" {
				t.Fatalf("reconcile with an occupied endpoint: %v", err)
			}
			h.vacant(devOpenURL, devHealthURL)
			if err := h.s.Reconcile(h.dev); err != nil {
				t.Fatalf("reconcile: %v", err)
			}
			if h.receiptExists(h.dev) || len(h.control.signals()) != 2 {
				t.Fatal("reconciliation kept the receipt or signalled")
			}
		})
	}
	t.Run("without the external control nothing reconciles", func(t *testing.T) {
		h := newLeafHarness(t)
		h.serveElsewhere()
		h.supervise()
		h.verified()
		h.act(h.dev, ActionStop)
		h.await(h.dev, "failed", func(e Entry) bool { return e.State == StateFailed })
		h.s.Close()
		h.x = nil
		h.supervise()
		h.kill(leafPID)
		h.vacant(devOpenURL, devHealthURL)
		if err := h.s.Reconcile(h.dev); reasonOf(err) != "conflict/ownership_unknown" || !h.receiptExists(h.dev) {
			t.Fatalf("reconcile without the control: %v", err)
		}
	})
}

func (h *leafHarness) kill(pid int) {
	h.control.mu.Lock()
	defer h.control.mu.Unlock()
	delete(h.control.procs, pid)
}

func TestExternalStopsOfOneRootExcludeEachOther(t *testing.T) {
	h := newLeafHarness(t)
	command := h.declared("cd app && pnpm dev")[0]
	h.source.set(append(h.ddevDeclared(ddevFacts(), viteSurface(skipVite)), command), nil)
	h.serveElsewhere()
	h.runningElsewhere("healthy")
	h.supervise()
	h.verified()
	if web := h.observe(h.web); !web.CanStop {
		t.Fatalf("DDEV project: %+v", web)
	}
	// The command server's Stop holds the root: the project's Stop waits.
	entered, release := h.holdInspect(h.dev)
	h.act(h.dev, ActionStop)
	<-entered
	if _, err := h.act(h.web, ActionStop); reasonOf(err) != "conflict/root_busy" || h.processes.count() != 0 {
		t.Fatalf("DDEV stop beside a command stop: %v", err)
	}
	h.endsOnTerm()
	close(release)
	h.await(h.dev, "command stopped", settled(StateStopped))
	// And the other way round.
	h.serveElsewhere()
	h.verified()
	var manager *fakeChild
	spawned := make(chan struct{})
	h.processes.prepare = func(_ launch, c *fakeChild) { manager = c; close(spawned) }
	if _, err := h.act(h.web, ActionStop); err != nil {
		t.Fatalf("DDEV stop: %v", err)
	}
	<-spawned
	before := h.calls()
	if _, err := h.act(h.dev, ActionStop); reasonOf(err) != "conflict/root_busy" || h.calls() != before {
		t.Fatalf("command stop beside a DDEV stop: %v", err)
	}
	h.observer.set(func(o *ddevObservation) { o.Containers = nil })
	manager.exit(true, true)
	stopped := h.await(h.web, "DDEV stopped", settled(StateStopped))
	if got := strings.Join(h.arguments(), "|"); got != "--skip-hooks stop" || stopped.CanStop {
		t.Fatalf("invocations: %s", got)
	}
	if got := h.control.signals(); len(got) != 1 {
		t.Fatalf("signals: %v", got)
	}
}

// A server started from a terminal in a nested application directory of the
// project is stopped like one in the root. Before the signal the helper
// reads the current catalogue roots and the directory chain again.
func TestExplicitStopOfACommandServerInANestedDirectory(t *testing.T) {
	h := newLeafHarness(t)
	h.catalogue = &fakeCatalogue{known: true, roots: []string{h.root + "/vendor/lib"}}
	h.serveNested("app/web")
	h.endsOnTerm()
	h.supervise()
	h.verified()
	if _, err := h.act(h.dev, ActionStop); err != nil {
		t.Fatalf("stop: %v", err)
	}
	stopped := h.await(h.dev, "stopped", settled(StateStopped))
	if stopped.CanStop || stopped.Reason != "" || h.receiptExists(h.dev) {
		t.Fatalf("stopped: %+v", stopped)
	}
	if got := h.control.signals(); len(got) != 1 || got[0] != leafTerm {
		t.Fatalf("signals: %v", got)
	}
	h.catalogue.mu.Lock()
	asked := h.catalogue.asked
	h.catalogue.mu.Unlock()
	if asked == 0 {
		t.Fatal("the catalogue roots were not read before the signal")
	}
	if _, ok := h.control.procs[leafParent]; !ok {
		t.Fatal("the parent was touched")
	}
}

// A nested working directory inside another owner's catalogued root is not
// offered for Stop.
func TestExternalCommandStopRefusesADeclaredNestedOwner(t *testing.T) {
	h := newLeafHarness(t)
	records := projectRecords(catalogueProject{id: "project:gallery", recordKey: "project:gallery@gallery", root: h.root, nested: []string{h.root + "/app"}},
		declaredManifest{name: "gallery", catalogueID: "gallery", usable: true, surfaces: []declaredSurface{
			{id: "dev", url: devOpenURL, up: "cd app && pnpm dev", health: []string{"/api/health"}},
		}})
	if len(records) != 1 || len(records[0].source.boundaries) != 1 {
		t.Fatalf("records: %+v", records)
	}
	h.source.set(records, nil)
	h.serveNested("app/web")
	h.supervise()
	item := h.observe(h.dev)
	if item.State != StateExternal || item.CanStop || item.Reason != ReasonStartedOutside {
		t.Fatalf("entry: %+v", item)
	}
	if _, err := h.act(h.dev, ActionStop); reasonOf(err) != "conflict/not_permitted" {
		t.Fatalf("stop: %v", err)
	}
	if len(h.control.signals()) != 0 || h.receiptExists(h.dev) {
		t.Fatal("another owner's server was signalled or recorded")
	}
}

// After the intent is stored, a nested target whose boundary or chain can
// no longer be proven is never signalled; the receipt keeps the root
// reserved as for any undecided Stop.
func TestExternalCommandStopOfANestedDirectoryRefusesLateChanges(t *testing.T) {
	for name, c := range map[string]struct {
		catalogue *fakeCatalogue
		change    func(h *leafHarness)
	}{
		"no catalogue reader":    {nil, func(*leafHarness) {}},
		"catalogue unreadable":   {&fakeCatalogue{known: false}, func(*leafHarness) {}},
		"catalogue root on path": {&fakeCatalogue{known: true}, func(h *leafHarness) { h.catalogue.roots = []string{h.root + "/app"} }},
		"intermediate replaced":  {&fakeCatalogue{known: true}, func(h *leafHarness) { h.chains[h.root+"/app/web"][1].Inode = 950 }},
		"chain no longer proven": {&fakeCatalogue{known: true}, func(h *leafHarness) { delete(h.chains, h.root+"/app/web") }},
	} {
		t.Run(name, func(t *testing.T) {
			h := newLeafHarness(t)
			h.catalogue = c.catalogue
			h.serveNested("app/web")
			h.endsOnTerm()
			h.supervise()
			h.verified()
			// The change lands once the operation stored its intent, after
			// the admission's fresh proof.
			saved := false
			h.control.onInspect = func(int) {
				h.s.mu.Lock()
				busy := h.s.entries[h.dev].busy
				h.s.mu.Unlock()
				if busy && !saved && h.receiptExists(h.dev) {
					saved = true
					h.chainMu.Lock()
					if h.catalogue != nil {
						h.catalogue.mu.Lock()
					}
					c.change(h)
					if h.catalogue != nil {
						h.catalogue.mu.Unlock()
					}
					h.chainMu.Unlock()
				}
			}
			if _, err := h.act(h.dev, ActionStop); err != nil {
				t.Fatalf("stop: %v", err)
			}
			settledEntry := h.await(h.dev, "settled", func(e Entry) bool { return e.State != StateStopping })
			if settledEntry.State != StateUnknown || settledEntry.Reason != ReasonOwnershipUnknown || settledEntry.CanStop {
				t.Fatalf("settled: %+v", settledEntry)
			}
			if got := h.control.signals(); len(got) != 0 {
				t.Fatalf("signals: %v", got)
			}
			if stored := h.receipt(h.dev); stored.Stage != stageUnresolved || stored.Kind != kindLeaf {
				t.Fatalf("receipt: %+v", stored)
			}
		})
	}
}
