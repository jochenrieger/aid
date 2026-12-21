//go:build unix

package control

import (
	"bytes"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/jochenrieger/aid/internal/adapters"
	"github.com/jochenrieger/aid/internal/platform"
)

// EnrollmentSchema names the operator's enrollment file and the installed
// record. Enrollment is installation state: it is written only by the
// trusted local command and never by a browser request.
const EnrollmentSchema = "aid.control.enrollment/v1"

const (
	maxEnrollmentFile = 16 << 10
	maxInputs         = 32
	maxInputBytes     = 512 << 20
	maxEndpoints      = 4
	maxArguments      = 16
	maxEnvironment    = 16
	// maxStoredEnrollments bounds the private enrollment records.
	maxStoredEnrollments = 32
)

// Enrollment is the reviewed recipe of one local server. The DDEV manager has
// no free argument list: its three invocations are fixed by this package.
type Enrollment struct {
	Schema    string `json:"schema"`
	RecordKey string `json:"record_key"`
	SurfaceID string `json:"surface_id"`
	Label     string `json:"label"`
	Manager   string `json:"manager"`
	// Root is the canonical checkout root, Cwd the canonical working
	// directory at or below it.
	Root    string         `json:"root"`
	Cwd     string         `json:"cwd"`
	Command *CommandRecipe `json:"command,omitempty"`
	DDEV    *DDEVRecipe    `json:"ddev,omitempty"`
	// Inputs are the named startup inputs whose content the snapshot covers:
	// paths relative to Root, or absolute paths of files outside it.
	Inputs    []string   `json:"inputs"`
	Readiness []Endpoint `json:"readiness"`
	// Deadlines in seconds; zero selects the manager's default.
	StartSeconds int `json:"start_seconds,omitempty"`
	StopSeconds  int `json:"stop_seconds,omitempty"`
}

// CommandRecipe is a direct exec without a shell.
type CommandRecipe struct {
	Executable string            `json:"executable"`
	Args       []string          `json:"args"`
	Env        map[string]string `json:"env"`
}

// DDEVRecipe pins the manager identity. Name and Root together identify the
// project; the catalogue's display name never does.
type DDEVRecipe struct {
	Executable string `json:"executable"`
	Name       string `json:"name"`
	Version    string `json:"version"`
	// Path is the executable search path of the manager's child processes.
	Path string `json:"path"`
	// Vite adds the project's existing long-lived vite custom command as the
	// second phase.
	Vite bool `json:"vite"`
	// ghost adds the project's prepared Ghost command as the second phase.
	// Only the exact source form sets it; no enrollment file can, and an
	// enrolled record never has it.
	ghost bool
	// webCommand names a generic custom .ddev/commands/web/<name> command
	// declared in .aid.yml as the second phase. Only source records set it.
	webCommand string
	// Prerequisites are host helpers that must exist unchanged. A missing one
	// leaves the server unavailable; nothing is ever installed.
	Prerequisites []string `json:"prerequisites"`
}

// Endpoint is one explicitly enrolled local readiness check.
type Endpoint struct {
	ID    string `json:"id"`
	URL   string `json:"url"`
	Phase string `json:"phase"`
	// Open marks the one endpoint offered as "Open local".
	Open bool `json:"open,omitempty"`
}

// Installed is the stored record: the enrollment, its stable ID, the resolved
// executable and the snapshot of the recipe and its inputs.
type Installed struct {
	ID string `json:"id"`
	Enrollment
	Resolved string `json:"resolved_executable"`
	// ExecutableSum is the content hash of the resolved executable, checked
	// on its own before every manager invocation.
	ExecutableSum string `json:"executable_sha256"`
	Snapshot      string `json:"snapshot"`
	InstalledAt   string `json:"installed_at"`
	// source is set on a record derived from a project declaration. Such a
	// record lives in memory only: it is never stored and never enrolled.
	source *sourceSpec
	// problem is the fixed note of a project manifest that offers no
	// controls. Such a record is shown only; see manifestProblem.
	problem string
}

