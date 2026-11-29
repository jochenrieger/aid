package setupstore

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jochenrieger/aid/internal/pathmatch"
)

// Root refusals (RootRefusal) in the contract's order.
const (
	RefusePathInvalid       = "path-invalid"
	RefuseMissing           = "missing"
	RefuseNotDirectory      = "not-directory"
	RefuseSymlinkComponent  = "symlink-component"
	RefuseNotOwned          = "not-owned"
	RefuseWritableByOthers  = "writable-by-others"
	RefuseNotLocal          = "not-local"
	RefuseForbiddenLocation = "forbidden-location"
	RefuseUnreadable        = "unreadable"
	// RefuseAIDOwned is the catalogue refusal for AID's own directories.
	RefuseAIDOwned = "aid-owned"
)

// RootRefusals and CatalogueRefusals are the closed sets of the two checks.
var (
	RootRefusals      = []string{RefusePathInvalid, RefuseMissing, RefuseNotDirectory, RefuseSymlinkComponent, RefuseNotOwned, RefuseWritableByOthers, RefuseNotLocal, RefuseForbiddenLocation, RefuseUnreadable}
	CatalogueRefusals = []string{RefusePathInvalid, RefuseMissing, RefuseNotDirectory, RefuseSymlinkComponent, RefuseNotOwned, RefuseWritableByOthers, RefuseNotLocal, RefuseAIDOwned, RefuseUnreadable}
)

// Candidate omissions and refusals. A candidate refusal also uses
// RefuseMissing and RefuseUnreadable.
const (
	OmitSymlink      = "symlink"
	OmitNotDirectory = "not-directory"
	OmitNotOwned     = "not-owned"
	OmitMountPoint   = "mount-point"
	OmitUnreadable   = "unreadable"
)

// CandidateReasons is the closed set of omission and candidate refusal reasons.
var CandidateReasons = []string{OmitSymlink, OmitNotDirectory, OmitNotOwned, OmitMountPoint, OmitUnreadable, RefuseMissing}

// The errors a Platform reports for a path it could not prove.
var (
	ErrMissing      = errors.New("missing")
	ErrNotDirectory = errors.New("not-directory")
	ErrSymlink      = errors.New("symlink-component")
	ErrUnreadable   = errors.New("unreadable")
	ErrUnsupported  = errors.New("unsupported")
	// ErrChanged is a directory whose identity is not the expected one, or
	// that changed while it was read.
	ErrChanged = errors.New("changed")
)

// Proof is what the platform read of one directory through a no-follow
// handle, revalidated against the path after the open.
type Proof struct {
	Device uint64
	Inode  uint64
	Birth  time.Time
	UID    uint32
	// Perm holds the permission bits.
	Perm uint32
	// Local is MNT_LOCAL on a supported directory filesystem (apfs, hfs).
	Local bool
}

// Evidence is the stored identity of the proof.
func (p Proof) Evidence() Evidence {
	return Evidence{Device: p.Device, Inode: p.Inode, Birth: birthText(p.Birth)}
}

// ChildKind is what lstat showed of a directory entry.
type ChildKind int

const (
	ChildDirectory ChildKind = iota
	ChildLink
	ChildOther
)

// Child is one entry of a listed directory, inspected without following it.
// Unreadable is a directory that could not be opened. Git and ProjectYML are
// lstat markers below it: a .git entry, a regular PROJECT.yml.
type Child struct {
	Name       string
	Kind       ChildKind
	UID        uint32
	Device     uint64
	Inode      uint64
	Birth      time.Time
	Unreadable bool
	Git        bool
	ProjectYML bool
}

// Platform is the filesystem seam. Default tests inject a synthetic one; the
// darwin implementation reads through no-follow handles and starts nothing.
type Platform interface {
	// UID is the verified current user ID.
	UID() uint32
	// Home is that user's home directory from the user database, never $HOME.
	Home() (string, error)
	// Inspect proves the directory at a clean absolute path: no component may
	// be a link, the final one must be a directory.
	Inspect(path string) (Proof, error)
	// List reads at most limit names of the directory at path, which must
	// still carry the expected evidence, and inspects each entry without
	// following it. more reports names beyond the limit.
	List(path string, expect Evidence, limit int) (children []Child, more bool, err error)
	// InspectMarkers proves the directory as Inspect does and lstats .git
	// and PROJECT.yml through the same held directory. No content is read.
	InspectMarkers(path string) (proof Proof, git, projectYML bool, err error)
}

