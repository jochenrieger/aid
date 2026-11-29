//go:build unix

package control

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jochenrieger/aid/internal/platform"
)

// startCommand runs the command manager's start: a fresh setup check, a
// vacant endpoint, one direct exec in a new process group, then readiness.
// The start is not cancellable; it settles within its deadline.
func (s *Supervisor) startCommand(e *entry, record Installed, runID string) {
	deadline := time.Now().Add(record.startDeadline())
	// Before the spawn nothing exists, so a refusal clears the intent.
	refuse := func(state, reason string, block string) {
		s.release(e, state, reason)
		if block != "" {
			s.change(e, func() { e.block = block })
		}
	}
	if ok, reason := s.snapshotMatches(record, true); !ok {
		refuse(StateStopped, "", reason)
		return
	}
	// The preflight is no ownership proof for a later listener; it only
	// keeps this run off a port somebody else holds.
	switch occupied, vacant := s.occupyAll(record); {
	case occupied:
		refuse(StateExternal, ReasonStartedOutside, "")
		return
	case !vacant:
		refuse(StateFailed, ReasonAdmissionIncomplete, "")
		return
	}
	r := &run{id: runID, record: record, started: s.config.Now(), children: map[string]child{}}
	if !s.announce(e, r, PhaseCommand) {
		refuse(StateFailed, ReasonPersistFailed, "")
		return
	}
	owned, err := s.config.Processes.Spawn(launch{
		Path: record.Command.Executable, Args: record.Command.Args, Dir: record.Cwd, Env: s.environment(record.Command.Env),
	})
	if err != nil {
		// A refused spawn created no process.
		refuse(StateFailed, ReasonStartFailed, "")
		return
	}
	s.recorded(e, r, func() { r.children[PhaseCommand] = owned })
	s.change(e, func() {
		e.run = r
		e.setPhase(PhaseCommand, StateStarting, ReadinessChecking, "")
	})
	answered := false
	for {
		select {
		case <-owned.Exited():
			s.settleCommand(e, r, StateFailed, ReasonStartFailed)
			return
		default:
		}
		ready, open := s.readyAll(record, PhaseCommand)
		answered = ready
		// An answer alone says nothing about who answers: another process
		// may have taken the port after the preflight. Ready, and with it
		// "Open local", needs a listener inside the owned process group.
		if ready && s.attributed(record, owned, PhaseCommand) {
			s.change(e, func() {
				e.busy, e.state, e.readiness, e.reason, e.openReady = false, StateRunning, ReadinessReady, "", open
				e.setPhase(PhaseCommand, StateRunning, ReadinessReady, "")
			})
			return
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(s.config.Poll)
	}
	s.change(e, func() {
		e.busy, e.openReady = false, false
		if answered {
			// The owned server runs and the endpoint answers, but the two
			// could not be tied together: reported separately, never as
			// this run's readiness.
			e.state, e.readiness, e.reason = StateRunning, ReadinessUnchecked, ReasonEndpointUnattributed
			e.setPhase(PhaseCommand, StateRunning, ReadinessUnchecked, ReasonEndpointUnattributed)
			return
		}
		// The owned server still runs but never answered: a failure with
		// Stop available, never an invented success.
		e.state, e.readiness, e.reason = StateFailed, ReadinessFailed, ReasonStartTimeout
		e.setPhase(PhaseCommand, StateFailed, ReadinessFailed, ReasonStartTimeout)
	})
}

// attributed reports whether every endpoint of the phase is held by a
// listener inside the owned process group. Both exact loopback bindings
// (127.0.0.1 / ::1) and local wildcard bindings (0.0.0.0 / ::) are accepted
// when no other process outside the owned group holds a conflicting listener.
func (s *Supervisor) attributed(record Installed, owned child, phase string) bool {
	for _, endpoint := range record.Readiness {
		if endpoint.Phase != phase {
			continue
		}
		target, hostPort, err := endpoint.target()
		if err != nil {
			return false
		}
		ip := net.ParseIP(target.Hostname())
		_, text, _ := net.SplitHostPort(hostPort)
		port, err := strconv.Atoi(text)
		if ip == nil || !ip.IsLoopback() || err != nil {
			return false
		}
		family, address := "IPv6", ip.String()
		if four := ip.To4(); four != nil {
			family, address = "IPv4", four.String()
		}
		bound, exact, known := listensLocal(owned.Listens, family, address, port)
		if !bound || !known {
			return false
		}
		if !exact && !s.wildcardUncontested(family, address, port, owned.PID(), false) {
			return false
		}
	}
	return true
}

// resolveCwdIdentity verifies that root and cwd are canonical non-symlink
// directories with cwd contained inside root, and reads cwd's (device, inode)
// from a single held directory handle opened without following symlinks at any
// ancestor or child component.
func resolveCwdIdentity(ctx context.Context, root, cwd string) (dev, ino uint64, ok bool) {
	if !cleanAbsolute(root) || !cleanAbsolute(cwd) || !within(root, cwd) {
		return 0, 0, false
	}
	if systemDirectories != nil {
		opened, outcome := systemDirectories.OpenRoot(ctx, root)
		if outcome != platform.Found || opened == nil {
			return 0, 0, false
		}
		handles := []platform.Directory{opened}
		defer func() {
			for i := len(handles) - 1; i >= 0; i-- {
				handles[i].Close()
			}
		}()
		cur := opened
		if cwd != root {
			rel, err := filepath.Rel(root, cwd)
			if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
				return 0, 0, false
			}
			for _, component := range strings.Split(rel, string(filepath.Separator)) {
				next, childOutcome := cur.OpenChild(component)
				if childOutcome != platform.Found || next == nil {
					return 0, 0, false
				}
				handles = append(handles, next)
				cur = next
			}
		}
		entry, statOutcome := cur.Stat()
		if statOutcome != platform.Found || !entry.Directory || entry.Inode == 0 {
			return 0, 0, false
		}
		return uint64(entry.Device), entry.Inode, true
	}
	if !canonicalDirectory(root) || !canonicalDirectory(cwd) {
		return 0, 0, false
	}
	info, err := os.Lstat(cwd)
	if err != nil || !info.IsDir() {
		return 0, 0, false
	}
	dev, ino, ok = inode(info)
	return dev, ino, ok && ino != 0
}

