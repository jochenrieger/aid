package platform

import (
	"context"
	"testing"
	"time"
)

// fakeGeneration is one synthetic process generation behind a PID.
type fakeGeneration struct {
	version int32
	unique  uint64
	uid     int64
	start   time.Time
}

type sentSignal struct {
	pid     int
	version int32
	sig     ExternalSignal
}

// fakeExternal answers from synthetic state. Hooks change it between reads.
type fakeExternal struct {
	live       map[int]fakeGeneration
	uniqueErr  map[int]Outcome
	identErr   map[int]Outcome
	rows       []RawProcess
	rowsResult Outcome
	listen     map[int][]RawListener
	listenErr  map[int]Outcome
	exeErr     Outcome
	cwdErr     Outcome
	signalErr  Outcome
	// afterUnique runs after each uniqueID read with its count.
	afterUnique func(count int)
	// afterRead runs after each dependent read of Inspect.
	afterRead func(step string)
	// onSignal runs before the signal result is returned.
	onSignal func()
	// midRead runs inside processes and listeners, between two of their
	// kernel calls, with the read's name.
	midRead     func(step string)
	uniqueReads int
	sent        []sentSignal
}

func newFake() *fakeExternal {
	return &fakeExternal{live: map[int]fakeGeneration{}, uniqueErr: map[int]Outcome{}, identErr: map[int]Outcome{}, listen: map[int][]RawListener{}, listenErr: map[int]Outcome{}}
}

func (f *fakeExternal) uniqueID(pid int) (int32, uint64, Outcome) {
	f.uniqueReads++
	defer func() {
		if f.afterUnique != nil {
			f.afterUnique(f.uniqueReads)
		}
	}()
	if o, ok := f.uniqueErr[pid]; ok {
		return 0, 0, o
	}
	g, ok := f.live[pid]
	if !ok {
		return 0, 0, Gone
	}
	return g.version, g.unique, Found
}

func (f *fakeExternal) identity(pid int) (RawIdentity, Outcome) {
	if o, ok := f.identErr[pid]; ok {
		return RawIdentity{}, o
	}
	g, ok := f.live[pid]
	if !ok {
		return RawIdentity{}, Gone
	}
	return RawIdentity{UID: g.uid, Start: g.start, Name: []byte("server")}, Found
}

func (f *fakeExternal) step(name string) {
	if f.afterRead != nil {
		f.afterRead(name)
	}
}

// interrupted mimics a native loop: it runs midRead and reports whether
// ctx ended before the next kernel call, in which case the read answers
// Failed with partial rows.
func (f *fakeExternal) interrupted(ctx context.Context, step string) bool {
	if f.midRead != nil {
		f.midRead(step)
	}
	return ctx.Err() != nil
}

func (f *fakeExternal) processes(ctx context.Context) ([]RawProcess, Outcome) {
	defer f.step("processes")
	if ctx.Err() != nil || f.interrupted(ctx, "processes") {
		return nil, Failed
	}
	if f.rowsResult != Found {
		return nil, f.rowsResult
	}
	return append([]RawProcess(nil), f.rows...), Found
}

func (f *fakeExternal) listeners(ctx context.Context, pid int) ([]RawListener, Outcome) {
	defer f.step("listeners")
	if ctx.Err() != nil || f.interrupted(ctx, "listeners") {
		return f.listen[pid][:0], Failed
	}
	if o, ok := f.listenErr[pid]; ok {
		return f.listen[pid], o
	}
	if _, ok := f.live[pid]; !ok {
		return nil, Gone
	}
	return f.listen[pid], Found
}

func (f *fakeExternal) executable(int) ([]byte, Outcome) {
	defer f.step("executable")
	if f.exeErr != Found {
		return nil, f.exeErr
	}
	return []byte("/synthetic/bin/node"), Found
}

func (f *fakeExternal) cwd(int) ([]byte, int64, uint64, Outcome) {
	defer f.step("cwd")
	if f.cwdErr != Found {
		return nil, 0, 0, f.cwdErr
	}
	return []byte("/synthetic/project"), 7, 42, Found
}

func (f *fakeExternal) signal(pid int, version int32, sig ExternalSignal) Outcome {
	if f.onSignal != nil {
		f.onSignal()
	}
	if f.signalErr != Found {
		return f.signalErr
	}
	g, ok := f.live[pid]
	if !ok || g.version != version {
		// The kernel resolves the PID version exactly.
		return Gone
	}
	f.sent = append(f.sent, sentSignal{pid, version, sig})
	return Found
}

