// Command aid provides the read-only doctor, attended setup guide and explicit
// current-user service operator and contributor release preparation.
package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jochenrieger/aid/internal/buildinfo"
	"github.com/jochenrieger/aid/internal/prerequisites"
	"github.com/jochenrieger/aid/internal/production"
	"github.com/jochenrieger/aid/internal/setupguide"
	"github.com/jochenrieger/aid/internal/state"
)

const usage = `usage: aid setup [--workspace DIR] [--verbose] [--bundle DIR] [--port PORT] [--yes | --apply] [--no-open]
       aid demo [--port PORT] [--no-open]
       aid open [--port PORT] [--state-dir DIR] [--revoke-all] [--no-open]
       aid workspace <add|list|remove> [DIR] [--port PORT] [--state-dir DIR]
       aid doctor [--capability core|work|artifacts|ddev|tailscale]... [--json]
       aid service <install|update|apply-setup|rollback|restart|remove|status> [options]
       aid release prepare --output DIR
       aid version

Internal plumbing commands (used by release verification):
       aid provenance
       aid capabilities`

const (
	doctorUsage       = "usage: aid doctor [--capability core|work|artifacts|ddev|tailscale]... [--json]"
	setupUsage        = "usage: aid setup [--workspace DIR] [--verbose] [--bundle DIR] [--port PORT] [--yes | --apply] [--no-open]"
	openUsage         = "usage: aid open [--port PORT] [--state-dir DIR] [--revoke-all] [--no-open]"
	workspaceUsage    = "usage: aid workspace <add DIR|list|remove DIR_OR_ID> [--port PORT] [--state-dir DIR]"
	releaseUsage      = "usage: aid release prepare --output DIR"
	versionUsage      = "usage: aid version"
	provenanceUsage   = "usage: aid provenance (internal release verification plumbing)"
	capabilitiesUsage = "usage: aid capabilities (internal release verification plumbing)"
)

// Exit statuses of the frozen CLI contract.
const (
	exitDone    = 0
	exitFailed  = 1
	exitUsage   = 2
	openTimeout = 10 * time.Second
)

type environment struct {
	host         prerequisites.Host
	operator     setupguide.Operator
	opener       func(context.Context, string) error
	bootstrap    func(ctx context.Context, port int, stateDir string) (string, error)
	revokeAll    func(ctx context.Context, port int, stateDir string) error
	checkPath    func(rawPath string, includeCheckout bool) production.PathInspection
	workspaceAdd func(ctx context.Context, port int, stateDir, dirPath string, out io.Writer) error
	input        io.Reader
	interactive  bool
	service      func(context.Context, production.Options, io.Writer) error
	prepare      func(context.Context, string, io.Writer) error
	demo         demoHost
}

func systemEnvironment() environment {
	env := environment{host: prerequisites.NewSystem(), service: systemService, prepare: systemPrepare,
		bootstrap: systemBootstrapURL, revokeAll: systemRevokeAll, checkPath: systemCheckPath, workspaceAdd: workspaceAdd, input: os.Stdin, interactive: terminal(os.Stdin),
		demo: demoHost{executable: os.Executable, run: systemDemoRun}}
	env.operator = guideOperator{service: env.service, path: env.host.Getenv("PATH"), out: os.Stdout}
	if runtime.GOOS == "darwin" {
		env.opener = openURL
	}
	return env
}

func systemCheckPath(rawPath string, includeCheckout bool) production.PathInspection {
	host, err := production.NewSystem()
	if err != nil {
		return production.InspectDeclaredPath(rawPath, os.Getuid(), []string{"/tmp", "/private/tmp", "/private/var/folders"})
	}
	return host.InspectDeclaredPath(rawPath, includeCheckout)
}

// openURL hands the fixed page address to /usr/bin/open, without a shell.
func openURL(ctx context.Context, url string) error {
	ctx, cancel := context.WithTimeout(ctx, openTimeout)
	defer cancel()
	return exec.CommandContext(ctx, "/usr/bin/open", url).Run()
}

