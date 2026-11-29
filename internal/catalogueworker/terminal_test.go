//go:build !windows

package catalogueworker

import (
	"bytes"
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

type captureEngine struct {
	Engine
	capture func(context.Context, string, catalogue.Object, string) (catalogue.Result, error)
}

func (e captureEngine) CaptureFailure(ctx context.Context, root string, previous catalogue.Object, code string) (catalogue.Result, error) {
	return e.capture(ctx, root, previous, code)
}
func signalWithin(t *testing.T, c <-chan struct{}) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(5 * time.Second):
		t.Fatal("test barrier not reached")
	}
}
func resultWithin(t *testing.T, c <-chan error) error {
	t.Helper()
	select {
	case err := <-c:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("Run failed to stop after joined terminal drift")
		return nil
	}
}

// Real descriptor reader + pinned owner engine. The engine is held AFTER it
// reports actual descendant drift, so cancellation cannot obscure test setup.
func TestTerminalDriftSurvivesDeadlineShutdownAndSettlement(t *testing.T) {
	for _, mode := range []string{"deadline", "deadline-at-notification", "shutdown", "deadline-shutdown", "publication-deadline", "publication-shutdown", "settlement-timeout", "settlement-fault", "settlement-shutdown"} {
		t.Run(mode, func(t *testing.T) {
			cfg, deps := fixture(t)
			clock := deps.Clock.(*testClock)
			child := filepath.Join(cfg.WorkspaceRoot, "demo")
			head := filepath.Join(child, ".git", "HEAD")
			mkdir(t, filepath.Dir(head))
			write(t, head, strings.Repeat("a", 40)+"\n")
			r := &traceReader{DirectoryReader: deps.Reader}
			deps.Reader = r
			w := openWorker(t, cfg, deps)
			collectOnce(t, w)
			before := snapshotBytes(t, w)
			generation := readGeneration(cfg)
			var changed atomic.Bool
			var sourceReads, sourceMetadata, factories, collects atomic.Int32
			r.afterInfo = func(p string) {
				if within(cfg.WorkspaceRoot, p) {
					sourceMetadata.Add(1)
				}
				if p == head && changed.CompareAndSwap(false, true) {
					outside := filepath.Join(filepath.Dir(cfg.WorkspaceRoot), "outside")
					move(t, child, outside)
					remove(t, filepath.Join(outside, ".git", "HEAD"))
					write(t, filepath.Join(outside, ".git", "HEAD"), "OUTSIDE-ONLY-CONTENT")
				}
			}
			r.afterOpen = func(p string) {
				if within(cfg.WorkspaceRoot, p) {
					sourceReads.Add(1)
				}
			}
			r.afterEntries = func(p string) {
				if within(cfg.WorkspaceRoot, p) {
					sourceReads.Add(1)
				}
			}
			r.afterLink = func(p string) {
				if within(cfg.WorkspaceRoot, p) {
					sourceReads.Add(1)
				}
			}
			drift := make(chan struct{})
			engineRelease := make(chan struct{})
			settling := make(chan struct{})
			settlementRelease := make(chan struct{})
			attemptContext := make(chan context.Context, 1)
			settlementContext := make(chan context.Context, 1)
			var firstContext context.Context
			var releaseEngine, releaseSettlement sync.Once
			var settleBarrier atomic.Bool
			parent, cancel := context.WithCancel(context.Background())
			t.Cleanup(func() {
				cancel()
				releaseEngine.Do(func() { close(engineRelease) })
				releaseSettlement.Do(func() { close(settlementRelease) })
			})
			w.deps.Engine = func(fs catalogue.FileSystem, now func() time.Time) (Engine, error) {
				n := factories.Add(1)
				f := fs.(*confinedFS)
				e, err := catalogue.New(catalogue.Options{FileSystem: fs, Clock: now})
				if err != nil {
					return nil, err
				}
				if n == 1 {
					firstContext = f.ctx
					if mode == "deadline-at-notification" {
						notify := f.onIdentity
						var notified sync.Once
						f.onIdentity = func() { notify(); notified.Do(func() { clock.advance(AttemptTimeout); <-f.ctx.Done() }) }
					}
					return wrapEngine{Engine: e, collect: func(ctx context.Context, request catalogue.Request) (catalogue.Result, error) {
						collects.Add(1)
						// A request already pending before detection must also be
						// discarded when this attempt becomes terminal.
						if err := w.Refresh(); err != nil {
							t.Error("could not queue pre-drift refresh", err)
						}
						result, err := e.Collect(ctx, request)
						attemptContext <- ctx
						close(drift)
						<-engineRelease
						return result, err
					}}, nil
				}
				if strings.HasPrefix(mode, "settlement-") {
					return captureEngine{Engine: e, capture: func(ctx context.Context, root string, previous catalogue.Object, code string) (catalogue.Result, error) {
						result, err := e.CaptureFailure(ctx, root, previous, code)
						if settleBarrier.CompareAndSwap(false, true) {
							settlementContext <- f.ctx
							close(settling)
							<-settlementRelease
						}
						return result, err
					}}, nil
				}
				return e, nil
			}
			if mode == "settlement-fault" {
				w.deps.Fault = func(stage string) error {
					if factories.Load() >= 2 && stage == stateName+":rename" {
						return errors.New("synthetic write fault")
					}
					return nil
				}
			}
			if strings.HasPrefix(mode, "publication-") {
				var faultOnce sync.Once
				w.deps.Fault = func(stage string) error {
					if changed.Load() && stage == stateName+":rename" {
						faultOnce.Do(func() {
							if mode == "publication-deadline" {
								clock.advance(AttemptTimeout)
							} else {
								cancel()
							}
							<-firstContext.Done()
						})
					}
					return nil
				}
			}
			runDone := make(chan error, 1)
			go func() { runDone <- w.Run(parent) }()
			signalWithin(t, drift)
			ctx := <-attemptContext
			if !changed.Load() || !errors.Is(w.LastError(), ErrIdentity) || !errors.Is(w.terminalError(), ErrIdentity) {
				t.Fatal("native drift was not latched before engine return")
			}
			// Restore the source path while the engine is still held. A faulty retry
			// could now succeed, exactly as in the independent reproduction.
			move(t, filepath.Join(filepath.Dir(cfg.WorkspaceRoot), "outside"), child)
			reads, metadata := sourceReads.Load(), sourceMetadata.Load()
			if err := w.Refresh(); !errors.Is(err, ErrIdentity) {
				t.Fatal("terminal busy worker accepted a manual refresh", err)
			}
			var closeDone chan struct{}
			startClose := func() {
				if closeDone == nil {
					closeDone = make(chan struct{})
					go func() { w.Close(); close(closeDone) }()
				}
			}
			if mode == "shutdown" {
				startClose()
			} else if mode != "deadline-at-notification" && !strings.HasPrefix(mode, "publication-") {
				clock.advance(AttemptTimeout)
			}
			if mode == "deadline-shutdown" {
				startClose()
			}
			if !strings.HasPrefix(mode, "publication-") {
				signalWithin(t, ctx.Done())
			}
			if other, err := Open(context.Background(), cfg, deps); err == nil {
				other.Close()
				t.Fatal("second producer acquired ownership before engine joined")
			}
			if closeDone != nil {
				select {
				case <-closeDone:
					t.Fatal("Close detached the engine")
				default:
				}
			}
			releaseEngine.Do(func() { close(engineRelease) })
			if strings.HasPrefix(mode, "settlement-") {
				signalWithin(t, settling)
				settlementCtx := <-settlementContext
				if mode == "settlement-timeout" {
					clock.advance(AttemptTimeout)
				}
				if mode == "settlement-shutdown" {
					startClose()
				}
				if mode == "settlement-shutdown" || mode == "settlement-timeout" {
					signalWithin(t, settlementCtx.Done())
				}
				if other, err := Open(context.Background(), cfg, deps); err == nil {
					other.Close()
					t.Fatal("producer ownership released before settlement joined")
				}
				if closeDone != nil {
					select {
					case <-closeDone:
						t.Fatal("Close detached settlement")
					default:
					}
				}
				releaseSettlement.Do(func() { close(settlementRelease) })
			}
			err := resultWithin(t, runDone)
			if !errors.Is(err, ErrIdentity) || !errors.Is(w.LastError(), ErrIdentity) {
				t.Fatal("terminal drift erased by cancellation or settlement", err, w.LastError())
			}
			if closeDone != nil {
				signalWithin(t, closeDone)
			}
			clock.advance(3 * Interval)
			if !errors.Is(w.Refresh(), ErrClosed) {
				t.Fatal("closed terminal worker accepted refresh")
			}
			if err := w.runAttempt(context.Background()); !errors.Is(err, ErrIdentity) {
				t.Fatal("terminal state allowed a later attempt", err)
			}
			if collects.Load() != 1 || sourceReads.Load() != reads || sourceMetadata.Load() != metadata {
				t.Fatal("source access continued after drift", collects.Load(), sourceReads.Load(), sourceMetadata.Load())
			}
			if readGeneration(cfg) != generation {
				t.Fatal("late success or failure advanced generation")
			}
			reopened := openWorker(t, cfg, deps)
			if !bytes.Equal(before, snapshotBytes(t, reopened)) {
				t.Fatal("terminal settlement changed whole last-good")
			}
			e, _ := reopened.engine(context.Background())
			saved, err := reopened.load(e)
			if err != nil {
				t.Fatal(err)
			}
			if saved.Failure != nil && saved.Failure.Code != "source-containment" {
				t.Fatal("terminal category became recoverable", saved.Failure)
			}
			if mode == "deadline" || mode == "deadline-at-notification" || mode == "publication-deadline" {
				if saved.Failure == nil || saved.Attempt.Success {
					t.Fatal("possible whole-last-good settlement was skipped")
				}
			}
		})
	}
}

