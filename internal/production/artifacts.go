package production

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/macho"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/jochenrieger/aid/internal/artifactscan"
)

// finalizeArtifacts is reached only by an explicit dashboard install/update,
// under operation.lock. Rollback, restart, status and control never call it.
// The installed payload is the authority, including for same-revision repair.
func (o *Operator) finalizeArtifacts(ctx context.Context, s Spec, expectedRevision string) (changed bool, result error) {
	defer func() {
		if result != nil {
			result = refusal("dashboard definition remains at %s; Artifacts finalization incomplete: %v", s.Revision(), result)
		}
	}()
	if s.Version == 1 && !exists(filepath.Join(s.Release, "manifest.json")) {
		return false, nil // Pre-manifest dashboards have no native entry to finalize.
	}
	input, closeInput, err := o.openPrivateReleaseInput(s.Release, nil)
	if err != nil {
		return false, err
	}
	defer closeInput()
	m, err := o.verifyReleaseAccess(ctx, releaseAccess{stage: input, untrusted: true}, true, true)
	if err != nil {
		return false, refusal("installed dashboard release could not be verified for Artifacts finalization: %v", err)
	}
	if m.Revision[:12] != s.Revision() || expectedRevision != "" && m.Revision != expectedRevision {
		return false, refusal("selected revision differs from the installed dashboard release; Artifacts entry was not finalized")
	}
	if !m.nativeArtifacts() {
		return false, nil
	}
	data, err := input.read("bin/agent-artifacts", binaryLimit, o.Host.Account.UID)
	if err != nil || data == nil || input.check(ctx) != nil {
		return false, refusal("verified native Artifacts payload changed")
	}
	for _, file := range m.Files {
		if file.Path == "bin/agent-artifacts" && (int64(len(data)) != file.Size || sourceHash(data) != file.SHA256) {
			return false, refusal("verified native Artifacts payload checksum changed")
		}
	}
	needed, err := o.artifactFinalizationNeeded(data)
	if err != nil || !needed {
		return false, err
	}
	if ok, err := o.ready(ctx, Dashboard, s, ""); err != nil || !ok {
		return false, refusal("dashboard readiness was not established; Artifacts entry was not finalized")
	}
	if changed, err = o.promoteArtifacts(ctx, data); err != nil {
		return changed, err
	}
	if ctx.Err() != nil {
		return changed, refusal("Artifacts finalization cancelled after entry promotion; links/profile were not finalized")
	}
	links, err := o.artifactLinks()
	changed = changed || links
	if err != nil {
		return changed, err
	}
	if ctx.Err() != nil {
		return changed, refusal("Artifacts finalization cancelled after link migration; profile was not finalized")
	}
	profile, err := o.artifactProfile()
	return changed || profile, err
}

// A complete installation keeps the ordinary already-current result, including
// while stopped. Only an actual repair requires a fresh dashboard ready proof.
func (o *Operator) artifactFinalizationNeeded(data []byte) (bool, error) {
	directory := filepath.Join(o.Host.Paths.Runtime, "entries")
	if !exists(directory) {
		return true, nil
	}
	if !privateDirectory(directory, o.Host.Account.UID) {
		return false, refusal("Artifacts entries directory is unsafe")
	}
	resolvedDir, ok := resolveDirectory(directory)
	if !ok {
		return false, refusal("Artifacts entries directory is unsafe")
	}
	d, err := openReleaseDirectory(resolvedDir, nil)
	if err != nil {
		return false, err
	}
	defer d.close()
	current, _, err := o.artifactEntry(d, "agent-artifacts")
	if err != nil {
		return false, err
	}
	if _, _, err := o.artifactEntry(d, "agent-artifacts.previous"); err != nil {
		return false, err
	}
	if !bytes.Equal(current, data) {
		return true, nil
	}
	if d.file.Sync() != nil {
		return false, refusal("Artifacts current entry matches; directory durability is uncertain")
	}
	links := filepath.Join(o.Host.Account.Home, ".local", "bin")
	if !noLinks(links) {
		return true, nil // The write path will create missing/refuse unsafe parents.
	}
	for _, name := range []string{"agent-artifacts", "agent-artifacts-install"} {
		link := filepath.Join(links, name)
		if !exists(link) {
			if name == "agent-artifacts" {
				return true, nil
			}
			continue
		}
		old, err := os.Readlink(link)
		if name == "agent-artifacts" && err == nil && old == filepath.Join(directory, "agent-artifacts") {
			continue
		}
		if o.artifactSourceVerified && err == nil && old == filepath.Join(o.Host.Root, "tools", "agent-artifacts", name) {
			return true, nil
		}
		o.log("Artifacts user CLI entry %s is foreign; left untouched. Use %s directly", link, filepath.Join(directory, "agent-artifacts"))
	}
	return !exists(artifactscan.PrimaryConfigPath(o.Host.Account.Home)) && !exists(artifactscan.LegacyConfigPath(o.Host.Account.Home)), nil
}

