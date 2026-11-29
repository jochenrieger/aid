//go:build unix

package control

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/platform"
)

// Every native read, probe and clock tick here is synthetic. Nothing of the
// host is inspected or signalled and no native control is constructed.

const fakeExternalUID = 501

type fakeExternalControl struct {
	mu    sync.Mutex
	procs map[int]*platform.ExternalProcess
	// census overrides the result of ListenerOwners for a port.
	census map[int]platform.ExternalResult
	// inspect overrides the result of Inspect for a PID.
	inspect map[int]platform.ExternalResult
	check   map[int]platform.ExternalResult
	signal  map[int]platform.ExternalResult
	// onSignal runs after an accepted signal, with the lock held.
	onSignal func(f *fakeExternalControl, id platform.ExternalIdentity, sig platform.ExternalSignal)
	// onCheck runs before every Check, with the lock held.
	onCheck func(f *fakeExternalControl)
	// onInspect runs before every Inspect, with the lock held.
	onInspect func(pid int)
	sent      []string
	calls     int
}

func newFakeExternalControl() *fakeExternalControl {
	return &fakeExternalControl{procs: map[int]*platform.ExternalProcess{}, census: map[int]platform.ExternalResult{},
		inspect: map[int]platform.ExternalResult{}, check: map[int]platform.ExternalResult{}, signal: map[int]platform.ExternalResult{}}
}

func externalIdentity(pid int, unique uint64) platform.ExternalIdentity {
	return platform.ExternalIdentity{PID: pid, UID: fakeExternalUID, Start: time.Unix(1700000000, 0).UTC(), Version: 7, Unique: unique}
}

func (f *fakeExternalControl) add(p platform.ExternalProcess) *platform.ExternalProcess {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.procs[p.Identity.PID] = &p
	return &p
}

func (f *fakeExternalControl) update(pid int, change func(p *platform.ExternalProcess)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f.procs[pid])
}

func (f *fakeExternalControl) signals() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.sent...)
}

func (f *fakeExternalControl) exactLoopbackFree(family, address string, port int) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.procs {
		for _, l := range p.Listeners {
			if l.Port == port && l.Family == family && l.Address == address {
				return false
			}
		}
	}
	return true
}

func (f *fakeExternalControl) ListenerOwners(ctx context.Context, port int) ([]platform.ExternalOwner, platform.ExternalResult) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if ctx.Err() != nil {
		return nil, platform.ExternalCanceled
	}
	if r, ok := f.census[port]; ok && r != platform.ExternalOK {
		return nil, r
	}
	pids := []int{}
	for pid := range f.procs {
		pids = append(pids, pid)
	}
	sort.Ints(pids)
	owners := []platform.ExternalOwner{}
	for _, pid := range pids {
		p := f.procs[pid]
		if p.Identity.UID != fakeExternalUID {
			continue
		}
		var matched []platform.RawListener
		for _, l := range p.Listeners {
			if l.Port == port {
				matched = append(matched, l)
			}
		}
		if len(matched) > 0 {
			owners = append(owners, platform.ExternalOwner{PID: pid, Listeners: matched})
		}
	}
	return owners, platform.ExternalOK
}

func (f *fakeExternalControl) Inspect(ctx context.Context, pid int) (platform.ExternalProcess, platform.ExternalResult) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if ctx.Err() != nil {
		return platform.ExternalProcess{}, platform.ExternalCanceled
	}
	if f.onInspect != nil {
		f.onInspect(pid)
	}
	if r, ok := f.inspect[pid]; ok {
		return platform.ExternalProcess{}, r
	}
	p, ok := f.procs[pid]
	if !ok {
		return platform.ExternalProcess{}, platform.ExternalGone
	}
	// Executable, CWD and Listeners share the fake's own buffers, as a
	// native read buffer might: the caller must copy what it keeps.
	return *p, platform.ExternalOK
}

func (f *fakeExternalControl) checkLocked(id platform.ExternalIdentity) platform.ExternalResult {
	if r, ok := f.check[id.PID]; ok {
		return r
	}
	p, ok := f.procs[id.PID]
	switch {
	case !ok:
		return platform.ExternalGone
	case !p.Identity.Same(id):
		return platform.ExternalReplaced
	}
	return platform.ExternalOK
}

func (f *fakeExternalControl) Check(ctx context.Context, id platform.ExternalIdentity) platform.ExternalResult {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if ctx.Err() != nil {
		return platform.ExternalCanceled
	}
	if f.onCheck != nil {
		f.onCheck(f)
	}
	return f.checkLocked(id)
}

func (f *fakeExternalControl) Signal(ctx context.Context, id platform.ExternalIdentity, sig platform.ExternalSignal) platform.ExternalResult {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if ctx.Err() != nil {
		return platform.ExternalCanceled
	}
	if r, ok := f.signal[id.PID]; ok {
		return r
	}
	if r := f.checkLocked(id); r != platform.ExternalOK {
		return r
	}
	name := map[platform.ExternalSignal]string{platform.ExternalTerminate: "TERM", platform.ExternalKill: "KILL"}[sig]
	f.sent = append(f.sent, fmt.Sprintf("%s %d/%d/%d", name, id.PID, id.Unique, id.Version))
	if f.onSignal != nil {
		f.onSignal(f, id, sig)
	}
	return platform.ExternalOK
}

// fakeExternalProber answers by URL; a missing URL is positively vacant.
type fakeExternalProber struct {
	mu      sync.Mutex
	answers map[string]probeResult
	asked   []string
	// onProbe runs before every answer, without the lock.
	onProbe func(url string)
}

// Occupy is its only method: the external Stop paths can reach occupancy
// and nothing that sends a request.
func (p *fakeExternalProber) Occupy(ctx context.Context, e Endpoint) occupancy {
	p.mu.Lock()
	hook := p.onProbe
	p.mu.Unlock()
	if hook != nil {
		hook(e.URL)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.asked = append(p.asked, e.URL)
	if ctx.Err() != nil {
		return occupancy{}
	}
	if answer, ok := p.answers[e.URL]; ok {
		return occupancy{Occupied: answer.Occupied, Known: answer.Known, Pinned: answer.Pinned}
	}
	return occupancy{Known: true}
}

func (p *fakeExternalProber) set(url string, answer probeResult) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.answers[url] = answer
}

type fakeExternalClock struct {
	mu  sync.Mutex
	now time.Time
	// onWait runs after each wait, once the clock advanced.
	onWait func(now time.Time)
}

func (c *fakeExternalClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }

