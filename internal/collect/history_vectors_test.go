package collect

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/model"
)

// Shared parity vectors, also run through the browser reducer by
// internal/web/tests/history-vectors.test.mjs. A file holds a description, the
// intentionally excluded cases and its cases; a case holds steps and the
// expected entries.
//
// A step holds a clock in milliseconds after 2026-10-01T12:00:00Z, one
// uncertain flag and the observations of the sources that advanced. Records
// use the transport field names and carry every field a reducer reads. IDs
// are short hexadecimal tokens, padded on the left with zeros to 64
// characters. Sources default to a 30 second interval, the coverage scope
// "synthetic-scope" and no version. Expected times are clock values.
//
// Both runners start with the Store's first publication, in which every
// source is initializing. The container source has no engine scope there, so
// its first accepted observation exposes the engine and is the barrier, and
// the accepted observation after it is the container baseline. Most cases
// repeat the first observation there.

type historyVectorExclusion struct{ Case, Reason string }

type historyVectorFile struct {
	Description string
	Excluded    []historyVectorExclusion
	Cases       []historyVectorCase
}

type historyVectorCase struct {
	Name        string
	Description string
	Sources     map[string]historyVectorSource
	Steps       []historyVectorStep
	Expected    []historyVectorEntry
}

type historyVectorSource struct {
	IntervalMillis int64
	Coverage       *string
	Version        *string
}

type historyVectorStep struct {
	Clock            int64
	Uncertain        bool
	InvalidTransport bool
	Apply            map[string]historyVectorObservation
}

type historyVectorObservation struct {
	Availability    model.Availability
	Complete        bool
	ScopeID         *string
	Version         *string
	DiscardPrevious bool
	Processes       []model.Process
	Listeners       []model.Listener
	Projects        []model.Project
	Exposures       []model.Exposure
	Containers      []model.Container
	Generate        *historyVectorGenerate
}

type historyVectorGenerate struct{ Count, Ports int }

type historyVectorEntry struct {
	Kind               string
	Domain             string
	Source             string
	EntityID           *string
	Label              string
	Reason             *string
	Before             json.RawMessage
	After              json.RawMessage
	PreviousObservedAt *int64
	ObservedAt         *int64
}

func historyVectorID(token string) string {
	if len(token) >= 64 {
		return token
	}
	return strings.Repeat("0", 64-len(token)) + token
}

// historyVectorStore is the test-only adapter between a vector step and the
// Store. Every publication becomes one reducer event per history source, in
// Store order, built from the published snapshot. Three things are not on the
// Store's public surface and are read here inside the package: the
// discontinuity epoch, the per-source invalidated flag, and the apply that
// carries the epoch of its attempt, which the scheduler uses for a result
// that started before a discontinuity.
type historyVectorStore struct {
	store      *Store
	reducer    *HistoryReducer
	generation uint64
	entries    []HistoryEntry
	discarded  int
}

// refresh returns the epoch from before the Refresh, which applies of an
// uncertain step carry so the source stays invalidated.
func (a *historyVectorStore) refresh(at time.Time, uncertain bool) uint64 {
	epoch := a.store.discontinuityEpoch()
	a.store.Refresh(at, uncertain)
	a.published()
	return epoch
}

func (a *historyVectorStore) apply(id string, result Result, at time.Time, uncertain bool, epoch uint64) {
	if uncertain {
		a.store.apply(id, result, at, 0, &epoch)
	} else {
		a.store.Apply(id, result, at, 0)
	}
	a.published()
}

func (a *historyVectorStore) invalidated(id string) bool {
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	return a.store.data[id].invalidated
}

// published feeds the reducer when the last Store call published a generation.
func (a *historyVectorStore) published() {
	snapshot := a.store.Snapshot()
	if snapshot.Generation == a.generation {
		return
	}
	a.generation = snapshot.Generation
	epoch := a.store.discontinuityEpoch()
	for _, state := range snapshot.Sources {
		event := HistoryEvent{Source: state.ID, State: state, Invalidated: a.invalidated(state.ID), Epoch: epoch, PublishedAt: snapshot.GeneratedAt}
		switch state.ID {
		case "native":
			event.Records = Result{Processes: snapshot.Processes, Listeners: snapshot.Listeners}
		case "tailscale":
			event.Records = Result{Exposures: snapshot.Exposures}
		case "ddev":
			event.Records = Result{Projects: snapshot.Projects}
		case "containers":
			event.Records = Result{Containers: snapshot.Containers}
		}
		result := a.reducer.Observe(event)
		a.entries = append(a.entries, result.Entries...)
		a.discarded += result.Discarded
	}
}

