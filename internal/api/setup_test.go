package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/setupstore"
	"github.com/jochenrieger/aid/internal/state"
	"github.com/jochenrieger/aid/internal/workorg"
)

// Everything below is synthetic: an injected platform proves authored
// directory identities, catalogue rows are injected and the documents live in
// memory. No test reads a real home, catalogue or state directory.

var setupBirth = time.Date(2025, 3, 1, 10, 0, 0, 0, time.UTC)

const (
	setupRootPath      = "/Users/example/dev"
	setupCataloguePath = "/Users/example/Library/catalogue"
)

type setupPlatform struct {
	mu       sync.Mutex
	proofs   map[string]setupstore.Proof
	children map[string][]setupstore.Child
}

func (p *setupPlatform) UID() uint32           { return 501 }
func (p *setupPlatform) Home() (string, error) { return "/Users/example", nil }
func (p *setupPlatform) Inspect(path string) (setupstore.Proof, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	proof, ok := p.proofs[path]
	if !ok {
		return setupstore.Proof{}, setupstore.ErrMissing
	}
	return proof, nil
}
func (p *setupPlatform) List(path string, expect setupstore.Evidence, limit int) ([]setupstore.Child, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if proof, ok := p.proofs[path]; !ok || proof.Evidence() != expect {
		return nil, false, setupstore.ErrChanged
	}
	return p.children[path], false, nil
}
func (p *setupPlatform) InspectMarkers(path string) (setupstore.Proof, bool, bool, error) {
	proof, err := p.Inspect(path)
	return proof, false, false, err
}

func (p *setupPlatform) add(path string, inode uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.proofs[path] = setupstore.Proof{Device: 1, Inode: inode, Birth: setupBirth, UID: 501, Perm: 0o755, Local: true}
}

// setupFile is setup.json or work-organization.json in memory, with a fault.
type setupFile struct {
	data   []byte
	exists bool
	fail   error
}

func (f *setupFile) Load() ([]byte, bool, error) { return f.data, f.exists, nil }
func (f *setupFile) Replace(content []byte) error {
	if f.fail == nil || errors.Is(f.fail, state.ErrNamesUncertain) {
		f.data, f.exists = append([]byte{}, content...), true
	}
	return f.fail
}

type setupHarness struct {
	handler  *Handler
	platform *setupPlatform
	setup    *setupFile
	org      *setupFile
}

func newSetupHarness(t *testing.T) *setupHarness {
	t.Helper()
	s := &setupHarness{platform: &setupPlatform{proofs: map[string]setupstore.Proof{}, children: map[string][]setupstore.Child{}}, setup: &setupFile{}, org: &setupFile{}}
	s.platform.add(setupRootPath, 100)
	s.platform.add(setupCataloguePath, 900)
	for i, name := range []string{"site-a", "site-b"} {
		path := setupRootPath + "/" + name
		s.platform.add(path, uint64(201+i))
		s.platform.children[setupRootPath] = append(s.platform.children[setupRootPath], setupstore.Child{Name: name, Kind: setupstore.ChildDirectory, UID: 501, Device: 1, Inode: uint64(201 + i), Birth: setupBirth})
	}
	project := "site"
	rows := []setupstore.Record{{Key: "project:site@site-a", ProjectID: &project, Path: setupRootPath + "/site-a", Collection: "customers"}, {Key: "project:site@site-b", ProjectID: &project, Path: setupRootPath + "/site-b", Collection: "personal"}}
	config := setupstore.Config{HostID: "synthetic-host", Platform: s.platform, Policy: setupstore.Policy{StateDirectory: "/Users/example/Library/Application Support/ai-dashboard"},
		Running: setupstore.Running{Mode: setupstore.ModeExternal, CatalogueDirectory: setupCataloguePath},
		Records: func() setupstore.Records { return setupstore.Records{Available: true, Version: "1", Rows: rows} }}
	s.handler, _ = newHandler(t)
	s.handler.config.Setup = &Setup{Store: setupstore.Open(s.setup, config), Organization: workorg.Open(s.org, "synthetic-host")}
	return s
}

// do sends one request as the page does: bearer token, and for a POST the
// same origin and a JSON content type. It decodes the body generically.
func setupDo(handler http.Handler, method, path, body string, change func(*http.Request)) (*httptest.ResponseRecorder, map[string]any) {
	r := httptest.NewRequest(method, prefsOrigin+path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+syntheticToken)
	if method == http.MethodPost {
		r.Header.Set("Origin", prefsOrigin)
		r.Header.Set("Content-Type", "application/json")
	}
	if change != nil {
		change(r)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	var decoded map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &decoded)
	return w, decoded
}

