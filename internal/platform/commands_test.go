package platform

import (
	"context"
	"errors"
	"fmt"
	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
	"reflect"
	"strings"
	"testing"
	"time"
)

func identity() *model.Identity { return model.NewIdentity("fixture-host", [32]byte{1}) }

var observed = time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)

func TestPSIndependentExpectedDatesLabelsAndUID(t *testing.T) {
	for _, test := range []struct{ date, want string }{{"Thu Oct  1 12:34:56 2026", "2026-10-01T12:34:56Z"}, {"Fri Oct  2 12:34:56 2026", "2026-10-02T12:34:56Z"}, {"Sat Oct 10 12:34:56 2026", "2026-10-10T12:34:56Z"}} {
		rows, complete := parsePS([]byte("123 1 501 "+test.date+" -fixture  rewritten label\n124 1 -2 "+test.date+" ignored\n"), identity(), "fixture-host", model.Pointer("opaque-boot"), "opaque-boot", 501, observed)
		if !complete || len(rows) != 1 || rows[0].StartTime.Format(time.RFC3339) != test.want || *rows[0].DisplayLabel != "-fixture  rewritten label" || rows[0].ExecutablePath != nil || !rows[0].IdentityAuthoritative {
			t.Fatalf("wrong parsed date/label: %+v complete=%v", rows, complete)
		}
	}
	for _, label := range []string{"", "   ", strings.Repeat("é", 300)} {
		rows, complete := parsePS([]byte("1 999 501 Fri Oct  2 12:34:56 2026 "+label), identity(), "h", nil, "fallback", 501, observed)
		if !complete || len(rows) != 1 || rows[0].IdentityAuthoritative {
			t.Fatal(rows, complete)
		}
		if strings.TrimSpace(label) == "" && rows[0].DisplayLabel != nil {
			t.Fatal("blank label not unknown")
		}
		if len([]rune(label)) > 256 && (!rows[0].DisplayLabelTruncated || len([]rune(*rows[0].DisplayLabel)) != 256) {
			t.Fatal("label bound")
		}
	}
	rows, complete := parsePS([]byte("1 1 501 Bad Oct  2 12:34:56 2026 label\nmalformed\n"), identity(), "h", model.Pointer("boot"), "boot", 501, observed)
	if complete || len(rows) != 1 || rows[0].StartTime != nil || rows[0].IdentityAuthoritative {
		t.Fatal("missing identity must be visible, incomplete")
	}
	a, _ := parsePS([]byte("1 1 501 Fri Oct  2 12:34:56 2026 x"), identity(), "h", model.Pointer("boot"), "boot", 501, observed)
	b, _ := parsePS([]byte("1 1 501 Fri Oct  2 12:34:57 2026 x"), identity(), "h", model.Pointer("boot"), "boot", 501, observed)
	if a[0].ID == b[0].ID {
		t.Fatal("PID reuse identity")
	}
}
func TestListenerFieldsFamiliesEscapesAndDedupInput(t *testing.T) {
	data := []byte("p123\ncfixture\\nlabel\nu501\nf4\ntIPv4\nn*:8080\nTST=LISTEN\nTQR=0\nTQS=0\nTfuture=1\nf5\ntIPv6\nn*:8080\nTST=LISTEN\nf6\ntIPv6\nn[::1]:8081\nTST=LISTEN\nf7\ntIPv6\nn[fe80::1%fixture0]:8082\nTST=LISTEN\nf8\ntIPv6\nn[::ffff:127.0.0.1]:8083\nTST=LISTEN\np124\ncother\nu-2\nf1\ntIPv4\nn*:9999\nTST=LISTEN\n")
	rows, complete := parseListeners(data, 501)
	if !complete || len(rows) != 5 {
		t.Fatal(rows, complete)
	}
	want := []string{"0.0.0.0", "::", "::1", "fe80::1%fixture0", "::ffff:127.0.0.1"}
	for i, r := range rows {
		if r.address != want[i] || r.name != "fixture\\nlabel" {
			t.Fatal(r)
		}
	}
	for _, data := range []string{"garbage", "p1\ncfixture\nu501\n", "p1\ncx\nu501\nf1\nn*:80\nTST=LISTEN\n", "p1\nu501\nf1\ntIPv4\nn*:0\nTST=LISTEN\n", "p1\nu501\nf1\ntIPv4\nn*:80\n"} {
		_, ok := parseListeners([]byte(data), 501)
		if ok {
			t.Fatal("malformed accepted", data)
		}
	}
	paths, ok := parseCWD([]byte("p1\nfcwd\nn/fixture/a\\nb\np2\nfcwd\nn/fixture/b\n"))
	if !ok || paths[1] != "/fixture/a\\nb" {
		t.Fatal(paths, ok)
	}
}

