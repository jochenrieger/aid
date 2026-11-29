//go:build unix

package control

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"sort"
	"sync"
	"syscall"
	"time"

	"github.com/jochenrieger/aid/internal/platform"
)

var (
	errExited     = errors.New("child-exited")
	errUnverified = errors.New("child-identity-unverified")
)

// launch is one direct exec: no shell, a fixed argument vector and a
// controlled environment. Standard output and error are discarded: the
// pilot keeps no output of a managed server, bounded or otherwise.
type launch struct {
	Path string
	Args []string // without the program name
	Env  []string
	Dir  string
}

// child is an owned process: the leader of a process group this supervisor
// created in the current epoch.
type child interface {
	PID() int
	// Start is the native start identity read right after the spawn, or zero.
	Start() time.Time
	Exited() <-chan struct{}
	// Success reports a zero exit status. Only meaningful after Exited.
	Success() bool
	// Signal sends to the owned process group after confirming, under the
	// same lock that reaps the leader, that the leader still exists with the
	// recorded identity and still leads its group. It never signals after
	// the leader was reaped.
	Signal(sig syscall.Signal) error
	// Listens reports whether a member of the owned group holds a listening
	// TCP socket bound to exactly this address and port. It is the native
	// evidence that ties an answering endpoint to this run; known is false
	// when that evidence cannot be read completely.
	Listens(family, address string, port int) (bound, known bool)
	// GroupGone reports whether no process remains in the group. Before the
	// leader exited the answer is "not gone"; known is false when the probe
	// itself failed.
	GroupGone() (gone, known bool)
}

// processes creates owned children and answers the one question the
// operator's reconciliation needs about a recorded group.
type processes interface {
	Spawn(l launch) (child, error)
	// GroupAbsent reports whether no process group with this ID exists.
	GroupAbsent(pgid int) (absent, known bool)
	// ProcessAbsent reports whether the process recorded with this ID and
	// native start no longer exists. A record without a start can only be
	// absent when no process has the ID at all.
	ProcessAbsent(pid int, start int64) (absent, known bool)
}

type systemProcesses struct {
	peers    platform.PeerInspector
	services platform.ServiceInspector
	uid      int
}

func (p systemProcesses) Spawn(l launch) (child, error) {
	// Both directions go to the null device. It is the child's own
	// descriptor, so a supervisor that ends unexpectedly neither breaks the
	// server's output nor leaves a file that grows.
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	defer null.Close()
	process, err := os.StartProcess(l.Path, append([]string{l.Path}, l.Args...), &os.ProcAttr{
		Dir: l.Dir, Env: l.Env, Files: []*os.File{null, null, null},
		Sys: &syscall.SysProcAttr{Setpgid: true},
	})
	if err != nil {
		return nil, err
	}
	c := &systemChild{pid: process.Pid, peers: p.peers, services: p.services, uid: p.uid, exited: make(chan struct{})}
	// The leader is reaped only by this child's own loop, so its process ID
	// cannot be reused while a signal is being decided.
	process.Release()
	if identity, outcome := p.peers.Identity(c.pid); outcome == platform.Found && identity.UID == int64(p.uid) {
		c.start = identity.Start
	}
	go c.watch()
	return c, nil
}

func (systemProcesses) GroupAbsent(pgid int) (absent, known bool) { return groupAbsent(pgid) }

func (p systemProcesses) ProcessAbsent(pid int, start int64) (absent, known bool) {
	if pid <= 1 {
		return false, false
	}
	switch identity, outcome := p.peers.Identity(pid); {
	case outcome == platform.Gone:
		return true, true
	case outcome != platform.Found:
		return false, false
	case start <= 0 || identity.Start.IsZero():
		// The record holds no usable start identity (it was never read, or
		// an older record stored a placeholder), or the current one cannot
		// be read. A process has this number, and nothing shows that it is
		// another one: it counts as the recorded process.
		return false, true
	case identity.Start.UnixNano() != start:
		// A verified start that differs: another process has the number.
		return true, true
	}
	return false, true
}

// startStamp is the recorded form of a native start identity: nanoseconds
// since the epoch, or zero when the identity was never read. The zero time's
// own nanosecond value is never stored.
func startStamp(start time.Time) int64 {
	if start.IsZero() || start.UnixNano() <= 0 {
		return 0
	}
	return start.UnixNano()
}

