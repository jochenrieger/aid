package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jochenrieger/aid/internal/catalogueprovider"
	"github.com/jochenrieger/aid/internal/catalogueworker"
	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/platform"
	"github.com/jochenrieger/aid/internal/setupstore"
	"github.com/jochenrieger/aid/internal/state"
	"github.com/jochenrieger/aid/internal/work"
)

func TestRunningCatalogueConfigurationBeforeStateEffects(t *testing.T) {
	for _, kind := range []string{"unknown", "none-directory", "external-no-directory", "external-root", "bundled-no-root", "bundled-omitted-directory", "bundled-other-directory", "bundled-overlap", "bundled-cloud", "bundled-nul"} {
		t.Run(kind, func(t *testing.T) {
			dir := privateTemp(t)
			c := ApplicationConfig{StateDirectory: dir, Fixture: "healthy", Assets: fstest.MapFS{"index.html": {Data: []byte("ok")}}}
			switch kind {
			case "unknown":
				c.CatalogueMode = "other"
			case "none-directory":
				c.CatalogueMode = "none"
				c.Work = &work.Config{Directory: "/catalogue"}
			case "external-no-directory":
				c.CatalogueMode = "external"
			case "external-root":
				c.CatalogueMode = "external"
				c.Work = &work.Config{Directory: "/catalogue"}
				c.WorkspaceRoot = "/workspace"
			default:
				c.CatalogueMode = "bundled"
				c.WorkspaceRoot = "/workspace"
				c.Work = &work.Config{Directory: filepath.Join(dir, "catalogue")}
				switch kind {
				case "bundled-no-root":
					c.WorkspaceRoot = ""
				case "bundled-omitted-directory":
					c.Work = nil
				case "bundled-other-directory":
					c.Work.Directory = "/other"
				case "bundled-overlap":
					c.WorkspaceRoot = dir
				case "bundled-cloud":
					c.WorkspaceRoot = "/Users/example/Library/CloudStorage/work"
				case "bundled-nul":
					c.WorkspaceRoot = "/workspace\x00"
				}
			}
			if a, err := NewApplication(c); err == nil {
				a.Close()
				t.Fatal("invalid config accepted")
			}
			if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("invalid config touched state", err)
			}
		})
	}
	for _, c := range []ApplicationConfig{{}, {Work: &work.Config{Directory: "/catalogue"}}, {CatalogueMode: "none"}, {CatalogueMode: "external", Work: &work.Config{Directory: "/catalogue"}}} {
		if _, err := applicationRunning(c); err != nil {
			t.Fatal("legacy config refused", err)
		}
	}
}
func TestFixtureNeverProvesOrOpensCatalogue(t *testing.T) {
	c := ApplicationConfig{CatalogueProducer: "pr_AAAAAAAAAAAAAAAAAAAAAA", StateDirectory: privateTemp(t), Fixture: "healthy", CatalogueMode: "bundled", WorkspaceRoot: "/Users/example/workspace", Assets: fstest.MapFS{"index.html": {Data: []byte("ok")}}}
	c.Work = &work.Config{Directory: filepath.Join(c.StateDirectory, "catalogue-providers", c.CatalogueProducer, "catalogue")}
	c.setupConfig = func(setupstore.Config) setupstore.Config {
		t.Fatal("fixture requested host proof")
		return setupstore.Config{}
	}
	c.openCatalogue = func(context.Context, catalogueworker.Config) (catalogueLifecycle, error) {
		t.Fatal("fixture opened worker")
		return nil, nil
	}
	a, err := NewApplication(c)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if a.catalogue != nil || a.Work.View().Provider.Mode != "fixture" {
		t.Fatal("fixture is not isolated")
	}
	if _, err := os.Stat(c.Work.Directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("fixture created catalogue", err)
	}
}

type cataloguePlatform struct {
	setupstore.Platform
	proof     setupstore.Proof
	root, dir string
	calls     atomic.Int32
}

func (p *cataloguePlatform) UID() uint32           { return 501 }
func (p *cataloguePlatform) Home() (string, error) { return "/Users/example", nil }
func (p *cataloguePlatform) Inspect(s string) (setupstore.Proof, error) {
	p.calls.Add(1)
	if s == p.root || s == p.dir {
		return p.proof, nil
	}
	return setupstore.Proof{}, setupstore.ErrMissing
}

