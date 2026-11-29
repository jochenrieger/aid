package catalogue

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

// FileSystem is read-only. Consumers authorize the root; no method publishes state.
// Open must be nonblocking for nonregular files. OSFileSystem provides that contract.
type FileSystem interface {
	Open(string) (File, error)
	Stat(string) (fs.FileInfo, error)
	Lstat(string) (fs.FileInfo, error)
	ReadDir(context.Context, string) ([]fs.DirEntry, error)
	Readlink(string) (string, error)
}
type File interface {
	io.Reader
	io.Closer
	Stat() (fs.FileInfo, error)
}
type OSFileSystem struct{}

func (OSFileSystem) Open(p string) (File, error) {
	fd, e := syscall.Open(p, syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if e != nil {
		return nil, e
	}
	return os.NewFile(uintptr(fd), p), nil
}
func (OSFileSystem) Stat(p string) (fs.FileInfo, error)  { return os.Stat(p) }
func (OSFileSystem) Lstat(p string) (fs.FileInfo, error) { return os.Lstat(p) }

// DirectoryEntryLimit is a native resource boundary, separate from the global
// directory traversal budget. Overflow never publishes partial discovery.
const DirectoryEntryLimit = 50000

var errDirectoryEntries = errors.New("directory entry budget exceeded")

type directoryReader interface {
	ReadDir(int) ([]fs.DirEntry, error)
	Close() error
}

func readDirectoryEntries(ctx context.Context, reader directoryReader, limit int) ([]fs.DirEntry, error) {
	defer reader.Close()
	out := []fs.DirEntry{}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		batch, err := reader.ReadDir(128)
		if cancel := ctx.Err(); cancel != nil {
			return nil, cancel
		}
		if len(batch)+len(out) > limit {
			return nil, errDirectoryEntries
		}
		out = append(out, batch...)
		if err != nil {
			if err != io.EOF {
				return nil, err
			}
			break
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name() < out[j].Name() })
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
func (OSFileSystem) ReadDir(ctx context.Context, p string) ([]fs.DirEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	fd, err := syscall.Open(p, syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC|syscall.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), p)
	return readDirectoryEntries(ctx, f, DirectoryEntryLimit)
}
func (OSFileSystem) Readlink(p string) (string, error) { return os.Readlink(p) }
func within(root, p string) bool {
	r, e := filepath.Rel(root, p)
	return e == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator)) && !filepath.IsAbs(r)
}
func (e *Engine) check(ctx context.Context) {
	if ctx.Err() != nil {
		fail("collection-failed")
	}
}

// resolve follows symlinks, including an existing prefix of a missing path, as
// Python Path.resolve(strict=False) does. Cycles and too many links are refused.
func (e *Engine) resolve(ctx context.Context, p string) (string, error) {
	if !filepath.IsAbs(p) {
		return "", errors.New("absolute path required")
	}
	parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
	out := "/"
	links := 0
	for len(parts) > 0 {
		e.check(ctx)
		s := parts[0]
		parts = parts[1:]
		if s == "." || s == "" {
			continue
		}
		if s == ".." {
			out = filepath.Dir(out)
			continue
		}
		next := filepath.Join(out, s)
		info, err := e.fs.Lstat(next)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				return "", err
			}
			out = next
			continue
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			links++
			if links > 40 {
				return "", errors.New("symlink limit")
			}
			target, err := e.fs.Readlink(next)
			if err != nil {
				return "", err
			}
			if filepath.IsAbs(target) {
				out = "/"
			}
			parts = append(strings.Split(target, "/"), parts...)
		} else {
			out = next
		}
	}
	return filepath.Clean(out), nil
}
func (e *Engine) isDir(p string) bool { i, err := e.fs.Stat(p); return err == nil && i.IsDir() }
func (e *Engine) isFile(p string) bool {
	i, err := e.fs.Stat(p)
	return err == nil && i.Mode().IsRegular()
}
func (e *Engine) exists(p string) bool { _, err := e.fs.Stat(p); return err == nil }
func (e *Engine) symlink(p string) bool {
	i, err := e.fs.Lstat(p)
	return err == nil && i.Mode()&fs.ModeSymlink != 0
}
func (e *Engine) read(ctx context.Context, p string, limit int) ([]byte, error) {
	e.check(ctx)
	f, err := e.fs.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, errors.New(filepath.Base(p) + ": source must be a regular file")
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(b) > limit {
		return nil, errors.New(filepath.Base(p) + ": exceeds byte limit")
	}
	e.check(ctx)
	return b, nil
}

func joinPath(base, child string) string {
	if filepath.IsAbs(child) {
		return child
	}
	return base + "/" + child
}
