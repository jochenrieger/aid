//go:build unix

package control

import (
	"errors"
	"io"
	"net"
	"os"
	"reflect"
	"syscall"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/platform"
)

// A synthetic process table: every kernel read and the one signal of a
// session owner are injected. Nothing of the host is read or signalled.
type fakeProcess struct {
	sid   int
	uid   int64
	start time.Time
	// unreadable makes the identity read fail without saying "gone".
	unreadable bool
	// zombie is an ended, unreaped process: listed, without a session.
	zombie bool
}

type fakeKernel struct {
	table   map[int]*fakeProcess
	outcome platform.Outcome
	// onList runs after each process list was taken.
	onList func(k *fakeKernel, pass int)
	passes int
	proofs int
	kills  []string
	// sidError overrides the session read of one process.
	sidError map[int]error
}

const (
	anchorPID = 700
	ownUID    = 501
)

var anchorStart = time.Unix(1700000200, 0)

func newFakeKernel() *fakeKernel {
	return &fakeKernel{outcome: platform.Found, sidError: map[int]error{}, table: map[int]*fakeProcess{
		anchorPID: {sid: anchorPID, uid: ownUID, start: anchorStart},
		701:       {sid: anchorPID, uid: ownUID, start: time.Unix(1700000201, 0)},
		702:       {sid: anchorPID, uid: ownUID, start: time.Unix(1700000202, 0)},
		// Not this session's: another session of the same user.
		800: {sid: 800, uid: ownUID, start: time.Unix(1700000100, 0)},
		801: {sid: 800, uid: ownUID, start: time.Unix(1700000101, 0)},
	}}
}

func (k *fakeKernel) native() sessionNative {
	return sessionNative{
		uid: ownUID,
		pids: func() ([]int, platform.Outcome) {
			pids := []int{}
			for pid := range k.table {
				pids = append(pids, pid)
			}
			k.passes++
			if k.onList != nil {
				k.onList(k, k.passes)
			}
			return pids, k.outcome
		},
		sidOf: func(pid int) (int, error) {
			if err := k.sidError[pid]; err != nil {
				return 0, err
			}
			if process := k.table[pid]; process != nil && !process.zombie {
				return process.sid, nil
			}
			return 0, syscall.ESRCH
		},
		identity: func(pid int) (platform.RawIdentity, platform.Outcome) {
			process := k.table[pid]
			switch {
			case process == nil:
				return platform.RawIdentity{}, platform.Gone
			case process.unreadable:
				return platform.RawIdentity{}, platform.Denied
			}
			return platform.RawIdentity{UID: process.uid, Start: process.start}, platform.Found
		},
		zombie: func(pid int) (int64, time.Time, bool) {
			k.proofs++
			if process := k.table[pid]; process != nil && process.zombie && !process.unreadable {
				return process.uid, process.start, true
			}
			return 0, time.Time{}, false
		},
		kill: func(pid int, sig syscall.Signal) error {
			k.kills = append(k.kills, itoa(pid)+":"+sig.String())
			return nil
		},
	}
}

func (k *fakeKernel) owner() *sessionOwner {
	return &sessionOwner{native: k.native(), sid: anchorPID, start: anchorStart, sent: map[int]sentSignal{}}
}

