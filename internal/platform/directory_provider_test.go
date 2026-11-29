package platform

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func providerFixture(t *testing.T) (ProviderDirectory, string) {
	t.Helper()
	reader, reason := SystemDirectoryReader()
	if reader == nil {
		t.Skip(reason)
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(base, 0700); err != nil {
		t.Fatal(err)
	}
	dir, o := reader.OpenRoot(context.Background(), base)
	if o != Found {
		t.Fatal(o)
	}
	h, ok := dir.(ProviderDirectory)
	if !ok {
		dir.Close()
		t.Fatal("native provider capability absent")
	}
	t.Cleanup(h.Close)
	return h, base
}
func TestProviderExclusiveDirectoryPublication(t *testing.T) {
	h, base := providerFixture(t)
	if h.Protected() != Found {
		t.Fatal("private fixture ACL refused")
	}
	if h.MkdirExclusive("stage") != Found || h.MkdirExclusive("stage") == Found {
		t.Fatal("mkdir replaced existing")
	}
	child, o := h.OpenChild("stage")
	if o != Found {
		t.Fatal(o)
	}
	defer child.Close()
	before, _ := child.(CatalogueDirectory).Identity()
	if h.PublishNoReplace("stage", "final") != Found {
		t.Fatal("publish refused")
	}
	after, o := h.OpenChild("final")
	if o != Found {
		t.Fatal(o)
	}
	defer after.Close()
	got, _ := after.(CatalogueDirectory).Identity()
	if before.Device != got.Device || before.Inode != got.Inode || !before.Birth.Equal(got.Birth) {
		t.Fatal("publication changed inode")
	}
	if h.MkdirExclusive("other") != Found || h.PublishNoReplace("other", "final") == Found {
		t.Fatal("collision overwritten")
	}
	if _, err := os.Stat(filepath.Join(base, "other")); err != nil {
		t.Fatal("collision removed source", err)
	}
	for _, name := range []string{"", ".", "..", "a/b"} {
		if h.MkdirExclusive(name) == Found || h.PublishNoReplace("other", name) == Found {
			t.Fatal("invalid component accepted")
		}
	}
}
func TestProviderHeldParentDoesNotWriteReplacement(t *testing.T) {
	reader, _ := SystemDirectoryReader()
	if reader == nil {
		t.Skip("native only")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(base, "parent")
	if err = os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	h, o := reader.OpenRoot(t.Context(), target)
	if o != Found {
		t.Fatal(o)
	}
	defer h.Close()
	if err = os.Rename(target, target+"-held"); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	if h.(ProviderDirectory).MkdirExclusive("owned") != Found {
		t.Fatal("held mkdir failed")
	}
	if _, err = os.Stat(filepath.Join(target, "owned")); !os.IsNotExist(err) {
		t.Fatal("wrote replacement")
	}
}
func TestProviderRejectsActualACLWriteGrants(t *testing.T) {
	h, base := providerFixture(t)
	// Only this authored directory receives a temporary ACL. No host settings.
	if err := exec.Command("/bin/chmod", "+a", "everyone allow add_file,add_subdirectory,delete_child", base).Run(); err != nil {
		t.Fatal("fixture ACL", err)
	}
	if h.Protected() == Found {
		t.Fatal("ACL write grant accepted")
	}
}
func TestProviderRegularProtectionAndNoLinkCreation(t *testing.T) {
	h, base := providerFixture(t)
	f, o := h.CreateExclusive("registration.json")
	if o != Found {
		t.Fatal(o)
	}
	defer f.Close()
	if h.ProtectedFile(f) != Found {
		t.Fatal("private file refused")
	}
	if err := f.Chmod(0644); err != nil {
		t.Fatal(err)
	}
	if h.ProtectedFile(f) == Found {
		t.Fatal("nonprivate file accepted")
	}
	if err := f.Chmod(0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(base, "registration.json"), filepath.Join(base, "alias")); err != nil {
		t.Fatal(err)
	}
	if h.ProtectedFile(f) == Found {
		t.Fatal("multiply linked registration accepted")
	}
	if err := os.Symlink("registration.json", filepath.Join(base, "link")); err != nil {
		t.Fatal(err)
	}
	if h.MkdirExclusive("link") == Found || h.PublishNoReplace("link", "dest") == Found {
		t.Fatal("link granted directory authority")
	}
}
