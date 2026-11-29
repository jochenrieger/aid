package platform

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
)

const fixtureBoot = "11111111-2222-3333-4444-555555555555"

var started = time.Date(2026, 10, 2, 11, 0, 0, 123456000, time.UTC)

// fakeInspector serves authored rows only. A process answers its identity
// recheck with its table row unless a test overrides it.
type fakeInspector struct {
	rows       []RawProcess
	table      Outcome
	labels     map[int][]byte
	sockets    map[int][]RawListener
	socketsOut map[int]Outcome
	identities map[int]RawIdentity
	identity   map[int]Outcome
	names      map[int][]byte
	cwds       map[int][]byte
	cwdOut     map[int]Outcome
	executable map[int][]byte
	execOut    map[int]Outcome
	labelOut   map[int]Outcome
	calls      []string
	before     func(call string)
}

func (f *fakeInspector) record(call string, pid int) {
	call = fmt.Sprint(call, " ", pid)
	if f.before != nil {
		f.before(call)
	}
	f.calls = append(f.calls, call)
}
func (f *fakeInspector) Backend() string { return "synthetic" }
func (f *fakeInspector) Processes() ([]RawProcess, Outcome) {
	f.record("processes", 0)
	return append([]RawProcess(nil), f.rows...), f.table
}
func (f *fakeInspector) Label(pid int) ([]byte, Outcome) {
	f.record("label", pid)
	if outcome, ok := f.labelOut[pid]; ok {
		return nil, outcome
	}
	if label, ok := f.labels[pid]; ok {
		return label, Found
	}
	return nil, Gone
}
func (f *fakeInspector) Listeners(pid int) ([]RawListener, Outcome) {
	f.record("listeners", pid)
	return f.sockets[pid], f.socketsOut[pid]
}
func (f *fakeInspector) Identity(pid int) (RawIdentity, Outcome) {
	f.record("identity", pid)
	if outcome, ok := f.identity[pid]; ok {
		return RawIdentity{}, outcome
	}
	if identity, ok := f.identities[pid]; ok {
		return identity, Found
	}
	for _, row := range f.rows {
		if row.PID == pid {
			return RawIdentity{UID: row.UID, Start: row.Start, Name: f.names[pid]}, Found
		}
	}
	return RawIdentity{}, Gone
}
func (f *fakeInspector) CWD(pid int) ([]byte, Outcome) {
	f.record("cwd", pid)
	if outcome, ok := f.cwdOut[pid]; ok {
		return nil, outcome
	}
	if cwd, ok := f.cwds[pid]; ok {
		return cwd, Found
	}
	return nil, Gone
}
func (f *fakeInspector) Executable(pid int) ([]byte, Outcome) {
	f.record("executable", pid)
	if outcome, ok := f.execOut[pid]; ok {
		return nil, outcome
	}
	if path, ok := f.executable[pid]; ok {
		return path, Found
	}
	return nil, Gone
}

func systemFixture(f *fakeInspector, boot string) collect.Source {
	uid := int64(501)
	return NativeSource(Config{Inspector: f, Identity: identity(), Host: model.Host{ID: "fixture-host"}, Platform: "darwin", UID: &uid, Now: func() time.Time { return observed }, BootReader: func() (string, error) {
		if boot == "" {
			return "", errors.New("unavailable")
		}
		return boot, nil
	}})
}
func row(pid int, command string) RawProcess {
	return RawProcess{PID: pid, PPID: 1, UID: 501, Start: started, Command: []byte(command)}
}
func diagnostics(out collect.Result) string {
	codes := []string{}
	for _, d := range out.Diagnostics {
		codes = append(codes, d.Code)
	}
	return strings.Join(codes, ",")
}

