package collect

import (
	"github.com/jochenrieger/aid/internal/model"
	"sync"
	"testing"
	"time"
)

func TestLiteralMatchingIndependentMatrix(t *testing.T) {
	at := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	identity := model.NewIdentity("fixture-host", [32]byte{1})
	correlate := NewCorrelator(identity)
	tests := []struct {
		name, target, family, address string
		port                          int
		want                          string
	}{
		{"IPv4 exact", "http://127.0.0.1:8080", "IPv4", "127.0.0.1", 8080, "matched"},
		{"IPv4 wildcard", "http://127.0.0.2:8080", "IPv4", "0.0.0.0", 8080, "matched"},
		{"distinct loopback", "http://127.0.0.2:8080", "IPv4", "127.0.0.1", 8080, "no-compatible-listener-observed"},
		{"IPv6 wildcard IPv4 indeterminate", "8080", "IPv6", "::", 8080, "indeterminate"},
		{"specific IPv6 misses IPv4", "127.0.0.1:8080", "IPv6", "::1", 8080, "no-compatible-listener-observed"},
		{"IPv6 loopback wildcard", "http://[::1]:8080/path?q=1", "IPv6", "::", 8080, "matched"},
		{"IPv6 loopback exact", "http://[::1]:8080", "IPv6", "::1", 8080, "matched"},
		{"IPv4 only misses IPv6", "http://[::1]:8080", "IPv4", "0.0.0.0", 8080, "no-compatible-listener-observed"},
		{"tailnet does not cover loopback", "http://127.0.0.1:8080", "IPv4", "100.64.0.1", 8080, "no-compatible-listener-observed"},
		{"nonloopback exact", "http://100.64.0.1:8080", "IPv4", "100.64.0.1", 8080, "matched"},
		{"nonloopback wildcard unverified", "http://100.64.0.1:8080", "IPv4", "0.0.0.0", 8080, "indeterminate"},
		{"nonloopback missing unverified", "http://192.0.2.1:8080", "IPv4", "127.0.0.1", 8080, "indeterminate"},
		{"missing backend", "http://127.0.0.1:8080", "IPv4", "127.0.0.1", 8081, "no-compatible-listener-observed"},
		{"localhost", "http://localhost:8080", "IPv4", "127.0.0.1", 8080, "indeterminate"},
		{"DNS", "http://fixture.test:8080", "IPv4", "127.0.0.1", 8080, "indeterminate"},
		{"unix", "unix:/fixture/socket", "IPv4", "127.0.0.1", 8080, "unsupported"},
		{"bad scheme", "ftp://127.0.0.1:8080", "IPv4", "127.0.0.1", 8080, "unsupported"},
		{"bad port", "http://127.0.0.1:65536", "IPv4", "127.0.0.1", 8080, "unsupported"},
		{"bare IPv6 no port", "[::1]", "IPv6", "::1", 80, "unsupported"},
		{"zone retained", "http://[fe80::1%25fixture0]:8080", "IPv6", "fe80::1%fixture0", 8080, "indeterminate"},
		{"HTTP default", "http://127.0.0.1/path", "IPv4", "127.0.0.1", 80, "matched"},
		{"HTTPS default", "https://127.0.0.1", "IPv4", "127.0.0.1", 443, "matched"},
		{"insecure HTTPS", "https+insecure://127.0.0.1/path", "IPv4", "127.0.0.1", 443, "matched"},
		{"mapped target wildcard", "http://[::ffff:127.0.0.1]:8080", "IPv6", "::", 8080, "indeterminate"},
		{"mapped target exact", "http://[::ffff:127.0.0.1]:8080", "IPv6", "::ffff:127.0.0.1", 8080, "indeterminate"},
		{"mapped target IPv4", "http://[::ffff:127.0.0.1]:8080", "IPv4", "127.0.0.1", 8080, "indeterminate"},
		{"mapped stays uncertain", "http://127.0.0.1:8080", "IPv6", "::ffff:127.0.0.1", 8080, "indeterminate"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			s := model.Snapshot{Sources: []model.SourceState{{ID: "native", Availability: model.OK, Freshness: model.Fresh, Complete: true, ObservationGeneration: 4, ObservationTime: &at}, {ID: "tailscale", Availability: model.OK, Freshness: model.Fresh, Complete: true, ObservationGeneration: 2, ObservationTime: &at}}, Exposures: []model.Exposure{{ID: "e", SourceID: "tailscale", TargetType: "http-proxy", Target: test.target, Supported: true}}, Listeners: []model.Listener{{ID: "l", SourceID: "native", Protocol: "tcp", Family: test.family, Address: test.address, Port: test.port, ProcessID: model.Pointer("p")}}}
			rows := correlate(s)
			if len(rows) != 1 || rows[0].Outcome != test.want {
				t.Fatal(rows)
			}
			if rows[0].Evidence[0].Generation != 4 || rows[0].Evidence[1].Generation != 2 || rows[0].Coverage != "current-user-observable" {
				t.Fatal(rows)
			}
			if test.want == "matched" && (len(rows[0].ListenerIDs) != 1 || len(rows[0].ProcessIDs) != 1 || len(rows[0].ProjectIDs) != 0) {
				t.Fatal(rows)
			}
		})
	}
}
func TestMatchingFreshnessAndVisibleUnsupported(t *testing.T) {
	f := NewCorrelator(model.NewIdentity("h", [32]byte{1}))
	base := model.Snapshot{Sources: []model.SourceState{{ID: "native", Availability: model.OK, Complete: true, Freshness: model.Fresh}, {ID: "tailscale", Availability: model.OK, Complete: true, Freshness: model.Fresh}}, Exposures: []model.Exposure{{ID: "one", SourceID: "tailscale", Supported: true, TargetType: "http-proxy", Target: "8080"}, {ID: "two", SourceID: "tailscale", Supported: false, TargetType: "path", Target: "/fixture"}}, Listeners: []model.Listener{{ID: "l", SourceID: "native", Protocol: "tcp", Family: "IPv4", Address: "127.0.0.1", Port: 8080}}}
	if rows := f(base); rows[0].Outcome != "matched" || rows[1].Outcome != "unsupported" {
		t.Fatal(rows)
	}
	for _, index := range []int{0, 1} {
		for _, state := range []model.SourceState{{Availability: model.Initializing, Freshness: model.Unknown}, {Availability: model.Partial, Freshness: model.Fresh}, {Availability: model.OK, Complete: true, Freshness: model.Stale}, {Availability: model.Unavailable, Freshness: model.Stale}} {
			s := base
			s.Sources = append([]model.SourceState(nil), base.Sources...)
			state.ID = s.Sources[index].ID
			s.Sources[index] = state
			rows := f(s)
			if rows[0].Outcome != "indeterminate" || len(rows[0].ListenerIDs) != 1 {
				t.Fatal(rows)
			}
		}
	}
	s := base
	s.Listeners = nil
	if rows := f(s); rows[0].Outcome != "no-compatible-listener-observed" {
		t.Fatal(rows)
	}
	s.Sources = nil
	if rows := f(s); rows[0].Outcome != "indeterminate" {
		t.Fatal(rows)
	}
}

