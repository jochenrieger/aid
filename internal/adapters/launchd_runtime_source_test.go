package adapters

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/platform"
)

type authoredRuntimeInspector struct {
	uid          int64
	availability model.Availability
	verify       func(context.Context) platform.LaunchdUID
	calls        int
	read         func(context.Context, platform.LaunchdRead, int64) platform.LaunchdRuntimeInspection
}

func (i *authoredRuntimeInspector) VerifiedUID(ctx context.Context) platform.LaunchdUID {
	if i.verify != nil {
		return i.verify(ctx)
	}
	a := i.availability
	if a == "" {
		a = model.OK
	}
	return platform.LaunchdUID{UID: i.uid, Availability: a}
}
func (i *authoredRuntimeInspector) Read(ctx context.Context, kind platform.LaunchdRead, uid int64) platform.LaunchdRuntimeInspection {
	i.calls++
	return i.read(ctx, kind, uid)
}
func selectedDefinitions(at time.Time, generation uint64, labels ...string) collect.DefinitionSelection {
	out := collect.DefinitionSelection{State: model.SourceState{ID: "launchd-definitions", Availability: model.OK, Freshness: model.Fresh, Complete: true, ObservationScopeID: model.Pointer(strings.Repeat("a", 64)), ObservationGeneration: generation, ObservationTime: model.Pointer(at)}}
	for n, label := range labels {
		out.Candidates = append(out.Candidates, collect.DefinitionCandidate{ID: fmt.Sprintf("%064x", n+1), Label: label})
	}
	return out
}
func runtimeTestConfig(sel *collect.DefinitionSelection, inspector *authoredRuntimeInspector, at *time.Time) LaunchdRuntimeConfig {
	return LaunchdRuntimeConfig{Inspector: inspector, Identity: model.NewIdentity("synthetic", [32]byte{1}), CollectorInstance: "synthetic-instance", Selection: func(context.Context, string) collect.DefinitionSelection { return *sel }, Now: func() time.Time { return *at }}
}
func runtimeRead(answer string) func(context.Context, platform.LaunchdRead, int64) platform.LaunchdRuntimeInspection {
	return func(_ context.Context, _ platform.LaunchdRead, uid int64) platform.LaunchdRuntimeInspection {
		return platform.LaunchdRuntimeInspection{UID: uid, Availability: model.OK, Answer: authoredLaunchdAnswer(answer)}
	}
}
func TestRuntimeSourceSeparateContextsSelectedFactsAndDetachedValues(t *testing.T) {
	at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	sel := selectedDefinitions(at, 10, "synthetic.running", "synthetic.idle", "synthetic.absent", "synthetic.running")
	inspector := &authoredRuntimeInspector{uid: 501, read: func(_ context.Context, kind platform.LaunchdRead, uid int64) platform.LaunchdRuntimeInspection {
		answer := "PID\tStatus\tLabel\n45\t0\tsynthetic.running\n-\t-15\tsynthetic.idle\n999\t0\tunselected.private\n"
		if kind == platform.LaunchdDisabled {
			answer = "disabled services = {\n\"synthetic.running\" => disabled\n\"synthetic.idle\" => enabled\n\"unselected.private\" => disabled\n}\n"
		}
		return platform.LaunchdRuntimeInspection{UID: uid, Availability: model.OK, Answer: authoredLaunchdAnswer(answer)}
	}}
	config := runtimeTestConfig(&sel, inspector, &at)
	runtime := LaunchdRuntimeSource(config)
	disabled := LaunchdDisabledSource(config)
	got := runtime.Collect(context.Background())
	dis := disabled.Collect(context.Background())
	if got.Availability != model.OK || !got.Complete || len(got.LaunchdRuntime) != 3 || dis.Availability != model.OK || len(dis.LaunchdDisabled) != 3 {
		t.Fatal("complete selected facts not projected")
	}
	for _, r := range got.LaunchdRuntime {
		if r.Context != "caller" || r.ScopeID != *got.ObservationScopeID || r.SelectionGeneration != 10 || r.SelectionScopeID != *sel.State.ObservationScopeID || r.UID != 501 {
			t.Fatal("runtime scope or association incorrect")
		}
		if r.Label == "synthetic.absent" && (r.Listed == nil || *r.Listed || r.PID != nil || r.LastExit != nil) {
			t.Fatal("complete absence tuple incorrect")
		}
		if r.Label == "synthetic.idle" && (r.PID != nil || r.LastExit == nil || *r.LastExit != -15 || r.Listed == nil || !*r.Listed) {
			t.Fatal("nonrunning listed fact lost")
		}
	}
	if *got.ObservationScopeID == *dis.ObservationScopeID || got.LaunchdRuntime[0].ID == dis.LaunchdDisabled[0].ID || dis.LaunchdDisabled[0].Context != "gui" || dis.LaunchdDisabled[0].OverrideState != "not-reported" {
		t.Fatal("independent contexts collapsed")
	}
	*got.LaunchdRuntime[2].Listed = false
	*got.LaunchdRuntime[2].PID = 999
	sel.State.Availability = model.Unavailable
	sel.State.Freshness = model.Stale
	sel.Candidates = nil
	at = at.Add(time.Second)
	retained := runtime.Collect(context.Background())
	if retained.Availability != model.OK || retained.LaunchdRuntime[2].PID == nil || *retained.LaunchdRuntime[2].PID != 45 || !*retained.LaunchdRuntime[2].Listed || retained.LaunchdRuntime[2].ObservedAt.Equal(at) {
		t.Fatal("result mutation or missing definitions replaced dated tuple")
	}
}
func TestRuntimeSourcePartialStreamsNeverProduceNegativeFacts(t *testing.T) {
	at := time.Now().UTC()
	sel := selectedDefinitions(at, 2, "known", "missing")
	for _, kind := range []platform.LaunchdRead{platform.LaunchdList, platform.LaunchdDisabled} {
		answer := "PID\tStatus\tLabel\n7\t0\tknown\nbad row\n"
		if kind == platform.LaunchdDisabled {
			answer = "disabled services = {\n\"known\" => enabled\n\"bad\" => invalid\n}\n"
		}
		inspector := &authoredRuntimeInspector{uid: 501, read: runtimeRead(answer)}
		config := runtimeTestConfig(&sel, inspector, &at)
		source := LaunchdRuntimeSource(config)
		if kind == platform.LaunchdDisabled {
			source = LaunchdDisabledSource(config)
		}
		result := source.Collect(context.Background())
		if result.Availability != model.Partial || result.Complete {
			t.Fatal("partial stream reported complete")
		}
		if kind == platform.LaunchdList {
			if !*result.LaunchdRuntime[0].Listed || result.LaunchdRuntime[1].Listed != nil || result.LaunchdRuntime[1].PID != nil || result.LaunchdRuntime[1].LastExit != nil {
				t.Fatal("partial runtime guessed absence")
			}
		} else if result.LaunchdDisabled[0].OverrideState != "enabled" || result.LaunchdDisabled[1].OverrideState != "unknown" {
			t.Fatal("partial overrides guessed missing")
		}
	}
}
func TestRuntimeSourcePrunesOnlyCompleteDefinitionsAndKeepsDatedTuples(t *testing.T) {
	at := time.Now().UTC()
	original := at
	sel := selectedDefinitions(at, 2, "first", "second")
	inspector := &authoredRuntimeInspector{uid: 501, read: runtimeRead("PID\tStatus\tLabel\n-\t0\tfirst\n-\t1\tsecond\n")}
	source := LaunchdRuntimeSource(runtimeTestConfig(&sel, inspector, &at))
	source.Collect(context.Background())
	at = at.Add(time.Second)
	sel = selectedDefinitions(at, 5, "first", "new")
	sel.State.Availability = model.Partial
	sel.State.Complete = false
	result := source.Collect(context.Background())
	if len(result.LaunchdRuntime) != 3 || !result.Complete {
		t.Fatal("partial definitions pruned selection")
	}
	for _, r := range result.LaunchdRuntime {
		if r.Label == "second" && (!r.ObservedAt.Equal(original) || r.SelectionGeneration != 2) {
			t.Fatal("carried label assigned current observation")
		}
		if r.Label == "new" && (r.Listed == nil || *r.Listed || r.SelectionGeneration != 5) {
			t.Fatal("complete command did not establish selected missing fact")
		}
	}
	sel.State.Availability = model.OK
	sel.State.Complete = true
	sel.State.ObservationGeneration = 8
	result = source.Collect(context.Background())
	if len(result.LaunchdRuntime) != 2 || !result.Complete {
		t.Fatal("complete definitions did not prune vanished label")
	}
}
func TestRuntimeSourceScopeAndAccountChangesInvalidateEvenFailure(t *testing.T) {
	at := time.Now().UTC()
	sel := selectedDefinitions(at, 2, "known")
	inspector := &authoredRuntimeInspector{uid: 501, read: runtimeRead("PID\tStatus\tLabel\n-\t0\tknown\n")}
	source := LaunchdRuntimeSource(runtimeTestConfig(&sel, inspector, &at))
	first := source.Collect(context.Background())
	inspector.read = func(_ context.Context, _ platform.LaunchdRead, uid int64) platform.LaunchdRuntimeInspection {
		sel.State.ObservationScopeID = model.Pointer(strings.Repeat("b", 64))
		return platform.LaunchdRuntimeInspection{UID: uid, Availability: model.Unavailable}
	}
	failed := source.Collect(context.Background())
	if !failed.DiscardPrevious || failed.Availability != model.Unavailable || len(failed.LaunchdRuntime) != 0 {
		t.Fatal("post-command known namespace change retained association")
	}
	inspector.read = runtimeRead("PID\tStatus\tLabel\n-\t0\tknown\n")
	next := source.Collect(context.Background())
	if next.LaunchdRuntime[0].SelectionScopeID == first.LaunchdRuntime[0].SelectionScopeID {
		t.Fatal("new definition scope not used")
	}
	inspector.uid = 502
	inspector.read = func(_ context.Context, _ platform.LaunchdRead, uid int64) platform.LaunchdRuntimeInspection {
		return platform.LaunchdRuntimeInspection{UID: uid, Availability: model.Unavailable}
	}
	if failed = source.Collect(context.Background()); !failed.DiscardPrevious {
		t.Fatal("changed verified account retained old scope on failure")
	}
	inspector.read = runtimeRead("PID\tStatus\tLabel\n-\t0\tknown\n")
	next = source.Collect(context.Background())
	if next.LaunchdRuntime[0].ID == first.LaunchdRuntime[0].ID || next.LaunchdRuntime[0].ScopeID == first.LaunchdRuntime[0].ScopeID {
		t.Fatal("account or collector identity not namespaced")
	}
	sel = collect.DefinitionSelection{Invalidated: true}
	if failed = source.Collect(context.Background()); !failed.DiscardPrevious || len(failed.LaunchdRuntime) != 0 {
		t.Fatal("definitions invalidation retained observations")
	}
}
func TestRuntimeSourceUnknownSelectionEmptyCoverageAndUnsupported(t *testing.T) {
	at := time.Now().UTC()
	sel := collect.DefinitionSelection{}
	inspector := &authoredRuntimeInspector{uid: 501, read: runtimeRead("never")}
	source := LaunchdRuntimeSource(runtimeTestConfig(&sel, inspector, &at))
	if r := source.Collect(context.Background()); r.Availability != model.Unavailable || inspector.calls != 0 {
		t.Fatal("unknown selection ran command")
	}
	sel = selectedDefinitions(at, 2)
	if r := source.Collect(context.Background()); r.Availability != model.OK || !r.Complete || r.ObservationScopeID == nil || len(r.LaunchdRuntime) != 0 || inspector.calls != 0 {
		t.Fatal("complete empty selection did not remain command-free")
	}
	sel.State.Complete = false
	sel.State.Availability = model.Partial
	if r := source.Collect(context.Background()); r.Availability != model.Unavailable || inspector.calls != 0 {
		t.Fatal("partial empty selection fabricated complete stream")
	}
	inspector.availability = model.Unsupported
	if r := source.Collect(context.Background()); r.Availability != model.Unsupported || inspector.calls != 0 {
		t.Fatal("unsupported inspector lost deterministic status")
	}
}
func TestRuntimeSourceSelectionOverflowKeepsBoundedPriorCache(t *testing.T) {
	at := time.Now().UTC()
	labels := []string{}
	for n := 0; n < 2048; n++ {
		labels = append(labels, fmt.Sprintf("selected.%04d", n))
	}
	sel := selectedDefinitions(at, 2, labels...)
	inspector := &authoredRuntimeInspector{uid: 501, read: runtimeRead("PID\tStatus\tLabel\n")}
	source := LaunchdRuntimeSource(runtimeTestConfig(&sel, inspector, &at))
	first := source.Collect(context.Background())
	if len(first.LaunchdRuntime) != 2048 {
		t.Fatal("full bounded selection not retained")
	}
	sel = selectedDefinitions(at, 3, "new")
	sel.State.Availability = model.Partial
	sel.State.Complete = false
	result := source.Collect(context.Background())
	if len(result.LaunchdRuntime) != 2048 || result.Availability != model.Partial || len(result.Diagnostics) != 2 || result.Diagnostics[1].Code != "launchd-selection-limit" {
		t.Fatal("overflow did not retain previous bounded cache")
	}
	for _, r := range result.LaunchdRuntime {
		if r.Label == "new" || r.SelectionGeneration != 2 {
			t.Fatal("overflow invented replacement selection")
		}
	}
}
func TestRuntimeSourceUsesLaterSelectionAndCancelsWithoutNewMetadata(t *testing.T) {
	at := time.Now().UTC()
	sel := selectedDefinitions(at, 2, "before")
	inspector := &authoredRuntimeInspector{uid: 501}
	inspector.read = func(_ context.Context, _ platform.LaunchdRead, uid int64) platform.LaunchdRuntimeInspection {
		sel = selectedDefinitions(at, 7, "after")
		return platform.LaunchdRuntimeInspection{UID: uid, Availability: model.OK, Answer: authoredLaunchdAnswer("PID\tStatus\tLabel\n-\t0\tafter\n")}
	}
	source := LaunchdRuntimeSource(runtimeTestConfig(&sel, inspector, &at))
	result := source.Collect(context.Background())
	if len(result.LaunchdRuntime) != 1 || result.LaunchdRuntime[0].Label != "after" || result.LaunchdRuntime[0].SelectionGeneration != 7 {
		t.Fatal("pre-command selection was projected")
	}
	ctx, cancel := context.WithCancel(context.Background())
	inspector.read = func(_ context.Context, _ platform.LaunchdRead, uid int64) platform.LaunchdRuntimeInspection {
		sel = selectedDefinitions(at, 8, "after")
		sel.State.ObservationScopeID = model.Pointer(strings.Repeat("c", 64))
		cancel()
		return platform.LaunchdRuntimeInspection{UID: uid, Availability: model.OK}
	}
	result = source.Collect(ctx)
	if !result.DiscardPrevious || result.ObservationScopeID != nil || !result.ObservedAt.IsZero() || len(result.LaunchdRuntime) != 0 {
		t.Fatal("cancellation erased known scope change or accepted metadata")
	}
}

