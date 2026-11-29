//go:build (darwin && cgo) || linux

package artifacts

import (
	"os"
	"strings"
	"syscall"
)

const previewLiveSupported = true

type dirIdentity struct {
	dev uint64
	ino uint64
}

func singlePathComponent(seg string) bool {
	return seg != "" && seg != "." && seg != ".." && !strings.ContainsRune(seg, '/') && !strings.ContainsRune(seg, 0)
}

func collectBlockedDirIDs(paths []string) map[dirIdentity]bool {
	blocked := make(map[dirIdentity]bool, len(paths))
	add := func(info os.FileInfo) {
		if info == nil || !info.IsDir() {
			return
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			blocked[dirIdentity{dev: uint64(st.Dev), ino: st.Ino}] = true
		}
	}
	for _, p := range paths {
		if p == "" {
			continue
		}
		// Resolve both direct and symlinked protected locations (e.g. an
		// owner-managed directory symlinked into a scan root) so their real
		// target directory identity is excluded during traversal.
		if info, err := os.Stat(p); err == nil {
			add(info)
		}
		if info, err := os.Lstat(p); err == nil {
			add(info)
		}
	}
	return blocked
}

func trustedDirStat(st *syscall.Stat_t, currentUID uint32, fullPath string) bool {
	if (st.Mode & syscall.S_IFMT) != syscall.S_IFDIR {
		return false
	}
	if st.Uid != 0 && st.Uid != currentUID {
		return false
	}
	if st.Mode&(syscall.S_ISUID|syscall.S_ISGID) != 0 {
		return false
	}
	if st.Mode&syscall.S_ISVTX != 0 {
		return st.Uid == 0 && (fullPath == "/tmp" || fullPath == "/private/tmp" || fullPath == "/var/tmp" || fullPath == "/private/var/tmp")
	}
	return st.Mode&0022 == 0
}

// openVerifiedMember walks every ancestor component from "/" using atomic
// kernel openat(..., O_DIRECTORY|O_NOFOLLOW|O_CLOEXEC|O_NONBLOCK), verifies
// directory ownership, protected-directory (dev, ino) exclusions at every
// step, and allowed-root (and shallow immediate-parent) directory identity,
// atomically opens the leaf with O_NOFOLLOW|O_NONBLOCK|O_CLOEXEC, confirms
// S_IFREG, current-user ownership, st.Nlink == 1, and exact
// (dev, ino, size, mtimeNS) identity against the saved inventory member.
func openVerifiedMember(member indexedMember, matchedRoot previewRoot, policy previewRootPolicy, currentUID uint32) (*os.File, os.FileInfo, error) {
	segs := strings.Split(strings.TrimPrefix(member.path, "/"), "/")
	if len(segs) == 0 {
		return nil, nil, ErrPreviewNotFound
	}
	dirSegs := segs[:len(segs)-1]
	leaf := segs[len(segs)-1]
	if !singlePathComponent(leaf) {
		return nil, nil, ErrPreviewNotFound
	}

	rootSegs := strings.Split(strings.TrimPrefix(matchedRoot.path, "/"), "/")
	if matchedRoot.path == "/" || len(rootSegs) == 0 || len(rootSegs) > len(dirSegs) {
		return nil, nil, ErrPreviewNotFound
	}
	if matchedRoot.mode == "shallow" && len(dirSegs) != len(rootSegs) {
		return nil, nil, ErrPreviewNotFound
	}
	rootInfo, err := os.Lstat(matchedRoot.path)
	if err != nil || rootInfo.Mode()&os.ModeSymlink != 0 || !rootInfo.IsDir() {
		return nil, nil, ErrPreviewNotFound
	}
	rootStat, ok := rootInfo.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, nil, ErrPreviewNotFound
	}
	wantRootID := dirIdentity{dev: uint64(rootStat.Dev), ino: rootStat.Ino}

	blocked := collectBlockedDirIDs(policy.protectedRoots)
	if blocked[wantRootID] {
		return nil, nil, ErrPreviewNotFound
	}

	dirFD, err := openRootDirFD()
	if err != nil {
		return nil, nil, ErrPreviewNotFound
	}
	defer func() {
		if dirFD >= 0 {
			_ = syscall.Close(dirFD)
		}
	}()

	matchedRootSeen := false
	for i, seg := range dirSegs {
		if !singlePathComponent(seg) {
			return nil, nil, ErrPreviewNotFound
		}
		nextFD, err := openDirAtFD(dirFD, seg)
		if err != nil {
			return nil, nil, ErrPreviewNotFound
		}
		var st syscall.Stat_t
		if err := syscall.Fstat(nextFD, &st); err != nil ||
			(st.Mode&syscall.S_IFMT) != syscall.S_IFDIR ||
			(st.Uid != 0 && st.Uid != currentUID) {
			_ = syscall.Close(nextFD)
			return nil, nil, ErrPreviewNotFound
		}
		curID := dirIdentity{dev: uint64(st.Dev), ino: st.Ino}
		if blocked[curID] {
			_ = syscall.Close(nextFD)
			return nil, nil, ErrPreviewNotFound
		}
		if i == len(rootSegs)-1 {
			if curID != wantRootID {
				_ = syscall.Close(nextFD)
				return nil, nil, ErrPreviewNotFound
			}
			matchedRootSeen = true
		}
		_ = syscall.Close(dirFD)
		dirFD = nextFD
	}
	if !matchedRootSeen {
		return nil, nil, ErrPreviewNotFound
	}

	fileFD, err := openFileAtFD(dirFD, leaf)
	if err != nil {
		return nil, nil, ErrPreviewNotFound
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(fileFD, &st); err != nil || (st.Mode&syscall.S_IFMT) != syscall.S_IFREG {
		_ = syscall.Close(fileFD)
		return nil, nil, ErrPreviewNotFound
	}
	if err := syscall.SetNonblock(fileFD, false); err != nil {
		_ = syscall.Close(fileFD)
		return nil, nil, ErrPreviewNotFound
	}
	f := os.NewFile(uintptr(fileFD), member.path)
	held, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, ErrPreviewNotFound
	}
	if err := verifyOpenedMember(held, member, currentUID); err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	return f, held, nil
}

