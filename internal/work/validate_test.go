package work

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// document builds a projection around one entry given as JSON members.
func document(entry string) []byte {
	return []byte(`{"schema":"cag-directory/1","metadata_at":"2026-10-13T09:00:00+00:00","generated_at":"2026-10-13T09:00:00+00:00","projects":[{"id":"a","record_key":"project:a","name":"A","kind":"project"` + entry + `}]}`)
}

func TestValidationFollowsTheFormerHostFieldForField(t *testing.T) {
	ref := `{"id":"a","name":"A","record_key":"project:a"}`
	for _, entry := range []string{
		``, `,"kind":"tool"`, `,"unknown_extension":{"deep":[1,null,"x"]}`,
		`,"collection":"helpers"`, `,"collection":"unclassified"`,
		`,"short_description":null`, `,"short_description":""`, `,"short_description":"` + strings.Repeat("ä", 240) + `"`, `,"short_description":"` + strings.Repeat("\U0001F600", 240) + `"`,
		`,"cover":null`, `,"cover":{}`, `,"cover":{"file":null,"url":null}`, `,"cover":{"file":"a.png","source":"Manual","captured_at":"x","more":"y"}`,
		`,"tool_kind":null`, `,"tool_kind":"workflow"`, `,"owner":null`, `,"owner":` + ref, `,"owner":{"id":"","name":"","record_key":"","extra":1}`,
		`,"tool_use":"unknown"`, `,"tool_use":"cross-project"`, `,"applies_to":[]`, `,"applies_to":[` + strings.TrimSuffix(strings.Repeat(ref+",", 32), ",") + `]`,
		`,"entry_instructions":[]`, `,"entry_instructions":[{"kind":"skill","name":"s","extra":1},{"kind":"workflow","name":""}]`,
		`,"endpoints":[]`, `,"endpoints":[{"url":"https://example.com","state":"ready"},{"url":""}]`,
		`,"run_commands":[{"command":"synthetic","label":null}]`,
		`,"capabilities":[]`, `,"capabilities":["text","",{"name":"n"},{},["nested"]]`,
		`,"pinned":true,"purpose":7,"work_areas":null,"scope":[]`,
	} {
		if _, ok := validate(document(entry)); !ok {
			t.Error("valid entry refused:", entry)
		}
	}
	for _, entry := range []string{
		`,"id":1`, `,"id":null`, `,"record_key":[]`, `,"name":{}`, `,"kind":"skill"`, `,"kind":null`,
		`,"collection":null`, `,"collection":"other"`, `,"collection":7`,
		`,"short_description":7`, `,"short_description":"` + strings.Repeat("a", 241) + `"`,
		`,"cover":[]`, `,"cover":"a.png"`, `,"cover":7`, `,"cover":{"file":"A.png"}`, `,"cover":{"file":"../a.png"}`, `,"cover":{"file":7}`, `,"cover":{"file":"a.png","source":7}`, `,"cover":{"file":"a.gif"}`,
		`,"tool_kind":"tool"`, `,"tool_kind":7`, `,"owner":"a"`, `,"owner":[]`, `,"owner":{"id":"a","name":"A"}`, `,"owner":{"id":"a","name":"A","record_key":null}`,
		`,"tool_use":null`, `,"tool_use":"other"`, `,"applies_to":null`, `,"applies_to":{}`, `,"applies_to":[null]`, `,"applies_to":[` + strings.TrimSuffix(strings.Repeat(ref+",", 33), ",") + `]`,
		`,"entry_instructions":null`, `,"entry_instructions":[{"kind":"cli","name":"s"}]`, `,"entry_instructions":[{"kind":"skill"}]`, `,"entry_instructions":[[]]`,
		`,"entry_instructions":[` + strings.TrimSuffix(strings.Repeat(`{"kind":"skill","name":"s"},`, 65), ",") + `]`,
		`,"endpoints":null`, `,"endpoints":[{"url":null}]`, `,"endpoints":["https://example.com"]`, `,"endpoints":[[]]`,
		`,"run_commands":{}`, `,"run_commands":[{"label":"x"}]`,
		`,"capabilities":null`, `,"capabilities":[null]`, `,"capabilities":[7]`, `,"capabilities":[true]`,
	} {
		if _, ok := validate(document(entry)); ok {
			t.Error("invalid entry accepted:", entry)
		}
	}
	valid := string(document(``))
	for label, data := range map[string]string{
		"empty": ``, "null": `null`, "array": `[]`, "text": `"cag-directory/1"`, "truncated": valid[:len(valid)-1], "trailing": valid + `{}`,
		"schema":         strings.Replace(valid, "cag-directory/1", "cag-directory/2", 1),
		"no metadata":    strings.Replace(valid, `"metadata_at":"2026-10-13T09:00:00+00:00",`, ``, 1),
		"bad metadata":   strings.Replace(valid, `"metadata_at":"2026-10-13T09:00:00+00:00"`, `"metadata_at":"yesterday"`, 1),
		"number date":    strings.Replace(valid, `"generated_at":"2026-10-13T09:00:00+00:00"`, `"generated_at":1760000000`, 1),
		"projects":       `{"schema":"cag-directory/1","metadata_at":"2026-10-13T09:00:00Z","generated_at":"2026-10-13T09:00:00Z","projects":{}}`,
		"no projects":    `{"schema":"cag-directory/1","metadata_at":"2026-10-13T09:00:00Z","generated_at":"2026-10-13T09:00:00Z"}`,
		"entry is null":  `{"schema":"cag-directory/1","metadata_at":"2026-10-13T09:00:00Z","generated_at":"2026-10-13T09:00:00Z","projects":[null]}`,
		"entry is array": `{"schema":"cag-directory/1","metadata_at":"2026-10-13T09:00:00Z","generated_at":"2026-10-13T09:00:00Z","projects":[[]]}`,
	} {
		if _, ok := validate([]byte(data)); ok {
			t.Error("invalid projection accepted:", label)
		}
	}
	for _, stamp := range []string{"2026-10-13T09:00:00Z", "2026-10-13T09:00:00.123456+02:00", "2026-10-13T09:00:00", "2026-10-13T09:00", "2026-10-13"} {
		if _, ok := validate([]byte(strings.Replace(valid, `"metadata_at":"2026-10-13T09:00:00+00:00"`, `"metadata_at":"`+stamp+`"`, 1))); !ok {
			t.Error("timestamp refused:", stamp)
		}
	}
	entry := `{"id":"a","record_key":"project:a","name":"A","kind":"project"}`
	many := func(n int) []byte {
		return []byte(`{"schema":"cag-directory/1","metadata_at":"2026-10-13T09:00:00Z","generated_at":"2026-10-13T09:00:00Z","projects":[` + strings.TrimSuffix(strings.Repeat(entry+",", n), ",") + `]}`)
	}
	if _, ok := validate(many(entryLimit)); !ok {
		t.Error("the entry limit itself was refused")
	}
	if _, ok := validate(many(entryLimit + 1)); ok {
		t.Error("more entries than the limit were accepted")
	}
}