type fakeRunner struct {
	results  []collect.CommandResult
	commands []collect.Command
}

func (r *fakeRunner) Run(_ context.Context, c collect.Command) collect.CommandResult {
	r.commands = append(r.commands, c)
	if len(r.results) == 0 {
		panic("unexpected command")
	}
	out := r.results[0]
	r.results = r.results[1:]
	return out
}
func success(s string) collect.CommandResult {
	return collect.CommandResult{Stdout: []byte(s), ExitCode: 0}
}
func nativeFixture(r *fakeRunner, boot func() (string, error)) collect.Source {
	uid := int64(501)
	return CommandSource(Config{Runner: r, Identity: identity(), Host: model.Host{ID: "fixture-host"}, Platform: "darwin", UID: &uid, Now: func() time.Time { return observed }, BootReader: boot, Resolve: func(name string) (collect.Binary, error) {
		return collect.Binary{Path: "/fixture/" + name, ResolvedPath: "/resolved/" + name}, nil
	}})
}
func TestNativeExactCommandsIdentityCWDAndNoEmptySelection(t *testing.T) {
	ps := "123 1 501 Fri Oct  2 12:34:56 2026 ps label\n"
	ls := "p123\nc\nu501\nf4\ntIPv4\nn*:8080\nTST=LISTEN\nf5\ntIPv4\nn*:8080\nTST=LISTEN\n"
	bootCalls := 0
	r := &fakeRunner{results: []collect.CommandResult{success(ps), success(ls), {Stdout: []byte("p123\nfcwd\nn/fixture/project\n"), ExitCode: 1, Code: "command-exit"}, success(ps), success(ps), {ExitCode: 1, Code: "command-exit"}}}
	s := nativeFixture(r, func() (string, error) { bootCalls++; return "11111111-2222-3333-4444-555555555555", nil })
	out := s.Collect(context.Background())
	if out.Availability != model.OK || !out.Complete || len(out.Diagnostics) != 0 || len(out.Listeners) != 1 || out.Listeners[0].ProcessID == nil || *out.Listeners[0].ReportedName != "ps label" || out.Listeners[0].ReportedNameProvenance != "ps-comm-confirmed-identity" || *out.Processes[0].CWD != "/fixture/project" {
		t.Fatalf("%+v", out)
	}
	if out.VerifiedBootID == nil || *out.VerifiedBootID == "11111111-2222-3333-4444-555555555555" {
		t.Fatal("raw boot exposed")
	}
	expected := [][]string{{"-axo", "pid=,ppid=,uid=,lstart=,comm="}, {"-nP", "-iTCP", "-sTCP:LISTEN", "-FpcuftnT"}, {"-nP", "-a", "-p", "123", "-d", "cwd", "-Fpn"}, {"-p", "123", "-o", "pid=,ppid=,uid=,lstart=,comm="}}
	binaryNames := []string{"ps", "lsof", "lsof", "ps"}
	for i, c := range r.commands {
		if !reflect.DeepEqual(c.Args, expected[i]) || c.Binary.Path != "/fixture/"+binaryNames[i] || c.Binary.ResolvedPath != "/resolved/"+binaryNames[i] || c.Timeout != 4*time.Second {
			t.Fatal(c)
		}
	}
	out = s.Collect(context.Background())
	if len(r.commands) != 6 || len(out.Listeners) != 0 || !out.Complete || bootCalls != 1 {
		t.Fatal("empty selection or boot repeat", out, bootCalls)
	}
}
func TestNativeRacesFallbackAndPartial(t *testing.T) {
	ps := "123 1 501 Fri Oct  2 12:34:56 2026 ps label\n"
	ls := "p123\nu501\nf4\ntIPv4\nn*:8080\nTST=LISTEN\n"
	for _, bootOK := range []bool{false, true} {
		r := &fakeRunner{results: []collect.CommandResult{success(ps), success(ls), success(""), success(strings.Replace(ps, "12:34:56", "12:34:57", 1))}}
		out := nativeFixture(r, func() (string, error) {
			if !bootOK {
				return "", errors.New("denied")
			}
			return "11111111-2222-3333-4444-555555555555", nil
		}).Collect(context.Background())
		if !out.Complete || len(out.Listeners) != 1 || out.Listeners[0].ProcessID != nil || out.Listeners[0].ReportedName != nil || out.Processes[0].CWD != nil {
			t.Fatal("race fallback", out)
		}
	}
	r := &fakeRunner{results: []collect.CommandResult{success("malformed\n"), {Stdout: []byte(ls), ExitCode: 1, Code: "command-exit"}}}
	out := nativeFixture(r, func() (string, error) { return "", errors.New("missing") }).Collect(context.Background())
	if out.Availability != model.Partial || out.Complete || len(out.Listeners) != 1 || len(r.commands) != 2 {
		t.Fatal("partial unknown owner", out)
	}
}
func TestBootValidationScopeAndUnsupportedInjection(t *testing.T) {
	for _, v := range []string{"", "00000000-0000-0000-0000-000000000000", "11111111-2222-3333-4444-555555555555\x00", "11111111222233334444555555555555", "z1111111-2222-3333-4444-555555555555"} {
		if _, ok := normalizeBoot(v); ok {
			t.Fatal(v)
		}
	}
	v, ok := normalizeBoot("AAAAAAAA-BBBB-CCCC-DDDD-EEEEEEEEEEEE")
	if !ok || v != "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee" {
		t.Fatal(v)
	}
	bootCalled := false
	s := CommandSource(Config{Platform: "linux", BootReader: func() (string, error) { bootCalled = true; return "", nil }, Resolve: func(string) (collect.Binary, error) { t.Fatal("unsupported resolution"); return collect.Binary{}, nil }})
	s.Collect(context.Background())
	if bootCalled {
		t.Fatal("unsupported boot")
	}
	ps := "1 1 501 Fri Oct  2 12:34:56 2026 x\n"
	collectID := func(boot string) string {
		r := &fakeRunner{results: []collect.CommandResult{success(ps), success("")}}
		out := nativeFixture(r, func() (string, error) {
			if boot == "" {
				return "", errors.New("unavailable")
			}
			return boot, nil
		}).Collect(context.Background())
		return out.Processes[0].ID
	}
	if collectID("") == collectID("") || collectID("11111111-2222-3333-4444-555555555555") == collectID("11111111-2222-3333-4444-555555555556") {
		t.Fatal("scope reuse")
	}
}
func TestNativeFailuresAndMissingBinary(t *testing.T) {
	for _, code := range []string{"command-timeout", "stdout-limit", "command-canceled", "executable-unavailable"} {
		r := &fakeRunner{results: []collect.CommandResult{{ExitCode: -1, Code: code}}}
		out := nativeFixture(r, func() (string, error) { return "", errors.New("missing") }).Collect(context.Background())
		if out.Availability != model.Unavailable || out.Complete {
			t.Fatal(out)
		}
	}
	s := CommandSource(Config{Platform: "darwin", Resolve: func(string) (collect.Binary, error) { return collect.Binary{}, errors.New("missing") }})
	if s.Spec().Disabled != model.Unavailable {
		t.Fatal(s.Spec())
	}
}

