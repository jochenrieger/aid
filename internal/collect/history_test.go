package collect

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jochenrieger/aid/internal/model"
)

// Direct reducer cases the shared vectors cannot express, because the Store
// assigns generations, owns freshness and keeps a static coverage scope.

var historyStart = time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)

func historyTestID(char string) string { return strings.Repeat(char, 64) }

func historyAt(millis int64) time.Time {
	return historyStart.Add(time.Duration(millis) * time.Millisecond)
}

// historyTestEvent is a fresh complete observation published when observed.
func historyTestEvent(id string, generation uint64, millis int64, records Result) HistoryEvent {
	at := historyAt(millis)
	state := model.SourceState{ID: id, Availability: model.OK, Freshness: model.Fresh, Complete: true, Coverage: "synthetic-scope",
		LastSuccess: model.Pointer(at), ObservationTime: model.Pointer(at), ObservationGeneration: generation, IntervalMillis: 30000, TTLMillis: 90000}
	if id == "containers" {
		state.ObservationScopeID = model.Pointer(historyTestID("e"))
	}
	return HistoryEvent{Source: id, State: state, Records: records, PublishedAt: at}
}

func historyProjects(count int, state string) Result {
	rows := make([]model.Project, count)
	for i := range rows {
		rows[i] = model.Project{ID: fmt.Sprintf("%064x", i+1), SourceID: "ddev", Name: fmt.Sprintf("project-%d", i), Root: "/fixture/private-root", State: state}
	}
	return Result{Projects: rows}
}

func historyContainer(id, state string, ports ...model.ContainerPort) model.Container {
	return model.Container{ID: id, SourceID: "containers", EngineID: historyTestID("e"), ContainerID: id, Names: []string{"/sample"}, State: model.Pointer(state), Ports: ports}
}

func historyPort(private int) model.ContainerPort {
	return model.ContainerPort{PrivatePort: private, Protocol: "tcp", PublicPort: model.Pointer(private + 10000), BindAddress: model.Pointer("127.0.0.1")}
}

func historyShape(entries []HistoryEntry) []string {
	shape := []string{}
	for _, entry := range entries {
		text := string(entry.Kind)
		if entry.Reason != nil {
			text += ":" + string(*entry.Reason)
		}
		shape = append(shape, text)
	}
	return shape
}

// expectHistory returns the entries it checked.
func expectHistory(t *testing.T, step string, result HistoryResult, want ...string) []HistoryEntry {
	t.Helper()
	if got := historyShape(result.Entries); !slices.Equal(got, want) {
		t.Fatalf("%s: got %v, want %v", step, got, want)
	}
	return result.Entries
}

func TestHistoryBaselineChangeAndWireSchema(t *testing.T) {
	reducer := NewHistoryReducer()
	first := expectHistory(t, "first observation", reducer.Observe(historyTestEvent("ddev", 2, 0, historyProjects(1, "paused"))), "baseline-established")
	if entry := first[0]; entry.Domain != HistoryDomainSourceCoverage || entry.Label != "DDEV" || entry.EntityID != nil || entry.Before != nil || entry.After != nil || entry.PreviousObservedAt != nil || !entry.ObservedAt.Equal(historyStart) {
		t.Fatal("baseline entry claims more than a baseline", entry)
	}
	expectHistory(t, "unchanged generation", reducer.Observe(historyTestEvent("ddev", 2, 0, historyProjects(1, "paused"))))
	next := historyTestEvent("ddev", 3, 1000, historyProjects(1, "running"))
	next.PublishedAt = historyAt(1300)
	entries := expectHistory(t, "state change", reducer.Observe(next), "state-changed")
	encoded, err := json.Marshal(entries[0])
	if err != nil {
		t.Fatal(err)
	}
	want := `{"sequence":0,"kind":"state-changed","domain":"project","source":"ddev","entityId":"` + fmt.Sprintf("%064x", 1) +
		`","label":"project-0","before":{"state":"paused"},"after":{"state":"running"},"reason":null,"count":null,"collectorInstance":null,"bootId":null,` +
		`"observedAt":"2026-10-01T12:00:01Z","previousObservedAt":"2026-10-01T12:00:00Z","recordedAt":"2026-10-01T12:00:01.3Z"}`
	if string(encoded) != want {
		t.Fatalf("wire entry:\n got %s\nwant %s", encoded, want)
	}
	if strings.Contains(string(encoded), "private-root") {
		t.Fatal("a directory survived projection")
	}
	// Entries are detached from the comparison baseline.
	entries[0].After.Project.State = "mutated"
	removed := expectHistory(t, "removal", reducer.Observe(historyTestEvent("ddev", 4, 2000, historyProjects(0, ""))), "observed-removed")
	if removed[0].Before.Project.State != "running" || removed[0].After != nil {
		t.Fatal("entry mutation reached the baseline", removed[0])
	}
}

func TestHistoryEntryRoundTrip(t *testing.T) {
	resource := func(kind HistoryKind, domain HistoryDomain, source string, before, after *HistoryProjection) HistoryEntry {
		return HistoryEntry{Sequence: 7, Kind: kind, Domain: domain, Source: source, EntityID: model.Pointer(historyTestID("a")), Label: "sample", Before: before, After: after,
			ObservedAt: model.Pointer(historyAt(1000)), PreviousObservedAt: model.Pointer(historyStart), RecordedAt: historyAt(1300)}
	}
	coverage := func(freshness model.Freshness, version *string) *HistoryProjection {
		return &HistoryProjection{Coverage: &HistoryCoverageValue{Availability: model.OK, Freshness: freshness, Complete: true, Scope: "synthetic-scope", Version: version}}
	}
	changed := resource(HistoryKindCoverageChanged, HistoryDomainSourceCoverage, "tailscale", coverage(model.Stale, nil), coverage(model.Fresh, model.Pointer("1.1")))
	changed.EntityID, changed.Label = nil, "Tailscale"
	gap := resource(HistoryKindObservationGap, HistoryDomainSourceCoverage, "ddev", nil, nil)
	gap.EntityID, gap.Label, gap.Reason = nil, "DDEV", model.Pointer(HistoryReasonChangeLimit)
	marker := HistoryEntry{Sequence: 9, Kind: HistoryKindMarker, Domain: HistoryDomainSourceCoverage, Source: "ddev", Reason: model.Pointer(HistoryReasonCoverageChurn),
		Count: model.Pointer(3), CollectorInstance: model.Pointer("synthetic-instance"), BootID: model.Pointer("synthetic-boot"),
		PreviousObservedAt: model.Pointer(historyStart), RecordedAt: historyAt(1300)}
	mapped := resource(HistoryKindPortMappingsChanged, HistoryDomainContainer, "containers",
		&HistoryProjection{Container: &HistoryContainerValue{Ports: []HistoryPortValue{}}},
		&HistoryProjection{Container: &HistoryContainerValue{State: model.Pointer("running"), PortCount: 9, PortsTruncated: true, Ports: []HistoryPortValue{
			{PrivatePort: 80, Protocol: "tcp"}, {PrivatePort: 8080, Protocol: "tcp", PublicPort: model.Pointer(18080), BindAddress: model.Pointer("::ffff:127.0.0.1")}}}})
	started := resource(HistoryKindStateChanged, HistoryDomainProject, "ddev", nil, &HistoryProjection{Project: &HistoryProjectValue{State: "running"}})
	for _, row := range []struct {
		name  string
		entry HistoryEntry
	}{
		{"listener", resource(HistoryKindObservedAdded, HistoryDomainListener, "native", nil, &HistoryProjection{Listener: &HistoryListenerValue{Port: 4317, Family: "IPv4", Protocol: "tcp"}})},
		{"project", resource(HistoryKindObservedRemoved, HistoryDomainProject, "ddev", &HistoryProjection{Project: &HistoryProjectValue{State: "paused"}}, nil)},
		{"configured-route", resource(HistoryKindStateChanged, HistoryDomainConfiguredRoute, "tailscale",
			&HistoryProjection{Route: &HistoryRouteValue{Port: 8443, Mode: "https"}}, &HistoryProjection{Route: &HistoryRouteValue{Port: 8443, Mode: "https", Funnel: model.Pointer(true)}})},
		{"container", mapped},
		{"source-coverage", changed},
		{"null projections", gap},
		{"marker", marker},
	} {
		t.Run(row.name, func(t *testing.T) {
			first, err := json.Marshal(row.entry)
			if err != nil {
				t.Fatal(err)
			}
			var decoded HistoryEntry
			if err := json.Unmarshal(first, &decoded); err != nil {
				t.Fatalf("%v: %s", err, first)
			}
			second, err := json.Marshal(decoded)
			if err != nil || string(second) != string(first) {
				t.Fatalf("round trip, %v:\n got %s\nwant %s", err, second, first)
			}
			if !reflect.DeepEqual(decoded.Before, row.entry.Before) || !reflect.DeepEqual(decoded.After, row.entry.After) {
				t.Fatalf("the domain did not pick the projection shape: %s", first)
			}
		})
	}

	line := `{"sequence":9,"kind":"marker","domain":"source-coverage","source":"ddev","entityId":null,"label":"","before":null,"after":null,"reason":"coverage-churn","count":3,` +
		`"collectorInstance":"synthetic-instance","bootId":"synthetic-boot","observedAt":null,"previousObservedAt":"2026-10-01T12:00:00Z","recordedAt":"2026-10-01T12:00:01.3Z"}`
	if encoded, err := json.Marshal(marker); err != nil || string(encoded) != line {
		t.Fatalf("marker entry, %v:\n got %s\nwant %s", err, encoded, line)
	}
	var decoded HistoryEntry
	if err := json.Unmarshal([]byte(line), &decoded); err != nil || decoded.Sequence != 9 || decoded.Kind != HistoryKindMarker || decoded.Domain != HistoryDomainSourceCoverage ||
		*decoded.Reason != HistoryReasonCoverageChurn || *decoded.Count != 3 || *decoded.CollectorInstance != "synthetic-instance" || *decoded.BootID != "synthetic-boot" ||
		decoded.EntityID != nil || decoded.Before != nil || decoded.After != nil || decoded.ObservedAt != nil || !decoded.PreviousObservedAt.Equal(historyStart) || !decoded.RecordedAt.Equal(historyAt(1300)) {
		t.Fatal("decoded marker entry", err, decoded)
	}

	project, _ := json.Marshal(started)
	container, _ := json.Marshal(mapped)
	replace := func(encoded []byte, old, with string) string { return strings.Replace(string(encoded), old, with, 1) }
	for _, row := range []struct{ name, line string }{
		{"an unknown entry field", replace(project, `"sequence":7`, `"sequence":7,"detectedAt":null`)},
		{"an unknown projection field", replace(project, `{"state":"running"}`, `{"state":"running","root":"/fixture/private-root"}`)},
		{"an unknown port field", replace(container, `{"privatePort":80,`, `{"hostIp":"127.0.0.1","privatePort":80,`)},
		{"the shape of another domain", replace(project, `{"state":"running"}`, `{"port":4317,"family":"IPv4","protocol":"tcp"}`)},
		{"a projection in an unknown domain", replace(project, `"domain":"project"`, `"domain":"unlisted"`)},
		{"a projection that is no object", replace(project, `{"state":"running"}`, `"running"`)},
	} {
		var rejected HistoryEntry
		if json.Unmarshal([]byte(row.line), &rejected) == nil {
			t.Fatalf("%s was accepted: %s", row.name, row.line)
		}
	}
}

