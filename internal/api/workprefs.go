package api

import (
	"net/http"

	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/workprefs"
)

const (
	workPreferencesPath     = "/api/v1/work/preferences"
	workPreferencesSavePath = "/api/v1/work/preferences/save"
)

// WorkPreferencesSchema names the envelope. Version 1 was the fragment
// format of the removed import and never an API answer.
const WorkPreferencesSchema = "aid.work-preferences/2"

// WorkPreferencesBodyLimit bounds the body of a save. The largest valid
// favourites list encodes to 103,169 bytes.
const WorkPreferencesBodyLimit = 128 << 10

// workPreferencesErrorCodes is the closed set of codes the two routes answer
// with besides the general ones of every route.
var workPreferencesErrorCodes = []string{"bad-request", "origin-required", "body-limit", "unsupported-media-type",
	workprefs.ErrInvalid.Error(), workprefs.ErrConflict.Error(), workprefs.ErrRevisionLimit.Error(),
	workprefs.ErrUnavailable.Error(), workprefs.ErrWriteFailed.Error(), workprefs.ErrWriteUncertain.Error()}

// workPreferencesResponse is the envelope of the read and of an accepted
// save. Unavailable: available false, a reason, revision 0 and no
// preferences. Nothing saved: available true, revision 0 and no preferences.
// Saved: revision 1 or more and the preferences. A save is taken only while
// available is true and reason is null.
type workPreferencesResponse struct {
	Schema      string                 `json:"schema"`
	Available   bool                   `json:"available"`
	Persistent  bool                   `json:"persistent"`
	Reason      *names.Reason          `json:"reason"`
	Revision    uint64                 `json:"revision"`
	Preferences *workprefs.Preferences `json:"preferences"`
}

func workPreferencesEnvelope(view workprefs.View) workPreferencesResponse {
	return workPreferencesResponse{Schema: WorkPreferencesSchema, Available: view.Available, Persistent: view.Persistent, Reason: view.Reason, Revision: view.Revision, Preferences: view.Preferences}
}

// workPreferencesStatus is the status of a refused save: 422 for values that
// can never be taken as sent, 409 for what a newer read may resolve and 503
// for a store that takes or confirms no write.
func workPreferencesStatus(err error) int {
	switch err {
	case workprefs.ErrInvalid:
		return http.StatusUnprocessableEntity
	case workprefs.ErrConflict, workprefs.ErrRevisionLimit:
		return http.StatusConflict
	}
	return http.StatusServiceUnavailable
}

// serveWorkPreferences answers a read from the store's memory. It reads no
// file and collects nothing.
func (h *Handler) serveWorkPreferences(w http.ResponseWriter) {
	store := h.config.WorkPreferences
	if store == nil {
		reason := names.ReasonDisabled
		h.write(w, http.StatusOK, workPreferencesEnvelope(workprefs.View{Reason: &reason}))
		return
	}
	h.write(w, http.StatusOK, workPreferencesEnvelope(store.View()))
}

// saveWorkPreferences takes exactly {ifRevision, preferences} and replaces
// the whole document. The checks up to the strict body are those of every
// typed settings write (readJSONPost). Members and types are judged here at
// every level and answer 400; the store judges the values. The answer is built
// from what Save returned under its own mutex and the store is read no second
// time, so it is this save's document even when another one follows at once.
func (h *Handler) saveWorkPreferences(w http.ResponseWriter, r *http.Request) {
	members, ok := h.readJSONPost(w, r, WorkPreferencesBodyLimit)
	if !ok {
		return
	}
	store := h.config.WorkPreferences
	if store == nil {
		h.failure(w, http.StatusServiceUnavailable, workprefs.ErrUnavailable.Error())
		return
	}
	ifRevision, revisionOK := names.StrictRevision(members["ifRevision"])
	preferences, shaped := workprefs.Decode(members["preferences"])
	if !names.HasMembers(members, "ifRevision", "preferences") || !revisionOK || !shaped {
		h.failure(w, http.StatusBadRequest, errBadRequest.Error())
		return
	}
	saved, err := store.Save(preferences, ifRevision)
	if err != nil {
		h.failure(w, workPreferencesStatus(err), err.Error())
		return
	}
	if h.workPreferencesSaved != nil {
		h.workPreferencesSaved()
	}
	h.write(w, http.StatusOK, workPreferencesEnvelope(saved))
}
