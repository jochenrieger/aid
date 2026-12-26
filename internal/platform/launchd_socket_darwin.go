//go:build darwin && cgo

package platform

/*
#include <launch.h>
#include <stdlib.h>
*/
import "C"

import (
	"errors"
	"net"
	"os"
	"syscall"
	"unsafe"
)

// LaunchdListener takes ownership of exactly one named launchd socket.
func LaunchdListener(name string, port int) (net.Listener, error) {
	key := C.CString(name)
	defer C.free(unsafe.Pointer(key))
	var fds *C.int
	var count C.size_t
	if rc := C.launch_activate_socket(key, &fds, &count); rc != 0 {
		return nil, syscall.Errno(rc)
	}
	defer C.free(unsafe.Pointer(fds))
	return activatedListener(unsafe.Slice((*int32)(unsafe.Pointer(fds)), count), port)
}

func activatedListener(fds []int32, port int) (net.Listener, error) {
	if len(fds) != 1 {
		for _, fd := range fds {
			syscall.Close(int(fd))
		}
		return nil, errors.New("expected exactly one launchd socket")
	}
	fd := int(fds[0])
	syscall.CloseOnExec(fd)
	file := os.NewFile(uintptr(fd), "launchd listener")
	defer file.Close()
	addr, err := syscall.Getsockname(fd)
	ip, ok := addr.(*syscall.SockaddrInet4)
	if err != nil || !ok || ip.Addr != [4]byte{127, 0, 0, 1} || ip.Port != port || port == 0 {
		return nil, errors.New("launchd socket does not match the IPv4 loopback port")
	}
	kind, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_TYPE)
	if err != nil || kind != syscall.SOCK_STREAM {
		return nil, errors.New("launchd socket is not a stream")
	}
	return net.FileListener(file)
}
