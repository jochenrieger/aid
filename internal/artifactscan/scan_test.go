package artifactscan

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

func (f *fixture) run(args ...string) (int, string, string) {
	f.t.Helper()
	var out, err strings.Builder
	code := Run(context.Background(), append([]string{"--config", f.config, "--state-dir", f.state}, args...), &out, &err, f.o)
	return code, out.String(), err.String()
}
func (f *fixture) scan() object {
	f.t.Helper()
	code, _, err := f.run("scan")
	if code != 0 {
		f.t.Fatal(code, err)
	}
	v, e := readInventory(context.Background(), filepath.Join(f.state, "inventory.json"))
	if e != nil {
		b, _ := os.ReadFile(filepath.Join(f.state, "inventory.json"))
		f.t.Fatal(e, string(b))
	}
	return v
}
func onlyBundle(t *testing.T, v object) object {
	t.Helper()
	a := arr(v["bundles"])
	if len(a) != 1 {
		t.Fatalf("bundles: %s", encoded(t, a))
	}
	return obj(a[0])
}
func snapshot(t *testing.T, p string) map[string]metadata {
	t.Helper()
	m := map[string]metadata{}
	e := filepath.WalkDir(p, func(p string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		v, e := (systemFS{}).Lstat(context.Background(), p)
		if e != nil {
			return e
		}
		m[p] = v
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
	return m
}
func TestScanMetadataOnlyExclusionsHardlinksOverlap(t *testing.T) {
	f := newFixture(t)
	p := f.file("task/result.sql")
	f.file("task/.env.secret")
	f.file("task/node_modules/no.sql")
	f.file("task/.ssh/no.sql")
	if e := os.Link(p, filepath.Join(f.root, "task/copy.sql")); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(f.base, filepath.Join(f.root, "task/link")); e != nil {
		t.Fatal(e)
	}
	f.configure([]any{object{"path": f.root, "mode": "bundles"}, object{"path": filepath.Join(f.root, "task"), "mode": "bundles"}}, nil)
	before := snapshot(t, f.root)
	inv := f.scan()
	b := onlyBundle(t, inv)
	if intValue(b["files"]) != 2 || intValue(obj(inv["totals"])["files"]) != 1 || intValue(b["bytes"]) != len("synthetic artifact") {
		t.Fatal(encoded(t, inv))
	}
	if !reflect.DeepEqual(before, snapshot(t, f.root)) {
		t.Fatal("candidate metadata changed")
	}
	if intValue(obj(arr(obj(inv["scan"])["roots"])[0])["excluded_count"]) != 4 {
		t.Fatal(encoded(t, inv))
	}
	for _, name := range []string{"inventory.json", "decisions.json", "report.html", ".lock"} {
		i, e := os.Stat(filepath.Join(f.state, name))
		if e != nil || i.Mode().Perm() != 0600 {
			t.Fatal(name, i, e)
		}
	}
	i, e := os.Stat(f.state)
	if e != nil || i.Mode().Perm() != 0700 {
		t.Fatal(i, e)
	}
}
func TestScanModesAndDiscoveryDepth(t *testing.T) {
	for _, mode := range []string{"shallow", "discover", "bundles", "protected"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t)
			for _, p := range []string{"direct.sql", "source.py", "notes.txt", "project/query.sql", "project/scratch-query.py", "project/fileadmin/images/static.png", "project/tests/artifacts/run/result.png", "project/outputs/result.log", "node_modules/task/no.sql"} {
				f.file(p)
			}
			f.configure([]any{object{"path": f.root, "mode": mode}}, nil)
			inv := f.scan()
			count := intValue(obj(inv["totals"])["files"])
			want := map[string]int{"shallow": 2, "discover": 5, "bundles": 8, "protected": 8}[mode]
			if count != want {
				t.Fatalf("%d want %d: %s", count, want, encoded(t, inv))
			}
			if mode == "protected" && !flag(onlyBundle(t, inv)["protected"]) {
				t.Fatal(inv)
			}
		})
	}
	f := newFixture(t)
	f.file("project/deep/unrelated/source.py")
	f.configure([]any{object{"path": f.root, "mode": "discover", "max_depth": num(1)}}, nil)
	inv := f.scan()
	r := obj(arr(obj(inv["scan"])["roots"])[0])
	if len(arr(r["errors"])) != 0 || len(arr(obj(inv["scan"])["warnings"])) != 1 || !flag(obj(inv["scan"])["complete"]) {
		t.Fatal(encoded(t, inv))
	}
}
func TestScanProtectionOverlapAndShallowCoverage(t *testing.T) {
	f := newFixture(t)
	f.file("direct.sql")
	f.file("task/general.sql")
	f.file("task/baselines/accepted.sql")
	empty := filepath.Join(f.root, "task/owner-storage")
	os.Mkdir(empty, 0700)
	f.configure([]any{object{"path": f.root, "mode": "shallow"}, object{"path": filepath.Join(f.root, "task"), "mode": "protected"}, object{"path": filepath.Join(f.root, "task/baselines"), "mode": "protected"}, object{"path": empty, "mode": "protected"}}, nil)
	inv := f.scan()
	protected := 0
	for _, v := range arr(inv["bundles"]) {
		b := obj(v)
		if flag(b["protected"]) {
			protected++
		}
		if b["path"] == fsDecode(filepath.Join(f.root, "task/general.sql")) {
			if flag(b["protected"]) {
				t.Fatal("loose unrelated file protected")
			}
		}
	}
	if protected != 3 {
		t.Fatal(encoded(t, inv))
	}
	roots := arr(obj(inv["scan"])["roots"])
	if intValue(obj(roots[0])["files"]) != 1 {
		t.Fatal(encoded(t, inv))
	}
	f.configure([]any{object{"path": f.root, "mode": "bundles"}, object{"path": empty, "mode": "protected"}}, nil)
	inv = f.scan()
	for _, v := range arr(inv["bundles"]) {
		b := obj(v)
		if text(b["path"]) == filepath.Join(f.root, "task") && !flag(b["protected"]) {
			t.Fatal("empty protected overlap lost")
		}
	}
}

// Synthetic metadata/readdir seam. It never opens any host candidate or invokes
// Git. Read returns at most n entries, including under injected cancellation.
type fakeFS struct {
	nodes                 map[string]metadata
	contents              map[string]string
	entries               map[string][]fs.DirEntry
	fail                  map[string]error
	opened, closed, reads int
	before                func(string)
	clock                 func()
}

func (f *fakeFS) Lstat(ctx context.Context, p string) (metadata, error) {
	if e := ctx.Err(); e != nil {
		return metadata{}, e
	}
	if f.before != nil {
		f.before(p)
	}
	if e := f.fail[p]; e != nil {
		return metadata{}, e
	}
	m, ok := f.nodes[p]
	if !ok {
		return metadata{}, &os.PathError{Op: "lstat", Path: p, Err: fs.ErrNotExist}
	}
	return m, nil
}
func (f *fakeFS) OpenDir(ctx context.Context, p string) (directory, error) {
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	if e := f.fail[p+"/"]; e != nil {
		return nil, e
	}
	f.opened++
	return &fakeDirectory{f: f, entries: f.entries[p]}, nil
}
func (f *fakeFS) OpenAnchor(ctx context.Context, p string) (anchoredWalker, error) {
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	if _, e := f.Lstat(ctx, p); e != nil {
		return nil, e
	}
	return &fakeAnchoredWalker{f: f, base: p}, nil
}
func (f *fakeFS) OpenGitDir(ctx context.Context, repo string, uid uint32) (*os.File, error) {
	if err := f.VerifyGitMarker(ctx, repo, uid); err != nil {
		return nil, err
	}
	return nil, nil
}
func (f *fakeFS) VerifyGitMarker(ctx context.Context, repo string, uid uint32) error {
	m, e := f.Lstat(ctx, filepath.Join(repo, ".git"))
	if e != nil {
		return e
	}
	if m.Mode&os.ModeSymlink != 0 {
		return fmt.Errorf("Refusing symlink Git metadata in %s", repo)
	}
	if m.UID != uid {
		return fmt.Errorf("Refusing foreign-owned Git metadata in %s", repo)
	}
	if m.Mode.IsDir() {
		hm, he := f.Lstat(ctx, filepath.Join(repo, ".git", "HEAD"))
		if he != nil || hm.Mode&os.ModeSymlink != 0 || !hm.Mode.IsRegular() || hm.UID != uid {
			return fmt.Errorf("Refusing incomplete Git repository in %s: invalid HEAD", repo)
		}
		om, oe := f.Lstat(ctx, filepath.Join(repo, ".git", "objects"))
		if oe != nil || om.Mode&os.ModeSymlink != 0 || !om.Mode.IsDir() || om.UID != uid {
			return fmt.Errorf("Refusing incomplete Git repository in %s: invalid objects", repo)
		}
		return nil
	}
	if m.Mode.IsRegular() {
		if m.Size <= 0 || m.Size > 4096 || !strings.HasPrefix(f.contents[filepath.Join(repo, ".git")], "gitdir:") {
			return fmt.Errorf("Refusing malformed Git pointer file in %s", repo)
		}
		return nil
	}
	return fmt.Errorf("Refusing invalid Git metadata in %s", repo)
}
func (f *fakeFS) VerifyGitToplevel(ctx context.Context, repo, topPath string, uid uint32) error {
	repoMeta, e := f.Lstat(ctx, repo)
	if e != nil {
		return fmt.Errorf("Git repository root unavailable %s: %w", repo, e)
	}
	topMeta, e := f.Lstat(ctx, topPath)
	if e != nil {
		return fmt.Errorf("Git toplevel %s does not match verified repository %s", topPath, repo)
	}
	if !topMeta.Mode.IsDir() || topMeta.Mode&os.ModeSymlink != 0 || topMeta.Dev != repoMeta.Dev || topMeta.Ino != repoMeta.Ino || topMeta.UID != uid {
		return fmt.Errorf("Git toplevel %s differs from verified repository %s", topPath, repo)
	}
	return nil
}