func TestSystemOwnerIdentityCWDNameAndScope(t *testing.T) {
	f := &fakeInspector{
		rows:    []RawProcess{row(124, "second"), {PID: 7, PPID: 1, UID: 0, Start: started, Command: []byte("other-user")}, row(123, "first")},
		labels:  map[int][]byte{123: []byte("/fixture/bin/first"), 124: []byte("second label")},
		sockets: map[int][]RawListener{123: {{"IPv4", "0.0.0.0", 8080}, {"IPv4", "0.0.0.0", 8080}, {"IPv6", "::1", 8081}}},
		names:   map[int][]byte{123: []byte("first name")},
		cwds:    map[int][]byte{123: []byte("/fixture/project")},
		// The path of a process without a listener is never asked for.
		executable: map[int][]byte{123: []byte("/fixture/tools/first"), 124: []byte("/fixture/tools/second")},
	}
	source := systemFixture(f, fixtureBoot)
	if spec := source.Spec(); spec.Disabled != "" || spec.Version == nil || *spec.Version != "synthetic" || spec.ExecutablePath != nil || spec.Interval != 5*time.Second || spec.Timeout != 4*time.Second {
		t.Fatal(spec)
	}
	out := source.Collect(context.Background())
	if out.Availability != model.OK || !out.Complete || len(out.Diagnostics) != 0 || len(out.Processes) != 2 || len(out.Listeners) != 2 || out.VerifiedBootID == nil || *out.VerifiedBootID == fixtureBoot {
		t.Fatalf("%+v", out)
	}
	first, second := out.Processes[0], out.Processes[1]
	if first.PID != 123 || second.PID != 124 || *first.DisplayLabel != "/fixture/bin/first" || first.DisplayLabelProvenance != "process-argv0" || !first.IdentityAuthoritative || !first.StartTime.Equal(started) || *first.CWD != "/fixture/project" || first.CWDReason != nil || first.ExecutablePath == nil || *first.ExecutablePath != "/fixture/tools/first" || first.ExecutablePathReason != nil {
		t.Fatalf("%+v", first)
	}
	if second.CWD != nil || *second.CWDReason != "not-selected" || second.ExecutablePath != nil || *second.ExecutablePathReason != "not-selected" {
		t.Fatalf("%+v", second)
	}
	for _, l := range out.Listeners {
		if l.ProcessID == nil || *l.ProcessID != first.ID || l.ProcessReason != nil || *l.ReportedName != "first name" || l.ReportedNameProvenance != "kernel-process-name" || !l.ObservedAt.Equal(observed) {
			t.Fatalf("%+v", l)
		}
	}
	// Another user's process is never inspected, and metadata reads precede
	// the identity recheck. Only the listener owner's executable is read.
	calls := strings.Join(f.calls, ";")
	if strings.Contains(calls, " 7") || strings.Contains(calls, "executable 124") || !strings.HasSuffix(calls, "listeners 123;listeners 124;cwd 123;executable 123;identity 123") {
		t.Fatal(calls)
	}
	again := source.Collect(context.Background())
	if again.Processes[0].ID != first.ID || again.Listeners[0].ID != out.Listeners[0].ID {
		t.Fatal("identity not stable across observations")
	}
}

func TestSystemStartIdentityKeepsMicroseconds(t *testing.T) {
	later := row(123, "x")
	later.Start = started.Add(time.Microsecond)
	a := systemFixture(&fakeInspector{rows: []RawProcess{row(123, "x")}}, fixtureBoot).Collect(context.Background())
	b := systemFixture(&fakeInspector{rows: []RawProcess{later}}, fixtureBoot).Collect(context.Background())
	if a.Processes[0].ID == b.Processes[0].ID {
		t.Fatal("same-second PID reuse not distinguished")
	}
	unknown := row(123, "x")
	unknown.Start = time.Time{}
	out := systemFixture(&fakeInspector{rows: []RawProcess{unknown}}, fixtureBoot).Collect(context.Background())
	if out.Availability != model.Partial || out.Complete || out.Processes[0].StartTime != nil || out.Processes[0].IdentityAuthoritative || *out.Processes[0].StartTimeReason != "start-time-unavailable" {
		t.Fatalf("%+v", out)
	}
}

