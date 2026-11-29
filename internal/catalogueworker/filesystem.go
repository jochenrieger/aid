//go:build !windows

package catalogueworker

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	catalogue "github.com/jochenrieger/aid/internal/catalogue"
	"github.com/jochenrieger/aid/internal/pathmatch"
	"github.com/jochenrieger/aid/internal/platform"
	"github.com/jochenrieger/aid/internal/setupstore"
)

func outcome(o platform.Outcome) error {
	if o == platform.Gone {
		return fs.ErrNotExist
	}
	return ErrIdentity
}
func held(ctx context.Context, r platform.DirectoryReader, p string, want setupstore.Evidence) (platform.CatalogueDirectory, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	d, o := r.OpenRoot(ctx, p)
	if o != platform.Found {
		if o == platform.Failed && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, outcome(o)
	}
	h, ok := d.(platform.CatalogueDirectory)
	if !ok {
		d.Close()
		return nil, ErrUnsupported
	}
	i, o := h.Identity()
	if o != platform.Found || !i.Local || i.UID != uint32(os.Getuid()) || i.Perm&0022 != 0 || evidence(i) != want {
		h.Close()
		return nil, ErrIdentity
	}
	if ctx.Err() != nil {
		h.Close()
		return nil, ctx.Err()
	}
	return h, nil
}

// confinedFS holds per-attempt containment and resource evidence. It never
// opens source content by absolute path. Directory bindings contain immutable
// root-relative lineage; a moved handle alone cannot authorize any access.
// Absolute ancestor Lstat is directory metadata proof only.
type confinedFS struct {
	ctx               context.Context
	cfg               Config
	extraRoots        []RootSpec
	explicitConsent   map[string]setupstore.Evidence
	explicitAncestors map[string]bool
	reader            platform.DirectoryReader
	mu                sync.Mutex
	seen              map[string]platform.DirectoryIdentity
	failure           error
	onIdentity        func()
	terminal          func() error
}

func (f *confinedFS) primaryRoot() RootSpec {
	return RootSpec{RootID: f.cfg.RootID, Path: f.cfg.WorkspaceRoot, Evidence: f.cfg.RootEvidence}
}

func (f *confinedFS) allRoots() []RootSpec {
	out := make([]RootSpec, 0, 1+len(f.extraRoots))
	out = append(out, f.primaryRoot())
	out = append(out, f.extraRoots...)
	return out
}

func (f *confinedFS) rootFor(p string) (RootSpec, bool) {
	for _, rt := range f.allRoots() {
		if within(rt.Path, p) {
			return rt, true
		}
	}
	return RootSpec{}, false
}

func (f *confinedFS) openRoot(rt RootSpec) (platform.CatalogueDirectory, error) {
	if f.terminal != nil {
		if err := f.terminal(); err != nil {
			return nil, err
		}
	}
	if issue := f.issue(); issue != nil {
		return nil, issue
	}
	if f.ctx.Err() != nil {
		return nil, f.ctx.Err()
	}
	catalogue, err := held(f.ctx, f.reader, f.cfg.CatalogueDirectory, f.cfg.CatalogueEvidence)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return nil, f.identityError()
	}
	catalogue.Close()
	root, err := held(f.ctx, f.reader, rt.Path, rt.Evidence)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return nil, f.identityError()
	}
	return root, nil
}

func (f *confinedFS) root() (platform.CatalogueDirectory, error) {
	return f.openRoot(f.primaryRoot())
}
func (f *confinedFS) check() error {
	h, err := f.root()
	if err == nil {
		h.Close()
	}
	return err
}

