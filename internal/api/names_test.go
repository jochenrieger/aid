package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/state"
)

// Everything below is authored: the Store holds synthetic records only, and
// no test reads the host, a real state directory or a real names file.
const namesOrigin = "http://127.0.0.1:8123"

var namesAt = time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)

func opaque(char string) string { return strings.Repeat(char, 64) }

type namesRow struct {
	NameID       string
	Kind         string
	Name         string
	Note         string
	Hidden       bool
	Revision     uint64
	Resolution   string
	Evidence     string
	Record       map[string]any
	CandidateIDs []string
}

type namesTarget struct {
	Kind     string
	RecordID string
	Nameable bool
	Reason   *string
	Current  bool
	Key      *string
	Binding  *string
	NameID   *string
	Record   map[string]any
}

// namesBody is a names envelope or an error body as a client decodes it.
// Subject is the member the answer to an accepted edit adds: the name ID of
// the entry that edit wrote or removed. A read has none.
type namesBody struct {
	Available        bool
	Reason           *string
	Persistent       bool
	Revision         uint64
	Names            []namesRow
	Targets          []namesTarget
	TargetsTruncated bool
	Subject          string
	Error            string
}

// byID returns the row with the name ID.
func (b namesBody) byID(nameID string) (namesRow, bool) {
	for _, row := range b.Names {
		if row.NameID == nameID {
			return row, true
		}
	}
	return namesRow{}, false
}

func (b namesBody) target(recordID string) namesTarget {
	for _, target := range b.Targets {
		if target.RecordID == recordID {
			return target
		}
	}
	return namesTarget{}
}

func (b namesBody) named(text string) namesRow {
	for _, row := range b.Names {
		if row.Name == text {
			return row
		}
	}
	return namesRow{}
}

// namesSetup is a handler over a synthetic Store with a definitions, a routes
// and a native source, and a clock the test moves.
type namesSetup struct {
	handler *Handler
	store   *collect.Store
	now     time.Time
}

func newNamesSetup(t *testing.T, saved *names.Store) *namesSetup {
	t.Helper()
	setup := &namesSetup{now: namesAt}
	specs := []collect.SourceSpec{{ID: "launchd-definitions", Interval: 30 * time.Second}, {ID: "tailscale", Interval: 30 * time.Second}, {ID: "native", Interval: 30 * time.Second}}
	setup.store = collect.NewStore(model.Host{ID: "synthetic-host"}, "live", "synthetic-instance", specs, namesAt, nil)
	var service *Names
	if saved != nil {
		service = &Names{Store: saved, Resolver: names.NewResolver(model.NewIdentity("synthetic-host", [32]byte{9})), Now: func() time.Time { return setup.now }}
	}
	handler, err := New(Config{Store: setup.store, Names: service, Token: syntheticToken, Authority: "127.0.0.1:8123", Assets: fstest.MapFS{"index.html": {Data: []byte("public placeholder")}}})
	if err != nil {
		t.Fatal(err)
	}
	setup.handler = handler
	return setup
}

func nameDefinition(id, fileName, label string, at time.Time) model.LaunchdDefinition {
	return model.LaunchdDefinition{ID: id, SourceID: "launchd-definitions", DefinitionPresent: model.Pointer(true), FileName: model.Pointer(fileName), ParseStatus: "parsed",
		LaunchdDeclaration: model.LaunchdDeclaration{Label: model.Pointer(label), Issues: []string{}}, ObservedAt: at}
}

func nameRoute(id, host string, at time.Time) model.Exposure {
	return model.Exposure{ID: id, SourceID: "tailscale", Scope: "node", ScopeID: "node", Host: host, Port: 8443, Mount: "/", ListenerMode: "https", TargetType: "http-proxy", Target: "http://127.0.0.1:8080", Funnel: model.Pointer(false), Supported: true, ObservedAt: at}
}

func (s *namesSetup) observeDefinitions(at time.Time, availability model.Availability, rows ...model.LaunchdDefinition) {
	s.store.Apply("launchd-definitions", collect.Result{Availability: availability, Complete: availability == model.OK, ObservedAt: at, ObservationScopeID: model.Pointer(opaque("5")), LaunchdDefinitions: rows}, at, 0)
}

func (s *namesSetup) observeRoutes(at time.Time, rows ...model.Exposure) {
	s.store.Apply("tailscale", collect.Result{Availability: model.OK, Complete: true, ObservedAt: at, Exposures: rows}, at, 0)
}

