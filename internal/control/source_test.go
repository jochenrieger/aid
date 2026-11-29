//go:build unix

package control

import (
	"encoding/json"
	"fmt"
	"github.com/jochenrieger/aid/internal/platform"
	"github.com/jochenrieger/aid/internal/setupstore"
	"github.com/jochenrieger/aid/internal/work"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// A synthetic catalogue directory and synthetic checkouts below one private
// temporary directory. No real catalogue, project or registry is read.
type sourceTree struct {
	t         *testing.T
	base      string
	catalogue string
	rows      []map[string]any
	// ddev answers the manager evidence per root.
	ddev map[string][2]bool
}

func newSourceTree(t *testing.T) *sourceTree {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tree := &sourceTree{t: t, base: base, catalogue: filepath.Join(base, "catalogue"), ddev: map[string][2]bool{}}
	if err = os.Mkdir(tree.catalogue, 0700); err != nil {
		t.Fatal(err)
	}
	return tree
}

// project adds a checkout with the given manifest and its catalogue row.
func (s *sourceTree) project(name, manifest string) string {
	s.t.Helper()
	root := filepath.Join(s.base, name)
	if err := os.MkdirAll(root, 0700); err != nil {
		s.t.Fatal(err)
	}
	if manifest != "" {
		if err := os.WriteFile(filepath.Join(root, manifestName), []byte(manifest), 0644); err != nil {
			s.t.Fatal(err)
		}
	}
	s.row(name, root)
	return root
}

func (s *sourceTree) row(name, root string) {
	s.rows = append(s.rows, map[string]any{"id": "project:" + name, "record_key": "project:" + name + "@" + name, "name": name, "kind": "project", "repository": root})
}

func (s *sourceTree) publish() {
	s.t.Helper()
	data, _ := json.Marshal(map[string]any{"schema": "cag-directory/1", "generated_at": "2026-10-13T12:00:00Z", "metadata_at": "2026-10-13T12:00:00Z", "projects": s.rows})
	path := filepath.Join(s.catalogue, "directory.json")
	os.Remove(path)
	if err := os.WriteFile(path, data, 0600); err != nil {
		s.t.Fatal(err)
	}
}

func (s *sourceTree) source(exclude ...string) *catalogueSource {
	s.publish()
	source := catalogueReader(work.New(work.Config{Directory: s.catalogue}), func() func(string) (bool, bool) {
		return func(root string) (bool, bool) {
			if answer, ok := s.ddev[root]; ok {
				return answer[0], answer[1]
			}
			return false, true
		}
	}, exclude)
	s.t.Cleanup(source.Close)
	return source
}

// manifest declares a project whose catalogue ID is its name, as the
// synthetic catalogue rows are keyed.
func manifest(name, surfaces string) string {
	return declared(name, name, surfaces)
}

func declared(name, id, surfaces string) string {
	return "schema: cag-project/2\nname: " + name + "\ncatalogue:\n  id: " + id + "\n  summary: Synthetic project\nsurfaces:\n" + surfaces
}

func surfaceIDs(records []Installed) string {
	ids := []string{}
	for _, record := range records {
		ids = append(ids, record.RecordKey+"/"+record.SurfaceID)
	}
	return strings.Join(ids, " ")
}

func TestDeclaredSurfaceBecomesAnInMemoryCommandRecord(t *testing.T) {
	requireNativeCatalogue(t)
	tree := newSourceTree(t)
	root := tree.project("gallery", manifest("gallery", `  - id: dev
    url: http://localhost:39120
    up: cd app && pnpm dev
    health: /api/health
  - id: production
    url: http://127.0.0.1:39121/
    up: ./scripts/build-and-serve.sh
  - id: preview
    url: https://gallery.example.test
    up: pnpm preview
  - id: docs
    url: http://127.0.0.1:39122/
`))
	source := tree.source()
	records, err := source.Resolve()
	if err != nil || len(records) != 2 {
		t.Fatalf("resolve: %v %s", err, surfaceIDs(records))
	}
	var dev, production Installed
	for _, record := range records {
		if record.SurfaceID == "dev" {
			dev = record
		} else {
			production = record
		}
	}
	if dev.ID != EnrollmentID("project:gallery@gallery", "dev") || dev.Root != root || dev.Cwd != root || dev.Manager != ManagerCommand || dev.Label != "dev" || dev.Command != nil ||
		dev.source.command != "cd app && pnpm dev" || dev.startDeadline().Minutes() != 10 || dev.stopDeadline().Seconds() != 30 {
		t.Fatalf("dev record: %+v %+v", dev, dev.source)
	}
	// The address to open and the address to check are separate.
	if dev.source.openURL != "http://localhost:39120" || len(dev.Readiness) != 1 || dev.Readiness[0].URL != "http://localhost:39120/api/health" {
		t.Fatalf("dev addresses: %+v %+v", dev.source, dev.Readiness)
	}
	// An absent health stays absent: the homepage is never a default
	// check. Its address is still the surface's own, for occupancy only,
	// and the missing check is named.
	if len(production.Readiness) != 0 || len(production.source.own) != 1 || production.source.own[0].URL != "http://127.0.0.1:39121/" ||
		strings.Join(production.source.notes, "|") != noteNoHealth || len(dev.source.notes) != 0 {
		t.Fatalf("absent health: %+v %+v", production.Readiness, production.source)
	}
	// Every declared local address of the project is checked before a
	// start, also that of a surface without a command.
	addresses := []string{}
	for _, endpoint := range dev.source.project {
		addresses = append(addresses, endpoint.URL)
	}
	if joined := strings.Join(addresses, " "); joined != "http://localhost:39120 http://localhost:39120/api/health http://127.0.0.1:39121/ http://127.0.0.1:39122/" {
		t.Fatalf("project addresses: %s", joined)
	}
	// The binding follows the declaration, not the rest of the checkout.
	if err = os.WriteFile(filepath.Join(root, "package.json"), []byte(`{"scripts":{"dev":"changed"}}`), 0644); err != nil {
		t.Fatal(err)
	}
	if again, _ := source.Resolve(); len(again) != 2 || again[0].Snapshot != records[0].Snapshot || again[1].Snapshot != records[1].Snapshot {
		t.Fatal("a file outside the declaration changed the binding")
	}
	changed := manifest("gallery", `  - id: dev
    url: http://localhost:39120
    up: cd app && pnpm dev --turbo
    health: /api/health
`)
	if err = os.WriteFile(filepath.Join(root, manifestName), []byte(changed), 0644); err != nil {
		t.Fatal(err)
	}
	again, err := source.Resolve()
	if err != nil || len(again) != 1 || again[0].ID != dev.ID || again[0].Snapshot == dev.Snapshot || again[0].source.command != "cd app && pnpm dev --turbo" {
		t.Fatalf("changed declaration: %v %+v", err, again)
	}
	// An edit that keeps the file's size and times is still read.
	info, err := os.Stat(filepath.Join(root, manifestName))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, manifestName), []byte(strings.Replace(changed, "pnpm dev", "pnpm run", 1)), 0644); err != nil {
		t.Fatal(err)
	}
	if err = os.Chtimes(filepath.Join(root, manifestName), info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	current, err := source.Resolve()
	if err != nil || len(current) != 1 || current[0].Snapshot == again[0].Snapshot || current[0].source.command != "cd app && pnpm run --turbo" {
		t.Fatalf("edit with preserved size and times: %v %+v", err, current)
	}
}

