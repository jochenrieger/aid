package adapters

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/jochenrieger/aid/internal/platform"
)

// This file is the narrow read-only reuse the local server controls of plan
// 024 need from the DDEV observer: one fresh, complete admission observation
// of a single enrolled project on the verified local engine, and the binding
// that pins a typed manager recipe to that exact endpoint. It sends only the
// already approved fixed GETs, runs no command and writes nothing. It is not
// a general engine or command authority.

// EngineBinding is the verified endpoint of one admission observation. Its
// fields are private: a caller can pin a child process to the endpoint and
// compare two bindings, and nothing else.
type EngineBinding struct {
	host, fingerprint string
}

// Verified reports whether the binding came from a locality-verified
// connection that answered completely.
func (b EngineBinding) Verified() bool { return b.host != "" && b.fingerprint != "" }

// DockerHost is the value that selects exactly this Unix endpoint for a
// child process, before any context or configuration.
func (b EngineBinding) DockerHost() string { return b.host }

// Fingerprint is an opaque value that changes with the selection, the socket
// file or the listening process. It carries no path or process identity.
func (b EngineBinding) Fingerprint() string { return b.fingerprint }

// ControlContainer is one container that belongs to the enrolled project by
// name or by directory, service container or not.
type ControlContainer struct {
	ID      string
	Service string
	State   string
	Health  string
	OneOff  bool
}

// ControlObservation is the admission evidence for one enrolled project.
type ControlObservation struct {
	// Code is empty only for a complete observation: a verified local engine
	// answered and every row of its inventory was decided.
	Code    string
	Binding EngineBinding
	// Registered: DDEV's registry maps exactly this name to exactly this
	// directory, and no other entry claims either.
	Registered bool
	// Declared: this is the project's effective literal name, the last one
	// config.yaml and its sorted override files declare.
	Declared bool
	// VersionVerified: the DDEV version last started here is one the state
	// rules were read against.
	VersionVerified bool
	// LocalOnly: the effective global and project configuration were read
	// completely and neither binds the router or the project's ports to all
	// interfaces. An undecided file is not local-only.
	LocalOnly bool
	// HelpersPresent: the helper executables the effective configuration
	// needs exist in DDEV's own directory. Nothing is ever installed.
	HelpersPresent bool
	// Conflict: a matching container carries another name or directory.
	Conflict bool
	// HooksAbsent: no relevant configuration file configures hooks.
	HooksAbsent bool
	// InputDigest covers the project's DDEV source files and effective
	// global values, as DDEVSourceFacts.Digest does.
	InputDigest string
	// Containers lists every container matching the name or the directory.
	Containers []ControlContainer
}

// ControlObserverConfig carries the injection points. Getenv is the
// controlled environment of the supervisor's manager children, not the
// ambient one: the endpoint is selected as that child would select it
// without a host or context override, and the child is then pinned to the
// verified result.
type ControlObserverConfig struct {
	Home          string
	Getenv        func(string) string
	UID           int
	Peers         platform.PeerInspector
	Products      []EngineProduct
	DefaultSocket string
}

// ControlObserver makes admission observations. One observer serves one
// caller at a time.
type ControlObserver struct {
	config ControlObserverConfig
	engine *Engine
}

func NewControlObserver(c ControlObserverConfig) *ControlObserver {
	if c.Getenv == nil {
		c.Getenv = func(string) string { return "" }
	}
	products := c.Products
	if products == nil {
		products = ControlRecognisedProducts
	}
	return &ControlObserver{config: c, engine: NewEngine(EngineConfig{Home: c.Home, Getenv: c.Getenv, UID: c.UID, Peers: c.Peers, Products: products, DefaultSocket: c.DefaultSocket, StrictControl: true})}
}

// ControlProject identifies a project to observe within one idle pass.
type ControlProject struct {
	Name string
	Root string
}

// Observe reads fresh single-project evidence for an action or owned run.
func (o *ControlObserver) Observe(ctx context.Context, name, root string) ControlObservation {
	return o.observe(ctx, []ControlProject{{Name: name, Root: root}}, false)[0]
}

// ObserveBatch shares the engine inventory and global source reads across
// one idle pass. Each result corresponds to the project at the same index.
func (o *ControlObserver) ObserveBatch(ctx context.Context, projects []ControlProject) []ControlObservation {
	return o.observe(ctx, projects, true)
}