// namesDo sends one request as the page does: the bearer token, and for an
// edit the same origin and a JSON content type. change adjusts it.
func namesDo(handler http.Handler, method, url, body string, change func(*http.Request)) (*httptest.ResponseRecorder, namesBody) {
	r := httptest.NewRequest(method, url, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+syntheticToken)
	if method == http.MethodPost {
		r.Header.Set("Origin", namesOrigin)
		r.Header.Set("Content-Type", "application/json")
	}
	if change != nil {
		change(r)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	var decoded namesBody
	_ = json.Unmarshal(w.Body.Bytes(), &decoded)
	return w, decoded
}

func (s *namesSetup) read(t *testing.T) namesBody {
	t.Helper()
	w, body := namesDo(s.handler, http.MethodGet, namesOrigin+namesPath, "", nil)
	if w.Code != http.StatusOK || body.Error != "" {
		t.Fatal("the names route did not answer", w.Code, w.Body.String())
	}
	return body
}

// edit posts a body and returns the status, the error code and the envelope.
func (s *namesSetup) edit(path string, members map[string]any) (int, string, namesBody) {
	data, _ := json.Marshal(members)
	w, body := namesDo(s.handler, http.MethodPost, namesOrigin+path, string(data), nil)
	return w.Code, body.Error, body
}

func saveMembers(kind, recordID, binding, name string, ifRevision uint64) map[string]any {
	return map[string]any{"kind": kind, "recordId": recordID, "expectedBinding": binding, "name": name, "ifRevision": ifRevision}
}

func TestNamesEditsNeedTheTokenTheOriginAndAStrictBody(t *testing.T) {
	setup := newNamesSetup(t, names.OpenMemory("synthetic-host"))
	setup.observeDefinitions(namesAt, model.OK, nameDefinition(opaque("a"), "synthetic.sync.plist", "synthetic.sync", namesAt))
	target := setup.read(t).target(opaque("a"))
	if !target.Nameable || !target.Current || target.Binding == nil {
		t.Fatal("the synthetic definition is no target")
	}
	record := fmt.Sprintf(`"kind":"scheduled","recordId":%q,"expectedBinding":%q,"name":"Nightly sync"`, opaque("a"), *target.Binding)
	valid := "{" + record + `,"ifRevision":0}`
	nameID := strings.Repeat("1", 32)
	header := func(name, value string) func(*http.Request) {
		return func(r *http.Request) {
			if value == "" {
				r.Header.Del(name)
			} else {
				r.Header.Set(name, value)
			}
		}
	}
	for _, test := range []struct {
		name, method, path, body string
		change                   func(*http.Request)
		code                     int
		reason, allow            string
	}{
		{"no token, decided before the body is read", "POST", namesSavePath, "not json", header("Authorization", ""), 401, "unauthorized", ""},
		{"wrong token", "POST", namesSavePath, valid, header("Authorization", "Bearer wrong"), 401, "unauthorized", ""},
		{"token in the URL", "POST", namesSavePath + "?token=" + syntheticToken, valid, header("Authorization", ""), 401, "unauthorized", ""},
		{"no origin", "POST", namesSavePath, valid, header("Origin", ""), 403, "origin-required", ""},
		{"foreign origin", "POST", namesSavePath, valid, header("Origin", "https://fixture.invalid"), 403, "unexpected-origin", ""},
		{"null origin", "POST", namesSavePath, valid, header("Origin", "null"), 403, "unexpected-origin", ""},
		{"foreign host", "POST", namesSavePath, valid, func(r *http.Request) { r.Host = "fixture.invalid:8123" }, 403, "unexpected-host", ""},
		{"query", "POST", namesSavePath + "?confirm=1", valid, nil, 400, "bad-request", ""},
		{"no content type", "POST", namesSavePath, valid, header("Content-Type", ""), 415, "unsupported-media-type", ""},
		{"form content type", "POST", namesSavePath, valid, header("Content-Type", "application/x-www-form-urlencoded"), 415, "unsupported-media-type", ""},
		{"text content type", "POST", namesSavePath, valid, header("Content-Type", "text/plain"), 415, "unsupported-media-type", ""},
		{"another charset", "POST", namesSavePath, valid, header("Content-Type", "application/json; charset=latin1"), 415, "unsupported-media-type", ""},
		{"body beyond the limit", "POST", namesSavePath, valid + strings.Repeat(" ", NamesBodyLimit+1-len(valid)), nil, 413, "body-limit", ""},
		{"body beyond the limit without a declared length", "POST", namesSavePath, valid + strings.Repeat(" ", NamesBodyLimit+1-len(valid)), func(r *http.Request) { r.ContentLength = -1 }, 413, "body-limit", ""},
		{"no JSON", "POST", namesSavePath, "not json", nil, 400, "bad-request", ""},
		{"array", "POST", namesSavePath, "[" + valid + "]", nil, 400, "bad-request", ""},
		{"trailing value", "POST", namesSavePath, valid + "{}", nil, 400, "bad-request", ""},
		{"unknown member", "POST", namesSavePath, "{" + record + `,"ifRevision":0,"force":true}`, nil, 400, "bad-request", ""},
		{"repeated member", "POST", namesSavePath, "{" + record + `,"ifRevision":0,"ifRevision":0}`, nil, 400, "bad-request", ""},
		{"missing member", "POST", namesSavePath, "{" + record + "}", nil, 400, "bad-request", ""},
		{"revision as text", "POST", namesSavePath, "{" + record + `,"ifRevision":"0"}`, nil, 400, "bad-request", ""},
		{"fractional revision", "POST", namesSavePath, "{" + record + `,"ifRevision":0.5}`, nil, 400, "bad-request", ""},
		{"negative revision", "POST", namesSavePath, "{" + record + `,"ifRevision":-1}`, nil, 400, "bad-request", ""},
		{"revision beyond the safe integers", "POST", namesSavePath, "{" + record + `,"ifRevision":9007199254740992}`, nil, 400, "bad-request", ""},
		{"name of another type", "POST", namesSavePath, strings.Replace(valid, `"Nightly sync"`, `["Nightly sync"]`, 1), nil, 400, "bad-request", ""},
		{"a process without a note", "POST", namesSavePath, strings.Replace(valid, `"scheduled"`, `"process"`, 1), nil, 400, "bad-request", ""},
		{"unknown kind", "POST", namesSavePath, strings.Replace(valid, `"scheduled"`, `"container"`, 1), nil, 400, "bad-request", ""},
		{"a scheduled name with a note", "POST", namesSavePath, "{" + record + `,"note":"A note","ifRevision":0}`, nil, 400, "bad-request", ""},
		{"a scheduled name with a hidden choice", "POST", namesSavePath, "{" + record + `,"hidden":false,"ifRevision":0}`, nil, 400, "bad-request", ""},
		{"record ID that is no opaque ID", "POST", namesSavePath, strings.Replace(valid, opaque("a"), "synthetic.sync.plist", 1), nil, 400, "bad-request", ""},
		{"both shapes at once", "POST", namesSavePath, "{" + record + `,"ifRevision":1,"nameId":"` + nameID + `"}`, nil, 400, "bad-request", ""},
		{"rename with revision zero", "POST", namesSavePath, `{"nameId":"` + nameID + `","name":"Nightly sync","ifRevision":0}`, nil, 400, "bad-request", ""},
		{"remove with revision zero", "POST", namesRemovePath, `{"nameId":"` + nameID + `","ifRevision":0}`, nil, 400, "bad-request", ""},
		{"remove with a name", "POST", namesRemovePath, `{"nameId":"` + nameID + `","ifRevision":1,"name":"x"}`, nil, 400, "bad-request", ""},
		{"reassociate without a binding", "POST", namesReassociatePath, `{"nameId":"` + nameID + `","ifRevision":1,"recordId":"` + opaque("a") + `"}`, nil, 400, "bad-request", ""},
		{"edit by GET", "GET", namesSavePath, "", nil, 405, "method-not-allowed", "POST"},
		{"edit by GET with a query", "GET", namesRemovePath + "?nameId=" + nameID + "&ifRevision=1", "", nil, 405, "method-not-allowed", "POST"},
		{"edit by PUT", "PUT", namesSavePath, valid, nil, 405, "method-not-allowed", "POST"},
		{"edit by DELETE", "DELETE", namesRemovePath, "", nil, 405, "method-not-allowed", "POST"},
		{"POST to the read route", "POST", namesPath, valid, nil, 405, "method-not-allowed", "GET"},
		{"POST to another names path", "POST", namesPath + "/clear", valid, nil, 404, "route-not-found", ""},
		{"POST to the snapshot route", "POST", "/api/v1/snapshot", valid, nil, 405, "method-not-allowed", "GET"},
	} {
		t.Run(test.name, func(t *testing.T) {
			w, body := namesDo(setup.handler, test.method, namesOrigin+test.path, test.body, test.change)
			if w.Code != test.code || body.Error != test.reason || w.Header().Get("Allow") != test.allow {
				t.Fatal(w.Code, w.Body.String(), w.Header().Get("Allow"))
			}
			if w.Header().Get("Access-Control-Allow-Origin") != "" || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Set-Cookie") != "" || strings.Contains(w.Body.String(), syntheticToken) {
				t.Fatal("a refusal changed the security headers or leaked the token")
			}
		})
	}
	if body := setup.read(t); body.Revision != 0 || len(body.Names) != 0 {
		t.Fatal("a refused request changed the names")
	}
	// The same body is taken with a declared UTF-8 charset, and a body of
	// exactly the limit reaches the store, which finds the name already there.
	w, body := namesDo(setup.handler, "POST", namesOrigin+namesSavePath, valid, header("Content-Type", "application/json; charset=UTF-8"))
	if w.Code != 200 || body.Revision != 1 || len(body.Names) != 1 || body.Names[0].Name != "Nightly sync" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("a valid edit was refused", w.Code, w.Body.String())
	}
	w, body = namesDo(setup.handler, "POST", namesOrigin+namesSavePath, valid+strings.Repeat(" ", NamesBodyLimit-len(valid)), nil)
	if w.Code != 409 || body.Error != "revision-conflict" {
		t.Fatal("a body at the limit did not reach the store", w.Code, w.Body.String())
	}
}

