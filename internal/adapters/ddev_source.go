package adapters

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/platform"
)

// DDEVConfig configures the DDEV observer. It reads DDEV's registry and the
// whitelisted configuration keys as data and asks a verified local engine for
// its DDEV containers. It runs no DDEV or Docker command, starts no engine and
// changes nothing.
type DDEVConfig struct {
	Identity *model.Identity
	Home     string
	Getenv   func(string) string
	UID      int
	// Peers identifies the engine socket's listener. Without it the source is
	// disabled with PeersReason.
	Peers       platform.PeerInspector
	PeersReason string
	Products    []EngineProduct
	// DefaultSocket replaces /var/run/docker.sock in tests.
	DefaultSocket string
	// RuntimePreference optionally returns "auto" or a recognised runtime name.
	RuntimePreference func() string
	// EngineBudget bounds the engine work, and PublishReserve is the part of
	// the source's deadline kept free after it, so a silent engine still
	// yields this cycle's result. Defaults 3 s and 500 ms.
	EngineBudget   time.Duration
	PublishReserve time.Duration
	Now            func() time.Time
}

// DDEVCoverage is the source coverage text: what is observed and what is not.
const DDEVCoverage = "registry-and-local-engine; derived-state; urls-not-derived"

type ddev struct {
	config DDEVConfig
	spec   collect.SourceSpec
	engine *Engine
}

