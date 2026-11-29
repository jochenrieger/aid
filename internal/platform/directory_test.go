//go:build unix

package platform

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Native directory reads use synthetic trees below a private temporary
// directory only. No project or host directory is read beyond the
// components of that temporary path.

func TestDirectoryComponentsAreCleanAndBounded(t *testing.T) {
	cases := map[string]struct {
		path  string
		names string
		ok    bool
	}{
		"file system root": {"/", "", true},
		"nested":           {"/synthetic/projects/gallery", "synthetic projects gallery", true},
		"at the bound":     {strings.Repeat("/d", maxDirectoryComponents), strings.TrimSpace(strings.Repeat("d ", maxDirectoryComponents)), true},
		"over the bound":   {strings.Repeat("/d", maxDirectoryComponents+1), "", false},
		"too long":         {"/" + strings.Repeat("d", maxDirectoryPath), "", false},
		"long name":        {"/" + strings.Repeat("d", maxDirectoryName+1), "", false},
		"relative":         {"synthetic", "", false},
		"empty":            {"", "", false},
		"dot":              {"/synthetic/./gallery", "", false},
		"dot-dot":          {"/synthetic/../gallery", "", false},
		"repeated slash":   {"/synthetic//gallery", "", false},
		"trailing slash":   {"/synthetic/", "", false},
		"NUL":              {"/synthetic/gal\x00lery", "", false},
	}
	for name, c := range cases {
		names, ok := directoryComponents(c.path)
		if ok != c.ok || strings.Join(names, " ") != c.names {
			t.Errorf("%s: components = %q, %v", name, names, ok)
		}
	}
}

// fakeDirectory is a synthetic directory: children by name. It counts the
// handles not closed yet.
type fakeDirectory struct {
	children map[string]*fakeDirectory
	open     *int
}

func (d *fakeDirectory) Stat() (DirectoryEntry, Outcome) {
	return DirectoryEntry{Directory: true}, Found
}
func (d *fakeDirectory) Lstat(name string) (DirectoryEntry, Outcome) {
	if _, ok := d.children[name]; ok {
		return DirectoryEntry{Directory: true}, Found
	}
	return DirectoryEntry{}, Gone
}
func (d *fakeDirectory) OpenChild(name string) (Directory, Outcome) {
	child, ok := d.children[name]
	if !ok {
		return nil, Gone
	}
	*d.open++
	return &fakeDirectory{children: child.children, open: d.open}, Found
}
func (d *fakeDirectory) Close() { *d.open-- }

func TestOpenPathClosesEveryDirectoryItLeaves(t *testing.T) {
	open := 0
	tree := &fakeDirectory{open: &open, children: map[string]*fakeDirectory{
		"synthetic": {children: map[string]*fakeDirectory{"gallery": {}}},
	}}
	root := func() (Directory, Outcome) {
		open++
		return &fakeDirectory{children: tree.children, open: &open}, Found
	}
	d, outcome := openPath(context.Background(), "/synthetic/gallery", root)
	if outcome != Found || open != 1 {
		t.Fatalf("open = %v with %d handles", outcome, open)
	}
	d.Close()
	if d, outcome := openPath(context.Background(), "/synthetic/absent", root); d != nil || outcome != Gone || open != 0 {
		t.Fatalf("absent = %v with %d handles", outcome, open)
	}
	if d, outcome := openPath(context.Background(), "/synthetic//gallery", root); d != nil || outcome != Failed || open != 0 {
		t.Fatalf("unclean = %v with %d handles", outcome, open)
	}
	// A context that ends between components ends the open.
	ctx, cancel := context.WithCancel(context.Background())
	steps := 0
	canceling := func() (Directory, Outcome) {
		d, o := root()
		return &cancelDirectory{Directory: d, cancel: cancel, steps: &steps}, o
	}
	if d, outcome := openPath(ctx, "/synthetic/gallery", canceling); d != nil || outcome != Failed || open != 0 {
		t.Fatalf("canceled = %v with %d handles", outcome, open)
	}
	if steps != 1 {
		t.Fatalf("opened %d components after the context ended", steps)
	}
}

// cancelDirectory ends its context on its first child open.
type cancelDirectory struct {
	Directory
	cancel func()
	steps  *int
}

func (d *cancelDirectory) OpenChild(name string) (Directory, Outcome) {
	*d.steps++
	d.cancel()
	child, o := d.Directory.OpenChild(name)
	if o != Found {
		return nil, o
	}
	return &cancelDirectory{Directory: child, cancel: d.cancel, steps: d.steps}, o
}

