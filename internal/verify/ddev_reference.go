package verify

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jochenrieger/aid/internal/adapters"
	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/platform"
	"go.yaml.in/yaml/v3"
)

// ddevReference is the helper's own reading of DDEV's registry and the local
// engine. It shares the engine transport with the product (the endpoint checks
// and the two fixed requests) and nothing else: decoding and the state rules
// are written again here, following the reviewed DDEV 1.25.4, 1.25.5 and 1.25.6 state rules.
// Unlike 1.25.5 SiteStatus, an unavailable engine remains unknown.
// Agreement with the product shows that the product publishes what the inputs
// say under these rules. It is not a comparison with ddev list.
type ddevReference struct {
	engine *adapters.Engine
	home   string
	getenv func(string) string
}

func newDDEVReference(home string) collect.Source {
	peers, _ := platform.SystemPeerInspector()
	return newDDEVReferenceWith(adapters.EngineConfig{Home: home, UID: os.Getuid(), Peers: peers}, os.Getenv)
}

// newDDEVReferenceWith builds the reading on its own engine transport, so it
// shares no state with the product's source.
func newDDEVReferenceWith(config adapters.EngineConfig, getenv func(string) string) collect.Source {
	config.Getenv = getenv
	return &ddevReference{home: config.Home, getenv: getenv, engine: adapters.NewEngine(config)}
}

func (r *ddevReference) Spec() collect.SourceSpec {
	return collect.SourceSpec{ID: "ddev", Interval: 30 * time.Second, Timeout: 4 * time.Second}
}

type listed struct {
	State  string `json:"State"`
	Health *struct {
		Status string `json:"Status"`
	} `json:"Health"`
	Labels map[string]string `json:"Labels"`
}

// serviceWords is the per-service status by container state and, for a running
// container, health: SiteStatus over GetContainerHealth.
var serviceWords = map[string]string{
	"exited":            "paused",
	"restarting":        "restarting",
	"running/healthy":   "running",
	"running/none":      "running",
	"running/starting":  "starting",
	"running/unhealthy": "unhealthy",
}

// serviceWord returns DDEV's word for one service, or why it cannot be given.
func serviceWord(found []listed) (word, undecided string) {
	if len(found) == 0 {
		return "stopped", ""
	}
	if len(found) > 1 {
		return "", "container-duplicate"
	}
	key := found[0].State
	if key == "running" {
		if found[0].Health == nil {
			return "", "health-unavailable"
		}
		key += "/" + found[0].Health.Status
	}
	if word, known := serviceWords[key]; known {
		return word, ""
	}
	if found[0].State == "running" {
		return "", "health-unavailable"
	}
	return "", "container-state-unmapped"
}

// settings decodes one YAML mapping with keys folded to lower case, as DDEV's
// loader treats them. A key in two spellings is ambiguous.
func settings(data []byte) (map[string]any, bool) {
	raw := map[string]any{}
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, false
	}
	folded := map[string]any{}
	for key, value := range raw {
		lower := strings.ToLower(key)
		if _, twice := folded[lower]; twice {
			return nil, false
		}
		folded[lower] = value
	}
	return folded, true
}

// omitShape accepts what omit_containers may hold: nothing, one scalar, or a
// list of scalars.
func omitShape(value any) bool {
	nested := func(item any) bool {
		switch item.(type) {
		case map[string]any, []any:
			return true
		}
		return false
	}
	if list, isList := value.([]any); isList {
		for _, item := range list {
			if nested(item) {
				return false
			}
		}
		return true
	}
	return !nested(value)
}

// omitsDB reports whether a merged omit_containers value names db. DDEV's
// loader turns a lone scalar into a list of one name.
func omitsDB(value any) bool {
	if list, isList := value.([]any); isList {
		for _, item := range list {
			if item == "db" {
				return true
			}
		}
		return false
	}
	return value == "db"
}

