package names

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/jochenrieger/aid/internal/model"
)

// SchemaVersion is the version of the names envelope. It is separate from
// the snapshot schema, which the names do not change.
const SchemaVersion = "2"

// MaxTargetsPerKind bounds the target descriptors of one kind in an envelope.
const MaxTargetsPerKind = 2048

// MaxCandidateIDs bounds the current record IDs listed with one saved name.
const MaxCandidateIDs = 16

// maxFieldBytes bounds each text field of a record a name can be bound to. A
// record beyond it is refused whole and never bound by a prefix.
const maxFieldBytes = 512

const (
	scheduledSource = "launchd-definitions"
	routeSource     = "tailscale"
	processSource   = "native"
	// scheduledScope is the one definitions scope there is: the LaunchAgents
	// of the installation's own user. It is a fixed class and no path, device
	// or inode, so a key survives a reboot and a second scope cannot collide
	// with it later.
	scheduledScope = "current-user-launch-agents"
)

// The digests of a name are computed under the installation key with their
// own domains, apart from every observation ID.
const (
	keyDomain     = "names/v1/key"
	bindingDomain = "names/v1/binding"
)

// Resolution is what a cached snapshot shows for a stored name. It describes
// records, never health: no value says that a job runs, stopped or was
// removed.
type Resolution string

const (
	// Matched: exactly one record has the key and its binding is the stored
	// one. For a process entry: one or more processes run its program, and
	// each of them can be named.
	Matched Resolution = "matched"
	// Changed: exactly one record has the key and its binding differs.
	Changed Resolution = "changed"
	// Unverified: exactly one record has the key and its binding cannot be
	// read. For a process entry also: no record has the key while a listener
	// has no confirmed process or a listening process has no key, so its
	// program may be among the processes that could not be read.
	Unverified Resolution = "unverified"
	// Ambiguous: more than one record has the key.
	Ambiguous Resolution = "ambiguous"
	// NotPresent: no record of the snapshot has the key.
	NotPresent Resolution = "not-present"
)

// Resolutions is the closed set in the order the contract lists it.
var Resolutions = []Resolution{Matched, Changed, Unverified, Ambiguous, NotPresent}

// Evidence qualifies a resolution by the observation it rests on.
type Evidence string

const (
	// EvidenceCurrent: the source is fresh, every record involved belongs to
	// its current observation and, for a name without a record, that
	// observation is complete.
	EvidenceCurrent Evidence = "current"
	// EvidencePartial: no record has the key in a fresh but incomplete
	// observation, which cannot show that the record is gone.
	EvidencePartial Evidence = "partial"
	// EvidenceDated: the resolution rests on an observation that is not
	// fresh now, or on a record of an earlier one.
	EvidenceDated Evidence = "dated"
	// EvidenceUnknown: the source has no observation.
	EvidenceUnknown Evidence = "unknown"
)

// Evidences is the closed set in the order the contract lists it.
var Evidences = []Evidence{EvidenceCurrent, EvidencePartial, EvidenceDated, EvidenceUnknown}

// TargetReason says why a current record cannot be named.
type TargetReason string

const (
	// TargetUnrepresentable: the record's ID or one of its identity fields is
	// malformed, not valid UTF-8 or beyond the field bound.
	TargetUnrepresentable TargetReason = "unrepresentable"
	// TargetUnsupportedSource: the record is not from the kind's source.
	TargetUnsupportedSource TargetReason = "unsupported-source"
	// TargetFileNameUnknown: the definition has no usable filename.
	TargetFileNameUnknown TargetReason = "file-name-unknown"
	// TargetNotParsed: the file is not a present, parsed definition.
	TargetNotParsed TargetReason = "not-parsed"
	// TargetLabelUnknown: the definition declares no readable label.
	TargetLabelUnknown TargetReason = "label-unknown"
	// TargetAmbiguous: another record has the same key or the same ID. Two
	// processes of one program share a key and are not ambiguous.
	TargetAmbiguous TargetReason = "ambiguous"
	// TargetExecutableUnknown: the process has no reported executable path.
	TargetExecutableUnknown TargetReason = "executable-unknown"
	// TargetDirectoryUnknown: the process has no reported working directory.
	TargetDirectoryUnknown TargetReason = "directory-unknown"
)

