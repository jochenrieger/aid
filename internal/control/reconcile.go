//go:build unix

package control

import (
	"errors"
	"time"
)

// Reconcile clears an unresolved run after fresh evidence proves that
// nothing of it remains: every spawn is on record, no recorded process group
// or manager process exists, no endpoint is occupied and no manager resource
// is left. It adopts nothing and signals nothing. If absence cannot be
// established it refuses.
func (s *Supervisor) Reconcile(id string) error { return s.reconcileForContext(id, "") }
func (s *Supervisor) reconcileForContext(id, expected string) error {
	proved := expected == "" || s.matchesContext(expected)
	s.mu.Lock()
	if s.closing || !proved {
		s.mu.Unlock()
		return refusal(CodeUnavailable, ReasonSourceUnavailable)
	}
	e := s.entries[id]
	if e == nil {
		s.mu.Unlock()
		return refusal(CodeNotFound, ReasonUnknownEnrollment)
	}
	// A reconciliation is in transition like a start and takes a place.
	if !e.unresolved || e.busy || e.run != nil || s.fullLocked() {
		s.mu.Unlock()
		return refusal(CodeConflict, ReasonNotPermitted)
	}
	e.busy = true
	s.stateVersion++
	e.generation++
	record := e.record
	s.mu.Unlock()
	refuse := func() error {
		s.change(e, func() { e.busy = false })
		return refusal(CodeConflict, ReasonOwnershipUnknown)
	}
	// The receipt is the only durable evidence of what was spawned. Without
	// a readable one, or with a spawn that was announced and never recorded,
	// a live unrecorded child cannot be excluded: refuse. There is no force.
	stored, err := readReceipt(s.directory, id)
	if errors.Is(err, errMissing) {
		// A deleted receipt cannot establish absence for an epoch that
		// already knows the run was unresolved.
		s.config.Log("unresolved run receipt is missing; restore the receipt before reconciling")
	}
	if err != nil || stored.Stage == stageIntent || stored.Pending != "" {
		return refuse()
	}
	for _, recorded := range stored.Children {
		var absent, known bool
		switch {
		case recorded.Group:
			// The leader's number is the group's: the group must be empty.
			absent, known = s.config.Processes.GroupAbsent(recorded.PID)
		case recorded.Session:
			// The anchor's number is the session's: the anchor must be gone
			// and no process may remain in that session.
			if s.config.Sessions != nil {
				absent, known = s.config.Sessions.SessionAbsent(recorded.PID, recorded.Start)
			}
		default:
			absent, known = s.config.Processes.ProcessAbsent(recorded.PID, recorded.Start)
		}
		if !absent || !known {
			return refuse()
		}
	}
	// The accepted stage is written once, before admission, and every spawn
	// replaces it with a durable announcement first. A manager receipt still
	// in that stage, with nothing pending and no process on record, proves
	// that the manager was never invoked: the operation owns no resource and
	// has none to prove absent. It infers nothing about what exists now.
	neverInvoked := stored.Manager == ManagerDDEV && stored.Stage == stageAccepted && len(stored.Children) == 0
	switch {
	case stored.Kind == kindLeaf || stored.Kind == kindTree:
		// An explicit Stop of a command server: only the receipt's process
		// and endpoints count, whatever is declared now. Nothing is signalled.
		if !s.leafAbsent(stored) {
			return refuse()
		}
	case neverInvoked:
	case stored.Manager == ManagerDDEV || record.Manager == ManagerDDEV:
		// The run is the receipt's: its project and its engine, never what a
		// current declaration names now. Absence counts only on the engine
		// the run recorded; another engine's empty inventory says nothing
		// about the resources the run may have left.
		name, root, known := reconcileTarget(e.origin, record, stored)
		if !known || s.config.DDEV == nil || stored.Engine == "" {
			return refuse()
		}
		if observation := s.observeProject(name, root); observation.Code != "" || observation.Engine != stored.Engine || len(observation.Containers) > 0 {
			return refuse()
		}
	case stored.Manager != record.Manager || (stored.Root != "" && stored.Root != record.Root):
		// A command run's endpoints are its record's; a record that no longer
		// is the run's cannot prove them vacant.
		return refuse()
	case record.source != nil:
		if _, vacant, _ := s.occupyList(record.source.project); !vacant {
			return refuse()
		}
	default:
		if _, vacant := s.occupyAll(record); !vacant {
			return refuse()
		}
	}
	if removePrivate(receiptPath(s.directory, id)) != nil {
		return refuse()
	}
	s.change(e, func() {
		e.busy, e.unresolved, e.state, e.reason, e.readiness, e.held = false, false, StateStopped, "", ReadinessUnchecked, ""
		delete(s.unreadable, id)
		e.phases, e.observed = basePhases(e.record), time.Time{}
	})
	return nil
}

// reconcileTarget is the project a manager receipt recorded. A receipt of
// this version names it itself. One of an earlier version has no name, and
// only its enrolled record, which fixes root and name by itself, supplies
// them; a record that has moved to another root, or a declaration, does
// not.
func reconcileTarget(origin int, record Installed, stored receipt) (name, root string, known bool) {
	if stored.Manager != ManagerDDEV || (stored.Kind != "" && stored.Kind != kindManager) {
		return "", "", false
	}
	if stored.Name != "" && stored.Root != "" {
		return stored.Name, stored.Root, true
	}
	if origin != originEnrolled || stored.Purpose != purposeStart || record.Manager != ManagerDDEV || record.DDEV == nil || record.DDEV.Name == "" ||
		(stored.Root != "" && stored.Root != record.Root) || (stored.Name != "" && stored.Name != record.DDEV.Name) {
		return "", "", false
	}
	return record.DDEV.Name, record.Root, true
}
