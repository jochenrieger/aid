//go:build unix

package control

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/platform"
)

type treeControl struct {
	*fakeExternalControl
	parents     map[int]int
	censusHook  func()
	afterCensus func()
	result      platform.ExternalResult
}

func (c *treeControl) Census(ctx context.Context) ([]platform.RawProcess, platform.ExternalResult) {
	if c.censusHook != nil {
		c.censusHook()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if ctx.Err() != nil {
		return nil, platform.ExternalCanceled
	}
	rows := []platform.RawProcess{}
	for pid, p := range c.procs {
		rows = append(rows, platform.RawProcess{PID: pid, PPID: c.parents[pid], UID: p.Identity.UID, Start: p.Identity.Start})
	}
	if c.afterCensus != nil {
		c.afterCensus()
	}
	return rows, c.result
}
func (c *treeControl) Inspect(ctx context.Context, pid int) (platform.ExternalProcess, platform.ExternalResult) {
	p, r := c.fakeExternalControl.Inspect(ctx, pid)
	if r != platform.ExternalOK {
		return p, r
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	p.Children = 0
	for child, parent := range c.parents {
		if parent == pid && c.procs[child] != nil {
			p.Children++
		}
	}
	return p, r
}
func treeFixture(t *testing.T, n int) (*externalFixture, *treeControl) {
	t.Helper()
	f := newExternalFixture(t)
	c := &treeControl{fakeExternalControl: f.control, parents: map[int]int{extPID: extParent}}
	f.x.control = c
	f.control.update(extPID, func(p *platform.ExternalProcess) { p.Session = 300; p.Children = n - 1 })
	for i := 1; i < n; i++ {
		pid := extPID + i
		c.parents[pid] = extPID
		f.control.add(platform.ExternalProcess{Identity: externalIdentity(pid, uint64(41+i)), Session: 300, Executable: []byte("/synthetic/bin/worker"), CWD: []byte(extRoot), CWDDevice: 16777230, CWDInode: 900})
	}
	return f, c
}
func treeEnder(f *externalFixture, c *treeControl, term bool) {
	f.control.onSignal = func(_ *fakeExternalControl, id platform.ExternalIdentity, sig platform.ExternalSignal) {
		if sig == platform.ExternalKill || term {
			delete(c.procs, id.PID)
			for pid, parent := range c.parents {
				if parent == id.PID {
					c.parents[pid] = 1
				}
			}
			if id.PID == extPID {
				f.vacate()
			}
		}
	}
}

func TestTreeProofShapesAndBounds(t *testing.T) {
	for _, n := range []int{1, 2, 8, 64, 65} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			f, _ := treeFixture(t, n)
			p, why := f.x.Discover(context.Background(), f.record)
			if n > 64 {
				if p != nil || why == "" {
					t.Fatal("over-bound admitted")
				}
				return
			}
			if why != "" || p == nil {
				t.Fatalf("refused %s", why)
			}
			if n > 1 && len(p.Tree) != n {
				t.Fatalf("members %d", len(p.Tree))
			}
		})
	}
}
func TestTreeProofRejectsMemberDrift(t *testing.T) {
	cases := map[string]func(*externalFixture, *treeControl){
		"outside": func(f *externalFixture, c *treeControl) { c.procs[extPID+1].CWD = []byte("/elsewhere") },
		"another-user-grandchild": func(f *externalFixture, c *treeControl) {
			c.parents[extPID+2] = extPID + 1
			c.procs[extPID+2].Identity.UID++
		},
		"excluded":        func(f *externalFixture, c *treeControl) { c.procs[extPID+1].Executable = f.x.executables[0] },
		"missing-session": func(f *externalFixture, c *treeControl) { c.procs[extPID+1].Session = 0 },
		"unreadable":      func(f *externalFixture, c *treeControl) { c.result = platform.ExternalLimited },
		"cycle":           func(f *externalFixture, c *treeControl) { c.parents[extPID] = extPID + 1 },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			f, c := treeFixture(t, 3)
			change(f, c)
			if p, why := f.x.Discover(context.Background(), f.record); p != nil || why == "" {
				t.Fatal("admitted")
			}
		})
	}
}
func TestTreeProofCanonicalDigestCloneAndFreshness(t *testing.T) {
	f, _ := treeFixture(t, 64)
	p := f.discover()
	for i := 0; i < 10; i++ {
		if q := f.discover(); q.Digest != p.Digest {
			t.Fatal("unstable digest")
		}
	}
	q := p.clone()
	q.Tree[0].Executable[0] = 'X'
	q.Tree[0].CWD[0] = 'Y'
	q.Tree[0].Chain[0].Inode++
	if p.digest() != p.Digest || q.digest() == p.Digest {
		t.Fatal("clone alias")
	}
	f.clock.advance(31 * time.Second)
	if p.Fresh(f.clock.Now(), externalProofAge) {
		t.Fatal("stale proof fresh")
	}
	q = p.clone()
	q.Tree = append(q.Tree, q.Tree[0])
	q.seal()
	if f.x.frozen(q) != nil {
		t.Fatal("duplicate graph admitted")
	}
	q = p.clone()
	q.Tree[1].Parent = q.Tree[1].Identity
	q.seal()
	if f.x.frozen(q) != nil {
		t.Fatal("cycle admitted")
	}
}
func TestTreeRejectsPIDReuseBetweenTopologyAndInspection(t *testing.T) {
	f, c := treeFixture(t, 3)
	once := false
	f.control.onInspect = func(pid int) {
		if pid == extPID+1 && !once {
			once = true
			c.procs[pid].Identity.Start = c.procs[pid].Identity.Start.Add(time.Second)
			c.procs[pid].Identity.Unique++
		}
	}
	if p, why := f.x.Discover(context.Background(), f.record); p != nil || why == "" {
		t.Fatal("PID reuse admitted")
	}
}
func TestTreeRejectsClosingTopologyChange(t *testing.T) {
	f, c := treeFixture(t, 3)
	count := 0
	c.censusHook = func() {
		count++
		if count == 2 {
			c.parents[extPID+2] = extParent
		}
	}
	if p, why := f.x.Discover(context.Background(), f.record); p != nil || why == "" {
		t.Fatal("closing change admitted")
	}
}
func TestTreeTerminationDeepestFirstAfterParentGone(t *testing.T) {
	for _, term := range []bool{true, false} {
		t.Run(fmt.Sprint(term), func(t *testing.T) {
			f, c := treeFixture(t, 4)
			c.parents[extPID+3] = extPID + 1
			p := f.discover()
			treeEnder(f, c, term)
			report := f.x.Terminate(context.Background(), p, extTiming)
			if report.State != StateStopped || !report.Ended || !report.Vacant {
				t.Fatalf("%+v", report)
			}
			want := []string{"TERM 4100/41/7"}
			if !term {
				want = append(want, "KILL 4100/41/7")
			}
			want = append(want, "KILL 4103/44/7", "KILL 4101/42/7", "KILL 4102/43/7")
			if !reflect.DeepEqual(f.control.signals(), want) {
				t.Fatalf("signals %v", f.control.signals())
			}
		})
	}
}
func TestTreeIntermediateParentExitAndChildExit(t *testing.T) {
	for _, intermediate := range []bool{true, false} {
		t.Run(fmt.Sprint(intermediate), func(t *testing.T) {
			f, c := treeFixture(t, 4)
			c.parents[extPID+3] = extPID + 1
			p := f.discover()
			treeEnder(f, c, true)
			base := f.control.onSignal
			f.control.onSignal = func(ctrl *fakeExternalControl, id platform.ExternalIdentity, sig platform.ExternalSignal) {
				base(ctrl, id, sig)
				if id.PID == extPID {
					if intermediate {
						delete(c.procs, extPID+1)
						c.parents[extPID+3] = 1
					} else {
						delete(c.procs, extPID+3)
					}
				}
			}
			if r := f.x.Terminate(context.Background(), p, extTiming); r.State != StateStopped {
				t.Fatalf("%+v", r)
			}
		})
	}
}
func TestTreeSignalRefusals(t *testing.T) {
	changes := map[string]func(*externalFixture, *treeControl){
		"session":   func(f *externalFixture, c *treeControl) { c.procs[extPID+1].Session++ },
		"exec":      func(f *externalFixture, c *treeControl) { c.procs[extPID+1].Identity.Version++ },
		"cwd":       func(f *externalFixture, c *treeControl) { c.procs[extPID+1].CWD = []byte("/outside") },
		"directory": func(f *externalFixture, c *treeControl) { c.procs[extPID+1].CWDInode++ },
		"new-child": func(f *externalFixture, c *treeControl) {
			p := *c.procs[extPID+1]
			p.Identity = externalIdentity(5000, 100)
			c.procs[5000] = &p
			c.parents[5000] = extPID + 1
		},
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			f, c := treeFixture(t, 3)
			p := f.discover()
			treeEnder(f, c, true)
			base := f.control.onSignal
			f.control.onSignal = func(ctrl *fakeExternalControl, id platform.ExternalIdentity, sig platform.ExternalSignal) {
				base(ctrl, id, sig)
				if id.PID == extPID {
					change(f, c)
				}
			}
			r := f.x.Terminate(context.Background(), p, extTiming)
			if r.State == StateStopped || len(f.control.signals()) != 1 {
				t.Fatalf("%+v signals %v", r, f.control.signals())
			}
		})
	}
}
func TestTreeNoDescendantSignalWhileParentSurvives(t *testing.T) {
	f, _ := treeFixture(t, 3)
	p := f.discover()
	r := f.x.Terminate(context.Background(), p, extTiming)
	if r.State != StateFailed || !reflect.DeepEqual(f.control.signals(), []string{"TERM 4100/41/7", "KILL 4100/41/7"}) {
		t.Fatalf("%+v %v", r, f.control.signals())
	}
}
func TestTreeDeadlineExhaustionDuring64Signals(t *testing.T) {
	f, c := treeFixture(t, 64)
	p := f.discover()
	treeEnder(f, c, true)
	base := f.control.onSignal
	f.control.onSignal = func(ctrl *fakeExternalControl, id platform.ExternalIdentity, sig platform.ExternalSignal) {
		if !f.clock.Now().Before(p.Observed.Add(extTiming.Deadline)) {
			t.Error("late signal")
		}
		base(ctrl, id, sig)
		f.clock.advance(time.Second)
	}
	r := f.x.Terminate(context.Background(), p, extTiming)
	if r.State == StateStopped || len(f.control.signals()) >= 64 {
		t.Fatalf("%+v signals %d", r, len(f.control.signals()))
	}
}
func TestTreeCrashReconcilesAcceptedSetOnly(t *testing.T) {
	f, c := treeFixture(t, 3)
	p := f.discover()
	ids := []platform.ExternalIdentity{}
	for _, m := range p.Tree {
		ids = append(ids, m.Identity)
	}
	// A detected new child is deliberately absent from the persisted accepted
	// set. A crash cannot turn that evidence into permission to chase it.
	extra := *c.procs[extPID+1]
	extra.Identity = externalIdentity(5000, 100)
	c.procs[5000] = &extra
	c.parents[5000] = extPID + 1
	if _, why := f.x.checkTree(context.Background(), p, false); why == "" {
		t.Fatal("new child missed")
	}
	for _, id := range ids {
		delete(c.procs, id.PID)
	}
	c.parents[5000] = 1
	f.vacate()
	if r := f.x.reconcileTree(context.Background(), ids, p.Endpoints); r.State != StateStopped {
		t.Fatalf("%+v", r)
	}
	if len(f.control.signals()) != 0 || c.procs[5000] == nil {
		t.Fatal("reconciliation signalled")
	}
}
func TestTreeReceiptBoundAndOldReaderRefusal(t *testing.T) {
	f, _ := treeFixture(t, 64)
	p := f.discover()
	r := receipt{Schema: receiptSchema, ID: "synthetic", RunID: "operation", Epoch: "epoch", Revision: 2, Stage: stageAccepted, Manager: ManagerCommand, Root: extRoot, RecordKey: strings.Repeat("r", 200), SurfaceID: strings.Repeat("s", 100), Kind: kindTree, Purpose: purposeExternalStop}
	for _, m := range p.Tree {
		id := m.Identity
		r.Tree = append(r.Tree, processReceipt{PID: id.PID, UID: id.UID, Start: id.Start.UnixNano(), Version: id.Version, Unique: id.Unique})
	}
	for _, e := range p.Endpoints {
		r.Endpoints = append(r.Endpoints, endpointReceipt{URL: e.URL, Key: e.Key, Occupied: e.Occupied, Family: e.Family, Address: e.Address, Port: e.Port})
	}
	if !r.consistent() {
		t.Fatal("valid receipt refused")
	}
	data, _ := json.Marshal(r)
	if len(data) > maxReceiptFile || maxReceiptFile != 202752 {
		t.Fatalf("bytes %d limit %d", len(data), maxReceiptFile)
	}
	// The previous strict reader has no tree field and no tree kind. Preserve
	// this rollback fixture explicitly rather than weakening the old decoder.
	// Freeze the previous reader's complete field set: the only schema
	// difference is absence of Tree. Its strict decoder rejects this file.
	fields := []reflect.StructField{}
	typ := reflect.TypeOf(receipt{})
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		if field.Name != "Tree" {
			fields = append(fields, field)
		}
	}
	old := reflect.New(reflect.StructOf(fields)).Interface()
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if decoder.Decode(old) == nil {
		t.Fatal("old reader admitted")
	}
	r.Tree = append(r.Tree, r.Tree[0])
	if r.consistent() {
		t.Fatal("65 identities admitted")
	}
	r.Tree = r.Tree[:64]
	r.Tree[1] = r.Tree[0]
	if r.consistent() {
		t.Fatal("duplicate receipt admitted")
	}
}