func (s *setupHarness) post(t *testing.T, path string, members map[string]any) (int, map[string]any) {
	t.Helper()
	body, _ := json.Marshal(members)
	w, decoded := setupDo(s.handler, "POST", path, string(body), nil)
	return w.Code, decoded
}

func (s *setupHarness) ok(t *testing.T, path string, members map[string]any) map[string]any {
	t.Helper()
	code, body := s.post(t, path, members)
	if code != http.StatusOK {
		t.Fatal(path, code, body)
	}
	return body
}

func revisionOf(body map[string]any) float64 { return body["revision"].(float64) }

// connect registers the root, stages the running catalogue and simulates
// startup confirmation. It returns the root ID and the revision.
func (s *setupHarness) connect(t *testing.T) (string, float64) {
	t.Helper()
	body := s.ok(t, setupRootRegisterPath, map[string]any{"ifRevision": 0, "path": "~/dev", "confirmCanonicalPath": setupRootPath, "replaceRootId": nil})
	rootID := body["setup"].(map[string]any)["workspace"].(map[string]any)["root"].(map[string]any)["rootId"].(string)
	body = s.ok(t, setupProviderStagePath, map[string]any{"ifRevision": revisionOf(body), "mode": "external", "catalogueDirectory": setupCataloguePath})
	setup := body["setup"].(map[string]any)
	if setup["appliedProvider"] != nil || setup["provider"].(map[string]any)["state"] != "apply-pending" {
		t.Fatal("the staging route confirmed the running catalogue", body)
	}
	if err := s.handler.config.Setup.Store.ConfirmApplied(); err != nil {
		t.Fatal(err)
	}
	_, body = setupDo(s.handler, "GET", setupPath, "", nil)
	if body["setup"].(map[string]any)["provider"].(map[string]any)["state"] != "in-sync" {
		t.Fatal("the running catalogue was not confirmed", body)
	}
	return rootID, revisionOf(body)
}

func (s *setupHarness) register(t *testing.T) ([]string, float64) {
	t.Helper()
	rootID, revision := s.connect(t)
	listing := s.ok(t, setupDirectoryListPath, map[string]any{"rootId": rootID, "parent": nil, "cursor": nil})
	ids := []any{}
	for _, entry := range listing["entries"].([]any) {
		ids = append(ids, entry.(map[string]any)["candidateId"])
	}
	body := s.ok(t, setupCheckoutsRegisterPath, map[string]any{"ifRevision": revision, "rootId": rootID, "candidateIds": ids})
	out := []string{}
	for _, id := range body["registered"].([]any) {
		out = append(out, id.(string))
	}
	return out, revisionOf(body)
}

