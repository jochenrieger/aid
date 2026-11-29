//go:build !darwin

package collect

import "time"

func ownedChildStopped(pid int, timeout time.Duration) bool { return false }
func cleanupOwnedChild(pid int)                             {}
