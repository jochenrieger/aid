package production

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/jochenrieger/aid/internal/buildinfo"
	"github.com/jochenrieger/aid/internal/pathmatch"
	"github.com/jochenrieger/aid/internal/platform"
)

func validCatalogueProvenance(s string) bool {
	return s == buildinfo.CatalogueModule+"@"+buildinfo.CatalogueRevision
}

func sourceHash(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }

// Prepare is the contributor-only export path. It never enters the service
// operation engine, creates runtime/state directories, or acquires its lock.
// Its only publication is one fresh verified bundle beside its private stage.
func (o *Operator) Prepare(ctx context.Context, output string) (result error) {
	h := o.Host
	if ctx.Err() != nil {
		return refusal("release preparation cancelled")
	}
	if h.Platform != "darwin" || (h.Arch != "arm64" && h.Arch != "amd64") {
		return refusal("release preparation requires a supported native macOS host architecture")
	}
	if !nativeExportSupported() {
		return refusal("native exclusive release publication is unsupported on this build")
	}
	if h.Account.UID <= 0 || h.Paths != AccountLayout(h.Account) {
		return refusal("release preparation requires the verified non-root account and its fixed paths")
	}
	if !cleanAbsolute(output) || output == "/" {
		return refusal("output must be a fresh canonical absolute directory")
	}
	revision, err := o.cleanMain(ctx)
	if err != nil {
		return err
	}
	for _, excluded := range []string{h.Root, h.Paths.Runtime, h.Paths.State, h.Paths.Agents} {
		if contributorPathsOverlap(excluded, output) {
			return refusal("output must be outside the checkout and daily runtime, state and definitions")
		}
	}
	parent, ok := resolveDirectory(filepath.Dir(output))
	if !ok {
		return refusal("output parent is missing or unsafe")
	}
	validated, err := openValidatedExportParent(parent, h.Account.UID)
	if err != nil {
		return err
	}
	defer validated.close()
	anchor, directory, info := validated.root, validated.file, validated.identity
	uid, known := owner(info)
	if !known || uid != h.Account.UID {
		return refusal("output parent must be owned by this user")
	}
	if _, err := anchor.Lstat(filepath.Base(output)); !errors.Is(err, os.ErrNotExist) {
		return refusal("output already exists or is unreadable; nothing was overwritten")
	}
	name, err := freshStageName(".aid-release-")
	if err != nil {
		return err
	}
	wrapper, err := createStageDirectory(anchor, name)
	if err != nil {
		return refusal("private export wrapper creation failed")
	}
	var stage *releaseStage
	published := false
	// Cleanup is nonrecursive and removes only recorded, observed matching
	// entries through held roots. Named removal is not inode-conditional;
	// contributors must keep generated private names stable (setup-contract).
	defer func() {
		var cleanupErr error
		if stage != nil {
			cleanupErr = stage.cleanup(published)
			stage.close()
		}
		if err := wrapper.removeEmpty(); err != nil {
			cleanupErr = err
		}
		wrapper.close()
		if cleanupErr != nil {
			if result == nil {
				result = refusal("private export stage cleanup incomplete; unknown or observed changed entries retained")
			} else {
				result = refusal("%v; private export stage cleanup incomplete; unknown or observed changed entries retained", result)
			}
		}
		if result == nil && ctx.Err() != nil {
			result = refusal("release preparation cancelled")
		}
		if result == nil {
			current, e := os.Lstat(parent)
			atOutput, e2 := anchor.Lstat(filepath.Base(output))
			if e != nil || e2 != nil || !os.SameFile(info, current) || !os.SameFile(stage.identity, atOutput) || !safeExportParent(parent, h.Account.UID) {
				result = refusal("bundle publication identity changed; output was preserved")
			} else {
				o.log("Prepared native darwin/%s release %s at %s", h.Arch, revision[:12], output)
			}
		}
		if result != nil && published {
			result = refusal("bundle was published in the held output parent and retained; %v", result)
		}
	}()
	payload, err := createStageDirectory(wrapper.root, "bundle")
	if err != nil {
		return refusal("private payload stage creation failed")
	}
	stage = newReleaseStage(payload, filepath.Join(parent, name, "bundle"))
	if err := stage.makeStructure(false); err != nil {
		return err
	}
	unchanged := func() bool {
		current, e := os.Lstat(parent)
		if e != nil || !os.SameFile(info, current) || !safeExportParent(parent, h.Account.UID) || !wrapper.attached() {
			return false
		}
		if published {
			atOutput, e := anchor.Lstat(filepath.Base(output))
			return e == nil && os.SameFile(stage.identity, atOutput)
		}
		return payload.attached()
	}
	stage.guard = func() error {
		if !unchanged() {
			return refusal("output parent or private stage identity changed")
		}
		return nil
	}
	if err := stage.check(ctx); err != nil {
		return err
	}
	m, err := o.buildSourceStageInto(ctx, revision, stage)
	if err != nil {
		return err
	}
	if _, err := o.verifyReleaseAccess(ctx, releaseAccess{stage: stage}, false, true); err != nil {
		return err
	}
	if err := o.fault("export-convert"); err != nil {
		return err
	}
	if err := stage.check(ctx); err != nil {
		return err
	}
	for _, file := range append(slices.Clone(m.Files), ManifestFile{Path: "manifest.json", Mode: "0644"}) {
		perm := os.FileMode(0644)
		if file.Mode == "0755" {
			perm = 0755
		}
		f := stage.files[file.Path]
		if f == nil {
			return refusal("export payload identity is missing")
		}
		if err := f.Chmod(perm); err != nil {
			return refusal("export payload mode failed")
		}
		if err := o.fault("export-file-sync"); err != nil {
			return err
		}
		if err := stage.check(ctx); err != nil {
			return err
		}
		if err := f.Sync(); err != nil {
			return refusal("export payload sync failed")
		}
	}
	for _, name := range licenseFiles {
		data, err := readOptional(filepath.Join(h.Root, name), manifestLimit, h.Account.UID)
		if err != nil || len(data) == 0 {
			return refusal("source checkout has no usable %s", name)
		}
		if err := stage.write(name, data, 0644); err != nil {
			return err
		}
	}
	for _, relative := range []string{"bin", "tools/agent-artifacts", "tools", "."} {
		d := stage.dirs[relative]
		if d == nil {
			continue
		}
		if err := d.file.Chmod(0755); err != nil {
			return refusal("export directory mode failed")
		}
		if err := o.fault("export-directory-sync"); err != nil {
			return err
		}
		if err := stage.check(ctx); err != nil {
			return err
		}
		if err := d.file.Sync(); err != nil {
			return refusal("export directory sync failed")
		}
	}
	if _, err := o.verifyReleaseAccess(ctx, releaseAccess{stage: stage}, false, false); err != nil {
		return err
	}
	checked, err := o.cleanMain(ctx)
	if err != nil || checked != revision {
		return refusal("source checkout changed before export")
	}
	if err := o.fault("export-rename"); err != nil {
		return err
	}
	if !unchanged() {
		return refusal("output parent or private stage identity changed before publication")
	}
	if ctx.Err() != nil {
		return refusal("release preparation cancelled before publication")
	}
	// Recheck held payloads after the final injected/attended boundary. These
	// checks never reopen a parent, wrapper or payload by its absolute pathname.
	if _, err := o.verifyReleaseAccess(ctx, releaseAccess{stage: stage}, false, false); err != nil {
		return err
	}
	if err := stage.check(ctx); err != nil {
		return err
	}
	// This is the last scheduling boundary after verification/observations.
	// RENAME_EXCL protects competing destinations. Its source is a name in
	// the held private wrapper, subject to the contributor stability boundary.
	if err := o.fault("export-publish"); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return refusal("release preparation cancelled before publication")
	}
	if err := exclusiveRenameFrom(wrapper.file, "bundle", directory, filepath.Base(output)); err != nil {
		return refusal("export publication refused; output was not overwritten")
	}
	// After a successful rename the payload may already be in use. An
	// uncertain postcondition must retain it, never trigger stage deletion.
	published = true
	atOutput, err := anchor.Lstat(filepath.Base(output))
	if err != nil || !os.SameFile(stage.identity, atOutput) {
		return refusal("publication identity could not be established; output was preserved")
	}
	if err := stage.check(ctx); err != nil {
		return err
	}
	if err := o.fault("export-sync"); err != nil {
		return refusal("bundle was published; directory durability is uncertain")
	}
	if err := stage.check(ctx); err != nil {
		return err
	}
	if directory.Sync() != nil {
		return refusal("bundle was published; directory durability is uncertain")
	}
	if _, err := o.verifyReleaseAccess(ctx, releaseAccess{stage: stage}, false, false); err != nil {
		return refusal("published bundle could not be reverified; output was preserved")
	}
	return nil
}

