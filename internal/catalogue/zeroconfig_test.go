package catalogue

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestZeroConfigGitRepoDiscoveryAndRunCommands(t *testing.T) {
	req := rootRequest(t)
	root := req.WorkspaceRoot

	// Repo 1: README + pnpm package.json + Makefile + .ddev/config.yaml, no PROJECT.yml.
	appDir := filepath.Join(root, "alpha-app")
	writeTest(t, filepath.Join(appDir, ".git/HEAD"), "ref: refs/heads/main\n")
	writeTest(t, filepath.Join(appDir, "README.md"), "# Alpha Web\n\nFast local dashboard for widgets.\n")
	writeTest(t, filepath.Join(appDir, "package.json"), `{"name":"alpha-web","description":"Package desc","packageManager":"pnpm@9.0.0","scripts":{"dev":"vite","start":"vite preview","test":"vitest"}}`)
	writeTest(t, filepath.Join(appDir, "Makefile"), ".PHONY: dev\ndev:\n\techo hi\nrun:\n\techo run\n")
	writeTest(t, filepath.Join(appDir, ".ddev/config.yaml"), "name: alpha\n")

	// Linked worktree sharing git common dir with alpha-app.
	wtDir := filepath.Join(root, "alpha-app-feat")
	writeTest(t, filepath.Join(appDir, ".git/worktrees/feat/gitdir"), filepath.Join(wtDir, ".git")+"\n")
	writeTest(t, filepath.Join(appDir, ".git/worktrees/feat/commondir"), "../..\n")
	writeTest(t, filepath.Join(appDir, ".git/worktrees/feat/HEAD"), "ref: refs/heads/feat/one\n")
	writeTest(t, filepath.Join(wtDir, ".git"), "gitdir: "+filepath.Join(appDir, ".git/worktrees/feat")+"\n")

	// Repo 2: bare git repo with only folder name and package.json lockfile detection (yarn).
	betaDir := filepath.Join(root, "beta-api")
	writeTest(t, filepath.Join(betaDir, ".git/HEAD"), "ref: refs/heads/main\n")
	writeTest(t, filepath.Join(betaDir, "yarn.lock"), "")
	writeTest(t, filepath.Join(betaDir, "package.json"), `{"scripts":{"serve":"node server.js"}}`)

	e := testEngine(t, Options{})
	res, err := e.Collect(context.Background(), req)
	if err != nil {
		t.Fatalf("collect failed: %v", err)
	}
	if warnings := arr(res.Directory["warnings"]); len(warnings) != 0 {
		t.Fatalf("expected zero directory warnings for clean zero-config repos, got %v", warnings)
	}

	records := arr(res.Snapshot["records"])
	if len(records) != 2 {
		t.Fatalf("expected 2 grouped canonical projects (worktree collapsed), got %d", len(records))
	}

	byRel := map[string]Object{}
	for _, r := range records {
		row := obj(r)
		byRel[str(obj(row["provenance"])["relative_path"])] = row
	}

	alpha := byRel["alpha-app"]
	if alpha == nil {
		t.Fatalf("missing alpha-app record: %v", byRel)
	}
	if str(alpha["name"]) != "Alpha Web" {
		t.Fatalf("expected README H1 name 'Alpha Web', got %q", str(alpha["name"]))
	}
	if str(obj(alpha["declared"])["summary"]) != "Package desc" {
		t.Fatalf("expected package.json description, got %q", str(obj(alpha["declared"])["summary"]))
	}
	if str(obj(alpha["provenance"])["validation"]) != "valid" {
		t.Fatalf("expected validation=valid without PROJECT.yml, got %q", str(obj(alpha["provenance"])["validation"]))
	}
	if warns := arr(obj(alpha["provenance"])["warnings"]); len(warns) != 0 {
		t.Fatalf("expected zero record warnings without PROJECT.yml, got %v", warns)
	}
	// Check linked worktree collapsed into alpha-app.
	if checkouts := arr(obj(alpha["observed"])["checkouts"]); len(checkouts) != 2 {
		t.Fatalf("expected 2 checkouts (main + linked worktree), got %d", len(checkouts))
	}
	// Check detected run commands on alpha-app.
	var gotCmds []string
	for _, c := range arr(obj(alpha["observed"])["run_commands"]) {
		gotCmds = append(gotCmds, str(obj(c)["command"]))
	}
	wantCmds := []string{
		"cd " + quote(appDir) + " && pnpm run dev",
		"cd " + quote(appDir) + " && pnpm run start",
		"cd " + quote(appDir) + " && make dev",
		"cd " + quote(appDir) + " && make run",
		"cd " + quote(appDir) + " && ddev start",
	}
	if !reflect.DeepEqual(gotCmds, wantCmds) {
		t.Fatalf("alpha run_commands=%v want %v", gotCmds, wantCmds)
	}

	beta := byRel["beta-api"]
	if beta == nil {
		t.Fatalf("missing beta-api record")
	}
	if str(beta["name"]) != "beta-api" {
		t.Fatalf("expected folder basename 'beta-api', got %q", str(beta["name"]))
	}
	var betaCmds []string
	for _, c := range arr(obj(beta["observed"])["run_commands"]) {
		betaCmds = append(betaCmds, str(obj(c)["command"]))
	}
	if !reflect.DeepEqual(betaCmds, []string{"cd " + quote(betaDir) + " && yarn run serve"}) {
		t.Fatalf("beta run_commands=%v want [cd ... && yarn run serve]", betaCmds)
	}
}

