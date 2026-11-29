package adapters

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/jochenrieger/aid/internal/platform"
	"go.yaml.in/yaml/v3"
)

// This file reads the bounded DDEV source facts that project-declared
// controls (plan 026) need: the declared identity, the routing of the
// project's addresses, the hook policy, the one named Vite setting, the
// presence and content of the vite and ghost-start-prepared commands and the
// structural locality of the project's Compose overlays. Every file is read
// as data. Nothing is executed, interpolated or merged beyond the named keys,
// and no other configuration value is returned or retained.

// Bounds of the source facts.
const (
	MaxComposeOverlays   = 16
	maxAdditionalHosts   = 64
	maxEnvironmentValues = 256
	maxComposePorts      = 64
	maxWebCommands       = 64
)

var webCommandNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// DDEVSourceFacts are the facts of one DDEV project root.
type DDEVSourceFacts struct {
	// GlobalConfigProblem refuses overrides or an unproven bounded enumeration.
	GlobalConfigProblem string
	// Name is the effective literal name of config.yaml and its sorted
	// override files; "" when it cannot be decided or is empty.
	Name string
	// Registered: DDEV's registry maps exactly Name to exactly this root, and
	// no other entry claims either.
	Registered bool
	// Decided: the global configuration, config.yaml and every override were
	// read and their named keys decided. Without it no fact below proves
	// anything.
	Decided bool
	// LocalOnly: the router and the project are not bound to all interfaces,
	// and no Compose overlay publishes ports other than bare container ports,
	// selects a host, service or
	// container network mode, includes or extends another file or joins an
	// external network. An undecided file is not local-only.
	LocalOnly bool
	// HooksAbsent: no relevant file configures hooks. A hooks value that is
	// not a mapping, or any undecided file, is not absence.
	HooksAbsent bool
	// TLD, HTTPPort and HTTPSPort are the effective routing values, with the
	// defaults of DDEV 1.25.5 where nothing sets them.
	TLD, HTTPPort, HTTPSPort string
	// AdditionalHostnames are the project's effective additional host names
	// before the TLD is applied, with override lists appended or replaced.
	AdditionalHostnames []string
	// ViteServerURI is the one literal VITE_SERVER_URI the project's
	// effective web_environment sets, "" when none does: a value a later
	// override list replaced does not count. The global file and the
	// environment files may repeat the same value. ViteServerDecided is false
	// for conflicting, interpolated or undecidable values, for a removal that
	// cannot be decided, and for a value that only the global or an
	// environment file sets.
	ViteServerURI     string
	ViteServerDecided bool
	// ViteCommand: the project's own web command named vite exists as a
	// regular file.
	ViteCommand bool
	// GhostPrepared: the project's own web command ghost-start-prepared
	// exists as a regular file. Its content is in Digest, so a changed
	// command is a changed source.
	GhostPrepared bool
	// WebCommands lists every verified executable custom web command file found
	// under .ddev/commands/web/ through anchored no-follow directory opens,
	// whose content is bound into Digest.
	WebCommands map[string]bool
	// WebMountClean proves no Compose overlay mounts a volume or volumes_from
	// over /var/www/html or /var/www/html/.ddev/commands/web in the web
	// container.
	WebMountClean bool
	// Digest covers the names and contents of every project source file read
	// here and the effective global values. A file that is added, removed or
	// changed changes it; DDEV's own rewrites of its global state do not.
	Digest string
}

// ReadDDEVSource reads the source facts of the project at root, with the
// global directory DDEV uses without a relocation override.
func ReadDDEVSource(home, root string) DDEVSourceFacts {
	return NewDDEVSourcePass(home).Read(root)
}

// DDEVSourcePass shares global inputs within one observation or resolve.
type DDEVSourcePass struct {
	directory           string
	global              []yamlEntry
	versionVerified     bool
	globalObserved      bool
	registry            []registered
	registryProblem     string
	registryData        []byte
	registryReadProblem string
	backingRoots        map[string]bool
	backingKnown        bool
	loaded              bool
}

func NewDDEVSourcePass(home string) *DDEVSourcePass {
	return &DDEVSourcePass{directory: DDEVGlobalDirectory(home, func(string) string { return "" })}
}

