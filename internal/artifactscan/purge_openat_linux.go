//go:build linux

package artifactscan

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

const linuxRenameNoReplace = 1 // RENAME_NOREPLACE

func linuxSysRenameat2() uintptr {
	switch runtime.GOARCH {
	case "amd64":
		return 316
	case "arm64", "riscv64", "loong64":
		return 276
	case "386":
		return 353
	case "arm":
		return 382
	case "ppc64", "ppc64le":
		return 357
	case "s390x":
		return 347
	default:
		return 0
	}
}

func trashAtomicRenameSupported() bool {
	return linuxSysRenameat2() != 0
}

// renameNoReplaceAnchored executes ONLY atomic, descriptor-anchored
// renameat2(..., RENAME_NOREPLACE). Never falls back to overwrite-capable
// renameat; unsupported kernels/filesystems fail closed cleanly.
func renameNoReplaceAnchored(srcAnchor *dirAnchor, _, srcName string, dstAnchor *dirAnchor, _, dstName string) error {
	if srcAnchor == nil || srcAnchor.file == nil || dstAnchor == nil || dstAnchor.file == nil {
		return fmt.Errorf("missing directory anchor for move")
	}
	if !singleCleanName(srcName) || !singleCleanName(dstName) {
		return fmt.Errorf("invalid move filename")
	}
	sysno := linuxSysRenameat2()
	if sysno == 0 {
		return fmt.Errorf("%w: renameat2 syscall number unknown for %s", ErrAtomicRenameUnsupported, runtime.GOARCH)
	}
	srcPtr, err := syscall.BytePtrFromString(srcName)
	if err != nil {
		return err
	}
	dstPtr, err := syscall.BytePtrFromString(dstName)
	if err != nil {
		return err
	}
	_, _, errno := syscall.Syscall6(
		sysno,
		srcAnchor.file.Fd(),
		uintptr(unsafe.Pointer(srcPtr)),
		dstAnchor.file.Fd(),
		uintptr(unsafe.Pointer(dstPtr)),
		linuxRenameNoReplace,
		0,
	)
	runtime.KeepAlive(srcAnchor.file)
	runtime.KeepAlive(dstAnchor.file)
	runtime.KeepAlive(srcPtr)
	runtime.KeepAlive(dstPtr)
	if errno == 0 {
		return nil
	}
	if errno == syscall.EEXIST {
		return os.ErrExist
	}
	if errno == syscall.ENOSYS || errno == syscall.ENOTSUP || errno == syscall.EOPNOTSUPP || errno == syscall.EINVAL {
		return fmt.Errorf("%w: renameat2(RENAME_NOREPLACE): %v", ErrAtomicRenameUnsupported, errno)
	}
	return errno
}

func singleCleanName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\x00")
}
