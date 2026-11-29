//go:build !(darwin && cgo)

package platform

import "runtime"

// newExternalNative has no implementation on this build: no external
// process is ever verified or signalled, and there is no PID-only fallback.
func newExternalNative() (externalNative, string) {
	if runtime.GOOS == "darwin" {
		return nil, "native-bridge-not-built"
	}
	return nil, unsupportedPlatform
}