func groupAbsent(pgid int) (absent, known bool) {
	if pgid <= 1 {
		return false, false
	}
	switch err := syscall.Kill(-pgid, 0); {
	case err == nil, errors.Is(err, syscall.EPERM):
		return false, true
	case errors.Is(err, syscall.ESRCH):
		return true, true
	}
	return false, false
}

type systemChild struct {
	pid      int
	start    time.Time
	peers    platform.PeerInspector
	services platform.ServiceInspector
	uid      int

	mu      sync.Mutex
	reaped  bool
	success bool
	exited  chan struct{}
}

func (c *systemChild) PID() int                { return c.pid }
func (c *systemChild) Start() time.Time        { return c.start }
func (c *systemChild) Exited() <-chan struct{} { return c.exited }
func (c *systemChild) Success() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.success
}

// reap collects the leader without waiting. The caller holds the lock.
func (c *systemChild) reap() {
	if c.reaped {
		return
	}
	var status syscall.WaitStatus
	pid, err := syscall.Wait4(c.pid, &status, syscall.WNOHANG, nil)
	if errors.Is(err, syscall.EINTR) || (err == nil && pid == 0) {
		return
	}
	c.reaped = true
	c.success = err == nil && pid == c.pid && status.Exited() && status.ExitStatus() == 0
	close(c.exited)
}

func (c *systemChild) watch() {
	if c.waitExitEvent() {
		return
	}
	for {
		time.Sleep(100 * time.Millisecond)
		c.mu.Lock()
		c.reap()
		done := c.reaped
		c.mu.Unlock()
		if done {
			return
		}
	}
}

func (c *systemChild) Signal(sig syscall.Signal) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reap()
	if c.reaped {
		return errExited
	}
	// Unreaped, the leader keeps its process ID; the identity read confirms
	// it against the kernel all the same.
	identity, outcome := c.peers.Identity(c.pid)
	if c.start.IsZero() || outcome != platform.Found || !identity.Start.Equal(c.start) || identity.UID != int64(c.uid) {
		return errUnverified
	}
	if group, err := syscall.Getpgid(c.pid); err != nil || group != c.pid {
		return errUnverified
	}
	if err := syscall.Kill(-c.pid, sig); err != nil {
		return errUnverified
	}
	return nil
}

func (c *systemChild) GroupGone() (gone, known bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.reaped {
		return false, true
	}
	return groupAbsent(c.pid)
}

func (c *systemChild) Listens(family, address string, port int) (bound, known bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reap()
	// Only while the leader is unreaped is the group certainly this run's.
	if c.reaped || c.services == nil {
		return false, false
	}
	members, outcome := platform.GroupMembers(c.pid)
	if outcome != platform.Found && outcome != platform.Limited {
		return false, false
	}
	complete := outcome == platform.Found
	for _, pid := range members {
		switch listens, outcome := c.services.ListensOn(pid, family, address, port); {
		case outcome == platform.Found && listens:
			return true, true
		case outcome != platform.Found && outcome != platform.Gone:
			complete = false
		}
	}
	return false, complete
}

// session is an owned anchored session: a helper of this supervisor leads a
// new session and runs the declared command inside it. A package manager may
// move its children to other process groups; they stay in the session. The
// anchor lives until the command and every other member of the session have
// ended, so the session ID stays this run's for as long as anything of it
// exists.
type session interface {
	// PID is the anchor's process ID, which is the session ID.
	PID() int
	// Start is the anchor's native start identity.
	Start() time.Time
	// CommandExited is closed when the command itself has ended, whatever
	// its status and whatever else still runs in the session.
	CommandExited() <-chan struct{}
	// Done is closed when the anchor has ended.
	Done() <-chan struct{}
	// Clean reports, after Done, that the anchor ended because it found the
	// session empty. Anything else leaves the session's fate unknown.
	Clean() bool
	// Signal sends once to every member of the session except the anchor,
	// each after its user, native identity and session were verified while
	// the anchor provably still holds the session ID. errUnverified means
	// that the membership could not be read completely or that a member
	// could not be verified; such a member is not signalled.
	Signal(sig syscall.Signal) error
	// Listens reports whether a member of the session holds a listening TCP
	// socket bound to exactly this address and port.
	Listens(family, address string, port int) (bound, known bool)
}