// Relative and absolute inner links are permitted only when their cleaned
// targets stay inside the owning root and outside CloudStorage. A target is
// walked again from that registered root, never opened absolutely after proof.
func (f *confinedFS) walk(p string, follow bool) (directoryBinding, string, fs.FileInfo, error) {
	var empty directoryBinding
	if f.ctx.Err() != nil {
		return empty, "", nil, f.ctx.Err()
	}
	if !filepath.IsAbs(p) || len(p) > 4096 || cloud(p) {
		return empty, "", nil, ErrIdentity
	}
	p = filepath.Clean(p)
	rt, ok := f.rootFor(p)
	if !ok {
		return empty, "", nil, ErrIdentity
	}
	links := 0
restart:
	b, err := f.bindRootFor(rt)
	if err != nil {
		return empty, "", nil, err
	}
	rel, _ := pathmatch.Relative(rt.Path, p)
	if rel == "." {
		return b, "", directoryInfo{filepath.Base(p), b.ids[0]}, nil
	}
	parts := strings.Split(rel, "/")
	for n, name := range parts {
		info, err := b.entry(name)
		if err != nil {
			return empty, "", nil, err
		}
		final := n == len(parts)-1
		curPath := filepath.Join(b.path, name)
		if f.explicitAncestors[curPath] && (info.Mode()&fs.ModeSymlink != 0 || !info.IsDir()) {
			return empty, "", nil, fs.ErrNotExist
		}
		if wantEv, consented := f.explicitConsent[curPath]; consented {
			// Enforce recorded consent identity on the explicit folder and any
			// walk through it to its descendants; refuse symlinks and replaced dirs.
			if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
				return empty, "", nil, fs.ErrNotExist
			}
			checked, err := b.child(name, info)
			if err != nil {
				return empty, "", nil, fs.ErrNotExist
			}
			id := checked.ids[len(checked.ids)-1]
			if !id.Local || evidence(id) != wantEv {
				return empty, "", nil, fs.ErrNotExist
			}
			if final {
				return b, name, info, nil
			}
			b = checked
			continue
		}
		if info.Mode()&fs.ModeSymlink != 0 && (!final || follow) {
			links++
			if links > 40 {
				return empty, "", nil, ErrIdentity
			}
			target, err := b.link(name, info)
			if err != nil {
				return empty, "", nil, err
			}
			if !filepath.IsAbs(target) {
				target = filepath.Join(b.path, target)
			}
			target = filepath.Clean(target)
			if !within(rt.Path, target) || cloud(target) {
				return empty, "", nil, ErrIdentity
			}
			p = filepath.Join(append([]string{target}, parts[n+1:]...)...)
			goto restart
		}
		if final {
			return b, name, info, nil
		}
		b, err = b.child(name, info)
		if err != nil {
			return empty, "", nil, err
		}
	}
	panic("unreachable")
}
func (f *confinedFS) rootInfo(p string) (platform.CatalogueDirectory, string, fs.FileInfo, error) {
	d, o := f.reader.OpenRoot(f.ctx, p)
	if o != platform.Found {
		return nil, "", nil, outcome(o)
	}
	h, ok := d.(platform.CatalogueDirectory)
	if !ok {
		d.Close()
		return nil, "", nil, ErrUnsupported
	}
	i, o := h.Identity()
	if o != platform.Found {
		h.Close()
		return nil, "", nil, outcome(o)
	}
	for _, rt := range f.allRoots() {
		if p == rt.Path && (!i.Local || evidence(i) != rt.Evidence) {
			h.Close()
			return nil, "", nil, ErrIdentity
		}
	}
	return h, "", directoryInfo{filepath.Base(p), i}, nil
}

type directoryInfo struct {
	name     string
	identity platform.DirectoryIdentity
}

func (i directoryInfo) Name() string       { return i.name }
func (i directoryInfo) Size() int64        { return 0 }
func (i directoryInfo) Mode() fs.FileMode  { return fs.ModeDir | fs.FileMode(i.identity.Perm&0777) }
func (i directoryInfo) ModTime() time.Time { return i.identity.Birth }
func (i directoryInfo) IsDir() bool        { return true }
func (i directoryInfo) Sys() any           { return i.identity }

func (f *confinedFS) isStrictRootAncestor(p string) bool {
	if cloud(p) || !filepath.IsAbs(p) || filepath.Clean(p) != p {
		return false
	}
	for _, rt := range f.allRoots() {
		if p != rt.Path && within(p, rt.Path) {
			return true
		}
	}
	return false
}

