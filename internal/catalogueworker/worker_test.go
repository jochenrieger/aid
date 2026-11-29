//go:build !windows

package catalogueworker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	catalogue "github.com/jochenrieger/aid/internal/catalogue"
	"github.com/jochenrieger/aid/internal/platform"
)

// These tests author only temporary trees. They never read home state, real
// projects, registries, sockets, installed state or invoke any subprocess.
func fixture(t *testing.T) (Config, Dependencies) {
	t.Helper()
	reader, reason := platform.SystemDirectoryReader()
	if reader == nil {
		t.Skip(reason)
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "workspace")
	state := filepath.Join(base, "state")
	dir := filepath.Join(state, "catalogue-providers", "pr_AAAAAAAAAAAAAAAAAAAAAA", "catalogue")
	for _, p := range []string{root, state, dir} {
		if err := os.MkdirAll(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	proof := func(p string) platform.DirectoryIdentity {
		d, o := reader.OpenRoot(context.Background(), p)
		if o != platform.Found {
			t.Fatal(o)
		}
		defer d.Close()
		i, o := d.(platform.CatalogueDirectory).Identity()
		if o != platform.Found || !i.Local {
			t.Skip("temporary volume is not local APFS/HFS")
		}
		return i
	}
	cfg := Config{HostID: "host-synthetic", ProducerID: "pr_AAAAAAAAAAAAAAAAAAAAAA", RootID: "rt_AAAAAAAAAAAAAAAAAAAAAA", WorkspaceRoot: root, StateDirectory: state, CatalogueDirectory: dir, RootEvidence: evidence(proof(root)), CatalogueEvidence: evidence(proof(dir))}
	deps := Dependencies{Reader: reader, Clock: newClock()}
	return cfg, deps
}
func write(t *testing.T, p, content string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}
func mkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0700); err != nil {
		t.Fatal(err)
	}
}
func eventually(t *testing.T, predicate func() bool) {
	t.Helper()
	end := time.Now().Add(5 * time.Second)
	for time.Now().Before(end) {
		if predicate() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("condition did not become true")
}
func objFile(t *testing.T, p string) catalogue.Object {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var o catalogue.Object
	if json.Unmarshal(b, &o) != nil {
		t.Fatal("invalid JSON")
	}
	return o
}
func readGeneration(cfg Config) string {
	b, _ := os.ReadFile(filepath.Join(cfg.CatalogueDirectory, directoryName))
	var o catalogue.Object
	_ = json.Unmarshal(b, &o)
	g, _ := o["generation"].(string)
	return g
}
func openWorker(t *testing.T, c Config, d Dependencies) *Worker {
	t.Helper()
	w, err := Open(context.Background(), c, d)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close() })
	return w
}
func collectOnce(t *testing.T, w *Worker) {
	t.Helper()
	if err := w.runAttempt(context.Background()); err != nil {
		t.Fatal(err)
	}
}

type testClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*testTimer
}
type testTimer struct {
	clock  *testClock
	at     time.Time
	c      chan time.Time
	active bool
}

func newClock() *testClock          { return &testClock{now: time.Date(2026, 10, 16, 0, 0, 0, 0, time.UTC)} }
func (c *testClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *testClock) NewTimer(d time.Duration) Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &testTimer{clock: c, at: c.now.Add(d), c: make(chan time.Time, 1), active: true}
	c.timers = append(c.timers, t)
	return t
}
func (t *testTimer) C() <-chan time.Time { return t.c }
func (t *testTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	was := t.active
	t.active = false
	return was
}
func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	for _, t := range c.timers {
		if t.active && !t.at.After(c.now) {
			t.active = false
			t.c <- c.now
		}
	}
}
func (c *testClock) active(d time.Duration) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, t := range c.timers {
		if t.active && t.at.Equal(c.now.Add(d)) {
			return true
		}
	}
	return false
}

type wrapEngine struct {
	Engine
	collect func(context.Context, catalogue.Request) (catalogue.Result, error)
}