// terminal reports a character device that is not the null device.
func terminal(file *os.File) bool {
	info, err := file.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	null, err := os.Stat(os.DevNull)
	return err != nil || !os.SameFile(info, null)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], systemEnvironment(), os.Stdout, os.Stderr))
}

func isHelpFlag(arg string) bool { return arg == "-h" || arg == "--help" }

func hasHelpFlag(args []string) bool {
	for _, arg := range args {
		if isHelpFlag(arg) {
			return true
		}
	}
	return false
}

func run(ctx context.Context, args []string, env environment, out, errout io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(errout, usage)
		return exitUsage
	}
	if len(args) == 1 && isHelpFlag(args[0]) {
		fmt.Fprintln(out, usage)
		return exitDone
	}
	switch args[0] {
	case "provenance":
		if len(args) == 2 && isHelpFlag(args[1]) {
			fmt.Fprintln(out, provenanceUsage)
			return exitDone
		}
		if len(args) != 1 {
			break
		}
		if buildinfo.WriteCatalogue(out) != nil {
			return exitFailed
		}
		return exitDone
	case "capabilities":
		if len(args) == 2 && isHelpFlag(args[1]) {
			fmt.Fprintln(out, capabilitiesUsage)
			return exitDone
		}
		if len(args) != 1 {
			break
		}
		if production.WriteCapabilities(out, "aid") != nil {
			return exitFailed
		}
		return exitDone
	case "version":
		if len(args) == 2 && isHelpFlag(args[1]) {
			fmt.Fprintln(out, versionUsage)
			return exitDone
		}
		if len(args) != 1 {
			break
		}
		fmt.Fprintln(out, buildinfo.Read().Label())
		return exitDone
	case "doctor":
		return doctor(ctx, args[1:], env, out, errout)
	case "setup":
		return setup(ctx, args[1:], env, out, errout)
	case "demo":
		return demo(ctx, args[1:], env, out, errout)
	case "open":
		return openDashboard(ctx, args[1:], env, out, errout)
	case "workspace":
		return workspaceCommand(ctx, args[1:], env, out, errout)
	case "service":
		if hasHelpFlag(args[1:]) {
			fmt.Fprintln(out, production.Usage)
			return exitDone
		}
		opts, err := production.ParseOptions(args[1:])
		if err != nil {
			fmt.Fprintln(errout, "aid service:", prerequisites.HumanText(err.Error()))
			fmt.Fprintln(errout, production.Usage)
			return exitUsage
		}
		if env.service == nil {
			fmt.Fprintln(errout, "aid service: no native operator host was supplied. Nothing was changed.")
			return exitFailed
		}
		if err := env.service(ctx, opts, out); err != nil {
			fmt.Fprintln(errout, "aid service:", prerequisites.HumanText(err.Error()))
			return exitFailed
		}
		return exitDone
	case "release":
		return release(ctx, args[1:], env, out, errout)
	}
	fmt.Fprintln(errout, usage)
	return exitUsage
}

type singleStringFlag struct {
	value string
	set   bool
}

func (f *singleStringFlag) String() string { return f.value }

func (f *singleStringFlag) Set(value string) error {
	if f.set {
		return errors.New("flag may only be specified once")
	}
	f.value = value
	f.set = true
	return nil
}

