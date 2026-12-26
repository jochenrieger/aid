package artifactscan

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// bulkFiles creates n small files spread over directories of 250 below dir.
func bulkFiles(t *testing.T, dir, name string, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		sub := filepath.Join(dir, fmt.Sprintf("part-%03d", i/250))
		if i%250 == 0 {
			if e := os.MkdirAll(sub, 0700); e != nil {
				t.Fatal(e)
			}
		}
		if e := os.WriteFile(filepath.Join(sub, fmt.Sprintf(name, i)), []byte("x"), 0600); e != nil {
			t.Fatal(e)
		}
	}
}

// largeWorkspace builds ten synthetic roots: one heavy repository tree, one
// protected store, one root of large output folders and seven project roots.
func largeWorkspace(t *testing.T, f *fixture) {
	t.Helper()
	isolateGitTestEnv(t, f.home)
	workspace := filepath.Join(f.base, "synthetic-workspace-directory")
	roots := []any{}
	repo := func(dir string, tracked, output int) {
		initTestRepo(t, dir)
		bulkFiles(t, filepath.Join(dir, "packages/application/source/components"), "component-%05d.go", tracked)
		runGitTest(t, dir, "add", "packages")
		runGitTest(t, dir, "commit", "-m", "source")
		bulkFiles(t, filepath.Join(dir, "packages/application/screenshots"), "screenshot-of-the-page-%05d.png", output)
	}
	for r := 0; r < 10; r++ {
		root := filepath.Join(workspace, fmt.Sprintf("root-%02d", r))
		mode := "discover"
		switch r {
		case 0:
			repo(filepath.Join(root, "monorepo"), 20000, 1000)
			for n := 0; n < 30; n++ {
				repo(filepath.Join(root, "monorepo/nested", fmt.Sprintf("module-%02d", n)), 250, 50)
			}
		case 1:
			mode = "protected"
			bulkFiles(t, filepath.Join(root, "sessions/2026"), "session-0a1b2c3d-4e5f-6789-%05d.jsonl", 12000)
		case 2:
			mode = "bundles"
			bulkFiles(t, filepath.Join(root, "playwright-report"), "trace-chromium-desktop-%05d.png", 5000)
			bulkFiles(t, filepath.Join(root, "generated"), "render-variant-large-%05d.webp", 15000)
		default:
			for n := 0; n < 4; n++ {
				repo(filepath.Join(root, fmt.Sprintf("project-%02d", n)), 500, 500)
			}
		}
		roots = append(roots, object{"path": root, "mode": mode})
	}
	f.configure(roots, nil)
}

// TestLargeWorkspaceScanProfile prints where a large scan spends its time and
// bytes. It takes about a minute, so it runs only on request.
func TestLargeWorkspaceScanProfile(t *testing.T) {
	if os.Getenv("AID_TEST_ARTIFACT_SCALE") == "" {
		t.Skip("set AID_TEST_ARTIFACT_SCALE=1 to profile a synthetic large workspace")
	}
	f := newFixture(t)
	largeWorkspace(t, f)
	ctx := context.Background()
	c, e := loadConfig(ctx, f.config, f.home)
	if e != nil {
		t.Fatal(e)
	}
	f.o.fs, f.o.now = systemFS{}, time.Now
	var gitTime time.Duration
	gitCalls := map[string]int{}
	f.o.git = func(ctx context.Context, repo string, args []string, input []byte) (gitResult, error) {
		start := time.Now()
		r, e := systemGit(ctx, repo, args, input)
		gitTime += time.Since(start)
		gitCalls[strings.Join(args[:2], " ")]++
		return r, e
	}
	timed := func(name string, run func()) time.Duration {
		gitTime = 0
		start := time.Now()
		run()
		total := time.Since(start)
		t.Logf("%-28s %8v (git %v)", name, total.Round(time.Millisecond), gitTime.Round(time.Millisecond))
		return total
	}
	walk := newScanner(ctx, c, f.o)
	for _, r := range c.roots {
		timed("walk "+filepath.Base(r.path), func() {
			if e := walk.root(r); e != nil {
				t.Fatal(e)
			}
		})
	}
	walk.git.Close()
	clear(gitCalls)
	var inv object
	timed("whole scan", func() { inv, e = newScanner(ctx, c, f.o).run(f.state) })
	if e != nil {
		t.Fatal(e)
	}
	t.Log("git calls", gitCalls, "scan", encoded(t, obj(inv["scan"])["warnings"]), encoded(t, inv["totals"]))
	var pretty, compact, report []byte
	timed("encode compact", func() { compact, _ = encodeJSON(ctx, inv, false) })
	timed("report.html", func() { report, _ = renderReport(ctx, inv, reportTemplate) })
	pretty, _ = encodeJSON(ctx, inv, true)
	size := func(v any) int { b, _ := encodeJSON(ctx, v, false); return len(b) }
	kinds, paths := map[string]int{}, 0
	for _, v := range arr(inv["bundles"]) {
		b := obj(v)
		kinds[text(b["kind"])] += size(b["members"])
		for _, m := range arr(b["members"]) {
			paths += size(obj(m)["path"])
		}
	}
	t.Logf("bytes: indented %d, compact %d, report %d, compact members by kind %v, absolute member paths %d", len(pretty), len(compact), len(report), kinds, paths)
	f.o.git = nil
	timed("CLI scan", func() {
		if code, _, out := f.run("scan"); code != 0 {
			t.Fatal(out)
		}
	})
	saved, _ := os.ReadFile(filepath.Join(f.state, "inventory.json"))
	t.Logf("saved inventory.json %d bytes", len(saved))
	if len(saved) == 0 || len(saved) > jsonFileLimit/4 || !flag(obj(inv["scan"])["complete"]) {
		t.Fatalf("incomplete or oversized: %s", encoded(t, inv["scan"]))
	}
}

