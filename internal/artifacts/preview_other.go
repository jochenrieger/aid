//go:build !linux && !(darwin && cgo)

package artifacts

import "os"

const previewLiveSupported = false

// Unsupported targets (including darwin without cgo) serve synthetic fixture
// previews only and fail closed for live candidate reads.
func openVerifiedMember(indexedMember, previewRoot, previewRootPolicy, uint32) (*os.File, os.FileInfo, error) {
	return nil, nil, ErrPreviewNotFound
}

func openVerifiedRootsFile(string, uint32) (*os.File, os.FileInfo, error) {
	return nil, nil, ErrPreviewNotFound
}
