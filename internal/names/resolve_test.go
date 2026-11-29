package names

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/model"
)

// Everything below is authored: no snapshot comes from a collector or a host.
var resolveAt = time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)

func testResolver() *Resolver {
	return NewResolver(model.NewIdentity("synthetic-host", [32]byte{7}))
}

func hexID(char string) string { return strings.Repeat(char, 64) }

func definition(id, fileName, label string) model.LaunchdDefinition {
	return model.LaunchdDefinition{ID: id, SourceID: "launchd-definitions", DefinitionPresent: model.Pointer(true), FileName: model.Pointer(fileName), ParseStatus: "parsed",
		LaunchdDeclaration: model.LaunchdDeclaration{Label: model.Pointer(label), Issues: []string{}}, ObservedAt: resolveAt}
}

func route(id, host string, port int, target string) model.Exposure {
	return model.Exposure{ID: id, SourceID: "tailscale", Scope: "node", ScopeID: "node", Host: host, Port: port, Mount: "/", ListenerMode: "https", TargetType: "http-proxy", Target: target, Funnel: model.Pointer(false), Supported: true, ObservedAt: resolveAt}
}

func freshSource(id string) model.SourceState {
	return model.SourceState{ID: id, Availability: model.OK, Freshness: model.Fresh, Complete: true, ObservationTime: model.Pointer(resolveAt), TTLMillis: 90000, Diagnostics: []model.Diagnostic{}}
}

func snapshotOf(definitions []model.LaunchdDefinition, routes []model.Exposure) model.Snapshot {
	return model.Snapshot{SchemaVersion: model.SchemaVersion, CollectorInstance: "instance-one", Generation: 7, GeneratedAt: resolveAt, Mode: "live", Host: model.Host{ID: "synthetic-host"},
		Sources: []model.SourceState{freshSource("launchd-definitions"), freshSource("tailscale")}, LaunchdDefinitions: definitions, Exposures: routes}
}

// entryFor is the entry a save for the record would store.
func entryFor(t *testing.T, resolved *Resolved, kind Kind, recordID, nameID string, revision uint64) Entry {
	t.Helper()
	target, found := resolved.Find(kind, recordID)
	if !found || !target.Nameable || !target.Current {
		t.Fatal("the record is no current nameable target", recordID)
	}
	return Entry{NameID: nameID, Kind: kind, Key: *target.Key, Binding: *target.Binding, Name: "Synthetic name", Revision: revision, SavedAt: resolveAt}
}

func TestScheduledNameSurvivesNewObservationIdentities(t *testing.T) {
	resolver := testResolver()
	first := resolver.Resolve(snapshotOf([]model.LaunchdDefinition{definition(hexID("a"), "synthetic.sync.plist", "synthetic.sync")}, nil), resolveAt)
	entry := entryFor(t, first, KindScheduled, hexID("a"), strings.Repeat("1", 32), 1)
	if entry.Key == hexID("a") || entry.Binding == hexID("a") || entry.Key == entry.Binding {
		t.Fatal("the name identity is not independent of the observation ID")
	}
	// A reboot: another collector instance, generation and observation ID for
	// the same file and label.
	later := snapshotOf([]model.LaunchdDefinition{definition(hexID("b"), "synthetic.sync.plist", "synthetic.sync")}, nil)
	later.CollectorInstance, later.Generation = "instance-two", 1
	rows := resolver.Resolve(later, resolveAt).Names([]Entry{entry})
	record, proven := rows[0].Record.(*ScheduledRecord)
	if rows[0].Resolution != Matched || rows[0].Evidence != EvidenceCurrent || len(rows[0].CandidateIDs) != 0 || !proven ||
		*record != (ScheduledRecord{ID: hexID("b"), FileName: "synthetic.sync.plist", Label: "synthetic.sync"}) {
		t.Fatal("the name did not follow its file and label", rows[0])
	}
	// Another mode and another installation key are other identities.
	fixture := later
	fixture.Mode = "fixture"
	if row := resolver.Resolve(fixture, resolveAt).Names([]Entry{entry})[0]; row.Resolution != NotPresent {
		t.Fatal("a live name attached in fixture mode")
	}
	foreign := NewResolver(model.NewIdentity("synthetic-host", [32]byte{8}))
	if row := foreign.Resolve(later, resolveAt).Names([]Entry{entry})[0]; row.Resolution != NotPresent {
		t.Fatal("a name attached under another installation key")
	}
}

