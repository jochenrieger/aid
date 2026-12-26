package adapters

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/jochenrieger/aid/internal/platform"
)

// Bounds of the files the observer reads as data. Nothing is executed,
// sourced or evaluated.
const (
	MaxRegistryBytes   = 1 << 20
	MaxRegistryEntries = 512
	MaxConfigBytes     = 256 << 10
	MaxOverrideFiles   = 16
	maxConfigEntries   = 4096
	maxYAMLDepth       = 16
)

// VerifiedDDEVVersions lists the DDEV versions whose source the state mapping
// was read against directly.
var VerifiedDDEVVersions = []string{"v1.25.4", "v1.25.5", "v1.25.6"}

// MinDDEVVersion is the minimum DDEV semver floor supported for observation.
// Versions at or above this floor that are not in VerifiedDDEVVersions remain
// usable with an informational warning rather than degrading to partial.
const MinDDEVVersion = "v1.23.0"

// MinDDEVControlVersion is the minimum DDEV semver floor supported for
// control actions (Start / Stop). DDEV introduced the global --skip-hooks flag
// in v1.23.3, so versions v1.23.0-v1.23.2 remain observable but are not
// admitted for control actions.
const MinDDEVControlVersion = "v1.23.3"

// DDEVVersionSupported reports whether raw is a strict SemVer 2.0.0 version
// (optional leading 'v') with precedence at or above MinDDEVVersion.
// Prerelease versions of the floor itself (e.g. v1.23.0-rc.1) sort below
// v1.23.0 and return false.
func DDEVVersionSupported(raw string) bool {
	return semverAtLeast(raw, MinDDEVVersion)
}

// DDEVControlVersionSupported reports whether raw is a strict SemVer 2.0.0
// version at or above MinDDEVControlVersion (v1.23.3, when --skip-hooks was
// introduced).
func DDEVControlVersionSupported(raw string) bool {
	return semverAtLeast(raw, MinDDEVControlVersion)
}

// ddevVersionMeetsFloor reports whether raw is a strict SemVer 2.0.0 version
// (optional leading 'v') with precedence at or above MinDDEVVersion.
func ddevVersionMeetsFloor(raw string) bool {
	return semverAtLeast(raw, MinDDEVVersion)
}

func semverAtLeast(raw, minVersion string) bool {
	got, prerelease, ok := parseSemver(raw)
	floor, _, okFloor := parseSemver(minVersion)
	if !ok || !okFloor {
		return false
	}
	for i := 0; i < 3; i++ {
		if got[i] != floor[i] {
			return got[i] > floor[i]
		}
	}
	return prerelease == ""
}

func parseSemver(raw string) ([3]int, string, bool) {
	trimmed := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	if !versionPattern.MatchString(trimmed) {
		return [3]int{}, "", false
	}
	core := trimmed
	if idx := strings.IndexByte(core, '+'); idx >= 0 {
		build := core[idx+1:]
		if !validSemverIdentifiers(build, false) {
			return [3]int{}, "", false
		}
		core = core[:idx]
	}
	prerelease := ""
	if idx := strings.IndexByte(core, '-'); idx >= 0 {
		prerelease = core[idx+1:]
		if !validSemverIdentifiers(prerelease, true) {
			return [3]int{}, "", false
		}
		core = core[:idx]
	}
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return [3]int{}, "", false
	}
	var out [3]int
	for i, part := range parts {
		if len(part) > 1 && part[0] == '0' {
			return [3]int{}, "", false
		}
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return [3]int{}, "", false
		}
		out[i] = n
	}
	return out, prerelease, true
}

func validSemverIdentifiers(s string, rejectNumericLeadingZero bool) bool {
	if s == "" {
		return false
	}
	for _, ident := range strings.Split(s, ".") {
		if ident == "" {
			return false
		}
		allDigits := true
		for i := 0; i < len(ident); i++ {
			c := ident[i]
			if c >= '0' && c <= '9' {
				continue
			}
			allDigits = false
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '-') {
				return false
			}
		}
		if rejectNumericLeadingZero && allDigits && len(ident) > 1 && ident[0] == '0' {
			return false
		}
	}
	return true
}

