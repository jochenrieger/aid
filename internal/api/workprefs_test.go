package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/state"
	"github.com/jochenrieger/aid/internal/workprefs"
)

// Everything below is authored: identifiers are synthetic, and no test reads
// a real state directory, catalogue or preferences file.
const prefsOrigin = "http://127.0.0.1:8123"

const prefsA = `{"pins":["synthetic-a"],"view":"cards","filters":{"group":"favourites"},"collectionsVersion":2}`
const prefsB = `{"pins":["synthetic-b","synthetic-a"],"view":"compact","filters":{"group":"projects"},"collectionsVersion":2}`

// prefsBody is the envelope or an error body as a client decodes it.
type prefsBody struct {
	Schema      string
	Available   bool
	Persistent  bool
	Reason      *string
	Revision    uint64
	Preferences *workprefs.Preferences
	Error       string
}

func prefsHandler(t *testing.T, store *workprefs.Store) *Handler {
	t.Helper()
	h, _ := newHandler(t)
	h.config.WorkPreferences = store
	return h
}

// prefsDo sends one request as the page does: the bearer token, and for a
// save the same origin and a JSON content type. change adjusts it.
func prefsDo(handler http.Handler, method, url, body string, change func(*http.Request)) (*httptest.ResponseRecorder, prefsBody) {
	r := httptest.NewRequest(method, url, strings.NewReader(body))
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
	var decoded prefsBody
	_ = json.Unmarshal(w.Body.Bytes(), &decoded)
	return w, decoded
}

func prefsRequest(ifRevision string, preferences string) string {
	return `{"ifRevision":` + ifRevision + `,"preferences":` + preferences + `}`
}

func prefsSave(handler http.Handler, ifRevision string, preferences string) (int, prefsBody) {
	w, body := prefsDo(handler, "POST", prefsOrigin+workPreferencesSavePath, prefsRequest(ifRevision, preferences), nil)
	return w.Code, body
}

func prefsRead(t *testing.T, handler http.Handler) prefsBody {
	t.Helper()
	w, body := prefsDo(handler, "GET", prefsOrigin+workPreferencesPath, "", nil)
	if w.Code != http.StatusOK || body.Error != "" || body.Schema != WorkPreferencesSchema {
		t.Fatal("the preferences route did not answer", w.Code, w.Body.String())
	}
	return body
}

func decodedPreferences(t *testing.T, raw string) workprefs.Preferences {
	t.Helper()
	decoded, ok := workprefs.Decode(json.RawMessage(raw))
	if !ok {
		t.Fatal("synthetic preferences do not decode")
	}
	return decoded
}

func prefsHeader(name, value string) func(*http.Request) {
	return func(r *http.Request) {
		if value == "" {
			r.Header.Del(name)
		} else {
			r.Header.Set(name, value)
		}
	}
}

func TestWorkPreferencesRoutesNeedExactHostOriginBearerAndMethod(t *testing.T) {
	h := prefsHandler(t, workprefs.OpenMemory("synthetic-host"))
	valid := prefsRequest("0", prefsA)
	noToken := prefsHeader("Authorization", "")
	for _, test := range []struct {
		name, method, path, body string
		change                   func(*http.Request)
		code                     int
		reason, allow            string
	}{
		{"read, foreign host", "GET", workPreferencesPath, "", func(r *http.Request) { r.Host = "fixture.invalid:8123" }, 403, "unexpected-host", ""},
		{"read, foreign origin", "GET", workPreferencesPath, "", prefsHeader("Origin", "https://fixture.invalid"), 403, "unexpected-origin", ""},
		{"save, foreign host", "POST", workPreferencesSavePath, valid, func(r *http.Request) { r.Host = "fixture.invalid:8123" }, 403, "unexpected-host", ""},
		{"save, foreign origin", "POST", workPreferencesSavePath, valid, prefsHeader("Origin", "https://fixture.invalid"), 403, "unexpected-origin", ""},
		{"save, null origin", "POST", workPreferencesSavePath, valid, prefsHeader("Origin", "null"), 403, "unexpected-origin", ""},
		{"save, repeated origin", "POST", workPreferencesSavePath, valid, func(r *http.Request) { r.Header.Add("Origin", prefsOrigin) }, 403, "unexpected-origin", ""},
		{"read without a token", "GET", workPreferencesPath, "", noToken, 401, "unauthorized", ""},
		{"read with a wrong token", "GET", workPreferencesPath, "", prefsHeader("Authorization", "Bearer wrong"), 401, "unauthorized", ""},
		{"read with the token in the URL", "GET", workPreferencesPath + "?token=" + syntheticToken, "", noToken, 401, "unauthorized", ""},
		{"POST to the read path", "POST", workPreferencesPath, valid, nil, 405, "method-not-allowed", "GET"},
		{"POST to the read path without a token", "POST", workPreferencesPath, valid, noToken, 401, "unauthorized", ""},
		{"PUT to the read path", "PUT", workPreferencesPath, valid, nil, 405, "method-not-allowed", "GET"},
		{"GET on the save path without a token", "GET", workPreferencesSavePath, "", noToken, 401, "unauthorized", ""},
		{"GET on the save path", "GET", workPreferencesSavePath, "", nil, 405, "method-not-allowed", "POST"},
		{"PUT on the save path without a token", "PUT", workPreferencesSavePath, valid, noToken, 401, "unauthorized", ""},
		{"DELETE on the save path", "DELETE", workPreferencesSavePath, "", nil, 405, "method-not-allowed", "POST"},
		{"another path below the read", "GET", workPreferencesPath + "/clear", "", nil, 404, "route-not-found", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			w, body := prefsDo(h, test.method, prefsOrigin+test.path, test.body, test.change)
			if w.Code != test.code || body.Error != test.reason || w.Header().Get("Allow") != test.allow {
				t.Fatal(w.Code, w.Body.String(), w.Header().Get("Allow"))
			}
			if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Access-Control-Allow-Origin") != "" || w.Header().Get("Set-Cookie") != "" || strings.Contains(w.Body.String(), syntheticToken) {
				t.Fatal("a refusal changed the security headers or leaked the token")
			}
		})
	}
	if body := prefsRead(t, h); body.Revision != 0 || body.Preferences != nil {
		t.Fatal("a refused request changed the preferences")
	}
	if w, _ := prefsDo(h, "GET", prefsOrigin+workPreferencesPath, "", nil); w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("the read is cacheable or shared")
	}
}

