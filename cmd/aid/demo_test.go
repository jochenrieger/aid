package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/prerequisites"
	"github.com/jochenrieger/aid/internal/state"
)

const dashboardDefinition = home + "/Library/LaunchAgents/local.aid.dashboard.plist"

// demoRun records the one start a test expects.
type demoRun struct {
	started bool
	binary  string
	args    []string
	dir     string
	ended   bool
}

// demoEnvironment has a private temporary root, a dashboard file beside the
// executable and an injected runner that writes state as the real one does.
func demoEnvironment(t *testing.T, after func(ctx context.Context) error) (environment, *demoRun, *[]string, string) {
	t.Helper()
	temporary := t.TempDir()
	t.Setenv("TMPDIR", temporary)
	bin := privateDir(t)
	for _, name := range []string{"aid", "dashboard"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("synthetic"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	record, opened := &demoRun{}, &[]string{}
	env := testEnvironment(synthetic(false), opened)
	env.bootstrap = func(_ context.Context, port int, dir string) (string, error) {
		if dir != record.dir {
			return "", errors.New("the sign-in used another state directory")
		}
		return fmt.Sprintf("http://127.0.0.1:%d/auth/bootstrap?code=once", port), nil
	}
	env.demo = demoHost{
		executable: func() (string, error) { return filepath.Join(bin, "aid"), nil },
		run: func(ctx context.Context, binary string, args []string, listening chan<- string, _ io.Writer) error {
			record.started, record.binary, record.args = true, binary, args
			record.dir = args[slices.Index(args, "--state-dir")+1]
			if err := os.WriteFile(filepath.Join(record.dir, "auth.token"), []byte("secret-token"), 0600); err != nil {
				return err
			}
			listening <- "http://127.0.0.1:45678"
			err := after(ctx)
			if _, statErr := os.Stat(record.dir); statErr != nil {
				t.Error("the state directory was removed while the dashboard ran")
			}
			record.ended = true
			return err
		},
	}
	return env, record, opened, temporary
}

// privateDir is a directory the binary checks accept under any umask.
func privateDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func untilCancelled(ctx context.Context) error { <-ctx.Done(); return nil }

func requireEmpty(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatal("temporary files were left behind", entries, err)
	}
}

func TestDemoArguments(t *testing.T) {
	env, record, opened, temporary := demoEnvironment(t, untilCancelled)
	for _, args := range [][]string{{"--port", "0"}, {"--port", "65536"}, {"--port", "-1"}, {"--port", "x"}, {"extra"}, {"--state-dir", "/x"}} {
		code, out, errout := execute(env, append([]string{"demo"}, args...)...)
		if code != exitUsage || out != "" || !strings.Contains(errout, "aid demo [--port PORT] [--no-open]") {
			t.Fatal(args, code, out, errout)
		}
	}
	if code, out, errout := execute(env, "demo", "--help"); code != exitDone || !strings.Contains(out, demoUsage) || errout != "" {
		t.Fatal(code, out, errout)
	}
	if record.started || len(*opened) != 0 {
		t.Fatal("help or a usage error started the demo")
	}
	requireEmpty(t, temporary)
}

func TestDemoRefusesTheInstalledPort(t *testing.T) {
	env, record, _, temporary := demoEnvironment(t, untilCancelled)
	host := synthetic(true)
	host.Definitions = map[string][]string{dashboardDefinition: {"/r/bin/dashboard", "serve", "--port", "45678"}}
	env.host = host
	for _, port := range []string{"3140", "45678"} {
		if code, out, errout := execute(env, "demo", "--port", port); code != exitFailed || out != "" || !strings.Contains(errout, "belongs to the installed AID") {
			t.Fatal(port, code, out, errout)
		}
	}
	if record.started {
		t.Fatal("the demo started on the installed port")
	}
	// The synthetic dashboard reports 45678 although a free port was asked for.
	if code, out, errout := execute(env, "demo"); code != exitFailed || out != "" || !strings.Contains(errout, "belongs to the installed AID") || !record.ended {
		t.Fatal(code, out, errout)
	}
	requireEmpty(t, temporary)
}

func TestDemoRefusesAnOccupiedPort(t *testing.T) {
	env, record, _, temporary := demoEnvironment(t, untilCancelled)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	if code, _, errout := execute(env, "demo", "--port", port); code != exitFailed || !strings.Contains(errout, "is unavailable") || record.started {
		t.Fatal(code, errout)
	}
	requireEmpty(t, temporary)
}

func TestDemoRefusesTheInstalledStateDirectory(t *testing.T) {
	env, record, _, temporary := demoEnvironment(t, untilCancelled)
	host := synthetic(true)
	env.host = host
	nested := filepath.Join(temporary, "nested")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	host.Definitions = map[string][]string{dashboardDefinition: {"/r/bin/dashboard", "serve", "--state-dir", temporary}}
	for _, dir := range []string{temporary, nested} {
		t.Setenv("TMPDIR", dir)
		if code, _, errout := execute(env, "demo"); code != exitFailed || !strings.Contains(errout, "state directory of the installed AID") || record.started {
			t.Fatal(dir, code, errout)
		}
	}
	requireEmpty(t, nested)

	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(nested, link); err != nil {
		t.Fatal(err)
	}
	t.Chdir(temporary)
	for _, dir := range []string{".", "nested", "nested/..", link} {
		t.Setenv("TMPDIR", dir)
		if code, _, errout := execute(env, "demo"); code != exitFailed || !strings.Contains(errout, "state directory of the installed AID") || record.started {
			t.Fatal(dir, code, errout)
		}
	}
	requireEmpty(t, nested)
}

func TestDemoAcceptsARelativeTemporaryDirectory(t *testing.T) {
	env, record, _, _ := demoEnvironment(t, untilCancelled)
	elsewhere := privateDir(t)
	t.Chdir(filepath.Dir(elsewhere))
	t.Setenv("TMPDIR", filepath.Base(elsewhere))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var errout bytes.Buffer
	if code := run(ctx, []string{"demo"}, env, &demoOutput{seen: cancel}, &errout); code != exitDone {
		t.Fatal(code, errout.String())
	}
	if filepath.Dir(record.dir) != elsewhere || !record.ended {
		t.Fatalf("%+v", record)
	}
	requireEmpty(t, elsewhere)
}

func TestDemoStopsWhenTheDashboardNeverListens(t *testing.T) {
	env, _, opened, temporary := demoEnvironment(t, untilCancelled)
	ended := false
	env.demo.startTimeout = 20 * time.Millisecond
	env.demo.run = func(ctx context.Context, _ string, _ []string, _ chan<- string, _ io.Writer) error {
		<-ctx.Done()
		ended = true
		return ctx.Err()
	}
	code, out, errout := execute(env, "demo")
	if code != exitFailed || out != "" || !strings.Contains(errout, "did not become ready in time") || !ended || len(*opened) != 0 {
		t.Fatal(code, out, errout, ended)
	}
	requireEmpty(t, temporary)
}

// brokenOutput fails as a pipe without a reader does once SIGPIPE is handled.
type brokenOutput struct{}

func (brokenOutput) Write([]byte) (int, error) { return 0, syscall.EPIPE }

func TestDemoStopsWhenItsOutputIsClosed(t *testing.T) {
	env, record, _, temporary := demoEnvironment(t, untilCancelled)
	var errout bytes.Buffer
	code := run(context.Background(), []string{"demo", "--no-open"}, env, brokenOutput{}, &errout)
	if code != exitFailed || !strings.Contains(errout.String(), "output was closed") || !record.ended {
		t.Fatal(code, errout.String())
	}
	requireEmpty(t, temporary)
}

func TestDemoOpensSignedInAndCleansUpOnInterrupt(t *testing.T) {
	for _, noOpen := range []bool{false, true} {
		t.Run(fmt.Sprintf("noOpen=%v", noOpen), func(t *testing.T) {
			env, record, opened, temporary := demoEnvironment(t, untilCancelled)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			args := []string{"demo"}
			if noOpen {
				args = append(args, "--no-open")
			}
			out := &demoOutput{seen: cancel}
			var errout bytes.Buffer
			if code := run(ctx, args, env, out, &errout); code != exitDone || errout.Len() != 0 {
				t.Fatal(code, out, errout.String())
			}
			want := []string{"serve", "--fixture", "healthy", "--port", "0", "--state-dir", record.dir, "--history", "off"}
			if !slices.Equal(record.args, want) || filepath.Base(record.binary) != "dashboard" || !record.ended {
				t.Fatalf("%+v", record)
			}
			link := "http://127.0.0.1:45678/auth/bootstrap?code=once"
			if noOpen != strings.Contains(out.String(), link) || noOpen == slices.Contains(*opened, link) {
				t.Fatal("the sign-in link went to the wrong place", out, *opened)
			}
			for _, text := range []string{"http://127.0.0.1:45678/", "synthetic", "Control-C"} {
				if !strings.Contains(out.String(), text) {
					t.Fatal("missing", text, out)
				}
			}
			if strings.Contains(out.String(), "secret-token") {
				t.Fatal("the token was printed")
			}
			requireEmpty(t, temporary)
		})
	}
}

func TestDemoCleansUpWhenTheDashboardOrBrowserFails(t *testing.T) {
	env, _, _, temporary := demoEnvironment(t, func(context.Context) error { return errors.New("exit status 1") })
	if code, _, errout := execute(env, "demo"); code != exitFailed || !strings.Contains(errout, "stopped") {
		t.Fatal(code, errout)
	}
	requireEmpty(t, temporary)

	env, record, _, temporary := demoEnvironment(t, untilCancelled)
	env.opener = func(context.Context, string) error { return errors.New("no browser") }
	code, out, errout := execute(env, "demo")
	if code != exitFailed || !strings.Contains(errout, "--no-open") || strings.Contains(out+errout, "code=") || !record.ended {
		t.Fatal(code, out, errout)
	}
	requireEmpty(t, temporary)

	env, _, _, temporary = demoEnvironment(t, untilCancelled)
	env.demo.run = func(context.Context, string, []string, chan<- string, io.Writer) error {
		return errors.New("exit status 1")
	}
	if code, _, errout := execute(env, "demo"); code != exitFailed || !strings.Contains(errout, "before it was ready") {
		t.Fatal(code, errout)
	}
	requireEmpty(t, temporary)
}

func TestDemoFindsTheDashboard(t *testing.T) {
	env, _, _, temporary := demoEnvironment(t, untilCancelled)
	sibling, err := demoDashboard(env)
	if err != nil || filepath.Base(sibling) != "dashboard" {
		t.Fatal(sibling, err)
	}
	// A PATH link, as make install creates, resolves to the checkout.
	self, _ := env.demo.executable()
	link := filepath.Join(t.TempDir(), "aid")
	if err := os.Symlink(self, link); err != nil {
		t.Fatal(err)
	}
	env.demo.executable = func() (string, error) { return link, nil }
	if found, err := demoDashboard(env); err != nil || filepath.Base(found) != "dashboard" {
		t.Fatal(found, err)
	}
	// PATH is never a fallback for an unknown location.
	t.Setenv("PATH", filepath.Dir(sibling))
	for _, unknown := range []string{"aid", "", filepath.Join(filepath.Dir(sibling), "missing")} {
		env.demo.executable = func() (string, error) { return unknown, nil }
		if found, err := demoDashboard(env); err == nil || !strings.Contains(err.Error(), "full path") {
			t.Fatal(unknown, found, err)
		}
	}
	requireEmpty(t, temporary)
}

// TestDemoFindsTheInstalledDashboard covers the installed aid, which has no
// sibling and follows the LaunchAgent into the runtime directory only.
func TestDemoFindsTheInstalledDashboard(t *testing.T) {
	account, outsideRuntime := privateDir(t), privateDir(t)
	releases := filepath.Join(account, "Library", "Application Support", "ai-dashboard-runtime", "releases")
	installed := filepath.Join(releases, "0123456789ab.20260101T000000Z", "bin", "dashboard")
	foreign := filepath.Join(outsideRuntime, "bin", "dashboard")
	self := filepath.Join(account, "aid")
	for _, file := range []string{installed, foreign, self} {
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("synthetic"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outsideRuntime, filepath.Join(releases, "linked")); err != nil {
		t.Fatal(err)
	}
	env, record, _, _ := demoEnvironment(t, untilCancelled)
	env.demo.executable = func() (string, error) { return self, nil }
	if code, _, errout := execute(env, "demo"); code != exitFailed || !strings.Contains(errout, "not found; run make build") || record.started {
		t.Fatal(code, errout)
	}
	host := synthetic(false)
	host.User.Home = account
	definition := filepath.Join(account, "Library", "LaunchAgents", "local.aid.dashboard.plist")
	host.Entries[definition] = prerequisites.Entry{Kind: prerequisites.Regular, Perm: 0600}
	env.host = host
	name := func(binary string) {
		host.Definitions = map[string][]string{definition: {"/usr/bin/env", "-i", "PATH=/usr/bin", binary, "serve", "--port", "3140"}}
	}
	name(installed)
	if found, err := demoDashboard(env); err != nil || found != installed {
		t.Fatal(found, err)
	}
	for _, binary := range []string{foreign, "dashboard", filepath.Join(releases, "linked", "bin", "dashboard"),
		releases + "/../releases/0123456789ab.20260101T000000Z/bin/dashboard", filepath.Join(releases, "0123456789ab.20260101T000000Z", "bin", "aid")} {
		name(binary)
		if found, err := demoDashboard(env); err == nil || !strings.Contains(err.Error(), "names no dashboard in AID's runtime") {
			t.Fatal(binary, found, err)
		}
	}
}

func TestDemoRefusesAnUnsafeDashboard(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs POSIX modes")
	}
	for _, test := range []struct {
		name, want string
		change     func(binary string) error
	}{
		{"link", "not a regular file", func(b string) error {
			if err := os.Rename(b, b+".real"); err != nil {
				return err
			}
			return os.Symlink(b+".real", b)
		}},
		{"not executable", "not executable", func(b string) error { return os.Chmod(b, 0600) }},
		{"group-writable", "run chmod go-w on it and on", func(b string) error { return os.Chmod(b, 0720) }},
		{"world-writable", "run chmod go-w on it and on", func(b string) error { return os.Chmod(b, 0702) }},
		{"setuid", "unsafe ownership or permissions", func(b string) error { return os.Chmod(b, 0700|os.ModeSetuid) }},
		{"writable directory", "run chmod go-w on it, then", func(b string) error { return os.Chmod(filepath.Dir(b), 0777) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			env, record, _, temporary := demoEnvironment(t, untilCancelled)
			self, _ := env.demo.executable()
			if err := test.change(filepath.Join(filepath.Dir(self), "dashboard")); err != nil {
				t.Fatal(err)
			}
			if code, _, errout := execute(env, "demo"); code != exitFailed || !strings.Contains(errout, test.want) || record.started {
				t.Fatal(code, errout)
			}
			requireEmpty(t, temporary)
		})
	}
}

func TestDemoRunnerBoundsTheStartupLine(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script")
	}
	script := filepath.Join(privateDir(t), "dashboard")
	// Far more than the line limit and a pipe buffer, without a newline.
	if err := os.WriteFile(script, []byte("#!/bin/sh\npwd >&2\nexec /usr/bin/head -c 300000 /dev/zero\n"), 0700); err != nil {
		t.Fatal(err)
	}
	listening := make(chan string, 1)
	var errout bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := systemDemoRun(ctx, script, nil, listening, &errout); err != nil || errout.String() != "/\n" {
		t.Fatal(err, errout.String())
	}
	if _, err := demoPort(<-listening); err == nil {
		t.Fatal("an endless startup line was accepted")
	}
	cancel()
	errout.Reset()
	if err := systemDemoRun(ctx, script, nil, listening, &errout); err == nil || errout.Len() != 0 {
		t.Fatal("a cancelled start was reported", err, errout.String())
	}
}

