package setupguide

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/prerequisites"
	"github.com/jochenrieger/aid/internal/production"
)

const (
	home      = "/Users/example"
	state     = home + "/Library/Application Support/ai-dashboard"
	token     = state + "/auth.token"
	dashboard = home + "/Library/LaunchAgents/local.aid.dashboard.plist"
	control   = home + "/Library/LaunchAgents/local.aid.control.plist"
)

var (
	dir     = prerequisites.Entry{Kind: prerequisites.Directory, Perm: 0755, Owner: 501, OwnerKnown: true}
	private = prerequisites.Entry{Kind: prerequisites.Directory, Perm: 0700, Owner: 501, OwnerKnown: true}
	file    = prerequisites.Entry{Kind: prerequisites.Regular, Perm: 0600, Owner: 501, OwnerKnown: true}
)

func freshMac() *prerequisites.Synthetic {
	return &prerequisites.Synthetic{
		GOOS: "darwin", GOARCH: "arm64", Version: "26.0",
		User: prerequisites.Account{UID: 501, Home: home},
		Env:  map[string]string{"PATH": "/usr/bin:/bin"},
		Entries: map[string]prerequisites.Entry{
			"/Users": dir, home: dir, home + "/Library": dir, home + "/Library/Application Support": dir, home + "/Library/LaunchAgents": dir,
		},
	}
}

type attachedOperator struct {
	operator
	observations []production.SetupChoice
	reads        int
	applies      []uint64
	failFirst    bool
}

func (o *attachedOperator) ObserveSetup(context.Context) (production.SetupChoice, error) {
	o.reads++
	if o.reads > len(o.observations) {
		return production.SetupChoice{}, errors.New("no staged choice")
	}
	return o.observations[o.reads-1], nil
}
func (o *attachedOperator) ApplySetup(_ context.Context, revision uint64) error {
	o.applies = append(o.applies, revision)
	if o.failFirst && len(o.applies) == 1 {
		return errors.New("setup partially applied; control refused")
	}
	return nil
}

func TestAttachedGuideRequiresExplicitRevisionConfirmationAndBrowserCheck(t *testing.T) {
	host := freshMac()
	install(host)
	op := &attachedOperator{observations: []production.SetupChoice{{Revision: 7, Mode: "bundled", Producer: "pr_AAAAAAAAAAAAAAAAAAAAAA", WorkspaceRoot: "/synthetic/workspace", Catalogue: "/synthetic/state/catalogue-providers/pr_AAAAAAAAAAAAAAAAAAAAAA/catalogue"}}}
	g, out, _ := guide(host, op, "yes\nyes\nyes\n")
	g.Apply = true
	if err := g.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if op.reads != 1 || len(op.applies) != 1 || op.applies[0] != 7 || len(op.calls) != 0 {
		t.Fatal(op)
	}
	for _, text := range []string{"Setup revision 7", "Apply exactly setup revision 7", "Registered workspace root: /synthetic/workspace", "both AID job definitions", "aid open", "optionally review shared metadata in Work settings", "Metadata has its own confirmation", "external catalogues offer a patch for their owner", "separate from requesting a catalogue refresh"} {
		if !strings.Contains(out.String(), text) {
			t.Fatal("missing reviewed effect", text, out.String())
		}
	}
}

func TestAttachedGuideDeclineEOFOrCancelNeverImplicitlyApplies(t *testing.T) {
	for _, input := range []string{"", "no\n", "yes\nno\n", "yes\n", "yes\nyes", "yes\n" + strings.Repeat("y", 200)} {
		host := freshMac()
		install(host)
		op := &attachedOperator{observations: []production.SetupChoice{{Revision: 7, Mode: "none"}}}
		g, _, _ := guide(host, op, input)
		g.Apply = true
		if err := g.Run(context.Background()); err == nil {
			t.Fatal("incomplete input claimed completion")
		}
		if len(op.applies) != 0 || len(op.calls) != 0 {
			t.Fatal("implicit apply or reinstall", op)
		}
	}
	host := freshMac()
	install(host)
	op := &attachedOperator{observations: []production.SetupChoice{{Revision: 7, Mode: "none"}}}
	g, _, _ := guide(host, op, "yes\nyes\n")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	g.Apply = true
	if err := g.Run(ctx); err == nil || len(op.applies) != 0 {
		t.Fatal("cancelled guide applied", err)
	}
}