func freshStageName(prefix string) (string, error) {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", refusal("private stage identity unavailable")
	}
	return prefix + hex.EncodeToString(nonce[:]), nil
}

func contributorPathsOverlap(a, b string) bool {
	return pathmatch.Overlaps(a, b)
}

// An anchor retains the actual directory validated during acquisition. Its
// native no-follow descriptor and Go Root are required to name the same object.
// No trusted identity is reacquired later through the original absolute name.
type releaseDirectoryAnchor struct {
	root     *os.Root
	file     *os.File
	identity os.FileInfo
}

func (d *releaseDirectoryAnchor) close() { d.file.Close(); d.root.Close() }

type releaseRootAcquirer func(*os.Root, string) (*os.Root, error)

func acquireReleaseRoot(parent *os.Root, name string) (*os.Root, error) {
	// Keep the requested component intermediate: pinned Go opens intermediates
	// with O_DIRECTORY. Its final open is then the held directory's literal dot.
	return parent.OpenRoot(name + "/.")
}

func openReleaseDirectoryChild(parent *os.Root, directory *os.File, name string, acquire releaseRootAcquirer) (*releaseDirectoryAnchor, error) {
	if name == "" || name == "." || name == ".." || filepath.Base(name) != name || strings.ContainsAny(name, "\x00\r\n") || acquire == nil {
		return nil, refusal("invalid release directory component")
	}
	// This is the authority-bearing open. Unlike Go Root.OpenRoot (which may
	// resolve links), native openat refuses links in this single component.
	file, err := nativeOpenReleaseDirectory(directory, name)
	if err != nil {
		return nil, refusal("release directory component could not be opened without links")
	}
	info, err := file.Stat()
	if err != nil || !info.IsDir() {
		file.Close()
		return nil, refusal("release directory component is not a directory")
	}
	root, err := acquire(parent, name)
	if err != nil {
		file.Close()
		return nil, refusal("release directory component could not be anchored")
	}
	opened, err := root.Open(".")
	if err != nil {
		file.Close()
		root.Close()
		return nil, refusal("release directory anchor unavailable")
	}
	held, statErr := opened.Stat()
	opened.Close()
	entry, entryErr := parent.Lstat(name)
	if statErr != nil || !os.SameFile(info, held) || entryErr != nil || !entry.IsDir() || entry.Mode()&os.ModeSymlink != 0 || !os.SameFile(info, entry) {
		file.Close()
		root.Close()
		return nil, refusal("release directory anchor differs from the no-follow observation")
	}
	return &releaseDirectoryAnchor{root, file, info}, nil
}

