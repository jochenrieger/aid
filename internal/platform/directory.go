package platform

import (
	"context"
	"strings"
)

// Directory handles for no-follow, descriptor-relative metadata walks. A
// handle is an open directory descriptor; every name below it is one plain
// component that is read or opened without following a symbolic link, so a
// link put in place of a directory fails instead of leading to the
// directory it names. Nothing is listed, read or written. The rules of what
// a walk proves belong to its caller.

// maxDirectoryPath and maxDirectoryComponents bound the absolute path that
// OpenRoot opens, and maxDirectoryName one component.
const (
	maxDirectoryPath       = 1024
	maxDirectoryComponents = 64
	maxDirectoryName       = 255
)

// DirectoryEntry is the metadata of one entry, read without following it.
type DirectoryEntry struct {
	Device    int64
	Inode     uint64
	Directory bool
}

// Directory is one open directory. Lstat reads an entry of it without
// following a link: Gone means that there is no such entry. OpenChild opens
// an entry that is a directory itself, never through a link. Stat reads the
// open directory. Close releases the descriptor; a closed handle answers
// Failed.
type Directory interface {
	Stat() (DirectoryEntry, Outcome)
	Lstat(name string) (DirectoryEntry, Outcome)
	OpenChild(name string) (Directory, Outcome)
	Close()
}

// DirectoryReader opens the directory at a clean absolute path, component by
// component from the file system root and without following a link in any
// of them. ctx is checked before every open.
type DirectoryReader interface {
	OpenRoot(ctx context.Context, path string) (Directory, Outcome)
}

// SystemDirectoryReader returns the native reader of this build, or nil and
// the reason when there is none. Without it no walk is proven.
func SystemDirectoryReader() (DirectoryReader, string) { return newDirectoryReader() }

// directoryName reports whether name is one plain component.
func directoryName(name string) bool {
	return name != "" && name != "." && name != ".." && len(name) <= maxDirectoryName &&
		!strings.ContainsAny(name, "/\x00")
}

// directoryComponents splits a clean absolute path into its components:
// none for the file system root.
func directoryComponents(path string) ([]string, bool) {
	if !strings.HasPrefix(path, "/") || len(path) > maxDirectoryPath {
		return nil, false
	}
	if path == "/" {
		return nil, true
	}
	names := strings.Split(path[1:], "/")
	if len(names) > maxDirectoryComponents {
		return nil, false
	}
	for _, name := range names {
		if !directoryName(name) {
			return nil, false
		}
	}
	return names, true
}

// openPath opens the file system root through open, then every component
// relative to the directory before it, closing each directory it leaves.
func openPath(ctx context.Context, path string, open func() (Directory, Outcome)) (Directory, Outcome) {
	names, ok := directoryComponents(path)
	if !ok {
		return nil, Failed
	}
	if ctx.Err() != nil {
		return nil, Failed
	}
	current, outcome := open()
	if outcome != Found {
		return nil, outcome
	}
	for _, name := range names {
		if ctx.Err() != nil {
			current.Close()
			return nil, Failed
		}
		next, outcome := current.OpenChild(name)
		current.Close()
		if outcome != Found {
			return nil, outcome
		}
		current = next
	}
	return current, Found
}
