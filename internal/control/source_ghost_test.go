//go:build unix

package control

import (
	"strings"
	"testing"

	"github.com/jochenrieger/aid/internal/adapters"
)

// The prepared Ghost form, resolved from synthetic declarations and injected
// DDEV source facts only. No DDEV, engine, registry or Ghost is touched.

const (
	ghostUp     = "ddev --skip-hooks start && ddev --skip-hooks ghost-start-prepared"
	ghostEnvURL = webURL + "phpstatus"
	ghostURL    = webURL + "ghost/api/admin/site/"
)

func ghostFacts() adapters.DDEVSourceFacts {
	facts := ddevFacts()
	facts.GhostPrepared = true
	return facts
}

func ghostSurface(health ...string) declaredSurface {
	if health == nil {
		health = []string{"/phpstatus", "/ghost/api/admin/site/"}
	}
	return declaredSurface{id: "web", url: webURL, up: ghostUp, health: health}
}

func TestGhostFormIsOneExactSkipHooksForm(t *testing.T) {
	if form, ok := parseDDEVUp("  " + ghostUp + "\n"); !ok || !form.ghost || form.vite || form.runHooks {
		t.Fatalf("ghost form: %+v %v", form, ok)
	}
	for _, up := range []string{
		"ddev start && ddev ghost-start-prepared",
		"ddev --skip-hooks start && ddev ghost-start-prepared",
		"ddev start && ddev --skip-hooks ghost-start-prepared",
		"ddev --skip-hooks start && ddev --skip-hooks ghost-start-prepared --port 1",
		"ddev --skip-hooks start && ddev --skip-hooks ghost-start-prepared && true",
		"ddev --skip-hooks start && ddev --skip-hooks ghost-start",
		"ddev --skip-hooks start && ddev --skip-hooks ghost-start-prepared;",
		"ddev --skip-hooks start  && ddev --skip-hooks ghost-start-prepared",
		"ddev --skip-hooks start && ddev --skip-hooks vite && ddev --skip-hooks ghost-start-prepared",
		"cd ghost && ddev --skip-hooks start && ddev --skip-hooks ghost-start-prepared",
		"ddev --skip-hooks ghost-start-prepared",
		"ddev --skip-hooks start && ddev --skip-hooks exec node current/index.js",
	} {
		if _, ok := parseDDEVUp(up); ok {
			t.Errorf("accepted %q", up)
		}
	}
}

