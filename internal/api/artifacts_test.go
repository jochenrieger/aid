package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jochenrieger/aid/internal/artifacts"
)

type syntheticArtifacts struct {
	scans           atomic.Int32
	previewCalls    atomic.Int32
	lastProject     atomic.Value
	scanErr         error
	decideFn        func(context.Context, []artifacts.DecisionItem) (artifacts.Envelope, error)
	purgeFn         func(context.Context, artifacts.PurgeRequest) (artifacts.PurgeResult, error)
	previewFn       func(bundleID string, memberIndex int, mode artifacts.PreviewMode) (artifacts.PreviewResult, error)
	bundleMembersFn func(bundleID string, offset, limit int) (artifacts.BundleMembersResult, error)
	readConfigFn    func(context.Context) artifacts.ConfigView
	saveConfigFn    func(context.Context, string, artifacts.ArtifactsConfig) (artifacts.ConfigView, error)
	envelope        artifacts.Envelope
}

func (s *syntheticArtifacts) ScanStatus() artifacts.Scan { return s.envelope.Scan }
func (s *syntheticArtifacts) View() artifacts.Envelope   { return s.envelope }
func (s *syntheticArtifacts) StartScan() (artifacts.Envelope, error) {
	return s.StartScanProject("")
}
func (s *syntheticArtifacts) StartScanProject(project string) (artifacts.Envelope, error) {
	s.lastProject.Store(project)
	if s.scanErr != nil {
		return s.envelope, s.scanErr
	}
	if s.scans.Add(1) > 1 {
		return s.envelope, artifacts.ErrRunning
	}
	s.envelope.Scan.State = "running"
	return s.envelope, nil
}
func (s *syntheticArtifacts) Preview(_ context.Context, bundleID string, memberIndex int, mode artifacts.PreviewMode) (artifacts.PreviewResult, error) {
	s.previewCalls.Add(1)
	if s.previewFn != nil {
		return s.previewFn(bundleID, memberIndex, mode)
	}
	return artifacts.PreviewResult{}, artifacts.ErrPreviewNotFound
}
func (s *syntheticArtifacts) BundleMembers(bundleID string, offset, limit int) (artifacts.BundleMembersResult, error) {
	if s.bundleMembersFn != nil {
		return s.bundleMembersFn(bundleID, offset, limit)
	}
	return artifacts.BundleMembersResult{}, artifacts.ErrBundleNotFound
}
func (s *syntheticArtifacts) Decide(ctx context.Context, items []artifacts.DecisionItem) (artifacts.Envelope, error) {
	if s.decideFn != nil {
		return s.decideFn(ctx, items)
	}
	return s.envelope, nil
}
func (s *syntheticArtifacts) Purge(ctx context.Context, req artifacts.PurgeRequest) (artifacts.PurgeResult, error) {
	if s.purgeFn != nil {
		return s.purgeFn(ctx, req)
	}
	return artifacts.PurgeResult{
		Schema:    artifacts.PurgeResponseSchema,
		BatchID:   "prg-synthetic",
		Timestamp: "2026-11-22T16:00:00Z",
		Sink:      "trash",
		Summary:   "Moved 0 items (0 B) to Trash",
		Results:   []artifacts.PurgeBundleOutcome{},
		Envelope:  s.envelope,
	}, nil
}
func (s *syntheticArtifacts) ReadConfig(ctx context.Context) artifacts.ConfigView {
	if s.readConfigFn != nil {
		return s.readConfigFn(ctx)
	}
	return artifacts.New(artifacts.Config{Fixture: "healthy"}).ReadConfig(ctx)
}
func (s *syntheticArtifacts) SaveConfig(ctx context.Context, ifRevision string, cfg artifacts.ArtifactsConfig) (artifacts.ConfigView, error) {
	if s.saveConfigFn != nil {
		return s.saveConfigFn(ctx, ifRevision, cfg)
	}
	return artifacts.New(artifacts.Config{Fixture: "healthy"}).SaveConfig(ctx, ifRevision, cfg)
}

func artifactRequest(h *Handler, method, path, body, origin, token, media string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://127.0.0.1:8123"+path, strings.NewReader(body))
	r.Host = "127.0.0.1:8123"
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if media != "" {
		r.Header.Set("Content-Type", media)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestArtifactsAuthenticationReadAndExplicitScan(t *testing.T) {
	h, _ := newHandler(t)
	s := &syntheticArtifacts{envelope: artifacts.New(artifacts.Config{Fixture: "healthy"}).View()}
	s.envelope.CanScan = true
	h.config.Artifacts = s
	const origin = "http://127.0.0.1:8123"
	for _, tc := range []struct {
		method, path, body, origin, token, media string
		code                                     int
	}{
		{"GET", artifactsPath, "", "", "", "", 401},
		{"GET", artifactsScanStatusPath, "", "", "", "", 401},
		{"GET", artifactsPath, "", "", syntheticToken, "", 200},
		{"GET", artifactsScanPath, "", "", syntheticToken, "", 405},
		{"PUT", artifactsScanPath, "{}", origin, syntheticToken, "application/json", 405},
		{"POST", artifactsPath, "{}", origin, syntheticToken, "application/json", 405},
		{"POST", artifactsScanPath, "{}", "", syntheticToken, "application/json", 403},
		{"POST", artifactsScanPath, "{}", "https://untrusted.invalid", syntheticToken, "application/json", 403},
		{"POST", artifactsScanPath, "{}", origin, "", "application/json", 401},
		{"POST", artifactsScanPath, "{}", origin, syntheticToken, "text/plain", 415},
		{"POST", artifactsScanPath + "?root=/synthetic", "{}", origin, syntheticToken, "application/json", 400},
		{"POST", artifactsScanPath, `{"path":"/synthetic"}`, origin, syntheticToken, "application/json", 400},
		{"POST", artifactsScanPath, `{"command":"scan"}`, origin, syntheticToken, "application/json", 400},
		{"POST", artifactsScanPath, `null`, origin, syntheticToken, "application/json", 400},
		{"POST", artifactsScanPath, `[]`, origin, syntheticToken, "application/json", 400},
		{"POST", artifactsScanPath, `{} {}`, origin, syntheticToken, "application/json", 400},
		{"POST", artifactsScanPath, strings.Repeat(" ", artifactsBodyLimit+1), origin, syntheticToken, "application/json", 413},
	} {
		w := artifactRequest(h, tc.method, tc.path, tc.body, tc.origin, tc.token, tc.media)
		if w.Code != tc.code {
			t.Fatalf("%s %s: %d want %d", tc.method, tc.path, w.Code, tc.code)
		}
		if s.scans.Load() != 0 {
			t.Fatal("GET or rejected request invoked scan")
		}
	}
	for _, code := range []int{202, 409} {
		w := artifactRequest(h, "POST", artifactsScanPath, " { } ", origin, syntheticToken, "application/json")
		var v artifacts.Envelope
		if w.Code != code || json.Unmarshal(w.Body.Bytes(), &v) != nil || v.Schema != artifacts.Schema || v.Scan.State != "running" {
			t.Fatal("scan response contract invalid")
		}
	}
}

func TestArtifactsUnavailableAndResponseLimit(t *testing.T) {
	h, _ := newHandler(t)
	w := artifactRequest(h, "GET", artifactsPath, "", "", syntheticToken, "")
	var v artifacts.Envelope
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &v) != nil || v.Status != "unavailable" || v.Reason == nil || string(v.Inventory) != "null" || v.CanScan {
		t.Fatal("disabled route contract invalid")
	}
	if w := artifactRequest(h, "POST", artifactsScanPath, "{}", "http://127.0.0.1:8123", syntheticToken, "application/json"); w.Code != 503 {
		t.Fatal("unavailable scanner accepted")
	}
	s := artifacts.New(artifacts.Config{Fixture: "healthy"})
	defer s.Close()
	h.config.Artifacts = s
	if _, err := s.StartScan(); !errors.Is(err, artifacts.ErrUnavailable) {
		t.Fatal("fixture scan was enabled")
	}
	h.config.MaxResponseBytes = 100
	if w := artifactRequest(h, "GET", artifactsPath, "", "", syntheticToken, ""); w.Code != 503 {
		t.Fatal("response limit bypassed")
	}
	w = artifactRequest(h, "GET", artifactsScanStatusPath, "", "", syntheticToken, "")
	var scan artifacts.Scan
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &scan) != nil || scan.State != "idle" {
		t.Fatal("polling scan status should fit under the limit even when the inventory exceeds it")
	}
}

