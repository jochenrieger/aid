package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/servicesettings"
	"github.com/jochenrieger/aid/internal/state"
)

var stateErrUncertain = state.ErrNamesUncertain

type staticSnapshotProvider struct{}

func (staticSnapshotProvider) Snapshot() model.Snapshot { return model.Snapshot{} }

func TestServicesSettingsRoutesAndLiveReconcile(t *testing.T) {
	app, err := NewApplication(ApplicationConfig{
		StateDirectory: privateTemp(t),
		Fixture:        "healthy",
		Assets:         fstest.MapFS{"index.html": {Data: []byte("public")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()

	authority := app.listener.Addr().String()
	token := app.state.Token

	doReq := func(method, path string, body []byte, withOrigin bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://"+authority+path, bytes.NewReader(body))
		req.Host = authority
		req.Header.Set("Authorization", "Bearer "+token)
		if withOrigin {
			req.Header.Set("Origin", "http://"+authority)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		app.server.Handler.ServeHTTP(rec, req)
		return rec
	}

	// 1. Initial GET returns available, revision 0, settings null (nothing saved yet).
	rec := doReq(http.MethodGet, servicesSettingsPath, nil, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET status = %d body=%s", rec.Code, rec.Body.String())
	}
	var env servicesSettingsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if env.Schema != ServicesSettingsSchema || !env.Available || env.Revision != 0 || env.Settings != nil {
		t.Fatalf("unexpected initial envelope: %+v", env)
	}

	// 2. Missing Origin on POST is refused with 403 origin-required.
	payload := []byte(`{"ifRevision":0,"settings":{"sources":{"containers":true,"ddev":false,"tailscale":false,"launchd":true},"containerRuntime":"colima"}}`)
	rec = doReq(http.MethodPost, servicesSettingsSavePath, payload, false)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without Origin, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 3. Valid POST commits revision 1 and immediately marks disabled sources OutOfScope.
	rec = doReq(http.MethodPost, servicesSettingsSavePath, payload, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST save status = %d body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if env.Revision != 1 || env.Settings == nil || env.Settings.Sources.DDEV || env.Settings.Sources.Tailscale || env.Settings.ContainerRuntime != "colima" {
		t.Fatalf("unexpected saved envelope: %+v", env)
	}

	snap := app.Store.Snapshot()
	byID := map[string]model.SourceState{}
	for _, s := range snap.Sources {
		byID[s.ID] = s
	}
	for _, disabledID := range []string{"ddev", "tailscale"} {
		st := byID[disabledID]
		if st.Availability != model.OutOfScope {
			t.Fatalf("expected %s OutOfScope after disable, got %+v", disabledID, st)
		}
		if len(st.Diagnostics) == 0 || st.Diagnostics[0].Code != "source-disabled-in-settings" {
			t.Fatalf("expected source-disabled-in-settings for %s, got %+v", disabledID, st.Diagnostics)
		}
	}
	if len(snap.Projects) != 0 || len(snap.Exposures) != 0 {
		t.Fatalf("expected disabled source records cleared, got projects=%d exposures=%d", len(snap.Projects), len(snap.Exposures))
	}
	// Switching containerRuntime from "auto" to "colima" synchronously discards
	// previous engine rows and resets containers to Initializing for the new engine.
	if byID["containers"].Availability != model.Initializing || len(snap.Containers) != 0 {
		t.Fatalf("expected containers reset to Initializing with 0 rows on runtime switch, got avail=%v containers=%d", byID["containers"].Availability, len(snap.Containers))
	}

	// 4. Stale revision returns 409 revision-conflict.
	rec = doReq(http.MethodPost, servicesSettingsSavePath, payload, true)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 on stale revision, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 5. Unknown containerRuntime returns 422 services-settings-invalid.
	badVal := []byte(`{"ifRevision":1,"settings":{"sources":{"containers":true,"ddev":true,"tailscale":true,"launchd":true},"containerRuntime":"unknown"}}`)
	rec = doReq(http.MethodPost, servicesSettingsSavePath, badVal, true)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 on invalid runtime, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 6. Malformed shape returns 400 bad-request.
	badShape := []byte(`{"ifRevision":1,"settings":{"sources":{"containers":true},"containerRuntime":"auto"}}`)
	rec = doReq(http.MethodPost, servicesSettingsSavePath, badShape, true)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on bad shape, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 7. Query string on GET is refused with 400.
	rec = doReq(http.MethodGet, servicesSettingsPath+"?x=1", nil, false)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on GET with query, got %d", rec.Code)
	}

	// 8. Verify Default() matches expected values.
	if def := servicesettings.Default(); def.ContainerRuntime != "auto" || !def.Sources.Containers || !def.Sources.DDEV || !def.Sources.Tailscale || !def.Sources.Launchd {
		t.Fatalf("unexpected Default(): %+v", def)
	}
}

type uncertainSettingsPersistence struct {
	data []byte
}

func (p *uncertainSettingsPersistence) Load() ([]byte, bool, error) {
	if len(p.data) == 0 {
		return nil, false, nil
	}
	return append([]byte(nil), p.data...), true, nil
}

func (p *uncertainSettingsPersistence) Replace(content []byte) error {
	p.data = append([]byte(nil), content...)
	return stateErrUncertain
}

func TestServicesSettingsUncertainSaveStillReconciles(t *testing.T) {
	persist := &uncertainSettingsPersistence{}
	store := servicesettings.Open(persist, "host-1")
	defer store.Close()

	reconciled := 0
	runtimeChanged := false
	h, err := New(Config{
		Store:            staticSnapshotProvider{},
		ServicesSettings: store,
		OnServicesSettingsSaved: func(rtChanged bool) {
			reconciled++
			runtimeChanged = rtChanged
		},
		Token:     "test-token-1234567890",
		Authority: "127.0.0.1:3140",
		Assets:    fstest.MapFS{"index.html": {Data: []byte("public")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"ifRevision":0,"settings":{"sources":{"containers":true,"ddev":false,"tailscale":true,"launchd":true},"containerRuntime":"podman"}}`)
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3140"+servicesSettingsSavePath, bytes.NewReader(body))
	req.Host = "127.0.0.1:3140"
	req.Header.Set("Authorization", "Bearer test-token-1234567890")
	req.Header.Set("Origin", "http://127.0.0.1:3140")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on uncertain write, got %d body=%s", rec.Code, rec.Body.String())
	}
	if reconciled != 1 || !runtimeChanged {
		t.Fatalf("expected OnServicesSettingsSaved(true) called once on adopted uncertain write, got count=%d runtimeChanged=%v", reconciled, runtimeChanged)
	}
}