func (p *DDEVSourcePass) load() {
	if p.loaded {
		return
	}
	p.loaded = true
	data, problem := ReadBounded(filepath.Join(p.directory, "project_list.yaml"), MaxRegistryBytes)
	p.registryData, p.registryReadProblem = data, problem
	if problem != "" {
		p.registryProblem = "registry-" + problem
	} else if registry, skipped, code := decodeRegistry(data); code != "" || skipped != 0 {
		p.registryProblem = "registry-incomplete"
	} else {
		p.registry = registry
	}
	if data, problem := ReadBounded(filepath.Join(p.directory, "global_config.yaml"), MaxConfigBytes); problem == "" {
		p.global, _ = sourceMapping(data)
		if _, version, ok := decodeGlobal(data); ok {
			p.globalObserved = true
			p.versionVerified = DDEVControlVersionSupported(version)
		}
	}
}

// RegistryBacks is the conservative classification of a directory as
// DDEV-backed. It also recognizes registry aliases, which do not constitute
// the exact registration required for an action.
func (p *DDEVSourcePass) RegistryBacks(root string) (bool, bool) {
	p.load()
	if p.backingRoots == nil {
		p.backingRoots = map[string]bool{}
		var rows map[string]struct {
			Approot string `yaml:"approot"`
		}
		switch p.registryReadProblem {
		case "missing":
			p.backingKnown = true
		case "":
			p.backingKnown = yaml.Unmarshal(p.registryData, &rows) == nil
		}
		for _, row := range rows {
			if row.Approot == "" {
				p.backingKnown = false
				break
			}
			p.backingRoots[filepath.Clean(row.Approot)] = true
			if resolved, err := filepath.EvalSymlinks(row.Approot); err == nil {
				p.backingRoots[resolved] = true
			}
		}
	}
	return p.backingKnown && p.backingRoots[root], p.backingKnown
}

func (p *DDEVSourcePass) Read(root string) DDEVSourceFacts {
	if !projectRoot(root) {
		return emptyDDEVFacts()
	}
	return p.read(root, pathSource{root: root})
}

func (p *DDEVSourcePass) read(root string, files sourceFiles) DDEVSourceFacts {
	facts := emptyDDEVFacts()
	if facts.GlobalConfigProblem = globalOverridesAbsent(p.directory); facts.GlobalConfigProblem != "" {
		return facts
	}
	p.load()
	facts, _, _ = readProjectSource(p.global, files, false)
	if problem := globalOverridesAbsent(p.directory); problem != "" {
		return DDEVSourceFacts{GlobalConfigProblem: problem}
	}
	facts.Registered = facts.Decided && registeredExactly(p.registry, facts.Name, root)
	return facts
}

func readDDEVSourceFiles(directory string, files sourceFiles) DDEVSourceFacts {
	return (&DDEVSourcePass{directory: directory}).read("", files)
}

// sourceFiles is the boundary through which the project's own DDEV source
// files are read. Names are relative to the project root and slash
// separated, such as ".ddev/config.yaml"; read answers with ReadBounded's
// problems under MaxConfigBytes. overrides and overlays list the override
// files and Compose overlays of .ddev in name order, as relative names.
type sourceFiles interface {
	read(name string) ([]byte, string)
	overrides() ([]string, bool)
	overlays() ([]string, bool)
}

// pathSource reads below a root by path, as every direct root is read.
type pathSource struct{ root string }

func (p pathSource) read(name string) ([]byte, string) {
	return ReadBounded(filepath.Join(p.root, filepath.FromSlash(name)), MaxConfigBytes)
}

func (p pathSource) overrides() ([]string, bool) { return p.relative(overrideFiles(p.root)) }

func (p pathSource) overlays() ([]string, bool) { return p.relative(composeOverlays(p.root)) }

func filterWebCommandNames(names []string) ([]string, bool) {
	out := []string{}
	for _, name := range names {
		if !webCommandNamePattern.MatchString(name) {
			continue
		}
		out = append(out, name)
		if len(out) > maxWebCommands {
			return nil, false
		}
	}
	sort.Strings(out)
	return out, true
}

