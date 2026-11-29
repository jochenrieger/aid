//go:build unix

package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/adapters"
	"github.com/jochenrieger/aid/internal/platform"
)

type gatedPeers struct {
	fakePeers
	onIdentity func()
	onPeer     func()
}

func (p gatedPeers) Identity(pid int) (platform.RawIdentity, platform.Outcome) {
	if p.onIdentity != nil {
		p.onIdentity()
	}
	return p.fakePeers.Identity(pid)
}

func (p gatedPeers) PeerPID(conn *net.UnixConn) (int, platform.Outcome) {
	if p.onPeer != nil {
		p.onPeer()
	}
	return p.fakePeers.PeerPID(conn)
}

func TestCloseBeforeServeBinds(t *testing.T) {
	h := newHarness(t)
	s := h.supervise()
	entered, release := make(chan struct{}), make(chan struct{})
	s.config.Peers = gatedPeers{fakePeers: h.peers, onIdentity: func() { close(entered); <-release }}
	served := make(chan error, 1)
	go func() { served <- s.Serve() }()
	<-entered
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	replacement := h.supervise()
	defer replacement.Close()
	close(release)
	select {
	case err := <-served:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("closed supervisor tried to serve")
	}
	for _, name := range []string{socketName, epochName} {
		if _, err := os.Lstat(filepath.Join(s.directory, name)); !os.IsNotExist(err) {
			t.Fatalf("a superseded supervisor published %s", name)
		}
	}
}

