package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jochenrieger/aid/internal/buildinfo"
	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/state"
)

const syntheticToken = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

func newHandler(t *testing.T) (*Handler, *collect.Store) {
	t.Helper()
	store := collect.NewStore(model.Host{ID: "synthetic-host"}, "fixture", "test", []collect.SourceSpec{{ID: "native", Interval: 5 * time.Second}}, time.Now(), nil)
	handler, err := New(Config{Store: store, Token: syntheticToken, Authority: "127.0.0.1:8123", Assets: fstest.MapFS{"index.html": {Data: []byte("public placeholder")}}})
	if err != nil {
		t.Fatal(err)
	}
	return handler, store
}
func request(handler *Handler, method, path, host, origin, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://127.0.0.1:8123"+path, nil)
	r.Host = host
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func TestAuthenticationHostOriginAndMethods(t *testing.T) {
	handler, _ := newHandler(t)
	cases := []struct {
		name, method, path, host, origin, token string
		code                                    int
	}{
		{"missing", "GET", "/api/v1/snapshot", "127.0.0.1:8123", "", "", 401},
		{"wrong", "GET", "/api/v1/snapshot", "127.0.0.1:8123", "", "wrong", 401},
		{"foreign-origin", "GET", "/api/v1/snapshot", "127.0.0.1:8123", "https://fixture.invalid", syntheticToken, 403},
		{"null-origin", "GET", "/api/v1/snapshot", "127.0.0.1:8123", "null", syntheticToken, 403},
		{"foreign-host", "GET", "/api/v1/snapshot", "fixture.invalid:8123", "", syntheticToken, 403},
		{"localhost-alias", "GET", "/healthz", "localhost:8123", "", "", 403},
		{"health-foreign-origin", "GET", "/healthz", "127.0.0.1:8123", "https://fixture.invalid", "", 403},
		{"same-origin", "GET", "/api/v1/snapshot", "127.0.0.1:8123", "http://127.0.0.1:8123", syntheticToken, 200},
		{"no-origin", "GET", "/api/v1/sources", "127.0.0.1:8123", "", syntheticToken, 200},
		{"post", "POST", "/api/v1/snapshot", "127.0.0.1:8123", "", syntheticToken, 405},
		{"head", "HEAD", "/healthz", "127.0.0.1:8123", "", "", 405},
		{"unknown-api", "GET", "/api/v1/execute", "127.0.0.1:8123", "", syntheticToken, 404},
		{"unknown-static", "GET", "/private", "127.0.0.1:8123", "", "", 404},
		{"query-token", "GET", "/api/v1/snapshot?token=" + syntheticToken, "127.0.0.1:8123", "", "", 401},
		{"public-shell", "GET", "/", "127.0.0.1:8123", "", "", 200},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			w := request(handler, test.method, test.path, test.host, test.origin, test.token)
			if w.Code != test.code {
				t.Fatal(w.Code, w.Body.String())
			}
			if w.Header().Get("Access-Control-Allow-Origin") != "" || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Frame-Options") != "DENY" || w.Header().Get("Content-Security-Policy") != expectedCSP {
				t.Fatal("security headers missing")
			}
			if strings.Contains(w.Body.String(), syntheticToken) {
				t.Fatal("token leaked")
			}
		})
	}
	r := httptest.NewRequest("GET", "http://127.0.0.1:8123/api/v1/snapshot", nil)
	r.Header.Add("Authorization", "Bearer "+syntheticToken)
	r.Header.Add("Authorization", "Bearer "+syntheticToken)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatal("duplicate auth accepted")
	}
}

func TestRejectedShellProvidesSafeURLGuidance(t *testing.T) {
	handler, _ := newHandler(t)
	for _, test := range []struct{ host, origin, code string }{
		{"untrusted.invalid:8123", "", "unexpected-host"},
		{"127.0.0.1:8123", "https://untrusted.invalid", "unexpected-origin"},
		{"127.0.0.1:8123", "null", "unexpected-origin"},
	} {
		w := request(handler, "GET", "/", test.host, test.origin, "")
		var body map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if w.Code != http.StatusForbidden || body["error"] != test.code || body["message"] != "Open the exact URL printed when AID started." {
			t.Fatal("missing bounded recovery guidance")
		}
		if strings.Contains(w.Body.String(), "untrusted.invalid") || strings.Contains(w.Body.String(), "synthetic-host") || len(body) != 2 {
			t.Fatal("untrusted or private data in shell error")
		}
	}
}

func TestHealthMinimalCachedReadsAndBounds(t *testing.T) {
	handler, store := newHandler(t)
	at := time.Now()
	hostile := "<script>alert('fixture')</script>"
	store.Apply("native", collect.Result{Availability: model.OK, Complete: true, Processes: []model.Process{{ID: "private-id", DisplayLabel: model.Pointer(hostile), CWD: model.Pointer("/fixture/private")}}}, at, 0)
	health := request(handler, "GET", "/healthz", "127.0.0.1:8123", "", "")
	if strings.Contains(health.Body.String(), "private") || strings.Contains(health.Body.String(), "sources") || strings.Contains(health.Body.String(), "host") {
		t.Fatal("health exposes private inventory")
	}
	generation := store.Snapshot().Generation
	for range 20 {
		w := request(handler, "GET", "/api/v1/snapshot", "127.0.0.1:8123", "", syntheticToken)
		var snapshot model.Snapshot
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &snapshot) != nil || snapshot.Generation != generation || *snapshot.Processes[0].DisplayLabel != hostile {
			t.Fatal("cached snapshot changed")
		}
		if strings.Contains(w.Body.String(), "<script>") {
			t.Fatal("JSON failed literal escaping")
		}
	}
	handler.config.MaxResponseBytes = 100
	bounded := request(handler, "GET", "/api/v1/snapshot", "127.0.0.1:8123", "", syntheticToken)
	if bounded.Code != 503 || !json.Valid(bounded.Body.Bytes()) || strings.Contains(bounded.Body.String(), "private-id") {
		t.Fatal("invalid bounded response", bounded.Code)
	}
}

