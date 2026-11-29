//go:build darwin && cgo

package setupstore

/*
#include <fcntl.h>
#include <stdint.h>
#include <stdlib.h>
#include <sys/stat.h>

static int aid_setup_marker_mode(int dirfd, const char *name, unsigned int *mode) {
	struct stat st;
	if (fstatat(dirfd, name, &st, AT_SYMLINK_NOFOLLOW) != 0) {
		return -1;
	}
	*mode = (unsigned int)(st.st_mode & S_IFMT);
	return 0;
}

static int aid_setup_lstat_child(int dirfd, const char *name, uint32_t *dev, uint64_t *ino, uint32_t *uid, uint32_t *mode, int64_t *bsec, int64_t *bnsec) {
	struct stat st;
	if (fstatat(dirfd, name, &st, AT_SYMLINK_NOFOLLOW) != 0) {
		return -1;
	}
	*dev = (uint32_t)st.st_dev;
	*ino = (uint64_t)st.st_ino;
	*uid = (uint32_t)st.st_uid;
	*mode = (uint32_t)st.st_mode;
	*bsec = (int64_t)st.st_birthtimespec.tv_sec;
	*bnsec = (int64_t)st.st_birthtimespec.tv_nsec;
	return 0;
}

static int aid_setup_open_child_dir(int dirfd, const char *name) {
	return openat(dirfd, name, O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_NONBLOCK | O_CLOEXEC);
}
*/
import "C"

import (
	"strings"
	"syscall"
	"time"
	"unsafe"
)

var (
	cDotGit     = C.CString(".git")
	cProjectYML = C.CString("PROJECT.yml")
)

func markersAtFD(fd int, _ string, _ Evidence) (git, projectYML bool) {
	var mode C.uint
	if C.aid_setup_marker_mode(C.int(fd), cDotGit, &mode) == 0 {
		git = uint32(mode) == syscall.S_IFDIR || uint32(mode) == syscall.S_IFREG
	}
	if C.aid_setup_marker_mode(C.int(fd), cProjectYML, &mode) == 0 {
		projectYML = uint32(mode) == syscall.S_IFREG
	}
	return git, projectYML
}

// inspectChildAtFD inspects one directory entry strictly relative to the held
// parent directory descriptor using fstatat/openat without following symlinks.
func inspectChildAtFD(dirfd int, parentPath, name string) Child {
	child := Child{Name: name, Kind: ChildOther}
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
		child.Unreadable = true
		return child
	}
	cName := C.CString(name)
	defer C.free(unsafe.Pointer(cName))

	var dev, uid, mode C.uint32_t
	var ino C.uint64_t
	var bsec, bnsec C.int64_t
	if C.aid_setup_lstat_child(C.int(dirfd), cName, &dev, &ino, &uid, &mode, &bsec, &bnsec) != 0 {
		child.Unreadable = true
		return child
	}
	birth := time.Unix(int64(bsec), int64(bnsec)).UTC()
	proof := Proof{Device: uint64(dev), Inode: uint64(ino), Birth: birth, UID: uint32(uid), Perm: uint32(mode) & 0o7777}
	child.UID, child.Device, child.Inode, child.Birth = proof.UID, proof.Device, proof.Inode, proof.Birth
	switch uint32(mode) & syscall.S_IFMT {
	case syscall.S_IFLNK:
		child.Kind = ChildLink
		return child
	case syscall.S_IFDIR:
		child.Kind = ChildDirectory
	default:
		return child
	}
	childFD := int(C.aid_setup_open_child_dir(C.int(dirfd), cName))
	if childFD < 0 {
		child.Unreadable = true
		return child
	}
	defer syscall.Close(childFD)
	var openStat syscall.Stat_t
	if syscall.Fstat(childFD, &openStat) != nil || openStat.Mode&syscall.S_IFMT != syscall.S_IFDIR || statProof(openStat).Evidence() != proof.Evidence() {
		child.Unreadable = true
		return child
	}
	child.Git, child.ProjectYML = markersAtFD(childFD, parentPath, proof.Evidence())
	return child
}
