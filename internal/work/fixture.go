package work

import (
	"encoding/base64"
	"encoding/json"
	"time"
)

// FixtureCover is the one cover the synthetic projection names.
const FixtureCover = "synthetic-cover.png"

// fixtureCover is a 1x1 PNG held in source. Fixture mode opens no file.
func fixtureCover() []byte {
	data, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==")
	return data
}

// fixtureDirectory is a synthetic projection with an entry for each launcher
// group: helpers, projects, skills and unassigned. Favourites and All follow
// from those in the browser. The stale and unavailable presets age the
// metadata or fail the last attempt; empty and initializing hold no entry.
func fixtureDirectory(preset string, now time.Time) json.RawMessage {
	stamp := now.UTC().Format(time.RFC3339)
	metadata, attempt := stamp, object{"success": true, "attempted_at": stamp}
	switch preset {
	case "stale":
		metadata = now.Add(-time.Hour).UTC().Format(time.RFC3339)
	case "unavailable":
		attempt = object{"success": false, "attempted_at": stamp, "errors": []string{"Synthetic collector failure."}}
	}
	endpoint := func(label, state string) object {
		return object{"id": label, "label": label, "url": "https://example.com/" + label, "state": state, "checked_at": stamp, "expires_at": "2099-01-01T00:00:00Z", "check": "HTTP response"}
	}
	entry := func(id, kind, name, purpose, collection, scope string, more object) object {
		e := object{"id": id, "record_key": kind + ":" + id, "name": name, "purpose": purpose, "kind": kind, "collection": collection, "scope": scope,
			"short_description": nil, "cover": nil, "tool_kind": nil, "owner": nil, "tool_use": "unknown", "applies_to": []any{}, "involvement": "active",
			"work_areas": []string{}, "capabilities": []string{}, "endpoints": []any{}, "run_commands": []any{}, "entry_instructions": []any{}, "metadata_at": stamp}
		for key, value := range more {
			e[key] = value
		}
		return e
	}
	atlas := object{"id": "studio-atlas", "name": "Studio atlas", "record_key": "project:studio-atlas"}
	entries := []any{
		entry("field-notes", "project", "Field notes", "Keep the articles, references and ideas you want to find again.", "personal", "personal", object{
			"short_description": "Synthetic personal project with a cover.", "cover": object{"file": FixtureCover, "source": "Manual thumbnail", "captured_at": stamp},
			"work_areas": []string{"research"}, "capabilities": []string{"Save links"}, "endpoints": []any{endpoint("local", "unreachable"), endpoint("live", "ready")},
			"run_commands": []any{object{"label": "Start", "command": "synthetic start"}}}),
		entry("studio-atlas", "project", "Studio atlas", "Explore selected work and the thinking behind it.", "internal", "agency", object{"involvement": "parked", "endpoints": []any{endpoint("live", "reachable")}}),
		entry("northwind", "project", "Northwind portal", "A shared workspace for a fictional customer.", "customers", "customer", object{"customer": "Example customer", "involvement": "to-review", "endpoints": []any{endpoint("live", "auth-required")}}),
		entry("garden-plan", "project", "Garden plan", "A fictional friend's planting calendar.", "friends", "personal", nil),
		entry("desk-clock", "project", "Desk clock", "A small everyday helper application.", "helpers", "personal", object{"endpoints": []any{endpoint("local", "ready")}}),
		entry("type-check", "tool", "Type check", "Inspect font coverage before a handover.", "unclassified", "agency", object{"tool_kind": "cli", "owner": atlas, "tool_use": "project-specific", "applies_to": []any{atlas},
			"run_commands": []any{object{"label": "Run", "command": "synthetic type-check"}}}),
		entry("image-brief", "tool", "Image brief", "Turn a description into an image brief.", "skills", "personal", object{"tool_kind": "skill", "tool_use": "cross-project", "work_areas": []string{"media-workflows"},
			"entry_instructions": []any{object{"kind": "skill", "name": "image-brief"}}}),
		entry("release-notes", "tool", "Release notes", "Draft release notes from a change list.", "skills", "agency", object{"tool_kind": "workflow", "entry_instructions": []any{object{"kind": "workflow", "name": "release-notes"}}}),
		entry("weekend-index", "project", "Weekend index", "Collect places to visit on a free afternoon.", "unclassified", "personal", object{"involvement": "parked"}),
		entry("archive-kit", "project", "Archive kit", "Examples from a completed experiment.", "unclassified", "unknown", object{"lifecycle": "reference"}),
	}
	if preset == "empty" || preset == "initializing" {
		entries = []any{}
	}
	data, _ := json.Marshal(object{"schema": DirectorySchema, "generated_at": stamp, "metadata_at": metadata, "generation": 1, "coverage": object{}, "warnings": []string{},
		"last_attempt": attempt, "projects": entries, "involvement_labels": object{"active": "Active", "parked": "Parked", "to-review": "To review"}})
	return data
}