func TestCachedSnapshotRouteAtAndAboveMaxResponseBytes(t *testing.T) {
	at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	specs := []collect.SourceSpec{{ID: "native", Interval: 5 * time.Second}}
	probe := collect.NewStore(model.Host{ID: "synthetic-host"}, "fixture", "test", specs, at, nil)
	probe.Apply("native", collect.Result{Availability: model.OK, Complete: true, Processes: []model.Process{{ID: "p-limit", DisplayLabel: model.Pointer("bounded-check")}}}, at, 0)
	exactJSON, err := json.Marshal(probe.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	exactLimit := len(exactJSON) + 1

	newCachedHandler := func(limit int) (*Handler, *collect.Store) {
		t.Helper()
		store := collect.NewStore(model.Host{ID: "synthetic-host"}, "fixture", "test", specs, at, nil, collect.WithMaxSnapshotBytes(limit))
		store.Apply("native", collect.Result{Availability: model.OK, Complete: true, Processes: []model.Process{{ID: "p-limit", DisplayLabel: model.Pointer("bounded-check")}}}, at, 0)
		h, err := New(Config{Store: store, Token: syntheticToken, Authority: "127.0.0.1:8123", Assets: fstest.MapFS{"index.html": {Data: []byte("ok")}}, MaxResponseBytes: limit})
		if err != nil {
			t.Fatal(err)
		}
		return h, store
	}

	atLimitHandler, atLimitStore := newCachedHandler(exactLimit)
	if raw, err := atLimitStore.SnapshotJSON(); err != nil || len(raw)+1 != exactLimit {
		t.Fatalf("expected cached snapshot at exact wire limit (%d), got len=%d err=%v", exactLimit, len(raw), err)
	}
	okResp := request(atLimitHandler, "GET", "/api/v1/snapshot", "127.0.0.1:8123", "", syntheticToken)
	if okResp.Code != http.StatusOK || len(okResp.Body.Bytes()) != exactLimit || !bytes.Equal(bytes.TrimSuffix(okResp.Body.Bytes(), []byte("\n")), exactJSON) {
		t.Fatalf("expected 200 with exact cached snapshot at wire limit (%d), got code=%d len=%d body=%s", exactLimit, okResp.Code, len(okResp.Body.Bytes()), okResp.Body.String())
	}

	overLimitHandler, overLimitStore := newCachedHandler(exactLimit - 1)
	if raw, err := overLimitStore.SnapshotJSON(); err != collect.ErrSnapshotTooLarge || raw != nil {
		t.Fatalf("expected ErrSnapshotTooLarge and nil bytes above limit, got len=%d err=%v", len(raw), err)
	}
	overResp := request(overLimitHandler, "GET", "/api/v1/snapshot", "127.0.0.1:8123", "", syntheticToken)
	var failure map[string]string
	if overResp.Code != http.StatusServiceUnavailable || json.Unmarshal(overResp.Body.Bytes(), &failure) != nil || failure["error"] != "response-limit" || strings.Contains(overResp.Body.String(), "p-limit") {
		t.Fatalf("expected 503 response-limit above limit, got code=%d body=%s", overResp.Code, overResp.Body.String())
	}
}

func TestHealthBuildProvenanceIsPublicBoundedAndSanitized(t *testing.T) {
	handler, _ := newHandler(t)
	for _, modified := range []string{"false", "true", "invalid"} {
		handler.build = buildinfo.From(&debug.BuildInfo{Main: debug.Module{Path: "/private/fixture", Version: "private-version"}, Settings: []debug.BuildSetting{
			{Key: "vcs", Value: "git"}, {Key: "vcs.revision", Value: strings.Repeat("a", 40)}, {Key: "vcs.modified", Value: modified},
			{Key: "branch", Value: "private-branch"}, {Key: "secret", Value: syntheticToken},
		}})
		response := request(handler, "GET", "/healthz", "127.0.0.1:8123", "", "")
		var body map[string]any
		if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &body) != nil || len(body) != 4 ||
			body["status"] != "ok" || body["version"] != model.CollectorVersion || body["revision"] != strings.Repeat("a", 12) {
			t.Fatal("invalid public build identity")
		}
		if len(response.Body.Bytes()) > 512 || strings.Contains(response.Body.String(), "private") || strings.Contains(response.Body.String(), syntheticToken) {
			t.Fatal("unapproved metadata in health response")
		}
		if modified == "invalid" && body["modified"] != nil || modified == "true" && body["modified"] != true || modified == "false" && body["modified"] != false {
			t.Fatal("incorrect modification provenance")
		}
	}
	handler.build = buildinfo.From(nil)
	response := request(handler, "GET", "/healthz", "127.0.0.1:8123", "", "")
	var body map[string]any
	if json.Unmarshal(response.Body.Bytes(), &body) != nil || len(body) != 4 || body["revision"] != nil || body["modified"] != nil {
		t.Fatal("absent metadata did not remain explicit null")
	}
}

func privateTemp(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "state")
}
func TestApplicationFixtureClientsShareOneSchedulerAndStop(t *testing.T) {
	dir := privateTemp(t)
	app, err := NewApplication(ApplicationConfig{StateDirectory: dir, Fixture: "healthy", Assets: fstest.MapFS{"index.html": {Data: []byte("public")}}})
	if err != nil {
		t.Fatal(err)
	}
	tokenBytes, err := os.ReadFile(app.TokenFile)
	if err != nil {
		t.Fatal(err)
	}
	token := strings.TrimSpace(string(tokenBytes))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- app.Run(ctx) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("application did not stop")
		}
	}()
	client := http.Client{Timeout: time.Second}
	for range 2 {
		for range 10 {
			r, err := http.NewRequest("GET", app.URL+"/api/v1/snapshot", nil)
			if err != nil {
				t.Fatal(err)
			}
			r.Header.Set("Authorization", "Bearer "+token)
			response, err := client.Do(r)
			if err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(response.Body)
			response.Body.Close()
			if err != nil || response.StatusCode != 200 || !strings.Contains(string(data), `"mode":"fixture"`) {
				t.Fatal("fixture API unavailable")
			}
		}
	}
	if app.Metrics().Commands.SpawnCount != 0 {
		t.Fatal("API/fixture caused subprocess launches")
	}
	if _, err := NewApplication(ApplicationConfig{StateDirectory: dir, Fixture: "healthy", Assets: fstest.MapFS{"index.html": {Data: []byte("public")}}}); err == nil {
		t.Fatal("second instance accepted")
	}
}