func TestAttachedGuideRetriesFromActualChoiceAndPreservesEarlierInstall(t *testing.T) {
	host := freshMac()
	install(host)
	op := &attachedOperator{failFirst: true, observations: []production.SetupChoice{{Revision: 7, Mode: "bundled"}, {Revision: 9, Mode: "none"}}}
	g, out, _ := guide(host, op, "yes\nyes\nyes\nyes\nyes\n")
	g.Apply = true
	if err := g.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if op.reads != 2 || len(op.applies) != 2 || op.applies[0] != 7 || op.applies[1] != 9 || !strings.Contains(out.String(), "partially applied") || !strings.Contains(out.String(), "aid-control reconcile ID --state-dir STATE") {
		t.Fatal(op, out.String())
	}
	host = freshMac()
	op = &attachedOperator{operator: operator{onInstall: func() { install(host) }}}
	g, _, _ = guide(host, op, "yes\n")
	if err := g.Run(context.Background()); err != nil || op.reads != 0 {
		t.Fatal("browser handoff requested another confirmation", err)
	}
	if len(op.calls) != 1 || len(op.applies) != 0 {
		t.Fatal("EOF after install changed more state", op)
	}
	if _, err := prerequisites.Inspect(host); err != nil {
		t.Fatal("earlier confirmed install not retained", err)
	}
}

func install(host *prerequisites.Synthetic) {
	host.Entries[state] = private
	host.Entries[token] = file
	host.Entries[dashboard] = file
	host.Entries[control] = file
}

// operator records its calls; onInstall stands in for the operator's effect.
type operator struct {
	unavailable error
	failure     error
	onInstall   func()
	calls       []InstallRequest
}

func (o *operator) Available() error { return o.unavailable }

func (o *operator) Install(_ context.Context, request InstallRequest) error {
	o.calls = append(o.calls, request)
	if o.failure == nil && o.onInstall != nil {
		o.onInstall()
	}
	return o.failure
}

type opener struct{ urls []string }

func (o *opener) open(_ context.Context, url string) error {
	o.urls = append(o.urls, url)
	return nil
}

func guide(host prerequisites.Host, op Operator, input string) (Guide, *bytes.Buffer, *opener) {
	out := &bytes.Buffer{}
	browser := &opener{}
	return Guide{Host: host, Operator: op, Opener: browser.open, Input: strings.NewReader(input), Interactive: true, Out: out}, out, browser
}

func stopped(t *testing.T, err error, want string) {
	t.Helper()
	var stop *Stopped
	if !errors.As(err, &stop) || !strings.Contains(stop.Message, want) {
		t.Fatalf("want a stop containing %q, got %v", want, err)
	}
}

func TestInstalledMacResumesAtLoginWithTokenPathOnly(t *testing.T) {
	host := freshMac()
	install(host)
	op := &operator{}
	g, out, browser := guide(host, op, "")
	if err := g.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(op.calls) != 0 || strings.Contains(out.String(), "Install AID now?") {
		t.Fatal("an installed Mac is asked to install")
	}
	if !strings.Contains(out.String(), "Token file: "+token) || !strings.Contains(out.String(), "Page: "+URL) {
		t.Fatal(out.String())
	}
	if strings.Join(browser.urls, " ") != URL {
		t.Fatal("the page was not opened once", browser.urls)
	}
	g.NoOpen = true
	browser.urls = nil
	if err := g.Run(context.Background()); err != nil || len(browser.urls) != 0 {
		t.Fatal("--no-open opened the page", err)
	}
}

func TestUnavailableOperatorStopsBeforeAnyQuestion(t *testing.T) {
	g, out, browser := guide(freshMac(), Unavailable(), "yes\n")
	stopped(t, g.Run(context.Background()), "trusted prebuilt bundle's bin/aid setup --bundle /absolute/bundle")
	if strings.Contains(out.String(), "Install AID now?") || len(browser.urls) != 0 {
		t.Fatal("the guide asked or opened despite an unavailable operator")
	}
	if err := Unavailable().Install(context.Background(), InstallRequest{}); !errors.Is(err, ErrOperatorUnavailable) {
		t.Fatal("the unavailable operator claims success")
	}
}

