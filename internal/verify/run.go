package verify

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"runtime"
	"time"

	"github.com/jochenrieger/aid/internal/api"
	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/web"
)

type dependencies struct {
	supported  bool
	app        func(Config) (application, error)
	client     func(application, string) (apiClient, error)
	references func(model.Host, string) (references, error)
	rss        func() (rssSampler, error)
	listen     func() (net.Listener, error)
	// registry returns a digest of DDEV's registry file, held in memory only.
	registry                          func() ([32]byte, bool)
	poll, ready, next, listener, stop time.Duration
	trial                             timing
	// Unset clocks use one system reading for both: wall for instants compared
	// with collector timestamps, mono for intervals.
	wall func() time.Time
	mono func() time.Duration
}

// applicationConfig is the product configuration the helper starts. Retained
// history is always stated, because the application reads an empty value as
// on: the helper runs with history off unless Config.History asks for it.
func applicationConfig(c Config) api.ApplicationConfig {
	history := "off"
	if c.History {
		history = "on"
	}
	return api.ApplicationConfig{Port: 0, StateDirectory: c.StateDirectory, TailscalePath: c.TailscalePath, Assets: web.Assets(), History: history}
}

func production() dependencies {
	return dependencies{supported: runtime.GOOS == "darwin", app: func(c Config) (application, error) {
		a, e := api.NewApplication(applicationConfig(c))
		if e != nil {
			return nil, e
		}
		return appRuntime{a}, nil
	}, client: func(a application, s string) (apiClient, error) {
		c, err := newClient(a.endpoint(), a.tokenFile(), s)
		if err != nil {
			return nil, err
		}
		return c, nil
	}, references: newReferences, rss: newRSS, registry: func() ([32]byte, bool) {
		home, err := os.UserHomeDir()
		if err != nil {
			return [32]byte{}, false
		}
		return registryDigest(home)
	}, listen: func() (net.Listener, error) { return net.Listen("tcp4", "127.0.0.1:0") }, poll: 200 * time.Millisecond, ready: 40 * time.Second, next: 35 * time.Second, listener: 30 * time.Second, stop: 7 * time.Second, trial: trialTiming}
}

// Run never starts collectors without explicit Live opt-in and fresh private
// state. The caller owns signal cancellation; it must not print raw errors.
func Run(ctx context.Context, c Config, out io.Writer) (Report, error) {
	return run(ctx, c, out, production())
}

func pollSnapshot(ctx context.Context, client apiClient, interval, timeout time.Duration, accept func(model.Snapshot) bool) (model.Snapshot, error) {
	operation, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		snapshot, err := client.snapshot(operation)
		if err != nil {
			if ctx.Err() != nil {
				return model.Snapshot{}, ctx.Err()
			}
			if operation.Err() != nil {
				return model.Snapshot{}, failure("observation-wait-timeout")
			}
			return model.Snapshot{}, err
		}
		if accept(snapshot) {
			return snapshot, nil
		}
		if err = wait(operation, interval); err != nil {
			if ctx.Err() != nil {
				return snapshot, ctx.Err()
			}
			return snapshot, failure("observation-wait-timeout")
		}
	}
}
func closest(a, b model.Snapshot, id string, r collect.Result) model.Snapshot {
	distance := func(s model.Snapshot) time.Duration {
		state, ok := sourceState(s, id)
		if !ok || state.ObservationTime == nil {
			return time.Duration(1<<63 - 1)
		}
		d := state.ObservationTime.Sub(r.ObservedAt)
		if d < 0 {
			d = -d
		}
		return d
	}
	if distance(a) < distance(b) {
		return a
	}
	return b
}
func sampleComparison(ctx context.Context, client apiClient, refs references, id string) (comparison, model.Snapshot, collect.Result, error) {
	failed := comparison{check: SourceCheck{SourceID: id, Availability: "unavailable", Freshness: "unknown", ReferenceAvailability: "unavailable", Mismatches: []Mismatch{}, Equivalences: []Equivalence{}, Attempts: 1}}
	before, e := client.snapshot(ctx)
	if e != nil {
		return failed, before, collect.Result{}, e
	}
	reference := refs.read(ctx, id)
	after, e := client.snapshot(ctx)
	if e != nil {
		return failed, after, reference, e
	}
	snapshot := closest(before, after, id, reference)
	return compare(snapshot, id, reference), snapshot, reference, nil
}
func checkSource(ctx context.Context, client apiClient, refs references, id string, d dependencies) (SourceCheck, error) {
	check, _, err := checkSourceSnapshot(ctx, client, refs, id, d)
	return check, err
}