// listensLocal checks whether an owned process group or session holds a
// listener positively covering the probed loopback (family, address, port).
// Exact loopback matches are checked first, followed ONLY by the matching
// same-family wildcard (0.0.0.0 for IPv4, :: for IPv6). Cross-family IPv6 ::
// is never credited as positive IPv4 coverage without IPV6_V6ONLY evidence.
func listensLocal(listens func(string, string, int) (bool, bool), family, address string, port int) (bound, exact, known bool) {
	if b, k := listens(family, address, port); b && k {
		return true, true, true
	} else if !k {
		return false, false, false
	}
	wildcardAddr := "::"
	if family == "IPv4" {
		wildcardAddr = "0.0.0.0"
	}
	b, k := listens(family, wildcardAddr, port)
	if !k {
		return false, false, false
	}
	return b, false, true
}

// wildcardUncontested verifies via the complete external listener census and
// the host-wide exact-loopback vacancy check that no other process (same UID
// or another UID) holds a competing exact or overlapping wildcard listener
// covering (family, address, port). Incomplete or unavailable competitor
// evidence always refuses wildcard attribution.
func (s *Supervisor) wildcardUncontested(family, address string, port, ownerID int, isSession bool) bool {
	if s.config.ExternalCommands == nil || s.config.ExternalCommands.control == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(s.lifetime, probeTimeout)
	defer cancel()
	owners, result := s.config.ExternalCommands.control.ListenerOwners(ctx, port)
	if result != platform.ExternalOK {
		return false
	}
	endpoint := externalCommandEndpoint{Family: family, Address: address, Port: port}
	for _, owner := range owners {
		inOwned := false
		if isSession {
			if sid, err := platform.SessionOf(owner.PID); err == nil && sid == ownerID {
				inOwned = true
			}
		} else {
			if pgid, err := syscall.Getpgid(owner.PID); err == nil && pgid == ownerID {
				inOwned = true
			}
		}
		if inOwned {
			continue
		}
		for _, l := range owner.Listeners {
			if l.Port != port {
				continue
			}
			kind, reason := classifyListener(l, endpoint)
			if reason != "" || kind == listenerExact || kind == listenerWildcard || kind == listenerOverlap {
				return false
			}
		}
	}
	return s.config.ExternalCommands.exactLoopbackFree(family, address, port)
}