func TestStoredNameResolutionsQualifyWhatTheSnapshotShows(t *testing.T) {
	resolver := testResolver()
	base := func() model.Snapshot {
		return snapshotOf([]model.LaunchdDefinition{definition(hexID("a"), "synthetic.sync.plist", "synthetic.sync"), definition(hexID("c"), "synthetic.other.plist", "synthetic.other")}, nil)
	}
	entry := entryFor(t, resolver.Resolve(base(), resolveAt), KindScheduled, hexID("a"), strings.Repeat("1", 32), 1)
	late := resolveAt.Add(2 * time.Minute)
	for _, test := range []struct {
		name       string
		change     func(*model.Snapshot)
		now        time.Time
		resolution Resolution
		evidence   Evidence
		candidates int
	}{
		{"same file and label", func(*model.Snapshot) {}, resolveAt, Matched, EvidenceCurrent, 0},
		{"another label in the file", func(s *model.Snapshot) { s.LaunchdDefinitions[0].Label = model.Pointer("synthetic.renamed") }, resolveAt, Changed, EvidenceCurrent, 1},
		{"the file no longer parses", func(s *model.Snapshot) {
			s.LaunchdDefinitions[0].ParseStatus, s.LaunchdDefinitions[0].Label = "unparsed", nil
		}, resolveAt, Unverified, EvidenceCurrent, 1},
		{"an empty dictionary", func(s *model.Snapshot) {
			s.LaunchdDefinitions[0].ParseStatus, s.LaunchdDefinitions[0].Label = "empty-dictionary", nil
		}, resolveAt, Unverified, EvidenceCurrent, 1},
		{"two records of the file", func(s *model.Snapshot) {
			s.LaunchdDefinitions = append(s.LaunchdDefinitions, definition(hexID("d"), "synthetic.sync.plist", "synthetic.sync"))
		}, resolveAt, Ambiguous, EvidenceCurrent, 2},
		{"absent from a complete observation", func(s *model.Snapshot) { s.LaunchdDefinitions = s.LaunchdDefinitions[1:] }, resolveAt, NotPresent, EvidenceCurrent, 0},
		{"absent from a partial observation", func(s *model.Snapshot) {
			s.LaunchdDefinitions = s.LaunchdDefinitions[1:]
			s.Sources[0].Availability, s.Sources[0].Complete = model.Partial, false
		}, resolveAt, NotPresent, EvidencePartial, 0},
		{"absent from an observation that has aged", func(s *model.Snapshot) { s.LaunchdDefinitions = s.LaunchdDefinitions[1:] }, late, NotPresent, EvidenceDated, 0},
		{"absent while the source has no observation", func(s *model.Snapshot) {
			s.LaunchdDefinitions = nil
			s.Sources[0].ObservationTime, s.Sources[0].Freshness, s.Sources[0].Availability = nil, model.Unknown, model.Initializing
		}, resolveAt, NotPresent, EvidenceUnknown, 0},
		{"matched on an observation that has aged", func(*model.Snapshot) {}, late, Matched, EvidenceDated, 0},
		{"matched on a retained record of a failed source", func(s *model.Snapshot) {
			s.Sources[0].Availability, s.Sources[0].Freshness, s.Sources[0].Complete = model.Unavailable, model.Stale, false
		}, resolveAt, Matched, EvidenceDated, 0},
		{"matched on a record of an earlier observation", func(s *model.Snapshot) { s.LaunchdDefinitions[0].ObservedAt = resolveAt.Add(-time.Minute) }, resolveAt, Matched, EvidenceDated, 0},
		{"an observation from the future", func(*model.Snapshot) {}, resolveAt.Add(-time.Second), Matched, EvidenceDated, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			snapshot := base()
			test.change(&snapshot)
			resolved := resolver.Resolve(snapshot, test.now)
			row := resolved.Names([]Entry{entry})[0]
			if row.Resolution != test.resolution || row.Evidence != test.evidence || len(row.CandidateIDs) != test.candidates || (row.Record != nil) != (test.resolution == Matched) {
				t.Fatalf("got %s on %s evidence with %d candidates", row.Resolution, row.Evidence, len(row.CandidateIDs))
			}
			// The entry is listed whatever the snapshot shows, with its own values.
			if row.NameID != entry.NameID || row.Name != entry.Name || row.Revision != entry.Revision {
				t.Fatal("the stored entry was changed by resolution")
			}
			// A record outside a fresh current observation is no target for an edit.
			if target, found := resolved.Find(KindScheduled, hexID("a")); found && target.Current != (test.evidence == EvidenceCurrent) {
				t.Fatal("the target's currency does not follow the evidence")
			}
			if test.resolution == Ambiguous {
				for _, id := range row.CandidateIDs {
					if target, _ := resolved.Find(KindScheduled, id); target.Nameable || target.Reason == nil || *target.Reason != TargetAmbiguous || target.Key != nil {
						t.Fatal("an ambiguous record stayed nameable")
					}
				}
			}
		})
	}
}

