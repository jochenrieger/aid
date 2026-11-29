//go:build !windows

package catalogueworker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	catalogue "github.com/jochenrieger/aid/internal/catalogue"
	"github.com/jochenrieger/aid/internal/pathmatch"
	"github.com/jochenrieger/aid/internal/platform"
	"github.com/jochenrieger/aid/internal/setupstore"
)

type Worker struct {
	cfg             Config
	deps            Dependencies
	dir             platform.CatalogueDirectory
	lock            io.Closer
	wake            chan struct{}
	mu              sync.Mutex
	started, closed bool
	claimed         bool
	cancel          context.CancelFunc
	done            chan struct{}
	release         sync.Once
	startedSeq      atomic.Uint64
	completedSeq    atomic.Uint64
	last            error
	terminal        error
}

// Open acquires producer ownership but starts no goroutine or collection.
// Run must be called explicitly only by bundled-mode integration. Close joins
// Run and any uninterruptible engine/filesystem call before releasing ownership.
func Open(ctx context.Context, cfg Config, deps Dependencies) (*Worker, error) {
	if !cfg.valid() {
		return nil, ErrConfiguration
	}
	if deps.Clock == nil {
		deps.Clock = realClock{}
	}
	if deps.Reader == nil {
		var reason string
		deps.Reader, reason = platform.SystemDirectoryReader()
		if reason != "" || deps.Reader == nil {
			return nil, ErrUnsupported
		}
	}
	if deps.Engine == nil {
		deps.Engine = func(f catalogue.FileSystem, now func() time.Time) (Engine, error) {
			return catalogue.New(catalogue.Options{FileSystem: f, Clock: now})
		}
	}
	root, err := held(ctx, deps.Reader, cfg.WorkspaceRoot, cfg.RootEvidence)
	if err != nil {
		return nil, ErrIdentity
	}
	root.Close()
	dir, err := held(ctx, deps.Reader, cfg.CatalogueDirectory, cfg.CatalogueEvidence)
	if err != nil {
		return nil, ErrIdentity
	}
	lock, o := dir.Lock()
	if o != platform.Found {
		dir.Close()
		return nil, ErrOwnership
	}
	w := &Worker{cfg: cfg, deps: deps, dir: dir, lock: lock, wake: make(chan struct{}, 1), done: make(chan struct{})}
	if err = w.claim(ctx); err != nil {
		w.free()
		return nil, err
	}
	w.claimed = true
	return w, nil
}
func (w *Worker) free() { w.release.Do(func() { w.lock.Close(); w.dir.Close() }) }

// Refresh coalesces arbitrary bursts, including wake notifications, into one
// pending attempt. It never starts another goroutine or releases a busy writer.
func (w *Worker) Refresh() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return ErrClosed
	}
	if w.terminal != nil {
		return w.terminal
	}
	select {
	case w.wake <- struct{}{}:
	default:
	}
	return nil
}

// LastError is a fixed safe error, never an underlying path or parser error.
func (w *Worker) LastError() error     { w.mu.Lock(); defer w.mu.Unlock(); return w.last }
func (w *Worker) terminalError() error { w.mu.Lock(); defer w.mu.Unlock(); return w.terminal }
func (w *Worker) identityError() error {
	w.mu.Lock()
	w.terminal = ErrIdentity
	w.last = ErrIdentity
	w.mu.Unlock()
	return ErrIdentity
}
func (w *Worker) withTerminal(err error) error {
	if terminal := w.terminalError(); terminal != nil && !errors.Is(err, terminal) {
		return errors.Join(terminal, err)
	}
	return err
}
func (w *Worker) setError(e error) {
	w.mu.Lock()
	if w.terminal != nil && !errors.Is(e, w.terminal) {
		e = errors.Join(w.terminal, e)
	}
	w.last = e
	w.mu.Unlock()
}
func (w *Worker) Run(ctx context.Context) error {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return ErrClosed
	}
	if w.started {
		w.mu.Unlock()
		return ErrRunning
	}
	w.started = true
	ctx, w.cancel = context.WithCancel(ctx)
	w.mu.Unlock()
	defer func() { w.mu.Lock(); w.closed = true; w.mu.Unlock(); w.free(); close(w.done) }()
	periodic := w.deps.Clock.NewTimer(Interval)
	defer func() { periodic.Stop() }()
	// Requests queued before Run are covered by its startup attempt.
	select {
	case <-w.wake:
	default:
	}
	for {
		if terminal := w.terminalError(); terminal != nil {
			return terminal
		}
		if ctx.Err() != nil {
			return nil
		}
		err := w.runAttempt(ctx)
		w.setError(err)
		if errors.Is(err, ErrIdentity) || errors.Is(err, ErrOwnership) || errors.Is(err, ErrUnsupported) {
			return err
		}
		if ctx.Err() != nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-w.wake:
			// A delayed timer and manual burst are one pending attempt.
			select {
			case <-periodic.C():
				periodic.Stop()
				periodic = w.deps.Clock.NewTimer(Interval)
			default:
			}
		case <-periodic.C():
			periodic.Stop()
			periodic = w.deps.Clock.NewTimer(Interval)
			select {
			case <-w.wake:
			default:
			}
		}
	}
}
func (w *Worker) Close() error {
	w.mu.Lock()
	if !w.started {
		if !w.closed {
			w.closed = true
			w.free()
			close(w.done)
		}
		w.mu.Unlock()
		return nil
	}
	w.closed = true
	cancel := w.cancel
	done := w.done
	w.mu.Unlock()
	cancel()
	<-done
	return nil
}