func TestValidationCollectsCoversAndConnectionFacts(t *testing.T) {
	view, ok := validate([]byte(`{"schema":"cag-directory/1","metadata_at":"2026-10-13T09:00:00Z","generated_at":"2026-10-13T09:00:00Z","last_attempt":{"success":false},"projects":[
		{"id":"a","record_key":"a","name":"A","kind":"project","cover":{"file":"a.png"}},{"id":"b","record_key":"b","name":"B","kind":"tool","cover":{"file":"b.webp"}},{"id":"c","record_key":"c","name":"C","kind":"tool","cover":{"url":"x"}}]}`))
	if !ok || len(view.covers) != 2 || !view.attemptFailed || !view.metadataAt.Equal(time.Date(2026, 10, 13, 9, 0, 0, 0, time.UTC)) {
		t.Fatal("covers or connection facts", view, ok)
	}
	if _, named := view.covers["a.png"]; !named {
		t.Fatal("cover not collected")
	}
	// Anything but a literal false leaves the attempt as not failed.
	for _, attempt := range []string{`null`, `"failed"`, `[]`, `{}`, `{"success":null}`, `{"success":0}`, `{"success":"false"}`, `{"success":true}`} {
		view, ok = validate([]byte(`{"schema":"cag-directory/1","metadata_at":"2026-10-13T09:00:00Z","generated_at":"2026-10-13T09:00:00Z","last_attempt":` + attempt + `,"projects":[]}`))
		if !ok || view.attemptFailed {
			t.Fatal("attempt read as failed:", attempt)
		}
	}
}

func TestFixturesAreValidProjectionsForEveryGroup(t *testing.T) {
	now := time.Date(2026, 10, 13, 9, 0, 0, 0, time.UTC)
	for preset, state := range map[string]string{"healthy": "connected", "partial": "connected", "hostile": "connected", "coverage": "connected", "stale": "offline", "unavailable": "offline", "empty": "connected", "initializing": "connected"} {
		s := New(Config{Fixture: preset, now: func() time.Time { return now }})
		e := s.View()
		view, ok := validate(e.Directory)
		if e.Status != "ok" || e.Reason != nil || !ok || e.Connection.State != state {
			t.Fatal("fixture", preset, e.Status, e.Connection)
		}
		// The fixture's state does not age with the instance.
		now = now.Add(time.Hour)
		if s.View().Connection.State != state {
			t.Fatal("fixture connection changed with time", preset)
		}
		data, contentType, served := s.Thumbnail(FixtureCover)
		if empty := preset == "empty" || preset == "initializing"; served == empty || len(view.covers) == 1 == empty {
			t.Fatal("fixture cover", preset, served)
		}
		if served && (contentType != "image/png" || !bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n"))) {
			t.Fatal("fixture cover is not a PNG")
		}
		if _, _, other := s.Thumbnail("other.png"); other {
			t.Fatal("fixture served an unnamed cover")
		}
	}
	var directory struct {
		Projects []struct {
			Kind, Collection string
			ToolKind         *string `json:"tool_kind"`
		}
	}
	if json.Unmarshal(New(Config{Fixture: "healthy"}).View().Directory, &directory) != nil {
		t.Fatal("fixture does not decode")
	}
	seen := map[string]bool{}
	for _, entry := range directory.Projects {
		switch {
		case entry.Kind == "tool" && entry.ToolKind != nil && *entry.ToolKind == "skill":
			seen["skills"] = true
		case entry.Kind == "tool" || entry.Collection == "helpers":
			seen["helper"] = true
		case entry.Collection == "unclassified":
			seen["unassigned"] = true
		default:
			seen["projects"] = true
		}
	}
	if len(seen) != 4 {
		t.Fatal("fixture does not fill every launcher group", seen)
	}
}
