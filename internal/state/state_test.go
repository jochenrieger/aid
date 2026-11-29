package state

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func stateDirectory(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "private")
}

func TestPrivateStatePersistenceAndOwnershipLock(t *testing.T) {
	dir := stateDirectory(t)
	first, err := Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	token, host, id := first.Token, first.HostID, first.Identity.ID("fixture", "key")
	if _, err = Open(dir, ""); err == nil {
		t.Fatal("second owner accepted")
	}
	if err = first.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if second.Token != token || second.HostID != host || second.Identity.ID("fixture", "key") != id {
		t.Fatal("installation identity/token changed")
	}
	if runtime.GOOS != "windows" {
		for file, mode := range map[string]os.FileMode{dir: 0700, second.TokenFile: 0600, filepath.Join(dir, "installation.json"): 0600, filepath.Join(dir, "instance.lock"): 0600} {
			info, err := os.Stat(file)
			if err != nil || info.Mode().Perm() != mode {
				t.Fatal("unsafe mode", mode, err)
			}
		}
	}
}
func TestUnsafeStateRejectedWithoutRepair(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission and symlink checks")
	}
	for _, target := range []string{"directory", "auth.token", "installation.json", "instance.lock", "token-symlink", "directory-symlink"} {
		t.Run(target, func(t *testing.T) {
			dir := stateDirectory(t)
			initial, err := Open(dir, "")
			if err != nil {
				t.Fatal(err)
			}
			initial.Close()
			name := filepath.Join(dir, target)
			switch target {
			case "directory":
				os.Chmod(dir, 0755)
			case "directory-symlink":
				link := dir + "-link"
				if err = os.Symlink(dir, link); err != nil {
					t.Fatal(err)
				}
				dir = link
			case "token-symlink":
				name = filepath.Join(dir, "auth.token")
				data, _ := os.ReadFile(name)
				os.Remove(name)
				destination := filepath.Join(filepath.Dir(dir), "other-token")
				os.WriteFile(destination, data, 0600)
				if err = os.Symlink(destination, name); err != nil {
					t.Fatal(err)
				}
			default:
				if err = os.Chmod(name, 0644); err != nil {
					t.Fatal(err)
				}
			}
			if opened, err := Open(dir, ""); err == nil {
				opened.Close()
				t.Fatal("unsafe state accepted")
			}
		})
	}
}

func TestBenignParentSymlinkAcceptedWhileLeafSymlinkRejected(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink checks")
	}
	realBase, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	parentLink := filepath.Join(realBase, "home-link")
	realParent := filepath.Join(realBase, "real-home")
	if err := os.MkdirAll(realParent, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realParent, parentLink); err != nil {
		t.Fatal(err)
	}
	linkedParentState := filepath.Join(parentLink, "ai-dashboard")
	opened, err := Open(linkedParentState, "")
	if err != nil {
		t.Fatalf("expected benign symlinked parent directory to succeed: %v", err)
	}
	wantToken := opened.Token
	opened.Close()
	gotToken, err := ReadOperatorToken(linkedParentState)
	if err != nil || gotToken != wantToken {
		t.Fatalf("ReadOperatorToken failed through benign symlinked parent: err=%v", err)
	}
	if NamesPersistent() {
		if _, err := OpenNames(linkedParentState); err != nil {
			t.Fatalf("OpenNames failed through benign symlinked parent: %v", err)
		}
		if _, err := OpenServicesSettings(linkedParentState); err != nil {
			t.Fatalf("OpenServicesSettings failed through benign symlinked parent: %v", err)
		}
	}
	if LedgerPersistent() {
		ledger, err := OpenLedger(linkedParentState)
		if err != nil {
			t.Fatalf("OpenLedger failed through benign symlinked parent: %v", err)
		}
		ledger.Close()
	}
	// Leaf symlink must still be rejected by Open, ReadOperatorToken, and existingDirectory openers.
	leafLink := filepath.Join(realParent, "leaf-link")
	if err := os.Symlink(filepath.Join(realParent, "ai-dashboard"), leafLink); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(leafLink, ""); err == nil {
		t.Fatal("Open accepted symlinked leaf state directory")
	}
	if _, err := ReadOperatorToken(leafLink); err == nil {
		t.Fatal("ReadOperatorToken accepted symlinked leaf state directory")
	}
	if NamesPersistent() {
		if _, err := OpenNames(leafLink); !errors.Is(err, ErrNamesUnsafe) {
			t.Fatalf("OpenNames accepted symlinked leaf state directory: err=%v", err)
		}
		if _, err := OpenServicesSettings(leafLink); !errors.Is(err, ErrNamesUnsafe) {
			t.Fatalf("OpenServicesSettings accepted symlinked leaf state directory: err=%v", err)
		}
	}
	if LedgerPersistent() {
		if ledger, err := OpenLedger(leafLink); err == nil {
			if ledger != nil {
				ledger.Close()
			}
			t.Fatal("OpenLedger accepted symlinked leaf state directory")
		}
	}
}
func TestExplicitTokenMustExistAndBeValid(t *testing.T) {
	dir := stateDirectory(t)
	token := filepath.Join(filepath.Dir(dir), "selected.token")
	if opened, err := Open(dir, token); err == nil {
		opened.Close()
		t.Fatal("explicit missing token created")
	}
	if _, err := os.Stat(token); !os.IsNotExist(err) {
		t.Fatal("explicit token was created")
	}
	if err := os.WriteFile(token, []byte("short\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if opened, err := Open(dir, token); err == nil {
		opened.Close()
		t.Fatal("short token accepted")
	}
}

type faultedNewFile struct {
	*os.File
	step string
}

var syntheticWriteFailure = errors.New("synthetic private file write failure")

func (f faultedNewFile) Write(b []byte) (int, error) {
	if f.step == "partial write" {
		n, err := f.File.Write(b[:1])
		if err != nil {
			return n, err
		}
		return n, syntheticWriteFailure
	}
	return f.File.Write(b)
}

func (f faultedNewFile) Sync() error {
	if f.step == "sync" {
		return syntheticWriteFailure
	}
	return f.File.Sync()
}

func (f faultedNewFile) Close() error {
	err := f.File.Close()
	if err == nil && f.step == "close" {
		return syntheticWriteFailure
	}
	return err
}

func TestWriteNewRemovesPartialFiles(t *testing.T) {
	for _, step := range []string{"partial write", "sync", "close"} {
		t.Run(step, func(t *testing.T) {
			name := filepath.Join(t.TempDir(), "identity")
			f, err := openPrivate(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
			if err != nil {
				t.Fatal(err)
			}
			if err := finishNewFile(faultedNewFile{File: f, step: step}, []byte("synthetic")); !errors.Is(err, errPrivateFileWriteFailed) {
				t.Fatal("failed private write was not reported", err)
			}
			if _, err := os.Lstat(name); !os.IsNotExist(err) {
				t.Fatal("failed write persisted incomplete state", err)
			}
			if err := writeNew(name, []byte("synthetic retry")); err != nil {
				t.Fatal("retry was blocked by the failed write", err)
			}
		})
	}
}