func TestNamesSaveRenameRemoveAndRecreateUnderRevisions(t *testing.T) {
	setup := newNamesSetup(t, names.OpenMemory("synthetic-host"))
	setup.observeDefinitions(namesAt, model.OK, nameDefinition(opaque("a"), "synthetic.sync.plist", "synthetic.sync", namesAt))
	setup.observeRoutes(namesAt, nameRoute(opaque("e"), "synthetic.example", namesAt))
	first := setup.read(t)
	if !first.Available || first.Reason != nil || first.Persistent || first.Revision != 0 || len(first.Names) != 0 || len(first.Targets) != 2 || first.TargetsTruncated {
		t.Fatal("the empty memory store is not served as such")
	}
	// Each target's proof is the page's own snapshot record, field by field.
	w := request(setup.handler, "GET", "/api/v1/snapshot", "127.0.0.1:8123", "", syntheticToken)
	var whole map[string]json.RawMessage
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &whole) != nil {
		t.Fatal("the snapshot cannot be read", w.Code)
	}
	snapshot := map[string][]map[string]any{}
	for _, list := range []string{"launchdDefinitions", "exposures"} {
		var rows []map[string]any
		if err := json.Unmarshal(whole[list], &rows); err != nil || len(rows) != 1 {
			t.Fatal("the snapshot does not hold the synthetic record", list)
		}
		snapshot[list] = rows
	}
	for recordID, list := range map[string]string{opaque("a"): "launchdDefinitions", opaque("e"): "exposures"} {
		target, row := first.target(recordID), snapshot[list][0]
		if !target.Nameable || !target.Current || target.Reason != nil || target.Key == nil || target.Binding == nil || target.NameID != nil || len(target.Record) < 3 {
			t.Fatal("a synthetic record is no nameable target", list)
		}
		for field, value := range target.Record {
			if !reflect.DeepEqual(row[field], value) {
				t.Fatal("the proof differs from the snapshot record in", field)
			}
		}
		if _, timed := target.Record["observedAt"]; timed {
			t.Fatal("the proof carries a timestamp")
		}
	}
	job, forward := first.target(opaque("a")), first.target(opaque("e"))

	code, reason, body := setup.edit(namesSavePath, saveMembers("scheduled", opaque("a"), *job.Binding, "  Nightly sync ", 0))
	if code != 200 || reason != "" || body.Revision != 1 || len(body.Names) != 1 {
		t.Fatal("the create was refused", code, reason)
	}
	created := body.Names[0]
	if created.Name != "Nightly sync" || created.Kind != "scheduled" || created.Revision != 1 || created.Resolution != "matched" || created.Evidence != "current" || len(created.CandidateIDs) != 0 ||
		!reflect.DeepEqual(created.Record, job.Record) || body.target(opaque("a")).NameID == nil || *body.target(opaque("a")).NameID != created.NameID {
		t.Fatal("the answer to the create is not the authoritative envelope", created)
	}
	// A second browser that still shows no name cannot create another.
	if code, reason, _ = setup.edit(namesSavePath, saveMembers("scheduled", opaque("a"), *job.Binding, "Other", 0)); code != 409 || reason != "revision-conflict" {
		t.Fatal("a second create was taken", code, reason)
	}
	if code, _, body = setup.edit(namesSavePath, saveMembers("scheduled", opaque("a"), *job.Binding, "Renamed", 1)); code != 200 || body.Revision != 2 || body.Names[0].Revision != 2 || body.Names[0].Name != "Renamed" || body.Names[0].NameID != created.NameID {
		t.Fatal("the rename was refused", code)
	}
	// The other browser's form still holds revision 1.
	if code, reason, _ = setup.edit(namesSavePath, saveMembers("scheduled", opaque("a"), *job.Binding, "Stale", 1)); code != 409 || reason != "revision-conflict" {
		t.Fatal("a stale form overwrote a newer name", code, reason)
	}
	if code, _, body = setup.edit(namesSavePath, saveMembers("scheduled", opaque("a"), *job.Binding, "Renamed", 2)); code != 200 || body.Revision != 2 {
		t.Fatal("saving the same text was refused or advanced the revision", code, body.Revision)
	}
	if code, _, body = setup.edit(namesRemovePath, map[string]any{"nameId": created.NameID, "ifRevision": 2}); code != 200 || body.Revision != 3 || len(body.Names) != 0 || body.target(opaque("a")).NameID != nil {
		t.Fatal("the removal was refused or lost the revision", code, body.Revision)
	}
	if code, _, body = setup.edit(namesSavePath, saveMembers("scheduled", opaque("a"), *job.Binding, "Again", 0)); code != 200 || body.Revision != 4 || body.Names[0].Revision != 4 || body.Names[0].NameID == created.NameID {
		t.Fatal("the recreated name reused a revision or an ID", code)
	}
	// Nothing the removed entry's form can send is taken for the new entry.
	for _, stale := range []map[string]any{
		saveMembers("scheduled", opaque("a"), *job.Binding, "Stale", 2),
		{"nameId": created.NameID, "name": "Stale", "ifRevision": 2},
	} {
		if code, reason, _ = setup.edit(namesSavePath, stale); code != 409 || reason != "revision-conflict" {
			t.Fatal("a form of the removed entry was taken", code, reason)
		}
	}
	if code, reason, _ = setup.edit(namesRemovePath, map[string]any{"nameId": created.NameID, "ifRevision": 2}); code != 409 || reason != "revision-conflict" {
		t.Fatal("the removed entry was removed again", code, reason)
	}
	if body = setup.read(t); body.Revision != 4 || len(body.Names) != 1 || body.Names[0].Name != "Again" {
		t.Fatal("a refused edit changed the names")
	}

	// Competing creates for one route: exactly one is taken.
	codes := make([]int, 12)
	var group sync.WaitGroup
	for i := range codes {
		group.Add(1)
		go func() {
			defer group.Done()
			codes[i], _, _ = setup.edit(namesSavePath, saveMembers("route", opaque("e"), *forward.Binding, fmt.Sprintf("Forward %d", i), 0))
		}()
	}
	group.Wait()
	taken := 0
	for _, code := range codes {
		if code == 200 {
			taken++
		} else if code != 409 {
			t.Fatal("a competing create failed otherwise", code)
		}
	}
	if body = setup.read(t); taken != 1 || body.Revision != 5 || len(body.Names) != 2 || body.Names[1].Kind != "route" || body.Names[1].Revision != 5 || body.Names[1].Resolution != "matched" {
		t.Fatal("competing creates did not yield exactly one name", taken, body.Revision)
	}
}