func (e wrapEngine) Collect(ctx context.Context, r catalogue.Request) (catalogue.Result, error) {
	return e.collect(ctx, r)
}
func factory(hook func(Engine, context.Context, catalogue.Request) (catalogue.Result, error)) EngineFactory {
	return func(f catalogue.FileSystem, now func() time.Time) (Engine, error) {
		e, err := catalogue.New(catalogue.Options{FileSystem: f, Clock: now})
		return wrapEngine{Engine: e, collect: func(c context.Context, r catalogue.Request) (catalogue.Result, error) { return hook(e, c, r) }}, err
	}
}
func TestStartupScheduleBurstSleepAndClose(t *testing.T) {
	cfg, deps := fixture(t)
	clock := deps.Clock.(*testClock)
	var calls atomic.Int32
	blocked := make(chan struct{})
	entered := make(chan struct{})
	deps.Engine = factory(func(e Engine, c context.Context, r catalogue.Request) (catalogue.Result, error) {
		n := calls.Add(1)
		if n == 1 {
			close(entered)
			<-blocked
		}
		return e.Collect(c, r)
	})
	w := openWorker(t, cfg, deps)
	done := make(chan error, 1)
	go func() { done <- w.Run(context.Background()) }()
	<-entered
	for i := 0; i < 200; i++ {
		if err := w.Refresh(); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("duplicate active collector")
	}
	close(blocked)
	eventually(t, func() bool { return calls.Load() == 2 && readGeneration(cfg) != "" && !clock.active(AttemptTimeout) })
	time.Sleep(10 * time.Millisecond)
	if calls.Load() != 2 {
		t.Fatal("burst was not coalesced")
	}
	clock.advance(299 * time.Second)
	time.Sleep(5 * time.Millisecond)
	if calls.Load() != 2 {
		t.Fatal("early scheduled collection")
	}
	clock.advance(time.Second)
	eventually(t, func() bool { return calls.Load() == 3 })
	eventually(t, func() bool { return clock.active(Interval) && !clock.active(AttemptTimeout) })
	// Three missed intervals after sleep produce one refresh, not a catch-up loop.
	clock.advance(900 * time.Second)
	eventually(t, func() bool { return calls.Load() == 4 })
	time.Sleep(10 * time.Millisecond)
	if calls.Load() != 4 {
		t.Fatal("sleep catch-up loop")
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); w.Close() }()
	}
	wg.Wait()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !errors.Is(w.Refresh(), ErrClosed) {
		t.Fatal("refresh accepted after close")
	}
	if !errors.Is(w.Run(context.Background()), ErrClosed) {
		t.Fatal("closed worker ran")
	}
}
func TestTimeoutJoinsBeforeLockReleaseAndDiscardsLateSuccess(t *testing.T) {
	cfg, deps := fixture(t)
	clock := deps.Clock.(*testClock)
	w := openWorker(t, cfg, deps)
	collectOnce(t, w)
	old := readGeneration(cfg)
	entered := make(chan struct{})
	release := make(chan struct{})
	cancelled := make(chan struct{})
	deps.Engine = factory(func(e Engine, c context.Context, r catalogue.Request) (catalogue.Result, error) {
		close(entered)
		<-c.Done()
		close(cancelled)
		<-release
		return e.Collect(context.Background(), r)
	})
	w.deps.Engine = deps.Engine
	done := make(chan error, 1)
	go func() { done <- w.Run(context.Background()) }()
	<-entered
	clock.advance(AttemptTimeout)
	<-cancelled
	if _, err := Open(context.Background(), cfg, deps); !errors.Is(err, ErrOwnership) {
		t.Fatal("blocked collector released lock", err)
	}
	for i := 0; i < 10; i++ {
		w.Refresh()
	}
	closed := make(chan struct{})
	go func() { w.Close(); close(closed) }()
	select {
	case <-closed:
		t.Fatal("close did not join blocked call")
	case <-time.After(15 * time.Millisecond):
	}
	close(release)
	<-closed
	<-done
	if readGeneration(cfg) != old {
		t.Fatal("cancelled result was published")
	}
	replacement := openWorker(t, cfg, Dependencies{Reader: deps.Reader, Clock: clock})
	collectOnce(t, replacement)
}
func TestTimeoutSettlementMarksOfflineAndRecovery(t *testing.T) {
	cfg, deps := fixture(t)
	clock := deps.Clock.(*testClock)
	w := openWorker(t, cfg, deps)
	collectOnce(t, w)
	old := readGeneration(cfg)
	entered := make(chan struct{})
	cancelled := make(chan struct{})
	realFactory := w.deps.Engine
	w.deps.Engine = factory(func(e Engine, c context.Context, r catalogue.Request) (catalogue.Result, error) {
		close(entered)
		<-c.Done()
		close(cancelled)
		return e.Collect(c, r)
	})
	done := make(chan error, 1)
	go func() { done <- w.runAttempt(context.Background()) }()
	<-entered
	clock.advance(AttemptTimeout)
	<-cancelled
	if err := <-done; err == nil {
		t.Fatal("timeout reported success")
	}
	p := objFile(t, filepath.Join(cfg.CatalogueDirectory, directoryName))
	if readGeneration(cfg) != old || p["last_attempt"].(map[string]any)["success"] != false {
		t.Fatal("timeout lost last-good/offline evidence")
	}
	w.deps.Engine = realFactory
	collectOnce(t, w)
	p = objFile(t, filepath.Join(cfg.CatalogueDirectory, directoryName))
	if readGeneration(cfg) == old || p["last_attempt"].(map[string]any)["success"] != true {
		t.Fatal("recovery failed")
	}
}
func TestProducerOwnershipRestartAndIdentity(t *testing.T) {
	for _, kind := range []string{"producer", "host", "root", "root-evidence", "catalogue-evidence", "external"} {
		t.Run(kind, func(t *testing.T) {
			cfg, deps := fixture(t)
			if kind == "external" {
				write(t, filepath.Join(cfg.CatalogueDirectory, directoryName), "{}")
				if _, err := Open(context.Background(), cfg, deps); !errors.Is(err, ErrOwnership) {
					t.Fatal(err)
				}
				return
			}
			w := openWorker(t, cfg, deps)
			collectOnce(t, w)
			w.Close()
			other := cfg
			switch kind {
			case "producer":
				other.ProducerID = "pr_AQAAAAAAAAAAAAAAAAAAAA"
				other.CatalogueDirectory = filepath.Join(cfg.StateDirectory, "catalogue-providers", other.ProducerID, "catalogue")
				mkdir(t, other.CatalogueDirectory)
				marker, err := os.ReadFile(filepath.Join(cfg.CatalogueDirectory, ownerName))
				if err != nil {
					t.Fatal(err)
				}
				write(t, filepath.Join(other.CatalogueDirectory, ownerName), string(marker))
				held, o := deps.Reader.OpenRoot(t.Context(), other.CatalogueDirectory)
				if o != platform.Found {
					t.Fatal(o)
				}
				identity, o := held.(platform.CatalogueDirectory).Identity()
				held.Close()
				if o != platform.Found {
					t.Fatal(o)
				}
				other.CatalogueEvidence = evidence(identity)
			case "host":
				other.HostID += "2"
			case "root":
				other.RootID = "rt_AQAAAAAAAAAAAAAAAAAAAA"
			case "root-evidence":
				other.RootEvidence.Inode++
			case "catalogue-evidence":
				other.CatalogueEvidence.Inode++
			}
			if w, err := Open(context.Background(), other, deps); err == nil {
				w.Close()
				t.Fatal("different producer/identity adopted directory")
			}
			again := openWorker(t, cfg, deps)
			collectOnce(t, again)
		})
	}
}
func TestLastGoodFailureInvalidPreviousAndRecovery(t *testing.T) {
	cfg, deps := fixture(t)
	w := openWorker(t, cfg, deps)
	mkdir(t, filepath.Join(cfg.WorkspaceRoot, "demo", ".git"))
	write(t, filepath.Join(cfg.WorkspaceRoot, "demo", ".git", "HEAD"), "ref: refs/heads/main\n")
	write(t, filepath.Join(cfg.WorkspaceRoot, "demo", "PROJECT.yml"), "schema: cag-project/2\nname: demo\nkind: personal\n")
	collectOnce(t, w)
	before := objFile(t, filepath.Join(cfg.CatalogueDirectory, directoryName))
	g := readGeneration(cfg)
	write(t, filepath.Join(cfg.WorkspaceRoot, "fleet.yml"), "[malformed")
	if err := w.runAttempt(context.Background()); err == nil {
		t.Fatal("malformed source accepted")
	}
	after := objFile(t, filepath.Join(cfg.CatalogueDirectory, directoryName))
	if readGeneration(cfg) != g || after["metadata_at"] != before["metadata_at"] || after["last_attempt"].(map[string]any)["success"] != false {
		t.Fatal("failure freshness/retention")
	}
	if err := os.Remove(filepath.Join(cfg.WorkspaceRoot, "fleet.yml")); err != nil {
		t.Fatal(err)
	}
	collectOnce(t, w)
	if readGeneration(cfg) == g {
		t.Fatal("recovery did not advance")
	}
	state := filepath.Join(cfg.CatalogueDirectory, stateName)
	b, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	var e envelope
	if decode(b, &e) != nil {
		t.Fatal("state decode")
	}
	e.Snapshot["root"] = "/unauthorized-synthetic"
	bad, _ := json.Marshal(e)
	write(t, state, string(bad))
	old := readGeneration(cfg)
	if err = w.runAttempt(context.Background()); !errors.Is(err, ErrOwnership) {
		t.Fatal("invalid previous accepted", err)
	}
	if readGeneration(cfg) != old {
		t.Fatal("invalid previous echoed")
	}
}
func TestPublicationFaultsAndRestartReconciliation(t *testing.T) {
	for _, name := range []string{stateName, directoryName} {
		for _, stage := range []string{"write", "fsync", "rename", "sync"} {
			t.Run(name+stage, func(t *testing.T) {
				cfg, deps := fixture(t)
				w := openWorker(t, cfg, deps)
				collectOnce(t, w)
				old := readGeneration(cfg)
				point := name + ":" + stage
				// Bypass reconciliation's projection fault, fault the attempted publish.
				e, err := w.engine(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				prev, err := w.load(e)
				if err != nil {
					t.Fatal(err)
				}
				fresh, err := e.Collect(context.Background(), catalogue.Request{Schema: catalogue.RequestSchema, WorkspaceRoot: cfg.WorkspaceRoot, Previous: prev.Snapshot})
				if err != nil {
					t.Fatal(err)
				}
				next := &envelope{Schema: stateSchema, Registration: cfg, Snapshot: fresh.Snapshot, Attempt: attempt{Success: true, At: deps.Clock.Now().Format(time.RFC3339Nano)}}
				w.deps.Fault = func(p string) error {
					if p == point {
						return errors.New("raw-secret-path-must-not-escape")
					}
					return nil
				}
				err = w.publish(context.Background(), next, fresh.Directory)
				if err == nil {
					t.Fatal("injected failure ignored")
				}
				if err.Error() == "raw-secret-path-must-not-escape" {
					t.Fatal("raw error leaked")
				}
				visible := objFile(t, filepath.Join(cfg.CatalogueDirectory, directoryName))
				if visible["schema"] != catalogue.DirectorySchema {
					t.Fatal("partial projection")
				}
				if stage != "sync" || name == stateName {
					if readGeneration(cfg) != old {
						t.Fatal("failed rename changed projection")
					}
				}
				w.Close()
				deps.Fault = nil
				again := openWorker(t, cfg, deps)
				engine, _ := again.engine(context.Background())
				saved, err := again.reconcile(context.Background(), engine)
				if err != nil {
					t.Fatal(err)
				}
				if saved.Snapshot["generation"] != readGeneration(cfg) {
					t.Fatal("generation mismatch after reconciliation")
				}
				entries, err := os.ReadDir(cfg.CatalogueDirectory)
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range entries {
					if len(entry.Name()) >= 8 && entry.Name()[:8] == ".native-" {
						t.Fatal("temporary publication left behind")
					}
				}
			})
		}
	}
}

func TestCancellationImmediatelyBeforePublicationDoesNotRename(t *testing.T) {
	cfg, deps := fixture(t)
	w := openWorker(t, cfg, deps)
	collectOnce(t, w)
	before, err := os.ReadFile(filepath.Join(cfg.CatalogueDirectory, directoryName))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.deps.Fault = func(stage string) error {
		if stage == stateName+":rename" {
			cancel()
		}
		return nil
	}
	_ = w.runAttempt(ctx)
	after, err := os.ReadFile(filepath.Join(cfg.CatalogueDirectory, directoryName))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		// Reconciliation can regenerate generated_at, but with an unchanged fake
		// clock even its full bytes must remain identical.
		t.Fatal("publication changed after cancellation")
	}
}
func TestIdentityDriftStopsRunAndPreservesProjection(t *testing.T) {
	cfg, deps := fixture(t)
	w := openWorker(t, cfg, deps)
	collectOnce(t, w)
	before := readGeneration(cfg)
	if err := os.Rename(cfg.WorkspaceRoot, cfg.WorkspaceRoot+"-old"); err != nil {
		t.Fatal(err)
	}
	mkdir(t, cfg.WorkspaceRoot)
	if err := w.Run(context.Background()); !errors.Is(err, ErrIdentity) {
		t.Fatal("identity drift did not stop worker", err)
	}
	if readGeneration(cfg) != before {
		t.Fatal("identity drift changed last-good")
	}
}
func TestCloseBeforeRunStartsNothing(t *testing.T) {
	cfg, deps := fixture(t)
	var calls atomic.Int32
	deps.Engine = factory(func(e Engine, c context.Context, r catalogue.Request) (catalogue.Result, error) {
		calls.Add(1)
		return e.Collect(c, r)
	})
	w := openWorker(t, cfg, deps)
	w.Refresh()
	w.Close()
	w.Close()
	if calls.Load() != 0 || readGeneration(cfg) != "" {
		t.Fatal("constructor or close collected")
	}
	replacement := openWorker(t, cfg, deps)
	replacement.Close()
}