func TestLiveCorrelatorRecomputedByStoreFreshnessPublication(t *testing.T) {
	at := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	id := model.NewIdentity("h", [32]byte{1})
	store := NewStore(model.Host{ID: "h"}, "live", "fixture-instance", []SourceSpec{{ID: "native", Interval: 5 * time.Second}, {ID: "tailscale", Interval: 30 * time.Second}}, at, NewCorrelator(id))
	store.Apply("native", Result{Availability: model.OK, Complete: true, ObservedAt: at, Listeners: []model.Listener{{ID: "l", SourceID: "native", Protocol: "tcp", Family: "IPv4", Address: "127.0.0.1", Port: 8080}}}, at, 0)
	store.Apply("tailscale", Result{Availability: model.OK, Complete: true, ObservedAt: at, Exposures: []model.Exposure{{ID: "e", SourceID: "tailscale", Supported: true, TargetType: "http-proxy", Target: "8080"}}}, at, 0)
	if s := store.Snapshot(); s.Correlations[0].Outcome != "matched" {
		t.Fatal(s.Correlations)
	}
	store.Refresh(at.Add(16*time.Second), false)
	if s := store.Snapshot(); s.Correlations[0].Outcome != "indeterminate" || s.Correlations[0].Evidence[0].Freshness != model.Stale {
		t.Fatal(s.Correlations)
	}
	fresh := at.Add(17 * time.Second)
	store.Apply("native", Result{Availability: model.OK, Complete: true, ObservedAt: fresh}, fresh, 0)
	if s := store.Snapshot(); s.Correlations[0].Outcome != "no-compatible-listener-observed" {
		t.Fatal(s.Correlations)
	}
	store.Apply("native", Result{Availability: model.Unavailable}, fresh.Add(time.Second), 0)
	if s := store.Snapshot(); s.Correlations[0].Outcome != "indeterminate" {
		t.Fatal(s.Correlations)
	}
}

