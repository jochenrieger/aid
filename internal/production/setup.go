package production

import (
	"context"

	"github.com/jochenrieger/aid/internal/catalogueprovider"
	"github.com/jochenrieger/aid/internal/setupstore"
	"github.com/jochenrieger/aid/internal/state"
)

// SetupChoice is a detached, read-only observation for the attended guide. It
// carries no authority: apply reloads and checks this revision under its lock.
type SetupChoice struct {
	Revision                                 uint64
	Mode, Producer, Catalogue, WorkspaceRoot string
}

func setupSnapshot(directory string) (setupstore.View, string, error) {
	host, err := state.ReadOperatorHostID(directory)
	if err != nil {
		return setupstore.View{}, "", refusal("existing installation identity is unavailable; nothing was changed")
	}
	view, err := setupstore.ReadSnapshot(directory, host)
	if err != nil || !view.Available || view.Setup == nil || view.Setup.Provider == nil {
		return setupstore.View{}, "", refusal("no readable staged setup choice; log in and stage a catalogue choice, then retry")
	}
	return view, host, nil
}

// ReadSetupChoice neither reads credentials nor opens/provisions state.
func ReadSetupChoice(directory string) (SetupChoice, error) {
	v, _, err := setupSnapshot(directory)
	if err != nil {
		return SetupChoice{}, err
	}
	p := v.Setup.Provider
	c := SetupChoice{Revision: v.Revision, Mode: p.Mode}
	if p.ProducerID != nil {
		c.Producer = *p.ProducerID
	}
	if p.CatalogueDirectory != nil {
		c.Catalogue = *p.CatalogueDirectory
	}
	if p.Mode == setupstore.ModeBundled && v.Setup.Workspace.Root != nil {
		c.WorkspaceRoot = v.Setup.Workspace.Root.Path
		c.Catalogue, _ = catalogueprovider.CatalogueDirectory(directory, c.Producer)
	}
	return c, nil
}

func (o *Operator) providerDependencies() catalogueprovider.FilesystemDependencies {
	return o.Host.ProviderDependencies.WithBundledInspection()
}

func (o *Operator) openSelected(ctx context.Context, s Spec) (*catalogueprovider.Selection, error) {
	host, err := state.ReadOperatorHostID(s.State)
	if err != nil {
		return nil, refusal("selected installation identity is unavailable")
	}
	selected, err := catalogueprovider.OpenSelection(ctx, catalogueprovider.Expectations{HostID: host, StateDirectory: s.State, ProducerID: s.Producer},
		setupstore.Running{Mode: s.Mode, ProducerID: s.Producer, CatalogueDirectory: s.Catalogue, WorkspaceRoot: s.WorkspaceRoot}, o.providerDependencies())
	if err != nil {
		return nil, refusal("selected provider or directory identity is unavailable; nothing was changed")
	}
	return selected, nil
}

// setupControlPreflight checks receipt/Hold constraints without shutdown or any
// job change. Activation repeats the existing race-safe gate when taking down.
func (o *Operator) setupControlPreflight(ctx context.Context, s Spec) error {
	n, err := o.countReceipts()
	if err != nil {
		return err
	}
	if n != 0 {
		return refusal("%d run receipts exist; stop or reconcile them before applying setup. Nothing was changed", n)
	}
	status := o.statusControl(ctx, s.Binary(Control))
	if status.Availability == "ok" {
		_, epoch, err := o.readEpoch()
		if err != nil || epoch != status.Epoch {
			return refusal("supervisor epoch receipt does not match its answer; nothing was changed")
		}
		return nil
	}
	h := o.Host.Hold(ctx, s.Binary(Control), s.State)
	if h.State != "held" || h.Alive == nil || h.Release == nil || !h.Alive() {
		if h.Release != nil {
			_ = h.Release()
		}
		return refusal("the supervisor's existing lock cannot be proved free; retry when it answers. Nothing was changed")
	}
	if h.Release() != nil {
		return refusal("preflight hold helper did not end; nothing was changed")
	}
	return nil
}

