//go:build !windows

package catalogueworker

import (
	"context"
	"time"

	catalogue "github.com/jochenrieger/aid/internal/catalogue"
	"github.com/jochenrieger/aid/internal/platform"
)

// InspectPrepared validates an empty/marker-only child or its authoritative
// native envelope. It does not claim, lock, collect, reconcile, write or repair.
// Interrupted projection publication remains worker recovery on later Open/Run.
func InspectPrepared(ctx context.Context, cfg Config, deps Dependencies) error {
	if !cfg.valid() {
		return ErrConfiguration
	}
	if deps.Reader == nil {
		deps.Reader, _ = platform.SystemDirectoryReader()
	}
	if deps.Reader == nil {
		return ErrUnsupported
	}
	root, err := held(ctx, deps.Reader, cfg.WorkspaceRoot, cfg.RootEvidence)
	if err != nil {
		return err
	}
	defer root.Close()
	dir, err := held(ctx, deps.Reader, cfg.CatalogueDirectory, cfg.CatalogueEvidence)
	if err != nil {
		return err
	}
	defer dir.Close()
	present, _, valid := publicationEntries(ctx, dir)
	if !valid {
		return ErrOwnership
	}
	w := &Worker{cfg: cfg, deps: deps, dir: dir}
	if len(present) == 0 {
		return w.revalidate(ctx)
	}
	b, err := readPrivate(dir, ownerName, 8192)
	if err != nil {
		return ErrOwnership
	}
	var marker owner
	if decode(b, &marker) != nil || marker.Schema != ownerSchema || marker.Registration != cfg {
		return ErrOwnership
	}
	w.claimed = true
	if !present[stateName] {
		if present[directoryName] {
			return ErrOwnership
		}
		return w.revalidate(ctx)
	}
	f := &confinedFS{ctx: ctx, cfg: cfg, reader: deps.Reader}
	factory := deps.Engine
	if factory == nil {
		factory = func(fs catalogue.FileSystem, now func() time.Time) (Engine, error) {
			return catalogue.New(catalogue.Options{FileSystem: fs, Clock: now})
		}
	}
	engine, err := factory(f, time.Now)
	if err != nil || engine == nil {
		return ErrOwnership
	}
	if _, err = w.load(engine); err != nil {
		return err
	}
	// Only metadata of an existing projection is required: its bytes are a
	// replaceable projection, never a second authoritative generation.
	if present[directoryName] {
		file, o := dir.OpenRegular(directoryName)
		if o != platform.Found {
			return ErrOwnership
		}
		info, e := file.Stat()
		file.Close()
		if e != nil || info.Size() > projectionLimit || info.Mode().Perm()&0077 != 0 {
			return ErrOwnership
		}
	}
	return w.revalidate(ctx)
}