func TestRuntimeRepeatedOverlappingCadenceUsesPublishedLaterGeneration(t *testing.T) {
	for _, order := range []string{"definitions-first", "runtime-first"} {
		t.Run(order, func(t *testing.T) {
			at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
			identity := model.NewIdentity("synthetic", [32]byte{1})
			scope := identity.ID("definitions")
			store := collect.NewStore(model.Host{ID: "synthetic"}, "live", "instance", []collect.SourceSpec{{ID: "launchd-definitions", Interval: 30 * time.Second}, {ID: "launchd-runtime", Interval: 30 * time.Second}}, at, nil)
			definition := func() collect.Result {
				return collect.Result{Availability: model.OK, Complete: true, ObservationScopeID: &scope, ObservedAt: at, LaunchdDefinitions: []model.LaunchdDefinition{{ID: identity.ID("definition"), SourceID: "launchd-definitions", DefinitionPresent: model.Pointer(true), FileName: model.Pointer("known.plist"), ParseStatus: "parsed", LaunchdDeclaration: model.LaunchdDeclaration{Label: model.Pointer("known")}, ObservedAt: at}}}
			}
			store.Apply("launchd-definitions", definition(), at, 0)
			inspector := &authoredRuntimeInspector{uid: 501}
			var projected chan struct{}
			captures := 0
			config := LaunchdRuntimeConfig{Identity: identity, CollectorInstance: "instance", Inspector: inspector, Now: func() time.Time { return at }, Selection: func(ctx context.Context, expectedScope string) collect.DefinitionSelection {
				captures++
				if captures%2 == 0 && order == "runtime-first" {
					close(projected)
				}
				return store.LaunchdSelection(ctx, func() time.Time { return at }, expectedScope)
			}}
			source := LaunchdRuntimeSource(config)
			inspector.read = func(_ context.Context, _ platform.LaunchdRead, uid int64) platform.LaunchdRuntimeInspection {
				store.BeginDefinitionRefresh()
				if order == "definitions-first" {
					store.Apply("launchd-definitions", definition(), at, 0)
				} else {
					projected = make(chan struct{})
					pending := definition()
					go func() { <-projected; store.Apply("launchd-definitions", pending, at, 0) }()
				}
				return platform.LaunchdRuntimeInspection{UID: uid, Availability: model.OK, Answer: authoredLaunchdAnswer("PID\tStatus\tLabel\n-\t0\tknown\n")}
			}
			for interval := 1; interval <= 4; interval++ {
				at = at.Add(30 * time.Second)
				result := source.Collect(context.Background())
				store.Apply("launchd-runtime", result, at, 0)
				snapshot := store.Snapshot()
				if result.Availability != model.OK || len(result.LaunchdRuntime) != 1 || result.LaunchdRuntime[0].SelectionGeneration != snapshot.Sources[0].ObservationGeneration || result.LaunchdRuntime[0].SelectionScopeID != *snapshot.Sources[0].ObservationScopeID {
					t.Fatal("normal overlap left association perpetually behind")
				}
			}
		})
	}
}

