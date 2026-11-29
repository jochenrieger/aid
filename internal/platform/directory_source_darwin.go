//go:build darwin && cgo

package platform

/*
#include <errno.h>
#include <fcntl.h>
#include <stdint.h>
#include <stdlib.h>
#include <sys/stat.h>
#include <unistd.h>
#include <sys/mount.h>
#include <sys/file.h>
#include <string.h>
#include <stdio.h>

// A source file is opened without following a link and without blocking on
// a FIFO; only a regular file is kept.
#define AID_SOURCE_OPEN (O_RDONLY | O_NOFOLLOW | O_NONBLOCK | O_NOCTTY | O_CLOEXEC)
#define AID_SOURCE_LIST (O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_NONBLOCK | O_CLOEXEC)

// aid_source_open opens name relative to dir as a regular file and reports
// its size. Every function returns 0 or an errno value.
static int aid_source_open(int dir, const char *name, int *out, int64_t *size) {
	errno = 0;
	int fd = openat(dir, name, AID_SOURCE_OPEN);
	if (fd < 0) return errno ? errno : EIO;
	struct stat st;
	errno = 0;
	if (fstat(fd, &st) != 0 || !S_ISREG(st.st_mode)) {
		int code = errno ? errno : EFTYPE;
		close(fd);
		return code;
	}
	*out = fd;
	*size = (int64_t)st.st_size;
	return 0;
}

// aid_source_list opens dir itself again, for one listing from its start,
// and keeps it only when it is the same directory.
static int aid_source_list(int dir, int *out) {
	struct stat want, got;
	errno = 0;
	if (fstat(dir, &want) != 0) return errno ? errno : EIO;
	errno = 0;
	int fd = openat(dir, ".", AID_SOURCE_LIST);
	if (fd < 0) return errno ? errno : EIO;
	errno = 0;
	if (fstat(fd, &got) != 0 || !S_ISDIR(got.st_mode) || got.st_dev != want.st_dev || got.st_ino != want.st_ino) {
		int code = errno ? errno : ENOTDIR;
		close(fd);
		return code;
	}
	*out = fd;
	return 0;
}

struct aid_catalogue_info {
 int64_t birth_sec, birth_nsec, size, modified_sec, modified_nsec;
 uint64_t inode, links;
 uint32_t device, uid, mode;
 int local;
};
static int aid_catalogue_local(int fd) {
 struct statfs fs;
 return fstatfs(fd, &fs) == 0 && (fs.f_flags & MNT_LOCAL) &&
   (strcmp(fs.f_fstypename, "apfs") == 0 || strcmp(fs.f_fstypename, "hfs") == 0);
}
static int aid_catalogue_info(int fd, const char *name, struct aid_catalogue_info *out) {
 struct stat st;
 if ((name ? fstatat(fd, name, &st, AT_SYMLINK_NOFOLLOW) : fstat(fd, &st)) != 0) return errno ? errno : EIO;
 out->device = (uint32_t)st.st_dev; out->inode = st.st_ino; out->links = (uint64_t)st.st_nlink;
 out->birth_sec = st.st_birthtimespec.tv_sec; out->birth_nsec = st.st_birthtimespec.tv_nsec;
 out->modified_sec = st.st_mtimespec.tv_sec; out->modified_nsec = st.st_mtimespec.tv_nsec;
 out->uid = st.st_uid; out->mode = st.st_mode; out->size = st.st_size;
 out->local = name == NULL ? aid_catalogue_local(fd) : 0;
 return 0;
}
static int aid_catalogue_file(int dir, const char *name, int create, int *out) {
 int flags = O_NOFOLLOW | O_NONBLOCK | O_NOCTTY | O_CLOEXEC;
 flags |= create ? (O_RDWR | O_CREAT | O_EXCL) : O_RDONLY;
 int fd = openat(dir, name, flags, 0600);
 if (fd < 0) return errno ? errno : EIO;
 struct stat parent, st;
 if (fstat(dir, &parent) != 0 || fstat(fd, &st) != 0 || !S_ISREG(st.st_mode) ||
     st.st_dev != parent.st_dev || !aid_catalogue_local(fd) ||
     (create && (st.st_uid != getuid() || st.st_nlink != 1 || (st.st_mode & 077) != 0))) {
   close(fd); return EIO;
 }
 *out = fd; return 0;
}
static int aid_catalogue_link(int dir, const char *name, char *buf, size_t size, int *out) {
 ssize_t n = readlinkat(dir, name, buf, size);
 if (n < 0) return errno ? errno : EIO;
 if ((size_t)n >= size) return EIO;
 *out = (int)n; return 0;
}
static int aid_catalogue_replace(int dir, const char *old, const char *next) {
 return renameat(dir, old, dir, next) == 0 ? 0 : (errno ? errno : EIO);
}
static int aid_catalogue_unlink(int dir, const char *name) {
 return unlinkat(dir, name, 0) == 0 ? 0 : (errno ? errno : EIO);
}
static int aid_catalogue_sync(int dir) { return fsync(dir) == 0 ? 0 : (errno ? errno : EIO); }
static int aid_catalogue_lock(int dir, int *out) {
 // Reopen the held inode, not its pathname. Separate open descriptions ensure
 // another worker in this process cannot acquire the same lock.
 int fd = openat(dir, ".", AID_SOURCE_LIST);
 if (fd < 0) return errno ? errno : EIO;
 struct stat a, b;
 if (fstat(dir, &a) != 0 || fstat(fd, &b) != 0 || a.st_dev != b.st_dev || a.st_ino != b.st_ino ||
     flock(fd, LOCK_EX | LOCK_NB) != 0) { close(fd); return EIO; }
 *out = fd; return 0;
}
*/
import "C"

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"sort"
	"time"
	"unsafe"
)

