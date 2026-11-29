//go:build !darwin && !linux

package artifactscan

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
)

var errReplacedAfterRename = fmt.Errorf("replaced after rename")

type dirAnchor struct {
	info os.FileInfo
}

func (a *dirAnchor) Close()                                                 {}
func (a *dirAnchor) ancestorIndex(os.FileInfo) int                          { return -1 }
func (a *dirAnchor) canonicalRelativeFrom(int) []string                     { return nil }
func (a *dirAnchor) canonicalFullPath() string                              { return "" }
func (a *dirAnchor) canonicalChild(s string, _ os.FileInfo) (string, error) { return s, nil }
func verifyGitCommonDirAnchor(*dirAnchor, uint32) bool                      { return false }
func (a *dirAnchor) lockFile(string, uint32) (func(), error)                { return nil, platformAvailable() }
func (a *dirAnchor) lockState(uint32) (func(), error)                       { return nil, platformAvailable() }
func (a *dirAnchor) lstatChild(string) (metadata, error)                    { return metadata{}, platformAvailable() }
func (a *dirAnchor) lstatChildInfo(string) (os.FileInfo, error)             { return nil, platformAvailable() }
func (a *dirAnchor) readDirEntries(int) ([]fs.DirEntry, error)              { return nil, platformAvailable() }
func (a *dirAnchor) openFreshDir() (*os.File, error)                        { return nil, platformAvailable() }
func (a *dirAnchor) openChildDir(string) (*dirAnchor, error)                { return nil, platformAvailable() }
func (a *dirAnchor) readPrivateMeta(context.Context, string, uint32) ([]byte, metadata, error) {
	return nil, metadata{}, platformAvailable()
}
func (a *dirAnchor) readFileChecked(context.Context, string, uint32, int64, bool) ([]byte, os.FileInfo, error) {
	return nil, nil, platformAvailable()
}
func (a *dirAnchor) atomicWriteChecked(context.Context, string, []byte, func(string, string) error, func() error) error {
	return platformAvailable()
}
func (a *dirAnchor) readBoundedRegular(context.Context, string, uint32, int64) ([]byte, os.FileInfo, bool, error) {
	return nil, nil, false, platformAvailable()
}
func readBoundedFileAt(context.Context, string, string, uint32, int64) ([]byte, bool, error) {
	return nil, false, platformAvailable()
}
func openAnchoredRawPath(string, string, uint32) (*dirAnchor, string, error) {
	return nil, "", platformAvailable()
}
func (a *dirAnchor) hasNestedGitMarker(string, string) bool  { return true }
func openAnchoredDir(string) (*dirAnchor, error)             { return nil, platformAvailable() }
func openCanonicalAnchoredDir(string) (*dirAnchor, error)    { return nil, platformAvailable() }
func ensureAnchoredDir(string, uint32) (*dirAnchor, error)   { return nil, platformAvailable() }
func openAnchoredWalker(string) (anchoredWalker, error)      { return nil, platformAvailable() }
func openGitDirPath(string, uint32) (*os.File, error)        { return nil, platformAvailable() }
func verifyGitMarkerPath(string, uint32) error               { return platformAvailable() }
func verifyGitToplevelPath(string, string, uint32) error     { return platformAvailable() }
func verifyGitMarkerAnchor(*dirAnchor, string, uint32) error { return platformAvailable() }
func newAnchoredCandidateFS(string, *dirAnchor) candidateFS  { return systemFS{} }

func platformAvailable() error {
	return fmt.Errorf("agent-artifacts is unavailable on this platform (POSIX flock required)")
}
func fileMetadata(os.FileInfo) (metadata, error) { return metadata{}, platformAvailable() }
func openDirectory(string) (*os.File, error)     { return nil, platformAvailable() }
func lockState(string) (func(), error)           { return nil, platformAvailable() }
func openPrivate(string) (*os.File, error)       { return nil, platformAvailable() }
func configureGitProcess(cmd *exec.Cmd)          {}

func pythonOSError(e error) string { return e.Error() }
