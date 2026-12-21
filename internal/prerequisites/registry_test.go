package prerequisites

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const home = "/Users/example"

var (
	dir  = Entry{Kind: Directory, Perm: 0755, Owner: 501, OwnerKnown: true}
	file = Entry{Kind: Regular, Perm: 0644, Owner: 501, OwnerKnown: true}
	exe  = Entry{Kind: Regular, Perm: 0755}
)

// freshMac has an account and nothing of AID, and no tool on its PATH.
func freshMac() *Synthetic {
	return &Synthetic{
		GOOS: "darwin", GOARCH: "arm64", Version: "26.0",
		User: Account{UID: 501, Home: home},
		Env:  map[string]string{"PATH": "/usr/bin:/bin"},
		Entries: map[string]Entry{
			"/Users":                              dir,
			home:                                  dir,
			home + "/Library":                     dir,
			home + "/Library/Application Support": dir,
			home + "/Library/LaunchAgents":        dir,
		},
	}
}

// installedMac is installed with a declared PATH that differs from the shell's.
func installedMac() *Synthetic {
	host := freshMac()
	state := home + "/Library/Application Support/ai-dashboard"
	host.Entries[state] = Entry{Kind: Directory, Perm: 0700, Owner: 501, OwnerKnown: true}
	host.Entries[state+"/auth.token"] = Entry{Kind: Regular, Perm: 0600, Owner: 501, OwnerKnown: true}
	dashboard := home + "/Library/LaunchAgents/local.aid.dashboard.plist"
	host.Entries[dashboard] = file
	host.Entries[home+"/Library/LaunchAgents/local.aid.control.plist"] = file
	host.Definitions = map[string][]string{dashboard: {
		"/usr/bin/env", "-i", "HOME=" + home, "USER=example", "LOGNAME=example", "PATH=/opt/tools/bin:/usr/bin", "LANG=en_US.UTF-8", "TMPDIR=/private/tmp/x",
		"/runtime/bin/dashboard", "serve", "--port", "3140", "--state-dir", state,
		"--work-catalogue", home + "/catalogue", "--tailscale-path", tailscaleApplication, "--history", "on",
	}}
	host.Entries[home+"/catalogue"] = dir
	host.Entries[home+"/catalogue/directory.json"] = file
	host.Entries[tailscaleApplication] = exe
	host.Entries["/Library/Developer/CommandLineTools"] = dir
	for _, tool := range []string{"git", "ddev"} {
		host.Entries["/opt/tools/bin/"+tool] = exe
	}
	host.Answers = map[string]string{"/opt/tools/bin/git": "git version 2.50.1 (Apple Git-155)"}
	return host
}

func byID(report Report) map[string]Result {
	out := map[string]Result{}
	for _, check := range report.Checks {
		out[check.ID] = check
	}
	return out
}

func TestFreshMacNeedsOnlyInstallationAndOptionalAbsenceNeverBlocks(t *testing.T) {
	host := freshMac()
	report := Run(context.Background(), host, nil)
	checks := byID(report)
	for _, id := range []string{"core.macos", "core.account"} {
		if checks[id].State != Ready || checks[id].Remedy != nil {
			t.Fatal(id, checks[id])
		}
	}
	for _, id := range []string{"core.state", "core.installation", "work.catalogue", "artifacts.git", "ddev.manager", "tailscale.app"} {
		if checks[id].State != NeedsSetup || checks[id].Remedy == nil || *checks[id].Remedy == "" {
			t.Fatal(id, checks[id])
		}
	}
	var blocking []string
	for _, check := range report.Blocking() {
		blocking = append(blocking, check.ID)
	}
	if strings.Join(blocking, " ") != "core.state core.installation" {
		t.Fatal("optional absence blocks", blocking)
	}
	if _, ok := checks["contributor.go"]; ok {
		t.Fatal("doctor's default selection includes contributor tools")
	}
	if len(host.Probed) != 0 {
		t.Fatal("a missing tool was probed", host.Probed)
	}
	installation, err := Inspect(host)
	if err != nil || !installation.Clean() || installation.State != Absent || installation.Paths.Token != home+"/Library/Application Support/ai-dashboard/auth.token" {
		t.Fatal(installation, err)
	}
}

