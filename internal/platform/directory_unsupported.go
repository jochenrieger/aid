//go:build !(darwin && cgo)

package platform

import (
	"os"
	"runtime"
)

// newDirectoryReader has no implementation on this build: no directory
// walk is proven, and there is no path-based fallback.
func newDirectoryReader() (DirectoryReader, string) {
	if runtime.GOOS == "darwin" {
		return nil, "native-bridge-not-built"
	}
	return nil, unsupportedPlatform
}

// Portable fixtures use mode bits. Native macOS manifests require ACL inspection.
func FileHasNoWriteACL(file *os.File) bool { return file != nil && runtime.GOOS != "darwin" }
