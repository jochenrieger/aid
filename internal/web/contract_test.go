package web_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jochenrieger/aid/internal/adapters"
	"github.com/jochenrieger/aid/internal/adapters/adapterstest"
	"github.com/jochenrieger/aid/internal/api"
	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/platform"
	"github.com/jochenrieger/aid/internal/platform/platformtest"
)

// This is the live-shaped source/store path from the API schema test, using an
// authored inspector, identity, UID, clock and boot reader only. Nothing reads
// the host or production state. Set AID_WRITE_FIXTURE=1 to rewrite the fixture.
func syntheticLiveShapedSnapshot(t *testing.T) model.Snapshot {
	t.Helper()
	at := time.Date(2026, 10, 2, 14, 35, 0, 123456789, time.FixedZone("fixture", 2*60*60))
	uid := int64(501)
	identity := model.NewIdentity("fixture-host", [32]byte{1})
	host := model.Host{ID: "fixture-host", OS: "darwin", Architecture: "arm64", CollectorVersion: model.CollectorVersion, BootIDReason: model.Pointer("not-yet-observed")}
	started := time.Date(2026, 10, 2, 12, 34, 56, 0, time.UTC)
	inspector := &platformtest.Inspector{Rows: []platformtest.Process{
		{Row: platform.RawProcess{PID: 201, PPID: 1, UID: 501, Start: started, Command: []byte("fixture")}, Label: "argv display", Name: "native fixture", CWD: "/fixture/project", Executable: "/fixture/tools/server", Listeners: []platform.RawListener{{Family: "IPv4", Address: "0.0.0.0", Port: 8080}}},
		{Row: platform.RawProcess{PID: 202, PPID: 1, UID: 501, Start: started, Command: []byte("second")}, Label: "second display", Name: "native second", CWD: "/fixture/other", Executable: "/fixture/tools/second", Listeners: []platform.RawListener{{Family: "IPv6", Address: "::1", Port: 8081}}},
	}}
	source := platform.NativeSource(platform.Config{Inspector: inspector, Identity: identity, Host: host, Platform: "darwin", UID: &uid, Now: func() time.Time { return at }, BootReader: func() (string, error) { return "", errors.New("synthetic boot identity unavailable") }})
	native := source.Collect(context.Background())
	if native.Availability != model.OK || !native.Complete || len(native.Processes) != 2 || len(native.Listeners) != 2 || native.VerifiedBootID != nil {
		t.Fatal("synthetic native shape invalid")
	}
	// Without boot evidence the collector deliberately uses a random per-instance
	// namespace. Pin opaque test IDs only for byte-for-byte fixture comparison;
	// no production identity or claim of scan stability is changed.
	for i := range native.Processes {
		p := &native.Processes[i]
		if p.IdentityAuthoritative || p.BootID != nil {
			t.Fatal("synthetic process unexpectedly confirmed")
		}
		p.ID = identity.ID("synthetic-process", strconv.Itoa(p.PID))
	}
	for i := range native.Listeners {
		l := &native.Listeners[i]
		if l.ProcessID != nil || l.ProcessReason == nil {
			t.Fatal("synthetic listener unexpectedly confirmed")
		}
		l.ID = identity.ID("synthetic-listener-observation", l.Family, l.Address, strconv.Itoa(l.Port), l.ObservedAt.Format(time.RFC3339Nano))
	}
	config := `{"TCP":{"80":{"HTTP":true},"9000":{}},"Web":{"fixture.ts.net:80":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:8080"}}},"empty.ts.net:9443":{"Handlers":{}}},"AllowFunnel":{"fixture.ts.net:80":false},"Services":{"svc:fixture":{"TCP":{"443":{"HTTPS":true}},"Web":{"service.ts.net:443":{"Handlers":{"/":{"Proxy":"http://[::1]:8081"}}}}}}}`
	serve := adapters.ParseServe(collect.CommandResult{ExitCode: 0, Stdout: []byte(config)}, identity, at)
	if serve.Availability != model.Partial || serve.Complete || len(serve.Exposures) != 4 {
		t.Fatal("synthetic Serve shape invalid")
	}
	containers := adapters.ParseContainers([]byte(`[{"Id":"`+strings.Repeat("a", 64)+`","Names":["/fixture-container"],"State":"running","Health":{"Status":"healthy"},"Ports":[{"PrivatePort":8080,"Type":"tcp","PublicPort":18080,"IP":"127.0.0.1"},{"PrivatePort":9000,"Type":"udp"}]},{"Id":"`+strings.Repeat("b", 64)+`","Names":[],"State":"exited","Ports":[]}]`), identity, identity.ID("container-engine", "synthetic-engine"), at)
	if containers.Availability != model.OK || !containers.Complete || len(containers.Containers) != 2 {
		t.Fatal("synthetic container shape invalid")
	}
	definitions := adapters.LaunchdDefinitionsSource(adapters.LaunchdDefinitionsConfig{Identity: identity, Inspector: webDefinitionInspector{}, Now: func() time.Time { return at }})
	var store *collect.Store
	runtimeConfig := adapters.LaunchdRuntimeConfig{Identity: identity, Inspector: webRuntimeInspector{}, CollectorInstance: "synthetic-instance", Now: func() time.Time { return at }, Selection: func(ctx context.Context, expectedScope string) collect.DefinitionSelection {
		return store.LaunchdSelection(ctx, func() time.Time { return at }, expectedScope)
	}}
	runtimeSource := adapters.LaunchdRuntimeSource(runtimeConfig)
	disabledSource := adapters.LaunchdDisabledSource(runtimeConfig)
	store = collect.NewStore(host, "live", "synthetic-instance", []collect.SourceSpec{source.Spec(), {ID: "tailscale", Interval: 30 * time.Second, Coverage: "configured-serve-routes"}, adapterstest.Spec(), {ID: "containers", Interval: 30 * time.Second, Coverage: adapters.ContainersCoverage}, definitions.Spec(), runtimeSource.Spec(), disabledSource.Spec()}, at, collect.NewCorrelator(identity))
	store.Apply("native", native, at, time.Millisecond)
	store.Apply("tailscale", serve, at, time.Millisecond)
	// An authored observation in the shape of the live DDEV observer.
	store.Apply("ddev", adapterstest.Result(identity, at), at, time.Millisecond)
	store.Apply("containers", containers, at, time.Millisecond)
	store.Apply("launchd-definitions", definitions.Collect(context.Background()), at, time.Millisecond)
	store.Apply("launchd-runtime", runtimeSource.Collect(context.Background()), at, time.Millisecond)
	store.Apply("launchd-disabled", disabledSource.Collect(context.Background()), at, time.Millisecond)
	snapshot := store.Snapshot()
	if snapshot.Host.BootID != nil || len(snapshot.Correlations) != 4 || inspector.Calls == 0 {
		t.Fatal("synthetic publication shape invalid")
	}
	return snapshot
}

