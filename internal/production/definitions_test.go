package production

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jochenrieger/aid/internal/catalogueprovider"
	"github.com/jochenrieger/aid/internal/state"
	"github.com/jochenrieger/aid/internal/work"
)

func TestV3DefinitionsExactSelectorsRootOrderAndControlSeparation(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := newWorld(t)
	w.install()
	for _, mode := range []string{"none", "external", "bundled"} {
		s := w.spec(Dashboard)
		s.Version = 3
		s.Mode = mode
		want := []string{s.Binary(Dashboard), "serve", "--port", "3140", "--state-dir", s.State, "--catalogue-mode", mode}
		if mode == "none" {
			s.Catalogue = ""
		} else {
			s.Producer = producerA
			if mode == "bundled" {
				s.Catalogue, _ = catalogueprovider.CatalogueDirectory(s.State, s.Producer)
				s.WorkspaceRoot = "/synthetic/workspace"
			}
			want = append(want, "--work-catalogue", s.Catalogue)
			if mode == "bundled" {
				want = append(want, "--workspace-root", s.WorkspaceRoot)
			}
			want = append(want, "--catalogue-producer", s.Producer)
		}
		want = append(want, "--tailscale-path", s.Tailscale, "--history", "on")
		data, err := RenderDefinition(w.h.Paths, Dashboard, s)
		if err != nil {
			t.Fatal(err)
		}
		args, err := DefinitionArguments(data)
		if err != nil || !reflect.DeepEqual(args[8:], want) {
			t.Fatal("wrong v3 argv", args, err)
		}
		got, err := ParseDefinition(data, w.h.Paths, Dashboard)
		if err != nil || !reflect.DeepEqual(got, s) {
			t.Fatal("v3 round trip", got, err)
		}
		for _, edit := range [][]byte{
			bytes.Replace(data, []byte("<integer>3</integer>"), []byte("<integer>2</integer>"), 1),
			bytes.Replace(data, []byte("--catalogue-producer"), []byte("--workspace-root"), 1),
		} {
			if bytes.Equal(edit, data) || mode == "none" {
				continue
			}
			if _, err := ParseDefinition(edit, w.h.Paths, Dashboard); err == nil {
				t.Fatal("unsupported selection accepted")
			}
		}
		c := w.spec(Control)
		c.Version = 3
		c.Catalogue = s.Catalogue
		if c.Catalogue == "" {
			c.Mode = "none"
		} else {
			c.Mode = "external"
		}
		controlData, err := RenderDefinition(w.h.Paths, Control, c)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(controlData, []byte("catalogue-producer")) || bytes.Contains(controlData, []byte("workspace-root")) {
			t.Fatal("control received dashboard selectors")
		}
		if _, err := ParseDefinition(controlData, w.h.Paths, Control); err != nil {
			t.Fatal(err)
		}
		c.Producer = producerA
		if _, err := RenderDefinition(w.h.Paths, Control, c); err == nil {
			t.Fatal("control producer accepted")
		}
	}
}

func TestApplySetupParserRequiresExactCanonicalRevision(t *testing.T) {
	for _, args := range [][]string{{"apply-setup"}, {"apply-setup", "--revision"}, {"apply-setup", "--revision", ""}, {"apply-setup", "--revision", "0"}, {"apply-setup", "--revision", "01"}, {"apply-setup", "--revision", "+1"}, {"apply-setup", "--revision", "1.0"}, {"apply-setup", "--revision", "1e3"}, {"apply-setup", "--revision=1"}, {"apply-setup", "--setup-revision", "1"}, {"apply-setup", "--revision", "9007199254740992"}, {"apply-setup", "--revision", "1", "--source"}, {"apply-setup", "--revision", "1", "--revision", "1"}} {
		if _, err := ParseOptions(args); err == nil {
			t.Fatal("invalid apply arguments accepted", args)
		}
	}
	for _, n := range []string{"1", "7", "9007199254740991"} {
		if o, err := ParseOptions([]string{"apply-setup", "--revision", n}); err != nil || o.SetupRevision == 0 {
			t.Fatal(n, err)
		}
	}
}