// Policy names the locations the checks refuse besides the fixed system ones.
type Policy struct {
	// StateDirectory and RuntimeDirectory are AID's own directories.
	StateDirectory   string
	RuntimeDirectory string
	// TempDirectory is the user's temp directory.
	TempDirectory string
}

// systemLocations are refused as roots together with everything below them.
var systemLocations = []string{"/System", "/Library", "/Applications", "/usr", "/bin", "/sbin", "/etc", "/var", "/private", "/opt", "/tmp"}

// below reports path equal to base or inside it.
func below(path, base string) bool {
	return pathmatch.Contains(base, path)
}

// expandPath applies the one supported shorthand and the shape rules shared
// by root and catalogue input. It never consults a shell or $HOME.
func expandPath(input string, platform Platform) (string, bool) {
	if input == "" || len(input) > MaxPathInputBytes || !utf8.ValidString(input) || strings.ContainsRune(input, 0) {
		return "", false
	}
	path := input
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, err := platform.Home()
		if err != nil || !filepath.IsAbs(home) {
			return "", false
		}
		path = home + path[1:]
	} else if strings.HasPrefix(path, "~") {
		return "", false
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || len(path) > MaxPathInputBytes {
		return "", false
	}
	return path, true
}

// forbiddenRoot is the location rule of a workspace root. It is decided on
// the canonical text alone, before anything is read.
func forbiddenRoot(path, home string, policy Policy) bool {
	if path == "/" || pathmatch.Equal(path, "/Volumes") || below(home, path) || below(path, filepath.Join(home, "Library")) {
		return true
	}
	for _, location := range append([]string{policy.StateDirectory, policy.RuntimeDirectory, policy.TempDirectory}, systemLocations...) {
		if location != "" && below(path, location) {
			return true
		}
	}
	return false
}

type dirKey struct {
	device uint64
	inode  uint64
}

func ancestorIdentities(path string, platform Platform) map[dirKey]bool {
	seen := make(map[dirKey]bool)
	pathmatch.AnyAncestor(path, func(p string) bool {
		if got, err := platform.Inspect(p); err == nil && got.Inode != 0 {
			seen[dirKey{device: got.Device, inode: got.Inode}] = true
		}
		return false
	})
	return seen
}

func hasIdentity(ancestors map[dirKey]bool, base string, platform Platform) bool {
	if base == "" {
		return false
	}
	want, err := platform.Inspect(base)
	return err == nil && want.Inode != 0 && ancestors[dirKey{device: want.Device, inode: want.Inode}]
}

// belowIdentity supplements lexical exclusion using the injected filesystem.
func belowIdentity(path, base string, platform Platform) bool {
	if base == "" {
		return false
	}
	want, err := platform.Inspect(base)
	if err != nil || want.Inode == 0 {
		return false
	}
	return pathmatch.AnyAncestor(path, func(p string) bool {
		got, err := platform.Inspect(p)
		return err == nil && got.Device == want.Device && got.Inode == want.Inode
	})
}

// inspectionRefusal names a failed proof.
func inspectionRefusal(err error) string {
	switch {
	case errors.Is(err, ErrMissing):
		return RefuseMissing
	case errors.Is(err, ErrNotDirectory):
		return RefuseNotDirectory
	case errors.Is(err, ErrSymlink):
		return RefuseSymlinkComponent
	case errors.Is(err, ErrUnsupported):
		return RefuseNotLocal
	}
	return RefuseUnreadable
}

// proofRefusal judges an inspected directory's owner, mode and filesystem.
func proofRefusal(proof Proof, uid uint32) string {
	switch {
	case proof.UID != uid:
		return RefuseNotOwned
	case proof.Perm&0o022 != 0:
		return RefuseWritableByOthers
	case !proof.Local:
		return RefuseNotLocal
	}
	return ""
}

