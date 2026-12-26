package production

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/jochenrieger/aid/internal/platform"
	"github.com/jochenrieger/aid/internal/state"
)

func resolveDirectory(directory string) (string, bool) {
	if !cleanAbsolute(directory) {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(directory)
	if err != nil || !cleanAbsolute(resolved) {
		return "", false
	}
	info, err := os.Lstat(resolved)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", false
	}
	return resolved, true
}

func noLinks(directory string) bool {
	_, ok := resolveDirectory(directory)
	return ok
}

func privateDirectory(directory string, uid int) bool {
	if !cleanAbsolute(directory) {
		return false
	}
	raw, err := os.Lstat(directory)
	if err != nil || !raw.IsDir() || raw.Mode()&os.ModeSymlink != 0 {
		return false
	}
	resolvedParent, ok := resolveDirectory(filepath.Dir(directory))
	if !ok {
		return false
	}
	leaf := filepath.Join(resolvedParent, filepath.Base(directory))
	info, ok := directoryWithoutACLGrants(leaf)
	if !ok || !os.SameFile(raw, info) || info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 || info.Mode().Perm() != 0700 {
		return false
	}
	got, ok := owner(info)
	return ok && got == uid
}

func clearPrivateDirectoryACL(directory string) error {
	f, err := os.OpenFile(directory, os.O_RDONLY|stageOpenFlags(), 0)
	if err != nil {
		return err
	}
	defer f.Close()
	return clearManagedACL(f)
}

func clearManagedACL(f *os.File) error {
	if runtime.GOOS != "darwin" {
		return nil
	}
	if err := nativeClearACL(f); err != nil {
		return err
	}
	if !nativeHasNoAllowACL(f) {
		return refusal("managed file or directory retains unsafe ACL entries")
	}
	return nil
}

func directoryWithoutACLGrants(directory string) (os.FileInfo, bool) {
	f, err := os.OpenFile(directory, os.O_RDONLY|stageOpenFlags(), 0)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	info, err := f.Stat()
	return info, err == nil && info.IsDir() && state.NoACLGrants(f)
}
func exists(p string) bool { _, e := os.Lstat(p); return !errors.Is(e, os.ErrNotExist) }
func readOptional(p string, limit int, uid int, modes ...os.FileMode) ([]byte, error) {
	data, _, err := readOptionalMode(p, limit, uid, modes...)
	return data, err
}

