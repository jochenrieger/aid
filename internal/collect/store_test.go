package collect

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/model"
)

func TestContainerObservationScopeRetentionAndEmptyReplacement(t *testing.T) {
	at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	oldScope, newScope := strings.Repeat("a", 64), strings.Repeat("b", 64)
	store := NewStore(model.Host{}, "fixture", "instance", []SourceSpec{{ID: "containers", Interval: 30 * time.Second}, {ID: "native", Interval: 5 * time.Second}}, at, nil)
	if store.Snapshot().Sources[0].ObservationScopeID != nil {
		t.Fatal("initializing source supplied a scope")
	}
	result := Result{Availability: model.OK, Complete: true, ObservedAt: at, ObservationScopeID: model.Pointer(oldScope), Containers: []model.Container{{ID: "authored", EngineID: oldScope}}}
	store.Apply("containers", result, at, 0)
	*result.ObservationScopeID = newScope
	snapshot := store.Snapshot()
	if *snapshot.Sources[0].ObservationScopeID != oldScope || snapshot.Containers[0].EngineID != oldScope || !snapshot.Sources[0].ObservationTime.Equal(at) {
		t.Fatal("scope was not detached and published with records and time")
	}
	*snapshot.Sources[0].ObservationScopeID = newScope
	generation := store.Snapshot().Sources[0].ObservationGeneration
	store.Apply("containers", Result{Availability: model.Unavailable, ObservationScopeID: model.Pointer(newScope)}, at.Add(time.Second), 0)
	snapshot = store.Snapshot()
	if *snapshot.Sources[0].ObservationScopeID != oldScope || snapshot.Sources[0].ObservationGeneration != generation || snapshot.Sources[0].Freshness != model.Stale || len(snapshot.Containers) != 1 || !snapshot.Sources[0].ObservationTime.Equal(at) {
		t.Fatal("whole failure or reader mutation replaced dated scope")
	}
	store.Apply("containers", Result{Availability: model.OK, Complete: true, ObservedAt: at.Add(2 * time.Second), ObservationScopeID: model.Pointer(oldScope)}, at.Add(2*time.Second), 0)
	snapshot = store.Snapshot()
	if len(snapshot.Containers) != 0 || snapshot.Sources[0].RecordCount != 0 || *snapshot.Sources[0].ObservationScopeID != oldScope || snapshot.Sources[0].ObservationGeneration <= generation || !snapshot.Sources[0].Complete {
		t.Fatal("accepted empty inventory lost its scope or retained records")
	}
	generation = snapshot.Sources[0].ObservationGeneration
	store.Apply("containers", Result{Availability: model.Partial, DiscardPrevious: true, ObservedAt: at.Add(3 * time.Second), ObservationScopeID: model.Pointer(newScope)}, at.Add(3*time.Second), 0)
	snapshot = store.Snapshot()
	if len(snapshot.Containers) != 0 || *snapshot.Sources[0].ObservationScopeID != newScope || snapshot.Sources[0].ObservationGeneration <= generation || snapshot.Sources[0].Complete || !snapshot.Sources[0].ObservationTime.Equal(at.Add(3*time.Second)) {
		t.Fatal("empty changed namespace did not publish atomically")
	}
	for _, result := range []Result{{Availability: model.Unavailable, DiscardPrevious: true, ObservationScopeID: model.Pointer(oldScope)}, {Availability: model.OutOfScope, ObservationScopeID: model.Pointer(oldScope)}} {
		generation = store.Snapshot().Sources[0].ObservationGeneration
		store.Apply("containers", result, at.Add(4*time.Second), 0)
		snapshot = store.Snapshot()
		if snapshot.Sources[0].ObservationScopeID != nil || snapshot.Sources[0].ObservationTime != nil || snapshot.Sources[0].ObservationGeneration != generation || len(snapshot.Containers) != 0 {
			t.Fatal("scope invalidation retained obsolete metadata")
		}
	}
	store.Apply("native", Result{Availability: model.OK, Complete: true, ObservationScopeID: model.Pointer(oldScope)}, at.Add(5*time.Second), 0)
	if store.Snapshot().Sources[1].ObservationScopeID != nil {
		t.Fatal("non-container source gained a container scope")
	}
}

func TestDefinitionsStoreDetachedRetentionAndInvalidation(t *testing.T) {
	at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	store := NewStore(model.Host{ID: "synthetic"}, "live", "instance", []SourceSpec{{ID: "launchd-definitions", Interval: 30 * time.Second}}, at, nil)
	calendar := []model.LaunchdCalendar{{Minute: model.Pointer(15)}}
	result := Result{Availability: model.OK, Complete: true, ObservedAt: at, LaunchdDefinitions: []model.LaunchdDefinition{{ID: "authored", SourceID: "launchd-definitions", DefinitionPresent: model.Pointer(true), LaunchdDeclaration: model.LaunchdDeclaration{Label: model.Pointer("original"), StartCalendarInterval: &calendar, KeepAlive: &model.LaunchdKeepAlive{Kind: "conditional", Conditions: []string{"PathState"}}}, ObservedAt: at}}}
	store.Apply("launchd-definitions", result, at, 0)
	*result.LaunchdDefinitions[0].Label = "source mutation"
	*calendar[0].Minute = 30
	copy := store.Snapshot()
	copy.LaunchdDefinitions[0].KeepAlive.Conditions[0] = "reader mutation"
	snapshot := store.Snapshot()
	if *snapshot.LaunchdDefinitions[0].Label != "original" || *(*snapshot.LaunchdDefinitions[0].StartCalendarInterval)[0].Minute != 15 || snapshot.LaunchdDefinitions[0].KeepAlive.Conditions[0] != "PathState" || snapshot.LaunchdDefinitions[0].Issues == nil || snapshot.Sources[0].RecordCount != 1 {
		t.Fatal("definition projection aliases input or reader")
	}
	generation := snapshot.Sources[0].ObservationGeneration
	store.Apply("launchd-definitions", Result{Availability: model.Unavailable}, at.Add(time.Second), 0)
	if snapshot = store.Snapshot(); len(snapshot.LaunchdDefinitions) != 1 || snapshot.Sources[0].Freshness != model.Stale || !snapshot.LaunchdDefinitions[0].ObservedAt.Equal(at) {
		t.Fatal("failure lost dated definitions")
	}
	store.Apply("launchd-definitions", Result{Availability: model.Unavailable, DiscardPrevious: true}, at.Add(2*time.Second), 0)
	if snapshot = store.Snapshot(); len(snapshot.LaunchdDefinitions) != 0 || snapshot.LaunchdDefinitions == nil || snapshot.Sources[0].ObservationTime != nil || snapshot.Sources[0].ObservationGeneration != generation {
		t.Fatal("definition invalidation did not clear retained namespace")
	}
	result.LaunchdDefinitions[0].ID = "new"
	store.Apply("launchd-definitions", result, at.Add(3*time.Second), 0)
	if store.Snapshot().Sources[0].ObservationGeneration <= generation {
		t.Fatal("definition recovery did not advance")
	}
	store.Refresh(at.Add(90*time.Second), false)
	if store.Snapshot().Sources[0].Freshness != model.Stale {
		t.Fatal("definition TTL did not expire")
	}
	store.Apply("launchd-definitions", Result{Availability: model.OutOfScope}, at.Add(91*time.Second), 0)
	if len(store.Snapshot().LaunchdDefinitions) != 0 {
		t.Fatal("out of scope retained definitions")
	}
}

