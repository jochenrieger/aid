package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jochenrieger/aid/internal/catalogueprovider"
	"github.com/jochenrieger/aid/internal/catalogueworker"
	"github.com/jochenrieger/aid/internal/setupstore"
	"github.com/jochenrieger/aid/internal/work"
)

type catalogueLifecycle interface {
	Run(context.Context) error
	Refresh() error
	Close() error
	LastError() error
}
type catalogueOpener func(context.Context, catalogueworker.Config) (catalogueLifecycle, error)

// sourceAuthority revalidates actual held state under the caller's context.
// Preview/apply already hold the setup mutation lock: never consult that store
// here. Desired settings, cached projection success and a listener grant nothing.
func (a *Application) sourceAuthority(ctx context.Context) (setupstore.SourceAuthority, error) {
	refused := func() (setupstore.SourceAuthority, error) {
		return setupstore.SourceAuthority{}, setupstore.ErrSourceUnavailable
	}
	a.workMu.RLock()
	confirmed := a.registrationConfirmed
	selection := a.selection
	workSvc := a.Work
	catalogue := a.catalogue
	running := a.running
	a.workMu.RUnlock()
	if ctx.Err() != nil || a.closed.Load() || !confirmed || selection == nil || workSvc == nil {
		return refused()
	}
	if err := selection.Revalidate(ctx); err != nil {
		// A canceled request is not evidence of registration drift.
		if ctx.Err() == nil && catalogue != nil {
			catalogue.RefuseRegistration()
		}
		return refused()
	}
	registration := selection.Registration()
	value, proved := workSvc.SourceContext()
	if !proved || !work.ValidContext(value) || registration.Mode != running.Mode || registration.ProducerID != running.ProducerID {
		return refused()
	}
	owned := false
	switch registration.Mode {
	case setupstore.ModeExternal:
	case setupstore.ModeBundled:
		owned = catalogue != nil && catalogue.Status().RefreshAvailable
		if !owned {
			return refused()
		}
	default:
		return refused()
	}
	if ctx.Err() != nil || a.closed.Load() {
		return refused()
	}
	// Bind the immutable registration bytes as well as the held catalogue's
	// context. Neither proof substitutes for the other's revalidation.
	data, _ := json.Marshal([]string{"aid.source-authority/1", registration.Mode, registration.ProducerID, selection.Digest(), value})
	digest := sha256.Sum256(data)
	return setupstore.SourceAuthority{Mode: registration.Mode, ProducerID: registration.ProducerID, Context: hex.EncodeToString(digest[:]), Confirmed: true, WorkerOwned: owned}, nil
}

// applicationRunning checks shape before state.Open has any effects. It reads
// no workspace, creates no directory, and preserves omitted legacy selection.
func applicationRunning(c ApplicationConfig) (setupstore.Running, error) {
	dir := ""
	if c.Work != nil {
		dir = c.Work.Directory
	}
	mode := c.CatalogueMode
	if mode == "" {
		mode = setupstore.ModeNone
		if dir != "" {
			mode = setupstore.ModeExternal
		}
	}
	invalid := errors.New("invalid running catalogue configuration")
	clean := func(p string) bool {
		return p != "" && len(p) <= setupstore.MaxPathInputBytes && filepath.IsAbs(p) && filepath.Clean(p) == p && p != "/" && utf8.ValidString(p) && !strings.ContainsAny(p, "\x00\r\n")
	}
	if c.CatalogueProducer != "" && (!setupstore.ValidID(setupstore.PrefixProducer, c.CatalogueProducer) || !clean(c.StateDirectory)) {
		return setupstore.Running{}, invalid
	}
	switch mode {
	case setupstore.ModeNone:
		if dir != "" || c.WorkspaceRoot != "" || c.CatalogueProducer != "" {
			return setupstore.Running{}, invalid
		}
	case setupstore.ModeExternal:
		if !clean(dir) || c.WorkspaceRoot != "" {
			return setupstore.Running{}, invalid
		}
	case setupstore.ModeBundled:
		if !clean(c.StateDirectory) || !clean(c.WorkspaceRoot) || !clean(dir) || !setupstore.ValidID(setupstore.PrefixProducer, c.CatalogueProducer) || dir != filepath.Join(c.StateDirectory, "catalogue-providers", c.CatalogueProducer, "catalogue") ||
			strings.Contains(c.WorkspaceRoot+"/", "/Library/CloudStorage/") || strings.Contains(dir+"/", "/Library/CloudStorage/") ||
			c.WorkspaceRoot == dir || strings.HasPrefix(dir, c.WorkspaceRoot+"/") || strings.HasPrefix(c.WorkspaceRoot, dir+"/") {
			return setupstore.Running{}, invalid
		}
	default:
		return setupstore.Running{}, invalid
	}
	return setupstore.Running{Mode: mode, ProducerID: c.CatalogueProducer, CatalogueDirectory: dir, WorkspaceRoot: c.WorkspaceRoot}, nil
}

