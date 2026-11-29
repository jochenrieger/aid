package catalogueprovider

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/jochenrieger/aid/internal/catalogueworker"
	"github.com/jochenrieger/aid/internal/platform"
	"github.com/jochenrieger/aid/internal/setupstore"
)

var (
	ErrRefused     = errors.New("catalogue-provider-refused")
	ErrPublication = errors.New("catalogue-provider-publication-failed")
	ErrUncertain   = errors.New("catalogue-provider-publication-uncertain")
)

// FilesystemDependencies grants only the native held-directory capability.
// CheckBundled must be a read-only inspection, never worker Open or collection.
// Existing nonempty catalogue content cannot be admitted without it.
type FilesystemDependencies struct {
	Reader       platform.DirectoryReader
	CheckBundled func(context.Context, Registration) error
	Fault        func(string) error
}

// WithBundledInspection verifies existing bundled publications with the same
// read-only native reader that verifies their capsule and workspace.
func (d FilesystemDependencies) WithBundledInspection() FilesystemDependencies {
	if d.CheckBundled == nil {
		d.CheckBundled = func(ctx context.Context, r Registration) error {
			return catalogueworker.InspectPrepared(ctx, catalogueworker.Config{HostID: r.HostID, ProducerID: r.ProducerID,
				RootID: *r.RootID, WorkspaceRoot: *r.WorkspaceRoot, StateDirectory: r.StateDirectory, CatalogueDirectory: r.CatalogueDirectory,
				RootEvidence: *r.RootEvidence, CatalogueEvidence: r.CatalogueEvidence}, catalogueworker.Dependencies{Reader: d.Reader})
		}
	}
	return d
}

// Publication reports only known outcomes, never unknown paths or contents.
// Retained means owned staging/publication evidence may remain. Nothing here
// removes an entry after failure, or changes any launch definition.
type Publication struct{ Fresh, Reused, Retained, Uncertain bool }

type binding struct {
	path     string
	dir      platform.ProviderDirectory
	identity platform.DirectoryIdentity
	private  bool
}

// Selection retains the exact validated registration and its actual handles.
// Refusal is sticky for this selection, including after pathname restoration.
// Values returned by Registration and Applied are detached from retained proof.
type Selection struct {
	mu              sync.Mutex
	deps            FilesystemDependencies
	registration    Registration
	digest          string
	data            []byte
	file            *os.File
	fileIdentity    platform.DirectoryIdentity
	bindings        []binding
	refused, closed bool
}

func native(deps FilesystemDependencies) (FilesystemDependencies, error) {
	if deps.Reader == nil {
		deps.Reader, _ = platform.SystemDirectoryReader()
	}
	if deps.Reader == nil {
		return deps, ErrRefused
	}
	return deps, nil
}
func identityEvidence(i platform.DirectoryIdentity) setupstore.Evidence {
	return setupstore.Evidence{Device: i.Device, Inode: i.Inode, Birth: i.Birth.UTC().Format(time.RFC3339Nano)}
}
func sameIdentity(a, b platform.DirectoryIdentity) bool {
	return a.Device == b.Device && a.Inode == b.Inode && a.Birth.Equal(b.Birth)
}
func protect(d platform.ProviderDirectory, private bool) (platform.DirectoryIdentity, error) {
	i, o := d.Identity()
	if o != platform.Found || !i.Local || i.UID != uint32(os.Getuid()) || i.Perm&0022 != 0 ||
		i.Device == 0 || i.Inode == 0 || i.Birth.IsZero() || (private && i.Perm != 0700) || d.Protected() != platform.Found {
		return i, ErrRefused
	}
	return i, nil
}
func capability(d platform.Directory, o platform.Outcome) (platform.ProviderDirectory, error) {
	if o != platform.Found || d == nil {
		if d != nil {
			d.Close()
		}
		return nil, ErrRefused
	}
	h, ok := d.(platform.ProviderDirectory)
	if !ok {
		d.Close()
		return nil, ErrRefused
	}
	return h, nil
}
func root(ctx context.Context, r platform.DirectoryReader, p string) (platform.ProviderDirectory, error) {
	return capability(r.OpenRoot(ctx, p))
}
func child(d platform.ProviderDirectory, name string) (platform.ProviderDirectory, error) {
	return capability(d.OpenChild(name))
}
func (s *Selection) add(path string, d platform.ProviderDirectory, private bool, want *setupstore.Evidence) error {
	i, err := protect(d, private)
	if err != nil || want != nil && identityEvidence(i) != *want {
		d.Close()
		return ErrRefused
	}
	s.bindings = append(s.bindings, binding{path, d, i, private})
	return nil
}
func (s *Selection) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	if s.file != nil {
		s.file.Close()
	}
	for i := len(s.bindings) - 1; i >= 0; i-- {
		s.bindings[i].dir.Close()
	}
}
func clone(r Registration) Registration {
	if r.RootID != nil {
		v := *r.RootID
		r.RootID = &v
	}
	if r.WorkspaceRoot != nil {
		v := *r.WorkspaceRoot
		r.WorkspaceRoot = &v
	}
	if r.RootEvidence != nil {
		v := *r.RootEvidence
		r.RootEvidence = &v
	}
	return r
}
func (s *Selection) Registration() Registration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return clone(s.registration)
}
func (s *Selection) Digest() string { s.mu.Lock(); defer s.mu.Unlock(); return s.digest }