func newTreeHarness(t *testing.T) (*leafHarness, *treeControl) {
	h := newLeafHarness(t)
	h.serveElsewhere()
	c := &treeControl{fakeExternalControl: h.control, parents: map[int]int{leafPID: leafParent, leafPID + 1: leafPID}}
	h.control.update(leafPID, func(p *platform.ExternalProcess) { p.Session = 300; p.Children = 1 })
	p := *h.control.procs[leafPID]
	p.Identity = externalIdentity(leafPID+1, 42)
	p.Listeners = nil
	p.Children = 0
	h.control.add(p)
	h.x.control = c
	return h, c
}
func TestTreeSupervisorNoteExpiryAndChangedRevision(t *testing.T) {
	h, _ := newTreeHarness(t)
	h.supervise()
	shown := h.verified()
	note := "Stop covers the verified listener tree only, not the terminal wrapper."
	if !hasNote(shown, note) || shown.Reason != "" || shown.Message != "" || shown.CanStart {
		t.Fatalf("shown %+v", shown)
	}
	h.control.update(leafPID+1, func(p *platform.ExternalProcess) { p.Session++ })
	h.clock.advance(20 * time.Second)
	changed := h.observe(h.dev)
	if changed.Revision == shown.Revision {
		t.Fatal("session change kept revision")
	}
	if _, err := h.s.Act(context.Background(), Action{ID: h.dev, Action: ActionStop, Epoch: h.s.epoch, Revision: shown.Revision}); reasonOf(err) != "conflict/stale_request" || len(h.control.signals()) != 0 {
		t.Fatalf("stale tree stop: %v", err)
	}
	h.clock.advance(externalProofAge + time.Second)
	h.s.mu.Lock()
	h.s.expireLeavesLocked()
	h.s.mu.Unlock()
	stale := h.entry(h.dev)
	if stale.CanStop || hasNote(stale, note) || stale.Reason != ReasonStartedOutside || stale.Revision == changed.Revision {
		t.Fatalf("stale %+v", stale)
	}
}
func TestTreeSupervisorPersistsAcceptedIdentityListBeforeTERM(t *testing.T) {
	h, c := newTreeHarness(t)
	h.supervise()
	h.verified()
	var stored receipt
	h.control.onSignal = func(f *fakeExternalControl, id platform.ExternalIdentity, sig platform.ExternalSignal) {
		if id.PID == leafPID {
			var err error
			stored, err = readReceipt(ControlDirectory(h.stateDir), h.dev)
			if err != nil {
				t.Error("receipt missing before TERM")
			}
			h.vacant(devOpenURL, devHealthURL)
		}
		delete(f.procs, id.PID)
		for pid, parent := range c.parents {
			if parent == id.PID {
				c.parents[pid] = 1
			}
		}
	}
	if _, err := h.act(h.dev, ActionStop); err != nil {
		t.Fatal(err)
	}
	h.await(h.dev, "stopped", settled(StateStopped))
	if stored.Kind != kindTree || stored.Stage != stageAccepted || stored.Purpose != purposeExternalStop || stored.Process != nil || len(stored.Tree) != 2 || len(stored.Children) != 0 {
		t.Fatalf("receipt %+v", stored)
	}
	if h.receiptExists(h.dev) {
		t.Fatal("completed receipt remains")
	}
}