func TestApplicationLedgerOpensAfterStoreAndClosesBeforeLockRelease(t *testing.T) {
	assets := fstest.MapFS{"index.html": {Data: []byte("public")}}
	dir := privateTemp(t)
	opened := 0
	app, err := NewApplication(ApplicationConfig{StateDirectory: dir, Fixture: "healthy", Assets: assets, opening: func() { opened++ }})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	if app.Store == nil || app.History == nil || !app.History.Recording() || opened != 1 {
		t.Fatal("the application has no recording ledger")
	}
	// The ledger opened with the Store's identity and before the first result:
	// this instance's restart markers come first, one per history source, and
	// what the reducer made of the Store's publications follows them.
	app.History.Flush()
	snapshot, page := app.Store.Snapshot(), app.History.History(nil)
	sources := collect.HistorySourceIDs()
	if !page.Available || page.Mode != "fixture" || page.Mode != snapshot.Mode || page.HostID != snapshot.Host.ID || len(page.Entries) <= len(sources) {
		t.Fatal("the ledger does not describe the Store", page.Available, page.Mode, len(page.Entries))
	}
	for i, source := range sources {
		entry := page.Entries[i]
		if entry.Sequence != uint64(i+1) || entry.Kind != collect.HistoryKindMarker || entry.Source != source || entry.Reason == nil || *entry.Reason != collect.HistoryReasonCollectorRestarted ||
			entry.CollectorInstance == nil || *entry.CollectorInstance != snapshot.CollectorInstance {
			t.Fatal("the ledger does not start with this instance's restart markers", i)
		}
	}
	baselines := 0
	for _, entry := range page.Entries[len(sources):] {
		if entry.Kind == collect.HistoryKindMarker && *entry.Reason == collect.HistoryReasonCollectorRestarted {
			t.Fatal("a restart marker follows a reducer entry")
		}
		if entry.Kind == collect.HistoryKindBaselineEstablished {
			baselines++
		}
	}
	if baselines == 0 {
		t.Fatal("the first results did not reach the ledger")
	}
	// Fixture mode keeps the ledger in memory.
	if _, err = os.Lstat(filepath.Join(dir, state.LedgerName)); !os.IsNotExist(err) {
		t.Fatal("fixture mode opened the ledger file")
	}

	// When Close is about to release the instance lock, the ledger has closed
	// and the lock is still held.
	released := false
	app.releasing = func() {
		released = true
		if app.History.Recording() {
			t.Error("the ledger was still open when the lock was released")
		}
		lock, err := state.LockLedger(dir)
		if err == nil {
			lock.Close()
		}
		if !errors.Is(err, state.ErrStateDirectoryInUse) {
			t.Error("the instance lock was released before the ledger closed", err)
		}
	}
	app.Close()
	if !released {
		t.Fatal("Close did not release the state")
	}
	lock, err := state.LockLedger(dir)
	if err != nil {
		t.Fatal("Close kept the instance lock", err)
	}
	if err = lock.Close(); err != nil {
		t.Fatal(err)
	}
	// The closed ledger still serves what it retained.
	if closed := app.History.History(nil); !closed.Available || closed.Sequence != page.Sequence || closed.EntryCount != page.EntryCount {
		t.Fatal("the closed ledger lost its view")
	}

	// The loopback port is bound before the ledger opens: a start that cannot
	// serve never opens the ledger, and it releases the lock as well.
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	failed := privateTemp(t)
	opened = 0
	if app, err := NewApplication(ApplicationConfig{StateDirectory: failed, Fixture: "healthy", Port: listener.Addr().(*net.TCPAddr).Port, Assets: assets, opening: func() { opened++ }}); err == nil {
		app.Close()
		t.Fatal("collision silently shifted")
	}
	if opened != 0 {
		t.Fatal("a start that could not serve opened the ledger")
	}
	if lock, err = state.LockLedger(failed); err != nil {
		t.Fatal("a failed start kept the instance lock", err)
	}
	lock.Close()

	// Off serves its reason and records nothing; another value starts nothing.
	off, err := NewApplication(ApplicationConfig{StateDirectory: privateTemp(t), Fixture: "healthy", History: "off", Assets: assets})
	if err != nil {
		t.Fatal(err)
	}
	defer off.Close()
	if disabled := off.History.History(nil); off.History.Recording() || disabled.Available || disabled.Reason == nil || *disabled.Reason != collect.HistoryDisabled || len(disabled.Entries) != 0 {
		t.Fatal("history off still records")
	}
	invalid := privateTemp(t)
	if app, err := NewApplication(ApplicationConfig{StateDirectory: invalid, Fixture: "healthy", History: "sometimes", Assets: assets}); err == nil {
		app.Close()
		t.Fatal("an unknown history setting was accepted")
	}
	if _, err = os.Lstat(invalid); !os.IsNotExist(err) {
		t.Fatal("an unknown history setting touched state")
	}
}

