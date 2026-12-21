package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jochenrieger/aid/internal/prerequisites"
	"github.com/jochenrieger/aid/internal/production"
	"github.com/jochenrieger/aid/internal/state"
)

const (
	demoUsage = "usage: aid demo [--port PORT] [--no-open]"
	// demoStartTimeout allows for the first-launch check macOS runs on a new
	// binary. demoStopTimeout exceeds the dashboard's own shutdown bound.
	demoStartTimeout = 20 * time.Second
	demoStopTimeout  = 4 * time.Second
	demoURLPrefix    = "AID listening: "
	// demoLineLimit bounds the startup line that names the URL.
	demoLineLimit = 4096
)

// demoHost holds the seams of `aid demo`.
type demoHost struct {
	executable func() (string, error)
	// run starts the dashboard, sends its URL once it listens and returns
	// after it has ended. Cancelling ctx stops it.
	run func(ctx context.Context, binary string, args []string, listening chan<- string, errout io.Writer) error
	// startTimeout replaces demoStartTimeout in tests.
	startTimeout time.Duration
}

// demo serves the healthy fixture from a temporary state directory until it
// is interrupted. It reads the installation to stay clear of it and writes
// nothing outside that directory.
func demo(ctx context.Context, args []string, env environment, out, errout io.Writer) int {
	flags := flag.NewFlagSet("aid demo", flag.ContinueOnError)
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), demoUsage)
		flags.PrintDefaults()
	}
	port := flags.Int("port", 0, "loopback port for the demo (default: a free port)")
	noOpen := flags.Bool("no-open", false, "print the one-time sign-in URL instead of opening a browser")
	switch parse(flags, args, out, errout) {
	case parseHelp:
		return exitDone
	case parseError:
		fmt.Fprintln(errout, usage)
		return exitUsage
	}
	portSet := false
	flags.Visit(func(f *flag.Flag) { portSet = portSet || f.Name == "port" })
	if portSet && (*port < 1 || *port > 65535) {
		fmt.Fprintln(errout, "--port must be between 1 and 65535")
		fmt.Fprintln(errout, usage)
		return exitUsage
	}
	// Closing the terminal window must clean up as well. nohup keeps its effect.
	if !signal.Ignored(syscall.SIGHUP) {
		hangup, stop := signal.NotifyContext(ctx, syscall.SIGHUP)
		defer stop()
		ctx = hangup
	}
	// Without a handler, writing to a closed pipe kills the process before it
	// has stopped the dashboard. Handled, the write fails and ends the demo.
	brokenPipe := make(chan os.Signal, 1)
	signal.Notify(brokenPipe, syscall.SIGPIPE)
	defer signal.Stop(brokenPipe)
	if err := runDemo(ctx, *port, *noOpen, env, out, errout); err != nil {
		fmt.Fprintln(errout, "aid demo:", prerequisites.HumanText(err.Error()))
		return exitFailed
	}
	fmt.Fprintln(out, "Demo ended. Its temporary files were removed.")
	return exitDone
}

func runDemo(ctx context.Context, port int, noOpen bool, env environment, out, errout io.Writer) (result error) {
	if env.demo.run == nil || env.demo.executable == nil || env.bootstrap == nil {
		return errors.New("no demo host was supplied. Nothing was started.")
	}
	installedPort := installedDashboardPort(env.host)
	if port == production.Port || port == installedPort {
		return fmt.Errorf("port %d belongs to the installed AID; choose another --port or omit it to use a free one", port)
	}
	binary, err := demoDashboard(env)
	if err != nil {
		return err
	}
	if port != 0 {
		probe, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err != nil {
			return fmt.Errorf("port %d is unavailable; choose another --port or omit it to use a free one", port)
		}
		probe.Close()
	}
	parent, err := demoTemporaryRoot()
	if err != nil {
		return err
	}
	for _, installed := range installedStateDirectories(env.host) {
		if !outside(installed, parent) {
			return errors.New("the temporary directory could not be kept apart from the state directory of the installed AID; set TMPDIR to another directory")
		}
	}
	dir, err := os.MkdirTemp(parent, "aid-demo-")
	if err != nil {
		return errors.New("the temporary directory is not writable; set TMPDIR to a writable directory")
	}
	defer func() {
		if os.RemoveAll(dir) != nil {
			result = errors.Join(result, fmt.Errorf("temporary files could not be removed; delete %s", dir))
		}
	}()

	childCtx, stop := context.WithCancel(ctx)
	listening, ended := make(chan string, 1), make(chan error, 1)
	go func() {
		ended <- env.demo.run(childCtx, binary, []string{"serve", "--fixture", "healthy", "--port", strconv.Itoa(port), "--state-dir", dir, "--history", "off"}, listening, errout)
		close(ended)
	}()
	// The directory is removed only after the dashboard has ended.
	defer func() { stop(); <-ended }()

	limit := env.demo.startTimeout
	if limit <= 0 {
		limit = demoStartTimeout
	}
	timeout := time.NewTimer(limit)
	defer timeout.Stop()
	var address string
	select {
	case <-ctx.Done():
		return nil
	case <-ended:
		if ctx.Err() != nil {
			return nil
		}
		return errors.New("the dashboard stopped before it was ready")
	case <-timeout.C:
		return errors.New("the dashboard did not become ready in time")
	case address = <-listening:
	}
	actual, err := demoPort(address)
	if err != nil {
		return err
	}
	if actual == production.Port || actual == installedPort {
		return errors.New("the free port chosen for the demo belongs to the installed AID; run aid demo again")
	}
	signIn, err := env.bootstrap(ctx, actual, dir)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	const ending = "The data is synthetic. Press Control-C to end the demo.\n"
	if noOpen || env.opener == nil {
		_, err = fmt.Fprintf(out, "AID demo, sign-in link (works once, within a minute): %s\n%s", signIn, ending)
	} else {
		if err := env.opener(ctx, signIn); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return errors.New("the browser could not be opened; run aid demo --no-open to print a one-time sign-in URL")
		}
		_, err = fmt.Fprintf(out, "AID demo opened in your browser: http://127.0.0.1:%d/\n%s", actual, ending)
	}
	if err != nil {
		return errors.New("the output was closed, so the demo ended; run aid demo in a terminal")
	}
	select {
	case <-ctx.Done():
		return nil
	case <-ended:
		// Control-C reaches the dashboard directly too and may end it first.
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(100 * time.Millisecond):
		}
		return errors.New("the dashboard stopped unexpectedly")
	}
}

