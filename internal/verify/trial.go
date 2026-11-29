package verify

import (
	"context"
	"github.com/jochenrieger/aid/internal/collect"
	"math"
	"runtime"
	"sync"
	"time"
)

type Trial struct {
	Verdict      string `json:"verdict"`
	WarmupMillis int64  `json:"warmupMillis"`
	Idle         Phase  `json:"idle"`
	Load         Phase  `json:"load"`
}
type SourceCost struct {
	SourceID           string `json:"sourceId"`
	Runs               uint64 `json:"runs"`
	CompletedRuns      uint64 `json:"completedRuns"`
	SuccessfulRuns     uint64 `json:"successfulRuns"`
	MinimumRuns        uint64 `json:"minimumRuns"`
	MaximumRuns        uint64 `json:"maximumRuns"`
	Failures           uint64 `json:"failures"`
	DurationMillis     int64  `json:"durationMillis"`
	LifetimePeakActive int    `json:"lifetimePeakActive"`
}
type Sample struct {
	ElapsedMillis int64  `json:"elapsedMillis"`
	RSSBytes      *int64 `json:"rssBytes"`
	HeapBytes     uint64 `json:"heapBytes"`
	Goroutines    int    `json:"goroutines"`
}
type LoadStats struct {
	Requests    uint64  `json:"requests"`
	Errors      uint64  `json:"errors"`
	MissedSlots uint64  `json:"missedSlots"`
	MeanMillis  float64 `json:"meanMillis"`
	MaxMillis   float64 `json:"maxMillis"`
}
type Phase struct {
	TargetMillis                   int64        `json:"targetMillis"`
	WallMillis                     int64        `json:"wallMillis"`
	ParentUserCPUMillis            float64      `json:"parentUserCpuMillis"`
	ParentSystemCPUMillis          float64      `json:"parentSystemCpuMillis"`
	CollectionCommands             CommandCost  `json:"collectionCommands"`
	RSSInstrumentation             CommandCost  `json:"rssInstrumentation"`
	CPUPercentExcludingRSSChildren float64      `json:"cpuPercentExcludingRssChildren"`
	CPUPercentIncludingRSSChildren float64      `json:"cpuPercentIncludingRssChildren"`
	MaxParentRSSBytes              *int64       `json:"maxParentRssBytes"`
	RSSFailures                    uint64       `json:"rssFailures"`
	GoroutineStart                 int          `json:"goroutineStart"`
	GoroutineEnd                   int          `json:"goroutineEnd"`
	GoroutineMax                   int          `json:"goroutineMax"`
	Sources                        []SourceCost `json:"sources"`
	Samples                        []Sample     `json:"samples"`
	API                            LoadStats    `json:"api"`
	ExpectedRequests               uint64       `json:"expectedRequests"`
	SchedulerBounded               bool         `json:"schedulerBounded"`
	CadenceBounded                 bool         `json:"cadenceBounded"`
	SourceRunsSuccessful           bool         `json:"sourceRunsSuccessful"`
	InstrumentationAvailable       bool         `json:"instrumentationAvailable"`
	ParentRusageAvailable          bool         `json:"parentRusageAvailable"`
	CPUBudgetMet                   bool         `json:"cpuBudgetMet"`
	RSSBudgetMet                   bool         `json:"rssBudgetMet"`
}
type timing struct{ warmup, idle, load, sample, progress, rate time.Duration }

var trialTiming = timing{warmup: 35 * time.Second, idle: 600 * time.Second, load: 60 * time.Second, sample: 5 * time.Second, progress: 30 * time.Second, rate: time.Second}

type loadCounters struct {
	mu    sync.Mutex
	stats LoadStats
	total time.Duration
}

