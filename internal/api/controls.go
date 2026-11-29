package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"time"
	"unicode/utf8"

	"github.com/jochenrieger/aid/internal/control"
	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/work"
)

// controlsPath serves the status of the enrolled local servers on GET and
// takes one action on POST. It is no part of the observation snapshot.
const controlsPath = "/api/v1/work/local"

// ControlsBodyLimit bounds the body of an action.
const ControlsBodyLimit = 1 << 10

// The bounds of the text members of an envelope. The control contract fixes
// the counts; these keep every string of an answer short.
const (
	controlsKeyLimit  = 256
	controlsTextLimit = 80
	controlsURLLimit  = 2048
	// A revision is a safe integer, as every number the page holds.
	controlsMaxRevision = 1<<53 - 1
)

var (
	controlsIDPattern     = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)
	controlsOpaquePattern = regexp.MustCompile(`^[a-z0-9-]{0,64}$`)
)

// The closed vocabularies of the control contract, in the order of the
// OpenAPI document.
var (
	controlsAvailabilities = []string{control.AvailabilityOK, control.AvailabilityUnavailable}
	controlsManagers       = []string{control.ManagerCommand, control.ManagerDDEV}
	controlsStates         = []string{control.StateStopped, control.StateStarting, control.StateRunning, control.StateStopping, control.StateFailed, control.StateExternal, control.StateUnknown}
	controlsReadiness      = []string{control.ReadinessUnchecked, control.ReadinessChecking, control.ReadinessReady, control.ReadinessFailed}
	controlsPhases         = []string{control.PhaseCommand, control.PhaseEnvironment, control.PhaseVite, control.PhaseGhost, control.PhaseApp}
	controlsActions        = []string{control.ActionStart, control.ActionStop}
	// controlsEnvelopeReasons say why no status is available.
	controlsEnvelopeReasons = []string{control.ReasonSupervisorAbsent, control.ReasonSupervisorUnverified, control.ReasonPeerUnsupported, control.ReasonProtocolUnsupported, control.ReasonSupervisorError, control.ReasonSupervisorBusy}
	// controlsEntryReasons are the codes of an entry, a phase and a refused
	// action.
	controlsEntryReasons = []string{control.ReasonSetupNeedsReview, control.ReasonOwnershipUnknown, control.ReasonStartedOutside, control.ReasonPortBusy, control.ReasonPrerequisiteMissing,
		control.ReasonEngineUnverified, control.ReasonAdmissionIncomplete, control.ReasonStartFailed, control.ReasonStartTimeout, control.ReasonStopFailed, control.ReasonStopTimeout,
		control.ReasonExited, control.ReasonPartial, control.ReasonPersistFailed, control.ReasonStaleRequest, control.ReasonNotPermitted, control.ReasonBusy, control.ReasonInvalidRequest,
		control.ReasonUnknownEnrollment, control.ReasonEndpointUnattributed, control.ReasonRootBusy, control.ReasonSourceUnavailable}
)

func controlsOneOf(values []string, value string) bool {
	for _, known := range values {
		if value == known {
			return true
		}
	}
	return false
}