// sessions creates anchored sessions and answers the reconciliation's
// question about a recorded one.
type sessions interface {
	Anchor(spec anchorSpec) (session, error)
	// SessionAbsent reports whether the recorded anchor is gone and no
	// process remains in the session it led.
	SessionAbsent(sid int, start int64) (absent, known bool)
}

// sessionNative holds the kernel reads and the one write a session owner
// needs. Tests replace every one of them.
type sessionNative struct {
	pids     func() ([]int, platform.Outcome)
	sidOf    func(pid int) (int, error)
	identity func(pid int) (platform.RawIdentity, platform.Outcome)
	// zombie positively proves an ended, unreaped process and names its user
	// and start identity. Without it no process is ever proven dead.
	zombie  func(pid int) (uid int64, start time.Time, proven bool)
	kill    func(pid int, sig syscall.Signal) error
	listens func(pid int, family, address string, port int) (bool, platform.Outcome)
	uid     int
}

// members lists the processes whose session is sid. The process list is one
// bounded read; the session of each ID is asked afterwards. A process that
// vanished in between may have left a child the list does not hold, so the
// walk is then repeated once and both results are joined. known is false
// when a list was incomplete, a session could not be read, or the repeated
// walk met a vanished process as well: an unknown membership is never an
// empty one. Only in the last case are the members that were found returned
// with it. They are certain; that there are no others is not.
//
// A zombie stays in the process list and has no session to read, on every
// walk until its parent reaps it. The first walk treats it as any vanished
// process, and records it when the kernel positively shows a zombie. The
// repeated walk passes over it only when the kernel still shows the same
// zombie: it had ended before the second list was taken, so whatever it
// left behind is in that list. A zombie is not a member: nothing of it runs.
func (n sessionNative) members(sid int) (members []int, known bool) {
	if sid <= 1 {
		return nil, false
	}
	found := map[int]bool{}
	dead := map[int]deadProcess{}
	for pass := 0; pass < 2 && !known; pass++ {
		pids, outcome := n.pids()
		if outcome != platform.Found {
			return nil, false
		}
		known = true
		for _, pid := range pids {
			switch got, err := n.sidOf(pid); {
			case err == nil:
				if got == sid {
					found[pid] = true
				}
			case errors.Is(err, syscall.ESRCH):
				now, proven := n.zombieOf(pid)
				if earlier, recorded := dead[pid]; pass > 0 && recorded && proven && now.uid == earlier.uid && now.start.Equal(earlier.start) {
					continue
				}
				known = false
				if pass == 0 && proven {
					dead[pid] = now
				}
			default:
				return nil, false
			}
		}
	}
	for pid := range found {
		members = append(members, pid)
	}
	sort.Ints(members)
	return members, known
}

// deadProcess is the identity of a positively proven zombie.
type deadProcess struct {
	uid   int64
	start time.Time
}

// zombieOf is the native proof with its own conditions repeated: without a
// read, a proof or a start identity nothing is a zombie.
func (n sessionNative) zombieOf(pid int) (deadProcess, bool) {
	if n.zombie == nil {
		return deadProcess{}, false
	}
	uid, start, proven := n.zombie(pid)
	if !proven || start.IsZero() {
		return deadProcess{}, false
	}
	return deadProcess{uid: uid, start: start}, true
}

type sentSignal struct {
	start time.Time
	sig   syscall.Signal
}

// sessionOwner signals and inspects the members of one owned session.
type sessionOwner struct {
	native sessionNative
	sid    int
	start  time.Time
	sent   map[int]sentSignal
}

// held reports whether the anchor still provably holds the session ID: the
// same process, of this user, still leading its session. Only then are the
// session's members certainly this run's.
func (o *sessionOwner) held() bool {
	anchor, outcome := o.native.identity(o.sid)
	if o.start.IsZero() || outcome != platform.Found || !anchor.Start.Equal(o.start) || anchor.UID != int64(o.native.uid) {
		return false
	}
	leader, err := o.native.sidOf(o.sid)
	return err == nil && leader == o.sid
}

