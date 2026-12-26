package adapters

import (
	"context"
	"errors"
	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

var at = time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)

func id() *model.Identity { return model.NewIdentity("fixture-host", [32]byte{1}) }
func command(s string) collect.CommandResult {
	return collect.CommandResult{ExitCode: 0, Stdout: []byte(s)}
}
func TestDDEVExactEnvelopeOutcomes(t *testing.T) {
	valid := `{"level":"info","raw":[{"name":"fixture","approot":"/fixture/project","status":"paused","primary_url":"https://fixture.test","additive":7}]}`
	tests := []struct {
		name, data string
		exit       int
		want       model.Availability
		count      int
	}{
		{"valid", valid, 0, model.OK, 1}, {"empty", `{"level":"info","raw":[]}`, 0, model.OK, 0},
		{"ignored-info", `{"level":"info","msg":"synthetic"}` + "\n" + valid, 0, model.OK, 1},
		{"warning", valid + "\n" + `{"level":"warning","msg":"private synthetic message"}`, 0, model.Partial, 1},
		{"error", `{"level":"error"}` + "\n" + valid, 0, model.Partial, 1},
		{"null", `{"level":"info","raw":null}`, 0, model.Unavailable, 0}, {"missing", `{"level":"info"}`, 0, model.Unavailable, 0},
		{"type", `{"level":"info","raw":{}}`, 0, model.Unavailable, 0}, {"truncated", `{"level":"info","raw":[`, 0, model.Unavailable, 0},
		{"multiple", valid + "\n" + valid, 0, model.Unavailable, 0}, {"non-json", valid + "\nnot JSON", 0, model.Unavailable, 0},
		{"nonzero", valid, 1, model.Unavailable, 0}, {"unknown-state", strings.Replace(valid, `"paused"`, `"future-state"`, 1), 0, model.Partial, 1},
		{"bad-row", `{"level":"info","raw":[{"name":9,"status":"running","approot":"/fixture"},{"name":"fixture","status":"stopped","approot":"/fixture/project"}]}`, 0, model.Partial, 1},
		{"not-info", `{"level":"warning","raw":[]}`, 0, model.Unavailable, 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			r := command(test.data)
			r.ExitCode = test.exit
			out := ParseDDEV(r, id(), at)
			if out.Availability != test.want || len(out.Projects) != test.count || out.Complete != (test.want == model.OK) {
				t.Fatalf("%+v", out)
			}
			for _, d := range out.Diagnostics {
				if strings.Contains(d.Message, "private synthetic") {
					t.Fatal("message leaked")
				}
			}
			if test.name == "unknown-state" && (out.Projects[0].State != "unknown" || out.Projects[0].ReportedState != "future-state") {
				t.Fatal(out.Projects)
			}
		})
	}
	for _, state := range []string{"running", "paused", "stopped"} {
		out := ParseDDEV(command(strings.Replace(valid, "paused", state, 1)), id(), at)
		if out.Projects[0].State != state || out.Projects[0].Locality != "unverified" || len(out.Projects[0].URLs) != 1 {
			t.Fatal(out)
		}
	}
	for _, code := range []string{"command-timeout", "stdout-limit", "executable-unavailable"} {
		r := command(valid)
		r.Code = code
		out := ParseDDEV(r, id(), at)
		if out.Availability != model.Unavailable || len(out.Projects) != 0 {
			t.Fatal(out)
		}
	}
}
func TestSyntheticProjectAndLocalityEvidence(t *testing.T) {
	canonical := func(v string) (string, error) {
		if v == "/fixture/link" {
			return "/fixture/project", nil
		}
		if v == "/fixture/missing" {
			return "", errors.New("missing")
		}
		return v, nil
	}
	for _, test := range []struct {
		root, cwd string
		want      bool
	}{{"/fixture/project", "/fixture/project", true}, {"/fixture/project", "/fixture/project/sub", true}, {"/fixture/project", "/fixture/project-two", false}, {"/fixture/link", "/fixture/project/sub", true}, {"/fixture/project", "/fixture/unrelated", false}, {"/fixture/missing", "/fixture/project", false}, {"/fixture/project", "/fixture/project\\nname", false}} {
		if CanonicalProjectContains(test.root, test.cwd, canonical) != test.want {
			t.Fatal(test)
		}
	}
	for _, test := range []struct {
		endpoint    string
		owned, want bool
	}{{"unix:///fixture/docker.sock", true, true}, {"unix:///fixture/docker.sock", false, false}, {"tcp://fixture:2375", true, false}, {"ssh://fixture", true, false}, {"unix://fixture/socket", true, false}, {"unix:relative", true, false}, {"", true, false}} {
		if SyntheticLocalEndpoint(test.endpoint, test.owned) != test.want {
			t.Fatal(test)
		}
	}
	for _, test := range []struct{ context, host, current, wantContext, wantHost string }{{"remote", "unix:///fixture/local.sock", "local", "default", "unix:///fixture/local.sock"}, {"", "unix:///fixture/local.sock", "local", "default", "unix:///fixture/local.sock"}, {"", "", "local", "local", ""}, {"", "", "", "default", ""}, {"remote", "", "local", "remote", ""}, {"remote", "", "", "remote", ""}, {"remote", "unix:///fixture/local.sock", "", "default", "unix:///fixture/local.sock"}} {
		c, h := SyntheticDockerSelection(test.context, test.host, test.current)
		if c != test.wantContext || h != test.wantHost {
			t.Fatal(test, c, h)
		}
	}
}
func TestServeScopesModesFunnelAndUnknownHandlers(t *testing.T) {
	config := `{"TCP":{"443":{"HTTPS":true},"80":{"HTTP":true}},"Web":{"fixture.ts.net:443":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:8080"},"/files":{"Path":"/fixture/files"},"/unknown":{"Future":"value"}}},"fixture.ts.net:80":{"Handlers":{"/":{"Proxy":"https://127.0.0.1"}}}},"AllowFunnel":{"fixture.ts.net:443":true,"fixture.ts.net:80":false},"Foreground":{"session":{"TCP":{"444":{"HTTPS":true}},"Web":{"foreground.ts.net:444":{"Handlers":{"/":{"Proxy":"8081"}}}},"AllowFunnel":{"foreground.ts.net:444":false}}},"Services":{"svc:fixture":{"TCP":{"445":{"HTTPS":true}},"Web":{"service.ts.net:445":{"Handlers":{"/":{"Proxy":"http://[::1]:8082"}}}}}}}`
	out := ParseServe(command(config), id(), at)
	if out.Availability != model.Partial || out.Complete || len(out.Exposures) != 6 {
		t.Fatalf("%+v", out)
	}
	found := map[string]model.Exposure{}
	for _, e := range out.Exposures {
		found[e.Scope+"/"+e.Mount+"/"+e.Host] = e
	}
	e := found["node///fixture.ts.net"]
	if e.Port != 80 || e.ListenerMode != "http" || e.Funnel == nil || *e.Funnel {
		t.Fatal(e)
	}
	files := found["node//files/fixture.ts.net"]
	if files.TargetType != "path" || !files.Supported || files.Funnel == nil || !*files.Funnel {
		t.Fatal(files)
	}
	fg := found["foreground///foreground.ts.net"]
	svc := found["service///service.ts.net"]
	if !fg.Supported || fg.Funnel == nil || *fg.Funnel || !svc.Supported || svc.Funnel != nil {
		t.Fatal(fg, svc)
	}
	if out.Exposures[0].ObservedAt != at {
		t.Fatal("untrusted source time")
	}
}
func TestServeSuccessfulEmptyAndFailureMatrix(t *testing.T) {
	for _, data := range []string{"null", "{}", `{"TCP":{},"Web":{},"Foreground":{},"Services":{},"AllowFunnel":{}}`} {
		out := ParseServe(command(data), id(), at)
		if out.Availability != model.OK || !out.Complete || len(out.Exposures) != 0 {
			t.Fatal(data, out)
		}
	}
	for _, data := range []string{"", `{"TCP":`, "[]", `{"TCP":[]}`, `{"TCP":{"invalid":{"HTTPS":true}}}`, `{"Web":{"fixture:443":{"Handlers":{"/":{"Proxy":8}}}}}`, `{"AllowFunnel":{"fixture:443":"true"}}`} {
		out := ParseServe(command(data), id(), at)
		if out.Availability != model.Unavailable {
			t.Fatal(data, out)
		}
	}
	for _, data := range []string{`{"Future":{"Routes":[1]}}`, `{"Tun":true}`, `{"TCP":{"443":{"TCPForward":"fixture:80","UnknownTCPField":true}}}`, `{"TCP":{"443":{"HTTPS":true,"HTTP":true}}}`, `{"Web":{"fixture:443":{"Handlers":{"/":{"Text":"synthetic"}}}}}`, `{"TCP":{"443":{"HTTPS":true}}}`, `{"Services":{"svc:fixture":{"AllowFunnel":{"fixture:443":true}}}}`} {
		out := ParseServe(command(data), id(), at)
		if out.Availability != model.Partial || out.Complete || len(out.Exposures) == 0 {
			t.Fatal(data, out)
		}
	}
	for _, r := range []collect.CommandResult{{ExitCode: 1, Stdout: []byte("{}"), Stderr: []byte("daemon stopped")}, {ExitCode: 0, Code: "command-timeout", Stdout: []byte("{}")}, {ExitCode: 0, Code: "stdout-limit", Stdout: []byte("{}")}} {
		out := ParseServe(r, id(), at)
		if out.Availability != model.Unavailable {
			t.Fatal(out)
		}
	}
	for _, test := range []struct{ stderr, code string }{{"Warning: client version 1.102.5-1 != tailscaled server version 1.102.4", "client-daemon-version-mismatch"}, {"synthetic warning", "command-stderr"}} {
		r := command("{}")
		r.Stderr = []byte(test.stderr)
		out := ParseServe(r, id(), at)
		if out.Availability != model.OK || len(out.Diagnostics) != 1 || out.Diagnostics[0].Code != test.code || strings.Contains(out.Diagnostics[0].Message, test.stderr) {
			t.Fatal(out)
		}
	}
}