// deadline's monitor is always joined. Cancellation asks a blocked operation
// to stop; it does not detach it or authorize a replacement writer.
func (w *Worker) deadline(parent context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
	t := w.deps.Clock.NewTimer(AttemptTimeout)
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-t.C():
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, func() { cancel(); t.Stop(); <-done }
}
func (w *Worker) runAttempt(parent context.Context) (err error) {
	// Terminal evidence outlives attempt cancellation and all settlement paths.
	defer func() { err = w.withTerminal(err) }()
	if terminal := w.terminalError(); terminal != nil {
		return terminal
	}
	ctx, finish := w.deadline(parent)
	err = w.collect(ctx)
	timedout := ctx.Err() != nil && parent.Err() == nil
	finish()
	if errors.Is(err, ErrIdentity) {
		w.identityError()
	}
	if errors.Is(err, ErrOwnership) || errors.Is(err, ErrUnsupported) {
		return err
	}
	if parent.Err() != nil {
		return nil
	}
	if timedout {
		// Settlement happens only AFTER the timed-out call joined, under the same
		// producer lock. It publishes failure against the coherent durable previous
		// state, never a late result. It has its own bounded publication deadline.
		ctx, finish = w.deadline(parent)
		defer finish()
		code := "collection-failed"
		if errors.Is(err, errDiscoveryBudget) {
			code = "discovery-budget"
		}
		if w.terminalError() != nil {
			code = "source-containment"
		}
		settled := w.settleFailure(ctx, code)
		if errors.Is(err, errDiscoveryBudget) {
			return errors.Join(errDiscoveryBudget, settled)
		}
		return settled
	}
	return err
}

// AttemptSeqs returns (startedSeq, completedSeq) for fresh collection attempts.
// startedSeq advances before resolveExtras is read; completedSeq advances only
// after that attempt succeeds and publishes a fresh projection (never during
// startup reconciliation).
func (w *Worker) AttemptSeqs() (uint64, uint64) {
	return w.startedSeq.Load(), w.completedSeq.Load()
}

