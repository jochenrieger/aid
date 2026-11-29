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
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jochenrieger/aid/internal/catalogueprovider"
	"github.com/jochenrieger/aid/internal/catalogueworker"
	"github.com/jochenrieger/aid/internal/platform"
	"github.com/jochenrieger/aid/internal/setupstore"
	"github.com/jochenrieger/aid/internal/work"
)

func sourceFields() *setupstore.ProjectFields {
	return &setupstore.ProjectFields{Schema: "cag-project/2", Name: "Example", Kind: "personal", Org: "jr", Hosting: "local", Phase: "build", Cadence: "weekly", Importance: "normal", Entry: "README.md"}
}
func sourceFleetFields() *setupstore.FleetFields {
	return &setupstore.FleetFields{Classification: "project", DevelopmentState: "active", Note: "Synthetic authored project"}
}
func sourceCheckSchema(t *testing.T, name string, body []byte) {
	t.Helper()
	_, schemas := workSchemas(t)
	var value any
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatal(err)
	}
	if err := validateSchema(map[string]any{"$ref": "#/components/schemas/" + name}, value, schemas, name); err != nil {
		t.Fatal(err, string(body))
	}
}

func sourceCheckDeclaredError(t *testing.T, route string, response *httptest.ResponseRecorder) {
	t.Helper()
	paths, schemas := workSchemas(t)
	responses := paths[route].(map[string]any)["post"].(map[string]any)["responses"].(map[string]any)
	declared, ok := responses[strconv.Itoa(response.Code)].(map[string]any)
	if !ok {
		t.Fatalf("%s returned undeclared HTTP %d: %s", route, response.Code, response.Body.String())
	}
	schema := declared["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
	if schema["$ref"] != "#/components/schemas/SetupSourceError" || schemas["SetupSourceError"].(map[string]any)["additionalProperties"] != false {
		t.Fatal("source error response does not use the closed SetupSourceError schema", route, response.Code)
	}
	var answer any
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if err := validateSchema(schema, answer, schemas, route); err != nil {
		t.Fatal(err, response.Body.String())
	}
}

type sourceUnreadBody struct{ t *testing.T }

func (b sourceUnreadBody) Read([]byte) (int, error) {
	b.t.Fatal("security refusal read body")
	return 0, io.EOF
}
func (b sourceUnreadBody) Close() error { return nil }

func TestSourceSecurityBeforeBodyAndStrictLimits(t *testing.T) {
	s := newSetupHarness(t)
	for _, route := range []string{setupSourcePreviewPath, setupSourceApplyPath} {
		for _, test := range []struct {
			name, method, suffix string
			change               func(*http.Request)
			code                 int
			reason               string
		}{
			{"host", "POST", "", func(r *http.Request) { r.Host = "foreign.invalid" }, 403, "unexpected-host"},
			{"origin", "POST", "", prefsHeader("Origin", "https://foreign.invalid"), 403, "unexpected-origin"},
			{"duplicate-origin", "POST", "", func(r *http.Request) { r.Header.Add("Origin", prefsOrigin) }, 403, "unexpected-origin"},
			{"missing-origin", "POST", "", prefsHeader("Origin", ""), 403, "origin-required"},
			{"auth", "POST", "", prefsHeader("Authorization", ""), 401, "unauthorized"},
			{"duplicate-auth", "POST", "", func(r *http.Request) { r.Header.Add("Authorization", "Bearer "+syntheticToken) }, 401, "unauthorized"},
			{"query", "POST", "?x=1", nil, 400, "bad-request"},
			{"empty-query", "POST", "?", nil, 400, "bad-request"},
			{"media", "POST", "", prefsHeader("Content-Type", "text/plain"), 415, "unsupported-media-type"},
			{"duplicate-media", "POST", "", func(r *http.Request) { r.Header.Add("Content-Type", "application/json") }, 415, "unsupported-media-type"},
			{"get", "GET", "", nil, 405, "method-not-allowed"},
			{"put", "PUT", "", nil, 405, "method-not-allowed"},
			{"delete", "DELETE", "", nil, 405, "method-not-allowed"},
		} {
			t.Run(route+test.name, func(t *testing.T) {
				w, body := setupDo(s.handler, test.method, route+test.suffix, "", func(r *http.Request) {
					r.Body = sourceUnreadBody{t}
					if test.change != nil {
						test.change(r)
					}
				})
				if w.Code != test.code || body["error"] != test.reason || w.Header().Get("Cache-Control") != "no-store" {
					t.Fatal(w.Code, w.Body.String())
				}
			})
		}
		limit := setupRoutes[route]
		for _, streaming := range []bool{false, true} {
			body := `{"x":"` + strings.Repeat("x", int(limit)) + `"}`
			w, b := setupDo(s.handler, "POST", route, body, func(r *http.Request) {
				if streaming {
					r.ContentLength = -1
				}
			})
			if w.Code != 413 || b["error"] != "body-limit" {
				t.Fatal(w.Code, b)
			}
		}
		// Exactly the limit is parsed, not classified as oversized.
		w, b := setupDo(s.handler, "POST", route, `{}`+strings.Repeat(" ", int(limit)-2), nil)
		if w.Code != 400 || b["error"] != "bad-request" {
			t.Fatal(w.Code, b)
		}
	}
}

func TestSourceStrictNestedCodec(t *testing.T) {
	s := newSetupHarness(t)
	base := map[string]any{"rootId": "rt_AAAAAAAAAAAAAAAAAAAAAA", "candidateId": "cd_AAAAAAAAAAAAAAAAAAAAAA", "project": sourceFields(), "fleet": sourceFleetFields()}
	good := mustJSON(base)
	var generic map[string]any
	json.Unmarshal([]byte(good), &generic)
	cases := []string{`null`, `[]`, `{} `, good + `{}`, strings.Replace(good, `"rootId":`, `"rootId":"rt_AAAAAAAAAAAAAAAAAAAAAA","rootId":`, 1)}
	for _, key := range []string{"rootId", "candidateId", "project", "fleet"} {
		var m map[string]any
		json.Unmarshal([]byte(good), &m)
		delete(m, key)
		cases = append(cases, mustJSON(m))
	}
	for _, parent := range []string{"project", "fleet"} {
		fields := generic[parent].(map[string]any)
		for key := range fields {
			for _, kind := range []string{"missing", "type", "duplicate"} {
				var m map[string]any
				json.Unmarshal([]byte(good), &m)
				nested := m[parent].(map[string]any)
				switch kind {
				case "missing":
					delete(nested, key)
				case "type":
					nested[key] = []any{}
				case "duplicate":
				}
				raw := mustJSON(m)
				if kind == "duplicate" {
					needle := `"` + key + `":`
					raw = strings.Replace(raw, needle, needle+`null,`+needle, 1)
				}
				cases = append(cases, raw)
			}
		}
		var m map[string]any
		json.Unmarshal([]byte(good), &m)
		m[parent].(map[string]any)["extra"] = true
		cases = append(cases, mustJSON(m))
		for _, value := range []any{true, 12, "object", []any{}} {
			m[parent] = value
			cases = append(cases, mustJSON(m))
		}
	}
	for _, body := range cases {
		w, b := setupDo(s.handler, "POST", setupSourcePreviewPath, body, nil)
		if w.Code != 400 || b["error"] != "bad-request" {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body.String())
		}
	}
	// Required nulls are valid JSON shape; availability/root checks then run.
	for _, body := range []string{good, strings.Replace(good, `"work_context":null`, `"work_context":"personal"`, 1), `{"rootId":"rt_AAAAAAAAAAAAAAAAAAAAAA","candidateId":"cd_AAAAAAAAAAAAAAAAAAAAAA","project":null,"fleet":null}`} {
		w, b := setupDo(s.handler, "POST", setupSourcePreviewPath, body, nil)
		if w.Code != 422 || b["error"] == "bad-request" {
			t.Fatal(w.Code, w.Body.String())
		}
		sourceCheckDeclaredError(t, setupSourcePreviewPath, w)
	}
	for _, body := range []string{`{}`, `{"previewId":null}`, `{"previewId":"pv_x"}`, `{"previewId":"pv_AAAAAAAAAAAAAAAAAAAAAA","previewId":"pv_AAAAAAAAAAAAAAAAAAAAAA"}`, `{"previewId":"pv_AAAAAAAAAAAAAAAAAAAAAA","path":"x"}`} {
		w, b := setupDo(s.handler, "POST", setupSourceApplyPath, body, nil)
		if w.Code != 400 || b["error"] != "bad-request" {
			t.Fatal(w.Code, b)
		}
	}
}