func testStore(at time.Time) *Store {
	return NewStore(model.Host{ID: "synthetic-host"}, "fixture", "instance", []SourceSpec{{ID: "native", Interval: 5 * time.Second, Coverage: "synthetic-current-user"}}, at, nil)
}
func TestFreshnessRetentionAndRecovery(t *testing.T) {
	at := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	s := testStore(at)
	if source := s.Snapshot().Sources[0]; source.Availability != model.Initializing || source.Freshness != model.Unknown || source.LastSuccess != nil {
		t.Fatal(source)
	}
	s.Apply("native", Result{Availability: model.OK, Complete: true}, at, 0)
	if source := s.Snapshot().Sources[0]; source.Freshness != model.Fresh || source.RecordCount != 0 || !source.Complete {
		t.Fatal(source)
	}
	result := Result{Availability: model.OK, Complete: true, Processes: []model.Process{{ID: "before", PID: 1, DisplayLabel: model.Pointer("original")}}}
	s.Apply("native", result, at.Add(time.Second), 0)
	result.Processes[0].ID = "mutated"
	*result.Processes[0].DisplayLabel = "mutated label"
	copy := s.Snapshot()
	copy.Processes[0].ID = "reader mutation"
	if s.Snapshot().Processes[0].ID != "before" || *s.Snapshot().Processes[0].DisplayLabel != "original" {
		t.Fatal("publication aliases source or reader")
	}
	s.Apply("native", Result{Availability: model.Unavailable, Complete: true, Processes: []model.Process{{ID: "bad"}}}, at.Add(2*time.Second), 0)
	failed := s.Snapshot()
	if failed.Processes[0].ID != "before" || failed.Sources[0].Freshness != model.Stale || failed.Sources[0].Complete {
		t.Fatal(failed)
	}
	if !failed.Sources[0].ObservationTime.Equal(at.Add(time.Second)) {
		t.Fatal("failure overwrote observation time")
	}
	s.Apply("native", Result{Availability: model.Partial, Processes: []model.Process{{ID: "partial"}}}, at.Add(3*time.Second), 0)
	if snapshot := s.Snapshot(); snapshot.Processes[0].ID != "partial" || snapshot.Sources[0].Complete || snapshot.Sources[0].Availability != model.Partial || snapshot.Sources[0].Freshness != model.Fresh {
		t.Fatal(snapshot)
	}
	s.Refresh(at.Add(18*time.Second), false)
	if source := s.Snapshot().Sources[0]; source.Availability != model.Partial || source.Freshness != model.Stale {
		t.Fatal("partial TTL did not expire", source)
	}
	s.Apply("native", Result{Availability: model.OK, Complete: true}, at.Add(4*time.Second), 0)
	if snapshot := s.Snapshot(); len(snapshot.Processes) != 0 || snapshot.Sources[0].Freshness != model.Fresh {
		t.Fatal(snapshot)
	}
	s.Refresh(at.Add(19*time.Second), false)
	if s.Snapshot().Sources[0].Freshness != model.Stale {
		t.Fatal("TTL boundary not expired")
	}
	s.Apply("native", Result{Availability: model.OK, Complete: true}, at.Add(20*time.Second), 0)
	s.Refresh(at.Add(10*time.Second), true)
	if s.Snapshot().Sources[0].Freshness != model.Stale {
		t.Fatal("clock discontinuity left data fresh")
	}
}

func TestHistoryObserverReceivesChangedTuplesUnderTheLock(t *testing.T) {
	at := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	specs := []SourceSpec{{ID: "native", Interval: 5 * time.Second, Coverage: "synthetic-current-user"}, {ID: "ddev", Interval: 30 * time.Second}, {ID: "launchd-definitions", Interval: 30 * time.Second}}
	store := NewStore(model.Host{ID: "synthetic-host"}, "fixture", "instance", specs, at, nil)
	var calls [][]HistoryEvent
	observer := func(events []HistoryEvent) {
		if store.mu.TryLock() {
			store.mu.Unlock()
			t.Error("the observer ran outside the Store lock")
		}
		if len(events) == 0 {
			t.Error("the observer was called without an event")
		}
		calls = append(calls, append([]HistoryEvent(nil), events...))
	}
	store.SetHistoryObserver(observer)
	// last checks that the newest call describes the newest publication for
	// exactly the given sources, in Store order.
	last := func(step string, count int, sources ...string) []HistoryEvent {
		t.Helper()
		if len(calls) != count {
			t.Fatalf("%s: %d observer calls, want %d", step, len(calls), count)
		}
		events, snapshot := calls[count-1], store.Snapshot()
		if len(events) != len(sources) {
			t.Fatalf("%s: %d events, want one for each of %v", step, len(events), sources)
		}
		for i, event := range events {
			index := slices.IndexFunc(snapshot.Sources, func(state model.SourceState) bool { return state.ID == sources[i] })
			if index < 0 {
				t.Fatalf("%s: the Store has no source %s", step, sources[i])
			}
			state := snapshot.Sources[index]
			if event.Source != sources[i] || event.State.ID != sources[i] || !event.PublishedAt.Equal(snapshot.GeneratedAt) || event.Epoch != store.discontinuityEpoch() ||
				event.State.Availability != state.Availability || event.State.Freshness != state.Freshness || event.State.Complete != state.Complete ||
				event.State.ObservationGeneration != state.ObservationGeneration || event.State.RecordCount != state.RecordCount || event.State.TTLMillis != state.TTLMillis ||
				(event.State.ObservationTime == nil) != (state.ObservationTime == nil) {
				t.Fatalf("%s: event %d does not carry the published state of %s", step, i, sources[i])
			}
		}
		return events
	}
	// quiet checks that a call published one generation and reached no observer.
	quiet := func(step string, publish func()) {
		t.Helper()
		count, generation := len(calls), store.Snapshot().Generation
		publish()
		if published := store.Snapshot().Generation; published != generation+1 || len(calls) != count {
			t.Fatalf("%s: %d publications and %d observer calls, want one publication and no call", step, published-generation, len(calls)-count)
		}
	}
	events := last("attach", 1, "native", "ddev")
	if !events[0].PublishedAt.Equal(at) || events[0].State.Availability != model.Initializing || events[0].State.Freshness != model.Unknown || events[0].Invalidated || events[0].Epoch != 0 {
		t.Fatal("attaching did not hand over the current publication", events[0])
	}

	result := Result{Availability: model.OK, Complete: true, ObservedAt: at.Add(time.Second), VerifiedBootID: model.Pointer("synthetic-boot"),
		Processes: []model.Process{{ID: "process", SourceID: "native", PID: 1}}, Listeners: []model.Listener{{ID: "listener", SourceID: "native", Port: 4317}}}
	store.Apply("native", result, at.Add(time.Second), 0)
	events = last("accepted result", 2, "native")
	if native := events[0]; native.State.Freshness != model.Fresh || len(native.Records.Processes) != 1 || len(native.Records.Listeners) != 1 ||
		native.Records.VerifiedBootID == nil || *native.Records.VerifiedBootID != "synthetic-boot" || native.Invalidated || !native.State.ObservationTime.Equal(at.Add(time.Second)) {
		t.Fatal("the applied source's own records and state", native)
	}

	store.Apply("unknown", Result{Availability: model.OK}, at.Add(2*time.Second), 0)
	store.Refresh(at.Add(2*time.Second), false)
	last("no publication", 2, "native")

	// A publication reaches the observer for a changed tuple only. A repeated
	// failure changes the attempt and the diagnostics, which no reducer reads.
	store.Apply("ddev", Result{Availability: model.Unavailable}, at.Add(2*time.Second), 0)
	last("first failure", 3, "ddev")
	quiet("repeated failure", func() {
		store.Apply("ddev", Result{Availability: model.Unavailable, Diagnostics: []model.Diagnostic{{Code: "collection-canceled"}}}, at.Add(3*time.Second), 0)
	})
	quiet("a source outside history", func() {
		store.Apply("launchd-definitions", Result{Availability: model.Unavailable}, at.Add(3*time.Second), 0)
	})

	store.Refresh(at.Add(16*time.Second), false)
	if events = last("TTL expiry", 4, "native"); events[0].State.Freshness != model.Stale || events[0].Invalidated || !events[0].PublishedAt.Equal(at.Add(16*time.Second)) {
		t.Fatal("Refresh did not report the Store's freshness", events[0])
	}
	store.Refresh(at.Add(16*time.Second+200*time.Millisecond), false)
	last("Refresh without a change", 4, "native")
	// A Refresh that publishes for a source outside history repeats the tuple
	// of every history source.
	quiet("accepted result outside history", func() {
		store.Apply("launchd-definitions", Result{Availability: model.OK, Complete: true}, at.Add(17*time.Second), 0)
	})
	quiet("TTL expiry outside history", func() { store.Refresh(at.Add(107*time.Second), false) })

	epoch := store.discontinuityEpoch()
	store.Refresh(at.Add(108*time.Second), true)
	if events = last("discontinuity", 5, "native", "ddev"); !events[0].Invalidated || events[1].Invalidated || events[0].Epoch != epoch+1 || events[1].Epoch != epoch+1 {
		t.Fatal("a discontinuity did not reach every source or invalidate the one with a last success", events)
	}

	result.ObservedAt = at.Add(109 * time.Second)
	store.apply("native", result, at.Add(109*time.Second), 0, &epoch)
	if events = last("result from before the discontinuity", 6, "native"); !events[0].Invalidated || events[0].State.Freshness != model.Stale {
		t.Fatal("an attempt from the old epoch cleared the invalidation", events[0])
	}

	for i, failed := range []Result{{Availability: model.Unavailable, Diagnostics: []model.Diagnostic{{Code: "collection-canceled"}}}, {Availability: model.Unavailable, DiscardPrevious: true}, {Availability: model.OutOfScope}} {
		store.Apply("native", failed, at.Add(time.Duration(110+i)*time.Second), 0)
		events = last("a changed availability or namespace", 7+i, "native")
		if i > 0 && (events[0].State.ObservationTime != nil || len(events[0].Records.Processes) != 0 || events[0].Invalidated) {
			t.Fatal("a discarded namespace kept its observation", events[0])
		}
	}
	quiet("repeated out of scope", func() { store.Apply("native", Result{Availability: model.OutOfScope}, at.Add(113*time.Second), 0) })

	// The events belong to the Store: it does not keep them alive afterwards.
	if len(store.events) != 0 || cap(store.events) == 0 || store.events[:1][0].Source != "" {
		t.Fatal("the Store kept the last publication's events")
	}
	store.SetHistoryObserver(nil)
	store.Apply("native", result, at.Add(120*time.Second), 0)
	if len(calls) != 9 {
		t.Fatal("a detached observer was called")
	}
	// Attaching hands over the current publication whole, whatever was
	// reported before.
	store.SetHistoryObserver(observer)
	events = last("attaching again", 10, "native", "ddev")
	if native, ddev := events[0], events[1]; len(native.Records.Processes) != 1 || len(ddev.Records.Projects) != 0 || len(ddev.Records.Processes) != 0 || ddev.State.Availability != model.Unavailable {
		t.Fatal("a source received foreign records", native, ddev)
	}
	quiet("after attaching again", func() { store.Apply("ddev", Result{Availability: model.Unavailable}, at.Add(121*time.Second), 0) })
}

