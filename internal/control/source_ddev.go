//go:build unix

package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jochenrieger/aid/internal/adapters"
)

// Direct-root DDEV surfaces derive from the same project declarations as command
// servers (plan 026), but they never run through a shell: a declared up
// string must be one of five exact forms, and each form maps to fixed manager
// invocations. Everything else about a DDEV-backed root stays visible as a
// surface whose Start is unavailable. Explicit Stop is decided separately,
// from the current identity and resources, never from the startup syntax.

type ddevForm struct {
	// vite adds the project's own vite command as the second phase.
	vite bool
	// ghost adds the project's prepared Ghost command as the second phase:
	// the fixed ghostCommand, which the source facts bind by content.
	ghost bool
	// runHooks is the normal form: hooks must be proven absent before every
	// manager invocation. Otherwise the declaration skips them explicitly.
	runHooks bool
}

// ddevForms are the only accepted complete up strings, after trimming the
// outer white space. Nothing is tokenised.
var ddevForms = map[string]ddevForm{
	"ddev start":              {vite: false, runHooks: true},
	"ddev start && ddev vite": {vite: true, runHooks: true},
	"ddev --skip-hooks start": {vite: false, runHooks: false},
	"ddev --skip-hooks start && ddev --skip-hooks vite": {vite: true, runHooks: false},
	// The prepared Ghost form exists only with explicitly skipped hooks.
	"ddev --skip-hooks start && ddev --skip-hooks " + ghostCommand: {ghost: true, runHooks: false},
}

// ghostCommand is the one custom command the Ghost form runs: a reviewed
// project command that execs Ghost in the foreground. The verb is this
// package's constant; nothing of the declaration selects it.
const ghostCommand = "ghost-start-prepared"

// ghostHealth is the only accepted health list of the Ghost form, in this
// order, on the primary origin: the environment's PHP status, then Ghost's
// own site route, which answers only once Ghost itself is ready.
var ghostHealth = []string{"/phpstatus", "/ghost/api/admin/site/"}

func parseDDEVUp(up string) (ddevForm, bool) {
	form, ok := ddevForms[strings.TrimSpace(up)]
	return form, ok
}

// ddevSource is what a DDEV surface adds to its in-memory record.
type ddevSource struct {
	runHooks bool
	// requireHooksAbsent holds for legacy PROJECT.yml normal forms (ddev start
	// without --skip-hooks), where hooks must be proven absent before every
	// manager invocation. When .aid.yml explicitly sets skip_hooks: false,
	// runHooks is true and requireHooksAbsent is false so configured hooks run.
	requireHooksAbsent bool
	// identified: the declared name, its exact registration and the verified
	// manager are established. Only then can a Stop target be derived.
	identified bool
	// inputs is the digest of the DDEV source files the record was resolved
	// with; an observation must show the same before every phase.
	inputs string
	// nestedForm marks the nested declaration; nested is its proven child
	// directory, nil when it is not proven.
	nestedForm bool
	nested     *nestedDDEV
}

// Fixed notes. They explain, they never carry a value of the project.
const (
	noteHooksSkipped     = "Global and project hooks explicitly skipped"
	noteHooksEnabled     = "Project hooks enabled by .aid.yml"
	noteNoHooks          = "No global or project hooks configured"
	noteHooksConfigured  = "Global or project hooks configured: declare ddev --skip-hooks to start"
	noteFormUnsupported  = "Start needs one of the supported DDEV declarations"
	noteNoStartup        = "No startup command is declared"
	noteRouting          = "Declared addresses do not match this project's DDEV routing"
	noteDDEVNoHealth     = "Start needs explicit DDEV health checks"
	noteGlobalOverrides  = "DDEV global overrides must be absent and their directory readable"
	noteNotLocal         = "DDEV configuration is not proven local-only"
	noteIdentity         = "DDEV project identity could not be established"
	noteManager          = "The DDEV executable could not be verified (requires official DDEV >= v1.23.3)"
	noteViteCommand      = "The project's vite command is missing"
	noteGhostCommand     = "The project's ghost-start-prepared command is missing"
	noteAppCommand       = "The declared DDEV web command is missing"
	noteWebMountUnsafe   = "DDEV web container mounts may override the verified web command"
	noteStopSkipsHooks   = "Stop skips global and project hooks"
	noteHooksAddedOwned  = "Stop waits: global or project hooks are configured or undecided"
	ddevViteClientPath   = "/@vite/client"
	ddevSupportedProject = "ddev.site"
	maxVitePrefixParts   = 16
	urlUnreserved        = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~"
)

