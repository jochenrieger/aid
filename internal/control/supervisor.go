//go:build unix

package control

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jochenrieger/aid/internal/platform"
	"github.com/jochenrieger/aid/internal/work"
)

// Config carries the supervisor's dependencies. Tests inject synthetic ones;
// SystemConfig supplies the real ones.
type Config struct {
	StateDir string
	// Peers verifies socket peers and owned process identities. Without it
	// the supervisor does not serve.
	Peers     platform.PeerInspector
	Processes processes
	Prober    prober
	// DDEV is nil where the manager cannot be observed; its enrollments are
	// then listed but cannot be started.
	DDEV ddevObserver
	// Source resolves the command servers that current project declarations
	// describe. Nil leaves only the enrolled servers.
	Source    sourceResolver
	extension *aidManifestProvider
	// Sessions creates the anchored sessions declared commands run in. Nil
	// means that no declared command can be started.
	Sessions sessions
	// Resolver proves that a declared DDEV address resolves to loopback only.
	// Nil means that no declared DDEV surface can be started.
	Resolver loopbackResolver
	// ExternalCommands verifies and stops a declared command server that
	// this supervisor did not start, on an explicit Stop only. Nil means that
	// no such server can be stopped; there is no plain-PID fallback.
	ExternalCommands *externalCommands
	// Home and User are the only ambient values children inherit.
	Home, User, TempDir string
	// Path and Lang are the supervisor's captured executable search path and
	// locale, given to declared commands. Nothing else of its environment is.
	Path, Lang string
	Now        func() time.Time
	// Tick is the pace of the background loop; Poll the pace of waits inside
	// a transition.
	Tick, Poll time.Duration
	// Grace is how long a leaderless group may take to empty.
	Grace time.Duration
	Log   func(string)
}

// Supervisor owns the runs of one epoch. It is the single owner behind every
// tab, dashboard restart and duplicate request.
type Supervisor struct {
	config    Config
	directory string
	epoch     string

	mu      sync.Mutex
	entries map[string]*entry
	// revisions holds the last revision of every ID this epoch has shown, so
	// that an entry that leaves and returns never repeats a binding.
	revisions map[string]uint64
	// digests are the declaration digests of the last resolved source, and
	// current its records.
	digests map[string]string
	current map[string]Installed
	// problems are the project manifests that offer no controls, by ID. They
	// are shown only: no entry, action or run ever refers to one.
	problems map[string]shownProblem
	// unreadable names receipts whose run and root cannot be established.
	// While one exists, no declared command starts anywhere.
	unreadable    map[string]bool
	sourceFailure string
	closing       bool
	done          chan struct{}
	finished      sync.Once
	lifetime      context.Context
	cancel        context.CancelFunc
	stateVersion  uint64
	wireView      cachedView

	// sourceMu serialises source resolution; sourceAt is when it last ran.
	sourceMu          sync.Mutex
	sourceAt          time.Time
	lastSourceContext string

	hashMu sync.Mutex
	hasher *fileHasher
	// One admission observation at a time: the engine transport serves one
	// caller.
	engineGate chan struct{}

	lock     *os.File
	listener *listener
	work     sync.WaitGroup
}

// shownProblem is one unusable project manifest and when this note was first seen.
type shownProblem struct {
	record Installed
	since  time.Time
}

// entry is the ephemeral operation state of one enrollment. It is separate
// from the dashboard's observation snapshot.
type entry struct {
	record Installed
	// origin says where the record comes from: the enrollment store, a
	// project declaration, or only the receipt of an unresolved run.
	origin int
	// retired marks an enrolled command record that declarations replaced.
	// It only holds its unresolved run and leaves once that is settled.
	retired bool
	// held is the root an unresolved receipt recorded.
	held string
	// cancel is set while a declared command starts. Stop closes it.
	cancel chan struct{}

	state     string
	readiness string
	reason    string
	block     string // why a start is refused although nothing runs
	revision  uint64
	runID     string
	changedAt time.Time
	phases    []Phase
	openReady bool
	removed   bool // the enrollment was withdrawn; the entry leaves when idle

	// verdict is why a declared DDEV surface cannot start now although
	// nothing of it runs: a prerequisite the last observation missed.
	verdict string
	// target is the verified Stop target of a DDEV project that this
	// supervisor did not start. It is evidence for an explicit Stop only:
	// observing it creates no run and no receipt.
	target *stopTarget
	// leaf is the private proof of a declared command server that this
	// supervisor did not start: one verified leaf process. Like target it is
	// evidence for an explicit Stop only, and only while it is fresh.
	leaf *externalCommandProof
	// stopBlocked holds an owned Stop back while hooks appeared that the
	// accepted normal form would run.
	stopBlocked bool

	busy       bool // a transition runs
	generation int  // advances with every transition
	observing  bool // a background observation runs
	run        *run // owned authority of this epoch, nil otherwise
	unresolved bool // an open receipt blocks every start
	observed   time.Time
}

