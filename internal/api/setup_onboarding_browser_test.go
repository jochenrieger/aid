package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/artifacts"
	"github.com/jochenrieger/aid/internal/control"
	"github.com/jochenrieger/aid/internal/platform"
	"github.com/jochenrieger/aid/internal/production"
	"github.com/jochenrieger/aid/internal/setupstore"
	"github.com/jochenrieger/aid/internal/web"
	"github.com/jochenrieger/aid/internal/work"
)

// This explicit composite gate executes native payload metadata, not dashboard
// serve. Launchd/health/Hold/process/control readiness are injected. Only the
// real catalogue worker and HTTP server run; Application.Run is never called.
func TestSetupBundledOnboardingBrowser(t *testing.T) {
	if os.Getenv("AID_TEST_SETUP_ONBOARDING") != "1" {
		t.Skip("explicit native onboarding gate: AID_TEST_SETUP_ONBOARDING=1")
	}
	bundle, parent := os.Getenv("AID_U7_PREPARED_BUNDLE"), os.Getenv("AID_U7_FIXTURE_PARENT")
	if bundle == "" || parent == "" {
		t.Fatal("AID_U7_PREPARED_BUNDLE and AID_U7_FIXTURE_PARENT are required; NOT RUN")
	}
	native, _ := platform.SystemDirectoryReader()
	if runtime.GOOS != "darwin" || !platform.Supported() || native == nil {
		t.Fatal("native Darwin/cgo is required; NOT RUN")
	}
	for _, input := range []string{bundle, parent} {
		canonical, err := filepath.EvalSymlinks(input)
		if err != nil || !filepath.IsAbs(input) || canonical != input {
			t.Fatal("explicit prerequisite must exist at a canonical absolute path; NOT RUN")
		}
	}
	info, err := os.Stat(parent)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		t.Fatal("explicit fixture parent must be a private directory; NOT RUN")
	}
	parentProof, err := setupstore.SystemPlatform().Inspect(parent)
	if err != nil || !parentProof.Local || parentProof.UID != uint32(os.Getuid()) {
		t.Fatal("explicit fixture parent must be owned on the supported local filesystem; NOT RUN")
	}
	manifestBytes, err := os.ReadFile(filepath.Join(bundle, "manifest.json"))
	if err != nil {
		t.Fatal("prepared bundle manifest unavailable; NOT RUN")
	}
	var manifest production.Manifest
	if json.Unmarshal(manifestBytes, &manifest) != nil || manifest.Modified || manifest.Platform.OS != runtime.GOOS || manifest.Platform.Arch != runtime.GOARCH {
		t.Fatal("clean native prepared bundle required; NOT RUN")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("Node and installed pinned Playwright are required; NOT RUN")
	}
	// Check the local declaration and lock before launching any browser. Nothing
	// installs or fetches dependencies, and no ambient browser profile is used.
	for _, file := range []string{"package.json", "package-lock.json"} {
		data, err := os.ReadFile(filepath.Join(root, file))
		var value struct {
			DevDependencies map[string]string `json:"devDependencies"`
			Packages        map[string]struct {
				Version         string            `json:"version"`
				DevDependencies map[string]string `json:"devDependencies"`
			} `json:"packages"`
		}
		if err != nil || json.Unmarshal(data, &value) != nil || file == "package.json" && value.DevDependencies["playwright"] != "1.62.1" || file == "package-lock.json" && (value.Packages[""].DevDependencies["playwright"] != "1.62.1" || value.Packages["node_modules/playwright"].Version != "1.62.1") {
			t.Fatal("local Playwright declaration/lock is not 1.62.1; NOT RUN")
		}
	}
	prerequisiteCtx, prerequisiteCancel := context.WithTimeout(t.Context(), 10*time.Second)
	prerequisite := exec.CommandContext(prerequisiteCtx, node, "-e", `const fs=require("node:fs"); if(require("playwright/package.json").version!=="1.62.1" || !fs.statSync(require("playwright").chromium.executablePath()).isFile()) process.exit(1)`)
	prerequisite.Dir, prerequisite.WaitDelay = root, time.Second
	err = prerequisite.Run()
	prerequisiteCancel()
	if err != nil {
		t.Fatal("installed Playwright 1.62.1 and its prepared Chromium are required; NOT RUN")
	}
	// Explicitly approved account-metadata read: NewSystem resolves account,
	// cwd and environment but executes no hooks. Retain ONLY these two native
	// metadata primitives, never the system Host or its live effect hooks.
	system, err := production.NewSystem()
	if err != nil {
		t.Fatal("native metadata primitives unavailable; NOT RUN")
	}
	nativeRun, nativeModules := system.Run, system.BuildModules
	system = nil
	base, err := os.MkdirTemp(parent, "u7-onboarding-")
	if err != nil {
		t.Fatal(err)
	}
	// Only this fresh subtree is owned. Never remove a bundle or a sibling.
	t.Cleanup(func() {
		if err := os.RemoveAll(base); err != nil {
			t.Error(err)
		}
	})
	w := newOnboardingWorld(t, base, nativeRun, nativeModules)
	browserEnv := os.Environ() // Playwright resolves its installed Chromium from this environment.
	t.Setenv("HOME", w.host.Account.Home)
	t.Setenv("TMPDIR", w.host.TemporaryRoots[0])
	w.bundle = bundle
	t.Cleanup(w.stop)
	op := production.Operator{Host: w.host, Out: io.Discard}
	if err := op.Run(t.Context(), production.Options{Command: "install", Bundle: bundle, Path: w.tools, PathSet: true, Mode: "none", NoTailscale: true}); err != nil {
		t.Fatal("native bundle/injected install", err)
	}
	before := map[production.Job][]byte{}
	for _, j := range []production.Job{production.Dashboard, production.Control} {
		before[j] = onboardingRead(t, w.host.Paths.Definition(j))
		if s := w.spec(j); s.Mode != "none" || s.Revision() != manifest.Revision[:12] || s.Tailscale != "" {
			t.Fatal("initial installed selection differs from supplied bundle/none")
		}
	}
	external := filepath.Join(base, "external")
	if err := os.Mkdir(external, 0700); err != nil {
		t.Fatal(err)
	}
	runBrowser := func(phase string) onboardingReport {
		t.Helper()
		input, _ := json.Marshal(map[string]any{"phase": phase, "base": w.app.URL, "tokenFile": w.app.TokenFile, "workspace": w.workspace, "catalogue": external})
		ctx, cancel := context.WithTimeout(t.Context(), 150*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, node, filepath.Join(root, "internal/web/tests/browser/setup-onboarding-native.mjs"))
		cmd.Dir, cmd.Stdin, cmd.WaitDelay = root, bytes.NewReader(input), 3*time.Second
		cmd.Env = browserEnv
		var out, errout bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errout
		if err := cmd.Run(); err != nil {
			t.Fatalf("onboarding browser %s: %v\n%s", phase, err, errout.String())
		}
		var report onboardingReport
		if json.Unmarshal(out.Bytes(), &report) != nil || report.Checks < 10 {
			t.Fatal("missing bounded browser completion report")
		}
		t.Logf("%s: %d actual API/UI/native-file assertions", phase, report.Checks)
		return report
	}
	runBrowser("empty")
	for j, raw := range before {
		if !bytes.Equal(raw, onboardingRead(t, w.host.Paths.Definition(j))) {
			t.Fatal("browser changed an installed job definition")
		}
	}
	view := w.app.Setup.Store.View()
	if view.Setup == nil || view.Setup.Workspace.Root == nil || view.Setup.Workspace.Root.Path != w.workspace || view.Setup.Workspace.Title == nil || *view.Setup.Workspace.Title != "Walkthrough workspace" {
		t.Fatal("workspace choice was not saved")
	}
	// Restart from the original definition, then add a project in the live browser journey.
	d := w.spec(production.Dashboard)
	w.stop()
	w.start(d)
	staged := runBrowser("project")
	choice, err := production.ReadSetupChoice(w.host.Paths.State)
	if err != nil || choice.Revision != staged.Revision || choice.Mode != "external" || choice.Catalogue != external || choice.Producer == "" {
		t.Fatal("operator did not observe exact browser-staged external choice", err)
	}
	for j, raw := range before {
		if !bytes.Equal(raw, onboardingRead(t, w.host.Paths.Definition(j))) {
			t.Fatal("browser staging changed an installed job definition")
		}
	}
	w.stop()
	if err := op.Run(t.Context(), production.Options{Command: "apply-setup", SetupRevision: staged.Revision}); err != nil {
		t.Fatal("operator apply of browser revision", err)
	}
	d, c := w.spec(production.Dashboard), w.spec(production.Control)
	if d.Mode != "external" || d.Producer != choice.Producer || d.Catalogue != external || c.Mode != "external" || c.Catalogue != external || c.Producer != "" {
		t.Fatal("installed jobs do not select the confirmed external catalogue")
	}
	var files []string
	err = filepath.WalkDir(w.workspace, func(p string, e os.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			rel, _ := filepath.Rel(w.workspace, p)
			files = append(files, rel)
		}
		return err
	})
	if err != nil || !slices.Equal(files, []string{"example/.git/HEAD", "example/README.md"}) || string(onboardingRead(t, filepath.Join(w.workspace, "example", "README.md"))) != "Authored existing entry.\n" {
		t.Fatal("walkthrough changed project files", files, err)
	}
}