// Exact modes describe managed files. Checkout inputs can have read-only ACL grants.
func readOptionalMode(p string, limit int, uid int, modes ...os.FileMode) ([]byte, os.FileMode, error) {
	info, err := os.Lstat(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil || !info.Mode().IsRegular() || !noLinks(filepath.Dir(p)) {
		return nil, 0, refusal("%s is not a trusted regular file", p)
	}
	f, err := os.OpenFile(p, os.O_RDONLY|stageOpenFlags(), 0)
	if err != nil {
		return nil, 0, refusal("%s could not be opened", p)
	}
	defer f.Close()
	held, err := f.Stat()
	if err != nil || !os.SameFile(info, held) || !held.Mode().IsRegular() || held.Size() > int64(limit) {
		return nil, 0, refusal("%s changed or exceeded its read bound", p)
	}
	got, ok := owner(held)
	mode := held.Mode()
	if !ok || got != uid || mode&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky|0022) != 0 {
		return nil, 0, refusal("%s has unsafe ownership or mode", p)
	}
	if len(modes) > 0 {
		if !slices.Contains(modes, mode) || !state.NoACLGrants(f) {
			return nil, 0, refusal("%s has unsafe mode or ACL entries", p)
		}
	} else if !platform.FileHasNoWriteACL(f) {
		return nil, 0, refusal("%s has unsafe ACL entries", p)
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil || len(data) > limit {
		return nil, 0, refusal("%s exceeded its read bound", p)
	}
	return data, mode, nil
}

// The caller already validated the expected file's mode, size and owner.
func sameTrustedFile(expected, held os.FileInfo, uid int) bool {
	got, known := owner(held)
	return known && got == uid && os.SameFile(expected, held) && held.Mode() == expected.Mode() && held.Size() == expected.Size()
}

func syncDir(p string) error {
	f, e := os.Open(p)
	if e != nil {
		return e
	}
	defer f.Close()
	return f.Sync()
}
func (o *Operator) atomic(p string, data []byte, mode os.FileMode, before, after string) error {
	f, e := os.CreateTemp(filepath.Dir(p), ".aid-write-*")
	if e != nil {
		return refusal("temporary file creation failed")
	}
	temp := f.Name()
	defer os.Remove(temp)
	if e = f.Chmod(mode); e == nil {
		e = clearManagedACL(f)
	}
	if e == nil {
		_, e = f.Write(data)
	}
	if e == nil {
		e = f.Sync()
	}
	closeErr := f.Close()
	if e == nil {
		e = closeErr
	}
	if e != nil {
		return refusal("temporary file write or sync failed")
	}
	if before != "" {
		if e = o.fault(before); e != nil {
			return e
		}
	}
	if e = os.Rename(temp, p); e != nil {
		return refusal("atomic replacement failed: %s", p)
	}
	if after != "" {
		if e = o.fault(after); e != nil {
			return refusal("%v; replacement is in place, durability is uncertain", e)
		}
	}
	if syncDir(filepath.Dir(p)) != nil {
		return refusal("%s was replaced; directory durability is uncertain", p)
	}
	return nil
}
func (o *Operator) readDefinition(j Job, p string) (Spec, []byte, error) {
	data, mode, e := readOptionalMode(p, DefinitionLimit, o.Host.Account.UID, 0644, 0600)
	if e != nil {
		return Spec{}, nil, e
	}
	if data == nil {
		return Spec{}, nil, refusal("%s is missing", p)
	}
	spec, e := ParseDefinition(data, o.Host.Paths, j)
	want := spec.definitionMode()
	if p == o.Host.Paths.Previous(j) {
		want = 0600
	}
	if e == nil && mode != want {
		e = errDefinition
	}
	if e != nil {
		return Spec{}, nil, refusal("%s: %v", p, e)
	}
	return spec, data, nil
}
func (o *Operator) runtimeDirectory(create bool) error {
	return o.ensureRuntimeDirectory(create, true)
}

func (o *Operator) ensureRuntimeDirectory(createRoot, createSubdirs bool) error {
	h := o.Host
	p := h.Paths
	resolvedHome, ok := resolveDirectory(h.Account.Home)
	if !ok {
		return refusal("the account home has an unsafe directory path")
	}
	info, e := os.Lstat(resolvedHome)
	if e != nil {
		return refusal("the account home is unavailable")
	}
	uid, ok := owner(info)
	if !ok || uid != h.Account.UID {
		return refusal("the account home is not owned by this user")
	}
	// Parent directories may be created only under the verified user home.
	for _, d := range []string{filepath.Join(h.Account.Home, "Library"), filepath.Dir(p.Runtime)} {
		if !exists(d) && createRoot {
			if e = os.Mkdir(d, 0755); e != nil {
				return refusal("runtime parent could not be created")
			}
		}
		resolved, ok := resolveDirectory(d)
		if !ok {
			return refusal("runtime parent has an unsafe directory path")
		}
		if dInfo, err := os.Lstat(resolved); err != nil || dInfo.Mode().Perm()&0002 != 0 {
			return refusal("runtime parent has unsafe permissions")
		}
	}
	if !exists(p.Runtime) && createRoot {
		if e = os.Mkdir(p.Runtime, 0700); e != nil {
			return refusal("runtime directory could not be created")
		}
		if e = clearPrivateDirectoryACL(p.Runtime); e != nil {
			return refusal("runtime directory ACL cleanup failed")
		}
	}
	if exists(p.Agents) {
		resolvedAgents, ok := resolveDirectory(p.Agents)
		if !ok {
			return refusal("LaunchAgents directory path is unsafe")
		}
		info, ok := directoryWithoutACLGrants(resolvedAgents)
		if !ok {
			return refusal("LaunchAgents directory path is unsafe")
		}
		uid, known := owner(info)
		if !known || uid != h.Account.UID || info.Mode().Perm()&0022 != 0 {
			return refusal("LaunchAgents directory ownership, mode or ACLs are unsafe")
		}
	}
	if !privateDirectory(p.Runtime, h.Account.UID) {
		return refusal("runtime is missing or not a private directory of this user without links")
	}
	for _, d := range []string{p.Releases(), filepath.Join(p.Runtime, "definitions"), filepath.Join(p.Runtime, "logs")} {
		if !exists(d) {
			if !createSubdirs {
				continue
			}
			if e = os.Mkdir(d, 0700); e != nil {
				return refusal("runtime subdirectory could not be created")
			}
			if e = clearPrivateDirectoryACL(d); e != nil {
				return refusal("runtime subdirectory ACL cleanup failed")
			}
		}
		if !privateDirectory(d, h.Account.UID) {
			return refusal("%s is not a private directory of this user", d)
		}
	}
	return nil
}
func (o *Operator) takeLock() (func(), error) {
	h := o.Host
	p := filepath.Join(h.Paths.Runtime, "operation.lock")
	claim := p + ".claim"
	create := func() (bool, error) {
		f, e := os.CreateTemp(h.Paths.Runtime, ".operation-lock-*")
		if e != nil {
			return false, e
		}
		temp := f.Name()
		defer os.Remove(temp)
		if e = f.Chmod(0600); e == nil {
			_, e = fmt.Fprintf(f, "%d\n", h.PID)
		}
		if e == nil {
			e = f.Sync()
		}
		ce := f.Close()
		if e == nil {
			e = ce
		}
		if e != nil {
			return false, e
		}
		e = os.Link(temp, p)
		if errors.Is(e, os.ErrExist) {
			return false, nil
		}
		return e == nil, e
	}
	live := func() error {
		data, e := readOptional(p, 128, h.Account.UID, 0600)
		if e != nil {
			return e
		}
		pid, e := strconv.Atoi(strings.TrimSpace(string(data)))
		if e == nil && pid > 0 && h.ProcessExists(pid) {
			return refusal("another operation runs (process %d); nothing was changed", pid)
		}
		return nil
	}
	unlock := func() {
		data, e := readOptional(p, 128, h.Account.UID, 0600)
		if e == nil && strings.TrimSpace(string(data)) == strconv.Itoa(h.PID) {
			_ = os.Remove(p)
		}
	}
	created, e := create()
	if e != nil {
		return nil, refusal("the operation lock could not be taken")
	}
	if created {
		return unlock, nil
	}
	if e = live(); e != nil {
		return nil, e
	}
	f, e := os.OpenFile(claim, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return nil, refusal("%s exists or cannot be created; stale-lock takeover requires operator reconciliation", claim)
	}
	if _, e = fmt.Fprintf(f, "%d\n", h.PID); e != nil {
		f.Close()
		os.Remove(claim)
		return nil, refusal("lock claim write failed")
	}
	if e = f.Close(); e != nil {
		os.Remove(claim)
		return nil, refusal("lock claim close failed")
	}
	defer os.Remove(claim)
	if e = live(); e != nil {
		return nil, e
	}
	if e = os.Remove(p); e != nil && !errors.Is(e, os.ErrNotExist) {
		return nil, refusal("stale lock could not be removed")
	}
	created, e = create()
	if e != nil || !created {
		return nil, refusal("another operation took the lock meanwhile")
	}
	if e = o.removeStage(); e != nil {
		unlock()
		return nil, e
	}
	o.log("Taking over the lock of an ended operation and removing its stage/")
	return unlock, nil
}
func (o *Operator) removeStage() error {
	p := o.Host.Paths.Stage()
	if !exists(p) {
		return nil
	}
	if !privateDirectory(p, o.Host.Account.UID) {
		return refusal("stage is not a private directory of this user")
	}
	return os.RemoveAll(p)
}
func (o *Operator) ensureLog(j Job) error {
	p := o.Host.Paths.Log(j)
	if exists(p) {
		info, e := os.Lstat(p)
		if e != nil {
			return refusal("log metadata unavailable")
		}
		uid, ok := owner(info)
		if !info.Mode().IsRegular() || !ok || uid != o.Host.Account.UID || info.Mode().Perm() != 0600 {
			return refusal("log is not a private regular file")
		}
		return nil
	}
	f, e := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return refusal("log could not be created")
	}
	return f.Close()
}
func (o *Operator) rotateLog(j Job) error {
	if e := o.ensureLog(j); e != nil {
		return e
	}
	p := o.Host.Paths.Log(j)
	info, e := os.Lstat(p)
	if e != nil {
		return e
	}
	if info.Size() > LogLimit {
		if e = os.Rename(p, p+".previous"); e != nil {
			return refusal("log rotation failed")
		}
		o.log("%s: log rotated", j)
	}
	return o.ensureLog(j)
}
func equalOptional(p string, data []byte, uid int, mode os.FileMode) bool {
	got, e := readOptional(p, DefinitionLimit, uid, mode)
	return e == nil && (got == nil) == (data == nil) && bytes.Equal(got, data)
}
func (o *Operator) prune() error {
	p := o.Host.Paths
	keep := map[string]bool{}
	for _, j := range jobs {
		for _, f := range []string{p.Definition(j), p.Previous(j)} {
			if !exists(f) {
				continue
			}
			s, _, e := o.readDefinition(j, f)
			if e != nil {
				o.log("Releases not pruned: a definition could not be read")
				return nil
			}
			keep[filepath.Base(s.Release)] = true
		}
	}
	entries, e := os.ReadDir(p.Releases())
	if e != nil {
		return refusal("release directory could not be listed")
	}
	for _, entry := range entries {
		name := entry.Name()
		target := filepath.Join(p.Releases(), name)
		if !releaseName.MatchString(name) || keep[name] || !privateDirectory(target, o.Host.Account.UID) {
			continue
		}
		if e = os.RemoveAll(target); e != nil {
			return refusal("unreferenced release could not be pruned")
		}
		o.log("Pruned release %s", name)
	}
	return nil
}

