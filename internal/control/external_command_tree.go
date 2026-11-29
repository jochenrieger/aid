//go:build unix

package control

import (
	"bytes"
	"context"
	"sort"
	"time"

	"github.com/jochenrieger/aid/internal/platform"
)

const maxExternalTree = 64

const externalTreeSettle = 5 * time.Second

type externalTreeMember struct {
	Identity        platform.ExternalIdentity
	Parent          platform.ExternalIdentity // zero for P, never its terminal ancestor
	Session         int
	Depth           int
	Executable, CWD []byte
	CWDDevice       int64
	CWDInode        uint64
	Chain           []fileIdentity
}

func cloneTree(tree []externalTreeMember) []externalTreeMember {
	if tree == nil {
		return nil
	}
	out := append([]externalTreeMember{}, tree...)
	for i := range out {
		out[i].Executable = append([]byte(nil), tree[i].Executable...)
		out[i].CWD = append([]byte(nil), tree[i].CWD...)
		out[i].Chain = append([]fileIdentity(nil), tree[i].Chain...)
	}
	return out
}

// reachable retains cross-user descendants before any user filtering. Every
// parent edge is checked against the same table's parent and child rows.
func reachable(rows []platform.RawProcess, pid int) (map[int]platform.RawProcess, bool) {
	all := map[int]platform.RawProcess{}
	for _, r := range rows {
		if r.PID < 0 {
			return nil, false
		}
		if _, ok := all[r.PID]; ok {
			return nil, false
		}
		all[r.PID] = r
	}
	root, ok := all[pid]
	if !ok || root.Defunct {
		return nil, false
	}
	out := map[int]platform.RawProcess{pid: root}
	for changed := true; changed; {
		changed = false
		for _, r := range rows {
			if r.PID == pid {
				continue
			}
			if _, ok := out[r.PPID]; !ok {
				continue
			}
			if r.Defunct {
				continue
			}
			if _, ok := out[r.PID]; !ok {
				out[r.PID] = r
				changed = true
			}
			if len(out) > maxExternalTree {
				return nil, false
			}
		}
	}
	for child := range out {
		seen := map[int]bool{}
		for at := child; at != pid; at = out[at].PPID {
			if seen[at] {
				return nil, false
			}
			seen[at] = true
			if _, ok := out[at]; !ok {
				return nil, false
			}
		}
	}
	// P may not be below any accepted member, including itself.
	if _, ok := out[root.PPID]; ok {
		return nil, false
	}
	return out, true
}

// settledGraph excludes a young descendant and its entire subtree. reachable
// first bounds all examined live descendants, including the excluded ones, to
// 64 identities including the anchor. Unknown start evidence always refuses.
func settledGraph(rows []platform.RawProcess, pid int, census time.Time) (map[int]platform.RawProcess, bool) {
	graph, ok := reachable(rows, pid)
	if !ok {
		return nil, false
	}
	return filterSettledGraph(graph, pid, census)
}

func filterSettledGraph(graph map[int]platform.RawProcess, pid int, census time.Time) (map[int]platform.RawProcess, bool) {
	cutoff := census.Add(-externalTreeSettle)
	for _, row := range graph {
		if row.Start.IsZero() {
			return nil, false
		}
	}
	out := map[int]platform.RawProcess{pid: graph[pid]}
	for changed := true; changed; {
		changed = false
		for id, row := range graph {
			if _, exists := out[id]; exists {
				continue
			}
			if _, parent := out[row.PPID]; parent && !row.Start.After(cutoff) {
				out[id] = row
				changed = true
			}
		}
	}
	return out, true
}

