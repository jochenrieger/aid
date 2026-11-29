// Package state stores private authentication, installation identity and,
// on darwin, the bounded retained-history ledger (ledger.go). Snapshots never
// persist; only the sanitised history entries plan 012 defines do.
package state

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/jochenrieger/aid/internal/model"
)

type Installation struct {
	HostID string   `json:"hostId"`
	Key    [32]byte `json:"key"`
}
type State struct {
	Identity  *model.Identity
	HostID    string
	Token     string
	TokenFile string
	lock      *os.File
}

func DefaultDirectory() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "ai-dashboard"), nil
}

// canonicalParent resolves benign symlinks in existing ancestor directories
// while leaving the target leaf unfollowed so callers can reject leaf symlinks.
func canonicalParent(abs string) (string, error) {
	parent := filepath.Dir(abs)
	base := filepath.Base(abs)
	var tail []string
	cur := parent
	for {
		info, err := os.Lstat(cur)
		if err == nil {
			resolved, err := filepath.EvalSymlinks(cur)
			if err != nil {
				return "", errors.New("state-directory-unsafe")
			}
			resolvedInfo, err := os.Lstat(resolved)
			if err != nil || !resolvedInfo.IsDir() || resolvedInfo.Mode()&os.ModeSymlink != 0 {
				return "", errors.New("state-directory-unsafe")
			}
			if info.Mode()&os.ModeSymlink == 0 && !info.IsDir() {
				return "", errors.New("state-directory-unsafe")
			}
			out := resolved
			for i := len(tail) - 1; i >= 0; i-- {
				out = filepath.Join(out, tail[i])
			}
			return filepath.Join(out, base), nil
		}
		if !os.IsNotExist(err) {
			return "", errors.New("state-directory-unsafe")
		}
		next := filepath.Dir(cur)
		if next == cur {
			return "", errors.New("state-directory-unsafe")
		}
		tail = append(tail, filepath.Base(cur))
		cur = next
	}
}

func secureDirectory(directory string) (string, error) {
	abs, err := filepath.Abs(directory)
	if err != nil {
		return "", errors.New("state-directory-invalid")
	}
	if info, err := os.Lstat(abs); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", errors.New("state-directory-unsafe")
		}
	} else if !os.IsNotExist(err) {
		return "", errors.New("state-directory-unsafe")
	}
	canonical, err := canonicalParent(abs)
	if err != nil {
		return "", err
	}
	if info, err := os.Lstat(canonical); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", errors.New("state-directory-unsafe")
		}
	} else if !os.IsNotExist(err) {
		return "", errors.New("state-directory-unsafe")
	}
	if err = os.MkdirAll(canonical, 0700); err != nil {
		return "", errors.New("state-directory-create-failed")
	}
	return existingDirectory(canonical)
}

