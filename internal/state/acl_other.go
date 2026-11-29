//go:build !darwin || !cgo

package state

import (
	"os"
	"runtime"
)

// Portable fixtures use their existing permission checks. Native state on macOS requires ACL inspection.
func NoACLGrants(*os.File) bool { return runtime.GOOS != "darwin" }