// settledChildren uses the frozen census, so an ignored child stays ignored
// even if it reaches the settle age during termination. absent reports that
// pid is missing or defunct in the census, so the caller decides whether the
// accepted identity ended instead of treating the read as drift.
func (x *externalCommands) settledChildren(ctx context.Context, pid int, census time.Time) (count int, absent bool, reason string) {
	c, ok := x.control.(platform.ExternalTreeControl)
	if !ok {
		return 0, false, externalDescendant
	}
	rows, r := c.Census(ctx)
	if r != platform.ExternalOK {
		return 0, false, inspectReason(r)
	}
	present := false
	for _, row := range rows {
		if row.PID == pid && !row.Defunct {
			present = true
			break
		}
	}
	if !present {
		return 0, true, ""
	}
	graph, ok := settledGraph(rows, pid, census)
	if !ok {
		return 0, false, externalTargetChanged
	}
	for id, row := range graph {
		if id != pid && row.PPID == pid {
			count++
		}
	}
	return count, false, ""
}

func sameTopology(a, b map[int]platform.RawProcess) bool {
	if len(a) != len(b) {
		return false
	}
	for pid, r := range a {
		s, ok := b[pid]
		if !ok || r.PPID != s.PPID || r.UID != s.UID || !r.Start.Equal(s.Start) || r.Defunct != s.Defunct {
			return false
		}
	}
	return true
}

func (x *externalCommands) discoverTree(ctx context.Context, p *externalCommandProof) ([]externalTreeMember, string) {
	y := *x
	// Observation may use the declaration snapshot. operationCommands supplies
	// the live catalogue boundary source for accepted operations.
	if y.boundaries == nil {
		y.boundaries = func(string) ([]string, bool) { return p.Boundaries, true }
	}
	x = &y
	c, ok := x.control.(platform.ExternalTreeControl)
	if !ok {
		return nil, externalProcessChildren
	}
	rows, r := c.Census(ctx)
	if r != platform.ExternalOK {
		return nil, inspectReason(r)
	}
	graph, ok := settledGraph(rows, p.Identity.PID, p.Observed)
	if !ok {
		return nil, externalProcessUnverified
	}
	pids := make([]int, 0, len(graph))
	for pid := range graph {
		pids = append(pids, pid)
	}
	sort.Ints(pids)
	tree := make([]externalTreeMember, 0, len(pids))
	ids := map[int]platform.ExternalIdentity{}
	for _, pid := range pids {
		row := graph[pid]
		if row.UID != x.uid {
			return nil, externalProcessUser
		}
		process, r := c.Inspect(ctx, pid)
		if r != platform.ExternalOK {
			return nil, inspectReason(r)
		}
		if process.Identity.PID != pid || process.Identity.UID != row.UID || !process.Identity.Start.Equal(row.Start) || process.Session <= 0 {
			return nil, externalTargetChanged
		}
		// Children are validated by the complete graph rather than the leaf rule.
		process.Children = 0
		if reason := x.leaf(process, p.Root, nil); reason != "" {
			return nil, reason
		}
		chain, reason := x.directories(ctx, p.Root, fileIdentity{p.RootDevice, p.RootInode}, process.CWD, fileIdentity{process.CWDDevice, process.CWDInode}, p.Boundaries)
		if reason != "" {
			return nil, reason
		}
		if pid == p.Identity.PID && (!process.Identity.Same(p.Identity) || !bytes.Equal(process.Executable, p.Executable) || !bytes.Equal(process.CWD, p.CWD) || !equalListeners(sortListeners(process.Listeners), p.Listeners) || !equalChain(chain, p.Chain)) {
			return nil, externalTargetChanged
		}
		ids[pid] = process.Identity
		tree = append(tree, externalTreeMember{Identity: process.Identity, Session: process.Session, Executable: append([]byte(nil), process.Executable...), CWD: append([]byte(nil), process.CWD...), CWDDevice: process.CWDDevice, CWDInode: process.CWDInode, Chain: chain})
	}
	for i := range tree {
		if tree[i].Identity.PID == p.Identity.PID {
			continue
		}
		tree[i].Parent = ids[graph[tree[i].Identity.PID].PPID]
		for at := tree[i].Identity.PID; at != p.Identity.PID; at = graph[at].PPID {
			tree[i].Depth++
		}
	}
	closing, r := c.Census(ctx)
	if r != platform.ExternalOK {
		return nil, inspectReason(r)
	}
	again, ok := settledGraph(closing, p.Identity.PID, p.Observed)
	if !ok || !sameTopology(graph, again) {
		return nil, externalTargetChanged
	}
	// Bind both ends of every edge across the closing topology read, including
	// exec generations and sessions which the process table does not provide.
	for _, m := range tree {
		expected := 0
		for _, child := range tree {
			if child.Parent.Same(m.Identity) {
				expected++
			}
		}
		if gone, reason := x.checkTreeMember(ctx, p, m, expected); gone || reason != "" {
			return nil, externalTargetChanged
		}
	}
	if ctx.Err() != nil {
		return nil, externalCanceled
	}
	return tree, ""
}