func TestTreePersistenceFailureBeforeTERM(t *testing.T) {
	h, _ := newTreeHarness(t)
	h.supervise()
	h.verified()
	dir := filepath.Join(ControlDirectory(h.stateDir), receiptsName)
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0700)
	if _, err := h.act(h.dev, ActionStop); err != nil {
		t.Fatal(err)
	}
	e := h.await(h.dev, "refused", func(e Entry) bool { return e.State != StateStopping })
	if len(h.control.signals()) != 0 || e.Reason != ReasonPersistFailed {
		t.Fatalf("%+v", e)
	}
}

func TestTreeRechecksBoundaryBeforeEachDescendantSignal(t *testing.T) {
	f, c := treeFixture(t, 4)
	chain := []fileIdentity{{Device: 16777230, Inode: 900}, {Device: 16777230, Inode: 901}}
	f.chains[extRoot+"/web"] = chain
	f.x.boundaries = func(string) ([]string, bool) { return f.catalogue, f.catalogueKnown }
	for i := 1; i < 4; i++ {
		c.procs[extPID+i].CWD = []byte(extRoot + "/web")
		c.procs[extPID+i].CWDInode = 901
	}
	p := f.discover()
	treeEnder(f, c, true)
	base := f.control.onSignal
	f.control.onSignal = func(ctrl *fakeExternalControl, id platform.ExternalIdentity, sig platform.ExternalSignal) {
		base(ctrl, id, sig)
		if id.PID == extPID+1 {
			f.catalogue = []string{extRoot + "/web"}
		}
	}
	r := f.x.Terminate(context.Background(), p, extTiming)
	if r.State == StateStopped || len(f.control.signals()) != 2 {
		t.Fatalf("%+v signals %v", r, f.control.signals())
	}
}
func TestTreeLateReadPreventsSignal(t *testing.T) {
	f, _ := treeFixture(t, 3)
	p := f.discover()
	f.control.onInspect = func(int) { f.clock.advance(extTiming.Deadline) }
	r := f.x.Terminate(context.Background(), p, extTiming)
	if r.State == StateStopped || len(f.control.signals()) != 0 {
		t.Fatalf("%+v signals %v", r, f.control.signals())
	}
}
func TestTreeReplacementNeverSignalled(t *testing.T) {
	f, c := treeFixture(t, 3)
	p := f.discover()
	treeEnder(f, c, true)
	base := f.control.onSignal
	f.control.onSignal = func(ctrl *fakeExternalControl, id platform.ExternalIdentity, sig platform.ExternalSignal) {
		base(ctrl, id, sig)
		if id.PID == extPID {
			c.procs[extPID+1].Identity.Unique++
		}
	}
	r := f.x.Terminate(context.Background(), p, extTiming)
	if r.State != StateStopped {
		t.Fatalf("%+v", r)
	}
	for _, sig := range f.control.signals() {
		if strings.Contains(sig, "4101/") {
			t.Fatalf("replacement signalled %v", f.control.signals())
		}
	}
}
func TestTreeDuplicateTopologyRefuses(t *testing.T) {
	row := platform.RawProcess{PID: 10, PPID: 1, UID: 501, Start: time.Unix(1700000000, 0)}
	if _, ok := reachable([]platform.RawProcess{row, row}, 10); ok {
		t.Fatal("duplicate accepted")
	}
	row.PPID = 10
	if _, ok := reachable([]platform.RawProcess{row}, 10); ok {
		t.Fatal("cycle accepted")
	}
}