// TargetReasons is the closed set in the order the contract lists it.
var TargetReasons = []TargetReason{TargetUnrepresentable, TargetUnsupportedSource, TargetFileNameUnknown, TargetNotParsed, TargetLabelUnknown, TargetAmbiguous, TargetExecutableUnknown, TargetDirectoryUnknown}

// Record is the proof of the record a name or a target descriptor refers to:
// the fields its identity was derived from, under the names the snapshot
// gives them and without a timestamp. The page compares every field with the
// record of that ID in its own validated snapshot before it shows or edits a
// name. It is served through the authenticated API only and never stored.
type Record interface{ recordID() string }

// ScheduledRecord is the proof of a scheduled definition.
type ScheduledRecord struct {
	ID       string `json:"id"`
	FileName string `json:"fileName"`
	Label    string `json:"label"`
}

// RouteRecord is the proof of a configured route: its whole configured
// identity, of which the exposure ID covers only a part.
type RouteRecord struct {
	ID           string  `json:"id"`
	SourceID     string  `json:"sourceId"`
	Scope        string  `json:"scope"`
	ScopeID      string  `json:"scopeId"`
	Host         string  `json:"host"`
	Port         int     `json:"port"`
	Mount        string  `json:"mount"`
	ListenerMode string  `json:"listenerMode"`
	TargetType   string  `json:"targetType"`
	Target       string  `json:"target"`
	Funnel       *bool   `json:"funnel"`
	Supported    bool    `json:"supported"`
	Reason       *string `json:"reason"`
}

// ProcessRecord is the proof of one process of a program: the two fields its
// identity was derived from. Several processes can carry the same pair.
type ProcessRecord struct {
	ID             string `json:"id"`
	ExecutablePath string `json:"executablePath"`
	CWD            string `json:"cwd"`
}

func (r *ScheduledRecord) recordID() string { return r.ID }
func (r *RouteRecord) recordID() string     { return r.ID }
func (r *ProcessRecord) recordID() string   { return r.ID }

// SavedName is one stored name with its resolution. Record is set for a
// matched name only; for a process entry it is the proof of the first process
// of the program in snapshot order. CandidateIDs lists the current records
// that have the key of a changed, unverified or ambiguous name, at most
// MaxCandidateIDs. Name may be empty for a process entry, which then has a
// note or a hidden choice. Hidden is the stored choice of a process entry and
// false for every other kind. The page applies it; the service hides nothing.
type SavedName struct {
	NameID       string     `json:"nameId"`
	Kind         Kind       `json:"kind"`
	Name         string     `json:"name"`
	Note         string     `json:"note"`
	Hidden       bool       `json:"hidden"`
	Revision     uint64     `json:"revision"`
	SavedAt      time.Time  `json:"savedAt"`
	Resolution   Resolution `json:"resolution"`
	Evidence     Evidence   `json:"evidence"`
	Record       Record     `json:"record"`
	CandidateIDs []string   `json:"candidateIds"`
}

// Target describes one current record of a nameable kind. A nameable target
// carries its opaque key and binding and its record proof; one that is not
// carries its reason and no part of an identity. Current says that the record
// belongs to the fresh current observation of its source: only then does an
// edit that selects it succeed. NameID is the saved name matched to it; the
// processes of one program share a key, a binding and that name.
type Target struct {
	Kind     Kind          `json:"kind"`
	RecordID string        `json:"recordId"`
	Nameable bool          `json:"nameable"`
	Reason   *TargetReason `json:"reason"`
	Current  bool          `json:"current"`
	Key      *string       `json:"key"`
	Binding  *string       `json:"binding"`
	NameID   *string       `json:"nameId"`
	Record   Record        `json:"record"`
}

// ResolvedAgainst names the cached snapshot an envelope was resolved against.
// An equal generation alone attaches no name: the page compares host, mode
// and the record proof.
type ResolvedAgainst struct {
	CollectorInstance string `json:"collectorInstance"`
	Generation        uint64 `json:"generation"`
}

