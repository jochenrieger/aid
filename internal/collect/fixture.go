package collect

import (
	"context"
	"errors"
	"time"

	"github.com/jochenrieger/aid/internal/model"
)

var FixtureNames = []string{"healthy", "initializing", "empty", "partial", "stale", "unavailable", "hostile", "coverage"}

// The name the one synthetic process of a preset reports, and the one it
// reports in the hostile preset.
const (
	fixtureProcessName = "fixture-server"
	fixtureHostileName = "<img src=x onerror=alert('fixture')> & \"literal\""
)

type fixtureSource struct {
	spec     SourceSpec
	result   Result
	clock    Clock
	preset   string
	store    *Store
	identity *model.Identity
}

func (f *fixtureSource) Spec() SourceSpec { return f.spec }
func (f *fixtureSource) Collect(ctx context.Context) Result {
	result := copyResult(f.result)
	if result.Availability != model.OK && result.Availability != model.Partial {
		return result
	}
	observed := f.clock.Now().Wall.UTC()
	if f.preset == "stale" {
		observed = observed.Add(-2 * time.Minute)
	}
	result.ObservedAt = observed
	for i := range result.Processes {
		result.Processes[i].ObservedAt = observed
	}
	for i := range result.Listeners {
		result.Listeners[i].ObservedAt = observed
	}
	for i := range result.Projects {
		result.Projects[i].ObservedAt = observed
	}
	for i := range result.Exposures {
		result.Exposures[i].ObservedAt = observed
	}
	for i := range result.Containers {
		result.Containers[i].ObservedAt = observed
	}
	for i := range result.LaunchdDefinitions {
		result.LaunchdDefinitions[i].ObservedAt = observed
	}

	if (f.spec.ID == "launchd-runtime" || f.spec.ID == "launchd-disabled") && f.store != nil {
		sel := f.store.LaunchdSelection(ctx, func() time.Time {
			now := f.clock.Now().Wall.UTC()
			if f.preset == "stale" {
				now = now.Add(-2 * time.Minute)
			}
			return now
		}, "")
		observed = f.clock.Now().Wall.UTC()
		if f.preset == "stale" {
			observed = observed.Add(-2 * time.Minute)
		}
		result.ObservedAt = observed
		if sel.State.ObservationScopeID == nil || sel.State.ObservationGeneration == 0 {
			return Result{Availability: model.Unavailable, Diagnostics: []model.Diagnostic{{Code: "launchd-selection-unavailable", Message: "Synthetic selection is not yet available."}}}
		}
		domain := "caller"
		if f.spec.ID == "launchd-disabled" {
			domain = "gui"
		}
		scope := f.identity.ID("launchd-context", f.spec.ID, f.store.Snapshot().CollectorInstance, "501", domain)
		result.ObservationScopeID = model.Pointer(scope)
		result.LaunchdRuntime = []model.LaunchdRuntime{}
		result.LaunchdDisabled = []model.LaunchdDisabled{}
		for i, c := range sel.Candidates {
			id := f.identity.ID("launchd-selected-label", f.spec.ID, f.store.Snapshot().CollectorInstance, "501", domain, c.Label)
			if domain == "caller" {
				row := model.LaunchdRuntime{ID: id, SourceID: f.spec.ID, Label: c.Label, UID: 501, ScopeID: scope, SelectionScopeID: *sel.State.ObservationScopeID, SelectionGeneration: sel.State.ObservationGeneration, Context: domain, ObservedAt: observed, Listed: model.Pointer(true), LastExit: model.Pointer(int32(0))}
				if i == 0 {
					row.PID = model.Pointer(202)
				}
				switch c.Label {
				case "synthetic.exit78":
					row.LastExit = model.Pointer(int32(78))
				case "synthetic.missing-program":
					row.Listed = model.Pointer(false)
					row.LastExit = nil
				}
				if f.preset == "partial" && i > 0 {
					row.Listed = nil
					row.LastExit = nil
				}
				result.LaunchdRuntime = append(result.LaunchdRuntime, row)
			} else {
				state := "not-reported"
				if i == 0 {
					state = "disabled"
				}
				if f.preset == "partial" && i > 0 {
					state = "unknown"
				}
				result.LaunchdDisabled = append(result.LaunchdDisabled, model.LaunchdDisabled{ID: id, SourceID: f.spec.ID, Label: c.Label, UID: 501, ScopeID: scope, SelectionScopeID: *sel.State.ObservationScopeID, SelectionGeneration: sel.State.ObservationGeneration, Context: domain, ObservedAt: observed, OverrideState: state})
			}
		}
	}
	return result
}

