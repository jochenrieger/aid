// Package production implements the attended, current-user operator for AID's
// two fixed LaunchAgents. All process, clock and network effects are injected;
// filesystem operations are confined to verified account paths.
package production

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/jochenrieger/aid/internal/catalogueprovider"
	"github.com/jochenrieger/aid/internal/control"
)

type Job string

const (
	Dashboard Job = "dashboard"
	Control   Job = "control"
	Port          = 3140
	LogLimit      = 1024 * 1024
)

var jobs = []Job{Dashboard, Control}
var envNames = []string{"HOME", "USER", "LOGNAME", "PATH", "LANG", "TMPDIR"}
var releaseName = regexp.MustCompile(`^[0-9a-f]{12}\.\d{8}T\d{6}Z$`)
var shortRevision = regexp.MustCompile(`^[0-9a-f]{12}$`)
var protocolWord = regexp.MustCompile(`^[a-z0-9_-]{0,256}$`)
var revisionPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
var labelPattern = regexp.MustCompile(`^\S+ · ([0-9a-f]{12})$`)
var localePattern = regexp.MustCompile(`^[A-Za-z0-9_.@-]{1,64}$`)

func (j Job) Label() string { return "local.aid." + string(j) }
func (j Job) Binary() string {
	if j == Control {
		return "aid-control"
	}
	return "dashboard"
}
func validJob(j Job) bool { return j == Dashboard || j == Control }

type Account struct {
	UID        int
	Home, Name string
}
type Layout struct{ Runtime, State, Agents string }

func AccountLayout(a Account) Layout {
	s := filepath.Join(a.Home, "Library", "Application Support")
	return Layout{filepath.Join(s, "ai-dashboard-runtime"), filepath.Join(s, "ai-dashboard"), filepath.Join(a.Home, "Library", "LaunchAgents")}
}
func (p Layout) Definition(j Job) string { return filepath.Join(p.Agents, j.Label()+".plist") }
func (p Layout) Previous(j Job) string {
	return filepath.Join(p.Runtime, "definitions", j.Label()+".previous.plist")
}
func (p Layout) Log(j Job) string { return filepath.Join(p.Runtime, "logs", j.Binary()+".log") }
func (p Layout) Stage() string    { return filepath.Join(p.Runtime, "stage") }
func (p Layout) Releases() string { return filepath.Join(p.Runtime, "releases") }

type Spec struct {
	Version                           int
	Port                              int
	Release                           string
	Env                               map[string]string
	State, Mode, Catalogue, Tailscale string
	WorkspaceRoot, Producer           string
}

func validPort(p int) bool { return p >= 1 && p <= 65535 }

func (s Spec) effectivePort() int {
	if s.Port > 0 {
		return s.Port
	}
	return Port
}

func (s Spec) Revision() string {
	n := filepath.Base(s.Release)
	if len(n) < 12 {
		return ""
	}
	return n[:12]
}
func (s Spec) Binary(j Job) string { return filepath.Join(s.Release, "bin", j.Binary()) }

type Options struct {
	Command                                  string
	Job                                      Job
	Source                                   bool
	Bundle                                   string
	Port                                     int
	PortSet                                  bool
	Purge                                    bool
	Repair                                   bool
	Path, Catalogue, Mode, Tailscale         string
	PathSet, TailscaleSet, NoTailscale, JSON bool
	SetupRevision                            uint64
}

type Result struct {
	Code           int
	Stdout, Stderr string
	Err            error
}
type Command struct {
	Binary    string
	Args, Env []string
	Dir       string
	Timeout   time.Duration
	// StdoutLimit defaults to ProbeLimit. Only control status needs the larger
	// allowance for its complete, indented enrollment envelope.
	StdoutLimit int
	// ExtraFiles carries the already-open source-build output as child fd 3.
	// Directory anchors probe cwd. Executable supplies the expected identity
	// observed before named launch; it is not descriptor execution.
	ExtraFiles            []*os.File
	Directory, Executable *os.File
}
type ControlStatus struct {
	Schema       string `json:"schema"`
	Availability string `json:"availability"`
	Reason       string `json:"reason"`
	Epoch        string `json:"epoch"`
}
type Health struct {
	Revision string `json:"revision"`
	Modified *bool  `json:"modified"`
}

// Hold is an owned helper, never the supervisor. Release must end it within its
// bound, even when its input is ignored. A held helper must still be alive.
type Hold struct {
	State   string
	Release func() error
	Alive   func() bool
}

