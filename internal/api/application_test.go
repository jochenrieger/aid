package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/control"
	"github.com/jochenrieger/aid/internal/work"
)

// controlsDecoy puts a listening socket where the supervisor's would be,
// below a short private state directory, and counts who connects to it.
func controlsDecoy(t *testing.T) (stateDirectory string, connections *atomic.Int32) {
	t.Helper()
	// A socket path is short, so the directory is not the test's long one.
	base, err := os.MkdirTemp("/tmp", "aid-c-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	if base, err = filepath.EvalSymlinks(base); err != nil {
		t.Fatal(err)
	}
	stateDirectory = filepath.Join(base, "state")
	directory := control.ControlDirectory(stateDirectory)
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", filepath.Join(directory, "supervisor.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	connections = &atomic.Int32{}
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			connections.Add(1)
			connection.Close()
		}
	}()
	return stateDirectory, connections
}

func applicationControlsRequest(t *testing.T, app *Application, method, body string) *httptest.ResponseRecorder {
	t.Helper()
	token, err := os.ReadFile(app.TokenFile)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(method, app.URL+controlsPath, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	if method == "POST" {
		r.Header.Set("Origin", app.URL)
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	app.server.Handler.ServeHTTP(w, r)
	return w
}

// Fixture mode serves synthetic controls whatever else is configured: an
// injected provider is never asked, and a supervisor socket in the ordinary
// place is never connected to.
func TestApplicationFixtureControlsAreSyntheticAndOpenNoSocket(t *testing.T) {
	_, schemas := workSchemas(t)
	for _, preset := range collect.FixtureNames {
		stateDirectory, connections := controlsDecoy(t)
		injected := &syntheticControls{envelope: controlsSample()}
		app, err := NewApplication(ApplicationConfig{StateDirectory: stateDirectory, Fixture: preset, Controls: injected, Assets: fstest.MapFS{"index.html": {Data: []byte("public")}}})
		if err != nil {
			t.Fatal(preset, err)
		}
		if _, synthetic := app.Controls.(*control.Fixture); !synthetic {
			t.Fatal("fixture mode did not select the synthetic controls", preset)
		}
		w := applicationControlsRequest(t, app, "GET", "")
		envelope := controlsDecoded(t, w)
		var decoded any
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &decoded) != nil {
			t.Fatal(preset, w.Code)
		}
		if err := validateSchema(schemas["ControlsResponse"].(map[string]any), decoded, schemas, "ControlsResponse"); err != nil {
			t.Fatal(preset, err)
		}
		// The synthetic controls are inside the contract as they are: the
		// route did not have to replace them.
		if _, ok := controlsEnvelope(app.Controls.View(t.Context())); !ok {
			t.Fatal("fixture controls outside the contract", preset)
		}
		switch preset {
		case "unavailable":
			if envelope.Availability != control.AvailabilityUnavailable || envelope.Reason != control.ReasonSupervisorAbsent || len(envelope.Enrollments) != 0 {
				t.Fatal(preset, w.Body.String())
			}
		case "empty", "initializing":
			if envelope.Availability != control.AvailabilityOK || len(envelope.Enrollments) != 0 {
				t.Fatal(preset, w.Body.String())
			}
		default:
			if envelope.Availability != control.AvailabilityOK || len(envelope.Enrollments) != 3 {
				t.Fatal(preset, w.Body.String())
			}
			// Every synthetic server joins a record of the synthetic projection.
			var directory struct {
				Projects []struct {
					RecordKey string `json:"record_key"`
				} `json:"projects"`
			}
			if json.Unmarshal(app.Work.View().Directory, &directory) != nil {
				t.Fatal("no synthetic projection", preset)
			}
			for _, entry := range envelope.Enrollments {
				joined := false
				for _, project := range directory.Projects {
					joined = joined || project.RecordKey == entry.RecordKey
				}
				if !joined {
					t.Fatal("synthetic server without a record", entry.RecordKey)
				}
			}
			// One synthetic start: accepted once, a conflict when repeated.
			var start control.Entry
			for _, entry := range envelope.Enrollments {
				if entry.CanStart {
					start = entry
				}
			}
			body, _ := json.Marshal(control.Action{ID: start.ID, Action: control.ActionStart, Epoch: envelope.Epoch, Revision: start.Revision, RunID: start.RunID})
			for _, code := range []int{200, 409} {
				w := applicationControlsRequest(t, app, "POST", string(body))
				if answered := controlsDecoded(t, w); w.Code != code || len(answered.Enrollments) != 3 {
					t.Fatal(preset, "synthetic start", w.Code, w.Body.String())
				}
			}
		}
		app.Close()
		if views, acts := injected.reached(); views != 0 || acts != 0 {
			t.Fatal("fixture mode asked the injected provider", preset)
		}
		if connections.Load() != 0 {
			t.Fatal("fixture mode connected to the supervisor socket", preset)
		}
		left, err := os.ReadDir(control.ControlDirectory(stateDirectory))
		if err != nil || len(left) != 1 || left[0].Name() != "supervisor.sock" {
			t.Fatal("fixture mode changed the control directory", preset)
		}
	}
}

// Selection alone grants no source authority. None supplies no Work controls,
// and an unbound provider never reaches Work through the HTTP boundary.
func TestApplicationControlsSelectTheInjectedProviderOrTheClient(t *testing.T) {
	now := time.Now()
	injected := &syntheticControls{envelope: controlsSample()}
	if selected := applicationControls(ApplicationConfig{StateDirectory: privateTemp(t), Controls: injected}, now); selected != control.Provider(injected) {
		t.Fatal("the injected provider was not selected")
	}
	if _, synthetic := applicationControls(ApplicationConfig{StateDirectory: privateTemp(t), Controls: injected, Fixture: "healthy"}, now).(*control.Fixture); !synthetic {
		t.Fatal("the fixture did not override the injected provider")
	}
	if views, acts := injected.reached(); views != 0 || acts != 0 {
		t.Fatal("selection asked a provider")
	}

	stateDirectory := privateTemp(t)
	if err := os.Mkdir(stateDirectory, 0700); err != nil {
		t.Fatal(err)
	}
	client := applicationControls(ApplicationConfig{StateDirectory: stateDirectory}, now)
	if _, synthetic := client.(*control.Fixture); synthetic || client == nil {
		t.Fatal("no client without a fixture")
	}
	h, _ := newHandler(t)
	h.config.Controls = client
	h.config.Work = work.New(work.Config{})
	t.Cleanup(h.config.Work.(*work.Service).Close)
	bound, ok := client.(control.BoundProvider)
	if !ok {
		t.Fatal("live client lacks bound protocol")
	}
	expected, proof := bound.ViewBound(t.Context(), work.NoneContext())
	if proof != "" || expected.Availability != control.AvailabilityUnavailable || expected.Epoch != "" || len(expected.Enrollments) != 0 {
		t.Fatal("missing peer proved a source", expected, proof)
	}
	if expected.Reason != control.ReasonSupervisorAbsent && expected.Reason != control.ReasonPeerUnsupported {
		t.Fatal("unexpected missing-peer reason", expected.Reason)
	}
	w := request(h, "GET", controlsPath, "127.0.0.1:8123", "", syntheticToken)
	if envelope := controlsDecoded(t, w); w.Code != 200 || envelope.Availability != control.AvailabilityUnavailable || envelope.Reason != expected.Reason || envelope.Epoch != "" || len(envelope.Enrollments) != 0 || !strings.Contains(w.Body.String(), `"sourceContext":null`) {
		t.Fatal("status without a supervisor", w.Code, w.Body.String())
	}
	w = controlsPost(h, controlsPath, "127.0.0.1:8123", controlsHeaders(controlsOrigin, syntheticToken, "application/json"), strings.NewReader(controlsStart))
	if w.Code != 503 || !strings.Contains(w.Body.String(), `"`+control.ReasonSourceUnavailable+`"`) {
		t.Fatal("action without a supervisor", w.Code, w.Body.String())
	}
	unbound := &unboundControls{envelope: controlsSample()}
	h.config.Work = work.New(work.Config{Fixture: "healthy", FixtureContext: fixtureSourceContext})
	h.config.Controls = unbound
	w = request(h, "GET", controlsPath, "127.0.0.1:8123", "", syntheticToken)
	if envelope := controlsDecoded(t, w); envelope.Availability != control.AvailabilityUnavailable || envelope.Epoch != "" || len(envelope.Enrollments) != 0 || !strings.Contains(w.Body.String(), `"sourceContext":null`) {
		t.Fatal("unbound provider proved Work", w.Body.String())
	}
	w = controlsPost(h, controlsPath, "127.0.0.1:8123", controlsHeaders(controlsOrigin, syntheticToken, "application/json"), strings.NewReader(controlsStart))
	if w.Code != 503 || unbound.views != 0 || unbound.acts != 0 {
		t.Fatal("unbound provider reached")
	}
	if left, err := os.ReadDir(stateDirectory); err != nil || len(left) != 0 {
		t.Fatal("the client created state")
	}
}

type blockingControls struct {
	entered  chan struct{}
	canceled chan struct{}
}

func (b *blockingControls) View(ctx context.Context) control.Envelope {
	return controlsUnavailable(control.ReasonSupervisorAbsent)
}

func (b *blockingControls) Act(ctx context.Context, _ control.Action) (control.Envelope, error) {
	return controlsUnavailable(control.ReasonSupervisorAbsent), nil
}

func (b *blockingControls) ViewBound(ctx context.Context, expected string) (control.Envelope, string) {
	close(b.entered)
	<-ctx.Done()
	close(b.canceled)
	return controlsUnavailable(control.ReasonSupervisorError), ""
}

func (b *blockingControls) ActBound(ctx context.Context, expected string, _ control.Action) (control.Envelope, string, error) {
	return controlsUnavailable(control.ReasonSupervisorError), "", nil
}

func TestApplicationRunCancelsActiveHandlerViaBaseContext(t *testing.T) {
	app, err := NewApplication(ApplicationConfig{StateDirectory: privateTemp(t), Fixture: "healthy", Assets: fstest.MapFS{"index.html": {Data: []byte("public")}}})
	if err != nil {
		t.Fatal(err)
	}
	if app.server.ErrorLog == nil {
		t.Fatal("expected explicit ErrorLog on http.Server")
	}
	blocker := &blockingControls{entered: make(chan struct{}), canceled: make(chan struct{})}
	app.server.Handler.(*Handler).config.Controls = blocker

	tokenBytes, err := os.ReadFile(app.TokenFile)
	if err != nil {
		t.Fatal(err)
	}
	token := strings.TrimSpace(string(tokenBytes))

	runCtx, cancelRun := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- app.Run(runCtx) }()

	reqDone := make(chan error, 1)
	go func() {
		req, reqErr := http.NewRequest("GET", app.URL+controlsPath, nil)
		if reqErr != nil {
			reqDone <- reqErr
			return
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, doErr := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if resp != nil {
			resp.Body.Close()
		}
		reqDone <- doErr
	}()

	select {
	case <-blocker.entered:
	case <-time.After(3 * time.Second):
		cancelRun()
		t.Fatal("request did not reach blocking handler")
	}

	startedShutdown := time.Now()
	cancelRun()

	select {
	case <-blocker.canceled:
	case <-time.After(1 * time.Second):
		t.Fatal("BaseContext did not cancel active handler promptly on shutdown")
	}
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("application shutdown waited out deadline instead of exiting promptly")
	}
	if elapsed := time.Since(startedShutdown); elapsed >= 1500*time.Millisecond {
		t.Fatalf("shutdown took too long (%v); BaseContext cancellation should be prompt", elapsed)
	}
	<-reqDone
}

func TestApplicationPreboundListener(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	cfg := ApplicationConfig{StateDirectory: privateTemp(t), Fixture: "healthy", Assets: fstest.MapFS{"index.html": {Data: []byte("public")}}, Listener: l}
	if app, err := NewApplication(cfg); err == nil {
		app.Close()
		t.Fatal("mismatched port accepted")
	}
	cfg.Port = l.Addr().(*net.TCPAddr).Port
	app, err := NewApplication(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	if app.listener != l || app.URL != "http://"+l.Addr().String() {
		t.Fatal("listener replaced", app.URL)
	}
	req := httptest.NewRequest("GET", app.URL+"/healthz", nil)
	for _, want := range []int{200, 403} {
		rec := httptest.NewRecorder()
		app.server.Handler.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatal(rec.Code, want)
		}
		req.Host = "127.0.0.1:0"
	}
}