// Map only an explicitly authored logical root into the test's own native tree.
// This bypasses temporary-location policy for fixtures, never native file proof.
type sourceAPIPlatform struct {
	setupstore.Platform
	logical, physical string
}

func (p sourceAPIPlatform) Home() (string, error) { return "/Users/synthetic", nil }
func (p sourceAPIPlatform) mapped(name string) string {
	if name == p.logical || strings.HasPrefix(name, p.logical+"/") {
		return p.physical + strings.TrimPrefix(name, p.logical)
	}
	return name
}
func (p sourceAPIPlatform) Inspect(name string) (setupstore.Proof, error) {
	return p.Platform.Inspect(p.mapped(name))
}
func (p sourceAPIPlatform) List(name string, e setupstore.Evidence, n int) ([]setupstore.Child, bool, error) {
	return p.Platform.List(p.mapped(name), e, n)
}
func (p sourceAPIPlatform) InspectMarkers(name string) (setupstore.Proof, bool, bool, error) {
	return p.Platform.InspectMarkers(p.mapped(name))
}

type sourceAPIReader struct {
	underlying        platform.DirectoryReader
	logical, physical string
	calls             atomic.Int32
	hook              func(context.Context)
	entriesHook       func(context.Context)
	entriesFail       bool
}

func (r *sourceAPIReader) OpenRoot(ctx context.Context, name string) (platform.Directory, platform.Outcome) {
	if name == r.logical {
		r.calls.Add(1)
		if r.hook != nil {
			r.hook(ctx)
		}
		name = r.physical
	}
	d, outcome := r.underlying.OpenRoot(ctx, name)
	return r.wrap(d, outcome)
}