// checkSourceSnapshot also returns the snapshot the final comparison used, so
// that further checks judge the same observation.
func checkSourceSnapshot(ctx context.Context, client apiClient, refs references, id string, d dependencies) (SourceCheck, model.Snapshot, error) {
	first, snapshot, _, err := sampleComparison(ctx, client, refs, id)
	if err != nil {
		return first.check, snapshot, err
	}
	compared := snapshot
	final := first
	if len(first.differences) > 0 && first.check.ReferenceAvailability == "ok" && first.check.ReferenceComplete {
		state, _ := sourceState(snapshot, id)
		_, err = pollSnapshot(ctx, client, d.poll, d.next, func(s model.Snapshot) bool {
			next, ok := sourceState(s, id)
			return ok && next.ObservationGeneration > state.ObservationGeneration
		})
		if err == nil {
			second, after, reference, e := sampleComparison(ctx, client, refs, id)
			if e != nil {
				return first.check, snapshot, e
			}
			final = reconcile(first, second, after, reference)
			compared = after
		} else if !errors.Is(err, failure("observation-wait-timeout")) {
			return final.check, compared, err
		}
		if ctx.Err() != nil {
			return final.check, compared, ctx.Err()
		}
	}
	if id == "native" && len(final.differences) > 0 {
		persistentCached := map[string]bool{}
		persistentReference := map[string]bool{}
		for _, diff := range first.differences {
			if diff.report.Category == "cached-only" {
				persistentCached[diff.key] = true
			}
			if diff.report.Category == "reference-only" {
				persistentReference[diff.key] = true
			}
		}
		eligible := func(diff difference) bool {
			if final.check.Attempts != 2 || diff.key == "" || diff.process == nil || diff.process.StartTime == nil {
				return false
			}
			if diff.report.Category == "reference-only" {
				return !persistentReference[diff.key]
			}
			return diff.report.Category == "cached-only" && !persistentCached[diff.key]
		}
		candidates := []difference{}
		for _, diff := range final.differences {
			if eligible(diff) {
				candidates = append(candidates, diff)
			}
		}
		gone := map[string]bool{}
		var e error
		if len(candidates) > 0 {
			gone, e = refs.gone(ctx, candidates)
		}
		if e == nil {
			retained := []difference{}
			for _, diff := range final.differences {
				if eligible(diff) && gone[diff.key] {
					final.check.ReconciledChanges++
				} else {
					retained = append(retained, diff)
				}
			}
			final.differences = retained
			final.finish()
		} else {
			// Keep the probe outcome visible even when row mismatches reach the
			// bounded report limit.
			final.differences = append([]difference{{report: Mismatch{Entity: "source", Category: "identity-probe-unavailable", Fields: []string{"identity-probe"}}}}, final.differences...)
			final.finish()
		}
	}
	return final.check, compared, nil
}

