//go:build darwin && cgo

package platform

/*
#include <stdint.h>
#include <sys/types.h>
#include <sys/stat.h>
#include <sys/mount.h>
#include <fcntl.h>
#include <unistd.h>
#include <errno.h>
#include <stdlib.h>

typedef struct {
 uint64_t inode;
 uint32_t device;
 int64_t uid, size, msec, mnsec, csec, cnsec;
 int regular, directory;
} aid_definition_stat;

static void aid_definition_copy(struct stat *s, aid_definition_stat *out) {
 out->device=(uint32_t)s->st_dev; out->inode=s->st_ino; out->uid=s->st_uid; out->size=s->st_size;
 out->msec=s->st_mtimespec.tv_sec; out->mnsec=s->st_mtimespec.tv_nsec;
 out->csec=s->st_ctimespec.tv_sec; out->cnsec=s->st_ctimespec.tv_nsec;
 out->regular=S_ISREG(s->st_mode); out->directory=S_ISDIR(s->st_mode);
}
static int aid_definition_info(int fd, const char *name, aid_definition_stat *out) {
 struct stat s;
 int rc=name ? fstatat(fd,name,&s,AT_SYMLINK_NOFOLLOW) : fstat(fd,&s);
 if (rc<0) return errno;
 aid_definition_copy(&s,out); return 0;
}
static int aid_definition_open(int parent, const char *name, int directory, int *fd) {
 int flags=O_RDONLY|O_CLOEXEC|O_NOFOLLOW|O_NONBLOCK;
 if (directory) flags|=O_DIRECTORY;
 int value=parent<0 ? open(name,flags) : openat(parent,name,flags);
 if (value<0) return errno;
 *fd=value; return 0;
}
static int aid_definition_local(int fd) {
 struct statfs s;
 return fstatfs(fd,&s)==0 && (s.f_flags&MNT_LOCAL)!=0;
}
*/
import "C"

import (
	"os"
	"os/user"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// NewDefinitionInspector opts into the current-UID account read only when
// InspectDefinitions is called. It never takes HOME or a caller-selected path.
func NewDefinitionInspector() DefinitionInspector {
	return &definitionInspector{account: currentDefinitionAccount, openHome: openDefinitionHome}
}

func currentDefinitionAccount() (definitionAccount, error) {
	uid, euid := os.Getuid(), os.Geteuid()
	account := definitionAccount{uid: int64(uid), euid: int64(euid)}
	if uid == 0 || euid != uid {
		return account, nil
	}
	record, err := user.LookupId(strconv.Itoa(uid))
	if err != nil {
		return account, err
	}
	if record.Uid != strconv.Itoa(uid) {
		return account, errDefinitionScope
	}
	account.home = record.HomeDir
	return account, nil
}

type darwinDefinitionHandle struct{ file *os.File }

func definitionOpen(parent int, name string, directory bool) (*darwinDefinitionHandle, error) {
	if strings.ContainsRune(name, 0) {
		return nil, errDefinitionScope
	}
	raw := C.CString(name)
	defer C.free(unsafe.Pointer(raw))
	var fd C.int
	flag := C.int(0)
	if directory {
		flag = 1
	}
	if code := C.aid_definition_open(C.int(parent), raw, flag, &fd); code != 0 {
		if syscall.Errno(code) == syscall.ELOOP || syscall.Errno(code) == syscall.ENOTDIR {
			return nil, errDefinitionScope
		}
		return nil, syscall.Errno(code)
	}
	return &darwinDefinitionHandle{file: os.NewFile(uintptr(fd), "launchd-definition")}, nil
}

func openDefinitionHome(home string) (definitionHandle, error) {
	if !validDefinitionHome(home) {
		return nil, errDefinitionScope
	}
	current, err := definitionOpen(-1, "/", true)
	if err != nil {
		return nil, err
	}
	for _, component := range strings.Split(strings.TrimPrefix(home, "/"), "/") {
		if !validDefinitionName(component) {
			current.Close()
			return nil, errDefinitionScope
		}
		next, err := current.OpenChild(component, true)
		current.Close()
		if err != nil {
			return nil, err
		}
		current = next.(*darwinDefinitionHandle)
		if !current.Local() {
			current.Close()
			return nil, errDefinitionScope
		}
	}
	return current, nil
}

func (h *darwinDefinitionHandle) Close() error                  { return h.file.Close() }
func (h *darwinDefinitionHandle) Read(b []byte) (int, error)    { return h.file.Read(b) }
func (h *darwinDefinitionHandle) Names(n int) ([]string, error) { return h.file.Readdirnames(n) }

// controlFD keeps the descriptor open for the cgo call and preserves
// nonblocking mode, which File.Fd can clear.
func (h *darwinDefinitionHandle) controlFD(fn func(int) error) error {
	conn, err := h.file.SyscallConn()
	if err != nil {
		return err
	}
	var operationErr error
	if err = conn.Control(func(fd uintptr) { operationErr = fn(int(fd)) }); err != nil {
		return err
	}
	return operationErr
}

func (h *darwinDefinitionHandle) Local() bool {
	local := false
	err := h.controlFD(func(fd int) error {
		local = C.aid_definition_local(C.int(fd)) != 0
		return nil
	})
	return err == nil && local
}
func (h *darwinDefinitionHandle) OpenChild(name string, directory bool) (definitionHandle, error) {
	if !validDefinitionName(name) {
		return nil, errDefinitionScope
	}
	var child *darwinDefinitionHandle
	err := h.controlFD(func(fd int) (err error) {
		child, err = definitionOpen(fd, name, directory)
		return err
	})
	if err != nil {
		return nil, err
	}
	return child, nil
}
func definitionStat(fd int, name *C.char) (definitionMetadata, error) {
	var s C.aid_definition_stat
	if code := C.aid_definition_info(C.int(fd), name, &s); code != 0 {
		return definitionMetadata{}, syscall.Errno(code)
	}
	return definitionMetadata{device: uint64(s.device), inode: uint64(s.inode), uid: int64(s.uid), size: int64(s.size), modified: time.Unix(int64(s.msec), int64(s.mnsec)), changed: time.Unix(int64(s.csec), int64(s.cnsec)), regular: s.regular != 0, directory: s.directory != 0}, nil
}
func (h *darwinDefinitionHandle) Info() (definitionMetadata, error) {
	return h.stat(nil)
}
func (h *darwinDefinitionHandle) ChildInfo(name string) (definitionMetadata, error) {
	if !validDefinitionName(name) {
		return definitionMetadata{}, errDefinitionScope
	}
	raw := C.CString(name)
	defer C.free(unsafe.Pointer(raw))
	return h.stat(raw)
}

func (h *darwinDefinitionHandle) stat(name *C.char) (definitionMetadata, error) {
	var metadata definitionMetadata
	err := h.controlFD(func(fd int) (err error) {
		metadata, err = definitionStat(fd, name)
		return err
	})
	return metadata, err
}
