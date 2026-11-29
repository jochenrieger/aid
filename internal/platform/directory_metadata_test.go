//go:build unix

package platform

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

func TestMetadataDirectoryRegularModeAndNoReplace(t *testing.T) {
	reader, root := nativeTree(t, "child")
	d := sourceRoot(t, reader, root).(MetadataDirectory)
	if d.MetadataParent() != Found {
		t.Fatal("safe parent refused")
	}
	writeSource(t, filepath.Join(root, "source"), "original")
	if err := os.Chmod(filepath.Join(root, "source"), 0644); err != nil {
		t.Fatal(err)
	}
	f, o := d.OpenRegular("source")
	if o != Found {
		t.Fatal(o)
	}
	defer f.Close()
	proof, o := d.MetadataFile(f)
	if o != Found || proof.Identity.Perm != 0644 || proof.Size != 8 || d.VerifyFile("source", proof.Identity, f) != Found {
		t.Fatal("regular source not proved", proof, o)
	}
	stage, o := d.CreateExclusive("stage")
	if o != Found {
		t.Fatal(o)
	}
	stage.Close()
	if d.PublishMetadataNoReplace("stage", "source") == Found {
		t.Fatal("existing destination replaced")
	}
	if d.PublishMetadataNoReplace("stage", "new") != Found {
		t.Fatal("absent regular destination refused")
	}
	for _, name := range []string{"", "..", "child/source"} {
		if d.PublishMetadataNoReplace("new", name) == Found {
			t.Fatal("invalid component accepted")
		}
	}
	d.Close()
	if d.MetadataParent() == Found {
		t.Fatal("closed parent accepted")
	}
	if _, o := d.MetadataFile(f); o == Found {
		t.Fatal("closed metadata file accepted")
	}
}
func TestMetadataDirectoryRejectsHardlinksModesSymlinksAndFIFO(t *testing.T) {
	reader, root := nativeTree(t, "child")
	d := sourceRoot(t, reader, root).(MetadataDirectory)
	writeSource(t, filepath.Join(root, "source"), "synthetic")
	if err := os.Link(filepath.Join(root, "source"), filepath.Join(root, "hard")); err != nil {
		t.Fatal(err)
	}
	f, o := d.OpenRegular("source")
	if o != Found {
		t.Fatal(o)
	}
	defer f.Close()
	if _, o := d.MetadataFile(f); o == Found {
		t.Fatal("hardlinked source accepted")
	}
	if err := os.Remove(filepath.Join(root, "hard")); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []os.FileMode{0664, 0666, os.ModeSetuid | 0644, os.ModeSetgid | 0644} {
		if err := os.Chmod(filepath.Join(root, "source"), mode); err != nil {
			t.Fatal(err)
		}
		if _, o := d.MetadataFile(f); o == Found {
			t.Fatal("unsupported mode accepted", mode)
		}
	}
	if err := os.Symlink(filepath.Join(root, "source"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if _, o := d.OpenRegular("link"); o == Found {
		t.Fatal("symlink accepted")
	}
	if err := syscall.Mkfifo(filepath.Join(root, "fifo"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, o := d.OpenRegular("fifo"); o == Found {
		t.Fatal("FIFO accepted")
	}
	if err := os.Chmod(root, 0775); err != nil {
		t.Fatal(err)
	}
	if d.MetadataParent() == Found {
		t.Fatal("foreign writable parent accepted")
	}
}

func TestMetadataDirectoryPreservesSupportedProvenanceAndRefusesACL(t *testing.T) {
	reader, root := nativeTree(t, "child")
	d := sourceRoot(t, reader, root).(MetadataDirectory)
	writeSource(t, filepath.Join(root, "source"), "synthetic")
	f, o := d.OpenRegular("source")
	if o != Found {
		t.Fatal(o)
	}
	defer f.Close()
	before, o := d.MetadataFile(f)
	if o != Found {
		t.Fatal(o)
	}
	temp, o := d.CreateExclusive("new")
	if o != Found {
		t.Fatal(o)
	}
	defer temp.Close()
	if d.PrepareMetadata(temp, before) != Found {
		t.Fatal("supported metadata could not be copied")
	}
	after, o := d.MetadataFile(temp)
	if o != Found || after.Identity.Perm != before.Identity.Perm || after.Provenance != before.Provenance {
		t.Fatal("supported metadata changed")
	}
	// Fixed system utilities operate only on this authored fixture. No project
	// command, real source or home ACL is read or changed.
	if err := exec.Command("/bin/chmod", "+a", "everyone allow read", filepath.Join(root, "source")).Run(); err != nil {
		t.Fatal("authored ACL setup", err)
	}
	if _, o := d.MetadataFile(f); o == Found {
		t.Fatal("read-only ACL silently discarded on source replacement")
	}
	if err := exec.Command("/bin/chmod", "+a", "everyone allow add_file", root).Run(); err != nil {
		t.Fatal("authored parent ACL setup", err)
	}
	if d.MetadataParent() == Found {
		t.Fatal("parent ACL accepted")
	}
}
func TestMetadataDirectoryRejectsUnknownXattrs(t *testing.T) {
	reader, root := nativeTree(t, "child")
	d := sourceRoot(t, reader, root).(MetadataDirectory)
	writeSource(t, filepath.Join(root, "source"), "synthetic")
	if err := exec.Command("/usr/bin/xattr", "-w", "local.aid.synthetic", "synthetic", filepath.Join(root, "source")).Run(); err != nil {
		t.Fatal("authored xattr setup", err)
	}
	f, o := d.OpenRegular("source")
	if o != Found {
		t.Fatal(o)
	}
	defer f.Close()
	if _, o := d.MetadataFile(f); o == Found {
		t.Fatal("unknown xattr accepted")
	}
}