func TestNativeListenerNameProvenancePartialCWDAndMalformedStderr(t *testing.T) {
	ps := "123 1 501 Fri Oct  2 12:34:56 2026 unrelated-harness-name\n"
	ls := "p123\nclsof literal\nu501\nf4\ntIPv6\nn[::1]:8080\nTST=LISTEN\n"
	r := &fakeRunner{results: []collect.CommandResult{success(ps), success(ls), {Stdout: []byte("p123\nfcwd\nn/fixture/a\\nb\n"), ExitCode: 1, Code: "command-exit"}, success(ps)}}
	out := nativeFixture(r, func() (string, error) { return "11111111-2222-3333-4444-555555555555", nil }).Collect(context.Background())
	if !out.Complete || *out.Listeners[0].ReportedName != "lsof literal" || out.Listeners[0].ReportedNameProvenance != "lsof-c" || *out.Processes[0].DisplayLabel != "unrelated-harness-name" || out.Processes[0].ExecutablePath != nil || out.Processes[0].CWD != nil || *out.Processes[0].CWDReason != "escaped-path-unverified" {
		t.Fatal(out)
	}
	r = &fakeRunner{results: []collect.CommandResult{success(ps), {Stdout: []byte(ls), Stderr: []byte("synthetic permission warning"), ExitCode: 0}, success(""), success(ps)}}
	out = nativeFixture(r, func() (string, error) { return "11111111-2222-3333-4444-555555555555", nil }).Collect(context.Background())
	if out.Availability != model.Partial || out.Complete || len(out.Listeners) != 1 || out.Processes[0].CWD != nil || *out.Processes[0].CWDReason != "process-gone-or-not-returned" {
		t.Fatal(out)
	}
	for _, d := range out.Diagnostics {
		if strings.Contains(d.Message, "permission warning") {
			t.Fatal("stderr leaked")
		}
	}
}