// dbOmitted follows IsDBOmitted: the global list plus the project's merged
// omit_containers. The project's config.yaml and its override files, in glob
// order, are merged as DDEV's loader merges them: a list is appended to a list,
// a scalar on either side makes the later value replace the earlier one, and a
// null value is skipped. An override that
// asks for replacement (override_config: true) is not reproduced and gives
// "undetermined".
func (r *ddevReference) dbOmitted(root string, global map[string]any, globalKnown bool) (omitted, determined bool) {
	if !globalKnown || !omitShape(global["omit_containers"]) {
		return false, false
	}
	main := filepath.Join(root, ".ddev", "config.yaml")
	if _, err := os.Stat(main); os.IsNotExist(err) {
		return omitsDB(global["omit_containers"]), true
	}
	overrides, err := filepath.Glob(filepath.Join(root, ".ddev", "config.*.y*ml"))
	if err != nil || len(overrides) > adapters.MaxOverrideFiles {
		return false, false
	}
	var merged any
	for index, file := range append([]string{main}, overrides...) {
		data, problem := adapters.ReadBounded(file, adapters.MaxConfigBytes)
		if problem != "" {
			return false, false
		}
		config, ok := settings(data)
		if !ok {
			return false, false
		}
		if replace, isBool := config["override_config"].(bool); index > 0 && isBool && replace {
			return false, false
		}
		// A key without a value changes nothing, as an absent key.
		value, present := config["omit_containers"]
		if !present || value == nil {
			continue
		}
		if !omitShape(value) {
			return false, false
		}
		earlier, earlierIsList := merged.([]any)
		later, laterIsList := value.([]any)
		if earlierIsList && laterIsList {
			merged = append(append([]any(nil), earlier...), later...)
		} else {
			merged = value
		}
	}
	return omitsDB(global["omit_containers"]) || omitsDB(merged), true
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return !os.IsNotExist(err)
}

// configured follows CheckForConf: .ddev/config.yaml in the directory or in a
// parent.
func configured(root string) bool {
	for {
		if exists(filepath.Join(root, ".ddev", "config.yaml")) {
			return true
		}
		parent := filepath.Dir(root)
		if parent == root {
			return false
		}
		root = parent
	}
}

func usable(name, root string) bool {
	clean := func(value string) bool {
		return value != "" && strings.ToValidUTF8(value, "") == value && !strings.ContainsFunc(value, func(r rune) bool { return r < 0x20 || r == 0x7f })
	}
	return clean(name) && clean(root) && len(name) <= 255 && len(root) <= 4096 && filepath.IsAbs(root) && !strings.Contains(root, "\\")
}

