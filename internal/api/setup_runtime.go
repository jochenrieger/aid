package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"

	"github.com/jochenrieger/aid/internal/setupstore"
	"github.com/jochenrieger/aid/internal/work"
)

const setupRuntimePath = "/api/v1/setup/runtime"
const SetupRuntimeSchema = "aid.setup-runtime/1"
const SetupRuntimeLimit = 8 << 10

// Fixture provenance is explicitly wired into both synthetic providers. It is
// never derived from an unbound envelope or accepted as filesystem evidence.
const fixtureSourceContext = "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"

// SetupRuntime is the running selection proof, separate from desired settings.
type SetupRuntime struct {
	Schema                string  `json:"schema"`
	Mode                  string  `json:"mode"`
	ProducerID            *string `json:"producerId"`
	RegistrationDigest    *string `json:"registrationDigest"`
	CatalogueContext      *string `json:"catalogueContext"`
	RegistrationConfirmed bool    `json:"registrationConfirmed"`
	WorkerOwned           bool    `json:"workerOwned"`
}

// RuntimeStatus uses only this application's held selection, successful durable
// confirmation and live reader/worker ownership, never persisted applied values.
func (a *Application) RuntimeStatus() SetupRuntime {
	a.workMu.RLock()
	running := a.running
	selection := a.selection
	workSvc := a.Work
	catalogue := a.catalogue
	confirmed := a.registrationConfirmed
	a.workMu.RUnlock()

	out := SetupRuntime{Schema: SetupRuntimeSchema, Mode: running.Mode}
	if out.Mode == "" {
		out.Mode = setupstore.ModeNone
	}
	if selection != nil {
		out.ProducerID = optional(selection.Registration().ProducerID)
		out.RegistrationDigest = optional(selection.Digest())
	}
	if a.closed.Load() || workSvc == nil {
		return out
	}
	value, proved := workSvc.SourceContext()
	if !proved {
		return out
	}
	if selection != nil && selection.Revalidate(context.Background()) != nil {
		if catalogue != nil {
			catalogue.RefuseRegistration()
		}
		return out
	}
	out.CatalogueContext = optional(value)
	switch out.Mode {
	case setupstore.ModeNone:
		out.RegistrationConfirmed = confirmed && value == work.NoneContext()
	case setupstore.ModeExternal:
		out.RegistrationConfirmed = confirmed && selection != nil
	case setupstore.ModeBundled:
		out.RegistrationConfirmed = confirmed && selection != nil
		out.WorkerOwned = out.RegistrationConfirmed && catalogue != nil && catalogue.Status().RefreshAvailable
	}
	if a.closed.Load() {
		out.CatalogueContext = nil
		out.RegistrationConfirmed = false
		out.WorkerOwned = false
	}
	return out
}

func (h *Handler) serveSetupRuntime(w http.ResponseWriter, r *http.Request) {
	var runtimeNonce string
	if len(r.Header.Values(runtimeAuthHeader)) > 0 {
		if len(r.Header.Values("Authorization")) > 0 {
			h.unauthorized(w)
			return
		}
		nonce, ok := h.verifyRuntimeAuth(r)
		if !ok {
			h.unauthorized(w)
			return
		}
		runtimeNonce = nonce
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		h.failure(w, http.StatusBadRequest, "bad-request")
		return
	}
	// A synthetic request may omit ContentLength while still supplying bytes.
	if r.Body != nil {
		var one [1]byte
		n, err := r.Body.Read(one[:])
		if n != 0 || err != io.EOF {
			h.failure(w, http.StatusBadRequest, "bad-request")
			return
		}
	}
	if h.config.SetupRuntime == nil {
		h.failure(w, http.StatusServiceUnavailable, "runtime-unavailable")
		return
	}
	out := h.config.SetupRuntime()
	if !validRuntime(out) {
		h.failure(w, http.StatusServiceUnavailable, "runtime-unavailable")
		return
	}
	data, err := json.Marshal(out)
	if err != nil || len(data)+1 > SetupRuntimeLimit {
		h.failure(w, http.StatusServiceUnavailable, "response-limit")
		return
	}
	if runtimeNonce != "" {
		// Bind the clean release and launchd PID to the authenticated reply
		// without changing the browser's running-selection schema.
		if id := h.config.launchIdentity; id != "" {
			w.Header().Set("X-AID-Launch", id)
			runtimeNonce += "\n" + id
		}
		w.Header().Set(runtimeProofHeader, h.runtimeAuthProof(runtimeNonce, data))
	}
	h.writeRaw(w, http.StatusOK, data)
}
func validRuntime(value SetupRuntime) bool {
	if value.Schema != SetupRuntimeSchema {
		return false
	}
	digest := func(s *string) bool { return s == nil || work.ValidContext(*s) }
	if !digest(value.RegistrationDigest) || !digest(value.CatalogueContext) || value.ProducerID != nil && !setupstore.ValidID(setupstore.PrefixProducer, *value.ProducerID) {
		return false
	}
	if (value.ProducerID == nil) != (value.RegistrationDigest == nil) {
		return false
	}
	if value.RegistrationConfirmed && value.CatalogueContext == nil {
		return false
	}
	switch value.Mode {
	case setupstore.ModeNone:
		return value.ProducerID == nil && !value.WorkerOwned && (value.CatalogueContext == nil || *value.CatalogueContext == work.NoneContext())
	case setupstore.ModeExternal:
		return !value.WorkerOwned && (!value.RegistrationConfirmed || value.ProducerID != nil)
	case setupstore.ModeBundled:
		return value.ProducerID != nil && (!value.WorkerOwned || value.RegistrationConfirmed)
	}
	return false
}
