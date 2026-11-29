package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/control"
	"github.com/jochenrieger/aid/internal/work"
)

const controlsOrigin = "http://127.0.0.1:8123"

// The action the synthetic entry of controlsSample offers.
const controlsStart = `{"id":"en-one","action":"start","epoch":"e-synthetic","revision":7,"run_id":""}`

// syntheticControls records what reached the provider.
type syntheticControls struct {
	mu       sync.Mutex
	envelope control.Envelope
	err      error
	views    int
	actions  []control.Action
}

func (s *syntheticControls) View(context.Context) control.Envelope {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.views++
	return s.envelope
}

func (s *syntheticControls) Act(_ context.Context, action control.Action) (control.Envelope, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.actions = append(s.actions, action)
	return s.envelope, s.err
}

func (s *syntheticControls) reached() (views, acts int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.views, len(s.actions)
}

// controlsSample is an envelope inside the contract with every member used.
func controlsSample() control.Envelope {
	return control.Envelope{Schema: control.Schema, Availability: control.AvailabilityOK, Epoch: "e-synthetic", ObservedAt: "2026-10-13T12:00:00Z", Enrollments: []control.Entry{
		{ID: "en-one", RecordKey: "project:synthetic-one", SurfaceID: "dev", Label: "Synthetic one", Manager: control.ManagerCommand, State: control.StateStopped, Readiness: control.ReadinessUnchecked,
			Revision: 7, ChangedAt: "2026-10-13T11:59:00Z", CanStart: true, Phases: []control.Phase{{ID: control.PhaseCommand, Label: "Development server", State: control.StateStopped, Readiness: control.ReadinessUnchecked}}, Notes: []string{}},
		{ID: "en-two", RecordKey: "project:synthetic-two", SurfaceID: "full", Label: "Synthetic two", Manager: control.ManagerDDEV, State: control.StateRunning, Readiness: control.ReadinessReady,
			Reason: control.ReasonPartial, Message: control.Message(control.ReasonPartial), Revision: 3, RunID: "r-synthetic-1", ChangedAt: "2026-10-13T11:58:00Z", CanStop: true, URL: "https://synthetic-two.ddev.site/",
			Phases: []control.Phase{{ID: control.PhaseEnvironment, Label: "DDEV environment", State: control.StateRunning, Readiness: control.ReadinessReady},
				{ID: control.PhaseVite, Label: "Vite", State: control.StateFailed, Readiness: control.ReadinessFailed, Reason: control.ReasonStartFailed, Message: control.Message(control.ReasonStartFailed)}},
			Notes: []string{"Project hooks skipped"}},
	}}
}

// readCounter counts the reads of a request body.
type readCounter struct {
	source io.Reader
	reads  int
}

func (r *readCounter) Read(p []byte) (int, error) {
	r.reads++
	return r.source.Read(p)
}