func TestSetupRoutesNeedExactHostOriginBearerMethodAndStrictBodies(t *testing.T) {
	s := newSetupHarness(t)
	noToken := prefsHeader("Authorization", "")
	valid := `{"ifRevision":0,"title":"Studio"}`
	for _, test := range []struct {
		name, method, path, body string
		change                   func(*http.Request)
		code                     int
		reason, allow            string
	}{
		{"read without a token", "GET", setupPath, "", noToken, 401, "unauthorized", ""},
		{"read, foreign origin", "GET", workOrganizationPath, "", prefsHeader("Origin", "https://fixture.invalid"), 403, "unexpected-origin", ""},
		{"POST to the read", "POST", setupPath, valid, nil, 405, "method-not-allowed", "GET"},
		{"POST to the organization read", "POST", workOrganizationPath, valid, nil, 405, "method-not-allowed", "GET"},
		{"GET on a write", "GET", setupWorkspaceSavePath, "", nil, 405, "method-not-allowed", "POST"},
		{"GET on a write without a token", "GET", setupWorkspaceSavePath, "", noToken, 401, "unauthorized", ""},
		{"PUT on a write", "PUT", workOrganizationSavePath, valid, nil, 405, "method-not-allowed", "POST"},
		{"write without origin", "POST", setupWorkspaceSavePath, valid, prefsHeader("Origin", ""), 403, "origin-required", ""},
		{"write, foreign origin", "POST", setupWorkspaceSavePath, valid, prefsHeader("Origin", "https://fixture.invalid"), 403, "unexpected-origin", ""},
		{"write without a token", "POST", setupWorkspaceSavePath, valid, noToken, 401, "unauthorized", ""},
		{"write with a query", "POST", setupWorkspaceSavePath + "?x=1", valid, nil, 400, "bad-request", ""},
		{"write as text", "POST", setupWorkspaceSavePath, valid, prefsHeader("Content-Type", "text/plain"), 415, "unsupported-media-type", ""},
		{"repeated member", "POST", setupWorkspaceSavePath, `{"ifRevision":0,"title":"A","title":"B"}`, nil, 400, "bad-request", ""},
		{"unknown member", "POST", setupWorkspaceSavePath, `{"ifRevision":0,"title":"A","x":1}`, nil, 400, "bad-request", ""},
		{"missing member", "POST", setupWorkspaceSavePath, `{"ifRevision":0}`, nil, 400, "bad-request", ""},
		{"string revision", "POST", setupWorkspaceSavePath, `{"ifRevision":"0","title":null}`, nil, 400, "bad-request", ""},
		{"malformed root ID", "POST", setupDirectoryListPath, `{"rootId":"rt_x","parent":null,"cursor":null}`, nil, 400, "bad-request", ""},
		{"repeated candidate", "POST", setupCheckoutsRegisterPath, `{"ifRevision":0,"rootId":"rt_AAAAAAAAAAAAAAAAAAAAAA","candidateIds":["cd_AAAAAAAAAAAAAAAAAAAAAA","cd_AAAAAAAAAAAAAAAAAAAAAA"]}`, nil, 400, "bad-request", ""},
		{"no candidate", "POST", setupCheckoutsRegisterPath, `{"ifRevision":0,"rootId":"rt_AAAAAAAAAAAAAAAAAAAAAA","candidateIds":[]}`, nil, 400, "bad-request", ""},
		{"repeated nested organization member", "POST", workOrganizationSavePath, `{"ifRevision":0,"organization":{"namespaces":[],"namespaces":[],"assignments":[],"legacyMigration":"not-applicable"}}`, nil, 400, "bad-request", ""},
		{"small route over its limit", "POST", setupWorkspaceSavePath, `{"ifRevision":0,"title":"` + strings.Repeat("x", SetupBodyLimit) + `"}`, nil, 413, "body-limit", ""},
		{"register over its limit", "POST", setupCheckoutsRegisterPath, `{"x":"` + strings.Repeat("x", SetupRegisterBodyLimit) + `"}`, nil, 413, "body-limit", ""},
		{"organization over its limit", "POST", workOrganizationSavePath, `{"x":"` + strings.Repeat("x", WorkOrganizationBodyLimit) + `"}`, nil, 413, "body-limit", ""},
		{"survey without a token", "POST", setupRootSurveyPath, `{"path":"/Users/example/dev"}`, noToken, 401, "unauthorized", ""},
		{"survey without origin", "POST", setupRootSurveyPath, `{"path":"/Users/example/dev"}`, prefsHeader("Origin", ""), 403, "origin-required", ""},
		{"survey, foreign origin", "POST", setupRootSurveyPath, `{"path":"/Users/example/dev"}`, prefsHeader("Origin", "https://fixture.invalid"), 403, "unexpected-origin", ""},
		{"survey requires POST", "GET", setupRootSurveyPath, "", nil, 405, "method-not-allowed", "POST"},
		{"survey with an unknown member", "POST", setupRootSurveyPath, `{"path":"/Users/example/dev","x":1}`, nil, 400, "bad-request", ""},
		{"survey without a path", "POST", setupRootSurveyPath, `{}`, nil, 400, "bad-request", ""},
		{"survey over its limit", "POST", setupRootSurveyPath, `{"path":"` + strings.Repeat("x", SetupBodyLimit) + `"}`, nil, 413, "body-limit", ""},
		{"survey as text", "POST", setupRootSurveyPath, `{"path":"/Users/example/dev"}`, prefsHeader("Content-Type", "text/plain"), 415, "unsupported-media-type", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			w, body := setupDo(s.handler, test.method, test.path, test.body, test.change)
			if w.Code != test.code || body["error"] != test.reason || w.Header().Get("Allow") != test.allow {
				t.Fatal(w.Code, w.Body.String(), w.Header().Get("Allow"))
			}
			if w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), syntheticToken) {
				t.Fatal("a refusal changed the security headers or leaked the token")
			}
		})
	}
	// A register body between the small limit and its own is read.
	ids := []string{}
	for range 100 {
		id, _ := setupstore.NewID(setupstore.PrefixCandidate)
		ids = append(ids, id)
	}
	code, body := s.post(t, setupCheckoutsRegisterPath, map[string]any{"ifRevision": 0, "rootId": "rt_AAAAAAAAAAAAAAAAAAAAAA", "candidateIds": ids})
	if code != 422 || body["error"] != "root-unknown" {
		t.Fatal("a register body above the small limit was not read", code, body)
	}
	if s.setup.exists || s.org.exists {
		t.Fatal("a refused request wrote a document")
	}
}

