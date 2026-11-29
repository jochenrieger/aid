//go:build !darwin && !linux

package artifacts

import "os"

func verifyOpenedMember(os.FileInfo, indexedMember, uint32) error {
	return ErrPreviewNotFound
}

func verifyOpenFileUnchanged(*os.File, indexedMember, uint32) error {
	return ErrPreviewNotFound
}
