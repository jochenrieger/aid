package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/state"
)

// Everything below is authored: no process, path or directory comes from a
// host, and no test scans one or opens real state.

func nameProcess(id, executable, cwd string, at time.Time) model.Process {
	return model.Process{ID: id, SourceID: "native", HostID: "synthetic-host", PID: 101, UID: 501, IdentityAuthoritative: true,
		DisplayLabel: model.Pointer("synthetic-label"), DisplayLabelProvenance: "process-argv0",
		ExecutablePath: model.Pointer(executable), CWD: model.Pointer(cwd), ObservedAt: at}
}

// observeProcesses publishes the processes with one listener that names each
// of them as its owner.
func (s *namesSetup) observeProcesses(at time.Time, rows ...model.Process) {
	listeners := make([]model.Listener, 0, len(rows))
	for index, row := range rows {
		listeners = append(listeners, model.Listener{ID: fmt.Sprintf("%064x", 0xabc000+index), SourceID: "native", ProcessID: model.Pointer(row.ID), ReportedName: model.Pointer("synthetic-reported"),
			ReportedNameProvenance: "process-name", Protocol: "tcp", Family: "IPv4", Address: "127.0.0.1", Port: 4000 + index, ObservedAt: at})
	}
	s.store.Apply("native", collect.Result{Availability: model.OK, Complete: true, ObservedAt: at, Processes: rows, Listeners: listeners}, at, 0)
}

// processMembers and settingsMembers are the two process shapes without a
// hidden choice; hiding sets it on either.
func processMembers(recordID, binding, name, note string, ifRevision uint64) map[string]any {
	return map[string]any{"kind": "process", "recordId": recordID, "expectedBinding": binding, "name": name, "note": note, "hidden": false, "ifRevision": ifRevision}
}

func settingsMembers(nameID, name, note string, ifRevision uint64) map[string]any {
	return map[string]any{"nameId": nameID, "name": name, "note": note, "hidden": false, "ifRevision": ifRevision}
}

func hiding(members map[string]any) map[string]any {
	members["hidden"] = true
	return members
}

const (
	programPath = "/synthetic/tools/server"
	secondPath  = "/synthetic/tools/other"
	programDir  = "/synthetic/work"
)

// tripwire is a request body that records whether any byte of it was asked for.
type tripwire struct{ read bool }

func (b *tripwire) Read([]byte) (int, error) {
	b.read = true
	return 0, io.EOF
}

func TestProcessSettingsEditsNeedTheTokenTheOriginAndAStrictBody(t *testing.T) {
	setup := newNamesSetup(t, names.OpenMemory("synthetic-host"))
	setup.observeProcesses(namesAt, nameProcess(opaque("a"), programPath, programDir, namesAt), nameProcess(opaque("b"), secondPath, programDir, namesAt))
	seen := setup.read(t)
	first, second := seen.target(opaque("a")), seen.target(opaque("b"))
	if !first.Nameable || !first.Current || first.Binding == nil || !second.Nameable || first.Kind != "process" {
		t.Fatal("the synthetic processes are no targets")
	}
	// One entry exists, so the shape by name ID has something to change.
	code, _, body := setup.edit(namesSavePath, processMembers(opaque("a"), *first.Binding, "VPN client", "", 0))
	if code != 200 || len(body.Names) != 1 {
		t.Fatal("the first entry was refused", code)
	}
	nameID := body.Names[0].NameID
	record := fmt.Sprintf(`"kind":"process","recordId":%q,"expectedBinding":%q,"name":"Second program","note":"A <note>","hidden":false`, opaque("b"), *second.Binding)
	byID := fmt.Sprintf(`"nameId":%q,"name":"VPN client","note":"Old product name","hidden":false`, nameID)
	header := func(name, value string) func(*http.Request) {
		return func(r *http.Request) {
			if value == "" {
				r.Header.Del(name)
			} else {
				r.Header.Set(name, value)
			}
		}
	}
	for shape, sample := range map[string]struct{ members, revision string }{"by record": {record, `"ifRevision":0`}, "by name ID": {byID, `"ifRevision":1`}} {
		valid := "{" + sample.members + "," + sample.revision + "}"
		// The members before the note, those before the hidden choice, which is the last of both samples, and those without the name.
		head := strings.Split(sample.members, `,"note":`)[0]
		noted := strings.TrimSuffix(sample.members, `,"hidden":false`)
		nameless := strings.Replace(strings.Replace(valid, `"name":"Second program",`, "", 1), `"name":"VPN client",`, "", 1)
		if nameless == valid || head == sample.members || noted == sample.members {
			t.Fatal("the sample does not have the members the cases remove")
		}
		for _, test := range []struct {
			name, method, path, body string
			change                   func(*http.Request)
			code                     int
			reason, allow            string
		}{
			{"no token", "POST", namesSavePath, valid, header("Authorization", ""), 401, "unauthorized", ""},
			{"wrong token", "POST", namesSavePath, valid, header("Authorization", "Bearer wrong"), 401, "unauthorized", ""},
			{"token in the URL", "POST", namesSavePath + "?token=" + syntheticToken, valid, header("Authorization", ""), 401, "unauthorized", ""},
			{"no origin", "POST", namesSavePath, valid, header("Origin", ""), 403, "origin-required", ""},
			{"foreign origin", "POST", namesSavePath, valid, header("Origin", "https://fixture.invalid"), 403, "unexpected-origin", ""},
			{"foreign host", "POST", namesSavePath, valid, func(r *http.Request) { r.Host = "fixture.invalid:8123" }, 403, "unexpected-host", ""},
			{"by GET", "GET", namesSavePath, "", nil, 405, "method-not-allowed", "POST"},
			{"by PUT", "PUT", namesSavePath, valid, nil, 405, "method-not-allowed", "POST"},
			{"no content type", "POST", namesSavePath, valid, header("Content-Type", ""), 415, "unsupported-media-type", ""},
			{"form content type", "POST", namesSavePath, valid, header("Content-Type", "application/x-www-form-urlencoded"), 415, "unsupported-media-type", ""},
			{"query", "POST", namesSavePath + "?confirm=1", valid, nil, 400, "bad-request", ""},
			{"body beyond the limit", "POST", namesSavePath, valid + strings.Repeat(" ", NamesBodyLimit+1-len(valid)), nil, 413, "body-limit", ""},
			{"body beyond the limit without a declared length", "POST", namesSavePath, valid + strings.Repeat(" ", NamesBodyLimit+1-len(valid)), func(r *http.Request) { r.ContentLength = -1 }, 413, "body-limit", ""},
			{"unknown member", "POST", namesSavePath, "{" + sample.members + "," + sample.revision + `,"force":true}`, nil, 400, "bad-request", ""},
			{"repeated member", "POST", namesSavePath, "{" + sample.members + "," + sample.revision + `,"note":"twice"}`, nil, 400, "bad-request", ""},
			{"missing revision", "POST", namesSavePath, "{" + sample.members + "}", nil, 400, "bad-request", ""},
			{"missing name", "POST", namesSavePath, nameless, nil, 400, "bad-request", ""},
			{"note of another type", "POST", namesSavePath, "{" + head + `,"note":7,"hidden":false,` + sample.revision + "}", nil, 400, "bad-request", ""},
			{"note as null", "POST", namesSavePath, "{" + head + `,"note":null,"hidden":false,` + sample.revision + "}", nil, 400, "bad-request", ""},
			// Both process shapes need the hidden choice, as a JSON boolean and once.
			{"no hidden choice", "POST", namesSavePath, "{" + noted + "," + sample.revision + "}", nil, 400, "bad-request", ""},
			{"hidden as a string", "POST", namesSavePath, "{" + noted + `,"hidden":"true",` + sample.revision + "}", nil, 400, "bad-request", ""},
			{"hidden as a number", "POST", namesSavePath, "{" + noted + `,"hidden":1,` + sample.revision + "}", nil, 400, "bad-request", ""},
			{"hidden as null", "POST", namesSavePath, "{" + noted + `,"hidden":null,` + sample.revision + "}", nil, 400, "bad-request", ""},
			{"hidden as an object", "POST", namesSavePath, "{" + noted + `,"hidden":{},` + sample.revision + "}", nil, 400, "bad-request", ""},
			{"hidden twice", "POST", namesSavePath, "{" + sample.members + "," + sample.revision + `,"hidden":true}`, nil, 400, "bad-request", ""},
			{"hidden in place of the note", "POST", namesSavePath, "{" + head + `,"hidden":true,` + sample.revision + "}", nil, 400, "bad-request", ""},
			{"trailing value", "POST", namesSavePath, valid + "{}", nil, 400, "bad-request", ""},
			{"array", "POST", namesSavePath, "[" + valid + "]", nil, 400, "bad-request", ""},
		} {
			t.Run(shape+"/"+test.name, func(t *testing.T) {
				w, body := namesDo(setup.handler, test.method, namesOrigin+test.path, test.body, test.change)
				if w.Code != test.code || body.Error != test.reason || w.Header().Get("Allow") != test.allow {
					t.Fatal(w.Code, w.Body.String(), w.Header().Get("Allow"))
				}
				if w.Header().Get("Access-Control-Allow-Origin") != "" || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Set-Cookie") != "" || strings.Contains(w.Body.String(), syntheticToken) {
					t.Fatal("a refusal changed the security headers or leaked the token")
				}
			})
		}
		// The token decides before any byte of the body is asked for.
		t.Run(shape+"/the body is not read without the token", func(t *testing.T) {
			body := &tripwire{}
			r := httptest.NewRequest("POST", namesOrigin+namesSavePath, body)
			r.Header.Set("Origin", namesOrigin)
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Authorization", "Bearer wrong")
			w := httptest.NewRecorder()
			setup.handler.ServeHTTP(w, r)
			if w.Code != 401 || body.read {
				t.Fatal("the body was read before the token was checked", w.Code, body.read)
			}
		})
	}
	// The other members of the shapes: a process needs its note and its hidden
	// choice, both belong to the process kind alone, and a rename by ID needs a
	// revision.
	for name, sent := range map[string]string{
		"a process without a note":                   fmt.Sprintf(`{"kind":"process","recordId":%q,"expectedBinding":%q,"name":"Second program","ifRevision":0}`, opaque("b"), *second.Binding),
		"a process with a hidden choice and no note": fmt.Sprintf(`{"kind":"process","recordId":%q,"expectedBinding":%q,"name":"Second program","hidden":true,"ifRevision":0}`, opaque("b"), *second.Binding),
		"a note for a route":                         fmt.Sprintf(`{"kind":"route","recordId":%q,"expectedBinding":%q,"name":"Second program","note":"A note","ifRevision":0}`, opaque("b"), *second.Binding),
		"a note for a scheduled job":                 fmt.Sprintf(`{"kind":"scheduled","recordId":%q,"expectedBinding":%q,"name":"Second program","note":"","ifRevision":0}`, opaque("b"), *second.Binding),
		"an unknown kind with a note":                fmt.Sprintf(`{"kind":"container","recordId":%q,"expectedBinding":%q,"name":"Second program","note":"A note","ifRevision":0}`, opaque("b"), *second.Binding),
		"the process shape for a route":              fmt.Sprintf(`{"kind":"route","recordId":%q,"expectedBinding":%q,"name":"Second program","note":"","hidden":true,"ifRevision":0}`, opaque("b"), *second.Binding),
		"a hidden choice for a route":                fmt.Sprintf(`{"kind":"route","recordId":%q,"expectedBinding":%q,"name":"Second program","hidden":false,"ifRevision":0}`, opaque("b"), *second.Binding),
		"a rename by ID with a hidden choice":        fmt.Sprintf(`{"nameId":%q,"name":"VPN client","hidden":true,"ifRevision":1}`, nameID),
		"settings by ID at revision zero":            "{" + byID + `,"ifRevision":0}`,
		"both shapes at once":                        "{" + record + `,"ifRevision":1,"nameId":"` + nameID + `"}`,
		"a record ID that is no opaque ID":           strings.Replace("{"+record+`,"ifRevision":0}`, opaque("b"), "pid-101", 1),
		"a name ID that is none":                     strings.Replace("{"+byID+`,"ifRevision":1}`, nameID, "first", 1),
	} {
		if w, body := namesDo(setup.handler, "POST", namesOrigin+namesSavePath, sent, nil); w.Code != 400 || body.Error != "bad-request" {
			t.Fatal(name, w.Code, w.Body.String())
		}
	}
	if body = setup.read(t); body.Revision != 1 || len(body.Names) != 1 || body.Names[0].Note != "" || body.Names[0].Hidden {
		t.Fatal("a refused request changed the names")
	}
	// Both shapes are taken as sent, the first with a declared UTF-8 charset.
	w, body := namesDo(setup.handler, "POST", namesOrigin+namesSavePath, "{"+record+`,"ifRevision":0}`, header("Content-Type", "application/json; charset=UTF-8"))
	if w.Code != 200 || body.Revision != 2 || len(body.Names) != 2 || body.Names[1].Name != "Second program" || body.Names[1].Note != "A <note>" || body.Names[1].Hidden || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("a valid save by record was refused", w.Code, w.Body.String())
	}
	if w, body = namesDo(setup.handler, "POST", namesOrigin+namesSavePath, "{"+byID+`,"ifRevision":1}`, nil); w.Code != 200 || body.Revision != 3 || body.Names[0].Note != "Old product name" || body.Names[0].Name != "VPN client" {
		t.Fatal("a valid save by name ID was refused", w.Code, w.Body.String())
	}
}