func TestWorkPreferencesSaveNeedsTheTokenTheOriginAndAStrictBody(t *testing.T) {
	h := prefsHandler(t, workprefs.OpenMemory("synthetic-host"))
	valid := prefsRequest("0", prefsA)
	pad := func(length int) string { return valid + strings.Repeat(" ", length-len(valid)) }
	in := func(old, new string) string { return prefsRequest("0", strings.Replace(prefsA, old, new, 1)) }
	long := strings.Repeat("a", workprefs.MaxPinBytes+1)
	many := make([]string, workprefs.MaxPins+1)
	for i := range many {
		many[i] = `"synthetic-` + strings.Repeat("x", i%7) + string(rune('a'+i%26)) + strings.Repeat("y", i/26) + `"`
	}
	for _, test := range []struct {
		name, path, body string
		change           func(*http.Request)
		code             int
		reason           string
	}{
		{"no origin", "", valid, prefsHeader("Origin", ""), 403, "origin-required"},
		{"no token, decided before the body is read", "", "not json", prefsHeader("Authorization", ""), 401, "unauthorized"},
		{"an oversized body without a token", "", pad(WorkPreferencesBodyLimit + 1), prefsHeader("Authorization", ""), 401, "unauthorized"},
		{"token in the URL", "?token=" + syntheticToken, valid, prefsHeader("Authorization", ""), 401, "unauthorized"},
		{"query", "?confirm=1", valid, nil, 400, "bad-request"},
		{"bare query", "?", valid, nil, 400, "bad-request"},
		{"no content type", "", valid, prefsHeader("Content-Type", ""), 415, "unsupported-media-type"},
		{"form content type", "", valid, prefsHeader("Content-Type", "application/x-www-form-urlencoded"), 415, "unsupported-media-type"},
		{"text content type", "", valid, prefsHeader("Content-Type", "text/plain"), 415, "unsupported-media-type"},
		{"another charset", "", valid, prefsHeader("Content-Type", "application/json; charset=latin1"), 415, "unsupported-media-type"},
		{"131,073 bytes", "", pad(WorkPreferencesBodyLimit + 1), nil, 413, "body-limit"},
		{"131,073 bytes without a declared length", "", pad(WorkPreferencesBodyLimit + 1), func(r *http.Request) { r.ContentLength = -1 }, 413, "body-limit"},
		{"no JSON", "", "not json", nil, 400, "bad-request"},
		{"array", "", "[" + valid + "]", nil, 400, "bad-request"},
		{"trailing data", "", valid + "{}", nil, 400, "bad-request"},
		{"invalid UTF-8", "", strings.Replace(valid, "synthetic-a", "synthetic-\xff", 1), nil, 400, "bad-request"},
		// The top level.
		{"unknown member", "", `{"ifRevision":0,"preferences":` + prefsA + `,"force":true}`, nil, 400, "bad-request"},
		{"missing revision", "", `{"preferences":` + prefsA + `}`, nil, 400, "bad-request"},
		{"missing preferences", "", `{"ifRevision":0}`, nil, 400, "bad-request"},
		{"repeated member", "", `{"ifRevision":0,"ifRevision":0,"preferences":` + prefsA + `}`, nil, 400, "bad-request"},
		{"revision as text", "", prefsRequest(`"0"`, prefsA), nil, 400, "bad-request"},
		{"fractional revision", "", prefsRequest("0.5", prefsA), nil, 400, "bad-request"},
		{"negative revision", "", prefsRequest("-1", prefsA), nil, 400, "bad-request"},
		{"revision beyond the safe integers", "", prefsRequest("9007199254740992", prefsA), nil, 400, "bad-request"},
		{"preferences as a list", "", prefsRequest("0", "["+prefsA+"]"), nil, 400, "bad-request"},
		{"null preferences", "", prefsRequest("0", "null"), nil, 400, "bad-request"},
		// preferences.
		{"unknown preferences member", "", in(`"view"`, `"theme":"dark","view"`), nil, 400, "bad-request"},
		{"missing preferences member", "", in(`"view":"cards",`, ``), nil, 400, "bad-request"},
		{"repeated preferences member", "", in(`"view":"cards"`, `"view":"cards","view":"cards"`), nil, 400, "bad-request"},
		{"pins that are no list", "", in(`["synthetic-a"]`, `"synthetic-a"`), nil, 400, "bad-request"},
		{"null pins", "", in(`["synthetic-a"]`, `null`), nil, 400, "bad-request"},
		{"a pin that is no string", "", in(`["synthetic-a"]`, `["synthetic-a",7]`), nil, 400, "bad-request"},
		{"a pin that is null", "", in(`["synthetic-a"]`, `[null]`), nil, 400, "bad-request"},
		{"view of another type", "", in(`"cards"`, `["cards"]`), nil, 400, "bad-request"},
		{"collectionsVersion as text", "", in(`"collectionsVersion":2`, `"collectionsVersion":"2"`), nil, 400, "bad-request"},
		{"collectionsVersion with a fraction", "", in(`"collectionsVersion":2`, `"collectionsVersion":2.0`), nil, 400, "bad-request"},
		{"collectionsVersion with a sign", "", in(`"collectionsVersion":2`, `"collectionsVersion":-2`), nil, 400, "bad-request"},
		// filters.
		{"unknown filters member", "", in(`{"group":"favourites"}`, `{"group":"favourites","q":"x"}`), nil, 400, "bad-request"},
		{"missing filters member", "", in(`{"group":"favourites"}`, `{}`), nil, 400, "bad-request"},
		{"repeated filters member", "", in(`{"group":"favourites"}`, `{"group":"favourites","group":"all"}`), nil, 400, "bad-request"},
		{"filters as text", "", in(`{"group":"favourites"}`, `"favourites"`), nil, 400, "bad-request"},
		{"group of another type", "", in(`"group":"favourites"`, `"group":1`), nil, 400, "bad-request"},
		// Right members and types, a value rule broken: refused whole.
		{"257 pins", "", in(`["synthetic-a"]`, "["+strings.Join(many, ",")+"]"), nil, 422, "preferences-invalid"},
		{"an empty pin", "", in(`"synthetic-a"`, `""`), nil, 422, "preferences-invalid"},
		{"a pin of 201 bytes", "", in(`synthetic-a`, long), nil, 422, "preferences-invalid"},
		{"a control character", "", in(`synthetic-a`, `synthetic\u0007a`), nil, 422, "preferences-invalid"},
		{"the replacement character", "", in(`synthetic-a`, `synthetic\ufffda`), nil, 422, "preferences-invalid"},
		{"a lone surrogate, which a decoder replaces", "", in(`synthetic-a`, `synthetic\ud800a`), nil, 422, "preferences-invalid"},
		{"a pin twice", "", in(`["synthetic-a"]`, `["synthetic-a","synthetic-a"]`), nil, 422, "preferences-invalid"},
		{"another view", "", in(`"cards"`, `"table"`), nil, 422, "preferences-invalid"},
		{"another group", "", in(`"group":"favourites"`, `"group":"personal"`), nil, 422, "preferences-invalid"},
		{"collectionsVersion 1", "", in(`"collectionsVersion":2`, `"collectionsVersion":1`), nil, 422, "preferences-invalid"},
		{"collectionsVersion 3", "", in(`"collectionsVersion":2`, `"collectionsVersion":3`), nil, 422, "preferences-invalid"},
	} {
		t.Run(test.name, func(t *testing.T) {
			w, body := prefsDo(h, "POST", prefsOrigin+workPreferencesSavePath+test.path, test.body, test.change)
			if w.Code != test.code || body.Error != test.reason {
				t.Fatal(w.Code, w.Body.String())
			}
			if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Access-Control-Allow-Origin") != "" || strings.Contains(w.Body.String(), syntheticToken) || strings.Contains(w.Body.String(), "synthetic-a") {
				t.Fatal("a refusal changed the security headers, leaked the token or echoed the request")
			}
		})
	}
	if body := prefsRead(t, h); body.Revision != 0 || body.Preferences != nil {
		t.Fatal("a refused request changed the preferences")
	}
	// A declared UTF-8 charset and a body of exactly the limit pass.
	w, body := prefsDo(h, "POST", prefsOrigin+workPreferencesSavePath, valid, prefsHeader("Content-Type", "application/json; charset=UTF-8"))
	if w.Code != 200 || body.Revision != 1 || body.Preferences == nil || !body.Preferences.Equal(decodedPreferences(t, prefsA)) || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("a valid save was refused", w.Code, w.Body.String())
	}
	limit := prefsRequest("1", prefsB)
	w, body = prefsDo(h, "POST", prefsOrigin+workPreferencesSavePath, limit+strings.Repeat(" ", WorkPreferencesBodyLimit-len(limit)), nil)
	if w.Code != 200 || body.Revision != 2 {
		t.Fatal("a body at the limit did not reach the store", w.Code, w.Body.String())
	}
	// The largest valid list fits the body limit.
	largest := make([]string, workprefs.MaxPins)
	for i := range largest {
		largest[i] = `"` + strings.Repeat("\\\\", 99) + string(rune('A'+i/26)) + string(rune('a'+i%26)) + `"`
	}
	full := prefsRequest("2", strings.Replace(prefsA, `["synthetic-a"]`, "["+strings.Join(largest, ",")+"]", 1))
	if w, body = prefsDo(h, "POST", prefsOrigin+workPreferencesSavePath, full, nil); len(full) > WorkPreferencesBodyLimit || w.Code != 200 || body.Revision != 3 || len(body.Preferences.Pins) != workprefs.MaxPins {
		t.Fatal("the largest valid favourites list was refused", len(full), w.Code)
	}
}

