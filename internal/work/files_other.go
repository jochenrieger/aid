//go:build !darwin && !linux

package work

import (
	"github.com/jochenrieger/aid/internal/platform"
	"os"
)

// Other platforms cannot verify ownership here. A configured catalogue is
// reported as unsafe and nothing is opened; fixture metadata still serves.
const supported = false
const fileFlags = 0
const directoryFlags = 0

func owned(info os.FileInfo) bool                 { return false }
func openDirectory(name string) (*os.File, error) { return nil, errUnsupported }
func descriptorPath(file *os.File) string         { return "" }

func sameDirectoryIdentity(os.FileInfo, platform.DirectoryIdentity) bool { return false }