func TestProcessSettingsCreateReplaceRemoveAndRecreateUnderRevisions(t *testing.T) {
	setup := newNamesSetup(t, names.OpenMemory("synthetic-host"))
	setup.observeProcesses(namesAt, nameProcess(opaque("a"), programPath, programDir, namesAt), nameProcess(opaque("b"), programPath, programDir, namesAt), nameProcess(opaque("c"), secondPath, programDir, namesAt))
	first := setup.read(t)
	if len(first.Targets) != 3 || first.TargetsTruncated || len(first.Names) != 0 {
		t.Fatal("the three listening processes are not described")
	}
	// Each target's proof is the page's own snapshot record, field by field.
	w := request(setup.handler, "GET", "/api/v1/snapshot", "127.0.0.1:8123", "", syntheticToken)
	var snapshot struct{ Processes []map[string]any }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &snapshot) != nil || len(snapshot.Processes) != 3 {
		t.Fatal("the snapshot cannot be read", w.Code)
	}
	for _, row := range snapshot.Processes {
		target := first.target(row["id"].(string))
		if target.Kind != "process" || !target.Nameable || !target.Current || target.Reason != nil || target.Key == nil || target.Binding == nil || target.NameID != nil || len(target.Record) != 3 {
			t.Fatal("a listening process is no nameable target")
		}
		for field, value := range target.Record {
			if !reflect.DeepEqual(row[field], value) {
				t.Fatal("the proof differs from the snapshot record in", field)
			}
		}
	}
	worker, sibling, other := first.target(opaque("a")), first.target(opaque("b")), first.target(opaque("c"))
	// Two processes of one program share key and binding; another program has its own.
	if *worker.Key != *sibling.Key || *worker.Binding != *sibling.Binding || *worker.Key == *other.Key || *worker.Key == *worker.Binding {
		t.Fatal("the program identity is not the executable path and the directory")
	}

	code, reason, body := setup.edit(namesSavePath, processMembers(opaque("a"), *worker.Binding, "  VPN client ", " Carries the <old> product name ", 0))
	if code != 200 || reason != "" || body.Revision != 1 || len(body.Names) != 1 {
		t.Fatal("the create was refused", code, reason)
	}
	created := body.Names[0]
	if created.Kind != "process" || created.Name != "VPN client" || created.Note != "Carries the <old> product name" || created.Hidden || created.Revision != 1 || created.Resolution != "matched" ||
		created.Evidence != "current" || len(created.CandidateIDs) != 0 || !reflect.DeepEqual(created.Record, worker.Record) {
		t.Fatal("the answer to the create is not the authoritative envelope", created)
	}
	// Every process of the program carries the entry; the other program does not.
	for _, id := range []string{opaque("a"), opaque("b")} {
		if target := body.target(id); target.NameID == nil || *target.NameID != created.NameID {
			t.Fatal("a process of the named program does not carry the entry")
		}
	}
	if body.target(opaque("c")).NameID != nil {
		t.Fatal("another program took the entry")
	}
	// A second browser that still shows no settings cannot create another
	// entry, through either process of the program.
	for _, id := range []string{opaque("a"), opaque("b")} {
		if code, reason, _ = setup.edit(namesSavePath, processMembers(id, *worker.Binding, "Other", "", 0)); code != 409 || reason != "revision-conflict" {
			t.Fatal("a second create was taken", code, reason)
		}
	}
	// The sibling's form replaces the settings of the one program together.
	if code, _, body = setup.edit(namesSavePath, processMembers(opaque("b"), *sibling.Binding, "VPN client", "", 1)); code != 200 || body.Revision != 2 || body.Names[0].Revision != 2 || body.Names[0].Note != "" || body.Names[0].Name != "VPN client" || body.Names[0].NameID != created.NameID {
		t.Fatal("the replacement was refused", code)
	}
	// The other browser's form still holds revision 1.
	if code, reason, _ = setup.edit(namesSavePath, processMembers(opaque("a"), *worker.Binding, "Stale", "Stale", 1)); code != 409 || reason != "revision-conflict" {
		t.Fatal("a stale form overwrote newer settings", code, reason)
	}
	if code, reason, _ = setup.edit(namesSavePath, settingsMembers(created.NameID, "Stale", "Stale", 1)); code != 409 || reason != "revision-conflict" {
		t.Fatal("a stale form by ID overwrote newer settings", code, reason)
	}
	if code, _, body = setup.edit(namesSavePath, processMembers(opaque("a"), *worker.Binding, " VPN client", " ", 2)); code != 200 || body.Revision != 2 {
		t.Fatal("identical settings were refused or advanced the revision", code, body.Revision)
	}
	// A note alone: the name is cleared and the entry stays.
	if code, _, body = setup.edit(namesSavePath, settingsMembers(created.NameID, "", "Only a note now", 2)); code != 200 || body.Revision != 3 || body.Names[0].Name != "" || body.Names[0].Note != "Only a note now" || body.Names[0].Resolution != "matched" {
		t.Fatal("a note alone was refused", code)
	}
	if code, _, body = setup.edit(namesRemovePath, map[string]any{"nameId": created.NameID, "ifRevision": 3}); code != 200 || body.Revision != 4 || len(body.Names) != 0 || body.target(opaque("a")).NameID != nil || body.target(opaque("b")).NameID != nil {
		t.Fatal("the removal was refused or left a part of the entry", code, body.Revision)
	}
	if code, _, body = setup.edit(namesSavePath, processMembers(opaque("b"), *sibling.Binding, "Again", "", 0)); code != 200 || body.Revision != 5 || body.Names[0].Revision != 5 || body.Names[0].NameID == created.NameID || body.Names[0].Note != "" {
		t.Fatal("the recreated entry reused a revision, an ID or the removed note", code)
	}
	// Nothing the removed entry's forms can send is taken for the new entry.
	for _, stale := range []map[string]any{
		processMembers(opaque("a"), *worker.Binding, "Stale", "", 3),
		settingsMembers(created.NameID, "Stale", "", 3),
	} {
		if code, reason, _ = setup.edit(namesSavePath, stale); code != 409 || reason != "revision-conflict" {
			t.Fatal("a form of the removed entry was taken", code, reason)
		}
	}
	if code, reason, _ = setup.edit(namesRemovePath, map[string]any{"nameId": created.NameID, "ifRevision": 3}); code != 409 || reason != "revision-conflict" {
		t.Fatal("the removed entry was removed again", code, reason)
	}
	if body = setup.read(t); body.Revision != 5 || len(body.Names) != 1 || body.Names[0].Name != "Again" {
		t.Fatal("a refused edit changed the names")
	}
}

