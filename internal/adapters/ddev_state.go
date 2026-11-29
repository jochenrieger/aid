package adapters

import (
	"encoding/json"
	"sort"
)

// MaxEngineContainers bounds the decoded container list.
const MaxEngineContainers = 2048

// container holds the whitelisted fields of one list entry.
type container struct {
	site, service, state, health, root string
	rooted, checked                    bool
}

// decodeContainers reads the list answer. Only the state, the health status
// and four labels are kept; everything else in the answer is dropped.
func decodeContainers(body []byte) ([]container, string) {
	var rows []struct {
		State  string `json:"State"`
		Health *struct {
			Status string `json:"Status"`
		} `json:"Health"`
		Labels map[string]string `json:"Labels"`
	}
	if json.Unmarshal(body, &rows) != nil || rows == nil {
		return nil, "engine-response-invalid"
	}
	if len(rows) > MaxEngineContainers {
		return nil, "engine-response-limit"
	}
	out := []container{}
	for _, row := range rows {
		// The filter asked for this label; an entry without it is not DDEV's.
		// One-off containers are not service containers (FindContainerByType).
		if row.Labels["com.ddev.platform"] != "ddev" || row.Labels["com.docker.compose.oneoff"] != "False" || row.Labels["com.ddev.site-name"] == "" {
			continue
		}
		item := container{site: row.Labels["com.ddev.site-name"], service: row.Labels["com.docker.compose.service"], state: row.State}
		item.root, item.rooted = row.Labels["com.ddev.approot"]
		if row.Health != nil {
			item.health, item.checked = row.Health.Status, true
		}
		out = append(out, item)
	}
	return out, ""
}

// Derived status words are DDEV's own (pkg/ddevapp/ddevapp.go, 1.25.4).
const (
	statusRunning         = "running"
	statusPaused          = "paused"
	statusStopped         = "stopped"
	statusStarting        = "starting"
	statusUnhealthy       = "unhealthy"
	statusRestarting      = "restarting"
	statusDirectoryAbsent = "project directory missing"
	statusConfigAbsent    = ".ddev/config.yaml missing"
)

// serviceStatus maps the containers of one service of one project, as
// SiteStatus and GetContainerHealth do with the facts the list carries. A
// non-empty reason means the observer could not decide.
func serviceStatus(items []container) (status, reason string) {
	switch {
	case len(items) == 0:
		return statusStopped, ""
	case len(items) > 1:
		return "", "container-duplicate"
	}
	item := items[0]
	switch item.state {
	case "exited":
		return statusPaused, ""
	case "restarting":
		return statusRestarting, ""
	case "running":
		if !item.checked {
			return "", "health-unavailable"
		}
		switch item.health {
		case "healthy", "none":
			return statusRunning, ""
		case "starting":
			return statusStarting, ""
		case "unhealthy":
			return statusUnhealthy, ""
		}
		return "", "health-unavailable"
	}
	// DDEV inspects such a container; the list cannot reproduce that.
	return "", "container-state-unmapped"
}

type derived struct {
	name, root string
	status     string // DDEV's status word; empty when undecided
	reason     string // why the state is unknown; empty for the three states
	undecided  bool   // the observer could not decide (makes the source partial)
	engine     bool   // the status came from the engine's containers
	coverage   string
}

type inputs struct {
	registry   []registered
	containers []container
	// files and omitted are consulted for registered projects only.
	files   func(root string) (exists, configured bool)
	omitted func(root string) (omitted, determined bool)
}

// derive applies the state mapping of plan 002 to one cycle's reads.
func derive(in inputs) []derived {
	type key struct{ site, service string }
	services := map[key][]container{}
	siteRoots := map[string]map[string]bool{}
	rootSites := map[string]map[string]bool{}
	for _, item := range in.containers {
		services[key{item.site, item.service}] = append(services[key{item.site, item.service}], item)
		if item.rooted {
			if siteRoots[item.site] == nil {
				siteRoots[item.site] = map[string]bool{}
			}
			siteRoots[item.site][item.root] = true
			if rootSites[item.root] == nil {
				rootSites[item.root] = map[string]bool{}
			}
			rootSites[item.root][item.site] = true
		}
	}
	registeredNames := map[string]bool{}
	registeredRoots := map[string]int{}
	for _, entry := range in.registry {
		registeredNames[entry.name] = true
		registeredRoots[entry.root]++
	}
	// project combines web and db as SiteStatus and determineStatus do. A
	// mixed result is "unhealthy": determineStatus compares service names,
	// not statuses, with "starting".
	project := func(site string, omitted func() (bool, bool)) (status, reason string, undecided bool) {
		web, webReason := serviceStatus(services[key{site, "web"}])
		if webReason != "" {
			return "", webReason, true
		}
		db, dbReason := serviceStatus(services[key{site, "db"}])
		if dbReason == "" && db == web {
			return web, "", false
		}
		omit, determined := omitted()
		switch {
		case !determined:
			return "", "db-omission-undetermined", true
		case omit:
			return web, "", false
		case dbReason != "":
			return "", dbReason, true
		}
		return statusUnhealthy, "", false
	}
	out := []derived{}
	for _, entry := range in.registry {
		row := derived{name: entry.name, root: entry.root, coverage: "derived-registry-engine"}
		conflict := registeredRoots[entry.root] > 1
		for root := range siteRoots[entry.name] {
			if root != entry.root {
				conflict = true
			}
		}
		for site := range rootSites[entry.root] {
			if site != entry.name {
				conflict = true
			}
		}
		exists, configured := true, true
		if !conflict {
			exists, configured = in.files(entry.root)
		}
		switch {
		case conflict:
			row.reason, row.undecided = "identity-conflict", true
		case !exists:
			row.status, row.reason = statusDirectoryAbsent, "project-directory-missing"
		case !configured:
			row.status, row.reason = statusConfigAbsent, "config-missing"
		default:
			row.status, row.reason, row.undecided = project(entry.name, func() (bool, bool) { return in.omitted(entry.root) })
			row.engine = !row.undecided
		}
		out = append(out, row)
	}
	// A project without a registry entry is listed under the condition of
	// GetActiveProjects: a running web container with an approot label. Its
	// files are never read.
	sites := []string{}
	for site := range siteRoots {
		if !registeredNames[site] {
			sites = append(sites, site)
		}
	}
	sort.Strings(sites)
	for _, site := range sites {
		root, active := "", false
		for _, item := range services[key{site, "web"}] {
			if item.state == "running" && item.rooted {
				root, active = item.root, true
			}
		}
		// A directory registered under another name is reported there.
		if !active || registeredRoots[root] > 0 {
			continue
		}
		row := derived{name: site, root: root, coverage: "engine-only"}
		if len(siteRoots[site]) > 1 || len(rootSites[root]) > 1 {
			row.reason, row.undecided = "identity-conflict", true
		} else {
			row.status, row.reason, row.undecided = project(site, func() (bool, bool) { return false, false })
			row.engine = !row.undecided
		}
		out = append(out, row)
	}
	for i := range out {
		row := &out[i]
		if row.reason == "" && row.status != statusRunning && row.status != statusPaused && row.status != statusStopped {
			// starting, unhealthy, restarting: DDEV's word is the reason.
			row.reason = row.status
		}
	}
	return out
}
