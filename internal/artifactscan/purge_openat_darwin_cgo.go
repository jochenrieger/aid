//go:build darwin && cgo

package artifactscan

/*
#include <errno.h>
#include <stdio.h>
#include <stdlib.h>

static int aid_artifactscan_renameat_excl(int srcfd, const char *src, int dstfd, const char *dst, int *out_errno) {
	errno = 0;
	if (renameatx_np(srcfd, src, dstfd, dst, RENAME_EXCL) == 0) {
		*out_errno = 0;
		return 0;
	}
	*out_errno = errno ? errno : EIO;
	return -1;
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

func trashAtomicRenameSupported() bool { return true }

// renameNoReplaceAnchored executes ONLY atomic, descriptor-anchored
// renameatx_np(..., RENAME_EXCL). Never falls back to an overwrite-capable
// rename; unsupported filesystems fail closed cleanly.
func renameNoReplaceAnchored(srcAnchor *dirAnchor, _, srcName string, dstAnchor *dirAnchor, _, dstName string) error {
	if srcAnchor == nil || srcAnchor.file == nil || dstAnchor == nil || dstAnchor.file == nil {
		return fmt.Errorf("missing directory anchor for move")
	}
	if !singleCleanName(srcName) || !singleCleanName(dstName) {
		return fmt.Errorf("invalid move filename")
	}
	csrc := C.CString(srcName)
	defer C.free(unsafe.Pointer(csrc))
	cdst := C.CString(dstName)
	defer C.free(unsafe.Pointer(cdst))
	var cerr C.int
	rc := C.aid_artifactscan_renameat_excl(C.int(srcAnchor.file.Fd()), csrc, C.int(dstAnchor.file.Fd()), cdst, &cerr)
	runtime.KeepAlive(srcAnchor.file)
	runtime.KeepAlive(dstAnchor.file)
	if rc == 0 {
		return nil
	}
	errNo := syscall.Errno(cerr)
	if errNo == syscall.EEXIST {
		return os.ErrExist
	}
	if errNo == syscall.ENOTSUP || errNo == syscall.ENOSYS || errNo == syscall.EINVAL {
		return fmt.Errorf("%w: renameatx_np(RENAME_EXCL): %v", ErrAtomicRenameUnsupported, errNo)
	}
	return errNo
}

func singleCleanName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\x00")
}
