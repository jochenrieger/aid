package work

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jochenrieger/aid/internal/platform"
	"github.com/jochenrieger/aid/internal/setupstore"
)

const projectionName = "directory.json"

// thumbnailEntries bounds the one listing of the thumbnails directory. It is
// the number of names the catalogue service itself considers.
const thumbnailEntries = 1024

var errUnsafe = errors.New("projection-unsafe")
var errTooLarge = errors.New("projection-size-limit")
var errUnsupported = errors.New("work-platform-unsupported")

// thumbnailName is the name pattern the catalogue service accepts for covers.
var thumbnailName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,79}\.(png|jpg|jpeg|webp)$`)

// ValidThumbnailName reports whether name matches the cover filename pattern.
func ValidThumbnailName(name string) bool {
	return thumbnailName.MatchString(name)
}

func ownedDirectory(info os.FileInfo) bool {
	return info.IsDir() && info.Mode()&os.ModeSymlink == 0 && owned(info) && info.Mode().Perm()&0022 == 0
}
func privateFile(info os.FileInfo) bool {
	return info.Mode().IsRegular() && owned(info) && info.Mode().Perm()&0077 == 0
}

// inspectPath checks that every ancestor is a real directory and that the
// configured directory belongs to this user without group or world write.
func inspectPath(directory string) (os.FileInfo, error) {
	current := filepath.VolumeName(directory) + string(filepath.Separator)
	info, err := os.Lstat(current)
	for _, part := range strings.Split(strings.TrimPrefix(directory, current), string(filepath.Separator)) {
		if err != nil {
			return nil, err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil, errUnsafe
		}
		if part == "" {
			continue
		}
		current = filepath.Join(current, part)
		info, err = os.Lstat(current)
	}
	if err != nil {
		return nil, err
	}
	if !ownedDirectory(info) {
		return nil, errUnsafe
	}
	return info, nil
}

// rootFrom holds an opened directory as a root. os.Root has no constructor
// from a descriptor and its own opens of a final name neither require a
// directory nor avoid blocking, so a FIFO put in a directory's place would
// stall them. The directory is therefore opened first, as a directory and
// without blocking, and the root is opened through that descriptor's own
// name, which can only lead to the held directory. Both must be the inspected
// directory.
func rootFrom(directory *os.File, expected os.FileInfo) (*os.Root, error) {
	held, err := directory.Stat()
	if err != nil || !ownedDirectory(held) || !os.SameFile(held, expected) {
		return nil, errUnsafe
	}
	root, err := os.OpenRoot(descriptorPath(directory))
	if err != nil {
		return nil, errUnsafe
	}
	opened, err := root.Stat(".")
	if err != nil || !ownedDirectory(opened) || !os.SameFile(opened, held) {
		root.Close()
		return nil, errUnsafe
	}
	return root, nil
}

// openCatalogue holds the configured directory as a root. The final name is
// opened without following a link; an ancestor replaced by a link meanwhile
// is caught by inspecting the path again after the open. Every later read
// goes through the root, so it stays below the directory that was checked.
func openCatalogue(directory string, hook func(string)) (*os.Root, error) {
	if !supported {
		return nil, errUnsupported
	}
	if !filepath.IsAbs(directory) || filepath.Clean(directory) != directory {
		return nil, errUnsafe
	}
	info, err := inspectPath(directory)
	if err != nil {
		return nil, err
	}
	hook("root")
	held, err := openDirectory(directory)
	if err != nil {
		return nil, err
	}
	defer held.Close()
	root, err := rootFrom(held, info)
	if err != nil {
		return nil, err
	}
	if current, err := inspectPath(directory); err != nil || !os.SameFile(current, info) {
		root.Close()
		return nil, errUnsafe
	}
	return root, nil
}

// errRegistration means a read could not prove its frozen catalogue
// directory. Its caller latches this refusal, independently of worker timing.
var errRegistration = errors.New("catalogue-registration-unavailable")

// catalogueRoot retains the native birth-identity proof alongside the actual
// os.Root used for every read. Keeping the proof descriptor open prevents
// inode reuse between proof and os.Root's device/inode comparison. There is
// no path reopen for the projection or thumbnail after this comparison.
type catalogueRoot struct {
	*os.Root
	proof     platform.CatalogueDirectory
	reader    platform.DirectoryReader
	directory string
	evidence  setupstore.Evidence
}

func (r *catalogueRoot) Close() {
	r.Root.Close()
	if r.proof != nil {
		r.proof.Close()
	}
}
func proofMatches(i platform.DirectoryIdentity, e setupstore.Evidence) bool {
	return i.Device == e.Device && i.Inode == e.Inode && i.Birth.UTC().Format(time.RFC3339Nano) == e.Birth &&
		e.Device != 0 && e.Inode != 0 && !i.Birth.IsZero() && i.Local && i.UID == uint32(os.Getuid()) && i.Perm&0022 == 0
}
func registeredProof(reader platform.DirectoryReader, directory string, evidence setupstore.Evidence) (platform.CatalogueDirectory, error) {
	d, o := reader.OpenRoot(context.Background(), directory)
	if o != platform.Found || d == nil {
		if d != nil {
			d.Close()
		}
		return nil, errRegistration
	}
	h, ok := d.(platform.CatalogueDirectory)
	if !ok {
		d.Close()
		return nil, errRegistration
	}
	i, o := h.Identity()
	if o != platform.Found || !proofMatches(i, evidence) {
		h.Close()
		return nil, errRegistration
	}
	return h, nil
}
func openWorkCatalogue(config Config, bundled bool) (*catalogueRoot, error) {
	if !supported {
		return nil, errUnsupported
	}
	if !filepath.IsAbs(config.Directory) || filepath.Clean(config.Directory) != config.Directory || len(config.Directory) > setupstore.MaxPathInputBytes || !utf8.ValidString(config.Directory) || strings.ContainsAny(config.Directory, "\x00\r\n") {
		return nil, errUnsafe
	}
	if bundled && config.CatalogueEvidence == nil {
		return nil, errRegistration
	}
	reader := config.DirectoryReader
	if reader == nil {
		reader, _ = platform.SystemDirectoryReader()
	}
	if reader == nil {
		return nil, errUnsupported
	}
	evidence := config.CatalogueEvidence
	var proof platform.CatalogueDirectory
	if evidence == nil {
		d, outcome := reader.OpenRoot(context.Background(), config.Directory)
		if outcome != platform.Found || d == nil {
			if d != nil {
				d.Close()
			}
			if outcome == platform.Gone {
				return nil, fs.ErrNotExist
			}
			return nil, errRegistration
		}
		h, ok := d.(platform.CatalogueDirectory)
		if !ok {
			d.Close()
			return nil, errRegistration
		}
		i, outcome := h.Identity()
		e := setupstore.Evidence{Device: i.Device, Inode: i.Inode, Birth: i.Birth.UTC().Format(time.RFC3339Nano)}
		if outcome != platform.Found || !proofMatches(i, e) {
			h.Close()
			return nil, errRegistration
		}
		// Keep the very descriptor that supplied the frozen evidence. Do not close
		// it and reacquire a potentially different incarnation between capture/read.
		proof = h
		evidence = &e
	} else {
		var err error
		proof, err = registeredProof(reader, config.Directory, *evidence)
		if err != nil {
			return nil, err
		}
	}
	config.hook("registered")
	root, err := openCatalogue(config.Directory, config.hook)
	if err != nil {
		proof.Close()
		return nil, errRegistration
	}
	r := &catalogueRoot{Root: root, proof: proof, reader: reader, directory: config.Directory, evidence: *evidence}
	config.hook("root-opened")
	if r.verify() != nil {
		r.Close()
		return nil, errRegistration
	}
	return r, nil
}

// verify checks the held proof, the actual read descriptor and the current
// no-follow path. Called before and after reads, and on cached-result reuse.
// A post-read mismatch refuses the new bytes before they enter the cache.
func (r *catalogueRoot) verify() error {
	if r.proof == nil {
		return nil
	}
	i, o := r.proof.Identity()
	if o != platform.Found || !proofMatches(i, r.evidence) {
		return errRegistration
	}
	actual, err := r.Root.Stat(".")
	if err != nil || !ownedDirectory(actual) || !sameDirectoryIdentity(actual, i) {
		return errRegistration
	}
	current, err := registeredProof(r.reader, r.directory, r.evidence)
	if err != nil {
		return errRegistration
	}
	current.Close()
	return nil
}

// inspectFile reports a private regular file of this user below root without
// opening it.
func inspectFile(root *os.Root, name string, limit int64) (os.FileInfo, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !privateFile(info) {
		return nil, errUnsafe
	}
	if info.Size() > limit {
		return nil, errTooLarge
	}
	return info, nil
}

// readFile reads the inspected file through the root. The open cannot block
// on a FIFO. A root resolves a link in the final name inside itself whatever
// flag is passed, so the flags alone refuse no link: the descriptor must be
// the inspected file, and after the open the name must still be that file
// itself and not a link to it. The bytes always come from the inspected
// private file below the held directory.
func readFile(root *os.Root, name string, limit int64, expected os.FileInfo) ([]byte, error) {
	file, err := root.OpenFile(name, os.O_RDONLY|fileFlags, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !privateFile(info) || !os.SameFile(info, expected) {
		return nil, errUnsafe
	}
	if current, err := root.Lstat(name); err != nil || !privateFile(current) || !os.SameFile(current, info) {
		return nil, errUnsafe
	}
	if info.Size() > limit {
		return nil, errTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errTooLarge
	}
	return data, nil
}

var signatures = map[string]struct {
	contentType string
	matches     func([]byte) bool
}{
	"png":  {"image/png", func(head []byte) bool { return bytes.HasPrefix(head, []byte("\x89PNG\r\n\x1a\n")) }},
	"jpg":  {"image/jpeg", func(head []byte) bool { return bytes.HasPrefix(head, []byte{0xff, 0xd8, 0xff}) }},
	"jpeg": {"image/jpeg", func(head []byte) bool { return bytes.HasPrefix(head, []byte{0xff, 0xd8, 0xff}) }},
	"webp": {"image/webp", func(head []byte) bool {
		return len(head) >= 12 && string(head[:4]) == "RIFF" && string(head[8:12]) == "WEBP"
	}},
}

// openChild holds a directory below root. It is opened as a directory and
// without blocking, must be the inspected directory, and afterwards its name
// must still be that directory itself and not a link to it.
func openChild(root *os.Root, name string, hook func(string)) (*os.Root, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !ownedDirectory(info) {
		return nil, errUnsafe
	}
	hook(name)
	held, err := root.OpenFile(name, os.O_RDONLY|directoryFlags, 0)
	if err != nil {
		return nil, err
	}
	defer held.Close()
	child, err := rootFrom(held, info)
	if err != nil {
		return nil, err
	}
	if current, err := root.Lstat(name); err != nil || !ownedDirectory(current) || !os.SameFile(current, info) {
		child.Close()
		return nil, errUnsafe
	}
	return child, nil
}

// readThumbnail reads one cover by its exact listed name from
// service/thumbnails below the held root. The listing guards a
// case-insensitive volume, which would open Cover.png for cover.png.
func readThumbnail(root *os.Root, name string, hook func(string)) ([]byte, string, error) {
	service, err := openChild(root, "service", hook)
	if err != nil {
		return nil, "", err
	}
	defer service.Close()
	thumbnails, err := openChild(service, "thumbnails", hook)
	if err != nil {
		return nil, "", err
	}
	defer thumbnails.Close()
	listing, err := thumbnails.Open(".")
	if err != nil {
		return nil, "", err
	}
	names, err := listing.Readdirnames(thumbnailEntries + 1)
	listing.Close()
	if err != nil && err != io.EOF {
		return nil, "", err
	}
	if len(names) > thumbnailEntries || !slices.Contains(names, name) {
		return nil, "", errUnsafe
	}
	info, err := inspectFile(thumbnails, name, ThumbnailLimit)
	if err != nil {
		return nil, "", err
	}
	hook("thumbnail")
	data, err := readFile(thumbnails, name, ThumbnailLimit, info)
	if err != nil {
		return nil, "", err
	}
	signature := signatures[name[strings.LastIndexByte(name, '.')+1:]]
	if len(data) == 0 || !signature.matches(data) {
		return nil, "", errUnsafe
	}
	return data, signature.contentType, nil
}
