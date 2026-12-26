//go:build darwin || linux

package artifactscan

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

var errExcludedComponent = errors.New("excluded path component")
var errReplacedAfterRename = errors.New("replaced after rename")

type dirAnchor struct {
	root          *os.Root
	file          *os.File
	info          os.FileInfo
	ancestors     []os.FileInfo
	canonicalSegs []string
}

func (a *dirAnchor) Close() {
	if a == nil {
		return
	}
	if a.file != nil {
		a.file.Close()
	}
	if a.root != nil {
		a.root.Close()
	}
}

func stepAnchoredChild(parent *os.Root, seg string) (*os.Root, os.FileInfo, error) {
	before, err := parent.Lstat(seg)
	if err != nil {
		return nil, nil, err
	}
	if before.Mode()&os.ModeSymlink != 0 {
		return nil, nil, fmt.Errorf("%w: Refusing symlink in path: %s", errExcludedComponent, seg)
	}
	if !before.IsDir() {
		return nil, nil, fmt.Errorf("%w: expected directory: %s", errExcludedComponent, seg)
	}
	child, err := parent.OpenRoot(seg + "/.")
	if err != nil {
		return nil, nil, err
	}
	f, err := child.Open(".")
	if err != nil {
		child.Close()
		return nil, nil, err
	}
	held, err := f.Stat()
	f.Close()
	if err != nil {
		child.Close()
		return nil, nil, err
	}
	after, err := parent.Lstat(seg)
	if err != nil || after.Mode()&os.ModeSymlink != 0 || !after.IsDir() || !os.SameFile(before, held) || !os.SameFile(after, held) {
		child.Close()
		return nil, nil, fmt.Errorf("%w: directory component changed during traversal: %s", errExcludedComponent, seg)
	}
	return child, held, nil
}

func openAnchoredDir(p string) (*dirAnchor, error) {
	return openAnchoredDirMode(p, false)
}

func openCanonicalAnchoredDir(p string) (*dirAnchor, error) {
	return openAnchoredDirMode(p, true)
}

func canonicalChildName(parent *os.Root, seg string, expected os.FileInfo) (string, error) {
	f, err := parent.Open(".")
	if err != nil {
		return "", err
	}
	defer f.Close()
	if canon, supported, perr := canonicalChildNamePlatform(f, seg); supported {
		if perr != nil {
			return "", perr
		}
		if canon != "" {
			return canon, nil
		}
	}
	names, err := f.Readdirnames(-1)
	if err != nil {
		return "", err
	}
	for _, n := range names {
		if n == seg {
			return seg, nil
		}
	}
	// Non-exact query without platform getattrlistat support: collect ALL entries
	// in parentDir sharing expected's (dev, ino) FIRST without short-circuiting on
	// case-fold. If multiple hard links share (dev, ino), fail closed rather than
	// guessing which sibling name the caller intended.
	var sameInoMatches []string
	for _, n := range names {
		info, lerr := parent.Lstat(n)
		if lerr != nil {
			if os.IsNotExist(lerr) {
				continue
			}
			return "", fmt.Errorf("cannot stat sibling %s during canonicalization: %w", n, lerr)
		}
		if os.SameFile(info, expected) {
			sameInoMatches = append(sameInoMatches, n)
		}
	}
	if len(sameInoMatches) == 1 {
		return sameInoMatches[0], nil
	}
	if len(sameInoMatches) > 1 {
		return "", fmt.Errorf("ambiguous hard-linked directory entry for %s", seg)
	}
	return seg, nil
}

