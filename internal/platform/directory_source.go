package platform

import (
	"context"
	"io"
	"io/fs"
	"os"
	"time"
)

// SourceDirectory is a Directory whose own regular files can be read and
// whose names can be listed, within a caller's bound. ReadFile opens one
// plain component relative to the directory without following a link and
// without blocking, and reads it only when the opened file is a regular
// file: a link, a FIFO, a device or a directory in its place fails the
// open itself, also where a link names the same file. Gone means that
// there is no such entry; Limited that the file is larger than limit.
// Names lists the directory once: Limited means more than limit names.
// A native reader's directories implement it where this build can; a
// caller without it proves nothing.
type SourceDirectory interface {
	Directory
	ReadFile(name string, limit int64) ([]byte, Outcome)
	Names(limit int) ([]string, Outcome)
}

// DirectoryIdentity carries device/inode/birth identity and policy metadata.
// Identity fills it from fstat/fstatfs on a held handle. EntryInfo's no-follow
// metadata leaves Local false until an opened object proves its filesystem.
// Local means a local APFS/HFS volume, never a path-based filesystem guess.
type DirectoryIdentity struct {
	Device uint64
	Inode  uint64
	Birth  time.Time
	UID    uint32
	Perm   uint32
	Local  bool
}

// LinkCountInfo is implemented by FileInfo values returned from EntryInfo
// when the native bridge reports hardlink counts.
type LinkCountInfo interface {
	Links() uint64
}

// CatalogueDirectory extends the no-follow primitive for an explicitly
// authorized catalogue consumer. All names are single components. OpenRegular
// and CreateExclusive check regular type, local filesystem and the parent's
// device on the opened handle before returning it. CreateExclusive never
// follows or overwrites an existing entry. No method creates directories.
// Lock locks the directory inode itself, so replacing a lock filename cannot
// admit another writer. The caller must retain it until all owned work joins.
type CatalogueDirectory interface {
	Directory
	Identity() (DirectoryIdentity, Outcome)
	// EntryInfo's Sys contains an immutable DirectoryIdentity of the entry,
	// including for regular files and links. Local is proved on held handles.
	EntryInfo(string) (fs.FileInfo, Outcome)
	OpenRegular(string) (*os.File, Outcome)
	// VerifyFile compares the entry and the already-open regular file with
	// immutable device/inode/birth evidence. It reads metadata only, refuses
	// links and checks the held file's local filesystem and parent device.
	VerifyFile(string, DirectoryIdentity, *os.File) Outcome
	CreateExclusive(string) (*os.File, Outcome)
	Readlink(string) (string, Outcome)
	Entries(context.Context, int) ([]fs.DirEntry, Outcome)
	Replace(string, string) Outcome
	Unlink(string) Outcome
	Sync() Outcome
	Lock() (io.Closer, Outcome)
}
