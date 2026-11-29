//go:build unix

package control

import (
	"context"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/jochenrieger/aid/internal/adapters"
)

// occupyAll checks whether any endpoint of a record is held, by TCP alone:
// no request is sent. vacant needs every endpoint positively vacant.
func (s *Supervisor) occupyAll(record Installed) (occupied, vacant bool) {
	occupied, vacant, _ = s.occupyList(record.Readiness)
	return occupied, vacant
}

// occupyList checks a list of addresses by TCP alone. pinned holds, per
// address that accepted a connection, the exact loopback address dialled.
func (s *Supervisor) occupyList(endpoints []Endpoint) (occupied, vacant bool, pinned map[string]string) {
	vacant, pinned = true, map[string]string{}
	for url, result := range s.occupancies(endpoints) {
		occupied = occupied || result.Occupied
		vacant = vacant && result.Known && !result.Occupied
		if result.Occupied {
			pinned[url] = result.Pinned
		}
	}
	return occupied, vacant, pinned
}

func (s *Supervisor) occupancies(endpoints []Endpoint) map[string]occupancy {
	byAddress := make(map[string]occupancy)
	results := make(map[string]occupancy, len(endpoints))
	for _, endpoint := range endpoints {
		_, address, err := endpoint.target()
		if err != nil {
			results[endpoint.URL] = occupancy{}
			continue
		}
		host, port, _ := net.SplitHostPort(address)
		if ip := net.ParseIP(host); ip != nil {
			host = ip.String()
		}
		if number, err := strconv.Atoi(port); err == nil {
			port = strconv.Itoa(number)
		}
		address = net.JoinHostPort(host, port)
		result, checked := byAddress[address]
		if !checked {
			result = s.config.Prober.Occupy(s.lifetime, endpoint)
			byAddress[address] = result
		}
		results[endpoint.URL] = result
	}
	return results
}

// readyAll checks the declared readiness endpoints of one phase, or of all
// phases for "". A phase without any endpoint is not ready: no check is no
// readiness.
func (s *Supervisor) readyAll(record Installed, phase string) (ready, open bool) {
	return s.readyAllContext(s.lifetime, record, phase)
}

func (s *Supervisor) readyAllContext(ctx context.Context, record Installed, phase string) (ready, open bool) {
	checked := 0
	ready = true
	for _, endpoint := range record.Readiness {
		if phase != "" && endpoint.Phase != phase {
			continue
		}
		checked++
		result := s.config.Prober.Ready(ctx, endpoint)
		ready = ready && result.Ready
		if endpoint.Open && result.Ready {
			open = true
		}
	}
	return ready && checked > 0, open
}

// readyList checks explicit health addresses. An empty list is not ready.
// pinned holds, per address that accepted a connection, the exact loopback
// address the request went to.
func (s *Supervisor) readyList(endpoints []Endpoint) (ready bool, pinned map[string]string) {
	ready, pinned = len(endpoints) > 0, map[string]string{}
	for _, endpoint := range endpoints {
		result := s.config.Prober.Ready(s.lifetime, endpoint)
		ready = ready && result.Ready
		if result.Occupied {
			pinned[endpoint.URL] = result.Pinned
		}
	}
	return ready, pinned
}

func (s *Supervisor) startLoop() {
	s.work.Add(1)
	go func() {
		defer s.work.Done()
		s.loop()
	}()
}

// refreshBackground preserves the every-third-tick source-context checks.
// A due declaration refresh also runs on the intervening tick so the shared
// interval does not become 32 seconds when it is offset from that cadence.
func (s *Supervisor) refreshBackground(round int) {
	if round%3 != 0 {
		s.sourceMu.Lock()
		due := s.sourceAt.IsZero() || s.config.Now().Sub(s.sourceAt) >= sourceRefresh
		s.sourceMu.Unlock()
		if !due {
			return
		}
	}
	s.refreshSource(false)
}