func openReleaseDirectory(name string, validate func(*releaseDirectoryAnchor) bool) (*releaseDirectoryAnchor, error) {
	return openReleaseDirectoryWith(name, validate, acquireReleaseRoot)
}

// The optional acquirer is a bounded unit-test seam for identity disagreement,
// not a Host/CLI hook. Each component is traversed through its held predecessor.
func openReleaseDirectoryWith(name string, validate func(*releaseDirectoryAnchor) bool, acquire releaseRootAcquirer) (*releaseDirectoryAnchor, error) {
	if !cleanAbsolute(name) {
		return nil, refusal("release directory must be canonical and absolute")
	}
	root, err := os.OpenRoot("/")
	if err != nil {
		return nil, refusal("release filesystem root unavailable")
	}
	file, err := root.Open(".")
	if err != nil {
		root.Close()
		return nil, refusal("release filesystem root unavailable")
	}
	info, err := file.Stat()
	if err != nil || !info.IsDir() {
		file.Close()
		root.Close()
		return nil, refusal("release filesystem root unavailable")
	}
	current := &releaseDirectoryAnchor{root, file, info}
	if validate != nil && !validate(current) {
		current.close()
		return nil, refusal("release directory has unsafe ownership, modes or ACLs")
	}
	for _, component := range strings.Split(strings.TrimPrefix(name, "/"), "/") {
		if component == "" {
			continue
		}
		next, err := openReleaseDirectoryChild(current.root, current.file, component, acquire)
		current.close()
		if err != nil {
			return nil, err
		}
		current = next
		if validate != nil && !validate(current) {
			current.close()
			return nil, refusal("release directory has unsafe ownership, modes or ACLs")
		}
	}
	return current, nil
}

func exportDirectorySafe(d *releaseDirectoryAnchor, uid int) bool {
	info, err := d.file.Stat()
	if err != nil || !os.SameFile(d.identity, info) || !info.IsDir() || info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 || info.Mode().Perm()&0002 != 0 {
		return false
	}
	got, known := owner(info)
	return known && (got == uid || got == 0)
}
func openValidatedExportParent(parent string, uid int) (*releaseDirectoryAnchor, error) {
	return openReleaseDirectory(parent, func(d *releaseDirectoryAnchor) bool { return exportDirectorySafe(d, uid) })
}
func safeExportParent(parent string, uid int) bool {
	d, err := openValidatedExportParent(parent, uid)
	if err != nil {
		return false
	}
	d.close()
	return true
}

// A stage directory is an object, not an absolute pathname. Its os.Root stays
// bound when any ancestor or this directory itself is moved or replaced.
type stageDirectory struct {
	root     *os.Root
	file     *os.File
	parent   *os.Root
	name     string
	identity os.FileInfo
}

func createStageDirectory(parent *os.Root, name string) (*stageDirectory, error) {
	file, err := parent.Open(".")
	if err != nil {
		return nil, refusal("stage parent unavailable")
	}
	info, statErr := file.Stat()
	file.Close()
	if statErr != nil || !info.IsDir() || info.Mode().Perm()&0002 != 0 && info.Mode()&os.ModeSticky == 0 {
		return nil, refusal("stage parent permissions are unsafe")
	}
	if err := parent.Mkdir(name, 0700); err != nil {
		return nil, err
	}
	d, err := openStageDirectory(parent, name)
	if err != nil {
		return nil, err
	}
	if err := nativeClearACL(d.file); err != nil || !nativeHasNoAllowACL(d.file) {
		d.close()
		return nil, refusal("stage directory ACLs could not be cleared")
	}
	return d, nil
}