func openAnchoredDirMode(p string, canonicalize bool) (*dirAnchor, error) {
	if !filepath.IsAbs(p) || filepath.Clean(p) != p {
		return nil, fmt.Errorf("directory path must be clean and absolute: %s", p)
	}
	curRoot, err := os.OpenRoot("/")
	if err != nil {
		return nil, err
	}
	rootFile, err := curRoot.Open(".")
	if err != nil {
		curRoot.Close()
		return nil, err
	}
	rootInfo, err := rootFile.Stat()
	rootFile.Close()
	if err != nil || !rootInfo.IsDir() {
		curRoot.Close()
		return nil, fmt.Errorf("filesystem root unavailable")
	}
	ancestors := []os.FileInfo{rootInfo}
	canonSegs := []string{}
	rel := strings.TrimPrefix(p, "/")
	if rel != "" {
		for _, seg := range strings.Split(rel, "/") {
			if seg == "" || seg == "." || seg == ".." {
				curRoot.Close()
				return nil, fmt.Errorf("invalid directory component: %s", seg)
			}
			nextRoot, nextInfo, err := stepAnchoredChild(curRoot, seg)
			if err != nil {
				curRoot.Close()
				return nil, fmt.Errorf("cannot safely traverse %s in %s: %w", seg, p, err)
			}
			cseg := seg
			if canonicalize {
				var cerr error
				cseg, cerr = canonicalChildName(curRoot, seg, nextInfo)
				if cerr != nil {
					nextRoot.Close()
					curRoot.Close()
					return nil, fmt.Errorf("cannot canonicalize %s in %s: %w", seg, p, cerr)
				}
			}
			curRoot.Close()
			curRoot = nextRoot
			ancestors = append(ancestors, nextInfo)
			canonSegs = append(canonSegs, cseg)
		}
	}
	f, err := curRoot.Open(".")
	if err != nil {
		curRoot.Close()
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || !info.IsDir() || !os.SameFile(info, ancestors[len(ancestors)-1]) {
		f.Close()
		curRoot.Close()
		return nil, fmt.Errorf("anchored directory identity changed: %s", p)
	}
	return &dirAnchor{root: curRoot, file: f, info: info, ancestors: ancestors, canonicalSegs: canonSegs}, nil
}

// ensureAnchoredDir walks from "/" through verified non-symlink directory
// descriptors and creates missing trailing components with Mkdirat (0700).
func ensureAnchoredDir(p string, uid uint32) (*dirAnchor, error) {
	if !filepath.IsAbs(p) || filepath.Clean(p) != p {
		return nil, fmt.Errorf("directory path must be clean and absolute: %s", p)
	}
	curRoot, err := os.OpenRoot("/")
	if err != nil {
		return nil, err
	}
	rootFile, err := curRoot.Open(".")
	if err != nil {
		curRoot.Close()
		return nil, err
	}
	rootInfo, err := rootFile.Stat()
	rootFile.Close()
	if err != nil || !rootInfo.IsDir() {
		curRoot.Close()
		return nil, fmt.Errorf("filesystem root unavailable")
	}
	ancestors := []os.FileInfo{rootInfo}
	rel := strings.TrimPrefix(p, "/")
	if rel != "" {
		for _, seg := range strings.Split(rel, "/") {
			if seg == "" || seg == "." || seg == ".." {
				curRoot.Close()
				return nil, fmt.Errorf("invalid directory component: %s", seg)
			}
			_, lerr := curRoot.Lstat(seg)
			if os.IsNotExist(lerr) {
				if merr := curRoot.Mkdir(seg, 0700); merr != nil && !os.IsExist(merr) {
					curRoot.Close()
					return nil, fmt.Errorf("cannot create directory %s in %s: %w", seg, p, merr)
				}
				info, err := curRoot.Lstat(seg)
				if err != nil {
					curRoot.Close()
					return nil, err
				}
				m, err := fileMetadata(info)
				if err != nil || m.Mode&os.ModeSymlink != 0 || !m.Mode.IsDir() || m.UID != uid || m.Mode.Perm()&0022 != 0 {
					curRoot.Close()
					return nil, fmt.Errorf("created directory %s in %s failed ownership or mode verification", seg, p)
				}
				if pf, err := curRoot.Open("."); err == nil {
					_ = pf.Sync()
					pf.Close()
				}
			} else if lerr != nil {
				curRoot.Close()
				return nil, lerr
			}
			nextRoot, nextInfo, err := stepAnchoredChild(curRoot, seg)
			curRoot.Close()
			if err != nil {
				return nil, fmt.Errorf("cannot safely traverse %s in %s: %w", seg, p, err)
			}
			curRoot = nextRoot
			ancestors = append(ancestors, nextInfo)
		}
	}
	f, err := curRoot.Open(".")
	if err != nil {
		curRoot.Close()
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || !info.IsDir() || !os.SameFile(info, ancestors[len(ancestors)-1]) {
		f.Close()
		curRoot.Close()
		return nil, fmt.Errorf("anchored directory identity changed: %s", p)
	}
	return &dirAnchor{root: curRoot, file: f, info: info, ancestors: ancestors}, nil
}

func (a *dirAnchor) ancestorIndex(target os.FileInfo) int {
	for i, anc := range a.ancestors {
		if os.SameFile(anc, target) {
			return i
		}
	}
	return -1
}

func (a *dirAnchor) canonicalRelativeFrom(ancestorIdx int) []string {
	if ancestorIdx < 0 || ancestorIdx > len(a.canonicalSegs) {
		return nil
	}
	return append([]string{}, a.canonicalSegs[ancestorIdx:]...)
}

func (a *dirAnchor) canonicalFullPath() string {
	if a == nil || len(a.canonicalSegs) == 0 {
		return "/"
	}
	return "/" + strings.Join(a.canonicalSegs, "/")
}

func (a *dirAnchor) canonicalChild(name string, expected os.FileInfo) (string, error) {
	if a == nil || a.root == nil || expected == nil {
		return name, nil
	}
	return canonicalChildName(a.root, name, expected)
}

func (a *dirAnchor) lockFile(name string, uid uint32) (func(), error) {
	return a.lockNamedFile(name, "roots", uid)
}

func (a *dirAnchor) lockState(uid uint32) (func(), error) {
	return a.lockNamedFile(".lock", "state", uid)
}

func (a *dirAnchor) lockNamedFile(name, kind string, uid uint32) (func(), error) {
	f, err := a.root.OpenFile(name, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return nil, fmt.Errorf("Cannot safely open %s lock: %w", kind, err)
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("Cannot safely open %s lock: %w", kind, err)
	}
	m, err := fileMetadata(info)
	if err != nil || !m.Mode.IsRegular() || m.UID != uid {
		f.Close()
		return nil, fmt.Errorf("Cannot safely open %s lock: expected owned regular file", kind)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if kind == "state" {
			return nil, fmt.Errorf("Another agent-artifacts writer holds the state lock: %w", errors.Join(ErrStateLocked, err))
		}
		return nil, fmt.Errorf("Another agent-artifacts writer holds the %s lock: %w", kind, err)
	}
	return func() { _ = f.Close() }, nil
}

func (a *dirAnchor) lstatChild(name string) (metadata, error) {
	info, err := a.root.Lstat(name)
	if err != nil {
		return metadata{}, err
	}
	return fileMetadata(info)
}

func (a *dirAnchor) lstatChildInfo(name string) (os.FileInfo, error) {
	return a.root.Lstat(name)
}

func (a *dirAnchor) readDirEntries(n int) ([]fs.DirEntry, error) {
	if a == nil || a.file == nil {
		return nil, fmt.Errorf("missing directory anchor")
	}
	return a.file.ReadDir(n)
}

func (a *dirAnchor) openFreshDir() (*os.File, error) {
	if a == nil || a.root == nil {
		return nil, fmt.Errorf("missing directory anchor")
	}
	return a.root.Open(".")
}

func (a *dirAnchor) openChildDir(seg string) (*dirAnchor, error) {
	if a == nil || a.root == nil {
		return nil, fmt.Errorf("missing directory anchor")
	}
	nextRoot, nextInfo, err := stepAnchoredChild(a.root, seg)
	if err != nil {
		return nil, err
	}
	f, err := nextRoot.Open(".")
	if err != nil {
		nextRoot.Close()
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || !info.IsDir() || !os.SameFile(info, nextInfo) {
		f.Close()
		nextRoot.Close()
		return nil, fmt.Errorf("anchored child directory identity changed: %s", seg)
	}
	return &dirAnchor{root: nextRoot, file: f, info: info}, nil
}

func (a *dirAnchor) readPrivateMeta(ctx context.Context, name string, uid uint32) ([]byte, metadata, error) {
	if err := ctx.Err(); err != nil {
		return nil, metadata{}, err
	}
	info, err := a.root.Lstat(name)
	if err != nil {
		return nil, metadata{}, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, metadata{}, fmt.Errorf("Refusing symlink state/config file: %s", name)
	}
	f, err := a.root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, metadata{}, err
	}
	defer f.Close()
	held, err := f.Stat()
	if err != nil {
		return nil, metadata{}, err
	}
	m, err := fileMetadata(held)
	if err != nil {
		return nil, metadata{}, err
	}
	if !os.SameFile(info, held) || !held.Mode().IsRegular() || m.UID != uid || held.Mode().Perm()&0022 != 0 {
		return nil, metadata{}, fmt.Errorf("expected owned regular state/config file without group or other write permission: %s", name)
	}
	if held.Size() > jsonFileLimit {
		return nil, metadata{}, fmt.Errorf("JSON size limit exceeded in %s", name)
	}
	var buf bytes.Buffer
	limited := io.LimitReader(f, jsonFileLimit+1)
	chunk := make([]byte, 32768)
	for {
		if err := ctx.Err(); err != nil {
			return nil, metadata{}, err
		}
		n, rerr := limited.Read(chunk)
		if n > 0 {
			buf.Write(chunk[:n])
		}
		if rerr != nil {
			if rerr == io.EOF {
				break
			}
			return nil, metadata{}, rerr
		}
	}
	if buf.Len() > jsonFileLimit {
		return nil, metadata{}, fmt.Errorf("JSON size limit exceeded in %s", name)
	}
	return buf.Bytes(), m, nil
}

// readFileChecked opens name directly from the anchored directory descriptor
// without pathname traversal, enforces regular-file, ownership, permission and
// size bounds on the opened descriptor, and reads bounded bytes along with the
// opened file identity.
func (a *dirAnchor) readFileChecked(ctx context.Context, name string, uid uint32, maxBytes int64, requirePrivate bool) ([]byte, os.FileInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	f, err := a.openChildReadNoFollow(name)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, nil, fmt.Errorf("Refusing symlink state/config file: %s", name)
		}
		return nil, nil, err
	}
	defer f.Close()
	held, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	m, err := fileMetadata(held)
	if err != nil {
		return nil, nil, err
	}
	if !held.Mode().IsRegular() || m.UID != uid {
		return nil, nil, fmt.Errorf("expected owned regular state file: %s", name)
	}
	if requirePrivate {
		if held.Mode()&(os.ModePerm|os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0600 {
			return nil, nil, fmt.Errorf("expected mode 0600 private state file: %s", name)
		}
	} else if held.Mode().Perm()&0022 != 0 {
		return nil, nil, fmt.Errorf("expected owned regular state/config file without group or other write permission: %s", name)
	}
	if held.Size() > maxBytes {
		return nil, nil, fmt.Errorf("JSON size limit exceeded in %s", name)
	}
	var buf bytes.Buffer
	limited := io.LimitReader(f, maxBytes+1)
	chunk := make([]byte, 32768)
	for {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		n, rerr := limited.Read(chunk)
		if n > 0 {
			buf.Write(chunk[:n])
		}
		if rerr != nil {
			if rerr == io.EOF {
				break
			}
			return nil, nil, rerr
		}
	}
	if int64(buf.Len()) > maxBytes {
		return nil, nil, fmt.Errorf("JSON size limit exceeded in %s", name)
	}
	return buf.Bytes(), held, nil
}

func (a *dirAnchor) atomicWriteChecked(ctx context.Context, name string, data []byte, fault func(string, string) error, beforeRename func() error) error {
	check := func(step string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if fault != nil {
			if err := fault(step, name); err != nil {
				return err
			}
		}
		return ctx.Err()
	}
	if err := check("before-open"); err != nil {
		return err
	}
	if info, err := a.root.Lstat(name); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("Refusing symlink output: %s", name)
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	tmpName := "." + name + "-" + hex.EncodeToString(nonce[:])
	f, err := a.root.OpenFile(tmpName, os.O_RDWR|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return err
	}
	renamed := false
	defer func() {
		f.Close()
		if !renamed {
			_ = a.root.Remove(tmpName)
		}
	}()
	rem := data
	for len(rem) > 0 {
		if err := check("write"); err != nil {
			return err
		}
		n := len(rem)
		if n > 32768 {
			n = 32768
		}
		w, err := f.Write(rem[:n])
		if err != nil {
			return err
		}
		if w != n {
			return io.ErrShortWrite
		}
		rem = rem[n:]
	}
	if err := check("sync"); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := check("rename"); err != nil {
		return err
	}
	if beforeRename != nil {
		if err := beforeRename(); err != nil {
			return err
		}
	}
	if info, err := a.root.Lstat(name); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("Refusing symlink output: %s", name)
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := a.root.Rename(tmpName, name); err != nil {
		return err
	}
	renamed = true
	if fault != nil {
		if err := fault("sync-directory", name); err != nil {
			return fmt.Errorf("%s was replaced but its directory sync failed: %w", name, errors.Join(errReplacedAfterRename, err))
		}
	}
	if err := a.file.Sync(); err != nil {
		return fmt.Errorf("%s was replaced but its directory sync failed: %w", name, errors.Join(errReplacedAfterRename, err))
	}
	if err := check("after-rename"); err != nil {
		return fmt.Errorf("%s was replaced before failure: %w", name, errors.Join(errReplacedAfterRename, err))
	}
	return nil
}

func (a *dirAnchor) readBoundedRegular(ctx context.Context, name string, uid uint32, maxBytes int64) ([]byte, os.FileInfo, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, false, err
	}
	f, err := a.openChildReadNoFollow(name)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, false, nil
		}
		if errors.Is(err, syscall.ELOOP) {
			return nil, nil, true, fmt.Errorf("Refusing symlink file: %s", name)
		}
		return nil, nil, true, err
	}
	defer f.Close()
	held, err := f.Stat()
	if err != nil {
		return nil, nil, true, err
	}
	m, err := fileMetadata(held)
	if err != nil {
		return nil, nil, true, err
	}
	if !held.Mode().IsRegular() {
		return nil, nil, true, fmt.Errorf("expected regular file: %s", name)
	}
	if m.UID != uid {
		return nil, nil, true, fmt.Errorf("Refusing foreign-owned file: %s", name)
	}
	if held.Size() <= 0 {
		return nil, nil, true, fmt.Errorf("empty file: %s", name)
	}
	if held.Size() > maxBytes {
		return nil, nil, true, fmt.Errorf("file size limit (%d bytes) exceeded: %s", maxBytes, name)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, nil, true, err
	}
	if int64(len(data)) > maxBytes {
		return nil, nil, true, fmt.Errorf("file size limit (%d bytes) exceeded: %s", maxBytes, name)
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return nil, nil, true, fmt.Errorf("file contains NUL byte: %s", name)
	}
	return data, held, true, nil
}