func (r *ddevReference) Collect(ctx context.Context) collect.Result {
	at := time.Now().UTC()
	plan := r.engine.Plan()
	if plan.Scope == adapters.EngineOutOfScope {
		return collect.Result{Availability: model.OutOfScope, ObservedAt: at}
	}
	directory := adapters.DDEVGlobalDirectory(r.home, r.getenv)
	data, problem := adapters.ReadBounded(filepath.Join(directory, "project_list.yaml"), adapters.MaxRegistryBytes)
	if problem != "" {
		return collect.Result{Availability: model.Unavailable, ObservedAt: at}
	}
	var registry map[string]struct {
		Root string `yaml:"approot"`
	}
	if yaml.Unmarshal(data, &registry) != nil || len(registry) > adapters.MaxRegistryEntries {
		return collect.Result{Availability: model.Unavailable, ObservedAt: at}
	}
	// The reference independently refuses the newly effective global override
	// namespace. Only metadata is listed, never override contents.
	globalRefusal := func(code string) collect.Result {
		out := collect.Result{Availability: model.Partial, ObservedAt: at, Projects: []model.Project{}}
		for name, entry := range registry {
			if usable(name, entry.Root) {
				out.Projects = append(out.Projects, model.Project{SourceID: "ddev", Name: name, Root: entry.Root, State: "unknown", StateReason: model.Pointer(code), URLs: []string{}, Locality: "unverified", Coverage: "registry-only", ObservedAt: at})
			}
		}
		return out
	}
	if code := referenceGlobalBaseOnly(ctx, directory); code != "" {
		return globalRefusal(code)
	}
	answer := r.engine.Fetch(ctx, plan)
	if answer.Scope == adapters.EngineOutOfScope {
		return collect.Result{Availability: model.OutOfScope, ObservedAt: at}
	}
	if code := referenceGlobalBaseOnly(ctx, directory); code != "" {
		return globalRefusal(code)
	}
	out := collect.Result{Availability: model.OK, Complete: true, ObservedAt: at, Projects: []model.Project{}}
	incomplete := func() { out.Availability, out.Complete = model.Partial, false }
	add := func(name, root, state, reason, word, locality, coverage string) {
		project := model.Project{SourceID: "ddev", Name: name, Root: root, State: state, ReportedState: word, URLs: []string{}, Locality: locality, Coverage: coverage, ObservedAt: at}
		if reason != "" {
			project.StateReason = &reason
		}
		out.Projects = append(out.Projects, project)
	}
	names := []string{}
	for name := range registry {
		names = append(names, name)
	}
	sort.Strings(names)
	var containers []listed
	if answer.Scope != adapters.EngineLocal || json.Unmarshal(answer.Containers, &containers) != nil || containers == nil || len(containers) > adapters.MaxEngineContainers {
		// Without the engine every registered project is unknown.
		incomplete()
		for _, name := range names {
			if usable(name, registry[name].Root) {
				add(name, registry[name].Root, "unknown", "engine-unavailable", "", "unverified", "registry-only")
			}
		}
		return out
	}
	global, globalKnown := map[string]any{}, false
	if data, problem = adapters.ReadBounded(filepath.Join(directory, "global_config.yaml"), adapters.MaxConfigBytes); problem == "" {
		global, globalKnown = settings(data)
	}
	version, _ := global["last_started_version"].(string)
	versionKnown := globalKnown && referenceDDEVVersionMeetsFloor(version)
	if !omitShape(global["omit_containers"]) {
		globalKnown = false
	}
	if !versionKnown || !globalKnown {
		incomplete()
	}
	// Index the service containers DDEV would find: its platform label, a
	// site name and not a one-off container.
	services := map[[2]string][]listed{}
	rootsOfSite := map[string]map[string]bool{}
	sitesOfRoot := map[string]map[string]bool{}
	for _, c := range containers {
		site := c.Labels["com.ddev.site-name"]
		if c.Labels["com.ddev.platform"] != "ddev" || c.Labels["com.docker.compose.oneoff"] != "False" || site == "" {
			continue
		}
		slot := [2]string{site, c.Labels["com.docker.compose.service"]}
		services[slot] = append(services[slot], c)
		if root, labelled := c.Labels["com.ddev.approot"]; labelled {
			if rootsOfSite[site] == nil {
				rootsOfSite[site] = map[string]bool{}
			}
			if sitesOfRoot[root] == nil {
				sitesOfRoot[root] = map[string]bool{}
			}
			rootsOfSite[site][root], sitesOfRoot[root][site] = true, true
		}
	}
	registrations := map[string]int{}
	for _, entry := range registry {
		registrations[entry.Root]++
	}
	// siteStatus is SiteStatus after its two directory checks: the statuses of
	// web and, unless omitted, db; one common status or "unhealthy".
	siteStatus := func(site string, omission func() (bool, bool)) (word, undecided string) {
		web, webUndecided := serviceWord(services[[2]string{site, "web"}])
		db, dbUndecided := serviceWord(services[[2]string{site, "db"}])
		if webUndecided != "" {
			return "", webUndecided
		}
		if dbUndecided == "" && web == db {
			// Same result whether or not db is omitted.
			return web, ""
		}
		omitted, determined := omission()
		if !determined {
			return "", "db-omission-undetermined"
		}
		statuses := map[string]string{"web": web}
		if !omitted {
			if dbUndecided != "" {
				return "", dbUndecided
			}
			statuses["db"] = db
		}
		for _, status := range statuses {
			if status != statuses["web"] {
				return "unhealthy", ""
			}
		}
		return statuses["web"], ""
	}
	// Only a status that came from the engine's containers makes a record
	// local; a directory finding or an undecided record does not.
	publish := func(name, root, word, undecided, coverage string) {
		switch {
		case undecided != "":
			incomplete()
			add(name, root, "unknown", undecided, "", "unverified", coverage)
		case word == "running" || word == "paused" || word == "stopped":
			add(name, root, word, "", word, "verified-local", coverage)
		case word == "project directory missing":
			add(name, root, "unknown", "project-directory-missing", word, "unverified", coverage)
		case word == ".ddev/config.yaml missing":
			add(name, root, "unknown", "config-missing", word, "unverified", coverage)
		default:
			add(name, root, "unknown", word, word, "verified-local", coverage)
		}
	}
	for _, name := range names {
		root := registry[name].Root
		if !usable(name, root) {
			incomplete()
			continue
		}
		conflict := registrations[root] > 1
		for other := range rootsOfSite[name] {
			conflict = conflict || other != root
		}
		for other := range sitesOfRoot[root] {
			conflict = conflict || other != name
		}
		switch {
		case conflict:
			publish(name, root, "", "identity-conflict", "derived-registry-engine")
		case !exists(root):
			publish(name, root, "project directory missing", "", "derived-registry-engine")
		case !configured(root):
			publish(name, root, ".ddev/config.yaml missing", "", "derived-registry-engine")
		default:
			word, undecided := siteStatus(name, func() (bool, bool) { return r.dbOmitted(root, global, globalKnown) })
			publish(name, root, word, undecided, "derived-registry-engine")
		}
	}
	// GetActiveProjects: an unregistered project counts when its web container
	// runs and names its directory.
	sites := []string{}
	for site := range rootsOfSite {
		if _, registered := registry[site]; !registered {
			sites = append(sites, site)
		}
	}
	sort.Strings(sites)
	for _, site := range sites {
		root, active := "", false
		for _, web := range services[[2]string{site, "web"}] {
			if directory, labelled := web.Labels["com.ddev.approot"]; labelled && web.State == "running" {
				root, active = directory, true
			}
		}
		if !active || registrations[root] > 0 {
			continue
		}
		if !usable(site, root) {
			incomplete()
			continue
		}
		if len(rootsOfSite[site]) > 1 || len(sitesOfRoot[root]) > 1 {
			publish(site, root, "", "identity-conflict", "engine-only")
			continue
		}
		word, undecided := siteStatus(site, func() (bool, bool) { return false, false })
		publish(site, root, word, undecided, "engine-only")
	}
	if code := referenceGlobalBaseOnly(ctx, directory); code != "" {
		return globalRefusal(code)
	}
	return out
}