// nativeTree returns the native reader and a synthetic directory with the
// given subdirectories.
func nativeTree(t *testing.T, dirs ...string) (DirectoryReader, string) {
	t.Helper()
	reader, reason := SystemDirectoryReader()
	if reader == nil {
		t.Skip("no native directory reader: " + reason)
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "gallery")
	for _, dir := range append([]string{""}, dirs...) {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return reader, root
}

func identityAt(t *testing.T, path string) DirectoryEntry {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	st := info.Sys().(*syscall.Stat_t)
	return DirectoryEntry{Device: int64(st.Dev), Inode: uint64(st.Ino), Directory: info.IsDir()}
}

func TestNativeDirectoriesReadWithoutFollowing(t *testing.T) {
	reader, root := nativeTree(t, "web/src")
	if err := os.Symlink("web", filepath.Join(root, "linked")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "file"), []byte("synthetic\n"), 0600); err != nil {
		t.Fatal(err)
	}
	d, outcome := reader.OpenRoot(context.Background(), root)
	if outcome != Found {
		t.Fatalf("root = %v", outcome)
	}
	defer d.Close()
	if got, outcome := d.Stat(); outcome != Found || got != identityAt(t, root) {
		t.Fatalf("root stat = %+v, %v", got, outcome)
	}
	if got, outcome := d.Lstat("web"); outcome != Found || got != identityAt(t, filepath.Join(root, "web")) {
		t.Fatalf("web = %+v, %v", got, outcome)
	}
	// The link is read as a link, not as the directory it names.
	if got, outcome := d.Lstat("linked"); outcome != Found || got.Directory || got == identityAt(t, filepath.Join(root, "web")) {
		t.Fatalf("linked = %+v, %v", got, outcome)
	}
	if _, outcome := d.Lstat("absent"); outcome != Gone {
		t.Fatalf("absent = %v", outcome)
	}
	for _, name := range []string{"", ".", "..", "web/src", "we\x00b"} {
		if _, outcome := d.Lstat(name); outcome != Failed {
			t.Fatalf("Lstat(%q) = %v", name, outcome)
		}
		if child, outcome := d.OpenChild(name); child != nil || outcome != Failed {
			t.Fatalf("OpenChild(%q) = %v", name, outcome)
		}
	}
	web, outcome := d.OpenChild("web")
	if outcome != Found {
		t.Fatalf("open web = %v", outcome)
	}
	if got, _ := web.Stat(); got != identityAt(t, filepath.Join(root, "web")) {
		t.Fatalf("opened web = %+v", got)
	}
	web.Close()
	if _, outcome := web.Stat(); outcome != Failed {
		t.Fatalf("closed handle = %v", outcome)
	}
	for _, name := range []string{"linked", "file", "absent"} {
		if child, outcome := d.OpenChild(name); child != nil || outcome == Found {
			t.Fatalf("OpenChild(%q) = %v", name, outcome)
		}
	}
}

// A link in place of the root, or of any component above it, is not
// opened, though it leads to the same directory.
func TestNativeOpenRootRefusesALinkedComponent(t *testing.T) {
	reader, root := nativeTree(t, "web")
	if err := os.Rename(root, root+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("gallery-old", root); err != nil {
		t.Fatal(err)
	}
	if d, outcome := reader.OpenRoot(context.Background(), root); d != nil || outcome == Found {
		t.Fatalf("linked root = %v", outcome)
	}
	if d, outcome := reader.OpenRoot(context.Background(), root+"/web"); d != nil || outcome == Found {
		t.Fatalf("below a linked root = %v", outcome)
	}
	if d, outcome := reader.OpenRoot(context.Background(), root+"-old/web"); outcome != Found {
		t.Fatalf("unlinked = %v", outcome)
	} else {
		d.Close()
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if d, outcome := reader.OpenRoot(ctx, root+"-old"); d != nil || outcome != Failed {
		t.Fatalf("canceled = %v", outcome)
	}
}

func TestNativeOpenNeverBlocksOnAFifo(t *testing.T) {
	reader, root := nativeTree(t)
	if err := syscall.Mkfifo(filepath.Join(root, "pipe"), 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan Outcome, 2)
	go func() {
		_, outcome := reader.OpenRoot(context.Background(), filepath.Join(root, "pipe"))
		done <- outcome
	}()
	go func() {
		d, outcome := reader.OpenRoot(context.Background(), root)
		if outcome == Found {
			_, outcome = d.OpenChild("pipe")
			d.Close()
		}
		done <- outcome
	}()
	for i := 0; i < 2; i++ {
		select {
		case outcome := <-done:
			if outcome == Found {
				t.Fatal("a FIFO was opened as a directory")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the open blocked on a FIFO")
		}
	}
}
