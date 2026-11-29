//go:build darwin

package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/macho"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/artifacts"
	"github.com/jochenrieger/aid/internal/control"
	"github.com/jochenrieger/aid/internal/platform"
	"github.com/jochenrieger/aid/internal/setupstore"
	"github.com/jochenrieger/aid/internal/web"
)

// This opt-in gate runs the separate native collector only against authored
// roots. Serve the bound application directly: Application.Run observes hosts.
func TestArtifactsNativeBrowser(t *testing.T) {
	if os.Getenv("AID_TEST_ARTIFACT_BROWSER") != "1" {
		t.Skip("explicit native browser gate: AID_TEST_ARTIFACT_BROWSER=1")
	}
	binary := os.Getenv("AID_TEST_ARTIFACT_BINARY")
	if !artifactBrowserSafeBinary(binary) || !platform.Supported() {
		t.Fatal("explicit absolute native candidate is missing, unsafe or unsupported; NOT RUN")
	}
	payload := artifactBrowserRead(t, binary)
	native, err := macho.NewFile(bytes.NewReader(payload))
	if err != nil {
		t.Fatal("native Mach-O fixture required; NOT RUN")
	}
	defer native.Close()
	expectedCPU := macho.CpuArm64
	if runtime.GOARCH == "amd64" {
		expectedCPU = macho.CpuAmd64
	}
	if native.Type != macho.TypeExec || native.Cpu != expectedCPU {
		t.Fatal("native executable architecture mismatch; NOT RUN")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("installed Node and pinned Playwright required; NOT RUN")
	}
	node, err = filepath.Abs(node)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"package.json", "package-lock.json"} {
		data, err := os.ReadFile(filepath.Join(root, file))
		var declaration struct {
			DevDependencies map[string]string `json:"devDependencies"`
			Packages        map[string]struct {
				Version         string            `json:"version"`
				DevDependencies map[string]string `json:"devDependencies"`
			} `json:"packages"`
		}
		if err != nil || json.Unmarshal(data, &declaration) != nil ||
			file == "package.json" && declaration.DevDependencies["playwright"] != "1.62.1" ||
			file == "package-lock.json" && (declaration.Packages[""].DevDependencies["playwright"] != "1.62.1" || declaration.Packages["node_modules/playwright"].Version != "1.62.1") {
			t.Fatal("declared/locked Playwright 1.62.1 required; NOT RUN")
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	probe := exec.CommandContext(ctx, node, "-e", `const fs=require('node:fs'),p=require('playwright');if(require('playwright/package.json').version!=='1.62.1')process.exit(1);const executable=p.chromium.executablePath();if(!fs.statSync(executable).isFile())process.exit(1);process.stdout.write(JSON.stringify({executable}))`)
	probe.Dir, probe.WaitDelay = root, time.Second
	output, err := probe.Output()
	cancel()
	var tools struct {
		Executable string `json:"executable"`
	}
	if err != nil || json.Unmarshal(output, &tools) != nil || !filepath.IsAbs(tools.Executable) {
		t.Fatal("installed Playwright 1.62.1 and prepared Chromium required; NOT RUN")
	}
	// Resolve all external test tools before replacing the environment. This
	// nonparallel test restores it after joining server, collector and browser.
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, tmp, bin := filepath.Join(base, "home"), filepath.Join(base, "tmp"), filepath.Join(base, "tools")
	roots, saved, appState := filepath.Join(home, "workspace"), filepath.Join(base, "artifacts"), filepath.Join(base, "app")
	release := filepath.Join(base, "release", "bin")
	for _, dir := range []string{home, tmp, bin, roots, saved, release, filepath.Join(roots, "outputs"), filepath.Join(roots, ".git", "objects")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(roots, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0600); err != nil {
		t.Fatal(err)
	}
	write := func(file string, b []byte, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(file, b, mode); err != nil {
			t.Fatal(err)
		}
	}
	candidate := filepath.Join(roots, "outputs", "evidence.sql")
	candidateBytes := []byte("authored browser candidate bytes remain unchanged\n")
	write(candidate, candidateBytes, 0600)
	collector := filepath.Join(release, "agent-artifacts")
	write(collector, payload, 0700)
	write(filepath.Join(bin, "git"), []byte("#!/bin/sh\nprintf 'git\\n' >> \"$HOME/git-invocations\"\nexit 1\n"), 0700)
	configFile := filepath.Join(home, ".config", "aid", "artifacts.json")
	originalEnvironment := os.Environ()
	t.Setenv("HOME", home) // Also disallows use below a parallel test.
	os.Clearenv()
	environment := []string{"HOME=" + home, "TMPDIR=" + tmp, "PATH=" + bin, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CEILING_DIRECTORIES=" + base}
	for _, item := range environment {
		k, v, _ := strings.Cut(item, "=")
		if err := os.Setenv(k, v); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		os.Clearenv()
		for _, item := range originalEnvironment {
			k, v, _ := strings.Cut(item, "=")
			_ = os.Setenv(k, v)
		}
	})
	app, err := NewApplication(ApplicationConfig{
		Port: 0, StateDirectory: appState, Assets: web.Assets(), History: "off", CatalogueMode: "none",
		Controls:  control.NewFixture(nil),
		Artifacts: &artifacts.Config{StateDirectory: saved, Tool: collector, WorkspaceRoots: func() []string { return []string{roots} }},
		setupConfig: func(c setupstore.Config) setupstore.Config {
			c.Platform = onboardingPlatform{setupstore.SystemPlatform(), home}
			c.Policy = setupstore.Policy{StateDirectory: appState, RuntimeDirectory: filepath.Join(base, "runtime"), TempDirectory: tmp}
			return c
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var posts []string
	var scanBodies []string
	handler := app.server.Handler
	app.server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" && r.Method != "HEAD" {
			mu.Lock()
			posts = append(posts, r.URL.Path)
			mu.Unlock()
		}
		// Observe exactly what the unchanged handler reads. Do not fabricate
		// responses, consume the request first or add a test control endpoint.
		var body bytes.Buffer
		if r.URL.Path == artifactsScanPath {
			r.Body = struct {
				io.Reader
				io.Closer
			}{io.TeeReader(r.Body, &body), r.Body}
			defer func() {
				mu.Lock()
				scanBodies = append(scanBodies, body.String())
				mu.Unlock()
			}()
		}
		handler.ServeHTTP(w, r)
	})
	done := make(chan error, 1)
	go func() { done <- app.server.Serve(app.listener) }()
	t.Cleanup(func() {
		app.shutdown()
		app.Close()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, os.ErrClosed) {
				t.Error(err)
			}
		case <-time.After(3 * time.Second):
			t.Error("authored server did not join")
		}
		m := app.Metrics()
		if m.Scheduler.Active != 0 || m.Scheduler.PeakActive != 0 || len(m.Scheduler.Sources) != 0 || m.Commands.SpawnCount != 0 {
			t.Error("host observation unexpectedly ran")
		}
	})
	runBrowser := func(phase string) {
		t.Helper()
		input, _ := json.Marshal(map[string]any{"base": app.URL, "tokenFile": app.TokenFile, "phase": phase, "state": saved, "home": home, "chromium": tools.Executable, "candidate": candidate, "root": roots, "configFile": configFile})
		ctx, cancel := context.WithTimeout(t.Context(), 65*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, node, filepath.Join(root, "internal/web/tests/browser/artifacts-native.mjs"))
		cmd.Dir, cmd.Env, cmd.Stdin, cmd.WaitDelay = root, environment, bytes.NewReader(input), 3*time.Second
		var out, errout bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errout
		if err := cmd.Run(); err != nil {
			t.Fatalf("native Artifacts browser %s: %v\n%s", phase, err, errout.String())
		}
		var report struct {
			Checks int `json:"checks"`
		}
		if json.Unmarshal(out.Bytes(), &report) != nil || report.Checks < 20 {
			t.Fatal("missing substantive browser completion report")
		}
		t.Logf("%s: %d actual UI/API/publication assertions", phase, report.Checks)
	}
	if v := app.Artifacts.View(); v.Status != "missing" || v.CanScan || v.ScanBlocker != "config-missing" || v.Scan.StartedAt != nil {
		t.Fatal("expected first-run configuration to be required")
	}
	runBrowser("scan")
	profile := artifactBrowserRead(t, configFile)
	v := app.Artifacts.View()
	if v.Status != "ok" || v.Scan.State != "idle" || v.Scan.Error != nil || v.Scan.FinishedAt == nil || !bytes.Contains(v.Inventory, []byte("evidence.sql")) {
		t.Fatal("accepted request did not complete native publication")
	}
	type publication struct {
		data []byte
		info os.FileInfo
	}
	publications := map[string]publication{}
	for _, name := range []string{".lock", "inventory.json", "decisions.json", "report.html"} {
		file := filepath.Join(saved, name)
		info, err := os.Lstat(file)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
			t.Fatal("missing/private native publication", name, err)
		}
		publications[name] = publication{artifactBrowserRead(t, file), info}
	}
	started := *v.Scan.StartedAt
	gitBefore := artifactBrowserRead(t, filepath.Join(home, "git-invocations"))
	if err := os.Remove(collector); err != nil {
		t.Fatal(err)
	} // Only the gate's own copied sibling.
	runBrowser("missing")
	after := app.Artifacts.View()
	if after.CanScan || after.Status != "ok" || after.Scan.StartedAt == nil || !after.Scan.StartedAt.Equal(started) || !bytes.Equal(after.Inventory, v.Inventory) {
		t.Fatal("missing collector lost saved inventory or caused another scan")
	}
	for name, old := range publications {
		file := filepath.Join(saved, name)
		info, err := os.Lstat(file)
		if err != nil || !os.SameFile(old.info, info) || info.ModTime() != old.info.ModTime() || !bytes.Equal(artifactBrowserRead(t, file), old.data) {
			t.Fatal("reads/navigation changed publication", name)
		}
	}
	if !bytes.Equal(artifactBrowserRead(t, filepath.Join(home, "git-invocations")), gitBefore) {
		t.Fatal("missing collector/read invoked Git")
	}
	if !bytes.Equal(artifactBrowserRead(t, candidate), candidateBytes) || !bytes.Equal(artifactBrowserRead(t, configFile), profile) || sha256.Sum256(artifactBrowserRead(t, binary)) != sha256.Sum256(payload) {
		t.Fatal("candidate, profile or supplied binary changed")
	}
	entries, err := os.ReadDir(saved)
	if err != nil || len(entries) != len(publications) {
		t.Fatal("unexpected artifact state files", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(posts) != 2 || posts[0] != artifactsConfigSavePath || posts[1] != artifactsScanPath || len(scanBodies) != 1 || scanBodies[0] != "{}" {
		t.Fatal("unexpected write or scan request bodies", posts, scanBodies)
	}
	t.Log("verified explicit settings save, one scan POST, native publication and candidate immutability")
}

func artifactBrowserRead(t *testing.T, file string) []byte {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Fail before executing a supplied fixture. Never rescue it via PATH or a link.
func artifactBrowserSafeBinary(file string) bool {
	if !filepath.IsAbs(file) || filepath.Clean(file) != file {
		return false
	}
	for p := filepath.Dir(file); ; p = filepath.Dir(p) {
		i, err := os.Lstat(p)
		if err != nil || !i.IsDir() || i.Mode()&os.ModeSymlink != 0 || i.Mode().Perm()&0022 != 0 {
			return false
		}
		if filepath.Dir(p) == p {
			break
		}
	}
	i, err := os.Lstat(file)
	if err != nil {
		return false
	}
	s, ok := i.Sys().(*syscall.Stat_t)
	return ok && s.Uid == uint32(os.Getuid()) && i.Mode().IsRegular() && i.Mode().Perm()&0100 != 0 && i.Mode().Perm()&0022 == 0 && i.Mode()&(os.ModeSetuid|os.ModeSetgid) == 0
}