func release(ctx context.Context, args []string, env environment, out, errout io.Writer) int {
	if len(args) == 1 && isHelpFlag(args[0]) {
		fmt.Fprintln(out, releaseUsage)
		return exitDone
	}
	if len(args) == 0 || args[0] != "prepare" {
		fmt.Fprintln(errout, usage)
		return exitUsage
	}
	flags := flag.NewFlagSet("aid release prepare", flag.ContinueOnError)
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), releaseUsage)
		flags.PrintDefaults()
	}
	var output singleStringFlag
	flags.Var(&output, "output", "fresh canonical absolute directory for the prepared bundle")
	status := parse(flags, args[1:], out, errout)
	if status == parseHelp {
		return exitDone
	}
	if status != parseOK {
		fmt.Fprintln(errout, usage)
		return exitUsage
	}
	if !output.set || output.value == "" {
		fmt.Fprintln(errout, "aid release prepare: --output DIR is required")
		fmt.Fprintln(errout, usage)
		return exitUsage
	}
	normalized, ok := production.NormalizeDirectoryPath(output.value)
	if !ok || normalized == "/" {
		fmt.Fprintln(errout, "aid release prepare: --output must be a clean absolute directory path")
		fmt.Fprintln(errout, usage)
		return exitUsage
	}
	if env.prepare == nil {
		fmt.Fprintln(errout, "aid release: no preparation host was supplied. Nothing was changed.")
		return exitFailed
	}
	if err := env.prepare(ctx, normalized, out); err != nil {
		fmt.Fprintln(errout, "aid release:", prerequisites.HumanText(err.Error()))
		return exitFailed
	}
	return exitDone
}

// capabilities collects repeated --capability values in registry order.
type capabilities []prerequisites.Capability

func (c *capabilities) String() string { return "" }

func (c *capabilities) Set(value string) error {
	capability := prerequisites.Capability(value)
	if !slices.Contains(prerequisites.DoctorCapabilities, capability) {
		return errors.New("must be core, work, artifacts, ddev or tailscale")
	}
	if !slices.Contains(*c, capability) {
		*c = append(*c, capability)
	}
	return nil
}

type parseStatus int

const (
	parseOK parseStatus = iota
	parseHelp
	parseError
)

func parse(flags *flag.FlagSet, args []string, out, errout io.Writer) parseStatus {
	help := flags.Usage
	flags.Usage = func() {}
	flags.SetOutput(errout)
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			flags.SetOutput(out)
			if help != nil {
				help()
			}
			return parseHelp
		}
		return parseError
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(errout, "unexpected argument:", flags.Arg(0))
		return parseError
	}
	return parseOK
}

func doctor(ctx context.Context, args []string, env environment, out, errout io.Writer) int {
	flags := flag.NewFlagSet("aid doctor", flag.ContinueOnError)
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), doctorUsage)
		flags.PrintDefaults()
	}
	var selected capabilities
	flags.Var(&selected, "capability", "check only this capability; repeatable")
	asJSON := flags.Bool("json", false, "print aid.doctor/1 JSON")
	switch parse(flags, args, out, errout) {
	case parseHelp:
		return exitDone
	case parseError:
		fmt.Fprintln(errout, usage)
		return exitUsage
	}
	report := prerequisites.Run(ctx, env.host, selected)
	if *asJSON {
		encoder := json.NewEncoder(out)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(report); err != nil {
			fmt.Fprintln(errout, "aid doctor: the report could not be written")
			return exitFailed
		}
	} else {
		fmt.Fprintln(out, "AID doctor: read-only checks; nothing was changed.")
		prerequisites.WriteText(out, report)
	}
	if blocking := report.Blocking(); len(blocking) > 0 {
		if !*asJSON {
			fmt.Fprintf(out, "\n%d required check(s) not ready. Optional ones never block core Services.\n", len(blocking))
		}
		return exitFailed
	}
	return exitDone
}