// applicationCatalogue owns exactly one worker. A terminal return is sticky:
// reads report unavailability and refresh cannot reopen or approve drift.
type applicationCatalogue struct {
	mu                     sync.Mutex
	worker                 catalogueLifecycle
	started, closed, ended bool
	refused                bool
	cancel                 context.CancelFunc
	done                   chan struct{}
}

func openApplicationCatalogue(c ApplicationConfig, host string, r setupstore.CatalogueRegistration, extras func() ([]catalogueworker.RootSpec, []catalogueworker.ExplicitFolderSpec)) (*applicationCatalogue, error) {
	open := c.openCatalogue
	if open == nil {
		open = func(ctx context.Context, cfg catalogueworker.Config) (catalogueLifecycle, error) {
			return catalogueworker.Open(ctx, cfg, catalogueworker.Dependencies{Reader: c.catalogueDependencies.Reader, WorkspaceExtras: extras})
		}
	}
	worker, err := open(context.Background(), catalogueworker.Config{HostID: host, ProducerID: r.ProducerID, RootID: r.RootID,
		WorkspaceRoot: r.WorkspaceRoot, StateDirectory: c.StateDirectory, CatalogueDirectory: r.CatalogueDirectory,
		RootEvidence: r.RootEvidence, CatalogueEvidence: r.CatalogueEvidence})
	if err != nil {
		if worker != nil {
			worker.Close()
		}
		return nil, err
	}
	if worker == nil {
		return nil, errors.New("catalogue unavailable")
	}
	return &applicationCatalogue{worker: worker, done: make(chan struct{})}, nil
}

// dynamicWorkProxy delegates WorkProvider, SourceContext, and WorkRefresher to
// the Application's current Work service and bundled worker under workMu so
// adding or removing workspace folders takes effect immediately in-process.
type dynamicWorkProxy struct {
	app *Application
}

func (p *dynamicWorkProxy) View() work.Envelope {
	p.app.workMu.RLock()
	svc := p.app.Work
	p.app.workMu.RUnlock()
	if svc == nil {
		return work.New(work.Config{}).View()
	}
	return svc.View()
}

func (p *dynamicWorkProxy) Thumbnail(name string) ([]byte, string, bool) {
	p.app.workMu.RLock()
	svc := p.app.Work
	p.app.workMu.RUnlock()
	if svc == nil {
		return nil, "", false
	}
	return svc.Thumbnail(name)
}

func (p *dynamicWorkProxy) SourceContext() (string, bool) {
	p.app.workMu.RLock()
	svc := p.app.Work
	p.app.workMu.RUnlock()
	if svc == nil {
		return "", false
	}
	return svc.SourceContext()
}

func (p *dynamicWorkProxy) Refresh() error {
	p.app.workMu.RLock()
	cat := p.app.catalogue
	p.app.workMu.RUnlock()
	if cat == nil {
		return errors.New("refresh unavailable")
	}
	return cat.Refresh()
}

