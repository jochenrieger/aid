package state

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
)

// The saved names are one private JSON file in the state directory, replaced
// whole by its single writer. This file holds its file primitives only: what
// the content means is the names store's business. Persistence is darwin
// only: elsewhere OpenNames reports ErrNamesNotPersistent and the store keeps
// its names in memory.
//
// Work's preferences are a second private document of the same kind. Both
// openers return the one primitive below, which differs between them in the
// file name, the temp name and the size limit only.

const (
	NamesName     = "names.json"
	NamesTempName = "names.json.tmp"
	// NamesSizeLimit bounds the file for the reader and the writer alike.
	NamesSizeLimit = 2 << 20

	WorkPreferencesName     = "work-preferences.json"
	WorkPreferencesTempName = "work-preferences.json.tmp"
	// WorkPreferencesSizeLimit bounds that file for the reader and the writer.
	WorkPreferencesSizeLimit = 256 << 10

	ServicesSettingsName     = "services-settings.json"
	ServicesSettingsTempName = "services-settings.json.tmp"
	// ServicesSettingsSizeLimit bounds services-settings.json for reader and writer.
	ServicesSettingsSizeLimit = 16 << 10

	BrowserSessionsName     = "browser-sessions.json"
	BrowserSessionsTempName = "browser-sessions.json.tmp"
	// BrowserSessionsSizeLimit bounds browser-sessions.json for reader and writer.
	BrowserSessionsSizeLimit = 64 << 10
)

var (
	// ErrNamesUnsafe reports a names file, a temp file or a state directory
	// that is not private to this user: a symlink, another type, another mode
	// or another owner. Nothing is repaired or removed.
	ErrNamesUnsafe = errors.New("names-unsafe-file")
	// ErrNamesOversize reports content beyond NamesSizeLimit.
	ErrNamesOversize = errors.New("names-oversize")
	// ErrNamesUnreadable reports a file that could not be inspected or read.
	ErrNamesUnreadable = errors.New("names-unreadable")
	// ErrNamesNotPersistent reports a platform that keeps no names on disk.
	ErrNamesNotPersistent = errors.New("names-not-persistent")
	// ErrNamesWriteFailed reports a replacement that failed before the rename:
	// the names file is as it was.
	ErrNamesWriteFailed = errors.New("names-write-failed")
	// ErrNamesUncertain reports a replacement whose rename happened and whose
	// directory sync failed: the new content is visible and whether it
	// survives a crash is not known. It is not a rollback.
	ErrNamesUncertain = errors.New("names-write-uncertain")
)

// NamesPersistent reports whether this platform keeps the names on disk.
func NamesPersistent() bool { return runtime.GOOS == "darwin" }

// The steps of a replacement that a test replaces with a failing one.
var (
	namesSyncFile      = func(file *os.File) error { return file.Sync() }
	namesRename        = os.Rename
	namesSyncDirectory = func(directory string) error { return syncDirectory(directory) }
)

// inspectNames is the unsafe-file check with the names errors. It only
// reports and never repairs.
func inspectNames(filename string) (bool, error) {
	exists, err := inspectPrivate(filename)
	switch {
	case errors.Is(err, ErrLedgerUnsafe):
		return exists, ErrNamesUnsafe
	case err != nil:
		return exists, ErrNamesUnreadable
	}
	return exists, nil
}

// NamesFile is one private document of a state directory: the names file or
// Work's preferences. It holds no descriptor and is not safe for concurrent
// use: one writer owns it.
type NamesFile struct {
	directory, name, temp string
	limit                 int
}

// OpenNames checks the private state directory, which must exist, and the two
// fixed names in it. It creates, repairs and removes nothing: a missing names
// file is an empty store, and an entry under either name that is not a
// private regular file of this user is ErrNamesUnsafe. The caller holds the
// instance lock for as long as the file is in use.
func OpenNames(directory string) (*NamesFile, error) {
	return openDocument(directory, NamesName, NamesTempName, NamesSizeLimit)
}

// OpenWorkPreferences is OpenNames for work-preferences.json, with its own
// temp name and size limit and the same checks, errors and behaviour.
func OpenWorkPreferences(directory string) (*NamesFile, error) {
	return openDocument(directory, WorkPreferencesName, WorkPreferencesTempName, WorkPreferencesSizeLimit)
}