func TestProcessSettingsRefuseTextOutsideTheRules(t *testing.T) {
	setup := newNamesSetup(t, names.OpenMemory("synthetic-host"))
	setup.observeProcesses(namesAt, nameProcess(opaque("a"), programPath, programDir, namesAt), nameProcess(opaque("b"), secondPath, programDir, namesAt))
	seen := setup.read(t)
	code, _, body := setup.edit(namesSavePath, processMembers(opaque("a"), *seen.target(opaque("a")).Binding, "VPN client", "Kept note", 0))
	if code != 200 {
		t.Fatal("the create was refused", code)
	}
	nameID, binding := body.Names[0].NameID, *seen.target(opaque("b")).Binding
	for _, test := range []struct {
		name, text, note, reason string
	}{
		{"a name beyond its bytes", strings.Repeat("a", names.MaxNameBytes+1), "note", "name-invalid"},
		{"a name with a direction override", "a\u202eb", "note", "name-invalid"},
		{"a name of two lines", "two\nlines", "", "name-invalid"},
		{"a name of a blank letter alone", "\u3164", "note", "name-invalid"},
		{"a note beyond its bytes", "name", strings.Repeat("a", names.MaxNoteBytes+1), "note-invalid"},
		{"a note of two lines", "name", "two\nlines", "note-invalid"},
		{"a note with a zero width joiner", "", "a\u200db", "note-invalid"},
		{"a note with the replacement character", "name", "a\ufffdb", "note-invalid"},
		{"name and note empty", "", "", "settings-empty"},
		{"name and note of blanks", " \t", "\u00a0 ", "settings-empty"},
	} {
		t.Run(test.name, func(t *testing.T) {
			// By record, as a create and as a replacement, and by name ID.
			for _, members := range []map[string]any{
				processMembers(opaque("b"), binding, test.text, test.note, 0),
				processMembers(opaque("a"), *seen.target(opaque("a")).Binding, test.text, test.note, 1),
				settingsMembers(nameID, test.text, test.note, 1),
			} {
				if code, reason, _ := setup.edit(namesSavePath, members); code != 422 || reason != test.reason {
					t.Fatalf("got %d %s, want 422 %s", code, reason, test.reason)
				}
			}
		})
	}
	// Text at the bounds and markup are taken as typed.
	long := strings.Repeat("n", names.MaxNoteBytes)
	if code, _, body = setup.edit(namesSavePath, settingsMembers(nameID, strings.Repeat("a", names.MaxNameBytes), long, 1)); code != 200 || body.Names[0].Note != long {
		t.Fatal("settings at their bounds were refused", code)
	}
	if code, _, body = setup.edit(namesSavePath, processMembers(opaque("b"), binding, `<b>Sync</b> & "more"`, `<img src=x onerror=alert(1)> 'note'`, 0)); code != 200 || body.Names[1].Name != `<b>Sync</b> & "more"` || body.Names[1].Note != `<img src=x onerror=alert(1)> 'note'` {
		t.Fatal("markup was refused or rewritten", code)
	}
	if body = setup.read(t); body.Revision != 3 || len(body.Names) != 2 {
		t.Fatal("a refused save changed the names", body.Revision)
	}
}

