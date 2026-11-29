//go:build darwin && cgo

package control

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/jochenrieger/aid/internal/platform"
)

func TestManifestRequiresOwnerControlledWrites(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, manifestName)
	if err := os.WriteFile(file, []byte("servers: []"), 0600); err != nil {
		t.Fatal(err)
	}
	reader, reason := platform.SystemDirectoryReader()
	if reader == nil {
		t.Fatal(reason)
	}
	for _, tc := range []struct {
		mode os.FileMode
		acl  string
		safe bool
	}{
		{0664, "", false}, {0644, "everyone allow read", true}, {0644, "everyone deny delete", true}, {0644, "everyone allow write", false},
	} {
		if err := os.Chmod(file, tc.mode); err != nil {
			t.Fatal(err)
		}
		if tc.acl != "" {
			if err := exec.Command("/bin/chmod", "+a", tc.acl, file).Run(); err != nil {
				t.Fatal(err)
			}
		}
		for _, dirs := range []platform.DirectoryReader{reader, nil} {
			_, err := readRootRegularFile(t.Context(), dirs, root, manifestName, maxManifestBytes)
			if (tc.safe && err != nil) || (!tc.safe && !errors.Is(err, errUnsafe)) {
				t.Fatalf("mode %o, acl %q: got %v", tc.mode, tc.acl, err)
			}
		}
		_, manifestErr := readManifestBytes(root, nil)
		_, enrollmentErr := readEnrollmentFile(file)
		if (manifestErr == nil) != tc.safe || (enrollmentErr == nil) != tc.safe {
			t.Fatalf("mode %o, acl %q: manifest %v, enrollment %v", tc.mode, tc.acl, manifestErr, enrollmentErr)
		}
		if tc.acl != "" {
			if err := exec.Command("/bin/chmod", "-N", file).Run(); err != nil {
				t.Fatal(err)
			}
		}
	}
}
