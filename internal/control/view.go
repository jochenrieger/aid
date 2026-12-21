//go:build unix

package control

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"sort"
	"time"
)

func (e *entry) canStart() bool {
	return !e.busy && e.run == nil && !e.unresolved && !e.removed && !e.retired && e.block == "" && e.verdict == "" &&
		(e.record.source == nil || e.record.source.unsupported == "") && (e.state == StateStopped || e.state == StateFailed)
}

// canStop holds for an owned run between transitions and, for a declared
// command, also while its start is still in progress. It is the predicate of
// genuine owned runs: an observed project is never one.
func (e *entry) canStop() bool {
	return (!e.busy && e.run != nil && !e.stopBlocked && (e.state == StateRunning || e.state == StateFailed)) || (e.busy && e.cancel != nil && e.state == StateStarting)
}

// canStopExternal holds for an idle declared DDEV project or command server
// that runs without this supervisor and whose exact Stop target the last
// observation verified.
func (e *entry) canStopExternal() bool {
	if e.busy || e.run != nil || e.unresolved || e.removed || e.block != "" || e.state != StateExternal {
		return false
	}
	switch e.record.Manager {
	case ManagerDDEV:
		return e.target != nil && e.record.source != nil && e.record.source.ddev != nil && e.record.source.ddev.identified
	case ManagerCommand:
		return e.leaf != nil && e.record.sessionCommand()
	}
	return false
}

// externalStopLocked says whether an explicit Stop of an external project
// may be accepted now: the same capacity, closing and root rules as a start.
// A DDEV project needs the engine observer; a command server needs the
// external control and a proof younger than its age bound.
func (s *Supervisor) externalStopLocked(e *entry) string {
	if !e.canStopExternal() || s.closing || s.fullLocked() ||
		(e.record.Manager == ManagerDDEV && s.config.DDEV == nil) || (e.record.Manager == ManagerCommand && !s.leafFreshLocked(e)) {
		return ReasonNotPermitted
	}
	return s.rootBlockedLocked(e)
}

// rootBlockedLocked says why a declared command may not start at its root
// now: one accepted, running or unresolved run reserves the whole canonical
// root, from the accepted start to the proven end. The reservation follows
// the root and the record key, never the entry's ID.
func (s *Supervisor) rootBlockedLocked(e *entry) string {
	if len(s.unreadable) > 0 {
		return ReasonOwnershipUnknown
	}
	reason := ""
	for _, other := range s.entries {
		if other == e || other.idle() || (other.record.Root != e.record.Root && other.held != e.record.Root && other.record.RecordKey != e.record.RecordKey) {
			continue
		}
		if other.unresolved {
			return ReasonOwnershipUnknown
		}
		reason = ReasonRootBusy
	}
	return reason
}

// fullLocked says whether the owned and in-transition runs of all managers
// already fill one envelope. One more would cut an owned Stop off the view, so
// nothing further is accepted until one of them has ended.
func (s *Supervisor) fullLocked() bool {
	held := 0
	for _, e := range s.entries {
		if e.busy || e.run != nil {
			held++
		}
	}
	return held >= MaxEnrollments
}