func (d *darwinDirectory) ReadFile(name string, limit int64) ([]byte, Outcome) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed || !directoryName(name) || limit < 0 {
		return nil, Failed
	}
	cname := C.CString(name)
	defer C.free(unsafe.Pointer(cname))
	var fd C.int
	var size C.int64_t
	if code := C.aid_source_open(d.fd, cname, &fd, &size); code != 0 {
		return nil, directoryOutcome(code)
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	if int64(size) > limit {
		return nil, Limited
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, Failed
	}
	if int64(len(data)) > limit {
		return nil, Limited
	}
	return data, Found
}

func (d *darwinDirectory) Names(limit int) ([]string, Outcome) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed || limit < 0 {
		return nil, Failed
	}
	var fd C.int
	if code := C.aid_source_list(d.fd, &fd); code != 0 {
		return nil, directoryOutcome(code)
	}
	file := os.NewFile(uintptr(fd), ".")
	defer file.Close()
	names, err := file.Readdirnames(limit + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, Failed
	}
	if len(names) > limit {
		return nil, Limited
	}
	if names == nil {
		names = []string{}
	}
	return names, Found
}

// nativeCatalogueInfo deliberately contains no raw syscall error or path.
type nativeCatalogueInfo struct {
	name string
	raw  C.struct_aid_catalogue_info
}

func (i nativeCatalogueInfo) Name() string { return i.name }
func (i nativeCatalogueInfo) Size() int64  { return int64(i.raw.size) }
func (i nativeCatalogueInfo) Mode() fs.FileMode {
	m := fs.FileMode(uint32(i.raw.mode) & 0777)
	if i.raw.mode&C.S_ISUID != 0 {
		m |= fs.ModeSetuid
	}
	if i.raw.mode&C.S_ISGID != 0 {
		m |= fs.ModeSetgid
	}
	if i.raw.mode&C.S_ISVTX != 0 {
		m |= fs.ModeSticky
	}
	switch uint32(i.raw.mode) & 0170000 {
	case 0040000:
		m |= fs.ModeDir
	case 0120000:
		m |= fs.ModeSymlink
	case 0010000:
		m |= fs.ModeNamedPipe
	case 0140000:
		m |= fs.ModeSocket
	case 0020000:
		m |= fs.ModeDevice | fs.ModeCharDevice
	case 0060000:
		m |= fs.ModeDevice
	}
	return m
}
func (i nativeCatalogueInfo) ModTime() time.Time {
	return time.Unix(int64(i.raw.modified_sec), int64(i.raw.modified_nsec))
}
func (i nativeCatalogueInfo) IsDir() bool   { return i.Mode().IsDir() }
func (i nativeCatalogueInfo) Links() uint64 { return uint64(i.raw.links) }
func (i nativeCatalogueInfo) Sys() any      { return catalogueIdentity(i.raw) }
func catalogueIdentity(info C.struct_aid_catalogue_info) DirectoryIdentity {
	return DirectoryIdentity{Device: uint64(info.device), Inode: uint64(info.inode), Birth: time.Unix(int64(info.birth_sec), int64(info.birth_nsec)).UTC(), UID: uint32(info.uid), Perm: uint32(info.mode) & 07777, Local: info.local != 0}
}
func (d *darwinDirectory) Identity() (DirectoryIdentity, Outcome) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.identityLocked()
}

func (d *darwinDirectory) identityLocked() (DirectoryIdentity, Outcome) {
	if d.closed {
		return DirectoryIdentity{}, Failed
	}
	var info C.struct_aid_catalogue_info
	if code := C.aid_catalogue_info(d.fd, nil, &info); code != 0 {
		return DirectoryIdentity{}, directoryOutcome(code)
	}
	return catalogueIdentity(info), Found
}

