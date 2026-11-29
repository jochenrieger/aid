package verify

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/api"
	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
)

func synthetic(t *testing.T) (model.Snapshot, collect.Result) {
	t.Helper()
	now := time.Now().UTC()
	start := now.Truncate(time.Second)
	label := "PRIVATE_LABEL"
	cwd := "/PRIVATE_PATH"
	boot := "PRIVATE_BOOT"
	p := model.Process{ID: strings.Repeat("a", 64), SourceID: "native", PID: 1234, UID: 501, PPID: model.Pointer(1), StartTime: &start, DisplayLabel: &label, CWD: &cwd, BootID: &boot, IdentityAuthoritative: true}
	l := model.Listener{ID: strings.Repeat("b", 64), SourceID: "native", ProcessID: &p.ID, ReportedName: &label, Protocol: "tcp", Family: "IPv6", Address: "::1", Port: 4567, ObservedAt: now}
	f := false
	e := model.Exposure{ID: strings.Repeat("c", 64), SourceID: "tailscale", Scope: "node", ScopeID: "PRIVATE_SCOPE", Host: "PRIVATE_HOST", Port: 443, Mount: "/PRIVATE_MOUNT", Target: "http://PRIVATE_TARGET:4567", TargetType: "http", ListenerMode: "https", Funnel: &f, Supported: true}
	s := model.Snapshot{SchemaVersion: model.SchemaVersion, Mode: "live", Generation: 7, Processes: []model.Process{p}, Listeners: []model.Listener{l}, Exposures: []model.Exposure{e}, Sources: []model.SourceState{{ID: "native", Availability: model.OK, Freshness: model.Fresh, Complete: true, ObservationTime: &now, ObservationGeneration: 7, IntervalMillis: 5000}, {ID: "tailscale", Availability: model.OK, Freshness: model.Fresh, Complete: true, ObservationTime: &now, ObservationGeneration: 7, IntervalMillis: 30000}, {ID: "ddev", Availability: model.Unsupported, Diagnostics: []model.Diagnostic{{Code: "disabled-unsafe-side-effects"}}}}}
	r := collect.Result{Availability: model.OK, Complete: true, ObservedAt: now, Processes: []model.Process{p}, Listeners: []model.Listener{l}, Exposures: []model.Exposure{e}}
	r.Processes[0].ID = strings.Repeat("d", 64)
	r.Listeners[0].ProcessID = &r.Processes[0].ID
	r.Listeners[0].ID = strings.Repeat("e", 64)
	r.Exposures[0].ID = strings.Repeat("f", 64)
	r.Processes[0].BootID = model.Pointer("different-opaque-boot")
	return s, r
}
func TestSemanticComparatorAndRedaction(t *testing.T) {
	for _, id := range []string{"native", "tailscale"} {
		s, r := synthetic(t)
		c := compare(s, id, r)
		if !c.check.Verified {
			t.Fatalf("semantic match %s: %+v", id, c.check)
		}
	}
	cases := []struct {
		name, id string
		change   func(*collect.Result)
	}{
		{"pid-reuse", "native", func(r *collect.Result) { x := r.Processes[0].StartTime.Add(time.Second); r.Processes[0].StartTime = &x }},
		{"unknown-start", "native", func(r *collect.Result) { r.Processes[0].StartTime = nil }},
		{"uid", "native", func(r *collect.Result) { r.Processes[0].UID = -2 }},
		{"label", "native", func(r *collect.Result) { r.Processes[0].DisplayLabel = model.Pointer("SECRET_OTHER") }},
		{"cwd", "native", func(r *collect.Result) { r.Processes[0].CWD = nil }},
		{"family", "native", func(r *collect.Result) { r.Listeners[0].Family = "IPv4" }},
		{"address", "native", func(r *collect.Result) { r.Listeners[0].Address = "PRIVATE_OTHER_ADDR" }},
		{"port", "native", func(r *collect.Result) { r.Listeners[0].Port++ }},
		{"owner", "native", func(r *collect.Result) { r.Listeners[0].ProcessID = nil }},
		{"reported-name", "native", func(r *collect.Result) { r.Listeners[0].ReportedName = nil }},
		{"scope", "tailscale", func(r *collect.Result) { r.Exposures[0].ScopeID = "SECRET_SCOPE" }},
		{"host", "tailscale", func(r *collect.Result) { r.Exposures[0].Host = "SECRET_HOST" }},
		{"mount", "tailscale", func(r *collect.Result) { r.Exposures[0].Mount = "SECRET_MOUNT" }},
		{"target", "tailscale", func(r *collect.Result) { r.Exposures[0].Target = "SECRET_TARGET" }},
		{"funnel-unknown", "tailscale", func(r *collect.Result) { r.Exposures[0].Funnel = nil }},
		{"mode", "tailscale", func(r *collect.Result) { r.Exposures[0].ListenerMode = "tcp" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, r := synthetic(t)
			tc.change(&r)
			c := compare(s, tc.id, r)
			if c.check.Verified || c.check.MismatchCount == 0 {
				t.Fatal("missed mutation")
			}
			data, _ := json.Marshal(c.check)
			if strings.Contains(string(data), "PRIVATE") || strings.Contains(string(data), "SECRET") {
				t.Fatal("private report value")
			}
		})
	}
	s, r := synthetic(t)
	s.Sources[0].Availability = model.Partial
	if compare(s, "native", r).check.Verified {
		t.Fatal("partial verified")
	}
	s.Sources[0].Availability = model.OK
	s.Sources[0].Freshness = model.Stale
	if compare(s, "native", r).check.Verified {
		t.Fatal("stale verified")
	}
	s, r = synthetic(t)
	r.ObservedAt = r.ObservedAt.Add(10 * time.Second)
	if compare(s, "native", r).check.Verified {
		t.Fatal("distant sample verified")
	}
	if SafeError(errors.New("SECRET_TOKEN /PRIVATE_PATH")) != "verification-failed" {
		t.Fatal("raw error")
	}
}
func TestReconciliation(t *testing.T) {
	s, r := synthetic(t)
	r.Processes[0].CWD = nil
	first := compare(s, "native", r)
	second := compare(s, "native", r)
	c := reconcile(first, second, s, r)
	if c.check.Verified || c.check.ReconciledChanges != 0 {
		t.Fatal("persistent mismatch dismissed")
	}
	s, r = synthetic(t)
	second = compare(s, "native", r)
	c = reconcile(first, second, s, r)
	if !c.check.Verified || c.check.ReconciledChanges != 1 {
		t.Fatal("resolved mismatch not reconciled")
	}
}
func TestIdentityAndRSSParsers(t *testing.T) {
	raw := " 10 1 501 Thu Oct  1 12:00:00 2026 PRIVATE_LABEL\n11 1 -2 Fri Oct  2 12:00:00 2026\n12 1 501 Sat Oct 10 12:00:00 2026 \n"
	keys, e := parseIdentitySample([]byte(raw))
	if e != nil || len(keys) != 3 {
		t.Fatalf("signed UID or date parsing: %v", e)
	}
	date := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	if !keys[processKey(model.Process{PID: 10, StartTime: &date})] {
		t.Fatal("wrong identity")
	}
	otherUIDStart := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	if !keys[processKey(model.Process{PID: 11, StartTime: &otherUIDStart})] {
		t.Fatal("other UID treated as gone")
	}
	if _, e = parseIdentitySample([]byte("10 1 501 invalid PRIVATE")); e == nil {
		t.Fatal("malformed accepted")
	}
	value, e := parseRSS([]byte(" 2048\n"))
	if e != nil || *value != 2097152 {
		t.Fatal("RSS units")
	}
	for _, raw := range []string{"0", "-2", "1 2", "9223372036854775807", "SECRET"} {
		if _, e = parseRSS([]byte(raw)); e == nil {
			t.Fatal("invalid RSS accepted")
		}
	}
}
func privateConfig(t *testing.T) Config {
	t.Helper()
	dir, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	if e = os.Chmod(dir, 0700); e != nil {
		t.Fatal(e)
	}
	return Config{Live: true, Workload: "idle", StateDirectory: filepath.Join(dir, "owned"), SummaryFile: filepath.Join(dir, "summary.json")}
}
func TestOptInAndIsolation(t *testing.T) {
	c := privateConfig(t)
	d := dependencies{supported: true, app: func(Config) (application, error) { t.Fatal("factory called"); return nil, nil }}
	c.Live = false
	if _, e := run(context.Background(), c, nil, d); SafeError(e) != "live-opt-in-required" {
		t.Fatal(e)
	}
	c.Live = true
	d.supported = false
	if _, e := run(context.Background(), c, nil, d); SafeError(e) != "unsupported-platform" {
		t.Fatal(e)
	}
	if _, e := os.Stat(c.StateDirectory); !os.IsNotExist(e) {
		t.Fatal("state created")
	}
	if e := os.Mkdir(c.StateDirectory, 0700); e != nil {
		t.Fatal(e)
	}
	if validate(c, true) == nil {
		t.Fatal("existing state accepted")
	}
	os.Remove(c.StateDirectory)
	owned, e := createState(c.StateDirectory)
	if e != nil {
		t.Fatal(e)
	}
	moved := c.StateDirectory + "-moved"
	if e = os.Rename(c.StateDirectory, moved); e != nil {
		t.Fatal(e)
	}
	os.Mkdir(c.StateDirectory, 0700)
	if owned.remove() == nil {
		t.Fatal("replacement removed")
	}
	if _, e = os.Stat(c.StateDirectory); e != nil {
		t.Fatal("replacement lost")
	}
}

