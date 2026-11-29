package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/platform"
	"github.com/jochenrieger/aid/internal/work"
)

const expectedCSP = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' blob:; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'"

// syntheticWork records what reached the provider.
type syntheticWork struct {
	envelope work.Envelope
	views    int
	names    []string
}

func (s *syntheticWork) View() work.Envelope { s.views++; return s.envelope }
func (s *syntheticWork) Thumbnail(name string) ([]byte, string, bool) {
	s.names = append(s.names, name)
	if name == "cover.png" {
		return []byte("\x89PNG\r\n\x1a\nsynthetic"), "image/png", true
	}
	if name == "large.png" {
		return make([]byte, work.ThumbnailLimit+1), "image/png", true
	}
	return nil, "", false
}

func workSchemas(t *testing.T) (paths, schemas map[string]any) {
	t.Helper()
	data, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if json.Unmarshal(data, &doc) != nil {
		t.Fatal("invalid OpenAPI")
	}
	return doc["paths"].(map[string]any), doc["components"].(map[string]any)["schemas"].(map[string]any)
}

func TestWorkRoutesNeedExactHostOriginBearerAndGet(t *testing.T) {
	h, _ := newHandler(t)
	provider := &syntheticWork{envelope: work.New(work.Config{Fixture: "healthy"}).View()}
	h.config.Work = provider
	const host, origin = "127.0.0.1:8123", "http://127.0.0.1:8123"
	thumbnail := workThumbnailsPath + "cover.png"
	for _, route := range []string{workPath, thumbnail} {
		for _, c := range []struct {
			method, path, host, origin, token string
			code                              int
		}{
			{"GET", route, host, "", "", 401},
			{"GET", route, host, origin, "wrong", 401},
			{"GET", route + "?token=" + syntheticToken, host, "", "", 401},
			{"GET", route, "localhost:8123", "", syntheticToken, 403},
			{"GET", route, "untrusted.invalid:8123", "", syntheticToken, 403},
			{"GET", route, host, "https://untrusted.invalid", syntheticToken, 403},
			{"GET", route, host, "null", syntheticToken, 403},
			{"POST", route, host, origin, syntheticToken, 405},
			{"PUT", route, host, origin, syntheticToken, 405},
			{"DELETE", route, host, origin, syntheticToken, 405},
			{"HEAD", route, host, "", syntheticToken, 405},
			{"GET", route, host, origin, syntheticToken, 200},
			{"GET", route, host, "", syntheticToken, 200},
		} {
			w := request(h, c.method, c.path, c.host, c.origin, c.token)
			if w.Code != c.code || w.Header().Get("Content-Security-Policy") != expectedCSP || w.Header().Get("Cache-Control") != "no-store" ||
				w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Access-Control-Allow-Origin") != "" || strings.Contains(w.Body.String(), syntheticToken) {
				t.Fatal(c.method, c.path, c.host, c.origin, w.Code)
			}
			if c.code == 405 && w.Header().Get("Allow") != "GET" {
				t.Fatal("refused method does not name GET", c.method, route)
			}
		}
	}
	if provider.views != 2 || !reflect.DeepEqual(provider.names, []string{"cover.png", "cover.png"}) {
		t.Fatal("a refused request reached the provider", provider.views, provider.names)
	}
	duplicate := httptest.NewRequest("GET", "http://127.0.0.1:8123"+thumbnail, nil)
	duplicate.Header.Add("Authorization", "Bearer "+syntheticToken)
	duplicate.Header.Add("Authorization", "Bearer "+syntheticToken)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, duplicate)
	if w.Code != 401 {
		t.Fatal("duplicate auth accepted")
	}
}