func memberProof(p *externalCommandProof, m externalTreeMember) *externalCommandProof {
	q := *p
	q.Identity = m.Identity
	q.Executable = m.Executable
	q.CWD = m.CWD
	q.CWDDevice = m.CWDDevice
	q.CWDInode = m.CWDInode
	q.Chain = m.Chain
	q.Tree = nil
	return &q
}

func (x *externalCommands) checkTreeMember(ctx context.Context, p *externalCommandProof, m externalTreeMember, expected int) (bool, string) {
	if ctx.Err() != nil {
		return false, externalCanceled
	}
	root, ok := x.root(p.Root)
	if !ok || root != (fileIdentity{p.RootDevice, p.RootInode}) {
		return false, externalTargetChanged
	}
	process, r := x.control.Inspect(ctx, m.Identity.PID)
	switch r {
	case platform.ExternalGone:
		return true, ""
	case platform.ExternalReplaced:
		return x.reused(ctx, m.Identity)
	case platform.ExternalOK:
	default:
		return false, inspectReason(r)
	}
	if !process.Identity.Same(m.Identity) {
		if process.Identity.Unique != 0 && process.Identity.Unique != m.Identity.Unique {
			return true, ""
		}
		return false, externalTargetChanged
	}
	if process.Children != expected {
		count, absent, why := x.settledChildren(ctx, m.Identity.PID, p.Observed)
		if absent {
			return x.ended(ctx, m.Identity)
		}
		if why != "" {
			return false, why
		}
		if count != expected {
			return false, externalDescendant
		}
	}
	if process.Identity.UID != x.uid || x.excluded(process) || process.Session != m.Session || !bytes.Equal(process.Executable, m.Executable) || !bytes.Equal(process.CWD, m.CWD) || process.CWDDevice != m.CWDDevice || process.CWDInode != m.CWDInode {
		return false, externalTargetChanged
	}
	return false, x.descendant(ctx, memberProof(p, m))
}