// run is the live authority over what this supervisor started. It exists
// only in memory: a restart never rebuilds it.
type run struct {
	id string
	// purpose is purposeStart for a run this supervisor started, or
	// purposeExternalStop for one explicit Stop of a project it did not.
	purpose    string
	record     Installed
	started    time.Time
	children   map[string]child // long-lived owned children by phase
	session    session          // the anchored session of a declared command
	oneShots   []childReceipt   // manager invocations, for the record only
	engine     string
	dockerHost string
	containers []string
	// environment is true while the manager's project resources are bound
	// to this run.
	environment bool
	// pending names an announced spawn whose process is not recorded yet.
	pending string
	// checked is when the manager binding and the endpoints were last read.
	checked    time.Time
	appStopped bool
	appExited  bool
}

func (c *Config) defaults() {
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Tick <= 0 {
		c.Tick = 2 * time.Second
	}
	if c.Poll <= 0 {
		c.Poll = 250 * time.Millisecond
	}
	if c.Grace <= 0 {
		c.Grace = 5 * time.Second
	}
	if c.Log == nil {
		c.Log = func(string) {}
	}
	if c.Path == "" {
		c.Path = defaultPath
	}
	if c.Lang == "" {
		c.Lang = defaultLang
	}
}

const (
	defaultPath = "/usr/bin:/bin:/usr/sbin:/sbin"
	defaultLang = "en_US.UTF-8"
)

const (
	originEnrolled = iota
	originSource
	originOrphan
)

// NewSupervisor takes the singleton lock, starts a new epoch and loads the
// enrollments, the declared servers and the receipts. Every receipt found
// marks its run unresolved: nothing is adopted, restarted or stopped.
func NewSupervisor(c Config) (*Supervisor, error) {
	c.defaults()
	if c.Peers == nil || c.Processes == nil || c.Prober == nil {
		return nil, errors.New("control-supervisor-unsupported: process identities cannot be verified on this build")
	}
	directory, err := ensureDirectories(c.StateDir)
	if err != nil {
		return nil, err
	}
	// The lock comes first: only its holder may touch the socket or receipts.
	lock, err := openPrivate(filepath.Join(directory, lockName), os.O_CREATE|os.O_RDWR)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, errors.New("control-supervisor-already-running")
		}
		return nil, err
	}
	s := &Supervisor{config: c, directory: directory, epoch: randomID("e-"), entries: map[string]*entry{}, revisions: map[string]uint64{}, unreadable: map[string]bool{}, current: map[string]Installed{},
		done: make(chan struct{}), engineGate: make(chan struct{}, 1), hasher: newFileHasher(), lock: lock}
	s.lifetime, s.cancel = context.WithCancel(context.Background())
	s.refreshSource(true)
	s.loadOrphans()
	return s, nil
}

func basePhases(record Installed) []Phase {
	phase := func(id, label string) Phase {
		return Phase{ID: id, Label: label, State: StateStopped, Readiness: ReadinessUnchecked}
	}
	if record.Manager == ManagerDDEV {
		phases := []Phase{phase(PhaseEnvironment, "DDEV environment")}
		// A record made from a receipt alone has no recipe.
		switch app, _, _ := record.appPhase(); app {
		case PhaseVite:
			phases = append(phases, phase(PhaseVite, "Vite dev server"))
		case PhaseGhost:
			phases = append(phases, phase(PhaseGhost, "Ghost server"))
		case PhaseApp:
			phases = append(phases, phase(PhaseApp, "App server"))
		}
		return phases
	}
	if record.source != nil {
		return []Phase{phase(PhaseCommand, sourcePhaseLabel)}
	}
	return []Phase{phase(PhaseCommand, "Dev server")}
}

func (e *entry) idle() bool { return !e.busy && e.run == nil && !e.unresolved }

