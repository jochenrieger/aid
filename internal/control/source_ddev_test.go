//go:build unix

package control

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/adapters"
)

// Everything here is synthetic: injected DDEV source facts, a fake manager
// observer, fake children and a fake resolver. No DDEV, Docker, engine,
// registry or name service is touched.

const (
	siteKey   = "project:site@site"
	skipVite  = "ddev --skip-hooks start && ddev --skip-hooks vite"
	plainUp   = "ddev start"
	inputsA   = "inputs-a"
	inputsB   = "inputs-b"
	viteValue = "https://vite.synthetic-project.ddev.site"
)

func ddevFacts() adapters.DDEVSourceFacts {
	return adapters.DDEVSourceFacts{Name: "synthetic-project", Registered: true, Decided: true, LocalOnly: true, HooksAbsent: true, TLD: "ddev.site", HTTPPort: "80", HTTPSPort: "443",
		AdditionalHostnames: []string{"vite.synthetic-project"}, ViteServerURI: viteValue, ViteServerDecided: true, ViteCommand: true, Digest: inputsA}
}

func viteSurface(up string) declaredSurface {
	return declaredSurface{id: "web", url: webURL, up: up, health: []string{"/", viteURL}}
}

func plainSurface(id, up string) declaredSurface {
	return declaredSurface{id: id, url: webURL, up: up, health: []string{"/"}}
}

// ddevDeclared resolves synthetic surfaces through the real record builder,
// with injected facts and the harness's synthetic manager binary.
func (h *harness) ddevDeclared(facts adapters.DDEVSourceFacts, surfaces ...declaredSurface) []Installed {
	source := &catalogueSource{facts: func(string) adapters.DDEVSourceFacts { return facts }, path: filepath.Dir(h.bin("ddev")), hasher: newFileHasher()}
	records := source.ddevRecords(catalogueProject{id: "project:site", recordKey: siteKey, root: h.root}, declaredManifest{name: "site", catalogueID: "site", usable: true, surfaces: surfaces}, source.manager, source.facts(h.root))
	for i := range records {
		records[i].StartSeconds, records[i].StopSeconds = 2, 2
	}
	return records
}

type fakeResolver struct {
	mu    sync.Mutex
	local bool
	asked int
}

func (r *fakeResolver) count() int { r.mu.Lock(); defer r.mu.Unlock(); return r.asked }

func (r *fakeResolver) Loopback(context.Context, string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asked++
	return r.local
}

type ddevHarness struct {
	*sourceHarness
	resolver *fakeResolver
	web      string
}

func newDDEVHarness(t *testing.T, surfaces ...declaredSurface) *ddevHarness {
	t.Helper()
	h := &ddevHarness{sourceHarness: newSourceHarness(t), resolver: &fakeResolver{local: true}, web: EnrollmentID(siteKey, "web")}
	h.source.set(h.ddevDeclared(ddevFacts(), surfaces...), nil)
	h.observer.set(func(o *ddevObservation) { o.Inputs, o.HooksAbsent = inputsA, true })
	return h
}

func (h *ddevHarness) supervise() *Supervisor {
	h.t.Helper()
	s, err := NewSupervisor(Config{StateDir: h.stateDir, Peers: h.peers, Processes: h.processes, Prober: h.prober, DDEV: h.observer, Source: h.source, Sessions: h.sessions, Resolver: h.resolver,
		Home: "/synthetic/home", User: "synthetic", TempDir: "/tmp", Path: "/synthetic/tools:/usr/bin", Lang: "en_US.UTF-8",
		Tick: 5 * time.Millisecond, Poll: 2 * time.Millisecond, Grace: 40 * time.Millisecond})
	if err != nil {
		h.t.Fatalf("supervisor: %v", err)
	}
	h.s = s
	// Observation and the owned runs' watch need the background loop. It
	// ends with the test, before the test's injections are restored.
	s.startLoop()
	h.t.Cleanup(func() {
		s.mu.Lock()
		s.closing = true
		s.mu.Unlock()
		s.finished.Do(func() {
			close(s.done)
			s.work.Wait()
			s.lock.Close()
		})
	})
	return s
}

// do acts on the current binding. The background loop may advance a
// revision between the read and the action; only that refusal is retried.
func (h *ddevHarness) do(id, action string) (Envelope, error) {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		envelope, err := h.act(id, action)
		if reasonOf(err) != "conflict/stale_request" || time.Now().After(deadline) {
			return envelope, err
		}
		time.Sleep(time.Millisecond)
	}
}

func (h *ddevHarness) receipt(id string) receipt {
	h.t.Helper()
	stored, err := readReceipt(ControlDirectory(h.stateDir), id)
	if err != nil {
		h.t.Fatalf("receipt: %v", err)
	}
	return stored
}

func (h *ddevHarness) arguments() []string {
	out := []string{}
	for i := 0; i < h.processes.count(); i++ {
		out = append(out, strings.Join(h.processes.launch(i).Args, " "))
	}
	return out
}

// whileBusy runs change once, on the first resolution after an action was
// accepted for id.
func (h *ddevHarness) whileBusy(id string, change func()) {
	done := false
	h.source.hook(func() {
		h.s.mu.Lock()
		busy := h.s.entries[id] != nil && h.s.entries[id].busy
		h.s.mu.Unlock()
		if busy && !done {
			done = true
			change()
		}
	})
}

// runningElsewhere makes the project run without this supervisor: a web
// container, a database and a one-off container.
func (h *ddevHarness) runningElsewhere(health string) {
	h.observer.set(func(o *ddevObservation) {
		oneOff := container(2, "web", "exited", "")
		oneOff.OneOff = true
		o.Containers = []ddevContainer{container(0, "web", "running", health), container(1, "db", "running", "healthy"), oneOff}
	})
}

func hasNote(e Entry, note string) bool {
	for _, value := range e.Notes {
		if value == note {
			return true
		}
	}
	return false
}

func TestDDEVFormsAreExactAndTyped(t *testing.T) {
	for up, want := range map[string]ddevForm{
		"ddev start":                   {runHooks: true},
		"  ddev start && ddev vite \n": {vite: true, runHooks: true},
		"ddev --skip-hooks start":      {},
		skipVite:                       {vite: true},
	} {
		if form, ok := parseDDEVUp(up); !ok || form != want {
			t.Errorf("%q: %+v %v", up, form, ok)
		}
	}
	for _, up := range []string{
		"ddev start;", "ddev  start", "ddev start --skip-hooks", "ddev --skip-hooks start && ddev vite", "ddev start && ddev --skip-hooks vite",
		"cd app && ddev start", "ddev start\n&& ddev vite", "ddev start && ddev vite && pnpm build", "ddev start && ddev vite build", "DDEV start",
		"ddev --skip-hooks start && ddev --skip-hooks vite --port 1", "ddev start || true", "env ddev start", "ddev composer install && ddev start", "$DDEV start",
	} {
		if _, ok := parseDDEVUp(up); ok {
			t.Errorf("%q accepted", up)
		}
	}
	normal := Installed{Enrollment: Enrollment{Manager: ManagerDDEV}, source: &sourceSpec{ddev: &ddevSource{runHooks: true}}}
	explicit := Installed{Enrollment: Enrollment{Manager: ManagerDDEV}, source: &sourceSpec{ddev: &ddevSource{}}}
	enrolled := Installed{Enrollment: Enrollment{Manager: ManagerDDEV}}
	if strings.Join(ddevArguments(normal, "start"), " ") != "start" || strings.Join(ddevArguments(explicit, "vite"), " ") != "--skip-hooks vite" ||
		strings.Join(ddevArguments(enrolled, "stop"), " ") != "--skip-hooks stop" {
		t.Fatal("fixed arguments")
	}
	if normal.sessionCommand() || explicit.sessionCommand() || !(&Installed{Enrollment: Enrollment{Manager: ManagerCommand}, source: &sourceSpec{}}).sessionCommand() {
		t.Fatal("a declared DDEV record must never be a session command")
	}
}