func TestRuntimeExactEscapedLabelsAndFailedInitialSelectionRetention(t *testing.T) {
	at := time.Now().UTC()
	label := "literal\n\t<label>"
	sel := selectedDefinitions(at, 2, label, "other")
	inspector := &authoredRuntimeInspector{uid: 501, read: runtimeRead("disabled services = {\n\"literal\\n\\t<label>\" => disabled\n}\n")}
	source := LaunchdDisabledSource(runtimeTestConfig(&sel, inspector, &at))
	result := source.Collect(context.Background())
	if len(result.LaunchdDisabled) != 2 || result.LaunchdDisabled[0].Label != label || result.LaunchdDisabled[0].OverrideState != "disabled" {
		t.Fatal("exact escaped label was filtered or changed")
	}
	sel = selectedDefinitions(at, 3, "new")
	inspector.read = func(_ context.Context, _ platform.LaunchdRead, uid int64) platform.LaunchdRuntimeInspection {
		return platform.LaunchdRuntimeInspection{UID: uid, Availability: model.Unavailable}
	}
	source = LaunchdRuntimeSource(runtimeTestConfig(&sel, inspector, &at))
	source.Collect(context.Background())
	sel.State.Availability = model.Unavailable
	sel.State.Freshness = model.Stale
	sel.Candidates = nil
	inspector.read = runtimeRead("PID\tStatus\tLabel\n-\t0\tnew\n")
	before := inspector.calls
	result = source.Collect(context.Background())
	if inspector.calls != before+1 || result.Availability != model.OK || len(result.LaunchdRuntime) != 0 {
		t.Fatal("failed initial command forgot bounded retained selection or invented current fact")
	}
}