// ensureOperatorLink never replaces a regular file or a foreign link. The
// stable operator stays usable directly even when the optional user link is
// occupied. No shell profile or global PATH is changed.
func (o *Operator) ensureOperatorLink() error {
	h := o.Host
	directory := filepath.Join(h.Account.Home, ".local", "bin")
	resolvedDir := directory
	for _, d := range []string{filepath.Dir(directory), directory} {
		if !exists(d) {
			if os.Mkdir(d, 0700) != nil {
				return refusal("jobs activated; user CLI directory could not be created")
			}
		}
		resolved, ok := resolveDirectory(d)
		if !ok {
			return refusal("jobs activated; user CLI directory path is unsafe")
		}
		info, err := os.Lstat(resolved)
		if err != nil {
			return refusal("user CLI directory metadata unavailable")
		}
		uid, ok := owner(info)
		if !ok || uid != h.Account.UID || info.Mode().Perm()&0002 != 0 {
			return refusal("jobs activated; user CLI directory ownership or mode is unsafe")
		}
		resolvedDir = resolved
	}
	link := filepath.Join(resolvedDir, "aid")
	target := filepath.Join(h.Paths.Runtime, "operator", "aid")
	if exists(link) {
		owned, err := os.Readlink(link)
		if err == nil && owned == target {
			return nil
		}
		isCheckoutLink := err == nil && (o.artifactSourceVerified || h.SourceRootVerified) && h.Root != "" &&
			cleanAbsolute(owned) && filepath.Base(owned) == "aid" && containsPath(h.Root, owned)
		if !isCheckoutLink {
			o.log("User CLI entry %s is occupied by another file or link; left untouched. Use %s directly", link, target)
			return nil
		}
		// Atomically migrate a checkout CLI symlink (e.g. from `make install`)
		// to the managed runtime operator binary without leaving a missing gap.
		tmpName, nameErr := freshStageName(".aid-link-")
		if nameErr != nil {
			return refusal("jobs activated; checkout CLI link migration could not stage replacement")
		}
		tmpLink := filepath.Join(resolvedDir, tmpName)
		if err := os.Symlink(target, tmpLink); err != nil {
			return refusal("jobs activated; checkout CLI link migration could not create replacement")
		}
		if recheck, rErr := os.Readlink(link); rErr != nil || recheck != owned {
			_ = os.Remove(tmpLink)
			return refusal("jobs activated; checkout CLI link changed during migration")
		}
		if err := os.Rename(tmpLink, link); err != nil {
			_ = os.Remove(tmpLink)
			return refusal("jobs activated; checkout CLI link could not be migrated")
		}
		if syncDir(resolvedDir) != nil {
			return refusal("stable CLI entry was migrated; directory durability is uncertain")
		}
		return nil
	}
	// Exclusive creation refuses a concurrent entry instead of overwriting it.
	if err := os.Symlink(target, link); err != nil {
		return refusal("jobs activated; stable CLI entry could not be created")
	}
	if syncDir(resolvedDir) != nil {
		return refusal("stable CLI entry was created; directory durability is uncertain")
	}
	return nil
}