func TestInstalledMacResolvesOnTheDeclaredPathAndNeverRunsDDEVOrTailscale(t *testing.T) {
	host := installedMac()
	report := Run(context.Background(), host, nil)
	for _, check := range report.Checks {
		if check.State != Ready {
			t.Fatal(check.ID, check.State, check.Observed)
		}
	}
	checks := byID(report)
	if _, exists := checks["artifacts.python"]; exists {
		t.Fatal("native Artifacts still declares Python")
	}
	if !strings.Contains(checks["artifacts.git"].Observed, "Git 2.50.1 at /opt/tools/bin/git") {
		t.Fatal(checks["artifacts.git"].Observed)
	}
	if !strings.Contains(checks["ddev.manager"].Observed, "not run") || !strings.Contains(checks["tailscale.app"].Observed, "configured at") {
		t.Fatal("found tools are not reported as unchecked", checks["ddev.manager"], checks["tailscale.app"])
	}
	for _, probe := range host.Probed {
		if strings.Contains(probe, "ddev") || strings.Contains(probe, "ailscale") || strings.Contains(probe, "docker") || strings.Contains(probe, "python") {
			t.Fatal("doctor ran", probe)
		}
	}
	if strings.Contains(checks["core.state"].Observed, "never read") == false {
		t.Fatal("the token file is not described as unread", checks["core.state"].Observed)
	}
}

func TestVersionAndShimBoundaries(t *testing.T) {
	host := installedMac()
	delete(host.Entries, "/opt/tools/bin/git")
	host.Entries["/usr/bin/git"] = exe
	delete(host.Entries, "/Library/Developer/CommandLineTools")
	checks := byID(Run(context.Background(), host, []Capability{Artifacts}))
	if checks["artifacts.git"].State != NeedsSetup || !strings.Contains(checks["artifacts.git"].Observed, "not run") {
		t.Fatal(checks["artifacts.git"])
	}
	for _, probe := range host.Probed {
		if strings.HasPrefix(probe, "/usr/bin/git") {
			t.Fatal("the Command Line Tools shim was run without selected tools")
		}
	}
	host.Entries["/opt/tools/bin/git"] = exe
	host.Answers["/opt/tools/bin/git"] = "git version 2.50.1\x1b[31m private"
	if check := byID(Run(context.Background(), host, []Capability{Artifacts}))["artifacts.git"]; check.State != Ready || strings.Contains(check.Observed, "private") {
		t.Fatal("raw probe output reached the observation", check.Observed)
	}
	host.Answers["/opt/tools/bin/git"] = "something else"
	if check := byID(Run(context.Background(), host, []Capability{Artifacts}))["artifacts.git"]; check.State != NeedsSetup || strings.Contains(check.Observed, "something") {
		t.Fatal(check)
	}
}

func TestUnsafeStateAndPartialInstallationNeedSetupWithoutRepair(t *testing.T) {
	host := installedMac()
	host.Entries[home+"/Library/Application Support/ai-dashboard"] = dir // 0755
	delete(host.Entries, home+"/Library/LaunchAgents/local.aid.control.plist")
	checks := byID(Run(context.Background(), host, []Capability{Core}))
	if checks["core.state"].State != NeedsSetup || !strings.Contains(*checks["core.state"].Remedy, "never repairs") {
		t.Fatal(checks["core.state"])
	}
	if checks["core.installation"].State != NeedsSetup || !strings.Contains(checks["core.installation"].Observed, "local.aid.control absent") {
		t.Fatal(checks["core.installation"])
	}
	if remedy := *checks["core.installation"].Remedy; !strings.Contains(remedy, "aid setup") || !strings.Contains(remedy, "aid service remove") || strings.Contains(remedy, "scripts/production.sh") {
		t.Fatal("partial installation lacks explicit native recovery", remedy)
	}
	// A symlink pointing to an absent target resolves to Absent; pointing to an
	// unsafe (0755) target resolves to Unsafe.
	host = installedMac()
	host.Links = map[string]string{home + "/Library/Application Support": "/elsewhere"}
	host.Entries["/elsewhere"] = dir
	host.Entries["/elsewhere/ai-dashboard"] = dir // 0755
	if installation, _ := Inspect(host); installation.State != Unsafe {
		t.Fatal("a linked unsafe state directory is accepted", installation.State)
	}
}