func TestSetupFlowRegistersCheckoutsAndOrganizationNamesThem(t *testing.T) {
	s := newSetupHarness(t)
	// Validation writes nothing and answers refusals with their reason.
	body := s.ok(t, setupRootValidatePath, map[string]any{"path": "~/dev"})
	if body["verdict"] != "ok" || body["canonicalPath"] != setupRootPath || body["reason"] != nil {
		t.Fatal(body)
	}
	body = s.ok(t, setupRootValidatePath, map[string]any{"path": "~"})
	if body["verdict"] != "refused" || body["reason"] != "forbidden-location" || body["canonicalPath"] != "/Users/example" {
		t.Fatal(body)
	}
	if body = s.ok(t, setupRootValidatePath, map[string]any{"path": "dev"}); body["canonicalPath"] != nil || body["reason"] != "path-invalid" {
		t.Fatal(body)
	}
	if code, body := s.post(t, setupRootRegisterPath, map[string]any{"ifRevision": 0, "path": "~/missing", "confirmCanonicalPath": "/Users/example/missing", "replaceRootId": nil}); code != 422 || body["error"] != "root-refused" || body["reason"] != "missing" {
		t.Fatal(code, body)
	}
	if s.setup.exists {
		t.Fatal("validation or a refusal wrote setup.json")
	}
	bindings, revision := s.register(t)
	if len(bindings) != 2 {
		t.Fatal("two checkouts of one project did not get two bindings", bindings)
	}
	read := func() map[string]any {
		w, body := setupDo(s.handler, "GET", setupPath, "", nil)
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
		return body
	}
	current := read()
	if strings.Contains(mustJSON(current), "evidence") || strings.Contains(mustJSON(current), "inode") {
		t.Fatal("raw evidence was returned")
	}
	for _, b := range current["setup"].(map[string]any)["bindings"].([]any) {
		if b.(map[string]any)["state"] != "resolved" {
			t.Fatal("a fresh binding is not resolved", b)
		}
	}
	// The organization names the bindings, never their paths.
	w, org := setupDo(s.handler, "GET", workOrganizationPath, "", nil)
	if w.Code != 200 || strings.Contains(w.Body.String(), setupRootPath) || len(org["bindings"].([]any)) != 2 || org["organization"].(map[string]any)["legacyMigration"] != "available" {
		t.Fatal("the organization read leaked a path or lost bindings", w.Body.String())
	}
	created := s.ok(t, workOrganizationCreatePath, map[string]any{"ifRevision": 0, "label": "Work", "afterId": nil})
	namespace := created["created"].(string)
	saved := s.ok(t, workOrganizationSavePath, map[string]any{"ifRevision": 1, "organization": map[string]any{
		"namespaces":      []any{map[string]any{"id": namespace, "label": "Work"}},
		"assignments":     []any{map[string]any{"bindingId": bindings[0], "namespaceId": namespace, "displayName": "Site A"}, map[string]any{"bindingId": bindings[1], "namespaceId": nil, "displayName": "Site A"}},
		"legacyMigration": "available"}})
	if revisionOf(saved) != 2 {
		t.Fatal(saved)
	}
	// An unknown binding or a stale revision is refused whole.
	if code, body := s.post(t, workOrganizationSavePath, map[string]any{"ifRevision": 2, "organization": map[string]any{"namespaces": []any{}, "assignments": []any{map[string]any{"bindingId": "bd_AAAAAAAAAAAAAAAAAAAAAA", "namespaceId": nil, "displayName": "x"}}, "legacyMigration": "available"}}); code != 422 || body["error"] != "binding-unknown" {
		t.Fatal(code, body)
	}
	if code, body := s.post(t, workOrganizationCreatePath, map[string]any{"ifRevision": 1, "label": "Late", "afterId": nil}); code != 409 || body["error"] != "revision-conflict" {
		t.Fatal(code, body)
	}
	// A retired binding keeps its personal choices; forget is refused while
	// an organization entry names it.
	retired := s.ok(t, setupRetirePath, map[string]any{"ifRevision": revision, "bindingId": bindings[0]})
	if code, body := s.post(t, setupForgetPath, map[string]any{"ifRevision": revisionOf(retired), "bindingId": bindings[0]}); code != 422 || body["error"] != "binding-referenced" {
		t.Fatal(code, body)
	}
	if code, body := s.post(t, setupRetirePath, map[string]any{"ifRevision": revision, "bindingId": bindings[1]}); code != 409 || body["error"] != "revision-conflict" {
		t.Fatal("a stale retirement was taken", code, body)
	}
	// Two writes on one revision: one 200, one 409.
	first, _ := s.post(t, setupWorkspaceSavePath, map[string]any{"ifRevision": revisionOf(retired), "title": "Studio"})
	second, _ := s.post(t, setupWorkspaceSavePath, map[string]any{"ifRevision": revisionOf(retired), "title": "Other"})
	if first != 200 || second != 409 {
		t.Fatal(first, second)
	}
}