func TestDefinitionFormsAndWholeObjectRefusal(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := newWorld(t)
	w.install()
	for _, j := range jobs {
		for _, version := range []int{1, 2} {
			for _, mode := range []string{"none", "external"} {
				if version == 1 && mode == "none" {
					continue
				}
				s := w.spec(j)
				s.Version = version
				s.Mode = mode
				if mode == "none" {
					s.Catalogue = ""
					s.Tailscale = ""
				}
				data, e := RenderDefinition(w.h.Paths, j, s)
				if e != nil {
					t.Fatal(e)
				}
				got, e := ParseDefinition(data, w.h.Paths, j)
				if e != nil || got.Mode != mode || got.Version != version || got.Env["PATH"] != w.tools {
					t.Fatal("round trip", e)
				}
				args, e := DefinitionArguments(data)
				if e != nil {
					t.Fatal(e)
				}
				if args[0] != "/usr/bin/env" || args[1] != "-i" || args[8] != s.Binary(j) {
					t.Fatal(args)
				}
				if version == 1 && len(args) != map[Job]int{Dashboard: 20, Control: 14}[j] {
					t.Fatal("v1 argv shape", args)
				}
				for name, edited := range map[string][]byte{
					"extra property":      bytes.Replace(data, []byte("</dict>\n</plist>"), []byte("<key>Umask</key><integer>63</integer></dict>\n</plist>"), 1),
					"invalid port":        bytes.ReplaceAll(data, []byte("<string>3140</string>"), []byte("<string>99999</string>")),
					"duplicate label":     bytes.Replace(data, []byte("</dict>\n</plist>"), []byte("<key>Label</key><string>extra</string></dict>\n</plist>"), 1),
					"extra root":          append(append([]byte{}, data...), []byte("<plist><dict/></plist>")...),
					"remote env selector": bytes.Replace(data, []byte("<string>-i</string>"), []byte("<string>-S</string>"), 1),
					"wrong history":       bytes.ReplaceAll(data, []byte("<string>on</string>"), []byte("<string>off</string>")),
				} {
					if bytes.Equal(data, edited) {
						continue
					}
					if _, e = ParseDefinition(edited, w.h.Paths, j); e == nil {
						t.Fatal("accepted", name, j, version, mode)
					}
				}
			}
		}
	}
	s := w.spec(Dashboard)
	s.Mode = "bundled"
	if _, e := RenderDefinition(w.h.Paths, Dashboard, s); e == nil {
		t.Fatal("bundled form accepted before U5")
	}
}
func TestFirstV2UpdateKeepsLegacyBytesVerbatimAndRollbackPreflights(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := newWorld(t)
	w.install()
	s := w.spec(Dashboard)
	s.Version = 1
	data, e := RenderDefinition(w.h.Paths, Dashboard, s)
	if e != nil {
		t.Fatal(e)
	}
	// Unusual whitespace and an ordinary XML comment are legal old bytes. They
	// must survive without a decode/re-encode through either update or rollback.
	data = bytes.Replace(data, []byte("<dict>"), []byte("<!-- legacy operator bytes -->\n\t<dict>"), 1)
	put(t, w.h.Paths.Definition(Dashboard), data, 0644)
	os.Remove(filepath.Join(s.Release, "manifest.json"))
	if e = w.update(Dashboard); e != nil {
		t.Fatal(e)
	}
	if !bytes.Equal(data, w.bytes(w.h.Paths.Previous(Dashboard))) {
		t.Fatal("v1 bytes normalized")
	}
	w.legacy = true
	if e = w.runOpts(Options{Command: "rollback", Job: Dashboard}); e != nil {
		t.Fatal(e)
	}
	if !bytes.Equal(data, w.bytes(w.h.Paths.Definition(Dashboard))) {
		t.Fatal("v1 rollback bytes changed")
	}
	// Malformed capabilities must refuse before any bootout, even with a valid
	// version label. The previous definition remains the deliberate target.
	w.legacy = false
	w.badCapabilities = Dashboard
	w.calls = nil
	if e = w.runOpts(Options{Command: "rollback", Job: Dashboard}); e == nil || w.launched() {
		t.Fatal("rollback did not preflight target", e)
	}
}
func TestCapabilitiesRequireSpecificLegacyEvidence(t *testing.T) {
	requireNativeReleaseDirectory(t)
	for _, j := range jobs {
		usage := "AID: usage: dashboard serve [options] | history clear [--state-dir DIR] [--yes] | version\n"
		code, wrongCode := 1, 2
		if j == Control {
			usage, code, wrongCode = legacyControlUsage, 2, 1
		}
		rev := revA[:12]
		valid, _ := json.Marshal(Capabilities{"aid.capabilities/1", j.Binary(), &rev, []int{1, 2}, []string{"none", "external"}, true, false})
		cases := map[string]Result{
			"wrong exit":       {Code: wrongCode, Stderr: usage},
			"wrong usage":      {Code: code, Stderr: usage + "unexpected\n"},
			"stdout noise":     {Code: code, Stdout: "unexpected\n", Stderr: usage},
			"usage success":    {Stderr: usage},
			"arbitrary exit":   {Code: 1, Stderr: "failed"},
			"home failure":     {Code: 1, Stderr: "aid-control: $HOME is not defined\n"},
			"crash":            {Code: -1},
			"timeout":          {Code: code, Stderr: usage, Err: context.DeadlineExceeded},
			"malformed":        {Stdout: `{"schema":"aid.capabilities/1"`},
			"nonzero JSON":     {Code: code, Stdout: string(valid), Stderr: usage},
			"duplicate":        {Stdout: `{"schema":"wrong","schema":"aid.capabilities/1"}`},
			"oversized":        {Stdout: strings.Repeat("x", ProbeLimit+1)},
			"oversized stderr": {Code: code, Stderr: strings.Repeat("x", ProbeLimit+1)},
		}
		for name, result := range cases {
			t.Run(string(j)+"/"+name, func(t *testing.T) {
				w := newWorld(t)
				w.install()
				s := w.spec(j)
				run := w.h.Run
				probes := 0
				w.h.Run = func(ctx context.Context, c Command) Result {
					if len(c.Args) == 1 && c.Args[0] == "capabilities" {
						probes++
						return result
					}
					return run(ctx, c)
				}
				if _, e := w.op.probeCapabilities(context.Background(), j, s); e == nil || probes != 1 {
					t.Fatal("unsafe legacy fallback accepted or failure retried", e, probes)
				}
			})
		}
	}
	w := newWorld(t)
	w.install()
	s := w.spec(Dashboard)
	w.legacy = true
	c, e := w.op.probeCapabilities(context.Background(), Dashboard, s)
	if e != nil || len(c.DefinitionVersions) != 1 || c.DefinitionVersions[0] != 1 || c.OptionalTailscale {
		t.Fatal("known v1 fallback", e)
	}
	// A valid object containing unsupported/duplicate modes is not guessed.
	r := s.Revision()
	cap := Capabilities{"aid.capabilities/1", "dashboard", &r, []int{1, 2}, []string{"none", "none"}, true, false}
	b, _ := json.Marshal(cap)
	run := w.h.Run
	w.h.Run = func(ctx context.Context, c Command) Result {
		if c.Args[0] == "capabilities" {
			return Result{Stdout: string(b)}
		}
		return run(ctx, c)
	}
	if _, e = w.op.probeCapabilities(context.Background(), Dashboard, s); e == nil {
		t.Fatal("duplicate capability accepted")
	}
}