func TestExplicitPortCollisionAndFixtureStates(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	if app, err := NewApplication(ApplicationConfig{StateDirectory: privateTemp(t), Fixture: "empty", Port: port, Assets: fstest.MapFS{"index.html": {Data: []byte("public")}}}); err == nil {
		app.Close()
		t.Fatal("collision silently shifted")
	}
	for _, preset := range collect.FixtureNames {
		t.Run(preset, func(t *testing.T) {
			app, err := NewApplication(ApplicationConfig{StateDirectory: privateTemp(t), Fixture: preset, Assets: fstest.MapFS{"index.html": {Data: []byte("public")}}})
			if err != nil {
				t.Fatal(err)
			}
			defer app.Close()
			s := app.Store.Snapshot()
			source := s.Sources[0]
			switch preset {
			case "initializing":
				if source.Freshness != model.Unknown || source.Availability != model.Initializing || len(s.Listeners) != 0 {
					t.Fatal(source)
				}
			case "empty":
				if source.Availability != model.OK || !source.Complete || len(s.Listeners) != 0 {
					t.Fatal(source)
				}
			case "partial":
				if source.Availability != model.Partial || source.Freshness != model.Fresh || source.Complete || len(s.Listeners) == 0 {
					t.Fatal(source)
				}
			case "stale":
				if source.Freshness != model.Stale || len(s.Listeners) == 0 || s.Correlations[0].Outcome != "indeterminate" {
					t.Fatal(source)
				}
			case "unavailable":
				if source.Availability != model.Unavailable || source.Freshness != model.Stale || len(s.Listeners) == 0 {
					t.Fatal(source)
				}
			case "coverage":
				if source.Availability != model.OK || source.Freshness != model.Fresh || s.Sources[1].Availability != model.OutOfScope || s.Sources[2].Availability != model.Unsupported || s.Sources[2].Diagnostics[0].Code != "disabled-unsafe-side-effects" || len(s.Projects) != 0 || len(s.Exposures) != 0 {
					t.Fatal("coverage preset does not expose disabled states")
				}
			default:
				if source.Availability != model.OK || s.Mode != "fixture" {
					t.Fatal(source)
				}
			}
			if len(s.Sources) != 7 || s.SchemaVersion != "7" || s.Generation == 0 || app.Metrics().Commands.SpawnCount != 0 {
				t.Fatal(fmt.Sprint(s.Sources))
			}
			containers := s.Sources[3]
			if containers.ID != "containers" || containers.RecordCount != len(s.Containers) || s.Containers == nil {
				t.Fatal("container fixture source contract invalid")
			}
			if preset == "initializing" {
				if containers.ObservationScopeID != nil {
					t.Fatal("initializing fixture supplied an observed scope")
				}
			} else if containers.ObservationScopeID == nil || len(*containers.ObservationScopeID) != 64 {
				t.Fatal("accepted or retained container fixture lost its scope")
			}
			for _, row := range s.Containers {
				if containers.ObservationScopeID == nil || row.EngineID != *containers.ObservationScopeID {
					t.Fatal("container fixture scope differs from its records")
				}
			}
			for _, source := range s.Sources {
				if (source.ID == "native" || source.ID == "tailscale" || source.ID == "ddev") && source.ObservationScopeID != nil {
					t.Fatal("another source supplied a container scope")
				}
			}
			if preset == "empty" || preset == "initializing" {
				if len(s.Containers) != 0 {
					t.Fatal("empty or initializing fixture retained containers")
				}
			} else if len(s.Containers) != 2 {
				t.Fatal("container fixture records missing")
			}
			definitions := s.Sources[4]
			if definitions.ID != "launchd-definitions" || definitions.RecordCount != len(s.LaunchdDefinitions) || s.LaunchdDefinitions == nil {
				t.Fatal("definition fixture source contract invalid")
			}
			if preset == "empty" || preset == "initializing" {
				if len(s.LaunchdDefinitions) != 0 {
					t.Fatal("empty fixture retained definitions")
				}
			} else if len(s.LaunchdDefinitions) != 2 {
				t.Fatal("definition fixture records missing")
			}
		})
	}
}

// The hand-written explanations.json is retired (plan 021): no code names the
// file any more, so one left in the state directory is ignored without a
// notice and without an import. A test cannot observe a stat or an open, so
// each decoy is an entry the retired reader answered in its own way (applied,
// invalid, unsafe by its mode or its kind): beside every one of them the
// application starts, publishes and serves as it does without the entry, and
// the entry stays as it was. Fixture mode stands for both modes: default tests
// never scan the host, and nothing that concerns the file differs between them.
func TestApplicationIgnoresALeftoverExplanationsFile(t *testing.T) {
	const leftover = "explanations.json"
	// While the file was applied, this entry hid the one process of a preset.
	const applied = `{"version":1,"entries":[{"reportedName":"fixture-server","explanation":"Synthetic decoy entry","hidden":true}]}`
	assets := fstest.MapFS{"index.html": {Data: []byte("public")}}
	decoys := []struct {
		name, content string
		mode          os.FileMode
		directory     bool
	}{
		{name: "applied", content: applied, mode: 0600},
		{name: "invalid", content: "{decoy", mode: 0600},
		{name: "readable by others", content: applied, mode: 0644},
		{name: "unreadable", content: applied, mode: 0000},
		{name: "directory", mode: 0700, directory: true},
	}
	// shape is what a snapshot holds without its times, its generation and its
	// collector instance, which differ between two starts on one directory. The
	// scheduled runtime rows are named by their label, since their IDs hold
	// the collector instance.
	type shape struct {
		Members, Sources, Records []string
	}
	// read starts the preset on the directory, lets the scheduler publish once
	// more when run is set, and returns the shape of the served snapshot.
	read := func(t *testing.T, dir, preset string, run bool) shape {
		t.Helper()
		app, err := NewApplication(ApplicationConfig{StateDirectory: dir, Fixture: preset, Assets: assets})
		if err != nil {
			t.Fatal("the application did not start", err)
		}
		defer app.Close()
		if run {
			generation := app.Store.Snapshot().Generation
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- app.Run(ctx) }()
			deadline := time.After(5 * time.Second)
			for app.Store.Snapshot().Generation == generation {
				select {
				case <-deadline:
					cancel()
					<-done
					t.Fatal("the scheduler published nothing")
				default:
					time.Sleep(time.Millisecond)
				}
			}
			cancel()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
		token, err := os.ReadFile(app.TokenFile)
		if err != nil {
			t.Fatal(err)
		}
		get := func(path string) string {
			r := httptest.NewRequest("GET", app.URL+path, nil)
			r.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
			w := httptest.NewRecorder()
			app.server.Handler.ServeHTTP(w, r)
			if w.Code != http.StatusOK {
				t.Fatal("route unavailable", path, w.Code)
			}
			return w.Body.String()
		}
		app.History.Flush()
		// Nothing of the entry and no catalogue is served anywhere.
		for _, path := range []string{"/api/v1/snapshot", "/api/v1/sources", "/api/v1/history", "/api/v1/names"} {
			if body := get(path); strings.Contains(body, "atalogue") || strings.Contains(body, "decoy") || strings.Contains(body, leftover) {
				t.Fatal("a response carries a catalogue or the entry", path)
			}
		}
		body := get("/api/v1/snapshot")
		var members map[string]json.RawMessage
		var served model.Snapshot
		if json.Unmarshal([]byte(body), &members) != nil || json.Unmarshal([]byte(body), &served) != nil || served.SchemaVersion != "7" {
			t.Fatal("the served snapshot is not schema 7")
		}
		out := shape{}
		for member := range members {
			out.Members = append(out.Members, member)
		}
		slices.Sort(out.Members)
		for _, source := range served.Sources {
			out.Sources = append(out.Sources, fmt.Sprint(source.ID, source.Availability, source.Freshness, source.Complete, source.RecordCount, len(source.Diagnostics)))
		}
		for _, row := range served.Processes {
			out.Records = append(out.Records, "process "+row.ID)
		}
		for _, row := range served.Listeners {
			out.Records = append(out.Records, "listener "+row.ID)
		}
		for _, row := range served.Projects {
			out.Records = append(out.Records, "project "+row.ID)
		}
		for _, row := range served.Exposures {
			out.Records = append(out.Records, "exposure "+row.ID)
		}
		for _, row := range served.Containers {
			out.Records = append(out.Records, "container "+row.ID)
		}
		for _, row := range served.LaunchdDefinitions {
			out.Records = append(out.Records, "definition "+row.ID)
		}
		for _, row := range served.LaunchdRuntime {
			out.Records = append(out.Records, "runtime "+row.Label)
		}
		for _, row := range served.LaunchdDisabled {
			out.Records = append(out.Records, "disabled "+row.Label)
		}
		for _, row := range served.Correlations {
			out.Records = append(out.Records, "correlation "+row.ID+" "+row.Outcome)
		}
		return out
	}
	for _, preset := range collect.FixtureNames {
		t.Run(preset, func(t *testing.T) {
			dir := privateTemp(t)
			name := filepath.Join(dir, leftover)
			want := read(t, dir, preset, false)
			if slices.Contains(want.Members, "catalogue") || len(want.Members) != 16 || len(want.Sources) != 7 {
				t.Fatal("the snapshot does not have its sixteen members without a catalogue", want.Members)
			}
			for _, decoy := range decoys {
				var err error
				if decoy.directory {
					err = os.Mkdir(name, decoy.mode)
				} else if err = os.WriteFile(name, []byte(decoy.content), 0600); err == nil {
					err = os.Chmod(name, decoy.mode)
				}
				if err != nil {
					t.Fatal(decoy.name, err)
				}
				before, err := os.Lstat(name)
				if err != nil {
					t.Fatal(decoy.name, err)
				}
				// The scheduled collections leave the entry alone as well.
				if got := read(t, dir, preset, preset == "healthy" && decoy.name == "applied"); !reflect.DeepEqual(got, want) {
					t.Fatal("the snapshot differs beside the entry", decoy.name, len(got.Members), len(got.Sources), len(got.Records))
				}
				after, err := os.Lstat(name)
				if err != nil || after.Mode() != before.Mode() || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
					t.Fatal("the application changed the entry", decoy.name, err)
				}
				if err = os.RemoveAll(name); err != nil {
					t.Fatal(decoy.name, err)
				}
			}
		})
	}
}