func TestMultiRootAndExplicitNonGitFolders(t *testing.T) {
	req := rootRequest(t)
	extraRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	writeTest(t, filepath.Join(req.WorkspaceRoot, "primary-repo/.git/HEAD"), "ref: refs/heads/main\n")
	writeTest(t, filepath.Join(extraRoot, "extra-repo/.git/HEAD"), "ref: refs/heads/main\n")
	notesDir := filepath.Join(extraRoot, "design-notes")
	writeTest(t, filepath.Join(notesDir, "README.md"), "# Design Notes\n\nNon-git workspace folder.\n")

	req.ExtraRoots = []string{extraRoot}
	req.ExplicitPaths = []string{notesDir}

	e := testEngine(t, Options{})
	first, err := e.Collect(context.Background(), req)
	if err != nil {
		t.Fatalf("multi-root collect failed: %v", err)
	}
	if len(arr(first.Snapshot["records"])) != 3 {
		t.Fatalf("expected 3 records (primary + extra + explicit non-git), got %d", len(arr(first.Snapshot["records"])))
	}
	if len(arr(first.Snapshot["roots"])) != 2 {
		t.Fatalf("expected snapshot.roots to record 2 roots, got %v", first.Snapshot["roots"])
	}

	// Removing extraRoot cleanly retires its cached checkouts when Previous is passed.
	req.Previous = first.Snapshot
	req.ExtraRoots = nil
	req.ExplicitPaths = nil
	second, err := e.Collect(context.Background(), req)
	if err != nil {
		t.Fatalf("shrink-root collect failed: %v", err)
	}
	if len(arr(second.Snapshot["records"])) != 1 {
		t.Fatalf("expected 1 record after removing extra root, got %d", len(arr(second.Snapshot["records"])))
	}

	// Explicit path symlink escaping outside roots must be refused with source-containment.
	outside, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	escapeLink := filepath.Join(req.WorkspaceRoot, "escape-folder")
	if err := os.Symlink(outside, escapeLink); err != nil {
		t.Fatal(err)
	}
	req.Previous = nil
	req.ExplicitPaths = []string{escapeLink}
	_, err = e.Collect(context.Background(), req)
	if ExitCode(err) != 1 {
		t.Fatalf("expected source-containment failure exit 1 for escaping explicit folder, got exit=%d err=%v", ExitCode(err), err)
	}
}

func TestMultiRootKeyCollisionAvoidanceAndExplicitFolderDrop(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ws1 := filepath.Join(base, "ws1")
	ws2 := filepath.Join(base, "ws2")
	for _, p := range []string{filepath.Join(ws1, "app"), filepath.Join(ws2, "app"), filepath.Join(ws1, "scratch-notes")} {
		if err := os.MkdirAll(p, 0755); err != nil {
			t.Fatal(err)
		}
	}
	for _, appDir := range []string{filepath.Join(ws1, "app"), filepath.Join(ws2, "app")} {
		if err := os.MkdirAll(filepath.Join(appDir, ".git"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(appDir, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(appDir, "PROJECT.yml"), []byte("name: Shared App\ncatalogue:\n  id: shared-app\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(ws1, "scratch-notes", "README.md"), []byte("# Scratch Notes\n"), 0644); err != nil {
		t.Fatal(err)
	}

	eng, err := New(Options{})
	if err != nil {
		t.Fatal(err)
	}
	res1, err := eng.Collect(context.Background(), Request{
		Schema:        RequestSchema,
		WorkspaceRoot: ws1,
		ExtraRoots:    []string{ws2},
		ExplicitPaths: []string{filepath.Join(ws1, "scratch-notes")},
	})
	if err != nil {
		t.Fatal(err)
	}
	recs1 := arr(res1.Snapshot["records"])
	if len(recs1) != 3 {
		t.Fatalf("expected 3 records, got %d", len(recs1))
	}
	keysSeen := map[string]bool{}
	for _, item := range recs1 {
		rk := str(obj(item)["record_key"])
		if keysSeen[rk] {
			t.Fatalf("colliding record_key across roots: %s", rk)
		}
		keysSeen[rk] = true
	}

	// Removing scratch-notes from ExplicitPaths must drop it cleanly rather
	// than retaining an unavailable ghost record from _cache.
	res2, err := eng.Collect(context.Background(), Request{
		Schema:        RequestSchema,
		WorkspaceRoot: ws1,
		ExtraRoots:    []string{ws2},
		Previous:      res1.Snapshot,
	})
	if err != nil {
		t.Fatal(err)
	}
	recs2 := arr(res2.Snapshot["records"])
	if len(recs2) != 2 {
		t.Fatalf("expected removed explicit folder dropped cleanly (2 records), got %d", len(recs2))
	}
}