func TestCanonicalProjectCorrelationOnlyVerifiedLocalEvidence(t *testing.T) {
	id := model.NewIdentity("h", [32]byte{1})
	calls := 0
	canonical := func(v string) (string, error) {
		calls++
		if v == "/fixture/link" {
			return "/fixture/project", nil
		}
		return v, nil
	}
	f := newCorrelator(id, canonical)
	s := model.Snapshot{Sources: []model.SourceState{{ID: "native", Availability: model.OK, Complete: true, Freshness: model.Fresh}, {ID: "ddev", Availability: model.OK, Complete: true, Freshness: model.Fresh}}, Projects: []model.Project{{ID: "project", SourceID: "ddev", Root: "/fixture/link", Locality: "verified-local"}}, Processes: []model.Process{{ID: "inside", SourceID: "native", IdentityAuthoritative: true, CWD: model.Pointer("/fixture/project/sub")}, {ID: "boundary", SourceID: "native", IdentityAuthoritative: true, CWD: model.Pointer("/fixture/project-two")}, {ID: "unknown", SourceID: "native", IdentityAuthoritative: false, CWD: model.Pointer("/fixture/project")}}}
	rows := f(s)
	if len(rows) != 1 || rows[0].Outcome != "matched" || rows[0].ExposureID != nil || rows[0].Method != "canonical-cwd-ancestry" || rows[0].ProcessIDs[0] != "inside" || rows[0].ProjectIDs[0] != "project" || calls != 3 {
		t.Fatal(rows, calls)
	}
	calls = 0
	s.Projects[0].Locality = "unverified"
	if rows = f(s); len(rows) != 0 || calls != 0 {
		t.Fatal(rows, calls)
	}
	s.Projects[0].Locality = "verified-local"
	s.Sources[1].Availability = model.Unsupported
	if rows = f(s); len(rows) != 0 || calls != 0 {
		t.Fatal(rows, calls)
	}
}

func TestUnsupportedIPv6URLAndUnspecifiedTarget(t *testing.T) {
	for _, target := range []string{"http://::1:8080", "::1:8080"} {
		if parsed := parseProxy(target); parsed.outcome != "unsupported" {
			t.Fatal(target, parsed)
		}
	}
	f := NewCorrelator(model.NewIdentity("h", [32]byte{1}))
	s := model.Snapshot{Sources: []model.SourceState{{ID: "native", Availability: model.OK, Complete: true, Freshness: model.Fresh}, {ID: "tailscale", Availability: model.OK, Complete: true, Freshness: model.Fresh}}, Exposures: []model.Exposure{{ID: "e", Supported: true, TargetType: "http-proxy", Target: "http://0.0.0.0:8080"}}, Listeners: []model.Listener{{ID: "l", SourceID: "native", Protocol: "tcp", Family: "IPv4", Address: "0.0.0.0", Port: 8080}}}
	if rows := f(s); rows[0].Outcome != "indeterminate" || len(rows[0].ListenerIDs) != 0 {
		t.Fatal(rows)
	}
}

