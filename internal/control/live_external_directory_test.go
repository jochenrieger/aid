//go:build darwin && cgo

package control

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/platform"
)

// Opt-in host census and native signalling, targeting only this test's child.
// The child binds an ephemeral loopback port in a synthetic nested directory.
func TestLiveExternalStopInOwnNestedDirectory(t *testing.T) {
	const role = "AID_LIVE_NESTED_STOP_CHILD"
	if os.Getenv(role) == "1" {
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		time.AfterFunc(30*time.Second, func() { listener.Close() })
		fmt.Println(listener.Addr().String())
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			connection.Close()
		}
	}
	if os.Getenv("AID_LIVE_NESTED_STOP") != "1" {
		t.Skip("set AID_LIVE_NESTED_STOP=1 to inspect and stop a test-created nested listener")
	}
	native, reason := platform.NewExternalControl()
	if native == nil {
		t.Fatalf("native control unavailable: %s", reason)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cwd := filepath.Join(root, "app", "web")
	if err := os.MkdirAll(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command(executable, "-test.run=^TestLiveExternalStopInOwnNestedDirectory$")
	child.Dir = cwd
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, role+"=") {
			child.Env = append(child.Env, entry)
		}
	}
	child.Env = append(child.Env, role+"=1")
	output, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { child.Wait(); close(done) }()
	t.Cleanup(func() {
		child.Process.Kill() // Only the process handle returned by this test's Start.
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("test child did not finish")
		}
		output.Close()
	})
	address := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(output)
		if scanner.Scan() {
			address <- scanner.Text()
		}
	}()
	var endpoint string
	select {
	case endpoint = <-address:
	case <-time.After(5 * time.Second):
		t.Fatal("test child did not publish its listener")
	}
	host, _, err := net.SplitHostPort(endpoint)
	if err != nil || host != "127.0.0.1" {
		t.Fatal("test child published an invalid listener")
	}
	x := newExternalCommands(native, systemProber{}, int64(os.Getuid()), []int{os.Getpid()}, nil)
	x.boundaries = func(string) ([]string, bool) { return nil, true }
	record := Installed{ID: "synthetic-nested", Snapshot: "synthetic-snapshot",
		Enrollment: Enrollment{Manager: ManagerCommand, Root: root, Cwd: root},
		source:     &sourceSpec{own: []Endpoint{{URL: "http://" + endpoint + "/"}}}}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	proof, reason := x.Discover(ctx, record)
	if proof == nil || reason != "" {
		t.Fatalf("nested discovery refused: %s", reason)
	}
	if proof.Identity.PID != child.Process.Pid || string(proof.CWD) != cwd || len(proof.Chain) != 3 {
		t.Fatal("discovery did not identify the test child and its complete directory chain")
	}
	report := x.Terminate(ctx, proof, externalCommandTiming{Grace: time.Second, Deadline: 5 * time.Second, Poll: 20 * time.Millisecond})
	if report.State != StateStopped || !report.Terminated || !report.Ended || !report.Vacant || report.Killed || report.Occupied {
		t.Fatalf("nested Stop did not settle: %+v", report)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("test child was not reaped")
	}
}
