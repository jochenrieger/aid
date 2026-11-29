//go:build unix

package control

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/platform"
)

// Directory chains are read from synthetic trees below a private temporary
// directory only. No project, catalogue or host directory is read.

func TestDescendantNamesProveComponentContainment(t *testing.T) {
	const root = "/synthetic/projects/gallery"
	deep := root + strings.Repeat("/d", maxDescendantDirectories)
	cases := map[string]struct {
		cwd   string
		names string
		ok    bool
	}{
		"root":              {root, "", true},
		"nested app":        {root + "/web", "web", true},
		"nested deeper":     {root + "/apps/skate-film", "apps skate-film", true},
		"at the bound":      {deep, strings.TrimSpace(strings.Repeat("d ", maxDescendantDirectories)), true},
		"over the bound":    {deep + "/d", "", false},
		"sibling prefix":    {root + "-other", "", false},
		"sibling below":     {root + "-other/web", "", false},
		"parent":            {"/synthetic/projects", "", false},
		"relative":          {"web", "", false},
		"dot segment":       {root + "/./web", "", false},
		"dot-dot segment":   {root + "/web/../web", "", false},
		"escaping dot-dot":  {root + "/../gallery-other", "", false},
		"repeated slash":    {root + "//web", "", false},
		"trailing slash":    {root + "/web/", "", false},
		"control character": {root + "/we\x01b", "", false},
		"empty":             {"", "", false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			names, ok := descendantNames(root, c.cwd)
			if ok != c.ok || strings.Join(names, " ") != c.names {
				t.Fatalf("descendantNames = %q, %v", names, ok)
			}
		})
	}
	if _, ok := descendantNames("/", "/synthetic"); ok {
		t.Fatal("the file system root is a project root")
	}
	if _, ok := descendantNames(root+"/", root+"/web"); ok {
		t.Fatal("an unclean root was accepted")
	}
}

func TestCatalogueBoundariesAreComponentWise(t *testing.T) {
	const root = "/synthetic/projects/gallery"
	roots := []string{root, root + "/web", "/synthetic/projects/gallery-other", root + "/vendor/lib", root + "/web", "/synthetic"}
	nested := nestedRoots(root, roots)
	if strings.Join(nested, " ") != root+"/vendor/lib "+root+"/web" {
		t.Fatalf("nested = %v", nested)
	}
	cases := map[string]struct {
		names []string
		on    bool
	}{
		"root":             {nil, false},
		"is a boundary":    {[]string{"web"}, true},
		"below a boundary": {[]string{"web", "src"}, true},
		"above a boundary": {[]string{"vendor"}, false},
		"at a deep one":    {[]string{"vendor", "lib"}, true},
		"name prefix only": {[]string{"webapp"}, false},
	}
	for name, c := range cases {
		if got := boundaryOnPath(root, c.names, nested); got != c.on {
			t.Errorf("%s: boundaryOnPath = %v", name, got)
		}
	}
}

// chainTree is a synthetic project root with nested directories.
type chainTree struct {
	t    *testing.T
	root string
}