func setup(ctx context.Context, args []string, env environment, out, errout io.Writer) int {
	flags := flag.NewFlagSet("aid setup", flag.ContinueOnError)
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), setupUsage)
		flags.PrintDefaults()
	}
	var bundle, workspace singleStringFlag
	flags.Var(&workspace, "workspace", "register a project folder before opening Work")
	verbose := flags.Bool("verbose", false, "list skipped PATH entries and the declared PATH")
	flags.Var(&bundle, "bundle", "verified release bundle directory to install from")
	port := flags.Int("port", production.Port, "loopback port for the dashboard (default 3140)")
	yes := flags.Bool("yes", false, "accept setup confirmations non-interactively")
	apply := flags.Bool("apply", false, "confirm a new source for the project list, chosen in Work settings")
	noOpen := flags.Bool("no-open", false, "do not open the page in a browser")
	switch parse(flags, args, out, errout) {
	case parseHelp:
		return exitDone
	case parseError:
		fmt.Fprintln(errout, usage)
		return exitUsage
	}
	if workspace.set && strings.TrimSpace(workspace.value) == "" {
		fmt.Fprintln(errout, "--workspace requires a directory")
		return exitUsage
	}
	if *apply && *yes {
		fmt.Fprintln(errout, "--apply asks you to confirm the exact change and cannot be combined with --yes")
		return exitUsage
	}
	portSet := false
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "port" {
			portSet = true
		}
	})
	if *port < 1 || *port > 65535 {
		fmt.Fprintln(errout, "--port must be between 1 and 65535")
		fmt.Fprintln(errout, usage)
		return exitUsage
	}
	selectedPort := *port
	if inst, err := prerequisites.Inspect(env.host); err == nil && inst.Dashboard == prerequisites.Present {
		installedPort := installedDashboardPort(env.host)
		if inst.Installed() && portSet && selectedPort != installedPort {
			fmt.Fprintf(errout, "aid setup: AID is already installed on port %d; run `aid service restart dashboard --port %d` to change its port.\n", installedPort, selectedPort)
			return exitFailed
		}
		if !portSet {
			selectedPort = installedPort
		}
	}
	if selectedPort == production.Port {
		selectedPort = 0
	}
	normalizedBundle := ""
	if bundle.set {
		if bundle.value == "" {
			fmt.Fprintln(errout, "--bundle requires a clean absolute directory path")
			fmt.Fprintln(errout, usage)
			return exitUsage
		}
		normalized, ok := production.NormalizeDirectoryPath(bundle.value)
		if !ok || normalized == "/" {
			fmt.Fprintln(errout, "--bundle must be a clean absolute directory path")
			fmt.Fprintln(errout, usage)
			return exitUsage
		}
		normalizedBundle = normalized
	}
	var checkPath func(string) production.PathInspection
	if env.checkPath != nil {
		includeCheckout := normalizedBundle == ""
		checkPath = func(raw string) production.PathInspection {
			return env.checkPath(raw, includeCheckout)
		}
	}
	var bootstrap func(context.Context, int) (string, error)
	if env.bootstrap != nil {
		bootstrap = func(bCtx context.Context, targetPort int) (string, error) {
			return env.bootstrap(bCtx, targetPort, "")
		}
	}
	var configureWorkspace func(context.Context, string) error
	if env.workspaceAdd != nil {
		configureWorkspace = func(ctx context.Context, dir string) error {
			target, err := canonicalWorkspaceArg(dir)
			if err != nil {
				return err
			}
			installation, err := prerequisites.Inspect(env.host)
			if err != nil {
				return err
			}
			port := selectedPort
			if port == 0 {
				port = production.Port
			}
			return env.workspaceAdd(ctx, port, installation.Paths.State, target, out)
		}
	}
	guide := setupguide.Guide{Host: env.host, Operator: env.operator, Opener: env.opener, Bootstrap: bootstrap, CheckPath: checkPath,
		ConfigureWorkspace: configureWorkspace, Workspace: workspace.value, Verbose: *verbose,
		Input: env.input, Interactive: env.interactive, Yes: *yes, Apply: *apply, Out: out, Bundle: normalizedBundle, Port: selectedPort, NoOpen: *noOpen}
	if err := guide.Run(ctx); err != nil {
		fmt.Fprintln(errout, "aid setup:", err)
		return exitFailed
	}
	return exitDone
}