// OpenServicesSettings is OpenNames for services-settings.json, with its own
// temp name and size limit and the same checks, errors and behaviour.
func OpenServicesSettings(directory string) (*NamesFile, error) {
	return openDocument(directory, ServicesSettingsName, ServicesSettingsTempName, ServicesSettingsSizeLimit)
}

// OpenBrowserSessions is OpenNames for browser-sessions.json, with its own
// temp name and size limit and the same checks, errors and behaviour.
func OpenBrowserSessions(directory string) (*NamesFile, error) {
	return openDocument(directory, BrowserSessionsName, BrowserSessionsTempName, BrowserSessionsSizeLimit)
}

func openDocument(directory, name, temp string, limit int) (*NamesFile, error) {
	if !NamesPersistent() {
		return nil, ErrNamesNotPersistent
	}
	directory, err := existingDirectory(directory)
	if errors.Is(err, ErrStateDirectoryMissing) {
		return nil, ErrNamesUnreadable
	}
	if err != nil {
		return nil, ErrNamesUnsafe
	}
	file := &NamesFile{directory: directory, name: filepath.Join(directory, name), temp: filepath.Join(directory, temp), limit: limit}
	for _, name := range []string{file.name, file.temp} {
		if _, err = inspectNames(name); err != nil {
			return nil, err
		}
	}
	return file, nil
}

// Load reads the whole names file. A missing file is no content and no error.
func (f *NamesFile) Load() ([]byte, bool, error) {
	exists, err := inspectNames(f.name)
	if err != nil || !exists {
		return nil, exists, err
	}
	file, err := openPrivate(f.name, os.O_RDONLY)
	if err != nil {
		if errors.Is(err, errPrivateFileUnsafe) {
			return nil, true, ErrNamesUnsafe
		}
		return nil, true, ErrNamesUnreadable
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, true, ErrNamesUnreadable
	}
	if info.Size() > int64(f.limit) {
		return nil, true, ErrNamesOversize
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(f.limit)+1))
	if err != nil {
		return nil, true, ErrNamesUnreadable
	}
	// The file grew past the limit while it was read.
	if len(data) > f.limit {
		return nil, true, ErrNamesOversize
	}
	return data, true, nil
}

// Replace writes the complete new content to names.json.tmp, syncs and closes
// it, renames it over the names file and syncs the directory. A failure
// before the rename is ErrNamesWriteFailed, or ErrNamesOversize for content
// that is refused unwritten, and leaves the names file as it was. A failed
// directory sync after the rename is ErrNamesUncertain.
func (f *NamesFile) Replace(content []byte) error {
	if len(content) == 0 || len(content) > f.limit {
		return ErrNamesOversize
	}
	// An entry under the names file's name that is not this user's private
	// regular file is never renamed over.
	if _, err := inspectNames(f.name); err != nil {
		return ErrNamesWriteFailed
	}
	// A private regular temp file of this user is the leftover of a write
	// that was interrupted under the instance lock, and goes. Anything else
	// under that name stays and refuses the write.
	exists, err := inspectNames(f.temp)
	if err != nil || (exists && os.Remove(f.temp) != nil) {
		return ErrNamesWriteFailed
	}
	if writeNamesTemp(f.temp, content) != nil {
		return ErrNamesWriteFailed
	}
	if namesRename(f.temp, f.name) != nil {
		os.Remove(f.temp)
		return ErrNamesWriteFailed
	}
	if namesSyncDirectory(f.directory) != nil {
		return ErrNamesUncertain
	}
	return nil
}

// writeNamesTemp creates the temp file exclusively and without following a
// link, checks that it is private, writes and syncs it. It removes only a
// file this call created: a create that failed left nothing behind.
func writeNamesTemp(filename string, content []byte) error {
	file, err := openNoFollow(filename, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err == nil && (!info.Mode().IsRegular() || !privateMode(info, 0600) || !owned(info) || !NoACLGrants(file)) {
		err = errPrivateFileUnsafe
	}
	if err == nil {
		_, err = file.Write(content)
	}
	if err == nil {
		err = namesSyncFile(file)
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(filename)
	}
	return err
}
