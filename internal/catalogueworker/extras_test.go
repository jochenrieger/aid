//go:build !windows

package catalogueworker

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/jochenrieger/aid/internal/platform"
	"github.com/jochenrieger/aid/internal/setupstore"
)

func TestWorkerMultiRootAndExplicitNonGitFolders(t *testing.T) {
	cfg, deps := fixture(t)
	base := filepath.Dir(cfg.WorkspaceRoot)
	extraRoot := filepath.Join(base, "extra-workspace")
	mkdir(t, extraRoot)

	// Git repo in primary root.
	mkdir(t, filepath.Join(cfg.WorkspaceRoot, "primary-repo", ".git"))
	write(t, filepath.Join(cfg.WorkspaceRoot, "primary-repo", ".git", "HEAD"), "ref: refs/heads/main\n")

	// Git repo + explicit non-Git folder in extra root.
	mkdir(t, filepath.Join(extraRoot, "extra-repo", ".git"))
	write(t, filepath.Join(extraRoot, "extra-repo", ".git", "HEAD"), "ref: refs/heads/main\n")
	notesDir := filepath.Join(extraRoot, "notes-folder")
	mkdir(t, notesDir)
	write(t, filepath.Join(notesDir, "README.md"), "# Team Notes\n\nShared notes folder.\n")

	d, o := deps.Reader.OpenRoot(context.Background(), extraRoot)
	if o != platform.Found {
		t.Fatalf("open extra root: %v", o)
	}
	ident, o := d.(platform.CatalogueDirectory).Identity()
	d.Close()
	if o != platform.Found {
		t.Fatalf("extra root identity: %v", o)
	}

	dNotes, o := deps.Reader.OpenRoot(context.Background(), notesDir)
	if o != platform.Found {
		t.Fatalf("open notesDir: %v", o)
	}
	notesIdent, o := dNotes.(platform.CatalogueDirectory).Identity()
	dNotes.Close()
	if o != platform.Found {
		t.Fatalf("notesDir identity: %v", o)
	}

	extraRootID, err := setupstore.NewID(setupstore.PrefixRoot)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	extraSpecs := []RootSpec{{RootID: extraRootID, Path: extraRoot, Evidence: evidence(ident)}}
	explicit := []ExplicitFolderSpec{{RootID: extraRootID, RelativePath: "notes-folder", Path: notesDir, Evidence: evidence(notesIdent)}}
	deps.WorkspaceExtras = func() ([]RootSpec, []ExplicitFolderSpec) {
		mu.Lock()
		defer mu.Unlock()
		return append([]RootSpec(nil), extraSpecs...), append([]ExplicitFolderSpec(nil), explicit...)
	}

	w, err := Open(context.Background(), cfg, deps)
	if err != nil {
		t.Fatalf("open worker: %v", err)
	}
	defer w.Close()

	if err := w.collect(context.Background()); err != nil {
		t.Fatalf("collect with extra root: %v", err)
	}

	dir := objFile(t, filepath.Join(cfg.CatalogueDirectory, directoryName))
	records, ok := dir["projects"].([]any)
	if !ok || len(records) != 3 {
		t.Fatalf("expected 3 projects (primary + extra + explicit non-git), got %d: %v", len(records), dir["projects"])
	}

	// Replacing explicit folder with a new directory (different inode) revokes
	// consent and drops it from Work instead of reading unconsented content or
	// keeping a stale unavailable entry.
	if err := os.RemoveAll(notesDir); err != nil {
		t.Fatal(err)
	}
	mkdir(t, notesDir)
	write(t, filepath.Join(notesDir, "README.md"), "# Replaced Unconsented Folder\n")
	if err := w.collect(context.Background()); err != nil {
		t.Fatalf("collect after replacing explicit folder: %v", err)
	}
	dir = objFile(t, filepath.Join(cfg.CatalogueDirectory, directoryName))
	records, ok = dir["projects"].([]any)
	if !ok || len(records) != 2 {
		t.Fatalf("replaced explicit folder must be dropped cleanly, got %d projects: %v", len(records), dir["projects"])
	}

	// Remove extra root and re-collect; cached records from removed root retire cleanly.
	mu.Lock()
	extraSpecs = nil
	explicit = nil
	mu.Unlock()
	if err := w.collect(context.Background()); err != nil {
		t.Fatalf("collect after removing extra root: %v", err)
	}
	dir = objFile(t, filepath.Join(cfg.CatalogueDirectory, directoryName))
	records, ok = dir["projects"].([]any)
	if !ok || len(records) != 1 {
		t.Fatalf("expected 1 project after removing extra root, got %d", len(records))
	}

	// Outside explicit path is ignored and never escapes containment.
	outsideDir := filepath.Join(base, "outside-secret")
	mkdir(t, outsideDir)
	write(t, filepath.Join(outsideDir, "README.md"), "# Secret\n")
	mu.Lock()
	explicit = []ExplicitFolderSpec{{RootID: cfg.RootID, RelativePath: "outside-secret", Path: outsideDir, Evidence: evidence(notesIdent)}}
	mu.Unlock()
	if err := w.collect(context.Background()); err != nil {
		t.Fatalf("collect with outside explicit path failed: %v", err)
	}
	dir = objFile(t, filepath.Join(cfg.CatalogueDirectory, directoryName))
	records, ok = dir["projects"].([]any)
	if !ok || len(records) != 1 {
		t.Fatalf("outside explicit path leaked into projects: %d", len(records))
	}
	if _, err := os.Stat(filepath.Join(cfg.CatalogueDirectory, ownerName)); err != nil {
		t.Fatalf("owner marker missing: %v", err)
	}
}