// advance moves the clock as a slow read would.
func (c *fakeExternalClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func (c *fakeExternalClock) Wait(ctx context.Context, d time.Duration) bool {
	c.mu.Lock()
	c.now = c.now.Add(d)
	now, hook := c.now, c.onWait
	c.mu.Unlock()
	if hook != nil {
		hook(now)
	}
	return ctx.Err() == nil
}

const (
	extRoot     = "/synthetic/projects/gallery"
	extURL      = "http://127.0.0.1:5173/"
	extHealth   = "http://127.0.0.1:5173/healthz"
	extExtra    = "http://127.0.0.1:5174/ready"
	extPID      = 4100
	extParent   = 4000
	extSeparate = 4200
)

type externalFixture struct {
	t       *testing.T
	control *fakeExternalControl
	probe   *fakeExternalProber
	clock   *fakeExternalClock
	roots   map[string]fileIdentity
	// chains answer the injected directory walker by working directory;
	// walkReason, when set, is its answer instead. walks counts its calls.
	chains     map[string][]fileIdentity
	walkReason string
	walks      int
	// catalogue answers the current catalogue roots below the root.
	catalogue      []string
	catalogueKnown bool
	x              *externalCommands
	record         Installed
}

func newExternalFixture(t *testing.T) *externalFixture {
	f := &externalFixture{t: t, control: newFakeExternalControl(), probe: &fakeExternalProber{answers: map[string]probeResult{}},
		clock: &fakeExternalClock{now: time.Unix(1800000000, 0)}, roots: map[string]fileIdentity{extRoot: {Device: 16777230, Inode: 900}}}
	f.x = newExternalCommands(f.control, f.probe, fakeExternalUID, []int{90}, [][]byte{[]byte("/synthetic/aid/bin/dashboard")})
	f.x.exactUnbound = f.control.exactLoopbackFree
	f.x.clock = f.clock
	f.x.root = func(path string) (fileIdentity, bool) { id, ok := f.roots[path]; return id, ok }
	f.chains, f.catalogueKnown = map[string][]fileIdentity{}, true
	f.x.walk = func(ctx context.Context, root string, names []string) ([]fileIdentity, string) {
		f.walks++
		if ctx.Err() != nil {
			return nil, externalCanceled
		}
		if f.walkReason != "" {
			return nil, f.walkReason
		}
		chain, ok := f.chains[root+"/"+strings.Join(names, "/")]
		if !ok {
			return nil, externalDirectoryUnverified
		}
		return append([]fileIdentity{}, chain...), ""
	}
	f.record = Installed{ID: "en-gallery-dev", Snapshot: "snapshot-1",
		Enrollment: Enrollment{Manager: ManagerCommand, Root: extRoot, Cwd: extRoot},
		source:     &sourceSpec{own: []Endpoint{{URL: extHealth}, {URL: extURL}, {URL: extExtra}}}}
	// A package-manager parent that holds no listener, and the leaf server.
	f.control.add(platform.ExternalProcess{Identity: externalIdentity(extParent, 40), Executable: []byte("/synthetic/bin/node"),
		CWD: []byte(extRoot), CWDDevice: 16777230, CWDInode: 900, Children: 1})
	f.control.add(platform.ExternalProcess{Identity: externalIdentity(extPID, 41), Executable: []byte("/synthetic/bin/node"),
		CWD: []byte(extRoot), CWDDevice: 16777230, CWDInode: 900,
		Listeners: []platform.RawListener{{Family: "IPv4", Address: "127.0.0.1", Port: 5173}}})
	f.probe.set(extURL, probeResult{Known: true, Occupied: true, Ready: true, Pinned: "127.0.0.1"})
	f.probe.set(extHealth, probeResult{Known: true, Occupied: true, Ready: true, Pinned: "127.0.0.1"})
	return f
}

func (f *externalFixture) discover() *externalCommandProof {
	f.t.Helper()
	proof, reason := f.x.Discover(context.Background(), f.record)
	if reason != "" || proof == nil {
		f.t.Fatalf("discover refused: %q", reason)
	}
	return proof
}

func (f *externalFixture) refused(want string) {
	f.t.Helper()
	proof, reason := f.x.Discover(context.Background(), f.record)
	if proof != nil || reason != want {
		f.t.Fatalf("discover = %v, %q; want refusal %q", proof != nil, reason, want)
	}
}

// vacate makes every endpoint answer as vacant.
func (f *externalFixture) vacate() {
	f.probe.set(extURL, probeResult{Known: true})
	f.probe.set(extHealth, probeResult{Known: true})
}

func (f *externalFixture) kill(pid int) {
	delete(f.control.procs, pid)
}

var extTiming = externalCommandTiming{Grace: 5 * time.Second, Deadline: 15 * time.Second, Poll: time.Second}

func TestExternalCommandProofBindsTheLeafListenerInTheRoot(t *testing.T) {
	f := newExternalFixture(t)
	proof := f.discover()
	if !proof.Identity.Same(externalIdentity(extPID, 41)) || string(proof.CWD) != extRoot || proof.RootInode != 900 || proof.RecordID != f.record.ID {
		t.Fatalf("proof = %+v", proof)
	}
	// One endpoint per host and port: the health path shares the origin.
	// The unoccupied extra health address is known vacant and does not
	// prevent the proof.
	if len(proof.Endpoints) != 2 || !proof.Endpoints[0].Occupied || proof.Endpoints[0].Key != "127.0.0.1:5173" || proof.Endpoints[0].URL != extURL ||
		proof.Endpoints[1].Occupied || proof.Endpoints[1].Key != "127.0.0.1:5174" {
		t.Fatalf("endpoints = %+v", proof.Endpoints)
	}
	// The digest ignores the observation time and stays until the target
	// changes; age is the caller's bound.
	f.clock.Wait(context.Background(), time.Minute)
	again := f.discover()
	if again.Digest != proof.Digest || again.Observed.Equal(proof.Observed) {
		t.Fatal("an unchanged target changed its digest")
	}
	if !proof.Fresh(f.clock.Now(), 2*time.Minute) || proof.Fresh(f.clock.Now(), 30*time.Second) {
		t.Fatal("proof age is not bounded")
	}
	if _, reason := f.x.Reconfirm(context.Background(), f.record, proof); reason != "" {
		t.Fatalf("reconfirm refused an unchanged target: %q", reason)
	}
	if len(f.control.signals()) != 0 {
		t.Fatal("discovery signalled")
	}
}

func TestExternalCommandDigestFollowsEveryBoundFact(t *testing.T) {
	changes := map[string]func(f *externalFixture){
		"exec": func(f *externalFixture) {
			f.control.update(extPID, func(p *platform.ExternalProcess) { p.Identity.Version++ })
		},
		"reuse": func(f *externalFixture) {
			f.control.update(extPID, func(p *platform.ExternalProcess) { p.Identity.Unique = 99 })
		},
		"start": func(f *externalFixture) {
			f.control.update(extPID, func(p *platform.ExternalProcess) { p.Identity.Start = p.Identity.Start.Add(time.Second) })
		},
		"program": func(f *externalFixture) {
			f.control.update(extPID, func(p *platform.ExternalProcess) { p.Executable = []byte("/synthetic/bin/bun") })
		},
		"snapshot": func(f *externalFixture) { f.record.Snapshot = "snapshot-2" },
		"root": func(f *externalFixture) {
			f.roots[extRoot] = fileIdentity{Device: 16777230, Inode: 901}
			f.control.update(extPID, func(p *platform.ExternalProcess) { p.CWDInode = 901 })
		},
		"listener": func(f *externalFixture) {
			f.control.update(extPID, func(p *platform.ExternalProcess) {
				p.Listeners = append(p.Listeners, platform.RawListener{Family: "IPv4", Address: "127.0.0.1", Port: 24678})
			})
		},
		"vacancy": func(f *externalFixture) {
			f.probe.set(extExtra, probeResult{Known: true, Occupied: true, Pinned: "127.0.0.1"})
			f.control.update(extPID, func(p *platform.ExternalProcess) {
				p.Listeners = append(p.Listeners, platform.RawListener{Family: "IPv4", Address: "127.0.0.1", Port: 5174})
			})
		},
		"other process": func(f *externalFixture) {
			f.kill(extPID)
			f.control.add(platform.ExternalProcess{Identity: externalIdentity(extPID+1, 50), Executable: []byte("/synthetic/bin/node"),
				CWD: []byte(extRoot), CWDDevice: 16777230, CWDInode: 900,
				Listeners: []platform.RawListener{{Family: "IPv4", Address: "127.0.0.1", Port: 5173}}})
		},
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			f := newExternalFixture(t)
			accepted := f.discover()
			change(f)
			if fresh := f.discover(); fresh.Digest == accepted.Digest {
				t.Fatal("the digest did not change")
			}
			// A changed target is a refusal, never a substitute.
			if proof, reason := f.x.Reconfirm(context.Background(), f.record, accepted); proof != nil || reason != externalTargetChanged {
				t.Fatalf("reconfirm = %v, %q", proof != nil, reason)
			}
		})
	}
}

func TestExternalCommandRefusesEveryUnprovenTarget(t *testing.T) {
	cases := map[string]struct {
		change func(f *externalFixture)
		reason string
	}{
		"ddev record":     {func(f *externalFixture) { f.record.Manager = ManagerDDEV }, externalNotCommand},
		"enrolled record": {func(f *externalFixture) { f.record.source = nil }, externalNotCommand},
		"named host": {func(f *externalFixture) {
			f.record.source.own = []Endpoint{{URL: "http://gallery.test:5173/"}}
		}, externalEndpointInvalid},
		"no root":         {func(f *externalFixture) { delete(f.roots, extRoot) }, externalRootUnverified},
		"unknown probe":   {func(f *externalFixture) { f.probe.set(extExtra, probeResult{}) }, externalEndpointUnknown},
		"nothing listens": {func(f *externalFixture) { f.vacate() }, externalEndpointVacant},
		"pinned elsewhere": {func(f *externalFixture) {
			f.probe.set(extURL, probeResult{Known: true, Occupied: true, Pinned: "127.0.0.2"})
		}, externalEndpointUnknown},
		"partial census": {func(f *externalFixture) { f.control.census[5173] = platform.ExternalLimited }, externalOwnerPartial},
		"denied census":  {func(f *externalFixture) { f.control.census[5173] = platform.ExternalDenied }, externalOwnerPartial},
		// The same port held by a process of another user is not visible
		// to the census and is never attributed.
		"other user": {func(f *externalFixture) {
			f.control.update(extPID, func(p *platform.ExternalProcess) { p.Identity.UID = 502 })
		}, externalOwnerMissing},
		"competing wildcard": {func(f *externalFixture) {
			f.control.update(extPID, func(p *platform.ExternalProcess) {
				p.Listeners = []platform.RawListener{{Family: "IPv4", Address: "0.0.0.0", Port: 5173}}
			})
			f.separateOwner(platform.RawListener{Family: "IPv6", Address: "::", Port: 5173})
		}, externalOwnerWildcard},
		"shared socket": {func(f *externalFixture) {
			f.control.update(extParent, func(p *platform.ExternalProcess) {
				p.Listeners = []platform.RawListener{{Family: "IPv4", Address: "127.0.0.1", Port: 5173}}
			})
		}, externalOwnerAmbiguous},
		"duplicate exact owner beside a separate one": {func(f *externalFixture) {
			f.separateOwner(platform.RawListener{Family: "IPv4", Address: "127.0.0.1", Port: 5173},
				platform.RawListener{Family: "IPv4", Address: "100.64.0.7", Port: 5173})
		}, externalOwnerAmbiguous},
		"duplicate exact owner in another spelling": {func(f *externalFixture) {
			f.record.source.own = []Endpoint{{URL: "http://[::1]:5173/"}}
			f.probe.set("http://[::1]:5173/", probeResult{Known: true, Occupied: true, Pinned: "::1"})
			f.control.update(extPID, func(p *platform.ExternalProcess) {
				p.Listeners = []platform.RawListener{{Family: "IPv6", Address: "::1", Port: 5173}}
			})
			f.separateOwner(platform.RawListener{Family: "IPv6", Address: "0:0:0:0:0:0:0:1", Port: 5173})
		}, externalOwnerAmbiguous},
		"distinct owners across ports": {func(f *externalFixture) {
			f.probe.set(extExtra, probeResult{Known: true, Occupied: true, Pinned: "127.0.0.1"})
			f.control.update(extParent, func(p *platform.ExternalProcess) {
				p.Listeners = []platform.RawListener{{Family: "IPv4", Address: "127.0.0.1", Port: 5174}}
			})
		}, externalOwnerAmbiguous},
		"mapped family": {func(f *externalFixture) {
			f.control.update(extPID, func(p *platform.ExternalProcess) {
				p.Listeners = []platform.RawListener{{Family: "IPv6", Address: "::ffff:127.0.0.1", Port: 5173}}
			})
		}, externalOwnerUnknown},
		"identity changed during inspection": {func(f *externalFixture) { f.control.inspect[extPID] = platform.ExternalReplaced }, externalProcessUnverified},
		"inspection denied":                  {func(f *externalFixture) { f.control.inspect[extPID] = platform.ExternalDenied }, externalProcessUnverified},
		"inspection partial":                 {func(f *externalFixture) { f.control.inspect[extPID] = platform.ExternalLimited }, externalProcessUnverified},
		"supervisor": {func(f *externalFixture) {
			f.x.self = []int{extPID}
		}, externalProcessExcluded},
		"own executable": {func(f *externalFixture) {
			f.control.update(extPID, func(p *platform.ExternalProcess) { p.Executable = []byte("/synthetic/aid/bin/dashboard") })
		}, externalProcessExcluded},
		"cwd outside": {func(f *externalFixture) {
			f.control.update(extPID, func(p *platform.ExternalProcess) { p.CWD = []byte("/synthetic/elsewhere") })
		}, externalProcessRoot},
		"cwd in a sibling with the root as prefix": {func(f *externalFixture) {
			f.control.update(extPID, func(p *platform.ExternalProcess) { p.CWD = []byte(extRoot + "-other") })
		}, externalProcessRoot},
		"unproven cwd below": {func(f *externalFixture) {
			f.control.update(extPID, func(p *platform.ExternalProcess) { p.CWD, p.CWDInode = []byte(extRoot+"/web"), 910 })
		}, externalDirectoryUnverified},
		"replaced root": {func(f *externalFixture) {
			f.control.update(extPID, func(p *platform.ExternalProcess) { p.CWDInode = 777 })
		}, externalProcessRoot},
		"other device": {func(f *externalFixture) {
			f.control.update(extPID, func(p *platform.ExternalProcess) { p.CWDDevice = 1 })
		}, externalProcessRoot},
		"child": {func(f *externalFixture) {
			f.control.update(extPID, func(p *platform.ExternalProcess) { p.Children = 1 })
		}, externalProcessChildren},
		// The census sees the listener, the bracketed inspection does not.
		"listener gone at inspection": {func(f *externalFixture) {
			f.x.control = &censusOnly{fakeExternalControl: f.control, pid: extPID,
				listeners: []platform.RawListener{{Family: "IPv4", Address: "127.0.0.1", Port: 5173}}}
			f.control.update(extPID, func(p *platform.ExternalProcess) { p.Listeners = nil })
		}, externalTargetChanged},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newExternalFixture(t)
			c.change(f)
			f.refused(c.reason)
		})
	}
}