// Author only temporary state, a registered empty workspace and its capsule.
// No test opens a real project, home, or installed state.
func catalogueApplicationConfig(t *testing.T) ApplicationConfig {
	t.Helper()
	if !platform.Supported() {
		t.Skip("live constructor is platform restricted")
	}
	reader, _ := platform.SystemDirectoryReader()
	if reader == nil {
		t.Skip("native provider proof unavailable")
	}
	dir := privateTemp(t)
	assets := fstest.MapFS{"index.html": {Data: []byte("ok")}}
	seed, err := NewApplication(ApplicationConfig{StateDirectory: dir, Fixture: "healthy", Assets: assets})
	if err != nil {
		t.Fatal(err)
	}
	host := seed.Store.Snapshot().Host.ID
	seed.Close()
	root := filepath.Join(filepath.Dir(dir), "workspace")
	if err = os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	p := applicationCatalogueProof{Platform: setupstore.SystemPlatform(), directory: root}
	cfg := setupstore.Config{HostID: host, Platform: p, Policy: setupstore.Policy{StateDirectory: dir}}

	proof, err := p.Inspect(root)
	if err != nil {
		t.Fatal(err)
	}
	rootID, err := setupstore.NewID(setupstore.PrefixRoot)
	if err != nil {
		t.Fatal(err)
	}
	id, err := setupstore.NewID(setupstore.PrefixProducer)
	if err != nil {
		t.Fatal(err)
	}
	at := "2026-10-16T00:00:00Z"
	registered := setupstore.Root{RootID: rootID, Path: root, Evidence: proof.Evidence(), RegisteredAt: at}
	desired := setupstore.Provider{Mode: setupstore.ModeBundled, ProducerID: &id, RootID: &rootID, StagedAt: at}
	authored := setupstore.Setup{Workspace: setupstore.Workspace{Root: &registered}, Provider: &desired, Bindings: []setupstore.Binding{}, Progress: setupstore.Progress{LastStep: "workspace"}}
	data, err := json.Marshal(map[string]any{"version": 1, "hostId": host, "revision": 1, "setup": authored})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "setup.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	selection, _, err := catalogueprovider.Prepare(t.Context(), catalogueprovider.Expectations{HostID: host, StateDirectory: dir, ProducerID: id}, desired, &registered, catalogueprovider.FilesystemDependencies{Reader: reader})
	if err != nil {
		t.Fatal(err)
	}
	registration := selection.Registration()
	selection.Close()
	return ApplicationConfig{StateDirectory: dir, Assets: assets, History: "off", CatalogueMode: "bundled", CatalogueProducer: id, WorkspaceRoot: root, Work: &work.Config{Directory: registration.CatalogueDirectory}, setupConfig: func(c setupstore.Config) setupstore.Config { c.Platform = p; c.Policy = cfg.Policy; return c },
		// Projection/lifecycle tests below inject their synthetic worker. Native
		// marker/envelope admission is separately exercised by worker/provider tests.
		catalogueDependencies: catalogueprovider.FilesystemDependencies{Reader: reader, CheckBundled: func(context.Context, catalogueprovider.Registration) error { return nil }}}
}

type heldCatalogue struct {
	started, canceled, release, done chan struct{}
	once                             sync.Once
	runs, refreshes, closes          atomic.Int32
	terminal                         bool
}

func newHeldCatalogue() *heldCatalogue {
	return &heldCatalogue{started: make(chan struct{}), canceled: make(chan struct{}), release: make(chan struct{}), done: make(chan struct{})}
}
func (w *heldCatalogue) Run(ctx context.Context) error {
	w.runs.Add(1)
	close(w.started)
	defer close(w.done)
	if w.terminal {
		<-w.release
		return catalogueworker.ErrIdentity
	}
	<-ctx.Done()
	close(w.canceled)
	<-w.release
	return nil
}
func (w *heldCatalogue) LastError() error { return nil }
func (w *heldCatalogue) Refresh() error   { w.refreshes.Add(1); return nil }
func (w *heldCatalogue) Close() error {
	w.closes.Add(1)
	select {
	case <-w.started:
		<-w.done
	default:
	}
	return nil
}
func awaitCatalogue(t *testing.T, c <-chan struct{}) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(3 * time.Second):
		t.Fatal("catalogue lifecycle did not settle")
	}
}
func noObservationScheduler(a *Application) {
	a.scheduler = collect.NewScheduler(a.Store, nil, collect.NewSystemClock())
}
func TestApplicationCatalogueLockProofAndJoinedShutdown(t *testing.T) {
	c := catalogueApplicationConfig(t)
	prepareApplicationCatalogue(t, &c)
	worker := newHeldCatalogue()
	opens := 0
	c.openCatalogue = func(_ context.Context, cfg catalogueworker.Config) (catalogueLifecycle, error) {
		opens++
		if cfg.HostID == "" || cfg.WorkspaceRoot != c.WorkspaceRoot || cfg.CatalogueDirectory != c.Work.Directory || cfg.ProducerID == "" || cfg.RootID == "" || cfg.RootEvidence.Inode == 0 {
			t.Fatal("worker did not receive exact proof")
		}
		return worker, nil
	}
	a, err := NewApplication(c)
	if err != nil {
		t.Fatal(err)
	}
	noObservationScheduler(a)
	if worker.runs.Load() != 0 {
		t.Fatal("constructor collected")
	}
	if duplicate, err := NewApplication(c); err == nil {
		duplicate.Close()
		t.Fatal("second application accepted")
	}
	if opens != 1 {
		t.Fatal("worker opened before state lock")
	}
	released := make(chan struct{})
	a.releasing = func() { close(released) }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ran := make(chan error, 1)
	go func() { ran <- a.Run(ctx) }()
	awaitCatalogue(t, worker.started)
	if !a.Work.View().Provider.RefreshAvailable {
		t.Fatal("running worker unavailable")
	}
	cancel()
	awaitCatalogue(t, worker.canceled)
	select {
	case <-released:
		t.Fatal("instance lock released before worker joined")
	default:
	}
	close(worker.release)
	select {
	case err := <-ran:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("application did not join")
	}
	awaitCatalogue(t, released)
	if worker.runs.Load() != 1 || a.Work.View().Provider.RefreshAvailable || a.catalogue.Refresh() == nil {
		t.Fatal("closed worker still available")
	}
	// Cleanup released the instance lock, and no automatic replacement happened.
	if opens != 1 {
		t.Fatal("worker reopened")
	}
}
func TestApplicationCatalogueOpenRefusalCleansUp(t *testing.T) {
	c := catalogueApplicationConfig(t)
	worker := newHeldCatalogue()
	c.openCatalogue = func(context.Context, catalogueworker.Config) (catalogueLifecycle, error) {
		return worker, catalogueworker.ErrOwnership
	}
	if a, err := NewApplication(c); err == nil {
		a.Close()
		t.Fatal("producer refusal hidden")
	}
	if worker.closes.Load() != 1 || worker.runs.Load() != 0 {
		t.Fatal("failed open leaked worker")
	}
	c.openCatalogue = func(context.Context, catalogueworker.Config) (catalogueLifecycle, error) {
		return newHeldCatalogue(), nil
	}
	a, err := NewApplication(c)
	if err != nil {
		t.Fatal("failed constructor retained instance lock", err)
	}
	a.Close()
}
func TestApplicationCatalogueRunFailureJoinsAndTerminalDoesNotReopen(t *testing.T) {
	for _, terminal := range []bool{false, true} {
		c := catalogueApplicationConfig(t)
		worker := newHeldCatalogue()
		worker.terminal = terminal
		c.openCatalogue = func(context.Context, catalogueworker.Config) (catalogueLifecycle, error) { return worker, nil }
		a, err := NewApplication(c)
		if err != nil {
			t.Fatal(err)
		}
		noObservationScheduler(a)
		if !terminal {
			a.listener.Close()
		}
		ctx, cancel := context.WithCancel(t.Context())
		ran := make(chan error, 1)
		go func() { ran <- a.Run(ctx) }()
		awaitCatalogue(t, worker.started)
		if !terminal {
			awaitCatalogue(t, worker.canceled)
			select {
			case <-ran:
				t.Fatal("Run returned before worker joined")
			default:
			}
		}
		close(worker.release)
		awaitCatalogue(t, worker.done)
		if terminal {
			// Close joins the owner goroutine too, without reopening it.
			a.catalogue.Close()
			if a.Work.View().Provider.RefreshAvailable || a.catalogue.Refresh() == nil {
				t.Fatal("terminal worker remains available")
			}
			cancel()
		}
		select {
		case <-ran:
		case <-time.After(3 * time.Second):
			t.Fatal("Run failure did not join")
		}
		cancel()
		a.Close()
		if worker.runs.Load() != 1 {
			t.Fatal("worker restarted")
		}
	}
}
func TestExternalAndNoneNeverOpenWorkerOrCreateCatalogue(t *testing.T) {
	for _, mode := range []string{"none", "external"} {
		c := catalogueApplicationConfig(t)
		c.CatalogueMode = mode
		c.CatalogueProducer = ""
		c.WorkspaceRoot = ""
		if mode == "none" {
			c.Work = nil
		}
		c.setupConfig = func(cfg setupstore.Config) setupstore.Config { cfg.Platform = setupstore.Unsupported(); return cfg }
		c.openCatalogue = func(context.Context, catalogueworker.Config) (catalogueLifecycle, error) {
			t.Fatal("non-bundled opened worker")
			return nil, nil
		}
		a, err := NewApplication(c)
		if err != nil {
			t.Fatal(err)
		}
		if a.catalogue != nil || a.Work.View().Provider.RefreshAvailable {
			t.Fatal("non-bundled can collect")
		}
		a.Close()
		if _, err := os.Stat(filepath.Join(c.StateDirectory, "catalogue-providers", c.CatalogueProducer, "catalogue")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("created catalogue", err)
		}
	}
}