func (o historyVectorObservation) result(t *testing.T, id string, at time.Time) Result {
	t.Helper()
	result := Result{Availability: o.Availability, Complete: o.Complete, ObservedAt: at, DiscardPrevious: o.DiscardPrevious}
	if o.ScopeID != nil {
		result.ObservationScopeID = model.Pointer(historyVectorID(*o.ScopeID))
	}
	if o.Version != nil {
		result.Metadata = &SourceMetadata{Version: o.Version}
	}
	for _, row := range o.Processes {
		row.ID, row.SourceID, row.ObservedAt = historyVectorID(row.ID), id, at
		result.Processes = append(result.Processes, row)
	}
	for _, row := range o.Listeners {
		row.ID, row.SourceID, row.ObservedAt = historyVectorID(row.ID), id, at
		if row.ProcessID != nil {
			row.ProcessID = model.Pointer(historyVectorID(*row.ProcessID))
		}
		result.Listeners = append(result.Listeners, row)
	}
	for _, row := range o.Projects {
		row.ID, row.SourceID, row.ObservedAt = historyVectorID(row.ID), id, at
		result.Projects = append(result.Projects, row)
	}
	for _, row := range o.Exposures {
		row.ID, row.SourceID, row.ObservedAt = historyVectorID(row.ID), id, at
		result.Exposures = append(result.Exposures, row)
	}
	for _, row := range o.Containers {
		row.ID, row.SourceID, row.ObservedAt = historyVectorID(row.ID), id, at
		row.EngineID, row.ContainerID = historyVectorID(row.EngineID), row.ID
		result.Containers = append(result.Containers, row)
	}
	if o.Generate == nil {
		return result
	}
	for i := range o.Generate.Count {
		generated := fmt.Sprintf("%064x", uint64(0x900000000)+uint64(i))
		switch id {
		case "ddev":
			result.Projects = append(result.Projects, model.Project{ID: generated, SourceID: id, Name: fmt.Sprintf("generated-%d", i), State: "running", ObservedAt: at})
		case "containers":
			ports := slices.Repeat([]model.ContainerPort{{PrivatePort: 8080, Protocol: "tcp"}}, o.Generate.Ports)
			result.Containers = append(result.Containers, model.Container{ID: generated, SourceID: id, EngineID: historyValue(result.ObservationScopeID),
				ContainerID: generated, Names: []string{}, State: model.Pointer("running"), Ports: ports, ObservedAt: at})
		default:
			t.Fatalf("generate is defined for ddev and containers, not %s", id)
		}
	}
	return result
}

func historyVectorOffset(value *time.Time) *int64 {
	if value == nil {
		return nil
	}
	return model.Pointer(value.Sub(historyStart).Milliseconds())
}