// A line that lacks a field, or carries null where the schema gives a value,
// is rejected instead of being read as a zero value. Null stays valid for the
// nullable fields.
func TestHistoryEntryDecodeRejectsMissingAndNullFields(t *testing.T) {
	added := func(domain HistoryDomain, source string, after *HistoryProjection) HistoryEntry {
		return HistoryEntry{Sequence: 7, Kind: HistoryKindObservedAdded, Domain: domain, Source: source, EntityID: model.Pointer(historyTestID("a")), Label: "sample", After: after,
			ObservedAt: model.Pointer(historyAt(1000)), PreviousObservedAt: model.Pointer(historyStart), RecordedAt: historyAt(1300)}
	}
	gap := HistoryEntry{Sequence: 7, Kind: HistoryKindObservationGap, Domain: HistoryDomainSourceCoverage, Source: "ddev", Label: "DDEV", Reason: model.Pointer(HistoryReasonNotFresh),
		ObservedAt: model.Pointer(historyAt(1000)), PreviousObservedAt: model.Pointer(historyStart), RecordedAt: historyAt(1300)}
	container := added(HistoryDomainContainer, "containers", &HistoryProjection{Container: &HistoryContainerValue{State: model.Pointer("running"), PortCount: 1,
		Ports: []HistoryPortValue{{PrivatePort: 8080, Protocol: "tcp", PublicPort: model.Pointer(18080), BindAddress: model.Pointer("127.0.0.1")}}}})
	changed := HistoryEntry{Sequence: 7, Kind: HistoryKindCoverageChanged, Domain: HistoryDomainSourceCoverage, Source: "ddev", Label: "DDEV", ObservedAt: model.Pointer(historyAt(1000)), RecordedAt: historyAt(1300),
		After: &HistoryProjection{Coverage: &HistoryCoverageValue{Availability: model.OK, Freshness: model.Fresh, Complete: true, Scope: "synthetic-scope", Version: model.Pointer("1.1")}}}
	// read returns a fresh object for every change made to it.
	read := func(entry HistoryEntry) map[string]any {
		encoded, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		var object map[string]any
		if err := json.Unmarshal(encoded, &object); err != nil {
			t.Fatal(err)
		}
		return object
	}
	decode := func(object map[string]any) error {
		line, err := json.Marshal(object)
		if err != nil {
			t.Fatal(err)
		}
		var entry HistoryEntry
		return json.Unmarshal(line, &entry)
	}
	whole := func(object map[string]any) map[string]any { return object }
	after := func(object map[string]any) map[string]any { return object["after"].(map[string]any) }
	port := func(object map[string]any) map[string]any { return after(object)["ports"].([]any)[0].(map[string]any) }
	for _, row := range []struct {
		name     string
		entry    HistoryEntry
		object   func(map[string]any) map[string]any
		scalars  []string
		nullable []string
	}{
		{"entry", gap, whole, []string{"sequence", "kind", "domain", "source", "label", "recordedAt"},
			[]string{"entityId", "before", "after", "reason", "count", "collectorInstance", "bootId", "observedAt", "previousObservedAt"}},
		{"listener", added(HistoryDomainListener, "native", &HistoryProjection{Listener: &HistoryListenerValue{Port: 4317, Family: "IPv4", Protocol: "tcp"}}), after,
			[]string{"port", "family", "protocol"}, nil},
		{"project", added(HistoryDomainProject, "ddev", &HistoryProjection{Project: &HistoryProjectValue{State: "running"}}), after, []string{"state"}, nil},
		{"configured-route", added(HistoryDomainConfiguredRoute, "tailscale", &HistoryProjection{Route: &HistoryRouteValue{Port: 8443, Mode: "https", Funnel: model.Pointer(true)}}), after,
			[]string{"port", "mode"}, []string{"funnel"}},
		{"container", container, after, []string{"ports", "portCount", "portsTruncated"}, []string{"state"}},
		{"container port", container, port, []string{"privatePort", "protocol"}, []string{"publicPort", "bindAddress"}},
		{"source-coverage", changed, after, []string{"availability", "freshness", "complete", "scope"}, []string{"version"}},
	} {
		if err := decode(read(row.entry)); err != nil {
			t.Fatalf("%s: the unchanged line was rejected: %v", row.name, err)
		}
		fields := slices.Concat(row.scalars, row.nullable)
		if held := row.object(read(row.entry)); len(held) != len(fields) {
			t.Fatalf("%s: the case names %d of the object's %d fields", row.name, len(fields), len(held))
		}
		for _, field := range fields {
			object := read(row.entry)
			delete(row.object(object), field)
			if decode(object) == nil {
				t.Fatalf("%s: a line without %q was accepted", row.name, field)
			}
			object = read(row.entry)
			row.object(object)[field] = nil
			if err := decode(object); (err == nil) != slices.Contains(row.nullable, field) {
				t.Fatalf("%s: null for %q: %v", row.name, field, err)
			}
		}
	}

	// A null port tuple is no tuple, and a name in another case is not the field.
	object := read(container)
	after(object)["ports"] = []any{nil}
	if decode(object) == nil {
		t.Fatal("a null port tuple was accepted")
	}
	object = read(gap)
	object["Sequence"] = object["sequence"]
	delete(object, "sequence")
	if decode(object) == nil {
		t.Fatal("a field named in another case was accepted")
	}
	object = read(gap)
	object["Label"] = "other"
	if decode(object) == nil {
		t.Fatal("a second spelling of a field was accepted")
	}
}

