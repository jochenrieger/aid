//go:build darwin && !cgo

package artifactscan

import (
	"fmt"
	"os"
	"strings"
	"syscall"
)

func (a *dirAnchor) openChildReadNoFollow(name string) (*os.File, error) {
	if a == nil || a.root == nil {
		return nil, fmt.Errorf("missing directory anchor")
	}
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
		return nil, fmt.Errorf("invalid anchored filename: %q", name)
	}
	return a.root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
}