func TestDDEVRootsYieldTypedRecordsOrVisibleReasons(t *testing.T) {
	h := newHarness(t)
	records := h.ddevDeclared(ddevFacts(), viteSurface(skipVite), plainSurface("plain", plainUp), plainSurface("build", "ddev start && ddev vite build"),
		declaredSurface{id: "storybook", url: "http://localhost:6006", up: "pnpm storybook", health: []string{"/"}}, declaredSurface{id: "docs", url: webURL})
	byID := map[string]Installed{}
	for _, record := range records {
		byID[record.SurfaceID] = record
		if record.Manager != ManagerDDEV || record.sessionCommand() || record.DDEV == nil || record.DDEV.Executable != h.bin("ddev") || record.Cwd != h.root || record.Command != nil {
			t.Fatalf("%s: not a typed manager record: %+v", record.SurfaceID, record)
		}
	}
	if len(records) != 5 {
		t.Fatalf("records: %v", surfaceIDs(records))
	}
	// A surface without up is an identified row whose Start is unavailable.
	if docs := byID["docs"]; docs.source.unsupported != ReasonSourceUnavailable || docs.source.notes[0] != noteNoStartup || !docs.source.ddev.identified ||
		docs.DDEV.Vite || docs.runsHooks() || len(docs.Readiness) != 0 || docs.source.openURL != webURL {
		t.Fatalf("docs: %+v %+v", docs, docs.source)
	}
	web := byID["web"]
	if web.source.unsupported != "" || !web.DDEV.Vite || web.runsHooks() || !web.source.ddev.identified || len(web.Readiness) != 2 ||
		web.Readiness[0] != (Endpoint{ID: "environment-1", URL: webURL, Phase: PhaseEnvironment}) || web.Readiness[1] != (Endpoint{ID: "vite", URL: viteURL, Phase: PhaseVite}) ||
		web.source.openURL != webURL || !strings.Contains(strings.Join(web.source.notes, "|"), noteHooksSkipped) || web.Resolved == "" || len(web.ExecutableSum) != 64 {
		t.Fatalf("web: %+v %+v", web, web.source)
	}
	if plain := byID["plain"]; plain.source.unsupported != "" || !plain.runsHooks() || plain.DDEV.Vite || plain.source.notes[0] != noteNoHooks {
		t.Fatalf("plain: %+v", plain.source)
	}
	for _, id := range []string{"build", "storybook"} {
		if record := byID[id]; record.source.unsupported != ReasonSourceUnavailable || record.source.notes[0] != noteFormUnsupported || !record.source.ddev.identified {
			t.Fatalf("%s: %+v", id, record.source)
		}
	}
	// A normal form needs proven absence of hooks; the explicit form keeps
	// its source-owned intent.
	facts := ddevFacts()
	facts.HooksAbsent, facts.GhostPrepared = false, true
	hooked := h.ddevDeclared(facts, plainSurface("plain", plainUp), viteSurface(skipVite))
	for _, surface := range []declaredSurface{plainSurface("plain", plainUp), viteSurface("ddev start && ddev vite"), plainSurface("plain", "ddev --skip-hooks start"), viteSurface(skipVite), ghostSurface()} {
		record := h.ddevDeclared(facts, surface)[0]
		form, _ := parseDDEVUp(surface.up)
		if form.runHooks {
			if record.source.unsupported != ReasonSourceUnavailable || !hasNoteIn(record, noteHooksConfigured) {
				t.Fatalf("normal form with global/project hooks: %+v", record.source)
			}
		} else if record.source.unsupported != "" || !hasNoteIn(record, noteHooksSkipped) || strings.Join(ddevArguments(record, "stop"), " ") != "--skip-hooks stop" {
			t.Fatalf("explicit skip form: %+v", record.source)
		}
	}
	if hooked[0].Snapshot == byID["plain"].Snapshot {
		t.Fatal("the hook state is part of the source revision")
	}
	// An unknown global configuration must not suggest that skipping hooks fixes it.
	for _, up := range []string{plainUp, "ddev --skip-hooks start"} {
		record := h.ddevDeclared(adapters.DDEVSourceFacts{GlobalConfigProblem: "global-overrides-unsupported"}, plainSurface("plain", up))[0]
		if record.source.unsupported != ReasonAdmissionIncomplete || len(record.source.notes) != 1 || record.source.notes[0] != noteGlobalOverrides || record.source.ddev.identified {
			t.Fatalf("global refusal advice: %+v", record.source)
		}
	}
	// A changed source input set changes the revision.
	facts = ddevFacts()
	facts.Digest = inputsB
	if changed := h.ddevDeclared(facts, viteSurface(skipVite)); changed[0].Snapshot == web.Snapshot {
		t.Fatal("changed inputs kept the revision")
	}
}

func TestDDEVPhaseEndpointsFollowTheProjectsRouting(t *testing.T) {
	h := newHarness(t)
	unsupported := func(label string, facts adapters.DDEVSourceFacts, surface declaredSurface, reason string) {
		t.Helper()
		record := h.ddevDeclared(facts, surface)[0]
		if record.source.unsupported != reason {
			t.Errorf("%s: %q", label, record.source.unsupported)
		}
	}
	vite := func(health ...string) declaredSurface {
		return declaredSurface{id: "web", url: webURL, up: skipVite, health: health}
	}
	base := ddevFacts()
	with := func(mutate func(*adapters.DDEVSourceFacts)) adapters.DDEVSourceFacts {
		facts := base
		facts.AdditionalHostnames = append([]string{}, base.AdditionalHostnames...)
		mutate(&facts)
		return facts
	}
	unsupported("supported", base, vite("/", viteURL), "")
	unsupported("explicit primary health", base, vite(webURL+"healthz", viteURL), "")
	unsupported("no vite setting", with(func(f *adapters.DDEVSourceFacts) { f.ViteServerURI = "" }), vite("/", viteURL), ReasonSourceUnavailable)
	unsupported("undecided vite setting", with(func(f *adapters.DDEVSourceFacts) { f.ViteServerDecided = false }), vite("/", viteURL), ReasonSourceUnavailable)
	unsupported("other vite origin", with(func(f *adapters.DDEVSourceFacts) { f.ViteServerURI = "https://other.synthetic-project.ddev.site" }), vite("/", viteURL), ReasonSourceUnavailable)
	unsupported("vite host not additional", with(func(f *adapters.DDEVSourceFacts) { f.AdditionalHostnames = nil }), vite("/", viteURL), ReasonSourceUnavailable)
	unsupported("missing vite command", with(func(f *adapters.DDEVSourceFacts) { f.ViteCommand = false }), vite("/", viteURL), ReasonSourceUnavailable)
	unsupported("same-origin vite", base, vite("/", "/@vite/client"), ReasonSourceUnavailable)
	unsupported("no vite check", base, vite("/"), ReasonSourceUnavailable)
	unsupported("no environment check", base, vite(viteURL), ReasonSourceUnavailable)
	unsupported("vite query", base, vite("/", viteURL+"?x=1"), ReasonSourceUnavailable)
	// A declared prefix before the client path is taken exactly as spelled;
	// nothing malformed is normalized into acceptance.
	if record := h.ddevDeclared(base, vite("/", viteValue+"/preview/@vite/client"))[0]; record.source.unsupported != "" || len(record.Readiness) != 2 ||
		record.Readiness[1] != (Endpoint{ID: "vite", URL: viteValue + "/preview/@vite/client", Phase: PhaseVite}) {
		t.Errorf("prefixed vite: %+v %+v", record.source, record.Readiness)
	}
	unsupported("deep prefix", base, vite("/", viteValue+strings.Repeat("/a-b_c~1.x", 16)+"/@vite/client"), "")
	for _, path := range []string{
		strings.Repeat("/a", 17) + "/@vite/client", strings.Repeat("/"+strings.Repeat("a", 40), 16) + "/@vite/client",
		"/preview/@vite/client/", "/@vite/clientx", "/preview@vite/client", "/preview/@vite/Client",
		"//@vite/client", "/preview//@vite/client", "/./@vite/client", "/../@vite/client", "/preview/../@vite/client", "/preview/./@vite/client",
		"/pre%76iew/@vite/client", "/%40vite/client", "/preview%2F@vite/client", "/preview\\@vite/client", "/pre+view/@vite/client", "/pré/@vite/client",
		"/preview/@vite/client?", "/preview/@vite/client?x=1", "/preview/@vite/client#", "/preview/@vite/client#x",
	} {
		unsupported("malformed vite path "+path, base, vite("/", viteValue+path), ReasonSourceUnavailable)
	}
	unsupported("vite userinfo", base, vite("/", "https://user@vite.synthetic-project.ddev.site/preview/@vite/client"), ReasonSourceUnavailable)
	unsupported("prefixed vite on the primary origin", base, vite("/", webURL+"preview/@vite/client"), ReasonSourceUnavailable)
	unsupported("prefixed same-origin vite", base, vite("/", "/preview/@vite/client"), ReasonSourceUnavailable)
	unsupported("prefixed vite on another origin", base, vite("/", "https://other.synthetic-project.ddev.site/preview/@vite/client"), ReasonSourceUnavailable)
	unsupported("two vite paths", base, vite("/", viteURL, viteValue+"/preview/@vite/client"), ReasonSourceUnavailable)
	unsupported("third origin", base, vite("/", viteURL, "https://third.synthetic-project.ddev.site/"), ReasonSourceUnavailable)
	unsupported("vite health without vite form", base, declaredSurface{id: "web", url: webURL, up: plainUp, health: []string{"/", viteURL}}, ReasonSourceUnavailable)
	unsupported("another project's host", base, declaredSurface{id: "web", url: "https://other.ddev.site/", up: plainUp}, ReasonSourceUnavailable)
	unsupported("loopback literal", base, declaredSurface{id: "web", url: "http://127.0.0.1/", up: plainUp, health: []string{"/"}}, ReasonSourceUnavailable)
	unsupported("unrouted port", base, declaredSurface{id: "web", url: "https://synthetic-project.ddev.site:8443/", up: plainUp, health: []string{"/"}}, ReasonSourceUnavailable)
	unsupported("routed port", with(func(f *adapters.DDEVSourceFacts) { f.HTTPSPort = "8443" }),
		declaredSurface{id: "web", url: "https://synthetic-project.ddev.site:8443/", up: plainUp, health: []string{"/"}}, "")
	unsupported("custom tld", with(func(f *adapters.DDEVSourceFacts) { f.TLD = "test" }), declaredSurface{id: "web", url: "https://synthetic-project.test/", up: plainUp, health: []string{"/"}}, ReasonSourceUnavailable)
	unsupported("not local-only", with(func(f *adapters.DDEVSourceFacts) { f.LocalOnly = false }), vite("/", viteURL), ReasonAdmissionIncomplete)
	// Identity comes first: without it no Stop target can be derived either.
	for label, facts := range map[string]adapters.DDEVSourceFacts{
		"not registered":    with(func(f *adapters.DDEVSourceFacts) { f.Registered = false }),
		"undecided sources": with(func(f *adapters.DDEVSourceFacts) { f.Decided = false }),
		"no name":           with(func(f *adapters.DDEVSourceFacts) { f.Name = "" }),
	} {
		record := h.ddevDeclared(facts, vite("/", viteURL))[0]
		if record.source.unsupported != ReasonAdmissionIncomplete || record.source.ddev.identified {
			t.Errorf("%s: %+v", label, record.source)
		}
	}
	previous := managerBuild
	defer func() { managerBuild = previous }()
	for _, build := range [][2]string{{ddevCommand, "v1.23.2"}, {ddevCommand, "v1.23.3-rc.1"}, {ddevCommand, ">=v1.25.5"}, {"example.org/other/cmd/ddev", "v1.25.5"}} {
		managerBuild = func(io.ReaderAt) (string, string, error) { return build[0], build[1], nil }
		if record := h.ddevDeclared(base, vite("/", viteURL))[0]; record.source.unsupported != ReasonPrerequisiteMissing || record.source.ddev.identified {
			t.Fatalf("unverified manager %v: %+v", build, record.source)
		}
	}
	for _, ver := range []string{"v1.23.3", "v1.25.4", "v1.25.5", "v1.26.0"} {
		managerBuild = func(io.ReaderAt) (string, string, error) { return ddevCommand, ver, nil }
		if record := h.ddevDeclared(base, vite("/", viteURL))[0]; record.source.unsupported != "" || !record.source.ddev.identified || record.DDEV.Version != ver {
			t.Fatalf("supported DDEV version %s rejected: %+v", ver, record.source)
		}
	}
	managerBuild = previous
	os.Remove(h.bin("ddev"))
	if record := h.ddevDeclared(base, vite("/", viteURL))[0]; record.source.unsupported != ReasonPrerequisiteMissing || record.source.ddev.identified {
		t.Fatalf("missing manager: %+v", record.source)
	}
}

