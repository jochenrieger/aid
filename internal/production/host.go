package production

import (
	"bufio"
	"bytes"
	"context"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"reflect"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	aidbuildinfo "github.com/jochenrieger/aid/internal/buildinfo"
)

const ProbeLimit = 16 * 1024

// ControlStatusLimit preserves the former Node capture allowance for status.
// Its CLI indents the protocol's bounded 512 KiB compact response; ordinary
// probes and every command's stderr retain ProbeLimit.
const ControlStatusLimit = 1024 * 1024
const probeTimeout = 10 * time.Second

// Capabilities is public build metadata only. Neither command uses it to
// inspect the host or initialize application state.
type Capabilities struct {
	Schema             string   `json:"schema"`
	Binary             string   `json:"binary"`
	Revision           *string  `json:"revision"`
	DefinitionVersions []int    `json:"definitionVersions"`
	CatalogueModes     []string `json:"catalogueModes"`
	OptionalTailscale  bool     `json:"optionalTailscale"`
	MutualAuth         bool     `json:"mutualAuth,omitempty"`
}

func WriteCapabilities(w io.Writer, binary string) error {
	return json.NewEncoder(w).Encode(Capabilities{"aid.capabilities/1", binary, aidbuildinfo.Read().Revision, []int{1, 2, 3, 4}, []string{"none", "external", "bundled"}, true, true})
}

// NewSystem ignores HOME and resolves service paths from the user database.
// No launchd or project operation is performed here. Cwd is relevant only
// to explicit --source.
func NewSystem() (*Host, error) {
	uid := os.Getuid()
	a, e := user.LookupId(strconv.Itoa(uid))
	if e != nil || uid <= 0 {
		return nil, refusal("the current non-root account could not be verified")
	}
	// Installed operations do not depend on the original download directory,
	// or even a surviving caller cwd. Only --source requires a checkout.
	root, _ := os.Getwd()
	h := &Host{Platform: runtime.GOOS, Arch: runtime.GOARCH, Root: root, Account: Account{uid, a.HomeDir, a.Username}, PID: os.Getpid(), Environment: map[string]string{}, Now: time.Now, ProcessExists: nativeProcessExists}
	h.Paths = AccountLayout(h.Account)
	for _, n := range []string{"LANG", "TMPDIR", "PATH", "AID_GO", "AID_GOCACHE", "AID_GOMODCACHE", "DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG", "DDEV_XDG_CONFIG_HOME"} {
		if v, ok := os.LookupEnv(n); ok {
			h.Environment[n] = v
		}
	}
	h.TemporaryRoots = []string{"/tmp", "/private/tmp", "/private/var/folders"}
	if v := h.Environment["TMPDIR"]; filepath.IsAbs(v) {
		h.TemporaryRoots = append(h.TemporaryRoots, v)
	}
	h.TailscaleApplication = TailscaleApplication
	h.Run = runCommand
	h.RuntimeAt = readRuntimeAt
	h.Runtime = func(ctx context.Context, token string) (*RuntimeProof, error) {
		return readRuntimeAt(ctx, Port, token)
	}
	h.BoundView = systemBoundView
	h.BuildModules = readBuildModules
	h.ProtectedTempBase = func(ctx context.Context) (string, error) {
		return nativeProtectedTempBase(ctx, h.Account.UID)
	}
	h.Hold = func(ctx context.Context, binary, state string) Hold {
		return holdHelper(ctx, binary, state, 2*time.Second, 5*time.Second)
	}
	h.TempDir = func(ctx context.Context) (string, error) {
		r := h.Run(ctx, Command{Binary: "/usr/bin/getconf", Args: []string{"DARWIN_USER_TEMP_DIR"}, Env: []string{}, Dir: "/", Timeout: probeTimeout})
		if !success(r) {
			return "", errors.New("private temporary directory unavailable")
		}
		return strings.TrimSpace(r.Stdout), nil
	}
	h.Sleep = func(ctx context.Context, d time.Duration) error {
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}
	h.ProbePortAt = func(ctx context.Context, port int) bool {
		if !validPort(port) {
			return false
		}
		return probePortAddress(ctx, "127.0.0.1:"+strconv.Itoa(port))
	}
	h.ProbePortBindAt = func(ctx context.Context, port int) bool {
		if !validPort(port) {
			return false
		}
		return probePortBindAddress(ctx, "127.0.0.1:"+strconv.Itoa(port))
	}
	h.ProbePort = func(ctx context.Context) bool { return h.ProbePortAt(ctx, Port) }
	h.HealthAt = func(ctx context.Context, port int) *Health {
		if !validPort(port) {
			return nil
		}
		ctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		req, e := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(port)+"/healthz", nil)
		if e != nil {
			return nil
		}
		transport := &http.Transport{Proxy: nil}
		defer transport.CloseIdleConnections()
		client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redirect refused") }}
		response, e := client.Do(req)
		if e != nil {
			return nil
		}
		defer response.Body.Close()
		if response.StatusCode != 200 {
			return nil
		}
		data, e := io.ReadAll(io.LimitReader(response.Body, ProbeLimit+1))
		if e != nil || len(data) > ProbeLimit {
			return nil
		}
		var health Health
		if json.Unmarshal(data, &health) != nil || !shortRevision.MatchString(health.Revision) {
			return nil
		}
		return &health
	}
	h.Health = func(ctx context.Context) *Health { return h.HealthAt(ctx, Port) }
	return h, nil
}