func sortedKills(k *fakeKernel) []string {
	out := append([]string{}, k.kills...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

func TestSessionSignalsOnlyVerifiedMembersAndNeverTheAnchor(t *testing.T) {
	k := newFakeKernel()
	owner := k.owner()
	if err := owner.signal(syscall.SIGTERM); err != nil {
		t.Fatalf("signal: %v", err)
	}
	// Every member but the anchor, nothing of another session, and no
	// signal to a group or session as a whole.
	if got := sortedKills(k); !reflect.DeepEqual(got, []string{"701:terminated", "702:terminated"}) {
		t.Fatalf("signalled %v", got)
	}
	// Each signal once per member; a member that appears later gets it too.
	k.table[703] = &fakeProcess{sid: anchorPID, uid: ownUID, start: time.Unix(1700000203, 0)}
	if err := owner.signal(syscall.SIGTERM); err != nil || len(k.kills) != 3 || k.kills[2] != "703:terminated" {
		t.Fatalf("second round: %v %v", err, k.kills)
	}
	if err := owner.signal(syscall.SIGKILL); err != nil || len(k.kills) != 6 {
		t.Fatalf("kill round: %v %v", err, k.kills)
	}
	if err := owner.signal(syscall.SIGKILL); err != nil || len(k.kills) != 6 {
		t.Fatalf("repeated kill: %v %v", err, k.kills)
	}
	// A process ID that was reused inside the session is a new process.
	k.table[701].start = time.Unix(1700000900, 0)
	if err := owner.signal(syscall.SIGKILL); err != nil || len(k.kills) != 7 || k.kills[6] != "701:killed" {
		t.Fatalf("reused member: %v %v", err, k.kills)
	}
}

func TestSessionMemberThatCannotBeVerifiedIsNotSignalled(t *testing.T) {
	for name, spoil := range map[string]func(k *fakeKernel){
		"another user":           func(k *fakeKernel) { k.table[702].uid = 0 },
		"an unreadable identity": func(k *fakeKernel) { k.table[702].unreadable = true },
		"no start identity":      func(k *fakeKernel) { k.table[702].start = time.Time{} },
	} {
		k := newFakeKernel()
		spoil(k)
		if err := k.owner().signal(syscall.SIGKILL); !errors.Is(err, errUnverified) || !reflect.DeepEqual(k.kills, []string{"701:killed"}) {
			t.Fatalf("%s: %v %v", name, err, k.kills)
		}
	}
	// A member that left the session between the walk and the signal is
	// not this run's any more.
	k := newFakeKernel()
	native := k.native()
	walk := native.sidOf
	native.sidOf = func(pid int) (int, error) {
		if pid == 702 && k.passes > 0 && len(k.kills) > 0 {
			return 702, nil
		}
		return walk(pid)
	}
	owner := &sessionOwner{native: native, sid: anchorPID, start: anchorStart, sent: map[int]sentSignal{}}
	if err := owner.signal(syscall.SIGTERM); err != nil || !reflect.DeepEqual(k.kills, []string{"701:terminated"}) {
		t.Fatalf("departed member: %v %v", err, k.kills)
	}
}

func TestNothingIsSignalledUnlessTheAnchorHoldsTheSession(t *testing.T) {
	for name, spoil := range map[string]func(k *fakeKernel, o *sessionOwner){
		"the anchor is gone":                   func(k *fakeKernel, _ *sessionOwner) { delete(k.table, anchorPID) },
		"the anchor's number names another":    func(k *fakeKernel, _ *sessionOwner) { k.table[anchorPID].start = time.Unix(1700009999, 0) },
		"the anchor belongs to another user":   func(k *fakeKernel, _ *sessionOwner) { k.table[anchorPID].uid = 0 },
		"the anchor no longer leads a session": func(k *fakeKernel, _ *sessionOwner) { k.table[anchorPID].sid = 1 },
		"the anchor's start was never read":    func(_ *fakeKernel, o *sessionOwner) { o.start = time.Time{} },
		"the process list is incomplete":       func(k *fakeKernel, _ *sessionOwner) { k.outcome = platform.Limited },
		"the process list cannot be read":      func(k *fakeKernel, _ *sessionOwner) { k.outcome = platform.Failed },
		"a session cannot be read":             func(k *fakeKernel, _ *sessionOwner) { k.sidError[801] = syscall.EPERM },
	} {
		k := newFakeKernel()
		owner := k.owner()
		spoil(k, owner)
		if err := owner.signal(syscall.SIGKILL); !errors.Is(err, errUnverified) || len(k.kills) != 0 {
			t.Fatalf("%s: %v %v", name, err, k.kills)
		}
		if bound, known := owner.listens("IPv4", "127.0.0.1", 39160); bound || known {
			t.Fatalf("%s: a listener was attributed", name)
		}
	}
}

func TestSessionWalkNeverTakesAnUnknownMembershipForAnEmptyOne(t *testing.T) {
	// A member forks and exits between the list and its session read: the
	// first walk sees neither. The repeated walk finds the child.
	k := newFakeKernel()
	delete(k.table, 702)
	k.onList = func(k *fakeKernel, pass int) {
		if pass == 1 {
			delete(k.table, 701)
			k.table[710] = &fakeProcess{sid: anchorPID, uid: ownUID, start: time.Unix(1700000210, 0)}
		}
	}
	native := k.native()
	listed := native.pids
	native.pids = func() ([]int, platform.Outcome) {
		// The first list still holds the member that is about to vanish.
		pids, outcome := listed()
		if k.passes == 1 {
			pids = append(pids, 701)
		}
		return pids, outcome
	}
	if members, known := native.members(anchorPID); !known || !reflect.DeepEqual(members, []int{anchorPID, 710}) {
		t.Fatalf("members: %v %v", members, known)
	}
	// The repeated walk meets a vanished process too, and its child comes
	// too late for both lists. The members that were found are certain;
	// that there are no others is not.
	churning := func() *fakeKernel {
		k := newFakeKernel()
		k.onList = func(k *fakeKernel, pass int) {
			switch pass {
			case 1:
				delete(k.table, 701)
				k.table[710] = &fakeProcess{sid: anchorPID, uid: ownUID, start: time.Unix(1700000210, 0)}
			case 2:
				delete(k.table, 710)
				k.table[711] = &fakeProcess{sid: anchorPID, uid: ownUID, start: time.Unix(1700000211, 0)}
			}
		}
		return k
	}
	if members, known := churning().native().members(anchorPID); known || !reflect.DeepEqual(members, []int{anchorPID, 702}) {
		t.Fatalf("members after two vanished walks: %v %v", members, known)
	}
	// The found member is signalled, and the result is not a complete one.
	k = churning()
	if err := k.owner().signal(syscall.SIGTERM); !errors.Is(err, errUnverified) || !reflect.DeepEqual(k.kills, []string{"702:terminated"}) {
		t.Fatalf("signal on a partial membership: %v %v", err, k.kills)
	}
	// Absence after the anchor: the recorded anchor gone and nobody left.
	gone := newFakeKernel()
	delete(gone.table, anchorPID)
	absent := func(k *fakeKernel) (bool, bool) {
		return systemSessions{peers: identityOnly{k}, native: k.native()}.SessionAbsent(anchorPID, anchorStart.UnixNano())
	}
	if isAbsent, known := absent(gone); isAbsent || !known {
		t.Fatalf("members outlived the anchor: %v %v", isAbsent, known)
	}
	delete(gone.table, 701)
	delete(gone.table, 702)
	if isAbsent, known := absent(gone); !isAbsent || !known {
		t.Fatalf("an empty session: %v %v", isAbsent, known)
	}
	gone.outcome = platform.Limited
	if isAbsent, known := absent(gone); isAbsent || known {
		t.Fatalf("an incomplete list: %v %v", isAbsent, known)
	}
	if isAbsent, _ := absent(newFakeKernel()); isAbsent {
		t.Fatal("a live anchor counted as absent")
	}
}

// An unrelated zombie stays in the process list without a session on every
// walk. Proven twice as the same ended process it does not keep a session's
// membership unknown for ever; anything short of that proof still does.
func TestSessionWalkPassesOnlyAProvenPersistentZombie(t *testing.T) {
	const zombiePID = 900
	withZombie := func() *fakeKernel {
		k := newFakeKernel()
		k.table[zombiePID] = &fakeProcess{sid: 900, uid: 0, start: time.Unix(1700000050, 0), zombie: true}
		return k
	}
	k := withZombie()
	if members, known := k.native().members(anchorPID); !known || !reflect.DeepEqual(members, []int{anchorPID, 701, 702}) || k.passes != 2 || k.proofs != 2 {
		t.Fatalf("members beside a zombie: %v %v after %d walks and %d proofs", members, known, k.passes, k.proofs)
	}
	k = withZombie()
	if err := k.owner().signal(syscall.SIGTERM); err != nil || !reflect.DeepEqual(sortedKills(k), []string{"701:terminated", "702:terminated"}) {
		t.Fatalf("signal beside a zombie: %v %v", err, k.kills)
	}
	// A zombie inside the session is no member and is never signalled.
	k = withZombie()
	k.table[702].zombie = true
	if members, known := k.native().members(anchorPID); !known || !reflect.DeepEqual(members, []int{anchorPID, 701}) {
		t.Fatalf("a zombie counted as a member: %v %v", members, known)
	}
	// With the anchor gone and only zombies left, the session is empty.
	k = withZombie()
	delete(k.table, anchorPID)
	delete(k.table, 701)
	delete(k.table, 702)
	if absent, known := (systemSessions{peers: identityOnly{k}, native: k.native()}).SessionAbsent(anchorPID, anchorStart.UnixNano()); !absent || !known {
		t.Fatalf("an empty session beside a zombie: %v %v", absent, known)
	}
	onSecondList := func(change func(k *fakeKernel)) *fakeKernel {
		k := withZombie()
		k.onList = func(k *fakeKernel, pass int) {
			if pass == 2 {
				change(k)
			}
		}
		return k
	}
	for name, k := range map[string]*fakeKernel{
		"no proof is available": func() *fakeKernel {
			k := withZombie()
			k.table[zombiePID].unreadable = true
			return k
		}(),
		"a zombie without a start identity": func() *fakeKernel {
			k := withZombie()
			k.table[zombiePID].start = time.Time{}
			return k
		}(),
		"a process that is gone on both walks but no zombie": func() *fakeKernel {
			k := newFakeKernel()
			k.sidError[801] = syscall.ESRCH
			return k
		}(),
		"a process that only ended after the second list": onSecondList(func(k *fakeKernel) { k.table[801].zombie = true }),
		"a process that vanished after the second list":   onSecondList(func(k *fakeKernel) { delete(k.table, 801) }),
		"a zombie whose number names another zombie":      onSecondList(func(k *fakeKernel) { k.table[zombiePID].start = time.Unix(1700000999, 0) }),
		"a zombie of another user under the same number":  onSecondList(func(k *fakeKernel) { k.table[zombiePID].uid = ownUID }),
		"a zombie that cannot be proven again":            onSecondList(func(k *fakeKernel) { k.table[zombiePID].unreadable = true }),
		"a zombie that was reaped and its number reused": onSecondList(func(k *fakeKernel) {
			k.table[zombiePID].zombie = false
			k.sidError[zombiePID] = syscall.ESRCH
		}),
		"a session that cannot be read": onSecondList(func(k *fakeKernel) { k.sidError[801] = syscall.EPERM }),
	} {
		native := k.native()
		if name == "no proof is available" {
			native.zombie = nil
		}
		members, known := native.members(anchorPID)
		if known || k.passes != 2 {
			t.Fatalf("%s: complete membership %v after %d walks", name, members, k.passes)
		}
	}
	// The vanished member of the review case beside the zombie: its late
	// child is in neither list, and the membership stays unknown.
	k = withZombie()
	k.onList = func(k *fakeKernel, pass int) {
		switch pass {
		case 1:
			delete(k.table, 701)
			k.table[710] = &fakeProcess{sid: anchorPID, uid: ownUID, start: time.Unix(1700000210, 0)}
		case 2:
			delete(k.table, 710)
			k.table[711] = &fakeProcess{sid: anchorPID, uid: ownUID, start: time.Unix(1700000211, 0)}
		}
	}
	if members, known := k.native().members(anchorPID); known {
		t.Fatalf("complete membership %v despite an unseen member", members)
	}
}

// identityOnly serves the identity read of the fake table as a peer
// inspector.
type identityOnly struct{ k *fakeKernel }

func (i identityOnly) PeerPID(*net.UnixConn) (int, platform.Outcome) { return 0, platform.Failed }
func (i identityOnly) Identity(pid int) (platform.RawIdentity, platform.Outcome) {
	return i.k.native().identity(pid)
}
func (i identityOnly) Executable(int) ([]byte, platform.Outcome) { return nil, platform.Failed }

func TestAnchorStatusSeparatesCommandExitFromSessionEnd(t *testing.T) {
	follow := func(lines string) *systemSession {
		c := &systemSession{commandExited: make(chan struct{}), drained: make(chan struct{}), done: make(chan struct{})}
		reader, writer, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		go c.read(reader)
		io.WriteString(writer, lines)
		// The pipe stays open: the anchor is still there.
		t.Cleanup(func() { writer.Close() })
		return c
	}
	closed := func(channel <-chan struct{}) bool {
		select {
		case <-channel:
			return true
		case <-time.After(200 * time.Millisecond):
			return false
		}
	}
	// The command failed and its children live on: exited, not done.
	running := follow(anchorSpawned + "\n" + anchorExited + "\n")
	if !closed(running.CommandExited()) {
		t.Fatal("the command's exit was not reported")
	}
	select {
	case <-running.Done():
		t.Fatal("a live anchor counted as ended")
	default:
	}
	if running.Clean() {
		t.Fatal("a session with survivors counted as clean")
	}
	// An anchor that vanishes without a word: the command is not running
	// under it any more, and nothing was proven empty.
	lost := &systemSession{commandExited: make(chan struct{}), drained: make(chan struct{}), done: make(chan struct{})}
	reader, writer, _ := os.Pipe()
	go lost.read(reader)
	io.WriteString(writer, anchorSpawned+"\n")
	writer.Close()
	if !closed(lost.CommandExited()) || !closed(lost.drained) {
		t.Fatal("a lost anchor left the command running on record")
	}
	lost.mu.Lock()
	lost.reaped, lost.exitedOK = true, true
	lost.mu.Unlock()
	if lost.Clean() {
		t.Fatal("a lost anchor counted as a clean end")
	}
	// Reaped after its own report of an empty session: clean.
	ended := &systemSession{commandExited: make(chan struct{}), drained: make(chan struct{}), done: make(chan struct{})}
	reader, writer, _ = os.Pipe()
	go ended.read(reader)
	io.WriteString(writer, anchorSpawned+"\n"+anchorExited+"\n"+anchorDone+"\n")
	writer.Close()
	<-ended.drained
	ended.mu.Lock()
	ended.reaped, ended.exitedOK = true, true
	ended.mu.Unlock()
	if !ended.Clean() {
		t.Fatal("a reported empty session did not count as clean")
	}
}