func listenerPresent(s model.Snapshot, port int, bound time.Time) bool {
	owners := map[string]bool{}
	for _, p := range s.Processes {
		if p.SourceID == "native" && p.PID == os.Getpid() && p.StartTime != nil {
			owners[p.ID] = true
		}
	}
	for _, l := range s.Listeners {
		if l.SourceID == "native" && l.Protocol == "tcp" && l.Family == "IPv4" && l.Address == "127.0.0.1" && l.Port == port && l.ProcessID != nil && owners[*l.ProcessID] && !l.ObservedAt.Before(bound) {
			return true
		}
	}
	return false
}
func measureListener(ctx context.Context, client apiClient, d dependencies) (check ListenerCheck, err error) {
	// One reading supplies a wall instant and monotonic elapsed time. Injected
	// clocks replace it only in synthetic tests.
	started := time.Now()
	read := func() (time.Time, time.Duration) {
		now := time.Now()
		return now.UTC(), now.Sub(started)
	}
	if d.wall != nil && d.mono != nil {
		read = func() (time.Time, time.Duration) { return d.wall(), d.mono() }
	}
	listener, e := d.listen()
	if e != nil {
		return check, failure("owned-listener-create-failed")
	}
	defer func() {
		if check.ClosedAt == nil && listener.Close() == nil {
			now, _ := read()
			check.ClosedAt = &now
		}
	}()
	address, ok := listener.Addr().(*net.TCPAddr)
	if !ok || address.IP.String() != "127.0.0.1" || address.Port < 1 {
		return check, failure("owned-listener-address-invalid")
	}
	bound, boundElapsed := read()
	// Reported instants are the bind instant plus monotonic elapsed time. They
	// are therefore ordered and equal to the reported durations whatever the
	// wall clock does. Later wall readings only feed comparisons with collector
	// timestamps and the discontinuity check below.
	instant := func(elapsed time.Duration) *time.Time {
		at := bound.Add(elapsed - boundElapsed)
		return &at
	}
	check = ListenerCheck{Family: "IPv4", Port: address.Port, BoundAt: &bound}
	added, e := pollSnapshot(ctx, client, d.poll, d.listener, func(s model.Snapshot) bool { return listenerPresent(s, address.Port, bound) })
	if e != nil {
		return check, e
	}
	addedWall, addedElapsed := read()
	addElapsed := addedElapsed - boundElapsed
	check.FirstAddedAt = instant(addedElapsed)
	check.AddMillis = addElapsed.Milliseconds()
	check.AddedGeneration = added.Generation
	if listener.Close() != nil {
		return check, failure("owned-listener-close-failed")
	}
	closedWall, closedElapsed := read()
	check.ClosedAt = instant(closedElapsed)
	removed, e := pollSnapshot(ctx, client, d.poll, d.listener, func(s model.Snapshot) bool {
		state, ok := sourceState(s, "native")
		if !ok || state.Availability != model.OK || state.Freshness != model.Fresh || !state.Complete || state.ObservationTime == nil || !state.ObservationTime.After(closedWall) {
			return false
		}
		for _, l := range s.Listeners {
			if l.SourceID == "native" && l.Family == "IPv4" && l.Address == "127.0.0.1" && l.Port == address.Port {
				return false
			}
		}
		return true
	})
	if e != nil {
		return check, e
	}
	removedWall, removedElapsed := read()
	removeElapsed := removedElapsed - closedElapsed
	check.FirstRemovedAt = instant(removedElapsed)
	check.RemoveMillis = removeElapsed.Milliseconds()
	check.RemovedGeneration = removed.Generation
	// A wall clock that moved against the monotonic one makes the comparisons
	// with collector timestamps unreliable: compare every reading with the bind
	// and with its predecessor.
	readings := []struct {
		wall    time.Time
		elapsed time.Duration
	}{{bound, boundElapsed}, {addedWall, addedElapsed}, {closedWall, closedElapsed}, {removedWall, removedElapsed}}
	for i := 1; i < len(readings); i++ {
		current, previous := readings[i], readings[i-1]
		if clockStepped(current.wall.Sub(bound), current.elapsed-boundElapsed) || clockStepped(current.wall.Sub(previous.wall), current.elapsed-previous.elapsed) {
			return check, failure("clock-discontinuity")
		}
	}
	check.Passed = listenerBudgetMet(addElapsed, removeElapsed)
	return check, nil
}