func (w *Worker) engine(ctx context.Context) (Engine, error) {
	e, _, err := w.engineFor(ctx, nil, nil)
	return e, err
}
func (w *Worker) engineFor(ctx context.Context, extraRoots []RootSpec, explicitSpecs []ExplicitFolderSpec) (Engine, *confinedFS, error) {
	var consent map[string]setupstore.Evidence
	var ancestors map[string]bool
	if len(explicitSpecs) > 0 {
		consent = make(map[string]setupstore.Evidence, len(explicitSpecs))
		ancestors = make(map[string]bool)
		rootByID := map[string]string{w.cfg.RootID: w.cfg.WorkspaceRoot}
		for _, rt := range extraRoots {
			rootByID[rt.RootID] = rt.Path
		}
		for _, spec := range explicitSpecs {
			consent[spec.Path] = spec.Evidence
			if base, ok := rootByID[spec.RootID]; ok {
				parts := strings.Split(spec.RelativePath, "/")
				cur := strings.TrimSuffix(base, "/")
				for i := 0; i < len(parts)-1; i++ {
					cur = cur + "/" + parts[i]
					ancestors[cur] = true
				}
			}
		}
	}
	f := &confinedFS{ctx: ctx, cfg: w.cfg, extraRoots: extraRoots, explicitConsent: consent, explicitAncestors: ancestors, reader: w.deps.Reader, onIdentity: func() { w.identityError() }, terminal: w.terminalError}
	e, err := w.deps.Engine(f, w.deps.Clock.Now)
	if err != nil || e == nil {
		return nil, f, ErrPublication
	}
	return e, f, nil
}
func (w *Worker) resolveExtras(ctx context.Context) ([]RootSpec, []string, []ExplicitFolderSpec, []string) {
	if w.deps.WorkspaceExtras == nil {
		return nil, nil, nil, nil
	}
	rawRoots, rawExplicit := w.deps.WorkspaceExtras()
	verifiedByID := map[string]RootSpec{
		w.cfg.RootID: {RootID: w.cfg.RootID, Path: w.cfg.WorkspaceRoot, Evidence: w.cfg.RootEvidence},
	}
	var verifiedRoots []RootSpec
	var extraPaths []string
	for _, rt := range rawRoots {
		if !rt.valid(w.cfg) {
			continue
		}
		if _, dup := verifiedByID[rt.RootID]; dup {
			continue
		}
		overlap := false
		for _, prev := range verifiedRoots {
			if pathmatch.Overlaps(prev.Path, rt.Path) {
				overlap = true
				break
			}
		}
		if overlap {
			continue
		}
		h, err := held(ctx, w.deps.Reader, rt.Path, rt.Evidence)
		if err != nil {
			continue
		}
		h.Close()
		verifiedByID[rt.RootID] = rt
		verifiedRoots = append(verifiedRoots, rt)
		extraPaths = append(extraPaths, rt.Path)
	}
	var explicitSpecs []ExplicitFolderSpec
	var explicit []string
	seen := map[string]bool{}
	for _, spec := range rawExplicit {
		if !spec.valid() || seen[spec.Path] {
			continue
		}
		owner, ok := verifiedByID[spec.RootID]
		if !ok {
			continue
		}
		expectedPath := strings.TrimSuffix(owner.Path, "/") + "/" + spec.RelativePath
		if spec.Path != expectedPath || !within(owner.Path, spec.Path) {
			continue
		}
		if !verifyExplicitFolder(ctx, w.deps.Reader, owner, spec) {
			continue
		}
		seen[spec.Path] = true
		explicitSpecs = append(explicitSpecs, spec)
		explicit = append(explicit, spec.Path)
	}
	return verifiedRoots, extraPaths, explicitSpecs, explicit
}

