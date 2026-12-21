//go:build unix

package control

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/adapters"
	"github.com/jochenrieger/aid/internal/platform"
)

func TestAidManifestParsingAndValidation(t *testing.T) {
	minimal := `
servers:
  - id: dev
    label: Dev server
    url: http://127.0.0.1:3000/
    command: npm run dev
`
	m := parseAidManifest([]byte(minimal))
	if !m.usable || m.disabled || len(m.servers) != 1 {
		t.Fatalf("minimal manifest: %+v", m)
	}
	s := m.servers[0]
	if s.id != "dev" || s.label != "Dev server" || s.serverType != ManagerCommand || s.url != "http://127.0.0.1:3000/" || s.command != "npm run dev" || s.healthSet {
		t.Fatalf("minimal server: %+v", s)
	}

	argvAndEnv := `
schema: aid/v1
servers:
  - id: api
    url: http://localhost:8080/
    command: ["go", "run", "./cmd/server"]
    cwd: backend
    env:
      PORT: "8080"
      APP_ENV: development
      EMPTY_VAL: ""
    health:
      - /healthz
    start_seconds: 120
    stop_seconds: 15
`
	m = parseAidManifest([]byte(argvAndEnv))
	if !m.usable || len(m.servers) != 1 {
		t.Fatalf("argv manifest: %+v", m)
	}
	s = m.servers[0]
	if s.label != "api" || !reflect.DeepEqual(s.argv, []string{"go", "run", "./cmd/server"}) || s.cwd != "backend" ||
		s.env["PORT"] != "8080" || s.env["APP_ENV"] != "development" || s.env["EMPTY_VAL"] != "" || s.startSeconds != 120 || s.stopSeconds != 15 ||
		!reflect.DeepEqual(s.health, []string{"/healthz"}) {
		t.Fatalf("argv server: %+v", s)
	}

	ddevCustom := `
servers:
  - type: ddev
    label: App DDEV
    web_command: custom-dev
    skip_hooks: false
`
	m = parseAidManifest([]byte(ddevCustom))
	if !m.usable || len(m.servers) != 1 {
		t.Fatalf("ddev manifest: %+v", m)
	}
	s = m.servers[0]
	if s.id != "ddev" || s.label != "App DDEV" || s.serverType != ManagerDDEV || s.webCommand != "custom-dev" || s.skipHooks {
		t.Fatalf("ddev server: %+v", s)
	}

	invalidCases := map[string]string{
		"wrong schema":      "schema: other/v1\nservers: []\n",
		"unknown top key":   "extra: true\nservers: []\n",
		"unknown srv key":   "servers:\n  - id: dev\n    url: http://127.0.0.1:3000/\n    command: npm run dev\n    bogus: 1\n",
		"duplicate id":      "servers:\n  - id: dev\n    url: http://127.0.0.1:3000/\n    command: a\n  - id: dev\n    url: http://127.0.0.1:3001/\n    command: b\n",
		"blocked PATH env":  "servers:\n  - id: dev\n    url: http://127.0.0.1:3000/\n    command: a\n    env:\n      PATH: /tmp\n",
		"blocked LD env":    "servers:\n  - id: dev\n    url: http://127.0.0.1:3000/\n    command: a\n    env:\n      ld_preload: /tmp/x.so\n",
		"blocked DYLD env":  "servers:\n  - id: dev\n    url: http://127.0.0.1:3000/\n    command: a\n    env:\n      DYLD_INSERT_LIBRARIES: /tmp/x.dylib\n",
		"blocked DOCKER":    "servers:\n  - id: dev\n    url: http://127.0.0.1:3000/\n    command: a\n    env:\n      DOCKER_HOST: tcp://1.2.3.4:2375\n",
		"blocked BASH_ENV":  "servers:\n  - id: dev\n    url: http://127.0.0.1:3000/\n    command: a\n    env:\n      BASH_ENV: /tmp/evil\n",
		"blocked COREPACK":  "servers:\n  - id: dev\n    url: http://127.0.0.1:3000/\n    command: a\n    env:\n      COREPACK_ENABLE_NETWORK: \"1\"\n",
		"blocked pnpm fail": "servers:\n  - id: dev\n    url: http://127.0.0.1:3000/\n    command: a\n    env:\n      pnpm_config_pm_on_fail: download\n",
		"blocked pnpm deps": "servers:\n  - id: dev\n    url: http://127.0.0.1:3000/\n    command: a\n    env:\n      pnpm_config_verify_deps_before_run: \"false\"\n",
		"manager in argv":   "servers:\n  - id: dev\n    url: http://127.0.0.1:3000/\n    command: [\"ddev\", \"start\"]\n",
		"docker in argv":    "servers:\n  - id: dev\n    url: http://127.0.0.1:3000/\n    command: [\"/usr/local/bin/docker\", \"ps\"]\n",
		"cwd parent escape": "servers:\n  - id: dev\n    url: http://127.0.0.1:3000/\n    command: a\n    cwd: ../outside\n",
		"cwd absolute":      "servers:\n  - id: dev\n    url: http://127.0.0.1:3000/\n    command: a\n    cwd: /tmp\n",
		"empty health list": "servers:\n  - id: dev\n    url: http://127.0.0.1:3000/\n    command: a\n    health: []\n",
		"cmd on ddev":       "servers:\n  - type: ddev\n    command: ddev start\n",
		"web_cmd on cmd":    "servers:\n  - id: dev\n    url: http://127.0.0.1:3000/\n    command: a\n    web_command: vite\n",
		"bad web_command":   "servers:\n  - type: ddev\n    web_command: ../evil\n",
		"yaml alias":        "base: &a\n  id: dev\nservers:\n  - *a\n",
		"trailing document": "servers:\n  - id: dev\n    url: http://127.0.0.1:3000/\n    command: a\n---\nservers: []\n",
		"malformed tail":    "servers: []\n---\n: :\n",
	}
	for name, body := range invalidCases {
		if got := parseAidManifest([]byte(body)); got.usable {
			t.Errorf("%s: unexpectedly accepted", name)
		}
	}
}