func TestNamesTargetsMustBeFreshCurrentAndAsTheFormSawThem(t *testing.T) {
	setup := newNamesSetup(t, names.OpenMemory("synthetic-host"))
	other := func(at time.Time) model.LaunchdDefinition {
		return nameDefinition(opaque("c"), "synthetic.other.plist", "synthetic.other", at)
	}
	setup.observeDefinitions(namesAt, model.OK, nameDefinition(opaque("a"), "synthetic.sync.plist", "synthetic.sync", namesAt), other(namesAt))
	setup.observeRoutes(namesAt, nameRoute(opaque("e"), "synthetic.example", namesAt))
	seen := setup.read(t)
	old := *seen.target(opaque("a")).Binding
	code, _, body := setup.edit(namesSavePath, saveMembers("scheduled", opaque("a"), old, "Nightly sync", 0))
	if code != 200 {
		t.Fatal("the create was refused", code)
	}
	nameID := body.Names[0].NameID
	expectRefusal := func(path string, members map[string]any, wantCode int, wantReason string) {
		t.Helper()
		if code, reason, _ := setup.edit(path, members); code != wantCode || reason != wantReason {
			t.Fatalf("got %d %s, want %d %s", code, reason, wantCode, wantReason)
		}
	}
	expectRefusal(namesSavePath, saveMembers("scheduled", opaque("a"), old, "Line\nbreak", 1), 422, "name-invalid")
	expectRefusal(namesSavePath, map[string]any{"nameId": nameID, "name": strings.Repeat("a", names.MaxNameBytes+1), "ifRevision": 1}, 422, "name-invalid")

	// A later observation: the same file declares another label under a new
	// observation ID. The name is kept, withheld and never moved by itself.
	later := namesAt.Add(10 * time.Second)
	setup.now = later
	setup.observeDefinitions(later, model.OK, nameDefinition(opaque("b"), "synthetic.sync.plist", "synthetic.renamed", later), other(later))
	body = setup.read(t)
	row, changed := body.Names[0], body.target(opaque("b"))
	if row.Resolution != "changed" || row.Evidence != "current" || row.Record != nil || !reflect.DeepEqual(row.CandidateIDs, []string{opaque("b")}) || row.Revision != 1 ||
		!changed.Nameable || changed.NameID != nil || *changed.Binding == old || *changed.Key != *seen.target(opaque("a")).Key {
		t.Fatal("a changed label was not reported as a changed binding", row)
	}
	expectRefusal(namesSavePath, saveMembers("scheduled", opaque("a"), old, "Stale", 1), 409, "target-missing")
	expectRefusal(namesSavePath, saveMembers("scheduled", opaque("b"), old, "Stale", 1), 409, "target-changed")
	expectRefusal(namesSavePath, saveMembers("scheduled", opaque("b"), *changed.Binding, "Moved", 1), 409, "needs-reassociation")
	expectRefusal(namesSavePath, saveMembers("scheduled", opaque("b"), *changed.Binding, "Second", 0), 409, "revision-conflict")
	expectRefusal(namesSavePath, saveMembers("route", opaque("b"), *changed.Binding, "Wrong kind", 0), 409, "target-missing")
	reassociate := func(recordID, binding string, ifRevision uint64) map[string]any {
		return map[string]any{"nameId": nameID, "ifRevision": ifRevision, "recordId": recordID, "expectedBinding": binding}
	}
	expectRefusal(namesReassociatePath, reassociate(opaque("b"), old, 1), 409, "target-changed")
	expectRefusal(namesReassociatePath, reassociate(opaque("b"), *changed.Binding, 7), 409, "revision-conflict")
	expectRefusal(namesReassociatePath, reassociate(opaque("e"), *body.target(opaque("e")).Binding, 1), 422, "kind-mismatch")
	expectRefusal(namesReassociatePath, reassociate(opaque("f"), *changed.Binding, 1), 409, "target-missing")
	if code, _, body = setup.edit(namesReassociatePath, reassociate(opaque("b"), *changed.Binding, 1)); code != 200 || body.Revision != 2 || body.Names[0].Resolution != "matched" || body.Names[0].Revision != 2 ||
		body.Names[0].Name != "Nightly sync" || body.Names[0].Record["label"] != "synthetic.renamed" || *body.target(opaque("b")).NameID != nameID {
		t.Fatal("the explicit reassociation was refused", code)
	}
	// A record another name is attached to is never taken over.
	if code, _, body = setup.edit(namesSavePath, saveMembers("scheduled", opaque("c"), *body.target(opaque("c")).Binding, "Other job", 0)); code != 200 || body.Revision != 3 {
		t.Fatal("the second name was refused", code)
	}
	expectRefusal(namesReassociatePath, reassociate(opaque("c"), *body.target(opaque("c")).Binding, 2), 409, "target-named")

	// A file that no longer parses is listed and cannot be selected.
	broken := nameDefinition(opaque("d"), "synthetic.broken.plist", "ignored", later)
	broken.ParseStatus, broken.Label = "unparsed", nil
	setup.observeDefinitions(later, model.OK, nameDefinition(opaque("b"), "synthetic.sync.plist", "synthetic.renamed", later), other(later), broken)
	if target := setup.read(t).target(opaque("d")); target.Nameable || target.Reason == nil || *target.Reason != "not-parsed" || target.Key != nil || target.Binding != nil || target.Record != nil {
		t.Fatal("an unparsed file is not an explicit unnameable target")
	}
	expectRefusal(namesSavePath, saveMembers("scheduled", opaque("d"), opaque("0"), "Broken", 0), 422, "target-unnameable")

	// Two minutes on without a new observation: the cached snapshot still
	// calls its sources fresh, the resolver does not. A dated source shows a
	// matched name as dated and creates no association.
	setup.now = later.Add(2 * time.Minute)
	body = setup.read(t)
	forward := body.target(opaque("e"))
	if body.Names[0].Resolution != "matched" || body.Names[0].Evidence != "dated" || forward.Current || !forward.Nameable || body.target(opaque("b")).Current {
		t.Fatal("a dated observation was served as current", body.Names[0])
	}
	expectRefusal(namesSavePath, saveMembers("route", opaque("e"), *forward.Binding, "Forward", 0), 409, "target-not-fresh")
	expectRefusal(namesSavePath, saveMembers("scheduled", opaque("b"), *changed.Binding, "Dated", 2), 409, "target-not-fresh")
	expectRefusal(namesReassociatePath, reassociate(opaque("b"), *changed.Binding, 2), 409, "target-not-fresh")
	// The saved text can still be changed and a name removed by its ID.
	if code, _, body = setup.edit(namesSavePath, map[string]any{"nameId": nameID, "name": "Renamed while dated", "ifRevision": 2}); code != 200 || body.Revision != 4 || body.Names[0].Name != "Renamed while dated" {
		t.Fatal("a rename by ID needed a fresh target", code)
	}
	second := body.named("Other job")
	if code, _, body = setup.edit(namesRemovePath, map[string]any{"nameId": second.NameID, "ifRevision": second.Revision}); code != 200 || body.Revision != 5 || len(body.Names) != 1 {
		t.Fatal("a removal by ID needed a fresh target", code)
	}

	// The record is not in a fresh complete observation, then not in a
	// partial one. Neither removes the name; only the first is conclusive
	// about the listing, and neither says anything about the job.
	absent := later.Add(3 * time.Minute)
	setup.now = absent
	setup.observeDefinitions(absent, model.OK, other(absent))
	if row = setup.read(t).Names[0]; row.Resolution != "not-present" || row.Evidence != "current" || row.Record != nil || len(row.CandidateIDs) != 0 || row.Name != "Renamed while dated" {
		t.Fatal("an absent record changed or dropped its name", row)
	}
	setup.observeDefinitions(absent, model.Partial, other(absent))
	if row = setup.read(t).Names[0]; row.Resolution != "not-present" || row.Evidence != "partial" {
		t.Fatal("a partial observation was taken as proof of absence", row)
	}
	if code, _, body = setup.edit(namesSavePath, map[string]any{"nameId": nameID, "name": "Still mine", "ifRevision": 4}); code != 200 || body.Names[0].Name != "Still mine" || body.Names[0].Resolution != "not-present" {
		t.Fatal("a name without a record could not be renamed", code)
	}
	// The record returns under yet another observation ID and the name with it.
	setup.observeDefinitions(absent, model.OK, nameDefinition(opaque("9"), "synthetic.sync.plist", "synthetic.renamed", absent), other(absent))
	if row = setup.read(t).Names[0]; row.Resolution != "matched" || row.Evidence != "current" || row.Record["id"] != opaque("9") || row.Name != "Still mine" {
		t.Fatal("the name did not return with its record", row)
	}
}