var (
	endpointID  = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)
	envName     = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,63}$`)
	ddevName    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]{0,62}$`)
	ddevVersion = "v1.25.5"
)

// managerBinaries may never be reached through the command manager: a
// container manager gets its typed recipe or nothing.
var managerBinaries = map[string]bool{"ddev": true, "docker": true, "docker-compose": true, "podman": true, "nerdctl": true, "orb": true, "orbctl": true, "colima": true}

const ddevCommand = "github.com/ddev/ddev/cmd/ddev"

// managerBuild proves the official unreplaced module and reads the command
// path and module version recorded in the binary. Build settings are never
// read out or reported. Tests replace it.
var managerBuild = func(file io.ReaderAt) (command, version string, err error) {
	info, err := buildinfo.Read(file)
	if err != nil {
		return "", "", err
	}
	return managerBuildIdentity(info)
}

func managerBuildIdentity(info *debug.BuildInfo) (command, version string, err error) {
	if info.Main.Path != "github.com/ddev/ddev" || info.Main.Replace != nil {
		return "", "", errors.New("unreviewed manager module")
	}
	return info.Path, info.Main.Version, nil
}

// EnrollmentID derives the stable opaque ID of a record key and surface.
func EnrollmentID(recordKey, surfaceID string) string {
	digest := sha256.Sum256([]byte(recordKey + "\x00" + surfaceID))
	return "en-" + hex.EncodeToString(digest[:10])
}

