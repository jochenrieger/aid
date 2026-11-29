//go:build !darwin

package production

func nativeProcessExists(int) bool { return true }
