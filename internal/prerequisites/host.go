package prerequisites

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/jochenrieger/aid/internal/production"
)

// Host is everything a check may read. Tests inject a synthetic host; the
// system host performs the real reads.
type Host interface {
	Platform() (goos, goarch string)
	MacOSVersion() (string, error)
	// Account comes from the user database, never from $HOME.
	Account() (Account, error)
	// Getenv is consulted only for PATH and AID_GO.
	Getenv(name string) string
	Lstat(path string) (Entry, error)
	// PrivateMetadata inspects the leaf without following links or reading data.
	// It rejects ACL grants on a held descriptor.
	PrivateMetadata(path string) (Entry, error)
	Stat(path string) (Entry, error)
	Readlink(path string) (string, error)
	// ReadDefinition returns the effective arguments, including AIDArguments for v4.
	ReadDefinition(path string) ([]string, error)
	// Probe runs one fixed version probe of an absolute executable and returns
	// the first line of its standard output.
	Probe(ctx context.Context, executable string, args ...string) (string, error)
}

type Account struct {
	UID  int
	Home string
}

type EntryKind int

const (
	Other EntryKind = iota
	Regular
	Directory
	Symlink
)

type Entry struct {
	Kind        EntryKind
	Perm        fs.FileMode
	SpecialMode bool
	Owner       uint32
	OwnerKnown  bool
	Size        int64
}

var (
	ErrProbeTimeout = errors.New("probe-timeout")
	ErrProbeFailed  = errors.New("probe-failed")
	errFileInvalid  = errors.New("file-invalid")
)

const (
	probeTimeout = 5 * time.Second
	probeOutput  = 4096
	probeLine    = 256
	plistLimit   = production.DefinitionLimit
)

// System is the real host.
type System struct {
	// systemVersion is the file MacOSVersion reads; tests replace it.
	systemVersion string
	timeout       time.Duration
}

func NewSystem() *System {
	return &System{systemVersion: "/System/Library/CoreServices/SystemVersion.plist", timeout: probeTimeout}
}

func (*System) Platform() (string, string) { return runtime.GOOS, runtime.GOARCH }

var productVersion = regexp.MustCompile(`^\d{1,3}(?:\.\d{1,3}){0,2}$`)

func (s *System) MacOSVersion() (string, error) {
	data, err := readBounded(s.systemVersion)
	if err != nil {
		return "", err
	}
	value, err := production.PlistString(data, "ProductVersion")
	if err != nil || !productVersion.MatchString(value) {
		return "", errFileInvalid
	}
	return value, nil
}

func (*System) Account() (Account, error) {
	uid := os.Getuid()
	if uid < 0 {
		return Account{}, ErrUnsupported
	}
	entry, err := user.LookupId(strconv.Itoa(uid))
	if err != nil {
		return Account{}, ErrUnsupported
	}
	return Account{UID: uid, Home: entry.HomeDir}, nil
}

func (*System) Getenv(name string) string { return os.Getenv(name) }

func (*System) Lstat(path string) (Entry, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return Entry{}, err
	}
	return entryOf(info), nil
}

func (*System) Stat(path string) (Entry, error) {
	info, err := os.Stat(path)
	if err != nil {
		return Entry{}, err
	}
	return entryOf(info), nil
}

func (*System) Readlink(path string) (string, error) { return os.Readlink(path) }

func (*System) ReadDefinition(path string) ([]string, error) {
	data, err := readBounded(path)
	if err != nil {
		return nil, err
	}
	args, err := production.DefinitionArguments(data)
	if err != nil {
		return nil, errFileInvalid
	}
	return args, nil
}

// Probe runs without a shell, in /, with a fixed minimal environment and no
// input. Standard error is discarded; standard output is bounded and only its
// first line is returned for parsing, never for display.
func (s *System) Probe(ctx context.Context, executable string, args ...string) (string, error) {
	if !filepath.IsAbs(executable) || filepath.Clean(executable) != executable {
		return "", ErrProbeFailed
	}
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	command := exec.CommandContext(ctx, executable, args...)
	command.Dir = "/"
	command.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LANG=C", "GOTOOLCHAIN=local"}
	output := &boundedBuffer{limit: probeOutput}
	command.Stdout = output
	command.WaitDelay = time.Second
	err := command.Run()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "", ErrProbeTimeout
	}
	if ctx.Err() != nil {
		return "", ErrProbeFailed
	}
	if err != nil {
		return "", ErrProbeFailed
	}
	line, _, _ := strings.Cut(output.buffer.String(), "\n")
	line = strings.TrimSpace(line)
	if len(line) > probeLine {
		line = line[:probeLine]
	}
	return line, nil
}