func TestDDEVBackedRootsComeFromTheCatalogueSource(t *testing.T) {
	requireNativeCatalogue(t)
	tree := newSourceTree(t)
	surfaces := "  - id: web\n    url: https://synthetic-project.ddev.site/\n    up: \"" + skipVite + "\"\n    health:\n      - /\n      - " + viteURL + "\n"
	root := tree.project("site", manifest("site", surfaces))
	unknown := tree.project("undecided", manifest("undecided", surfaces))
	tree.ddev[root], tree.ddev[unknown] = [2]bool{true, true}, [2]bool{false, false}
	source := tree.source()
	if records, err := source.Resolve(); err != nil || len(records) != 0 {
		t.Fatalf("without facts a DDEV root offers nothing: %v %v", surfaceIDs(records), err)
	}
	bin := filepath.Join(tree.base, "bin")
	os.Mkdir(bin, 0700)
	os.WriteFile(filepath.Join(bin, "ddev"), []byte("synthetic manager binary\n"), 0700)
	previous := managerBuild
	managerBuild = func(io.ReaderAt) (string, string, error) { return ddevCommand, ddevVersion, nil }
	defer func() { managerBuild = previous }()
	source.path, source.facts = "/synthetic/missing:"+bin, func(string) adapters.DDEVSourceFacts { return ddevFacts() }
	records, err := source.Resolve()
	if err != nil || len(records) != 1 || records[0].Manager != ManagerDDEV || records[0].source.unsupported != "" || records[0].DDEV.Executable != filepath.Join(bin, "ddev") || records[0].DDEV.Path != source.path {
		t.Fatalf("records: %v %v", surfaceIDs(records), err)
	}
}

func TestDeclaredDDEVRunsThroughTheTypedManagerOnly(t *testing.T) {
	h := newDDEVHarness(t, viteSurface(skipVite))
	h.supervise()
	h.scriptedManager()
	initial := h.entry(h.web)
	if !initial.CanStart || initial.CanStop || initial.Manager != ManagerDDEV || len(initial.Phases) != 2 || !hasNote(initial, noteHooksSkipped) {
		t.Fatalf("initial: %+v", initial)
	}
	var during receipt
	scripted := h.processes.prepare
	h.processes.prepare = func(l launch, c *fakeChild) {
		if l.Args[len(l.Args)-1] == "vite" {
			during = h.receipt(h.web)
		}
		scripted(l, c)
	}
	if _, err := h.do(h.web, ActionStart); err != nil {
		t.Fatal(err)
	}
	running := h.await(h.web, "running", settled(StateRunning))
	if running.URL != webURL || running.Readiness != ReadinessReady || running.Phases[1].State != StateRunning {
		t.Fatalf("running: %+v", running)
	}
	if during.Kind != kindManager || during.Name != "synthetic-project" || during.Purpose != purposeStart || during.Root != h.root || len(during.Containers) != 2 {
		t.Fatalf("receipt: %+v", during)
	}
	h.do(h.web, ActionStop)
	h.await(h.web, "stopped", settled(StateStopped))
	if got := strings.Join(h.arguments(), "|"); got != "--skip-hooks start|--skip-hooks vite|--skip-hooks stop" {
		t.Fatalf("invocations: %s", got)
	}
	if h.sessions.count() != 0 || h.receiptExists(h.web) {
		t.Fatal("a declared DDEV run must never use an anchored session or keep its receipt")
	}
	for i := 0; i < h.processes.count(); i++ {
		if started := h.processes.launch(i); started.Path != h.bin("ddev") || started.Dir != h.root || !strings.Contains(strings.Join(started.Env, "\n"), "DOCKER_HOST=unix:///synthetic/engine.sock") {
			t.Fatalf("invocation %d: %+v", i, started)
		}
		for _, value := range h.processes.launch(i).Env {
			if strings.HasPrefix(value, "COREPACK_ENABLE_NETWORK=") || strings.HasPrefix(value, "pnpm_config_pm_on_fail=") ||
				strings.HasPrefix(value, "pnpm_config_verify_deps_before_run=") {
				t.Fatal("command dispatch settings reached a typed DDEV phase")
			}
		}
	}
	if h.resolver.count() == 0 {
		t.Fatal("the declared addresses were not proven local before the start")
	}
}

func TestNormalFormRunsHooksOnlyWhileNoneAreConfigured(t *testing.T) {
	h := newDDEVHarness(t, viteSurface("ddev start && ddev vite"))
	h.supervise()
	h.scriptedManager()
	h.do(h.web, ActionStart)
	running := h.await(h.web, "running", settled(StateRunning))
	if !hasNote(running, noteNoHooks) {
		t.Fatalf("notes: %v", running.Notes)
	}
	// Hooks appear: the owned run keeps its identity, its Stop waits.
	h.observer.set(func(o *ddevObservation) { o.HooksAbsent = false })
	h.do(h.web, ActionStop)
	held := h.await(h.web, "stop held", func(e Entry) bool { return e.State == StateRunning && !e.CanStop && hasNote(e, noteHooksAddedOwned) })
	if held.RunID != running.RunID || h.processes.count() != 2 || !h.receiptExists(h.web) {
		t.Fatalf("held: %+v, invocations %v", held, h.arguments())
	}
	if _, err := h.do(h.web, ActionStop); reasonOf(err) != "conflict/not_permitted" {
		t.Fatalf("stop with hooks: %v", err)
	}
	h.observer.set(func(o *ddevObservation) { o.HooksAbsent = true })
	h.await(h.web, "stop offered", func(e Entry) bool { return e.CanStop })
	h.do(h.web, ActionStop)
	h.await(h.web, "stopped", settled(StateStopped))
	if got := strings.Join(h.arguments(), "|"); got != "start|vite|stop" {
		t.Fatalf("invocations: %s", got)
	}
}

// The review's reproduction: the first Stop observation proves hooks absent,
// a hook is added while the owned Vite child ends, and the final observation
// before the manager is otherwise complete and bound. The normal stop, which
// would run that hook, is never invoked; the run keeps its identity.
func TestNormalFormStopRechecksHooksBeforeTheManager(t *testing.T) {
	h := newDDEVHarness(t, viteSurface("ddev start && ddev vite"))
	h.supervise()
	h.scriptedManager()
	scripted := h.processes.prepare
	h.processes.prepare = func(l launch, c *fakeChild) {
		scripted(l, c)
		if l.Args[len(l.Args)-1] == "vite" {
			c.onSignal = func(c *fakeChild, _ syscall.Signal) {
				h.observer.set(func(o *ddevObservation) { o.HooksAbsent = false })
				c.exit(false, true)
			}
		}
	}
	h.do(h.web, ActionStart)
	running := h.await(h.web, "running", settled(StateRunning))
	h.do(h.web, ActionStop)
	held := h.await(h.web, "stop held", func(e Entry) bool { return !e.CanStop && hasNote(e, noteHooksAddedOwned) && e.State != StateStopping })
	if held.RunID != running.RunID || !h.receiptExists(h.web) || held.State != StateFailed || held.Reason != ReasonPartial || held.Phases[1].State != StateStopped {
		t.Fatalf("held: %+v", held)
	}
	if got := strings.Join(h.arguments(), "|"); got != "start|vite" {
		t.Fatalf("a hook-bearing stop was invoked: %s", got)
	}
	// Absence proven again: the owned environment is still stoppable.
	h.observer.set(func(o *ddevObservation) { o.HooksAbsent = true })
	h.await(h.web, "stop offered", func(e Entry) bool { return e.CanStop })
	h.do(h.web, ActionStop)
	h.await(h.web, "stopped", settled(StateStopped))
	if got := strings.Join(h.arguments(), "|"); got != "start|vite|stop" || h.receiptExists(h.web) {
		t.Fatalf("invocations: %s", got)
	}
}