const (
	testUID  = 501
	testSelf = 900
	testPID  = 4242
)

var testStart = time.Unix(1_700_000_000, 123_456_000).UTC()

func serverFake() *fakeExternal {
	f := newFake()
	f.live[testPID] = fakeGeneration{version: 11, unique: 7001, uid: testUID, start: testStart}
	f.rows = []RawProcess{
		{PID: 1, PPID: 0, UID: 0, Start: testStart},
		{PID: 4000, PPID: 1, UID: testUID, Start: testStart},
		{PID: testPID, PPID: 4000, UID: testUID, Start: testStart},
	}
	f.listen[testPID] = []RawListener{{Family: "IPv4", Address: "127.0.0.1", Port: 5173}}
	return f
}

func serverIdentity() ExternalIdentity {
	return ExternalIdentity{PID: testPID, UID: testUID, Start: testStart, Version: 11, Unique: 7001}
}

func control(f *fakeExternal) *externalControl { return newExternalControl(f, testUID, testSelf) }

func TestExternalCaptureClassifiesWithoutFalseGone(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name  string
		setup func(*fakeExternal)
		want  ExternalResult
	}{
		{"live", func(*fakeExternal) {}, ExternalOK},
		{"exited", func(f *fakeExternal) { delete(f.live, testPID) }, ExternalGone},
		{"unique denied", func(f *fakeExternal) { f.uniqueErr[testPID] = Denied }, ExternalDenied},
		{"unique incompatible", func(f *fakeExternal) { f.uniqueErr[testPID] = Incompatible }, ExternalIncompatible},
		{"unique failed", func(f *fakeExternal) { f.uniqueErr[testPID] = Failed }, ExternalFailed},
		{"identity denied", func(f *fakeExternal) { f.identErr[testPID] = Denied }, ExternalDenied},
		// A middle read that claims absence while both strict reads find
		// the process proves nothing.
		{"identity gone but live", func(f *fakeExternal) { f.identErr[testPID] = Gone }, ExternalFailed},
		{"zero unique", func(f *fakeExternal) { g := f.live[testPID]; g.unique = 0; f.live[testPID] = g }, ExternalFailed},
		{"zero start", func(f *fakeExternal) { g := f.live[testPID]; g.start = time.Time{}; f.live[testPID] = g }, ExternalFailed},
		{"exec during capture", func(f *fakeExternal) {
			f.afterUnique = func(n int) {
				if n == 1 {
					g := f.live[testPID]
					g.version++
					f.live[testPID] = g
				}
			}
		}, ExternalReplaced},
		{"exit during capture", func(f *fakeExternal) {
			f.afterUnique = func(n int) {
				if n == 1 {
					delete(f.live, testPID)
				}
			}
		}, ExternalGone},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := serverFake()
			tc.setup(f)
			id, got := control(f).capture(ctx, testPID)
			if got != tc.want {
				t.Fatalf("capture = %v, want %v", got, tc.want)
			}
			if got == ExternalOK && !id.Same(serverIdentity()) {
				t.Fatal("captured identity differs")
			}
		})
	}
}

func TestExternalInspectLeafProof(t *testing.T) {
	f := serverFake()
	got, r := control(f).Inspect(context.Background(), testPID)
	if r != ExternalOK {
		t.Fatalf("inspect = %v", r)
	}
	if !got.Identity.Same(serverIdentity()) || string(got.Executable) != "/synthetic/bin/node" || string(got.CWD) != "/synthetic/project" || got.CWDDevice != 7 || got.CWDInode != 42 {
		t.Fatal("proof facts differ")
	}
	if len(got.Listeners) != 1 || got.Listeners[0].Port != 5173 || got.Children != 0 || got.Defunct != 0 {
		t.Fatalf("listeners/census = %d/%d/%d", len(got.Listeners), got.Children, got.Defunct)
	}
}

func TestExternalInspectCountsChildrenOnly(t *testing.T) {
	f := serverFake()
	f.rows = append(f.rows,
		RawProcess{PID: 5000, PPID: testPID, UID: testUID, Start: testStart},
		RawProcess{PID: 5001, PPID: testPID, UID: 0, Start: testStart},
		RawProcess{PID: 5002, PPID: testPID, UID: testUID, Start: testStart, Defunct: true},
		RawProcess{PID: 5003, PPID: 5000, UID: testUID, Start: testStart},
		// A sibling under the same wrapper is not the target's child.
		RawProcess{PID: 5004, PPID: 4000, UID: testUID, Start: testStart},
	)
	got, r := control(f).Inspect(context.Background(), testPID)
	if r != ExternalOK || got.Children != 2 || got.Defunct != 1 {
		t.Fatalf("inspect = %v, children %d, defunct %d", r, got.Children, got.Defunct)
	}
}

