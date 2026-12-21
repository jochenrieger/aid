// Package prerequisites is the single registry of what AID needs on a Mac. The
// same requirements back `aid doctor`, `aid setup` and the README table. Every
// check is read-only: it inspects file metadata, a few fixed small files and
// the output of fixed version probes. It never runs DDEV, Docker, Tailscale,
// launchctl, a project command, a shell or an installer, never scans the host
// and never reads the token file.
package prerequisites

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/jochenrieger/aid/internal/production"
	"github.com/jochenrieger/aid/internal/toolavailability"
)

// Schema is the frozen identity of `aid doctor --json`.
const Schema = "aid.doctor/1"

type Capability string

const (
	Core      Capability = "core"
	Work      Capability = "work"
	Artifacts Capability = "artifacts"
	DDEV      Capability = "ddev"
	Tailscale Capability = "tailscale"
	// Contributor covers source builds and tests. It is not an installed
	// capability, so doctor does not offer it; a source-build path selects it.
	Contributor Capability = "contributor"
)

// DoctorCapabilities are the capabilities `aid doctor --capability` accepts,
// in output order.
var DoctorCapabilities = []Capability{Core, Work, Artifacts, DDEV, Tailscale}

type Level string

const (
	Required Level = "required"
	Optional Level = "optional"
)

type State string

const (
	Ready       State = "ready"
	Unused      State = "unused"
	NeedsSetup  State = "needs-setup"
	Unsupported State = "unsupported"
)

// Requirement is one registry entry. Its static text is the documentation; its
// check produces the current observation.
type Requirement struct {
	ID         string
	Capability Capability
	Level      Level
	Title      string
	Feature    string
	Supported  string
	// Check describes what doctor reads, for the README.
	Check  string
	Remedy string
	check  func(*inspection) outcome
}

type outcome struct {
	state    State
	observed string
	remedy   string // overrides Requirement.Remedy when not empty
}

// Result is one line of aid.doctor/1.
type Result struct {
	ID          string     `json:"id"`
	Capability  Capability `json:"capability"`
	Requirement Level      `json:"requirement"`
	State       State      `json:"state"`
	Observed    string     `json:"observed"`
	Supported   string     `json:"supported"`
	Remedy      *string    `json:"remedy"`
	title       string
}

type Report struct {
	Schema string   `json:"schema"`
	Checks []Result `json:"checks"`
}

// Blocking lists the required checks that are not ready.
func (r Report) Blocking() []Result {
	var blocking []Result
	for _, check := range r.Checks {
		if check.Requirement == Required && check.State != Ready {
			blocking = append(blocking, check)
		}
	}
	return blocking
}

const installRemedy = "Run `aid setup` (or `aid setup --bundle /absolute/bundle` from a prebuilt bundle) to install AID."