func TestRouteBindingCoversEveryConfiguredField(t *testing.T) {
	resolver := testResolver()
	base := func() model.Snapshot {
		return snapshotOf(nil, []model.Exposure{route(hexID("e"), "synthetic.example", 8443, "http://127.0.0.1:8080")})
	}
	resolved := resolver.Resolve(base(), resolveAt)
	entry := entryFor(t, resolved, KindRoute, hexID("e"), strings.Repeat("2", 32), 1)
	target, _ := resolved.Find(KindRoute, hexID("e"))
	proof, proven := target.Record.(*RouteRecord)
	if !proven || proof.ID != hexID("e") || proof.SourceID != "tailscale" || proof.Scope != "node" || proof.ScopeID != "node" || proof.Host != "synthetic.example" || proof.Port != 8443 || proof.Mount != "/" ||
		proof.ListenerMode != "https" || proof.TargetType != "http-proxy" || proof.Target != "http://127.0.0.1:8080" || proof.Funnel == nil || *proof.Funnel || !proof.Supported || proof.Reason != nil {
		t.Fatal("the route proof is not the whole configured identity")
	}
	// The exposure ID stays the same throughout: it alone decides nothing.
	for _, test := range []struct {
		name       string
		change     func(*model.Exposure)
		resolution Resolution
	}{
		{"unchanged", func(*model.Exposure) {}, Matched},
		{"listener mode", func(e *model.Exposure) { e.ListenerMode = "http" }, Changed},
		{"target type", func(e *model.Exposure) { e.TargetType = "path" }, Changed},
		{"target", func(e *model.Exposure) { e.Target = "http://127.0.0.1:9090" }, Changed},
		{"funnel on", func(e *model.Exposure) { e.Funnel = model.Pointer(true) }, Changed},
		{"funnel unreported", func(e *model.Exposure) { e.Funnel = nil }, Changed},
		{"support", func(e *model.Exposure) { e.Supported = false }, Changed},
		{"reason", func(e *model.Exposure) { e.Reason = model.Pointer("") }, Changed},
		{"scope", func(e *model.Exposure) { e.Scope = "service" }, NotPresent},
		{"scope ID", func(e *model.Exposure) { e.ScopeID = "svc:synthetic" }, NotPresent},
		{"host", func(e *model.Exposure) { e.Host = "other.example" }, NotPresent},
		{"port", func(e *model.Exposure) { e.Port = 443 }, NotPresent},
		{"mount", func(e *model.Exposure) { e.Mount = "/api" }, NotPresent},
	} {
		t.Run(test.name, func(t *testing.T) {
			snapshot := base()
			test.change(&snapshot.Exposures[0])
			if row := resolver.Resolve(snapshot, resolveAt).Names([]Entry{entry})[0]; row.Resolution != test.resolution {
				t.Fatal("got", row.Resolution)
			}
		})
	}
}