func TestNamesUnavailableStoreLeavesTheDashboardServing(t *testing.T) {
	members := saveMembers("scheduled", opaque("a"), opaque("b"), "Nightly sync", 0)
	for _, test := range []struct {
		name       string
		saved      *names.Store
		reason     string
		persistent bool
	}{
		{"unusable names file", names.Unavailable("synthetic-host", names.ReasonMalformed, true), "malformed", true},
		{"handler without a names store", nil, "disabled", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			setup := newNamesSetup(t, test.saved)
			setup.observeDefinitions(namesAt, model.OK, nameDefinition(opaque("a"), "synthetic.sync.plist", "synthetic.sync", namesAt))
			body := setup.read(t)
			if body.Available || body.Reason == nil || *body.Reason != test.reason || body.Persistent != test.persistent || body.Revision != 0 || len(body.Names) != 0 || len(body.Targets) != 0 || body.Names == nil || body.Targets == nil {
				t.Fatal("an unusable store was not served with its reason", body.Reason)
			}
			for _, path := range []string{namesSavePath, namesRemovePath, namesReassociatePath} {
				sent := members
				if path == namesRemovePath {
					sent = map[string]any{"nameId": strings.Repeat("1", 32), "ifRevision": 1}
				} else if path == namesReassociatePath {
					sent = map[string]any{"nameId": strings.Repeat("1", 32), "ifRevision": 1, "recordId": opaque("a"), "expectedBinding": opaque("b")}
				}
				if code, reason, _ := setup.edit(path, sent); code != 503 || reason != "names-unavailable" {
					t.Fatal("an edit was not refused as unavailable", path, code, reason)
				}
			}
			for _, path := range []string{"/api/v1/snapshot", "/api/v1/sources", "/api/v1/history", "/healthz", "/"} {
				if w := request(setup.handler, "GET", path, "127.0.0.1:8123", "", syntheticToken); w.Code != 200 {
					t.Fatal("the dashboard stopped serving", path, w.Code)
				}
			}
		})
	}
}