// Requirements returns the registry in output order.
func Requirements() []Requirement {
	return []Requirement{
		{
			ID: "core.macos", Capability: Core, Level: Required,
			Title:     "macOS",
			Feature:   "everything",
			Supported: "macOS " + production.MinimumMacOS + " or later on arm64 or amd64",
			Check:     "reads the macOS version from SystemVersion.plist",
			Remedy:    "AID requires macOS " + production.MinimumMacOS + " or later on arm64 or amd64.",
			check:     checkMacOS,
		},
		{
			ID: "core.account", Capability: Core, Level: Required,
			Title:     "User account",
			Feature:   "everything",
			Supported: "an ordinary (non-root) account with a home directory in the user database",
			Check:     "looks up the current user ID in the user database",
			Remedy:    "Run AID as your ordinary user, never with sudo.",
			check:     checkAccount,
		},
		{
			ID: "core.state", Capability: Core, Level: Required,
			Title:     "Private state directory",
			Feature:   "settings, names, token and history",
			Supported: "absent, or a private directory of this account (owner-only permissions)",
			Check:     "file metadata only; the token file is never read",
			Remedy:    "AID never repairs state. Restore a 0700 directory owned by your account with no ACL grants, or move it aside.",
			check:     checkState,
		},
		{
			ID: "core.installation", Capability: Core, Level: Required,
			Title:     "AID LaunchAgents",
			Feature:   "the page at login and project controls",
			Supported: "both local.aid.dashboard and local.aid.control definitions",
			Check:     "file metadata of the two definitions; launchctl is not called",
			Remedy:    installRemedy,
			check:     checkInstallation,
		},
		{
			ID: "work.catalogue", Capability: Work, Level: Optional,
			Title:     "Fixed project list",
			Feature:   "installations that read a project list set with --work-catalogue",
			Supported: "a configured directory holding directory.json",
			Check:     "the installed dashboard’s --work-catalogue argument and file metadata; projects found by AID are checked in Work",
			Remedy:    "If you use a fixed project list, check its folder in the installed dashboard definition.",
			check:     checkWorkCatalogue,
		},
		{
			ID: "artifacts.git", Capability: Artifacts, Level: Optional,
			Title:     "Git",
			Feature:   "Artifacts classification",
			Supported: "Git (any version that answers `git --version`)",
			Check:     "finds git on the declared PATH and runs `git --version`",
			Remedy:    "Optional. Install Git, or the Command Line Tools with `xcode-select --install`, and put it on the jobs' declared PATH.",
			check:     checkGit,
		},
		{
			ID: "ddev.manager", Capability: DDEV, Level: Optional,
			Title:     "DDEV",
			Feature:   "DDEV project status and controls",
			Supported: "Observation requires DDEV v1.23.0+. Live status supports verified local OrbStack, Docker Desktop, Colima, Lima and Podman sockets (Engine API 1.41+). Start/Stop requires DDEV v1.23.3+ and a verified local OrbStack socket supporting Engine API 1.54.",
			Check:     "finds ddev on the declared PATH; never runs DDEV or Docker",
			Remedy:    "Optional. Install DDEV yourself and put it on the jobs' declared PATH.",
			check:     checkDDEV,
		},
		{
			ID: "tailscale.app", Capability: Tailscale, Level: Optional,
			Title:     "Tailscale",
			Feature:   "Tailscale Serve forwards in Services",
			Supported: "the Tailscale application or command; never run by doctor",
			Check:     "file metadata of the configured or standard Tailscale executable",
			Remedy:    "Optional. Install Tailscale to show its Serve forwards; Services works without it.",
			check:     checkTailscale,
		},
		{
			ID: "contributor.go", Capability: Contributor, Level: Required,
			Title:     "Go SDK",
			Feature:   "source builds and tests",
			Supported: "Go 1.26 or later on PATH (or via AID_GO)",
			Check:     "finds go via AID_GO or PATH and runs `go version`",
			Remedy:    "Install Go 1.26+ (for example via Homebrew) or set AID_GO to your go executable.",
			check:     checkGo,
		},
		{
			ID: "contributor.sdk", Capability: Contributor, Level: Required,
			Title:     "Command Line Tools",
			Feature:   "the Darwin cgo build of the native collector",
			Supported: "clang and the macOS SDK from the Command Line Tools or Xcode",
			Check:     "file metadata of the selected developer directory; nothing is run",
			Remedy:    "Install the Command Line Tools with `xcode-select --install`.",
			check:     checkSDK,
		},
		{
			ID: "contributor.node", Capability: Contributor, Level: Required,
			Title:     "Node",
			Feature:   "web and browser tests and the development watcher",
			Supported: "Node verified with 24.21.0; not needed by an installed AID",
			Check:     "finds node on this shell's PATH and runs `node --version`",
			Remedy:    "Install Node yourself; the browser gate also needs `npm ci`.",
			check:     checkNode,
		},
	}
}

// Run checks the selected capabilities in registry order. An empty selection
// checks every doctor capability.
func Run(ctx context.Context, host Host, capabilities []Capability) Report {
	if len(capabilities) == 0 {
		capabilities = DoctorCapabilities
	}
	selected := map[Capability]bool{}
	for _, capability := range capabilities {
		selected[capability] = true
	}
	in := &inspection{ctx: ctx, host: host}
	report := Report{Schema: Schema, Checks: []Result{}}
	for _, requirement := range Requirements() {
		if !selected[requirement.Capability] {
			continue
		}
		result := requirement.check(in)
		entry := Result{ID: requirement.ID, Capability: requirement.Capability, Requirement: requirement.Level,
			State: result.state, Observed: result.observed, Supported: requirement.Supported, title: requirement.Title}
		if result.state != Ready && result.state != Unused {
			remedy := requirement.Remedy
			if result.remedy != "" {
				remedy = result.remedy
			}
			entry.Remedy = &remedy
		}
		report.Checks = append(report.Checks, entry)
	}
	return report
}

