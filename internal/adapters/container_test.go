//go:build unix

package adapters

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/platform"
)

func containerTestIdentity() *model.Identity {
	return model.NewIdentity("synthetic-host", [32]byte{1})
}

func authoredContainer(sourceID string) map[string]any {
	return map[string]any{"Id": sourceID, "Names": []any{"/fixture"}, "State": "running", "Ports": []any{}}
}

func parseAuthoredContainers(t *testing.T, rows []any) collect.Result {
	t.Helper()
	data, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	identity := containerTestIdentity()
	return ParseContainers(data, identity, identity.ID("synthetic-engine"), time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC))
}

func TestContainerDecoderWhitelistAndReportedSemantics(t *testing.T) {
	row := authoredContainer(strings.Repeat("a", 64))
	row["Health"] = map[string]any{"Status": "healthy", "Log": "private-health-log"}
	row["Ports"] = []any{
		map[string]any{"PrivatePort": 80, "Type": "tcp", "PublicPort": 8080, "IP": "127.0.0.1"},
		map[string]any{"PrivatePort": 90, "Type": "udp"},
		map[string]any{"PrivatePort": 100, "Type": "sctp", "PublicPort": 10000, "IP": ""},
	}
	row["Image"], row["Command"], row["Mounts"], row["Labels"], row["Env"] = "private-image", "private-command", "private-mount", "private-label", "private-env"
	row["Status"] = "Human prose must not influence reported state"
	out := parseAuthoredContainers(t, []any{row})
	if out.Availability != model.OK || !out.Complete || len(out.Containers) != 1 {
		t.Fatal("valid inventory did not remain complete")
	}
	if out.ObservationScopeID == nil || *out.ObservationScopeID != out.Containers[0].EngineID {
		t.Fatal("accepted inventory scope differs from engine namespace")
	}
	c := out.Containers[0]
	if !containerHexID(c.ID) || !containerHexID(c.EngineID) || c.ContainerID != row["Id"] || c.SourceID != "containers" || *c.State != "running" || *c.ReportedHealth != "healthy" || len(c.Ports) != 3 || c.Ports[1].PublicPort != nil || c.Ports[1].BindAddress != nil || c.Ports[2].PublicPort == nil || c.Ports[2].BindAddress != nil {
		t.Fatal("source state or publication semantics were changed")
	}
	encoded, _ := json.Marshal(out)
	if strings.Contains(string(encoded), "private-") || strings.Contains(string(encoded), "Human prose") {
		t.Fatal("non-whitelisted fields escaped the decoder")
	}
	delete(row, "Health")
	row["Names"] = []any{}
	row["Ports"] = []any{}
	out = parseAuthoredContainers(t, []any{row})
	if out.Availability != model.OK || !out.Complete || out.Containers[0].ReportedHealth != nil || out.Containers[0].Names == nil || out.Containers[0].Ports == nil {
		t.Fatal("absent health or empty reported arrays became incomplete")
	}
}