// A publication without a valid time is a reducer input of its own: it moves
// every source behind its barrier. It is reported whole and so is the
// publication after it, whose tuples the reducer has not seen at a valid time.
func TestHistoryObserverReportsAnInvalidPublicationTimeWhole(t *testing.T) {
	at := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	specs := []SourceSpec{{ID: "native", Interval: 5 * time.Second}, {ID: "ddev", Interval: 30 * time.Second}}
	store := NewStore(model.Host{ID: "synthetic-host"}, "fixture", "instance", specs, at, nil)
	calls := []string{}
	store.SetHistoryObserver(func(events []HistoryEvent) {
		sources := []string{}
		for _, event := range events {
			sources = append(sources, event.Source)
		}
		call := strings.Join(sources, " ")
		if !historyValidTime(events[0].PublishedAt) {
			call += " at an invalid time"
		}
		calls = append(calls, call)
	})
	// No source has a last success, so the third publication keeps the zero
	// time of its attempt.
	for _, attempt := range []time.Time{at, at.Add(time.Second), {}, at.Add(2 * time.Second), at.Add(3 * time.Second)} {
		store.Apply("ddev", Result{Availability: model.Unavailable}, attempt, 0)
	}
	if want := []string{"native ddev", "ddev", "native ddev at an invalid time", "native ddev"}; !slices.Equal(calls, want) {
		t.Fatalf("observer calls %q, want %q", calls, want)
	}
}

// The scheduler calls Refresh five times a second. Over ten idle minutes at
// that cadence the observer is called for the accepted observations and the
// first failure of the history sources: never by a Refresh, a repeated
// failure or a source outside history. Before the tuple check every one of
// the 200 publications built five events.
func TestHistoryObserverCallsOverTenIdleMinutes(t *testing.T) {
	const ticks = 3000
	at := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	scope := strings.Repeat("a", 64)
	specs := []SourceSpec{{ID: "native", Interval: 5 * time.Second}, {ID: "tailscale", Interval: 30 * time.Second}, {ID: "ddev", Interval: 30 * time.Second},
		{ID: "containers", Interval: 30 * time.Second}, {ID: "launchd-definitions", Interval: 30 * time.Second}}
	store := NewStore(model.Host{ID: "synthetic-host"}, "live", "instance", specs, at, nil)
	calls, events := 0, map[string]int{}
	store.SetHistoryObserver(func(batch []HistoryEvent) {
		calls++
		for _, event := range batch {
			events[event.Source]++
		}
	})
	applies := uint64(0)
	for tick := range ticks {
		now := at.Add(time.Duration(tick) * 200 * time.Millisecond)
		store.Refresh(now, false)
		accepted := Result{Availability: model.OK, Complete: true, ObservedAt: now}
		if tick%25 == 0 {
			store.Apply("native", accepted, now, 0)
			applies++
		}
		if tick%150 == 0 {
			store.Apply("tailscale", Result{Availability: model.Unavailable}, now, 0)
			store.Apply("ddev", accepted, now, 0)
			store.Apply("containers", Result{Availability: model.OK, Complete: true, ObservedAt: now, ObservationScopeID: &scope}, now, 0)
			store.Apply("launchd-definitions", accepted, now, 0)
			applies += 4
		}
	}
	// Every apply published and no Refresh did: no freshness changed.
	if generation := store.Snapshot().Generation; applies != 200 || generation != 1+applies {
		t.Fatalf("%d applies and generation %d, want 200 applies and one publication each", applies, generation)
	}
	// One call hands over the first publication. Then native reports its 120
	// observations, DDEV and the containers their 20 each and Tailscale its
	// first failure.
	if want := map[string]int{"native": 121, "tailscale": 2, "ddev": 21, "containers": 21}; calls != 162 || !maps.Equal(events, want) {
		t.Fatalf("%d observer calls with events %v, want 162 calls with %v", calls, events, want)
	}
	// With nothing to report the hook's own bookkeeping allocates nothing.
	now := at.Add(ticks * 200 * time.Millisecond)
	store.mu.Lock()
	allocations := testing.AllocsPerRun(100, func() { store.observe(now) })
	store.mu.Unlock()
	if allocations != 0 || calls != 162 {
		t.Fatalf("an unchanged publication cost %v allocations and %d observer calls", allocations, calls-162)
	}
}