func TestConfirmationStopsOnEveryNonAnswer(t *testing.T) {
	for _, tc := range []struct {
		name, input, want string
		interactive       bool
	}{
		{"not a terminal", "yes\n", "not a terminal", false},
		{"end of input", "", "input ended", true},
		{"unterminated", "yes", "input ended", true},
		{"over-long", strings.Repeat("y", 200), "too long", true},
		{"declined", "n\n", "declined", true},
		{"default", "\n", "declined", true},
		{"anything else", "sure\n", "declined", true},
	} {
		op := &operator{}
		g, _, _ := guide(freshMac(), op, tc.input)
		g.Interactive = tc.interactive
		stopped(t, g.Run(context.Background()), tc.want)
		if len(op.calls) != 0 {
			t.Fatal(tc.name, "installed without a yes")
		}
	}
}

func TestInterruptAtTheQuestionChangesNothing(t *testing.T) {
	reader, writer := io.Pipe()
	defer writer.Close()
	op := &operator{}
	g, _, _ := guide(freshMac(), op, "")
	g.Input = reader
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	stopped(t, g.Run(ctx), "interrupted")
	if len(op.calls) != 0 {
		t.Fatal("installed after an interrupt")
	}
}

func TestConfirmedInstallIsVerifiedAgainstCurrentEvidence(t *testing.T) {
	host := freshMac()
	op := &operator{onInstall: func() { install(host) }}
	g, out, _ := guide(host, op, "yes\n")
	g.Bundle = "/Users/example/Downloads/aid-bundle"
	if err := g.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(op.calls) != 1 || op.calls[0].Bundle != g.Bundle {
		t.Fatal(op.calls)
	}
	if !strings.Contains(out.String(), "Token file: "+token) || strings.Contains(out.String(), "Token file (created") {
		t.Fatal("login used the pre-install token evidence", out.String())
	}
	for _, effect := range []string{"local.aid.dashboard", "local.aid.control", state, "no root"} {
		if !strings.Contains(out.String(), effect) {
			t.Fatal("the effect review omits", effect)
		}
	}
	// An operator that reports success without effect is not believed.
	op = &operator{}
	g, _, _ = guide(freshMac(), op, "y\n")
	stopped(t, g.Run(context.Background()), "not present")
	op = &operator{failure: errors.New("bootstrap refused")}
	g, _, _ = guide(freshMac(), op, "y\n")
	stopped(t, g.Run(context.Background()), "bootstrap refused")
}

func TestCoreBlockersStopBeforeInstallation(t *testing.T) {
	host := freshMac()
	host.Entries[state] = dir // group and world readable
	op := &operator{}
	g, _, _ := guide(host, op, "yes\n")
	stopped(t, g.Run(context.Background()), "core.state")
	host = freshMac()
	host.Entries[dashboard] = file // partial installation
	g, _, _ = guide(host, op, "yes\n")
	stopped(t, g.Run(context.Background()), "core.installation")
	host = freshMac()
	host.GOOS = "linux"
	g, _, _ = guide(host, op, "yes\n")
	stopped(t, g.Run(context.Background()), "cannot run AID")
	if len(op.calls) != 0 {
		t.Fatal("installed past a blocker")
	}
}

// tokenMetadataHost injects an unreadable token path without any content read.
type tokenMetadataHost struct {
	*prerequisites.Synthetic
}

func (h tokenMetadataHost) PrivateMetadata(path string) (prerequisites.Entry, error) {
	if path == token {
		return prerequisites.Entry{}, fs.ErrPermission
	}
	return h.Synthetic.Lstat(path)
}

func TestUnsafeOrUnreadableTokenStopsBeforeLoginOrInstallation(t *testing.T) {
	for _, unreadable := range []bool{false, true} {
		host := freshMac()
		install(host)
		var checked prerequisites.Host = host
		if unreadable {
			checked = tokenMetadataHost{host}
		} else {
			host.Entries[token] = prerequisites.Entry{Kind: prerequisites.Directory}
		}
		op := &operator{}
		g, out, browser := guide(checked, op, "yes\n")
		stopped(t, g.Run(context.Background()), "core.state")
		if len(op.calls) != 0 || len(browser.urls) != 0 || strings.Contains(out.String(), "Step 3 of 3") {
			t.Fatal("the guide passed unsafe token evidence", out.String())
		}
	}
}

func TestInstallRechecksPrivateStateBeforeLogin(t *testing.T) {
	host := freshMac()
	op := &operator{onInstall: func() {
		install(host)
		host.Entries[token] = prerequisites.Entry{Kind: prerequisites.Symlink}
	}}
	g, _, browser := guide(host, op, "yes\n")
	stopped(t, g.Run(context.Background()), "token metadata is unsafe")
	if len(browser.urls) != 0 {
		t.Fatal("a newly unsafe installation opened login")
	}
}

