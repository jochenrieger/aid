package collect

import (
	"context"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/model"
)

func TestFixtureRefreshPastEveryTTL(t *testing.T) {
	at := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	for _, preset := range []string{"healthy", "empty", "hostile", "partial", "stale"} {
		t.Run(preset, func(t *testing.T) {
			clock := &testClock{instant: Instant{Wall: at}}
			identity := model.NewIdentity("fixture-host", [32]byte{1})
			host := model.Host{ID: "fixture-host"}
			sources, err := FixtureSources(preset, host, identity, at, clock)
			if err != nil {
				t.Fatal(err)
			}
			specs := []SourceSpec{}
			for _, source := range sources {
				specs = append(specs, source.Spec())
			}
			store := NewStore(host, "fixture", "test", specs, at, FixtureCorrelator(identity))
			BindFixtureSelection(sources, store)
			for _, elapsed := range []time.Duration{0, 16 * time.Second, 91 * time.Second, 181 * time.Second} {
				now := at.Add(elapsed)
				clock.set(Instant{Wall: now, Monotonic: elapsed})
				observed := now
				if preset == "stale" {
					observed = now.Add(-2 * time.Minute)
				}
				for _, source := range sources {
					result := source.Collect(context.Background())
					if !result.ObservedAt.Equal(observed) {
						t.Fatal("result time did not refresh")
					}
					store.Apply(source.Spec().ID, result, now, 0)
				}
				snapshot := store.Snapshot()
				wanted := model.Fresh
				if preset == "stale" {
					wanted = model.Stale
				}
				for _, source := range snapshot.Sources {
					if source.Freshness != wanted || !source.ObservationTime.Equal(observed) {
						t.Fatalf("%s after %s: %s", source.ID, elapsed, source.Freshness)
					}
					if source.ID == "containers" {
						if source.ObservationScopeID == nil || *source.ObservationScopeID != identity.ID("container-engine", "synthetic-engine") {
							t.Fatal("accepted fixture lost container scope, including empty inventory")
						}
					} else if source.ID == "launchd-definitions" || source.ID == "launchd-runtime" || source.ID == "launchd-disabled" {
						if source.ObservationScopeID == nil {
							t.Fatal("LaunchAgents fixture scope absent")
						}
					} else if source.ObservationScopeID != nil {
						t.Fatal("non-container fixture supplied scope")
					}
				}
				for _, row := range snapshot.Processes {
					if !row.ObservedAt.Equal(observed) {
						t.Fatal("process observation did not refresh")
					}
				}
				for _, row := range snapshot.Listeners {
					if !row.ObservedAt.Equal(observed) {
						t.Fatal("listener observation did not refresh")
					}
				}
				for _, row := range snapshot.Projects {
					if !row.ObservedAt.Equal(observed) {
						t.Fatal("project observation did not refresh")
					}
				}
				for _, row := range snapshot.Exposures {
					if !row.ObservedAt.Equal(observed) {
						t.Fatal("exposure observation did not refresh")
					}
				}
				for _, row := range snapshot.LaunchdDefinitions {
					if !row.ObservedAt.Equal(observed) {
						t.Fatal("definition observation did not refresh")
					}
				}
				if preset == "healthy" || preset == "hostile" {
					if len(snapshot.Correlations) != 1 || snapshot.Correlations[0].Outcome != "matched" {
						t.Fatal("healthy correlation decayed")
					}
				}
				if preset == "partial" || preset == "stale" {
					if len(snapshot.Correlations) != 1 || snapshot.Correlations[0].Outcome != "indeterminate" {
						t.Fatal("incomplete/stale coverage matched")
					}
				}
				if preset == "empty" && (len(snapshot.Processes) != 0 || len(snapshot.Listeners) != 0 || len(snapshot.Projects) != 0 || len(snapshot.Exposures) != 0 || len(snapshot.LaunchdDefinitions) != 0) {
					t.Fatal("empty fixture has observations")
				}
			}
		})
	}
}

func TestUnavailableFixtureRetainsLastGoodObservationTimes(t *testing.T) {
	at := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	clock := &testClock{instant: Instant{Wall: at}}
	identity := model.NewIdentity("fixture-host", [32]byte{1})
	host := model.Host{ID: "fixture-host"}
	healthy, _ := FixtureSources("healthy", host, identity, at, clock)
	failed, _ := FixtureSources("unavailable", host, identity, at, clock)
	specs := []SourceSpec{}
	for _, source := range healthy {
		specs = append(specs, source.Spec())
	}
	store := NewStore(host, "fixture", "test", specs, at, FixtureCorrelator(identity))
	BindFixtureSelection(healthy, store)
	BindFixtureSelection(failed, store)
	for _, source := range healthy {
		store.Apply(source.Spec().ID, source.Collect(context.Background()), at, 0)
	}
	clock.set(Instant{Wall: at.Add(181 * time.Second), Monotonic: 181 * time.Second})
	for _, source := range failed {
		store.Apply(source.Spec().ID, source.Collect(context.Background()), clock.Now().Wall, 0)
	}
	snapshot := store.Snapshot()
	for _, source := range snapshot.Sources {
		if source.Availability != model.Unavailable || source.Freshness != model.Stale || !source.ObservationTime.Equal(at) {
			t.Fatal("unavailable replaced last-good data")
		}
	}
	if len(snapshot.Listeners) != 1 || !snapshot.Listeners[0].ObservedAt.Equal(at) || snapshot.Correlations[0].Outcome != "indeterminate" {
		t.Fatal("retained fixture evidence changed")
	}
}