func TestHistoryEntryValidate(t *testing.T) {
	marker := func() HistoryEntry {
		return HistoryEntry{Sequence: 9, Kind: HistoryKindMarker, Domain: HistoryDomainSourceCoverage, Source: "ddev", Reason: model.Pointer(HistoryReasonCollectorRestarted),
			CollectorInstance: model.Pointer("synthetic-instance"), PreviousObservedAt: model.Pointer(historyStart), RecordedAt: historyAt(1300)}
	}
	churn := func() HistoryEntry {
		entry := marker()
		entry.Reason, entry.Count, entry.BootID = model.Pointer(HistoryReasonCoverageChurn), model.Pointer(3), model.Pointer("synthetic-boot")
		return entry
	}
	boot := func() HistoryEntry {
		entry := marker()
		entry.Reason, entry.BootID, entry.PreviousObservedAt = model.Pointer(HistoryReasonBootChanged), model.Pointer("synthetic-boot"), nil
		return entry
	}
	project := func() HistoryEntry {
		return HistoryEntry{Sequence: 7, Kind: HistoryKindStateChanged, Domain: HistoryDomainProject, Source: "ddev", EntityID: model.Pointer(historyTestID("a")), Label: "sample",
			Before: &HistoryProjection{Project: &HistoryProjectValue{State: "paused"}}, After: &HistoryProjection{Project: &HistoryProjectValue{State: "running"}},
			ObservedAt: model.Pointer(historyAt(1000)), PreviousObservedAt: model.Pointer(historyStart), RecordedAt: historyAt(1300)}
	}
	added := func() HistoryEntry {
		entry := project()
		entry.Kind, entry.Before = HistoryKindObservedAdded, nil
		return entry
	}
	listener := func() HistoryEntry {
		entry := project()
		entry.Kind, entry.Domain, entry.Source, entry.After = HistoryKindObservedRemoved, HistoryDomainListener, "native", nil
		entry.Before = &HistoryProjection{Listener: &HistoryListenerValue{Port: 4317, Family: "IPv4", Protocol: "tcp"}}
		return entry
	}
	route := func() HistoryEntry {
		entry := project()
		entry.Domain, entry.Source = HistoryDomainConfiguredRoute, "tailscale"
		entry.Before = &HistoryProjection{Route: &HistoryRouteValue{Port: 8443, Mode: "https"}}
		entry.After = &HistoryProjection{Route: &HistoryRouteValue{Port: 8443, Mode: "https", Funnel: model.Pointer(true)}}
		return entry
	}
	container := func() HistoryEntry {
		side := func(private int) *HistoryProjection {
			ports := make([]HistoryPortValue, historyPortDetailLimit)
			for i := range ports {
				ports[i] = HistoryPortValue{PrivatePort: private + i, Protocol: "tcp", PublicPort: model.Pointer(18080 + i), BindAddress: model.Pointer("::ffff:127.0.0.1")}
			}
			return &HistoryProjection{Container: &HistoryContainerValue{State: model.Pointer("running"), Ports: ports, PortCount: 9, PortsTruncated: true}}
		}
		entry := project()
		entry.Kind, entry.Domain, entry.Source, entry.Before, entry.After = HistoryKindPortMappingsChanged, HistoryDomainContainer, "containers", side(80), side(90)
		return entry
	}
	gap := func() HistoryEntry {
		entry := project()
		entry.Kind, entry.Domain, entry.EntityID, entry.Label = HistoryKindObservationGap, HistoryDomainSourceCoverage, nil, "DDEV"
		entry.Before, entry.After, entry.Reason = nil, nil, model.Pointer(HistoryReasonChangeLimit)
		return entry
	}
	baseline := func() HistoryEntry {
		entry := gap()
		entry.Kind, entry.Reason = HistoryKindBaselineEstablished, nil
		return entry
	}
	coverage := func() HistoryEntry {
		value := func(freshness model.Freshness) *HistoryProjection {
			return &HistoryProjection{Coverage: &HistoryCoverageValue{Availability: model.OK, Freshness: freshness, Complete: true, Scope: "synthetic-scope", Version: model.Pointer("1.1")}}
		}
		entry := baseline()
		entry.Kind, entry.Before, entry.After = HistoryKindCoverageChanged, value(model.Stale), value(model.Fresh)
		return entry
	}
	for name, build := range map[string]func() HistoryEntry{"restart marker": marker, "churn marker": churn, "boot marker": boot, "project": project, "added": added,
		"listener": listener, "route": route, "container": container, "gap": gap, "baseline": baseline, "coverage": coverage} {
		if err := build().Validate(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// Listener and route ports span the whole range of the snapshot contract.
	for _, port := range []int{0, 65535} {
		bound, both := listener(), route()
		bound.Before.Listener.Port, both.Before.Route.Port, both.After.Route.Port = port, port, port
		for name, entry := range map[string]HistoryEntry{"listener": bound, "route": both} {
			if err := entry.Validate(); err != nil {
				t.Fatalf("%s port %d: %v", name, port, err)
			}
		}
	}
	unlisted := HistoryReason("identity-limit")
	for _, row := range []struct {
		name   string
		build  func() HistoryEntry
		mutate func(*HistoryEntry)
	}{
		{"unsafe sequence", project, func(e *HistoryEntry) { e.Sequence = 1 << 53 }},
		{"unknown kind", project, func(e *HistoryEntry) { e.Kind = "unlisted" }},
		{"unknown domain", project, func(e *HistoryEntry) { e.Domain = "unlisted" }},
		{"browser-only reason", gap, func(e *HistoryEntry) { e.Reason = &unlisted }},
		{"source outside history", gap, func(e *HistoryEntry) { e.Source = "launchd-runtime" }},
		{"zero recordedAt", project, func(e *HistoryEntry) { e.RecordedAt = time.Time{} }},
		{"unencodable observedAt", project, func(e *HistoryEntry) { e.ObservedAt = model.Pointer(time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)) }},
		{"unencodable previousObservedAt", project, func(e *HistoryEntry) {
			e.PreviousObservedAt = model.Pointer(time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC))
		}},
		{"marker with a reducer reason", marker, func(e *HistoryEntry) { e.Reason = model.Pointer(HistoryReasonUncertain) }},
		{"marker without a reason", marker, func(e *HistoryEntry) { e.Reason = nil }},
		{"marker with a label", marker, func(e *HistoryEntry) { e.Label = "DDEV" }},
		{"marker with an entity", marker, func(e *HistoryEntry) { e.EntityID = model.Pointer(historyTestID("a")) }},
		{"marker with a projection", marker, func(e *HistoryEntry) { e.After = &HistoryProjection{Coverage: &HistoryCoverageValue{}} }},
		{"marker with observedAt", marker, func(e *HistoryEntry) { e.ObservedAt = model.Pointer(historyStart) }},
		{"marker in a resource domain", marker, func(e *HistoryEntry) { e.Domain = HistoryDomainProject }},
		{"marker without its collector instance", marker, func(e *HistoryEntry) { e.CollectorInstance = nil }},
		{"marker with an oversize collector instance", marker, func(e *HistoryEntry) { e.CollectorInstance = model.Pointer(strings.Repeat("x", 121)) }},
		{"marker with an empty boot ID", churn, func(e *HistoryEntry) { e.BootID = model.Pointer("") }},
		{"marker with an oversize boot ID", churn, func(e *HistoryEntry) { e.BootID = model.Pointer(strings.Repeat("x", 121)) }},
		{"restart marker with a boot ID", marker, func(e *HistoryEntry) { e.BootID = model.Pointer("synthetic-boot") }},
		{"boot marker without its boot ID", boot, func(e *HistoryEntry) { e.BootID = nil }},
		{"boot marker with an observation time", boot, func(e *HistoryEntry) { e.PreviousObservedAt = model.Pointer(historyStart) }},
		{"count outside a churn marker", marker, func(e *HistoryEntry) { e.Count = model.Pointer(1) }},
		{"negative count", churn, func(e *HistoryEntry) { e.Count = model.Pointer(-1) }},
		{"count on a reducer entry", project, func(e *HistoryEntry) { e.Count = model.Pointer(1) }},
		{"collector instance on a reducer entry", project, func(e *HistoryEntry) { e.CollectorInstance = model.Pointer("synthetic-instance") }},
		{"boot ID on a reducer entry", gap, func(e *HistoryEntry) { e.BootID = model.Pointer("synthetic-boot") }},
		{"resource without an entity", project, func(e *HistoryEntry) { e.EntityID = nil }},
		{"entity that is no opaque ID", project, func(e *HistoryEntry) { e.EntityID = model.Pointer("/fixture/private-root") }},
		{"resource with a reason", project, func(e *HistoryEntry) { e.Reason = model.Pointer(HistoryReasonUncertain) }},
		{"label of 121 code points", project, func(e *HistoryEntry) { e.Label = strings.Repeat("é", 121) }},
		{"label that is not UTF-8", project, func(e *HistoryEntry) { e.Label = "\xff" }},
		{"domain of another source", project, func(e *HistoryEntry) { e.Source = "native" }},
		{"added with a before", added, func(e *HistoryEntry) { e.Before = e.After }},
		{"added without an after", added, func(e *HistoryEntry) { e.After = nil }},
		{"removed with an after", listener, func(e *HistoryEntry) { e.After = e.Before }},
		{"state change without an after", project, func(e *HistoryEntry) { e.After = nil }},
		{"state change of a container", container, func(e *HistoryEntry) { e.Kind = HistoryKindStateChanged }},
		{"reported state change of a project", project, func(e *HistoryEntry) { e.Kind = HistoryKindReportedStateChanged }},
		{"gap with a marker reason", gap, func(e *HistoryEntry) { e.Reason = model.Pointer(HistoryReasonCollectorRestarted) }},
		{"gap without a reason", gap, func(e *HistoryEntry) { e.Reason = nil }},
		{"gap with a projection", gap, func(e *HistoryEntry) {
			e.After = &HistoryProjection{Coverage: &HistoryCoverageValue{Availability: model.OK, Freshness: model.Fresh}}
		}},
		{"gap with an entity", gap, func(e *HistoryEntry) { e.EntityID = model.Pointer(historyTestID("a")) }},
		{"gap in a resource domain", gap, func(e *HistoryEntry) { e.Domain = HistoryDomainProject }},
		{"baseline with a reason", baseline, func(e *HistoryEntry) { e.Reason = model.Pointer(HistoryReasonUncertain) }},
		{"coverage change without a before", coverage, func(e *HistoryEntry) { e.Before = nil }},
		{"shape of another domain", project, func(e *HistoryEntry) {
			e.Before = &HistoryProjection{Listener: &HistoryListenerValue{Port: 4317, Family: "IPv4", Protocol: "tcp"}}
		}},
		{"two shapes", project, func(e *HistoryEntry) {
			e.After.Listener = &HistoryListenerValue{Port: 4317, Family: "IPv4", Protocol: "tcp"}
		}},
		{"no shape", project, func(e *HistoryEntry) { e.After = &HistoryProjection{} }},
		{"unknown project state", project, func(e *HistoryEntry) { e.After.Project.State = "started" }},
		{"unknown listener family", listener, func(e *HistoryEntry) { e.Before.Listener.Family = "IPv5" }},
		{"listener port above the range", listener, func(e *HistoryEntry) { e.Before.Listener.Port = 65536 }},
		{"negative listener port", listener, func(e *HistoryEntry) { e.Before.Listener.Port = -1 }},
		{"unknown route mode", route, func(e *HistoryEntry) { e.After.Route.Mode = "ftp" }},
		{"route port above the range", route, func(e *HistoryEntry) { e.After.Route.Port = 65536 }},
		{"negative route port", route, func(e *HistoryEntry) { e.Before.Route.Port = -1 }},
		{"nil ports", container, func(e *HistoryEntry) { e.After.Container.Ports = nil }},
		{"nine ports", container, func(e *HistoryEntry) {
			e.After.Container.Ports = append(e.After.Container.Ports, e.After.Container.Ports[0])
		}},
		{"port count below the preview", container, func(e *HistoryEntry) { e.After.Container.PortCount = 7 }},
		{"port count above the container limit", container, func(e *HistoryEntry) { e.After.Container.PortCount = historyContainerPortLimit + 1 }},
		{"unknown container state", container, func(e *HistoryEntry) { e.Before.Container.State = model.Pointer("unlisted") }},
		{"port protocol", container, func(e *HistoryEntry) { e.After.Container.Ports[0].Protocol = "icmp" }},
		{"port number", container, func(e *HistoryEntry) { e.After.Container.Ports[0].PrivatePort = 0 }},
		{"public port number", container, func(e *HistoryEntry) { e.After.Container.Ports[0].PublicPort = model.Pointer(65536) }},
		{"bind address that is not canonical", container, func(e *HistoryEntry) { e.After.Container.Ports[0].BindAddress = model.Pointer("::FFFF:127.0.0.1") }},
		{"bind address that is a URL", container, func(e *HistoryEntry) {
			e.After.Container.Ports[0].BindAddress = model.Pointer("https://fixture.invalid/path")
		}},
		{"unknown availability", coverage, func(e *HistoryEntry) { e.After.Coverage.Availability = "broken" }},
		{"unknown freshness", coverage, func(e *HistoryEntry) { e.After.Coverage.Freshness = "unlisted" }},
		{"oversize coverage scope", coverage, func(e *HistoryEntry) { e.Before.Coverage.Scope = strings.Repeat("x", 121) }},
		{"oversize version", coverage, func(e *HistoryEntry) { e.Before.Coverage.Version = model.Pointer(strings.Repeat("x", 121)) }},
	} {
		entry := row.build()
		row.mutate(&entry)
		if entry.Validate() == nil {
			t.Fatalf("%s was accepted", row.name)
		}
	}
}