// boundedBuffer is a plain Writer on purpose: an embedded bytes.Buffer would
// expose ReadFrom, which io.Copy prefers and which ignores the limit.
type boundedBuffer struct {
	buffer bytes.Buffer
	limit  int
}

// Write keeps the first limit bytes and accepts the rest unseen, so a talkative
// child never blocks.
func (b *boundedBuffer) Write(p []byte) (int, error) {
	if room := b.limit - b.buffer.Len(); room > 0 {
		b.buffer.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func entryOf(info fs.FileInfo) Entry {
	entry := Entry{
		Perm:        info.Mode().Perm(),
		SpecialMode: info.Mode()&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0,
		Size:        info.Size(),
	}
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		entry.Kind = Symlink
	case info.IsDir():
		entry.Kind = Directory
	case info.Mode().IsRegular():
		entry.Kind = Regular
	}
	if uid, ok := production.FileOwner(info); ok && uid >= 0 {
		entry.Owner, entry.OwnerKnown = uint32(uid), true
	}
	return entry
}

// readBounded reads one small regular file that is not a link, and checks
// that the opened file is the one inspected.
func readBounded(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > plistLimit {
		return nil, errFileInvalid
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, errFileInvalid
	}
	data, err := io.ReadAll(io.LimitReader(file, plistLimit+1))
	if err != nil || len(data) > plistLimit {
		return nil, errFileInvalid
	}
	return data, nil
}

// Synthetic is an in-memory host for tests of the registry, the guide and the
// CLI. Entries are keyed by path; Stat follows Links one level. Probes answer
// from Answers by executable and record every call.
type Synthetic struct {
	GOOS, GOARCH string
	Version      string
	User         Account
	UserErr      error
	Env          map[string]string
	Entries      map[string]Entry
	Links        map[string]string
	Definitions  map[string][]string
	Answers      map[string]string
	Probed       []string
}

func (s *Synthetic) Platform() (string, string) { return s.GOOS, s.GOARCH }

func (s *Synthetic) MacOSVersion() (string, error) {
	if s.Version == "" {
		return "", errFileInvalid
	}
	return s.Version, nil
}

func (s *Synthetic) Account() (Account, error) { return s.User, s.UserErr }

func (s *Synthetic) Getenv(name string) string { return s.Env[name] }

func (s *Synthetic) Lstat(path string) (Entry, error) {
	if _, ok := s.Links[path]; ok {
		return Entry{Kind: Symlink, Perm: 0755}, nil
	}
	if entry, ok := s.Entries[path]; ok {
		return entry, nil
	}
	return Entry{}, fs.ErrNotExist
}

func (s *Synthetic) PrivateMetadata(path string) (Entry, error) { return s.Lstat(path) }

func (s *Synthetic) Stat(path string) (Entry, error) {
	if target, ok := s.Links[path]; ok {
		path = target
	}
	if entry, ok := s.Entries[path]; ok {
		return entry, nil
	}
	return Entry{}, fs.ErrNotExist
}

func (s *Synthetic) Readlink(path string) (string, error) {
	if target, ok := s.Links[path]; ok {
		return target, nil
	}
	return "", fs.ErrNotExist
}

func (s *Synthetic) ReadDefinition(path string) ([]string, error) {
	if args, ok := s.Definitions[path]; ok {
		return args, nil
	}
	return nil, errFileInvalid
}

func (s *Synthetic) Probe(_ context.Context, executable string, args ...string) (string, error) {
	s.Probed = append(s.Probed, strings.Join(append([]string{executable}, args...), " "))
	if answer, ok := s.Answers[executable]; ok {
		return answer, nil
	}
	return "", ErrProbeFailed
}