func TestContainerDecoderMissingAndInvalidFieldsArePartial(t *testing.T) {
	for name, change := range map[string]func(map[string]any){
		"missing state":  func(row map[string]any) { delete(row, "State") },
		"unknown state":  func(row map[string]any) { row["State"] = "stopped" },
		"null state":     func(row map[string]any) { row["State"] = nil },
		"missing names":  func(row map[string]any) { delete(row, "Names") },
		"null names":     func(row map[string]any) { row["Names"] = nil },
		"invalid names":  func(row map[string]any) { row["Names"] = []any{true, "kept", strings.Repeat("x", 257)} },
		"name bytes":     func(row map[string]any) { row["Names"] = []any{strings.Repeat("é", 129)} },
		"missing ports":  func(row map[string]any) { delete(row, "Ports") },
		"null ports":     func(row map[string]any) { row["Ports"] = nil },
		"invalid health": func(row map[string]any) { row["Health"] = map[string]any{"Status": "ok"} },
		"empty health":   func(row map[string]any) { row["Health"] = map[string]any{} },
	} {
		t.Run(name, func(t *testing.T) {
			row := authoredContainer(strings.Repeat("a", 64))
			change(row)
			out := parseAuthoredContainers(t, []any{row})
			if out.Availability != model.Partial || out.Complete || len(out.Containers) != 1 || len(out.Diagnostics) != 1 || out.Containers[0].Names == nil || out.Containers[0].Ports == nil {
				t.Fatal("invalid optional fields did not preserve a partial typed record")
			}
			if strings.Contains(name, "state") && out.Containers[0].State != nil {
				t.Fatal("unknown state was invented")
			}
			if strings.Contains(name, "health") && out.Containers[0].ReportedHealth != nil {
				t.Fatal("unknown health was invented")
			}
			if name == "invalid names" && !reflect.DeepEqual(out.Containers[0].Names, []string{"kept"}) {
				t.Fatal("invalid names were retained")
			}
		})
	}
	row := authoredContainer(strings.Repeat("a", 64))
	row["Names"] = []any{strings.Repeat("é", 128), "<img src=x onerror=fixture>"}
	out := parseAuthoredContainers(t, []any{row})
	if out.Availability != model.OK || len(out.Containers[0].Names) != 2 {
		t.Fatal("valid byte-bound names or literal text were discarded")
	}
}

func TestContainerDecoderRejectsInvalidPortMappings(t *testing.T) {
	for name, port := range map[string]any{
		"missing private":       map[string]any{"Type": "tcp"},
		"zero private":          map[string]any{"PrivatePort": 0, "Type": "tcp"},
		"high private":          map[string]any{"PrivatePort": 65536, "Type": "tcp"},
		"fractional":            map[string]any{"PrivatePort": 80.5, "Type": "tcp"},
		"wrong type":            map[string]any{"PrivatePort": "80", "Type": "tcp"},
		"unknown protocol":      map[string]any{"PrivatePort": 80, "Type": "http"},
		"zero public":           map[string]any{"PrivatePort": 80, "Type": "tcp", "PublicPort": 0},
		"invalid bind":          map[string]any{"PrivatePort": 80, "Type": "tcp", "PublicPort": 8080, "IP": "localhost"},
		"bind without public":   map[string]any{"PrivatePort": 80, "Type": "tcp", "IP": "127.0.0.1"},
		"bind with null public": map[string]any{"PrivatePort": 80, "Type": "tcp", "PublicPort": nil, "IP": "127.0.0.1"},
		"zone bind":             map[string]any{"PrivatePort": 80, "Type": "tcp", "PublicPort": 8080, "IP": "fe80::1%en0"},
		"non-object":            "invalid",
	} {
		t.Run(name, func(t *testing.T) {
			row := authoredContainer(strings.Repeat("a", 64))
			row["Ports"] = []any{port, map[string]any{"PrivatePort": 65535, "Type": "udp", "PublicPort": 1, "IP": "::"}}
			out := parseAuthoredContainers(t, []any{row})
			if out.Availability != model.Partial || out.Complete || len(out.Containers[0].Ports) != 1 || *out.Containers[0].Ports[0].BindAddress != "::" {
				t.Fatal("malformed supplied mapping established a port")
			}
		})
	}
}

func TestContainerDecoderDropsInvalidAndAmbiguousIdentities(t *testing.T) {
	a := authoredContainer(strings.Repeat("a", 64))
	b := authoredContainer(strings.Repeat("a", 64))
	b["State"] = "exited"
	out := parseAuthoredContainers(t, []any{a, b, authoredContainer("abbreviated"), authoredContainer(strings.Repeat("A", 64)), nil, authoredContainer(strings.Repeat("c", 64))})
	if out.Availability != model.Partial || len(out.Containers) != 1 || out.Containers[0].ContainerID != strings.Repeat("c", 64) {
		t.Fatal("an invalid or ambiguous identity was selected")
	}
	identity := containerTestIdentity()
	data, _ := json.Marshal([]any{a})
	first := ParseContainers(data, identity, identity.ID("synthetic-engine", "first"), time.Now())
	second := ParseContainers(data, identity, identity.ID("synthetic-engine", "second"), time.Now())
	if first.Containers[0].ID == second.Containers[0].ID || first.Containers[0].ContainerID != second.Containers[0].ContainerID {
		t.Fatal("container identities were joined across engine namespaces")
	}
}