// Another process on the port refuses attribution unless its address is a
// proven separate concrete unicast address.
func TestExternalCommandRefusesAnOwnerThatMayOverlap(t *testing.T) {
	cases := map[string]struct {
		listener platform.RawListener
		reason   string
	}{
		"IPv4 wildcard":         {platform.RawListener{Family: "IPv4", Address: "0.0.0.0", Port: 5173}, externalOwnerWildcard},
		"IPv6 wildcard":         {platform.RawListener{Family: "IPv6", Address: "::", Port: 5173}, externalOwnerWildcard},
		"mapped wildcard":       {platform.RawListener{Family: "IPv6", Address: "::ffff:0.0.0.0", Port: 5173}, externalOwnerWildcard},
		"mapped same address":   {platform.RawListener{Family: "IPv6", Address: "::ffff:127.0.0.1", Port: 5173}, externalOwnerUnknown},
		"mapped other address":  {platform.RawListener{Family: "IPv6", Address: "::ffff:100.64.0.7", Port: 5173}, externalOwnerUnknown},
		"malformed":             {platform.RawListener{Family: "IPv4", Address: "127.0.0.300", Port: 5173}, externalOwnerUnknown},
		"IPv6 address as IPv4":  {platform.RawListener{Family: "IPv4", Address: "fd7a:115c:a1e0::7", Port: 5173}, externalOwnerUnknown},
		"IPv4 address as IPv6":  {platform.RawListener{Family: "IPv6", Address: "100.64.0.7", Port: 5173}, externalOwnerUnknown},
		"zone":                  {platform.RawListener{Family: "IPv6", Address: "fe80::1%en0", Port: 5173}, externalOwnerUnknown},
		"unknown family":        {platform.RawListener{Family: "unix", Address: "100.64.0.7", Port: 5173}, externalOwnerUnknown},
		"not a unicast address": {platform.RawListener{Family: "IPv4", Address: "224.0.0.1", Port: 5173}, externalOwnerUnknown},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newExternalFixture(t)
			f.separateOwner(c.listener)
			f.refused(c.reason)
		})
	}
	t.Run("an overlapping owner after acceptance", func(t *testing.T) {
		f := newExternalFixture(t)
		accepted := f.discover()
		f.separateOwner(platform.RawListener{Family: "IPv4", Address: "127.0.0.1", Port: 5173})
		if proof, reason := f.x.Reconfirm(context.Background(), f.record, accepted); proof != nil || reason != externalOwnerAmbiguous {
			t.Fatalf("reconfirm = %v, %q", proof != nil, reason)
		}
	})
}

// separateOwner adds an unrelated current-user process, a Tailscale-shaped
// listener outside the root, holding the given listeners.
func (f *externalFixture) separateOwner(listeners ...platform.RawListener) {
	f.control.add(platform.ExternalProcess{Identity: externalIdentity(extSeparate, 60), Executable: []byte("/synthetic/Applications/Tailscale"),
		CWD: []byte("/"), CWDDevice: 1, CWDInode: 2, Listeners: listeners})
}

// Owners of separate concrete addresses on the same port are other
// sockets: the exact owner is still the one target, with an unchanged
// proof while they come and go.
func TestExternalCommandPassesOverOwnersOfSeparateAddresses(t *testing.T) {
	separate := []platform.RawListener{{Family: "IPv4", Address: "100.64.0.7", Port: 5173}, {Family: "IPv6", Address: "fd7a:115c:a1e0::7", Port: 5173}}
	t.Run("IPv4 target beside separate IPv4 and IPv6 owners", func(t *testing.T) {
		f := newExternalFixture(t)
		accepted := f.discover()
		f.separateOwner(separate...)
		// Two descriptors of the target on its address are one owner, and
		// the package-manager parent holds a native IPv6 loopback listener.
		f.control.update(extPID, func(p *platform.ExternalProcess) { p.Listeners = append(p.Listeners, p.Listeners[0]) })
		withSeparate := f.discover()
		if !withSeparate.Identity.Same(externalIdentity(extPID, 41)) {
			t.Fatalf("target = %+v", withSeparate.Identity)
		}
		f.control.update(extPID, func(p *platform.ExternalProcess) { p.Listeners = p.Listeners[:1] })
		f.control.update(extParent, func(p *platform.ExternalProcess) {
			p.Listeners = []platform.RawListener{{Family: "IPv6", Address: "::1", Port: 5173}}
		})
		// The separate owners change; the target's proof does not.
		f.control.update(extSeparate, func(p *platform.ExternalProcess) {
			p.Listeners = []platform.RawListener{{Family: "IPv4", Address: "192.168.1.20", Port: 5173}}
		})
		if _, reason := f.x.Reconfirm(context.Background(), f.record, accepted); reason != "" {
			t.Fatalf("reconfirm beside separate owners: %q", reason)
		}
	})
	t.Run("IPv6 target in another spelling beside separate owners", func(t *testing.T) {
		f := newExternalFixture(t)
		f.record.source.own = []Endpoint{{URL: "http://[::1]:5173/"}}
		f.probe.set("http://[::1]:5173/", probeResult{Known: true, Occupied: true, Pinned: "::1"})
		f.control.update(extPID, func(p *platform.ExternalProcess) {
			p.Listeners = []platform.RawListener{{Family: "IPv6", Address: "0:0:0:0:0:0:0:1", Port: 5173}}
		})
		f.separateOwner(append(separate, platform.RawListener{Family: "IPv4", Address: "127.0.0.1", Port: 5173})...)
		proof := f.discover()
		if !proof.Identity.Same(externalIdentity(extPID, 41)) || proof.Endpoints[0].Family != "IPv6" {
			t.Fatalf("proof = %+v", proof)
		}
	})
	t.Run("one target across endpoints", func(t *testing.T) {
		f := newExternalFixture(t)
		f.probe.set(extExtra, probeResult{Known: true, Occupied: true, Pinned: "127.0.0.1"})
		f.control.update(extPID, func(p *platform.ExternalProcess) {
			p.Listeners = append(p.Listeners, platform.RawListener{Family: "IPv4", Address: "127.0.0.1", Port: 5174})
		})
		f.separateOwner(append(separate, platform.RawListener{Family: "IPv4", Address: "100.64.0.7", Port: 5174})...)
		proof := f.discover()
		if !proof.Endpoints[0].Occupied || !proof.Endpoints[1].Occupied || !proof.Identity.Same(externalIdentity(extPID, 41)) {
			t.Fatalf("proof = %+v", proof)
		}
	})
}

// censusOnly reports a listener in the census that the process no longer
// holds when it is inspected.
type censusOnly struct {
	*fakeExternalControl
	pid       int
	listeners []platform.RawListener
}

func (c *censusOnly) ListenerOwners(ctx context.Context, port int) ([]platform.ExternalOwner, platform.ExternalResult) {
	return []platform.ExternalOwner{{PID: c.pid, Listeners: c.listeners}}, platform.ExternalOK
}