func TestPrivatePathsAndSummaryProtection(t *testing.T) {
	c := privateConfig(t)
	if e := os.WriteFile(c.SummaryFile, []byte("owned-by-caller"), 0600); e != nil {
		t.Fatal(e)
	}
	if validate(c, true) == nil {
		t.Fatal("existing output accepted")
	}
	if writeSummary(c.SummaryFile, baseReport("idle")) == nil {
		t.Fatal("existing output overwritten")
	}
	data, _ := os.ReadFile(c.SummaryFile)
	if string(data) != "owned-by-caller" {
		t.Fatal("output damaged")
	}
	os.Remove(c.SummaryFile)
	parent := filepath.Dir(c.StateDirectory)
	if e := os.Chmod(parent, 0755); e != nil {
		t.Fatal(e)
	}
	if validate(c, true) == nil {
		t.Fatal("public parent accepted")
	}
	os.Chmod(parent, 0700)
	link := parent + "-link"
	if e := os.Symlink(parent, link); e != nil {
		t.Fatal(e)
	}
	defer os.Remove(link)
	c.StateDirectory = filepath.Join(link, "fresh")
	if validate(c, true) == nil {
		t.Fatal("symlink parent accepted")
	}
}

func TestFailedStartupAndPreCanceledRun(t *testing.T) {
	c := privateConfig(t)
	d := dependencies{supported: true, app: func(Config) (application, error) { return nil, errors.New("SECRET_TOKEN") }, stop: time.Second}
	report, e := run(context.Background(), c, nil, d)
	if SafeError(e) != "application-create-failed" || !report.Cleanup.StateRemoved || report.FailureCode != "application-create-failed" {
		t.Fatal("startup cleanup")
	}
	c = privateConfig(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	d.app = func(Config) (application, error) { t.Fatal("canceled factory called"); return nil, nil }
	if _, e = run(ctx, c, nil, d); !errors.Is(e, context.Canceled) {
		t.Fatal("pre-cancel ignored")
	}
	if _, e = os.Stat(c.StateDirectory); !os.IsNotExist(e) {
		t.Fatal("pre-cancel state created")
	}
}

func TestMismatchBoundsAndMissingCadence(t *testing.T) {
	s, r := synthetic(t)
	for range 70 {
		s.Processes = append(s.Processes, s.Processes[0])
	}
	c := compare(s, "native", r)
	if c.check.MismatchCount != 70 || len(c.check.Mismatches) != 64 {
		t.Fatal("report bound")
	}
	s, r = synthetic(t)
	s.Sources[0].IntervalMillis = 1
	if compare(s, "native", r).check.Verified {
		t.Fatal("wrong interval verified")
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestOwnedTokenClient(t *testing.T) {
	dir, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	token := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	filename := filepath.Join(dir, "auth.token")
	if e = os.WriteFile(filename, []byte(token+"\n"), 0600); e != nil {
		t.Fatal(e)
	}
	c, e := newClient("http://127.0.0.1:8765", filename, dir)
	if e != nil {
		t.Fatal(e)
	}
	defer c.close()
	if c.transport.Proxy != nil {
		t.Fatal("proxy enabled")
	}
	s, _ := synthetic(t)
	body, _ := json.Marshal(s)
	c.http.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			t.Fatal("missing inprocess auth")
		}
		if strings.Contains(r.URL.String(), token) {
			t.Fatal("token URL")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(body)), Header: make(http.Header)}, nil
	})
	if _, e = c.snapshot(context.Background()); e != nil {
		t.Fatal(e)
	}
	c.http.Transport = transportFunc(func(r *http.Request) (*http.Response, error) { return nil, errors.New("SECRET_STDERR_TOKEN") })
	if _, e = c.snapshot(context.Background()); SafeError(e) != "api-request-failed" {
		t.Fatal("error leaked")
	}
	for _, url := range []string{"http://localhost:8765", "http://127.0.0.1:8765?token=SECRET", "https://127.0.0.1:8765"} {
		if _, e = newClient(url, filename, dir); e == nil {
			t.Fatal("invalid endpoint accepted")
		}
	}
	if e = c.http.CheckRedirect(nil, nil); SafeError(e) != "redirect-rejected" {
		t.Fatal("redirect allowed")
	}
}