type webDefinitionInspector struct{}

func (webDefinitionInspector) InspectDefinitions(context.Context) platform.DefinitionInspection {
	return platform.DefinitionInspection{Availability: model.OK, Complete: true, Scope: &platform.DefinitionScope{UID: 501, Home: "/synthetic-home", HomeDevice: 1, HomeInode: 2, DirectoryDevice: 1, DirectoryInode: 3}, Entries: []platform.RawDefinitionEntry{
		{RelativeName: "authored.plist", Present: model.Pointer(true), Data: []byte(`<plist><dict><key>Label</key><string>synthetic.definition</string><key>Disabled</key><false/><key>StartCalendarInterval</key><dict><key>Minute</key><integer>15</integer></dict><key>KeepAlive</key><dict><key>PathState</key><dict><key>/private-authored-path</key><true/></dict></dict></dict></plist>`)},
		{RelativeName: "binary.plist", Present: model.Pointer(true), Data: []byte("bplist00synthetic")},
		{RelativeName: "empty.plist", Present: model.Pointer(true), Data: []byte(`<plist><dict/></plist>`)},
	}}
}

type webRuntimeInspector struct{}

func (webRuntimeInspector) VerifiedUID(context.Context) platform.LaunchdUID {
	return platform.LaunchdUID{UID: 501, Availability: model.OK}
}

func (webRuntimeInspector) Read(_ context.Context, kind platform.LaunchdRead, uid int64) platform.LaunchdRuntimeInspection {
	output := "PID\tStatus\tLabel\n707\t78\tsynthetic.definition\n-\t0\toutside.selection\n"
	if kind == platform.LaunchdDisabled {
		output = "disabled services = {\n\t\"synthetic.definition\" => disabled\n\t\"outside.selection\" => enabled\n}\n"
	}
	return platform.LaunchdRuntimeInspection{UID: uid, Availability: model.OK, Answer: collect.CommandResult{Stdout: []byte(output)}}
}