func newChainTree(t *testing.T, dirs ...string) *chainTree {
	t.Helper()
	if systemDirectories == nil {
		t.Skip("no native directory reader on this build")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tree := &chainTree{t: t, root: filepath.Join(base, "gallery")}
	for _, dir := range append([]string{""}, dirs...) {
		if err := os.MkdirAll(filepath.Join(tree.root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	// The root's own markers are expected and never a boundary.
	if err := os.Mkdir(filepath.Join(tree.root, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	tree.write(manifestName)
	return tree
}

func (c *chainTree) path(rel string) string { return filepath.Join(c.root, rel) }

func (c *chainTree) write(rel string) {
	c.t.Helper()
	if err := os.WriteFile(c.path(rel), []byte("synthetic\n"), 0600); err != nil {
		c.t.Fatal(err)
	}
}

func (c *chainTree) identity(rel string) fileIdentity {
	c.t.Helper()
	info, err := os.Lstat(c.path(rel))
	if err != nil {
		c.t.Fatal(err)
	}
	id, ok := identityOf(info)
	if !ok {
		c.t.Fatal("no identity")
	}
	return id
}

func (c *chainTree) walk(rel string) ([]fileIdentity, string) {
	names, ok := descendantNames(c.root, c.path(rel))
	if !ok {
		c.t.Fatalf("not below the root: %s", rel)
	}
	return walkDirectories(context.Background(), c.root, names)
}

func TestWalkDirectoriesReadsTheChainOfNestedApplications(t *testing.T) {
	tree := newChainTree(t, "web", "app", "apps/skate-film/src")
	for _, rel := range []string{"web", "app", "apps/skate-film", "apps/skate-film/src"} {
		chain, reason := tree.walk(rel)
		if reason != "" {
			t.Fatalf("%s: %q", rel, reason)
		}
		want := []fileIdentity{tree.identity("")}
		path := ""
		for _, name := range strings.Split(rel, "/") {
			path = filepath.Join(path, name)
			want = append(want, tree.identity(path))
		}
		if !equalChain(chain, want) {
			t.Fatalf("%s: chain %v, want %v", rel, chain, want)
		}
	}
	// A walk reads the same chain again while nothing changed.
	first, _ := tree.walk("apps/skate-film/src")
	again, _ := tree.walk("apps/skate-film/src")
	if !equalChain(first, again) {
		t.Fatal("an unchanged chain changed")
	}
}

func TestWalkDirectoriesRefusesWhatItCannotProve(t *testing.T) {
	cases := map[string]struct {
		change func(tree *chainTree)
		rel    string
		reason string
	}{
		"missing component": {func(*chainTree) {}, "absent/src", externalDirectoryUnverified},
		"file component": {func(tree *chainTree) {
			tree.write("file")
		}, "file", externalDirectoryUnverified},
		"symlink inside the root": {func(tree *chainTree) {
			if err := os.Symlink(tree.path("web"), tree.path("linked")); err != nil {
				tree.t.Fatal(err)
			}
		}, "linked", externalDirectoryUnverified},
		"symlink escaping the root": {func(tree *chainTree) {
			outside := filepath.Join(filepath.Dir(tree.root), "outside")
			if err := os.Mkdir(outside, 0700); err != nil {
				tree.t.Fatal(err)
			}
			if err := os.Symlink(outside, tree.path("escape")); err != nil {
				tree.t.Fatal(err)
			}
		}, "escape", externalDirectoryUnverified},
		"relative symlink in the middle": {func(tree *chainTree) {
			if err := os.Symlink("web", tree.path("hop")); err != nil {
				tree.t.Fatal(err)
			}
		}, "hop/src", externalDirectoryUnverified},
		"git directory below": {func(tree *chainTree) {
			if err := os.Mkdir(tree.path("web/.git"), 0700); err != nil {
				tree.t.Fatal(err)
			}
		}, "web/src", externalDirectoryBoundary},
		"git file below": {func(tree *chainTree) {
			tree.write("web/src/.git")
		}, "web/src", externalDirectoryBoundary},
		"git symlink below": {func(tree *chainTree) {
			if err := os.Symlink(filepath.Join(tree.root, ".git"), tree.path("web/.git")); err != nil {
				tree.t.Fatal(err)
			}
		}, "web", externalDirectoryBoundary},
		"dangling git symlink below": {func(tree *chainTree) {
			if err := os.Symlink("absent", tree.path("web/.git")); err != nil {
				tree.t.Fatal(err)
			}
		}, "web", externalDirectoryBoundary},
		"manifest below": {func(tree *chainTree) {
			tree.write("web/" + manifestName)
		}, "web/src", externalDirectoryBoundary},
		"manifest directory below": {func(tree *chainTree) {
			if err := os.Mkdir(tree.path("web/src/"+manifestName), 0700); err != nil {
				tree.t.Fatal(err)
			}
		}, "web/src", externalDirectoryBoundary},
		"fifo component": {func(tree *chainTree) {
			if err := syscall.Mkfifo(tree.path("pipe"), 0600); err != nil {
				tree.t.Fatal(err)
			}
		}, "pipe", externalDirectoryUnverified},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			tree := newChainTree(t, "web/src")
			c.change(tree)
			names, ok := descendantNames(tree.root, tree.path(c.rel))
			if !ok {
				t.Fatalf("not below the root: %s", c.rel)
			}
			chain, reason := walkDirectories(context.Background(), tree.root, names)
			if chain != nil || reason != c.reason {
				t.Fatalf("walk = %v, %q; want %q", chain, reason, c.reason)
			}
		})
	}
}

func TestWalkDirectoriesRefusesAnUnsearchableDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions do not bind the superuser")
	}
	tree := newChainTree(t, "web/src")
	if err := os.Chmod(tree.path("web"), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(tree.path("web"), 0700) })
	if chain, reason := tree.walk("web/src"); chain != nil || reason != externalDirectoryUnverified {
		t.Fatalf("walk = %v, %q", chain, reason)
	}
}

func TestWalkDirectoriesNeverBlocksOnAFifo(t *testing.T) {
	tree := newChainTree(t)
	if err := syscall.Mkfifo(tree.path("pipe"), 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan string, 1)
	go func() {
		_, reason := walkDirectories(context.Background(), tree.root, []string{"pipe"})
		done <- reason
	}()
	select {
	case reason := <-done:
		if reason != externalDirectoryUnverified {
			t.Fatalf("reason = %q", reason)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the walk blocked on a FIFO")
	}
	// A FIFO in place of the root itself fails the same way.
	go func() {
		_, reason := walkDirectories(context.Background(), tree.path("pipe"), []string{"web"})
		done <- reason
	}()
	select {
	case reason := <-done:
		if reason != externalDirectoryUnverified {
			t.Fatalf("root reason = %q", reason)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the walk blocked on a FIFO root")
	}
}

func TestWalkDirectoriesSeesAReplacedDirectory(t *testing.T) {
	tree := newChainTree(t, "web/src")
	before, reason := tree.walk("web/src")
	if reason != "" {
		t.Fatal(reason)
	}
	// The same names, other directories: a replaced intermediate and a
	// replaced leaf each change the chain.
	if err := os.Rename(tree.path("web"), tree.path("web-old")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(tree.path("web/src"), 0700); err != nil {
		t.Fatal(err)
	}
	after, reason := tree.walk("web/src")
	if reason != "" || equalChain(before, after) || after[0] != before[0] {
		t.Fatalf("replaced intermediate: %v %v %q", before, after, reason)
	}
	if err := os.Rename(tree.path("web/src"), tree.path("web/src-old")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(tree.path("web/src"), 0700); err != nil {
		t.Fatal(err)
	}
	last, reason := tree.walk("web/src")
	if reason != "" || equalChain(after, last) || last[1] != after[1] {
		t.Fatalf("replaced leaf: %v %v %q", after, last, reason)
	}
	// An intermediate retargeted to a symlink of the old directory is
	// refused, not followed to the old identity.
	if err := os.Rename(tree.path("web"), tree.path("web-new")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(tree.path("web-old"), tree.path("web")); err != nil {
		t.Fatal(err)
	}
	if chain, reason := tree.walk("web/src"); chain != nil || reason != externalDirectoryUnverified {
		t.Fatalf("retargeted: %v %q", chain, reason)
	}
}

func TestWalkDirectoriesEndsWithItsContext(t *testing.T) {
	tree := newChainTree(t, "web/src")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if chain, reason := tree.walk("web/src"); chain == nil || reason != "" {
		t.Fatal("the uncanceled walk failed")
	}
	names, _ := descendantNames(tree.root, tree.path("web/src"))
	if chain, reason := walkDirectories(ctx, tree.root, names); chain != nil || reason != externalCanceled {
		t.Fatalf("canceled walk = %v, %q", chain, reason)
	}
	if chain, reason := walkDirectories(context.Background(), tree.root, nil); chain != nil || reason != externalDirectoryUnverified {
		t.Fatalf("empty walk = %v, %q", chain, reason)
	}
	over := make([]string, maxDescendantDirectories+1)
	for i := range over {
		over[i] = "d"
	}
	if chain, reason := walkDirectories(context.Background(), tree.root, over); chain != nil || reason != externalDirectoryUnverified {
		t.Fatalf("over-depth walk = %v, %q", chain, reason)
	}
}

// The walker closes every directory it opened: many walks leave the
// number of open descriptors unchanged.
func TestWalkDirectoriesClosesWhatItOpens(t *testing.T) {
	tree := newChainTree(t, "a/b/c/d/e")
	tree.write("a/b/c/.git")
	count := func() int {
		entries, err := os.ReadDir("/dev/fd")
		if err != nil {
			t.Skip("descriptors cannot be counted here")
		}
		return len(entries)
	}
	before := count()
	for i := 0; i < 200; i++ {
		tree.walk("a/b/c/d/e")
		tree.walk("a/b")
		walkDirectories(context.Background(), tree.root, []string{"a", "absent"})
	}
	if after := count(); after > before+2 {
		t.Fatalf("descriptors %d before, %d after", before, after)
	}
}

// realChainFixture is the synthetic native fixture over a synthetic tree:
// the root and the directory chain are read from the file system, the
// process and its listeners are fakes.
func realChainFixture(t *testing.T, rel string) (*externalFixture, *chainTree) {
	tree := newChainTree(t, "web/src", "app")
	f := newExternalFixture(t)
	f.x.root, f.x.walk = lstatRoot, walkDirectories
	f.x.boundaries = func(string) ([]string, bool) { return nil, true }
	f.record.Root, f.record.Cwd = tree.root, tree.root
	cwd := tree.identity(rel)
	f.control.update(extPID, func(p *platform.ExternalProcess) {
		p.CWD, p.CWDDevice, p.CWDInode = []byte(tree.path(rel)), cwd.Device, cwd.Inode
	})
	return f, tree
}

func TestExternalCommandProvesANestedDirectoryOnTheFileSystem(t *testing.T) {
	f, tree := realChainFixture(t, "web/src")
	proof := f.discover()
	if len(proof.Chain) != 3 || proof.Chain[0] != tree.identity("") || proof.Chain[2] != tree.identity("web/src") {
		t.Fatalf("chain = %v", proof.Chain)
	}
	f.control.onSignal = func(c *fakeExternalControl, id platform.ExternalIdentity, _ platform.ExternalSignal) {
		delete(c.procs, id.PID)
	}
	f.vacate()
	if report := f.x.Terminate(context.Background(), proof, extTiming); report.State != StateStopped || !report.Terminated {
		t.Fatalf("report = %+v", report)
	}
	// A working directory that is a symbolic link's path is not proven.
	g, other := realChainFixture(t, "app")
	if err := os.Symlink(other.path("app"), other.path("alias")); err != nil {
		t.Fatal(err)
	}
	g.control.update(extPID, func(p *platform.ExternalProcess) { p.CWD = []byte(other.path("alias")) })
	g.refused(externalDirectoryUnverified)
}

func TestExternalCommandNestedDirectoryChangesBeforeTermAreRefused(t *testing.T) {
	changes := map[string]func(tree *chainTree){
		"same name, another directory": func(tree *chainTree) {
			if err := os.Rename(tree.path("web"), tree.path("web-old")); err != nil {
				tree.t.Fatal(err)
			}
			if err := os.MkdirAll(tree.path("web/src"), 0700); err != nil {
				tree.t.Fatal(err)
			}
		},
		"intermediate retargeted by a symlink": func(tree *chainTree) {
			if err := os.Rename(tree.path("web"), tree.path("web-old")); err != nil {
				tree.t.Fatal(err)
			}
			if err := os.Symlink(tree.path("web-old"), tree.path("web")); err != nil {
				tree.t.Fatal(err)
			}
		},
		"git entry inserted": func(tree *chainTree) { tree.write("web/.git") },
		"manifest inserted":  func(tree *chainTree) { tree.write("web/src/" + manifestName) },
		"root replaced by a copy": func(tree *chainTree) {
			if err := os.Rename(tree.root, tree.root+"-old"); err != nil {
				tree.t.Fatal(err)
			}
			if err := os.MkdirAll(tree.path("web/src"), 0700); err != nil {
				tree.t.Fatal(err)
			}
		},
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			f, tree := realChainFixture(t, "web/src")
			proof := f.discover()
			change(tree)
			report := f.x.Terminate(context.Background(), proof, extTiming)
			if report.State != StateUnknown || report.Reason != externalTargetChanged || report.Terminated {
				t.Fatalf("report = %+v", report)
			}
			if len(f.control.signals()) != 0 {
				t.Fatalf("signalled: %v", f.control.signals())
			}
		})
	}
}

// stepReader wraps the native reader. step runs before every read and open
// with its kind and name, so a test can change the tree between the
// walker's metadata read and its open; entry, when set, rewrites what Lstat
// answers. open counts the handles not closed yet.
type stepReader struct {
	inner platform.DirectoryReader
	step  func(op, name string)
	entry func(name string, e platform.DirectoryEntry) platform.DirectoryEntry
	open  int
}

type stepDirectory struct {
	r     *stepReader
	inner platform.Directory
}

func (r *stepReader) run(op, name string) {
	if r.step != nil {
		r.step(op, name)
	}
}

func (r *stepReader) wrap(d platform.Directory, o platform.Outcome) (platform.Directory, platform.Outcome) {
	if o != platform.Found {
		return nil, o
	}
	r.open++
	return &stepDirectory{r: r, inner: d}, o
}

func (r *stepReader) OpenRoot(ctx context.Context, path string) (platform.Directory, platform.Outcome) {
	r.run("root", path)
	return r.wrap(r.inner.OpenRoot(ctx, path))
}

func (d *stepDirectory) Stat() (platform.DirectoryEntry, platform.Outcome) {
	d.r.run("stat", "")
	return d.inner.Stat()
}

func (d *stepDirectory) Lstat(name string) (platform.DirectoryEntry, platform.Outcome) {
	d.r.run("lstat", name)
	e, o := d.inner.Lstat(name)
	if d.r.entry != nil && o == platform.Found {
		e = d.r.entry(name, e)
	}
	return e, o
}

func (d *stepDirectory) OpenChild(name string) (platform.Directory, platform.Outcome) {
	d.r.run("open", name)
	return d.r.wrap(d.inner.OpenChild(name))
}

func (d *stepDirectory) Close() {
	d.r.open--
	d.inner.Close()
}

// linkBack renames rel to a synthetic sibling and puts a relative link to
// it in its place: the same directory identity behind another path.
func (c *chainTree) linkBack(rel string) {
	c.t.Helper()
	path := c.path(rel)
	if rel == "" {
		path = c.root
	}
	old := filepath.Base(path) + "-old"
	if err := os.Rename(path, filepath.Join(filepath.Dir(path), old)); err != nil {
		c.t.Fatal(err)
	}
	if err := os.Symlink(old, path); err != nil {
		c.t.Fatal(err)
	}
}

// A link put in place of a directory after its metadata was read and
// before it is opened is refused, though it leads to the very directory
// just read. The root is opened the same way.
func TestWalkDirectoriesRefusesALinkPutInPlaceBetweenReadAndOpen(t *testing.T) {
	cases := map[string]struct {
		op, name, rel string
	}{
		"intermediate":      {"open", "web", "web"},
		"working directory": {"open", "src", "web/src"},
		"root":              {"root", "", ""},
	}
	for label, c := range cases {
		t.Run(label, func(t *testing.T) {
			tree := newChainTree(t, "web/src")
			before := tree.identity(c.rel)
			r := &stepReader{inner: systemDirectories}
			done := false
			r.step = func(op, name string) {
				if !done && op == c.op && (c.name == "" || name == c.name) {
					done = true
					tree.linkBack(c.rel)
				}
			}
			names, _ := descendantNames(tree.root, tree.path("web/src"))
			chain, reason := walkDirectoriesWith(context.Background(), r, tree.root, names)
			if !done {
				t.Fatal("the replacement never ran")
			}
			if chain != nil || reason != externalDirectoryUnverified || r.open != 0 {
				t.Fatalf("walk = %v, %q with %d open", chain, reason, r.open)
			}
			// The link leads to the identity read before.
			info, err := os.Stat(tree.path(c.rel))
			if err != nil {
				t.Fatal(err)
			}
			if id, _ := identityOf(info); id != before {
				t.Fatalf("link leads to %v, not %v", id, before)
			}
		})
	}
}

func TestWalkDirectoriesRefusesAnotherDeviceBelowTheRoot(t *testing.T) {
	tree := newChainTree(t, "web/src")
	r := &stepReader{inner: systemDirectories, entry: func(name string, e platform.DirectoryEntry) platform.DirectoryEntry {
		if name == "src" {
			e.Device++
		}
		return e
	}}
	names, _ := descendantNames(tree.root, tree.path("web/src"))
	if chain, reason := walkDirectoriesWith(context.Background(), r, tree.root, names); chain != nil || reason != externalDirectoryUnverified || r.open != 0 {
		t.Fatalf("walk = %v, %q with %d open", chain, reason, r.open)
	}
	if chain, reason := walkDirectoriesWith(context.Background(), nil, tree.root, names); chain != nil || reason != externalDirectoryUnverified {
		t.Fatalf("walk without a reader = %v, %q", chain, reason)
	}
}

// A context that ends at any read or open ends the walk as a cancellation
// with every directory closed.
func TestWalkDirectoriesChecksItsContextAtEveryStep(t *testing.T) {
	tree := newChainTree(t, "web/src")
	names, _ := descendantNames(tree.root, tree.path("web/src"))
	steps := 0
	counter := &stepReader{inner: systemDirectories, step: func(string, string) { steps++ }}
	if _, reason := walkDirectoriesWith(context.Background(), counter, tree.root, names); reason != "" {
		t.Fatal(reason)
	}
	for at := 0; at < steps; at++ {
		ctx, cancel := context.WithCancel(context.Background())
		n := 0
		r := &stepReader{inner: systemDirectories, step: func(string, string) {
			if n == at {
				cancel()
			}
			n++
		}}
		chain, reason := walkDirectoriesWith(ctx, r, tree.root, names)
		cancel()
		if chain != nil || reason != externalCanceled || r.open != 0 {
			t.Fatalf("canceled at step %d: %v, %q with %d open", at, chain, reason, r.open)
		}
	}
}

// The root is replaced by a link to itself after its identity was read and
// before the walk: no signal is sent.
func TestExternalCommandRefusesARootLinkedBackBeforeItsWalk(t *testing.T) {
	f, tree := realChainFixture(t, "web/src")
	proof := f.discover()
	armed := true
	f.x.root = func(path string) (fileIdentity, bool) {
		id, ok := lstatRoot(path)
		if armed {
			armed = false
			tree.linkBack("")
		}
		return id, ok
	}
	report := f.x.Terminate(context.Background(), proof, extTiming)
	if armed || report.State != StateUnknown || report.Reason != externalTargetChanged || report.Terminated {
		t.Fatalf("report = %+v", report)
	}
	if len(f.control.signals()) != 0 {
		t.Fatalf("signalled: %v", f.control.signals())
	}
}

// An intermediate is replaced by a link to itself between the walk's read
// and its open before TERM: no signal is sent.
func TestExternalCommandRefusesANestedLinkPutInPlaceBeforeTerm(t *testing.T) {
	f, tree := realChainFixture(t, "web/src")
	r := &stepReader{inner: systemDirectories}
	f.x.walk = func(ctx context.Context, root string, names []string) ([]fileIdentity, string) {
		return walkDirectoriesWith(ctx, r, root, names)
	}
	proof := f.discover()
	armed := true
	r.step = func(op, name string) {
		if armed && op == "open" && name == "web" {
			armed = false
			tree.linkBack("web")
		}
	}
	report := f.x.Terminate(context.Background(), proof, extTiming)
	if armed || report.State != StateUnknown || report.Reason != externalTargetChanged || report.Terminated {
		t.Fatalf("report = %+v", report)
	}
	if len(f.control.signals()) != 0 || r.open != 0 {
		t.Fatalf("signalled: %v with %d open", f.control.signals(), r.open)
	}
}
func identityOf(info fs.FileInfo) (fileIdentity, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Ino == 0 {
		return fileIdentity{}, false
	}
	return fileIdentity{Device: int64(st.Dev), Inode: uint64(st.Ino)}, true
}