type onboardingReport struct {
	Checks   int    `json:"checks"`
	Revision uint64 `json:"revision"`
}

// Only Home is authored. All directory identity and traversal still use the
// unchanged native policy and native directory reader.
type onboardingPlatform struct {
	setupstore.Platform
	home string
}

func (p onboardingPlatform) Home() (string, error) { return p.home, nil }

type onboardingWorld struct {
	t                *testing.T
	host             *production.Host
	tools, workspace string
	app              *Application
	done             chan error
	loaded           map[production.Job]bool
	health           *production.Health
	dashboardPID     int
	epoch            int
	supervisor       *production.ControlStatus
	held             bool
	nativeMetadata   func(context.Context, production.Command) production.Result
	bundle           string
}

func onboardingRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func newOnboardingWorld(t *testing.T, base string, nativeRun func(context.Context, production.Command) production.Result, nativeModules func(string) (map[string]string, error)) *onboardingWorld {
	t.Helper()
	w := &onboardingWorld{t: t, tools: filepath.Join(base, "no-optional-tools"), workspace: filepath.Join(base, "account", "Developer"), loaded: map[production.Job]bool{}, nativeMetadata: nativeRun}
	home, tmp := filepath.Join(base, "account"), filepath.Join(base, "private-temp")
	for _, dir := range []string{home, filepath.Join(home, "Library", "Application Support"), w.tools, tmp, filepath.Join(w.workspace, "example")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(w.workspace, "example", "README.md"), []byte("Authored existing entry.\n"), 0600); err != nil {
		t.Fatal(err)
	}
	a := production.Account{UID: os.Getuid(), Home: home, Name: "authored"}
	h := &production.Host{Platform: runtime.GOOS, Arch: runtime.GOARCH, Account: a, Paths: production.AccountLayout(a), PID: os.Getpid(), Environment: map[string]string{}, TemporaryRoots: []string{tmp}, Now: time.Now}
	h.TempDir = func(context.Context) (string, error) { return tmp, nil }
	// Synthetic platform scratch proof, confined to our owned fixture. No
	// getconf, ambient temporary-directory lookup or live lifecycle hook.
	h.ProtectedTempBase = func(context.Context) (string, error) { return tmp, nil }
	h.Sleep = func(ctx context.Context, d time.Duration) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d):
			return nil
		}
	}
	h.ProbePort = func(context.Context) bool { return w.health == nil }
	h.Health = func(context.Context) *production.Health { return w.health }
	h.ProcessExists = func(pid int) bool { return pid == h.PID || w.supervisor != nil && pid == 5000+w.epoch }
	h.Hold = func(context.Context, string, string) production.Hold {
		if w.supervisor != nil || w.held {
			return production.Hold{State: "busy"}
		}
		w.held = true
		return production.Hold{State: "held", Alive: func() bool { return w.held }, Release: func() error { w.held = false; return nil }}
	}
	h.BuildModules = nativeModules
	h.Runtime = func(ctx context.Context, token string) (*production.RuntimeProof, error) {
		if w.app == nil {
			return nil, errors.New("authored app is absent")
		}
		req, err := http.NewRequestWithContext(ctx, "GET", w.app.URL+setupRuntimePath, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		client := &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}, Timeout: 2 * time.Second}
		defer client.CloseIdleConnections()
		response, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer response.Body.Close()
		var proof production.RuntimeProof
		if response.StatusCode != 200 {
			return nil, errors.New("runtime proof refused")
		}
		err = json.NewDecoder(io.LimitReader(response.Body, SetupRuntimeLimit+1)).Decode(&proof)
		if err == nil && w.health != nil && w.dashboardPID > 0 {
			proof.Launch = w.health.Revision + "." + strconv.Itoa(w.dashboardPID)
		}
		return &proof, err
	}
	h.BoundView = func(ctx context.Context, state, expected string) (control.Envelope, string) {
		if state != h.Paths.State || w.supervisor == nil {
			return control.Envelope{}, ""
		}
		reader := work.New(work.Config{Directory: w.spec(production.Control).Catalogue})
		defer reader.Close()
		actual, ok := reader.SourceContext()
		if !ok || expected != actual {
			return control.Envelope{}, ""
		}
		return control.Envelope{Availability: control.AvailabilityOK, Epoch: w.supervisor.Epoch}, actual
	}
	h.Run = w.run
	w.host = h
	return w
}