func TestSetupUnavailableAndUncertainWrites(t *testing.T) {
	// No setup at all: the reads answer as disabled stores and writes refuse.
	h, _ := newHandler(t)
	w, body := setupDo(h, "GET", setupPath, "", nil)
	if w.Code != 200 || body["available"] != false || body["reason"] != "disabled" || body["setup"] != nil {
		t.Fatal(w.Body.String())
	}
	w, body = setupDo(h, "GET", workOrganizationPath, "", nil)
	if w.Code != 200 || body["reason"] != "disabled" || body["organization"] != nil {
		t.Fatal(w.Body.String())
	}
	if w, body = setupDo(h, "POST", setupWorkspaceSavePath, `{"ifRevision":0,"title":null}`, nil); w.Code != 503 || body["error"] != "setup-unavailable" {
		t.Fatal(w.Body.String())
	}
	if w, body = setupDo(h, "POST", workOrganizationCreatePath, `{"ifRevision":0,"label":"Work","afterId":null}`, nil); w.Code != 503 || body["error"] != "work-organization-unavailable" {
		t.Fatal(w.Body.String())
	}
	// A malformed setup.json stays untouched and the existing catalogue keeps
	// serving; the organization still reads.
	s := newSetupHarness(t)
	s.setup.data, s.setup.exists = []byte(`{"version":1,"hostId":"synthetic-host","revision":1,"setup":{}}`), true
	s.handler.config.Setup.Store = setupstore.Open(s.setup, setupstore.Config{HostID: "synthetic-host"})
	w, body = setupDo(s.handler, "GET", setupPath, "", nil)
	if body["available"] != false || body["reason"] != "malformed" {
		t.Fatal(w.Body.String())
	}
	if code, body := s.post(t, setupWorkspaceSavePath, map[string]any{"ifRevision": 0, "title": nil}); code != 503 || body["error"] != "setup-unavailable" || string(s.setup.data) != `{"version":1,"hostId":"synthetic-host","revision":1,"setup":{}}` {
		t.Fatal(code, body)
	}
	if w, _ = setupDo(s.handler, "GET", workPath, "", nil); w.Code != 200 {
		t.Fatal("Work stopped serving with an unusable setup store")
	}
	// An uncertain write answers 503 and freezes further writes.
	u := newSetupHarness(t)
	u.setup.fail = state.ErrNamesUncertain
	if code, body := u.post(t, setupWorkspaceSavePath, map[string]any{"ifRevision": 0, "title": "Studio"}); code != 503 || body["error"] != "setup-write-uncertain" {
		t.Fatal(code, body)
	}
	w, body = setupDo(u.handler, "GET", setupPath, "", nil)
	if body["reason"] != "durability-uncertain" || revisionOf(body) != 1 {
		t.Fatal(w.Body.String())
	}
	u.setup.fail = nil
	if code, body := u.post(t, setupWorkspaceSavePath, map[string]any{"ifRevision": 1, "title": nil}); code != 503 || body["error"] != "setup-unavailable" {
		t.Fatal(code, body)
	}
	// A failure before the rename changes nothing.
	f := newSetupHarness(t)
	f.org.fail = errors.New("before the rename")
	if code, body := f.post(t, workOrganizationCreatePath, map[string]any{"ifRevision": 0, "label": "Work", "afterId": nil}); code != 503 || body["error"] != "work-organization-write-failed" {
		t.Fatal(code, body)
	}
	if _, body := setupDo(f.handler, "GET", workOrganizationPath, "", nil); revisionOf(body) != 0 {
		t.Fatal("a failed write changed the organization")
	}
}