func TestUnsupportedPlatformAndRoot(t *testing.T) {
	host := freshMac()
	host.GOOS = "linux"
	checks := byID(Run(context.Background(), host, []Capability{Core}))
	for _, id := range []string{"core.macos", "core.state", "core.installation"} {
		if checks[id].State != Unsupported {
			t.Fatal(id, checks[id].State)
		}
	}
	host = freshMac()
	host.User = Account{UID: 0, Home: "/var/root"}
	if check := byID(Run(context.Background(), host, []Capability{Core}))["core.account"]; check.State != Unsupported || check.Observed != "running as root" {
		t.Fatal(check)
	}
	if _, err := Inspect(host); err == nil {
		t.Fatal("root is inspected as an installation")
	}
}

func TestWorkCatalogueStates(t *testing.T) {
	const bundled = home + "/Library/Application Support/ai-dashboard/catalogue-providers/pr_AAAAAAAAAAAAAAAAAAAAAA/catalogue"
	for _, tc := range []struct {
		name, mode, directory string
		projection            bool
		want                  State
		observed              string
	}{
		{"legacy external absent", "", home + "/catalogue", false, NeedsSetup, "no directory.json"},
		{"legacy external present", "", home + "/catalogue", true, Ready, "the page checks its content and age, not this command"},
		{"none", "none", "", false, Unused, "no fixed project list configured"},
		{"workspace walkthrough with published bundled catalogue", "none", bundled, true, Unused, "see Work for the projects AID finds"},
		{"v3 bundled absent", "bundled", bundled, false, NeedsSetup, "no directory.json"},
		{"v3 bundled present", "bundled", bundled, true, Ready, "the page checks its content and age, not this command"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := installedMac()
			definition := home + "/Library/LaunchAgents/local.aid.dashboard.plist"
			if tc.mode != "" {
				args := []string{
					"/usr/bin/env", "-i", "HOME=" + home, "USER=example", "LOGNAME=example", "PATH=/opt/tools/bin:/usr/bin", "LANG=en_US.UTF-8", "TMPDIR=/private/tmp/x",
					"/runtime/bin/dashboard", "serve", "--port", "3140", "--state-dir", home + "/Library/Application Support/ai-dashboard", "--catalogue-mode", tc.mode,
				}
				if tc.mode == "bundled" {
					args = append(args, "--work-catalogue", tc.directory, "--workspace-root", home+"/workspace", "--catalogue-producer", "pr_AAAAAAAAAAAAAAAAAAAAAA")
				}
				host.Definitions[definition] = append(args, "--tailscale-path", tailscaleApplication, "--history", "on")
			}
			delete(host.Entries, home+"/catalogue/directory.json")
			if tc.directory != "" {
				host.Entries[tc.directory] = dir
				if tc.projection {
					host.Entries[tc.directory+"/directory.json"] = file
				}
			}
			check := byID(Run(context.Background(), host, []Capability{Work}))["work.catalogue"]
			if check.State != tc.want || check.Requirement != Optional || !strings.Contains(check.Observed, tc.observed) || (check.Remedy == nil) != (tc.want == Ready || tc.want == Unused) {
				t.Fatal(check)
			}
			// No projection bytes or worker evidence are supplied. Ready proves
			// regular-file presence only, with no command or worker probe.
			if len(host.Probed) != 0 {
				t.Fatal("catalogue presence ran commands", host.Probed)
			}
		})
	}
	host := installedMac()
	host.Definitions[home+"/Library/LaunchAgents/local.aid.dashboard.plist"] = []string{"/bin/sh", "-c", "edited"}
	if check := byID(Run(context.Background(), host, []Capability{Work}))["work.catalogue"]; check.State != NeedsSetup || !strings.Contains(check.Observed, "unreadable") {
		t.Fatal("an edited definition is interpreted", check)
	}
}