func TestProcessTargetsMustBeFreshCurrentNameableAndAsTheFormSawThem(t *testing.T) {
	setup := newNamesSetup(t, names.OpenMemory("synthetic-host"))
	setup.observeProcesses(namesAt, nameProcess(opaque("a"), programPath, programDir, namesAt), nameProcess(opaque("b"), secondPath, programDir, namesAt))
	setup.observeRoutes(namesAt, nameRoute(opaque("e"), "synthetic.example", namesAt))
	seen := setup.read(t)
	old := *seen.target(opaque("a")).Binding
	code, _, body := setup.edit(namesSavePath, processMembers(opaque("a"), old, "VPN client", "Kept note", 0))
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
	reassociate := func(recordID, binding string, ifRevision uint64) map[string]any {
		return map[string]any{"nameId": nameID, "ifRevision": ifRevision, "recordId": recordID, "expectedBinding": binding}
	}
	// Missing: no listening process has this record ID, and a record of another kind is none either.
	expectRefusal(namesSavePath, processMembers(opaque("9"), old, "Missing", "", 0), 409, "target-missing")
	expectRefusal(namesSavePath, processMembers(opaque("e"), old, "A route", "", 0), 409, "target-missing")
	// A process entry is given to a process only, and a program with an entry is never taken over.
	expectRefusal(namesReassociatePath, reassociate(opaque("e"), *seen.target(opaque("e")).Binding, 1), 422, "kind-mismatch")
	if code, _, body = setup.edit(namesSavePath, processMembers(opaque("b"), *seen.target(opaque("b")).Binding, "Other program", "", 0)); code != 200 || body.Revision != 2 {
		t.Fatal("the second entry was refused", code)
	}
	expectRefusal(namesReassociatePath, reassociate(opaque("b"), *seen.target(opaque("b")).Binding, 1), 409, "target-named")

	// Changed since the form: the process changed its directory. The record ID
	// stays, the program is another one, and the form's binding is stale.
	later := namesAt.Add(10 * time.Second)
	setup.now = later
	unreadable := nameProcess(opaque("c"), programPath, programDir, later)
	unreadable.ExecutablePath, unreadable.ExecutablePathReason = nil, model.Pointer("executable-denied")
	setup.observeProcesses(later, nameProcess(opaque("a"), programPath, "/synthetic/elsewhere", later), nameProcess(opaque("b"), secondPath, programDir, later), unreadable,
		nameProcess(opaque("d"), "/synthetic/tools/twice", programDir, later), nameProcess(opaque("d"), "/synthetic/tools/twice", programDir, later))
	body = setup.read(t)
	moved := body.target(opaque("a"))
	// The entry of the old pair finds no keyed candidate beside a process that
	// cannot be read, so nothing is concluded about it and nothing moves.
	if row := body.Names[0]; row.Resolution != "unverified" || row.Record != nil || len(row.CandidateIDs) != 0 || row.Name != "VPN client" || row.Note != "Kept note" ||
		!moved.Nameable || moved.NameID != nil || *moved.Binding == old {
		t.Fatal("a process that changed its directory kept its entry", row.Resolution)
	}
	expectRefusal(namesSavePath, processMembers(opaque("a"), old, "Stale", "", 1), 409, "target-changed")
	expectRefusal(namesReassociatePath, reassociate(opaque("a"), old, 1), 409, "target-changed")
	// Unnameable: the executable path could not be read.
	if target := body.target(opaque("c")); target.Nameable || target.Reason == nil || *target.Reason != "executable-unknown" || target.Key != nil || target.Binding != nil || target.Record != nil {
		t.Fatal("a process without an executable path is not an explicit unnameable target")
	}
	expectRefusal(namesSavePath, processMembers(opaque("c"), opaque("0"), "Unreadable", "", 0), 422, "target-unnameable")
	expectRefusal(namesReassociatePath, reassociate(opaque("c"), opaque("0"), 1), 422, "target-unnameable")
	// Ambiguous: a record ID that two records share.
	if target := body.target(opaque("d")); target.Nameable || target.Reason == nil || *target.Reason != "ambiguous" {
		t.Fatal("a repeated record ID is not refused as ambiguous")
	}
	expectRefusal(namesSavePath, processMembers(opaque("d"), opaque("0"), "Twice", "", 0), 422, "target-ambiguous")
	expectRefusal(namesReassociatePath, reassociate(opaque("d"), opaque("0"), 1), 422, "target-ambiguous")
	// The user moves the entry with an explicit choice: name and note go together.
	if code, _, body = setup.edit(namesReassociatePath, reassociate(opaque("a"), *moved.Binding, 1)); code != 200 || body.Revision != 3 || body.Names[0].Resolution != "matched" || body.Names[0].Revision != 3 ||
		body.Names[0].Name != "VPN client" || body.Names[0].Note != "Kept note" || body.Names[0].Record["cwd"] != "/synthetic/elsewhere" || *body.target(opaque("a")).NameID != nameID {
		t.Fatal("the explicit reassociation was refused", code)
	}

	// Not fresh: two minutes on without a new observation.
	setup.now = later.Add(2 * time.Minute)
	body = setup.read(t)
	if target := body.target(opaque("a")); body.Names[0].Resolution != "matched" || body.Names[0].Evidence != "dated" || target.Current || !target.Nameable {
		t.Fatal("a dated observation was served as current", body.Names[0].Evidence)
	}
	expectRefusal(namesSavePath, processMembers(opaque("a"), *moved.Binding, "Dated", "", 3), 409, "target-not-fresh")
	expectRefusal(namesReassociatePath, reassociate(opaque("b"), *body.target(opaque("b")).Binding, 3), 409, "target-not-fresh")
	// The settings can still be replaced and the entry removed by its ID.
	if code, _, body = setup.edit(namesSavePath, settingsMembers(nameID, "Renamed while dated", "Kept note", 3)); code != 200 || body.Revision != 4 || body.Names[0].Name != "Renamed while dated" {
		t.Fatal("a save by ID needed a fresh target", code)
	}

	// The program is not listed in a fresh complete observation: the entry is
	// kept, and its settings are still replaced by its ID.
	absent := later.Add(3 * time.Minute)
	setup.now = absent
	setup.observeProcesses(absent, nameProcess(opaque("b"), secondPath, programDir, absent))
	if row := setup.read(t).Names[0]; row.Resolution != "not-present" || row.Evidence != "current" || row.Record != nil || len(row.CandidateIDs) != 0 || row.Note != "Kept note" {
		t.Fatal("an absent program changed or dropped its entry", row.Resolution, row.Evidence)
	}
	if code, _, body = setup.edit(namesSavePath, settingsMembers(nameID, "Still mine", "Another note", 4)); code != 200 || body.Names[0].Name != "Still mine" || body.Names[0].Note != "Another note" || body.Names[0].Resolution != "not-present" {
		t.Fatal("settings of a program that is not listed could not be replaced", code)
	}
	// The program returns under another record ID and the settings with it.
	setup.observeProcesses(absent, nameProcess(opaque("7"), programPath, "/synthetic/elsewhere", absent), nameProcess(opaque("b"), secondPath, programDir, absent))
	if row := setup.read(t).Names[0]; row.Resolution != "matched" || row.Evidence != "current" || row.Record["id"] != opaque("7") || row.Name != "Still mine" {
		t.Fatal("the settings did not return with their program", row.Resolution)
	}
}