func TestWorkThumbnailBytesAndUniformRefusals(t *testing.T) {
	h, _ := newHandler(t)
	provider := &syntheticWork{}
	h.config.Work = provider
	w := request(h, "GET", workThumbnailsPath+"cover.png", "127.0.0.1:8123", "http://127.0.0.1:8123", syntheticToken)
	if w.Code != 200 || w.Header().Get("Content-Type") != "image/png" || w.Header().Get("Content-Length") != "17" || w.Header().Get("Cross-Origin-Resource-Policy") != "same-origin" ||
		w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Content-Security-Policy") != expectedCSP || w.Body.String() != "\x89PNG\r\n\x1a\nsynthetic" {
		t.Fatal("cover response", w.Code, w.Header())
	}
	provider.names = nil
	var refusal string
	for _, path := range []string{
		"absent.png", "large.png", "cover.png?", "cover.png?x=1", "cover.png?token=" + syntheticToken, "", "cover.png/", "a/cover.png", "a%2Fcover.png", "..%2Fdirectory.json", "../directory.json", "%2e%2e/cover.png",
	} {
		w := request(h, "GET", workThumbnailsPath+path, "127.0.0.1:8123", "", syntheticToken)
		if w.Code != 404 || w.Header().Get("Content-Type") != "application/json; charset=utf-8" || !strings.Contains(w.Body.String(), `"route-not-found"`) {
			t.Fatal("refusal", path, w.Code, w.Body.String())
		}
		if refusal == "" {
			refusal = w.Body.String()
		}
		if w.Body.String() != refusal || w.Header().Get("Cross-Origin-Resource-Policy") != "" {
			t.Fatal("refusals differ", path)
		}
	}
	// Only single-segment names without a query reach the provider.
	if !reflect.DeepEqual(provider.names, []string{"absent.png", "large.png"}) {
		t.Fatal("a refused path reached the provider", provider.names)
	}
	for _, path := range []string{"/api/v1/work/", "/api/v1/work/thumbnails", "/api/v1/work/other", "/api/v1/workthumbnails/cover.png"} {
		if w := request(h, "GET", path, "127.0.0.1:8123", "", syntheticToken); w.Code != 404 {
			t.Fatal("unknown work route", path, w.Code)
		}
	}
	h.config.Work = nil
	if w := request(h, "GET", workThumbnailsPath+"cover.png", "127.0.0.1:8123", "", syntheticToken); w.Code != 404 || w.Body.String() != refusal {
		t.Fatal("cover served without a provider")
	}
}

func TestOpenAPIWorkEnvelopeStates(t *testing.T) {
	paths, schemas := workSchemas(t)
	for name, wanted := range map[string][]string{"WorkStatus": work.Statuses, "WorkReason": work.Reasons, "WorkConnectionState": work.ConnectionStates} {
		if !reflect.DeepEqual(schemas[name].(map[string]any)["enum"], enumValues(wanted)) {
			t.Fatal("enum drift", name)
		}
	}
	get := paths[workPath].(map[string]any)
	if len(get) != 1 || get["get"].(map[string]any)["responses"].(map[string]any)["200"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["$ref"] != "#/components/schemas/WorkResponse" {
		t.Fatal("work route schema drift")
	}
	thumbnail := paths[workThumbnailsPath+"{name}"].(map[string]any)
	content := thumbnail["get"].(map[string]any)["responses"].(map[string]any)["200"].(map[string]any)["content"].(map[string]any)
	if len(thumbnail) != 1 || len(content) != 3 || content["image/png"] == nil || content["image/jpeg"] == nil || content["image/webp"] == nil {
		t.Fatal("thumbnail route drift")
	}

	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(base, "catalogue")
	if err := os.Mkdir(directory, 0755); err != nil {
		t.Fatal(err)
	}
	saved := work.New(work.Config{Fixture: "healthy"}).View().Directory
	if err := os.WriteFile(filepath.Join(directory, "directory.json"), saved, 0600); err != nil {
		t.Fatal(err)
	}
	invalid := filepath.Join(base, "invalid")
	if os.Mkdir(invalid, 0700) != nil || os.WriteFile(filepath.Join(invalid, "directory.json"), []byte("{}"), 0600) != nil {
		t.Fatal("arrange invalid projection")
	}
	h, _ := newHandler(t)
	native, _ := platform.SystemDirectoryReader()
	for status, provider := range map[string]WorkProvider{
		"unconfigured": nil,
		"ok":           work.New(work.Config{Directory: directory}),
		"missing":      work.New(work.Config{Directory: filepath.Join(base, "absent")}),
		"invalid":      work.New(work.Config{Directory: invalid}),
		"unsafe":       work.New(work.Config{Directory: "relative"}),
	} {
		for _, fixture := range []bool{false, true} {
			h.config.Work = provider
			wantStatus := status
			wantUnsupported := false
			if fixture {
				h.config.Work, wantStatus = work.New(work.Config{Fixture: "unavailable", Directory: directory}), "ok"
			} else if native == nil && status != "unconfigured" && status != "unsafe" {
				wantStatus, wantUnsupported = "unsafe", true
			}
			w := request(h, "GET", workPath, "127.0.0.1:8123", "", syntheticToken)
			var decoded map[string]any
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &decoded) != nil || decoded["schema"] != work.Schema || decoded["status"] != wantStatus || (wantStatus == "ok") == (decoded["directory"] == nil) || (wantStatus == "ok") != (decoded["reason"] == nil) {
				t.Fatal("work envelope", wantStatus, w.Code, w.Body.String()[:min(200, w.Body.Len())])
			}
			if wantUnsupported && decoded["reason"] != "work-platform-unsupported" {
				t.Fatal("expected unavailable native Work proof", decoded["reason"])
			}
			if err := validateSchema(schemas["WorkResponse"].(map[string]any), decoded, schemas, "WorkResponse"); err != nil {
				t.Fatal(status, err)
			}
		}
	}
}