func readExecutableWebCommandFromDir(dir platform.SourceDirectory, name string) ([]byte, string) {
	if cat, ok := dir.(platform.CatalogueDirectory); ok {
		file, outcome := cat.OpenRegular(name)
		switch outcome {
		case platform.Found:
		case platform.Gone:
			return nil, "missing"
		case platform.Denied:
			return nil, "denied"
		default:
			return nil, "invalid"
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			return nil, "invalid"
		}
		if info.Size() > MaxConfigBytes {
			return nil, "limit"
		}
		data, err := io.ReadAll(io.LimitReader(file, MaxConfigBytes+1))
		if err != nil {
			return nil, "invalid"
		}
		if int64(len(data)) > MaxConfigBytes {
			return nil, "limit"
		}
		return data, ""
	}
	data, outcome := dir.ReadFile(name, MaxConfigBytes)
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

func openContainedWebCommandsDir(root string) (dir platform.SourceDirectory, closeAll func(), problem string) {
	opened, outcome := containedDirectories.OpenRoot(context.Background(), root)
	if outcome != platform.Found || opened == nil {
		return nil, func() {}, "invalid"
	}
	handles := []platform.Directory{opened}
	cleanup := func() {
		for i := len(handles) - 1; i >= 0; i-- {
			handles[i].Close()
		}
	}
	cur, ok := opened.(platform.SourceDirectory)
	if !ok {
		cleanup()
		return nil, func() {}, "invalid"
	}
	for _, component := range []string{".ddev", "commands", "web"} {
		next, outcome := cur.OpenChild(component)
		if outcome == platform.Gone {
			cleanup()
			return nil, func() {}, "missing"
		}
		if outcome != platform.Found || next == nil {
			cleanup()
			return nil, func() {}, "invalid"
		}
		handles = append(handles, next)
		src, ok := next.(platform.SourceDirectory)
		if !ok {
			cleanup()
			return nil, func() {}, "invalid"
		}
		cur = src
	}
	return cur, cleanup, ""
}

func (p pathSource) webCommands() ([]string, bool) {
	if containedDirectories != nil {
		dir, cleanup, problem := openContainedWebCommandsDir(p.root)
		defer cleanup()
		if problem == "missing" {
			return nil, true
		}
		if problem != "" {
			return nil, false
		}
		names, outcome := dir.Names(maxConfigEntries)
		if outcome != platform.Found {
			return nil, false
		}
		return filterWebCommandNames(names)
	}
	for _, rel := range []string{".ddev", filepath.Join(".ddev", "commands"), filepath.Join(".ddev", "commands", "web")} {
		info, err := os.Lstat(filepath.Join(p.root, rel))
		if errors.Is(err, os.ErrNotExist) {
			return nil, true
		}
		if err != nil || !info.IsDir() {
			return nil, false
		}
	}
	directory, err := openNoFollowReadOnly(filepath.Join(p.root, ".ddev", "commands", "web"))
	if err != nil {
		return nil, false
	}
	defer directory.Close()
	stat, err := directory.Stat()
	if err != nil || !stat.IsDir() {
		return nil, false
	}
	names, err := directory.Readdirnames(maxConfigEntries + 1)
	if (err != nil && !errors.Is(err, io.EOF)) || len(names) > maxConfigEntries {
		return nil, false
	}
	return filterWebCommandNames(names)
}

func readRegularExecutableNoFollow(path string, limit int64) ([]byte, string) {
	file, err := openNoFollowReadOnly(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, "missing"
	case errors.Is(err, os.ErrPermission):
		return nil, "denied"
	case err != nil:
		return nil, "invalid"
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return nil, "invalid"
	}
	if info.Size() > limit {
		return nil, "limit"
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, "invalid"
	}
	if int64(len(data)) > limit {
		return nil, "limit"
	}
	return data, ""
}

func (p pathSource) readWebCommand(name string) ([]byte, string) {
	if !webCommandNamePattern.MatchString(name) {
		return nil, "invalid"
	}
	if containedDirectories != nil {
		dir, cleanup, problem := openContainedWebCommandsDir(p.root)
		defer cleanup()
		if problem != "" {
			return nil, problem
		}
		return readExecutableWebCommandFromDir(dir, name)
	}
	for _, rel := range []string{".ddev", filepath.Join(".ddev", "commands"), filepath.Join(".ddev", "commands", "web")} {
		info, err := os.Lstat(filepath.Join(p.root, rel))
		if err != nil || !info.IsDir() {
			return nil, "invalid"
		}
	}
	return readRegularExecutableNoFollow(filepath.Join(p.root, ".ddev", "commands", "web", name), MaxConfigBytes)
}

func (p pathSource) relative(files []string, ok bool) ([]string, bool) {
	if !ok {
		return nil, false
	}
	out := []string{}
	for _, file := range files {
		relative, err := filepath.Rel(p.root, file)
		if err != nil {
			return nil, false
		}
		out = append(out, filepath.ToSlash(relative))
	}
	return out, true
}

// listedPathSource shares one bounded directory listing between the
// config and Compose checks of a single idle project.
type listedPathSource struct {
	pathSource
	names []string
	known bool
}

func listProjectSource(root string) listedPathSource {
	files := listedPathSource{pathSource: pathSource{root: root}}
	directory, err := os.OpenFile(filepath.Join(root, ".ddev"), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return files
	}
	defer directory.Close()
	if info, err := directory.Stat(); err != nil || !info.IsDir() {
		return files
	}
	files.names, err = directory.Readdirnames(maxConfigEntries + 1)
	files.known = (err == nil || errors.Is(err, io.EOF)) && len(files.names) <= maxConfigEntries
	return files
}

func (p listedPathSource) overrides() ([]string, bool) {
	return sourceNames(p.names, p.known, "config.*.y*ml", MaxOverrideFiles)
}

func (p listedPathSource) overlays() ([]string, bool) {
	return sourceNames(p.names, p.known, "docker-compose.*.y*ml", MaxComposeOverlays)
}

func sourceNames(names []string, known bool, pattern string, limit int) ([]string, bool) {
	if !known {
		return nil, false
	}
	var files []string
	for _, name := range names {
		if matched, _ := filepath.Match(pattern, name); matched {
			files = append(files, ".ddev/"+name)
		}
	}
	if len(files) > limit {
		return nil, false
	}
	sort.Strings(files)
	return files, true
}

func emptyDDEVFacts() DDEVSourceFacts {
	return DDEVSourceFacts{TLD: "ddev.site", HTTPPort: "80", HTTPSPort: "443", AdditionalHostnames: []string{}}
}

// readProjectSource reads each project input once. Idle observation needs
// locality and admission facts, while actions and declarations also bind
// the full source digest and application commands.
func readProjectSource(global []yamlEntry, files sourceFiles, idle bool) (DDEVSourceFacts, projectFacts, bool) {
	facts := emptyDDEVFacts()
	var digest hash.Hash
	if !idle {
		digest = sha256.New()
		fmt.Fprint(digest, "global-overrides-absent\x00")
	}
	decided, local, hooksAbsent, viteDecided, webMountClean := true, true, true, true, true
	// values are every effective VITE_SERVER_URI found; declared counts those
	// of the project's own effective web_environment, the only source of the
	// setting.
	values, declared := []string{}, 0
	// apply reads the keys every file is checked for on its own: the bind
	// flags and hooks of any file count, and later router values win.
	apply := func(entries []yamlEntry, project bool) {
		if !project {
			exposed, ok := setting(entries, "router_bind_all_interfaces")
			local = local && ok && exposed != "true"
			decided = decided && ok
		}
		for name, target := range map[string]*string{"router_http_port": &facts.HTTPPort, "router_https_port": &facts.HTTPSPort} {
			switch value, set, ok := portSetting(entries, name); {
			case !ok:
				decided = false
			case set:
				*target = value
			}
		}
		switch tld, ok := textSetting(entries, "project_tld"); {
		case !ok:
			decided = false
		case tld != "":
			facts.TLD = tld
		}
		hooksAbsent = hooksAbsent && noHooks(entries)
	}
	var found []string
	if global != nil {
		apply(global, false)
		// DDEV's own rewritten state stays outside the source digest.
		if hooks, _ := field(global, "hooks"); hooks != nil && !idle {
			data, err := yaml.Marshal(hooks)
			if err != nil {
				return facts, projectFacts{}, false
			}
			recordFile(digest, "global/hooks", data)
		}
		var ok bool
		found, ok = environmentValues(global, "VITE_SERVER_URI")
		viteDecided = viteDecided && ok
		values = append(values, found...)
	}
	project, known := readProjectFiles(files, func(file string, data []byte, entries []yamlEntry) {
		recordFile(digest, file, data)
		apply(entries, true)
	})
	if !known || global == nil {
		return facts, project, known
	}
	facts.Name = project.name
	local = local && !project.exposed
	decided = decided && project.hostsDecided
	facts.AdditionalHostnames = append(facts.AdditionalHostnames, project.hosts...)
	viteDecided = viteDecided && project.viteDecided
	values = append(values, project.vite...)
	declared = len(project.vite)
	overlays, listed := files.overlays()
	if !listed {
		decided = false
	}
	for _, file := range overlays {
		data, problem := files.read(file)
		if problem != "" {
			decided = false
			continue
		}
		recordFile(digest, file, data)
		local = local && composeLocal(data)
		webMountClean = webMountClean && composeWebMountSafe(data)
	}
	// Environment files set web container values as well; they are hashed
	// and searched for the one named setting, nothing else is read out.
	for _, name := range []string{".env", ".env.web"} {
		file := ".ddev/" + name
		switch data, problem := files.read(file); problem {
		case "":
			recordFile(digest, file, data)
			found, ok := environmentFileValues(data, "VITE_SERVER_URI")
			viteDecided = viteDecided && ok
			values = append(values, found...)
		case "missing":
			if !idle {
				fmt.Fprintf(digest, "absent\x00%s\x00", name)
			}
		default:
			decided = false
		}
	}
	if !idle {
		facts.WebCommands = map[string]bool{}
		vite := ".ddev/commands/web/vite"
		if data, problem := files.read(vite); problem == "" {
			facts.ViteCommand = true
			recordFile(digest, vite, data)
		} else {
			fmt.Fprintf(digest, "absent\x00vite\x00%s\x00", problem)
		}
		ghost := ".ddev/commands/web/ghost-start-prepared"
		if data, problem := files.read(ghost); problem == "" {
			facts.GhostPrepared = true
			recordFile(digest, ghost, data)
		} else {
			fmt.Fprintf(digest, "absent\x00ghost-start-prepared\x00%s\x00", problem)
		}
		// WebCommands is populated strictly through the anchored no-follow
		// executable reader (including vite and ghost-start-prepared) so
		// symlinked command directories or non-executable files are never
		// admitted for .aid.yml PhaseApp exec dispatch.
		if lister, ok := files.(interface {
			webCommands() ([]string, bool)
			readWebCommand(name string) ([]byte, string)
		}); ok {
			if names, listed := lister.webCommands(); listed {
				for _, name := range names {
					if data, problem := lister.readWebCommand(name); problem == "" {
						facts.WebCommands[name] = true
						if name != "vite" && name != "ghost-start-prepared" {
							recordFile(digest, ".ddev/commands/web/"+name, data)
						}
					}
				}
			}
		}
	}
	if len(facts.AdditionalHostnames) > maxAdditionalHosts || len(values) > maxEnvironmentValues {
		decided = false
	}
	for _, value := range values {
		if value == "" || strings.ContainsAny(value, "$`\\ \t") || (facts.ViteServerURI != "" && value != facts.ViteServerURI) {
			viteDecided = false
		}
		facts.ViteServerURI = value
	}
	// The global file and the environment files may only confirm the
	// project's literal: a value they set alone is not the declared one.
	if len(values) > 0 && declared == 0 {
		viteDecided = false
	}
	if !viteDecided {
		facts.ViteServerURI = ""
	}
	facts.Decided, facts.LocalOnly, facts.HooksAbsent, facts.ViteServerDecided, facts.WebMountClean = decided, decided && local, decided && hooksAbsent, decided && viteDecided, decided && webMountClean
	if !idle {
		fmt.Fprintf(digest, "global\x00%t\x00%t\x00%t\x00%s\x00%s\x00%s\x00%s\x00%s\x00", facts.Decided, facts.LocalOnly, facts.HooksAbsent, facts.TLD, facts.HTTPPort, facts.HTTPSPort,
			strings.Join(facts.AdditionalHostnames, ","), facts.ViteServerURI)
		facts.Digest = hex.EncodeToString(digest.Sum(nil))
	}
	return facts, project, known
}

// recordFile records one file by its name relative to the root.
func recordFile(digest hash.Hash, name string, data []byte) {
	if digest == nil {
		return
	}
	sum := sha256.Sum256(data)
	fmt.Fprintf(digest, "file\x00%s\x00%x\x00", name, sum)
}

// portSetting reads one router port: absent or null is unset, a plain string
// or integer of a valid port is set, anything else is undecided.
func portSetting(entries []yamlEntry, name string) (value string, set, decided bool) {
	node, unique := field(entries, name)
	switch {
	case !unique:
		return "", false, false
	case node == nil || (node.Kind == yaml.ScalarNode && node.Tag == "!!null"):
		return "", false, true
	case node.Kind != yaml.ScalarNode || (node.Tag != "!!str" && node.Tag != "!!int"):
		return "", false, false
	}
	port, err := strconv.Atoi(node.Value)
	if err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != node.Value {
		return "", false, false
	}
	return node.Value, true, true
}

// noHooks reports whether a file's hooks are absent, null or an empty
// mapping. An undecidable key is not absence.
func noHooks(entries []yamlEntry) bool {
	node, unique := field(entries, "hooks")
	switch {
	case !unique:
		return false
	case node == nil || (node.Kind == yaml.ScalarNode && node.Tag == "!!null"):
		return true
	}
	return node.Kind == yaml.MappingNode && len(node.Content) == 0
}

// hostItems reads the names of one additional_hostnames list.
func hostItems(node *yaml.Node) ([]string, bool) {
	out := []string{}
	for _, item := range node.Content {
		if item.Kind != yaml.ScalarNode || item.Tag != "!!str" || !text(item.Value, 253) {
			return nil, false
		}
		out = append(out, strings.ToLower(item.Value))
	}
	return out, true
}

// environmentValues returns the values the web_environment list of one file
// sets for one name.
func environmentValues(entries []yamlEntry, name string) ([]string, bool) {
	node, unique := field(entries, "web_environment")
	switch {
	case !unique:
		return nil, false
	case node == nil || (node.Kind == yaml.ScalarNode && node.Tag == "!!null"):
		return nil, true
	case node.Kind != yaml.SequenceNode:
		return nil, false
	}
	return environmentItems(node, name)
}

// environmentItems returns the values one web_environment list sets for one
// name. An item that is not plain text could set it and is undecided.
func environmentItems(node *yaml.Node, name string) ([]string, bool) {
	out := []string{}
	for _, item := range node.Content {
		if item.Kind != yaml.ScalarNode || item.Tag != "!!str" {
			return nil, false
		}
		if value, ok := strings.CutPrefix(item.Value, name+"="); ok {
			out = append(out, value)
		}
	}
	return out, true
}

// environmentFileValues returns the values an environment file sets for one
// name. A quoted value counts without its quotes; an export prefix or
// surrounding space is undecided.
func environmentFileValues(data []byte, name string) ([]string, bool) {
	out := []string{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if !strings.Contains(line, name) {
			continue
		}
		value, ok := strings.CutPrefix(line, name+"=")
		if !ok {
			return nil, false
		}
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		out = append(out, value)
	}
	return out, true
}

// composeOverlays lists .ddev/docker-compose.*.y*ml of one project in name
// order, the source overlays DDEV loads. Generated files start with a dot
// and do not match.
func composeOverlays(root string) ([]string, bool) {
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
		if matched, _ := filepath.Match("docker-compose.*.y*ml", name); matched {
			files = append(files, filepath.Join(root, ".ddev", name))
		}
	}
	if len(files) > MaxComposeOverlays {
		return nil, false
	}
	sort.Strings(files)
	return files, true
}