func encodeSyntheticSnapshot(t *testing.T) []byte {
	t.Helper()
	encoded, err := json.MarshalIndent(syntheticLiveShapedSnapshot(t), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(encoded, '\n')
}

func TestJavaScriptContractFixtureMatchesGoSerialization(t *testing.T) {
	fixture, err := os.ReadFile("tests/live-shaped.json")
	if err != nil {
		t.Fatal(err)
	}
	encoded := encodeSyntheticSnapshot(t)
	if os.Getenv("AID_WRITE_FIXTURE") == "1" {
		if err = os.WriteFile("tests/live-shaped.json", encoded, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if !bytes.Equal(fixture, encoded) {
		// The fixture is rewritten with the unit that changes the schema or the
		// synthetic store, never skipped: a stale fixture is a failed gate.
		var written struct {
			SchemaVersion string `json:"schemaVersion"`
		}
		_ = json.Unmarshal(fixture, &written)
		t.Fatalf("JavaScript contract fixture (schema %q) differs from the synthetic Go source/store snapshot (schema %q): rewrite it with AID_WRITE_FIXTURE=1", written.SchemaVersion, model.SchemaVersion)
	}
}

// syntheticHistoryPage is an authored page of retained history: every entry
// kind and domain, a hole in the sequences and a published sequence beyond the
// last entry. Its host and mode are those of the live-shaped snapshot. Nothing
// reads a ledger, the host or production state.
func syntheticHistoryPage(t *testing.T) collect.HistoryPage {
	t.Helper()
	opened := time.Date(2026, 10, 2, 12, 35, 0, 123456789, time.UTC)
	first, second, earlier := opened.Add(5*time.Second), opened.Add(35*time.Second), time.Date(2026, 10, 2, 11, 0, 0, 0, time.UTC)
	instance, boot := model.Pointer("synthetic-instance"), model.Pointer("11111111-2222-3333-4444-555555555555")
	marker := func(sequence uint64, source string, reason collect.HistoryReason, recorded time.Time) collect.HistoryEntry {
		return collect.HistoryEntry{Sequence: sequence, Kind: collect.HistoryKindMarker, Domain: collect.HistoryDomainSourceCoverage, Source: source, Reason: model.Pointer(reason), CollectorInstance: instance, RecordedAt: recorded}
	}
	change := func(sequence uint64, kind collect.HistoryKind, domain collect.HistoryDomain, source, label string, previous *time.Time, observed time.Time) collect.HistoryEntry {
		return collect.HistoryEntry{Sequence: sequence, Kind: kind, Domain: domain, Source: source, Label: label, ObservedAt: &observed, PreviousObservedAt: previous, RecordedAt: observed}
	}
	coverage := func(availability model.Availability, freshness model.Freshness, complete bool) *collect.HistoryProjection {
		return &collect.HistoryProjection{Coverage: &collect.HistoryCoverageValue{Availability: availability, Freshness: freshness, Complete: complete, Scope: "current-user"}}
	}
	route := func(funnel bool) *collect.HistoryProjection {
		return &collect.HistoryProjection{Route: &collect.HistoryRouteValue{Port: 8443, Mode: "https", Funnel: &funnel}}
	}
	container := func(state *string, ports ...collect.HistoryPortValue) *collect.HistoryProjection {
		return &collect.HistoryProjection{Container: &collect.HistoryContainerValue{State: state, Ports: append([]collect.HistoryPortValue{}, ports...), PortCount: len(ports)}}
	}
	published := collect.HistoryPortValue{PrivatePort: 8080, Protocol: "tcp", PublicPort: model.Pointer(18080), BindAddress: model.Pointer("127.0.0.1")}
	internal := collect.HistoryPortValue{PrivatePort: 9000, Protocol: "udp"}
	running, exited := model.Pointer("running"), model.Pointer("exited")

	restarted := marker(4, "tailscale", collect.HistoryReasonCollectorRestarted, opened)
	restarted.PreviousObservedAt = &earlier
	verified := marker(5, "native", collect.HistoryReasonBootRecorded, first)
	verified.BootID = boot
	changed := change(6, collect.HistoryKindCoverageChanged, collect.HistoryDomainSourceCoverage, "native", "Native listeners", nil, first)
	changed.Before, changed.After = coverage(model.Initializing, model.Unknown, false), coverage(model.OK, model.Fresh, true)
	added := change(8, collect.HistoryKindObservedAdded, collect.HistoryDomainListener, "native", "worker (port 4318)", &first, second)
	added.EntityID, added.After = model.Pointer(strings.Repeat("2", 64)), &collect.HistoryProjection{Listener: &collect.HistoryListenerValue{Port: 4318, Family: "IPv4", Protocol: "tcp"}}
	project := change(9, collect.HistoryKindStateChanged, collect.HistoryDomainProject, "ddev", "sample-project", &first, second)
	project.EntityID = model.Pointer(strings.Repeat("3", 64))
	project.Before, project.After = &collect.HistoryProjection{Project: &collect.HistoryProjectValue{State: "paused"}}, &collect.HistoryProjection{Project: &collect.HistoryProjectValue{State: "running"}}
	routed := change(10, collect.HistoryKindStateChanged, collect.HistoryDomainConfiguredRoute, "tailscale", "fixture.example (port 8443)", &first, second)
	routed.EntityID, routed.Before, routed.After = model.Pointer(strings.Repeat("4", 64)), route(false), route(true)
	mapped := change(12, collect.HistoryKindPortMappingsChanged, collect.HistoryDomainContainer, "containers", "sample-api", &first, second)
	mapped.EntityID, mapped.Before, mapped.After = model.Pointer(strings.Repeat("a", 64)), container(running, published), container(running, published, internal)
	stopped := change(13, collect.HistoryKindReportedStateChanged, collect.HistoryDomainContainer, "containers", "sample-cache", &first, second)
	stopped.EntityID, stopped.Before, stopped.After = model.Pointer(strings.Repeat("b", 64)), container(running), container(exited)
	removed := change(14, collect.HistoryKindObservedRemoved, collect.HistoryDomainContainer, "containers", "Container cccccccccccc", &first, second)
	removed.EntityID, removed.Before = model.Pointer(strings.Repeat("c", 64)), container(nil)
	gap := change(15, collect.HistoryKindObservationGap, collect.HistoryDomainSourceCoverage, "ddev", "DDEV", &first, second)
	gap.Reason = model.Pointer(collect.HistoryReasonNotFresh)
	churn := marker(16, "containers", collect.HistoryReasonCoverageChurn, second)
	churn.BootID, churn.Count, churn.PreviousObservedAt = boot, model.Pointer(3), &second

	entries := []collect.HistoryEntry{
		marker(3, "native", collect.HistoryReasonCollectorRestarted, opened), restarted, verified, changed,
		change(7, collect.HistoryKindBaselineEstablished, collect.HistoryDomainSourceCoverage, "native", "Native listeners", nil, first),
		added, project, routed, mapped, stopped, removed, gap, churn,
	}
	var last uint64
	for _, entry := range entries {
		if err := entry.Validate(); err != nil || entry.Sequence <= last {
			t.Fatal("synthetic history entry invalid", entry.Sequence, err)
		}
		last = entry.Sequence
	}
	return collect.HistoryPage{Available: true, LedgerID: model.Pointer("0123456789abcdef0123456789abcdef"), HostID: "fixture-host", Mode: "live",
		Sequence: last + 1, RetainedFrom: model.Pointer(entries[0].Sequence), Dropped: 2, EntryCount: len(entries), Entries: entries}
}

type webHistory struct{ page collect.HistoryPage }

func (h webHistory) History(*uint64) collect.HistoryPage { return h.page }

// encodeSyntheticHistory is the history route's own response to the synthetic
// page, indented as the snapshot fixture is.
func encodeSyntheticHistory(t *testing.T) []byte {
	t.Helper()
	page := syntheticHistoryPage(t)
	if snapshot := syntheticLiveShapedSnapshot(t); page.HostID != snapshot.Host.ID || page.Mode != snapshot.Mode {
		t.Fatal("synthetic history does not belong to the live-shaped snapshot")
	}
	handler, err := api.New(api.Config{Store: syntheticStore{}, History: webHistory{page}, Token: "synthetic-test-token", Authority: "127.0.0.1:8123", Assets: fstest.MapFS{"index.html": {Data: []byte("public")}}})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest("GET", "http://127.0.0.1:8123/api/v1/history", nil)
	request.Header.Set("Authorization", "Bearer synthetic-test-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != 200 {
		t.Fatal("synthetic history response unavailable", response.Code)
	}
	var encoded bytes.Buffer
	if err = json.Indent(&encoded, response.Body.Bytes(), "", "  "); err != nil {
		t.Fatal(err)
	}
	return encoded.Bytes()
}

// Set AID_WRITE_FIXTURE=1 to rewrite the fixture, as for the snapshot.
func TestJavaScriptHistoryFixtureMatchesGoSerialization(t *testing.T) {
	encoded := encodeSyntheticHistory(t)
	if os.Getenv("AID_WRITE_FIXTURE") == "1" {
		if err := os.WriteFile("tests/history-shaped.json", encoded, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	fixture, err := os.ReadFile("tests/history-shaped.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(fixture, encoded) {
		t.Fatal("JavaScript history fixture differs from the Go serialisation of the synthetic history page")
	}
}

// The page shows or edits a name only on a record of its own snapshot whose
// fields equal the proof in the names envelope. This holds the two Go
// serialisations to each other for the live-shaped snapshot: every proof
// field is the snapshot record's field of the same name with the same value,
// and a record that cannot be named carries no part of an identity.
func TestNamesProofsMatchTheSerializedSnapshotRecords(t *testing.T) {
	snapshot := syntheticLiveShapedSnapshot(t)
	resolved := names.NewResolver(model.NewIdentity("fixture-host", [32]byte{1})).Resolve(snapshot, snapshot.GeneratedAt)
	envelope, err := resolved.Envelope(names.OpenMemory(snapshot.Host.ID).View(), api.MaxJSON)
	if err != nil {
		t.Fatal(err)
	}
	decode := func(value any, target any) {
		t.Helper()
		encoded, err := json.Marshal(value)
		if err == nil {
			err = json.Unmarshal(encoded, target)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	var page struct {
		LaunchdDefinitions []map[string]any
		Exposures          []map[string]any
	}
	var served struct {
		HostID           string
		Mode             string
		Targets          []map[string]any
		TargetsTruncated bool
	}
	decode(snapshot, &page)
	decode(envelope, &served)
	if served.HostID != snapshot.Host.ID || served.Mode != snapshot.Mode || served.TargetsTruncated || len(served.Targets) != len(page.LaunchdDefinitions)+len(page.Exposures) {
		t.Fatal("the envelope does not describe every scheduled definition and route of the snapshot")
	}
	records := map[string]map[string]any{}
	for _, row := range page.LaunchdDefinitions {
		records["scheduled/"+row["id"].(string)] = row
	}
	for _, row := range page.Exposures {
		records["route/"+row["id"].(string)] = row
	}
	nameable := map[string]int{}
	for _, target := range served.Targets {
		kind := target["kind"].(string)
		row, listed := records[kind+"/"+target["recordId"].(string)]
		if !listed {
			t.Fatal("a target is no record of the snapshot")
		}
		if target["nameable"] != true {
			if target["reason"] == nil || target["key"] != nil || target["binding"] != nil || target["record"] != nil {
				t.Fatal("a record that cannot be named carries a part of an identity")
			}
			continue
		}
		proof := target["record"].(map[string]any)
		if _, timed := proof["observedAt"]; timed || len(proof) < 3 || target["current"] != true {
			t.Fatal("a proof is dated, incomplete or not of the current observation")
		}
		for field, value := range proof {
			if recorded, present := row[field]; !present || !reflect.DeepEqual(recorded, value) {
				t.Fatal("a proof field differs from the snapshot record:", kind, field)
			}
		}
		nameable[kind]++
	}
	// The authored snapshot holds one parsed definition beside two files that
	// are no job definition, and configured routes.
	if nameable["scheduled"] != 1 || nameable["route"] == 0 {
		t.Fatal("the live-shaped snapshot offers no target of each kind", nameable)
	}
}

// webSnapshot serves one authored snapshot to the handler.
type webSnapshot struct{ snapshot model.Snapshot }

func (s webSnapshot) Snapshot() model.Snapshot { return s.snapshot }

// encodeSyntheticNames is the names route's own answer for four authored
// names: one given to the parsed definition of the live-shaped snapshot, two
// given to routes, of which one is reconfigured and one removed before the
// envelope is read, and one given to a program. The page fixture is the
// snapshot before those changes, so the envelope holds a matched, a changed
// and an absent name and one route proof that the page's own records do not
// confirm. The live-shaped snapshot has no verified boot, so its listeners
// have no confirmed process and the service lists no process target for it.
// The envelope is therefore resolved against a later snapshot in which both
// processes are confirmed listener owners with an executable path and a
// directory: it holds a matched process entry and two process targets whose
// proofs the page's own records, which carry neither field, do not confirm.
// Name IDs are random and save times are the clock's: both are replaced by
// fixed values, and nothing else of the response is touched. No file, host
// or production state is read.
func encodeSyntheticNames(t *testing.T) ([]byte, []byte) {
	t.Helper()
	snapshot := syntheticLiveShapedSnapshot(t)
	resolver := names.NewResolver(model.NewIdentity("fixture-host", [32]byte{1}))
	store := names.OpenMemory(snapshot.Host.ID)
	// The later snapshot's processes: the same records, confirmed as the
	// owners of their listeners. The slices are copied, so the page fixture's
	// snapshot is not changed.
	confirmed := snapshot
	confirmed.Processes = append([]model.Process{}, snapshot.Processes...)
	confirmed.Listeners = append([]model.Listener{}, snapshot.Listeners...)
	if len(confirmed.Processes) != 2 || len(confirmed.Listeners) != 2 {
		t.Fatal("the live-shaped snapshot does not hold the two synthetic processes")
	}
	programs := [][2]string{{"/fixture/tools/server", "/fixture/project"}, {"/fixture/tools/second", "/fixture/other"}}
	for i := range confirmed.Processes {
		row := &confirmed.Processes[i]
		if row.ExecutablePath != nil || row.CWD != nil || confirmed.Listeners[i].ProcessID != nil {
			t.Fatal("the live-shaped snapshot already confirms a process")
		}
		row.IdentityAuthoritative, row.ExecutablePath, row.ExecutablePathReason, row.CWD, row.CWDReason = true, model.Pointer(programs[i][0]), nil, model.Pointer(programs[i][1]), nil
		confirmed.Listeners[i].ProcessID, confirmed.Listeners[i].ProcessReason = model.Pointer(row.ID), nil
	}
	resolved := resolver.Resolve(confirmed, snapshot.GeneratedAt)
	save := func(kind names.Kind, recordID, name string) {
		t.Helper()
		target, found := resolved.Find(kind, recordID)
		if !found || !target.Nameable || !target.Current {
			t.Fatal("synthetic record cannot be named:", name)
		}
		association := names.Association{Kind: kind, Key: *target.Key, Binding: *target.Binding}
		var err error
		if kind == names.KindProcess {
			_, err = store.SaveSettings(association, names.Settings{Name: name, Note: "Synthetic note of a program"}, 0)
		} else {
			_, err = store.Save(association, name, 0)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	definition := ""
	for _, row := range snapshot.LaunchdDefinitions {
		if target, found := resolved.Find(names.KindScheduled, row.ID); found && target.Nameable {
			definition = row.ID
		}
	}
	var routes []int
	for i, row := range snapshot.Exposures {
		if target, found := resolved.Find(names.KindRoute, row.ID); found && target.Nameable {
			routes = append(routes, i)
		}
	}
	if definition == "" || len(routes) < 2 {
		t.Fatal("the live-shaped snapshot offers too few records to name")
	}
	changed, removed := routes[0], routes[1]
	save(names.KindScheduled, definition, "Synthetic nightly job")
	save(names.KindRoute, snapshot.Exposures[changed].ID, "Synthetic preview")
	save(names.KindRoute, snapshot.Exposures[removed].ID, "Synthetic service")
	save(names.KindProcess, confirmed.Processes[0].ID, "Synthetic program")
	later := confirmed
	later.Exposures = nil
	for i, row := range snapshot.Exposures {
		if i == removed {
			continue
		}
		if i == changed {
			row.Target += "/reconfigured"
		}
		later.Exposures = append(later.Exposures, row)
	}
	service := &api.Names{Store: store, Resolver: resolver, Now: func() time.Time { return later.GeneratedAt }}
	handler, err := api.New(api.Config{Store: webSnapshot{later}, Names: service, Token: "synthetic-test-token", Authority: "127.0.0.1:8123", Assets: fstest.MapFS{"index.html": {Data: []byte("public")}}})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest("GET", "http://127.0.0.1:8123/api/v1/names", nil)
	request.Header.Set("Authorization", "Bearer synthetic-test-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != 200 {
		t.Fatal("synthetic names response unavailable", response.Code)
	}
	var envelope map[string]any
	if err = json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	rows, _ := envelope["names"].([]any)
	targets, _ := envelope["targets"].([]any)
	if len(rows) != 4 || len(targets) == 0 {
		t.Fatal("synthetic names envelope has an unexpected shape")
	}
	described := 0
	for _, value := range targets {
		if target := value.(map[string]any); target["kind"] == string(names.KindProcess) && target["nameable"] == true {
			described++
		}
	}
	if described != 2 || envelope["namesSchemaVersion"] != names.SchemaVersion {
		t.Fatal("synthetic names envelope does not describe both processes")
	}
	// The answer to one accepted edit, taken before the read is rewritten: the
	// hidden choice of the process entry is set through the route itself.
	program := rows[3].(map[string]any)
	body, _ := json.Marshal(map[string]any{"nameId": program["nameId"], "name": program["name"], "note": program["note"], "hidden": true, "ifRevision": program["revision"]})
	post := httptest.NewRequest("POST", "http://127.0.0.1:8123/api/v1/names/save", bytes.NewReader(body))
	post.Header.Set("Authorization", "Bearer synthetic-test-token")
	post.Header.Set("Origin", "http://127.0.0.1:8123")
	post.Header.Set("Content-Type", "application/json")
	answered := httptest.NewRecorder()
	handler.ServeHTTP(answered, post)
	var answer map[string]any
	if answered.Code != 200 || json.Unmarshal(answered.Body.Bytes(), &answer) != nil {
		t.Fatal("synthetic names edit was refused", answered.Code)
	}
	if answer["subject"] != program["nameId"] || len(answer) != len(envelope)+1 {
		t.Fatal("the edit answer does not add the subject of the edit to the envelope")
	}
	fixed := map[string]string{}
	resolutions := make([]any, 0, len(rows))
	for i, value := range rows {
		row := value.(map[string]any)
		id := strings.Repeat("0", 31) + strconv.Itoa(i+1)
		fixed[row["nameId"].(string)] = id
		row["nameId"], row["savedAt"] = id, "2026-10-02T12:35:00Z"
		resolutions = append(resolutions, row["resolution"])
	}
	if !reflect.DeepEqual(resolutions, []any{string(names.Matched), string(names.Changed), string(names.NotPresent), string(names.Matched)}) {
		t.Fatal("synthetic names resolve unexpectedly:", resolutions)
	}
	for _, value := range targets {
		target := value.(map[string]any)
		if id, named := target["nameId"].(string); named {
			target["nameId"] = fixed[id]
		}
	}
	// The same fixed values in the edit answer, its subject included.
	for _, value := range answer["names"].([]any) {
		row := value.(map[string]any)
		row["nameId"], row["savedAt"] = fixed[row["nameId"].(string)], "2026-10-02T12:35:00Z"
	}
	for _, value := range answer["targets"].([]any) {
		target := value.(map[string]any)
		if id, named := target["nameId"].(string); named {
			target["nameId"] = fixed[id]
		}
	}
	answer["subject"] = fixed[answer["subject"].(string)]
	encoded, err := json.MarshalIndent(envelope, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	edited, err := json.MarshalIndent(answer, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(encoded, '\n'), append(edited, '\n')
}

// Set AID_WRITE_FIXTURE=1 to rewrite the fixtures, as for the snapshot. The
// second fixture is the answer to an accepted edit: the envelope that edit
// committed and its subject, which the page validates with its own rule.
func TestJavaScriptNamesFixtureMatchesGoSerialization(t *testing.T) {
	read, edited := encodeSyntheticNames(t)
	for file, encoded := range map[string][]byte{"tests/names-shaped.json": read, "tests/names-edit-shaped.json": edited} {
		if os.Getenv("AID_WRITE_FIXTURE") == "1" {
			if err := os.WriteFile(file, encoded, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		fixture, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(fixture, encoded) {
			t.Fatal("JavaScript names fixture differs from the Go serialisation of the synthetic names answer: rewrite it with AID_WRITE_FIXTURE=1:", file)
		}
	}
}
