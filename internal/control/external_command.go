//go:build unix

package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/netip"
	"os"
	"slices"
	"sort"
	"strconv"
	"syscall"
	"time"

	"github.com/jochenrieger/aid/internal/platform"
)

// Explicit Stop of a command server started outside AID (plan 026). The
// first supported shape is one leaf process: the only current-user
// process holding the exact pinned loopback address of every occupied
// declared endpoint, working in the canonical project root or a directory
// below it within the same ownership boundary (plan 027), and without live
// children. Another process on a separate concrete address of the same
// port is passed over; one that may overlap the pinned address is not. Nothing here climbs to a parent, signals a group or session,
// adopts the process or follows a replacement. These helpers hold no
// state between calls; receipts, revisions and admission belong to the
// supervisor.

// Refusal and outcome reasons. The supervisor maps them to messages.
const (
	externalUnavailable       = "external-unavailable"
	externalNotCommand        = "external-not-command"
	externalEndpointInvalid   = "external-endpoint-invalid"
	externalEndpointUnknown   = "external-endpoint-unknown"
	externalEndpointVacant    = "external-endpoint-vacant"
	externalOwnerPartial      = "external-owner-partial"
	externalOwnerAmbiguous    = "external-owner-ambiguous"
	externalOwnerWildcard     = "external-owner-wildcard"
	externalOwnerUnknown      = "external-owner-unknown"
	externalOwnerMissing      = "external-owner-missing"
	externalProcessUnverified = "external-process-unverified"
	externalProcessExcluded   = "external-process-excluded"
	externalProcessUser       = "external-process-user"
	externalProcessRoot       = "external-process-root"
	externalProcessChildren   = "external-process-children"
	externalRootUnverified    = "external-root-unverified"
	externalTargetChanged     = "external-target-changed"
	externalCanceled          = "external-canceled"
	externalProofInvalid      = "external-proof-invalid"
	externalTimingInvalid     = "external-timing-invalid"
	externalDescendant        = "external-descendant"
	externalSurvived          = "external-survived"
	externalReplaced          = "external-replaced"
	externalSignalFailed      = "external-signal-failed"
	externalUnknown           = "external-unknown"
)

// externalCommandShape names the original leaf proof shape. A nonempty Tree
// binds the distinct tree/1 shape.
const externalCommandShape = "leaf/1"

// fileIdentity is a directory's device and inode.
type fileIdentity struct {
	Device int64
	Inode  uint64
}

// lstatRoot reads the identity of the project root itself. A symbolic link
// at the root is not the root.
func lstatRoot(path string) (fileIdentity, bool) {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		return fileIdentity{}, false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Ino == 0 {
		return fileIdentity{}, false
	}
	return fileIdentity{Device: int64(st.Dev), Inode: uint64(st.Ino)}, true
}

// externalClock paces termination. Wait reports false once ctx ended.
type externalClock interface {
	Now() time.Time
	Wait(ctx context.Context, d time.Duration) bool
}

type externalSystemClock struct{}

func (externalSystemClock) Now() time.Time { return time.Now() }

func (externalSystemClock) Wait(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return ctx.Err() == nil
	case <-ctx.Done():
		return false
	}
}

// externalCommandEndpoint is one declared endpoint after deduplication by
// canonical host and port. Paths on one origin share its listener.
type externalCommandEndpoint struct {
	// URL is the first declared address of this host and port in sorted
	// order; it is what the probe asks.
	URL string
	// Key is the canonical host:port: a loopback address in its shortest
	// spelling, or localhost.
	Key string
	// Occupied is false when the endpoint was positively vacant.
	Occupied bool
	// Family, Address and Port are the exact pinned listener of an
	// occupied endpoint.
	Family, Address string
	Port            int
}

// externalCommandProof is the private in-memory proof of one external
// target. It never leaves the supervisor: no wire field, log or file
// carries it.
type externalCommandProof struct {
	RecordID, Snapshot, Root string
	RootDevice               int64
	RootInode                uint64
	Identity                 platform.ExternalIdentity
	Executable, CWD          []byte
	CWDDevice                int64
	CWDInode                 uint64
	// Chain is the identity of every directory from the root, first, down
	// to the working directory, last: the root alone when the process works
	// in the root.
	Chain []fileIdentity
	// Boundaries are the declared catalogue roots strictly below the root
	// that the chain was proven free of.
	Boundaries []string
	// Listeners is every listener of the process at proof time, sorted.
	Listeners []platform.RawListener
	Endpoints []externalCommandEndpoint
	// Digest binds every field above. Observed is left out, so an unchanged
	// target keeps its digest from one refresh to the next.
	Digest   string
	Observed time.Time
	Tree     []externalTreeMember
}

// Fresh reports whether the proof is younger than maxAge.
func (p *externalCommandProof) Fresh(now time.Time, maxAge time.Duration) bool {
	return p != nil && !now.Before(p.Observed) && now.Sub(p.Observed) <= maxAge
}

// clone returns a deep copy: no byte path, listener or endpoint of the
// copy shares memory with p.
func (p *externalCommandProof) clone() *externalCommandProof {
	c := *p
	c.Tree = cloneTree(p.Tree)
	c.Executable = append([]byte(nil), p.Executable...)
	c.CWD = append([]byte(nil), p.CWD...)
	c.Chain = append([]fileIdentity(nil), p.Chain...)
	c.Boundaries = append([]string(nil), p.Boundaries...)
	c.Listeners = append([]platform.RawListener(nil), p.Listeners...)
	c.Endpoints = append([]externalCommandEndpoint(nil), p.Endpoints...)
	return &c
}

func (p *externalCommandProof) seal() { p.Digest = p.digest() }

