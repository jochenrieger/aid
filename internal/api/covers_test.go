package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jochenrieger/aid/internal/control"
	"github.com/jochenrieger/aid/internal/covers"
	"github.com/jochenrieger/aid/internal/work"
)

func coversPicture(t *testing.T, width, height int) string {
	t.Helper()
	var out bytes.Buffer
	if err := jpeg.Encode(&out, image.NewRGBA(image.Rect(0, 0, width, height)), nil); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(out.Bytes())
}

// coversHandler serves thumbnails kept in memory for two synthetic projects,
// one with a running server.
func coversHandler(t *testing.T, take func(context.Context, string) ([]byte, error)) *Handler {
	t.Helper()
	h, _ := newHandler(t)
	h.config.Covers = covers.New(covers.Config{HostID: "synthetic-host", Take: take, Browser: func() bool { return true },
		Projects: func() ([]covers.Project, bool) {
			return []covers.Project{{ID: "alpha"}, {ID: "beta"}}, true
		},
		Servers: func(context.Context) []covers.Server {
			return []covers.Server{{ID: "en-one", ProjectID: "alpha", Address: "http://127.0.0.1:4310/"}}
		}})
	t.Cleanup(h.config.Covers.Close)
	return h
}

func coversChange(h *Handler, body string) *httptest.ResponseRecorder {
	return controlsPost(h, coversPath, "127.0.0.1:8123", controlsHeaders(controlsOrigin, syntheticToken, "application/json"), strings.NewReader(body))
}

func coversDecoded(t *testing.T, w *httptest.ResponseRecorder) coversResponse {
	t.Helper()
	var response coversResponse
	decoder := json.NewDecoder(strings.NewReader(w.Body.String()))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&response); err != nil {
		t.Fatal("no envelope", w.Code, w.Body.String())
	}
	_, schemas := workSchemas(t)
	var raw any
	json.Unmarshal(w.Body.Bytes(), &raw)
	if err := validateSchema(schemas["WorkCoversResponse"].(map[string]any), raw, schemas, "WorkCoversResponse"); err != nil {
		t.Fatal(err)
	}
	return response
}

func coversRead(t *testing.T, h *Handler) coversResponse {
	t.Helper()
	w := request(h, "GET", coversPath, "127.0.0.1:8123", "", syntheticToken)
	if w.Code != 200 || !controlsSecure(w) {
		t.Fatal(w.Code, w.Body.String())
	}
	return coversDecoded(t, w)
}

func TestCoversNeedTheBoundaryAndAStrictBody(t *testing.T) {
	taken := 0
	h := coversHandler(t, func(context.Context, string) ([]byte, error) { taken++; return nil, covers.ErrBrowser })
	const host = "127.0.0.1:8123"
	for _, c := range []struct {
		method, host, origin, token string
		code                        int
	}{
		{"GET", host, "", "", 401}, {"GET", host, "", "wrong", 401}, {"GET", "localhost:8123", "", syntheticToken, 403},
		{"GET", host, "https://untrusted.invalid", syntheticToken, 403}, {"PUT", host, controlsOrigin, syntheticToken, 405}, {"DELETE", host, controlsOrigin, "", 401},
	} {
		if w := request(h, c.method, coversPath, c.host, c.origin, c.token); w.Code != c.code {
			t.Fatal(c, w.Code)
		}
	}
	good := `{"action":"automatic","on":true}`
	for _, c := range []struct {
		headers [][2]string
		body    string
		code    int
		word    string
	}{
		{controlsHeaders(controlsOrigin, "", "application/json"), good, 401, "unauthorized"},
		{controlsHeaders("", syntheticToken, "application/json"), good, 403, "origin-required"},
		{controlsHeaders("https://untrusted.invalid", syntheticToken, "application/json"), good, 403, ""},
		{controlsHeaders(controlsOrigin, syntheticToken, "text/plain"), good, 415, "unsupported-media-type"},
		{controlsHeaders(controlsOrigin, syntheticToken, "application/json"), `{"action":"remove","project":"` + strings.Repeat("a", CoversBodyLimit) + `"}`, 413, "body-limit"},
	} {
		if w := controlsPost(h, coversPath, host, c.headers, strings.NewReader(c.body)); w.Code != c.code || !strings.Contains(w.Body.String(), c.word) {
			t.Fatal(c.code, w.Code, w.Body.String())
		}
	}
	picture := coversPicture(t, 8, 5)
	for _, body := range []string{``, `null`, `[]`, `{}`, `{"action":"open"}`, `{"action":1,"on":true}`, `{"action":"automatic"}`, `{"action":"automatic","on":1}`, `{"action":"automatic","on":true,"project":"alpha"}`,
		`{"action":"automatic","on":true,"on":false}`, `{"action":"never","project":"alpha"}`, `{"action":"never","project":1,"on":true}`, `{"action":"remove"}`, `{"action":"remove","project":null}`,
		`{"action":"capture","server":"en-one","address":"http://127.0.0.1:1/"}`, `{"action":"capture","project":"alpha"}`, `{"action":"choose","project":"alpha","image":"not base64"}`, `{"action":"choose","image":"` + picture + `"}`} {
		if w := coversChange(h, body); w.Code != 400 || !strings.Contains(w.Body.String(), `"bad-request"`) {
			t.Fatal(body, w.Code, w.Body.String())
		}
	}
	if view := coversRead(t, h); taken != 0 || view.Automatic || len(view.Projects) != 0 {
		t.Fatal("a refused change did something", taken, view)
	}
}