func TestExternalInspectRefusesChangedOrPartialFacts(t *testing.T) {
	cases := []struct {
		name  string
		pid   int
		setup func(*fakeExternal)
		want  ExternalResult
	}{
		{"pid one", 1, func(*fakeExternal) {}, ExternalRefused},
		{"own process", testSelf, func(*fakeExternal) {}, ExternalRefused},
		{"absent", testPID, func(f *fakeExternal) { delete(f.live, testPID) }, ExternalGone},
		{"exec between reads", testPID, func(f *fakeExternal) {
			f.afterRead = func(step string) {
				if step == "cwd" {
					g := f.live[testPID]
					g.version++
					f.live[testPID] = g
				}
			}
		}, ExternalReplaced},
		{"pid reused between reads", testPID, func(f *fakeExternal) {
			f.afterRead = func(step string) {
				if step == "listeners" {
					f.live[testPID] = fakeGeneration{version: 12, unique: 7002, uid: testUID, start: testStart.Add(time.Second)}
				}
			}
		}, ExternalReplaced},
		{"exit between reads", testPID, func(f *fakeExternal) {
			f.afterRead = func(step string) {
				if step == "executable" {
					delete(f.live, testPID)
				}
			}
		}, ExternalGone},
		{"cwd denied", testPID, func(f *fakeExternal) { f.cwdErr = Denied }, ExternalDenied},
		{"cwd gone while live", testPID, func(f *fakeExternal) { f.cwdErr = Gone }, ExternalFailed},
		{"executable incompatible", testPID, func(f *fakeExternal) { f.exeErr = Incompatible }, ExternalIncompatible},
		{"listeners limited", testPID, func(f *fakeExternal) { f.listenErr[testPID] = Limited }, ExternalLimited},
		{"census limited", testPID, func(f *fakeExternal) { f.rowsResult = Limited }, ExternalLimited},
		{"census missing target", testPID, func(f *fakeExternal) { f.rows = f.rows[:2] }, ExternalFailed},
		{"census other start", testPID, func(f *fakeExternal) { f.rows[2].Start = testStart.Add(time.Microsecond) }, ExternalFailed},
		{"census other uid", testPID, func(f *fakeExternal) { f.rows[2].UID = 0 }, ExternalFailed},
		{"census duplicate target", testPID, func(f *fakeExternal) { f.rows = append(f.rows, f.rows[2]) }, ExternalFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := serverFake()
			tc.setup(f)
			got, r := control(f).Inspect(context.Background(), tc.pid)
			if r != tc.want {
				t.Fatalf("inspect = %v, want %v", r, tc.want)
			}
			if r != ExternalOK && (got.Identity != ExternalIdentity{} || got.CWD != nil || got.Listeners != nil) {
				t.Fatal("a failed inspection returned facts")
			}
		})
	}
}

func TestExternalSignalTargetsExactIdentityOnly(t *testing.T) {
	f := serverFake()
	c := control(f)
	if r := c.Signal(context.Background(), serverIdentity(), ExternalTerminate); r != ExternalOK {
		t.Fatalf("terminate = %v", r)
	}
	if r := c.Signal(context.Background(), serverIdentity(), ExternalKill); r != ExternalOK {
		t.Fatalf("kill = %v", r)
	}
	want := []sentSignal{{testPID, 11, ExternalTerminate}, {testPID, 11, ExternalKill}}
	if len(f.sent) != 2 || f.sent[0] != want[0] || f.sent[1] != want[1] {
		t.Fatalf("sent %v", f.sent)
	}
}