func (r *sourceAPIReader) wrap(d platform.Directory, outcome platform.Outcome) (platform.Directory, platform.Outcome) {
	if outcome != platform.Found {
		return d, outcome
	}
	return &sourceNativeDirectory{MetadataDirectory: d.(platform.MetadataDirectory), provider: d.(platform.ProviderDirectory), reader: r}, outcome
}

type sourceNativeDirectory struct {
	platform.MetadataDirectory
	provider platform.ProviderDirectory
	reader   *sourceAPIReader
}

func (d *sourceNativeDirectory) OpenChild(name string) (platform.Directory, platform.Outcome) {
	return d.reader.wrap(d.MetadataDirectory.OpenChild(name))
}
func (d *sourceNativeDirectory) Protected() platform.Outcome { return d.provider.Protected() }
func (d *sourceNativeDirectory) ProtectedFile(f *os.File) platform.Outcome {
	return d.provider.ProtectedFile(f)
}
func (d *sourceNativeDirectory) MkdirExclusive(name string) platform.Outcome {
	return d.provider.MkdirExclusive(name)
}
func (d *sourceNativeDirectory) PublishNoReplace(a, b string) platform.Outcome {
	return d.provider.PublishNoReplace(a, b)
}
func (d *sourceNativeDirectory) Entries(ctx context.Context, limit int) ([]os.DirEntry, platform.Outcome) {
	if d.reader.entriesHook != nil {
		d.reader.entriesHook(ctx)
	}
	if d.reader.entriesFail {
		return nil, platform.Failed
	}
	return d.MetadataDirectory.Entries(ctx, limit)
}

type sourceAPIWorker struct {
	issue     error
	lastIssue error
	stop      chan struct{}
	started   chan struct{}
	once      sync.Once
}

func (w *sourceAPIWorker) Run(ctx context.Context) error {
	close(w.started)
	select {
	case <-ctx.Done():
		return nil
	case <-w.stop:
		return w.issue
	}
}
func (w *sourceAPIWorker) LastError() error { return w.lastIssue }
func (w *sourceAPIWorker) Refresh() error   { panic("source API invoked refresh") }
func (w *sourceAPIWorker) Close() error     { w.once.Do(func() { close(w.stop) }); return nil }

type sourceAPIApp struct {
	app               *Application
	config            ApplicationConfig
	reader            *sourceAPIReader
	worker            *sourceAPIWorker
	physical, logical string
	now               time.Time
	request           setupstore.SourceRequest
	fault             string
	sourceOpen        func() // source-only hook before capture/reproof opens
}

func newSourceAPIApp(t *testing.T, external bool) *sourceAPIApp {
	t.Helper()
	native, _ := platform.SystemDirectoryReader()
	if native == nil || !platform.Supported() {
		t.Skip("native authored fixture requires Darwin/cgo")
	}
	f := &sourceAPIApp{logical: "/Users/synthetic/workspaces/api", now: time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)}
	dir := privateTemp(t)
	assets := fstest.MapFS{"index.html": {Data: []byte("ok")}}
	seed, err := NewApplication(ApplicationConfig{StateDirectory: dir, Fixture: "healthy", Assets: assets})
	if err != nil {
		t.Fatal(err)
	}
	host := seed.Store.Snapshot().Host.ID
	seed.Close()
	f.physical = filepath.Join(filepath.Dir(dir), "workspace")
	if err = os.MkdirAll(filepath.Join(f.physical, "example"), 0755); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(f.physical, "example", "README.md"), []byte("authored entry never read"), 0644); err != nil {
		t.Fatal(err)
	}
	p := sourceAPIPlatform{Platform: setupstore.SystemPlatform(), logical: f.logical, physical: f.physical}
	f.reader = &sourceAPIReader{underlying: native, logical: f.logical, physical: f.physical}
	proof, err := p.Inspect(f.logical)
	if err != nil {
		t.Fatal(err)
	}
	rid, _ := setupstore.NewID(setupstore.PrefixRoot)
	pid, _ := setupstore.NewID(setupstore.PrefixProducer)
	root := setupstore.Root{RootID: rid, Path: f.logical, Evidence: proof.Evidence(), RegisteredAt: f.now.Format(time.RFC3339Nano)}
	desired := setupstore.Provider{Mode: setupstore.ModeBundled, ProducerID: &pid, RootID: &rid, StagedAt: root.RegisteredAt}
	if external {
		ext := filepath.Join(filepath.Dir(dir), "external")
		if err = os.Mkdir(ext, 0700); err != nil {
			t.Fatal(err)
		}
		ep, err := p.Inspect(ext)
		if err != nil {
			t.Fatal(err)
		}
		e := ep.Evidence()
		desired = setupstore.Provider{Mode: setupstore.ModeExternal, ProducerID: &pid, CatalogueDirectory: &ext, CatalogueEvidence: &e, StagedAt: root.RegisteredAt}
	}
	authored := setupstore.Setup{Workspace: setupstore.Workspace{Root: &root}, Provider: &desired, Bindings: []setupstore.Binding{}, Progress: setupstore.Progress{LastStep: "workspace"}}
	data, _ := json.Marshal(map[string]any{"version": 1, "hostId": host, "revision": 1, "setup": authored})
	if err = os.WriteFile(filepath.Join(dir, "setup.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	deps := catalogueprovider.FilesystemDependencies{Reader: f.reader, CheckBundled: func(context.Context, catalogueprovider.Registration) error { return nil }}
	selected, _, err := catalogueprovider.Prepare(t.Context(), catalogueprovider.Expectations{HostID: host, StateDirectory: dir, ProducerID: pid}, desired, &root, deps)
	if err != nil {
		t.Fatal(err)
	}
	reg := selected.Registration()
	selected.Close()
	f.worker = &sourceAPIWorker{stop: make(chan struct{}), started: make(chan struct{})}
	f.config = ApplicationConfig{StateDirectory: dir, Assets: assets, History: "off", CatalogueMode: desired.Mode, CatalogueProducer: pid, Work: &work.Config{Directory: reg.CatalogueDirectory}, catalogueDependencies: deps,
		setupConfig: func(c setupstore.Config) setupstore.Config {
			c.Platform = p
			c.Policy = setupstore.Policy{StateDirectory: dir}
			c.Source.Reader = sourceMetadataReader{f: f}
			c.Now = func() time.Time { return f.now }
			return c
		},
		openCatalogue: func(context.Context, catalogueworker.Config) (catalogueLifecycle, error) { return f.worker, nil }}
	if !external {
		f.config.WorkspaceRoot = f.logical
	}
	f.app, err = NewApplication(f.config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.app.Close)
	if f.app.catalogue != nil {
		f.app.catalogue.Start(t.Context())
		awaitCatalogue(t, f.worker.started)
	}
	candidate, err := f.app.Setup.Store.Resolve(rid, "example")
	if err != nil {
		t.Fatal(err)
	}
	f.request = setupstore.SourceRequest{RootID: rid, CandidateID: candidate.CandidateID, Project: sourceFields(), Fleet: sourceFleetFields()}
	return f
}

func sourceAppDo(t *testing.T, a *Application, route string, body any, change func(*http.Request)) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	raw, err := os.ReadFile(a.TokenFile)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", a.URL+route, strings.NewReader(mustJSON(body)))
	r.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(raw)))
	r.Header.Set("Origin", a.URL)
	r.Header.Set("Content-Type", "application/json")
	if change != nil {
		change(r)
	}
	w := httptest.NewRecorder()
	a.server.Handler.ServeHTTP(w, r)
	var out map[string]any
	json.Unmarshal(w.Body.Bytes(), &out)
	return w, out
}