// Configuration that no longer proves absence, here an undecidable file that
// also makes admission incomplete, is a recoverable hook hold, not abandoned
// ownership.
func TestNormalFormStopHoldsWhileHooksAreUndecided(t *testing.T) {
	h := newDDEVHarness(t, plainSurface("web", plainUp))
	h.supervise()
	h.scriptedManager()
	h.do(h.web, ActionStart)
	running := h.await(h.web, "running", settled(StateRunning))
	h.observer.set(func(o *ddevObservation) { o.HooksAbsent, o.LocalOnly = false, false })
	h.do(h.web, ActionStop)
	held := h.await(h.web, "stop held", func(e Entry) bool { return !e.CanStop && hasNote(e, noteHooksAddedOwned) && e.State != StateStopping })
	if held.RunID != running.RunID || held.State == StateUnknown || !h.receiptExists(h.web) || h.processes.count() != 1 {
		t.Fatalf("held: %+v, invocations %v", held, h.arguments())
	}
	h.observer.set(func(o *ddevObservation) { o.HooksAbsent, o.LocalOnly = true, true })
	h.await(h.web, "stop offered", func(e Entry) bool { return e.CanStop })
	h.do(h.web, ActionStop)
	h.await(h.web, "stopped", settled(StateStopped))
	if got := strings.Join(h.arguments(), "|"); got != "start|stop" {
		t.Fatalf("invocations: %s", got)
	}
}

func TestDDEVSourceDriftStopsTheNextStep(t *testing.T) {
	t.Run("inputs before the spawn", func(t *testing.T) {
		h := newDDEVHarness(t, viteSurface(skipVite))
		h.supervise()
		h.observer.set(func(o *ddevObservation) { o.Inputs = inputsB })
		h.do(h.web, ActionStart)
		refused := h.await(h.web, "refused", func(e Entry) bool { return e.State == StateStopped && e.CanStart })
		if h.processes.count() != 0 || h.receiptExists(h.web) || refused.CanStop {
			t.Fatalf("entry %+v, invocations %d", refused, h.processes.count())
		}
	})
	t.Run("declaration after acceptance", func(t *testing.T) {
		h := newDDEVHarness(t, viteSurface(skipVite))
		h.supervise()
		facts := ddevFacts()
		facts.Digest = inputsB
		changed := h.ddevDeclared(facts, viteSurface(skipVite))
		h.whileBusy(h.web, func() { h.source.set(changed, nil) })
		h.do(h.web, ActionStart)
		h.await(h.web, "refused", func(e Entry) bool { return e.State == StateStopped && !e.CanStop })
		if h.processes.count() != 0 || h.receiptExists(h.web) {
			t.Fatalf("invocations %d", h.processes.count())
		}
	})
	t.Run("added setup file before vite", func(t *testing.T) {
		h := newDDEVHarness(t, viteSurface(skipVite))
		h.supervise()
		h.scriptedManager()
		scripted := h.processes.prepare
		h.processes.prepare = func(l launch, c *fakeChild) {
			scripted(l, c)
			if l.Args[len(l.Args)-1] == "start" {
				// An override file appeared while the environment started.
				h.observer.set(func(o *ddevObservation) { o.Inputs = inputsB })
			}
		}
		h.do(h.web, ActionStart)
		partial := h.await(h.web, "partial", func(e Entry) bool { return e.Reason == ReasonPartial })
		if !partial.CanStop || partial.Phases[0].State != StateRunning || h.processes.count() != 1 {
			t.Fatalf("partial: %+v, invocations %v", partial, h.arguments())
		}
		h.do(h.web, ActionStop)
		h.await(h.web, "stopped", settled(StateStopped))
		if got := strings.Join(h.arguments(), "|"); got != "--skip-hooks start|--skip-hooks stop" {
			t.Fatalf("invocations: %s", got)
		}
	})
	t.Run("changed vite path before vite", func(t *testing.T) {
		prefixed := func(path string) declaredSurface {
			return declaredSurface{id: "web", url: webURL, up: skipVite, health: []string{"/", viteValue + path}}
		}
		h := newDDEVHarness(t, prefixed("/preview/@vite/client"))
		h.supervise()
		h.scriptedManager()
		scripted := h.processes.prepare
		h.processes.prepare = func(l launch, c *fakeChild) {
			scripted(l, c)
			if l.Args[len(l.Args)-1] == "start" {
				// The owner declared another prefix while the environment started.
				h.source.set(h.ddevDeclared(ddevFacts(), prefixed("/other/@vite/client")), nil)
			}
		}
		h.do(h.web, ActionStart)
		partial := h.await(h.web, "partial", func(e Entry) bool { return e.Reason == ReasonPartial })
		if !partial.CanStop || partial.Phases[0].State != StateRunning || h.processes.count() != 1 {
			t.Fatalf("partial: %+v, invocations %v", partial, h.arguments())
		}
	})
	t.Run("nonlocal name resolution", func(t *testing.T) {
		h := newDDEVHarness(t, viteSurface(skipVite))
		h.resolver.local = false
		h.supervise()
		h.do(h.web, ActionStart)
		failed := h.await(h.web, "refused", func(e Entry) bool { return e.State == StateFailed && e.Reason == ReasonAdmissionIncomplete })
		if h.processes.count() != 0 || h.receiptExists(h.web) || failed.CanStop {
			t.Fatalf("entry %+v", failed)
		}
	})
}

func TestUnsupportedDDEVSurfaceStaysVisibleWithoutStart(t *testing.T) {
	h := newDDEVHarness(t, plainSurface("web", "ddev start && ddev vite build"))
	h.supervise()
	item := h.entry(h.web)
	if item.CanStart || item.Reason != ReasonSourceUnavailable || item.Message == "" || !hasNote(item, noteFormUnsupported) {
		t.Fatalf("entry: %+v", item)
	}
	if _, err := h.do(h.web, ActionStart); reasonOf(err) != "conflict/not_permitted" {
		t.Fatalf("start: %v", err)
	}
	if h.processes.count() != 0 || h.sessions.count() != 0 {
		t.Fatal("an unsupported declaration executed something")
	}
}

func TestDeclaredDDEVOwnedRunsKeepTheirTargetAndTheirLimits(t *testing.T) {
	t.Run("declaration removed", func(t *testing.T) {
		h := newDDEVHarness(t, viteSurface(skipVite))
		h.supervise()
		h.scriptedManager()
		h.do(h.web, ActionStart)
		h.await(h.web, "running", settled(StateRunning))
		h.source.set(nil, nil)
		// Establish the removed declaration, independent of display pacing.
		h.s.refreshSource(true)
		h.await(h.web, "removed but stoppable", func(e Entry) bool { return e.CanStop && !e.CanStart })
		h.do(h.web, ActionStop)
		h.await(h.web, "gone", func(Entry) bool { return true })
		h.awaitThat("the entry leaves once stopped", func() bool { return !h.has(h.web) })
		if got := strings.Join(h.arguments(), "|"); got != "--skip-hooks start|--skip-hooks vite|--skip-hooks stop" || h.receiptExists(h.web) {
			t.Fatalf("invocations: %s", got)
		}
	})
	t.Run("unhealthy but owned", func(t *testing.T) {
		h := newDDEVHarness(t, viteSurface(skipVite))
		h.supervise()
		h.processes.prepare = func(l launch, c *fakeChild) {
			switch l.Args[len(l.Args)-1] {
			case "start":
				h.observer.set(func(o *ddevObservation) { o.Containers = []ddevContainer{container(0, "web", "running", "unhealthy")} })
				c.exit(true, true)
			case "stop":
				h.observer.set(func(o *ddevObservation) { o.Containers = nil })
				c.exit(true, true)
			}
		}
		h.do(h.web, ActionStart)
		failed := h.await(h.web, "failed but owned", func(e Entry) bool { return e.State == StateFailed && e.CanStop })
		if failed.Reason != ReasonStartFailed {
			t.Fatalf("failed: %+v", failed)
		}
		h.do(h.web, ActionStop)
		h.await(h.web, "stopped", settled(StateStopped))
	})
	t.Run("failed start with residue", func(t *testing.T) {
		h := newDDEVHarness(t, viteSurface(skipVite))
		h.supervise()
		h.processes.prepare = func(_ launch, c *fakeChild) {
			h.observer.set(func(o *ddevObservation) { o.Containers = []ddevContainer{container(1, "db", "running", "healthy")} })
			c.exit(false, true)
		}
		h.do(h.web, ActionStart)
		unknown := h.await(h.web, "unknown", settled(StateUnknown))
		if unknown.CanStop || unknown.CanStart || h.receipt(h.web).Kind != kindManager || h.processes.count() != 1 {
			t.Fatalf("unknown: %+v", unknown)
		}
	})
	for name, replace := range map[string]func(*ddevObservation){
		"container": func(o *ddevObservation) { o.Containers[0] = container(7, "web", "running", "healthy") },
		"engine":    func(o *ddevObservation) { o.Engine = "engine-b" },
	} {
		t.Run("replaced "+name, func(t *testing.T) {
			h := newDDEVHarness(t, plainSurface("web", "ddev --skip-hooks start"))
			h.supervise()
			h.scriptedManager()
			h.do(h.web, ActionStart)
			h.await(h.web, "running", settled(StateRunning))
			h.observer.set(replace)
			h.do(h.web, ActionStop)
			h.await(h.web, "unknown", settled(StateUnknown))
			if h.processes.count() != 1 || !h.receiptExists(h.web) {
				t.Fatalf("invocations %v", h.arguments())
			}
		})
	}
	t.Run("replaced manager", func(t *testing.T) {
		h := newDDEVHarness(t, plainSurface("web", "ddev --skip-hooks start"))
		h.supervise()
		h.scriptedManager()
		h.do(h.web, ActionStart)
		h.await(h.web, "running", settled(StateRunning))
		h.write("../bin/ddev", "replaced manager binary\n", 0700)
		h.do(h.web, ActionStop)
		h.await(h.web, "unknown", settled(StateUnknown))
		if h.processes.count() != 1 || !h.receiptExists(h.web) {
			t.Fatalf("a replaced manager was executed: %v", h.arguments())
		}
	})
}