func TestSourceOffersOnlyExactlyEstablishedProjects(t *testing.T) {
	requireNativeCatalogue(t)
	local := func(port int) string {
		return fmt.Sprintf("  - id: dev\n    url: http://127.0.0.1:%d/\n    up: pnpm dev\n", port)
	}
	tree := newSourceTree(t)
	// A never list that names other hosts forbids nothing here.
	tree.project("plain", manifest("plain", local(39130)+"    never: [production.example.test]\n"))
	// Without a catalogue block a project has the catalogue's identity of
	// its checkout path.
	undeclared := filepath.Join(tree.base, "undeclared")
	tree.rows = append(tree.rows, map[string]any{"id": catalogueIdentity(undeclared, ""), "record_key": catalogueIdentity(undeclared, "") + "@undeclared", "name": "undeclared", "kind": "project", "repository": undeclared})
	if err := os.Mkdir(undeclared, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(undeclared, manifestName), []byte("schema: cag-project/2\nname: undeclared\nsurfaces:\n"+local(39129)), 0644); err != nil {
		t.Fatal(err)
	}
	// The manifest at a row's root has to be that row's project: not one
	// with another catalogue ID, not one that only shares the name, and
	// not a record key of another identity.
	tree.project("foreign", declared("foreign", "other-project", local(39145)))
	tree.project("name-only", "schema: cag-project/2\nname: name-only\nsurfaces:\n"+local(39146))
	tree.project("no-id", "schema: cag-project/2\nname: no-id\ncatalogue:\n  summary: Synthetic project\nsurfaces:\n"+local(39147))
	tree.project("rekeyed", manifest("rekeyed", local(39148)))
	tree.rows[len(tree.rows)-1]["record_key"] = "project:rekeyed-elsewhere@rekeyed"
	// An address on a host the surface's own never list forbids, by name
	// in any case or reached as a mapped address, and a list that breaks
	// its shape.
	tree.project("forbidden", manifest("forbidden", local(39149)+"    never: [127.0.0.1]\n"))
	tree.project("forbidden-name", manifest("forbidden-name", "  - id: dev\n    url: http://localhost:39151/\n    up: pnpm dev\n    never: [LOCALHOST]\n"))
	tree.project("forbidden-mapped", manifest("forbidden-mapped", "  - id: dev\n    url: \"http://[::ffff:127.0.0.1]:39152/\"\n    up: pnpm dev\n    never: [127.0.0.1]\n"))
	tree.project("never-text", manifest("never-text", local(39153)+"    never: 127.0.0.1\n"))
	tree.project("never-address", manifest("never-address", local(39154)+"    never: [\"http://127.0.0.1\"]\n"))
	// The older manifest schema declares no surfaces this reader accepts.
	tree.project("older", "schema: cag-project/1\nname: older\nsurfaces:\n"+local(39131))
	tree.project("no-manifest", "")
	// A surfaces block that breaks its shape is not read in part.
	tree.project("repeated", manifest("repeated", local(39132)+local(39133)))
	tree.project("aliased", "schema: cag-project/2\nname: aliased\nbase: &base\n  id: dev\n  url: http://127.0.0.1:39134/\n  up: pnpm dev\nsurfaces:\n  - *base\n")
	tree.project("typed", manifest("typed", "  - id: dev\n    url: http://127.0.0.1:39135/\n    up: 42\n"))
	// An empty health list is refused, never read as vacuously ready.
	tree.project("empty-health", manifest("empty-health", local(39155)+"    health: []\n"))
	// Not local: a wildcard address, a remote host, a remote health address.
	tree.project("wildcard", manifest("wildcard", "  - id: dev\n    url: http://0.0.0.0:39136/\n    up: pnpm dev\n"))
	tree.project("remote-health", manifest("remote-health", "  - id: dev\n    url: http://127.0.0.1:39137/\n    up: pnpm dev\n    health: [/, \"https://assets.example.test/\"]\n"))
	// DDEV evidence, or evidence that cannot be read, keeps a root off the
	// command path.
	backed := tree.project("managed", manifest("managed", local(39138)))
	undecided := tree.project("undecided", manifest("undecided", local(39139)))
	tree.ddev[backed], tree.ddev[undecided] = [2]bool{true, true}, [2]bool{false, false}
	// This application is never its own server to control.
	tree.project("self-by-name", declared(ownManifestName, "self-by-name", local(39140)))
	self := tree.project("self-by-path", manifest("renamed", local(39141)))
	// Two rows for one root, and two roots under one record key.
	shared := tree.project("shared-root", manifest("shared-root", local(39142)))
	tree.row("shared-root-again", shared)
	tree.project("twin", manifest("twin", local(39143)))
	tree.rows = append(tree.rows, map[string]any{"id": "project:twin", "record_key": "project:twin@twin", "name": "twin", "kind": "project", "repository": filepath.Join(tree.base, "elsewhere")})
	// A root reached through a link is not canonical; a linked manifest is
	// not the project's own file.
	if err := os.Symlink(filepath.Join(tree.base, "plain"), filepath.Join(tree.base, "linked-root")); err != nil {
		t.Fatal(err)
	}
	tree.row("linked-root", filepath.Join(tree.base, "linked-root"))
	linked := tree.project("linked-manifest", "")
	if err := os.Symlink(filepath.Join(tree.base, "plain", manifestName), filepath.Join(linked, manifestName)); err != nil {
		t.Fatal(err)
	}
	writable := tree.project("world-writable", manifest("world-writable", local(39144)))
	if err := os.Chmod(filepath.Join(writable, manifestName), 0666); err != nil {
		t.Fatal(err)
	}
	// A tool row is no project.
	tree.rows = append(tree.rows, map[string]any{"id": "tool:helper", "record_key": "tool:helper@plain", "name": "helper", "kind": "tool", "repository": filepath.Join(tree.base, "plain")})

	records, err := tree.source(filepath.Join(self, "bin", "aid-control")).Resolve()
	offered := strings.Fields(surfaceIDs(records))
	sort.Strings(offered)
	if err != nil || strings.Join(offered, " ") != catalogueIdentity(undeclared, "")+"@undeclared/dev project:plain@plain/dev" {
		t.Fatalf("resolve: %v %s", err, surfaceIDs(records))
	}
}