// verifyExplicitFolder walks from the verified owning root descriptor-relative
// without following symlinks and confirms the final directory still carries the
// exact recorded device, inode and birth time.
func verifyExplicitFolder(ctx context.Context, reader platform.DirectoryReader, owner RootSpec, spec ExplicitFolderSpec) bool {
	parts, ok := setupstore.RelativePath(spec.RelativePath)
	if !ok {
		return false
	}
	rootDir, err := held(ctx, reader, owner.Path, owner.Evidence)
	if err != nil {
		return false
	}
	var cur platform.Directory = rootDir
	for _, part := range parts {
		if ctx.Err() != nil {
			cur.Close()
			return false
		}
		next, outcome := cur.OpenChild(part)
		cur.Close()
		if outcome != platform.Found || next == nil {
			return false
		}
		cur = next
	}
	defer cur.Close()
	catDir, ok := cur.(platform.CatalogueDirectory)
	if !ok {
		return false
	}
	ident, outcome := catDir.Identity()
	if outcome != platform.Found || !ident.Local {
		return false
	}
	if ident.Device != owner.Evidence.Device {
		return false
	}
	return evidence(ident) == spec.Evidence
}
func (w *Worker) reconcile(ctx context.Context, e Engine) (*envelope, error) {
	if err := w.revalidate(ctx); err != nil {
		return nil, err
	}
	previous, err := w.load(e)
	if err != nil {
		return nil, err
	}
	if previous != nil {
		base, ok := validatedBase(e, w.cfg.WorkspaceRoot, previous.Snapshot)
		if !ok {
			return nil, ErrOwnership
		}
		p, err := projection(base, previous.Attempt, previous.Failure)
		if err != nil {
			return nil, err
		}
		if err = w.atomic(ctx, directoryName, p); err != nil {
			return nil, err
		}
	}
	return previous, nil
}
func (w *Worker) collect(ctx context.Context) (err error) {
	if terminal := w.terminalError(); terminal != nil {
		return terminal
	}
	seq := w.startedSeq.Add(1)
	extraRoots, extraPaths, explicitSpecs, explicitPaths := w.resolveExtras(ctx)
	e, f, err := w.engineFor(ctx, extraRoots, explicitSpecs)
	// Preserve sticky evidence on every exit, including fleet capture,
	// reconciliation, engine cancellation and publication failures.
	defer func() {
		if f != nil {
			if issue := f.issue(); issue != nil && !errors.Is(err, issue) {
				err = errors.Join(issue, err)
			}
		}
		err = w.withTerminal(err)
	}()
	if err != nil {
		return err
	}
	previous, err := w.reconcile(ctx, e)
	if err != nil {
		return err
	}
	var snapshot catalogue.Object
	if previous != nil {
		snapshot = previous.Snapshot
	}
	fleet, source, code := CaptureFleet(ctx, f, w.cfg.WorkspaceRoot)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var result catalogue.Result
	if code != "" {
		result, err = e.CaptureFailure(ctx, w.cfg.WorkspaceRoot, snapshot, code)
	} else {
		result, err = e.Collect(ctx, catalogue.Request{
			Schema:        catalogue.RequestSchema,
			WorkspaceRoot: w.cfg.WorkspaceRoot,
			ExtraRoots:    extraPaths,
			ExplicitPaths: explicitPaths,
			Fleet:         fleetValue(fleet),
			FleetSource:   source,
			Previous:      snapshot,
		})
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// The owner cannot see the consumer's private typed budget/continuity
	// evidence. Classify it here only after the unchanged engine returns,
	// replacing any partial data with its validated whole previous result.
	var adapterErr error
	if retained, failure, ok := f.retainedFailure(e, snapshot); ok {
		result, err, adapterErr = retained, failure, failure
	}
	raw, merr := json.Marshal(result)
	if merr != nil || len(raw) > resultLimit {
		return ErrPublication
	}
	if result.Schema != catalogue.ResultSchema {
		return ErrPublication
	}
	if result.Snapshot == nil || result.Directory == nil {
		if result.Failure != nil && result.Failure.Code == "request-invalid" {
			return ErrOwnership
		}
		if adapterErr != nil {
			return adapterErr
		}
		return ErrCollection
	}
	// The owner validates every whole previous before echoing it. Injected
	// engines remain test seams; the real factory is the pinned implementation.
	success := err == nil && result.Failure == nil
	a := attempt{Success: success, At: w.deps.Clock.Now().UTC().Format(time.RFC3339Nano)}
	next := &envelope{Schema: stateSchema, Registration: w.cfg, Snapshot: result.Snapshot, Attempt: a, FleetSource: source}
	if !success {
		next.Failure = safeFailure(result.Failure)
	}
	if err = w.publish(ctx, next, result.Directory); err != nil {
		if errors.Is(adapterErr, ErrIdentity) {
			// Publication trouble must not turn a terminal identity failure
			// into a retry that resumes source access after drift.
			return errors.Join(adapterErr, err)
		}
		return err
	}
	if !success {
		if adapterErr != nil {
			return adapterErr
		}
		return ErrCollection
	}
	w.completedSeq.Store(seq)
	return nil
}
func (w *Worker) settleFailure(ctx context.Context, code string) (err error) {
	defer func() { err = w.withTerminal(err) }()
	e, err := w.engine(ctx)
	if err != nil {
		return err
	}
	// Settlement reads private state and registration proof, never sources or
	// an intermediate projection with an obsolete failure category.
	if err = w.revalidate(ctx); err != nil {
		return err
	}
	previous, err := w.load(e)
	if err != nil {
		return err
	}
	if previous == nil {
		return ErrPublication
	}
	base, ok := validatedBase(e, w.cfg.WorkspaceRoot, previous.Snapshot)
	if !ok {
		return ErrOwnership
	}
	if w.terminalError() != nil {
		code = "source-containment"
	}
	previous.Failure = safeFailure(&catalogue.Failure{Code: code})
	previous.Attempt = attempt{Success: false, At: w.deps.Clock.Now().UTC().Format(time.RFC3339Nano)}
	if err = w.publish(ctx, previous, base); err != nil {
		return err
	}
	return ErrCollection
}

func fleetValue(f catalogue.Object) any {
	if f == nil {
		return nil
	}
	return f
}