// referenceGlobalBaseOnly uses its own bounded enumeration and the native
// no-follow primitive, without sharing the product's admission decision.
func referenceGlobalBaseOnly(ctx context.Context, directory string) string {
	reader, _ := platform.SystemDirectoryReader()
	if reader == nil {
		return "global-directory-unavailable"
	}
	held, outcome := reader.OpenRoot(ctx, directory)
	if outcome != platform.Found {
		return "global-directory-unavailable"
	}
	defer held.Close()
	source, ok := held.(platform.SourceDirectory)
	if !ok {
		return "global-directory-unavailable"
	}
	names, outcome := source.Names(4096)
	if outcome != platform.Found {
		return "global-directory-incomplete"
	}
	// Global override files (global_config.*.y*ml) are warned on rather than
	// refusing read-only observation; keep directory integrity checks only.
	_ = names
	current, outcome := reader.OpenRoot(ctx, directory)
	if outcome != platform.Found {
		return "global-directory-unavailable"
	}
	defer current.Close()
	before, first := held.Stat()
	after, last := current.Stat()
	if first != platform.Found || last != platform.Found || before != after {
		return "global-directory-changed"
	}
	return ""
}

func referenceDDEVVersionMeetsFloor(raw string) bool {
	s := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	if s == "" {
		return false
	}
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		if !referenceSemverIdentifiers(s[idx+1:], false) {
			return false
		}
		s = s[:idx]
	}
	prerelease := ""
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		prerelease = s[idx+1:]
		if !referenceSemverIdentifiers(prerelease, true) {
			return false
		}
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return false
	}
	var nums [3]int
	for i, part := range parts {
		if part == "" || (len(part) > 1 && part[0] == '0') {
			return false
		}
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return false
		}
		nums[i] = n
	}
	if nums[0] != 1 {
		return nums[0] > 1
	}
	if nums[1] != 23 {
		return nums[1] > 23
	}
	if nums[2] != 0 {
		return nums[2] > 0
	}
	return prerelease == ""
}

func referenceSemverIdentifiers(s string, rejectNumericLeadingZero bool) bool {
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