func TestSaveShapesAnswerKindMismatchForAnEntryOfTheOtherSort(t *testing.T) {
	setup := newNamesSetup(t, names.OpenMemory("synthetic-host"))
	setup.observeDefinitions(namesAt, model.OK, nameDefinition(opaque("a"), "synthetic.sync.plist", "synthetic.sync", namesAt))
	setup.observeRoutes(namesAt, nameRoute(opaque("e"), "synthetic.example", namesAt))
	setup.observeProcesses(namesAt, nameProcess(opaque("b"), programPath, programDir, namesAt))
	seen := setup.read(t)
	ids := map[string]string{}
	for kind, members := range map[string]map[string]any{
		"scheduled": saveMembers("scheduled", opaque("a"), *seen.target(opaque("a")).Binding, "Nightly sync", 0),
		"route":     saveMembers("route", opaque("e"), *seen.target(opaque("e")).Binding, "Forward", 0),
		"process":   processMembers(opaque("b"), *seen.target(opaque("b")).Binding, "VPN client", "Kept note", 0),
	} {
		code, _, body := setup.edit(namesSavePath, members)
		if code != 200 {
			t.Fatal("the create was refused", kind, code)
		}
		for _, row := range body.Names {
			ids[row.Kind] = row.NameID
		}
	}
	body := setup.read(t)
	revision := func(kind string) uint64 {
		for _, row := range body.Names {
			if row.Kind == kind {
				return row.Revision
			}
		}
		t.Fatal("no entry of the kind", kind)
		return 0
	}
	// A name alone for a process entry would drop or keep its note unseen.
	if code, reason, _ := setup.edit(namesSavePath, map[string]any{"nameId": ids["process"], "name": "Name alone", "ifRevision": revision("process")}); code != 422 || reason != "kind-mismatch" {
		t.Fatal("a rename without a note was taken for a process entry", code, reason)
	}
	// Settings with a note for an entry of another kind.
	for _, kind := range []string{"scheduled", "route"} {
		if code, reason, _ := setup.edit(namesSavePath, settingsMembers(ids[kind], "With a note", "A note", revision(kind))); code != 422 || reason != "kind-mismatch" {
			t.Fatal("process settings were taken for an entry of another kind", kind, code, reason)
		}
		if code, reason, _ := setup.edit(namesSavePath, settingsMembers(ids[kind], "With an empty note", "", revision(kind))); code != 422 || reason != "kind-mismatch" {
			t.Fatal("the process shape was taken for an entry of another kind", kind, code, reason)
		}
	}
	// A stale revision is the conflict it always was, whatever the shape.
	if code, reason, _ := setup.edit(namesSavePath, map[string]any{"nameId": ids["process"], "name": "Name alone", "ifRevision": 99}); code != 409 || reason != "revision-conflict" {
		t.Fatal("a stale rename was not a conflict", code, reason)
	}
	after := setup.read(t)
	if after.Revision != 3 || !reflect.DeepEqual(after.Names, body.Names) {
		t.Fatal("a refused shape changed an entry")
	}
	// Remove and the existing shapes work as before beside a process entry.
	if code, _, changed := setup.edit(namesSavePath, map[string]any{"nameId": ids["route"], "name": "Renamed", "ifRevision": revision("route")}); code != 200 || changed.Revision != 4 {
		t.Fatal("a route rename was refused beside a process entry", code)
	}
	if code, _, changed := setup.edit(namesRemovePath, map[string]any{"nameId": ids["process"], "ifRevision": revision("process")}); code != 200 || changed.Revision != 5 || len(changed.Names) != 2 {
		t.Fatal("the process entry could not be removed", code)
	}
}

func TestProcessSettingsOnAnUnusableStoreAreNeverAnsweredAsSaved(t *testing.T) {
	for _, test := range []struct {
		name  string
		saved *names.Store
	}{
		{"unusable names file", names.Unavailable("synthetic-host", names.ReasonMalformed, true)},
		{"handler without a names store", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			setup := newNamesSetup(t, test.saved)
			setup.observeProcesses(namesAt, nameProcess(opaque("a"), programPath, programDir, namesAt))
			if body := setup.read(t); body.Available || len(body.Names) != 0 || len(body.Targets) != 0 {
				t.Fatal("an unusable store served names or targets")
			}
			for _, members := range []map[string]any{processMembers(opaque("a"), opaque("b"), "VPN client", "A note", 0), settingsMembers(strings.Repeat("1", 32), "VPN client", "A note", 1)} {
				if code, reason, _ := setup.edit(namesSavePath, members); code != 503 || reason != "names-unavailable" {
					t.Fatal("an edit was not refused as unavailable", code, reason)
				}
			}
			for _, path := range []string{"/api/v1/snapshot", "/api/v1/sources", "/api/v1/history", "/healthz", "/"} {
				if w := request(setup.handler, "GET", path, "127.0.0.1:8123", "", syntheticToken); w.Code != 200 {
					t.Fatal("the dashboard stopped serving", path, w.Code)
				}
			}
		})
	}

	// A version 2 file with a hidden choice on a scheduled or route entry is
	// outside the format: no names are served from it, no edit is taken and
	// the file stays as it is.
	wrong := fmt.Sprintf(`{"version":2,"hostId":"synthetic-host","revision":1,"entries":[{"nameId":%q,"kind":"route","key":%q,"binding":%q,"name":"Hidden route","note":"","hidden":true,"revision":1,"savedAt":"2026-10-06T09:00:00Z"}]}`,
		strings.Repeat("1", 32), opaque("a"), opaque("b"))
	refused := &namesFaults{data: []byte(wrong)}
	hidden := newNamesSetup(t, names.Open(refused, "synthetic-host"))
	hidden.observeProcesses(namesAt, nameProcess(opaque("a"), programPath, programDir, namesAt))
	if body := hidden.read(t); body.Available || body.Reason == nil || *body.Reason != "malformed" || !body.Persistent || len(body.Names) != 0 || len(body.Targets) != 0 {
		t.Fatal("a file with a hidden choice on a route entry was served", body.Reason)
	}
	for path, members := range map[string]map[string]any{
		namesSavePath:   settingsMembers(strings.Repeat("1", 32), "Shown", "", 1),
		namesRemovePath: {"nameId": strings.Repeat("1", 32), "ifRevision": 1},
	} {
		if code, reason, _ := hidden.edit(path, members); code != 503 || reason != "names-unavailable" {
			t.Fatal("an edit was taken beside a file with a hidden choice on a route entry", path, code, reason)
		}
	}
	if string(refused.data) != wrong {
		t.Fatal("a file with a hidden choice on a route entry was rewritten")
	}

	faults := &namesFaults{}
	setup := newNamesSetup(t, names.Open(faults, "synthetic-host"))
	setup.observeProcesses(namesAt, nameProcess(opaque("a"), programPath, programDir, namesAt), nameProcess(opaque("b"), secondPath, programDir, namesAt))
	seen := setup.read(t)
	first, second := processMembers(opaque("a"), *seen.target(opaque("a")).Binding, "VPN client", "Kept note", 0), processMembers(opaque("b"), *seen.target(opaque("b")).Binding, "", "A note alone", 0)
	code, _, body := setup.edit(namesSavePath, first)
	if code != 200 || !body.Persistent || body.Revision != 1 {
		t.Fatal("the create was refused", code)
	}
	nameID := body.Names[0].NameID
	// The stored document holds digests and the user's text, and no path.
	if stored := string(faults.data); strings.Contains(stored, "synthetic/") || strings.Contains(stored, opaque("a")) || !strings.Contains(stored, `"name":"VPN client","note":"Kept note","hidden":false`) || !strings.Contains(stored, `"version":2`) {
		t.Fatal("the names document is not what a process entry may hold:", stored)
	}
	// Before the rename: nothing changed, and the answer says so.
	faults.before = true
	for _, members := range []map[string]any{second, settingsMembers(nameID, "Lost", "Lost", 1)} {
		if code, reason, _ := setup.edit(namesSavePath, members); code != 503 || reason != "names-write-failed" {
			t.Fatal("a failed write was not reported", code, reason)
		}
	}
	if body = setup.read(t); !body.Available || body.Reason != nil || body.Revision != 1 || len(body.Names) != 1 || body.Names[0].Name != "VPN client" || body.Names[0].Note != "Kept note" {
		t.Fatal("a failed write changed what is served")
	}
	// After the rename: neither saved nor unchanged is claimed.
	faults.before, faults.after = false, true
	if code, reason, _ := setup.edit(namesSavePath, second); code != 503 || reason != "names-write-uncertain" {
		t.Fatal("an uncertain write was not reported as such", code, reason)
	}
	faults.after = false
	body = setup.read(t)
	if !body.Available || body.Reason == nil || *body.Reason != "durability-uncertain" || body.Revision != 2 || len(body.Names) != 2 || body.Names[1].Note != "A note alone" || body.Names[1].Name != "" {
		t.Fatal("the read after an uncertain write does not show the visible content", body.Reason)
	}
	for _, members := range []map[string]any{settingsMembers(nameID, "Refused", "", 1), processMembers(opaque("a"), *seen.target(opaque("a")).Binding, "Refused", "", 1)} {
		if code, reason, _ := setup.edit(namesSavePath, members); code != 503 || reason != "names-unavailable" {
			t.Fatal("an edit was taken after an uncertain write", code, reason)
		}
	}
	if w := request(setup.handler, "GET", "/api/v1/snapshot", "127.0.0.1:8123", "", syntheticToken); w.Code != 200 {
		t.Fatal("the dashboard stopped serving after an uncertain write", w.Code)
	}
}