type fakeApp struct {
	closed     bool
	stats      api.Metrics
	metricRead func() api.Metrics
	url, token string
}

func (a *fakeApp) run(c context.Context) error { <-c.Done(); return nil }
func (a *fakeApp) close()                      { a.closed = true }
func (a *fakeApp) endpoint() string {
	if a.url != "" {
		return a.url
	}
	return "unused"
}
func (a *fakeApp) tokenFile() string {
	if a.token != "" {
		return a.token
	}
	return "unused"
}
func (a *fakeApp) metrics() api.Metrics {
	if a.metricRead != nil {
		return a.metricRead()
	}
	return a.stats
}
func (a *fakeApp) initial() model.Snapshot {
	return model.Snapshot{Sources: []model.SourceState{{Availability: model.Initializing}}}
}

type fakeClient struct {
	read         func() (model.Snapshot, error)
	contextRead  func(context.Context) (model.Snapshot, error)
	delay        time.Duration
	mu           sync.Mutex
	active, peak int
	closed       bool
}

func (c *fakeClient) snapshot(ctx context.Context) (model.Snapshot, error) {
	if c.contextRead != nil {
		return c.contextRead(ctx)
	}
	return c.read()
}
func (c *fakeClient) public(context.Context, string) error { return nil }
func (c *fakeClient) load(ctx context.Context) error {
	c.mu.Lock()
	c.active++
	if c.active > c.peak {
		c.peak = c.active
	}
	c.mu.Unlock()
	defer func() { c.mu.Lock(); c.active--; c.mu.Unlock() }()
	return wait(ctx, c.delay)
}
func (c *fakeClient) close() { c.closed = true }

type fakeRefs struct {
	result  collect.Result
	reads   []string
	results []collect.Result
	probe   func([]difference) (map[string]bool, error)
}

func (r *fakeRefs) read(_ context.Context, id string) collect.Result {
	r.reads = append(r.reads, id)
	if len(r.results) > 0 {
		index := len(r.reads) - 1
		if index >= len(r.results) {
			index = len(r.results) - 1
		}
		return r.results[index]
	}
	return r.result
}
func (r *fakeRefs) gone(_ context.Context, diffs []difference) (map[string]bool, error) {
	if r.probe != nil {
		return r.probe(diffs)
	}
	return map[string]bool{}, nil
}
func (r *fakeRefs) metrics() collect.RunnerMetrics { return collect.RunnerMetrics{} }

type fakeRSS struct{}

func (fakeRSS) sample(context.Context) (*int64, error) { return model.Pointer(int64(32_000_000)), nil }
func (fakeRSS) metrics() collect.RunnerMetrics         { return collect.RunnerMetrics{} }

type fakeListener struct{ closed bool }

