//go:build unix

package adapters

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/platform"
)

type stubPeerInspector struct {
	pid        int
	uid        int64
	start      time.Time
	executable string
}

func (p *stubPeerInspector) PeerPID(*net.UnixConn) (int, platform.Outcome) {
	return p.pid, platform.Found
}
func (p *stubPeerInspector) Identity(int) (platform.RawIdentity, platform.Outcome) {
	return platform.RawIdentity{UID: p.uid, Start: p.start, Name: []byte(filepath.Base(p.executable))}, platform.Found
}
func (p *stubPeerInspector) Executable(int) ([]byte, platform.Outcome) {
	return []byte(p.executable), platform.Found
}

func TestPortableContainerRuntimesAutoDetectAndAPIFloor(t *testing.T) {
	// 1. API version floor negotiation (1.41 .. 1.54 .. 1.60; < 1.41 refused).
	for _, tc := range []struct {
		body   string
		want   string
		wantOK bool
	}{
		{`{"ApiVersion":"1.54","MinAPIVersion":"1.24"}`, "1.54", true},
		{`{"ApiVersion":"1.47","MinAPIVersion":"1.24"}`, "1.47", true},
		{`{"ApiVersion":"1.41"}`, "1.41", true},
		{`{"ApiVersion":"1.60","MinAPIVersion":"1.55"}`, "1.55", true},
		{`{"ApiVersion":"1.40","MinAPIVersion":"1.24"}`, "", false},
		{`{"ApiVersion":"0.99"}`, "", false},
	} {
		got, ok := negotiateAPIVersion([]byte(tc.body))
		if ok != tc.wantOK || got != tc.want {
			t.Fatalf("negotiateAPIVersion(%s) = (%q, %v), want (%q, %v)", tc.body, got, ok, tc.want, tc.wantOK)
		}
	}

	// 2. Colima socket auto-detected even when an earlier product has a bogus regular file.
	base, err := os.MkdirTemp("/tmp", "aid-s3-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	home := filepath.Join(base, "home")
	if err := os.MkdirAll(filepath.Join(home, ".orbstack", "run"), 0700); err != nil {
		t.Fatal(err)
	}
	// A stray regular file at OrbStack's socket path must NOT mask Colima.
	if err := os.WriteFile(filepath.Join(home, ".orbstack", "run", "docker.sock"), []byte("not-a-socket"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".colima", "default"), 0700); err != nil {
		t.Fatal(err)
	}
	colimaSock := filepath.Join(home, ".colima", "default", "docker.sock")
	ln, err := net.Listen("unix", colimaSock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.RequestURI {
		case "/version":
			w.Write([]byte(`{"ApiVersion":"1.47","MinAPIVersion":"1.24"}`))
		case "/v1.47/containers/json?all=true":
			w.Write([]byte(`[{"Id":"colima-container-1","Names":["/web"],"State":"running","Ports":[]}]`))
		default:
			http.NotFound(w, r)
		}
	})}
	go srv.Serve(ln)
	defer srv.Close()

	peers := &stubPeerInspector{
		pid:        4242,
		uid:        int64(os.Getuid()),
		start:      time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC),
		executable: "/opt/homebrew/bin/limactl",
	}
	engine := NewEngine(EngineConfig{
		Home:          home,
		Getenv:        func(string) string { return "" },
		UID:           os.Getuid(),
		Peers:         peers,
		DefaultSocket: filepath.Join(base, "missing-default.sock"),
	})
	plan := engine.Plan()
	if plan.Scope != EngineLocal || plan.Rule != ruleAutoDetected || plan.endpoint.product.Name != "colima" {
		t.Fatalf("expected auto-detected colima local plan, got %+v", plan)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	res := engine.FetchContainers(ctx, plan)
	if res.Scope != EngineLocal || res.Code != "" || !strings.Contains(string(res.Containers), "colima-container-1") {
		t.Fatalf("Colima fetch failed: scope=%q code=%q body=%q", res.Scope, res.Code, string(res.Containers))
	}

	// 3. Generic ssh forwarder is rejected on Colima/Lima sockets (no remote-backend spoof).
	sshPeers := &stubPeerInspector{
		pid:        4243,
		uid:        int64(os.Getuid()),
		start:      time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC),
		executable: "/usr/bin/ssh",
	}
	engineSSH := NewEngine(EngineConfig{
		Home:          home,
		Getenv:        func(string) string { return "" },
		UID:           os.Getuid(),
		Peers:         sshPeers,
		DefaultSocket: filepath.Join(base, "missing-default.sock"),
	})
	sshRes := engineSSH.FetchContainers(ctx, engineSSH.Plan())
	if sshRes.Scope != EngineOutOfScope || sshRes.Code != "engine-listener-unrecognised" {
		t.Fatalf("expected ssh peer rejected as engine-listener-unrecognised, got scope=%q code=%q", sshRes.Scope, sshRes.Code)
	}

	// 2b. A stray regular file at DefaultSocket does NOT mask Colima auto-detection.
	strayDefault := filepath.Join(base, "stray-default.sock")
	if err := os.WriteFile(strayDefault, []byte("not-a-socket"), 0600); err != nil {
		t.Fatal(err)
	}
	engineStray := NewEngine(EngineConfig{
		Home:          home,
		Getenv:        func(string) string { return "" },
		UID:           os.Getuid(),
		Peers:         peers,
		DefaultSocket: strayDefault,
	})
	if strayPlan := engineStray.Plan(); strayPlan.Scope != EngineLocal || strayPlan.Rule != ruleAutoDetected || strayPlan.endpoint.product.Name != "colima" {
		t.Fatalf("expected stray default file to fall back to colima auto-detection, got %+v", strayPlan)
	}

	// 4. Control observer keeps strict ControlRecognisedProducts, no auto-detect, and fixed API 1.54.
	ctrlObs := NewControlObserver(ControlObserverConfig{
		Home:          home,
		Getenv:        func(string) string { return "" },
		UID:           os.Getuid(),
		Peers:         peers,
		DefaultSocket: filepath.Join(base, "missing-default.sock"),
	})
	if ctrlPlan := ctrlObs.engine.Plan(); ctrlPlan.Scope == EngineLocal {
		t.Fatalf("control observer must not widen authority to Colima: got %+v", ctrlPlan)
	}
	// Even with an explicit product matching Colima, StrictControl refuses API 1.47 (below fixed 1.54).
	ctrlStrictAPI := NewControlObserver(ControlObserverConfig{
		Home:          home,
		Getenv:        func(string) string { return "unix://" + colimaSock },
		UID:           os.Getuid(),
		Peers:         peers,
		Products:      []EngineProduct{{Name: "colima", Socket: ".colima/default/docker.sock", BinNames: "limactl"}},
		DefaultSocket: filepath.Join(base, "missing-default.sock"),
	})
	if res := ctrlStrictAPI.engine.FetchContainers(ctx, ctrlStrictAPI.engine.Plan()); res.Scope != EngineUnavailable || res.Code != "engine-api-unsupported" {
		t.Fatalf("control observer must enforce fixed API 1.54, got scope=%q code=%q", res.Scope, res.Code)
	}
	if compatibleVersion([]byte(`{"ApiVersion":"1.60"}`)) {
		t.Fatal("compatibleVersion must reject ApiVersion 1.60 when MinAPIVersion is omitted")
	}
	if !compatibleVersion([]byte(`{"ApiVersion":"1.54"}`)) || !compatibleVersion([]byte(`{"ApiVersion":"1.60","MinAPIVersion":"1.24"}`)) {
		t.Fatal("compatibleVersion must accept explicit 1.54 coverage")
	}

	// 5. Explicit RuntimePreference stays bound to that exact product (a symlink
	// from docker-desktop to colima must be refused rather than silently adopting colima).
	if err := os.MkdirAll(filepath.Join(home, ".docker", "run"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(colimaSock, filepath.Join(home, ".docker", "run", "docker.sock")); err != nil {
		t.Fatal(err)
	}
	pref := "docker-desktop"
	enginePref := NewEngine(EngineConfig{
		Home:              home,
		Getenv:            func(string) string { return "" },
		UID:               os.Getuid(),
		Peers:             peers,
		DefaultSocket:     filepath.Join(base, "missing-default.sock"),
		RuntimePreference: func() string { return pref },
	})
	prefPlan := enginePref.Plan()
	if prefPlan.Rule != ruleSettingsRuntime || prefPlan.Scope != EngineOutOfScope || prefPlan.Code != "engine-socket-unrecognised" {
		t.Fatalf("expected explicit docker-desktop symlink to colima refused, got %+v", prefPlan)
	}
}

func TestPodmanPerUserTempSocketAutoDetection(t *testing.T) {
	base, err := os.MkdirTemp("/tmp", "aid-pm-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	home := filepath.Join(base, "h")
	privTmp := filepath.Join(base, "t")
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(privTmp, "podman"), 0700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(privTmp, "podman", "podman-machine-default-api.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.RequestURI {
		case "/version":
			w.Write([]byte(`{"ApiVersion":"1.45","MinAPIVersion":"1.40"}`))
		case "/v1.45/containers/json?all=true":
			w.Write([]byte(`[{"Id":"podman-c1","Names":["/db"],"State":"running","Ports":[]}]`))
		default:
			http.NotFound(w, r)
		}
	})}
	go srv.Serve(ln)
	defer srv.Close()

	peers := &stubPeerInspector{
		pid:        5151,
		uid:        int64(os.Getuid()),
		start:      time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC),
		executable: "/opt/homebrew/bin/gvproxy",
	}
	engine := NewEngine(EngineConfig{
		Home:          home,
		TempDir:       privTmp,
		Getenv:        func(string) string { return "" },
		UID:           os.Getuid(),
		Peers:         peers,
		DefaultSocket: filepath.Join(base, "missing.sock"),
	})
	plan := engine.Plan()
	if plan.Scope != EngineLocal || plan.Rule != ruleAutoDetected || plan.endpoint.product.Name != "podman" {
		t.Fatalf("expected auto-detected podman temp socket, got %+v", plan)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	res := engine.FetchContainers(ctx, plan)
	if res.Scope != EngineLocal || res.Code != "" || !strings.Contains(string(res.Containers), "podman-c1") {
		t.Fatalf("Podman fetch failed: scope=%q code=%q body=%q", res.Scope, res.Code, string(res.Containers))
	}
}