func TestSourceFailsAsAWholeWithoutAUsableCatalogueOrBeyondItsBound(t *testing.T) {
	requireNativeCatalogue(t)
	tree := newSourceTree(t)
	tree.project("plain", manifest("plain", "  - id: dev\n    url: http://127.0.0.1:39150/\n    up: pnpm dev\n"))
	source := tree.source()
	if records, err := source.Resolve(); err != nil || len(records) != 1 {
		t.Fatalf("resolve: %v", err)
	}
	// A catalogue that others could write is not read.
	if err := os.Chmod(filepath.Join(tree.catalogue, "directory.json"), 0644); err != nil {
		t.Fatal(err)
	}
	if records, err := source.Resolve(); err == nil || records != nil {
		t.Fatalf("unsafe catalogue: %v %v", err, records)
	}
	if err := os.WriteFile(filepath.Join(tree.catalogue, "directory.json"), []byte(`{"schema":"cag-directory/1"`), 0600); err != nil {
		t.Fatal(err)
	}
	os.Chmod(filepath.Join(tree.catalogue, "directory.json"), 0600)
	if _, err := source.Resolve(); err == nil {
		t.Fatal("an invalid catalogue resolved")
	}
	os.Remove(filepath.Join(tree.catalogue, "directory.json"))
	if _, err := source.Resolve(); err == nil {
		t.Fatal("a missing catalogue resolved")
	}
	// More surfaces than the contract holds are never cut to a subset.
	surfaces := ""
	for i := 0; i < maxProjectSurfaces; i++ {
		surfaces += fmt.Sprintf("  - id: s%d\n    url: http://127.0.0.1:39150/\n    up: pnpm dev\n", i)
	}
	for i := 0; i <= MaxEnrollments/maxProjectSurfaces; i++ {
		tree.project(fmt.Sprintf("wide-%d", i), manifest(fmt.Sprintf("wide-%d", i), surfaces))
	}
	if _, err := tree.source().Resolve(); err == nil || err.Error() != "source-surface-limit" {
		t.Fatalf("beyond the bound: %v", err)
	}
}