// Everything the reducer emits must pass the check the ledger applies before
// it writes a line and after it reads one.
func TestHistoryReducerEntriesValidate(t *testing.T) {
	reducer := NewHistoryReducer()
	seen := map[HistoryKind]bool{}
	observe := func(event HistoryEvent) {
		t.Helper()
		for _, entry := range reducer.Observe(event).Entries {
			if err := entry.Validate(); err != nil {
				t.Fatalf("%s %s: %v", entry.Source, entry.Kind, err)
			}
			seen[entry.Kind] = true
		}
	}
	process := model.Process{ID: historyTestID("1"), SourceID: "native", IdentityAuthoritative: true, DisplayLabel: model.Pointer("/fixture/private-tools/worker")}
	listener := func(id string, port int) Result {
		return Result{Processes: []model.Process{process}, Listeners: []model.Listener{{ID: historyTestID(id), SourceID: "native", ProcessID: model.Pointer(process.ID), Protocol: "tcp", Family: "IPv4", Port: port}}}
	}
	exposure := func(funnel bool) Result {
		return Result{Exposures: []model.Exposure{{ID: historyTestID("4"), SourceID: "tailscale", Host: "fixture.example", Port: 8443, ListenerMode: "https", Target: "http://private-target.invalid/full", Funnel: model.Pointer(funnel)}}}
	}
	ports := func(first int) []model.ContainerPort {
		rows := []model.ContainerPort{}
		for private := first; private < first+10; private++ {
			rows = append(rows, historyPort(private))
		}
		return rows
	}
	sample := historyTestID("a")
	observe(historyTestEvent("native", 2, 0, listener("2", 4317)))
	observe(historyTestEvent("native", 3, 1000, listener("3", 4318)))
	observe(historyTestEvent("tailscale", 2, 0, exposure(false)))
	observe(historyTestEvent("tailscale", 3, 1000, exposure(true)))
	observe(historyTestEvent("containers", 2, 0, Result{Containers: []model.Container{historyContainer(sample, "running", ports(80)...)}}))
	observe(historyTestEvent("containers", 3, 1000, Result{Containers: []model.Container{historyContainer(sample, "exited", ports(81)...)}}))
	observe(historyTestEvent("ddev", 2, 0, historyProjects(1, "paused")))
	partial := historyTestEvent("ddev", 3, 1000, historyProjects(1, "paused"))
	partial.State.Availability, partial.State.Complete = model.Partial, false
	observe(partial)
	observe(historyTestEvent("ddev", 4, 2000, historyProjects(0, "")))
	observe(historyTestEvent("ddev", 5, 3000, historyProjects(HistoryChangeLimit+1, "running")))
	for _, kind := range HistoryKinds() {
		if kind != HistoryKindMarker && !seen[kind] {
			t.Fatalf("the scenario never emitted %s", kind)
		}
	}
}

func TestHistoryValidTimeReadsTheYearInUTC(t *testing.T) {
	west, east := time.FixedZone("west", -2*3600), time.FixedZone("east", 3600)
	for _, row := range []struct {
		name string
		at   time.Time
		want bool
	}{
		{"local year 9999 that is year 10000 in UTC", time.Date(9999, 12, 31, 23, 0, 0, 0, west), false},
		{"local year 10000 that is year 9999 in UTC", time.Date(10000, 1, 1, 0, 30, 0, 0, east), true},
		{"local year 0 that is year -1 in UTC", time.Date(0, 1, 1, 0, 30, 0, 0, east), false},
		{"local year -1 that is year 0 in UTC", time.Date(-1, 12, 31, 23, 0, 0, 0, west), true},
		{"zero time", time.Time{}, false},
		{"ordinary time", historyStart, true},
	} {
		if got := historyValidTime(row.at); got != row.want {
			t.Fatalf("%s: got %v", row.name, got)
		}
	}
	// A time the check accepts must encode.
	event := historyTestEvent("ddev", 2, 0, historyProjects(0, ""))
	event.PublishedAt = time.Date(10000, 1, 1, 0, 30, 0, 0, east)
	entries := expectHistory(t, "publication in a zone", NewHistoryReducer().Observe(event), "baseline-established")
	if _, err := json.Marshal(entries[0]); err != nil || entries[0].Validate() != nil {
		t.Fatal("an accepted time did not encode", err)
	}
}

func TestHistoryProjectionDecodesOnlyThroughItsEntry(t *testing.T) {
	var projection HistoryProjection
	if json.Unmarshal([]byte(`{"state":"running"}`), &projection) == nil {
		t.Fatal("a projection was decoded without its domain")
	}
	if err := json.Unmarshal([]byte(`null`), &projection); err != nil {
		t.Fatal(err)
	}
	var holder struct {
		Value *HistoryProjection `json:"value"`
	}
	if json.Unmarshal([]byte(`{"value":{"port":4317,"family":"IPv4","protocol":"tcp"}}`), &holder) == nil {
		t.Fatal("a nested projection was decoded without its domain")
	}
	if err := json.Unmarshal([]byte(`{"value":null}`), &holder); err != nil || holder.Value != nil {
		t.Fatal("null must stay decodable", err)
	}
	// The entry decodes its projections itself and is unaffected.
	var entry HistoryEntry
	line := `{"sequence":7,"kind":"observed-added","domain":"project","source":"ddev","entityId":"` + historyTestID("a") + `","label":"sample","before":null,"after":{"state":"running"},` +
		`"reason":null,"count":null,"collectorInstance":null,"bootId":null,"observedAt":"2026-10-01T12:00:01Z","previousObservedAt":"2026-10-01T12:00:00Z","recordedAt":"2026-10-01T12:00:01.3Z"}`
	if err := json.Unmarshal([]byte(line), &entry); err != nil || entry.After == nil || entry.After.Project.State != "running" || entry.Validate() != nil {
		t.Fatal("an entry no longer decodes its projection", err)
	}
}

func TestHistoryReversedAndSameGenerationObservationOrder(t *testing.T) {
	shifted := historyTestEvent("ddev", 5, 10000, historyProjects(1, "paused"))
	shifted.State.ObservationTime = model.Pointer(historyAt(10000).Add(time.Nanosecond))
	// The retained generation without its observation time, as after a read
	// that discards the namespace.
	discarded := historyTestEvent("ddev", 5, 10000, Result{})
	discarded.State.ObservationTime, discarded.State.LastSuccess = nil, nil
	for _, row := range []struct {
		name     string
		exposing HistoryEvent
	}{
		{"reversed generation", historyTestEvent("ddev", 4, 11000, historyProjects(1, "paused"))},
		{"reversed time", historyTestEvent("ddev", 6, 9000, historyProjects(0, ""))},
		{"same generation changed time", shifted},
		{"same generation changed time and data", historyTestEvent("ddev", 5, 10001, historyProjects(1, "running"))},
		{"same generation without its observation", discarded},
	} {
		t.Run(row.name, func(t *testing.T) {
			exposing := row.exposing
			reducer := NewHistoryReducer()
			expectHistory(t, "baseline", reducer.Observe(historyTestEvent("ddev", 5, 10000, historyProjects(1, "paused"))), "baseline-established")
			entries := expectHistory(t, "exposing", reducer.Observe(exposing), "observation-gap:observation-order")
			if entry := entries[0]; entry.Before != nil || entry.After != nil || !entry.PreviousObservedAt.Equal(historyAt(10000)) {
				t.Fatal("gap entry carries projections or a wrong previous time", entry)
			}
			expectHistory(t, "repeated", reducer.Observe(exposing))
			expectHistory(t, "later eligible observation", reducer.Observe(historyTestEvent("ddev", 7, 12000, historyProjects(0, ""))), "baseline-established")
		})
	}
}