func (d *darwinDirectory) VerifyFile(name string, want DirectoryIdentity, file *os.File) Outcome {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed || !directoryName(name) || file == nil {
		return Failed
	}
	n := C.CString(name)
	defer C.free(unsafe.Pointer(n))
	var entry, held, parent C.struct_aid_catalogue_info
	if C.aid_catalogue_info(d.fd, n, &entry) != 0 || C.aid_catalogue_info(d.fd, nil, &parent) != 0 {
		return Failed
	}
	connection, err := file.SyscallConn()
	if err != nil {
		return Failed
	}
	var code C.int
	if connection.Control(func(fd uintptr) { code = C.aid_catalogue_info(C.int(fd), nil, &held) }) != nil || code != 0 {
		return Failed
	}
	for _, info := range []C.struct_aid_catalogue_info{entry, held} {
		i := catalogueIdentity(info)
		if uint32(info.mode)&0170000 != 0100000 || i.Device != want.Device || i.Inode != want.Inode || !i.Birth.Equal(want.Birth) {
			return Failed
		}
	}
	if held.local == 0 || held.device != parent.device {
		return Failed
	}
	return Found
}
func (d *darwinDirectory) EntryInfo(name string) (fs.FileInfo, Outcome) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.entryInfoLocked(name)
}

func (d *darwinDirectory) entryInfoLocked(name string) (fs.FileInfo, Outcome) {
	if d.closed || !directoryName(name) {
		return nil, Failed
	}
	n := C.CString(name)
	defer C.free(unsafe.Pointer(n))
	var info C.struct_aid_catalogue_info
	if code := C.aid_catalogue_info(d.fd, n, &info); code != 0 {
		return nil, directoryOutcome(code)
	}
	return nativeCatalogueInfo{name, info}, Found
}
func (d *darwinDirectory) catalogueFile(name string, create bool) (*os.File, Outcome) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed || !directoryName(name) {
		return nil, Failed
	}
	n := C.CString(name)
	defer C.free(unsafe.Pointer(n))
	var fd C.int
	var c C.int
	if create {
		c = 1
	}
	if code := C.aid_catalogue_file(d.fd, n, c, &fd); code != 0 {
		return nil, directoryOutcome(code)
	}
	return os.NewFile(uintptr(fd), name), Found
}
func (d *darwinDirectory) OpenRegular(name string) (*os.File, Outcome) {
	return d.catalogueFile(name, false)
}
func (d *darwinDirectory) CreateExclusive(name string) (*os.File, Outcome) {
	return d.catalogueFile(name, true)
}
func (d *darwinDirectory) Readlink(name string) (string, Outcome) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed || !directoryName(name) {
		return "", Failed
	}
	n := C.CString(name)
	defer C.free(unsafe.Pointer(n))
	buf := make([]byte, 4097)
	var count C.int
	if code := C.aid_catalogue_link(d.fd, n, (*C.char)(unsafe.Pointer(&buf[0])), C.size_t(len(buf)), &count); code != 0 {
		return "", directoryOutcome(code)
	}
	return string(buf[:int(count)]), Found
}
func (d *darwinDirectory) Entries(ctx context.Context, limit int) ([]fs.DirEntry, Outcome) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed || limit < 0 || limit > 50000 || ctx.Err() != nil {
		return nil, Failed
	}
	var fd C.int
	if code := C.aid_source_list(d.fd, &fd); code != 0 {
		return nil, directoryOutcome(code)
	}
	f := os.NewFile(uintptr(fd), ".")
	defer f.Close()
	out := []fs.DirEntry{}
	seen := 0
	for {
		if ctx.Err() != nil {
			return nil, Failed
		}
		// Readdirnames avoids os.File.ReadDir's absolute-path fallback for Info.
		names, err := f.Readdirnames(128)
		if ctx.Err() != nil {
			return nil, Failed
		}
		seen += len(names)
		if seen > limit {
			return nil, Limited
		}
		for _, name := range names {
			info, outcome := d.entryInfoLocked(name)
			if outcome == Gone {
				continue
			}
			if outcome != Found {
				return nil, Failed
			}
			out = append(out, fs.FileInfoToDirEntry(info))
		}
		if err != nil {
			if err != io.EOF {
				return nil, Failed
			}
			break
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name() < out[j].Name() })
	return out, Found
}
func (d *darwinDirectory) Replace(old, next string) Outcome {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed || !directoryName(old) || !directoryName(next) {
		return Failed
	}
	a := C.CString(old)
	defer C.free(unsafe.Pointer(a))
	b := C.CString(next)
	defer C.free(unsafe.Pointer(b))
	return directoryOutcome(C.aid_catalogue_replace(d.fd, a, b))
}
func (d *darwinDirectory) Unlink(name string) Outcome {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed || !directoryName(name) {
		return Failed
	}
	n := C.CString(name)
	defer C.free(unsafe.Pointer(n))
	return directoryOutcome(C.aid_catalogue_unlink(d.fd, n))
}
func (d *darwinDirectory) Sync() Outcome {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed {
		return Failed
	}
	return directoryOutcome(C.aid_catalogue_sync(d.fd))
}
func (d *darwinDirectory) Lock() (io.Closer, Outcome) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed {
		return nil, Failed
	}
	var fd C.int
	if code := C.aid_catalogue_lock(d.fd, &fd); code != 0 {
		return nil, directoryOutcome(code)
	}
	return os.NewFile(uintptr(fd), "."), Found
}
