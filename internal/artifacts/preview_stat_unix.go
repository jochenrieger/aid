//go:build darwin || linux

package artifacts

import (
	"os"
	"syscall"
)

func verifyOpenedMember(info os.FileInfo, member indexedMember, currentUID uint32) error {
	if !info.Mode().IsRegular() {
		return ErrPreviewNotFound
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != currentUID || st.Nlink != 1 {
		return ErrPreviewNotFound
	}
	if uint64(st.Dev) != member.dev || st.Ino != member.ino || info.Size() != member.size || info.ModTime().UnixNano() != member.mtimeNS {
		return ErrPreviewChanged
	}
	return nil
}

func verifyOpenFileUnchanged(f *os.File, member indexedMember, currentUID uint32) error {
	info, err := f.Stat()
	if err != nil {
		return ErrPreviewNotFound
	}
	return verifyOpenedMember(info, member, currentUID)
}