// historyPages is a synthetic provider: it serves one page and keeps the
// cursors it was asked for.
type historyPages struct {
	page    collect.HistoryPage
	cursors []*uint64
}

func (p *historyPages) History(after *uint64) collect.HistoryPage {
	p.cursors = append(p.cursors, after)
	return p.page
}

func newHistoryHandler(t *testing.T, provider collect.HistoryProvider) *Handler {
	t.Helper()
	store := collect.NewStore(model.Host{ID: "synthetic-host"}, "fixture", "test", []collect.SourceSpec{{ID: "native", Interval: 5 * time.Second}}, time.Now(), nil)
	handler, err := New(Config{Store: store, History: provider, Token: syntheticToken, Authority: "127.0.0.1:8123", Assets: fstest.MapFS{"index.html": {Data: []byte("public placeholder")}}})
	if err != nil {
		t.Fatal(err)
	}
	return handler
}

func historyRequest(handler *Handler, query string) *httptest.ResponseRecorder {
	return request(handler, "GET", "/api/v1/history"+query, "127.0.0.1:8123", "", syntheticToken)
}

// decodeHistory reads a 200 response strictly: the twelve envelope fields and
// nothing else, with every entry in the wire schema.
func decodeHistory(t *testing.T, w *httptest.ResponseRecorder) (historyResponse, []collect.HistoryEntry) {
	t.Helper()
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatal("no history response", w.Code)
	}
	var body historyResponse
	decoder := json.NewDecoder(bytes.NewReader(w.Body.Bytes()))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &fields); err != nil || len(fields) != 12 || body.Entries == nil {
		t.Fatal("the envelope does not hold its twelve fields", len(fields), err)
	}
	entries := make([]collect.HistoryEntry, len(body.Entries))
	for i, raw := range body.Entries {
		if err := json.Unmarshal(raw, &entries[i]); err != nil {
			t.Fatal(err)
		}
	}
	return body, entries
}

func historySequences(entries []collect.HistoryEntry) []uint64 {
	sequences := []uint64{}
	for _, entry := range entries {
		sequences = append(sequences, entry.Sequence)
	}
	return sequences
}

