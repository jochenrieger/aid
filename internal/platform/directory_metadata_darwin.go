//go:build darwin && cgo

package platform

/*
#include <errno.h>
#include <fcntl.h>
#include <stdlib.h>
#include <stdio.h>
#include <sys/stat.h>
#include <sys/acl.h>
#include <sys/xattr.h>
#include <unistd.h>
#include <string.h>

static int aid_metadata_safe(int fd, int directory) {
 struct stat st;
 if (fstat(fd, &st) != 0 || (directory ? !S_ISDIR(st.st_mode) : !S_ISREG(st.st_mode)) ||
     st.st_uid != getuid() || (!directory && st.st_nlink != 1) ||
     (st.st_mode & 07022) != 0 || st.st_flags != 0) return EACCES;
 // Replacing a source cannot preserve arbitrary ACLs or xattrs. Refuse them.
 if (!directory) {
  char names[128];
  ssize_t size = flistxattr(fd, names, sizeof(names), 0);
  if (size < 0) return EACCES;
  if (size != 0 && (size != sizeof("com.apple.provenance") || memcmp(names,"com.apple.provenance",sizeof("com.apple.provenance")) != 0)) return EACCES;
 }
 acl_t acl = acl_get_fd_np(fd, ACL_TYPE_EXTENDED);
 if (acl == NULL) return errno == ENOENT ? 0 : EIO;
 acl_entry_t entry;
 errno = 0;
 int result = acl_get_entry(acl, ACL_FIRST_ENTRY, &entry);
 int safe = result == -1 && errno == EINVAL;
 acl_free(acl);
 return safe ? 0 : EACCES;
}
static int aid_metadata_provenance(int fd, char *data, int *size) {
 ssize_t n = fgetxattr(fd, "com.apple.provenance", data, 4096, 0, 0);
 if (n < 0 && errno == ENOATTR) { *size = 0; return 0; }
 if (n <= 0 || n > 4096) return EACCES;
 *size = (int)n; return 0;
}
static int aid_metadata_prepare(int fd, unsigned mode, const char *data, int size) {
 if (aid_metadata_safe(fd, 0) != 0 || (mode & ~0777) != 0 || (mode & 022) != 0 || size < 0 || size > 4096) return EACCES;
 if (size == 0) {
  if (fremovexattr(fd,"com.apple.provenance",0) != 0 && errno != ENOATTR) return EIO;
 } else if (fsetxattr(fd,"com.apple.provenance",data,size,0,0) != 0) return EIO;
 return fchmod(fd, mode) == 0 ? 0 : EIO;
}
static int aid_metadata_publish(int fd, const char *from, const char *to) {
 struct stat st;
 if (fstatat(fd, from, &st, AT_SYMLINK_NOFOLLOW) != 0 || !S_ISREG(st.st_mode)) return EIO;
 return renameatx_np(fd, from, fd, to, RENAME_EXCL) == 0 ? 0 : (errno ? errno : EIO);
}
*/
import "C"

import (
	"os"
	"time"
	"unsafe"
)

func (d *darwinDirectory) MetadataParent() Outcome {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed {
		return Failed
	}
	i, o := d.identityLocked()
	if o != Found || !i.Local {
		return Failed
	}
	return directoryOutcome(C.aid_metadata_safe(d.fd, 1))
}

func (d *darwinDirectory) MetadataFile(f *os.File) (MetadataFileProof, Outcome) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed || f == nil {
		return MetadataFileProof{}, Failed
	}
	c, err := f.SyscallConn()
	if err != nil {
		return MetadataFileProof{}, Failed
	}
	var code C.int
	if c.Control(func(fd uintptr) { code = C.aid_metadata_safe(C.int(fd), 0) }) != nil || code != 0 {
		return MetadataFileProof{}, Failed
	}
	// VerifyFile additionally proves local filesystem and the parent's device.
	info, err := f.Stat()
	if err != nil {
		return MetadataFileProof{}, Failed
	}
	// Read native identity through the existing held-file verifier metadata.
	var st C.struct_stat
	if c.Control(func(fd uintptr) { code = C.fstat(C.int(fd), &st) }) != nil || code != 0 {
		return MetadataFileProof{}, Failed
	}
	i := DirectoryIdentity{Device: uint64(uint32(st.st_dev)), Inode: uint64(st.st_ino),
		Birth: time.Unix(int64(st.st_birthtimespec.tv_sec), int64(st.st_birthtimespec.tv_nsec)).UTC(),
		UID:   uint32(st.st_uid), Perm: uint32(st.st_mode) & 07777, Local: true}
	p, o := d.identityLocked()
	if o != Found || !p.Local || p.Device != i.Device {
		return MetadataFileProof{}, Failed
	}
	data := make([]byte, 4096)
	var size C.int
	if c.Control(func(fd uintptr) {
		code = C.aid_metadata_provenance(C.int(fd), (*C.char)(unsafe.Pointer(&data[0])), &size)
	}) != nil || code != 0 {
		return MetadataFileProof{}, Failed
	}
	return MetadataFileProof{Identity: i, Size: info.Size(), Modified: info.ModTime(), Provenance: string(data[:int(size)])}, Found
}

func (d *darwinDirectory) PrepareMetadata(f *os.File, want MetadataFileProof) Outcome {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed || f == nil || len(want.Provenance) > 4096 {
		return Failed
	}
	c, err := f.SyscallConn()
	if err != nil {
		return Failed
	}
	data := C.CString(want.Provenance)
	defer C.free(unsafe.Pointer(data))
	var code C.int
	if c.Control(func(fd uintptr) {
		code = C.aid_metadata_prepare(C.int(fd), C.uint(want.Identity.Perm), data, C.int(len(want.Provenance)))
	}) != nil {
		return Failed
	}
	return directoryOutcome(code)
}

func (d *darwinDirectory) PublishMetadataNoReplace(stage, final string) Outcome {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed || !directoryName(stage) || !directoryName(final) || stage == final {
		return Failed
	}
	a, b := C.CString(stage), C.CString(final)
	defer C.free(unsafe.Pointer(a))
	defer C.free(unsafe.Pointer(b))
	return directoryOutcome(C.aid_metadata_publish(d.fd, a, b))
}

var _ MetadataDirectory = (*darwinDirectory)(nil)