func readBoundedFileAt(ctx context.Context, dirPath, name string, uid uint32, maxBytes int64) ([]byte, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	anchor, err := openAnchoredDir(dirPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer anchor.Close()
	data, _, found, err := anchor.readBoundedRegular(ctx, name, uid, maxBytes)
	return data, found, err
}

func (a *anchoredCandidateFS) ReadSmallFile(ctx context.Context, dirPath, name string, uid uint32, maxBytes int64) ([]byte, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	segs, ok := a.relativeSegments(dirPath)
	if !ok {
		return nil, false, &os.PathError{Op: "open", Path: dirPath, Err: os.ErrPermission}
	}
	if len(segs) == 0 {
		data, _, found, err := a.anchor.readBoundedRegular(ctx, name, uid, maxBytes)
		return data, found, err
	}
	r, info, err := a.stepDir(segs)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	f, err := r.Open(".")
	if err != nil {
		r.Close()
		return nil, false, err
	}
	sub := &dirAnchor{root: r, file: f, info: info}
	defer sub.Close()
	data, _, found, err := sub.readBoundedRegular(ctx, name, uid, maxBytes)
	return data, found, err
}

func readSmallRootFile(root *os.Root, name string, uid uint32, maxSize int64) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	im, err := fileMetadata(info)
	if err != nil {
		return nil, err
	}
	if im.Mode&os.ModeSymlink != 0 || !im.Mode.IsRegular() || im.UID != uid || im.Size <= 0 || im.Size > maxSize {
		return nil, fmt.Errorf("unsafe regular file %s", name)
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	held, err := f.Stat()
	if err != nil {
		return nil, err
	}
	hm, err := fileMetadata(held)
	if err != nil || !os.SameFile(info, held) || !held.Mode().IsRegular() || hm.UID != uid || held.Size() > maxSize {
		return nil, fmt.Errorf("unsafe regular file %s", name)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if err != nil || int64(len(data)) > maxSize || bytes.IndexByte(data, 0) >= 0 {
		return nil, fmt.Errorf("malformed or oversized file %s", name)
	}
	return data, nil
}

func verifyGitOptionalRegular(root *os.Root, name string, uid uint32) error {
	info, err := root.Lstat(name)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	m, err := fileMetadata(info)
	if err != nil || m.Mode&os.ModeSymlink != 0 || !m.Mode.IsRegular() || m.UID != uid {
		return fmt.Errorf("unsafe Git metadata file %s", name)
	}
	return nil
}

func verifyGitRefPath(root *os.Root, refSegs []string, uid uint32) error {
	if len(refSegs) == 0 {
		return nil
	}
	cur := root
	own := false
	defer func() {
		if own && cur != nil {
			cur.Close()
		}
	}()
	for _, seg := range refSegs[:len(refSegs)-1] {
		info, err := cur.Lstat(seg)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		m, err := fileMetadata(info)
		if err != nil || m.Mode&os.ModeSymlink != 0 || !m.Mode.IsDir() || m.UID != uid {
			return fmt.Errorf("unsafe Git ref directory component %s", seg)
		}
		next, _, err := stepAnchoredChild(cur, seg)
		if err != nil {
			return fmt.Errorf("unsafe Git ref directory component %s: %w", seg, err)
		}
		if own {
			cur.Close()
		}
		cur = next
		own = true
	}
	leaf := refSegs[len(refSegs)-1]
	info, err := cur.Lstat(leaf)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	m, err := fileMetadata(info)
	if err != nil || m.Mode&os.ModeSymlink != 0 || !m.Mode.IsRegular() || m.UID != uid || m.Size > 4096 {
		return fmt.Errorf("unsafe Git ref file %s", leaf)
	}
	f, err := cur.OpenFile(leaf, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	held, err := f.Stat()
	if err != nil {
		return err
	}
	hm, err := fileMetadata(held)
	if err != nil || !os.SameFile(info, held) || !held.Mode().IsRegular() || hm.UID != uid || held.Size() > 4096 {
		return fmt.Errorf("unsafe Git ref file %s", leaf)
	}
	return nil
}

func safeDirComponentOwner(m metadata, uid uint32) bool {
	if m.UID == uid {
		return true
	}
	if m.UID == 0 && (m.Mode.Perm()&0022 == 0 || m.Mode&os.ModeSticky != 0) {
		return true
	}
	return false
}

// openAnchoredRawPath resolves rawTarget relative to basePath (or "/" when
// absolute) by traversing every raw segment sequentially BEFORE any lexical
// cleaning. Intermediate "dangling/.." or "symlink/.." segments therefore fail
// immediately at the dangling or symlinked component instead of being collapsed
// away by filepath.Clean.
func openAnchoredRawPath(basePath, rawTarget string, uid uint32) (*dirAnchor, string, error) {
	if rawTarget == "" {
		return nil, "", fmt.Errorf("empty directory target")
	}
	for i := 0; i < len(rawTarget); i++ {
		c := rawTarget[i]
		if c == 0 || c == '\\' || c < 0x20 || c == 0x7f {
			return nil, "", fmt.Errorf("invalid character in directory target")
		}
	}

	type anchoredFrame struct {
		root *os.Root
		info os.FileInfo
		seg  string
	}
	stack := make([]anchoredFrame, 0, 16)
	closeAll := func() {
		for i := len(stack) - 1; i >= 0; i-- {
			if stack[i].root != nil {
				stack[i].root.Close()
			}
		}
	}

	rootFS, err := os.OpenRoot("/")
	if err != nil {
		return nil, "", err
	}
	rootFile, err := rootFS.Open(".")
	if err != nil {
		rootFS.Close()
		return nil, "", err
	}
	rootInfo, err := rootFile.Stat()
	rootFile.Close()
	if err != nil || !rootInfo.IsDir() {
		rootFS.Close()
		return nil, "", fmt.Errorf("filesystem root unavailable")
	}
	stack = append(stack, anchoredFrame{root: rootFS, info: rootInfo, seg: ""})

	var rawSegs []string
	if strings.HasPrefix(rawTarget, "/") {
		rawSegs = strings.Split(rawTarget[1:], "/")
	} else {
		if !filepath.IsAbs(basePath) || filepath.Clean(basePath) != basePath {
			closeAll()
			return nil, "", fmt.Errorf("base directory path must be clean and absolute: %s", basePath)
		}
		baseRel := strings.TrimPrefix(basePath, "/")
		if baseRel != "" {
			for _, seg := range strings.Split(baseRel, "/") {
				if seg == "" || seg == "." || seg == ".." {
					closeAll()
					return nil, "", fmt.Errorf("invalid base directory component: %s", seg)
				}
				nextRoot, nextInfo, err := stepAnchoredChild(stack[len(stack)-1].root, seg)
				if err != nil {
					closeAll()
					return nil, "", fmt.Errorf("cannot safely traverse base %s in %s: %w", seg, basePath, err)
				}
				m, err := fileMetadata(nextInfo)
				if err != nil || !m.Mode.IsDir() || !safeDirComponentOwner(m, uid) {
					nextRoot.Close()
					closeAll()
					return nil, "", fmt.Errorf("unsafe ownership on base directory component %s", seg)
				}
				stack = append(stack, anchoredFrame{root: nextRoot, info: nextInfo, seg: seg})
			}
		}
		rawSegs = strings.Split(rawTarget, "/")
	}

	if len(rawSegs) > 512 {
		closeAll()
		return nil, "", fmt.Errorf("directory target has too many path segments")
	}
	for _, seg := range rawSegs {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			if len(stack) > 1 {
				top := stack[len(stack)-1]
				top.root.Close()
				stack = stack[:len(stack)-1]
			}
			continue
		}
		nextRoot, nextInfo, err := stepAnchoredChild(stack[len(stack)-1].root, seg)
		if err != nil {
			closeAll()
			return nil, "", fmt.Errorf("cannot safely traverse %s: %w", seg, err)
		}
		m, err := fileMetadata(nextInfo)
		if err != nil || !m.Mode.IsDir() || !safeDirComponentOwner(m, uid) {
			nextRoot.Close()
			closeAll()
			return nil, "", fmt.Errorf("unsafe ownership on directory component %s", seg)
		}
		stack = append(stack, anchoredFrame{root: nextRoot, info: nextInfo, seg: seg})
	}

	top := stack[len(stack)-1]
	f, err := top.root.Open(".")
	if err != nil {
		closeAll()
		return nil, "", err
	}
	info, err := f.Stat()
	if err != nil || !info.IsDir() || !os.SameFile(info, top.info) {
		f.Close()
		closeAll()
		return nil, "", fmt.Errorf("anchored directory identity changed")
	}

	ancestors := make([]os.FileInfo, len(stack))
	segs := make([]string, 0, len(stack)-1)
	for i, frame := range stack {
		ancestors[i] = frame.info
		if i > 0 {
			segs = append(segs, frame.seg)
		}
	}
	for i := 0; i < len(stack)-1; i++ {
		stack[i].root.Close()
	}
	canonicalPath := "/"
	if len(segs) > 0 {
		canonicalPath = "/" + strings.Join(segs, "/")
	}
	return &dirAnchor{root: top.root, file: f, info: info, ancestors: ancestors}, canonicalPath, nil
}

func verifyGitCommonDirAnchor(a *dirAnchor, uid uint32) bool {
	if a == nil || a.root == nil || a.info == nil {
		return false
	}
	m, err := fileMetadata(a.info)
	if err != nil || !m.Mode.IsDir() || m.UID != uid {
		return false
	}
	headData, err := readSmallRootFile(a.root, "HEAD", uid, 4096)
	if err != nil {
		return false
	}
	if _, err := parseGitHead(headData); err != nil {
		return false
	}
	objInfo, err := a.root.Lstat("objects")
	if err != nil {
		return false
	}
	om, err := fileMetadata(objInfo)
	return err == nil && om.Mode&os.ModeSymlink == 0 && om.Mode.IsDir() && om.UID == uid
}

func verifyGitDirRoot(gitRoot *os.Root, gitDirPath, repo string, uid uint32, allowCommonDir bool) error {
	headData, err := readSmallRootFile(gitRoot, "HEAD", uid, 4096)
	if err != nil {
		return fmt.Errorf("Refusing invalid Git HEAD in %s: %w", repo, err)
	}
	refSegs, err := parseGitHead(headData)
	if err != nil {
		return fmt.Errorf("Refusing invalid Git HEAD in %s: %w", repo, err)
	}
	if err := verifyGitOptionalRegular(gitRoot, "packed-refs", uid); err != nil {
		return fmt.Errorf("Refusing unsafe Git packed-refs in %s: %w", repo, err)
	}
	if err := verifyGitOptionalRegular(gitRoot, "config", uid); err != nil {
		return fmt.Errorf("Refusing unsafe Git config in %s: %w", repo, err)
	}
	if err := verifyGitRefPath(gitRoot, refSegs, uid); err != nil {
		return fmt.Errorf("Refusing unsafe Git HEAD ref in %s: %w", repo, err)
	}

	var commonAnchor *dirAnchor
	if _, cerr := gitRoot.Lstat("commondir"); cerr == nil {
		if !allowCommonDir {
			return fmt.Errorf("Refusing chained Git commondir in %s", repo)
		}
		commonData, err := readSmallRootFile(gitRoot, "commondir", uid, 4096)
		if err != nil {
			return fmt.Errorf("Refusing invalid Git commondir in %s: %w", repo, err)
		}
		line := strings.TrimSuffix(string(commonData), "\n")
		line = strings.TrimSuffix(line, "\r")
		if line == "" || strings.ContainsAny(line, "\r\n\x00") || strings.TrimSpace(line) != line {
			return fmt.Errorf("Refusing malformed Git commondir in %s", repo)
		}
		commonTarget := line
		ca, _, err := openAnchoredRawPath(gitDirPath, commonTarget, uid)
		if err != nil {
			return fmt.Errorf("Refusing unsafe Git commondir target in %s: %w", repo, err)
		}
		commonAnchor = ca
		defer commonAnchor.Close()
		cm, err := fileMetadata(commonAnchor.info)
		if err != nil || !cm.Mode.IsDir() || cm.UID != uid {
			return fmt.Errorf("Refusing foreign-owned Git commondir in %s", repo)
		}
		objInfo, err := commonAnchor.root.Lstat("objects")
		if err != nil {
			return fmt.Errorf("Refusing incomplete Git commondir in %s: missing objects", repo)
		}
		om, err := fileMetadata(objInfo)
		if err != nil || om.Mode&os.ModeSymlink != 0 || !om.Mode.IsDir() || om.UID != uid {
			return fmt.Errorf("Refusing invalid Git commondir objects directory in %s", repo)
		}
		if err := verifyGitOptionalRegular(commonAnchor.root, "packed-refs", uid); err != nil {
			return fmt.Errorf("Refusing unsafe Git commondir packed-refs in %s: %w", repo, err)
		}
		if err := verifyGitOptionalRegular(commonAnchor.root, "config", uid); err != nil {
			return fmt.Errorf("Refusing unsafe Git commondir config in %s: %w", repo, err)
		}
		if err := verifyGitRefPath(commonAnchor.root, refSegs, uid); err != nil {
			return fmt.Errorf("Refusing unsafe Git commondir ref in %s: %w", repo, err)
		}
		if localObjInfo, lerr := gitRoot.Lstat("objects"); lerr == nil {
			lom, err := fileMetadata(localObjInfo)
			if err != nil || lom.Mode&os.ModeSymlink != 0 || !lom.Mode.IsDir() || lom.UID != uid {
				return fmt.Errorf("Refusing invalid Git objects directory in %s", repo)
			}
		} else if !os.IsNotExist(lerr) {
			return lerr
		}
		return nil
	} else if !os.IsNotExist(cerr) {
		return cerr
	}

	objInfo, err := gitRoot.Lstat("objects")
	if err != nil {
		return fmt.Errorf("Refusing incomplete Git repository in %s: missing objects", repo)
	}
	om, err := fileMetadata(objInfo)
	if err != nil || om.Mode&os.ModeSymlink != 0 || !om.Mode.IsDir() || om.UID != uid {
		return fmt.Errorf("Refusing invalid Git objects directory in %s", repo)
	}
	return nil
}

func verifyGitMarkerRoot(root *os.Root, repo string, uid uint32) error {
	info, err := root.Lstat(".git")
	if err != nil {
		return err
	}
	gm, err := fileMetadata(info)
	if err != nil {
		return err
	}
	if gm.Mode&os.ModeSymlink != 0 {
		return fmt.Errorf("Refusing symlink Git metadata in %s", repo)
	}
	if gm.UID != uid {
		return fmt.Errorf("Refusing foreign-owned Git metadata in %s", repo)
	}
	if gm.Mode.IsDir() {
		gitRoot, _, err := stepAnchoredChild(root, ".git")
		if err != nil {
			return fmt.Errorf("Refusing unsafe Git metadata directory in %s: %w", repo, err)
		}
		defer gitRoot.Close()
		return verifyGitDirRoot(gitRoot, filepath.Join(repo, ".git"), repo, uid, true)
	}
	if gm.Mode.IsRegular() {
		data, err := readSmallRootFile(root, ".git", uid, 4096)
		if err != nil {
			return fmt.Errorf("Refusing unsafe Git pointer file in %s: %w", repo, err)
		}
		line := strings.TrimSuffix(string(data), "\n")
		line = strings.TrimSuffix(line, "\r")
		if strings.ContainsAny(line, "\r\n\x00") || !strings.HasPrefix(line, "gitdir: ") {
			return fmt.Errorf("Refusing malformed Git pointer file in %s", repo)
		}
		// Git's read_gitfile_gently requires the exact "gitdir: " prefix and
		// treats any further leading or trailing whitespace as part of the
		// pathname. Never trim whitespace from the target; refuse leading or
		// trailing whitespace so AID and Git always open the exact same path.
		rawTarget := line[len("gitdir: "):]
		if rawTarget == "" || strings.TrimSpace(rawTarget) != rawTarget {
			return fmt.Errorf("Refusing empty or whitespace-padded Git pointer target in %s", repo)
		}
		target := rawTarget
		targetAnchor, targetPath, err := openAnchoredRawPath(repo, target, uid)
		if err != nil {
			return fmt.Errorf("Refusing unsafe or dangling Git pointer target in %s: %w", repo, err)
		}
		defer targetAnchor.Close()
		tm, err := fileMetadata(targetAnchor.info)
		if err != nil || !tm.Mode.IsDir() || tm.UID != uid {
			return fmt.Errorf("Refusing foreign-owned Git pointer target in %s", repo)
		}
		return verifyGitDirRoot(targetAnchor.root, targetPath, repo, uid, true)
	}
	return fmt.Errorf("Refusing non-regular, non-directory Git metadata in %s", repo)
}

func verifyGitMarkerAnchor(a *dirAnchor, repo string, uid uint32) error {
	return verifyGitMarkerRoot(a.root, repo, uid)
}

// hasNestedGitMarker walks rel strictly beneath projectPath using anchored
// no-follow directory steps and reports whether any intermediate or target
// directory contains a .git marker. Symlinks, permission errors, and traversal
// anomalies fail closed (returning true) so a parent-scoped scan never follows
// symlinks outside projectPath or marks an ambiguous bundle absent.
func (a *dirAnchor) hasNestedGitMarker(projectPath, rel string) bool {
	if projectPath == "" || rel == "" || rel == "." {
		return false
	}
	var baseRoot *os.Root
	if a != nil && a.root != nil {
		baseRoot = a.root
	} else {
		opened, err := openAnchoredDir(projectPath)
		if err != nil {
			return true
		}
		defer opened.Close()
		baseRoot = opened.root
	}
	curRoot := baseRoot
	ownedCur := false
	defer func() {
		if ownedCur && curRoot != nil {
			curRoot.Close()
		}
	}()
	segs := strings.Split(rel, string(filepath.Separator))
	for _, seg := range segs {
		if seg == "" || seg == "." || seg == ".." {
			return true
		}
		info, err := curRoot.Lstat(seg)
		if err != nil {
			if os.IsNotExist(err) {
				return false
			}
			return true
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return true
		}
		if !info.IsDir() {
			return false
		}
		nextRoot, _, err := stepAnchoredChild(curRoot, seg)
		if err != nil {
			if os.IsNotExist(err) {
				return false
			}
			return true
		}
		if ownedCur {
			curRoot.Close()
		}
		curRoot = nextRoot
		ownedCur = true
		if _, gerr := curRoot.Lstat(".git"); gerr == nil || os.IsPermission(gerr) {
			return true
		} else if !os.IsNotExist(gerr) {
			return true
		}
	}
	return false
}

func verifyGitMarkerPath(repo string, uid uint32) error {
	anchor, err := openAnchoredDir(repo)
	if err != nil {
		return err
	}
	defer anchor.Close()
	return verifyGitMarkerRoot(anchor.root, repo, uid)
}

func verifyGitToplevelPath(repo, topPath string, uid uint32) error {
	repoAnchor, err := openAnchoredDir(repo)
	if err != nil {
		return fmt.Errorf("Git repository root unavailable %s: %w", repo, err)
	}
	defer repoAnchor.Close()
	topAnchor, err := openAnchoredDir(topPath)
	if err != nil {
		return fmt.Errorf("Git toplevel %s does not match verified repository %s", topPath, repo)
	}
	defer topAnchor.Close()
	topMeta, err := fileMetadata(topAnchor.info)
	if err != nil || !topMeta.Mode.IsDir() || topMeta.UID != uid || !os.SameFile(repoAnchor.info, topAnchor.info) {
		return fmt.Errorf("Git toplevel %s differs from verified repository %s", topPath, repo)
	}
	return nil
}

type osAnchoredWalker struct {
	path     string
	paused   bool
	anchor   *dirAnchor
	ownClose bool
	dirs     map[string]*os.Root
}

func openAnchoredWalker(p string) (anchoredWalker, error) {
	anchor, err := openAnchoredDir(p)
	if err != nil {
		return nil, err
	}
	return &osAnchoredWalker{path: p, anchor: anchor, ownClose: true, dirs: map[string]*os.Root{}}, nil
}

// Pause closes all descriptors until Resume.
func (w *osAnchoredWalker) Pause() {
	w.Close()
	w.paused = w.ownClose
}

// Resume opens the directory again and refuses any other than the original. It
// refills the anchor in place, because filesystems bound to it stay in use.
func (w *osAnchoredWalker) Resume() error {
	if !w.paused {
		return nil
	}
	anchor, err := openAnchoredDir(w.path)
	if err != nil {
		return err
	}
	if !os.SameFile(anchor.info, w.anchor.info) {
		anchor.Close()
		return fmt.Errorf("Repository identity changed during scan: %s", w.path)
	}
	*w.anchor, w.paused = *anchor, false
	return nil
}

func (w *osAnchoredWalker) evictDirs() {
	for k, r := range w.dirs {
		r.Close()
		delete(w.dirs, k)
	}
}

func (w *osAnchoredWalker) Close() error {
	w.evictDirs()
	if w.ownClose {
		w.anchor.Close()
	}
	return nil
}

// anchoredCandidateFS binds every filesystem operation of a scoped --project
// scan strictly to the already-verified open *dirAnchor without reopening the
// project path or any ancestor by name.
//
// It keeps the directories leading to the last visited folder open, because a
// walk asks about every file of one folder in turn and re-verifying each parent
// per file dominated scan time. Not safe for concurrent use.
type anchoredCandidateFS struct {
	base   string
	anchor *dirAnchor
	held   []heldDir
}

type heldDir struct {
	name string
	root *os.Root
}

// heldPath steps to a directory without following links, reusing the open part
// of the chain. The result belongs to the chain; callers must not close it.
func (a *anchoredCandidateFS) heldPath(segs []string) (*os.Root, error) {
	keep := 0
	for keep < len(a.held) && keep < len(segs) && a.held[keep].name == segs[keep] {
		keep++
	}
	a.release(keep)
	cur := a.anchor.root
	if keep > 0 {
		cur = a.held[keep-1].root
	}
	for _, seg := range segs[keep:] {
		next, _, err := stepAnchoredChild(cur, seg)
		if err != nil {
			return nil, err
		}
		a.held = append(a.held, heldDir{seg, next})
		cur = next
	}
	return cur, nil
}

func (a *anchoredCandidateFS) release(keep int) {
	for _, d := range a.held[keep:] {
		d.root.Close()
	}
	a.held = a.held[:keep]
}

// Close releases the held directories but not the anchor, which the caller owns.
func (a *anchoredCandidateFS) Close() error {
	a.release(0)
	return nil
}

func newAnchoredCandidateFS(base string, anchor *dirAnchor) candidateFS {
	return &anchoredCandidateFS{base: base, anchor: anchor}
}

func (a *anchoredCandidateFS) relativeSegments(p string) ([]string, bool) {
	p = filepath.Clean(p)
	if p == a.base {
		return nil, true
	}
	prefix := a.base
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	if !strings.HasPrefix(p, prefix) {
		return nil, false
	}
	rest := strings.TrimPrefix(p, prefix)
	if rest == "" {
		return nil, true
	}
	segs := strings.Split(rest, "/")
	for _, s := range segs {
		if s == "" || s == "." || s == ".." {
			return nil, false
		}
	}
	return segs, true
}

func (a *anchoredCandidateFS) stepDir(segs []string) (*os.Root, os.FileInfo, error) {
	if len(segs) == 0 {
		return nil, a.anchor.info, nil
	}
	cur := a.anchor.root
	own := false
	var lastInfo os.FileInfo
	for _, seg := range segs {
		next, info, err := stepAnchoredChild(cur, seg)
		if own {
			cur.Close()
		}
		if err != nil {
			return nil, nil, err
		}
		cur = next
		own = true
		lastInfo = info
	}
	return cur, lastInfo, nil
}

func (a *anchoredCandidateFS) Lstat(ctx context.Context, p string) (metadata, error) {
	if err := ctx.Err(); err != nil {
		return metadata{}, err
	}
	segs, ok := a.relativeSegments(p)
	if !ok {
		return metadata{}, &os.PathError{Op: "lstat", Path: p, Err: os.ErrPermission}
	}
	if len(segs) == 0 {
		return fileMetadata(a.anchor.info)
	}
	parent, err := a.heldPath(segs[:len(segs)-1])
	if err != nil {
		return metadata{}, err
	}
	info, err := parent.Lstat(segs[len(segs)-1])
	if err != nil {
		return metadata{}, err
	}
	return fileMetadata(info)
}

func (a *anchoredCandidateFS) OpenDir(ctx context.Context, p string) (directory, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	segs, ok := a.relativeSegments(p)
	if !ok {
		return nil, &os.PathError{Op: "open directory", Path: p, Err: os.ErrPermission}
	}
	r, err := a.heldPath(segs)
	if err != nil {
		return nil, err
	}
	f, err := r.Open(".")
	if err != nil {
		return nil, err
	}
	return osDirectory{f}, nil
}

func (a *anchoredCandidateFS) OpenAnchor(ctx context.Context, p string) (anchoredWalker, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	segs, ok := a.relativeSegments(p)
	if !ok {
		return nil, &os.PathError{Op: "open anchor", Path: p, Err: os.ErrPermission}
	}
	if len(segs) == 0 {
		return &osAnchoredWalker{anchor: a.anchor, ownClose: false, dirs: map[string]*os.Root{}}, nil
	}
	r, info, err := a.stepDir(segs)
	if err != nil {
		return nil, err
	}
	f, err := r.Open(".")
	if err != nil {
		r.Close()
		return nil, err
	}
	sub := &dirAnchor{root: r, file: f, info: info}
	return &osAnchoredWalker{path: filepath.Clean(p), anchor: sub, ownClose: true, dirs: map[string]*os.Root{}}, nil
}

func openGitDirPath(repo string, uid uint32) (*os.File, error) {
	anchor, err := openAnchoredDir(repo)
	if err != nil {
		return nil, err
	}
	defer anchor.Close()
	if err := verifyGitMarkerRoot(anchor.root, repo, uid); err != nil {
		return nil, err
	}
	return anchor.root.Open(".")
}

func (a *anchoredCandidateFS) OpenGitDir(ctx context.Context, repo string, uid uint32) (*os.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	segs, ok := a.relativeSegments(repo)
	if !ok {
		return nil, fmt.Errorf("Refusing Git directory open outside anchored project: %s", repo)
	}
	if len(segs) == 0 {
		if err := verifyGitMarkerRoot(a.anchor.root, repo, uid); err != nil {
			return nil, err
		}
		return a.anchor.root.Open(".")
	}
	r, _, err := a.stepDir(segs)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	if err := verifyGitMarkerRoot(r, repo, uid); err != nil {
		return nil, err
	}
	return r.Open(".")
}

func (a *anchoredCandidateFS) VerifyGitMarker(ctx context.Context, repo string, uid uint32) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	segs, ok := a.relativeSegments(repo)
	if !ok {
		return fmt.Errorf("Refusing Git marker check outside anchored project: %s", repo)
	}
	if len(segs) == 0 {
		return verifyGitMarkerRoot(a.anchor.root, repo, uid)
	}
	r, _, err := a.stepDir(segs)
	if err != nil {
		return err
	}
	defer r.Close()
	return verifyGitMarkerRoot(r, repo, uid)
}

func (a *anchoredCandidateFS) VerifyGitToplevel(ctx context.Context, repo, topPath string, uid uint32) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	segs, ok := a.relativeSegments(repo)
	if !ok {
		return fmt.Errorf("Refusing Git toplevel check outside anchored project: %s", repo)
	}
	expectedInfo := a.anchor.info
	if len(segs) > 0 {
		r, info, err := a.stepDir(segs)
		if err != nil {
			return err
		}
		defer r.Close()
		expectedInfo = info
	}
	topAnchor, err := openAnchoredDir(topPath)
	if err != nil {
		return fmt.Errorf("Git toplevel %s does not match anchored repository %s", topPath, repo)
	}
	defer topAnchor.Close()
	topMeta, err := fileMetadata(topAnchor.info)
	if err != nil || !topMeta.Mode.IsDir() || topMeta.UID != uid || !os.SameFile(expectedInfo, topAnchor.info) {
		return fmt.Errorf("Git toplevel %s differs from anchored repository %s", topPath, repo)
	}
	return nil
}