func TestNativeBootReaderFailuresSingleReadAndStableNamespace(t *testing.T) {
	for _, test := range []struct {
		value string
		err   error
		want  string
	}{{"", errors.New("missing"), "boot-identity-unavailable"}, {"", errors.New("denied"), "boot-identity-unavailable"}, {"", errors.New("arbitrary"), "boot-identity-unavailable"}, {"bad", nil, "boot-identity-invalid"}, {"AAAAAAAA-BBBB-CCCC-DDDD-EEEEEEEEEEEE", nil, ""}} {
		ps := "123 1 501 Fri Oct  2 12:34:56 2026 fixture\n"
		r := &fakeRunner{results: []collect.CommandResult{success(ps), success(""), success(ps), success("")}}
		calls := 0
		s := nativeFixture(r, func() (string, error) { calls++; return test.value, test.err })
		one := s.Collect(context.Background())
		two := s.Collect(context.Background())
		if calls != 1 || one.Processes[0].ID != two.Processes[0].ID || !one.Complete || one.Availability != model.OK {
			t.Fatal(one, two, calls)
		}
		if test.want != "" {
			if one.VerifiedBootID != nil || one.Processes[0].IdentityAuthoritative || len(one.Diagnostics) != 1 || one.Diagnostics[0].Code != test.want {
				t.Fatal(one)
			}
		} else if one.VerifiedBootID == nil || !one.Processes[0].IdentityAuthoritative {
			t.Fatal(one)
		}
	}
}

func TestCWDAuthenticFileSetsAndInvalidFields(t *testing.T) {
	paths, complete := parseCWD([]byte("p123\nfcwd\nn/fixture/project\np124\nfcwd\nn/fixture/other\n"))
	if !complete || len(paths) != 2 || paths[123] != "/fixture/project" || paths[124] != "/fixture/other" {
		t.Fatal(paths, complete)
	}
	for _, data := range []string{"fcwd\nn/fixture/project\n", "p123\nftxt\nn/fixture/project\n", "p123\nn/fixture/project\n", "p123\nfcwd\nn/fixture/project\nn/fixture/other\n"} {
		paths, complete := parseCWD([]byte(data))
		if complete || len(paths) != 0 {
			t.Fatal(data, paths, complete)
		}
	}
}

func TestNativeMetadataSelectionCapAndReasons(t *testing.T) {
	var allPS, selectedPS, listeners, cwd strings.Builder
	for pid := 1; pid <= 257; pid++ {
		row := fmt.Sprintf("%d 1 501 Fri Oct  2 12:34:56 2026 fixture\n", pid)
		allPS.WriteString(row)
		listeners.WriteString(fmt.Sprintf("p%d\ncfixture\nu501\nf4\ntIPv4\nn*:8080\nTST=LISTEN\n", pid))
		if pid <= 256 {
			selectedPS.WriteString(row)
			cwd.WriteString(fmt.Sprintf("p%d\nfcwd\nn/fixture/project\n", pid))
		}
	}
	r := &fakeRunner{results: []collect.CommandResult{success(allPS.String()), success(listeners.String()), success(cwd.String()), success(selectedPS.String())}}
	out := nativeFixture(r, func() (string, error) { return "11111111-2222-3333-4444-555555555555", nil }).Collect(context.Background())
	if out.Availability != model.OK || !out.Complete || len(out.Listeners) != 257 || len(out.Processes) != 257 || len(r.commands) != 4 {
		t.Fatal(out, len(r.commands))
	}
	selected := strings.Split(r.commands[2].Args[3], ",")
	if len(selected) != 256 || selected[0] != "1" || selected[255] != "256" || r.commands[3].Args[1] != r.commands[2].Args[3] {
		t.Fatal(r.commands)
	}
	for _, p := range out.Processes {
		if p.PID == 257 {
			if p.CWD != nil || p.CWDReason == nil || *p.CWDReason != "selected-metadata-limit" {
				t.Fatal(p)
			}
		} else if p.CWD == nil || p.CWDReason != nil {
			t.Fatal(p)
		}
	}
	if out.Listeners[256].ProcessID != nil {
		t.Fatal("capped process owner was confirmed")
	}
	if len(out.Diagnostics) != 1 || out.Diagnostics[0].Code != "selected-metadata-limit" {
		t.Fatal(out.Diagnostics)
	}
	for i, c := range r.commands {
		want := "/fixture/lsof"
		if i == 0 || i == 3 {
			want = "/fixture/ps"
		}
		if c.Binary.Path != want || c.Timeout != 4*time.Second {
			t.Fatal(c)
		}
	}
}