func mustJSON(value any) string {
	data, _ := json.Marshal(value)
	return string(data)
}

func TestSetupAnswersFollowTheOpenAPIContract(t *testing.T) {
	data, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if json.Unmarshal(data, &doc) != nil {
		t.Fatal("invalid OpenAPI")
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	paths := doc["paths"].(map[string]any)
	// Every route is documented with the method it takes.
	routes := []string{setupPath, workOrganizationPath}
	for path := range setupRoutes {
		routes = append(routes, path)
	}
	for _, path := range routes {
		method := "post"
		if path == setupPath || path == workOrganizationPath {
			method = "get"
		}
		if _, ok := paths[path].(map[string]any)[method]; !ok {
			t.Error("undocumented route", path)
		}
	}
	enum := func(name string) []string {
		out := []string{}
		for _, value := range schemas[name].(map[string]any)["enum"].([]any) {
			out = append(out, value.(string))
		}
		return out
	}
	reasons := []string{}
	for _, reason := range names.Reasons {
		reasons = append(reasons, string(reason))
	}
	for name, want := range map[string][]string{"SetupErrorCode": setupErrorCodes, "WorkOrganizationErrorCode": workOrganizationErrorCodes, "SetupReason": reasons,
		"RootRefusal": setupstore.RootRefusals, "CatalogueRefusal": setupstore.CatalogueRefusals, "CandidateReason": setupstore.CandidateReasons} {
		if got := enum(name); !reflect.DeepEqual(got, want) {
			t.Error(name, got, want)
		}
	}
	check := func(schema string, body []byte) {
		t.Helper()
		var value any
		if json.Unmarshal(body, &value) != nil {
			t.Fatal("not JSON", string(body))
		}
		if err := validateSchema(map[string]any{"$ref": "#/components/schemas/" + schema}, value, schemas, schema); err != nil {
			t.Fatal(err, string(body))
		}
	}
	s := newSetupHarness(t)
	raw := func(method, path string, members map[string]any) []byte {
		body, _ := json.Marshal(members)
		w, _ := setupDo(s.handler, method, path, string(body), nil)
		if w.Code != 200 {
			t.Fatal(path, w.Code, w.Body.String())
		}
		return w.Body.Bytes()
	}
	get := func(path string) []byte {
		w, _ := setupDo(s.handler, "GET", path, "", nil)
		return w.Body.Bytes()
	}
	check("SetupResponse", get(setupPath))
	check("WorkOrganizationResponse", get(workOrganizationPath))
	check("RootVerdict", raw("POST", setupRootValidatePath, map[string]any{"path": "~/dev"}))
	check("RootVerdict", raw("POST", setupRootValidatePath, map[string]any{"path": "dev"}))
	check("SetupRootSurvey", raw("POST", setupRootSurveyPath, map[string]any{"path": setupRootPath}))
	registered := raw("POST", setupRootRegisterPath, map[string]any{"ifRevision": 0, "path": setupRootPath, "confirmCanonicalPath": setupRootPath, "replaceRootId": nil})
	check("SetupResponse", registered)
	var envelope struct {
		Revision float64
		Setup    struct {
			Workspace struct{ Root struct{ RootID string } }
		}
	}
	json.Unmarshal(registered, &envelope)
	rootID := envelope.Setup.Workspace.Root.RootID
	staged := raw("POST", setupProviderStagePath, map[string]any{"ifRevision": 1, "mode": "external", "catalogueDirectory": setupCataloguePath})
	check("SetupResponse", staged)
	if err := s.handler.config.Setup.Store.ConfirmApplied(); err != nil {
		t.Fatal(err)
	}
	listing := raw("POST", setupDirectoryListPath, map[string]any{"rootId": rootID, "parent": nil, "cursor": nil})
	check("DirectoryListing", listing)
	check("DirectoryEntry", raw("POST", setupDirectoryResolvePath, map[string]any{"rootId": rootID, "relativePath": "site-a"}))
	var page struct {
		Entries []struct{ CandidateID string }
	}
	json.Unmarshal(listing, &page)
	result := raw("POST", setupCheckoutsRegisterPath, map[string]any{"ifRevision": 3, "rootId": rootID, "candidateIds": []string{page.Entries[0].CandidateID, "cd_AAAAAAAAAAAAAAAAAAAAAA"}})
	check("SetupRegistrationResponse", result)
	check("SetupRegistrationResponse", raw("POST", setupRecordsRegisterPath, map[string]any{"ifRevision": 4, "rootId": rootID, "recordKeys": []string{"project:site@site-b", "project:absent"}}))
	var bound struct {
		Setup struct{ Bindings []struct{ BindingID string } }
	}
	json.Unmarshal(get(setupPath), &bound)
	check("SetupReassociationResponse", raw("POST", setupReassociatePath, map[string]any{"ifRevision": 5, "bindingId": bound.Setup.Bindings[0].BindingID, "rootId": rootID, "candidateId": page.Entries[0].CandidateID}))
	check("SetupResponse", raw("POST", setupWorkspaceSavePath, map[string]any{"ifRevision": 6, "title": "Studio"}))
	created := raw("POST", workOrganizationCreatePath, map[string]any{"ifRevision": 0, "label": "Work", "afterId": nil})
	check("WorkOrganizationCreated", created)
	migrated := raw("POST", workOrganizationMigratePath, map[string]any{"ifRevision": 1, "namespaces": []any{map[string]any{"collection": "customers", "label": "CAG Customer"}}, "bindingIds": []string{bound.Setup.Bindings[0].BindingID, bound.Setup.Bindings[1].BindingID}})
	check("WorkOrganizationMigrated", migrated)
	check("WorkOrganizationResponse", get(workOrganizationPath))
	check("SetupResponse", get(setupPath))
	// Refusals use the documented error shapes and codes.
	for _, test := range []struct {
		path    string
		members map[string]any
		schema  string
	}{
		{setupRootRegisterPath, map[string]any{"ifRevision": 7, "path": "/", "confirmCanonicalPath": "/", "replaceRootId": rootID}, "SetupError"},
		{workOrganizationCreatePath, map[string]any{"ifRevision": 2, "label": "work", "afterId": nil}, "Error"},
	} {
		body, _ := json.Marshal(test.members)
		w, decoded := setupDo(s.handler, "POST", test.path, string(body), nil)
		check(test.schema, w.Body.Bytes())
		if code := decoded["error"].(string); !slices.Contains(setupErrorCodes, code) && !slices.Contains(workOrganizationErrorCodes, code) {
			t.Error("undocumented code", code)
		}
	}
	// The unavailable and disabled envelopes validate as well.
	h, _ := newHandler(t)
	w, _ := setupDo(h, "GET", setupPath, "", nil)
	check("SetupResponse", w.Body.Bytes())
	w, _ = setupDo(h, "GET", workOrganizationPath, "", nil)
	check("WorkOrganizationResponse", w.Body.Bytes())
}

func TestApplicationFixtureKeepsSetupInMemory(t *testing.T) {
	dir := privateTemp(t)
	app, err := NewApplication(ApplicationConfig{StateDirectory: dir, Fixture: "healthy", Assets: fstest.MapFS{"index.html": {Data: []byte("public")}}})
	if err != nil {
		t.Fatal(err)
	}
	if app.Setup == nil || app.Setup.Store.View().Persistent || app.Setup.Organization.View().Persistent {
		t.Fatal("fixture setup is not memory-only")
	}
	if _, _, err := app.Setup.Organization.Create("Work", nil, 0, workorg.Bindings{Initial: workorg.MigrationNotApplicable}); err != nil {
		t.Fatal(err)
	}
	// Fixture mode proves no directory of the host.
	if _, refusal := app.Setup.Store.ValidateRoot("/Users"); refusal == "" {
		t.Fatal("fixture mode validated a host directory")
	}
	app.Close()
	for _, name := range []string{state.SetupName, state.WorkOrganizationName} {
		if _, err := os.Lstat(dir + "/" + name); !os.IsNotExist(err) {
			t.Fatal("fixture mode wrote", name)
		}
	}
}

func TestMainFolderSelectionAPI(t *testing.T) {
	s := newSetupHarness(t)
	ids, revision := s.register(t)
	body := s.ok(t, setupMainPath, map[string]any{"ifRevision": revision, "bindingId": ids[1]})
	bs := body["setup"].(map[string]any)["bindings"].([]any)
	if bs[0].(map[string]any)["main"] != false || bs[1].(map[string]any)["main"] != true {
		t.Fatal("wrong main selection", body)
	}
	if code, _ := s.post(t, setupMainPath, map[string]any{"ifRevision": revision, "bindingId": ids[0]}); code != 409 {
		t.Fatal("stale main selection", code)
	}
	s.platform.add(setupRootPath+"/site-b", 999)
	if code, _ := s.post(t, setupMainPath, map[string]any{"ifRevision": revisionOf(body), "bindingId": ids[1]}); code != 422 {
		t.Fatal("replaced folder accepted", code)
	}
	_, body = setupDo(s.handler, "GET", setupPath, "", nil)
	bs = body["setup"].(map[string]any)["bindings"].([]any)
	if bs[1].(map[string]any)["main"] != true || bs[1].(map[string]any)["state"] != "unresolved" || bs[0].(map[string]any)["main"] != false {
		t.Fatal("unresolved main promoted another copy", body)
	}
	for _, change := range []func(*http.Request){prefsHeader("Authorization", ""), prefsHeader("Origin", "")} {
		w, _ := setupDo(s.handler, "POST", setupMainPath, mustJSON(map[string]any{"ifRevision": revisionOf(body), "bindingId": ids[0]}), change)
		if w.Code == 200 {
			t.Fatal("unauthenticated main selection")
		}
	}
}

func TestSetupForgetRefusesUnavailableOrganization(t *testing.T) {
	s := newSetupHarness(t)
	bindings, revision := s.register(t)
	retired := s.ok(t, setupRetirePath, map[string]any{"ifRevision": revision, "bindingId": bindings[0]})
	s.org.exists, s.org.data = true, []byte("synthetic invalid document")
	s.handler.config.Setup.Organization = workorg.Open(s.org, "synthetic-host")
	if code, body := s.post(t, setupForgetPath, map[string]any{"ifRevision": revisionOf(retired), "bindingId": bindings[0]}); code != 422 || body["error"] != "binding-referenced" {
		t.Fatalf("forget with unavailable organization: %d, %v", code, body)
	}
	if view := s.handler.config.Setup.Store.View(); len(view.Setup.Bindings) != 2 || !view.Setup.Bindings[0].Retired {
		t.Fatal("refused forget mutated the setup store")
	}
}

func TestSetupSuggestedRoots(t *testing.T) {
	s := newSetupHarness(t)
	w, _ := setupDo(s.handler, "GET", setupPath, "", prefsHeader("Authorization", ""))
	if w.Code != http.StatusUnauthorized || strings.Contains(w.Body.String(), setupRootPath) {
		t.Fatal("signed-out request disclosed a suggested workspace")
	}
	w, decoded := setupDo(s.handler, "GET", setupPath, "", nil)
	if w.Code != http.StatusOK || !reflect.DeepEqual(decoded["setup"].(map[string]any)["workspace"].(map[string]any)["suggestedRoots"], []any{setupRootPath}) {
		t.Fatal("expected validated suggestion")
	}
	survey := s.ok(t, setupRootSurveyPath, map[string]any{"path": setupRootPath})
	if survey["path"] != setupRootPath || survey["repositories"] != 0.0 || survey["partial"] != false || s.setup.exists {
		t.Fatal("unexpected count of the suggestion", survey)
	}
	if code, body := s.post(t, setupRootSurveyPath, map[string]any{"path": setupRootPath + "/site-a"}); code != 422 || body["error"] != "root-unknown" {
		t.Fatal("a folder that is not suggested was counted", code, body)
	}
	registered := s.ok(t, setupRootRegisterPath, map[string]any{"ifRevision": 0, "path": "~/dev", "confirmCanonicalPath": setupRootPath, "replaceRootId": nil})
	if code, _ := s.post(t, setupRootSurveyPath, map[string]any{"path": setupRootPath}); code != 422 {
		t.Fatal("a registered folder is no longer a suggestion", code)
	}
	if _, ok := registered["setup"].(map[string]any)["workspace"].(map[string]any)["suggestedRoots"]; ok {
		t.Fatal("registered folder was suggested again")
	}
}