// demoPort accepts only the loopback origin the dashboard reports.
func demoPort(address string) (int, error) {
	parsed, err := url.Parse(address)
	if err == nil && parsed.Scheme == "http" && parsed.Hostname() == "127.0.0.1" {
		if port, err := strconv.Atoi(parsed.Port()); err == nil && port >= 1 && port <= 65535 {
			return port, nil
		}
	}
	return 0, errors.New("the dashboard reported no loopback address")
}

const demoBuildHint = "run make build in the AID checkout, then ./bin/aid demo"

// demoDashboard finds the dashboard beside this executable, as in bin/ and in
// release bundles, else the installed release the LaunchAgent runs. The
// installed aid is a copy outside its release directory, so it has no such
// sibling. PATH is never searched, and an unsafe candidate is refused rather
// than skipped.
func demoDashboard(env environment) (string, error) {
	self, err := env.demo.executable()
	if err == nil && filepath.IsAbs(self) {
		self, err = filepath.EvalSymlinks(self)
	}
	if err != nil || !filepath.IsAbs(self) {
		return "", errors.New("the location of this aid command is unknown; run it by its full path")
	}
	name := "dashboard"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	sibling := filepath.Join(filepath.Dir(self), name)
	if _, err := os.Lstat(sibling); !errors.Is(err, os.ErrNotExist) {
		if err := trustedDashboard(sibling); err != nil {
			return "", err
		}
		return sibling, nil
	}
	binary, err := installedDashboardBinary(env.host)
	if err != nil {
		return "", err
	}
	if err := trustedDashboard(binary); err != nil {
		return "", err
	}
	return binary, nil
}

// installedDashboardBinary accepts only releases/<release>/bin/dashboard below
// the installed runtime, the one layout the service operator writes.
func installedDashboardBinary(host prerequisites.Host) (string, error) {
	arguments := installedDashboardArguments(host)
	if len(arguments) == 0 {
		return "", errors.New("the dashboard binary was not found; " + demoBuildHint)
	}
	refused := errors.New("the installed LaunchAgent names no dashboard in AID's runtime directory; " + demoBuildHint)
	installation, err := prerequisites.Inspect(host)
	if err != nil {
		return "", refused
	}
	binary := ""
	for i := 1; i < len(arguments); i++ {
		if arguments[i] == "serve" {
			binary = arguments[i-1]
			break
		}
	}
	tail := filepath.Join("releases", filepath.Base(filepath.Dir(filepath.Dir(binary))), "bin")
	if binary != filepath.Join(installation.Paths.Runtime, tail, "dashboard") {
		return "", refused
	}
	// The runtime directory is a real directory, as the operator requires, and
	// a link inside it must not lead out of it.
	if info, err := os.Lstat(installation.Paths.Runtime); err != nil || !info.IsDir() {
		return "", refused
	}
	root, rootErr := filepath.EvalSymlinks(installation.Paths.Runtime)
	directory, err := filepath.EvalSymlinks(filepath.Dir(binary))
	if rootErr != nil || err != nil || directory != filepath.Join(root, tail) {
		return "", refused
	}
	return binary, nil
}

