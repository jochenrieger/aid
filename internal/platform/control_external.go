package platform

import (
	"context"
	"os"
	"sort"
	"time"
)

// ExternalIdentity names one generation of one process exactly. The kernel
// assigns a new Version on every fork and exec and a new Unique on every
// fork, so a reused PID or an exec'd program never equals an earlier
// identity. It is a target identity, not a credential: the native signal
// token built from it never leaves the bridge.
type ExternalIdentity struct {
	PID     int
	UID     int64
	Start   time.Time // kernel start time, microseconds, UTC
	Version int32     // kernel PID version
	Unique  uint64    // kernel 64-bit unique process ID, nonzero
}

// Same reports whether a and b name the same process generation.
func (a ExternalIdentity) Same(b ExternalIdentity) bool {
	return a.PID == b.PID && a.UID == b.UID && a.Start.Equal(b.Start) && a.Version == b.Version && a.Unique == b.Unique
}

// ExternalProcess is the bounded proof of one process: every fact was read
// between two equal identity captures.
type ExternalProcess struct {
	Identity   ExternalIdentity
	Session    int    // positive session ID, bracketed with the process identity
	Executable []byte // kernel-reported program path; no file is opened
	CWD        []byte // kernel-reported working directory path
	// CWDDevice and CWDInode identify the working directory itself, as
	// int64(syscall.Stat_t.Dev) and syscall.Stat_t.Ino would for that directory.
	CWDDevice int64
	CWDInode  uint64
	Listeners []RawListener // every TCP listener of the process
	Children  int           // live processes whose parent is this PID
	Defunct   int           // zombie processes whose parent is this PID
}

// ExternalOwner is one current-user process with a listener on a port.
type ExternalOwner struct {
	PID       int
	Listeners []RawListener // only the listeners on the requested port
}

// ExternalSignal is the only signals an explicit Stop may send.
type ExternalSignal int

const (
	ExternalTerminate ExternalSignal = iota + 1 // SIGTERM
	ExternalKill                                // SIGKILL
)

// ExternalResult classifies one ExternalControl call. ExternalGone comes
// only from a positive "no such process" answer of the kernel; a refusal,
// a missing capability, a partial read or a cancellation never reads as an
// ended process.
type ExternalResult int

const (
	ExternalOK           ExternalResult = iota
	ExternalGone                        // the PID has no live process: exited or zombie
	ExternalReplaced                    // the PID is live with another identity: exec or reuse
	ExternalDenied                      // the kernel refused this caller
	ExternalLimited                     // a bound stopped the read; the answer is partial
	ExternalFailed                      // unexpected or inconsistent read
	ExternalIncompatible                // the kernel answered in a layout this build does not know
	ExternalCanceled                    // the context ended before or between kernel calls
	ExternalRefused                     // invalid request: PID <= 1, the own process, another user, unknown signal
)

func (r ExternalResult) String() string {
	switch r {
	case ExternalOK:
		return "ok"
	case ExternalGone:
		return "gone"
	case ExternalReplaced:
		return "replaced"
	case ExternalDenied:
		return "denied"
	case ExternalLimited:
		return "limited"
	case ExternalFailed:
		return "failed"
	case ExternalIncompatible:
		return "incompatible"
	case ExternalCanceled:
		return "canceled"
	case ExternalRefused:
		return "refused"
	}
	return "unknown"
}