func TestSystemUnconfirmedOwnership(t *testing.T) {
	sockets := map[int][]RawListener{123: {{"IPv4", "127.0.0.1", 8080}}}
	cwds := map[int][]byte{123: []byte("/fixture/project")}
	reused := RawIdentity{UID: 501, Start: started.Add(time.Second), Name: []byte("reused")}
	otherUser := RawIdentity{UID: 0, Start: started, Name: []byte("other")}
	// A label or name read by PID is dropped when the start identity no longer
	// matches. Without a verified boot the name stays and ownership does not.
	for _, test := range []struct {
		name      string
		inspector *fakeInspector
		boot      string
		reported  string
		reason    string
		label     string
	}{
		{"pid-reuse", &fakeInspector{identities: map[int]RawIdentity{123: reused}}, fixtureBoot, "", "identity-unconfirmed", "(first)"},
		{"uid-change", &fakeInspector{identities: map[int]RawIdentity{123: otherUser}}, fixtureBoot, "", "identity-unconfirmed", "(first)"},
		{"gone", &fakeInspector{identity: map[int]Outcome{123: Gone}}, fixtureBoot, "", "identity-unconfirmed", "(first)"},
		{"no-boot", &fakeInspector{names: map[int][]byte{123: []byte("named")}}, "", "named", "identity-unconfirmed", "label"},
		{"cwd-gone", &fakeInspector{identity: map[int]Outcome{123: Gone}, cwdOut: map[int]Outcome{123: Gone}}, fixtureBoot, "", "process-gone-or-not-returned", "(first)"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := test.inspector
			f.rows, f.labels, f.sockets, f.cwds = []RawProcess{row(123, "first")}, map[int][]byte{123: []byte("label")}, sockets, cwds
			out := systemFixture(f, test.boot).Collect(context.Background())
			if out.Availability != model.OK || !out.Complete || len(out.Listeners) != 1 {
				t.Fatalf("%+v", out)
			}
			l, p := out.Listeners[0], out.Processes[0]
			if l.ProcessID != nil || *l.ProcessReason != "identity-unconfirmed" || p.CWD != nil || *p.CWDReason != test.reason || *p.DisplayLabel != test.label {
				t.Fatalf("%+v %+v", l, p)
			}
			if test.reported == "" && (l.ReportedName != nil || *l.ReportedNameReason != "not-reported") || test.reported != "" && *l.ReportedName != test.reported {
				t.Fatalf("%+v", l)
			}
		})
	}
	// Without a registered name a confirmed owner supplies its label.
	f := &fakeInspector{rows: []RawProcess{row(123, "first")}, labels: map[int][]byte{123: []byte("label")}, sockets: sockets}
	out := systemFixture(f, fixtureBoot).Collect(context.Background())
	if l := out.Listeners[0]; *l.ReportedName != "label" || l.ReportedNameProvenance != "process-label-confirmed-identity" || l.ReportedNameReason != nil {
		t.Fatalf("%+v", l)
	}
	f = &fakeInspector{rows: []RawProcess{row(123, "first")}, sockets: sockets, identity: map[int]Outcome{123: Failed}}
	out = systemFixture(f, fixtureBoot).Collect(context.Background())
	if out.Listeners[0].ProcessID != nil || diagnostics(out) != "identity-check-unavailable" || !out.Complete || *out.Processes[0].DisplayLabel != "(first)" {
		t.Fatalf("%+v", out)
	}
}