// ddevManager is the resolved and verified manager executable.
type ddevManager struct {
	executable, resolved, sum, version string
}

// manager resolves ddev in the captured search path, as a shell would, and
// proves it to be an official DDEV build at or above MinDDEVVersion. The
// version is read from the binary's own build record; the executable is never
// run to ask.
func (c *catalogueSource) manager() (ddevManager, bool) {
	for _, directory := range strings.Split(c.path, ":") {
		if !cleanAbsolute(directory) {
			continue
		}
		candidate := filepath.Join(directory, "ddev")
		info, err := os.Stat(candidate)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			return ddevManager{}, false
		}
		resolved, sum, err := c.hasher.sum(candidate, false)
		if err != nil {
			return ddevManager{}, false
		}
		command, version, err := c.hasher.build(resolved, sum)
		verified := err == nil && command == ddevCommand && adapters.DDEVControlVersionSupported(version)
		return ddevManager{executable: candidate, resolved: resolved, sum: sum, version: version}, verified
	}
	return ddevManager{}, false
}

type ddevOrigin struct {
	scheme, host, port string
}

// ddevAddress holds an address to the routing of this project: a canonical
// http or https URL on a name under the supported TLD, with the effective
// router port of its scheme.
func ddevAddress(raw string, facts adapters.DDEVSourceFacts) (ddevOrigin, *url.URL, bool) {
	target, _, err := Endpoint{URL: raw}.target()
	if err != nil || facts.TLD != ddevSupportedProject {
		return ddevOrigin{}, nil, false
	}
	host := target.Hostname()
	if host != strings.ToLower(host) || net.ParseIP(host) != nil || !strings.HasSuffix(host, "."+facts.TLD) {
		return ddevOrigin{}, nil, false
	}
	port, routed := target.Port(), map[string]string{"http": facts.HTTPPort, "https": facts.HTTPSPort}[target.Scheme]
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[target.Scheme]
	}
	if port != routed {
		return ddevOrigin{}, nil, false
	}
	return ddevOrigin{scheme: target.Scheme, host: host, port: port}, target, true
}

// ddevEndpoints assigns the declared health addresses to the phases. The
// primary address is on <name>.<tld>; every health address of the
// environment is on that origin. A Vite form needs exactly one absolute
// client address, /@vite/client under an optional declared prefix, on one
// distinct origin, an additional host name of the project, confirmed by its
// one literal VITE_SERVER_URI.
func ddevEndpoints(surface declaredSurface, form ddevForm, facts adapters.DDEVSourceFacts) ([]Endpoint, bool) {
	if len(surface.health) > maxSurfaceHealth {
		return nil, false
	}
	primary, base, ok := ddevAddress(surface.url, facts)
	if !ok || primary.host != strings.ToLower(facts.Name)+"."+facts.TLD {
		return nil, false
	}
	if form.ghost {
		return ghostEndpoints(surface, base)
	}
	readiness, environment, vite := []Endpoint{}, 0, ddevOrigin{}
	for _, entry := range surface.health {
		address := entry
		if strings.HasPrefix(entry, "/") {
			if strings.HasPrefix(entry, "//") {
				return nil, false
			}
			address = base.Scheme + "://" + base.Host + entry
		}
		origin, target, ok := ddevAddress(address, facts)
		switch {
		case !ok:
			return nil, false
		case origin == primary:
			environment++
			readiness = append(readiness, Endpoint{ID: "environment-" + itoa(environment), URL: address, Phase: PhaseEnvironment})
		case form.vite && vite == ddevOrigin{} && !strings.HasPrefix(entry, "/") && viteClientPath(address, target) && additionalHost(origin.host, facts):
			vite = origin
			readiness = append(readiness, Endpoint{ID: "vite", URL: address, Phase: PhaseVite})
		default:
			return nil, false
		}
	}
	if environment == 0 || form.vite != (vite != ddevOrigin{}) {
		return nil, false
	}
	if form.vite {
		declared, _, ok := ddevServerOrigin(facts)
		if !ok || declared != vite {
			return nil, false
		}
	}
	return readiness, true
}

// ghostEndpoints accepts exactly the Ghost form's health list. The first
// address is the environment's, the second Ghost's; both are on the primary
// origin the caller has proven.
func ghostEndpoints(surface declaredSurface, base *url.URL) ([]Endpoint, bool) {
	if len(surface.health) != len(ghostHealth) {
		return nil, false
	}
	for i, entry := range surface.health {
		if entry != ghostHealth[i] {
			return nil, false
		}
	}
	origin := base.Scheme + "://" + base.Host
	return []Endpoint{{ID: "environment-1", URL: origin + ghostHealth[0], Phase: PhaseEnvironment}, {ID: "ghost", URL: origin + ghostHealth[1], Phase: PhaseGhost}}, true
}

