//go:build unix

package control

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/netip"
	"path/filepath"
	"strconv"

	"github.com/jochenrieger/aid/internal/adapters"
)

const (
	receiptSchema = "aid.control.receipt/v1"
	epochSchema   = "aid.control.epoch/v1"

	// stageAccepted: the action was accepted and nothing was spawned yet.
	stageAccepted = "accepted"
	// stageIntent: a first spawn is imminent or happened without a record
	// of its process. Nothing can exclude a live unrecorded child.
	stageIntent     = "intent"
	stageOwned      = "owned"      // a child or manager resource exists
	stageUnresolved = "unresolved" // ownership could not be settled
)

// receipt is the small private record of one run. It exists from the start
// intent until the run is proven gone. After a supervisor restart it only
// marks the run unresolved: no stop authority is ever derived from it. The
// recorded process and container identities serve the operator's
// reconciliation as evidence of absence, nothing else.
type receipt struct {
	Schema     string         `json:"schema"`
	ID         string         `json:"id"`
	RunID      string         `json:"run_id"`
	Epoch      string         `json:"epoch"`
	Revision   uint64         `json:"next_revision"`
	Stage      string         `json:"stage"`
	Manager    string         `json:"manager"`
	StartedAt  string         `json:"started_at"`
	Children   []childReceipt `json:"children"`
	Engine     string         `json:"engine,omitempty"`
	Containers []string       `json:"containers,omitempty"`
	Reason     string         `json:"reason,omitempty"`
	// Pending names a spawn that was announced and whose process is not
	// recorded yet. While it is set, an unrecorded child may exist.
	Pending string `json:"pending,omitempty"`
	// Root, Kind, RecordKey and SurfaceID identify the run independently of
	// any current declaration or enrollment: the canonical root it reserves,
	// how its processes are owned, and the names it is listed under while
	// unresolved. They are identity, never configuration: no command or
	// environment is stored, and no address but a leaf's endpoints below. A
	// receipt of an earlier version has none of them and is resolved through
	// its enrollment record.
	Root      string `json:"root,omitempty"`
	Kind      string `json:"kind,omitempty"`
	RecordKey string `json:"record_key,omitempty"`
	SurfaceID string `json:"surface_id,omitempty"`
	// Name is the DDEV project name of a manager run: identity that lets
	// reconciliation observe the project once no record names it any more.
	Name string `json:"ddev_name,omitempty"`
	// Purpose separates an explicit Stop of a project this supervisor did not
	// start from a run it started. Absent means a start, as in every receipt
	// written before the distinction existed. Neither grants authority after
	// a restart.
	Purpose string `json:"purpose,omitempty"`
	// Process and Endpoints are the exact target of an explicit Stop of a
	// command server this supervisor did not start (kind leaf): the native
	// identity of the one accepted process, and the server's declared local
	// endpoints with the listeners pinned at acceptance. They are the minimum
	// that proves absence after a restart without any current declaration,
	// and the only addresses a receipt holds. They are never authority to
	// signal: reconciliation only reads.
	Tree      []processReceipt  `json:"tree,omitempty"`
	Process   *processReceipt   `json:"process,omitempty"`
	Endpoints []endpointReceipt `json:"endpoints,omitempty"`
}

// processReceipt is one process generation exactly, as the native control
// names it: a reused PID or an exec'd program never equals it.
type processReceipt struct {
	PID     int    `json:"pid"`
	UID     int64  `json:"uid"`
	Start   int64  `json:"start"` // kernel start time, Unix nanoseconds
	Version int32  `json:"version"`
	Unique  uint64 `json:"unique"`
}

// endpointReceipt is one declared endpoint of an external command server:
// the address its absence is probed at and, while it was occupied at
// acceptance, the exact listener it was pinned to.
type endpointReceipt struct {
	URL      string `json:"url"`
	Key      string `json:"key"`
	Occupied bool   `json:"occupied"`
	Family   string `json:"family,omitempty"`
	Address  string `json:"address,omitempty"`
	Port     int    `json:"port"`
}

// Purposes of a run.
const (
	purposeStart        = ""
	purposeExternalStop = "external_stop"
)

// Ownership kinds of a run.
const (
	kindGroup   = "group"   // a direct child that leads its process group
	kindSession = "session" // an anchored session
	kindManager = "manager" // resources of a typed manager
	// kindLeaf is one process this supervisor did not start and only
	// stopped on an explicit action: no group, session or descendant of it
	// is this supervisor's.
	kindLeaf = "leaf"
	kindTree = "tree/1"
)