// historyVectorRow reduces a row to plain JSON values so both sides compare
// by content. Source-coverage rows carry kind, source and reason only.
func historyVectorRow(t *testing.T, row map[string]any) any {
	t.Helper()
	encoded, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	var value any
	if err := json.Unmarshal(encoded, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func runHistoryVector(t *testing.T, vector historyVectorCase) {
	if vector.Description == "" || len(vector.Steps) == 0 || len(vector.Expected) == 0 {
		t.Fatal("a case needs a description, steps and expected entries")
	}
	ids := HistorySourceIDs()
	for id := range vector.Sources {
		if !slices.Contains(ids, id) {
			t.Fatalf("source %q is outside history", id)
		}
	}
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
	adapter.published()
	for _, step := range vector.Steps {
		for id := range step.Apply {
			if !slices.Contains(ids, id) {
				t.Fatalf("source %q is outside history", id)
			}
		}
		at := historyAt(step.Clock)
		epoch := adapter.refresh(at, step.Uncertain)
		for _, id := range ids {
			if observation, applied := step.Apply[id]; applied {
				adapter.apply(id, observation.result(t, id, at), at, step.Uncertain, epoch)
			}
		}
	}

	if adapter.discarded != 0 {
		t.Fatalf("the change limit discarded %d entries; no vector may reach it", adapter.discarded)
	}
	got := make([]any, 0, len(adapter.entries))
	for _, entry := range adapter.entries {
		line, err := json.Marshal(entry)
		if err != nil || len(line) > 8<<10 {
			t.Fatalf("entry does not fit one ledger line: %d bytes, %v", len(line), err)
		}
		var decoded HistoryEntry
		if err := json.Unmarshal(line, &decoded); err != nil {
			t.Fatalf("entry does not decode: %v: %s", err, line)
		}
		if again, err := json.Marshal(decoded); err != nil || !bytes.Equal(again, line) {
			t.Fatalf("entry changes when decoded and encoded again: %s", line)
		}
		gap := entry.Kind == HistoryKindObservationGap
		if entry.Sequence != 0 || entry.Count != nil || entry.CollectorInstance != nil || entry.BootID != nil || entry.RecordedAt.IsZero() ||
			!entry.Kind.Valid() || entry.Kind == HistoryKindMarker || !entry.Domain.Valid() || gap != (entry.Reason != nil) ||
			(gap && (!entry.Reason.Valid() || entry.Before != nil || entry.After != nil)) {
			t.Fatalf("entry outside the reducer's wire schema: %s", line)
		}
		row := map[string]any{"kind": entry.Kind, "domain": entry.Domain, "source": entry.Source, "reason": entry.Reason}
		if entry.Domain != HistoryDomainSourceCoverage {
			row["entityId"], row["label"], row["before"], row["after"] = entry.EntityID, entry.Label, entry.Before, entry.After
			row["previousObservedAt"], row["observedAt"] = historyVectorOffset(entry.PreviousObservedAt), historyVectorOffset(entry.ObservedAt)
		}
		got = append(got, historyVectorRow(t, row))
	}
	want := make([]any, 0, len(vector.Expected))
	for _, entry := range vector.Expected {
		row := map[string]any{"kind": entry.Kind, "domain": entry.Domain, "source": entry.Source, "reason": entry.Reason}
		if entry.Domain != string(HistoryDomainSourceCoverage) {
			var id *string
			if entry.EntityID != nil {
				id = model.Pointer(historyVectorID(*entry.EntityID))
			}
			row["entityId"], row["label"], row["before"], row["after"] = id, entry.Label, entry.Before, entry.After
			row["previousObservedAt"], row["observedAt"] = entry.PreviousObservedAt, entry.ObservedAt
		}
		want = append(want, historyVectorRow(t, row))
	}
	if !reflect.DeepEqual(got, want) {
		gotJSON, _ := json.MarshalIndent(got, "", " ")
		wantJSON, _ := json.MarshalIndent(want, "", " ")
		t.Fatalf("%d entries, want %d\n got: %s\nwant: %s", len(got), len(want), gotJSON, wantJSON)
	}
}

func TestHistoryVectors(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join("..", "web", "tests", "history-vectors", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, path := range paths {
		names = append(names, filepath.Base(path))
	}
	if want := []string{"baselines.json", "containers.json", "coverage.json", "labels.json", "limits.json", "resources.json"}; !slices.Equal(names, want) {
		t.Fatalf("vector files: got %v, want %v", names, want)
	}
	for i, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var file historyVectorFile
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&file); err != nil {
			t.Fatalf("%s: %v", names[i], err)
		}
		if file.Description == "" || file.Excluded == nil || len(file.Cases) == 0 {
			t.Fatalf("%s: a description, an excluded list and cases are required", names[i])
		}
		for _, exclusion := range file.Excluded {
			if exclusion.Case == "" || exclusion.Reason == "" {
				t.Fatalf("%s: an exclusion needs its case and reason", names[i])
			}
		}
		for _, vector := range file.Cases {
			if vector.Name == "" {
				t.Fatalf("%s: a case needs a name", names[i])
			}
			t.Run(names[i]+"/"+vector.Name, func(t *testing.T) { runHistoryVector(t, vector) })
		}
	}
}