func probePortBindAddress(ctx context.Context, addr string) bool {
	var lc net.ListenConfig
	l, err := lc.Listen(ctx, "tcp4", addr)
	if err != nil {
		return false
	}
	return l.Close() == nil
}

func success(r Result) bool {
	return r.Err == nil && r.Code == 0 && len(r.Stdout) <= ProbeLimit && len(r.Stderr) <= ProbeLimit
}

type boundedOutput struct {
	b        bytes.Buffer
	limit    int
	exceeded bool
}

func (b *boundedOutput) Write(data []byte) (int, error) {
	if len(data) > b.limit-b.b.Len() {
		b.exceeded = true
		return 0, errors.New("output limit")
	}
	return b.b.Write(data)
}
func runCommand(ctx context.Context, c Command) Result {
	if c.Directory != nil {
		return runDirectoryCommand(ctx, c)
	}
	if c.Timeout <= 0 {
		c.Timeout = probeTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.Binary, c.Args...)
	cmd.Dir = c.Dir
	cmd.ExtraFiles = c.ExtraFiles
	cmd.Env = c.Env
	if cmd.Env == nil {
		cmd.Env = []string{}
	}
	cmd.WaitDelay = time.Second
	stdoutLimit := c.StdoutLimit
	if stdoutLimit <= 0 {
		stdoutLimit = ProbeLimit
	}
	out := boundedOutput{limit: stdoutLimit}
	errout := boundedOutput{limit: ProbeLimit}
	cmd.Stdout = &out
	cmd.Stderr = &errout
	e := cmd.Run()
	r := Result{Code: 0, Stdout: out.b.String(), Stderr: errout.b.String()}
	if e != nil {
		r.Code = -1
		var exit *exec.ExitError
		if errors.As(e, &exit) && exit.ExitCode() >= 0 {
			r.Code = exit.ExitCode()
		} else {
			r.Err = errors.New("command failed")
		}
	}
	if ctx.Err() != nil || out.exceeded || errout.exceeded {
		r.Err = errors.New("command timeout or output limit")
	}
	return r
}

// holdHelper owns exactly one child. It never signals the supervisor, uses
// bounded line input and bounded teardown, and reaps even silent helpers.
func holdHelper(ctx context.Context, binary, state string, answerWait, endWait time.Duration) Hold {
	cmd := exec.Command(binary, "hold", "--state-dir", state)
	cmd.Env = []string{}
	cmd.Dir = "/"
	cmd.WaitDelay = time.Second
	input, e := cmd.StdinPipe()
	if e != nil {
		return Hold{State: "unsafe"}
	}
	output, writer, e := os.Pipe()
	if e != nil {
		input.Close()
		return Hold{State: "unsafe"}
	}
	cmd.Stdout = writer
	if cmd.Start() != nil {
		input.Close()
		writer.Close()
		output.Close()
		return Hold{State: "unsafe"}
	}
	_ = writer.Close()
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	var once sync.Once
	ended := func() bool {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}
	stop := func(wait time.Duration) error {
		once.Do(func() {
			_ = input.Close()
			timer := time.NewTimer(wait)
			defer timer.Stop()
			select {
			case <-done:
			case <-timer.C:
				_ = cmd.Process.Kill()
				timer2 := time.NewTimer(time.Second)
				defer timer2.Stop()
				select {
				case <-done:
				case <-timer2.C:
				}
			}
			_ = output.Close()
		})
		if !ended() {
			return errors.New("owned hold helper did not end")
		}
		return nil
	}
	answer := make(chan string, 1)
	go func() {
		reader := bufio.NewReader(io.LimitReader(output, 65))
		line, e := reader.ReadString('\n')
		if e != nil || len(line) > 64 {
			answer <- "unsafe"
			return
		}
		answer <- strings.TrimSuffix(line, "\n")
	}()
	timer := time.NewTimer(answerWait)
	defer timer.Stop()
	var stateWord string
	select {
	case <-ctx.Done():
		stateWord = "silent"
	case <-timer.C:
		stateWord = "silent"
	case stateWord = <-answer:
	}
	if stateWord == "held" && !ended() {
		return Hold{State: "held", Release: func() error { return stop(endWait) }, Alive: func() bool { return !ended() }}
	}
	_ = stop(0)
	if stateWord != "busy" && stateWord != "missing" && stateWord != "silent" {
		stateWord = "unsafe"
	}
	return Hold{State: stateWord}
}

