package setupstore

import (
	"context"
	"errors"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// mntLocal is MNT_LOCAL from <sys/mount.h>.
const mntLocal = 0x1000

// SystemPlatform reads directory identities of this Mac. It opens
// directories without following links and without blocking, reads no file
// content and starts no process.
func SystemPlatform() Platform { return nativePlatform{} }

type nativePlatform struct{}

func (nativePlatform) UID() uint32 { return uint32(os.Getuid()) }

// Home is the home directory of the verified current UID from the user
// database. $HOME is never consulted.
func (nativePlatform) Home() (string, error) {
	record, err := user.LookupId(strconv.Itoa(os.Getuid()))
	if err != nil || !filepath.IsAbs(record.HomeDir) || filepath.Clean(record.HomeDir) != record.HomeDir {
		return "", ErrUnreadable
	}
	return record.HomeDir, nil
}

func pathError(err error, final bool) error {
	switch {
	case errors.Is(err, syscall.ENOENT):
		return ErrMissing
	case errors.Is(err, syscall.ELOOP):
		return ErrSymlink
	case errors.Is(err, syscall.ENOTDIR) && final:
		return ErrNotDirectory
	case errors.Is(err, syscall.ENOTDIR):
		return ErrMissing
	}
	return ErrUnreadable
}

// components lstats every component of a clean absolute path from the
// filesystem root. A link anywhere is refused, not resolved. It returns the
// final component's status.
func components(path string) (syscall.Stat_t, error) {
	var st syscall.Stat_t
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return st, ErrMissing
	}
	current := "/"
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if path == "/" {
		parts = nil
	}
	if err := syscall.Lstat(current, &st); err != nil {
		return st, pathError(err, len(parts) == 0)
	}
	for i, part := range parts {
		current = filepath.Join(current, part)
		if err := syscall.Lstat(current, &st); err != nil {
			return st, pathError(err, i == len(parts)-1)
		}
		switch st.Mode & syscall.S_IFMT {
		case syscall.S_IFLNK:
			return st, ErrSymlink
		case syscall.S_IFDIR:
		default:
			if i == len(parts)-1 {
				return st, ErrNotDirectory
			}
			return st, ErrMissing
		}
	}
	return st, nil
}

// openDirectory opens the final directory without following a link and
// without blocking on anything put in its place.
func openDirectory(path string) (int, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, syscall.ENOTDIR) {
			var st syscall.Stat_t
			if syscall.Lstat(path, &st) == nil && st.Mode&syscall.S_IFMT == syscall.S_IFLNK {
				return -1, ErrSymlink
			}
		}
		return -1, pathError(err, true)
	}
	return fd, nil
}

func statProof(st syscall.Stat_t) Proof {
	return Proof{Device: uint64(uint32(st.Dev)), Inode: st.Ino, Birth: time.Unix(st.Birthtimespec.Sec, st.Birthtimespec.Nsec).UTC(), UID: st.Uid, Perm: uint32(st.Mode) & 0o7777}
}

func supportedFilesystem(fs syscall.Statfs_t) bool {
	var name []byte
	for _, c := range fs.Fstypename {
		if c == 0 {
			break
		}
		name = append(name, byte(c))
	}
	kind := string(name)
	return fs.Flags&mntLocal != 0 && (kind == "apfs" || kind == "hfs")
}