type Host struct {
	Platform, Arch, Root string
	// Root is the caller cwd until cleanMain verifies a source checkout.
	SourceRootVerified   bool
	Account              Account
	Paths                Layout
	PID                  int
	Environment          map[string]string
	TemporaryRoots       []string
	TailscaleApplication string
	Run                  func(context.Context, Command) Result
	BuildModules         func(string) (map[string]string, error)
	Hold                 func(context.Context, string, string) Hold
	Health               func(context.Context) *Health
	HealthAt             func(context.Context, int) *Health
	ProbePort            func(context.Context) bool
	ProbePortAt          func(context.Context, int) bool
	ProbePortBindAt      func(context.Context, int) bool
	ProcessExists        func(int) bool
	TempDir              func(context.Context) (string, error)
	// ProtectedTempBase is a trusted platform adapter, separate from the service
	// environment. It proves a canonical, platform-owned, non-movable ancestry.
	ProtectedTempBase func(context.Context) (string, error)
	Now               func() time.Time
	Sleep             func(context.Context, time.Duration) error
	Fault             func(string) error
	// Explicit authenticated readiness only. Status never calls Runtime.
	RevokeAll            func(context.Context, int, string) error
	Runtime              func(context.Context, string) (*RuntimeProof, error)
	RuntimeAt            func(context.Context, int, string) (*RuntimeProof, error)
	BoundView            func(context.Context, string, string) (control.Envelope, string)
	ProviderDependencies catalogueprovider.FilesystemDependencies
}

func (o *Operator) probePort(ctx context.Context, port int) bool {
	if port <= 0 {
		port = Port
	}
	if o.Host.ProbePortAt != nil {
		return o.Host.ProbePortAt(ctx, port)
	}
	if o.Host.ProbePort != nil {
		return o.Host.ProbePort(ctx)
	}
	return false
}

func (o *Operator) probePortBind(ctx context.Context, port int) bool {
	if port <= 0 {
		port = Port
	}
	if o.Host.ProbePortBindAt != nil {
		return o.Host.ProbePortBindAt(ctx, port)
	}
	return o.probePort(ctx, port)
}

func (o *Operator) health(ctx context.Context, port int) *Health {
	if port <= 0 {
		port = Port
	}
	if o.Host.HealthAt != nil {
		return o.Host.HealthAt(ctx, port)
	}
	if o.Host.Health != nil {
		return o.Host.Health(ctx)
	}
	return nil
}

func (o *Operator) runtimeProof(ctx context.Context, port int, token string) (*RuntimeProof, error) {
	if port <= 0 {
		port = Port
	}
	if o.Host.RuntimeAt != nil {
		return o.Host.RuntimeAt(ctx, port, token)
	}
	if o.Host.Runtime != nil {
		return o.Host.Runtime(ctx, token)
	}
	return nil, nil
}

type Operator struct {
	Host         *Host
	Out          io.Writer
	beforeChange func(context.Context) error
	// Checkout-link migration is authorized only by this explicit source
	// operation, independent of the host's contributor path-safety evidence.
	artifactSourceVerified  bool
	artifactCallerDirectory string
	// removedAt records when this operator booted out a loaded job, so a
	// later bootstrap of the same job can wait for launchd to finish.
	removedAt map[Job]time.Time
}

func (o *Operator) log(format string, args ...any) {
	if o.Out != nil {
		fmt.Fprintln(o.Out, safeText(fmt.Sprintf(format, args...)))
	}
}

// Terminal controls and newlines in paths or errors cannot create extra output
// lines. Raw child output is never put into errors.
func safeText(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 32 || r == 127 || (r >= 0x80 && r <= 0x9f) {
			fmt.Fprintf(&b, "\\u%04x", r)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}
func cleanAbsolute(s string) bool {
	return filepath.IsAbs(s) && filepath.Clean(s) == s && !strings.ContainsAny(s, "\x00\r\n")
}

// NormalizeDirectoryPath strips a single benign trailing slash from an
// absolute directory path while rejecting double slashes, dot segments,
// relative paths and control bytes.
func NormalizeDirectoryPath(raw string) (string, bool) {
	if raw == "" || !filepath.IsAbs(raw) || strings.Contains(raw, "//") {
		return "", false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return "", false
		}
	}
	trimmed := raw
	if len(trimmed) > 1 && strings.HasSuffix(trimmed, "/") {
		trimmed = strings.TrimSuffix(trimmed, "/")
	}
	if filepath.Clean(trimmed) != trimmed {
		return "", false
	}
	return trimmed, true
}
func refusal(format string, args ...any) error {
	return fmt.Errorf("%s", safeText(fmt.Sprintf(format, args...)))
}
func (o *Operator) fault(point string) error {
	if o.Host.Fault != nil {
		return o.Host.Fault(point)
	}
	return nil
}
func envList(env map[string]string) []string {
	out := make([]string, 0, 6)
	for _, n := range envNames {
		out = append(out, n+"="+env[n])
	}
	return out
}