func TestContainerDecoderWholeResponseFailures(t *testing.T) {
	identity := containerTestIdentity()
	for _, data := range [][]byte{nil, []byte(`null`), []byte(`{}`), []byte(`[`), []byte(`[] trailing`), []byte("[\xff]")} {
		out := ParseContainers(data, identity, identity.ID("synthetic-engine"), time.Now())
		if out.Availability != model.Unavailable || out.Complete || out.ObservationScopeID != nil || len(out.Containers) != 0 {
			t.Fatal("invalid whole response established inventory")
		}
	}
	out := ParseContainers([]byte(strings.Repeat(" ", maxEngineResponse+1)), identity, identity.ID("synthetic-engine"), time.Now())
	if out.Availability != model.Unavailable || out.Diagnostics[0].Code != "containers-response-limit" {
		t.Fatal("oversized input was accepted")
	}
	for _, out := range []collect.Result{ParseContainers([]byte(`[]`), nil, identity.ID("synthetic-engine"), time.Now()), ParseContainers([]byte(`[]`), identity, "/raw/engine/path", time.Now())} {
		if out.Availability != model.Unavailable || out.Diagnostics[0].Code != "containers-identity-unavailable" {
			t.Fatal("unverified namespace was accepted")
		}
	}
	if out := parseAuthoredContainers(t, []any{}); out.Availability != model.OK || !out.Complete || out.ObservationScopeID == nil || *out.ObservationScopeID != identity.ID("synthetic-engine") || out.Containers == nil || len(out.Containers) != 0 {
		t.Fatal("complete empty inventory was not distinguished")
	}
	if out := parseAuthoredContainers(t, []any{nil}); out.Availability != model.Partial || out.ObservationScopeID == nil || *out.ObservationScopeID != identity.ID("synthetic-engine") || len(out.Containers) != 0 {
		t.Fatal("partial empty inventory lost verified engine namespace")
	}
}

func TestContainerDecoderRecordAndNestedBounds(t *testing.T) {
	rows := make([]any, MaxContainers+1)
	for i := range rows {
		rows[i] = authoredContainer(fmt.Sprintf("%064x", i+1))
	}
	out := parseAuthoredContainers(t, rows)
	if out.Availability != model.Partial || len(out.Containers) != MaxContainers {
		t.Fatal("record bound was not partial and bounded")
	}
	rows[len(rows)-1] = authoredContainer(fmt.Sprintf("%064x", 1))
	out = parseAuthoredContainers(t, rows)
	if len(out.Containers) != MaxContainers-1 {
		t.Fatal("later duplicate outside the record bound retained an ambiguous row")
	}
	row := authoredContainer(strings.Repeat("a", 64))
	names := make([]any, maxContainerNames+1)
	for i := range names {
		names[i] = "fixture"
	}
	ports := make([]any, maxContainerPorts+1)
	for i := range ports {
		ports[i] = map[string]any{"PrivatePort": 80, "Type": "tcp"}
	}
	row["Names"], row["Ports"] = names, ports
	out = parseAuthoredContainers(t, []any{row})
	if out.Availability != model.Partial || len(out.Containers[0].Names) != maxContainerNames || len(out.Containers[0].Ports) != maxContainerPorts {
		t.Fatal("nested bounds were not enforced")
	}
}