func TestAidManifestPrecedenceCwdBoundsAndAutoDDEV(t *testing.T) {
	requireNativeCatalogue(t)
	tree := newSourceTree(t)

	// 1. Project with both .aid.yml and aid.yml -> .aid.yml wins.
	bothRoot := tree.project("both", "")
	os.Remove(filepath.Join(bothRoot, manifestName))
	if err := os.MkdirAll(filepath.Join(bothRoot, "web"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bothRoot, ".aid.yml"), []byte("servers:\n  - id: primary\n    label: Primary App\n    url: http://127.0.0.1:39180/\n    command: npm run dev\n    cwd: web\n    env:\n      PORT: \"39180\"\n      EMPTY_FLAG: \"\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bothRoot, "aid.yml"), []byte("servers:\n  - id: secondary\n    url: http://127.0.0.1:39181/\n    command: npm run other\n"), 0600); err != nil {
		t.Fatal(err)
	}

	// 2. Project with only aid.yml -> aid.yml is used and health defaults to [url].
	altRoot := tree.project("alt", "")
	os.Remove(filepath.Join(altRoot, manifestName))
	if err := os.WriteFile(filepath.Join(altRoot, "aid.yml"), []byte("servers:\n  - id: api\n    url: http://127.0.0.1:39182/\n    command: [\"go\", \"run\", \"./cmd/api\"]\n"), 0600); err != nil {
		t.Fatal(err)
	}

	// 3. Project with symlink cwd escaping root -> omitted.
	escapeRoot := tree.project("escape", "")
	os.Remove(filepath.Join(escapeRoot, manifestName))
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(escapeRoot, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(escapeRoot, ".aid.yml"), []byte("servers:\n  - id: badcwd\n    url: http://127.0.0.1:39183/\n    command: npm run dev\n    cwd: link\n"), 0600); err != nil {
		t.Fatal(err)
	}

	// 4. Project whose argv + env exceeds anchorSpec serialized 32 KiB limit -> omitted at resolution.
	hugeRoot := tree.project("huge", "")
	os.Remove(filepath.Join(hugeRoot, manifestName))
	bigArg := strings.Repeat("a", 1500)
	var argsYAML strings.Builder
	argsYAML.WriteString("servers:\n  - id: oversized\n    url: http://127.0.0.1:39184/\n    command:\n      - /bin/echo\n")
	for i := 0; i < 25; i++ {
		argsYAML.WriteString("      - " + bigArg + "\n")
	}
	if err := os.WriteFile(filepath.Join(hugeRoot, ".aid.yml"), []byte(argsYAML.String()), 0600); err != nil {
		t.Fatal(err)
	}

	// 5. Zero-config DDEV project (no .aid.yml, no PROJECT.yml, only .ddev/config.yaml).
	autoDDEVRoot := tree.project("autoddev", "")
	os.Remove(filepath.Join(autoDDEVRoot, manifestName))
	if err := os.MkdirAll(filepath.Join(autoDDEVRoot, ".ddev"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(autoDDEVRoot, ".ddev", "config.yaml"), []byte("name: autoddev\n"), 0600); err != nil {
		t.Fatal(err)
	}

	// 6. DDEV project opted out via .aid.yml disabled: true.
	optOutRoot := tree.project("optout", "")
	os.Remove(filepath.Join(optOutRoot, manifestName))
	if err := os.MkdirAll(filepath.Join(optOutRoot, ".ddev"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(optOutRoot, ".ddev", "config.yaml"), []byte("name: optout\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(optOutRoot, ".aid.yml"), []byte("disabled: true\n"), 0600); err != nil {
		t.Fatal(err)
	}

	// 7. DDEV project customized via .aid.yml (skip_hooks: false + custom web_command + default single health URL -> PhaseApp only!).
	customDDEVRoot := tree.project("customddev", "")
	os.Remove(filepath.Join(customDDEVRoot, manifestName))
	if err := os.MkdirAll(filepath.Join(customDDEVRoot, ".ddev", "commands", "web"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(customDDEVRoot, ".ddev", "config.yaml"), []byte("name: customddev\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(customDDEVRoot, ".aid.yml"), []byte("servers:\n  - id: portal\n    label: Portal DDEV\n    type: ddev\n    web_command: custom-dev\n    skip_hooks: false\n"), 0600); err != nil {
		t.Fatal(err)
	}

	bin := filepath.Join(tree.base, "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "ddev"), []byte("synthetic ddev\n"), 0700); err != nil {
		t.Fatal(err)
	}
	previous := managerBuild
	defer func() { managerBuild = previous }()
	managerBuild = func(io.ReaderAt) (string, string, error) { return ddevCommand, "v1.26.0", nil }

	source := tree.source()
	source.path = bin
	source.facts = func(root string) adapters.DDEVSourceFacts {
		name := filepath.Base(root)
		return adapters.DDEVSourceFacts{
			Name:          name,
			Registered:    true,
			Decided:       true,
			LocalOnly:     true,
			HooksAbsent:   false,
			TLD:           "ddev.site",
			HTTPPort:      "80",
			HTTPSPort:     "443",
			WebCommands:   map[string]bool{"custom-dev": true},
			WebMountClean: true,
			Digest:        "digest-" + name,
		}
	}

	records, err := source.Resolve()
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	bySurface := map[string]Installed{}
	for _, r := range records {
		bySurface[r.SurfaceID] = r
	}

	// Verify .aid.yml precedence + cwd + env (including empty value) + default health=[url].
	primary, ok := bySurface["primary"]
	if !ok {
		t.Fatalf("missing primary record; got %v", surfaceIDs(records))
	}
	if _, hasSecondary := bySurface["secondary"]; hasSecondary {
		t.Fatalf("aid.yml should not override .aid.yml")
	}
	if primary.Label != "Primary App" || primary.Cwd != filepath.Join(bothRoot, "web") || primary.source.env["PORT"] != "39180" ||
		len(primary.Readiness) != 1 || primary.Readiness[0].URL != "http://127.0.0.1:39180/" {
		t.Fatalf("primary record mismatch: %+v %+v", primary, primary.source)
	}
	if v, present := primary.source.env["EMPTY_FLAG"]; !present || v != "" {
		t.Fatalf("empty env value not preserved in manifest: %+v", primary.source.env)
	}
	sup := &Supervisor{config: Config{Home: "/synthetic/home", User: "synthetic", TempDir: "/tmp"}}
	assembled := sup.environment(map[string]string{"EMPTY_FLAG": "", "PORT": "39180"})
	foundEmpty := false
	for _, entry := range assembled {
		if entry == "EMPTY_FLAG=" {
			foundEmpty = true
		}
	}
	if !foundEmpty {
		t.Fatalf("explicit empty env value dropped by Supervisor.environment: %v", assembled)
	}

	// Verify aid.yml argv record.
	apiRec, ok := bySurface["api"]
	if !ok || !reflect.DeepEqual(apiRec.source.argv, []string{"go", "run", "./cmd/api"}) || apiRec.source.command != "" {
		t.Fatalf("api argv record mismatch: %+v", apiRec)
	}

	// Verify symlink escape and oversized anchorSpec omitted.
	if _, hasBad := bySurface["badcwd"]; hasBad {
		t.Fatalf("symlink cwd escape must be omitted")
	}
	if _, hasHuge := bySurface["oversized"]; hasHuge {
		t.Fatalf("oversized argv exceeding anchorSpec limit must be omitted")
	}

	// Verify zero-config auto-DDEV defaults to skip_hooks=true and https://<name>.ddev.site/.
	autoRec, ok := bySurface["ddev"]
	if !ok {
		t.Fatalf("missing auto-detected ddev surface; got %v", surfaceIDs(records))
	}
	if autoRec.Manager != ManagerDDEV || autoRec.Label != "DDEV" || autoRec.runsHooks() || autoRec.source.unsupported != "" ||
		autoRec.DDEV.Version != "v1.26.0" || autoRec.source.openURL != "https://autoddev.ddev.site/" ||
		len(autoRec.Readiness) != 1 || autoRec.Readiness[0].URL != "https://autoddev.ddev.site/" {
		t.Fatalf("auto-ddev mismatch: %+v %+v", autoRec, autoRec.source)
	}

	// Verify opt-out suppresses auto-DDEV.
	for _, r := range records {
		if r.Root == optOutRoot {
			t.Fatalf("optout root should produce no records, got %+v", r)
		}
	}

	// Verify custom DDEV with skip_hooks: false + custom web_command + single default URL -> PhaseApp only!
	portal, ok := bySurface["portal"]
	if !ok {
		t.Fatalf("missing custom ddev portal record; got %v", surfaceIDs(records))
	}
	phase, verb, _ := portal.appPhase()
	if portal.source.unsupported != "" || !portal.runsHooks() || portal.requiresHooksAbsent() ||
		phase != PhaseApp || verb != "custom-dev" || len(portal.Readiness) != 1 ||
		portal.Readiness[0].Phase != PhaseApp {
		t.Fatalf("portal ddev mismatch: %+v %+v phase=%s verb=%s", portal, portal.source, phase, verb)
	}
}

func TestOwnedSessionWildcardAttributionRequiresUncontestedSameFamily(t *testing.T) {
	t.Run("same-family IPv4 wildcard with uncontested census succeeds", func(t *testing.T) {
		h := newSourceHarness(t)
		ctrl := newFakeExternalControl()
		x := newExternalCommands(ctrl, h.prober, fakeExternalUID, nil, nil)
		x.exactUnbound = func(family, address string, port int) bool {
			return family == "IPv4" && address == "127.0.0.1" && port == 39160
		}
		s, err := NewSupervisor(Config{StateDir: h.stateDir, Peers: h.peers, Processes: h.processes, Prober: h.prober, DDEV: h.observer, Source: h.source, Sessions: h.sessions, ExternalCommands: x,
			Home: "/synthetic/home", User: "synthetic", TempDir: "/tmp", Path: "/synthetic/tools:/usr/bin", Lang: "en_US.UTF-8",
			Tick: 5 * time.Millisecond, Poll: 2 * time.Millisecond, Grace: 40 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		h.s = s
		h.sessions.prepare = func(sess *fakeSession) {
			sess.listen("IPv4 0.0.0.0 39160")
			h.answering("127.0.0.1")
			sess.onSignal = func(c *fakeSession, _ syscall.Signal) {
				h.vacant(devOpenURL, devHealthURL)
				c.end(true)
			}
		}
		if _, err := h.act(h.dev, ActionStart); err != nil {
			t.Fatalf("start: %v", err)
		}
		running := h.await(h.dev, "running on wildcard", settled(StateRunning))
		if running.Readiness != ReadinessReady || running.URL != devOpenURL || !running.CanStop {
			t.Fatalf("expected ready owned wildcard session: %+v", running)
		}
		if _, err := h.act(h.dev, ActionStop); err != nil {
			t.Fatalf("stop: %v", err)
		}
		h.await(h.dev, "stopped", settled(StateStopped))
	})

	t.Run("missing external census refuses owned wildcard attribution", func(t *testing.T) {
		h := newSourceHarness(t)
		h.supervise() // ExternalCommands is nil!
		h.sessions.prepare = func(sess *fakeSession) {
			sess.listen("IPv4 0.0.0.0 39160")
			h.answering("127.0.0.1")
			sess.onSignal = func(c *fakeSession, _ syscall.Signal) {
				h.vacant(devOpenURL, devHealthURL)
				c.end(true)
			}
		}
		if _, err := h.act(h.dev, ActionStart); err != nil {
			t.Fatalf("start: %v", err)
		}
		running := h.await(h.dev, "unattributed without census", settled(StateRunning))
		if running.Reason != ReasonEndpointUnattributed || running.Readiness != ReadinessUnchecked || running.URL != "" {
			t.Fatalf("expected endpoint_unattributed without census, got %+v", running)
		}
		_, _ = h.act(h.dev, ActionStop)
		h.await(h.dev, "stopped", settled(StateStopped))
	})

	t.Run("cross-family IPv6 :: does not attribute IPv4 loopback", func(t *testing.T) {
		h := newSourceHarness(t)
		ctrl := newFakeExternalControl()
		x := newExternalCommands(ctrl, h.prober, fakeExternalUID, nil, nil)
		x.exactUnbound = func(string, string, int) bool { return true }
		s, err := NewSupervisor(Config{StateDir: h.stateDir, Peers: h.peers, Processes: h.processes, Prober: h.prober, DDEV: h.observer, Source: h.source, Sessions: h.sessions, ExternalCommands: x,
			Home: "/synthetic/home", User: "synthetic", TempDir: "/tmp", Path: "/synthetic/tools:/usr/bin", Lang: "en_US.UTF-8",
			Tick: 5 * time.Millisecond, Poll: 2 * time.Millisecond, Grace: 40 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		h.s = s
		h.sessions.prepare = func(sess *fakeSession) {
			sess.listen("IPv6 :: 39160")
			h.answering("127.0.0.1")
			sess.onSignal = func(c *fakeSession, _ syscall.Signal) {
				h.vacant(devOpenURL, devHealthURL)
				c.end(true)
			}
		}
		if _, err := h.act(h.dev, ActionStart); err != nil {
			t.Fatalf("start: %v", err)
		}
		running := h.await(h.dev, "unattributed on cross-family ::", settled(StateRunning))
		if running.Reason != ReasonEndpointUnattributed || running.Readiness != ReadinessUnchecked {
			t.Fatalf("cross-family :: must not attribute IPv4 loopback: %+v", running)
		}
		_, _ = h.act(h.dev, ActionStop)
		h.await(h.dev, "stopped", settled(StateStopped))
	})

	t.Run("other-UID exact loopback listener blocks owned wildcard attribution", func(t *testing.T) {
		h := newSourceHarness(t)
		ctrl := newFakeExternalControl()
		x := newExternalCommands(ctrl, h.prober, fakeExternalUID, nil, nil)
		x.exactUnbound = func(string, string, int) bool { return false } // another UID holds 127.0.0.1:39160
		s, err := NewSupervisor(Config{StateDir: h.stateDir, Peers: h.peers, Processes: h.processes, Prober: h.prober, DDEV: h.observer, Source: h.source, Sessions: h.sessions, ExternalCommands: x,
			Home: "/synthetic/home", User: "synthetic", TempDir: "/tmp", Path: "/synthetic/tools:/usr/bin", Lang: "en_US.UTF-8",
			Tick: 5 * time.Millisecond, Poll: 2 * time.Millisecond, Grace: 40 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		h.s = s
		h.sessions.prepare = func(sess *fakeSession) {
			sess.listen("IPv4 0.0.0.0 39160")
			h.answering("127.0.0.1")
			sess.onSignal = func(c *fakeSession, _ syscall.Signal) {
				h.vacant(devOpenURL, devHealthURL)
				c.end(true)
			}
		}
		if _, err := h.act(h.dev, ActionStart); err != nil {
			t.Fatalf("start: %v", err)
		}
		running := h.await(h.dev, "unattributed when other UID holds exact loopback", settled(StateRunning))
		if running.Reason != ReasonEndpointUnattributed {
			t.Fatalf("other-UID exact listener must block wildcard attribution: %+v", running)
		}
		_, _ = h.act(h.dev, ActionStop)
		h.await(h.dev, "stopped", settled(StateStopped))
	})
}

func TestExternalCommandWildcardAttributionSafety(t *testing.T) {
	t.Run("same-family IPv4 wildcard succeeds when uncontested", func(t *testing.T) {
		f := newExternalFixture(t)
		f.control.update(extPID, func(p *platform.ExternalProcess) {
			p.Listeners = []platform.RawListener{{Family: "IPv4", Address: "0.0.0.0", Port: 5173}}
		})
		proof := f.discover()
		if proof == nil || proof.Identity.PID != extPID {
			t.Fatalf("expected proof for extPID, got %+v", proof)
		}
	})

	t.Run("same-family IPv6 wildcard succeeds for IPv6 loopback", func(t *testing.T) {
		f := newExternalFixture(t)
		f.record.source.own = []Endpoint{{URL: "http://[::1]:5173/"}}
		f.probe.set("http://[::1]:5173/", probeResult{Known: true, Occupied: true, Pinned: "::1"})
		f.control.update(extPID, func(p *platform.ExternalProcess) {
			p.Listeners = []platform.RawListener{{Family: "IPv6", Address: "::", Port: 5173}}
		})
		proof := f.discover()
		if proof == nil || proof.Identity.PID != extPID {
			t.Fatalf("expected IPv6 :: proof for ::1, got %+v", proof)
		}
	})

	t.Run("cross-family IPv6 :: refused for IPv4 loopback", func(t *testing.T) {
		f := newExternalFixture(t)
		f.control.update(extPID, func(p *platform.ExternalProcess) {
			p.Listeners = []platform.RawListener{{Family: "IPv6", Address: "::", Port: 5173}}
		})
		f.refused(externalOwnerWildcard)
	})

	t.Run("other-UID exact loopback refuses current-UID wildcard", func(t *testing.T) {
		f := newExternalFixture(t)
		f.control.update(extPID, func(p *platform.ExternalProcess) {
			p.Listeners = []platform.RawListener{{Family: "IPv4", Address: "0.0.0.0", Port: 5173}}
		})
		f.control.add(platform.ExternalProcess{
			Identity:  platform.ExternalIdentity{PID: 9999, UID: 0, Start: time.Unix(1700000000, 0).UTC(), Version: 1, Unique: 9999},
			Listeners: []platform.RawListener{{Family: "IPv4", Address: "127.0.0.1", Port: 5173}},
		})
		f.refused(externalOwnerWildcard)
	})

	t.Run("competitor appearing right before TERM aborts signal", func(t *testing.T) {
		f := newExternalFixture(t)
		f.control.update(extPID, func(p *platform.ExternalProcess) {
			p.Listeners = []platform.RawListener{{Family: "IPv4", Address: "0.0.0.0", Port: 5173}}
		})
		proof := f.discover()
		// Add a competing same-UID listener right before Terminate sends TERM.
		f.separateOwner(platform.RawListener{Family: "IPv4", Address: "127.0.0.1", Port: 5173})
		report := f.x.Terminate(context.Background(), proof, externalCommandTiming{Grace: 20 * time.Millisecond, Deadline: 100 * time.Millisecond, Poll: 5 * time.Millisecond})
		if report.Terminated || report.Reason != externalTargetChanged || len(f.control.signals()) != 0 {
			t.Fatalf("expected pre-signal competitor refusal with zero signals, got %+v signals=%v", report, f.control.signals())
		}
	})
}

func TestAnchorSpecValidatesArgvAndDirectResolution(t *testing.T) {
	dir := t.TempDir()
	valid := anchorSpec{Dir: dir, Argv: []string{"/bin/sh", "-c", "true"}, Env: []string{"PATH=/usr/bin:/bin"}}
	if !valid.valid() {
		t.Fatalf("valid argv spec rejected")
	}
	if (anchorSpec{Dir: dir, Command: "echo hi", Argv: []string{"echo", "hi"}}).valid() {
		t.Fatalf("both command and argv must be rejected")
	}
	if (anchorSpec{Dir: dir, Argv: []string{"ddev", "start"}}).valid() {
		t.Fatalf("ddev in argv must be rejected")
	}
	if (anchorSpec{Dir: dir, Argv: []string{"/usr/local/bin/docker", "ps"}}).valid() {
		t.Fatalf("docker in argv must be rejected")
	}
	if _, err := resolveAnchorArgv(anchorSpec{Dir: dir, Argv: []string{"../escape"}, Env: []string{"PATH=/usr/bin:/bin"}}); err == nil {
		t.Fatalf("relative path escaping dir must fail")
	}
	if exe, err := resolveAnchorArgv(anchorSpec{Dir: dir, Argv: []string{"sh", "-c", "true"}, Env: []string{"PATH=/bin:/usr/bin"}}); err != nil || !strings.HasSuffix(exe, "/sh") {
		t.Fatalf("PATH lookup failed: exe=%q err=%v", exe, err)
	}
}

type customTestProvider struct {
	surfaceID string
}

func (p customTestProvider) Name() string { return "custom-test" }
func (p customTestProvider) Surfaces(_ context.Context, project ProjectRoot, _ *SurfaceContext) ([]Installed, bool, error) {
	return []Installed{{
		ID: EnrollmentID(project.RecordKey, p.surfaceID),
		Enrollment: Enrollment{
			Schema:    EnrollmentSchema,
			RecordKey: project.RecordKey,
			SurfaceID: p.surfaceID,
			Label:     "Custom Surface",
			Manager:   ManagerCommand,
			Root:      project.Root,
			Cwd:       project.Root,
			Readiness: []Endpoint{{ID: "address", URL: "http://127.0.0.1:39190/", Phase: PhaseCommand}},
		},
		Snapshot: "custom-snap",
		source:   &sourceSpec{command: "true", openURL: "http://127.0.0.1:39190/"},
	}}, true, nil
}

func TestSurfaceProviderDecouplesDiscovery(t *testing.T) {
	requireNativeCatalogue(t)
	tree := newSourceTree(t)
	root := tree.project("plain", "")
	os.Remove(filepath.Join(root, manifestName))
	source := tree.source()
	cfg := Config{Source: source}
	cfg.SetSurfaceProviders(customTestProvider{surfaceID: "plugged"})
	records, err := source.Resolve()
	if err != nil || len(records) != 1 || records[0].SurfaceID != "plugged" || records[0].Label != "Custom Surface" {
		t.Fatalf("custom provider resolution: %+v err=%v", records, err)
	}
}

func TestAidDDEVPhaseAppLifecycleAndHookDriftProtection(t *testing.T) {
	makeEnv := func(t *testing.T, h *ddevHarness, facts adapters.DDEVSourceFacts) *SurfaceContext {
		t.Helper()
		return &SurfaceContext{
			Path:  filepath.Dir(h.bin("ddev")),
			facts: func(string) adapters.DDEVSourceFacts { return facts },
			manager: func() (ddevManager, bool) {
				resolved, sum, err := newFileHasher().sum(h.bin("ddev"), true)
				if err != nil {
					t.Fatal(err)
				}
				return ddevManager{executable: h.bin("ddev"), resolved: resolved, sum: sum, version: ddevVersion}, true
			},
		}
	}

	t.Run("default skip_hooks=true uses fixed ddev --skip-hooks exec --service=web --raw and single-URL gates PhaseApp", func(t *testing.T) {
		h := newDDEVHarness(t)
		facts := adapters.DDEVSourceFacts{
			Name: "synthetic-project", Registered: true, Decided: true, LocalOnly: true, HooksAbsent: false,
			TLD: "ddev.site", HTTPPort: "80", HTTPSPort: "443", WebCommands: map[string]bool{"custom-app": true}, WebMountClean: true, Digest: "digest-default",
		}
		proj := ProjectRoot{ID: "project:site", RecordKey: "project:site@site", Root: h.root}
		decl := aidServerDecl{id: "web", label: "Web DDEV", serverType: ManagerDDEV, webCommand: "custom-app", skipHooks: true}
		record := buildAidDDEVRecord(proj, decl, facts, makeEnv(t, h, facts))
		if record.hasPhaseEndpoints(PhaseEnvironment) || !record.hasPhaseEndpoints(PhaseApp) {
			t.Fatalf("single default URL must gate PhaseApp only: %+v", record.Readiness)
		}
		h.source.set([]Installed{record}, nil)
		h.observer.set(func(o *ddevObservation) { o.HooksAbsent = false; o.Inputs = facts.Digest })
		h.supervise()

		var spawnedArgs [][]string
		primaryURL := "https://synthetic-project.ddev.site/"
		h.processes.prepare = func(l launch, c *fakeChild) {
			spawnedArgs = append(spawnedArgs, append([]string(nil), l.Args...))
			switch {
			case len(l.Args) >= 2 && l.Args[1] == "start":
				// Note: primaryURL does NOT answer yet! PhaseEnvironment succeeds via webHealthy alone.
				h.observer.set(func(o *ddevObservation) {
					o.Containers = []ddevContainer{container(0, "web", "running", "healthy")}
				})
				c.exit(true, true)
			case len(l.Args) >= 2 && l.Args[1] == "exec":
				h.ready(primaryURL)
				c.onSignal = func(c *fakeChild, _ syscall.Signal) {
					h.vacant(primaryURL)
					c.exit(true, true)
				}
			case len(l.Args) >= 2 && l.Args[1] == "stop":
				h.observer.set(func(o *ddevObservation) { o.Containers = nil })
				h.vacant(primaryURL)
				c.exit(true, true)
			}
		}

		if _, err := h.act(record.ID, ActionStart); err != nil {
			t.Fatalf("start: %v", err)
		}
		running := h.await(record.ID, "running", settled(StateRunning))
		if running.Readiness != ReadinessReady || running.URL != primaryURL || !running.CanStop ||
			len(running.Phases) != 2 || running.Phases[1].ID != PhaseApp || running.Phases[1].State != StateRunning {
			t.Fatalf("running phase-app entry: %+v", running)
		}
		if _, err := h.act(record.ID, ActionStop); err != nil {
			t.Fatalf("stop: %v", err)
		}
		h.await(record.ID, "stopped", settled(StateStopped))

		wantArgs := [][]string{
			{"--skip-hooks", "start"},
			{"--skip-hooks", "exec", "--service=web", "--raw", "--", "/var/www/html/.ddev/commands/web/custom-app"},
			{"--skip-hooks", "stop"},
		}
		if !reflect.DeepEqual(spawnedArgs, wantArgs) {
			t.Fatalf("skip_hooks:true args=%v want %v", spawnedArgs, wantArgs)
		}
	})

	t.Run("skip_hooks=false downgrades owned Stop to --skip-hooks stop if hook inputs drift after Start", func(t *testing.T) {
		h := newDDEVHarness(t)
		facts := adapters.DDEVSourceFacts{
			Name: "synthetic-project", Registered: true, Decided: true, LocalOnly: true, HooksAbsent: false,
			TLD: "ddev.site", HTTPPort: "80", HTTPSPort: "443", WebCommands: map[string]bool{"custom-app": true}, WebMountClean: true, Digest: "digest-before",
		}
		proj := ProjectRoot{ID: "project:site", RecordKey: "project:site@site", Root: h.root}
		decl := aidServerDecl{
			id: "web", label: "Web DDEV", serverType: ManagerDDEV, webCommand: "custom-app", skipHooks: false,
			health: []string{"/healthz", "/app"}, healthSet: true,
		}
		record := buildAidDDEVRecord(proj, decl, facts, makeEnv(t, h, facts))
		h.source.set([]Installed{record}, nil)
		h.observer.set(func(o *ddevObservation) { o.HooksAbsent = false; o.Inputs = facts.Digest })
		h.supervise()

		var spawnedArgs [][]string
		envHealth := "https://synthetic-project.ddev.site/healthz"
		appHealth := "https://synthetic-project.ddev.site/app"
		h.processes.prepare = func(l launch, c *fakeChild) {
			spawnedArgs = append(spawnedArgs, append([]string(nil), l.Args...))
			last := l.Args[len(l.Args)-1]
			switch {
			case last == "start":
				h.observer.set(func(o *ddevObservation) {
					o.Containers = []ddevContainer{container(0, "web", "running", "healthy")}
				})
				h.ready(envHealth)
				c.exit(true, true)
			case strings.HasSuffix(last, "/custom-app"):
				h.ready(appHealth)
				c.onSignal = func(c *fakeChild, _ syscall.Signal) {
					h.vacant(appHealth)
					c.exit(true, true)
				}
			case last == "stop":
				h.observer.set(func(o *ddevObservation) { o.Containers = nil })
				h.vacant(envHealth, appHealth)
				c.exit(true, true)
			}
		}

		if _, err := h.act(record.ID, ActionStart); err != nil {
			t.Fatalf("start: %v", err)
		}
		h.await(record.ID, "running", settled(StateRunning))

		// Simulate a hook file added or modified after Start!
		h.observer.set(func(o *ddevObservation) { o.Inputs = "digest-after-hook-added" })

		if _, err := h.act(record.ID, ActionStop); err != nil {
			t.Fatalf("stop: %v", err)
		}
		h.await(record.ID, "stopped", settled(StateStopped))

		wantArgs := [][]string{
			{"start"},
			{"exec", "--service=web", "--raw", "--", "/var/www/html/.ddev/commands/web/custom-app"},
			{"--skip-hooks", "stop"},
		}
		if !reflect.DeepEqual(spawnedArgs, wantArgs) {
			t.Fatalf("hook-drifted stop args=%v want %v", spawnedArgs, wantArgs)
		}
	})
}

func TestExtensionManifestUsesVerifiedInputAndNativeValidation(t *testing.T) {
	requireNativeCatalogue(t)
	tree := newSourceTree(t)
	root := tree.project("extension", "")
	tree.publish()
	cfg := Config{Home: tree.base}
	calls := 0
	decode := func(data []byte) ([]byte, error) {
		calls++
		return data, nil
	}
	if err := cfg.UseExtensionManifest("../extension.aid.yml", decode); err == nil {
		t.Fatal("accepted path traversal")
	}
	if err := cfg.UseExtensionManifest("team.aid.yml", decode); err != nil {
		t.Fatal(err)
	}
	if err := cfg.UseCatalogue(tree.catalogue); err != nil {
		t.Fatal(err)
	}
	source := cfg.Source.(*catalogueSource)
	t.Cleanup(source.Close)
	name := filepath.Join(root, "team.aid.yml")
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(count, decodeCalls int) {
		t.Helper()
		records, err := source.Resolve()
		servers := 0
		for _, record := range records {
			if record.problem == "" {
				servers++
			}
		}
		if err != nil || servers != count || calls != decodeCalls {
			t.Fatalf("got %d servers, %d decoder calls, error %v", servers, calls, err)
		}
	}
	write(name, "servers:\n  - id: preview\n    url: http://127.0.0.1:39197/\n    command: test-preview\n")
	check(1, 1)
	if err := os.Chmod(name, 0666); err != nil {
		t.Fatal(err)
	}
	check(0, 1)
	if err := os.Chmod(name, 0600); err != nil {
		t.Fatal(err)
	}
	write(name, "servers:\n  - id: preview\n    url: http://127.0.0.1:39197/\n    command: test-preview\n    cwd: ../escape\n")
	check(0, 2)
	write(filepath.Join(root, ".aid.yml"), "disabled: true\nservers: []\n")
	check(0, 2)
}

// An unusable manifest is named with a fixed note, offers nothing, repeats
// nothing of the file and never lets another source take its place.
func TestUnusableManifestIsShownWithAFixedReason(t *testing.T) {
	requireNativeCatalogue(t)
	const secret = "synthetic-private-value"
	server := "servers:\n  - id: " + secret + "\n    url: http://127.0.0.1:39190/\n"
	cases := map[string]struct {
		body, note string
		mode       os.FileMode
		servers    int
	}{
		"syntax":   {"servers: [" + secret, noteManifestSyntax, 0600, 0},
		"field":    {server + "    command: a\n    " + secret + ": 1\n", noteManifestField, 0600, 0},
		"value":    {server + "    command: a\n    start_seconds: " + secret + "\n", noteManifestInvalid, 0600, 0},
		"writable": {server + "    command: a\n", noteManifestFile, 0666, 0},
		"cwd":      {server + "    command: a\n    cwd: " + secret + "\n", noteManifestCwd, 0600, 0},
		"address":  {"servers:\n  - id: dev\n    url: https://" + secret + ".example/\n    command: a\n", noteManifestAddress, 0600, 0},
		"manager":  {server + "    command: ddev start " + secret + "\n", noteManifestManager, 0600, 0},
		"one of two": {server + "    command: a\n    cwd: " + secret + "\n  - id: dev\n    url: http://127.0.0.1:39191/\n    command: b\n",
			noteManifestCwd, 0600, 1},
		"disabled": {"disabled: true\n", "", 0600, 0},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			tree := newSourceTree(t)
			// A usable PROJECT.yml stays below the broken .aid.yml.
			root := tree.project("shop", "schema: cag-project/2\nname: shop\ncatalogue:\n  id: shop\n  summary: Synthetic project\nsurfaces:\n  - id: web\n    url: http://127.0.0.1:39192/\n    up: npm run fallback\n")
			path := filepath.Join(root, aidManifestPrimary)
			if err := os.WriteFile(path, []byte(c.body), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, c.mode); err != nil {
				t.Fatal(err)
			}
			records, err := tree.source().Resolve()
			if err != nil {
				t.Fatal(err)
			}
			h := newSourceHarness(t)
			h.source.set(records, nil)
			view := h.supervise().View(context.Background())
			servers, problems := 0, []Entry{}
			for _, entry := range view.Enrollments {
				if entry.SurfaceID == aidManifestPrimary {
					problems = append(problems, entry)
				} else {
					servers++
				}
				if entry.SurfaceID == "web" {
					t.Error("another source took the place of a broken .aid.yml")
				}
			}
			if servers != c.servers {
				t.Errorf("servers = %d, want %d", servers, c.servers)
			}
			if c.note == "" {
				if len(problems) != 0 {
					t.Errorf("a disabled manifest is no problem: %+v", problems)
				}
				return
			}
			if len(problems) != 1 {
				t.Fatalf("problems = %+v", problems)
			}
			got := problems[0]
			if !reflect.DeepEqual(got.Notes, []string{c.note}) || got.Label != aidManifestPrimary || got.State != StateUnknown || got.CanStart || got.CanStop ||
				got.URL != "" || got.Reason != ReasonSourceUnavailable || got.Message != Message(ReasonSourceUnavailable) {
				t.Errorf("problem entry = %+v", got)
			}
			got.ID, got.RecordKey = "", ""
			if text := fmt.Sprintf("%+v", got); strings.Contains(text, secret) || strings.Contains(text, root) {
				t.Errorf("the entry repeats the file or its path: %s", text)
			}
			if !validWireEnvelope(view) {
				t.Error("the view is outside the wire contract")
			}
			if _, err := h.s.Act(context.Background(), Action{ID: problems[0].ID, Action: ActionStart, Epoch: view.Epoch}); err == nil {
				t.Error("a problem entry accepted Start")
			}
		})
	}
}

// A project folder that cannot be opened is claimed, and no file is named.
func TestUnreadableProjectFolderNamesNoManifest(t *testing.T) {
	requireNativeCatalogue(t)
	tree := newSourceTree(t)
	root := tree.project("shop", "")
	if err := os.Chmod(root, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0700) })
	records, err := tree.source().Resolve()
	if err != nil || len(records) != 1 {
		t.Fatalf("records = %+v, error = %v", records, err)
	}
	if got := records[0]; got.problem != noteProjectFolder || got.Label != projectFolderLabel || len(got.problem) > 80 {
		t.Errorf("problem = %q under %q", got.problem, got.Label)
	}
}