// ExternalControl reads and signals processes the dashboard did not start,
// for an explicit authenticated Stop. Each instance owns its inspector
// buffers and serializes its calls; it never shares the collector's
// inspector. Calls are bounded, start no subprocess and check ctx before
// every kernel call. It signals one exact identity only: no process group,
// session, ancestor or descendant, and no PID-only fallback.
type ExternalControl interface {
	// ListenerOwners reads the process table once and the TCP listeners of
	// every live process of the caller's user, and returns those with a
	// listener on port, whatever its address, so wildcard and shared owners
	// are visible. Processes of other users are not examined.
	// ExternalLimited means a process of the user could not be read or a
	// bound was reached; the owners found are then partial.
	ListenerOwners(ctx context.Context, port int) ([]ExternalOwner, ExternalResult)
	// Inspect captures the identity of pid, reads its executable, working
	// directory, listeners and one process table census, and captures the
	// identity again. A changed identity is ExternalReplaced, a vanished
	// process ExternalGone. Only ExternalOK returns a complete proof.
	Inspect(ctx context.Context, pid int) (ExternalProcess, ExternalResult)
	// Check captures the identity of id.PID once: ExternalOK when it is
	// still id, ExternalGone, ExternalReplaced or a failure.
	Check(ctx context.Context, id ExternalIdentity) ExternalResult
	// Signal sends sig to exactly id after capturing its identity again.
	// The kernel resolves the token's PID version to an exact process and
	// applies its normal permission checks. ExternalOK means the kernel
	// accepted the signal, not that the process ended.
	Signal(ctx context.Context, id ExternalIdentity, sig ExternalSignal) ExternalResult
}

// ExternalTreeControl adds complete cross-user topology reads. Unsupported
// inspectors cannot establish a tree proof; the leaf contract stays available.
type ExternalTreeControl interface {
	ExternalControl
	Census(context.Context) ([]RawProcess, ExternalResult)
}

func (c *externalControl) Census(ctx context.Context) ([]RawProcess, ExternalResult) {
	if !c.acquire(ctx) {
		return nil, ExternalCanceled
	}
	defer c.release()
	rows, o := c.native.processes(ctx)
	if ctx.Err() != nil {
		return nil, ExternalCanceled
	}
	out := append([]RawProcess(nil), rows...)
	for i := range out {
		out[i].Command = append([]byte(nil), rows[i].Command...)
	}
	return out, resultOf(o)
}

// NewExternalControl returns a fresh control with its own native buffers,
// or nil and the reason this build or system cannot provide one.
func NewExternalControl() (ExternalControl, string) {
	native, reason := newExternalNative()
	if native == nil {
		return nil, reason
	}
	return newExternalControl(native, int64(os.Getuid()), os.Getpid()), ""
}

// externalNative is the per-system boundary. Outcomes follow Inspector:
// Gone only for a positive "no such process" answer. processes and
// listeners issue several kernel calls; they check ctx before each one and,
// once it has ended, stop and return Failed, never Gone. Their callers check
// ctx after them and report ExternalCanceled.
type externalNative interface {
	// uniqueID reads the PID version and unique ID of a live process.
	uniqueID(pid int) (version int32, unique uint64, outcome Outcome)
	identity(pid int) (RawIdentity, Outcome)
	processes(ctx context.Context) ([]RawProcess, Outcome)
	listeners(ctx context.Context, pid int) ([]RawListener, Outcome)
	executable(pid int) ([]byte, Outcome)
	cwd(pid int) (path []byte, device int64, inode uint64, outcome Outcome)
	// signal sends sig to the process with this PID and PID version only.
	// Gone means the kernel found no such process generation.
	signal(pid int, version int32, sig ExternalSignal) Outcome
}

type externalControl struct {
	native externalNative
	uid    int64
	self   int
	slot   chan struct{}
}

func newExternalControl(native externalNative, uid int64, self int) *externalControl {
	return &externalControl{native: native, uid: uid, self: self, slot: make(chan struct{}, 1)}
}

func (c *externalControl) acquire(ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}
	select {
	case c.slot <- struct{}{}:
		if ctx.Err() != nil {
			<-c.slot
			return false
		}
		return true
	case <-ctx.Done():
		return false
	}
}

func (c *externalControl) release() { <-c.slot }