var stateLabels = map[State]string{Ready: "Ready", Unused: "Unused", NeedsSetup: "Needs setup", Unsupported: "Unsupported"}

// WriteText writes the human form of a report, grouped by capability.
func WriteText(w io.Writer, report Report) {
	var current Capability
	for _, check := range report.Checks {
		if check.Capability != current {
			current = check.Capability
			heading := strings.ToUpper(string(current[:1])) + string(current[1:])
			if current == DDEV {
				heading = "DDEV"
			}
			fmt.Fprintf(w, "\n%s (%s)\n", heading, check.Requirement)
		}
		fmt.Fprintf(w, "  %-12s %s: %s\n", stateLabels[check.State], HumanText(check.title), HumanText(check.Observed))
		if check.Remedy != nil {
			fmt.Fprintf(w, "  %-12s Next: %s\n", "", HumanText(*check.Remedy))
		}
	}
}

// HumanText escapes terminal controls at the human-output boundary. Callers
// retain the original paths and observations for filesystem operations and JSON.
func HumanText(value string) string {
	var out strings.Builder
	for _, r := range value {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
			quoted := strconv.QuoteRuneToASCII(r)
			out.WriteString(quoted[1 : len(quoted)-1])
		} else {
			out.WriteRune(r)
		}
	}
	return out.String()
}

// Markdown renders the registry as the README prerequisite table.
func Markdown() string {
	var b strings.Builder
	b.WriteString("| Capability | Requirement | Needed for | Supported | Doctor reads |\n")
	b.WriteString("| --- | --- | --- | --- | --- |\n")
	for _, r := range Requirements() {
		fmt.Fprintf(&b, "| %s (%s) | %s | %s | %s | %s |\n", r.Capability, r.Level, r.Title, r.Feature, r.Supported, r.Check)
	}
	return b.String()
}

// --- Installation layout ------------------------------------------------------

const (
	DashboardLabel = "local.aid.dashboard"
	ControlLabel   = "local.aid.control"
)

type Presence string

const (
	Absent     Presence = "absent"
	Present    Presence = "present"
	Unsafe     Presence = "unsafe"
	Unreadable Presence = "unreadable"
)

// Paths are derived from the user database home, never from $HOME.
type Paths struct {
	Home, State, Runtime, Token, Agents string
}

func (p Paths) Definition(label string) string { return filepath.Join(p.Agents, label+".plist") }

// Installation is the current file evidence of an installation. Presence of
// definitions does not show that a job runs or that the page answers.
type Installation struct {
	Paths     Paths
	State     Presence
	Token     Presence
	Dashboard Presence
	Control   Presence
}

func (i Installation) Installed() bool { return i.Dashboard == Present && i.Control == Present }

// Clean reports whether nothing of an installation exists, so that a first
// installation needs no recovery.
func (i Installation) Clean() bool { return i.Dashboard == Absent && i.Control == Absent }

var (
	ErrUnsupported = errors.New("AID installs on macOS only, for an ordinary account")
	errRoot        = errors.New("running as root")
)

// Inspect reads the installation evidence of the current account.
func Inspect(host Host) (Installation, error) {
	in := &inspection{ctx: context.Background(), host: host}
	return in.installation()
}

// --- Checks -------------------------------------------------------------------

type inspection struct {
	ctx  context.Context
	host Host

	accountDone bool
	account     Account
	accountErr  error

	definitionDone bool
	definition     []string
	definitionNote string

	developerDone bool
	developer     string
}

func (in *inspection) macOS() bool {
	goos, goarch := in.host.Platform()
	return goos == "darwin" && (goarch == "arm64" || goarch == "amd64")
}