// loop runs until Close. It reloads enrollments and keeps idle and owned
// entries observed.
func (s *Supervisor) loop() {
	ticker := time.NewTicker(s.config.Tick)
	defer ticker.Stop()
	for round := 0; ; round++ {
		select {
		case <-s.lifetime.Done():
			return
		case <-s.done:
			return
		case <-ticker.C:
		}
		s.refreshBackground(round)
		s.mu.Lock()
		// Settled withdrawn entries need no filesystem refresh to leave.
		// Keep lifecycle cleanup on the existing tick, independent of display lag.
		// While declarations are unavailable a withdrawn declared entry stays
		// visible with its source block until a resolve succeeds.
		for id, e := range s.entries {
			if s.sourceFailure != "" && e.origin == originSource {
				continue
			}
			if e.idle() && (e.removed || e.retired || e.origin == originOrphan) {
				s.dropLocked(id)
			}
		}
		if s.closing {
			s.mu.Unlock()
			return
		}
		s.expireLeavesLocked()
		now := s.config.Now()
		var batch []idleDDEVEntry
		for _, e := range s.entries {
			if e.busy || e.observing || (e.run == nil && e.unresolved) {
				continue
			}
			owned := e.run
			if owned != nil {
				if now.Sub(e.observed) < s.config.Tick || (!owned.checked.IsZero() && now.Sub(owned.checked) < 5*s.config.Tick && !owned.exited()) {
					continue
				}
				owned.checked = now
			} else if now.Sub(e.observed) < 5*s.config.Tick {
				continue
			}
			e.observing, e.observed = true, now
			e, generation := e, e.generation
			if owned == nil && e.record.Manager == ManagerDDEV {
				batch = append(batch, idleDDEVEntry{e, generation, e.record})
				continue
			}
			s.work.Add(1)
			go func() {
				defer s.work.Done()
				defer s.finishObservation(e)
				if owned != nil {
					s.watch(e, owned, generation)
				} else {
					s.observeIdle(e, generation)
				}
			}()
		}
		if len(batch) > 0 {
			s.work.Add(1)
			go func() {
				defer s.work.Done()
				s.observeIdleDDEVBatch(batch)
			}()
		}
		s.mu.Unlock()
	}
}

func (s *Supervisor) finishObservation(e *entry) {
	s.mu.Lock()
	e.observing = false
	s.mu.Unlock()
}

func (r *run) exited() bool {
	if r.session != nil {
		return channelClosed(r.session.CommandExited())
	}
	phase := PhaseCommand
	if r.record.Manager == ManagerDDEV {
		phase, _, _ = r.record.appPhase()
	}
	owned := r.children[phase]
	return owned != nil && !r.appStopped && !r.appExited && channelClosed(owned.Exited())
}

func channelClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

type idleDDEVEntry struct {
	e          *entry
	generation int
	record     Installed
}

func (s *Supervisor) observeIdleDDEVBatch(entries []idleDDEVEntry) {
	projects := []adapters.ControlProject{}
	index := make(map[adapters.ControlProject]int)
	for _, task := range entries {
		if project, ok := idleDDEVProject(task.record); ok {
			if _, seen := index[project]; !seen {
				index[project] = len(projects)
				projects = append(projects, project)
			}
		}
	}
	results := s.observeProjects(projects)
	var readiness sync.WaitGroup
	for _, task := range entries {
		var observed ddevObservation
		if project, ok := idleDDEVProject(task.record); ok {
			observed = results[index[project]]
		}
		apply := func() {
			defer s.finishObservation(task.e)
			if s.lifetime.Err() == nil {
				s.observeIdleDDEV(task.e, task.generation, task.record, observed)
			}
		}
		// An outside run may need bounded network readiness checks. Keep
		// those independent so one slow endpoint delays no other project.
		if webRunning(observed) && admission(observed) == "" {
			readiness.Go(apply)
		} else {
			apply()
		}
	}
	readiness.Wait()
}

