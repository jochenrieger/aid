//go:build darwin && cgo

package artifacts

/*
#include <errno.h>
#include <fcntl.h>
#include <stdlib.h>
#include <unistd.h>

static int aid_preview_open_root(int *out) {
	errno = 0;
	int fd = open("/", O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC | O_NONBLOCK);
	if (fd < 0) return errno ? errno : EIO;
	*out = fd;
	return 0;
}

static int aid_preview_open_dir_at(int dirfd, const char *name, int *out) {
	errno = 0;
	int fd = openat(dirfd, name, O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC | O_NONBLOCK);
	if (fd < 0) return errno ? errno : EIO;
	*out = fd;
	return 0;
}

static int aid_preview_open_file_at(int dirfd, const char *name, int *out) {
	errno = 0;
	int fd = openat(dirfd, name, O_RDONLY | O_NOFOLLOW | O_CLOEXEC | O_NONBLOCK);
	if (fd < 0) return errno ? errno : EIO;
	*out = fd;
	return 0;
}
*/
import "C"

import (
	"syscall"
	"unsafe"
)

func openRootDirFD() (int, error) {
	var fd C.int
	if code := C.aid_preview_open_root(&fd); code != 0 {
		return -1, syscall.Errno(code)
	}
	return int(fd), nil
}

func openDirAtFD(dirfd int, name string) (int, error) {
	cname := C.CString(name)
	defer C.free(unsafe.Pointer(cname))
	var fd C.int
	if code := C.aid_preview_open_dir_at(C.int(dirfd), cname, &fd); code != 0 {
		return -1, syscall.Errno(code)
	}
	return int(fd), nil
}

func openFileAtFD(dirfd int, name string) (int, error) {
	cname := C.CString(name)
	defer C.free(unsafe.Pointer(cname))
	var fd C.int
	if code := C.aid_preview_open_file_at(C.int(dirfd), cname, &fd); code != 0 {
		return -1, syscall.Errno(code)
	}
	return int(fd), nil
}
