package collect

import (
	"github.com/jochenrieger/aid/internal/model"
	"path/filepath"
	"strings"
)

// Project directory associations need independently verified local projects,
// fresh complete sources and canonical accessible paths. The DDEV observer
// marks a project verified-local only when its state came from a verified
// local engine in that cycle.
func projectAssociations(id *model.Identity, s model.Snapshot, canonical func(string) (string, error)) ([]model.Correlation, map[string][]string) {
	rows := []model.Correlation{}
	relations := map[string][]string{}
	sources := map[string]model.SourceState{}
	for _, source := range s.Sources {
		sources[source.ID] = source
	}
	native, ddev := sources["native"], sources["ddev"]
	if canonical == nil || native.Availability != model.OK || native.Freshness != model.Fresh || !native.Complete || ddev.Availability != model.OK || ddev.Freshness != model.Fresh || !ddev.Complete {
		return rows, relations
	}
	// Resolve only explicitly observed paths, once per publication. No recursion,
	// project discovery, subprocess or lookup based on a process display label.
	cache := map[string]*string{}
	resolve := func(value string) *string {
		if result, ok := cache[value]; ok {
			return result
		}
		if !filepath.IsAbs(value) || strings.Contains(value, "\\") {
			cache[value] = nil
			return nil
		}
		resolved, err := canonical(value)
		if err != nil || !filepath.IsAbs(resolved) {
			cache[value] = nil
			return nil
		}
		cache[value] = &resolved
		return &resolved
	}
	type resolvedProject struct {
		id   string
		root string
	}
	projects := make([]resolvedProject, 0, len(s.Projects))
	for _, project := range s.Projects {
		if project.SourceID != "ddev" || project.Locality != "verified-local" {
			continue
		}
		root := resolve(project.Root)
		if root == nil {
			continue
		}
		projects = append(projects, resolvedProject{id: project.ID, root: *root})
	}
	if len(projects) == 0 {
		return rows, relations
	}
	// Deduplicate distinct authoritative process CWDs before resolving and ancestry checks.
	cwdIndex := make(map[string]int, len(s.Processes))
	distinctCWDs := make([]string, 0, len(s.Processes))
	type processRef struct {
		id       string
		cwdIndex int
	}
	procs := make([]processRef, 0, len(s.Processes))
	for _, process := range s.Processes {
		if process.SourceID != "native" || !process.IdentityAuthoritative || process.CWD == nil {
			continue
		}
		raw := *process.CWD
		idx, seen := cwdIndex[raw]
		if !seen {
			resolved := resolve(raw)
			if resolved == nil {
				cwdIndex[raw] = -1
				continue
			}
			idx = len(distinctCWDs)
			cwdIndex[raw] = idx
			distinctCWDs = append(distinctCWDs, *resolved)
		}
		if idx < 0 {
			continue
		}
		procs = append(procs, processRef{id: process.ID, cwdIndex: idx})
	}
	if len(procs) == 0 {
		return rows, relations
	}
	matchedCWD := make([]bool, len(distinctCWDs))
	for _, project := range projects {
		anyMatched := false
		for i, cwd := range distinctCWDs {
			relative, err := filepath.Rel(project.root, cwd)
			ok := err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
			matchedCWD[i] = ok
			anyMatched = anyMatched || ok
		}
		if !anyMatched {
			continue
		}
		for _, proc := range procs {
			if !matchedCWD[proc.cwdIndex] {
				continue
			}
			relations[proc.id] = append(relations[proc.id], project.id)
			rows = append(rows, model.Correlation{ID: id.ID("project-directory-correlation", proc.id, project.id), ListenerIDs: []string{}, ProcessIDs: []string{proc.id}, ProjectIDs: []string{project.id}, Outcome: "matched", Method: "canonical-cwd-ancestry", Explanation: "Observed process cwd is within the canonical local project directory; directory association does not prove project service ownership.", Coverage: "current-user-observable; verified-local-projects", Evidence: []model.Evidence{{SourceID: "native", Generation: native.ObservationGeneration, ObservedAt: native.ObservationTime, Freshness: native.Freshness}, {SourceID: "ddev", Generation: ddev.ObservationGeneration, ObservedAt: ddev.ObservationTime, Freshness: ddev.Freshness}}})
		}
	}
	return rows, relations
}
