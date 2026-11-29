// Package collect owns source scheduling and cached immutable generations.
package collect

import (
	"context"
	"time"

	"github.com/jochenrieger/aid/internal/model"
)

type SourceSpec struct {
	ID                     string
	Version                *string
	ExecutablePath         *string
	ResolvedExecutablePath *string
	Interval               time.Duration
	Timeout                time.Duration
	Coverage               string
	Disabled               model.Availability
	Reason                 string
}

type Result struct {
	Availability model.Availability
	Complete     bool
	ObservedAt   time.Time
	// ObservationScopeID is an opaque verified namespace, including accepted
	// empty container or LaunchAgents observations.
	ObservationScopeID *string
	Diagnostics        []model.Diagnostic
	Processes          []model.Process
	Listeners          []model.Listener
	Projects           []model.Project
	Exposures          []model.Exposure
	Containers         []model.Container
	LaunchdDefinitions []model.LaunchdDefinition
	LaunchdRuntime     []model.LaunchdRuntime
	LaunchdDisabled    []model.LaunchdDisabled
	Metadata           *SourceMetadata
	// DiscardPrevious invalidates a source's old namespace before availability
	// handling. It clears retained observations without resetting their generation.
	DiscardPrevious bool
	// VerifiedBootID may be supplied only by the native source after independent
	// boot identity observation. It is never inferred from a process label.
	VerifiedBootID *string
}

type SourceMetadata struct {
	Version                *string
	ExecutablePath         *string
	ResolvedExecutablePath *string
}

// Collect runs only under the scheduler, never in an HTTP handler. Results are
// copied on publication. Failed reads retain last-good records unless their
// scope is explicitly invalidated by DiscardPrevious or OutOfScope.
type Source interface {
	Spec() SourceSpec
	Collect(context.Context) Result
}

type Correlator func(model.Snapshot) []model.Correlation

type Stub struct{ Definition SourceSpec }

func (s Stub) Spec() SourceSpec { return s.Definition }
func (s Stub) Collect(context.Context) Result {
	a := s.Definition.Disabled
	if a == "" {
		a = model.Initializing
	}
	return Result{Availability: a, Diagnostics: []model.Diagnostic{{Code: s.Definition.Reason, Message: "Source implementation is not available in this stage."}}}
}