func TestHumanGuideEscapesPathsWithoutChangingOperatorRequest(t *testing.T) {
	host := freshMac()
	op := &operator{onInstall: func() { install(host) }}
	g, out, _ := guide(host, op, "yes\n")
	g.Bundle = "/bundle\x1b[2J\nspoof"
	if err := g.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(op.calls) != 1 || op.calls[0].Bundle != g.Bundle {
		t.Fatal("display escaping changed the actual bundle path", op.calls)
	}
	if strings.Contains(out.String(), "\x1b") || !strings.Contains(out.String(), `/bundle\x1b[2J\nspoof`) {
		t.Fatal("the bundle path injected terminal controls", out.String())
	}
	op = &operator{failure: errors.New("failure\x1b[2J\nspoof")}
	g, _, _ = guide(freshMac(), op, "yes\n")
	err := g.Run(context.Background())
	if err == nil || strings.Contains(err.Error(), "\x1b") || !strings.Contains(err.Error(), `failure\x1b[2J\nspoof`) {
		t.Fatal("operator error injected terminal controls", err)
	}
}

func TestConfirmCancellationDoesNotLeakGoroutines(t *testing.T) {
	t.Run("os pipe file", func(t *testing.T) {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		defer w.Close()

		before := runtime.NumGoroutine()
		for i := 0; i < 5; i++ {
			ctx, cancel := context.WithCancel(context.Background())
			time.AfterFunc(15*time.Millisecond, cancel)
			g := Guide{Input: r, Interactive: true, Out: io.Discard}
			if _, err := g.confirm(ctx, "Proceed? [y/N] "); err == nil {
				t.Fatal("cancelled confirm succeeded")
			}
		}
		deadline := time.Now().Add(time.Second)
		for runtime.NumGoroutine() > before+1 && time.Now().Before(deadline) {
			runtime.Gosched()
			time.Sleep(10 * time.Millisecond)
		}
		if after := runtime.NumGoroutine(); after > before+1 {
			t.Fatalf("leaked goroutines on os.File cancel: before=%d after=%d", before, after)
		}
	})

	t.Run("io pipe reader", func(t *testing.T) {
		before := runtime.NumGoroutine()
		var writers []*io.PipeWriter
		defer func() {
			for _, w := range writers {
				_ = w.Close()
			}
		}()
		for i := 0; i < 5; i++ {
			r, w := io.Pipe()
			writers = append(writers, w)
			ctx, cancel := context.WithCancel(context.Background())
			time.AfterFunc(15*time.Millisecond, cancel)
			g := Guide{Input: r, Interactive: true, Out: io.Discard}
			if _, err := g.confirm(ctx, "Proceed? [y/N] "); err == nil {
				t.Fatal("cancelled confirm succeeded")
			}
		}
		deadline := time.Now().Add(time.Second)
		for runtime.NumGoroutine() > before+1 && time.Now().Before(deadline) {
			runtime.Gosched()
			time.Sleep(10 * time.Millisecond)
		}
		if after := runtime.NumGoroutine(); after > before+1 {
			t.Fatalf("leaked goroutines on io.PipeReader cancel: before=%d after=%d", before, after)
		}
	})

	t.Run("os pipe preserves partial answer across waits", func(t *testing.T) {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		defer w.Close()
		go func() {
			_, _ = w.Write([]byte("y"))
			time.Sleep(15 * time.Millisecond)
			_, _ = w.Write([]byte("es\n"))
		}()
		g := Guide{Input: r, Interactive: true, Out: io.Discard}
		ok, err := g.confirm(context.Background(), "Proceed? [y/N] ")
		if err != nil || !ok {
			t.Fatalf("partial pipe answer failed: ok=%v err=%v", ok, err)
		}
	})

	t.Run("regular file EOF returns cleanly without blocking", func(t *testing.T) {
		f, err := os.CreateTemp(t.TempDir(), "empty-input-*")
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		g := Guide{Input: f, Interactive: true, Out: io.Discard}
		if ok, err := g.confirm(context.Background(), "Proceed? [y/N] "); ok || err == nil {
			t.Fatalf("expected EOF stop, got ok=%v err=%v", ok, err)
		}
	})
}