func TestExternalCommandRootReplacedDuringDiscoveryIsRefused(t *testing.T) {
	f := newExternalFixture(t)
	reads := 0
	f.x.root = func(path string) (fileIdentity, bool) {
		reads++
		if reads > 1 {
			return fileIdentity{Device: 16777230, Inode: 901}, true
		}
		return fileIdentity{Device: 16777230, Inode: 900}, true
	}
	f.refused(externalRootUnverified)
}

func TestExternalCommandRootIdentityIsTheDirectoryItself(t *testing.T) {
	base := t.TempDir()
	root := base + "/project"
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	first, ok := lstatRoot(root)
	if !ok || first.Inode == 0 {
		t.Fatal("root identity not read")
	}
	if again, _ := lstatRoot(root); again != first {
		t.Fatal("an unchanged root changed its identity")
	}
	// A directory replaced at the same path is another root.
	if err := os.Rename(root, base+"/moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if replaced, ok := lstatRoot(root); !ok || replaced == first {
		t.Fatal("a replaced root kept its identity")
	}
	// A symbolic link at the root is not the root.
	os.Remove(root)
	if err := os.Symlink(base+"/moved", root); err != nil {
		t.Fatal(err)
	}
	if _, ok := lstatRoot(root); ok {
		t.Fatal("a symbolic link was taken for the root")
	}
}

func TestExternalCommandLocalhostPinsTheFamilyThatAnswered(t *testing.T) {
	f := newExternalFixture(t)
	f.record.source.own = []Endpoint{{URL: "http://localhost:5173/"}, {URL: "http://[::1]:5173/"}}
	f.probe.set("http://localhost:5173/", probeResult{Known: true, Occupied: true, Pinned: "::1"})
	f.probe.set("http://[::1]:5173/", probeResult{Known: true, Occupied: true, Pinned: "::1"})
	// Held on IPv4 only: the IPv6 answer came from someone else.
	f.refused(externalOwnerMissing)
	f.control.update(extPID, func(p *platform.ExternalProcess) {
		p.Listeners = []platform.RawListener{{Family: "IPv6", Address: "::1", Port: 5173}}
	})
	proof := f.discover()
	if len(proof.Endpoints) != 2 || proof.Endpoints[0].Key != "[::1]:5173" || proof.Endpoints[0].Family != "IPv6" || proof.Endpoints[1].Key != "localhost:5173" {
		t.Fatalf("endpoints = %+v", proof.Endpoints)
	}
}

// localhost keeps the address that answered first. A changed pin is another
// proof, and a survivor on the other loopback family is never chased but
// keeps the endpoint from reading as stopped.
func TestExternalCommandLocalhostNeverFollowsTheOtherFamily(t *testing.T) {
	const local = "http://localhost:5173/"
	f := newExternalFixture(t)
	f.record.source.own = []Endpoint{{URL: local}}
	f.probe.set(local, probeResult{Known: true, Occupied: true, Pinned: "127.0.0.1"})
	f.control.update(extPID, func(p *platform.ExternalProcess) {
		p.Listeners = append(p.Listeners, platform.RawListener{Family: "IPv6", Address: "::1", Port: 5173})
	})
	accepted := f.discover()
	f.probe.set(local, probeResult{Known: true, Occupied: true, Pinned: "::1"})
	if proof, reason := f.x.Reconfirm(context.Background(), f.record, accepted); proof != nil || reason != externalTargetChanged {
		t.Fatalf("reconfirm after a pin change = %v, %q", proof != nil, reason)
	}

	f = newExternalFixture(t)
	f.record.source.own = []Endpoint{{URL: local}}
	f.probe.set(local, probeResult{Known: true, Occupied: true, Pinned: "127.0.0.1"})
	f.separateOwner(platform.RawListener{Family: "IPv6", Address: "::1", Port: 5173})
	proof := f.discover()
	f.control.onSignal = func(c *fakeExternalControl, id platform.ExternalIdentity, _ platform.ExternalSignal) {
		delete(c.procs, id.PID)
		f.probe.answers[local] = probeResult{Known: true, Occupied: true, Pinned: "::1"}
	}
	report := f.x.Terminate(context.Background(), proof, extTiming)
	if report.State != StateFailed || report.Reason != externalReplaced || !report.Ended || report.Vacant {
		t.Fatalf("report = %+v", report)
	}
	if got := f.control.signals(); len(got) != 1 || got[0] != "TERM 4100/41/7" {
		t.Fatalf("signals: %v", got)
	}
}

func TestExternalCommandEndsReadsWithItsContext(t *testing.T) {
	f := newExternalFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if proof, reason := f.x.Discover(ctx, f.record); proof != nil || reason != externalCanceled {
		t.Fatalf("discover = %v, %q", proof != nil, reason)
	}
	if f.control.calls != 0 || len(f.probe.asked) != 0 {
		t.Fatal("a canceled discovery read on")
	}
	var nothing *externalCommands
	if _, reason := nothing.Discover(context.Background(), f.record); reason != externalUnavailable {
		t.Fatal("no control must refuse")
	}
	f.x.control = nil
	if r := f.x.Terminate(context.Background(), &externalCommandProof{}, extTiming); r.State != StateUnknown || r.Reason != externalUnavailable {
		t.Fatalf("terminate without control = %+v", r)
	}
}

func TestExternalCommandTermEndsTheServer(t *testing.T) {
	f := newExternalFixture(t)
	proof := f.discover()
	f.control.onSignal = func(c *fakeExternalControl, id platform.ExternalIdentity, sig platform.ExternalSignal) {
		delete(c.procs, id.PID)
	}
	f.vacate()
	report := f.x.Terminate(context.Background(), proof, extTiming)
	if report.State != StateStopped || report.Reason != "" || !report.Terminated || report.Killed || !report.Ended || !report.Vacant || report.Occupied {
		t.Fatalf("report = %+v", report)
	}
	// One TERM to the exact identity; the wrapper parent is untouched.
	if sent := f.control.signals(); len(sent) != 1 || sent[0] != "TERM 4100/41/7" {
		t.Fatalf("signals = %v", sent)
	}
	if _, ok := f.control.procs[extParent]; !ok {
		t.Fatal("the parent was touched")
	}
}

func TestExternalCommandKillsTheSameIdentityAfterTheGrace(t *testing.T) {
	f := newExternalFixture(t)
	proof := f.discover()
	var killedAt time.Time
	f.control.onSignal = func(c *fakeExternalControl, id platform.ExternalIdentity, sig platform.ExternalSignal) {
		if sig == platform.ExternalKill {
			killedAt = f.clock.now
			delete(c.procs, id.PID)
		}
	}
	// A server in shutdown closes its listener but stays: KILL is still
	// allowed for the same verified identity.
	f.clock.onWait = func(time.Time) {
		f.control.update(extPID, func(p *platform.ExternalProcess) {
			if p != nil {
				p.Listeners = nil
			}
		})
	}
	started := f.clock.Now()
	f.vacate()
	report := f.x.Terminate(context.Background(), proof, extTiming)
	if report.State != StateStopped || !report.Terminated || !report.Killed || !report.Ended {
		t.Fatalf("report = %+v", report)
	}
	if sent := f.control.signals(); len(sent) != 2 || sent[0] != "TERM 4100/41/7" || sent[1] != "KILL 4100/41/7" {
		t.Fatalf("signals = %v", sent)
	}
	if killedAt.Sub(started) < extTiming.Grace {
		t.Fatalf("KILL after %v, before the grace", killedAt.Sub(started))
	}
}

func TestExternalCommandStopsSignallingOnDriftOrDoubt(t *testing.T) {
	cases := map[string]struct {
		// afterTerm changes the world once TERM was accepted.
		afterTerm func(f *externalFixture)
		state     string
		reason    string
		signals   int
	}{
		"new child": {func(f *externalFixture) {
			f.control.update(extPID, func(p *platform.ExternalProcess) { p.Children = 1 })
		}, StateUnknown, externalDescendant, 1},
		"exec": {func(f *externalFixture) {
			f.control.update(extPID, func(p *platform.ExternalProcess) { p.Identity.Version++ })
		}, StateUnknown, externalTargetChanged, 1},
		"cwd moved": {func(f *externalFixture) {
			f.control.update(extPID, func(p *platform.ExternalProcess) { p.CWD = []byte("/synthetic/elsewhere") })
		}, StateUnknown, externalTargetChanged, 1},
		"root replaced": {func(f *externalFixture) {
			f.roots[extRoot] = fileIdentity{Device: 16777230, Inode: 901}
		}, StateUnknown, externalTargetChanged, 1},
		"identity unreadable": {func(f *externalFixture) {
			f.control.check[extPID] = platform.ExternalDenied
		}, StateUnknown, externalUnknown, 1},
		"survives KILL": {func(f *externalFixture) {}, StateFailed, externalSurvived, 2},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newExternalFixture(t)
			proof := f.discover()
			f.control.onSignal = func(_ *fakeExternalControl, _ platform.ExternalIdentity, sig platform.ExternalSignal) {
				if sig == platform.ExternalTerminate {
					f.control.mu.Unlock()
					c.afterTerm(f)
					f.control.mu.Lock()
				}
			}
			report := f.x.Terminate(context.Background(), proof, extTiming)
			if report.State != c.state || report.Reason != c.reason || report.Ended || report.Vacant {
				t.Fatalf("report = %+v", report)
			}
			if sent := f.control.signals(); len(sent) != c.signals {
				t.Fatalf("signals = %v", sent)
			}
		})
	}
}