func null(node *yaml.Node) bool {
	return node == nil || (node.Kind == yaml.ScalarNode && node.Tag == "!!null")
}

// sourceMapping is yamlMapping for the files whose named keys decide an
// eligibility proof. DDEV decodes them with merge keys applied, so a key
// set through a merge, an alias, an explicit tag or a repeated key would not
// be the key these readers see. Any of them, at any depth, makes the file
// undecided rather than read around.
func sourceMapping(data []byte) ([]yamlEntry, bool) {
	var document yaml.Node
	if yaml.Unmarshal(data, &document) != nil {
		return nil, false
	}
	if document.Kind == 0 {
		return []yamlEntry{}, true
	}
	if document.Kind != yaml.DocumentNode || len(document.Content) != 1 || !plain(document.Content[0], 1) || !literal(document.Content[0]) {
		return nil, false
	}
	return mappingEntries(document.Content[0])
}

// literal reports whether node and everything below it is plain data: no
// anchor or alias, no explicit tag, no merge key, only string keys and no key
// twice in one mapping, compared without case as the readers compare.
func literal(node *yaml.Node) bool {
	if node.Kind == yaml.AliasNode || node.Anchor != "" || node.Style&yaml.TaggedStyle != 0 {
		return false
	}
	if node.Kind == yaml.MappingNode {
		if len(node.Content)%2 != 0 {
			return false
		}
		seen := map[string]bool{}
		for i := 0; i < len(node.Content); i += 2 {
			key := node.Content[i]
			name := strings.ToLower(key.Value)
			if key.Kind != yaml.ScalarNode || key.Tag != "!!str" || key.Value == "<<" || seen[name] {
				return false
			}
			seen[name] = true
		}
	}
	for _, child := range node.Content {
		if !literal(child) {
			return false
		}
	}
	return true
}