func TestTreeMaximumWidthReceiptRoundtrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "control")
	err := os.MkdirAll(filepath.Join(dir, receiptsName), 0700)
	if err != nil {
		t.Fatal(err)
	}
	r := receipt{ID: "en-tree", RunID: "r-tree", Epoch: "e-tree", Revision: ^uint64(0), Stage: stageAccepted, Manager: ManagerCommand, StartedAt: "2026-11-09T12:00:00Z", Root: "/" + strings.Repeat("r", 1023), RecordKey: strings.Repeat("r", 200), SurfaceID: strings.Repeat("s", 100), Reason: strings.Repeat("r", 64), Kind: kindTree, Purpose: purposeExternalStop}
	for i := 0; i < 64; i++ {
		r.Tree = append(r.Tree, processReceipt{PID: int(^uint(0)>>1) - i, UID: 1<<63 - 1, Start: 1<<63 - 1, Version: 1<<31 - 1, Unique: ^uint64(0)})
	}
	for i := 0; i < 8; i++ {
		prefix := fmt.Sprintf("http://[::1]:%d/", 65528+i)
		r.Endpoints = append(r.Endpoints, endpointReceipt{URL: prefix + strings.Repeat("x", 512-len(prefix)), Key: strings.Repeat("k", 300), Port: 65528 + i, Family: "IPv6", Address: "::1", Occupied: true})
	}
	if err = writeReceipt(dir, r); err != nil {
		t.Fatal(err)
	}
	got, err := readReceipt(dir, r.ID)
	if err != nil || len(got.Tree) != 64 {
		t.Fatalf("roundtrip %v", err)
	}
	data, err := os.ReadFile(receiptPath(dir, r.ID))
	if err != nil || len(data) > 202752 {
		t.Fatalf("size %d error %v", len(data), err)
	}
	r.Tree = append(r.Tree, processReceipt{PID: 100, UID: 501, Start: 1, Unique: 100})
	if writeReceipt(dir, r) == nil {
		t.Fatal("65-member write accepted")
	}
	if got, err = readReceipt(dir, r.ID); err != nil || len(got.Tree) != 64 {
		t.Fatal("refusal replaced receipt")
	}
}
func TestTreeOrphanReconciliationAndUnknownKindGlobalReservation(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		t.Run(fmt.Sprint(unknown), func(t *testing.T) {
			h := newLeafHarness(t)
			directory, err := ensureDirectories(h.stateDir)
			if err != nil {
				t.Fatal(err)
			}
			id := "en-orphan-tree"
			r := receipt{ID: id, RunID: "r-earlier", Epoch: "e-earlier", Stage: stageAccepted, Manager: ManagerCommand, Root: h.root, RecordKey: "project:old@old", SurfaceID: "old", Kind: kindTree, Purpose: purposeExternalStop, Tree: []processReceipt{{PID: 5000, UID: 501, Start: 1, Version: 7, Unique: 100}, {PID: 5001, UID: 501, Start: 1, Version: 7, Unique: 101}}, Endpoints: []endpointReceipt{{URL: devOpenURL, Key: "127.0.0.1:39160", Port: 39160, Family: "IPv4", Address: "127.0.0.1", Occupied: true}}}
			if err = writeReceipt(directory, r); err != nil {
				t.Fatal(err)
			}
			if unknown {
				// An unsupported kind exercises exactly the unreadable admission and
				// reconciliation path of a pre-tree release seeing a tree receipt.
				r.Schema = receiptSchema
				r.Kind = "unsupported-tree"
				data, _ := json.Marshal(r)
				if err = os.WriteFile(receiptPath(directory, id), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			h.supervise()
			if h.entry(h.dev).CanStart {
				t.Fatal("reserved root admitted")
			}
			if !unknown {
				if _, err = h.act(id, ActionStop); err == nil {
					t.Fatal("receipt granted signal authority")
				}
			}
			if unknown {
				h.s.mu.Lock()
				for _, root := range []string{h.root, "/synthetic/unrelated", "/synthetic/third"} {
					if why := h.s.rootBlockedLocked(&entry{record: Installed{Enrollment: Enrollment{Root: root}}}); why != ReasonOwnershipUnknown {
						t.Error("unreadable receipt did not block every root")
					}
				}
				h.s.mu.Unlock()
				if h.s.Reconcile(id) == nil {
					t.Fatal("unknown kind reconciled")
				}
				// Recovery requires a compatible reader and the intact supported record.
				r.Kind = kindTree
				if err = writeReceipt(directory, r); err != nil {
					t.Fatal(err)
				}
				h.s.Close()
				h.supervise()
			}
			h.vacant(devOpenURL, devHealthURL)
			if err = h.s.Reconcile(id); err != nil {
				t.Fatalf("compatible reconciliation: %v", err)
			}
			if len(h.control.signals()) != 0 || h.receiptExists(id) {
				t.Fatal("reconciliation did not settle without signals")
			}
		})
	}
}

func TestTreeMaximumWidthProof(t *testing.T) {
	f, c := treeFixture(t, 64)
	names := make([]string, 32)
	chain := []fileIdentity{{Device: 16777230, Inode: 900}}
	for i := range names {
		names[i] = strings.Repeat("d", 25)
		chain = append(chain, fileIdentity{Device: 16777230, Inode: uint64(901 + i)})
	}
	cwd := extRoot + "/" + strings.Join(names, "/")
	f.chains[cwd] = chain
	for pid, p := range c.procs {
		if pid == extParent {
			continue
		}
		p.CWD = []byte(cwd)
		p.CWDInode = chain[32].Inode
		p.Executable = []byte("/" + strings.Repeat("e", 4095))
	}
	p := f.discover()
	if len(p.Tree) != 64 || f.x.frozen(p) == nil {
		t.Fatal("maximum proof refused")
	}
	q := p.clone()
	q.Tree[63].Chain[32].Inode++
	if p.digest() != p.Digest || q.digest() == p.Digest {
		t.Fatal("maximum proof aliases")
	}
}

func TestTreeChildGoneWhileParentSurvivesGrace(t *testing.T) {
	f, c := treeFixture(t, 3)
	p := f.discover()
	treeEnder(f, c, false)
	base := f.control.onSignal
	f.control.onSignal = func(ctrl *fakeExternalControl, id platform.ExternalIdentity, sig platform.ExternalSignal) {
		base(ctrl, id, sig)
		if id.PID == extPID && sig == platform.ExternalTerminate {
			delete(c.procs, extPID+1)
		}
	}
	r := f.x.Terminate(context.Background(), p, extTiming)
	if r.State != StateStopped || !reflect.DeepEqual(f.control.signals(), []string{"TERM 4100/41/7", "KILL 4100/41/7", "KILL 4102/43/7"}) {
		t.Fatalf("%+v signals %v", r, f.control.signals())
	}
}
func TestTreeUnrelatedProcessAndSocketIgnored(t *testing.T) {
	f, c := treeFixture(t, 3)
	unrelated := *c.procs[extPID+1]
	unrelated.Identity = externalIdentity(6000, 600)
	unrelated.Identity.UID++
	c.procs[6000] = &unrelated
	c.parents[6000] = extParent
	c.procs[extPID+1].Listeners = []platform.RawListener{{Family: "IPv4", Address: "127.0.0.1", Port: 8000}}
	p := f.discover()
	treeEnder(f, c, true)
	if r := f.x.Terminate(context.Background(), p, extTiming); r.State != StateStopped || c.procs[6000] == nil {
		t.Fatalf("%+v", r)
	}
}

func TestTreeChildAppearingAfterClosingTopologyRead(t *testing.T) {
	f, c := treeFixture(t, 3)
	p := f.discover()
	reads := 0
	added := false
	c.censusHook = func() { reads++ }
	f.control.onInspect = func(pid int) {
		if reads >= 2 && !added && pid == extPID+1 {
			added = true
			child := *c.procs[pid]
			child.Identity = externalIdentity(5000, 100)
			c.procs[5000] = &child
			c.parents[5000] = pid
		}
	}
	r := f.x.Terminate(context.Background(), p, extTiming)
	if !added || r.State == StateStopped || len(f.control.signals()) != 0 {
		t.Fatalf("%+v signals %v", r, f.control.signals())
	}
}

func TestTreeNaturalChildExitBetweenCensusAndInspect(t *testing.T) {
	for _, duringInspect := range []bool{false, true} {
		t.Run(fmt.Sprint(duringInspect), func(t *testing.T) {
			f, c := treeFixture(t, 3)
			p := f.discover()
			term := false
			removed := false
			remove := func() {
				if term && !removed {
					delete(c.procs, extPID+1)
					removed = true
				}
			}
			if duringInspect {
				f.control.onInspect = func(pid int) {
					if pid == extPID {
						remove()
					}
				}
			} else {
				c.afterCensus = remove
			}
			treeEnder(f, c, false)
			base := f.control.onSignal
			f.control.onSignal = func(ctrl *fakeExternalControl, id platform.ExternalIdentity, sig platform.ExternalSignal) {
				base(ctrl, id, sig)
				if sig == platform.ExternalTerminate {
					term = true
				}
			}
			r := f.x.Terminate(context.Background(), p, extTiming)
			if !removed || r.State != StateStopped {
				t.Fatalf("removed %v report %+v", removed, r)
			}
			for _, sig := range f.control.signals() {
				if strings.Contains(sig, "4101/") {
					t.Fatal("ended worker signalled")
				}
			}
		})
	}
}
func TestTreeReconcileRefusesMissingDependenciesOrIdentities(t *testing.T) {
	for _, name := range []string{"nil-helper", "nil-control", "nil-probe", "empty-identities"} {
		t.Run(name, func(t *testing.T) {
			f, _ := treeFixture(t, 2)
			p := f.discover()
			ids := []platform.ExternalIdentity{p.Identity}
			f.kill(extPID)
			f.vacate()
			x := f.x
			switch name {
			case "nil-helper":
				x = nil
			case "nil-control":
				x.control = nil
			case "nil-probe":
				x.probe = nil
			case "empty-identities":
				ids = nil
			}
			r := x.reconcileTree(context.Background(), ids, p.Endpoints)
			if r.State != StateUnknown || r.Ended || r.Vacant || r.Reason == "" {
				t.Fatalf("%+v", r)
			}
		})
	}
}
func TestTreeDiscoveryWithOnlyParentBecomesLeaf(t *testing.T) {
	f, c := treeFixture(t, 2)
	c.censusHook = func() { delete(c.procs, extPID+1) }
	p := f.discover()
	if len(p.Tree) != 0 || f.x.frozen(p) == nil {
		t.Fatal("singleton tree did not become a valid leaf")
	}
	treeEnder(f, c, true)
	if r := f.x.Terminate(context.Background(), p, extTiming); r.State != StateStopped {
		t.Fatalf("%+v", r)
	}
}
func TestTreeReceiptRefusesSingleton(t *testing.T) {
	h, _ := newTreeHarness(t)
	h.supervise()
	h.verified()
	h.control.onSignal = func(_ *fakeExternalControl, _ platform.ExternalIdentity, _ platform.ExternalSignal) {
		r, err := readReceipt(ControlDirectory(h.stateDir), h.dev)
		if err != nil {
			t.Error(err)
			return
		}
		r.Tree = r.Tree[:1]
		if r.consistent() {
			t.Error("singleton tree receipt accepted")
		}
	}
	if _, err := h.act(h.dev, ActionStop); err != nil {
		t.Fatal(err)
	}
	h.await(h.dev, "settled", func(e Entry) bool { return e.State != StateStopping })
}
func TestTreeExecAtNativeDescendantSignalStopsFurtherSignals(t *testing.T) {
	f, c := treeFixture(t, 4)
	p := f.discover()
	treeEnder(f, c, true)
	f.control.signal[extPID+1] = platform.ExternalReplaced
	r := f.x.Terminate(context.Background(), p, extTiming)
	if r.State == StateStopped || !reflect.DeepEqual(f.control.signals(), []string{"TERM 4100/41/7"}) {
		t.Fatalf("%+v signals %v", r, f.control.signals())
	}
}
func TestTreeAlreadyEndedMemberRefusesTERM(t *testing.T) {
	f, _ := treeFixture(t, 2)
	p := f.discover()
	f.kill(extPID + 1)
	r := f.x.Terminate(context.Background(), p, extTiming)
	if r.State == StateStopped || len(f.control.signals()) != 0 {
		t.Fatalf("%+v signals %v", r, f.control.signals())
	}
}
func TestTreeParentKILLWaitsUntilGrace(t *testing.T) {
	f, c := treeFixture(t, 2)
	p := f.discover()
	start := f.clock.Now()
	treeEnder(f, c, false)
	base := f.control.onSignal
	var at time.Time
	f.control.onSignal = func(ctrl *fakeExternalControl, id platform.ExternalIdentity, sig platform.ExternalSignal) {
		if id.PID == extPID && sig == platform.ExternalKill {
			at = f.clock.Now()
		}
		base(ctrl, id, sig)
	}
	r := f.x.Terminate(context.Background(), p, extTiming)
	if r.State != StateStopped || at.IsZero() || at.Before(start.Add(extTiming.Grace)) {
		t.Fatalf("%+v KILL offset %s", r, at.Sub(start))
	}
}
func TestTreeExcludedFrozenMemberRefusesBeforeReads(t *testing.T) {
	for _, byPID := range []bool{false, true} {
		t.Run(fmt.Sprint(byPID), func(t *testing.T) {
			f, _ := treeFixture(t, 2)
			p := f.discover()
			if byPID {
				f.x.self = append(f.x.self, extPID+1)
			} else {
				p.Tree[1].Executable = f.x.executables[0]
				p.seal()
			}
			before := f.control.calls
			if r := f.x.Terminate(context.Background(), p, extTiming); r.Reason != externalProofInvalid || f.control.calls != before {
				t.Fatalf("%+v read excluded proof", r)
			}
		})
	}
}
func TestTreeInitialCheckPreservesCancellation(t *testing.T) {
	f, c := treeFixture(t, 2)
	p := f.discover()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.censusHook = cancel
	r := f.x.Terminate(ctx, p, extTiming)
	if r.Reason != externalCanceled || len(f.control.signals()) != 0 {
		t.Fatalf("%+v", r)
	}
}
func TestTreeNotePreservesSourceNotes(t *testing.T) {
	for _, n := range []int{1, MaxNotes} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			h, _ := newTreeHarness(t)
			h.supervise()
			h.verified()
			notes := make([]string, n)
			for i := range notes {
				notes[i] = fmt.Sprintf("Source note %d", i)
			}
			h.s.mu.Lock()
			h.s.entries[h.dev].record.source.notes = notes
			shown := h.s.viewLocked()
			h.s.mu.Unlock()
			for _, entry := range shown.Enrollments {
				if entry.ID == h.dev {
					if !reflect.DeepEqual(entry.Notes[:n], notes) || len(entry.Notes) > MaxNotes {
						t.Fatalf("notes %v", entry.Notes)
					}
					if n < MaxNotes && len(entry.Notes) != n+1 {
						t.Fatal("tree note absent")
					}
				}
			}
		})
	}
}

