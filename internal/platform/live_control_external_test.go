//go:build darwin && cgo

package platform

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const liveExternalRole = "AID_LIVE_EXTERNAL_STOP_CHILD"

// withRole returns env with every role entry replaced by one for role.
// syscall.Exec passes duplicates on unchanged and getenv takes the first,
// so an appended role alone would leave the inherited one in force.
func withRole(env []string, role string) []string {
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if !strings.HasPrefix(entry, liveExternalRole+"=") {
			out = append(out, entry)
		}
	}
	return append(out, liveExternalRole+"="+role)
}

func TestExternalChildRoleReplacesInheritedRole(t *testing.T) {
	inherited := []string{"HOME=/synthetic", liveExternalRole + "=exec", "PATH=/synthetic/bin", liveExternalRole + "=fork"}
	got := withRole(inherited, "listen")
	roles := 0
	for _, entry := range got {
		if strings.HasPrefix(entry, liveExternalRole+"=") {
			roles++
		}
	}
	if roles != 1 || got[len(got)-1] != liveExternalRole+"=listen" || len(got) != 3 {
		t.Fatalf("role entries %d in %d", roles, len(got))
	}
	// The first entry wins in getenv, so it must be the new role.
	for _, entry := range got {
		if value, ok := strings.CutPrefix(entry, liveExternalRole+"="); ok && value != "listen" {
			t.Fatal("an inherited role survives")
		}
	}
	if inherited[1] != liveExternalRole+"=exec" {
		t.Fatal("the inherited environment was modified")
	}
}

// externalChild is one copy of this test binary in a role. It waits until
// its standard input closes. Signals of this test reach only such copies.
type externalChild struct {
	command *exec.Cmd
	input   io.WriteCloser
	output  *bufio.Reader
	dir     string
	done    chan error
}

func startExternalChild(t *testing.T, role string) *externalChild {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("live external stop: a step failed (%T)", err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("live external stop: a step failed (%T)", err)
	}
	command := exec.Command(self, "-test.run=^TestLiveExternalStopOfOwnChildren$")
	command.Env = withRole(os.Environ(), role)
	command.Dir = dir
	input, err := command.StdinPipe()
	if err != nil {
		t.Fatalf("live external stop: a step failed (%T)", err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatalf("live external stop: a step failed (%T)", err)
	}
	if err = command.Start(); err != nil {
		t.Fatalf("live external stop: child not started (%T)", err)
	}
	child := &externalChild{command: command, input: input, output: bufio.NewReader(stdout), dir: dir, done: make(chan error, 1)}
	go func() { child.done <- command.Wait() }()
	t.Cleanup(func() {
		child.input.Close()
		select {
		case <-child.done:
		case <-time.After(5 * time.Second):
			// An unreaped own child keeps its PID, so this cannot reach
			// another process.
			command.Process.Kill()
			<-child.done
		}
	})
	return child
}

// line reads the child's next announcement within a bound.
func (c *externalChild) line(t *testing.T) string {
	t.Helper()
	got := make(chan string, 1)
	go func() {
		text, _ := c.output.ReadString('\n')
		got <- strings.TrimSpace(text)
	}()
	select {
	case text := <-got:
		return text
	case <-time.After(10 * time.Second):
		t.Fatal("live external stop: child did not announce in time")
	}
	return ""
}

func (c *externalChild) port(t *testing.T) int {
	t.Helper()
	port, err := strconv.Atoi(c.line(t))
	if err != nil || port < 1 || port > 65535 {
		t.Fatal("live external stop: child announced no port")
	}
	return port
}

// exit waits for the child and returns the signal that ended it, or zero.
func (c *externalChild) exit(t *testing.T) syscall.Signal {
	t.Helper()
	select {
	case err := <-c.done:
		c.done <- err
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
				return status.Signal()
			}
		}
		return 0
	case <-time.After(10 * time.Second):
		t.Fatal("live external stop: child did not end in time")
	}
	return 0
}

func (c *externalChild) pid() int { return c.command.Process.Pid }