func (a *Application) catalogueRecords() setupstore.Records {
	a.workMu.RLock()
	svc := a.Work
	a.workMu.RUnlock()
	if svc == nil {
		return setupstore.Records{Version: "unavailable:startup"}
	}
	return svc.SetupRecords()
}

func (a *Application) workspaceExtras() ([]catalogueworker.RootSpec, []catalogueworker.ExplicitFolderSpec) {
	if a.Setup == nil || a.Setup.Store == nil {
		return nil, nil
	}
	view := a.Setup.Store.View()
	if view.Setup == nil {
		return nil, nil
	}
	allRoots := view.Setup.Workspace.AllRoots()
	var extra []catalogueworker.RootSpec
	if len(allRoots) > 1 {
		for _, rt := range allRoots[1:] {
			extra = append(extra, catalogueworker.RootSpec{
				RootID:   rt.RootID,
				Path:     rt.Path,
				Evidence: rt.Evidence,
			})
		}
	}
	var explicit []catalogueworker.ExplicitFolderSpec
	for _, f := range view.Setup.ExplicitFolders {
		explicit = append(explicit, catalogueworker.ExplicitFolderSpec{
			RootID:       f.RootID,
			RelativePath: f.RelativePath,
			Path:         f.Path,
			Evidence:     f.Evidence,
		})
	}
	return extra, explicit
}

// matchesCurrentPrimary compares the held bundled registration with the registered primary.
func matchesCurrentPrimary(setup *setupstore.Setup, held setupstore.AppliedProvider) bool {
	primary := setup.Workspace.Root
	return primary != nil && held.Mode == setupstore.ModeBundled &&
		held.RootID != nil && *held.RootID == primary.RootID &&
		held.WorkspaceRoot != nil && *held.WorkspaceRoot == primary.Path &&
		held.RootEvidence != nil && *held.RootEvidence == primary.Evidence
}

// RefreshBundledExtras triggers an immediate refresh of an already-running
// frozen bundled worker when extra roots or explicit folders change under the
// same primary root and producer. It never swaps or withdraws a frozen selector.
func (a *Application) RefreshBundledExtras(ctx context.Context) {
	if a.closed.Load() || a.Setup == nil || a.Setup.Store == nil || a.appConfig.Fixture != "" {
		return
	}
	a.activateMu.Lock()
	defer a.activateMu.Unlock()
	if a.closed.Load() {
		return
	}
	view := a.Setup.Store.View()
	if !view.Available || !view.Writable || view.Setup == nil {
		return
	}
	a.workMu.RLock()
	cat := a.catalogue
	sel := a.selection
	running := a.running
	a.workMu.RUnlock()
	if cat == nil || sel == nil || running.Mode != setupstore.ModeBundled {
		return
	}
	held := sel.Applied(time.Time{})
	if !matchesCurrentPrimary(view.Setup, held) || !view.Setup.AppliedProvider.SameRegistration(&held) {
		return
	}
	beforeSeq, _ := cat.AttemptSeqs()
	_ = cat.Refresh()
	a.waitAndAutoRegister(ctx, cat, beforeSeq, 1200*time.Millisecond, running.ProducerID)
}