func TestMarkerDriftRefusesFurtherPublication(t *testing.T) {
	cfg, deps := fixture(t)
	w := openWorker(t, cfg, deps)
	collectOnce(t, w)
	before := readGeneration(cfg)
	other := cfg
	other.ProducerID += "-different"
	b, err := json.Marshal(owner{ownerSchema, other})
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(cfg.CatalogueDirectory, ownerName), string(b))
	if err := w.runAttempt(context.Background()); !errors.Is(err, ErrOwnership) {
		t.Fatal("producer marker drift accepted", err)
	}
	if readGeneration(cfg) != before {
		t.Fatal("producer drift published")
	}
}
func TestMissingCatalogueIsNeverCreated(t *testing.T) {
	cfg, deps := fixture(t)
	if err := os.Remove(cfg.CatalogueDirectory); err != nil {
		t.Fatal(err)
	}
	if w, err := Open(context.Background(), cfg, deps); err == nil {
		w.Close()
		t.Fatal("missing catalogue accepted")
	}
	if _, err := os.Stat(cfg.CatalogueDirectory); !os.IsNotExist(err) {
		t.Fatal("worker created catalogue")
	}
}
func TestPublicationBudgetsRefuseBeforeReplacingLastGood(t *testing.T) {
	cfg, deps := fixture(t)
	w := openWorker(t, cfg, deps)
	collectOnce(t, w)
	engine, err := w.engine(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	previous, err := w.load(engine)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(cfg.CatalogueDirectory, stateName))
	if err != nil {
		t.Fatal(err)
	}
	base, ok := validatedBase(engine, cfg.WorkspaceRoot, previous.Snapshot)
	if !ok {
		t.Fatal("invalid baseline")
	}
	base["oversized"] = strings.Repeat("x", projectionLimit)
	if err := w.publish(context.Background(), previous, base); !errors.Is(err, ErrPublication) {
		t.Fatal("oversized projection accepted", err)
	}
	after, err := os.ReadFile(filepath.Join(cfg.CatalogueDirectory, stateName))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("oversized projection replaced coherent source")
	}
	// A sparse over-budget private file must be refused before JSON parsing or
	// allocation of its advertised size. It cannot supply an echoed previous.
	f, err := os.OpenFile(filepath.Join(cfg.CatalogueDirectory, stateName), os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Truncate(catalogue.StateLimit + 16385); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	old := readGeneration(cfg)
	if err = w.runAttempt(context.Background()); !errors.Is(err, ErrOwnership) {
		t.Fatal("oversized previous accepted", err)
	}
	if readGeneration(cfg) != old {
		t.Fatal("oversized previous echoed")
	}
}