type injectedRunner struct {
	calls   []collect.Command
	results []collect.CommandResult
}

func (r *injectedRunner) Run(_ context.Context, c collect.Command) collect.CommandResult {
	r.calls = append(r.calls, c)
	if len(r.results) == 0 {
		panic("unexpected command")
	}
	v := r.results[0]
	r.results = r.results[1:]
	return v
}
func TestSourceRegistrationCommandShapeAndVersionCache(t *testing.T) {
	r := &injectedRunner{results: []collect.CommandResult{command("1.102.5\n"), command("{}"), command("null")}}
	resolveNames := []string{}
	sources := Sources(Config{Runner: r, Identity: id(), TailscalePath: "/fixture/tailscale-link", Now: func() time.Time { return at }, Resolve: func(name string) (collect.Binary, error) {
		resolveNames = append(resolveNames, name)
		return collect.Binary{Path: name, ResolvedPath: "/resolved/tailscale"}, nil
	}})
	if len(sources) != 2 || sources[1].Spec().Disabled != model.Unsupported || sources[1].Spec().Reason != "ddev-observer-not-configured" || !reflect.DeepEqual(resolveNames, []string{"/fixture/tailscale-link"}) {
		t.Fatal("disabled registration", resolveNames)
	}
	one := sources[0].Collect(context.Background())
	two := sources[0].Collect(context.Background())
	if len(r.calls) != 3 || !reflect.DeepEqual(r.calls[0].Args, []string{"version"}) || !reflect.DeepEqual(r.calls[1].Args, []string{"serve", "status", "--json"}) || *one.Metadata.Version != "1.102.5" || *two.Metadata.ExecutablePath != "/fixture/tailscale-link" || r.calls[0].Binary.Path != "/fixture/tailscale-link" {
		t.Fatal(r.calls, one, two)
	}
	for _, c := range r.calls {
		if c.Binary.Path != "/fixture/tailscale-link" || c.Binary.ResolvedPath != "/resolved/tailscale" || c.Timeout != 4*time.Second {
			t.Fatal(c)
		}
	}
	missing := Sources(Config{Resolve: func(string) (collect.Binary, error) { return collect.Binary{}, errors.New("missing") }})
	if missing[0].Spec().Disabled != model.Unavailable {
		t.Fatal(missing[0].Spec())
	}
}

