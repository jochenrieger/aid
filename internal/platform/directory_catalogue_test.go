//go:build unix

package platform

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestCatalogueHeldRegularProofAndDirectoryLock(t *testing.T) {
	reader, root := nativeTree(t, "child")
	d, o := reader.OpenRoot(context.Background(), root)
	if o != Found {
		t.Fatal(o)
	}
	defer d.Close()
	h, ok := d.(CatalogueDirectory)
	if !ok {
		t.Fatal("missing descriptor API")
	}
	i, o := h.Identity()
	if o != Found || !i.Local || i.Inode == 0 || i.Birth.IsZero() {
		t.Fatal("missing held identity")
	}
	writeSource(t, filepath.Join(root, "regular"), "safe")
	if err := syscall.Mkfifo(filepath.Join(root, "fifo"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("regular", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"fifo", "link", "child"} {
		if f, o := h.OpenRegular(name); o == Found {
			f.Close()
			t.Fatalf("nonregular %s opened", name)
		}
	}
	f, o := h.OpenRegular("regular")
	if o != Found {
		t.Fatal(o)
	}
	raw, err := io.ReadAll(f)
	f.Close()
	if err != nil || string(raw) != "safe" {
		t.Fatal("regular read")
	}
	if f, o := h.CreateExclusive("regular"); o == Found {
		f.Close()
		t.Fatal("existing file overwritten")
	}
	for _, name := range []string{"../escape", "x/y", ".", ""} {
		if f, o := h.CreateExclusive(name); o == Found {
			f.Close()
			t.Fatal("noncomponent creation")
		}
	}
	lease, o := h.Lock()
	if o != Found {
		t.Fatal("initial lock")
	}
	d2, o := reader.OpenRoot(context.Background(), root)
	if o != Found {
		t.Fatal(o)
	}
	defer d2.Close()
	h2 := d2.(CatalogueDirectory)
	if second, o := h2.Lock(); o == Found {
		second.Close()
		t.Fatal("second writer lock")
	}
	// No lock pathname exists to unlink; inode ownership persists independently.
	entries, o := h.Entries(context.Background(), 20)
	if o != Found || len(entries) != 4 {
		t.Fatal("bounded listing", o, len(entries))
	}
	if _, o := h.Entries(context.Background(), 3); o != Limited {
		t.Fatal("entry bound not enforced")
	}
	lease.Close()
	second, o := h2.Lock()
	if o != Found {
		t.Fatal("lock not released")
	}
	second.Close()
}

func TestCatalogueFileProofUsesImmutableEntryAndHeldIdentity(t *testing.T) {
	reader, root := nativeTree(t, "child")
	d, o := reader.OpenRoot(context.Background(), root)
	if o != Found {
		t.Fatal(o)
	}
	defer d.Close()
	h := d.(CatalogueDirectory)
	source := filepath.Join(root, "source")
	writeSource(t, source, "original")
	info, o := h.EntryInfo("source")
	if o != Found {
		t.Fatal(o)
	}
	want, ok := info.Sys().(DirectoryIdentity)
	if !ok {
		t.Fatal("entry lacks immutable identity")
	}
	f, o := h.OpenRegular("source")
	if o != Found {
		t.Fatal(o)
	}
	defer f.Close()
	if h.VerifyFile("source", want, f) != Found {
		t.Fatal("held file proof failed")
	}
	for _, kind := range []string{"device", "inode", "birth"} {
		wrong := want
		switch kind {
		case "device":
			wrong.Device++
		case "inode":
			wrong.Inode++
		case "birth":
			wrong.Birth = wrong.Birth.Add(time.Nanosecond)
		}
		if h.VerifyFile("source", wrong, f) == Found {
			t.Fatal("mutable or ignored identity", kind)
		}
	}
	// In-place edits retain immutable identity. The owner separately checks the
	// content fingerprint and mutable source timestamps during capture.
	writeSource(t, source, "in-place update")
	if h.VerifyFile("source", want, f) != Found {
		t.Fatal("mutable metadata used as identity")
	}
	if err := os.Rename(source, source+"-old"); err != nil {
		t.Fatal(err)
	}
	writeSource(t, source, "replacement")
	if h.VerifyFile("source", want, f) == Found {
		t.Fatal("replaced path matched old held file")
	}
	fresh, o := h.OpenRegular("source")
	if o != Found {
		t.Fatal(o)
	}
	defer fresh.Close()
	if h.VerifyFile("source", want, fresh) == Found {
		t.Fatal("new file adopted old immutable identity")
	}
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("source-old", source); err != nil {
		t.Fatal(err)
	}
	if h.VerifyFile("source", want, f) == Found {
		t.Fatal("link to held file passed no-follow identity proof")
	}
}

func TestCatalogueDirectoryCloseDuringReads(t *testing.T) {
	reader, root := nativeTree(t, "child")
	d, outcome := reader.OpenRoot(t.Context(), root)
	if outcome != Found {
		t.Fatal(outcome)
	}
	dir := d.(CatalogueDirectory)
	var reads sync.WaitGroup
	for range 4 {
		reads.Go(func() {
			for range 100 {
				dir.Stat()
				dir.Identity()
				dir.EntryInfo("child")
				dir.Entries(t.Context(), 10)
				if child, o := dir.OpenChild("child"); o == Found {
					child.Close()
				}
			}
		})
	}
	dir.Close()
	reads.Wait()
	if _, result := dir.Stat(); result != Failed {
		t.Fatal("closed directory still has a live descriptor")
	}
}

func TestCatalogueNativeFileModeKeepsSpecialBits(t *testing.T) {
	reader, root := nativeTree(t, "child")
	child := filepath.Join(root, "child")
	special := os.ModeSetuid | os.ModeSetgid | os.ModeSticky
	if err := os.Chmod(child, 0700|special); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(child)
	if err != nil || info.Mode()&special != special {
		t.Fatalf("unable to set synthetic mode: %v, %v", info, err)
	}
	d, outcome := reader.OpenRoot(t.Context(), root)
	if outcome != Found {
		t.Fatal(outcome)
	}
	defer d.Close()
	dir := d.(CatalogueDirectory)
	got, outcome := dir.EntryInfo("child")
	if outcome != Found || got.Mode() != info.Mode() {
		t.Fatalf("native mode lost bits: %v, %v", got, outcome)
	}
	id, outcome := dir.Identity()
	var st syscall.Stat_t
	if err := syscall.Stat(root, &st); err != nil || outcome != Found || id.Device != uint64(uint32(st.Dev)) {
		t.Fatalf("native device differs from stat: %+v, %v, %v", id, outcome, err)
	}
	entry, outcome := dir.Stat()
	if outcome != Found || uint64(uint32(entry.Device)) != id.Device {
		t.Fatalf("directory bridges disagree on device: %+v, %v", entry, outcome)
	}
}