type catalogueConfirmationFile struct {
	data    []byte
	failure error
}

func (f *catalogueConfirmationFile) Load() ([]byte, bool, error) { return f.data, true, nil }
func (f *catalogueConfirmationFile) Replace(b []byte) error {
	if errors.Is(f.failure, state.ErrNamesUncertain) {
		f.data = append([]byte{}, b...)
	}
	return f.failure
}
func TestApplicationCatalogueFailedOrUncertainConfirmationNeverOpensWorker(t *testing.T) {
	for _, failure := range []error{errors.New("synthetic write failed"), state.ErrNamesUncertain} {
		c := catalogueApplicationConfig(t)
		data, err := os.ReadFile(filepath.Join(c.StateDirectory, "setup.json"))
		if err != nil {
			t.Fatal(err)
		}
		file := &catalogueConfirmationFile{data: data, failure: failure}
		c.openSetup = func(_ string, cfg setupstore.Config) *setupstore.Store { return setupstore.Open(file, cfg) }
		c.openCatalogue = func(context.Context, catalogueworker.Config) (catalogueLifecycle, error) {
			t.Fatal("unconfirmed worker opened")
			return nil, nil
		}
		if a, err := NewApplication(c); err == nil {
			a.Close()
			t.Fatal("confirmation failure did not refuse startup")
		}
		// A second independent open proves constructor cleanup released the lock.
		c.openSetup = nil
		c.openCatalogue = func(context.Context, catalogueworker.Config) (catalogueLifecycle, error) {
			return newHeldCatalogue(), nil
		}
		a, err := NewApplication(c)
		if err != nil {
			t.Fatal("confirmation failure leaked state", err)
		}
		a.Close()
	}
}

type catalogueWithIssue struct {
	*heldCatalogue
	issue error
}

func (w catalogueWithIssue) LastError() error { return w.issue }
func TestCatalogueStatusSeparatesFailedRefreshFromTerminalRegistration(t *testing.T) {
	for _, issue := range []error{catalogueworker.ErrCollection, catalogueworker.ErrPublication, catalogueworker.ErrUncertain, catalogueworker.ErrIdentity, catalogueworker.ErrOwnership, catalogueworker.ErrUnsupported} {
		c := &applicationCatalogue{worker: catalogueWithIssue{newHeldCatalogue(), issue}, started: true}
		p := c.Status()
		terminal := errors.Is(issue, catalogueworker.ErrIdentity) || errors.Is(issue, catalogueworker.ErrOwnership) || errors.Is(issue, catalogueworker.ErrUnsupported)
		expected := "catalogue-refresh-failed"
		if terminal {
			expected = "catalogue-unavailable"
		}
		if p.RefreshAvailable == terminal || p.Reason == nil || *p.Reason != expected {
			t.Fatal("unsafe worker status", p)
		}
	}
}