// settleCommand decides the end of a command run after its leader exited.
// Stopped needs a proven empty process group and a proven vacant endpoint.
func (s *Supervisor) settleCommand(e *entry, r *run, state, reason string) {
	owned := r.children[PhaseCommand]
	if !s.groupGone(owned) {
		// Descendants outlived the leader. Their group is not signalled.
		s.abandon(e, r, ReasonOwnershipUnknown)
		return
	}
	switch occupied, vacant := s.occupyAll(r.record); {
	case occupied:
		// The run is gone, the port is not: whoever holds it is not ours.
		s.release(e, StateExternal, ReasonStartedOutside)
	case !vacant:
		s.abandon(e, r, ReasonOwnershipUnknown)
	default:
		if state == StateFailed {
			s.change(e, func() { e.setPhase(PhaseCommand, StateFailed, ReadinessFailed, reason) })
		}
		s.release(e, state, reason)
	}
}

func (s *Supervisor) stopCommand(e *entry, r *run) {
	owned := r.children[PhaseCommand]
	s.change(e, func() { e.setPhase(PhaseCommand, StateStopping, ReadinessUnchecked, "") })
	exited, _ := s.terminate(owned, time.Now().Add(r.record.stopDeadline()))
	if !exited {
		select {
		case <-owned.Exited():
		default:
			// Either the leader could not be verified, so nothing was
			// signalled, or it ignored the signals. The handle stays.
			s.change(e, func() {
				e.busy, e.state, e.reason = false, StateFailed, ReasonStopTimeout
				e.setPhase(PhaseCommand, StateUnknown, ReadinessUnchecked, ReasonStopTimeout)
			})
			return
		}
	}
	s.settleCommand(e, r, StateStopped, "")
}

// watch looks after an owned run between transitions: an exit, the endpoint
// readiness and, for a manager, the binding of its resources.
func (s *Supervisor) watch(e *entry, r *run, generation int) {
	if r.session != nil {
		s.watchSource(e, r, generation)
		return
	}
	if r.record.Manager == ManagerDDEV {
		s.watchDDEV(e, r, generation)
		return
	}
	owned := r.children[PhaseCommand]
	select {
	case <-owned.Exited():
		if !s.claim(e, generation) {
			return
		}
		s.settleCommand(e, r, StateFailed, ReasonExited)
		return
	default:
	}
	ready, open := s.readyAll(r.record, PhaseCommand)
	attributed := ready && s.attributed(r.record, owned, PhaseCommand)
	s.apply(e, generation, func() {
		if e.state != StateRunning {
			return
		}
		switch {
		case attributed:
			e.readiness, e.reason, e.openReady = ReadinessReady, "", open
		case ready:
			e.readiness, e.reason, e.openReady = ReadinessUnchecked, ReasonEndpointUnattributed, false
		default:
			e.readiness, e.reason, e.openReady = ReadinessFailed, "", false
		}
		e.setPhase(PhaseCommand, StateRunning, e.readiness, e.reason)
	})
}

// claim turns a background finding into a transition, unless one began.
func (s *Supervisor) claim(e *entry, generation int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e.busy || e.generation != generation {
		return false
	}
	e.busy = true
	e.generation++
	s.reviseLocked(e)
	return true
}