func TestContainerDecoderNullOptionalFieldsAndRetentionCap(t *testing.T) {
	row := authoredContainer(strings.Repeat("b", 64))
	row["Health"] = nil
	row["Ports"] = []any{
		map[string]any{"PrivatePort": 80, "Type": "tcp", "PublicPort": nil, "IP": nil},
		map[string]any{"PrivatePort": 443, "Type": "tcp", "PublicPort": 8443, "IP": nil},
	}
	out := parseAuthoredContainers(t, []any{row})
	if out.Availability != model.OK || !out.Complete || len(out.Containers) != 1 || out.Containers[0].ReportedHealth != nil || len(out.Containers[0].Ports) != 2 {
		t.Fatalf("null optional fields degraded inventory: %+v", out)
	}
	if out.Containers[0].Ports[0].PublicPort != nil || out.Containers[0].Ports[0].BindAddress != nil ||
		out.Containers[0].Ports[1].PublicPort == nil || *out.Containers[0].Ports[1].PublicPort != 8443 || out.Containers[0].Ports[1].BindAddress != nil {
		t.Fatalf("unexpected port decoding for null fields: %+v", out.Containers[0].Ports)
	}

	// Leading malformed rows must not consume MaxContainers retention slots.
	rows := make([]any, 0, MaxContainers+3)
	rows = append(rows, nil, authoredContainer("bad-id"), map[string]any{"Id": 42})
	for i := range MaxContainers {
		rows = append(rows, authoredContainer(fmt.Sprintf("%064x", i+1)))
	}
	out = parseAuthoredContainers(t, rows)
	if out.Availability != model.Partial || len(out.Containers) != MaxContainers {
		t.Fatalf("invalid leading rows consumed retention slots: availability=%s count=%d", out.Availability, len(out.Containers))
	}

	// Exceeding maxContainerScanRows stops scanning and marks inventory partial.
	many := make([]any, maxContainerScanRows+5)
	for i := range many {
		many[i] = nil
	}
	out = parseAuthoredContainers(t, many)
	if out.Availability != model.Partial || out.Complete || len(out.Containers) != 0 {
		t.Fatalf("excessive scanned rows were not marked partial: %+v", out)
	}
}

func newContainerSourceFixture(t *testing.T, at *time.Time) (*containerEngineFixture, *containersSource, *collect.Store) {
	t.Helper()
	f := newContainerEngineFixture(t)
	data, _ := json.Marshal([]any{authoredContainer(strings.Repeat("a", 64))})
	f.Engine.Lock()
	f.Engine.Containers = string(data)
	f.Engine.Unlock()
	identity := containerTestIdentity()
	source := ContainersSource(ContainerConfig{Identity: identity, Home: f.Home, Getenv: f.Getenv, UID: os.Getuid(), Peers: f.Peers, Products: []EngineProduct{testProduct}, DefaultSocket: f.DefaultSocket(), Now: func() time.Time { return *at }}).(*containersSource)
	store := collect.NewStore(model.Host{ID: "synthetic-host"}, "fixture", "synthetic-instance", []collect.SourceSpec{source.Spec()}, *at, nil)
	return f, source, store
}

func collectContainersIntoStore(source *containersSource, store *collect.Store, at time.Time) collect.Result {
	out := source.Collect(context.Background())
	store.Apply(source.Spec().ID, out, at, 0)
	return out
}

func TestContainerSourceRetainsDatedSameScopeFailures(t *testing.T) {
	for name, arrange := range map[string]func(*containerEngineFixture){
		"http failure": func(f *containerEngineFixture) {
			f.Engine.Lock()
			f.Engine.Status = http.StatusInternalServerError
			f.Engine.Unlock()
		},
		"malformed list": func(f *containerEngineFixture) { f.Engine.Lock(); f.Engine.Containers = `{}`; f.Engine.Unlock() },
		"missing socket": func(f *containerEngineFixture) {
			f.Engine.Server.Close()
			os.Remove(filepath.Join(f.Home, testProduct.Socket))
		},
		"unknown selection": func(f *containerEngineFixture) { os.RemoveAll(filepath.Join(f.Home, ".docker", "contexts")) },
	} {
		t.Run(name, func(t *testing.T) {
			at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
			f, source, store := newContainerSourceFixture(t, &at)
			collectContainersIntoStore(source, store, at)
			before := store.Snapshot()
			if len(before.Containers) != 1 || !before.Sources[0].Complete {
				t.Fatal("synthetic seed failed")
			}
			arrange(f)
			at = at.Add(time.Second)
			out := collectContainersIntoStore(source, store, at)
			after := store.Snapshot()
			if out.Availability != model.Unavailable || out.DiscardPrevious || len(after.Containers) != 1 || after.Containers[0].ID != before.Containers[0].ID || after.Sources[0].Freshness != model.Stale || !after.Sources[0].ObservationTime.Equal(*before.Sources[0].ObservationTime) || after.Sources[0].ObservationGeneration != before.Sources[0].ObservationGeneration || after.Sources[0].ObservationScopeID == nil || before.Sources[0].ObservationScopeID == nil || *after.Sources[0].ObservationScopeID != *before.Sources[0].ObservationScopeID {
				t.Fatal("same-scope failure invented absence or changed observation evidence")
			}
		})
	}
}