func TestWorkPreferencesRefusalOrder(t *testing.T) {
	wrongMembers := `{"ifRevision":0,"favourites":[]}`
	invalidValues := strings.Replace(prefsA, `"cards"`, `"table"`, 1)
	expect := func(t *testing.T, h *Handler, body string, code int, reason string) {
		t.Helper()
		if w, decoded := prefsDo(h, "POST", prefsOrigin+workPreferencesSavePath, body, nil); w.Code != code || decoded.Error != reason {
			t.Fatalf("got %d %s, want %d %s", w.Code, w.Body.String(), code, reason)
		}
	}
	t.Run("a handler without a store", func(t *testing.T) {
		h := prefsHandler(t, nil)
		// The strict body is judged before the store is looked for, its members after.
		expect(t, h, "[]", 400, "bad-request")
		expect(t, h, "not json", 400, "bad-request")
		expect(t, h, wrongMembers, 503, "work-preferences-unavailable")
		expect(t, h, prefsRequest("0", prefsA), 503, "work-preferences-unavailable")
	})
	t.Run("a store that takes no edit", func(t *testing.T) {
		h := prefsHandler(t, workprefs.Unavailable("synthetic-host", names.ReasonMalformed, true))
		expect(t, h, wrongMembers, 400, "bad-request")
		expect(t, h, prefsRequest("0", strings.Replace(prefsA, `["synthetic-a"]`, `[7]`, 1)), 400, "bad-request")
		expect(t, h, prefsRequest("0", prefsA), 503, "work-preferences-unavailable")
		// Unavailable is decided before the values and before the revision.
		expect(t, h, prefsRequest("7", invalidValues), 503, "work-preferences-unavailable")
	})
	t.Run("a store that takes edits", func(t *testing.T) {
		h := prefsHandler(t, workprefs.OpenMemory("synthetic-host"))
		expect(t, h, prefsRequest("0", prefsA), 200, "")
		// Invalid values on a stale revision are invalid, not a conflict.
		expect(t, h, prefsRequest("0", invalidValues), 422, "preferences-invalid")
		expect(t, h, prefsRequest("7", invalidValues), 422, "preferences-invalid")
		expect(t, h, prefsRequest("0", prefsB), 409, "revision-conflict")
		// Identical preferences on a stale revision are still a conflict.
		expect(t, h, prefsRequest("0", prefsA), 409, "revision-conflict")
		// A read refuses unexpected query parameters.
		if w, body := prefsDo(h, "GET", prefsOrigin+workPreferencesPath+"?after=1&x", "", nil); w.Code != 400 || body.Error != "bad-request" {
			t.Fatal("a read with a query was not refused", w.Code, body.Error)
		}
	})
	t.Run("the last revision", func(t *testing.T) {
		faults := &prefsFaults{data: []byte(`{"version":1,"hostId":"synthetic-host","revision":9007199254740991,"preferences":` + prefsA + `}`)}
		h := prefsHandler(t, workprefs.Open(faults, "synthetic-host"))
		// Identical preferences answer 200 without a write before the limit is looked at.
		if code, body := prefsSave(h, "9007199254740991", prefsA); code != 200 || body.Revision != names.MaxRevision || faults.writes != 0 {
			t.Fatal("identical preferences at the last revision", code)
		}
		expect(t, h, prefsRequest("9007199254740991", prefsB), 409, "revision-limit")
		faults.before = true
		expect(t, h, prefsRequest("9007199254740991", prefsB), 409, "revision-limit")
	})
}

