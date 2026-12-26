//go:build unix

package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/jochenrieger/aid/internal/adapters"
	"github.com/jochenrieger/aid/internal/platform"
	"go.yaml.in/yaml/v3"
)

// Open-source local server manifests (.aid.yml / aid.yml) and neutral
// SurfaceProvider discovery (plan 033 slice 5).

const (
	aidManifestPrimary   = ".aid.yml"
	aidManifestSecondary = "aid.yml"
	aidManifestSchema    = "aid/v1"

	maxAidEnvEntries   = 16
	maxAidEnvValueLen  = 2048
	maxAidYAMLDepth    = 16
	maxAidStartSeconds = 1800
	maxAidStopSeconds  = 600
)

var (
	extensionManifestName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}\.aid\.yml$`)
	aidEnvNamePattern     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	aidWebCmdPattern      = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	aidBlockedEnvKeys     = map[string]bool{
		"PATH":                               true,
		"HOME":                               true,
		"USER":                               true,
		"LOGNAME":                            true,
		"TMPDIR":                             true,
		"IFS":                                true,
		"ENV":                                true,
		"BASH_ENV":                           true,
		"CDPATH":                             true,
		"SHELLOPTS":                          true,
		"BASHOPTS":                           true,
		"PS4":                                true,
		"PROMPT_COMMAND":                     true,
		"COREPACK_ENABLE_NETWORK":            true,
		"PNPM_CONFIG_PM_ON_FAIL":             true,
		"PNPM_CONFIG_VERIFY_DEPS_BEFORE_RUN": true,
	}
	aidBlockedEnvPrefixes = []string{"DOCKER_", "DDEV_", "DYLD_", "LD_"}
)

// ProjectRoot identifies one canonical checkout root known to the control
// supervisor, decoupled from any specific catalogue format.
type ProjectRoot struct {
	ID          string
	RecordKey   string
	Root        string
	NestedRoots []string
}

// SurfaceContext supplies per-pass read-only helpers to a SurfaceProvider.
type SurfaceContext struct {
	Path        string
	AllRoots    []string
	Directories platform.DirectoryReader

	evidence    func(root string) (backed, known bool)
	facts       func(root string) adapters.DDEVSourceFacts
	nestedFacts func(root string, directory fileIdentity) adapters.DDEVSourceFacts
	manager     func() (ddevManager, bool)
}

func (sc *SurfaceContext) DDEVEvidence(root string) (bool, bool) {
	if sc == nil || sc.evidence == nil {
		return false, false
	}
	return sc.evidence(root)
}

func (sc *SurfaceContext) DDEVFacts(root string) (adapters.DDEVSourceFacts, bool) {
	if sc == nil || sc.facts == nil {
		return adapters.DDEVSourceFacts{}, false
	}
	return sc.facts(root), true
}

func (sc *SurfaceContext) DDEVManager() (ddevManager, bool) {
	if sc == nil || sc.manager == nil {
		return ddevManager{}, false
	}
	return sc.manager()
}

// SurfaceProvider resolves trusted control records inside the supervisor.
// Returning handled=true stops
// lower-priority fallback providers (such as zero-config .ddev/config.yaml
// detection) from running for the same root.
type SurfaceProvider interface {
	Name() string
	Surfaces(ctx context.Context, project ProjectRoot, env *SurfaceContext) (records []Installed, handled bool, err error)
}

// SetSurfaceProviders overrides the SurfaceProvider chain used by a catalogue
// source configured on Config. Passing no providers restores the defaults.
func (c *Config) SetSurfaceProviders(providers ...SurfaceProvider) {
	if source, ok := c.Source.(*catalogueSource); ok {
		source.mu.Lock()
		defer source.mu.Unlock()
		if len(providers) == 0 {
			source.providers = nil
		} else {
			source.providers = append([]SurfaceProvider(nil), providers...)
		}
	}
}

// DefaultSurfaceProviders returns the standard open-source provider chain:
// .aid.yml / aid.yml first, then legacy PROJECT.yml, then zero-config
// .ddev/config.yaml detection. An external catalogue has no detection.
func DefaultSurfaceProviders(legacy *catalogueSource, extensions ...SurfaceProvider) []SurfaceProvider {
	providers := append([]SurfaceProvider{aidManifestProvider{}}, extensions...)
	if legacy != nil {
		providers = append(providers, projectYMLProvider{source: legacy})
	}
	if legacy == nil || !legacy.declaredOnly {
		providers = append(providers, autoDDEVProvider{})
	}
	return providers
}

// safeAidEnvName enforces the strict environment allowlist for .aid.yml
// command servers.
func safeAidEnvName(name string) bool {
	if !aidEnvNamePattern.MatchString(name) {
		return false
	}
	upper := strings.ToUpper(name)
	if aidBlockedEnvKeys[upper] {
		return false
	}
	for _, prefix := range aidBlockedEnvPrefixes {
		if strings.HasPrefix(upper, prefix) {
			return false
		}
	}
	return true
}

func safeAidEnvValue(value string) bool {
	if len(value) > maxAidEnvValueLen || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// readRootRegularFile opens one named file directly below root without
// following ancestor or leaf symlinks and without blocking, checking user
// ownership, write permissions and size limit on the held descriptor.
func readRootRegularFile(ctx context.Context, dirs platform.DirectoryReader, root, name string, limit int64) ([]byte, error) {
	if dirs != nil {
		opened, outcome := dirs.OpenRoot(ctx, root)
		if outcome == platform.Gone {
			return nil, errMissing
		}
		if outcome != platform.Found || opened == nil {
			return nil, errRootUnsafe
		}
		defer opened.Close()
		if cat, ok := opened.(platform.CatalogueDirectory); ok {
			file, fOutcome := cat.OpenRegular(name)
			switch fOutcome {
			case platform.Gone:
				return nil, errMissing
			case platform.Found:
			default:
				return nil, errUnsafe
			}
			defer file.Close()
			return readCommandManifest(file, limit, nil)
		}
	}
	fd, err := syscall.Open(filepath.Join(root, name), syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, syscall.ENOENT) {
			return nil, errMissing
		}
		return nil, errUnsafe
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	return readCommandManifest(file, limit, nil)
}

func readCommandManifest(file *os.File, limit int64, scratch []byte) ([]byte, error) {
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || !ownedBy(info, os.Getuid()) || info.Mode().Perm()&0022 != 0 || !platform.FileHasNoWriteACL(file) || info.Size() > limit {
		return nil, errUnsafe
	}
	buffer := bytes.NewBuffer(scratch[:0])
	buffer.Grow(int(info.Size()) + bytes.MinRead)
	_, err = buffer.ReadFrom(io.LimitReader(file, limit+1))
	data := buffer.Bytes()
	if err != nil || int64(len(data)) > limit {
		return nil, errUnsafe
	}
	return data, nil
}

// errRootUnsafe is errUnsafe for the project folder itself: whether it holds
// the named file is then unknown.
var errRootUnsafe = fmt.Errorf("project root: %w", errUnsafe)

type aidServerDecl struct {
	id           string
	label        string
	serverType   string // "command" or "ddev"
	disabled     bool
	url          string
	command      string
	argv         []string
	cwd          string
	env          map[string]string
	health       []string
	healthSet    bool
	startSeconds int
	stopSeconds  int
	webCommand   string
	skipHooks    bool
}

type aidManifest struct {
	disabled bool
	servers  []aidServerDecl
	usable   bool
	// problem is the fixed note of an unusable manifest that is more precise
	// than noteManifestInvalid, or "".
	problem string
}

// Fixed notes of a manifest, or of a server in it, that offers no controls.
// They name the kind of problem only: no field, value, path or server name of
// the file is ever part of one.
const (
	noteProjectFolder    = "AID could not open it safely, so it did not look for server settings."
	noteManifestFile     = "It must be a regular file that you own and that others cannot change."
	noteManifestSyntax   = "It is not valid YAML."
	noteManifestField    = "It contains a field that AID does not know."
	noteManifestInvalid  = "It has a missing, repeated or invalid setting."
	noteManifestDecoder  = "Its format was not accepted."
	noteManifestCwd      = "The cwd folder of a server is missing or not inside this project."
	noteManifestAddress  = "The url or health address of a server is not a valid local address."
	noteManifestManager  = "A server command names DDEV. Use type: ddev instead."
	noteManifestTooLarge = "It declares too many addresses, or a command that is too long."
)

// projectFolderLabel stands for the file name when the folder of a project
// could not be opened, so that no file is named that nobody found.
const projectFolderLabel = "the project folder"

// manifestProblem is the record of a project whose manifest offers no controls
// for a reason the user can fix. It is shown and never enters the supervisor's
// entries, so nothing can be started or stopped through it. Its surface ID is
// no valid declared ID.
func manifestProblem(project ProjectRoot, file, note string) Installed {
	return Installed{
		ID:         EnrollmentID(project.RecordKey, aidManifestPrimary),
		Enrollment: Enrollment{RecordKey: project.RecordKey, SurfaceID: aidManifestPrimary, Label: file, Manager: ManagerCommand},
		problem:    note,
	}
}

func aidYAMLPlain(node *yaml.Node, depth int) bool {
	if node == nil || depth > maxAidYAMLDepth || node.Kind == yaml.AliasNode || node.Anchor != "" || node.Style&yaml.TaggedStyle != 0 {
		return false
	}
	if node.Kind == yaml.MappingNode {
		if len(node.Content)%2 != 0 {
			return false
		}
		seen := map[string]bool{}
		for i := 0; i < len(node.Content); i += 2 {
			key := node.Content[i]
			if key.Kind != yaml.ScalarNode || key.ShortTag() != "!!str" || key.Value == "<<" || seen[key.Value] {
				return false
			}
			seen[key.Value] = true
		}
	}
	for _, child := range node.Content {
		if !aidYAMLPlain(child, depth+1) {
			return false
		}
	}
	return true
}

func yamlBool(node *yaml.Node) (bool, bool) {
	if node == nil || node.Kind != yaml.ScalarNode || node.ShortTag() != "!!bool" {
		return false, false
	}
	switch strings.ToLower(node.Value) {
	case "true":
		return true, true
	case "false":
		return false, true
	default:
		return false, false
	}
}

func yamlInt(node *yaml.Node, minVal, maxVal int) (int, bool) {
	if node == nil || node.Kind != yaml.ScalarNode || node.ShortTag() != "!!int" {
		return 0, false
	}
	v, err := strconv.Atoi(node.Value)
	if err != nil || v < minVal || v > maxVal || strconv.Itoa(v) != node.Value {
		return 0, false
	}
	return v, true
}

// parseAidManifest strictly decodes a .aid.yml or aid.yml document. Any
// malformed shape, unknown field, alias, duplicate key, or unsafe value makes
// the whole manifest unusable so nothing half-parsed is ever executed.
func parseAidManifest(data []byte) aidManifest {
	if !utf8.Valid(data) {
		return aidManifest{problem: noteManifestSyntax}
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var document yaml.Node
	if err := dec.Decode(&document); err != nil {
		if errors.Is(err, io.EOF) {
			return aidManifest{usable: true}
		}
		return aidManifest{problem: noteManifestSyntax}
	}
	var trailing yaml.Node
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return aidManifest{problem: noteManifestSyntax}
	}
	if document.Kind == 0 {
		return aidManifest{usable: true}
	}
	if document.Kind != yaml.DocumentNode || len(document.Content) != 1 || !aidYAMLPlain(document.Content[0], 1) {
		return aidManifest{}
	}
	root := document.Content[0]
	if root.Kind == yaml.ScalarNode && root.ShortTag() == "!!null" {
		return aidManifest{usable: true}
	}
	top, ok := yamlMap(root)
	if !ok {
		return aidManifest{}
	}
	for key := range top {
		switch key {
		case "schema", "disabled", "servers":
		default:
			return aidManifest{problem: noteManifestField}
		}
	}
	if node := top["schema"]; node != nil {
		schema, ok := yamlText(node)
		if !ok || schema != aidManifestSchema {
			return aidManifest{}
		}
	}
	out := aidManifest{usable: true}
	if node := top["disabled"]; node != nil {
		disabled, ok := yamlBool(node)
		if !ok {
			return aidManifest{}
		}
		out.disabled = disabled
	}
	list := top["servers"]
	if list == nil || (list.Kind == yaml.ScalarNode && list.ShortTag() == "!!null") {
		return out
	}
	if list.Kind != yaml.SequenceNode || len(list.Content) > maxProjectSurfaces {
		return aidManifest{}
	}
	seenIDs := map[string]bool{}
	for _, item := range list.Content {
		members, ok := yamlMap(item)
		if !ok {
			return aidManifest{}
		}
		for key := range members {
			switch key {
			case "id", "label", "type", "disabled", "url", "command", "cwd", "env", "health", "start_seconds", "stop_seconds", "web_command", "skip_hooks":
			default:
				return aidManifest{problem: noteManifestField}
			}
		}
		decl := aidServerDecl{serverType: ManagerCommand, skipHooks: true}
		if node := members["type"]; node != nil {
			t, ok := yamlText(node)
			if !ok || (t != ManagerCommand && t != ManagerDDEV) {
				return aidManifest{}
			}
			decl.serverType = t
		}
		if node := members["disabled"]; node != nil {
			disabled, ok := yamlBool(node)
			if !ok {
				return aidManifest{}
			}
			decl.disabled = disabled
		}
		if node := members["id"]; node != nil {
			id, ok := yamlText(node)
			if !ok || len(id) > 64 || !surfaceSlug.MatchString(id) {
				return aidManifest{}
			}
			decl.id = id
		} else if decl.serverType == ManagerDDEV {
			decl.id = "ddev"
		} else {
			return aidManifest{}
		}
		if seenIDs[decl.id] {
			return aidManifest{}
		}
		seenIDs[decl.id] = true

		if node := members["label"]; node != nil {
			label, ok := yamlText(node)
			if !ok || !plainText(label, 80) {
				return aidManifest{}
			}
			decl.label = label
		} else if decl.serverType == ManagerDDEV {
			decl.label = "DDEV"
		} else {
			decl.label = decl.id
		}

		if node := members["url"]; node != nil {
			u, ok := yamlText(node)
			if !ok || strings.TrimSpace(u) == "" {
				return aidManifest{}
			}
			decl.url = u
		}
		if node := members["start_seconds"]; node != nil {
			v, ok := yamlInt(node, 1, maxAidStartSeconds)
			if !ok {
				return aidManifest{}
			}
			decl.startSeconds = v
		}
		if node := members["stop_seconds"]; node != nil {
			v, ok := yamlInt(node, 1, maxAidStopSeconds)
			if !ok {
				return aidManifest{}
			}
			decl.stopSeconds = v
		}
		if node := members["health"]; node != nil {
			decl.healthSet = true
			switch node.Kind {
			case yaml.SequenceNode:
				if len(node.Content) == 0 || len(node.Content) > maxSurfaceHealth {
					return aidManifest{}
				}
				for _, entry := range node.Content {
					text, ok := yamlText(entry)
					if !ok || strings.TrimSpace(text) == "" {
						return aidManifest{}
					}
					decl.health = append(decl.health, text)
				}
			default:
				text, ok := yamlText(node)
				if !ok || strings.TrimSpace(text) == "" {
					return aidManifest{}
				}
				decl.health = []string{text}
			}
		}

		switch decl.serverType {
		case ManagerCommand:
			if members["web_command"] != nil || members["skip_hooks"] != nil {
				return aidManifest{}
			}
			if !decl.disabled {
				if decl.url == "" || members["command"] == nil {
					return aidManifest{}
				}
			}
			if node := members["command"]; node != nil {
				switch node.Kind {
				case yaml.SequenceNode:
					if len(node.Content) == 0 || len(node.Content) > maxAnchorArgv {
						return aidManifest{}
					}
					argv := make([]string, 0, len(node.Content))
					for _, argNode := range node.Content {
						arg, ok := yamlText(argNode)
						if !ok || len(arg) > maxCommandBytes || !utf8.ValidString(arg) || strings.ContainsRune(arg, 0) {
							return aidManifest{}
						}
						argv = append(argv, arg)
					}
					if argv[0] == "" || managerBinaries[strings.ToLower(filepath.Base(argv[0]))] {
						return aidManifest{}
					}
					decl.argv = argv
				default:
					cmd, ok := yamlText(node)
					if !ok || strings.TrimSpace(cmd) == "" || !commandText(cmd) {
						return aidManifest{}
					}
					decl.command = cmd
				}
			}
			if node := members["cwd"]; node != nil {
				cwd, ok := yamlText(node)
				if !ok || !plainText(cwd, 512) || filepath.IsAbs(cwd) || strings.Contains(cwd, "\\") {
					return aidManifest{}
				}
				cleaned := filepath.Clean(cwd)
				if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
					return aidManifest{}
				}
				decl.cwd = cleaned
			}
			if node := members["env"]; node != nil {
				envMap, ok := yamlMap(node)
				if !ok || len(envMap) > maxAidEnvEntries {
					return aidManifest{}
				}
				decl.env = make(map[string]string, len(envMap))
				for k, vNode := range envMap {
					val, ok := yamlText(vNode)
					if !ok || !safeAidEnvName(k) || !safeAidEnvValue(val) {
						return aidManifest{}
					}
					decl.env[k] = val
				}
			}
		case ManagerDDEV:
			if members["command"] != nil || members["cwd"] != nil || members["env"] != nil {
				return aidManifest{}
			}
			if node := members["web_command"]; node != nil {
				wc, ok := yamlText(node)
				if !ok || !aidWebCmdPattern.MatchString(wc) {
					return aidManifest{}
				}
				decl.webCommand = wc
			}
			if node := members["skip_hooks"]; node != nil {
				skip, ok := yamlBool(node)
				if !ok {
					return aidManifest{}
				}
				decl.skipHooks = skip
			}
		}
		out.servers = append(out.servers, decl)
	}
	return out
}

// resolveAidCwd validates and resolves an optional relative cwd inside root,
// rejecting symlinks that escape root or enter another project's nested root.
func resolveAidCwd(root, rel string, nested []string) (string, bool) {
	if rel == "" || rel == "." {
		return root, true
	}
	joined := filepath.Join(root, rel)
	if !within(root, joined) {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(joined)
	if err != nil || !within(root, resolved) {
		return "", false
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", false
	}
	for _, boundary := range nested {
		if within(boundary, resolved) {
			return "", false
		}
	}
	return resolved, true
}

func defaultDDEVURL(facts adapters.DDEVSourceFacts) string {
	if !facts.Decided || !ddevName.MatchString(facts.Name) || facts.TLD != ddevSupportedProject {
		return ""
	}
	host := strings.ToLower(facts.Name) + "." + facts.TLD
	if facts.HTTPSPort != "" && facts.HTTPSPort != "443" {
		return "https://" + host + ":" + facts.HTTPSPort + "/"
	}
	return "https://" + host + "/"
}

// aidManifestProvider reads .aid.yml (preferred) or aid.yml at a project root.
type aidManifestProvider struct {
	filename string
	decode   func([]byte) ([]byte, error)
}

// UseExtensionManifest registers a build-time decoder before selecting a catalogue.
func (c *Config) UseExtensionManifest(filename string, decode func([]byte) ([]byte, error)) error {
	if !extensionManifestName.MatchString(filename) {
		return errors.New("control-manifest-invalid: need a name such as team.aid.yml")
	}
	c.extension = &aidManifestProvider{filename: filename, decode: decode}
	return nil
}

func (aidManifestProvider) Name() string { return "aid-manifest" }

func (p aidManifestProvider) Surfaces(ctx context.Context, project ProjectRoot, env *SurfaceContext) ([]Installed, bool, error) {
	var dirs platform.DirectoryReader
	if env != nil {
		dirs = env.Directories
	}
	var data []byte
	var err error
	foundFile := ""
	names := []string{aidManifestPrimary, aidManifestSecondary}
	if p.filename != "" {
		names = []string{p.filename}
	}
	for _, name := range names {
		data, err = readRootRegularFile(ctx, dirs, project.Root, name, maxManifestBytes)
		if errors.Is(err, errMissing) {
			continue
		}
		foundFile = name
		break
	}
	if foundFile == "" {
		return nil, false, nil
	}
	if errors.Is(err, errRootUnsafe) {
		return []Installed{manifestProblem(project, projectFolderLabel, noteProjectFolder)}, true, nil
	}
	if err != nil {
		// Present but unreadable/unsafe: claim the root so lower-priority
		// providers never execute around a broken .aid.yml.
		return []Installed{manifestProblem(project, foundFile, noteManifestFile)}, true, nil
	}
	if p.decode != nil {
		data, err = p.decode(data)
		if err != nil || len(data) > maxManifestBytes {
			return []Installed{manifestProblem(project, foundFile, noteManifestDecoder)}, true, nil
		}
	}
	manifest := parseAidManifest(data)
	if !manifest.usable {
		note := manifest.problem
		if note == "" {
			note = noteManifestInvalid
		}
		return []Installed{manifestProblem(project, foundFile, note)}, true, nil
	}
	if manifest.disabled {
		return nil, true, nil
	}
	records, problem := buildAidRecords(project, manifest, env)
	if problem != "" {
		records = append(records, manifestProblem(project, foundFile, problem))
	}
	return records, true, nil
}

// buildAidRecords returns the records of the usable servers and the fixed note
// of the first one that had to be left out, or "".
func buildAidRecords(project ProjectRoot, manifest aidManifest, env *SurfaceContext) (out []Installed, problem string) {
	leaveOut := func(note string) {
		if problem == "" {
			problem = note
		}
	}
	allCommandEndpoints := []Endpoint{}
	addEndpoint := func(list []Endpoint, address string) []Endpoint {
		for _, known := range list {
			if known.URL == address {
				return list
			}
		}
		return append(list, Endpoint{ID: "address", URL: address, Phase: PhaseCommand})
	}
	type cmdCandidate struct {
		decl   aidServerDecl
		cwd    string
		health []string
	}
	var cmdCandidates []cmdCandidate
	var ddevDecls []aidServerDecl

	for _, decl := range manifest.servers {
		if decl.disabled {
			continue
		}
		if decl.serverType == ManagerDDEV {
			ddevDecls = append(ddevDecls, decl)
			continue
		}
		healthInput := decl.health
		if !decl.healthSet {
			healthInput = []string{decl.url}
		}
		health, local := surfaceAddresses(declaredSurface{id: decl.id, url: decl.url, health: healthInput})
		if local {
			for _, addr := range append([]string{decl.url}, health...) {
				allCommandEndpoints = addEndpoint(allCommandEndpoints, addr)
			}
			if decl.command != "" && ddevIntent(decl.command) {
				leaveOut(noteManifestManager)
				continue
			}
			cwd, ok := resolveAidCwd(project.Root, decl.cwd, project.NestedRoots)
			if !ok {
				leaveOut(noteManifestCwd)
				continue
			}
			cmdCandidates = append(cmdCandidates, cmdCandidate{decl: decl, cwd: cwd, health: health})
		} else {
			leaveOut(noteManifestAddress)
			for _, addr := range append([]string{decl.url}, healthInput...) {
				if strings.HasPrefix(addr, "/") {
					continue
				}
				if localAddress(addr) {
					allCommandEndpoints = addEndpoint(allCommandEndpoints, addr)
				}
			}
		}
	}

	out = []Installed{}
	if len(cmdCandidates) > 0 && len(allCommandEndpoints) > maxProjectEndpoints {
		leaveOut(noteManifestTooLarge)
	} else if len(cmdCandidates) > 0 {
		addresses := make([]string, 0, len(allCommandEndpoints))
		for _, ep := range allCommandEndpoints {
			addresses = append(addresses, ep.URL)
		}
		sort.Strings(addresses)
		for _, cand := range cmdCandidates {
			decl := cand.decl
			readiness := []Endpoint{}
			for _, addr := range cand.health {
				readiness = addEndpoint(readiness, addr)
			}
			own := addEndpoint(append([]Endpoint{}, readiness...), decl.url)
			envCopy := map[string]string{}
			envPairs := make([]string, 0, len(decl.env))
			for k, v := range decl.env {
				envCopy[k] = v
				envPairs = append(envPairs, k+"="+v)
			}
			sort.Strings(envPairs)
			// Verify the command + argv + env fits safely within the anchor's
			// serialized payload limit (reserving 4 KiB for base runtime env).
			probePayload, err := json.Marshal(anchorSpec{
				Dir:       cand.cwd,
				DirDevice: 1,
				DirInode:  1,
				Command:   decl.command,
				Argv:      decl.argv,
				Env:       envPairs,
			})
			if err != nil || len(probePayload)+4096 > maxAnchorSpec {
				leaveOut(noteManifestTooLarge)
				continue
			}
			startSec := decl.startSeconds
			if startSec == 0 {
				startSec = sourceStartSeconds
			}
			stopSec := decl.stopSeconds
			if stopSec == 0 {
				stopSec = sourceStopSeconds
			}
			spec := &sourceSpec{
				command:    decl.command,
				argv:       append([]string(nil), decl.argv...),
				env:        envCopy,
				openURL:    decl.url,
				own:        own,
				project:    allCommandEndpoints,
				boundaries: append([]string{}, project.NestedRoots...),
			}
			binding, _ := json.Marshal(struct {
				Origin, RecordKey, Project, Root, Cwd, Surface, Label, Command, URL string
				Argv, Env, Health, Addresses, Boundaries                            []string
				StartSeconds, StopSeconds                                           int
			}{"aid.yml", project.RecordKey, project.ID, project.Root, cand.cwd, decl.id, decl.label, decl.command, decl.url,
				decl.argv, envPairs, cand.health, addresses, spec.boundaries, startSec, stopSec})
			digest := sha256.Sum256(binding)
			out = append(out, Installed{
				ID: EnrollmentID(project.RecordKey, decl.id),
				Enrollment: Enrollment{
					Schema:       EnrollmentSchema,
					RecordKey:    project.RecordKey,
					SurfaceID:    decl.id,
					Label:        decl.label,
					Manager:      ManagerCommand,
					Root:         project.Root,
					Cwd:          cand.cwd,
					Readiness:    readiness,
					StartSeconds: startSec,
					StopSeconds:  stopSec,
				},
				Snapshot: hex.EncodeToString(digest[:]),
				source:   spec,
			})
		}
	}

	if len(ddevDecls) > 0 {
		facts, hasFacts := env.DDEVFacts(project.Root)
		if hasFacts {
			for _, decl := range ddevDecls {
				out = append(out, buildAidDDEVRecord(project, decl, facts, env))
			}
		}
	}
	return out, problem
}

func buildAidDDEVRecord(project ProjectRoot, decl aidServerDecl, facts adapters.DDEVSourceFacts, env *SurfaceContext) Installed {
	primaryURL := decl.url
	if primaryURL == "" {
		primaryURL = defaultDDEVURL(facts)
	}
	healthInput := decl.health
	if !decl.healthSet && primaryURL != "" {
		healthInput = []string{primaryURL}
	}
	spec := &sourceSpec{
		openURL: primaryURL,
		ddev: &ddevSource{
			runHooks:           !decl.skipHooks,
			requireHooksAbsent: false,
			inputs:             facts.Digest,
		},
	}
	blocked := func(reason, note string) {
		if spec.unsupported == "" {
			spec.unsupported = reason
		}
		if note != "" && len(spec.notes) < MaxNotes-1 {
			spec.notes = append(spec.notes, note)
		}
	}
	found, verified := ddevManager{}, false
	if facts.GlobalConfigProblem != "" {
		blocked(ReasonAdmissionIncomplete, noteGlobalOverrides)
	} else {
		identified := facts.Decided && facts.Registered && ddevName.MatchString(facts.Name)
		if !identified {
			blocked(ReasonAdmissionIncomplete, noteIdentity)
		}
		found, verified = env.DDEVManager()
		if !verified {
			blocked(ReasonPrerequisiteMissing, noteManager)
		}
		spec.ddev.identified = identified && verified
	}

	if decl.skipHooks {
		spec.notes = append(spec.notes, noteHooksSkipped)
	} else {
		spec.notes = append(spec.notes, noteHooksEnabled)
	}

	readiness := []Endpoint{}
	webCmd := decl.webCommand
	if facts.GlobalConfigProblem == "" {
		if !facts.LocalOnly {
			blocked(ReasonAdmissionIncomplete, noteNotLocal)
		}
		if webCmd != "" {
			if !facts.WebMountClean {
				blocked(ReasonAdmissionIncomplete, noteWebMountUnsafe)
			}
			if !facts.WebCommands[webCmd] {
				switch webCmd {
				case "vite":
					blocked(ReasonSourceUnavailable, noteViteCommand)
				case ghostCommand:
					blocked(ReasonSourceUnavailable, noteGhostCommand)
				default:
					blocked(ReasonSourceUnavailable, noteAppCommand)
				}
			}
		}
		var ok bool
		readiness, ok = aidDDEVEndpoints(primaryURL, healthInput, webCmd, facts)
		if !ok {
			readiness = []Endpoint{}
			if len(healthInput) == 0 {
				blocked(ReasonSourceUnavailable, noteDDEVNoHealth)
			} else {
				blocked(ReasonSourceUnavailable, noteRouting)
			}
		}
	}

	// All .aid.yml web_command declarations execute via PhaseApp (fixed
	// `ddev [--skip-hooks] exec --service=web --raw -- /var/www/html/.ddev/commands/web/<cmd>`)
	// so --skip-hooks is always parsed and no host/alias dispatch is possible.
	recipe := &DDEVRecipe{
		Executable: found.executable,
		Name:       facts.Name,
		Version:    found.version,
		Path:       env.Path,
		webCommand: webCmd,
	}
	if !ddevName.MatchString(facts.Name) {
		recipe.Name = ""
	}
	urls := make([]string, 0, len(readiness))
	for _, ep := range readiness {
		urls = append(urls, ep.Phase+" "+ep.URL)
	}
	binding, _ := json.Marshal(struct {
		Origin, RecordKey, Project, Root, Surface, Label, URL, Manager, Executable, Resolved, Sum, Inputs, Unsupported, Path, WebCommand string
		RunHooks, Vite, Ghost, Identified                                                                                                bool
		Readiness                                                                                                                        []string
		StartSeconds, StopSeconds                                                                                                        int
	}{"aid.yml", project.RecordKey, project.ID, project.Root, decl.id, decl.label, primaryURL, facts.Name, found.executable, found.resolved,
		found.sum, facts.Digest, spec.unsupported, env.Path, webCmd, spec.ddev.runHooks, recipe.Vite, recipe.ghost, spec.ddev.identified, urls,
		decl.startSeconds, decl.stopSeconds})
	digest := sha256.Sum256(binding)
	return Installed{
		ID: EnrollmentID(project.RecordKey, decl.id),
		Enrollment: Enrollment{
			Schema:       EnrollmentSchema,
			RecordKey:    project.RecordKey,
			SurfaceID:    decl.id,
			Label:        decl.label,
			Manager:      ManagerDDEV,
			Root:         project.Root,
			Cwd:          project.Root,
			DDEV:         recipe,
			Readiness:    readiness,
			StartSeconds: decl.startSeconds,
			StopSeconds:  decl.stopSeconds,
		},
		Resolved:      found.resolved,
		ExecutableSum: found.sum,
		Snapshot:      hex.EncodeToString(digest[:]),
		source:        spec,
	}
}

func aidDDEVEndpoints(primaryURL string, health []string, webCmd string, facts adapters.DDEVSourceFacts) (endpoints []Endpoint, ok bool) {
	if primaryURL == "" || len(health) == 0 || len(health) > maxSurfaceHealth {
		return nil, false
	}
	primary, base, valid := ddevAddress(primaryURL, facts)
	if !valid || primary.host != strings.ToLower(facts.Name)+"."+facts.TLD {
		return nil, false
	}
	type resolvedHealth struct {
		url       string
		onPrimary bool
	}
	resolved := make([]resolvedHealth, 0, len(health))
	for _, entry := range health {
		address := entry
		if strings.HasPrefix(entry, "/") {
			if strings.HasPrefix(entry, "//") {
				return nil, false
			}
			address = base.Scheme + "://" + base.Host + entry
		}
		origin, _, valid := ddevAddress(address, facts)
		if !valid {
			return nil, false
		}
		if origin == primary {
			resolved = append(resolved, resolvedHealth{url: address, onPrimary: true})
		} else if webCmd != "" && !strings.HasPrefix(entry, "/") && additionalHost(origin.host, facts) {
			resolved = append(resolved, resolvedHealth{url: address, onPrimary: false})
		} else {
			return nil, false
		}
	}
	if webCmd == "" {
		out := make([]Endpoint, 0, len(resolved))
		for i, item := range resolved {
			out = append(out, Endpoint{ID: "environment-" + itoa(i+1), URL: item.url, Phase: PhaseEnvironment})
		}
		return out, true
	}
	// Generic web_command -> PhaseApp.
	// If only a single health endpoint is declared (including the default
	// [url]), assign it strictly to PhaseApp and gate PhaseEnvironment on the
	// bound healthy web container so a single URL is never reused for both
	// phases.
	var envURLs, appURLs []string
	for _, item := range resolved {
		if item.onPrimary {
			envURLs = append(envURLs, item.url)
		} else {
			appURLs = append(appURLs, item.url)
		}
	}
	if len(appURLs) == 0 {
		if len(envURLs) >= 2 {
			appURLs = append(appURLs, envURLs[1:]...)
			envURLs = envURLs[:1]
		} else if len(envURLs) == 1 {
			appURLs = append(appURLs, envURLs[0])
			envURLs = nil
		} else {
			return nil, false
		}
	}
	out := make([]Endpoint, 0, len(envURLs)+len(appURLs))
	for i, u := range envURLs {
		out = append(out, Endpoint{ID: "environment-" + itoa(i+1), URL: u, Phase: PhaseEnvironment})
	}
	for i, u := range appURLs {
		out = append(out, Endpoint{ID: "app-" + itoa(i+1), URL: u, Phase: PhaseApp})
	}
	return out, true
}

// projectYMLProvider wraps the legacy cag-project/2 PROJECT.yml resolution so
// existing projects and tests keep working until Slice 6 moves cag-project/2
// into the private plugin.
type projectYMLProvider struct {
	source *catalogueSource
}

func (projectYMLProvider) Name() string { return "project-yml" }

func (p projectYMLProvider) Surfaces(_ context.Context, project ProjectRoot, env *SurfaceContext) ([]Installed, bool, error) {
	c := p.source
	manifest, err := c.readManifest(project.Root)
	if errors.Is(err, errMissing) {
		return nil, false, nil
	}
	proj := catalogueProject{id: project.ID, recordKey: project.RecordKey, root: project.Root, nested: project.NestedRoots}
	if err != nil || !manifest.usable || manifest.name == ownManifestName || !proj.describes(manifest) {
		return nil, true, nil
	}
	startable := false
	for _, surface := range manifest.surfaces {
		startable = startable || surface.up != ""
	}
	if len(manifest.surfaces) == 0 {
		return nil, true, nil
	}
	out := []Installed{}
	nested, rest := c.nestedRecords(proj, manifest, env.manager, env.nestedFacts)
	out = append(out, nested...)
	if len(rest) == 0 {
		return out, true, nil
	}
	remaining := manifest
	remaining.surfaces = rest
	switch backed, known := env.DDEVEvidence(project.Root); {
	case !known:
	case backed:
		if facts, ok := env.DDEVFacts(project.Root); ok {
			out = append(out, c.ddevRecords(proj, remaining, env.manager, facts)...)
		}
	default:
		out = append(out, c.reservedRecords(proj, remaining, env.manager)...)
		if startable {
			out = append(out, projectRecords(proj, manifest)...)
		}
	}
	return out, true, nil
}

// autoDDEVProvider detects standard .ddev/config.yaml projects that do not
// carry an .aid.yml / aid.yml / PROJECT.yml manifest, offering safe-by-default
// DDEV controls with skip_hooks: true.
type autoDDEVProvider struct{}

func (autoDDEVProvider) Name() string { return "auto-ddev" }

func (autoDDEVProvider) Surfaces(_ context.Context, project ProjectRoot, env *SurfaceContext) ([]Installed, bool, error) {
	if env == nil || env.facts == nil {
		return nil, false, nil
	}
	ddevDir, err := os.Lstat(filepath.Join(project.Root, ".ddev"))
	if err != nil || !ddevDir.IsDir() {
		return nil, false, nil
	}
	cfgInfo, err := os.Lstat(filepath.Join(project.Root, ".ddev", "config.yaml"))
	if err != nil || !cfgInfo.Mode().IsRegular() {
		return nil, false, nil
	}
	facts, ok := env.DDEVFacts(project.Root)
	if !ok {
		return nil, false, nil
	}
	decl := aidServerDecl{
		id:         "ddev",
		label:      "DDEV",
		serverType: ManagerDDEV,
		skipHooks:  true,
	}
	return []Installed{buildAidDDEVRecord(project, decl, facts, env)}, true, nil
}