// FileOwner reads the numeric UID from the platform stat record by reflection,
// keeping callers portable across platforms without per-OS variants.
func FileOwner(info fs.FileInfo) (int, bool) {
	if info == nil {
		return 0, false
	}
	v := reflect.ValueOf(info.Sys())
	if v.Kind() == reflect.Pointer && !v.IsNil() {
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return 0, false
	}
	f := v.FieldByName("Uid")
	if !f.IsValid() || !f.CanUint() {
		return 0, false
	}
	return int(f.Uint()), true
}

func owner(info os.FileInfo) (int, bool) {
	return FileOwner(info)
}
func commandFailure(what string, r Result) error {
	if r.Err != nil {
		return refusal("%s failed or exceeded its time/output bound", what)
	}
	return refusal("%s failed (exit %d)", what, r.Code)
}
func (o *Operator) command(ctx context.Context, binary string, args ...string) Result {
	return o.Host.Run(ctx, Command{Binary: binary, Args: args, Env: []string{}, Dir: "/", Timeout: probeTimeout})
}
func (o *Operator) version(ctx context.Context, binary, revision string) error {
	r := o.command(ctx, binary, "version")
	return validateVersionResult(r, revision)
}
func validateVersionResult(r Result, revision string) error {
	if !success(r) {
		return commandFailure("release version probe", r)
	}
	match := labelPattern.FindStringSubmatch(strings.TrimSpace(r.Stdout))
	if len(match) != 2 || match[1] != revision || strings.TrimSpace(r.Stderr) != "" {
		return refusal("release binary does not report the expected clean revision")
	}
	return nil
}
func (o *Operator) statusControl(ctx context.Context, binary string) ControlStatus {
	if o.trustBinary(binary) != nil {
		return ControlStatus{Availability: "error", Reason: "untrusted status binary"}
	}
	r := o.Host.Run(ctx, Command{Binary: binary, Args: []string{"status", "--state-dir", o.Host.Paths.State}, Env: []string{}, Dir: "/", Timeout: probeTimeout, StdoutLimit: ControlStatusLimit})
	var s ControlStatus
	var fields map[string]json.RawMessage
	var schema string
	parseErr := strictJSON([]byte(r.Stdout), &fields)
	_ = json.Unmarshal(fields["schema"], &schema)
	if schema != "aid.controls/v1" || parseErr != nil || r.Err != nil || len(r.Stdout) > ControlStatusLimit || len(r.Stderr) > ProbeLimit || json.Unmarshal([]byte(r.Stdout), &s) != nil || len(s.Epoch) > 256 || len(s.Reason) > 256 || s.Availability == "ok" && r.Code != 0 || (s.Availability != "ok" && s.Availability != "unavailable") || !protocolWord.MatchString(s.Reason) {
		return ControlStatus{Availability: "error", Reason: "no verified answer"}
	}
	return s
}
func (o *Operator) wait(ctx context.Context, limit time.Duration, test func() (bool, error)) (bool, error) {
	end := o.Host.Now().Add(limit)
	for {
		if e := ctx.Err(); e != nil {
			return false, e
		}
		yes, e := test()
		if e != nil || yes {
			return yes, e
		}
		if !o.Host.Now().Before(end) {
			return false, nil
		}
		if e = o.Host.Sleep(ctx, 500*time.Millisecond); e != nil {
			return false, e
		}
	}
}
func containsPath(root, p string) bool {
	return p == root || strings.HasPrefix(p, root+string(filepath.Separator))
}

func readBuildModules(binary string) (map[string]string, error) {
	info, err := buildinfo.ReadFile(binary)
	if err != nil {
		return nil, errors.New("built module metadata is unavailable")
	}
	return buildModulesFrom(info)
}

const (
	aidModulePath = "github.com/jochenrieger/aid"
	minGoMajor    = 1
	minGoMinor    = 26
)

func goVersionAtLeast(version string, wantMajor, wantMinor int) bool {
	v := strings.TrimPrefix(strings.TrimSpace(version), "go")
	parts := strings.Split(v, ".")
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

func buildModulesFrom(info *debug.BuildInfo) (map[string]string, error) {
	if info == nil || !goVersionAtLeast(info.GoVersion, minGoMajor, minGoMinor) || info.Main.Path != aidModulePath {
		return nil, errors.New("built module identity does not match AID")
	}
	modules := map[string]string{}
	for _, dependency := range info.Deps {
		if _, duplicate := modules[dependency.Path]; duplicate {
			return nil, errors.New("duplicate built module metadata")
		}
		version := dependency.Version
		if dependency.Replace != nil {
			version = "replaced"
		}
		modules[dependency.Path] = version
	}
	return modules, nil
}
