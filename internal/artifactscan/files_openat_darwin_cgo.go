//go:build darwin && cgo

package artifactscan

/*
#include <errno.h>
#include <fcntl.h>
#include <stdlib.h>

static int aid_artifactscan_openat_ro_nofollow(int dirfd, const char *name, int *out_errno) {
	int fd = openat(dirfd, name, O_RDONLY | O_NOFOLLOW | O_NONBLOCK | O_CLOEXEC);
	if (fd < 0) {
		*out_errno = errno;
		return -1;
	}
	*out_errno = 0;
	return fd;
}
*/
import "C"

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

func (a *dirAnchor) openChildReadNoFollow(name string) (*os.File, error) {
	if a == nil || a.file == nil {
		return nil, fmt.Errorf("missing directory anchor")
	}
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
		return nil, fmt.Errorf("invalid anchored filename: %q", name)
	}
	cname := C.CString(name)
	defer C.free(unsafe.Pointer(cname))
	var cerr C.int
	fd := C.aid_artifactscan_openat_ro_nofollow(C.int(a.file.Fd()), cname, &cerr)
	runtime.KeepAlive(a.file)
	if fd < 0 {
		return nil, &os.PathError{Op: "openat", Path: name, Err: syscall.Errno(cerr)}
	}
	return os.NewFile(uintptr(fd), name), nil
}