// controlsText accepts valid UTF-8 of at most limit bytes without a control
// character.
func controlsText(value string, limit int) bool {
	if len(value) > limit || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func controlsTime(value string) bool {
	_, err := time.Parse(time.RFC3339, value)
	return err == nil
}

// controlsReason accepts no reason, or a known code with the fixed sentence
// of that code. Nothing else is a message, so no manager output, path or
// environment value can pass through this route.
func controlsReason(reason, message string) bool {
	if reason == "" {
		return message == ""
	}
	return controlsOneOf(controlsEntryReasons, reason) && message == control.Message(reason)
}

// controlsURL accepts no URL, or a plain http or https URL with a host and
// without credentials.
func controlsURL(value string) bool {
	if value == "" {
		return true
	}
	if !controlsText(value, controlsURLLimit) {
		return false
	}
	parsed, err := url.Parse(value)
	return err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Hostname() != "" && parsed.User == nil && parsed.Opaque == ""
}

// controlsEnvelope checks a provider's answer against the contract and
// returns a copy whose collections are arrays. An answer outside the contract
// is never served.
func controlsEnvelope(envelope control.Envelope) (control.Envelope, bool) {
	if envelope.Schema != control.Schema || !controlsTime(envelope.ObservedAt) || len(envelope.Enrollments) > control.MaxEnrollments {
		return control.Envelope{}, false
	}
	switch envelope.Availability {
	case control.AvailabilityOK:
		if envelope.Reason != "" || !controlsIDPattern.MatchString(envelope.Epoch) {
			return control.Envelope{}, false
		}
	case control.AvailabilityUnavailable:
		if !controlsOneOf(controlsEnvelopeReasons, envelope.Reason) || envelope.Epoch != "" || len(envelope.Enrollments) != 0 {
			return control.Envelope{}, false
		}
	default:
		return control.Envelope{}, false
	}
	entries := make([]control.Entry, 0, len(envelope.Enrollments))
	for i, entry := range envelope.Enrollments {
		if !controlsIDPattern.MatchString(entry.ID) || (i > 0 && envelope.Enrollments[i-1].ID >= entry.ID) ||
			entry.RecordKey == "" || !controlsText(entry.RecordKey, controlsKeyLimit) || entry.SurfaceID == "" || !controlsText(entry.SurfaceID, controlsKeyLimit) ||
			!controlsText(entry.Label, controlsTextLimit) || !controlsOneOf(controlsManagers, entry.Manager) ||
			!controlsOneOf(controlsStates, entry.State) || !controlsOneOf(controlsReadiness, entry.Readiness) || !controlsReason(entry.Reason, entry.Message) ||
			entry.Revision > controlsMaxRevision || !controlsOpaquePattern.MatchString(entry.RunID) || !controlsTime(entry.ChangedAt) || !controlsURL(entry.URL) ||
			len(entry.Phases) > control.MaxPhases || len(entry.Notes) > control.MaxNotes {
			return control.Envelope{}, false
		}
		phases := make([]control.Phase, 0, len(entry.Phases))
		for _, phase := range entry.Phases {
			if !controlsOneOf(controlsPhases, phase.ID) || !controlsText(phase.Label, controlsTextLimit) || !controlsOneOf(controlsStates, phase.State) ||
				!controlsOneOf(controlsReadiness, phase.Readiness) || !controlsReason(phase.Reason, phase.Message) {
				return control.Envelope{}, false
			}
			phases = append(phases, phase)
		}
		notes := make([]string, 0, len(entry.Notes))
		for _, note := range entry.Notes {
			if note == "" || !controlsText(note, controlsTextLimit) {
				return control.Envelope{}, false
			}
			notes = append(notes, note)
		}
		entry.Phases, entry.Notes = phases, notes
		entries = append(entries, entry)
	}
	envelope.Enrollments = entries
	return envelope, true
}

// controlsUnavailable is the envelope of a status that cannot be served.
func controlsUnavailable(reason string) control.Envelope {
	return control.Envelope{Schema: control.Schema, Availability: control.AvailabilityUnavailable, Reason: reason, ObservedAt: time.Now().UTC().Format(time.RFC3339), Enrollments: []control.Entry{}}
}

// controlsFailure answers a refused action with a reason code of the control
// contract and its fixed sentence. Nothing a provider says is copied.
func (h *Handler) controlsFailure(w http.ResponseWriter, code int, reason string) {
	h.write(w, code, map[string]string{"error": reason, "message": control.Message(reason)})
}

// controlsResponse adds HTTP provenance without changing the private envelope.
type controlsResponse struct {
	control.Envelope
	SourceContext *string `json:"sourceContext"`
}

func (h *Handler) workContext() (string, bool) {
	reader, ok := h.config.Work.(interface{ SourceContext() (string, bool) })
	if !ok {
		return "", false
	}
	value, proved := reader.SourceContext()
	return value, proved && work.ValidContext(value)
}
func (h *Handler) boundControls(ctx context.Context) (control.Envelope, string) {
	expected, proved := h.workContext()
	if !proved {
		return controlsUnavailable(control.ReasonSupervisorError), ""
	}
	peer, ok := h.config.Controls.(control.BoundProvider)
	if !ok {
		return controlsUnavailable(control.ReasonSupervisorError), ""
	}
	envelope, answer := peer.ViewBound(ctx, expected)
	current, live := h.workContext()
	if !live || current != expected {
		return controlsUnavailable(control.ReasonSupervisorError), ""
	}
	if answer != expected {
		if checked, ok := controlsEnvelope(envelope); ok && checked.Availability == control.AvailabilityUnavailable {
			return checked, ""
		}
		return controlsUnavailable(control.ReasonSupervisorError), ""
	}
	if valid, ok := controlsEnvelope(envelope); ok {
		return valid, answer
	}
	return controlsUnavailable(control.ReasonSupervisorError), ""
}
func (h *Handler) writeControls(w http.ResponseWriter, status int, envelope control.Envelope, proof string) {
	h.write(w, status, controlsResponse{Envelope: envelope, SourceContext: optional(proof)})
}

// serveControls answers a read with the status envelope. ServeHTTP has
// checked the Host, the Origin and the bearer token. A read takes no query
// and never acts. A provider's answer outside the contract is served as an
// unavailable status.
func (h *Handler) serveControls(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		h.failure(w, http.StatusBadRequest, errBadRequest.Error())
		return
	}
	if h.config.Controls == nil {
		h.writeControls(w, http.StatusOK, controlsUnavailable(control.ReasonSupervisorAbsent), "")
		return
	}
	envelope, proof := h.boundControls(r.Context())
	h.writeControls(w, http.StatusOK, envelope, proof)
}

