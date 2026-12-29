//go:build unix

package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"github.com/jochenrieger/aid/internal/adapters"
	"slices"
	"sort"
	"time"
)

// The DDEV manager is a typed recipe with fixed invocations. Nothing else of
// DDEV is reachable: no other subcommand, no flag from a declaration or an
// enrollment, no engine start and no direct container write. An enrolled
// recipe and an explicit declaration skip project hooks; a normal declared
// form runs them only while none are configured. An explicit Stop of a
// project this supervisor did not start always skips them.
var ddevExternalStop = []string{"--skip-hooks", "stop"}

const (
	observeTimeout = 8 * time.Second
	observeTries   = 3
	// A stopped manager invocation gets this long to end after TERM.
	managerGrace = 20 * time.Second
	viteDeadline = 90 * time.Second
)

// ghostDeadline bounds the prepared Ghost command's preflight and boot.
// Tests shorten it.
var ghostDeadline = 120 * time.Second

// appDeadline bounds a generic .aid.yml DDEV web_command's startup.
var appDeadline = 120 * time.Second

// ddevObservation is the admission evidence the adapters supply: a fresh,
// complete read of one project on the verified local engine.
type ddevObservation struct {
	// Code is empty only for a complete observation.
	Code string
	// Engine is the opaque fingerprint of the verified endpoint and its
	// listener; DockerHost pins a child to exactly that endpoint.
	Engine, DockerHost string
	Registered         bool
	Declared           bool
	VersionVerified    bool
	// LocalOnly and HelpersPresent are read from the effective global and
	// project configuration and DDEV's helper directory, never assumed.
	LocalOnly      bool
	HelpersPresent bool
	Conflict       bool
	// HooksAbsent: no relevant configuration file configures hooks. Inputs
	// is the digest of the project's DDEV source files.
	HooksAbsent bool
	Inputs      string
	Containers  []ddevContainer
}

type ddevContainer struct {
	ID, Service, State, Health string
	OneOff                     bool
}

type ddevObserver interface {
	Observe(ctx context.Context, name, root string) ddevObservation
}

func (s *Supervisor) observeDDEV(record Installed) ddevObservation {
	return s.observeProject(record.DDEV.Name, record.Root)
}

// observeProject observes one project by its manager name and root. An engine
// whose processes changed during the read is read again: one such moment must
// not cost a run its ownership.
func (s *Supervisor) observeProject(name, root string) ddevObservation {
	if !s.acquireEngine(s.lifetime) {
		return ddevObservation{Code: "engine-deadline"}
	}
	defer s.releaseEngine()
	ctx, cancel := context.WithTimeout(s.lifetime, observeTimeout)
	defer cancel()
	for tries := 1; ; tries++ {
		seen := s.config.DDEV.Observe(ctx, name, root)
		if seen.Code != "engine-listener-changed" || tries == observeTries {
			return seen
		}
		select {
		case <-ctx.Done():
			return seen
		case <-time.After(s.config.Poll):
		}
	}
}

func (s *Supervisor) acquireEngine(ctx context.Context) bool {
	select {
	case s.engineGate <- struct{}{}:
		if ctx.Err() == nil {
			return true
		}
		s.releaseEngine()
	case <-ctx.Done():
	}
	return false
}

func (s *Supervisor) releaseEngine() { <-s.engineGate }

type ddevBatchObserver interface {
	ObserveBatch(context.Context, []adapters.ControlProject) []ddevObservation
}

func (s *Supervisor) observeProjects(projects []adapters.ControlProject) []ddevObservation {
	results := make([]ddevObservation, len(projects))
	if len(projects) == 0 || s.config.DDEV == nil {
		return results
	}
	if batch, ok := s.config.DDEV.(ddevBatchObserver); ok {
		if !s.acquireEngine(s.lifetime) {
			for i := range results {
				results[i] = ddevObservation{Code: "engine-deadline"}
			}
			return results
		}
		defer s.releaseEngine()
		ctx, cancel := context.WithTimeout(s.lifetime, observeTimeout)
		defer cancel()
		return batch.ObserveBatch(ctx, projects)
	}
	for i, project := range projects {
		results[i] = s.observeProject(project.Name, project.Root)
	}
	return results
}