func TestHistoryRepeatedObservationReusesItsProjection(t *testing.T) {
	reducer := NewHistoryReducer()
	expectHistory(t, "baseline", reducer.Observe(historyTestEvent("ddev", 5, 10000, historyProjects(1, "paused"))), "baseline-established")
	// The Store never publishes one generation and time with two sets of
	// records, so the records of a repeating publication are not read again.
	expectHistory(t, "repeated generation and time", reducer.Observe(historyTestEvent("ddev", 5, 10000, historyProjects(1, "running"))))
	if source := reducer.sources["ddev"]; source.status != historyBaseline || source.records[0].project.State != "paused" {
		t.Fatal("a repeated observation was projected again")
	}
	expectHistory(t, "next generation", reducer.Observe(historyTestEvent("ddev", 6, 11000, historyProjects(1, "running"))), "state-changed")

	// The reused projection keeps its reason and its omitted count.
	foreign := historyProjects(1, "running")
	foreign.Projects[0].SourceID = "native"
	expectHistory(t, "invalid record", reducer.Observe(historyTestEvent("ddev", 7, 12000, foreign)), "observation-gap:invalid-metadata")
	expectHistory(t, "repeated invalid observation", reducer.Observe(historyTestEvent("ddev", 7, 12000, historyProjects(0, ""))))
	if source := reducer.sources["ddev"]; source.status != historyGap || source.reason != HistoryReasonInvalidMetadata || source.projection.reason != HistoryReasonInvalidMetadata {
		t.Fatal("the reused projection lost its reason")
	}
	listener := model.Listener{ID: historyTestID("2"), SourceID: "native", Protocol: "tcp", Family: "IPv4", Port: 4317}
	expectHistory(t, "unconfirmed first observation", reducer.Observe(historyTestEvent("native", 2, 0, Result{Listeners: []model.Listener{listener}})))
	expectHistory(t, "repeated unconfirmed observation", reducer.Observe(historyTestEvent("native", 2, 0, Result{})))
	if source := reducer.sources["native"]; source.status != historyWaiting || source.reason != HistoryReasonUnconfirmedListeners || source.projection.omitted != 1 {
		t.Fatal("the reused projection lost its omitted count")
	}

	// A changed engine scope at the retained generation and time is projected.
	sample := historyTestID("a")
	scoped := historyTestEvent("containers", 2, 0, Result{Containers: []model.Container{historyContainer(sample, "running")}})
	expectHistory(t, "scoped observation", reducer.Observe(scoped), "baseline-established")
	scoped.State.ObservationScopeID = model.Pointer(historyTestID("8"))
	expectHistory(t, "another engine scope", reducer.Observe(scoped), "observation-gap:engine-changed")
	if projection := reducer.sources["containers"].projection; projection.reason != HistoryReasonInvalidMetadata || *reducer.sources["containers"].projectionScope != historyTestID("8") {
		t.Fatal("the projection of another engine scope was reused")
	}
}

func TestHistoryFirstScopedContainerObservationIsTheSilentBarrier(t *testing.T) {
	first, second := historyTestID("a"), historyTestID("b")
	reducer := NewHistoryReducer()
	// The Store's first publication: no observation and no engine scope.
	initializing := historyTestEvent("containers", 0, 0, Result{})
	initializing.State.Availability, initializing.State.Freshness, initializing.State.Complete = model.Initializing, model.Unknown, false
	initializing.State.LastSuccess, initializing.State.ObservationTime, initializing.State.ObservationScopeID = nil, nil, nil
	expectHistory(t, "initializing publication", reducer.Observe(initializing))

	exposing := historyTestEvent("containers", 2, 1000, Result{Containers: []model.Container{historyContainer(first, "running")}})
	expectHistory(t, "first scoped observation", reducer.Observe(exposing), "coverage-changed")
	if source := reducer.sources["containers"]; source.status != historyWaiting || source.reason != HistoryReasonEngineChanged || source.barrier != 2 || source.recordsKnown {
		t.Fatal("the first scoped observation is not the silent barrier")
	}
	expectHistory(t, "the exposing observation again", reducer.Observe(exposing))

	differing := Result{Containers: []model.Container{historyContainer(first, "running"), historyContainer(second, "exited")}}
	baseline := expectHistory(t, "second scoped observation", reducer.Observe(historyTestEvent("containers", 3, 2000, differing)), "baseline-established")
	if entry := baseline[0]; entry.PreviousObservedAt != nil || !entry.ObservedAt.Equal(historyAt(2000)) || entry.Before != nil || entry.After != nil {
		t.Fatal("baseline entry claims more than a baseline", entry)
	}
	if source := reducer.sources["containers"]; source.status != historyBaseline || len(source.records) != 2 {
		t.Fatal("the second scoped observation is not the baseline")
	}

	changed := expectHistory(t, "third scoped observation", reducer.Observe(historyTestEvent("containers", 4, 3000, Result{Containers: []model.Container{historyContainer(first, "exited")}})),
		"reported-state-changed", "observed-removed")
	for _, entry := range changed {
		if !entry.PreviousObservedAt.Equal(historyAt(2000)) || !entry.ObservedAt.Equal(historyAt(3000)) {
			t.Fatal("a change is not dated against the baseline", entry)
		}
	}
	if *changed[0].EntityID != first || *changed[1].EntityID != second {
		t.Fatal("changed entities", *changed[0].EntityID, *changed[1].EntityID)
	}
}

func TestHistoryObservationGapAtTTLBoundary(t *testing.T) {
	reducer := NewHistoryReducer()
	reducer.Observe(historyTestEvent("ddev", 2, 0, historyProjects(1, "paused")))
	expectHistory(t, "one millisecond inside the previous TTL", reducer.Observe(historyTestEvent("ddev", 3, 89999, historyProjects(0, ""))), "observed-removed")

	reducer = NewHistoryReducer()
	reducer.Observe(historyTestEvent("ddev", 2, 0, historyProjects(1, "paused")))
	exposing := historyTestEvent("ddev", 3, 90000, historyProjects(0, ""))
	entries := expectHistory(t, "advance equal to the previous TTL", reducer.Observe(exposing), "observation-gap:observation-gap")
	if !entries[0].PreviousObservedAt.Equal(historyStart) || !entries[0].ObservedAt.Equal(historyAt(90000)) {
		t.Fatal("gap entry times", entries[0])
	}
	expectHistory(t, "the exposing observation is the barrier", reducer.Observe(exposing))
	expectHistory(t, "later observation", reducer.Observe(historyTestEvent("ddev", 4, 91000, historyProjects(0, ""))), "baseline-established")
}

func TestHistoryChangeLimit(t *testing.T) {
	reducer := NewHistoryReducer()
	reducer.Observe(historyTestEvent("ddev", 2, 0, historyProjects(0, "")))
	exposing := historyTestEvent("ddev", 3, 1000, historyProjects(HistoryChangeLimit+1, "running"))
	exposing.PublishedAt = historyAt(1500)
	result := reducer.Observe(exposing)
	entries := expectHistory(t, "one more than the limit", result, "observation-gap:change-limit")
	if result.Discarded != HistoryChangeLimit+1 {
		t.Fatalf("discarded %d entries, want %d", result.Discarded, HistoryChangeLimit+1)
	}
	entry := entries[0]
	if entry.Domain != HistoryDomainSourceCoverage || !entry.RecordedAt.Equal(historyAt(1500)) || !entry.PreviousObservedAt.Equal(historyStart) || !entry.ObservedAt.Equal(historyAt(1000)) ||
		entry.Count != nil || entry.CollectorInstance != nil || entry.BootID != nil || entry.Before != nil || entry.After != nil || entry.EntityID != nil {
		t.Fatal("change-limit gap entry", entry)
	}
	expectHistory(t, "the exposing observation is the barrier", reducer.Observe(exposing))
	expectHistory(t, "later observation", reducer.Observe(historyTestEvent("ddev", 4, 2000, historyProjects(HistoryChangeLimit+1, "running"))), "baseline-established")
	removed := reducer.Observe(historyTestEvent("ddev", 5, 3000, historyProjects(1, "running")))
	if len(removed.Entries) != HistoryChangeLimit || removed.Discarded != 0 || slices.ContainsFunc(removed.Entries, func(entry HistoryEntry) bool { return entry.Kind != HistoryKindObservedRemoved }) {
		t.Fatalf("exactly the limit must be written, got %d entries and %d discarded", len(removed.Entries), removed.Discarded)
	}

	// A container can change twice. The count runs past the limit after the
	// entries stop being built.
	rows := func(state string, private int) Result {
		containers := make([]model.Container, 300)
		for i := range containers {
			containers[i] = historyContainer(fmt.Sprintf("%064x", i+1), state, historyPort(private))
		}
		return Result{Containers: containers}
	}
	reducer = NewHistoryReducer()
	expectHistory(t, "container baseline", reducer.Observe(historyTestEvent("containers", 2, 0, rows("running", 80))), "baseline-established")
	result = reducer.Observe(historyTestEvent("containers", 3, 1000, rows("exited", 81)))
	expectHistory(t, "two changes per container", result, "observation-gap:change-limit")
	if result.Discarded != 600 {
		t.Fatalf("discarded %d entries, want 600", result.Discarded)
	}
}

