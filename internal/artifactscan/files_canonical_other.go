//go:build !darwin || !cgo

package artifactscan

import "os"

func canonicalChildNamePlatform(_ *os.File, _ string) (string, bool, error) {
	return "", false, nil
}