func (s *Supervisor) viewLocked() Envelope {
	out := Envelope{Schema: Schema, Availability: AvailabilityOK, Epoch: s.epoch, ObservedAt: s.stamp(), Enrollments: []Entry{}}
	roots, keys := map[string]string{}, map[string]string{}
	reserve := func(index map[string]string, key, reason string) {
		if index[key] != ReasonOwnershipUnknown {
			index[key] = reason
		}
	}
	held := 0
	for _, e := range s.entries {
		if e.busy || e.run != nil {
			held++
		}
		if e.idle() {
			continue
		}
		reason := ReasonRootBusy
		if e.unresolved {
			reason = ReasonOwnershipUnknown
		}
		reserve(roots, e.record.Root, reason)
		if e.held != "" {
			reserve(roots, e.held, reason)
		}
		reserve(keys, e.record.RecordKey, reason)
	}
	full := held >= MaxEnrollments
	// Only idle entries can start or offer external Stop, so these
	// reservations never include the entry being checked.
	blockedRoot := func(e *entry) string {
		root, key := roots[e.record.Root], keys[e.record.RecordKey]
		switch {
		case len(s.unreadable) > 0 || root == ReasonOwnershipUnknown || key == ReasonOwnershipUnknown:
			return ReasonOwnershipUnknown
		case root != "" || key != "":
			return ReasonRootBusy
		default:
			return ""
		}
	}
	for _, e := range s.entries {
		reason := e.reason
		if reason == "" {
			reason = e.block
		}
		if reason == "" {
			reason = e.verdict
		}
		if reason == "" && e.record.source != nil {
			reason = e.record.source.unsupported
		}
		if reason == "" && e.stopBlocked {
			reason = ReasonNotPermitted
		}
		blocked := ""
		if e.canStart() {
			if blocked = blockedRoot(e); reason == "" {
				reason = blocked
			}
		}
		external := e.canStopExternal() && !s.closing && !full && blockedRoot(e) == "" &&
			(e.record.Manager != ManagerDDEV || s.config.DDEV != nil) &&
			(e.record.Manager != ManagerCommand || s.leafFreshLocked(e))
		if external && reason == ReasonStartedOutside {
			// Its fixed sentence says that Stop is unavailable; a verified
			// target shows the ordinary running state instead.
			reason = ""
		}
		item := Entry{
			ID: e.record.ID, RecordKey: e.record.RecordKey, SurfaceID: e.record.SurfaceID, Label: e.record.Label, Manager: e.record.Manager,
			State: e.state, Readiness: e.readiness, Reason: reason, Message: messages[reason], Revision: e.revision, RunID: e.runID,
			ChangedAt: e.changedAt.UTC().Format(time.RFC3339), CanStart: e.canStart() && blocked == "" && !s.closing && !full, CanStop: e.canStop() || external,
			Phases: append([]Phase{}, e.phases...), Notes: []string{},
		}
		switch {
		case e.record.source != nil:
			item.Notes = append(item.Notes, e.record.source.notes...)
		case e.record.Manager == ManagerDDEV:
			item.Notes = append(item.Notes, noteHooksSkipped)
		}
		if e.stopBlocked {
			item.Notes = append(item.Notes, noteHooksAddedOwned)
		}
		if external && e.leaf != nil && len(e.leaf.Tree) > 0 && len(item.Notes) < MaxNotes {
			item.Notes = append(item.Notes, "Stop covers the verified listener tree only, not the terminal wrapper.")
		}
		if external && e.record.Manager == ManagerDDEV && len(item.Notes) < MaxNotes {
			item.Notes = append(item.Notes, noteStopSkipsHooks)
		}
		if len(item.Notes) > MaxNotes {
			item.Notes = item.Notes[:MaxNotes]
		}
		if e.openReady && (e.state == StateRunning || e.state == StateExternal) {
			for _, endpoint := range e.record.Readiness {
				if endpoint.Open {
					item.URL = endpoint.URL
				}
			}
			if e.record.source != nil {
				item.URL = e.record.source.openURL
			}
		}
		out.Enrollments = append(out.Enrollments, item)
	}
	if len(out.Enrollments) > MaxEnrollments {
		// What is owned or in transition comes first, so that its Stop is
		// never cut off; then the unresolved runs; idle entries last.
		rank := func(id string) int {
			switch e := s.entries[id]; {
			case e.busy || e.run != nil:
				return 0
			case e.unresolved:
				return 1
			}
			return 2
		}
		sort.SliceStable(out.Enrollments, func(i, j int) bool { return rank(out.Enrollments[i].ID) < rank(out.Enrollments[j].ID) })
		out.Enrollments = out.Enrollments[:MaxEnrollments]
	}
	// An unusable manifest takes only room that no server needs.
	for _, id := range slices.Sorted(maps.Keys(s.problems)) {
		if len(out.Enrollments) >= MaxEnrollments {
			break
		}
		if s.entries[id] == nil {
			out.Enrollments = append(out.Enrollments, s.problems[id].entry())
		}
	}
	sort.Slice(out.Enrollments, func(i, j int) bool { return out.Enrollments[i].ID < out.Enrollments[j].ID })
	return out
}

// entry shows an unusable manifest in the shape of a server that offers
// nothing: the fixed sentence of its reason and one fixed note.
func (p shownProblem) entry() Entry {
	r := p.record
	return Entry{ID: r.ID, RecordKey: r.RecordKey, SurfaceID: r.SurfaceID, Label: r.Label, Manager: r.Manager,
		State: StateUnknown, Readiness: ReadinessUnchecked, Reason: ReasonSourceUnavailable, Message: messages[ReasonSourceUnavailable],
		ChangedAt: p.since.UTC().Format(time.RFC3339), Phases: []Phase{}, Notes: []string{r.problem}}
}

// View returns the current state. It performs no input or output.
func (s *Supervisor) View(context.Context) Envelope {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.viewLocked()
}

// reviseLocked invalidates wire view data when an action binding changes.
func (s *Supervisor) reviseLocked(e *entry) {
	e.revision++
	s.stateVersion++
}

type cachedView struct {
	version            uint64
	readAt, validUntil time.Time
	enrollments        json.RawMessage
}

// wireEnrollmentsLocked caches the expensive part of the envelope. Times
// and binding context are written per request; freshness also expires the
// cache independently of a state mutation.
func (s *Supervisor) wireEnrollmentsLocked() json.RawMessage {
	var now time.Time
	if x := s.config.ExternalCommands; x != nil {
		now = x.clock.Now()
	}
	cached := &s.wireView
	if cached.enrollments != nil && cached.version == s.stateVersion &&
		!now.Before(cached.readAt) && (cached.validUntil.IsZero() || !now.After(cached.validUntil)) {
		return cached.enrollments
	}
	*cached = cachedView{version: s.stateVersion, readAt: now}
	for _, e := range s.entries {
		if e.leaf == nil {
			continue
		}
		boundary := e.leaf.Observed.Add(externalProofAge)
		if now.Before(e.leaf.Observed) {
			boundary = e.leaf.Observed.Add(-time.Nanosecond)
		} else if now.After(boundary) {
			continue
		}
		if cached.validUntil.IsZero() || boundary.Before(cached.validUntil) {
			cached.validUntil = boundary
		}
	}
	cached.enrollments, _ = json.Marshal(s.viewLocked().Enrollments)
	return cached.enrollments
}

func (s *Supervisor) wireEnvelopeLocked(empty bool) (Envelope, json.RawMessage) {
	e := Envelope{Schema: Schema, Availability: AvailabilityOK, Epoch: s.epoch, ObservedAt: s.stamp()}
	if empty {
		return e, json.RawMessage("[]")
	}
	return e, s.wireEnrollmentsLocked()
}