func (c *loadCounters) outcome(duration time.Duration, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stats.Requests++
	if err != nil {
		c.stats.Errors++
	}
	c.total += duration
	if float64(duration)/float64(time.Millisecond) > c.stats.MaxMillis {
		c.stats.MaxMillis = float64(duration) / float64(time.Millisecond)
	}
}
func (c *loadCounters) missed() { c.mu.Lock(); defer c.mu.Unlock(); c.stats.MissedSlots++ }
func (c *loadCounters) snapshot() LoadStats {
	c.mu.Lock()
	defer c.mu.Unlock()
	stats := c.stats
	if stats.Requests > 0 {
		stats.MeanMillis = float64(c.total) / float64(time.Millisecond) / float64(stats.Requests)
	}
	return stats
}
func wait(ctx context.Context, duration time.Duration) error {
	if duration <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
func runLoad(ctx context.Context, client apiClient, started time.Time, duration, rate time.Duration, counters *loadCounters, wg *sync.WaitGroup) {
	defer wg.Done()
	slots := int(duration / rate)
	for slot := 0; slot < slots; slot++ {
		due := started.Add(time.Duration(slot) * rate)
		if err := wait(ctx, time.Until(due)); err != nil {
			return
		}
		if ctx.Err() != nil || time.Since(started) >= duration {
			return
		}
		// Drop missed slots rather than issuing a catch-up burst after slow I/O.
		if time.Since(due) >= rate {
			counters.missed()
			continue
		}
		start := time.Now()
		err := client.load(ctx)
		counters.outcome(time.Since(start), err)
	}
}

func measurePhase(ctx context.Context, app application, client apiClient, sampler rssSampler, duration time.Duration, clients int, t timing, p *progress, name string) (Phase, error) {
	started := time.Now()
	before := app.metrics()
	rssBefore := sampler.metrics()
	phase := Phase{TargetMillis: duration.Milliseconds(), Sources: []SourceCost{}, Samples: []Sample{}, GoroutineStart: runtime.NumGoroutine(), ExpectedRequests: uint64(clients) * uint64(duration/t.rate)}
	phaseContext, cancel := context.WithCancel(ctx)
	defer cancel()
	var workers sync.WaitGroup
	counters := &loadCounters{}
	for range clients {
		workers.Add(1)
		go runLoad(phaseContext, client, started, duration, t.rate, counters, &workers)
	}
	sample := func() {
		rss, err := sampler.sample(phaseContext)
		if err != nil {
			phase.RSSFailures++
		}
		var memory runtime.MemStats
		runtime.ReadMemStats(&memory)
		goroutines := runtime.NumGoroutine()
		if goroutines > phase.GoroutineMax {
			phase.GoroutineMax = goroutines
		}
		if rss != nil && (phase.MaxParentRSSBytes == nil || *rss > *phase.MaxParentRSSBytes) {
			value := *rss
			phase.MaxParentRSSBytes = &value
		}
		if len(phase.Samples) < 256 {
			phase.Samples = append(phase.Samples, Sample{ElapsedMillis: time.Since(started).Milliseconds(), RSSBytes: rss, HeapBytes: memory.HeapAlloc, Goroutines: goroutines})
		}
	}
	sample()
	deadline := time.NewTimer(time.Until(started.Add(duration)))
	defer deadline.Stop()
	samples := time.NewTicker(t.sample)
	defer samples.Stop()
	notices := time.NewTicker(t.progress)
	defer notices.Stop()
	var phaseErr error
running:
	for {
		select {
		case <-ctx.Done():
			phaseErr = ctx.Err()
			break running
		case <-deadline.C:
			break running
		case <-samples.C:
			sample()
		case <-notices.C:
			stats := counters.snapshot()
			p.emit(name, time.Since(started), stats.Requests, stats.Errors)
		}
	}
	cancel()
	workers.Wait()
	after := app.metrics()
	phase.WallMillis = time.Since(started).Milliseconds()
	phase.GoroutineEnd = runtime.NumGoroutine()
	phase.API = counters.snapshot()
	phase.ParentUserCPUMillis = float64(after.Parent.UserCPU-before.Parent.UserCPU) / float64(time.Millisecond)
	phase.ParentSystemCPUMillis = float64(after.Parent.SystemCPU-before.Parent.SystemCPU) / float64(time.Millisecond)
	phase.CollectionCommands = commandCost(after.Commands, before.Commands)
	phase.RSSInstrumentation = commandCost(sampler.metrics(), rssBefore)
	wall := time.Since(started).Seconds()
	cpuMillis := phase.ParentUserCPUMillis + phase.ParentSystemCPUMillis + phase.CollectionCommands.UserCPUMillis + phase.CollectionCommands.SystemCPUMillis
	phase.CPUPercentExcludingRSSChildren = cpuMillis / 1000 / wall * 100
	phase.CPUPercentIncludingRSSChildren = (cpuMillis + phase.RSSInstrumentation.UserCPUMillis + phase.RSSInstrumentation.SystemCPUMillis) / 1000 / wall * 100
	phase.ParentRusageAvailable = after.Parent.PeakRSSUnit == "bytes" && cpuMillis >= 0
	phase.InstrumentationAvailable = phase.ParentRusageAvailable && phase.MaxParentRSSBytes != nil && phase.RSSFailures == 0
	phase.CPUBudgetMet = phase.ParentRusageAvailable && phase.CPUPercentExcludingRSSChildren <= 1
	phase.RSSBudgetMet = phase.MaxParentRSSBytes != nil && *phase.MaxParentRSSBytes < 100_000_000
	phase.sourceCosts(before.Scheduler, after.Scheduler, time.Duration(phase.WallMillis)*time.Millisecond)
	p.emit(name, time.Since(started), phase.API.Requests, phase.API.Errors)
	return phase, phaseErr
}

// Runs count starts; completed runs also account for work spanning a boundary.
// At least one successful completion is required even for short injected tests.
func (phase *Phase) sourceCosts(before, after collect.SchedulerMetrics, wall time.Duration) {
	phase.SchedulerBounded = after.PeakActive <= 3
	phase.CadenceBounded = true
	phase.SourceRunsSuccessful = true
	phase.Sources = []SourceCost{}
	// The scheduler still permits at most three concurrent operations even
	// with additional sources. Every scheduled source must be assessed; a trial
	// with a failing source is not representative.
	ids := []string{"native", "tailscale"}
	for _, id := range []string{"ddev", "containers", "launchd-definitions", "launchd-runtime", "launchd-disabled"} {
		if _, scheduled := after.Sources[id]; scheduled {
			ids = append(ids, id)
		}
	}
	for _, id := range ids {
		a, b := after.Sources[id], before.Sources[id]
		if a.PeakActive > 1 {
			phase.SchedulerBounded = false
		}
		interval := 5 * time.Second
		if id != "native" {
			interval = 30 * time.Second
		}
		// The frozen scheduler re-arms at poll time on a 200 ms ticker. A
		// collection can slip one tick even with ordinary wake-latency jitter.
		const schedulerTick = 200 * time.Millisecond
		minimum := int64(math.Floor(float64(wall)/float64(interval+schedulerTick))) - 1
		if minimum < 1 {
			minimum = 1
		}
		maximum := uint64(math.Ceil(float64(wall)/float64(interval))) + 2
		cost := SourceCost{SourceID: id, MinimumRuns: uint64(minimum), MaximumRuns: maximum, LifetimePeakActive: a.PeakActive}
		if a.Runs < b.Runs || a.Failures < b.Failures || a.Duration < b.Duration {
			phase.CadenceBounded = false
			phase.SourceRunsSuccessful = false
			phase.Sources = append(phase.Sources, cost)
			continue
		}
		cost.Runs = a.Runs - b.Runs
		cost.Failures = a.Failures - b.Failures
		cost.DurationMillis = (a.Duration - b.Duration).Milliseconds()
		completed := int64(cost.Runs) + int64(b.Active) - int64(a.Active)
		if completed >= 0 {
			cost.CompletedRuns = uint64(completed)
		}
		if completed < 0 || cost.Failures > cost.CompletedRuns {
			phase.SourceRunsSuccessful = false
		} else {
			cost.SuccessfulRuns = cost.CompletedRuns - cost.Failures
		}
		if cost.Failures != 0 || cost.SuccessfulRuns == 0 {
			phase.SourceRunsSuccessful = false
		}
		phase.Sources = append(phase.Sources, cost)
		if cost.Runs < cost.MinimumRuns || cost.Runs > cost.MaximumRuns {
			phase.CadenceBounded = false
		}
	}
}

func resourceTrial(ctx context.Context, app application, client apiClient, sampler rssSampler, t timing, p *progress) (*Trial, error) {
	p.emit("warmup", 0, 0, 0)
	started := time.Now()
	for time.Since(started) < t.warmup {
		remaining := t.warmup - time.Since(started)
		step := t.progress
		if remaining < step {
			step = remaining
		}
		if err := wait(ctx, step); err != nil {
			return nil, err
		}
		p.emit("warmup", time.Since(started), 0, 0)
	}
	trial := &Trial{Verdict: "trial-incomplete", WarmupMillis: time.Since(started).Milliseconds()}
	var err error
	trial.Idle, err = measurePhase(ctx, app, client, sampler, t.idle, 0, t, p, "idle")
	if err != nil {
		return trial, err
	}
	trial.Load, err = measurePhase(ctx, app, client, sampler, t.load, 4, t, p, "load")
	if err != nil {
		return trial, err
	}
	trial.assess()
	return trial, nil
}

func (trial *Trial) assess() {
	trial.Verdict = "trial-measured-budget-missed"
	if !trial.Idle.InstrumentationAvailable || !trial.Load.InstrumentationAvailable {
		trial.Verdict = "trial-measured-instrumentation-unavailable"
		return
	}
	if !trial.Idle.CadenceBounded || !trial.Load.CadenceBounded || !trial.Idle.SourceRunsSuccessful || !trial.Load.SourceRunsSuccessful || !trial.Idle.SchedulerBounded || !trial.Load.SchedulerBounded {
		trial.Verdict = "trial-measured-collection-not-representative"
		return
	}
	if trial.Idle.CPUBudgetMet && trial.Idle.RSSBudgetMet && trial.Load.RSSBudgetMet && trial.Load.API.Errors == 0 && trial.Load.API.Requests == trial.Load.ExpectedRequests && trial.Load.API.MissedSlots == 0 {
		trial.Verdict = "trial-measured-budget-met"
	}
}