func (in *inspection) currentAccount() (Account, error) {
	if !in.accountDone {
		in.accountDone = true
		in.account, in.accountErr = in.host.Account()
		switch {
		case in.accountErr != nil:
		case in.account.UID == 0:
			in.accountErr = errRoot
		case in.account.UID < 0 || !filepath.IsAbs(in.account.Home) || filepath.Clean(in.account.Home) != in.account.Home:
			in.accountErr = ErrUnsupported
		}
	}
	return in.account, in.accountErr
}

func (in *inspection) paths() (Paths, error) {
	if !in.macOS() {
		return Paths{}, ErrUnsupported
	}
	account, err := in.currentAccount()
	if err != nil {
		return Paths{}, ErrUnsupported
	}
	support := filepath.Join(account.Home, "Library", "Application Support")
	state := filepath.Join(support, "ai-dashboard")
	return Paths{Home: account.Home, State: state, Runtime: filepath.Join(support, "ai-dashboard-runtime"),
		Token: filepath.Join(state, "auth.token"), Agents: filepath.Join(account.Home, "Library", "LaunchAgents")}, nil
}

func (in *inspection) installation() (Installation, error) {
	paths, err := in.paths()
	if err != nil {
		return Installation{}, err
	}
	account, _ := in.currentAccount()
	parent, _, status := in.resolveDirectoryEntry(filepath.Dir(paths.State))
	out := Installation{Paths: paths, State: status, Token: Absent}
	if status == Present {
		dir := filepath.Join(parent, filepath.Base(paths.State))
		out.State = in.privateEntry(dir, Directory, 0700, account.UID)
		if out.State == Present {
			out.Token = in.privateEntry(filepath.Join(dir, filepath.Base(paths.Token)), Regular, 0600, account.UID)
		}
	}
	out.Dashboard = in.regular(paths.Definition(DashboardLabel))
	out.Control = in.regular(paths.Definition(ControlLabel))
	return out, nil
}

func (in *inspection) privateEntry(path string, kind EntryKind, mode fs.FileMode, uid int) Presence {
	final, err := in.host.PrivateMetadata(path)
	if errors.Is(err, errFileInvalid) {
		return Unsafe
	}
	if errors.Is(err, fs.ErrNotExist) {
		return Absent
	}
	if err != nil {
		return Unreadable
	}
	if final.Kind != kind || final.SpecialMode || final.Perm != mode || !final.OwnerKnown || int(final.Owner) != uid {
		return Unsafe
	}
	return Present
}

func (in *inspection) resolveDirectoryEntry(path string) (string, Entry, Presence) {
	volume := filepath.VolumeName(path)
	root := volume + string(filepath.Separator)
	parts := strings.Split(strings.TrimPrefix(path, root), string(filepath.Separator))
	current := root
	var final Entry
	found := false
	links := 0
	for len(parts) > 0 {
		part := parts[0]
		parts = parts[1:]
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			current = filepath.Dir(current)
			continue
		}
		next := filepath.Join(current, part)
		entry, err := in.host.Lstat(next)
		if errors.Is(err, fs.ErrNotExist) {
			return "", Entry{}, Absent
		}
		if err != nil {
			return "", Entry{}, Unreadable
		}
		if entry.Kind == Symlink {
			links++
			if links > 32 {
				return "", Entry{}, Unsafe
			}
			target, err := in.host.Readlink(next)
			if err != nil || target == "" {
				return "", Entry{}, Unsafe
			}
			if filepath.IsAbs(target) {
				tVol := filepath.VolumeName(target)
				current = tVol + string(filepath.Separator)
				target = strings.TrimPrefix(target, current)
			}
			parts = append(strings.Split(target, string(filepath.Separator)), parts...)
			continue
		}
		if entry.Kind != Directory {
			return "", Entry{}, Unsafe
		}
		current = next
		final = entry
		found = true
	}
	if !found {
		return "", Entry{}, Unsafe
	}
	return current, final, Present
}

func (in *inspection) regular(path string) Presence {
	entry, err := in.host.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Absent
	case err != nil:
		return Unreadable
	case entry.Kind != Regular:
		return Unsafe
	}
	return Present
}