func TestContributorTools(t *testing.T) {
	host := installedMac()
	host.Env["AID_GO"] = "/sdk/go/bin/go"
	host.Env["PATH"] = "relative/bin:/node/bin"
	host.Entries["/sdk/go/bin"] = dir
	host.Entries["/sdk/go/bin/go"] = exe
	host.Entries["/node/bin/node"] = exe
	host.Entries["/Library/Developer/CommandLineTools/usr/bin/clang"] = exe
	host.Entries["/Library/Developer/CommandLineTools/SDKs/MacOSX.sdk"] = dir
	host.Answers["/sdk/go/bin/go"] = "go version go1.27.1 darwin/arm64"
	host.Answers["/node/bin/node"] = "v24.21.0"
	for _, check := range Run(context.Background(), host, []Capability{Contributor}).Checks {
		if check.State != Ready {
			t.Fatal(check.ID, check.Observed)
		}
	}
	host.Answers["/sdk/go/bin/go"] = "go version go1.25.9 darwin/arm64"
	delete(host.Entries, "/Library/Developer/CommandLineTools/SDKs/MacOSX.sdk")
	checks := byID(Run(context.Background(), host, []Capability{Contributor}))
	if checks["contributor.go"].State != NeedsSetup || checks["contributor.sdk"].State != NeedsSetup {
		t.Fatal(checks)
	}
	// Unsafe (world-writable) AID_GO or PATH Go directory must not be probed.
	unsafeHost := installedMac()
	unsafeHost.Env["AID_GO"] = "/unsafe/go"
	unsafeHost.Entries["/unsafe"] = Entry{Kind: Directory, Perm: 0777, Owner: 501, OwnerKnown: true}
	unsafeHost.Entries["/unsafe/go"] = exe
	unsafeChecks := byID(Run(context.Background(), unsafeHost, []Capability{Contributor}))
	if unsafeChecks["contributor.go"].State != NeedsSetup || len(unsafeHost.Probed) != 0 {
		t.Fatalf("unsafe Go path was probed: check=%+v probed=%v", unsafeChecks["contributor.go"], unsafeHost.Probed)
	}
}