func TestExternalSignalRefusesBeforeAnyRead(t *testing.T) {
	id := serverIdentity()
	cases := []struct {
		name string
		id   ExternalIdentity
		sig  ExternalSignal
	}{
		{"pid one", ExternalIdentity{PID: 1, UID: testUID, Start: testStart, Version: 1, Unique: 1}, ExternalTerminate},
		{"pid zero", ExternalIdentity{UID: testUID, Start: testStart, Unique: 1}, ExternalTerminate},
		{"negative pid", ExternalIdentity{PID: -testPID, UID: testUID, Start: testStart, Unique: 1}, ExternalTerminate},
		{"own process", ExternalIdentity{PID: testSelf, UID: testUID, Start: testStart, Version: 1, Unique: 1}, ExternalTerminate},
		{"other user", func() ExternalIdentity { x := id; x.UID = 0; return x }(), ExternalTerminate},
		{"no unique", func() ExternalIdentity { x := id; x.Unique = 0; return x }(), ExternalTerminate},
		{"no start", func() ExternalIdentity { x := id; x.Start = time.Time{}; return x }(), ExternalTerminate},
		{"no signal", id, 0},
		{"unknown signal", id, ExternalKill + 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := serverFake()
			if r := control(f).Signal(context.Background(), tc.id, tc.sig); r != ExternalRefused {
				t.Fatalf("signal = %v", r)
			}
			if f.uniqueReads != 0 || len(f.sent) != 0 {
				t.Fatal("a refused request read or signalled")
			}
		})
	}
}

func TestExternalSignalNeverReachesAnotherGeneration(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*fakeExternal)
		want  ExternalResult
	}{
		{"exited", func(f *fakeExternal) { delete(f.live, testPID) }, ExternalGone},
		{"exec'd", func(f *fakeExternal) { g := f.live[testPID]; g.version = 12; f.live[testPID] = g }, ExternalReplaced},
		{"reused", func(f *fakeExternal) {
			f.live[testPID] = fakeGeneration{version: 30, unique: 9000, uid: testUID, start: testStart.Add(time.Hour)}
		}, ExternalReplaced},
		{"same version other unique", func(f *fakeExternal) { g := f.live[testPID]; g.unique = 7002; f.live[testPID] = g }, ExternalReplaced},
		{"other start", func(f *fakeExternal) {
			g := f.live[testPID]
			g.start = testStart.Add(time.Microsecond)
			f.live[testPID] = g
		}, ExternalReplaced},
		{"other uid", func(f *fakeExternal) { g := f.live[testPID]; g.uid = 502; f.live[testPID] = g }, ExternalReplaced},
		{"identity denied", func(f *fakeExternal) { f.identErr[testPID] = Denied }, ExternalDenied},
		{"unique unsupported", func(f *fakeExternal) { f.uniqueErr[testPID] = Incompatible }, ExternalIncompatible},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := serverFake()
			tc.setup(f)
			called := false
			f.onSignal = func() { called = true }
			if r := control(f).Signal(context.Background(), serverIdentity(), ExternalTerminate); r != tc.want {
				t.Fatalf("signal = %v, want %v", r, tc.want)
			}
			if called || len(f.sent) != 0 {
				t.Fatal("a changed target reached the signal call")
			}
		})
	}
}

func TestExternalSignalKernelAnswers(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*fakeExternal)
		want  ExternalResult
	}{
		// The process changes between the check and the kernel call; the
		// kernel's exact lookup refuses the token.
		{"exits before kernel call", func(f *fakeExternal) { f.onSignal = func() { delete(f.live, testPID) } }, ExternalGone},
		{"exec before kernel call", func(f *fakeExternal) {
			f.onSignal = func() { g := f.live[testPID]; g.version++; f.live[testPID] = g }
		}, ExternalReplaced},
		{"stale answer for same identity", func(f *fakeExternal) { f.signalErr = Gone }, ExternalFailed},
		{"permission refused", func(f *fakeExternal) { f.signalErr = Denied }, ExternalDenied},
		{"unknown layout", func(f *fakeExternal) { f.signalErr = Incompatible }, ExternalIncompatible},
		{"unexpected error", func(f *fakeExternal) { f.signalErr = Failed }, ExternalFailed},
		{"limited is not success", func(f *fakeExternal) { f.signalErr = Limited }, ExternalFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := serverFake()
			tc.setup(f)
			if r := control(f).Signal(context.Background(), serverIdentity(), ExternalTerminate); r != tc.want {
				t.Fatalf("signal = %v, want %v", r, tc.want)
			}
			if len(f.sent) != 0 {
				t.Fatal("a signal was recorded as delivered")
			}
		})
	}
}