func TestSystemLabels(t *testing.T) {
	long := strings.Repeat("é", 300)
	for _, test := range []struct {
		name       string
		label      []byte
		outcome    Outcome
		command    string
		want       string
		provenance string
	}{
		{"argv0", []byte("-zsh"), Found, "zsh", "-zsh", "process-argv0"},
		{"utf8-kept", []byte(" aid\targ zero ü"), Found, "x", ` aid\011arg zero ü`, "process-argv0"},
		{"controls", []byte("a\x01b\nc\x7f"), Found, "x", `a^Ab\012c^?`, "process-argv0"},
		{"invalid-bytes", []byte("a\xffb\xc3"), Found, "x", "a�b�", "process-argv0"},
		{"unreadable", nil, Gone, "node", "(node)", "kernel-command-name"},
		{"denied", nil, Denied, "node", "(node)", "kernel-command-name"},
		{"empty", []byte{}, Found, "node", "(node)", "kernel-command-name"},
		{"nothing", nil, Gone, "", "", "kernel-command-name"},
		{"blank", []byte("   "), Found, "x", "", "process-argv0"},
		{"truncated", []byte(long), Found, "x", strings.Repeat("é", 256), "process-argv0"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := &fakeInspector{rows: []RawProcess{row(1, test.command)}, labels: map[int][]byte{1: test.label}}
			if test.outcome != Found {
				f.labelOut = map[int]Outcome{1: test.outcome}
			}
			out := systemFixture(f, fixtureBoot).Collect(context.Background())
			p := out.Processes[0]
			if !out.Complete || len(out.Diagnostics) != 0 || p.DisplayLabelProvenance != test.provenance {
				t.Fatalf("%+v", out)
			}
			if test.want == "" {
				if p.DisplayLabel != nil || *p.DisplayLabelReason != "not-reported" {
					t.Fatalf("%+v", p)
				}
				return
			}
			if *p.DisplayLabel != test.want || p.DisplayLabelReason != nil || p.DisplayLabelTruncated != (test.name == "truncated") {
				t.Fatalf("%q %+v", *p.DisplayLabel, p)
			}
		})
	}
	f := &fakeInspector{rows: []RawProcess{row(1, "node")}, labelOut: map[int]Outcome{1: Failed}}
	out := systemFixture(f, fixtureBoot).Collect(context.Background())
	if *out.Processes[0].DisplayLabel != "(node)" || diagnostics(out) != "label-failed" || !out.Complete {
		t.Fatalf("%+v", out)
	}
}

func TestSystemDefunctLabelRequiresObservedKernelState(t *testing.T) {
	for _, test := range []struct {
		name       string
		defunct    bool
		label      []byte
		outcome    Outcome
		want       string
		provenance string
	}{
		{"zombie unreadable", true, nil, Gone, "<defunct>", "kernel-process-state"},
		{"zombie with argv", true, []byte("private-argv-zero"), Found, "<defunct>", "kernel-process-state"},
		{"non-zombie unreadable", false, nil, Gone, "(kernel)", "kernel-command-name"},
		{"non-zombie empty", false, []byte{}, Found, "(kernel)", "kernel-command-name"},
		{"literal parentheses", false, []byte("(literal-label)"), Found, "(literal-label)", "process-argv0"},
		{"literal state marker", false, []byte("<defunct>"), Found, "<defunct>", "process-argv0"},
	} {
		t.Run(test.name, func(t *testing.T) {
			process := row(123, "kernel")
			process.Defunct = test.defunct
			f := &fakeInspector{rows: []RawProcess{process}, labels: map[int][]byte{123: test.label}}
			if test.outcome != Found {
				f.labelOut = map[int]Outcome{123: test.outcome}
			}
			out := systemFixture(f, fixtureBoot).Collect(context.Background())
			p := out.Processes[0]
			if !out.Complete || len(out.Diagnostics) != 0 || p.DisplayLabel == nil || *p.DisplayLabel != test.want || p.DisplayLabelProvenance != test.provenance || !p.IdentityAuthoritative || !p.StartTime.Equal(started) {
				t.Fatal("kernel-state rendering changed label, provenance or identity semantics")
			}
		})
	}
	// A table-observed zombie does not bypass existing incompatible-source and
	// identity-read checks when an argv read succeeds.
	for _, changed := range []string{"label", "identity"} {
		process := row(123, "kernel")
		process.Defunct = true
		f := &fakeInspector{rows: []RawProcess{process}, labels: map[int][]byte{123: []byte("private-argv-zero")}}
		if changed == "label" {
			f.labelOut = map[int]Outcome{123: Incompatible}
		} else {
			f.identity = map[int]Outcome{123: Incompatible}
		}
		if out := systemFixture(f, fixtureBoot).Collect(context.Background()); out.Availability != model.Unavailable || out.Complete || len(out.Processes) != 0 {
			t.Fatal("zombie state bypassed an incompatible source layout")
		}
	}
}