func TestContainerSourceInvalidatesChangedScopeEvenWhenReadFails(t *testing.T) {
	for name, arrange := range map[string]func(*containerEngineFixture){
		"selection": func(f *containerEngineFixture) {
			f.Context("other", "unix://"+filepath.Join(f.Home, testProduct.Socket))
			f.Env["DOCKER_CONTEXT"] = "other"
			f.Engine.Lock()
			f.Engine.Status = http.StatusInternalServerError
			f.Engine.Unlock()
		},
		"selection missing socket": func(f *containerEngineFixture) {
			f.Context("other", "unix://"+filepath.Join(f.Home, testProduct.Socket))
			f.Env["DOCKER_CONTEXT"] = "other"
			f.Engine.Server.Close()
			os.Remove(filepath.Join(f.Home, testProduct.Socket))
		},
		"socket": func(f *containerEngineFixture) {
			socket := filepath.Join(f.Home, testProduct.Socket)
			if err := os.Rename(socket, socket+".old"); err != nil {
				f.T.Fatal(err)
			}
			f.ResetEngine()
			f.installHandler()
			f.Engine.Lock()
			f.Engine.Status = http.StatusInternalServerError
			f.Engine.Unlock()
		},
		"pid": func(f *containerEngineFixture) {
			f.Peers.PID++
			f.Engine.Lock()
			f.Engine.Status = http.StatusInternalServerError
			f.Engine.Unlock()
		},
		"start": func(f *containerEngineFixture) {
			f.Peers.Start = f.Peers.Start.Add(time.Second)
			f.Engine.Lock()
			f.Engine.Version = `{"ApiVersion":"1.53","MinAPIVersion":"1.24"}`
			f.Engine.Unlock()
		},
		"listener race": func(f *containerEngineFixture) { f.Peers.Restarted = true },
	} {
		t.Run(name, func(t *testing.T) {
			at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
			f, source, store := newContainerSourceFixture(t, &at)
			collectContainersIntoStore(source, store, at)
			before := store.Snapshot()
			arrange(f)
			at = at.Add(time.Second)
			out := collectContainersIntoStore(source, store, at)
			after := store.Snapshot()
			state := after.Sources[0]
			if out.Availability != model.Unavailable || !out.DiscardPrevious || len(after.Containers) != 0 || state.RecordCount != 0 || state.LastSuccess != nil || state.ObservationTime != nil || state.ObservationScopeID != nil || state.Freshness != model.Unknown || state.ObservationGeneration != before.Sources[0].ObservationGeneration {
				t.Fatal("failed new engine retained the old namespace or falsified availability")
			}
		})
	}
}

func TestContainerSourceRecoveryAndOutOfScope(t *testing.T) {
	at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	f, source, store := newContainerSourceFixture(t, &at)
	collectContainersIntoStore(source, store, at)
	initial := store.Snapshot()
	f.Peers.PID++
	f.Engine.Lock()
	f.Engine.Status = http.StatusInternalServerError
	f.Engine.Unlock()
	at = at.Add(time.Second)
	collectContainersIntoStore(source, store, at)
	f.Engine.Lock()
	f.Engine.Status = 0
	f.Engine.Unlock()
	at = at.Add(time.Second)
	out := collectContainersIntoStore(source, store, at)
	recovered := store.Snapshot()
	if out.Availability != model.OK || len(recovered.Containers) != 1 || recovered.Containers[0].ID == initial.Containers[0].ID || recovered.Sources[0].ObservationGeneration <= initial.Sources[0].ObservationGeneration {
		t.Fatal("recovery did not establish a new engine namespace")
	}
	f.Env["DOCKER_HOST"] = "tcp://198.51.100.7:2375"
	beforeRequests := len(f.seen())
	at = at.Add(time.Second)
	out = collectContainersIntoStore(source, store, at)
	if out.Availability != model.OutOfScope || len(store.Snapshot().Containers) != 0 || store.Snapshot().Sources[0].ObservationScopeID != nil || len(f.seen()) != beforeRequests {
		t.Fatal("out-of-scope selection retained inventory or received a request")
	}
	delete(f.Env, "DOCKER_HOST")
	at = at.Add(time.Second)
	collectContainersIntoStore(source, store, at)
	if len(store.Snapshot().Containers) != 1 {
		t.Fatal("local source did not recover after out-of-scope selection")
	}
}