func TestCoversKeepTakeServeAndRefuse(t *testing.T) {
	finish := make(chan struct{})
	var address string
	h := coversHandler(t, func(ctx context.Context, asked string) ([]byte, error) {
		address = asked
		select {
		case <-finish:
		case <-ctx.Done():
		}
		return fixturePicture(ctx, asked)
	})
	refused := func(body string, code int, word string) {
		t.Helper()
		if w := coversChange(h, body); w.Code != code || !strings.Contains(w.Body.String(), `"`+word+`"`) || !controlsSecure(w) {
			t.Fatal(body, w.Code, w.Body.String())
		}
	}
	picture := func(file *string, media string) {
		t.Helper()
		if file == nil {
			t.Fatal("no picture")
		}
		w := request(h, "GET", workThumbnailsPath+*file, "127.0.0.1:8123", "", syntheticToken)
		if w.Code != 200 || w.Header().Get("Content-Type") != media || w.Header().Get("Cross-Origin-Resource-Policy") != "same-origin" || w.Body.Len() == 0 {
			t.Fatal(*file, w.Code, w.Header())
		}
		if w = request(h, "GET", workThumbnailsPath+*file, "127.0.0.1:8123", "", ""); w.Code != 401 {
			t.Fatal("a picture without the token", w.Code)
		}
	}
	refused(`{"action":"capture","server":"en-two"}`, 409, "server-not-running")
	refused(`{"action":"remove","project":"gamma"}`, 409, "project-unknown")
	refused(`{"action":"choose","project":"alpha","image":"`+coversPicture(t, 3000, 10)+`"}`, 422, "cover-invalid")
	refused(`{"action":"choose","project":"alpha","image":"`+base64.StdEncoding.EncodeToString([]byte("<svg/>"))+`"}`, 422, "cover-invalid")

	w := coversChange(h, `{"action":"capture","server":"en-one"}`)
	if view := coversDecoded(t, w); w.Code != http.StatusAccepted || view.Busy == nil || *view.Busy != "alpha" {
		t.Fatal(w.Code, w.Body.String())
	}
	refused(`{"action":"capture","server":"en-one"}`, 409, "capture-busy")
	close(finish)
	var view coversResponse
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if view = coversRead(t, h); view.Busy == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the capture never ended")
		}
	}
	if address != "http://127.0.0.1:4310/" || len(view.Projects) != 1 || view.Projects[0].ID != "alpha" || *view.Projects[0].Source != "taken" {
		t.Fatal(address, view)
	}
	old := view.Projects[0].File
	picture(old, "image/jpeg")

	view = coversDecoded(t, coversChange(h, `{"action":"choose","project":"alpha","image":"`+coversPicture(t, 640, 400)+`"}`))
	if *view.Projects[0].Source != "chosen" || *view.Projects[0].File == *old {
		t.Fatal(view)
	}
	picture(view.Projects[0].File, "image/jpeg")
	if w = request(h, "GET", workThumbnailsPath+*old, "127.0.0.1:8123", "", syntheticToken); w.Code != 404 {
		t.Fatal("a replaced picture is still served", w.Code)
	}
	view = coversDecoded(t, coversChange(h, `{"action":"never","project":"alpha","on":true}`))
	if !view.Projects[0].Never || view.Projects[0].File != nil {
		t.Fatal(view)
	}
	refused(`{"action":"capture","server":"en-one"}`, 409, "cover-switched-off")
	view = coversDecoded(t, coversChange(h, `{"action":"never","project":"alpha","on":false}`))
	if len(view.Projects) != 0 {
		t.Fatal(view)
	}
	if view = coversDecoded(t, coversChange(h, `{"action":"automatic","on":true}`)); !view.Automatic {
		t.Fatal(view)
	}

	h.config.Covers = nil
	if view = coversRead(t, h); view.Available || view.Reason == nil || *view.Reason != "disabled" {
		t.Fatal(view)
	}
	refused(`{"action":"automatic","on":true}`, 503, "covers-unavailable")
	if w = request(h, "GET", workThumbnailsPath+*old, "127.0.0.1:8123", "", syntheticToken); w.Code != 404 {
		t.Fatal(w.Code)
	}
}

