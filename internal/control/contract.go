// Package control holds AID's local server controls: the wire contract, the
// independent supervisor and the dashboard's read-only client. Command
// servers and typed DDEV surfaces come from the current project declarations
// of the configured catalogue (plans 025 and 026); the legacy typed DDEV and
// command recipes come from the private enrollment store (plan 024). It never
// scans for projects and never adopts a process. Beyond what it started in
// the current epoch, it stops only an exactly verified DDEV project or native
// leaf command listener on explicit authenticated request, never as a drain.
package control

import (
	"context"
	"regexp"
	"time"
)

// ActionExchangeTimeout bounds the supervisor action request and reply.
const ActionExchangeTimeout = 10 * time.Second

// Schema names the envelope contract of the status and action routes.
const Schema = "aid.controls/v1"

// Envelope availabilities.
const (
	AvailabilityOK          = "ok"
	AvailabilityUnavailable = "unavailable"
)

// Managers.
const (
	ManagerCommand = "command"
	ManagerDDEV    = "ddev"
)

// Lifecycle states. Ownership and lifecycle are separate from readiness.
const (
	StateStopped  = "stopped"
	StateStarting = "starting"
	StateRunning  = "running"
	StateStopping = "stopping"
	StateFailed   = "failed"
	StateExternal = "external"
	StateUnknown  = "unknown"
)

// Readiness values. A listener is not health and an answer is not ownership.
const (
	ReadinessUnchecked = "unchecked"
	ReadinessChecking  = "checking"
	ReadinessReady     = "ready"
	ReadinessFailed    = "failed"
)

// Actions.
const (
	ActionStart = "start"
	ActionStop  = "stop"
)

// Phase identifiers.
const (
	PhaseCommand     = "command"
	PhaseEnvironment = "environment"
	PhaseVite        = "vite"
	// PhaseGhost is the prepared Ghost server of the one source-derived
	// Ghost form. No enrollment can name it.
	PhaseGhost = "ghost"
	// PhaseApp is a generic secondary DDEV web command declared in .aid.yml.
	PhaseApp = "app"
)

// Bounds of the contract.
const (
	// MaxEnrollments bounds the entries of one envelope: declared surfaces,
	// enrolled servers and unresolved runs together.
	MaxEnrollments = 128
	MaxPhases      = 4
	MaxNotes       = 4
)

// Envelope unavailability reasons.
const (
	ReasonSupervisorAbsent     = "supervisor_absent"
	ReasonSupervisorUnverified = "supervisor_unverified"
	ReasonPeerUnsupported      = "peer_verification_unsupported"
	ReasonProtocolUnsupported  = "protocol_unsupported"
	ReasonSupervisorError      = "supervisor_error"
	ReasonSupervisorBusy       = "supervisor_busy"
)

// Entry and action reason codes.
const (
	ReasonSetupNeedsReview     = "setup_needs_review"
	ReasonOwnershipUnknown     = "ownership_unknown"
	ReasonStartedOutside       = "started_outside"
	ReasonPortBusy             = "port_busy"
	ReasonPrerequisiteMissing  = "prerequisite_missing"
	ReasonEngineUnverified     = "engine_unverified"
	ReasonAdmissionIncomplete  = "admission_incomplete"
	ReasonStartFailed          = "start_failed"
	ReasonStartTimeout         = "start_timeout"
	ReasonStopFailed           = "stop_failed"
	ReasonStopTimeout          = "stop_timeout"
	ReasonExited               = "exited"
	ReasonEndpointUnattributed = "endpoint_unattributed"
	ReasonPartial              = "partial"
	ReasonPersistFailed        = "persist_failed"
	ReasonStaleRequest         = "stale_request"
	ReasonNotPermitted         = "not_permitted"
	ReasonBusy                 = "busy"
	ReasonInvalidRequest       = "invalid_request"
	ReasonUnknownEnrollment    = "unknown_enrollment"
	ReasonRootBusy             = "root_busy"
	ReasonSourceUnavailable    = "source_unavailable"
)