// signal sends sig to every verified member except the anchor. A member gets
// each signal once, and nothing after a kill. There is no signal to a
// session or group as a whole: a process ID is signalled only after its own
// identity, user and session were read.
func (o *sessionOwner) signal(sig syscall.Signal) error {
	if !o.held() {
		return errUnverified
	}
	// Members that were found are signalled also when others may exist;
	// the result then says that not all of them were reached.
	members, verified := o.native.members(o.sid)
	for _, pid := range members {
		if pid == o.sid || pid <= 1 || pid == os.Getpid() {
			continue
		}
		identity, outcome := o.native.identity(pid)
		if outcome == platform.Gone {
			continue
		}
		if outcome != platform.Found || identity.Start.IsZero() || identity.UID != int64(o.native.uid) {
			verified = false
			continue
		}
		if earlier, ok := o.sent[pid]; ok && earlier.start.Equal(identity.Start) && (earlier.sig == sig || earlier.sig == syscall.SIGKILL) {
			continue
		}
		// Read again right before the signal: a process that left the
		// session meanwhile is not this run's any more.
		if current, err := o.native.sidOf(pid); err != nil || current != o.sid {
			continue
		}
		if err := o.native.kill(pid, sig); err != nil {
			if !errors.Is(err, syscall.ESRCH) {
				verified = false
			}
			continue
		}
		o.sent[pid] = sentSignal{start: identity.Start, sig: sig}
	}
	if !verified {
		return errUnverified
	}
	return nil
}

func (o *sessionOwner) listenPass() func(string, string, int) (bool, bool) {
	if o.native.listens == nil || !o.held() {
		return func(string, string, int) (bool, bool) { return false, false }
	}
	members, complete := o.native.members(o.sid)
	return func(family, address string, port int) (bool, bool) {
		return o.listensAmong(members, complete, family, address, port)
	}
}

func (o *sessionOwner) listens(family, address string, port int) (bound, known bool) {
	return o.listenPass()(family, address, port)
}

func (o *sessionOwner) listensAmong(members []int, complete bool, family, address string, port int) (bound, known bool) {
	for _, pid := range members {
		if pid == o.sid {
			continue
		}
		// The cached census supplies candidates only. Bracket attribution
		// with membership reads so a reused PID cannot supply readiness.
		if sid, err := o.native.sidOf(pid); err != nil || sid != o.sid {
			complete = false
			continue
		}
		switch listens, outcome := o.native.listens(pid, family, address, port); {
		case outcome == platform.Found && listens:
			if sid, err := o.native.sidOf(pid); err == nil && sid == o.sid {
				return true, true
			}
			complete = false
		case outcome != platform.Found && outcome != platform.Gone:
			complete = false
		}
	}
	return false, complete
}

type systemSessions struct {
	peers      platform.PeerInspector
	native     sessionNative
	executable string
}

func systemSessionNative(peers platform.PeerInspector, services platform.ServiceInspector, uid int) sessionNative {
	native := sessionNative{pids: platform.AllPIDs, sidOf: platform.SessionOf, identity: peers.Identity, zombie: platform.ZombieOf, kill: syscall.Kill, uid: uid}
	if services != nil {
		native.listens = services.ListensOn
	}
	return native
}