func (f *confinedFS) Lstat(p string) (fs.FileInfo, error) {
	if f.isStrictRootAncestor(p) {
		if err := f.check(); err != nil {
			return nil, err
		}
		h, _, info, err := f.rootInfo(p)
		if err != nil {
			return nil, err
		}
		h.Close()
		if err = f.check(); err != nil {
			return nil, err
		}
		return info, nil
	}
	_, _, info, err := f.walk(p, false)
	return info, err
}
func (f *confinedFS) Stat(p string) (fs.FileInfo, error) {
	b, n, i, err := f.walk(p, true)
	if err != nil {
		return nil, err
	}
	if i.IsDir() && n != "" {
		child, err := b.child(n, i)
		if err != nil {
			return nil, err
		}
		return directoryInfo{n, child.ids[len(child.ids)-1]}, nil
	}
	if i.Mode().IsRegular() {
		file, err := b.file(n, i)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		return file.Stat()
	}
	return i, nil
}
func (f *confinedFS) Readlink(p string) (string, error) {
	b, n, i, err := f.walk(p, false)
	if err != nil {
		return "", err
	}
	if i.Mode()&fs.ModeSymlink == 0 {
		return "", ErrIdentity
	}
	target, err := b.link(n, i)
	if err != nil {
		return "", err
	}
	resolved := target
	if !filepath.IsAbs(resolved) {
		resolved = filepath.Join(b.path, target)
	}
	resolved = filepath.Clean(resolved)
	if !within(b.root.Path, resolved) || cloud(resolved) {
		return "", ErrIdentity
	}
	return target, nil
}
func (f *confinedFS) Open(p string) (catalogue.File, error) {
	b, n, i, err := f.walk(p, true)
	if err != nil {
		return nil, err
	}
	if !i.Mode().IsRegular() {
		return nil, ErrIdentity
	}
	file, err := b.file(n, i)
	if err != nil {
		return nil, err
	}
	return file, nil
}

// Bytes stay private until post-read lineage and immutable file checks succeed.
// The initial native FileInfo is never replaced with a later observation.
type checkedFile struct {
	*os.File
	binding  directoryBinding
	name     string
	identity platform.DirectoryIdentity
	initial  fs.FileInfo
}

func (f *checkedFile) check() error {
	h, err := f.binding.open()
	if err != nil {
		return err
	}
	defer h.Close()
	if h.VerifyFile(f.name, f.identity, f.File) != platform.Found {
		return f.binding.f.identityError()
	}
	now, err := f.File.Stat()
	if err != nil || !os.SameFile(f.initial, now) {
		return f.binding.f.identityError()
	}
	return f.binding.check()
}
func (f *checkedFile) Stat() (fs.FileInfo, error) {
	if err := f.check(); err != nil {
		return nil, err
	}
	info, err := f.File.Stat()
	if err != nil {
		return nil, ErrCollection
	}
	if !os.SameFile(f.initial, info) {
		return nil, f.binding.f.identityError()
	}
	if err = f.check(); err != nil {
		return nil, err
	}
	return info, nil
}
func (f *checkedFile) Read(p []byte) (int, error) {
	if err := f.check(); err != nil {
		return 0, err
	}
	if len(p) == 0 {
		return 0, nil
	}
	buf := make([]byte, min(len(p), 32*1024))
	n, err := f.File.Read(buf)
	if check := f.check(); check != nil {
		return 0, check
	}
	if err != nil && err != io.EOF {
		return 0, ErrCollection
	}
	copy(p, buf[:n])
	return n, err
}
func (f *confinedFS) ReadDir(ctx context.Context, p string) ([]fs.DirEntry, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	b, n, i, err := f.walk(p, true)
	if err != nil {
		return nil, err
	}
	if !i.IsDir() {
		return nil, ErrIdentity
	}
	if n != "" {
		b, err = b.child(n, i)
		if err != nil {
			return nil, err
		}
	}
	return b.entries(ctx)
}

var _ catalogue.FileSystem = (*confinedFS)(nil)