// Only the authored temporary catalogue uses native identity. The workspace
// root remains synthetic and no project, installed state or home is read.
type applicationCatalogueProof struct {
	setupstore.Platform
	directory string
}

func (p applicationCatalogueProof) UID() uint32 { return uint32(os.Getuid()) }
func (p applicationCatalogueProof) Inspect(s string) (setupstore.Proof, error) {
	if s == p.directory {
		return setupstore.SystemPlatform().Inspect(s)
	}
	proof, err := p.Platform.Inspect(s)
	proof.UID = p.UID()
	return proof, err
}
func prepareApplicationCatalogue(t *testing.T, c *ApplicationConfig) {
	t.Helper()
	if _, err := os.Stat(c.Work.Directory); err != nil {
		t.Fatal(err)
	}
}

func TestApplicationReaderRefusesReplacementBeforeWorkerChecks(t *testing.T) {
	for _, thumbnail := range []bool{false, true} {
		t.Run(map[bool]string{false: "view", true: "thumbnail"}[thumbnail], func(t *testing.T) {
			c := catalogueApplicationConfig(t)
			prepareApplicationCatalogue(t, &c)
			original := work.New(work.Config{Fixture: "healthy"}).View().Directory
			file := filepath.Join(c.Work.Directory, "directory.json")
			if err := os.WriteFile(file, original, 0600); err != nil {
				t.Fatal(err)
			}
			worker := newHeldCatalogue()
			c.openCatalogue = func(context.Context, catalogueworker.Config) (catalogueLifecycle, error) { return worker, nil }
			a, err := NewApplication(c)
			if err != nil {
				t.Fatal(err)
			}
			noObservationScheduler(a)
			ctx, cancel := context.WithCancel(t.Context())
			ran := make(chan error, 1)
			go func() { ran <- a.Run(ctx) }()
			awaitCatalogue(t, worker.started)
			defer func() {
				cancel()
				close(worker.release)
				select {
				case <-ran:
				case <-time.After(3 * time.Second):
					t.Error("application did not join")
				}
				a.Close()
			}()
			if first := a.Work.View(); first.Status != "ok" || !bytes.Equal(first.Directory, original) {
				t.Fatal("initial registered projection invalid")
			}
			if err := os.Rename(c.Work.Directory, c.Work.Directory+"-old"); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(c.Work.Directory, 0700); err != nil {
				t.Fatal(err)
			}
			replacement := bytes.Replace(original, []byte(`"name"`), []byte(`"unregistered_name"`), 1)
			if err := os.WriteFile(file, replacement, 0600); err != nil {
				t.Fatal(err)
			}
			if thumbnail {
				if _, _, ok := a.Work.Thumbnail("cover.png"); ok {
					t.Fatal("unregistered thumbnail served")
				}
			}
			got := a.Work.View()
			if !bytes.Equal(got.Directory, original) || got.Connection.State != "offline" || got.Provider.RefreshAvailable {
				t.Fatal("unregistered directory served or reported connected", got.Provider, got.Connection)
			}
			if a.catalogue.Status().RefreshAvailable || a.catalogue.Refresh() == nil || worker.refreshes.Load() != 0 {
				t.Fatal("reader drift did not refuse refresh independently of worker timing")
			}
			awaitCatalogue(t, worker.canceled)
			select {
			case <-worker.done:
				t.Fatal("test worker should still be held until release")
			default:
			}

			// Returning the original inode and an apparently healthy worker cannot
			// undo the reader's terminal registration refusal.
			if err := os.RemoveAll(c.Work.Directory); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(c.Work.Directory+"-old", c.Work.Directory); err != nil {
				t.Fatal(err)
			}
			if got := a.Work.View(); got.Provider.RefreshAvailable || !bytes.Equal(got.Directory, original) {
				t.Fatal("reader silently recovered")
			}
		})
	}
}

// Candidate roots are synthetic. Only the registered catalogue below the
// test's private temporary state is inspected through the native bridge.
type bindingCataloguePlatform struct {
	setupstore.Platform
	root string
}

func (p bindingCataloguePlatform) Inspect(s string) (setupstore.Proof, error) {
	for i, name := range []string{"project", "next"} {
		if s == p.root+"/"+name {
			proof, err := p.Platform.Inspect(p.root)
			proof.Inode += uint64(i + 1)
			return proof, err
		}
	}
	return p.Platform.Inspect(s)
}
func (p bindingCataloguePlatform) InspectMarkers(path string) (setupstore.Proof, bool, bool, error) {
	proof, err := p.Inspect(path)
	return proof, false, false, err
}
func (p bindingCataloguePlatform) List(s string, expected setupstore.Evidence, _ int) ([]setupstore.Child, bool, error) {
	proof, err := p.Platform.Inspect(s)
	if err != nil || proof.Evidence() != expected {
		return nil, false, setupstore.ErrChanged
	}
	if s != p.root {
		return []setupstore.Child{}, false, nil
	}
	children := []setupstore.Child{}
	for i, name := range []string{"project", "next"} {
		children = append(children, setupstore.Child{Name: name, Kind: setupstore.ChildDirectory, UID: proof.UID, Device: proof.Device, Inode: proof.Inode + uint64(i+1), Birth: proof.Birth, Git: true})
	}
	return children, false, nil
}