// tenRoots creates ten output folders and returns them as scan roots.
func tenRoots(t *testing.T, f *fixture, files func(root int) int) []any {
	t.Helper()
	roots := []any{}
	for r := range 10 {
		root := filepath.Join(f.base, "workspace", fmt.Sprintf("root-%02d", r))
		bulkFiles(t, filepath.Join(root, "output"), "shot-%05d.png", files(r))
		roots = append(roots, object{"path": root, "mode": "bundles"})
	}
	return roots
}

func TestScanBudgetIsSharedFairlyAcrossRoots(t *testing.T) {
	budgets := map[string]object{
		"files": {"max_files": num(400), "max_seconds": num(60)},
		"time":  {"max_files": num(100000), "max_seconds": num(1)},
	}
	for name, limits := range budgets {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			clock := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
			f.o.now = func() time.Time { clock = clock.Add(time.Millisecond); return clock }
			counts := func(v object) []int {
				out := []int{}
				for _, r := range arr(obj(v["scan"])["roots"]) {
					out = append(out, intValue(obj(r)["files"]))
				}
				return out
			}
			// The first root would use the whole budget alone. The small ones must
			// still finish, and their unused share must go to the large one.
			f.configure(tenRoots(t, f, func(r int) int {
				if r == 0 {
					return 1500
				}
				return 10
			}), limits)
			v := f.scan()
			got := counts(v)
			for r, n := range got {
				status := text(obj(arr(obj(v["scan"])["roots"])[r])["status"])
				if r == 0 && (status != "incomplete" || n < 200) || r > 0 && (status != "complete" || n != 10) {
					t.Fatalf("root %d: %s after %d files %v", r, status, n, got)
				}
			}
			warnings := encoded(t, obj(v["scan"])["warnings"])
			for _, want := range []string{name[:4], "root-00", "largest bundle so far", "root-00/output", "exclusion", "one project at a time"} {
				if !strings.Contains(warnings, want) {
					t.Fatalf("warning lacks %q: %s", want, warnings)
				}
			}
			if strings.Contains(warnings, "root-01") {
				t.Fatalf("warning names a finished root: %s", warnings)
			}
			// When every root is too large, each still gets its part.
			g := newFixture(t)
			g.o.now = f.o.now
			g.configure(tenRoots(t, g, func(int) int { return 260 }), limits)
			got = counts(g.scan())
			if least, most := slices.Min(got), slices.Max(got); least == 0 || most > 2*least {
				t.Fatalf("unfair coverage: %v", got)
			}
		})
	}
}

func rootOf(v object, i int) object { return obj(arr(obj(v["scan"])["roots"])[i]) }

func TestFlatDirectoryLeavesFileBudgetToOtherRoots(t *testing.T) {
	f := newFixture(t)
	roots := []any{}
	for r := range 10 {
		root := filepath.Join(f.base, "workspace", fmt.Sprintf("root-%02d", r))
		files := 10
		if r == 0 {
			files = 401
		}
		for i := range files {
			f.write(filepath.Join(root, "output", fmt.Sprintf("shot-%05d.png", i)), "x")
		}
		roots = append(roots, object{"path": root, "mode": "bundles"})
	}
	f.configure(roots, object{"max_files": num(400)})
	v := f.scan()
	for r := range 10 {
		want, status := 10, "complete"
		if r == 0 {
			want, status = 310, "incomplete"
		}
		if got := rootOf(v, r); intValue(got["files"]) != want || got["status"] != status {
			t.Fatalf("root %d: %s", r, encoded(t, got))
		}
	}
}