// The lasting hidden choice of a program travels in both process shapes. It is
// stored and served with the entry, replaced together with the name and the
// note under one revision, moved by an explicit choice and gone with the
// entry. The service applies it to nothing: the snapshot returns every process.
func TestProcessHiddenChoiceIsStoredServedMovedAndRemoved(t *testing.T) {
	faults := &namesFaults{}
	setup := newNamesSetup(t, names.Open(faults, "synthetic-host"))
	observed := []model.Process{nameProcess(opaque("a"), programPath, programDir, namesAt), nameProcess(opaque("b"), programPath, programDir, namesAt), nameProcess(opaque("c"), secondPath, programDir, namesAt)}
	setup.observeProcesses(namesAt, observed...)
	seen := setup.read(t)
	worker, other := seen.target(opaque("a")), seen.target(opaque("c"))
	expectRefusal := func(path string, members map[string]any, wantCode int, wantReason string) {
		t.Helper()
		if code, reason, _ := setup.edit(path, members); code != wantCode || reason != wantReason {
			t.Fatalf("got %d %s, want %d %s", code, reason, wantCode, wantReason)
		}
	}
	// Name and note empty with hidden false is no entry.
	expectRefusal(namesSavePath, processMembers(opaque("a"), *worker.Binding, " ", "", 0), 422, "settings-empty")
	if faults.data != nil {
		t.Fatal("a refused create wrote the names file")
	}
	// Only a hidden choice: accepted for a process, with an empty name and note.
	code, _, body := setup.edit(namesSavePath, hiding(processMembers(opaque("a"), *worker.Binding, "", " ", 0)))
	if code != 200 || body.Revision != 1 || len(body.Names) != 1 || !body.Names[0].Hidden || body.Names[0].Name != "" || body.Names[0].Note != "" || body.Names[0].Kind != "process" ||
		body.Names[0].Resolution != "matched" || body.Names[0].Revision != 1 {
		t.Fatal("a hidden choice alone was refused or not served", code)
	}
	nameID := body.Names[0].NameID
	// Both processes of the program carry the entry, and the other program does not.
	if a, b, c := body.target(opaque("a")), body.target(opaque("b")), body.target(opaque("c")); a.NameID == nil || *a.NameID != nameID || b.NameID == nil || *b.NameID != nameID || c.NameID != nil {
		t.Fatal("the hidden entry is not on every process of its program alone")
	}
	// The file holds the choice with digests and no path.
	if stored := string(faults.data); !strings.Contains(stored, `"name":"","note":"","hidden":true,"revision":1`) || strings.Contains(stored, "synthetic/") || strings.Contains(stored, opaque("a")) {
		t.Fatal("the names document does not hold the hidden choice as stored:", stored)
	}
	// The service hides nothing: the snapshot returns every process and listener.
	w := request(setup.handler, "GET", "/api/v1/snapshot", "127.0.0.1:8123", "", syntheticToken)
	var snapshot struct{ Processes, Listeners []map[string]any }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &snapshot) != nil || len(snapshot.Processes) != 3 || len(snapshot.Listeners) != 3 {
		t.Fatal("a saved hidden choice changed the snapshot", w.Code, len(snapshot.Processes))
	}
	// Identical settings change nothing and advance nothing, by either shape.
	for _, same := range []map[string]any{hiding(settingsMembers(nameID, "", "", 1)), hiding(processMembers(opaque("b"), *worker.Binding, " ", "", 1))} {
		if code, _, body = setup.edit(namesSavePath, same); code != 200 || body.Revision != 1 || !body.Names[0].Hidden {
			t.Fatal("identical settings were refused or advanced the revision", code, body.Revision)
		}
	}
	// A name and a note join the choice, which is kept.
	if code, _, body = setup.edit(namesSavePath, hiding(settingsMembers(nameID, "VPN client", "Kept note", 1))); code != 200 || body.Revision != 2 || !body.Names[0].Hidden || body.Names[0].Name != "VPN client" || body.Names[0].Note != "Kept note" {
		t.Fatal("a name and a note beside the hidden choice were refused", code)
	}
	// The choice changes alone: a new revision, the name and the note kept.
	if code, _, body = setup.edit(namesSavePath, settingsMembers(nameID, "VPN client", "Kept note", 2)); code != 200 || body.Revision != 3 || body.Names[0].Revision != 3 || body.Names[0].Hidden || body.Names[0].Name != "VPN client" || body.Names[0].Note != "Kept note" {
		t.Fatal("clearing the hidden choice was refused or changed the other settings", code)
	}
	if code, _, body = setup.edit(namesSavePath, hiding(processMembers(opaque("b"), *worker.Binding, "VPN client", "Kept note", 3))); code != 200 || body.Revision != 4 || body.Names[0].Revision != 4 || !body.Names[0].Hidden || body.Names[0].Name != "VPN client" || body.Names[0].Note != "Kept note" || body.Names[0].NameID != nameID {
		t.Fatal("setting the hidden choice by record was refused or changed the other settings", code)
	}
	// A form that still holds the earlier revision changes neither.
	expectRefusal(namesSavePath, settingsMembers(nameID, "VPN client", "Kept note", 3), 409, "revision-conflict")
	// A save never removes the entry: everything empty with hidden false is refused, and the choice stays.
	expectRefusal(namesSavePath, settingsMembers(nameID, "", "", 4), 422, "settings-empty")
	expectRefusal(namesSavePath, processMembers(opaque("a"), *worker.Binding, "", "", 4), 422, "settings-empty")
	if body = setup.read(t); body.Revision != 4 || !body.Names[0].Hidden || body.Names[0].Name != "VPN client" {
		t.Fatal("a refused save changed the entry")
	}
	// An empty name and note with the choice set are settings.
	if code, _, body = setup.edit(namesSavePath, hiding(settingsMembers(nameID, "", "", 4))); code != 200 || body.Revision != 5 || !body.Names[0].Hidden || body.Names[0].Name != "" || body.Names[0].Note != "" {
		t.Fatal("an empty name and note beside the hidden choice were refused", code)
	}
	if code, _, body = setup.edit(namesSavePath, hiding(settingsMembers(nameID, "VPN client", "Kept note", 5))); code != 200 || body.Revision != 6 {
		t.Fatal("the settings could not be completed again", code)
	}
	// The explicit choice of another program moves the hidden choice with the name and the note.
	reassociate := map[string]any{"nameId": nameID, "ifRevision": 6, "recordId": opaque("c"), "expectedBinding": *other.Binding}
	if code, _, body = setup.edit(namesReassociatePath, reassociate); code != 200 || body.Revision != 7 || !body.Names[0].Hidden || body.Names[0].Name != "VPN client" || body.Names[0].Note != "Kept note" ||
		body.Names[0].Record["executablePath"] != secondPath || body.target(opaque("c")).NameID == nil || *body.target(opaque("c")).NameID != nameID || body.target(opaque("a")).NameID != nil || body.target(opaque("b")).NameID != nil {
		t.Fatal("the reassociation was refused or did not move the settings together", code)
	}
	// A restart reads the choice back from the file.
	reopened := newNamesSetup(t, names.Open(&namesFaults{data: append([]byte{}, faults.data...)}, "synthetic-host"))
	reopened.observeProcesses(namesAt, observed...)
	if again := reopened.read(t); !again.Available || again.Reason != nil || again.Revision != 7 || len(again.Names) != 1 || !again.Names[0].Hidden || again.Names[0].Name != "VPN client" || again.Names[0].Resolution != "matched" {
		t.Fatal("the hidden choice did not survive a restart", again.Reason)
	}
	// While the program is not listed the choice is kept and can be cleared by the entry's ID.
	setup.observeProcesses(namesAt, observed[0])
	if row := setup.read(t).Names[0]; row.Resolution != "not-present" || !row.Hidden {
		t.Fatal("an absent program dropped its hidden choice", row.Resolution)
	}
	if code, _, body = setup.edit(namesSavePath, settingsMembers(nameID, "VPN client", "Kept note", 7)); code != 200 || body.Revision != 8 || body.Names[0].Hidden || body.Names[0].Resolution != "not-present" {
		t.Fatal("the hidden choice of a program that is not listed could not be cleared", code)
	}
	if code, _, body = setup.edit(namesSavePath, hiding(settingsMembers(nameID, "", "", 8))); code != 200 || body.Revision != 9 || !body.Names[0].Hidden {
		t.Fatal("a hidden choice alone could not be saved for a program that is not listed", code)
	}
	// Remove deletes the whole entry, the choice with it.
	if code, _, body = setup.edit(namesRemovePath, map[string]any{"nameId": nameID, "ifRevision": 9}); code != 200 || body.Revision != 10 || len(body.Names) != 0 || strings.Contains(string(faults.data), `"hidden":true`) {
		t.Fatal("the removal was refused or left the hidden choice", code)
	}
	// A hidden choice is never taken for another kind, whatever the entry.
	setup.observeRoutes(namesAt, nameRoute(opaque("e"), "synthetic.example", namesAt))
	route := setup.read(t).target(opaque("e"))
	if code, _, body = setup.edit(namesSavePath, saveMembers("route", opaque("e"), *route.Binding, "Forward", 0)); code != 200 || body.Names[0].Hidden {
		t.Fatal("the route name was refused or served as hidden", code)
	}
	expectRefusal(namesSavePath, hiding(settingsMembers(body.Names[0].NameID, "Forward", "", body.Names[0].Revision)), 422, "kind-mismatch")
	if row := setup.read(t).Names[0]; row.Hidden || row.Kind != "route" {
		t.Fatal("a route entry took a hidden choice")
	}
}