func TestTargetsStateWhyARecordCannotBeNamed(t *testing.T) {
	unparsed := definition(hexID("2"), "synthetic.binary.plist", "ignored")
	unparsed.ParseStatus, unparsed.Label = "unparsed", nil
	nameless := definition(hexID("3"), "ignored", "synthetic.nameless")
	nameless.FileName = nil
	unlabelled := definition(hexID("4"), "synthetic.unlabelled.plist", "ignored")
	unlabelled.Label = nil
	unknownPresence := definition(hexID("5"), "synthetic.presence.plist", "synthetic.presence")
	unknownPresence.DefinitionPresent = nil
	oversize := definition(hexID("6"), "synthetic.long.plist", strings.Repeat("l", maxFieldBytes+1))
	foreign := definition(hexID("7"), "synthetic.foreign.plist", "synthetic.foreign")
	foreign.SourceID = "containers"
	malformed := definition("not-an-opaque-id", "synthetic.id.plist", "synthetic.id")
	invalid := route(hexID("8"), "synthetic.example", 8443, "http://127.0.0.1:8080/\xff")
	definitions := []model.LaunchdDefinition{definition(hexID("1"), "synthetic.sync.plist", "synthetic.sync"), unparsed, nameless, unlabelled, unknownPresence, oversize, foreign, malformed}
	resolved := testResolver().Resolve(snapshotOf(definitions, []model.Exposure{invalid}), resolveAt)
	entry := entryFor(t, resolved, KindScheduled, hexID("1"), strings.Repeat("1", 32), 1)
	targets := resolved.Targets([]Entry{entry})
	if len(targets) != 9 || targets[0].RecordID != hexID("1") || targets[0].NameID == nil || *targets[0].NameID != entry.NameID || !targets[0].Nameable || targets[0].Reason != nil || targets[0].Record == nil {
		t.Fatal("the named target does not lead the descriptors with its name")
	}
	wanted := []TargetReason{TargetNotParsed, TargetFileNameUnknown, TargetLabelUnknown, TargetNotParsed, TargetUnrepresentable, TargetUnsupportedSource, TargetUnrepresentable, TargetUnrepresentable}
	for i, target := range targets[1:] {
		if target.Nameable || target.Reason == nil || *target.Reason != wanted[i] {
			t.Fatal("reason of the record at", i+1, target.Reason)
		}
		// No part of an identity is given for a record that cannot be named.
		if target.Key != nil || target.Binding != nil || target.Record != nil || target.NameID != nil {
			t.Fatal("a partial identity was served for the record at", i+1)
		}
	}
	if _, found := resolved.Find(KindScheduled, "not-an-opaque-id"); found {
		t.Fatal("a record without an opaque ID can be selected")
	}
}

func TestEnvelopeListsEveryNameAndCutsTargetsWhole(t *testing.T) {
	routes := []model.Exposure{route(hexID("a"), "one.example", 8443, "http://127.0.0.1:8080"), route(hexID("b"), "two.example", 8443, "http://127.0.0.1:8081"), route(hexID("c"), "three.example", 8443, "http://127.0.0.1:8082")}
	resolved := testResolver().Resolve(snapshotOf(nil, routes), resolveAt)
	entry := entryFor(t, resolved, KindRoute, hexID("c"), strings.Repeat("3", 32), 5)
	view := View{Available: true, Writable: true, Persistent: true, Revision: 5, Entries: []Entry{entry}}
	full, err := resolved.Envelope(view, 1<<20)
	if err != nil || full.TargetsTruncated || len(full.Names) != 1 || len(full.Targets) != 3 || full.Targets[0].RecordID != hexID("c") || full.Revision != 5 ||
		full.ResolvedAgainst != (ResolvedAgainst{CollectorInstance: "instance-one", Generation: 7}) || full.HostID != "synthetic-host" || full.Mode != "live" || full.NamesSchemaVersion != "2" {
		t.Fatal("the unbounded envelope is not complete", err)
	}
	encoded, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	// Exact wire boundary including trailing newline: len(encoded)+1 fits all targets,
	// while len(encoded) truncates the last target so len(bounded)+1 <= limit.
	exact, err := resolved.Envelope(view, len(encoded)+1)
	if err != nil || exact.TargetsTruncated || len(exact.Targets) != 3 {
		t.Fatalf("exact wire limit (len+1) did not fit all targets: err=%v truncated=%t targets=%d", err, exact.TargetsTruncated, len(exact.Targets))
	}
	cut, err := resolved.Envelope(view, len(encoded))
	if err != nil || !cut.TargetsTruncated || len(cut.Names) != 1 || len(cut.Targets) != 2 || cut.Targets[0].RecordID != hexID("c") || cut.Targets[0].Record == nil {
		t.Fatal("the bounded envelope did not drop one whole descriptor behind the named one", err, len(cut.Targets))
	}
	if bounded, err := json.Marshal(cut); err != nil || len(bounded)+1 > len(encoded) {
		t.Fatal("the bounded envelope plus newline exceeds its limit")
	}
	// Saved names are never cut: a limit below them refuses the response.
	if _, err = resolved.Envelope(view, 64); err != ErrResponseLimit {
		t.Fatal("names beyond the limit were not refused", err)
	}
	reason := ReasonMalformed
	closed, err := resolved.Envelope(View{Persistent: true, Reason: &reason, Entries: []Entry{entry}}, 1<<20)
	if err != nil || closed.Available || closed.Reason == nil || *closed.Reason != ReasonMalformed || closed.Revision != 0 || len(closed.Names) != 0 || len(closed.Targets) != 0 || closed.Names == nil || closed.Targets == nil {
		t.Fatal("an unavailable store served names or targets")
	}
}