func TestRuntimeAccountFailureDoesNotHideDefinitionInvalidation(t *testing.T) {
	at := time.Now().UTC()
	sel := selectedDefinitions(at, 2, "known")
	inspector := &authoredRuntimeInspector{uid: 501, read: runtimeRead("PID\tStatus\tLabel\n-\t0\tknown\n")}
	source := LaunchdRuntimeSource(runtimeTestConfig(&sel, inspector, &at))
	source.Collect(context.Background())
	sel.State.ObservationScopeID = model.Pointer(strings.Repeat("c", 64))
	inspector.availability = model.Unavailable
	inspector.uid = 0
	result := source.Collect(context.Background())
	if !result.DiscardPrevious || result.Availability != model.Unavailable || result.ObservationScopeID != nil {
		t.Fatal("account failure hid positive definitions namespace change")
	}
}

func TestRuntimePartialReplacementCarriesMissingFactsAtOriginalReferences(t *testing.T) {
	for _, kind := range []platform.LaunchdRead{platform.LaunchdList, platform.LaunchdDisabled} {
		t.Run(fmt.Sprint(kind), func(t *testing.T) {
			at := time.Now().UTC()
			initial := at
			sel := selectedDefinitions(at, 2, "known", "missing")
			answer := "PID\tStatus\tLabel\n9\t-3\tknown\n-\t0\tmissing\n"
			if kind == platform.LaunchdDisabled {
				answer = "disabled services = {\n\"known\" => disabled\n\"missing\" => enabled\n}\n"
			}
			inspector := &authoredRuntimeInspector{uid: 501, read: runtimeRead(answer)}
			config := runtimeTestConfig(&sel, inspector, &at)
			source := LaunchdRuntimeSource(config)
			if kind == platform.LaunchdDisabled {
				source = LaunchdDisabledSource(config)
			}
			source.Collect(context.Background())
			at = at.Add(time.Second)
			sel = selectedDefinitions(at, 7, "known", "missing", "new")
			answer = "PID\tStatus\tLabel\nbad row\n"
			if kind == platform.LaunchdDisabled {
				answer = "disabled services = {\n\"bad\" => invalid\n}\n"
			}
			inspector.read = runtimeRead(answer)
			result := source.Collect(context.Background())
			if result.Availability != model.Partial || result.Complete {
				t.Fatal("partial replacement reported complete")
			}
			if kind == platform.LaunchdList {
				if len(result.LaunchdRuntime) != 3 {
					t.Fatal("bounded labels lost")
				}
				for _, r := range result.LaunchdRuntime {
					if r.Label == "new" {
						if r.Listed != nil || r.SelectionGeneration != 7 || !r.ObservedAt.Equal(at) {
							t.Fatal("new unknown tuple incorrect")
						}
					} else if !r.ObservedAt.Equal(initial) || r.SelectionGeneration != 2 || r.Listed == nil || !*r.Listed {
						t.Fatal("partial missing row replaced previous dated tuple")
					}
				}
			} else {
				for _, r := range result.LaunchdDisabled {
					if r.Label == "new" {
						if r.OverrideState != "unknown" || r.SelectionGeneration != 7 {
							t.Fatal("new override unknown tuple incorrect")
						}
					} else if !r.ObservedAt.Equal(initial) || r.SelectionGeneration != 2 || r.OverrideState == "unknown" {
						t.Fatal("partial missing override replaced previous dated tuple")
					}
				}
			}
		})
	}
}
func TestRuntimeCompleteNegativeIndependentOfUnrelatedDefinitionFailures(t *testing.T) {
	at := time.Now().UTC()
	sel := selectedDefinitions(at, 5, "known")
	sel.State.Availability = model.Partial
	sel.State.Complete = false
	for _, kind := range []platform.LaunchdRead{platform.LaunchdList, platform.LaunchdDisabled} {
		answer := "PID\tStatus\tLabel\n"
		if kind == platform.LaunchdDisabled {
			answer = "disabled services = {\n}\n"
		}
		inspector := &authoredRuntimeInspector{uid: 501, read: runtimeRead(answer)}
		config := runtimeTestConfig(&sel, inspector, &at)
		source := LaunchdRuntimeSource(config)
		if kind == platform.LaunchdDisabled {
			source = LaunchdDisabledSource(config)
		}
		result := source.Collect(context.Background())
		if result.Availability != model.OK || !result.Complete {
			t.Fatal("unrelated definition failure poisoned complete selected command")
		}
		if kind == platform.LaunchdList {
			r := result.LaunchdRuntime[0]
			if r.Listed == nil || *r.Listed || r.SelectionGeneration != 5 || !r.ObservedAt.Equal(at) {
				t.Fatal("current valid label lost complete missing runtime fact")
			}
		} else if result.LaunchdDisabled[0].OverrideState != "not-reported" {
			t.Fatal("current valid label lost complete missing override fact")
		}
	}
}