func TestRootReservationCrossesManagersAndOrigins(t *testing.T) {
	h := newDDEVHarness(t, plainSurface("web", "ddev --skip-hooks start"))
	// A declared command at the same canonical root, and the reverse.
	command := h.declared("cd app && pnpm dev")[0]
	h.source.set(append(h.ddevDeclared(ddevFacts(), plainSurface("web", "ddev --skip-hooks start")), command), nil)
	h.supervise()
	h.scriptedManager()
	h.do(h.web, ActionStart)
	h.await(h.web, "running", settled(StateRunning))
	if item := h.entry(command.ID); item.CanStart || item.Reason != ReasonRootBusy {
		t.Fatalf("command beside an owned DDEV run: %+v", item)
	}
	if _, err := h.do(command.ID, ActionStart); reasonOf(err) != "conflict/root_busy" {
		t.Fatalf("command start: %v", err)
	}
	h.do(h.web, ActionStop)
	h.await(h.web, "stopped", settled(StateStopped))
	h.serving()
	h.do(command.ID, ActionStart)
	h.await(command.ID, "command running", settled(StateRunning))
	if _, err := h.do(h.web, ActionStart); reasonOf(err) != "conflict/root_busy" {
		t.Fatalf("DDEV start beside an owned command: %v", err)
	}
	h.do(command.ID, ActionStop)
	h.await(command.ID, "command stopped", settled(StateStopped))
	// An enrolled DDEV recipe of the same root is held by the same rule.
	h.s.Close()
	enrolled := h.enroll(h.ddevEnrollment())
	h.supervise()
	h.do(h.web, ActionStart)
	h.await(h.web, "running", settled(StateRunning))
	if _, err := h.do(enrolled, ActionStart); reasonOf(err) != "conflict/root_busy" && reasonOf(err) != "conflict/not_permitted" {
		t.Fatalf("enrolled start beside a declared run: %v", err)
	}
	if h.processes.count() != 3 {
		t.Fatalf("invocations: %v", h.arguments())
	}
}

func TestExplicitStopOfATerminalStartedProject(t *testing.T) {
	// Start is not supported for this declaration; Stop is independent of it.
	h := newDDEVHarness(t, plainSurface("web", "ddev start && ddev vite build"))
	h.runningElsewhere("unhealthy")
	h.supervise()
	external := h.await(h.web, "external", func(e Entry) bool { return e.State == StateExternal && e.CanStop })
	if external.CanStart || external.Reason != ReasonSourceUnavailable || external.Readiness != ReadinessFailed || external.URL != "" || !hasNote(external, noteStopSkipsHooks) {
		t.Fatalf("external: %+v", external)
	}
	h.s.mu.Lock()
	observed := h.s.entries[h.web]
	owned := observed.run != nil || observed.busy
	h.s.mu.Unlock()
	if owned || h.receiptExists(h.web) {
		t.Fatal("an observation created ownership or a receipt")
	}
	var during receipt
	h.processes.prepare = func(l launch, c *fakeChild) {
		during = h.receipt(h.web)
		h.observer.set(func(o *ddevObservation) { o.Containers = nil })
		c.exit(true, true)
	}
	if _, err := h.do(h.web, ActionStop); err != nil {
		t.Fatalf("stop: %v", err)
	}
	stopped := h.await(h.web, "stopped", settled(StateStopped))
	if stopped.CanStop || h.receiptExists(h.web) {
		t.Fatalf("stopped: %+v", stopped)
	}
	if got := strings.Join(h.arguments(), "|"); got != "--skip-hooks stop" || h.processes.launch(0).Dir != h.root || h.processes.launch(0).Path != h.bin("ddev") {
		t.Fatalf("invocations: %s", got)
	}
	if during.Purpose != purposeExternalStop || during.Kind != kindManager || during.Name != "synthetic-project" || during.Root != h.root || len(during.Containers) != 3 {
		t.Fatalf("receipt: %+v", during)
	}
	if h.sessions.count() != 0 {
		t.Fatal("no session for a manager stop")
	}
}

func TestExternalStopBindsTheExactProvenTarget(t *testing.T) {
	t.Run("proof change without visible change", func(t *testing.T) {
		h := newDDEVHarness(t, viteSurface(skipVite))
		h.runningElsewhere("healthy")
		h.supervise()
		shown := h.await(h.web, "external", func(e Entry) bool { return e.State == StateExternal && e.CanStop })
		// An auxiliary container is replaced: nothing visible changes.
		h.observer.set(func(o *ddevObservation) { o.Containers[1] = container(5, "db", "running", "healthy") })
		later := h.await(h.web, "new revision", func(e Entry) bool { return e.Revision != shown.Revision })
		if later.State != shown.State || later.Readiness != shown.Readiness || !later.CanStop {
			t.Fatalf("later: %+v", later)
		}
		if _, err := h.s.Act(context.Background(), Action{ID: h.web, Action: ActionStop, Epoch: h.s.epoch, Revision: shown.Revision, RunID: shown.RunID}); reasonOf(err) != "conflict/stale_request" {
			t.Fatalf("stale stop: %v", err)
		}
		if h.processes.count() != 0 {
			t.Fatal("a stale binding invoked the manager")
		}
	})
	t.Run("drift immediately before the spawn", func(t *testing.T) {
		h := newDDEVHarness(t, viteSurface(skipVite))
		h.runningElsewhere("healthy")
		h.supervise()
		h.await(h.web, "external", func(e Entry) bool { return e.State == StateExternal && e.CanStop })
		changed := false
		h.observer.onObserve = func() {
			if stored, err := readReceipt(ControlDirectory(h.stateDir), h.web); err == nil && stored.Purpose == purposeExternalStop && !changed {
				changed = true
				h.observer.set(func(o *ddevObservation) { o.Containers = append(o.Containers, container(6, "solr", "running", "")) })
			}
		}
		h.do(h.web, ActionStop)
		refused := h.await(h.web, "refused", func(e Entry) bool { return e.State != StateStopping })
		if !changed || h.processes.count() != 0 || h.receiptExists(h.web) || refused.State != StateExternal {
			t.Fatalf("refused: %+v changed=%v invocations=%d", refused, changed, h.processes.count())
		}
	})
	for name, change := range map[string]func(h *ddevHarness){
		"empty inventory": func(h *ddevHarness) { h.observer.set(func(o *ddevObservation) { o.Containers = nil }) },
		"replaced engine": func(h *ddevHarness) { h.observer.set(func(o *ddevObservation) { o.Engine = "engine-b" }) },
		"incomplete inventory": func(h *ddevHarness) {
			h.observer.set(func(o *ddevObservation) { o.Code = "engine-inventory-undecided" })
		},
		"renamed project": func(h *ddevHarness) {
			facts := ddevFacts()
			facts.Name = "renamed-project"
			h.source.set(h.ddevDeclared(facts, viteSurface(skipVite)), nil)
		},
	} {
		t.Run(name+" after acceptance", func(t *testing.T) {
			h := newDDEVHarness(t, viteSurface(skipVite))
			h.runningElsewhere("healthy")
			h.supervise()
			h.await(h.web, "external", func(e Entry) bool { return e.State == StateExternal && e.CanStop })
			h.whileBusy(h.web, func() { change(h) })
			h.do(h.web, ActionStop)
			h.await(h.web, "refused", func(e Entry) bool { return e.State != StateStopping })
			if h.processes.count() != 0 || h.receiptExists(h.web) {
				t.Fatalf("invocations %d", h.processes.count())
			}
		})
	}
	t.Run("unverified manager", func(t *testing.T) {
		h := newDDEVHarness(t, viteSurface(skipVite))
		h.runningElsewhere("healthy")
		h.supervise()
		h.await(h.web, "external", func(e Entry) bool { return e.State == StateExternal && e.CanStop })
		h.write("../bin/ddev", "replaced manager binary\n", 0700)
		h.do(h.web, ActionStop)
		h.await(h.web, "refused", func(e Entry) bool { return e.State != StateStopping })
		if h.processes.count() != 0 || h.receiptExists(h.web) {
			t.Fatalf("a replaced manager was executed: %v", h.arguments())
		}
	})
	t.Run("unidentified project", func(t *testing.T) {
		h := newDDEVHarness(t)
		facts := ddevFacts()
		facts.Registered = false
		h.source.set(h.ddevDeclared(facts, viteSurface(skipVite)), nil)
		h.runningElsewhere("healthy")
		h.supervise()
		item := h.await(h.web, "observed", func(e Entry) bool { return e.State == StateUnknown })
		if item.CanStop || item.CanStart {
			t.Fatalf("entry: %+v", item)
		}
	})
}