// DDEVGlobalDirectory is the directory of the registry and the global
// configuration on macOS, as GetGlobalDdevDirLocation in DDEV 1.25.4 resolves
// it: DDEV_XDG_CONFIG_HOME/ddev when that variable is set, else ~/.ddev.
func DDEVGlobalDirectory(home string, getenv func(string) string) string {
	relocated := getenv("DDEV_XDG_CONFIG_HOME")
	if relocated == "~" || strings.HasPrefix(relocated, "~/") {
		relocated = home + relocated[1:]
	}
	if relocated != "" {
		return filepath.Join(relocated, "ddev")
	}
	return filepath.Join(home, ".ddev")
}

type yamlEntry struct {
	key   string
	value *yaml.Node
}

// yamlMapping decodes a document whose root is a mapping with scalar keys. It
// rejects aliases, deep nesting and repeated keys. An empty document is an
// empty mapping.
func yamlMapping(data []byte) ([]yamlEntry, bool) {
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return nil, false
	}
	if document.Kind == 0 {
		return []yamlEntry{}, true
	}
	if document.Kind != yaml.DocumentNode || len(document.Content) != 1 || !plain(document.Content[0], 1) {
		return nil, false
	}
	return mappingEntries(document.Content[0])
}
func plain(node *yaml.Node, depth int) bool {
	if node == nil || depth > maxYAMLDepth || node.Kind == yaml.AliasNode {
		return false
	}
	for _, child := range node.Content {
		if !plain(child, depth+1) {
			return false
		}
	}
	return true
}
func mappingEntries(node *yaml.Node) ([]yamlEntry, bool) {
	if node.Kind == yaml.ScalarNode && node.Tag == "!!null" {
		return []yamlEntry{}, true
	}
	if node.Kind != yaml.MappingNode || len(node.Content)%2 != 0 {
		return nil, false
	}
	entries := []yamlEntry{}
	seen := map[string]bool{}
	for i := 0; i < len(node.Content); i += 2 {
		key := node.Content[i]
		if key.Kind != yaml.ScalarNode || seen[key.Value] {
			return nil, false
		}
		seen[key.Value] = true
		entries = append(entries, yamlEntry{key: key.Value, value: node.Content[i+1]})
	}
	return entries, true
}

// text accepts a displayable name or path: valid UTF-8 without control
// characters, within the length.
func text(value string, limit int) bool {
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
func projectName(value string) bool { return text(value, 255) }
func projectRoot(value string) bool {
	return text(value, 4096) && filepath.IsAbs(value) && !strings.Contains(value, "\\")
}

type registered struct{ name, root string }

// decodeRegistry reads project_list.yaml: a mapping of project name to a
// mapping with approot. The code is "" or registry-invalid or registry-limit;
// skipped counts entries whose name or directory is not usable.
func decodeRegistry(data []byte) (entries []registered, skipped int, code string) {
	rows, ok := yamlMapping(data)
	if !ok {
		return nil, 0, "registry-invalid"
	}
	if len(rows) > MaxRegistryEntries {
		return nil, 0, "registry-limit"
	}
	for _, row := range rows {
		fields, ok := mappingEntries(row.value)
		if !ok {
			return nil, 0, "registry-invalid"
		}
		root := ""
		for _, field := range fields {
			if field.key == "approot" && field.value.Kind == yaml.ScalarNode && field.value.Tag == "!!str" {
				root = field.value.Value
			}
		}
		if !projectName(row.key) || !projectRoot(root) {
			skipped++
			continue
		}
		entries = append(entries, registered{name: row.key, root: root})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].name < entries[j].name })
	return entries, skipped, ""
}

// omitValue is the omit_containers value of one file, kept in the form DDEV's
// loader merges: a sequence or a single scalar. A null value counts as an
// absent key, as it does for DDEV's loader.
type omitValue struct {
	present  bool
	sequence bool
	names    []string
}

// omitted reads omit_containers from one file's top-level entries.
func omitted(entries []yamlEntry) (omitValue, bool) {
	node, unique := field(entries, "omit_containers")
	if !unique {
		return omitValue{}, false
	}
	if node == nil {
		return omitValue{}, true
	}
	value := omitValue{present: true}
	switch {
	case node.Kind == yaml.ScalarNode && node.Tag == "!!null":
		return omitValue{}, true
	case node.Kind == yaml.ScalarNode:
		// DDEV's weakly typed decoding turns a lone scalar into one name.
		value.names = []string{node.Value}
	case node.Kind == yaml.SequenceNode:
		value.sequence = true
		for _, item := range node.Content {
			if item.Kind != yaml.ScalarNode {
				return omitValue{}, false
			}
			value.names = append(value.names, item.Value)
		}
	default:
		return omitValue{}, false
	}
	return value, true
}