func (l *fakeListener) Accept() (net.Conn, error) { return nil, errors.New("unused") }
func (l *fakeListener) Close() error              { l.closed = true; return nil }
func (l *fakeListener) Addr() net.Addr            { return &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 4567} }
func TestFullSyntheticLifecycle(t *testing.T) {
	c := privateConfig(t)
	d, a, client, refs, listener := syntheticDependencies(t)
	var out bytes.Buffer
	report, e := run(context.Background(), c, &out, d)
	if e != nil {
		t.Fatal(e)
	}
	if report.Verdict != "native-tailscale-verified-ddev-unmet" || !report.Cleanup.StateRemoved || !a.closed || !client.closed || !listener.closed {
		t.Fatalf("lifecycle %+v", report)
	}
	for _, id := range refs.reads {
		if id == "ddev" {
			t.Fatal("DDEV read")
		}
	}
	if _, e = os.Stat(c.StateDirectory); !os.IsNotExist(e) {
		t.Fatal("state remains")
	}
	data, e := os.ReadFile(c.SummaryFile)
	if e != nil {
		t.Fatal(e)
	}
	for _, marker := range []string{"PRIVATE", "SECRET", "auth.token"} {
		if bytes.Contains(data, []byte(marker)) || strings.Contains(out.String(), marker) {
			t.Fatal("private output")
		}
	}
}
func syntheticDependencies(t *testing.T) (dependencies, *fakeApp, *fakeClient, *fakeRefs, *fakeListener) {
	s, r := synthetic(t)
	a := &fakeApp{}
	refs := &fakeRefs{result: r}
	listener := &fakeListener{}
	reads := 0
	client := &fakeClient{read: func() (model.Snapshot, error) {
		reads++
		now := time.Now().UTC()
		s.Sources[0].ObservationTime = &now
		s.Sources[1].ObservationTime = &now
		s.Generation++
		if reads >= 6 && !listener.closed {
			s.Processes[0].PID = os.Getpid()
			s.Listeners[0].Address = "127.0.0.1"
			s.Listeners[0].Family = "IPv4"
			s.Listeners[0].ObservedAt = now
		}
		if listener.closed {
			s.Listeners = nil
		}
		return s, nil
	}}
	d := dependencies{supported: true, app: func(Config) (application, error) { return a, nil }, client: func(application, string) (apiClient, error) { return client, nil }, references: func(model.Host, string) (references, error) { return refs, nil }, listen: func() (net.Listener, error) { return listener, nil }, poll: time.Millisecond, ready: time.Second, next: time.Second, listener: time.Second, stop: time.Second}
	return d, a, client, refs, listener
}
func TestRetainedHistoryIsExplicitAndReported(t *testing.T) {
	// Only Config.History decides; the environment switch of the first cut is
	// gone. The application reads an empty value as on, so off is always stated.
	t.Setenv("AID_VERIFY_HISTORY", "on")
	c := privateConfig(t)
	if got := applicationConfig(c); got.History != "off" || got.StateDirectory != c.StateDirectory || got.Port != 0 || got.Assets == nil {
		t.Fatal("the helper's default application configuration", got.History)
	}
	c.History = true
	if got := applicationConfig(c).History; got != "on" {
		t.Fatal("history was not passed to the application", got)
	}
	for _, history := range []bool{false, true} {
		c = privateConfig(t)
		c.History = history
		d, _, _, _, _ := syntheticDependencies(t)
		factory := d.app
		var started *Config
		d.app = func(c Config) (application, error) { started = &c; return factory(c) }
		report, e := run(context.Background(), c, nil, d)
		if e != nil || started == nil || started.History != history || report.RetainedHistory != history {
			t.Fatal("history setting of the run", history, e)
		}
		data, e := os.ReadFile(c.SummaryFile)
		if e != nil {
			t.Fatal(e)
		}
		var summary map[string]any
		if json.Unmarshal(data, &summary) != nil || summary["retainedHistory"] != any(history) {
			t.Fatal("history setting of the summary", history, summary["retainedHistory"])
		}
	}
	// A run that never starts the application states the setting as well.
	c = privateConfig(t)
	c.History = true
	d := dependencies{supported: true, app: func(Config) (application, error) { return nil, errors.New("synthetic") }, stop: time.Second}
	report, e := run(context.Background(), c, nil, d)
	if SafeError(e) != "application-create-failed" || !report.RetainedHistory {
		t.Fatal("a failed start lost the history setting", e)
	}
	var decoded Report
	if data, e := os.ReadFile(c.SummaryFile); e != nil || json.Unmarshal(data, &decoded) != nil || !decoded.RetainedHistory || decoded.FailureCode != "application-create-failed" {
		t.Fatal("the summary of a failed start lost the history setting")
	}
}
func TestCancellationCleanup(t *testing.T) {
	c := privateConfig(t)
	a := &fakeApp{}
	ctx, cancel := context.WithCancel(context.Background())
	client := &fakeClient{read: func() (model.Snapshot, error) { cancel(); return model.Snapshot{}, context.Canceled }}
	d := dependencies{supported: true, app: func(Config) (application, error) { return a, nil }, client: func(application, string) (apiClient, error) { return client, nil }, stop: time.Second, ready: time.Second, poll: time.Millisecond}
	report, e := run(ctx, c, nil, d)
	if e == nil || !report.Cleanup.ApplicationStopped || !report.Cleanup.StateRemoved || !a.closed || report.FailureCode != "verification-canceled" {
		t.Fatal("cancel cleanup failed")
	}
}
func TestListenerRequiresFreshPostCloseObservation(t *testing.T) {
	s, _ := synthetic(t)
	s.Processes[0].PID = os.Getpid()
	s.Listeners[0].Family = "IPv4"
	s.Listeners[0].Address = "127.0.0.1"
	l := &fakeListener{}
	client := &fakeClient{read: func() (model.Snapshot, error) {
		now := time.Now().UTC()
		if !l.closed {
			s.Listeners[0].ObservedAt = now
		} else {
			s.Listeners = nil
			s.Sources[0].Freshness = model.Stale
		}
		return s, nil
	}}
	check, e := measureListener(context.Background(), client, dependencies{listen: func() (net.Listener, error) { return l, nil }, poll: time.Millisecond, listener: 10 * time.Millisecond})
	if e == nil || check.Passed || !l.closed {
		t.Fatal("stale removal accepted")
	}
}
func TestResourceTrialSyntheticRateAndCancellation(t *testing.T) {
	a := healthyMetricApp()
	client := &fakeClient{delay: time.Millisecond}
	timing := timing{warmup: time.Millisecond, idle: 20 * time.Millisecond, load: 300 * time.Millisecond, rate: 50 * time.Millisecond, sample: 20 * time.Millisecond, progress: 50 * time.Millisecond}
	var out bytes.Buffer
	trial, e := resourceTrial(context.Background(), a, client, fakeRSS{}, timing, &progress{writer: &out})
	if e != nil || trial.Load.API.Requests == 0 || trial.Load.API.Requests+trial.Load.API.MissedSlots > 24 || trial.Load.API.Errors != 0 || !trial.Idle.CPUBudgetMet || !trial.Idle.SourceRunsSuccessful || !trial.Load.SourceRunsSuccessful {
		t.Fatalf("trial %+v %v", trial, e)
	}
	if trial.Idle.API.Requests != 0 || trial.Load.ExpectedRequests != 24 {
		t.Fatal("wrong rate")
	}
	slow := &fakeClient{delay: 130 * time.Millisecond}
	phase, e := measurePhase(context.Background(), a, slow, fakeRSS{}, 300*time.Millisecond, 4, timing, &progress{}, "load")
	if e != nil || phase.API.MissedSlots == 0 || phase.API.Requests >= 24 || slow.active != 0 {
		t.Fatal("catch-up or teardown failure")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	before := time.Now()
	_, e = measurePhase(ctx, a, client, fakeRSS{}, time.Hour, 4, timing, &progress{}, "load")
	if e == nil || time.Since(before) > time.Second || client.active != 0 {
		t.Fatal("cancel leak")
	}
	a = healthyMetricApp()
	original := a.metricRead
	a.metricRead = func() api.Metrics { m := original(); m.Scheduler.PeakActive = 4; return m }
	phase, e = measurePhase(context.Background(), a, client, fakeRSS{}, 10*time.Millisecond, 0, timing, &progress{}, "idle")
	if e != nil || phase.SchedulerBounded {
		t.Fatal("overlap missed")
	}
}

func healthyMetricApp() *fakeApp {
	var calls uint64
	return &fakeApp{metricRead: func() api.Metrics {
		calls++
		return api.Metrics{Parent: collect.ParentMetrics{PeakRSSUnit: "bytes"}, Scheduler: collect.SchedulerMetrics{Sources: map[string]collect.SourceMetrics{"native": {Runs: calls, PeakActive: 1}, "tailscale": {Runs: calls, PeakActive: 1}}}}
	}}
}

func TestCheckSourceChurnSafety(t *testing.T) {
	for _, name := range []string{"reference-departed", "new-cached-departed", "alive", "probe-error", "persistent-cached", "persistent-reference", "skipped-retry", "skipped-reference-retry", "field-mismatch", "duplicate-identity", "poll-error", "retry-resolved"} {
		t.Run(name, func(t *testing.T) {
			base, reference := synthetic(t)
			base.Listeners = nil
			reference.Listeners = nil
			base.Exposures = nil
			reference.Exposures = nil
			empty := reference
			empty.Processes = nil
			first, second := base, base
			first.Processes = append([]model.Process(nil), base.Processes...)
			second.Processes = append([]model.Process(nil), base.Processes...)
			second.Sources = append([]model.SourceState(nil), base.Sources...)
			second.Sources[0].ObservationGeneration++
			one, two := reference, reference
			expectedVerified := false
			expectedAttempts := 2
			expectedMismatch := 1
			probeCalled := false
			switch name {
			case "reference-departed", "alive", "probe-error", "duplicate-identity", "poll-error", "persistent-reference", "skipped-reference-retry":
				first.Processes = nil
				second.Processes = nil
			case "new-cached-departed":
				first.Processes = nil
				two = empty
				expectedVerified = true
				expectedMismatch = 0
			case "persistent-cached":
				one = empty
				two = empty
			case "skipped-retry":
				one = empty
				two = empty
				second.Sources[0].ObservationGeneration = first.Sources[0].ObservationGeneration
				expectedAttempts = 1
			case "field-mismatch":
				one.Processes = append([]model.Process(nil), reference.Processes...)
				one.Processes[0].CWD = nil
				two = one
			case "retry-resolved":
				one.Processes = append([]model.Process(nil), reference.Processes...)
				one.Processes[0].CWD = nil
				expectedVerified = true
				expectedMismatch = 0
			}
			if name == "reference-departed" {
				expectedVerified = true
				expectedMismatch = 0
			}
			if name == "reference-departed" || name == "alive" || name == "probe-error" || name == "duplicate-identity" {
				one.Processes = append([]model.Process(nil), reference.Processes...)
				one.Processes[0].PID++
			}
			if name == "skipped-reference-retry" {
				second.Sources[0].ObservationGeneration = first.Sources[0].ObservationGeneration
				expectedAttempts = 1
			}
			if name == "probe-error" {
				expectedMismatch = 2
			}
			if name == "duplicate-identity" {
				one.Processes = append(one.Processes, one.Processes[0])
				two.Processes = append(append([]model.Process(nil), reference.Processes...), reference.Processes[0])
			}
			refs := &fakeRefs{results: []collect.Result{one, two}, probe: func(diffs []difference) (map[string]bool, error) {
				probeCalled = true
				gone := map[string]bool{}
				for _, diff := range diffs {
					if diff.report.Category != "cached-only" && diff.report.Category != "reference-only" {
						t.Fatal("ineligible probe category")
					}
					gone[diff.key] = true
				}
				if name == "alive" {
					return map[string]bool{}, nil
				}
				if name == "probe-error" {
					return nil, failure("identity-probe-unavailable")
				}
				return gone, nil
			}}
			reads := 0
			client := &fakeClient{read: func() (model.Snapshot, error) {
				reads++
				if name == "poll-error" && reads == 3 {
					return model.Snapshot{}, failure("api-request-failed")
				}
				if reads <= 2 {
					return first, nil
				}
				return second, nil
			}}
			check, e := checkSource(context.Background(), client, refs, "native", dependencies{poll: time.Millisecond, next: 15 * time.Millisecond})
			if name == "poll-error" {
				if SafeError(e) != "api-request-failed" || probeCalled {
					t.Fatal("poll error lost")
				}
				return
			}
			if e != nil || check.Verified != expectedVerified || check.Attempts != expectedAttempts || check.MismatchCount != expectedMismatch {
				t.Fatalf("check %+v error %v", check, e)
			}
			if name == "persistent-cached" || name == "skipped-retry" || name == "persistent-reference" || name == "skipped-reference-retry" || name == "field-mismatch" || name == "retry-resolved" {
				if probeCalled {
					t.Fatal("unsafe/unnecessary probe")
				}
			} else if !probeCalled {
				t.Fatal("dismissal path untested")
			}
			if name == "duplicate-identity" && check.Mismatches[0].Category != "duplicate-identity" {
				t.Fatal("duplicate erased with same key")
			}
			if expectedVerified && check.ReconciledChanges == 0 {
				t.Fatal("churn not recorded")
			}
			if name == "probe-error" && check.Mismatches[0].Category != "identity-probe-unavailable" {
				t.Fatal("probe failure not diagnosed")
			}
		})
	}
}

func TestCheckSourceErrorContractAndEmptyKeyReconciliation(t *testing.T) {
	for _, after := range []bool{false, true} {
		reads := 0
		refs := &fakeRefs{}
		client := &fakeClient{read: func() (model.Snapshot, error) {
			reads++
			if !after || reads == 2 {
				return model.Snapshot{}, failure("api-request-failed")
			}
			s, _ := synthetic(t)
			return s, nil
		}}
		check, e := checkSource(context.Background(), client, refs, "native", dependencies{})
		if e == nil || check.SourceID != "native" || check.Mismatches == nil || check.Verified {
			t.Fatal("failed check contract")
		}
	}
	s, r := synthetic(t)
	s.Sources[0].IntervalMillis = 1
	first := compare(s, "native", r)
	second := compare(s, "native", r)
	result := reconcile(first, second, s, r)
	if result.check.ReconciledChanges != 0 {
		t.Fatal("source mismatch counted as churn")
	}
}

func TestSourceCadenceAndSuccessBounds(t *testing.T) {
	for _, name := range []string{"healthy", "tick-jitter", "zero", "all-failed", "one-failed", "too-slow", "too-fast", "tail-excluded", "still-in-flight", "boundary-completed"} {
		t.Run(name, func(t *testing.T) {
			before := collect.SchedulerMetrics{Sources: map[string]collect.SourceMetrics{}}
			after := collect.SchedulerMetrics{PeakActive: 2, Sources: map[string]collect.SourceMetrics{"native": {Runs: 120, PeakActive: 1}, "tailscale": {Runs: 20, PeakActive: 1}}}
			native, tail := after.Sources["native"], after.Sources["tailscale"]
			switch name {
			case "zero":
				native.Runs = 0
				tail.Runs = 0
			case "all-failed":
				native.Failures = 120
				tail.Failures = 20
			case "one-failed":
				native.Failures = 1
			case "too-slow":
				native.Runs = 113
			case "tick-jitter":
				native.Runs = 115
				tail.Runs = 19
			case "too-fast":
				native.Runs = 123
			case "tail-excluded":
				tail.Runs = 0
			case "still-in-flight":
				native.Active = 120
				after.PeakActive = 120
				native.PeakActive = 120
			case "boundary-completed":
				before.Sources["native"] = collect.SourceMetrics{Active: 1}
			}
			after.Sources["native"] = native
			after.Sources["tailscale"] = tail
			phase := Phase{InstrumentationAvailable: true, CPUBudgetMet: true, RSSBudgetMet: true}
			phase.sourceCosts(before, after, 600*time.Second)
			trial := Trial{Idle: phase, Load: phase}
			trial.assess()
			want := "trial-measured-collection-not-representative"
			if name == "healthy" || name == "tick-jitter" || name == "boundary-completed" {
				want = "trial-measured-budget-met"
			}
			if trial.Verdict != want {
				t.Fatalf("%s: %+v", trial.Verdict, phase)
			}
			if phase.Sources[0].MinimumRuns != 114 || phase.Sources[1].MinimumRuns != 18 || phase.Sources[0].MaximumRuns != 122 || phase.Sources[1].MaximumRuns != 22 {
				t.Fatal("incorrect cadence bounds")
			}
			if name == "boundary-completed" && phase.Sources[0].CompletedRuns != 121 {
				t.Fatal("completion across boundary omitted")
			}
		})
	}
}

type configurableRSS struct {
	value      *int64
	err        error
	metricRead func() collect.RunnerMetrics
}

func (s configurableRSS) sample(context.Context) (*int64, error) { return s.value, s.err }
func (s configurableRSS) metrics() collect.RunnerMetrics {
	if s.metricRead != nil {
		return s.metricRead()
	}
	return collect.RunnerMetrics{}
}
func TestTrialInstrumentationAndProductBudgetVerdicts(t *testing.T) {
	timing := timing{rate: 50 * time.Millisecond, sample: 10 * time.Millisecond, progress: time.Second}
	for _, name := range []string{"rss-child-cost", "product-cpu", "product-rss", "rss-missing", "rss-error", "rusage-unavailable"} {
		t.Run(name, func(t *testing.T) {
			app := healthyMetricApp()
			rss := configurableRSS{value: model.Pointer(int64(32_000_000))}
			if name == "rss-child-cost" {
				calls := 0
				rss.metricRead = func() collect.RunnerMetrics {
					calls++
					if calls == 1 {
						return collect.RunnerMetrics{}
					}
					return collect.RunnerMetrics{UserCPU: time.Second}
				}
			}
			if name == "product-cpu" {
				original := app.metricRead
				calls := 0
				app.metricRead = func() api.Metrics {
					calls++
					m := original()
					if calls > 1 {
						m.Parent.UserCPU = time.Second
					}
					return m
				}
			}
			if name == "product-rss" {
				rss.value = model.Pointer(int64(100_000_000))
			}
			if name == "rss-missing" {
				rss.value = nil
			}
			if name == "rss-error" {
				rss.err = errors.New("PRIVATE_ERROR")
			}
			if name == "rusage-unavailable" {
				original := app.metricRead
				app.metricRead = func() api.Metrics { m := original(); m.Parent.PeakRSSUnit = "unavailable"; return m }
			}
			phase, e := measurePhase(context.Background(), app, &fakeClient{}, rss, 20*time.Millisecond, 0, timing, &progress{}, "idle")
			if e != nil {
				t.Fatal(e)
			}
			trial := Trial{Idle: phase, Load: phase}
			trial.assess()
			want := "trial-measured-budget-met"
			if name == "product-cpu" || name == "product-rss" {
				want = "trial-measured-budget-missed"
			}
			if name == "rss-missing" || name == "rss-error" || name == "rusage-unavailable" {
				want = "trial-measured-instrumentation-unavailable"
			}
			if trial.Verdict != want {
				t.Fatalf("%s: %+v", trial.Verdict, phase)
			}
			if name == "rss-child-cost" && (!phase.CPUBudgetMet || phase.CPUPercentIncludingRSSChildren <= 1) {
				t.Fatal("instrumentation cost became product failure")
			}
		})
	}
}

func TestListenerTimestampsStayDistinctAndMatchDurations(t *testing.T) {
	s, _ := synthetic(t)
	s.Processes[0].PID = os.Getpid()
	s.Listeners[0].Family = "IPv4"
	s.Listeners[0].Address = "127.0.0.1"
	open := s.Listeners
	l := &fakeListener{}
	client := &fakeClient{read: func() (model.Snapshot, error) {
		// Keep addition, close and removal on distinct clock readings.
		time.Sleep(3 * time.Millisecond)
		now := time.Now().UTC()
		if !l.closed {
			open[0].ObservedAt = now
			s.Listeners = open
		} else {
			s.Listeners = nil
			s.Sources[0].ObservationTime = &now
		}
		return s, nil
	}}
	check, e := measureListener(context.Background(), client, dependencies{listen: func() (net.Listener, error) { return l, nil }, poll: time.Millisecond, listener: time.Second})
	if e != nil || !check.Passed || !l.closed {
		t.Fatal("synthetic listener add/remove not accepted")
	}
	if check.FirstAddedAt == check.FirstRemovedAt || check.BoundAt.After(*check.FirstAddedAt) || check.FirstAddedAt.After(*check.ClosedAt) || !check.FirstRemovedAt.After(*check.ClosedAt) {
		t.Fatal("listener chronology: addition must precede close, removal must follow it")
	}
}

func TestListenerBudgetUsesMonotonicIntervals(t *testing.T) {
	// wallSteps and monoSteps are consumed in call order: bound, added, closed, removed.
	measure := func(wallSteps, monoSteps []time.Duration) (ListenerCheck, error) {
		s, _ := synthetic(t)
		s.Processes[0].PID = os.Getpid()
		s.Listeners[0].Family = "IPv4"
		s.Listeners[0].Address = "127.0.0.1"
		open := s.Listeners
		base := time.Now().UTC().Add(-time.Hour)
		l := &fakeListener{}
		client := &fakeClient{read: func() (model.Snapshot, error) {
			// Observations lie after every synthetic instant of this check.
			now := time.Now().UTC()
			if !l.closed {
				open[0].ObservedAt = now
				s.Listeners = open
			} else {
				s.Listeners = nil
				s.Sources[0].ObservationTime = &now
			}
			return s, nil
		}}
		wallCalls, monoCalls := 0, 0
		d := dependencies{listen: func() (net.Listener, error) { return l, nil }, poll: time.Millisecond, listener: time.Second,
			wall: func() time.Time { wallCalls++; return base.Add(wallSteps[wallCalls-1]) },
			mono: func() time.Duration { monoCalls++; return monoSteps[monoCalls-1] }}
		return measureListener(context.Background(), client, d)
	}
	steady := []time.Duration{0, 4 * time.Second, 5 * time.Second, 9 * time.Second}
	check, e := measure(steady, steady)
	if e != nil || !check.Passed || check.AddMillis != 4000 || check.RemoveMillis != 4000 {
		t.Fatal("agreeing clocks inside the budget must pass")
	}
	if check.FirstAddedAt.Sub(*check.BoundAt) != 4*time.Second || check.ClosedAt.Sub(*check.BoundAt) != 5*time.Second || check.FirstRemovedAt.Sub(*check.ClosedAt) != 4*time.Second {
		t.Fatal("reported instants do not match the reported durations")
	}
	slow := []time.Duration{0, 11 * time.Second, 12 * time.Second, 14 * time.Second}
	if check, e := measure(slow, slow); e != nil || check.Passed || check.AddMillis != 11000 {
		t.Fatal("a monotonic miss must fail the budget without an error")
	}
	// The wall clock steps back 6 s during a 15 s addition: 9 s by wall time.
	back := []time.Duration{0, 9 * time.Second, 10 * time.Second, 12 * time.Second}
	real := []time.Duration{0, 15 * time.Second, 16 * time.Second, 18 * time.Second}
	check, e = measure(back, real)
	if SafeError(e) != "clock-discontinuity" || check.Passed || check.AddMillis != 15000 || check.FirstAddedAt.Sub(*check.BoundAt) != 15*time.Second {
		t.Fatal("a wall-clock step must not turn a missed budget into a pass")
	}
	// A forward step during removal must not be reported as a measured miss.
	forward := []time.Duration{0, 4 * time.Second, 5 * time.Second, 20 * time.Second}
	if check, e := measure(forward, steady); SafeError(e) != "clock-discontinuity" || check.Passed || check.RemoveMillis != 4000 {
		t.Fatal("a forward wall-clock step must leave the run incomplete")
	}
	// A step while the listener closes leaves both measured intervals at 4 s
	// but would report a close before the bind.
	closing := []time.Duration{0, 4 * time.Second, -2 * time.Second, 2 * time.Second}
	between := []time.Duration{0, 4 * time.Second, 4 * time.Second, 8 * time.Second}
	if check, e := measure(closing, between); SafeError(e) != "clock-discontinuity" || check.Passed {
		t.Fatal("a wall-clock step between addition and close must leave the run incomplete")
	}
	// Two opposing steps stay within tolerance of the bind but not of each other.
	opposing := []time.Duration{0, 6 * time.Second, 2 * time.Second, 6 * time.Second}
	check, e = measure(opposing, between)
	if SafeError(e) != "clock-discontinuity" || check.Passed {
		t.Fatal("opposing wall-clock steps must leave the run incomplete")
	}
	if check.BoundAt.After(*check.FirstAddedAt) || check.FirstAddedAt.After(*check.ClosedAt) || check.ClosedAt.After(*check.FirstRemovedAt) {
		t.Fatal("reported instants must stay ordered whatever the wall clock does")
	}
	// Disagreement inside the tolerance is ordinary scheduling noise.
	jitter := []time.Duration{0, 4*time.Second + 1500*time.Millisecond, 5 * time.Second, 9*time.Second - 1500*time.Millisecond}
	check, e = measure(jitter, steady)
	if e != nil || !check.Passed || check.FirstAddedAt.Sub(*check.BoundAt) != 4*time.Second || check.FirstRemovedAt.Sub(*check.ClosedAt) != 4*time.Second {
		t.Fatal("clock disagreement within two seconds must not fail the run or bend the report")
	}
}
func TestDDEVFinalGuardAndListenerMeasuredBudget(t *testing.T) {
	for _, name := range []string{"attempted", "ran", "wrong-reason"} {
		t.Run(name, func(t *testing.T) {
			c := privateConfig(t)
			d, a, client, _, listener := syntheticDependencies(t)
			original := client.read
			client.read = func() (model.Snapshot, error) {
				s, e := original()
				if listener.closed {
					switch name {
					case "attempted":
						s.Sources[2].LastAttempt = model.Pointer(time.Now())
					case "ran":
						a.stats.Scheduler.Sources = map[string]collect.SourceMetrics{"ddev": {Runs: 1}}
					case "wrong-reason":
						s.Sources[2].Diagnostics = nil
					}
				}
				return s, e
			}
			report, e := run(context.Background(), c, nil, d)
			if e == nil || report.Verdict != "verification-incomplete" || !report.Cleanup.StateRemoved || !report.Cleanup.ListenerClosed || !a.closed {
				t.Fatal("final DDEV guard/cleanup")
			}
		})
	}
	if !listenerBudgetMet(10*time.Second, 10*time.Second) || listenerBudgetMet(10*time.Second+time.Nanosecond, time.Second) || listenerBudgetMet(time.Second, 11*time.Second) {
		t.Fatal("listener acceptance changed")
	}
	if production().listener != 30*time.Second {
		t.Fatal("late listener observation window")
	}
}

type stubbornApp struct {
	fakeApp
	release, stopped chan struct{}
}

func (a *stubbornApp) run(context.Context) error { <-a.release; close(a.stopped); return nil }
func TestStopTimeoutPreservesOwnedState(t *testing.T) {
	c := privateConfig(t)
	app := &stubbornApp{release: make(chan struct{}), stopped: make(chan struct{})}
	defer func() {
		close(app.release)
		select {
		case <-app.stopped:
		case <-time.After(time.Second):
			t.Error("synthetic application not reaped")
		}
	}()
	d, _, _, _, _ := syntheticDependencies(t)
	d.app = func(Config) (application, error) { return app, nil }
	d.stop = 10 * time.Millisecond
	report, e := run(context.Background(), c, nil, d)
	if SafeError(e) != "application-stop-timeout" || report.FailureCode != "application-stop-timeout" || report.Cleanup.ApplicationStopped || report.Cleanup.StateRemoved || app.closed {
		t.Fatal("stuck application declared cleaned")
	}
	if _, e = os.Stat(c.StateDirectory); e != nil {
		t.Fatal("active state removed")
	}
}

func TestTokenRejectionsAndPathValidation(t *testing.T) {
	c := privateConfig(t)
	if validate(Config{Live: true, Workload: "idle", StateDirectory: "relative", SummaryFile: c.SummaryFile}, true) == nil {
		t.Fatal("relative state accepted")
	}
	inside := c
	inside.SummaryFile = filepath.Join(c.StateDirectory, "summary.json")
	if validate(inside, true) == nil {
		t.Fatal("summary inside state accepted")
	}
	dir := filepath.Dir(c.StateDirectory)
	tokenPath := filepath.Join(dir, "auth.token")
	token := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	if e := os.WriteFile(tokenPath, []byte(token), 0644); e != nil {
		t.Fatal(e)
	}
	if _, e := newClient("http://127.0.0.1:8765", tokenPath, dir); e == nil {
		t.Fatal("unsafe token mode")
	}
	os.Chmod(tokenPath, 0600)
	if _, e := newClient("http://127.0.0.1:8765", tokenPath, dir+"other"); e == nil {
		t.Fatal("token outside owned state")
	}
	link := tokenPath + "-link"
	if e := os.Rename(tokenPath, link); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(link, tokenPath); e != nil {
		t.Fatal(e)
	}
	if _, e := newClient("http://127.0.0.1:8765", tokenPath, dir); e == nil {
		t.Fatal("token symlink")
	}
}

func TestProductionClientFailureHasNilInterfaceAndCleansLifecycle(t *testing.T) {
	c := privateConfig(t)
	d, a, _, refs, listener := syntheticDependencies(t)
	a.url = "http://127.0.0.1:8765"
	a.token = "/PRIVATE_TOKEN_PATH/auth.token"
	d.client = production().client
	client, e := d.client(a, c.StateDirectory)
	if client != nil || SafeError(e) != "token-path-not-owned" {
		t.Fatal("production error returned typed-nil client")
	}
	report, e := run(context.Background(), c, nil, d)
	if SafeError(e) != "token-path-not-owned" || report.FailureCode != "token-path-not-owned" || !a.closed || !report.Cleanup.ApplicationStopped || !report.Cleanup.StateRemoved || !report.Cleanup.ListenerClosed {
		t.Fatal("production-client failure skipped cleanup")
	}
	if len(refs.reads) != 0 || listener.closed {
		t.Fatal("client failure reached source/listener work")
	}
	if _, e = os.Stat(c.StateDirectory); !os.IsNotExist(e) {
		t.Fatal("failed startup retained state")
	}
	data, e := os.ReadFile(c.SummaryFile)
	if e != nil {
		t.Fatal("failed startup did not write summary")
	}
	var decoded Report
	if json.Unmarshal(data, &decoded) != nil || decoded.FailureCode != "token-path-not-owned" || !decoded.Cleanup.ApplicationStopped || !decoded.Cleanup.StateRemoved {
		t.Fatal("failed startup summary incorrect")
	}
	if bytes.Contains(data, []byte("PRIVATE_TOKEN_PATH")) {
		t.Fatal("token path leaked")
	}
}

func TestPollDeadlineAndCallerCancellation(t *testing.T) {
	client := &fakeClient{contextRead: func(ctx context.Context) (model.Snapshot, error) {
		<-ctx.Done()
		return model.Snapshot{}, failure("api-request-failed")
	}}
	_, e := pollSnapshot(context.Background(), client, time.Millisecond, 15*time.Millisecond, func(model.Snapshot) bool { return false })
	if SafeError(e) != "observation-wait-timeout" {
		t.Fatal("in-flight poll deadline became API failure")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, e = pollSnapshot(ctx, client, time.Millisecond, time.Second, func(model.Snapshot) bool { return false })
	if !errors.Is(e, context.Canceled) {
		t.Fatal("caller cancellation became poll timeout")
	}
	client.contextRead = func(context.Context) (model.Snapshot, error) { return model.Snapshot{}, failure("api-request-failed") }
	_, e = pollSnapshot(context.Background(), client, time.Millisecond, time.Second, func(model.Snapshot) bool { return false })
	if SafeError(e) != "api-request-failed" {
		t.Fatal("ordinary HTTP error became timeout")
	}
}

type cancelingRSS struct {
	fakeRSS
	cancel context.CancelFunc
}

func (s cancelingRSS) sample(context.Context) (*int64, error) {
	s.cancel()
	return model.Pointer(int64(32_000_000)), nil
}
func TestCanceledTrialStaysIncomplete(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	timing := timing{idle: time.Hour, load: time.Hour, sample: time.Second, progress: time.Second, rate: time.Second}
	trial, e := resourceTrial(ctx, healthyMetricApp(), &fakeClient{}, cancelingRSS{cancel: cancel}, timing, &progress{})
	if !errors.Is(e, context.Canceled) || trial == nil || trial.Verdict != "trial-incomplete" || trial.Idle.WallMillis >= trial.Idle.TargetMillis || trial.Load.TargetMillis != 0 {
		t.Fatal("canceled trial labeled as measured outcome")
	}
}

func TestCadenceLowerBoundAccountsForSchedulerTick(t *testing.T) {
	for _, c := range []struct {
		wall         time.Duration
		native, tail uint64
	}{{600 * time.Second, 114, 18}, {60 * time.Second, 10, 1}} {
		phase := Phase{}
		phase.sourceCosts(collect.SchedulerMetrics{}, collect.SchedulerMetrics{}, c.wall)
		if phase.Sources[0].MinimumRuns != c.native || phase.Sources[1].MinimumRuns != c.tail {
			t.Fatal("lower cadence bound ignores scheduler tick")
		}
	}
}

func TestProbeDiagnosticSurvivesBoundedMismatchReport(t *testing.T) {
	s, r := synthetic(t)
	s.Processes = nil
	s.Listeners = nil
	r.Listeners = nil
	r.Exposures = nil
	one, two := r, r
	one.Processes = nil
	two.Processes = nil
	for i := range 70 {
		p := r.Processes[0]
		p.PID = 2000 + i
		one.Processes = append(one.Processes, p)
		p.PID = 3000 + i
		two.Processes = append(two.Processes, p)
	}
	second := s
	second.Sources = append([]model.SourceState(nil), s.Sources...)
	second.Sources[0].ObservationGeneration++
	reads := 0
	client := &fakeClient{read: func() (model.Snapshot, error) {
		reads++
		if reads <= 2 {
			return s, nil
		}
		return second, nil
	}}
	refs := &fakeRefs{results: []collect.Result{one, two}, probe: func([]difference) (map[string]bool, error) { return nil, errors.New("PRIVATE_PROBE_OUTPUT") }}
	check, e := checkSource(context.Background(), client, refs, "native", dependencies{poll: time.Millisecond, next: time.Second})
	if e != nil || check.Verified || check.MismatchCount != 71 || len(check.Mismatches) != 64 || check.Mismatches[0].Category != "identity-probe-unavailable" {
		t.Fatal("bounded report dropped probe failure")
	}
	data, _ := json.Marshal(check)
	if bytes.Contains(data, []byte("PRIVATE_PROBE_OUTPUT")) {
		t.Fatal("raw probe diagnostic leaked")
	}
}
