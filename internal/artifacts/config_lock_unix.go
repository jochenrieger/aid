//go:build darwin || linux

package artifacts

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const configFileSupported = true

type configDirAnchor struct {
	path    string
	dirFile *os.File
	root    *os.Root
	info    os.FileInfo
	uid     uint32
}

func (a *configDirAnchor) Close() {
	if a == nil {
		return
	}
	if a.root != nil {
		_ = a.root.Close()
	}
	if a.dirFile != nil {
		_ = a.dirFile.Close()
	}
}

func (a *configDirAnchor) verifyStillAnchored() error {
	now, err := os.Lstat(a.path)
	if err != nil || !os.SameFile(a.info, now) {
		return errUnsafe
	}
	return nil
}

// openConfigDirAnchor validates every ancestor of dir without following
// symlinks (creating missing private 0700 tail directories when create is
// true), opens an anchored O_DIRECTORY|O_NOFOLLOW descriptor and matching
// os.Root, and confirms both refer to the exact same user-owned directory.
func openConfigDirAnchor(dir string, uid uint32, create bool) (*configDirAnchor, error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return nil, errUnsafe
	}
	sep := string(filepath.Separator)
	current := filepath.VolumeName(dir) + sep
	parts := strings.Split(strings.TrimPrefix(dir, current), sep)
	for _, part := range parts {
		if part == "" {
			continue
		}
		parent := current
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) && create {
			if mkErr := os.Mkdir(current, 0700); mkErr != nil && !errors.Is(mkErr, os.ErrExist) {
				return nil, mkErr
			}
			_ = syncDirectory(parent)
			info, err = os.Lstat(current)
		}
		if err != nil {
			return nil, err
		}
		fuid, ok := fileUID(info)
		mode := info.Mode()
		if !ok || !trustedDirectory(mode, fuid, uid, current) {
			return nil, errUnsafe
		}
		if current == dir && fuid != uid {
			return nil, errUnsafe
		}
	}

	fd, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	dirFile := os.NewFile(uintptr(fd), dir)
	dirInfo, err := dirFile.Stat()
	if err != nil {
		_ = dirFile.Close()
		return nil, err
	}
	fuid, ok := fileUID(dirInfo)
	if !ok || !trustedDirectory(dirInfo.Mode(), fuid, uid, dir) || fuid != uid {
		_ = dirFile.Close()
		return nil, errUnsafe
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		_ = dirFile.Close()
		return nil, err
	}
	rootInfo, err := root.Stat(".")
	if err != nil || !os.SameFile(dirInfo, rootInfo) {
		_ = root.Close()
		_ = dirFile.Close()
		return nil, errUnsafe
	}
	return &configDirAnchor{
		path:    dir,
		dirFile: dirFile,
		root:    root,
		info:    dirInfo,
		uid:     uid,
	}, nil
}

// lock acquires an exclusive flock on .roots.lock relative to the anchored
// directory descriptor, honoring ctx cancellation via non-blocking retry.
// O_NONBLOCK prevents hanging on a FIFO placed at .roots.lock.
func (a *configDirAnchor) lock(ctx context.Context) (func(), error) {
	f, err := a.root.OpenFile(".roots.lock", os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	fuid, ok := fileUID(info)
	if !ok || !info.Mode().IsRegular() || fuid != a.uid || info.Mode().Perm()&0022 != 0 {
		_ = f.Close()
		return nil, errUnsafe
	}
	if err := syscall.SetNonblock(int(f.Fd()), false); err != nil {
		_ = f.Close()
		return nil, err
	}
	for {
		if err := ctx.Err(); err != nil {
			_ = f.Close()
			return nil, err
		}
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			if err := a.verifyStillAnchored(); err != nil {
				_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				_ = f.Close()
				return nil, err
			}
			return func() {
				_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				_ = f.Close()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) && !errors.Is(err, syscall.EINTR) {
			_ = f.Close()
			return nil, err
		}
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			_ = f.Close()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

// readFile reads name strictly through the anchored directory descriptor.
// O_NONBLOCK prevents hanging on a FIFO before verifying the file is regular.
func (a *configDirAnchor) readFile(name string) ([]byte, error) {
	f, err := a.root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	fuid, ok := fileUID(info)
	if !ok || !info.Mode().IsRegular() || fuid != a.uid || info.Mode().Perm()&0022 != 0 || info.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
		return nil, errUnsafe
	}
	if err := syscall.SetNonblock(int(f.Fd()), false); err != nil {
		return nil, err
	}
	if info.Size() > rootsConfigLimit {
		return nil, errUnsafe
	}
	data, err := io.ReadAll(io.LimitReader(f, rootsConfigLimit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > rootsConfigLimit {
		return nil, errUnsafe
	}
	after, err := f.Stat()
	if err != nil || !os.SameFile(info, after) || after.Size() != info.Size() || after.ModTime() != info.ModTime() {
		return nil, errUnsafe
	}
	return data, nil
}

// writeAtomic stages a 0600 temporary file and atomically renames it to name
// strictly through the anchored directory descriptor. If rename commits and
// only the trailing directory sync fails, it returns (true, ErrConfigWriteUncertain).
func (a *configDirAnchor) writeAtomic(name string, data []byte) (durabilityUncertain bool, err error) {
	if err := a.verifyStillAnchored(); err != nil {
		return false, err
	}
	if info, lerr := a.root.Lstat(name); lerr == nil {
		fuid, ok := fileUID(info)
		if !ok || !info.Mode().IsRegular() || fuid != a.uid || info.Mode().Perm()&0022 != 0 {
			return false, errUnsafe
		}
	} else if !errors.Is(lerr, os.ErrNotExist) {
		return false, lerr
	}

	var rnd [12]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return false, err
	}
	tmpName := "." + name + ".tmp-" + hex.EncodeToString(rnd[:])
	tmp, err := a.root.OpenFile(tmpName, os.O_RDWR|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return false, err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = a.root.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	if err := a.verifyStillAnchored(); err != nil {
		return false, err
	}
	if err := a.root.Rename(tmpName, name); err != nil {
		return false, err
	}
	cleanup = false
	if err := a.dirFile.Sync(); err != nil {
		return true, ErrConfigWriteUncertain
	}
	return false, nil
}

func readVerifiedConfigFile(path string, uid uint32) ([]byte, error) {
	anchor, err := openConfigDirAnchor(filepath.Dir(path), uid, false)
	if err != nil {
		return nil, err
	}
	defer anchor.Close()
	return anchor.readFile(filepath.Base(path))
}

func syncDirectory(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