// The shared vectors feed every publication to their reducer. A second
// reducer behind the Store's hook, which leaves out repeated tuples, writes
// the same entries in every case.
func TestHistoryObserverSkipKeepsEveryVectorResult(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join("..", "web", "tests", "history-vectors", "*.json"))
	if err != nil || len(paths) == 0 {
		t.Fatal("no vector files", err)
	}
	ids := HistorySourceIDs()
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var file historyVectorFile
		if err := json.Unmarshal(data, &file); err != nil || len(file.Cases) == 0 {
			t.Fatalf("%s: no cases: %v", filepath.Base(path), err)
		}
		for _, vector := range file.Cases {
			t.Run(filepath.Base(path)+"/"+vector.Name, func(t *testing.T) {
				specs := []SourceSpec{}
				for _, id := range ids {
					spec := SourceSpec{ID: id, Interval: 30 * time.Second, Coverage: "synthetic-scope"}
					if config, set := vector.Sources[id]; set {
						if config.IntervalMillis > 0 {
							spec.Interval = time.Duration(config.IntervalMillis) * time.Millisecond
						}
						if config.Coverage != nil {
							spec.Coverage = *config.Coverage
						}
						spec.Version = config.Version
					}
					specs = append(specs, spec)
				}
				adapter := &historyVectorStore{store: NewStore(model.Host{ID: "synthetic-host"}, "fixture", "synthetic-instance", specs, historyStart, nil), reducer: NewHistoryReducer()}
				hooked, discarded := NewHistoryReducer(), 0
				var entries []HistoryEntry
				adapter.store.SetHistoryObserver(func(events []HistoryEvent) {
					for _, event := range events {
						result := hooked.Observe(event)
						entries = append(entries, result.Entries...)
						discarded += result.Discarded
					}
				})
				adapter.published()
				for _, step := range vector.Steps {
					at := historyAt(step.Clock)
					epoch := adapter.refresh(at, step.Uncertain)
					for _, id := range ids {
						if observation, applied := step.Apply[id]; applied {
							adapter.apply(id, observation.result(t, id, at), at, step.Uncertain, epoch)
						}
					}
				}
				got, gotErr := json.Marshal(entries)
				want, wantErr := json.Marshal(adapter.entries)
				if gotErr != nil || wantErr != nil || len(adapter.entries) == 0 || discarded != adapter.discarded || !bytes.Equal(got, want) {
					t.Fatalf("the hook's reducer wrote %d entries, the reducer fed every publication %d\n got: %s\nwant: %s", len(entries), len(adapter.entries), got, want)
				}
				// The reducers end in the same state, apart from the reason kept
				// inside a gap, which no entry carries.
				for _, id := range ids {
					a, b := hooked.sources[id], adapter.reducer.sources[id]
					if a == nil || b == nil || a.status != b.status || a.barrier != b.barrier || a.generation != b.generation || !historySameTime(a.observedAt, b.observedAt) ||
						a.recordsKnown != b.recordsKnown || a.recordsGeneration != b.recordsGeneration || !slices.EqualFunc(a.records, b.records, historyRecord.equal) ||
						a.epoch != b.epoch || a.epochKnown != b.epochKnown || a.ttlMillis != b.ttlMillis {
						t.Fatalf("the reducers of %s ended in different states", id)
					}
				}
			})
		}
	}
}

func TestContainerPublicationDeepCopyAndArrayNormalization(t *testing.T) {
	at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	store := NewStore(model.Host{}, "fixture", "instance", []SourceSpec{{ID: "containers", Interval: 30 * time.Second}}, at, nil)
	if store.Snapshot().Containers == nil {
		t.Fatal("initial container collection is null")
	}
	result := Result{Availability: model.OK, Complete: true, ObservedAt: at, Containers: []model.Container{{ID: "synthetic", Names: []string{"original"}, State: model.Pointer("running"), ReportedHealth: model.Pointer("healthy"), Ports: []model.ContainerPort{{PrivatePort: 80, Protocol: "tcp", PublicPort: model.Pointer(8080), BindAddress: model.Pointer("127.0.0.1")}}}, {ID: "empty"}}}
	store.Apply("containers", result, at, 0)
	result.Containers[0].Names[0] = "writer mutation"
	*result.Containers[0].State = "exited"
	*result.Containers[0].ReportedHealth = "unhealthy"
	*result.Containers[0].Ports[0].PublicPort = 9999
	*result.Containers[0].Ports[0].BindAddress = "::1"
	copy := store.Snapshot()
	if copy.Sources[0].RecordCount != 2 || copy.Containers[1].Names == nil || copy.Containers[1].Ports == nil {
		t.Fatal("container count or nested arrays are invalid")
	}
	copy.Containers[0].Names[0] = "reader mutation"
	*copy.Containers[0].State = "dead"
	*copy.Containers[0].Ports[0].PublicPort = 1
	actual := store.Snapshot().Containers[0]
	if actual.Names[0] != "original" || *actual.State != "running" || *actual.ReportedHealth != "healthy" || *actual.Ports[0].PublicPort != 8080 || *actual.Ports[0].BindAddress != "127.0.0.1" {
		t.Fatal("container publication aliases a writer or reader")
	}
}

func TestDiscardPreviousClearsNamespaceAndKeepsObservationGeneration(t *testing.T) {
	at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	store := NewStore(model.Host{}, "fixture", "instance", []SourceSpec{{ID: "containers", Interval: 30 * time.Second}}, at, nil)
	store.Apply("containers", Result{Availability: model.OK, Complete: true, ObservedAt: at, Containers: []model.Container{{ID: "old"}}}, at, 0)
	generation := store.Snapshot().Sources[0].ObservationGeneration
	store.Apply("containers", Result{Availability: model.Unavailable, DiscardPrevious: true, Diagnostics: []model.Diagnostic{{Code: "engine-http-error"}}}, at.Add(time.Second), time.Millisecond)
	snapshot := store.Snapshot()
	source := snapshot.Sources[0]
	if len(snapshot.Containers) != 0 || source.Availability != model.Unavailable || source.Freshness != model.Unknown || source.RecordCount != 0 || source.LastSuccess != nil || source.ObservationTime != nil || source.ObservationGeneration != generation || source.LastAttempt == nil || source.DurationMillis != 1 {
		t.Fatal("namespace invalidation lost source state or retained old observations")
	}
	store.Apply("containers", Result{Availability: model.Unavailable}, at.Add(2*time.Second), 0)
	if len(store.Snapshot().Containers) != 0 {
		t.Fatal("a subsequent failure resurrected discarded records")
	}
	store.Apply("containers", Result{Availability: model.Partial, DiscardPrevious: true, Containers: []model.Container{{ID: "new"}}}, at.Add(3*time.Second), 0)
	snapshot = store.Snapshot()
	if len(snapshot.Containers) != 1 || snapshot.Containers[0].ID != "new" || snapshot.Sources[0].ObservationGeneration <= generation || snapshot.Sources[0].Freshness != model.Fresh || snapshot.Sources[0].Complete {
		t.Fatal("partial recovery did not publish a new observation after invalidation")
	}
}

func TestObservedAfterAttemptDoesNotPublishNegativeAge(t *testing.T) {
	at := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	store := testStore(at)
	observed := at.Add(50 * time.Millisecond)
	store.Apply("native", Result{Availability: model.OK, Complete: true, ObservedAt: observed}, at, time.Millisecond)
	snapshot := store.Snapshot()
	if snapshot.Sources[0].Freshness != model.Fresh || snapshot.GeneratedAt.Before(observed) {
		t.Fatal("late local observation published as stale")
	}
}

func TestOutOfOrderSourcesDoNotRegressPublicationBeforeAcceptedObservations(t *testing.T) {
	at := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	store := NewStore(model.Host{}, "fixture", "test", []SourceSpec{{ID: "first", Interval: 5 * time.Second}, {ID: "second", Interval: 30 * time.Second}}, at, nil)
	store.Apply("first", Result{Availability: model.OK, Complete: true, ObservedAt: at.Add(50 * time.Millisecond)}, at, time.Millisecond)
	store.Apply("second", Result{Availability: model.OK, Complete: true, ObservedAt: at.Add(10 * time.Millisecond)}, at, time.Millisecond)
	snapshot := store.Snapshot()
	for _, source := range snapshot.Sources {
		if source.Freshness != model.Fresh {
			t.Fatal("another source caused negative-age freshness")
		}
	}
	if snapshot.GeneratedAt.Before(at.Add(50 * time.Millisecond)) {
		t.Fatal("publication regressed before accepted observation")
	}
}

