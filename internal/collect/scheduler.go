package collect

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jochenrieger/aid/internal/model"
)

type Instant struct {
	Wall      time.Time
	Monotonic time.Duration
}
type Clock interface{ Now() Instant }
type SystemClock struct{ start time.Time }

func NewSystemClock() *SystemClock { return &SystemClock{start: time.Now()} }
func (c *SystemClock) Now() Instant {
	now := time.Now()
	return Instant{Wall: now.Round(0), Monotonic: now.Sub(c.start)}
}

type scheduled struct {
	source   Source
	next     time.Duration
	busy     bool
	disabled bool
	gen      uint64
	cancel   context.CancelFunc
	applyMu  sync.Mutex
}
type Scheduler struct {
	store         *Store
	clock         Clock
	jobs          []*scheduled
	mu            sync.Mutex
	wg            sync.WaitGroup
	operations    chan struct{}
	wake          chan struct{}
	sourceEnabled func(sourceID string) bool
	previous      *Instant
	started       atomic.Bool
	metrics       SchedulerMetrics
}

const (
	// maxSchedulerSleep bounds timer sleep so wall-vs-monotonic discontinuity
	// detection remains well within its 2 s threshold without polling at 5 Hz.
	maxSchedulerSleep = 750 * time.Millisecond
	backlogRetrySleep = 200 * time.Millisecond
	minSchedulerSleep = 10 * time.Millisecond
)

type SourceMetrics struct {
	Runs       uint64
	Failures   uint64
	Duration   time.Duration
	Active     int
	PeakActive int
}
type SchedulerMetrics struct {
	Active     int
	PeakActive int
	Sources    map[string]SourceMetrics
}

func (s *Scheduler) Metrics() SchedulerMetrics {
	s.mu.Lock()
	defer s.mu.Unlock()
	copy := s.metrics
	copy.Sources = make(map[string]SourceMetrics, len(s.metrics.Sources))
	for id, source := range s.metrics.Sources {
		copy.Sources[id] = source
	}
	return copy
}

func NewScheduler(store *Store, sources []Source, clock Clock) *Scheduler {
	s := &Scheduler{
		store:      store,
		clock:      clock,
		operations: make(chan struct{}, 3),
		wake:       make(chan struct{}, 1),
		metrics:    SchedulerMetrics{Sources: make(map[string]SourceMetrics)},
	}
	for _, source := range sources {
		spec := source.Spec()
		if spec.Disabled == model.Unsupported || spec.Disabled == model.OutOfScope {
			continue
		}
		s.jobs = append(s.jobs, &scheduled{source: source})
	}
	return s
}

func (s *Scheduler) signalWake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Scheduler) enabledLocked(sourceID string) bool {
	if s.sourceEnabled == nil {
		return true
	}
	return s.sourceEnabled(sourceID)
}

func disabledBySettingsResult() Result {
	return Result{
		Availability:    model.OutOfScope,
		DiscardPrevious: true,
		Diagnostics: []model.Diagnostic{{
			Code:    "source-disabled-in-settings",
			Message: "Disabled in Services settings.",
		}},
	}
}

func runtimeResetResult() Result {
	return Result{
		Availability:    model.Initializing,
		DiscardPrevious: true,
	}
}

// SetSourceEnabled configures a dynamic predicate that controls whether each
// source is polled. Sources for which fn returns false are marked out-of-scope
// with source-disabled-in-settings and are not polled until re-enabled.
func (s *Scheduler) SetSourceEnabled(fn func(sourceID string) bool) {
	s.mu.Lock()
	s.sourceEnabled = fn
	s.mu.Unlock()
	s.signalWake()
}

// ReconcileSources synchronises all scheduled jobs with the current
// sourceEnabled predicate: newly disabled sources are cancelled and marked
// out-of-scope immediately, while newly enabled sources or sources named in
// wakeIDs are scheduled for immediate collection.
func (s *Scheduler) ReconcileSources(wakeIDs ...string) {
	var wakeSet map[string]bool
	if len(wakeIDs) > 0 {
		wakeSet = make(map[string]bool, len(wakeIDs))
		for _, id := range wakeIDs {
			wakeSet[id] = true
		}
	}
	now := s.clock.Now()
	woke := false
	for _, job := range s.jobs {
		id := job.source.Spec().ID
		// Lock order matches collect goroutines: job.applyMu -> s.mu -> s.store.mu.
		job.applyMu.Lock()
		s.mu.Lock()
		enabled := s.enabledLocked(id)
		needDisable := false
		needReset := false
		if !enabled {
			job.gen++
			if job.cancel != nil {
				job.cancel()
			}
			if !job.disabled {
				job.disabled = true
				needDisable = true
			}
		} else if job.disabled || wakeSet[id] {
			job.gen++
			job.disabled = false
			job.next = 0
			if wakeSet[id] {
				if job.cancel != nil {
					job.cancel()
				}
				needReset = true
			}
			woke = true
		}
		s.mu.Unlock()
		if needDisable {
			epoch := s.store.discontinuityEpoch()
			s.store.apply(id, disabledBySettingsResult(), now.Wall, 0, &epoch)
		} else if needReset {
			// Discard previous engine inventory synchronously when runtime
			// selection changes so a failed first poll on the new runtime
			// cannot retain rows from the old engine.
			epoch := s.store.discontinuityEpoch()
			s.store.apply(id, runtimeResetResult(), now.Wall, 0, &epoch)
		}
		job.applyMu.Unlock()
	}
	if woke {
		s.signalWake()
	}
}

