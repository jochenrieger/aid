package api

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jochenrieger/aid/internal/adapters"
	"github.com/jochenrieger/aid/internal/artifacts"
	"github.com/jochenrieger/aid/internal/buildinfo"
	"github.com/jochenrieger/aid/internal/catalogueprovider"
	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/control"
	"github.com/jochenrieger/aid/internal/covers"
	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/platform"
	"github.com/jochenrieger/aid/internal/privatestore"
	"github.com/jochenrieger/aid/internal/servicesettings"
	"github.com/jochenrieger/aid/internal/setupstore"
	"github.com/jochenrieger/aid/internal/state"
	"github.com/jochenrieger/aid/internal/work"
	"github.com/jochenrieger/aid/internal/workorg"
	"github.com/jochenrieger/aid/internal/workprefs"
)

type ApplicationConfig struct {
	Port           int
	Listener       net.Listener // Optional pre-bound IPv4 loopback socket for this exact port.
	StateDirectory string
	TokenFile      string
	Fixture        string
	TailscalePath  string
	Assets         fs.FS
	// History is "on" or "off"; empty means on. Off neither reads nor writes
	// the retained-history ledger and leaves an existing file untouched.
	History string
	// Artifacts configures service paths for the live development preview and
	// test fixtures. HTTP callers cannot supply these paths or commands.
	Artifacts *artifacts.Config
	// Work names the catalogue state directory whose saved projection the
	// Work area reads. Nil leaves Work unconfigured. HTTP callers cannot
	// supply it. Fixture always overrides it and opens no file.
	Work *work.Config
	// CatalogueMode is the parsed running provider mode, independently of the
	// projection reader. Empty preserves legacy directory-based selection.
	CatalogueMode     string
	CatalogueProducer string
	WorkspaceRoot     string
	// Synthetic local lifecycle seams. Fixtures never call these seams.
	setupConfig           func(setupstore.Config) setupstore.Config
	openCatalogue         catalogueOpener
	openSetup             func(string, setupstore.Config) *setupstore.Store
	catalogueDependencies catalogueprovider.FilesystemDependencies
	// Controls replaces the client of the control supervisor, for synthetic
	// tests only. HTTP callers cannot supply it. Fixture always overrides it
	// with in-memory synthetic controls and opens no socket.
	Controls control.Provider
	// opening runs just before the ledger opens. Only tests set it.
	opening func()
}

// Application is the reusable foreground startup boundary for the CLI and a
// later in-process verify-live helper. Metrics are never public HTTP endpoints.
type Application struct {
	Store *collect.Store
	// History is the retained-history ledger. It is always set: a disabled or
	// unusable ledger serves its reason.
	History *collect.Ledger
	// Names is the store of saved names. It is always set: an unusable store
	// serves its reason, and fixture mode keeps its names in memory.
	Names     *names.Store
	Artifacts *artifacts.Service
	// Work is always set: without a catalogue directory it serves that state.
	Work *work.Service
	// Covers is always set: AID's own project thumbnails. An unusable index
	// serves its reason, and fixture mode keeps them in memory, starts no
	// browser and answers a capture with a synthetic picture.
	Covers *covers.Service
	// WorkPreferences is the store of Work's favourites, their order, the list
	// form and the opening tab. It is always set: an unusable store serves its
	// reason, and fixture mode keeps the preferences in memory.
	WorkPreferences *workprefs.Store
	// ServicesSettings is the store of Services source toggles and preferred
	// container runtime. It is always set; fixture mode keeps it in memory.
	ServicesSettings *servicesettings.Store
	// Setup holds the private setup choices and the personal Work
	// organization. Both stores are always set: an unusable file serves its
	// reason, and fixture mode keeps them in memory and proves no directory.
	Setup *Setup
	// Controls is always set: the read-only client of the control supervisor,
	// which answers as unavailable while none runs, or the fixture's
	// synthetic controls. The application never starts a supervisor.
	Controls              control.Provider
	URL                   string
	TokenFile             string
	runner                *collect.Runner
	scheduler             *collect.Scheduler
	server                *http.Server
	sessions              *authStore
	listener              net.Listener
	state                 *state.State
	appConfig             ApplicationConfig
	dynamicAllowed        bool
	activateMu            sync.Mutex
	workMu                sync.RWMutex
	workerCtx             context.Context
	workerCancel          context.CancelFunc
	bgWG                  sync.WaitGroup
	catalogue             *applicationCatalogue
	selection             *catalogueprovider.Selection
	registrationConfirmed bool
	running               setupstore.Running
	closed                atomic.Bool
	closeOnce             sync.Once
	started               atomic.Bool
	// releasing runs in Close after the ledger, the names store and the store
	// of Work's preferences have closed and before the instance lock is
	// released. Only tests set it.
	releasing func()
}
type Metrics struct {
	Commands  collect.RunnerMetrics
	Parent    collect.ParentMetrics
	Scheduler collect.SchedulerMetrics
}