// withdrawBundled transitions a dynamically-activated bundled workspace back to
// ModeNone cleanly. Strict lock order: caller holds activateMu; Setup.Store is
// updated BEFORE workMu is acquired; workMu protects only pointer swaps.
func (a *Application) withdrawBundled() {
	a.workMu.RLock()
	alreadyNone := a.running.Mode == setupstore.ModeNone && a.catalogue == nil && a.selection == nil
	a.workMu.RUnlock()
	if alreadyNone {
		return
	}
	noneRunning := setupstore.Running{Mode: setupstore.ModeNone}
	a.Setup.Store.SetRunning(noneRunning)
	confirmed := a.Setup.Store.ConfirmFrozen(setupstore.AppliedProvider{
		Mode:      setupstore.ModeNone,
		AppliedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}) == nil
	newWork := work.New(work.Config{})

	a.workMu.Lock()
	if a.closed.Load() {
		a.workMu.Unlock()
		newWork.Close()
		return
	}
	oldWork := a.Work
	oldCat := a.catalogue
	oldSel := a.selection
	a.Work = newWork
	a.catalogue = nil
	a.selection = nil
	a.running = noneRunning
	a.registrationConfirmed = confirmed
	a.workMu.Unlock()

	if oldWork != nil {
		oldWork.Close()
	}
	if oldCat != nil {
		oldCat.Close()
	}
	if oldSel != nil {
		oldSel.Close()
	}
}

// ActivateWorkspace ensures bundled project discovery matches the current
// registered workspace folders and explicit non-Git folders without requiring
// a process restart, terminal round-trip, or second login.
// Strict lock order: activateMu -> Setup.Store -> workMu (never call Setup.Store
// while holding workMu, and never hold workMu across Close or I/O).
func (a *Application) ActivateWorkspace(ctx context.Context) {
	if !a.dynamicAllowed || a.closed.Load() || a.Setup == nil || a.Setup.Store == nil || a.appConfig.Fixture != "" {
		return
	}
	a.activateMu.Lock()
	defer a.activateMu.Unlock()
	if a.closed.Load() {
		return
	}
	view := a.Setup.Store.View()
	if !view.Available || !view.Writable || view.Setup == nil {
		return
	}
	// If all roots were removed, withdraw dynamic bundled mode cleanly.
	if view.Setup.Workspace.Root == nil {
		a.withdrawBundled()
		return
	}
	primary := *view.Setup.Workspace.Root

	// Check whether our current worker still matches the active primary root.
	a.workMu.RLock()
	currentCat := a.catalogue
	currentSel := a.selection
	prevRunning := a.running
	a.workMu.RUnlock()
	if currentCat != nil && currentSel != nil && prevRunning.Mode == setupstore.ModeBundled {
		held := currentSel.Applied(time.Time{})
		if matchesCurrentPrimary(view.Setup, held) {
			// An edit of secondary roots or explicit folders refreshes the applied
			// registration. A pending provider choice is independent of that edit.
			if !view.Setup.AppliedProvider.SameRegistration(&held) {
				a.withdrawBundled()
				return
			}
			if err := currentSel.Revalidate(ctx); err != nil {
				if ctx.Err() == nil {
					a.withdrawBundled()
				}
				return
			}
			beforeSeq, _ := currentCat.AttemptSeqs()
			_ = currentCat.Refresh()
			a.waitAndAutoRegister(ctx, currentCat, beforeSeq, 1200*time.Millisecond, prevRunning.ProducerID)
			return
		}
	}
	// Retire a removed or replaced primary before preparing a new selection.
	a.withdrawBundled()
	if view.Setup.Provider != nil && view.Setup.Provider.Mode != setupstore.ModeBundled {
		return
	}

	// Auto-stage bundled discovery when no provider is staged, or
	// when the primary root changed.
	if view.Setup.Provider == nil ||
		view.Setup.Provider.RootID == nil || *view.Setup.Provider.RootID != primary.RootID {
		staged, err := a.Setup.Store.StageProvider(view.Revision, setupstore.ModeBundled, nil)
		if err != nil || staged.Setup == nil || staged.Setup.Provider == nil {
			return
		}
		view = staged
		primary = *view.Setup.Workspace.Root
	}
	desired := *view.Setup.Provider
	if desired.ProducerID == nil || desired.Mode != setupstore.ModeBundled {
		return
	}

	a.workMu.RLock()
	prevRunning = a.running
	a.workMu.RUnlock()

	// Prepare a fresh private capsule and swap the in-process worker + Work service.
	deps := providerDependencies(a.appConfig)
	selected, _, err := catalogueprovider.Prepare(ctx, catalogueprovider.Expectations{
		HostID:         a.state.HostID,
		StateDirectory: a.appConfig.StateDirectory,
		ProducerID:     *desired.ProducerID,
	}, desired, &primary, deps)
	if err != nil {
		return
	}
	reg := selected.Registration()
	nextRunning := setupstore.Running{
		Mode:               setupstore.ModeBundled,
		ProducerID:         reg.ProducerID,
		CatalogueDirectory: reg.CatalogueDirectory,
		WorkspaceRoot:      *reg.WorkspaceRoot,
	}
	catReg := setupstore.CatalogueRegistration{
		ProducerID:         reg.ProducerID,
		RootID:             *reg.RootID,
		WorkspaceRoot:      *reg.WorkspaceRoot,
		CatalogueDirectory: reg.CatalogueDirectory,
		RootEvidence:       *reg.RootEvidence,
		CatalogueEvidence:  reg.CatalogueEvidence,
	}
	newCat, err := openApplicationCatalogue(a.appConfig, a.state.HostID, catReg, a.workspaceExtras)
	if err != nil {
		selected.Close()
		return
	}
	ev := reg.CatalogueEvidence
	newWork := work.New(work.Config{
		Directory:         reg.CatalogueDirectory,
		CatalogueEvidence: &ev,
		DirectoryReader:   a.appConfig.catalogueDependencies.Reader,
		Provider:          newCat.Status,
		RegistrationLost:  newCat.RefuseRegistration,
	})

	// Atomically verify the current primary root, persist AppliedProvider, and
	// swap the in-memory worker pointers inside one setup-mutation transaction
	// (strict lock order: activateMu -> Setup.Store.mutation -> workMu).
	var oldWork *work.Service
	var oldCat *applicationCatalogue
	var oldSel *catalogueprovider.Selection
	committed := false
	a.Setup.Store.SetRunning(nextRunning)
	err = a.Setup.Store.ConfirmBundledPrimary(selected.Applied(time.Now()), primary, func() {
		a.workMu.Lock()
		defer a.workMu.Unlock()
		oldWork = a.Work
		oldCat = a.catalogue
		oldSel = a.selection
		a.Work = newWork
		a.catalogue = newCat
		a.selection = selected
		a.running = nextRunning
		a.registrationConfirmed = true
		committed = true
	})
	if err != nil || !committed {
		a.Setup.Store.SetRunning(prevRunning)
		newWork.Close()
		newCat.Close()
		selected.Close()
		return
	}

	if oldWork != nil {
		oldWork.Close()
	}
	if oldCat != nil {
		oldCat.Close()
	}
	if oldSel != nil {
		oldSel.Close()
	}

	if a.closed.Load() {
		return
	}
	newCat.Start(a.workerCtx)
	a.waitAndAutoRegister(ctx, newCat, 0, 1200*time.Millisecond, reg.ProducerID)
}