// composeLocal is the structural check of one overlay: no ports beyond bare
// container ports, no network mode, no include or extends and no external network. Aliases,
// merge keys, tags such as Compose's !reset and !override, and repeated keys
// could hide or change these keys and are refused. Nothing is
// interpolated or evaluated; container-only expose stays allowed.
func composeLocal(data []byte) bool {
	var document yaml.Node
	if yaml.Unmarshal(data, &document) != nil {
		return false
	}
	if document.Kind == 0 {
		return true
	}
	if document.Kind != yaml.DocumentNode || len(document.Content) != 1 || !plain(document.Content[0], 1) || !literal(document.Content[0]) {
		return false
	}
	top, ok := mappingEntries(document.Content[0])
	if !ok {
		return false
	}
	for _, entry := range top {
		switch entry.key {
		case "include":
			if !null(entry.value) {
				return false
			}
		case "services":
			services, ok := mappingEntries(entry.value)
			if !ok {
				return false
			}
			for _, service := range services {
				members, ok := mappingEntries(service.value)
				if !ok {
					return false
				}
				for _, member := range members {
					switch member.key {
					case "ports":
						if !null(member.value) && !barePorts(member.value) {
							return false
						}
					case "network_mode", "extends":
						if !null(member.value) {
							return false
						}
					}
				}
			}
		case "networks":
			networks, ok := mappingEntries(entry.value)
			if !ok {
				return false
			}
			for _, network := range networks {
				members, ok := mappingEntries(network.value)
				if !ok {
					return false
				}
				for _, member := range members {
					if member.key == "external" && !null(member.value) && !(member.value.Tag == "!!bool" && strings.EqualFold(member.value.Value, "false")) {
						return false
					}
				}
			}
		}
	}
	return true
}