func (f *sourceAPIApp) preview(t *testing.T) string {
	t.Helper()
	w, b := sourceAppDo(t, f.app, setupSourcePreviewPath, f.request, nil)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	sourceCheckSchema(t, "SetupSourcePreviewResponse", w.Body.Bytes())
	return b["previewId"].(string)
}

func TestSourceActualApplicationApplyNoopDriftReplayAndLoss(t *testing.T) {
	f := newSourceAPIApp(t, false)
	revision := f.app.Setup.Store.View().Revision
	id := f.preview(t)
	w, _ := sourceAppDo(t, f.app, setupSourceApplyPath, map[string]any{"previewId": id}, nil)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	sourceCheckSchema(t, "SetupSourceApplyResponse", w.Body.Bytes())
	var answer setupstore.SourceApply
	json.Unmarshal(w.Body.Bytes(), &answer)
	if len(answer.Results) != 2 || answer.Refreshed || !answer.Results[0].Visible || !answer.Results[1].Visible {
		t.Fatal(answer)
	}
	if f.app.Setup.Store.View().Revision != revision {
		t.Fatal("source operation changed private revision")
	}
	w, b := sourceAppDo(t, f.app, setupSourceApplyPath, map[string]any{"previewId": id}, nil)
	if w.Code != 410 || b["error"] != "preview-expired" {
		t.Fatal(w.Code, b)
	}
	sourceCheckDeclaredError(t, setupSourceApplyPath, w)
	id = f.preview(t)
	w, _ = sourceAppDo(t, f.app, setupSourceApplyPath, map[string]any{"previewId": id}, nil)
	json.Unmarshal(w.Body.Bytes(), &answer)
	if w.Code != 200 || answer.Results[0].Visible || answer.Results[1].Visible {
		t.Fatal(w.Code, answer)
	}
	id = f.preview(t)
	name := filepath.Join(f.physical, "example", "PROJECT.yml")
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(name, append(data, []byte("# editor\n")...), 0644); err != nil {
		t.Fatal(err)
	}
	w, b = sourceAppDo(t, f.app, setupSourceApplyPath, map[string]any{"previewId": id}, nil)
	if w.Code != 409 || b["error"] != "preview-drift" {
		t.Fatal(w.Code, b)
	}
	sourceCheckDeclaredError(t, setupSourceApplyPath, w)
	// Expiry and unknown confirmations share the consumed response.
	id = f.preview(t)
	f.now = f.now.Add(11 * time.Minute)
	w, b = sourceAppDo(t, f.app, setupSourceApplyPath, map[string]any{"previewId": id}, nil)
	if w.Code != 410 || b["error"] != "preview-expired" {
		t.Fatal(w.Code, b)
	}
	sourceCheckDeclaredError(t, setupSourceApplyPath, w)
}