func versionAtLeast(have, want string) bool {
	parse := func(v string) ([]int, bool) {
		if !productVersion.MatchString(v) {
			return nil, false
		}
		parts := strings.Split(v, ".")
		nums := make([]int, len(parts))
		for i, part := range parts {
			n, err := strconv.Atoi(part)
			if err != nil {
				return nil, false
			}
			nums[i] = n
		}
		return nums, true
	}
	a, okA := parse(have)
	b, okB := parse(want)
	if !okA || !okB {
		return false
	}
	for i := 0; i < max(len(a), len(b)); i++ {
		av, bv := 0, 0
		if i < len(a) {
			av = a[i]
		}
		if i < len(b) {
			bv = b[i]
		}
		if av != bv {
			return av > bv
		}
	}
	return true
}

func checkMacOS(in *inspection) outcome {
	goos, goarch := in.host.Platform()
	if !in.macOS() {
		return outcome{state: Unsupported, observed: goos + " on " + goarch}
	}
	version, err := in.host.MacOSVersion()
	if err != nil {
		return outcome{
			state:    Unsupported,
			observed: "macOS (version unreadable) on " + goarch,
			remedy:   "AID requires macOS " + production.MinimumMacOS + " or later on arm64 or amd64; SystemVersion.plist could not be read.",
		}
	}
	if !versionAtLeast(version, production.MinimumMacOS) {
		return outcome{
			state:    Unsupported,
			observed: "macOS " + version + " on " + goarch + " (minimum " + production.MinimumMacOS + ")",
		}
	}
	return outcome{state: Ready, observed: "macOS " + version + " on " + goarch}
}

func checkAccount(in *inspection) outcome {
	account, err := in.currentAccount()
	switch {
	case errors.Is(err, errRoot):
		return outcome{state: Unsupported, observed: "running as root"}
	case err != nil:
		return outcome{state: Unsupported, observed: "the user database has no usable entry for this account"}
	}
	return outcome{state: Ready, observed: "user ID " + strconv.Itoa(account.UID) + ", home from the user database"}
}

func checkState(in *inspection) outcome {
	installation, err := in.installation()
	if err != nil {
		return outcome{state: Unsupported, observed: "not checked: " + err.Error()}
	}
	path := installation.Paths.State
	switch installation.State {
	case Absent:
		return outcome{state: NeedsSetup, observed: "absent: " + path, remedy: "Installation creates it as a 0700 directory."}
	case Unreadable:
		return outcome{state: NeedsSetup, observed: "unreadable: " + path}
	case Present:
		// Check the token only after accepting its directory.
	default:
		return outcome{state: NeedsSetup, observed: "not a private directory of this account, or reached through a link: " + path}
	}
	var token string
	switch installation.Token {
	case Absent:
		token = "token file absent (created at the dashboard's first start)"
	case Present:
		token = "token file present (never read)"
	default:
		return outcome{state: NeedsSetup, observed: installation.Paths.Token + "; token metadata is " + string(installation.Token),
			remedy: "AID never repairs the token. Inspect the token path yourself and restore a regular 0600 token file owned by your account with no ACL grants, or move the unsafe entry aside before restarting the dashboard."}
	}
	return outcome{state: Ready, observed: path + "; " + token}
}

func checkInstallation(in *inspection) outcome {
	installation, err := in.installation()
	if err != nil {
		return outcome{state: Unsupported, observed: "not checked: " + err.Error()}
	}
	switch {
	case installation.Installed():
		return outcome{state: Ready, observed: "both definitions present; whether the jobs run is not checked"}
	case installation.Clean():
		return outcome{state: NeedsSetup, observed: "not installed"}
	}
	var parts []string
	for _, job := range []struct {
		label    string
		presence Presence
	}{{DashboardLabel, installation.Dashboard}, {ControlLabel, installation.Control}} {
		parts = append(parts, job.label+" "+string(job.presence))
	}
	return outcome{state: NeedsSetup, observed: "partial: " + strings.Join(parts, ", "),
		remedy: "Run `aid setup` to repair the partial installation, or run `aid service remove` to clear the partial definitions. Removal retains private data unless `--purge` is passed."}
}