// BindFixtureSelection uses actual Store generations for repeated synthetic
// observations. It never resolves or executes a command.
func BindFixtureSelection(sources []Source, store *Store) {
	for _, source := range sources {
		if f, ok := source.(*fixtureSource); ok {
			f.store = store
		}
	}
}

// FixtureSources contains synthetic literals only. It never resolves or runs a
// binary and cannot mutate a running server's observations through HTTP.
func FixtureSources(preset string, host model.Host, identity *model.Identity, at time.Time, clocks ...Clock) ([]Source, error) {
	var clock Clock = NewSystemClock()
	if len(clocks) > 0 && clocks[0] != nil {
		clock = clocks[0]
	}
	found := false
	for _, name := range FixtureNames {
		if name == preset {
			found = true
		}
	}
	if !found {
		return nil, errors.New("unknown fixture preset")
	}
	observed := at
	if preset == "stale" {
		observed = at.Add(-2 * time.Minute)
	}
	start := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	pid := identity.ID("process", "fixture-boot", "101", start.Format(time.RFC3339))
	lid := identity.ID("listener", pid, "tcp", "IPv4", "127.0.0.1", "8080")
	name := fixtureProcessName
	if preset == "hostile" {
		name = fixtureHostileName
	}
	process := model.Process{ID: pid, SourceID: "native", HostID: host.ID, BootID: model.Pointer("fixture-boot"), PID: 101, PPID: model.Pointer(1), UID: 501, StartTime: model.Pointer(start), IdentityAuthoritative: true, DisplayLabel: model.Pointer(name), DisplayLabelProvenance: "ps-comm-process-controlled", ExecutablePath: model.Pointer("/fixture/tools/server"), CWD: model.Pointer("/fixture/project"), ObservedAt: observed}
	listener := model.Listener{ID: lid, SourceID: "native", ProcessID: model.Pointer(pid), ReportedName: model.Pointer(name), ReportedNameProvenance: "lsof-command-display", Protocol: "tcp", Family: "IPv4", Address: "127.0.0.1", Port: 8080, ObservedAt: observed}
	exposure := model.Exposure{ID: identity.ID("exposure", "fixture", "8443", "/"), SourceID: "tailscale", Scope: "node", ScopeID: "fixture", Host: "fixture.example", Port: 8443, Mount: "/", ListenerMode: "https", TargetType: "http-proxy", Target: "http://127.0.0.1:8080", Funnel: model.Pointer(false), Supported: true, ObservedAt: observed}
	project := model.Project{ID: identity.ID("project", "fixture"), SourceID: "ddev", Name: "fixture-project", Root: "/fixture/project", State: "paused", ReportedState: "paused", URLs: []string{"https://fixture.test"}, Locality: "synthetic", Coverage: "synthetic-fixture-only", ObservedAt: observed}
	engineID := identity.ID("container-engine", "synthetic-engine")
	containerID := identity.ID("synthetic-container", "running")
	container := model.Container{ID: identity.ID("container", engineID, containerID), SourceID: "containers", EngineID: engineID, ContainerID: containerID, Names: []string{"/fixture-container"}, State: model.Pointer("running"), ReportedHealth: model.Pointer("healthy"), Ports: []model.ContainerPort{{PrivatePort: 8080, Protocol: "tcp", PublicPort: model.Pointer(18080), BindAddress: model.Pointer("127.0.0.1")}, {PrivatePort: 9000, Protocol: "udp"}}, ObservedAt: observed}
	if preset == "hostile" {
		container.Names = []string{name}
	}
	stoppedID := identity.ID("synthetic-container", "stopped")
	stopped := model.Container{ID: identity.ID("container", engineID, stoppedID), SourceID: "containers", EngineID: engineID, ContainerID: stoppedID, Names: []string{}, State: model.Pointer("exited"), Ports: []model.ContainerPort{}, ObservedAt: observed}
	calendar := []model.LaunchdCalendar{{Minute: model.Pointer(15), Hour: model.Pointer(9), Weekday: model.Pointer(1)}}
	definition := model.LaunchdDefinition{ID: identity.ID("synthetic-definition", "interval"), SourceID: "launchd-definitions", DefinitionPresent: model.Pointer(true), FileName: model.Pointer("synthetic.interval.plist"), ParseStatus: "parsed", LaunchdDeclaration: model.LaunchdDeclaration{Label: model.Pointer("synthetic.interval"), Disabled: model.Pointer(false), StartInterval: model.Pointer(int64(300)), RunAtLoad: model.Pointer(true), KeepAlive: &model.LaunchdKeepAlive{Kind: "boolean", Value: model.Pointer(false), Conditions: []string{}}, Issues: []string{}}, ObservedAt: observed}
	timed := model.LaunchdDefinition{ID: identity.ID("synthetic-definition", "calendar"), SourceID: "launchd-definitions", DefinitionPresent: model.Pointer(true), FileName: model.Pointer("synthetic.calendar.plist"), ParseStatus: "parsed", LaunchdDeclaration: model.LaunchdDeclaration{Label: model.Pointer("synthetic.calendar"), StartCalendarInterval: &calendar, KeepAlive: &model.LaunchdKeepAlive{Kind: "conditional", Conditions: []string{"PathState"}}, Issues: []string{}}, ObservedAt: observed}
	exitFailed := model.LaunchdDefinition{ID: identity.ID("synthetic-definition", "exit78"), SourceID: "launchd-definitions", DefinitionPresent: model.Pointer(true), FileName: model.Pointer("synthetic.exit78.plist"), ParseStatus: "parsed", LaunchdDeclaration: model.LaunchdDeclaration{Label: model.Pointer("synthetic.exit78"), Disabled: model.Pointer(false), StartInterval: model.Pointer(int64(600)), RunAtLoad: model.Pointer(true), Issues: []string{}}, ObservedAt: observed}
	missingProgram := model.LaunchdDefinition{ID: identity.ID("synthetic-definition", "missing-program"), SourceID: "launchd-definitions", DefinitionPresent: model.Pointer(true), FileName: model.Pointer("synthetic.missing-program.plist"), ParseStatus: "parsed", LaunchdDeclaration: model.LaunchdDeclaration{Label: model.Pointer("synthetic.missing-program"), Disabled: model.Pointer(false), RunAtLoad: model.Pointer(true), Issues: []string{"definition-program-missing"}}, ObservedAt: observed}
	missingPath := model.LaunchdDefinition{ID: identity.ID("synthetic-definition", "missing-path"), SourceID: "launchd-definitions", DefinitionPresent: model.Pointer(true), FileName: model.Pointer("synthetic.missing-path.plist"), ParseStatus: "parsed", LaunchdDeclaration: model.LaunchdDeclaration{Label: model.Pointer("synthetic.missing-path"), Disabled: model.Pointer(false), StartInterval: model.Pointer(int64(900)), Issues: []string{"definition-path-missing"}}, ObservedAt: observed}
	if preset == "hostile" {
		definition.Label = model.Pointer(name)
	}
	results := []Result{
		{Availability: model.OK, Complete: true, ObservedAt: observed, Processes: []model.Process{process}, Listeners: []model.Listener{listener}},
		{Availability: model.OK, Complete: true, ObservedAt: observed, Exposures: []model.Exposure{exposure}},
		{Availability: model.OK, Complete: true, ObservedAt: observed, Projects: append([]model.Project{project}, derivedProjects(identity, observed)...)},
		{Availability: model.OK, Complete: true, ObservedAt: observed, ObservationScopeID: model.Pointer(engineID), Containers: []model.Container{container, stopped}},
		{Availability: model.OK, Complete: true, ObservedAt: observed, ObservationScopeID: model.Pointer(identity.ID("synthetic-definition-scope")), LaunchdDefinitions: []model.LaunchdDefinition{definition, timed, exitFailed, missingProgram, missingPath}},
		{Availability: model.OK, Complete: true, ObservedAt: observed},
		{Availability: model.OK, Complete: true, ObservedAt: observed},
	}
	specs := []SourceSpec{
		{ID: "native", Interval: 5 * time.Second, Timeout: 4 * time.Second, Coverage: "synthetic-current-user"},
		{ID: "tailscale", Interval: 30 * time.Second, Timeout: 4 * time.Second, Coverage: "synthetic-configured-routes"},
		{ID: "ddev", Interval: 30 * time.Second, Coverage: "synthetic-source-derived-fixture"},
		{ID: "containers", Interval: 30 * time.Second, Timeout: 4 * time.Second, Coverage: "synthetic-container-inventory; published-ports-not-tested"},
		{ID: "launchd-definitions", Interval: 30 * time.Second, Timeout: 4 * time.Second, Coverage: "synthetic-launchagents-definitions; runtime-state-unknown"},
		{ID: "launchd-runtime", Interval: 30 * time.Second, Timeout: 4 * time.Second, Coverage: "synthetic-selected-labels-caller-context"},
		{ID: "launchd-disabled", Interval: 30 * time.Second, Timeout: 4 * time.Second, Coverage: "synthetic-selected-labels-gui-overrides"},
	}
	sources := []Source{}
	for i, spec := range specs {
		result := results[i]
		switch preset {
		case "initializing":
			result = Result{Availability: model.Initializing}
		case "empty":
			result = Result{Availability: model.OK, Complete: true, ObservedAt: at}
			if spec.ID == "containers" {
				result.ObservationScopeID = model.Pointer(engineID)
			}
			if spec.ID == "launchd-definitions" {
				result.ObservationScopeID = model.Pointer(identity.ID("synthetic-definition-scope"))
			}
		case "partial":
			result.Availability = model.Partial
			result.Complete = false
			result.Diagnostics = []model.Diagnostic{{Code: "synthetic-partial", Message: "Fixture coverage is deliberately incomplete."}}
			if spec.ID == "containers" {
				result.Containers[0].State = nil
				result.Containers[0].ReportedHealth = nil
			}
			if spec.ID == "launchd-definitions" {
				result.LaunchdDefinitions[1].DefinitionPresent = nil
				result.LaunchdDefinitions[1].ParseStatus = "unparsed"
				result.LaunchdDefinitions[1].LaunchdDeclaration = model.LaunchdDeclaration{Issues: []string{"definition-file-unavailable"}}
			}
		case "unavailable":
			result = Result{Availability: model.Unavailable, Diagnostics: []model.Diagnostic{{Code: "synthetic-unavailable", Message: "Fixture source is deliberately unavailable."}}}
		case "coverage":
			if spec.ID == "ddev" {
				spec.Disabled = model.Unsupported
				spec.Reason = "disabled-unsafe-side-effects"
			}
			if spec.ID == "tailscale" {
				spec.Disabled = model.OutOfScope
				spec.Reason = "synthetic-out-of-scope"
			}
			if spec.Disabled != "" {
				result = Result{Availability: spec.Disabled, Diagnostics: []model.Diagnostic{{Code: spec.Reason, Message: "Synthetic fixture source is deliberately excluded from collection."}}}
			}
		}
		sources = append(sources, &fixtureSource{spec: spec, result: result, clock: clock, preset: preset, identity: identity})
	}
	return sources, nil
}

