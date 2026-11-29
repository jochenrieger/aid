//go:build darwin && cgo

package control

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/platform"
)

// liveTreeSignals records only identity-bound signals to the test's children.
type liveTreeSignals struct {
	platform.ExternalTreeControl
	signalled []platform.ExternalIdentity
}

func (c *liveTreeSignals) Signal(ctx context.Context, id platform.ExternalIdentity, sig platform.ExternalSignal) platform.ExternalResult {
	c.signalled = append(c.signalled, id)
	return c.ExternalTreeControl.Signal(ctx, id, sig)
}

func TestLiveExternalTreeStopOfOwnChildren(t *testing.T) {
	const role = "AID_LIVE_TREE_STOP_CHILD"
	environment := func(value string) []string {
		out := []string{}
		for _, entry := range os.Environ() {
			if !strings.HasPrefix(entry, role+"=") {
				out = append(out, entry)
			}
		}
		return append(out, role+"="+value)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal("test executable unavailable")
	}
	if os.Getenv(role) == "transient" {
		time.Sleep(500 * time.Millisecond)
		return
	}
	if os.Getenv(role) == "worker" {
		io.Copy(io.Discard, os.Stdin)
		return
	}
	if os.Getenv(role) == "listener" {
		worker := exec.Command(self, "-test.run=^TestLiveExternalTreeStopOfOwnChildren$")
		worker.Env = environment("worker")
		input, err := worker.StdinPipe()
		if err != nil {
			t.Fatal("worker input failed")
		}
		if worker.Start() != nil {
			t.Fatal("worker start failed")
		}
		defer func() { input.Close(); worker.Wait() }()
		// Match a dev server with a settled worker and overlapping request workers.
		churnDone := make(chan struct{})
		defer close(churnDone)
		go func() {
			ticker := time.NewTicker(300 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-churnDone:
					return
				case <-ticker.C:
					child := exec.Command(self, "-test.run=^TestLiveExternalTreeStopOfOwnChildren$")
					child.Env = environment("transient")
					if child.Start() == nil {
						go child.Wait()
					}
				}
			}
		}()
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal("test listener failed")
		}
		defer listener.Close()
		time.AfterFunc(20*time.Second, func() { listener.Close() })
		fmt.Println(listener.Addr().String())
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			conn.Close()
		}
	}
	if os.Getenv("AID_LIVE_EXTERNAL_TREE_STOP") != "1" {
		t.Skip("set AID_LIVE_EXTERNAL_TREE_STOP=1 to verify a test-created listener tree")
	}
	native, why := platform.NewExternalControl()
	if native == nil {
		t.Fatalf("native unavailable: %s", why)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal("temporary root unavailable")
	}
	listener := exec.Command(self, "-test.run=^TestLiveExternalTreeStopOfOwnChildren$")
	listener.Env = environment("listener")
	listener.Dir = root
	output, err := listener.StdoutPipe()
	if err != nil {
		t.Fatal("test output failed")
	}
	if listener.Start() != nil {
		t.Fatal("test listener start failed")
	}
	done := make(chan struct{})
	go func() { listener.Wait(); close(done) }()
	t.Cleanup(func() {
		listener.Process.Kill()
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
		t.Fatal("test listener not ready")
	}
	host, _, err := net.SplitHostPort(endpoint)
	if err != nil || host != "127.0.0.1" {
		t.Fatal("invalid test endpoint")
	}
	// Let the persistent worker settle while short-lived workers keep churning.
	time.Sleep(externalTreeSettle + 300*time.Millisecond)
	treeNative, ok := native.(platform.ExternalTreeControl)
	if !ok {
		t.Fatal("native tree census unavailable")
	}
	signals := &liveTreeSignals{ExternalTreeControl: treeNative}
	x := newExternalCommands(signals, systemProber{}, int64(os.Getuid()), []int{os.Getpid()}, nil)
	x.boundaries = func(string) ([]string, bool) { return nil, true }
	record := Installed{ID: "synthetic-tree", Snapshot: "synthetic", Enrollment: Enrollment{Manager: ManagerCommand, Root: root, Cwd: root}, source: &sourceSpec{own: []Endpoint{{URL: "http://" + endpoint + "/"}}}}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	p, why := x.Discover(ctx, record)
	if p == nil || why != "" {
		t.Fatalf("tree discovery refused: %s", why)
	}
	if len(p.Tree) != 2 || !p.Identity.Same(p.Tree[0].Identity) || p.Identity.PID != listener.Process.Pid {
		t.Fatal("test-created tree differs")
	}
	for i := 0; i < 3; i++ {
		time.Sleep(350 * time.Millisecond)
		next, why := x.Discover(ctx, record)
		if why != "" || next.Digest != p.Digest {
			t.Fatalf("churning proof changed: %s", why)
		}
	}
	if _, why := x.Reconfirm(ctx, record, p); why != "" {
		t.Fatalf("churning reconfirm: %s", why)
	}
	started := time.Now()
	if _, why := x.checkTree(ctx, p, true); why != "" {
		t.Fatalf("native tree recheck: %s", why)
	}
	t.Logf("checkTree: members=%d elapsed=%s", len(p.Tree), time.Since(started))
	report := x.Terminate(ctx, p, externalCommandTiming{Grace: 4 * time.Second, Deadline: 6 * time.Second, Poll: 20 * time.Millisecond})
	if report.State != StateStopped || !report.Ended || !report.Vacant {
		t.Fatalf("tree stop: %+v", report)
	}
	for _, id := range signals.signalled {
		accepted := false
		for _, member := range p.Tree {
			accepted = accepted || id.Same(member.Identity)
		}
		if !accepted {
			t.Fatal("unaccepted worker signalled")
		}
	}
	for _, member := range p.Tree {
		if gone, why := x.ended(ctx, member.Identity); !gone || why != "" {
			t.Fatal("created tree member still alive")
		}
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("test listener not reaped")
	}
}
