package state

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Work's preferences use the names file's primitive with another file name,
// temp name and limit. These tests pin that second opener; the sequence itself
// is covered by the names tests.

func openTestWorkPreferences(t *testing.T, dir string) *NamesFile {
	t.Helper()
	file, err := OpenWorkPreferences(dir)
	if err != nil {
		t.Fatal(err)
	}
	return file
}

func TestWorkPreferencesReplaceIsAtomicPrivateAndRereadable(t *testing.T) {
	dir := namesDirectory(t)
	file := openTestWorkPreferences(t, dir)
	name, temp := filepath.Join(dir, WorkPreferencesName), filepath.Join(dir, WorkPreferencesTempName)
	if WorkPreferencesName != "work-preferences.json" || WorkPreferencesTempName != "work-preferences.json.tmp" || WorkPreferencesSizeLimit != 262144 {
		t.Fatal("the file name, the temp name or the limit is not the contract's")
	}
	if data, exists, err := file.Load(); err != nil || exists || data != nil {
		t.Fatal("a missing preferences file is not an empty store", err)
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
			t.Fatal("the preferences file is not a private regular file")
		}
		if loadedNames(t, file) != content {
			t.Fatal("the preferences file does not hold the replaced content")
		}
		if _, err = os.Lstat(temp); !os.IsNotExist(err) {
			t.Fatal("the temp file outlived the replacement")
		}
	}
	if loadedNames(t, openTestWorkPreferences(t, dir)) != "second, longer document" {
		t.Fatal("the content did not survive a reopen")
	}
	// The names file is another document: nothing was written under its name.
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 || entries[0].Name() != WorkPreferencesName {
		t.Fatal("the replacement left something besides the preferences file")
	}

	// The limit is this file's own, for the writer and the reader.
	for _, refused := range [][]byte{nil, make([]byte, WorkPreferencesSizeLimit+1)} {
		if err := file.Replace(refused); !errors.Is(err, ErrNamesOversize) {
			t.Fatal("content outside the bound was written", err)
		}
	}
	if loadedNames(t, file) != "second, longer document" {
		t.Fatal("a refused replacement changed the preferences file")
	}
	largest := bytes.Repeat([]byte{'x'}, WorkPreferencesSizeLimit)
	if err := file.Replace(largest); err != nil || loadedNames(t, file) != string(largest) {
		t.Fatal("content at the bound was refused", err)
	}
	if err := os.WriteFile(name, append(largest, 'x'), 0600); err != nil {
		t.Fatal(err)
	}
	if _, exists, err := file.Load(); !exists || !errors.Is(err, ErrNamesOversize) {
		t.Fatal("a file beyond the bound was read", err)
	}
	// The names opener keeps its own, larger bound in the same directory.
	if err := openTestNames(t, dir).Replace(make([]byte, WorkPreferencesSizeLimit+1)); err != nil {
		t.Fatal("the names file took the preferences limit", err)
	}
}

func TestWorkPreferencesReplaceFailuresMatchTheNamesFile(t *testing.T) {
	if !NamesPersistent() {
		dir := stateDirectory(t)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if file, err := OpenWorkPreferences(dir); file != nil || !errors.Is(err, ErrNamesNotPersistent) {
			t.Fatal("the preferences file opened without persistence", err)
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Fatal("a refused open touched the directory")
		}
		return
	}
	failed := errors.New("synthetic failure")
	syncFile, rename, syncDirectory := namesSyncFile, namesRename, namesSyncDirectory
	defer func() { namesSyncFile, namesRename, namesSyncDirectory = syncFile, rename, syncDirectory }()

	dir := namesDirectory(t)
	file := openTestWorkPreferences(t, dir)
	temp := filepath.Join(dir, WorkPreferencesTempName)
	if err := file.Replace([]byte("kept")); err != nil {
		t.Fatal(err)
	}
	for name, inject := range map[string]func(){
		"file sync": func() { namesSyncFile = func(*os.File) error { return failed } },
		"rename":    func() { namesRename = func(string, string) error { return failed } },
	} {
		inject()
		err := file.Replace([]byte("lost"))
		namesSyncFile, namesRename = syncFile, rename
		if !errors.Is(err, ErrNamesWriteFailed) || loadedNames(t, file) != "kept" {
			t.Fatal("a failure before the rename did not leave the file", name, err)
		}
		if _, err = os.Lstat(temp); !os.IsNotExist(err) {
			t.Fatal("a failed write left its temp file", name)
		}
	}
	synced := ""
	namesSyncDirectory = func(directory string) error {
		synced = directory
		return failed
	}
	err := file.Replace([]byte("new"))
	namesSyncDirectory = syncDirectory
	if !errors.Is(err, ErrNamesUncertain) || errors.Is(err, ErrNamesWriteFailed) || synced != dir || loadedNames(t, file) != "new" {
		t.Fatal("a failed directory sync is not reported as uncertain with the new content visible", err)
	}

	// An entry under either name that is no private regular file of this user
	// is refused at open and by a write, and stays as it is.
	for _, entry := range []string{WorkPreferencesName, WorkPreferencesTempName} {
		for kind, place := range map[string]func(name string) func() bool{
			"symbolic link": func(name string) func() bool {
				elsewhere := filepath.Join(filepath.Dir(filepath.Dir(name)), "elsewhere-"+entry)
				if os.WriteFile(elsewhere, []byte("elsewhere"), 0600) != nil || os.Symlink(elsewhere, name) != nil {
					t.Fatal("the link could not be placed")
				}
				return func() bool {
					info, err := os.Lstat(name)
					data, readErr := os.ReadFile(elsewhere)
					return err == nil && readErr == nil && info.Mode()&os.ModeSymlink != 0 && string(data) == "elsewhere"
				}
			},
			"readable by others": func(name string) func() bool {
				if os.WriteFile(name, []byte("exposed"), 0600) != nil || os.Chmod(name, 0644) != nil {
					t.Fatal("the file could not be placed")
				}
				return func() bool {
					info, err := os.Lstat(name)
					data, readErr := os.ReadFile(name)
					return err == nil && readErr == nil && info.Mode().Perm() == 0644 && string(data) == "exposed"
				}
			},
			"directory": func(name string) func() bool {
				if os.Mkdir(name, 0700) != nil {
					t.Fatal("the directory could not be placed")
				}
				return func() bool {
					info, err := os.Lstat(name)
					return err == nil && info.IsDir()
				}
			},
		} {
			t.Run(entry+" as "+kind, func(t *testing.T) {
				atOpen := namesDirectory(t)
				unchanged := place(filepath.Join(atOpen, entry))
				if file, err := OpenWorkPreferences(atOpen); file != nil || !errors.Is(err, ErrNamesUnsafe) || !unchanged() {
					t.Fatal("an unsafe entry was accepted or changed at open", err)
				}
				// The names opener does not look at these names.
				if _, err := OpenNames(atOpen); err != nil {
					t.Fatal("an unsafe preferences entry closed the names file", err)
				}
				afterOpen := namesDirectory(t)
				opened := openTestWorkPreferences(t, afterOpen)
				unchanged = place(filepath.Join(afterOpen, entry))
				if err := opened.Replace([]byte("lost")); !errors.Is(err, ErrNamesWriteFailed) || !unchanged() {
					t.Fatal("a write went over an unsafe entry or changed it", err)
				}
			})
		}
	}
}