// Anchor starts this executable as the anchor of a new session and hands it
// the command through a private pipe. The anchor's identity is verified
// before it learns the command: an anchor that cannot be verified is told
// nothing, so it executes nothing and ends.
func (p systemSessions) Anchor(spec anchorSpec) (session, error) {
	payload, err := json.Marshal(spec)
	if err != nil || len(payload) > maxAnchorSpec {
		return nil, errors.New("anchor-spec-invalid")
	}
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	defer null.Close()
	specRead, specWrite, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	statusRead, statusWrite, err := os.Pipe()
	if err != nil {
		specRead.Close()
		specWrite.Close()
		return nil, err
	}
	// The anchor inherits nothing ambient: an empty environment, the two
	// pipes and the null device.
	process, err := os.StartProcess(p.executable, []string{p.executable, AnchorCommand}, &os.ProcAttr{
		Dir: "/", Env: []string{}, Files: []*os.File{specRead, null, null, statusWrite},
		Sys: &syscall.SysProcAttr{Setsid: true},
	})
	specRead.Close()
	statusWrite.Close()
	if err != nil {
		specWrite.Close()
		statusRead.Close()
		return nil, err
	}
	c := &systemSession{pid: process.Pid, owner: sessionOwner{native: p.native, sid: process.Pid, sent: map[int]sentSignal{}},
		commandExited: make(chan struct{}), drained: make(chan struct{}), done: make(chan struct{})}
	// The anchor is reaped only by this session's own loop.
	process.Release()
	if identity, outcome := p.peers.Identity(c.pid); outcome == platform.Found && identity.UID == int64(p.native.uid) {
		c.owner.start = identity.Start
	}
	go c.read(statusRead)
	go c.watch()
	// Without the complete line the anchor executes nothing and ends.
	withdrawn := func(reason string) (session, error) {
		specWrite.Close()
		select {
		case <-c.done:
		case <-time.After(5 * time.Second):
		}
		return nil, errors.New(reason)
	}
	if !c.owner.held() {
		return withdrawn("anchor-unverified")
	}
	if err = specWrite.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return withdrawn("anchor-spec-undelivered")
	}
	if _, err = specWrite.Write(payload); err != nil {
		return withdrawn("anchor-spec-undelivered")
	}
	// The newline completes the line. Once it is written the command may
	// run, so from here on the session is always returned to its owner.
	if n, _ := specWrite.Write([]byte{'\n'}); n == 0 {
		return withdrawn("anchor-spec-undelivered")
	}
	specWrite.Close()
	return c, nil
}

func (p systemSessions) SessionAbsent(sid int, start int64) (absent, known bool) {
	if sid <= 1 {
		return false, false
	}
	if absent, known = (systemProcesses{peers: p.peers}).ProcessAbsent(sid, start); !absent || !known {
		return false, known
	}
	members, known := p.native.members(sid)
	return known && len(members) == 0, known
}

type systemSession struct {
	pid   int
	owner sessionOwner

	mu       sync.Mutex
	reaped   bool
	exitedOK bool
	reported bool // the anchor said that its session is empty

	once          sync.Once
	commandExited chan struct{}
	drained       chan struct{}
	done          chan struct{}
}

func (c *systemSession) PID() int                       { return c.pid }
func (c *systemSession) Start() time.Time               { return c.owner.start }
func (c *systemSession) CommandExited() <-chan struct{} { return c.commandExited }
func (c *systemSession) Done() <-chan struct{}          { return c.done }
func (c *systemSession) Clean() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reaped && c.exitedOK && c.reported
}

// read follows the anchor's status lines to their end. The command's exit
// and the session's completion are separate events; a pipe that closes
// without the first still means that the command is not running under this
// anchor any more.
func (c *systemSession) read(status io.ReadCloser) {
	defer close(c.drained)
	defer status.Close()
	defer c.once.Do(func() { close(c.commandExited) })
	scanner := bufio.NewScanner(io.LimitReader(status, maxAnchorStatus))
	for scanner.Scan() {
		switch scanner.Text() {
		case anchorExited, anchorFailed:
			c.once.Do(func() { close(c.commandExited) })
		case anchorDone:
			c.mu.Lock()
			c.reported = true
			c.mu.Unlock()
		}
	}
}

// watch reaps the anchor after its status pipe closed, which only the
// anchor's end does: nothing it starts inherits that descriptor.
func (c *systemSession) watch() {
	<-c.drained
	for {
		c.mu.Lock()
		var status syscall.WaitStatus
		pid, err := syscall.Wait4(c.pid, &status, syscall.WNOHANG, nil)
		if !errors.Is(err, syscall.EINTR) && !(err == nil && pid == 0) {
			c.reaped = true
			c.exitedOK = err == nil && pid == c.pid && status.Exited() && status.ExitStatus() == 0
			close(c.done)
		}
		done := c.reaped
		c.mu.Unlock()
		if done {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (c *systemSession) Signal(sig syscall.Signal) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	// Unreaped, the anchor keeps its process ID, and with it the session ID.
	if c.reaped {
		return errExited
	}
	return c.owner.signal(sig)
}

func (c *systemSession) Listens(family, address string, port int) (bound, known bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reaped {
		return false, false
	}
	return c.owner.listens(family, address, port)
}

// withListenerPass keeps the anchor unreaped for one readiness attribution
// and shares its membership census across all endpoints in that pass.
func (c *systemSession) withListenerPass(check func(func(string, string, int) (bool, bool)) bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.reaped && check(c.owner.listenPass())
}