func idleDDEVProject(record Installed) (adapters.ControlProject, bool) {
	if record.DDEV == nil || record.DDEV.Name == "" ||
		(record.source != nil && (record.source.ddev == nil || !record.source.ddev.identified)) {
		return adapters.ControlProject{}, false
	}
	return adapters.ControlProject{Name: record.DDEV.Name, Root: record.Root}, true
}

// admission returns "" for a complete observation of the enrolled identity,
// or the reason it is not one. It says nothing yet about containers.
func admission(o ddevObservation) string {
	switch {
	case o.Code != "" || o.Engine == "" || o.DockerHost == "":
		return ReasonEngineUnverified
	case !o.Registered || !o.Declared || o.Conflict || !o.LocalOnly:
		return ReasonAdmissionIncomplete
	case !o.VersionVerified || !o.HelpersPresent:
		return ReasonPrerequisiteMissing
	}
	return ""
}

func webRunning(o ddevObservation) bool {
	for _, item := range o.Containers {
		if item.Service == "web" && !item.OneOff && item.State == "running" {
			return true
		}
	}
	return false
}

func webHealthy(o ddevObservation) bool {
	for _, item := range o.Containers {
		if item.Service == "web" && !item.OneOff && item.State == "running" && item.Health == "healthy" {
			return true
		}
	}
	return false
}

func containerIDs(o ddevObservation) []string {
	ids := []string{}
	for _, item := range o.Containers {
		ids = append(ids, item.ID)
	}
	sort.Strings(ids)
	return ids
}

// bound reports whether the observation still shows exactly the resources
// the run recorded, on the same engine, under the same identity.
func bound(r *run, o ddevObservation) bool {
	return admission(o) == "" && o.Engine == r.engine && slices.Equal(containerIDs(o), r.containers)
}

// manager runs one fixed manager invocation to its end. It is an owned child
// in its own group, pinned to the verified endpoint. A deadline ends the
// invocation itself; it never touches the project's containers. gone reports
// whether the invocation's own process has ended: until it has, the run is
// not over and nothing new may start, whatever the containers look like.
// Helpers the manager deliberately leaves in its group are not waited for.
func (s *Supervisor) manager(e *entry, r *run, arguments []string, label string, deadline time.Time) (ok, timedOut, gone bool) {
	owned, spawned := s.spawnDDEV(e, r, arguments, label, func(owned child) {
		r.oneShots = append(r.oneShots, childReceipt{Phase: label, PID: owned.PID(), Start: startStamp(owned.Start())})
	})
	if !spawned {
		// Nothing was executed.
		return false, false, true
	}
	if s.wait(deadline, owned.Exited()) {
		return owned.Success(), false, true
	}
	gone, _ = s.terminate(owned, time.Now().Add(managerGrace))
	return false, true, gone
}

// spawnDDEV executes one fixed invocation. Immediately before every one of
// them the enrolled executable is proven again: resolution, content and the
// version in its build record. A replaced binary is never executed, and a
// nested runtime root whose accepted placement is no longer proven is never
// acted in. The spawn is announced durably first and recorded afterwards.
func (s *Supervisor) spawnDDEV(e *entry, r *run, arguments []string, label string, register func(child)) (child, bool) {
	if !s.placementCurrent(r.record) {
		return nil, false
	}
	s.hashMu.Lock()
	proven := r.record.managerIdentity(s.hasher)
	s.hashMu.Unlock()
	if !proven || !s.announce(e, r, label) {
		return nil, false
	}
	// The environment is fixed. The endpoint override wins over any context,
	// so the manager cannot select another or a remote engine; nothing
	// ambient is inherited.
	owned, err := s.config.Processes.Spawn(launch{
		Path: r.record.DDEV.Executable, Args: arguments, Dir: r.record.Root,
		Env: s.environment(map[string]string{
			"PATH": r.record.DDEV.Path, "DOCKER_HOST": r.dockerHost,
			"DDEV_NONINTERACTIVE": "true", "DDEV_NO_INSTRUMENTATION": "true", "NO_COLOR": "1",
		}),
	})
	if err != nil {
		// A refused spawn created no process: the announcement is withdrawn.
		s.recorded(e, r, func() {})
		return nil, false
	}
	s.recorded(e, r, func() { register(owned) })
	return owned, true
}

