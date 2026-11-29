package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/jochenrieger/aid/internal/artifacts"
)

func TestArtifactsConfigAPIRoundTripValidationAndErrors(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	t.Setenv("HOME", home)
	codeDir := filepath.Join(home, "code")
	stateDir := filepath.Join(base, "artifacts-state")
	appState := filepath.Join(base, "app-state")
	for _, d := range []string{codeDir, stateDir, appState} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}

	svc := artifacts.New(artifacts.Config{
		StateDirectory: stateDir,
		ConfigFile:     filepath.Join(home, ".config", "aid", "artifacts.json"),
		WorkspaceRoots: func() []string { return []string{codeDir} },
	})
	defer svc.Close()

	h, _ := newHandler(t)
	h.config.Artifacts = svc
	token := h.config.Token
	const origin = "http://127.0.0.1:8123"

	doReq := func(method, target string, body any, withOrigin bool) *httptest.ResponseRecorder {
		var rbody *bytes.Reader
		if body != nil {
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			rbody = bytes.NewReader(raw)
		} else {
			rbody = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, "http://127.0.0.1:8123"+target, rbody)
		req.Host = "127.0.0.1:8123"
		req.Header.Set("Authorization", "Bearer "+token)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if withOrigin {
			req.Header.Set("Origin", origin)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. GET rejects query string.
	if rec := doReq(http.MethodGet, artifactsConfigPath+"?foo=1", nil, false); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on query, got %d", rec.Code)
	}

	// 2. GET returns initial empty/default view.
	rec := doReq(http.MethodGet, artifactsConfigPath, nil, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET config status=%d body=%s", rec.Code, rec.Body.String())
	}
	var view artifacts.ConfigView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.Schema != artifacts.ConfigSchema || !view.Available || !view.Writable || view.Revision != "empty" {
		t.Fatalf("unexpected initial view: %+v", view)
	}

	// 3. POST without Origin is refused 403.
	savePayload := map[string]any{
		"ifRevision": view.Revision,
		"config": map[string]any{
			"roots":     []map[string]any{{"path": codeDir, "mode": "discover", "maxDepth": 6}},
			"exclude":   []string{"dist", "*.bak"},
			"harnesses": []string{"claude", "t3"},
			"limits":    map[string]any{"maxFiles": 50000, "maxSeconds": 45},
		},
	}
	if rec := doReq(http.MethodPost, artifactsConfigSavePath, savePayload, false); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without Origin, got %d", rec.Code)
	}

	// 4. POST with unknown key returns 400.
	if rec := doReq(http.MethodPost, artifactsConfigSavePath, map[string]any{"ifRevision": "empty", "config": savePayload["config"], "extra": true}, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on unknown key, got %d", rec.Code)
	}

	// 5. Valid POST saves and returns committed revision.
	rec = doReq(http.MethodPost, artifactsConfigSavePath, savePayload, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST save status=%d body=%s", rec.Code, rec.Body.String())
	}
	var saved artifacts.ConfigView
	if err := json.Unmarshal(rec.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	if !saved.Exists || saved.Revision == "empty" || len(saved.Config.Roots) != 1 || saved.Config.Roots[0].Path != codeDir {
		t.Fatalf("unexpected saved view: %+v", saved)
	}

	// 6. Stale revision returns 409 artifacts-config-conflict.
	if rec := doReq(http.MethodPost, artifactsConfigSavePath, savePayload, true); rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 on stale revision, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 7. Invalid exclude pattern (path separator) returns 422 artifacts-config-invalid.
	badPayload := map[string]any{
		"ifRevision": saved.Revision,
		"config": map[string]any{
			"roots":     []map[string]any{{"path": codeDir, "mode": "discover", "maxDepth": 6}},
			"exclude":   []string{"bad/path"},
			"harnesses": []string{"claude"},
			"limits":    map[string]any{"maxFiles": 50000, "maxSeconds": 45},
		},
	}
	if rec := doReq(http.MethodPost, artifactsConfigSavePath, badPayload, true); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 on invalid exclude, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 7b. Lone UTF-16 surrogate in raw JSON path and duplicate harness IDs return 400.
	surrogateReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8123"+artifactsConfigSavePath, bytes.NewReader([]byte(
		`{"ifRevision":"`+saved.Revision+`","config":{"roots":[{"path":"/tmp/bad\uD800path","mode":"discover","maxDepth":6}],"exclude":[],"harnesses":["claude"],"limits":{"maxFiles":50000,"maxSeconds":45}}}`,
	)))
	surrogateReq.Host = "127.0.0.1:8123"
	surrogateReq.Header.Set("Authorization", "Bearer "+token)
	surrogateReq.Header.Set("Content-Type", "application/json")
	surrogateReq.Header.Set("Origin", origin)
	surrogateRec := httptest.NewRecorder()
	h.ServeHTTP(surrogateRec, surrogateReq)
	if surrogateRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on lone surrogate path, got %d body=%s", surrogateRec.Code, surrogateRec.Body.String())
	}
	dupHarnessPayload := map[string]any{
		"ifRevision": saved.Revision,
		"config": map[string]any{
			"roots":     []map[string]any{{"path": codeDir, "mode": "discover", "maxDepth": 6}},
			"exclude":   []string{},
			"harnesses": []string{"claude", "claude"},
			"limits":    map[string]any{"maxFiles": 50000, "maxSeconds": 0.25},
		},
	}
	if rec := doReq(http.MethodPost, artifactsConfigSavePath, dupHarnessPayload, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on duplicate harnesses, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 8. Fixture Application serves workspace-wired artifacts config cleanly.
	app, err := NewApplication(ApplicationConfig{
		StateDirectory: privateTemp(t),
		Fixture:        "healthy",
		Assets:         fstest.MapFS{"index.html": {Data: []byte("public")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	appView := app.Artifacts.ReadConfig(t.Context())
	if !appView.Available || !appView.Writable || appView.Persistent {
		t.Fatalf("unexpected fixture app config view: %+v", appView)
	}
}