// merge applies an override file's value as DDEV 1.25.4 merges it without
// override_config: a sequence is appended to a sequence, a scalar on either
// side makes the later value replace the earlier one, and a null or absent
// value changes nothing.
func (v omitValue) merge(override omitValue) omitValue {
	switch {
	case !override.present:
		return v
	case v.present && v.sequence && override.sequence:
		v.names = append(append([]string(nil), v.names...), override.names...)
		return v
	}
	return override
}

// field finds a top-level key as DDEV's loader does, without regard to case.
// A key that occurs in two spellings is ambiguous.
func field(entries []yamlEntry, name string) (*yaml.Node, bool) {
	var found *yaml.Node
	for _, entry := range entries {
		if strings.EqualFold(entry.key, name) {
			if found != nil {
				return nil, false
			}
			found = entry.value
		}
	}
	return found, true
}

// decodeGlobal reads omit_containers and last_started_version from
// global_config.yaml.
func decodeGlobal(data []byte) (omit []string, version string, ok bool) {
	entries, ok := yamlMapping(data)
	if !ok {
		return nil, "", false
	}
	value, ok := omitted(entries)
	if !ok {
		return nil, "", false
	}
	if node, unique := field(entries, "last_started_version"); !unique {
		return nil, "", false
	} else if node != nil && node.Kind == yaml.ScalarNode {
		version = node.Value
	}
	return value.names, version, true
}

// decodeProjectConfig reads omit_containers and override_config from one
// project configuration file.
func decodeProjectConfig(data []byte) (omit omitValue, replaces, ok bool) {
	entries, ok := yamlMapping(data)
	if !ok {
		return omitValue{}, false, false
	}
	if omit, ok = omitted(entries); !ok {
		return omitValue{}, false, false
	}
	if node, unique := field(entries, "override_config"); !unique {
		return omitValue{}, false, false
	} else if node != nil {
		var value any
		if node.Decode(&value) != nil {
			return omitValue{}, false, false
		}
		replaces, _ = value.(bool)
	}
	return omit, replaces, true
}

// present mirrors DDEV's FileExists: only a "does not exist" answer counts as
// absent.
func present(path string) bool {
	_, err := os.Stat(path)
	return !os.IsNotExist(err)
}

// directoryFacts mirrors the two checks SiteStatus makes before it looks at
// containers: the registered directory exists, and it or a parent directory
// holds .ddev/config.yaml.
func directoryFacts(root string) (exists, configured bool) {
	if !present(root) {
		return false, false
	}
	for directory := root; ; directory = filepath.Dir(directory) {
		if present(filepath.Join(directory, ".ddev", "config.yaml")) {
			return true, true
		}
		if filepath.Dir(directory) == directory {
			return true, false
		}
	}
}

// overrideFiles lists .ddev/config.*.y*ml of one project in name order, as
// ReadConfig globs them. It reads that one directory and no other.
func overrideFiles(root string) ([]string, bool) {
	// Opened without blocking and confirmed to be a directory: a pipe or a
	// device at this path must not stall the collection.
	directory, err := os.OpenFile(filepath.Join(root, ".ddev"), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false
	}
	defer directory.Close()
	if info, err := directory.Stat(); err != nil || !info.IsDir() {
		return nil, false
	}
	entries, err := directory.Readdirnames(maxConfigEntries + 1)
	if (err != nil && !errors.Is(err, io.EOF)) || len(entries) > maxConfigEntries {
		return nil, false
	}
	files := []string{}
	for _, name := range entries {
		if matched, _ := filepath.Match("config.*.y*ml", name); matched {
			files = append(files, filepath.Join(root, ".ddev", name))
		}
	}
	if len(files) > MaxOverrideFiles {
		return nil, false
	}
	sort.Strings(files)
	return files, true
}

// databaseOmitted decides whether the project omits the db service: db is in
// omit_containers of the global configuration or of the project's merged
// configuration. config.yaml and the override files are merged as DDEV merges
// them. A file with override_config: true, and any unreadable or unexpected
// file, makes the answer undetermined.
func databaseOmitted(root string, global []string) (omitted, determined bool) {
	contains := func(list []string) bool {
		for _, name := range list {
			if name == "db" {
				return true
			}
		}
		return false
	}
	main := filepath.Join(root, ".ddev", "config.yaml")
	if _, err := os.Stat(main); os.IsNotExist(err) {
		// DDEV loads no project file then; only the global list applies.
		return contains(global), true
	}
	overrides, ok := overrideFiles(root)
	if !ok {
		return false, false
	}
	var merged omitValue
	for i, file := range append([]string{main}, overrides...) {
		data, problem := ReadBounded(file, MaxConfigBytes)
		if problem != "" {
			return false, false
		}
		omit, replaces, ok := decodeProjectConfig(data)
		if !ok || (i > 0 && replaces) {
			return false, false
		}
		merged = merged.merge(omit)
	}
	return contains(global) || contains(merged.names), true
}