// startSource runs the start of a declared command: the declaration is read
// again, every declared local address of the project must be vacant, then
// the command runs in an anchored session until its health addresses answer
// from that session. The whole start can be cancelled: before anything is
// spawned, while the anchor starts and during readiness. The root has been
// reserved since the action was accepted.
func (s *Supervisor) startSource(e *entry, record Installed, runID string, cancel <-chan struct{}) {
	deadline := time.Now().Add(record.startDeadline())
	cancelled := func() bool {
		select {
		case <-cancel:
			return true
		default:
			return false
		}
	}
	// publish applies a result of the start unless Stop was accepted first.
	// Both happen under the same lock, so a late result never revives a
	// cancelled run.
	publish := func(mutate func()) bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		if cancelled() {
			return false
		}
		before := e.state
		mutate()
		s.reviseLocked(e)
		if e.state != before {
			e.changedAt = s.config.Now()
		}
		return true
	}
	// Before the spawn nothing exists, so a refusal clears the intent.
	if cancelled() {
		s.release(e, StateStopped, "")
		return
	}
	// Immediately before the spawn the declaration must still be the
	// accepted one.
	s.refreshSource(true)
	s.mu.Lock()
	current := s.digests[record.ID] == record.Snapshot
	s.mu.Unlock()
	if !current {
		s.release(e, StateStopped, ReasonStaleRequest)
		return
	}
	// The preflight is no ownership proof for a later listener; it only
	// keeps this run off an address somebody else holds.
	if occupied, vacant, _ := s.occupyList(record.source.project); occupied || !vacant {
		switch own, _, _ := s.occupyList(record.source.own); {
		case own:
			s.release(e, StateExternal, ReasonStartedOutside)
		case occupied:
			s.release(e, StateFailed, ReasonPortBusy)
		default:
			s.release(e, StateFailed, ReasonAdmissionIncomplete)
		}
		return
	}
	if !cleanAbsolute(record.Cwd) || !within(record.Root, record.Cwd) {
		s.release(e, StateFailed, ReasonStartFailed)
		return
	}
	dirDev, dirIno, dirOK := resolveCwdIdentity(s.lifetime, record.Root, record.Cwd)
	if !dirOK {
		if _, isSystem := s.config.Sessions.(systemSessions); isSystem || record.Cwd != record.Root {
			s.release(e, StateFailed, ReasonStartFailed)
			return
		}
	}
	if cancelled() {
		s.release(e, StateStopped, "")
		return
	}
	r := &run{id: runID, record: record, started: s.config.Now(), children: map[string]child{}}
	if !s.announce(e, r, PhaseCommand) {
		s.release(e, StateFailed, ReasonPersistFailed)
		return
	}
	// Preserve the fixed dispatch guards that prevent implicit package-manager
	// downloads and automatic dependency installation, applied after any
	// manifest env so .aid.yml can never override them.
	env := map[string]string{}
	for name, value := range record.source.env {
		if safeAidEnvName(name) {
			env[name] = value
		}
	}
	env["PATH"] = s.config.Path
	env["LANG"] = s.config.Lang
	env["COREPACK_ENABLE_NETWORK"] = "0"
	env["pnpm_config_pm_on_fail"] = "error"
	env["pnpm_config_verify_deps_before_run"] = "error"
	owned, err := s.config.Sessions.Anchor(anchorSpec{
		Dir:       record.Cwd,
		DirDevice: dirDev,
		DirInode:  dirIno,
		Command:   record.source.command,
		Argv:      append([]string(nil), record.source.argv...),
		Env:       s.environment(env),
	})
	if err != nil {
		// A refused anchor executed nothing.
		s.release(e, StateFailed, ReasonStartFailed)
		return
	}
	s.recorded(e, r, func() { r.session = owned })
	s.mu.Lock()
	e.run = r
	if !cancelled() {
		e.setPhase(PhaseCommand, StateStarting, ReadinessChecking, "")
	}
	s.reviseLocked(e)
	s.mu.Unlock()
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	answered := false
	for {
		select {
		case <-cancel:
			// Stop was accepted: the same run is ended and settled here.
			s.endSource(e, r, StateStopped, "")
			return
		case <-owned.CommandExited():
			if cancelled() {
				s.endSource(e, r, StateStopped, "")
				return
			}
			// A command that ends during its start has failed, whatever
			// its status. What it left in the session is cleaned up.
			s.endSource(e, r, StateFailed, ReasonStartFailed)
			return
		case <-timer.C:
			if publish(func() {
				e.busy, e.openReady, e.cancel = false, false, nil
				if answered {
					e.state, e.readiness, e.reason = StateRunning, ReadinessUnchecked, ReasonEndpointUnattributed
					e.setPhase(PhaseCommand, StateRunning, ReadinessUnchecked, ReasonEndpointUnattributed)
					return
				}
				// The owned session still runs but never answered: a
				// failure with Stop available, never an invented success.
				e.state, e.readiness, e.reason = StateFailed, ReadinessFailed, ReasonStartTimeout
				e.setPhase(PhaseCommand, StateFailed, ReadinessFailed, ReasonStartTimeout)
			}) {
				return
			}
			continue
		default:
		}
		if len(record.Readiness) == 0 {
			// No declared health: nothing is requested. A listener on the
			// surface's own address inside the owned session makes the run
			// running with readiness unchecked, Stop available and Open
			// withheld; it is never a readiness answer.
			held, _, pinned := s.occupyList(record.source.own)
			answered = held
			if held && s.attributedSession(record.source.own, owned, pinned) && publish(func() {
				e.busy, e.state, e.readiness, e.reason, e.openReady, e.cancel = false, StateRunning, ReadinessUnchecked, "", false, nil
				e.setPhase(PhaseCommand, StateRunning, ReadinessUnchecked, "")
			}) {
				return
			}
		} else {
			ready, pinned := s.readyList(record.Readiness)
			answered = ready
			// An answer alone says nothing about who answers. Ready, and
			// with it "Open local", needs a listener inside the owned
			// session on exactly the address the probe reached.
			if ready && s.attributedSession(record.Readiness, owned, pinned) && publish(func() {
				e.busy, e.state, e.readiness, e.reason, e.openReady, e.cancel = false, StateRunning, ReadinessReady, "", true, nil
				e.setPhase(PhaseCommand, StateRunning, ReadinessReady, "")
			}) {
				return
			}
		}
		pause := time.NewTimer(s.config.Poll)
		select {
		case <-cancel:
		case <-owned.CommandExited():
		case <-pause.C:
		}
		pause.Stop()
	}
}