// digest computes the binding of the proof's current fields.
func (p *externalCommandProof) digest() string {
	type listener struct {
		Family, Address string
		Port            int
	}
	listeners := []listener{}
	for _, l := range p.Listeners {
		listeners = append(listeners, listener{l.Family, l.Address, l.Port})
	}
	// An empty and an absent list bind alike, so a copy keeps its digest.
	boundaries := append([]string{}, p.Boundaries...)
	shape := externalCommandShape
	if len(p.Tree) > 0 {
		shape = "tree/1"
	}
	binding, _ := json.Marshal(struct {
		Tree                          []externalTreeMember
		Shape, Record, Snapshot, Root string
		RootDevice                    int64
		RootInode                     uint64
		PID                           int
		UID                           int64
		Start                         int64 // nanoseconds: the precision Same compares
		Version                       int32
		Unique                        uint64
		Executable, CWD               []byte
		CWDDevice                     int64
		CWDInode                      uint64
		Chain                         []fileIdentity
		Boundaries                    []string
		Listeners                     []listener
		Endpoints                     []externalCommandEndpoint
	}{p.Tree, shape, p.RecordID, p.Snapshot, p.Root, p.RootDevice, p.RootInode,
		p.Identity.PID, p.Identity.UID, p.Identity.Start.UnixNano(), p.Identity.Version, p.Identity.Unique,
		p.Executable, p.CWD, p.CWDDevice, p.CWDInode, p.Chain, boundaries, listeners, p.Endpoints})
	digest := sha256.Sum256(binding)
	return hex.EncodeToString(digest[:])
}

// frozen returns a private deep copy of an accepted proof, taken before any
// read, or nil when the copy's fields no longer produce its digest or
// cannot name a target. The copy is never resealed: a proof changed after
// its digest is refused, not repaired. The caller must not change the
// proof concurrently with the call; once the copy is taken, later changes
// to the caller's proof have no effect on the operation.
func (x *externalCommands) frozen(accepted *externalCommandProof) *externalCommandProof {
	if accepted == nil {
		return nil
	}
	p := accepted.clone()
	if p.Digest == "" || p.digest() != p.Digest || p.Observed.IsZero() {
		return nil
	}
	if !x.validFrozenTree(p) {
		return nil
	}
	id := p.Identity
	switch {
	case id.PID <= 1 || id.Unique == 0 || id.Start.IsZero() || id.UID != x.uid || len(p.Executable) == 0:
		return nil
	case !frozenChain(p):
		return nil
	case x.excluded(platform.ExternalProcess{Identity: id, Executable: p.Executable}):
		return nil
	}
	for _, endpoint := range p.Endpoints {
		if endpoint.Occupied {
			return p
		}
	}
	return nil
}

// frozenChain reports whether a proof's directory chain names its working
// directory: the root alone for the root, otherwise one identity per
// component from the root's to the working directory's, with no recorded
// catalogue root on the way.
func frozenChain(p *externalCommandProof) bool {
	names, ok := descendantNames(p.Root, string(p.CWD))
	root, cwd := fileIdentity{p.RootDevice, p.RootInode}, fileIdentity{p.CWDDevice, p.CWDInode}
	return ok && len(p.Chain) == len(names)+1 && p.Chain[0] == root && p.Chain[len(p.Chain)-1] == cwd &&
		(len(names) > 0 || root == cwd) && !boundaryOnPath(p.Root, names, p.Boundaries)
}

// externalCommandTiming bounds a termination: TERM, then KILL of the same
// identity after Grace, and no wait beyond Deadline, both measured from
// the call. Poll paces the identity and absence checks.
type externalCommandTiming struct {
	Grace, Deadline, Poll time.Duration
}

// externalCommandReport is the result of Terminate or Reconcile. State is
// StateStopped only when the accepted identity was positively found gone
// and every endpoint positively vacant.
type externalCommandReport struct {
	State  string
	Reason string
	// Terminated and Killed: the kernel accepted the signal for exactly the
	// accepted identity. Neither says that the process ended.
	Terminated, Killed bool
	// Ended: the accepted identity was positively found gone.
	Ended bool
	// Vacant: every endpoint answered as vacant afterwards. Occupied: one
	// was held afterwards, by a replacement this code never signals.
	Vacant, Occupied bool
}

// externalCommands discovers, rechecks and stops external command servers.
// The control is a dedicated native instance owned by the caller; it
// serializes its own calls. The probe establishes occupancy only:
// discovery, reconfirmation and vacancy never send an HTTP request.
type externalCommands struct {
	control platform.ExternalControl
	probe   occupier
	uid     int64
	// self lists PIDs that are never a target: the supervisor and its
	// helpers. executables lists kernel program paths that are never one.
	self        []int
	executables [][]byte
	root        func(path string) (fileIdentity, bool)
	// walk reads the directory chain of a working directory below a root.
	walk directoryWalker
	// boundaries returns the current catalogue roots strictly below a root.
	// The supervisor sets it for an accepted operation; without it no
	// working directory below the root is signalled.
	boundaries func(root string) ([]string, bool)
	// exactUnbound proves no process of any UID holds the exact loopback
	// (family, address, port) when attributing a same-family wildcard socket.
	exactUnbound func(family, address string, port int) bool
	clock        externalClock
}

func newExternalCommands(control platform.ExternalControl, probe occupier, uid int64, self []int, executables [][]byte) *externalCommands {
	return &externalCommands{control: control, probe: probe, uid: uid, self: self, executables: executables, root: lstatRoot, walk: walkDirectories, exactUnbound: systemExactLoopbackUnbound, clock: externalSystemClock{}}
}