// receiptOf starts the receipt of a record's run with its identity. The
// manager decides the kind of ownership, whatever the record's origin.
func receiptOf(record Installed) receipt {
	out := receipt{ID: record.ID, Manager: record.Manager, Root: record.Root, Kind: kindGroup, RecordKey: record.RecordKey, SurfaceID: record.SurfaceID}
	switch {
	case record.Manager == ManagerDDEV:
		out.Kind = kindManager
		if record.DDEV != nil {
			out.Name = record.DDEV.Name
		}
	case record.sessionCommand():
		out.Kind = kindSession
	}
	return out
}

type childReceipt struct {
	Phase string `json:"phase"`
	PID   int    `json:"pid"`
	Start int64  `json:"start"`
	// Group marks a long-lived child whose whole process group must be gone
	// before the run counts as ended. For a manager's one-shot invocation
	// the leader itself must be gone; helpers it deliberately leaves behind
	// in its group are not this run's.
	Group bool `json:"group"`
	// Session marks the anchor of a session: the anchor must be gone and no
	// process may remain in the session it led.
	Session bool `json:"session,omitempty"`
}

// epochReceipt identifies the supervisor process of the current epoch. The
// dashboard's client compares the socket's peer with it.
type epochReceipt struct {
	Schema     string `json:"schema"`
	Epoch      string `json:"epoch"`
	PID        int    `json:"pid"`
	Start      int64  `json:"start"`
	Executable string `json:"executable"`
}

func randomID(prefix string) string {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		panic("control randomness unavailable")
	}
	return prefix + hex.EncodeToString(raw[:])
}

func receiptPath(directory, id string) string {
	return filepath.Join(directory, receiptsName, id+".json")
}

// writeReceipt stores only what readReceipt accepts: a receipt it could not
// read back is refused before it replaces the previous one, so the writer
// fails where the reader would, and before any spawn the write precedes.
func writeReceipt(directory string, r receipt) error {
	return writeReceiptContext(context.Background(), directory, r)
}

func writeReceiptContext(ctx context.Context, directory string, r receipt) error {
	r.Schema = receiptSchema
	if r.Children == nil {
		r.Children = []childReceipt{}
	}
	if !r.consistent() {
		return errInvalid
	}
	data, err := json.Marshal(r)
	if err != nil {
		return errWrite
	}
	return writePrivateWithinContext(ctx, receiptPath(directory, r.ID), data, maxReceiptFile)
}

func readReceipt(directory, id string) (receipt, error) {
	var r receipt
	data, err := readPrivateWithin(receiptPath(directory, id), maxReceiptFile)
	if err != nil {
		return r, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&r) != nil || r.Schema != receiptSchema || r.ID != id || !r.consistent() {
		return r, errInvalid
	}
	return r, nil
}

// Bounds of a stored receipt. A manager run records the complete container
// set of a decided observation, which the adapter admits up to its own limit,
// so the receipt admits exactly as many: every set the lifecycle can bind is
// stored whole and read back. The byte bound is the ordinary private bound
// for every other field plus room for that many container identities.
const (
	maxReceiptChildren   = 64
	maxReceiptEndpoints  = 8
	maxReceiptContainers = adapters.MaxContainers
	containerIDLength    = 64
	maxReceiptFile       = maxPrivateFile + maxReceiptContainers*(containerIDLength+3)
)