// controlsPost sends an action with exactly the given headers.
func controlsPost(h *Handler, path, host string, headers [][2]string, body io.Reader) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "http://127.0.0.1:8123"+path, body)
	r.Host = host
	for _, header := range headers {
		r.Header.Add(header[0], header[1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func controlsHeaders(origin, token, media string) [][2]string {
	headers := [][2]string{}
	if origin != "" {
		headers = append(headers, [2]string{"Origin", origin})
	}
	if token != "" {
		headers = append(headers, [2]string{"Authorization", "Bearer " + token})
	}
	if media != "" {
		headers = append(headers, [2]string{"Content-Type", media})
	}
	return headers
}

func controlsDecoded(t *testing.T, w *httptest.ResponseRecorder) control.Envelope {
	t.Helper()
	var response controlsResponse
	decoder := json.NewDecoder(strings.NewReader(w.Body.String()))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&response); err != nil {
		t.Fatal("no envelope", w.Code, w.Body.String())
	}
	if response.SourceContext != nil && !work.ValidContext(*response.SourceContext) {
		t.Fatal("malformed proof")
	}
	return response.Envelope
}

func controlsSecure(w *httptest.ResponseRecorder) bool {
	return w.Header().Get("Cache-Control") == "no-store" && w.Header().Get("Content-Security-Policy") == expectedCSP && w.Header().Get("X-Content-Type-Options") == "nosniff" &&
		w.Header().Get("Access-Control-Allow-Origin") == "" && w.Header().Get("Content-Type") == "application/json; charset=utf-8" && !strings.Contains(w.Body.String(), syntheticToken)
}

func TestControlsReadNeedsTheBoundaryAndNeverActs(t *testing.T) {
	h, _ := newHandler(t)
	h.config.Work = work.New(work.Config{Fixture: "healthy", FixtureContext: fixtureSourceContext})
	provider := &syntheticControls{envelope: controlsSample()}
	h.config.Controls = provider
	_, schemas := workSchemas(t)
	const host = "127.0.0.1:8123"
	for _, c := range []struct {
		method, path, host, origin, token string
		code                              int
	}{
		{"GET", controlsPath, host, "", "", 401},
		{"GET", controlsPath, host, controlsOrigin, "wrong", 401},
		{"GET", controlsPath + "?token=" + syntheticToken, host, "", "", 401},
		{"GET", controlsPath, "localhost:8123", "", syntheticToken, 403},
		{"GET", controlsPath, "untrusted.invalid:8123", "", syntheticToken, 403},
		{"GET", controlsPath, host, "https://untrusted.invalid", syntheticToken, 403},
		{"GET", controlsPath, host, "null", syntheticToken, 403},
		{"GET", controlsPath + "?id=en-one&action=start", host, "", syntheticToken, 400},
		{"GET", controlsPath + "?", host, "", syntheticToken, 400},
		{"GET", controlsPath + "/", host, "", syntheticToken, 404},
		{"GET", controlsPath + "/en-one", host, "", syntheticToken, 404},
		{"PUT", controlsPath, host, controlsOrigin, syntheticToken, 405},
		{"DELETE", controlsPath, host, controlsOrigin, syntheticToken, 405},
		{"PATCH", controlsPath, host, controlsOrigin, syntheticToken, 405},
		{"HEAD", controlsPath, host, "", syntheticToken, 405},
		{"GET", controlsPath, host, controlsOrigin, syntheticToken, 200},
		{"GET", controlsPath, host, "", syntheticToken, 200},
	} {
		w := request(h, c.method, c.path, c.host, c.origin, c.token)
		if w.Code != c.code || !controlsSecure(w) {
			t.Fatal(c.method, c.path, c.host, c.origin, w.Code)
		}
		if c.code == 405 && w.Header().Get("Allow") != "GET, POST" {
			t.Fatal("refused method does not name both methods", c.method)
		}
		if c.code != 200 {
			continue
		}
		if envelope := controlsDecoded(t, w); !reflect.DeepEqual(envelope, controlsSample()) {
			t.Fatal("envelope changed on the way", w.Body.String())
		}
		var decoded any
		if json.Unmarshal(w.Body.Bytes(), &decoded) != nil {
			t.Fatal("invalid JSON")
		}
		if err := validateSchema(schemas["ControlsResponse"].(map[string]any), decoded, schemas, "ControlsResponse"); err != nil {
			t.Fatal(err)
		}
	}
	if views, acts := provider.reached(); views != 2 || acts != 0 {
		t.Fatal("a refused read reached the provider, or a read acted", views, acts)
	}
	duplicate := httptest.NewRequest("GET", "http://127.0.0.1:8123"+controlsPath, nil)
	duplicate.Header.Add("Authorization", "Bearer "+syntheticToken)
	duplicate.Header.Add("Authorization", "Bearer "+syntheticToken)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, duplicate)
	if views, _ := provider.reached(); w.Code != 401 || views != 2 {
		t.Fatal("duplicate auth accepted")
	}

	// Without a provider the status is an absent supervisor's.
	h.config.Controls = nil
	w = request(h, "GET", controlsPath, host, "", syntheticToken)
	envelope := controlsDecoded(t, w)
	if w.Code != 200 || envelope.Schema != control.Schema || envelope.Availability != control.AvailabilityUnavailable || envelope.Reason != control.ReasonSupervisorAbsent || envelope.Epoch != "" ||
		!strings.Contains(w.Body.String(), `"enrollments":[]`) {
		t.Fatal("status without a provider", w.Body.String())
	}
	var decoded any
	if json.Unmarshal(w.Body.Bytes(), &decoded) != nil {
		t.Fatal("invalid JSON")
	}
	if err := validateSchema(schemas["ControlsResponse"].(map[string]any), decoded, schemas, "ControlsResponse"); err != nil {
		t.Fatal(err)
	}
}

func TestControlsRefusedActionNeverReachesTheProvider(t *testing.T) {
	h, _ := newHandler(t)
	h.config.Work = work.New(work.Config{Fixture: "healthy", FixtureContext: fixtureSourceContext})
	provider := &syntheticControls{envelope: controlsSample()}
	h.config.Controls = provider
	const host, media = "127.0.0.1:8123", "application/json"
	accepted := controlsHeaders(controlsOrigin, syntheticToken, media)
	unreached := func(what string) {
		t.Helper()
		if views, acts := provider.reached(); views != 0 || acts != 0 {
			t.Fatal("a refused action reached the provider:", what, views, acts)
		}
	}

	// Refused by the boundary: no byte of the body is read.
	for _, c := range []struct {
		name, path, host string
		headers          [][2]string
		code             int
		reason           string
	}{
		{"no origin", controlsPath, host, controlsHeaders("", syntheticToken, media), 403, "origin-required"},
		{"foreign origin", controlsPath, host, controlsHeaders("https://untrusted.invalid", syntheticToken, media), 403, "unexpected-origin"},
		{"null origin", controlsPath, host, controlsHeaders("null", syntheticToken, media), 403, "unexpected-origin"},
		{"two origins", controlsPath, host, append(controlsHeaders(controlsOrigin, syntheticToken, media), [2]string{"Origin", controlsOrigin}), 403, "unexpected-origin"},
		{"foreign host", controlsPath, "untrusted.invalid:8123", accepted, 403, "unexpected-host"},
		{"localhost alias", controlsPath, "localhost:8123", accepted, 403, "unexpected-host"},
		{"no token", controlsPath, host, controlsHeaders(controlsOrigin, "", media), 401, "unauthorized"},
		{"wrong token", controlsPath, host, controlsHeaders(controlsOrigin, "wrong", media), 401, "unauthorized"},
		{"two tokens", controlsPath, host, append(controlsHeaders(controlsOrigin, syntheticToken, media), [2]string{"Authorization", "Bearer " + syntheticToken}), 401, "unauthorized"},
		{"token in the URL", controlsPath + "?token=" + syntheticToken, host, controlsHeaders(controlsOrigin, "", media), 401, "unauthorized"},
		{"query", controlsPath + "?id=en-one", host, accepted, 400, "bad-request"},
		{"empty query", controlsPath + "?", host, accepted, 400, "bad-request"},
		{"no content type", controlsPath, host, controlsHeaders(controlsOrigin, syntheticToken, ""), 415, "unsupported-media-type"},
		{"text", controlsPath, host, controlsHeaders(controlsOrigin, syntheticToken, "text/plain"), 415, "unsupported-media-type"},
		{"form", controlsPath, host, controlsHeaders(controlsOrigin, syntheticToken, "application/x-www-form-urlencoded"), 415, "unsupported-media-type"},
		{"other charset", controlsPath, host, controlsHeaders(controlsOrigin, syntheticToken, "application/json; charset=latin1"), 415, "unsupported-media-type"},
		{"two content types", controlsPath, host, append(controlsHeaders(controlsOrigin, syntheticToken, media), [2]string{"Content-Type", media}), 415, "unsupported-media-type"},
		{"other path", controlsPath + "/start", host, accepted, 404, "route-not-found"},
	} {
		body := &readCounter{source: strings.NewReader(controlsStart)}
		w := controlsPost(h, c.path, c.host, c.headers, body)
		if w.Code != c.code || !controlsSecure(w) || !strings.Contains(w.Body.String(), `"`+c.reason+`"`) {
			t.Fatal(c.name, w.Code, w.Body.String())
		}
		if body.reads != 0 {
			t.Fatal("the body of a refused request was read:", c.name)
		}
		unreached(c.name)
	}

	// Refused by the body.
	member := func(name, value string) string {
		members := map[string]string{"id": `"en-one"`, "action": `"start"`, "epoch": `"e-synthetic"`, "revision": `7`, "run_id": `""`}
		parts := []string{}
		for _, key := range []string{"id", "action", "epoch", "revision", "run_id"} {
			if key == name {
				if value == "" {
					continue
				}
				parts = append(parts, `"`+key+`":`+value)
				continue
			}
			parts = append(parts, `"`+key+`":`+members[key])
		}
		return "{" + strings.Join(parts, ",") + "}"
	}
	bodies := map[string]string{
		"empty":             "",
		"spaces":            "   ",
		"null":              "null",
		"array":             "[" + controlsStart + "]",
		"string":            `"start"`,
		"number":            "7",
		"empty object":      "{}",
		"unknown member":    strings.TrimSuffix(controlsStart, "}") + `,"command":"synthetic start"}`,
		"path member":       strings.TrimSuffix(controlsStart, "}") + `,"path":"/synthetic"}`,
		"duplicate member":  strings.TrimSuffix(controlsStart, "}") + `,"action":"stop"}`,
		"duplicate id":      `{"id":"en-two",` + strings.TrimPrefix(controlsStart, "{"),
		"second object":     controlsStart + " " + controlsStart,
		"trailing text":     controlsStart + "x",
		"trailing bracket":  controlsStart + "]",
		"unclosed":          strings.TrimSuffix(controlsStart, "}"),
		"invalid UTF-8":     strings.Replace(controlsStart, "en-one", "en-\xff", 1),
		"nested action":     `{"request":` + controlsStart + `}`,
		"action restart":    member("action", `"restart"`),
		"action uppercase":  member("action", `"Start"`),
		"action empty":      member("action", `""`),
		"action array":      member("action", `["start"]`),
		"action boolean":    member("action", `true`),
		"id empty":          member("id", `""`),
		"id uppercase":      member("id", `"EN-ONE"`),
		"id path":           member("id", `"../en-one"`),
		"id long":           member("id", `"`+strings.Repeat("a", 65)+`"`),
		"id number":         member("id", `1`),
		"id object":         member("id", `{"id":"en-one"}`),
		"epoch empty":       member("epoch", `""`),
		"epoch space":       member("epoch", `"e synthetic"`),
		"epoch number":      member("epoch", `3`),
		"run id slash":      member("run_id", `"r/1"`),
		"run id long":       member("run_id", `"`+strings.Repeat("r", 65)+`"`),
		"run id number":     member("run_id", `0`),
		"revision string":   member("revision", `"7"`),
		"revision fraction": member("revision", `7.0`),
		"revision exponent": member("revision", `7e0`),
		"revision negative": member("revision", `-1`),
		"revision zeros":    member("revision", `07`),
		"revision unsafe":   member("revision", `9007199254740992`),
		"revision huge":     member("revision", `18446744073709551616`),
		"revision boolean":  member("revision", `true`),
		"revision array":    member("revision", `[7]`),
	}
	for _, name := range []string{"id", "action", "epoch", "revision", "run_id"} {
		bodies["missing "+name] = member(name, "")
		bodies["null "+name] = member(name, "null")
	}
	for name, body := range bodies {
		w := controlsPost(h, controlsPath, host, accepted, strings.NewReader(body))
		if w.Code != 400 || !controlsSecure(w) || strings.TrimSpace(w.Body.String()) != `{"error":"bad-request"}` {
			t.Fatal(name, w.Code, w.Body.String())
		}
		unreached(name)
	}

	// Refused by the size, declared or not.
	large := controlsStart + strings.Repeat(" ", ControlsBodyLimit+1-len(controlsStart))
	if w := controlsPost(h, controlsPath, host, accepted, strings.NewReader(large)); w.Code != 413 || !strings.Contains(w.Body.String(), `"body-limit"`) {
		t.Fatal("declared size", w.Code)
	}
	undeclared := &readCounter{source: strings.NewReader(large)}
	if w := controlsPost(h, controlsPath, host, accepted, undeclared); w.Code != 413 || undeclared.reads == 0 {
		t.Fatal("undeclared size", w.Code)
	}
	unreached("size")

	// The same body at the limit is an action, exactly as sent.
	atLimit := controlsStart + strings.Repeat(" ", ControlsBodyLimit-len(controlsStart))
	if w := controlsPost(h, controlsPath, host, accepted, strings.NewReader(atLimit)); w.Code != 200 {
		t.Fatal("action at the limit", w.Code, w.Body.String())
	}
	if w := controlsPost(h, controlsPath, host, controlsHeaders(controlsOrigin, syntheticToken, "application/json; charset=UTF-8"), strings.NewReader(" "+member("run_id", `"r-1"`)+"\n")); w.Code != 200 {
		t.Fatal("action with a charset", w.Code)
	}
	want := []control.Action{{ID: "en-one", Action: control.ActionStart, Epoch: "e-synthetic", Revision: 7}, {ID: "en-one", Action: control.ActionStart, Epoch: "e-synthetic", Revision: 7, RunID: "r-1"}}
	if views, _ := provider.reached(); views != 0 || !reflect.DeepEqual(provider.actions, want) {
		t.Fatal("the provider did not get the action as sent", provider.actions)
	}
}

func TestControlsActionAnswersAndRefusals(t *testing.T) {
	h, _ := newHandler(t)
	h.config.Work = work.New(work.Config{Fixture: "healthy", FixtureContext: fixtureSourceContext})
	_, schemas := workSchemas(t)
	const private = "/synthetic/private/path TOKEN=synthetic raw manager output"
	broken := controlsSample()
	broken.Enrollments[0].Message = private
	gone := control.Envelope{Schema: control.Schema, Availability: control.AvailabilityUnavailable, Reason: control.ReasonSupervisorBusy, ObservedAt: "2026-10-13T12:00:00Z"}
	for _, c := range []struct {
		name     string
		provider control.Provider
		code     int
		reason   string
	}{
		{"accepted", &syntheticControls{envelope: controlsSample()}, 200, ""},
		{"conflict", &syntheticControls{envelope: controlsSample(), err: &control.Error{Code: control.CodeConflict, Reason: control.ReasonStaleRequest, Message: private}}, 409, ""},
		{"conflict, wrapped", &syntheticControls{envelope: controlsSample(), err: fmt.Errorf("%s: %w", private, &control.Error{Code: control.CodeConflict, Reason: control.ReasonBusy})}, 409, ""},
		{"conflict while unavailable", &syntheticControls{envelope: gone, err: &control.Error{Code: control.CodeConflict, Reason: control.ReasonStaleRequest}}, 409, ""},
		{"invalid", &syntheticControls{envelope: controlsSample(), err: &control.Error{Code: control.CodeInvalid, Reason: control.ReasonInvalidRequest, Message: private}}, 400, control.ReasonInvalidRequest},
		{"invalid, foreign reason", &syntheticControls{err: &control.Error{Code: control.CodeInvalid, Reason: private}}, 400, control.ReasonInvalidRequest},
		{"not found", &syntheticControls{envelope: controlsSample(), err: &control.Error{Code: control.CodeNotFound, Reason: control.ReasonUnknownEnrollment}}, 404, control.ReasonUnknownEnrollment},
		{"not found, foreign reason", &syntheticControls{err: &control.Error{Code: control.CodeNotFound, Reason: private}}, 404, control.ReasonUnknownEnrollment},
		{"unavailable", &syntheticControls{envelope: gone, err: &control.Error{Code: control.CodeUnavailable, Reason: control.ReasonSupervisorBusy, Message: private}}, 503, control.ReasonSupervisorBusy},
		{"unavailable, entry reason", &syntheticControls{err: &control.Error{Code: control.CodeUnavailable, Reason: control.ReasonPersistFailed}}, 503, control.ReasonPersistFailed},
		{"unavailable, foreign reason", &syntheticControls{err: &control.Error{Code: control.CodeUnavailable, Reason: private}}, 503, control.ReasonSupervisorError},
		{"unknown code", &syntheticControls{envelope: controlsSample(), err: &control.Error{Code: "panic", Reason: control.ReasonBusy, Message: private}}, 503, control.ReasonSupervisorError},
		{"another error", &syntheticControls{envelope: controlsSample(), err: errors.New(private)}, 503, control.ReasonSupervisorError},
		{"typed nil error", &syntheticControls{envelope: controlsSample(), err: (*control.Error)(nil)}, 503, control.ReasonSupervisorError},
		{"accepted outside the contract", &syntheticControls{envelope: broken}, 503, control.ReasonSupervisorError},
		{"conflict outside the contract", &syntheticControls{envelope: broken, err: &control.Error{Code: control.CodeConflict, Reason: control.ReasonStaleRequest}}, 503, control.ReasonSupervisorError},
		{"no envelope", &syntheticControls{}, 503, control.ReasonSupervisorError},
		{"no provider", nil, 503, control.ReasonSupervisorAbsent},
	} {
		h.config.Controls = c.provider
		w := controlsPost(h, controlsPath, "127.0.0.1:8123", controlsHeaders(controlsOrigin, syntheticToken, "application/json"), strings.NewReader(controlsStart))
		if w.Code != c.code || !controlsSecure(w) || strings.Contains(w.Body.String(), "synthetic/private") || strings.Contains(w.Body.String(), "raw manager") {
			t.Fatal(c.name, w.Code, w.Body.String())
		}
		var decoded any
		if json.Unmarshal(w.Body.Bytes(), &decoded) != nil {
			t.Fatal(c.name, "invalid JSON")
		}
		if c.reason == "" {
			envelope := controlsDecoded(t, w)
			if envelope.Schema != control.Schema || envelope.Enrollments == nil {
				t.Fatal(c.name, "no current envelope", w.Body.String())
			}
			if err := validateSchema(schemas["ControlsResponse"].(map[string]any), decoded, schemas, c.name); err != nil {
				t.Fatal(err)
			}
		} else {
			if !reflect.DeepEqual(decoded, map[string]any{"error": c.reason, "message": control.Message(c.reason)}) || control.Message(c.reason) == "" {
				t.Fatal(c.name, w.Body.String())
			}
			if err := validateSchema(schemas["ControlsError"].(map[string]any), decoded, schemas, c.name); err != nil {
				t.Fatal(err)
			}
		}
		if provider, ok := c.provider.(*syntheticControls); ok {
			if views, acts := provider.reached(); views != 0 || acts != 1 {
				t.Fatal(c.name, "the action was not forwarded exactly once", views, acts)
			}
		}
	}
}

func TestControlsEnvelopeOutsideTheContractIsNeverServed(t *testing.T) {
	h, _ := newHandler(t)
	h.config.Work = work.New(work.Config{Fixture: "healthy", FixtureContext: fixtureSourceContext})
	const private = "/synthetic/private/path"
	entry := func(change func(*control.Entry)) func(*control.Envelope) {
		return func(e *control.Envelope) { change(&e.Enrollments[1]) }
	}
	phase := func(change func(*control.Phase)) func(*control.Envelope) {
		return func(e *control.Envelope) { change(&e.Enrollments[1].Phases[1]) }
	}
	for name, change := range map[string]func(*control.Envelope){
		"schema":          func(e *control.Envelope) { e.Schema = "aid.controls/v2" },
		"availability":    func(e *control.Envelope) { e.Availability = "degraded" },
		"reason while ok": func(e *control.Envelope) { e.Reason = control.ReasonSupervisorBusy },
		"no epoch":        func(e *control.Envelope) { e.Epoch = "" },
		"epoch":           func(e *control.Envelope) { e.Epoch = private },
		"observed at":     func(e *control.Envelope) { e.ObservedAt = "yesterday" },
		"unavailable, entries": func(e *control.Envelope) {
			e.Availability, e.Reason, e.Epoch = control.AvailabilityUnavailable, control.ReasonSupervisorBusy, ""
		},
		"unavailable, epoch": func(e *control.Envelope) {
			e.Availability, e.Reason, e.Enrollments = control.AvailabilityUnavailable, control.ReasonSupervisorBusy, nil
		},
		"unavailable, reason": func(e *control.Envelope) {
			*e = control.Envelope{Schema: control.Schema, Availability: control.AvailabilityUnavailable, Reason: private, ObservedAt: e.ObservedAt}
		},
		"unavailable, no cause": func(e *control.Envelope) {
			*e = control.Envelope{Schema: control.Schema, Availability: control.AvailabilityUnavailable, ObservedAt: e.ObservedAt}
		},
		"too many": func(e *control.Envelope) {
			for i := 0; len(e.Enrollments) <= control.MaxEnrollments; i++ {
				next := e.Enrollments[1]
				next.ID = fmt.Sprintf("en-two-%02d", i)
				e.Enrollments = append(e.Enrollments, next)
			}
		},
		"unsorted":      func(e *control.Envelope) { e.Enrollments[0], e.Enrollments[1] = e.Enrollments[1], e.Enrollments[0] },
		"repeated id":   entry(func(e *control.Entry) { e.ID = "en-one" }),
		"id":            entry(func(e *control.Entry) { e.ID = "EN two" }),
		"no record key": entry(func(e *control.Entry) { e.RecordKey = "" }),
		"record key":    entry(func(e *control.Entry) { e.RecordKey = strings.Repeat("k", controlsKeyLimit+1) }),
		"surface":       entry(func(e *control.Entry) { e.SurfaceID = "" }),
		"label":         entry(func(e *control.Entry) { e.Label = strings.Repeat("l", controlsTextLimit+1) }),
		"label control": entry(func(e *control.Entry) { e.Label = "Synthetic\ntwo" }),
		"label UTF-8":   entry(func(e *control.Entry) { e.Label = "Synthetic \xff" }),
		"manager":       entry(func(e *control.Entry) { e.Manager = "docker" }),
		"state":         entry(func(e *control.Entry) { e.State = "paused" }),
		"readiness":     entry(func(e *control.Entry) { e.Readiness = "" }),
		"reason":        entry(func(e *control.Entry) { e.Reason, e.Message = "exit status 1", "" }),
		"envelope reason": entry(func(e *control.Entry) {
			e.Reason, e.Message = control.ReasonSupervisorBusy, control.Message(control.ReasonSupervisorBusy)
		}),
		"message":           entry(func(e *control.Entry) { e.Message = private }),
		"message, no cause": entry(func(e *control.Entry) { e.Reason, e.Message = "", private }),
		"other message":     entry(func(e *control.Entry) { e.Message = control.Message(control.ReasonExited) }),
		"revision":          entry(func(e *control.Entry) { e.Revision = controlsMaxRevision + 1 }),
		"run id":            entry(func(e *control.Entry) { e.RunID = private }),
		"changed at":        entry(func(e *control.Entry) { e.ChangedAt = "" }),
		"URL scheme":        entry(func(e *control.Entry) { e.URL = "file:///synthetic/private/path" }),
		"URL script":        entry(func(e *control.Entry) { e.URL = "javascript:alert(1)" }),
		"URL credentials":   entry(func(e *control.Entry) { e.URL = "http://user:synthetic@127.0.0.1:3110/" }),
		"URL without host":  entry(func(e *control.Entry) { e.URL = "http:///synthetic" }),
		"URL relative":      entry(func(e *control.Entry) { e.URL = "/synthetic" }),
		"URL long":          entry(func(e *control.Entry) { e.URL = "http://127.0.0.1/" + strings.Repeat("a", controlsURLLimit) }),
		"too many phases":   entry(func(e *control.Entry) { e.Phases = append(e.Phases, e.Phases[0], e.Phases[0], e.Phases[0]) }),
		"too many notes":    entry(func(e *control.Entry) { e.Notes = []string{"a", "b", "c", "d", "e"} }),
		"note":              entry(func(e *control.Entry) { e.Notes = []string{strings.Repeat("n", controlsTextLimit+1)} }),
		"empty note":        entry(func(e *control.Entry) { e.Notes = []string{""} }),
		"note control":      entry(func(e *control.Entry) { e.Notes = []string{"a\x00b"} }),
		"phase id":          phase(func(p *control.Phase) { p.ID = "hooks" }),
		"phase label":       phase(func(p *control.Phase) { p.Label = strings.Repeat("l", controlsTextLimit+1) }),
		"phase state":       phase(func(p *control.Phase) { p.State = "" }),
		"phase readiness":   phase(func(p *control.Phase) { p.Readiness = "green" }),
		"phase reason":      phase(func(p *control.Phase) { p.Reason = private }),
		"phase message":     phase(func(p *control.Phase) { p.Message = private }),
	} {
		provider := &syntheticControls{envelope: controlsSample()}
		change(&provider.envelope)
		h.config.Controls = provider
		w := request(h, "GET", controlsPath, "127.0.0.1:8123", "", syntheticToken)
		envelope := controlsDecoded(t, w)
		if w.Code != 200 || envelope.Availability != control.AvailabilityUnavailable || envelope.Reason != control.ReasonSupervisorError || envelope.Epoch != "" || len(envelope.Enrollments) != 0 ||
			!strings.Contains(w.Body.String(), `"enrollments":[]`) || strings.Contains(w.Body.String(), "synthetic") {
			t.Fatal("served outside the contract:", name, w.Body.String())
		}
		if _, err := time.Parse(time.RFC3339, envelope.ObservedAt); err != nil {
			t.Fatal(name, "no time of the answer")
		}
		if w := controlsPost(h, controlsPath, "127.0.0.1:8123", controlsHeaders(controlsOrigin, syntheticToken, "application/json"), strings.NewReader(controlsStart)); w.Code != 503 || strings.Contains(w.Body.String(), "synthetic") {
			t.Fatal("action answered outside the contract:", name, w.Code, w.Body.String())
		}
	}

	// Absent collections are served as arrays, and the provider's own slices
	// stay as they are.
	provider := &syntheticControls{envelope: controlsSample()}
	provider.envelope.Enrollments[0].Phases, provider.envelope.Enrollments[0].Notes = nil, nil
	h.config.Controls = provider
	w := request(h, "GET", controlsPath, "127.0.0.1:8123", "", syntheticToken)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"phases":[],"notes":[]`) || provider.envelope.Enrollments[0].Phases != nil {
		t.Fatal("absent collections", w.Body.String())
	}
	// An owned server whose endpoint answers without being proven its own is
	// served as it is: running, readiness unchecked, no address, Stop offered.
	unattributed := &provider.envelope.Enrollments[1]
	unattributed.Readiness, unattributed.URL, unattributed.Reason, unattributed.Message = control.ReadinessUnchecked, "", control.ReasonEndpointUnattributed, control.Message(control.ReasonEndpointUnattributed)
	unattributed.Phases[1] = control.Phase{ID: control.PhaseVite, Label: "Vite", State: control.StateRunning, Readiness: control.ReadinessUnchecked, Reason: control.ReasonEndpointUnattributed, Message: control.Message(control.ReasonEndpointUnattributed)}
	w = request(h, "GET", controlsPath, "127.0.0.1:8123", "", syntheticToken)
	if served := controlsDecoded(t, w); w.Code != 200 || len(served.Enrollments) != 2 || !reflect.DeepEqual(served.Enrollments[1], *unattributed) || !served.Enrollments[1].CanStop ||
		served.Enrollments[1].State != control.StateRunning || !strings.Contains(w.Body.String(), `"reason":"endpoint_unattributed"`) {
		t.Fatal("unattributed endpoint", w.Body.String())
	}
	// A declared command that is still starting offers Stop, and the other
	// surface of its project says why it cannot start. Both are served as
	// they are.
	starting, sibling := &provider.envelope.Enrollments[0], &provider.envelope.Enrollments[1]
	starting.Manager, starting.State, starting.Readiness, starting.Reason, starting.Message, starting.CanStart, starting.CanStop, starting.URL = control.ManagerCommand, control.StateStarting, control.ReadinessChecking, "", "", false, true, ""
	starting.Phases = []control.Phase{{ID: control.PhaseCommand, Label: "Local server", State: control.StateStarting, Readiness: control.ReadinessChecking}}
	starting.Notes = []string{}
	sibling.Manager, sibling.State, sibling.Readiness, sibling.Reason, sibling.Message, sibling.CanStart, sibling.CanStop, sibling.URL, sibling.RunID = control.ManagerCommand, control.StateStopped, control.ReadinessUnchecked, control.ReasonRootBusy, control.Message(control.ReasonRootBusy), false, false, "", ""
	sibling.Phases = []control.Phase{{ID: control.PhaseCommand, Label: "Local server", State: control.StateStopped, Readiness: control.ReadinessUnchecked, Reason: control.ReasonSourceUnavailable, Message: control.Message(control.ReasonSourceUnavailable)}}
	w = request(h, "GET", controlsPath, "127.0.0.1:8123", "", syntheticToken)
	if served := controlsDecoded(t, w); w.Code != 200 || len(served.Enrollments) != 2 || !reflect.DeepEqual(served.Enrollments[0], *starting) || !reflect.DeepEqual(served.Enrollments[1], *sibling) {
		t.Fatal("declared command entries", w.Code, w.Body.String())
	}
	// A prepared Ghost server is a phase of the closed vocabulary: served as
	// it is, beside the other entries, never a failed envelope.
	provider.envelope = controlsSample()
	ghost := &provider.envelope.Enrollments[1]
	ghost.Phases[1] = control.Phase{ID: control.PhaseGhost, Label: "Ghost server", State: control.StateStarting, Readiness: control.ReadinessChecking}
	w = request(h, "GET", controlsPath, "127.0.0.1:8123", "", syntheticToken)
	if served := controlsDecoded(t, w); w.Code != 200 || served.Availability != control.AvailabilityOK || len(served.Enrollments) != 2 || !reflect.DeepEqual(served.Enrollments[1], *ghost) ||
		!strings.Contains(w.Body.String(), `"id":"ghost"`) {
		t.Fatal("ghost phase", w.Code, w.Body.String())
	}
	provider.envelope = control.Envelope{Schema: control.Schema, Availability: control.AvailabilityOK, Epoch: "e-synthetic", ObservedAt: "2026-10-13T12:00:00Z"}
	if w := request(h, "GET", controlsPath, "127.0.0.1:8123", "", syntheticToken); w.Code != 200 || !strings.Contains(w.Body.String(), `"availability":"ok"`) || !strings.Contains(w.Body.String(), `"enrollments":[]`) {
		t.Fatal("no enrollment", w.Body.String())
	}

	// The response bound of every route holds.
	provider.envelope = controlsSample()
	h.config.MaxResponseBytes = 200
	if w := request(h, "GET", controlsPath, "127.0.0.1:8123", "", syntheticToken); w.Code != 503 || !strings.Contains(w.Body.String(), `"response-limit"`) {
		t.Fatal("response limit bypassed", w.Code)
	}
	if w := controlsPost(h, controlsPath, "127.0.0.1:8123", controlsHeaders(controlsOrigin, syntheticToken, "application/json"), strings.NewReader(controlsStart)); w.Code != 503 || !strings.Contains(w.Body.String(), `"response-limit"`) {
		t.Fatal("response limit bypassed by an action", w.Code)
	}
}

// Many tabs send the same action at once: one is accepted, every other one
// is a conflict that carries the current state, and a replay stays one.
func TestControlsConcurrentAndStaleActionsConflictWithTheCurrentEnvelope(t *testing.T) {
	h, _ := newHandler(t)
	h.config.Work = work.New(work.Config{Fixture: "healthy", FixtureContext: fixtureSourceContext})
	fixture := control.NewFixture([]control.Entry{{ID: "en-one", RecordKey: "project:synthetic-one", SurfaceID: "dev", Label: "Synthetic one", Manager: control.ManagerCommand, ChangedAt: "2026-10-13T11:59:00Z"}})
	fixture.SettleAfter(time.Hour)
	fixture.SetSourceContext(fixtureSourceContext)
	h.config.Controls = fixture
	_, schemas := workSchemas(t)
	headers := controlsHeaders(controlsOrigin, syntheticToken, "application/json")
	shown := controlsDecoded(t, request(h, "GET", controlsPath, "127.0.0.1:8123", "", syntheticToken))
	if len(shown.Enrollments) != 1 || !shown.Enrollments[0].CanStart || shown.Enrollments[0].State != control.StateStopped {
		t.Fatal("fixture entry", shown)
	}
	action := func(name string, entry control.Entry, epoch string) string {
		data, err := json.Marshal(control.Action{ID: entry.ID, Action: name, Epoch: epoch, Revision: entry.Revision, RunID: entry.RunID})
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	start := action(control.ActionStart, shown.Enrollments[0], shown.Epoch)

	const tabs = 24
	answers := make([]*httptest.ResponseRecorder, tabs)
	var wait sync.WaitGroup
	begin := make(chan struct{})
	for i := range answers {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-begin
			answers[i] = controlsPost(h, controlsPath, "127.0.0.1:8123", headers, strings.NewReader(start))
		}()
	}
	close(begin)
	wait.Wait()
	accepted := 0
	var current control.Entry
	for _, w := range answers {
		if w.Code != http.StatusOK && w.Code != http.StatusConflict {
			t.Fatal("answer", w.Code, w.Body.String())
		}
		if w.Code == http.StatusOK {
			accepted++
		}
		envelope := controlsDecoded(t, w)
		var decoded any
		if json.Unmarshal(w.Body.Bytes(), &decoded) != nil || validateSchema(schemas["ControlsResponse"].(map[string]any), decoded, schemas, "ControlsResponse") != nil {
			t.Fatal("answer outside the document", w.Body.String())
		}
		// Accepted or not, every tab sees the one run that was started.
		if len(envelope.Enrollments) != 1 || envelope.Enrollments[0].State != control.StateStarting || envelope.Enrollments[0].Revision != shown.Enrollments[0].Revision+1 ||
			envelope.Enrollments[0].RunID == "" || envelope.Enrollments[0].CanStart || envelope.Enrollments[0].CanStop {
			t.Fatal("not the current state", w.Code, w.Body.String())
		}
		if current.ID != "" && current.RunID != envelope.Enrollments[0].RunID {
			t.Fatal("more than one run")
		}
		current = envelope.Enrollments[0]
	}
	if accepted != 1 {
		t.Fatal("accepted actions:", accepted)
	}

	// A replay, another epoch, an action that is not offered now and an
	// unknown server.
	for name, c := range map[string]struct {
		body string
		code int
	}{
		"replay":        {start, 409},
		"other epoch":   {action(control.ActionStart, current, "e-other"), 409},
		"other run":     {strings.Replace(action(control.ActionStop, current, shown.Epoch), current.RunID, "r-other", 1), 409},
		"not permitted": {action(control.ActionStop, current, shown.Epoch), 409},
		"unknown":       {strings.Replace(action(control.ActionStop, current, shown.Epoch), "en-one", "en-none", 1), 404},
	} {
		w := controlsPost(h, controlsPath, "127.0.0.1:8123", headers, strings.NewReader(c.body))
		if w.Code != c.code {
			t.Fatal(name, w.Code, w.Body.String())
		}
		if c.code == 409 {
			if envelope := controlsDecoded(t, w); len(envelope.Enrollments) != 1 || !reflect.DeepEqual(envelope.Enrollments[0], current) {
				t.Fatal(name, "conflict without the current state", w.Body.String())
			}
		}
	}
	// A lost supervisor refuses the action and offers nothing.
	fixture.SetUnavailable(control.ReasonSupervisorAbsent)
	if w := controlsPost(h, controlsPath, "127.0.0.1:8123", headers, strings.NewReader(start)); w.Code != 503 || !strings.Contains(w.Body.String(), `"supervisor_absent"`) {
		t.Fatal("lost supervisor", w.Code, w.Body.String())
	}
	if envelope := controlsDecoded(t, request(h, "GET", controlsPath, "127.0.0.1:8123", "", syntheticToken)); envelope.Availability != control.AvailabilityUnavailable || len(envelope.Enrollments) != 0 {
		t.Fatal("lost supervisor still offers servers")
	}
}

func TestOpenAPIControlsRouteAndVocabulary(t *testing.T) {
	paths, schemas := workSchemas(t)
	for name, wanted := range map[string][]string{
		"ControlsAvailability": controlsAvailabilities, "ControlsManager": controlsManagers, "ControlsState": controlsStates, "ControlsReadiness": controlsReadiness,
		"ControlsPhaseID": controlsPhases, "ControlsAction": controlsActions, "ControlsEnvelopeReason": append([]string{""}, controlsEnvelopeReasons...),
		"ControlsReason": append([]string{""}, controlsEntryReasons...), "ControlsErrorCode": append(append([]string{}, controlsEnvelopeReasons...), controlsEntryReasons...),
	} {
		if !reflect.DeepEqual(schemas[name].(map[string]any)["enum"], enumValues(wanted)) {
			t.Fatal("enum drift", name)
		}
	}
	// Every code has its fixed sentence, and no sentence is longer than the
	// document says.
	limit := int(schemas["ControlsEntry"].(map[string]any)["properties"].(map[string]any)["message"].(map[string]any)["maxLength"].(float64))
	for _, reason := range append(append([]string{}, controlsEnvelopeReasons...), controlsEntryReasons...) {
		if message := control.Message(reason); message == "" || len(message) > limit {
			t.Fatal("reason without a bounded sentence", reason)
		}
	}
	for name, wanted := range map[string]float64{"ControlsResponse.enrollments": control.MaxEnrollments, "ControlsEntry.phases": control.MaxPhases, "ControlsEntry.notes": control.MaxNotes} {
		schema, member, _ := strings.Cut(name, ".")
		if schemas[schema].(map[string]any)["properties"].(map[string]any)[member].(map[string]any)["maxItems"] != wanted {
			t.Fatal("bound drift", name)
		}
	}
	route := paths[controlsPath].(map[string]any)
	schemaOf := func(operation map[string]any, code string) any {
		return operation["responses"].(map[string]any)[code].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["$ref"]
	}
	get, post := route["get"].(map[string]any), route["post"].(map[string]any)
	if len(route) != 2 || schemaOf(get, "200") != "#/components/schemas/ControlsResponse" || get["requestBody"] != nil ||
		post["requestBody"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["$ref"] != "#/components/schemas/ControlsActionRequest" ||
		post["requestBody"].(map[string]any)["required"] != true {
		t.Fatal("local server route drift")
	}
	for code, name := range map[string]string{"200": "ControlsResponse", "409": "ControlsResponse", "404": "ControlsError"} {
		if schemaOf(post, code) != "#/components/schemas/"+name {
			t.Fatal("local server answer drift", code)
		}
	}
	for _, code := range []string{"400", "401", "403", "405", "413", "415", "503"} {
		if post["responses"].(map[string]any)[code] == nil {
			t.Fatal("undocumented refusal", code)
		}
	}
	request := schemas["ControlsActionRequest"].(map[string]any)
	if request["additionalProperties"] != false || !reflect.DeepEqual(request["required"], []any{"id", "action", "epoch", "revision", "run_id"}) || len(request["properties"].(map[string]any)) != 5 {
		t.Fatal("action request drift")
	}
	var sent any
	if json.Unmarshal([]byte(controlsStart), &sent) != nil {
		t.Fatal("invalid sample")
	}
	if err := validateSchema(request, sent, schemas, "ControlsActionRequest"); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`{}`, `{"id":"en-one","action":"restart","epoch":"e-synthetic","revision":7,"run_id":""}`, `{"id":"en-one","action":"start","epoch":"","revision":7,"run_id":""}`,
		`{"id":"en-one","action":"start","epoch":"e-synthetic","revision":-1,"run_id":""}`, strings.TrimSuffix(controlsStart, "}") + `,"command":"synthetic"}`} {
		var refused any
		if json.Unmarshal([]byte(body), &refused) != nil || validateSchema(request, refused, schemas, "ControlsActionRequest") == nil {
			t.Fatal("the document accepts a refused action", body)
		}
	}
}

func (s *syntheticControls) ViewBound(ctx context.Context, expected string) (control.Envelope, string) {
	if expected != fixtureSourceContext {
		return controlsUnavailable(control.ReasonSourceUnavailable), ""
	}
	return s.View(ctx), fixtureSourceContext
}
func (s *syntheticControls) ActBound(ctx context.Context, expected string, action control.Action) (control.Envelope, string, error) {
	if expected != fixtureSourceContext {
		return controlsUnavailable(control.ReasonSourceUnavailable), "", &control.Error{Code: control.CodeUnavailable, Reason: control.ReasonSourceUnavailable, Message: control.Message(control.ReasonSourceUnavailable)}
	}
	e, err := s.Act(ctx, action)
	return e, fixtureSourceContext, err
}

// A deliberately old provider proves no source and must never be called by HTTP.
type unboundControls struct {
	envelope    control.Envelope
	views, acts int
}

func (s *unboundControls) View(context.Context) control.Envelope { s.views++; return s.envelope }
func (s *unboundControls) Act(context.Context, control.Action) (control.Envelope, error) {
	s.acts++
	return s.envelope, nil
}

type sourceWork struct {
	syntheticWork
	proof  string
	proved bool
	checks int
}

func (s *sourceWork) SourceContext() (string, bool) { s.checks++; return s.proof, s.proved }

type sourceControls struct {
	syntheticControls
	proof    string
	after    func()
	observed []string
}

func (s *sourceControls) ViewBound(ctx context.Context, expected string) (control.Envelope, string) {
	s.observed = append(s.observed, expected)
	e := s.View(ctx)
	if s.after != nil {
		s.after()
	}
	return e, s.proof
}
func (s *sourceControls) ActBound(ctx context.Context, expected string, a control.Action) (control.Envelope, string, error) {
	s.observed = append(s.observed, expected)
	e, err := s.Act(ctx, a)
	if s.after != nil {
		s.after()
	}
	return e, s.proof, err
}
func TestControlsRequireActualFreshWorkAndIndependentlyBoundPeer(t *testing.T) {
	for _, mode := range []string{"matching", "unproved-work", "wrong-peer", "missing-peer-proof", "work-changed-during-read", "work-changed-during-action"} {
		t.Run(mode, func(t *testing.T) {
			h, _ := newHandler(t)
			reader := &sourceWork{proof: fixtureSourceContext, proved: true}
			peer := &sourceControls{syntheticControls: syntheticControls{envelope: controlsSample()}, proof: fixtureSourceContext}
			h.config.Work = reader
			h.config.Controls = peer
			switch mode {
			case "unproved-work":
				reader.proved = false
			case "wrong-peer":
				peer.proof = strings.Repeat("a", 64)
			case "missing-peer-proof":
				peer.proof = ""
			case "work-changed-during-read":
				peer.after = func() { reader.proved = false }
			}
			view := request(h, "GET", controlsPath, "127.0.0.1:8123", "", syntheticToken)
			var reply controlsResponse
			if err := json.Unmarshal(view.Body.Bytes(), &reply); err != nil {
				t.Fatal(err)
			}
			matching := mode == "matching" || mode == "work-changed-during-action"
			if matching {
				if reply.SourceContext == nil || *reply.SourceContext != fixtureSourceContext || reply.Availability != control.AvailabilityOK {
					t.Fatal(reply)
				}
			} else if reply.SourceContext != nil || reply.Availability != control.AvailabilityUnavailable || reply.Epoch != "" || len(reply.Enrollments) != 0 {
				t.Fatal("unproved controls exposed", reply)
			}
			if mode == "work-changed-during-action" {
				peer.after = func() { reader.proof = strings.Repeat("b", 64) }
			}
			posted := controlsPost(h, controlsPath, "127.0.0.1:8123", controlsHeaders(controlsOrigin, syntheticToken, "application/json"), strings.NewReader(controlsStart))
			if mode == "matching" {
				if posted.Code != 200 || !strings.Contains(posted.Body.String(), `"sourceContext":"`+fixtureSourceContext+`"`) {
					t.Fatal(posted.Code, posted.Body.String())
				}
			} else if posted.Code != 503 {
				t.Fatal("unproved action accepted", posted.Code, posted.Body.String())
			}
			if mode == "unproved-work" || mode == "work-changed-during-read" {
				if len(peer.actions) != 0 {
					t.Fatal("unproved Work reached mutation")
				}
			}
			for _, expected := range peer.observed {
				if expected != fixtureSourceContext {
					t.Fatal("browser/unbound value used as source proof")
				}
			}
		})
	}
}

type controlDeadlineRecorder struct {
	*httptest.ResponseRecorder
	deadline time.Time
}

func (r *controlDeadlineRecorder) SetWriteDeadline(deadline time.Time) error {
	r.deadline = deadline
	return nil
}

func TestControlActionHasTimeForSupervisorExchange(t *testing.T) {
	h, _ := newHandler(t)
	h.config.Work = &sourceWork{proof: fixtureSourceContext, proved: true}
	h.config.Controls = &sourceControls{syntheticControls: syntheticControls{envelope: controlsSample()}, proof: fixtureSourceContext}
	w := &controlDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	req := httptest.NewRequest("POST", controlsOrigin+controlsPath, strings.NewReader(controlsStart))
	for _, header := range controlsHeaders(controlsOrigin, syntheticToken, "application/json") {
		req.Header.Set(header[0], header[1])
	}
	earliest := time.Now().Add(control.ActionExchangeTimeout)
	h.ServeHTTP(w, req)
	if w.Code != 200 || !w.deadline.After(earliest) {
		t.Fatalf("action response %d, write deadline %s", w.Code, w.deadline)
	}
}
