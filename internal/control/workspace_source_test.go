//go:build unix

package control

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/catalogueprovider"
	"github.com/jochenrieger/aid/internal/catalogueworker"
	"github.com/jochenrieger/aid/internal/platform"
	"github.com/jochenrieger/aid/internal/setupstore"
	"github.com/jochenrieger/aid/internal/state"
	"github.com/jochenrieger/aid/internal/work"
)

// WorkspaceFixture prepares a private registered capsule; the test chooses
// when its staged and applied records become visible to the supervisor.
func WorkspaceFixture(t *testing.T, dir, rootPath string) (*setupstore.Setup, setupstore.AppliedProvider, func()) {
	t.Helper()
	if !platform.Supported() {
		t.Skip("requires native directory identities")
	}
	installed, err := state.Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	host := installed.HostID
	if err := installed.Close(); err != nil {
		t.Fatal(err)
	}
	identity, err := setupstore.SystemPlatform().Inspect(rootPath)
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
	now := time.Now().UTC()
	stamp := now.Format(time.RFC3339Nano)
	root := setupstore.Root{RootID: rootID, Path: rootPath, Evidence: identity.Evidence(), RegisteredAt: stamp}
	provider := setupstore.Provider{Mode: setupstore.ModeBundled, ProducerID: &producer, RootID: &rootID, StagedAt: stamp}
	sel, _, err := catalogueprovider.Prepare(t.Context(), catalogueprovider.Expectations{HostID: host, StateDirectory: dir, ProducerID: producer}, provider, &root, catalogueprovider.FilesystemDependencies{})
	if err != nil {
		t.Fatal(err)
	}
	applied := sel.Applied(now)
	sel.Close()
	setup := setupstore.Setup{Workspace: setupstore.Workspace{Root: &root}, Provider: &provider, Progress: setupstore.Progress{LastStep: "projects"}, Bindings: []setupstore.Binding{}}
	persist := func() {
		t.Helper()
		data, err := json.Marshal(map[string]any{"version": 1, "revision": 1, "hostId": host, "setup": setup})
		if err != nil {
			t.Fatal(err)
		}
		temp := filepath.Join(dir, state.SetupName+".tmp")
		if err := os.WriteFile(temp, data, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(temp, filepath.Join(dir, state.SetupName)); err != nil {
			t.Fatal(err)
		}
	}
	return &setup, applied, persist
}

// PublishWorkspace collects one generation before returning control to the reader.
func PublishWorkspace(t *testing.T, dir, root string, applied setupstore.AppliedProvider) {
	t.Helper()
	host, err := state.ReadOperatorHostID(dir)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := catalogueworker.Open(t.Context(), catalogueworker.Config{
		StateDirectory: dir, HostID: host, ProducerID: *applied.ProducerID,
		WorkspaceRoot: root, RootID: *applied.RootID, RootEvidence: *applied.RootEvidence,
		CatalogueDirectory: *applied.CatalogueDirectory, CatalogueEvidence: *applied.CatalogueEvidence,
	}, catalogueworker.Dependencies{})
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Close()
	go worker.Run(t.Context())
	for deadline := time.Now().Add(5 * time.Second); ; {
		if _, completed := worker.AttemptSeqs(); completed > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("catalogue publication timed out", worker.LastError())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := worker.LastError(); err != nil {
		t.Fatal(err)
	}
}

func TestWorkspaceSourceRequiresMatchingAppliedCapsuleAndWorkspace(t *testing.T) {
	h := newHarness(t)
	setup, applied, persist := WorkspaceFixture(t, h.stateDir, h.root)
	root := setup.Workspace.Root
	rootPath := root.Path
	cfg := Config{StateDir: h.stateDir}
	src := cfg.UseWorkspaceSource()
	defer src.Close()
	if p, ok := src.SourceContext(); !ok || p != work.NoneContext() {
		t.Fatal("missing setup activated a source")
	}
	persist()
	if p, ok := src.SourceContext(); !ok || p != work.NoneContext() {
		t.Fatal("staged selection activated a source")
	}
	setup.AppliedProvider = &applied
	persist()
	reader := work.New(work.Config{Directory: *applied.CatalogueDirectory, CatalogueEvidence: applied.CatalogueEvidence})
	defer reader.Close()
	want, ok := reader.SourceContext()
	if !ok {
		t.Fatal("missing Work proof")
	}
	if p, ok := src.SourceContext(); !ok || p != want {
		t.Fatal("confirmed workspace did not match Work")
	}
	if _, err := src.resolve(t.Context(), work.NoneContext()); err == nil {
		t.Fatal("wrong context admitted")
	}
	other, err := setupstore.NewID(setupstore.PrefixProducer)
	if err != nil {
		t.Fatal(err)
	}
	for _, staged := range []*setupstore.Provider{
		{Mode: setupstore.ModeNone, StagedAt: applied.AppliedAt},
		{Mode: setupstore.ModeExternal, ProducerID: &other, CatalogueDirectory: &root.Path, CatalogueEvidence: &root.Evidence, StagedAt: applied.AppliedAt},
	} {
		setup.Provider = staged
		persist()
		if p, ok := src.SourceContext(); !ok || p != want {
			t.Fatalf("staging %s lost the applied context", staged.Mode)
		}
	}
	setup.AppliedProvider = &setupstore.AppliedProvider{Mode: setupstore.ModeNone, AppliedAt: applied.AppliedAt}
	persist()
	if _, err := src.resolve(t.Context(), want); err == nil {
		t.Fatal("withdrawn context admitted")
	}
	setup.AppliedProvider = &applied
	root.Evidence.Inode++
	persist()
	if _, ok := src.SourceContext(); ok {
		t.Fatal("changed primary evidence admitted")
	}
	root.Evidence.Inode--
	persist()
	if p, ok := src.SourceContext(); !ok || p != want {
		t.Fatal("reapplied workspace proof unavailable")
	}
	if err := os.Rename(rootPath, rootPath+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(rootPath, 0700); err != nil {
		t.Fatal(err)
	}
	if _, ok := src.SourceContext(); ok {
		t.Fatal("replacement workspace admitted")
	}
	if err := os.Remove(rootPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(rootPath+"-old", rootPath); err != nil {
		t.Fatal(err)
	}
	if _, ok := src.SourceContext(); ok {
		t.Fatal("restored pathname cleared a held refusal")
	}
}

// Folders chosen in Work setup get automatic DDEV controls, whether the job
// follows the workspace or names its catalogue. An external catalogue with the
// same projects offers only the declared server.
func TestAutomaticDDEVNeedsTheWorkSetupCatalogue(t *testing.T) {
	h := newHarness(t)
	setup, applied, persist := WorkspaceFixture(t, h.stateDir, h.root)
	for _, name := range []string{"automatic", "declared"} {
		for _, directory := range []string{".git", ".ddev"} {
			if err := os.MkdirAll(filepath.Join(h.root, name, directory), 0700); err != nil {
				t.Fatal(err)
			}
		}
		h.write(name+"/.ddev/config.yaml", "name: "+name+"\n", 0600)
	}
	h.write("declared/.aid.yml", "servers:\n  - type: ddev\n", 0600)
	PublishWorkspace(t, h.stateDir, h.root, applied)
	setup.AppliedProvider = &applied
	persist()
	external := filepath.Join(filepath.Dir(h.root), "external")
	if err := os.CopyFS(external, os.DirFS(*applied.CatalogueDirectory)); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Chmod(external, 0700), os.Chmod(filepath.Join(external, "directory.json"), 0600)); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, directory, want string }{
		{"workspace", "", "automatic declared"},
		{"bundled job", *applied.CatalogueDirectory, "automatic declared"},
		{"external", external, "declared"},
	} {
		cfg := Config{StateDir: h.stateDir, Home: filepath.Dir(h.root)}
		if c.directory == "" {
			defer cfg.UseWorkspaceSource().Close()
		} else {
			if err := cfg.UseCatalogue(c.directory); err != nil {
				t.Fatal(err)
			}
			defer cfg.Source.(*catalogueSource).Close()
		}
		records, err := cfg.Source.Resolve()
		roots := []string{}
		for _, record := range records {
			roots = append(roots, filepath.Base(record.Root))
		}
		slices.Sort(roots)
		if got := strings.Join(roots, " "); err != nil || got != c.want {
			t.Errorf("%s: DDEV controls for %q, want %q (%v)", c.name, got, c.want, err)
		}
	}
}

func TestWorkspaceSourcePreservesLegacyCommandAcrossTransitions(t *testing.T) {
	h := newHarness(t)
	setup, applied, persist := WorkspaceFixture(t, h.stateDir, h.root)
	cfg := Config{StateDir: h.stateDir, Home: filepath.Dir(h.root), Peers: h.peers, Processes: h.processes, Prober: h.prober}
	source := cfg.UseWorkspaceSource()
	defer source.Close()
	id := h.enroll(h.commandEnrollment())
	idle := h.commandEnrollment()
	// The catalogue and legacy enrollment use the same action ID.
	h.write("app/"+manifestName, manifest("demo", "  - id: idle\n    url: http://127.0.0.1:39129/\n    up: ./serve.sh\n"), 0600)
	if err := os.Mkdir(filepath.Join(h.root, "app", ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	PublishWorkspace(t, h.stateDir, h.root, applied)
	idle.RecordKey, idle.SurfaceID = "project:demo@app", "idle"
	idleID := h.enroll(idle)
	s, err := NewSupervisor(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	h.s = s
	h.processes.prepare = func(_ launch, c *fakeChild) {
		h.ready(commandURL)
		c.onSignal = func(c *fakeChild, _ syscall.Signal) { h.vacant(commandURL); c.exit(false, true) }
	}
	if _, err := h.act(id, ActionStart); err != nil {
		t.Fatal(err)
	}
	active := h.await(id, "legacy run ready", settled(StateRunning))
	setup.AppliedProvider = &applied
	persist()
	s.refreshSource(true)
	if held := h.entry(id); held.RunID != active.RunID || !held.CanStop || !h.receiptExists(id) {
		t.Fatalf("bundled activation lost operator Stop: %+v", held)
	}
	if e := h.entry(idleID); e.Label != "idle" {
		t.Fatalf("expected declaration in place of idle enrollment: %+v", e)
	}
	setup.AppliedProvider = &setupstore.AppliedProvider{Mode: setupstore.ModeNone, AppliedAt: applied.AppliedAt}
	persist()
	s.refreshSource(true)
	if restored := h.entry(idleID); restored.Label != idle.Label || restored.Reason != ReasonRootBusy || !h.receiptExists(id) || h.entry(id).RunID != active.RunID {
		t.Fatal("withdrawing bundled failed to restore enrollment or lost the run")
	}
	if _, err := h.act(id, ActionStop); err != nil {
		t.Fatal(err)
	}
	if e := h.await(id, "legacy run stopped", settled(StateStopped)); !e.CanStart || !h.entry(idleID).CanStart || h.receiptExists(id) {
		t.Fatalf("legacy command after Stop: %+v", e)
	}
}