func TestExternalCheck(t *testing.T) {
	cases := []struct {
		name  string
		id    ExternalIdentity
		setup func(*fakeExternal)
		want  ExternalResult
	}{
		{"same", serverIdentity(), func(*fakeExternal) {}, ExternalOK},
		{"gone", serverIdentity(), func(f *fakeExternal) { delete(f.live, testPID) }, ExternalGone},
		{"replaced", serverIdentity(), func(f *fakeExternal) { g := f.live[testPID]; g.version++; f.live[testPID] = g }, ExternalReplaced},
		{"denied is not gone", serverIdentity(), func(f *fakeExternal) { f.uniqueErr[testPID] = Denied }, ExternalDenied},
		{"invalid", ExternalIdentity{PID: 1, Unique: 1}, func(*fakeExternal) {}, ExternalRefused},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := serverFake()
			tc.setup(f)
			if r := control(f).Check(context.Background(), tc.id); r != tc.want {
				t.Fatalf("check = %v, want %v", r, tc.want)
			}
		})
	}
}

func TestExternalListenerOwners(t *testing.T) {
	f := serverFake()
	f.live[4000] = fakeGeneration{version: 3, unique: 6000, uid: testUID, start: testStart}
	f.listen[4000] = []RawListener{{Family: "IPv6", Address: "::", Port: 5173}, {Family: "IPv4", Address: "127.0.0.1", Port: 9229}}
	f.listen[testPID] = append(f.listen[testPID], RawListener{Family: "IPv4", Address: "127.0.0.1", Port: 24678})
	f.rows = append(f.rows,
		RawProcess{PID: 6000, PPID: 1, UID: 0, Start: testStart},
		RawProcess{PID: 6001, PPID: 1, UID: testUID, Start: testStart, Defunct: true},
		RawProcess{PID: 6002, PPID: 1, UID: testUID, Start: testStart},
	)
	// Another user's process is not read; an exited one is skipped.
	f.listen[6000] = []RawListener{{Family: "IPv4", Address: "127.0.0.1", Port: 5173}}
	f.listen[6001] = []RawListener{{Family: "IPv4", Address: "127.0.0.1", Port: 5173}}
	owners, r := control(f).ListenerOwners(context.Background(), 5173)
	if r != ExternalOK || len(owners) != 2 || owners[0].PID != 4000 || owners[1].PID != testPID {
		t.Fatalf("owners = %v, %v", owners, r)
	}
	if len(owners[0].Listeners) != 1 || owners[0].Listeners[0].Address != "::" || len(owners[1].Listeners) != 1 {
		t.Fatal("listeners on other ports were returned")
	}
}

func TestExternalListenerOwnersPartial(t *testing.T) {
	cases := []struct {
		name   string
		port   int
		setup  func(*fakeExternal)
		want   ExternalResult
		owners int // owners still reported
	}{
		{"port zero", 0, func(*fakeExternal) {}, ExternalRefused, 0},
		{"port too high", 65536, func(*fakeExternal) {}, ExternalRefused, 0},
		{"process table denied", 5173, func(f *fakeExternal) { f.rowsResult = Denied }, ExternalDenied, 0},
		{"process table limited", 5173, func(f *fakeExternal) { f.rowsResult = Limited }, ExternalLimited, 0},
		{"user process denied", 5173, func(f *fakeExternal) { f.listenErr[4000] = Denied }, ExternalLimited, 1},
		{"user process limited", 5173, func(f *fakeExternal) { f.listenErr[testPID] = Limited }, ExternalLimited, 1},
		{"user process failed", 5173, func(f *fakeExternal) { f.listenErr[4000] = Failed }, ExternalLimited, 1},
		{"incompatible", 5173, func(f *fakeExternal) { f.listenErr[4000] = Incompatible }, ExternalIncompatible, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := serverFake()
			f.live[4000] = fakeGeneration{version: 3, unique: 6000, uid: testUID, start: testStart}
			tc.setup(f)
			owners, r := control(f).ListenerOwners(context.Background(), tc.port)
			if r != tc.want || len(owners) != tc.owners {
				t.Fatalf("owners = %d, %v, want %d, %v", len(owners), r, tc.owners, tc.want)
			}
		})
	}
}

