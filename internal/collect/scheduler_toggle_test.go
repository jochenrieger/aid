package collect

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/model"
)

type toggleTestSource struct {
	id      string
	runs    atomic.Int32
	started chan struct{}
	block   chan struct{}
}

func (s *toggleTestSource) Spec() SourceSpec {
	return SourceSpec{
		ID:       s.id,
		Interval: 30 * time.Second,
		Timeout:  2 * time.Second,
		Coverage: "synthetic",
	}
}

func (s *toggleTestSource) Collect(ctx context.Context) Result {
	if s.runs.Add(1) == 1 && s.started != nil {
		close(s.started)
	}
	if s.block != nil {
		select {
		case <-ctx.Done():
		case <-s.block:
		}
	}
	return Result{
		Availability: model.OK,
		Complete:     true,
		ObservedAt:   time.Now().UTC(),
		Projects: []model.Project{{
			ID: "proj-1", Name: "demo", State: "running",
		}},
	}
}

func TestSchedulerDisableAndReenableSource(t *testing.T) {
	src := &toggleTestSource{id: "ddev"}
	clock := NewSystemClock()
	store := NewStore(model.Host{ID: "host-1", OS: "darwin", Architecture: "arm64", CollectorVersion: model.CollectorVersion}, "live", "inst-1", []SourceSpec{src.Spec()}, clock.Now().Wall.UTC(), nil)

	var enabled atomic.Bool
	enabled.Store(true)
	sched := NewScheduler(store, []Source{src}, clock)
	sched.SetSourceEnabled(func(id string) bool {
		if id == "ddev" {
			return enabled.Load()
		}
		return true
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- sched.Run(ctx) }()
	defer func() {
		cancel()
		<-done
	}()

	// Wait for initial collection.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snap := store.Snapshot()
		if len(snap.Sources) == 1 && snap.Sources[0].Availability == model.OK && len(snap.Projects) == 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if snap := store.Snapshot(); snap.Sources[0].Availability != model.OK || len(snap.Projects) != 1 {
		t.Fatalf("expected initial OK with 1 project, got %+v", snap.Sources[0])
	}

	// Disable the source: store immediately clears records and marks OutOfScope.
	enabled.Store(false)
	sched.ReconcileSources()
	snap := store.Snapshot()
	if snap.Sources[0].Availability != model.OutOfScope || len(snap.Projects) != 0 {
		t.Fatalf("expected OutOfScope with 0 projects after disable, got avail=%v projects=%d", snap.Sources[0].Availability, len(snap.Projects))
	}
	if len(snap.Sources[0].Diagnostics) != 1 || snap.Sources[0].Diagnostics[0].Code != "source-disabled-in-settings" {
		t.Fatalf("expected source-disabled-in-settings diagnostic, got %+v", snap.Sources[0].Diagnostics)
	}
	runsWhileDisabled := src.runs.Load()

	// Re-enable the source: scheduler wakes immediately instead of waiting 30s.
	enabled.Store(true)
	sched.ReconcileSources()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snap = store.Snapshot()
		if snap.Sources[0].Availability == model.OK && len(snap.Projects) == 1 && src.runs.Load() > runsWhileDisabled {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if snap.Sources[0].Availability != model.OK || len(snap.Projects) != 1 {
		t.Fatalf("expected immediate re-collection after re-enable, got avail=%v projects=%d runs=%d", snap.Sources[0].Availability, len(snap.Projects), src.runs.Load())
	}
}

func TestSchedulerDisableLaunchdDefinitionsMidCollectionReleasesBarrier(t *testing.T) {
	started := make(chan struct{})
	block := make(chan struct{})
	src := &toggleTestSource{id: "launchd-definitions", started: started, block: block}
	clock := NewSystemClock()
	store := NewStore(model.Host{ID: "host-1", OS: "darwin", Architecture: "arm64", CollectorVersion: model.CollectorVersion}, "live", "inst-1", []SourceSpec{src.Spec()}, clock.Now().Wall.UTC(), nil)

	var enabled atomic.Bool
	enabled.Store(true)
	sched := NewScheduler(store, []Source{src}, clock)
	sched.SetSourceEnabled(func(id string) bool {
		if id == "launchd-definitions" {
			return enabled.Load()
		}
		return true
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- sched.Run(ctx) }()
	defer func() {
		cancel()
		<-done
	}()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("launchd-definitions did not start collecting")
	}

	// Barrier is armed synchronously by Scheduler.poll; LaunchdSelection must
	// wait until collection finishes or is disabled mid-flight.
	waiterDone := make(chan DefinitionSelection, 1)
	waitCtx, waitCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer waitCancel()
	go func() {
		waiterDone <- store.LaunchdSelection(waitCtx, func() time.Time { return time.Now().UTC() }, "")
	}()

	// Disable launchd-definitions while Collect is still blocked.
	enabled.Store(false)
	sched.ReconcileSources()

	select {
	case sel := <-waiterDone:
		if !sel.Invalidated {
			t.Fatalf("expected invalidated selection after mid-collection disable, got %+v", sel)
		}
	case <-time.After(time.Second):
		t.Fatal("LaunchdSelection waiter stayed blocked after disabling launchd-definitions mid-collection")
	}

	// Unblock any straggler and verify stale Collect does not overwrite OutOfScope
	// or strand a subsequent LaunchdSelection call.
	close(block)
	postCtx, postCancel := context.WithTimeout(context.Background(), time.Second)
	defer postCancel()
	if sel := store.LaunchdSelection(postCtx, func() time.Time { return time.Now().UTC() }, ""); sel.State.Availability != model.OutOfScope {
		t.Fatalf("expected OutOfScope after mid-collection disable, got %+v", sel.State)
	}
}