func TestInFlightObservationCannotClearClockInvalidation(t *testing.T) {
	at := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	clock := &testClock{instant: Instant{Wall: at}}
	started := make(chan struct{}, 2)
	release := make(chan struct{}, 2)
	source := testSource{spec: SourceSpec{ID: "native", Interval: 30 * time.Second}, collect: func(ctx context.Context) Result {
		started <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
			return Result{Availability: model.Unavailable}
		}
		return Result{Availability: model.OK, Complete: true, ObservedAt: clock.Now().Wall, Processes: []model.Process{{ID: "synthetic-retained"}}}
	}}
	store := NewStore(model.Host{}, "fixture", "test", []SourceSpec{source.Spec()}, at, nil)
	scheduler := NewScheduler(store, []Source{source}, clock)
	ctx, cancel := context.WithCancel(context.Background())
	defer func() { cancel(); scheduler.wg.Wait() }()
	scheduler.poll(ctx)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("source did not start")
	}
	clock.set(Instant{Wall: at.Add(time.Hour), Monotonic: time.Second})
	scheduler.poll(ctx)
	release <- struct{}{}
	scheduler.wg.Wait()
	if snapshot := store.Snapshot(); snapshot.Sources[0].Freshness != model.Stale || len(snapshot.Processes) != 1 {
		t.Fatal("pre-jump attempt cleared invalidation")
	}
	scheduler.poll(ctx)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("source did not rescan")
	}
	release <- struct{}{}
	scheduler.wg.Wait()
	if store.Snapshot().Sources[0].Freshness != model.Fresh {
		t.Fatal("post-jump rescan failed to recover freshness")
	}
}

func TestConcurrentGenerationsAreAtomic(t *testing.T) {
	at := time.Now().UTC()
	s := testStore(at)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 200 {
				snapshot := s.Snapshot()
				if len(snapshot.Processes) > 0 && snapshot.Sources[0].RecordCount != len(snapshot.Processes) {
					t.Error("torn generation")
				}
			}
		})
	}
	for i := range 100 {
		s.Apply("native", Result{Availability: model.OK, Complete: true, Processes: []model.Process{{ID: fmt.Sprint(i)}}}, at, 0)
	}
	wg.Wait()
}

// Plan 021 retired the explanations catalogue: a snapshot is schema 7 and has
// exactly the members below, with no catalogue among them, before the first
// result and after a publication. A returned copy shares nothing with the next.
func TestSnapshotIsSchemaSevenWithoutACatalogueMember(t *testing.T) {
	at := time.Date(2026, 10, 14, 9, 30, 0, 0, time.UTC)
	store := testStore(at)
	members := []string{"collectorInstance", "containers", "correlations", "exposures", "generatedAt", "generation", "host", "launchdDefinitions",
		"launchdDisabled", "launchdRuntime", "listeners", "mode", "processes", "projects", "schemaVersion", "sources"}
	check := func(step string) {
		t.Helper()
		encoded, err := json.Marshal(store.Snapshot())
		if err != nil {
			t.Fatal(err)
		}
		var decoded map[string]json.RawMessage
		if err = json.Unmarshal(encoded, &decoded); err != nil {
			t.Fatal(err)
		}
		if got := slices.Sorted(maps.Keys(decoded)); !slices.Equal(got, members) || string(decoded["schemaVersion"]) != `"7"` || bytes.Contains(encoded, []byte("atalogue")) {
			t.Fatal(step, "the snapshot is not schema 7 with its sixteen members", got)
		}
	}
	check("before the first result")
	store.Apply("native", Result{Availability: model.OK, Complete: true, ObservedAt: at, Processes: []model.Process{{ID: "synthetic-process", SourceID: "native", PID: 7}}}, at, 0)
	check("after a publication")
	first, second := store.Snapshot(), store.Snapshot()
	if model.SchemaVersion != "7" || &first.Sources[0] == &second.Sources[0] || &first.Processes[0] == &second.Processes[0] {
		t.Fatal("a returned copy is shared with the next one")
	}
}

type testClock struct {
	mu      sync.Mutex
	instant Instant
}

func (c *testClock) Now() Instant  { c.mu.Lock(); defer c.mu.Unlock(); return c.instant }
func (c *testClock) set(i Instant) { c.mu.Lock(); defer c.mu.Unlock(); c.instant = i }

type testSource struct {
	spec    SourceSpec
	collect func(context.Context) Result
}

func (s testSource) Spec() SourceSpec                   { return s.spec }
func (s testSource) Collect(ctx context.Context) Result { return s.collect(ctx) }

func TestSchedulerLimitNoOverlapAndCancellation(t *testing.T) {
	at := time.Now()
	clock := &testClock{instant: Instant{Wall: at}}
	var mu sync.Mutex
	active, peak := 0, 0
	calls := map[string]int{}
	sources := []Source{}
	specs := []SourceSpec{}
	for i := range 5 {
		id := fmt.Sprint(i)
		spec := SourceSpec{ID: id, Interval: 5 * time.Second, Timeout: time.Second, Coverage: "synthetic"}
		specs = append(specs, spec)
		sources = append(sources, testSource{spec: spec, collect: func(ctx context.Context) Result {
			mu.Lock()
			active++
			calls[id]++
			if active > peak {
				peak = active
			}
			mu.Unlock()
			<-ctx.Done()
			mu.Lock()
			active--
			mu.Unlock()
			return Result{Availability: model.Unavailable}
		}})
	}
	specs = append(specs, SourceSpec{ID: "disabled", Disabled: model.Unsupported, Reason: "disabled-unsafe-side-effects"})
	sources = append(sources, testSource{spec: specs[len(specs)-1], collect: func(context.Context) Result { t.Error("disabled source called"); return Result{} }})
	scheduler := NewScheduler(NewStore(model.Host{}, "fixture", "test", specs, at, nil), sources, clock)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- scheduler.Run(ctx) }()
	deadline := time.After(time.Second)
	for {
		if scheduler.Metrics().Active == 3 {
			break
		}
		select {
		case <-deadline:
			t.Fatal("sources did not start")
		default:
			time.Sleep(time.Millisecond)
		}
	}
	clock.set(Instant{Wall: at.Add(20 * time.Second), Monotonic: 20 * time.Second})
	time.Sleep(250 * time.Millisecond)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if peak != 3 || active != 0 {
		t.Fatalf("active=%d peak=%d", active, peak)
	}
	for _, count := range calls {
		if count != 1 {
			t.Fatal("overlapping/repeated busy source", calls)
		}
	}
	if scheduler.Metrics().Active != 0 || scheduler.Metrics().PeakActive != 3 {
		t.Fatal(scheduler.Metrics())
	}
	if scheduler.Run(context.Background()) == nil {
		t.Fatal("scheduler started twice")
	}
}

func TestClockDiscontinuityRescansBeforeInterval(t *testing.T) {
	at := time.Now()
	clock := &testClock{instant: Instant{Wall: at}}
	calls := make(chan struct{}, 8)
	source := testSource{spec: SourceSpec{ID: "native", Interval: 30 * time.Second}, collect: func(context.Context) Result {
		calls <- struct{}{}
		return Result{Availability: model.OK, Complete: true}
	}}
	store := NewStore(model.Host{}, "fixture", "test", []SourceSpec{source.Spec()}, at, nil)
	scheduler := NewScheduler(store, []Source{source}, clock)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- scheduler.Run(ctx) }()
	defer func() { cancel(); <-done }()
	select {
	case <-calls:
	case <-time.After(time.Second):
		t.Fatal("first collection absent")
	}
	// Simulated sleep advances wall time much farther than monotonic time.
	clock.set(Instant{Wall: at.Add(time.Hour), Monotonic: time.Second})
	select {
	case <-calls:
	case <-time.After(time.Second):
		t.Fatal("wake did not rescan")
	}
	clock.set(Instant{Wall: at.Add(-time.Hour), Monotonic: 2 * time.Second})
	select {
	case <-calls:
	case <-time.After(time.Second):
		t.Fatal("backward clock did not rescan")
	}
}

