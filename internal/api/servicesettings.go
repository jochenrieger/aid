package api

import (
	"net/http"

	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/servicesettings"
)

const (
	servicesSettingsPath     = "/api/v1/services/settings"
	servicesSettingsSavePath = "/api/v1/services/settings/save"
)

// ServicesSettingsSchema names the envelope.
const ServicesSettingsSchema = "aid.services-settings/1"

// ServicesSettingsBodyLimit bounds the body of a save.
const ServicesSettingsBodyLimit = 16 << 10

var servicesSettingsErrorCodes = []string{"bad-request", "origin-required", "body-limit", "unsupported-media-type",
	servicesettings.ErrInvalid.Error(), servicesettings.ErrConflict.Error(), servicesettings.ErrRevisionLimit.Error(),
	servicesettings.ErrUnavailable.Error(), servicesettings.ErrWriteFailed.Error(), servicesettings.ErrWriteUncertain.Error()}

type servicesSettingsResponse struct {
	Schema     string                    `json:"schema"`
	Available  bool                      `json:"available"`
	Persistent bool                      `json:"persistent"`
	Reason     *names.Reason             `json:"reason"`
	Revision   uint64                    `json:"revision"`
	Settings   *servicesettings.Settings `json:"settings"`
}

func servicesSettingsEnvelope(view servicesettings.View) servicesSettingsResponse {
	return servicesSettingsResponse{
		Schema:     ServicesSettingsSchema,
		Available:  view.Available,
		Persistent: view.Persistent,
		Reason:     view.Reason,
		Revision:   view.Revision,
		Settings:   view.Settings,
	}
}

func servicesSettingsStatus(err error) int {
	switch err {
	case servicesettings.ErrInvalid:
		return http.StatusUnprocessableEntity
	case servicesettings.ErrConflict, servicesettings.ErrRevisionLimit:
		return http.StatusConflict
	}
	return http.StatusServiceUnavailable
}

func (h *Handler) serveServicesSettings(w http.ResponseWriter) {
	store := h.config.ServicesSettings
	if store == nil {
		reason := names.ReasonDisabled
		h.write(w, http.StatusOK, servicesSettingsEnvelope(servicesettings.View{Reason: &reason}))
		return
	}
	h.write(w, http.StatusOK, servicesSettingsEnvelope(store.View()))
}

func (h *Handler) saveServicesSettings(w http.ResponseWriter, r *http.Request) {
	members, ok := h.readJSONPost(w, r, ServicesSettingsBodyLimit)
	if !ok {
		return
	}
	store := h.config.ServicesSettings
	if store == nil {
		h.failure(w, http.StatusServiceUnavailable, servicesettings.ErrUnavailable.Error())
		return
	}
	ifRevision, revisionOK := names.StrictRevision(members["ifRevision"])
	settings, shaped := servicesettings.Decode(members["settings"])
	if !names.HasMembers(members, "ifRevision", "settings") || !revisionOK || !shaped {
		h.failure(w, http.StatusBadRequest, errBadRequest.Error())
		return
	}
	h.servicesSettingsMu.Lock()
	saved, changed, runtimeChanged, err := store.SaveTransition(settings, ifRevision)
	// Reconcile only when THIS request changed the effective settings (including
	// an ErrWriteUncertain recovery that adopted the written document from disk).
	if changed && h.config.OnServicesSettingsSaved != nil {
		h.config.OnServicesSettingsSaved(runtimeChanged)
	}
	h.servicesSettingsMu.Unlock()
	if err != nil {
		h.failure(w, servicesSettingsStatus(err), err.Error())
		return
	}
	h.write(w, http.StatusOK, servicesSettingsEnvelope(saved))
}