// Existing entries must be owned native AID executables, never arbitrary files
// or links. Reading module metadata is in-process and performs no execution.
func (o *Operator) artifactEntry(d *releaseDirectoryAnchor, name string) ([]byte, os.FileInfo, error) {
	info, err := d.root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0700 || info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 || info.Size() <= 0 || info.Size() > binaryLimit {
		return nil, nil, refusal("Artifacts entry %s is foreign or unsafe; left untouched", name)
	}
	uid, known := owner(info)
	if !known || uid != o.Host.Account.UID {
		return nil, nil, refusal("Artifacts entry ownership is unsafe; left untouched")
	}
	f, err := d.root.OpenFile(name, os.O_RDONLY|stageOpenFlags(), 0)
	if err != nil {
		return nil, nil, refusal("Artifacts entry could not be opened")
	}
	defer f.Close()
	held, err := f.Stat()
	if err != nil || !sameTrustedFile(info, held, o.Host.Account.UID) || !nativeHasNoAllowACL(f) {
		return nil, nil, refusal("Artifacts entry changed or has unsafe permissions or ACLs")
	}
	image, err := macho.NewFile(f)
	if err != nil {
		return nil, nil, refusal("Artifacts entry is not a native AID executable; left untouched")
	}
	cpu := macho.CpuArm64
	if o.Host.Arch == "amd64" {
		cpu = macho.CpuAmd64
	}
	valid := image.Cpu == cpu && image.Type == macho.TypeExec
	image.Close()
	if !valid || o.Host.BuildModules == nil {
		return nil, nil, refusal("Artifacts entry identity is unavailable or unsafe")
	}
	modules, err := o.Host.BuildModules("/dev/fd/" + strconv.FormatUint(uint64(f.Fd()), 10))
	if err != nil || modules == nil {
		return nil, nil, refusal("Artifacts entry is not a verified AID executable; left untouched")
	}
	data, err := io.ReadAll(io.NewSectionReader(f, 0, binaryLimit+1))
	if err != nil || int64(len(data)) != info.Size() {
		return nil, nil, refusal("Artifacts entry changed while reading")
	}
	return data, info, nil
}

func sameArtifactEntry(d *releaseDirectoryAnchor, name string, expected os.FileInfo) bool {
	got, err := d.root.Lstat(name)
	if expected == nil {
		return errors.Is(err, os.ErrNotExist)
	}
	return err == nil && os.SameFile(expected, got) && got.Mode() == expected.Mode() && got.Size() == expected.Size() && got.ModTime().Equal(expected.ModTime())
}