// Applied converts proof to setupstore's values without a reverse dependency.
func (s *Selection) Applied(at time.Time) setupstore.AppliedProvider {
	r := s.Registration()
	id, dir, e := r.ProducerID, r.CatalogueDirectory, r.CatalogueEvidence
	return setupstore.AppliedProvider{ProducerID: &id, Mode: r.Mode, CatalogueDirectory: &dir, CatalogueEvidence: &e,
		RootID: r.RootID, WorkspaceRoot: r.WorkspaceRoot, RootEvidence: r.RootEvidence, AppliedAt: at.UTC().Format(time.RFC3339Nano)}
}
func (s *Selection) Revalidate(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.revalidate(ctx)
}
func (s *Selection) revalidate(ctx context.Context) error {
	if s.closed || s.refused || s.file == nil || len(s.bindings) < 4 {
		return ErrRefused
	}
	refuse := func() error { s.refused = true; return ErrRefused }
	if ctx.Err() != nil {
		return ctx.Err()
	}
	checkBindings := func() error {
		for _, b := range s.bindings {
			i, err := protect(b.dir, b.private)
			if err != nil || !sameIdentity(i, b.identity) {
				return refuse()
			}
			current, err := root(ctx, s.deps.Reader, b.path)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return refuse()
			}
			got, err := protect(current, b.private)
			current.Close()
			if err != nil || !sameIdentity(got, b.identity) {
				return refuse()
			}
		}
		return nil
	}
	if err := checkBindings(); err != nil {
		return err
	}
	capsule := s.bindings[2].dir
	if !capsuleNames(ctx, capsule, s.registration.Mode) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return refuse()
	}
	if capsule.VerifyFile("registration.json", s.fileIdentity, s.file) != platform.Found || capsule.ProtectedFile(s.file) != platform.Found {
		return refuse()
	}
	info, o := capsule.EntryInfo("registration.json")
	if o != platform.Found || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > MaxBytes {
		return refuse()
	}
	i, ok := info.Sys().(platform.DirectoryIdentity)
	if !ok || i.UID != uint32(os.Getuid()) {
		return refuse()
	}
	data, err := readHeld(s.file)
	if err != nil || !bytes.Equal(data, s.data) || capsule.VerifyFile("registration.json", s.fileIdentity, s.file) != platform.Found || capsule.ProtectedFile(s.file) != platform.Found {
		return refuse()
	}
	if err := checkBindings(); err != nil {
		return err
	}
	return ctx.Err()
}
func readHeld(file *os.File) ([]byte, error) {
	// ReadAt keeps the retained descriptor independent of prior inspection.
	b := make([]byte, MaxBytes+1)
	n, err := file.ReadAt(b, 0)
	if err != nil && err != io.EOF || n > MaxBytes {
		return nil, ErrRefused
	}
	return b[:n], nil
}
func shape(expected Expectations, running setupstore.Running) bool {
	if !validHostID(expected.HostID) || !canonicalAbsolute(expected.StateDirectory) || !setupstore.ValidID(setupstore.PrefixProducer, expected.ProducerID) || running.ProducerID != expected.ProducerID {
		return false
	}
	switch running.Mode {
	case setupstore.ModeExternal:
		return canonicalAbsolute(running.CatalogueDirectory) && running.WorkspaceRoot == ""
	case setupstore.ModeBundled:
		dir, err := CatalogueDirectory(expected.StateDirectory, expected.ProducerID)
		return err == nil && dir == running.CatalogueDirectory && canonicalAbsolute(running.WorkspaceRoot)
	}
	return false
}

