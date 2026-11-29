package names

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// The vectors are the contract the page's own name check is held to as well.
func TestValidateNameFollowsTheSharedVectors(t *testing.T) {
	data, err := os.ReadFile("testdata/name-vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		MaxBytes int `json:"maxBytes"`
		Vectors  []struct {
			Case   string  `json:"case"`
			Input  *string `json:"input"`
			Repeat *struct {
				Unit  string `json:"unit"`
				Count int    `json:"count"`
			} `json:"repeat"`
			Accepted bool    `json:"accepted"`
			Name     *string `json:"name"`
			Reason   *string `json:"reason"`
		} `json:"vectors"`
	}
	if err = json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	if file.MaxBytes != MaxNameBytes || len(file.Vectors) == 0 {
		t.Fatal("the vectors do not state this build's limit")
	}
	for _, vector := range file.Vectors {
		t.Run(vector.Case, func(t *testing.T) {
			if (vector.Input == nil) == (vector.Repeat == nil) || vector.Accepted != (vector.Reason == nil) {
				t.Fatal("malformed vector")
			}
			input := ""
			if vector.Input != nil {
				input = *vector.Input
			} else {
				input = strings.Repeat(vector.Repeat.Unit, vector.Repeat.Count)
			}
			name, problem := ValidateName(input)
			if !vector.Accepted {
				if name != "" || string(problem) != *vector.Reason {
					t.Fatalf("refusal: got %q, %q", name, problem)
				}
				return
			}
			want := input
			if vector.Name != nil {
				want = *vector.Name
			}
			if problem != "" || name != want {
				t.Fatalf("accepted name: got %q, %q", name, problem)
			}
		})
	}
	// Bytes that are not UTF-8 cannot be written into a JSON vector.
	if name, problem := ValidateName("a\xffb"); name != "" || problem != NameCharacters {
		t.Fatal("invalid UTF-8 was accepted")
	}
}

// A note follows the rules of a name through the one shared function: every
// shared vector decides it as it decides a name, except that the bound is the
// note's own and that an empty note is no refusal.
func TestValidateNoteFollowsTheSharedVectors(t *testing.T) {
	data, err := os.ReadFile("testdata/name-vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	type vector struct {
		Case   string  `json:"case"`
		Input  *string `json:"input"`
		Repeat *struct {
			Unit  string `json:"unit"`
			Count int    `json:"count"`
		} `json:"repeat"`
		Accepted bool    `json:"accepted"`
		Name     *string `json:"name"`
		Reason   *string `json:"reason"`
	}
	var file struct {
		NoteMaxBytes int      `json:"noteMaxBytes"`
		Vectors      []vector `json:"vectors"`
		NoteVectors  []vector `json:"noteVectors"`
	}
	if err = json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	if file.NoteMaxBytes != MaxNoteBytes || len(file.Vectors) == 0 || len(file.NoteVectors) == 0 {
		t.Fatal("the vectors do not state this build's note limit")
	}
	input := func(v vector) string {
		if v.Input != nil {
			return *v.Input
		}
		return strings.Repeat(v.Repeat.Unit, v.Repeat.Count)
	}
	refused := 0
	for _, v := range file.Vectors {
		t.Run("name vector/"+v.Case, func(t *testing.T) {
			raw := input(v)
			name, _ := ValidateName(raw)
			note, problem := ValidateNote(raw)
			switch {
			case v.Accepted:
				if problem != "" || note != name {
					t.Fatalf("a text taken as a name is not the same note: got %q, %q", note, problem)
				}
			case *v.Reason == string(NameCharacters):
				refused++
				if note != "" || problem != NameCharacters {
					t.Fatalf("refused characters were taken in a note: got %q, %q", note, problem)
				}
			case *v.Reason == string(NameEmpty):
				if note != "" || problem != "" {
					t.Fatalf("an empty note is a problem: got %q, %q", note, problem)
				}
			default:
				// One byte over the name's bound is well inside the note's.
				if problem != "" || len(note) <= MaxNameBytes || len(note) > MaxNoteBytes {
					t.Fatalf("a note was held to the name's bound: got %d bytes, %q", len(note), problem)
				}
			}
		})
	}
	if refused < 10 {
		t.Fatal("the shared vectors refuse too few character classes for a note:", refused)
	}
	for _, v := range file.NoteVectors {
		t.Run("note vector/"+v.Case, func(t *testing.T) {
			raw := input(v)
			note, problem := ValidateNote(raw)
			if !v.Accepted {
				if note != "" || string(problem) != *v.Reason {
					t.Fatalf("refusal: got %q, %q", note, problem)
				}
				return
			}
			want := raw
			if v.Name != nil {
				want = *v.Name
			}
			if problem != "" || note != want {
				t.Fatalf("accepted note: got %q, %q", note, problem)
			}
		})
	}
	if note, problem := ValidateNote("a\xffb"); note != "" || problem != NameCharacters {
		t.Fatal("invalid UTF-8 was accepted in a note")
	}
	// The settings of a process entry: a name, a note or both, each by its rule.
	for _, test := range []struct {
		name, note string
		want       Settings
		err        error
	}{
		{"  VPN client ", " old product name ", Settings{Name: "VPN client", Note: "old product name"}, nil},
		{"VPN client", "", Settings{Name: "VPN client"}, nil},
		{" ", "only a note", Settings{Note: "only a note"}, nil},
		{"", "", Settings{}, ErrSettingsEmpty},
		{" \t", "\u00a0", Settings{}, ErrSettingsEmpty},
		{strings.Repeat("a", MaxNameBytes+1), "note", Settings{}, ErrNameInvalid},
		{"a\u202eb", "note", Settings{}, ErrNameInvalid},
		{"name", strings.Repeat("a", MaxNoteBytes+1), Settings{}, ErrNoteInvalid},
		{"name", "two\nlines", Settings{}, ErrNoteInvalid},
		{"", "a\u200db", Settings{}, ErrNoteInvalid},
	} {
		if got, err := ValidateSettings(Settings{Name: test.name, Note: test.note}); got != test.want || err != test.err {
			t.Fatalf("settings %q, %q: got %+v, %v", test.name, test.note, got, err)
		}
	}
}