func (a *Application) Metrics() Metrics {
	return Metrics{Commands: a.runner.Metrics(), Parent: collect.ReadParentMetrics(), Scheduler: a.scheduler.Metrics()}
}

func NewApplication(config ApplicationConfig) (*Application, error) {
	if config.Fixture == "" && !platform.Supported() {
		return nil, errors.New("live collection is unsupported on this platform; use --fixture")
	}
	if config.Port < 0 || config.Port > 65535 {
		return nil, errors.New("port must be between 0 and 65535")
	}
	if config.Assets == nil {
		return nil, errors.New("public assets are required")
	}
	if config.Fixture != "" {
		valid := false
		for _, name := range collect.FixtureNames {
			if config.Fixture == name {
				valid = true
			}
		}
		if !valid {
			return nil, errors.New("unknown fixture preset")
		}
	}
	if config.History != "" && config.History != "on" && config.History != "off" {
		return nil, errors.New("history must be on or off")
	}
	if config.StateDirectory == "" {
		var err error
		config.StateDirectory, err = state.DefaultDirectory()
		if err != nil {
			return nil, errors.New("private state directory unavailable")
		}
	}
	running, err := applicationRunning(config)
	if err != nil {
		return nil, err
	}
	private, err := state.Open(config.StateDirectory, config.TokenFile)
	if err != nil {
		return nil, err
	}
	workerCtx, workerCancel := context.WithCancel(context.Background())
	a := &Application{state: private, appConfig: config, workerCtx: workerCtx, workerCancel: workerCancel, TokenFile: private.TokenFile, runner: collect.NewRunner()}
	ok := false
	defer func() {
		if !ok {
			a.Close()
		}
	}()
	clock := collect.NewSystemClock()
	now := clock.Now().Wall.UTC()
	host := model.Host{ID: private.HostID, OS: runtime.GOOS, Architecture: runtime.GOARCH, CollectorVersion: model.CollectorVersion, BootIDReason: model.Pointer("not-yet-observed")}
	var instance [16]byte
	if _, err = rand.Read(instance[:]); err != nil {
		return nil, errors.New("randomness-unavailable")
	}
	instanceID := base64.RawURLEncoding.EncodeToString(instance[:])
	selection := func(ctx context.Context, expectedScope string) collect.DefinitionSelection {
		if a.Store == nil {
			return collect.DefinitionSelection{}
		}
		return a.Store.LaunchdSelection(ctx, func() time.Time { return clock.Now().Wall.UTC() }, expectedScope)
	}
	mode := "live"
	var sources []collect.Source
	var correlate collect.Correlator
	var corrDeps []string
	if config.Fixture != "" {
		mode = "fixture"
		host.BootID = model.Pointer("fixture-boot")
		host.BootIDReason = nil
		sources, err = collect.FixtureSources(config.Fixture, host, private.Identity, now, clock)
		if err != nil {
			return nil, err
		}
		correlate = collect.FixtureCorrelator(private.Identity)
		corrDeps = collect.FixtureCorrelationDependencies
	} else {
		correlate = collect.NewCorrelator(private.Identity)
		corrDeps = collect.LiveCorrelationDependencies
		sources = []collect.Source{platform.NativeSource(platform.Config{Inspector: platform.SystemInspector(), Identity: private.Identity, Host: host})}
		// The DDEV observer needs the home directory and a way to identify the
		// engine socket's listener; without either it is a disabled source.
		home, _ := os.UserHomeDir()
		peers, reason := platform.SystemPeerInspector()
		runtimePref := func() string {
			if a.ServicesSettings == nil {
				return "auto"
			}
			return a.ServicesSettings.ContainerRuntime()
		}
		ddev := &adapters.DDEVConfig{Identity: private.Identity, Home: home, UID: os.Getuid(), Peers: peers, PeersReason: reason, RuntimePreference: runtimePref}
		// The Serve configuration comes from the Tailscale application's local
		// API (App Store or standalone) or a local tailscaled Unix socket, else
		// from the tailscale command.
		services, _ := platform.SystemServiceInspector()
		local := &adapters.LocalServeConfig{UID: os.Getuid(), Services: services, Peers: peers, ProbeUnixSockets: true}
		sources = append(sources, adapters.Sources(adapters.Config{Runner: a.runner, Identity: private.Identity, Host: host, TailscalePath: config.TailscalePath, DDEV: ddev, TailscaleLocal: local})...)
		sources = append(sources, adapters.ContainersSource(adapters.ContainerConfig{Identity: private.Identity, Home: home, UID: os.Getuid(), Peers: peers, PeersReason: reason, RuntimePreference: runtimePref}))
		sources = append(sources, adapters.LaunchdDefinitionsSource(adapters.LaunchdDefinitionsConfig{Identity: private.Identity, Inspector: platform.NewDefinitionInspector()}))
		runtimeConfig := adapters.LaunchdRuntimeConfig{Inspector: platform.NewSystemLaunchdRuntimeInspector(a.runner), Identity: private.Identity, CollectorInstance: instanceID, Selection: selection}
		sources = append(sources, adapters.LaunchdRuntimeSource(runtimeConfig), adapters.LaunchdDisabledSource(runtimeConfig))
	}
	specs := []collect.SourceSpec{}
	for _, source := range sources {
		specs = append(specs, source.Spec())
	}
	a.Store = collect.NewStore(host, mode, instanceID, specs, now, correlate,
		collect.WithCorrelationCache(corrDeps...),
		collect.WithMaxSnapshotBytes(MaxJSON),
	)
	// The loopback port is bound before the ledger opens, so a start that
	// cannot serve leaves the ledger untouched.
	address := "127.0.0.1:" + strconv.Itoa(config.Port)
	if config.Listener != nil {
		if config.Listener.Addr().Network() != "tcp" || config.Listener.Addr().String() != address {
			return nil, errors.New("pre-bound listener does not match the loopback port")
		}
		a.listener = config.Listener
	} else {
		a.listener, err = net.Listen("tcp4", address)
	}
	if err != nil {
		return nil, errors.New("loopback port unavailable; no alternative port was selected")
	}
	a.URL = "http://" + a.listener.Addr().String()
	if config.opening != nil {
		config.opening()
	}
	// The ledger opens after the state, under its instance lock, and before
	// the first result, so every reducer entry follows the restart markers.
	// Fixture mode keeps it in memory and never opens the file.
	a.History = collect.OpenLedger(collect.LedgerConfig{Directory: config.StateDirectory, HostID: private.HostID, Instance: instanceID, Mode: mode, Disabled: config.History == "off", Clock: clock})
	if a.History.Recording() {
		a.Store.SetHistoryObserver(a.History.Observe)
	}
	// The names store opens under the same instance lock, after the port is
	// bound and before the handler exists. A names file that cannot be used
	// leaves the names unavailable and the dashboard serving. Fixture mode
	// keeps its names in memory and never reads, stats or creates names.json,
	// also when it shares the ordinary state directory.
	if mode == "fixture" {
		a.Names = names.OpenMemory(private.HostID)
	} else {
		a.Names = names.OpenFile(config.StateDirectory, private.HostID)
	}
	// The store of Work's preferences opens after the names store, under the
	// same lock and with the same rules: an unusable file leaves the
	// preferences unavailable and the dashboard serving, and fixture mode
	// never reads, stats or creates work-preferences.json.
	if mode == "fixture" {
		a.WorkPreferences = workprefs.OpenMemory(private.HostID)
		if config.Fixture == "healthy" {
			// Sample favourites, so that Work opens on something to see.
			if _, err := a.WorkPreferences.Save(fixturePreferences(), 0); err != nil {
				return nil, err
			}
		}
		a.ServicesSettings = servicesettings.OpenMemory(private.HostID)
	} else {
		a.WorkPreferences = workprefs.OpenFile(config.StateDirectory, private.HostID)
		a.ServicesSettings = servicesettings.OpenFile(config.StateDirectory, private.HostID)
	}
	artifactConfig := artifacts.Config{}
	if config.Artifacts != nil {
		artifactConfig = *config.Artifacts
	}
	artifactConfig.Fixture = config.Fixture
	if artifactConfig.WorkspaceRoots == nil {
		artifactConfig.WorkspaceRoots = func() []string {
			if a.Setup == nil || a.Setup.Store == nil {
				return nil
			}
			view := a.Setup.Store.View()
			if !view.Available || view.Setup == nil {
				return nil
			}
			all := view.Setup.Workspace.AllRoots()
			roots := make([]string, 0, len(all))
			for _, r := range all {
				if r.Path != "" {
					roots = append(roots, r.Path)
				}
			}
			return roots
		}
	}
	a.Artifacts = artifacts.New(artifactConfig)
	workConfig := work.Config{}
	if config.Work != nil {
		workConfig = *config.Work
	}
	workConfig.Fixture = config.Fixture
	a.running = running
	if mode == "fixture" {
		workConfig.FixtureContext = fixtureSourceContext
	}
	// Setup opens under the instance lock. Parsed topology is separate from
	// the read-only Work directory. Bundled collection additionally requires
	// durable applied registration and current directory proof.
	setupConfig := setupstore.Config{HostID: private.HostID, Records: func() setupstore.Records { return a.catalogueRecords() }, Running: running}
	a.Setup = &Setup{}
	if mode == "fixture" {
		a.Setup.Store, a.Setup.Organization = setupstore.OpenMemory(setupConfig), workorg.OpenMemory(private.HostID)
	} else {
		if config.setupConfig != nil {
			setupConfig = config.setupConfig(setupConfig)
		} else {
			setupConfig.Platform, setupConfig.Policy = setupstore.SystemPlatform(), setupPolicy(config.StateDirectory)
		}
		openSetup := config.openSetup
		if openSetup == nil {
			openSetup = setupstore.OpenFile
		}
		a.Setup.Store = openSetup(config.StateDirectory, setupConfig)
		a.Setup.Organization = workorg.OpenFile(config.StateDirectory, private.HostID)
		// Gate dynamic workspace activation on the effective parsed running mode,
		// never raw flag strings: external (including legacy --work-catalogue)
		// never activates bundled discovery; an explicit frozen bundled selector
		// only refreshes its owned worker for extra roots / explicit folders;
		// default zero-config mode ("none") may dynamically activate bundled
		// discovery when the user registers workspace roots.
		switch running.Mode {
		case setupstore.ModeNone:
			a.dynamicAllowed = true
			a.Setup.OnWorkspaceChanged = a.ActivateWorkspace
		case setupstore.ModeBundled:
			a.Setup.OnWorkspaceChanged = a.RefreshBundledExtras
		}

		if running.ProducerID != "" {
			// Only argv selects the capsule. Setup desired/applied values cannot
			// override it. State instance ownership has already been acquired.
			a.selection, err = catalogueprovider.OpenSelection(context.Background(), catalogueprovider.Expectations{HostID: private.HostID, StateDirectory: config.StateDirectory, ProducerID: running.ProducerID}, running, providerDependencies(config))
			if err != nil {
				return nil, errors.New("catalogue selection unavailable")
			}
			if err = a.Setup.Store.ConfirmFrozen(a.selection.Applied(time.Now())); err != nil {
				return nil, errors.New("catalogue confirmation unavailable")
			}
			if err = a.selection.Revalidate(context.Background()); err != nil {
				return nil, errors.New("catalogue selection changed")
			}
			a.registrationConfirmed = true
		} else if running.Mode == setupstore.ModeNone {
			// Resume an already-confirmed bundled workspace ONLY when its applied
			// registration, desired provider, and opened capsule all match the
			// current primary root (ID, path, evidence, and producer).
			resumed := false
			if v := a.Setup.Store.View(); v.Available && v.Writable && v.Setup != nil &&
				v.Setup.Workspace.Root != nil &&
				v.Setup.Provider != nil && v.Setup.Provider.Mode == setupstore.ModeBundled &&
				v.Setup.Provider.ProducerID != nil && v.Setup.Provider.RootID != nil &&
				*v.Setup.Provider.RootID == v.Setup.Workspace.Root.RootID &&
				v.Setup.AppliedProvider != nil && v.Setup.AppliedProvider.Mode == setupstore.ModeBundled &&
				v.Setup.AppliedProvider.ProducerID != nil && v.Setup.AppliedProvider.CatalogueDirectory != nil &&
				v.Setup.AppliedProvider.WorkspaceRoot != nil &&
				*v.Setup.AppliedProvider.ProducerID == *v.Setup.Provider.ProducerID &&
				*v.Setup.AppliedProvider.WorkspaceRoot == v.Setup.Workspace.Root.Path {
				ap := v.Setup.AppliedProvider
				candidate := setupstore.Running{
					Mode:               setupstore.ModeBundled,
					ProducerID:         *ap.ProducerID,
					CatalogueDirectory: *ap.CatalogueDirectory,
					WorkspaceRoot:      *ap.WorkspaceRoot,
				}
				if sel, selErr := catalogueprovider.OpenSelection(context.Background(), catalogueprovider.Expectations{HostID: private.HostID, StateDirectory: config.StateDirectory, ProducerID: candidate.ProducerID}, candidate, providerDependencies(config)); selErr == nil {
					held := sel.Applied(time.Now())
					if matchesCurrentPrimary(v.Setup, held) && ap.SameRegistration(&held) {
						a.Setup.Store.SetRunning(candidate)
						if a.Setup.Store.ConfirmFrozen(held) == nil && sel.Revalidate(context.Background()) == nil {
							if reg, regErr := a.Setup.Store.BundledRegistration(); regErr == nil {
								if cat, catErr := openApplicationCatalogue(config, private.HostID, reg, a.workspaceExtras); catErr == nil {
									a.selection = sel
									a.catalogue = cat
									a.running = candidate
									a.registrationConfirmed = true
									workConfig.Directory = reg.CatalogueDirectory
									workConfig.CatalogueEvidence = &reg.CatalogueEvidence
									resumed = true
								}
							}
						}
					}
					if !resumed {
						sel.Close()
						a.Setup.Store.SetRunning(running)
					}
				}
			}
			if !resumed {
				a.registrationConfirmed = a.Setup.Store.ConfirmFrozen(setupstore.AppliedProvider{Mode: setupstore.ModeNone, AppliedAt: time.Now().UTC().Format(time.RFC3339Nano)}) == nil
			}
		} else {
			// Selector-free external retains legacy confirmation and has no frozen proof.
			a.Setup.Store.ConfirmApplied()
		}
		if running.Mode == setupstore.ModeBundled && a.catalogue == nil {
			registration, err := a.Setup.Store.BundledRegistration()
			if err != nil {
				return nil, errors.New("bundled catalogue registration unavailable")
			}
			workConfig.CatalogueEvidence = &registration.CatalogueEvidence
			a.catalogue, err = openApplicationCatalogue(config, private.HostID, registration, a.workspaceExtras)
			if err != nil {
				return nil, errors.New("bundled catalogue producer unavailable")
			}
		}
	}
	if a.selection != nil {
		evidence := a.selection.Registration().CatalogueEvidence
		workConfig.CatalogueEvidence = &evidence
	}
	if a.catalogue != nil {
		workConfig.Provider = a.catalogue.Status
		workConfig.RegistrationLost = a.catalogue.RefuseRegistration
	}
	// Freeze the actual reader once, after frozen confirmation and worker
	// admission. Startup never discards a refused reader to acquire new proof.
	a.Work = work.New(workConfig)
	// Fixture mode never builds the client, so it reads no enrollment and
	// connects to no socket, also when it shares the ordinary state directory.
	// The live client creates nothing below the state directory and starts
	// no supervisor.
	a.Controls = applicationControls(config, now)
	if mode == "fixture" {
		collect.BindFixtureSelection(sources, a.Store)
		// Unavailable is explicitly a failed refresh retaining synthetic last-good
		// rows. Initializing and empty fixtures remain distinct without old rows.
		if config.Fixture == "unavailable" {
			seed, _ := collect.FixtureSources("healthy", host, private.Identity, now.Add(-time.Second))
			collect.BindFixtureSelection(seed, a.Store)
			for _, source := range seed {
				a.Store.Apply(source.Spec().ID, source.Collect(context.Background()), now.Add(-time.Second), 0)
			}
		}
		for _, source := range sources {
			if source.Spec().Disabled == model.Unsupported || source.Spec().Disabled == model.OutOfScope {
				continue
			}
			a.Store.Apply(source.Spec().ID, source.Collect(context.Background()), now, 0)
		}
	}
	a.scheduler = collect.NewScheduler(a.Store, sources, clock)
	a.scheduler.SetSourceEnabled(a.ServicesSettings.SourceEnabled)
	a.scheduler.ReconcileSources()
	saved := &Names{Store: a.Names, Resolver: names.NewResolver(private.Identity), Now: func() time.Time { return clock.Now().Wall.UTC() }}
	proxy := &dynamicWorkProxy{app: a}
	a.Covers = applicationCovers(config, private.HostID, proxy, a.Controls)
	onServicesSaved := func(runtimeChanged bool) {
		if runtimeChanged {
			a.scheduler.ReconcileSources("containers", "ddev")
			return
		}
		a.scheduler.ReconcileSources()
	}
	// Signed-in browsers are remembered under the same lock. Fixture mode keeps
	// them in memory and never reads, stats or creates browser-sessions.json.
	var sessions privatestore.Persistence
	if mode != "fixture" {
		sessions = openSessions(config.StateDirectory)
	}
	var launchIdentity string
	if config.Listener != nil {
		if build := buildinfo.Read(); build.Revision != nil && build.Modified != nil && !*build.Modified {
			launchIdentity = *build.Revision + "." + strconv.Itoa(os.Getpid())
		}
	}
	handler, err := New(Config{launchIdentity: launchIdentity, Sessions: sessions, Store: a.Store, History: a.History, Names: saved, Artifacts: a.Artifacts, Work: proxy, Covers: a.Covers, SetupRuntime: a.RuntimeStatus, WorkPreferences: a.WorkPreferences, ServicesSettings: a.ServicesSettings, OnServicesSettingsSaved: onServicesSaved, Setup: a.Setup, WorkRefresh: proxy, Controls: a.Controls, Token: private.Token, Authority: a.listener.Addr().String(), Assets: config.Assets})
	if err != nil {
		return nil, err
	}
	a.sessions = handler.auth
	a.server = &http.Server{Handler: handler, ErrorLog: log.New(io.Discard, "", 0), ReadHeaderTimeout: 2 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10}
	ok = true
	return a, nil
}

