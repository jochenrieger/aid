//go:build linux

package artifactscan

import "syscall"

func statCtimeNS(s *syscall.Stat_t) int64 {
	return s.Ctim.Nano()
}