func (w *onboardingWorld) spec(j production.Job) production.Spec {
	w.t.Helper()
	s, err := production.ParseDefinition(onboardingRead(w.t, w.host.Paths.Definition(j)), w.host.Paths, j)
	if err != nil {
		w.t.Fatal(err)
	}
	return s
}
func (w *onboardingWorld) start(s production.Spec) {
	w.t.Helper()
	if w.app != nil {
		w.t.Fatal("second fixture application refused")
	}
	a, err := NewApplication(ApplicationConfig{
		Port: 0, StateDirectory: s.State, Assets: web.Assets(), History: "off",
		CatalogueMode: s.Mode, CatalogueProducer: s.Producer, WorkspaceRoot: s.WorkspaceRoot,
		Work: &work.Config{Directory: s.Catalogue}, Controls: control.NewFixture(nil),
		Artifacts: &artifacts.Config{StateDirectory: filepath.Join(s.State, "unused-artifacts"), ConfigFile: filepath.Join(s.State, "unused-roots.json"), Tool: filepath.Join(s.State, "no-artifact-tool")},
		setupConfig: func(c setupstore.Config) setupstore.Config {
			c.Platform = onboardingPlatform{setupstore.SystemPlatform(), w.host.Account.Home}
			c.Policy = setupstore.Policy{StateDirectory: s.State, RuntimeDirectory: w.host.Paths.Runtime, TempDirectory: w.host.TemporaryRoots[0]}
			return c
		},
	})
	if err != nil {
		w.t.Fatal("selected definition application startup", err)
	}
	w.app, w.done = a, make(chan error, 1)
	if a.catalogue != nil {
		a.catalogue.Start(w.t.Context())
	}
	done := w.done
	go func() { done <- a.server.Serve(a.listener) }()
}
func (w *onboardingWorld) stop() {
	if w.app == nil {
		return
	}
	if metrics := w.app.Metrics(); metrics.Scheduler.Active != 0 || metrics.Scheduler.PeakActive != 0 || len(metrics.Scheduler.Sources) != 0 || metrics.Commands.SpawnCount != 0 {
		w.t.Error("host observation unexpectedly ran")
	}
	w.app.shutdown()
	w.app.Close()
	select {
	case err := <-w.done:
		if err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, os.ErrClosed) {
			w.t.Error(err)
		}
	case <-time.After(3 * time.Second):
		w.t.Error("fixture server did not join")
	}
	w.app, w.done, w.health = nil, nil, nil
}