// startDDEV admits, starts the environment, binds its resources and then
// starts the record's application phase, Vite or prepared Ghost.
func (s *Supervisor) startDDEV(e *entry, record Installed, runID string) {
	deadline := time.Now().Add(record.startDeadline())
	refuse := func(state, reason, block string) {
		s.release(e, state, reason)
		if block != "" {
			s.change(e, func() { e.block = block })
		}
	}
	if record.source == nil {
		if ok, reason := s.snapshotMatches(record, true); !ok {
			refuse(StateStopped, "", reason)
			return
		}
	} else if !s.endpointsLocal(record) {
		// A declared address that does not resolve to this computer only is
		// never started for.
		refuse(StateFailed, ReasonAdmissionIncomplete, "")
		return
	}
	// A start needs a complete fresh observation of this exact project and
	// the absence of every container that matches its name or directory.
	before := s.observeDDEV(record)
	switch verdict := admission(before); {
	case verdict != "":
		refuse(StateFailed, verdict, "")
		return
	case webRunning(before):
		refuse(StateExternal, ReasonStartedOutside, "")
		return
	case len(before.Containers) > 0:
		refuse(StateFailed, ReasonAdmissionIncomplete, "")
		return
	case !s.setupCurrent(record, before):
		// Immediately before the spawn the declaration and its DDEV source
		// must still be the accepted ones, with hooks still absent for a
		// normal form.
		refuse(StateStopped, ReasonStaleRequest, "")
		return
	}
	r := &run{id: runID, record: record, started: s.config.Now(), children: map[string]child{}, engine: before.Engine, dockerHost: before.DockerHost}
	s.change(e, func() { e.setPhase(PhaseEnvironment, StateStarting, ReadinessChecking, "") })
	ok, timedOut, gone := s.manager(e, r, ddevArguments(record, "start"), "start", deadline)
	after := s.observeDDEV(record)
	if !ok {
		reason := ReasonStartFailed
		if timedOut {
			reason = ReasonStartTimeout
		}
		if !gone {
			// The invocation could not be ended or verified and may still
			// act. Its record stays; nothing new starts over it.
			s.abandon(e, r, reason)
			return
		}
		if admission(after) == "" && after.Engine == r.engine && len(after.Containers) == 0 {
			// Nothing was left behind: an ordinary failure.
			s.change(e, func() { e.setPhase(PhaseEnvironment, StateFailed, ReadinessFailed, reason) })
			s.release(e, StateFailed, reason)
			return
		}
		// A failed start grants no authority over what exists now. It is
		// left for the operator; nothing is cleaned up broadly.
		s.abandon(e, r, ReasonOwnershipUnknown)
		return
	}
	if admission(after) != "" || after.Engine != r.engine || len(after.Containers) == 0 {
		s.abandon(e, r, ReasonOwnershipUnknown)
		return
	}
	// The complete resulting set and the engine identity are the binding a
	// later stop is checked against.
	r.containers, r.environment = containerIDs(after), true
	s.change(e, func() { e.run = r })
	s.saveRun(e, r, stageOwned, "")
	app, verb, appDeadline := record.appPhase()
	envReady := webHealthy(after)
	if envReady && (record.hasPhaseEndpoints(PhaseEnvironment) || app != PhaseApp) {
		envReady = s.awaitReady(record, PhaseEnvironment, deadline)
	}
	if !envReady {
		s.change(e, func() {
			e.busy, e.state, e.readiness, e.reason = false, StateFailed, ReadinessFailed, ReasonStartFailed
			e.setPhase(PhaseEnvironment, StateRunning, ReadinessFailed, ReasonStartFailed)
		})
		return
	}
	s.change(e, func() { e.setPhase(PhaseEnvironment, StateRunning, ReadinessReady, "") })
	if app == "" {
		s.finishDDEV(e, record)
		return
	}
	// The application starts only after the owned environment is ready. It
	// is a separate owned child with its own readiness; Open waits for it.
	partial := func() {
		s.change(e, func() {
			e.busy, e.state, e.readiness, e.reason = false, StateFailed, ReadinessFailed, ReasonPartial
			e.setPhase(app, StateFailed, ReadinessFailed, ReasonStartFailed)
		})
	}
	s.change(e, func() { e.setPhase(app, StateStarting, ReadinessChecking, "") })
	// The environment must still be the bound one, and the project's
	// reviewed inputs, which include the command the phase runs, unchanged.
	// Drift prevents this phase and keeps the owned environment's Stop.
	current := s.observeDDEV(record)
	matches := bound(r, current)
	if record.source == nil {
		ok, _ := s.snapshotMatches(record, true)
		matches = matches && ok
	} else {
		matches = matches && s.setupCurrent(record, current)
	}
	if !matches {
		partial()
		return
	}
	owned, spawned := s.spawnDDEV(e, r, ddevAppArguments(record, app, verb), app, func(owned child) { r.children[app] = owned })
	if !spawned {
		partial()
		return
	}
	limit := time.Now().Add(appDeadline)
	for {
		select {
		case <-owned.Exited():
			partial()
			return
		default:
		}
		if ready, _ := s.readyAll(record, app); ready {
			break
		}
		if time.Now().After(limit) {
			partial()
			return
		}
		time.Sleep(s.config.Poll)
	}
	s.change(e, func() { e.setPhase(app, StateRunning, ReadinessReady, "") })
	s.finishDDEV(e, record)
}

