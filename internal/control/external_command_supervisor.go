//go:build unix

package control

import (
	"context"
	"time"

	"github.com/jochenrieger/aid/internal/platform"
)

// Explicit Stop of a declared command server this supervisor did not start
// (plan 026). Observation keeps a private proof of one verified leaf process
// beside the entry; it creates no run and no receipt and is not a drain
// target. Only an accepted explicit Stop acts on it: it is busy work that
// reserves the root, proves the same target again, records its intent and
// then lets the helper signal exactly that identity. A restart keeps only
// the receipt's uncertainty; reconciliation reads absence and signals
// nothing.

// externalProofAge bounds how long an observed proof may back a shown Stop.
// Observation renews it well within the bound; an older proof no longer
// offers Stop and its expiry advances the entry's revision.
const externalProofAge = 30 * time.Second

func leafDigest(p *externalCommandProof) string {
	if p == nil {
		return ""
	}
	return p.Digest
}

// discoverLeaf proves the external target of a declared command server from
// fresh reads, or returns nil. Why a proof failed stays private: the entry
// keeps its truthful "Stop unavailable" reason.
func (s *Supervisor) discoverLeaf(record Installed, observations map[string]occupancy, previous *externalCommandProof) *externalCommandProof {
	if s.config.ExternalCommands == nil || !record.sessionCommand() {
		return nil
	}
	x := s.config.ExternalCommands
	if previous.Fresh(x.clock.Now(), 2*externalProofAge/3-time.Nanosecond) && proofMatchesOccupancy(previous, observations) {
		return previous
	}
	ctx, cancel := context.WithTimeout(s.lifetime, observeTimeout)
	defer cancel()
	proof, reason := x.discoverAt(ctx, record, time.Time{}, observations)
	if reason != "" {
		return nil
	}
	return proof
}

func proofMatchesOccupancy(proof *externalCommandProof, observations map[string]occupancy) bool {
	for _, endpoint := range proof.Endpoints {
		result := observations[endpoint.URL]
		if !result.Known || result.Occupied != endpoint.Occupied {
			return false
		}
		if result.Occupied {
			family, address, ok := pinnedListener(endpoint, result.Pinned)
			if !ok || family != endpoint.Family || address != endpoint.Address {
				return false
			}
		}
	}
	return true
}

func (s *Supervisor) leafFreshLocked(e *entry) bool {
	x := s.config.ExternalCommands
	return x != nil && e.leaf.Fresh(x.clock.Now(), externalProofAge)
}

// expireLeavesLocked drops every idle proof that outlived its age bound. The
// revision advances, so a Stop shown with it is stale.
func (s *Supervisor) expireLeavesLocked() {
	for _, e := range s.entries {
		if e.leaf == nil || e.busy || s.leafFreshLocked(e) {
			continue
		}
		e.leaf = nil
		if e.state == StateExternal && e.reason == "" {
			e.reason = ReasonStartedOutside
		}
		s.reviseLocked(e)
	}
}

// boundarySource reads the current catalogue roots strictly below a root.
// The catalogue source provides it.
type boundarySource interface {
	catalogueBoundaries(root string) ([]string, bool)
}

// operationCommands returns the helper of one accepted operation: the
// configured one, reading the current catalogue roots before each signal to
// a working directory below the root. Without a catalogue source such a
// working directory is never signalled.
func (s *Supervisor) operationCommands() *externalCommands {
	x := s.config.ExternalCommands
	source, ok := s.config.Source.(boundarySource)
	if x == nil || !ok {
		return x
	}
	y := *x
	y.boundaries = source.catalogueBoundaries
	return &y
}