func (w *osAnchoredWalker) EvictDirs() {
	if w != nil {
		w.evictDirs()
	}
}

func (w *osAnchoredWalker) AnchoredFS(base string) candidateFS {
	if w == nil || w.anchor == nil {
		return nil
	}
	return newAnchoredCandidateFS(base, w.anchor)
}

func (w *osAnchoredWalker) DirFile() *os.File {
	if w == nil || w.anchor == nil {
		return nil
	}
	return w.anchor.file
}

func (w *osAnchoredWalker) AnchorInfo() os.FileInfo {
	if w == nil || w.anchor == nil {
		return nil
	}
	return w.anchor.info
}

func (w *osAnchoredWalker) VerifyGitMarker(ctx context.Context, repo string, uid uint32) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if w == nil || w.anchor == nil || w.anchor.root == nil {
		return fmt.Errorf("missing repository anchor for %s", repo)
	}
	return verifyGitMarkerRoot(w.anchor.root, repo, uid)
}

func (w *osAnchoredWalker) VerifyGitToplevel(ctx context.Context, repo, topPath string, uid uint32) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if w == nil || w.anchor == nil || w.anchor.info == nil {
		return fmt.Errorf("missing repository anchor for %s", repo)
	}
	topAnchor, err := openAnchoredDir(topPath)
	if err != nil {
		return fmt.Errorf("Git toplevel %s does not match anchored repository %s", topPath, repo)
	}
	defer topAnchor.Close()
	topMeta, err := fileMetadata(topAnchor.info)
	if err != nil || !topMeta.Mode.IsDir() || topMeta.UID != uid || !os.SameFile(w.anchor.info, topAnchor.info) {
		return fmt.Errorf("Git toplevel %s differs from anchored repository %s", topPath, repo)
	}
	return nil
}