func (s *Supervisor) awaitReady(record Installed, phase string, deadline time.Time) bool {
	if limit := time.Now().Add(60 * time.Second); limit.Before(deadline) {
		deadline = limit
	}
	ctx, cancel := context.WithDeadline(s.lifetime, deadline)
	defer cancel()
	for ctx.Err() == nil {
		if ready, _ := s.readyAllContext(ctx, record, phase); ready {
			return ctx.Err() == nil
		}
		timer := time.NewTimer(s.config.Poll)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
		}
	}
	return false
}

func (s *Supervisor) finishDDEV(e *entry, record Installed) {
	_, open := s.readyAll(record, "")
	// A declared surface opens its declared address once the environment is
	// ready, which it is here.
	open = open || record.source != nil
	s.change(e, func() {
		e.busy, e.state, e.readiness, e.reason, e.openReady = false, StateRunning, ReadinessReady, "", open
	})
}

// stopDDEV first ends the owned application child, Vite or Ghost, then
// rechecks the binding and invokes the fixed manager stop, then confirms
// that no container remains. An unsettled application child does not
// prevent stopping the independently verified environment; it stays
// unresolved. A normal declared form runs project hooks with its stop, so
// absence of hooks is proven by the first observation and again by the final
// one right before the invocation: a hook added while Vite ended never runs.
// Without that proof nothing is stopped; the run keeps its owned identity
// and says why its Stop waits.
func (s *Supervisor) stopDDEV(e *entry, r *run, previous string) {
	deadline := time.Now().Add(r.record.stopDeadline())
	hold := func(state string) {
		s.change(e, func() {
			e.busy, e.state, e.stopBlocked = false, state, true
			if state == StateFailed {
				e.reason, e.readiness, e.openReady = ReasonPartial, ReadinessFailed, false
			}
		})
	}
	if r.record.requiresHooksAbsent() && !s.observeDDEV(r.record).HooksAbsent {
		hold(previous)
		return
	}
	appSettled := true
	app, _, _ := r.record.appPhase()
	if owned := r.children[app]; app != "" && owned != nil && !r.appStopped {
		s.change(e, func() { e.setPhase(app, StateStopping, ReadinessUnchecked, "") })
		limit := time.Now().Add(managerGrace)
		if limit.After(deadline) {
			limit = deadline
		}
		exited, gone := s.terminate(owned, limit)
		appSettled = exited && gone
		s.change(e, func() {
			if appSettled {
				r.appStopped = true
				e.setPhase(app, StateStopped, ReadinessUnchecked, "")
			} else {
				e.setPhase(app, StateUnknown, ReadinessUnchecked, ReasonOwnershipUnknown)
			}
		})
	}
	// Fresh evidence before the manager acts: hooks still absent for a
	// normal form, and the same engine, the same name and directory, exactly
	// the recorded containers. Hooks that cannot be excluded hold the owned
	// Stop back; a replacement makes ownership unknown. Either way nothing is
	// stopped.
	final := s.observeDDEV(r.record)
	if r.record.requiresHooksAbsent() && !final.HooksAbsent {
		if app != "" && r.children[app] != nil {
			// Stop changed the app phase even though the environment
			// is still owned. Preserve the retryable partial run.
			hold(StateFailed)
		} else {
			hold(previous)
		}
		return
	}
	// A nested runtime root is stopped only while its accepted placement is
	// still proven; declaration drift never redirects the Stop elsewhere.
	if !r.environment || !bound(r, final) || !s.placementCurrent(r.record) {
		s.abandon(e, r, ReasonOwnershipUnknown)
		return
	}
	stopArgs := ddevArguments(r.record, "stop")
	// When .aid.yml explicitly opted into running hooks (skip_hooks: false),
	// revalidate that neither the DDEV hook inputs nor the manifest hook
	// policy drifted since Start. Any drift falls back to --skip-hooks stop so
	// hooks added or modified after Start never execute.
	if r.record.runsHooks() && !r.record.requiresHooksAbsent() {
		if r.record.source == nil || r.record.source.ddev == nil || final.Inputs != r.record.source.ddev.inputs || !s.sourceCurrent(r.record) {
			stopArgs = ddevExternalStop
		}
	}
	s.change(e, func() { e.setPhase(PhaseEnvironment, StateStopping, ReadinessUnchecked, "") })
	_, timedOut, gone := s.manager(e, r, stopArgs, "stop", deadline)
	// The manager's exit proves nothing; the containers' absence does. And
	// absence is final only once the invocation itself has ended.
	after := s.observeDDEV(r.record)
	if !gone || admission(after) != "" || after.Engine != r.engine || len(after.Containers) > 0 {
		reason := ReasonStopFailed
		if timedOut {
			reason = ReasonStopTimeout
		}
		s.abandon(e, r, reason)
		return
	}
	if !appSettled {
		s.abandon(e, r, ReasonOwnershipUnknown)
		s.change(e, func() { e.setPhase(PhaseEnvironment, StateStopped, ReadinessUnchecked, "") })
		return
	}
	s.release(e, StateStopped, "")
}