func TestExternalCommandNeverSignalsAReplacement(t *testing.T) {
	t.Run("another listener", func(t *testing.T) {
		f := newExternalFixture(t)
		proof := f.discover()
		f.control.onSignal = func(c *fakeExternalControl, id platform.ExternalIdentity, _ platform.ExternalSignal) {
			// A surviving wrapper restarts the server under a new PID.
			delete(c.procs, id.PID)
			replacement := externalIdentity(extPID+7, 60)
			c.procs[replacement.PID] = &platform.ExternalProcess{Identity: replacement, Executable: []byte("/synthetic/bin/node"),
				CWD: []byte(extRoot), CWDDevice: 16777230, CWDInode: 900,
				Listeners: []platform.RawListener{{Family: "IPv4", Address: "127.0.0.1", Port: 5173}}}
		}
		report := f.x.Terminate(context.Background(), proof, extTiming)
		if report.State != StateFailed || report.Reason != externalReplaced || !report.Ended || !report.Occupied || report.Vacant {
			t.Fatalf("report = %+v", report)
		}
		if sent := f.control.signals(); len(sent) != 1 || sent[0] != "TERM 4100/41/7" {
			t.Fatalf("signals = %v", sent)
		}
		if f.clock.Now().Sub(time.Unix(1800000000, 0)) > extTiming.Deadline+extTiming.Poll {
			t.Fatal("absence waited beyond the deadline")
		}
	})
	t.Run("reused PID", func(t *testing.T) {
		f := newExternalFixture(t)
		proof := f.discover()
		f.control.onSignal = func(c *fakeExternalControl, id platform.ExternalIdentity, _ platform.ExternalSignal) {
			// The PID now names another process: the accepted one ended.
			reuse := externalIdentity(extPID, 77)
			c.procs[extPID] = &platform.ExternalProcess{Identity: reuse, Executable: []byte("/synthetic/bin/other"), CWD: []byte("/")}
		}
		f.vacate()
		report := f.x.Terminate(context.Background(), proof, extTiming)
		if report.State != StateStopped || !report.Ended || report.Killed {
			t.Fatalf("report = %+v", report)
		}
		if sent := f.control.signals(); len(sent) != 1 {
			t.Fatalf("signals = %v", sent)
		}
	})
}

func TestExternalCommandRechecksTheFrozenTargetBeforeTerm(t *testing.T) {
	cases := map[string]func(f *externalFixture){
		"new child": func(f *externalFixture) {
			f.control.update(extPID, func(p *platform.ExternalProcess) { p.Children = 1 })
		},
		"exec": func(f *externalFixture) {
			f.control.update(extPID, func(p *platform.ExternalProcess) { p.Identity.Version++ })
		},
		"program": func(f *externalFixture) {
			f.control.update(extPID, func(p *platform.ExternalProcess) { p.Executable = []byte("/synthetic/x") })
		},
		"listeners": func(f *externalFixture) {
			f.control.update(extPID, func(p *platform.ExternalProcess) { p.Listeners = nil })
		},
		"root":        func(f *externalFixture) { delete(f.roots, extRoot) },
		"unreadable":  func(f *externalFixture) { f.control.inspect[extPID] = platform.ExternalDenied },
		"bad timing":  func(f *externalFixture) {},
		"signal deny": func(f *externalFixture) { f.control.signal[extPID] = platform.ExternalDenied },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			f := newExternalFixture(t)
			proof := f.discover()
			change(f)
			timing := extTiming
			if name == "bad timing" {
				timing.Deadline = timing.Grace
			}
			report := f.x.Terminate(context.Background(), proof, timing)
			if report.State != StateUnknown || report.Reason == "" || report.Terminated || report.Ended {
				t.Fatalf("report = %+v", report)
			}
			if len(f.control.signals()) != 0 {
				t.Fatalf("signalled: %v", f.control.signals())
			}
		})
	}
	// The declaration may change after acceptance: the frozen proof stays
	// the target, whatever the record says now.
	f := newExternalFixture(t)
	proof := f.discover()
	f.record.Snapshot, f.record.source = "snapshot-2", nil
	f.control.onSignal = func(c *fakeExternalControl, id platform.ExternalIdentity, _ platform.ExternalSignal) {
		delete(c.procs, id.PID)
	}
	f.vacate()
	if report := f.x.Terminate(context.Background(), proof, extTiming); report.State != StateStopped {
		t.Fatalf("report = %+v", report)
	}
}

func TestExternalCommandTerminationEndsWithItsContext(t *testing.T) {
	f := newExternalFixture(t)
	proof := f.discover()
	ctx, cancel := context.WithCancel(context.Background())
	f.clock.onWait = func(time.Time) { cancel() }
	report := f.x.Terminate(ctx, proof, extTiming)
	if report.State != StateUnknown || report.Reason != externalCanceled || report.Ended || report.Killed {
		t.Fatalf("report = %+v", report)
	}
	if sent := f.control.signals(); len(sent) != 1 {
		t.Fatalf("signals = %v", sent)
	}
}

func TestExternalCommandReconcileOnlyReadsAbsence(t *testing.T) {
	f := newExternalFixture(t)
	proof := f.discover()
	id := proof.Identity
	if r := f.x.Reconcile(context.Background(), id, proof.Endpoints); r.State != StateFailed || r.Reason != externalSurvived || r.Ended {
		t.Fatalf("live = %+v", r)
	}
	f.control.check[extPID] = platform.ExternalDenied
	if r := f.x.Reconcile(context.Background(), id, proof.Endpoints); r.State != StateUnknown || r.Ended {
		t.Fatalf("denied = %+v", r)
	}
	delete(f.control.check, extPID)
	f.kill(extPID)
	if r := f.x.Reconcile(context.Background(), id, proof.Endpoints); r.State != StateFailed || r.Reason != externalReplaced || !r.Ended {
		t.Fatalf("replacement = %+v", r)
	}
	f.probe.set(extURL, probeResult{})
	if r := f.x.Reconcile(context.Background(), id, proof.Endpoints); r.State != StateUnknown || r.Reason != externalEndpointUnknown {
		t.Fatalf("unknown absence = %+v", r)
	}
	f.vacate()
	if r := f.x.Reconcile(context.Background(), id, proof.Endpoints); r.State != StateStopped || !r.Vacant {
		t.Fatalf("absent = %+v", r)
	}
	if len(f.control.signals()) != 0 {
		t.Fatal("reconciliation signalled")
	}
}

// countReads counts root reads, native calls and probes from now on.
func (f *externalFixture) countReads() func() int {
	f.control.mu.Lock()
	calls := f.control.calls
	f.control.mu.Unlock()
	asked := len(f.probe.asked)
	roots, walks := 0, f.walks
	read := f.x.root
	f.x.root = func(path string) (fileIdentity, bool) { roots++; return read(path) }
	return func() int {
		f.control.mu.Lock()
		defer f.control.mu.Unlock()
		return f.control.calls - calls + len(f.probe.asked) - asked + roots + f.walks - walks
	}
}

func TestExternalCommandRefusesAProofChangedAfterItsDigest(t *testing.T) {
	cases := map[string]func(f *externalFixture, p *externalCommandProof){
		// Review 01, P1: another valid same-root leaf substituted for the
		// accepted identity, digest kept.
		"identity substituted": func(f *externalFixture, p *externalCommandProof) {
			replacement := externalIdentity(extPID+10, 88)
			f.control.add(platform.ExternalProcess{Identity: replacement, Executable: append([]byte{}, p.Executable...),
				CWD: append([]byte{}, p.CWD...), CWDDevice: p.CWDDevice, CWDInode: p.CWDInode,
				Listeners: append([]platform.RawListener{}, p.Listeners...)})
			p.Identity = replacement
		},
		"version": func(_ *externalFixture, p *externalCommandProof) { p.Identity.Version++ },
		"start": func(_ *externalFixture, p *externalCommandProof) {
			p.Identity.Start = p.Identity.Start.Add(time.Nanosecond)
		},
		"executable": func(_ *externalFixture, p *externalCommandProof) { p.Executable[1] = 'X' },
		"cwd bytes":  func(_ *externalFixture, p *externalCommandProof) { p.CWD[1] = 'X' },
		"root": func(_ *externalFixture, p *externalCommandProof) {
			p.Root, p.CWD = "/synthetic/other", []byte("/synthetic/other")
		},
		"record": func(_ *externalFixture, p *externalCommandProof) { p.RecordID = "en-other" },
		"endpoint url": func(_ *externalFixture, p *externalCommandProof) {
			p.Endpoints[0].URL = "http://127.0.0.1:5999/"
		},
		"endpoint pin": func(_ *externalFixture, p *externalCommandProof) { p.Endpoints[0].Address = "127.0.0.2" },
		"listeners":    func(_ *externalFixture, p *externalCommandProof) { p.Listeners = nil },
		"digest":       func(_ *externalFixture, p *externalCommandProof) { p.Digest = p.Digest[1:] + "0" },
		"resealed foreign user": func(_ *externalFixture, p *externalCommandProof) {
			p.Identity.UID = 0
			p.seal()
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			f := newExternalFixture(t)
			accepted := f.discover()
			change(f, accepted)
			digest := accepted.Digest
			f.control.onSignal = func(c *fakeExternalControl, id platform.ExternalIdentity, _ platform.ExternalSignal) {
				delete(c.procs, id.PID)
			}
			f.vacate()
			reads := f.countReads()
			if proof, reason := f.x.Reconfirm(context.Background(), f.record, accepted); proof != nil || reason != externalProofInvalid {
				t.Fatalf("reconfirm = %v, %q", proof != nil, reason)
			}
			report := f.x.Terminate(context.Background(), accepted, extTiming)
			if report.State != StateUnknown || report.Reason != externalProofInvalid || report.Terminated || report.Ended {
				t.Fatalf("report = %+v", report)
			}
			// Refused before any read or signal, and never resealed.
			if n := reads(); n != 0 || len(f.control.signals()) != 0 || accepted.Digest != digest {
				t.Fatalf("reads = %d, signals = %v", n, f.control.signals())
			}
		})
	}
	// The observation time is outside the digest; changing it is allowed.
	f := newExternalFixture(t)
	accepted := f.discover()
	accepted.Observed = accepted.Observed.Add(-time.Hour)
	if _, reason := f.x.Reconfirm(context.Background(), f.record, accepted); reason != "" {
		t.Fatalf("reconfirm = %q", reason)
	}
}