// FixtureCorrelationDependencies lists the source IDs FixtureCorrelator reads.
var FixtureCorrelationDependencies = []string{"native", "tailscale"}

// FixtureCorrelator supplies illustrative evidence, not live matching logic.
// The real conservative correlation implementation belongs to S2.
func FixtureCorrelator(identity *model.Identity) Correlator {
	return func(snapshot model.Snapshot) []model.Correlation {
		rows := []model.Correlation{}
		for _, exposure := range snapshot.Exposures {
			row := model.Correlation{ID: identity.ID("correlation", exposure.ID), ExposureID: model.Pointer(exposure.ID), ListenerIDs: []string{}, ProcessIDs: []string{}, ProjectIDs: []string{}, Outcome: "indeterminate", Method: "synthetic-fixture", Explanation: "Synthetic fixture evidence; no backend health was tested.", Coverage: "synthetic-current-user", Evidence: []model.Evidence{}}
			fresh := true
			for _, source := range snapshot.Sources {
				if source.ID == "native" || source.ID == "tailscale" {
					row.Evidence = append(row.Evidence, model.Evidence{SourceID: source.ID, Generation: source.ObservationGeneration, ObservedAt: source.ObservationTime, Freshness: source.Freshness})
					if source.Freshness != model.Fresh || !source.Complete {
						fresh = false
					}
				}
			}
			if fresh && len(snapshot.Listeners) > 0 {
				row.Outcome = "matched"
				row.ListenerIDs = append(row.ListenerIDs, snapshot.Listeners[0].ID)
			}
			rows = append(rows, row)
		}
		return rows
	}
}