// globalOverridesAbsent proves the narrow global-config lane without opening
// any override entry. DDEV 1.25.5 loads every global_config.*.y*ml name;
// even an empty file, dangling link or directory at such a name is refused.
// The existing held, no-follow reader bounds enumeration and refuses unsafe
// directory components. Reopening checks that the held directory is still
// the named one. Callers recheck after their reads and before manager phases.
func globalOverridesAbsent(directory string) string {
	handle, code := openGlobalDirectory(directory)
	if code != "" {
		return code
	}
	defer handle.Close()
	return handle.verifyPath()
}

type globalDirectoryHandle struct {
	directory string
	opened    platform.Directory
	source    platform.SourceDirectory
	stat      platform.DirectoryEntry
}

// openGlobalDirectoryHandle opens one anchored SourceDirectory handle for the
// DDEV global configuration directory without checking override files yet.
// Cleanup is deferred immediately after OpenRoot succeeds so panics during
// Stat or verification also close the descriptor.
func openGlobalDirectoryHandle(directory string) (*globalDirectoryHandle, platform.Outcome, string) {
	if containedDirectories == nil {
		return nil, platform.Failed, "global-directory-unavailable"
	}
	opened, outcome := containedDirectories.OpenRoot(context.Background(), directory)
	if outcome != platform.Found {
		return nil, outcome, "global-directory-unavailable"
	}
	keep := false
	defer func() {
		if !keep {
			opened.Close()
		}
	}()
	source, ok := opened.(platform.SourceDirectory)
	if !ok {
		return nil, platform.Failed, "global-directory-unavailable"
	}
	stat, outcome := opened.Stat()
	if outcome != platform.Found {
		return nil, outcome, "global-directory-changed"
	}
	h := &globalDirectoryHandle{directory: directory, opened: opened, source: source, stat: stat}
	keep = true
	return h, platform.Found, ""
}

// openGlobalDirectory opens one anchored SourceDirectory handle for the DDEV
// global configuration directory and verifies global override files are absent.
func openGlobalDirectory(directory string) (*globalDirectoryHandle, string) {
	h, _, code := openGlobalDirectoryHandle(directory)
	if code != "" {
		return nil, code
	}
	keep := false
	defer func() {
		if !keep {
			h.Close()
		}
	}()
	if code := h.checkOverrides(); code != "" {
		return nil, code
	}
	keep = true
	return h, ""
}

func (h *globalDirectoryHandle) readFile(name string, limit int64) ([]byte, string) {
	data, outcome := h.source.ReadFile(name, limit)
	switch outcome {
	case platform.Found:
		return data, ""
	case platform.Gone:
		return nil, "missing"
	case platform.Denied:
		return nil, "denied"
	case platform.Limited:
		return nil, "limit"
	default:
		return nil, "invalid"
	}
}

func (h *globalDirectoryHandle) Close() {
	if h != nil && h.opened != nil {
		h.opened.Close()
		h.opened = nil
		h.source = nil
	}
}

func (h *globalDirectoryHandle) checkOverrides() string {
	names, outcome := h.source.Names(maxConfigEntries)
	if outcome != platform.Found {
		return "global-directory-incomplete"
	}
	for _, name := range names {
		if matched, _ := filepath.Match("global_config.*.y*ml", name); matched {
			return "global-overrides-unsupported"
		}
	}
	return ""
}

func (h *globalDirectoryHandle) verifyPath() string {
	if containedDirectories == nil {
		return "global-directory-unavailable"
	}
	current, outcome := containedDirectories.OpenRoot(context.Background(), h.directory)
	if outcome != platform.Found {
		return "global-directory-unavailable"
	}
	defer current.Close()
	after, last := current.Stat()
	if last != platform.Found || h.stat != after {
		return "global-directory-changed"
	}
	return ""
}

func (h *globalDirectoryHandle) verify(recheckPath bool) string {
	if code := h.checkOverrides(); code != "" {
		return code
	}
	if !recheckPath {
		return ""
	}
	return h.verifyPath()
}