func TestExternalCommandTerminationKeepsTheProofItFroze(t *testing.T) {
	f := newExternalFixture(t)
	accepted := f.discover()
	replacement := externalIdentity(extPID+10, 88)
	f.control.add(platform.ExternalProcess{Identity: replacement, Executable: []byte("/synthetic/bin/node"),
		CWD: []byte(extRoot), CWDDevice: 16777230, CWDInode: 900})
	f.control.onSignal = func(c *fakeExternalControl, id platform.ExternalIdentity, sig platform.ExternalSignal) {
		if sig == platform.ExternalTerminate {
			// The caller's proof changes while the operation runs; the
			// server ignores TERM.
			accepted.Identity = replacement
			accepted.Executable[1] = 'X'
			accepted.Endpoints[0].URL = "http://127.0.0.1:5999/"
			accepted.Listeners = nil
			accepted.seal()
			return
		}
		delete(c.procs, id.PID)
	}
	f.vacate()
	report := f.x.Terminate(context.Background(), accepted, extTiming)
	if report.State != StateStopped || !report.Terminated || !report.Killed {
		t.Fatalf("report = %+v", report)
	}
	if sent := f.control.signals(); len(sent) != 2 || sent[0] != "TERM 4100/41/7" || sent[1] != "KILL 4100/41/7" {
		t.Fatalf("signals = %v", sent)
	}
	for _, url := range f.probe.asked {
		if url == "http://127.0.0.1:5999/" {
			t.Fatal("absence followed the changed endpoint")
		}
	}
	// Reconcile copies its endpoints as well.
	g := newExternalFixture(t)
	proof := g.discover()
	endpoints := proof.Endpoints
	g.kill(extPID)
	g.vacate()
	g.probe.onProbe = func(string) { endpoints[0].URL = "http://127.0.0.1:5999/" }
	if r := g.x.Reconcile(context.Background(), proof.Identity, endpoints); r.State != StateStopped {
		t.Fatalf("reconcile = %+v", r)
	}
	for _, url := range g.probe.asked {
		if url == "http://127.0.0.1:5999/" {
			t.Fatal("reconcile followed the changed endpoint")
		}
	}
}

func TestExternalCommandProofSharesNoInspectedBuffer(t *testing.T) {
	f := newExternalFixture(t)
	proof := f.discover()
	// The inspected buffers change in place after the proof was taken.
	f.control.update(extPID, func(p *platform.ExternalProcess) {
		p.Executable[1] = 'X'
		p.CWD[1] = 'X'
		p.Listeners[0].Port = 9
	})
	if string(proof.Executable) != "/synthetic/bin/node" || string(proof.CWD) != extRoot || proof.Listeners[0].Port != 5173 {
		t.Fatalf("proof follows the inspected buffers: %+v", proof)
	}
	if f.x.frozen(proof) == nil {
		t.Fatal("the proof no longer matches its digest")
	}
	// A reconfirmed proof is a copy of its own.
	g := newExternalFixture(t)
	accepted := g.discover()
	fresh, reason := g.x.Reconfirm(context.Background(), g.record, accepted)
	if reason != "" {
		t.Fatalf("reconfirm = %q", reason)
	}
	fresh.Executable[1], fresh.Endpoints[0].URL, fresh.Listeners[0].Port = 'X', "x", 9
	if g.x.frozen(accepted) == nil {
		t.Fatal("the accepted proof changed with the reconfirmed one")
	}
}

func TestExternalCommandKillsWithinTheDeadline(t *testing.T) {
	t.Run("poll longer than the deadline", func(t *testing.T) {
		// Review 01, P2: Grace 1s, Deadline 2s, Poll 10s sent KILL at 10s.
		f := newExternalFixture(t)
		proof := f.discover()
		start := f.clock.Now()
		var killAt time.Duration = -1
		f.control.onSignal = func(_ *fakeExternalControl, _ platform.ExternalIdentity, sig platform.ExternalSignal) {
			if sig == platform.ExternalKill {
				killAt = f.clock.Now().Sub(start)
			}
		}
		timing := externalCommandTiming{Grace: time.Second, Deadline: 2 * time.Second, Poll: 10 * time.Second}
		report := f.x.Terminate(context.Background(), proof, timing)
		if killAt != timing.Grace || f.clock.Now().Sub(start) != timing.Deadline {
			t.Fatalf("KILL at %v, ended at %v", killAt, f.clock.Now().Sub(start))
		}
		if report.State != StateFailed || report.Reason != externalSurvived || !report.Killed || report.Ended {
			t.Fatalf("report = %+v", report)
		}
	})
	t.Run("poll not dividing the phases", func(t *testing.T) {
		f := newExternalFixture(t)
		proof := f.discover()
		start := f.clock.Now()
		var killAt time.Duration = -1
		last, longest := start, time.Duration(0)
		f.clock.onWait = func(now time.Time) {
			if now.Sub(last) > longest {
				longest = now.Sub(last)
			}
			last = now
		}
		f.control.onSignal = func(_ *fakeExternalControl, _ platform.ExternalIdentity, sig platform.ExternalSignal) {
			if sig == platform.ExternalKill {
				killAt = f.clock.Now().Sub(start)
			}
		}
		timing := externalCommandTiming{Grace: 5 * time.Second, Deadline: 15 * time.Second, Poll: 4 * time.Second}
		report := f.x.Terminate(context.Background(), proof, timing)
		if killAt != timing.Grace || f.clock.Now().Sub(start) != timing.Deadline || longest > timing.Poll {
			t.Fatalf("KILL at %v, ended at %v, longest wait %v", killAt, f.clock.Now().Sub(start), longest)
		}
		if report.State != StateFailed || report.Reason != externalSurvived {
			t.Fatalf("report = %+v", report)
		}
	})
}

func TestExternalCommandSlowReadsSendNoSignalAfterTheDeadline(t *testing.T) {
	timing := externalCommandTiming{Grace: 5 * time.Second, Deadline: 15 * time.Second, Poll: time.Second}
	t.Run("before TERM", func(t *testing.T) {
		f := newExternalFixture(t)
		proof := f.discover()
		f.control.onInspect = func(int) { f.clock.advance(20 * time.Second) }
		report := f.x.Terminate(context.Background(), proof, timing)
		if len(f.control.signals()) != 0 || report.State != StateFailed || report.Reason != externalSurvived || report.Terminated {
			t.Fatalf("report = %+v, signals = %v", report, f.control.signals())
		}
	})
	t.Run("before KILL", func(t *testing.T) {
		f := newExternalFixture(t)
		proof := f.discover()
		f.control.onSignal = func(c *fakeExternalControl, _ platform.ExternalIdentity, sig platform.ExternalSignal) {
			c.onInspect = func(int) { f.clock.advance(20 * time.Second) }
		}
		report := f.x.Terminate(context.Background(), proof, timing)
		if sent := f.control.signals(); len(sent) != 1 || sent[0] != "TERM 4100/41/7" {
			t.Fatalf("signals = %v", sent)
		}
		if report.State != StateFailed || report.Reason != externalSurvived || !report.Terminated || report.Killed {
			t.Fatalf("report = %+v", report)
		}
	})
	t.Run("identity check in the grace", func(t *testing.T) {
		f := newExternalFixture(t)
		proof := f.discover()
		f.control.onCheck = func(*fakeExternalControl) { f.clock.advance(20 * time.Second) }
		report := f.x.Terminate(context.Background(), proof, timing)
		if sent := f.control.signals(); len(sent) != 1 || report.State != StateFailed || report.Killed {
			t.Fatalf("report = %+v, signals = %v", report, sent)
		}
	})
	t.Run("absence pass", func(t *testing.T) {
		f := newExternalFixture(t)
		proof := f.discover()
		f.control.onSignal = func(c *fakeExternalControl, id platform.ExternalIdentity, _ platform.ExternalSignal) {
			delete(c.procs, id.PID)
		}
		asked := len(f.probe.asked)
		f.probe.onProbe = func(string) { f.clock.advance(20 * time.Second) }
		report := f.x.Terminate(context.Background(), proof, timing)
		// The first probe overran the deadline: no further probe or wait.
		if n := len(f.probe.asked) - asked; n != 1 {
			t.Fatalf("probes after the deadline: %d", n)
		}
		if report.State != StateFailed || report.Reason != externalReplaced || !report.Ended || report.Vacant {
			t.Fatalf("report = %+v", report)
		}
	})
}

// blockingCheck holds every identity check until its context ends.
type blockingCheck struct{ *fakeExternalControl }

func (b blockingCheck) Check(ctx context.Context, _ platform.ExternalIdentity) platform.ExternalResult {
	<-ctx.Done()
	return platform.ExternalCanceled
}

func TestExternalCommandDeadlineEndsAReadWithoutAnEnd(t *testing.T) {
	f := newExternalFixture(t)
	proof := f.discover()
	f.x.control = blockingCheck{f.control}
	timing := externalCommandTiming{Grace: 20 * time.Millisecond, Deadline: 80 * time.Millisecond, Poll: 10 * time.Millisecond}
	began := time.Now()
	report := f.x.Terminate(context.Background(), proof, timing)
	if elapsed := time.Since(began); elapsed > 5*time.Second {
		t.Fatalf("the read outlived the deadline: %v", elapsed)
	}
	// Cut short by the deadline: unknown, never ended, vacant or killed.
	if report.State != StateUnknown || report.Reason != externalUnknown || !report.Terminated || report.Killed || report.Ended || report.Vacant {
		t.Fatalf("report = %+v", report)
	}
	if sent := f.control.signals(); len(sent) != 1 {
		t.Fatalf("signals = %v", sent)
	}
}