func openStageDirectory(parent *os.Root, name string) (*stageDirectory, error) {
	directory, err := parent.Open(".")
	if err != nil {
		return nil, refusal("stage parent unavailable")
	}
	defer directory.Close()
	d, err := openReleaseDirectoryChild(parent, directory, name, acquireReleaseRoot)
	if err != nil {
		return nil, err
	}
	if d.identity.Mode().Perm()&0002 != 0 {
		d.close()
		return nil, refusal("stage directory permissions are unsafe")
	}
	return &stageDirectory{root: d.root, file: d.file, parent: parent, name: name, identity: d.identity}, nil
}

func (d *stageDirectory) close() { d.file.Close(); d.root.Close() }
func (d *stageDirectory) attached() bool {
	info, err := d.parent.Lstat(d.name)
	return err == nil && info.IsDir() && os.SameFile(info, d.identity)
}
func (d *stageDirectory) removeEmpty() error {
	if !d.attached() {
		return refusal("stage directory moved or was replaced")
	}
	// Directory-only removal refuses nonempty entries. An empty replacement
	// after this observation can still be removed: this is a named operation,
	// not an expected-inode primitive. No recursive cleanup or retry follows.
	parent, err := d.parent.Open(".")
	if err != nil {
		return err
	}
	defer parent.Close()
	return removeStageDirectory(parent, d.name)
}

type releaseStage struct {
	*stageDirectory
	label   string // diagnostic name only; never used for stage I/O or child cwd
	private bool
	dirs    map[string]*stageDirectory
	files   map[string]*os.File
	guard   func() error // export parent/payload observations; service stages use their own parent
}

func newReleaseStage(root *stageDirectory, label string) *releaseStage {
	return &releaseStage{stageDirectory: root, label: label, private: true, dirs: map[string]*stageDirectory{".": root}, files: map[string]*os.File{}}
}

func (s *releaseStage) check(ctx context.Context) error {
	if ctx.Err() != nil {
		return refusal("release preparation cancelled")
	}
	if s.guard != nil {
		if err := s.guard(); err != nil {
			return err
		}
	} else if !s.stageDirectory.attached() {
		return refusal("source stage identity changed")
	}
	for name, d := range s.dirs {
		if info, err := d.file.Stat(); err != nil || !info.IsDir() || info.Mode().Perm()&0002 != 0 || !releaseACLSafe(d.file, s.private) {
			return refusal("release directory permissions or ACLs are unsafe")
		}
		if name != "." && !d.attached() {
			return refusal("stage directory identity changed")
		}
	}
	for name := range s.files {
		f, err := s.open(name)
		if err != nil {
			return refusal("stage file identity changed")
		}
		f.Close()
	}
	return nil
}
func (s *releaseStage) makeStructure(legacy bool) error {
	names := []string{"bin"}
	if legacy {
		names = append(names, "tools", "tools/agent-artifacts")
	}
	for _, name := range names {
		parent, leaf := splitStageName(name)
		d, err := createStageDirectory(s.dirs[parent].root, leaf)
		if err != nil {
			return refusal("source stage directory creation failed")
		}
		s.dirs[name] = d
	}
	return nil
}
func splitStageName(name string) (string, string) {
	parent, leaf := filepath.Split(name)
	parent = strings.TrimSuffix(parent, "/")
	if parent == "" {
		parent = "."
	}
	return parent, leaf
}
func (s *releaseStage) create(name string, mode os.FileMode) (*os.File, error) {
	parent, leaf := splitStageName(name)
	d := s.dirs[parent]
	if d == nil || s.files[name] != nil {
		return nil, refusal("invalid or repeated stage file")
	}
	f, err := d.root.OpenFile(leaf, os.O_CREATE|os.O_EXCL|os.O_RDWR|stageOpenFlags(), mode)
	if err != nil {
		return nil, refusal("stage file creation failed")
	}
	if err := nativeClearACL(f); err != nil || !nativeHasNoAllowACL(f) {
		f.Close()
		_ = d.root.Remove(leaf)
		return nil, refusal("stage file ACLs could not be cleared")
	}
	s.files[name] = f
	return f, nil
}
func (s *releaseStage) write(name string, data []byte, mode os.FileMode) error {
	f, err := s.create(name, mode)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return refusal("stage file write failed")
	}
	if err := f.Chmod(mode); err != nil {
		return refusal("stage file mode failed")
	}
	if err := f.Sync(); err != nil {
		return refusal("stage file sync failed")
	}
	return nil
}
func (s *releaseStage) stat(name string) (os.FileInfo, error) {
	if d := s.dirs[name]; d != nil {
		return d.file.Stat()
	}
	parent, leaf := splitStageName(name)
	d := s.dirs[parent]
	if d == nil {
		return nil, os.ErrNotExist
	}
	return d.root.Lstat(leaf)
}
func releaseACLSafe(file *os.File, private bool) bool {
	if private {
		return nativeHasNoAllowACL(file)
	}
	return platform.FileHasNoWriteACL(file)
}