// Envelope is the names response of a read, and the body of the answer to an
// accepted edit, which adds its subject (EditEnvelope). Edits are taken only
// while Available is true and Reason is nil.
type Envelope struct {
	NamesSchemaVersion string          `json:"namesSchemaVersion"`
	HostID             string          `json:"hostId"`
	Mode               string          `json:"mode"`
	Available          bool            `json:"available"`
	Reason             *Reason         `json:"reason"`
	Persistent         bool            `json:"persistent"`
	Revision           uint64          `json:"revision"`
	ResolvedAgainst    ResolvedAgainst `json:"resolvedAgainst"`
	Names              []SavedName     `json:"names"`
	Targets            []Target        `json:"targets"`
	TargetsTruncated   bool            `json:"targetsTruncated"`
}

// ErrResponseLimit reports saved names that do not fit a response alone.
var ErrResponseLimit = errors.New("response-limit")

// Resolver derives the identity of names from cached snapshots under the
// private installation key. It collects nothing and reads no host state.
type Resolver struct{ identity *model.Identity }

func NewResolver(identity *model.Identity) *Resolver { return &Resolver{identity: identity} }

// candidate is one record of a snapshot as the resolver sees it. A record
// can have a key without being nameable: a stored name still finds it.
type candidate struct {
	target  Target
	key     string
	binding string
	current bool
}

func (c *candidate) refuse(reason TargetReason) *candidate {
	c.target.Nameable, c.target.Reason, c.target.Record, c.binding = false, &reason, nil, ""
	return c
}

// sourceEvidence is the state of a kind's source at the time of resolution.
type sourceEvidence struct {
	observed *time.Time
	known    bool
	fresh    bool
	complete bool
}

// Resolved is one snapshot prepared for resolution.
type Resolved struct {
	against  ResolvedAgainst
	hostID   string
	mode     string
	records  []*candidate
	byRecord map[Kind]map[string]*candidate
	byKey    map[Kind]map[string][]*candidate
	sources  map[Kind]sourceEvidence
	// unread says that a native listener has no confirmed process or that a
	// listening process has no key: a program without a keyed record may then
	// be among the processes that could not be read.
	unread bool
}

// Resolve indexes the scheduled definitions, the routes and the listening
// processes of a cached snapshot.
// Freshness is judged at the given time and not taken from the publication:
// a snapshot that was fresh when it was published may be dated when read.
func (r *Resolver) Resolve(snapshot model.Snapshot, now time.Time) *Resolved {
	out := &Resolved{hostID: snapshot.Host.ID, mode: snapshot.Mode, byRecord: map[Kind]map[string]*candidate{}, byKey: map[Kind]map[string][]*candidate{}, sources: map[Kind]sourceEvidence{}}
	out.against = ResolvedAgainst{CollectorInstance: snapshot.CollectorInstance, Generation: snapshot.Generation}
	for _, kind := range Kinds {
		out.byRecord[kind], out.byKey[kind] = map[string]*candidate{}, map[string][]*candidate{}
	}
	out.sources[KindScheduled] = evidenceOf(snapshot.Sources, scheduledSource, now)
	out.sources[KindRoute] = evidenceOf(snapshot.Sources, routeSource, now)
	out.sources[KindProcess] = evidenceOf(snapshot.Sources, processSource, now)
	for i := range snapshot.LaunchdDefinitions {
		out.add(r.scheduled(snapshot.Mode, &snapshot.LaunchdDefinitions[i]), snapshot.LaunchdDefinitions[i].ObservedAt)
	}
	for i := range snapshot.Exposures {
		out.add(r.route(snapshot.Mode, &snapshot.Exposures[i]), snapshot.Exposures[i].ObservedAt)
	}
	// The candidates of the process kind are the native processes that a
	// listener names as its owner, which the collector does for a confirmed
	// owner only. A process without a listener gets no descriptor.
	owners := map[string]bool{}
	for i := range snapshot.Listeners {
		listener := &snapshot.Listeners[i]
		if listener.ProcessID != nil {
			owners[*listener.ProcessID] = true
		} else if listener.SourceID == processSource {
			out.unread = true
		}
	}
	for i := range snapshot.Processes {
		row := &snapshot.Processes[i]
		if row.SourceID != processSource || !owners[row.ID] {
			continue
		}
		c := r.process(snapshot.Mode, row)
		out.unread = out.unread || c.key == ""
		out.add(c, row.ObservedAt)
	}
	for _, c := range out.records {
		// Records of the process kind that share a key are the instances of one
		// program and stay nameable; for the other kinds they are ambiguous.
		if c.target.Nameable && c.target.Kind != KindProcess && len(out.byKey[c.target.Kind][c.key]) > 1 {
			c.refuse(TargetAmbiguous)
		}
		c.target.Current = c.current
		if c.target.Nameable {
			key, binding := c.key, c.binding
			c.target.Key, c.target.Binding = &key, &binding
		}
	}
	return out
}

