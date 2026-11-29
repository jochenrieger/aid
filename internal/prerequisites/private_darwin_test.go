//go:build darwin && cgo

package prerequisites

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

func TestPrivateStateMetadata(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(dir, "auth.token")
	if err := os.WriteFile(token, nil, 0600); err != nil {
		t.Fatal(err)
	}
	in := inspection{host: NewSystem()}
	check := func(path string, kind EntryKind, uid int, want Presence) {
		t.Helper()
		mode := os.FileMode(0600)
		if kind == Directory {
			mode = 0700
		}
		if got := in.privateEntry(path, kind, mode, uid); got != want {
			t.Fatalf("%s: got %s, want %s", path, got, want)
		}
	}
	uid := os.Getuid()
	check(token, Regular, uid+1, Unsafe)
	if err := os.Chmod(token, 0644); err != nil {
		t.Fatal(err)
	}
	check(token, Regular, uid, Unsafe)
	if err := os.Chmod(token, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path string
		kind EntryKind
	}{{dir, Directory}, {token, Regular}} {
		for _, rule := range []string{"everyone deny execute", "everyone allow readattr"} {
			if err := exec.Command("/bin/chmod", "+a", rule, tc.path).Run(); err != nil {
				t.Fatal(err)
			}
			want := Present
			if rule == "everyone allow readattr" {
				want = Unsafe
			}
			check(tc.path, tc.kind, uid, want)
			if err := exec.Command("/bin/chmod", "-N", tc.path).Run(); err != nil {
				t.Fatal(err)
			}
		}
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(token, link); err != nil {
		t.Fatal(err)
	}
	check(link, Regular, uid, Unsafe)
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	check(fifo, Regular, uid, Unsafe)
}