func (s *releaseStage) open(name string) (*os.File, error) {
	if d := s.dirs[name]; d != nil {
		f, err := d.root.Open(".")
		if err != nil {
			return nil, err
		}
		if info, statErr := f.Stat(); statErr != nil || !info.IsDir() || info.Mode().Perm()&0002 != 0 || !releaseACLSafe(f, s.private) {
			f.Close()
			return nil, refusal("release directory permissions or ACLs are unsafe")
		}
		return f, nil
	}
	parent, leaf := splitStageName(name)
	d, original := s.dirs[parent], s.files[name]
	if d == nil || original == nil {
		return nil, os.ErrNotExist
	}
	f, err := d.root.OpenFile(leaf, os.O_RDONLY|stageOpenFlags(), 0)
	if err != nil {
		return nil, err
	}
	got, err := f.Stat()
	expected, expectedErr := original.Stat()
	if err != nil || expectedErr != nil || !os.SameFile(got, expected) || !got.Mode().IsRegular() || got.Mode().Perm()&0002 != 0 || !releaseACLSafe(f, s.private) {
		f.Close()
		return nil, refusal("stage file identity, permissions or ACLs changed")
	}
	return f, nil
}
func (s *releaseStage) read(name string, limit int, uid int) ([]byte, error) {
	f, err := s.open(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	got, ok := owner(info)
	if !ok || got != uid || !info.Mode().IsRegular() || info.Size() > int64(limit) || info.Mode().Perm()&0022 != 0 {
		return nil, refusal("stage file is not a bounded trusted regular file")
	}
	b, err := io.ReadAll(io.NewSectionReader(f, 0, int64(limit)+1))
	if err != nil || len(b) > limit {
		return nil, refusal("stage file read failed or exceeded its bound")
	}
	return b, nil
}
func (s *releaseStage) checkDirectory(name string) bool {
	d := s.dirs[name]
	// The payload may already have been published. Its held root still binds
	// every operation; only its internal directory names must remain attached.
	if d == nil {
		return false
	}
	if info, err := d.file.Stat(); err != nil || !info.IsDir() || info.Mode().Perm()&0002 != 0 || !releaseACLSafe(d.file, s.private) {
		return false
	}
	if name == "." {
		return true
	}
	return d.attached()
}
func (s *releaseStage) command(ctx context.Context, o *Operator, name, command string) Result {
	return s.commandEnv(ctx, o, name, command, []string{})
}
func (s *releaseStage) commandEnv(ctx context.Context, o *Operator, name, command string, env []string) Result {
	if err := s.check(ctx); err != nil {
		return Result{Code: -1, Err: err}
	}
	f := s.files["bin/"+name]
	if f == nil || s.dirs["bin"] == nil {
		return Result{Code: -1, Err: errors.New("stage executable is missing")}
	}
	r := o.Host.Run(ctx, Command{Binary: filepath.Join(s.label, "bin", name), Args: []string{command}, Env: env, Dir: "/", Timeout: probeTimeout, Directory: s.dirs["bin"].file, Executable: f})
	if err := s.check(ctx); err != nil {
		return Result{Code: -1, Err: err}
	}
	return r
}
func (s *releaseStage) cleanup(published bool) error {
	if published {
		return nil
	}
	var failed bool
	// Observe each recorded entry before named removal through its held parent.
	// Unknown entries and observed mismatches are retained. A substitution after
	// observation is a retained contributor-boundary limitation, not prevented.
	for name, file := range s.files {
		parent, leaf := splitStageName(name)
		d := s.dirs[parent]
		got, err := d.root.Lstat(leaf)
		expected, e2 := file.Stat()
		if err != nil || e2 != nil || !got.Mode().IsRegular() || !os.SameFile(got, expected) {
			failed = true
			continue
		}
		if d.root.Remove(leaf) != nil {
			failed = true
		}
	}
	for _, name := range []string{"tools/agent-artifacts", "tools", "bin", "."} {
		if d := s.dirs[name]; d != nil {
			if d.removeEmpty() != nil {
				failed = true
			}
		}
	}
	if failed {
		return refusal("stage cleanup retained unknown or observed changed entries")
	}
	return nil
}
func (s *releaseStage) close() {
	for _, f := range s.files {
		f.Close()
	}
	for _, name := range []string{"tools/agent-artifacts", "tools", "bin", "."} {
		if d := s.dirs[name]; d != nil {
			d.close()
		}
	}
}

// Input binding is read-only. Benign symlinks in the bundle's ancestor path are
// resolved first; inside the bundle, fixed names are opened without following
// symlinks and closure validation rejects unexpected files and directories.
func (o *Operator) openReleaseInput(label string, files []string) (*releaseStage, func(), error) {
	return o.openReleaseInputMode(label, files, false)
}

func (o *Operator) openPrivateReleaseInput(label string, files []string) (*releaseStage, func(), error) {
	return o.openReleaseInputMode(label, files, true)
}

func (o *Operator) openReleaseInputMode(label string, files []string, private bool) (*releaseStage, func(), error) {
	resolved, ok := resolveDirectory(label)
	if !ok {
		return nil, nil, refusal("bundle directory is missing or unsafe")
	}
	boundParent, err := openReleaseDirectory(filepath.Dir(resolved), nil)
	if err != nil {
		return nil, nil, err
	}
	parent := boundParent.root
	d, err := openStageDirectory(parent, filepath.Base(resolved))
	if err != nil {
		boundParent.close()
		return nil, nil, err
	}
	if !releaseACLSafe(d.file, private) {
		d.close()
		boundParent.close()
		return nil, nil, refusal("release directory has unsafe ACL entries")
	}
	s := newReleaseStage(d, resolved)
	s.private = private
	close := func() { s.close(); boundParent.close() }
	observed := map[string]os.FileInfo{}
	s.guard = func() error {
		info, err := os.Lstat(resolved)
		if err != nil || !os.SameFile(info, s.identity) || info.Mode() != s.identity.Mode() || !info.ModTime().Equal(s.identity.ModTime()) || !d.attached() {
			return refusal("release input identity changed")
		}
		for name, original := range observed {
			current, err := s.files[name].Stat()
			if err != nil || current.Mode() != original.Mode() || current.Size() != original.Size() || !current.ModTime().Equal(original.ModTime()) {
				return refusal("release input metadata changed")
			}
		}
		return nil
	}
	dirs := []string{"bin"}
	bind := func(name string) error {
		p, leaf := splitStageName(name)
		dir := s.dirs[p]
		if dir == nil {
			return refusal("release input file is unsupported")
		}
		info, err := dir.root.Lstat(leaf)
		if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > binaryLimit || info.Mode().Perm()&0022 != 0 {
			return refusal("release input is not a bounded regular file")
		}
		if uid, ok := owner(info); !ok || uid != o.Host.Account.UID {
			return refusal("release input owner is unsafe")
		}
		file, err := dir.root.OpenFile(leaf, os.O_RDONLY|stageOpenFlags(), 0)
		if err != nil {
			return refusal("release input file unavailable")
		}
		opened, err := file.Stat()
		if err != nil || !sameTrustedFile(info, opened, o.Host.Account.UID) || !releaseACLSafe(file, private) {
			file.Close()
			return refusal("release input changed or permissions/ACLs are unsafe")
		}
		s.files[name] = file
		observed[name] = opened
		return nil
	}
	if files == nil {
		if err := bind("manifest.json"); err != nil {
			close()
			return nil, nil, err
		}
		data, err := s.read("manifest.json", manifestLimit, o.Host.Account.UID)
		var m Manifest
		if err != nil || strictJSON(data, &m) != nil {
			close()
			return nil, nil, refusal("release manifest is invalid")
		}
		// Only these fixed whole-layout names are opened. No manifest path
		// string is used as a filesystem capability.
		files = []string{"bin/aid", "bin/dashboard", "bin/aid-control", "bin/agent-artifacts"}
		if !m.nativeArtifacts() {
			dirs = append(dirs, "tools", "tools/agent-artifacts")
			files = []string{"bin/aid", "bin/dashboard", "bin/aid-control", "tools/agent-artifacts/agent-artifacts", "tools/agent-artifacts/agent_artifacts.py", "tools/agent-artifacts/report.html"}
		}
	}
	for _, name := range dirs {
		p, leaf := splitStageName(name)
		dir, err := openStageDirectory(s.dirs[p].root, leaf)
		if err != nil {
			close()
			return nil, nil, err
		}
		if !releaseACLSafe(dir.file, private) {
			dir.close()
			close()
			return nil, nil, refusal("release subdirectory has unsafe ACL entries")
		}
		s.dirs[name] = dir
	}
	for _, name := range files {
		if err := bind(name); err != nil {
			close()
			return nil, nil, err
		}
	}
	return s, close, nil
}

func (o *Operator) probeScratch(ctx context.Context) (*sourceBuildScratch, error) {
	return o.privateOperationChild(ctx, ".aid-probe-")
}

// A snapshot copies only bounded native binaries, rechecks the copied hashes
// and headers before any execution, and guards every probe against observed
// input drift. Source data and its public parent are never cleanup targets.
func (o *Operator) snapshotBinaries(ctx context.Context, input *releaseStage, files []ManifestFile) (*releaseStage, func() error, error) {
	if err := input.check(ctx); err != nil {
		return nil, nil, err
	}
	wrapper, err := o.probeScratch(ctx)
	if err != nil {
		return nil, nil, err
	}
	d, err := createStageDirectory(wrapper.root, "payload")
	if err != nil {
		wrapper.removeEmpty()
		wrapper.close()
		return nil, nil, err
	}
	// Preserve the caller's diagnostic binary label. Native execution uses the
	// private held directory and a fixed basename, never this display pathname.
	s := newReleaseStage(d, input.label)
	close := func() error {
		err := s.cleanup(false)
		s.close()
		cleanupCtx, cancel := context.WithTimeout(context.Background(), probeTimeout)
		defer cancel()
		if check := wrapper.check(cleanupCtx, o.Host.Account.UID); check != nil {
			err = check
		} else if e := wrapper.removeEmpty(); e != nil {
			err = e
		}
		wrapper.close()
		if err != nil {
			return refusal("private probe cleanup incomplete; unrecognized or observed changed entries retained")
		}
		return nil
	}
	fail := func(err error) (*releaseStage, func() error, error) {
		if cleanup := close(); cleanup != nil {
			err = refusal("%v; private probe cleanup incomplete", err)
		}
		return nil, nil, err
	}
	bin, err := createStageDirectory(s.root, "bin")
	if err != nil {
		return fail(err)
	}
	s.dirs["bin"] = bin
	s.guard = func() error {
		if err := input.check(ctx); err != nil {
			return err
		}
		if err := wrapper.check(ctx, o.Host.Account.UID); err != nil {
			return err
		}
		if !s.stageDirectory.attached() {
			return refusal("private probe payload identity changed")
		}
		return nil
	}
	for _, file := range files {
		if !strings.HasPrefix(file.Path, "bin/") {
			continue
		}
		name := strings.TrimPrefix(file.Path, "bin/")
		if !slices.Contains(nativeBinaries, name) {
			return fail(refusal("unsupported metadata binary"))
		}
		data, err := input.read(file.Path, binaryLimit, o.Host.Account.UID)
		if err != nil || int64(len(data)) != file.Size || sourceHash(data) != file.SHA256 {
			return fail(refusal("release binary changed before metadata copy"))
		}
		if err := s.write(file.Path, data, 0700); err != nil {
			return fail(err)
		}
		copied, err := s.read(file.Path, binaryLimit, o.Host.Account.UID)
		if err != nil || int64(len(copied)) != file.Size || sourceHash(copied) != file.SHA256 {
			return fail(refusal("private metadata copy checksum mismatch"))
		}
		if err := o.verifyNativeHeaderAccess(releaseAccess{stage: s}, name); err != nil {
			return fail(err)
		}
	}
	if err := s.check(ctx); err != nil {
		return fail(err)
	}
	return s, close, nil
}

// Keep installed v1's native/version boundary and legacy capability usage
// response. Manifest releases retain their full validation before capabilities.
// Both routes execute private copies and keep the input handles until done.
func (o *Operator) installedMetadata(ctx context.Context, spec Spec, names []string) (*releaseStage, func() error, error) {
	var paths []string
	for _, name := range names {
		paths = append(paths, "bin/"+name)
	}
	manifest := exists(filepath.Join(spec.Release, "manifest.json"))
	if manifest {
		paths = nil
	}
	input, closeInput, err := o.openPrivateReleaseInput(spec.Release, paths)
	if err != nil {
		return nil, nil, err
	}
	var files []ManifestFile
	if manifest {
		allowLegacy := filepath.Dir(spec.Release) == o.Host.Paths.Releases()
		m, err := o.verifyReleaseAccess(ctx, releaseAccess{stage: input, untrusted: true, dataOnly: true}, allowLegacy, true)
		if err != nil {
			closeInput()
			return nil, nil, err
		}
		if m.Revision[:12] != spec.Revision() {
			closeInput()
			return nil, nil, refusal("installed manifest revision differs from definition")
		}
		files = m.Files
	} else {
		if spec.Version != 1 {
			closeInput()
			return nil, nil, refusal("v2 release manifest is missing")
		}
		for _, name := range names {
			if err := o.verifyNativeHeaderAccess(releaseAccess{stage: input}, name); err != nil {
				closeInput()
				return nil, nil, err
			}
			data, err := input.read("bin/"+name, binaryLimit, o.Host.Account.UID)
			if err != nil {
				closeInput()
				return nil, nil, err
			}
			files = append(files, ManifestFile{Path: "bin/" + name, SHA256: sourceHash(data), Size: int64(len(data))})
		}
	}
	probes, closeProbes, err := o.snapshotBinaries(ctx, input, files)
	if err != nil {
		closeInput()
		return nil, nil, err
	}
	return probes, func() error { err := closeProbes(); closeInput(); return err }, nil
}

// Every view holds its input objects. Untrusted input is never executed by its
// source name: probes use copied, hash-checked native bytes in a private stage.
// The contributor-only source/export stage can use its existing held objects.
type releaseAccess struct {
	stage     *releaseStage
	untrusted bool
	probes    *releaseStage
	dataOnly  bool // installed capability negotiation performs its own version/usage probes
}

func (v releaseAccess) stat(name string) (os.FileInfo, error) {
	if v.stage != nil {
		return v.stage.stat(name)
	}
	return nil, refusal("release input is not anchored")
}
func (v releaseAccess) open(name string) (*os.File, error) {
	if v.stage != nil {
		return v.stage.open(name)
	}
	return nil, refusal("release input is not anchored")
}
func (v releaseAccess) read(name string, bound, uid int) ([]byte, error) {
	if v.stage != nil {
		return v.stage.read(name, bound, uid)
	}
	return nil, refusal("release input is not anchored")
}
func (v releaseAccess) directorySafe(name string) bool {
	if v.stage != nil {
		return v.stage.checkDirectory(name)
	}
	return false
}
func (v releaseAccess) command(ctx context.Context, o *Operator, name, command string) Result {
	if v.probes != nil {
		return v.probes.command(ctx, o, name, command)
	}
	if v.stage != nil && !v.untrusted {
		return v.stage.command(ctx, o, name, command)
	}
	return Result{Code: -1, Err: refusal("release metadata has no verified private probe stage")}
}
func (v releaseAccess) modulePath(name string) string {
	stage := v.stage
	if v.probes != nil {
		stage = v.probes
	}
	if stage != nil && (!v.untrusted || v.probes != nil) && stage.files["bin/"+name] != nil {
		return "/dev/fd/" + strconv.FormatUint(uint64(stage.files["bin/"+name].Fd()), 10)
	}
	return ""
}

// Immutable proof and Go module metadata must agree in every payload binary.
// Neither a local module replacement nor a nonempty engine string is proof.
func (o *Operator) verifyPayloadMetadataAccess(ctx context.Context, view releaseAccess, name string, m Manifest) error {
	if o.Host.BuildModules == nil || view.modulePath(name) == "" {
		return refusal("built module evidence is unavailable")
	}
	modules, err := o.Host.BuildModules(view.modulePath(name))
	if check := view.stage.check(ctx); check != nil {
		return check
	}
	if name == "agent-artifacts" {
		// BuildModules verifies the pinned Go and AID main-module identity.
		// This standalone binary deliberately has no catalogue capabilities.
		if err != nil || modules == nil {
			return refusal("Artifacts built module evidence is unavailable or invalid")
		}
		return nil
	}
	if err != nil || modules[validatorModule] != validatorVersion {
		return refusal("built schema validator module differs from the reviewed pin")
	}
	r := view.command(ctx, o, name, "provenance")
	var proof buildinfo.CatalogueInfo
	if !success(r) || r.Stderr != "" || strictJSON([]byte(r.Stdout), &proof) != nil || !proof.Available || proof.Schema != "aid.catalogue-provenance/1" || !validCatalogueProvenance(proof.Engine()) || proof.Engine() != m.Provenance.CatalogueEngine || proof.SchemaValidator != m.Provenance.SchemaValidator {
		return refusal("bundle immutable catalogue provenance mismatch")
	}
	caps, err := parsePayloadCapabilities(view.command(ctx, o, name, "capabilities"), name, m.Revision[:12])
	if err != nil || !slices.Equal(caps.DefinitionVersions, m.Capabilities.DefinitionVersions) || !slices.Equal(caps.CatalogueModes, m.Capabilities.CatalogueModes) {
		return refusal("bundle capability manifest differs from binary")
	}
	return nil
}

func parsePayloadCapabilities(r Result, name, revision string) (Capabilities, error) {
	var caps Capabilities
	if !success(r) || r.Stderr != "" || strictJSON([]byte(r.Stdout), &caps) != nil || caps.Schema != "aid.capabilities/1" || caps.Binary != name || caps.Revision == nil || *caps.Revision != revision || !caps.OptionalTailscale || !validCapabilities(caps) {
		return caps, refusal("invalid release capability response")
	}
	return caps, nil
}

func selectedVersions(versions []int, modes []string) bool {
	return (slices.Equal(versions, []int{1, 2, 3}) || slices.Equal(versions, []int{1, 2, 3, 4})) &&
		slices.Equal(modes, []string{"none", "external", "bundled"})
}

func validCapabilities(c Capabilities) bool {
	if slices.Contains(c.DefinitionVersions, 3) || slices.Contains(c.DefinitionVersions, 4) {
		return selectedVersions(c.DefinitionVersions, c.CatalogueModes)
	}
	for i, v := range c.DefinitionVersions {
		if v < 1 || v > 2 || slices.Contains(c.DefinitionVersions[:i], v) {
			return false
		}
	}
	for i, v := range c.CatalogueModes {
		if (v != "none" && v != "external" && v != "bundled") || slices.Contains(c.CatalogueModes[:i], v) {
			return false
		}
	}
	return len(c.DefinitionVersions) != 0 && len(c.CatalogueModes) != 0
}