func TestSkippedPathDetails(t *testing.T) {
	for _, verbose := range []bool{false, true} {
		host := freshMac()
		g, out, browser := guide(host, &operator{onInstall: func() { install(host) }}, "yes\n")
		g.Verbose = verbose
		g.CheckPath = func(string) production.PathInspection {
			return production.PathInspection{Sanitized: "/bin", Skipped: []production.PathIssue{{Entry: "/missing-entry"}}}
		}
		if err := g.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "Skipped 1 missing or empty PATH entry") == verbose ||
			strings.Contains(out.String(), "/missing-entry") != verbose ||
			strings.Contains(out.String(), "Declared PATH: /bin") != verbose {
			t.Fatal(out.String())
		}
		if len(browser.urls) != 1 || browser.urls[0] != URL+"#walkthrough" {
			t.Fatal(browser.urls)
		}
	}
}

func TestWorkspaceBeforeBrowser(t *testing.T) {
	for _, installed := range []bool{false, true} {
		host := freshMac()
		if installed {
			install(host)
		}
		g, out, browser := guide(host, &operator{onInstall: func() { install(host) }}, "yes\n")
		g.Workspace = "/projects"
		calls := 0
		g.ConfigureWorkspace = func(ctx context.Context, dir string) error {
			calls++
			inst, err := prerequisites.Inspect(host)
			if err != nil || !inst.Installed() || len(browser.urls) != 0 || dir != "/projects" {
				t.Fatal("invalid workspace handoff")
			}
			return nil
		}
		if err := g.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if calls != 1 || len(browser.urls) != 1 || browser.urls[0] != URL || !strings.Contains(out.String(), "Work is configured and ready in the browser.") {
			t.Fatal(out.String())
		}
		out.Reset()
		browser.urls = nil
		g.NoOpen = true
		if err := g.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(browser.urls) != 0 || strings.Contains(out.String(), "ready in the browser") || !strings.Contains(out.String(), "Work is configured.") {
			t.Fatal(out.String())
		}
		g.NoOpen = false
		browser.urls = nil
		g.ConfigureWorkspace = func(context.Context, string) error { return errors.New("folder refused") }
		stopped(t, g.Run(context.Background()), "AID is installed. Workspace setup failed: folder refused. Retry with aid workspace add")
		if len(browser.urls) != 0 {
			t.Fatal(browser.urls)
		}
	}
}

func TestInstallPreflightPathOffersSanitizedPath(t *testing.T) {
	issues := production.PathInspection{
		Valid:     []string{"/usr/bin", "/bin"},
		Sanitized: "/usr/bin:/bin",
		Issues: []production.PathIssue{
			{Entry: "relative/bin", Reason: "PATH entry is not absolute"},
			{Entry: "/tmp/tools", Reason: "PATH entry is inside the checkout, runtime or a temporary directory"},
		},
	}

	t.Run("accept sanitized PATH passes it to operator", func(t *testing.T) {
		host := freshMac()
		host.Env["PATH"] = "relative/bin:/tmp/tools:/usr/bin:/bin"
		op := &operator{onInstall: func() { install(host) }}
		g, out, _ := guide(host, op, "yes\n")
		g.CheckPath = func(string) production.PathInspection { return issues }
		if err := g.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(op.calls) != 1 || op.calls[0].Path != "/usr/bin:/bin" {
			t.Fatalf("unexpected install calls: %+v", op.calls)
		}
		for _, want := range []string{"relative/bin", "/tmp/tools", "Safe sanitized PATH: /usr/bin:/bin", "Use this sanitized PATH and install AID now? [y/N]"} {
			if !strings.Contains(out.String(), want) {
				t.Fatalf("missing %q in output:\n%s", want, out.String())
			}
		}
	})

	t.Run("decline sanitized PATH stops without installing", func(t *testing.T) {
		host := freshMac()
		op := &operator{onInstall: func() { install(host) }}
		g, _, _ := guide(host, op, "n\n")
		g.CheckPath = func(string) production.PathInspection { return issues }
		stopped(t, g.Run(context.Background()), "installation declined")
		if len(op.calls) != 0 {
			t.Fatal("installed after declining sanitized PATH")
		}
	})

	t.Run("empty sanitized PATH stops before asking", func(t *testing.T) {
		host := freshMac()
		op := &operator{}
		g, _, _ := guide(host, op, "yes\n")
		g.CheckPath = func(string) production.PathInspection {
			return production.PathInspection{Issues: []production.PathIssue{{Entry: "relative", Reason: "PATH entry is not absolute"}}}
		}
		stopped(t, g.Run(context.Background()), "no usable PATH entries remain")
		if len(op.calls) != 0 {
			t.Fatal("installed with empty sanitized PATH")
		}
	})
}