// watchDDEV keeps an owned DDEV run honest between transitions.
func (s *Supervisor) watchDDEV(e *entry, r *run, generation int) {
	app, _, _ := r.record.appPhase()
	s.mu.Lock()
	var owned child
	appStopped := r.appStopped
	if app != "" && !appStopped {
		owned = r.children[app]
	}
	s.mu.Unlock()
	appExited := false
	if owned != nil {
		select {
		case <-owned.Exited():
			appExited = true
		default:
		}
	}
	observation := s.observeDDEV(r.record)
	if admission(observation) == "" && !bound(r, observation) && r.environment {
		// The containers or the engine were replaced or removed outside.
		if !s.claim(e, generation) {
			return
		}
		if len(observation.Containers) == 0 && observation.Engine == r.engine && (owned == nil || (appExited && s.groupGone(owned))) {
			s.change(e, func() { e.setPhase(PhaseEnvironment, StateFailed, ReadinessFailed, ReasonExited) })
			s.release(e, StateFailed, ReasonExited)
			return
		}
		s.abandon(e, r, ReasonOwnershipUnknown)
		return
	}
	// Readiness is tied to the run by manager evidence: the bound web
	// container is running and healthy on the verified engine. An endpoint
	// answer without that evidence is not this run's readiness.
	evidence := bound(r, observation) && webHealthy(observation)
	var environmentReady, open bool
	if r.record.source != nil {
		if app == PhaseApp && !r.record.hasPhaseEndpoints(PhaseEnvironment) {
			environmentReady = evidence
			open = evidence
		} else {
			environmentReady = s.declaredReady(r.record, PhaseEnvironment)
			open = environmentReady
		}
	} else {
		environmentReady, open = s.readyAll(r.record, PhaseEnvironment)
	}
	environmentReady, open = environmentReady && evidence, open && evidence
	// Hooks that appear under a normal form, or a configuration that no
	// longer proves their absence, hold the owned Stop back until absence is
	// proven again; nothing else of the run changes.
	hooksAdded := r.record.requiresHooksAbsent() && !observation.HooksAbsent
	appReady := false
	if owned != nil {
		appReady, _ = s.readyAll(r.record, app)
		appReady = appReady && evidence && !appExited
	}
	// The Ghost and generic app forms open only while their secondary app
	// phase is ready. Vite's environment opens on its own.
	if app == PhaseGhost || app == PhaseApp {
		open = open && appReady
	}
	s.apply(e, generation, func() {
		readiness := func(ready bool) string {
			if ready {
				return ReadinessReady
			}
			return ReadinessFailed
		}
		if p := e.phase(PhaseEnvironment); p.State == StateRunning {
			p.Readiness = readiness(environmentReady)
		}
		if owned != nil {
			if appExited && e.phase(app).State != StateUnknown {
				// The host child's exit does not prove that its container
				// process ended; only the phase is reported as failed.
				r.appExited = true
				e.setPhase(app, StateFailed, ReadinessFailed, ReasonExited)
				if e.state == StateRunning {
					e.state, e.reason = StateFailed, ReasonPartial
				}
			} else if p := e.phase(app); p.State == StateRunning {
				p.Readiness = readiness(appReady)
			}
		}
		if e.state == StateRunning {
			e.readiness = readiness(environmentReady && (owned == nil || appReady))
		}
		e.openReady, e.stopBlocked = open, hooksAdded
	})
}

