//go:build unix

package control

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/jochenrieger/aid/internal/state"
)

// The control state lives in its own private subdirectory of the installation
// state, with its own lock. The rules mirror internal/state: 0700 directories
// and 0600 regular files of the current user, no symbolic links, bounded
// reads, atomic synced writes. Nothing here repairs somebody else's state.
const (
	directoryName   = "control"
	enrollmentsName = "enrollments"
	receiptsName    = "receipts"
	lockName        = "supervisor.lock"
	socketName      = "supervisor.sock"
	epochName       = "supervisor.json"

	maxPrivateFile = 64 << 10
)

var (
	errUnsafe  = errors.New("control-state-unsafe")
	errMissing = errors.New("control-state-missing")
	errInvalid = errors.New("control-state-invalid")
	errWrite   = errors.New("control-state-write-failed")
)

func ownedBy(info os.FileInfo, uid int) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == uid
}

func inode(info os.FileInfo) (device, number uint64, ok bool) {
	stat, isStat := info.Sys().(*syscall.Stat_t)
	if !isStat {
		return 0, 0, false
	}
	return uint64(stat.Dev), uint64(stat.Ino), true
}

// checkDirectory accepts an existing private directory of this user that is
// reached through no symbolic link.
func checkDirectory(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errUnsafe
	}
	current := string(filepath.Separator)
	for _, part := range strings.Split(strings.TrimPrefix(path, current), current) {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			return errMissing
		}
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errUnsafe
		}
	}
	dir, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return errUnsafe
	}
	defer dir.Close()
	info, err := dir.Stat()
	if err != nil || info.Mode().Perm() != 0700 || !ownedBy(info, os.Getuid()) || !state.NoACLGrants(dir) {
		return errUnsafe
	}
	return nil
}

// ControlDirectory returns the control directory below an installation state
// directory without creating or checking anything.
func ControlDirectory(stateDir string) string { return filepath.Join(stateDir, directoryName) }

// ensureDirectories creates the control directory and its subdirectories
// below an existing private state directory. Only the supervisor and the
// enrollment command call it; the dashboard's client never creates anything.
func ensureDirectories(stateDir string) (string, error) {
	stateDir, err := filepath.Abs(stateDir)
	if err != nil {
		return "", errUnsafe
	}
	if err = checkDirectory(stateDir); err != nil {
		return "", err
	}
	directory := ControlDirectory(stateDir)
	for _, path := range []string{directory, filepath.Join(directory, enrollmentsName), filepath.Join(directory, receiptsName)} {
		if err = os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
			return "", errWrite
		}
		if err = checkDirectory(path); err != nil {
			return "", err
		}
	}
	return directory, nil
}

func openPrivate(path string, flags int) (*os.File, error) {
	fd, err := syscall.Open(path, flags|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0600)
	if err != nil {
		if errors.Is(err, syscall.ENOENT) {
			return nil, errMissing
		}
		return nil, errUnsafe
	}
	if err = syscall.SetNonblock(fd, false); err != nil {
		syscall.Close(fd)
		return nil, errUnsafe
	}
	file := os.NewFile(uintptr(fd), path)
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || !ownedBy(info, os.Getuid()) || !state.NoACLGrants(file) {
		file.Close()
		return nil, errUnsafe
	}
	return file, nil
}

// readPrivate reads a private regular file within the bound.
func readPrivate(path string) ([]byte, error) { return readPrivateWithin(path, maxPrivateFile) }

// readPrivateWithin reads a private regular file within a given bound.
func readPrivateWithin(path string, limit int) ([]byte, error) {
	file, err := openPrivate(path, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err != nil || len(data) > limit {
		return nil, errInvalid
	}
	return data, nil
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return errWrite
	}
	defer directory.Close()
	if directory.Sync() != nil {
		return errWrite
	}
	return nil
}

// writePrivate replaces a private file atomically and durably: a synced
// temporary file, a rename and a synced directory.
func writePrivate(path string, data []byte) error {
	return writePrivateWithin(path, data, maxPrivateFile)
}

// writePrivateWithin is writePrivate with a given bound.
func writePrivateWithin(path string, data []byte, limit int) error {
	return writePrivateWithinContext(context.Background(), path, data, limit)
}

func writePrivateWithinContext(ctx context.Context, path string, data []byte, limit int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(data) > limit {
		return errInvalid
	}
	file, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*.tmp")
	if err != nil {
		return errWrite
	}
	temporary := file.Name()
	defer os.Remove(temporary)
	// CreateTemp applies umask; restore the exact mode required by readers.
	if err = file.Chmod(0600); err == nil && !state.NoACLGrants(file) {
		err = errUnsafe
	}
	if err == nil {
		_, err = file.Write(data)
	}
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err != nil || closeErr != nil {
		return errWrite
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if os.Rename(temporary, path) != nil {
		return errWrite
	}
	return syncDirectory(filepath.Dir(path))
}

// removePrivate deletes a private file durably. A missing file is success.
func removePrivate(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return errWrite
	}
	return syncDirectory(filepath.Dir(path))
}

// listPrivate returns the names with the suffix in a private directory.
func listPrivate(directory, suffix string, limit int) ([]string, error) {
	if err := checkDirectory(directory); err != nil {
		return nil, err
	}
	handle, err := os.Open(directory)
	if err != nil {
		return nil, errUnsafe
	}
	defer handle.Close()
	names, err := handle.Readdirnames(4*limit + 1)
	if (err != nil && !errors.Is(err, io.EOF)) || len(names) > 4*limit {
		return nil, errInvalid
	}
	out := []string{}
	for _, name := range names {
		if strings.HasSuffix(name, suffix) {
			out = append(out, name)
		}
	}
	if len(out) > limit {
		return nil, errInvalid
	}
	return out, nil
}
