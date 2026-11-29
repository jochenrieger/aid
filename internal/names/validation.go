// Package names keeps the user's saved names for scheduled jobs, routes and
// processes: the rules of a name and of a note, the store with its file
// format, and the resolution of stored names against a cached snapshot. It collects nothing and reads no
// host state besides its own names file.
package names

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxNameBytes bounds a trimmed name in UTF-8 bytes.
const MaxNameBytes = 120

// MaxNoteBytes bounds the trimmed note of a process entry in UTF-8 bytes.
const MaxNoteBytes = 240

// MaxRevision is the largest revision: the largest integer the page holds
// exactly.
const MaxRevision = 1<<53 - 1

// NameProblem says why a name is refused. The empty value is no problem.
type NameProblem string

const (
	// NameEmpty is a name without any character after trimming.
	NameEmpty NameProblem = "empty"
	// NameTooLong is a trimmed name beyond MaxNameBytes.
	NameTooLong NameProblem = "too-long"
	// NameCharacters is a name the page would have to rewrite to show, or
	// one without a visible character.
	NameCharacters NameProblem = "characters"
)

// pageSpace is what String.prototype.trim removes in the page: the ECMAScript
// white space and line terminator code points. The next-line control U+0085
// is not among them and the byte order mark U+FEFF is.
func pageSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0x00a0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

// blankLetter reports a letter or symbol that draws nothing: a name made of
// them would be invisible.
func blankLetter(r rune) bool {
	return r == 0x115f || r == 0x1160 || r == 0x3164 || r == 0xffa0 || r == 0x2800
}

// ValidateName trims a name as the page does and returns it, or says why it
// is refused. Nothing is escaped or rewritten: invalid UTF-8, the replacement
// character a decoder puts in its place, a control, format, direction or
// separator character and a name without a visible character are refused, so
// a stored name is shown exactly as it was typed. testdata/name-vectors.json
// pins the rules for this function and for the page.
func ValidateName(raw string) (string, NameProblem) {
	return validateText(raw, MaxNameBytes)
}

// ValidateNote holds a note to the rules of a name, on one line and within
// MaxNoteBytes. Unlike a name it may be empty: a note that is empty after
// trimming is no note and no problem.
func ValidateNote(raw string) (string, NameProblem) {
	note, problem := validateText(raw, MaxNoteBytes)
	if problem == NameEmpty {
		return "", ""
	}
	return note, problem
}

// validateText is the one check of the user's own text, for a name and for a
// note: only the byte bound differs.
func validateText(raw string, maxBytes int) (string, NameProblem) {
	if !utf8.ValidString(raw) {
		return "", NameCharacters
	}
	name := strings.TrimFunc(raw, pageSpace)
	if name == "" {
		return "", NameEmpty
	}
	if len(name) > maxBytes {
		return "", NameTooLong
	}
	visible := false
	for _, r := range name {
		if r == utf8.RuneError || r == 0x034f || r == 0x2028 || r == 0x2029 || unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Cf, r) {
			return "", NameCharacters
		}
		if !blankLetter(r) && (unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsPunct(r) || unicode.IsSymbol(r)) {
			visible = true
		}
	}
	if !visible {
		return "", NameCharacters
	}
	return name, ""
}

var errStrict = errors.New("not one strict JSON object")

// StrictObject decodes exactly one JSON object into its raw member values. A
// member that repeats, invalid UTF-8, anything behind the object and anything
// but an object are errors: json.Unmarshal alone would keep the last of two
// members and replace invalid bytes. The caller checks the member names.
func StrictObject(data []byte) (map[string]json.RawMessage, error) {
	if !utf8.Valid(data) {
		return nil, errStrict
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, errStrict
	}
	members := map[string]json.RawMessage{}
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return nil, errStrict
		}
		if _, repeated := members[key]; repeated {
			return nil, errStrict
		}
		var value json.RawMessage
		if err = decoder.Decode(&value); err != nil {
			return nil, errStrict
		}
		members[key] = value
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return nil, errStrict
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errStrict
	}
	return members, nil
}

// HasMembers reports whether the object has exactly the named members.
func HasMembers(members map[string]json.RawMessage, names ...string) bool {
	if len(members) != len(names) {
		return false
	}
	for _, name := range names {
		if _, present := members[name]; !present {
			return false
		}
	}
	return true
}

// StrictString reads a raw member that must be a JSON string.
func StrictString(raw json.RawMessage) (string, bool) {
	raw = bytes.TrimSpace(raw)
	var value string
	if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &value) != nil {
		return "", false
	}
	return value, true
}

// StrictBool reads a raw member that must be a JSON boolean.
func StrictBool(raw json.RawMessage) (bool, bool) {
	switch string(bytes.TrimSpace(raw)) {
	case "true":
		return true, true
	case "false":
		return false, true
	}
	return false, false
}

var plainInteger = regexp.MustCompile(`^(0|[1-9][0-9]{0,15})$`)

// StrictRevision reads a raw member that must be a plain decimal integer of
// at most MaxRevision: no sign, fraction, exponent or leading zero.
func StrictRevision(raw json.RawMessage) (uint64, bool) {
	raw = bytes.TrimSpace(raw)
	if !plainInteger.Match(raw) {
		return 0, false
	}
	value, err := strconv.ParseUint(string(raw), 10, 64)
	return value, err == nil && value <= MaxRevision
}