func (a *Application) waitAndAutoRegister(ctx context.Context, cat *applicationCatalogue, afterSeq uint64, syncTimeout time.Duration, producerID string) {
	if a.tryWaitAndRegister(ctx, cat, afterSeq, syncTimeout, producerID) {
		return
	}
	// If the workspace scan is still running past the short HTTP wait window
	// (avoiding WriteTimeout), finish waiting in the background on workerCtx
	// up to the worker's full AttemptTimeout so slow workspaces still auto-register.
	if a.workerCtx == nil || a.workerCtx.Err() != nil {
		return
	}
	a.workMu.RLock()
	if a.closed.Load() {
		a.workMu.RUnlock()
		return
	}
	a.bgWG.Add(1)
	a.workMu.RUnlock()
	go func() {
		defer a.bgWG.Done()
		a.tryWaitAndRegister(a.workerCtx, cat, afterSeq, catalogueworker.AttemptTimeout+5*time.Second, producerID)
	}()
}

func (a *Application) tryWaitAndRegister(ctx context.Context, cat *applicationCatalogue, afterSeq uint64, timeout time.Duration, producerID string) bool {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(40 * time.Millisecond)
	defer ticker.Stop()
	var workerDone <-chan struct{}
	if a.workerCtx != nil {
		workerDone = a.workerCtx.Done()
	}
	for {
		if a.closed.Load() {
			return true
		}
		a.workMu.RLock()
		currentProducer := a.running.ProducerID
		a.workMu.RUnlock()
		if currentProducer != producerID {
			return true
		}
		if cat != nil {
			if _, completed := cat.AttemptSeqs(); completed > afterSeq {
				if a.catalogueRecords().Available {
					break
				}
			}
		}
		select {
		case <-workerDone:
			return true
		case <-ctx.Done():
			return false
		case <-deadline.C:
			return false
		case <-ticker.C:
		}
	}
	v := a.Setup.Store.View()
	if v.Available && v.Writable && v.Setup != nil && v.Setup.AppliedProvider != nil && v.Setup.AppliedProvider.ProducerID != nil && *v.Setup.AppliedProvider.ProducerID == producerID {
		_, _ = a.Setup.Store.RegisterAllDiscovered(v.Revision)
	}
	return true
}