// Run is single-use. Cancellation waits for all bounded owned source operations.
func (s *Scheduler) Run(ctx context.Context) error {
	if !s.started.CompareAndSwap(false, true) {
		return errors.New("scheduler already started")
	}
	defer s.wg.Wait()
	timer := time.NewTimer(maxSchedulerSleep)
	defer timer.Stop()
	for {
		if ctx.Err() != nil {
			return nil
		}
		delay := s.poll(ctx)
		if delay <= 0 {
			continue
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(delay)
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
		case <-s.wake:
		}
	}
}

func (s *Scheduler) poll(ctx context.Context) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock.Now()
	discontinuity := false
	if s.previous != nil {
		wall := now.Wall.Round(0).Sub(s.previous.Wall.Round(0))
		mono := now.Monotonic - s.previous.Monotonic
		delta := wall - mono
		discontinuity = wall < 0 || mono < 0 || delta > 2*time.Second || delta < -2*time.Second
	}
	s.previous = &now
	s.store.Refresh(now.Wall, discontinuity)
	epoch := s.store.discontinuityEpoch()
	for _, job := range s.jobs {
		spec := job.source.Spec()
		if !s.enabledLocked(spec.ID) || job.disabled {
			continue
		}
		if discontinuity {
			job.next = now.Monotonic
		}
		if job.busy || now.Monotonic < job.next {
			continue
		}
		select {
		case s.operations <- struct{}{}:
		default:
			continue
		}
		timeout := spec.Timeout
		if timeout <= 0 {
			timeout = 4 * time.Second
		}
		operation, cancel := context.WithTimeout(ctx, timeout)
		job.busy = true
		job.cancel = cancel
		startGen := job.gen
		metric := s.metrics.Sources[spec.ID]
		metric.Runs++
		metric.Active++
		if metric.Active > metric.PeakActive {
			metric.PeakActive = metric.Active
		}
		s.metrics.Sources[spec.ID] = metric
		s.metrics.Active++
		if s.metrics.Active > s.metrics.PeakActive {
			s.metrics.PeakActive = s.metrics.Active
		}
		interval := spec.Interval
		if interval <= 0 {
			interval = 30 * time.Second
		}
		job.next = now.Monotonic + interval
		// Arm the refresh barrier synchronously before the loop can spawn
		// launchd-runtime or launchd-disabled so they always wait for the new
		// definitions generation instead of racing with goroutine startup.
		if spec.ID == "launchd-definitions" {
			s.store.BeginDefinitionRefresh()
		}
		s.wg.Add(1)
		go func(job *scheduled, spec SourceSpec, operation context.Context, cancel context.CancelFunc, startGen uint64, attempt time.Time, epoch uint64) {
			defer s.wg.Done()
			defer cancel()
			defer func() {
				<-s.operations
				s.mu.Lock()
				job.busy = false
				job.cancel = nil
				needsWake := job.next == 0 && !job.disabled && s.enabledLocked(spec.ID)
				metric := s.metrics.Sources[spec.ID]
				metric.Active--
				s.metrics.Sources[spec.ID] = metric
				s.metrics.Active--
				s.mu.Unlock()
				if needsWake {
					s.signalWake()
				}
			}()
			start := time.Now()
			result := job.source.Collect(operation)
			duration := time.Since(start)
			job.applyMu.Lock()
			s.mu.Lock()
			stale := job.gen != startGen || job.disabled || !s.enabledLocked(spec.ID)
			s.mu.Unlock()
			if !stale {
				if operation.Err() != nil {
					// Reject late records, but preserve a known scope change. The
					// source may already have advanced its private namespace state.
					discard := result.DiscardPrevious || result.Availability == model.OutOfScope
					result = Result{Availability: model.Unavailable, DiscardPrevious: discard, Diagnostics: []model.Diagnostic{{Code: "collection-canceled", Message: "Source collection was canceled or exceeded its deadline."}}}
				}
				s.store.apply(spec.ID, result, attempt, duration, &epoch)
			} else if spec.ID == "launchd-definitions" {
				s.store.endDefinitionRefresh()
			}
			job.applyMu.Unlock()
			s.mu.Lock()
			metric := s.metrics.Sources[spec.ID]
			metric.Duration += duration
			if !stale && result.Availability != model.OK {
				metric.Failures++
			}
			s.metrics.Sources[spec.ID] = metric
			s.mu.Unlock()
		}(job, spec, operation, cancel, startGen, now.Wall, epoch)
	}
	return s.nextDelay(now)
}

func (s *Scheduler) nextDelay(now Instant) time.Duration {
	delay := maxSchedulerSleep
	for _, job := range s.jobs {
		if job.busy || job.disabled || !s.enabledLocked(job.source.Spec().ID) {
			continue
		}
		if job.next <= now.Monotonic {
			// A due job could not start because the concurrency limit was full.
			if backlogRetrySleep < delay {
				delay = backlogRetrySleep
			}
			continue
		}
		if wait := job.next - now.Monotonic; wait < delay {
			delay = wait
		}
	}
	if expiry, ok := s.store.nextExpiry(now.Wall); ok {
		if expiry <= 0 {
			if minSchedulerSleep < delay {
				delay = minSchedulerSleep
			}
		} else if expiry < delay {
			delay = expiry
		}
	}
	if delay < minSchedulerSleep {
		return minSchedulerSleep
	}
	return delay
}