func (o *ControlObserver) observe(ctx context.Context, projects []ControlProject, idle bool) []ControlObservation {
	results := make([]ControlObservation, len(projects))
	pass := DDEVSourcePass{directory: DDEVGlobalDirectory(o.config.Home, o.config.Getenv)}
	valid := []int{}
	for i, project := range projects {
		if !projectName(project.Name) || !projectRoot(project.Root) || o.config.Peers == nil || o.config.Home == "" {
			results[i].Code = "control-observer-not-configured"
			continue
		}
		valid = append(valid, i)
	}
	if len(valid) == 0 {
		return results
	}
	problem := globalOverridesAbsent(pass.directory)
	if problem == "" {
		pass.load()
		problem = pass.registryProblem
	}
	mode, modeDecided := textSetting(pass.global, "performance_mode")
	var compose, mutagen bool
	if problem == "" && pass.globalObserved && pass.global != nil {
		compose = executableFile(filepath.Join(pass.directory, "bin", "docker-compose"))
		mutagen = executableFile(filepath.Join(pass.directory, "bin", "mutagen"))
	}
	for _, i := range valid {
		if problem != "" {
			results[i].Code = problem
			continue
		}
		if ctx.Err() != nil {
			results[i].Code = "engine-deadline"
			continue
		}
		request := projects[i]
		var files sourceFiles = pathSource{root: request.Root}
		if idle {
			files = listProjectSource(request.Root)
		}
		facts, project, known := readProjectSource(pass.global, files, idle)
		out := &results[i]
		out.Registered = registeredExactly(pass.registry, request.Name, request.Root)
		out.Declared = known && project.name == request.Name
		out.VersionVerified = pass.versionVerified
		if pass.globalObserved && pass.global != nil && known {
			effective := mode
			if project.mode != "" {
				effective = project.mode
			}
			out.LocalOnly = facts.LocalOnly
			out.HelpersPresent = modeDecided && compose && (effective == "none" || ((effective == "" || effective == "mutagen") && mutagen))
			out.HooksAbsent, out.InputDigest = facts.HooksAbsent, facts.Digest
		}
	}
	if problem != "" {
		return results
	}
	if ctx.Err() != nil {
		for _, i := range valid {
			results[i].Code = "engine-deadline"
		}
		return results
	}
	plan := o.engine.Plan()
	if _, bounded := ctx.Deadline(); !bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
	}
	result := o.engine.FetchContainers(ctx, plan)
	if result.Scope != EngineLocal || result.Code != "" || result.verifiedIdentity == nil {
		problem = result.Code
		if problem == "" {
			problem = "engine-unavailable"
		}
	} else if !idle {
		problem = globalOverridesAbsent(pass.directory)
		if problem != "" {
			for _, i := range valid {
				results[i].LocalOnly, results[i].HooksAbsent, results[i].InputDigest = false, false, ""
			}
		}
	}
	var rows []controlContainerRow
	var binding EngineBinding
	if problem == "" {
		rows, problem = decodeControlContainers(result.Containers)
		who := result.verifiedIdentity
		parts := append(selectionTuple(who.endpoint), strconv.FormatUint(who.device, 10), strconv.FormatUint(who.inode, 10), strconv.Itoa(who.pid), strconv.FormatInt(who.start, 10), strconv.Itoa(o.config.UID))
		digest := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
		binding = EngineBinding{host: "unix://" + who.path, fingerprint: hex.EncodeToString(digest[:])}
	}
	for _, i := range valid {
		out := &results[i]
		out.Code = problem
		if problem == "" {
			out.Binding = binding
			out.Containers, out.Conflict = matchControlRows(rows, projects[i].Name, projects[i].Root)
		}
	}
	return results
}

func registeredExactly(registry []registered, name, root string) bool {
	names, roots := 0, 0
	exact := false
	for _, entry := range registry {
		if entry.name == name {
			names++
		}
		if entry.root == root {
			roots++
		}
		exact = exact || (entry.name == name && entry.root == root)
	}
	return exact && names == 1 && roots == 1
}