// checkTree takes two closing topology reads around member inspection. Expected
// reparenting is allowed only when the accepted parent is positively gone.
// Non-frozen settled children of surviving accepted identities stop signals.
// The frozen cutoff excludes young subtrees and any children spawned during
// termination. They count toward the census bound and never receive a signal.
func (x *externalCommands) checkTree(ctx context.Context, p *externalCommandProof, initial bool) (map[int]bool, string) {
	c, ok := x.control.(platform.ExternalTreeControl)
	if !ok {
		return nil, externalUnavailable
	}
	gone := map[int]bool{}
	members := map[int]externalTreeMember{}
	for _, m := range p.Tree {
		members[m.Identity.PID] = m
	}
	for pass := 0; pass < 2; pass++ {
		rows, r := c.Census(ctx)
		if r != platform.ExternalOK {
			return nil, inspectReason(r)
		}
		all := map[int]platform.RawProcess{}
		for _, row := range rows {
			if _, dup := all[row.PID]; dup {
				return nil, externalTargetChanged
			}
			all[row.PID] = row
		}
		// Resolve accepted exits before counting surviving frozen children.
		// A census row can still describe an accepted worker that just ended.
		for _, m := range p.Tree {
			ended, reason := x.ended(ctx, m.Identity)
			if reason != "" {
				return nil, reason
			}
			gone[m.Identity.PID] = ended
			if initial && ended {
				return nil, externalTargetChanged
			}
		}
		for _, m := range p.Tree {
			expected := 0
			for _, child := range p.Tree {
				if child.Parent.Same(m.Identity) && !gone[child.Identity.PID] {
					expected++
				}
			}
			for {
				ended, reason := x.checkTreeMember(ctx, p, m, expected)
				if reason == externalDescendant {
					// A worker can end after the exit pass too. Retry only
					// when positive absence decreases the accepted count.
					// The count decreases monotonically, bounding retries.
					remaining := 0
					for _, child := range p.Tree {
						if !child.Parent.Same(m.Identity) || gone[child.Identity.PID] {
							continue
						}
						ended, why := x.ended(ctx, child.Identity)
						if why != "" {
							return nil, why
						}
						gone[child.Identity.PID] = ended
						if initial && ended {
							return nil, externalTargetChanged
						}
						if !ended {
							remaining++
						}
					}
					if remaining < expected {
						expected = remaining
						continue
					}
				}
				if reason != "" {
					return nil, reason
				}
				gone[m.Identity.PID] = ended
				if initial && ended {
					return nil, externalTargetChanged
				}
				break
			}
		}
		// Reparented accepted branches share one total examination budget.
		examined := map[int]bool{}
		for _, m := range p.Tree {
			if gone[m.Identity.PID] {
				continue
			}
			graph, ok := reachable(rows, m.Identity.PID)
			if !ok {
				return nil, externalTargetChanged
			}
			for pid := range graph {
				examined[pid] = true
			}
			if len(examined) > maxExternalTree {
				return nil, externalTargetChanged
			}
			graph, ok = filterSettledGraph(graph, m.Identity.PID, p.Observed)
			if !ok {
				return nil, externalTargetChanged
			}
			for pid := range graph {
				if _, accepted := members[pid]; !accepted {
					return nil, externalDescendant
				}
			}
		}
		for _, row := range rows {
			if row.Defunct {
				continue
			}
			if parent, accepted := members[row.PPID]; accepted && !gone[row.PPID] {
				child, accepted := members[row.PID]
				if accepted && gone[row.PID] && row.UID == child.Identity.UID && row.Start.Equal(child.Identity.Start) {
					continue
				}
				if !accepted && row.Start.After(p.Observed.Add(-externalTreeSettle)) {
					continue
				}
				if !accepted || row.UID != child.Identity.UID || !row.Start.Equal(child.Identity.Start) || !child.Parent.Same(parent.Identity) {
					return nil, externalDescendant
				}
			}
		}
		for _, m := range p.Tree {
			if gone[m.Identity.PID] {
				continue
			}
			row, ok := all[m.Identity.PID]
			if !ok || row.Defunct || row.UID != m.Identity.UID || !row.Start.Equal(m.Identity.Start) {
				return nil, externalTargetChanged
			}
			if m.Depth > 0 && (initial || !gone[m.Parent.PID]) && row.PPID != m.Parent.PID {
				return nil, externalTargetChanged
			}
		}
	}
	if ctx.Err() != nil {
		return nil, externalCanceled
	}
	return gone, ""
}

