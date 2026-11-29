//go:build unix

package verify

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/adapters"
	"github.com/jochenrieger/aid/internal/adapters/adapterstest"
	"github.com/jochenrieger/aid/internal/api"
	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/platform"
)

// ddevWorld runs the product source and the helper's own reading against the
// same authored registry, project files and fake engine.
type ddevWorld struct {
	*adapterstest.World
	product   collect.Source
	reference collect.Source
	identity  *model.Identity
}

func newDDEVWorld(t *testing.T) *ddevWorld {
	t.Helper()
	base := adapterstest.NewWorld(t)
	product := []adapters.EngineProduct{{Name: "fixture-engine", Socket: adapterstest.Socket, BundleID: adapterstest.BundleID}}
	identity := model.NewIdentity("fixture-host", [32]byte{9})
	return &ddevWorld{World: base, identity: identity,
		product:   adapters.DDEVSource(adapters.DDEVConfig{Identity: identity, Home: base.Home, Getenv: base.Getenv, UID: os.Getuid(), Peers: base.Peers, Products: product, DefaultSocket: base.DefaultSocket()}),
		reference: newDDEVReferenceWith(adapters.EngineConfig{Home: base.Home, UID: os.Getuid(), Peers: base.Peers, Products: product, DefaultSocket: base.DefaultSocket()}, base.Getenv)}
}

// published stores the product's result as the dashboard would publish it.
func (w *ddevWorld) published(t *testing.T) (model.Snapshot, collect.Result) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	result := w.product.Collect(ctx)
	at := time.Now().UTC()
	store := collect.NewStore(model.Host{ID: "fixture-host"}, "live", "instance", []collect.SourceSpec{w.product.Spec()}, at, nil)
	store.Apply("ddev", result, at, time.Millisecond)
	return store.Snapshot(), result
}
func (w *ddevWorld) read(t *testing.T) collect.Result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return w.reference.Collect(ctx)
}

type pod struct{ site, service, state, health string }

// matrix arranges one project per row of the state mapping.
func (w *ddevWorld) matrix(t *testing.T) int {
	t.Helper()
	roots := map[string]string{}
	for _, name := range []string{"running", "paused", "stopped", "starting", "mixed", "unhealthy", "restarting", "nodb", "nodb-override", "nodb-scalar", "replaced", "weblost", "dockerpaused", "duplicate", "nohealth", "bare", "twin-a", "moved", "badconfig", "list-then-scalar", "scalar-then-list", "list-then-list", "list-then-null"} {
		roots[name] = w.Project(name, "name: x\n")
	}
	adapterstest.Write(t, filepath.Join(roots["nodb"], ".ddev", "config.yaml"), "omit_containers: [db]\n")
	adapterstest.Write(t, filepath.Join(roots["nodb-override"], ".ddev", "config.local.yaml"), "Omit_Containers:\n  - ddev-ssh-agent\n  - db\n")
	adapterstest.Write(t, filepath.Join(roots["nodb-scalar"], ".ddev", "config.yaml"), "omit_containers: db\n")
	adapterstest.Write(t, filepath.Join(roots["replaced"], ".ddev", "config.zz.yml"), "override_config: true\nomit_containers: []\n")
	adapterstest.Write(t, filepath.Join(roots["badconfig"], ".ddev", "config.yaml"), "omit_containers: [\n")
	// DDEV appends a list to a list, lets a scalar on either side replace the
	// earlier value, and ignores a null.
	for name, files := range map[string][2]string{
		"list-then-scalar": {"omit_containers: [db]\n", "omit_containers: ddev-ssh-agent\n"},
		"scalar-then-list": {"omit_containers: db\n", "omit_containers: [ddev-ssh-agent]\n"},
		"list-then-list":   {"omit_containers: [ddev-ssh-agent]\n", "omit_containers: [db]\n"},
		"list-then-null":   {"omit_containers: [db]\n", "omit_containers:\n"},
	} {
		adapterstest.Write(t, filepath.Join(roots[name], ".ddev", "config.yaml"), files[0])
		adapterstest.Write(t, filepath.Join(roots[name], ".ddev", "config.local.yaml"), files[1])
	}
	roots["missing"] = filepath.Join(w.Home, "work", "missing")
	roots["unconfigured"] = filepath.Join(w.Home, "elsewhere", "unconfigured")
	if err := os.MkdirAll(roots["unconfigured"], 0o700); err != nil {
		t.Fatal(err)
	}
	roots["twin-b"] = roots["twin-a"]
	w.Registry(roots)
	pods := []pod{
		{"running", "web", "running", "healthy"}, {"running", "db", "running", "healthy"}, {"running", "solr", "exited", "none"},
		{"paused", "web", "exited", "unhealthy"}, {"paused", "db", "exited", "unhealthy"},
		{"starting", "web", "running", "starting"}, {"starting", "db", "running", "starting"},
		{"mixed", "web", "running", "starting"}, {"mixed", "db", "running", "healthy"},
		{"unhealthy", "web", "running", "unhealthy"}, {"unhealthy", "db", "running", "unhealthy"},
		{"restarting", "web", "restarting", "starting"}, {"restarting", "db", "restarting", "starting"},
		{"nodb", "web", "running", "healthy"}, {"nodb-override", "web", "exited", "none"}, {"nodb-scalar", "web", "running", "healthy"},
		{"replaced", "web", "running", "healthy"}, {"badconfig", "web", "running", "healthy"},
		{"list-then-scalar", "web", "running", "healthy"}, {"scalar-then-list", "web", "running", "healthy"}, {"list-then-list", "web", "running", "healthy"}, {"list-then-null", "web", "running", "healthy"},
		{"weblost", "db", "running", "healthy"},
		{"dockerpaused", "web", "paused", "healthy"}, {"dockerpaused", "db", "paused", "healthy"},
		{"duplicate", "web", "running", "healthy"}, {"duplicate", "web", "exited", "none"}, {"duplicate", "db", "running", "healthy"},
		{"nohealth", "web", "running", ""}, {"nohealth", "db", "running", ""},
		{"bare", "web", "running", "none"}, {"bare", "db", "running", "none"},
	}
	items := []adapterstest.Item{}
	for _, p := range pods {
		items = append(items, adapterstest.Item{Site: p.site, Service: p.service, State: p.state, Health: p.health, Root: roots[p.site]})
	}
	// A container that claims another directory, and projects without a
	// registry entry.
	loose := filepath.Join(w.Home, "work", "loose")
	items = append(items,
		adapterstest.Item{Site: "moved", Service: "web", State: "running", Health: "healthy", Root: roots["moved"] + "-elsewhere"},
		adapterstest.Item{Site: "loose", Service: "web", State: "running", Health: "healthy", Root: loose}, adapterstest.Item{Site: "loose", Service: "db", State: "running", Health: "healthy", Root: loose},
		adapterstest.Item{Site: "loose-mixed", Service: "web", State: "running", Health: "healthy", Root: loose + "-mixed"},
		adapterstest.Item{Site: "loose-paused", Service: "web", State: "exited", Health: "none", Root: loose + "-paused"},
	)
	w.Containers(items...)
	return len(roots) + 2
}

