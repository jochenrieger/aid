// Package workorg keeps the user's personal Work organization in
// work-organization.json: ordered namespaces with server-issued IDs, and per
// checkout binding an optional namespace and personal display name. It is a
// private presentation overlay. Nothing here enters a control payload, source
// identity or catalogue data, and it holds no path or directory evidence:
// bindings are opaque IDs of setup.json.
package workorg

import (
	"bytes"
	"encoding/json"
	"slices"

	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/setupstore"
)

const (
	// MaxNamespaces bounds the namespaces.
	MaxNamespaces = 64
	// MaxAssignments bounds the assignments.
	MaxAssignments = 2048
	// fileVersion is the version of work-organization.json.
	fileVersion = 1
)

// Legacy migration states.
const (
	MigrationAvailable     = "available"
	MigrationCompleted     = "completed"
	MigrationDismissed     = "dismissed"
	MigrationNotApplicable = "not-applicable"
)

// Migrations is the closed set of legacy migration states.
var Migrations = []string{MigrationAvailable, MigrationCompleted, MigrationDismissed, MigrationNotApplicable}

// Collections are the legacy catalogue collections a migration maps.
var Collections = []string{"customers", "internal", "personal", "friends"}

// Namespace is one flat, private group. Its ID is stable across renaming.
type Namespace struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// Assignment is one binding's personal choices. A null namespace is
// Unassigned; a null display name means the declared name.
type Assignment struct {
	BindingID   string  `json:"bindingId"`
	NamespaceID *string `json:"namespaceId"`
	DisplayName *string `json:"displayName"`
}

// Organization is the payload of work-organization.json.
type Organization struct {
	Namespaces      []Namespace  `json:"namespaces"`
	Assignments     []Assignment `json:"assignments"`
	LegacyMigration string       `json:"legacyMigration"`
}

func cloneString(s *string) *string {
	if s == nil {
		return nil
	}
	v := *s
	return &v
}

func (o Organization) clone() Organization {
	out := Organization{Namespaces: slices.Clone(o.Namespaces), Assignments: make([]Assignment, len(o.Assignments)), LegacyMigration: o.LegacyMigration}
	if out.Namespaces == nil {
		out.Namespaces = []Namespace{}
	}
	for i, a := range o.Assignments {
		out.Assignments[i] = Assignment{BindingID: a.BindingID, NamespaceID: cloneString(a.NamespaceID), DisplayName: cloneString(a.DisplayName)}
	}
	return out
}

// Empty is an organization without namespaces or assignments.
func Empty(migration string) Organization {
	return Organization{Namespaces: []Namespace{}, Assignments: []Assignment{}, LegacyMigration: migration}
}

func list(raw json.RawMessage) ([]json.RawMessage, bool) {
	var rows []json.RawMessage
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' || json.Unmarshal(trimmed, &rows) != nil {
		return nil, false
	}
	return rows, true
}

func nullableString(raw json.RawMessage) (*string, bool) {
	if string(bytes.TrimSpace(raw)) == "null" {
		return nil, true
	}
	value, ok := names.StrictString(raw)
	return &value, ok
}

// Decode reads an organization of exactly its shape at every level and the
// JSON type of each member. It judges no value. The file and the request
// share it. The list bounds are checked here, before values, so an oversized
// list is refused without decoding it further.
func Decode(raw json.RawMessage) (Organization, bool) {
	members, err := names.StrictObject(raw)
	if err != nil || !names.HasMembers(members, "namespaces", "assignments", "legacyMigration") {
		return Organization{}, false
	}
	migration, migrationOK := names.StrictString(members["legacyMigration"])
	spaces, spacesOK := list(members["namespaces"])
	rows, rowsOK := list(members["assignments"])
	if !migrationOK || !spacesOK || !rowsOK {
		return Organization{}, false
	}
	out := Organization{Namespaces: make([]Namespace, 0, len(spaces)), Assignments: make([]Assignment, 0, len(rows)), LegacyMigration: migration}
	for _, row := range spaces {
		fields, err := names.StrictObject(row)
		if err != nil || !names.HasMembers(fields, "id", "label") {
			return Organization{}, false
		}
		id, idOK := names.StrictString(fields["id"])
		label, labelOK := names.StrictString(fields["label"])
		if !idOK || !labelOK {
			return Organization{}, false
		}
		out.Namespaces = append(out.Namespaces, Namespace{ID: id, Label: label})
	}
	for _, row := range rows {
		fields, err := names.StrictObject(row)
		if err != nil || !names.HasMembers(fields, "bindingId", "namespaceId", "displayName") {
			return Organization{}, false
		}
		binding, bindingOK := names.StrictString(fields["bindingId"])
		namespace, namespaceOK := nullableString(fields["namespaceId"])
		display, displayOK := nullableString(fields["displayName"])
		if !bindingOK || !namespaceOK || !displayOK {
			return Organization{}, false
		}
		out.Assignments = append(out.Assignments, Assignment{BindingID: binding, NamespaceID: namespace, DisplayName: display})
	}
	return out, true
}