// installedArguments reads the dashboard definition's ProgramArguments once.
// The arguments are interpreted here and never printed whole.
func (in *inspection) installedArguments() ([]string, string) {
	if in.definitionDone {
		return in.definition, in.definitionNote
	}
	in.definitionDone = true
	installation, err := in.installation()
	if err != nil || installation.Dashboard != Present {
		in.definitionNote = "no installed dashboard definition"
		return nil, in.definitionNote
	}
	args, err := in.host.ReadDefinition(installation.Paths.Definition(DashboardLabel))
	if err != nil || len(args) < 2 || args[0] != "/usr/bin/env" || args[1] != "-i" {
		in.definitionNote = "the installed dashboard definition is unreadable"
		return nil, in.definitionNote
	}
	in.definition = args
	return args, ""
}

func flagValue(args []string, name string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == name {
			return args[i+1]
		}
	}
	return ""
}

// searchPath is the PATH executables are resolved on: the installed jobs'
// declared PATH, or else this shell's PATH. Nothing else is consulted.
func (in *inspection) searchPath() ([]string, string) {
	if args, _ := in.installedArguments(); args != nil {
		for _, arg := range args[2:] {
			if !strings.Contains(arg, "=") {
				break
			}
			if value, ok := strings.CutPrefix(arg, "PATH="); ok {
				return filepath.SplitList(value), "on the jobs' declared PATH"
			}
		}
	}
	return filepath.SplitList(in.host.Getenv("PATH")), "on this shell's PATH"
}

const pathEntryLimit = 64

func (in *inspection) lookPath(name string, entries []string) string {
	for i, entry := range entries {
		if i == pathEntryLimit {
			break
		}
		// Remove only trailing separators. Cleaning symlink/.. would change
		// filesystem lookup, so entries needing any other cleaning stay refused.
		if !filepath.IsAbs(entry) {
			continue
		}
		entry = strings.TrimRight(entry, string(filepath.Separator))
		if entry == "" {
			entry = string(filepath.Separator)
		}
		if filepath.Clean(entry) != entry {
			continue
		}
		candidate := filepath.Join(entry, name)
		if in.executable(candidate) {
			return candidate
		}
	}
	return ""
}

func (in *inspection) executable(path string) bool {
	entry, err := in.host.Stat(path)
	return err == nil && entry.Kind == Regular && entry.Perm&0111 != 0
}

func (in *inspection) toolMetadata() toolavailability.Metadata {
	mode := func(read func(string) (Entry, error)) func(string) (fs.FileMode, error) {
		return func(path string) (fs.FileMode, error) {
			entry, err := read(path)
			value := entry.Perm
			switch entry.Kind {
			case Directory:
				value |= fs.ModeDir
			case Symlink:
				value |= fs.ModeSymlink
			case Other:
				value |= fs.ModeIrregular
			}
			return value, err
		}
	}
	return toolavailability.Metadata{Stat: mode(in.host.Stat), Lstat: mode(in.host.Lstat), Readlink: in.host.Readlink}
}

// developerDirectory is the selected Xcode or Command Line Tools directory,
// read from xcode-select's link without running a developer tool.
func (in *inspection) developerDirectory() string {
	if in.developerDone {
		return in.developer
	}
	in.developerDone = true
	in.developer = in.toolMetadata().DeveloperDirectory("")
	return in.developer
}

type versionProbe struct {
	name    string
	args    []string
	pattern *regexp.Regexp
}

var (
	gitVersion  = regexp.MustCompile(`^git version (\d+(?:\.\d+)+)`)
	goVersion   = regexp.MustCompile(`^go version (go\d+\.\d+(?:\.\d+)?) `)
	nodeVersion = regexp.MustCompile(`^v(\d+\.\d+\.\d+)$`)
)

// probeVersion resolves and runs one fixed version probe. It returns the
// executable, the first submatch set, and a sanitized observation on failure.
func (in *inspection) probeVersion(probe versionProbe, entries []string, where string) (string, []string, string) {
	path := in.lookPath(probe.name, entries)
	if path == "" {
		return "", nil, probe.name + " not found " + where
	}
	if !in.toolMetadata().Available(path, "") {
		return path, nil, path + " is the macOS front end and its tool is not verified in the selected developer directory; not run, to avoid an installation prompt"
	}
	output, err := in.host.Probe(in.ctx, path, probe.args...)
	switch {
	case errors.Is(err, ErrProbeTimeout):
		return path, nil, path + ": the version probe timed out"
	case err != nil:
		return path, nil, path + ": the version probe failed"
	}
	match := probe.pattern.FindStringSubmatch(output)
	if match == nil {
		return path, nil, path + ": unrecognized version answer"
	}
	return path, match, ""
}