func TestStoreCorrelationCacheReuseInvalidationAndUnlockedCanonical(t *testing.T) {
	at := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	id := model.NewIdentity("h", [32]byte{1})
	calls := 0
	var blockMu sync.Mutex
	var blockOn string
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	canonical := func(v string) (string, error) {
		calls++
		blockMu.Lock()
		target := blockOn
		blockMu.Unlock()
		if target != "" && v == target {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
		}
		return v, nil
	}
	specs := []SourceSpec{
		{ID: "native", Interval: 5 * time.Second},
		{ID: "ddev", Interval: 30 * time.Second},
		{ID: "tailscale", Interval: 30 * time.Second},
		{ID: "containers", Interval: 30 * time.Second},
		{ID: "launchd-definitions", Interval: 30 * time.Second},
	}
	store := NewStore(model.Host{ID: "h"}, "live", "inst", specs, at, newCorrelator(id, canonical), WithCorrelationCache(LiveCorrelationDependencies...))

	// Multiple processes sharing the same CWD must deduplicate canonical() calls.
	store.Apply("native", Result{
		Availability: model.OK, Complete: true, ObservedAt: at,
		Processes: []model.Process{
			{ID: "p1", SourceID: "native", IdentityAuthoritative: true, CWD: model.Pointer("/synthetic/proj/sub")},
			{ID: "p2", SourceID: "native", IdentityAuthoritative: true, CWD: model.Pointer("/synthetic/proj/sub")},
			{ID: "p3", SourceID: "native", IdentityAuthoritative: true, CWD: model.Pointer("/synthetic/other")},
		},
	}, at, 0)
	store.Apply("ddev", Result{
		Availability: model.OK, Complete: true, ObservedAt: at,
		Projects: []model.Project{{ID: "proj1", SourceID: "ddev", Root: "/synthetic/proj", Locality: "verified-local"}},
	}, at, 0)
	// 1 project root + 2 distinct CWDs = 3 canonical() calls (not 4).
	if calls != 3 {
		t.Fatalf("expected 3 deduplicated canonical calls, got %d", calls)
	}
	if len(store.Snapshot().Correlations) != 2 {
		t.Fatalf("expected 2 project correlations, got %d", len(store.Snapshot().Correlations))
	}

	// Unrelated source updates must reuse cached correlations with zero canonical() calls.
	before := calls
	store.Apply("containers", Result{Availability: model.OK, Complete: true, ObservedAt: at.Add(time.Second), ObservationScopeID: model.Pointer("scope")}, at.Add(time.Second), 0)
	store.Apply("launchd-definitions", Result{Availability: model.OK, Complete: true, ObservedAt: at.Add(2 * time.Second), ObservationScopeID: model.Pointer("scope")}, at.Add(2*time.Second), 0)
	if calls != before {
		t.Fatalf("unrelated source updates triggered %d canonical calls", calls-before)
	}
	if len(store.Snapshot().Correlations) != 2 {
		t.Fatalf("cached correlations lost after unrelated updates: %v", store.Snapshot().Correlations)
	}

	// Freshness expiry on native must invalidate cached correlations.
	store.Refresh(at.Add(16*time.Second), false)
	if len(store.Snapshot().Correlations) != 0 {
		t.Fatalf("stale native kept project correlations: %v", store.Snapshot().Correlations)
	}

	// Generation change on native restores freshness and recomputes correlations.
	fresh := at.Add(17 * time.Second)
	store.Apply("native", Result{
		Availability: model.OK, Complete: true, ObservedAt: fresh,
		Processes: []model.Process{{ID: "p1", SourceID: "native", IdentityAuthoritative: true, CWD: model.Pointer("/synthetic/proj/sub")}},
	}, fresh, 0)
	if len(store.Snapshot().Correlations) != 1 {
		t.Fatalf("fresh native did not recompute correlation: %v", store.Snapshot().Correlations)
	}

	// Verify Store.mu is NOT held while canonical() blocks: an unrelated source Apply
	// and discontinuityEpoch must complete without waiting on release.
	blockMu.Lock()
	blockOn = "/synthetic/blocking-proj"
	blockMu.Unlock()
	done := make(chan struct{})
	go func() {
		store.Apply("ddev", Result{
			Availability: model.OK, Complete: true, ObservedAt: fresh.Add(time.Second),
			Projects: []model.Project{{ID: "proj2", SourceID: "ddev", Root: "/synthetic/blocking-proj", Locality: "verified-local"}},
		}, fresh.Add(time.Second), 0)
		close(done)
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("blocking canonical was not invoked")
	}
	// If Store.mu were held during canonical(), these would deadlock.
	containersDone := make(chan struct{})
	go func() {
		_ = store.discontinuityEpoch()
		store.Apply("containers", Result{Availability: model.OK, Complete: true, ObservedAt: fresh.Add(2 * time.Second), ObservationScopeID: model.Pointer("scope-2")}, fresh.Add(2*time.Second), 0)
		close(containersDone)
	}()
	select {
	case <-containersDone:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("Store.mu was held while canonical() blocked")
	}
	close(release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("ddev Apply did not complete after releasing canonical")
	}
}