func (x *externalCommands) exactLoopbackFree(family, address string, port int) bool {
	if x == nil || x.exactUnbound == nil {
		return false
	}
	return x.exactUnbound(family, address, port)
}

// systemExactLoopbackUnbound proves that no process of any UID on this host
// holds the exact loopback (family, address, port). It binds a non-listening
// socket with SO_REUSEADDR (never SO_REUSEPORT) and closes it immediately.
// When only a wildcard socket (0.0.0.0 or ::) holds the port, binding the
// more-specific loopback address succeeds; if any process of any UID holds
// that exact loopback address, bind fails with EADDRINUSE.
func systemExactLoopbackUnbound(family, address string, port int) bool {
	ip, err := netip.ParseAddr(address)
	if err != nil || !ip.IsLoopback() || ip.Zone() != "" || port < 1 || port > 65535 {
		return false
	}
	var fd int
	var sa syscall.Sockaddr
	switch {
	case family == "IPv4" && ip.Is4():
		fd, err = syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
		if err != nil {
			return false
		}
		sa = &syscall.SockaddrInet4{Port: port, Addr: ip.As4()}
	case family == "IPv6" && ip.Is6() && !ip.Is4In6():
		fd, err = syscall.Socket(syscall.AF_INET6, syscall.SOCK_STREAM, 0)
		if err != nil {
			return false
		}
		if err = syscall.SetsockoptInt(fd, syscall.IPPROTO_IPV6, syscall.IPV6_V6ONLY, 1); err != nil {
			syscall.Close(fd)
			return false
		}
		sa = &syscall.SockaddrInet6{Port: port, Addr: ip.As16()}
	default:
		return false
	}
	defer syscall.Close(fd)
	syscall.CloseOnExec(fd)
	if err = syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1); err != nil {
		return false
	}
	return syscall.Bind(fd, sa) == nil
}

// endpoints deduplicates the record's own surface endpoints by canonical
// host and port. Only literal loopback addresses and localhost qualify.
func externalEndpoints(record Installed) ([]externalCommandEndpoint, bool) {
	if record.source == nil || len(record.source.own) == 0 {
		return nil, false
	}
	urls := []string{}
	for _, endpoint := range record.source.own {
		urls = append(urls, endpoint.URL)
	}
	sort.Strings(urls)
	seen := map[string]bool{}
	out := []externalCommandEndpoint{}
	for _, address := range urls {
		target, hostPort, err := Endpoint{URL: address}.target()
		if err != nil {
			return nil, false
		}
		_, portText, _ := net.SplitHostPort(hostPort)
		port, err := strconv.Atoi(portText)
		if err != nil || port < 1 || port > 65535 {
			return nil, false
		}
		host := target.Hostname()
		if host != "localhost" {
			ip := net.ParseIP(host)
			if ip == nil || !ip.IsLoopback() {
				return nil, false
			}
			host = ip.String()
		}
		key := net.JoinHostPort(host, portText)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, externalCommandEndpoint{URL: address, Key: key, Port: port})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, true
}

// pinnedListener returns the exact listener an occupied probe was pinned
// to. A literal host must be the address that answered.
func pinnedListener(endpoint externalCommandEndpoint, pinned string) (family, address string, ok bool) {
	ip, err := netip.ParseAddr(pinned)
	if err != nil || !ip.IsLoopback() || ip.Zone() != "" {
		return "", "", false
	}
	ip = ip.Unmap()
	host, _, _ := net.SplitHostPort(endpoint.Key)
	if host != "localhost" && host != ip.String() {
		return "", "", false
	}
	if ip.Is4() {
		return "IPv4", ip.String(), true
	}
	return "IPv6", ip.String(), true
}

const (
	listenerDisjoint = iota
	listenerExact
	listenerWildcard
	// listenerOverlap marks a cross-family or IPv4-mapped wildcard (such as
	// IPv6 :: or ::ffff:0.0.0.0 against an IPv4 endpoint) that may overlap the
	// endpoint depending on IPV6_V6ONLY but never proves positive IPv4 coverage.
	listenerOverlap
)

// classifyListener classifies one listener on an occupied endpoint's port
// against the pinned loopback address. Positive attribution requires an exact
// loopback match or a matching same-family wildcard (0.0.0.0 for IPv4, :: for
// IPv6). Cross-family IPv6 :: or ::ffff:0.0.0.0 against IPv4 is classified as
// listenerOverlap so it blocks competing attribution without ever being
// credited as positive IPv4 coverage. Malformed, zoned, non-unicast,
// family-inconsistent or non-wildcard IPv4-mapped addresses are refused as
// externalOwnerUnknown.
func classifyListener(l platform.RawListener, endpoint externalCommandEndpoint) (int, string) {
	pinned, pinnedErr := netip.ParseAddr(endpoint.Address)
	ip, err := netip.ParseAddr(l.Address)
	if pinnedErr != nil || err != nil || ip.Zone() != "" {
		return listenerDisjoint, externalOwnerUnknown
	}
	if ip.Unmap().IsUnspecified() {
		switch {
		case l.Family == "IPv4" && ip.Is4():
			if endpoint.Family == "IPv4" {
				return listenerWildcard, ""
			}
			return listenerDisjoint, ""
		case l.Family == "IPv6" && ip.Is6() && !ip.Is4In6():
			if endpoint.Family == "IPv6" {
				return listenerWildcard, ""
			}
			// Dual-stack IPV6_V6ONLY state is not proven: never credit IPv6 ::
			// as positive IPv4 coverage, but treat it as a potential overlap.
			return listenerOverlap, ""
		case l.Family == "IPv6" && ip.Is4In6():
			if endpoint.Family == "IPv4" {
				return listenerOverlap, ""
			}
			return listenerDisjoint, ""
		default:
			return listenerDisjoint, externalOwnerUnknown
		}
	}
	switch {
	case l.Family == "IPv4" && ip.Is4():
	case l.Family == "IPv6" && ip.Is6() && !ip.Is4In6():
	default:
		return listenerDisjoint, externalOwnerUnknown
	}
	if !ip.IsGlobalUnicast() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
		return listenerDisjoint, externalOwnerUnknown
	}
	if l.Family == endpoint.Family && l.Port == endpoint.Port && ip == pinned {
		return listenerExact, ""
	}
	return listenerDisjoint, ""
}