func TestExternalStopIsBusyWorkAndRuntimeDrainLeavesProjectsAlone(t *testing.T) {
	h := newDDEVHarness(t, viteSurface(skipVite))
	command := h.declared("cd app && pnpm dev")[0]
	h.source.set(append(h.ddevDeclared(ddevFacts(), viteSurface(skipVite)), command), nil)
	h.runningElsewhere("healthy")
	h.supervise()
	h.await(h.web, "external", func(e Entry) bool { return e.State == StateExternal && e.CanStop })
	// An idle external project is no drain target and blocks nothing.
	h.s.StopAll()
	time.Sleep(20 * time.Millisecond)
	if h.processes.count() != 0 || h.entry(h.web).State != StateExternal {
		t.Fatal("the runtime drain touched an external project")
	}
	// An owned run is drained; the external project still is not.
	h.serving()
	h.do(command.ID, ActionStart)
	h.await(command.ID, "command running", settled(StateRunning))
	h.s.StopAll()
	h.await(command.ID, "command stopped", settled(StateStopped))
	if h.processes.count() != 0 || h.entry(h.web).State != StateExternal {
		t.Fatal("the drain reached the external project")
	}
	// An accepted explicit Stop is busy work: Close refuses until it settles,
	// and the root is reserved meanwhile.
	var manager *fakeChild
	entered := make(chan struct{})
	h.processes.prepare = func(_ launch, c *fakeChild) { manager = c; close(entered) }
	h.do(h.web, ActionStop)
	<-entered
	if _, err := h.do(h.web, ActionStop); reasonOf(err) != "conflict/busy" {
		t.Fatalf("second click: %v", err)
	}
	if err := h.s.Close(); err == nil {
		t.Fatal("close during an explicit stop")
	}
	if _, err := h.do(command.ID, ActionStart); reasonOf(err) != "conflict/root_busy" {
		t.Fatalf("start beside an explicit stop: %v", err)
	}
	h.observer.set(func(o *ddevObservation) { o.Containers = nil })
	manager.exit(true, true)
	h.await(h.web, "stopped", settled(StateStopped))
	if err := h.s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

func TestFailedExternalStopStaysUnknownAcrossARestart(t *testing.T) {
	h := newDDEVHarness(t, viteSurface(skipVite))
	h.runningElsewhere("healthy")
	h.supervise()
	h.await(h.web, "external", func(e Entry) bool { return e.State == StateExternal && e.CanStop })
	// The manager ends, a container remains.
	h.processes.prepare = func(_ launch, c *fakeChild) {
		h.observer.set(func(o *ddevObservation) { o.Containers = o.Containers[:1] })
		c.exit(true, true)
	}
	h.do(h.web, ActionStop)
	unknown := h.await(h.web, "unknown", settled(StateUnknown))
	if unknown.CanStop || unknown.CanStart || unknown.Reason != ReasonStopFailed || h.receipt(h.web).Purpose != purposeExternalStop {
		t.Fatalf("unknown: %+v", unknown)
	}
	h.s.Close()
	h.supervise()
	restored := h.entry(h.web)
	if restored.State != StateUnknown || restored.CanStop || restored.CanStart {
		t.Fatalf("after restart: %+v", restored)
	}
	time.Sleep(20 * time.Millisecond)
	if h.processes.count() != 1 {
		t.Fatal("a restart retried the stop")
	}
	if err := h.s.Reconcile(h.web); reasonOf(err) != "conflict/ownership_unknown" {
		t.Fatalf("reconcile with a container: %v", err)
	}
	h.observer.set(func(o *ddevObservation) { o.Containers = nil })
	if err := h.s.Reconcile(h.web); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
}

func TestExternalStopReceiptReservesItsRootWithoutItsDeclaration(t *testing.T) {
	h := newDDEVHarness(t, viteSurface(skipVite))
	directory, err := ensureDirectories(h.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	stored := receipt{ID: h.web, RunID: "x-0123456789abcdef", Epoch: "e-earlier", Stage: stageOwned, Manager: ManagerDDEV, Kind: kindManager, Root: h.root,
		RecordKey: siteKey, SurfaceID: "web", Name: "synthetic-project", Purpose: purposeExternalStop, Engine: "engine-a", Containers: []string{strings.Repeat("a", 64)}}
	if err = writeReceipt(directory, stored); err != nil {
		t.Fatal(err)
	}
	command := h.declared("cd app && pnpm dev")[0]
	h.source.set([]Installed{command}, nil)
	h.supervise()
	orphan := h.entry(h.web)
	if orphan.State != StateUnknown || orphan.CanStop || orphan.CanStart {
		t.Fatalf("orphan: %+v", orphan)
	}
	if _, err = h.do(command.ID, ActionStart); reasonOf(err) != "conflict/ownership_unknown" {
		t.Fatalf("start at a reserved root: %v", err)
	}
	if err = h.s.Reconcile(h.web); err != nil {
		t.Fatalf("reconcile of an absent project: %v", err)
	}
	if h.receiptExists(h.web) {
		t.Fatal("reconciled receipt kept")
	}
}

func TestAcceptedExternalStopKeepsItsTargetWhenTheDeclarationGoes(t *testing.T) {
	h := newDDEVHarness(t, viteSurface(skipVite))
	h.runningElsewhere("healthy")
	h.supervise()
	h.await(h.web, "external", func(e Entry) bool { return e.State == StateExternal && e.CanStop })
	h.whileBusy(h.web, func() { h.source.set(nil, nil) })
	h.processes.prepare = func(_ launch, c *fakeChild) {
		h.observer.set(func(o *ddevObservation) { o.Containers = nil })
		c.exit(true, true)
	}
	h.do(h.web, ActionStop)
	h.awaitThat("the stopped entry leaves", func() bool { return !h.has(h.web) })
	if got := strings.Join(h.arguments(), "|"); got != "--skip-hooks stop" || h.receiptExists(h.web) {
		t.Fatalf("invocations: %s", got)
	}
}

// storeReceipt writes a receipt of an earlier epoch for the harness's web
// surface, as the run identified by name and engine left it.
func (h *ddevHarness) storeReceipt(purpose, name, engine string) {
	h.t.Helper()
	directory, err := ensureDirectories(h.stateDir)
	if err != nil {
		h.t.Fatal(err)
	}
	stored := receipt{ID: h.web, RunID: "x-0123456789abcdef", Epoch: "e-earlier", Stage: stageUnresolved, Manager: ManagerDDEV, Kind: kindManager, Root: h.root,
		RecordKey: siteKey, SurfaceID: "web", Name: name, Purpose: purpose, Engine: engine, Containers: []string{container(0, "web", "", "").ID}}
	if err = writeReceipt(directory, stored); err != nil {
		h.t.Fatal(err)
	}
}

// The review's reproduction A: an unresolved explicit Stop on engine-a left
// its containers; after a restart another engine answers with an empty
// inventory. That proves nothing about engine-a: the receipt and its root
// reservation stay, and nothing is invoked.
func TestReconcileNeedsTheRecordedEngine(t *testing.T) {
	for _, purpose := range []string{purposeExternalStop, purposeStart} {
		t.Run("purpose "+purpose, func(t *testing.T) {
			h := newDDEVHarness(t, viteSurface(skipVite))
			h.storeReceipt(purpose, "synthetic-project", "engine-a")
			h.observer.set(func(o *ddevObservation) { o.Engine, o.Containers = "engine-b", nil })
			h.supervise()
			if err := h.s.Reconcile(h.web); reasonOf(err) != "conflict/ownership_unknown" || !h.receiptExists(h.web) {
				t.Fatalf("reconcile on another engine: %v", err)
			}
			if item := h.entry(h.web); item.State != StateUnknown || item.CanStart || item.CanStop {
				t.Fatalf("entry: %+v", item)
			}
			// An unverified engine is no evidence either.
			h.observer.set(func(o *ddevObservation) { o.Engine, o.Code = "", "engine-unavailable" })
			if err := h.s.Reconcile(h.web); reasonOf(err) != "conflict/ownership_unknown" {
				t.Fatalf("reconcile without a verified engine: %v", err)
			}
			h.observer.set(func(o *ddevObservation) { o.Engine, o.Code = "engine-a", "" })
			if err := h.s.Reconcile(h.web); err != nil || h.receiptExists(h.web) {
				t.Fatalf("reconcile on the recorded engine: %v", err)
			}
			if h.processes.count() != 0 {
				t.Fatalf("reconciliation invoked the manager: %v", h.arguments())
			}
		})
	}
	t.Run("no recorded engine", func(t *testing.T) {
		h := newDDEVHarness(t, viteSurface(skipVite))
		h.storeReceipt(purposeStart, "synthetic-project", "")
		h.supervise()
		if err := h.s.Reconcile(h.web); reasonOf(err) != "conflict/ownership_unknown" || !h.receiptExists(h.web) {
			t.Fatalf("reconcile without a recorded engine: %v", err)
		}
	})
}

// The review's reproduction B: the record key and surface stay, the source
// now names another project or root. Absence of the new project clears
// nothing about the recorded one; reconciliation observes the receipt's own
// name and root.
func TestReconcileObservesTheRecordedProjectNotTheCurrentDeclaration(t *testing.T) {
	other := t.TempDir()
	for label, change := range map[string]func(h *ddevHarness) []Installed{
		"renamed": func(h *ddevHarness) []Installed {
			facts := ddevFacts()
			facts.Name = "renamed-project"
			return h.ddevDeclared(facts, viteSurface(skipVite))
		},
		"moved": func(h *ddevHarness) []Installed {
			records := h.ddevDeclared(ddevFacts(), viteSurface(skipVite))
			for i := range records {
				records[i].Root, records[i].Cwd = other, other
			}
			return records
		},
	} {
		for _, purpose := range []string{purposeExternalStop, purposeStart} {
			t.Run(label+" "+purpose, func(t *testing.T) {
				h := newDDEVHarness(t, viteSurface(skipVite))
				h.storeReceipt(purpose, "synthetic-project", "engine-a")
				h.source.set(change(h), nil)
				recorded := "synthetic-project@" + h.root
				left := true
				var mu sync.Mutex
				h.observer.set(func(o *ddevObservation) {})
				h.observer.mu.Lock()
				h.observer.project = func(name, root string, o *ddevObservation) {
					mu.Lock()
					defer mu.Unlock()
					o.Containers = nil
					if name+"@"+root == recorded && left {
						o.Containers = []ddevContainer{container(0, "web", "running", "healthy")}
					}
				}
				h.observer.mu.Unlock()
				h.supervise()
				if err := h.s.Reconcile(h.web); reasonOf(err) != "conflict/ownership_unknown" || !h.receiptExists(h.web) {
					t.Fatalf("reconcile through the current declaration: %v", err)
				}
				asked := h.observer.targets()
				if len(asked) == 0 || asked[len(asked)-1] != recorded {
					t.Fatalf("reconciliation observed %v", asked)
				}
				mu.Lock()
				left = false
				mu.Unlock()
				if err := h.s.Reconcile(h.web); err != nil || h.receiptExists(h.web) {
					t.Fatalf("reconcile of the absent recorded project: %v", err)
				}
				if h.processes.count() != 0 {
					t.Fatalf("reconciliation invoked the manager: %v", h.arguments())
				}
			})
		}
	}
}

// A receipt whose identity contradicts itself is unreadable: it reserves
// every root and is never reconciled.
func TestContradictoryReceiptIsNeverReconciled(t *testing.T) {
	h := newDDEVHarness(t, viteSurface(skipVite))
	directory, err := ensureDirectories(h.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	stored := receipt{ID: h.web, RunID: "x-0123456789abcdef", Epoch: "e-earlier", Stage: stageUnresolved, Manager: ManagerDDEV, Kind: kindSession, Root: h.root,
		RecordKey: siteKey, SurfaceID: "web", Name: "synthetic-project", Engine: "engine-a", Schema: receiptSchema, Children: []childReceipt{}}
	// The writer refuses such a receipt; it can only be found on disk.
	if writeReceipt(directory, stored) == nil {
		t.Fatal("a contradictory receipt was written")
	}
	data, _ := json.Marshal(stored)
	if err = writePrivate(receiptPath(directory, h.web), data); err != nil {
		t.Fatal(err)
	}
	h.observer.set(func(o *ddevObservation) { o.Containers = nil })
	h.supervise()
	if err := h.s.Reconcile(h.web); reasonOf(err) != "conflict/ownership_unknown" || !h.receiptExists(h.web) {
		t.Fatalf("reconcile of a contradictory receipt: %v", err)
	}
	if item := h.entry(h.web); item.CanStart || item.State != StateUnknown {
		t.Fatalf("entry: %+v", item)
	}
}

// The coordinator's clarification: a declared DDEV surface without up is a
// typed, identified row with Start disabled, so an explicit Stop never
// depends on a startup command. A command surface without up still offers
// nothing, and no surface is invented for a manifest without one.
func TestDDEVSurfaceWithoutUpIsAStopOnlyRow(t *testing.T) {
	requireNativeCatalogue(t)
	h := newHarness(t)
	tree := newSourceTree(t)
	managed := tree.project("managed", manifest("managed", "  - id: web\n    url: "+webURL+"\n"))
	tree.project("plain", manifest("plain", "  - id: dev\n    url: http://127.0.0.1:39160/\n"))
	empty := tree.project("empty", "schema: cag-project/2\nname: empty\ncatalogue:\n  id: empty\n  summary: Synthetic project\n")
	tree.ddev[managed], tree.ddev[empty] = [2]bool{true, true}, [2]bool{true, true}
	source := tree.source()
	source.facts = func(string) adapters.DDEVSourceFacts { return ddevFacts() }
	source.path = filepath.Dir(h.bin("ddev"))
	records, err := source.Resolve()
	if err != nil || len(records) != 1 {
		t.Fatalf("resolve: %v %s", err, surfaceIDs(records))
	}
	if web := records[0]; web.Manager != ManagerDDEV || web.RecordKey != "project:managed@managed" || web.SurfaceID != "web" || web.source.unsupported != ReasonSourceUnavailable ||
		!web.source.ddev.identified || web.source.notes[0] != noteNoStartup || web.sessionCommand() {
		t.Fatalf("row: %+v %+v", web, web.source)
	}

	d := newDDEVHarness(t, declaredSurface{id: "web", url: webURL})
	d.supervise()
	idle := d.await(d.web, "observed", func(e Entry) bool { return e.State == StateStopped && e.Reason == ReasonSourceUnavailable })
	if idle.CanStart || idle.CanStop || !hasNote(idle, noteNoStartup) {
		t.Fatalf("idle: %+v", idle)
	}
	if _, err := d.do(d.web, ActionStart); err == nil {
		t.Fatal("a surface without up started")
	}
	d.runningElsewhere("unhealthy")
	external := d.await(d.web, "external", func(e Entry) bool { return e.State == StateExternal && e.CanStop })
	if external.CanStart {
		t.Fatalf("external: %+v", external)
	}
	d.processes.prepare = func(_ launch, c *fakeChild) {
		d.observer.set(func(o *ddevObservation) { o.Containers = nil })
		c.exit(true, true)
	}
	d.do(d.web, ActionStop)
	d.await(d.web, "stopped", func(e Entry) bool { return e.State == StateStopped && !e.CanStop })
	if got := strings.Join(d.arguments(), "|"); got != "--skip-hooks stop" || d.receiptExists(d.web) {
		t.Fatalf("invocations: %s", got)
	}
}

// The review's accepted-crash case: Act stored the accepted receipt of a
// DDEV Start and the supervisor ended before the first announcement. That
// receipt has no engine, no pending spawn and no process. After a restart it
// still reserves the root, and reconciliation clears it without an engine,
// because the manager was provably never invoked. Every shape in which a
// spawn could have happened still needs the recorded engine.
func TestNeverInvokedDDEVStartReconcilesAfterARestart(t *testing.T) {
	h := newDDEVHarness(t, viteSurface(skipVite))
	h.supervise()
	h.await(h.web, "startable", func(e Entry) bool { return e.CanStart })
	path := receiptPath(ControlDirectory(h.stateDir), h.web)
	// The admission observation waits until the accepted receipt is taken,
	// then finds no engine, so nothing is spawned.
	h.observer.mu.Lock()
	if _, err := h.do(h.web, ActionStart); err != nil {
		h.observer.mu.Unlock()
		t.Fatal(err)
	}
	accepted, err := os.ReadFile(path)
	h.observer.next.Engine, h.observer.next.Code = "", "engine-unavailable"
	h.observer.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	h.await(h.web, "refused", func(e Entry) bool { return e.State != StateStarting })
	if err = h.s.Close(); err != nil {
		t.Fatal(err)
	}
	// What a crash right after acceptance leaves behind.
	if err = os.WriteFile(path, accepted, 0600); err != nil {
		t.Fatal(err)
	}
	initial := h.receipt(h.web)
	if initial.Stage != stageAccepted || initial.Engine != "" || initial.Pending != "" || len(initial.Children) != 0 || initial.Kind != kindManager || initial.Purpose != purposeStart {
		t.Fatalf("accepted receipt: %+v", initial)
	}
	h.supervise()
	if item := h.entry(h.web); item.State != StateUnknown || item.CanStart || item.CanStop {
		t.Fatalf("after restart: %+v", item)
	}
	directory := ControlDirectory(h.stateDir)
	for label, change := range map[string]func(r *receipt){
		"announced first spawn": func(r *receipt) { r.Stage, r.Pending = stageIntent, "start" },
		"recorded spawn": func(r *receipt) {
			r.Stage, r.Children = stageOwned, []childReceipt{{Phase: "start", PID: 4990, Start: 1}}
		},
		"unresolved without one":  func(r *receipt) { r.Stage = stageUnresolved },
		"owned without a process": func(r *receipt) { r.Stage = stageOwned },
	} {
		possible := initial
		change(&possible)
		if err = writeReceipt(directory, possible); err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		if err = h.s.Reconcile(h.web); reasonOf(err) != "conflict/ownership_unknown" || !h.receiptExists(h.web) {
			t.Fatalf("%s without a recorded engine: %v", label, err)
		}
	}
	if err = os.WriteFile(path, accepted, 0600); err != nil {
		t.Fatal(err)
	}
	if err = h.s.Reconcile(h.web); err != nil || h.receiptExists(h.web) {
		t.Fatalf("reconcile of a never invoked start: %v", err)
	}
	if h.processes.count() != 0 {
		t.Fatalf("the manager was invoked: %v", h.arguments())
	}
}

// The review's 257-container case: an explicit Stop binds web, database and
// auxiliary containers beyond the earlier receipt cap, ends uncertain and the
// supervisor restarts. The receipt is read back whole and reserves only its
// own root; reconciliation proves absence of the recorded project as usual.
func TestExternalStopOfManyContainersStaysReadableAcrossARestart(t *testing.T) {
	h := newDDEVHarness(t, viteSurface(skipVite))
	h.runningElsewhere("healthy")
	h.observer.set(func(o *ddevObservation) {
		for i := 0; len(o.Containers) < 257; i++ {
			auxiliary := ddevContainer{ID: fmt.Sprintf("%064x", i), Service: "worker", State: "exited", OneOff: true}
			o.Containers = append(o.Containers, auxiliary)
		}
	})
	h.supervise()
	h.await(h.web, "external", func(e Entry) bool { return e.State == StateExternal && e.CanStop })
	h.processes.prepare = func(_ launch, c *fakeChild) {
		h.observer.set(func(o *ddevObservation) { o.Containers = o.Containers[:1] })
		c.exit(true, true)
	}
	h.do(h.web, ActionStop)
	h.await(h.web, "unknown", settled(StateUnknown))
	if stored := h.receipt(h.web); len(stored.Containers) != 257 || stored.Purpose != purposeExternalStop {
		t.Fatalf("receipt holds %d containers", len(stored.Containers))
	}
	h.s.Close()
	h.supervise()
	if item := h.entry(h.web); item.State != StateUnknown || item.CanStop || item.CanStart {
		t.Fatalf("after restart: %+v", item)
	}
	if stored := h.receipt(h.web); len(stored.Containers) != 257 {
		t.Fatalf("receipt after restart holds %d containers", len(stored.Containers))
	}
	if err := h.s.Reconcile(h.web); reasonOf(err) != "conflict/ownership_unknown" {
		t.Fatalf("reconcile with a container: %v", err)
	}
	h.observer.set(func(o *ddevObservation) { o.Containers = nil })
	if err := h.s.Reconcile(h.web); err != nil || h.receiptExists(h.web) {
		t.Fatalf("reconcile: %v", err)
	}
}

func TestDDEVManagerSymlinkReplacementInvalidatesTheExactPin(t *testing.T) {
	h := newHarness(t)
	binary := h.bin("ddev")
	data, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"manager-a", "manager-b"} {
		dir := filepath.Join(filepath.Dir(binary), name)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "ddev"), data, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(binary); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("manager-a/ddev", binary); err != nil {
		t.Fatal(err)
	}
	record := h.ddevDeclared(ddevFacts(), plainSurface("web", plainUp))[0]
	if record.DDEV.Version != "v1.25.5" || record.source.unsupported != "" || !record.managerIdentity(newFileHasher()) {
		t.Fatalf("exact pin not admitted: %+v", record)
	}
	if err := os.Remove(binary); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("manager-b/ddev", binary); err != nil {
		t.Fatal(err)
	}
	if record.managerIdentity(newFileHasher()) {
		t.Fatal("same-content symlink replacement retained authority")
	}
}

func TestDDEVGlobalRefusalPreventsStartAndPreservesUnresolvedStop(t *testing.T) {
	refused := func(o *ddevObservation) {
		o.Code, o.LocalOnly, o.HooksAbsent, o.Inputs = "global-overrides-unsupported", false, false, ""
	}
	t.Run("before start", func(t *testing.T) {
		h := newDDEVHarness(t, plainSurface("web", "ddev --skip-hooks start"))
		h.supervise()
		h.observer.set(refused)
		h.do(h.web, ActionStart)
		// The idle poll can already have replaced the failed action state
		// with unknown. Both must keep the same refusal and zero authority.
		h.await(h.web, "refused", func(e Entry) bool {
			return (e.State == StateFailed || e.State == StateUnknown) && e.Reason == ReasonEngineUnverified && !e.CanStart && !e.CanStop
		})
		if h.processes.count() != 0 || h.receiptExists(h.web) {
			t.Fatal("refused global config reached a manager")
		}
	})
	t.Run("between environment and app", func(t *testing.T) {
		h := newDDEVHarness(t, viteSurface(skipVite))
		h.supervise()
		h.scriptedManager()
		scripted := h.processes.prepare
		h.processes.prepare = func(l launch, c *fakeChild) {
			scripted(l, c)
			if l.Args[len(l.Args)-1] == "start" {
				h.observer.set(refused)
			}
		}
		h.do(h.web, ActionStart)
		e := h.await(h.web, "unresolved", settled(StateUnknown))
		if h.processes.count() != 1 || !h.receiptExists(h.web) || e.CanStart || e.CanStop {
			t.Fatalf("unresolved: %+v %v", e, h.arguments())
		}
	})
	t.Run("before stop", func(t *testing.T) {
		h := newDDEVHarness(t, plainSurface("web", "ddev --skip-hooks start"))
		h.supervise()
		h.scriptedManager()
		h.do(h.web, ActionStart)
		h.await(h.web, "running", settled(StateRunning))
		h.observer.set(refused)
		h.do(h.web, ActionStop)
		e := h.await(h.web, "unresolved", settled(StateUnknown))
		if h.processes.count() != 1 || !h.receiptExists(h.web) || e.CanStart || e.CanStop {
			t.Fatalf("unresolved: %+v %v", e, h.arguments())
		}
	})
}

// Exercise real source parsing through the record/action seam: 1.25.5's
// missing-config autoconfiguration and corrupt-registry repair must never be
// reached. The existing synthetic harness supplies every process seam.
func TestDDEVUnpreparedSourcesNeverInvokeTheManager(t *testing.T) {
	requireNativeCatalogue(t)
	for _, problem := range []string{"missing config", "missing registry", "corrupt registry", "duplicate registry"} {
		t.Run(problem, func(t *testing.T) {
			h := newDDEVHarness(t, plainSurface("web", "ddev --skip-hooks start"))
			home := filepath.Join(filepath.Dir(h.root), "home")
			directory := filepath.Join(home, ".ddev")
			if err := os.MkdirAll(directory, 0700); err != nil {
				t.Fatal(err)
			}
			global, registry := filepath.Join(directory, "global_config.yaml"), filepath.Join(directory, "project_list.yaml")
			if err := os.WriteFile(global, []byte("last_started_version: v1.25.5\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(registry, []byte("synthetic-project:\n  approot: "+h.root+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if f := adapters.ReadDDEVSource(home, h.root); !f.Decided || !f.Registered {
				t.Fatalf("baseline: %+v", f)
			}
			switch problem {
			case "missing config":
				if err := os.Remove(filepath.Join(h.root, ".ddev", "config.yaml")); err != nil {
					t.Fatal(err)
				}
			case "missing registry":
				if err := os.Remove(registry); err != nil {
					t.Fatal(err)
				}
			case "corrupt registry":
				if err := os.WriteFile(registry, []byte("[invalid"), 0600); err != nil {
					t.Fatal(err)
				}
			case "duplicate registry":
				if err := os.WriteFile(registry, []byte("synthetic-project:\n  approot: "+h.root+"\ncopy:\n  approot: "+h.root+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			h.source.set(h.ddevDeclared(adapters.ReadDDEVSource(home, h.root), plainSurface("web", "ddev --skip-hooks start")), nil)
			h.supervise()
			if e := h.entry(h.web); e.CanStart || e.Manager != ManagerDDEV {
				t.Fatalf("unprepared source admitted: %+v", e)
			}
			if _, err := h.do(h.web, ActionStart); reasonOf(err) != "conflict/not_permitted" {
				t.Fatalf("unprepared Start: %v", err)
			}
			if h.processes.count() != 0 || h.sessions.count() != 0 || h.receiptExists(h.web) {
				t.Fatal("unprepared source executed a manager or shell")
			}
		})
	}
}