// setupPolicy names AID's own directories and the user temp directory for
// the root and catalogue checks. The runtime directory follows the user
// database's home, never $HOME.
func setupPolicy(stateDirectory string) setupstore.Policy {
	policy := setupstore.Policy{TempDirectory: filepath.Clean(os.TempDir())}
	if absolute, err := filepath.Abs(stateDirectory); err == nil {
		policy.StateDirectory = absolute
	}
	if home, err := setupstore.SystemPlatform().Home(); err == nil {
		policy.RuntimeDirectory = filepath.Join(home, "Library", "Application Support", "ai-dashboard-runtime")
	}
	return policy
}

// catalogueRecords reads the project rows of the running catalogue's saved
// projection as setup records: record key, declared ID, canonical root and
// collection. The work service has validated the projection; rows without a
// usable key or root are left out. Retained metadata remains displayable after
// terminal bundled refusal, but cannot prove bindings or authorize association.
// Availability is part of Version even when the saved bytes did not change.
func catalogueRecords(service *work.Service) func() setupstore.Records {
	return func() setupstore.Records {
		if service == nil {
			return setupstore.Records{Version: "unavailable:startup"}
		}
		return service.SetupRecords()
	}
}

// applicationControls selects the control provider: the fixture's synthetic
// controls in fixture mode, whatever else is configured, else an injected
// provider, else the client of the supervisor below the state directory.
func applicationControls(config ApplicationConfig, now time.Time) control.Provider {
	switch {
	case config.Fixture != "":
		fixture := fixtureControls(config.Fixture, now)
		fixture.SetSourceContext(fixtureSourceContext)
		return fixture
	case config.Controls != nil:
		return config.Controls
	}
	return control.NewClient(config.StateDirectory)
}