func evidenceOf(sources []model.SourceState, id string, now time.Time) sourceEvidence {
	for _, source := range sources {
		if source.ID != id || source.ObservationTime == nil {
			continue
		}
		observed := *source.ObservationTime
		usable := source.Availability == model.OK || source.Availability == model.Partial
		age := now.Sub(observed)
		fresh := usable && source.Freshness == model.Fresh && age >= 0 && age < time.Duration(source.TTLMillis)*time.Millisecond
		return sourceEvidence{observed: &observed, known: true, fresh: fresh, complete: usable && source.Complete}
	}
	return sourceEvidence{}
}

func representable(value string) bool {
	return utf8.ValidString(value) && len(value) <= maxFieldBytes
}

// scheduled derives the logical identity of a definition: the key from the
// mode, the scope class and the relative filename, the binding from the
// declared label as well. Devices, inodes, the collector instance and the
// boot are not part of it. It stands for the user's job label and proves
// neither the executable nor its purpose.
func (r *Resolver) scheduled(mode string, row *model.LaunchdDefinition) *candidate {
	c := &candidate{target: Target{Kind: KindScheduled, RecordID: row.ID}}
	if !digestPattern.MatchString(row.ID) {
		return c.refuse(TargetUnrepresentable)
	}
	if row.SourceID != scheduledSource {
		return c.refuse(TargetUnsupportedSource)
	}
	if row.FileName == nil || *row.FileName == "" {
		return c.refuse(TargetFileNameUnknown)
	}
	if !representable(*row.FileName) {
		return c.refuse(TargetUnrepresentable)
	}
	c.key = r.identity.ID(keyDomain, mode, string(KindScheduled), scheduledScope, *row.FileName)
	if row.ParseStatus != "parsed" || row.DefinitionPresent == nil || !*row.DefinitionPresent {
		return c.refuse(TargetNotParsed)
	}
	if row.Label == nil || *row.Label == "" {
		return c.refuse(TargetLabelUnknown)
	}
	if !representable(*row.Label) {
		return c.refuse(TargetUnrepresentable)
	}
	c.binding = r.identity.ID(bindingDomain, mode, string(KindScheduled), scheduledScope, *row.FileName, *row.Label)
	c.target.Nameable, c.target.Record = true, &ScheduledRecord{ID: row.ID, FileName: *row.FileName, Label: *row.Label}
	return c
}

// route derives the identity of a configured route: the key from where it is
// served, the binding from every configured field. The exposure ID is not
// used, because it leaves the listener mode, Funnel and support out.
func (r *Resolver) route(mode string, row *model.Exposure) *candidate {
	c := &candidate{target: Target{Kind: KindRoute, RecordID: row.ID}}
	if !digestPattern.MatchString(row.ID) {
		return c.refuse(TargetUnrepresentable)
	}
	if row.SourceID != routeSource {
		return c.refuse(TargetUnsupportedSource)
	}
	for _, field := range []string{row.Scope, row.ScopeID, row.Host, row.Mount} {
		if !representable(field) {
			return c.refuse(TargetUnrepresentable)
		}
	}
	port := strconv.Itoa(row.Port)
	c.key = r.identity.ID(keyDomain, mode, string(KindRoute), row.SourceID, row.Scope, row.ScopeID, row.Host, port, row.Mount)
	// An absent Funnel flag and an absent reason are values of their own.
	funnel, reason, reasoned := "unset", "", "0"
	record := &RouteRecord{ID: row.ID, SourceID: row.SourceID, Scope: row.Scope, ScopeID: row.ScopeID, Host: row.Host, Port: row.Port, Mount: row.Mount, ListenerMode: row.ListenerMode, TargetType: row.TargetType, Target: row.Target, Supported: row.Supported}
	if row.Funnel != nil {
		value := *row.Funnel
		funnel, record.Funnel = strconv.FormatBool(value), &value
	}
	if row.Reason != nil {
		value := *row.Reason
		reason, reasoned, record.Reason = value, "1", &value
	}
	for _, field := range []string{row.ListenerMode, row.TargetType, row.Target, reason} {
		if !representable(field) {
			return c.refuse(TargetUnrepresentable)
		}
	}
	c.binding = r.identity.ID(bindingDomain, mode, string(KindRoute), row.SourceID, row.Scope, row.ScopeID, row.Host, port, row.Mount,
		row.ListenerMode, row.TargetType, row.Target, funnel, strconv.FormatBool(row.Supported), reasoned, reason)
	c.target.Nameable, c.target.Record = true, record
	return c
}