// endpointOwner selects the one unambiguous process holding the listener of an
// occupied endpoint from the complete census of its port. A listener on a
// separate concrete address is passed over. A single process holding an exact
// loopback or matching same-family wildcard (0.0.0.0 for IPv4, :: for IPv6)
// listener is accepted when no competing process holds an exact, wildcard, or
// potentially overlapping listener. viaWildcard is true whenever attribution
// relied on a wildcard socket (requiring the caller to also prove cross-UID
// exact-loopback vacancy).
func endpointOwner(owners []platform.ExternalOwner, endpoint externalCommandEndpoint) (owner int, viaWildcard bool, reason string) {
	exactOwner := 0
	wildcardOwner := 0
	overlapOwner := 0
	for _, o := range owners {
		for _, l := range o.Listeners {
			if l.Port != endpoint.Port {
				return 0, false, externalOwnerUnknown
			}
			kind, why := classifyListener(l, endpoint)
			if why != "" {
				return 0, false, why
			}
			switch kind {
			case listenerExact:
				if exactOwner != 0 && exactOwner != o.PID {
					return 0, false, externalOwnerAmbiguous
				}
				exactOwner = o.PID
			case listenerWildcard:
				if wildcardOwner != 0 && wildcardOwner != o.PID {
					return 0, false, externalOwnerWildcard
				}
				wildcardOwner = o.PID
			case listenerOverlap:
				if overlapOwner != 0 && overlapOwner != o.PID {
					return 0, false, externalOwnerWildcard
				}
				overlapOwner = o.PID
			}
		}
	}
	if exactOwner != 0 {
		if (wildcardOwner != 0 && wildcardOwner != exactOwner) || (overlapOwner != 0 && overlapOwner != exactOwner) {
			return 0, false, externalOwnerWildcard
		}
		return exactOwner, false, ""
	}
	if wildcardOwner != 0 {
		if overlapOwner != 0 && overlapOwner != wildcardOwner {
			return 0, false, externalOwnerWildcard
		}
		return wildcardOwner, true, ""
	}
	if overlapOwner != 0 {
		return 0, false, externalOwnerWildcard
	}
	return 0, false, externalOwnerMissing
}

// verifyEndpointsOwner runs a fresh port census across all occupied endpoints
// and verifies that expectedPID (or a single unambiguous owner when
// expectedPID == 0) still owns every occupied endpoint, including cross-UID
// exact-loopback vacancy whenever wildcard attribution is used.
func (x *externalCommands) verifyEndpointsOwner(ctx context.Context, expectedPID int, endpoints []externalCommandEndpoint) (int, string) {
	owner := expectedPID
	census := map[int][]platform.ExternalOwner{}
	for _, endpoint := range endpoints {
		if !endpoint.Occupied {
			continue
		}
		owners, read := census[endpoint.Port]
		if !read {
			var r platform.ExternalResult
			owners, r = x.control.ListenerOwners(ctx, endpoint.Port)
			switch r {
			case platform.ExternalOK:
			case platform.ExternalCanceled:
				return 0, externalCanceled
			default:
				return 0, externalOwnerPartial
			}
			census[endpoint.Port] = owners
		}
		pid, viaWildcard, reason := endpointOwner(owners, endpoint)
		switch {
		case reason != "":
			return 0, reason
		case owner != 0 && pid != owner:
			if expectedPID != 0 {
				return 0, externalTargetChanged
			}
			return 0, externalOwnerAmbiguous
		}
		if viaWildcard && !x.exactLoopbackFree(endpoint.Family, endpoint.Address, endpoint.Port) {
			return 0, externalOwnerWildcard
		}
		owner = pid
	}
	if owner <= 1 {
		return 0, externalOwnerMissing
	}
	return owner, ""
}

func sortListeners(listeners []platform.RawListener) []platform.RawListener {
	out := append([]platform.RawListener{}, listeners...)
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Family != b.Family {
			return a.Family < b.Family
		}
		if a.Address != b.Address {
			return a.Address < b.Address
		}
		return a.Port < b.Port
	})
	return out
}

func (x *externalCommands) excluded(process platform.ExternalProcess) bool {
	for _, pid := range x.self {
		if pid == process.Identity.PID {
			return true
		}
	}
	for _, path := range x.executables {
		if bytes.Equal(path, process.Executable) {
			return true
		}
	}
	return false
}

func inspectReason(r platform.ExternalResult) string {
	if r == platform.ExternalCanceled {
		return externalCanceled
	}
	return externalProcessUnverified
}

// Discover establishes the proof of the record's external target from
// fresh reads: the current declaration in record, the root's identity, a
// pinned probe of every endpoint, the listener census of every occupied
// port and one bracketed inspection of the single owner. ctx bounds every
// read and must carry the caller's deadline. Readiness plays no part: at
// least one endpoint must be occupied, a vacant health address is allowed.
func (x *externalCommands) Discover(ctx context.Context, record Installed) (*externalCommandProof, string) {
	return x.discoverAt(ctx, record, time.Time{}, nil)
}