// The catalogue roots below a project root are other owners' boundaries.
// They are bound into the record's declaration and read again, from the
// projection alone, for an explicit Stop.
func TestCatalogueRootsBelowARootAreBoundInTheDeclaration(t *testing.T) {
	requireNativeCatalogue(t)
	tree := newSourceTree(t)
	root := tree.project("gallery", manifest("gallery", "  - id: dev\n    url: http://127.0.0.1:39160/\n    up: cd web && pnpm dev\n"))
	tree.project("gallery/web", "")
	// A sibling sharing the root's name as a prefix is no boundary; a root
	// two rows claim still is one.
	tree.project("gallery-other", "")
	vendor := filepath.Join(root, "vendor")
	tree.row("vendor-a", vendor)
	tree.row("vendor-b", vendor)
	source := tree.source()
	records, err := source.Resolve()
	if err != nil || len(records) != 1 {
		t.Fatalf("resolve: %v %s", err, surfaceIDs(records))
	}
	want := filepath.Join(root, "vendor") + " " + filepath.Join(root, "web")
	if got := strings.Join(records[0].source.boundaries, " "); got != want {
		t.Fatalf("boundaries = %q, want %q", got, want)
	}
	if current, known := source.catalogueBoundaries(root); !known || strings.Join(current, " ") != want {
		t.Fatalf("current = %v %v", current, known)
	}
	// Another catalogued root below changes the declaration's binding.
	tree.project("gallery/app", "")
	tree.publish()
	again, err := source.Resolve()
	if err != nil || len(again) != 1 || again[0].Snapshot == records[0].Snapshot || len(again[0].source.boundaries) != 3 {
		t.Fatalf("new boundary: %v %+v", err, again)
	}
	if current, known := source.catalogueBoundaries(root); !known || len(current) != 3 {
		t.Fatalf("current after the change = %v %v", current, known)
	}
	// A catalogue that cannot be read proves no boundary.
	os.Remove(filepath.Join(tree.catalogue, "directory.json"))
	if current, known := source.catalogueBoundaries(root); known || current != nil {
		t.Fatalf("missing catalogue = %v %v", current, known)
	}
}