// fixturePreferences are the synthetic favourites of the healthy preset: the
// entries of the synthetic Work projection with a server or an address to try.
func fixturePreferences() workprefs.Preferences {
	return workprefs.Preferences{Pins: []string{"field-notes", "desk-clock", "northwind", "studio-atlas"},
		View: "compact", Filters: workprefs.Filters{Group: "favourites"}, CollectionsVersion: workprefs.CollectionsVersion}
}

// fixtureControls are the synthetic local servers of a preset. They join the
// synthetic Work projection by record key: one stopped command server, one
// running DDEV server with its two phases and one server started outside AID.
// The empty and initializing presets enroll nothing and the unavailable preset
// answers as an absent supervisor does. A transition stays visible for a
// moment, as a real one does.
func fixtureControls(preset string, now time.Time) *control.Fixture {
	stamp := now.UTC().Format(time.RFC3339)
	entries := []control.Entry{
		{ID: "en-desk-clock", RecordKey: "project:desk-clock", SurfaceID: "full", Label: "Desk clock", Manager: control.ManagerDDEV, State: control.StateRunning, Readiness: control.ReadinessReady,
			Revision: 3, RunID: "r-fixture-0", ChangedAt: stamp, URL: "https://desk-clock.ddev.site/", Notes: []string{"Project hooks skipped"},
			Phases: []control.Phase{{ID: control.PhaseEnvironment, Label: "DDEV environment", State: control.StateRunning, Readiness: control.ReadinessReady},
				{ID: control.PhaseVite, Label: "Vite", State: control.StateRunning, Readiness: control.ReadinessReady}}},
		{ID: "en-field-notes", RecordKey: "project:field-notes", SurfaceID: "dev", Label: "Field notes", Manager: control.ManagerCommand, ChangedAt: stamp,
			Phases: []control.Phase{{ID: control.PhaseCommand, Label: "Development server", State: control.StateStopped, Readiness: control.ReadinessUnchecked}}},
		{ID: "en-northwind", RecordKey: "project:northwind", SurfaceID: "dev", Label: "Northwind portal", Manager: control.ManagerCommand, State: control.StateExternal,
			Reason: control.ReasonStartedOutside, Message: control.Message(control.ReasonStartedOutside), ChangedAt: stamp, URL: "http://127.0.0.1:3110/"},
	}
	if preset == "empty" || preset == "initializing" {
		entries = nil
	}
	fixture := control.NewFixture(entries)
	fixture.SettleAfter(3 * time.Second)
	if preset == "unavailable" {
		fixture.SetUnavailable(control.ReasonSupervisorAbsent)
	}
	return fixture
}

