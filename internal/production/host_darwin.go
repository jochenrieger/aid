//go:build darwin

package production

import "syscall"

// This is an existence probe only. No operator path sends a signal to a
// supervisor or a project process; only its owned hold helper can be killed.
func nativeProcessExists(pid int) bool {
	if pid <= 0 {
		return false
	}
	e := syscall.Kill(pid, 0)
	return e == nil || e == syscall.EPERM
}
