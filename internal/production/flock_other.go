//go:build !darwin && !linux

package production

import (
	"errors"
	"os"
)

func flockExclusive(*os.File) error {
	return errors.New("flock unsupported")
}

func flockUnlock(*os.File) {}

func fileDevIno(os.FileInfo) (uint64, uint64, bool) {
	return 0, 0, false
}

func stageOpenFlags() int { return 0 }
