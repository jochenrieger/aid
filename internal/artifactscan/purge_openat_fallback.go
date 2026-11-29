//go:build darwin && !cgo

package artifactscan

import (
	"fmt"
	"strings"
)

func trashAtomicRenameSupported() bool { return false }

// renameNoReplaceAnchored fails closed on darwin builds without cgo because
// atomic descriptor-anchored renameatx_np(RENAME_EXCL) is unavailable and
// overwrite-capable path-based os.Rename is strictly prohibited.
func renameNoReplaceAnchored(_ *dirAnchor, _, _ string, _ *dirAnchor, _, _ string) error {
	return fmt.Errorf("%w: darwin build without cgo cannot execute atomic renameatx_np(RENAME_EXCL)", ErrAtomicRenameUnsupported)
}

func singleCleanName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\x00")
}