func (x *externalCommands) discoverAt(ctx context.Context, record Installed, censusTime time.Time, observations map[string]occupancy) (*externalCommandProof, string) {
	if x == nil || x.control == nil || x.probe == nil {
		return nil, externalUnavailable
	}
	if record.Manager != ManagerCommand || record.source == nil || !cleanAbsolute(record.Root) || !cleanAbsolute(record.Cwd) || !within(record.Root, record.Cwd) {
		return nil, externalNotCommand
	}
	endpoints, ok := externalEndpoints(record)
	if !ok {
		return nil, externalEndpointInvalid
	}
	root, ok := x.root(record.Root)
	if !ok {
		return nil, externalRootUnverified
	}
	occupied := 0
	for i := range endpoints {
		if ctx.Err() != nil {
			return nil, externalCanceled
		}
		result := observations[endpoints[i].URL]
		if observations == nil {
			result = x.probe.Occupy(ctx, Endpoint{ID: "address", URL: endpoints[i].URL, Phase: PhaseCommand})
		}
		if ctx.Err() != nil {
			return nil, externalCanceled
		}
		if !result.Known {
			return nil, externalEndpointUnknown
		}
		if !result.Occupied {
			continue
		}
		family, address, ok := pinnedListener(endpoints[i], result.Pinned)
		if !ok {
			return nil, externalEndpointUnknown
		}
		endpoints[i].Occupied, endpoints[i].Family, endpoints[i].Address = true, family, address
		occupied++
	}
	if occupied == 0 {
		return nil, externalEndpointVacant
	}
	owner, reason := x.verifyEndpointsOwner(ctx, 0, endpoints)
	if reason != "" {
		return nil, reason
	}
	process, r := x.control.Inspect(ctx, owner)
	if r != platform.ExternalOK {
		return nil, inspectReason(r)
	}
	leafProcess := process
	leafProcess.Children = 0
	if reason := x.leaf(leafProcess, record.Root, endpoints); reason != "" {
		return nil, reason
	}
	if process.Children > 0 {
		if _, ok := x.control.(platform.ExternalTreeControl); !ok {
			return nil, externalProcessChildren
		}
	}
	// The working directory is proven after the native inspection, from the
	// root down, against the catalogue roots of the current declaration.
	boundaries := append([]string{}, record.source.boundaries...)
	chain, reason := x.directories(ctx, record.Root, root, process.CWD, fileIdentity{process.CWDDevice, process.CWDInode}, boundaries)
	if reason != "" {
		return nil, reason
	}
	// The root is read again after the process: a root replaced meanwhile
	// is not the root the process was compared with.
	if again, ok := x.root(record.Root); !ok || again != root {
		return nil, externalRootUnverified
	}
	if ctx.Err() != nil {
		return nil, externalCanceled
	}
	proof := &externalCommandProof{
		RecordID: record.ID, Snapshot: record.Snapshot, Root: record.Root, RootDevice: root.Device, RootInode: root.Inode,
		Identity: process.Identity, Executable: append([]byte{}, process.Executable...), CWD: append([]byte{}, process.CWD...),
		CWDDevice: process.CWDDevice, CWDInode: process.CWDInode, Chain: chain, Boundaries: boundaries,
		Listeners: sortListeners(process.Listeners), Endpoints: endpoints, Observed: x.clock.Now(),
	}
	if !censusTime.IsZero() {
		proof.Observed = censusTime
	}
	if _, capable := x.control.(platform.ExternalTreeControl); capable && process.Children > 0 {
		tree, reason := x.discoverTree(ctx, proof)
		if reason != "" {
			return nil, reason
		}
		if len(tree) > 1 {
			proof.Tree = tree
		}
	}
	proof.seal()
	return proof, ""
}

// leaf checks one inspected process against the root and the pinned
// endpoints: current user, not excluded, working in the root or a canonical
// path below it, no live children and holding every pinned listener with
// only concrete addresses on its ports. The working directory's identity is
// proven separately by directories.
func (x *externalCommands) leaf(process platform.ExternalProcess, root string, endpoints []externalCommandEndpoint) string {
	_, below := descendantNames(root, string(process.CWD))
	switch {
	case process.Identity.PID <= 1 || process.Identity.Unique == 0 || process.Identity.Start.IsZero() || len(process.Executable) == 0:
		return externalProcessUnverified
	case x.excluded(process):
		return externalProcessExcluded
	case process.Identity.UID != x.uid:
		return externalProcessUser
	case !below:
		return externalProcessRoot
	case process.Children != 0:
		return externalProcessChildren
	}
	for _, endpoint := range endpoints {
		if !endpoint.Occupied {
			continue
		}
		matched := false
		for _, l := range process.Listeners {
			if l.Port != endpoint.Port {
				continue
			}
			kind, reason := classifyListener(l, endpoint)
			if reason != "" {
				return reason
			}
			matched = matched || kind == listenerExact || kind == listenerWildcard
		}
		if !matched {
			return externalTargetChanged
		}
	}
	return ""
}

// Reconfirm repeats Discover for the record and requires the digest of the
// accepted proof. The accepted proof is copied and validated against its
// digest before any read; a proof changed after its digest is refused with
// external-proof-invalid. A changed target or another process is a
// refusal; it is never taken in the accepted one's place.
func (x *externalCommands) Reconfirm(ctx context.Context, record Installed, accepted *externalCommandProof) (*externalCommandProof, string) {
	if x == nil {
		return nil, externalUnavailable
	}
	frozen := x.frozen(accepted)
	if frozen == nil {
		return nil, externalProofInvalid
	}
	proof, reason := x.discoverAt(ctx, record, frozen.Observed, nil)
	if reason != "" {
		return nil, reason
	}
	if proof.Digest != frozen.Digest {
		return nil, externalTargetChanged
	}
	return proof, ""
}

