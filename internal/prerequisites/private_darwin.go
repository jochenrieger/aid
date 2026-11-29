package prerequisites

import (
	"errors"
	"os"
	"syscall"

	"github.com/jochenrieger/aid/internal/state"
)

// Use an event-only descriptor to inspect metadata without requesting data access.
func (*System) PrivateMetadata(path string) (Entry, error) {
	leaf, err := os.Lstat(path)
	if err != nil {
		return Entry{}, err
	}
	if !leaf.IsDir() && !leaf.Mode().IsRegular() {
		return Entry{}, errFileInvalid
	}
	fd, err := syscall.Open(path, syscall.O_EVTONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if errors.Is(err, syscall.ELOOP) {
		return Entry{}, errFileInvalid
	}
	if err != nil {
		return Entry{}, err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return Entry{}, err
	}
	if !os.SameFile(leaf, info) || !state.NoACLGrants(file) {
		return Entry{}, errFileInvalid
	}
	return entryOf(info), nil
}