func (o *Operator) promoteArtifacts(ctx context.Context, data []byte) (bool, error) {
	if ctx.Err() != nil {
		return false, refusal("Artifacts entry promotion cancelled")
	}
	directory := filepath.Join(o.Host.Paths.Runtime, "entries")
	if !exists(directory) {
		if err := os.Mkdir(directory, 0700); err != nil {
			return false, refusal("Artifacts entries directory could not be created")
		}
		if err := clearPrivateDirectoryACL(directory); err != nil {
			return false, refusal("Artifacts entries directory ACL cleanup failed")
		}
		if err := syncDir(o.Host.Paths.Runtime); err != nil {
			return false, refusal("Artifacts entries directory created; runtime directory durability is uncertain")
		}
	}
	if !privateDirectory(directory, o.Host.Account.UID) {
		return false, refusal("Artifacts entries directory is unsafe")
	}
	resolvedDir, ok := resolveDirectory(directory)
	if !ok {
		return false, refusal("Artifacts entries directory is unsafe")
	}
	d, err := openReleaseDirectory(resolvedDir, nil)
	if err != nil {
		return false, err
	}
	defer d.close()
	if !nativeHasNoAllowACL(d.file) {
		return false, refusal("Artifacts entries directory has unsafe ACL entries")
	}
	current, ci, err := o.artifactEntry(d, "agent-artifacts")
	if err != nil {
		return false, err
	}
	_, pi, err := o.artifactEntry(d, "agent-artifacts.previous")
	if err != nil {
		return false, err
	}
	if bytes.Equal(current, data) {
		if d.file.Sync() != nil {
			return false, refusal("Artifacts current entry matches; directory durability is uncertain")
		}
		return false, nil
	}
	check := func() error {
		now, err := os.Lstat(resolvedDir)
		if ctx.Err() != nil || err != nil || !os.SameFile(d.identity, now) || !privateDirectory(resolvedDir, o.Host.Account.UID) || !sameArtifactEntry(d, "agent-artifacts", ci) || !sameArtifactEntry(d, "agent-artifacts.previous", pi) {
			return refusal("Artifacts entries changed; competing entries retained")
		}
		return nil
	}
	// Stage BOTH files before replacing either retained name. In particular,
	// never rename the only current entry to .previous.
	type stagedEntry struct {
		name string
		file *os.File
		size int64
		hash string
	}
	cleanup := func(entry *stagedEntry) {
		if entry == nil {
			return
		}
		defer entry.file.Close()
		expected, e1 := entry.file.Stat()
		atName, e2 := d.root.Lstat(entry.name)
		if e1 == nil && e2 == nil && os.SameFile(expected, atName) {
			if d.root.Remove(entry.name) != nil {
				o.log("Artifacts staging file cleanup incomplete")
			}
		} else if !errors.Is(e2, os.ErrNotExist) {
			o.log("Artifacts staging cleanup retained an unknown or changed entry")
		}
	}
	stage := func(data []byte, prefix string) (*stagedEntry, error) {
		if err := check(); err != nil {
			return nil, err
		}
		name, err := freshStageName(".aid-artifacts-")
		if err != nil {
			return nil, err
		}
		f, err := d.root.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL|stageOpenFlags(), 0700)
		if err != nil {
			return nil, refusal("Artifacts entry staging failed")
		}
		err = f.Chmod(0700)
		if err == nil {
			if err = nativeClearACL(f); err == nil && !nativeHasNoAllowACL(f) {
				err = refusal("Artifacts staged entry retains unsafe ACL entries")
			}
		}
		if err == nil {
			err = o.fault(prefix + "-write")
		}
		if err == nil {
			err = ctx.Err()
		}
		if err == nil {
			_, err = f.Write(data)
		}
		if err == nil {
			err = o.fault(prefix + "-file-sync")
		}
		if err == nil {
			err = ctx.Err()
		}
		if err == nil {
			err = f.Sync()
		}
		if err != nil {
			cleanup(&stagedEntry{name: name, file: f})
			return nil, refusal("Artifacts entry stage write or sync failed: %v", err)
		}
		return &stagedEntry{name: name, file: f, size: int64(len(data)), hash: sourceHash(data)}, nil
	}
	next, err := stage(data, "artifacts-current")
	if err != nil {
		return false, err
	}
	defer cleanup(next)
	var previous *stagedEntry
	if current != nil {
		previous, err = stage(current, "artifacts-previous")
		if err != nil {
			return false, err
		}
		defer cleanup(previous)
	}
	replace := func(temp *stagedEntry, name, before, after string, expected os.FileInfo) error {
		if err := o.fault(before); err != nil {
			return err
		}
		if err := check(); err != nil {
			return err
		}
		held, e1 := temp.file.Stat()
		atName, e2 := d.root.Lstat(temp.name)
		if e1 != nil || e2 != nil || !os.SameFile(held, atName) || !held.Mode().IsRegular() || held.Mode().Perm() != 0700 || held.Size() != temp.size {
			return refusal("Artifacts staged entry identity changed; competing entry retained")
		}
		sum := sha256.New()
		n, err := io.Copy(sum, io.NewSectionReader(temp.file, 0, temp.size+1))
		if err != nil || n != temp.size || hex.EncodeToString(sum.Sum(nil)) != temp.hash {
			return refusal("Artifacts staged entry checksum changed")
		}
		if expected == nil {
			err = exclusiveRename(d.file, temp.name, name)
		} else {
			err = d.root.Rename(temp.name, name)
		}
		if err != nil {
			return refusal("Artifacts %s replacement failed", name)
		}
		if err := o.fault(after); err != nil {
			return refusal("Artifacts %s replacement is in place; directory durability is uncertain: %v", name, err)
		}
		if d.file.Sync() != nil {
			return refusal("Artifacts %s replacement is in place; directory durability is uncertain", name)
		}
		return nil
	}
	if previous != nil {
		if err := replace(previous, "agent-artifacts.previous", "artifacts-previous-copy", "artifacts-previous-sync", pi); err != nil {
			return false, err
		}
		pi, err = d.root.Lstat("agent-artifacts.previous")
		if err != nil {
			return false, refusal("previous Artifacts entry replaced; identity unavailable")
		}
	}
	if err := replace(next, "agent-artifacts", "artifacts-rename", "artifacts-sync", ci); err != nil {
		return false, err
	}
	o.log("Standalone Artifacts entry installed at %s", filepath.Join(directory, "agent-artifacts"))
	return true, nil
}