// newEntryLocked adds the entry of a record. A receipt found for it marks
// its run unresolved: a run of an earlier epoch, or an unreadable record.
// Either way nothing is known and nothing may be assumed.
func (s *Supervisor) newEntryLocked(record Installed, origin int) *entry {
	e := &entry{record: record, origin: origin, state: StateStopped, readiness: ReadinessUnchecked, phases: basePhases(record), changedAt: s.config.Now(), revision: s.revisions[record.ID] + 1}
	switch stored, err := readReceipt(s.directory, record.ID); {
	case errors.Is(err, errMissing):
	case err != nil:
		// Removing an unreadable tracked receipt does not prove absence.
		// This entry stays unresolved until readable evidence is restored
		// and reconciled.
		e.unresolved, e.state, e.reason = true, StateUnknown, ReasonOwnershipUnknown
		if origin != originEnrolled {
			// Only an enrolled record fixes the root of a run by itself.
			s.unreadable[record.ID] = true
		}
	default:
		e.unresolved, e.state, e.reason, e.held = true, StateUnknown, ReasonOwnershipUnknown, stored.Root
	}
	s.entries[record.ID] = e
	s.stateVersion++
	return e
}

func (s *Supervisor) dropLocked(id string) {
	if e := s.entries[id]; e != nil {
		s.revisions[id] = e.revision
		delete(s.entries, id)
		s.stateVersion++
	}
}

// loadOrphans runs once, when the epoch begins. A receipt that no current
// record explains still marks a run that may live: its root stays reserved
// under the identity the receipt recorded, whatever the declarations say
// now. A receipt that cannot be read reserves every root.
func (s *Supervisor) loadOrphans() {
	names, err := listPrivate(filepath.Join(s.directory, receiptsName), ".json", 4*MaxEnrollments)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.config.Log("run receipts unreadable: declared commands stay stopped")
		s.unreadable[""] = true
		s.stateVersion++
		return
	}
	for _, name := range names {
		id := strings.TrimSuffix(name, ".json")
		if s.entries[id] != nil {
			continue
		}
		stored, err := readReceipt(s.directory, id)
		if err != nil || !enrollmentID.MatchString(id) || !cleanAbsolute(stored.Root) || !plainText(stored.RecordKey, 200) || !plainText(stored.SurfaceID, 100) ||
			(stored.Manager != ManagerCommand && stored.Manager != ManagerDDEV) {
			s.config.Log("a run receipt cannot be attributed: declared commands stay stopped until it is removed")
			s.unreadable[id] = true
			s.stateVersion++
			continue
		}
		record := Installed{ID: id, Enrollment: Enrollment{Schema: EnrollmentSchema, RecordKey: stored.RecordKey, SurfaceID: stored.SurfaceID, Label: stored.SurfaceID,
			Manager: stored.Manager, Root: stored.Root, Cwd: stored.Root}}
		if stored.Manager == ManagerDDEV && ddevName.MatchString(stored.Name) {
			// The recorded name lets reconciliation observe the project; it
			// grants nothing else.
			record.DDEV = &DDEVRecipe{Name: stored.Name}
		}
		e := s.newEntryLocked(record, originOrphan)
		e.removed = true
	}
}