func plainText(value string, limit int) bool {
	if value == "" || len(value) > limit || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func cleanAbsolute(path string) bool {
	return plainText(path, 1024) && filepath.IsAbs(path) && filepath.Clean(path) == path
}

func within(root, path string) bool {
	return path == root || strings.HasPrefix(path, root+string(filepath.Separator))
}

func searchPath(value string) bool {
	if !plainText(value, 2048) {
		return false
	}
	for _, part := range strings.Split(value, ":") {
		if !cleanAbsolute(part) {
			return false
		}
	}
	return true
}

// generatedInput reports paths the manager rewrites on ordinary starts. They
// may not be snapshot inputs: a start would otherwise always look like drift.
func generatedInput(relative string) bool {
	parts := strings.Split(relative, string(filepath.Separator))
	if parts[0] != ".ddev" {
		return false
	}
	for _, part := range parts[1:] {
		if strings.HasPrefix(part, ".") {
			return true
		}
	}
	return len(parts) > 1 && (parts[1] == "traefik" || parts[1] == "db_snapshots" || parts[1] == "mutagen" || parts[1] == "xhprof")
}

// validate checks everything that needs no file system. It is applied to the
// operator's file and again to every stored record that is loaded.
func (e *Enrollment) validate() error {
	fail := func(what string) error { return errors.New("enrollment-invalid: " + what) }
	if e.Schema != EnrollmentSchema {
		return fail("schema")
	}
	if !plainText(e.RecordKey, 200) || !plainText(e.SurfaceID, 100) || !plainText(e.Label, 80) {
		return fail("record_key, surface_id or label")
	}
	if !cleanAbsolute(e.Root) || !cleanAbsolute(e.Cwd) || !within(e.Root, e.Cwd) || e.Root == "/" {
		return fail("root or cwd")
	}
	phases := map[string]bool{}
	switch e.Manager {
	case ManagerCommand:
		c := e.Command
		if c == nil || e.DDEV != nil {
			return fail("command recipe")
		}
		if !cleanAbsolute(c.Executable) || managerBinaries[strings.ToLower(filepath.Base(c.Executable))] {
			return fail("command executable")
		}
		if len(c.Args) > maxArguments || len(c.Env) > maxEnvironment {
			return fail("command bounds")
		}
		for _, argument := range c.Args {
			if len(argument) > 256 || !utf8.ValidString(argument) || strings.ContainsRune(argument, 0) {
				return fail("command argument")
			}
		}
		for name, value := range c.Env {
			if !envName.MatchString(name) || len(value) > 2048 || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
				return fail("command environment")
			}
			if strings.HasPrefix(name, "DOCKER_") || strings.HasPrefix(name, "DDEV_") || strings.HasPrefix(name, "DYLD_") || strings.HasPrefix(name, "LD_") {
				return fail("command environment name")
			}
		}
		if !searchPath(c.Env["PATH"]) {
			return fail("command PATH")
		}
		phases[PhaseCommand] = true
	case ManagerDDEV:
		d := e.DDEV
		if d == nil || e.Command != nil {
			return fail("ddev recipe")
		}
		if !cleanAbsolute(d.Executable) || !ddevName.MatchString(d.Name) || !adapters.DDEVControlVersionSupported(d.Version) || !searchPath(d.Path) || e.Cwd != e.Root {
			return fail("ddev executable, name, version, path or cwd")
		}
		if len(d.Prerequisites) > maxInputs {
			return fail("ddev prerequisites")
		}
		for _, path := range d.Prerequisites {
			if !cleanAbsolute(path) {
				return fail("ddev prerequisite")
			}
		}
		required := map[string]bool{filepath.Join(".ddev", "config.yaml"): true}
		if d.Vite {
			required[filepath.Join(".ddev", "commands", "web", "vite")] = true
			phases[PhaseVite] = true
		}
		for _, input := range e.Inputs {
			delete(required, input)
		}
		if len(required) > 0 {
			return fail("ddev inputs must name .ddev/config.yaml and, with vite, .ddev/commands/web/vite")
		}
		phases[PhaseEnvironment] = true
	default:
		return fail("manager")
	}
	if len(e.Inputs) == 0 || len(e.Inputs) > maxInputs {
		return fail("inputs")
	}
	seen := map[string]bool{}
	for _, input := range e.Inputs {
		if !plainText(input, 1024) || filepath.Clean(input) != input || seen[input] {
			return fail("input")
		}
		seen[input] = true
		if !filepath.IsAbs(input) && (input == "." || input == ".." || strings.HasPrefix(input, ".."+string(filepath.Separator)) || generatedInput(input)) {
			return fail("input outside the root or generated by the manager: " + input)
		}
	}
	if len(e.Readiness) == 0 || len(e.Readiness) > maxEndpoints {
		return fail("readiness")
	}
	ids, covered, open := map[string]bool{}, map[string]bool{}, 0
	for _, endpoint := range e.Readiness {
		if !endpointID.MatchString(endpoint.ID) || ids[endpoint.ID] || !phases[endpoint.Phase] {
			return fail("readiness id or phase")
		}
		ids[endpoint.ID] = true
		if _, _, err := endpoint.target(); err != nil {
			return fail("readiness url")
		}
		if endpoint.Open {
			open++
		}
		covered[endpoint.Phase] = true
	}
	if open > 1 || len(covered) != len(phases) {
		return fail("every phase needs a readiness endpoint and at most one may be open")
	}
	if e.StartSeconds < 0 || e.StartSeconds > 1800 || e.StopSeconds < 0 || e.StopSeconds > 600 {
		return fail("deadlines")
	}
	return nil
}

