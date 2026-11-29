// Package adapterstest supplies an authored DDEV observation in the shape the
// live observer publishes, for tests of the store, the API contract and the
// dashboard. It reads nothing.
package adapterstest

import (
	"time"

	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
)

// Coverage is the source coverage text of the live observer.
const Coverage = "registry-and-local-engine; derived-state; urls-not-derived"

// Spec is the store registration of the live observer.
func Spec() collect.SourceSpec {
	return collect.SourceSpec{ID: "ddev", Interval: 30 * time.Second, Timeout: 4 * time.Second, Coverage: Coverage}
}

// Rows lists one project per kind of published state: name, state, reason,
// derived DDEV word, locality and record coverage.
var Rows = [][6]string{
	{"fixture-running", "running", "", "running", "verified-local", "derived-registry-engine"},
	{"fixture-paused", "paused", "", "paused", "verified-local", "derived-registry-engine"},
	{"fixture-stopped", "stopped", "", "stopped", "verified-local", "derived-registry-engine"},
	{"fixture-starting", "unknown", "starting", "starting", "verified-local", "derived-registry-engine"},
	{"fixture-gone", "unknown", "project-directory-missing", "project directory missing", "unverified", "derived-registry-engine"},
	{"fixture-undecided", "unknown", "db-omission-undetermined", "", "unverified", "derived-registry-engine"},
	{"fixture-unregistered", "running", "", "running", "verified-local", "engine-only"},
}

// Root is the authored directory of a project.
func Root(name string) string { return "/fixture/" + name }

// Result is a partial observation (one record is undecided) of Rows.
func Result(identity *model.Identity, at time.Time) collect.Result {
	out := collect.Result{Availability: model.Partial, ObservedAt: at, Projects: []model.Project{}, Metadata: &collect.SourceMetadata{Version: model.Pointer("v1.25.4")}, Diagnostics: []model.Diagnostic{
		{Code: "engine-selected-by-configured-context", Message: "Rule that selected the engine endpoint in the dashboard's environment. A ddev command started with other variables can use another engine."},
		{Code: "ddev-partial-inventory", Message: "Some projects could not be decided or published."},
	}}
	for _, row := range Rows {
		project := model.Project{ID: identity.ID("project", row[0], Root(row[0])), SourceID: "ddev", Name: row[0], Root: Root(row[0]), State: row[1], ReportedState: row[3], URLs: []string{}, Locality: row[4], Coverage: row[5], ObservedAt: at}
		if row[2] != "" {
			project.StateReason = model.Pointer(row[2])
		}
		out.Projects = append(out.Projects, project)
	}
	return out
}