func TestControlCapabilitiesRejectInvalidAccountHome(t *testing.T) {
	requireNativeReleaseDirectory(t)
	for _, home := range []string{"", "relative", "/synthetic/../home", "/synthetic\nhome", "/synthetic\x00home"} {
		t.Run(home, func(t *testing.T) {
			w := newWorld(t)
			w.install()
			s := w.spec(Control)
			w.h.Account.Home = home
			run := w.h.Run
			probed := false
			w.h.Run = func(ctx context.Context, c Command) Result {
				if c.Args[0] == "capabilities" {
					probed = true
				}
				return run(ctx, c)
			}
			if _, e := w.op.probeCapabilities(context.Background(), Control, s); e == nil || probed {
				t.Fatal("unsafe account HOME reached capability probe", e)
			}
		})
	}
}

func TestCombinedUpdatePreflightsLegacyControlDefaultState(t *testing.T) {
	requireNativeReleaseDirectory(t)
	for _, noisy := range []bool{false, true} {
		name := "exact usage"
		if noisy {
			name = "stdout noise"
		}
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.install()
			old := map[Job][]byte{}
			for _, j := range jobs {
				s := w.spec(j)
				s.Version = 1
				data, e := RenderDefinition(w.h.Paths, j, s)
				if e != nil {
					t.Fatal(e)
				}
				put(t, w.h.Paths.Definition(j), data, 0644)
				old[j] = data
			}
			s := w.spec(Control)
			if e := os.Remove(filepath.Join(s.Release, "manifest.json")); e != nil {
				t.Fatal(e)
			}
			helper := legacyControlHelper(t, w.base, s.Revision())
			w.legacy = true
			run := w.h.Run
			probes := 0
			w.h.Run = func(ctx context.Context, c Command) Result {
				if c.Binary == s.Binary(Control) && len(c.Args) == 1 && c.Args[0] == "capabilities" {
					probes++
					c.Binary = helper
					// Deliberate authored shell substitution: detach the production
					// held native-copy route instead of adding a pathname fallback.
					c.Directory, c.Executable = nil, nil
					r := runCommand(ctx, c)
					if noisy {
						r.Stdout = "unexpected\n"
					}
					return r
				}
				return run(ctx, c)
			}
			w.calls = nil
			e := w.update("")
			if probes == 0 || noisy && (e == nil || w.launched()) || !noisy && e != nil {
				t.Fatal("combined update did not enforce legacy preflight", e, probes)
			}
			for _, j := range jobs {
				if noisy {
					if !bytes.Equal(old[j], w.bytes(w.h.Paths.Definition(j))) {
						t.Fatal("failed preflight changed a definition", j)
					}
				} else if w.spec(j).Version != 2 || w.spec(j).Revision() != revB[:12] || !bytes.Equal(old[j], w.bytes(w.h.Paths.Previous(j))) {
					t.Fatal("legacy update did not retain old bytes and install v2", j)
				}
			}
		})
	}
}

