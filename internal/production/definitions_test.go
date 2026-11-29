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