func TestDoctorJSONHasTheFrozenShape(t *testing.T) {
	data, err := json.Marshal(Run(context.Background(), freshMac(), []Capability{Core}))
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Schema string                       `json:"schema"`
		Checks []map[string]json.RawMessage `json:"checks"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil || decoded.Schema != "aid.doctor/1" || len(decoded.Checks) != 4 {
		t.Fatal(string(data))
	}
	var top map[string]json.RawMessage
	_ = json.Unmarshal(data, &top)
	if len(top) != 2 {
		t.Fatal("unexpected top-level members", string(data))
	}
	for _, check := range decoded.Checks {
		if len(check) != 7 {
			t.Fatal("check members", check)
		}
		for _, member := range []string{"id", "capability", "requirement", "state", "observed", "supported", "remedy"} {
			if _, ok := check[member]; !ok {
				t.Fatal("missing", member)
			}
		}
	}
	if string(decoded.Checks[0]["remedy"]) != "null" {
		t.Fatal("a ready check carries a remedy")
	}
}

// The README prerequisite table is generated from the registry; this check
// fails when either side changes alone.
func TestReadmePrerequisiteTableMatchesTheRegistry(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	const begin, end = "<!-- aid:prerequisites:begin -->\n", "<!-- aid:prerequisites:end -->"
	_, rest, ok := strings.Cut(string(data), begin)
	table, _, closed := strings.Cut(rest, end)
	if !ok || !closed {
		t.Fatal("README lacks the generated prerequisite block")
	}
	if table != Markdown() {
		t.Fatalf("README prerequisite table differs from the registry; replace the block with:\n%s", Markdown())
	}
	ids := map[string]bool{}
	for _, requirement := range Requirements() {
		if ids[requirement.ID] || !strings.HasPrefix(requirement.ID, string(requirement.Capability)+".") {
			t.Fatal("duplicate or misfiled requirement", requirement.ID)
		}
		ids[requirement.ID] = true
		if requirement.Capability == Core && requirement.Level != Required || requirement.Capability != Core && requirement.Capability != Contributor && requirement.Level != Optional {
			t.Fatal("an installed optional capability is required, or core is optional", requirement.ID)
		}
	}
}

// metadataHost changes only a chosen synthetic metadata read.
type metadataHost struct {
	*Synthetic
	lstat func(string) (Entry, error)
}

func (h metadataHost) PrivateMetadata(path string) (Entry, error) { return h.lstat(path) }

func TestUnsafeAndUnreadableTokenMetadataBlocksCore(t *testing.T) {
	for _, presence := range []Presence{Unsafe, Unreadable} {
		t.Run(string(presence), func(t *testing.T) {
			host := installedMac()
			token := home + "/Library/Application Support/ai-dashboard/auth.token"
			wrapped := metadataHost{Synthetic: host, lstat: func(path string) (Entry, error) {
				if path == token {
					if presence == Unreadable {
						return Entry{}, fs.ErrPermission
					}
					return Entry{Kind: Symlink}, nil
				}
				return host.Lstat(path)
			}}
			report := Run(context.Background(), wrapped, []Capability{Core})
			check := byID(report)["core.state"]
			if check.State != NeedsSetup || check.Remedy == nil || !strings.Contains(*check.Remedy, "never repairs") || len(report.Blocking()) != 1 {
				t.Fatal(check, report.Blocking())
			}
		})
	}
	host := installedMac()
	delete(host.Entries, home+"/Library/Application Support/ai-dashboard/auth.token")
	if check := byID(Run(context.Background(), host, []Capability{Core}))["core.state"]; check.State != Ready || !strings.Contains(check.Observed, "first start") {
		t.Fatal("a missing token was confused with unsafe existing metadata", check)
	}
}

func TestPrivateDirectoryUsesCheckedFinalMetadata(t *testing.T) {
	host := installedMac()
	state := home + "/Library/Application Support/ai-dashboard"
	reads := 0
	wrapped := metadataHost{Synthetic: host, lstat: func(path string) (Entry, error) {
		if path == state {
			reads++
			if reads > 1 {
				return Entry{}, fs.ErrPermission
			}
		}
		return host.Lstat(path)
	}}
	installation, err := Inspect(wrapped)
	if err != nil || installation.State != Present || reads != 1 {
		t.Fatal("final evidence is reread or unchecked", installation, reads, err)
	}
}

func TestPathLookupAllowsTrailingSeparatorsWithoutChangingTraversal(t *testing.T) {
	host := freshMac()
	host.Entries["/tools/bin/git"] = exe
	host.Entries["/git"] = exe
	in := &inspection{host: host}
	if got := in.lookPath("git", []string{"", "relative", "/link/../tools/bin", "/tools/bin/"}); got != "/tools/bin/git" {
		t.Fatal(got)
	}
	if got := in.lookPath("git", []string{"", "relative", "/link/../tools/bin"}); got != "" {
		t.Fatal("unsafe lookup path was cleaned into a different traversal", got)
	}
	if got := in.lookPath("git", []string{"/"}); got != "/git" {
		t.Fatal("root PATH entry was lost", got)
	}
	entries := append(make([]string, pathEntryLimit), "/tools/bin/")
	if got := in.lookPath("git", entries); got != "" {
		t.Fatal("PATH bound was exceeded", got)
	}
}

func TestMacOSShimsNeedMatchingToolInAuthoritativeDeveloperTree(t *testing.T) {
	for _, name := range []string{"git"} {
		for _, selected := range []string{"absent", "empty", "missing", "incomplete", "complete", "xcode"} {
			t.Run(name+"/"+selected, func(t *testing.T) {
				host := freshMac()
				host.Entries["/usr/bin/"+name] = exe
				host.Answers = map[string]string{"/usr/bin/git": "git version 2.50.0"}
				fallback := "/Library/Developer/CommandLineTools"
				if selected != "absent" {
					host.Entries[fallback] = dir
				}
				if selected == "missing" || selected == "incomplete" {
					// A working fallback must not override a broken explicit choice.
					host.Entries[fallback+"/usr/bin/"+name] = exe
					host.Links = map[string]string{"/var/db/xcode_select_link": "/selected"}
					if selected == "incomplete" {
						host.Entries["/selected"] = dir
					}
				}
				if selected == "complete" {
					host.Entries[fallback+"/usr/bin/"+name] = exe
				}
				if selected == "xcode" {
					host.Links = map[string]string{"/var/db/xcode_select_link": "/selected"}
					host.Entries["/selected"] = dir
					host.Entries["/selected/Toolchains/XcodeDefault.xctoolchain/usr/bin/"+name] = exe
				}
				checks := byID(Run(context.Background(), host, []Capability{Artifacts}))
				id := "artifacts.git"
				wantReady := selected == "complete" || selected == "xcode"
				if (checks[id].State == Ready) != wantReady || (len(host.Probed) > 0) != wantReady {
					t.Fatal(checks[id], host.Probed)
				}
				if !wantReady && !strings.Contains(checks[id].Observed, "not run") {
					t.Fatal(checks[id])
				}
			})
		}
	}
}

func TestDeveloperFrontendAliasesUseProbeEnvironmentSelection(t *testing.T) {
	for _, backed := range []bool{false, true} {
		host := freshMac()
		host.Env["PATH"] = "/aliases"
		// Doctor's Probe environment deliberately omits this override, so it
		// cannot prove availability for the subprocess.
		host.Env["DEVELOPER_DIR"] = "/unrelated"
		host.Entries["/unrelated"] = dir
		host.Entries["/unrelated/usr/bin/git"] = exe
		host.Links = map[string]string{"/aliases/git": "/usr/bin/git"}
		host.Answers = map[string]string{"/aliases/git": "git version 2.50.0"}
		for _, name := range []string{"git"} {
			host.Entries["/usr/bin/"+name] = exe
			if backed {
				host.Entries["/Library/Developer/CommandLineTools"] = dir
				host.Entries["/Library/Developer/CommandLineTools/usr/bin/"+name] = exe
			}
		}
		checks := byID(Run(context.Background(), host, []Capability{Artifacts}))
		for _, id := range []string{"artifacts.git"} {
			if (checks[id].State == Ready) != backed {
				t.Fatal("alias bypassed selected-tool evidence", checks[id])
			}
		}
		if !backed && len(host.Probed) != 0 {
			t.Fatal("unbacked alias was probed", host.Probed)
		}
	}
}

func TestHumanDiagnosticsEscapeControlsButPreserveJSONAndLookup(t *testing.T) {
	host := installedMac()
	catalogue := "/catalogue\x1b[2J\nspoof"
	dashboard := home + "/Library/LaunchAgents/local.aid.dashboard.plist"
	host.Definitions[dashboard] = []string{"/usr/bin/env", "-i", "PATH=/opt/tools/bin", "/dashboard", "--work-catalogue", catalogue}
	host.Entries[catalogue] = dir
	host.Entries[catalogue+"/directory.json"] = file
	report := Run(context.Background(), host, []Capability{Work})
	if report.Checks[0].State != Ready || !strings.Contains(report.Checks[0].Observed, catalogue) {
		t.Fatal("the original path was changed before lookup", report)
	}
	var out bytes.Buffer
	WriteText(&out, report)
	if strings.ContainsAny(out.String(), "\x1b") || !strings.Contains(out.String(), `/catalogue\x1b[2J\nspoof`) {
		t.Fatal("terminal controls were displayed", out.String())
	}
	data, err := json.Marshal(report)
	var decoded Report
	if err != nil || json.Unmarshal(data, &decoded) != nil || decoded.Checks[0].Observed != report.Checks[0].Observed {
		t.Fatal("JSON observations were changed", string(data), err)
	}
}

func TestMacOSMinimumVersionBlocking(t *testing.T) {
	for _, tc := range []struct {
		version string
		want    State
	}{
		{"14.7.2", Unsupported},
		{"14.9", Unsupported},
		{"", Unsupported},
		{"15", Ready},
		{"15.0", Ready},
		{"15.0.1", Ready},
		{"15.4", Ready},
		{"26.0", Ready},
	} {
		t.Run("v_"+tc.version, func(t *testing.T) {
			host := freshMac()
			host.Version = tc.version
			report := Run(context.Background(), host, []Capability{Core})
			check := byID(report)["core.macos"]
			if check.State != tc.want {
				t.Fatalf("version %q: got state %s (%s), want %s", tc.version, check.State, check.Observed, tc.want)
			}
			blocked := false
			for _, b := range report.Blocking() {
				if b.ID == "core.macos" {
					blocked = true
				}
			}
			if blocked != (tc.want != Ready) {
				t.Fatalf("version %q: blocked=%t, want %t", tc.version, blocked, tc.want != Ready)
			}
		})
	}
}

func TestPrivateDirectoryMatchesProductionStrictness(t *testing.T) {
	statePath := home + "/Library/Application Support/ai-dashboard"

	t.Run("non-private or non-writable modes refused", func(t *testing.T) {
		for _, mode := range []fs.FileMode{0000, 0500, 0600, 0750, 0755, 0777} {
			host := installedMac()
			host.Entries[statePath] = Entry{Kind: Directory, Perm: mode, Owner: 501, OwnerKnown: true}
			installation, err := Inspect(host)
			if err != nil || installation.State != Unsafe {
				t.Fatalf("mode %04o accepted: state=%s err=%v", mode, installation.State, err)
			}
		}
	})

	t.Run("0700 owner-only writable directory accepted", func(t *testing.T) {
		host := installedMac()
		host.Entries[statePath] = Entry{Kind: Directory, Perm: 0700, Owner: 501, OwnerKnown: true}
		installation, err := Inspect(host)
		if err != nil || installation.State != Present {
			t.Fatalf("0700 rejected: state=%s err=%v", installation.State, err)
		}
	})

	t.Run("symlinked state leaf rejected", func(t *testing.T) {
		host := installedMac()
		host.Links = map[string]string{statePath: "/elsewhere/ai-dashboard"}
		host.Entries["/elsewhere"] = dir
		host.Entries["/elsewhere/ai-dashboard"] = Entry{Kind: Directory, Perm: 0700, Owner: 501, OwnerKnown: true}
		installation, err := Inspect(host)
		if err != nil || installation.State != Unsafe {
			t.Fatalf("symlinked state leaf accepted: state=%s err=%v", installation.State, err)
		}
	})

	t.Run("unknown owner fails closed", func(t *testing.T) {
		host := installedMac()
		host.Entries[statePath] = Entry{Kind: Directory, Perm: 0700, Owner: 501, OwnerKnown: false}
		installation, err := Inspect(host)
		if err != nil || installation.State != Unsafe {
			t.Fatalf("unknown owner accepted: state=%s err=%v", installation.State, err)
		}
	})

	t.Run("wrong owner fails", func(t *testing.T) {
		host := installedMac()
		host.Entries[statePath] = Entry{Kind: Directory, Perm: 0700, Owner: 502, OwnerKnown: true}
		installation, err := Inspect(host)
		if err != nil || installation.State != Unsafe {
			t.Fatalf("wrong owner accepted: state=%s err=%v", installation.State, err)
		}
	})

	t.Run("benign symlinked ancestor resolves and validates target", func(t *testing.T) {
		host := installedMac()
		host.Links = map[string]string{home: "/Volumes/Data/example"}
		host.Entries["/Volumes"] = dir
		host.Entries["/Volumes/Data"] = dir
		host.Entries["/Volumes/Data/example"] = dir
		host.Entries["/Volumes/Data/example/Library"] = dir
		host.Entries["/Volumes/Data/example/Library/Application Support"] = dir
		host.Entries["/Volumes/Data/example/Library/Application Support/ai-dashboard"] = Entry{Kind: Directory, Perm: 0700, Owner: 501, OwnerKnown: true}
		installation, err := Inspect(host)
		if err != nil || installation.State != Present {
			t.Fatalf("benign symlinked home rejected: state=%s err=%v", installation.State, err)
		}
		// Target with group/other access must still fail.
		host.Entries["/Volumes/Data/example/Library/Application Support/ai-dashboard"] = Entry{Kind: Directory, Perm: 0755, Owner: 501, OwnerKnown: true}
		installation, err = Inspect(host)
		if err != nil || installation.State != Unsafe {
			t.Fatalf("unsafe symlinked target accepted: state=%s err=%v", installation.State, err)
		}
	})
}