// The two readings are written separately and must agree on every row of the
// mapping, including the rows neither can decide.
func TestDDEVSecondReadingAgreesWithTheProduct(t *testing.T) {
	requireDDEVDirectoryReader(t)
	w := newDDEVWorld(t)
	want := w.matrix(t)
	snapshot, product := w.published(t)
	reference := w.read(t)
	if len(product.Projects) != want || len(reference.Projects) != want {
		t.Fatalf("product %d reference %d want %d", len(product.Projects), len(reference.Projects), want)
	}
	if product.Availability != model.Partial || reference.Availability != model.Partial || product.Complete || reference.Complete {
		t.Fatal(product.Availability, reference.Availability)
	}
	out := compare(snapshot, "ddev", reference)
	if out.check.MismatchCount != 0 || out.check.MatchedRecords != want || out.check.CachedRecords != want || out.check.ReferenceRecords != want {
		t.Fatalf("%+v", out.check)
	}
	// Both are partial, so the source is not verified.
	if out.check.Verified {
		t.Fatal("partial source verified")
	}
	seen := map[string]int{}
	for _, project := range reference.Projects {
		key := project.State
		if project.StateReason != nil {
			key += "/" + *project.StateReason
		}
		seen[key]++
	}
	for _, key := range []string{"running", "paused", "stopped", "unknown/starting", "unknown/unhealthy", "unknown/restarting", "unknown/project-directory-missing", "unknown/config-missing", "unknown/db-omission-undetermined", "unknown/container-state-unmapped", "unknown/container-duplicate", "unknown/health-unavailable", "unknown/identity-conflict"} {
		if seen[key] == 0 {
			t.Errorf("mapping row %s not exercised: %v", key, seen)
		}
	}
	// Expectations written here, independent of both readings: state, reason
	// and locality of rows where the two could share a mistake.
	expected := map[string][3]string{
		"running":          {"running", "", "verified-local"},
		"nodb":             {"running", "", "verified-local"},
		"nodb-scalar":      {"running", "", "verified-local"},
		"nodb-override":    {"paused", "", "verified-local"},
		"list-then-list":   {"running", "", "verified-local"},
		"list-then-scalar": {"unknown", "unhealthy", "verified-local"},
		"scalar-then-list": {"unknown", "unhealthy", "verified-local"},
		"list-then-null":   {"running", "", "verified-local"},
		"weblost":          {"unknown", "unhealthy", "verified-local"},
		"mixed":            {"unknown", "unhealthy", "verified-local"},
		"badconfig":        {"unknown", "db-omission-undetermined", "unverified"},
		"replaced":         {"unknown", "db-omission-undetermined", "unverified"},
		"moved":            {"unknown", "identity-conflict", "unverified"},
		"twin-a":           {"unknown", "identity-conflict", "unverified"},
		"twin-b":           {"unknown", "identity-conflict", "unverified"},
		"missing":          {"unknown", "project-directory-missing", "unverified"},
		"unconfigured":     {"unknown", "config-missing", "unverified"},
		"loose":            {"running", "", "verified-local"},
		"loose-mixed":      {"unknown", "db-omission-undetermined", "unverified"},
	}
	for label, rows := range map[string][]model.Project{"product": product.Projects, "reference": reference.Projects} {
		found := 0
		for _, project := range rows {
			want, listed := expected[project.Name]
			if !listed {
				continue
			}
			found++
			reason := ""
			if project.StateReason != nil {
				reason = *project.StateReason
			}
			if project.State != want[0] || reason != want[1] || project.Locality != want[2] {
				t.Errorf("%s %s: state %q reason %q locality %q", label, project.Name, project.State, reason, project.Locality)
			}
		}
		if found != len(expected) {
			t.Errorf("%s: %d of %d expected rows", label, found, len(expected))
		}
	}
	// The report carries no name, directory or label.
	encoded, _ := json.Marshal(out.check)
	for _, private := range []string{w.Home, "running", "loose", "never-published"} {
		if strings.Contains(string(encoded), private) && private != "running" {
			t.Fatal("report leaks", private)
		}
	}
}