func TestHistoryRouteRejectsLikeTheSnapshotRoute(t *testing.T) {
	provider := &historyPages{page: collect.HistoryPage{HostID: "synthetic-host", Mode: "fixture", Reason: model.Pointer(collect.HistoryDisabled)}}
	handler := newHistoryHandler(t, provider)
	cases := []struct {
		name, method, query, host, origin, token string
		code                                     int
	}{
		{"missing", "GET", "", "127.0.0.1:8123", "", "", 401},
		{"wrong", "GET", "", "127.0.0.1:8123", "", "wrong", 401},
		{"query-token", "GET", "?token=" + syntheticToken, "127.0.0.1:8123", "", "", 401},
		{"unauthenticated-cursor", "GET", "?after=x", "127.0.0.1:8123", "", "", 401},
		{"foreign-origin", "GET", "", "127.0.0.1:8123", "https://fixture.invalid", syntheticToken, 403},
		{"null-origin", "GET", "", "127.0.0.1:8123", "null", syntheticToken, 403},
		{"foreign-host", "GET", "", "fixture.invalid:8123", "", syntheticToken, 403},
		{"post", "POST", "", "127.0.0.1:8123", "", syntheticToken, 405},
		{"head", "HEAD", "", "127.0.0.1:8123", "", syntheticToken, 405},
		{"delete", "DELETE", "?after=1", "127.0.0.1:8123", "", syntheticToken, 405},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			got := request(handler, test.method, "/api/v1/history"+test.query, test.host, test.origin, test.token)
			want := request(handler, test.method, "/api/v1/snapshot"+test.query, test.host, test.origin, test.token)
			if got.Code != test.code || got.Code != want.Code || got.Body.String() != want.Body.String() || !reflect.DeepEqual(got.Header(), want.Header()) {
				t.Fatal("the history route does not reject as the snapshot route does", got.Code, got.Body.String())
			}
		})
	}
	if len(provider.cursors) != 0 {
		t.Fatal("a rejected request reached the provider")
	}
	duplicate := httptest.NewRequest("GET", "http://127.0.0.1:8123/api/v1/history", nil)
	duplicate.Header.Add("Authorization", "Bearer "+syntheticToken)
	duplicate.Header.Add("Authorization", "Bearer "+syntheticToken)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, duplicate)
	if w.Code != 401 || len(provider.cursors) != 0 {
		t.Fatal("duplicate auth accepted")
	}

	w = request(handler, "GET", "/api/v1/history", "127.0.0.1:8123", "http://127.0.0.1:8123", syntheticToken)
	if w.Code != 200 || w.Header().Get("Access-Control-Allow-Origin") != "" || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Frame-Options") != "DENY" ||
		w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Referrer-Policy") != "no-referrer" || w.Header().Get("Content-Security-Policy") != expectedCSP {
		t.Fatal("security headers missing", w.Code)
	}
	if strings.Contains(w.Body.String(), syntheticToken) || len(provider.cursors) != 1 || provider.cursors[0] != nil {
		t.Fatal("the accepted request leaked the token or did not read the provider once without a cursor")
	}
}

// A fixture ledger stays in memory. Its open writes one restart marker per
// history source, which is enough to page through.
func TestHistoryFixtureEnvelopeAndCursor(t *testing.T) {
	ledger := collect.OpenLedger(collect.LedgerConfig{HostID: "synthetic-host", Instance: "synthetic-instance", Mode: "fixture"})
	defer ledger.Close()
	handler := newHistoryHandler(t, ledger)
	sources := collect.HistorySourceIDs()
	body, entries := decodeHistory(t, historyRequest(handler, ""))
	if body.HistorySchemaVersion != "1" || body.HostID != "synthetic-host" || body.Mode != "fixture" || !body.Available || body.Reason != nil ||
		body.LedgerID == nil || !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(*body.LedgerID) || body.Sequence != 4 ||
		body.RetainedFrom == nil || *body.RetainedFrom != 1 || body.Dropped != 0 || body.EntryCount != 4 || body.Truncated || len(entries) != len(sources) {
		t.Fatalf("fixture envelope: %+v", body)
	}
	for i, entry := range entries {
		if err := entry.Validate(); err != nil || entry.Sequence != uint64(i+1) || entry.Kind != collect.HistoryKindMarker || entry.Source != sources[i] ||
			*entry.Reason != collect.HistoryReasonCollectorRestarted || *entry.CollectorInstance != "synthetic-instance" {
			t.Fatal("the fixture ledger does not start with its restart markers", i, err)
		}
	}
	// With a cursor the oldest entries newer than it come first. The envelope
	// keeps describing the whole view.
	for query, want := range map[string][]uint64{
		"?after=0": {1, 2, 3, 4}, "?after=2": {3, 4}, "?after=002": {3, 4}, "?after=4": {}, "?after=9007199254740991": {},
	} {
		page, rows := decodeHistory(t, historyRequest(handler, query))
		if !slices.Equal(historySequences(rows), want) || !page.Available || *page.LedgerID != *body.LedgerID || page.Sequence != 4 || *page.RetainedFrom != 1 || page.EntryCount != 4 || page.Truncated {
			t.Fatalf("%s: sequences %v, envelope %+v", query, historySequences(rows), page)
		}
	}
	for _, query := range []string{"?", "?other=1", "?other=1&after=3", "?after", "?after=", "?after=x", "?after=-1", "?after=+1", "?after=1.5", "?after=0x10", "?after=1e3", "?after=%201", "?after=1&after=2",
		"?after=9007199254740992", "?after=18446744073709551616", "?after=00000000000000001", "?after=1;after=2", "?after=%zz", "?other=%zz", "?a;b"} {
		w := historyRequest(handler, query)
		var failure map[string]string
		if w.Code != http.StatusBadRequest || json.Unmarshal(w.Body.Bytes(), &failure) != nil || len(failure) != 1 || failure["error"] != "bad-cursor" ||
			w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Content-Security-Policy") == "" {
			t.Fatal("a malformed cursor was not refused as bad-cursor", query, w.Code)
		}
	}
}

func TestHistoryUnavailableEnvelopes(t *testing.T) {
	expect := func(step string, handler *Handler, reason collect.HistoryUnavailableReason, mode string) {
		t.Helper()
		for _, query := range []string{"", "?after=7"} {
			w := historyRequest(handler, query)
			body, entries := decodeHistory(t, w)
			if body.HistorySchemaVersion != "1" || body.HostID != "synthetic-host" || body.Mode != mode || body.Available || body.Reason == nil || *body.Reason != reason ||
				body.LedgerID != nil || body.Sequence != 0 || body.RetainedFrom != nil || body.Dropped != 0 || body.EntryCount != 0 || body.Truncated || len(entries) != 0 ||
				!strings.Contains(w.Body.String(), `"ledgerId":null`) || !strings.Contains(w.Body.String(), `"entries":[]`) {
				t.Fatalf("%s: %s", step, w.Body.String())
			}
		}
	}
	for _, reason := range historyUnavailableReasons {
		// The provider leaves the entries nil; the envelope still holds an array.
		provider := &historyPages{page: collect.HistoryPage{HostID: "synthetic-host", Mode: "live", Reason: model.Pointer(reason)}}
		expect(string(reason), newHistoryHandler(t, provider), reason, "live")
	}
	// A disabled ledger and a handler without a ledger both answer as disabled.
	disabled := collect.OpenLedger(collect.LedgerConfig{HostID: "synthetic-host", Instance: "synthetic-instance", Mode: "live", Disabled: true})
	defer disabled.Close()
	expect("history off", newHistoryHandler(t, disabled), collect.HistoryDisabled, "live")
	expect("no provider", newHistoryHandler(t, nil), collect.HistoryDisabled, "fixture")
}