func TestSourceActualApplicationAuthorityLossAndDesiredMismatch(t *testing.T) {
	for _, kind := range []string{"selection", "catalogue", "terminal", "identity-error", "closed", "canceled", "desired"} {
		t.Run(kind, func(t *testing.T) {
			f := newSourceAPIApp(t, false)
			f.preview(t)
			switch kind {
			case "selection":
				if err := os.Remove(filepath.Join(f.config.StateDirectory, "catalogue-providers", f.config.CatalogueProducer, "registration.json")); err != nil {
					t.Fatal(err)
				}
			case "catalogue":
				if err := os.Rename(f.config.Work.Directory, f.config.Work.Directory+"-old"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(f.config.Work.Directory, 0700); err != nil {
					t.Fatal(err)
				}
			case "terminal":
				f.worker.Close()
				awaitCatalogue(t, f.app.catalogue.done)
			case "identity-error":
				f.worker.lastIssue = catalogueworker.ErrIdentity
			case "closed":
				f.app.Close()
			case "desired":
				title := "pending title"
				if _, err := f.app.Setup.Store.SaveWorkspace(f.app.Setup.Store.View().Revision, &title); err != nil {
					t.Fatal(err)
				}
				if _, err := f.app.Setup.Store.StageProvider(f.app.Setup.Store.View().Revision, setupstore.ModeNone, nil); err != nil {
					t.Fatal(err)
				}
			}
			w, b := sourceAppDo(t, f.app, setupSourcePreviewPath, f.request, func(r *http.Request) {
				if kind == "canceled" {
					ctx, cancel := context.WithCancel(r.Context())
					cancel()
					*r = *r.WithContext(ctx)
				}
			})
			if kind == "desired" {
				if w.Code != 200 {
					t.Fatal("desired settings overrode actual selection", w.Code, b)
				}
				return
			}
			if w.Code != 503 || b["error"] != "source-unavailable" && b["error"] != "setup-unavailable" {
				t.Fatal(kind, w.Code, b)
			}
		})
	}
}

func TestSourceExternalForgedApplyAndLegacyRefusal(t *testing.T) {
	f := newSourceAPIApp(t, true)
	id := f.preview(t)
	w, b := sourceAppDo(t, f.app, setupSourceApplyPath, map[string]any{"previewId": id}, nil)
	if w.Code != 422 || b["error"] != "external-owner" {
		t.Fatal(w.Code, b)
	}
	sourceCheckDeclaredError(t, setupSourceApplyPath, w)
	if _, err := os.Stat(filepath.Join(f.physical, "example", "PROJECT.yml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("external wrote source", err)
	}
	f.app.Close()
	f.config.CatalogueProducer = ""
	a, err := NewApplication(f.config)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	w, b = sourceAppDo(t, a, setupSourcePreviewPath, f.request, nil)
	if w.Code != 503 || b["error"] != "source-unavailable" {
		t.Fatal(w.Code, b)
	}
	sourceCheckDeclaredError(t, setupSourcePreviewPath, w)
}

func TestSourceClosedStatusMappingAndResponseCodecBounds(t *testing.T) {
	for _, group := range []struct {
		code   int
		errors []error
	}{
		{409, []error{setupstore.ErrPreviewDrift}}, {410, []error{setupstore.ErrPreviewExpired}},
		{422, []error{setupstore.ErrSourceFields, setupstore.ErrSourceUnpatchable, setupstore.ErrSourceUnsafe, setupstore.ErrSourceOwner, setupstore.ErrExternalOwner, setupstore.ErrRootUnknown, setupstore.ErrRootChanged, setupstore.ErrCandidateUnknown}},
		{503, []error{setupstore.ErrSourceUnavailable, setupstore.ErrUnavailable, setupstore.ErrPreviewCapacity}},
	} {
		for _, err := range group.errors {
			if got := setupStatus(err); got != group.code {
				t.Fatal(err, got)
			}
		}
	}
	// Deliberately maximal escaping of two complete old/new 64 KiB sources.
	patch := strings.Repeat("\x01", 2*setupstore.SourceFileLimit) + strings.Repeat("+", 2*setupstore.SourceFileLimit) + strings.Repeat("p", 4096)
	preview := setupstore.SourcePreview{PreviewID: "pv_AAAAAAAAAAAAAAAAAAAAAA", ExpiresAt: "2026-10-16T12:00:00Z", ApplyAllowed: true, Files: []setupstore.SourcePreviewFile{{Target: "PROJECT.yml", RelativePath: strings.Repeat("p", 1024) + "/PROJECT.yml", Patch: patch}, {Target: "fleet.yml", RelativePath: "fleet.yml", Patch: patch}}, Refusals: []setupstore.SourceRefusal{}}
	data, err := json.Marshal(preview)
	if err != nil || len(data)+1 > SetupSourcePreviewLimit {
		t.Fatal("preview bound", len(data), err)
	}
	sourceCheckSchema(t, "SetupSourcePreviewResponse", data)
	for _, reason := range []string{"", "write-failed", "mode-failed", "sync-failed", "publish-failed", "durability-uncertain", "preview-drift", "earlier-file-failed"} {
		r := optional(reason)
		answer := setupstore.SourceApply{Results: []setupstore.SourceResult{{Target: "PROJECT.yml", Outcome: "applied", Reason: r, Visible: true}, {Target: "fleet.yml", Outcome: "refused", Reason: r}}, Refreshed: false}
		raw := sourceApplyJSON(answer)
		if len(raw)+1 > SetupSourceApplyLimit {
			t.Fatal("apply bound", len(raw))
		}
		expected, _ := json.Marshal(answer)
		if string(expected) != string(raw) {
			t.Fatal("result truth changed", string(expected), string(raw))
		}
		sourceCheckSchema(t, "SetupSourceApplyResponse", raw)
	}
	// Responses reject missing visible, true refreshed and unknown members.
	_, schemas := workSchemas(t)
	for _, raw := range []string{`{"results":[{"target":"PROJECT.yml","outcome":"applied","reason":null}],"refreshed":false}`, `{"results":[],"refreshed":true}`, `{"results":[],"refreshed":false,"extra":true}`} {
		var value any
		json.Unmarshal([]byte(raw), &value)
		if validateSchema(map[string]any{"$ref": "#/components/schemas/SetupSourceApplyResponse"}, value, schemas, "") == nil {
			t.Fatal("response schema accepted", raw)
		}
	}
}

func TestSourceCloseCancelsAndJoinsBeforeHeldAuthorityRelease(t *testing.T) {
	f := newSourceAPIApp(t, false)
	started, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	// Selection uses the same native seam, so block its actual revalidation.
	f.reader.hook = func(ctx context.Context) {
		once.Do(func() { close(started); <-ctx.Done(); close(canceled); <-release })
	}
	result := make(chan int, 1)
	go func() { w, _ := sourceAppDo(t, f.app, setupSourcePreviewPath, f.request, nil); result <- w.Code }()
	awaitCatalogue(t, started)
	closed := make(chan struct{})
	go func() { f.app.Close(); close(closed) }()
	awaitCatalogue(t, canceled)
	select {
	case <-closed:
		t.Fatal("Close released in-flight authority")
	default:
	}
	if _, proved := f.app.Work.SourceContext(); !proved {
		t.Fatal("Work released before source join")
	}
	// The setup gate rejects a new operation during Close without entering native.
	w, b := sourceAppDo(t, f.app, setupSourcePreviewPath, f.request, nil)
	if w.Code != 503 || b["error"] != "setup-unavailable" {
		t.Fatal(w.Code, b)
	}
	close(release)
	awaitCatalogue(t, closed)
	if code := <-result; code != 503 {
		t.Fatal(code)
	}
	if _, proved := f.app.Work.SourceContext(); proved {
		t.Fatal("Close retained reader")
	}
}

func TestSourceFixtureNeverUsesNativeDependencies(t *testing.T) {
	c := ApplicationConfig{StateDirectory: privateTemp(t), Fixture: "healthy", Assets: fstest.MapFS{"index.html": {Data: []byte("ok")}}, setupConfig: func(setupstore.Config) setupstore.Config {
		t.Fatal("fixture used setup native injection")
		return setupstore.Config{}
	}}
	a, err := NewApplication(c)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	// The fixture store's default source dependency is absent even with an
	// explicitly authored root/preview identifier. No filesystem action follows.
	request := setupstore.SourceRequest{RootID: "rt_AAAAAAAAAAAAAAAAAAAAAA", CandidateID: "cd_AAAAAAAAAAAAAAAAAAAAAA", Project: sourceFields()}
	w, b := sourceAppDo(t, a, setupSourcePreviewPath, request, nil)
	if w.Code != 422 || b["error"] != "root-unknown" {
		t.Fatal(w.Code, b)
	}
	w, b = sourceAppDo(t, a, setupSourceApplyPath, map[string]any{"previewId": "pv_AAAAAAAAAAAAAAAAAAAAAA"}, nil)
	if w.Code != 410 || b["error"] != "preview-expired" {
		t.Fatal(w.Code, b)
	}
}

// A lost response never causes an automatic retry. The source operation is
// completed once and the consumed confirmation stays consumed.
type sourceLostResponse struct {
	header http.Header
	writes int
}

func (w *sourceLostResponse) Header() http.Header       { return w.header }
func (w *sourceLostResponse) WriteHeader(int)           {}
func (w *sourceLostResponse) Write([]byte) (int, error) { w.writes++; return 0, io.ErrClosedPipe }
func TestSourceApplyLostResponseIsConsumed(t *testing.T) {
	f := newSourceAPIApp(t, false)
	id := f.preview(t)
	raw, err := os.ReadFile(f.app.TokenFile)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", f.app.URL+setupSourceApplyPath, strings.NewReader(mustJSON(map[string]any{"previewId": id})))
	r.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(raw)))
	r.Header.Set("Origin", f.app.URL)
	r.Header.Set("Content-Type", "application/json")
	lost := &sourceLostResponse{header: make(http.Header)}
	f.app.server.Handler.ServeHTTP(lost, r)
	if lost.writes != 1 {
		t.Fatal("retried lost response")
	}
	w, b := sourceAppDo(t, f.app, setupSourceApplyPath, map[string]any{"previewId": id}, nil)
	if w.Code != 410 || b["error"] != "preview-expired" {
		t.Fatal(w.Code, b)
	}
	for _, name := range []string{filepath.Join(f.physical, "example", "PROJECT.yml"), filepath.Join(f.physical, "fleet.yml")} {
		if _, err := os.Stat(name); err != nil {
			t.Fatal("lost response hid publication", err)
		}
	}
}