// declaredReady checks the declared health addresses of one phase. A phase
// without any is not ready.
func (s *Supervisor) declaredReady(record Installed, phase string) bool {
	ready, _ := s.readyAll(record, phase)
	return ready
}

// setupCurrent says whether a declared record is still exactly the accepted
// one: the declaration read afresh, the DDEV source files of the observation
// and, for a normal form, hooks still absent. An enrolled record has its own
// snapshot instead.
func (s *Supervisor) setupCurrent(record Installed, observation ddevObservation) bool {
	if record.source == nil {
		return true
	}
	if record.source.ddev == nil || observation.Inputs != record.source.ddev.inputs || (record.requiresHooksAbsent() && !observation.HooksAbsent) {
		return false
	}
	return s.sourceCurrent(record)
}

// stopTarget is the verified identity of a DDEV project this supervisor did
// not start: the declared row, root and name, the manager executable, the
// verified engine and the complete set of matching containers. Its proof is
// bound to the shown revision; any change of it makes a shown Stop stale.
type stopTarget struct {
	proof              string
	engine, dockerHost string
	containers         []string
}

func (t *stopTarget) proofOf() string {
	if t == nil {
		return ""
	}
	return t.proof
}

// externalTarget derives the Stop target from a complete observation. It
// needs no supported startup syntax, Vite setup or readiness, only a
// declared, identified project with its running web container. Every
// matching auxiliary and one-off container is part of the target.
func externalTarget(record Installed, o ddevObservation) *stopTarget {
	if record.source == nil || record.source.ddev == nil || !record.source.ddev.identified || record.DDEV == nil || record.Resolved == "" ||
		admission(o) != "" || !webRunning(o) || len(o.Containers) == 0 {
		return nil
	}
	items := []string{}
	for _, item := range o.Containers {
		items = append(items, fmt.Sprintf("%s\x00%s\x00%t", item.ID, item.Service, item.OneOff))
	}
	sort.Strings(items)
	digest := sha256.New()
	fmt.Fprintf(digest, "%s\x00%s\x00%s\x00%s\x00%s\x00%s\x00%s\x00%s\x00%s", record.Root, record.RecordKey, record.SurfaceID, record.DDEV.Name, record.DDEV.Executable,
		record.Resolved, record.ExecutableSum, o.Engine, o.DockerHost)
	if proof := recordNestedProof(record); proof != "" {
		fmt.Fprintf(digest, "\x00nested\x00%s", proof)
	}
	for _, item := range items {
		fmt.Fprintf(digest, "\x00%s", item)
	}
	return &stopTarget{proof: hex.EncodeToString(digest.Sum(nil)), engine: o.Engine, dockerHost: o.DockerHost, containers: containerIDs(o)}
}