func TestWorkPreferencesSaveReadConflictAndNoOp(t *testing.T) {
	h := prefsHandler(t, workprefs.OpenMemory("synthetic-host"))
	first := prefsRead(t, h)
	if !first.Available || first.Persistent || first.Reason != nil || first.Revision != 0 || first.Preferences != nil {
		t.Fatal("the empty memory store is not served as nothing saved")
	}
	if w, _ := prefsDo(h, "GET", prefsOrigin+workPreferencesPath, "", nil); strings.TrimSpace(w.Body.String()) != `{"schema":"aid.work-preferences/2","available":true,"persistent":false,"reason":null,"revision":0,"preferences":null}` {
		t.Fatal("the envelope of nothing saved is not the contract's", w.Body.String())
	}
	code, saved := prefsSave(h, "0", prefsA)
	if code != 200 || saved.Schema != WorkPreferencesSchema || !saved.Available || saved.Reason != nil || saved.Revision != 1 || !saved.Preferences.Equal(decodedPreferences(t, prefsA)) {
		t.Fatal("the first save was refused", code)
	}
	if after := prefsRead(t, h); !reflect.DeepEqual(after, saved) {
		t.Fatal("the read after a save is not the save's answer", after)
	}
	// The same revision twice: one 200 and one 409, and nothing merged.
	if code, saved = prefsSave(h, "1", prefsB); code != 200 || saved.Revision != 2 {
		t.Fatal("the second save was refused", code)
	}
	if code, refused := prefsSave(h, "1", `{"pins":["synthetic-c"],"view":"cards","filters":{"group":"all"},"collectionsVersion":2}`); code != 409 || refused.Error != "revision-conflict" || refused.Preferences != nil {
		t.Fatal("a save on a stale revision was taken", code)
	}
	// Identical content with the current revision: 200, no new revision.
	if code, same := prefsSave(h, "2", prefsB); code != 200 || same.Revision != 2 || !same.Preferences.Equal(decodedPreferences(t, prefsB)) {
		t.Fatal("identical preferences were refused or advanced the revision", code, same.Revision)
	}
	// A saved empty list is a document, not nothing saved.
	code, empty := prefsSave(h, "2", `{"pins":[],"view":"compact","filters":{"group":"favourites"},"collectionsVersion":2}`)
	if code != 200 || empty.Revision != 3 || empty.Preferences == nil || empty.Preferences.Pins == nil || len(empty.Preferences.Pins) != 0 {
		t.Fatal("an empty favourites list was not saved as a choice", code)
	}
	if after := prefsRead(t, h); after.Revision != 3 || after.Preferences == nil || len(after.Preferences.Pins) != 0 {
		t.Fatal("the saved empty list is not served")
	}
}