// Git reports the files of a repository before the walk reads their folder.
// They must use the budget once.
func TestFilesReportedByGitUseTheBudgetOnce(t *testing.T) {
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	if !anchoredGitSupported() {
		f.o.git = systemGit
	}
	repo := filepath.Join(f.base, "code/app")
	initTestRepo(t, repo)
	for i := range 300 {
		f.write(filepath.Join(repo, "artifacts", fmt.Sprintf("shot-%05d.png", i)), "x")
	}
	f.configure([]any{object{"path": filepath.Dir(repo), "mode": "discover"}}, object{"max_files": num(500)})
	if v := f.scan(); !flag(obj(v["scan"])["complete"]) || intValue(rootOf(v, 0)["files"]) != 300 {
		t.Fatal(encoded(t, v["scan"]))
	}
}

func TestSlowGitLeavesTimeToOtherRoots(t *testing.T) {
	for _, tc := range []struct {
		name     string
		slowRoot int
	}{
		{name: "first", slowRoot: 0},
		{name: "last", slowRoot: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			isolateGitTestEnv(t, f.home)
			roots := []any{}
			for r := range 5 {
				repo := filepath.Join(f.base, "code", fmt.Sprintf("root-%d", r), "app")
				initTestRepo(t, repo)
				f.write(filepath.Join(repo, "artifacts/run/shot.png"), "x")
				roots = append(roots, object{"path": filepath.Dir(repo), "mode": "discover"})
			}
			slowName := fmt.Sprintf("root-%d", tc.slowRoot)
			f.o.git = func(ctx context.Context, repo string, args []string, input []byte) (gitResult, error) {
				if filepath.Base(filepath.Dir(repo)) == slowName && args[0] == "ls-files" {
					<-ctx.Done()
					return gitResult{}, ctx.Err()
				}
				return systemGit(ctx, repo, args, input)
			}
			f.configure(roots, object{"max_seconds": num(4)})
			v := f.scan()
			for _, b := range arr(v["bundles"]) {
				slow := strings.Contains(text(obj(b)["path"]), "/"+slowName+"/")
				if got := obj(obj(b)["git"]); slow == zero(got["unknown"]) || slow == !zero(got["untracked"]) || flag(obj(b)["complete"]) == slow {
					t.Fatalf("%s: %s", obj(b)["path"], encoded(t, b))
				}
			}
			for r := range 5 {
				if got := rootOf(v, r); intValue(got["files"]) != 1 || (got["status"] == "complete") != (r != tc.slowRoot) {
					t.Fatalf("root %d: %s", r, encoded(t, got))
				}
			}
		})
	}
}

func openDescriptors(t *testing.T) int {
	t.Helper()
	d, e := os.ReadDir("/dev/fd")
	if e != nil {
		t.Skip(e)
	}
	return len(d)
}

func TestWaitingRootsHoldNoDescriptors(t *testing.T) {
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	if !anchoredGitSupported() {
		f.o.git = systemGit
	}
	roots := []any{}
	for r := range 12 {
		root := filepath.Join(f.base, "code", fmt.Sprintf("root-%02d", r))
		for _, name := range []string{"a", "a/b", "a/b/c"} {
			initTestRepo(t, filepath.Join(root, name))
		}
		for i := range 20 {
			f.write(filepath.Join(root, "a/b/c/artifacts/1/2/3", fmt.Sprintf("shot-%02d.png", i)), "x")
		}
		roots = append(roots, object{"path": root, "mode": "discover"})
	}
	before, most, calls := openDescriptors(t), 0, 0
	f.o.now = func() time.Time {
		if calls++; calls%10 == 0 {
			most = max(most, openDescriptors(t))
		}
		return time.Now()
	}
	f.configure(roots, object{"max_files": num(600)}) // five files per turn
	if v := f.scan(); !flag(obj(v["scan"])["complete"]) || intValue(obj(v["totals"])["files"]) != 240 {
		t.Fatal(encoded(t, v["scan"]))
	}
	t.Logf("%d descriptors at most", most-before)
	// The cached repositories and one running root, however many roots wait.
	if limit := 2*maxOpenRepoWalkers + 30; most-before > limit {
		t.Fatalf("%d descriptors open at once, limit %d", most-before, limit)
	}
	if after := openDescriptors(t); after > before {
		t.Fatalf("%d descriptors left open", after-before)
	}
	before = openDescriptors(t)
	file := filepath.Join(f.base, "code/root-00/a/b/c/artifacts/1")
	if code, _, out := f.run("register", file, "--lifespan", "ephemeral", "--purpose", "Test"); code != 0 {
		t.Fatal(out)
	}
	if after := openDescriptors(t); after > before {
		t.Fatalf("register left %d descriptors open", after-before)
	}
}

