//go:build darwin || linux

package work

import (
	"os"
	"runtime"
	"strconv"
	"syscall"

	"github.com/jochenrieger/aid/internal/platform"
)

const supported = true

// fileFlags keep the open of a FIFO from blocking. A root resolves a link in
// the final name itself, so O_NOFOLLOW adds no refusal there; the read checks
// the name after the open instead.
const fileFlags = syscall.O_NOFOLLOW | syscall.O_NONBLOCK

// directoryFlags make an open fail at once on anything but a directory.
const directoryFlags = syscall.O_DIRECTORY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK

func owned(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Uid == uint32(os.Getuid())
}

// openDirectory opens a directory by path. The final name is not followed
// when it is a link, and a FIFO in its place fails instead of blocking.
func openDirectory(name string) (*os.File, error) {
	fd, err := syscall.Open(name, syscall.O_RDONLY|syscall.O_CLOEXEC|directoryFlags, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: name, Err: err}
	}
	return os.NewFile(uintptr(fd), name), nil
}

// descriptorPath names an open descriptor of this process.
func descriptorPath(file *os.File) string {
	if runtime.GOOS == "linux" {
		return "/proc/self/fd/" + strconv.FormatUint(uint64(file.Fd()), 10)
	}
	return "/dev/fd/" + strconv.FormatUint(uint64(file.Fd()), 10)
}

// Birth is proved on a still-held native descriptor. Matching the actual
// read root to its device/inode while that descriptor remains open proves
// the read uses that same directory incarnation, including on cached reads.
func sameDirectoryIdentity(info os.FileInfo, i platform.DirectoryIdentity) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	device := uint64(st.Dev)
	if runtime.GOOS == "darwin" {
		device = uint64(uint32(st.Dev))
	}
	return device == i.Device && st.Ino == i.Inode
}