// trustedDashboard applies the rules the operator and doctor use before they
// run a binary: a regular file, not a link, that only this user or root can
// replace.
func trustedDashboard(path string) error {
	system := prerequisites.NewSystem()
	file, err := system.Lstat(path)
	if err != nil || file.Kind != prerequisites.Regular {
		return fmt.Errorf("%s is not a regular file; %s", path, demoBuildHint)
	}
	if runtime.GOOS == "windows" {
		return nil // No POSIX owner or mode to read.
	}
	if file.Perm&0111 == 0 {
		return fmt.Errorf("%s is not executable; %s", path, demoBuildHint)
	}
	owned := func(entry prerequisites.Entry) bool {
		return entry.OwnerKnown && (entry.Owner == 0 || int(entry.Owner) == os.Getuid())
	}
	directory := filepath.Dir(path)
	if file.SpecialMode || !owned(file) {
		return fmt.Errorf("%s has unsafe ownership or permissions; delete it and %s", path, demoBuildHint)
	}
	// A rebuild under the same umask would give the same mode, so name the fix.
	if file.Perm&0022 != 0 {
		return fmt.Errorf("other users can change %s; run chmod go-w on it and on %s, then ./bin/aid demo", path, directory)
	}
	entry, err := system.Lstat(directory)
	if err != nil || entry.Kind != prerequisites.Directory || !owned(entry) {
		return fmt.Errorf("other users can change %s; move AID to a directory only you can write to", directory)
	}
	if entry.Perm&0022 != 0 {
		return fmt.Errorf("other users can change %s; run chmod go-w on it, then ./bin/aid demo", directory)
	}
	return nil
}

func installedDashboardArguments(host prerequisites.Host) []string {
	if host == nil {
		return nil
	}
	installation, err := prerequisites.Inspect(host)
	if err != nil || installation.Dashboard != prerequisites.Present {
		return nil
	}
	arguments, err := host.ReadDefinition(installation.Paths.Definition(prerequisites.DashboardLabel))
	if err != nil {
		return nil
	}
	return arguments
}

func installedStateDirectories(host prerequisites.Host) []string {
	var directories []string
	if directory, err := state.DefaultDirectory(); err == nil {
		directories = append(directories, directory)
	}
	if host == nil {
		return directories
	}
	if installation, err := prerequisites.Inspect(host); err == nil {
		directories = append(directories, installation.Paths.State)
	}
	arguments := installedDashboardArguments(host)
	for i := 0; i+1 < len(arguments); i++ {
		if arguments[i] == "--state-dir" && filepath.IsAbs(arguments[i+1]) {
			directories = append(directories, arguments[i+1])
		}
	}
	return directories
}

// demoTemporaryRoot resolves the temporary directory. TMPDIR may be relative
// or a link.
func demoTemporaryRoot() (string, error) {
	parent, err := filepath.Abs(os.TempDir())
	if err == nil {
		parent, err = filepath.EvalSymlinks(parent)
	}
	if err != nil || !filepath.IsAbs(parent) {
		return "", errors.New("the temporary directory is unavailable; set TMPDIR to a writable directory")
	}
	return parent, nil
}

// outside reports that path, which is absolute and resolved, is neither root
// nor below it. It compares file identity, so links and the case of a name do
// not matter. Anything it cannot read counts as not outside.
func outside(root, path string) bool {
	rootInfo, err := os.Stat(root)
	if errors.Is(err, os.ErrNotExist) {
		return true // Nothing lies in a directory that does not exist.
	}
	if err != nil || !filepath.IsAbs(path) {
		return false
	}
	for {
		info, err := os.Stat(path)
		if err != nil || os.SameFile(rootInfo, info) {
			return false
		}
		next := filepath.Dir(path)
		if next == path {
			return true
		}
		path = next
	}
}

// systemDemoRun keeps the dashboard in this process group, so a closed
// terminal reaches it even without this process.
func systemDemoRun(ctx context.Context, binary string, args []string, listening chan<- string, errout io.Writer) error {
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = []string{}
	cmd.Dir = "/"
	cmd.Stderr = errout
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = demoStopTimeout
	output, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		fmt.Fprintln(errout, "The dashboard binary could not be started:", prerequisites.HumanText(err.Error()))
		return err
	}
	// The other startup lines, such as the token file path, stay unprinted.
	line, err := bufio.NewReaderSize(io.LimitReader(output, demoLineLimit), demoLineLimit).ReadString('\n')
	if err == nil || len(line) == demoLineLimit {
		address, _ := strings.CutPrefix(strings.TrimSpace(line), demoURLPrefix)
		listening <- address
	}
	_, _ = io.Copy(io.Discard, output)
	return cmd.Wait()
}