func TestRepositoryReplacedBetweenTurnsIsRefused(t *testing.T) {
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	if !anchoredGitSupported() {
		f.o.git = systemGit
	}
	repo := filepath.Join(f.base, "code/one/app")
	initTestRepo(t, repo)
	other := filepath.Join(f.base, "code/two")
	for i := range 30 {
		f.write(filepath.Join(repo, "artifacts/run", fmt.Sprintf("shot-%02d.png", i)), "x")
		f.write(filepath.Join(other, "run", fmt.Sprintf("shot-%02d.png", i)), "x")
	}
	f.o.fs = replaceOnVisit{systemFS{}, other, sync.OnceFunc(func() {
		if e := os.Rename(repo, repo+"-old"); e != nil {
			t.Error(e)
		}
		initTestRepo(t, repo)
	})}
	f.configure([]any{object{"path": filepath.Dir(repo), "mode": "discover"}, object{"path": other, "mode": "bundles"}}, object{"max_files": num(200)})
	v := f.scan()
	if got := rootOf(v, 0); got["status"] != "incomplete" || !strings.Contains(encoded(t, got["errors"]), "identity changed") {
		t.Fatalf("replaced repository accepted: %s", encoded(t, got))
	}
	if got := rootOf(v, 1); got["status"] != "complete" || intValue(got["files"]) != 30 {
		t.Fatalf("other root affected: %s", encoded(t, got))
	}
}

type replaceOnVisit struct {
	candidateFS
	path    string
	replace func()
}

func (r replaceOnVisit) OpenDir(ctx context.Context, p string) (directory, error) {
	if p == r.path {
		r.replace()
	}
	return r.candidateFS.OpenDir(ctx, p)
}

// Roots that overlap or hold repositories must give the same result however
// their turns interleave.
func TestScanTurnsDoNotChangeTheResult(t *testing.T) {
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	if !anchoredGitSupported() {
		f.o.git = systemGit
	}
	outer := filepath.Join(f.base, "workspace")
	roots := []any{object{"path": outer, "mode": "discover"}, object{"path": filepath.Join(outer, "alpha/artifacts"), "mode": "bundles"}, object{"path": filepath.Join(outer, "beta"), "mode": "discover"}}
	for _, name := range []string{"alpha", "alpha/nested/inner", "beta", "beta/nested/inner"} {
		dir := filepath.Join(outer, name)
		initTestRepo(t, dir)
		bulkFiles(t, filepath.Join(dir, "artifacts/run"), "shot-%05d.png", 40)
		bulkFiles(t, filepath.Join(dir, "docs/screenshots"), "page-%05d.png", 30)
		f.write(filepath.Join(dir, "notes/screenshot-1.png"), "x")
	}
	result := func(files int) string {
		f.configure(roots, object{"max_files": num(files)})
		v := f.scan()
		if !flag(obj(v["scan"])["complete"]) {
			t.Fatal(encoded(t, v["scan"]))
		}
		for _, b := range arr(v["bundles"]) {
			delete(obj(b), "signals")
		}
		return encoded(t, object{"bundles": v["bundles"], "totals": v["totals"], "roots": obj(v["scan"])["roots"]})
	}
	if long, short := result(1000000), result(600); long != short {
		t.Fatalf("turns changed the result:\n%s\n%s", long, short)
	}
}

