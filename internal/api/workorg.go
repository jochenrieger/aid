package api

import (
	"encoding/json"
	"net/http"

	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/setupstore"
	"github.com/jochenrieger/aid/internal/workorg"
)

const (
	workOrganizationPath        = "/api/v1/work/organization"
	workOrganizationSavePath    = "/api/v1/work/organization/save"
	workOrganizationCreatePath  = "/api/v1/work/organization/namespaces/create"
	workOrganizationMigratePath = "/api/v1/work/organization/migrate"
)

// WorkOrganizationSchema names the organization envelope.
const WorkOrganizationSchema = "aid.work-organization/1"

// WorkOrganizationBodyLimit bounds the body of an organization POST.
const WorkOrganizationBodyLimit = 1 << 20

// workOrganizationErrorCodes is the closed set of codes the organization
// routes answer with besides the general ones of every route.
var workOrganizationErrorCodes = []string{"bad-request", "origin-required", "body-limit", "unsupported-media-type",
	workorg.ErrInvalid.Error(), workorg.ErrLabelInvalid.Error(), workorg.ErrLabelDuplicate.Error(), workorg.ErrNamespaceLimit.Error(),
	workorg.ErrAssignmentLimit.Error(), workorg.ErrBindingUnknown.Error(), workorg.ErrNamespaceUnknown.Error(), workorg.ErrMigrationUnavailable.Error(),
	workorg.ErrConflict.Error(), workorg.ErrRevisionLimit.Error(), workorg.ErrUnavailable.Error(), workorg.ErrWriteFailed.Error(), workorg.ErrWriteUncertain.Error(),
	names.ErrResponseLimit.Error()}

// organizationBinding is a binding as the organization sees it: no path.
type organizationBinding struct {
	BindingID string  `json:"bindingId"`
	RecordKey string  `json:"recordKey"`
	ProjectID *string `json:"projectId"`
	State     string  `json:"state"`
}

// workOrganizationResponse is the envelope of the read and of an accepted
// write. Unavailable: available false, a reason, revision 0 and no
// organization. Nothing saved: revision 0 and the empty organization with the
// legacy migration state a first write would record.
type workOrganizationResponse struct {
	Schema       string                `json:"schema"`
	Available    bool                  `json:"available"`
	Persistent   bool                  `json:"persistent"`
	Reason       *names.Reason         `json:"reason"`
	Revision     uint64                `json:"revision"`
	Organization *workorg.Organization `json:"organization"`
	Bindings     []organizationBinding `json:"bindings"`
}

// initialMigration is the legacy migration state a first organization write
// records: available only when the applied external provider has records in
// the legacy collections.
func initialMigration(store *setupstore.Store, view setupstore.View) string {
	if store != nil && store.LegacyRecords(view) {
		return workorg.MigrationAvailable
	}
	return workorg.MigrationNotApplicable
}

func organizationEnvelope(service *Setup, view workorg.View, setup setupstore.View) workOrganizationResponse {
	out := workOrganizationResponse{Schema: WorkOrganizationSchema, Available: view.Available, Persistent: view.Persistent, Reason: view.Reason, Revision: view.Revision, Bindings: []organizationBinding{}}
	if view.Available {
		organization := view.Organization
		if organization == nil {
			empty := workorg.Empty(initialMigration(service.Store, setup))
			organization = &empty
		}
		out.Organization = organization
	}
	if service.Store != nil && setup.Setup != nil {
		check := service.Store.Check(setup)
		for _, b := range setup.Setup.Bindings {
			state := setupstore.StateUnresolved
			if checked, ok := check.Bindings[b.BindingID]; ok {
				state = checked.State
			}
			out.Bindings = append(out.Bindings, organizationBinding{BindingID: b.BindingID, RecordKey: b.RecordKey, ProjectID: b.ProjectID, State: state})
		}
	}
	return out
}

// serveOrganization answers from memory.
func (h *Handler) serveOrganization(w http.ResponseWriter) {
	service := h.config.Setup
	if service == nil || service.Organization == nil {
		reason := names.ReasonDisabled
		h.write(w, http.StatusOK, workOrganizationResponse{Schema: WorkOrganizationSchema, Reason: &reason, Bindings: []organizationBinding{}})
		return
	}
	var setup setupstore.View
	if service.Store != nil {
		setup = service.Store.View()
	}
	h.write(w, http.StatusOK, organizationEnvelope(service, service.Organization.View(), setup))
}