type treeNowHookClock struct {
	*fakeExternalClock
	onNow func()
}

func (c treeNowHookClock) Now() time.Time {
	if c.onNow != nil {
		c.onNow()
	}
	return c.fakeExternalClock.Now()
}
func TestTreeDeadlineAfterProvenTreeExitNeedsVacancy(t *testing.T) {
	f, c := treeFixture(t, 2)
	p := f.discover()
	terminated := false
	inspects := 0
	armed := false
	nowCalls := 0
	f.control.onInspect = func(pid int) {
		if terminated && pid == extPID+1 {
			inspects++
			if inspects == 2 {
				armed = true
				nowCalls = 0
			}
		}
	}
	f.x.clock = treeNowHookClock{fakeExternalClock: f.clock, onNow: func() {
		if armed {
			nowCalls++
			if nowCalls == 2 {
				f.clock.advance(extTiming.Deadline)
			}
		}
	}}
	treeEnder(f, c, true)
	base := f.control.onSignal
	f.control.onSignal = func(ctrl *fakeExternalControl, id platform.ExternalIdentity, sig platform.ExternalSignal) {
		base(ctrl, id, sig)
		if sig == platform.ExternalTerminate {
			terminated = true
			delete(c.procs, extPID+1)
		}
	}
	r := f.x.Terminate(context.Background(), p, extTiming)
	if !armed || r.State != StateUnknown || r.Reason != externalEndpointUnknown || !r.Ended || r.Vacant {
		t.Fatalf("armed %v calls %d report %+v", armed, nowCalls, r)
	}
}