func TestCloseJoinsAcceptedHandlerBeforeReleasingLock(t *testing.T) {
	h := newHarness(t)
	s := h.supervise()
	entered, release := make(chan struct{}), make(chan struct{})
	s.config.Peers = gatedPeers{fakePeers: h.peers, onPeer: func() { close(entered); <-release }}
	served := make(chan error, 1)
	go func() { served <- s.Serve() }()
	path := filepath.Join(s.directory, socketName)
	var conn net.Conn
	var err error
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); {
		conn, err = net.Dial("unix", path)
		if err == nil {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	<-entered
	closed := make(chan error, 1)
	go func() { closed <- s.Close() }()
	<-s.lifetime.Done()
	if lock, err := Hold(h.stateDir); !errors.Is(err, ErrHoldBusy) {
		if lock != nil {
			lock.Close()
		}
		t.Fatalf("handler lost singleton protection: %v", err)
	}
	if _, err := readEpoch(s.directory); err != nil {
		t.Fatal("receipt removed while the handler was active", err)
	}
	conn.Close()
	close(release)
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	if err := <-served; err != nil {
		t.Fatal(err)
	}
	if _, err := readEpoch(s.directory); !errors.Is(err, errMissing) {
		t.Fatal("receipt retained after shutdown", err)
	}
}

func TestIdleObservationGenerationRejectsReplacedRecord(t *testing.T) {
	for _, declared := range []bool{false, true} {
		t.Run(fmt.Sprint(declared), func(t *testing.T) {
			h := newHarness(t)
			id := h.enroll(h.commandEnrollment())
			if declared {
				// Obtain a fresh installed record without an enrollment
				// owning the same ID as the declaration.
				records, _, err := loadEnrollments(ControlDirectory(h.stateDir))
				if err != nil || len(records) != 1 {
					t.Fatal(records, err)
				}
				if err := Unenroll(h.stateDir, id); err != nil {
					t.Fatal(err)
				}
				source := &boundSource{proof: boundTestContext, records: records}
				s, err := NewSupervisor(Config{StateDir: h.stateDir, Peers: h.peers, Processes: h.processes, Prober: h.prober, Source: source})
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
				e := s.entries[id]
				generation := e.generation
				source.records[0].Snapshot += "-changed"
				s.refreshSource(true)
				s.apply(e, generation, func() { t.Error("stale declared observation applied") })
				if e.generation <= generation {
					t.Fatal("declaration did not advance generation")
				}
				return
			}
			s := h.supervise()
			defer s.Close()
			e := s.entries[id]
			generation := e.generation
			h.write("app/package.json", "synthetic changed content", 0600)
			h.enroll(h.commandEnrollment())
			s.reload(false)
			s.apply(e, generation, func() { t.Error("stale enrolled observation applied") })
			if e.generation <= generation {
				t.Fatal("enrollment did not advance generation")
			}
		})
	}
}

type idleBatchProbe struct {
	single  int
	batches [][]adapters.ControlProject
	started chan struct{}
}

func (p *idleBatchProbe) Observe(context.Context, string, string) ddevObservation {
	p.single++
	return ddevObservation{}
}

func (p *idleBatchProbe) ObserveBatch(ctx context.Context, projects []adapters.ControlProject) []ddevObservation {
	p.batches = append(p.batches, projects)
	if p.started != nil {
		close(p.started)
		<-ctx.Done()
	}
	return make([]ddevObservation, len(projects))
}

func TestIdleDDEVBatchDeduplicatesProjectsAndCancelsOnClose(t *testing.T) {
	h := newHarness(t)
	p := &idleBatchProbe{started: make(chan struct{})}
	first := h.ddevEnrollment()
	id := h.enroll(first)
	second := first
	second.SurfaceID = "secondary"
	id2 := h.enroll(second)
	s := h.supervise()
	s.config.DDEV = p
	s.config.Tick = time.Hour
	entries := []idleDDEVEntry{{s.entries[id], 0, s.entries[id].record}, {s.entries[id2], 0, s.entries[id2].record}}
	s.work.Go(func() { s.observeIdleDDEVBatch(entries) })
	<-p.started
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if p.single != 0 || len(p.batches) != 1 || len(p.batches[0]) != 1 || p.batches[0][0].Root != h.root {
		t.Fatalf("idle observations: %+v, singles %d", p.batches, p.single)
	}
}

func TestBoundStartExpiredDuringRefreshCannotWriteReceipt(t *testing.T) {
	h := newHarness(t)
	id := h.enroll(h.ddevEnrollment())
	s := h.supervise()
	defer s.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	source := &boundSource{proof: boundTestContext, onResolve: cancel}
	s.config.Source = source
	item := h.entry(id)
	action := Action{ID: id, Action: ActionStart, Epoch: s.epoch, Revision: item.Revision}
	if _, _, err := s.ActBound(ctx, boundTestContext, action); err == nil || h.receiptExists(id) || h.processes.count() != 0 {
		t.Fatalf("expired refresh accepted Start: %v", err)
	}
}

func TestListPrivateRejectsDirectoryOverflowBeyondSuffixMatches(t *testing.T) {
	directory, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	for i := range 9 {
		if err := os.WriteFile(filepath.Join(directory, fmt.Sprint(i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := listPrivate(directory, ".json", 2); !errors.Is(err, errInvalid) {
		t.Fatalf("directory overflow accepted: %v", err)
	}
}

func TestUnreadableTrackedReceiptRequiresRestoredEvidence(t *testing.T) {
	h := newHarness(t)
	id := h.enroll(h.commandEnrollment())
	directory := ControlDirectory(h.stateDir)
	path := receiptPath(directory, id)
	if err := os.WriteFile(path, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	s := h.supervise()
	defer s.Close()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	s.refreshSource(true)
	if e := h.entry(id); e.CanStart || e.State != StateUnknown || reasonOf(s.Reconcile(id)) != "conflict/ownership_unknown" {
		t.Fatalf("receipt deletion granted authority: %+v", e)
	}
	stored := receiptOf(s.entries[id].record)
	stored.Epoch, stored.RunID, stored.Stage, stored.StartedAt = "e-old", "r-old", stageAccepted, s.stamp()
	if err := writeReceipt(directory, stored); err != nil {
		t.Fatal(err)
	}
	if err := s.Reconcile(id); err != nil || !h.entry(id).CanStart {
		t.Fatalf("restored absence evidence did not reconcile: %v", err)
	}
}

func TestExpiredReadinessDeadlineDoesNotProbe(t *testing.T) {
	h := newHarness(t)
	s := h.supervise()
	defer s.Close()
	h.ready(commandURL)
	record := Installed{Enrollment: h.commandEnrollment()}
	if s.awaitReady(record, PhaseCommand, time.Now().Add(-time.Second)) || h.prober.requests(commandURL) != 0 {
		t.Fatal("expired readiness performed a probe")
	}
	exited := make(chan struct{})
	close(exited)
	for range 100 {
		if !s.wait(time.Now().Add(-time.Second), exited) {
			t.Fatal("a completed exit lost to an expired timer")
		}
	}
}

func TestWireViewCachesRowsAndInvalidatesOnStateChange(t *testing.T) {
	h := newHarness(t)
	id := h.enroll(h.commandEnrollment())
	s := h.supervise()
	defer s.Close()
	now := time.Now()
	s.config.Now = func() time.Time { return now }
	s.mu.Lock()
	first, a := s.wireEnvelopeLocked(false)
	now = now.Add(time.Second)
	second, b := s.wireEnvelopeLocked(false)
	s.mu.Unlock()
	if first.ObservedAt == second.ObservedAt || &a[0] != &b[0] {
		t.Fatal("wire view did not separate fresh timestamp from cached rows")
	}
	e := s.entries[id]
	s.change(e, func() { e.state = StateExternal })
	s.mu.Lock()
	_, c := s.wireEnvelopeLocked(false)
	s.mu.Unlock()
	var rows []Entry
	if err := json.Unmarshal(c, &rows); err != nil || &b[0] == &c[0] || rows[0].State != StateExternal {
		t.Fatalf("cache returned stale rows: %s, %v", c, err)
	}
}

func TestReadEnrollmentRejectsLinkFIFOAndOversize(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "candidate")
	if err := os.WriteFile(path, []byte(strings.Repeat("x", maxEnrollmentFile+1)), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	for _, candidate := range []string{path, link, fifo} {
		if _, err := readEnrollmentFile(candidate); err == nil {
			t.Fatalf("unsafe enrollment accepted: %s", filepath.Base(candidate))
		}
	}
}

func TestOccupancyListSharesHostPortWithoutSharingReadiness(t *testing.T) {
	h := newHarness(t)
	s := h.supervise()
	defer s.Close()
	a := Endpoint{URL: "http://localhost:39000/"}
	b := Endpoint{URL: "http://localhost:39000/check"}
	h.prober.set(a.URL, probeResult{Occupied: true, Known: true, Pinned: "127.0.0.1"})
	var probes int
	h.prober.onProbe = func() { probes++ }
	if occupied, vacant, pinned := s.occupyList([]Endpoint{a, b}); !occupied || vacant || pinned[a.URL] != pinned[b.URL] || probes != 1 {
		t.Fatalf("dedup failed: %t %t %v, %d probes", occupied, vacant, pinned, probes)
	}
}

func TestManagerBuildCacheReusesExactContent(t *testing.T) {
	h := newHarness(t)
	path := h.bin("ddev")
	hasher := newFileHasher()
	var calls int
	managerBuild = func(io.ReaderAt) (string, string, error) {
		calls++
		return ddevCommand, ddevVersion, nil
	}
	for i := range 3 {
		if i == 2 {
			h.write("../bin/ddev", "different executable bytes", 0700)
		}
		resolved, sum, err := hasher.sum(path, true)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := hasher.build(resolved, sum); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 2 {
		t.Fatalf("build metadata read %d times", calls)
	}
}

func TestPrivateWritersUseIndependentTemporaryFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "record.json")
	var group sync.WaitGroup
	for i := range 8 {
		group.Go(func() {
			if err := writePrivate(path, []byte(fmt.Sprint(i))); err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	if files, err := os.ReadDir(dir); err != nil || len(files) != 1 || files[0].Name() != "record.json" {
		t.Fatalf("write left temporary files: %v %v", files, err)
	}
}

func TestDeclaredDDEVWatchChecksEnvironmentReadinessOnce(t *testing.T) {
	h := newDDEVHarness(t, plainSurface("web", plainUp))
	s, err := NewSupervisor(Config{StateDir: h.stateDir, Peers: h.peers, Processes: h.processes, Prober: h.prober, DDEV: h.observer, Source: h.source})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	e := s.entries[h.web]
	if e == nil || len(e.record.Readiness) != 1 {
		t.Fatal("fixture needs one declared environment check")
	}
	url := e.record.Readiness[0].URL
	h.observer.set(func(o *ddevObservation) {
		o.Containers = []ddevContainer{{ID: "web", Service: "web", State: "running", Health: "healthy"}}
	})
	r := &run{record: e.record, children: map[string]child{}, engine: "engine-a", containers: []string{"web"}, environment: true}
	s.watchDDEV(e, r, e.generation)
	if reads := h.prober.requests(url); reads != 1 {
		t.Fatalf("watched environment readiness %d times", reads)
	}
}

type cancelableBoundSource struct {
	boundSource
	entered  chan struct{}
	canceled chan struct{}
}

func (s *cancelableBoundSource) ResolveContext(ctx context.Context) ([]Installed, error) {
	close(s.entered)
	<-ctx.Done()
	close(s.canceled)
	return nil, ctx.Err()
}

func TestBoundStartClientDisconnectCancelsAdmission(t *testing.T) {
	h := newHarness(t)
	id := h.enroll(h.ddevEnrollment())
	s := h.supervise()
	source := &cancelableBoundSource{boundSource: boundSource{proof: boundTestContext}, entered: make(chan struct{}), canceled: make(chan struct{})}
	s.config.Source = source
	s.config.Tick = time.Hour
	item := h.entry(id)
	served := make(chan error, 1)
	go func() { served <- s.Serve() }()
	client := newClient(h.stateDir, h.peers)
	for deadline := time.Now().Add(time.Second); ; {
		if _, err := readEpoch(s.directory); err == nil {
			break
		}
		if !time.Now().Before(deadline) {
			t.Fatal("test socket did not become available")
		}
		time.Sleep(time.Millisecond)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	answered := make(chan error, 1)
	go func() {
		_, _, err := client.ActBound(ctx, boundTestContext, Action{ID: id, Action: ActionStart, Epoch: s.epoch, Revision: item.Revision})
		answered <- err
	}()
	select {
	case <-source.entered:
	case <-time.After(time.Second):
		t.Fatal("Start did not reach source refresh")
	}
	cancel()
	select {
	case <-source.canceled:
	case <-time.After(time.Second):
		t.Fatal("supervisor did not detect the closed connection")
	}
	if err := <-answered; err == nil {
		t.Fatal("client accepted canceled Start")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-served; err != nil {
		t.Fatal(err)
	}
	if h.receiptExists(id) || h.processes.count() != 0 {
		t.Fatal("a disconnected Start persisted or spawned")
	}
}

func BenchmarkSupervisorView55(b *testing.B) {
	s := &Supervisor{config: Config{Now: time.Now}, epoch: "e-synthetic", entries: make(map[string]*entry)}
	for i := range 55 {
		manager := ManagerCommand
		if i >= 40 {
			manager = ManagerDDEV
		}
		name := fmt.Sprintf("project-%02d", i)
		record := Installed{
			ID:         EnrollmentID(name, "web"),
			Enrollment: Enrollment{RecordKey: name, SurfaceID: "web", Label: name, Manager: manager, Root: "/synthetic/" + name},
		}
		e := &entry{record: record, state: StateStopped, readiness: ReadinessUnchecked, changedAt: time.Now(), phases: basePhases(record)}
		s.entries[record.ID] = e
	}
	b.Run("build-and-encode", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := json.Marshal(s.viewLocked()); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("cached-rows", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			s.wireEnvelopeLocked(false)
		}
	})
	payload, err := json.Marshal(response{Version: protocolVersion, Context: boundTestContext, Envelope: new(s.viewLocked())})
	if err != nil {
		b.Fatal(err)
	}
	b.Run("strict-wire-decode", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if decoded, ok := decodeResponse(payload, true); !ok || !validWireEnvelope(*decoded.Envelope) {
				b.Fatal("fixture response rejected")
			}
		}
	})
}

func TestHashInputRefusesGrowthAndTruncation(t *testing.T) {
	for _, changed := range []string{"grown", "s"} {
		if _, err := hashInput(strings.NewReader(changed), 4, 4); err == nil {
			t.Fatal("hash accepted content that changed after Stat")
		}
	}
	if _, err := hashInput(strings.NewReader("same"), 4, 4); err != nil {
		t.Fatal(err)
	}
}

type batchOnlyDDEV struct {
	singleCalls int
	batchCalls  int
}

func (b *batchOnlyDDEV) Observe(_ context.Context, _, _ string) ddevObservation {
	b.singleCalls++
	return ddevObservation{Code: "unexpected-single"}
}

func (b *batchOnlyDDEV) ObserveBatch(_ context.Context, projects []adapters.ControlProject) []ddevObservation {
	b.batchCalls++
	return make([]ddevObservation, len(projects))
}

func TestObserveProjectsDoesNotFallThroughOnCanceledGate(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	ddev := &batchOnlyDDEV{}
	s := &Supervisor{
		config:     Config{DDEV: ddev},
		lifetime:   ctx,
		engineGate: make(chan struct{}, 1),
	}
	s.engineGate <- struct{}{}
	got := s.observeProjects([]adapters.ControlProject{{Name: "a", Root: "/synthetic/a"}, {Name: "b", Root: "/synthetic/b"}})
	if ddev.singleCalls != 0 || ddev.batchCalls != 0 || len(got) != 2 || got[0].Code != "engine-deadline" || got[1].Code != "engine-deadline" {
		t.Fatalf("unexpected fallback: single=%d batch=%d got=%+v", ddev.singleCalls, ddev.batchCalls, got)
	}
}

func TestRunExitedStopsRetriggeringAfterHandledAppExit(t *testing.T) {
	exited := make(chan struct{})
	close(exited)
	r := &run{
		record: Installed{Enrollment: Enrollment{Manager: ManagerDDEV, DDEV: &DDEVRecipe{Vite: true}}},
		children: map[string]child{
			PhaseVite: &fakeChild{exited: exited},
		},
	}
	if !r.exited() {
		t.Fatal("expected unhandled app exit to trigger immediate watch")
	}
	r.appExited = true
	if r.exited() {
		t.Fatal("handled app exit must not re-trigger 2s watches")
	}
}