func TestSourceNestedRequestMatchesOpenAPIOwnerFields(t *testing.T) {
	_, schemas := workSchemas(t)
	body := mustJSON(setupstore.SourceRequest{RootID: "rt_AAAAAAAAAAAAAAAAAAAAAA", CandidateID: "cd_AAAAAAAAAAAAAAAAAAAAAA", Project: sourceFields(), Fleet: sourceFleetFields()})
	sourceCheckSchema(t, "SetupSourcePreviewRequest", []byte(body))
	var value map[string]any
	json.Unmarshal([]byte(body), &value)
	for _, name := range []string{"project", "fleet"} {
		got := schemas[map[string]string{"project": "SetupSourceProject", "fleet": "SetupSourceFleet"}[name]].(map[string]any)["required"].([]any)
		members := value[name].(map[string]any)
		if len(got) != len(members) {
			t.Fatal(name, got, members)
		}
		for _, key := range got {
			if _, ok := members[key.(string)]; !ok {
				t.Fatal(key)
			}
		}
	}
	decoded, ok := sourceRequest(func() map[string]json.RawMessage {
		var m map[string]json.RawMessage
		json.Unmarshal([]byte(body), &m)
		return m
	}())
	if !ok || !reflect.DeepEqual(decoded.Project, sourceFields()) || !reflect.DeepEqual(decoded.Fleet, sourceFleetFields()) {
		t.Fatal(decoded, ok)
	}
}