// held proves an opened directory: the descriptor's own status and
// filesystem, then the path inspected again, which must still lead to that
// same directory through no link.
func held(path string, fd int) (Proof, error) {
	var st syscall.Stat_t
	var fs syscall.Statfs_t
	if syscall.Fstat(fd, &st) != nil || syscall.Fstatfs(fd, &fs) != nil {
		return Proof{}, ErrUnreadable
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFDIR {
		return Proof{}, ErrNotDirectory
	}
	again, err := components(path)
	if err != nil {
		return Proof{}, err
	}
	if again.Dev != st.Dev || again.Ino != st.Ino {
		return Proof{}, ErrChanged
	}
	proof := statProof(st)
	proof.Local = supportedFilesystem(fs)
	return proof, nil
}

func (nativePlatform) Inspect(path string) (Proof, error) {
	if _, err := components(path); err != nil {
		return Proof{}, err
	}
	fd, err := openDirectory(path)
	if err != nil {
		return Proof{}, err
	}
	defer syscall.Close(fd)
	return held(path, fd)
}

func (p nativePlatform) List(path string, expect Evidence, limit int) ([]Child, bool, error) {
	return p.ListContext(context.Background(), path, expect, limit)
}

func (nativePlatform) ListContext(ctx context.Context, path string, expect Evidence, limit int) ([]Child, bool, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, false, ErrUnavailable
	}
	if _, err := components(path); err != nil {
		return nil, false, err
	}
	fd, err := openDirectory(path)
	if err != nil {
		return nil, false, err
	}
	proof, err := held(path, fd)
	if err == nil && proof.Evidence() != expect {
		err = ErrChanged
	}
	// The descriptor is handed over blocking, so it reads as a plain
	// directory and never joins the poller.
	if err == nil && syscall.SetNonblock(fd, false) != nil {
		err = ErrUnreadable
	}
	if err != nil {
		syscall.Close(fd)
		return nil, false, err
	}
	directory := os.NewFile(uintptr(fd), path)
	defer directory.Close()
	names, err := directory.Readdirnames(limit + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, false, ErrUnreadable
	}
	more := len(names) > limit
	if more {
		names = names[:limit]
	}
	children := make([]Child, 0, len(names))
	for _, name := range names {
		if ctx != nil && ctx.Err() != nil {
			return nil, false, ErrUnavailable
		}
		children = append(children, inspectChildAtFD(fd, path, name))
	}
	// The listing belongs to the directory only if the path still leads to it.
	if again, err := components(path); err != nil || uint64(uint32(again.Dev)) != proof.Device || again.Ino != proof.Inode {
		return nil, false, ErrChanged
	}
	return children, more, nil
}

// inspectChild lstats one entry and, for a directory, checks that it opens
// and lstats its two markers. No content is read.
func inspectChild(path, name string) Child {
	child := Child{Name: name, Kind: ChildOther}
	var st syscall.Stat_t
	if syscall.Lstat(path, &st) != nil {
		child.Unreadable = true
		return child
	}
	proof := statProof(st)
	child.UID, child.Device, child.Inode, child.Birth = proof.UID, proof.Device, proof.Inode, proof.Birth
	switch st.Mode & syscall.S_IFMT {
	case syscall.S_IFLNK:
		child.Kind = ChildLink
		return child
	case syscall.S_IFDIR:
		child.Kind = ChildDirectory
	default:
		return child
	}
	fd, err := openDirectory(path)
	if err != nil {
		child.Unreadable = true
		return child
	}
	defer syscall.Close(fd)
	var openStat syscall.Stat_t
	if syscall.Fstat(fd, &openStat) != nil || openStat.Mode&syscall.S_IFMT != syscall.S_IFDIR || statProof(openStat).Evidence() != proof.Evidence() {
		child.Unreadable = true
		return child
	}
	child.Git, child.ProjectYML = markersAtFD(fd, path, proof.Evidence())
	return child
}

func (nativePlatform) InspectMarkers(path string) (Proof, bool, bool, error) {
	if _, err := components(path); err != nil {
		return Proof{}, false, false, err
	}
	fd, err := openDirectory(path)
	if err != nil {
		return Proof{}, false, false, err
	}
	defer syscall.Close(fd)
	proof, err := held(path, fd)
	if err != nil {
		return Proof{}, false, false, err
	}
	git, projectYML := markersAtFD(fd, path, proof.Evidence())
	return proof, git, projectYML, nil
}