func TestExternalCancellationAndSerialization(t *testing.T) {
	f := serverFake()
	c := control(f)
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, r := c.Inspect(canceled, testPID); r != ExternalCanceled {
		t.Fatalf("inspect = %v", r)
	}
	if r := c.Signal(canceled, serverIdentity(), ExternalTerminate); r != ExternalCanceled {
		t.Fatalf("signal = %v", r)
	}
	if _, r := c.ListenerOwners(canceled, 5173); r != ExternalCanceled {
		t.Fatalf("owners = %v", r)
	}
	if r := c.Check(canceled, serverIdentity()); r != ExternalCanceled {
		t.Fatalf("check = %v", r)
	}
	if f.uniqueReads != 0 || len(f.sent) != 0 {
		t.Fatal("a canceled call reached the native layer")
	}

	// A second call waits for the first and gives up with its context.
	c.slot <- struct{}{}
	waiting, stop := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer stop()
	if r := c.Signal(waiting, serverIdentity(), ExternalTerminate); r != ExternalCanceled || len(f.sent) != 0 {
		t.Fatalf("blocked signal = %v", r)
	}
	<-c.slot

	// Cancellation between dependent reads ends the inspection.
	during, cancelDuring := context.WithCancel(context.Background())
	f.afterRead = func(step string) {
		if step == "cwd" {
			cancelDuring()
		}
	}
	if _, r := c.Inspect(during, testPID); r != ExternalCanceled {
		t.Fatalf("inspect during = %v", r)
	}
	// The slot was released on every path.
	if r := c.Check(context.Background(), serverIdentity()); r != ExternalOK {
		t.Fatalf("check after = %v", r)
	}
}

func TestExternalSignalReconciliationKeepsCancellation(t *testing.T) {
	// The kernel answers "no such process generation" and the caller's
	// context ends at the same time: no further read, and the answer is
	// Canceled, not Failed, Gone or Replaced.
	for _, name := range []string{"stale answer", "exit", "exec"} {
		t.Run(name, func(t *testing.T) {
			f := serverFake()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			reads := -1
			f.onSignal = func() {
				switch name {
				case "stale answer":
					f.signalErr = Gone
				case "exit":
					delete(f.live, testPID)
				case "exec":
					g := f.live[testPID]
					g.version++
					f.live[testPID] = g
				}
				cancel()
				reads = f.uniqueReads
			}
			if r := control(f).Signal(ctx, serverIdentity(), ExternalTerminate); r != ExternalCanceled {
				t.Fatalf("signal = %v", r)
			}
			if f.uniqueReads != reads || len(f.sent) != 0 {
				t.Fatalf("reads after the kernel answer: %d", f.uniqueReads-reads)
			}
		})
	}
}

func TestExternalCancellationInsideNativeLoops(t *testing.T) {
	cases := []struct {
		name string
		step string
		run  func(context.Context, *externalControl) ExternalResult
	}{
		{"owners table", "processes", func(ctx context.Context, c *externalControl) ExternalResult {
			_, r := c.ListenerOwners(ctx, 5173)
			return r
		}},
		{"owners listeners", "listeners", func(ctx context.Context, c *externalControl) ExternalResult {
			_, r := c.ListenerOwners(ctx, 5173)
			return r
		}},
		{"inspect listeners", "listeners", func(ctx context.Context, c *externalControl) ExternalResult {
			_, r := c.Inspect(ctx, testPID)
			return r
		}},
		{"inspect census", "processes", func(ctx context.Context, c *externalControl) ExternalResult {
			_, r := c.Inspect(ctx, testPID)
			return r
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := serverFake()
			f.live[4000] = fakeGeneration{version: 3, unique: 6000, uid: testUID, start: testStart}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			reads := -1
			f.midRead = func(step string) {
				if step == tc.step && reads < 0 {
					cancel()
					reads = f.uniqueReads
				}
			}
			calls := 0
			f.afterRead = func(step string) {
				if step == "listeners" {
					calls++
				}
			}
			if r := tc.run(ctx, control(f)); r != ExternalCanceled {
				t.Fatalf("result = %v", r)
			}
			// Nothing reads after the interrupted call: no further
			// process's listeners and no closing identity capture.
			if f.uniqueReads != reads {
				t.Fatalf("identity reads after cancellation: %d", f.uniqueReads-reads)
			}
			if tc.step == "listeners" && calls != 1 {
				t.Fatalf("listener reads %d", calls)
			}
		})
	}
}

func TestExternalResultCodes(t *testing.T) {
	seen := map[string]bool{}
	for r := ExternalOK; r <= ExternalRefused; r++ {
		code := r.String()
		if code == "unknown" || seen[code] {
			t.Fatalf("result %d code %q", r, code)
		}
		seen[code] = true
	}
	if resultOf(Denied) == ExternalGone || resultOf(Incompatible) == ExternalGone || resultOf(Limited) == ExternalGone || resultOf(Failed) == ExternalGone {
		t.Fatal("a non-absence outcome maps to gone")
	}
}