// lateSignal answers every signal as gone after the clock passed the
// deadline, as a slow native call would.
type lateSignal struct {
	*fakeExternalControl
	clock *fakeExternalClock
}

func (l lateSignal) Signal(ctx context.Context, id platform.ExternalIdentity, sig platform.ExternalSignal) platform.ExternalResult {
	l.clock.advance(20 * time.Second)
	return platform.ExternalGone
}

func TestExternalCommandLateEvidenceIsNoProof(t *testing.T) {
	// Review 02, P2: a vacancy or an end answered after the deadline or
	// cancellation never establishes Stopped or Ended.
	ended := func(f *externalFixture) {
		f.control.onSignal = func(c *fakeExternalControl, id platform.ExternalIdentity, _ platform.ExternalSignal) {
			delete(c.procs, id.PID)
		}
	}
	t.Run("final vacant probe after the deadline", func(t *testing.T) {
		f := newExternalFixture(t)
		proof := f.discover()
		f.vacate()
		ended(f)
		f.probe.onProbe = func(url string) {
			if url == extExtra {
				f.clock.advance(20 * time.Second)
			}
		}
		report := f.x.Terminate(context.Background(), proof, extTiming)
		if report.State != StateUnknown || report.Reason != externalEndpointUnknown || !report.Ended || report.Vacant || report.Occupied {
			t.Fatalf("report = %+v", report)
		}
		if sent := f.control.signals(); len(sent) != 1 {
			t.Fatalf("signals = %v", sent)
		}
	})
	t.Run("final vacant probe after the deadline in a later pass", func(t *testing.T) {
		f := newExternalFixture(t)
		proof := f.discover()
		ended(f)
		pass := 0
		f.probe.onProbe = func(url string) {
			switch {
			case url == extURL:
				pass++
			case url == extExtra && pass == 2:
				f.vacate()
			case url == extExtra && pass == 3:
				f.clock.advance(20 * time.Second)
			}
		}
		asked := len(f.probe.asked)
		report := f.x.Terminate(context.Background(), proof, extTiming)
		if report.State != StateUnknown || report.Reason != externalEndpointUnknown || !report.Ended || report.Vacant || report.Occupied {
			t.Fatalf("report = %+v", report)
		}
		// Two endpoints (the health path shares its origin), three passes.
		if n := len(f.probe.asked) - asked; n != 6 {
			t.Fatalf("probes = %d, want three passes", n)
		}
	})
	t.Run("caller cancels during the final vacant probe", func(t *testing.T) {
		f := newExternalFixture(t)
		proof := f.discover()
		f.vacate()
		ended(f)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		f.probe.onProbe = func(url string) {
			if url == extExtra {
				cancel()
			}
		}
		report := f.x.Terminate(ctx, proof, extTiming)
		if report.State != StateUnknown || report.Reason != externalCanceled || !report.Ended || report.Vacant {
			t.Fatalf("report = %+v", report)
		}
	})
	t.Run("identity end read after the deadline", func(t *testing.T) {
		f := newExternalFixture(t)
		proof := f.discover()
		f.vacate()
		f.control.onSignal = func(c *fakeExternalControl, id platform.ExternalIdentity, _ platform.ExternalSignal) {
			c.onCheck = func(c *fakeExternalControl) {
				f.clock.advance(20 * time.Second)
				delete(c.procs, id.PID)
			}
		}
		report := f.x.Terminate(context.Background(), proof, extTiming)
		if report.State != StateUnknown || report.Reason != externalUnknown || report.Ended || report.Vacant || report.Killed {
			t.Fatalf("report = %+v", report)
		}
		if sent := f.control.signals(); len(sent) != 1 {
			t.Fatalf("signals = %v", sent)
		}
	})
	t.Run("reused PID read after the deadline", func(t *testing.T) {
		f := newExternalFixture(t)
		proof := f.discover()
		f.vacate()
		f.control.onSignal = func(c *fakeExternalControl, id platform.ExternalIdentity, _ platform.ExternalSignal) {
			c.procs[id.PID] = &platform.ExternalProcess{Identity: externalIdentity(id.PID, 99), Executable: []byte("/synthetic/bin/other")}
			c.onInspect = func(int) { f.clock.advance(20 * time.Second) }
		}
		report := f.x.Terminate(context.Background(), proof, extTiming)
		if report.State != StateUnknown || report.Reason != externalUnknown || report.Ended || report.Vacant || report.Killed {
			t.Fatalf("report = %+v", report)
		}
	})
	t.Run("TERM answered gone after the deadline", func(t *testing.T) {
		f := newExternalFixture(t)
		proof := f.discover()
		f.vacate()
		f.x.control = lateSignal{f.control, f.clock}
		report := f.x.Terminate(context.Background(), proof, extTiming)
		if report.State != StateUnknown || report.Reason != externalUnknown || report.Ended || report.Vacant || report.Terminated || report.Killed {
			t.Fatalf("report = %+v", report)
		}
	})
	t.Run("reconcile with the caller canceled during the final vacant probe", func(t *testing.T) {
		f := newExternalFixture(t)
		proof := f.discover()
		f.kill(extPID)
		f.vacate()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		f.probe.onProbe = func(url string) {
			if url == extExtra {
				cancel()
			}
		}
		report := f.x.Reconcile(ctx, proof.Identity, proof.Endpoints)
		if report.State != StateUnknown || report.Reason != externalCanceled || !report.Ended || report.Vacant {
			t.Fatalf("report = %+v", report)
		}
	})
	t.Run("reconcile with the caller canceled during the end read", func(t *testing.T) {
		f := newExternalFixture(t)
		proof := f.discover()
		f.vacate()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		f.control.onCheck = func(c *fakeExternalControl) {
			cancel()
			delete(c.procs, extPID)
		}
		report := f.x.Reconcile(ctx, proof.Identity, proof.Endpoints)
		if report.State != StateUnknown || report.Reason != externalCanceled || report.Ended || report.Vacant {
			t.Fatalf("report = %+v", report)
		}
	})
}

// nested moves the leaf into a directory below the root and gives the
// injected walker that directory's chain: the root, then one identity per
// component, the last the leaf's working directory.
func (f *externalFixture) nested(rel string) []fileIdentity {
	chain := []fileIdentity{f.roots[extRoot]}
	for i := range strings.Split(rel, "/") {
		chain = append(chain, fileIdentity{Device: 16777230, Inode: uint64(910 + i)})
	}
	f.chains[extRoot+"/"+rel] = chain
	last := chain[len(chain)-1]
	f.control.update(extPID, func(p *platform.ExternalProcess) {
		p.CWD, p.CWDDevice, p.CWDInode = []byte(extRoot+"/"+rel), last.Device, last.Inode
	})
	f.x.boundaries = func(root string) ([]string, bool) {
		if root != extRoot {
			return nil, false
		}
		return append([]string{}, f.catalogue...), f.catalogueKnown
	}
	return chain
}

func TestExternalCommandProvesANestedWorkingDirectory(t *testing.T) {
	for _, rel := range []string{"web", "app", "apps/skate-film"} {
		t.Run(rel, func(t *testing.T) {
			f := newExternalFixture(t)
			atRoot := f.discover()
			if len(atRoot.Chain) != 1 || atRoot.Chain[0] != f.roots[extRoot] || f.walks != 0 {
				t.Fatalf("root chain = %v after %d walks", atRoot.Chain, f.walks)
			}
			chain := f.nested(rel)
			proof := f.discover()
			if string(proof.CWD) != extRoot+"/"+rel || !equalChain(proof.Chain, chain) || proof.Digest == atRoot.Digest {
				t.Fatalf("proof = %+v", proof)
			}
			if _, reason := f.x.Reconfirm(context.Background(), f.record, proof); reason != "" {
				t.Fatalf("reconfirm = %q", reason)
			}
			f.control.onSignal = func(c *fakeExternalControl, id platform.ExternalIdentity, _ platform.ExternalSignal) {
				delete(c.procs, id.PID)
			}
			f.vacate()
			report := f.x.Terminate(context.Background(), proof, extTiming)
			if report.State != StateStopped || !report.Terminated || report.Killed || !report.Ended || !report.Vacant {
				t.Fatalf("report = %+v", report)
			}
			// Only the leaf: the parent in the root is untouched.
			if sent := f.control.signals(); len(sent) != 1 || sent[0] != "TERM 4100/41/7" {
				t.Fatalf("signals = %v", sent)
			}
		})
	}
}

