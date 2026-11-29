//go:build !darwin

package state

import (
	"errors"
	"os"
	"runtime"
)

func openNoFollow(name string, flags int, mode os.FileMode) (*os.File, error) {
	return os.OpenFile(name, flags, mode)
}
func privateMode(info os.FileInfo, mode os.FileMode) bool {
	return runtime.GOOS == "windows" || (info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) == 0 && info.Mode().Perm() == mode)
}
func owned(info os.FileInfo) bool { return true }

// Fixture-only fallback: an exclusive marker has no stale-owner recovery. It is
// removed on clean shutdown. macOS production uses the kernel-held flock above.
func lockFile(file *os.File) error {
	marker, err := os.OpenFile(file.Name()+".held", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errors.New("fixture-state-in-use")
	}
	return marker.Close()
}
func unlockFile(file *os.File) { os.Remove(file.Name() + ".held") }