func openDashboard(ctx context.Context, args []string, env environment, out, errout io.Writer) int {
	flags := flag.NewFlagSet("aid open", flag.ContinueOnError)
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), openUsage)
		flags.PrintDefaults()
	}
	port := flags.Int("port", 0, "loopback port of the running dashboard (default: installed port or 3140)")
	var stateDir singleStringFlag
	flags.Var(&stateDir, "state-dir", "private state directory containing auth.token")
	noOpen := flags.Bool("no-open", false, "print the one-time sign-in URL instead of opening a browser")
	revokeAll := flags.Bool("revoke-all", false, "sign out every browser first, then sign in again here")
	switch parse(flags, args, out, errout) {
	case parseHelp:
		return exitDone
	case parseError:
		fmt.Fprintln(errout, usage)
		return exitUsage
	}
	if *port < 0 || *port > 65535 {
		fmt.Fprintln(errout, "--port must be between 1 and 65535")
		fmt.Fprintln(errout, usage)
		return exitUsage
	}
	resolvedState := ""
	if stateDir.set {
		normalized, ok := production.NormalizeDirectoryPath(stateDir.value)
		if !ok || normalized == "/" {
			fmt.Fprintln(errout, "--state-dir must be a clean absolute directory path")
			fmt.Fprintln(errout, usage)
			return exitUsage
		}
		resolvedState = normalized
	}
	targetPort := *port
	if targetPort == 0 {
		targetPort = installedDashboardPort(env.host)
	}
	if env.bootstrap == nil {
		fmt.Fprintln(errout, "aid open: bootstrap sign-in is unavailable.")
		return exitFailed
	}
	if *revokeAll {
		if env.revokeAll == nil {
			fmt.Fprintln(errout, "aid open: signing out every browser is unavailable.")
			return exitFailed
		}
		if err := env.revokeAll(ctx, targetPort, resolvedState); err != nil {
			fmt.Fprintln(errout, "aid open:", prerequisites.HumanText(err.Error()))
			return exitFailed
		}
		// stdout stays the bare URL under --no-open.
		fmt.Fprintln(errout, "Signed out every browser.")
	}
	bootstrapURL, err := env.bootstrap(ctx, targetPort, resolvedState)
	if err != nil {
		fmt.Fprintln(errout, "aid open:", prerequisites.HumanText(err.Error()))
		return exitFailed
	}
	if *noOpen || env.opener == nil {
		fmt.Fprintln(out, bootstrapURL)
		return exitDone
	}
	if err := env.opener(ctx, bootstrapURL); err != nil {
		fmt.Fprintf(errout, "aid open: browser could not be opened (%v). Re-run with --no-open to print a one-time sign-in URL.\n", prerequisites.HumanText(err.Error()))
		return exitFailed
	}
	fmt.Fprintf(out, "Opened http://127.0.0.1:%d/\n", targetPort)
	return exitDone
}

func installedDashboardPort(host prerequisites.Host) int {
	if host == nil {
		return production.Port
	}
	inst, err := prerequisites.Inspect(host)
	if err != nil || inst.Dashboard != prerequisites.Present {
		return production.Port
	}
	args, err := host.ReadDefinition(inst.Paths.Definition(prerequisites.DashboardLabel))
	if err != nil {
		return production.Port
	}
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--port" {
			if p, err := strconv.Atoi(args[i+1]); err == nil && p >= 1 && p <= 65535 {
				return p
			}
		}
	}
	return production.Port
}

func systemBootstrapURL(ctx context.Context, port int, stateDir string) (string, error) {
	token, err := systemOperatorToken(stateDir)
	if err != nil {
		return "", err
	}
	return requestBootstrapURL(ctx, systemPort(port), token, nil)
}

func systemRevokeAll(ctx context.Context, port int, stateDir string) error {
	token, err := systemOperatorToken(stateDir)
	if err != nil {
		return err
	}
	return requestRevokeAll(ctx, systemPort(port), token, nil)
}