// reload reconciles the entries with the stored enrollments. A record that
// is running or in transition keeps the recipe it started with.
func (s *Supervisor) reload(hasDeclarationSource bool) {
	records, skipped, err := loadEnrollments(s.directory)
	if err != nil {
		s.config.Log("enrollments unreadable: " + err.Error())
		return
	}
	if skipped > 0 {
		s.config.Log("some enrollment records are unusable and were skipped")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := map[string]bool{}
	for _, record := range records {
		seen[record.ID] = true
		e := s.entries[record.ID]
		// With a declaration source, an enrolled command record starts
		// nothing any more. It is kept only while it holds an open receipt.
		retired := hasDeclarationSource && record.Manager == ManagerCommand
		if !hasDeclarationSource && e != nil && e.origin == originSource && e.idle() {
			s.dropLocked(record.ID)
			e = nil
		}
		if e == nil {
			if _, err := readPrivate(receiptPath(s.directory, record.ID)); retired && errors.Is(err, errMissing) {
				continue
			}
			s.newEntryLocked(record, originEnrolled).retired = retired
			continue
		}
		if e.origin != originEnrolled {
			continue
		}
		if e.retired != retired {
			e.retired = retired
			s.reviseLocked(e)
		}
		if e.removed {
			s.stateVersion++
		}
		e.removed = false
		if e.record.Snapshot != record.Snapshot && !e.busy && e.run == nil {
			e.record, e.phases, e.block, e.observed = record, basePhases(record), "", time.Time{}
			e.generation++
			if !e.unresolved {
				e.state, e.reason, e.readiness = StateStopped, "", ReadinessUnchecked
			}
			s.reviseLocked(e)
		}
	}
	for id, e := range s.entries {
		switch {
		case e.origin == originOrphan:
			// A reconciled orphan has nothing left to say.
			if e.idle() {
				s.dropLocked(id)
			}
		case e.origin != originEnrolled, seen[id] && !(e.retired && e.idle()):
		case !e.idle():
			e.removed = true
			s.stateVersion++
		default:
			s.dropLocked(id)
		}
	}
}

// refreshSource resolves the declarations and reconciles the entries with
// them. Background work and views share one interval; actions always ask afresh. A
// record that runs, is in transition or is unresolved keeps the declaration
// it was accepted with, so Stop never changes its target.
func (s *Supervisor) refreshSource(force bool) {
	s.refreshSourceContext(s.lifetime, force)
}

func (s *Supervisor) refreshSourceContext(ctx context.Context, force bool) {
	s.sourceMu.Lock()
	defer s.sourceMu.Unlock()
	s.refreshSourceLocked(ctx, force, "")
}

// refreshSourceLocked reports whether it refreshed. SourceMu must be held.
// A bound view repeats its source proof only after a real refresh.
func (s *Supervisor) refreshSourceLocked(ctx context.Context, force bool, proof string) bool {
	if s.lifetime.Err() != nil || ctx.Err() != nil {
		return false
	}
	proved := true
	if source, ok := s.config.Source.(interface{ SourceContext() (string, bool) }); ok && proof == "" {
		proof, proved = source.SourceContext()
	}
	if proved && proof == s.lastSourceContext && !force && !s.sourceAt.IsZero() && s.config.Now().Sub(s.sourceAt) < sourceRefresh {
		return false
	}
	_, dynamic := s.config.Source.(*WorkspaceSource)
	changedContext := dynamic && proof != s.lastSourceContext
	started := s.config.Now()
	sourceFree := s.config.Source == nil || (dynamic && proved && proof == work.NoneContext())
	s.reload(!sourceFree)
	if s.config.Source == nil {
		s.lastSourceContext = proof
		s.sourceAt = started
		return true
	}
	var records []Installed
	var err error
	if !proved {
		err = errors.New("source-catalogue-unproved")
	} else if source, ok := s.config.Source.(*WorkspaceSource); ok {
		records, err = source.resolve(ctx, proof)
	} else if source, ok := s.config.Source.(interface {
		ResolveContext(context.Context) ([]Installed, error)
	}); ok {
		records, err = source.ResolveContext(ctx)
	} else {
		records, err = s.config.Source.Resolve()
	}
	if ctx.Err() != nil || s.lifetime.Err() != nil {
		return false
	}
	s.sourceAt = started
	s.mu.Lock()
	s.lastSourceContext = proof
	if changedContext {
		// Invalidate actions shown under the old workspace, including when both
		// catalogues contain the same project. Keep owned runs and their receipts.
		for id, e := range s.entries {
			if e.origin == originSource && e.idle() {
				s.dropLocked(id)
			} else {
				s.reviseLocked(e)
			}
		}
	}
	defer s.mu.Unlock()
	for id := range s.unreadable {
		if id == "" || s.entries[id] != nil {
			// An unresolved tracked receipt keeps its reservation until
			// reconciliation supplies positive evidence.
			continue
		}
		if _, err := readPrivate(receiptPath(s.directory, id)); errors.Is(err, errMissing) {
			delete(s.unreadable, id)
			s.stateVersion++
		}
	}
	if err != nil {
		if s.sourceFailure != err.Error() {
			s.sourceFailure = err.Error()
			s.config.Log("declarations unavailable: " + s.sourceFailure)
		}
		// Nothing is current: no start, and every owned Stop stays.
		s.digests, s.current, s.problems = nil, map[string]Installed{}, nil
		for _, e := range s.entries {
			if e.origin == originSource && e.block != ReasonSourceUnavailable {
				e.generation++
				e.block = ReasonSourceUnavailable
				s.reviseLocked(e)
			}
		}
		return true
	}
	s.sourceFailure = ""
	s.stateVersion++
	digests, current, problems := map[string]string{}, map[string]Installed{}, map[string]shownProblem{}
	for _, record := range records {
		if record.problem != "" {
			seen, held := s.problems[record.ID]
			if !held || seen.record.problem != record.problem {
				seen.since = started
			}
			problems[record.ID] = shownProblem{record: record, since: seen.since}
			continue
		}
		digests[record.ID], current[record.ID] = record.Snapshot, record
		e := s.entries[record.ID]
		switch {
		case e == nil:
			s.newEntryLocked(record, originSource)
		case e.origin != originSource:
			// An enrolled server or an unresolved run holds this ID until it
			// is settled.
			if (e.origin == originEnrolled && !e.retired) || !e.idle() {
				continue
			}
			s.dropLocked(record.ID)
			s.newEntryLocked(record, originSource)
		default:
			changed := e.removed || e.block == ReasonSourceUnavailable
			e.removed, e.block = false, ""
			if e.record.Snapshot != record.Snapshot && e.idle() {
				e.record, e.phases, e.observed = record, basePhases(record), time.Time{}
				e.generation++
				e.state, e.reason, e.readiness, e.openReady, e.verdict, e.target, e.leaf = StateStopped, "", ReadinessUnchecked, false, "", nil, nil
				changed = true
			}
			if changed {
				s.reviseLocked(e)
			}
		}
	}
	s.digests, s.current, s.problems = digests, current, problems
	for id, e := range s.entries {
		if _, declared := digests[id]; e.origin != originSource || declared {
			continue
		}
		if !e.idle() {
			if !e.removed {
				e.removed = true
				s.reviseLocked(e)
			}
			continue
		}
		s.dropLocked(id)
	}
	return true
}

const sourceRefresh = 30 * time.Second

// change applies a mutation to an entry under the lock and advances its
// revision, so that every earlier action binding becomes stale.
func (s *Supervisor) change(e *entry, mutate func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	before := e.state
	mutate()
	s.reviseLocked(e)
	if e.state != before {
		e.changedAt = s.config.Now()
	}
}

func (e *entry) phase(id string) *Phase {
	for i := range e.phases {
		if e.phases[i].ID == id {
			return &e.phases[i]
		}
	}
	return &Phase{}
}

func (e *entry) setPhase(id, state, readiness, reason string) {
	p := e.phase(id)
	p.State, p.Readiness, p.Reason, p.Message = state, readiness, reason, messages[reason]
}

// Act validates and accepts one action. The intent is stored durably before
// the answer and before anything is spawned; the transition then runs on its
// own. A stale, repeated or concurrent request never starts a second process.
func (s *Supervisor) Act(ctx context.Context, action Action) (Envelope, error) {
	return s.actForContext(ctx, action, false, "")
}

// act applies one action. ownedOnly restricts Stop to genuine owned runs:
// the runtime's drain never reaches a project this supervisor did not start.
func (s *Supervisor) act(action Action, ownedOnly bool) (Envelope, error) {
	return s.actForContext(context.Background(), action, ownedOnly, "")
}
func (s *Supervisor) actForContext(ctx context.Context, action Action, ownedOnly bool, expected string) (Envelope, error) {
	if err := ValidateAction(action); err != nil {
		return s.View(context.Background()), err
	}
	_, dynamic := s.config.Source.(*WorkspaceSource)
	if ctx.Err() == nil && action.Action == ActionStart {
		s.refreshSourceContext(ctx, true)
	}
	proved := ctx.Err() == nil && (expected == "" || s.matchesContext(expected))
	s.mu.Lock()
	// A Stop may cancel an in-flight Start. Check the context of the
	// displayed entries without waiting for another declaration refresh.
	if dynamic && expected != "" && s.lastSourceContext != expected {
		proved = false
	}
	defer s.mu.Unlock()
	if (s.closing && expected != "") || !proved || ctx.Err() != nil {
		return unavailable(ReasonSupervisorError, s.stamp()), refusal(CodeUnavailable, ReasonSourceUnavailable)
	}
	e := s.entries[action.ID]
	if e == nil {
		return s.viewLocked(), refusal(CodeNotFound, ReasonUnknownEnrollment)
	}
	// The binding is checked first: epoch, revision and run together.
	if action.Epoch != s.epoch || action.Revision != e.revision || action.RunID != e.runID {
		return s.viewLocked(), refusal(CodeConflict, ReasonStaleRequest)
	}
	if s.closing {
		return s.viewLocked(), refusal(CodeConflict, ReasonNotPermitted)
	}
	if action.Action == ActionStop && e.busy && e.cancel != nil && e.state == StateStarting {
		// Stop during the start cancels that same run. The start's own
		// goroutine sees the closed channel, ends what it created and
		// settles; nothing it finds later can publish a running server.
		close(e.cancel)
		e.cancel, e.state, e.reason = nil, StateStopping, ""
		s.reviseLocked(e)
		e.changedAt = s.config.Now()
		return s.viewLocked(), nil
	}
	if e.busy {
		return s.viewLocked(), refusal(CodeConflict, ReasonBusy)
	}
	switch action.Action {
	case ActionStart:
		// The capacity check and the acceptance below are one step under the
		// lock, before the intent is stored and before anything is spawned.
		if !e.canStart() || s.fullLocked() {
			return s.viewLocked(), refusal(CodeConflict, ReasonNotPermitted)
		}
		if e.record.Manager == ManagerDDEV && s.config.DDEV == nil {
			return s.viewLocked(), refusal(CodeConflict, ReasonEngineUnverified)
		}
		if e.record.source != nil && s.digests[e.record.ID] != e.record.Snapshot {
			return s.viewLocked(), refusal(CodeConflict, ReasonStaleRequest)
		}
		if e.record.sessionCommand() && s.config.Sessions == nil {
			return s.viewLocked(), refusal(CodeConflict, ReasonPrerequisiteMissing)
		}
		// The check and the reservation are one step under the lock, for
		// every manager and origin alike.
		if reason := s.rootBlockedLocked(e); reason != "" {
			return s.viewLocked(), refusal(CodeConflict, reason)
		}
		runID := randomID("r-")
		intent := receiptOf(e.record)
		intent.RunID, intent.Epoch, intent.Revision, intent.Stage, intent.StartedAt = runID, s.epoch, e.revision+1, stageAccepted, s.config.Now().UTC().Format(time.RFC3339)
		// Reserve under the lock but leave filesystem sync outside it.
		// A canceled reservation never becomes a running transition.
		e.busy = true
		e.generation++
		s.stateVersion++
		s.mu.Unlock()
		var writeErr, cleanupErr error
		written := ctx.Err() == nil
		if written {
			writeErr = writeReceiptContext(ctx, s.directory, intent)
		}
		if dynamic && expected != "" && !s.matchesContext(expected) {
			proved = false
		}
		s.mu.Lock()
		if !written || writeErr != nil || !proved || ctx.Err() != nil {
			s.mu.Unlock()
			if written {
				cleanupErr = removePrivate(receiptPath(s.directory, intent.ID))
			}
			s.mu.Lock()
			e.busy = false
			s.stateVersion++
			if cleanupErr != nil {
				e.unresolved, e.state, e.reason, e.held = true, StateUnknown, ReasonOwnershipUnknown, intent.Root
				e.changedAt = s.config.Now()
				s.reviseLocked(e)
			}
			if (writeErr != nil && ctx.Err() == nil) || cleanupErr != nil {
				return s.viewLocked(), refusal(CodeUnavailable, ReasonPersistFailed)
			}
			return unavailable(ReasonSupervisorError, s.stamp()), refusal(CodeUnavailable, ReasonSourceUnavailable)
		}
		e.busy, e.runID, e.state, e.readiness, e.reason, e.openReady = true, runID, StateStarting, ReadinessChecking, "", false
		e.phases = basePhases(e.record)
		s.reviseLocked(e)
		e.changedAt = s.config.Now()
		record := e.record
		var cancel chan struct{}
		if record.sessionCommand() {
			// Cancellation exists from acceptance, before anything is spawned.
			cancel = make(chan struct{})
			e.cancel = cancel
		}
		s.work.Add(1)
		// The manager decides how a run is executed and owned; the origin
		// only where its recipe comes from.
		go func() {
			defer s.work.Done()
			switch {
			case record.Manager == ManagerDDEV:
				s.startDDEV(e, record, runID)
			case record.sessionCommand():
				s.startSource(e, record, runID, cancel)
			default:
				s.startCommand(e, record, runID)
			}
		}()
	case ActionStop:
		if !e.canStop() {
			if ownedOnly {
				return s.viewLocked(), refusal(CodeConflict, ReasonNotPermitted)
			}
			return s.acceptExternalStopLocked(e)
		}
		owned, previous := e.run, e.state
		e.busy, e.state, e.reason = true, StateStopping, ""
		e.generation++
		s.reviseLocked(e)
		e.changedAt = s.config.Now()
		s.work.Add(1)
		go func() {
			defer s.work.Done()
			switch {
			case owned.record.Manager == ManagerDDEV:
				s.stopDDEV(e, owned, previous)
			case owned.session != nil:
				s.endSource(e, owned, StateStopped, "")
			default:
				s.stopCommand(e, owned)
			}
		}()
	}
	return s.viewLocked(), nil
}

// acceptExternalStopLocked accepts one explicit Stop of a DDEV project or a
// command server this supervisor did not start. Closing, capacity, the shown
// binding, proof freshness and every root reservation are checked, the root
// reserved, an operation allocated and the work joined in this one step
// under the lock, before any fresh read. The operation then proves the same
// exact target again and records its intent durably before the manager is
// invoked or a signal is sent.
func (s *Supervisor) acceptExternalStopLocked(e *entry) (Envelope, error) {
	if reason := s.externalStopLocked(e); reason != "" {
		return s.viewLocked(), refusal(CodeConflict, reason)
	}
	operation, record, target, leaf := randomID("x-"), e.record, e.target, e.leaf
	e.busy, e.runID, e.state, e.reason, e.openReady = true, operation, StateStopping, "", false
	e.generation++
	s.reviseLocked(e)
	e.changedAt = s.config.Now()
	s.work.Add(1)
	go func() {
		defer s.work.Done()
		if record.Manager == ManagerDDEV {
			s.stopExternalDDEV(e, record, target, operation)
			return
		}
		s.stopExternalCommand(e, record, leaf, operation)
	}()
	return s.viewLocked(), nil
}

// snapshotMatches recomputes the enrollment's snapshot. fresh rereads every
// input; otherwise unchanged files come from the cache.
func (s *Supervisor) snapshotMatches(record Installed, fresh bool) (bool, string) {
	s.hashMu.Lock()
	defer s.hashMu.Unlock()
	snapshot, resolved, sum, err := record.Enrollment.snapshot(s.hasher, fresh)
	if err != nil {
		if strings.HasPrefix(err.Error(), "prerequisite") || strings.HasPrefix(err.Error(), "executable") {
			return false, ReasonPrerequisiteMissing
		}
		return false, ReasonSetupNeedsReview
	}
	if snapshot != record.Snapshot || resolved != record.Resolved || sum != record.ExecutableSum {
		return false, ReasonSetupNeedsReview
	}
	return true, ""
}

func (s *Supervisor) environment(extra map[string]string) []string {
	values := map[string]string{}
	for name, value := range map[string]string{"HOME": s.config.Home, "USER": s.config.User, "LOGNAME": s.config.User, "TMPDIR": s.config.TempDir} {
		if value != "" {
			values[name] = value
		}
	}
	for name, value := range extra {
		values[name] = value
	}
	out := make([]string, 0, len(values))
	for name, value := range values {
		out = append(out, name+"="+value)
	}
	sort.Strings(out)
	return out
}

// saveRun writes the run's receipt and reports whether it is durable.
func (s *Supervisor) saveRun(e *entry, r *run, stage, reason string) bool {
	record := receiptOf(r.record)
	record.RunID, record.Epoch, record.Stage, record.StartedAt, record.Engine, record.Containers, record.Reason = r.id, s.epoch, stage, r.started.UTC().Format(time.RFC3339), r.engine, r.containers, reason
	if r.purpose == purposeExternalStop {
		record.Purpose = purposeExternalStop
	}
	s.mu.Lock()
	record.Revision, record.Pending = e.revision+1, r.pending
	record.Children = append(record.Children, r.oneShots...)
	if r.session != nil {
		record.Children = append(record.Children, childReceipt{Phase: PhaseCommand, PID: r.session.PID(), Start: startStamp(r.session.Start()), Session: true})
	}
	for phase, owned := range r.children {
		record.Children = append(record.Children, childReceipt{Phase: phase, PID: owned.PID(), Start: startStamp(owned.Start()), Group: true})
	}
	s.mu.Unlock()
	if stage == stageOwned && len(record.Children) == 0 {
		record.Stage = stageIntent
	}
	sort.Slice(record.Children, func(i, j int) bool { return record.Children[i].PID < record.Children[j].PID })
	if writeReceipt(s.directory, record) != nil {
		s.config.Log("run receipt could not be stored for " + r.record.ID)
		return false
	}
	return true
}

// announce stores, before a spawn, that a process is about to exist. Without
// that durable note nothing is spawned: a crash right after the spawn must
// leave a record that an unrecorded child may live.
func (s *Supervisor) announce(e *entry, r *run, label string) bool {
	s.mu.Lock()
	r.pending = label
	s.mu.Unlock()
	if s.saveRun(e, r, stageOwned, "") {
		return true
	}
	s.mu.Lock()
	r.pending = ""
	s.mu.Unlock()
	return false
}

// recorded stores the spawned process and withdraws the announcement. If
// that write fails the announcement stays on disk, which is the safe side.
func (s *Supervisor) recorded(e *entry, r *run, register func()) {
	s.mu.Lock()
	register()
	r.pending = ""
	s.mu.Unlock()
	s.saveRun(e, r, stageOwned, "")
}

// release ends a run that is proven gone: the receipt is removed and the
// entry takes the given state. If the receipt cannot be removed the entry
// stays unresolved.
func (s *Supervisor) release(e *entry, state, reason string) {
	failed := removePrivate(receiptPath(s.directory, e.record.ID)) != nil
	s.change(e, func() {
		e.busy, e.run, e.openReady, e.cancel, e.target, e.leaf, e.stopBlocked = false, nil, false, nil, nil, nil, false
		e.state, e.reason, e.readiness = state, reason, ReadinessUnchecked
		for i := range e.phases {
			if e.phases[i].State != StateFailed {
				e.phases[i].State, e.phases[i].Reason, e.phases[i].Message = StateStopped, "", ""
			}
			e.phases[i].Readiness = ReadinessUnchecked
		}
		if failed {
			e.unresolved, e.state, e.reason = true, StateUnknown, ReasonOwnershipUnknown
		}
		e.observed = time.Time{}
	})
}

// abandon gives up authority over a run whose end cannot be proven. Nothing
// is signalled; the receipt stays and blocks further starts until the
// operator's reconciliation proves absence.
func (s *Supervisor) abandon(e *entry, r *run, reason string) {
	if r != nil {
		s.saveRun(e, r, stageUnresolved, reason)
	}
	s.change(e, func() {
		e.busy, e.run, e.unresolved, e.openReady, e.cancel, e.target, e.leaf, e.stopBlocked = false, nil, true, false, nil, nil, nil, false
		e.state, e.reason, e.readiness = StateUnknown, reason, ReadinessUnchecked
		for i := range e.phases {
			if e.phases[i].State != StateStopped {
				e.phases[i].State, e.phases[i].Reason, e.phases[i].Message = StateUnknown, reason, messages[reason]
			}
		}
	})
}

// wait blocks until the condition holds or the deadline passes.
func (s *Supervisor) wait(deadline time.Time, exited <-chan struct{}) bool {
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case <-exited:
		return true
	case <-timer.C:
		return channelClosed(exited)
	}
}