// openVerifiedRootsFile walks every ancestor of configPath atomically with
// openat(..., O_DIRECTORY|O_NOFOLLOW) and opens the leaf with O_NOFOLLOW,
// verifying trusted directory permissions, regular-file mode, current-user
// ownership, and non-group/world-writable permissions.
func openVerifiedRootsFile(configPath string, currentUID uint32) (*os.File, os.FileInfo, error) {
	if !strings.HasPrefix(configPath, "/") || configPath == "/" {
		return nil, nil, ErrPreviewNotFound
	}
	segs := strings.Split(strings.TrimPrefix(configPath, "/"), "/")
	if len(segs) == 0 {
		return nil, nil, ErrPreviewNotFound
	}
	dirSegs := segs[:len(segs)-1]
	leaf := segs[len(segs)-1]
	if !singlePathComponent(leaf) {
		return nil, nil, ErrPreviewNotFound
	}

	dirFD, err := openRootDirFD()
	if err != nil {
		return nil, nil, ErrPreviewNotFound
	}
	defer func() {
		if dirFD >= 0 {
			_ = syscall.Close(dirFD)
		}
	}()

	curPath := ""
	for _, seg := range dirSegs {
		if !singlePathComponent(seg) {
			return nil, nil, ErrPreviewNotFound
		}
		curPath += "/" + seg
		nextFD, err := openDirAtFD(dirFD, seg)
		if err != nil {
			return nil, nil, ErrPreviewNotFound
		}
		var st syscall.Stat_t
		if err := syscall.Fstat(nextFD, &st); err != nil || !trustedDirStat(&st, currentUID, curPath) {
			_ = syscall.Close(nextFD)
			return nil, nil, ErrPreviewNotFound
		}
		_ = syscall.Close(dirFD)
		dirFD = nextFD
	}

	fileFD, err := openFileAtFD(dirFD, leaf)
	if err != nil {
		return nil, nil, ErrPreviewNotFound
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(fileFD, &st); err != nil ||
		(st.Mode&syscall.S_IFMT) != syscall.S_IFREG ||
		st.Uid != currentUID ||
		st.Mode&0022 != 0 ||
		st.Mode&(syscall.S_ISUID|syscall.S_ISGID) != 0 {
		_ = syscall.Close(fileFD)
		return nil, nil, ErrPreviewNotFound
	}
	if err := syscall.SetNonblock(fileFD, false); err != nil {
		_ = syscall.Close(fileFD)
		return nil, nil, ErrPreviewNotFound
	}
	f := os.NewFile(uintptr(fileFD), configPath)
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, ErrPreviewNotFound
	}
	return f, info, nil
}