// process derives the identity of a program from a listening process: the
// kernel-reported executable path and the working directory, compared as the
// exact bytes reported. Key and binding hold the same fields under their two
// domains, because nothing else the collector observes survives a restart or
// is independent of the process's own claims. No path is keyed by a prefix.
func (r *Resolver) process(mode string, row *model.Process) *candidate {
	c := &candidate{target: Target{Kind: KindProcess, RecordID: row.ID}}
	if !digestPattern.MatchString(row.ID) {
		return c.refuse(TargetUnrepresentable)
	}
	if row.ExecutablePath == nil || *row.ExecutablePath == "" {
		return c.refuse(TargetExecutableUnknown)
	}
	if row.CWD == nil || *row.CWD == "" {
		return c.refuse(TargetDirectoryUnknown)
	}
	if !representable(*row.ExecutablePath) || !representable(*row.CWD) {
		return c.refuse(TargetUnrepresentable)
	}
	c.key = r.identity.ID(keyDomain, mode, string(KindProcess), *row.ExecutablePath, *row.CWD)
	c.binding = r.identity.ID(bindingDomain, mode, string(KindProcess), *row.ExecutablePath, *row.CWD)
	c.target.Nameable, c.target.Record = true, &ProcessRecord{ID: row.ID, ExecutablePath: *row.ExecutablePath, CWD: *row.CWD}
	return c
}

// add files a record. It is current when its source is fresh now and it was
// observed in that source's current observation.
func (x *Resolved) add(c *candidate, observed time.Time) {
	kind := c.target.Kind
	source := x.sources[kind]
	c.current = source.fresh && observed.Equal(*source.observed)
	x.records = append(x.records, c)
	if digestPattern.MatchString(c.target.RecordID) {
		if first, repeated := x.byRecord[kind][c.target.RecordID]; repeated {
			first.refuse(TargetAmbiguous)
			c.refuse(TargetAmbiguous)
		} else {
			x.byRecord[kind][c.target.RecordID] = c
		}
	}
	if c.key != "" {
		x.byKey[kind][c.key] = append(x.byKey[kind][c.key], c)
	}
}

// Find returns the descriptor of a current record by kind and record ID.
func (x *Resolved) Find(kind Kind, recordID string) (Target, bool) {
	c, found := x.byRecord[kind][recordID]
	if !found {
		return Target{}, false
	}
	return c.target, true
}

// evidence qualifies a resolution that found the given records.
func (x *Resolved) evidence(kind Kind, found []*candidate) Evidence {
	source := x.sources[kind]
	if !source.known {
		return EvidenceUnknown
	}
	if !source.fresh {
		return EvidenceDated
	}
	for _, c := range found {
		if !c.current {
			return EvidenceDated
		}
	}
	if len(found) == 0 && !source.complete {
		return EvidencePartial
	}
	return EvidenceCurrent
}

// resolve is what the snapshot shows for one stored entry, with the records
// that have its key. A scheduled or route entry needs exactly one such record
// with the stored binding. A process entry is matched to every process of its
// program, provided each of them can be named: one that was refused, as both
// records of a repeated ID are, leaves the entry ambiguous among several and
// unverified alone.
func (x *Resolved) resolve(entry Entry) (Resolution, []*candidate) {
	found := x.byKey[entry.Kind][entry.Key]
	if len(found) == 0 {
		if entry.Kind == KindProcess && x.unread {
			return Unverified, found
		}
		return NotPresent, found
	}
	refused, changed := false, false
	for _, c := range found {
		refused = refused || !c.target.Nameable
		changed = changed || c.binding != entry.Binding
	}
	switch {
	case len(found) > 1 && (entry.Kind != KindProcess || refused):
		return Ambiguous, found
	case refused:
		return Unverified, found
	case changed:
		return Changed, found
	}
	return Matched, found
}

