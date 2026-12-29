//go:build darwin

package platform

import (
	"encoding/binary"
	"testing"
	"time"
)

func procargs(nargs uint32, parts ...string) []byte {
	data := binary.NativeEndian.AppendUint32(nil, nargs)
	for _, part := range parts {
		data = append(data, part...)
	}
	return data
}

func TestArgumentAreaFirstArgument(t *testing.T) {
	for _, test := range []struct {
		name string
		data []byte
		want string
		ok   bool
	}{
		{"padded", procargs(2, "/fixture/bin/tool\x00\x00\x00\x00\x00\x00\x00", "-tool\x00", "--flag\x00", "KEY=value\x00"), "-tool", true},
		{"aligned-path", procargs(1, "/fixture\x00\x00\x00\x00\x00\x00\x00\x00", "tool\x00"), "tool", true},
		{"no-padding", procargs(1, "/fixtur\x00", "tool\x00"), "tool", true},
		// An empty first argument adds one NUL beyond the padding. The string
		// after it is an environment entry or a later argument, not a label.
		{"empty-first-argument-before-environment", procargs(1, "/fixture/x\x00\x00\x00\x00\x00\x00", "\x00", "SECRET=value\x00"), "", false},
		{"empty-first-argument-before-argument", procargs(2, "/fixtur\x00", "\x00", "second\x00"), "", false},
		{"missing-path", procargs(1, "\x00\x00KEY=value\x00"), "", false},
		{"spaces-and-bytes", procargs(1, "/fixture/x\x00", " a\tb \xc3\xbc\x00"), " a\tb \xc3\xbc", true},
		{"no-arguments", procargs(0, "/fixture/x\x00", "KEY=value\x00"), "", false},
		{"negative-count", procargs(0xffffffff, "/fixture/x\x00", "a\x00"), "", false},
		{"unterminated-path", procargs(1, "/fixture/x"), "", false},
		{"only-padding", procargs(1, "/fixture/x\x00\x00\x00"), "", false},
		{"unterminated-argument", procargs(1, "/fixture/x\x00", "tail"), "", false},
		{"short", []byte{1, 0}, "", false},
		{"empty", nil, "", false},
	} {
		got, ok := argv0(test.data)
		if ok != test.ok || string(got) != test.want {
			t.Fatalf("%s: %q %v", test.name, got, ok)
		}
	}
}

func TestKernelRowsDecode(t *testing.T) {
	loopback := [16]byte{12: 127, 15: 1}
	linkLocal := [16]byte{0: 0xfe, 1: 0x80, 3: 1, 15: 1}
	for _, test := range []struct {
		row     kernelListener
		family  string
		address string
		ok      bool
	}{
		{kernelListener{Family: 4, Port: 8080, Address: loopback}, "IPv4", "127.0.0.1", true},
		{kernelListener{Family: 4, Port: 8080}, "IPv4", "0.0.0.0", true},
		{kernelListener{Family: 6, Port: 8080}, "IPv6", "::", true},
		{kernelListener{Family: 6, Port: 8080, Address: [16]byte{15: 1}}, "IPv6", "::1", true},
		{kernelListener{Family: 6, Port: 8080, Mapped: 1, Address: loopback}, "IPv6", "::ffff:127.0.0.1", true},
		{kernelListener{Family: 6, Port: 8080, Address: linkLocal}, "IPv6", "fe80:1::1", true},
		{kernelListener{Family: 4, Port: 0, Address: loopback}, "", "", false},
		{kernelListener{Family: 4, Port: 65536, Address: loopback}, "", "", false},
		{kernelListener{Family: 2, Port: 8080, Address: loopback}, "", "", false},
	} {
		got, ok := test.row.raw()
		if ok != test.ok || got.Family != test.family || got.Address != test.address || ok && got.Port != int(test.row.Port) {
			t.Fatalf("%+v: %+v %v", test.row, got, ok)
		}
	}
	process := kernelProcess{PID: 12, PPID: 1, UID: 501, Sec: 1790944468, Usec: 111379, Command: [17]byte{'n', 'o', 'd', 'e', 0, 'x'}}.raw()
	if process.PID != 12 || process.PPID != 1 || process.UID != 501 || string(process.Command) != "node" || !process.Start.Equal(time.Date(2026, 10, 2, 12, 34, 28, 111379000, time.UTC)) {
		t.Fatalf("%+v", process)
	}
	full := kernelIdentity{PPID: 1, UID: 501, Sec: 1790944468, Usec: 999999}
	for i := range full.Name {
		full.Name[i] = 'a'
	}
	if identity := full.raw(); identity.PPID != 1 || len(identity.Name) != 33 || identity.Start.Nanosecond() != 999999000 {
		t.Fatalf("%+v", identity)
	}
	for _, invalid := range []struct {
		sec  int64
		usec int32
	}{{0, 0}, {-1, 0}, {1, -1}, {1, 1_000_000}} {
		if !startTime(invalid.sec, invalid.usec).IsZero() {
			t.Fatal(invalid)
		}
	}
}

func TestKernelProcessZombieFact(t *testing.T) {
	for _, state := range []uint8{0, 1, 2, 3, 4, 5, 6, 255} {
		row := kernelProcess{PID: 12, UID: 501, Sec: 1790944468, State: state}
		if got := row.raw(); got.Defunct != (state == darwinStateZombie) {
			t.Fatal("kernel process state was not mapped to the exact zombie fact")
		}
	}
}
