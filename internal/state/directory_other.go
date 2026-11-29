//go:build !darwin && !linux

package state

import "os"

// Fixture fallback where the native no-follow open is unavailable.
func openForDirectorySync(directory string) (*os.File, error) {
	want, err := os.Lstat(directory)
	if err != nil || !want.IsDir() {
		return nil, errPrivateFileUnsafe
	}
	f, err := os.Open(directory)
	if err != nil {
		return nil, err
	}
	got, err := f.Stat()
	if err != nil || !os.SameFile(want, got) {
		f.Close()
		return nil, errPrivateFileUnsafe
	}
	return f, nil
}