// target returns the parsed URL and its host:port.
func (e Endpoint) target() (*url.URL, string, error) {
	u, err := url.Parse(e.URL)
	if err != nil || !plainText(e.URL, 512) || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || u.Fragment != "" || u.Opaque != "" || u.String() != e.URL {
		return nil, "", errors.New("endpoint-invalid")
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	return u, net.JoinHostPort(u.Hostname(), port), nil
}

func (e *Enrollment) executable() string {
	if e.Manager == ManagerDDEV {
		return e.DDEV.Executable
	}
	return e.Command.Executable
}

func (e *Enrollment) startDeadline() time.Duration {
	seconds := e.StartSeconds
	if seconds == 0 {
		seconds = 90
		if e.Manager == ManagerDDEV {
			seconds = 600
		}
	}
	return time.Duration(seconds) * time.Second
}

func (e *Enrollment) stopDeadline() time.Duration {
	seconds := e.StopSeconds
	if seconds == 0 {
		seconds = 30
		if e.Manager == ManagerDDEV {
			seconds = 180
		}
	}
	return time.Duration(seconds) * time.Second
}

// fileHasher hashes regular files and remembers results by file identity, so
// that the periodic drift check reads a file again only after it changed.
type fileHasher struct {
	cache  map[string]hashed
	builds map[string]managerVersion
}

type hashed struct {
	size, modified int64
	device, inode  uint64
	sum            string
}

type managerVersion struct {
	command, version string
}

func newFileHasher() *fileHasher {
	return &fileHasher{cache: map[string]hashed{}, builds: map[string]managerVersion{}}
}

// build caches successful build metadata by exact executable content.
func (h *fileHasher) build(path, sum string) (string, string, error) {
	if info, ok := h.builds[sum]; ok {
		return info.command, info.version, nil
	}
	command, version, err := readManagerBuild(path, sum)
	if err != nil {
		return command, version, err
	}
	if len(h.builds) >= MaxEnrollments {
		clear(h.builds)
	}
	h.builds[sum] = managerVersion{command: command, version: version}
	return command, version, nil
}

// readManagerBuild binds build metadata to a hash from the same open
// executable, even if the path is renamed while it is being inspected.
func readManagerBuild(path, expected string) (string, string, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", "", err
	}
	defer file.Close()
	before, err := file.Stat()
	if err != nil || !before.Mode().IsRegular() || before.Size() > maxInputBytes {
		return "", "", errors.New("manager-not-bounded")
	}
	command, version, err := managerBuild(file)
	if err != nil {
		return "", "", err
	}
	sum, err := hashInput(file, before.Size(), maxInputBytes)
	after, statErr := os.Stat(path)
	if err != nil || sum != expected || statErr != nil || !os.SameFile(before, after) ||
		before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return "", "", errors.New("manager-changed")
	}
	return command, version, nil
}

// sum returns the resolved path and the SHA-256 of a regular file. With
// fresh set the cache is ignored.
func (h *fileHasher) sum(path string, fresh bool) (resolved, sum string, err error) {
	resolved, err = filepath.EvalSymlinks(path)
	if err != nil {
		return "", "", errors.New("input-missing")
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxInputBytes {
		return "", "", errors.New("input-not-a-bounded-regular-file")
	}
	device, number, _ := inode(info)
	key := hashed{size: info.Size(), modified: info.ModTime().UnixNano(), device: device, inode: number}
	if known, ok := h.cache[resolved]; ok && !fresh && known.size == key.size && known.modified == key.modified && known.device == key.device && known.inode == key.inode {
		return resolved, known.sum, nil
	}
	file, err := os.OpenFile(resolved, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", "", errors.New("input-unreadable")
	}
	defer file.Close()
	if opened, err := file.Stat(); err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return "", "", errors.New("input-changed")
	}
	key.sum, err = hashInput(file, key.size, maxInputBytes)
	if err != nil {
		return "", "", err
	}
	h.cache[resolved] = key
	return resolved, key.sum, nil
}

