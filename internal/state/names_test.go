package state

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// namesDirectory is an existing private directory without any state in it.
func namesDirectory(t *testing.T) string {
	t.Helper()
	if !NamesPersistent() {
		t.Skip("the names persist on darwin only")
	}
	dir := stateDirectory(t)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func openTestNames(t *testing.T, dir string) *NamesFile {
	t.Helper()
	file, err := OpenNames(dir)
	if err != nil {
		t.Fatal(err)
	}
	return file
}

// loadedNames is the content of the names file, or fails the test.
func loadedNames(t *testing.T, file *NamesFile) string {
	t.Helper()
	data, exists, err := file.Load()
	if err != nil || !exists {
		t.Fatal("the names file cannot be read", exists, err)
	}
	return string(data)
}

func TestNamesNotPersistentOutsideDarwin(t *testing.T) {
	if NamesPersistent() {
		t.Skip("darwin persists the names")
	}
	dir := stateDirectory(t)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if file, err := OpenNames(dir); file != nil || !errors.Is(err, ErrNamesNotPersistent) {
		t.Fatal("the names file opened without persistence", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal("a refused open touched the directory")
	}
}

func TestNamesReplaceIsAtomicPrivateAndRereadable(t *testing.T) {
	dir := namesDirectory(t)
	file := openTestNames(t, dir)
	name, temp := filepath.Join(dir, NamesName), filepath.Join(dir, NamesTempName)
	if data, exists, err := file.Load(); err != nil || exists || data != nil {
		t.Fatal("a missing names file is not an empty store", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal("opening or reading created a file")
	}
	for _, content := range []string{"first document", "second, longer document"} {
		if err := file.Replace([]byte(content)); err != nil {
			t.Fatal(err)
		}
		info, err := os.Lstat(name)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
			t.Fatal("the names file is not a private regular file")
		}
		if loadedNames(t, file) != content {
			t.Fatal("the names file does not hold the replaced content")
		}
		if _, err = os.Lstat(temp); !os.IsNotExist(err) {
			t.Fatal("the temp file outlived the replacement")
		}
	}
	// Another open, as after a restart, reads what the last replacement left.
	if loadedNames(t, openTestNames(t, dir)) != "second, longer document" {
		t.Fatal("the content did not survive a reopen")
	}

	// Content outside the size bound is refused unwritten; the bound itself
	// is written and read.
	for _, refused := range [][]byte{nil, make([]byte, NamesSizeLimit+1)} {
		if err := file.Replace(refused); !errors.Is(err, ErrNamesOversize) {
			t.Fatal("content outside the bound was written", err)
		}
	}
	if loadedNames(t, file) != "second, longer document" {
		t.Fatal("a refused replacement changed the names file")
	}
	largest := bytes.Repeat([]byte{'x'}, NamesSizeLimit)
	if err := file.Replace(largest); err != nil || loadedNames(t, file) != string(largest) {
		t.Fatal("content at the bound was refused", err)
	}
	if err := os.WriteFile(name, append(largest, 'x'), 0600); err != nil {
		t.Fatal(err)
	}
	if _, exists, err := file.Load(); !exists || !errors.Is(err, ErrNamesOversize) {
		t.Fatal("a file beyond the bound was read", err)
	}
}

func TestNamesReplaceFailureBeforeTheRenameLeavesTheFile(t *testing.T) {
	dir := namesDirectory(t)
	file := openTestNames(t, dir)
	if err := file.Replace([]byte("kept")); err != nil {
		t.Fatal(err)
	}
	failed := errors.New("synthetic failure")
	syncFile, rename := namesSyncFile, namesRename
	defer func() { namesSyncFile, namesRename = syncFile, rename }()
	for _, test := range []struct {
		name   string
		inject func()
	}{
		{"file sync", func() { namesSyncFile = func(*os.File) error { return failed } }},
		{"rename", func() { namesRename = func(string, string) error { return failed } }},
	} {
		t.Run(test.name, func(t *testing.T) {
			test.inject()
			err := file.Replace([]byte("lost"))
			namesSyncFile, namesRename = syncFile, rename
			if !errors.Is(err, ErrNamesWriteFailed) {
				t.Fatal("a failure before the rename is not a failed write", err)
			}
			if loadedNames(t, file) != "kept" {
				t.Fatal("a failed write changed the names file")
			}
			if _, err = os.Lstat(filepath.Join(dir, NamesTempName)); !os.IsNotExist(err) {
				t.Fatal("a failed write left its temp file")
			}
			if err = file.Replace([]byte("kept")); err != nil {
				t.Fatal("the next write did not succeed", err)
			}
		})
	}
}

func TestNamesDirectorySyncFailureAfterTheRenameIsUncertain(t *testing.T) {
	dir := namesDirectory(t)
	file := openTestNames(t, dir)
	if err := file.Replace([]byte("old")); err != nil {
		t.Fatal(err)
	}
	original := namesSyncDirectory
	defer func() { namesSyncDirectory = original }()
	synced := ""
	namesSyncDirectory = func(directory string) error {
		synced = directory
		return errors.New("synthetic failure")
	}
	err := file.Replace([]byte("new"))
	namesSyncDirectory = original
	// Not a failed write and not a rollback: the new content is what shows.
	if !errors.Is(err, ErrNamesUncertain) || errors.Is(err, ErrNamesWriteFailed) || synced != dir {
		t.Fatal("a failed directory sync is not reported as uncertain", err)
	}
	if loadedNames(t, file) != "new" {
		t.Fatal("the renamed content is not visible")
	}
	if _, err = os.Lstat(filepath.Join(dir, NamesTempName)); !os.IsNotExist(err) {
		t.Fatal("the temp file outlived the rename")
	}
	if err = file.Replace([]byte("later")); err != nil || loadedNames(t, file) != "later" {
		t.Fatal("a write after the restored sync did not succeed", err)
	}
}

func TestNamesUnsafeEntriesAreRefusedAndLeftAlone(t *testing.T) {
	// place puts something that is no private regular file of this user under
	// the name and returns how to tell that it is still there unchanged.
	places := []struct {
		name  string
		place func(t *testing.T, dir, name string) func() bool
	}{
		{"symbolic link", func(t *testing.T, dir, name string) func() bool {
			elsewhere := filepath.Join(filepath.Dir(dir), "elsewhere")
			if err := os.WriteFile(elsewhere, []byte("elsewhere"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(elsewhere, name); err != nil {
				t.Fatal(err)
			}
			return func() bool {
				info, err := os.Lstat(name)
				data, readErr := os.ReadFile(elsewhere)
				return err == nil && readErr == nil && info.Mode()&os.ModeSymlink != 0 && string(data) == "elsewhere"
			}
		}},
		{"readable by others", func(t *testing.T, dir, name string) func() bool {
			if err := os.WriteFile(name, []byte("exposed"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(name, 0644); err != nil {
				t.Fatal(err)
			}
			return func() bool {
				info, err := os.Lstat(name)
				data, readErr := os.ReadFile(name)
				return err == nil && readErr == nil && info.Mode().Perm() == 0644 && string(data) == "exposed"
			}
		}},
		{"directory", func(t *testing.T, dir, name string) func() bool {
			if err := os.Mkdir(name, 0700); err != nil {
				t.Fatal(err)
			}
			return func() bool {
				info, err := os.Lstat(name)
				return err == nil && info.IsDir()
			}
		}},
	}
	for _, entry := range []string{NamesName, NamesTempName} {
		for _, test := range places {
			t.Run(entry+" as "+test.name+" at open", func(t *testing.T) {
				dir := namesDirectory(t)
				unchanged := test.place(t, dir, filepath.Join(dir, entry))
				if file, err := OpenNames(dir); file != nil || !errors.Is(err, ErrNamesUnsafe) {
					t.Fatal("an unsafe entry was accepted", err)
				}
				if !unchanged() {
					t.Fatal("the unsafe entry was repaired, followed or removed")
				}
			})
			t.Run(entry+" as "+test.name+" after open", func(t *testing.T) {
				dir := namesDirectory(t)
				file := openTestNames(t, dir)
				if err := file.Replace([]byte("kept")); err != nil {
					t.Fatal(err)
				}
				kept := filepath.Join(filepath.Dir(dir), "kept")
				if entry == NamesName {
					// The names file itself is moved aside for the swap.
					if err := os.Rename(filepath.Join(dir, NamesName), kept); err != nil {
						t.Fatal(err)
					}
				}
				unchanged := test.place(t, dir, filepath.Join(dir, entry))
				if err := file.Replace([]byte("lost")); !errors.Is(err, ErrNamesWriteFailed) {
					t.Fatal("a write went over an unsafe entry", err)
				}
				if !unchanged() {
					t.Fatal("the unsafe entry was repaired, followed or removed")
				}
				if entry == NamesName {
					if _, _, err := file.Load(); !errors.Is(err, ErrNamesUnsafe) {
						t.Fatal("an unsafe names file was read", err)
					}
					if data, err := os.ReadFile(kept); err != nil || string(data) != "kept" {
						t.Fatal("the earlier content was changed")
					}
				} else if loadedNames(t, file) != "kept" {
					t.Fatal("a refused write changed the names file")
				}
			})
		}
	}

	// A private temp file of this user is the leftover of an interrupted
	// write: opening leaves it, the next write replaces it.
	t.Run("stale temp file", func(t *testing.T) {
		dir := namesDirectory(t)
		temp := filepath.Join(dir, NamesTempName)
		if err := os.WriteFile(temp, []byte("leftover"), 0600); err != nil {
			t.Fatal(err)
		}
		file := openTestNames(t, dir)
		if data, err := os.ReadFile(temp); err != nil || string(data) != "leftover" {
			t.Fatal("opening removed or changed the leftover")
		}
		if _, exists, err := file.Load(); exists || err != nil {
			t.Fatal("a leftover temp file was read as the names file")
		}
		if err := file.Replace([]byte("fresh")); err != nil || loadedNames(t, file) != "fresh" {
			t.Fatal("a write did not get past its own leftover", err)
		}
		if _, err := os.Lstat(temp); !os.IsNotExist(err) {
			t.Fatal("the leftover outlived the write")
		}
	})

	t.Run("state directory", func(t *testing.T) {
		missing := stateDirectory(t)
		if !NamesPersistent() {
			t.Skip("the names persist on darwin only")
		}
		if file, err := OpenNames(missing); file != nil || !errors.Is(err, ErrNamesUnreadable) {
			t.Fatal("a missing state directory was accepted", err)
		}
		if _, err := os.Lstat(missing); !os.IsNotExist(err) {
			t.Fatal("opening the names created the state directory")
		}
		open := namesDirectory(t)
		if err := os.Chmod(open, 0755); err != nil {
			t.Fatal(err)
		}
		if file, err := OpenNames(open); file != nil || !errors.Is(err, ErrNamesUnsafe) {
			t.Fatal("a state directory open to others was accepted", err)
		}
		if info, err := os.Lstat(open); err != nil || info.Mode().Perm() != 0755 {
			t.Fatal("the state directory was repaired")
		}
	})
}
