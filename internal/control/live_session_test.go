//go:build unix

package control

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/platform"
)

// TestMain lets this test binary take the anchor role for the live test
// below, exactly as the supervisor's own executable does. Default runs never
// get there.
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == AnchorCommand {
		os.Exit(AnchorMain())
	}
	os.Exit(m.Run())
}

// TestLiveAnchoredSession starts real processes in a real session and ends
// them. It reads the host's process list and is therefore opt-in: set
// AID_LIVE_CONTROL_SESSION=1. It starts only /bin/sh and sleep, in a
// temporary directory, and signals only members of the session it created.
func TestLiveAnchoredSession(t *testing.T) {
	if os.Getenv("AID_LIVE_CONTROL_SESSION") != "1" {
		t.Skip("set AID_LIVE_CONTROL_SESSION=1 to start real processes in an owned session")
	}
	peers, reason := platform.SystemPeerInspector()
	if peers == nil {
		t.Skip(reason)
	}
	services, _ := platform.SystemServiceInspector()
	executable, err := os.Executable()
	if err == nil {
		executable, err = filepath.EvalSymlinks(executable)
	}
	if err != nil {
		t.Fatal(err)
	}
	owner := systemSessions{peers: peers, native: systemSessionNative(peers, services, os.Getuid()), executable: executable}
	directory, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	closed := func(channel <-chan struct{}, within time.Duration) bool {
		select {
		case <-channel:
			return true
		case <-time.After(within):
			return false
		}
	}
	dirInfo, err := os.Lstat(directory)
	if err != nil {
		t.Fatal(err)
	}
	dirDev, dirIno, ok := inode(dirInfo)
	if !ok {
		t.Fatal("directory inode unavailable")
	}
	start := func(command string) session {
		t.Helper()
		owned, err := owner.Anchor(anchorSpec{Dir: directory, DirDevice: dirDev, DirInode: dirIno, Command: command, Env: []string{"PATH=/usr/bin:/bin"}})
		if err != nil {
			t.Fatalf("anchor: %v", err)
		}
		t.Cleanup(func() {
			// Whatever the test found, nothing of the session is left behind.
			for end := time.Now().Add(5 * time.Second); time.Now().Before(end) && !closed(owned.Done(), 50*time.Millisecond); {
				owned.Signal(syscall.SIGKILL)
			}
			// An anchor that still waits is this test's own unreaped child:
			// its process ID is held until the session's loop reaps it.
			if anchor, ok := owned.(*systemSession); ok && !closed(owned.Done(), 0) {
				anchor.mu.Lock()
				if !anchor.reaped {
					syscall.Kill(anchor.pid, syscall.SIGKILL)
				}
				anchor.mu.Unlock()
				closed(owned.Done(), 5*time.Second)
			}
		})
		return owned
	}
	// An ended child of this test that is not reaped until the test is over:
	// a zombie stays in the process list for every session walk below, as an
	// unrelated one of the host may. The walks must still come to an end.
	zombie, err := os.StartProcess("/bin/sh", []string{"/bin/sh", "-c", "exit 0"}, &os.ProcAttr{Dir: directory, Env: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { zombie.Wait() })
	proven := false
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end) && !proven; time.Sleep(20 * time.Millisecond) {
		_, _, proven = platform.ZombieOf(zombie.Pid)
	}
	if !proven {
		t.Fatal("the ended child was not shown as a zombie")
	}
	if _, err := platform.SessionOf(zombie.Pid); err == nil {
		t.Log("the zombie's session could be read: this host does not reproduce the walk's case")
	}
	// A command that fails while its children live on, in process groups of
	// their own as a package manager's children are.
	owned := start("set -m; sleep 300 & sleep 300 & exit 3")
	if !closed(owned.CommandExited(), 5*time.Second) {
		t.Fatal("the command's exit was not reported")
	}
	if closed(owned.Done(), 500*time.Millisecond) {
		t.Fatal("the anchor ended while its session had members")
	}
	members, known := owner.native.members(owned.PID())
	if !known || len(members) != 3 {
		t.Fatalf("members: %v %v", members, known)
	}
	moved := 0
	for _, pid := range members {
		if group, err := syscall.Getpgid(pid); err == nil && group != owned.PID() {
			moved++
		}
	}
	if moved != 2 {
		t.Fatalf("%d members left the anchor's process group", moved)
	}
	if absent, known := owner.SessionAbsent(owned.PID(), owned.Start().UnixNano()); absent || !known {
		t.Fatalf("a live session counted as absent: %v %v", absent, known)
	}
	if err = owned.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("signal: %v", err)
	}
	if !closed(owned.Done(), 5*time.Second) || !owned.Clean() {
		t.Fatal("the session did not end cleanly after its members were ended")
	}
	if absent, known := owner.SessionAbsent(owned.PID(), owned.Start().UnixNano()); !absent || !known {
		t.Fatalf("an ended session: %v %v", absent, known)
	}
	// Members that ignore TERM end on KILL only.
	stubborn := start("trap '' TERM; sleep 300")
	if closed(stubborn.CommandExited(), 500*time.Millisecond) {
		t.Fatal("the command ended by itself")
	}
	if err = stubborn.Signal(syscall.SIGTERM); err != nil || closed(stubborn.Done(), time.Second) {
		t.Fatalf("TERM ended a session that ignores it: %v", err)
	}
	if err = stubborn.Signal(syscall.SIGKILL); err != nil || !closed(stubborn.Done(), 5*time.Second) || !stubborn.Clean() {
		t.Fatalf("KILL did not end the session: %v", err)
	}
}