func TestDDEVVersionFloorStrictSemVer(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want bool
	}{
		{"v1.23.0", true},
		{"1.23.0", true},
		{"v1.23.0+build.1", true},
		{"v1.23.0+001", true},
		{"v1.23.1-rc.1", true},
		{"v1.23.1-rc.1+build.7", true},
		{"v1.23.1-0a", true},
		{"v1.25.6", true},
		{"v2.0.0-alpha.1", true},
		{"v1.23.0-rc.1", false},
		{"v1.23.1-rc.01", false},
		{"v1.23.0+build..1", false},
		{"v1.22.9", false},
		{"v1.23", false},
		{"v01.23.0", false},
		{"", false},
	} {
		if got := ddevVersionMeetsFloor(tc.raw); got != tc.want {
			t.Fatalf("ddevVersionMeetsFloor(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
}

func TestDDEVObservationWarnsOnGlobalOverridesInsteadOfRefusing(t *testing.T) {
	nativeContained(t)
	w := newWorld(t)
	root := w.Project("demo", "")
	w.Registry(map[string]string{"demo": root})
	w.containers(item{"demo", "web", "running", "healthy", root}, item{"demo", "db", "running", "healthy", root})
	write(t, filepath.Join(w.Home, ".ddev", "global_config.yaml"), "last_started_version: v1.25.5\n")
	write(t, filepath.Join(w.Home, ".ddev", "global_config.local.yaml"), "performance_mode: mutagen\n")

	out := w.collect()
	if out.Availability != model.OK || !strings.Contains(codes(out), "global-overrides-present") {
		t.Fatalf("expected OK with global-overrides-present warning, got %v codes=%s", out.Availability, codes(out))
	}
	if p := byName(t, out, "demo"); p.State != "running" {
		t.Fatalf("expected demo project state derived as running, got %+v", p)
	}
}

func TestTailscaleUnixSocketPeerVerificationAndTCPFunnel(t *testing.T) {
	// 1. Homebrew/system tailscaled Unix socket verifies peer before sending GET.
	sockDir, err := os.MkdirTemp("/tmp", "aid-ts-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "tailscaled.socket")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	serveJSON := `{"TCP":{"443":{"HTTPS":true},"5432":{"TCPForward":"127.0.0.1:5432"},"8443":{"TCPForward":"127.0.0.1:8443","TerminateTLS":"box.ts.net","ProxyProtocol":2}},"Web":{"box.ts.net:443":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:3000"},"/static":{"Path":"/srv/www"},"/hello":{"Text":"hi"},"/old":{"Redirect":"https://example.com"}}}},"AllowFunnel":{"box.ts.net:443":false,"box.ts.net:8443":true}}`
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/localapi/v0/serve-config" {
			w.Write([]byte(serveJSON))
			return
		}
		http.NotFound(w, r)
	})}
	go srv.Serve(ln)
	defer srv.Close()

	// Unverified peer (wrong executable) is rejected.
	badPeer := &stubPeerInspector{
		pid:        9001,
		uid:        int64(os.Getuid()),
		start:      time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC),
		executable: "/tmp/impostor",
	}
	lsBad := newLocalServe(LocalServeConfig{
		UID:         os.Getuid(),
		Peers:       badPeer,
		UnixSockets: []string{sockPath},
	})
	if _, code := lsBad.read(context.Background()); code != "local-api-peer-unverified" {
		t.Fatalf("expected unverified Unix peer rejected, got code=%q", code)
	}

	// Symlink socket is rejected.
	linkPath := filepath.Join(sockDir, "link.socket")
	if err := os.Symlink(sockPath, linkPath); err != nil {
		t.Fatal(err)
	}
	goodPeer := &stubPeerInspector{
		pid:        9002,
		uid:        int64(os.Getuid()),
		start:      time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC),
		executable: "/opt/homebrew/sbin/tailscaled",
	}
	lsLink := newLocalServe(LocalServeConfig{
		UID:         os.Getuid(),
		Peers:       goodPeer,
		UnixSockets: []string{linkPath},
	})
	if _, code := lsLink.read(context.Background()); code != "local-api-socket-unsafe" {
		t.Fatalf("expected symlink socket rejected, got code=%q", code)
	}

	// Verified tailscaled peer succeeds.
	ls := newLocalServe(LocalServeConfig{
		UID:         os.Getuid(),
		Peers:       goodPeer,
		UnixSockets: []string{sockPath},
	})
	body, code := ls.read(context.Background())
	if code != "" || string(body) != serveJSON {
		t.Fatalf("read verified Unix socket failed: code=%q body=%q", code, string(body))
	}

	// 2. ParseServe marks Path, Text, Redirect, TCPForward, and TLS-terminated
	// TCP Funnel cleanly as supported read-only routes with no orphan Funnel row.
	out := ParseServe(collect.CommandResult{ExitCode: 0, Stdout: body}, id(), time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC))
	if out.Availability != model.OK || !out.Complete || len(out.Exposures) != 6 {
		t.Fatalf("expected OK complete with 6 supported exposures, got avail=%v complete=%v len=%d diags=%+v", out.Availability, out.Complete, len(out.Exposures), out.Diagnostics)
	}
	var sawTCPFunnel bool
	for _, exp := range out.Exposures {
		if !exp.Supported {
			t.Fatalf("expected exposure %s:%d (%s) supported, got %+v", exp.Host, exp.Port, exp.TargetType, exp)
		}
		if exp.Port == 8443 {
			sawTCPFunnel = true
			if exp.Host != "box.ts.net" || exp.ListenerMode != "tls-terminated-tcp" || exp.Target != "127.0.0.1:8443 (PROXY v2)" || exp.Funnel == nil || !*exp.Funnel {
				t.Fatalf("unexpected TCP Funnel exposure: %+v", exp)
			}
		}
	}
	if !sawTCPFunnel {
		t.Fatal("missing TCP Funnel exposure on port 8443")
	}

	// 3. Default Unix socket candidates include the macOS daemon default /var/run/tailscaled.socket.
	hasDefault := false
	for _, s := range defaultTailscaleSocks {
		if s == "/var/run/tailscaled.socket" {
			hasDefault = true
			break
		}
	}
	if !hasDefault {
		t.Fatal("expected /var/run/tailscaled.socket in defaultTailscaleSocks")
	}
}