func TestOrdinaryDeadlineRunRemainsRecoverable(t *testing.T) {
	cfg, deps := fixture(t)
	clock := deps.Clock.(*testClock)
	w := openWorker(t, cfg, deps)
	collectOnce(t, w)
	old := readGeneration(cfg)
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var calls atomic.Int32
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	w.deps.Engine = factory(func(e Engine, ctx context.Context, r catalogue.Request) (catalogue.Result, error) {
		result, err := e.Collect(ctx, r)
		if calls.Add(1) == 1 {
			close(entered)
			<-ctx.Done()
			<-release
		}
		return result, err // first result is a late genuine success and must be discarded
	})
	done := make(chan error, 1)
	go func() { done <- w.Run(context.Background()) }()
	signalWithin(t, entered)
	clock.advance(AttemptTimeout)
	once.Do(func() { close(release) })
	eventually(t, func() bool { return errors.Is(w.LastError(), ErrCollection) && !clock.active(AttemptTimeout) })
	if w.terminalError() != nil || readGeneration(cfg) != old {
		t.Fatal("ordinary timeout became terminal or published late success")
	}
	e, _ := w.engine(context.Background())
	state, err := w.load(e)
	if err != nil || state.Failure == nil || state.Failure.Code != "collection-failed" {
		t.Fatal("ordinary timeout category", err)
	}
	if err = w.Refresh(); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return calls.Load() == 2 && w.LastError() == nil && readGeneration(cfg) != old })
	w.Close()
	if err = resultWithin(t, done); err != nil {
		t.Fatal(err)
	}
}