func systemPort(port int) int {
	if port <= 0 || port > 65535 {
		return production.Port
	}
	return port
}

func systemOperatorToken(stateDir string) (string, error) {
	if stateDir == "" {
		if host, err := production.NewSystem(); err == nil {
			stateDir = host.Paths.State
		} else {
			def, defErr := state.DefaultDirectory()
			if defErr != nil {
				return "", errors.New("private state directory unavailable")
			}
			stateDir = def
		}
	}
	token, err := state.ReadOperatorToken(stateDir)
	if err != nil {
		return "", errors.New("could not read the AID token from the private state directory; ensure AID has started at least once")
	}
	return token, nil
}

func computeBootstrapProof(token, domain, authority, nonce, detail string) []byte {
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte(domain))
	mac.Write([]byte{'\n'})
	mac.Write([]byte(authority))
	mac.Write([]byte{'\n'})
	mac.Write([]byte(nonce))
	mac.Write([]byte{'\n'})
	mac.Write([]byte(detail))
	return mac.Sum(nil)
}

// requestBootstrapURL asks the local dashboard for a one-time sign-in code.
func requestBootstrapURL(ctx context.Context, port int, token string, client *http.Client) (string, error) {
	var payload struct {
		Code  string `json:"code"`
		Proof string `json:"proof"`
	}
	proven, err := postOperatorProof(ctx, port, token, client, "bootstrap", &payload)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(payload.Code) == "" || strings.TrimSpace(payload.Proof) == "" {
		return "", errors.New("dashboard returned an invalid bootstrap response")
	}
	if err := proven(payload.Code, payload.Proof); err != nil {
		return "", err
	}
	return fmt.Sprintf("http://127.0.0.1:%d/auth/bootstrap?code=%s", port, url.QueryEscape(payload.Code)), nil
}

// requestRevokeAll signs every browser out of the local dashboard.
func requestRevokeAll(ctx context.Context, port int, token string, client *http.Client) error {
	var payload struct {
		OK    bool   `json:"ok"`
		Proof string `json:"proof"`
	}
	proven, err := postOperatorProof(ctx, port, token, client, "revoke-all", &payload)
	if err != nil {
		return err
	}
	if !payload.OK {
		return errors.New("dashboard did not confirm that every browser is signed out")
	}
	return proven("revoked", payload.Proof)
}