func addFakeGitRepo(f *fakeFS, repo string, uid uint32) {
	f.nodes[filepath.Join(repo, ".git")] = metadata{Mode: os.ModeDir | 0700, UID: uid}
	f.nodes[filepath.Join(repo, ".git", "HEAD")] = metadata{Mode: 0600, UID: uid, Size: 21}
	f.nodes[filepath.Join(repo, ".git", "objects")] = metadata{Mode: os.ModeDir | 0700, UID: uid}
}

func makeGitRepo(t *testing.T, repo string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(repo, ".git", "objects"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, ".git", "refs", "heads"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

type fakeAnchoredWalker struct {
	f    *fakeFS
	base string
}

func (w *fakeAnchoredWalker) Close() error                  { return nil }
func (w *fakeAnchoredWalker) EvictDirs()                    {}
func (w *fakeAnchoredWalker) Pause()                        {}
func (w *fakeAnchoredWalker) Resume() error                 { return nil }
func (w *fakeAnchoredWalker) AnchoredFS(string) candidateFS { return nil }
func (w *fakeAnchoredWalker) DirFile() *os.File             { return nil }
func (w *fakeAnchoredWalker) AnchorInfo() os.FileInfo       { return nil }
func (w *fakeAnchoredWalker) VerifyGitMarker(ctx context.Context, repo string, uid uint32) error {
	return w.f.VerifyGitMarker(ctx, repo, uid)
}
func (w *fakeAnchoredWalker) VerifyGitToplevel(ctx context.Context, repo, topPath string, uid uint32) error {
	return w.f.VerifyGitToplevel(ctx, repo, topPath, uid)
}
func (w *fakeAnchoredWalker) HasGitAncestor(ctx context.Context, segments []string, uid uint32) (bool, error) {
	cur := w.base
	for _, seg := range segments[:max(0, len(segments)-1)] {
		cur = filepath.Join(cur, seg)
		if _, err := w.f.Lstat(ctx, filepath.Join(cur, ".git")); err == nil {
			return true, nil
		}
	}
	return false, nil
}
func (w *fakeAnchoredWalker) LstatAt(ctx context.Context, segments []string, uid uint32) (metadata, bool, error) {
	cur := w.base
	for i, seg := range segments {
		cur = filepath.Join(cur, seg)
		m, e := w.f.Lstat(ctx, cur)
		if e != nil {
			if os.IsNotExist(e) {
				return metadata{}, false, nil
			}
			return metadata{}, false, e
		}
		if m.Mode&os.ModeSymlink != 0 {
			return metadata{}, false, nil
		}
		if i < len(segments)-1 {
			if !m.Mode.IsDir() || m.UID != uid {
				return metadata{}, false, nil
			}
		} else {
			return m, true, nil
		}
	}
	m, e := w.f.Lstat(ctx, w.base)
	return m, e == nil, e
}

type fakeDirectory struct {
	f       *fakeFS
	entries []fs.DirEntry
	offset  int
}

func (d *fakeDirectory) Read(n int) ([]fs.DirEntry, error) {
	d.f.reads++
	if d.f.clock != nil {
		d.f.clock()
	}
	if d.offset == len(d.entries) {
		return nil, io.EOF
	}
	end := d.offset + n
	if end > len(d.entries) {
		end = len(d.entries)
	}
	r := d.entries[d.offset:end]
	d.offset = end
	return r, nil
}
func (d *fakeDirectory) Close() error { d.f.closed++; return nil }

type fakeEntry struct {
	name string
	mode fs.FileMode
}

func (d fakeEntry) Name() string      { return d.name }
func (d fakeEntry) Type() fs.FileMode { return d.mode.Type() }
func (d fakeEntry) IsDir() bool       { return d.mode.IsDir() }
func (d fakeEntry) Info() (fs.FileInfo, error) {
	return nil, errors.New("DirEntry.Info must not be needed")
}
func fakeScanner(t *testing.T, mode string) (*scanner, *fakeFS) {
	t.Helper()
	uid := uint32(501)
	fsys := &fakeFS{nodes: map[string]metadata{"/synthetic": {Mode: fs.ModeDir | 0700, UID: uid}}, contents: map[string]string{}, entries: map[string][]fs.DirEntry{}, fail: map[string]error{}}
	now := time.Date(2026, 10, 16, 0, 0, 0, 0, time.UTC)
	o := Options{UID: &uid, fs: fsys, now: func() time.Time { return now }, git: func(context.Context, string, []string, []byte) (gitResult, error) {
		t.Fatal("unexpected Git invocation")
		return gitResult{}, nil
	}}
	c := config{roots: []rootSpec{{"/synthetic", mode, 8}}, maxFiles: bigInt(10000), seconds: 90}
	return newScanner(context.Background(), c, o), fsys
}
func bigInt(n int64) *big.Int { return big.NewInt(n) }
func addFakeFile(f *fakeFS, p string, m metadata) {
	f.nodes[p] = m
	dir := filepath.Dir(p)
	f.entries[dir] = append(f.entries[dir], fakeEntry{filepath.Base(p), m.Mode})
}
func TestInjectedUnicodeIntegerOwnerAndSharedTemp(t *testing.T) {
	s, f := fakeScanner(t, "bundles")
	s.config.sharedTemp = "/synthetic"
	m := f.nodes["/synthetic"]
	m.UID = 0
	f.nodes["/synthetic"] = m
	for i, p := range []string{"/synthetic/🚀.sql", "/synthetic/query-\xff.sql", "/synthetic/é.sql", "/synthetic/e\u0301.sql"} {
		addFakeFile(f, p, metadata{UID: 501, Dev: 18446744073709551615, Ino: uint64(9007199254740993 + i), NS: -1, Size: 3})
	}
	addFakeFile(f, "/synthetic/foreign.sql", metadata{UID: 502})
	inv, e := s.run("/state")
	if e != nil {
		t.Fatal(e)
	}
	if intValue(obj(inv["totals"])["files"]) != 4 {
		t.Fatal(encoded(t, inv))
	}
	paths := []string{}
	for _, b := range arr(inv["bundles"]) {
		paths = append(paths, text(obj(b)["path"]))
	}
	if !sort.SliceIsSorted(paths, func(i, j int) bool { return pyLess(paths[i], paths[j]) }) {
		t.Fatal(paths)
	}
	if !strings.Contains(encoded(t, inv), `18446744073709551615`) {
		t.Fatal("integer lost")
	}
	if f.opened != f.closed {
		t.Fatal("directory leaked")
	}
}
func TestInjectedIncrementalBudgetAndCancellation(t *testing.T) {
	for _, cancelExternal := range []bool{false, true} {
		t.Run(fmt.Sprint(cancelExternal), func(t *testing.T) {
			s, f := fakeScanner(t, "bundles")
			for i := 0; i < 5000; i++ {
				f.entries["/synthetic"] = append(f.entries["/synthetic"], fakeEntry{fmt.Sprintf(".env-%05d", i), 0})
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s.ctx = ctx
			s.git.ctx = ctx
			start := s.begin
			f.clock = func() {
				if cancelExternal {
					cancel()
				} else {
					start = start.Add(100 * time.Second)
				}
			}
			s.now = func() time.Time { return start }
			inv, e := s.run("/state")
			if cancelExternal {
				if !errors.Is(e, context.Canceled) || inv != nil {
					t.Fatal(inv, e)
				}
			} else if e != nil || flag(obj(inv["scan"])["complete"]) || len(arr(obj(inv["scan"])["warnings"])) != 1 {
				t.Fatal(inv, e)
			}
			if f.reads != 1 || f.opened != f.closed {
				t.Fatal(f.reads, f.opened, f.closed)
			}
		})
	}
}
func TestWideDirectoryStopsAtRemainingFileBudget(t *testing.T) {
	s, f := fakeScanner(t, "bundles")
	s.config.maxFiles = bigInt(260)
	s.seen["/already-counted"] = true
	for i := 0; i < 5000; i++ {
		f.entries["/synthetic"] = append(f.entries["/synthetic"], fakeEntry{fmt.Sprintf("trace-%05d", i), 0})
	}
	root := object{}
	entries, err := s.entries("/synthetic", root)
	if err != nil || len(entries) != 259 || f.reads != 3 || f.opened != f.closed || !s.limited || root["status"] != "incomplete" {
		t.Fatalf("retained %d entries in %d reads, root %v, error %v", len(entries), f.reads, root, err)
	}
}

func TestScanFileAndDepthLimits(t *testing.T) {
	f := newFixture(t)
	f.file("task/a.sql")
	f.file("task/b.sql")
	f.file("task/nested/c.sql")
	for _, r := range []struct{ depth, files int }{{0, 100}, {8, 1}} {
		f.configure([]any{object{"path": f.root, "mode": "bundles", "max_depth": num(r.depth)}}, object{"max_files": num(r.files), "max_seconds": num(30)})
		inv := f.scan()
		if flag(obj(inv["scan"])["complete"]) || flag(onlyBundle(t, inv)["complete"]) {
			t.Fatal(encoded(t, inv))
		}
	}
}
func TestInjectedReadFailureAndDisappearance(t *testing.T) {
	s, f := fakeScanner(t, "bundles")
	f.fail["/synthetic/"] = errors.New("synthetic denied")
	inv, e := s.run("/state")
	if e != nil || flag(obj(inv["scan"])["complete"]) {
		t.Fatal(inv, e)
	}
	s, f = fakeScanner(t, "bundles")
	addFakeFile(f, "/synthetic/a.sql", metadata{UID: 501})
	f.fail["/synthetic/a.sql"] = errors.New("synthetic disappeared")
	inv, e = s.run("/state")
	if e != nil || flag(obj(inv["scan"])["complete"]) {
		t.Fatal(inv, e)
	}
}

func TestDiscoverExcludesFrameworkVarReportsPruneAndPlainReferences(t *testing.T) {
	f := newFixture(t)
	for _, p := range []string{
		"repo/var/cache/template.php",
		"repo/var/lock/run.tmp",
		"repo/var/session/sess.log",
		"repo/reports/core/index.html",
		"repo/docs/reference/guide.md",
		"repo/skills/demo/references/spec.md",
		"repo/.ddev/config.log",
		"repo/.pnpm-store/v3/file.png",
		"repo/.pytest_cache/v/cache.log",
		"repo/.ruff_cache/0.1/data.tmp",
		"repo/.phpunit.cache/result.log",
		"repo/.nuxt/dist.js",
		"repo/.svelte-kit/output.js",
		"repo/.turbo/cache.log",
		"repo/.parcel-cache/item.tmp",
		"repo/target/debug/out.log",
		"repo/coverage/index.html",
		"repo/artifacts/baselines/keep.png",
	} {
		f.file(p)
	}
	f.configure([]any{object{"path": f.root, "mode": "discover", "max_depth": num(8)}}, nil)
	inv := f.scan()
	b := onlyBundle(t, inv)
	wantPath := fsDecode(filepath.Join(f.root, "repo/artifacts/baselines"))
	if text(b["path"]) != wantPath || !flag(b["protected"]) || text(b["kind"]) != "protected" {
		t.Fatalf("expected only artifacts/baselines protected bundle, got: %s", encoded(t, inv))
	}
	if !strings.Contains(encoded(t, b["protection_reasons"]), "retained baseline or reference") {
		t.Fatalf("missing baseline protection reason: %s", encoded(t, b))
	}
	if text(obj(b["signals"])["suggested_lifespan"]) != "protected" {
		t.Fatalf("protected bundle signals wrong: %s", encoded(t, b["signals"]))
	}
}

func TestGitFirstUntrackedDiscoveryAndModernAgentDirs(t *testing.T) {
	f := newFixture(t)
	repo := filepath.Join(f.root, "repo")
	makeGitRepo(t, repo)
	for _, rel := range []string{
		"src/verify_login.mjs",
		"src/normal.ts",
		"scripts/check-links.py",
		"deep/a/b/shot.png",
		"deep/a/b/clip.mp4",
		"deep/a/b/report.pdf",
		"deep/a/b/page.html",
		"deep/trace-run/playwright-trace.zip",
		"backups/archive.zip",
		"notes.md",
		"docs/plain.md",
		"docs/reference/guide.md",
		"target/shot.png",
		".env.local",
		"credentials-backup.png",
		"Credentials_prod.txt",
		"docs/credentials.yaml",
		"_temp/scratch.log",
		".playwright-cli/snap.png",
		".playwright-mcp/view.png",
		".agent-tmp/task-1/out.log",
		".agent-scratch/run.tmp",
		".runtime/daemon.log",
	} {
		f.file(filepath.Join("repo", rel))
	}
	// Symlink directory inside repo must be rejected even if Git lists a path beneath it.
	outside := filepath.Join(f.base, "outside")
	f.write(filepath.Join(outside, "leak.png"), "outside")
	if err := os.Symlink(outside, filepath.Join(repo, "linked")); err != nil {
		t.Fatal(err)
	}
	untrackedList := []string{
		"src/verify_login.mjs",
		"src/normal.ts",
		"scripts/check-links.py",
		"deep/a/b/shot.png",
		"deep/a/b/clip.mp4",
		"deep/a/b/report.pdf",
		"deep/a/b/page.html",
		"deep/trace-run/playwright-trace.zip",
		"backups/archive.zip",
		"notes.md",
		"docs/plain.md",
		"docs/reference/guide.md",
		"target/shot.png",
		".env.local",
		"credentials-backup.png",
		"Credentials_prod.txt",
		"docs/credentials.yaml",
		"linked/leak.png",
		"_temp/scratch.log",
		".playwright-cli/snap.png",
		".playwright-mcp/view.png",
		".agent-tmp/task-1/out.log",
		".agent-scratch/run.tmp",
		".runtime/daemon.log",
	}
	f.o.git = func(ctx context.Context, r string, args []string, input []byte) (gitResult, error) {
		switch args[0] {
		case "ls-files":
			if len(args) > 1 && args[1] == "--others" {
				return gitResult{output: []byte(strings.Join(untrackedList, "\x00") + "\x00"), code: 0}, nil
			}
			return gitResult{output: nil, code: 0}, nil
		case "rev-parse":
			if len(args) > 1 && args[1] == "--show-toplevel" {
				return gitResult{output: []byte(r + "\n"), code: 0}, nil
			}
			return gitResult{output: []byte(r + "/.git\n"), code: 0}, nil
		case "check-ignore":
			return gitResult{output: nil, code: 1}, nil
		}
		return gitResult{}, fmt.Errorf("unexpected git args: %v", args)
	}
	f.configure([]any{object{"path": f.root, "mode": "discover", "max_depth": num(8)}}, nil)
	inv := f.scan()
	if text(inv["schema"]) != inventorySchema {
		t.Fatalf("schema = %q, want %q", text(inv["schema"]), inventorySchema)
	}
	found := map[string]bool{}
	for _, bv := range arr(inv["bundles"]) {
		b := obj(bv)
		for _, mv := range arr(b["members"]) {
			rel, err := filepath.Rel(repo, text(obj(mv)["path"]))
			if err == nil {
				found[filepath.ToSlash(rel)] = true
			}
		}
	}
	for _, want := range []string{
		"src/verify_login.mjs",
		"scripts/check-links.py",
		"deep/a/b/shot.png",
		"deep/a/b/clip.mp4",
		"deep/a/b/report.pdf",
		"deep/a/b/page.html",
		"deep/trace-run/playwright-trace.zip",
		"notes.md",
		"_temp/scratch.log",
		".playwright-cli/snap.png",
		".playwright-mcp/view.png",
		".agent-tmp/task-1/out.log",
		".agent-scratch/run.tmp",
		".runtime/daemon.log",
	} {
		if !found[want] {
			t.Fatalf("missing expected untracked artifact %q in %v", want, found)
		}
	}
	for _, unwanted := range []string{
		"src/normal.ts",
		"backups/archive.zip",
		"docs/plain.md",
		"docs/reference/guide.md",
		"target/shot.png",
		".env.local",
		"credentials-backup.png",
		"Credentials_prod.txt",
		"docs/credentials.yaml",
		"linked/leak.png",
	} {
		if found[unwanted] {
			t.Fatalf("unexpected non-artifact or unsafe file admitted: %q", unwanted)
		}
	}
}

func TestSmartBundlingAndPhysicalByteDeduplication(t *testing.T) {
	f := newFixture(t)
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	f.o.now = func() time.Time { return now }
	repo := filepath.Join(f.root, "repo")
	makeGitRepo(t, repo)
	untracked := []string{}
	var firstShot string
	for i := 0; i < 20; i++ {
		rel := fmt.Sprintf("docs/shot-%02d.png", i)
		untracked = append(untracked, rel)
		if i == 19 {
			if err := os.Link(firstShot, filepath.Join(repo, rel)); err != nil {
				t.Fatal(err)
			}
			continue
		}
		p := f.file(filepath.Join("repo", rel))
		if i == 0 {
			firstShot = p
		}
		stamp := now.Add(-10 * 24 * time.Hour)
		if err := os.Chtimes(p, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	// Flat artifacts folder keeps a stable file-group ID across 1 day AND multiple days (no date-dependent flipping).
	day1 := time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)
	day2 := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	p1 := f.file("repo/artifacts/a-0.png")
	_ = os.Chtimes(p1, day1, day1)
	// Nested .agent-runtime/runs subdirs become separate task bundles.
	f.file("repo/.agent-runtime/runs/run-1/out.log")
	f.file("repo/.agent-runtime/runs/run-2/out.log")

	f.o.git = func(ctx context.Context, r string, args []string, input []byte) (gitResult, error) {
		switch args[0] {
		case "ls-files":
			if len(args) > 1 && args[1] == "--others" {
				return gitResult{output: []byte(strings.Join(untracked, "\x00") + "\x00"), code: 0}, nil
			}
			return gitResult{output: nil, code: 0}, nil
		case "rev-parse":
			if len(args) > 1 && args[1] == "--show-toplevel" {
				return gitResult{output: []byte(r + "\n"), code: 0}, nil
			}
			return gitResult{output: []byte(r + "/.git\n"), code: 0}, nil
		case "check-ignore":
			return gitResult{output: nil, code: 1}, nil
		}
		return gitResult{}, nil
	}
	f.configure([]any{object{"path": f.root, "mode": "discover", "max_depth": num(8)}}, nil)
	inv1 := f.scan()
	artifactsDir := fsDecode(filepath.Join(repo, "artifacts"))
	var artID1 string
	for _, bv := range arr(inv1["bundles"]) {
		b := obj(bv)
		if text(b["path"]) == artifactsDir {
			if text(b["kind"]) != "file-group" {
				t.Fatalf("expected flat artifacts to be file-group on 1 day, got: %s", encoded(t, b))
			}
			artID1 = text(b["id"])
		}
	}
	if artID1 != fileGroupBundleID(filepath.Join(repo, "artifacts"), "screenshots") {
		t.Fatalf("unexpected flat artifacts ID: %q", artID1)
	}

	// Add a screenshot from a second UTC day into flat artifacts: ID and kind must stay identical!
	p2 := f.file("repo/artifacts/b-0.png")
	_ = os.Chtimes(p2, day2, day2)
	inv := f.scan()

	docsDir := fsDecode(filepath.Join(repo, "docs"))
	var docsBundle, artBundle object
	artifactBundles := 0
	runBundles := 0
	for _, bv := range arr(inv["bundles"]) {
		b := obj(bv)
		switch text(b["path"]) {
		case docsDir:
			docsBundle = b
		case artifactsDir:
			artifactBundles++
			artBundle = b
		case fsDecode(filepath.Join(repo, ".agent-runtime/runs/run-1")), fsDecode(filepath.Join(repo, ".agent-runtime/runs/run-2")):
			runBundles++
			if text(obj(b["signals"])["category"]) != "task-bundle" {
				t.Fatalf("expected task-bundle category for run dir: %s", encoded(t, b))
			}
		}
	}
	if docsBundle == nil {
		t.Fatalf("expected grouped bundle for docs screenshots: %s", encoded(t, inv))
	}
	if text(docsBundle["kind"]) != "file-group" || text(docsBundle["id"]) != fileGroupBundleID(filepath.Join(repo, "docs"), "screenshots") {
		t.Fatalf("unexpected docs file-group identity: %s", encoded(t, docsBundle))
	}
	if intValue(docsBundle["files"]) != 20 || intValue(docsBundle["bytes"]) != 19*len("synthetic artifact") {
		t.Fatalf("expected 20 files with 19 unique inodes of bytes, got: %s", encoded(t, docsBundle))
	}
	sig := obj(docsBundle["signals"])
	if text(sig["category"]) != "screenshots" || text(sig["git_summary"]) != "all-untracked" || intValue(sig["age_days"]) != 10 || text(sig["suggested_lifespan"]) != "ephemeral" {
		t.Fatalf("unexpected signals: %s", encoded(t, sig))
	}
	if artifactBundles != 1 || text(artBundle["id"]) != artID1 || text(artBundle["kind"]) != "file-group" || intValue(artBundle["files"]) != 2 {
		t.Fatalf("flat artifacts flipped across multi-day addition: count=%d got=%s wantID=%s", artifactBundles, encoded(t, artBundle), artID1)
	}
	if runBundles != 2 {
		t.Fatalf("expected 2 separate run bundles under .agent-runtime/runs, got %d", runBundles)
	}
}

func TestSignalsSafetyInvariants(t *testing.T) {
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	oldNS := now.Add(-5 * 24 * time.Hour).UnixNano()
	futureNS := now.Add(2 * time.Hour).UnixNano()

	cases := []struct {
		name       string
		path, kind string
		project    string
		types      object
		git        object
		protected  bool
		complete   bool
		files      int
		ns         int64
		wantCat    string
		wantGit    string
		wantAge    int
		wantLife   string
	}{
		{
			name: "untracked screenshots ephemeral",
			path: "/dev/p/docs", kind: "file-group", project: "/dev/p",
			types: object{"png": num(4)}, git: object{"tracked": num(0), "ignored": num(0), "untracked": num(4), "not_repo": num(0), "unknown": num(0)},
			complete: true, files: 4, ns: oldNS,
			wantCat: "screenshots", wantGit: "all-untracked", wantAge: 5, wantLife: "ephemeral",
		},
		{
			name: "tracked screenshots never ephemeral",
			path: "/dev/p/docs", kind: "file-group", project: "/dev/p",
			types: object{"png": num(4)}, git: object{"tracked": num(1), "ignored": num(0), "untracked": num(3), "not_repo": num(0), "unknown": num(0)},
			complete: true, files: 4, ns: oldNS,
			wantCat: "screenshots", wantGit: "has-tracked", wantAge: 5, wantLife: "review",
		},
		{
			name: "uncertain git never ephemeral",
			path: "/dev/p/.playwright-cli", kind: "directory", project: "/dev/p",
			types: object{"png": num(2)}, git: object{"tracked": num(0), "ignored": num(0), "untracked": num(0), "not_repo": num(0), "unknown": num(2)},
			complete: true, files: 2, ns: oldNS,
			wantCat: "playwright", wantGit: "uncertain", wantAge: 5, wantLife: "review",
		},
		{
			name: "incomplete never ephemeral",
			path: "/dev/p/.playwright-cli", kind: "directory", project: "/dev/p",
			types: object{"png": num(2)}, git: object{"tracked": num(0), "ignored": num(2), "untracked": num(0), "not_repo": num(0), "unknown": num(0)},
			complete: false, files: 2, ns: oldNS,
			wantCat: "playwright", wantGit: "all-ignored", wantAge: 5, wantLife: "review",
		},
		{
			name: "protected never ephemeral",
			path: "/dev/p/artifacts/baselines", kind: "protected", project: "/dev/p",
			types: object{"png": num(2)}, git: object{"tracked": num(0), "ignored": num(2), "untracked": num(0), "not_repo": num(0), "unknown": num(0)},
			protected: true, complete: true, files: 2, ns: futureNS,
			wantCat: "screenshots", wantGit: "all-ignored", wantAge: 0, wantLife: "protected",
		},
		{
			name: "mixed untracked and ignored scripts",
			path: "/dev/p/_temp", kind: "directory", project: "/dev/p",
			types: object{"mjs": num(2)}, git: object{"tracked": num(0), "ignored": num(1), "untracked": num(1), "not_repo": num(0), "unknown": num(0)},
			complete: true, files: 2, ns: oldNS,
			wantCat: "scripts", wantGit: "mixed-untracked-ignored", wantAge: 5, wantLife: "task",
		},
		{
			name: "outside repo temp ephemeral",
			path: "/private/tmp/run", kind: "directory", project: "",
			types: object{"txt": num(1)}, git: object{"tracked": num(0), "ignored": num(0), "untracked": num(0), "not_repo": num(1), "unknown": num(0)},
			complete: true, files: 1, ns: oldNS,
			wantCat: "temp", wantGit: "outside-repo", wantAge: 5, wantLife: "ephemeral",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sig := computeSignals(tc.path, tc.kind, tc.project, tc.types, tc.git, tc.protected, tc.complete, tc.files, tc.ns, true, now, "/private/tmp")
			if err := validateSignals(sig); err != nil {
				t.Fatalf("invalid signals: %v", err)
			}
			if text(sig["category"]) != tc.wantCat || text(sig["git_summary"]) != tc.wantGit || intValue(sig["age_days"]) != tc.wantAge || text(sig["suggested_lifespan"]) != tc.wantLife {
				t.Fatalf("got %s, want cat=%s git=%s age=%d life=%s", encoded(t, sig), tc.wantCat, tc.wantGit, tc.wantAge, tc.wantLife)
			}
			reasonsText := encoded(t, sig["suggestion_reasons"])
			if strings.Contains(reasonsText, "ago") {
				t.Fatalf("suggestion_reasons must not contain volatile relative-age prose: %s", reasonsText)
			}
			if !strings.Contains(reasonsText, "newest member ") {
				t.Fatalf("suggestion_reasons missing durable date fact: %s", reasonsText)
			}
		})
	}
}

func TestSafeEntryExcludesCredentialsPrefixes(t *testing.T) {
	for _, blocked := range []string{"credentials", "credentials.json", "credentials-backup.png", "credentials.yaml", "Credentials_prod.txt", "CREDENTIALS.log", ".env", ".ENV.local"} {
		if safeEntry(blocked) {
			t.Fatalf("safeEntry unexpectedly allowed %q", blocked)
		}
	}
	for _, allowed := range []string{"screenshot.png", "verify_login.mjs", "notes.md"} {
		if !safeEntry(allowed) {
			t.Fatalf("safeEntry unexpectedly blocked %q", allowed)
		}
	}
}

func TestUntrackedFailureMarksWholeRepoIncompleteAndNeverEphemeral(t *testing.T) {
	f := newFixture(t)
	repo := filepath.Join(f.root, "repo")
	makeGitRepo(t, repo)
	f.file("repo/_temp/shot.png")
	f.o.git = func(ctx context.Context, r string, args []string, input []byte) (gitResult, error) {
		switch args[0] {
		case "ls-files":
			if len(args) > 1 && args[1] == "--others" {
				return gitResult{}, errGitOutputLimit
			}
			return gitResult{output: nil, code: 0}, nil
		case "rev-parse":
			if len(args) > 1 && args[1] == "--show-toplevel" {
				return gitResult{output: []byte(r + "\n"), code: 0}, nil
			}
			return gitResult{output: []byte(r + "/.git\n"), code: 0}, nil
		case "check-ignore":
			return gitResult{output: []byte("_temp/shot.png\x00"), code: 0}, nil
		}
		return gitResult{}, nil
	}
	f.configure([]any{object{"path": f.root, "mode": "discover", "max_depth": num(8)}}, nil)
	inv := f.scan()
	b := onlyBundle(t, inv)
	if flag(b["complete"]) {
		t.Fatalf("bundle in partial repo should be incomplete: %s", encoded(t, b))
	}
	if text(obj(b["signals"])["suggested_lifespan"]) == "ephemeral" {
		t.Fatalf("bundle in partial repo must never suggest ephemeral: %s", encoded(t, b["signals"]))
	}
	if flag(obj(inv["scan"])["complete"]) {
		t.Fatalf("scan with failed untracked discovery should be incomplete: %s", encoded(t, inv["scan"]))
	}
}

func TestPreGitBudgetCheckSkipsUntrackedDiscovery(t *testing.T) {
	f := newFixture(t)
	repo := filepath.Join(f.root, "repo")
	makeGitRepo(t, repo)
	f.file("a-first.sql")
	f.file("repo/shot.png")
	untrackedCalled := false
	f.o.git = func(ctx context.Context, r string, args []string, input []byte) (gitResult, error) {
		if args[0] == "ls-files" && len(args) > 1 && args[1] == "--others" {
			untrackedCalled = true
		}
		return gitResult{output: nil, code: 0}, nil
	}
	f.configure([]any{object{"path": f.root, "mode": "discover", "max_depth": num(8)}}, object{"max_files": num(1), "max_seconds": num(30)})
	inv := f.scan()
	if untrackedCalled {
		t.Fatal("git ls-files --others ran after max_files budget was exhausted")
	}
	if flag(obj(inv["scan"])["complete"]) {
		t.Fatalf("budget-exhausted scan should be incomplete: %s", encoded(t, inv["scan"]))
	}
}

func TestFileGroupIDStabilityAcrossSingleAndMultiFile(t *testing.T) {
	f := newFixture(t)
	repo := filepath.Join(f.root, "repo")
	makeGitRepo(t, repo)
	shot1 := f.file("repo/docs/shot-01.png")
	untracked := []string{"docs/shot-01.png"}
	f.o.git = func(ctx context.Context, r string, args []string, input []byte) (gitResult, error) {
		switch args[0] {
		case "ls-files":
			if len(args) > 1 && args[1] == "--others" {
				return gitResult{output: []byte(strings.Join(untracked, "\x00") + "\x00"), code: 0}, nil
			}
			return gitResult{output: nil, code: 0}, nil
		case "rev-parse":
			if len(args) > 1 && args[1] == "--show-toplevel" {
				return gitResult{output: []byte(r + "\n"), code: 0}, nil
			}
			return gitResult{output: []byte(r + "/.git\n"), code: 0}, nil
		case "check-ignore":
			return gitResult{output: nil, code: 1}, nil
		}
		return gitResult{}, nil
	}
	f.configure([]any{object{"path": f.root, "mode": "discover", "max_depth": num(8)}}, nil)

	b1 := onlyBundle(t, f.scan())
	if text(b1["kind"]) != "file-group" || intValue(b1["files"]) != 1 {
		t.Fatalf("expected singleton file-group, got: %s", encoded(t, b1))
	}
	id1 := text(b1["id"])
	if id1 != fileGroupBundleID(filepath.Join(repo, "docs"), "screenshots") {
		t.Fatalf("unexpected singleton file-group ID: %q", id1)
	}

	shot2 := f.file("repo/docs/shot-02.png")
	untracked = []string{"docs/shot-01.png", "docs/shot-02.png"}
	b2 := onlyBundle(t, f.scan())
	if text(b2["kind"]) != "file-group" || text(b2["id"]) != id1 || intValue(b2["files"]) != 2 {
		t.Fatalf("bundle ID flapped from %q to %q across 1 -> 2 files", id1, text(b2["id"]))
	}

	_ = os.Remove(shot2)
	_ = shot1
	untracked = []string{"docs/shot-01.png"}
	b3 := onlyBundle(t, f.scan())
	if text(b3["kind"]) != "file-group" || text(b3["id"]) != id1 || intValue(b3["files"]) != 1 {
		t.Fatalf("bundle ID flapped from %q to %q across 2 -> 1 files", id1, text(b3["id"]))
	}
}

func TestAnchoredWalkerRefusesSymlinkComponent(t *testing.T) {
	f := newFixture(t)
	realDir := filepath.Join(f.root, "real")
	f.write(filepath.Join(realDir, "a.png"), "ok")
	outside := filepath.Join(f.base, "outside")
	f.write(filepath.Join(outside, "escape.png"), "escape")
	if err := os.Symlink(outside, filepath.Join(f.root, "linked")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "escape.png"), filepath.Join(realDir, "leaf-link.png")); err != nil {
		t.Fatal(err)
	}
	walker, err := (systemFS{}).OpenAnchor(t.Context(), f.root)
	if err != nil {
		t.Fatal(err)
	}
	defer walker.Close()
	uid := uint32(os.Getuid())
	if _, ok, err := walker.LstatAt(t.Context(), []string{"real", "a.png"}, uid); err != nil || !ok {
		t.Fatalf("expected real file ok, got ok=%v err=%v", ok, err)
	}
	if _, ok, err := walker.LstatAt(t.Context(), []string{"linked", "escape.png"}, uid); err != nil || ok {
		t.Fatalf("symlink intermediate dir was not excluded: ok=%v err=%v", ok, err)
	}
	if _, ok, err := walker.LstatAt(t.Context(), []string{"real", "leaf-link.png"}, uid); err != nil || ok {
		t.Fatalf("symlink leaf was not excluded: ok=%v err=%v", ok, err)
	}
}

func TestAnchoredCandidateFSAndGitMarkerVerification(t *testing.T) {
	f := newFixture(t)
	repo := filepath.Join(f.root, "repo")
	makeGitRepo(t, repo)
	f.write(filepath.Join(repo, "_temp", "a.png"), "ok")

	anchor, err := openAnchoredDir(repo)
	if err != nil {
		t.Fatal(err)
	}
	defer anchor.Close()
	afs := newAnchoredCandidateFS(repo, anchor)
	uid := uint32(os.Getuid())

	if _, err := afs.Lstat(t.Context(), filepath.Join(repo, "_temp", "a.png")); err != nil {
		t.Fatalf("anchored Lstat inside repo failed: %v", err)
	}
	if _, err := afs.Lstat(t.Context(), f.root); err == nil {
		t.Fatal("anchored Lstat allowed escaping parent path")
	}
	if dir, err := afs.OpenDir(t.Context(), filepath.Join(repo, "_temp")); err != nil {
		t.Fatalf("anchored OpenDir failed: %v", err)
	} else {
		_ = dir.Close()
	}
	if _, err := afs.OpenDir(t.Context(), f.root); err == nil {
		t.Fatal("anchored OpenDir allowed escaping parent path")
	}
	if err := afs.VerifyGitMarker(t.Context(), repo, uid); err != nil {
		t.Fatalf("valid git marker rejected: %v", err)
	}
	if err := afs.VerifyGitToplevel(t.Context(), repo, repo, uid); err != nil {
		t.Fatalf("valid git toplevel rejected: %v", err)
	}

	// Swap repo at the same pathname to a different directory (new inode):
	// anchored Lstat and descriptor-anchored Git stay pinned to the original
	// held directory (or fail closed without cgo), never reading the swapped repo.
	f.write(filepath.Join(repo, "original.png"), "orig")
	moved := filepath.Join(f.root, "repo-moved")
	if err := os.Rename(repo, moved); err != nil {
		t.Fatal(err)
	}
	makeGitRepo(t, repo)
	f.write(filepath.Join(repo, "swapped-evil.png"), "evil")
	if _, err := afs.Lstat(t.Context(), filepath.Join(repo, "_temp", "a.png")); err != nil {
		t.Fatalf("anchored Lstat did not remain pinned to original open fd after path swap: %v", err)
	}
	if err := afs.VerifyGitToplevel(t.Context(), repo, repo, uid); err == nil {
		t.Fatal("VerifyGitToplevel failed to detect swapped directory at same pathname")
	}
	if err := afs.VerifyGitToplevel(t.Context(), repo, moved, uid); err != nil {
		t.Fatalf("VerifyGitToplevel rejected actual moved path of held inode: %v", err)
	}
	// Check VerifyGitMarker also rejects an incomplete .git directory missing refs/HEAD.
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte(""), 0600); err != nil {
		t.Fatal(err)
	}
	c := newClassifier(t.Context(), afs, time.Now, time.Now(), 30, uid, nil)
	defer c.Close()
	paths, uerr := c.untracked(repo)
	for _, p := range paths {
		if strings.Contains(p, "swapped-evil.png") {
			t.Fatalf("Git subprocess escaped held descriptor into swapped repo: %v", paths)
		}
	}
	if uerr == nil {
		foundOrig := false
		for _, p := range paths {
			if p == "original.png" {
				foundOrig = true
			}
		}
		if !foundOrig {
			t.Fatalf("descriptor-anchored Git did not read original held repo: %v", paths)
		}
	} else if anchoredGitSupported() {
		t.Fatalf("descriptor-anchored Git failed unexpectedly on held repo after path swap: %v", uerr)
	}

	// Full-scan classifier must also hold ONE repo anchor across untracked
	// discovery and later classification, even if the repo path is swapped in between.
	fullRepo := filepath.Join(f.root, "full-swap-repo")
	makeGitRepo(t, fullRepo)
	f.write(filepath.Join(fullRepo, "first.png"), "one")
	fc := newClassifier(t.Context(), systemFS{}, time.Now, time.Now(), 30, uid, nil)
	defer fc.Close()
	fullPaths, ferr := fc.untracked(fullRepo)
	if anchoredGitSupported() {
		if ferr != nil {
			t.Fatalf("full-scan untracked failed: %v", ferr)
		}
		fullMoved := filepath.Join(f.root, "full-swap-moved")
		if err := os.Rename(fullRepo, fullMoved); err != nil {
			t.Fatal(err)
		}
		makeGitRepo(t, fullRepo)
		f.write(filepath.Join(fullRepo, ".gitignore"), "first.png\n")
		f.write(filepath.Join(fullRepo, "first.png"), "swapped-ignored")
		counts, _, errs, cerr := fc.classify([]any{object{"path": fsDecode(filepath.Join(fullRepo, "first.png"))}})
		if cerr != nil || len(errs) != 0 {
			t.Fatalf("full-scan classify on held repo failed after path swap: err=%v errs=%v", cerr, errs)
		}
		if intValue(counts["untracked"]) != 1 || intValue(counts["ignored"]) != 0 {
			t.Fatalf("full-scan classify mixed swapped repo rules into held repo: %s", encoded(t, counts))
		}
		_ = fullPaths
	} else if ferr == nil {
		t.Fatal("expected fail-closed error when descriptor-anchored Git is unavailable")
	}

	// End-to-end full scan swap test: if the repository path is replaced on
	// disk right after discoverGitUntracked opens its anchor, INCLUDING a fake
	// nested `.git` marker inside replacement `artifacts/.git`, the subsequent
	// ordinary artifacts/ walk AND final Git classification must stay pinned to
	// the original held repository inode and never classify against the
	// replacement nested repository.
	e2eRoot := filepath.Join(f.base, "e2e-full-swap")
	e2eRepo := filepath.Join(e2eRoot, "proj")
	makeGitRepo(t, e2eRepo)
	f.write(filepath.Join(e2eRepo, ".gitignore"), "artifacts/ignored-orig.png\n")
	f.write(filepath.Join(e2eRepo, "artifacts", "ignored-orig.png"), "orig-ignored")
	f.write(filepath.Join(e2eRepo, "artifacts", "untracked-orig.png"), "orig-untracked")
	swapped := false
	classifiedRepos := map[string]bool{}
	f.configure([]any{object{"path": e2eRoot, "mode": "discover", "max_depth": num(7)}}, object{"max_files": num(1000), "max_seconds": num(30)})
	f.o.git = func(ctx context.Context, r string, args []string, input []byte) (gitResult, error) {
		classifiedRepos[r] = true
		switch args[0] {
		case "rev-parse":
			if len(args) > 1 && args[1] == "--show-toplevel" {
				return gitResult{output: []byte(r + "\n"), code: 0}, nil
			}
			return gitResult{output: []byte(r + "/.git\n"), code: 0}, nil
		case "ls-files":
			if len(args) > 1 && args[1] == "--others" && r == e2eRepo && !swapped {
				swapped = true
				e2eMoved := filepath.Join(f.base, "e2e-proj-moved")
				if err := os.Rename(e2eRepo, e2eMoved); err != nil {
					t.Fatal(err)
				}
				makeGitRepo(t, e2eRepo)
				// Place a nested .git repo at e2eRepo/artifacts in the replacement tree!
				makeGitRepo(t, filepath.Join(e2eRepo, "artifacts"))
				f.write(filepath.Join(e2eRepo, "artifacts", "injected-replacement.png"), "evil")
				return gitResult{output: []byte("artifacts/untracked-orig.png\x00"), code: 0}, nil
			}
			return gitResult{output: nil, code: 0}, nil
		case "check-ignore":
			return gitResult{output: []byte("artifacts/ignored-orig.png\x00"), code: 0}, nil
		}
		return gitResult{}, nil
	}
	e2eInv := f.scan()
	if !swapped {
		t.Fatal("expected mid-scan repository swap hook to trigger")
	}
	if classifiedRepos[filepath.Join(e2eRepo, "artifacts")] {
		t.Fatalf("Git classification consulted replacement nested repo at artifacts/.git: %v", classifiedRepos)
	}
	for _, bv := range arr(e2eInv["bundles"]) {
		b := obj(bv)
		if text(b["project"]) != fsDecode(e2eRepo) {
			t.Fatalf("bundle attributed to replacement nested repo instead of original held repo: %s", encoded(t, b))
		}
		for _, mv := range arr(b["members"]) {
			mp := text(obj(mv)["path"])
			if strings.Contains(mp, "injected-replacement.png") {
				t.Fatalf("full scan ordinary folder walk escaped held repo anchor into replacement dir: %s", mp)
			}
		}
	}
	foundIgnoredOrig := false
	for _, bv := range arr(e2eInv["bundles"]) {
		for _, mv := range arr(obj(bv)["members"]) {
			if strings.HasSuffix(text(obj(mv)["path"]), "/artifacts/ignored-orig.png") {
				foundIgnoredOrig = true
			}
		}
	}
	if !foundIgnoredOrig {
		t.Fatalf("full scan ordinary folder walk lost original repo file after swap: %s", encoded(t, e2eInv["bundles"]))
	}
	f.o.git = nil

	// Fake empty .git directory must be refused.
	fakeEmpty := filepath.Join(f.root, "fake-empty")
	if err := os.MkdirAll(filepath.Join(fakeEmpty, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := verifyGitMarkerPath(fakeEmpty, uid); err == nil {
		t.Fatal("accepted fake empty .git directory")
	}

	// Linked worktree .git regular file must point to a verified gitdir with valid HEAD and objects/commondir.
	commonGit := filepath.Join(f.root, "common", ".git")
	wtGitDir := filepath.Join(commonGit, "worktrees", "wt")
	if err := os.MkdirAll(filepath.Join(commonGit, "objects"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(wtGitDir, 0700); err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(wtGitDir, "HEAD"), "ref: refs/heads/wt-branch\n")
	f.write(filepath.Join(wtGitDir, "commondir"), "../..\n")
	worktree := filepath.Join(f.root, "worktree")
	f.write(filepath.Join(worktree, ".git"), "gitdir: "+wtGitDir+"\n")
	if err := verifyGitMarkerPath(worktree, uid); err != nil {
		t.Fatalf("valid gitdir pointer rejected: %v", err)
	}
	// Dangling .git pointer must be refused.
	danglingPtr := filepath.Join(f.root, "dangling-ptr")
	f.write(filepath.Join(danglingPtr, ".git"), "gitdir: "+filepath.Join(f.root, "nonexistent-gitdir")+"\n")
	if err := verifyGitMarkerPath(danglingPtr, uid); err == nil {
		t.Fatal("accepted dangling .git pointer file")
	}
	// Symlinked gitdir target must be refused.
	linkGitDir := filepath.Join(f.root, "link-gitdir")
	if err := os.Symlink(wtGitDir, linkGitDir); err != nil {
		t.Fatal(err)
	}
	symlinkPtr := filepath.Join(f.root, "symlink-ptr")
	f.write(filepath.Join(symlinkPtr, ".git"), "gitdir: "+linkGitDir+"\n")
	if err := verifyGitMarkerPath(symlinkPtr, uid); err == nil {
		t.Fatal("accepted .git pointer targeting symlinked gitdir")
	}
	// Symlinked refs/heads/main inside .git directory must be refused.
	symRefRepo := filepath.Join(f.root, "symref-repo")
	makeGitRepo(t, symRefRepo)
	refTarget := filepath.Join(f.root, "outside-ref")
	f.write(refTarget, "0123456789abcdef0123456789abcdef01234567\n")
	if err := os.Symlink(refTarget, filepath.Join(symRefRepo, ".git", "refs", "heads", "main")); err != nil {
		t.Fatal(err)
	}
	if err := verifyGitMarkerPath(symRefRepo, uid); err == nil {
		t.Fatal("accepted repository with symlinked refs/heads/main")
	}
	// Symlinked packed-refs must be refused.
	symPackedRepo := filepath.Join(f.root, "sympacked-repo")
	makeGitRepo(t, symPackedRepo)
	if err := os.Symlink(refTarget, filepath.Join(symPackedRepo, ".git", "packed-refs")); err != nil {
		t.Fatal(err)
	}
	if err := verifyGitMarkerPath(symPackedRepo, uid); err == nil {
		t.Fatal("accepted repository with symlinked packed-refs")
	}
	badPtr := filepath.Join(f.root, "bad-ptr")
	f.write(filepath.Join(badPtr, ".git"), "not-a-gitdir-pointer\n")
	if err := verifyGitMarkerPath(badPtr, uid); err == nil {
		t.Fatal("accepted invalid .git pointer file")
	}
}

func TestMixedUntrackedAndIgnoredInArtifactsFolderNoDuplicateID(t *testing.T) {
	f := newFixture(t)
	repo := filepath.Join(f.root, "mixed-repo")
	makeGitRepo(t, repo)
	f.write(filepath.Join(repo, ".gitignore"), "artifacts/ignored.png\n")
	f.write(filepath.Join(repo, "artifacts", "untracked.png"), "u1")
	f.write(filepath.Join(repo, "artifacts", "ignored.png"), "i1")
	f.configure([]any{object{"path": f.root, "mode": "discover", "max_depth": num(7)}}, object{"max_files": num(1000), "max_seconds": num(30)})
	if !anchoredGitSupported() {
		f.o.git = func(ctx context.Context, r string, args []string, input []byte) (gitResult, error) {
			switch args[0] {
			case "ls-files":
				if len(args) > 1 && args[1] == "--others" {
					return gitResult{output: []byte("artifacts/untracked.png\x00"), code: 0}, nil
				}
				return gitResult{output: nil, code: 0}, nil
			case "rev-parse":
				if len(args) > 1 && args[1] == "--show-toplevel" {
					return gitResult{output: []byte(r + "\n"), code: 0}, nil
				}
				return gitResult{output: []byte(r + "/.git\n"), code: 0}, nil
			case "check-ignore":
				return gitResult{output: []byte("artifacts/ignored.png\x00"), code: 0}, nil
			}
			return gitResult{}, nil
		}
	}

	code, _, errOut := f.run("scan")
	if code != 0 {
		t.Fatalf("full scan failed with mixed untracked/ignored artifacts: %d %s", code, errOut)
	}
	inv, err := readInventory(context.Background(), filepath.Join(f.state, "inventory.json"))
	if err != nil {
		t.Fatalf("readInventory failed: %v", err)
	}
	var match object
	for _, bv := range arr(inv["bundles"]) {
		b := obj(bv)
		if text(b["path"]) == fsDecode(filepath.Join(repo, "artifacts")) {
			if match != nil {
				t.Fatalf("duplicate bundle for artifacts folder: %s", encoded(t, inv["bundles"]))
			}
			match = b
		}
	}
	if match == nil {
		t.Fatalf("missing artifacts bundle: %s", encoded(t, inv["bundles"]))
	}
	if intValue(match["files"]) != 2 {
		t.Fatalf("expected 2 merged files, got %s", encoded(t, match))
	}
	gitCounts := obj(match["git"])
	if intValue(gitCounts["untracked"]) != 1 || intValue(gitCounts["ignored"]) != 1 {
		t.Fatalf("expected 1 untracked and 1 ignored, got %s", encoded(t, gitCounts))
	}
	if text(obj(match["signals"])["git_summary"]) != "mixed-untracked-ignored" {
		t.Fatalf("unexpected git_summary: %s", encoded(t, match["signals"]))
	}
}

func TestRefusedNestedRepoStopsTraversalBoundary(t *testing.T) {
	f := newFixture(t)
	cur := f.root
	var secondRepo string
	for i := 0; i <= maxOpenRepoWalkers; i++ {
		cur = filepath.Join(cur, fmt.Sprintf("r%02d", i))
		makeGitRepo(t, cur)
		if i == 1 {
			secondRepo = cur
		}
	}
	// Place an artifact inside the 17th nested repo (exceeding maxOpenRepoWalkers=16).
	f.write(filepath.Join(cur, "_temp", "deep.png"), "deep-file")
	f.o.git = func(ctx context.Context, r string, args []string, input []byte) (gitResult, error) {
		switch args[0] {
		case "rev-parse":
			if len(args) > 1 && args[1] == "--show-toplevel" {
				return gitResult{output: []byte(r + "\n"), code: 0}, nil
			}
			return gitResult{output: []byte(r + "/.git\n"), code: 0}, nil
		case "ls-files":
			return gitResult{output: nil, code: 0}, nil
		case "check-ignore":
			return gitResult{output: nil, code: 1}, nil
		}
		return gitResult{}, nil
	}
	// Include a second overlapping discover root starting at r01 (only 16 repos
	// deep, so r16 would fit under the cap if refusedRepos did not persist).
	f.configure([]any{
		object{"path": f.root, "mode": "discover", "max_depth": num(40)},
		object{"path": secondRepo, "mode": "discover", "max_depth": num(40)},
	}, object{"max_files": num(1000), "max_seconds": num(30)})
	inv := f.scan()
	if flag(obj(inv["scan"])["complete"]) {
		t.Fatalf("expected incomplete scan when nested anchor cap exceeded: %s", encoded(t, inv["scan"]))
	}
	foundCapErr := false
	wantGitPath := fsDecode(filepath.Join(cur, ".git"))
	for _, rv := range arr(obj(inv["scan"])["roots"]) {
		for _, ev := range arr(obj(rv)["errors"]) {
			msg := text(ev)
			if strings.Contains(msg, wantGitPath) && strings.Contains(msg, "Maximum nested repository anchor depth") {
				foundCapErr = true
			}
		}
	}
	if !foundCapErr {
		t.Fatalf("missing cap error for 17th nested .git (%s): %s", wantGitPath, encoded(t, inv["scan"]))
	}
	for _, bv := range arr(inv["bundles"]) {
		for _, mv := range arr(obj(bv)["members"]) {
			if strings.Contains(text(obj(mv)["path"]), "deep.png") {
				t.Fatalf("traversal crossed refused nested repo boundary (including on overlapping root): %s", encoded(t, bv))
			}
		}
	}
}

func TestGitMetadataValidationRejectsDanglingAndSymlinkedParentTraversal(t *testing.T) {
	f := newFixture(t)
	uid := uint32(os.Getuid())
	f.configure([]any{object{"path": f.root, "mode": "discover", "max_depth": num(6)}}, nil)

	// Set up a valid linked worktree common git dir and worktree metadata dir.
	commonGit := filepath.Join(f.root, "main", ".git")
	wtGitDir := filepath.Join(commonGit, "worktrees", "wt")
	if err := os.MkdirAll(filepath.Join(commonGit, "objects"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(wtGitDir, 0700); err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(wtGitDir, "HEAD"), "ref: refs/heads/wt-branch\n")
	f.write(filepath.Join(wtGitDir, "commondir"), "../..\n")

	// Legitimate relative gitdir pointer with ../.. commondir must succeed in
	// both verifyGitMarkerPath and ValidateProjectPath.
	validWT := filepath.Join(f.root, "wt-valid")
	f.write(filepath.Join(validWT, ".git"), "gitdir: ../main/.git/worktrees/wt\n")
	if err := verifyGitMarkerPath(validWT, uid); err != nil {
		t.Fatalf("valid relative gitdir pointer rejected: %v", err)
	}
	if got, err := ValidateProjectPath(t.Context(), f.config, validWT, f.o); err != nil || got != validWT {
		t.Fatalf("ValidateProjectPath rejected valid relative gitdir worktree: got=%q err=%v", got, err)
	}

	// 1. gitdir: ./dangling/../real-gitdir must be refused in both paths.
	danglingWT := filepath.Join(f.root, "wt-dangling")
	if err := os.MkdirAll(filepath.Join(danglingWT, "real-gitdir", "objects"), 0700); err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(danglingWT, "real-gitdir", "HEAD"), "ref: refs/heads/main\n")
	f.write(filepath.Join(danglingWT, ".git"), "gitdir: ./dangling/../real-gitdir\n")
	if err := verifyGitMarkerPath(danglingWT, uid); err == nil {
		t.Fatal("verifyGitMarkerPath accepted gitdir with ./dangling/../real-gitdir")
	}
	if _, err := ValidateProjectPath(t.Context(), f.config, danglingWT, f.o); err == nil {
		t.Fatal("ValidateProjectPath accepted gitdir with ./dangling/../real-gitdir")
	}

	// 2. gitdir: ./symlink-dir/../real-gitdir must be refused in both paths.
	symWT := filepath.Join(f.root, "wt-symlink")
	if err := os.MkdirAll(filepath.Join(symWT, "real-gitdir", "objects"), 0700); err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(symWT, "real-gitdir", "HEAD"), "ref: refs/heads/main\n")
	elsewhere := filepath.Join(f.root, "elsewhere")
	if err := os.MkdirAll(elsewhere, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(symWT, "symlink-dir")); err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(symWT, ".git"), "gitdir: ./symlink-dir/../real-gitdir\n")
	if err := verifyGitMarkerPath(symWT, uid); err == nil {
		t.Fatal("verifyGitMarkerPath accepted gitdir with ./symlink-dir/../real-gitdir")
	}
	if _, err := ValidateProjectPath(t.Context(), f.config, symWT, f.o); err == nil {
		t.Fatal("ValidateProjectPath accepted gitdir with ./symlink-dir/../real-gitdir")
	}

	// 3. commondir containing dangling/../.. must be refused in both paths.
	badCommonGitDir := filepath.Join(commonGit, "worktrees", "wt-bad-common")
	if err := os.MkdirAll(badCommonGitDir, 0700); err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(badCommonGitDir, "HEAD"), "ref: refs/heads/wt-branch\n")
	f.write(filepath.Join(badCommonGitDir, "commondir"), "dangling/../..\n")
	badCommonWT := filepath.Join(f.root, "wt-bad-common")
	f.write(filepath.Join(badCommonWT, ".git"), "gitdir: ../main/.git/worktrees/wt-bad-common\n")
	if err := verifyGitMarkerPath(badCommonWT, uid); err == nil {
		t.Fatal("verifyGitMarkerPath accepted commondir with dangling/../..")
	}
	if _, err := ValidateProjectPath(t.Context(), f.config, badCommonWT, f.o); err == nil {
		t.Fatal("ValidateProjectPath accepted commondir with dangling/../..")
	}

	// 4. commondir containing symlink-dir/../.. must be refused in both paths.
	symCommonGitDir := filepath.Join(commonGit, "worktrees", "wt-sym-common")
	if err := os.MkdirAll(symCommonGitDir, 0700); err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(symCommonGitDir, "HEAD"), "ref: refs/heads/wt-branch\n")
	if err := os.Symlink(elsewhere, filepath.Join(symCommonGitDir, "symlink-dir")); err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(symCommonGitDir, "commondir"), "symlink-dir/../..\n")
	symCommonWT := filepath.Join(f.root, "wt-sym-common")
	f.write(filepath.Join(symCommonWT, ".git"), "gitdir: ../main/.git/worktrees/wt-sym-common\n")
	if err := verifyGitMarkerPath(symCommonWT, uid); err == nil {
		t.Fatal("verifyGitMarkerPath accepted commondir with symlink-dir/../..")
	}
	if _, err := ValidateProjectPath(t.Context(), f.config, symCommonWT, f.o); err == nil {
		t.Fatal("ValidateProjectPath accepted commondir with symlink-dir/../..")
	}

	// 5. Extra leading or trailing whitespace in .git pointer and
	//    leading/trailing whitespace in commondir must be refused rather than
	//    silently trimmed.
	for name, content := range map[string]string{
		"trailing-space": "gitdir: ../main/.git/worktrees/wt \n",
		"double-space":   "gitdir:  ../main/.git/worktrees/wt\n",
		"tab-prefix":     "gitdir:\t../main/.git/worktrees/wt\n",
		"no-space":       "gitdir:../main/.git/worktrees/wt\n",
	} {
		wsGitWT := filepath.Join(f.root, "wt-ws-gitdir-"+name)
		f.write(filepath.Join(wsGitWT, ".git"), content)
		if err := verifyGitMarkerPath(wsGitWT, uid); err == nil {
			t.Fatalf("verifyGitMarkerPath accepted gitdir with %s", name)
		}
		if _, err := ValidateProjectPath(t.Context(), f.config, wsGitWT, f.o); err == nil {
			t.Fatalf("ValidateProjectPath accepted gitdir with %s", name)
		}
	}

	for name, content := range map[string]string{
		"leading-space":  " ../..\n",
		"trailing-space": "../.. \n",
	} {
		wsCommonGitDir := filepath.Join(commonGit, "worktrees", "wt-ws-"+name)
		if err := os.MkdirAll(wsCommonGitDir, 0700); err != nil {
			t.Fatal(err)
		}
		f.write(filepath.Join(wsCommonGitDir, "HEAD"), "ref: refs/heads/wt-branch\n")
		f.write(filepath.Join(wsCommonGitDir, "commondir"), content)
		wsCommonWT := filepath.Join(f.root, "wt-ws-common-"+name)
		f.write(filepath.Join(wsCommonWT, ".git"), "gitdir: ../main/.git/worktrees/wt-ws-"+name+"\n")
		if err := verifyGitMarkerPath(wsCommonWT, uid); err == nil {
			t.Fatalf("verifyGitMarkerPath accepted commondir with %s", name)
		}
		if _, err := ValidateProjectPath(t.Context(), f.config, wsCommonWT, f.o); err == nil {
			t.Fatalf("ValidateProjectPath accepted commondir with %s", name)
		}
	}
}
