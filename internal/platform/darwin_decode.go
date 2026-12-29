//go:build darwin

package platform

import (
	"bytes"
	"encoding/binary"
	"net/netip"
	"time"
)

// These mirror the fixed-width rows the C bridge fills. Sizes are checked
// against the C definitions before the bridge is used.
type kernelProcess struct {
	PID, PPID int32
	UID       uint32
	Usec      int32
	Sec       int64
	Command   [17]byte
	State     uint8
	_         [6]byte
}
type kernelListener struct {
	Family, Port int32
	Mapped       uint8
	Address      [16]byte
	_            [3]byte
}
type kernelIdentity struct {
	UID  uint32
	Usec int32
	Sec  int64
	Name [33]byte
	_    [3]byte
	PPID int32
}

func terminated(b []byte) []byte {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	return append([]byte(nil), b...)
}

// startTime keeps the kernel's microsecond start identity.
func startTime(sec int64, usec int32) time.Time {
	if sec <= 0 || usec < 0 || usec >= 1_000_000 {
		return time.Time{}
	}
	return time.Unix(sec, int64(usec)*1000).UTC()
}

// darwinStateZombie is SZOMB in sys/proc.h. The cgo bridge checks this value
// against its SDK before use; shared rules receive only the portable fact.
const darwinStateZombie uint8 = 5

func (k kernelProcess) raw() RawProcess {
	return RawProcess{PID: int(k.PID), PPID: int(k.PPID), UID: int64(k.UID), Start: startTime(k.Sec, k.Usec), Command: terminated(k.Command[:]), Defunct: k.State == darwinStateZombie}
}
func (k kernelIdentity) raw() RawIdentity {
	return RawIdentity{PPID: int(k.PPID), UID: int64(k.UID), Start: startTime(k.Sec, k.Usec), Name: terminated(k.Name[:])}
}

// raw formats the bound address as the kernel stores it. A link-local scope
// embedded in the address bytes is not separated into a zone.
func (k kernelListener) raw() (RawListener, bool) {
	if k.Port < 1 || k.Port > 65535 {
		return RawListener{}, false
	}
	switch {
	case k.Family == 4:
		return RawListener{Family: "IPv4", Address: netip.AddrFrom4([4]byte(k.Address[12:])).String(), Port: int(k.Port)}, true
	case k.Family == 6 && k.Mapped != 0:
		// An IPv6 socket bound to an IPv4 address holds only the four bytes.
		mapped := [16]byte{10: 0xff, 11: 0xff}
		copy(mapped[12:], k.Address[12:])
		return RawListener{Family: "IPv6", Address: netip.AddrFrom16(mapped).String(), Port: int(k.Port)}, true
	case k.Family == 6:
		return RawListener{Family: "IPv6", Address: netip.AddrFrom16(k.Address).String(), Port: int(k.Port)}, true
	}
	return RawListener{}, false
}

// argv0 reads the first argument from a KERN_PROCARGS2 buffer: an argument
// count, the saved executable path, its terminator and padding to an
// eight-byte boundary, then the argument strings and the environment.
//
// The padding and an empty first argument are both NUL bytes. ps skips every
// NUL and so prints the next string, which can be an environment entry. Here
// more NULs than terminator and padding allow mean an empty first argument,
// which is not a label. A missing path or unterminated argument is none either.
func argv0(data []byte) ([]byte, bool) {
	if len(data) < 4 || int32(binary.NativeEndian.Uint32(data)) < 1 {
		return nil, false
	}
	rest := data[4:]
	path := bytes.IndexByte(rest, 0)
	if path <= 0 {
		return nil, false
	}
	rest = rest[path:]
	argument := bytes.TrimLeft(rest, "\x00")
	if len(rest)-len(argument) > 8-path%8 {
		return nil, false
	}
	end := bytes.IndexByte(argument, 0)
	if end <= 0 {
		return nil, false
	}
	return append([]byte(nil), argument[:end]...), true
}