func TestContainerSourceConfigurationAndBudget(t *testing.T) {
	for reason, wanted := range map[string]model.Availability{platform.UnsupportedPlatform: model.Unsupported, "native-bridge-not-built": model.Unavailable} {
		source := ContainersSource(ContainerConfig{Identity: containerTestIdentity(), Home: "/synthetic", PeersReason: reason})
		if source.Spec().Disabled != wanted || source.Collect(context.Background()).Availability != wanted {
			t.Fatal("unsupported or bridge-unavailable source was not explicit")
		}
	}
	at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	f, source, _ := newContainerSourceFixture(t, &at)
	if source.Spec().Interval != 30*time.Second || source.Spec().Timeout != 4*time.Second || source.config.EngineBudget != 3*time.Second || source.config.PublishReserve != 500*time.Millisecond {
		t.Fatal("source scheduling defaults changed")
	}
	// Removing authored registry data proves this source does not depend on DDEV.
	if err := os.RemoveAll(filepath.Join(f.Home, ".ddev")); err != nil {
		t.Fatal(err)
	}
	if out := source.Collect(context.Background()); out.Availability != model.OK {
		t.Fatal("container source depended on a DDEV registry")
	}
	ddev := DDEVSource(DDEVConfig{Identity: containerTestIdentity(), Home: f.Home, Getenv: f.Getenv, UID: os.Getuid(), Peers: f.Peers}).(*ddev)
	if source.engine == ddev.engine {
		t.Fatal("scheduled sources share one-caller Engine")
	}
	f.Engine.Lock()
	f.Engine.Delay = 300 * time.Millisecond
	f.Engine.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	source.config.PublishReserve = 100 * time.Millisecond
	out := source.Collect(ctx)
	if out.Availability != model.Unavailable || out.Diagnostics[0].Code != "engine-deadline" || ctx.Err() != nil {
		t.Fatal("engine timeout consumed the source's publication reserve")
	}
	for _, value := range []string{source.selection, source.socket, source.listener} {
		if value != "" && !containerHexID(value) {
			t.Fatal("private continuity state is not a bounded opaque fingerprint")
		}
	}
}

func TestContainerSourceConcurrentCollectRespectsContextCancellation(t *testing.T) {
	at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	f, source, _ := newContainerSourceFixture(t, &at)
	f.Engine.Lock()
	f.Engine.Delay = 400 * time.Millisecond
	f.Engine.Unlock()

	firstDone := make(chan collect.Result, 1)
	go func() {
		firstDone <- source.Collect(context.Background())
	}()
	// Wait briefly until the first Collect holds the gate during engine I/O.
	deadline := time.Now().Add(time.Second)
	for len(source.gate) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if len(source.gate) == 0 {
		t.Fatal("first Collect did not acquire gate")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	start := time.Now()
	second := source.Collect(ctx)
	elapsed := time.Since(start)
	if second.Availability != model.Unavailable || len(second.Diagnostics) == 0 || second.Diagnostics[0].Code != "engine-deadline" {
		t.Fatalf("expected deadline refusal for waiting caller, got %+v", second)
	}
	if elapsed >= 250*time.Millisecond {
		t.Fatalf("waiting Collect blocked across engine I/O (%v)", elapsed)
	}
	if first := <-firstDone; first.Availability != model.OK {
		t.Fatalf("first Collect failed: %+v", first)
	}
}
