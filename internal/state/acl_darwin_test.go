//go:build darwin && cgo

package state

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestPrivateStateRefusesACLReadGrants(t *testing.T) {
	for _, target := range []string{"directory", "auth.token", "explicit token"} {
		t.Run(target, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "private")
			s, err := Open(dir, "")
			if err != nil {
				t.Fatal(err)
			}
			token := s.TokenFile
			s.Close()
			filename := token
			explicit := ""
			grant := "everyone allow read"
			switch target {
			case "directory":
				filename = dir
				grant = "everyone allow search,list"
			case "explicit token":
				explicit = filepath.Join(t.TempDir(), "custom.token")
				if err := os.Rename(token, explicit); err != nil {
					t.Fatal(err)
				}
				filename = explicit
			}
			if err := exec.Command("/bin/chmod", "+a", grant, filename).Run(); err != nil {
				t.Fatal(err)
			}
			if state, err := Open(dir, explicit); err == nil {
				state.Close()
				t.Fatal("opened state with a read grant")
			}
			if explicit == "" {
				if _, err := ReadOperatorToken(dir); err == nil {
					t.Fatal("operator accepted a read grant")
				}
			}
		})
	}
}

func TestPrivateStateAcceptsDenyOnlyACL(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	s, err := Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	for _, name := range []string{dir, s.TokenFile} {
		if err := exec.Command("/bin/chmod", "+a", "everyone deny delete", name).Run(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := exec.Command("/bin/chmod", "-N", name).Run(); err != nil {
				t.Error(err)
			}
		})
	}
	if _, err := ReadOperatorToken(dir); err != nil {
		t.Fatal(err)
	}
	s, err = Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
}