func (x *externalCommands) terminateTree(ctx context.Context, p *externalCommandProof, t externalCommandTiming) externalCommandReport {
	report := externalCommandReport{State: StateUnknown}
	op, cancel, grace, deadline, expired := x.operationWindow(ctx, t)
	defer cancel()
	y := x.bounded(expired)
	fail := func(reason string) externalCommandReport {
		if ctx.Err() != nil {
			report.State, report.Reason = StateUnknown, externalCanceled
		} else if reason == externalCanceled {
			report.State, report.Reason = StateUnknown, externalUnknown
		} else {
			report.Reason = reason
		}
		return report
	}
	gone, reason := y.checkTree(op, p, true)
	if reason != "" {
		return fail(reason)
	}
	if _, why := y.verifyEndpointsOwner(op, p.Identity.PID, p.Endpoints); why != "" {
		if why == externalCanceled {
			return fail(externalCanceled)
		}
		return fail(externalTargetChanged)
	}
	if expired() {
		return fail(externalCanceled)
	}
	signal := func(m externalTreeMember, sig platform.ExternalSignal) string {
		if gone[m.Identity.PID] {
			return ""
		}
		if sig != platform.ExternalTerminate {
			var why string
			gone, why = y.checkTree(op, p, false)
			if why != "" {
				return why
			}
			if gone[m.Identity.PID] {
				return ""
			}
		}
		// The target gets the last full confinement check before the native
		// identity-bound signal, which independently rejects a racing exec.
		if sig == platform.ExternalTerminate {
			process, r := y.control.Inspect(op, m.Identity.PID)
			switch r {
			case platform.ExternalOK:
				if !process.Identity.Same(m.Identity) {
					if process.Identity.Unique != 0 && process.Identity.Unique != m.Identity.Unique {
						gone[m.Identity.PID] = true
						return ""
					}
					return externalTargetChanged
				}
				if !equalListeners(sortListeners(process.Listeners), p.Listeners) {
					return externalTargetChanged
				}
			case platform.ExternalGone:
				gone[m.Identity.PID] = true
				return ""
			case platform.ExternalReplaced:
				ended, why := y.reused(op, m.Identity)
				if why != "" {
					return why
				}
				if ended {
					gone[m.Identity.PID] = true
					return ""
				}
				return externalTargetChanged
			default:
				return inspectReason(r)
			}
		}
		expected := 0
		for _, child := range p.Tree {
			if child.Parent.Same(m.Identity) && !gone[child.Identity.PID] {
				expected++
			}
		}
		ended, why := y.checkTreeMember(op, p, m, expected)
		if why != "" {
			return why
		}
		if ended {
			gone[m.Identity.PID] = true
			return ""
		}
		if sig == platform.ExternalTerminate && m.Identity.PID == p.Identity.PID {
			if _, why := y.verifyEndpointsOwner(op, p.Identity.PID, p.Endpoints); why != "" {
				if why == externalCanceled {
					return externalCanceled
				}
				return externalTargetChanged
			}
		}
		if expired() {
			return externalCanceled
		}
		ended, why = y.signalIdentity(op, m.Identity, sig)
		if why != "" {
			return why
		}
		if ended {
			gone[m.Identity.PID] = true
		} else if sig == platform.ExternalTerminate {
			report.Terminated = true
		} else {
			report.Killed = true
		}
		return ""
	}
	var leader externalTreeMember
	for _, m := range p.Tree {
		if m.Identity.Same(p.Identity) {
			leader = m
		}
	}
	if reason = signal(leader, platform.ExternalTerminate); reason != "" {
		return fail(reason)
	}
	killed := false
	for !expired() {
		gone, reason = y.checkTree(op, p, false)
		if reason != "" {
			return fail(reason)
		}
		if gone[p.Identity.PID] {
			break
		}
		if !killed && !x.clock.Now().Before(grace) {
			if reason = signal(leader, platform.ExternalKill); reason != "" {
				return fail(reason)
			}
			killed = true
			continue
		}
		limit := deadline
		if !killed {
			limit = grace
		}
		d := limit.Sub(x.clock.Now())
		if d > t.Poll {
			d = t.Poll
		}
		if d > 0 {
			x.clock.Wait(op, d)
		}
	}
	if !gone[p.Identity.PID] {
		report.State = StateFailed
		return fail(externalSurvived)
	}
	order := cloneTree(p.Tree)
	sort.Slice(order, func(i, j int) bool {
		if order[i].Depth != order[j].Depth {
			return order[i].Depth > order[j].Depth
		}
		return order[i].Identity.PID < order[j].Identity.PID
	})
	for _, m := range order {
		if m.Depth == 0 {
			continue
		}
		if reason = signal(m, platform.ExternalKill); reason != "" {
			return fail(reason)
		}
	}
	allGone := func() bool {
		for _, m := range p.Tree {
			if !gone[m.Identity.PID] {
				return false
			}
		}
		return true
	}
	report.Ended = allGone()
	for !expired() {
		if !report.Ended {
			gone, reason = y.checkTree(op, p, false)
			if reason != "" {
				return fail(reason)
			}
			report.Ended = allGone()
		}
		if report.Ended && !expired() {
			report.Vacant, report.Occupied = y.absence(op, p.Endpoints)
			if report.Vacant && !expired() {
				return vacancyReport(ctx, report)
			}
			report.Vacant = false
		}
		d := min(t.Poll, deadline.Sub(x.clock.Now()))
		if d > 0 {
			x.clock.Wait(op, d)
		}
	}
	if report.Ended {
		return vacancyReport(ctx, report)
	}
	report.State = StateFailed
	return fail(externalSurvived)
}