// recheck verifies the accepted proof immediately before a signal from
// fresh reads of the root and the process, never the current declaration:
// an accepted operation keeps its frozen target. A working directory below
// the root also needs its unchanged directory chain, clear of the current
// catalogue roots. serving also requires the listener set of the proof, as
// before TERM; before KILL a server in shutdown may have closed its
// listeners. gone is true only when the accepted identity was positively
// found ended.
func (x *externalCommands) recheck(ctx context.Context, p *externalCommandProof, serving bool) (gone bool, reason string) {
	if ctx.Err() != nil {
		return false, externalCanceled
	}
	identity, ok := x.root(p.Root)
	if ctx.Err() != nil {
		return false, externalCanceled
	}
	if !ok || identity != (fileIdentity{p.RootDevice, p.RootInode}) {
		return false, externalTargetChanged
	}
	process, r := x.control.Inspect(ctx, p.Identity.PID)
	switch r {
	case platform.ExternalOK:
	case platform.ExternalGone:
		return true, ""
	case platform.ExternalReplaced:
		return x.reused(ctx, p.Identity)
	default:
		return false, inspectReason(r)
	}
	switch {
	case !process.Identity.Same(p.Identity):
		if process.Identity.Unique != p.Identity.Unique {
			return true, ""
		}
		return false, externalTargetChanged
	case !bytes.Equal(process.Executable, p.Executable), !bytes.Equal(process.CWD, p.CWD),
		process.CWDDevice != p.CWDDevice, process.CWDInode != p.CWDInode:
		return false, externalTargetChanged
	case process.Children != 0:
		count, absent, why := x.settledChildren(ctx, p.Identity.PID, p.Observed)
		if absent {
			return x.ended(ctx, p.Identity)
		}
		if why != "" {
			return false, why
		}
		if count != 0 {
			return false, externalDescendant
		}
		if serving && !equalListeners(sortListeners(process.Listeners), p.Listeners) {
			return false, externalTargetChanged
		}
	case serving && !equalListeners(sortListeners(process.Listeners), p.Listeners):
		return false, externalTargetChanged
	}
	return false, x.descendant(ctx, p)
}

// descendant rereads the directory chain of a frozen proof whose working
// directory is below the root, and the current catalogue roots below it.
// Any difference, or a read it cannot make, refuses.
func (x *externalCommands) descendant(ctx context.Context, p *externalCommandProof) string {
	names, ok := descendantNames(p.Root, string(p.CWD))
	switch {
	case !ok:
		return externalTargetChanged
	case len(names) == 0:
		return ""
	case x.boundaries == nil || x.walk == nil:
		return externalTargetChanged
	}
	current, known := x.boundaries(p.Root)
	if ctx.Err() != nil {
		return externalCanceled
	}
	if !known || boundaryOnPath(p.Root, names, current) {
		return externalTargetChanged
	}
	chain, reason := x.walk(ctx, p.Root, names)
	switch {
	case ctx.Err() != nil || reason == externalCanceled:
		return externalCanceled
	case reason != "" || !equalChain(chain, p.Chain):
		return externalTargetChanged
	}
	return ""
}

func equalListeners(a, b []platform.RawListener) bool {
	return slices.Equal(a, b)
}

// reused decides a PID that now names another identity. Another unique ID
// means another process: the accepted one ended. The same unique ID with
// another version is the accepted process after an exec, which is drift,
// not an end.
func (x *externalCommands) reused(ctx context.Context, id platform.ExternalIdentity) (gone bool, reason string) {
	process, r := x.control.Inspect(ctx, id.PID)
	switch r {
	case platform.ExternalOK:
		if process.Identity.Unique != 0 && process.Identity.Unique != id.Unique {
			return true, ""
		}
		return false, externalTargetChanged
	case platform.ExternalGone:
		return true, ""
	}
	return false, inspectReason(r)
}

// ended checks the accepted identity once.
func (x *externalCommands) ended(ctx context.Context, id platform.ExternalIdentity) (gone bool, reason string) {
	switch r := x.control.Check(ctx, id); r {
	case platform.ExternalOK:
		return false, ""
	case platform.ExternalGone:
		return true, ""
	case platform.ExternalReplaced:
		return x.reused(ctx, id)
	case platform.ExternalCanceled:
		return false, externalCanceled
	}
	return false, externalUnknown
}

// absence probes every endpoint once. vacant needs a positive vacancy of
// all of them; occupied is set when any one is held. ctx is checked before
// every probe.
func (x *externalCommands) absence(ctx context.Context, endpoints []externalCommandEndpoint) (vacant, occupied bool) {
	vacant = len(endpoints) > 0
	for _, endpoint := range endpoints {
		if ctx.Err() != nil {
			return false, occupied
		}
		result := x.probe.Occupy(ctx, Endpoint{ID: "address", URL: endpoint.URL, Phase: PhaseCommand})
		if ctx.Err() != nil || !result.Known {
			vacant = false
			continue
		}
		if result.Occupied {
			vacant, occupied = false, true
		}
	}
	return vacant, occupied
}