// setting reads one top-level boolean flag for an eligibility proof. DDEV
// 1.25.5 decodes its configuration weakly typed: numbers other than zero and
// strings such as "1", "t" or "T" also switch a flag on. This is not that
// decoder. It decides only what is certain: an absent or null key is "" and
// decided, a plain YAML boolean is "true" or "false" and decided. Every
// other scalar, every other type and an ambiguous key are undecided, and an
// undecided flag is never treated as off.
func setting(entries []yamlEntry, name string) (value string, decided bool) {
	node, unique := field(entries, name)
	switch {
	case !unique:
		return "", false
	case node == nil || (node.Kind == yaml.ScalarNode && node.Tag == "!!null"):
		return "", true
	case node.Kind != yaml.ScalarNode || node.Tag != "!!bool" || node.Style != 0:
		return "", false
	}
	switch node.Value {
	case "true", "True", "TRUE":
		return "true", true
	case "false", "False", "FALSE":
		return "false", true
	}
	return "", false
}

// textSetting reads one top-level plain string. An absent or null key is ""
// and decided; anything that is not a string is undecided.
func textSetting(entries []yamlEntry, name string) (value string, decided bool) {
	node, unique := field(entries, name)
	switch {
	case !unique:
		return "", false
	case node == nil || (node.Kind == yaml.ScalarNode && node.Tag == "!!null"):
		return "", true
	case node.Kind != yaml.ScalarNode || node.Tag != "!!str":
		return "", false
	}
	return strings.ToLower(strings.TrimSpace(node.Value)), true
}

func executableFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0
}

type projectFacts struct {
	name, mode string
	exposed    bool
	// hosts are the effective additional_hostnames and vite the values the
	// effective web_environment sets for VITE_SERVER_URI. Each is only
	// meaningful while its decided flag holds.
	hosts, vite               []string
	hostsDecided, viteDecided bool
}

// projectSettings reads the keys the admission depends on from config.yaml
// and its override files, merged in DDEV's order. known is false when any
// file cannot be read as plain data, a key is undecided or the effective
// name is empty: nothing is assumed then.
func projectSettings(root string) (facts projectFacts, known bool) {
	return readProject(root, nil)
}

// readProject reads config.yaml and then each override file once, in name
// order, and merges the named keys as DDEV 1.25.5's RecursiveMerge does: a
// later scalar replaces an earlier one, a later list is appended to the
// earlier list, and replaces it instead when that same file sets
// override_config to a literal true. override_config resets nothing else and
// carries over to no other file. each sees every file as it was read, by
// its name relative to the root.
func readProject(root string, each func(file string, data []byte, entries []yamlEntry)) (facts projectFacts, known bool) {
	return readProjectFiles(pathSource{root: root}, each)
}

// readProjectFiles is readProject through one read boundary.
func readProjectFiles(files sourceFiles, each func(file string, data []byte, entries []yamlEntry)) (facts projectFacts, known bool) {
	overrides, ok := files.overrides()
	if !ok {
		return facts, false
	}
	facts.hosts, facts.vite, facts.hostsDecided, facts.viteDecided = []string{}, []string{}, true, true
	for i, file := range append([]string{".ddev/config.yaml"}, overrides...) {
		data, problem := files.read(file)
		if problem != "" {
			return facts, false
		}
		entries, ok := sourceMapping(data)
		if !ok {
			return facts, false
		}
		// DDEV reads override_config only as a boolean and ignores it in
		// config.yaml; any other value of it, null included, is refused, not
		// taken as false. setting decides null as absent, so presence is
		// checked here.
		replace, replaceDecided := setting(entries, "override_config")
		if node, _ := field(entries, "override_config"); node != nil && replace == "" {
			replaceDecided = false
		}
		name, unique := field(entries, "name")
		exposed, decided := setting(entries, "bind_all_interfaces")
		mode, modeDecided := textSetting(entries, "performance_mode")
		switch {
		case !replaceDecided || !unique || !decided || !modeDecided:
			return facts, false
		case name == nil:
		case name.Kind != yaml.ScalarNode || name.Tag != "!!str":
			return facts, false
		default:
			facts.name = name.Value
		}
		if each != nil {
			each(file, data, entries)
		}
		facts.exposed = facts.exposed || exposed == "true"
		// "global" hands the choice back to the global configuration.
		if mode == "global" {
			facts.mode = ""
		} else if mode != "" {
			facts.mode = mode
		}
		override := i > 0
		replaces := override && replace == "true"
		if facts.hostsDecided {
			facts.hosts, facts.hostsDecided = mergeList(facts.hosts, entries, "additional_hostnames", override, replaces, hostItems)
		}
		if facts.viteDecided {
			facts.vite, facts.viteDecided = mergeList(facts.vite, entries, "web_environment", override, replaces, func(node *yaml.Node) ([]string, bool) {
				return environmentItems(node, "VITE_SERVER_URI")
			})
		}
	}
	// An empty or unusable effective name is unsupported, never inferred.
	if !projectName(facts.name) {
		return facts, false
	}
	return facts, true
}