// OpenSelection is strictly read-only. It never provisions a missing capsule,
// claims a marker, reconciles a projection, acquires a worker lock or syncs.
func OpenSelection(ctx context.Context, expected Expectations, running setupstore.Running, deps FilesystemDependencies) (_ *Selection, err error) {
	if !shape(expected, running) {
		return nil, ErrRefused
	}
	deps, err = native(deps)
	if err != nil {
		return nil, err
	}
	s := &Selection{deps: deps}
	defer func() {
		if err != nil {
			s.Close()
		}
	}()
	state, err := root(ctx, deps.Reader, expected.StateDirectory)
	if err != nil {
		return nil, err
	}
	if err = s.add(expected.StateDirectory, state, true, nil); err != nil {
		return nil, err
	}
	parent, err := child(state, "catalogue-providers")
	if err != nil {
		return nil, err
	}
	parentPath := filepath.Join(expected.StateDirectory, "catalogue-providers")
	if err = s.add(parentPath, parent, true, nil); err != nil {
		return nil, err
	}
	capsule, err := child(parent, expected.ProducerID)
	if err != nil {
		return nil, err
	}
	capsulePath, _ := CapsuleDirectory(expected.StateDirectory, expected.ProducerID)
	if err = s.add(capsulePath, capsule, true, nil); err != nil {
		return nil, err
	}
	entries, o := capsule.Entries(ctx, 2)
	if o != platform.Found || len(entries) != 1 && len(entries) != 2 {
		return nil, ErrRefused
	}
	for _, e := range entries {
		if e.Name() != "registration.json" && (running.Mode != setupstore.ModeBundled || e.Name() != "catalogue") {
			return nil, ErrRefused
		}
	}
	if running.Mode == setupstore.ModeBundled && len(entries) != 2 || running.Mode == setupstore.ModeExternal && len(entries) != 1 {
		return nil, ErrRefused
	}
	info, o := capsule.EntryInfo("registration.json")
	if o != platform.Found || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > MaxBytes {
		return nil, ErrRefused
	}
	fi, ok := info.Sys().(platform.DirectoryIdentity)
	if !ok || fi.UID != uint32(os.Getuid()) {
		return nil, ErrRefused
	}
	file, o := capsule.OpenRegular("registration.json")
	if o != platform.Found {
		return nil, ErrRefused
	}
	s.file, s.fileIdentity = file, fi
	if capsule.VerifyFile("registration.json", fi, file) != platform.Found || capsule.ProtectedFile(file) != platform.Found {
		return nil, ErrRefused
	}
	data, err := readHeld(file)
	if err != nil {
		return nil, err
	}
	r, digest, err := Decode(data, expected)
	if err != nil {
		return nil, ErrRefused
	}
	if r.Mode != running.Mode || r.CatalogueDirectory != running.CatalogueDirectory || r.Mode == setupstore.ModeBundled && *r.WorkspaceRoot != running.WorkspaceRoot {
		return nil, ErrRefused
	}
	s.registration, s.digest, s.data = r, digest, append([]byte(nil), data...)
	var cat platform.ProviderDirectory
	if r.Mode == setupstore.ModeBundled {
		cat, err = child(capsule, "catalogue")
	} else {
		cat, err = root(ctx, deps.Reader, r.CatalogueDirectory)
	}
	if err != nil {
		return nil, err
	}
	if err = s.add(r.CatalogueDirectory, cat, r.Mode == setupstore.ModeBundled, &r.CatalogueEvidence); err != nil {
		return nil, err
	}
	if r.Mode == setupstore.ModeBundled {
		held, err := root(ctx, deps.Reader, *r.WorkspaceRoot)
		if err != nil {
			return nil, err
		}
		if err = s.add(*r.WorkspaceRoot, held, false, r.RootEvidence); err != nil {
			return nil, err
		}
		present, valid := catalogueworker.HasPublication(ctx, cat)
		if !valid {
			return nil, ErrRefused
		}
		if present {
			if deps.CheckBundled == nil || deps.CheckBundled(ctx, clone(r)) != nil {
				return nil, ErrRefused
			}
		}
	}
	if err = s.Revalidate(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

func desiredRunning(expected Expectations, desired setupstore.Provider, workspace *setupstore.Root) (setupstore.Running, error) {
	r := setupstore.Running{Mode: desired.Mode, ProducerID: expected.ProducerID}
	if desired.ProducerID == nil || *desired.ProducerID != expected.ProducerID {
		return r, ErrRefused
	}
	switch desired.Mode {
	case setupstore.ModeExternal:
		if desired.CatalogueDirectory == nil || desired.CatalogueEvidence == nil || desired.RootID != nil {
			return r, ErrRefused
		}
		r.CatalogueDirectory = *desired.CatalogueDirectory
	case setupstore.ModeBundled:
		if desired.RootID == nil || workspace == nil || *desired.RootID != workspace.RootID || !setupstore.ValidID(setupstore.PrefixRoot, workspace.RootID) || !validEvidence(workspace.Evidence) || desired.CatalogueDirectory != nil || desired.CatalogueEvidence != nil {
			return r, ErrRefused
		}
		r.CatalogueDirectory, _ = CatalogueDirectory(expected.StateDirectory, expected.ProducerID)
		r.WorkspaceRoot = workspace.Path
	default:
		return r, ErrRefused
	}
	if !shape(expected, r) {
		return r, ErrRefused
	}
	return r, nil
}
func matches(r Registration, d setupstore.Provider, workspace *setupstore.Root) bool {
	if r.Mode != d.Mode || d.ProducerID == nil || *d.ProducerID != r.ProducerID {
		return false
	}
	if r.Mode == setupstore.ModeExternal {
		return d.CatalogueDirectory != nil && d.CatalogueEvidence != nil && *d.CatalogueDirectory == r.CatalogueDirectory && *d.CatalogueEvidence == r.CatalogueEvidence
	}
	return workspace != nil && d.RootID != nil && *d.RootID == *r.RootID && workspace.RootID == *r.RootID && workspace.Path == *r.WorkspaceRoot && workspace.Evidence == *r.RootEvidence
}

// Prepare publishes one immutable sibling stage. Every failure leaves unknown
// entries untouched. Retry only reuses the complete exact final capsule, never
// a staging orphan, and re-establishes durability before returning success.
func Prepare(ctx context.Context, expected Expectations, desired setupstore.Provider, workspace *setupstore.Root, deps FilesystemDependencies) (_ *Selection, publication Publication, err error) {
	// Detach all caller-owned pointers before any filesystem seam runs.
	desired.ProducerID = copyString(desired.ProducerID)
	desired.CatalogueDirectory = copyString(desired.CatalogueDirectory)
	if desired.CatalogueEvidence != nil {
		v := *desired.CatalogueEvidence
		desired.CatalogueEvidence = &v
	}
	desired.RootID = copyString(desired.RootID)
	if workspace != nil {
		v := *workspace
		workspace = &v
	}
	if desired.Mode == setupstore.ModeNone {
		if expected.ProducerID != "" || desired.ProducerID != nil || desired.CatalogueDirectory != nil || desired.CatalogueEvidence != nil || desired.RootID != nil {
			return nil, publication, ErrRefused
		}
		return nil, publication, nil
	}
	running, err := desiredRunning(expected, desired, workspace)
	if err != nil {
		return nil, publication, err
	}
	deps, err = native(deps)
	if err != nil {
		return nil, publication, err
	}
	fault := func(name string) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if deps.Fault != nil && deps.Fault(name) != nil {
			return ErrPublication
		}
		return nil
	}
	state, err := root(ctx, deps.Reader, expected.StateDirectory)
	if err != nil {
		return nil, publication, err
	}
	defer state.Close()
	stateID, err := protect(state, true)
	if err != nil {
		return nil, publication, err
	}
	// Check a path against the actual retained parent before every write boundary.
	bound := func(d platform.ProviderDirectory, p string, want platform.DirectoryIdentity) error {
		i, e := protect(d, true)
		if e != nil || !sameIdentity(i, want) {
			return ErrRefused
		}
		h, e := root(ctx, deps.Reader, p)
		if e != nil {
			return e
		}
		defer h.Close()
		i, e = protect(h, true)
		if e != nil || !sameIdentity(i, want) {
			return ErrRefused
		}
		return nil
	}
	_, o := state.EntryInfo("catalogue-providers")
	if o == platform.Gone {
		if err = bound(state, expected.StateDirectory, stateID); err != nil {
			return nil, publication, err
		}
		if err = fault("parent:mkdir"); err != nil {
			return nil, publication, err
		}
		if state.MkdirExclusive("catalogue-providers") != platform.Found {
			return nil, publication, ErrPublication
		}
		publication.Retained = true
		if err = fault("state:sync"); err != nil {
			publication.Uncertain = true
			return nil, publication, ErrUncertain
		}
		if state.Sync() != platform.Found {
			publication.Uncertain = true
			return nil, publication, ErrUncertain
		}
	} else if o != platform.Found {
		return nil, publication, ErrRefused
	}
	parent, err := child(state, "catalogue-providers")
	if err != nil {
		return nil, publication, err
	}
	defer parent.Close()
	parentID, err := protect(parent, true)
	if err != nil {
		return nil, publication, err
	}
	parentPath := filepath.Join(expected.StateDirectory, "catalogue-providers")
	check := func() error {
		if e := bound(state, expected.StateDirectory, stateID); e != nil {
			return e
		}
		return bound(parent, parentPath, parentID)
	}
	if err = check(); err != nil {
		return nil, publication, err
	}
	_, o = parent.EntryInfo(expected.ProducerID)
	if o == platform.Found {
		selection, e := OpenSelection(ctx, expected, running, deps)
		if e != nil {
			return nil, publication, e
		}
		if !matches(selection.Registration(), desired, workspace) {
			selection.Close()
			return nil, publication, ErrRefused
		}
		// Sync all required boundaries even after a previous uncertain publication.
		e = selection.durable(ctx, fault)
		if e == nil {
			e = check()
		}
		if e == nil {
			e = selection.Revalidate(ctx)
		}
		if e != nil {
			selection.Close()
			publication.Retained = true
			publication.Uncertain = true
			return nil, publication, ErrUncertain
		}
		publication.Reused = true
		publication.Retained = false
		return selection, publication, nil
	}
	if o != platform.Gone {
		return nil, publication, ErrRefused
	}
	var nonce [16]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return nil, publication, ErrPublication
	}
	stageName := ".prepare-" + hex.EncodeToString(nonce[:])
	if err = fault("stage:mkdir"); err != nil {
		return nil, publication, err
	}
	if parent.MkdirExclusive(stageName) != platform.Found {
		return nil, publication, ErrPublication
	}
	publication.Retained = true
	stage, err := child(parent, stageName)
	if err != nil {
		return nil, publication, err
	}
	defer stage.Close()
	stageID, err := protect(stage, true)
	if err != nil {
		return nil, publication, err
	}
	stagePath := filepath.Join(parentPath, stageName)
	checkStage := func() error {
		if e := check(); e != nil {
			return e
		}
		return bound(stage, stagePath, stageID)
	}
	r := Registration{Schema: Schema, HostID: expected.HostID, ProducerID: expected.ProducerID, Mode: desired.Mode, StateDirectory: expected.StateDirectory, CatalogueDirectory: running.CatalogueDirectory}
	var catalogue platform.ProviderDirectory
	if r.Mode == setupstore.ModeBundled {
		held, e := root(ctx, deps.Reader, workspace.Path)
		if e != nil {
			return nil, publication, e
		}
		defer held.Close()
		i, e := protect(held, false)
		if e != nil || identityEvidence(i) != workspace.Evidence {
			return nil, publication, ErrRefused
		}
		r.RootID, r.WorkspaceRoot, r.RootEvidence = &workspace.RootID, &workspace.Path, &workspace.Evidence
		if err = checkStage(); err != nil {
			return nil, publication, err
		}
		if err = fault("catalogue:mkdir"); err != nil {
			return nil, publication, err
		}
		if stage.MkdirExclusive("catalogue") != platform.Found {
			return nil, publication, ErrPublication
		}
		catalogue, err = child(stage, "catalogue")
		if err != nil {
			return nil, publication, err
		}
		defer catalogue.Close()
		i, err = protect(catalogue, true)
		if err != nil {
			return nil, publication, err
		}
		r.CatalogueEvidence = identityEvidence(i)
	} else {
		r.CatalogueEvidence = *desired.CatalogueEvidence
	}
	// Validate external/root identities before publishing. External is never written.
	target := r.CatalogueDirectory
	want := r.CatalogueEvidence
	if r.Mode == setupstore.ModeBundled {
		target = *r.WorkspaceRoot
		want = *r.RootEvidence
	}
	source, err := root(ctx, deps.Reader, target)
	if err != nil {
		return nil, publication, err
	}
	defer source.Close()
	i, err := protect(source, false)
	if err != nil || identityEvidence(i) != want {
		return nil, publication, ErrRefused
	}
	data, err := Encode(r)
	if err != nil {
		return nil, publication, ErrRefused
	}
	if err = checkStage(); err != nil {
		return nil, publication, err
	}
	if err = fault("registration:create"); err != nil {
		return nil, publication, err
	}
	file, o := stage.CreateExclusive("registration.json")
	if o != platform.Found {
		return nil, publication, ErrPublication
	}

	defer file.Close()
	entry, eo := stage.EntryInfo("registration.json")
	if eo != platform.Found {
		return nil, publication, ErrRefused
	}
	fileID, ok := entry.Sys().(platform.DirectoryIdentity)
	if !ok || stage.VerifyFile("registration.json", fileID, file) != platform.Found {
		return nil, publication, ErrRefused
	}
	verifyStage := func() error {
		if e := checkStage(); e != nil {
			return e
		}
		if !capsuleNames(ctx, stage, r.Mode) || stage.VerifyFile("registration.json", fileID, file) != platform.Found || stage.ProtectedFile(file) != platform.Found {
			return ErrRefused
		}
		accepted, e := readHeld(file)
		if e != nil || !bytes.Equal(accepted, data) {
			return ErrRefused
		}
		sourceNow, e := root(ctx, deps.Reader, target)
		if e != nil {
			return e
		}
		defer sourceNow.Close()
		actual, e := protect(sourceNow, false)
		if e != nil || identityEvidence(actual) != want {
			return ErrRefused
		}
		if catalogue != nil {
			actual, e = protect(catalogue, true)
			if e != nil || identityEvidence(actual) != r.CatalogueEvidence {
				return ErrRefused
			}
			current, e := child(stage, "catalogue")
			if e != nil {
				return e
			}
			defer current.Close()
			actual, e = protect(current, true)
			if e != nil || identityEvidence(actual) != r.CatalogueEvidence {
				return ErrRefused
			}
			contents, o := current.Entries(ctx, 1)
			if o != platform.Found || len(contents) != 0 {
				return ErrRefused
			}
		}
		return checkStage()
	}
	if stage.ProtectedFile(file) != platform.Found {
		return nil, publication, ErrRefused
	}
	if err = fault("registration:write"); err != nil {
		return nil, publication, err
	}
	if n, e := file.Write(data); e != nil || n != len(data) {
		return nil, publication, ErrPublication
	}
	if err = fault("registration:sync"); err != nil {
		return nil, publication, err
	}
	if file.Sync() != nil {
		return nil, publication, ErrPublication
	}
	if catalogue != nil {
		if err = fault("catalogue:sync"); err != nil {
			return nil, publication, err
		}
		if catalogue.Sync() != platform.Found {
			return nil, publication, ErrPublication
		}
	}
	if err = fault("stage:sync"); err != nil {
		return nil, publication, err
	}
	if stage.Sync() != platform.Found {
		return nil, publication, ErrPublication
	}
	if err = checkStage(); err != nil {
		return nil, publication, err
	}
	if err = fault("publish"); err != nil {
		return nil, publication, err
	}
	if err = verifyStage(); err != nil {
		return nil, publication, err
	}
	if parent.PublishNoReplace(stageName, expected.ProducerID) != platform.Found {
		return nil, publication, ErrPublication
	}
	if err = fault("parent:sync"); err != nil {
		publication.Uncertain = true
		return nil, publication, ErrUncertain
	}
	if parent.Sync() != platform.Found {
		publication.Uncertain = true
		return nil, publication, ErrUncertain
	}
	if err = check(); err != nil {
		publication.Uncertain = true
		return nil, publication, ErrUncertain
	}

	if err = fault("state:sync"); err != nil {
		publication.Uncertain = true
		return nil, publication, ErrUncertain
	}
	if state.Sync() != platform.Found {
		publication.Uncertain = true
		return nil, publication, ErrUncertain
	}
	selection, err := OpenSelection(ctx, expected, running, deps)
	if err != nil {
		publication.Uncertain = true
		return nil, publication, ErrUncertain
	}
	final := selection.bindings[2].identity
	if !sameIdentity(final, stageID) || !bytes.Equal(selection.data, data) {
		selection.Close()
		publication.Uncertain = true
		return nil, publication, ErrUncertain
	}
	publication.Fresh = true
	publication.Retained = false
	return selection, publication, nil
}
func (s *Selection) durable(ctx context.Context, fault func(string) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.revalidate(ctx); err != nil {
		return err
	}
	if err := fault("registration:sync"); err != nil {
		return err
	}
	if s.file.Sync() != nil {
		return ErrPublication
	}
	if s.registration.Mode == setupstore.ModeBundled {
		if err := fault("catalogue:sync"); err != nil {
			return err
		}
		if s.bindings[3].dir.Sync() != platform.Found {
			return ErrPublication
		}
	}
	for _, v := range []struct {
		index int
		name  string
	}{{2, "stage:sync"}, {1, "parent:sync"}, {0, "state:sync"}} {
		if err := fault(v.name); err != nil {
			return err
		}
		if s.bindings[v.index].dir.Sync() != platform.Found {
			return ErrPublication
		}
	}
	return s.revalidate(ctx)
}

func copyString(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
func capsuleNames(ctx context.Context, d platform.ProviderDirectory, mode string) bool {
	entries, o := d.Entries(ctx, 2)
	if o != platform.Found || (mode == setupstore.ModeBundled && len(entries) != 2) || (mode == setupstore.ModeExternal && len(entries) != 1) {
		return false
	}
	for _, e := range entries {
		if e.Name() != "registration.json" && (mode != setupstore.ModeBundled || e.Name() != "catalogue") {
			return false
		}
	}
	return true
}