func resultOf(o Outcome) ExternalResult {
	switch o {
	case Found:
		return ExternalOK
	case Gone:
		return ExternalGone
	case Denied:
		return ExternalDenied
	case Limited:
		return ExternalLimited
	case Incompatible:
		return ExternalIncompatible
	}
	return ExternalFailed
}

// capture reads unique ID, then UID and start, then unique ID again, so UID
// and start belong to the generation the unique ID names.
func (c *externalControl) capture(ctx context.Context, pid int) (ExternalIdentity, ExternalResult) {
	if ctx.Err() != nil {
		return ExternalIdentity{}, ExternalCanceled
	}
	version, unique, o := c.native.uniqueID(pid)
	if o != Found {
		return ExternalIdentity{}, resultOf(o)
	}
	if ctx.Err() != nil {
		return ExternalIdentity{}, ExternalCanceled
	}
	raw, o := c.native.identity(pid)
	if ctx.Err() != nil {
		return ExternalIdentity{}, ExternalCanceled
	}
	again, uniqueAgain, o2 := c.native.uniqueID(pid)
	switch {
	case o2 == Gone:
		return ExternalIdentity{}, ExternalGone
	case o2 != Found:
		return ExternalIdentity{}, resultOf(o2)
	case again != version || uniqueAgain != unique:
		return ExternalIdentity{}, ExternalReplaced
	case o == Gone:
		// The strict reads both found the process: the middle read's
		// answer is not a proof of absence.
		return ExternalIdentity{}, ExternalFailed
	case o != Found:
		return ExternalIdentity{}, resultOf(o)
	case unique == 0 || raw.Start.IsZero():
		return ExternalIdentity{}, ExternalFailed
	}
	return ExternalIdentity{PID: pid, UID: raw.UID, Start: raw.Start, Version: version, Unique: unique}, ExternalOK
}

func (c *externalControl) ListenerOwners(ctx context.Context, port int) ([]ExternalOwner, ExternalResult) {
	if port < 1 || port > 65535 {
		return nil, ExternalRefused
	}
	if !c.acquire(ctx) {
		return nil, ExternalCanceled
	}
	defer c.release()
	rows, o := c.native.processes(ctx)
	if ctx.Err() != nil {
		return nil, ExternalCanceled
	}
	if o != Found {
		return nil, resultOf(o)
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].PID < rows[j].PID })
	result := ExternalOK
	var owners []ExternalOwner
	for _, row := range rows {
		if row.UID != c.uid || row.Defunct || row.PID < 1 {
			continue
		}
		if ctx.Err() != nil {
			return nil, ExternalCanceled
		}
		listeners, o := c.native.listeners(ctx, row.PID)
		if ctx.Err() != nil {
			return nil, ExternalCanceled
		}
		switch o {
		case Found:
		case Gone:
			continue
		case Incompatible:
			return nil, ExternalIncompatible
		default:
			// Denied, Limited or Failed: this process may hold a listener
			// that was not read.
			result = ExternalLimited
		}
		var matched []RawListener
		for _, l := range listeners {
			if l.Port == port {
				matched = append(matched, l)
			}
		}
		if len(matched) > 0 {
			owners = append(owners, ExternalOwner{PID: row.PID, Listeners: matched})
		}
	}
	return owners, result
}