// namesFaults is a names document in memory whose writes can fail before
// anything changed, or be visible and reported as uncertain.
type namesFaults struct {
	data   []byte
	before bool
	after  bool
}

func (f *namesFaults) Load() ([]byte, bool, error) {
	return f.data, f.data != nil, nil
}

func (f *namesFaults) Replace(content []byte) error {
	if f.before {
		return state.ErrNamesWriteFailed
	}
	f.data = append([]byte{}, content...)
	if f.after {
		return state.ErrNamesUncertain
	}
	return nil
}

func TestNamesWriteFailuresNeverAnswerAsSaved(t *testing.T) {
	faults := &namesFaults{}
	setup := newNamesSetup(t, names.Open(faults, "synthetic-host"))
	setup.observeDefinitions(namesAt, model.OK, nameDefinition(opaque("a"), "synthetic.sync.plist", "synthetic.sync", namesAt))
	setup.observeRoutes(namesAt, nameRoute(opaque("e"), "synthetic.example", namesAt))
	seen := setup.read(t)
	job, forward := saveMembers("scheduled", opaque("a"), *seen.target(opaque("a")).Binding, "Nightly sync", 0), saveMembers("route", opaque("e"), *seen.target(opaque("e")).Binding, "Forward", 0)
	if code, _, body := setup.edit(namesSavePath, job); code != 200 || !body.Persistent || body.Revision != 1 {
		t.Fatal("the create was refused", code)
	}
	// Before the rename: nothing changed, and the answer says so.
	faults.before = true
	if code, reason, _ := setup.edit(namesSavePath, forward); code != 503 || reason != "names-write-failed" {
		t.Fatal("a failed write was not reported", code, reason)
	}
	if body := setup.read(t); !body.Available || body.Reason != nil || body.Revision != 1 || len(body.Names) != 1 {
		t.Fatal("a failed write changed what is served")
	}
	// After the rename: neither saved nor unchanged is claimed. The read that
	// follows shows the visible content and that no edit is taken.
	faults.before, faults.after = false, true
	if code, reason, _ := setup.edit(namesSavePath, forward); code != 503 || reason != "names-write-uncertain" {
		t.Fatal("an uncertain write was not reported as such", code, reason)
	}
	faults.after = false
	body := setup.read(t)
	if !body.Available || body.Reason == nil || *body.Reason != "durability-uncertain" || body.Revision != 2 || len(body.Names) != 2 || body.Names[1].Name != "Forward" {
		t.Fatal("the read after an uncertain write does not show the visible content", body.Reason)
	}
	if code, reason, _ := setup.edit(namesRemovePath, map[string]any{"nameId": body.Names[0].NameID, "ifRevision": 1}); code != 503 || reason != "names-unavailable" {
		t.Fatal("an edit was taken after an uncertain write", code, reason)
	}
}

