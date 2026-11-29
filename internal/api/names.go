package api

import (
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jochenrieger/aid/internal/names"
)

// NamesBodyLimit bounds the body of a names edit.
const NamesBodyLimit = 4 << 10

const (
	namesPath            = "/api/v1/names"
	namesSavePath        = "/api/v1/names/save"
	namesRemovePath      = "/api/v1/names/remove"
	namesReassociatePath = "/api/v1/names/reassociate"
)

// Names is what the names routes need: the store, the resolver of the same
// installation and the clock by which source freshness is judged.
type Names struct {
	Store    *names.Store
	Resolver *names.Resolver
	Now      func() time.Time
}

// The refusals the handler decides itself. Their texts are error codes, as
// those of the store are.
var (
	errBadRequest       = errors.New("bad-request")
	errTargetMissing    = errors.New("target-missing")
	errTargetNotFresh   = errors.New("target-not-fresh")
	errTargetChanged    = errors.New("target-changed")
	errTargetUnnameable = errors.New("target-unnameable")
	errTargetAmbiguous  = errors.New("target-ambiguous")
)

// namesErrorCodes is the closed set of codes a names route answers with
// besides the general ones of every route.
var namesErrorCodes = []string{"bad-request", "origin-required", "body-limit", "unsupported-media-type",
	names.ErrNameInvalid.Error(), names.ErrNoteInvalid.Error(), names.ErrSettingsEmpty.Error(), errTargetUnnameable.Error(), errTargetAmbiguous.Error(), names.ErrKindMismatch.Error(),
	names.ErrConflict.Error(), names.ErrNeedsReassociation.Error(), names.ErrTargetNamed.Error(), errTargetMissing.Error(), errTargetNotFresh.Error(), errTargetChanged.Error(),
	names.ErrEntryLimit.Error(), names.ErrRevisionLimit.Error(),
	names.ErrUnavailable.Error(), names.ErrWriteFailed.Error(), names.ErrWriteUncertain.Error(), names.ErrResponseLimit.Error()}