// addYoungTreeChild also supplies an older grandchild, proving that pruning
// excludes the whole young subtree rather than filtering each row in isolation.
func addYoungTreeChild(f *externalFixture, c *treeControl, parent int) {
	child := *c.procs[extPID]
	child.Identity = externalIdentity(5000, 100)
	child.Identity.Start = f.clock.Now().Add(-time.Second)
	child.Listeners = nil
	c.procs[5000] = &child
	c.parents[5000] = parent
	grandchild := child
	grandchild.Identity = externalIdentity(5001, 101)
	c.procs[5001] = &grandchild
	c.parents[5001] = 5000
}

func TestTreeSettledProofIgnoresYoungChurn(t *testing.T) {
	for _, n := range []int{1, 2} {
		for _, phase := range []string{"present", "appears", "ends"} {
			t.Run(fmt.Sprintf("%d/%s", n, phase), func(t *testing.T) {
				f, c := treeFixture(t, n)
				baseline := f.discover()
				if phase != "appears" {
					addYoungTreeChild(f, c, extPID)
				}
				reads := 0
				c.censusHook = func() {
					reads++
					if reads == 2 {
						if phase == "appears" {
							addYoungTreeChild(f, c, extPID)
						}
						if phase == "ends" {
							delete(c.procs, 5000)
							delete(c.procs, 5001)
						}
					}
				}
				p := f.discover()
				if p.Digest != baseline.Digest || len(p.Tree) != len(baseline.Tree) {
					t.Fatal("young churn changed proof")
				}
			})
		}
	}
}

func TestTreeSettledStopIgnoresYoungUntilAfterAgeCrossing(t *testing.T) {
	for _, n := range []int{1, 2} {
		for _, phase := range []string{"accept", "signal", "TERM"} {
			t.Run(fmt.Sprintf("%d/%s", n, phase), func(t *testing.T) {
				f, c := treeFixture(t, n)
				p := f.discover()
				if phase == "accept" {
					addYoungTreeChild(f, c, extPID)
					// The child crosses the settle age before acceptance; the
					// frozen cutoff must still ignore it.
					f.clock.advance(externalTreeSettle)
				}
				if q, why := f.x.Reconfirm(context.Background(), f.record, p); why != "" || q.Digest != p.Digest {
					t.Fatalf("reconfirm: %s", why)
				}
				if phase == "signal" {
					addYoungTreeChild(f, c, extPID)
				}
				treeEnder(f, c, false)
				base := f.control.onSignal
				f.control.onSignal = func(ctrl *fakeExternalControl, id platform.ExternalIdentity, sig platform.ExternalSignal) {
					if sig == platform.ExternalTerminate {
						if phase == "TERM" {
							addYoungTreeChild(f, c, extPID)
						}
						// Cross the settle threshold, keeping the original census cutoff.
						f.clock.advance(externalTreeSettle)
					}
					base(ctrl, id, sig)
				}
				timing := externalCommandTiming{Grace: 6 * time.Second, Deadline: 9 * time.Second, Poll: time.Second}
				r := f.x.Terminate(context.Background(), p, timing)
				if r.State != StateStopped || !r.Vacant || c.procs[5000] == nil || c.procs[5001] == nil {
					t.Fatalf("stop %+v", r)
				}
				for _, sig := range f.control.signals() {
					if strings.Contains(sig, "5000/") || strings.Contains(sig, "5001/") {
						t.Fatal("young signalled")
					}
				}
			})
		}
	}
}