// runExternalChild is the child side of the live test.
func runExternalChild(role string) {
	switch role {
	case "ignore-term":
		signal.Ignore(syscall.SIGTERM)
		role = "listen"
	case "exec":
		fmt.Println("ready")
		bufio.NewReader(os.Stdin).ReadString('\n')
		self, err := os.Executable()
		if err != nil {
			os.Exit(3)
		}
		syscall.Exec(self, os.Args, withRole(os.Environ(), "listen"))
		os.Exit(3)
	case "fork":
		self, err := os.Executable()
		if err != nil {
			os.Exit(3)
		}
		grandchild := exec.Command(self, os.Args[1:]...)
		grandchild.Env = withRole(os.Environ(), "idle")
		input, err := grandchild.StdinPipe()
		if err != nil || grandchild.Start() != nil {
			os.Exit(3)
		}
		fmt.Println("ready")
		io.Copy(io.Discard, os.Stdin)
		input.Close()
		grandchild.Wait()
		os.Exit(0)
	case "idle":
		io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
	if role != "listen" {
		os.Exit(3)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		os.Exit(3)
	}
	fmt.Println(listener.Addr().(*net.TCPAddr).Port)
	io.Copy(io.Discard, os.Stdin)
	os.Exit(0)
}

// waitResult polls Check until it answers want or the bound passes.
func waitResult(ctx context.Context, control ExternalControl, id ExternalIdentity, want ExternalResult) ExternalResult {
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := control.Check(ctx, id)
		if got == want || time.Now().After(deadline) {
			return got
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Opt-in: AID_LIVE_EXTERNAL_STOP=1. It starts copies of this test binary,
// reads and signals only those copies through the identity-bound native
// path, and never reads or signals any other process. Messages carry
// outcome codes only, no paths or identities.
func TestLiveExternalStopOfOwnChildren(t *testing.T) {
	if role := os.Getenv(liveExternalRole); role != "" {
		runExternalChild(role)
		return
	}
	if os.Getenv("AID_LIVE_EXTERNAL_STOP") != "1" {
		t.Skip("set AID_LIVE_EXTERNAL_STOP=1 to start copies of the test binary and stop them by native identity")
	}
	control, reason := NewExternalControl()
	if control == nil {
		t.Fatalf("external control unavailable: %s", reason)
	}
	native := control.(*externalControl).native
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	t.Run("leaf proof and terminate", func(t *testing.T) {
		child := startExternalChild(t, "listen")
		port := child.port(t)
		proof, r := control.Inspect(ctx, child.pid())
		if r != ExternalOK {
			t.Fatalf("inspect = %v", r)
		}
		if proof.Identity.PID != child.pid() || proof.Identity.UID != int64(os.Getuid()) || proof.Children != 0 || proof.Defunct != 0 {
			t.Fatal("identity or census differs")
		}
		found := false
		for _, l := range proof.Listeners {
			found = found || (l.Family == "IPv4" && l.Address == "127.0.0.1" && l.Port == port)
		}
		if !found {
			t.Fatal("listener not attributed")
		}
		if string(proof.CWD) != child.dir {
			t.Fatal("working directory differs")
		}
		var st syscall.Stat_t
		if syscall.Stat(child.dir, &st) != nil || int64(st.Dev) != proof.CWDDevice || st.Ino != proof.CWDInode {
			t.Fatal("working directory identity differs")
		}
		self, _ := os.Executable()
		want, _ := filepath.EvalSymlinks(self)
		if got, err := filepath.EvalSymlinks(string(proof.Executable)); err != nil || got != want {
			t.Fatal("executable differs")
		}
		if r := control.Signal(ctx, proof.Identity, ExternalTerminate); r != ExternalOK {
			t.Fatalf("terminate = %v", r)
		}
		if got := child.exit(t); got != syscall.SIGTERM {
			t.Fatalf("child ended by %d", got)
		}
		if r := control.Check(ctx, proof.Identity); r != ExternalGone && r != ExternalReplaced {
			t.Fatalf("check after exit = %v", r)
		}
	})

	t.Run("ended process reads as gone", func(t *testing.T) {
		// The waiting goroutine reaps the child at once, so this checks the
		// identity after it ended, whether still a zombie or already reaped.
		child := startExternalChild(t, "listen")
		child.port(t)
		proof, r := control.Inspect(ctx, child.pid())
		if r != ExternalOK {
			t.Fatalf("inspect = %v", r)
		}
		if r := control.Signal(ctx, proof.Identity, ExternalTerminate); r != ExternalOK {
			t.Fatalf("terminate = %v", r)
		}
		if r := waitResult(ctx, control, proof.Identity, ExternalGone); r != ExternalGone && r != ExternalReplaced {
			t.Fatalf("check = %v", r)
		}
		child.exit(t)
	})

	t.Run("kernel refuses another pid version", func(t *testing.T) {
		child := startExternalChild(t, "listen")
		child.port(t)
		proof, r := control.Inspect(ctx, child.pid())
		if r != ExternalOK {
			t.Fatalf("inspect = %v", r)
		}
		// Bypass the recapture: the kernel itself must refuse a token whose
		// PID version is not the process's current one.
		for _, version := range []int32{proof.Identity.Version + 1, proof.Identity.Version - 1} {
			if got := native.signal(child.pid(), version, ExternalKill); got != Gone {
				t.Fatalf("stale token signal = %d", got)
			}
		}
		if r := control.Check(ctx, proof.Identity); r != ExternalOK {
			t.Fatalf("child after stale tokens = %v", r)
		}
		child.input.Close()
		if got := child.exit(t); got != 0 {
			t.Fatalf("child ended by %d", got)
		}
	})

	t.Run("stale identity after exit", func(t *testing.T) {
		child := startExternalChild(t, "listen")
		child.port(t)
		proof, r := control.Inspect(ctx, child.pid())
		if r != ExternalOK {
			t.Fatalf("inspect = %v", r)
		}
		child.input.Close()
		if got := child.exit(t); got != 0 {
			t.Fatalf("child ended by %d", got)
		}
		if r := control.Signal(ctx, proof.Identity, ExternalTerminate); r != ExternalGone && r != ExternalReplaced {
			t.Fatalf("signal after exit = %v", r)
		}
	})

	t.Run("stale identity after exec", func(t *testing.T) {
		child := startExternalChild(t, "exec")
		if child.line(t) != "ready" {
			t.Fatal("child not ready")
		}
		before, r := control.Inspect(ctx, child.pid())
		if r != ExternalOK {
			t.Fatalf("inspect = %v", r)
		}
		io.WriteString(child.input, "exec\n")
		child.port(t)
		if r := control.Check(ctx, before.Identity); r != ExternalReplaced {
			t.Fatalf("check after exec = %v", r)
		}
		if r := control.Signal(ctx, before.Identity, ExternalKill); r != ExternalReplaced {
			t.Fatalf("signal after exec = %v", r)
		}
		if got := native.signal(child.pid(), before.Identity.Version, ExternalKill); got != Gone {
			t.Fatalf("pre-exec token signal = %d", got)
		}
		after, r := control.Inspect(ctx, child.pid())
		if r != ExternalOK || after.Identity.Version == before.Identity.Version {
			t.Fatalf("inspect after exec = %v", r)
		}
		child.input.Close()
		if got := child.exit(t); got != 0 {
			t.Fatalf("exec'd child ended by %d", got)
		}
	})

	t.Run("kill of the same identity after ignored terminate", func(t *testing.T) {
		child := startExternalChild(t, "ignore-term")
		child.port(t)
		proof, r := control.Inspect(ctx, child.pid())
		if r != ExternalOK {
			t.Fatalf("inspect = %v", r)
		}
		if r := control.Signal(ctx, proof.Identity, ExternalTerminate); r != ExternalOK {
			t.Fatalf("terminate = %v", r)
		}
		time.Sleep(300 * time.Millisecond)
		if r := control.Check(ctx, proof.Identity); r != ExternalOK {
			t.Fatalf("check after ignored terminate = %v", r)
		}
		if r := control.Signal(ctx, proof.Identity, ExternalKill); r != ExternalOK {
			t.Fatalf("kill = %v", r)
		}
		if got := child.exit(t); got != syscall.SIGKILL {
			t.Fatalf("child ended by %d", got)
		}
	})

	t.Run("census sees a child", func(t *testing.T) {
		child := startExternalChild(t, "fork")
		if child.line(t) != "ready" {
			t.Fatal("child not ready")
		}
		proof, r := control.Inspect(ctx, child.pid())
		if r != ExternalOK || proof.Children != 1 {
			t.Fatalf("inspect = %v, children %d", r, proof.Children)
		}
		child.input.Close()
		if got := child.exit(t); got != 0 {
			t.Fatalf("child ended by %d", got)
		}
	})

	t.Run("refusals send nothing", func(t *testing.T) {
		if _, r := control.Inspect(ctx, os.Getpid()); r != ExternalRefused {
			t.Fatalf("inspect self = %v", r)
		}
		if _, r := control.Inspect(ctx, 1); r != ExternalRefused {
			t.Fatalf("inspect 1 = %v", r)
		}
		if r := control.Signal(ctx, ExternalIdentity{PID: 1, UID: int64(os.Getuid()), Start: time.Now(), Version: 1, Unique: 1}, ExternalTerminate); r != ExternalRefused {
			t.Fatalf("signal 1 = %v", r)
		}
		child := startExternalChild(t, "listen")
		child.port(t)
		proof, r := control.Inspect(ctx, child.pid())
		if r != ExternalOK {
			t.Fatalf("inspect = %v", r)
		}
		other := proof.Identity
		other.UID++
		if r := control.Signal(ctx, other, ExternalKill); r != ExternalRefused {
			t.Fatalf("signal other user = %v", r)
		}
		if r := control.Check(ctx, proof.Identity); r != ExternalOK {
			t.Fatalf("child after refusals = %v", r)
		}
		child.input.Close()
		if got := child.exit(t); got != 0 {
			t.Fatalf("child ended by %d", got)
		}
	})
}