// controlsAction reads the five members of an action: {id, action, epoch,
// revision, run_id}. Every member is required, a string member is a JSON
// string and the revision a plain decimal integer.
func controlsAction(members map[string]json.RawMessage) (control.Action, bool) {
	if !names.HasMembers(members, "id", "action", "epoch", "revision", "run_id") {
		return control.Action{}, false
	}
	id, idOK := names.StrictString(members["id"])
	action, actionOK := names.StrictString(members["action"])
	epoch, epochOK := names.StrictString(members["epoch"])
	revision, revisionOK := names.StrictRevision(members["revision"])
	runID, runOK := names.StrictString(members["run_id"])
	if !idOK || !actionOK || !epochOK || !revisionOK || !runOK {
		return control.Action{}, false
	}
	return control.Action{ID: id, Action: action, Epoch: epoch, Revision: revision, RunID: runID}, true
}

// actControls serves the action. ServeHTTP has checked the Host and refused
// an Origin that is not this origin; an action must also carry one. The
// bearer token is checked before any byte of the body is read, and nothing
// reaches the provider before the body is a valid action. The route decides
// nothing about a server: it forwards the action and answers with the
// current envelope, also for a conflict.
func (h *Handler) actControls(w http.ResponseWriter, r *http.Request) {
	members, ok := h.readJSONPost(w, r, ControlsBodyLimit)
	if !ok {
		return
	}
	action, ok := controlsAction(members)
	if !ok || control.ValidateAction(action) != nil {
		h.failure(w, http.StatusBadRequest, errBadRequest.Error())
		return
	}
	if h.config.Controls == nil {
		h.controlsFailure(w, http.StatusServiceUnavailable, control.ReasonSupervisorAbsent)
		return
	}
	expected, proved := h.workContext()
	peer, bound := h.config.Controls.(control.BoundProvider)
	if !proved || expected == work.NoneContext() || !bound {
		h.controlsFailure(w, http.StatusServiceUnavailable, control.ReasonSourceUnavailable)
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(control.ActionExchangeTimeout + 2*time.Second))
	answered, answer, err := peer.ActBound(r.Context(), expected, action)
	current, live := h.workContext()
	if !live || current != expected || answer != expected {
		h.controlsFailure(w, http.StatusServiceUnavailable, control.ReasonSourceUnavailable)
		return
	}
	status := http.StatusOK
	if err != nil {
		var refused *control.Error
		if !errors.As(err, &refused) || refused == nil {
			h.controlsFailure(w, http.StatusServiceUnavailable, control.ReasonSupervisorError)
			return
		}
		reason := refused.Reason
		switch refused.Code {
		case control.CodeConflict:
			status = http.StatusConflict
		case control.CodeInvalid:
			if !controlsOneOf(controlsEntryReasons, reason) {
				reason = control.ReasonInvalidRequest
			}
			h.controlsFailure(w, http.StatusBadRequest, reason)
			return
		case control.CodeNotFound:
			if !controlsOneOf(controlsEntryReasons, reason) {
				reason = control.ReasonUnknownEnrollment
			}
			h.controlsFailure(w, http.StatusNotFound, reason)
			return
		default:
			if refused.Code != control.CodeUnavailable || (!controlsOneOf(controlsEnvelopeReasons, reason) && !controlsOneOf(controlsEntryReasons, reason)) {
				reason = control.ReasonSupervisorError
			}
			h.controlsFailure(w, http.StatusServiceUnavailable, reason)
			return
		}
	}
	envelope, ok := controlsEnvelope(answered)
	if !ok {
		h.controlsFailure(w, http.StatusServiceUnavailable, control.ReasonSupervisorError)
		return
	}
	h.writeControls(w, status, envelope, answer)
}