func (o *Operator) applySetup(ctx context.Context, revision uint64) error {
	if revision == 0 {
		return refusal("apply-setup requires the explicitly confirmed revision")
	}
	view, host, err := setupSnapshot(o.Host.Paths.State)
	if err != nil {
		return err
	}
	if view.Revision != revision {
		return refusal("setup revision changed; inspect and confirm the current choice. Nothing was changed")
	}
	desired, workspace := *view.Setup.Provider, view.Setup.Workspace.Root
	current, targets := map[Job]Spec{}, map[Job]Spec{}
	captured := map[Job][]byte{}
	for _, j := range jobs {
		s, data, err := o.readDefinition(j, o.Host.Paths.Definition(j))
		if err != nil {
			return err
		}
		current[j], captured[j] = s, data
		if exists(o.Host.Paths.Previous(j)) {
			if _, _, err := o.readDefinition(j, o.Host.Paths.Previous(j)); err != nil {
				return err
			}
		}
		if _, err := o.trustedDefinition(ctx, j, s, false); err != nil {
			return err
		}
		if err := o.validateEnvironment(s.Env); err != nil {
			return err
		}
		if inspection := o.Host.InspectDeclaredPath(s.Env["PATH"], false); len(inspection.Issues)+len(inspection.Skipped) > 0 {
			return refusal("current declared PATH no longer validates; nothing was changed. Inspect aid service status")
		}
		s.Version, s.Mode, s.Catalogue, s.WorkspaceRoot, s.Producer = max(3, s.Version), desired.Mode, "", "", ""
		if desired.Mode != setupstore.ModeNone {
			if desired.ProducerID == nil {
				return refusal("staged provider has no producer identity")
			}
			if desired.Mode == setupstore.ModeExternal {
				if desired.CatalogueDirectory == nil {
					return refusal("staged catalogue directory is missing")
				}
				s.Catalogue = *desired.CatalogueDirectory
			} else if desired.Mode == setupstore.ModeBundled {
				if workspace == nil || desired.RootID == nil || workspace.RootID != *desired.RootID {
					return refusal("staged workspace root is unavailable")
				}
				s.Catalogue, err = catalogueprovider.CatalogueDirectory(s.State, *desired.ProducerID)
				if err != nil {
					return refusal("staged catalogue identity is invalid")
				}
			} else {
				return refusal("staged catalogue mode is invalid")
			}
			if j == Dashboard {
				s.Producer = *desired.ProducerID
				if desired.Mode == setupstore.ModeBundled {
					s.WorkspaceRoot = workspace.Path
				}
			} else {
				s.Mode = setupstore.ModeExternal
			}
		}
		// A bundled child does not exist yet. Validate both binaries and the
		// entire target definition before granting the capsule writer anything.
		if _, err = o.trustedDefinition(ctx, j, s, false); err != nil {
			return err
		}
		if j == Dashboard && s.Tailscale != "" && !executable(s.Tailscale) {
			return refusal("Tailscale CLI is not executable")
		}
		targets[j] = s
	}
	if err := o.setupControlPreflight(ctx, current[Control]); err != nil {
		return err
	}
	expected := catalogueprovider.Expectations{HostID: host, StateDirectory: o.Host.Paths.State}
	if desired.ProducerID != nil {
		expected.ProducerID = *desired.ProducerID
	}
	selected, publication, err := catalogueprovider.Prepare(ctx, expected, desired, workspace, o.providerDependencies())
	if err != nil {
		return refusal("provider preparation failed (retained=%t, uncertain=%t); no job changed", publication.Retained, publication.Uncertain)
	}
	if selected != nil {
		defer selected.Close()
	}
	for _, j := range jobs {
		if _, err := o.preflight(ctx, j, targets[j], false); err != nil {
			return err
		}
	}
	// activate calls this after its own preflights, immediately before the
	// first shutdown/bootout. Once that boundary passes, later edits stay pending.
	o.beforeChange = func(ctx context.Context) error {
		if err := o.fault("setup:before-first-change"); err != nil {
			return err
		}
		for _, j := range jobs {
			if !equalOptional(o.Host.Paths.Definition(j), captured[j], o.Host.Account.UID, current[j].definitionMode()) {
				return refusal("current definition changed before activation; no job changed")
			}
			if _, err := o.preflight(ctx, j, targets[j], false); err != nil {
				return err
			}
		}
		now, gotHost, err := setupSnapshot(o.Host.Paths.State)
		if err != nil || gotHost != host || now.Revision != revision {
			return refusal("setup revision changed before activation. Run aid setup --apply to review the current revision")
		}
		if selected != nil && selected.Revalidate(ctx) != nil {
			return refusal("selected provider changed before activation; no job changed")
		}
		return ctx.Err()
	}
	defer func() { o.beforeChange = nil }()
	for i, j := range jobs {
		if err := o.activate(ctx, j, "write", targets[j]); err != nil {
			if i == 0 {
				return refusal("setup dashboard activation failed: %v. Control was not changed; inspect aid service status and rerun aid setup --apply", err)
			}
			return refusal("setup partially applied: dashboard definition retains the confirmed selection; control activation failed: %v. Work actions remain unavailable across different sources. Inspect aid service status, then rerun aid setup --apply; never delete receipts or force the worker lock", err)
		}
	}
	for _, j := range jobs {
		if ok, err := o.ready(ctx, j, targets[j], ""); err != nil || !ok {
			return refusal("setup jobs changed but final running proof is unavailable; inspect aid service status and rerun aid setup --apply")
		}
	}
	if selected != nil && selected.Revalidate(ctx) != nil {
		return refusal("both jobs changed, but AID could no longer verify the selected catalogue directory. Run aid service status, restore or reselect the catalogue directory, then run aid setup --apply to review and confirm the current revision")
	}
	o.log("Applied setup revision %d. Reload http://127.0.0.1:%d/ (or run aid open). Newer staged edits remain pending.", revision, targets[Dashboard].effectivePort())
	return nil
}