func TestTailscaleVersionRetriesAfterCooldownAndCachesOnceResolved(t *testing.T) {
	now := at
	r := &injectedRunner{results: []collect.CommandResult{
		{ExitCode: 1},
		command("{}"),
		command("{}"),
		command("1.102.5\n"),
		command("{}"),
		command("{}"),
	}}
	sources := Sources(Config{
		Runner:        r,
		Identity:      id(),
		TailscalePath: "/fixture/tailscale",
		Now:           func() time.Time { return now },
		Resolve: func(name string) (collect.Binary, error) {
			return collect.Binary{Path: name, ResolvedPath: name}, nil
		},
	})
	hasCode := func(diags []model.Diagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}
	first := sources[0].Collect(context.Background())
	if first.Metadata.Version != nil || !hasCode(first.Diagnostics, "version-unavailable") || len(r.calls) != 2 {
		t.Fatalf("initial failure not recorded: %+v calls=%d", first, len(r.calls))
	}
	// Within cooldown: no retry of `tailscale version`.
	now = now.Add(tailscaleVersionRetryCooldown - time.Second)
	second := sources[0].Collect(context.Background())
	if second.Metadata.Version != nil || !hasCode(second.Diagnostics, "version-unavailable") || len(r.calls) != 3 {
		t.Fatalf("cooldown not respected: %+v calls=%d", second, len(r.calls))
	}
	// After cooldown: retries `tailscale version` and caches resolved version.
	now = now.Add(time.Second)
	third := sources[0].Collect(context.Background())
	if third.Metadata.Version == nil || *third.Metadata.Version != "1.102.5" || hasCode(third.Diagnostics, "version-unavailable") || len(r.calls) != 5 {
		t.Fatalf("version did not recover after cooldown: %+v calls=%d", third, len(r.calls))
	}
	// Once resolved, never retries even well past cooldown.
	now = now.Add(2 * tailscaleVersionRetryCooldown)
	fourth := sources[0].Collect(context.Background())
	if fourth.Metadata.Version == nil || *fourth.Metadata.Version != "1.102.5" || hasCode(fourth.Diagnostics, "version-unavailable") || len(r.calls) != 6 {
		t.Fatalf("resolved version was not cached permanently: %+v calls=%d", fourth, len(r.calls))
	}
}