// A source that turns out of scope at run time describes another machine's
// engine: its records are dropped, unlike an unavailable source's.
func TestOutOfScopeResultClearsRecords(t *testing.T) {
	at := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	s := NewStore(model.Host{ID: "fixture-host"}, "live", "instance", []SourceSpec{{ID: "native", Interval: 5 * time.Second}, {ID: "ddev", Interval: 30 * time.Second}}, at, nil)
	projects := Result{Availability: model.OK, Complete: true, Projects: []model.Project{{ID: "one"}, {ID: "two"}}}
	s.Apply("ddev", projects, at, 0)
	s.Apply("native", Result{Availability: model.OK, Complete: true, Processes: []model.Process{{ID: "kept"}}}, at, 0)
	s.Apply("ddev", Result{Availability: model.Unavailable}, at.Add(time.Second), 0)
	if snapshot := s.Snapshot(); len(snapshot.Projects) != 2 || snapshot.Sources[1].Freshness != model.Stale || snapshot.Sources[1].RecordCount != 2 {
		t.Fatal("unavailable did not retain stale records", snapshot.Sources[1])
	}
	s.Apply("ddev", Result{Availability: model.OutOfScope, Diagnostics: []model.Diagnostic{{Code: "engine-listener-unrecognised"}}}, at.Add(2*time.Second), 0)
	snapshot := s.Snapshot()
	source := snapshot.Sources[1]
	if len(snapshot.Projects) != 0 || source.Availability != model.OutOfScope || source.RecordCount != 0 || source.LastSuccess != nil || source.ObservationTime != nil || source.Freshness != model.Unknown || source.Complete || source.Diagnostics[0].Code != "engine-listener-unrecognised" {
		t.Fatal(snapshot.Projects, source)
	}
	if len(snapshot.Processes) != 1 || snapshot.Sources[0].Freshness != model.Fresh {
		t.Fatal("another source was affected")
	}
	// A later unavailable result has nothing to retain; a good one recovers.
	s.Apply("ddev", Result{Availability: model.Unavailable}, at.Add(3*time.Second), 0)
	if snapshot = s.Snapshot(); len(snapshot.Projects) != 0 {
		t.Fatal("cleared records returned")
	}
	s.Apply("ddev", projects, at.Add(4*time.Second), 0)
	if snapshot = s.Snapshot(); len(snapshot.Projects) != 2 || snapshot.Sources[1].Freshness != model.Fresh {
		t.Fatal(snapshot.Sources[1])
	}
}

func TestCanceledCollectionPreservesScopeInvalidation(t *testing.T) {
	for _, mode := range []string{"canceled", "deadline"} {
		for _, outcome := range []struct {
			name         string
			availability model.Availability
			discard      bool
			clear        bool
		}{
			{"changed-with-late-records", model.OK, true, true},
			{"changed-with-failed-read", model.Unavailable, true, true},
			{"out-of-scope", model.OutOfScope, false, true},
			{"same-scope", model.OK, false, false},
		} {
			t.Run(mode+"/"+outcome.name, func(t *testing.T) {
				at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
				clock := &testClock{instant: Instant{Wall: at}}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				calls := 0
				source := testSource{spec: SourceSpec{ID: "containers", Interval: 30 * time.Second, Timeout: 100 * time.Millisecond}, collect: func(operation context.Context) Result {
					calls++
					if calls == 1 {
						if mode == "canceled" {
							cancel()
						} else {
							<-operation.Done()
						}
						return Result{Availability: outcome.availability, Complete: true, DiscardPrevious: outcome.discard, ObservationScopeID: model.Pointer(strings.Repeat("b", 64)), Containers: []model.Container{{ID: "rejected-late-record"}}}
					}
					if calls == 2 {
						// The source already advanced its namespace fingerprints.
						return Result{Availability: model.Unavailable}
					}
					return Result{Availability: model.OK, Complete: true, ObservedAt: clock.Now().Wall, ObservationScopeID: model.Pointer(strings.Repeat("b", 64)), Containers: []model.Container{{ID: "new-namespace"}}}
				}}
				store := NewStore(model.Host{}, "fixture", "test", []SourceSpec{source.Spec()}, at, nil)
				store.Apply("containers", Result{Availability: model.OK, Complete: true, ObservationScopeID: model.Pointer(strings.Repeat("a", 64)), Containers: []model.Container{{ID: "old-namespace"}}}, at, 0)
				generation := store.Snapshot().Sources[0].ObservationGeneration
				scheduler := NewScheduler(store, []Source{source}, clock)
				for attempt := 0; attempt < 2; attempt++ {
					if attempt == 1 {
						clock.set(Instant{Wall: at.Add(30 * time.Second), Monotonic: 30 * time.Second})
						ctx = context.Background()
					}
					scheduler.poll(ctx)
					scheduler.wg.Wait()
					snapshot := store.Snapshot()
					state := snapshot.Sources[0]
					if state.Availability != model.Unavailable || state.Complete || state.ObservationGeneration != generation {
						t.Fatal("failed collection changed accepted observation state")
					}
					if outcome.clear {
						if len(snapshot.Containers) != 0 || state.RecordCount != 0 || state.ObservationScopeID != nil || state.ObservationTime != nil || state.LastSuccess != nil || state.Freshness != model.Unknown {
							t.Fatal("known scope invalidation was lost")
						}
					} else if len(snapshot.Containers) != 1 || snapshot.Containers[0].ID != "old-namespace" || state.ObservationScopeID == nil || *state.ObservationScopeID != strings.Repeat("a", 64) || state.Freshness != model.Stale {
						t.Fatal("ordinary failure did not retain dated evidence")
					}
				}
				clock.set(Instant{Wall: at.Add(time.Minute), Monotonic: time.Minute})
				scheduler.poll(context.Background())
				scheduler.wg.Wait()
				snapshot := store.Snapshot()
				if len(snapshot.Containers) != 1 || snapshot.Containers[0].ID != "new-namespace" || snapshot.Sources[0].ObservationScopeID == nil || *snapshot.Sources[0].ObservationScopeID != strings.Repeat("b", 64) || snapshot.Sources[0].Freshness != model.Fresh || snapshot.Sources[0].ObservationGeneration <= generation {
					t.Fatal("fresh inventory did not recover with a newer observation")
				}
			})
		}
	}
}

