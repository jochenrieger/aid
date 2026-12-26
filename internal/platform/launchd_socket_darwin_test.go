//go:build darwin && cgo

package platform

import (
	"syscall"
	"testing"
)

func TestActivatedListener(t *testing.T) {
	for _, tc := range []string{"valid", "no sockets", "extra socket", "wrong port", "wildcard", "datagram"} {
		t.Run(tc, func(t *testing.T) {
			kind := syscall.SOCK_STREAM
			if tc == "datagram" {
				kind = syscall.SOCK_DGRAM
			}
			fd, err := syscall.Socket(syscall.AF_INET, kind, 0)
			if err != nil {
				t.Fatal(err)
			}
			ip := [4]byte{127, 0, 0, 1}
			if tc == "wildcard" {
				ip = [4]byte{}
			}
			if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: ip}); err != nil {
				syscall.Close(fd)
				t.Fatal(err)
			}
			if tc == "valid" {
				if err := syscall.Listen(fd, 1); err != nil {
					t.Fatal(err)
				}
			}
			addr, err := syscall.Getsockname(fd)
			if err != nil {
				t.Fatal(err)
			}
			port := addr.(*syscall.SockaddrInet4).Port
			fds := []int32{int32(fd)}
			switch tc {
			case "no sockets":
				syscall.Close(fd)
				fds = nil
			case "extra socket":
				other, err := syscall.Dup(fd)
				if err != nil {
					t.Fatal(err)
				}
				fds = append(fds, int32(other))
			case "wrong port":
				port++
			}
			l, err := activatedListener(fds, port)
			if l != nil {
				defer l.Close()
			}
			if (err == nil) != (tc == "valid") {
				t.Fatal("unexpected listener", l, err)
			}
			for _, n := range fds {
				if _, err := syscall.Getsockname(int(n)); err != syscall.EBADF {
					t.Fatal("activation leaked a descriptor", n, err)
				}
			}
		})
	}
}