type blockingVersionRunner struct {
	mu           sync.Mutex
	versionCalls int
	entered      chan struct{}
	release      chan struct{}
}

func (b *blockingVersionRunner) Run(ctx context.Context, c collect.Command) collect.CommandResult {
	if len(c.Args) > 0 && c.Args[0] == "version" {
		b.mu.Lock()
		b.versionCalls++
		call := b.versionCalls
		b.mu.Unlock()
		if call == 1 {
			close(b.entered)
			<-b.release
		}
		return command("1.102.9\n")
	}
	return command("{}")
}

func TestTailscaleVersionPreCanceledNoCooldownAndNoOverlap(t *testing.T) {
	now := at
	runner := &blockingVersionRunner{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	sources := Sources(Config{
		Runner:        runner,
		Identity:      id(),
		TailscalePath: "/fixture/tailscale",
		Now:           func() time.Time { return now },
		Resolve: func(name string) (collect.Binary, error) {
			return collect.Binary{Path: name, ResolvedPath: name}, nil
		},
	})
	ts := sources[0].(*tailscale)

	// A pre-canceled caller must neither run `tailscale version` nor start the cooldown.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if v, diag := ts.resolveVersion(canceled, now); v != nil || diag != "version-unavailable" {
		t.Fatalf("unexpected canceled result: v=%v diag=%q", v, diag)
	}
	runner.mu.Lock()
	callsAfterCancel := runner.versionCalls
	runner.mu.Unlock()
	if callsAfterCancel != 0 || ts.versionTried {
		t.Fatalf("pre-canceled context ran command or started cooldown: calls=%d tried=%v", callsAfterCancel, ts.versionTried)
	}

	// Two overlapping callers must run only one `tailscale version` command.
	res1 := make(chan *string, 1)
	res2 := make(chan *string, 1)
	go func() {
		v, _ := ts.resolveVersion(context.Background(), now)
		res1 <- v
	}()
	<-runner.entered
	go func() {
		v, _ := ts.resolveVersion(context.Background(), now)
		res2 <- v
	}()
	time.Sleep(15 * time.Millisecond)
	close(runner.release)
	v1, v2 := <-res1, <-res2
	if v1 == nil || v2 == nil || *v1 != "1.102.9" || *v2 != "1.102.9" {
		t.Fatalf("overlapping callers did not share resolved version: v1=%v v2=%v", v1, v2)
	}
	runner.mu.Lock()
	totalCalls := runner.versionCalls
	runner.mu.Unlock()
	if totalCalls != 1 {
		t.Fatalf("overlapping callers triggered %d version commands, want 1", totalCalls)
	}
}

