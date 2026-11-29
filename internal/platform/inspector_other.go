//go:build !(darwin && cgo)

package platform

import "runtime"

// newInspector reports why this build has no operating system interface. A
// macOS build without cgo lacks the bridge; other systems have no inspector
// yet. A later Linux or Windows inspector replaces this file for its system.
func newInspector() (Inspector, string) {
	if runtime.GOOS == "darwin" {
		return nil, "native-bridge-not-built"
	}
	return nil, unsupportedPlatform
}

func newPeerInspector() (PeerInspector, string) {
	_, reason := newInspector()
	return nil, reason
}

func newServiceInspector() (ServiceInspector, string) {
	_, reason := newInspector()
	return nil, reason
}