func TestLaunchdSelectionDetachedEligibilityAndRetention(t *testing.T) {
	at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	scope := strings.Repeat("a", 64)
	store := NewStore(model.Host{ID: "synthetic"}, "live", "instance", []SourceSpec{{ID: "launchd-definitions", Interval: 30 * time.Second}, {ID: "launchd-runtime", Interval: 30 * time.Second}, {ID: "launchd-disabled", Interval: 30 * time.Second}}, at, nil)
	row := model.LaunchdDefinition{ID: strings.Repeat("b", 64), SourceID: "launchd-definitions", DefinitionPresent: model.Pointer(true), ParseStatus: "parsed", FileName: model.Pointer("known.plist"), LaunchdDeclaration: model.LaunchdDeclaration{Label: model.Pointer("known"), Issues: []string{"definition-calendar-invalid"}}, ObservedAt: at}
	binary := row
	binary.ID = strings.Repeat("c", 64)
	binary.ParseStatus = "unparsed"
	old := row
	old.ID = strings.Repeat("d", 64)
	old.ObservedAt = at.Add(-time.Second)
	store.Apply("launchd-definitions", Result{Availability: model.Partial, ObservedAt: at, ObservationScopeID: &scope, LaunchdDefinitions: []model.LaunchdDefinition{row, binary, old}}, at, 0)
	selected := store.LaunchdSelection(context.Background(), func() time.Time { return at }, "")
	if len(selected.Candidates) != 1 || selected.Candidates[0].Label != "known" || selected.State.ObservationScopeID == nil || selected.State.ObservationGeneration == 0 {
		t.Fatal("valid current label lost or failed/dated candidate selected")
	}
	*selected.State.ObservationScopeID = "mutated"
	selected.Candidates[0].Label = "mutated"
	again := store.LaunchdSelection(context.Background(), func() time.Time { return at }, "")
	if *again.State.ObservationScopeID != scope || again.Candidates[0].Label != "known" {
		t.Fatal("selection aliases Store")
	}
	store.Apply("launchd-definitions", Result{Availability: model.Unavailable}, at.Add(time.Second), 0)
	retained := store.LaunchdSelection(context.Background(), func() time.Time { return at.Add(time.Second) }, "")
	if retained.State.ObservationScopeID == nil || len(retained.Candidates) != 0 || retained.Invalidated {
		t.Fatal("same-scope failure discarded retained scope or supplied current labels")
	}
	store.Apply("launchd-definitions", Result{Availability: model.Unavailable, DiscardPrevious: true}, at.Add(2*time.Second), 0)
	cleared := store.LaunchdSelection(context.Background(), func() time.Time { return at.Add(2 * time.Second) }, "")
	if !cleared.Invalidated || cleared.State.ObservationScopeID != nil || cleared.State.ObservationGeneration != again.State.ObservationGeneration {
		t.Fatal("discard did not distinguish known invalidation")
	}
}
func TestLaunchdDefinitionRefreshReleaseAllTerminalPaths(t *testing.T) {
	for _, mode := range []string{"success", "failure", "cancellation", "invalidation", "clock-discontinuity", "rejected-epoch"} {
		t.Run(mode, func(t *testing.T) {
			at := time.Now().UTC()
			store := NewStore(model.Host{ID: "synthetic"}, "live", "instance", []SourceSpec{{ID: "launchd-definitions", Interval: 30 * time.Second}}, at, nil)
			scope := strings.Repeat("a", 64)
			base := Result{Availability: model.OK, Complete: true, ObservedAt: at, ObservationScopeID: &scope}
			store.Apply("launchd-definitions", base, at, 0)
			epoch := store.discontinuityEpoch()
			store.BeginDefinitionRefresh()
			result := make(chan DefinitionSelection, 1)
			started := make(chan struct{})
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			go func() { close(started); result <- store.LaunchdSelection(ctx, func() time.Time { return at }, "") }()
			<-started
			switch mode {
			case "success":
				store.Apply("launchd-definitions", base, at, 0)
			case "failure", "cancellation":
				store.Apply("launchd-definitions", Result{Availability: model.Unavailable}, at, 0)
			case "invalidation":
				store.Apply("launchd-definitions", Result{Availability: model.Unavailable, DiscardPrevious: true}, at, 0)
			case "clock-discontinuity":
				store.Refresh(at, true)
			case "rejected-epoch":
				store.Refresh(at, true)
				store.BeginDefinitionRefresh()
				store.apply("launchd-definitions", base, at, 0, &epoch)
			}
			select {
			case selected := <-result:
				if mode == "rejected-epoch" && selected.State.Freshness == model.Fresh {
					t.Fatal("old epoch supplied fresh labels")
				}
			case <-ctx.Done():
				t.Fatal("terminal publication stranded selection wait")
			}
			store.BeginDefinitionRefresh()
			canceled, stop := context.WithCancel(context.Background())
			stop()
			if selected := store.LaunchdSelection(canceled, func() time.Time { return at }, ""); selected.State.ObservationScopeID != nil {
				t.Fatal("canceled wait accepted selection")
			}
			store.Apply("launchd-definitions", base, at, 0)
			if selected := store.LaunchdSelection(context.Background(), func() time.Time { return at }, ""); selected.State.ObservationScopeID == nil {
				t.Fatal("canceled waiter stranded future selection")
			}
		})
	}
}
func TestLaunchdRuntimeStoreScopesArraysDeepCopyAndIndependentFailures(t *testing.T) {
	at := time.Now().UTC()
	scope := strings.Repeat("a", 64)
	selection := strings.Repeat("b", 64)
	store := NewStore(model.Host{ID: "synthetic"}, "live", "instance", []SourceSpec{{ID: "launchd-runtime", Interval: 30 * time.Second}, {ID: "launchd-disabled", Interval: 30 * time.Second}}, at, nil)
	runtime := Result{Availability: model.OK, Complete: true, ObservedAt: at, ObservationScopeID: &scope, LaunchdRuntime: []model.LaunchdRuntime{{ID: strings.Repeat("c", 64), SourceID: "launchd-runtime", Label: "known", UID: 501, Context: "caller", ScopeID: scope, SelectionScopeID: selection, SelectionGeneration: 2, ObservedAt: at, Listed: model.Pointer(true), PID: model.Pointer(7), LastExit: model.Pointer(int32(-9))}}}
	disabled := Result{Availability: model.Partial, ObservedAt: at, ObservationScopeID: &scope, LaunchdDisabled: []model.LaunchdDisabled{{ID: strings.Repeat("d", 64), SourceID: "launchd-disabled", Label: "known", UID: 501, Context: "gui", ScopeID: scope, SelectionScopeID: selection, SelectionGeneration: 2, ObservedAt: at, OverrideState: "unknown"}}}
	store.Apply("launchd-runtime", runtime, at, 0)
	store.Apply("launchd-disabled", disabled, at, 0)
	*runtime.LaunchdRuntime[0].PID = 99
	*runtime.ObservationScopeID = "changed"
	snap := store.Snapshot()
	*snap.LaunchdRuntime[0].Listed = false
	snap.LaunchdDisabled[0].OverrideState = "disabled"
	snap = store.Snapshot()
	if *snap.LaunchdRuntime[0].PID != 7 || !*snap.LaunchdRuntime[0].Listed || snap.LaunchdDisabled[0].OverrideState != "unknown" || snap.Sources[0].RecordCount != 1 || snap.Sources[1].RecordCount != 1 || *snap.Sources[0].ObservationScopeID == "changed" {
		t.Fatal("typed facts or metadata alias publication")
	}
	generation := snap.Sources[0].ObservationGeneration
	store.Apply("launchd-runtime", Result{Availability: model.Unavailable}, at.Add(time.Second), 0)
	snap = store.Snapshot()
	if len(snap.LaunchdRuntime) != 1 || snap.Sources[0].Freshness != model.Stale || snap.Sources[1].Freshness != model.Fresh {
		t.Fatal("independent runtime failure changed override evidence")
	}
	store.Apply("launchd-runtime", Result{Availability: model.Unavailable, DiscardPrevious: true}, at.Add(2*time.Second), 0)
	snap = store.Snapshot()
	if snap.LaunchdRuntime == nil || len(snap.LaunchdRuntime) != 0 || snap.Sources[0].ObservationScopeID != nil || snap.Sources[0].ObservationGeneration != generation || len(snap.LaunchdDisabled) != 1 {
		t.Fatal("discard lost arrays/generation/independence")
	}
}