// Only the source reader receives faulting metadata handles. Selection, Work
// and provider setup keep their real native held proof, with no collector run.
type sourceMetadataReader struct{ f *sourceAPIApp }

func (r sourceMetadataReader) OpenRoot(ctx context.Context, name string) (platform.Directory, platform.Outcome) {
	if r.f.sourceOpen != nil {
		r.f.sourceOpen()
	}
	d, o := r.f.reader.OpenRoot(ctx, name)
	if o != platform.Found {
		return d, o
	}
	return &sourceMetadataDirectory{MetadataDirectory: d.(platform.MetadataDirectory), f: r.f, root: true}, o
}

type sourceMetadataDirectory struct {
	platform.MetadataDirectory
	f    *sourceAPIApp
	root bool
}

func (d *sourceMetadataDirectory) OpenChild(name string) (platform.Directory, platform.Outcome) {
	child, o := d.MetadataDirectory.OpenChild(name)
	if o != platform.Found {
		return child, o
	}
	return &sourceMetadataDirectory{MetadataDirectory: child.(platform.MetadataDirectory), f: d.f}, o
}
func (d *sourceMetadataDirectory) CreateExclusive(name string) (*os.File, platform.Outcome) {
	if d.root && d.f.fault == "fleet-create" {
		return nil, platform.Failed
	}
	return d.MetadataDirectory.CreateExclusive(name)
}
func (d *sourceMetadataDirectory) Sync() platform.Outcome {
	if !d.root && d.f.fault == "project-sync" || d.root && d.f.fault == "fleet-sync" {
		return platform.Failed
	}
	return d.MetadataDirectory.Sync()
}

func TestSourceHTTPPreservesPartialAndUncertainPublication(t *testing.T) {
	for _, kind := range []string{"fleet-create", "project-sync", "fleet-sync"} {
		t.Run(kind, func(t *testing.T) {
			f := newSourceAPIApp(t, false)
			id := f.preview(t)
			f.fault = kind
			w, _ := sourceAppDo(t, f.app, setupSourceApplyPath, map[string]any{"previewId": id}, nil)
			if w.Code != 200 {
				t.Fatal("concealed per-file result", w.Code, w.Body.String())
			}
			sourceCheckSchema(t, "SetupSourceApplyResponse", w.Body.Bytes())
			var answer setupstore.SourceApply
			json.Unmarshal(w.Body.Bytes(), &answer)
			if answer.Refreshed || len(answer.Results) != 2 || !answer.Results[0].Visible {
				t.Fatal(answer)
			}
			want := []setupstore.SourceResult{{Target: "PROJECT.yml", Outcome: "applied", Visible: true}, {Target: "fleet.yml", Outcome: "failed", Reason: optional("write-failed")}}
			switch kind {
			case "project-sync":
				want[0].Outcome = "failed"
				want[0].Reason = optional("durability-uncertain")
				want[1].Outcome = "refused"
				want[1].Reason = optional("earlier-file-failed")
			case "fleet-sync":
				want[1].Reason = optional("durability-uncertain")
				want[1].Visible = true
			}
			if !reflect.DeepEqual(answer.Results, want) {
				t.Fatal(answer.Results, want)
			}
			if _, err := os.Stat(filepath.Join(f.physical, "example", "PROJECT.yml")); err != nil {
				t.Fatal(err)
			}
			_, err := os.Stat(filepath.Join(f.physical, "fleet.yml"))
			if kind == "fleet-sync" {
				if err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatal("unexpected fleet publication", err)
			}
			w, b := sourceAppDo(t, f.app, setupSourceApplyPath, map[string]any{"previewId": id}, nil)
			if w.Code != 410 || b["error"] != "preview-expired" {
				t.Fatal(w.Code, b)
			}
		})
	}
}