type organizationCreated struct {
	workOrganizationResponse
	Created string `json:"created"`
}

type organizationMigrated struct {
	workOrganizationResponse
	Created []workorg.Created `json:"created"`
	Skipped []workorg.Skipped `json:"skipped"`
}

// presets reads [{collection, label}].
func presets(raw json.RawMessage) ([]workorg.Preset, bool) {
	var rows []json.RawMessage
	if len(raw) == 0 || raw[0] != '[' || json.Unmarshal(raw, &rows) != nil || len(rows) > len(workorg.Collections) {
		return nil, false
	}
	out := []workorg.Preset{}
	for _, row := range rows {
		fields, err := names.StrictObject(row)
		if err != nil || !names.HasMembers(fields, "collection", "label") {
			return nil, false
		}
		collection, collectionOK := names.StrictString(fields["collection"])
		label, labelOK := names.StrictString(fields["label"])
		if !collectionOK || !labelOK {
			return nil, false
		}
		out = append(out, workorg.Preset{Collection: collection, Label: label})
	}
	return out, true
}

// bindingIDs reads an array of strings; the store judges each value.
func bindingIDs(raw json.RawMessage) ([]string, bool) {
	var rows []json.RawMessage
	if len(raw) == 0 || raw[0] != '[' || json.Unmarshal(raw, &rows) != nil || len(rows) > workorg.MaxAssignments {
		return nil, false
	}
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		value, ok := names.StrictString(row)
		if !ok {
			return nil, false
		}
		out = append(out, value)
	}
	return out, true
}

// editOrganization runs one organization write under the shared mutation
// lock, with binding references read from setup.json under that same lock.
func (h *Handler) editOrganization(w http.ResponseWriter, path string, m map[string]json.RawMessage) {
	service := h.config.Setup
	if service == nil || service.Organization == nil || service.Store == nil {
		h.failure(w, http.StatusServiceUnavailable, workorg.ErrUnavailable.Error())
		return
	}
	ifRevision, revisionOK := names.StrictRevision(m["ifRevision"])
	var answer any
	var err error
	shaped := true
	run := func(setup setupstore.View) {
		bindings := workorg.Bindings{Known: setup.HasBinding, Initial: initialMigration(service.Store, setup)}
		switch path {
		case workOrganizationSavePath:
			organization, ok := workorg.Decode(m["organization"])
			if shaped = names.HasMembers(m, "ifRevision", "organization") && revisionOK && ok; !shaped {
				return
			}
			var view workorg.View
			if view, err = service.Organization.Save(organization, ifRevision, bindings); err == nil {
				answer = organizationEnvelope(service, view, setup)
			}
		case workOrganizationCreatePath:
			label, labelOK := names.StrictString(m["label"])
			after, afterOK := nullableRequestID(m["afterId"], setupstore.PrefixNamespace)
			if shaped = names.HasMembers(m, "ifRevision", "label", "afterId") && revisionOK && labelOK && afterOK; !shaped {
				return
			}
			view, created, createErr := service.Organization.Create(label, after, ifRevision, bindings)
			if err = createErr; err == nil {
				answer = organizationCreated{workOrganizationResponse: organizationEnvelope(service, view, setup), Created: created}
			}
		case workOrganizationMigratePath:
			spaces, spacesOK := presets(m["namespaces"])
			ids, idsOK := bindingIDs(m["bindingIds"])
			if shaped = names.HasMembers(m, "ifRevision", "namespaces", "bindingIds") && revisionOK && spacesOK && idsOK; !shaped {
				return
			}
			check := service.Store.Check(setup)
			bindings.State = func(id string) (bool, string) {
				state := check.Bindings[id]
				return state.State == setupstore.StateResolved, state.Collection
			}
			view, created, skipped, migrateErr := service.Organization.Migrate(spaces, ids, ifRevision, bindings)
			if err = migrateErr; err == nil {
				answer = organizationMigrated{workOrganizationResponse: organizationEnvelope(service, view, setup), Created: created, Skipped: skipped}
			}
		}
	}
	service.Store.Exclusive(run)
	switch {
	case !shaped:
		h.failure(w, http.StatusBadRequest, errBadRequest.Error())
	case err != nil:
		h.failure(w, setupStatus(err), err.Error())
	default:
		h.write(w, http.StatusOK, answer)
	}
}