// DDEVSource returns the observer, or a disabled source where the listener of
// the engine socket cannot be identified: unsupported on a system without an
// inspector, unavailable on a macOS build without the bridge.
func DDEVSource(c DDEVConfig) collect.Source {
	spec := collect.SourceSpec{ID: "ddev", Interval: 30 * time.Second, Timeout: 4 * time.Second, Coverage: DDEVCoverage}
	if c.Peers == nil || c.Identity == nil || c.Home == "" {
		spec.Disabled, spec.Reason = model.Unavailable, c.PeersReason
		if c.PeersReason == platform.UnsupportedPlatform {
			spec.Disabled = model.Unsupported
		}
		if spec.Reason == "" {
			spec.Reason = "ddev-observer-not-configured"
		}
		return collect.Stub{Definition: spec}
	}
	if c.Getenv == nil {
		c.Getenv = os.Getenv
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.EngineBudget <= 0 {
		c.EngineBudget = 3 * time.Second
	}
	if c.PublishReserve <= 0 {
		c.PublishReserve = 500 * time.Millisecond
	}
	engine := NewEngine(EngineConfig{Home: c.Home, Getenv: c.Getenv, UID: c.UID, Peers: c.Peers, Products: c.Products, DefaultSocket: c.DefaultSocket, RuntimePreference: c.RuntimePreference})
	return &ddev{config: c, spec: spec, engine: engine}
}

func (s *ddev) Spec() collect.SourceSpec { return s.spec }

func note(code, message string) model.Diagnostic {
	return model.Diagnostic{Code: code, Message: message}
}

func engineBudgetContext(ctx context.Context, budget, reserve time.Duration) (context.Context, context.CancelFunc) {
	if deadline, bounded := ctx.Deadline(); bounded {
		reserved := deadline.Add(-reserve)
		if time.Until(reserved) < budget {
			return context.WithDeadline(ctx, reserved)
		}
	}
	return context.WithTimeout(ctx, budget)
}

func (s *ddev) Collect(ctx context.Context) collect.Result {
	at := s.config.Now().UTC()
	outOfScope := func(code string) collect.Result {
		return collect.Result{Availability: model.OutOfScope, ObservedAt: at, Diagnostics: []model.Diagnostic{note(code, "The selected engine endpoint is not a verified local engine; it received no request.")}}
	}
	// Selection and the file checks come first and open no connection.
	plan := s.engine.Plan()
	if plan.Scope == EngineOutOfScope {
		return outOfScope(plan.Code)
	}
	directory := DDEVGlobalDirectory(s.config.Home, s.config.Getenv)
	globalDir, openOutcome, openCode := openGlobalDirectoryHandle(directory)
	if openCode != "" {
		if containedDirectories == nil {
			data, problem := ReadBounded(filepath.Join(directory, "project_list.yaml"), MaxRegistryBytes)
			if problem != "" {
				return failed("registry-"+problem, at)
			}
			registry, _, code := decodeRegistry(data)
			if code != "" {
				return failed(code, at)
			}
			out := collect.Result{Availability: model.Partial, ObservedAt: at, Projects: []model.Project{}, Diagnostics: []model.Diagnostic{note(openCode, "DDEV global overrides must be absent and their directory readable; project states are unknown.")}}
			for _, entry := range registry {
				out.Projects = append(out.Projects, model.Project{ID: s.config.Identity.ID("project", entry.name, entry.root), SourceID: "ddev", Name: entry.name, Root: entry.root, State: "unknown", StateReason: model.Pointer(openCode), URLs: []string{}, Locality: "unverified", Coverage: "registry-only", ObservedAt: at})
			}
			return out
		}
		switch openOutcome {
		case platform.Gone:
			return failed("registry-missing", at)
		case platform.Denied:
			return failed("registry-denied", at)
		default:
			return failed(openCode, at)
		}
	}
	defer globalDir.Close()
	data, problem := globalDir.readFile("project_list.yaml", MaxRegistryBytes)
	if problem != "" {
		return failed("registry-"+problem, at)
	}
	registry, skipped, code := decodeRegistry(data)
	if code != "" {
		return failed(code, at)
	}
	// Preserve the registered inventory as unknown when the effective global
	// configuration is outside the reviewed lane. Never inspect overrides.
	globalRefusal := func(code string) collect.Result {
		out := collect.Result{Availability: model.Partial, ObservedAt: at, Projects: []model.Project{}, Diagnostics: []model.Diagnostic{note(code, "DDEV global overrides must be absent and their directory readable; project states are unknown.")}}
		for _, entry := range registry {
			out.Projects = append(out.Projects, model.Project{ID: s.config.Identity.ID("project", entry.name, entry.root), SourceID: "ddev", Name: entry.name, Root: entry.root, State: "unknown", StateReason: model.Pointer(code), URLs: []string{}, Locality: "unverified", Coverage: "registry-only", ObservedAt: at})
		}
		return out
	}
	overrideCode := globalDir.checkOverrides()
	globalOverridesPresent := false
	if overrideCode == "global-overrides-unsupported" {
		// Warn instead of blanket-refusing observation when global_config.*.y*ml
		// drop-ins exist; never open or evaluate the override files themselves.
		globalOverridesPresent = true
	} else if overrideCode != "" {
		return globalRefusal(overrideCode)
	}
	// The engine gets less time than the source has left, so that a deadline
	// on the engine is published as this cycle's result and not discarded
	// with it. The reads before this point count against the same deadline.
	budget, release := engineBudgetContext(ctx, s.config.EngineBudget, s.config.PublishReserve)
	engine := s.engine.Fetch(budget, plan)
	release()
	if engine.Scope == EngineOutOfScope {
		return outOfScope(engine.Code)
	}
	out := collect.Result{Availability: model.OK, Complete: true, ObservedAt: at, Projects: []model.Project{}}
	warn := func(code, message string) {
		for _, existing := range out.Diagnostics {
			if existing.Code == code {
				return
			}
		}
		out.Diagnostics = append(out.Diagnostics, note(code, message))
	}
	partial := func(code, message string) {
		out.Availability, out.Complete = model.Partial, false
		warn(code, message)
	}
	if globalOverridesPresent {
		warn("global-overrides-present", "Global DDEV override files (global_config.*.y*ml) exist; observed states use global_config.yaml and may not reflect override settings.")
	}
	if engine.Rule != "" {
		out.Diagnostics = append(out.Diagnostics, note("engine-selected-by-"+engine.Rule, "Rule that selected the engine endpoint in the dashboard's environment. A ddev command started with other variables can use another engine."))
	}
	globalOmit, version, globalKnown := []string(nil), "", false
	if data, problem = globalDir.readFile("global_config.yaml", MaxConfigBytes); problem == "" {
		globalOmit, version, globalKnown = decodeGlobal(data)
	}
	if postCode := globalDir.checkOverrides(); postCode == "global-overrides-unsupported" {
		warn("global-overrides-present", "Global DDEV override files (global_config.*.y*ml) exist; observed states use global_config.yaml and may not reflect override settings.")
	} else if postCode != "" {
		return globalRefusal(postCode)
	}
	verified := false
	for _, known := range VerifiedDDEVVersions {
		verified = verified || (globalKnown && version == known)
	}
	validVersion := globalKnown && len(version) <= 40 && versionPattern.MatchString(strings.TrimPrefix(version, "v"))
	if validVersion {
		out.Metadata = &collect.SourceMetadata{Version: model.Pointer(version)}
	}
	if !verified {
		if validVersion && ddevVersionMeetsFloor(version) {
			warn("ddev-version-untested", "DDEV version meets the supported minimum ("+MinDDEVVersion+") but differs from the last reviewed release; newer fields may not be reflected.")
		} else {
			partial("ddev-version-unverified", "The state mapping was read against another DDEV version than the one last started here.")
		}
	}
	if skipped > 0 {
		partial("ddev-partial-inventory", "Some projects could not be decided or published.")
	}
	publish := func(row derived, locality string) {
		project := model.Project{ID: s.config.Identity.ID("project", row.name, row.root), SourceID: "ddev", Name: row.name, Root: row.root, State: "unknown", ReportedState: row.status, URLs: []string{}, Locality: locality, Coverage: row.coverage, ObservedAt: at}
		if row.reason == "" {
			project.State = row.status
		} else {
			project.StateReason = model.Pointer(row.reason)
		}
		out.Projects = append(out.Projects, project)
	}
	containers := []container{}
	if engine.Scope == EngineLocal {
		containers, engine.Code = decodeContainers(engine.Containers)
	}
	if engine.Code != "" {
		// Engine absence never means stopped: the registry entries stay
		// visible with an unknown state, and no earlier state is carried over.
		partial(engine.Code, "The local engine gave no usable answer; project states are unknown.")
		for _, entry := range registry {
			publish(derived{name: entry.name, root: entry.root, reason: "engine-unavailable", coverage: "registry-only"}, "unverified")
		}
		return out
	}
	rows := derive(inputs{registry: registry, containers: containers, files: directoryFacts, omitted: func(root string) (bool, bool) {
		if !globalKnown {
			return false, false
		}
		return databaseOmitted(root, globalOmit)
	}})
	for _, row := range rows {
		if !projectName(row.name) || !projectRoot(row.root) {
			partial("ddev-partial-inventory", "Some projects could not be decided or published.")
			continue
		}
		if row.undecided {
			partial("ddev-partial-inventory", "Some projects could not be decided or published.")
		}
		// Only a state that came from the verified local engine makes a
		// record local. A missing directory or configuration and an
		// undecided record say nothing about the engine.
		locality := "unverified"
		if row.engine {
			locality = "verified-local"
		}
		publish(row, locality)
	}
	if postCode := globalDir.checkOverrides(); postCode == "global-overrides-unsupported" {
		warn("global-overrides-present", "Global DDEV override files (global_config.*.y*ml) exist; observed states use global_config.yaml and may not reflect override settings.")
	} else if postCode != "" {
		return globalRefusal(postCode)
	}
	if pathCode := globalDir.verifyPath(); pathCode != "" {
		return globalRefusal(pathCode)
	}
	return out
}