// The answer to an edit is built from the document that edit committed and
// names its subject. A second caller that edits the store after the first
// caller's commit and before its answer is resolved does not appear in that
// answer. The handler asks its clock for the time when it resolves the answer,
// which is the seam this test uses: nothing sleeps and nothing is timed.
func TestEditAnswerIsTheStateTheEditCommittedAndNamesItsSubject(t *testing.T) {
	saved := names.OpenMemory("synthetic-host")
	setup := newNamesSetup(t, saved)
	setup.observeDefinitions(namesAt, model.OK, nameDefinition(opaque("d"), "synthetic.sync.plist", "synthetic.sync", namesAt))
	setup.observeRoutes(namesAt, nameRoute(opaque("e"), "synthetic.example", namesAt))
	setup.observeProcesses(namesAt, nameProcess(opaque("a"), programPath, programDir, namesAt), nameProcess(opaque("b"), secondPath, programDir, namesAt))
	seen := setup.read(t)
	program, other := seen.target(opaque("a")), seen.target(opaque("b"))
	otherProgram := names.Association{Kind: names.KindProcess, Key: *other.Key, Binding: *other.Binding}
	// between runs once, as the second caller, at the first clock reading after
	// the store reached the given revision: after the commit, before the answer.
	var between func()
	var at uint64
	setup.handler.config.Names.Now = func() time.Time {
		if between != nil && saved.View().Revision == at {
			run := between
			between = nil
			run()
		}
		return setup.now
	}
	second := func(revision uint64, run func()) { at, between = revision, run }
	must := func(_ names.Committed, err error) {
		t.Helper()
		if err != nil {
			t.Fatal("the second caller's edit was refused:", err)
		}
	}
	raw := func(path string, members map[string]any) (int, map[string]any) {
		t.Helper()
		data, _ := json.Marshal(members)
		w, _ := namesDo(setup.handler, "POST", namesOrigin+path, string(data), nil)
		var body map[string]any
		if json.Unmarshal(w.Body.Bytes(), &body) != nil {
			t.Fatal("the answer is no JSON object")
		}
		return w.Code, body
	}

	// Sequence A. The first caller creates hidden settings for one program.
	// Before its answer is built, a second caller removes that entry and creates
	// hidden settings for an unrelated program.
	second(1, func() {
		entry := saved.View().Entries[0]
		must(saved.Remove(entry.NameID, entry.Revision))
		must(saved.SaveSettings(otherProgram, names.Settings{Name: "Unrelated program", Hidden: true}, 0))
	})
	code, _, first := setup.edit(namesSavePath, hiding(processMembers(opaque("a"), *program.Binding, "", "", 0)))
	if between != nil {
		t.Fatal("the second caller never ran between the commit and the answer")
	}
	own, found := first.byID(first.Subject)
	if code != 200 || first.Revision != 1 || len(first.Names) != 1 || !found || !own.Hidden || own.Name != "" || own.Revision != 1 || own.Resolution != "matched" ||
		first.target(opaque("a")).NameID == nil || *first.target(opaque("a")).NameID != first.Subject || first.target(opaque("b")).NameID != nil {
		t.Fatal("the answer to the create is not the state that create committed", code, first.Revision, len(first.Names))
	}
	if first.named("Unrelated program").NameID != "" {
		t.Fatal("the second caller's entry appeared in the first caller's answer")
	}
	// The store holds what the second caller left, and a read shows it.
	now := setup.read(t)
	if now.Revision != 3 || len(now.Names) != 1 || now.Names[0].Name != "Unrelated program" || now.Names[0].NameID == first.Subject || now.Subject != "" {
		t.Fatal("the store does not hold the second caller's edits", now.Revision, len(now.Names))
	}
	unrelated := now.Names[0]
	// The first caller's page still holds revision 1 of an entry that is gone: its next edit is the conflict it always was.
	for path, members := range map[string]map[string]any{
		namesSavePath:   settingsMembers(first.Subject, "Too late", "", 1),
		namesRemovePath: {"nameId": first.Subject, "ifRevision": 1},
	} {
		if code, reason, _ := setup.edit(path, members); code != 409 || reason != "revision-conflict" {
			t.Fatal("an edit at a stale revision was taken", path, code, reason)
		}
	}

	// Sequence B. The first caller saves a name alone for the entry. Before its
	// answer is built, a second caller sets the hidden choice of that entry.
	if code, _, body := setup.edit(namesSavePath, settingsMembers(unrelated.NameID, "Unrelated program", "", unrelated.Revision)); code != 200 || body.Revision != 4 || body.Subject != unrelated.NameID {
		t.Fatal("clearing the hidden choice was refused", code)
	}
	second(5, func() {
		must(saved.Replace(unrelated.NameID, names.Settings{Name: "Renamed", Hidden: true}, 5))
	})
	code, _, renamed := setup.edit(namesSavePath, settingsMembers(unrelated.NameID, "Renamed", "", 4))
	own, found = renamed.byID(renamed.Subject)
	if between != nil || code != 200 || renamed.Subject != unrelated.NameID || renamed.Revision != 5 || !found || own.Hidden || own.Name != "Renamed" || own.Revision != 5 {
		t.Fatal("the answer to a name-only save shows another caller's hidden choice", code, renamed.Revision, own.Hidden)
	}
	if row := setup.read(t).Names[0]; !row.Hidden || row.Revision != 6 {
		t.Fatal("the second caller's hidden choice is not in the store")
	}
	// The page's revision 5 is stale now, and the service says so.
	if code, reason, _ := setup.edit(namesSavePath, settingsMembers(unrelated.NameID, "Again", "", 5)); code != 409 || reason != "revision-conflict" {
		t.Fatal("a save at a stale revision was taken", code, reason)
	}

	// Remove: the subject is the removed entry, which the answer no longer
	// lists; an entry a second caller creates meanwhile is not in it either.
	second(7, func() {
		must(saved.SaveSettings(names.Association{Kind: names.KindProcess, Key: *program.Key, Binding: *program.Binding}, names.Settings{Name: "Created meanwhile"}, 0))
	})
	code, _, removed := setup.edit(namesRemovePath, map[string]any{"nameId": unrelated.NameID, "ifRevision": 6})
	if _, listed := removed.byID(removed.Subject); between != nil || code != 200 || removed.Subject != unrelated.NameID || listed || removed.Revision != 7 || len(removed.Names) != 0 {
		t.Fatal("the answer to the removal is not the state that removal committed", code, removed.Revision, len(removed.Names))
	}
	meanwhile := setup.read(t).named("Created meanwhile")
	if meanwhile.NameID == "" || meanwhile.Revision != 8 {
		t.Fatal("the entry created meanwhile is not in the store")
	}

	// Reassociate: the subject is the moved entry, and a second caller's rename
	// of it after the commit is not in the answer.
	second(9, func() {
		must(saved.Replace(meanwhile.NameID, names.Settings{Name: "Renamed after the move"}, 9))
	})
	code, _, moved := setup.edit(namesReassociatePath, map[string]any{"nameId": meanwhile.NameID, "ifRevision": 8, "recordId": opaque("b"), "expectedBinding": *other.Binding})
	own, found = moved.byID(moved.Subject)
	if between != nil || code != 200 || moved.Subject != meanwhile.NameID || !found || own.Name != "Created meanwhile" || own.Revision != 9 || moved.Revision != 9 ||
		moved.target(opaque("b")).NameID == nil || *moved.target(opaque("b")).NameID != meanwhile.NameID {
		t.Fatal("the answer to the reassociation is not the state it committed", code, moved.Revision, own.Name)
	}

	// The other kinds answer the same way: every accepted edit names its subject.
	for kind, record := range map[string]string{"scheduled": opaque("d"), "route": opaque("e")} {
		code, _, created := setup.edit(namesSavePath, saveMembers(kind, record, *seen.target(record).Binding, "First name", 0))
		own, found := created.byID(created.Subject)
		if code != 200 || !found || own.Kind != kind || own.Name != "First name" || own.Revision != created.Revision {
			t.Fatal("a create did not name its subject:", kind, code)
		}
		subject := created.Subject
		// A second caller renames the entry after the first caller's rename committed.
		second(created.Revision+1, func() {
			must(saved.Rename(subject, "Second caller", created.Revision+1))
		})
		code, _, changed := setup.edit(namesSavePath, map[string]any{"nameId": subject, "name": "Renamed", "ifRevision": created.Revision})
		if own, found = changed.byID(changed.Subject); between != nil || code != 200 || changed.Subject != subject || !found || own.Name != "Renamed" || own.Revision != created.Revision+1 {
			t.Fatal("a rename did not answer with the state it committed:", kind, code, own.Name)
		}
		if code, reason, _ := setup.edit(namesSavePath, map[string]any{"nameId": subject, "name": "Stale", "ifRevision": created.Revision + 1}); code != 409 || reason != "revision-conflict" {
			t.Fatal("a rename at a stale revision was taken:", kind, code, reason)
		}
		// An identical name changes nothing and still names the entry.
		current, _ := saved.Lookup(subject)
		code, _, unchanged := setup.edit(namesSavePath, map[string]any{"nameId": subject, "name": "Second caller", "ifRevision": current.Revision})
		if code != 200 || unchanged.Subject != subject || unchanged.Revision != current.Revision {
			t.Fatal("an unchanged rename did not name its subject:", kind, code)
		}
		code, _, gone := setup.edit(namesRemovePath, map[string]any{"nameId": subject, "ifRevision": current.Revision})
		if _, listed := gone.byID(subject); code != 200 || gone.Subject != subject || listed {
			t.Fatal("a removal did not name its subject:", kind, code)
		}
	}

	// The member belongs to edit answers alone. A read keeps its shape, and a refused edit carries no subject.
	w, _ := namesDo(setup.handler, "GET", namesOrigin+namesPath, "", nil)
	var read map[string]any
	if json.Unmarshal(w.Body.Bytes(), &read) != nil || len(read) != 11 {
		t.Fatal("the read answer changed its members", len(read))
	}
	if _, has := read["subject"]; has || read["namesSchemaVersion"] != "2" {
		t.Fatal("the read answer names a subject or changed its schema version")
	}
	code, edited := raw(namesSavePath, hiding(processMembers(opaque("a"), *program.Binding, "", "", 0)))
	subject, isText := edited["subject"].(string)
	if code != 200 || len(edited) != 12 || !isText || !nameIDPattern.MatchString(subject) || edited["namesSchemaVersion"] != "2" {
		t.Fatal("an edit answer does not add exactly the subject", code, len(edited))
	}
	code, refused := raw(namesSavePath, hiding(processMembers(opaque("a"), *program.Binding, "", "", 0)))
	if _, has := refused["subject"]; code != 409 || has || len(refused) != 1 {
		t.Fatal("a refused edit carries more than its error code", code, len(refused))
	}
}

