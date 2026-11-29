package collect

import (
	"syscall"
	"time"
)

func ownedChildStopped(pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if syscall.Kill(pid, 0) == syscall.ESRCH {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

func cleanupOwnedChild(pid int) {
	if !ownedChildStopped(pid, 20*time.Millisecond) {
		syscall.Kill(pid, syscall.SIGKILL)
		ownedChildStopped(pid, time.Second)
	}
}