// derivedProjects are synthetic projects in the shape the live DDEV observer
// publishes: a derived state, a reason for every unknown state and no URLs.
func derivedProjects(identity *model.Identity, observed time.Time) []model.Project {
	rows := [][5]string{
		{"fixture-running", "running", "", "running", "derived-registry-engine"},
		{"fixture-stopped", "stopped", "", "stopped", "derived-registry-engine"},
		{"fixture-starting", "unknown", "starting", "starting", "derived-registry-engine"},
		{"fixture-directory-gone", "unknown", "project-directory-missing", "project directory missing", "derived-registry-engine"},
		{"fixture-undecided", "unknown", "db-omission-undetermined", "", "derived-registry-engine"},
		{"fixture-engine-down", "unknown", "engine-unavailable", "", "registry-only"},
		{"fixture-unregistered", "running", "", "running", "engine-only"},
	}
	projects := []model.Project{}
	for _, row := range rows {
		project := model.Project{ID: identity.ID("project", row[0]), SourceID: "ddev", Name: row[0], Root: "/fixture/" + row[0], State: row[1], ReportedState: row[3], URLs: []string{}, Locality: "synthetic", Coverage: row[4], ObservedAt: observed}
		if row[2] != "" {
			project.StateReason = model.Pointer(row[2])
		}
		projects = append(projects, project)
	}
	return projects
}