func (c *externalControl) Inspect(ctx context.Context, pid int) (ExternalProcess, ExternalResult) {
	if pid <= 1 || pid == c.self {
		return ExternalProcess{}, ExternalRefused
	}
	if !c.acquire(ctx) {
		return ExternalProcess{}, ExternalCanceled
	}
	defer c.release()
	before, r := c.capture(ctx, pid)
	if r != ExternalOK {
		return ExternalProcess{}, r
	}
	out := ExternalProcess{Identity: before}
	// worst keeps the first failed dependent read; the closing capture
	// decides whether the process changed in the meantime.
	worst := Found
	keep := func(o Outcome) {
		if worst == Found && o != Found {
			worst = o
		}
	}
	var o Outcome
	var rows []RawProcess
	steps := []func(){
		func() {
			if native, ok := c.native.(interface{ session(int) (int, Outcome) }); ok {
				out.Session, o = native.session(pid)
				if o != Found {
					out.Session = 0
				}
			}
		},
		func() { out.Executable, o = c.native.executable(pid); keep(o) },
		func() { out.CWD, out.CWDDevice, out.CWDInode, o = c.native.cwd(pid); keep(o) },
		func() { out.Listeners, o = c.native.listeners(ctx, pid); keep(o) },
		func() { rows, o = c.native.processes(ctx); keep(o) },
	}
	for _, step := range steps {
		if ctx.Err() != nil {
			return ExternalProcess{}, ExternalCanceled
		}
		step()
	}
	// A read stopped by ctx answered Failed; report the cancellation.
	if ctx.Err() != nil {
		return ExternalProcess{}, ExternalCanceled
	}
	if native, ok := c.native.(interface{ session(int) (int, Outcome) }); ok && ctx.Err() == nil {
		sid, result := native.session(pid)
		// Session evidence is required by tree/1 only. An unreadable or changing
		// session leaves no tree evidence without changing leaf inspection.
		if result != Found || sid <= 0 || sid != out.Session {
			out.Session = 0
		}
	}
	after, r := c.capture(ctx, pid)
	switch {
	case r != ExternalOK:
		return ExternalProcess{}, r
	case !after.Same(before):
		return ExternalProcess{}, ExternalReplaced
	case worst == Gone:
		return ExternalProcess{}, ExternalFailed
	case worst != Found:
		return ExternalProcess{}, resultOf(worst)
	}
	self := 0
	for _, row := range rows {
		switch {
		case row.PID == pid:
			self++
			if row.UID != before.UID || !row.Start.Equal(before.Start) || row.Defunct {
				return ExternalProcess{}, ExternalFailed
			}
		case row.PPID == pid && row.Defunct:
			out.Defunct++
		case row.PPID == pid:
			out.Children++
		}
	}
	if self != 1 {
		return ExternalProcess{}, ExternalFailed
	}
	return out, ExternalOK
}

func (c *externalControl) Check(ctx context.Context, id ExternalIdentity) ExternalResult {
	if id.PID <= 1 || id.Unique == 0 {
		return ExternalRefused
	}
	if !c.acquire(ctx) {
		return ExternalCanceled
	}
	defer c.release()
	return c.check(ctx, id)
}

func (c *externalControl) check(ctx context.Context, id ExternalIdentity) ExternalResult {
	current, r := c.capture(ctx, id.PID)
	if r != ExternalOK {
		return r
	}
	if !current.Same(id) {
		return ExternalReplaced
	}
	return ExternalOK
}

func (c *externalControl) Signal(ctx context.Context, id ExternalIdentity, sig ExternalSignal) ExternalResult {
	if sig != ExternalTerminate && sig != ExternalKill {
		return ExternalRefused
	}
	if id.PID <= 1 || id.PID == c.self || id.UID != c.uid || id.Unique == 0 || id.Start.IsZero() {
		return ExternalRefused
	}
	if !c.acquire(ctx) {
		return ExternalCanceled
	}
	defer c.release()
	if r := c.check(ctx, id); r != ExternalOK {
		return r
	}
	if ctx.Err() != nil {
		return ExternalCanceled
	}
	switch c.native.signal(id.PID, id.Version, sig) {
	case Found:
		return ExternalOK
	case Gone:
		// The kernel found no process with this PID version: it ended or
		// exec'd after the check. Report which, never a success. The
		// caller's context still applies: once it ends, the answer is
		// ExternalCanceled and no further read is made.
		if r := c.check(ctx, id); r != ExternalOK {
			return r
		}
		return ExternalFailed
	case Denied:
		return ExternalDenied
	case Incompatible:
		return ExternalIncompatible
	}
	return ExternalFailed
}