// Names resolves the stored entries in their order. No entry is dropped,
// whatever the snapshot shows: a name is only ever removed by its user.
func (x *Resolved) Names(entries []Entry) []SavedName {
	rows := make([]SavedName, 0, len(entries))
	for _, entry := range entries {
		row := SavedName{NameID: entry.NameID, Kind: entry.Kind, Name: entry.Name, Note: entry.Note, Hidden: entry.Hidden, Revision: entry.Revision, SavedAt: entry.SavedAt, CandidateIDs: []string{}}
		resolution, found := x.resolve(entry)
		row.Resolution = resolution
		if resolution == Matched {
			row.Record = found[0].target.Record
		} else {
			for _, c := range found {
				if len(row.CandidateIDs) < MaxCandidateIDs {
					row.CandidateIDs = append(row.CandidateIDs, c.target.RecordID)
				}
			}
		}
		row.Evidence = x.evidence(entry.Kind, found)
		rows = append(rows, row)
	}
	return rows
}

// Targets lists the descriptors of all current records with the saved name
// matched to each. Records a stored name refers to come first, so a bound on
// the list cuts them last; the rest follow in snapshot order.
func (x *Resolved) Targets(entries []Entry) []Target {
	matched, referenced := map[*candidate]string{}, map[*candidate]bool{}
	for _, entry := range entries {
		resolution, found := x.resolve(entry)
		for _, c := range found {
			referenced[c] = true
			if resolution == Matched {
				matched[c] = entry.NameID
			}
		}
	}
	targets := make([]Target, 0, len(x.records))
	for _, first := range []bool{true, false} {
		for _, c := range x.records {
			if referenced[c] != first {
				continue
			}
			target := c.target
			if nameID, named := matched[c]; named {
				target.NameID = &nameID
			}
			targets = append(targets, target)
		}
	}
	return targets
}

// UnavailableEnvelope is the envelope of a store that serves no names.
func UnavailableEnvelope(snapshot model.Snapshot, reason Reason, persistent bool) Envelope {
	return Envelope{NamesSchemaVersion: SchemaVersion, HostID: snapshot.Host.ID, Mode: snapshot.Mode, Reason: &reason, Persistent: persistent,
		ResolvedAgainst: ResolvedAgainst{CollectorInstance: snapshot.CollectorInstance, Generation: snapshot.Generation}, Names: []SavedName{}, Targets: []Target{}}
}

// Envelope builds the response for a view of the store within a wire byte limit
// (including the trailing newline). Every saved name is listed, or the response
// is refused whole with ErrResponseLimit. Target descriptors are listed up to
// MaxTargetsPerKind and the remaining bytes; a descriptor that is left out sets
// TargetsTruncated and is never shortened.
func (x *Resolved) Envelope(view View, limit int) (Envelope, error) {
	out := Envelope{NamesSchemaVersion: SchemaVersion, HostID: x.hostID, Mode: x.mode, Available: view.Available, Reason: view.Reason, Persistent: view.Persistent, ResolvedAgainst: x.against, Names: []SavedName{}, Targets: []Target{}}
	if !view.Available {
		data, err := json.Marshal(out)
		if err != nil || len(data)+1 > limit {
			return Envelope{}, ErrResponseLimit
		}
		return out, nil
	}
	out.Revision, out.Names = view.Revision, x.Names(view.Entries)
	base, err := json.Marshal(out)
	if err != nil || len(base)+1 > limit {
		return Envelope{}, ErrResponseLimit
	}
	size, counts := len(base)+1, map[Kind]int{}
	for _, target := range x.Targets(view.Entries) {
		data, err := json.Marshal(target)
		if err != nil {
			return Envelope{}, ErrResponseLimit
		}
		// The size counts the comma before every descriptor but the first.
		next := size + len(data)
		if len(out.Targets) > 0 {
			next++
		}
		if counts[target.Kind] >= MaxTargetsPerKind || next > limit {
			out.TargetsTruncated = true
			continue
		}
		size = next
		counts[target.Kind]++
		out.Targets = append(out.Targets, target)
	}
	return out, nil
}