// postOperatorProof authenticates mutually with the local dashboard using
// HMAC-SHA256 over a fresh nonce and timestamp. The permanent token is never
// transmitted over TCP, and an unverified listener cannot forge the reply MAC.
// The answer is untrusted until the returned function accepts its proof over
// the given detail.
func postOperatorProof(ctx context.Context, port int, token string, client *http.Client, operation string, payload any) (func(detail, proof string) error, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var nonceBytes [32]byte
	if _, err := rand.Read(nonceBytes[:]); err != nil {
		return nil, errors.New("randomness unavailable for dashboard request")
	}
	nonce := base64.RawURLEncoding.EncodeToString(nonceBytes[:])
	timestamp := time.Now().UTC().Format(time.RFC3339)
	authority := fmt.Sprintf("127.0.0.1:%d", port)
	origin := "http://" + authority
	proof := base64.RawURLEncoding.EncodeToString(
		computeBootstrapProof(token, "aid-auth-"+operation+"-v1", authority, nonce, timestamp),
	)
	reqBody, err := json.Marshal(map[string]string{
		"nonce":     nonce,
		"timestamp": timestamp,
		"proof":     proof,
	})
	if err != nil {
		return nil, errors.New("could not encode dashboard request")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/api/v1/auth/"+operation, bytes.NewReader(reqBody))
	if err != nil {
		return nil, errors.New("could not construct dashboard request")
	}
	req.Header.Set("Origin", origin)
	req.Header.Set("Content-Type", "application/json")
	if client == nil {
		transport := &http.Transport{Proxy: nil, DisableKeepAlives: true}
		defer transport.CloseIdleConnections()
		client = &http.Client{
			Transport:     transport,
			Timeout:       5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redirect refused") },
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("dashboard is not reachable at %s", origin)
	}
	defer resp.Body.Close()
	if operation == "revoke-all" && resp.StatusCode == http.StatusServiceUnavailable {
		return nil, errors.New("the dashboard could not save that every browser is signed out; check free disk space and the permissions of browser-sessions.json in AID's private folder, then run it again")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("dashboard refused sign-in %s (HTTP %d)", operation, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return nil, errors.New("could not read dashboard response")
	}
	if err := json.Unmarshal(body, payload); err != nil {
		return nil, fmt.Errorf("dashboard returned an invalid %s response", operation)
	}
	return func(detail, proof string) error {
		got, err := base64.RawURLEncoding.Strict().DecodeString(proof)
		expected := computeBootstrapProof(token, "aid-auth-"+operation+"-ok-v1", authority, nonce, detail)
		if err != nil || !hmac.Equal(got, expected) {
			return fmt.Errorf("listener at %s failed AID identity verification", origin)
		}
		return nil
	}, nil
}

// systemService is lazy: version, capabilities, usage and all injected CLI
// tests never resolve the real account or touch the installed runtime.
func systemService(ctx context.Context, opts production.Options, out io.Writer) error {
	host, err := production.NewSystem()
	if err != nil {
		return err
	}
	host.RevokeAll = systemRevokeAll
	return (&production.Operator{Host: host, Out: out}).Run(ctx, opts)
}

func systemPrepare(ctx context.Context, output string, out io.Writer) error {
	host, err := production.NewSystem()
	if err != nil {
		return err
	}
	return (&production.Operator{Host: host, Out: out}).Prepare(ctx, output)
}

type guideOperator struct {
	service func(context.Context, production.Options, io.Writer) error
	path    string
	out     io.Writer
}

func (g guideOperator) Available() error {
	if g.service == nil {
		return setupguide.ErrOperatorUnavailable
	}
	if runtime.GOOS != "darwin" {
		return errors.New("the service operator supports macOS only")
	}
	return nil
}
func (g guideOperator) Install(ctx context.Context, request setupguide.InstallRequest) error {
	return g.install(ctx, request, false)
}

func (g guideOperator) RepairInstall(ctx context.Context, request setupguide.InstallRequest) error {
	return g.install(ctx, request, true)
}

func (g guideOperator) install(ctx context.Context, request setupguide.InstallRequest, repair bool) error {
	path := request.Path
	if path == "" {
		path = g.path
	}
	opts := production.Options{Command: "install", Bundle: request.Bundle, Source: request.Bundle == "", Path: path, PathSet: true, Mode: "none", Repair: repair}
	if request.Port > 0 {
		opts.Port = request.Port
		opts.PortSet = true
	}
	return g.service(ctx, opts, g.out)
}

func (g guideOperator) Remove(ctx context.Context) error {
	if g.service == nil {
		return setupguide.ErrOperatorUnavailable
	}
	return g.service(ctx, production.Options{Command: "remove"}, g.out)
}

func (g guideOperator) ObserveSetup(ctx context.Context) (production.SetupChoice, error) {
	if err := ctx.Err(); err != nil {
		return production.SetupChoice{}, err
	}
	host, err := production.NewSystem()
	if err != nil {
		return production.SetupChoice{}, err
	}
	return production.ReadSetupChoice(host.Paths.State)
}

func (g guideOperator) ApplySetup(ctx context.Context, revision uint64) error {
	if g.service == nil {
		return setupguide.ErrOperatorUnavailable
	}
	return g.service(ctx, production.Options{Command: "apply-setup", SetupRevision: revision}, g.out)
}
