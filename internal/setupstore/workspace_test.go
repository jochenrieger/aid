package setupstore

import (
	"context"
	"errors"
	"testing"
)

func TestMultiRootExplicitFoldersSearchAndRegisterAll(t *testing.T) {
	f := newFixture(t)
	rootA := "/Users/example/projects"
	rootB := "/Users/example/clients"
	dA := f.platform.dir(rootA, 100)
	dB := f.platform.dir(rootB, 200)

	cAlpha := f.platform.child(rootA, "alpha", 101)
	cAlpha.Git = true
	cNotes := f.platform.child(rootA, "notes", 102)
	cNested := f.platform.child(rootA, "nested", 103)
	cNM := f.platform.child(rootA, "node_modules", 105)
	dA.children = []Child{cAlpha, cNotes, cNested, cNM}

	cDeep := f.platform.child(rootA+"/nested", "deep-app", 104)
	cDeep.Git = true
	f.platform.dirs[rootA+"/nested"].children = []Child{cDeep}

	cPkg := f.platform.child(rootA+"/node_modules", "pkg", 106)
	f.platform.dirs[rootA+"/node_modules"].children = []Child{cPkg}

	cBeta := f.platform.child(rootB, "beta", 201)
	cBeta.Git = true
	dB.children = []Child{cBeta}

	// Add primary root via AddRoot.
	view, addedA, err := f.store.AddRoot(0, rootA, rootA)
	if err != nil {
		t.Fatalf("AddRoot A: %v", err)
	}
	if view.Setup.Workspace.Root == nil || view.Setup.Workspace.Root.RootID != addedA.RootID || len(view.Setup.Workspace.AllRoots()) != 1 {
		t.Fatalf("unexpected primary root state: %+v", view.Setup.Workspace)
	}

	// Overlapping root refused.
	if _, _, err := f.store.AddRoot(view.Revision, rootA+"/alpha", rootA+"/alpha"); !errors.Is(err, ErrRootOverlap) {
		t.Fatalf("expected ErrRootOverlap for nested root, got %v", err)
	}

	// Add second root.
	view, addedB, err := f.store.AddRoot(view.Revision, rootB, rootB)
	if err != nil {
		t.Fatalf("AddRoot B: %v", err)
	}
	if len(view.Setup.Workspace.AllRoots()) != 2 {
		t.Fatalf("expected 2 roots, got %d", len(view.Setup.Workspace.AllRoots()))
	}

	// Add explicit non-Git folder.
	view, folder, err := f.store.AddExplicitFolder(view.Revision, addedA.RootID, "notes")
	if err != nil {
		t.Fatalf("AddExplicitFolder: %v", err)
	}
	if folder.Path != rootA+"/notes" || len(view.Setup.ExplicitFolders) != 1 {
		t.Fatalf("unexpected explicit folder: %+v", folder)
	}
	if _, _, err := f.store.AddExplicitFolder(view.Revision, addedA.RootID, "notes"); !errors.Is(err, ErrFolderExists) {
		t.Fatalf("expected ErrFolderExists, got %v", err)
	}

	// Recursive search finds deep-app and skips node_modules.
	res, err := f.store.Search(context.Background(), addedA.RootID, "deep")
	if err != nil {
		t.Fatalf("Search deep: %v", err)
	}
	if len(res.Entries) != 1 || res.Entries[0].RelativePath != "nested/deep-app" {
		t.Fatalf("unexpected deep search results: %+v", res.Entries)
	}
	resNM, err := f.store.Search(context.Background(), addedA.RootID, "pkg")
	if err != nil {
		t.Fatalf("Search node_modules: %v", err)
	}
	if len(resNM.Entries) != 0 {
		t.Fatalf("node_modules should be skipped, got %+v", resNM.Entries)
	}
	resNotes, err := f.store.Search(context.Background(), addedA.RootID, "notes")
	if err != nil {
		t.Fatalf("Search notes: %v", err)
	}
	if len(resNotes.Entries) != 1 || !resNotes.Entries[0].Explicit {
		t.Fatalf("expected notes marked explicit, got %+v", resNotes.Entries)
	}
	// Canceled context stops Search cleanly.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := f.store.Search(canceled, addedA.RootID, "deep"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("expected ErrUnavailable for canceled Search, got %v", err)
	}

	// Persistence round-trip (v3) preserves multi-root and explicitFolders.
	reopened := Open(f.file, f.config())
	rv := reopened.View()
	if !rv.Available || rv.Setup == nil || len(rv.Setup.Workspace.AllRoots()) != 2 || len(rv.Setup.ExplicitFolders) != 1 {
		t.Fatalf("v3 persistence round-trip lost data: %+v", rv)
	}

	// RegisterAllDiscovered binds records across both roots.
	view, err = f.store.StageProvider(view.Revision, ModeExternal, &[]string{testCatalogue}[0])
	if err != nil {
		t.Fatalf("StageProvider: %v", err)
	}
	if err := f.store.ConfirmApplied(); err != nil {
		t.Fatalf("ConfirmApplied: %v", err)
	}
	f.setRecords(
		record("project:alpha@alpha", "alpha", rootA+"/alpha", "unclassified"),
		record("project:beta@beta", "beta", rootB+"/beta", "unclassified"),
	)
	reg, err := f.store.RegisterAllDiscovered(f.store.View().Revision)
	if err != nil {
		t.Fatalf("RegisterAllDiscovered: %v", err)
	}
	if len(reg.Registered) != 2 {
		t.Fatalf("expected 2 registered checkouts across both roots, got %d (skipped=%+v)", len(reg.Registered), reg.Skipped)
	}
	view = reg.View

	// Remove explicit folder and extra root.
	view, err = f.store.RemoveExplicitFolder(view.Revision, addedA.RootID, "notes")
	if err != nil || len(view.Setup.ExplicitFolders) != 0 {
		t.Fatalf("RemoveExplicitFolder failed: %v", err)
	}
	view, err = f.store.RemoveRoot(view.Revision, addedB.RootID)
	if err != nil || len(view.Setup.Workspace.AllRoots()) != 1 {
		t.Fatalf("RemoveRoot B failed: %v", err)
	}

	// Colliding duplicate record keys emit only one skip entry per key.
	f.setRecords(
		record("project:dup@app", "dup", rootA+"/alpha", "unclassified"),
		record("project:dup@app", "dup", rootA+"/notes", "unclassified"),
	)
	dupReg, err := f.store.RegisterAllDiscovered(f.store.View().Revision)
	if err != nil {
		t.Fatalf("RegisterAllDiscovered dup: %v", err)
	}
	dupSkips := 0
	for _, sk := range dupReg.Skipped {
		if sk.ID == "project:dup@app" && sk.Reason == SkipRecordAmbiguous {
			dupSkips++
		}
	}
	if dupSkips != 1 {
		t.Fatalf("expected exactly 1 deduplicated skip for colliding key, got %d (%+v)", dupSkips, dupReg.Skipped)
	}

	// Removing primary root clears AppliedProvider when mode is bundled.
	view, err = f.store.StageProvider(f.store.View().Revision, ModeBundled, nil)
	if err != nil {
		t.Fatalf("StageProvider bundled: %v", err)
	}
	prod := *view.Setup.Provider.ProducerID
	catDir := f.config().Policy.StateDirectory + "/catalogue-providers/" + prod + "/catalogue"
	catEv := Evidence{Device: 1, Inode: 999, Birth: "2026-10-16T00:00:00Z"}
	rootEv := addedA.Evidence
	rootID := addedA.RootID
	f.store.SetRunning(Running{Mode: ModeBundled, ProducerID: prod, CatalogueDirectory: catDir, WorkspaceRoot: rootA})
	if err := f.store.ConfirmFrozen(AppliedProvider{
		Mode:               ModeBundled,
		ProducerID:         &prod,
		CatalogueDirectory: &catDir,
		CatalogueEvidence:  &catEv,
		RootID:             &rootID,
		WorkspaceRoot:      &rootA,
		RootEvidence:       &rootEv,
		AppliedAt:          "2026-10-16T00:00:00Z",
	}); err != nil {
		t.Fatalf("ConfirmFrozen: %v", err)
	}
	afterRemove, err := f.store.RemoveRoot(f.store.View().Revision, addedA.RootID)
	if err != nil {
		t.Fatalf("RemoveRoot primary: %v", err)
	}
	if afterRemove.Setup.Provider != nil {
		t.Fatal("removal of the last bundled root staged an explicit provider choice")
	}
	if afterRemove.Setup.AppliedProvider != nil {
		t.Fatalf("removing primary root must clear stale AppliedProvider, got %+v", afterRemove.Setup.AppliedProvider)
	}
}