func TestEncodeEnvelopeAndEditEnvelopeMatchDirectMarshal(t *testing.T) {
	routes := []model.Exposure{
		route(hexID("a"), "one.example", 8443, "http://127.0.0.1:8080"),
		route(hexID("b"), "two.example", 8443, "http://127.0.0.1:8081"),
		route(hexID("c"), "three.example", 8443, "http://127.0.0.1:8082"),
	}
	resolved := testResolver().Resolve(snapshotOf(nil, routes), resolveAt)
	entry := entryFor(t, resolved, KindRoute, hexID("c"), strings.Repeat("3", 32), 5)
	view := View{Available: true, Writable: true, Persistent: true, Revision: 5, Entries: []Entry{entry}}

	// Full envelope byte equality.
	full, err := resolved.Envelope(view, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	wantFull, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	gotFull, err := resolved.EncodeEnvelope(view, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotFull, wantFull) {
		t.Fatalf("EncodeEnvelope full mismatch:\ngot:  %s\nwant: %s", gotFull, wantFull)
	}

	// Truncated envelope byte equality.
	cutLimit := len(wantFull) - 1
	cut, err := resolved.Envelope(view, cutLimit)
	if err != nil {
		t.Fatal(err)
	}
	wantCut, err := json.Marshal(cut)
	if err != nil {
		t.Fatal(err)
	}
	gotCut, err := resolved.EncodeEnvelope(view, cutLimit)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotCut, wantCut) {
		t.Fatalf("EncodeEnvelope truncated mismatch:\ngot:  %s\nwant: %s", gotCut, wantCut)
	}

	// Limit error matches Envelope.
	if _, err := resolved.EncodeEnvelope(view, 64); err != ErrResponseLimit {
		t.Fatalf("EncodeEnvelope small limit err = %v, want ErrResponseLimit", err)
	}

	// Unavailable store byte equality.
	reason := ReasonMalformed
	closedView := View{Persistent: true, Reason: &reason, Entries: []Entry{entry}}
	closed, err := resolved.Envelope(closedView, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	wantClosed, err := json.Marshal(closed)
	if err != nil {
		t.Fatal(err)
	}
	gotClosed, err := resolved.EncodeEnvelope(closedView, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotClosed, wantClosed) {
		t.Fatalf("EncodeEnvelope unavailable mismatch:\ngot:  %s\nwant: %s", gotClosed, wantClosed)
	}

	// EditEnvelope byte equality (full, truncated, and unavailable).
	for _, tc := range []struct {
		name      string
		committed Committed
		limit     int
	}{
		{"full", Committed{View: view, Subject: entry.NameID}, 1 << 20},
		{"truncated", Committed{View: view, Subject: entry.NameID}, cutLimit + editSubjectBytes},
		{"unavailable", Committed{View: closedView, Subject: entry.NameID}, 1 << 20},
	} {
		env, err := resolved.EditEnvelope(tc.committed, tc.limit)
		if err != nil {
			t.Fatalf("%s: EditEnvelope err = %v", tc.name, err)
		}
		wantEdit, err := json.Marshal(env)
		if err != nil {
			t.Fatal(err)
		}
		gotEdit, err := resolved.EncodeEditEnvelope(tc.committed, tc.limit)
		if err != nil {
			t.Fatalf("%s: EncodeEditEnvelope err = %v", tc.name, err)
		}
		if !bytes.Equal(gotEdit, wantEdit) {
			t.Fatalf("EncodeEditEnvelope %s mismatch:\ngot:  %s\nwant: %s", tc.name, gotEdit, wantEdit)
		}
	}
}