// attributedSession reports whether every given address is held by a
// listener inside the owned session, on the exact loopback address the
// probe was pinned to or a covering local wildcard (0.0.0.0 / ::) with no
// competing listener outside the session. No address attributes nothing.
func (s *Supervisor) attributedSession(endpoints []Endpoint, owned session, pinned map[string]string) bool {
	check := func(listens func(string, string, int) (bool, bool)) bool {
		if len(endpoints) == 0 {
			return false
		}
		for _, endpoint := range endpoints {
			_, hostPort, err := endpoint.target()
			ip := net.ParseIP(pinned[endpoint.URL])
			if err != nil || ip == nil || !ip.IsLoopback() {
				return false
			}
			_, text, _ := net.SplitHostPort(hostPort)
			port, err := strconv.Atoi(text)
			if err != nil {
				return false
			}
			family, address := "IPv6", ip.String()
			if four := ip.To4(); four != nil {
				family, address = "IPv4", four.String()
			}
			bound, exact, known := listensLocal(listens, family, address, port)
			if !bound || !known {
				return false
			}
			if !exact {
				if !s.wildcardUncontested(family, address, port, owned.PID(), true) {
					return false
				}
			}
		}
		return true
	}
	if native, ok := owned.(*systemSession); ok {
		return native.withListenerPass(check)
	}
	return check(owned.Listens)
}