func TestApplicationArtifactsFixtureIgnoresPrivateDecoy(t *testing.T) {
	dir := privateTemp(t)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	decoy := filepath.Join(dir, "inventory.json")
	const content = "private decoy never served"
	if err := os.WriteFile(decoy, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := artifacts.Config{StateDirectory: dir, ConfigFile: filepath.Join(dir, "roots.json"), Tool: filepath.Join(dir, "nonexistent-tool")}
	app, err := NewApplication(ApplicationConfig{StateDirectory: dir, Fixture: "healthy", Artifacts: &cfg, Assets: fstest.MapFS{"index.html": {Data: []byte("public")}}})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	v := app.Artifacts.View()
	if v.Status != "ok" || v.CanScan || strings.Contains(string(v.Inventory), content) || !strings.Contains(string(v.Inventory), "/synthetic/") {
		t.Fatal("application fixture read artifact state")
	}
	if after, err := os.ReadFile(decoy); err != nil || string(after) != content {
		t.Fatal("artifact state changed")
	}
}

func TestArtifactsPreviewAuthMethodQueryHeadersAndErrors(t *testing.T) {
	h, _ := newHandler(t)
	pngBytes := []byte("\x89PNG\r\n\x1a\nsynthetic-preview")
	s := &syntheticArtifacts{
		envelope: artifacts.New(artifacts.Config{Fixture: "healthy"}).View(),
		previewFn: func(bundleID string, memberIndex int, mode artifacts.PreviewMode) (artifacts.PreviewResult, error) {
			switch bundleID {
			case "aa-changed":
				return artifacts.PreviewResult{}, artifacts.ErrPreviewChanged
			case "aa-large":
				return artifacts.PreviewResult{}, artifacts.ErrPreviewTooLarge
			case "aa-binary":
				return artifacts.PreviewResult{}, artifacts.ErrPreviewBinary
			case "aa-unsupported":
				return artifacts.PreviewResult{}, artifacts.ErrPreviewUnsupported
			case "aa-missing":
				return artifacts.PreviewResult{}, artifacts.ErrPreviewNotFound
			case "aa-ok":
				if mode == artifacts.PreviewModeText {
					return artifacts.PreviewResult{
						ContentType: "application/json; charset=utf-8",
						Text: &artifacts.PreviewText{
							Schema:     artifacts.PreviewTextSchema,
							Lines:      []string{"<html>literal</html>"},
							Truncated:  false,
							TotalBytes: 21,
							LineCount:  1,
						},
					}, nil
				}
				return artifacts.PreviewResult{ContentType: "image/png", Data: pngBytes}, nil
			default:
				return artifacts.PreviewResult{}, artifacts.ErrPreviewNotFound
			}
		},
	}
	h.config.Artifacts = s
	const origin = "http://127.0.0.1:8123"

	// Auth must run before 404/405/400.
	for _, tc := range []struct {
		method, path, origin, token string
		code                        int
		wantErr                     string
	}{
		{"GET", artifactsPreviewPath + "aa-ok/0?mode=thumb", "", "", 401, "unauthorized"},
		{"GET", artifactsPreviewPath + "bad/path/extra", "", "", 401, "unauthorized"},
		{"POST", artifactsPreviewPath + "aa-ok/0?mode=thumb", origin, "", 401, "unauthorized"},
		{"GET", artifactsPreviewPath + "aa-ok/0?mode=thumb", "https://untrusted.invalid", syntheticToken, 403, "unexpected-origin"},
		// Valid path with non-GET returns 405 with Allow: GET.
		{"POST", artifactsPreviewPath + "aa-ok/0?mode=thumb", origin, syntheticToken, 405, "method-not-allowed"},
		{"PUT", artifactsPreviewPath + "aa-ok/0?mode=thumb", origin, syntheticToken, 405, "method-not-allowed"},
		{"DELETE", artifactsPreviewPath + "aa-ok/0?mode=thumb", origin, syntheticToken, 405, "method-not-allowed"},
		{"HEAD", artifactsPreviewPath + "aa-ok/0?mode=thumb", "", syntheticToken, 405, "method-not-allowed"},
		// Malformed paths return 404 route-not-found even on POST.
		{"GET", artifactsPreviewPath, "", syntheticToken, 404, "route-not-found"},
		{"GET", artifactsPreviewPath + "aa-ok", "", syntheticToken, 404, "route-not-found"},
		{"GET", artifactsPreviewPath + "aa-ok/", "", syntheticToken, 404, "route-not-found"},
		{"GET", artifactsPreviewPath + "aa-ok/0/", "", syntheticToken, 404, "route-not-found"},
		{"GET", artifactsPreviewPath + "aa-ok/0/extra?mode=thumb", "", syntheticToken, 404, "route-not-found"},
		{"POST", artifactsPreviewPath + "aa-ok/0/extra?mode=thumb", origin, syntheticToken, 404, "route-not-found"},
		{"GET", artifactsPreviewPath + "aa-ok/01?mode=thumb", "", syntheticToken, 404, "route-not-found"},
		{"GET", artifactsPreviewPath + "aa-ok/-1?mode=thumb", "", syntheticToken, 404, "route-not-found"},
		{"GET", artifactsPreviewPath + "aa-ok/+1?mode=thumb", "", syntheticToken, 404, "route-not-found"},
		{"GET", artifactsPreviewPath + "aa-ok/abc?mode=thumb", "", syntheticToken, 404, "route-not-found"},
		{"GET", artifactsPreviewPath + "../0?mode=thumb", "", syntheticToken, 404, "route-not-found"},
		{"GET", artifactsPreviewPath + "aa-ok%2F0?mode=thumb", "", syntheticToken, 404, "route-not-found"},
		{"GET", artifactsPreviewPath + "aa-ok/0%20?mode=thumb", "", syntheticToken, 404, "route-not-found"},
		// Strict query validation: only single mode in {thumb, image, text}.
		{"GET", artifactsPreviewPath + "aa-ok/0", "", syntheticToken, 400, "invalid-query"},
		{"GET", artifactsPreviewPath + "aa-ok/0?", "", syntheticToken, 400, "invalid-query"},
		{"GET", artifactsPreviewPath + "aa-ok/0?mode=", "", syntheticToken, 400, "invalid-query"},
		{"GET", artifactsPreviewPath + "aa-ok/0?mode=svg", "", syntheticToken, 400, "invalid-query"},
		{"GET", artifactsPreviewPath + "aa-ok/0?mode=thumb&extra=1", "", syntheticToken, 400, "invalid-query"},
		{"GET", artifactsPreviewPath + "aa-ok/0?mode=thumb&mode=image", "", syntheticToken, 400, "invalid-query"},
		{"GET", artifactsPreviewPath + "aa-ok/0?mode=thumb&mode=thumb", "", syntheticToken, 400, "invalid-query"},
		{"GET", artifactsPreviewPath + "aa-ok/0?mode=thumb&", "", syntheticToken, 400, "invalid-query"},
		{"GET", artifactsPreviewPath + "aa-ok/0?path=/etc/passwd&mode=text", "", syntheticToken, 400, "invalid-query"},
	} {
		w := artifactRequest(h, tc.method, tc.path, "", tc.origin, tc.token, "")
		if w.Code != tc.code || !strings.Contains(w.Body.String(), `"`+tc.wantErr+`"`) {
			t.Fatalf("%s %s: got %d %s, want %d %s", tc.method, tc.path, w.Code, w.Body.String(), tc.code, tc.wantErr)
		}
		if tc.code == 405 && w.Header().Get("Allow") != "GET" {
			t.Fatalf("%s %s missing Allow: GET", tc.method, tc.path)
		}
	}
	if s.previewCalls.Load() != 0 {
		t.Fatalf("rejected preview request reached provider: %d", s.previewCalls.Load())
	}

	// Host mismatch returns 403.
	r := httptest.NewRequest("GET", "http://127.0.0.1:8123"+artifactsPreviewPath+"aa-ok/0?mode=thumb", nil)
	r.Host = "localhost:8123"
	r.Header.Set("Authorization", "Bearer "+syntheticToken)
	wHost := httptest.NewRecorder()
	h.ServeHTTP(wHost, r)
	if wHost.Code != 403 {
		t.Fatalf("wrong host accepted: %d", wHost.Code)
	}

	// Exact security headers on image response.
	wImg := artifactRequest(h, "GET", artifactsPreviewPath+"aa-ok/0?mode=thumb", "", origin, syntheticToken, "")
	if wImg.Code != 200 ||
		wImg.Header().Get("Content-Type") != "image/png" ||
		wImg.Header().Get("Content-Length") != "25" ||
		wImg.Header().Get("Content-Security-Policy") != "default-src 'none'; sandbox" ||
		wImg.Header().Get("X-Content-Type-Options") != "nosniff" ||
		wImg.Header().Get("Cross-Origin-Resource-Policy") != "same-origin" ||
		wImg.Header().Get("Cache-Control") != "no-store" ||
		wImg.Header().Get("Referrer-Policy") != "no-referrer" ||
		wImg.Body.String() != string(pngBytes) {
		t.Fatalf("image preview headers/body mismatch: code=%d headers=%v", wImg.Code, wImg.Header())
	}

	// Text response is strictly application/json.
	wTxt := artifactRequest(h, "GET", artifactsPreviewPath+"aa-ok/0?mode=text", "", "", syntheticToken, "")
	var textBody artifacts.PreviewText
	if wTxt.Code != 200 ||
		wTxt.Header().Get("Content-Type") != "application/json; charset=utf-8" ||
		wTxt.Header().Get("X-Content-Type-Options") != "nosniff" ||
		wTxt.Header().Get("Cache-Control") != "no-store" ||
		json.Unmarshal(wTxt.Body.Bytes(), &textBody) != nil ||
		textBody.Schema != artifacts.PreviewTextSchema ||
		textBody.LineCount != 1 {
		t.Fatalf("text preview response mismatch: code=%d ct=%s body=%s", wTxt.Code, wTxt.Header().Get("Content-Type"), wTxt.Body.String())
	}

	// Provider error mapping.
	for _, tc := range []struct {
		bundle  string
		code    int
		wantErr string
	}{
		{"aa-missing", 404, "preview-not-found"},
		{"aa-changed", 409, "preview-changed"},
		{"aa-large", 413, "preview-too-large"},
		{"aa-binary", 415, "preview-binary"},
		{"aa-unsupported", 415, "preview-unsupported"},
	} {
		w := artifactRequest(h, "GET", artifactsPreviewPath+tc.bundle+"/0?mode=thumb", "", "", syntheticToken, "")
		if w.Code != tc.code || !strings.Contains(w.Body.String(), `"`+tc.wantErr+`"`) {
			t.Fatalf("bundle %s: got %d %s, want %d %s", tc.bundle, w.Code, w.Body.String(), tc.code, tc.wantErr)
		}
	}

	// Nil provider returns uniform 404 preview-not-found.
	h.config.Artifacts = nil
	wNil := artifactRequest(h, "GET", artifactsPreviewPath+"aa-ok/0?mode=thumb", "", "", syntheticToken, "")
	if wNil.Code != 404 || !strings.Contains(wNil.Body.String(), `"preview-not-found"`) {
		t.Fatalf("nil provider preview mismatch: %d %s", wNil.Code, wNil.Body.String())
	}

	// Real fixture artifacts.Service end-to-end through HTTP handler.
	fixtureSvc := artifacts.New(artifacts.Config{Fixture: "healthy"})
	defer fixtureSvc.Close()
	h.config.Artifacts = fixtureSvc
	if w := artifactRequest(h, "GET", artifactsPreviewPath+"aa-0000000000000001/0?mode=thumb", "", "", syntheticToken, ""); w.Code != 200 || w.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("fixture thumb HTTP failed: %d %s", w.Code, w.Header().Get("Content-Type"))
	}
	if w := artifactRequest(h, "GET", artifactsPreviewPath+"aa-0000000000000001/0?mode=text", "", "", syntheticToken, ""); w.Code != 415 {
		t.Fatalf("fixture png text expected 415, got %d", w.Code)
	}
	wFixText := artifactRequest(h, "GET", artifactsPreviewPath+"aa-0000000000000002/0?mode=text", "", "", syntheticToken, "")
	var fixText artifacts.PreviewText
	if wFixText.Code != 200 || wFixText.Header().Get("Content-Type") != "application/json; charset=utf-8" || json.Unmarshal(wFixText.Body.Bytes(), &fixText) != nil || fixText.Schema != artifacts.PreviewTextSchema || fixText.LineCount == 0 {
		t.Fatalf("fixture sql text HTTP failed: %d %s %s", wFixText.Code, wFixText.Header().Get("Content-Type"), wFixText.Body.String())
	}
	if w := artifactRequest(h, "GET", artifactsPreviewPath+"aa-0000000000000002/0?mode=thumb", "", "", syntheticToken, ""); w.Code != 415 {
		t.Fatalf("fixture sql thumb expected 415, got %d", w.Code)
	}
	if w := artifactRequest(h, "GET", artifactsPreviewPath+"aa-0000000000000003/0?mode=thumb", "", "", syntheticToken, ""); w.Code != 404 {
		t.Fatalf("fixture protected bundle expected 404, got %d", w.Code)
	}
}