func (w *onboardingWorld) run(ctx context.Context, c production.Command) production.Result {
	w.t.Helper()
	if c.Binary == "/bin/launchctl" {
		for _, j := range []production.Job{production.Dashboard, production.Control} {
			boot := []string{"bootstrap", "gui/" + strconv.Itoa(w.host.Account.UID), w.host.Paths.Definition(j)}
			out := []string{"bootout", "gui/" + strconv.Itoa(w.host.Account.UID) + "/" + j.Label()}
			kick := []string{"kickstart", "-k", "-p", "gui/" + strconv.Itoa(w.host.Account.UID) + "/" + j.Label()}
			if slices.Equal(c.Args, out) {
				if j == production.Control && !w.held {
					w.t.Fatal("control bootout without synthetic Hold")
				}
				delete(w.loaded, j)
				if j == production.Dashboard {
					w.stop()
				}
				return production.Result{}
			}
			if j == production.Dashboard && slices.Equal(c.Args, kick) {
				if !w.loaded[j] {
					return production.Result{Code: 113}
				}
				w.stop()
				s := w.spec(j)
				w.start(s)
				w.dashboardPID++
				modified := false
				w.health = &production.Health{Revision: s.Revision(), Modified: &modified}
				return production.Result{Stdout: fmt.Sprintf("service spawned with pid: %d\n", w.dashboardPID)}
			}
			if slices.Equal(c.Args, boot) {
				if w.held || w.loaded[j] {
					w.t.Fatal("duplicate or held synthetic bootstrap")
				}
				w.loaded[j] = true
				if j == production.Dashboard {
					s := w.spec(j)
					w.start(s)
					w.dashboardPID++
					modified := false
					w.health = &production.Health{Revision: s.Revision(), Modified: &modified}
				} else {
					w.epoch++
					w.supervisor = &production.ControlStatus{Schema: "aid.controls/v1", Availability: "ok", Epoch: fmt.Sprintf("authored-%d", w.epoch)}
					p := filepath.Join(w.host.Paths.State, "control")
					if err := os.MkdirAll(p, 0700); err != nil {
						w.t.Fatal(err)
					}
					b, _ := json.Marshal(map[string]any{"schema": "aid.control.epoch/v1", "epoch": w.supervisor.Epoch, "pid": 5000 + w.epoch})
					if err := os.WriteFile(filepath.Join(p, "supervisor.json"), b, 0600); err != nil {
						w.t.Fatal(err)
					}
				}
				return production.Result{}
			}
		}
	}
	// Metadata is the ONLY subprocess path. Validate held/named identities
	// before executing a verified private payload; no serve/hold/status command
	// ever reaches a real native binary. Operator revalidates after each probe.
	name := filepath.Base(c.Binary)
	if slices.Contains([]string{"aid", "dashboard", "aid-control", "agent-artifacts"}, name) {
		if len(c.Args) == 1 && slices.Contains([]string{"version", "provenance", "capabilities"}, c.Args[0]) {
			if !strings.HasPrefix(c.Binary, w.host.Paths.Runtime+"/") && !strings.HasPrefix(c.Binary, w.bundle+"/") {
				w.t.Fatal("metadata diagnostic is outside supplied/owned payloads")
			}
			if c.Directory == nil || c.Executable == nil {
				if !strings.HasPrefix(c.Binary, w.host.Paths.Runtime+"/") {
					w.t.Fatal("unanchored metadata outside authored runtime")
				}
			}
			c.Env = []string{"PATH=/nonexistent", "HOME=" + w.host.Account.Home}
			return w.nativeMetadata(ctx, c)
		}
		if name == "aid-control" && strings.HasPrefix(c.Binary, w.host.Paths.Runtime+"/") && slices.Equal(c.Args, []string{"status", "--state-dir", w.host.Paths.State}) {
			if w.supervisor == nil {
				return production.Result{Code: 1, Stdout: `{"schema":"aid.controls/v1","availability":"unavailable","reason":"supervisor_absent"}`}
			}
			b, _ := json.Marshal(w.supervisor)
			return production.Result{Stdout: string(b)}
		}
		if name == "aid-control" && strings.HasPrefix(c.Binary, w.host.Paths.Runtime+"/") && slices.Equal(c.Args, []string{"shutdown", "--state-dir", w.host.Paths.State}) {
			w.supervisor = nil
			return production.Result{}
		}
	}
	w.t.Fatalf("unexpected command refused: %s", name)
	return production.Result{Code: -1, Err: errors.New("unexpected command")}
}