func TestLongMemberListsAreShortenedWithExactTotals(t *testing.T) {
	f := newFixture(t)
	isolateGitTestEnv(t, f.home)
	logs, project := filepath.Join(f.base, "logs"), filepath.Join(f.base, "code/app")
	initTestRepo(t, project)
	f.write(filepath.Join(project, "artifacts/shot.png"), "x")
	bulkFiles(t, filepath.Join(f.root, "huge"), "shot-%05d.png", maxBundleMembers+1)
	bulkFiles(t, filepath.Join(f.root, "small"), "shot-%05d.png", 300)
	bulkFiles(t, logs, "session-%05d.jsonl", 400)
	f.configure([]any{object{"path": f.root, "mode": "bundles"}, object{"path": logs, "mode": "protected"}, object{"path": filepath.Dir(project), "mode": "discover"}}, nil)
	ctx := context.Background()
	c, e := loadConfig(ctx, f.config, f.home)
	if e != nil {
		t.Fatal(e)
	}
	f.o.fs, f.o.now = systemFS{}, time.Now
	full, e := newScanner(ctx, c, f.o).run(f.state)
	if e != nil {
		t.Fatal(e)
	}
	v := f.scan()
	if encoded(t, v["totals"]) != encoded(t, full["totals"]) {
		t.Fatalf("totals changed: %s", encoded(t, v["totals"]))
	}
	huge := ""
	for i, b := range arr(v["bundles"]) {
		got, want := obj(b), obj(arr(full["bundles"])[i])
		for _, k := range []string{"id", "path", "files", "bytes", "types", "git", "newest_mtime", "metadata_digest"} {
			if encoded(t, got[k]) != encoded(t, want[k]) {
				t.Fatalf("%s of %s changed: %v", k, got["path"], got[k])
			}
		}
		stored, short := len(arr(got["members"])), flag(got["protected"]) || intValue(got["files"]) > maxBundleMembers
		if flag(got["members_truncated"]) != short || (short && stored != sampleMembers) || (!short && stored != intValue(got["files"])) {
			t.Fatalf("%s stores %d of %v files", got["path"], stored, got["files"])
		}
		if intValue(got["files"]) > maxBundleMembers {
			huge = text(got["id"])
		}
	}
	if huge == "" {
		t.Fatal("no oversized bundle")
	}
	if _, out, _ := f.run("list", "--scope", "all"); strings.Count(out, "too large to move to Trash") != 1 {
		t.Fatalf("list does not mark the oversized bundle:\n%s", out)
	}

	// Decisions and totals survive later writes that only see the short lists.
	if code, _, out := f.run("decide", huge, "--choice", "keep", "--reason", "Still needed"); code != 0 {
		t.Fatal(out)
	}
	if code, _, out := f.run("scan", "--project", project); code != 0 {
		t.Fatal(out)
	}
	for _, again := range []func() object{
		func() object { v, _ := readInventory(ctx, filepath.Join(f.state, "inventory.json")); return v },
		f.scan,
	} {
		v = again()
		if encoded(t, v["totals"]) != encoded(t, full["totals"]) {
			t.Fatalf("totals changed: %s", encoded(t, v["totals"]))
		}
		for i, r := range arr(obj(v["scan"])["roots"]) {
			if want := obj(arr(obj(full["scan"])["roots"])[i]); obj(r)["files"] != want["files"] {
				t.Fatalf("root count changed: %s", encoded(t, r))
			}
		}
		for _, b := range arr(v["bundles"]) {
			if text(obj(b)["id"]) == huge && text(obj(b)["lifecycle_state"]) != "kept" {
				t.Fatalf("decision lost: %v", obj(b)["lifecycle_state"])
			}
		}
	}

	// A false claim about the list is refused when reading.
	for _, claim := range []any{false, "yes"} {
		bad := clone(v)
		b := clone(obj(arr(v["bundles"])[0]))
		b["members_truncated"], b["files"] = claim, num(len(arr(b["members"]))+1)
		bad["bundles"] = []any{b}
		if _, e := validateInventory(ctx, bad); e == nil {
			t.Fatalf("members_truncated %v accepted", claim)
		}
	}
}