// clockStepped reports a wall-clock interval that disagrees with the monotonic
// one by more than two seconds. The run then stays incomplete.
func clockStepped(wall, mono time.Duration) bool {
	difference := wall - mono
	return difference < -2*time.Second || difference > 2*time.Second
}

func listenerBudgetMet(add, remove time.Duration) bool {
	return add >= 0 && remove >= 0 && add <= 10*time.Second && remove <= 10*time.Second
}

// ddevScheduled reports whether the DDEV source collects in this run. A source
// that is unsupported here must stay untouched: no attempt, no run, and a
// stated reason.
func ddevScheduled(snapshot model.Snapshot, metrics api.Metrics) (bool, error) {
	state, ok := sourceState(snapshot, "ddev")
	if !ok {
		return false, failure("ddev-source-missing")
	}
	if state.Availability != model.Unsupported {
		return true, nil
	}
	if state.LastAttempt != nil || metrics.Scheduler.Sources["ddev"].Runs != 0 {
		return false, failure("ddev-disabled-contract-failed")
	}
	if len(state.Diagnostics) == 0 {
		return false, failure("ddev-disabled-reason-missing")
	}
	return false, nil
}

func run(ctx context.Context, c Config, out io.Writer, d dependencies) (report Report, err error) {
	if c.Workload == "" {
		c.Workload = "unspecified"
	}
	report = baseReport(c.Workload)
	report.RetainedHistory = c.History
	if err = validate(c, d.supported); err != nil {
		return report, err
	}
	if ctx.Err() != nil {
		return report, ctx.Err()
	}
	state, err := createState(c.StateDirectory)
	if err != nil {
		return report, err
	}
	var app application
	var client apiClient
	var cancel context.CancelFunc
	var done chan error
	p := &progress{writer: out}
	defer func() {
		if client != nil {
			client.close()
		}
		stopped := done == nil
		if cancel != nil {
			cancel()
		}
		if done != nil {
			timer := time.NewTimer(d.stop)
			select {
			case applicationErr := <-done:
				stopped = true
				if applicationErr != nil && err == nil {
					err = failure("application-run-failed")
				}
			case <-timer.C:
				if err == nil {
					err = failure("application-stop-timeout")
				}
			}
			timer.Stop()
		}
		if stopped && app != nil {
			app.close()
		}
		report.Cleanup.ApplicationStopped = stopped
		report.Cleanup.ListenerClosed = report.Listener.BoundAt == nil || report.Listener.ClosedAt != nil
		if stopped {
			if e := state.remove(); e != nil {
				if err == nil {
					err = e
				}
			} else {
				report.Cleanup.StateRemoved = true
			}
		}
		report.FinishedAt = time.Now().UTC()
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		if err != nil {
			report.Verdict = "verification-incomplete"
			report.FailureCode = SafeError(err)
		}
		if e := writeSummary(c.SummaryFile, report); e != nil && err == nil {
			err = e
		}
	}()
	started := time.Now()
	app, err = d.app(c)
	if err != nil {
		return report, failure("application-create-failed")
	}
	for _, s := range app.initial().Sources {
		if s.Availability == model.Initializing {
			report.Startup.InitializingSources++
		}
	}
	operation, stop := context.WithCancel(ctx)
	cancel = stop
	done = make(chan error, 1)
	go func() { done <- app.run(operation) }()
	client, err = d.client(app, c.StateDirectory)
	if err != nil {
		return report, err
	}
	if err = client.public(ctx, "/healthz"); err != nil {
		return report, err
	}
	report.Startup.HealthMillis = time.Since(started).Milliseconds()
	if err = client.public(ctx, "/"); err != nil {
		return report, err
	}
	report.Startup.ShellMillis = time.Since(started).Milliseconds()
	report.Startup.Passed = report.Startup.HealthMillis < 2000 && report.Startup.ShellMillis < 2000 && report.Startup.InitializingSources >= 1
	p.emit("initial-observations", 0, 0, 0)
	snapshot, err := pollSnapshot(ctx, client, d.poll, d.ready, func(s model.Snapshot) bool {
		// An unsupported DDEV source stays as it is; every other source,
		// DDEV included, must have left its initial state.
		for _, id := range []string{"native", "tailscale", "ddev"} {
			state, ok := sourceState(s, id)
			if !ok || state.Availability == model.Initializing {
				return false
			}
		}
		return true
	})
	if err != nil {
		return report, err
	}
	scheduled, err := ddevScheduled(snapshot, app.metrics())
	if err != nil {
		return report, err
	}
	report.DDEV.Scheduled = scheduled
	refs, err := d.references(snapshot.Host, c.TailscalePath)
	if err != nil {
		return report, err
	}
	for _, id := range []string{"native", "tailscale"} {
		p.emit("compare-"+id, 0, 0, 0)
		check, e := checkSource(ctx, client, refs, id, d)
		report.Sources = append(report.Sources, check)
		if e != nil {
			return report, e
		}
	}
	registry, registryKnown := [32]byte{}, false
	if scheduled {
		registry, registryKnown = d.registry()
		p.emit("compare-ddev", 0, 0, 0)
		// States and the attended comparison judge the snapshot that the
		// second reading was compared with, not a later one.
		check, compared, e := checkSourceSnapshot(ctx, client, refs, "ddev", d)
		report.Sources = append(report.Sources, check)
		if e != nil {
			return report, e
		}
		report.DDEV.States = projectStates(compared)
		if c.DDEVReference != "" {
			report.DDEV.Attended = attendedComparison(c.DDEVReference, compared)
		}
		// A registry written during the comparison makes it inconclusive.
		// The product never writes it; the write came from elsewhere.
		after, known := d.registry()
		unchanged := registryKnown && known && after == registry
		report.DDEV.RegistryUnchangedDuringComparison = &unchanged
	}
	report.ReferenceCommands = commandCost(refs.metrics(), collect.RunnerMetrics{})
	report.Listener, err = measureListener(ctx, client, d)
	if err != nil {
		return report, err
	}
	if report.Startup.Passed && report.Listener.Passed && report.Sources[0].Verified && report.Sources[1].Verified {
		report.Verdict = ddevVerdict(scheduled, report)
	}
	if c.Trial {
		sampler, e := d.rss()
		if e != nil {
			return report, e
		}
		report.Trial, err = resourceTrial(ctx, app, client, sampler, d.trial, p)
		if err != nil {
			return report, err
		}
	}
	finalSnapshot, e := client.snapshot(ctx)
	if e != nil {
		return report, e
	}
	stillScheduled, err := ddevScheduled(finalSnapshot, app.metrics())
	if err != nil {
		return report, err
	}
	if stillScheduled != scheduled {
		return report, failure("ddev-schedule-changed")
	}
	if scheduled {
		after, known := d.registry()
		unchanged := registryKnown && known && after == registry
		report.DDEV.RegistryUnchangedDuringRun = &unchanged
	}
	return report, nil
}

// ddevVerdict names the outcome once native and Tailscale are verified. Only
// the last verdict is success for all three sources.
func ddevVerdict(scheduled bool, report Report) string {
	switch {
	case !scheduled:
		return "native-tailscale-verified-ddev-unmet"
	case len(report.Sources) < 3 || !report.Sources[2].Verified:
		return "native-tailscale-verified-ddev-unverified"
	case report.DDEV.RegistryUnchangedDuringComparison == nil || !*report.DDEV.RegistryUnchangedDuringComparison:
		return "native-tailscale-verified-ddev-inconclusive-registry-changed"
	case !report.DDEV.Attended.Provided:
		return "native-tailscale-verified-ddev-consistent-unattended"
	case !report.DDEV.Attended.Passed:
		return "native-tailscale-verified-ddev-attended-mismatch"
	}
	return "native-tailscale-ddev-verified"
}