func TestCatalogueSourceActualRootDriftRefusesCachedAndRestoredRows(t *testing.T) {
	reader, _ := platform.SystemDirectoryReader()
	if reader == nil {
		t.Skip("native directory proof unavailable")
	}
	for _, bundled := range []bool{false, true} {
		t.Run(map[bool]string{false: "external", true: "bundled"}[bundled], func(t *testing.T) {
			tree := newSourceTree(t)
			tree.project("gallery", manifest("gallery", `  - id: dev
    url: http://127.0.0.1:39120
    up: ./serve
`))
			tree.publish()
			cfg := work.Config{Directory: tree.catalogue, DirectoryReader: reader}
			if bundled {
				d, o := reader.OpenRoot(t.Context(), tree.catalogue)
				if o != platform.Found {
					t.Fatal(o)
				}
				identity, o := d.(platform.CatalogueDirectory).Identity()
				d.Close()
				if o != platform.Found {
					t.Fatal(o)
				}
				cfg.CatalogueEvidence = &setupstore.Evidence{Device: identity.Device, Inode: identity.Inode, Birth: identity.Birth.UTC().Format(time.RFC3339Nano)}
				cfg.Provider = func() work.Provider { return work.Provider{Mode: "bundled", RefreshAvailable: true} }
			}
			service := work.New(cfg)
			t.Cleanup(service.Close)
			source := &catalogueSource{view: func() (string, []byte) {
				e := service.View()
				if e.SourceContext == nil {
					return "unsafe", nil
				}
				return e.Status, e.Directory
			}, context: service.SourceContext, ddev: func() func(string) (bool, bool) { return func(string) (bool, bool) { return false, true } }, path: defaultPath, hasher: newFileHasher()}
			records, err := source.Resolve()
			if err != nil || len(records) != 1 {
				t.Fatal("initial source", records, err)
			}
			proof, ok := source.SourceContext()
			if !ok {
				t.Fatal("initial proof")
			}
			h := newHarness(t)
			s := h.supervise()
			s.config.Source = source
			s.refreshSource(true)
			initial := s.View(t.Context())
			if len(initial.Enrollments) != 1 {
				t.Fatal("initial controls", initial)
			}
			if err = os.Rename(tree.catalogue, tree.catalogue+"-held"); err != nil {
				t.Fatal(err)
			}
			if err = os.Mkdir(tree.catalogue, 0700); err != nil {
				t.Fatal(err)
			}
			tree.publish()
			// This paced check observes drift before its early return. No replacement
			// declarations or external evidence pass may become authority.
			source.ddev = func() func(string) (bool, bool) {
				t.Error("unproved source consulted projects")
				return func(string) (bool, bool) { return false, false }
			}
			s.refreshSource(false)
			if e, p := s.ViewBound(t.Context(), proof); p != "" || e.Epoch != "" || len(e.Enrollments) != 0 {
				t.Fatal("replacement exposed bound controls", e, p)
			}
			if err = os.RemoveAll(tree.catalogue); err != nil {
				t.Fatal(err)
			}
			if err = os.Rename(tree.catalogue+"-held", tree.catalogue); err != nil {
				t.Fatal(err)
			}
			if rows, err := source.Resolve(); err == nil || len(rows) != 0 {
				t.Fatal("restoration adopted rows", rows, err)
			}
			if roots, ok := source.catalogueBoundaries(tree.base); ok || len(roots) != 0 {
				t.Fatal("restoration supplied ownership boundaries")
			}
			// Both Stop and reconcile must refuse the old binding after restoration.
			item := initial.Enrollments[0]
			if e, p, err := s.ActBound(t.Context(), proof, Action{ID: item.ID, Action: ActionStop, Epoch: initial.Epoch, Revision: item.Revision, RunID: item.RunID}); err == nil || p != "" || e.Epoch != "" {
				t.Fatal("stop admitted restored source", e, p, err)
			}
			if e, p, err := s.ReconcileBound(t.Context(), proof, item.ID); err == nil || p != "" || e.Epoch != "" {
				t.Fatal("reconcile admitted restored source", e, p, err)
			}
			if err = s.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCatalogueSourceStartupMissingProjectionAndBackgroundDrift(t *testing.T) {
	reader, _ := platform.SystemDirectoryReader()
	if reader == nil {
		t.Skip("native source proof unavailable")
	}
	for _, startupDrift := range []bool{false, true} {
		t.Run(map[bool]string{false: "missing-projection", true: "drift-before-startup"}[startupDrift], func(t *testing.T) {
			tree := newSourceTree(t)
			ddevReads := 0
			source := catalogueReader(work.New(work.Config{Directory: tree.catalogue}), func() func(string) (bool, bool) { ddevReads++; return func(string) (bool, bool) { return false, true } }, nil)
			t.Cleanup(source.Close)
			proof, ok := source.SourceContext()
			if !ok {
				t.Fatal("configured missing projection not proved")
			}
			if startupDrift {
				if err := os.Rename(tree.catalogue, tree.catalogue+"-held"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(tree.catalogue, 0700); err != nil {
					t.Fatal(err)
				}
			}
			h := newHarness(t)
			s, err := NewSupervisor(Config{StateDir: h.stateDir, Peers: h.peers, Processes: h.processes, Prober: h.prober, DDEV: h.observer, Source: source, Tick: 5 * time.Millisecond, Poll: time.Millisecond})
			if err != nil {
				t.Fatal(err)
			}
			h.s = s
			t.Cleanup(func() {
				if err := s.Close(); err != nil {
					t.Error(err)
				}
			})
			envelope, answer := s.ViewBound(t.Context(), proof)
			if startupDrift {
				if answer != "" || envelope.Epoch != "" || len(envelope.Enrollments) != 0 {
					t.Fatal("startup adopted replacement", envelope, answer)
				}
				return
			}
			if answer != proof || envelope.Availability != AvailabilityOK || envelope.Epoch != s.epoch || len(envelope.Enrollments) != 0 || ddevReads != 0 {
				t.Fatal("missing projection disproved actual context", envelope, answer, ddevReads)
			}
			// No bound view observes the drift. The periodic source check itself must
			// latch it even within the declaration pacing interval.
			s.startLoop()
			if err = os.Rename(tree.catalogue, tree.catalogue+"-held"); err != nil {
				t.Fatal(err)
			}
			if err = os.Mkdir(tree.catalogue, 0700); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(2 * time.Second)
			for {
				s.mu.Lock()
				failure := s.sourceFailure
				s.mu.Unlock()
				if failure == "source-catalogue-unproved" {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("background source proof was paced away", failure)
				}
				time.Sleep(time.Millisecond)
			}
			if err = os.Remove(tree.catalogue); err != nil {
				t.Fatal(err)
			}
			if err = os.Rename(tree.catalogue+"-held", tree.catalogue); err != nil {
				t.Fatal(err)
			}
			if envelope, answer = s.ViewBound(t.Context(), proof); answer != "" || envelope.Epoch != "" || len(envelope.Enrollments) != 0 {
				t.Fatal("background refusal cleared on restoration", envelope, answer)
			}
		})
	}
}

func requireNativeCatalogue(t *testing.T) {
	t.Helper()
	if reader, _ := platform.SystemDirectoryReader(); reader == nil {
		t.Skip("catalogue integration requires native directory evidence")
	}
}

func TestCatalogueSourceWithoutNativeProofRefusesDeclarations(t *testing.T) {
	if reader, _ := platform.SystemDirectoryReader(); reader != nil {
		t.Skip("requires a build without native directory handles")
	}
	tree := newSourceTree(t)
	tree.project("gallery", manifest("gallery", "  - id: dev\n    url: http://localhost:39120\n    up: cd app && pnpm dev\n"))
	records, err := tree.source().Resolve()
	if err == nil || err.Error() != "source-catalogue-unproved" || len(records) != 0 {
		t.Fatal("catalogue declarations require native proof", err, records)
	}
}
