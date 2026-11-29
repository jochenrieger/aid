package catalogueprovider

import (
	"context"
	"os"
	"path/filepath"

	"github.com/jochenrieger/aid/internal/setupstore"
	"github.com/jochenrieger/aid/internal/state"
)

// ConfirmedWorkspace proves the dashboard's dynamic bundled selection for
// a selector-free launch. It returns nil for a source-free configuration.
// The caller owns held and any new selection returned. Reusing held keeps
// observed identity drift sticky for the same producer.
func ConfirmedWorkspace(ctx context.Context, dir string, deps FilesystemDependencies, held *Selection) (*Selection, error) {
	if _, err := os.Lstat(filepath.Join(dir, state.SetupName)); os.IsNotExist(err) {
		return nil, nil
	}
	host, err := state.ReadOperatorHostID(dir)
	if err != nil {
		return nil, err
	}
	view, err := setupstore.ReadSnapshot(dir, host)
	if err != nil {
		return nil, err
	}
	applied, root := view.Setup.AppliedProvider, view.Setup.Workspace.Root
	if applied == nil || applied.Mode != setupstore.ModeBundled || root == nil {
		return nil, nil
	}
	// Staging another provider leaves the applied registration in force.
	// ReadSnapshot validated its mandatory fields.
	if *applied.RootID != root.RootID || *applied.WorkspaceRoot != root.Path || *applied.RootEvidence != root.Evidence {
		return nil, ErrRefused
	}
	sel := held
	if sel == nil || sel.Registration().ProducerID != *applied.ProducerID {
		expected := Expectations{HostID: host, StateDirectory: dir, ProducerID: *applied.ProducerID}
		running := setupstore.Running{Mode: applied.Mode, ProducerID: expected.ProducerID, CatalogueDirectory: *applied.CatalogueDirectory, WorkspaceRoot: root.Path}
		sel, err = OpenSelection(ctx, expected, running, deps.WithBundledInspection())
		if err != nil {
			return nil, err
		}
	}
	reg := sel.Registration()
	if reg.Mode != setupstore.ModeBundled || reg.StateDirectory != dir || reg.HostID != host || reg.CatalogueDirectory != *applied.CatalogueDirectory || reg.CatalogueEvidence != *applied.CatalogueEvidence ||
		*reg.RootID != root.RootID || *reg.WorkspaceRoot != root.Path || *reg.RootEvidence != root.Evidence || sel.Revalidate(ctx) != nil {
		if sel != held {
			sel.Close()
		}
		return nil, ErrRefused
	}
	return sel, nil
}