// barePorts accepts a Compose ports list of container ports only, empty or
// with at most maxComposePorts items, each a plain integer or a decimal
// string from 1 to 65535. DDEV 1.25.5's Compose postprocessing gives such a
// port the host address of its engine, 127.0.0.1 on the verified local Unix
// engine; that engine is verified separately before every manager action. A
// host address, a host port, a range, a protocol, interpolation and the long
// syntax are refused.
func barePorts(node *yaml.Node) bool {
	if node.Kind != yaml.SequenceNode || len(node.Content) > maxComposePorts {
		return false
	}
	for _, item := range node.Content {
		if item.Kind != yaml.ScalarNode || (item.Tag != "!!int" && item.Tag != "!!str") {
			return false
		}
		port, err := strconv.Atoi(item.Value)
		if err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != item.Value {
			return false
		}
	}
	return true
}

// composeWebMountSafe reports whether a Compose overlay leaves the web
// container's /var/www/html/.ddev/commands/web path unshadowed. Any
// volumes_from on the web service, any undecidable/interpolated volume target,
// or any mount whose cleaned target is an ancestor of or inside
// /var/www/html/.ddev/commands/web returns false.
func composeWebMountSafe(data []byte) bool {
	var document yaml.Node
	if yaml.Unmarshal(data, &document) != nil {
		return false
	}
	if document.Kind == 0 {
		return true
	}
	if document.Kind != yaml.DocumentNode || len(document.Content) != 1 || !plain(document.Content[0], 1) || !literal(document.Content[0]) {
		return false
	}
	top, ok := mappingEntries(document.Content[0])
	if !ok {
		return false
	}
	for _, entry := range top {
		if entry.key != "services" || null(entry.value) {
			continue
		}
		services, ok := mappingEntries(entry.value)
		if !ok {
			return false
		}
		for _, service := range services {
			if service.key != "web" || null(service.value) {
				continue
			}
			members, ok := mappingEntries(service.value)
			if !ok {
				return false
			}
			for _, member := range members {
				switch member.key {
				case "volumes_from":
					if !null(member.value) {
						return false
					}
				case "volumes":
					if !null(member.value) && !webVolumesSafe(member.value) {
						return false
					}
				case "tmpfs":
					if !null(member.value) && !webTmpfsSafe(member.value) {
						return false
					}
				}
			}
		}
	}
	return true
}

