//go:build darwin || linux

package artifacts

import (
	"os"
	"path/filepath"
	"testing"
)

func nativeRelease(t *testing.T, root, revision string) (string, string) {
	t.Helper()
	bin := filepath.Join(root, "releases", revision, "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"dashboard", "agent-artifacts"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(revision), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(bin, "dashboard"), filepath.Join(bin, "agent-artifacts")
}

func TestInstalledLayoutResolvesOnlyItsNativeSibling(t *testing.T) {
	root := syntheticDirectory(t)
	first, firstTool := nativeRelease(t, root, "aaaaaaaaaaaa.20261016T120000Z")
	second, secondTool := nativeRelease(t, root, "bbbbbbbbbbbb.20261016T130000Z")
	// The hostile cwd contains both a valid native pair and the old wrapper
	// location. The stable CLI deliberately names the other release.
	hostile, _ := nativeRelease(t, root, "hostile")
	t.Chdir(filepath.Dir(hostile))
	legacy := filepath.Join(filepath.Dir(hostile), "tools", "agent-artifacts")
	if err := os.MkdirAll(legacy, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "agent-artifacts"), []byte("decoy"), 0700); err != nil {
		t.Fatal(err)
	}
	stable := filepath.Join(root, "entries")
	if err := os.Mkdir(stable, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secondTool, filepath.Join(stable, "agent-artifacts")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", stable)
	for executable, want := range map[string]string{first: firstTool, second: secondTool} {
		if got := toolFor(executable); got != want {
			t.Fatalf("resolved %q, want this release's native sibling %q", got, want)
		}
	}
	if err := os.Remove(firstTool); err != nil {
		t.Fatal(err)
	}
	if got := toolFor(first); got != "" {
		t.Fatalf("missing installed collector rescued by unrelated source: %q", got)
	}
	for _, executable := range []string{"", "dashboard", "bin/dashboard"} {
		if got := toolFor(executable); got != "" {
			t.Fatal("nonabsolute executable accepted", got)
		}
	}
}

func TestNativeSiblingRefusesUnsafeRelease(t *testing.T) {
	for _, unsafe := range []string{"missing", "not-executable", "group-write", "world-write", "setuid", "directory", "symlink", "linked-ancestor", "writable-ancestor"} {
		t.Run(unsafe, func(t *testing.T) {
			executable, tool := nativeRelease(t, syntheticDirectory(t), "revision")
			var err error
			switch unsafe {
			case "missing":
				err = os.Remove(tool)
			case "not-executable":
				err = os.Chmod(tool, 0600)
			case "group-write":
				err = os.Chmod(tool, 0770)
			case "world-write":
				err = os.Chmod(tool, 0702)
			case "setuid":
				err = os.Chmod(tool, 0700|os.ModeSetuid)
			case "directory":
				err = os.Remove(tool)
				if err == nil {
					err = os.Mkdir(tool, 0700)
				}
			case "symlink":
				err = os.Rename(tool, tool+".original")
				if err == nil {
					err = os.Symlink(tool+".original", tool)
				}
			case "linked-ancestor":
				bin := filepath.Dir(tool)
				err = os.Rename(bin, bin+".original")
				if err == nil {
					err = os.Symlink(bin+".original", bin)
				}
			case "writable-ancestor":
				err = os.Chmod(filepath.Dir(filepath.Dir(tool)), 0770)
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := toolFor(executable); got != "" {
				t.Fatalf("unsafe native sibling accepted: %q", got)
			}
		})
	}
}

func TestAncestorOwnershipAndStickyTempPolicy(t *testing.T) {
	for _, tc := range []struct {
		uid   uint32
		mode  os.FileMode
		path  string
		trust bool
	}{
		{0, 0755, "/synthetic", true},
		{501, 0700, "/synthetic", true},
		{502, 0755, "/synthetic", false},
		{501, 0770, "/synthetic", false},
		{0, 0777 | os.ModeSticky, "/private/tmp", true},
		{501, 0777 | os.ModeSticky, "/private/tmp", false},
		{0, 0777 | os.ModeSticky, "/synthetic", false},
	} {
		if got := trustedDirectory(os.ModeDir|tc.mode, tc.uid, 501, tc.path); got != tc.trust {
			t.Errorf("uid %d mode %v path %q trusted = %t", tc.uid, tc.mode, tc.path, got)
		}
	}
}
