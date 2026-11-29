//go:build unix

package control

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// ErrHoldBusy reports a supervisor lock that another process holds.
var ErrHoldBusy = errors.New("control-supervisor-lock-busy")

// ErrHoldMissing reports a state directory without a supervisor lock file.
var ErrHoldMissing = errors.New("control-supervisor-lock-missing")

// Hold takes the supervisor's singleton lock without blocking, as
// NewSupervisor does, and returns the open lock file. Obtaining it proves
// that no supervisor holds ownership of this state directory, and while it is
// open none can take it. It does not prove that no supervisor process
// remains: Close releases the lock before its process exits, and a starting
// supervisor that lost the race exits on its own, so a caller that needs a
// process gone waits for that separately. It creates nothing: a missing
// directory or lock file is ErrHoldMissing, an unsafe one the private-state
// error.
func Hold(stateDir string) (*os.File, error) {
	stateDir, err := filepath.Abs(stateDir)
	if err != nil {
		return nil, errUnsafe
	}
	directory := ControlDirectory(stateDir)
	for _, path := range []string{stateDir, directory} {
		if err = checkDirectory(path); err != nil {
			if errors.Is(err, errMissing) {
				return nil, ErrHoldMissing
			}
			return nil, err
		}
	}
	lock, err := openPrivate(filepath.Join(directory, lockName), os.O_RDWR)
	if errors.Is(err, errMissing) {
		return nil, ErrHoldMissing
	}
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, ErrHoldBusy
		}
		return nil, err
	}
	return lock, nil
}