func TestServeEmptyHandlerVisibleAndBoundedNestedUnknown(t *testing.T) {
	for _, config := range []string{`{"TCP":{"443":{"HTTPS":true}},"Web":{"fixture:443":{"Handlers":{}}}}`, `{"Services":{"svc:fixture":{"Tun":true}}}`, `{"Foreground":{"session":{"Future":{"route":1}}}}`} {
		out := ParseServe(command(config), id(), at)
		if out.Availability != model.Partial || len(out.Exposures) != 1 || out.Exposures[0].Supported {
			t.Fatal(out)
		}
	}
	config := `{"Future":true}`
	for i := 0; i < 12; i++ {
		config = `{"Foreground":{"session":` + config + `}}`
	}
	out := ParseServe(command(config), id(), at)
	if out.Availability != model.Partial || len(out.Exposures) != 1 || out.Exposures[0].Reason == nil || *out.Exposures[0].Reason != "nesting-limit" {
		t.Fatal(out)
	}
}

func TestServeCanonicalPortKeysAndStableDistinctExposureIDs(t *testing.T) {
	for _, config := range []string{`{"TCP":{"0443":{"HTTPS":true}}}`, `{"TCP":{"+443":{"HTTPS":true}}}`, `{"TCP":{"443":{"HTTPS":true}},"Web":{"fixture:0443":{"Handlers":{"/":{"Proxy":"8080"}}}}}`, `{"AllowFunnel":{"fixture:+443":true}}`} {
		out := ParseServe(command(config), id(), at)
		if out.Availability != model.Unavailable || len(out.Exposures) != 0 {
			t.Fatal(config, out)
		}
	}
	config := `{"TCP":{"443":{"HTTPS":true}},"Web":{"fixture:443":{"Handlers":{"/":{"Proxy":"8080"},"/other":{"Proxy":"8080"}}}},"Foreground":{"session":{"TCP":{"443":{"HTTPS":true}},"Web":{"fixture:443":{"Handlers":{"/":{"Proxy":"8080"}}}}}}}`
	one := ParseServe(command(config), id(), at)
	two := ParseServe(command(config), id(), at.Add(30*time.Second))
	if one.Availability != model.OK || len(one.Exposures) != 3 || len(two.Exposures) != 3 {
		t.Fatal(one, two)
	}
	seen := map[string]bool{}
	for i, e := range one.Exposures {
		if seen[e.ID] || e.ID != two.Exposures[i].ID || !two.Exposures[i].ObservedAt.After(e.ObservedAt) {
			t.Fatal(one, two)
		}
		seen[e.ID] = true
	}
	unknown := ParseServe(command(`{"Services":{"svc:fixture":{"AllowFunnel":{"fixture:443":true},"":{"route":true}}}}`), id(), at)
	if len(unknown.Exposures) != 2 || unknown.Exposures[0].ID == unknown.Exposures[1].ID {
		t.Fatal(unknown)
	}
}

func TestSyntheticUnixEndpointRejectsUserinfoAndOpaqueForms(t *testing.T) {
	for _, endpoint := range []string{"unix://user@/fixture/socket", "unix://user:pass@/fixture/socket", "unix:/fixture/socket", "unix:opaque", "unix:opaque?/fixture/socket"} {
		want := endpoint == "unix:/fixture/socket"
		if SyntheticLocalEndpoint(endpoint, true) != want {
			t.Fatal(endpoint, want)
		}
	}
}

func TestSourcesValidatesBundledTailscalePath(t *testing.T) {
	for _, tc := range []struct {
		name, bundleID string
		wantEnabled    bool
	}{
		{"valid-macsys", "io.tailscale.ipn.macsys", true},
		{"wrong-bundle-id", "com.example.imposter", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := filepath.Join(t.TempDir(), "Tailscale.app", "Contents")
			bin := filepath.Join(app, "MacOS", "Tailscale")
			if err := os.MkdirAll(filepath.Dir(bin), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(bin, []byte("synthetic"), 0755); err != nil {
				t.Fatal(err)
			}
			plist := `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>CFBundleIdentifier</key><string>` + tc.bundleID + `</string></dict></plist>`
			if err := os.WriteFile(filepath.Join(app, "Info.plist"), []byte(plist), 0644); err != nil {
				t.Fatal(err)
			}
			sources := Sources(Config{
				TailscalePath: tailscaleBundledPath,
				Resolve: func(name string) (collect.Binary, error) {
					if name != tailscaleBundledPath {
						return collect.Binary{}, errors.New("unexpected lookup")
					}
					return collect.Binary{Path: name, ResolvedPath: bin}, nil
				},
			})
			spec := sources[0].Spec()
			if enabled := spec.Disabled == ""; enabled != tc.wantEnabled {
				t.Fatalf("enabled=%v want=%v spec=%+v", enabled, tc.wantEnabled, spec)
			}
		})
	}
}