// Fixture mode keeps process settings in memory beside a names file that a
// live run would read. A test cannot observe a stat call, so the decoy is a
// file a live reader would accept: nothing of it is served, and it is not
// changed. The retired explanations file has its own test in api_test.go.
func TestApplicationFixtureProcessSettingsIgnoreTheStateFiles(t *testing.T) {
	assets := fstest.MapFS{"index.html": {Data: []byte("public")}}
	dir := privateTemp(t)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// The host ID of this state directory, as a first fixture run reports it.
	first, err := NewApplication(ApplicationConfig{StateDirectory: dir, Fixture: "healthy", Assets: assets})
	if err != nil {
		t.Fatal(err)
	}
	hostID := first.Store.Snapshot().Host.ID
	first.Close()

	decoyNames := fmt.Sprintf(`{"version":2,"hostId":%q,"revision":1,"entries":[{"nameId":%q,"kind":"process","key":%q,"binding":%q,"name":"Decoy name","note":"Decoy note","hidden":false,"revision":1,"savedAt":"2026-10-06T09:00:00Z"}]}`+"\n",
		hostID, strings.Repeat("1", 32), opaque("a"), opaque("b"))
	decoys := map[string]string{state.NamesName: decoyNames}
	for name, content := range decoys {
		if err = os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// A live reader would take it: the names file is this host's.
	if view := names.OpenFile(dir, hostID).View(); state.NamesPersistent() && (!view.Available || len(view.Entries) != 1 || view.Entries[0].Name != "Decoy name") {
		t.Fatal("the decoy is not a names file a reader would accept", view.Reason)
	}
	untouched := func() {
		t.Helper()
		for name, content := range decoys {
			data, err := os.ReadFile(filepath.Join(dir, name))
			info, statErr := os.Lstat(filepath.Join(dir, name))
			if err != nil || statErr != nil || string(data) != content || info.Mode().Perm() != 0600 {
				t.Fatal("fixture mode touched", name)
			}
		}
		if _, err := os.Lstat(filepath.Join(dir, state.NamesTempName)); !os.IsNotExist(err) {
			t.Fatal("fixture mode wrote a names temp file")
		}
	}

	app, err := NewApplication(ApplicationConfig{StateDirectory: dir, Fixture: "healthy", Assets: assets})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	code, seen := applicationNames(t, app, "GET", namesPath, nil)
	if code != 200 || !seen.Available || seen.Reason != nil || seen.Persistent || seen.Revision != 0 || len(seen.Names) != 0 {
		t.Fatal("fixture mode served the names file of the state directory", code, len(seen.Names))
	}
	var process namesTarget
	for _, target := range seen.Targets {
		if target.Kind == "process" && target.Nameable && target.Current {
			process = target
		}
	}
	if process.Binding == nil || process.Record["executablePath"] != "/fixture/tools/server" || process.Record["cwd"] != "/fixture/project" {
		t.Fatal("the fixture offers no process target")
	}
	code, saved := applicationNames(t, app, "POST", namesSavePath, processMembers(process.RecordID, *process.Binding, "Fixture program", "Fixture note", 0))
	if code != 200 || saved.Persistent || saved.Revision != 1 || len(saved.Names) != 1 || saved.Names[0].Resolution != "matched" || saved.Names[0].Note != "Fixture note" || saved.Names[0].Hidden {
		t.Fatal("fixture mode refused process settings", code, saved.Error)
	}
	untouched()
	nameID := saved.Names[0].NameID
	if code, saved = applicationNames(t, app, "POST", namesSavePath, settingsMembers(nameID, "", "Only the note", 1)); code != 200 || saved.Revision != 2 || saved.Names[0].Name != "" {
		t.Fatal("fixture mode refused a replacement", code, saved.Error)
	}
	if code, saved = applicationNames(t, app, "POST", namesRemovePath, map[string]any{"nameId": nameID, "ifRevision": 2}); code != 200 || len(saved.Names) != 0 {
		t.Fatal("fixture mode refused a removal", code, saved.Error)
	}
	untouched()
	app.Close()
	untouched()
}
