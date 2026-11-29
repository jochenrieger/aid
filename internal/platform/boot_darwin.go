//go:build darwin

package platform

import "syscall"

func readBootID() (string, error) { return syscall.Sysctl("kern.bootsessionuuid") }