func Open(directory, tokenFile string) (*State, error) {
	directory, err := secureDirectory(directory)
	if err != nil {
		return nil, err
	}
	lock, err := openPrivate(filepath.Join(directory, "instance.lock"), os.O_CREATE|os.O_RDWR)
	if err != nil {
		return nil, err
	}
	if err = lockFile(lock); err != nil {
		lock.Close()
		return nil, errors.New("state-directory-in-use")
	}
	s := &State{lock: lock}
	ok := false
	defer func() {
		if !ok {
			s.Close()
		}
	}()
	identityFile := filepath.Join(directory, "installation.json")
	var installation Installation
	if _, err = os.Lstat(identityFile); os.IsNotExist(err) {
		var host [32]byte
		if _, err = rand.Read(host[:]); err != nil {
			return nil, errors.New("randomness-unavailable")
		}
		installation.HostID = base64.RawURLEncoding.EncodeToString(host[:])
		if _, err = rand.Read(installation.Key[:]); err != nil {
			return nil, errors.New("randomness-unavailable")
		}
		data, _ := json.Marshal(installation)
		if err = writeNew(identityFile, data); err != nil {
			return nil, err
		}
	}
	data, err := readPrivate(identityFile)
	if err != nil {
		return nil, err
	}
	if json.Unmarshal(data, &installation) != nil || len(installation.HostID) != 43 || installation.Key == [32]byte{} {
		return nil, errors.New("installation-state-invalid")
	}
	s.HostID = installation.HostID
	s.Identity = model.NewIdentity(installation.HostID, installation.Key)
	if tokenFile == "" {
		tokenFile = filepath.Join(directory, "auth.token")
		if _, err = os.Lstat(tokenFile); os.IsNotExist(err) {
			var token [32]byte
			if _, err = rand.Read(token[:]); err != nil {
				return nil, errors.New("randomness-unavailable")
			}
			if err = writeNew(tokenFile, []byte(base64.RawURLEncoding.EncodeToString(token[:])+"\n")); err != nil {
				return nil, err
			}
		}
	}
	tokenFile, err = filepath.Abs(tokenFile)
	if err != nil {
		return nil, errors.New("token-path-invalid")
	}
	// An explicitly selected token must already exist. Benign symlinks in
	// ancestor directories are resolved; the token file itself is never
	// followed (openPrivate uses Lstat + O_NOFOLLOW).
	tokenFile, err = resolveParentDir(tokenFile)
	if err != nil {
		return nil, err
	}
	data, err = readPrivate(tokenFile)
	if err != nil {
		return nil, err
	}
	token := strings.TrimSuffix(string(data), "\n")
	decoded, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(decoded) != 32 {
		return nil, errors.New("token-file-invalid")
	}
	s.Token = token
	s.TokenFile = tokenFile
	ok = true
	return s, nil
}

func resolveParentDir(filename string) (string, error) {
	resolvedDir, err := filepath.EvalSymlinks(filepath.Dir(filename))
	if err != nil {
		return "", errors.New("token-parent-unsafe")
	}
	info, err := os.Lstat(resolvedDir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("token-parent-unsafe")
	}
	return filepath.Join(resolvedDir, filepath.Base(filename)), nil
}

// The outcomes of openPrivate and writeNew that the ledger tells apart.
var (
	errPrivateFileUnsafe      = errors.New("private-file-unsafe")
	errPrivateFileWriteFailed = errors.New("private-file-write-failed")
)

func openPrivate(filename string, flags int) (*os.File, error) {
	info, err := os.Lstat(filename)
	if err == nil && (!info.Mode().IsRegular() || !privateMode(info, 0600) || !owned(info)) {
		return nil, errPrivateFileUnsafe
	}
	if err != nil && !os.IsNotExist(err) {
		return nil, errors.New("private-file-unreadable")
	}
	f, err := openNoFollow(filename, flags, 0600)
	if err != nil {
		return nil, errors.New("private-file-open-failed")
	}
	info, err = f.Stat()
	if err != nil || !info.Mode().IsRegular() || !privateMode(info, 0600) || !owned(info) || !NoACLGrants(f) {
		f.Close()
		return nil, errPrivateFileUnsafe
	}
	return f, nil
}
func writeNew(filename string, data []byte) error {
	f, err := openPrivate(filename, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		return err
	}
	return finishNewFile(f, data)
}

type newFile interface {
	io.WriteCloser
	Name() string
	Stat() (os.FileInfo, error)
	Sync() error
}

func finishNewFile(f newFile, data []byte) error {
	info, statErr := f.Stat()
	n, err := f.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		// Remove only the file this call created.
		if i, e := os.Lstat(f.Name()); statErr == nil && e == nil && os.SameFile(info, i) {
			_ = os.Remove(f.Name())
		}
		return errPrivateFileWriteFailed
	}
	return nil
}
func readPrivate(filename string) ([]byte, error) {
	f, err := openPrivate(filename, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil || len(data) > 4096 {
		return nil, errors.New("private-file-invalid")
	}
	return data, nil
}
func (s *State) Close() error {
	if s.lock == nil {
		return nil
	}
	unlockFile(s.lock)
	err := s.lock.Close()
	s.lock = nil
	return err
}