func TestGhostRecordsNeedTheExactHealthListAndTheBoundCommand(t *testing.T) {
	h := newHarness(t)
	record := h.ddevDeclared(ghostFacts(), ghostSurface())[0]
	if record.source.unsupported != "" || !record.DDEV.ghost || record.DDEV.Vite || record.runsHooks() || !hasNotes(record, noteHooksSkipped) {
		t.Fatalf("ghost record: %+v %+v", record.source, record.DDEV)
	}
	want := []Endpoint{{ID: "environment-1", URL: ghostEnvURL, Phase: PhaseEnvironment}, {ID: "ghost", URL: ghostURL, Phase: PhaseGhost}}
	if len(record.Readiness) != 2 || record.Readiness[0] != want[0] || record.Readiness[1] != want[1] {
		t.Fatalf("readiness: %+v", record.Readiness)
	}
	if phase, verb, deadline := record.appPhase(); phase != PhaseGhost || verb != ghostCommand || deadline != ghostDeadline {
		t.Fatalf("app phase: %q %q %v", phase, verb, deadline)
	}
	if got := strings.Join(ddevArguments(record, ghostCommand), " "); got != "--skip-hooks ghost-start-prepared" {
		t.Fatalf("arguments: %s", got)
	}
	if phases := basePhases(record); len(phases) != 2 || phases[0].ID != PhaseEnvironment || phases[1].ID != PhaseGhost || phases[1].Label != "Ghost server" {
		t.Fatalf("phases: %+v", phases)
	}

	// Any other list is the project's routing not matching the form.
	for name, health := range map[string][]string{
		"reversed":             {"/ghost/api/admin/site/", "/phpstatus"},
		"environment only":     {"/phpstatus"},
		"ghost only":           {"/ghost/api/admin/site/"},
		"extra address":        {"/phpstatus", "/ghost/api/admin/site/", "/"},
		"root instead":         {"/", "/ghost/api/admin/site/"},
		"no trailing slash":    {"/phpstatus", "/ghost/api/admin/site"},
		"absolute spelling":    {ghostEnvURL, ghostURL},
		"query":                {"/phpstatus", "/ghost/api/admin/site/?x=1"},
		"vite address":         {"/phpstatus", viteURL},
		"other ghost route":    {"/phpstatus", "/ghost/"},
		"duplicate":            {"/phpstatus", "/phpstatus"},
		"scheme-relative path": {"//synthetic-project.ddev.site/phpstatus", "/ghost/api/admin/site/"},
	} {
		refused := h.ddevDeclared(ghostFacts(), ghostSurface(health...))[0]
		if refused.source.unsupported != ReasonSourceUnavailable || !hasNotes(refused, noteRouting) || len(refused.Readiness) != 0 {
			t.Errorf("%s: %+v %+v", name, refused.source, refused.Readiness)
		}
	}
	if none := h.ddevDeclared(ghostFacts(), ghostSurface([]string{}...))[0]; none.source.unsupported != ReasonSourceUnavailable || !hasNotes(none, noteDDEVNoHealth) {
		t.Errorf("no health: %+v", none.source)
	}
	// The primary origin is the project's own.
	other := ghostSurface()
	other.url = "https://other.synthetic-project.ddev.site/"
	if refused := h.ddevDeclared(ghostFacts(), other)[0]; refused.source.unsupported != ReasonSourceUnavailable || !hasNotes(refused, noteRouting) {
		t.Errorf("other origin: %+v", refused.source)
	}

	// The command must exist; it is not a configurable input.
	missing := ghostFacts()
	missing.GhostPrepared = false
	if blocked := h.ddevDeclared(missing, ghostSurface())[0]; blocked.source.unsupported != ReasonSourceUnavailable || !hasNotes(blocked, noteGhostCommand) {
		t.Fatalf("missing command: %+v", blocked.source)
	}
	// Hooks skipped explicitly: configured hooks do not block the form, a
	// non-local configuration does.
	hooked := ghostFacts()
	hooked.HooksAbsent = false
	if accepted := h.ddevDeclared(hooked, ghostSurface())[0]; accepted.source.unsupported != "" {
		t.Errorf("hooks with the skip form: %+v", accepted.source)
	}
	exposed := ghostFacts()
	exposed.LocalOnly = false
	if refused := h.ddevDeclared(exposed, ghostSurface())[0]; refused.source.unsupported != ReasonAdmissionIncomplete {
		t.Errorf("not local: %+v", refused.source)
	}

	// The command's content is in the DDEV digest: a changed command is a
	// changed record, and so is the form flag on an otherwise equal surface.
	changed := ghostFacts()
	changed.Digest = inputsB
	if again := h.ddevDeclared(changed, ghostSurface())[0]; again.Snapshot == record.Snapshot || again.source.ddev.inputs != inputsB {
		t.Fatal("a changed command kept the record")
	}
	if same := h.ddevDeclared(ghostFacts(), ghostSurface())[0]; same.Snapshot != record.Snapshot {
		t.Fatal("an unchanged source changed the record")
	}

	// The other forms are unchanged by the Ghost facts.
	if vite := h.ddevDeclared(ghostFacts(), viteSurface(skipVite))[0]; vite.source.unsupported != "" || vite.DDEV.ghost || !vite.DDEV.Vite {
		t.Fatalf("vite beside ghost facts: %+v", vite.source)
	}
	if plain := h.ddevDeclared(ghostFacts(), plainSurface("web", plainUp))[0]; plain.source.unsupported != "" || plain.DDEV.ghost {
		t.Fatalf("plain beside ghost facts: %+v", plain.source)
	}
	if phase, _, _ := h.ddevDeclared(ghostFacts(), plainSurface("web", plainUp))[0].appPhase(); phase != "" {
		t.Fatalf("plain form runs %q", phase)
	}
}

func hasNotes(record Installed, note string) bool {
	for _, value := range record.source.notes {
		if value == note {
			return true
		}
	}
	return false
}