func TestLaunchdSelectionClockReadAfterRefreshPublication(t *testing.T) {
	at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	scope := strings.Repeat("a", 64)
	store := NewStore(model.Host{ID: "synthetic"}, "live", "instance", []SourceSpec{{ID: "launchd-definitions", Interval: 30 * time.Second}}, at, nil)
	store.BeginDefinitionRefresh()
	clock := at
	done := make(chan DefinitionSelection, 1)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	go func() { done <- store.LaunchdSelection(ctx, func() time.Time { return clock }, "") }()
	clock = at.Add(time.Millisecond)
	row := model.LaunchdDefinition{ID: strings.Repeat("b", 64), SourceID: "launchd-definitions", DefinitionPresent: model.Pointer(true), ParseStatus: "parsed", LaunchdDeclaration: model.LaunchdDeclaration{Label: model.Pointer("known")}, ObservedAt: clock}
	store.Apply("launchd-definitions", Result{Availability: model.OK, Complete: true, ObservedAt: clock, ObservationScopeID: &scope, LaunchdDefinitions: []model.LaunchdDefinition{row}}, clock, 0)
	select {
	case result := <-done:
		if len(result.Candidates) != 1 || result.State.Freshness != model.Fresh {
			t.Fatal("pre-wait clock hid newly published labels")
		}
	case <-ctx.Done():
		t.Fatal("publication did not release selection")
	}
	if result := store.LaunchdSelection(context.Background(), func() time.Time { return at }, ""); result.State.Freshness != model.Stale || len(result.Candidates) != 0 {
		t.Fatal("negative age was relaxed")
	}
}

func TestStoreSnapshotJSONMatchesDirectMarshal(t *testing.T) {
	at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	id := model.NewIdentity("synthetic-host", [32]byte{3})
	host := model.Host{ID: "synthetic-host", OS: "darwin", Architecture: "arm64", CollectorVersion: model.CollectorVersion, BootID: model.Pointer("boot-1")}
	sources, err := FixtureSources("healthy", host, id, at)
	if err != nil {
		t.Fatal(err)
	}
	specs := make([]SourceSpec, 0, len(sources))
	for _, src := range sources {
		specs = append(specs, src.Spec())
	}
	store := NewStore(host, "fixture", "instance-1", specs, at, FixtureCorrelator(id))
	BindFixtureSelection(sources, store)

	assertJSONEqual := func(stage string) {
		t.Helper()
		cached, err := store.SnapshotJSON()
		if err != nil {
			t.Fatalf("%s: cached JSON error: %v", stage, err)
		}
		direct, err := json.Marshal(store.Snapshot())
		if err != nil {
			t.Fatalf("%s: marshal failed: %v", stage, err)
		}
		if !bytes.Equal(cached, direct) {
			t.Fatalf("%s: cached JSON differs from direct marshal\ncached: %s\ndirect: %s", stage, cached, direct)
		}
	}

	assertJSONEqual("initial")
	for _, src := range sources {
		store.Apply(src.Spec().ID, src.Collect(context.Background()), at, 5*time.Millisecond)
		assertJSONEqual("after-apply-" + src.Spec().ID)
	}
	store.Refresh(at.Add(20*time.Second), false)
	assertJSONEqual("after-freshness-expiry")
	store.Refresh(at.Add(21*time.Second), true)
	assertJSONEqual("after-discontinuity")
}

func TestStoreSnapshotJSONRespectsMaxSnapshotBytes(t *testing.T) {
	at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	specs := []SourceSpec{{ID: "native", Interval: 5 * time.Second}}
	probe := NewStore(model.Host{ID: "synthetic-host"}, "fixture", "instance-1", specs, at, nil)
	probe.Apply("native", Result{Availability: model.OK, Complete: true, Processes: []model.Process{{ID: "p1", DisplayLabel: model.Pointer("payload")}}}, at, 0)
	direct, err := json.Marshal(probe.Snapshot())
	if err != nil {
		t.Fatal(err)
	}

	atLimit := NewStore(model.Host{ID: "synthetic-host"}, "fixture", "instance-1", specs, at, nil, WithMaxSnapshotBytes(len(direct)+1))
	atLimit.Apply("native", Result{Availability: model.OK, Complete: true, Processes: []model.Process{{ID: "p1", DisplayLabel: model.Pointer("payload")}}}, at, 0)
	if got, err := atLimit.SnapshotJSON(); err != nil || !bytes.Equal(got, direct) {
		t.Fatalf("at exact limit: expected bytes match, got len=%d err=%v", len(got), err)
	}

	overLimit := NewStore(model.Host{ID: "synthetic-host"}, "fixture", "instance-1", specs, at, nil, WithMaxSnapshotBytes(len(direct)))
	overLimit.Apply("native", Result{Availability: model.OK, Complete: true, Processes: []model.Process{{ID: "p1", DisplayLabel: model.Pointer("payload")}}}, at, 0)
	if got, err := overLimit.SnapshotJSON(); err != ErrSnapshotTooLarge || got != nil {
		t.Fatalf("above limit: expected ErrSnapshotTooLarge and nil slice, got len=%d err=%v", len(got), err)
	}
	if retained := overLimit.current.Load().json; retained != nil {
		t.Fatalf("above limit: Store retained %d oversized JSON bytes", len(retained))
	}
}

func TestRefreshRebasesWhenNewerObservationCommitsDuringCorrelation(t *testing.T) {
	at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	blockOnStaleNative := false
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	correlate := func(s model.Snapshot) []model.Correlation {
		var nativeFresh model.Freshness
		for _, src := range s.Sources {
			if src.ID == "native" {
				nativeFresh = src.Freshness
			}
		}
		mu.Lock()
		shouldBlock := blockOnStaleNative && nativeFresh == model.Stale
		if shouldBlock {
			blockOnStaleNative = false
		}
		mu.Unlock()
		if shouldBlock {
			entered <- struct{}{}
			<-release
		}
		return nil
	}
	specs := []SourceSpec{
		{ID: "native", Interval: 5 * time.Second},
		{ID: "ddev", Interval: 5 * time.Second},
	}
	store := NewStore(model.Host{ID: "synthetic-host"}, "live", "inst", specs, at, correlate)
	store.Apply("native", Result{Availability: model.OK, Complete: true, ObservedAt: at}, at, 0)
	store.Apply("ddev", Result{Availability: model.OK, Complete: true, ObservedAt: at.Add(10 * time.Second)}, at.Add(10*time.Second), 0)

	var historyMu sync.Mutex
	var transitions []HistoryEvent
	store.SetHistoryObserver(func(events []HistoryEvent) {
		historyMu.Lock()
		defer historyMu.Unlock()
		transitions = append(transitions, events...)
	})
	historyMu.Lock()
	transitions = nil
	historyMu.Unlock()

	// Start Refresh(at+16s) which sees native stale and unlocks during correlation.
	mu.Lock()
	blockOnStaleNative = true
	mu.Unlock()
	done := make(chan struct{})
	go func() {
		store.Refresh(at.Add(16*time.Second), false)
		close(done)
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("Refresh did not enter correlator")
	}

	// Commit a newer native observation at at+17s while Refresh(at+16s) is unlocked.
	newer := at.Add(17 * time.Second)
	store.Apply("native", Result{Availability: model.OK, Complete: true, ObservedAt: newer}, newer, 0)
	genAfterApply := store.Snapshot().Generation
	close(release)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Refresh did not finish")
	}

	snap := store.Snapshot()
	if snap.GeneratedAt.Before(newer) {
		t.Fatalf("Refresh moved GeneratedAt backward: got %v, want >= %v", snap.GeneratedAt, newer)
	}
	if snap.Generation != genAfterApply {
		t.Fatalf("Refresh published an unnecessary generation after rebase: got %d, want %d", snap.Generation, genAfterApply)
	}
	for _, src := range snap.Sources {
		if src.ID == "native" && src.Freshness != model.Fresh {
			t.Fatalf("newer native observation was falsely marked %s", src.Freshness)
		}
	}
	historyMu.Lock()
	defer historyMu.Unlock()
	for _, ev := range transitions {
		if ev.Source == "native" && ev.State.Freshness != model.Fresh {
			t.Fatalf("false stale history transition emitted for native: %+v", ev)
		}
	}
}