func TestStrictObjectRefusesWhatUnmarshalWouldAccept(t *testing.T) {
	members, err := StrictObject([]byte(" {\"name\": \"a\", \"ifRevision\": 3, \"nested\": {\"a\": 1}} \n"))
	if err != nil || !HasMembers(members, "name", "ifRevision", "nested") || HasMembers(members, "name", "ifRevision") || HasMembers(members, "name", "ifRevision", "other") {
		t.Fatal("a plain object was not read member by member", err)
	}
	if name, ok := StrictString(members["name"]); !ok || name != "a" {
		t.Fatal("string member")
	}
	if revision, ok := StrictRevision(members["ifRevision"]); !ok || revision != 3 {
		t.Fatal("revision member")
	}
	for _, test := range []struct{ name, body string }{
		{"repeated member", `{"name":"a","name":"b"}`},
		{"repeated member in another spelling", `{"name":"a","name":"b"}`},
		{"trailing value", `{"name":"a"} {}`},
		{"trailing text", `{"name":"a"}x`},
		{"array", `[{"name":"a"}]`},
		{"null", `null`},
		{"empty", ``},
		{"unterminated", `{"name":"a"`},
		{"invalid UTF-8", "{\"name\":\"a\xff\"}"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := StrictObject([]byte(test.body)); err == nil {
				t.Fatal("accepted")
			}
		})
	}
	for _, raw := range []string{`1`, `null`, `["a"]`, ``} {
		if _, ok := StrictString(json.RawMessage(raw)); ok {
			t.Fatal("a value that is no string was read as one", raw)
		}
	}
	for raw, want := range map[string]bool{`true`: true, ` false `: false} {
		if value, ok := StrictBool(json.RawMessage(raw)); !ok || value != want {
			t.Fatal("a boolean was not read", raw)
		}
	}
	for _, raw := range []string{`"true"`, `1`, `0`, `null`, `True`, `[true]`, ``} {
		if _, ok := StrictBool(json.RawMessage(raw)); ok {
			t.Fatal("a value that is no boolean was read as one", raw)
		}
	}
	for _, raw := range []string{`0`, `1`, `9007199254740991`} {
		if _, ok := StrictRevision(json.RawMessage(raw)); !ok {
			t.Fatal("a safe integer was refused", raw)
		}
	}
	for _, raw := range []string{`9007199254740992`, `-1`, `01`, `1.0`, `1e3`, `"1"`, `null`, `true`, ``} {
		if _, ok := StrictRevision(json.RawMessage(raw)); ok {
			t.Fatal("a value that is no safe integer was read as one", raw)
		}
	}
}