func TestTreeSettledMissingMemberRefusesReconfirm(t *testing.T) {
	f, c := treeFixture(t, 2)
	p := f.discover()
	addYoungTreeChild(f, c, extPID)
	c.procs[5000].Identity.Start = p.Observed.Add(-externalTreeSettle) // equality is settled
	if _, why := f.x.Reconfirm(context.Background(), f.record, p); why == "" {
		t.Fatal("missing settled member accepted")
	}
	if r := f.x.Terminate(context.Background(), p, extTiming); r.State == StateStopped || len(f.control.signals()) != 0 {
		t.Fatal("missing member signalled")
	}
}

func TestTreeSettledAcceptedExitDuringDiscoveryRefuses(t *testing.T) {
	f, c := treeFixture(t, 2)
	reads := 0
	c.censusHook = func() {
		reads++
		if reads == 2 {
			delete(c.procs, extPID+1)
		}
	}
	if p, why := f.x.Discover(context.Background(), f.record); p != nil || why == "" {
		t.Fatal("accepted exit ignored")
	}
}

func TestTreeSettledForkStormRefuses(t *testing.T) {
	for _, duringStop := range []bool{false, true} {
		t.Run(fmt.Sprint(duringStop), func(t *testing.T) {
			f, c := treeFixture(t, 2)
			p := f.discover()
			for i := 0; i < maxExternalTree; i++ {
				child := *c.procs[extPID+1]
				child.Identity = externalIdentity(5000+i, uint64(100+i))
				child.Identity.Start = f.clock.Now()
				c.procs[5000+i] = &child
				c.parents[5000+i] = extPID
			}
			if duringStop {
				if r := f.x.Terminate(context.Background(), p, extTiming); r.State == StateStopped || len(f.control.signals()) != 0 {
					t.Fatal("fork storm signalled")
				}
			} else if p, why := f.x.Discover(context.Background(), f.record); p != nil || why == "" {
				t.Fatal("fork storm admitted")
			}
		})
	}
}

func TestTreeSettledSupervisorRevisionStableWithYoungChurn(t *testing.T) {
	h, c := newTreeHarness(t)
	h.supervise()
	shown := h.verified()
	for i := 0; i < 6; i++ {
		c.mu.Lock()
		if i%2 == 0 {
			child := *c.procs[leafPID]
			child.Identity = externalIdentity(5000, 100)
			child.Identity.Start = h.clock.Now()
			child.Listeners = nil
			c.procs[5000] = &child
			c.parents[5000] = leafPID
		} else {
			delete(c.procs, 5000)
		}
		c.mu.Unlock()
		next := h.observe(h.dev)
		if !next.CanStop || next.Revision != shown.Revision {
			t.Fatal("young churn advanced revision")
		}
		h.clock.advance(time.Second)
	}
}

func TestTreeSettledForkStormAcrossReparentedBranchesRefuses(t *testing.T) {
	f, c := treeFixture(t, 3)
	p := f.discover()
	treeEnder(f, c, true)
	base := f.control.onSignal
	f.control.onSignal = func(ctrl *fakeExternalControl, id platform.ExternalIdentity, sig platform.ExternalSignal) {
		base(ctrl, id, sig)
		if id.PID != extPID {
			return
		}
		for i := 0; i < 64; i++ {
			child := *c.procs[extPID+1]
			child.Identity = externalIdentity(5000+i, uint64(100+i))
			child.Identity.Start = f.clock.Now()
			c.procs[5000+i] = &child
			c.parents[5000+i] = extPID + 1 + i%2
		}
	}
	r := f.x.Terminate(context.Background(), p, extTiming)
	if r.State != StateUnknown || len(f.control.signals()) != 1 {
		t.Fatalf("stop %+v signals %v", r, f.control.signals())
	}
}

func TestTreeSettledSupervisorMissingMemberRefusesBeforeReceipt(t *testing.T) {
	h, c := newTreeHarness(t)
	h.supervise()
	h.verified()
	c.mu.Lock()
	child := *c.procs[leafPID+1]
	child.Identity = externalIdentity(5000, 100) // old kernel start, absent from frozen set
	c.procs[5000] = &child
	c.parents[5000] = leafPID
	c.mu.Unlock()
	if _, err := h.act(h.dev, ActionStop); err != nil {
		t.Fatal(err)
	}
	h.await(h.dev, "refused", func(e Entry) bool { return e.State != StateStopping })
	if h.receiptExists(h.dev) || len(h.control.signals()) != 0 {
		t.Fatal("changed set stored or signalled")
	}
}

// A member with young children that ends between its inspection and the
// census of its settled children is ended, not drift.
func TestTreeSettledMemberEndingBeforeChildCensusIsGone(t *testing.T) {
	f, c := treeFixture(t, 2)
	p := f.discover()
	var member externalTreeMember
	for _, m := range p.Tree {
		if m.Identity.PID == extPID+1 {
			member = m
		}
	}
	if member.Identity.PID == 0 {
		t.Fatal("worker is not an accepted member")
	}
	addYoungTreeChild(f, c, extPID+1)
	f.control.update(extPID+1, func(p *platform.ExternalProcess) { p.Children = 1 })
	c.censusHook = func() { delete(c.procs, extPID+1) }
	if gone, why := f.x.checkTreeMember(context.Background(), p, member, 0); !gone || why != "" {
		t.Fatalf("gone=%v reason=%q", gone, why)
	}
}