// applicationNames sends one names request to the application's own handler.
func applicationNames(t *testing.T, app *Application, method, path string, members map[string]any) (int, namesBody) {
	t.Helper()
	token, err := os.ReadFile(app.TokenFile)
	if err != nil {
		t.Fatal(err)
	}
	body := ""
	if members != nil {
		data, _ := json.Marshal(members)
		body = string(data)
	}
	w, decoded := namesDo(app.server.Handler, method, app.URL+path, body, func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
		if method == http.MethodPost {
			r.Header.Set("Origin", app.URL)
		}
	})
	return w.Code, decoded
}

func TestApplicationFixtureNamesStayInMemoryAndCloseBeforeTheLock(t *testing.T) {
	assets := fstest.MapFS{"index.html": {Data: []byte("public")}}
	dir := privateTemp(t)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// A fixture run may share a state directory that holds a names file. It
	// is never read, so even this content is not reported.
	file, placed := filepath.Join(dir, state.NamesName), []byte("placed before the fixture run")
	if err := os.WriteFile(file, placed, 0600); err != nil {
		t.Fatal(err)
	}
	app, err := NewApplication(ApplicationConfig{StateDirectory: dir, Fixture: "healthy", Assets: assets})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	code, seen := applicationNames(t, app, "GET", namesPath, nil)
	if code != 200 || !seen.Available || seen.Reason != nil || seen.Persistent || seen.Revision != 0 || len(seen.Names) != 0 {
		t.Fatal("fixture mode does not serve an empty memory store", code, seen.Reason)
	}
	var job namesTarget
	for _, target := range seen.Targets {
		if target.Kind == "scheduled" && target.Nameable && target.Current {
			job = target
		}
	}
	if job.Binding == nil {
		t.Fatal("the fixture offers no scheduled target")
	}
	code, saved := applicationNames(t, app, "POST", namesSavePath, saveMembers("scheduled", job.RecordID, *job.Binding, "Fixture name", 0))
	if code != 200 || saved.Persistent || saved.Revision != 1 || len(saved.Names) != 1 || saved.Names[0].Resolution != "matched" {
		t.Fatal("fixture mode refused a name", code, saved.Error)
	}
	untouched := func() {
		t.Helper()
		data, err := os.ReadFile(file)
		if err != nil || string(data) != string(placed) {
			t.Fatal("fixture mode touched the names file")
		}
		if _, err = os.Lstat(filepath.Join(dir, state.NamesTempName)); !os.IsNotExist(err) {
			t.Fatal("fixture mode wrote a names temp file")
		}
	}
	untouched()

	// When Close is about to release the instance lock, the names store
	// takes no edit any more and the lock is still held.
	released := false
	app.releasing = func() {
		released = true
		if app.Names.Writable() {
			t.Error("the names store still took edits when the lock was released")
		}
		lock, err := state.LockLedger(dir)
		if err == nil {
			lock.Close()
			t.Error("the instance lock was released before the names store closed")
		}
	}
	app.Close()
	if !released || len(app.Names.View().Entries) != 1 {
		t.Fatal("Close did not close the names store in order")
	}

	// The name lived in that process only.
	again, err := NewApplication(ApplicationConfig{StateDirectory: dir, Fixture: "healthy", Assets: assets})
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if code, seen = applicationNames(t, again, "GET", namesPath, nil); code != 200 || !seen.Available || seen.Persistent || len(seen.Names) != 0 {
		t.Fatal("a fixture name outlived its process", code)
	}
	untouched()
}