// viteClientPath accepts /@vite/client, or it under at most 16 non-empty
// segments of ASCII unreserved characters other than . and .., as spelled in
// the declaration. An escape, a query or fragment marker, a backslash, an
// empty or dot segment refuses the address; nothing is normalized into one.
func viteClientPath(address string, target *url.URL) bool {
	path, found := strings.CutPrefix(address, target.Scheme+"://"+target.Host)
	if !found || path != target.Path || target.RawQuery != "" || target.ForceQuery {
		return false
	}
	prefix, found := strings.CutSuffix(path, ddevViteClientPath)
	if !found {
		return false
	}
	if prefix == "" {
		return true
	}
	segments := strings.Split(strings.TrimPrefix(prefix, "/"), "/")
	if len(segments) > maxVitePrefixParts {
		return false
	}
	for _, segment := range segments {
		if segment == "" || segment == "." || segment == ".." || strings.TrimLeft(segment, urlUnreserved) != "" {
			return false
		}
	}
	return true
}

func additionalHost(host string, facts adapters.DDEVSourceFacts) bool {
	for _, name := range facts.AdditionalHostnames {
		if host == name+"."+facts.TLD {
			return true
		}
	}
	return false
}

// ddevServerOrigin reads the one literal VITE_SERVER_URI as an origin.
func ddevServerOrigin(facts adapters.DDEVSourceFacts) (ddevOrigin, string, bool) {
	if !facts.ViteServerDecided || facts.ViteServerURI == "" {
		return ddevOrigin{}, "", false
	}
	parsed, err := url.Parse(facts.ViteServerURI)
	if err != nil || parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" || (parsed.Path != "" && parsed.Path != "/") {
		return ddevOrigin{}, "", false
	}
	origin, _, ok := ddevAddress(parsed.Scheme+"://"+parsed.Host+"/", facts)
	return origin, facts.ViteServerURI, ok
}

// ddevRecords builds the records of every declared surface at a DDEV-backed
// root. A surface whose Start cannot be established, including one that
// declares no up at all, stays visible with its reason and Start disabled:
// an explicit Stop of the running project needs its identity, not its
// startup command. None of them ever falls through to a shell.
func (c *catalogueSource) ddevRecords(project catalogueProject, manifest declaredManifest, manager func() (ddevManager, bool), facts adapters.DDEVSourceFacts) []Installed {
	out := []Installed{}
	for _, surface := range manifest.surfaces {
		if surface.up != "" && !commandText(surface.up) {
			continue
		}
		out = append(out, c.ddevRecord(project, manifest, surface, ddevPlacement{root: project.root}, facts, manager))
	}
	return out
}

// ddevPlacement is where a DDEV surface's project is: the catalogue root
// itself, or for the nested form the proven child directory. A placement
// with a refusal identifies nothing; its surface is a row with that fixed
// reason only.
type ddevPlacement struct {
	root string
	// nestedForm: the surface declares the exact nested form, whose only
	// invocations are the fixed --skip-hooks start and stop.
	nestedForm bool
	// nested is the proven child; nil unless the nested form was proven.
	nested *nestedDDEV
	// refused and refusedNote say why nothing is identified.
	refused, refusedNote string
}