func TestRuntimeKnownAccountChangeSurvivesCancellationAndOverlapIsBounded(t *testing.T) {
	at := time.Now().UTC()
	sel := selectedDefinitions(at, 2, "known")
	inspector := &authoredRuntimeInspector{uid: 501, read: runtimeRead("PID\tStatus\tLabel\n-\t0\tknown\n")}
	source := LaunchdRuntimeSource(runtimeTestConfig(&sel, inspector, &at))
	source.Collect(context.Background())
	ctx, cancel := context.WithCancel(context.Background())
	inspector.verify = func(context.Context) platform.LaunchdUID {
		cancel()
		return platform.LaunchdUID{UID: 502, Availability: model.OK}
	}
	result := source.Collect(ctx)
	if !result.DiscardPrevious || result.Availability != model.Unavailable || result.ObservationScopeID != nil {
		t.Fatal("known account change lost on cancellation")
	}
	inspector.verify = nil
	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan collect.Result, 1)
	inspector.read = func(_ context.Context, _ platform.LaunchdRead, uid int64) platform.LaunchdRuntimeInspection {
		close(entered)
		<-release
		return platform.LaunchdRuntimeInspection{UID: uid, Availability: model.OK, Answer: authoredLaunchdAnswer("PID\tStatus\tLabel\n-\t0\tknown\n")}
	}
	before := inspector.calls
	go func() { done <- source.Collect(context.Background()) }()
	<-entered
	overlap := source.Collect(context.Background())
	if overlap.Availability != model.Unavailable || inspector.calls != before+1 {
		t.Fatal("source allowed overlapping commands")
	}
	close(release)
	if result = <-done; result.Availability != model.OK {
		t.Fatal("first bounded collection did not recover")
	}
}