func (w *osAnchoredWalker) HasGitAncestor(ctx context.Context, segments []string, uid uint32) (bool, error) {
	if len(segments) <= 1 {
		return false, nil
	}
	curRoot := w.anchor.root
	for i, seg := range segments[:len(segments)-1] {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		key := strings.Join(segments[:i+1], "/")
		cached, ok := w.dirs[key]
		if !ok {
			child, info, err := stepAnchoredChild(curRoot, seg)
			if err != nil {
				if errors.Is(err, errExcludedComponent) || os.IsNotExist(err) {
					return false, nil
				}
				return false, err
			}
			m, err := fileMetadata(info)
			if err != nil {
				child.Close()
				return false, err
			}
			if m.UID != uid {
				child.Close()
				return false, nil
			}
			if len(w.dirs) >= 64 {
				w.evictDirs()
			}
			w.dirs[key] = child
			cached = child
		}
		curRoot = cached
		if _, err := curRoot.Lstat(".git"); err == nil {
			return true, nil
		} else if !os.IsNotExist(err) {
			return false, err
		}
	}
	return false, nil
}

func (w *osAnchoredWalker) LstatAt(ctx context.Context, segments []string, uid uint32) (metadata, bool, error) {
	if err := ctx.Err(); err != nil {
		return metadata{}, false, err
	}
	if len(segments) == 0 {
		m, err := fileMetadata(w.anchor.info)
		if err != nil {
			return metadata{}, false, err
		}
		return m, true, nil
	}
	curRoot := w.anchor.root
	for i, seg := range segments[:len(segments)-1] {
		if err := ctx.Err(); err != nil {
			return metadata{}, false, err
		}
		key := strings.Join(segments[:i+1], "/")
		if cached, ok := w.dirs[key]; ok {
			curRoot = cached
			continue
		}
		child, info, err := stepAnchoredChild(curRoot, seg)
		if err != nil {
			if errors.Is(err, errExcludedComponent) {
				return metadata{}, false, nil
			}
			if os.IsNotExist(err) {
				return metadata{}, false, nil
			}
			return metadata{}, false, err
		}
		m, err := fileMetadata(info)
		if err != nil {
			child.Close()
			return metadata{}, false, err
		}
		if m.UID != uid {
			child.Close()
			return metadata{}, false, nil
		}
		if len(w.dirs) >= 64 {
			w.evictDirs()
		}
		w.dirs[key] = child
		curRoot = child
	}
	fileName := segments[len(segments)-1]
	info, err := curRoot.Lstat(fileName)
	if err != nil {
		if os.IsNotExist(err) {
			return metadata{}, false, nil
		}
		return metadata{}, false, err
	}
	m, err := fileMetadata(info)
	if err != nil {
		return metadata{}, false, err
	}
	if m.Mode&os.ModeSymlink != 0 {
		return metadata{}, false, nil
	}
	return m, true, nil
}