type boundedTreeControl struct{ boundedControl }

func (b boundedTreeControl) Census(ctx context.Context) ([]platform.RawProcess, platform.ExternalResult) {
	if b.expired() {
		return nil, platform.ExternalCanceled
	}
	c, ok := b.ExternalControl.(platform.ExternalTreeControl)
	if !ok {
		return nil, platform.ExternalIncompatible
	}
	rows, r := c.Census(ctx)
	if b.expired() {
		return nil, platform.ExternalCanceled
	}
	return rows, r
}

// Tree reconciliation deliberately proves only the recorded identities and
// declared endpoints absent. It never reconstructs or signals a current tree.
func (x *externalCommands) reconcileTree(ctx context.Context, ids []platform.ExternalIdentity, endpoints []externalCommandEndpoint) externalCommandReport {
	return x.reconcileIdentities(ctx, ids, endpoints)
}

// validFrozenTree refuses malformed or noncanonical graphs even when a caller
// supplies their matching digest. Parent identities bind both ends of edges.
func (x *externalCommands) validFrozenTree(p *externalCommandProof) bool {
	if len(p.Tree) == 0 {
		return true
	}
	if len(p.Tree) < 2 || len(p.Tree) > maxExternalTree {
		return false
	}
	members := map[int]externalTreeMember{}
	last := 0
	roots := 0
	for _, m := range p.Tree {
		if m.Identity.PID <= last || m.Identity.UID != x.uid || x.excluded(platform.ExternalProcess{Identity: m.Identity, Executable: m.Executable}) || m.Identity.Unique == 0 || m.Identity.Start.IsZero() || m.Session <= 0 || len(m.Executable) == 0 || !frozenChain(memberProof(p, m)) {
			return false
		}
		last = m.Identity.PID
		members[last] = m
		if m.Identity.Same(p.Identity) {
			if m.Depth != 0 || m.Parent != (platform.ExternalIdentity{}) || !bytes.Equal(m.Executable, p.Executable) || !bytes.Equal(m.CWD, p.CWD) || m.CWDDevice != p.CWDDevice || m.CWDInode != p.CWDInode || !equalChain(m.Chain, p.Chain) {
				return false
			}
			roots++
		}
	}
	if roots != 1 {
		return false
	}
	for _, m := range p.Tree {
		if m.Identity.Same(p.Identity) {
			continue
		}
		parent, ok := members[m.Parent.PID]
		if !ok || !parent.Identity.Same(m.Parent) || m.Depth != parent.Depth+1 || m.Depth >= len(p.Tree) {
			return false
		}
	}
	return true
}