type repairableOperator struct {
	operator
	removed  int
	onRemove func()
}

func (r *repairableOperator) Remove(context.Context) error {
	r.removed++
	if r.onRemove != nil {
		r.onRemove()
	}
	return nil
}

func TestSetupGuideYesNonInteractivePartialRepairPortAndBootstrap(t *testing.T) {
	host := freshMac()
	// Simulate a partial install: dashboard plist present, control plist absent.
	host.Entries[dashboard] = file

	op := &repairableOperator{}
	op.onRemove = func() {
		delete(host.Entries, dashboard)
	}
	op.onInstall = func() { install(host) }

	var out bytes.Buffer
	var opened []string
	var bootstrappedPort int
	g := Guide{
		Host:     host,
		Operator: op,
		Opener:   func(_ context.Context, url string) error { opened = append(opened, url); return nil },
		Bootstrap: func(_ context.Context, port int) (string, error) {
			bootstrappedPort = port
			return fmt.Sprintf("http://127.0.0.1:%d/auth/bootstrap?code=one-time", port), nil
		},
		Input:       strings.NewReader(""),
		Interactive: false,
		Yes:         true,
		Port:        3145,
		Out:         &out,
	}
	g.CheckPath = func(string) production.PathInspection {
		return production.PathInspection{Sanitized: "/bin", Issues: []production.PathIssue{{Entry: "relative", Reason: "not absolute"}}}
	}
	if err := g.Run(context.Background()); err != nil {
		t.Fatalf("non-interactive --yes setup with partial repair failed: %v\noutput:\n%s", err, out.String())
	}
	if strings.Count(out.String(), "[y/N]") != 1 || !strings.Contains(out.String(), "Use this sanitized PATH, replace the incomplete LaunchAgent definition, and install AID now?") {
		t.Fatal(out.String())
	}
	if op.removed != 1 {
		t.Fatalf("expected 1 partial-install remove, got %d", op.removed)
	}
	if len(op.calls) != 1 || op.calls[0].Port != 3145 {
		t.Fatalf("expected install with port 3145, got %+v", op.calls)
	}
	if bootstrappedPort != 3145 {
		t.Fatalf("expected bootstrap for port 3145, got %d", bootstrappedPort)
	}
	if len(opened) != 1 || opened[0] != "http://127.0.0.1:3145/auth/bootstrap?code=one-time&walkthrough=1" {
		t.Fatalf("expected browser to open one-time bootstrap URL, got %v", opened)
	}
}

func TestPartialRepairPreflightsPathBeforeRemovingSurvivingJob(t *testing.T) {
	host := freshMac()
	host.Entries[dashboard] = file
	op := &repairableOperator{}
	g, _, _ := guide(host, op, "yes\n")
	g.CheckPath = func(string) production.PathInspection {
		return production.PathInspection{Issues: []production.PathIssue{{Entry: "relative", Reason: "PATH entry is not absolute"}}}
	}
	stopped(t, g.Run(context.Background()), "no usable PATH entries remain")
	if op.removed != 0 || len(op.calls) != 0 {
		t.Fatalf("partial repair removed surviving job despite rejected PATH: removed=%d calls=%d", op.removed, len(op.calls))
	}
	if _, ok := host.Entries[dashboard]; !ok {
		t.Fatal("surviving dashboard definition was removed")
	}
}

func TestLoginDoesNotOpenBrowserWhenBootstrapVerificationFails(t *testing.T) {
	host := freshMac()
	install(host)
	op := &operator{}
	g, out, browser := guide(host, op, "")
	g.Bootstrap = func(context.Context, int) (string, error) {
		return "", errors.New("listener at http://127.0.0.1:3140 failed AID identity verification")
	}
	if err := g.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(browser.urls) != 0 {
		t.Fatalf("browser opened despite failed bootstrap verification: %v", browser.urls)
	}
	if strings.Contains(out.String(), "paste the token") {
		t.Fatalf("login suggested pasting token after listener verification failure:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "Not opening the browser") {
		t.Fatalf("missing verification failure warning:\n%s", out.String())
	}
}