func TestTreeStopReportsCanceledAndSurvivingDescendants(t *testing.T) {
	t.Run("caller canceled after TERM", func(t *testing.T) {
		f, c := treeFixture(t, 2)
		p := f.discover()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c.onSignal = func(_ *fakeExternalControl, _ platform.ExternalIdentity, _ platform.ExternalSignal) { cancel() }
		got := f.x.Terminate(ctx, p, extTiming)
		if got.State != StateUnknown || got.Reason != externalCanceled || len(f.control.signals()) != 1 {
			t.Fatalf("canceled tree: %+v %v", got, f.control.signals())
		}
	})
	t.Run("worker survives KILL", func(t *testing.T) {
		f, c := treeFixture(t, 2)
		p := f.discover()
		c.onSignal = func(_ *fakeExternalControl, id platform.ExternalIdentity, _ platform.ExternalSignal) {
			if id.PID == extPID {
				delete(c.procs, extPID)
				c.parents[extPID+1] = 1
				f.vacate()
			}
		}
		got := f.x.Terminate(t.Context(), p, extTiming)
		if got.State != StateFailed || got.Reason != externalSurvived || got.Ended {
			t.Fatalf("surviving worker: %+v", got)
		}
	})
}

func TestTreeLeaderExitsDuringPreTERMListenerInspection(t *testing.T) {
	f, c := treeFixture(t, 2)
	p := f.discover()
	censuses, inspections := 0, 0
	c.censusHook = func() { censuses++ }
	c.onInspect = func(pid int) {
		if censuses == 2 && pid == extPID {
			inspections++
			if inspections == 2 {
				delete(c.procs, extPID)
				c.parents[extPID+1] = 1
				f.vacate()
			}
		}
	}
	treeEnder(f, c, true)
	got := f.x.Terminate(t.Context(), p, extTiming)
	if got.State != StateStopped || got.Terminated || !got.Killed || !reflect.DeepEqual(c.signals(), []string{"KILL 4101/42/7"}) {
		t.Fatalf("natural leader exit: %+v %v", got, c.signals())
	}
}

type treeSignalResult struct {
	*treeControl
	result platform.ExternalResult
	update func(*platform.ExternalProcess)
}

func (c treeSignalResult) Signal(ctx context.Context, id platform.ExternalIdentity, signal platform.ExternalSignal) platform.ExternalResult {
	if id.PID != extPID+1 {
		return c.treeControl.Signal(ctx, id, signal)
	}
	if c.update != nil {
		c.update(c.procs[id.PID])
	}
	return c.result
}

func TestTreeSignalClassifiesNativeRefusals(t *testing.T) {
	for _, tc := range []struct {
		name          string
		result        platform.ExternalResult
		update        func(*platform.ExternalProcess)
		state, reason string
	}{
		{"native cancel without caller cancel", platform.ExternalCanceled, nil, StateUnknown, externalUnknown},
		{"exec", platform.ExternalReplaced, func(p *platform.ExternalProcess) { p.Identity.Version++ }, StateUnknown, externalTargetChanged},
		{"reused", platform.ExternalReplaced, func(p *platform.ExternalProcess) {
			p.Identity.Unique++
			p.Identity.Start = p.Identity.Start.Add(time.Second)
		}, StateStopped, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, c := treeFixture(t, 2)
			p := f.discover()
			treeEnder(f, c, true)
			f.x.control = treeSignalResult{c, tc.result, tc.update}
			got := f.x.Terminate(t.Context(), p, extTiming)
			if got.State != tc.state || got.Reason != tc.reason || len(c.signals()) != 1 {
				t.Fatalf("native result: %+v %v", got, c.signals())
			}
		})
	}
}

func TestTreeVacancyRetriesDoNotRepeatCensus(t *testing.T) {
	f, c := treeFixture(t, 2)
	p := f.discover()
	treeEnder(f, c, true)
	censuses, vacancyChecks, atFirstVacancy := 0, 0, 0
	c.censusHook = func() { censuses++ }
	f.probe.onProbe = func(url string) {
		if url != p.Endpoints[0].URL {
			return
		}
		vacancyChecks++
		if atFirstVacancy == 0 {
			atFirstVacancy = censuses
		}
		if vacancyChecks < 3 {
			f.probe.set(url, probeResult{Occupied: true, Known: true})
		} else {
			f.vacate()
		}
	}
	got := f.x.Terminate(t.Context(), p, extTiming)
	if got.State != StateStopped || vacancyChecks < 3 || censuses != atFirstVacancy {
		t.Fatalf("vacancy loop: %+v, censuses %d to %d, probes %d", got, atFirstVacancy, censuses, vacancyChecks)
	}
}

func TestTreeReconcileReportsSurvivorAndReplacement(t *testing.T) {
	f, c := treeFixture(t, 2)
	p := f.discover()
	ids := []platform.ExternalIdentity{p.Tree[0].Identity, p.Tree[1].Identity}
	delete(c.procs, extPID)
	got := f.x.reconcileTree(t.Context(), ids, p.Endpoints)
	if got.State != StateFailed || got.Reason != externalSurvived {
		t.Fatalf("survivor: %+v", got)
	}
	delete(c.procs, extPID+1)
	got = f.x.reconcileTree(t.Context(), ids, p.Endpoints)
	if got.State != StateFailed || got.Reason != externalReplaced || !got.Ended {
		t.Fatalf("replacement: %+v", got)
	}
}

func TestTreeDeadlineMidReadReportsUnknownAndPreTermPIDReuseProceeds(t *testing.T) {
	t.Run("deadline expiry mid-read without caller cancel reports external-unknown", func(t *testing.T) {
		f, _ := treeFixture(t, 2)
		p := f.discover()
		f.control.onInspect = func(int) { f.clock.advance(extTiming.Deadline) }
		got := f.x.Terminate(t.Context(), p, extTiming)
		if got.State != StateUnknown || got.Reason != externalUnknown || len(f.control.signals()) != 0 {
			t.Fatalf("deadline mid-read: %+v signals %v", got, f.control.signals())
		}
	})
	t.Run("pre-TERM leader PID reuse treats leader as gone and kills worker", func(t *testing.T) {
		f, c := treeFixture(t, 2)
		p := f.discover()
		censuses, inspections := 0, 0
		c.censusHook = func() { censuses++ }
		c.onInspect = func(pid int) {
			if censuses == 2 && pid == extPID {
				inspections++
				if inspections == 2 {
					c.procs[extPID].Identity.Unique++
					c.procs[extPID].Identity.Start = c.procs[extPID].Identity.Start.Add(time.Second)
					c.procs[extPID].Listeners = nil
					c.parents[extPID+1] = 1
					f.vacate()
				}
			}
		}
		treeEnder(f, c, true)
		got := f.x.Terminate(t.Context(), p, extTiming)
		if got.State != StateStopped || got.Terminated || !got.Killed || !reflect.DeepEqual(c.signals(), []string{"KILL 4101/42/7"}) {
			t.Fatalf("pre-TERM PID reuse: %+v %v", got, c.signals())
		}
	})
}