func TestSystemNamesAndPaths(t *testing.T) {
	for raw, want := range map[string]string{"node": "node", "Fixture Helper ü": "Fixture Helper ü", "a\\b\tc\x01\x7f\xff": `a\\b\tc^A\x7f` + "�", "\b\f\n\r": `\b\f\n\r`} {
		if got := processName([]byte(raw)); got != want {
			t.Fatalf("%q: %q", raw, got)
		}
	}
	for raw, ok := range map[string]bool{"/fixture/project": true, "/fixture/ü dir/a\\b": true, "": false, "relative": false, "/fixture/\xff": false, "/fixture/a\nb": false, "/fixture/\x7f": false} {
		if path, accepted := cwdPath([]byte(raw)); accepted != ok || accepted && path != raw {
			t.Fatalf("%q: %q %v", raw, path, accepted)
		}
	}
	sockets := map[int][]RawListener{1: {{"IPv4", "127.0.0.1", 8080}}}
	for _, test := range []struct {
		cwd     string
		outcome Outcome
		reason  string
		code    string
	}{{"/fixture/a\nb", Found, "cwd-encoding-unsupported", ""}, {"", Denied, "cwd-denied", ""}, {"", Failed, "cwd-unavailable", "cwd-unavailable"}, {"", Limited, "cwd-unavailable", "cwd-unavailable"}} {
		f := &fakeInspector{rows: []RawProcess{row(1, "x")}, sockets: sockets, cwds: map[int][]byte{1: []byte(test.cwd)}}
		if test.outcome != Found {
			f.cwdOut = map[int]Outcome{1: test.outcome}
		}
		out := systemFixture(f, fixtureBoot).Collect(context.Background())
		if p := out.Processes[0]; p.CWD != nil || *p.CWDReason != test.reason || diagnostics(out) != test.code || !out.Complete || out.Listeners[0].ProcessID == nil {
			t.Fatalf("%+v", out)
		}
	}
}