func platformAvailable() error { return nil }
func fileMetadata(i os.FileInfo) (metadata, error) {
	s, ok := i.Sys().(*syscall.Stat_t)
	if !ok {
		return metadata{}, fmt.Errorf("unavailable file identity")
	}
	if !i.ModTime().Equal(time.Unix(0, i.ModTime().UnixNano())) {
		return metadata{}, fmt.Errorf("file mtime_ns outside native int64 range")
	}
	return metadata{
		Mode:    i.Mode(),
		UID:     s.Uid,
		Nlink:   uint64(s.Nlink),
		Dev:     uint64(s.Dev),
		Ino:     s.Ino,
		Size:    i.Size(),
		NS:      i.ModTime().UnixNano(),
		CtimeNS: statCtimeNS(s),
	}, nil
}
func openDirectory(p string) (*os.File, error) {
	fd, e := syscall.Open(p, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if e != nil {
		return nil, &os.PathError{Op: "open directory", Path: p, Err: e}
	}
	return os.NewFile(uintptr(fd), p), nil
}
func lockState(p string) (func(), error) {
	fd, e := syscall.Open(p, syscall.O_RDWR|syscall.O_CREAT|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0600)
	if e != nil {
		return nil, fmt.Errorf("Cannot safely open state lock: %w", e)
	}
	var st syscall.Stat_t
	if e = syscall.Fstat(fd, &st); e != nil || st.Mode&syscall.S_IFMT != syscall.S_IFREG || st.Uid != uint32(os.Getuid()) {
		syscall.Close(fd)
		return nil, fmt.Errorf("Cannot safely open state lock: expected owned regular file")
	}
	if e = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
		syscall.Close(fd)
		return nil, fmt.Errorf("Another agent-artifacts writer holds the state lock: %w", errors.Join(ErrStateLocked, e))
	}
	return func() { syscall.Close(fd) }, nil
}
func openPrivate(p string) (*os.File, error) {
	fd, e := syscall.Open(p, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if e != nil {
		return nil, e
	}
	f := os.NewFile(uintptr(fd), p)
	i, e := f.Stat()
	if e == nil {
		st, ok := i.Sys().(*syscall.Stat_t)
		if ok && i.Mode().IsRegular() && st.Uid == uint32(os.Getuid()) && i.Mode().Perm()&0022 == 0 {
			return f, nil
		}
	}
	f.Close()
	return nil, fmt.Errorf("expected owned regular state/config file without group or other write permission: %s", p)
}

func configureGitProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = time.Second
}

func pythonOSError(e error) string {
	var pe *os.PathError
	var errno syscall.Errno
	if errors.As(e, &pe) && errors.As(e, &errno) {
		message := errno.Error()
		if len(message) > 0 {
			message = strings.ToUpper(message[:1]) + message[1:]
		}
		return fmt.Sprintf("[Errno %d] %s: %s", int(errno), message, pythonRepr(fsDecode(pe.Path)))
	}
	return fsDecode(e.Error())
}
