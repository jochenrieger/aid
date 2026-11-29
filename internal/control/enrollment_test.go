//go:build unix

package control

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
	"time"
)

func TestEnrollmentValidationIsNarrow(t *testing.T) {
	h := newHarness(t)
	command := func(mutate func(*Enrollment)) Enrollment { e := h.commandEnrollment(); mutate(&e); return e }
	ddev := func(mutate func(*Enrollment)) Enrollment { e := h.ddevEnrollment(); mutate(&e); return e }
	refused := map[string]Enrollment{
		"manager through the command recipe": command(func(e *Enrollment) { e.Command.Executable = "/synthetic/bin/ddev" }),
		"engine client as command":           command(func(e *Enrollment) { e.Command.Executable = "/synthetic/bin/docker" }),
		"relative executable":                command(func(e *Enrollment) { e.Command.Executable = "server" }),
		"engine override":                    command(func(e *Enrollment) { e.Command.Env["DOCKER_HOST"] = "tcp://remote:2375" }),
		"loader override":                    command(func(e *Enrollment) { e.Command.Env["DYLD_INSERT_LIBRARIES"] = "/x" }),
		"no search path":                     command(func(e *Enrollment) { delete(e.Command.Env, "PATH") }),
		"relative search path":               command(func(e *Enrollment) { e.Command.Env["PATH"] = "bin:/usr/bin" }),
		"cwd outside the root":               command(func(e *Enrollment) { e.Cwd = "/synthetic/elsewhere" }),
		"input leaves the root":              command(func(e *Enrollment) { e.Inputs = []string{"../other/package.json"} }),
		"no inputs":                          command(func(e *Enrollment) { e.Inputs = nil }),
		"endpoint with credentials":          command(func(e *Enrollment) { e.Readiness[0].URL = "http://user:pw@127.0.0.1:39110/" }),
		"endpoint of another scheme":         command(func(e *Enrollment) { e.Readiness[0].URL = "file:///etc/hosts" }),
		"endpoint of another phase":          command(func(e *Enrollment) { e.Readiness[0].Phase = PhaseVite }),
		"both recipes":                       command(func(e *Enrollment) { e.DDEV = h.ddevEnrollment().DDEV }),
		"ddev below control floor":           ddev(func(e *Enrollment) { e.DDEV.Version = "v1.23.2" }),
		"ddev prerelease of control floor":   ddev(func(e *Enrollment) { e.DDEV.Version = "v1.23.3-rc.1" }),
		"ddev malformed version":             ddev(func(e *Enrollment) { e.DDEV.Version = ">=v1.25.5" }),
		"ddev outside its root":              ddev(func(e *Enrollment) { e.Cwd = filepath.Join(e.Root, "app") }),
		"ddev without the vite command":      ddev(func(e *Enrollment) { e.Inputs = e.Inputs[:1] }),
		"vite without its endpoint":          ddev(func(e *Enrollment) { e.Readiness = e.Readiness[:1] }),
		"generated manager file as input":    ddev(func(e *Enrollment) { e.Inputs = append(e.Inputs, ".ddev/.ddev-docker-compose-full.yaml") }),
		"generated router file as input":     ddev(func(e *Enrollment) { e.Inputs = append(e.Inputs, ".ddev/traefik/config/project.yaml") }),
		"option in the project name":         ddev(func(e *Enrollment) { e.DDEV.Name = "--all" }),
	}
	for name, enrollment := range refused {
		data, _ := json.Marshal(enrollment)
		if _, err := ParseEnrollment(data); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for name, enrollment := range map[string]Enrollment{"command": h.commandEnrollment(), "ddev": h.ddevEnrollment()} {
		data, _ := json.Marshal(enrollment)
		if _, err := ParseEnrollment(data); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := ParseEnrollment([]byte(`{"schema":"aid.control.enrollment/v1","argv":["sh","-c","x"]}`)); err == nil {
		t.Error("unknown members must be refused")
	}
}

// The prepared Ghost phase belongs to the one source form. A private
// enrollment can neither name its phase nor switch it on, with or without
// the command as an input, and an enrolled record never runs it.
func TestEnrollmentNeverReachesThePreparedGhostPhase(t *testing.T) {
	h := newHarness(t)
	ghost := h.ddevEnrollment()
	ghost.DDEV.Vite = false
	ghost.Inputs = []string{".ddev/config.yaml", ".ddev/commands/web/" + ghostCommand}
	ghost.Readiness[1] = Endpoint{ID: "ghost", URL: webURL + "ghost/api/admin/site/", Phase: PhaseGhost}
	data, _ := json.Marshal(ghost)
	if _, err := ParseEnrollment(data); err == nil {
		t.Error("an enrolled ghost phase was accepted")
	}
	plain := h.ddevEnrollment()
	plain.DDEV.Vite = false
	plain.Inputs, plain.Readiness = []string{".ddev/config.yaml", ".ddev/commands/web/" + ghostCommand}, plain.Readiness[:1]
	data, _ = json.Marshal(plain)
	if _, err := ParseEnrollment(data); err != nil {
		t.Fatalf("plain: %v", err)
	}
	for _, member := range []string{`"ghost":true`, `"Ghost":true`, `"ghost_start_prepared":true`} {
		flagged := strings.Replace(string(data), `"vite":false`, `"vite":false,`+member, 1)
		if flagged == string(data) {
			t.Fatal("fixture has no vite member")
		}
		if _, err := ParseEnrollment([]byte(flagged)); err == nil {
			t.Errorf("%s: accepted", member)
		}
	}
	record := Installed{Enrollment: plain}
	if phase, verb, _ := record.appPhase(); phase != "" || verb != "" || len(basePhases(record)) != 1 {
		t.Fatalf("an enrolled record runs %q %q", phase, verb)
	}
	// Even a recipe carrying the internal flag runs nothing without a
	// declaration behind it.
	recipe := *plain.DDEV
	recipe.ghost = true
	record.DDEV = &recipe
	if phase, _, _ := record.appPhase(); phase != "" {
		t.Fatalf("a recipe without a declaration runs %q", phase)
	}
}

func TestEnrollProvesTheManagerIdentityAndFileSafety(t *testing.T) {
	h := newHarness(t)
	file := filepath.Join(filepath.Dir(h.root), "enrollment.json")
	install := func(e Enrollment, mode os.FileMode) error {
		data, _ := json.Marshal(e)
		os.Remove(file)
		if err := os.WriteFile(file, data, mode); err != nil || os.Chmod(file, mode) != nil {
			t.Fatal(err)
		}
		_, err := Enroll(h.stateDir, file, time.Now())
		return err
	}
	if err := install(h.ddevEnrollment(), 0600); err != nil {
		t.Fatalf("enroll: %v", err)
	}
	// The binary's own build record decides the version.
	managerBuild = func(io.ReaderAt) (string, string, error) { return ddevCommand, "v1.25.3", nil }
	if err := install(h.ddevEnrollment(), 0600); err == nil || !strings.Contains(err.Error(), "version-unproven") {
		t.Fatalf("other installed version: %v", err)
	}
	managerBuild = func(io.ReaderAt) (string, string, error) { return "example.org/other/cmd/ddev", ddevVersion, nil }
	if err := install(h.ddevEnrollment(), 0600); err == nil {
		t.Fatal("another program named ddev was accepted")
	}
	managerBuild = func(io.ReaderAt) (string, string, error) { return "", "", errors.New("not a Go binary") }
	if err := install(h.ddevEnrollment(), 0600); err == nil {
		t.Fatal("an unreadable build record must fail closed")
	}
	managerBuild = func(io.ReaderAt) (string, string, error) { return ddevCommand, ddevVersion, nil }
	// The project's configuration must declare the enrolled name.
	h.write(".ddev/config.yaml", "name: another-project\n", 0600)
	if err := install(h.ddevEnrollment(), 0600); err == nil || !strings.Contains(err.Error(), "does not declare") {
		t.Fatalf("undeclared name: %v", err)
	}
	h.write(".ddev/config.yaml", "name: synthetic-project\n", 0600)
	h.write(".ddev/config.local.yaml", "name: synthetic-project\n", 0600)
	if err := install(h.ddevEnrollment(), 0600); err != nil {
		t.Fatalf("matching effective override name: %v", err)
	}
	h.write(".ddev/config.local.yaml", "name: another-project\n", 0600)
	if err := install(h.ddevEnrollment(), 0600); err == nil || !strings.Contains(err.Error(), "does not declare") {
		t.Fatalf("different effective override name: %v", err)
	}
	os.Remove(filepath.Join(h.root, ".ddev", "config.local.yaml"))
	// A missing prerequisite is never installed; the enrollment is refused.
	os.Remove(h.bin("helper"))
	if err := install(h.ddevEnrollment(), 0600); err == nil || !strings.Contains(err.Error(), "prerequisite") {
		t.Fatalf("missing prerequisite: %v", err)
	}
	// The enrollment file itself must be private to the operator.
	if err := install(h.commandEnrollment(), 0666); err == nil {
		t.Fatal("a file writable by others was accepted")
	}
	os.Remove(file)
	target := filepath.Join(filepath.Dir(h.root), "real.json")
	data, _ := json.Marshal(h.commandEnrollment())
	os.WriteFile(target, data, 0600)
	os.Symlink(target, file)
	if _, err := Enroll(h.stateDir, file, time.Now()); err == nil {
		t.Fatal("a symbolic link was accepted")
	}
	// A symlinked root is not canonical.
	link := filepath.Join(filepath.Dir(h.root), "link")
	os.Symlink(h.root, link)
	moved := h.commandEnrollment()
	moved.Root, moved.Cwd = link, filepath.Join(link, "app")
	if err := install(moved, 0600); err == nil {
		t.Fatal("a non-canonical root was accepted")
	}
	// The stored record is private and its ID is stable.
	if err := install(h.commandEnrollment(), 0600); err != nil {
		t.Fatal(err)
	}
	id := EnrollmentID("synthetic/record", "gallery")
	info, err := os.Lstat(filepath.Join(ControlDirectory(h.stateDir), enrollmentsName, id+".json"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("stored record: %v %v", info, err)
	}
	if err = Unenroll(h.stateDir, id); err != nil {
		t.Fatal(err)
	}
}

func TestFixtureFollowsTheContract(t *testing.T) {
	fixture := NewFixture([]Entry{{ID: "en-b", RecordKey: "b", Manager: ManagerCommand}, {ID: "en-a", RecordKey: "a", Manager: ManagerDDEV, State: StateExternal, Reason: ReasonStartedOutside}})
	view := fixture.View(t.Context())
	if view.Schema != Schema || view.Availability != AvailabilityOK || view.Enrollments[0].ID != "en-a" || view.Enrollments[0].CanStop || !view.Enrollments[1].CanStart {
		t.Fatalf("view: %+v", view)
	}
	data, _ := json.Marshal(view)
	for _, member := range []string{`"schema"`, `"availability"`, `"reason"`, `"epoch"`, `"observed_at"`, `"enrollments"`, `"record_key"`, `"surface_id"`, `"run_id"`, `"changed_at"`, `"can_start"`, `"can_stop"`, `"url"`, `"phases":[]`, `"notes":[]`} {
		if !strings.Contains(string(data), member) {
			t.Errorf("wire member %s missing in %s", member, data)
		}
	}
	item := view.Enrollments[1]
	action := Action{ID: item.ID, Action: ActionStart, Epoch: view.Epoch, Revision: item.Revision, RunID: item.RunID}
	accepted, err := fixture.Act(t.Context(), action)
	if err != nil || accepted.Enrollments[1].State != StateStarting || accepted.Enrollments[1].CanStart {
		t.Fatalf("start: %v %+v", err, accepted.Enrollments[1])
	}
	if _, err = fixture.Act(t.Context(), action); reasonOf(err) != "conflict/stale_request" {
		t.Fatalf("replay: %v", err)
	}
	if settled := fixture.View(t.Context()).Enrollments[1]; settled.State != StateRunning || !settled.CanStop {
		t.Fatalf("settled: %+v", settled)
	}
	fixture.SetUnavailable(ReasonSupervisorAbsent)
	if lost := fixture.View(t.Context()); lost.Availability != AvailabilityUnavailable || len(lost.Enrollments) != 0 || lost.Epoch != "" {
		t.Fatalf("unavailable: %+v", lost)
	}
	if _, err = fixture.Act(t.Context(), action); reasonOf(err) != "unavailable/supervisor_absent" {
		t.Fatalf("act while unavailable: %v", err)
	}
}

// Build records must name the reviewed module as well as the command. A
// replacement module cannot gain authority by keeping the command path.
func TestDDEVBuildRecordRequiresTheOfficialModule(t *testing.T) {
	for label, info := range map[string]*debug.BuildInfo{
		"official":        {Path: ddevCommand, Main: debug.Module{Path: "github.com/ddev/ddev", Version: "v1.25.5"}},
		"other module":    {Path: ddevCommand, Main: debug.Module{Path: "example.org/ddev", Version: "v1.25.5"}},
		"replaced module": {Path: ddevCommand, Main: debug.Module{Path: "github.com/ddev/ddev", Version: "v1.25.5", Replace: &debug.Module{Path: "example.org/fork"}}},
	} {
		command, version, err := managerBuildIdentity(info)
		if label == "official" {
			if err != nil || command != ddevCommand || version != "v1.25.5" || version != ddevVersion {
				t.Fatalf("official build: %q %q %v", command, version, err)
			}
		} else if err == nil {
			t.Errorf("%s accepted", label)
		}
	}
}