// The servers a picture may be taken of are exactly the ready ones the
// supervisor offers to open for one project of the catalogue it answers for.
func TestCoverServersAreProvenRunningServers(t *testing.T) {
	catalogue := work.New(work.Config{Fixture: "healthy", FixtureContext: fixtureSourceContext})
	projects, ok := catalogue.Projects()
	if !ok || len(projects) == 0 {
		t.Fatal("the fixture catalogue has no project")
	}
	envelope := controlsSample()
	key := projects[0].Key
	envelope.Enrollments[1].RecordKey = key
	provider := &syntheticControls{envelope: envelope}
	want := []covers.Server{{ID: "en-two", ProjectID: projects[0].ID, Address: "https://synthetic-two.ddev.site/"}}
	if got := coverServers(t.Context(), catalogue, provider); !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	for name, change := range map[string]func(*control.Envelope){
		"unknown record": func(e *control.Envelope) { e.Enrollments[1].RecordKey = "project:unknown" },
		"stopped": func(e *control.Envelope) {
			e.Enrollments[1].State, e.Enrollments[1].Readiness, e.Enrollments[1].URL = control.StateStopped, control.ReadinessUnchecked, ""
		},
		"open but not ready": func(e *control.Envelope) { e.Enrollments[1].Readiness = control.ReadinessFailed },
		"a port that merely answers": func(e *control.Envelope) {
			e.Enrollments[1].Manager, e.Enrollments[1].State, e.Enrollments[1].CanStop = control.ManagerCommand, control.StateExternal, false
		},
		"unavailable": func(e *control.Envelope) { e.Availability = control.AvailabilityUnavailable },
	} {
		changed := controlsSample()
		changed.Enrollments[1].RecordKey = key
		change(&changed)
		if got := coverServers(t.Context(), catalogue, &syntheticControls{envelope: changed}); len(got) != 0 {
			t.Fatal(name, got)
		}
	}
	if got := coverServers(t.Context(), catalogue, &unboundControls{envelope: envelope}); len(got) != 0 {
		t.Fatal("an answer without a catalogue proof", got)
	}
}

// Fixture mode shows the whole path without a browser and writes nothing.
func TestApplicationFixtureCoversStayInMemory(t *testing.T) {
	dir := privateTemp(t)
	app, err := NewApplication(ApplicationConfig{StateDirectory: dir, Fixture: "healthy", Assets: fstest.MapFS{"index.html": {Data: []byte("public")}}})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	servers := coverServers(t.Context(), app.Work, app.Controls)
	if len(servers) == 0 {
		t.Fatal("no fixture server to take a picture of")
	}
	if err = app.Covers.Capture(t.Context(), servers[0].ID); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); app.Covers.View().Busy != ""; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the capture never ended")
		}
	}
	view := app.Covers.View()
	if len(view.Projects) != 1 || view.Projects[0].File == nil || view.Projects[0].ID != servers[0].ProjectID {
		t.Fatal(view)
	}
	for _, name := range []string{"work-covers.json", "covers", "covers-browser"} {
		if found, _ := filepath.Glob(filepath.Join(dir, name)); len(found) != 0 {
			t.Fatal("fixture mode wrote", name)
		}
	}
}

func TestOpenAPICoversVocabulary(t *testing.T) {
	paths, schemas := workSchemas(t)
	for name, wanted := range map[string][]string{"WorkCoversErrorCode": coversErrorCodes, "WorkCoversFailure": covers.Failures()} {
		if got := schemas[name].(map[string]any)["enum"]; !reflect.DeepEqual(got, enumValues(wanted)) {
			t.Fatal("enum drift", name, got)
		}
	}
	change := schemas["WorkCoversChange"].(map[string]any)
	actions := []string{}
	for _, option := range change["oneOf"].([]any) {
		actions = append(actions, option.(map[string]any)["properties"].(map[string]any)["action"].(map[string]any)["enum"].([]any)[0].(string))
	}
	if !slices.Equal(actions, coversActions) {
		t.Fatal(actions)
	}
	post := paths[coversPath].(map[string]any)["post"].(map[string]any)["responses"].(map[string]any)
	for code, status := range map[error]string{covers.ErrInvalid: "422", covers.ErrNotLocal: "422", covers.ErrUnknownProject: "409", covers.ErrNotRunning: "409", covers.ErrBusy: "409", covers.ErrNever: "409", covers.ErrLimit: "409",
		covers.ErrUnavailable: "503", covers.ErrWriteFailed: "503", covers.ErrWriteUncertain: "503"} {
		if http.StatusText(coversStatus(code)) == "" || !strings.Contains(post[status].(map[string]any)["description"].(string), code.Error()) {
			t.Fatal("undocumented refusal", code)
		}
	}
}