// Directory writes stay in the verified account home. Existing files/profiles
// are never repaired. This does not inspect any candidate or saved scan data.
func (o *Operator) artifactUserDirectory(parts ...string) (string, error) {
	directory := o.Host.Account.Home
	resolvedDir := directory
	for _, part := range parts {
		directory = filepath.Join(directory, part)
		if !exists(directory) {
			if err := os.Mkdir(directory, 0700); err != nil {
				return "", refusal("Artifacts user directory could not be created")
			}
			if syncDir(filepath.Dir(directory)) != nil {
				return "", refusal("Artifacts user directory created; parent durability is uncertain")
			}
		}
		resolved, ok := resolveDirectory(directory)
		if !ok {
			return "", refusal("Artifacts user directory or ancestors are unsafe")
		}
		info, err := os.Lstat(resolved)
		if err != nil || !info.IsDir() || info.Mode().Perm()&0002 != 0 {
			return "", refusal("Artifacts user directory or ancestors are unsafe")
		}
		uid, known := owner(info)
		if !known || uid != o.Host.Account.UID {
			return "", refusal("Artifacts user directory ownership is unsafe")
		}
		resolvedDir = resolved
	}
	return resolvedDir, nil
}

func (o *Operator) artifactLinks() (bool, error) {
	directory, err := o.artifactUserDirectory(".local", "bin")
	if err != nil {
		return false, err
	}
	d, err := openReleaseDirectory(directory, nil)
	if err != nil {
		return false, err
	}
	defer d.close()
	changed := false
	for _, name := range []string{"agent-artifacts", "agent-artifacts-install"} {
		target := filepath.Join(o.Host.Paths.Runtime, "entries", "agent-artifacts")
		old, err := d.root.Readlink(name)
		info, statErr := d.root.Lstat(name)
		absent := errors.Is(statErr, os.ErrNotExist)
		owned := err == nil && old == target && name == "agent-artifacts"
		if o.artifactSourceVerified && err == nil && old == filepath.Join(o.Host.Root, "tools", "agent-artifacts", name) {
			owned = true
		}
		if !absent && !owned {
			o.log("Artifacts user CLI entry %s is foreign; left untouched. Use %s directly", filepath.Join(directory, name), target)
			continue
		}
		if name == "agent-artifacts" && owned && old == target || name == "agent-artifacts-install" && absent {
			continue
		}
		if err := o.fault("artifacts-link-" + name); err != nil {
			return changed, err
		}
		now, err := os.Lstat(directory)
		if err != nil || !os.SameFile(d.identity, now) || !sameArtifactEntry(d, name, info) {
			return changed, refusal("Artifacts link directory or entry changed; competing entry retained")
		}
		if !absent {
			got, err := d.root.Readlink(name)
			if err != nil || got != old || d.root.Remove(name) != nil {
				return changed, refusal("owned Artifacts link changed or could not be removed")
			}
			changed = true
		}
		if name == "agent-artifacts" {
			// Exclusive creation preserves a competing destination. A failed
			// retarget can leave the old owned link absent, never overwritten.
			if err := d.root.Symlink(target, name); err != nil {
				return changed, refusal("Artifacts link creation failed; competing entry retained (owned legacy link may already be removed)")
			}
			changed = true
		}
		if err := o.fault("artifacts-link-sync"); err != nil {
			return changed, refusal("Artifacts link change is in place; directory durability is uncertain")
		}
		if d.file.Sync() != nil {
			return changed, refusal("Artifacts link change is in place; directory durability is uncertain")
		}
	}
	return changed, nil
}