func TestShortenedBundleKeepsPhysicalAndNestedRootCounts(t *testing.T) {
	f := newFixture(t)
	store := filepath.Join(f.base, "store")
	bulkFiles(t, filepath.Join(store, "sessions"), "session-%05d.jsonl", 100)
	nested, flat := filepath.Join(store, "sessions/part-000"), filepath.Join(store, "flat")
	f.write(filepath.Join(flat, "deeper/two.jsonl"), "xx")
	for i := range 10 {
		if e := os.Link(filepath.Join(nested, fmt.Sprintf("session-%05d.jsonl", i)), filepath.Join(flat, fmt.Sprintf("link-%d.jsonl", i))); e != nil {
			t.Fatal(e)
		}
	}
	f.file("other/shot.png")
	f.configure([]any{
		object{"path": store, "mode": "protected"},
		object{"path": filepath.Join(store, "sessions"), "mode": "protected"},
		object{"path": flat, "mode": "shallow"},
		object{"path": f.root, "mode": "bundles"},
	}, nil)
	check := func(step string, v object, other int) {
		t.Helper()
		totals := obj(v["totals"])
		if intValue(totals["files"]) != 101+other || intValue(totals["bytes"]) != 102+other*len("synthetic artifact") {
			t.Fatalf("%s: totals %s", step, encoded(t, totals))
		}
		for i, want := range []int{111, 100, 10, other} {
			if got := rootOf(v, i); intValue(got["files"]) != want {
				t.Fatalf("%s: want %d files: %s", step, want, encoded(t, got))
			}
		}
	}
	v := f.scan()
	long := slices.IndexFunc(arr(v["bundles"]), func(b any) bool { return flag(obj(b)["members_truncated"]) })
	if long < 0 {
		t.Fatal("nothing shortened")
	}
	b := obj(arr(v["bundles"])[long])
	if intValue(b["files"]) != 111 || intValue(b["physical_files"]) != 101 {
		t.Fatalf("not shortened as expected: %s", encoded(t, b))
	}
	check("scan", v, 1)
	added := f.file("later/shot.png")
	if code, _, out := f.run("register", filepath.Dir(added), "--lifespan", "ephemeral", "--purpose", "Test"); code != 0 {
		t.Fatal(out)
	}
	v, e := readInventory(t.Context(), filepath.Join(f.state, "inventory.json"))
	if e != nil {
		t.Fatal(e)
	}
	check("register", v, 2)
	v["bundles"] = []any{b}
	if e := setTotals(t.Context(), v); e != nil {
		t.Fatal(e)
	}
	check("purge", v, 0)
	for _, key := range []string{"physical_files", "root_files"} {
		bad := clone(b)
		delete(bad, key)
		if _, e := validateInventory(t.Context(), object{"scan": v["scan"], "totals": v["totals"], "bundles": []any{bad}}); e == nil {
			t.Fatalf("shortened bundle without %s accepted", key)
		}
	}
}

func TestOversizedInventoryIsShortenedOrLeavesTheOldOne(t *testing.T) {
	f := newFixture(t)
	bulkFiles(t, filepath.Join(f.root, "long"), "shot-%05d.png", 400)
	bulkFiles(t, filepath.Join(f.root, "short"), "shot-%05d.png", 60)
	f.scan()
	saved := filepath.Join(f.state, "inventory.json")
	before, _ := os.ReadFile(saved)
	origLimit := publishSizeLimit
	defer func() { publishSizeLimit = origLimit }()

	publishSizeLimit = len(before) / 2
	v := f.scan()
	for _, b := range arr(v["bundles"]) {
		if long := intValue(obj(b)["files"]) == 400; flag(obj(b)["members_truncated"]) != long {
			t.Fatalf("wrong list shortened: %s", encoded(t, b))
		}
	}
	before, _ = os.ReadFile(saved)
	if len(before) > publishSizeLimit {
		t.Fatalf("saved %d bytes over the limit of %d", len(before), publishSizeLimit)
	}

	publishSizeLimit = 2000
	code, _, out := f.run("scan")
	after, _ := os.ReadFile(saved)
	if code != 1 || !strings.Contains(out, "earlier results are unchanged") || !bytes.Equal(before, after) {
		t.Fatalf("failed save: code %d, %s", code, out)
	}
}

func TestIndentedInventoryFromEarlierVersionStaysUsable(t *testing.T) {
	f := newFixture(t)
	f.file("run/shot.png")
	b := onlyBundle(t, f.scan())
	if code, _, out := f.run("decide", text(b["id"]), "--choice", "ephemeral", "--reason", "Done"); code != 0 {
		t.Fatal(out)
	}
	saved := filepath.Join(f.state, "inventory.json")
	v, e := readInventory(t.Context(), saved)
	if e != nil {
		t.Fatal(e)
	}
	old, _ := encodeJSON(t.Context(), v, true)
	f.write(saved, string(old))
	if _, out, _ := f.run("list", "--scope", "purge-ready"); !strings.Contains(out, text(b["id"])) {
		t.Fatalf("saved decision not read: %s", out)
	}
	again := onlyBundle(t, f.scan())
	if text(again["lifecycle_state"]) != "purge_ready" || again["metadata_digest"] != b["metadata_digest"] {
		t.Fatalf("decision lost after a rescan: %s", encoded(t, again))
	}
}