// mergeList applies one file's list key to the effective list. An absent key
// changes nothing, and a null in config.yaml leaves the list empty. A list in
// a later file is appended, or replaces the list when the file replaces.
// A null in an override file would merge as a null value whose effect
// depends on the decoder's target, and any other type is not a list: both
// are undecided, and a removal that cannot be decided is never assumed.
func mergeList(effective []string, entries []yamlEntry, name string, override, replaces bool, items func(*yaml.Node) ([]string, bool)) ([]string, bool) {
	node, unique := field(entries, name)
	switch {
	case !unique:
		return nil, false
	case node == nil:
		return effective, true
	case null(node):
		return effective, !override
	case node.Kind != yaml.SequenceNode:
		return nil, false
	}
	found, ok := items(node)
	switch {
	case !ok:
		return nil, false
	case replaces:
		return found, true
	}
	return append(effective, found...), true
}

// DDEVDeclaredName returns the name the project's configuration declares,
// read as data, or "" when that cannot be decided.
func DDEVDeclaredName(root string) string {
	facts, known := projectSettings(root)
	if !known || !projectRoot(root) {
		return ""
	}
	return facts.name
}

// matchControlContainers decides every row of the unfiltered inventory. A row
// that cannot be decided makes the observation incomplete: absence of a
// project is only established by a fully decided list.
func matchControlContainers(body []byte, name, root string) (matched []ControlContainer, conflict bool, code string) {
	rows, code := decodeControlContainers(body)
	if code != "" {
		return nil, false, code
	}
	matched, conflict = matchControlRows(rows, name, root)
	return matched, conflict, ""
}

type controlContainerRow struct {
	ID     *string `json:"Id"`
	State  *string `json:"State"`
	Health *struct {
		Status string `json:"Status"`
	} `json:"Health"`
	Labels map[string]string `json:"Labels"`
}

func decodeControlContainers(body []byte) ([]controlContainerRow, string) {
	var rows []json.RawMessage
	if json.Unmarshal(body, &rows) != nil || rows == nil {
		return nil, "engine-response-invalid"
	}
	if len(rows) > MaxContainers {
		return nil, "engine-response-limit"
	}
	decoded := make([]controlContainerRow, len(rows))
	for i, raw := range rows {
		row := &decoded[i]
		if json.Unmarshal(raw, row) != nil || row.ID == nil || !containerHexID(*row.ID) || row.State == nil {
			return nil, "engine-inventory-undecided"
		}
	}
	return decoded, ""
}

func matchControlRows(rows []controlContainerRow, name, root string) (matched []ControlContainer, conflict bool) {
	composeProject := "ddev-" + strings.ToLower(name)
	configDirectory := filepath.Join(root, ".ddev")
	matched = []ControlContainer{}
	for _, row := range rows {
		site, hasSite := row.Labels["com.ddev.site-name"]
		approot, hasRoot := row.Labels["com.ddev.approot"]
		working := row.Labels["com.docker.compose.project.working_dir"]
		byName := (hasSite && site == name) || strings.EqualFold(row.Labels["com.docker.compose.project"], composeProject)
		byRoot := (hasRoot && approot == root) || working == configDirectory || working == root
		if !byName && !byRoot {
			continue
		}
		if (hasSite && site != name) || (hasRoot && approot != root) || byName != byRoot {
			conflict = true
		}
		item := ControlContainer{ID: *row.ID, Service: row.Labels["com.docker.compose.service"], State: *row.State, OneOff: row.Labels["com.docker.compose.oneoff"] != "False"}
		if row.Health != nil {
			item.Health = row.Health.Status
		}
		matched = append(matched, item)
	}
	sort.Slice(matched, func(i, j int) bool { return matched[i].ID < matched[j].ID })
	return matched, conflict
}