// Cover exits outside Collect itself: fleet capture, active CaptureFailure and
// pure previous validation during reconciliation. All use real native drift.
func TestTerminalDriftAtOtherAttemptBoundaries(t *testing.T) {
	for _, phase := range []string{"fleet", "capture-failure", "reconcile"} {
		t.Run(phase, func(t *testing.T) {
			cfg, deps := fixture(t)
			clock := deps.Clock.(*testClock)
			child := filepath.Join(cfg.WorkspaceRoot, "demo")
			head := filepath.Join(child, ".git", "HEAD")
			mkdir(t, filepath.Dir(head))
			write(t, head, strings.Repeat("a", 40)+"\n")
			r := &traceReader{DirectoryReader: deps.Reader}
			deps.Reader = r
			w := openWorker(t, cfg, deps)
			collectOnce(t, w)
			before := snapshotBytes(t, w)
			target := head
			if phase == "fleet" {
				target = filepath.Join(child, "fleet-source.yml")
				write(t, target, "{}\n")
				if err := os.Symlink("demo/fleet-source.yml", filepath.Join(cfg.WorkspaceRoot, "fleet.yml")); err != nil {
					t.Fatal(err)
				}
			}
			if phase == "capture-failure" {
				write(t, filepath.Join(cfg.WorkspaceRoot, "fleet.yml"), "[malformed")
			}
			var changed atomic.Bool
			r.afterInfo = func(p string) {
				if p == target && changed.CompareAndSwap(false, true) {
					move(t, child, filepath.Join(filepath.Dir(cfg.WorkspaceRoot), "outside"))
				}
			}
			var factories, collects, activeCaptures atomic.Int32
			w.deps.Engine = func(fs catalogue.FileSystem, now func() time.Time) (Engine, error) {
				n := factories.Add(1)
				f := fs.(*confinedFS)
				e, err := catalogue.New(catalogue.Options{FileSystem: fs, Clock: now})
				if err != nil {
					return nil, err
				}
				wrapped := wrapEngine{Engine: e, collect: func(ctx context.Context, request catalogue.Request) (catalogue.Result, error) {
					collects.Add(1)
					return e.Collect(ctx, request)
				}}
				if n != 1 {
					return wrapped, nil
				}
				if phase == "fleet" {
					notify := f.onIdentity
					var once sync.Once
					f.onIdentity = func() { notify(); once.Do(func() { clock.advance(AttemptTimeout); <-f.ctx.Done() }) }
					return wrapped, nil
				}
				var once sync.Once
				return captureEngine{Engine: wrapped, capture: func(ctx context.Context, root string, previous catalogue.Object, code string) (catalogue.Result, error) {
					if (phase == "reconcile" && ctx.Err() != nil) || (phase == "capture-failure" && ctx.Err() == nil) {
						once.Do(func() {
							activeCaptures.Add(1)
							file, _ := fs.Open(head)
							if file != nil {
								file.Close()
							}
							if !errors.Is(f.issue(), ErrIdentity) {
								t.Error("native identity drift was not observed in boundary hook")
							}
							clock.advance(AttemptTimeout)
							<-f.ctx.Done()
						})
					}
					return e.CaptureFailure(ctx, root, previous, code)
				}}, nil
			}
			done := make(chan error, 1)
			go func() { done <- w.Run(context.Background()) }()
			err := resultWithin(t, done)
			if !changed.Load() || !errors.Is(err, ErrIdentity) || !errors.Is(w.LastError(), ErrIdentity) {
				t.Fatal("boundary cancellation erased terminal drift", phase, err)
			}
			if collects.Load() != 0 {
				t.Fatal("collection invoked after boundary drift", collects.Load())
			}
			if phase != "fleet" && activeCaptures.Load() != 1 {
				t.Fatal("boundary hook not exercised")
			}
			clock.advance(Interval)
			if !errors.Is(w.Refresh(), ErrClosed) {
				t.Fatal("closed boundary worker accepted refresh")
			}
			reopened := openWorker(t, cfg, deps)
			if !bytes.Equal(before, snapshotBytes(t, reopened)) {
				t.Fatal("boundary settlement changed last-good")
			}
			e, _ := reopened.engine(context.Background())
			state, err := reopened.load(e)
			if err != nil || state.Failure == nil || state.Failure.Code != "source-containment" {
				t.Fatal("boundary settlement category", err)
			}
		})
	}
}