// ddevRecord builds the record of one declared DDEV surface at a placement.
func (c *catalogueSource) ddevRecord(project catalogueProject, manifest declaredManifest, surface declaredSurface, placement ddevPlacement, facts adapters.DDEVSourceFacts,
	manager func() (ddevManager, bool)) Installed {
	spec := &sourceSpec{command: surface.up, openURL: surface.url, ddev: &ddevSource{inputs: facts.Digest, nestedForm: placement.nestedForm, nested: placement.nested}}
	blocked := func(reason, note string) {
		if spec.unsupported == "" {
			spec.unsupported = reason
		}
		if note != "" && len(spec.notes) < MaxNotes-1 {
			spec.notes = append(spec.notes, note)
		}
	}
	found, verified := ddevManager{}, false
	if placement.refused != "" {
		// Nothing of the project was read: no identity, no manager.
		blocked(placement.refused, placement.refusedNote)
		facts = adapters.DDEVSourceFacts{}
		spec.ddev.inputs = ""
	} else if facts.GlobalConfigProblem != "" {
		blocked(ReasonAdmissionIncomplete, noteGlobalOverrides)
	} else {
		identified := facts.Decided && facts.Registered && ddevName.MatchString(facts.Name)
		if !identified {
			blocked(ReasonAdmissionIncomplete, noteIdentity)
		}
		found, verified = manager()
		if !verified {
			blocked(ReasonPrerequisiteMissing, noteManager)
		}
		spec.ddev.identified = identified && verified
	}
	form, known := parseDDEVUp(surface.up)
	if placement.nestedForm {
		form, known = ddevForm{}, true
	}
	readiness := []Endpoint{}
	switch {
	case surface.up == "":
		blocked(ReasonSourceUnavailable, noteNoStartup)
	case placement.refused != "" || facts.GlobalConfigProblem != "":
	case !known:
		blocked(ReasonSourceUnavailable, noteFormUnsupported)
	default:
		spec.ddev.runHooks = form.runHooks
		spec.ddev.requireHooksAbsent = form.runHooks
		switch {
		case !form.runHooks:
			spec.notes = append(spec.notes, noteHooksSkipped)
		case facts.HooksAbsent:
			spec.notes = append(spec.notes, noteNoHooks)
		default:
			blocked(ReasonSourceUnavailable, noteHooksConfigured)
		}
		if !facts.LocalOnly {
			blocked(ReasonAdmissionIncomplete, noteNotLocal)
		}
		if form.vite && !facts.ViteCommand {
			blocked(ReasonSourceUnavailable, noteViteCommand)
		}
		if form.ghost && !facts.GhostPrepared {
			blocked(ReasonSourceUnavailable, noteGhostCommand)
		}
		var ok bool
		if readiness, ok = ddevEndpoints(surface, form, facts); !ok {
			readiness = []Endpoint{}
			if len(surface.health) == 0 {
				blocked(ReasonSourceUnavailable, noteDDEVNoHealth)
			} else {
				blocked(ReasonSourceUnavailable, noteRouting)
			}
		}
	}
	recipe := &DDEVRecipe{Executable: found.executable, Name: facts.Name, Version: found.version, Path: c.path, Vite: known && form.vite, ghost: known && form.ghost}
	if !ddevName.MatchString(facts.Name) {
		recipe.Name = ""
	}
	urls := []string{}
	for _, endpoint := range readiness {
		urls = append(urls, endpoint.Phase+" "+endpoint.URL)
	}
	binding, _ := json.Marshal(struct {
		RecordKey, Project, Root, Name, Catalogue, Surface, Up, URL, Manager, Executable, Resolved, Sum, Inputs, Unsupported, Path string
		RunHooks, Vite, Ghost, Identified                                                                                          bool
		Readiness                                                                                                                  []string
	}{project.recordKey, project.id, placement.root, manifest.name, manifest.catalogueID, surface.id, surface.up, surface.url, facts.Name, found.executable, found.resolved,
		found.sum, facts.Digest, spec.unsupported, c.path, spec.ddev.runHooks, recipe.Vite, recipe.ghost, spec.ddev.identified, urls})
	if placement.nestedForm || placement.refused != "" {
		// A nested placement also binds the catalogue project's root, the
		// child, the proven directory identities and the current catalogue
		// roots below the project.
		extra, _ := json.Marshal(struct {
			Wrapper, Proof, Refused string
			Nested                  bool
			Boundaries              []string
		}{project.root, nestedProof(placement.nested), placement.refusedNote, placement.nestedForm, nestedRoots(project.root, c.roots)})
		binding = append(binding, extra...)
	}
	digest := sha256.Sum256(binding)
	return Installed{
		ID: EnrollmentID(project.recordKey, surface.id),
		Enrollment: Enrollment{Schema: EnrollmentSchema, RecordKey: project.recordKey, SurfaceID: surface.id, Label: surface.id, Manager: ManagerDDEV,
			Root: placement.root, Cwd: placement.root, DDEV: recipe, Readiness: readiness},
		Resolved: found.resolved, ExecutableSum: found.sum, Snapshot: hex.EncodeToString(digest[:]), source: spec,
	}
}

// runsHooks says whether this record's manager invocations run global and
// project hooks.
func (r *Installed) runsHooks() bool {
	return r.source != nil && r.source.ddev != nil && r.source.ddev.runHooks
}

