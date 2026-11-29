//go:build unix

package control

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/adapters"
	"github.com/jochenrieger/aid/internal/platform"
)

// Everything here is synthetic: temporary catalogue and checkout trees,
// injected DDEV source facts, a fake manager observer and fake children. No
// DDEV, Docker, engine, registry or customer project is touched.

const nestedUp = "cd website && ddev --skip-hooks start"

func TestNestedDDEVFormIsExact(t *testing.T) {
	for up, want := range map[string]string{
		nestedUp: "website",
		"  cd Site_2-a && ddev --skip-hooks start \n":                   "Site_2-a",
		"cd " + strings.Repeat("a", 64) + " && ddev --skip-hooks start": strings.Repeat("a", 64),
	} {
		if child, ok := parseNestedDDEVUp(up); !ok || child != want {
			t.Errorf("%q: %q %v", up, child, ok)
		}
	}
	for _, up := range []string{
		"cd ../website && ddev --skip-hooks start", "cd /abs && ddev --skip-hooks start", "cd 'website' && ddev --skip-hooks start",
		"cd \"website\" && ddev --skip-hooks start", "cd website  && ddev --skip-hooks start", "cd  website && ddev --skip-hooks start",
		"cd website\t&& ddev --skip-hooks start", "cd website && ddev start", "cd website && ddev --skip-hooks start && ddev --skip-hooks vite",
		"cd website && ddev --skip-hooks start; true", "cd website && ddev --skip-hooks start && pnpm dev", "cd web/site && ddev --skip-hooks start",
		"cd .website && ddev --skip-hooks start", "cd . && ddev --skip-hooks start", "cd -P && ddev --skip-hooks start", "cd wébsite && ddev --skip-hooks start",
		"cd $HOME && ddev --skip-hooks start", "cd web\\site && ddev --skip-hooks start", "cd website && DDEV --skip-hooks start",
		"cd " + strings.Repeat("a", 65) + " && ddev --skip-hooks start", "cd website\n&& ddev --skip-hooks start", "(cd website && ddev --skip-hooks start)",
		"cd website && ddev --skip-hooks start\nrm -rf x", "cd website && ddev --skip-hooks --skip-hooks start",
	} {
		if child, ok := parseNestedDDEVUp(up); ok {
			t.Errorf("%q accepted as %q", up, child)
		}
	}
}

// nestedTree is a synthetic catalogue project whose child holds a Git
// repository with its own DDEV configuration.
type nestedTree struct {
	*sourceTree
	wrapper string
	asked   []string
	facts   adapters.DDEVSourceFacts
}

func nestedSurfaces(url, up string) string {
	return "  - id: web\n    url: " + url + "\n    up: \"" + up + "\"\n    health:\n      - /\n"
}