// Terminate stops the accepted target. Call it ONLY after the supervisor
// accepted the operation and durably recorded its intent for exactly this
// proof; it is the only call here that signals.
//
// Before any read it takes a private deep copy of the proof and validates
// it against its digest; a proof changed after its digest is refused with
// external-proof-invalid and nothing is read or signalled. The operation
// uses only that copy, so a later change to the caller's proof cannot
// retarget it.
//
// It rechecks the frozen proof, sends TERM once to the exact identity,
// waits up to Grace for the identity to end, rechecks again and sends KILL
// once to the same identity, then waits up to Deadline. A drift of root,
// executable or working directory, a live child, an exec, a failed signal
// or a read it cannot decide ends all signalling with StateUnknown. After
// the identity ended, every endpoint must answer vacant before Deadline;
// an endpoint still held is a replacement, reported as StateFailed and
// never signalled.
//
// Grace and Deadline are measured from the call. Every native call and
// probe runs under a context that ends at Deadline, every wait is clamped
// to the remaining phase, and the deadline and ctx are checked again
// before each read, wait and signal, so no signal is sent after Deadline,
// even when an earlier read returned late. An end or vacancy answered
// after Deadline or cancellation is discarded as unknown; an Ended found
// in time stays. When Deadline arrives, an
// identity last found alive is StateFailed/external-survived; a read the
// deadline cut short is StateUnknown/external-unknown. A canceled ctx is
// StateUnknown/external-canceled. Neither ever reads as ended or vacant.
func (x *externalCommands) Terminate(ctx context.Context, accepted *externalCommandProof, timing externalCommandTiming) externalCommandReport {
	report := externalCommandReport{State: StateUnknown}
	if x == nil || x.control == nil || x.probe == nil || accepted == nil {
		report.Reason = externalUnavailable
		return report
	}
	if timing.Poll <= 0 || timing.Grace <= 0 || timing.Deadline <= timing.Grace {
		report.Reason = externalTimingInvalid
		return report
	}
	p := x.frozen(accepted)
	if p == nil {
		report.Reason = externalProofInvalid
		return report
	}
	if ctx.Err() != nil {
		report.Reason = externalCanceled
		return report
	}
	if len(p.Tree) > 0 {
		return x.terminateTree(ctx, p, timing)
	}
	id := p.Identity
	op, cancel, grace, deadline, expired := x.operationWindow(ctx, timing)
	defer cancel()
	y := x.bounded(expired)

	gone, alive := false, false
	// halt ends an operation that may not go on.
	halt := func() externalCommandReport {
		switch {
		case ctx.Err() != nil:
			report.State, report.Reason = StateUnknown, externalCanceled
		case alive:
			report.State, report.Reason = StateFailed, externalSurvived
		default:
			report.State, report.Reason = StateUnknown, externalUnknown
		}
		return report
	}
	// step takes one answer about the identity; false ends the operation.
	// An end read that returned after the deadline or cancellation is no
	// proof: it ends the operation as a read cut short.
	step := func(ended bool, reason string) bool {
		if ended && expired() {
			ended, reason = false, externalCanceled
		}
		switch {
		case reason == externalCanceled:
			alive = false
			halt()
			return false
		case reason != "":
			report.State, report.Reason = StateUnknown, reason
			return false
		}
		gone, alive = ended, !ended
		return true
	}
	// wait polls the identity until it ended or until limit, never past
	// limit or the deadline.
	wait := func(limit time.Time) (ended bool, reason string) {
		for {
			now := x.clock.Now()
			if !now.Before(limit) || expired() {
				return false, ""
			}
			d := limit.Sub(now)
			if d > timing.Poll {
				d = timing.Poll
			}
			if !x.clock.Wait(op, d) {
				if ctx.Err() != nil {
					return false, externalCanceled
				}
				return false, ""
			}
			if expired() {
				return false, ""
			}
			if ended, reason := y.ended(op, id); ended || reason != "" {
				return ended, reason
			}
		}
	}
	signal := func(sig platform.ExternalSignal) (ended bool, reason string) {
		if expired() {
			return false, externalCanceled
		}
		return y.signalIdentity(op, id, sig)
	}

	if !step(y.recheck(op, p, true)) {
		return report
	}
	if !gone {
		if expired() {
			return halt()
		}
		if _, why := y.verifyEndpointsOwner(op, p.Identity.PID, p.Endpoints); why != "" {
			if why == externalCanceled && ctx.Err() == nil && expired() {
				return halt()
			}
			if why == externalCanceled {
				report.State, report.Reason = StateUnknown, externalCanceled
			} else {
				report.State, report.Reason = StateUnknown, externalTargetChanged
			}
			return report
		}
		if expired() {
			return halt()
		}
		if !step(signal(platform.ExternalTerminate)) {
			return report
		}
		report.Terminated = !gone
	}
	if !gone && !step(wait(grace)) {
		return report
	}
	if !gone {
		if expired() {
			return halt()
		}
		if !step(y.recheck(op, p, false)) {
			return report
		}
	}
	if !gone {
		// The recheck may have returned after the deadline: no late KILL.
		if expired() {
			return halt()
		}
		if !step(signal(platform.ExternalKill)) {
			return report
		}
		report.Killed = !gone
	}
	if !gone && !step(wait(deadline)) {
		return report
	}
	if !gone {
		return halt()
	}
	report.Ended = true
	for !expired() {
		report.Vacant, report.Occupied = y.absence(op, p.Endpoints)
		// A vacancy whose last probe returned after the deadline or
		// cancellation is no proof. Ended, proven in time, stays.
		if report.Vacant && expired() {
			report.Vacant = false
		}
		if report.Vacant {
			report.State, report.Reason = StateStopped, ""
			return report
		}
		if ctx.Err() != nil {
			report.Reason = externalCanceled
			return report
		}
		now := x.clock.Now()
		if expired() {
			break
		}
		d := deadline.Sub(now)
		if d > timing.Poll {
			d = timing.Poll
		}
		if !x.clock.Wait(op, d) && ctx.Err() != nil {
			report.Reason = externalCanceled
			return report
		}
	}
	return vacancyReport(ctx, report)
}