func TestBudgetDeadlineRetainsCategoryAndRemainsRecoverable(t *testing.T) {
	cfg, deps := fixture(t)
	clock := deps.Clock.(*testClock)
	r := &traceReader{DirectoryReader: deps.Reader}
	deps.Reader = r
	w := openWorker(t, cfg, deps)
	collectOnce(t, w)
	before := snapshotBytes(t, w)
	var current *confinedFS
	var once atomic.Bool
	w.deps.Engine = func(fs catalogue.FileSystem, now func() time.Time) (Engine, error) {
		current = fs.(*confinedFS)
		return catalogue.New(catalogue.Options{FileSystem: fs, Clock: now})
	}
	r.entriesOutcome = func(p string, limit int) (platform.Outcome, bool) {
		if p == cfg.WorkspaceRoot && once.CompareAndSwap(false, true) {
			clock.advance(AttemptTimeout)
			<-current.ctx.Done()
			return platform.Limited, true
		}
		return platform.Found, false
	}
	done := make(chan error, 1)
	go func() { done <- w.Run(context.Background()) }()
	eventually(t, func() bool { return errors.Is(w.LastError(), errDiscoveryBudget) && !clock.active(AttemptTimeout) })
	if w.terminalError() != nil {
		t.Fatal("budget became terminal identity")
	}
	// Inspect durable bytes directly while Run is idle; do not invoke a mutable
	// engine factory concurrently with the next attempt.
	b, err := os.ReadFile(filepath.Join(cfg.CatalogueDirectory, stateName))
	if err != nil {
		t.Fatal(err)
	}
	var saved envelope
	if decode(b, &saved) != nil || saved.Failure == nil || saved.Failure.Code != "discovery-budget" {
		t.Fatal("budget erased by cancellation")
	}
	baseline, err := json.Marshal(saved.Snapshot)
	if err != nil || !bytes.Equal(before, baseline) {
		t.Fatal("budget cancellation changed whole previous")
	}
	if err = w.Refresh(); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return w.LastError() == nil && !clock.active(AttemptTimeout) })
	w.Close()
	if err = resultWithin(t, done); err != nil {
		t.Fatal(err)
	}
}

type cancelDuringOpen struct{ cancel context.CancelFunc }

func (r cancelDuringOpen) OpenRoot(context.Context, string) (platform.Directory, platform.Outcome) {
	r.cancel()
	return nil, platform.Failed
}
func TestCancelledOpenDoesNotInventIdentityFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	notified := false
	f := &confinedFS{ctx: ctx, cfg: syntheticConfig(), reader: cancelDuringOpen{cancel}, onIdentity: func() { notified = true }}
	_, err := f.root()
	if !errors.Is(err, context.Canceled) || f.issue() != nil || notified {
		t.Fatal("cancellation invented positive identity evidence", err)
	}
	// A positive identity result remains evidence even when cancellation has
	// already happened; the context is not permitted to erase a detected fault.
	if !errors.Is(f.identityError(), ErrIdentity) || !notified || !errors.Is(f.issue(), ErrIdentity) {
		t.Fatal("cancelled context erased actual identity evidence")
	}
}
