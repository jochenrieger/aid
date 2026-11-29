//go:build !windows

package catalogueworker

import (
	"context"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	catalogue "github.com/jochenrieger/aid/internal/catalogue"
	"github.com/jochenrieger/aid/internal/platform"
)

// traceReader injects replacement/device faults at the descriptor boundary,
// and records actual regular-file opens and directory listings.
type traceReader struct {
	platform.DirectoryReader
	afterInfo      func(string)
	afterChild     func(string)
	afterOpen      func(string)
	afterRoot      func(string)
	afterLink      func(string)
	afterEntries   func(string)
	entriesOutcome func(string, int) (platform.Outcome, bool)
	mount          string
	opened, listed []string
	links          []string
}
type traceDir struct {
	platform.CatalogueDirectory
	r *traceReader
	p string
}

func (r *traceReader) OpenRoot(c context.Context, p string) (platform.Directory, platform.Outcome) {
	d, o := r.DirectoryReader.OpenRoot(c, p)
	if o != platform.Found {
		return nil, o
	}
	if r.afterRoot != nil {
		r.afterRoot(p)
	}
	return &traceDir{d.(platform.CatalogueDirectory), r, p}, o
}
func (d *traceDir) OpenChild(n string) (platform.Directory, platform.Outcome) {
	c, o := d.CatalogueDirectory.OpenChild(n)
	if o != platform.Found {
		return nil, o
	}
	if d.r.afterChild != nil {
		d.r.afterChild(filepath.Join(d.p, n))
	}
	return &traceDir{c.(platform.CatalogueDirectory), d.r, filepath.Join(d.p, n)}, o
}
func (d *traceDir) Identity() (platform.DirectoryIdentity, platform.Outcome) {
	i, o := d.CatalogueDirectory.Identity()
	if d.p == d.r.mount {
		i.Device++
	}
	return i, o
}
func (d *traceDir) EntryInfo(n string) (fs.FileInfo, platform.Outcome) {
	i, o := d.CatalogueDirectory.EntryInfo(n)
	if d.r.afterInfo != nil {
		d.r.afterInfo(filepath.Join(d.p, n))
	}
	return i, o
}
func (d *traceDir) OpenRegular(n string) (*os.File, platform.Outcome) {
	d.r.opened = append(d.r.opened, filepath.Join(d.p, n))
	f, o := d.CatalogueDirectory.OpenRegular(n)
	if d.r.afterOpen != nil && o == platform.Found {
		d.r.afterOpen(filepath.Join(d.p, n))
	}
	return f, o
}
func (d *traceDir) Readlink(n string) (string, platform.Outcome) {
	d.r.links = append(d.r.links, filepath.Join(d.p, n))
	target, o := d.CatalogueDirectory.Readlink(n)
	if d.r.afterLink != nil {
		d.r.afterLink(filepath.Join(d.p, n))
	}
	return target, o
}
func (d *traceDir) Entries(c context.Context, n int) ([]fs.DirEntry, platform.Outcome) {
	d.r.listed = append(d.r.listed, d.p)
	if d.r.entriesOutcome != nil {
		if o, injected := d.r.entriesOutcome(d.p, n); injected {
			return nil, o
		}
	}
	entries, o := d.CatalogueDirectory.Entries(c, n)
	if d.r.afterEntries != nil {
		d.r.afterEntries(d.p)
	}
	return entries, o
}
func link(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Symlink(target, name); err != nil {
		t.Fatal(err)
	}
}
func readFS(t *testing.T, f *confinedFS, p string) string {
	t.Helper()
	file, err := f.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	b, err := io.ReadAll(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
func TestConfinementLinksAncestorsAndActualOpen(t *testing.T) {
	cfg, deps := fixture(t)
	r := &traceReader{DirectoryReader: deps.Reader}
	f := &confinedFS{ctx: context.Background(), cfg: cfg, reader: r}
	mkdir(t, filepath.Join(cfg.WorkspaceRoot, "inner"))
	target := filepath.Join(cfg.WorkspaceRoot, "inner", "source")
	write(t, target, "inside")
	link(t, "inner/source", filepath.Join(cfg.WorkspaceRoot, "relative"))
	link(t, target, filepath.Join(cfg.WorkspaceRoot, "absolute"))
	for _, p := range []string{target, filepath.Join(cfg.WorkspaceRoot, "relative"), filepath.Join(cfg.WorkspaceRoot, "absolute")} {
		if got := readFS(t, f, p); got != "inside" {
			t.Fatal(got)
		}
	}
	a, err := f.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	b, err := f.Stat(target)
	if err != nil || !os.SameFile(a, b) {
		t.Fatal("native file identity required by owner", err)
	}
	ancestor := filepath.Dir(cfg.WorkspaceRoot)
	if i, err := f.Lstat(ancestor); err != nil || !i.IsDir() {
		t.Fatal("ancestor metadata proof refused", err)
	}
	if _, err := f.ReadDir(context.Background(), ancestor); err == nil {
		t.Fatal("ancestor listing authorized")
	}
	if _, err := f.Open(filepath.Join(ancestor, "outside")); err == nil {
		t.Fatal("ancestor content authorized")
	}
	outside := filepath.Join(ancestor, "secret")
	write(t, outside, "must never read")
	link(t, outside, filepath.Join(cfg.WorkspaceRoot, "outside"))
	if _, err := f.Open(filepath.Join(cfg.WorkspaceRoot, "outside")); err == nil {
		t.Fatal("outside link accepted")
	}
	if _, err := f.Readlink(filepath.Join(cfg.WorkspaceRoot, "outside")); err == nil {
		t.Fatal("outside target admitted to owner resolver")
	}
	for _, p := range r.opened {
		if !within(cfg.WorkspaceRoot, p) {
			t.Fatal("unauthorized regular open")
		}
	}
	// Replace a verified regular entry with an escaping symlink before openat.
	swapped := false
	r.afterInfo = func(p string) {
		if p == target && !swapped {
			swapped = true
			if err := os.Remove(target); err != nil {
				t.Fatal(err)
			}
			link(t, outside, target)
		}
	}
	if _, err := f.Open(target); err == nil {
		t.Fatal("replacement symlink followed")
	}
}
func TestConfinementMountDirectorySwapAndDrift(t *testing.T) {
	for _, kind := range []string{"mount", "directory-swap", "root-drift", "catalogue-drift", "held-file-drift"} {
		t.Run(kind, func(t *testing.T) {
			cfg, deps := fixture(t)
			r := &traceReader{DirectoryReader: deps.Reader}
			f := &confinedFS{ctx: context.Background(), cfg: cfg, reader: r}
			inner := filepath.Join(cfg.WorkspaceRoot, "inner")
			mkdir(t, inner)
			write(t, filepath.Join(inner, "source"), "inside")
			switch kind {
			case "mount":
				r.mount = inner
				if _, err := f.Stat(inner); err == nil {
					t.Fatal("mounted directory claimed available")
				}
			case "directory-swap":
				changed := false
				r.afterInfo = func(p string) {
					if p == inner && !changed {
						changed = true
						if err := os.Rename(inner, inner+"-old"); err != nil {
							t.Fatal(err)
						}
						link(t, filepath.Dir(cfg.WorkspaceRoot), inner)
					}
				}
			case "root-drift", "catalogue-drift":
				p := cfg.WorkspaceRoot
				if kind == "catalogue-drift" {
					p = cfg.CatalogueDirectory
				}
				if err := os.Rename(p, p+"-old"); err != nil {
					t.Fatal(err)
				}
				mkdir(t, p)
			case "held-file-drift":
				file, err := f.Open(filepath.Join(inner, "source"))
				if err != nil {
					t.Fatal(err)
				}
				defer file.Close()
				if err := os.Rename(cfg.WorkspaceRoot, cfg.WorkspaceRoot+"-old"); err != nil {
					t.Fatal(err)
				}
				mkdir(t, cfg.WorkspaceRoot)
				if _, err = file.Read(make([]byte, 10)); err == nil {
					t.Fatal("held file read after root drift")
				}
				return
			}
			if _, err := f.Open(filepath.Join(inner, "source")); err == nil {
				t.Fatal("unsafe source opened")
			}
			for _, p := range r.opened {
				if strings.HasSuffix(p, "/source") {
					t.Fatal("content open occurred before mount/replacement/drift refusal")
				}
			}
		})
	}
}
func TestRealEngineInsideLinkedWorktreeAndOutsideCommondir(t *testing.T) {
	cfg, deps := fixture(t)
	r := &traceReader{DirectoryReader: deps.Reader}
	deps.Reader = r
	main := filepath.Join(cfg.WorkspaceRoot, "main")
	linked := filepath.Join(cfg.WorkspaceRoot, "linked")
	gd := filepath.Join(main, ".git", "worktrees", "linked")
	mkdir(t, gd)
	mkdir(t, linked)
	write(t, filepath.Join(main, ".git", "HEAD"), strings.Repeat("a", 40)+"\n")
	write(t, filepath.Join(gd, "HEAD"), strings.Repeat("b", 40)+"\n")
	write(t, filepath.Join(gd, "commondir"), "../..\n")
	write(t, filepath.Join(linked, ".git"), "gitdir: "+gd+"\n")
	w := openWorker(t, cfg, deps)
	collectOnce(t, w)
	e, err := w.engine(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	state, err := w.load(e)
	if err != nil {
		t.Fatal(err)
	}
	cache := state.Snapshot["_cache"].(map[string]any)
	entry, ok := cache[linked].(map[string]any)
	if !ok {
		t.Fatal("linked worktree missing")
	}
	identity := entry["identity"].(map[string]any)
	if identity["common_dir"] != filepath.Join(main, ".git") || identity["canonical_path"] != main {
		t.Fatal("inside-root linked worktree identity not preserved")
	}
	outside := filepath.Join(filepath.Dir(cfg.WorkspaceRoot), "outside-git")
	mkdir(t, outside)
	write(t, filepath.Join(outside, "HEAD"), "outside-secret")
	write(t, filepath.Join(gd, "commondir"), outside+"\n")
	r.opened = nil
	collectOnce(t, w)
	for _, p := range r.opened {
		if !within(cfg.WorkspaceRoot, p) && !within(cfg.CatalogueDirectory, p) {
			t.Fatal("outside commondir content accessed")
		}
	}
}
func TestRealEngineValidSourceAndInvalidProjectRetainsCache(t *testing.T) {
	cfg, deps := fixture(t)
	root := filepath.Join(cfg.WorkspaceRoot, "demo")
	mkdir(t, filepath.Join(root, ".git"))
	write(t, filepath.Join(root, ".git", "HEAD"), strings.Repeat("a", 40)+"\n")
	project := "schema: cag-project/2\nname: demo\nkind: personal\norg: jr\nstack: [go]\nhosting: local\ntracker: repository\ngit: {standard: cag-git/1}\nphase: build\ncadence: weekly\nimportance: normal\ngates: []\ntests: []\nentry: AGENTS.md\n"
	write(t, filepath.Join(root, "PROJECT.yml"), project)
	write(t, filepath.Join(root, "AGENTS.md"), "Synthetic instructions.\n")
	w := openWorker(t, cfg, deps)
	collectOnce(t, w)
	e, _ := w.engine(context.Background())
	previous, err := w.load(e)
	if err != nil {
		t.Fatal(err)
	}
	get := func(s catalogue.Object) catalogue.Object {
		return s["_cache"].(map[string]any)[root].(map[string]any)["sources"].(map[string]any)["manifest"].(map[string]any)
	}
	before := get(previous.Snapshot)
	if before["sha256"] == nil || before["metadata_at"] == nil {
		t.Fatalf("valid declaration never accepted: %#v", before["errors"])
	}
	write(t, filepath.Join(root, "PROJECT.yml"), "[invalid")
	collectOnce(t, w)
	after, err := w.load(e)
	if err != nil {
		t.Fatal(err)
	}
	manifest := get(after.Snapshot)
	if before["sha256"] != manifest["sha256"] || before["metadata_at"] != manifest["metadata_at"] || len(manifest["errors"].([]any)) == 0 {
		t.Fatal("invalid project lost validated previous cache")
	}
}

func TestBlockedFilesystemCallIsJoinedBeforeOwnershipRelease(t *testing.T) {
	cfg, deps := fixture(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	r := &traceReader{DirectoryReader: deps.Reader}
	r.afterInfo = func(p string) {
		if p == filepath.Join(cfg.WorkspaceRoot, "fleet.yml") {
			once.Do(func() { close(entered); <-release })
		}
	}
	deps.Reader = r
	w := openWorker(t, cfg, deps)
	runDone := make(chan error, 1)
	go func() { runDone <- w.Run(context.Background()) }()
	<-entered
	deps.Clock.(*testClock).advance(AttemptTimeout)
	closing := make(chan struct{})
	go func() { w.Close(); close(closing) }()
	select {
	case <-closing:
		t.Fatal("filesystem call detached at shutdown")
	case <-time.After(15 * time.Millisecond):
	}
	if other, err := Open(context.Background(), cfg, deps); err == nil {
		other.Close()
		t.Fatal("replacement writer acquired blocked ownership")
	}
	close(release)
	<-closing
	<-runDone
	if readGeneration(cfg) != "" {
		t.Fatal("cancelled filesystem attempt published")
	}
}
