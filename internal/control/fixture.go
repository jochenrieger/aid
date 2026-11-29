package control

import (
	"context"
	"github.com/jochenrieger/aid/internal/work"
	"sort"
	"sync"
	"time"
)

// Fixture is an in-memory synthetic Provider for fixture mode and tests. It
// touches no file, socket, process or engine.
type Fixture struct {
	mu            sync.Mutex
	sourceContext string
	epoch         string
	entries       []Entry
	pending       map[string]time.Time // id -> when the transition settles
	settle        time.Duration
	unavailable   string
	sequence      int
	now           func() time.Time
}

// NewFixture returns a fixture holding copies of the given entries. Missing
// permissions are derived from the state.
func NewFixture(entries []Entry) *Fixture {
	f := &Fixture{epoch: "e-fixture", pending: map[string]time.Time{}, now: time.Now}
	for _, entry := range entries {
		if entry.Phases == nil {
			entry.Phases = []Phase{}
		}
		if entry.Notes == nil {
			entry.Notes = []string{}
		}
		if entry.Readiness == "" {
			entry.Readiness = ReadinessUnchecked
		}
		if entry.State == "" {
			entry.State = StateStopped
		}
		if !entry.CanStart && !entry.CanStop {
			entry.CanStart, entry.CanStop = entry.State == StateStopped && entry.Reason == "", entry.State == StateRunning
		}
		f.entries = append(f.entries, entry)
	}
	sort.Slice(f.entries, func(i, j int) bool { return f.entries[i].ID < f.entries[j].ID })
	return f
}

// SettleAfter sets how long a transition stays visible. With zero it settles
// on the next View.
func (f *Fixture) SettleAfter(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.settle = d
}

// Set replaces the entries with those of the envelope.
func (f *Fixture) Set(e Envelope) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.entries, f.unavailable, f.pending = append([]Entry(nil), e.Enrollments...), "", map[string]time.Time{}
	if e.Epoch != "" {
		f.epoch = e.Epoch
	}
}

// SetUnavailable makes the fixture answer as a lost supervisor; "" restores it.
func (f *Fixture) SetUnavailable(reason string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unavailable = reason
}

func (f *Fixture) view() Envelope {
	at := f.now().UTC()
	stamp := at.Format(time.RFC3339)
	if f.unavailable != "" {
		return unavailable(f.unavailable, stamp)
	}
	for i := range f.entries {
		entry := &f.entries[i]
		due, pending := f.pending[entry.ID]
		if !pending || at.Before(due) {
			continue
		}
		delete(f.pending, entry.ID)
		entry.Revision++
		entry.ChangedAt = stamp
		if entry.State == StateStarting {
			entry.State, entry.Readiness, entry.CanStop = StateRunning, ReadinessReady, true
		} else {
			entry.State, entry.Readiness, entry.CanStart, entry.URL = StateStopped, ReadinessUnchecked, true, ""
		}
	}
	out := Envelope{Schema: Schema, Availability: AvailabilityOK, Epoch: f.epoch, ObservedAt: stamp, Enrollments: make([]Entry, len(f.entries))}
	copy(out.Enrollments, f.entries)
	return out
}

func (f *Fixture) View(context.Context) Envelope {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.view()
}

func (f *Fixture) Act(_ context.Context, action Action) (Envelope, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.act(action)
}
func (f *Fixture) act(action Action) (Envelope, error) {
	if err := ValidateAction(action); err != nil {
		return f.view(), err
	}
	if f.unavailable != "" {
		return f.view(), refusal(CodeUnavailable, f.unavailable)
	}
	for i := range f.entries {
		entry := &f.entries[i]
		if entry.ID != action.ID {
			continue
		}
		if action.Epoch != f.epoch || action.Revision != entry.Revision || action.RunID != entry.RunID {
			return f.view(), refusal(CodeConflict, ReasonStaleRequest)
		}
		if (action.Action == ActionStart && !entry.CanStart) || (action.Action == ActionStop && !entry.CanStop) {
			return f.view(), refusal(CodeConflict, ReasonNotPermitted)
		}
		entry.Revision++
		entry.CanStart, entry.CanStop = false, false
		entry.ChangedAt = f.now().UTC().Format(time.RFC3339)
		entry.Reason, entry.Message = "", ""
		if action.Action == ActionStart {
			f.sequence++
			entry.State, entry.Readiness = StateStarting, ReadinessChecking
			entry.RunID = "r-fixture-" + itoa(f.sequence)
		} else {
			entry.State = StateStopping
		}
		out := f.view()
		// The transition is visible in the answer and settles afterwards.
		f.pending[entry.ID] = f.now().UTC().Add(f.settle)
		return out, nil
	}
	return f.view(), refusal(CodeNotFound, ReasonUnknownEnrollment)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	digits := []byte{}
	for ; n > 0; n /= 10 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
	}
	return string(digits)
}

// SetSourceContext injects fixture provenance without reading any host source.
func (f *Fixture) SetSourceContext(value string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sourceContext = value
}
func (f *Fixture) ViewBound(ctx context.Context, expected string) (Envelope, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !work.ValidContext(f.sourceContext) || f.sourceContext != expected {
		return unavailable(ReasonSupervisorError, f.now().UTC().Format(time.RFC3339)), ""
	}
	return f.view(), f.sourceContext
}
func (f *Fixture) ActBound(ctx context.Context, expected string, action Action) (Envelope, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !work.ValidContext(f.sourceContext) || f.sourceContext != expected || expected == work.NoneContext() {
		return unavailable(ReasonSupervisorError, f.now().UTC().Format(time.RFC3339)), "", refusal(CodeUnavailable, ReasonSourceUnavailable)
	}
	envelope, err := f.act(action)
	return envelope, f.sourceContext, err
}
