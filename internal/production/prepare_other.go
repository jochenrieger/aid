//go:build !darwin || !cgo

package production

import (
	"context"
	"errors"
	"os"
)

func nativeProtectedTempBase(context.Context, int) (string, error) {
	return "", errors.New("protected platform temporary base is unsupported on this build")
}

func nativeOpenReleaseDirectory(*os.File, string) (*os.File, error) {
	return nil, errors.New("native no-follow directory acquisition is unsupported on this build")
}

func nativeDirectoryHasNoACL(*os.File) bool           { return false }
func nativeDirectoryHasSafeAncestorACL(*os.File) bool { return false }
func nativeSafeAncestorACLRepresentation([]byte) bool { return false }
func nativeHasNoAllowACL(*os.File) bool               { return false }
func nativeClearACL(*os.File) error {
	return errors.New("native ACL clearing is unsupported on this build")
}

func nativeExportSupported() bool { return false }

func exclusiveRename(_ *os.File, _, _ string) error {
	return errors.New("native exclusive release publication is unsupported on this build")
}

func exclusiveRenameFrom(_ *os.File, _ string, _ *os.File, _ string) error {
	return errors.New("native exclusive release publication is unsupported on this build")
}
func removeStageDirectory(*os.File, string) error {
	return errors.New("native stage directory cleanup is unsupported on this build")
}
func removeStageFile(*os.File, string) error {
	return errors.New("native stage file cleanup is unsupported on this build")
}
func runDirectoryCommand(context.Context, Command) Result {
	return Result{Code: -1, Err: errors.New("anchored release probes are unsupported on this build")}
}