// The application passes its fixture on, so a configured catalogue directory
// is never opened in fixture mode.
func TestApplicationWorkFollowsTheFixture(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app, err := NewApplication(ApplicationConfig{StateDirectory: filepath.Join(base, "state"), Fixture: "healthy", Work: &work.Config{Directory: filepath.Join(base, "absent")}, Assets: fstest.MapFS{"index.html": {Data: []byte("public")}}})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	if e := app.Work.View(); e.Status != "ok" || e.Connection.State != "connected" {
		t.Fatal("fixture work", e.Status, e.Reason)
	}
	if _, _, ok := app.Work.Thumbnail(work.FixtureCover); !ok {
		t.Fatal("fixture cover not served")
	}
}

type syntheticWorkRefresh struct {
	calls int
	err   error
}

func (s *syntheticWorkRefresh) Refresh() error { s.calls++; return s.err }

func TestWorkRefreshStrictMutationContract(t *testing.T) {
	h, _ := newHandler(t)
	s := &syntheticWorkRefresh{}
	h.config.WorkRefresh = s
	const origin = "http://127.0.0.1:8123"
	for _, tc := range []struct {
		method, path, body, origin, token, media string
		code                                     int
	}{
		{"GET", workRefreshPath, "", "", syntheticToken, "", 405},
		{"HEAD", workRefreshPath, "{}", origin, syntheticToken, "application/json", 405},
		{"PUT", workRefreshPath, "{}", origin, syntheticToken, "application/json", 405},
		{"POST", workPath, "{}", origin, syntheticToken, "application/json", 405},
		{"POST", workRefreshPath, "{}", "", syntheticToken, "application/json", 403},
		{"POST", workRefreshPath, "{}", "https://untrusted.invalid", syntheticToken, "application/json", 403},
		{"POST", workRefreshPath, "{}", origin, "", "application/json", 401},
		{"POST", workRefreshPath, "{}", origin, "expired-token", "application/json", 401},
		{"POST", workRefreshPath, "{}", origin, syntheticToken, "text/plain", 415},
		{"POST", workRefreshPath + "?", "{}", origin, syntheticToken, "application/json", 400},
		{"POST", workRefreshPath + "?root=/synthetic", "{}", origin, syntheticToken, "application/json", 400},
		{"POST", workRefreshPath, `{"path":"/synthetic"}`, origin, syntheticToken, "application/json", 400},
		{"POST", workRefreshPath, `{"command":"scan"}`, origin, syntheticToken, "application/json", 400},
		{"POST", workRefreshPath, `{"metadata":{}}`, origin, syntheticToken, "application/json", 400},
		{"POST", workRefreshPath, `{"x":1,"x":2}`, origin, syntheticToken, "application/json", 400},
		{"POST", workRefreshPath, `null`, origin, syntheticToken, "application/json", 400},
		{"POST", workRefreshPath, `[]`, origin, syntheticToken, "application/json", 400},
		{"POST", workRefreshPath, `{} {}`, origin, syntheticToken, "application/json", 400},
		{"POST", workRefreshPath, ``, origin, syntheticToken, "application/json", 400},
		{"POST", workRefreshPath, strings.Repeat(" ", workRefreshBodyLimit+1), origin, syntheticToken, "application/json", 413},
	} {
		w := artifactRequest(h, tc.method, tc.path, tc.body, tc.origin, tc.token, tc.media)
		if w.Code != tc.code || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal(tc.method, tc.path, w.Code, w.Body.String())
		}
		if s.calls != 0 {
			t.Fatal("rejected request reached worker")
		}
	}
	for _, mutation := range []func(*http.Request){
		func(r *http.Request) { r.Host = "localhost:8123" },
		func(r *http.Request) { r.Header.Add("Origin", origin) },
		func(r *http.Request) { r.Header.Add("Authorization", "Bearer "+syntheticToken) },
		func(r *http.Request) { r.Header.Add("Content-Type", "application/json") },
		// An unknown/chunked length still obeys the streaming body bound.
		func(r *http.Request) {
			r.ContentLength = -1
			r.Body = io.NopCloser(strings.NewReader(strings.Repeat(" ", workRefreshBodyLimit+1)))
		},
	} {
		r := httptest.NewRequest("POST", origin+workRefreshPath, strings.NewReader("{}"))
		r.Header.Set("Origin", origin)
		r.Header.Set("Authorization", "Bearer "+syntheticToken)
		r.Header.Set("Content-Type", "application/json")
		mutation(r)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code == 202 || s.calls != 0 {
			t.Fatal("malformed request reached worker", w.Code)
		}
	}
	// A GET of Work and thumbnail navigation cannot queue a collection.
	h.config.Work = work.New(work.Config{Fixture: "healthy"})
	if w := artifactRequest(h, "GET", workPath, "", "", syntheticToken, ""); w.Code != 200 || s.calls != 0 {
		t.Fatal("GET invoked worker")
	}
	for _, route := range []string{workRefreshPath + "/", workRefreshPath + "/other"} {
		if w := artifactRequest(h, "GET", route, "", "", syntheticToken, ""); w.Code != 404 {
			t.Fatal("nonexact path accepted")
		}
	}
	_, schemas := workSchemas(t)
	for i := 0; i < 3; i++ {
		w := artifactRequest(h, "POST", workRefreshPath, " { } \n", origin, syntheticToken, "application/json")
		var response any
		if w.Code != 202 || json.Unmarshal(w.Body.Bytes(), &response) != nil {
			t.Fatal("acknowledgement", w.Code)
		}
		if err := validateSchema(schemas["WorkRefreshResponse"].(map[string]any), response, schemas, "WorkRefreshResponse"); err != nil {
			t.Fatal(err)
		}
	}
	if s.calls != 3 {
		t.Fatal("refresh was not forwarded once per accepted request")
	}
	// Provider failures cannot leak raw errors, paths or payloads.
	s.err = errors.New("/private/synthetic-secret")
	w := artifactRequest(h, "POST", workRefreshPath, "{}", origin, syntheticToken, "application/json")
	if w.Code != 503 || !strings.Contains(w.Body.String(), "refresh-unavailable") || strings.Contains(w.Body.String(), "private") {
		t.Fatal("unsafe refusal", w.Body.String())
	}
	h.config.WorkRefresh = nil
	if w := artifactRequest(h, "POST", workRefreshPath, "{}", origin, syntheticToken, "application/json"); w.Code != 503 {
		t.Fatal("absent worker not refused")
	}
	paths, _ := workSchemas(t)
	route := paths[workRefreshPath].(map[string]any)
	if len(route) != 1 || route["post"] == nil {
		t.Fatal("refresh OpenAPI method drift")
	}
}