func checkGit(in *inspection) outcome {
	entries, where := in.searchPath()
	path, match, failure := in.probeVersion(versionProbe{"git", []string{"--version"}, gitVersion}, entries, where)
	if failure != "" {
		return outcome{state: NeedsSetup, observed: failure}
	}
	return outcome{state: Ready, observed: "Git " + match[1] + " at " + path}
}

func checkDDEV(in *inspection) outcome {
	entries, where := in.searchPath()
	path := in.lookPath("ddev", entries)
	if path == "" {
		return outcome{state: NeedsSetup, observed: "ddev not found " + where}
	}
	return outcome{state: Ready, observed: "found at " + path + "; not run, so its version and engine are unknown"}
}

const tailscaleApplication = production.TailscaleApplication

func checkTailscale(in *inspection) outcome {
	if args, _ := in.installedArguments(); args != nil {
		if configured := flagValue(args, "--tailscale-path"); configured != "" {
			if in.executable(configured) {
				return outcome{state: Ready, observed: "configured at " + configured + "; not run"}
			}
			return outcome{state: NeedsSetup, observed: "the configured executable " + configured + " is missing or not executable"}
		}
	}
	if in.executable(tailscaleApplication) {
		return outcome{state: Ready, observed: "application found at " + tailscaleApplication + "; not run"}
	}
	entries, where := in.searchPath()
	if path := in.lookPath("tailscale", entries); path != "" {
		return outcome{state: Ready, observed: "command found at " + path + "; not run"}
	}
	return outcome{state: NeedsSetup, observed: "neither the application nor a tailscale command found " + where}
}

func checkWorkCatalogue(in *inspection) outcome {
	args, note := in.installedArguments()
	if args == nil {
		return outcome{state: NeedsSetup, observed: "cannot check the fixed project list: " + note}
	}
	directory := flagValue(args, "--work-catalogue")
	if directory == "" {
		return outcome{state: Unused, observed: "no fixed project list configured; see Work for the projects AID finds"}
	}
	if entry, err := in.host.Lstat(directory); err != nil || entry.Kind != Directory {
		return outcome{state: NeedsSetup, observed: "the configured project list folder " + directory + " is missing or not a directory"}
	}
	if entry, err := in.host.Lstat(filepath.Join(directory, "directory.json")); err != nil || entry.Kind != Regular {
		return outcome{state: NeedsSetup, observed: directory + " holds no directory.json yet",
			remedy: "Run the program that creates this project list, so that it writes directory.json."}
	}
	return outcome{state: Ready, observed: directory + " holds directory.json; the page checks its content and age, not this command"}
}

func goVersionAtLeast(v string, wantMajor, wantMinor int) bool {
	s := strings.TrimPrefix(strings.TrimSpace(v), "go")
	parts := strings.Split(s, ".")
	if len(parts) < 2 {
		return false
	}
	major, err1 := strconv.Atoi(parts[0])
	minorPart := parts[1]
	for i := 0; i < len(minorPart); i++ {
		if minorPart[i] < '0' || minorPart[i] > '9' {
			minorPart = minorPart[:i]
			break
		}
	}
	minor, err2 := strconv.Atoi(minorPart)
	if err1 != nil || err2 != nil {
		return false
	}
	return major > wantMajor || (major == wantMajor && minor >= wantMinor)
}

func isStandardPackagePrefix(p string) bool {
	return p == "/opt/homebrew" || strings.HasPrefix(p, "/opt/homebrew/") ||
		p == "/usr/local" || strings.HasPrefix(p, "/usr/local/")
}

