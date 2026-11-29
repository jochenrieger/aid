//go:build darwin || linux

package state

import (
	"os"
	"syscall"
)

func openForDirectorySync(directory string) (*os.File, error) {
	fd, err := syscall.Open(directory, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), directory), nil
}
