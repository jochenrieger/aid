//go:build !darwin && !linux

package artifacts

import "os"

// Other platforms serve synthetic fixture metadata only.
func owned(info os.FileInfo) bool                { return false }
func openNoFollow(name string) (*os.File, error) { return nil, errUnsafe }

func fileUID(os.FileInfo) (uint32, bool) { return 0, false }