func TestStoreCorrelationCacheOptInAndSourceOwnership(t *testing.T) {
	at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	specs := []SourceSpec{
		{ID: "native", Interval: 5 * time.Second},
		{ID: "ddev", Interval: 30 * time.Second},
		{ID: "tailscale", Interval: 30 * time.Second},
		{ID: "containers", Interval: 30 * time.Second},
	}

	// 1. Without WithCorrelationCache, an injected custom Correlator runs on
	// every publication (never served stale cached rows even when only an
	// unrelated source changes).
	var calls int
	custom := func(s model.Snapshot) []model.Correlation {
		calls++
		return []model.Correlation{{ID: "gen", Outcome: "matched", Method: "custom", Coverage: "test", Explanation: string(rune('0' + s.Generation))}}
	}
	uncached := NewStore(model.Host{ID: "h"}, "live", "inst", specs, at, custom)
	before := calls
	uncached.Apply("containers", Result{Availability: model.OK, Complete: true, ObservedAt: at.Add(time.Second)}, at.Add(time.Second), 0)
	uncached.Apply("containers", Result{Availability: model.OK, Complete: true, ObservedAt: at.Add(2 * time.Second)}, at.Add(2*time.Second), 0)
	if calls != before+2 {
		t.Fatalf("custom correlator without opt-in was cached: calls=%d want=%d", calls, before+2)
	}

	// 2. With WithCorrelationCache, an undeclared source supplying exposures,
	// processes, listeners or projects bypasses the cache so changes are never
	// hidden behind a stale key.
	optCalls := 0
	spy := func(s model.Snapshot) []model.Correlation {
		optCalls++
		rows := make([]model.Correlation, 0, len(s.Exposures))
		for _, e := range s.Exposures {
			rows = append(rows, model.Correlation{ID: e.ID, ExposureID: model.Pointer(e.ID), Outcome: "matched", Method: "spy", Coverage: "test"})
		}
		return rows
	}
	cached := NewStore(model.Host{ID: "h"}, "live", "inst", specs, at, spy, WithCorrelationCache(LiveCorrelationDependencies...))
	// Normal containers update without correlation-domain records hits the cache.
	baseCalls := optCalls
	cached.Apply("containers", Result{Availability: model.OK, Complete: true, ObservedAt: at.Add(time.Second)}, at.Add(time.Second), 0)
	if optCalls != baseCalls {
		t.Fatalf("ordinary containers update did not reuse correlation cache: calls=%d want=%d", optCalls, baseCalls)
	}
	// Containers supplying an exposure violates assumed ownership and bypasses cache.
	cached.Apply("containers", Result{
		Availability: model.OK, Complete: true, ObservedAt: at.Add(2 * time.Second),
		Exposures: []model.Exposure{{ID: "foreign-exp", SourceID: "containers", Supported: true, TargetType: "http-proxy", Target: "8080"}},
	}, at.Add(2*time.Second), 0)
	if optCalls != baseCalls+1 || len(cached.Snapshot().Correlations) != 1 || cached.Snapshot().Correlations[0].ID != "foreign-exp" {
		t.Fatalf("undeclared source exposure did not bypass cache: calls=%d corrs=%+v", optCalls, cached.Snapshot().Correlations)
	}
	// Updating that undeclared source's exposure again still bypasses the cache.
	cached.Apply("containers", Result{
		Availability: model.OK, Complete: true, ObservedAt: at.Add(3 * time.Second),
		Exposures: []model.Exposure{{ID: "foreign-exp-2", SourceID: "containers", Supported: true, TargetType: "http-proxy", Target: "8080"}},
	}, at.Add(3*time.Second), 0)
	if optCalls != baseCalls+2 || len(cached.Snapshot().Correlations) != 1 || cached.Snapshot().Correlations[0].ID != "foreign-exp-2" {
		t.Fatalf("updated undeclared source exposure did not bypass cache: calls=%d corrs=%+v", optCalls, cached.Snapshot().Correlations)
	}
}