// demoOutput calls seen once the closing line of the start message arrived.
type demoOutput struct {
	mu   sync.Mutex
	b    bytes.Buffer
	seen func()
}

func (o *demoOutput) Write(data []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n, err := o.b.Write(data)
	if strings.Contains(o.b.String(), "Control-C") && o.seen != nil {
		o.seen()
		o.seen = nil
	}
	return n, err
}

func (o *demoOutput) String() string { o.mu.Lock(); defer o.mu.Unlock(); return o.b.String() }

// TestDemoServesTheRealDashboard signs in to the real binary and stops it with
// a hangup, the signal only demo handles. Where the caller ignores hangups, as
// nohup does, demo keeps ignoring them and the test cancels instead.
func TestDemoServesTheRealDashboard(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs POSIX signals")
	}
	goBinary, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go test puts its own toolchain on PATH; none was found")
	}
	temporary, bin := t.TempDir(), privateDir(t)
	build := exec.Command(goBinary, "build", "-buildvcs=false", "-o", filepath.Join(bin, "dashboard"), "../dashboard")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	for _, name := range []string{"aid", "dashboard"} {
		file, err := os.OpenFile(filepath.Join(bin, name), os.O_CREATE|os.O_RDWR, 0700)
		if err != nil || file.Chmod(0700) != nil || file.Close() != nil {
			t.Fatal("the binaries could not be prepared", err)
		}
	}
	t.Setenv("TMPDIR", temporary)
	type session struct {
		link, dir string
	}
	signedIn := make(chan session, 1)
	var opened []string
	env := testEnvironment(synthetic(false), &opened)
	env.demo = demoHost{executable: func() (string, error) { return filepath.Join(bin, "aid"), nil }, run: systemDemoRun}
	env.bootstrap = func(ctx context.Context, port int, dir string) (string, error) {
		token, err := state.ReadOperatorToken(dir)
		if err != nil {
			return "", err
		}
		link, err := requestBootstrapURL(ctx, port, token, nil)
		signedIn <- session{link, dir}
		return link, err
	}
	out := &demoOutput{}
	ready := make(chan struct{})
	out.seen = func() { close(ready) }
	var errout bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	code, finished := make(chan int, 1), make(chan struct{})
	// No failure below may leave the dashboard running.
	t.Cleanup(func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(demoStopTimeout + 5*time.Second):
			t.Error("the demo outlived its context")
		}
	})
	go func() {
		defer close(finished)
		code <- run(ctx, []string{"demo", "--no-open"}, env, out, &errout)
	}()
	select {
	case <-ready:
	case result := <-code:
		t.Fatal("the demo ended early", result, errout.String())
	case <-time.After(demoStartTimeout + 5*time.Second):
		t.Fatal("the demo did not start")
	}
	current := <-signedIn
	if !strings.HasPrefix(filepath.Base(current.dir), "aid-demo-") {
		t.Fatal("unexpected state directory", current.dir)
	}
	if _, err := os.Stat(filepath.Join(current.dir, "history.jsonl")); !os.IsNotExist(err) {
		t.Fatal("the demo wrote history", err)
	}
	jar, _ := cookiejar.New(nil)
	transport := &http.Transport{DisableKeepAlives: true}
	client := &http.Client{Jar: jar, Transport: transport, Timeout: 5 * time.Second}
	response, err := client.Get(current.link)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusOK || !strings.Contains(string(body), "Sample data") || len(jar.Cookies(response.Request.URL)) != 1 {
		t.Fatal("the sign-in link did not open a signed-in page", response.StatusCode)
	}
	self, err := os.FindProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if signal.Ignored(syscall.SIGHUP) {
		t.Log("hangups are ignored here; cancelling instead")
		cancel()
	} else if err := self.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-code:
		if result != exitDone || errout.Len() != 0 {
			t.Fatal(result, errout.String())
		}
	case <-time.After(demoStopTimeout + 5*time.Second):
		t.Fatal("the demo did not stop")
	}
	requireEmpty(t, temporary)
	if _, err := client.Get("http://" + response.Request.URL.Host + "/healthz"); err == nil {
		t.Fatal("the dashboard still runs")
	}
}