// operationWindow drives both native timeouts and the injected clock. An
// expired operation starts no further probes or native calls.
func (x *externalCommands) operationWindow(ctx context.Context, timing externalCommandTiming) (context.Context, context.CancelFunc, time.Time, time.Time, func() bool) {
	start := x.clock.Now()
	grace, deadline := start.Add(timing.Grace), start.Add(timing.Deadline)
	op, cancel := context.WithTimeout(ctx, timing.Deadline)
	expired := func() bool {
		if !x.clock.Now().Before(deadline) {
			cancel()
		}
		return op.Err() != nil
	}
	return op, cancel, grace, deadline, expired
}

func (x *externalCommands) bounded(expired func() bool) externalCommands {
	y := *x
	control := boundedControl{ExternalControl: x.control, expired: expired}
	y.control = control
	if _, ok := x.control.(platform.ExternalTreeControl); ok {
		y.control = boundedTreeControl{control}
	}
	y.probe = boundedOccupier{occupier: x.probe, expired: expired}
	return y
}

// signalIdentity classifies the native result consistently for leaf and tree
// operations. Replaced may mean the original process already ended.
func (x *externalCommands) signalIdentity(ctx context.Context, id platform.ExternalIdentity, sig platform.ExternalSignal) (bool, string) {
	switch x.control.Signal(ctx, id, sig) {
	case platform.ExternalOK:
		return false, ""
	case platform.ExternalGone:
		return true, ""
	case platform.ExternalCanceled:
		return false, externalCanceled
	case platform.ExternalReplaced:
		return x.reused(ctx, id)
	default:
		return false, externalSignalFailed
	}
}

// boundedControl refuses every call once the operation expired, so no
// read or signal starts after the deadline. An answer that the target
// ended or was replaced, returned after the deadline, is canceled: late
// evidence of an end is no proof.
type boundedControl struct {
	platform.ExternalControl
	expired func() bool
}

func (b boundedControl) ListenerOwners(ctx context.Context, port int) ([]platform.ExternalOwner, platform.ExternalResult) {
	if b.expired() {
		return nil, platform.ExternalCanceled
	}
	return b.ExternalControl.ListenerOwners(ctx, port)
}

func (b boundedControl) Inspect(ctx context.Context, pid int) (platform.ExternalProcess, platform.ExternalResult) {
	if b.expired() {
		return platform.ExternalProcess{}, platform.ExternalCanceled
	}
	process, r := b.ExternalControl.Inspect(ctx, pid)
	if r == platform.ExternalGone && b.expired() {
		return platform.ExternalProcess{}, platform.ExternalCanceled
	}
	return process, r
}

// late cancels an end answer that returned after the operation expired.
func (b boundedControl) late(r platform.ExternalResult) platform.ExternalResult {
	if (r == platform.ExternalGone || r == platform.ExternalReplaced) && b.expired() {
		return platform.ExternalCanceled
	}
	return r
}

func (b boundedControl) Check(ctx context.Context, id platform.ExternalIdentity) platform.ExternalResult {
	if b.expired() {
		return platform.ExternalCanceled
	}
	return b.late(b.ExternalControl.Check(ctx, id))
}

func (b boundedControl) Signal(ctx context.Context, id platform.ExternalIdentity, sig platform.ExternalSignal) platform.ExternalResult {
	if b.expired() {
		return platform.ExternalCanceled
	}
	return b.late(b.ExternalControl.Signal(ctx, id, sig))
}

// boundedOccupier answers unknown once the operation expired, and discards
// a vacancy answered after it.
type boundedOccupier struct {
	occupier
	expired func() bool
}

func (b boundedOccupier) Occupy(ctx context.Context, endpoint Endpoint) occupancy {
	if b.expired() {
		return occupancy{}
	}
	result := b.occupier.Occupy(ctx, endpoint)
	if result.Known && !result.Occupied && b.expired() {
		return occupancy{}
	}
	return result
}

// Reconcile settles an operation whose supervisor ended after its intent
// was recorded: one identity check and one absence pass, no signal. A
// still-live identity is StateFailed; it grants no new signal. An end or
// vacancy read after ctx ended is no proof.
func (x *externalCommands) Reconcile(ctx context.Context, identity platform.ExternalIdentity, endpoints []externalCommandEndpoint) externalCommandReport {
	return x.reconcileIdentities(ctx, []platform.ExternalIdentity{identity}, endpoints)
}

// reconcileIdentities proves only the recorded identities and endpoints
// absent. It never reconstructs a current tree or sends a signal.
func (x *externalCommands) reconcileIdentities(ctx context.Context, ids []platform.ExternalIdentity, endpoints []externalCommandEndpoint) externalCommandReport {
	report := externalCommandReport{State: StateUnknown}
	if x == nil || x.control == nil || x.probe == nil {
		report.Reason = externalUnavailable
		return report
	}
	if len(ids) == 0 {
		report.Reason = externalProofInvalid
		return report
	}
	for _, id := range ids {
		gone, reason := x.ended(ctx, id)
		switch {
		case ctx.Err() != nil:
			report.Reason = externalCanceled
			return report
		case reason != "":
			report.Reason = reason
			return report
		case !gone:
			report.State, report.Reason = StateFailed, externalSurvived
			return report
		}
	}
	report.Ended = true
	report.Vacant, report.Occupied = x.absence(ctx, endpoints)
	return vacancyReport(ctx, report)
}

func vacancyReport(ctx context.Context, report externalCommandReport) externalCommandReport {
	switch {
	case ctx.Err() != nil:
		report.Vacant = false
		report.State, report.Reason = StateUnknown, externalCanceled
	case report.Vacant:
		report.State, report.Reason = StateStopped, ""
	case report.Occupied:
		report.State, report.Reason = StateFailed, externalReplaced
	default:
		report.State, report.Reason = StateUnknown, externalEndpointUnknown
	}
	return report
}
