//go:build darwin && cgo

package platform

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/model"
)

// Every filesystem test selects an authored temporary account home. The
// production account resolver and real LaunchAgents directory are never read.
func authoredDefinitionInspector(t *testing.T) (*definitionInspector, string) {
	t.Helper()
	if os.Getuid() == 0 {
		t.Skip("real descriptor owner test requires nonroot current UID")
	}
	home := t.TempDir()
	// macOS temporary-directory aliases can contain /var. Canonicalize only
	// this explicitly authored test scope, never the production account home.
	var err error
	home, err = filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, "Library", "LaunchAgents"), 0700); err != nil {
		t.Fatal(err)
	}
	return &definitionInspector{account: func() (definitionAccount, error) {
		return definitionAccount{uid: int64(os.Getuid()), euid: int64(os.Geteuid()), home: home}, nil
	}, openHome: openDefinitionHome}, home
}

func TestDarwinDefinitionDescriptorReads(t *testing.T) {
	d, home := authoredDefinitionInspector(t)
	file := filepath.Join(home, "Library", "LaunchAgents", "synthetic.plist")
	if err := os.WriteFile(file, []byte("bplist00synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	out := d.InspectDefinitions(context.Background())
	if out.Availability != model.OK || !out.Complete || len(out.Entries) != 1 || out.Entries[0].Present == nil || string(out.Entries[0].Data) != "bplist00synthetic" {
		t.Fatal("anchored regular read failed")
	}
	if err := os.RemoveAll(filepath.Join(home, "Library", "LaunchAgents")); err != nil {
		t.Fatal(err)
	}
	out = d.InspectDefinitions(context.Background())
	if out.Availability != model.OK || !out.Complete || len(out.Entries) != 0 {
		t.Fatal("verified absent directory failed")
	}
}

func TestDarwinDefinitionNoLinksOrSpecialFiles(t *testing.T) {
	for _, which := range []string{"home", "library", "directory", "file", "fifo"} {
		t.Run(which, func(t *testing.T) {
			d, home := authoredDefinitionInspector(t)
			dir := filepath.Join(home, "Library", "LaunchAgents")
			target := filepath.Join(home, "authored-target")
			if err := os.WriteFile(target, []byte("private-authored"), 0600); err != nil {
				t.Fatal(err)
			}
			switch which {
			case "home":
				alias := filepath.Join(home, "alias")
				if err := os.Symlink(home, alias); err != nil {
					t.Fatal(err)
				}
				d.account = func() (definitionAccount, error) {
					return definitionAccount{uid: int64(os.Getuid()), euid: int64(os.Geteuid()), home: alias}, nil
				}
			case "library":
				if err := os.RemoveAll(filepath.Join(home, "Library")); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(home, filepath.Join(home, "Library")); err != nil {
					t.Fatal(err)
				}
			case "directory":
				if err := os.Remove(dir); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(home, dir); err != nil {
					t.Fatal(err)
				}
			case "file":
				if err := os.Symlink(target, filepath.Join(dir, "link.plist")); err != nil {
					t.Fatal(err)
				}
			case "fifo":
				if err := syscall.Mkfifo(filepath.Join(dir, "pipe.plist"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			started := time.Now()
			out := d.InspectDefinitions(context.Background())
			if time.Since(started) > time.Second {
				t.Fatal("special file stalled")
			}
			if which == "file" || which == "fifo" {
				if out.Availability != model.Partial || len(out.Entries) != 1 || out.Entries[0].Present != nil || out.Entries[0].Data != nil {
					t.Fatal("special candidate supplied evidence")
				}
			} else if out.Availability != model.OutOfScope || len(out.Entries) != 0 {
				t.Fatal("directory link accepted")
			}
		})
	}
}

type swappingDefinitionHandle struct {
	definitionHandle
	beforeOpen func(string)
}

func (h swappingDefinitionHandle) OpenChild(name string, directory bool) (definitionHandle, error) {
	h.beforeOpen(name)
	return h.definitionHandle.OpenChild(name, directory)
}

func TestDarwinDefinitionRejectsEntrySwapToFIFO(t *testing.T) {
	d, home := authoredDefinitionInspector(t)
	dir := filepath.Join(home, "Library", "LaunchAgents")
	file := filepath.Join(dir, "swap.plist")
	if err := os.WriteFile(file, []byte("authored"), 0600); err != nil {
		t.Fatal(err)
	}
	h, err := openDefinitionHome(home)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	l, err := openDefinitionDirectory(h, "Library")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	a, err := openDefinitionDirectory(l, "LaunchAgents")
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	swap := swappingDefinitionHandle{definitionHandle: a, beforeOpen: func(string) {
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Mkfifo(file, 0600); err != nil {
			t.Fatal(err)
		}
	}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	entry, _ := readDefinitionEntry(ctx, swap, "swap.plist", DefinitionMaxTotalBytes)
	if entry.Present != nil || entry.Data != nil || !definitionHasIssue(entry.Issues, "definition-file-changed") {
		t.Fatal("entry swap was accepted")
	}
	_ = d
}

func TestDefinitionOperationsKeepDescriptorNonblocking(t *testing.T) {
	path, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "child"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	dir, err := definitionOpen(-1, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	check := func(h *darwinDefinitionHandle) {
		t.Helper()
		if err := h.controlFD(func(fd int) error {
			flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFL, 0)
			if errno != 0 {
				return errno
			}
			if flags&syscall.O_NONBLOCK == 0 {
				t.Error("operations cleared O_NONBLOCK")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if !dir.Local() {
		t.Fatal("synthetic directory is not local")
	}
	child, err := dir.OpenChild("child", false)
	if err != nil {
		t.Fatal(err)
	}
	defer child.Close()
	metadata, err := child.Info()
	if err != nil || !metadata.regular {
		t.Fatal("unable to stat child", err)
	}
	atParent, err := dir.ChildInfo("child")
	if err != nil || atParent != metadata {
		t.Fatal("the held child and relative stat disagree", err)
	}
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil || metadata.device != uint64(uint32(st.Dev)) {
		t.Fatal("definition device differs from stat", err)
	}
	check(dir)
	check(child.(*darwinDefinitionHandle))
}