func TestCanonicalReaderBoundsAndDuplicateKeys(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := newWorld(t)
	w.install()
	data := w.bytes(w.h.Paths.Definition(Dashboard))
	for name, b := range map[string][]byte{
		"size":             bytes.Repeat([]byte(" "), DefinitionLimit+1),
		"entity":           []byte(`<!DOCTYPE plist [<!ENTITY a "value">]><plist><dict/></plist>`),
		"nested shadow":    bytes.Replace(data, []byte("<dict>"), []byte("<dict><key>Other</key><dict><key>ProgramArguments</key><array/></dict>"), 1),
		"duplicate nested": bytes.Replace(data, []byte("<key>SuccessfulExit</key>"), []byte("<key>SuccessfulExit</key><false/><key>SuccessfulExit</key>"), 1),
		"namespace":        bytes.Replace(data, []byte("<dict>"), []byte("<dict xmlns=\"urn:untrusted\">"), 1),
	} {
		if _, e := ParseDefinition(b, w.h.Paths, Dashboard); e == nil {
			t.Fatal("accepted", name)
		}
	}
}

func TestDefinitionReadsRequireInstalledModes(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := newWorld(t)
	w.install()
	active := w.h.Paths.Definition(Dashboard)
	previous := w.h.Paths.Previous(Dashboard)
	data := w.bytes(active)
	for _, tc := range []struct {
		path          string
		valid, edited os.FileMode
	}{{active, 0644, 0640}, {previous, 0600, 0400}} {
		put(t, tc.path, data, tc.valid)
		if _, _, err := w.op.readDefinition(Dashboard, tc.path); err != nil {
			t.Fatalf("reading %04o definition: %v", tc.valid, err)
		}
		if err := os.Chmod(tc.path, tc.edited); err != nil {
			t.Fatal(err)
		}
		if _, _, err := w.op.readDefinition(Dashboard, tc.path); err == nil {
			t.Fatalf("accepted edited mode %04o", tc.edited)
		}
	}
}