// The executable path of a listener owner follows the working directory's
// rules: kept only for a confirmed start identity, published whole, and never
// a reason for a partial source.
func TestSystemExecutablePath(t *testing.T) {
	sockets := map[int][]RawListener{1: {{"IPv4", "127.0.0.1", 8080}}}
	reused := RawIdentity{UID: 501, Start: started.Add(time.Second), Name: []byte("reused")}
	server := map[int][]byte{1: []byte("/fixture/tools/server")}
	// Longer than the 512 bytes a saved name can key, and as long as the
	// bridge's buffer can hold.
	long := "/fixture/" + strings.Repeat("d", 600)
	longest := "/" + strings.Repeat("d", 4094)
	for _, test := range []struct {
		name      string
		inspector *fakeInspector
		boot      string
		path      string // expected executablePath; empty for null
		reason    string
		code      string
		confirmed bool
	}{
		{"found", &fakeInspector{executable: server}, fixtureBoot, "/fixture/tools/server", "", "", true},
		{"utf8-and-backslash", &fakeInspector{executable: map[int][]byte{1: []byte(`/fixture/ü tools/a\b`)}}, fixtureBoot, `/fixture/ü tools/a\b`, "", "", true},
		{"over-512-bytes", &fakeInspector{executable: map[int][]byte{1: []byte(long)}}, fixtureBoot, long, "", "", true},
		{"buffer-sized", &fakeInspector{executable: map[int][]byte{1: []byte(longest)}}, fixtureBoot, longest, "", "", true},
		{"start-identity-changed", &fakeInspector{executable: server, identities: map[int]RawIdentity{1: reused}}, fixtureBoot, "", "identity-unconfirmed", "", false},
		{"identity-gone", &fakeInspector{executable: server, identity: map[int]Outcome{1: Gone}}, fixtureBoot, "", "identity-unconfirmed", "", false},
		{"no-verified-boot", &fakeInspector{executable: server}, "", "", "identity-unconfirmed", "boot-identity-unavailable", false},
		{"gone", &fakeInspector{execOut: map[int]Outcome{1: Gone}}, fixtureBoot, "", "process-gone-or-not-returned", "", true},
		{"denied", &fakeInspector{execOut: map[int]Outcome{1: Denied}}, fixtureBoot, "", "executable-denied", "", true},
		{"failed", &fakeInspector{execOut: map[int]Outcome{1: Failed}}, fixtureBoot, "", "executable-unavailable", "executable-unavailable", true},
		{"limited", &fakeInspector{execOut: map[int]Outcome{1: Limited}}, fixtureBoot, "", "executable-unavailable", "executable-unavailable", true},
		{"relative", &fakeInspector{executable: map[int][]byte{1: []byte("tools/server")}}, fixtureBoot, "", "executable-encoding-unsupported", "", true},
		{"empty", &fakeInspector{executable: map[int][]byte{1: {}}}, fixtureBoot, "", "executable-encoding-unsupported", "", true},
		{"invalid-utf8", &fakeInspector{executable: map[int][]byte{1: []byte("/fixture/\xff")}}, fixtureBoot, "", "executable-encoding-unsupported", "", true},
		{"control-character", &fakeInspector{executable: map[int][]byte{1: []byte("/fixture/a\nb")}}, fixtureBoot, "", "executable-encoding-unsupported", "", true},
		{"delete-character", &fakeInspector{executable: map[int][]byte{1: []byte("/fixture/\x7f")}}, fixtureBoot, "", "executable-encoding-unsupported", "", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := test.inspector
			f.rows, f.sockets, f.cwds = []RawProcess{row(1, "x"), row(2, "y")}, sockets, map[int][]byte{1: []byte("/fixture/project")}
			out := systemFixture(f, test.boot).Collect(context.Background())
			// No executable outcome but Incompatible fails or narrows the scan.
			if out.Availability != model.OK || !out.Complete || diagnostics(out) != test.code || len(out.Processes) != 2 || len(out.Listeners) != 1 {
				t.Fatalf("%+v", out)
			}
			p, idle := out.Processes[0], out.Processes[1]
			if test.path == "" {
				if p.ExecutablePath != nil || p.ExecutablePathReason == nil || *p.ExecutablePathReason != test.reason {
					t.Fatalf("%+v", p)
				}
			} else if p.ExecutablePath == nil || *p.ExecutablePath != test.path || p.ExecutablePathReason != nil {
				t.Fatalf("%+v", p)
			}
			// The directory and the ownership keep their own outcome.
			if (out.Listeners[0].ProcessID != nil) != test.confirmed || (p.CWD != nil) != test.confirmed {
				t.Fatalf("%+v %+v", out.Listeners[0], p)
			}
			if idle.ExecutablePath != nil || *idle.ExecutablePathReason != "not-selected" {
				t.Fatalf("%+v", idle)
			}
			// One read for the owner, between the directory and the identity
			// recheck, and none for the process without a listener.
			calls := strings.Join(f.calls, ";")
			if !strings.HasSuffix(calls, "cwd 1;executable 1;identity 1") || strings.Count(calls, "executable ") != 1 {
				t.Fatal(calls)
			}
		})
	}
	// A layout or buffer mismatch is the only executable outcome that fails
	// the scan, and it publishes no row.
	f := &fakeInspector{rows: []RawProcess{row(1, "x"), row(2, "y")}, sockets: sockets, execOut: map[int]Outcome{1: Incompatible}}
	out := systemFixture(f, fixtureBoot).Collect(context.Background())
	if out.Availability != model.Unavailable || out.Complete || len(out.Processes) != 0 || len(out.Listeners) != 0 || diagnostics(out) != "native-interface-mismatch" {
		t.Fatalf("%+v", out)
	}
	// Without a listener in the whole scan no executable is read at all.
	f = &fakeInspector{rows: []RawProcess{row(1, "x"), row(2, "y")}, executable: server}
	out = systemFixture(f, fixtureBoot).Collect(context.Background())
	if strings.Contains(strings.Join(f.calls, ";"), "executable") || *out.Processes[0].ExecutablePathReason != "not-selected" || out.Processes[0].ExecutablePath != nil {
		t.Fatalf("%v %+v", f.calls, out.Processes[0])
	}
}

