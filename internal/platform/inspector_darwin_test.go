//go:build darwin && cgo

package platform

import (
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// The bridge is exercised on this test process only: its own descriptors,
// arguments, identity and working directory. The process table is not read.
func TestBridgeInspectsOwnProcess(t *testing.T) {
	inspector, reason := newInspector()
	if inspector == nil {
		t.Fatal(reason)
	}
	if inspector.Backend() != "darwin-sysctl-libproc" {
		t.Fatal(inspector.Backend())
	}
	loopback, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer loopback.Close()
	wildcard, err := net.Listen("tcp6", "[::]:0")
	if err != nil {
		t.Fatal(err)
	}
	defer wildcard.Close()
	// An unbound client socket and a connected pair are not listeners.
	client, err := net.Dial("tcp4", loopback.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	pid := os.Getpid()
	rows, outcome := inspector.Listeners(pid)
	if outcome != Found {
		t.Fatal(outcome)
	}
	want := map[RawListener]bool{
		{Family: "IPv4", Address: "127.0.0.1", Port: loopback.Addr().(*net.TCPAddr).Port}: false,
		{Family: "IPv6", Address: "::", Port: wildcard.Addr().(*net.TCPAddr).Port}:        false,
	}
	for _, row := range rows {
		if _, expected := want[row]; !expected {
			t.Fatalf("unexpected listener %+v", row)
		}
		want[row] = true
	}
	for row, seen := range want {
		if !seen {
			t.Fatalf("missing listener %+v", row)
		}
	}
	identity, outcome := inspector.Identity(pid)
	if outcome != Found || identity.UID != int64(os.Getuid()) || identity.Start.IsZero() || identity.Start.After(time.Now()) || time.Since(identity.Start) > 24*time.Hour || len(identity.Name) == 0 {
		t.Fatal(outcome, identity.UID, identity.Start)
	}
	again, _ := inspector.Identity(pid)
	if !again.Start.Equal(identity.Start) {
		t.Fatal("start identity not stable")
	}
	label, outcome := inspector.Label(pid)
	if outcome != Found || string(label) != os.Args[0] {
		t.Fatal(outcome, len(label))
	}
	cwd, outcome := inspector.CWD(pid)
	expected, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	expected, err = filepath.EvalSymlinks(expected)
	if err != nil {
		t.Fatal(err)
	}
	if outcome != Found || string(cwd) != expected {
		t.Fatal(outcome, len(cwd))
	}
	// The kernel reports the path of the running test binary; no file is read.
	executable, outcome := inspector.Executable(pid)
	own, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	own, err = filepath.EvalSymlinks(own)
	if err != nil {
		t.Fatal(err)
	}
	if outcome != Found || string(executable) != own {
		t.Fatal(outcome, len(executable))
	}
	loopback.Close()
	rows, outcome = inspector.Listeners(pid)
	if outcome != Found || len(rows) != 1 || rows[0].Family != "IPv6" {
		t.Fatal(outcome, rows)
	}
}

func TestBridgeReportsMissingProcesses(t *testing.T) {
	inspector, _ := newInspector()
	// A PID above the system maximum never exists.
	const missing = 1 << 30
	if _, outcome := inspector.Listeners(missing); outcome != Gone {
		t.Fatal(outcome)
	}
	if _, outcome := inspector.Identity(missing); outcome != Gone {
		t.Fatal(outcome)
	}
	if _, outcome := inspector.CWD(missing); outcome != Gone {
		t.Fatal(outcome)
	}
	if _, outcome := inspector.Executable(missing); outcome != Gone {
		t.Fatal(outcome)
	}
	if _, outcome := inspector.Label(missing); outcome != Gone {
		t.Fatal(outcome)
	}
}

func TestBridgeGrowsDescriptorBuffer(t *testing.T) {
	inspector, _ := newInspector()
	d := inspector.(*darwin)
	d.fds = make([]byte, 16)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	rows, outcome := d.Listeners(os.Getpid())
	if outcome != Found || len(rows) != 1 || len(d.fds) <= 16 {
		t.Fatal(outcome, len(rows), len(d.fds))
	}
}

func TestBridgeBoundsAreReportedAsLimits(t *testing.T) {
	first, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	inspector, _ := newInspector()
	d := inspector.(*darwin)
	// More listeners than output rows: the partial rows carry a limit.
	d.rows = make([]kernelListener, 1)
	if rows, outcome := d.Listeners(os.Getpid()); outcome != Limited || len(rows) != 1 {
		t.Fatal(outcome, len(rows))
	}
	// More descriptors than the bound allows: no rows and a limit.
	d.rows = make([]kernelListener, maxRows)
	d.fds, d.fdLimit = make([]byte, 16), 16
	if rows, outcome := d.Listeners(os.Getpid()); outcome != Limited || len(rows) != 0 {
		t.Fatal(outcome, len(rows))
	}
}

func TestOutcomeMapping(t *testing.T) {
	for code, want := range map[int]Outcome{0: Found, -1: Incompatible, int(syscall.ESRCH): Gone, int(syscall.EPERM): Denied, int(syscall.EACCES): Denied, int(syscall.EIO): Failed, int(syscall.ENOMEM): Failed} {
		if got := outcomeOf(code); got != want {
			t.Fatal(code, got)
		}
	}
}

// The C sizes, state offset and SDK zombie constant are checked without an
// inspector allocation, sysctl call or process read.
func TestBridgeLayoutIncludesProcessState(t *testing.T) {
	if !bridgeLayoutCompatible() {
		t.Fatal("C and Go process-state layouts or zombie constants differ")
	}
}

// The peer reads are exercised on a socket this test process listens on.
func TestPeerInspectorIdentifiesOwnListener(t *testing.T) {
	inspector, reason := SystemPeerInspector()
	if inspector == nil {
		t.Fatal(reason)
	}
	directory, err := os.MkdirTemp("/tmp", "aidpeer")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(directory)
	listener, err := net.Listen("unix", filepath.Join(directory, "s"))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	conn, err := net.Dial("unix", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	pid, outcome := inspector.PeerPID(conn.(*net.UnixConn))
	if outcome != Found || pid != os.Getpid() {
		t.Fatal(pid, outcome)
	}
	identity, outcome := inspector.Identity(pid)
	if outcome != Found || identity.PPID != os.Getppid() || identity.UID != int64(os.Getuid()) || identity.Start.IsZero() {
		t.Fatal(identity, outcome)
	}
	path, outcome := inspector.Executable(pid)
	own, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	own, err = filepath.EvalSymlinks(own)
	if err != nil {
		t.Fatal(err)
	}
	if outcome != Found || string(path) != own {
		t.Fatal(string(path), own, outcome)
	}
	// A PID above the system maximum never exists.
	if _, outcome = inspector.Executable(1 << 30); outcome != Gone {
		t.Fatal(outcome)
	}
}

// The service reads are exercised on this test process: a file it holds open
// and a listener it owns. Finding a process by name lists the user's
// processes and is therefore tested only on request, below.
func TestServiceInspectorFindsOwnProcessFileAndListener(t *testing.T) {
	inspector, reason := SystemServiceInspector()
	if inspector == nil {
		t.Fatal(reason)
	}
	pid := os.Getpid()
	identity, outcome := inspector.Identity(pid)
	if outcome != Found || len(identity.Name) == 0 {
		t.Fatal(outcome)
	}
	directory, err := os.MkdirTemp("", "aidservice")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(directory)
	directory, err = filepath.EvalSymlinks(directory)
	if err != nil {
		t.Fatal(err)
	}
	container := filepath.Join(directory, "fixture.service.marker")
	if err = os.Mkdir(container, 0o700); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(container, "proof-4242-authored")
	file, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	path, outcome := inspector.OpenPath(pid, ".service.marker/proof-")
	if outcome != Found || string(path) != name {
		t.Fatal(string(path), outcome)
	}
	if _, outcome = inspector.OpenPath(pid, ".service.marker/absent-"); outcome != Gone {
		t.Fatal(outcome)
	}
	// The same file opened twice is one answer; a second such file is not.
	again, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if _, outcome = inspector.OpenPath(pid, ".service.marker/proof-"); outcome != Found {
		t.Fatal("same file twice", outcome)
	}
	other, err := os.Create(filepath.Join(container, "proof-4243-authored"))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, outcome = inspector.OpenPath(pid, ".service.marker/proof-"); outcome != Limited {
		t.Fatal("two files", outcome)
	}
	if _, outcome = inspector.OpenPath(1<<30, ".service.marker/proof-"); outcome != Gone {
		t.Fatal(outcome)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	if listens, outcome := inspector.ListensOn(pid, "IPv4", "127.0.0.1", port); outcome != Found || !listens {
		t.Fatal(listens, outcome)
	}
	if listens, outcome := inspector.ListensOn(pid, "IPv6", "::1", port); outcome != Found || listens {
		t.Fatal(listens, outcome)
	}
	listener.Close()
	if listens, outcome := inspector.ListensOn(pid, "IPv4", "127.0.0.1", port); outcome != Found || listens {
		t.Fatal("closed listener", listens, outcome)
	}
	if _, outcome := inspector.ListensOn(1<<30, "IPv4", "127.0.0.1", port); outcome != Gone {
		t.Fatal(outcome)
	}
}

// TestLiveNamedFindsOwnProcess lists the names of the current user's
// processes, which a default test must not do. It runs only with
// AID_LIVE_TAILSCALE=1 and prints nothing about other processes.
func TestLiveNamedFindsOwnProcess(t *testing.T) {
	if os.Getenv("AID_LIVE_TAILSCALE") != "1" {
		t.Skip("set AID_LIVE_TAILSCALE=1 to list the current user's processes by name")
	}
	inspector, reason := SystemServiceInspector()
	if inspector == nil {
		t.Fatal(reason)
	}
	pid := os.Getpid()
	identity, outcome := inspector.Identity(pid)
	if outcome != Found || len(identity.Name) == 0 {
		t.Fatal(outcome)
	}
	pids, outcome := inspector.Named(string(identity.Name), os.Getuid())
	found := false
	for _, candidate := range pids {
		found = found || candidate == pid
	}
	if outcome != Found || !found {
		t.Fatal(len(pids), outcome)
	}
	if pids, outcome = inspector.Named("aid-no-such-process-name", os.Getuid()); outcome != Found || len(pids) != 0 {
		t.Fatal(len(pids), outcome)
	}
	if _, outcome = inspector.Named("", os.Getuid()); outcome != Failed {
		t.Fatal(outcome)
	}
}