func TestNativeAllGoneAndSubsetIdentityResults(t *testing.T) {
	first := "123 1 501 Fri Oct  2 12:34:56 2026 first\n"
	second := "124 1 501 Fri Oct  2 12:34:56 2026 second\n"
	ls := "p123\nu501\nf4\ntIPv4\nn*:8080\nTST=LISTEN\np124\nu501\nf4\ntIPv4\nn*:8081\nTST=LISTEN\n"
	cwd := "p123\nfcwd\nn/fixture/first\np124\nfcwd\nn/fixture/second\n"
	for _, test := range []struct {
		name      string
		check     collect.CommandResult
		confirmed int
	}{{"all-gone", collect.CommandResult{ExitCode: 1, Code: "command-exit"}, 0}, {"subset", success(second), 1}} {
		t.Run(test.name, func(t *testing.T) {
			r := &fakeRunner{results: []collect.CommandResult{success(first + second), success(ls), success(cwd), test.check}}
			out := nativeFixture(r, func() (string, error) { return "11111111-2222-3333-4444-555555555555", nil }).Collect(context.Background())
			if !out.Complete || out.Availability != model.OK || len(out.Listeners) != 2 {
				t.Fatal(out)
			}
			confirmed := 0
			for _, l := range out.Listeners {
				if l.ProcessID != nil {
					confirmed++
					if l.Port != 8081 || l.ReportedName == nil || *l.ReportedName != "second" {
						t.Fatal(l)
					}
				} else if l.ReportedName != nil || l.ProcessReason == nil || *l.ProcessReason != "identity-unconfirmed" {
					t.Fatal(l)
				}
			}
			if confirmed != test.confirmed {
				t.Fatal(confirmed)
			}
			if out.Processes[0].CWD != nil || out.Processes[0].CWDReason == nil || *out.Processes[0].CWDReason != "identity-unconfirmed" {
				t.Fatal(out.Processes[0])
			}
		})
	}
	r := &fakeRunner{results: []collect.CommandResult{success(first), success(strings.Split(ls, "p124")[0]), {ExitCode: 2, Code: "command-exit"}, success(first)}}
	out := nativeFixture(r, func() (string, error) { return "11111111-2222-3333-4444-555555555555", nil }).Collect(context.Background())
	if !out.Complete || out.Listeners[0].ProcessID == nil || out.Processes[0].CWD != nil || *out.Processes[0].CWDReason != "cwd-unavailable" {
		t.Fatal(out)
	}
}

func TestNativeConfirmedListenerIdentityStableAcrossObservations(t *testing.T) {
	ps := "123 1 501 Fri Oct  2 12:34:56 2026 fixture\n"
	ls := "p123\ncfixture\nu501\nf4\ntIPv4\nn*:8080\nTST=LISTEN\n"
	cwd := "p123\nfcwd\nn/fixture/project\n"
	r := &fakeRunner{results: []collect.CommandResult{success(ps), success(ls), success(cwd), success(ps), success(ps), success(ls), success(cwd), success(ps)}}
	source := nativeFixture(r, func() (string, error) { return "11111111-2222-3333-4444-555555555555", nil }).(*commands)
	clock := observed
	source.config.Now = func() time.Time { return clock }
	one := source.Collect(context.Background())
	clock = clock.Add(5 * time.Second)
	two := source.Collect(context.Background())
	if one.Listeners[0].ID != two.Listeners[0].ID || one.Processes[0].ID != two.Processes[0].ID || !two.Listeners[0].ObservedAt.After(one.Listeners[0].ObservedAt) || len(one.Diagnostics) != 0 || len(two.Diagnostics) != 0 {
		t.Fatal(one, two)
	}
}
