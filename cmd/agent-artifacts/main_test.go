package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The authored Git helper is this test executable. Its child proves that the
// foreground CLI's signal cancellation terminates the entire owned Git group.
func TestMain(m *testing.M) {
	switch os.Getenv("AID_G1_TEST_GIT_HELPER") {
	case "parent":
		exe, _ := os.Executable()
		child := exec.Command(exe)
		child.Env = append(os.Environ(), "AID_G1_TEST_GIT_HELPER=child")
		if e := child.Start(); e != nil {
			os.Exit(4)
		}
		os.WriteFile(os.Getenv("AID_G1_GIT_PID"), []byte(strconv.Itoa(os.Getpid())), 0600)
		child.Wait()
		os.Exit(0)
	case "child":
		os.WriteFile(os.Getenv("AID_G1_CHILD_PID"), []byte(strconv.Itoa(os.Getpid())), 0600)
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	os.Exit(m.Run())
}
func buildCLI(t *testing.T) string {
	t.Helper()
	root, e := filepath.Abs("../..")
	if e != nil {
		t.Fatal(e)
	}
	binary := filepath.Join(t.TempDir(), "agent-artifacts")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(root, "scripts/go.sh"), "build", "-mod=readonly", "-trimpath", "-buildvcs=true", "-o", binary, "./cmd/agent-artifacts")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOPROXY=off", "GOSUMDB=off")
	if b, e := cmd.CombinedOutput(); e != nil {
		t.Fatalf("build: %v %s", e, b)
	}
	return binary
}
func TestStandaloneCLIWithoutPythonOrAdjacentTemplate(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("POSIX standalone fixture")
	}
	binary := buildCLI(t)
	base, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	for _, p := range []string{"home", "tmp", "candidate/task", "bin"} {
		if e = os.MkdirAll(filepath.Join(base, p), 0700); e != nil {
			t.Fatal(e)
		}
	}
	candidate := filepath.Join(base, "candidate")
	os.WriteFile(filepath.Join(candidate, "task/result.sql"), []byte("authored fixture"), 0600)
	config := filepath.Join(base, "roots.json")
	b, _ := json.Marshal(map[string]any{"schema": "agent-artifacts.roots/v1", "roots": []any{map[string]any{"path": candidate, "mode": "bundles"}}})
	os.WriteFile(config, b, 0600)
	entry := filepath.Join(base, "bin/agent-artifacts")
	if e = os.Symlink(binary, entry); e != nil {
		t.Fatal(e)
	}
	state := filepath.Join(base, "state")
	env := []string{"HOME=" + filepath.Join(base, "home"), "TMPDIR=" + filepath.Join(base, "tmp"), "PATH=" + filepath.Join(base, "no-tools")}
	run := func(args ...string) []byte {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, entry, args...)
		cmd.Env = env
		out, e := cmd.CombinedOutput()
		if e != nil {
			t.Fatalf("%v: %v %s", args, e, out)
		}
		return out
	}
	if out := run("version"); len(out) == 0 {
		t.Fatal("missing version")
	}
	if _, e = os.Stat(state); !os.IsNotExist(e) {
		t.Fatal("version initialized state")
	}
	run("--config", config, "--state-dir", state, "scan")
	run("--config", config, "--state-dir", state, "list", "--all", "--json")
	out := run("--config", config, "--state-dir", state, "report")
	if strings.TrimSpace(string(out)) != filepath.Join(state, "report.html") {
		t.Fatal(string(out))
	}
	if _, e = os.Stat(filepath.Join(filepath.Dir(binary), "report.html")); !os.IsNotExist(e) {
		t.Fatal("unexpected adjacent template")
	}
	if _, e = os.Stat(filepath.Join(base, "home/.config")); !os.IsNotExist(e) {
		t.Fatal("wrote default profile")
	}
}
func readPID(t *testing.T, p string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		b, e := os.ReadFile(p)
		if e == nil {
			pid, e := strconv.Atoi(string(b))
			if e == nil && pid > 1 {
				return pid
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("helper did not start: %s", p)
	return 0
}
func TestSignalCancelsAndJoinsOwnedGit(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("POSIX process group fixture")
	}
	if runtime.GOOS == "darwin" && os.Getenv("CGO_ENABLED") == "0" {
		t.Skip("descriptor-anchored Git requires Darwin cgo or Linux")
	}
	binary := buildCLI(t)
	base, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	for _, p := range []string{"home", "tmp", "candidate/task/.git/objects", "bin"} {
		os.MkdirAll(filepath.Join(base, p), 0700)
	}
	os.WriteFile(filepath.Join(base, "candidate/task/.git/HEAD"), []byte("ref: refs/heads/main\n"), 0600)
	exe, _ := os.Executable()
	git := filepath.Join(base, "bin/git")
	if e = os.Symlink(exe, git); e != nil {
		t.Fatal(e)
	}
	candidate := filepath.Join(base, "candidate")
	os.WriteFile(filepath.Join(candidate, "task/result.sql"), []byte("authored fixture"), 0600)
	config := filepath.Join(base, "roots.json")
	b, _ := json.Marshal(map[string]any{"schema": "agent-artifacts.roots/v1", "roots": []any{map[string]any{"path": candidate, "mode": "bundles"}}})
	os.WriteFile(config, b, 0600)
	state := filepath.Join(base, "state")
	parentMarker, childMarker := filepath.Join(base, "git.pid"), filepath.Join(base, "child.pid")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "--config", config, "--state-dir", state, "scan")
	cmd.Env = []string{"HOME=" + filepath.Join(base, "home"), "TMPDIR=" + filepath.Join(base, "tmp"), "PATH=" + filepath.Join(base, "bin"), "AID_G1_TEST_GIT_HELPER=parent", "AID_G1_GIT_PID=" + parentMarker, "AID_G1_CHILD_PID=" + childMarker}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if e = cmd.Start(); e != nil {
		t.Fatal(e)
	}
	defer func() { cmd.Process.Signal(syscall.SIGTERM); cmd.Wait() }()
	parentPID, childPID := readPID(t, parentMarker), readPID(t, childMarker)
	if e = cmd.Process.Signal(syscall.SIGTERM); e != nil {
		t.Fatal(e)
	}
	if e = cmd.Wait(); e == nil || ctx.Err() != nil {
		t.Fatal("signal did not fail promptly", e, ctx.Err())
	}
	if !strings.Contains(stderr.String(), "canceled") {
		t.Fatal(stderr.String())
	}
	if _, e = os.Stat(filepath.Join(state, "inventory.json")); !os.IsNotExist(e) {
		t.Fatal("cancelled scan published state")
	}
	for _, pid := range []int{parentPID, childPID} {
		p, _ := os.FindProcess(pid)
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if e = p.Signal(syscall.Signal(0)); e != nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if e = p.Signal(syscall.Signal(0)); e == nil {
			t.Fatal(fmt.Sprintf("owned Git child %d remains", pid))
		}
	}
}