func (o *Operator) artifactProfile() (bool, error) {
	primary := artifactscan.PrimaryConfigPath(o.Host.Account.Home)
	legacy := artifactscan.LegacyConfigPath(o.Host.Account.Home)
	// Even an unsafe existing profile (new or legacy) is left alone without opening it.
	if exists(primary) || exists(legacy) {
		o.log("Existing Artifacts roots profile retained unchanged")
		return false, nil
	}
	directory, err := o.artifactUserDirectory(".config", "aid")
	if err != nil {
		return false, err
	}
	d, err := openReleaseDirectory(directory, nil)
	if err != nil {
		return false, err
	}
	defer d.close()
	data, err := o.artifactDefaults()
	if err != nil {
		return false, err
	}
	if err := o.fault("artifacts-profile-create"); err != nil {
		return false, err
	}
	now, err := os.Lstat(directory)
	if err != nil || !os.SameFile(d.identity, now) {
		return false, refusal("Artifacts profile directory changed; no profile written")
	}
	f, err := d.root.OpenFile("artifacts.json", os.O_WRONLY|os.O_CREATE|os.O_EXCL|stageOpenFlags(), 0600)
	if errors.Is(err, os.ErrExist) {
		o.log("Competing Artifacts roots profile retained unchanged")
		return false, nil
	}
	if err != nil {
		return false, refusal("Artifacts roots profile exclusive creation failed")
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	createdInfo, statErr := f.Stat()
	ce := f.Close()
	if err != nil || ce != nil {
		return true, refusal("Artifacts roots profile created but write/sync failed; existing profile will not be repaired automatically")
	}
	if d.file.Sync() != nil {
		return true, refusal("Artifacts roots profile created; directory durability is uncertain")
	}
	// Record an ownership receipt (path, SHA-256, device, inode) inside AID's
	// private runtime directory so `aid service remove --purge` removes this
	// profile only when the exact installed file remains unmodified.
	if statErr == nil {
		if dev, ino, ok := fileDevIno(createdInfo); ok {
			receiptPath := filepath.Join(o.Host.Paths.Runtime, "artifacts-profile.sha256")
			receipt := filepath.Join(directory, "artifacts.json") + "\n" + sourceHash(data) + "\n" +
				strconv.FormatUint(dev, 10) + "\n" + strconv.FormatUint(ino, 10) + "\n"
			if err := os.WriteFile(receiptPath, []byte(receipt), 0600); err != nil {
				o.log("Artifacts profile ownership receipt could not be saved; profile will be preserved on purge")
			}
		}
	}
	o.log("Initial Artifacts roots profile created; no scan started")
	return true, nil
}

func (o *Operator) artifactDefaults() ([]byte, error) {
	home := o.Host.Account.Home
	resolvedTemp := ""
	if temp := o.Host.Environment["TMPDIR"]; temp != "" {
		if !filepath.IsAbs(temp) {
			caller := o.artifactCallerDirectory
			if caller == "" {
				caller = o.Host.Root
			}
			if !cleanAbsolute(caller) {
				return nil, refusal("relative caller TMPDIR cannot be resolved without its original working directory")
			}
			// Preserve link/.. ordering until resolution, as pathlib does.
			temp = caller + string(filepath.Separator) + temp
		}
		var err error
		resolvedTemp, err = resolveArtifactTemporary(temp)
		if err != nil {
			return nil, err
		}
	}
	return artifactscan.DefaultProfileJSON(home, resolvedTemp)
}

// pathlib.resolve(strict=False), including missing TMPDIR tails. These are
// caller temporary-path metadata reads, never enumeration of candidate roots.
func resolveArtifactTemporary(name string) (string, error) {
	parts := strings.Split(name, string(filepath.Separator))
	resolved := string(filepath.Separator)
	links := 0
	for len(parts) > 0 {
		part := parts[0]
		parts = parts[1:]
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			resolved = filepath.Dir(resolved)
			continue
		}
		next := filepath.Join(resolved, part)
		info, err := os.Lstat(next)
		if errors.Is(err, os.ErrNotExist) {
			resolved = next
			continue
		}
		if err != nil {
			return "", refusal("caller TMPDIR could not be resolved")
		}
		if info.Mode()&os.ModeSymlink != 0 {
			links++
			if links > 255 {
				return "", refusal("caller TMPDIR has too many symlinks")
			}
			target, err := os.Readlink(next)
			if err != nil {
				return "", refusal("caller TMPDIR link could not be resolved")
			}
			if filepath.IsAbs(target) {
				resolved = string(filepath.Separator)
			}
			parts = append(strings.Split(target, string(filepath.Separator)), parts...)
		} else {
			resolved = next
		}
	}
	return resolved, nil
}
