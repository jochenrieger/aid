//go:build !windows

package catalogueworker

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"

	catalogue "github.com/jochenrieger/aid/internal/catalogue"
	"github.com/jochenrieger/aid/internal/platform"
)

// This typed indication is consumer evidence, not the owner's private error.
// No oversized fabricated entries or error-text matching crosses that boundary.
type discoveryBudgetError struct{}

func (*discoveryBudgetError) Error() string { return "Discovery directory budget exceeded." }

var errDiscoveryBudget = &discoveryBudgetError{}

func (f *confinedFS) identityError() error {
	f.mu.Lock()
	f.failure = ErrIdentity
	f.mu.Unlock()
	if f.onIdentity != nil {
		f.onIdentity()
	}
	return ErrIdentity
}
func (f *confinedFS) budgetError() error {
	f.mu.Lock()
	if f.failure == nil {
		f.failure = errDiscoveryBudget
	}
	f.mu.Unlock()
	return errDiscoveryBudget
}
func (f *confinedFS) issue() error { f.mu.Lock(); defer f.mu.Unlock(); return f.failure }
func sameIdentity(a, b platform.DirectoryIdentity) bool {
	return a.Device == b.Device && a.Inode == b.Inode && a.Birth.Equal(b.Birth)
}
func infoIdentity(i fs.FileInfo) (platform.DirectoryIdentity, bool) {
	if i == nil {
		return platform.DirectoryIdentity{}, false
	}
	v, ok := i.Sys().(platform.DirectoryIdentity)
	return v, ok
}
func (f *confinedFS) remember(p string, i platform.DirectoryIdentity) error {
	f.mu.Lock()
	if f.seen == nil {
		f.seen = make(map[string]platform.DirectoryIdentity)
	}
	if old, ok := f.seen[p]; ok && !sameIdentity(old, i) {
		f.failure = ErrIdentity
		f.mu.Unlock()
		if f.onIdentity != nil {
			f.onIdentity()
		}
		return ErrIdentity
	}
	f.seen[p] = i
	f.mu.Unlock()
	return nil
}

// A binding is immutable and contains no stale directory descriptor. Every
// operation obtains fresh no-follow handles from the registered root, comparing
// every descendant with the lineage captured when the binding was made.
type directoryBinding struct {
	f    *confinedFS
	root RootSpec
	path string
	ids  []platform.DirectoryIdentity
}

