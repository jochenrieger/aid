package platform

import "net"

// PeerInspector identifies the process that listens behind a connected Unix
// socket: its process ID from the connection, then its identity and the
// kernel-reported path of its executable. A caller reads the identity before
// and after the path, as for native rows. Unlike Inspector it may be used
// while a native scan runs.
type PeerInspector interface {
	PeerPID(conn *net.UnixConn) (int, Outcome)
	Identity(pid int) (RawIdentity, Outcome)
	Executable(pid int) ([]byte, Outcome)
}

// SystemPeerInspector returns this build's implementation, or nil and the
// reason: a macOS build without the bridge, or a system without an inspector.
func SystemPeerInspector() (PeerInspector, string) { return newPeerInspector() }

// UnsupportedPlatform is the reason reported where no inspector exists.
const UnsupportedPlatform = unsupportedPlatform

// ServiceInspector finds a local service process of one user by its kernel
// name and reads the facts needed to recognise it and its loopback endpoint.
// Like PeerInspector it may be used while a native scan runs.
type ServiceInspector interface {
	// Named lists the user's processes with this kernel name.
	Named(name string, uid int) ([]int, Outcome)
	Identity(pid int) (RawIdentity, Outcome)
	Executable(pid int) ([]byte, Outcome)
	// OpenPath returns the one path that contains marker among the files and
	// directories the process holds open. Gone means that there is none or
	// that the process has exited. Limited means no single answer: more than
	// one such path, too many descriptors to examine, or a descriptor that
	// could not be read. A deleted file still reports its former path.
	OpenPath(pid int, marker string) ([]byte, Outcome)
	// ListensOn reports whether the process holds a listening TCP socket
	// bound to exactly this address and port. Limited means that the
	// descriptor list may be incomplete, so "no" is not established.
	ListensOn(pid int, family, address string, port int) (bool, Outcome)
}

// SystemServiceInspector returns this build's implementation, or nil and the
// reason.
func SystemServiceInspector() (ServiceInspector, string) { return newServiceInspector() }