// maximumEntry fills a ledger line to its last byte, which is larger than any
// entry the schema admits. The cut is about size, so the label carries the
// padding.
func maximumEntry(t *testing.T, sequence uint64) collect.HistoryEntry {
	t.Helper()
	at := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	entry := collect.HistoryEntry{Sequence: sequence, Kind: collect.HistoryKindObservedAdded, Domain: collect.HistoryDomainListener, Source: "native", EntityID: model.Pointer(strings.Repeat("a", 64)),
		After: &collect.HistoryProjection{Listener: &collect.HistoryListenerValue{Port: 4317, Family: "IPv4", Protocol: "tcp"}}, ObservedAt: &at, RecordedAt: at}
	line, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	entry.Label = strings.Repeat("x", state.LedgerLineLimit-1-len(line))
	if line, err = json.Marshal(entry); err != nil || len(line)+1 != state.LedgerLineLimit {
		t.Fatal("the synthetic entry does not fill a ledger line", err)
	}
	return entry
}

func TestHistoryResponseIsCutToAContiguousPrefix(t *testing.T) {
	large := make([]collect.HistoryEntry, collect.HistoryPageLimit)
	small := make([]collect.HistoryEntry, collect.HistoryPageLimit+1)
	for i := range small {
		small[i] = maximumEntry(t, uint64(i+1))
		if i < len(large) {
			large[i] = small[i]
		}
		small[i].Label = "worker (port 4317)"
	}
	provider := &historyPages{page: collect.HistoryPage{Available: true, LedgerID: model.Pointer(strings.Repeat("0", 32)), HostID: "synthetic-host", Mode: "live",
		Sequence: uint64(len(large)), RetainedFrom: model.Pointer(uint64(1)), EntryCount: len(large), Entries: large}}
	handler := newHistoryHandler(t, provider)
	prefix := func(step string, w *httptest.ResponseRecorder, rows []collect.HistoryEntry, truncated bool) int {
		t.Helper()
		body, entries := decodeHistory(t, w)
		if body.Truncated != truncated || !body.Available || body.Sequence != uint64(len(large)) || *body.RetainedFrom != 1 || body.EntryCount != len(large) || len(entries) > len(rows) {
			t.Fatalf("%s: truncated %t with %d entries", step, body.Truncated, len(entries))
		}
		for i, entry := range entries {
			if entry.Sequence != rows[i].Sequence || entry.Label != rows[i].Label {
				t.Fatalf("%s: entry %d is not the page's entry %d", step, i, i)
			}
		}
		return len(entries)
	}

	// A thousand lines of 8 KiB are about twice the cut.
	line := state.LedgerLineLimit - 1
	w := historyRequest(handler, "")
	kept := prefix("maximum-size entries", w, large, true)
	// The body stays within 4 MiB and has no room left for the next entry
	// with its comma.
	if spare := HistoryResponseLimit - w.Body.Len(); kept == 0 || kept == len(large) || spare < 0 || spare > line+1 {
		t.Fatalf("the cut kept %d entries in %d bytes", kept, w.Body.Len())
	}
	// A page that fits is served whole, and a provider's overlong page is cut
	// to the page limit.
	provider.page.Entries = small[:collect.HistoryPageLimit]
	if kept = prefix("small entries", historyRequest(handler, "?after=0"), small, false); kept != collect.HistoryPageLimit {
		t.Fatal("a page within the cut lost entries", kept)
	}
	provider.page.Entries = small
	if kept = prefix("overlong page", historyRequest(handler, ""), small, true); kept != collect.HistoryPageLimit {
		t.Fatal("an overlong page was not cut to the page limit", kept)
	}

	// The existing response limit applies as well: a lower one moves the cut,
	// and one below the envelope itself answers as the other routes do.
	provider.page.Entries = large
	handler.config.MaxResponseBytes = 64 << 10
	w = historyRequest(handler, "")
	if kept = prefix("lower response limit", w, large, true); kept == 0 || w.Body.Len() > 64<<10 || 64<<10-w.Body.Len() > line+1 {
		t.Fatalf("the lower limit kept %d entries in %d bytes", kept, w.Body.Len())
	}
	handler.config.MaxResponseBytes = 100
	w = historyRequest(handler, "")
	var failure map[string]string
	if w.Code != http.StatusServiceUnavailable || json.Unmarshal(w.Body.Bytes(), &failure) != nil || failure["error"] != "response-limit" || strings.Contains(w.Body.String(), "xxxx") {
		t.Fatal("invalid bounded response", w.Code)
	}
}