func TestHistoryWaitingInGapSuppressionAndUnchangedCoverage(t *testing.T) {
	reducer := NewHistoryReducer()
	partial := historyTestEvent("ddev", 2, 0, historyProjects(1, "paused"))
	partial.State.Availability, partial.State.Complete = model.Partial, false
	expectHistory(t, "first observation is partial", reducer.Observe(partial))
	if reducer.sources["ddev"].status != historyWaiting || reducer.sources["ddev"].reason != HistoryReasonSourceNotReady {
		t.Fatal("a waiting source left waiting or lost its reason")
	}
	partial = historyTestEvent("ddev", 3, 1000, historyProjects(1, "paused"))
	partial.State.Availability, partial.State.Complete = model.Partial, false
	expectHistory(t, "second partial observation", reducer.Observe(partial))
	expectHistory(t, "eligible at the exposing generation", reducer.Observe(historyTestEvent("ddev", 3, 1000, historyProjects(1, "paused"))), "coverage-changed")
	expectHistory(t, "later eligible observation", reducer.Observe(historyTestEvent("ddev", 4, 2000, historyProjects(1, "paused"))), "baseline-established")

	// A publication at the TTL boundary turns the source stale. An apply and
	// a Refresh then publish the same tuple at different times.
	stale := historyTestEvent("ddev", 4, 2000, historyProjects(1, "paused"))
	stale.State.Freshness, stale.PublishedAt = model.Stale, historyAt(92000)
	entries := expectHistory(t, "stale at the boundary", reducer.Observe(stale), "coverage-changed", "observation-gap:not-fresh")
	if before, after := entries[0].Before.Coverage, entries[0].After.Coverage; before.Freshness != model.Fresh || after.Freshness != model.Stale || after.Scope != "synthetic-scope" || after.Version != nil || !after.Complete || after.Availability != model.OK {
		t.Fatal("coverage tuple", before, after)
	}
	for _, millis := range []int64{92200, 93000, 180000} {
		stale.PublishedAt = historyAt(millis)
		expectHistory(t, "unchanged tuple inside the gap", reducer.Observe(stale))
	}
	failed := stale
	failed.State.Availability, failed.State.Complete = model.Unavailable, false
	expectHistory(t, "another reason inside the gap", reducer.Observe(failed), "coverage-changed")
	failed.PublishedAt = historyAt(181000)
	expectHistory(t, "unchanged failure", reducer.Observe(failed))
	if reducer.sources["ddev"].reason != HistoryReasonSourceNotReady {
		t.Fatal("the suppressed reason was not kept")
	}
	// The recovering read is also a TTL-sized observation gap, which stays
	// silent inside the gap and moves the barrier.
	expectHistory(t, "recovery exposes an observation gap", reducer.Observe(historyTestEvent("ddev", 5, 182000, historyProjects(0, ""))), "coverage-changed")
	if reducer.sources["ddev"].reason != HistoryReasonObservationGap {
		t.Fatal("the TTL-sized advance was not recognised")
	}
	expectHistory(t, "later observation", reducer.Observe(historyTestEvent("ddev", 6, 183000, historyProjects(0, ""))), "baseline-established")
}

func TestHistoryInvalidatedFlagAndEpochChange(t *testing.T) {
	reducer := NewHistoryReducer()
	reducer.Observe(historyTestEvent("ddev", 2, 0, historyProjects(1, "paused")))
	refreshed := historyTestEvent("ddev", 2, 0, historyProjects(1, "paused"))
	refreshed.Invalidated, refreshed.Epoch, refreshed.State.Freshness, refreshed.PublishedAt = true, 1, model.Stale, historyAt(1000)
	expectHistory(t, "discontinuity", reducer.Observe(refreshed), "coverage-changed", "observation-gap:uncertain")
	inFlight := historyTestEvent("ddev", 3, 2000, historyProjects(0, ""))
	inFlight.Invalidated, inFlight.Epoch, inFlight.State.Freshness = true, 1, model.Stale
	expectHistory(t, "result of an attempt from before the discontinuity", reducer.Observe(inFlight))
	certain := historyTestEvent("ddev", 3, 2000, historyProjects(0, ""))
	certain.Epoch = 1
	expectHistory(t, "the invalidated observation cannot recover", reducer.Observe(certain), "coverage-changed")
	certain = historyTestEvent("ddev", 4, 3000, historyProjects(0, ""))
	certain.Epoch = 1
	expectHistory(t, "later observation", reducer.Observe(certain), "baseline-established")

	reducer = NewHistoryReducer()
	first := historyTestEvent("ddev", 2, 0, historyProjects(1, "paused"))
	first.Epoch = 4
	reducer.Observe(first)
	jumped := historyTestEvent("ddev", 3, 1000, historyProjects(0, ""))
	jumped.Epoch = 5
	expectHistory(t, "epoch change without the flag", reducer.Observe(jumped), "observation-gap:uncertain")
	jumped = historyTestEvent("ddev", 4, 2000, historyProjects(0, ""))
	jumped.Epoch = 5
	expectHistory(t, "later observation in the new epoch", reducer.Observe(jumped), "baseline-established")
}

func TestHistorySourceChangedComparesExactKeys(t *testing.T) {
	reducer := NewHistoryReducer()
	first := historyTestEvent("ddev", 2, 0, historyProjects(1, "paused"))
	first.State.Coverage = strings.Repeat("\x00", 20) + "first"
	reducer.Observe(first)
	next := historyTestEvent("ddev", 3, 1000, historyProjects(0, ""))
	next.State.Coverage = strings.Repeat("\x00", 20) + "second"
	// Both scopes escape to the same 120 display characters.
	expectHistory(t, "scope change hidden by the display cut", reducer.Observe(next), "observation-gap:source-changed")
	next = historyTestEvent("ddev", 4, 2000, historyProjects(0, ""))
	next.State.Coverage = strings.Repeat("\x00", 20) + "second"
	expectHistory(t, "later observation", reducer.Observe(next), "baseline-established")
	next = historyTestEvent("ddev", 5, 3000, historyProjects(0, ""))
	next.State.Coverage, next.State.Version = strings.Repeat("\x00", 20)+"second", model.Pointer("2.0")
	expectHistory(t, "version change", reducer.Observe(next), "coverage-changed", "observation-gap:source-changed")
}

func TestHistoryInvalidMetadata(t *testing.T) {
	sample := historyTestID("a")
	unencodable := time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name   string
		mutate func(*HistoryEvent)
	}{
		{"zero TTL", func(event *HistoryEvent) { event.State.TTLMillis = 0 }},
		{"unsafe generation", func(event *HistoryEvent) { event.State.ObservationGeneration = 1 << 53 }},
		{"oversize coverage", func(event *HistoryEvent) { event.State.Coverage = strings.Repeat("x", 121) }},
		{"oversize version", func(event *HistoryEvent) { event.State.Version = model.Pointer(strings.Repeat("x", 121)) }},
		{"accepted without scope", func(event *HistoryEvent) { event.State.ObservationScopeID = nil }},
		{"malformed scope", func(event *HistoryEvent) { event.State.ObservationScopeID = model.Pointer(strings.Repeat("E", 64)) }},
		{"unencodable observation time", func(event *HistoryEvent) { event.State.ObservationTime = &unencodable }},
		{"record ID", func(event *HistoryEvent) { event.Records.Containers[0].ID = "not-opaque" }},
		{"record source", func(event *HistoryEvent) { event.Records.Containers[0].SourceID = "native" }},
		{"duplicate record", func(event *HistoryEvent) {
			event.Records.Containers = append(event.Records.Containers, event.Records.Containers[0])
		}},
		{"engine mismatch", func(event *HistoryEvent) { event.Records.Containers[0].EngineID = historyTestID("8") }},
		{"unknown state", func(event *HistoryEvent) { event.Records.Containers[0].State = model.Pointer("unlisted") }},
		{"private port", func(event *HistoryEvent) { event.Records.Containers[0].Ports[0].PrivatePort = 0 }},
		{"public port", func(event *HistoryEvent) { event.Records.Containers[0].Ports[0].PublicPort = model.Pointer(65536) }},
		{"protocol", func(event *HistoryEvent) { event.Records.Containers[0].Ports[0].Protocol = "icmp" }},
		{"zoned bind address", func(event *HistoryEvent) {
			event.Records.Containers[0].Ports[0].BindAddress = model.Pointer("fe80::1%fixture0")
		}},
		{"leading zero octet", func(event *HistoryEvent) {
			event.Records.Containers[0].Ports[0].BindAddress = model.Pointer("01.2.3.4")
		}},
		{"host name as bind", func(event *HistoryEvent) {
			event.Records.Containers[0].Ports[0].BindAddress = model.Pointer("fixture-host")
		}},
		{"more than 256 ports", func(event *HistoryEvent) {
			event.Records.Containers[0].Ports = slices.Repeat([]model.ContainerPort{historyPort(80)}, 257)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			reducer := NewHistoryReducer()
			reducer.Observe(historyTestEvent("containers", 2, 0, Result{Containers: []model.Container{historyContainer(sample, "running", historyPort(80))}}))
			event := historyTestEvent("containers", 3, 1000, Result{Containers: []model.Container{historyContainer(sample, "dead", historyPort(81))}})
			row.mutate(&event)
			gaps := 0
			for _, entry := range reducer.Observe(event).Entries {
				switch {
				case entry.Kind == HistoryKindObservationGap && *entry.Reason == HistoryReasonInvalidMetadata:
					gaps++
				case entry.Kind != HistoryKindCoverageChanged:
					t.Fatal("invalid metadata produced a claim", entry)
				}
			}
			if gaps != 1 || reducer.sources["containers"].status != historyGap {
				t.Fatalf("want one invalid-metadata gap, got %d", gaps)
			}
			// A restored coverage tuple may precede the new baseline.
			later := reducer.Observe(historyTestEvent("containers", 9, 2000, Result{Containers: []model.Container{historyContainer(sample, "dead", historyPort(81))}})).Entries
			if len(later) == 0 || later[len(later)-1].Kind != HistoryKindBaselineEstablished || slices.ContainsFunc(later, func(entry HistoryEntry) bool { return entry.Domain != HistoryDomainSourceCoverage }) {
				t.Fatal("a later valid observation must rebaseline without claims", historyShape(later))
			}
		})
	}
}

