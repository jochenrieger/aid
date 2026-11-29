//go:build darwin && cgo

package platform

/*
#include <errno.h>
#include <fcntl.h>
#include <stdlib.h>
#include <stdio.h>
#include <sys/stat.h>
#include <sys/acl.h>
#include <unistd.h>

static int aid_provider_mkdir(int fd, const char *name) {
 return mkdirat(fd, name, 0700) == 0 ? 0 : (errno ? errno : EIO);
}
static int aid_provider_publish(int fd, const char *from, const char *to) {
 struct stat st;
 if (fstatat(fd, from, &st, AT_SYMLINK_NOFOLLOW) != 0 || !S_ISDIR(st.st_mode)) return EIO;
 return renameatx_np(fd, from, fd, to, RENAME_EXCL) == 0 ? 0 : (errno ? errno : EIO);
}
// Conservatively refuse every ACL write grant, including inherited grants.
// Ordinary POSIX owner permissions remain supported. No ACL is modified.
static int aid_provider_file(int fd) {
 struct stat st;
 return fstat(fd,&st)==0 && S_ISREG(st.st_mode) && st.st_uid==getuid() && st.st_nlink==1 && (st.st_mode & 07777)==0600 ? 0 : EACCES;
}
static int aid_provider_protected(int fd) {
 acl_t acl = acl_get_fd_np(fd, ACL_TYPE_EXTENDED);
 if (acl == NULL) return errno == ENOENT ? 0 : EIO;
 acl_entry_t entry;
 int which = ACL_FIRST_ENTRY, result;
 errno = 0;
 while ((result = acl_get_entry(acl, which, &entry)) == 0) {
  which = ACL_NEXT_ENTRY;
  acl_tag_t tag;
  acl_permset_t perms;
  if (acl_get_tag_type(entry, &tag) != 0 || acl_get_permset(entry, &perms) != 0) { acl_free(acl); return EIO; }
  if (tag != ACL_EXTENDED_ALLOW) continue;
  acl_perm_t writes[] = { ACL_WRITE_DATA, ACL_APPEND_DATA, ACL_DELETE,
    ACL_DELETE_CHILD, ACL_WRITE_ATTRIBUTES, ACL_WRITE_EXTATTRIBUTES,
    ACL_WRITE_SECURITY, ACL_CHANGE_OWNER };
  for (unsigned i = 0; i < sizeof(writes)/sizeof(writes[0]); i++) {
   int granted = acl_get_perm_np(perms, writes[i]);
   if (granted != 0) { acl_free(acl); return EACCES; }
  }
 }
 // Darwin reports -1 when enumeration is exhausted.
 acl_free(acl);
 return result == -1 && errno == EINVAL ? 0 : EIO;
}
*/
import "C"

import (
	"os"
	"unsafe"
)

func (d *darwinDirectory) MkdirExclusive(name string) Outcome {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed || !directoryName(name) {
		return Failed
	}
	n := C.CString(name)
	defer C.free(unsafe.Pointer(n))
	return directoryOutcome(C.aid_provider_mkdir(d.fd, n))
}
func (d *darwinDirectory) PublishNoReplace(stage, final string) Outcome {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed || !directoryName(stage) || !directoryName(final) || stage == final {
		return Failed
	}
	a := C.CString(stage)
	defer C.free(unsafe.Pointer(a))
	b := C.CString(final)
	defer C.free(unsafe.Pointer(b))
	return directoryOutcome(C.aid_provider_publish(d.fd, a, b))
}
func (d *darwinDirectory) Protected() Outcome {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed {
		return Failed
	}
	return directoryOutcome(C.aid_provider_protected(d.fd))
}
func (d *darwinDirectory) ProtectedFile(file *os.File) Outcome {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed || file == nil {
		return Failed
	}
	conn, err := file.SyscallConn()
	if err != nil {
		return Failed
	}
	var code C.int
	if conn.Control(func(fd uintptr) {
		code = C.aid_provider_file(C.int(fd))
		if code == 0 {
			code = C.aid_provider_protected(C.int(fd))
		}
	}) != nil {
		return Failed
	}
	return directoryOutcome(code)
}

// FileHasNoWriteACL checks write grants on an already-open manifest.
func FileHasNoWriteACL(file *os.File) bool {
	if file == nil {
		return false
	}
	conn, err := file.SyscallConn()
	if err != nil {
		return false
	}
	var code C.int
	return conn.Control(func(fd uintptr) { code = C.aid_provider_protected(C.int(fd)) }) == nil && code == 0
}

var _ ProviderDirectory = (*darwinDirectory)(nil)