// apply stores an observation's result unless a transition began meanwhile.
func (s *Supervisor) apply(e *entry, generation int, mutate func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing || e.busy || e.generation != generation || s.entries[e.record.ID] != e {
		return
	}
	before := *e
	phases := append([]Phase{}, e.phases...)
	mutate()
	changed := before.state != e.state || before.reason != e.reason || before.readiness != e.readiness || before.block != e.block || before.openReady != e.openReady || before.run != e.run || before.unresolved != e.unresolved ||
		before.verdict != e.verdict || before.stopBlocked != e.stopBlocked || before.target.proofOf() != e.target.proofOf() || leafDigest(before.leaf) != leafDigest(e.leaf)
	for i := range phases {
		changed = changed || phases[i] != e.phases[i]
	}
	if !changed && e.leaf != before.leaf {
		// An unchanged proof can extend the period covered by the wire cache.
		s.stateVersion++
	}
	if changed {
		s.reviseLocked(e)
		if before.state != e.state {
			e.changedAt = s.config.Now()
		}
	}
}

// observeIdle looks at an entry that nothing owns: setup drift, and whether
// something runs that this supervisor did not start. It never takes
// authority over what it sees.
func (s *Supervisor) observeIdle(e *entry, generation int) {
	s.mu.Lock()
	record, previousLeaf := e.record, e.leaf
	s.mu.Unlock()
	switch {
	case record.Manager == ManagerDDEV:
		s.observeIdleDDEVBatch([]idleDDEVEntry{{e, generation, record}})
		return
	case record.Command == nil:
		// A declared server: its drift is the declaration's, read by the
		// source. Only the surface's own addresses are looked at here.
		state, reason, readiness, open := StateStopped, "", ReadinessUnchecked, false
		var leaf *externalCommandProof
		if record.source != nil {
			// Presence is TCP occupancy of the surface's own addresses; only
			// an explicitly declared health address is ever requested.
			observations := s.occupancies(record.source.own)
			occupied, vacant := false, true
			for _, result := range observations {
				occupied = occupied || result.Occupied
				vacant = vacant && result.Known && !result.Occupied
			}
			switch {
			case occupied:
				state, reason = StateExternal, ReasonStartedOutside
				if len(record.Readiness) > 0 {
					readiness = ReadinessFailed
					if ready, _ := s.readyList(record.Readiness); ready {
						readiness, open = ReadinessReady, true
					}
				}
				// Presence and readiness stay as probed; only a verified leaf
				// target makes the server stoppable.
				if leaf = s.discoverLeaf(record, observations, previousLeaf); leaf != nil {
					reason = ""
				}
			case !vacant:
				state, reason = StateUnknown, ReasonAdmissionIncomplete
			}
		}
		s.apply(e, generation, func() {
			e.leaf = leaf
			if e.state == StateFailed && state == StateStopped {
				return
			}
			e.state, e.reason, e.readiness, e.openReady = state, reason, readiness, open
		})
		return
	}
	_, block := s.snapshotMatches(record, false)
	state, reason, readiness, open := StateStopped, "", ReadinessUnchecked, false
	switch occupied, vacant := s.occupyAll(record); {
	case occupied:
		// An enrolled record's endpoints are explicit readiness endpoints.
		ready, opened := s.readyAll(record, "")
		state, reason, readiness, open = StateExternal, ReasonStartedOutside, ReadinessFailed, opened
		if ready {
			readiness = ReadinessReady
		}
	case !vacant:
		state, reason = StateUnknown, ReasonAdmissionIncomplete
	}
	s.apply(e, generation, func() {
		e.block = block
		// A failure stays visible until the next start; only a positive
		// finding replaces it.
		if e.state == StateFailed && state == StateStopped {
			return
		}
		e.state, e.reason, e.readiness, e.openReady = state, reason, readiness, open
	})
}