func (in *inspection) trustedGoExecutable(path string, uid int, hasUID bool) bool {
	if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.ContainsAny(path, "\x00\r\n") {
		return false
	}
	entry, err := in.host.Stat(path)
	if err != nil || entry.Kind != Regular || entry.Perm&0111 == 0 || entry.Perm&0002 != 0 || entry.SpecialMode {
		return false
	}
	if !isStandardPackagePrefix(path) {
		if entry.Perm&0020 != 0 {
			return false
		}
		if hasUID && entry.OwnerKnown && int(entry.Owner) != 0 && int(entry.Owner) != uid {
			return false
		}
	}
	dir := filepath.Dir(path)
	dirEntry, err := in.host.Stat(dir)
	if err != nil || dirEntry.Kind != Directory || dirEntry.Perm&0002 != 0 {
		return false
	}
	if !isStandardPackagePrefix(dir) {
		if dirEntry.Perm&0020 != 0 {
			return false
		}
		if hasUID && dirEntry.OwnerKnown && int(dirEntry.Owner) != 0 && int(dirEntry.Owner) != uid {
			return false
		}
	}
	return true
}

func checkGo(in *inspection) outcome {
	account, accErr := in.currentAccount()
	hasUID := accErr == nil && account.UID > 0
	path := in.host.Getenv("AID_GO")
	if path != "" {
		if !in.trustedGoExecutable(path, account.UID, hasUID) {
			return outcome{state: NeedsSetup, observed: path + ": Go executable path is missing or unsafe; not run"}
		}
	} else {
		entries := filepath.SplitList(in.host.Getenv("PATH"))
		if len(entries) > pathEntryLimit {
			entries = entries[:pathEntryLimit]
		}
		for _, dir := range entries {
			if dir == "" || !filepath.IsAbs(dir) {
				continue
			}
			cleanDir := strings.TrimRight(dir, string(filepath.Separator))
			if cleanDir == "" {
				cleanDir = string(filepath.Separator)
			}
			if filepath.Clean(cleanDir) != cleanDir {
				continue
			}
			candidate := filepath.Join(cleanDir, "go")
			if in.trustedGoExecutable(candidate, account.UID, hasUID) {
				path = candidate
				break
			}
		}
	}
	if path == "" {
		return outcome{state: NeedsSetup, observed: "no trusted Go executable found on PATH or via AID_GO"}
	}
	output, err := in.host.Probe(in.ctx, path, "version")
	if err != nil {
		return outcome{state: NeedsSetup, observed: path + ": the version probe failed"}
	}
	match := goVersion.FindStringSubmatch(output)
	if match == nil {
		return outcome{state: NeedsSetup, observed: path + ": unrecognized version answer"}
	}
	if !goVersionAtLeast(match[1], 1, 26) {
		return outcome{state: NeedsSetup, observed: match[1] + " at " + path + "; Go 1.26 or later is required"}
	}
	return outcome{state: Ready, observed: match[1] + " at " + path}
}

func checkSDK(in *inspection) outcome {
	if !in.macOS() {
		return outcome{state: Unsupported, observed: "the native build needs macOS"}
	}
	developer := in.developerDirectory()
	if developer == "" {
		return outcome{state: NeedsSetup, observed: "no developer directory is selected"}
	}
	clang := []string{"usr/bin/clang", "Toolchains/XcodeDefault.xctoolchain/usr/bin/clang"}
	sdk := []string{"SDKs/MacOSX.sdk", "Platforms/MacOSX.platform/Developer/SDKs/MacOSX.sdk"}
	found := func(candidates []string, kind EntryKind) bool {
		for _, candidate := range candidates {
			if entry, err := in.host.Stat(filepath.Join(developer, candidate)); err == nil && entry.Kind == kind {
				return true
			}
		}
		return false
	}
	switch {
	case !found(clang, Regular):
		return outcome{state: NeedsSetup, observed: developer + " has no clang"}
	case !found(sdk, Directory):
		return outcome{state: NeedsSetup, observed: developer + " has no macOS SDK"}
	}
	return outcome{state: Ready, observed: "clang and the macOS SDK in " + developer + "; not run"}
}

func checkNode(in *inspection) outcome {
	entries := filepath.SplitList(in.host.Getenv("PATH"))
	path, match, failure := in.probeVersion(versionProbe{"node", []string{"--version"}, nodeVersion}, entries, "on this shell's PATH")
	if failure != "" {
		return outcome{state: NeedsSetup, observed: failure}
	}
	return outcome{state: Ready, observed: "Node " + match[1] + " at " + path}
}