// The refusals of an organization write. Their texts are the API's codes.
var (
	ErrInvalid              = newError("organization-invalid")
	ErrLabelInvalid         = newError("label-invalid")
	ErrLabelDuplicate       = newError("label-duplicate")
	ErrNamespaceLimit       = newError("namespace-limit")
	ErrAssignmentLimit      = newError("assignment-limit")
	ErrBindingUnknown       = newError("binding-unknown")
	ErrNamespaceUnknown     = newError("namespace-unknown")
	ErrMigrationUnavailable = newError("migration-unavailable")
	ErrConflict             = newError("revision-conflict")
	ErrRevisionLimit        = newError("revision-limit")
	ErrUnavailable          = newError("work-organization-unavailable")
	ErrWriteFailed          = newError("work-organization-write-failed")
	ErrWriteUncertain       = newError("work-organization-write-uncertain")
)

type codeError string

func newError(code string) error  { return codeError(code) }
func (e codeError) Error() string { return string(e) }

// labelsDistinct reports labels that differ under simple case folding.
func labelsDistinct(spaces []Namespace) bool {
	for i, a := range spaces {
		for _, b := range spaces[:i] {
			if equalFold(a.Label, b.Label) {
				return false
			}
		}
	}
	return true
}

// validate judges the values of a decoded organization, apart from the
// references to namespaces that existed before and to setup bindings, which
// the store checks against its own state. known reports a binding of
// setup.json; nil skips that check (the file is read before setup is).
func validate(o Organization, known func(string) bool) error {
	if !slices.Contains(Migrations, o.LegacyMigration) {
		return ErrInvalid
	}
	if len(o.Namespaces) > MaxNamespaces {
		return ErrNamespaceLimit
	}
	if len(o.Assignments) > MaxAssignments {
		return ErrAssignmentLimit
	}
	ids := map[string]bool{}
	for _, space := range o.Namespaces {
		if !setupstore.ValidID(setupstore.PrefixNamespace, space.ID) || ids[space.ID] {
			return ErrInvalid
		}
		ids[space.ID] = true
		if !setupstore.ValidText(space.Label, setupstore.MaxLabelBytes) {
			return ErrLabelInvalid
		}
	}
	if !labelsDistinct(o.Namespaces) {
		return ErrLabelDuplicate
	}
	bindings := map[string]bool{}
	for _, a := range o.Assignments {
		if !setupstore.ValidID(setupstore.PrefixBinding, a.BindingID) || bindings[a.BindingID] {
			return ErrInvalid
		}
		bindings[a.BindingID] = true
		if a.DisplayName != nil && !setupstore.ValidText(*a.DisplayName, setupstore.MaxTitleBytes) {
			return ErrInvalid
		}
		if a.NamespaceID != nil && !ids[*a.NamespaceID] {
			return ErrNamespaceUnknown
		}
		if known != nil && !known(a.BindingID) {
			return ErrBindingUnknown
		}
	}
	return nil
}

// normalize drops assignments that carry no choice.
func normalize(o *Organization) {
	o.Assignments = slices.DeleteFunc(o.Assignments, func(a Assignment) bool { return a.NamespaceID == nil && a.DisplayName == nil })
}

// document is work-organization.json.
type document struct {
	Version      int          `json:"version"`
	HostID       string       `json:"hostId"`
	Revision     uint64       `json:"revision"`
	Organization Organization `json:"organization"`
}

func parseDocument(data []byte, hostID string) (document, names.Reason) {
	members, err := names.StrictObject(data)
	if err != nil {
		return document{}, names.ReasonMalformed
	}
	version, ok := names.StrictRevision(members["version"])
	if !ok || version < 1 {
		return document{}, names.ReasonMalformed
	}
	if version > fileVersion {
		return document{}, names.ReasonNewerVersion
	}
	host, hostOK := names.StrictString(members["hostId"])
	revision, revisionOK := names.StrictRevision(members["revision"])
	if !names.HasMembers(members, "version", "hostId", "revision", "organization") || !hostOK || !revisionOK || revision == 0 {
		return document{}, names.ReasonMalformed
	}
	if host != hostID {
		return document{}, names.ReasonForeignHost
	}
	organization, shaped := Decode(members["organization"])
	if !shaped || validate(organization, nil) != nil || slices.ContainsFunc(organization.Assignments, func(a Assignment) bool { return a.NamespaceID == nil && a.DisplayName == nil }) {
		return document{}, names.ReasonMalformed
	}
	return document{Version: fileVersion, HostID: host, Revision: revision, Organization: organization}, ""
}

func encodeDocument(hostID string, revision uint64, organization Organization) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(document{Version: fileVersion, HostID: hostID, Revision: revision, Organization: organization}); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}