func TestHistoryInvalidPublicationTimeWritesNoEntry(t *testing.T) {
	for _, published := range []time.Time{{}, time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)} {
		reducer := NewHistoryReducer()
		reducer.Observe(historyTestEvent("ddev", 2, 0, historyProjects(1, "paused")))
		// With a valid time this publication writes a coverage change and a gap.
		event := historyTestEvent("ddev", 3, 1000, historyProjects(0, ""))
		event.State.Availability, event.State.Complete, event.PublishedAt = model.Partial, false, published
		if result := reducer.Observe(event); result.Entries != nil || result.Discarded != 0 {
			t.Fatal("an entry was dated with an invalid publication time", historyShape(result.Entries))
		}
		if source := reducer.sources["ddev"]; source.status != historyGap || source.reason != HistoryReasonInvalidMetadata || source.barrier != 3 {
			t.Fatal("the source did not move behind the barrier")
		}
		expectHistory(t, "the exposing generation cannot recover", reducer.Observe(historyTestEvent("ddev", 3, 1000, historyProjects(0, ""))), "coverage-changed")
		expectHistory(t, "later observation", reducer.Observe(historyTestEvent("ddev", 4, 2000, historyProjects(0, ""))), "baseline-established")
	}
}

func TestHistoryRecordAndPortBudgets(t *testing.T) {
	reducer := NewHistoryReducer()
	expectHistory(t, "ten thousand records", reducer.Observe(historyTestEvent("ddev", 2, 0, historyProjects(historyRecordLimit, "running"))), "baseline-established")
	expectHistory(t, "one record more", reducer.Observe(historyTestEvent("ddev", 3, 1000, historyProjects(historyRecordLimit+1, "running"))), "observation-gap:record-limit")
	if len(reducer.sources["ddev"].records) > historyRecordLimit {
		t.Fatal("the baseline grew past its budget")
	}
	expectHistory(t, "later bounded observation", reducer.Observe(historyTestEvent("ddev", 4, 2000, historyProjects(0, ""))), "baseline-established")

	volume := func(extra int) Result {
		rows := make([]model.Container, 40)
		for i := range rows {
			// Duplicate mappings count toward the input budget.
			rows[i] = historyContainer(fmt.Sprintf("%064x", i), "running", slices.Repeat([]model.ContainerPort{historyPort(80)}, 250)...)
		}
		rows[39].Ports = append(rows[39].Ports, slices.Repeat([]model.ContainerPort{historyPort(80)}, extra)...)
		return Result{Containers: rows}
	}
	reducer = NewHistoryReducer()
	expectHistory(t, "ten thousand input ports", reducer.Observe(historyTestEvent("containers", 2, 0, volume(0))), "baseline-established")
	if ports := reducer.sources["containers"].records[0].ports; len(ports) != 1 {
		t.Fatalf("duplicates were kept: %d tuples", len(ports))
	}
	expectHistory(t, "one input port more", reducer.Observe(historyTestEvent("containers", 3, 1000, volume(1))), "observation-gap:port-limit")
	expectHistory(t, "later bounded observation", reducer.Observe(historyTestEvent("containers", 4, 2000, Result{})), "baseline-established")
}

func TestHistoryLabelBoundsWithMultiByteInput(t *testing.T) {
	if got := historyLabel(strings.Repeat("😀", 121)); got != strings.Repeat("😀", 120) {
		t.Fatal("a label is cut at 120 code points, not UTF-16 units or bytes")
	}
	if got := historyLabel("\u202e" + strings.Repeat("é", 200)); got != `\u202E`+strings.Repeat("é", 114) || utf8.RuneCountInString(got) != 120 {
		t.Fatal("the cut follows escaping", got)
	}
	if got, want := historySafe("a\x00b\u034fc\u2028d\u2029e\U000E0001f\u200bg\x7f<&>"), `a\u0000b\u034Fc\u2028d\u2029e\u{E0001}f\u200Bg\u007F<&>`; got != want {
		t.Fatalf("escaping: got %s, want %s", got, want)
	}
	for _, value := range []string{"", strings.Repeat("😀", 60), strings.Repeat("é", 120)} {
		if !historyBounded(value) {
			t.Fatalf("bounded counts UTF-16 code units: %d bytes are within 120 units", len(value))
		}
	}
	for _, value := range []string{strings.Repeat("😀", 60) + "x", strings.Repeat("é", 121)} {
		if historyBounded(value) {
			t.Fatalf("bounded counts UTF-16 code units: %d bytes exceed 120 units", len(value))
		}
	}
	for _, row := range []struct {
		value *string
		want  string
	}{
		{nil, "Fallback"}, {model.Pointer(""), "Fallback"}, {model.Pointer("/fixture/tools/server"), "server"},
		{model.Pointer(`C:\fixture\tools\server.exe`), "server.exe"}, {model.Pointer("fixture/trailing/"), "Fallback"},
		{model.Pointer("https://fixture.invalid/full/path"), "Fallback"}, {model.Pointer("HTTP://fixture.invalid"), "Fallback"},
		{model.Pointer("a+b.c-d://fixture"), "Fallback"}, {model.Pointer("1http://fixture"), "fixture"}, {model.Pointer("plain name"), "plain name"},
	} {
		if got := historyShortName(row.value, "Fallback"); got != row.want {
			t.Fatalf("short name: got %q, want %q", got, row.want)
		}
	}

	reducer := NewHistoryReducer()
	exposure := func(id, host string) model.Exposure {
		return model.Exposure{ID: historyTestID(id), SourceID: "tailscale", Host: host, Port: 443, ListenerMode: "https", Target: "http://private-target.invalid/full", Funnel: model.Pointer(false)}
	}
	reducer.Observe(historyTestEvent("tailscale", 2, 0, Result{Exposures: []model.Exposure{
		exposure("4", "https://fixture.invalid/route"), exposure("1", strings.Repeat("a", 120)), exposure("2", strings.Repeat("a", 121)), exposure("3", "[fd7a::1]")}}))
	labels := []string{}
	for _, record := range reducer.sources["tailscale"].records {
		labels = append(labels, record.label)
	}
	if want := []string{strings.Repeat("a", 120), "Configured route (port 443)", "[fd7a::1] (port 443)", "Configured route (port 443)"}; !slices.Equal(labels, want) {
		t.Fatal("route labels", labels)
	}

	process := model.Process{ID: historyTestID("1"), SourceID: "native", IdentityAuthoritative: true, DisplayLabel: model.Pointer("/fixture/private-tools/worker"), CWD: model.Pointer("/fixture/private-directory")}
	listener := func(id string, name *string, port int) model.Listener {
		return model.Listener{ID: historyTestID(id), SourceID: "native", ProcessID: model.Pointer(process.ID), ReportedName: name, Protocol: "tcp", Family: "IPv4", Address: "127.0.0.1", Port: port}
	}
	reducer.Observe(historyTestEvent("native", 2, 0, Result{Processes: []model.Process{process}, Listeners: []model.Listener{
		listener("2", nil, 4317), listener("3", model.Pointer(""), 4318), listener("4", model.Pointer("https://fixture.invalid/private-url"), 4319), listener("5", model.Pointer("reported"), 4320)}}))
	labels = labels[:0]
	for _, record := range reducer.sources["native"].records {
		labels = append(labels, record.label)
	}
	if want := []string{"worker (port 4317)", "worker (port 4318)", "Listener (port 4319)", "reported (port 4320)"}; !slices.Equal(labels, want) {
		t.Fatal("listener labels", labels)
	}
}

func TestHistoryCanonicalBindAddresses(t *testing.T) {
	for _, pair := range [][2]string{
		{"127.0.0.1", "127.0.0.1"},
		{"0.0.0.0", "0.0.0.0"},
		{"::", "::"},
		{"::1", "::1"},
		{"2001:0DB8:0000:0000:0000:0000:0000:0001", "2001:db8::1"},
		{"::FFFF:127.0.0.1", "::ffff:127.0.0.1"},
		{"0:0:0:0:0:ffff:7f00:1", "::ffff:127.0.0.1"},
		{"::ffff:0:0", "::ffff:0.0.0.0"},
		{"64:ff9b::192.0.2.1", "64:ff9b::c000:201"},
	} {
		got, valid := historyCanonicalBind(&pair[0])
		if !valid || got == nil || *got != pair[1] {
			t.Fatalf("%s: got %v, want %s", pair[0], got, pair[1])
		}
	}
	if got, valid := historyCanonicalBind(nil); !valid || got != nil {
		t.Fatal("an unknown bind address stays unknown")
	}
	for _, input := range []string{"", "fe80::1%fixture0", "fe80::1%", "01.2.3.4", "::ffff:01.2.3.4", "1.2.3", "1.2.3.4:5", "fixture-host", "https://fixture.invalid/path", strings.Repeat("0", 61) + "::1"} {
		if got, valid := historyCanonicalBind(&input); valid || got != nil {
			t.Fatalf("%q was accepted", input)
		}
	}
}