// groupGone waits within the grace period for an exited leader's group to
// empty. Anything but a positive "gone" is not gone.
func (s *Supervisor) groupGone(owned child) bool {
	deadline := time.Now().Add(s.config.Grace)
	for {
		gone, known := owned.GroupGone()
		if gone && known {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(s.config.Poll)
	}
}

// terminate ends an owned child's group: TERM, then KILL only while the same
// leader is positively verified. It reports whether the leader exited and
// whether its whole group is proven gone. An unverifiable leader is never
// signalled.
func (s *Supervisor) terminate(owned child, deadline time.Time) (exited, gone bool) {
	select {
	case <-owned.Exited():
		return true, s.groupGone(owned)
	default:
	}
	escalate := deadline.Add(-time.Until(deadline) / 3)
	err := owned.Signal(syscall.SIGTERM)
	if err == nil && !s.wait(escalate, owned.Exited()) {
		err = owned.Signal(syscall.SIGKILL)
	}
	if err != nil && !errors.Is(err, errExited) {
		return false, false
	}
	if !s.wait(deadline, owned.Exited()) {
		return false, false
	}
	return true, s.groupGone(owned)
}

// Close ends the supervisor. It refuses while owned runs remain: the
// operator stops them first.
func (s *Supervisor) Close() error {
	s.mu.Lock()
	for _, e := range s.entries {
		if e.busy || e.run != nil {
			s.mu.Unlock()
			return errors.New("control-supervisor-owns-runs: stop them first")
		}
	}
	s.closing = true
	s.stateVersion++
	listening := s.listener
	s.mu.Unlock()
	s.finished.Do(func() {
		s.cancel()
		if listening != nil {
			listening.close()
		}
		s.work.Wait()
		s.sourceMu.Lock()
		if source, ok := s.config.Source.(interface{ Close() }); ok {
			source.Close()
		}
		s.sourceMu.Unlock()
		removePrivate(filepath.Join(s.directory, epochName))
		syscall.Flock(int(s.lock.Fd()), syscall.LOCK_UN)
		s.lock.Close()
		close(s.done)
	})
	return nil
}

// Done is closed when the supervisor has ended.
func (s *Supervisor) Done() <-chan struct{} { return s.done }

// StopAll requests a stop of every genuine owned run that permits one. It
// selects under the lock by ownership, never by what the view offers: a
// project this supervisor did not start is never a drain target.
func (s *Supervisor) StopAll() {
	s.mu.Lock()
	actions := []Action{}
	for _, e := range s.entries {
		if e.canStop() {
			actions = append(actions, Action{ID: e.record.ID, Action: ActionStop, Epoch: s.epoch, Revision: e.revision, RunID: e.runID})
		}
	}
	s.mu.Unlock()
	for _, action := range actions {
		s.act(action, true)
	}
}