func TestDDEVSecondReadingVerifiesACompleteSourceAndDetectsDrift(t *testing.T) {
	requireDDEVDirectoryReader(t)
	w := newDDEVWorld(t)
	up, down := w.Project("up", ""), w.Project("down", "")
	w.Registry(map[string]string{"up": up, "down": down})
	w.Containers(adapterstest.Item{Site: "up", Service: "web", State: "running", Health: "healthy", Root: up}, adapterstest.Item{Site: "up", Service: "db", State: "running", Health: "healthy", Root: up})
	snapshot, _ := w.published(t)
	out := compare(snapshot, "ddev", w.read(t))
	if !out.check.Verified || out.check.MatchedRecords != 2 || out.check.MismatchCount != 0 {
		t.Fatalf("%+v", out.check)
	}
	// The engine changes after the product's observation: a field mismatch,
	// a record only the reference has, and one only the product has.
	other := w.Project("other", "")
	w.Registry(map[string]string{"up": up, "other": other})
	w.Containers(adapterstest.Item{Site: "up", Service: "web", State: "exited", Health: "none", Root: up}, adapterstest.Item{Site: "up", Service: "db", State: "exited", Health: "none", Root: up})
	out = compare(snapshot, "ddev", w.read(t))
	categories := map[string]int{}
	for _, mismatch := range out.check.Mismatches {
		categories[mismatch.Category]++
		if mismatch.Entity != "project" {
			t.Fatal(mismatch)
		}
	}
	if out.check.Verified || categories["field-mismatch"] != 1 || categories["reference-only"] != 1 || categories["cached-only"] != 1 {
		t.Fatalf("%v %+v", categories, out.check)
	}
	// Engine and registry failures of the reference never verify.
	w.Engine.Lock()
	w.Engine.Status = 500
	w.Engine.Unlock()
	if failed := w.read(t); failed.Availability != model.Partial || failed.Complete || *failed.Projects[0].StateReason != "engine-unavailable" {
		t.Fatal(failed.Availability)
	}
	os.Remove(filepath.Join(w.Home, ".ddev", "project_list.yaml"))
	if failed := w.read(t); failed.Availability != model.Unavailable {
		t.Fatal(failed.Availability)
	}
	w.Env["DOCKER_HOST"] = "tcp://198.51.100.7:2375"
	if failed := w.read(t); failed.Availability != model.OutOfScope {
		t.Fatal(failed.Availability)
	}
}

