//go:build unix

package platform

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// Source reads use synthetic trees below a private temporary directory
// only, as the directory tests do.

func sourceRoot(t *testing.T, reader DirectoryReader, root string) SourceDirectory {
	t.Helper()
	d, outcome := reader.OpenRoot(context.Background(), root)
	if outcome != Found {
		t.Fatalf("root = %v", outcome)
	}
	t.Cleanup(d.Close)
	source, ok := d.(SourceDirectory)
	if !ok {
		t.Fatal("the native directory cannot read files")
	}
	return source
}

func writeSource(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestSourceDirectoryReadsRegularFilesWithinTheBound(t *testing.T) {
	reader, root := nativeTree(t, "web")
	writeSource(t, filepath.Join(root, "config"), "synthetic\n")
	d := sourceRoot(t, reader, root)
	if data, outcome := d.ReadFile("config", 10); outcome != Found || string(data) != "synthetic\n" {
		t.Fatalf("config = %q, %v", data, outcome)
	}
	if _, outcome := d.ReadFile("config", 9); outcome != Limited {
		t.Fatalf("over the bound = %v", outcome)
	}
	if _, outcome := d.ReadFile("absent", 10); outcome != Gone {
		t.Fatalf("absent = %v", outcome)
	}
	// A directory is not a source file.
	if _, outcome := d.ReadFile("web", 10); outcome != Failed {
		t.Fatalf("directory = %v", outcome)
	}
	for _, name := range []string{"", ".", "..", "web/config", "a\x00b"} {
		if _, outcome := d.ReadFile(name, 10); outcome != Failed {
			t.Fatalf("%q = %v", name, outcome)
		}
	}
	if os.Geteuid() != 0 {
		writeSource(t, filepath.Join(root, "closed"), "synthetic\n")
		if err := os.Chmod(filepath.Join(root, "closed"), 0); err != nil {
			t.Fatal(err)
		}
		if _, outcome := d.ReadFile("closed", 10); outcome != Denied {
			t.Fatalf("unreadable = %v", outcome)
		}
	}
	d.Close()
	if _, outcome := d.ReadFile("config", 10); outcome != Failed {
		t.Fatalf("closed handle = %v", outcome)
	}
	if _, outcome := d.Names(10); outcome != Failed {
		t.Fatalf("closed handle names = %v", outcome)
	}
}

// A link, even a stable one naming the same file, and a FIFO are refused
// by the open itself, which does not block.
func TestSourceDirectoryRefusesLinksAndFIFOs(t *testing.T) {
	reader, root := nativeTree(t)
	writeSource(t, filepath.Join(root, "saved"), "synthetic\n")
	if err := os.Symlink("saved", filepath.Join(root, "config")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(root, "pipe"), 0600); err != nil {
		t.Fatal(err)
	}
	d := sourceRoot(t, reader, root)
	if _, outcome := d.ReadFile("config", 100); outcome != Failed {
		t.Fatalf("link = %v", outcome)
	}
	done := make(chan Outcome, 1)
	go func() {
		_, outcome := d.ReadFile("pipe", 100)
		done <- outcome
	}()
	select {
	case outcome := <-done:
		if outcome != Failed {
			t.Fatalf("FIFO = %v", outcome)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the FIFO open blocked")
	}
}

// An entry read as a regular file or a directory and then replaced by a
// link to that very entry is refused by its open: the read before proves
// nothing about the open.
func TestSourceDirectoryRefusesSameEntryLinksAfterLstat(t *testing.T) {
	reader, root := nativeTree(t, "web")
	writeSource(t, filepath.Join(root, "config"), "synthetic\n")
	d := sourceRoot(t, reader, root)
	relink := func(name string) DirectoryEntry {
		before, outcome := d.Lstat(name)
		if outcome != Found {
			t.Fatalf("%s before = %v", name, outcome)
		}
		if err := os.Rename(filepath.Join(root, name), filepath.Join(root, "saved-"+name)); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("saved-"+name, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
		if identityAt(t, filepath.Join(root, "saved-"+name)) != before {
			t.Fatalf("%s: the link does not name the same entry", name)
		}
		return before
	}
	relink("config")
	if _, outcome := d.ReadFile("config", 100); outcome != Failed {
		t.Fatalf("relinked file = %v", outcome)
	}
	relink("web")
	if child, outcome := d.OpenChild("web"); outcome == Found {
		child.Close()
		t.Fatal("a relinked directory was opened")
	}
}

func TestSourceDirectoryNamesAreBounded(t *testing.T) {
	reader, root := nativeTree(t, "web")
	want := []string{"web"}
	for i := 0; i < 5; i++ {
		name := "file-" + strconv.Itoa(i)
		writeSource(t, filepath.Join(root, name), "")
		want = append(want, name)
	}
	sort.Strings(want)
	d := sourceRoot(t, reader, root)
	for range 2 {
		names, outcome := d.Names(6)
		sort.Strings(names)
		if outcome != Found || len(names) != len(want) {
			t.Fatalf("names = %v, %v", names, outcome)
		}
		for i := range want {
			if names[i] != want[i] {
				t.Fatalf("names = %v", names)
			}
		}
	}
	if _, outcome := d.Names(5); outcome != Limited {
		t.Fatalf("one extra entry = %v", outcome)
	}
	child, outcome := d.OpenChild("web")
	if outcome != Found {
		t.Fatalf("web = %v", outcome)
	}
	defer child.Close()
	if names, outcome := child.(SourceDirectory).Names(0); outcome != Found || len(names) != 0 {
		t.Fatalf("empty = %v, %v", names, outcome)
	}
}