func (a *Application) Run(ctx context.Context) error {
	if !a.started.CompareAndSwap(false, true) {
		return errors.New("application already started")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer a.Close()
	a.server.BaseContext = func(net.Listener) context.Context { return ctx }
	a.workMu.RLock()
	cat := a.catalogue
	a.workMu.RUnlock()
	if cat != nil {
		cat.Start(a.workerCtx)
	}
	a.Covers.Start()
	serverDone := make(chan error, 1)
	schedulerDone := make(chan error, 1)
	go func() { serverDone <- a.server.Serve(a.listener) }()
	go func() { schedulerDone <- a.scheduler.Run(ctx) }()
	var err error
	serverReturned := false
	select {
	case <-ctx.Done():
	case err = <-serverDone:
		serverReturned = true
	case err = <-schedulerDone:
		// A scheduler exit before cancellation is a startup/lifecycle failure.
		cancel()
		a.shutdown()
		if !serverReturned {
			<-serverDone
		}
		return err
	}
	cancel()
	a.shutdown()
	if !serverReturned {
		serverErr := <-serverDone
		if !errors.Is(serverErr, http.ErrServerClosed) {
			err = serverErr
		}
	}
	if schedulerErr := <-schedulerDone; schedulerErr != nil {
		err = schedulerErr
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
func (a *Application) shutdown() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if a.server != nil && a.server.Shutdown(ctx) != nil {
		a.server.Close()
	}
}
func (a *Application) Close() {
	a.closeOnce.Do(func() {
		// Close background goroutine admission under workMu before waiting on
		// bgWG so no caller can pass closed.Load()==false and Add after Wait.
		a.workMu.Lock()
		a.closed.Store(true)
		a.workMu.Unlock()
		// A capture ends its browser and is joined first: it reads the
		// catalogue and the controls and writes below the state directory.
		if a.Covers != nil {
			a.Covers.Close()
		}
		if a.workerCancel != nil {
			a.workerCancel()
		}
		a.bgWG.Wait()
		// Join setup mutations before joining in-flight activation and releasing
		// any held reader, selection, worker or instance state. Lock order stays
		// activateMu -> s.mutation -> workMu.
		if a.Setup != nil && a.Setup.Store != nil {
			a.Setup.Store.Close()
		}
		a.activateMu.Lock()
		a.activateMu.Unlock()
		a.workMu.Lock()
		workSvc := a.Work
		cat := a.catalogue
		sel := a.selection
		a.workMu.Unlock()
		if workSvc != nil {
			workSvc.Close()
		}
		if a.listener != nil {
			a.listener.Close()
		}
		// Close cancels and joins catalogue calls while the state lock is held.
		if cat != nil {
			cat.Close()
		}
		if sel != nil {
			sel.Close()
		}
		// The on-demand scan has its own lifecycle and never joins the service
		// scheduler. Cancel and wait before releasing the instance state.
		if a.Artifacts != nil {
			a.Artifacts.Close()
		}
		// The ledger flushes, rewrites its header and closes before the
		// instance lock is released.
		if a.History != nil {
			a.History.Close()
		}
		// The names store takes no edit once the lock is about to go; a write
		// in flight finishes first.
		if a.Names != nil {
			a.Names.Close()
		}
		// The same for Work's preferences, after the names store.
		if a.WorkPreferences != nil {
			a.WorkPreferences.Close()
		}
		if a.ServicesSettings != nil {
			a.ServicesSettings.Close()
		}
		if a.sessions != nil {
			a.sessions.close()
		}
		// Setup already stopped writes and joined the shared mutation lock.
		if a.Setup != nil {
			if a.Setup.Organization != nil {
				a.Setup.Organization.Close()
			}
		}
		if a.state != nil {
			if a.releasing != nil {
				a.releasing()
			}
			a.state.Close()
		}
	})
}