func TestArtifactsScopedScanEndpoint(t *testing.T) {
	h, _ := newHandler(t)
	s := &syntheticArtifacts{envelope: artifacts.New(artifacts.Config{Fixture: "healthy"}).View()}
	s.envelope.CanScan = true
	h.config.Artifacts = s
	const origin = "http://127.0.0.1:8123"

	for _, badBody := range []string{
		`{"project": ""}`,
		`{"project": 123}`,
		`{"project": "/dev/a", "extra": true}`,
		`{"project": "/dev/a\u0000b"}`,
	} {
		w := artifactRequest(h, "POST", artifactsScanPath, badBody, origin, syntheticToken, "application/json")
		if w.Code != 400 {
			t.Fatalf("body %s: code=%d want 400", badBody, w.Code)
		}
	}

	s.scanErr = artifacts.ErrInvalidProject
	w := artifactRequest(h, "POST", artifactsScanPath, `{"project":"/outside/repo"}`, origin, syntheticToken, "application/json")
	if w.Code != 422 || !strings.Contains(w.Body.String(), `"invalid-project"`) {
		t.Fatalf("invalid project: code=%d body=%s", w.Code, w.Body.String())
	}

	s.scanErr = nil
	w = artifactRequest(h, "POST", artifactsScanPath, `{"project":"/synthetic/dev/repo"}`, origin, syntheticToken, "application/json")
	if w.Code != 202 || s.lastProject.Load() != "/synthetic/dev/repo" {
		t.Fatalf("valid scoped scan: code=%d project=%v", w.Code, s.lastProject.Load())
	}

	// Real service returns 422 invalid-project for a repo with a dangling .git pointer.
	base := privateTemp(t)
	if err := os.MkdirAll(base, 0700); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(base, "state")
	devRoot := filepath.Join(base, "dev")
	danglingRepo := filepath.Join(devRoot, "dangling")
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(danglingRepo, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(danglingRepo, ".git"), []byte("gitdir: "+filepath.Join(base, "missing-gitdir")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	toolPath := filepath.Join(base, "agent-artifacts")
	if err := os.WriteFile(toolPath, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(base, "roots.json")
	cfgBytes, _ := json.Marshal(map[string]any{
		"schema": "agent-artifacts.roots/v1",
		"roots":  []any{map[string]any{"path": devRoot, "mode": "discover", "max_depth": 6}},
	})
	if err := os.WriteFile(cfgPath, cfgBytes, 0600); err != nil {
		t.Fatal(err)
	}
	realSvc := artifacts.New(artifacts.Config{StateDirectory: stateDir, ConfigFile: cfgPath, Tool: toolPath})
	defer realSvc.Close()
	h.config.Artifacts = realSvc
	bodyBytes, _ := json.Marshal(map[string]any{"project": danglingRepo})
	w = artifactRequest(h, "POST", artifactsScanPath, string(bodyBytes), origin, syntheticToken, "application/json")
	if w.Code != 422 || !strings.Contains(w.Body.String(), `"invalid-project"`) {
		t.Fatalf("dangling .git pointer: code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestArtifactsDecideEndpointSecurityValidationAndEndToEnd(t *testing.T) {
	h, _ := newHandler(t)
	s := &syntheticArtifacts{envelope: artifacts.New(artifacts.Config{Fixture: "healthy"}).View()}
	h.config.Artifacts = s
	const origin = "http://127.0.0.1:8123"
	validBody := `{"decisions":[{"id":"aa-0000000000000001","digest":"1111","choice":"ephemeral"}]}`

	// Boundary checks: auth, origin, method, content-type, query, body limit, strict schema.
	tooMany := make([]string, 201)
	for i := range tooMany {
		tooMany[i] = `{"id":"aa-` + strings.Repeat("0", 13) + string(rune('a'+i%26)) + string(rune('a'+(i/26)%26)) + `","digest":"d","choice":"keep"}`
	}
	for _, tc := range []struct {
		name                                     string
		method, path, body, origin, token, media string
		code                                     int
		wantErr                                  string
	}{
		{"no auth", "POST", artifactsDecidePath, validBody, origin, "", "application/json", 401, "unauthorized"},
		{"no origin", "POST", artifactsDecidePath, validBody, "", syntheticToken, "application/json", 403, "origin-required"},
		{"wrong origin", "POST", artifactsDecidePath, validBody, "https://evil.invalid", syntheticToken, "application/json", 403, "unexpected-origin"},
		{"get refused", "GET", artifactsDecidePath, "", "", syntheticToken, "", 405, "method-not-allowed"},
		{"wrong media", "POST", artifactsDecidePath, validBody, origin, syntheticToken, "text/plain", 415, "unsupported-media-type"},
		{"query refused", "POST", artifactsDecidePath + "?x=1", validBody, origin, syntheticToken, "application/json", 400, "bad-request"},
		{"body limit", "POST", artifactsDecidePath, strings.Repeat(" ", artifactsDecideBodyLimit+1), origin, syntheticToken, "application/json", 413, "body-limit"},
		{"unknown top field", "POST", artifactsDecidePath, `{"decisions":[],"extra":1}`, origin, syntheticToken, "application/json", 400, "bad-request"},
		{"wrong schema", "POST", artifactsDecidePath, `{"schema":"other","decisions":[{"id":"aa-1","digest":"d","choice":"keep"}]}`, origin, syntheticToken, "application/json", 400, "bad-request"},
		{"empty decisions", "POST", artifactsDecidePath, `{"decisions":[]}`, origin, syntheticToken, "application/json", 400, "bad-request"},
		{"too many decisions", "POST", artifactsDecidePath, `{"decisions":[` + strings.Join(tooMany, ",") + `]}`, origin, syntheticToken, "application/json", 400, "bad-request"},
		{"unknown item field", "POST", artifactsDecidePath, `{"decisions":[{"id":"aa-1","digest":"d","choice":"keep","extra":true}]}`, origin, syntheticToken, "application/json", 400, "bad-request"},
		{"legacy choice rejected on api", "POST", artifactsDecidePath, `{"decisions":[{"id":"aa-1","digest":"d","choice":"cleanup-candidate"}]}`, origin, syntheticToken, "application/json", 400, "bad-request"},
		{"duplicate bundle id", "POST", artifactsDecidePath, `{"decisions":[{"id":"aa-1","digest":"d","choice":"keep"},{"id":"aa-1","digest":"d","choice":"defer"}]}`, origin, syntheticToken, "application/json", 400, "duplicate-bundle-id"},
		{"undo without undoOf", "POST", artifactsDecidePath, `{"decisions":[{"id":"aa-1","digest":"d","choice":"undo"}]}`, origin, syntheticToken, "application/json", 400, "bad-request"},
		{"undoOf on non-undo", "POST", artifactsDecidePath, `{"decisions":[{"id":"aa-1","digest":"d","choice":"keep","undoOf":"2026-11-23T11:46:05+00:00"}]}`, origin, syntheticToken, "application/json", 400, "bad-request"},
		{"undo with reason", "POST", artifactsDecidePath, `{"decisions":[{"id":"aa-1","digest":"d","choice":"undo","undoOf":"x","reason":"r"}]}`, origin, syntheticToken, "application/json", 400, "bad-request"},
		{"undo empty undoOf", "POST", artifactsDecidePath, `{"decisions":[{"id":"aa-1","digest":"d","choice":"undo","undoOf":""}]}`, origin, syntheticToken, "application/json", 400, "bad-request"},
		{"ttl on non-task", "POST", artifactsDecidePath, `{"decisions":[{"id":"aa-1","digest":"d","choice":"ephemeral","ttlDays":7}]}`, origin, syntheticToken, "application/json", 400, "bad-request"},
		{"ttl zero", "POST", artifactsDecidePath, `{"decisions":[{"id":"aa-1","digest":"d","choice":"task","ttlDays":0}]}`, origin, syntheticToken, "application/json", 400, "bad-request"},
		{"ttl too large", "POST", artifactsDecidePath, `{"decisions":[{"id":"aa-1","digest":"d","choice":"task","ttlDays":366}]}`, origin, syntheticToken, "application/json", 400, "bad-request"},
		{"revisit on non-defer", "POST", artifactsDecidePath, `{"decisions":[{"id":"aa-1","digest":"d","choice":"task","revisitDays":7}]}`, origin, syntheticToken, "application/json", 400, "bad-request"},
		{"reason too long", "POST", artifactsDecidePath, `{"decisions":[{"id":"aa-1","digest":"d","choice":"keep","reason":"` + strings.Repeat("a", 1025) + `"}]}`, origin, syntheticToken, "application/json", 400, "bad-request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := artifactRequest(h, tc.method, tc.path, tc.body, tc.origin, tc.token, tc.media)
			if w.Code != tc.code || !strings.Contains(w.Body.String(), `"`+tc.wantErr+`"`) {
				t.Fatalf("got code=%d body=%s want code=%d err=%s", w.Code, w.Body.String(), tc.code, tc.wantErr)
			}
		})
	}

	// Error mapping checks.
	for _, tc := range []struct {
		err     error
		code    int
		wantErr string
	}{
		{artifacts.ErrBundleNotFound, 404, "bundle-not-found"},
		{artifacts.ErrDigestMismatch, 409, "digest-mismatch"},
		{artifacts.ErrScanRunning, 409, "scan-running"},
		{artifacts.ErrStateLocked, 409, "state-locked"},
		{artifacts.ErrDecisionNotAllowed, 422, "decision-not-allowed"},
		{artifacts.ErrUndoUnavailable, 409, "undo-unavailable"},
		{artifacts.ErrDecisionsPartiallyPublished, 503, "decisions-partially-published"},
		{artifacts.ErrDecisionsUnavailable, 503, "decisions-unavailable"},
	} {
		s.decideFn = func(context.Context, []artifacts.DecisionItem) (artifacts.Envelope, error) {
			return artifacts.Envelope{}, tc.err
		}
		w := artifactRequest(h, "POST", artifactsDecidePath, validBody, origin, syntheticToken, "application/json")
		if w.Code != tc.code || !strings.Contains(w.Body.String(), `"`+tc.wantErr+`"`) {
			t.Fatalf("error %v: got code=%d body=%s want %d %s", tc.err, w.Code, w.Body.String(), tc.code, tc.wantErr)
		}
	}

	// Fixture mode refuses Decide cleanly with 503 decisions-unavailable.
	fixSvc := artifacts.New(artifacts.Config{Fixture: "healthy"})
	defer fixSvc.Close()
	h.config.Artifacts = fixSvc
	w := artifactRequest(h, "POST", artifactsDecidePath, validBody, origin, syntheticToken, "application/json")
	if w.Code != 503 || !strings.Contains(w.Body.String(), `"decisions-unavailable"`) {
		t.Fatalf("fixture mode decide: code=%d body=%s", w.Code, w.Body.String())
	}

	// Nil provider refuses Decide cleanly with 503 decisions-unavailable.
	h.config.Artifacts = nil
	w = artifactRequest(h, "POST", artifactsDecidePath, validBody, origin, syntheticToken, "application/json")
	if w.Code != 503 || !strings.Contains(w.Body.String(), `"decisions-unavailable"`) {
		t.Fatalf("nil provider decide: code=%d body=%s", w.Code, w.Body.String())
	}

	// End-to-end against real artifacts.Service and private state directory.
	stateDir := privateTemp(t)
	if err := os.Mkdir(stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	invObj := map[string]any{
		"schema":    "agent-artifacts.inventory/v2",
		"state_dir": stateDir,
		"scan": map[string]any{
			"started_at": "2026-11-22T10:00:00Z", "completed_at": "2026-11-22T10:00:01Z",
			"duration_seconds": 1.0, "complete": true, "roots": []any{}, "warnings": []any{},
		},
		"totals": map[string]any{"files": 2, "bytes": 200, "bundles": 2, "protected_bundles": 1},
		"bundles": []any{
			map[string]any{
				"id": "aa-1111111111111111", "path": "/synthetic/proj/_temp", "project": "/synthetic/proj",
				"kind": "directory", "files": 1, "bytes": 100, "newest_mtime": "2026-11-22T10:00:00Z",
				"types":     map[string]any{"png": 1},
				"git":       map[string]any{"tracked": 0, "ignored": 0, "untracked": 1, "not_repo": 0, "unknown": 0},
				"protected": false, "protection_reasons": []any{}, "complete": true,
				"metadata_digest": "digest-1111",
				"members": []any{
					map[string]any{"path": "/synthetic/proj/_temp/a.png", "relative_path": "a.png", "type": "png", "dev": 1, "ino": 1, "size": 100, "mtime_ns": 1795341600000000000},
				},
				"assessment": nil, "decision": nil, "review_state": "new", "lifecycle_state": "needs_review",
			},
			map[string]any{
				"id": "aa-2222222222222222", "path": "/synthetic/proj/baselines", "project": "/synthetic/proj",
				"kind": "protected", "files": 1, "bytes": 100, "newest_mtime": "2026-11-22T10:00:00Z",
				"types":     map[string]any{"png": 1},
				"git":       map[string]any{"tracked": 0, "ignored": 0, "untracked": 1, "not_repo": 0, "unknown": 0},
				"protected": true, "protection_reasons": []any{"retained baseline or reference"}, "complete": true,
				"metadata_digest": "digest-2222",
				"members": []any{
					map[string]any{"path": "/synthetic/proj/baselines/b.png", "relative_path": "b.png", "type": "png", "dev": 1, "ino": 2, "size": 100, "mtime_ns": 1795341600000000000},
				},
				"assessment": nil, "decision": nil, "review_state": "protected", "lifecycle_state": "protected",
			},
		},
	}
	invBytes, _ := json.Marshal(invObj)
	if err := os.WriteFile(filepath.Join(stateDir, "inventory.json"), invBytes, 0600); err != nil {
		t.Fatal(err)
	}
	realSvc := artifacts.New(artifacts.Config{StateDirectory: stateDir, ConfigFile: filepath.Join(stateDir, "absent"), Tool: "/synthetic/absent/tool"})
	defer realSvc.Close()
	h.config.Artifacts = realSvc

	// Batch with 1 protected refusal returns 422 and writes zero decisions.
	w = artifactRequest(h, "POST", artifactsDecidePath,
		`{"schema":"aid.artifacts-decide/v1","decisions":[{"id":"aa-1111111111111111","digest":"digest-1111","choice":"ephemeral"},{"id":"aa-2222222222222222","digest":"digest-2222","choice":"ephemeral"}]}`,
		origin, syntheticToken, "application/json")
	if w.Code != 422 || !strings.Contains(w.Body.String(), `"decision-not-allowed"`) {
		t.Fatalf("protected batch: code=%d body=%s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(stateDir, "decisions.json")); !os.IsNotExist(err) {
		t.Fatal("refused batch created decisions.json")
	}

	// Valid batch commits and returns 200 OK with updated ArtifactsResponse.
	w = artifactRequest(h, "POST", artifactsDecidePath,
		`{"schema":"aid.artifacts-decide/v1","decisions":[{"id":"aa-1111111111111111","digest":"digest-1111","choice":"task","ttlDays":7,"reason":"PR verification"},{"id":"aa-2222222222222222","digest":"digest-2222","choice":"keep"}]}`,
		origin, syntheticToken, "application/json")
	if w.Code != 200 {
		t.Fatalf("valid decide failed: code=%d body=%s", w.Code, w.Body.String())
	}
	var env artifacts.Envelope
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil || env.Schema != artifacts.Schema || env.Status != "ok" {
		t.Fatalf("invalid decide envelope: %v %s", err, w.Body.String())
	}
	if !strings.Contains(string(env.Inventory), `"lifecycle_state":"active_task"`) || !strings.Contains(string(env.Inventory), `"expires_at"`) {
		t.Fatalf("decide response missing updated lifecycle_state or expires_at: %s", string(env.Inventory))
	}
	// Validate actual HTTP response against OpenAPI ArtifactsResponse schema.
	oaBytes, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var oaDoc map[string]any
	if err := json.Unmarshal(oaBytes, &oaDoc); err != nil {
		t.Fatal(err)
	}
	schemas := oaDoc["components"].(map[string]any)["schemas"].(map[string]any)
	var decodedResp any
	if err := json.Unmarshal(w.Body.Bytes(), &decodedResp); err != nil {
		t.Fatal(err)
	}
	if err := validateSchema(schemas["ArtifactsResponse"].(map[string]any), decodedResp, schemas, "ArtifactsResponse"); err != nil {
		t.Fatalf("decide response failed OpenAPI validation: %v", err)
	}
}

func TestArtifactsPurgeEndpointSecurityValidationAndOpenAPIParity(t *testing.T) {
	h, _ := newHandler(t)
	s := &syntheticArtifacts{envelope: artifacts.New(artifacts.Config{Fixture: "healthy"}).View()}
	h.config.Artifacts = s
	const origin = "http://127.0.0.1:8123"
	validBody := `{"schema":"aid.artifacts-purge/v1","targets":[{"id":"aa-0000000000000001","digest":"1111"}],"confirm":true}`

	tooMany := make([]string, 101)
	for i := range tooMany {
		tooMany[i] = `{"id":"aa-` + strings.Repeat("0", 13) + string(rune('a'+i%26)) + string(rune('a'+(i/26)%26)) + `","digest":"d"}`
	}
	for _, tc := range []struct {
		name                                     string
		method, path, body, origin, token, media string
		code                                     int
		wantErr                                  string
	}{
		{"no auth", "POST", artifactsPurgePath, validBody, origin, "", "application/json", 401, "unauthorized"},
		{"no origin", "POST", artifactsPurgePath, validBody, "", syntheticToken, "application/json", 403, "origin-required"},
		{"wrong origin", "POST", artifactsPurgePath, validBody, "https://evil.invalid", syntheticToken, "application/json", 403, "unexpected-origin"},
		{"get refused", "GET", artifactsPurgePath, "", "", syntheticToken, "", 405, "method-not-allowed"},
		{"wrong media", "POST", artifactsPurgePath, validBody, origin, syntheticToken, "text/plain", 415, "unsupported-media-type"},
		{"query refused", "POST", artifactsPurgePath + "?x=1", validBody, origin, syntheticToken, "application/json", 400, "bad-request"},
		{"body limit", "POST", artifactsPurgePath, strings.Repeat(" ", artifactsPurgeBodyLimit+1), origin, syntheticToken, "application/json", 413, "body-limit"},
		{"unknown top field", "POST", artifactsPurgePath, `{"targets":[{"id":"aa-1","digest":"d"}],"confirm":true,"extra":1}`, origin, syntheticToken, "application/json", 400, "bad-request"},
		{"wrong schema", "POST", artifactsPurgePath, `{"schema":"other","targets":[{"id":"aa-1","digest":"d"}],"confirm":true}`, origin, syntheticToken, "application/json", 400, "bad-request"},
		{"missing confirm", "POST", artifactsPurgePath, `{"targets":[{"id":"aa-1","digest":"d"}]}`, origin, syntheticToken, "application/json", 400, "bad-request"},
		{"confirm false", "POST", artifactsPurgePath, `{"targets":[{"id":"aa-1","digest":"d"}],"confirm":false}`, origin, syntheticToken, "application/json", 400, "bad-request"},
		{"empty targets", "POST", artifactsPurgePath, `{"targets":[],"confirm":true}`, origin, syntheticToken, "application/json", 400, "bad-request"},
		{"too many targets", "POST", artifactsPurgePath, `{"targets":[` + strings.Join(tooMany, ",") + `],"confirm":true}`, origin, syntheticToken, "application/json", 400, "bad-request"},
		{"duplicate bundle id", "POST", artifactsPurgePath, `{"targets":[{"id":"aa-1","digest":"d"},{"id":"aa-1","digest":"d"}],"confirm":true}`, origin, syntheticToken, "application/json", 400, "duplicate-bundle-id"},
		{"unknown target field", "POST", artifactsPurgePath, `{"targets":[{"id":"aa-1","digest":"d","extra":true}],"confirm":true}`, origin, syntheticToken, "application/json", 400, "bad-request"},
		{"bad overrideCooldown type", "POST", artifactsPurgePath, `{"targets":[{"id":"aa-1","digest":"d"}],"confirm":true,"overrideCooldown":"yes"}`, origin, syntheticToken, "application/json", 400, "bad-request"},
		{"cold overrideCooldown without challenge", "POST", artifactsPurgePath, `{"targets":[{"id":"aa-1","digest":"d"}],"confirm":true,"overrideCooldown":true}`, origin, syntheticToken, "application/json", 400, "cooldown-override-requires-prior-refusal"},
		{"challenge without overrideCooldown", "POST", artifactsPurgePath, `{"targets":[{"id":"aa-1","digest":"d"}],"confirm":true,"cooldownChallenge":"tok123"}`, origin, syntheticToken, "application/json", 400, "bad-request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := artifactRequest(h, tc.method, tc.path, tc.body, tc.origin, tc.token, tc.media)
			if w.Code != tc.code || !strings.Contains(w.Body.String(), `"`+tc.wantErr+`"`) {
				t.Fatalf("got code=%d body=%s want code=%d err=%s", w.Code, w.Body.String(), tc.code, tc.wantErr)
			}
		})
	}

	// Error mapping checks.
	for _, tc := range []struct {
		err     error
		code    int
		wantErr string
	}{
		{artifacts.ErrScanRunning, 409, "scan-running"},
		{artifacts.ErrStateLocked, 409, "state-locked"},
		{artifacts.ErrCooldownChallengeInvalid, 400, "cooldown-override-requires-prior-refusal"},
		{artifacts.ErrInvalidPurgeRequest, 400, "bad-request"},
		{artifacts.ErrDecisionsPartiallyPublished, 503, "decisions-partially-published"},
		{artifacts.ErrPurgeUnavailable, 503, "purge-unavailable"},
	} {
		s.purgeFn = func(context.Context, artifacts.PurgeRequest) (artifacts.PurgeResult, error) {
			return artifacts.PurgeResult{}, tc.err
		}
		w := artifactRequest(h, "POST", artifactsPurgePath, validBody, origin, syntheticToken, "application/json")
		if w.Code != tc.code || !strings.Contains(w.Body.String(), `"`+tc.wantErr+`"`) {
			t.Fatalf("error %v: got code=%d body=%s want %d %s", tc.err, w.Code, w.Body.String(), tc.code, tc.wantErr)
		}
	}

	// Valid 200 OK response validates against OpenAPI ArtifactsPurgeResponse schema.
	s.purgeFn = func(_ context.Context, req artifacts.PurgeRequest) (artifacts.PurgeResult, error) {
		return artifacts.PurgeResult{
			Schema:       artifacts.PurgeResponseSchema,
			BatchID:      "prg-20261122T160000Z-abcd1234",
			Timestamp:    "2026-11-22T16:00:00Z",
			Sink:         "trash",
			MovedCount:   1,
			MovedBytes:   26624,
			RefusedCount: 0,
			Summary:      "Moved 1 item (26 KiB) to Trash",
			Results: []artifacts.PurgeBundleOutcome{
				{
					ID:           req.Targets[0].ID,
					Path:         "/synthetic/projects/demo/artifacts/screenshot-round",
					Digest:       req.Targets[0].Digest,
					Files:        26,
					Bytes:        26624,
					Outcome:      "moved",
					Destinations: []string{"screenshot-round"},
				},
			},
			Envelope: s.envelope,
		}, nil
	}
	w := artifactRequest(h, "POST", artifactsPurgePath, validBody, origin, syntheticToken, "application/json")
	if w.Code != 200 {
		t.Fatalf("valid purge failed: code=%d body=%s", w.Code, w.Body.String())
	}
	oaBytes, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var oaDoc map[string]any
	if err := json.Unmarshal(oaBytes, &oaDoc); err != nil {
		t.Fatal(err)
	}
	schemas := oaDoc["components"].(map[string]any)["schemas"].(map[string]any)
	var decodedResp any
	if err := json.Unmarshal(w.Body.Bytes(), &decodedResp); err != nil {
		t.Fatal(err)
	}
	if err := validateSchema(schemas["ArtifactsPurgeResponse"].(map[string]any), decodedResp, schemas, "ArtifactsPurgeResponse"); err != nil {
		t.Fatalf("purge response failed OpenAPI validation: %v", err)
	}

	// Partial publication after files already moved returns 503 carrying partial
	// outcomes and validates against OpenAPI ArtifactsPurgePartialError!
	s.purgeFn = func(_ context.Context, req artifacts.PurgeRequest) (artifacts.PurgeResult, error) {
		return artifacts.PurgeResult{
			Schema:       artifacts.PurgeResponseSchema,
			BatchID:      "prg-20261122T160000Z-partial1",
			Timestamp:    "2026-11-22T16:00:00Z",
			Sink:         "trash",
			MovedCount:   1,
			PartialCount: 0,
			MovedFiles:   2,
			MovedBytes:   4096,
			Summary:      "Moved 1 item (4 KiB) to Trash",
			Results: []artifacts.PurgeBundleOutcome{
				{
					ID:           req.Targets[0].ID,
					Path:         "/synthetic/projects/demo/artifacts/partial",
					Digest:       req.Targets[0].Digest,
					Files:        2,
					Bytes:        4096,
					MovedFiles:   2,
					MovedBytes:   4096,
					Outcome:      "moved",
					Destinations: []string{"partial"},
					MovedMembers: []artifacts.PurgeMemberMove{{Source: "/synthetic/projects/demo/artifacts/partial", Destination: "partial", Bytes: 4096}},
				},
			},
		}, artifacts.ErrDecisionsPartiallyPublished
	}
	w = artifactRequest(h, "POST", artifactsPurgePath, validBody, origin, syntheticToken, "application/json")
	if w.Code != 503 {
		t.Fatalf("partial pub with moved files: got code=%d body=%s", w.Code, w.Body.String())
	}
	var decodedPartial any
	if err := json.Unmarshal(w.Body.Bytes(), &decodedPartial); err != nil {
		t.Fatal(err)
	}
	if err := validateSchema(schemas["ArtifactsPurgePartialError"].(map[string]any), decodedPartial, schemas, "ArtifactsPurgePartialError"); err != nil {
		t.Fatalf("503 partial purge error failed OpenAPI validation: %v\nbody=%s", err, w.Body.String())
	}

	// Fixture mode refuses Purge cleanly with 503 purge-unavailable.
	fixSvc := artifacts.New(artifacts.Config{Fixture: "healthy"})
	defer fixSvc.Close()
	h.config.Artifacts = fixSvc
	w = artifactRequest(h, "POST", artifactsPurgePath, validBody, origin, syntheticToken, "application/json")
	if w.Code != 503 || !strings.Contains(w.Body.String(), `"purge-unavailable"`) {
		t.Fatalf("fixture mode purge: code=%d body=%s", w.Code, w.Body.String())
	}

	// Nil provider refuses Purge cleanly with 503 purge-unavailable.
	h.config.Artifacts = nil
	w = artifactRequest(h, "POST", artifactsPurgePath, validBody, origin, syntheticToken, "application/json")
	if w.Code != 503 || !strings.Contains(w.Body.String(), `"purge-unavailable"`) {
		t.Fatalf("nil provider purge: code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestArtifactsPurgeExtendsWriteTimeoutPastServerDefault(t *testing.T) {
	h, _ := newHandler(t)
	s := &syntheticArtifacts{envelope: artifacts.New(artifacts.Config{Fixture: "healthy"}).View()}
	s.purgeFn = func(_ context.Context, req artifacts.PurgeRequest) (artifacts.PurgeResult, error) {
		time.Sleep(250 * time.Millisecond)
		return artifacts.PurgeResult{
			Schema:     artifacts.PurgeResponseSchema,
			BatchID:    "prg-slow-timeout",
			Timestamp:  "2026-11-22T16:00:00Z",
			Sink:       "trash",
			MovedCount: 1,
			MovedBytes: 1024,
			Summary:    "Moved 1 item (1 KiB) to Trash",
			Results: []artifacts.PurgeBundleOutcome{{
				ID: req.Targets[0].ID, Path: "/synthetic/p", Digest: req.Targets[0].Digest,
				Files: 1, Bytes: 1024, Outcome: "moved", Destinations: []string{"p"},
			}},
			Envelope: s.envelope,
		}, nil
	}
	h.config.Artifacts = s

	srv := httptest.NewUnstartedServer(h)
	srv.Config.WriteTimeout = 100 * time.Millisecond
	srv.Start()
	defer srv.Close()

	authority := strings.TrimPrefix(srv.URL, "http://")
	h.config.Authority = authority

	body := `{"schema":"aid.artifacts-purge/v1","targets":[{"id":"aa-0000000000000001","digest":"1111"}],"confirm":true}`
	req, err := http.NewRequest("POST", srv.URL+artifactsPurgePath, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = authority
	req.Header.Set("Origin", srv.URL)
	req.Header.Set("Authorization", "Bearer "+syntheticToken)
	req.Header.Set("Content-Type", "application/json")

	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("slow purge failed against short server WriteTimeout: %v", err)
	}
	defer resp.Body.Close()
	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("failed to read slow purge response: %v", err)
	}
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(respBytes), `"prg-slow-timeout"`) {
		t.Fatalf("slow purge expected 200 receipt, got %d body=%s", resp.StatusCode, string(respBytes))
	}
}

func TestArtifactsBundleMembersEndpointAndOpenAPIParity(t *testing.T) {
	h, _ := newHandler(t)
	fixSvc := artifacts.New(artifacts.Config{Fixture: "healthy"})
	defer fixSvc.Close()
	h.config.Artifacts = fixSvc
	const origin = "http://127.0.0.1:8123"
	const okPath = artifactsBundlesPath + "aa-0000000000000001/members"

	for _, tc := range []struct {
		name                        string
		method, path, origin, token string
		code                        int
		wantErr                     string
	}{
		{"no auth", "GET", okPath, "", "", 401, "unauthorized"},
		{"wrong origin", "GET", okPath, "https://evil.invalid", syntheticToken, 403, "unexpected-origin"},
		{"post refused", "POST", okPath, origin, syntheticToken, 405, "method-not-allowed"},
		{"unknown query refused", "GET", okPath + "?a=1", "", syntheticToken, 400, "bad-request"},
		{"bare query refused", "GET", okPath + "?", "", syntheticToken, 400, "bad-request"},
		{"negative offset refused", "GET", okPath + "?offset=-1", "", syntheticToken, 400, "bad-request"},
		{"zero limit refused", "GET", okPath + "?limit=0", "", syntheticToken, 400, "bad-request"},
		{"oversize limit refused", "GET", okPath + "?limit=5001", "", syntheticToken, 400, "bad-request"},
		{"duplicate limit refused", "GET", okPath + "?limit=10&limit=20", "", syntheticToken, 400, "bad-request"},
		{"non-integer offset refused", "GET", okPath + "?offset=abc", "", syntheticToken, 400, "bad-request"},
		{"invalid path", "GET", artifactsBundlesPath + "aa-0000000000000001/other", "", syntheticToken, 404, "route-not-found"},
		{"unknown bundle", "GET", artifactsBundlesPath + "aa-9999999999999999/members", "", syntheticToken, 404, "bundle-not-found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := artifactRequest(h, tc.method, tc.path, "", tc.origin, tc.token, "")
			if w.Code != tc.code || !strings.Contains(w.Body.String(), `"`+tc.wantErr+`"`) {
				t.Fatalf("got code=%d body=%s want %d %s", w.Code, w.Body.String(), tc.code, tc.wantErr)
			}
		})
	}

	w := artifactRequest(h, "GET", okPath, "", "", syntheticToken, "")
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("GET %s: code=%d cache=%q body=%s", okPath, w.Code, w.Header().Get("Cache-Control"), w.Body.String())
	}
	var got artifacts.BundleMembersResult
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Schema != artifacts.BundleMembersSchema || got.BundleID != "aa-0000000000000001" || got.MembersTotal != 26 || len(got.Members) != 26 || got.HasMore || got.NextOffset != nil {
		t.Fatalf("expected all 26 indexed members (beyond 20 inline cap), got %+v", got)
	}

	oaBytes, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var oaDoc map[string]any
	if err := json.Unmarshal(oaBytes, &oaDoc); err != nil {
		t.Fatal(err)
	}
	schemas := oaDoc["components"].(map[string]any)["schemas"].(map[string]any)
	var decoded any
	if err := json.Unmarshal(w.Body.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	if err := validateSchema(schemas["ArtifactBundleMembersResponse"].(map[string]any), decoded, schemas, "ArtifactBundleMembersResponse"); err != nil {
		t.Fatalf("bundle members response failed OpenAPI validation: %v", err)
	}

	// Verify multi-page iteration (?offset=&limit=10) yields all 26 unique members and validates every page against OpenAPI.
	seen := make(map[string]bool)
	offset := 0
	pages := 0
	for {
		pw := artifactRequest(h, "GET", okPath+"?offset="+strconv.Itoa(offset)+"&limit=10", "", "", syntheticToken, "")
		if pw.Code != http.StatusOK {
			t.Fatalf("page offset=%d: code=%d body=%s", offset, pw.Code, pw.Body.String())
		}
		var pageDecoded any
		if err := json.Unmarshal(pw.Body.Bytes(), &pageDecoded); err != nil {
			t.Fatal(err)
		}
		if err := validateSchema(schemas["ArtifactBundleMembersResponse"].(map[string]any), pageDecoded, schemas, "ArtifactBundleMembersResponse"); err != nil {
			t.Fatalf("paginated page offset=%d failed OpenAPI validation: %v", offset, err)
		}
		var page artifacts.BundleMembersResult
		if err := json.Unmarshal(pw.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		pages++
		for _, m := range page.Members {
			seen[m.Path] = true
		}
		if !page.HasMore {
			if page.NextOffset != nil {
				t.Fatalf("final page must have nil next_offset, got %+v", page)
			}
			break
		}
		if page.NextOffset == nil || *page.NextOffset <= offset {
			t.Fatalf("invalid next_offset on page %d: %+v", pages, page)
		}
		offset = *page.NextOffset
	}
	if pages != 3 || len(seen) != 26 {
		t.Fatalf("expected 3 pages covering 26 unique members, got pages=%d unique=%d", pages, len(seen))
	}
}

func TestArtifactsPurgeExecCutoffReturnsPartialReceipt(t *testing.T) {
	if artifactsPurgeExecTimeout != 35*time.Second || artifactsPurgeWriteTimeout != 65*time.Second {
		t.Fatalf("expected 35s exec cutoff and 65s write timeout, got exec=%v write=%v", artifactsPurgeExecTimeout, artifactsPurgeWriteTimeout)
	}
	h, _ := newHandler(t)
	h.purgeExecTimeout = 120 * time.Millisecond
	s := &syntheticArtifacts{envelope: artifacts.New(artifacts.Config{Fixture: "healthy"}).View()}
	s.purgeFn = func(ctx context.Context, req artifacts.PurgeRequest) (artifacts.PurgeResult, error) {
		dl, ok := ctx.Deadline()
		if !ok || time.Until(dl) > 250*time.Millisecond {
			t.Fatalf("expected bounded execution deadline from purgeExecTimeout, ok=%v rem=%v", ok, time.Until(dl))
		}
		<-ctx.Done()
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Fatalf("expected context.DeadlineExceeded, got %v", ctx.Err())
		}
		return artifacts.PurgeResult{
			Schema:       artifacts.PurgeResponseSchema,
			BatchID:      "prg-cutoff",
			Timestamp:    "2026-11-22T16:00:00Z",
			Sink:         "trash",
			MovedCount:   1,
			MovedFiles:   1,
			MovedBytes:   1024,
			RefusedCount: 1,
			Summary:      "Moved 1 item (1 KiB) to Trash; 1 refused",
			Results: []artifacts.PurgeBundleOutcome{
				{ID: req.Targets[0].ID, Path: "/synthetic/a", Digest: req.Targets[0].Digest, Files: 1, Bytes: 1024, Outcome: "moved", Destinations: []string{"a"}},
				{ID: req.Targets[1].ID, Path: "/synthetic/b", Digest: req.Targets[1].Digest, Files: 1, Bytes: 1024, Outcome: "refused", ErrorCode: "request-timeout", Message: "execution time budget expired"},
			},
			Envelope: s.envelope,
		}, nil
	}
	h.config.Artifacts = s
	body := `{"schema":"aid.artifacts-purge/v1","targets":[{"id":"aa-0000000000000001","digest":"1111"},{"id":"aa-0000000000000002","digest":"2222"}],"confirm":true}`
	w := artifactRequest(h, "POST", artifactsPurgePath, body, "http://127.0.0.1:8123", syntheticToken, "application/json")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"request-timeout"`) || !strings.Contains(w.Body.String(), `"prg-cutoff"`) {
		t.Fatalf("expected 200 partial receipt on exec cutoff, got %d body=%s", w.Code, w.Body.String())
	}
}

func TestArtifactsPurgeOversizedResponsePreservesBatchIDAndAnomalyDestinations(t *testing.T) {
	oaBytes, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var oaDoc map[string]any
	if err := json.Unmarshal(oaBytes, &oaDoc); err != nil {
		t.Fatal(err)
	}
	schemas := oaDoc["components"].(map[string]any)["schemas"].(map[string]any)

	makeOversizedResult := func(env artifacts.Envelope) artifacts.PurgeResult {
		bigMoved := make([]artifacts.PurgeMemberMove, 0, 200)
		bigRefused := make([]artifacts.PurgeMemberRefusal, 0, 200)
		for i := 0; i < 200; i++ {
			bigMoved = append(bigMoved, artifacts.PurgeMemberMove{
				Source:      "/synthetic/projects/demo/" + strings.Repeat("a", 120) + strconv.Itoa(i) + ".png",
				Destination: "moved-" + strconv.Itoa(i) + ".png",
				Bytes:       1024,
			})
			bigRefused = append(bigRefused, artifacts.PurgeMemberRefusal{
				Source:    "/synthetic/projects/demo/" + strings.Repeat("b", 120) + strconv.Itoa(i) + ".png",
				Bytes:     1024,
				ErrorCode: "batch-halted-after-anomaly",
				Message:   "not moved after earlier anomaly",
			})
		}
		return artifacts.PurgeResult{
			Schema:       artifacts.PurgeResponseSchema,
			BatchID:      "prg-oversized-anomaly-1",
			Timestamp:    "2026-11-22T18:00:00Z",
			Sink:         "trash",
			MovedCount:   0,
			PartialCount: 1,
			MovedFiles:   200,
			MovedBytes:   200 * 1024,
			RefusedCount: 0,
			Summary:      "Moved 200 files from 1 partial bundle to Trash; 1 identity anomaly",
			Results: []artifacts.PurgeBundleOutcome{
				{
					ID:                  "aa-0000000000000001",
					Path:                "/synthetic/projects/demo",
					Digest:              "1111",
					Files:               400,
					Bytes:               400 * 1024,
					MovedFiles:          200,
					MovedBytes:          200 * 1024,
					Outcome:             "partial",
					ErrorCode:           "post-move-identity-mismatch",
					Message:             "moved Trash entry failed post-move identity verification",
					Destinations:        []string{"anomaly-entry.png"},
					AnomalyDestinations: []string{"/Users/synthetic/.Trash/anomaly-entry.png"},
					MovedMembers:        bigMoved,
					RefusedMembers:      bigRefused,
				},
			},
			Envelope: env,
		}
	}

	const testLimit = 4096 // Tight response limit so full payload (~70 KiB) triggers compact fallback!

	for _, tc := range []struct {
		name       string
		returnErr  error
		wantStatus int
		schemaName string
	}{
		{"503-partial-anomaly-fallback", artifacts.ErrDecisionsPartiallyPublished, http.StatusServiceUnavailable, "ArtifactsPurgePartialError"},
		{"200-oversized-fallback", nil, http.StatusOK, "ArtifactsPurgeResponse"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newHandler(t)
			h.config.MaxResponseBytes = testLimit
			s := &syntheticArtifacts{envelope: artifacts.New(artifacts.Config{Fixture: "healthy"}).View()}
			s.purgeFn = func(context.Context, artifacts.PurgeRequest) (artifacts.PurgeResult, error) {
				return makeOversizedResult(s.envelope), tc.returnErr
			}
			h.config.Artifacts = s
			body := `{"schema":"aid.artifacts-purge/v1","targets":[{"id":"aa-0000000000000001","digest":"1111"}],"confirm":true}`
			w := artifactRequest(h, "POST", artifactsPurgePath, body, "http://127.0.0.1:8123", syntheticToken, "application/json")
			if w.Code != tc.wantStatus {
				t.Fatalf("got status=%d want %d body=%s", w.Code, tc.wantStatus, w.Body.String())
			}
			if w.Body.Len() > testLimit {
				t.Fatalf("compact fallback exceeded MaxResponseBytes: len=%d limit=%d", w.Body.Len(), testLimit)
			}
			raw := w.Body.String()
			if strings.Contains(raw, `"response-limit"`) {
				t.Fatalf("must NOT degrade to generic response-limit error: %s", raw)
			}
			if !strings.Contains(raw, `"prg-oversized-anomaly-1"`) || !strings.Contains(raw, `"/Users/synthetic/.Trash/anomaly-entry.png"`) {
				t.Fatalf("compact fallback MUST preserve batchId and exact anomalyDestinations: %s", raw)
			}
			var decoded any
			if err := json.Unmarshal(w.Body.Bytes(), &decoded); err != nil {
				t.Fatal(err)
			}
			if err := validateSchema(schemas[tc.schemaName].(map[string]any), decoded, schemas, tc.schemaName); err != nil {
				t.Fatalf("compact fallback failed OpenAPI %s validation: %v\nbody=%s", tc.schemaName, err, raw)
			}
		})
	}
}

func TestArtifactsPurgeTier3DropsNonAnomalyRowsToPreserveBatchIDAndAnomalyDestinations(t *testing.T) {
	oaBytes, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var oaDoc map[string]any
	if err := json.Unmarshal(oaBytes, &oaDoc); err != nil {
		t.Fatal(err)
	}
	schemas := oaDoc["components"].(map[string]any)["schemas"].(map[string]any)

	// Build 60 compact non-anomaly outcomes with long paths (>15 KiB even at Tier 2)
	// alongside 1 anomaly outcome, under a tight 2048-byte limit so Tier 1 AND Tier 2
	// BOTH overflow, forcing Tier 3 to drop non-anomaly rows and preserve batchId +
	// exact anomalyDestinations strictly <= MaxResponseBytes!
	const tightLimit = 2048
	makeTier3Result := func(env artifacts.Envelope) artifacts.PurgeResult {
		rows := make([]artifacts.PurgeBundleOutcome, 0, 61)
		for i := 0; i < 60; i++ {
			rows = append(rows, artifacts.PurgeBundleOutcome{
				ID:        "aa-non-anom-" + strconv.Itoa(i),
				Path:      "/synthetic/projects/demo/" + strings.Repeat("p", 180) + "-" + strconv.Itoa(i),
				Digest:    strings.Repeat("a", 64),
				Files:     1,
				Bytes:     1024,
				Outcome:   "refused",
				ErrorCode: "batch-halted-after-anomaly",
				Message:   "not moved because an earlier item failed post-move identity verification",
			})
		}
		rows = append(rows, artifacts.PurgeBundleOutcome{
			ID:                  "aa-anom-critical",
			Path:                "/synthetic/projects/demo/anomaly-bundle",
			Digest:              strings.Repeat("f", 64),
			Files:               1,
			Bytes:               2048,
			Outcome:             "refused",
			ErrorCode:           "post-move-identity-mismatch",
			Message:             "moved Trash entry failed post-move identity verification",
			Destinations:        []string{"anomaly-critical.png"},
			AnomalyDestinations: []string{"/Users/synthetic/.Trash/anomaly-critical.png"},
		})
		return artifacts.PurgeResult{
			Schema:       artifacts.PurgeResponseSchema,
			BatchID:      "prg-tier3-anomaly-42",
			Timestamp:    "2026-11-22T18:45:00Z",
			Sink:         "trash",
			MovedCount:   0,
			PartialCount: 0,
			MovedFiles:   0,
			MovedBytes:   0,
			RefusedCount: 61,
			Summary:      "Moved 0 items (0 B) to Trash; 1 identity anomaly",
			Results:      rows,
			Envelope:     env,
		}
	}

	for _, tc := range []struct {
		name       string
		returnErr  error
		wantStatus int
		schemaName string
	}{
		{"tier3-503-partial-anomaly", artifacts.ErrDecisionsPartiallyPublished, http.StatusServiceUnavailable, "ArtifactsPurgePartialError"},
		{"tier3-200-oversized-anomaly", nil, http.StatusOK, "ArtifactsPurgeResponse"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newHandler(t)
			h.config.MaxResponseBytes = tightLimit
			s := &syntheticArtifacts{envelope: artifacts.New(artifacts.Config{Fixture: "healthy"}).View()}
			s.purgeFn = func(context.Context, artifacts.PurgeRequest) (artifacts.PurgeResult, error) {
				return makeTier3Result(s.envelope), tc.returnErr
			}
			h.config.Artifacts = s
			body := `{"schema":"aid.artifacts-purge/v1","targets":[{"id":"aa-anom-critical","digest":"1111"}],"confirm":true}`
			w := artifactRequest(h, "POST", artifactsPurgePath, body, "http://127.0.0.1:8123", syntheticToken, "application/json")
			if w.Code != tc.wantStatus {
				t.Fatalf("got status=%d want %d body=%s", w.Code, tc.wantStatus, w.Body.String())
			}
			if w.Body.Len() > tightLimit {
				t.Fatalf("Tier 3 response exceeded tightLimit: len=%d limit=%d", w.Body.Len(), tightLimit)
			}
			raw := w.Body.String()
			if strings.Contains(raw, `"response-limit"`) {
				t.Fatalf("Tier 3 MUST NOT fall back to generic response-limit: %s", raw)
			}
			if !strings.Contains(raw, `"prg-tier3-anomaly-42"`) || !strings.Contains(raw, `"/Users/synthetic/.Trash/anomaly-critical.png"`) {
				t.Fatalf("Tier 3 MUST preserve batchId and exact anomalyDestinations: %s", raw)
			}
			var decoded any
			if err := json.Unmarshal(w.Body.Bytes(), &decoded); err != nil {
				t.Fatal(err)
			}
			if err := validateSchema(schemas[tc.schemaName].(map[string]any), decoded, schemas, tc.schemaName); err != nil {
				t.Fatalf("Tier 3 response failed OpenAPI %s validation: %v\nbody=%s", tc.schemaName, err, raw)
			}
		})
	}
}

func TestArtifactsPurgeTier3NeverSilentlyDropsEscapedAnomalyIntoEmptyResults(t *testing.T) {
	oaBytes, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var oaDoc map[string]any
	if err := json.Unmarshal(oaBytes, &oaDoc); err != nil {
		t.Fatal(err)
	}
	schemas := oaDoc["components"].(map[string]any)["schemas"].(map[string]any)

	// 254-byte heavily JSON-escaped filename (\x1b expands to \u001b = 6x in JSON).
	escapedLeaf := strings.Repeat("\x1b\"\\", 80) + ".png" // 244 bytes raw -> ~800 bytes JSON-escaped
	escapedDest := "/Users/synthetic/.Trash/" + escapedLeaf

	makeEscapedAnomaly := func(env artifacts.Envelope) artifacts.PurgeResult {
		return artifacts.PurgeResult{
			Schema:       artifacts.PurgeResponseSchema,
			BatchID:      "prg-escaped-anomaly-99",
			Timestamp:    "2026-11-22T18:55:00Z",
			Sink:         "trash",
			MovedCount:   0,
			PartialCount: 1,
			MovedFiles:   3,
			MovedBytes:   3072,
			RefusedCount: 0,
			Summary:      "Moved 3 files (3 KiB) from 1 partial bundle to Trash; 1 identity anomaly",
			Results: []artifacts.PurgeBundleOutcome{
				{
					ID:                  "aa-escaped-anom",
					Path:                "/synthetic/projects/demo/" + strings.Repeat("x", 300),
					Digest:              strings.Repeat("d", 64),
					Files:               10,
					Bytes:               10240,
					MovedFiles:          3,
					MovedBytes:          3072,
					Outcome:             "partial",
					ErrorCode:           "post-move-identity-mismatch",
					Message:             "moved Trash entry failed post-move identity verification",
					AnomalyDestinations: []string{escapedDest},
				},
			},
			Envelope: env,
		}
	}

	// Case A: Tight cap where full row overflows, but minimal Tier-3b row (empty path/digest)
	// fits with the EXACT 254-byte heavily escaped anomaly destination AND movedFiles/movedBytes intact!
	t.Run("minimal-tier3b-preserves-exact-escaped-destination-and-moved-counts", func(t *testing.T) {
		h, _ := newHandler(t)
		h.config.MaxResponseBytes = 1400
		s := &syntheticArtifacts{envelope: artifacts.New(artifacts.Config{Fixture: "healthy"}).View()}
		s.purgeFn = func(context.Context, artifacts.PurgeRequest) (artifacts.PurgeResult, error) {
			return makeEscapedAnomaly(s.envelope), artifacts.ErrDecisionsPartiallyPublished
		}
		h.config.Artifacts = s
		body := `{"schema":"aid.artifacts-purge/v1","targets":[{"id":"aa-escaped-anom","digest":"1111"}],"confirm":true}`
		w := artifactRequest(h, "POST", artifactsPurgePath, body, "http://127.0.0.1:8123", syntheticToken, "application/json")
		if w.Code != http.StatusServiceUnavailable || w.Body.Len() > 1400 {
			t.Fatalf("expected 503 partial <= 1400 bytes, got code=%d len=%d body=%s", w.Code, w.Body.Len(), w.Body.String())
		}
		if gotHdr := w.Header().Get("X-AID-Purge-Batch-ID"); gotHdr != "prg-escaped-anomaly-99" {
			t.Fatalf("expected X-AID-Purge-Batch-ID header %q, got %q", "prg-escaped-anomaly-99", gotHdr)
		}
		var parsed struct {
			Error   string                         `json:"error"`
			BatchID string                         `json:"batchId"`
			Results []artifacts.PurgeBundleOutcome `json:"results"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &parsed); err != nil {
			t.Fatal(err)
		}
		if parsed.Error != "decisions-partially-published" || parsed.BatchID != "prg-escaped-anomaly-99" || len(parsed.Results) != 1 || len(parsed.Results[0].AnomalyDestinations) != 1 || parsed.Results[0].AnomalyDestinations[0] != escapedDest {
			t.Fatalf("expected exact escaped anomaly destination preserved, got %+v", parsed)
		}
		if parsed.Results[0].MovedFiles != 3 || parsed.Results[0].MovedBytes != 3072 {
			t.Fatalf("Tier 3b MUST retain movedFiles=3 and movedBytes=3072 on partial anomaly rows, got %+v", parsed.Results[0])
		}
		var decoded any
		if err := json.Unmarshal(w.Body.Bytes(), &decoded); err != nil {
			t.Fatal(err)
		}
		if err := validateSchema(schemas["ArtifactsPurgePartialError"].(map[string]any), decoded, schemas, "ArtifactsPurgePartialError"); err != nil {
			t.Fatalf("Tier 3b response failed OpenAPI validation: %v", err)
		}
	})

	// Case B: Cap at minimum accepted limit (1024 bytes) with a heavily JSON-escaped
	// anomaly destination (~1600 bytes JSON) where even 1 minimal anomaly row CANNOT fit.
	// Server MUST NEVER silently return results: []; it MUST return explicit
	// purge-receipt-exceeded-response-limit carrying batchId + hasAnomalies=true in
	// BOTH JSON body and X-AID-Purge-Batch-ID header, and validate against OpenAPI!
	oversizedEscapedDest := "/Users/synthetic/.Trash/" + strings.Repeat("\x1b\"\\", 180) + ".png"
	for _, tc := range []struct {
		name      string
		returnErr error
	}{
		{"503-unfit-anomaly-explicit-error", artifacts.ErrDecisionsPartiallyPublished},
		{"200-unfit-anomaly-explicit-error", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newHandler(t)
			h.config.MaxResponseBytes = artifactsPurgeMinResponseBytes
			s := &syntheticArtifacts{envelope: artifacts.New(artifacts.Config{Fixture: "healthy"}).View()}
			s.purgeFn = func(context.Context, artifacts.PurgeRequest) (artifacts.PurgeResult, error) {
				res := makeEscapedAnomaly(s.envelope)
				res.Results[0].AnomalyDestinations = []string{oversizedEscapedDest}
				return res, tc.returnErr
			}
			h.config.Artifacts = s
			body := `{"schema":"aid.artifacts-purge/v1","targets":[{"id":"aa-escaped-anom","digest":"1111"}],"confirm":true}`
			w := artifactRequest(h, "POST", artifactsPurgePath, body, "http://127.0.0.1:8123", syntheticToken, "application/json")
			if w.Code != http.StatusServiceUnavailable || w.Body.Len() > artifactsPurgeMinResponseBytes {
				t.Fatalf("expected explicit 503 <= %d bytes, got code=%d len=%d body=%s", artifactsPurgeMinResponseBytes, w.Code, w.Body.Len(), w.Body.String())
			}
			if gotHdr := w.Header().Get("X-AID-Purge-Batch-ID"); gotHdr != "prg-escaped-anomaly-99" {
				t.Fatalf("expected X-AID-Purge-Batch-ID header %q, got %q", "prg-escaped-anomaly-99", gotHdr)
			}
			raw := w.Body.String()
			if strings.Contains(raw, `"results":[]`) {
				t.Fatalf("MUST NEVER silently return empty results: [] when anomalies exist: %s", raw)
			}
			if !strings.Contains(raw, `"purge-receipt-exceeded-response-limit"`) || !strings.Contains(raw, `"prg-escaped-anomaly-99"`) || !strings.Contains(raw, `"hasAnomalies":true`) {
				t.Fatalf("expected explicit purge-receipt-exceeded-response-limit with batchId and hasAnomalies=true, got: %s", raw)
			}
			var decoded any
			if err := json.Unmarshal(w.Body.Bytes(), &decoded); err != nil {
				t.Fatal(err)
			}
			if err := validateSchema(schemas["ArtifactsPurgeReceiptLimitError"].(map[string]any), decoded, schemas, "ArtifactsPurgeReceiptLimitError"); err != nil {
				t.Fatalf("purge-receipt-exceeded-response-limit failed OpenAPI validation: %v\nbody=%s", err, raw)
			}
		})
	}

	// Case C: MaxResponseBytes < 1024 refuses cleanly BEFORE calling Service.Purge (0 moves!).
	t.Run("below-min-response-limit-refuses-before-moving-files", func(t *testing.T) {
		h, _ := newHandler(t)
		h.config.MaxResponseBytes = 512
		s := &syntheticArtifacts{envelope: artifacts.New(artifacts.Config{Fixture: "healthy"}).View()}
		purgeCalls := 0
		s.purgeFn = func(context.Context, artifacts.PurgeRequest) (artifacts.PurgeResult, error) {
			purgeCalls++
			return makeEscapedAnomaly(s.envelope), nil
		}
		h.config.Artifacts = s
		body := `{"schema":"aid.artifacts-purge/v1","targets":[{"id":"aa-escaped-anom","digest":"1111"}],"confirm":true}`
		w := artifactRequest(h, "POST", artifactsPurgePath, body, "http://127.0.0.1:8123", syntheticToken, "application/json")
		if w.Code != http.StatusServiceUnavailable || purgeCalls != 0 || !strings.Contains(w.Body.String(), `"response-limit"`) {
			t.Fatalf("expected pre-move 503 response-limit with 0 purge calls, got code=%d calls=%d body=%s", w.Code, purgeCalls, w.Body.String())
		}
	})

	// Case D: Normal non-anomaly move right at MaxResponseBytes == 1024 succeeds
	// cleanly with 200 OK (never falsely triggering purge-receipt-exceeded-response-limit).
	t.Run("normal-move-at-min-response-limit-1024-succeeds-200", func(t *testing.T) {
		h, _ := newHandler(t)
		h.config.MaxResponseBytes = artifactsPurgeMinResponseBytes
		s := &syntheticArtifacts{envelope: artifacts.New(artifacts.Config{Fixture: "healthy"}).View()}
		s.purgeFn = func(context.Context, artifacts.PurgeRequest) (artifacts.PurgeResult, error) {
			return artifacts.PurgeResult{
				Schema:       artifacts.PurgeResponseSchema,
				BatchID:      "prg-normal-1024",
				Timestamp:    "2026-11-22T19:40:00Z",
				Sink:         "trash",
				MovedCount:   1,
				MovedFiles:   1,
				MovedBytes:   1024,
				RefusedCount: 0,
				Summary:      "Moved 1 item (1 KiB) to Trash",
				Results: []artifacts.PurgeBundleOutcome{
					{
						ID:           "aa-normal-1",
						Path:         "/synthetic/projects/demo/old-shot.png",
						Digest:       strings.Repeat("1", 64),
						Files:        1,
						Bytes:        1024,
						MovedFiles:   1,
						MovedBytes:   1024,
						Outcome:      "moved",
						Destinations: []string{"old-shot.png"},
					},
				},
				Envelope: s.envelope,
			}, nil
		}
		h.config.Artifacts = s
		body := `{"schema":"aid.artifacts-purge/v1","targets":[{"id":"aa-normal-1","digest":"1111"}],"confirm":true}`
		w := artifactRequest(h, "POST", artifactsPurgePath, body, "http://127.0.0.1:8123", syntheticToken, "application/json")
		if w.Code != http.StatusOK || w.Body.Len() > artifactsPurgeMinResponseBytes {
			t.Fatalf("normal non-anomaly move at 1024 bytes MUST succeed with 200 OK, got code=%d len=%d body=%s", w.Code, w.Body.Len(), w.Body.String())
		}
		if gotHdr := w.Header().Get("X-AID-Purge-Batch-ID"); gotHdr != "prg-normal-1024" {
			t.Fatalf("expected X-AID-Purge-Batch-ID header %q, got %q", "prg-normal-1024", gotHdr)
		}
		var decoded any
		if err := json.Unmarshal(w.Body.Bytes(), &decoded); err != nil {
			t.Fatal(err)
		}
		if err := validateSchema(schemas["ArtifactsPurgeResponse"].(map[string]any), decoded, schemas, "ArtifactsPurgeResponse"); err != nil {
			t.Fatalf("normal move compact 200 at 1024 failed OpenAPI validation: %v\nbody=%s", err, w.Body.String())
		}
	})
}
