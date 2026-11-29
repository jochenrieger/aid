//go:build darwin && cgo

package platform

/*
#include <errno.h>
#include <fcntl.h>
#include <stdint.h>
#include <stdlib.h>
#include <sys/stat.h>
#include <unistd.h>

// Every open names a directory and never follows a link; O_NONBLOCK keeps
// an entry replaced by a FIFO from blocking before O_DIRECTORY refuses it.
#define AID_DIR_OPEN (O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC | O_NONBLOCK)

// Every function returns 0 or an errno value; an error without errno is EIO.

static int aid_dir_fill(const struct stat *st, uint32_t *device, uint64_t *inode, int *directory) {
	*device = (uint32_t)st->st_dev;
	*inode = (uint64_t)st->st_ino;
	*directory = S_ISDIR(st->st_mode) ? 1 : 0;
	return 0;
}

static int aid_dir_stat(int fd, uint32_t *device, uint64_t *inode, int *directory) {
	struct stat st;
	errno = 0;
	if (fstat(fd, &st) != 0) return errno ? errno : EIO;
	return aid_dir_fill(&st, device, inode, directory);
}

static int aid_dir_lstat(int dir, const char *name, uint32_t *device, uint64_t *inode, int *directory) {
	struct stat st;
	errno = 0;
	if (fstatat(dir, name, &st, AT_SYMLINK_NOFOLLOW) != 0) return errno ? errno : EIO;
	return aid_dir_fill(&st, device, inode, directory);
}

// aid_dir_open opens name relative to dir, or the file system root when
// name is NULL, and keeps the descriptor only for a directory.
static int aid_dir_open(int dir, const char *name, int *out) {
	errno = 0;
	int fd = name == NULL ? open("/", AID_DIR_OPEN) : openat(dir, name, AID_DIR_OPEN);
	if (fd < 0) return errno ? errno : EIO;
	struct stat st;
	errno = 0;
	if (fstat(fd, &st) != 0 || !S_ISDIR(st.st_mode)) {
		int code = errno ? errno : ENOTDIR;
		close(fd);
		return code;
	}
	*out = fd;
	return 0;
}
*/
import "C"

import (
	"context"
	"sync"
	"unsafe"
)

type darwinDirectories struct{}

func newDirectoryReader() (DirectoryReader, string) { return darwinDirectories{}, "" }

func directoryOutcome(code C.int) Outcome {
	switch code {
	case 0:
		return Found
	case C.ENOENT:
		return Gone
	case C.EACCES, C.EPERM:
		return Denied
	}
	return Failed
}

func (darwinDirectories) OpenRoot(ctx context.Context, path string) (Directory, Outcome) {
	return openPath(ctx, path, func() (Directory, Outcome) {
		var fd C.int
		if code := C.aid_dir_open(-1, nil, &fd); code != 0 {
			return nil, directoryOutcome(code)
		}
		return &darwinDirectory{fd: fd}, Found
	})
}

// darwinDirectory is one open directory descriptor.
type darwinDirectory struct {
	mu     sync.RWMutex
	fd     C.int
	closed bool
}

func entryOf(device C.uint32_t, inode C.uint64_t, directory C.int) DirectoryEntry {
	// DirectoryEntry callers also compare the signed syscall.Stat_t.Dev.
	// The native bridge carries the same 32 bits as directory identities.
	return DirectoryEntry{Device: int64(int32(device)), Inode: uint64(inode), Directory: directory != 0}
}

func (d *darwinDirectory) Stat() (DirectoryEntry, Outcome) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed {
		return DirectoryEntry{}, Failed
	}
	var device C.uint32_t
	var inode C.uint64_t
	var directory C.int
	if code := C.aid_dir_stat(d.fd, &device, &inode, &directory); code != 0 {
		return DirectoryEntry{}, directoryOutcome(code)
	}
	return entryOf(device, inode, directory), Found
}

func (d *darwinDirectory) Lstat(name string) (DirectoryEntry, Outcome) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed || !directoryName(name) {
		return DirectoryEntry{}, Failed
	}
	cname := C.CString(name)
	defer C.free(unsafe.Pointer(cname))
	var device C.uint32_t
	var inode C.uint64_t
	var directory C.int
	if code := C.aid_dir_lstat(d.fd, cname, &device, &inode, &directory); code != 0 {
		return DirectoryEntry{}, directoryOutcome(code)
	}
	return entryOf(device, inode, directory), Found
}

func (d *darwinDirectory) OpenChild(name string) (Directory, Outcome) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed || !directoryName(name) {
		return nil, Failed
	}
	cname := C.CString(name)
	defer C.free(unsafe.Pointer(cname))
	var fd C.int
	if code := C.aid_dir_open(d.fd, cname, &fd); code != 0 {
		return nil, directoryOutcome(code)
	}
	return &darwinDirectory{fd: fd}, Found
}

func (d *darwinDirectory) Close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.closed {
		d.closed = true
		C.close(d.fd)
	}
}