func TestSocketDefinition(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := newWorld(t)
	w.install()
	s := w.spec(Dashboard)
	s.Version, s.Port = 4, 43140
	p := w.h.Paths
	data, err := RenderDefinition(p, Dashboard, s)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseDefinition(data, p, Dashboard)
	if err != nil || !reflect.DeepEqual(got, s) {
		t.Fatal(got, err)
	}
	for _, edit := range [][2]string{{"127.0.0.1", "0.0.0.0"}, {"IPv4", "IPv6"}, {"stream", "dgram"}, {"Sockets", "Ignored"}, {"Listeners", "Unexpected"}, {"SockServiceName</key>\n<string>43140", "SockServiceName</key>\n<string>43141"}, {"--launchd-socket", "--unknown"}} {
		bad := bytes.Replace(data, []byte(edit[0]), []byte(edit[1]), 1)
		if _, err := ParseDefinition(bad, p, Dashboard); err == nil {
			t.Fatal("accepted", edit)
		}
	}
}

func TestSocketMigration(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := setupWorld(t, "none")
	if err := w.apply(7); err != nil {
		t.Fatal(err)
	}
	s := w.spec(Dashboard)
	if s.Version != 3 {
		t.Fatal(s)
	}
	w.socketRevision = revB
	w.calls = nil
	if err := w.update(Dashboard); err != nil {
		t.Fatal(err)
	}
	if w.spec(Dashboard).Version != 4 || strings.Count(strings.Join(w.calls, "\n"), "launchctl bootout") != 1 {
		t.Fatal(w.calls)
	}
	w.calls = nil
	saved := filepath.Join(w.h.Paths.State, state.BrowserSessionsName)
	put(t, saved, []byte("saved sessions"), 0600)
	if err := w.runOpts(Options{Command: "rollback", Job: Dashboard}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(s, w.spec(Dashboard)) || exists(saved) || !w.loaded[Dashboard] || strings.Count(strings.Join(w.calls, "\n"), "launchctl bootout") != 1 {
		t.Fatal("failed to restore the previous definition after sign-out", w.calls)
	}
}

func socketWorld(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.selectedCapabilities = true
	w.socketRevision = revA
	w.stubSocketReadiness()
	w.install()
	w.calls = nil
	return w
}

func (w *world) stubSocketReadiness() {
	put(w.t, filepath.Join(w.h.Paths.State, "auth.token"), []byte(setupHost+"\n"), 0600)
	w.h.Runtime = func(ctx context.Context, token string) (*RuntimeProof, error) {
		s := w.spec(Dashboard)
		reader := work.New(work.Config{Directory: s.Catalogue})
		defer reader.Close()
		source, _ := reader.SourceContext()
		return &RuntimeProof{Schema: "aid.setup-runtime/1", Mode: s.Mode, Launch: s.Revision() + "." + itoa(w.dashboardPID), CatalogueContext: &source, RegistrationConfirmed: s.Mode == "none"}, nil
	}
}

func TestSocketActivationKeepsLoadedJob(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := socketWorld(t)
	p := w.h.Paths
	w.h.ProbePort = func(context.Context) bool { t.Fatal("probed a held port"); return false }
	saved := filepath.Join(p.State, "browser-sessions.json")
	put(t, saved, []byte("kept"), 0600)
	original := w.spec(Dashboard)
	if original.Version != 4 || w.spec(Control).Version == 4 {
		t.Fatal("wrong versions")
	}
	if err := w.update(Dashboard); err != nil {
		t.Fatal(err)
	}
	if err := w.runOpts(Options{Command: "rollback", Job: Dashboard}); err != nil {
		t.Fatal(err)
	}
	if err := w.runOpts(Options{Command: "restart", Job: Dashboard, NoTailscale: true, TailscaleSet: true}); err != nil {
		t.Fatal(err)
	}
	if w.spec(Dashboard).Tailscale != "" {
		t.Fatal("restart did not change configuration")
	}
	if err := w.runOpts(Options{Command: "restart", Job: Dashboard}); err != nil {
		t.Fatal(err)
	}
	w.failReady = Dashboard
	if err := w.update(Dashboard); err == nil {
		t.Fatal("failed activation succeeded")
	}
	link, err := os.Readlink(p.dashboardEntry())
	if err != nil || link != original.Binary(Dashboard) || w.spec(Dashboard).Release != original.Release || string(w.bytes(saved)) != "kept" {
		t.Fatal("recovery failed", link, err)
	}
	calls := strings.Join(w.calls, "\n")
	if strings.Contains(calls, "bootout") || strings.Contains(calls, "bootstrap") || strings.Count(calls, "launchctl kickstart") != 6 {
		t.Fatal(calls)
	}
	if ok, err := w.op.selectedReady(t.Context(), Dashboard, w.spec(Dashboard), "99999"); err != nil || ok {
		t.Fatal("stale PID accepted", err)
	}
	w.out.Reset()
	if err := w.runOpts(Options{Command: "status", JSON: true}); err != nil || !strings.Contains(w.out.String(), `"definitionVersion":4`) {
		t.Fatal(err, w.out.String())
	}
}

func TestRevokeBeforeDashboardBootout(t *testing.T) {
	requireNativeReleaseDirectory(t)
	for _, action := range []string{"port", "remove", "purge", "unsafe", "live", "unreachable"} {
		t.Run(action, func(t *testing.T) {
			w := socketWorld(t)
			file := filepath.Join(w.h.Paths.State, "browser-sessions.json")
			put(t, file, []byte("saved sessions"), 0600)
			if action == "unsafe" {
				if err := os.Chmod(file, 0644); err != nil {
					t.Fatal(err)
				}
			}
			revoked := false
			if action == "live" || action == "unreachable" {
				put(t, filepath.Join(w.h.Paths.State, "instance.lock"), nil, 0600)
				lock, err := state.LockLedger(w.h.Paths.State)
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Close()
				w.h.RevokeAll = func(ctx context.Context, port int, dir string) error {
					if action == "unreachable" {
						return context.DeadlineExceeded
					}
					revoked = port == w.spec(Dashboard).effectivePort() && dir == w.h.Paths.State
					return nil
				}
			}
			seen := false
			w.h.Run = func(ctx context.Context, c Command) Result {
				if c.Binary == "/bin/launchctl" && c.Args[0] == "bootout" && strings.HasSuffix(c.Args[1], Dashboard.Label()) {
					seen = true
					if exists(file) || action == "live" && !revoked {
						t.Fatal("released socket before deleting sessions")
					}
				}
				return w.run(ctx, c)
			}
			opts := Options{Command: "remove", Purge: action == "purge"}
			if action == "port" {
				w.h.ProbePortAt = func(ctx context.Context, port int) bool { return port == 43141 || w.health == nil }
				opts = Options{Command: "restart", Job: Dashboard, PortSet: true, Port: 43141}
			}
			err := w.runOpts(opts)
			if action == "unsafe" || action == "unreachable" {
				if err == nil || seen {
					t.Fatal("unsafe sessions allowed bootout")
				}
				return
			}
			if err != nil || !seen {
				t.Fatal(err, w.calls)
			}
		})
	}
}

func TestKickstartPID(t *testing.T) {
	for _, output := range []string{"123\n", " service spawned with pid: 123\r\n"} {
		if pid, err := kickstartPID(output); err != nil || pid != "123" {
			t.Fatal(output, pid, err)
		}
	}
	for _, output := range []string{"", "0", "-1", "+1", "1.2", "12\n34", "service spawned with pid: 0", "pid: 123", "123 extra", "service spawned with pid: 123\nmore", "2147483648"} {
		if _, err := kickstartPID(output); err == nil {
			t.Errorf("accepted %q", output)
		}
	}
}

func TestRestartUnloadedSocketJob(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := socketWorld(t)
	delete(w.loaded, Dashboard)
	w.health = nil
	saved := filepath.Join(w.h.Paths.State, state.BrowserSessionsName)
	put(t, saved, []byte("before manual unload"), 0600)
	w.h.Run = func(ctx context.Context, c Command) Result {
		if c.Binary == "/bin/launchctl" && c.Args[0] == "bootstrap" && exists(saved) {
			t.Fatal("bootstrapped with old sessions")
		}
		return w.run(ctx, c)
	}
	if err := w.runOpts(Options{Command: "restart", Job: Dashboard}); err != nil {
		t.Fatal(err)
	}
	calls := strings.Join(w.calls, "\n")
	if !w.loaded[Dashboard] || exists(saved) || strings.Contains(calls, "bootout") || strings.Count(calls, "launchctl kickstart") != 1 || strings.Count(calls, "launchctl bootstrap") != 1 {
		t.Fatal(calls)
	}
}

// Simulate state.Open taking the lock before a dashboard can serve HTTP.
// A failed start must be unwound even when revoke-all cannot answer.
func TestSilentDashboardRecovery(t *testing.T) {
	requireNativeReleaseDirectory(t)
	for _, tc := range []string{"install", "migration", "port", "remove", "purge", "legacy-remove", "responsive-respawn", "stuck-lock"} {
		t.Run(tc, func(t *testing.T) {
			var w *world
			switch tc {
			case "install":
				w = newWorld(t)
				w.selectedCapabilities = true
				w.socketRevision = revA
				w.stubSocketReadiness()
			case "migration", "legacy-remove":
				w = setupWorld(t, "none")
				if err := w.apply(7); err != nil {
					t.Fatal(err)
				}
				w.socketRevision = revB
			default:
				w = socketWorld(t)
			}
			p := w.h.Paths
			file := filepath.Join(p.State, state.BrowserSessionsName)
			put(t, filepath.Join(p.State, "instance.lock"), nil, 0600)
			var held *state.LedgerLock
			hang := func() {
				var err error
				held, err = state.LockLedger(p.State)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { held.Close() })
				put(t, file, []byte("session"), 0600)
				w.health = nil
			}
			recovering := tc == "install" || tc == "migration" || tc == "port"
			if recovering {
				w.failReady = Dashboard
			} else {
				hang()
			}
			revoked, kills, stopped := 0, 0, false
			w.h.RevokeAll = func(context.Context, int, string) error {
				revoked++
				if tc == "responsive-respawn" && revoked == 2 {
					return nil
				}
				return context.DeadlineExceeded
			}
			w.h.Run = func(ctx context.Context, c Command) Result {
				if c.Binary != "/bin/launchctl" || !strings.Contains(c.Args[len(c.Args)-1], Dashboard.Label()) {
					return w.run(ctx, c)
				}
				switch c.Args[0] {
				case "bootstrap":
					if stopped && exists(file) {
						t.Fatal("recovery bootstrap before sign-out")
					}
					r := w.run(ctx, c)
					if recovering && held == nil {
						hang()
					}
					return r
				case "kill":
					if recovering || tc == "legacy-remove" || !reflect.DeepEqual(c.Args, []string{"kill", "SIGKILL", w.op.dashboardTarget()}) || !w.loaded[Dashboard] {
						t.Fatal(c.Args)
					}
					kills++
					// The first replacement immediately reclaims the lock.
					if tc == "responsive-respawn" {
						w.health = &Health{Revision: revA}
					} else if kills == 2 && tc != "stuck-lock" {
						held.Close()
					}
					return Result{}
				case "bootout":
					if held != nil {
						stopped = true
						if recovering || tc == "legacy-remove" {
							put(t, file, []byte("last write on shutdown"), 0600)
							held.Close()
						} else if tc == "responsive-respawn" {
							if exists(file) || kills != 1 || revoked != 2 {
								t.Fatal("replacement must revoke sessions before bootout")
							}
							held.Close()
						} else {
							if exists(file) || kills != 2 {
								t.Fatal("released socket too soon")
							}
							if l, err := state.LockLedger(p.State); err != state.ErrStateDirectoryInUse {
								if l != nil {
									l.Close()
								}
								t.Fatal("lock not held through bootout", err)
							}
						}
					}
				}
				return w.run(ctx, c)
			}
			var err error
			switch tc {
			case "install":
				err = w.runOpts(Options{Command: "install", Bundle: w.bundle(revA), Path: w.tools, PathSet: true, Mode: "none"})
			case "migration":
				err = w.update(Dashboard)
			case "port":
				w.h.ProbePortAt = func(ctx context.Context, port int) bool { return port == 43141 || w.health == nil }
				err = w.runOpts(Options{Command: "restart", Job: Dashboard, PortSet: true, Port: 43141})
			default:
				err = w.runOpts(Options{Command: "remove", Purge: tc == "purge"})
			}
			if tc == "stuck-lock" {
				if err == nil || kills != 2 || stopped || !exists(file) || !w.loaded[Dashboard] {
					t.Fatal("lock timeout released job", err)
				}
				return
			}
			if !stopped || revoked == 0 || exists(file) || (err != nil) != recovering {
				t.Fatal("wrong recovery", stopped, revoked, err)
			}
			if tc == "migration" || tc == "port" {
				if !w.loaded[Dashboard] || w.health == nil || w.spec(Dashboard).Port != 0 || tc == "migration" && w.spec(Dashboard).Version != 3 {
					t.Fatal("prior job not restored", err)
				}
			} else if w.loaded[Dashboard] || exists(p.Definition(Dashboard)) || exists(p.Definition(Control)) {
				t.Fatal("retained job", err)
			}
		})
	}
}