func TestSystemFailuresAreNeverEmptySuccess(t *testing.T) {
	for outcome, code := range map[Outcome]string{Gone: "process-table-gone", Denied: "process-table-denied", Limited: "process-table-limit", Failed: "process-table-failed", Incompatible: "native-interface-mismatch"} {
		f := &fakeInspector{rows: []RawProcess{row(1, "x")}, table: outcome}
		out := systemFixture(f, fixtureBoot).Collect(context.Background())
		if out.Availability != model.Unavailable || out.Complete || len(out.Processes) != 0 || diagnostics(out) != code || len(f.calls) != 1 {
			t.Fatalf("%+v", out)
		}
	}
	sockets := map[int][]RawListener{1: {{"IPv4", "127.0.0.1", 8080}}}
	for _, test := range []struct {
		outcome   Outcome
		code      string
		complete  bool
		listeners int
	}{{Gone, "", true, 0}, {Denied, "listener-inspection-denied", false, 0}, {Limited, "listener-inspection-limit", false, 1}, {Failed, "listener-inspection-failed", false, 1}} {
		f := &fakeInspector{rows: []RawProcess{row(1, "x")}, sockets: sockets, socketsOut: map[int]Outcome{1: test.outcome}}
		out := systemFixture(f, fixtureBoot).Collect(context.Background())
		if out.Complete != test.complete || (out.Availability == model.OK) != test.complete || len(out.Listeners) != test.listeners || diagnostics(out) != test.code || len(out.Processes) != 1 {
			t.Fatalf("%v: %+v", test.outcome, out)
		}
	}
	duplicate := &fakeInspector{rows: []RawProcess{row(1, "x"), row(1, "y"), {PID: 0, PPID: 0, UID: 501, Start: started}, {PID: 2, PPID: -1, UID: 501, Start: started}}}
	out := systemFixture(duplicate, fixtureBoot).Collect(context.Background())
	if out.Availability != model.Partial || len(out.Processes) != 1 || diagnostics(out) != "process-record-invalid" {
		t.Fatalf("%+v", out)
	}
}

// A structure this build does not know fails the scan wherever it appears. No
// row from the same scan is published next to it.
func TestSystemLayoutMismatchFailsTheScan(t *testing.T) {
	sockets := map[int][]RawListener{1: {{"IPv4", "127.0.0.1", 8080}}}
	labels := map[int][]byte{1: []byte("label")}
	for name, f := range map[string]*fakeInspector{
		"label":     {labelOut: map[int]Outcome{1: Incompatible}},
		"identity":  {labels: labels, identity: map[int]Outcome{1: Incompatible}},
		"listeners": {socketsOut: map[int]Outcome{1: Incompatible}},
		"cwd":       {sockets: sockets, cwdOut: map[int]Outcome{1: Incompatible}},
		// A path that does not fit the bridge's buffer answers this way too.
		"executable": {sockets: sockets, execOut: map[int]Outcome{1: Incompatible}},
		"recheck":    {sockets: sockets, identity: map[int]Outcome{1: Incompatible}},
	} {
		f.rows = []RawProcess{row(1, "x"), row(2, "y")}
		out := systemFixture(f, fixtureBoot).Collect(context.Background())
		if out.Availability != model.Unavailable || out.Complete || len(out.Processes) != 0 || len(out.Listeners) != 0 || diagnostics(out) != "native-interface-mismatch" {
			t.Fatalf("%s: %+v", name, out)
		}
	}
}

func TestSystemListenerBound(t *testing.T) {
	many := make([]RawListener, 0, maxListeners)
	for port := 1; port <= maxListeners; port++ {
		many = append(many, RawListener{"IPv4", "127.0.0.1", port})
	}
	f := &fakeInspector{rows: []RawProcess{row(1, "x"), row(2, "y"), row(3, "z")}, sockets: map[int][]RawListener{1: many[:maxListeners-1], 2: many[:2], 3: many[:1]}}
	out := systemFixture(f, fixtureBoot).Collect(context.Background())
	if out.Availability != model.Partial || out.Complete || len(out.Listeners) != maxListeners || diagnostics(out) != "listener-limit" {
		t.Fatal(out.Availability, len(out.Listeners), diagnostics(out))
	}
	if calls := strings.Join(f.calls, ";"); strings.Contains(calls, "identity 3") || !strings.Contains(calls, "identity 2") {
		t.Fatal("bound did not limit owner reads")
	}
}