func hashInput(reader io.Reader, size, limit int64) (string, error) {
	digest := sha256.New()
	n, err := io.Copy(digest, io.LimitReader(reader, limit+1))
	if err != nil || n > limit || n != size {
		return "", errors.New("input-unreadable")
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

// snapshot computes the hash over the recipe and every named startup input,
// and returns the resolved executable. It covers the recipe as stored, the
// resolution and content of the executable, the prerequisites and the inputs.
// It is a drift check on reviewed inputs, not a promise about the project's
// source code.
func (e *Enrollment) snapshot(h *fileHasher, fresh bool) (snapshot, resolved, executableSum string, err error) {
	canonical := func(path string) bool {
		real, err := filepath.EvalSymlinks(path)
		info, statErr := os.Stat(path)
		return err == nil && real == path && statErr == nil && info.IsDir()
	}
	if !canonical(e.Root) || !canonical(e.Cwd) {
		return "", "", "", errors.New("root-or-cwd-not-a-canonical-directory")
	}
	recipe, err := json.Marshal(e)
	if err != nil {
		return "", "", "", errors.New("recipe-unencodable")
	}
	digest := sha256.New()
	digest.Write(recipe)
	add := func(label, path string) (string, string, error) {
		real, sum, err := h.sum(path, fresh)
		if err != nil {
			return "", "", fmt.Errorf("%s: %w", label, err)
		}
		fmt.Fprintf(digest, "\x00%s\x00%s\x00%s", label, real, sum)
		return real, sum, nil
	}
	if resolved, executableSum, err = add("executable", e.executable()); err != nil {
		return "", "", "", err
	}
	if info, statErr := os.Stat(resolved); statErr != nil || info.Mode().Perm()&0111 == 0 {
		return "", "", "", errors.New("executable-not-executable")
	}
	base := strings.ToLower(filepath.Base(resolved))
	if (e.Manager == ManagerDDEV) != (base == "ddev") || (e.Manager == ManagerCommand && managerBinaries[base]) {
		return "", "", "", errors.New("executable-does-not-fit-the-manager")
	}
	if e.DDEV != nil {
		// The version is proven from the resolved binary's own build
		// record, not from what was last started or what the operator says.
		if main, version, err := h.build(resolved, executableSum); err != nil || main != ddevCommand || version != e.DDEV.Version {
			return "", "", "", errors.New("executable-version-unproven")
		}
		for _, path := range e.DDEV.Prerequisites {
			if _, _, err = add("prerequisite", path); err != nil {
				return "", "", "", err
			}
		}
	}
	for _, input := range e.Inputs {
		path := input
		if !filepath.IsAbs(path) {
			path = filepath.Join(e.Root, input)
		}
		real, _, err := add("input", path)
		if err != nil {
			return "", "", "", err
		}
		if !filepath.IsAbs(input) && !within(e.Root, real) {
			return "", "", "", errors.New("input: leaves the root")
		}
	}
	return hex.EncodeToString(digest.Sum(nil)), resolved, executableSum, nil
}

// managerIdentity proves, right before an invocation, that the enrolled
// manager executable is still the reviewed one: same resolution, same
// content and the same version in its own build record.
func (r *Installed) managerIdentity(h *fileHasher) bool {
	resolved, sum, err := h.sum(r.executable(), true)
	if err != nil || resolved != r.Resolved || sum != r.ExecutableSum {
		return false
	}
	command, version, err := h.build(resolved, sum)
	return err == nil && command == ddevCommand && version == r.DDEV.Version && adapters.DDEVControlVersionSupported(version)
}

// ParseEnrollment decodes the operator's bounded file strictly.
func ParseEnrollment(data []byte) (Enrollment, error) {
	var e Enrollment
	if len(data) > maxEnrollmentFile {
		return e, errors.New("enrollment-invalid: too large")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&e); err != nil || decoder.More() {
		return e, errors.New("enrollment-invalid: not one strict JSON object")
	}
	return e, e.validate()
}

// readEnrollmentFile reads the operator's file: a bounded regular file of the
// current user that is not a symbolic link.
func readEnrollmentFile(path string) ([]byte, error) {
	unsafe := errors.New("enrollment-file-unsafe: need a bounded regular file of this user, not a symbolic link")
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, unsafe
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || !ownedBy(info, os.Getuid()) || info.Size() > maxEnrollmentFile {
		return nil, unsafe
	}
	if info.Mode().Perm()&0022 != 0 || !platform.FileHasNoWriteACL(file) {
		return nil, errors.New("enrollment-file-unsafe: writable by others")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxEnrollmentFile+1))
	if err != nil || len(data) > maxEnrollmentFile {
		return nil, unsafe
	}
	return data, nil
}

// Enroll validates the operator's file and installs the record. It starts
// nothing and discovers nothing; a renewed enrollment replaces the record of
// the same record key and surface. A record with an open run receipt is not
// replaced.
func Enroll(stateDir, file string, now time.Time) (Installed, error) {
	data, err := readEnrollmentFile(file)
	if err != nil {
		return Installed{}, err
	}
	enrollment, err := ParseEnrollment(data)
	if err != nil {
		return Installed{}, err
	}
	snapshot, resolved, executableSum, err := enrollment.snapshot(newFileHasher(), true)
	if err != nil {
		return Installed{}, errors.New("enrollment-invalid: " + err.Error())
	}
	// The enrolled manager identity is checked against the project's own
	// configuration, read as data; the operator's word alone is not enough.
	if enrollment.Manager == ManagerDDEV && adapters.DDEVDeclaredName(enrollment.Root) != enrollment.DDEV.Name {
		return Installed{}, errors.New("enrollment-invalid: the project's configuration does not declare the enrolled name")
	}
	directory, err := ensureDirectories(stateDir)
	if err != nil {
		return Installed{}, err
	}
	record := Installed{ID: EnrollmentID(enrollment.RecordKey, enrollment.SurfaceID), Enrollment: enrollment, Resolved: resolved, ExecutableSum: executableSum, Snapshot: snapshot, InstalledAt: now.UTC().Format(time.RFC3339)}
	if _, err = readPrivate(filepath.Join(directory, receiptsName, record.ID+".json")); !errors.Is(err, errMissing) {
		return Installed{}, errors.New("enrollment-refused: this server has an open run record; stop or reconcile it first")
	}
	names, err := listPrivate(filepath.Join(directory, enrollmentsName), ".json", maxStoredEnrollments)
	if err != nil {
		return Installed{}, err
	}
	known := false
	for _, name := range names {
		known = known || name == record.ID+".json"
	}
	if !known && len(names) >= maxStoredEnrollments {
		return Installed{}, errors.New("enrollment-refused: too many enrollments")
	}
	encoded, _ := json.MarshalIndent(record, "", "  ")
	if err = writePrivate(filepath.Join(directory, enrollmentsName, record.ID+".json"), encoded); err != nil {
		return Installed{}, err
	}
	return record, nil
}

// Unenroll removes a record that has no open run receipt.
func Unenroll(stateDir, id string) error {
	if !enrollmentID.MatchString(id) {
		return errors.New("enrollment-id-invalid")
	}
	directory := ControlDirectory(stateDir)
	if err := checkDirectory(directory); err != nil {
		return err
	}
	if _, err := readPrivate(filepath.Join(directory, receiptsName, id+".json")); !errors.Is(err, errMissing) {
		return errors.New("unenroll-refused: this server has an open run record; stop or reconcile it first")
	}
	if _, err := readPrivate(filepath.Join(directory, enrollmentsName, id+".json")); err != nil {
		return err
	}
	return removePrivate(filepath.Join(directory, enrollmentsName, id+".json"))
}

// loadEnrollments reads every stored record. Unusable records are counted,
// never guessed at.
func loadEnrollments(directory string) (records []Installed, skipped int, err error) {
	names, err := listPrivate(filepath.Join(directory, enrollmentsName), ".json", maxStoredEnrollments)
	if err != nil {
		return nil, 0, err
	}
	sort.Strings(names)
	for _, name := range names {
		data, err := readPrivate(filepath.Join(directory, enrollmentsName, name))
		var record Installed
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if err != nil || decoder.Decode(&record) != nil || record.validate() != nil ||
			record.ID != EnrollmentID(record.RecordKey, record.SurfaceID) || record.ID+".json" != name ||
			len(record.Snapshot) != 64 || len(record.ExecutableSum) != 64 || !cleanAbsolute(record.Resolved) {
			skipped++
			continue
		}
		records = append(records, record)
	}
	return records, skipped, nil
}