func TestRuntimeActualStoreInvalidationSurvivesPostCommandCancellation(t *testing.T) {
	for _, mode := range []string{"discard", "out-of-scope", "changed-scope"} {
		t.Run(mode, func(t *testing.T) {
			at := time.Now().UTC()
			identity := model.NewIdentity("synthetic", [32]byte{1})
			scope := identity.ID("definitions-scope")
			store := collect.NewStore(model.Host{ID: "synthetic"}, "live", "instance", []collect.SourceSpec{{ID: "launchd-definitions", Interval: 30 * time.Second}, {ID: "launchd-runtime", Interval: 30 * time.Second}}, at, nil)
			row := model.LaunchdDefinition{ID: identity.ID("definition"), SourceID: "launchd-definitions", DefinitionPresent: model.Pointer(true), ParseStatus: "parsed", LaunchdDeclaration: model.LaunchdDeclaration{Label: model.Pointer("known")}, ObservedAt: at}
			store.Apply("launchd-definitions", collect.Result{Availability: model.OK, Complete: true, ObservedAt: at, ObservationScopeID: &scope, LaunchdDefinitions: []model.LaunchdDefinition{row}}, at, 0)
			inspector := &authoredRuntimeInspector{uid: 501, read: runtimeRead("PID\tStatus\tLabel\n-\t0\tknown\n")}
			config := LaunchdRuntimeConfig{Identity: identity, CollectorInstance: "instance", Inspector: inspector, Now: func() time.Time { return at }, Selection: func(ctx context.Context, expectedScope string) collect.DefinitionSelection {
				return store.LaunchdSelection(ctx, func() time.Time { return at }, expectedScope)
			}}
			source := LaunchdRuntimeSource(config)
			store.Apply("launchd-runtime", source.Collect(context.Background()), at, 0)
			generation := store.Snapshot().Sources[1].ObservationGeneration
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			inspector.read = func(_ context.Context, _ platform.LaunchdRead, uid int64) platform.LaunchdRuntimeInspection {
				change := collect.Result{Availability: model.Unavailable, DiscardPrevious: true}
				if mode == "out-of-scope" {
					change = collect.Result{Availability: model.OutOfScope}
				}
				if mode == "changed-scope" {
					change = collect.Result{Availability: model.OK, Complete: true, ObservedAt: at, ObservationScopeID: model.Pointer(identity.ID("changed-definitions-scope"))}
				}
				store.Apply("launchd-definitions", change, at, 0)
				cancel()
				return platform.LaunchdRuntimeInspection{UID: uid, Availability: model.Unavailable}
			}
			result := source.Collect(ctx)
			if !result.DiscardPrevious || result.ObservationScopeID != nil || len(result.LaunchdRuntime) != 0 || !result.ObservedAt.IsZero() {
				t.Fatal("published Store namespace invalidation hidden by command cancellation")
			}
			store.Apply("launchd-runtime", result, at, 0)
			snapshot := store.Snapshot()
			if len(snapshot.LaunchdRuntime) != 0 || snapshot.Sources[1].ObservationScopeID != nil || snapshot.Sources[1].ObservationGeneration != generation {
				t.Fatal("canceled invalidation retained runtime namespace or reset generation")
			}
		})
	}
}
