package pathmatch

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestCasePolicyAndComponentBoundary(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "State")
	variant := filepath.Join(root, "state", "child")
	folds := runtime.GOOS == "darwin" || runtime.GOOS == "windows"
	if got := Contains(base, variant); got != folds {
		t.Fatalf("alternate case containment = %t, want %t", got, folds)
	}
	if Contains(base, filepath.Join(root, "State-other")) || Contains("", variant) {
		t.Fatal("prefix or empty path treated as containment")
	}
	if _, ok := Relative(base, variant); ok {
		t.Fatal("alternate spelling extended an exact read grant")
	}
	if rel, ok := Relative(base, filepath.Join(base, "Child")); !ok || rel != "Child" {
		t.Fatalf("relative path = %q, %t", rel, ok)
	}
	sep := string(filepath.Separator)
	if rel, ok := Relative(base+sep, base); !ok || rel != "." {
		t.Fatalf("trailing-slash relative = %q, %t", rel, ok)
	}
	if got := Contains(base+sep, variant); got != folds {
		t.Fatalf("trailing-slash alternate case containment = %t, want %t", got, folds)
	}
}

func TestOverlapUsesIdentityOfExistingAncestor(t *testing.T) {
	root := t.TempDir()
	base, alias := filepath.Join(root, "actual"), filepath.Join(root, "alias")
	if err := os.Mkdir(base, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(base, alias); err != nil {
		if runtime.GOOS == "windows" {
			t.Skip("symlinks unavailable")
		}
		t.Fatal(err)
	}
	missing := filepath.Join(alias, "future", "output")
	if Contains(base, missing) || !Overlaps(base, missing) || !Overlaps(missing, base) {
		t.Fatal("overlap missed an existing directory identity")
	}
	if Overlaps(base, filepath.Join(root, "other")) {
		t.Fatal("unrelated paths overlap")
	}
}