// requiresHooksAbsent says whether this record's hook policy requires proving
// that no global or project hooks are configured before every manager
// invocation (legacy PROJECT.yml normal form). When .aid.yml explicitly sets
// skip_hooks: false, runsHooks is true while requiresHooksAbsent is false.
func (r *Installed) requiresHooksAbsent() bool {
	return r.source != nil && r.source.ddev != nil && r.source.ddev.runHooks && r.source.ddev.requireHooksAbsent
}

// ddevArguments are the fixed invocation of one manager verb for a record.
func ddevArguments(record Installed, verb string) []string {
	if record.runsHooks() {
		return []string{verb}
	}
	return []string{"--skip-hooks", verb}
}

// ddevAppArguments builds the fixed invocation for the secondary DDEV app
// phase. Generic .aid.yml web_command phases (PhaseApp) execute strictly via
// the built-in DDEV "exec" command targeting the web container with "--raw"
// and the exact verified script path under /var/www/html/.ddev/commands/web/,
// so global --skip-hooks is always parsed by Cobra, no host/built-in/alias
// dispatch is possible, and no unintended arguments are forwarded.
func ddevAppArguments(record Installed, phase, verb string) []string {
	if phase == PhaseApp {
		scriptPath := "/var/www/html/.ddev/commands/web/" + verb
		if record.runsHooks() {
			return []string{"exec", "--service=web", "--raw", "--", scriptPath}
		}
		return []string{"--skip-hooks", "exec", "--service=web", "--raw", "--", scriptPath}
	}
	return ddevArguments(record, verb)
}

// hasPhaseEndpoints reports whether record declares at least one readiness
// endpoint for the given phase.
func (r *Installed) hasPhaseEndpoints(phase string) bool {
	for _, ep := range r.Readiness {
		if ep.Phase == phase {
			return true
		}
	}
	return false
}

// appPhase is the long-lived owned child a DDEV record runs after its ready
// environment: Vite, the prepared Ghost server, a generic .aid.yml
// web_command, or none.
func (r *Installed) appPhase() (phase, verb string, deadline time.Duration) {
	switch {
	case r.DDEV == nil:
	case r.DDEV.Vite:
		return PhaseVite, "vite", viteDeadline
	case r.DDEV.ghost && r.source != nil && r.source.ddev != nil:
		return PhaseGhost, ghostCommand, ghostDeadline
	case r.DDEV.webCommand != "" && r.source != nil && r.source.ddev != nil:
		return PhaseApp, r.DDEV.webCommand, appDeadline
	}
	return "", "", 0
}

// sessionCommand separates the two dimensions a record has: its origin
// (declared or enrolled) and its manager. Only a declared command runs in
// an anchored session.
func (r *Installed) sessionCommand() bool {
	return r.source != nil && r.Manager == ManagerCommand
}

// sameStopIdentity says whether a freshly resolved record names the same
// project to stop as the accepted one: the same row, root, declared name,
// nested directory identities and the same verified manager executable.
func sameStopIdentity(accepted, current Installed) bool {
	return current.source != nil && current.source.ddev != nil && current.source.ddev.identified && current.Manager == ManagerDDEV && current.DDEV != nil && accepted.DDEV != nil &&
		accepted.RecordKey == current.RecordKey && accepted.SurfaceID == current.SurfaceID && accepted.Root == current.Root && accepted.DDEV.Name == current.DDEV.Name &&
		accepted.DDEV.Executable == current.DDEV.Executable && accepted.Resolved == current.Resolved && accepted.ExecutableSum == current.ExecutableSum &&
		recordNestedProof(accepted) == recordNestedProof(current)
}

// loopbackResolver proves that a host name resolves to loopback addresses
// only.
type loopbackResolver interface {
	Loopback(ctx context.Context, host string) bool
}

// endpointsLocal proves, before a start, that every address of the record
// resolves entirely to loopback. Each probe resolves and pins again.
func (s *Supervisor) endpointsLocal(record Installed) bool {
	if s.config.Resolver == nil || record.source == nil {
		return false
	}
	addresses := []string{record.source.openURL}
	for _, endpoint := range record.Readiness {
		addresses = append(addresses, endpoint.URL)
	}
	for _, address := range addresses {
		target, _, err := Endpoint{URL: address}.target()
		if err != nil {
			return false
		}
		ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
		local := s.config.Resolver.Loopback(ctx, target.Hostname())
		cancel()
		if !local {
			return false
		}
	}
	return true
}

// sourceCurrent reads the declarations again and reports whether the record
// is still exactly the accepted one.
func (s *Supervisor) sourceCurrent(record Installed) bool {
	s.refreshSource(true)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.digests[record.ID] == record.Snapshot
}