type reportedCatalogueIssue struct {
	*heldCatalogue
	mu    sync.Mutex
	issue error
}

func (w *reportedCatalogueIssue) LastError() error     { w.mu.Lock(); defer w.mu.Unlock(); return w.issue }
func (w *reportedCatalogueIssue) setIssue(issue error) { w.mu.Lock(); w.issue = issue; w.mu.Unlock() }

func setupBindingStateHTTP(t *testing.T, a *Application, id string) string {
	t.Helper()
	token, err := os.ReadFile(a.TokenFile)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", a.URL+setupPath, nil)
	r.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	w := httptest.NewRecorder()
	a.server.Handler.ServeHTTP(w, r)
	var response setupResponse
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil || response.Setup == nil {
		t.Fatal("setup response failed", w.Code)
	}
	for _, b := range response.Setup.Bindings {
		if b.BindingID == id {
			return b.State
		}
	}
	t.Fatal("setup omitted authored binding")
	return ""
}

func TestCatalogueRefusalStaysUnavailableToSetupAndAssociationAfterRestoration(t *testing.T) {
	c := catalogueApplicationConfig(t)
	prepareApplicationCatalogue(t, &c)
	originalConfig := c.setupConfig
	c.setupConfig = func(cfg setupstore.Config) setupstore.Config {
		cfg = originalConfig(cfg)
		cfg.Platform = bindingCataloguePlatform{Platform: cfg.Platform, root: c.WorkspaceRoot}
		return cfg
	}
	// Seed exactly one private binding and two projection rows, all synthetic.
	file := filepath.Join(c.StateDirectory, "setup.json")
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Version  int              `json:"version"`
		HostID   string           `json:"hostId"`
		Revision uint64           `json:"revision"`
		Setup    setupstore.Setup `json:"setup"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	bindingID, err := setupstore.NewID(setupstore.PrefixBinding)
	if err != nil {
		t.Fatal(err)
	}
	rootID := doc.Setup.Workspace.Root.RootID
	childEvidence := doc.Setup.Workspace.Root.Evidence
	childEvidence.Inode++
	projectID := "bound"
	doc.Setup.Bindings = []setupstore.Binding{{BindingID: bindingID, ProducerID: *doc.Setup.Provider.ProducerID, RecordKey: "project:bound", ProjectID: &projectID, Path: c.WorkspaceRoot + "/project", Evidence: childEvidence, RegisteredAt: doc.Setup.Workspace.Root.RegisteredAt}}
	raw, err = json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
	var projection map[string]any
	if err := json.Unmarshal(work.New(work.Config{Fixture: "healthy"}).View().Directory, &projection); err != nil {
		t.Fatal(err)
	}
	first := projection["projects"].([]any)[0].(map[string]any)
	first["id"], first["record_key"], first["repository"], first["collection"] = "bound", "project:bound", c.WorkspaceRoot+"/project", "personal"
	next := map[string]any{}
	for k, v := range first {
		next[k] = v
	}
	next["id"], next["record_key"], next["repository"], next["name"] = "next", "project:next", c.WorkspaceRoot+"/next", "Next"
	projection["projects"] = []any{first, next}
	saved, err := json.Marshal(projection)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.Work.Directory, "directory.json"), saved, 0600); err != nil {
		t.Fatal(err)
	}
	worker := &reportedCatalogueIssue{heldCatalogue: newHeldCatalogue()}
	c.openCatalogue = func(context.Context, catalogueworker.Config) (catalogueLifecycle, error) { return worker, nil }
	a, err := NewApplication(c)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { close(worker.release); a.Close() }()
	a.catalogue.Start(t.Context())
	awaitCatalogue(t, worker.started)
	store := a.Setup.Store
	available := catalogueRecords(a.Work)()
	if !available.Available || len(available.Rows) != 2 || setupBindingStateHTTP(t, a, bindingID) != setupstore.StateResolved {
		t.Fatal("initial registered rows unavailable")
	}
	candidate, err := store.Resolve(rootID, "project")
	if err != nil || candidate.Record == nil {
		t.Fatal("initial candidate association unavailable", err)
	}
	// Ordinary collection/publication failures retain registration. They must
	// not alter the adapter version for unchanged projection bytes or block the
	// existing registration/reassociation consumers.
	for _, issue := range []error{catalogueworker.ErrCollection, catalogueworker.ErrPublication, catalogueworker.ErrUncertain} {
		worker.setIssue(issue)
		got := catalogueRecords(a.Work)()
		if !got.Available || got.Version != available.Version || setupBindingStateHTTP(t, a, bindingID) != setupstore.StateResolved || store.LegacyRecords(store.View()) {
			t.Fatal("transient failure invalidated registered rows", issue)
		}
		result, err := store.RegisterRecords(store.View().Revision, rootID, []string{"project:bound"})
		if err != nil || len(result.Skipped) != 1 || result.Skipped[0].Reason != setupstore.SkipAlreadyBound {
			t.Fatal("transient failure blocked record registration", err)
		}
		result, err = store.RegisterCheckouts(store.View().Revision, rootID, []string{candidate.CandidateID})
		if err != nil || len(result.Skipped) != 1 || result.Skipped[0].Reason != setupstore.SkipAlreadyBound {
			t.Fatal("transient failure blocked checkout registration", err)
		}
		if _, _, err := store.Reassociate(store.View().Revision, bindingID, rootID, candidate.CandidateID); err != nil {
			t.Fatal("transient failure blocked reassociation", err)
		}
	}
	worker.setIssue(nil)
	// A published failed attempt is also still the registered producer's valid
	// last-good projection. It affects freshness, not binding availability.
	var failedProjection map[string]any
	if err := json.Unmarshal(saved, &failedProjection); err != nil {
		t.Fatal(err)
	}
	failedProjection["last_attempt"] = map[string]any{"success": false}
	failed, err := json.Marshal(failedProjection)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.Work.Directory, "directory.json"), failed, 0600); err != nil {
		t.Fatal(err)
	}
	if got := a.Work.View(); got.Connection.State != "offline" || !got.Provider.RefreshAvailable {
		t.Fatal("failed-attempt fixture not represented")
	}
	if got := catalogueRecords(a.Work)(); !got.Available || setupBindingStateHTTP(t, a, bindingID) != setupstore.StateResolved {
		t.Fatal("failed attempt invalidated registered rows")
	}
	if err := os.WriteFile(filepath.Join(c.Work.Directory, "directory.json"), saved, 0600); err != nil {
		t.Fatal(err)
	}
	if got := catalogueRecords(a.Work)(); !got.Available || got.Version != available.Version {
		t.Fatal("safe projection recovery lost registration")
	}
	before := store.View()
	persisted, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(c.Work.Directory, c.Work.Directory+"-held"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(c.Work.Directory, 0700); err != nil {
		t.Fatal(err)
	}
	if a.Work.View().Provider.RefreshAvailable {
		t.Fatal("replacement not refused")
	}
	awaitCatalogue(t, worker.canceled)
	refused := catalogueRecords(a.Work)()
	if refused.Available || refused.Version == available.Version || setupBindingStateHTTP(t, a, bindingID) != setupstore.StateUnresolved {
		t.Fatal("terminal refusal did not reach setup records")
	}
	if err := os.Remove(c.Work.Directory); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(c.Work.Directory+"-held", c.Work.Directory); err != nil {
		t.Fatal(err)
	}
	restored := catalogueRecords(a.Work)()
	if restored.Available || restored.Version != refused.Version || setupBindingStateHTTP(t, a, bindingID) != setupstore.StateUnresolved {
		t.Fatal("pathname restoration re-adopted refused rows")
	}
	view := a.Work.View()
	if view.Status != "ok" || !bytes.Equal(view.Directory, saved) || view.Provider.RefreshAvailable {
		t.Fatal("last-good display was lost or registration recovered")
	}
	if store.LegacyRecords(store.View()) {
		t.Fatal("refused rows offered organization migration")
	}
	// List and Resolve can still issue directory candidates, but must attach
	// no refused catalogue record. Both registration paths and reassociation
	// refuse the retained rows and write no replacement binding.
	nextCandidate, err := store.Resolve(rootID, "next")
	if err != nil || nextCandidate.Record != nil {
		t.Fatal("Resolve attached refused row", err)
	}
	listing, err := store.List(rootID, nil, nil)
	if err != nil || len(listing.Entries) != 2 {
		t.Fatal("synthetic listing unavailable", err)
	}
	for _, entry := range listing.Entries {
		if entry.Record != nil {
			t.Fatal("List attached refused row")
		}
	}
	result, err := store.RegisterCheckouts(before.Revision, rootID, []string{nextCandidate.CandidateID})
	if err != nil || len(result.Registered) != 0 || len(result.Skipped) != 1 || result.Skipped[0].Reason != setupstore.SkipRecordAbsent {
		t.Fatal("refused rows registered a checkout", err)
	}
	result, err = store.RegisterRecords(before.Revision, rootID, []string{"project:next"})
	if err != nil || len(result.Registered) != 0 || len(result.Skipped) != 1 || result.Skipped[0].Reason != setupstore.SkipRecordAbsent {
		t.Fatal("refused rows registered a record", err)
	}
	if _, _, err := store.Reassociate(before.Revision, bindingID, rootID, nextCandidate.CandidateID); !errors.Is(err, setupstore.ErrRecordAbsent) {
		t.Fatal("refused rows reassociated a binding", err)
	}
	after, err := os.ReadFile(file)
	if err != nil || !bytes.Equal(after, persisted) || store.View().Revision != before.Revision {
		t.Fatal("refusal consumers changed saved setup")
	}
}

func TestApplicationFrozenCapsulesOverrideAppliedAndIgnoreNewerDesired(t *testing.T) {
	aConfig := catalogueApplicationConfig(t)
	aConfig.openCatalogue = func(context.Context, catalogueworker.Config) (catalogueLifecycle, error) {
		return newHeldCatalogue(), nil
	}
	a, err := NewApplication(aConfig)
	if err != nil {
		t.Fatal(err)
	}
	host := a.Store.Snapshot().Host.ID
	original := a.selection.Registration()
	// Stage a new bundled producer/root using authored identity, without any
	// metadata authoring or running collection. A and B retain separate children.
	nextRoot := filepath.Join(filepath.Dir(aConfig.WorkspaceRoot), "workspace-b")
	if err = os.Mkdir(nextRoot, 0700); err != nil {
		t.Fatal(err)
	}
	nativeProof, err := setupstore.SystemPlatform().Inspect(nextRoot)
	if err != nil {
		t.Fatal(err)
	}
	rootID, err := setupstore.NewID(setupstore.PrefixRoot)
	if err != nil {
		t.Fatal(err)
	}
	producer, err := setupstore.NewID(setupstore.PrefixProducer)
	if err != nil {
		t.Fatal(err)
	}
	root := setupstore.Root{RootID: rootID, Path: nextRoot, Evidence: nativeProof.Evidence(), RegisteredAt: "2026-10-16T00:00:00Z"}
	desired := setupstore.Provider{Mode: setupstore.ModeBundled, ProducerID: &producer, RootID: &rootID, StagedAt: root.RegisteredAt}
	// The mutation mechanism is deliberately bypassed only to author an operator
	// input fixture, then both real startup and strict setup decode consume it.
	v := a.Setup.Store.View()
	a.Close()
	v.Setup.Provider = &desired
	v.Setup.Workspace.Root = &root
	title := "newer desired workspace"
	v.Setup.Workspace.Title = &title
	data, err := json.Marshal(map[string]any{"version": 1, "hostId": host, "revision": v.Revision + 1, "setup": v.Setup})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(aConfig.StateDirectory, "setup.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	selected, _, err := catalogueprovider.Prepare(t.Context(), catalogueprovider.Expectations{HostID: host, StateDirectory: aConfig.StateDirectory, ProducerID: producer}, desired, &root, aConfig.catalogueDependencies)
	if err != nil {
		t.Fatal(err)
	}
	bRegistration := selected.Registration()
	selected.Close()
	// Login/start A while newer desired B is pending. No mutable B value can
	// change its argv selection or recorded root/child incarnation.
	a, err = NewApplication(aConfig)
	if err != nil {
		t.Fatal(err)
	}
	if a.selection.Registration().ProducerID != original.ProducerID || *a.Setup.Store.View().Setup.Provider.ProducerID != producer || !a.registrationConfirmed {
		t.Fatal("A followed mutable desired B")
	}
	a.Close()
	bConfig := aConfig
	bConfig.CatalogueProducer = producer
	bConfig.WorkspaceRoot = nextRoot
	bConfig.Work = &work.Config{Directory: bRegistration.CatalogueDirectory}
	b, err := NewApplication(bConfig)
	if err != nil {
		t.Fatal(err)
	}
	if *b.Setup.Store.View().Setup.AppliedProvider.ProducerID != producer {
		t.Fatal("valid old A overrode selected B")
	}
	b.Close()
	// Rollback reopens A's retained capsule without moving bytes, while B stays
	// desired. No collector has run in either application.
	a, err = NewApplication(aConfig)
	if err != nil {
		t.Fatal(err)
	}
	if *a.Setup.Store.View().Setup.AppliedProvider.ProducerID != original.ProducerID || *a.Setup.Store.View().Setup.Provider.ProducerID != producer || *a.Setup.Store.View().Setup.Workspace.Title != title {
		t.Fatal("rollback changed pending B")
	}
	a.Close()
}
func TestApplicationExplicitExternalAndSourceFreeNone(t *testing.T) {
	c := catalogueApplicationConfig(t)
	seed, err := NewApplication(ApplicationConfig{StateDirectory: c.StateDirectory, Fixture: "healthy", Assets: c.Assets})
	if err != nil {
		t.Fatal(err)
	}
	host := seed.Store.Snapshot().Host.ID
	seed.Close()
	external := filepath.Join(filepath.Dir(c.StateDirectory), "external")
	if err = os.Mkdir(external, 0700); err != nil {
		t.Fatal(err)
	}
	proof, err := setupstore.SystemPlatform().Inspect(external)
	if err != nil {
		t.Fatal(err)
	}
	id, err := setupstore.NewID(setupstore.PrefixProducer)
	if err != nil {
		t.Fatal(err)
	}
	e := proof.Evidence()
	desired := setupstore.Provider{Mode: setupstore.ModeExternal, ProducerID: &id, CatalogueDirectory: &external, CatalogueEvidence: &e}
	selected, _, err := catalogueprovider.Prepare(t.Context(), catalogueprovider.Expectations{HostID: host, StateDirectory: c.StateDirectory, ProducerID: id}, desired, nil, catalogueprovider.FilesystemDependencies{})
	if err != nil {
		t.Fatal(err)
	}
	selected.Close()
	c.CatalogueMode = setupstore.ModeExternal
	c.CatalogueProducer = id
	c.WorkspaceRoot = ""
	c.Work = &work.Config{Directory: external}
	c.openCatalogue = func(context.Context, catalogueworker.Config) (catalogueLifecycle, error) {
		t.Fatal("external/none opened worker")
		return nil, nil
	}
	a, err := NewApplication(c)
	if err != nil {
		t.Fatal(err)
	}
	if a.selection == nil || !a.registrationConfirmed || a.catalogue != nil || *a.Setup.Store.View().Setup.AppliedProvider.ProducerID != id {
		t.Fatal("external failed frozen confirmation")
	}
	a.Close()
	c.CatalogueProducer = ""
	legacy, err := NewApplication(c)
	if err != nil {
		t.Fatal(err)
	}
	if legacy.selection != nil || legacy.registrationConfirmed {
		t.Fatal("legacy external manufactured frozen proof")
	}
	legacy.Close()
	c.CatalogueMode = setupstore.ModeNone
	c.Work = nil
	none, err := NewApplication(c)
	if err != nil {
		t.Fatal(err)
	}
	if none.selection != nil || !none.registrationConfirmed || none.Setup.Store.View().Setup.AppliedProvider.ProducerID != nil || none.Setup.Store.View().Setup.Provider.Mode != setupstore.ModeBundled {
		t.Fatal("none followed desired producer")
	}
	none.Close()
}
func TestApplicationFrozenReplacementAndMissingCapsuleRefuseBeforeWorker(t *testing.T) {
	for _, kind := range []string{"root", "catalogue", "capsule", "missing"} {
		t.Run(kind, func(t *testing.T) {
			c := catalogueApplicationConfig(t)
			var target string
			switch kind {
			case "root":
				target = c.WorkspaceRoot
			case "catalogue":
				target = c.Work.Directory
			case "capsule", "missing":
				target = filepath.Dir(c.Work.Directory)
			}
			if err := os.Rename(target, target+"-old"); err != nil {
				t.Fatal(err)
			}
			if kind != "missing" {
				if err := os.Mkdir(target, 0700); err != nil {
					t.Fatal(err)
				}
			}
			c.openCatalogue = func(context.Context, catalogueworker.Config) (catalogueLifecycle, error) {
				t.Fatal("unproved selection opened worker")
				return nil, nil
			}
			if a, err := NewApplication(c); err == nil {
				a.Close()
				t.Fatal("replacement selected")
			}
			if kind == "missing" {
				if _, err := os.Lstat(target); !os.IsNotExist(err) {
					t.Fatal("startup provisioned missing capsule")
				}
			}
		})
	}
}

func TestApplicationSourceAuthorityUsesHeldSelectionAndIgnoresCollectionSuccess(t *testing.T) {
	f := newSourceAPIApp(t, false)
	// A transient collection error and absent projection do not imply loss of
	// the owned worker or invent a successful collection. No Refresh is called.
	f.worker.lastIssue = errors.New("synthetic refresh failed")
	authority, err := f.app.sourceAuthority(t.Context())
	if err != nil || !authority.Confirmed || !authority.WorkerOwned || authority.ProducerID != f.config.CatalogueProducer || authority.Mode != setupstore.ModeBundled || !work.ValidContext(authority.Context) {
		t.Fatal(authority, err)
	}
	if view := f.app.Work.View(); view.Status == "ok" {
		t.Fatal("fixture invented a successful collection")
	}
	// Strict invalid requests must never enter selection/native source proof.
	calls := f.reader.calls.Load()
	w, b := sourceAppDo(t, f.app, setupSourcePreviewPath, map[string]any{"rootId": f.request.RootID, "candidateId": f.request.CandidateID, "project": map[string]any{"name": "incomplete"}, "fleet": nil}, nil)
	if w.Code != 400 || b["error"] != "bad-request" || f.reader.calls.Load() != calls {
		t.Fatal(w.Code, b, "invalid shape reached native authority")
	}
	// Root replacement is a private choice, not a change to the frozen runtime.
	// The newly registered root cannot inherit that runtime's write authority.
	nested := filepath.Join(f.physical, "example", "nested")
	if err = os.Mkdir(nested, 0755); err != nil {
		t.Fatal(err)
	}
	root := f.app.Setup.Store.View().Setup.Workspace.Root
	view, err := f.app.Setup.Store.RegisterRoot(f.app.Setup.Store.View().Revision, f.logical+"/example", f.logical+"/example", &root.RootID)
	if err != nil {
		t.Fatal(err)
	}
	newRoot := view.Setup.Workspace.Root.RootID
	candidate, err := f.app.Setup.Store.Resolve(newRoot, "nested")
	if err != nil {
		t.Fatal(err)
	}
	w, b = sourceAppDo(t, f.app, setupSourcePreviewPath, setupstore.SourceRequest{RootID: newRoot, CandidateID: candidate.CandidateID, Fleet: sourceFleetFields()}, nil)
	if w.Code != 503 || b["error"] != "source-unavailable" {
		t.Fatal("new desired root inherited applied authority", w.Code, b)
	}
}

func TestApplicationSourceApplySelectionLossConsumesWithoutPublication(t *testing.T) {
	f := newSourceAPIApp(t, false)
	id := f.preview(t)
	capsule := filepath.Join(f.config.StateDirectory, "catalogue-providers", f.config.CatalogueProducer, "registration.json")
	if err := os.Remove(capsule); err != nil {
		t.Fatal(err)
	}
	w, b := sourceAppDo(t, f.app, setupSourceApplyPath, map[string]any{"previewId": id}, nil)
	if w.Code != 409 || b["error"] != "preview-drift" {
		t.Fatal(w.Code, b)
	}
	w, b = sourceAppDo(t, f.app, setupSourceApplyPath, map[string]any{"previewId": id}, nil)
	if w.Code != 410 || b["error"] != "preview-expired" {
		t.Fatal(w.Code, b)
	}
	if _, err := os.Stat(filepath.Join(f.physical, "example", "PROJECT.yml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("selection loss published", err)
	}
}

func TestApplicationSourceCancellationDoesNotLatchRegistrationLoss(t *testing.T) {
	for _, where := range []string{"binding", "capsule"} {
		t.Run(where, func(t *testing.T) {
			f := newSourceAPIApp(t, false)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var once sync.Once
			trigger := func(context.Context) { once.Do(cancel) }
			if where == "binding" {
				f.reader.hook = trigger
			} else {
				f.reader.entriesHook = trigger
			}
			if _, err := f.app.sourceAuthority(ctx); !errors.Is(err, setupstore.ErrSourceUnavailable) {
				t.Fatal(err)
			}
			f.reader.hook = nil
			f.reader.entriesHook = nil
			if authority, err := f.app.sourceAuthority(t.Context()); err != nil || !authority.WorkerOwned {
				t.Fatal("request cancellation latched registration loss", authority, err)
			}
		})
	}
}

func TestApplicationSourceUncancelledEnumerationLossRemainsSticky(t *testing.T) {
	f := newSourceAPIApp(t, false)
	f.reader.entriesFail = true
	if _, err := f.app.sourceAuthority(t.Context()); !errors.Is(err, setupstore.ErrSourceUnavailable) {
		t.Fatal(err)
	}
	f.reader.entriesFail = false
	if authority, err := f.app.sourceAuthority(t.Context()); err == nil || authority.WorkerOwned {
		t.Fatal("uncancelled failure reset held proof", authority, err)
	}
}