func TestHistoryContainerStatesMappingsAndPreview(t *testing.T) {
	sample := historyTestID("a")
	ports := func(last int) []model.ContainerPort {
		rows := []model.ContainerPort{}
		for private := 89; private >= 80; private-- {
			rows = append(rows, historyPort(private))
		}
		*rows[0].PublicPort = last
		return rows
	}
	observe := func(reducer *HistoryReducer, generation uint64, state *string, last int) HistoryResult {
		row := historyContainer(sample, "running", ports(last)...)
		row.State = state
		return reducer.Observe(historyTestEvent("containers", generation, int64(generation)*1000, Result{Containers: []model.Container{row}}))
	}
	reducer := NewHistoryReducer()
	observe(reducer, 2, model.Pointer("running"), 10089)
	entries := expectHistory(t, "state and mapping change", observe(reducer, 3, model.Pointer("exited"), 10090), "reported-state-changed", "port-mappings-changed")
	for _, entry := range entries {
		for _, side := range []*HistoryContainerValue{entry.Before.Container, entry.After.Container} {
			if len(side.Ports) != 8 || side.PortCount != 10 || !side.PortsTruncated || side.Ports[0].PrivatePort != 80 || side.Ports[7].PrivatePort != 87 {
				t.Fatal("preview is not eight sorted tuples with the total count", side)
			}
		}
		if entry.Label != "sample" || *entry.EntityID != sample || *entry.Before.Container.State != "running" || *entry.After.Container.State != "exited" {
			t.Fatal("container entry", entry)
		}
	}
	*entries[0].After.Container.Ports[0].PublicPort = 1
	if *entries[1].After.Container.Ports[0].PublicPort != 10080 || *reducer.sources["containers"].records[0].ports[0].PublicPort != 10080 {
		t.Fatal("entries share port tuples with each other or the baseline")
	}
	expectHistory(t, "unknown state", observe(reducer, 4, nil, 10090))
	expectHistory(t, "known after unknown", observe(reducer, 5, model.Pointer("running"), 10090))
	expectHistory(t, "two known states", observe(reducer, 6, model.Pointer("dead"), 10090), "reported-state-changed")
}

func TestHistoryUnconfirmedListenersNeverClaimRemoval(t *testing.T) {
	process := model.Process{ID: historyTestID("1"), SourceID: "native", IdentityAuthoritative: true, DisplayLabel: model.Pointer("worker")}
	listener := model.Listener{ID: historyTestID("2"), SourceID: "native", ProcessID: model.Pointer(process.ID), Protocol: "tcp", Family: "IPv4", Port: 4317}
	reducer := NewHistoryReducer()
	reducer.Observe(historyTestEvent("native", 2, 0, Result{Processes: []model.Process{process}, Listeners: []model.Listener{listener}}))
	unconfirmed := process
	unconfirmed.IdentityAuthoritative = false
	expectHistory(t, "identity lost", reducer.Observe(historyTestEvent("native", 3, 1000, Result{Processes: []model.Process{unconfirmed}, Listeners: []model.Listener{listener}})), "observation-gap:unconfirmed-listeners")
	orphan := listener
	orphan.ProcessID = nil
	expectHistory(t, "still unconfirmed", reducer.Observe(historyTestEvent("native", 4, 2000, Result{Listeners: []model.Listener{orphan}})))
	expectHistory(t, "confirmed again", reducer.Observe(historyTestEvent("native", 5, 3000, Result{Processes: []model.Process{process}, Listeners: []model.Listener{listener}})), "baseline-established")
}

func TestHistoryBarrierAndClosedSets(t *testing.T) {
	reducer := NewHistoryReducer()
	reducer.Observe(historyTestEvent("ddev", 2, 0, historyProjects(1, "paused")))
	reducer.Barrier("ddev")
	reducer.Barrier("launchd-definitions")
	expectHistory(t, "retained generation behind the barrier", reducer.Observe(historyTestEvent("ddev", 2, 0, historyProjects(1, "paused"))))
	expectHistory(t, "later observation", reducer.Observe(historyTestEvent("ddev", 3, 1000, historyProjects(0, ""))), "baseline-established")
	for _, id := range []string{"launchd-definitions", "launchd-runtime", "launchd-disabled", ""} {
		if result := reducer.Observe(historyTestEvent(id, 2, 0, Result{})); result.Entries != nil || result.Discarded != 0 {
			t.Fatal("a source outside history produced entries", id)
		}
	}
	var zero HistoryReducer
	expectHistory(t, "zero value", zero.Observe(historyTestEvent("native", 2, 0, Result{})), "baseline-established")

	if !slices.Equal(HistorySourceIDs(), []string{"native", "tailscale", "ddev", "containers"}) {
		t.Fatal("history sources", HistorySourceIDs())
	}
	if len(HistoryKinds()) != 9 || len(HistoryDomains()) != 5 || len(HistoryReducerReasons()) != 12 || len(HistoryMarkerReasons()) != 7 || len(HistoryReasons()) != 19 {
		t.Fatal("closed sets changed size")
	}
	for _, reason := range []HistoryReason{"identity-limit", "awaiting-observation", "awaiting-newer", ""} {
		if reason.Valid() {
			t.Fatal("a browser-only reason is on the wire", reason)
		}
	}
	if !HistoryKindMarker.Valid() || !HistoryDomainSourceCoverage.Valid() || !HistoryReasonChangeLimit.Valid() || HistoryKind("unlisted").Valid() || HistoryDomain("unlisted").Valid() {
		t.Fatal("closed set membership")
	}
}

// Records that repeat in order at a new generation are compared without an
// index, with the result the index gives.
func TestHistoryRepeatedRecordsAtANewGeneration(t *testing.T) {
	reducer := NewHistoryReducer()
	expectHistory(t, "baseline", reducer.Observe(historyTestEvent("ddev", 2, 0, historyProjects(3, "paused"))), "baseline-established")
	expectHistory(t, "the same records", reducer.Observe(historyTestEvent("ddev", 3, 1000, historyProjects(3, "paused"))))
	if source := reducer.sources["ddev"]; source.status != historyTracking || source.recordsGeneration != 3 || !source.observedAt.Equal(historyAt(1000)) {
		t.Fatal("an unchanged observation did not advance the baseline")
	}
	renamed := historyProjects(3, "paused")
	renamed.Projects[1].Name = "renamed"
	expectHistory(t, "a label alone is no change", reducer.Observe(historyTestEvent("ddev", 4, 2000, renamed)))
	if reducer.sources["ddev"].records[1].label != "renamed" {
		t.Fatal("the baseline kept an old label")
	}
	changed := historyProjects(3, "paused")
	changed.Projects[2].State = "running"
	entries := expectHistory(t, "one value differs", reducer.Observe(historyTestEvent("ddev", 5, 3000, changed)), "state-changed")
	if entry := entries[0]; *entry.EntityID != fmt.Sprintf("%064x", 3) || entry.Label != "project-2" || entry.Before.Project.State != "paused" || entry.After.Project.State != "running" ||
		!entry.PreviousObservedAt.Equal(historyAt(2000)) || !entry.ObservedAt.Equal(historyAt(3000)) {
		t.Fatal("the change after repeated records", entry)
	}
	expectHistory(t, "one record fewer", reducer.Observe(historyTestEvent("ddev", 6, 4000, historyProjects(2, "paused"))), "observed-removed")
}

func TestHistorySafeKeepsPlainTextAndReplacesInvalidBytes(t *testing.T) {
	for _, value := range []string{"", "worker (port 4317)", "é😀 <&>"} {
		if got := historySafe(value); got != value {
			t.Fatalf("plain text changed: got %q, want %q", got, value)
		}
	}
	// An invalid byte becomes U+FFFD, as it did before plain text was returned
	// without a copy, and a real U+FFFD stays.
	if got, want := historySafe("a\xffb�c"), "a�b�c"; got != want {
		t.Fatalf("invalid bytes: got %q, want %q", got, want)
	}
	if got, want := historySafe("a\xff\x00"), "a�\\u0000"; got != want {
		t.Fatalf("invalid bytes beside a control: got %q, want %q", got, want)
	}
}

// One native observation of an idle host: a new generation that repeats the
// records of the last one. At the native interval of five seconds this is the
// reducer's recurring work, so its time per operation divided by five seconds
// is the share of a core the ledger's observer needs at idle.
func BenchmarkHistoryNativeGenerationAtIdle(b *testing.B) {
	const processes, listeners = 800, 300
	records := Result{}
	for i := range processes {
		records.Processes = append(records.Processes, model.Process{ID: fmt.Sprintf("%064x", 0x100000+i), SourceID: "native", IdentityAuthoritative: true,
			DisplayLabel: model.Pointer(fmt.Sprintf("/fixture/tools/worker-%d", i))})
	}
	for i := range listeners {
		records.Listeners = append(records.Listeners, model.Listener{ID: fmt.Sprintf("%064x", 0x200000+i), SourceID: "native", ProcessID: model.Pointer(records.Processes[i].ID),
			Protocol: "tcp", Family: "IPv4", Address: "127.0.0.1", Port: 1024 + i})
	}
	reducer := NewHistoryReducer()
	reducer.Observe(historyTestEvent("native", 2, 0, records))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		generation := uint64(i) + 3
		if result := reducer.Observe(historyTestEvent("native", generation, int64(generation)*1000, records)); len(result.Entries) != 0 || reducer.sources["native"].status != historyTracking {
			b.Fatal("a repeated observation wrote entries or left tracking")
		}
	}
}