func newNestedTree(t *testing.T, surfaces string) *nestedTree {
	t.Helper()
	tree := &nestedTree{sourceTree: newSourceTree(t), facts: ddevFacts()}
	// The customer configuration keeps a setup hook; the nested form skips it.
	tree.facts.HooksAbsent = false
	tree.wrapper = tree.project("wrapper", manifest("wrapper", surfaces))
	for _, directory := range []string{"website/.git", "website/.ddev"} {
		if err := os.MkdirAll(filepath.Join(tree.wrapper, directory), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return tree
}

func (n *nestedTree) child() string { return filepath.Join(n.wrapper, "website") }

// resolver is the catalogue source with the synthetic manager and the
// injected facts, recording the directories they are read for.
func (n *nestedTree) resolver(exclude ...string) *catalogueSource {
	n.t.Helper()
	source := n.source(exclude...)
	bin := filepath.Join(n.base, "bin")
	os.MkdirAll(bin, 0700)
	os.WriteFile(filepath.Join(bin, "ddev"), []byte("synthetic manager binary\n"), 0700)
	previous := managerBuild
	managerBuild = func(io.ReaderAt) (string, string, error) { return ddevCommand, ddevVersion, nil }
	n.t.Cleanup(func() { managerBuild = previous })
	source.path = bin
	source.facts = func(root string) adapters.DDEVSourceFacts {
		n.asked = append(n.asked, "direct "+root)
		return n.facts
	}
	source.nestedFacts = func(root string, directory fileIdentity) adapters.DDEVSourceFacts {
		info, err := os.Lstat(root)
		if id, ok := identityOf(info); err != nil || !ok || id != directory {
			n.t.Errorf("facts of %s asked with an identity that is not its own", root)
		}
		n.asked = append(n.asked, "nested "+root)
		return n.facts
	}
	return source
}

func (n *nestedTree) resolve(source *catalogueSource) []Installed {
	n.t.Helper()
	records, err := source.Resolve()
	if err != nil {
		n.t.Fatal(err)
	}
	return records
}

// The wrapper keeps its row and surface; the child is the runtime root the
// facts, the observer and the manager get. The manager's invocations are the
// fixed hook-skipping ones, whatever hooks the child configures.
func TestNestedDDEVDeclarationRunsInTheProvenChild(t *testing.T) {
	requireNativeCatalogue(t)
	tree := newNestedTree(t, nestedSurfaces(webURL, nestedUp))
	records := tree.resolve(tree.resolver())
	if len(records) != 1 {
		t.Fatalf("records: %s", surfaceIDs(records))
	}
	record := records[0]
	if record.Manager != ManagerDDEV || record.RecordKey != "project:wrapper@wrapper" || record.SurfaceID != "web" || record.Root != tree.child() || record.Cwd != tree.child() ||
		record.source.unsupported != "" || !record.source.ddev.identified || record.DDEV.Name != "synthetic-project" || record.DDEV.Vite || !hasNoteIn(record, noteHooksSkipped) {
		t.Fatalf("record: %+v %+v", record.Enrollment, record.source)
	}
	if strings.Join(ddevArguments(record, "start"), " ") != "--skip-hooks start" || strings.Join(ddevArguments(record, "stop"), " ") != "--skip-hooks stop" {
		t.Fatal("the nested form runs hooks")
	}
	if strings.Join(tree.asked, "|") != "nested "+tree.child() {
		t.Fatalf("facts read for: %v", tree.asked)
	}
	// The same declaration resolves to the same binding; a wrong address
	// stays a typed row without Start and never becomes a command.
	again := tree.resolve(tree.resolver())
	if again[0].Snapshot != record.Snapshot {
		t.Fatal("an unchanged nested declaration changed its binding")
	}
	os.WriteFile(filepath.Join(tree.wrapper, manifestName), []byte(manifest("wrapper", nestedSurfaces("http://127.0.0.1:39170/", nestedUp))), 0644)
	wrong := tree.resolve(tree.resolver())
	if len(wrong) != 1 || wrong[0].Manager != ManagerDDEV || wrong[0].source.unsupported != ReasonSourceUnavailable || !hasNoteIn(wrong[0], noteRouting) || wrong[0].Root != tree.child() {
		t.Fatalf("wrong address: %+v %+v", wrong, wrong[0].source)
	}
}

func hasNoteIn(record Installed, note string) bool {
	for _, value := range record.source.notes {
		if value == note {
			return true
		}
	}
	return false
}

// Every nested target that cannot be proven is a row without Start and
// without a Stop target, at the wrapper's root, and its facts are never read.
func TestNestedDDEVRefusesWhatItCannotProve(t *testing.T) {
	requireNativeCatalogue(t)
	link := func(n *nestedTree, rel string) {
		path := filepath.Join(n.child(), rel)
		if rel == "" {
			path = n.child()
		}
		moved := filepath.Join(n.base, "moved-"+filepath.Base(path))
		if err := os.Rename(path, moved); err != nil {
			n.t.Fatal(err)
		}
		if err := os.Symlink(moved, path); err != nil {
			n.t.Fatal(err)
		}
	}
	cases := map[string]struct {
		change  func(n *nestedTree) []string
		note    string
		exclude bool
	}{
		"missing child": {change: func(n *nestedTree) []string { os.RemoveAll(n.child()); return nil }, note: noteNestedUnproven},
		"child link":    {change: func(n *nestedTree) []string { link(n, ""); return nil }, note: noteNestedUnproven},
		"child file":    {change: func(n *nestedTree) []string { os.RemoveAll(n.child()); os.WriteFile(n.child(), nil, 0600); return nil }, note: noteNestedUnproven},
		".git link":     {change: func(n *nestedTree) []string { link(n, ".git"); return nil }, note: noteNestedUnproven},
		"gitfile": {change: func(n *nestedTree) []string {
			os.RemoveAll(filepath.Join(n.child(), ".git"))
			os.WriteFile(filepath.Join(n.child(), ".git"), []byte("gitdir: /x\n"), 0600)
			return nil
		}, note: noteNestedUnproven},
		"no repository": {change: func(n *nestedTree) []string { os.RemoveAll(filepath.Join(n.child(), ".git")); return nil }, note: noteNestedUnproven},
		".ddev link":    {change: func(n *nestedTree) []string { link(n, ".ddev"); return nil }, note: noteNestedUnproven},
		"child manifest": {change: func(n *nestedTree) []string {
			os.WriteFile(filepath.Join(n.child(), manifestName), []byte("schema: cag-project/2\n"), 0600)
			return nil
		}, note: noteNestedOwner},
		"catalogue root at the child": {change: func(n *nestedTree) []string {
			n.row("website", n.child())
			return nil
		}, note: noteNestedOwner},
		"catalogue root below the child": {change: func(n *nestedTree) []string {
			os.MkdirAll(filepath.Join(n.child(), "app"), 0700)
			n.row("app", filepath.Join(n.child(), "app"))
			return nil
		}, note: noteNestedOwner},
		"two rows claim the child": {change: func(n *nestedTree) []string {
			n.row("website", n.child())
			n.rows = append(n.rows, map[string]any{"id": "project:other", "record_key": "project:other@other", "name": "other", "kind": "project", "repository": n.child()})
			return nil
		}, note: noteNestedOwner},
		"this application": {change: func(n *nestedTree) []string { return []string{filepath.Join(n.child(), "bin", "aid-control")} }, note: noteNestedUnproven, exclude: true},
	}
	for label, c := range cases {
		t.Run(label, func(t *testing.T) {
			tree := newNestedTree(t, nestedSurfaces(webURL, nestedUp))
			exclude := c.change(tree)
			records := tree.resolve(tree.resolver(exclude...))
			for _, record := range records {
				if record.RecordKey != "project:wrapper@wrapper" {
					continue
				}
				if record.Manager != ManagerDDEV || record.Root != tree.wrapper || record.source.unsupported != ReasonAdmissionIncomplete || !hasNoteIn(record, c.note) ||
					record.source.ddev.identified || record.DDEV.Name != "" || record.source.ddev.nested != nil {
					t.Fatalf("record: %+v %+v", record.Enrollment, record.source)
				}
			}
			if len(tree.asked) != 0 {
				t.Fatalf("facts read for an unproven child: %v", tree.asked)
			}
		})
	}
	t.Run("without a facts reader", func(t *testing.T) {
		tree := newNestedTree(t, nestedSurfaces(webURL, nestedUp))
		source := tree.resolver()
		source.nestedFacts = nil
		if records := tree.resolve(source); len(records) != 1 || records[0].source.ddev.identified || records[0].source.unsupported == "" {
			t.Fatalf("records: %+v", records)
		}
	})
}

// A child replaced between its metadata read and its open is refused, even
// where the link put in its place leads to the very directory just read.
func TestNestedDDEVRefusesAReplacementBetweenReadAndOpen(t *testing.T) {
	requireNativeCatalogue(t)
	tree := newNestedTree(t, nestedSurfaces(webURL, nestedUp))
	source := tree.resolver()
	reader := &stepReader{inner: systemDirectories}
	done := false
	reader.step = func(op, name string) {
		if !done && op == "open" && name == "website" {
			done = true
			moved := filepath.Join(tree.wrapper, "website-old")
			os.Rename(tree.child(), moved)
			os.Symlink("website-old", tree.child())
		}
	}
	source.directories = reader
	records := tree.resolve(source)
	if !done || len(records) != 1 || records[0].source.ddev.identified || !hasNoteIn(records[0], noteNestedUnproven) || reader.open != 0 {
		t.Fatalf("records: %+v, %d open", records, reader.open)
	}
	reader = &stepReader{inner: systemDirectories, entry: func(name string, e platform.DirectoryEntry) platform.DirectoryEntry {
		if name == ".git" {
			e.Device++
		}
		return e
	}}
	source.directories = reader
	if records := tree.resolve(source); records[0].source.ddev.identified || reader.open != 0 {
		t.Fatal("a .git directory on another device was accepted")
	}
}

// Text that names DDEV at a root DDEV does not manage never becomes a
// command record, also with a loopback address; ordinary commands of the
// same declaration are unchanged and keep every local address.
func TestDDEVIntentNeverFallsBackToTheCommandManager(t *testing.T) {
	requireNativeCatalogue(t)
	intents := []string{
		"cd website && ddev start", "cd ../website && ddev --skip-hooks start", "ddev start", "ddev --skip-hooks start", "DDEV start",
		"cd website && ddev --skip-hooks start && pnpm dev", "cd website && ddev --skip-hooks start && ddev --skip-hooks vite", "sh -c 'cd website; ddev start'",
		"./bin/ddev-up", "cd website && Ddev --skip-hooks start",
	}
	surfaces := "  - id: dev\n    url: http://127.0.0.1:39171/\n    up: pnpm dev\n"
	for i, up := range intents {
		surfaces += "  - id: intent-" + itoa(i) + "\n    url: http://127.0.0.1:" + itoa(39180+i) + "/\n    up: \"" + up + "\"\n    health:\n      - /\n"
	}
	tree := newNestedTree(t, surfaces)
	records := tree.resolve(tree.resolver())
	if len(records) != len(intents)+1 {
		t.Fatalf("records: %s", surfaceIDs(records))
	}
	reserved := []Installed{}
	for _, record := range records {
		if record.SurfaceID == "dev" {
			if record.Manager != ManagerCommand || record.source.command != "pnpm dev" || len(record.source.project) != len(intents)+1 {
				t.Fatalf("command: %+v %+v", record.Enrollment, record.source)
			}
			continue
		}
		if record.Manager != ManagerDDEV || record.source.unsupported != ReasonSourceUnavailable || !hasNoteIn(record, noteFormUnsupported) || record.source.ddev.identified ||
			record.DDEV.Name != "" || record.Root != tree.wrapper || record.sessionCommand() {
			t.Fatalf("%s: %+v %+v", record.SurfaceID, record.Enrollment, record.source)
		}
		reserved = append(reserved, record)
	}
	if len(tree.asked) != 0 {
		t.Fatalf("facts read: %v", tree.asked)
	}
	// Nothing of them can be started or stopped: no shell, no session, no
	// manager.
	h := newSourceHarness(t)
	for i := range reserved {
		reserved[i].Root, reserved[i].Cwd = h.root, h.root
	}
	h.source.set(reserved, nil)
	h.supervise()
	for _, record := range reserved {
		item := h.entry(record.ID)
		if item.CanStart || item.CanStop {
			t.Fatalf("%s: %+v", record.SurfaceID, item)
		}
		if _, err := h.act(record.ID, ActionStart); err == nil {
			t.Fatalf("%s started", record.SurfaceID)
		}
	}
	if h.sessions.count() != 0 || h.processes.count() != 0 {
		t.Fatal("a DDEV declaration reached a shell or a manager")
	}
}

// A changed child, a new catalogue owner or a manifest in the child is seen
// by the immediate revalidation and by the next resolution's binding.
func TestNestedPlacementIsProvenAgain(t *testing.T) {
	requireNativeCatalogue(t)
	for label, change := range map[string]func(n *nestedTree){
		"replaced child": func(n *nestedTree) {
			os.Rename(n.child(), filepath.Join(n.wrapper, "website-old"))
			os.MkdirAll(filepath.Join(n.child(), ".git"), 0700)
			os.MkdirAll(filepath.Join(n.child(), ".ddev"), 0700)
		},
		"replaced repository": func(n *nestedTree) {
			os.Rename(filepath.Join(n.child(), ".git"), filepath.Join(n.child(), ".git-old"))
			os.MkdirAll(filepath.Join(n.child(), ".git"), 0700)
		},
		"new catalogue owner": func(n *nestedTree) {
			n.row("website", n.child())
			n.publish()
		},
		"child manifest": func(n *nestedTree) {
			os.WriteFile(filepath.Join(n.child(), manifestName), []byte("schema: cag-project/2\n"), 0600)
		},
	} {
		t.Run(label, func(t *testing.T) {
			tree := newNestedTree(t, nestedSurfaces(webURL, nestedUp))
			source := tree.resolver()
			accepted := tree.resolve(source)[0]
			placement := accepted.source.ddev.nested
			if placement == nil || !source.nestedCurrent(placement) {
				t.Fatal("the unchanged placement was not proven again")
			}
			// Ordinary content changes in the child keep the placement.
			os.WriteFile(filepath.Join(tree.child(), "index.php"), []byte("<?php\n"), 0600)
			os.MkdirAll(filepath.Join(tree.child(), ".git", "refs"), 0700)
			if !source.nestedCurrent(placement) {
				t.Fatal("an ordinary edit invalidated the placement")
			}
			change(tree)
			if source.nestedCurrent(placement) {
				t.Fatal("a changed placement was proven again")
			}
			if again := tree.resolve(source)[0]; again.Snapshot == accepted.Snapshot || sameStopIdentity(accepted, again) {
				t.Fatal("a changed placement kept its binding")
			}
		})
	}
}

// placementSource is the fake source with an injected answer for the
// immediate revalidation of a nested placement.
type placementSource struct {
	*fakeSource
	mu       sync.Mutex
	proven   bool
	asked    int
	onProven func()
}

func (p *placementSource) nestedCurrent(n *nestedDDEV) bool {
	p.mu.Lock()
	hook := p.onProven
	p.mu.Unlock()
	if hook != nil {
		hook()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.asked++
	return p.proven && n != nil
}

func (p *placementSource) set(proven bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.proven = proven
}

type nestedHarness struct {
	*ddevHarness
	placement *placementSource
	child     string
}

func newNestedHarness(t *testing.T) *nestedHarness {
	t.Helper()
	h := &nestedHarness{ddevHarness: newDDEVHarness(t)}
	h.placement = &placementSource{fakeSource: h.source, proven: true}
	h.child = filepath.Join(h.root, "website")
	h.source.set(h.nestedDeclared("proof-a"), nil)
	return h
}

// nestedDeclared builds the record of a proven nested placement through the
// real record builder, with injected facts and the synthetic manager.
func (h *nestedHarness) nestedDeclared(proof string) []Installed {
	facts := ddevFacts()
	facts.HooksAbsent = false
	return h.nestedDeclaredWith(proof, facts)
}

func (h *nestedHarness) nestedDeclaredWith(proof string, facts adapters.DDEVSourceFacts) []Installed {
	source := &catalogueSource{path: filepath.Dir(h.bin("ddev")), hasher: newFileHasher()}
	nested := &nestedDDEV{wrapper: h.root, child: "website", proof: proof}
	surface := declaredSurface{id: "web", url: webURL, up: nestedUp, health: []string{"/"}}
	record := source.ddevRecord(catalogueProject{id: "project:site", recordKey: siteKey, root: h.root}, declaredManifest{name: "site", catalogueID: "site", usable: true, surfaces: []declaredSurface{surface}},
		surface, ddevPlacement{root: nested.root(), nestedForm: true, nested: nested}, facts, source.manager)
	record.StartSeconds, record.StopSeconds = 2, 2
	return []Installed{record}
}

func (h *nestedHarness) supervise() *Supervisor {
	h.t.Helper()
	s, err := NewSupervisor(Config{StateDir: h.stateDir, Peers: h.peers, Processes: h.processes, Prober: h.prober, DDEV: h.observer, Source: h.placement, Sessions: h.sessions, Resolver: h.resolver,
		Home: "/synthetic/home", User: "synthetic", TempDir: "/tmp", Path: "/synthetic/tools:/usr/bin", Lang: "en_US.UTF-8",
		Tick: 5 * time.Millisecond, Poll: 2 * time.Millisecond, Grace: 40 * time.Millisecond})
	if err != nil {
		h.t.Fatalf("supervisor: %v", err)
	}
	h.s = s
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

// observedOnlyTheChild reports whether every observation was of the child.
func (h *nestedHarness) observedOnlyTheChild() bool {
	for _, target := range h.observer.targets() {
		if target != "synthetic-project@"+h.child {
			return false
		}
	}
	return len(h.observer.targets()) > 0
}

func TestNestedDDEVOwnedRunUsesTheChildAndFixedInvocations(t *testing.T) {
	h := newNestedHarness(t)
	h.supervise()
	h.scriptedManager()
	initial := h.entry(h.web)
	if !initial.CanStart || initial.Manager != ManagerDDEV || !hasNote(initial, noteHooksSkipped) {
		t.Fatalf("initial: %+v", initial)
	}
	var during receipt
	scripted := h.processes.prepare
	h.processes.prepare = func(l launch, c *fakeChild) {
		if l.Args[len(l.Args)-1] == "stop" {
			during = h.receipt(h.web)
		}
		scripted(l, c)
	}
	h.do(h.web, ActionStart)
	h.await(h.web, "running", settled(StateRunning))
	h.do(h.web, ActionStop)
	h.await(h.web, "stopped", settled(StateStopped))
	if got := strings.Join(h.arguments(), "|"); got != "--skip-hooks start|--skip-hooks stop" {
		t.Fatalf("invocations: %s", got)
	}
	for i := 0; i < h.processes.count(); i++ {
		if started := h.processes.launch(i); started.Path != h.bin("ddev") || started.Dir != h.child {
			t.Fatalf("invocation %d: %+v", i, started)
		}
	}
	if during.Root != h.child || during.RecordKey != siteKey || during.SurfaceID != "web" || during.Name != "synthetic-project" || len(during.Containers) != 2 {
		t.Fatalf("receipt: %+v", during)
	}
	if h.sessions.count() != 0 || !h.observedOnlyTheChild() || h.placement.asked < 2 {
		t.Fatalf("sessions %d, observed %v, revalidated %d", h.sessions.count(), h.observer.targets(), h.placement.asked)
	}
}

// A placement that is no longer proven when the manager would run stops
// that step: no Start in a replaced child, and an owned Stop that cannot
// prove its target keeps its receipt unresolved instead of acting elsewhere.
func TestNestedPlacementDriftNeverRetargetsTheManager(t *testing.T) {
	t.Run("before the start", func(t *testing.T) {
		h := newNestedHarness(t)
		h.supervise()
		h.scriptedManager()
		h.placement.set(false)
		h.do(h.web, ActionStart)
		failed := h.await(h.web, "refused", settled(StateFailed))
		if h.processes.count() != 0 || failed.State == StateRunning {
			t.Fatalf("started: %+v %v", failed, h.arguments())
		}
	})
	t.Run("before the owned stop", func(t *testing.T) {
		h := newNestedHarness(t)
		h.supervise()
		h.scriptedManager()
		h.do(h.web, ActionStart)
		h.await(h.web, "running", settled(StateRunning))
		// The declaration now names another child; the run keeps its own.
		h.source.set(h.nestedDeclared("proof-b"), nil)
		h.placement.set(false)
		h.do(h.web, ActionStop)
		unknown := h.await(h.web, "unresolved", settled(StateUnknown))
		if got := strings.Join(h.arguments(), "|"); got != "--skip-hooks start" || unknown.CanStart || unknown.CanStop {
			t.Fatalf("invocations %s, entry %+v", got, unknown)
		}
		if stored := h.receipt(h.web); stored.Stage != stageUnresolved || stored.Root != h.child {
			t.Fatalf("receipt: %+v", stored)
		}
		// A restart observes only and grants no authority.
		h.s.Close()
		h.supervise()
		time.Sleep(20 * time.Millisecond)
		if restored := h.entry(h.web); restored.State != StateUnknown || restored.CanStop || restored.CanStart || h.processes.count() != 1 {
			t.Fatalf("after restart: %+v", restored)
		}
	})
}

// The contained reader answers undecided facts when a source entry of the
// child is a link, a FIFO or another replaced entry, also one put in place
// right before its open. Such facts never allow a Start, and facts that
// turn undecided after an accepted declaration refuse the next Start
// before the manager runs.
func TestNestedUndecidedSourceFactsRefuseTheManager(t *testing.T) {
	undecided := adapters.DDEVSourceFacts{TLD: "ddev.site", HTTPPort: "80", HTTPSPort: "443", AdditionalHostnames: []string{}}
	t.Run("from the first read", func(t *testing.T) {
		h := newNestedHarness(t)
		h.source.set(h.nestedDeclaredWith("proof-a", undecided), nil)
		h.supervise()
		h.scriptedManager()
		if entry := h.entry(h.web); entry.CanStart || entry.CanStop {
			t.Fatalf("entry: %+v", entry)
		}
		_, err := h.do(h.web, ActionStart)
		time.Sleep(20 * time.Millisecond)
		if err == nil || h.processes.count() != 0 {
			t.Fatalf("error %v, manager ran: %v", err, h.arguments())
		}
	})
	t.Run("after acceptance", func(t *testing.T) {
		h := newNestedHarness(t)
		h.supervise()
		h.scriptedManager()
		if initial := h.entry(h.web); !initial.CanStart {
			t.Fatalf("initial: %+v", initial)
		}
		h.source.set(h.nestedDeclaredWith("proof-a", undecided), nil)
		h.do(h.web, ActionStart)
		time.Sleep(20 * time.Millisecond)
		if h.processes.count() != 0 {
			t.Fatalf("manager ran: %v", h.arguments())
		}
		if entry := h.entry(h.web); entry.CanStart || entry.State == StateRunning {
			t.Fatalf("entry: %+v", entry)
		}
	})
}

func TestNestedExternalStopProvesThePlacementAgain(t *testing.T) {
	t.Run("proven", func(t *testing.T) {
		h := newNestedHarness(t)
		h.runningElsewhere("healthy")
		h.supervise()
		h.await(h.web, "external", func(e Entry) bool { return e.State == StateExternal && e.CanStop })
		h.processes.prepare = func(_ launch, c *fakeChild) {
			h.observer.set(func(o *ddevObservation) { o.Containers = nil })
			c.exit(true, true)
		}
		h.do(h.web, ActionStop)
		h.await(h.web, "stopped", settled(StateStopped))
		if got := strings.Join(h.arguments(), "|"); got != "--skip-hooks stop" || h.processes.launch(0).Dir != h.child || !h.observedOnlyTheChild() {
			t.Fatalf("invocations %s in %s", got, h.processes.launch(0).Dir)
		}
	})
	for label, change := range map[string]func(h *nestedHarness){
		"placement no longer proven": func(h *nestedHarness) { h.placement.set(false) },
		"another proof":              func(h *nestedHarness) { h.source.set(h.nestedDeclared("proof-b"), nil) },
	} {
		t.Run(label+" after acceptance", func(t *testing.T) {
			h := newNestedHarness(t)
			h.runningElsewhere("healthy")
			h.supervise()
			h.await(h.web, "external", func(e Entry) bool { return e.State == StateExternal && e.CanStop })
			h.whileBusy(h.web, func() { change(h) })
			h.do(h.web, ActionStop)
			refused := h.await(h.web, "refused", func(e Entry) bool { return e.State != StateStopping })
			if h.processes.count() != 0 || h.receiptExists(h.web) || refused.State != StateExternal {
				t.Fatalf("refused %+v, invocations %v", refused, h.arguments())
			}
		})
	}
	t.Run("placement lost immediately before the spawn", func(t *testing.T) {
		h := newNestedHarness(t)
		h.runningElsewhere("healthy")
		h.supervise()
		h.await(h.web, "external", func(e Entry) bool { return e.State == StateExternal && e.CanStop })
		// The check after the stored intent passes; the one at the spawn fails.
		checks := 0
		h.placement.onProven = func() {
			h.s.mu.Lock()
			busy := h.s.entries[h.web].busy
			h.s.mu.Unlock()
			if busy {
				if checks++; checks == 2 {
					h.placement.set(false)
				}
			}
		}
		h.do(h.web, ActionStop)
		h.await(h.web, "refused", func(e Entry) bool { return e.State != StateStopping })
		if checks < 2 || h.processes.count() != 0 || h.receiptExists(h.web) {
			t.Fatalf("checks %d, invocations %v", checks, h.arguments())
		}
	})
	t.Run("an idle external project is no drain target", func(t *testing.T) {
		h := newNestedHarness(t)
		h.runningElsewhere("healthy")
		h.supervise()
		h.await(h.web, "external", func(e Entry) bool { return e.State == StateExternal && e.CanStop })
		h.s.StopAll()
		if h.processes.count() != 0 {
			t.Fatal("a runtime drain stopped an external nested project")
		}
	})
}

// The nested run reserves its runtime root against a direct record of the
// same child and the wrapper's other surfaces.
func TestNestedRunReservesTheChildAndTheWrapper(t *testing.T) {
	h := newNestedHarness(t)
	nested := h.nestedDeclared("proof-a")[0]
	// The wrapper's own command surface, and a direct DDEV record of the
	// same child under another catalogue row.
	command := h.declared("pnpm dev")[0]
	command.RecordKey = siteKey
	command.ID = EnrollmentID(siteKey, "dev")
	direct := h.ddevDeclared(ddevFacts(), plainSurface("web", "ddev --skip-hooks start"))[0]
	direct.RecordKey, direct.ID, direct.Root, direct.Cwd = "project:website@website", EnrollmentID("project:website@website", "web"), h.child, h.child
	h.source.set([]Installed{nested, command, direct}, nil)
	h.supervise()
	h.scriptedManager()
	h.do(h.web, ActionStart)
	h.await(h.web, "running", settled(StateRunning))
	if _, err := h.do(command.ID, ActionStart); reasonOf(err) != "conflict/root_busy" {
		t.Fatalf("wrapper command beside the nested run: %v", err)
	}
	// The direct record sees the same running project; its explicit Stop
	// is held back by the nested run's reservation.
	if item := h.entry(direct.ID); item.CanStart || item.CanStop {
		t.Fatalf("direct record beside the nested run: %+v", item)
	}
	if _, err := h.do(direct.ID, ActionStop); err == nil {
		t.Fatal("a direct Stop was accepted beside the nested run")
	}
	if got := strings.Join(h.arguments(), "|"); got != "--skip-hooks start" || h.sessions.count() != 0 {
		t.Fatalf("invocations: %s", got)
	}
}