// CheckRoot validates a workspace root input. canonical is empty only for
// path-invalid; refusal is empty for a usable root.
func CheckRoot(input string, platform Platform, policy Policy) (canonical string, proof Proof, refusal string) {
	path, ok := expandPath(input, platform)
	if !ok {
		return "", Proof{}, RefusePathInvalid
	}
	home, err := platform.Home()
	if err != nil {
		return path, Proof{}, inspectionRefusal(err)
	}
	if forbiddenRoot(path, home, policy) {
		return path, Proof{}, RefuseForbiddenLocation
	}
	proof, err = platform.Inspect(path)
	if err != nil {
		return path, Proof{}, inspectionRefusal(err)
	}
	if refusal = proofRefusal(proof, platform.UID()); refusal != "" {
		return path, Proof{}, refusal
	}
	ancestors := ancestorIdentities(path, platform)
	for _, location := range append([]string{filepath.Join(home, "Library"), policy.StateDirectory, policy.RuntimeDirectory, policy.TempDirectory}, systemLocations...) {
		if hasIdentity(ancestors, location, platform) {
			return path, Proof{}, RefuseForbiddenLocation
		}
	}
	if belowIdentity(home, path, platform) || (proof.Inode != 0 && hasIdentity(map[dirKey]bool{{device: proof.Device, inode: proof.Inode}: true}, "/Volumes", platform)) {
		return path, Proof{}, RefuseForbiddenLocation
	}
	return path, proof, ""
}

// CheckCatalogue validates an external catalogue state directory. ~/Library
// is allowed; AID's own state and runtime directories are not.
func CheckCatalogue(input string, platform Platform, policy Policy) (canonical string, proof Proof, refusal string) {
	path, ok := expandPath(input, platform)
	if !ok {
		return "", Proof{}, RefusePathInvalid
	}
	if below(path, policy.StateDirectory) || below(path, policy.RuntimeDirectory) {
		return path, Proof{}, RefuseAIDOwned
	}
	proof, err := platform.Inspect(path)
	if err != nil {
		return path, Proof{}, inspectionRefusal(err)
	}
	if refusal = proofRefusal(proof, platform.UID()); refusal != "" {
		return path, Proof{}, refusal
	}
	if belowIdentity(path, policy.StateDirectory, platform) || belowIdentity(path, policy.RuntimeDirectory, platform) {
		return path, Proof{}, RefuseAIDOwned
	}
	return path, proof, ""
}

// RelativePath splits an exact entry below a root: at most 16 components and
// 1,024 bytes, no empty, "." or ".." component.
func RelativePath(relative string) ([]string, bool) {
	if relative == "" || len(relative) > MaxPathInputBytes || strings.ContainsRune(relative, 0) || strings.HasPrefix(relative, "/") {
		return nil, false
	}
	parts := strings.Split(relative, "/")
	if len(parts) > 16 {
		return nil, false
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return nil, false
		}
	}
	return parts, true
}

// Display shows a name with every byte outside valid UTF-8 as \xNN.
func Display(name string) string {
	if utf8.ValidString(name) {
		return name
	}
	var out strings.Builder
	for len(name) > 0 {
		r, size := utf8.DecodeRuneInString(name)
		if r == utf8.RuneError && size <= 1 {
			fmt.Fprintf(&out, `\x%02X`, name[0])
			name = name[1:]
			continue
		}
		out.WriteString(name[:size])
		name = name[size:]
	}
	return out.String()
}

// childRefusal judges one listed entry as a candidate below a parent on
// device: links, other types, other owners, other devices and unreadable
// directories are not candidates.
func childRefusal(child Child, uid uint32, device uint64) string {
	switch {
	case child.Kind == ChildLink:
		return OmitSymlink
	case child.Kind != ChildDirectory:
		return OmitNotDirectory
	case child.UID != uid:
		return OmitNotOwned
	case child.Device != device:
		return OmitMountPoint
	case child.Unreadable:
		return OmitUnreadable
	}
	return ""
}

// candidateRefusal judges a proved directory as a component below a root.
func candidateRefusal(proof Proof, uid uint32, device uint64) string {
	switch {
	case proof.UID != uid:
		return OmitNotOwned
	case proof.Device != device:
		return OmitMountPoint
	}
	return ""
}

// unsupportedPlatform proves nothing. It serves fixture mode and platforms
// without directory identity evidence.
type unsupportedPlatform struct{}

// Unsupported is the Platform that reads nothing and refuses every proof.
func Unsupported() Platform { return unsupportedPlatform{} }

func (unsupportedPlatform) UID() uint32                   { return 0 }
func (unsupportedPlatform) Home() (string, error)         { return "", ErrUnsupported }
func (unsupportedPlatform) Inspect(string) (Proof, error) { return Proof{}, ErrUnsupported }
func (unsupportedPlatform) List(string, Evidence, int) ([]Child, bool, error) {
	return nil, false, ErrUnsupported
}
func (unsupportedPlatform) InspectMarkers(string) (Proof, bool, bool, error) {
	return Proof{}, false, false, ErrUnsupported
}