func TestSourceHTTPResponseBoundsOverrideGenericCapAndCapacity(t *testing.T) {
	f := newSourceAPIApp(t, false)
	h := f.app.server.Handler.(*Handler)
	h.config.MaxResponseBytes = 1
	// Real owner-valid old/new source bytes produce a response larger than a
	// generic API cap. It remains a bounded successful source confirmation.
	old := sourceFields()
	old.Name = strings.Repeat("old ", 7000)
	raw := []byte("schema: cag-project/2\nname: " + old.Name + "\nkind: personal\norg: jr\nhosting: local\nphase: build\ncadence: weekly\nimportance: normal\nentry: README.md\n")
	if err := os.WriteFile(filepath.Join(f.physical, "example", "PROJECT.yml"), raw, 0644); err != nil {
		t.Fatal(err)
	}
	f.request.Project.Name = strings.Repeat("new ", 7000)
	w, b := sourceAppDo(t, f.app, setupSourcePreviewPath, f.request, nil)
	if w.Code != 200 || w.Body.Len() < 40000 || w.Body.Len() > SetupSourcePreviewLimit {
		t.Fatal(w.Code, w.Body.Len(), b)
	}
	sourceCheckSchema(t, "SetupSourcePreviewResponse", w.Body.Bytes())
	id := b["previewId"].(string)
	w, _ = sourceAppDo(t, f.app, setupSourceApplyPath, map[string]any{"previewId": id}, nil)
	if w.Code != 200 || w.Body.Len() > SetupSourceApplyLimit {
		t.Fatal(w.Code, w.Body.String())
	}
	sourceCheckSchema(t, "SetupSourceApplyResponse", w.Body.Bytes())
	for i := 0; i < setupstore.MaxSourcePreviews; i++ {
		f.preview(t)
	}
	w, b = sourceAppDo(t, f.app, setupSourcePreviewPath, f.request, nil)
	if w.Code != 503 || b["error"] != "preview-capacity" {
		t.Fatal(w.Code, b)
	}
	sourceCheckDeclaredError(t, setupSourcePreviewPath, w)
}

func TestSourcePreviewDriftDuringReproofIsDeclared(t *testing.T) {
	f := newSourceAPIApp(t, false)
	revision := f.app.Setup.Store.View().Revision
	opens := 0
	f.sourceOpen = func() {
		opens++
		if opens == 2 {
			// Only planner source reads enter this seam. Its first open captured
			// the entry; its second reopens lineage after planning. Change size
			// as well as bytes so the native evidence differs deterministically.
			if err := os.WriteFile(filepath.Join(f.physical, "example", "README.md"), []byte("entry changed after preview capture"), 0644); err != nil {
				t.Fatal(err)
			}
		}
	}
	w, answer := sourceAppDo(t, f.app, setupSourcePreviewPath, f.request, nil)
	if opens < 2 || w.Code != http.StatusConflict || len(answer) != 1 || answer["error"] != "preview-drift" {
		t.Fatal("preview did not refuse changed captured evidence", opens, w.Code, w.Body.String())
	}
	if f.app.Setup.Store.View().Revision != revision {
		t.Fatal("refused preview changed private revision")
	}
	for _, name := range []string{filepath.Join(f.physical, "example", "PROJECT.yml"), filepath.Join(f.physical, "fleet.yml")} {
		if _, err := os.Stat(name); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("refused preview published source", err)
		}
	}
	sourceCheckDeclaredError(t, setupSourcePreviewPath, w)
}

func TestSourceOpenAPIExamplesAreStrictAndComplete(t *testing.T) {
	paths, schemas := workSchemas(t)
	check := func(media map[string]any) {
		t.Helper()
		for name, example := range media["examples"].(map[string]any) {
			if err := validateSchema(media["schema"].(map[string]any), example.(map[string]any)["value"], schemas, name); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, route := range []string{setupSourcePreviewPath, setupSourceApplyPath} {
		post := paths[route].(map[string]any)["post"].(map[string]any)
		request := post["requestBody"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)
		check(request)
		for _, example := range request["examples"].(map[string]any) {
			raw := []byte(mustJSON(example.(map[string]any)["value"]))
			var members map[string]json.RawMessage
			json.Unmarshal(raw, &members)
			if route == setupSourcePreviewPath {
				if _, ok := sourceRequest(members); !ok {
					t.Fatal("OpenAPI preview request rejected by codec")
				}
			} else {
				if _, ok := requestID(members["previewId"], setupstore.PrefixPreview); !ok {
					t.Fatal("OpenAPI apply request rejected by codec")
				}
			}
		}
		response := post["responses"].(map[string]any)["200"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)
		check(response)
	}
}