func TestWorkPreferencesSaveAnswersWithItsOwnDocument(t *testing.T) {
	h := prefsHandler(t, workprefs.OpenMemory("synthetic-host"))
	// While the first answer is being built, another client's save is taken.
	var second prefsBody
	secondCode, nested := 0, false
	h.workPreferencesSaved = func() {
		if nested {
			return
		}
		nested = true
		secondCode, second = prefsSave(h, "1", prefsB)
	}
	firstCode, first := prefsSave(h, "0", prefsA)
	if !nested || firstCode != 200 || secondCode != 200 {
		t.Fatal("the two saves were not both taken", firstCode, secondCode)
	}
	if first.Revision != 1 || !first.Preferences.Equal(decodedPreferences(t, prefsA)) {
		t.Fatal("the first answer carries another save's document", first.Revision, first.Preferences)
	}
	if second.Revision != 2 || !second.Preferences.Equal(decodedPreferences(t, prefsB)) {
		t.Fatal("the second answer is not its own document", second.Revision)
	}
	if held := prefsRead(t, h); held.Revision != 2 || !held.Preferences.Equal(decodedPreferences(t, prefsB)) {
		t.Fatal("the store does not hold the later save")
	}
}

func TestWorkPreferencesUnavailableStoreLeavesTheDashboardServing(t *testing.T) {
	for _, test := range []struct {
		name       string
		store      *workprefs.Store
		reason     string
		persistent bool
	}{
		{"unusable preferences file", workprefs.Unavailable("synthetic-host", names.ReasonMalformed, true), "malformed", true},
		{"file of another installation", workprefs.Unavailable("synthetic-host", names.ReasonForeignHost, true), "foreign-host", true},
		{"handler without a store", nil, "disabled", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			setup := newNamesSetup(t, names.OpenMemory("synthetic-host"))
			setup.handler.config.WorkPreferences = test.store
			body := prefsRead(t, setup.handler)
			if body.Available || body.Reason == nil || *body.Reason != test.reason || body.Persistent != test.persistent || body.Revision != 0 || body.Preferences != nil {
				t.Fatal("an unusable store was not served with its reason", body.Reason)
			}
			if code, refused := prefsSave(setup.handler, "0", prefsA); code != 503 || refused.Error != "work-preferences-unavailable" {
				t.Fatal("a save was not refused as unavailable", code, refused.Error)
			}
			for _, path := range []string{"/api/v1/snapshot", "/api/v1/sources", "/api/v1/history", workPath, namesPath, "/healthz", "/"} {
				if w := request(setup.handler, "GET", path, "127.0.0.1:8123", "", syntheticToken); w.Code != 200 {
					t.Fatal("the dashboard stopped serving", path, w.Code)
				}
			}
		})
	}
}

// prefsFaults is a preferences document in memory whose writes can fail
// before anything changed, or be visible and reported as uncertain.
type prefsFaults struct {
	data   []byte
	writes int
	before bool
	after  bool
}

func (f *prefsFaults) Load() ([]byte, bool, error) {
	return f.data, f.data != nil, nil
}

func (f *prefsFaults) Replace(content []byte) error {
	if f.before {
		return state.ErrNamesWriteFailed
	}
	f.writes++
	f.data = append([]byte{}, content...)
	if f.after {
		return state.ErrNamesUncertain
	}
	return nil
}