func listFile(t *testing.T, directory string, age time.Duration, lines ...string) string {
	t.Helper()
	file := filepath.Join(directory, "ddev-list.json")
	if err := os.WriteFile(file, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	when := time.Now().Add(-age)
	if err := os.Chtimes(file, when, when); err != nil {
		t.Fatal(err)
	}
	return file
}
func listLine(rows ...[3]string) string {
	raw := []map[string]any{}
	for _, row := range rows {
		raw = append(raw, map[string]any{"name": row[0], "approot": row[1], "status": row[2], "status_desc": row[2], "type": "php", "primary_url": "https://" + row[0] + ".ddev.site"})
	}
	line, _ := json.Marshal(map[string]any{"level": "info", "msg": "table text", "raw": raw, "time": "2026-10-02T12:00:00+02:00"})
	return string(line)
}
func productSnapshot(projects ...model.Project) model.Snapshot {
	now := time.Now().UTC()
	for i := range projects {
		projects[i].SourceID = "ddev"
	}
	return model.Snapshot{Projects: projects, Sources: []model.SourceState{{ID: "ddev", Availability: model.OK, Freshness: model.Fresh, Complete: true, ObservationTime: &now, IntervalMillis: 30000}}}
}
func derivedProject(name, root, state, reason, word string) model.Project {
	project := model.Project{Name: name, Root: root, State: state, ReportedState: word}
	if reason != "" {
		project.StateReason = &reason
	}
	return project
}

func TestAttendedComparisonWithTheUsersListOutput(t *testing.T) {
	directory := t.TempDir()
	product := productSnapshot(
		derivedProject("up", "/fixture/up", "running", "", "running"),
		derivedProject("held", "/fixture/held", "paused", "", "paused"),
		derivedProject("down", "/fixture/down", "stopped", "", "stopped"),
		derivedProject("warming", "/fixture/warming", "unknown", "starting", "starting"),
		derivedProject("bare", "/fixture/bare", "unknown", "config-missing", ".ddev/config.yaml missing"),
		derivedProject("gone", "/fixture/gone", "unknown", "project-directory-missing", "project directory missing"),
		derivedProject("odd", "/fixture/odd", "unknown", "container-state-unmapped", ""),
		derivedProject("twin-a", "/fixture/twin", "unknown", "identity-conflict", ""),
		derivedProject("twin-b", "/fixture/twin", "unknown", "identity-conflict", ""),
	)
	agreeing := listLine([3]string{"up", "/fixture/up", "running"}, [3]string{"held", "/fixture/held", "paused"}, [3]string{"down", "/fixture/down", "stopped"}, [3]string{"warming", "/fixture/warming", "starting"}, [3]string{"bare", "/fixture/bare", ".ddev/config.yaml missing"}, [3]string{"odd", "/fixture/odd", "unhealthy"}, [3]string{"twin", "/fixture/twin", "stopped"})
	check := attendedComparison(listFile(t, directory, 10*time.Second, `{"level":"info","msg":"header","time":"x"}`, agreeing), product)
	if !check.Passed || check.Matched != 5 || check.ReferenceProjects != 7 || check.ProductProjects != 9 || len(check.Mismatches) != 0 || !check.ReferenceComplete {
		t.Fatalf("%+v", check)
	}
	// The stated differences are counted under their names, not as mismatches.
	if check.StatedDifferences["container-state-unmapped"] != 1 || check.StatedDifferences["identity-conflict"] != 2 || check.StatedDifferences["pruned-directory-missing"] != 1 || len(check.StatedDifferences) != 3 {
		t.Fatal(check.StatedDifferences)
	}
	for name, test := range map[string]struct {
		lines    []string
		category string
	}{
		"status":         {[]string{listLine([3]string{"up", "/fixture/up", "paused"})}, "status-mismatch"},
		"name":           {[]string{listLine([3]string{"renamed", "/fixture/up", "running"})}, "name-mismatch"},
		"reference only": {[]string{listLine([3]string{"up", "/fixture/up", "running"}, [3]string{"new", "/fixture/new", "stopped"})}, "reference-only"},
		"product only":   {[]string{listLine([3]string{"up", "/fixture/up", "running"})}, "product-only"},
	} {
		t.Run(name, func(t *testing.T) {
			check := attendedComparison(listFile(t, t.TempDir(), time.Second, test.lines...), product)
			if check.Passed || check.Mismatches[test.category] == 0 || check.FailureCode != "" {
				t.Fatalf("%+v", check)
			}
		})
	}
	// A project the product has and the file lacks counts as skipped only
	// when a warning or error line of ddev list names it. An unrelated
	// warning waives nothing.
	unrelated := attendedComparison(listFile(t, directory, time.Second, `{"level":"warning","msg":"Something went wrong","time":"x"}`, listLine([3]string{"up", "/fixture/up", "running"})), product)
	if unrelated.Passed || unrelated.ReferenceComplete || unrelated.Mismatches["product-only"] != 4 || unrelated.StatedDifferences["skipped-by-ddev"] != 0 {
		t.Fatalf("%+v", unrelated)
	}
	empty := attendedComparison(listFile(t, directory, time.Second, `{"level":"warning","msg":"unrelated","time":"x"}`, listLine()), product)
	if empty.Passed || empty.Matched != 0 || empty.Mismatches["product-only"] != 5 {
		t.Fatalf("%+v", empty)
	}
	named := attendedComparison(listFile(t, directory, time.Second,
		`{"level":"warning","msg":"Something went wrong with /fixture/held: config.yaml exists but cannot be read","time":"x"}`,
		`{"level":"error","msg":"Failed to describe project down: hook failed","time":"x"}`,
		`{"level":"warning","msg":"Something went wrong with /fixture/warming: x","time":"x"}`,
		`{"level":"warning","msg":"Something went wrong with /fixture/bare: x","time":"x"}`,
		`{"level":"info","msg":"t","raw":[{"name":"up","approot":"/fixture/up","status":"running"},null],"time":"x"}`), product)
	if !named.Passed || named.ReferenceComplete || named.StatedDifferences["skipped-by-ddev"] != 4 || named.Matched != 1 {
		t.Fatalf("%+v", named)
	}
	// A message about another project whose directory or name only starts
	// the same way, or sits above it, excuses nothing.
	near := attendedComparison(listFile(t, directory, time.Second,
		`{"level":"warning","msg":"Something went wrong with /fixture/held-old: x","time":"x"}`,
		`{"level":"warning","msg":"Something went wrong with /fixture: x","time":"x"}`,
		`{"level":"error","msg":"Failed to describe project down-2: hook failed","time":"x"}`,
		`{"level":"warning","msg":"The project '/fixture/warming/sub' no longer exists in the filesystem, removing it from registry","time":"x"}`,
		`{"level":"warning","msg":"note about /fixture/bare without the known wording","time":"x"}`,
		listLine([3]string{"up", "/fixture/up", "running"})), product)
	if near.Passed || near.Mismatches["product-only"] != 4 || near.StatedDifferences["skipped-by-ddev"] != 0 {
		t.Fatalf("%+v", near)
	}
	// The four messages of DDEV that leave a project out, with a colour prefix.
	forms := attendedComparison(listFile(t, directory, time.Second,
		`{"level":"warning","msg":"\u001b[33mSomething went wrong with /fixture/held: x\u001b[0m","time":"x"}`,
		`{"level":"warning","msg":"The project '/fixture/down' no longer exists in the filesystem, removing it from registry","time":"x"}`,
		`{"level":"warning","msg":"Project 'other' was found in configured directory /fixture/warming and it is already used by project 'warming'. If you have changed the name","time":"x"}`,
		`{"level":"error","msg":"Failed to describe project bare: x","time":"x"}`,
		listLine([3]string{"up", "/fixture/up", "running"})), product)
	if !forms.Passed || forms.StatedDifferences["skipped-by-ddev"] != 4 {
		t.Fatalf("%+v", forms)
	}
	for name, test := range map[string]struct {
		file func() string
		code string
	}{
		"old":       {func() string { return listFile(t, t.TempDir(), 3*time.Minute, agreeing) }, "reference-file-stale"},
		"future":    {func() string { return listFile(t, t.TempDir(), -3*time.Minute, agreeing) }, "reference-file-stale"},
		"missing":   {func() string { return filepath.Join(directory, "absent.json") }, "reference-file-missing"},
		"directory": {func() string { return directory }, "reference-file-invalid"},
		"text":      {func() string { return listFile(t, t.TempDir(), time.Second, "NAME STATUS LOCATION") }, "reference-file-invalid"},
		"no list":   {func() string { return listFile(t, t.TempDir(), time.Second, `{"level":"info","msg":"x"}`) }, "reference-file-invalid"},
		"two lists": {func() string { return listFile(t, t.TempDir(), time.Second, agreeing, agreeing) }, "reference-file-invalid"},
		"oversized": {func() string { return listFile(t, t.TempDir(), time.Second, strings.Repeat("x", maxAttendedFile+1)) }, "reference-file-limit"},
	} {
		t.Run(name, func(t *testing.T) {
			check := attendedComparison(test.file(), product)
			if check.Passed || check.FailureCode != test.code || !check.Provided {
				t.Fatalf("%+v", check)
			}
		})
	}
	unobserved := model.Snapshot{Sources: []model.SourceState{{ID: "ddev", Availability: model.Unavailable}}}
	if check := attendedComparison(listFile(t, directory, time.Second, agreeing), unobserved); check.Passed || check.FailureCode != "product-observation-missing" {
		t.Fatalf("%+v", check)
	}
	// Only an ok, fresh and complete observation is compared.
	for _, spoil := range []func(*model.SourceState){func(s *model.SourceState) { s.Availability = model.Partial }, func(s *model.SourceState) { s.Complete = false }, func(s *model.SourceState) { s.Freshness = model.Stale }} {
		weak := productSnapshot(derivedProject("up", "/fixture/up", "running", "", "running"))
		spoil(&weak.Sources[0])
		if check := attendedComparison(listFile(t, directory, time.Second, listLine([3]string{"up", "/fixture/up", "running"})), weak); check.Passed || check.FailureCode != "product-observation-unverified" {
			t.Fatalf("%+v", check)
		}
	}
	// Nothing from the file or the product reaches the report.
	encoded, _ := json.Marshal(check)
	if strings.Contains(string(encoded), "/fixture") || strings.Contains(string(encoded), "twin") {
		t.Fatal("report leaks", string(encoded))
	}
}

// scheduledDependencies is the synthetic lifecycle with a collecting DDEV
// source whose three projects the reference reads identically.
func scheduledDependencies(t *testing.T) (dependencies, *fakeClient, *fakeRefs, *[32]byte) {
	t.Helper()
	d, a, client, refs, _ := syntheticDependencies(t)
	a.stats.Scheduler.Sources = map[string]collect.SourceMetrics{"ddev": {Runs: 3}}
	projects := []model.Project{derivedProject("up", "/fixture/up", "running", "", "running"), derivedProject("held", "/fixture/held", "paused", "", "paused"), derivedProject("down", "/fixture/down", "stopped", "", "stopped")}
	for i := range projects {
		projects[i].SourceID, projects[i].Locality, projects[i].Coverage, projects[i].URLs = "ddev", "verified-local", "derived-registry-engine", []string{}
	}
	original := client.read
	client.read = func() (model.Snapshot, error) {
		s, e := original()
		now := time.Now().UTC()
		s.Sources[2] = model.SourceState{ID: "ddev", Availability: model.OK, Freshness: model.Fresh, Complete: true, ObservationTime: &now, LastAttempt: &now, ObservationGeneration: s.Generation, IntervalMillis: 30000}
		s.Projects = append([]model.Project(nil), projects...)
		return s, e
	}
	refs.result.Projects = append([]model.Project(nil), projects...)
	digest := [32]byte{1}
	d.registry = func() ([32]byte, bool) { return digest, true }
	return d, client, refs, &digest
}

func TestScheduledDDEVVerdicts(t *testing.T) {
	agreeing := listLine([3]string{"up", "/fixture/up", "running"}, [3]string{"held", "/fixture/held", "paused"}, [3]string{"down", "/fixture/down", "stopped"})
	for name, test := range map[string]struct {
		arrange func(*testing.T, *Config, *dependencies, *fakeClient, *fakeRefs, *[32]byte)
		verdict string
	}{
		"unattended": {func(*testing.T, *Config, *dependencies, *fakeClient, *fakeRefs, *[32]byte) {}, "native-tailscale-verified-ddev-consistent-unattended"},
		"verified": {func(t *testing.T, c *Config, _ *dependencies, _ *fakeClient, _ *fakeRefs, _ *[32]byte) {
			c.DDEVReference = listFile(t, t.TempDir(), time.Second, agreeing)
		}, "native-tailscale-ddev-verified"},
		"attended mismatch": {func(t *testing.T, c *Config, _ *dependencies, _ *fakeClient, _ *fakeRefs, _ *[32]byte) {
			c.DDEVReference = listFile(t, t.TempDir(), time.Second, listLine([3]string{"up", "/fixture/up", "stopped"}, [3]string{"held", "/fixture/held", "paused"}, [3]string{"down", "/fixture/down", "stopped"}))
		}, "native-tailscale-verified-ddev-attended-mismatch"},
		"attended stale": {func(t *testing.T, c *Config, _ *dependencies, _ *fakeClient, _ *fakeRefs, _ *[32]byte) {
			c.DDEVReference = listFile(t, t.TempDir(), time.Hour, agreeing)
		}, "native-tailscale-verified-ddev-attended-mismatch"},
		"second reading differs": {func(_ *testing.T, _ *Config, d *dependencies, _ *fakeClient, refs *fakeRefs, _ *[32]byte) {
			d.next = 20 * time.Millisecond
			refs.result.Projects[0].State = "paused"
		}, "native-tailscale-verified-ddev-unverified"},
		"product partial": {func(_ *testing.T, _ *Config, d *dependencies, client *fakeClient, _ *fakeRefs, _ *[32]byte) {
			original := client.read
			client.read = func() (model.Snapshot, error) {
				s, e := original()
				s.Sources[2].Availability, s.Sources[2].Complete = model.Partial, false
				return s, e
			}
		}, "native-tailscale-verified-ddev-unverified"},
		"registry written": {func(_ *testing.T, _ *Config, d *dependencies, _ *fakeClient, _ *fakeRefs, digest *[32]byte) {
			calls := 0
			d.registry = func() ([32]byte, bool) { calls++; return [32]byte{byte(calls)}, true }
		}, "native-tailscale-verified-ddev-inconclusive-registry-changed"},
		"registry unreadable": {func(_ *testing.T, _ *Config, d *dependencies, _ *fakeClient, _ *fakeRefs, _ *[32]byte) {
			d.registry = func() ([32]byte, bool) { return [32]byte{}, false }
		}, "native-tailscale-verified-ddev-inconclusive-registry-changed"},
	} {
		t.Run(name, func(t *testing.T) {
			c := privateConfig(t)
			d, client, refs, digest := scheduledDependencies(t)
			test.arrange(t, &c, &d, client, refs, digest)
			report, err := run(context.Background(), c, nil, d)
			if err != nil || report.Verdict != test.verdict {
				t.Fatalf("%v %s %+v %+v", err, report.Verdict, report.DDEV, report.Sources)
			}
			if !report.DDEV.Scheduled || len(report.Sources) != 3 || report.Sources[2].SourceID != "ddev" {
				t.Fatal(report.Sources)
			}
			if report.DDEV.States["running"] != 1 || report.DDEV.States["paused"] != 1 || report.DDEV.States["stopped"] != 1 || report.DDEV.States["unknown"] != 0 {
				t.Fatal(report.DDEV.States)
			}
			read := false
			for _, id := range refs.reads {
				read = read || id == "ddev"
			}
			if !read {
				t.Fatal("no second reading")
			}
		})
	}
}

func TestAbsoluteReferencePathRequired(t *testing.T) {
	c := privateConfig(t)
	c.DDEVReference = "relative/ddev-list.json"
	d, _, _, _ := scheduledDependencies(t)
	if _, err := run(context.Background(), c, nil, d); SafeError(err) != "absolute-ddev-reference-path-required" {
		t.Fatal(err)
	}
}

func TestTrialAssessesDDEVWhenItIsScheduled(t *testing.T) {
	wall := 600 * time.Second
	before := collect.SchedulerMetrics{Sources: map[string]collect.SourceMetrics{}}
	after := collect.SchedulerMetrics{PeakActive: 2, Sources: map[string]collect.SourceMetrics{"native": {Runs: 118, PeakActive: 1}, "tailscale": {Runs: 20, PeakActive: 1}, "ddev": {Runs: 20, PeakActive: 1, Duration: 400 * time.Millisecond}}}
	phase := Phase{}
	phase.sourceCosts(before, after, wall)
	if len(phase.Sources) != 3 || phase.Sources[2].SourceID != "ddev" || phase.Sources[2].MinimumRuns != 18 || phase.Sources[2].MaximumRuns != 22 || !phase.SourceRunsSuccessful || !phase.CadenceBounded {
		t.Fatalf("%+v", phase)
	}
	// A partial or failing DDEV source makes the trial unrepresentative.
	failing := after.Sources["ddev"]
	failing.Failures = 20
	after.Sources["ddev"] = failing
	phase = Phase{}
	phase.sourceCosts(before, after, wall)
	if phase.SourceRunsSuccessful {
		t.Fatal("failing source accepted")
	}
	// Without a scheduled DDEV source only two sources are assessed.
	delete(after.Sources, "ddev")
	phase = Phase{}
	phase.sourceCosts(before, after, wall)
	if len(phase.Sources) != 2 || !phase.SourceRunsSuccessful {
		t.Fatalf("%+v", phase)
	}
}

func TestTrialAssessesContainersWithoutRaisingConcurrencyLimit(t *testing.T) {
	before := collect.SchedulerMetrics{Sources: map[string]collect.SourceMetrics{}}
	after := collect.SchedulerMetrics{PeakActive: 3, Sources: map[string]collect.SourceMetrics{
		"native": {Runs: 118, PeakActive: 1}, "tailscale": {Runs: 20, PeakActive: 1},
		"ddev": {Runs: 20, PeakActive: 1}, "containers": {Runs: 20, PeakActive: 1},
	}}
	phase := Phase{}
	phase.sourceCosts(before, after, 600*time.Second)
	if len(phase.Sources) != 4 || phase.Sources[3].SourceID != "containers" || !phase.SourceRunsSuccessful || !phase.CadenceBounded || !phase.SchedulerBounded {
		t.Fatalf("four-source accounting: %+v", phase)
	}
	failed := after.Sources["containers"]
	failed.Failures = 1
	after.Sources["containers"] = failed
	phase.sourceCosts(before, after, 600*time.Second)
	if phase.SourceRunsSuccessful {
		t.Fatal("failed container source was excluded from the trial")
	}
	after.PeakActive = 4
	phase.sourceCosts(before, after, 600*time.Second)
	if phase.SchedulerBounded {
		t.Fatal("four concurrent operations exceeded the unchanged scheduler limit")
	}
}

func TestTrialAssessesDefinitionsWithoutForgivingPartialCoverage(t *testing.T) {
	before := collect.SchedulerMetrics{Sources: map[string]collect.SourceMetrics{}}
	after := collect.SchedulerMetrics{PeakActive: 3, Sources: map[string]collect.SourceMetrics{"native": {Runs: 118, PeakActive: 1}, "tailscale": {Runs: 20, PeakActive: 1}, "ddev": {Runs: 20, PeakActive: 1}, "containers": {Runs: 20, PeakActive: 1}, "launchd-definitions": {Runs: 20, PeakActive: 1}}}
	phase := Phase{}
	phase.sourceCosts(before, after, 600*time.Second)
	if len(phase.Sources) != 5 || phase.Sources[4].SourceID != "launchd-definitions" || !phase.SourceRunsSuccessful || !phase.SchedulerBounded || !phase.CadenceBounded {
		t.Fatal("scheduled definitions cost omitted")
	}
	partial := after.Sources["launchd-definitions"]
	partial.Failures = 1
	after.Sources["launchd-definitions"] = partial
	phase.sourceCosts(before, after, 600*time.Second)
	if phase.SourceRunsSuccessful {
		t.Fatal("partial definitions made trial representative")
	}
	after.PeakActive = 4
	phase.sourceCosts(before, after, 600*time.Second)
	if phase.SchedulerBounded {
		t.Fatal("fifth source raised concurrency cap")
	}
}

func TestTrialAssessesRuntimeAndDisableSourcesIndependently(t *testing.T) {
	after := collect.SchedulerMetrics{PeakActive: 3, Sources: map[string]collect.SourceMetrics{}}
	for _, id := range []string{"native", "tailscale", "ddev", "containers", "launchd-definitions", "launchd-runtime", "launchd-disabled"} {
		runs := uint64(20)
		if id == "native" {
			runs = 118
		}
		after.Sources[id] = collect.SourceMetrics{Runs: runs, PeakActive: 1}
	}
	phase := Phase{}
	phase.sourceCosts(collect.SchedulerMetrics{}, after, 600*time.Second)
	if len(phase.Sources) != 7 || phase.Sources[5].SourceID != "launchd-runtime" || phase.Sources[6].SourceID != "launchd-disabled" || !phase.SourceRunsSuccessful || !phase.CadenceBounded {
		t.Fatal("seven-source trial omitted scheduled runtime costs")
	}
	for _, id := range []string{"launchd-runtime", "launchd-disabled"} {
		cost := after.Sources[id]
		cost.Failures = 1
		after.Sources[id] = cost
		phase.sourceCosts(collect.SchedulerMetrics{}, after, 600*time.Second)
		if phase.SourceRunsSuccessful {
			t.Fatal("failed scheduled observation made trial representative", id)
		}
		cost.Failures = 0
		after.Sources[id] = cost
	}
}

var _ = api.Metrics{}

func TestDDEVReviewedVersionsAndGlobalOverrideRefusalAgree(t *testing.T) {
	requireDDEVDirectoryReader(t)
	for _, tc := range []struct {
		version      string
		wantComplete bool
	}{
		{"v1.22.9", false},
		{"v1.23.0-rc.1", false},
		{"v1.23.1-rc.01", false},
		{"v1.23.0+build..1", false},
		{"v1.23", false},
		{"v1.23.0", true},
		{"v1.23.1-rc.1+build.7", true},
		{"v1.25.4", true},
		{"v1.25.5", true},
		{"v1.25.6", true},
	} {
		t.Run(tc.version, func(t *testing.T) {
			w := newDDEVWorld(t)
			root := w.Project("site", "name: site\n")
			w.Registry(map[string]string{"site": root})
			adapterstest.Write(t, filepath.Join(w.Home, ".ddev", "global_config.yaml"), "last_started_version: "+tc.version+"\n")
			_, product := w.published(t)
			reference := w.read(t)
			if product.Complete != tc.wantComplete || reference.Complete != tc.wantComplete {
				t.Fatalf("version %s: product %+v reference %+v", tc.version, product, reference)
			}
			for _, name := range []string{"global_config.local.yaml", "global_config.local.yml", "global_config.local.yanythingml"} {
				file := filepath.Join(w.Home, ".ddev", name)
				// A dangling link still matches upstream's glob and emits a
				// non-fatal warning while read-only observation continues.
				if err := os.Symlink("missing", file); err != nil {
					t.Fatal(err)
				}
				snapshot, product := w.published(t)
				reference := w.read(t)
				hasWarn := false
				for _, d := range product.Diagnostics {
					if d.Code == "global-overrides-present" {
						hasWarn = true
						break
					}
				}
				if !hasWarn {
					t.Fatalf("override %s did not emit global-overrides-present warning: %+v", name, product.Diagnostics)
				}
				if product.Complete != tc.wantComplete || reference.Complete != tc.wantComplete {
					t.Fatalf("override %s completeness drift: product=%+v reference=%+v", name, product, reference)
				}
				if out := compare(snapshot, "ddev", reference); out.check.MismatchCount != 0 {
					t.Fatalf("override disagreement: %+v", out.check)
				}
				if err := os.Remove(file); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func requireDDEVDirectoryReader(t *testing.T) {
	t.Helper()
	if reader, _ := platform.SystemDirectoryReader(); reader == nil {
		t.Skip("DDEV comparison requires native global directory evidence")
	}
}