// idleDDEVState classifies a complete or incomplete observation of a project
// nothing owns.
func idleDDEVState(o ddevObservation) (state, reason string) {
	switch verdict := admission(o); {
	case verdict == "" && len(o.Containers) == 0:
		return StateStopped, ""
	case verdict == "" && webRunning(o):
		return StateExternal, ReasonStartedOutside
	case verdict == "":
		return StateUnknown, ReasonAdmissionIncomplete
	}
	return StateUnknown, admission(o)
}

// observeIdleDDEV looks at a DDEV entry that nothing owns. It never takes
// authority over what it sees: a verified external project only gets a Stop
// target that an explicit Stop must prove again.
func (s *Supervisor) observeIdleDDEV(e *entry, generation int, record Installed, observation ddevObservation) {
	declared := record.source != nil
	block, verdict := "", ""
	if !declared {
		_, block = s.snapshotMatches(record, false)
	}
	state, reason, readiness, open := StateStopped, "", ReadinessUnchecked, false
	var target *stopTarget
	switch {
	case s.config.DDEV == nil:
		state, reason = StateUnknown, ReasonEngineUnverified
	case record.DDEV == nil || record.DDEV.Name == "" || (declared && (record.source.ddev == nil || !record.source.ddev.identified)):
		// Without an established identity nothing is observed and nothing
		// is claimed: the declaration's reason is shown.
		state = StateUnknown
	default:
		switch found := admission(observation); {
		case found == ReasonPrerequisiteMissing && len(observation.Containers) == 0:
			if block == "" {
				block = found
			}
		default:
			state, reason = idleDDEVState(observation)
		}
		if state == StateExternal {
			if target = externalTarget(record, observation); target != nil {
				// A verified project shows the ordinary running state.
				reason = ""
			}
			var ready, opened bool
			if declared {
				app, _, _ := record.appPhase()
				if app == PhaseApp && !record.hasPhaseEndpoints(PhaseEnvironment) {
					// Environment readiness is established by the healthy web
					// container; HTTP readiness belongs to the app phase.
					ready = webHealthy(observation) && s.declaredReady(record, PhaseApp)
				} else {
					// A declaration without supported checks proves no readiness.
					ready = s.declaredReady(record, PhaseEnvironment)
					// The Ghost and generic app forms are ready and open only
					// while both the environment and app checks answer. Vite's
					// environment stays ready on its own.
					if app == PhaseGhost || app == PhaseApp {
						ready = ready && s.declaredReady(record, app)
					}
				}
				opened = ready
			} else {
				ready, opened = s.readyAll(record, "")
			}
			readiness, open = ReadinessFailed, opened
			if ready {
				readiness = ReadinessReady
			}
		}
	}
	if declared {
		block, verdict = "", block
	}
	s.apply(e, generation, func() {
		if !declared {
			e.block = block
		}
		e.verdict, e.target = verdict, target
		// A failure stays visible until the next start; only a positive
		// finding replaces it.
		if e.state == StateFailed && state == StateStopped {
			return
		}
		e.state, e.reason, e.readiness, e.openReady = state, reason, readiness, open
	})
}