func TestAPIAuthBefore405Unknown404QueryRejectionAndIndexHTML(t *testing.T) {
	handler, _ := newHandler(t)
	const host, origin = "127.0.0.1:8123", "http://127.0.0.1:8123"

	// Unauthenticated requests to any /api/* path must return 401 without Allow,
	// regardless of Origin header.
	for _, method := range []string{"GET", "POST", "PUT", "DELETE", "HEAD"} {
		for _, path := range []string{"/api/v1/snapshot", namesSavePath, controlsPath, "/api/v1/does-not-exist"} {
			for _, reqOrigin := range []string{origin, "", "null", "https://untrusted.invalid"} {
				w := request(handler, method, path, host, reqOrigin, "")
				if w.Code != http.StatusUnauthorized || w.Header().Get("Allow") != "" || !strings.Contains(w.Body.String(), `"unauthorized"`) {
					t.Fatalf("unauthenticated %s %s (origin=%q): code=%d allow=%q body=%s", method, path, reqOrigin, w.Code, w.Header().Get("Allow"), w.Body.String())
				}
			}
		}
	}

	// Authenticated unknown /api/* paths (including malformed thumbnail names) return 404 regardless of method.
	for _, method := range []string{"GET", "POST", "PUT", "DELETE", "PATCH", "HEAD"} {
		for _, path := range []string{"/api/v1/unknown", "/api/v1/work/thumbnails/", "/api/v1/work/thumbnails/a/b", "/api/v1/work/thumbnails/invalid", "/api/v1/work/thumbnails/BAD.PNG"} {
			w := request(handler, method, path, host, origin, syntheticToken)
			if w.Code != http.StatusNotFound || w.Header().Get("Allow") != "" || !strings.Contains(w.Body.String(), `"route-not-found"`) {
				t.Fatalf("unknown %s %s: code=%d allow=%q body=%s", method, path, w.Code, w.Header().Get("Allow"), w.Body.String())
			}
		}
	}
	if w := request(handler, "DELETE", "/api/v1/work/thumbnails/cover.png", host, origin, syntheticToken); w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET" {
		t.Fatalf("DELETE valid thumbnail name: code=%d allow=%q", w.Code, w.Header().Get("Allow"))
	}

	// Nonexistent static paths return 404 regardless of method.
	for _, method := range []string{"GET", "POST", "DELETE"} {
		w := request(handler, method, "/nonexistent-asset", host, "", "")
		if w.Code != http.StatusNotFound || w.Header().Get("Allow") != "" {
			t.Fatalf("unknown static %s: code=%d allow=%q", method, w.Code, w.Header().Get("Allow"))
		}
	}

	// GET / and GET /index.html both return 200 directly without a 301 redirect.
	root := request(handler, "GET", "/", host, "", "")
	index := request(handler, "GET", "/index.html", host, "", "")
	if root.Code != http.StatusOK || index.Code != http.StatusOK || index.Header().Get("Location") != "" || root.Body.String() != index.Body.String() || root.Header().Get("Content-Type") != index.Header().Get("Content-Type") {
		t.Fatalf("/ vs /index.html mismatch: root=%d index=%d loc=%q", root.Code, index.Code, index.Header().Get("Location"))
	}
	if postIndex := request(handler, "POST", "/index.html", host, "", ""); postIndex.Code != http.StatusMethodNotAllowed || postIndex.Header().Get("Allow") != "GET" {
		t.Fatalf("POST /index.html: code=%d allow=%q", postIndex.Code, postIndex.Header().Get("Allow"))
	}
	rangeReq := httptest.NewRequest("GET", "http://"+host+"/index.html", nil)
	rangeReq.Host = host
	rangeReq.Header.Set("Range", "bytes=999999-")
	rangeResp := httptest.NewRecorder()
	handler.ServeHTTP(rangeResp, rangeReq)
	if rangeResp.Code != http.StatusRequestedRangeNotSatisfiable || rangeResp.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("416 /index.html lost no-store: code=%d cache-control=%q", rangeResp.Code, rangeResp.Header().Get("Cache-Control"))
	}

	// Queryless GET /api/* routes uniformly reject query strings and bare '?'.
	for _, path := range []string{"/api/v1/snapshot", "/api/v1/sources", namesPath, artifactsPath, artifactsBundlesPath + "aa-0000000000000001/members", workPath, workPreferencesPath, setupPath, workOrganizationPath, controlsPath, coversPath} {
		for _, suffix := range []string{"?x=1", "?"} {
			w := request(handler, "GET", path+suffix, host, "", syntheticToken)
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"bad-request"`) {
				t.Fatalf("GET %s%s: code=%d body=%s", path, suffix, w.Code, w.Body.String())
			}
		}
	}

	// Bare '?' (ForceQuery) is rejected uniformly across all JSON POST routes.
	for _, path := range []string{namesSavePath, namesRemovePath, namesReassociatePath, artifactsScanPath, artifactsDecidePath, artifactsPurgePath, workRefreshPath, workPreferencesSavePath, controlsPath, coversPath, setupWorkspaceSavePath, workOrganizationSavePath} {
		r := httptest.NewRequest("POST", "http://"+host+path+"?", strings.NewReader("{}"))
		r.Host = host
		r.Header.Set("Origin", origin)
		r.Header.Set("Authorization", "Bearer "+syntheticToken)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"bad-request"`) {
			t.Fatalf("POST %s?: code=%d body=%s", path, w.Code, w.Body.String())
		}
	}
}

func TestNamesMaxResponseBytesAccountsForTrailingNewline(t *testing.T) {
	setup := newNamesSetup(t, names.OpenMemory("synthetic-host"))
	setup.observeRoutes(namesAt, nameRoute(opaque("a"), "one.example", namesAt), nameRoute(opaque("b"), "two.example", namesAt))

	full, _ := namesDo(setup.handler, "GET", namesOrigin+namesPath, "", nil)
	if full.Code != http.StatusOK {
		t.Fatalf("full names read failed: %d", full.Code)
	}
	wireLen := full.Body.Len()
	if wireLen == 0 || full.Body.Bytes()[wireLen-1] != '\n' {
		t.Fatalf("expected trailing newline on names response")
	}

	// Exact wire length fits without truncation; one byte less truncates targets and stays within limit.
	setup.handler.config.MaxResponseBytes = wireLen
	atLimit, _ := namesDo(setup.handler, "GET", namesOrigin+namesPath, "", nil)
	if atLimit.Code != http.StatusOK || atLimit.Body.Len() != wireLen {
		t.Fatalf("at exact wire limit (%d): code=%d len=%d", wireLen, atLimit.Code, atLimit.Body.Len())
	}

	setup.handler.config.MaxResponseBytes = wireLen - 1
	belowLimit, _ := namesDo(setup.handler, "GET", namesOrigin+namesPath, "", nil)
	if belowLimit.Code != http.StatusOK || belowLimit.Body.Len() > wireLen-1 || !strings.Contains(belowLimit.Body.String(), `"targetsTruncated":true`) {
		t.Fatalf("one byte below wire limit (%d): code=%d len=%d body=%s", wireLen-1, belowLimit.Code, belowLimit.Body.Len(), belowLimit.Body.String())
	}
}