// containerID is the engine's full identity of a container, the only form
// the adapter ever reports.
func containerID(value string) bool {
	if len(value) != containerIDLength {
		return false
	}
	for _, char := range value {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}

// consistent reports whether a stored receipt's identity is bounded and
// agrees with itself: a known stage and manager, a kind and purpose that fit
// the manager, a DDEV name only for a manager run, and plain bounded values.
// An absent field of an earlier version is allowed; a contradicting one makes
// the receipt unreadable, which reserves every root until it is removed.
func (r receipt) consistent() bool {
	optional := func(value string, limit int) bool { return value == "" || plainText(value, limit) }
	switch r.Stage {
	case stageAccepted, stageIntent, stageOwned, stageUnresolved:
	default:
		return false
	}
	switch r.Manager {
	case ManagerDDEV:
		if (r.Kind != "" && r.Kind != kindManager) || (r.Name != "" && !ddevName.MatchString(r.Name)) {
			return false
		}
	case ManagerCommand:
		if (r.Kind != "" && r.Kind != kindGroup && r.Kind != kindSession && r.Kind != kindLeaf && r.Kind != kindTree) || r.Name != "" || r.Engine != "" || len(r.Containers) > 0 {
			return false
		}
	default:
		return false
	}
	switch r.Purpose {
	case purposeStart:
		if r.Kind == kindLeaf || r.Kind == kindTree {
			return false
		}
	case purposeExternalStop:
		// An explicit Stop carries its whole target from the first write.
		switch r.Manager {
		case ManagerDDEV:
			if r.Kind != kindManager || r.Name == "" || r.Root == "" || r.Engine == "" {
				return false
			}
		default:
			// A leaf has no children and no pending spawn: nothing is ever
			// spawned for it.
			if (r.Kind != kindLeaf && r.Kind != kindTree) || r.Root == "" || len(r.Endpoints) == 0 || len(r.Children) > 0 || r.Pending != "" {
				return false
			}
		}
	default:
		return false
	}
	if r.Kind == kindTree {
		if r.Process != nil || len(r.Tree) < 2 || len(r.Tree) > maxExternalTree || (r.Stage != stageAccepted && r.Stage != stageUnresolved) {
			return false
		}
		seen := map[int]bool{}
		for _, id := range r.Tree {
			if !id.valid() || seen[id.PID] {
				return false
			}
			seen[id.PID] = true
		}
	} else if len(r.Tree) > 0 || (r.Kind == kindLeaf && !r.Process.valid()) {
		return false
	}
	if r.Kind != kindLeaf && r.Kind != kindTree && (r.Process != nil || len(r.Endpoints) > 0) {
		return false
	}
	if len(r.Endpoints) > maxReceiptEndpoints {
		return false
	}
	occupied := false
	for _, endpoint := range r.Endpoints {
		if !endpoint.valid() {
			return false
		}
		occupied = occupied || endpoint.Occupied
	}
	if (r.Kind == kindLeaf || r.Kind == kindTree) && !occupied {
		return false
	}
	if (r.Root != "" && !cleanAbsolute(r.Root)) || !optional(r.RecordKey, 200) || !optional(r.SurfaceID, 100) || !optional(r.Engine, 128) ||
		!optional(r.Pending, 64) || !optional(r.Reason, 64) || len(r.Children) > maxReceiptChildren || len(r.Containers) > maxReceiptContainers {
		return false
	}
	for _, id := range r.Containers {
		if !containerID(id) {
			return false
		}
	}
	for _, child := range r.Children {
		if child.PID <= 0 || !plainText(child.Phase, 64) || (child.Session && (child.Group || r.Kind == kindGroup || r.Kind == kindManager)) {
			return false
		}
	}
	return true
}

func (p *processReceipt) valid() bool {
	return p != nil && p.PID > 1 && p.UID >= 0 && p.Start != 0 && p.Unique != 0
}

// valid accepts a literal loopback address or localhost with its port, and
// for an occupied endpoint the exact loopback listener it was pinned to.
func (e endpointReceipt) valid() bool {
	target, hostPort, err := Endpoint{URL: e.URL}.target()
	if err != nil || !plainText(e.Key, 300) || e.Port < 1 || e.Port > 65535 {
		return false
	}
	if host := target.Hostname(); host != "localhost" {
		if ip, err := netip.ParseAddr(host); err != nil || !ip.IsLoopback() {
			return false
		}
	}
	// Compare numerically, as discovery does: a declared decimal spelling such
	// as 039160 names port 39160, and the URL itself stays as declared.
	_, text, _ := net.SplitHostPort(hostPort)
	if port, err := strconv.Atoi(text); err != nil || port < 1 || port > 65535 || port != e.Port {
		return false
	}
	if !e.Occupied {
		return e.Family == "" && e.Address == ""
	}
	ip, err := netip.ParseAddr(e.Address)
	return err == nil && ip.IsLoopback() && ip.Zone() == "" && ip.String() == e.Address &&
		((e.Family == "IPv4" && ip.Is4()) || (e.Family == "IPv6" && ip.Is6() && !ip.Is4In6()))
}

func readEpoch(directory string) (epochReceipt, error) {
	var r epochReceipt
	data, err := readPrivate(filepath.Join(directory, epochName))
	if err != nil {
		return r, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&r) != nil || r.Schema != epochSchema || r.Epoch == "" || r.PID <= 0 || r.Start == 0 || !cleanAbsolute(r.Executable) {
		return r, errInvalid
	}
	return r, nil
}