// stopExternalDDEV runs one accepted explicit Stop of a project this
// supervisor did not start. The target is proven afresh against the shown
// one before the intent is stored, and again immediately before the fixed
// --skip-hooks stop. Stopped needs the invocation gone and every matching
// container absent on the same engine; anything else stays unresolved.
// Nothing is signalled but the manager invocation itself, and no terminal's
// host process is touched.
func (s *Supervisor) stopExternalDDEV(e *entry, record Installed, target *stopTarget, operation string) {
	deadline := time.Now().Add(record.stopDeadline())
	// refuse settles an operation that executed nothing. The reservation and
	// any stored intent are released; the state is what was just observed.
	refuse := func(reason string) {
		state, _ := idleDDEVState(s.observeDDEV(record))
		s.release(e, state, reason)
	}
	s.refreshSource(true)
	s.mu.Lock()
	current, declared := s.current[record.ID]
	s.mu.Unlock()
	// A declaration that now names another project, root or manager
	// refuses the action. One that is gone does not retarget or cancel the
	// accepted operation: the exact target below must still hold.
	if (declared && !sameStopIdentity(record, current)) || !s.placementCurrent(record) {
		refuse(ReasonStaleRequest)
		return
	}
	if fresh := externalTarget(record, s.observeDDEV(record)); fresh.proofOf() != target.proof {
		refuse(ReasonStaleRequest)
		return
	}
	r := &run{id: operation, purpose: purposeExternalStop, record: record, started: s.config.Now(), children: map[string]child{},
		engine: target.engine, dockerHost: target.dockerHost, containers: target.containers, environment: true}
	if !s.saveRun(e, r, stageAccepted, "") {
		refuse(ReasonPersistFailed)
		return
	}
	// Immediately before the manager acts. DDEV offers no atomic compare of
	// the container set with its stop; a change after this read is reported
	// by the result below, never hidden.
	if fresh := externalTarget(record, s.observeDDEV(record)); fresh.proofOf() != target.proof {
		refuse(ReasonStaleRequest)
		return
	}
	s.change(e, func() { e.setPhase(PhaseEnvironment, StateStopping, ReadinessUnchecked, "") })
	owned, spawned := s.spawnDDEV(e, r, ddevExternalStop, "stop", func(owned child) {
		r.oneShots = append(r.oneShots, childReceipt{Phase: "stop", PID: owned.PID(), Start: startStamp(owned.Start())})
	})
	if !spawned {
		// No process was created: a replaced manager or no durable record.
		refuse(ReasonPrerequisiteMissing)
		return
	}
	gone, timedOut := true, false
	if !s.wait(deadline, owned.Exited()) {
		timedOut = true
		gone, _ = s.terminate(owned, time.Now().Add(managerGrace))
	}
	after := s.observeDDEV(record)
	if gone && admission(after) == "" && after.Engine == r.engine && len(after.Containers) == 0 {
		s.release(e, StateStopped, "")
		return
	}
	reason := ReasonStopFailed
	if timedOut {
		reason = ReasonStopTimeout
	}
	s.abandon(e, r, reason)
}
