package state

import (
	"os"
	"syscall"
)

// openNoFollow opens a private path without following a symlink and without
// waiting at the open: a FIFO or a device swapped in between a caller's stat
// and this open would otherwise hold the open until a peer appears, and with
// it the collection or the shutdown behind it. The descriptor is handed over
// blocking, so an accepted regular file reads as a plain file, and a caller's
// descriptor check rejects anything else before a byte is read.
func openNoFollow(name string, flags int, mode os.FileMode) (*os.File, error) {
	fd, err := syscall.Open(name, flags|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, uint32(mode.Perm()))
	if err != nil {
		return nil, err
	}
	if err = syscall.SetNonblock(fd, false); err != nil {
		syscall.Close(fd)
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}
func privateMode(info os.FileInfo, mode os.FileMode) bool {
	return info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) == 0 && info.Mode().Perm() == mode
}
func owned(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Uid == uint32(os.Getuid())
}
func lockFile(file *os.File) error {
	return syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}
func unlockFile(file *os.File) { syscall.Flock(int(file.Fd()), syscall.LOCK_UN) }