// messages are the fixed sentences of the reason codes. Nothing else is ever
// placed in a message: no manager output, path, environment value or command.
var messages = map[string]string{
	ReasonSetupNeedsReview:     "Setup needs review: an enrolled startup input changed. Renew the enrollment.",
	ReasonOwnershipUnknown:     "Ownership unknown: a run can be proven neither owned nor gone. Operator reconciliation is needed.",
	ReasonStartedOutside:       "Started outside AID; Stop unavailable.",
	ReasonPortBusy:             "The local endpoint is already in use.",
	ReasonPrerequisiteMissing:  "A prerequisite does not match the enrollment.",
	ReasonEngineUnverified:     "The local container engine could not be verified.",
	ReasonAdmissionIncomplete:  "The manager's current state could not be established completely.",
	ReasonStartFailed:          "The start ended without a running owned server.",
	ReasonStartTimeout:         "The start did not finish in time.",
	ReasonStopFailed:           "The stop ended with resources remaining.",
	ReasonStopTimeout:          "The stop did not finish in time.",
	ReasonExited:               "The server ended by itself.",
	ReasonEndpointUnattributed: "The local endpoint answers, but it is not proven to belong to this run.",
	ReasonPartial:              "The environment runs, but a later phase failed.",
	ReasonPersistFailed:        "The run record could not be stored.",
	ReasonStaleRequest:         "The request does not match the current state. Reload and retry.",
	ReasonNotPermitted:         "This action is not available in the current state.",
	ReasonBusy:                 "A transition for this server is running.",
	ReasonInvalidRequest:       "The request is malformed.",
	ReasonUnknownEnrollment:    "No such enrolled server.",
	ReasonRootBusy:             "Another server of this project is starting, running or unresolved.",
	ReasonSourceUnavailable:    "The project declaration of this server is missing or invalid.",
	ReasonSupervisorAbsent:     "The control supervisor is not running.",
	ReasonSupervisorUnverified: "The control supervisor could not be verified.",
	ReasonPeerUnsupported:      "This build cannot verify the control supervisor.",
	ReasonProtocolUnsupported:  "The control supervisor speaks another protocol version.",
	ReasonSupervisorError:      "The control supervisor gave no usable answer.",
	ReasonSupervisorBusy:       "The control supervisor is busy.",
}

// Message returns the fixed sentence of a reason code, or "".
func Message(reason string) string { return messages[reason] }

// Envelope is the complete status answer.
type Envelope struct {
	Schema       string  `json:"schema"`
	Availability string  `json:"availability"`
	Reason       string  `json:"reason"`
	Epoch        string  `json:"epoch"`
	ObservedAt   string  `json:"observed_at"`
	Enrollments  []Entry `json:"enrollments"`
}

// Entry is one enrolled local server.
type Entry struct {
	ID        string   `json:"id"`
	RecordKey string   `json:"record_key"`
	SurfaceID string   `json:"surface_id"`
	Label     string   `json:"label"`
	Manager   string   `json:"manager"`
	State     string   `json:"state"`
	Readiness string   `json:"readiness"`
	Reason    string   `json:"reason"`
	Message   string   `json:"message"`
	Revision  uint64   `json:"revision"`
	RunID     string   `json:"run_id"`
	ChangedAt string   `json:"changed_at"`
	CanStart  bool     `json:"can_start"`
	CanStop   bool     `json:"can_stop"`
	URL       string   `json:"url"`
	Phases    []Phase  `json:"phases"`
	Notes     []string `json:"notes"`
}

// Phase is the bounded summary of one step of a run.
type Phase struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	State     string `json:"state"`
	Readiness string `json:"readiness"`
	Reason    string `json:"reason"`
	Message   string `json:"message"`
}

// Action is the complete request body. It carries no command, path,
// environment, URL or manager name.
type Action struct {
	ID       string `json:"id"`
	Action   string `json:"action"`
	Epoch    string `json:"epoch"`
	Revision uint64 `json:"revision"`
	RunID    string `json:"run_id"`
}

// ErrorCode classifies a refused action for the HTTP layer.
type ErrorCode string

const (
	CodeInvalid     ErrorCode = "invalid"
	CodeNotFound    ErrorCode = "not_found"
	CodeConflict    ErrorCode = "conflict"
	CodeUnavailable ErrorCode = "unavailable"
)

// Error is the only error type Provider.Act returns.
type Error struct {
	Code    ErrorCode `json:"code"`
	Reason  string    `json:"reason"`
	Message string    `json:"message"`
}

func (e *Error) Error() string { return string(e.Code) + ": " + e.Reason }

func refusal(code ErrorCode, reason string) *Error {
	return &Error{Code: code, Reason: reason, Message: messages[reason]}
}

// Provider is what the dashboard needs. View never fails and never spawns a
// supervisor; Act forwards one action and returns the current envelope.
type Provider interface {
	View(ctx context.Context) Envelope
	Act(ctx context.Context, action Action) (Envelope, error)
}

// BoundProvider proves the answering source independently of the caller's value.
// Empty proof is unavailable and never permits a mutation.
type BoundProvider interface {
	ViewBound(context.Context, string) (Envelope, string)
	ActBound(context.Context, string, Action) (Envelope, string, error)
}

var (
	enrollmentID = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)
	opaqueID     = regexp.MustCompile(`^[a-z0-9-]{0,64}$`)
)

// ValidateAction applies the member rules the supervisor enforces itself.
func ValidateAction(a Action) error {
	if !enrollmentID.MatchString(a.ID) || (a.Action != ActionStart && a.Action != ActionStop) ||
		a.Epoch == "" || !opaqueID.MatchString(a.Epoch) || !opaqueID.MatchString(a.RunID) {
		return refusal(CodeInvalid, ReasonInvalidRequest)
	}
	return nil
}

// unavailable builds the envelope of a supervisor that gave no usable view.
func unavailable(reason, at string) Envelope {
	return Envelope{Schema: Schema, Availability: AvailabilityUnavailable, Reason: reason, ObservedAt: at, Enrollments: []Entry{}}
}