func webVolumesSafe(node *yaml.Node) bool {
	if node.Kind != yaml.SequenceNode || len(node.Content) > maxComposePorts {
		return false
	}
	for _, item := range node.Content {
		var target string
		switch item.Kind {
		case yaml.ScalarNode:
			if item.Tag != "!!str" || strings.Contains(item.Value, "$") {
				return false
			}
			parts := strings.Split(item.Value, ":")
			switch len(parts) {
			case 1:
				target = parts[0]
			case 2, 3:
				target = parts[1]
			default:
				return false
			}
		case yaml.MappingNode:
			fields, ok := mappingEntries(item)
			if !ok {
				return false
			}
			for _, field := range fields {
				if field.key == "target" {
					if field.value.Kind != yaml.ScalarNode || field.value.Tag != "!!str" || strings.Contains(field.value.Value, "$") {
						return false
					}
					target = field.value.Value
				}
			}
			if target == "" {
				return false
			}
		default:
			return false
		}
		if !webMountTargetSafe(target) {
			return false
		}
	}
	return true
}

func webTmpfsSafe(node *yaml.Node) bool {
	checkEntry := func(item *yaml.Node) bool {
		if item.Kind != yaml.ScalarNode || item.Tag != "!!str" || strings.Contains(item.Value, "$") {
			return false
		}
		target := item.Value
		if idx := strings.IndexByte(target, ':'); idx >= 0 {
			target = target[:idx]
		}
		return webMountTargetSafe(target)
	}
	switch node.Kind {
	case yaml.ScalarNode:
		return checkEntry(node)
	case yaml.SequenceNode:
		if len(node.Content) > maxComposePorts {
			return false
		}
		for _, item := range node.Content {
			if !checkEntry(item) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func webMountTargetSafe(target string) bool {
	if !strings.HasPrefix(target, "/") || strings.Contains(target, "\\") {
		return false
	}
	cleaned := path.Clean(target)
	const scriptDir = "/var/www/html/.ddev/commands/web"
	// Refuse if cleaned is an ancestor of scriptDir (including / and
	// /var/www/html), equals scriptDir, or mounts inside scriptDir.
	return cleaned != "/" && cleaned != scriptDir &&
		!strings.HasPrefix(scriptDir, cleaned+"/") &&
		!strings.HasPrefix(cleaned, scriptDir+"/")
}
