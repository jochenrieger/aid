package work

import (
	"bytes"
	"encoding/json"
	"io"
	"slices"
	"time"
	"unicode/utf8"
)

const entryLimit = 8192

var collections = []string{"helpers", "personal", "customers", "friends", "internal", "skills", "unclassified"}
var toolKinds = []string{"app", "cli", "script", "skill", "workflow"}
var toolUses = []string{"cross-project", "project-specific", "unknown"}
var instructionKinds = []string{"skill", "workflow"}

// projection is what the service keeps of a validated directory besides its
// bytes: the covers it names and the facts the connection state depends on.
type projection struct {
	covers map[string]struct{}
	// projects are the project entries. The slice is never changed after
	// validation.
	projects      []CatalogueProject
	metadataAt    time.Time
	attemptFailed bool
}

type object = map[string]any

// connection applies the catalogue's rule: a failed collection attempt or
// metadata older than StaleAfter is offline with the last-good data.
func (p projection) connection(now time.Time) Connection {
	if p.attemptFailed {
		return Connection{State: "offline", Message: "The last update of the project list failed. Showing the last good list."}
	}
	if now.Sub(p.metadataAt) > StaleAfter {
		return Connection{State: "offline", Message: "The project list has not been updated for over 15 minutes. Its source may have stopped."}
	}
	return Connection{State: "connected", Message: "The saved project list is current."}
}

// timestamp reads the ISO forms the former host's date parser took: with an
// offset, without one as local time, and a date alone as UTC. The catalogue
// service writes the first. Other date spellings are refused.
func timestamp(value string) (time.Time, error) {
	if at, err := time.Parse(time.RFC3339, value); err == nil {
		return at, nil
	}
	for _, layout := range []string{"2006-01-02T15:04:05", "2006-01-02T15:04"} {
		if at, err := time.ParseInLocation(layout, value, time.Local); err == nil {
			return at, nil
		}
	}
	return time.Parse(time.DateOnly, value)
}

func text(value any) bool { _, ok := value.(string); return ok }

// oneOf accepts a string of the vocabulary. An absent member is the caller's
// decision.
func oneOf(value any, vocabulary []string) bool {
	s, ok := value.(string)
	return ok && slices.Contains(vocabulary, s)
}

func reference(value any) bool {
	ref, ok := value.(object)
	return ok && text(ref["id"]) && text(ref["name"]) && text(ref["record_key"])
}

// list accepts an absent member or an array of at most limit valid items.
// A limit of zero means the entry limit of the projection bounds it alone.
func list(entry object, key string, limit int, valid func(any) bool) bool {
	value, present := entry[key]
	if !present {
		return true
	}
	items, ok := value.([]any)
	if !ok || limit > 0 && len(items) > limit {
		return false
	}
	for _, item := range items {
		if !valid(item) {
			return false
		}
	}
	return true
}

func member(key string) func(any) bool {
	return func(value any) bool {
		row, ok := value.(object)
		return ok && text(row[key])
	}
}

// validate checks the projection field for field as the launcher's former
// host did. It adds, renames and derives nothing: the bytes are served as
// they were read.
func validate(data []byte) (projection, bool) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	var value any
	if decoder.Decode(&value) != nil {
		return projection{}, false
	}
	if _, err := decoder.Token(); err != io.EOF {
		return projection{}, false
	}
	row, ok := value.(object)
	if !ok || (row["schema"] != DirectorySchema && row["schema"] != "cag-directory/1") {
		return projection{}, false
	}
	view := projection{covers: map[string]struct{}{}}
	covered := map[string]bool{}
	var err error
	metadataAt, _ := row["metadata_at"].(string)
	generatedAt, _ := row["generated_at"].(string)
	if view.metadataAt, err = timestamp(metadataAt); err != nil {
		return projection{}, false
	}
	if _, err = timestamp(generatedAt); err != nil {
		return projection{}, false
	}
	if attempt, ok := row["last_attempt"].(object); ok {
		view.attemptFailed = attempt["success"] == false
	}
	entries, ok := row["projects"].([]any)
	if !ok || len(entries) > entryLimit {
		return projection{}, false
	}
	for _, item := range entries {
		entry, ok := item.(object)
		if !ok || !validEntry(entry, view.covers) {
			return projection{}, false
		}
		if entry["kind"] != "project" {
			continue
		}
		project := CatalogueProject{Key: entry["record_key"].(string), ID: entry["id"].(string)}
		if cover, _ := entry["cover"].(object); cover != nil {
			if file, _ := cover["file"].(string); file != "" {
				covered[project.ID] = true
			}
		}
		view.projects = append(view.projects, project)
	}
	for i := range view.projects {
		view.projects[i].Covered = covered[view.projects[i].ID]
	}
	return view, true
}

func validEntry(entry object, covers map[string]struct{}) bool {
	if !text(entry["id"]) || !text(entry["record_key"]) || !text(entry["name"]) || !oneOf(entry["kind"], []string{"project", "tool"}) {
		return false
	}
	if value, present := entry["collection"]; present && !oneOf(value, collections) {
		return false
	}
	if value := entry["short_description"]; value != nil {
		description, ok := value.(string)
		if !ok || utf8.RuneCountInString(description) > 240 {
			return false
		}
	}
	if value := entry["cover"]; value != nil {
		cover, ok := value.(object)
		if !ok {
			return false
		}
		for key, field := range cover {
			if field == nil {
				continue
			}
			name, ok := field.(string)
			if !ok || key == "file" && !thumbnailName.MatchString(name) {
				return false
			}
			if key == "file" {
				covers[name] = struct{}{}
			}
		}
	}
	if value := entry["tool_kind"]; value != nil && !oneOf(value, toolKinds) {
		return false
	}
	if value := entry["owner"]; value != nil && !reference(value) {
		return false
	}
	if value, present := entry["tool_use"]; present && !oneOf(value, toolUses) {
		return false
	}
	return list(entry, "applies_to", 32, reference) &&
		list(entry, "entry_instructions", 64, func(value any) bool {
			instruction, ok := value.(object)
			return ok && oneOf(instruction["kind"], instructionKinds) && text(instruction["name"])
		}) &&
		list(entry, "endpoints", 0, member("url")) &&
		list(entry, "run_commands", 0, member("command")) &&
		list(entry, "capabilities", 0, func(value any) bool {
			switch value.(type) {
			case string, object, []any:
				return true
			}
			return false
		})
}

// ValidDirectory checks external producer output against the Work reader's contract.
func ValidDirectory(data []byte) bool {
	if len(data) > ProjectionLimit {
		return false
	}
	_, valid := validate(data)
	return valid
}