func TestSystemCancellationAndOverlap(t *testing.T) {
	canceled, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	untouched := &fakeInspector{rows: []RawProcess{row(1, "x")}}
	if out := systemFixture(untouched, fixtureBoot).Collect(canceled); out.Availability != model.Unavailable || diagnostics(out) != "collection-canceled" || len(untouched.calls) != 0 {
		t.Fatalf("%+v %v", out, untouched.calls)
	}
	for _, stop := range []string{"label 2", "listeners 2", "cwd 1"} {
		ctx, cancel := context.WithCancel(context.Background())
		f := &fakeInspector{rows: []RawProcess{row(1, "x"), row(2, "y"), row(3, "z")}, sockets: map[int][]RawListener{1: {{"IPv4", "127.0.0.1", 8080}}, 2: {{"IPv4", "127.0.0.1", 8081}}}}
		f.before = func(call string) {
			if call == stop {
				cancel()
			}
		}
		out := systemFixture(f, fixtureBoot).Collect(ctx)
		last := f.calls[len(f.calls)-1]
		if out.Availability != model.Unavailable || diagnostics(out) != "collection-canceled" || len(out.Processes) != 0 || !(last == stop || stop == "cwd 1" && last == "identity 1") {
			t.Fatalf("%s: %+v %v", stop, out, f.calls)
		}
		cancel()
	}
	var nested collect.Result
	var source collect.Source
	f := &fakeInspector{rows: []RawProcess{row(1, "x")}}
	f.before = func(call string) {
		if call == "label 1" {
			nested = source.Collect(context.Background())
		}
	}
	source = systemFixture(f, fixtureBoot)
	out := source.Collect(context.Background())
	if out.Availability != model.OK || nested.Availability != model.Unavailable || diagnostics(nested) != "collection-overlap" {
		t.Fatalf("%+v %+v", out, nested)
	}
}

func TestNativeSourcePlatformAndBootStates(t *testing.T) {
	// A system without an inspector is unsupported and reads nothing.
	called := false
	s := NativeSource(Config{Inspector: missing{reason: unsupportedPlatform}, BootReader: func() (string, error) { called = true; return "", nil }})
	if spec := s.Spec(); spec.Disabled != model.Unsupported || spec.Reason != "unsupported-platform" {
		t.Fatal(spec)
	}
	if out := s.Collect(context.Background()); out.Availability != model.Unsupported || called {
		t.Fatal(out, called)
	}
	// No inspector means no scan: the source is unavailable, not a default.
	for inspector, reason := range map[Inspector]string{nil: "native-inspector-missing", missing{reason: "native-bridge-not-built"}: "native-bridge-not-built"} {
		s = NativeSource(Config{Inspector: inspector, BootReader: func() (string, error) { called = true; return "", nil }})
		if spec := s.Spec(); spec.Disabled != model.Unavailable || spec.Reason != reason || spec.Version != nil {
			t.Fatal(spec)
		}
		if out := s.Collect(context.Background()); out.Availability != model.Unavailable || called {
			t.Fatal(out, called)
		}
	}
	for _, test := range []struct{ boot, code string }{{"", "boot-identity-unavailable"}, {"bad", "boot-identity-invalid"}} {
		f := &fakeInspector{rows: []RawProcess{row(1, "x")}}
		source := systemFixture(f, test.boot)
		one, two := source.Collect(context.Background()), source.Collect(context.Background())
		if !one.Complete || one.VerifiedBootID != nil || one.Processes[0].IdentityAuthoritative || diagnostics(one) != test.code || one.Processes[0].ID != two.Processes[0].ID {
			t.Fatalf("%+v", one)
		}
		other := systemFixture(&fakeInspector{rows: []RawProcess{row(1, "x")}}, test.boot).Collect(context.Background())
		if other.Processes[0].ID == one.Processes[0].ID {
			t.Fatal("unverified boot namespace reused across sources")
		}
	}
}