func TestOpenAPIWorkBundledProviderStates(t *testing.T) {
	_, schemas := workSchemas(t)
	base := work.New(work.Config{Fixture: "healthy"}).View()
	for _, provider := range []work.Provider{
		{Mode: "bundled", RefreshAvailable: true},
		{Mode: "bundled", RefreshAvailable: true, Reason: model.Pointer("catalogue-refresh-failed")},
		{Mode: "bundled", Reason: model.Pointer("catalogue-not-running")},
		{Mode: "bundled", Reason: model.Pointer("catalogue-unavailable")},
	} {
		base.Provider = provider
		encoded, err := json.Marshal(base)
		if err != nil {
			t.Fatal(err)
		}
		var decoded any
		if json.Unmarshal(encoded, &decoded) != nil {
			t.Fatal("invalid envelope")
		}
		if err := validateSchema(schemas["WorkResponse"].(map[string]any), decoded, schemas, "WorkResponse"); err != nil {
			t.Fatal(provider, err)
		}
	}
}

func TestWorkHTTPNeverUpgradesOrLeaksUnprovedContext(t *testing.T) {
	h, _ := newHandler(t)
	base := work.New(work.Config{Fixture: "healthy"}).View()
	for _, c := range []struct {
		displayed, current string
		proved, want       bool
	}{
		{fixtureSourceContext, fixtureSourceContext, true, true}, {"", fixtureSourceContext, true, false}, {fixtureSourceContext, strings.Repeat("a", 64), true, false}, {fixtureSourceContext, fixtureSourceContext, false, false}, {"/raw/private/path", fixtureSourceContext, true, false},
	} {
		e := base
		e.SourceContext = optional(c.displayed)
		e.Presentation = &work.Presentation{SourceContext: c.displayed, Generation: "synthetic", Projects: []work.ProjectFolders{}}
		provider := &sourceWork{syntheticWork: syntheticWork{envelope: e}, proof: c.current, proved: c.proved}
		h.config.Work = provider
		w := request(h, "GET", workPath, "127.0.0.1:8123", "", syntheticToken)
		var reply work.Envelope
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &reply) != nil || (reply.SourceContext != nil) != c.want || (reply.Presentation != nil) != c.want || strings.Contains(w.Body.String(), "/raw/private/path") {
			t.Fatal("unproved Work context", w.Body.String())
		}
		if len(reply.Directory) == 0 {
			t.Fatal("read-only saved records discarded")
		}
	}
}