// terminateSession ends an owned session: TERM to every verified member,
// then KILL, each sent once per member and never to the anchor, which ends
// by itself once it is alone. It reports whether the session is proven gone.
func (s *Supervisor) terminateSession(owned session, deadline time.Time) bool {
	escalate := deadline.Add(-time.Until(deadline) / 3)
	for {
		select {
		case <-owned.Done():
			return owned.Clean()
		default:
		}
		sig := syscall.SIGTERM
		if time.Now().After(escalate) {
			sig = syscall.SIGKILL
		}
		// A member that cannot be verified is not signalled. The loop goes
		// on: only the anchor's own finding ends it.
		owned.Signal(sig)
		if time.Now().After(deadline) {
			return false
		}
		pause := time.NewTimer(s.config.Poll)
		select {
		case <-owned.Done():
		case <-pause.C:
		}
		pause.Stop()
	}
}

// endSource ends a declared command's run and settles it: after a Stop, a
// cancelled start, a command that exited and a failed start alike. Stopped
// needs the anchor's report of an empty session and vacant addresses. Until
// the session is proven gone the run keeps its authority.
func (s *Supervisor) endSource(e *entry, r *run, state, reason string) {
	s.change(e, func() {
		if state == StateStopped {
			e.setPhase(PhaseCommand, StateStopping, ReadinessUnchecked, "")
		}
	})
	if !s.terminateSession(r.session, time.Now().Add(r.record.stopDeadline())) {
		select {
		case <-r.session.Done():
			// The anchor ended without finding its session empty. Nothing
			// holds the session ID any more, so nothing more is signalled.
			s.abandon(e, r, ReasonOwnershipUnknown)
		default:
			// A member could not be verified or ignored the signals. The
			// anchor and the handle stay; Stop can be asked again.
			s.change(e, func() {
				e.busy, e.cancel, e.openReady = false, nil, false
				e.state, e.readiness, e.reason = StateFailed, ReadinessUnchecked, ReasonStopTimeout
				e.setPhase(PhaseCommand, StateUnknown, ReadinessUnchecked, ReasonStopTimeout)
			})
		}
		return
	}
	switch occupied, vacant, _ := s.occupyList(r.record.source.project); {
	case occupied:
		// The run is gone, an address is not: whoever holds it is not ours.
		s.release(e, StateExternal, ReasonStartedOutside)
	case !vacant:
		s.abandon(e, r, ReasonOwnershipUnknown)
	default:
		if state == StateFailed {
			s.change(e, func() { e.setPhase(PhaseCommand, StateFailed, ReadinessFailed, reason) })
		}
		s.release(e, state, reason)
	}
}

// watchSource looks after a declared command between transitions.
func (s *Supervisor) watchSource(e *entry, r *run, generation int) {
	select {
	case <-r.session.CommandExited():
		if !s.claim(e, generation) {
			return
		}
		// Survivors of an ended command are cleaned up, not left behind.
		s.endSource(e, r, StateFailed, ReasonExited)
		return
	default:
	}
	if len(r.record.Readiness) == 0 {
		// No declared health: readiness stays unchecked and Open withheld;
		// only the attribution of the surface's own listener is followed,
		// by occupancy alone.
		held, _, pinned := s.occupyList(r.record.source.own)
		unattributed := held && !s.attributedSession(r.record.source.own, r.session, pinned)
		s.apply(e, generation, func() {
			if e.state != StateRunning {
				return
			}
			e.readiness, e.reason, e.openReady = ReadinessUnchecked, "", false
			if unattributed {
				e.reason = ReasonEndpointUnattributed
			}
			e.setPhase(PhaseCommand, StateRunning, e.readiness, e.reason)
		})
		return
	}
	ready, pinned := s.readyList(r.record.Readiness)
	attributed := ready && s.attributedSession(r.record.Readiness, r.session, pinned)
	s.apply(e, generation, func() {
		if e.state != StateRunning {
			return
		}
		switch {
		case attributed:
			e.readiness, e.reason, e.openReady = ReadinessReady, "", true
		case ready:
			e.readiness, e.reason, e.openReady = ReadinessUnchecked, ReasonEndpointUnattributed, false
		default:
			e.readiness, e.reason, e.openReady = ReadinessFailed, "", false
		}
		e.setPhase(PhaseCommand, StateRunning, e.readiness, e.reason)
	})
}