type attemptSeqProvider interface {
	AttemptSeqs() (uint64, uint64)
}

func (c *applicationCatalogue) AttemptSeqs() (uint64, uint64) {
	if c == nil {
		return 0, 0
	}
	if p, ok := c.worker.(attemptSeqProvider); ok {
		return p.AttemptSeqs()
	}
	return 0, 0
}
func (c *applicationCatalogue) Start(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.started || c.closed || c.refused {
		return
	}
	c.started = true
	ctx, c.cancel = context.WithCancel(ctx)
	go func() {
		c.worker.Run(ctx)
		c.mu.Lock()
		c.ended = true
		c.mu.Unlock()
		close(c.done)
	}()
}
func (c *applicationCatalogue) Status() work.Provider {
	c.mu.Lock()
	defer c.mu.Unlock()
	issue := c.worker.LastError()
	if c.closed || c.ended || c.refused || errors.Is(issue, catalogueworker.ErrIdentity) || errors.Is(issue, catalogueworker.ErrOwnership) || errors.Is(issue, catalogueworker.ErrUnsupported) {
		reason := "catalogue-unavailable"
		return work.Provider{Mode: setupstore.ModeBundled, Reason: &reason}
	}
	if c.started {
		p := work.Provider{Mode: setupstore.ModeBundled, RefreshAvailable: true}
		if issue != nil {
			reason := "catalogue-refresh-failed"
			p.Reason = &reason
		}
		return p
	}
	reason := "catalogue-not-running"
	return work.Provider{Mode: setupstore.ModeBundled, Reason: &reason}
}
func (c *applicationCatalogue) Refresh() error {
	if c == nil {
		return errors.New("refresh unavailable")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.started || c.closed || c.ended || c.refused {
		return errors.New("refresh unavailable")
	}
	return c.worker.Refresh()
}

// RefuseRegistration latches reader-proved drift and cancels the owned run
// without waiting in an HTTP read. Close still joins it before releasing state.
// It never collects, approves a replacement, or starts another worker.
func (c *applicationCatalogue) RefuseRegistration() {
	c.mu.Lock()
	c.refused = true
	cancel := c.cancel
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}
func (c *applicationCatalogue) Close() {
	c.mu.Lock()
	c.closed = true
	started, cancel := c.started, c.cancel
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	c.worker.Close()
	if started {
		<-c.done
	}
}

func providerDependencies(c ApplicationConfig) catalogueprovider.FilesystemDependencies {
	return c.catalogueDependencies.WithBundledInspection()
}
