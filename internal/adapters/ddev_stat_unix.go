//go:build unix

package adapters

import (
	"os"
	"syscall"
)

// socketStat returns the owner and the file identity of an inspected path.
func socketStat(info os.FileInfo) (socketFacts, bool) {
	if info == nil {
		return socketFacts{}, false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return socketFacts{}, false
	}
	return socketFacts{uid: int(stat.Uid), device: uint64(stat.Dev), inode: uint64(stat.Ino)}, true
}