// stopExternalCommand runs one accepted explicit Stop of a declared command
// server this supervisor did not start. A declaration changed since the
// acceptance, or a target that no longer has the accepted proof's digest,
// refuses before anything is stored or signalled. A declaration that is
// gone does not retarget or cancel the operation: the frozen target must
// still hold. The intent is durable before the helper's first signal; the
// helper rechecks the frozen target immediately before each signal and
// never signals a group, session, ancestor or replacement. Accepted tree
// descendants use only their own identity-bound signals. A
// working directory below the root keeps its directory chain and stays
// clear of the current catalogue roots up to each signal.
// Stopped needs the identity positively ended and every endpoint vacant in
// time; anything else keeps the receipt and the root reserved.
func (s *Supervisor) stopExternalCommand(e *entry, record Installed, accepted *externalCommandProof, operation string) {
	x := s.operationCommands()
	// refuse settles an operation that signalled nothing. The state is what
	// the endpoints show now; the next observation proves it again.
	refuse := func(reason string) {
		state := StateStopped
		switch occupied, vacant, _ := s.occupyList(record.source.own); {
		case occupied:
			state = StateExternal
		case !vacant:
			state = StateUnknown
		}
		s.release(e, state, reason)
	}
	s.refreshSource(true)
	s.mu.Lock()
	current, declared := s.current[record.ID]
	s.mu.Unlock()
	if declared && current.Snapshot != record.Snapshot {
		refuse(ReasonStaleRequest)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), observeTimeout)
	_, reason := x.Reconfirm(ctx, record, accepted)
	cancel()
	if reason != "" {
		refuse(ReasonStaleRequest)
		return
	}
	started := s.config.Now()
	if !s.saveLeaf(e, record, operation, accepted, started, stageAccepted, "") {
		// No durable intent, no signal.
		refuse(ReasonPersistFailed)
		return
	}
	s.change(e, func() { e.setPhase(PhaseCommand, StateStopping, ReadinessUnchecked, "") })
	deadline := record.stopDeadline()
	report := x.Terminate(context.Background(), accepted, externalCommandTiming{Grace: deadline * 2 / 3, Deadline: deadline, Poll: s.config.Poll})
	if report.State == StateStopped && report.Ended && report.Vacant {
		s.release(e, StateStopped, "")
		return
	}
	// A surviving or replacing process is a failed Stop, anything undecided
	// unknown. Either way the receipt stays: if it cannot be rewritten, the
	// stored intent stays as the safe side. Nothing is retried or adopted.
	state, reason := StateUnknown, ReasonOwnershipUnknown
	if report.State == StateFailed {
		state, reason = StateFailed, ReasonStopFailed
		if report.Reason == externalSurvived {
			reason = ReasonStopTimeout
		}
	}
	s.saveLeaf(e, record, operation, accepted, started, stageUnresolved, reason)
	s.change(e, func() {
		e.busy, e.unresolved, e.openReady, e.leaf = false, true, false, nil
		e.state, e.reason, e.readiness = state, reason, ReadinessUnchecked
		e.setPhase(PhaseCommand, state, ReadinessUnchecked, reason)
	})
}

// saveLeaf stores the receipt of an explicit command Stop: the frozen
// proof's identity and endpoints, never its command, environment, paths of
// the process or listener census.
func (s *Supervisor) saveLeaf(e *entry, record Installed, operation string, p *externalCommandProof, started time.Time, stage, reason string) bool {
	id := p.Identity
	stored := receipt{ID: record.ID, RunID: operation, Epoch: s.epoch, Stage: stage, Manager: ManagerCommand, Kind: kindLeaf, Purpose: purposeExternalStop,
		Root: record.Root, RecordKey: record.RecordKey, SurfaceID: record.SurfaceID, StartedAt: started.UTC().Format(time.RFC3339), Reason: reason,
		Process: &processReceipt{PID: id.PID, UID: id.UID, Start: id.Start.UnixNano(), Version: id.Version, Unique: id.Unique}}
	if len(p.Tree) > 0 {
		stored.Kind = kindTree
		stored.Process = nil
		for _, m := range p.Tree {
			id := m.Identity
			stored.Tree = append(stored.Tree, processReceipt{PID: id.PID, UID: id.UID, Start: id.Start.UnixNano(), Version: id.Version, Unique: id.Unique})
		}
	}
	for _, endpoint := range p.Endpoints {
		stored.Endpoints = append(stored.Endpoints, endpointReceipt{URL: endpoint.URL, Key: endpoint.Key, Occupied: endpoint.Occupied,
			Family: endpoint.Family, Address: endpoint.Address, Port: endpoint.Port})
	}
	s.mu.Lock()
	stored.Revision = e.revision + 1
	s.mu.Unlock()
	if writeReceipt(s.directory, stored) != nil {
		s.config.Log("run receipt could not be stored for " + record.ID)
		return false
	}
	return true
}

// leafAbsent reconciles a stored explicit command Stop from the receipt
// alone: the recorded identity positively ended and every recorded endpoint
// positively vacant. It sends no signal.
func (s *Supervisor) leafAbsent(stored receipt) bool {
	x := s.config.ExternalCommands
	if x == nil || (stored.Kind != kindLeaf && stored.Kind != kindTree) || (stored.Kind == kindLeaf && !stored.Process.valid()) {
		return false
	}
	identities := []platform.ExternalIdentity{}
	records := stored.Tree
	if stored.Kind == kindLeaf {
		records = []processReceipt{*stored.Process}
	}
	for _, id := range records {
		identities = append(identities, platform.ExternalIdentity{PID: id.PID, UID: id.UID, Start: time.Unix(0, id.Start).UTC(), Version: id.Version, Unique: id.Unique})
	}
	endpoints := []externalCommandEndpoint{}
	for _, endpoint := range stored.Endpoints {
		endpoints = append(endpoints, externalCommandEndpoint{URL: endpoint.URL, Key: endpoint.Key, Occupied: endpoint.Occupied,
			Family: endpoint.Family, Address: endpoint.Address, Port: endpoint.Port})
	}
	ctx, cancel := context.WithTimeout(context.Background(), observeTimeout)
	defer cancel()
	var report externalCommandReport
	if stored.Kind == kindTree {
		report = x.reconcileTree(ctx, identities, endpoints)
	} else {
		report = x.Reconcile(ctx, identities[0], endpoints)
	}
	return report.State == StateStopped && report.Ended && report.Vacant
}