func TestLegacyStartWaitsForStrictPortBind(t *testing.T) {
	for _, tc := range []string{"rollback", "migration-recovery"} {
		t.Run(tc, func(t *testing.T) {
			w := setupWorld(t, "none")
			if err := w.apply(7); err != nil {
				t.Fatal(err)
			}
			w.socketRevision = revB
			if tc == "rollback" {
				if err := w.runOpts(Options{Command: "update", Bundle: w.bundle(revB)}); err != nil {
					t.Fatal(err)
				}
			} else {
				w.failReady = Dashboard
			}
			bindChecks := 0
			w.h.ProbePortAt = func(context.Context, int) bool { return true }
			w.h.ProbePortBindAt = func(context.Context, int) bool {
				bindChecks++
				return bindChecks >= 3
			}
			origRun := w.h.Run
			w.h.Run = func(ctx context.Context, c Command) Result {
				if c.Binary == "/bin/launchctl" && len(c.Args) > 0 && c.Args[0] == "bootstrap" && strings.Contains(c.Args[len(c.Args)-1], Dashboard.Label()) {
					spec, _, err := w.op.readDefinition(Dashboard, w.h.Paths.Definition(Dashboard))
					if err == nil && spec.Version < 4 && bindChecks < 3 {
						t.Fatalf("bootstrapped legacy v%d dashboard before strict bind succeeded (%d checks)", spec.Version, bindChecks)
					}
				}
				return origRun(ctx, c)
			}
			if tc == "rollback" {
				if err := w.runOpts(Options{Command: "rollback", Job: Dashboard}); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := w.runOpts(Options{Command: "update", Bundle: w.bundle(revB)}); err == nil {
					t.Fatal("expected failed v3->v4 update")
				}
			}
			if bindChecks != 3 || !w.loaded[Dashboard] || w.spec(Dashboard).Version != 3 {
				t.Fatalf("expected 3 strict bind checks before restoring v3, got %d (loaded=%v v=%d)", bindChecks, w.loaded[Dashboard], w.spec(Dashboard).Version)
			}
		})
	}
}