// EditEnvelope is the answer to an accepted edit: the envelope resolved from
// the document that edit committed, and Subject, the name ID of the entry the
// edit wrote or removed. An entry it wrote is among Names with that ID; an
// entry it removed is not. The page reads what its own edit did from the
// subject alone, so a change another browser makes afterwards is never taken
// for it. A read has no subject and keeps the plain Envelope.
type EditEnvelope struct {
	Envelope
	Subject string `json:"subject"`
}

// editSubjectBytes is what the subject member adds to the encoded envelope.
const editSubjectBytes = len(`,"subject":""`) + 32

// EditEnvelope builds the answer to the edit that committed the state, within
// the byte limit as Envelope does.
func (x *Resolved) EditEnvelope(committed Committed, limit int) (EditEnvelope, error) {
	envelope, err := x.Envelope(committed.View, limit-editSubjectBytes)
	if err != nil {
		return EditEnvelope{}, err
	}
	return EditEnvelope{Envelope: envelope, Subject: committed.Subject}, nil
}

var envelopeEmptyTail = []byte(`,"targets":[],"targetsTruncated":false}`)

// EncodeEnvelope encodes the names response within limit without marshaling
// each target descriptor twice. Its output is byte-for-byte identical to
// json.Marshal(x.Envelope(view, limit)).
func (x *Resolved) EncodeEnvelope(view View, limit int) ([]byte, error) {
	return x.encodeEnvelope(view, limit, nil)
}

// EncodeEditEnvelope encodes the edit answer within limit without marshaling
// each target descriptor twice. Its output is byte-for-byte identical to
// json.Marshal(x.EditEnvelope(committed, limit)).
func (x *Resolved) EncodeEditEnvelope(committed Committed, limit int) ([]byte, error) {
	return x.encodeEnvelope(committed.View, limit, &committed.Subject)
}

func (x *Resolved) encodeEnvelope(view View, limit int, subject *string) ([]byte, error) {
	out := Envelope{NamesSchemaVersion: SchemaVersion, HostID: x.hostID, Mode: x.mode, Available: view.Available, Reason: view.Reason, Persistent: view.Persistent, ResolvedAgainst: x.against, Names: []SavedName{}, Targets: []Target{}}
	if !view.Available {
		var (
			data []byte
			err  error
		)
		if subject == nil {
			data, err = json.Marshal(out)
		} else {
			data, err = json.Marshal(EditEnvelope{Envelope: out, Subject: *subject})
		}
		if err != nil || len(data)+1 > limit {
			return nil, ErrResponseLimit
		}
		return data, nil
	}
	bodyLimit := limit
	if subject != nil {
		bodyLimit = limit - editSubjectBytes
	}
	out.Revision, out.Names = view.Revision, x.Names(view.Entries)
	base, err := json.Marshal(out)
	if err != nil || len(base)+1 > bodyLimit {
		return nil, ErrResponseLimit
	}
	prefix, ok := bytes.CutSuffix(base, envelopeEmptyTail)
	if !ok {
		if subject == nil {
			env, err := x.Envelope(view, limit)
			if err != nil {
				return nil, err
			}
			return json.Marshal(env)
		}
		env, err := x.EditEnvelope(Committed{View: view, Subject: *subject}, limit)
		if err != nil {
			return nil, err
		}
		return json.Marshal(env)
	}
	size, counts, added, truncated := len(base)+1, map[Kind]int{}, 0, false
	buf := make([]byte, 0, len(base)+1024)
	buf = append(buf, prefix...)
	buf = append(buf, `,"targets":[`...)
	for _, target := range x.Targets(view.Entries) {
		data, err := json.Marshal(target)
		if err != nil {
			return nil, ErrResponseLimit
		}
		next := size + len(data)
		if added > 0 {
			next++
		}
		if counts[target.Kind] >= MaxTargetsPerKind || next > bodyLimit {
			truncated = true
			continue
		}
		if added > 0 {
			buf = append(buf, ',')
		}
		buf = append(buf, data...)
		size = next
		counts[target.Kind]++
		added++
	}
	if truncated {
		buf = append(buf, `],"targetsTruncated":true`...)
	} else {
		buf = append(buf, `],"targetsTruncated":false`...)
	}
	if subject != nil {
		sub, err := json.Marshal(*subject)
		if err != nil {
			return nil, ErrResponseLimit
		}
		buf = append(buf, `,"subject":`...)
		buf = append(buf, sub...)
	}
	buf = append(buf, '}')
	return buf, nil
}