func TestExternalCommandRefusesAnUnprovenNestedDirectory(t *testing.T) {
	cases := map[string]struct {
		change func(f *externalFixture)
		reason string
		walked bool
	}{
		"over the depth bound": {func(f *externalFixture) {
			f.nested(strings.TrimSuffix(strings.Repeat("d/", maxDescendantDirectories+1), "/"))
		}, externalProcessRoot, false},
		"relative": {func(f *externalFixture) {
			f.control.update(extPID, func(p *platform.ExternalProcess) { p.CWD = []byte("web") })
		}, externalProcessRoot, false},
		"dot-dot": {func(f *externalFixture) {
			f.control.update(extPID, func(p *platform.ExternalProcess) { p.CWD = []byte(extRoot + "/web/..") })
		}, externalProcessRoot, false},
		"declared catalogue root": {func(f *externalFixture) {
			f.record.source.boundaries = []string{extRoot + "/web"}
		}, externalDirectoryBoundary, false},
		"declared catalogue root above": {func(f *externalFixture) {
			f.nested("web/src")
			f.record.source.boundaries = []string{extRoot + "/web"}
		}, externalDirectoryBoundary, false},
		"owner marker": {func(f *externalFixture) { f.walkReason = externalDirectoryBoundary }, externalDirectoryBoundary, true},
		"unreadable":   {func(f *externalFixture) { f.walkReason = externalDirectoryUnverified }, externalDirectoryUnverified, true},
		"chain ends elsewhere": {func(f *externalFixture) {
			f.chains[extRoot+"/web"][1].Inode = 999
		}, externalDirectoryUnverified, true},
		"chain on another device": {func(f *externalFixture) {
			f.control.update(extPID, func(p *platform.ExternalProcess) { p.CWDDevice = 1 })
		}, externalDirectoryUnverified, true},
		"chain from another root": {func(f *externalFixture) {
			f.chains[extRoot+"/web"][0].Inode = 901
		}, externalDirectoryUnverified, true},
		"short chain": {func(f *externalFixture) {
			f.chains[extRoot+"/web"] = f.chains[extRoot+"/web"][1:]
		}, externalDirectoryUnverified, true},
		"child": {func(f *externalFixture) {
			f.control.update(extPID, func(p *platform.ExternalProcess) { p.Children = 1 })
		}, externalProcessChildren, false},
		"other user": {func(f *externalFixture) {
			f.control.update(extPID, func(p *platform.ExternalProcess) { p.Identity.UID = 502 })
		}, externalOwnerMissing, false},
		"own executable": {func(f *externalFixture) {
			f.control.update(extPID, func(p *platform.ExternalProcess) { p.Executable = []byte("/synthetic/aid/bin/dashboard") })
		}, externalProcessExcluded, false},
		"root replaced after the walk": {func(f *externalFixture) {
			walk := f.x.walk
			f.x.walk = func(ctx context.Context, root string, names []string) ([]fileIdentity, string) {
				chain, reason := walk(ctx, root, names)
				f.roots[extRoot] = fileIdentity{Device: 16777230, Inode: 901}
				return chain, reason
			}
		}, externalRootUnverified, true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newExternalFixture(t)
			f.nested("web")
			c.change(f)
			f.refused(c.reason)
			if walked := f.walks > 0; walked != c.walked {
				t.Fatalf("walked = %v", walked)
			}
		})
	}
	// A walk cut short by the caller's context is a cancellation.
	f := newExternalFixture(t)
	f.nested("web")
	ctx, cancel := context.WithCancel(context.Background())
	walk := f.x.walk
	f.x.walk = func(_ context.Context, root string, names []string) ([]fileIdentity, string) {
		cancel()
		return walk(ctx, root, names)
	}
	if proof, reason := f.x.Discover(ctx, f.record); proof != nil || reason != externalCanceled {
		t.Fatalf("canceled = %v, %q", proof != nil, reason)
	}
}

// A changed catalogue boundary between observation and admission changes
// the declaration and with it the digest: the accepted proof is refused,
// never replaced.
func TestExternalCommandReconfirmRefusesANewBoundary(t *testing.T) {
	f := newExternalFixture(t)
	f.nested("web/src")
	accepted := f.discover()
	f.record.source.boundaries = []string{extRoot + "/other"}
	if proof, reason := f.x.Reconfirm(context.Background(), f.record, accepted); proof != nil || reason != externalTargetChanged {
		t.Fatalf("unrelated boundary = %v, %q", proof != nil, reason)
	}
	f.record.source.boundaries = []string{extRoot + "/web"}
	if proof, reason := f.x.Reconfirm(context.Background(), f.record, accepted); proof != nil || reason != externalDirectoryBoundary {
		t.Fatalf("boundary on the path = %v, %q", proof != nil, reason)
	}
	f.record.source.boundaries = nil
	f.chains[extRoot+"/web/src"][1].Inode = 950
	if proof, reason := f.x.Reconfirm(context.Background(), f.record, accepted); proof != nil || reason != externalTargetChanged {
		t.Fatalf("replaced intermediate = %v, %q", proof != nil, reason)
	}
}

func TestExternalCommandRechecksANestedDirectoryBeforeEachSignal(t *testing.T) {
	changes := map[string]func(f *externalFixture){
		"no catalogue reader":     func(f *externalFixture) { f.x.boundaries = nil },
		"catalogue unknown":       func(f *externalFixture) { f.catalogueKnown = false },
		"catalogue root inserted": func(f *externalFixture) { f.catalogue = []string{extRoot + "/web"} },
		"owner marker inserted":   func(f *externalFixture) { f.walkReason = externalDirectoryBoundary },
		"directory unreadable":    func(f *externalFixture) { f.walkReason = externalDirectoryUnverified },
		"intermediate replaced":   func(f *externalFixture) { f.chains[extRoot+"/web/src"][1].Inode = 950 },
		"working directory moved": func(f *externalFixture) {
			f.control.update(extPID, func(p *platform.ExternalProcess) { p.CWD = []byte(extRoot + "/web") })
		},
	}
	for name, change := range changes {
		t.Run("before TERM: "+name, func(t *testing.T) {
			f := newExternalFixture(t)
			f.nested("web/src")
			proof := f.discover()
			change(f)
			report := f.x.Terminate(context.Background(), proof, extTiming)
			if report.State != StateUnknown || report.Reason != externalTargetChanged || report.Terminated || report.Ended {
				t.Fatalf("report = %+v", report)
			}
			if len(f.control.signals()) != 0 {
				t.Fatalf("signalled: %v", f.control.signals())
			}
		})
		// Terminate keeps the reader it was given before TERM; a reader
		// that loses its evidence during the grace is "catalogue unknown".
		if name == "no catalogue reader" {
			continue
		}
		t.Run("before KILL: "+name, func(t *testing.T) {
			f := newExternalFixture(t)
			f.nested("web/src")
			proof := f.discover()
			// The server ignores TERM; the change lands during the grace.
			f.control.onSignal = func(_ *fakeExternalControl, _ platform.ExternalIdentity, sig platform.ExternalSignal) {
				if sig == platform.ExternalTerminate {
					f.control.mu.Unlock()
					change(f)
					f.control.mu.Lock()
				}
			}
			report := f.x.Terminate(context.Background(), proof, extTiming)
			if report.State != StateUnknown || report.Reason != externalTargetChanged || !report.Terminated || report.Killed || report.Ended {
				t.Fatalf("report = %+v", report)
			}
			if sent := f.control.signals(); len(sent) != 1 || sent[0] != "TERM 4100/41/7" {
				t.Fatalf("signals = %v", sent)
			}
		})
	}
	// Before KILL a server in shutdown may close its listeners; the same
	// directory chain still allows KILL of the same identity.
	f := newExternalFixture(t)
	f.nested("web/src")
	proof := f.discover()
	f.control.onSignal = func(c *fakeExternalControl, id platform.ExternalIdentity, sig platform.ExternalSignal) {
		switch sig {
		case platform.ExternalTerminate:
			c.procs[id.PID].Listeners = nil
		case platform.ExternalKill:
			delete(c.procs, id.PID)
		}
	}
	f.vacate()
	walks := f.walks
	report := f.x.Terminate(context.Background(), proof, extTiming)
	if report.State != StateStopped || !report.Terminated || !report.Killed || !report.Ended {
		t.Fatalf("report = %+v", report)
	}
	if sent := f.control.signals(); len(sent) != 2 || sent[1] != "KILL 4100/41/7" || f.walks-walks != 2 {
		t.Fatalf("signals = %v after %d walks", sent, f.walks-walks)
	}
}

func TestExternalCommandRefusesANestedProofChangedAfterItsDigest(t *testing.T) {
	cases := map[string]func(p *externalCommandProof){
		"chain":      func(p *externalCommandProof) { p.Chain[1].Inode++ },
		"boundaries": func(p *externalCommandProof) { p.Boundaries = []string{extRoot + "/other"} },
		"resealed chain ending elsewhere": func(p *externalCommandProof) {
			p.Chain[len(p.Chain)-1].Inode++
			p.seal()
		},
		"resealed chain from another root": func(p *externalCommandProof) {
			p.Chain[0].Inode++
			p.seal()
		},
		"resealed short chain": func(p *externalCommandProof) {
			p.Chain = append([]fileIdentity{p.Chain[0]}, p.Chain[2:]...)
			p.seal()
		},
		"resealed boundary on the path": func(p *externalCommandProof) {
			p.Boundaries = []string{extRoot + "/web"}
			p.seal()
		},
		"resealed cwd outside": func(p *externalCommandProof) {
			p.CWD = []byte(extRoot + "-other/src")
			p.seal()
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			f := newExternalFixture(t)
			f.nested("web/src")
			accepted := f.discover()
			change(accepted)
			reads := f.countReads()
			report := f.x.Terminate(context.Background(), accepted, extTiming)
			if report.State != StateUnknown || report.Reason != externalProofInvalid || report.Terminated {
				t.Fatalf("report = %+v", report)
			}
			if n := reads(); n != 0 || len(f.control.signals()) != 0 {
				t.Fatalf("reads = %d, signals = %v", n, f.control.signals())
			}
		})
	}
	// A nested proof keeps its digest through a copy.
	f := newExternalFixture(t)
	f.nested("web/src")
	accepted := f.discover()
	if f.x.frozen(accepted) == nil {
		t.Fatal("an unchanged nested proof was refused")
	}
	frozen := f.x.frozen(accepted)
	frozen.Chain[1].Inode++
	if f.x.frozen(accepted) == nil {
		t.Fatal("the frozen copy shares its chain with the accepted proof")
	}
}
