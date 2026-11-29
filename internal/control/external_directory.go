//go:build unix

package control

import (
	"context"
	"slices"
	"sort"
	"strings"

	"github.com/jochenrieger/aid/internal/platform"
)

// Descendant working directories of an external command Stop (plan 027).
// The leaf may work in the canonical project root or in a directory strictly
// below it within the same ownership boundary. Containment is proven
// component by component from an open root, never from a string prefix or
// a resolved path: every step is a no-follow metadata read relative to the
// directory opened before it, the open itself never follows a link, and
// the directory opened next must be the one just read. Below the root a .git or PROJECT.yml entry, or another
// canonical root of the catalogue, is the boundary of another owner. Marker
// entries are read as metadata only; nothing is listed or scanned.

// maxDescendantDirectories bounds the components between the root and the
// working directory. The absolute-path bound of cleanAbsolute applies too.
const maxDescendantDirectories = 32

// Reasons of a descendant working directory that is not proven.
const (
	externalDirectoryUnverified = "external-directory-unverified"
	externalDirectoryBoundary   = "external-directory-boundary"
)

// ownerMarkers are the entries that make a directory below the root the
// root of another owner.
var ownerMarkers = []string{".git", manifestName}

// directoryWalker reads the identity chain from root through every name in
// order. The chain holds the root first and one identity per name; a reason
// means that no chain is proven.
type directoryWalker func(ctx context.Context, root string, names []string) ([]fileIdentity, string)

// descendantNames returns the components of cwd below root: none for the
// root itself. ok is false unless both are clean absolute paths, cwd is the
// root or strictly below it, and every component is a plain name within the
// bound.
func descendantNames(root, cwd string) (names []string, ok bool) {
	if !cleanAbsolute(root) || root == "/" || !cleanAbsolute(cwd) {
		return nil, false
	}
	if cwd == root {
		return nil, true
	}
	if !strings.HasPrefix(cwd, root+"/") {
		return nil, false
	}
	names = strings.Split(cwd[len(root)+1:], "/")
	if len(names) > maxDescendantDirectories {
		return nil, false
	}
	for _, name := range names {
		if name == "" || name == "." || name == ".." {
			return nil, false
		}
	}
	return names, true
}

// nestedRoots returns the catalogue roots strictly below root, sorted and
// without repeats.
func nestedRoots(root string, roots []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, candidate := range roots {
		if candidate != root && within(root, candidate) && !seen[candidate] {
			seen[candidate] = true
			out = append(out, candidate)
		}
	}
	sort.Strings(out)
	return out
}

// boundaryOnPath reports whether a catalogue root is one of the directories
// from below root down to and including the working directory.
func boundaryOnPath(root string, names []string, boundaries []string) bool {
	if len(names) == 0 || len(boundaries) == 0 {
		return false
	}
	set := map[string]bool{}
	for _, boundary := range boundaries {
		set[boundary] = true
	}
	path := root
	for _, name := range names {
		path += "/" + name
		if set[path] {
			return true
		}
	}
	return false
}

// systemDirectories is the native reader of walkDirectories; nil where
// this build has none, and then no walk is proven.
var systemDirectories, _ = platform.SystemDirectoryReader()

// walkDirectories is the system directoryWalker.
func walkDirectories(ctx context.Context, root string, names []string) ([]fileIdentity, string) {
	return walkDirectoriesWith(ctx, systemDirectories, root, names)
}

// walkDirectoriesWith opens the root from the file system root, every
// component without following a link, then for each name reads the entry
// without following it, requires a directory on the root's device, opens
// it relative to the directory before, again never through a link, and
// requires the opened directory to be the entry it read. A link put in
// place of a directory between the read and the open fails the open, even
// where it names the same directory. Each directory below the root must
// hold no owner marker. Every opened directory is closed before it
// returns; ctx is checked before every read and open.
func walkDirectoriesWith(ctx context.Context, reader platform.DirectoryReader, root string, names []string) ([]fileIdentity, string) {
	if reader == nil || len(names) == 0 || len(names) > maxDescendantDirectories {
		return nil, externalDirectoryUnverified
	}
	if ctx.Err() != nil {
		return nil, externalCanceled
	}
	current, outcome := reader.OpenRoot(ctx, root)
	if ctx.Err() != nil {
		if current != nil {
			current.Close()
		}
		return nil, externalCanceled
	}
	if outcome != platform.Found || current == nil {
		return nil, externalDirectoryUnverified
	}
	defer func() { current.Close() }()
	info, outcome := current.Stat()
	top, ok := directoryIdentity(info, outcome)
	if !ok {
		return nil, externalDirectoryUnverified
	}
	chain := []fileIdentity{top}
	for _, name := range names {
		if ctx.Err() != nil {
			return nil, externalCanceled
		}
		entry, outcome := current.Lstat(name)
		id, ok := directoryIdentity(entry, outcome)
		if !ok || id.Device != top.Device {
			return nil, externalDirectoryUnverified
		}
		if ctx.Err() != nil {
			return nil, externalCanceled
		}
		next, outcome := current.OpenChild(name)
		if outcome != platform.Found || next == nil {
			return nil, externalDirectoryUnverified
		}
		current.Close()
		current = next
		if ctx.Err() != nil {
			return nil, externalCanceled
		}
		opened, outcome := current.Stat()
		if again, ok := directoryIdentity(opened, outcome); !ok || again != id {
			return nil, externalDirectoryUnverified
		}
		for _, marker := range ownerMarkers {
			if ctx.Err() != nil {
				return nil, externalCanceled
			}
			switch _, outcome := current.Lstat(marker); outcome {
			case platform.Found:
				return nil, externalDirectoryBoundary
			case platform.Gone:
			default:
				return nil, externalDirectoryUnverified
			}
		}
		chain = append(chain, id)
	}
	if ctx.Err() != nil {
		return nil, externalCanceled
	}
	return chain, ""
}

// directoryIdentity is the identity of a directory entry read without a
// failure.
func directoryIdentity(entry platform.DirectoryEntry, outcome platform.Outcome) (fileIdentity, bool) {
	if outcome != platform.Found || !entry.Directory || entry.Inode == 0 {
		return fileIdentity{}, false
	}
	return fileIdentity{Device: entry.Device, Inode: entry.Inode}, true
}

func equalChain(a, b []fileIdentity) bool {
	return slices.Equal(a, b)
}

// directories proves the working directory of an inspected process against
// the root: for the root itself its identity, below it the walked chain,
// free of the given catalogue roots, from the root's identity to the
// process's working directory. It returns the chain.
func (x *externalCommands) directories(ctx context.Context, root string, rootID fileIdentity, cwd []byte, cwdID fileIdentity, boundaries []string) ([]fileIdentity, string) {
	names, ok := descendantNames(root, string(cwd))
	switch {
	case !ok:
		return nil, externalProcessRoot
	case len(names) == 0:
		if cwdID != rootID {
			return nil, externalProcessRoot
		}
		return []fileIdentity{rootID}, ""
	case boundaryOnPath(root, names, boundaries):
		return nil, externalDirectoryBoundary
	}
	walk := x.walk
	if walk == nil {
		return nil, externalDirectoryUnverified
	}
	chain, reason := walk(ctx, root, names)
	switch {
	case ctx.Err() != nil:
		return nil, externalCanceled
	case reason != "":
		return nil, reason
	case len(chain) != len(names)+1 || chain[0] != rootID || chain[len(chain)-1] != cwdID:
		return nil, externalDirectoryUnverified
	}
	return chain, ""
}