var (
	recordIDPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
	nameIDPattern   = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// namesStatus is the status of a refused edit: 400 for a request outside its
// shape, 422 for a name, a note or a target that can never be taken as sent,
// 503 for a store that takes or confirms no write, and 409 for everything a
// newer read may resolve.
func namesStatus(err error) int {
	switch err {
	case errBadRequest:
		return http.StatusBadRequest
	case names.ErrNameInvalid, names.ErrNoteInvalid, names.ErrSettingsEmpty, errTargetUnnameable, errTargetAmbiguous, names.ErrKindMismatch:
		return http.StatusUnprocessableEntity
	case names.ErrUnavailable, names.ErrWriteFailed, names.ErrWriteUncertain:
		return http.StatusServiceUnavailable
	}
	return http.StatusConflict
}

// jsonContent accepts one application/json content type, alone or with
// charset=utf-8.
func jsonContent(values []string) bool {
	if len(values) != 1 {
		return false
	}
	media, parameters, err := mime.ParseMediaType(values[0])
	if err != nil || media != "application/json" || len(parameters) > 1 {
		return false
	}
	for name, value := range parameters {
		if name != "charset" || !strings.EqualFold(value, "utf-8") {
			return false
		}
	}
	return true
}

// serveNames answers a read with the names envelope, resolved against the
// cached snapshot as it is now. It reads no file and collects nothing.
func (h *Handler) serveNames(w http.ResponseWriter) {
	snapshot := h.readOnlySnapshot()
	service := h.config.Names
	if service == nil {
		h.write(w, http.StatusOK, names.UnavailableEnvelope(snapshot, names.ReasonDisabled, false))
		return
	}
	data, err := service.Resolver.Resolve(snapshot, service.Now()).EncodeEnvelope(service.Store.View(), h.config.MaxResponseBytes)
	if err != nil {
		h.failure(w, http.StatusServiceUnavailable, names.ErrResponseLimit.Error())
		return
	}
	h.writeRaw(w, http.StatusOK, data)
}

// editNames serves the three POST routes of the names after the shared checks
// of readJSONPost. An accepted edit answers with the whole envelope, so the
// page needs no second read.
//
// The answer is built from the document this edit committed, which the store
// returns under its own mutex, and never from a second read of the store: an
// edit by another caller that lands before the answer is written is not part
// of it. The answer also names its subject, the entry this edit wrote or
// removed, so the page knows which entry is its own without comparing lists.
// Only the observations are current: the committed document is resolved
// against the cached snapshot as it is when the answer is built.
func (h *Handler) editNames(w http.ResponseWriter, r *http.Request) {
	members, ok := h.readJSONPost(w, r, NamesBodyLimit)
	if !ok {
		return
	}
	service := h.config.Names
	if service == nil {
		h.failure(w, http.StatusServiceUnavailable, names.ErrUnavailable.Error())
		return
	}
	var committed names.Committed
	var err error
	switch r.URL.Path {
	case namesSavePath:
		committed, err = h.saveName(service, members)
	case namesRemovePath:
		committed, err = h.removeName(service, members)
	default:
		committed, err = h.reassociateName(service, members)
	}
	if err != nil {
		h.failure(w, namesStatus(err), err.Error())
		return
	}
	answer, err := h.resolveNames(service).EncodeEditEnvelope(committed, h.config.MaxResponseBytes)
	if err != nil {
		h.failure(w, http.StatusServiceUnavailable, names.ErrResponseLimit.Error())
		return
	}
	h.writeRaw(w, http.StatusOK, answer)
}

// saveName takes one of four shapes, each with exactly its members. {kind,
// recordId, expectedBinding, name, ifRevision} names a current scheduled or
// route record, with ifRevision 0 to create. {nameId, name, ifRevision}
// renames an existing entry of those kinds, also while its record is absent.
// The two shapes of the process kind carry a note and a hidden choice as well
// and replace all settings of a program together: {kind "process", recordId,
// expectedBinding, name, note, hidden, ifRevision} for the program of a
// current process, and {nameId, name, note, hidden, ifRevision} for an
// existing process entry. hidden is a JSON boolean. A shape sent for an entry
// of the other sort answers kind-mismatch. A process shape without hidden
// lacks a member and a scheduled or route shape with one has an unknown
// member: both are outside every shape.
func (h *Handler) saveName(service *Names, members map[string]json.RawMessage) (names.Committed, error) {
	name, nameOK := names.StrictString(members["name"])
	ifRevision, revisionOK := names.StrictRevision(members["ifRevision"])
	if !nameOK || !revisionOK {
		return names.Committed{}, errBadRequest
	}
	// A note member selects the process shapes.
	settings, process := names.Settings{Name: name}, false
	if raw, noted := members["note"]; noted {
		note, noteOK := names.StrictString(raw)
		if !noteOK {
			return names.Committed{}, errBadRequest
		}
		settings.Note, process = note, true
		// The process shapes carry the hidden choice as a JSON boolean. A
		// request without it fails the member check of its shape below.
		if raw, chosen := members["hidden"]; chosen {
			hidden, hiddenOK := names.StrictBool(raw)
			if !hiddenOK {
				return names.Committed{}, errBadRequest
			}
			settings.Hidden = hidden
		}
	}
	if _, renames := members["nameId"]; renames {
		nameID, idOK := names.StrictString(members["nameId"])
		shaped := names.HasMembers(members, "nameId", "name", "ifRevision")
		if process {
			shaped = names.HasMembers(members, "nameId", "name", "note", "hidden", "ifRevision")
		}
		if !shaped || !idOK || !nameIDPattern.MatchString(nameID) || ifRevision == 0 {
			return names.Committed{}, errBadRequest
		}
		if !service.Store.Writable() {
			return names.Committed{}, names.ErrUnavailable
		}
		if process {
			return service.Store.Replace(nameID, settings, ifRevision)
		}
		return service.Store.Rename(nameID, name, ifRevision)
	}
	kind, kindOK := names.StrictString(members["kind"])
	recordID, recordOK := names.StrictString(members["recordId"])
	expected, expectedOK := names.StrictString(members["expectedBinding"])
	shaped := names.HasMembers(members, "kind", "recordId", "expectedBinding", "name", "ifRevision") && (names.Kind(kind) == names.KindScheduled || names.Kind(kind) == names.KindRoute)
	if process {
		shaped = names.HasMembers(members, "kind", "recordId", "expectedBinding", "name", "note", "hidden", "ifRevision") && names.Kind(kind) == names.KindProcess
	}
	if !shaped || !kindOK || !recordOK || !expectedOK || !recordIDPattern.MatchString(recordID) || !recordIDPattern.MatchString(expected) {
		return names.Committed{}, errBadRequest
	}
	if !service.Store.Writable() {
		return names.Committed{}, names.ErrUnavailable
	}
	if process {
		if _, err := names.ValidateSettings(settings); err != nil {
			return names.Committed{}, err
		}
	} else if _, problem := names.ValidateName(name); problem != "" {
		return names.Committed{}, names.ErrNameInvalid
	}
	target, err := nameTarget(h.resolveNames(service), names.Kind(kind), recordID, expected)
	if err != nil {
		return names.Committed{}, err
	}
	if process {
		return service.Store.SaveSettings(target, settings, ifRevision)
	}
	return service.Store.Save(target, name, ifRevision)
}

// removeName takes {nameId, ifRevision}. It needs no current record.
func (h *Handler) removeName(service *Names, members map[string]json.RawMessage) (names.Committed, error) {
	nameID, idOK := names.StrictString(members["nameId"])
	ifRevision, revisionOK := names.StrictRevision(members["ifRevision"])
	if !names.HasMembers(members, "nameId", "ifRevision") || !idOK || !revisionOK || !nameIDPattern.MatchString(nameID) || ifRevision == 0 {
		return names.Committed{}, errBadRequest
	}
	return service.Store.Remove(nameID, ifRevision)
}

// reassociateName takes {nameId, ifRevision, recordId, expectedBinding}: the
// user's explicit choice of a current record of the name's own kind.
func (h *Handler) reassociateName(service *Names, members map[string]json.RawMessage) (names.Committed, error) {
	nameID, idOK := names.StrictString(members["nameId"])
	ifRevision, revisionOK := names.StrictRevision(members["ifRevision"])
	recordID, recordOK := names.StrictString(members["recordId"])
	expected, expectedOK := names.StrictString(members["expectedBinding"])
	if !names.HasMembers(members, "nameId", "ifRevision", "recordId", "expectedBinding") || !idOK || !revisionOK || !recordOK || !expectedOK ||
		!nameIDPattern.MatchString(nameID) || ifRevision == 0 || !recordIDPattern.MatchString(recordID) || !recordIDPattern.MatchString(expected) {
		return names.Committed{}, errBadRequest
	}
	if !service.Store.Writable() {
		return names.Committed{}, names.ErrUnavailable
	}
	entry, found := service.Store.Lookup(nameID)
	if !found || entry.Revision != ifRevision {
		return names.Committed{}, names.ErrConflict
	}
	resolved := h.resolveNames(service)
	target, err := nameTarget(resolved, entry.Kind, recordID, expected)
	if err == errTargetMissing {
		for _, kind := range names.Kinds {
			if _, other := resolved.Find(kind, recordID); other && kind != entry.Kind {
				return names.Committed{}, names.ErrKindMismatch
			}
		}
	}
	if err != nil {
		return names.Committed{}, err
	}
	return service.Store.Reassociate(nameID, target, ifRevision)
}

func (h *Handler) resolveNames(service *Names) *names.Resolved {
	return service.Resolver.Resolve(h.readOnlySnapshot(), service.Now())
}

// nameTarget is the record an edit selects, as the cached snapshot shows it
// now. Only a record of its source's fresh current observation that can be
// named, and whose binding is the one the form was built from, is a target:
// a dated source creates no association and a stale form changes nothing.
func nameTarget(resolved *names.Resolved, kind names.Kind, recordID, expected string) (names.Association, error) {
	target, found := resolved.Find(kind, recordID)
	switch {
	case !found:
		return names.Association{}, errTargetMissing
	case !target.Current:
		return names.Association{}, errTargetNotFresh
	case !target.Nameable && *target.Reason == names.TargetAmbiguous:
		return names.Association{}, errTargetAmbiguous
	case !target.Nameable:
		return names.Association{}, errTargetUnnameable
	case *target.Binding != expected:
		return names.Association{}, errTargetChanged
	}
	return names.Association{Kind: kind, Key: *target.Key, Binding: *target.Binding}, nil
}
