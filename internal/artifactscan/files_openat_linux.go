//go:build linux

package artifactscan

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"syscall"
)

func (a *dirAnchor) openChildReadNoFollow(name string) (*os.File, error) {
	if a == nil || a.file == nil {
		return nil, fmt.Errorf("missing directory anchor")
	}
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
		return nil, fmt.Errorf("invalid anchored filename: %q", name)
	}
	fd, err := syscall.Openat(int(a.file.Fd()), name, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	runtime.KeepAlive(a.file)
	if err != nil {
		return nil, &os.PathError{Op: "openat", Path: name, Err: err}
	}
	return os.NewFile(uintptr(fd), name), nil
}