func (f *confinedFS) bindRootFor(rt RootSpec) (directoryBinding, error) {
	h, err := f.openRoot(rt)
	if err != nil {
		return directoryBinding{}, err
	}
	defer h.Close()
	i, o := h.Identity()
	if o != platform.Found {
		return directoryBinding{}, f.identityError()
	}
	b := directoryBinding{f: f, root: rt, path: rt.Path, ids: []platform.DirectoryIdentity{i}}
	if err = f.remember(b.path, i); err != nil {
		return directoryBinding{}, err
	}
	return b, nil
}
func (f *confinedFS) bindRoot() (directoryBinding, error) {
	return f.bindRootFor(f.primaryRoot())
}
func (b directoryBinding) open() (platform.CatalogueDirectory, error) {
	h, err := b.f.openRoot(b.root)
	if err != nil {
		return nil, err
	}
	fail := func() (platform.CatalogueDirectory, error) { h.Close(); return nil, b.f.identityError() }
	i, o := h.Identity()
	if o != platform.Found || !sameIdentity(i, b.ids[0]) {
		return fail()
	}
	rel, err := filepath.Rel(b.root.Path, b.path)
	if err != nil || !within(b.root.Path, b.path) {
		return fail()
	}
	var parts []string
	if rel != "." {
		parts = strings.Split(rel, "/")
	}
	if len(parts)+1 != len(b.ids) {
		return fail()
	}
	for n, name := range parts {
		if b.f.ctx.Err() != nil {
			h.Close()
			return nil, b.f.ctx.Err()
		}
		d, o := h.OpenChild(name)
		if o != platform.Found {
			return fail()
		}
		h.Close()
		var ok bool
		h, ok = d.(platform.CatalogueDirectory)
		if !ok {
			d.Close()
			return nil, ErrUnsupported
		}
		i, o = h.Identity()
		if o != platform.Found || !i.Local || i.Device != b.root.Evidence.Device || !sameIdentity(i, b.ids[n+1]) {
			return fail()
		}
	}
	return h, nil
}
func (b directoryBinding) check() error {
	h, err := b.open()
	if err == nil {
		h.Close()
	}
	return err
}
func (b directoryBinding) entry(name string) (fs.FileInfo, error) {
	h, err := b.open()
	if err != nil {
		return nil, err
	}
	defer h.Close()
	info, o := h.EntryInfo(name)
	if err = b.check(); err != nil {
		return nil, err
	}
	if o != platform.Found {
		return nil, outcome(o)
	}
	return info, nil
}
func (b directoryBinding) child(name string, want fs.FileInfo) (directoryBinding, error) {
	h, err := b.open()
	if err != nil {
		return directoryBinding{}, err
	}
	defer h.Close()
	expected, ok := infoIdentity(want)
	if !ok || !want.IsDir() {
		return directoryBinding{}, b.f.identityError()
	}
	d, o := h.OpenChild(name)
	if o != platform.Found {
		return directoryBinding{}, b.f.identityError()
	}
	defer d.Close()
	child, ok := d.(platform.CatalogueDirectory)
	if !ok {
		return directoryBinding{}, ErrUnsupported
	}
	i, o := child.Identity()
	if o != platform.Found || !i.Local || i.Device != b.root.Evidence.Device || !sameIdentity(i, expected) {
		return directoryBinding{}, b.f.identityError()
	}
	next := directoryBinding{f: b.f, root: b.root, path: filepath.Join(b.path, name), ids: append(append([]platform.DirectoryIdentity{}, b.ids...), i)}
	if err = next.check(); err != nil {
		return directoryBinding{}, err
	}
	if err = b.f.remember(next.path, i); err != nil {
		return directoryBinding{}, err
	}
	return next, nil
}
func (b directoryBinding) matches(h platform.CatalogueDirectory, name string, want fs.FileInfo) bool {
	expected, ok := infoIdentity(want)
	if !ok {
		return false
	}
	now, o := h.EntryInfo(name)
	got, ok := infoIdentity(now)
	return o == platform.Found && ok && now.Mode().Type() == want.Mode().Type() && sameIdentity(expected, got)
}
func (b directoryBinding) link(name string, want fs.FileInfo) (string, error) {
	h, err := b.open()
	if err != nil {
		return "", err
	}
	defer h.Close()
	if !b.matches(h, name, want) {
		return "", b.f.identityError()
	}
	if err = b.check(); err != nil {
		return "", err
	}
	target, o := h.Readlink(name)
	if err = b.check(); err != nil {
		return "", err
	}
	if !b.matches(h, name, want) {
		return "", b.f.identityError()
	}
	if err = b.check(); err != nil {
		return "", err
	}
	if o != platform.Found {
		return "", outcome(o)
	}
	return target, nil
}
func (b directoryBinding) file(name string, want fs.FileInfo) (*checkedFile, error) {
	h, err := b.open()
	if err != nil {
		return nil, err
	}
	defer h.Close()
	identity, ok := infoIdentity(want)
	if !ok || !b.matches(h, name, want) {
		return nil, b.f.identityError()
	}
	if err = b.check(); err != nil {
		return nil, err
	}
	file, o := h.OpenRegular(name)
	if o != platform.Found {
		if !b.matches(h, name, want) {
			return nil, b.f.identityError()
		}
		return nil, outcome(o)
	}
	if h.VerifyFile(name, identity, file) != platform.Found {
		file.Close()
		return nil, b.f.identityError()
	}
	initial, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, ErrCollection
	}
	checked := &checkedFile{File: file, binding: b, name: name, identity: identity, initial: initial}
	if err = checked.check(); err != nil {
		file.Close()
		return nil, err
	}
	return checked, nil
}
func (b directoryBinding) entries(ctx context.Context) ([]fs.DirEntry, error) {
	h, err := b.open()
	if err != nil {
		return nil, err
	}
	defer h.Close()
	entries, o := h.Entries(ctx, catalogue.DirectoryEntryLimit)
	err = b.check()
	// Preserve real resource evidence even if post-operation proof is
	// cancelled. Positive identity evidence always takes precedence.
	if o == platform.Limited {
		b.f.budgetError()
	}
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if o == platform.Limited {
		return nil, errDiscoveryBudget
	}
	if o != platform.Found {
		return nil, outcome(o)
	}
	return entries, nil
}

// Identity drift takes precedence over a budget indication. The adapter uses
// the owner's pure previous validation and base projection, then supplies only
// the truthful closed failure category and message. Partial engine data is not
// retained. A cancelled validation cannot perform source filesystem access.
func (f *confinedFS) retainedFailure(e Engine, previous catalogue.Object) (catalogue.Result, error, bool) {
	issue := f.issue()
	if issue == nil {
		return catalogue.Result{}, nil, false
	}
	code := "discovery-budget"
	failureErr := ErrCollection
	if errors.Is(issue, ErrIdentity) {
		code = "source-containment"
		failureErr = ErrIdentity
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, _ := e.CaptureFailure(ctx, f.cfg.WorkspaceRoot, previous, "collection-failed")
	if result.Failure != nil && result.Failure.Code == "request-invalid" {
		return result, ErrOwnership, true
	}
	result.Failure = safeFailure(&catalogue.Failure{Code: code})
	return result, failureErr, true
}