func TestWorkPreferencesWriteFailuresNeverAnswerAsSaved(t *testing.T) {
	faults := &prefsFaults{}
	h := prefsHandler(t, workprefs.Open(faults, "synthetic-host"))
	if code, body := prefsSave(h, "0", prefsA); code != 200 || !body.Persistent || body.Revision != 1 {
		t.Fatal("the first save was refused", code)
	}
	// Before the rename: nothing changed, and the answer says so.
	faults.before = true
	if code, body := prefsSave(h, "1", prefsB); code != 503 || body.Error != "work-preferences-write-failed" || body.Preferences != nil {
		t.Fatal("a failed write was not reported", code, body.Error)
	}
	if body := prefsRead(t, h); !body.Available || body.Reason != nil || body.Revision != 1 || !body.Preferences.Equal(decodedPreferences(t, prefsA)) {
		t.Fatal("a failed write changed what is served")
	}
	// After the rename: neither saved nor unchanged is claimed. The read that
	// follows shows the visible content and that no save is taken.
	faults.before, faults.after = false, true
	if code, body := prefsSave(h, "1", prefsB); code != 503 || body.Error != "work-preferences-write-uncertain" || body.Preferences != nil {
		t.Fatal("an uncertain write was not reported as such", code, body.Error)
	}
	faults.after = false
	body := prefsRead(t, h)
	if !body.Available || body.Reason == nil || *body.Reason != "durability-uncertain" || body.Revision != 2 || !body.Preferences.Equal(decodedPreferences(t, prefsB)) {
		t.Fatal("the read after an uncertain write does not show the visible content", body.Reason)
	}
	if code, refused := prefsSave(h, "2", prefsA); code != 503 || refused.Error != "work-preferences-unavailable" {
		t.Fatal("a save was taken after an uncertain write", code, refused.Error)
	}
}

// applicationPreferences sends one request to the application's own handler.
func applicationPreferences(t *testing.T, app *Application, method, path, body string) (int, prefsBody) {
	t.Helper()
	token, err := os.ReadFile(app.TokenFile)
	if err != nil {
		t.Fatal(err)
	}
	w, decoded := prefsDo(app.server.Handler, method, app.URL+path, body, func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
		if method == http.MethodPost {
			r.Header.Set("Origin", app.URL)
		}
	})
	return w.Code, decoded
}

func TestApplicationFixtureWorkPreferencesStayInMemory(t *testing.T) {
	assets := fstest.MapFS{"index.html": {Data: []byte("public")}}
	dir := privateTemp(t)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// A fixture run may share a state directory that holds a preferences
	// file. It is never read, so even this content is not reported.
	file, placed := filepath.Join(dir, state.WorkPreferencesName), []byte("placed before the fixture run")
	if err := os.WriteFile(file, placed, 0600); err != nil {
		t.Fatal(err)
	}
	app, err := NewApplication(ApplicationConfig{StateDirectory: dir, Fixture: "partial", Assets: assets})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	untouched := func() {
		t.Helper()
		data, err := os.ReadFile(file)
		if err != nil || string(data) != string(placed) {
			t.Fatal("fixture mode touched the preferences file")
		}
		if _, err = os.Lstat(filepath.Join(dir, state.WorkPreferencesTempName)); !os.IsNotExist(err) {
			t.Fatal("fixture mode wrote a preferences temp file")
		}
	}
	code, seen := applicationPreferences(t, app, "GET", workPreferencesPath, "")
	if code != 200 || !seen.Available || seen.Reason != nil || seen.Persistent || seen.Revision != 0 || seen.Preferences != nil {
		t.Fatal("fixture mode does not serve an empty memory store", code, seen.Reason)
	}
	code, saved := applicationPreferences(t, app, "POST", workPreferencesSavePath, prefsRequest("0", prefsA))
	if code != 200 || saved.Persistent || saved.Revision != 1 || !saved.Preferences.Equal(decodedPreferences(t, prefsA)) {
		t.Fatal("fixture mode refused a save", code, saved.Error)
	}
	untouched()

	// When Close is about to release the instance lock, the store takes no
	// save any more and the lock is still held.
	released := false
	app.releasing = func() {
		released = true
		if app.WorkPreferences.View().Writable {
			t.Error("the preferences store still took saves when the lock was released")
		}
		if app.Names.Writable() {
			t.Error("the names store closes before the preferences store and was still open")
		}
		lock, err := state.LockLedger(dir)
		if err == nil {
			lock.Close()
			t.Error("the instance lock was released before the preferences store closed")
		}
	}
	app.Close()
	if view := app.WorkPreferences.View(); !released || view.Preferences == nil || view.Revision != 1 {
		t.Fatal("Close did not close the preferences store in order")
	}

	// The preferences lived in that process only.
	again, err := NewApplication(ApplicationConfig{StateDirectory: dir, Fixture: "partial", Assets: assets})
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if code, seen = applicationPreferences(t, again, "GET", workPreferencesPath, ""); code != 200 || !seen.Available || seen.Persistent || seen.Revision != 0 || seen.Preferences != nil {
		t.Fatal("fixture preferences outlived their process", code)
	}
	untouched()
}

// The healthy preset, which aid demo serves, opens Work on synthetic
// favourites. Every one of them is an entry of the synthetic project list.
func TestApplicationHealthyFixtureHoldsSampleFavourites(t *testing.T) {
	assets := fstest.MapFS{"index.html": {Data: []byte("public")}}
	app, err := NewApplication(ApplicationConfig{StateDirectory: privateTemp(t), Fixture: "healthy", Assets: assets})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	code, seen := applicationPreferences(t, app, "GET", workPreferencesPath, "")
	if code != 200 || seen.Persistent || seen.Preferences == nil || len(seen.Preferences.Pins) != 4 || seen.Preferences.Filters.Group != "favourites" {
		t.Fatal("no sample favourites", code, seen)
	}
	directory := string(app.Work.View().Directory)
	for _, pin := range seen.Preferences.Pins {
		if !strings.Contains(directory, `"id":"`+pin+`"`) {
			t.Error("a sample favourite is not in the sample project list:", pin)
		}
	}
}

func TestOpenAPIWorkPreferencesConstraints(t *testing.T) {
	paths, schemas := workSchemas(t)
	check := func(name string, value any) error {
		return validateSchema(schemas[name].(map[string]any), value, schemas, name)
	}
	reasons := []string{}
	for _, reason := range names.Reasons {
		reasons = append(reasons, string(reason))
	}
	for name, wanted := range map[string][]string{"WorkPreferencesReason": reasons, "WorkPreferencesErrorCode": workPreferencesErrorCodes} {
		if !reflect.DeepEqual(schemas[name].(map[string]any)["enum"], enumValues(wanted)) {
			t.Fatal("enum drift", name)
		}
	}
	preferences := schemas["WorkPreferences"].(map[string]any)["properties"].(map[string]any)
	pins := preferences["pins"].(map[string]any)
	if pins["maxItems"] != float64(workprefs.MaxPins) || pins["items"].(map[string]any)["x-max-utf8-bytes"] != float64(workprefs.MaxPinBytes) ||
		!reflect.DeepEqual(preferences["view"].(map[string]any)["enum"], enumValues(workprefs.Views)) ||
		!reflect.DeepEqual(preferences["filters"].(map[string]any)["properties"].(map[string]any)["group"].(map[string]any)["enum"], enumValues(workprefs.Groups)) {
		t.Fatal("bound or vocabulary drift in WorkPreferences")
	}
	schemaOf := func(operation any, code string) any {
		return operation.(map[string]any)["responses"].(map[string]any)[code].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["$ref"]
	}
	read, save := paths[workPreferencesPath].(map[string]any), paths[workPreferencesSavePath].(map[string]any)
	if len(read) != 1 || len(save) != 1 || schemaOf(read["get"], "200") != "#/components/schemas/WorkPreferencesResponse" || schemaOf(save["post"], "200") != "#/components/schemas/WorkPreferencesResponse" ||
		save["post"].(map[string]any)["requestBody"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["$ref"] != "#/components/schemas/WorkPreferencesSaveRequest" {
		t.Fatal("preferences route schema drift")
	}
	for _, code := range []string{"400", "401", "403", "405", "409", "413", "415", "422", "503"} {
		if schemaOf(save["post"], code) != "#/components/schemas/Error" {
			t.Fatal("the save path does not document status", code)
		}
	}

	decoded := func(w *httptest.ResponseRecorder) any {
		t.Helper()
		var value any
		if err := json.Unmarshal(w.Body.Bytes(), &value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	read200 := func(h *Handler) any {
		t.Helper()
		w, _ := prefsDo(h, "GET", prefsOrigin+workPreferencesPath, "", nil)
		if w.Code != 200 {
			t.Fatal("the read did not answer", w.Code)
		}
		return decoded(w)
	}
	// The three states, and the readable store after an uncertain write.
	for name, store := range map[string]*workprefs.Store{
		"disabled": nil, "unavailable": workprefs.Unavailable("synthetic-host", names.ReasonNewerVersion, true), "nothing saved": workprefs.OpenMemory("synthetic-host"),
	} {
		if err := check("WorkPreferencesResponse", read200(prefsHandler(t, store))); err != nil {
			t.Fatal(name, err)
		}
	}
	faults := &prefsFaults{}
	h := prefsHandler(t, workprefs.Open(faults, "synthetic-host"))
	w, _ := prefsDo(h, "POST", prefsOrigin+workPreferencesSavePath, prefsRequest("0", prefsA), nil)
	if err := check("WorkPreferencesResponse", decoded(w)); w.Code != 200 || err != nil {
		t.Fatal("saved:", w.Code, err)
	}
	faults.after = true
	prefsSave(h, "1", prefsB)
	if err := check("WorkPreferencesResponse", read200(h)); err != nil {
		t.Fatal("durability-uncertain:", err)
	}
	// Envelopes outside the three states are not this contract.
	envelope := func(change func(map[string]any)) map[string]any {
		value := decoded(w).(map[string]any)
		change(value)
		return value
	}
	for name, invalid := range map[string]map[string]any{
		"saved without preferences":      envelope(func(v map[string]any) { v["preferences"] = nil }),
		"revision 0 with preferences":    envelope(func(v map[string]any) { v["revision"] = float64(0) }),
		"unavailable with preferences":   envelope(func(v map[string]any) { v["available"], v["reason"] = false, "malformed" }),
		"unavailable without a reason":   envelope(func(v map[string]any) { v["available"], v["revision"], v["preferences"] = false, float64(0), nil }),
		"another schema":                 envelope(func(v map[string]any) { v["schema"] = "aid.work-preferences/1" }),
		"an unknown member":              envelope(func(v map[string]any) { v["entries"] = []any{} }),
		"an unknown reason":              envelope(func(v map[string]any) { v["reason"] = "busy" }),
		"a reason that stops no reading": envelope(func(v map[string]any) { v["reason"] = "malformed" }),
	} {
		if check("WorkPreferencesResponse", invalid) == nil {
			t.Fatal("an envelope outside the contract validates:", name)
		}
	}

	// The request, and requests outside it.
	request := func(raw string) any {
		var value any
		if err := json.Unmarshal([]byte(raw), &value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	for _, valid := range []string{prefsRequest("0", prefsA), prefsRequest("9007199254740991", prefsB), prefsRequest("3", `{"pins":[],"view":"compact","filters":{"group":"all"},"collectionsVersion":2}`)} {
		if err := check("WorkPreferencesSaveRequest", request(valid)); err != nil {
			t.Fatal(err)
		}
	}
	for name, invalid := range map[string]string{
		"an unknown member":      `{"ifRevision":0,"preferences":` + prefsA + `,"force":true}`,
		"no revision":            `{"preferences":` + prefsA + `}`,
		"a pin twice":            prefsRequest("0", strings.Replace(prefsA, `["synthetic-a"]`, `["synthetic-a","synthetic-a"]`, 1)),
		"an empty pin":           prefsRequest("0", strings.Replace(prefsA, `"synthetic-a"`, `""`, 1)),
		"a pin of 201 bytes":     prefsRequest("0", strings.Replace(prefsA, `synthetic-a`, strings.Repeat("a", 201), 1)),
		"another view":           prefsRequest("0", strings.Replace(prefsA, `"cards"`, `"table"`, 1)),
		"another group":          prefsRequest("0", strings.Replace(prefsA, `"group":"favourites"`, `"group":"personal"`, 1)),
		"collectionsVersion 3":   prefsRequest("0", strings.Replace(prefsA, `"collectionsVersion":2`, `"collectionsVersion":3`, 1)),
		"an unknown filter":      prefsRequest("0", strings.Replace(prefsA, `{"group":"favourites"}`, `{"group":"favourites","q":"x"}`, 1)),
		"a revision beyond safe": prefsRequest("9007199254740992", prefsA),
	} {
		if check("WorkPreferencesSaveRequest", request(invalid)) == nil {
			t.Fatal("a request outside the contract validates:", name)
		}
	}

	// Every error code the routes answer with is an Error body whose code the
	// document lists.
	seen := map[string]bool{}
	answered := func(h *Handler, body string, change func(*http.Request)) {
		t.Helper()
		w, refused := prefsDo(h, "POST", prefsOrigin+workPreferencesSavePath, body, change)
		if err := check("Error", decoded(w)); err != nil {
			t.Fatal(refused.Error, err)
		}
		if err := check("WorkPreferencesErrorCode", refused.Error); err != nil {
			t.Fatal("an undocumented error code:", refused.Error)
		}
		seen[refused.Error] = true
	}
	open := prefsHandler(t, workprefs.OpenMemory("synthetic-host"))
	answered(open, "not json", nil)
	answered(open, prefsRequest("0", prefsA), prefsHeader("Origin", ""))
	answered(open, prefsRequest("0", prefsA)+strings.Repeat(" ", WorkPreferencesBodyLimit), nil)
	answered(open, prefsRequest("0", prefsA), prefsHeader("Content-Type", "text/plain"))
	answered(open, prefsRequest("0", strings.Replace(prefsA, `"cards"`, `"table"`, 1)), nil)
	answered(open, prefsRequest("4", prefsA), nil)
	answered(prefsHandler(t, nil), prefsRequest("0", prefsA), nil)
	last := &prefsFaults{data: []byte(`{"version":1,"hostId":"synthetic-host","revision":9007199254740991,"preferences":` + prefsA + `}`)}
	answered(prefsHandler(t, workprefs.Open(last, "synthetic-host")), prefsRequest("9007199254740991", prefsB), nil)
	answered(prefsHandler(t, workprefs.Open(&prefsFaults{before: true}, "synthetic-host")), prefsRequest("0", prefsA), nil)
	answered(prefsHandler(t, workprefs.Open(&prefsFaults{after: true}, "synthetic-host")), prefsRequest("0", prefsA), nil)
	for _, code := range workPreferencesErrorCodes {
		if !seen[code] {
			t.Fatal("an error code of the document was never answered:", code)
		}
	}
}
