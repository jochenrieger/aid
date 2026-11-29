package collect

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jochenrieger/aid/internal/model"
)

// The retained-history reducer is the Go port of the browser's session reducer
// in internal/web/static/history-model.js. It records net differences between
// accepted observations, not events, and keeps only bounded detached
// projections. It performs no I/O, logging or clock reads and takes no lock:
// the caller serialises Observe calls in publication order.

type HistoryKind string

const (
	HistoryKindObservedAdded        HistoryKind = "observed-added"
	HistoryKindObservedRemoved      HistoryKind = "observed-removed"
	HistoryKindStateChanged         HistoryKind = "state-changed"
	HistoryKindReportedStateChanged HistoryKind = "reported-state-changed"
	HistoryKindPortMappingsChanged  HistoryKind = "port-mappings-changed"
	HistoryKindBaselineEstablished  HistoryKind = "baseline-established"
	HistoryKindCoverageChanged      HistoryKind = "coverage-changed"
	HistoryKindObservationGap       HistoryKind = "observation-gap"
	// HistoryKindMarker is written by the ledger only, never by the reducer.
	HistoryKindMarker HistoryKind = "marker"
)

type HistoryDomain string

const (
	HistoryDomainListener        HistoryDomain = "listener"
	HistoryDomainProject         HistoryDomain = "project"
	HistoryDomainConfiguredRoute HistoryDomain = "configured-route"
	HistoryDomainContainer       HistoryDomain = "container"
	HistoryDomainSourceCoverage  HistoryDomain = "source-coverage"
)

type HistoryReason string

const (
	HistoryReasonInvalidMetadata      HistoryReason = "invalid-metadata"
	HistoryReasonEngineChanged        HistoryReason = "engine-changed"
	HistoryReasonObservationOrder     HistoryReason = "observation-order"
	HistoryReasonUncertain            HistoryReason = "uncertain"
	HistoryReasonSourceChanged        HistoryReason = "source-changed"
	HistoryReasonSourceNotReady       HistoryReason = "source-not-ready"
	HistoryReasonNotFresh             HistoryReason = "not-fresh"
	HistoryReasonRecordLimit          HistoryReason = "record-limit"
	HistoryReasonPortLimit            HistoryReason = "port-limit"
	HistoryReasonUnconfirmedListeners HistoryReason = "unconfirmed-listeners"
	HistoryReasonObservationGap       HistoryReason = "observation-gap"
	// HistoryReasonChangeLimit is the server-only reducer reason.
	HistoryReasonChangeLimit HistoryReason = "change-limit"
	// The remaining reasons belong to ledger markers.
	HistoryReasonCollectorRestarted HistoryReason = "collector-restarted"
	HistoryReasonBootChanged        HistoryReason = "boot-changed"
	HistoryReasonBootRecorded       HistoryReason = "boot-recorded"
	HistoryReasonRulesChanged       HistoryReason = "rules-changed"
	HistoryReasonLedgerRepaired     HistoryReason = "ledger-repaired"
	HistoryReasonLedgerBackpressure HistoryReason = "ledger-backpressure"
	HistoryReasonCoverageChurn      HistoryReason = "coverage-churn"
)

// HistoryChangeLimit bounds the resource entries of one observation of one source.
const HistoryChangeLimit = 500

const (
	historyRecordLimit        = 10000
	historyPortLimit          = 10000
	historyTextLimit          = 120
	historyPortDetailLimit    = 8
	historyContainerPortLimit = 256
	historyMaxSafeInteger     = 1<<53 - 1
)

var historySourceOrder = []string{"native", "tailscale", "ddev", "containers"}
var historySourceNames = map[string]string{"native": "Native listeners", "tailscale": "Tailscale", "ddev": "DDEV", "containers": "Containers"}

// HistorySourceIDs is the exact list of sources inside history, in the order
// the browser reducer visits them.
func HistorySourceIDs() []string { return slices.Clone(historySourceOrder) }

// The closed sets of the wire. Their accessors hand out copies; Valid reads
// them in place.
var historyKinds = []HistoryKind{HistoryKindObservedAdded, HistoryKindObservedRemoved, HistoryKindStateChanged, HistoryKindReportedStateChanged, HistoryKindPortMappingsChanged, HistoryKindBaselineEstablished, HistoryKindCoverageChanged, HistoryKindObservationGap, HistoryKindMarker}
var historyDomains = []HistoryDomain{HistoryDomainListener, HistoryDomainProject, HistoryDomainConfiguredRoute, HistoryDomainContainer, HistoryDomainSourceCoverage}
var historyReducerReasons = []HistoryReason{HistoryReasonInvalidMetadata, HistoryReasonEngineChanged, HistoryReasonObservationOrder, HistoryReasonUncertain, HistoryReasonSourceChanged, HistoryReasonSourceNotReady, HistoryReasonNotFresh, HistoryReasonRecordLimit, HistoryReasonPortLimit, HistoryReasonUnconfirmedListeners, HistoryReasonObservationGap, HistoryReasonChangeLimit}
var historyMarkerReasons = []HistoryReason{HistoryReasonCollectorRestarted, HistoryReasonBootChanged, HistoryReasonBootRecorded, HistoryReasonRulesChanged, HistoryReasonLedgerRepaired, HistoryReasonLedgerBackpressure, HistoryReasonCoverageChurn}
var historyReasons = slices.Concat(historyReducerReasons, historyMarkerReasons)

func HistoryKinds() []HistoryKind { return slices.Clone(historyKinds) }

func HistoryDomains() []HistoryDomain { return slices.Clone(historyDomains) }

// HistoryReducerReasons are the reasons of reducer gap entries.
func HistoryReducerReasons() []HistoryReason { return slices.Clone(historyReducerReasons) }

// HistoryMarkerReasons are the reasons of ledger-created marker entries.
func HistoryMarkerReasons() []HistoryReason { return slices.Clone(historyMarkerReasons) }

// HistoryReasons is the closed set of reasons on the wire.
func HistoryReasons() []HistoryReason { return slices.Clone(historyReasons) }

func (k HistoryKind) Valid() bool   { return slices.Contains(historyKinds, k) }
func (d HistoryDomain) Valid() bool { return slices.Contains(historyDomains, d) }
func (r HistoryReason) Valid() bool { return slices.Contains(historyReasons, r) }

// Each resource domain belongs to one source.
var historyDomainSources = map[HistoryDomain]string{HistoryDomainListener: "native", HistoryDomainProject: "ddev", HistoryDomainConfiguredRoute: "tailscale", HistoryDomainContainer: "containers"}

// Validate checks an entry against the wire and ledger schema: the closed
// sets, the fields each kind may carry and the bounds of its values. Decoding
// checks none of these, so the ledger reader treats a failing line as a bad
// line, and the writer never persists a failing entry.
func (e HistoryEntry) Validate() error {
	fail := func(what string) error { return fmt.Errorf("history entry: %s", what) }
	if e.Sequence > historyMaxSafeInteger {
		return fail("the sequence is not a safe integer")
	}
	if !e.Kind.Valid() || !e.Domain.Valid() || (e.Reason != nil && !e.Reason.Valid()) {
		return fail("a kind, domain or reason outside the closed sets")
	}
	if _, known := historySourceNames[e.Source]; !known {
		return fail("a source outside history")
	}
	if !historyValidTime(e.RecordedAt) || (e.ObservedAt != nil && !historyValidTime(*e.ObservedAt)) ||
		(e.PreviousObservedAt != nil && !historyValidTime(*e.PreviousObservedAt)) {
		return fail("a missing or unencodable time")
	}
	if e.Count != nil && (*e.Count < 0 || int64(*e.Count) > historyMaxSafeInteger) {
		return fail("the count is not a safe non-negative integer")
	}
	coverage := e.Domain == HistoryDomainSourceCoverage
	if e.Kind == HistoryKindMarker {
		if !coverage || e.Reason == nil || !slices.Contains(historyMarkerReasons, *e.Reason) {
			return fail("a marker needs the source-coverage domain and a marker reason")
		}
		if e.EntityID != nil || e.Label != "" || e.Before != nil || e.After != nil || e.ObservedAt != nil {
			return fail("a marker carries resource fields")
		}
		if e.CollectorInstance == nil || !historyBounded(*e.CollectorInstance) || (e.BootID != nil && (*e.BootID == "" || !historyBounded(*e.BootID))) {
			return fail("a marker needs a bounded collector instance and a bounded or null boot ID")
		}
		switch *e.Reason {
		case HistoryReasonBootChanged, HistoryReasonBootRecorded:
			if e.BootID == nil || e.PreviousObservedAt != nil {
				return fail("a boot marker needs its boot ID and no observation time")
			}
		case HistoryReasonCollectorRestarted, HistoryReasonRulesChanged, HistoryReasonLedgerRepaired:
			if e.BootID != nil {
				return fail("a restart marker precedes boot verification")
			}
		}
		if e.Count != nil && *e.Reason != HistoryReasonCoverageChurn {
			return fail("only a coverage-churn marker carries a count")
		}
		return nil
	}
	if e.Count != nil || e.CollectorInstance != nil || e.BootID != nil {
		return fail("marker fields outside a marker")
	}
	if !utf8.ValidString(e.Label) || utf8.RuneCountInString(e.Label) > historyTextLimit {
		return fail("the label is out of bounds")
	}
	both, neither := e.Before != nil && e.After != nil, e.Before == nil && e.After == nil
	var valid bool
	switch e.Kind {
	case HistoryKindObservationGap:
		valid = coverage && e.Reason != nil && slices.Contains(historyReducerReasons, *e.Reason) && e.EntityID == nil && neither
	case HistoryKindBaselineEstablished:
		valid = coverage && e.Reason == nil && e.EntityID == nil && neither
	case HistoryKindCoverageChanged:
		valid = coverage && e.Reason == nil && e.EntityID == nil && both
	default:
		valid = !coverage && e.Reason == nil && e.EntityID != nil && historyOpaqueID(*e.EntityID) && historyDomainSources[e.Domain] == e.Source
		container := e.Domain == HistoryDomainContainer
		switch e.Kind {
		case HistoryKindObservedAdded:
			valid = valid && e.Before == nil && e.After != nil
		case HistoryKindObservedRemoved:
			valid = valid && e.Before != nil && e.After == nil
		case HistoryKindStateChanged:
			valid = valid && both && !container
		default:
			valid = valid && both && container
		}
	}
	if !valid {
		return fail("the fields do not fit the kind and domain")
	}
	if !e.Before.valid(e.Domain) || !e.After.valid(e.Domain) {
		return fail("a projection is out of shape or bounds")
	}
	return nil
}

// valid reports a projection holding exactly the bounded shape of its domain.
// A nil projection is valid; Validate decides where one is allowed.
func (p *HistoryProjection) valid(domain HistoryDomain) bool {
	if p == nil {
		return true
	}
	shapes := 0
	for _, present := range []bool{p.Listener != nil, p.Project != nil, p.Route != nil, p.Container != nil, p.Coverage != nil} {
		if present {
			shapes++
		}
	}
	if shapes != 1 {
		return false
	}
	label := func(value string) bool {
		return utf8.ValidString(value) && utf8.RuneCountInString(value) <= historyTextLimit
	}
	port := func(value int) bool { return value >= 1 && value <= 65535 }
	// A listener or route port follows the range the history schema and the
	// browser snapshot validator accept, which includes 0.
	reported := func(value int) bool { return value >= 0 && value <= 65535 }
	switch domain {
	case HistoryDomainListener:
		v := p.Listener
		return v != nil && reported(v.Port) && historyKnown(v.Family, "IPv4", "IPv6") == v.Family && historyKnown(v.Protocol, "tcp", "udp") == v.Protocol
	case HistoryDomainProject:
		v := p.Project
		return v != nil && historyKnown(v.State, "running", "paused", "stopped") == v.State
	case HistoryDomainConfiguredRoute:
		v := p.Route
		return v != nil && reported(v.Port) && historyKnown(v.Mode, "http", "https", "tcp", "tls-terminated-tcp") == v.Mode
	case HistoryDomainContainer:
		v := p.Container
		if v == nil || v.Ports == nil || len(v.Ports) > historyPortDetailLimit || v.PortCount < len(v.Ports) || v.PortCount > historyContainerPortLimit ||
			(v.State != nil && !slices.Contains(historyContainerStates, *v.State)) {
			return false
		}
		for _, tuple := range v.Ports {
			bind, canonical := historyCanonicalBind(tuple.BindAddress)
			if !port(tuple.PrivatePort) || !slices.Contains([]string{"tcp", "udp", "sctp"}, tuple.Protocol) ||
				(tuple.PublicPort != nil && !port(*tuple.PublicPort)) || !canonical || !historyEqual(bind, tuple.BindAddress) {
				return false
			}
		}
		return true
	case HistoryDomainSourceCoverage:
		v := p.Coverage
		return v != nil && historyAvailability(v.Availability) == v.Availability && historyFreshness(v.Freshness) == v.Freshness &&
			label(v.Scope) && (v.Version == nil || label(*v.Version))
	}
	return false
}

type HistoryListenerValue struct {
	Port     int    `json:"port"`
	Family   string `json:"family"`
	Protocol string `json:"protocol"`
}

type HistoryProjectValue struct {
	State string `json:"state"`
}

type HistoryRouteValue struct {
	Port   int    `json:"port"`
	Mode   string `json:"mode"`
	Funnel *bool  `json:"funnel"`
}

type HistoryPortValue struct {
	PrivatePort int     `json:"privatePort"`
	Protocol    string  `json:"protocol"`
	PublicPort  *int    `json:"publicPort"`
	BindAddress *string `json:"bindAddress"`
}

// UnmarshalJSON reads a port tuple as strictly as its entry is read.
func (p *HistoryPortValue) UnmarshalJSON(data []byte) error {
	type fields HistoryPortValue
	if err := historyComplete(data, p); err != nil {
		return err
	}
	return historyDecode(data, (*fields)(p))
}

// HistoryContainerValue is a preview: Ports holds at most eight tuples of the
// PortCount compared ones.
type HistoryContainerValue struct {
	State          *string            `json:"state"`
	Ports          []HistoryPortValue `json:"ports"`
	PortCount      int                `json:"portCount"`
	PortsTruncated bool               `json:"portsTruncated"`
}

type HistoryCoverageValue struct {
	Availability model.Availability `json:"availability"`
	Freshness    model.Freshness    `json:"freshness"`
	Complete     bool               `json:"complete"`
	Scope        string             `json:"scope"`
	Version      *string            `json:"version"`
}

// HistoryProjection holds exactly one shape, chosen by the entry's domain. It
// encodes as that shape alone and is decoded by its HistoryEntry, which knows
// the domain.
type HistoryProjection struct {
	Listener  *HistoryListenerValue
	Project   *HistoryProjectValue
	Route     *HistoryRouteValue
	Container *HistoryContainerValue
	Coverage  *HistoryCoverageValue
}

func (p HistoryProjection) MarshalJSON() ([]byte, error) {
	switch {
	case p.Listener != nil:
		return json.Marshal(p.Listener)
	case p.Project != nil:
		return json.Marshal(p.Project)
	case p.Route != nil:
		return json.Marshal(p.Route)
	case p.Container != nil:
		return json.Marshal(p.Container)
	case p.Coverage != nil:
		return json.Marshal(p.Coverage)
	}
	return []byte("null"), nil
}

// UnmarshalJSON accepts null alone. The shape of a projection depends on the
// domain of its entry, so only HistoryEntry can decode one; decoding a
// projection on its own is a mistake and fails here instead of yielding an
// empty value.
func (p *HistoryProjection) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil
	}
	return fmt.Errorf("history projection: decode it through its HistoryEntry, which knows the domain")
}

// HistoryEntry is the wire and ledger schema. The reducer leaves Sequence zero
// for the writer and the marker fields nil.
type HistoryEntry struct {
	Sequence           uint64             `json:"sequence"`
	Kind               HistoryKind        `json:"kind"`
	Domain             HistoryDomain      `json:"domain"`
	Source             string             `json:"source"`
	EntityID           *string            `json:"entityId"`
	Label              string             `json:"label"`
	Before             *HistoryProjection `json:"before"`
	After              *HistoryProjection `json:"after"`
	Reason             *HistoryReason     `json:"reason"`
	Count              *int               `json:"count"`
	CollectorInstance  *string            `json:"collectorInstance"`
	BootID             *string            `json:"bootId"`
	ObservedAt         *time.Time         `json:"observedAt"`
	PreviousObservedAt *time.Time         `json:"previousObservedAt"`
	RecordedAt         time.Time          `json:"recordedAt"`
}

// UnmarshalJSON reads the wire and ledger schema strictly. At every level an
// unknown field is an error, and so is a missing field or null for a field
// the schema gives a value. The entry's domain picks the shape of both
// projections, each of which may be null.
func (e *HistoryEntry) UnmarshalJSON(data []byte) error {
	type fields HistoryEntry
	var wire struct {
		fields
		Before json.RawMessage `json:"before"`
		After  json.RawMessage `json:"after"`
	}
	if err := historyComplete(data, e); err != nil {
		return err
	}
	if err := historyDecode(data, &wire); err != nil {
		return err
	}
	entry := HistoryEntry(wire.fields)
	var err error
	if entry.Before, err = historyDecodeProjection(entry.Domain, wire.Before); err != nil {
		return err
	}
	if entry.After, err = historyDecodeProjection(entry.Domain, wire.After); err != nil {
		return err
	}
	*e = entry
	return nil
}

func historyDecode(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target)
}

// historyComplete reports an object that does not name exactly the fields of
// its shape, or that carries null where the shape holds no pointer. The
// decoder alone leaves a missing or null field at its zero value, which is a
// valid port, sequence or label, and matches names without regard to case.
func historyComplete(data []byte, shape any) error {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		return err
	}
	fields := reflect.TypeOf(shape).Elem()
	if len(object) != fields.NumField() {
		return fmt.Errorf("history entry: an object without exactly the fields of its shape")
	}
	for i := range fields.NumField() {
		field := fields.Field(i)
		name := field.Tag.Get("json")
		value, present := object[name]
		if !present || (field.Type.Kind() != reflect.Pointer && bytes.Equal(value, []byte("null"))) {
			return fmt.Errorf("history entry: the field %q is missing or null", name)
		}
	}
	return nil
}

func historyDecodeProjection(domain HistoryDomain, data json.RawMessage) (*HistoryProjection, error) {
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		return nil, nil
	}
	var projection HistoryProjection
	var shape any
	switch domain {
	case HistoryDomainListener:
		projection.Listener = new(HistoryListenerValue)
		shape = projection.Listener
	case HistoryDomainProject:
		projection.Project = new(HistoryProjectValue)
		shape = projection.Project
	case HistoryDomainConfiguredRoute:
		projection.Route = new(HistoryRouteValue)
		shape = projection.Route
	case HistoryDomainContainer:
		projection.Container = new(HistoryContainerValue)
		shape = projection.Container
	case HistoryDomainSourceCoverage:
		projection.Coverage = new(HistoryCoverageValue)
		shape = projection.Coverage
	default:
		return nil, fmt.Errorf("history entry: a projection in the unknown domain %q", domain)
	}
	if err := historyComplete(data, shape); err != nil {
		return nil, err
	}
	if err := historyDecode(data, shape); err != nil {
		return nil, err
	}
	return &projection, nil
}

// HistoryEvent is one Store publication as seen by one source. State is the
// source's published state; its Freshness is the Store's own value at
// PublishedAt, never the client helper with its tolerance. Records is the
// source's own retained Result; only Processes, Listeners, Projects, Exposures
// and Containers are read, and nothing of it is kept. The Store never
// publishes one observation generation and time with two sets of records, so
// a publication that repeats both is not projected again. The Store's hook
// goes further and sends no event for a source whose whole tuple repeats;
// the reducer accepts such an event all the same and writes nothing for it.
type HistoryEvent struct {
	Source      string
	State       model.SourceState
	Records     Result
	Invalidated bool
	Epoch       uint64
	PublishedAt time.Time
}

// HistoryResult is what one publication of one source adds to the ledger.
// Discarded counts the resource entries dropped by the change limit; it is
// zero unless Entries ends with the change-limit gap entry.
type HistoryResult struct {
	Entries   []HistoryEntry
	Discarded int
}

type historyStatus int

const (
	historyWaiting historyStatus = iota
	historyGap
	historyBaseline
	historyTracking
)

type historyRecord struct {
	id       string
	domain   HistoryDomain
	label    string
	listener HistoryListenerValue
	project  HistoryProjectValue
	route    HistoryRouteValue
	state    *string
	// ports is the complete compared tuple list, not the entry preview.
	ports []HistoryPortValue
}

// Exact bounded keys are compared, not their escaped display labels.
type historyContinuity struct {
	scope   string
	version *string
	engine  *string
}

type historySource struct {
	status            historyStatus
	reason            HistoryReason
	coverage          *HistoryCoverageValue
	generation        uint64
	observedAt        *time.Time
	barrier           int64
	records           []historyRecord
	recordsKnown      bool
	recordsGeneration uint64
	ttlMillis         int64
	continuity        *historyContinuity
	epoch             uint64
	epochKnown        bool
	// projection is the last projected observation, with its reason and
	// omitted count. A publication that repeats its generation, observation
	// time and engine scope reuses it.
	projection           historyRecordSet
	projectionKnown      bool
	projectionGeneration uint64
	projectionTime       *time.Time
	projectionScope      *string
}

type HistoryReducer struct {
	sources map[string]*historySource
}

func NewHistoryReducer() *HistoryReducer {
	return &HistoryReducer{sources: make(map[string]*historySource)}
}

func (r *HistoryReducer) source(id string) *historySource {
	if r.sources == nil {
		r.sources = make(map[string]*historySource)
	}
	source := r.sources[id]
	if source == nil {
		source = &historySource{status: historyWaiting, barrier: -1}
		r.sources[id] = source
	}
	return source
}

// Barrier moves a source behind a barrier without writing an entry, for gaps
// the ledger records itself (backpressure and coverage churn). The next
// baseline needs an observation newer than the newest one seen so far.
func (r *HistoryReducer) Barrier(id string) {
	if _, known := historySourceNames[id]; !known {
		return
	}
	r.source(id).gap("")
}

// gap reports whether a gap entry is due. A waiting source stays waiting and a
// source already in a gap stays silent.
func (s *historySource) gap(reason HistoryReason) bool {
	emit := s.status != historyGap && s.status != historyWaiting
	if s.status != historyWaiting {
		s.status = historyGap
	}
	s.reason = reason
	s.barrier = max(s.barrier, int64(s.generation))
	return emit
}

// Observe applies one publication for one source and returns the entries to
// append, in order. A read exposing a gap becomes the recovery barrier. A
// later eligible read establishes a baseline; it never claims changes across
// that gap. A publication without a valid time moves the source behind the
// barrier and returns no entry, because no entry could be dated.
func (r *HistoryReducer) Observe(event HistoryEvent) HistoryResult {
	var result HistoryResult
	name, known := historySourceNames[event.Source]
	if !known {
		return result
	}
	source := r.source(event.Source)
	old := *source
	raw := event.State
	containers := event.Source == "containers"
	generation := raw.ObservationGeneration
	safeGeneration := generation <= historyMaxSafeInteger
	var observed *time.Time
	if raw.ObservationTime != nil && historyValidTime(*raw.ObservationTime) {
		observed = raw.ObservationTime
	}
	usable := raw.Availability == model.OK || raw.Availability == model.Partial
	scope := raw.ObservationScopeID
	validEngineScope := !containers || ((scope == nil || historyOpaqueID(*scope)) && (!usable || scope != nil))
	published := historyValidTime(event.PublishedAt)
	validMetadata := safeGeneration && validEngineScope && historyBounded(raw.Coverage) &&
		(raw.Version == nil || historyBounded(*raw.Version)) &&
		raw.TTLMillis > 0 && raw.TTLMillis <= historyMaxSafeInteger &&
		(raw.ObservationTime == nil || observed != nil) && published

	coverage := HistoryCoverageValue{Availability: historyAvailability(raw.Availability), Freshness: historyFreshness(raw.Freshness), Complete: raw.Complete, Scope: historyLabel(raw.Coverage)}
	if raw.Version != nil {
		coverage.Version = model.Pointer(historyLabel(*raw.Version))
	}
	source.coverage = coverage.clone()
	if old.coverage != nil && !old.coverage.equal(coverage) {
		entry := historyEntry(event, HistoryKindCoverageChanged, HistoryDomainSourceCoverage, name, old.observedAt, observed)
		entry.Before = &HistoryProjection{Coverage: old.coverage.clone()}
		entry.After = &HistoryProjection{Coverage: coverage.clone()}
		result.Entries = append(result.Entries, entry)
	}

	projection := old.projection
	if !old.projectionKnown || generation != old.projectionGeneration ||
		!historySameTime(raw.ObservationTime, old.projectionTime) || !historyEqual(scope, old.projectionScope) {
		projection = projectHistoryRecords(event.Source, event.Records, scope)
		source.projection, source.projectionKnown = projection, true
		source.projectionGeneration, source.projectionTime, source.projectionScope = generation, historyCopy(raw.ObservationTime), historyCopy(scope)
	}
	reversed := safeGeneration && (generation < old.generation ||
		(observed != nil && old.observedAt != nil && observed.UnixMilli() < old.observedAt.UnixMilli()))
	sameGenerationChanged := generation == old.generation && old.recordsKnown && old.recordsGeneration == generation &&
		(!historySameTime(raw.ObservationTime, old.observedAt) || !historySameRecords(projection.records, old.records))
	var continuity *historyContinuity
	if validMetadata {
		continuity = &historyContinuity{scope: raw.Coverage, version: historyCopy(raw.Version)}
		if containers {
			continuity.engine = historyCopy(scope)
		}
	}
	changedScope := old.continuity != nil && continuity != nil && !old.continuity.equal(*continuity)
	changedEngine := containers && old.continuity != nil && continuity != nil && !historyEqual(old.continuity.engine, continuity.engine)
	timeGap := old.recordsKnown && generation > old.generation && observed != nil && old.observedAt != nil &&
		observed.UnixMilli()-old.observedAt.UnixMilli() >= old.ttlMillis
	// The server analogue of client uncertainty is the invalidated flag or a
	// discontinuity epoch this source has not been published under before.
	uncertain := event.Invalidated || (old.epochKnown && event.Epoch != old.epoch)
	source.epoch, source.epochKnown = event.Epoch, true

	var reason HistoryReason
	switch {
	case !validMetadata:
		reason = HistoryReasonInvalidMetadata
	case changedEngine:
		reason = HistoryReasonEngineChanged
	case reversed || sameGenerationChanged:
		reason = HistoryReasonObservationOrder
	case uncertain:
		reason = HistoryReasonUncertain
	case changedScope:
		reason = HistoryReasonSourceChanged
	case coverage.Availability != model.OK || !coverage.Complete:
		reason = HistoryReasonSourceNotReady
	case coverage.Freshness != model.Fresh:
		reason = HistoryReasonNotFresh
	case projection.reason != "":
		reason = projection.reason
	case projection.omitted > 0:
		reason = HistoryReasonUnconfirmedListeners
	case timeGap:
		reason = HistoryReasonObservationGap
	}
	if safeGeneration && generation >= old.generation {
		source.generation = generation
		if !reversed && !sameGenerationChanged && observed != nil {
			source.observedAt = historyTime(observed)
		}
	}
	if continuity != nil {
		source.continuity = continuity
	}
	gap := func(reason HistoryReason) {
		if source.gap(reason) {
			entry := historyEntry(event, HistoryKindObservationGap, HistoryDomainSourceCoverage, name, old.observedAt, observed)
			entry.Reason = model.Pointer(reason)
			result.Entries = append(result.Entries, entry)
		}
	}
	if reason != "" {
		gap(reason)
		if !published {
			// No entry can carry this publication time as its recordedAt.
			return HistoryResult{}
		}
		return result
	}
	if (old.status == historyGap || old.status == historyWaiting) && int64(generation) <= old.barrier {
		return result
	}
	if old.status == historyBaseline || old.status == historyTracking {
		if generation == old.generation {
			return result
		}
		changes, count := historyChanges(event, old.records, projection.records, old.observedAt, observed)
		if count > HistoryChangeLimit {
			// The observation's resource entries are discarded and the old
			// baseline stays behind the barrier until a newer baseline.
			gap(HistoryReasonChangeLimit)
			result.Discarded = count
			return result
		}
		result.Entries = append(result.Entries, changes...)
		source.status = historyTracking
	} else {
		result.Entries = append(result.Entries, historyEntry(event, HistoryKindBaselineEstablished, HistoryDomainSourceCoverage, name, nil, observed))
		source.status = historyBaseline
	}
	source.reason = ""
	source.records = projection.records
	source.recordsKnown, source.recordsGeneration = true, generation
	source.ttlMillis = raw.TTLMillis
	return result
}

func historyEntry(event HistoryEvent, kind HistoryKind, domain HistoryDomain, label string, previous, observed *time.Time) HistoryEntry {
	return HistoryEntry{Kind: kind, Domain: domain, Source: event.Source, Label: label,
		PreviousObservedAt: historyTime(previous), ObservedAt: historyTime(observed), RecordedAt: event.PublishedAt.UTC()}
}

// historyChanges returns the resource entries between two record lists and
// their number. Past the change limit it only counts and returns no entry,
// because the caller discards them all.
func historyChanges(event HistoryEvent, before, after []historyRecord, previous, observed *time.Time) ([]HistoryEntry, int) {
	// The usual observation repeats the IDs and values of the last one in
	// order. It has no change and needs no index.
	if slices.EqualFunc(before, after, func(a, b historyRecord) bool { return a.id == b.id && a.sameValue(b) }) {
		return nil, 0
	}
	old := make(map[string]historyRecord, len(before))
	current := make(map[string]historyRecord, len(after))
	ids := make([]string, 0, len(before)+len(after))
	for _, record := range before {
		old[record.id] = record
		ids = append(ids, record.id)
	}
	for _, record := range after {
		current[record.id] = record
		ids = append(ids, record.id)
	}
	slices.Sort(ids)
	var entries []HistoryEntry
	count := 0
	kinds := make([]HistoryKind, 0, 2)
	for _, id := range slices.Compact(ids) {
		a, hadBefore := old[id]
		b, hasAfter := current[id]
		shown := b
		if !hasAfter {
			shown = a
		}
		kinds = kinds[:0]
		switch {
		case !hadBefore:
			kinds = append(kinds, HistoryKindObservedAdded)
		case !hasAfter:
			kinds = append(kinds, HistoryKindObservedRemoved)
		case shown.domain == HistoryDomainContainer:
			// Only two known differing states establish a state change.
			if a.state != nil && b.state != nil && *a.state != *b.state {
				kinds = append(kinds, HistoryKindReportedStateChanged)
			}
			if !slices.EqualFunc(a.ports, b.ports, HistoryPortValue.equal) {
				kinds = append(kinds, HistoryKindPortMappingsChanged)
			}
		case !a.sameValue(b):
			kinds = append(kinds, HistoryKindStateChanged)
		}
		count += len(kinds)
		if count > HistoryChangeLimit {
			entries = nil
			continue
		}
		for _, kind := range kinds {
			entry := historyEntry(event, kind, shown.domain, shown.label, previous, observed)
			entry.EntityID = model.Pointer(id)
			if hadBefore {
				entry.Before = a.entryValue()
			}
			if hasAfter {
				entry.After = b.entryValue()
			}
			entries = append(entries, entry)
		}
	}
	return entries, count
}

type historyRecordSet struct {
	records []historyRecord
	omitted int
	reason  HistoryReason
}

func projectHistoryRecords(id string, rows Result, scope *string) historyRecordSet {
	count := len(rows.Exposures)
	switch id {
	case "native":
		count = len(rows.Listeners)
	case "ddev":
		count = len(rows.Projects)
	case "containers":
		count = len(rows.Containers)
	}
	if count > historyRecordLimit {
		return historyRecordSet{reason: HistoryReasonRecordLimit}
	}
	records := make([]historyRecord, 0, count)
	omitted := 0
	invalid := func() historyRecordSet {
		return historyRecordSet{omitted: omitted, reason: HistoryReasonInvalidMetadata}
	}
	switch id {
	case "native":
		processes := make(map[string]*model.Process, len(rows.Processes))
		for i := range rows.Processes {
			if rows.Processes[i].IdentityAuthoritative {
				processes[rows.Processes[i].ID] = &rows.Processes[i]
			}
		}
		for _, row := range rows.Listeners {
			if !historyOpaqueID(row.ID) || row.SourceID != id {
				return invalid()
			}
			var process *model.Process
			if row.ProcessID != nil {
				process = processes[*row.ProcessID]
			}
			if process == nil {
				omitted++
				continue
			}
			name := row.ReportedName
			if name == nil || *name == "" {
				name = process.DisplayLabel
			}
			// argv[0] can name a full executable path. Keep only the basename.
			records = append(records, historyRecord{id: row.ID, domain: HistoryDomainListener,
				label:    historyLabel(fmt.Sprintf("%s (port %d)", historyShortName(name, "Listener"), row.Port)),
				listener: HistoryListenerValue{Port: row.Port, Family: historyKnown(row.Family, "IPv4", "IPv6"), Protocol: historyKnown(row.Protocol, "tcp", "udp")}})
		}
	case "ddev":
		for _, row := range rows.Projects {
			if !historyOpaqueID(row.ID) || row.SourceID != id {
				return invalid()
			}
			records = append(records, historyRecord{id: row.ID, domain: HistoryDomainProject,
				label:   historyLabel(historyShortName(&row.Name, "Project")),
				project: HistoryProjectValue{State: historyKnown(row.State, "running", "paused", "stopped")}})
		}
	case "containers":
		seen := make(map[string]bool, count)
		inputPorts := 0
		for _, row := range rows.Containers {
			if !historyOpaqueID(row.ID) || row.SourceID != id || seen[row.ID] {
				return invalid()
			}
			seen[row.ID] = true
			if scope == nil || !historyOpaqueID(*scope) || row.EngineID != *scope ||
				(row.State != nil && !slices.Contains(historyContainerStates, *row.State)) {
				return invalid()
			}
			inputPorts += len(row.Ports)
			if inputPorts > historyPortLimit {
				return historyRecordSet{omitted: omitted, reason: HistoryReasonPortLimit}
			}
			ports, valid := historyProjectPorts(row.Ports)
			if !valid {
				return invalid()
			}
			var name *string
			if len(row.Names) > 0 {
				name = &row.Names[0]
			}
			records = append(records, historyRecord{id: row.ID, domain: HistoryDomainContainer,
				label: historyLabel(historyShortName(name, "Container "+row.ID[:12])),
				state: historyCopy(row.State), ports: ports})
		}
	default:
		for _, row := range rows.Exposures {
			if !historyOpaqueID(row.ID) || row.SourceID != id {
				return invalid()
			}
			host := "Configured route"
			if historyBounded(row.Host) && historyRouteHost(row.Host) {
				host = row.Host
			}
			records = append(records, historyRecord{id: row.ID, domain: HistoryDomainConfiguredRoute,
				label: historyLabel(fmt.Sprintf("%s (port %d)", host, row.Port)),
				route: HistoryRouteValue{Port: row.Port, Mode: historyKnown(row.ListenerMode, "http", "https", "tcp", "tls-terminated-tcp"), Funnel: historyCopy(row.Funnel)}})
		}
	}
	slices.SortStableFunc(records, func(a, b historyRecord) int { return strings.Compare(a.id, b.id) })
	return historyRecordSet{records: records, omitted: omitted}
}

var historyContainerStates = []string{"created", "running", "paused", "restarting", "exited", "removing", "dead"}

// historyProjectPorts returns the sorted, deduplicated canonical tuples of one
// container, or false when any input mapping is outside the contract.
func historyProjectPorts(ports []model.ContainerPort) ([]HistoryPortValue, bool) {
	if len(ports) > historyContainerPortLimit {
		return nil, false
	}
	port := func(value int) bool { return value >= 1 && value <= 65535 }
	tuples := make([]HistoryPortValue, 0, len(ports))
	for _, raw := range ports {
		if !port(raw.PrivatePort) || !slices.Contains([]string{"tcp", "udp", "sctp"}, raw.Protocol) ||
			(raw.PublicPort != nil && !port(*raw.PublicPort)) {
			return nil, false
		}
		bind, valid := historyCanonicalBind(raw.BindAddress)
		if !valid {
			return nil, false
		}
		tuples = append(tuples, HistoryPortValue{PrivatePort: raw.PrivatePort, Protocol: raw.Protocol, PublicPort: historyCopy(raw.PublicPort), BindAddress: bind})
	}
	slices.SortFunc(tuples, func(a, b HistoryPortValue) int {
		return cmp.Or(cmp.Compare(a.PrivatePort, b.PrivatePort), strings.Compare(a.Protocol, b.Protocol),
			cmp.Compare(historyValue(a.PublicPort), historyValue(b.PublicPort)),
			strings.Compare(historyValue(a.BindAddress), historyValue(b.BindAddress)))
	})
	return slices.CompactFunc(tuples, HistoryPortValue.equal), true
}

// historyCanonicalBind returns netip's text for an IP literal, which prints an
// IPv4-mapped address with a dotted tail. A zoned address is invalid metadata.
func historyCanonicalBind(value *string) (*string, bool) {
	if value == nil {
		return nil, true
	}
	if len(*value) > 64 {
		return nil, false
	}
	address, err := netip.ParseAddr(*value)
	if err != nil || address.Zone() != "" {
		return nil, false
	}
	return model.Pointer(address.String()), true
}

func (r historyRecord) sameValue(other historyRecord) bool {
	return r.listener == other.listener && r.project == other.project &&
		r.route.Port == other.route.Port && r.route.Mode == other.route.Mode && historyEqual(r.route.Funnel, other.route.Funnel) &&
		historyEqual(r.state, other.state) && slices.EqualFunc(r.ports, other.ports, HistoryPortValue.equal)
}

func (r historyRecord) equal(other historyRecord) bool {
	return r.id == other.id && r.domain == other.domain && r.label == other.label && r.sameValue(other)
}

// A reused projection is the baseline's own list, which needs no comparison.
func historySameRecords(a, b []historyRecord) bool {
	if len(a) != len(b) {
		return false
	}
	return len(a) == 0 || &a[0] == &b[0] || slices.EqualFunc(a, b, historyRecord.equal)
}

// entryValue is a detached preview, not the complete comparison baseline.
func (r historyRecord) entryValue() *HistoryProjection {
	switch r.domain {
	case HistoryDomainListener:
		value := r.listener
		return &HistoryProjection{Listener: &value}
	case HistoryDomainProject:
		value := r.project
		return &HistoryProjection{Project: &value}
	case HistoryDomainConfiguredRoute:
		value := r.route
		value.Funnel = historyCopy(value.Funnel)
		return &HistoryProjection{Route: &value}
	}
	ports := make([]HistoryPortValue, min(len(r.ports), historyPortDetailLimit))
	for i := range ports {
		ports[i] = HistoryPortValue{PrivatePort: r.ports[i].PrivatePort, Protocol: r.ports[i].Protocol,
			PublicPort: historyCopy(r.ports[i].PublicPort), BindAddress: historyCopy(r.ports[i].BindAddress)}
	}
	return &HistoryProjection{Container: &HistoryContainerValue{State: historyCopy(r.state), Ports: ports,
		PortCount: len(r.ports), PortsTruncated: len(r.ports) > historyPortDetailLimit}}
}

func (p HistoryPortValue) equal(other HistoryPortValue) bool {
	return p.PrivatePort == other.PrivatePort && p.Protocol == other.Protocol &&
		historyEqual(p.PublicPort, other.PublicPort) && historyEqual(p.BindAddress, other.BindAddress)
}

func (c HistoryCoverageValue) equal(other HistoryCoverageValue) bool {
	return c.Availability == other.Availability && c.Freshness == other.Freshness && c.Complete == other.Complete &&
		c.Scope == other.Scope && historyEqual(c.Version, other.Version)
}

func (c HistoryCoverageValue) clone() *HistoryCoverageValue {
	c.Version = historyCopy(c.Version)
	return &c
}

func (c historyContinuity) equal(other historyContinuity) bool {
	return c.scope == other.scope && historyEqual(c.version, other.version) && historyEqual(c.engine, other.engine)
}

func historyEqual[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func historyCopy[T any](value *T) *T {
	if value == nil {
		return nil
	}
	return model.Pointer(*value)
}

func historyValue[T any](value *T) T {
	var zero T
	if value == nil {
		return zero
	}
	return *value
}

func historyTime(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	return model.Pointer(value.UTC())
}

func historySameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

// The transport encodes times as RFC 3339, which has no year beyond 9999.
// Entries carry UTC times, so the year is read on the UTC value: a zone offset
// can move a local year across either bound.
func historyValidTime(value time.Time) bool {
	year := value.UTC().Year()
	return !value.IsZero() && year >= 0 && year <= 9999
}

func historyOpaqueID(value string) bool {
	if len(value) != 64 {
		return false
	}
	for i := 0; i < len(value); i++ {
		if (value[i] < '0' || value[i] > '9') && (value[i] < 'a' || value[i] > 'f') {
			return false
		}
	}
	return true
}

func historyKnown(value string, choices ...string) string {
	if slices.Contains(choices, value) {
		return value
	}
	return "unknown"
}

func historyAvailability(value model.Availability) model.Availability {
	switch value {
	case model.Initializing, model.OK, model.Partial, model.Unavailable, model.Unsupported, model.OutOfScope:
		return value
	}
	return model.Unavailable
}

func historyFreshness(value model.Freshness) model.Freshness {
	if value == model.Fresh || value == model.Stale {
		return value
	}
	return model.Unknown
}

// historyBounded counts UTF-16 code units, as the browser's string length does.
func historyBounded(value string) bool {
	units := 0
	for _, char := range value {
		units++
		if char > 0xffff {
			units++
		}
		if units > historyTextLimit {
			return false
		}
	}
	return true
}

func historyEscaped(char rune) bool {
	return unicode.Is(unicode.Cc, char) || unicode.Is(unicode.Cf, char) || char == 0x034f || char == 0x2028 || char == 0x2029
}

// historySafe escapes the same characters as safe() in model.js: controls,
// format characters, the combining grapheme joiner and the line separators.
// Text with none of them is returned as it is. Anything that decodes to
// U+FFFD is copied, because the copy replaces invalid bytes with it.
func historySafe(value string) string {
	plain := true
	for _, char := range value {
		if char == utf8.RuneError || historyEscaped(char) {
			plain = false
			break
		}
	}
	if plain {
		return value
	}
	var out strings.Builder
	for _, char := range value {
		if !historyEscaped(char) {
			out.WriteRune(char)
		} else if char > 0xffff {
			fmt.Fprintf(&out, `\u{%X}`, char)
		} else {
			fmt.Fprintf(&out, `\u%04X`, char)
		}
	}
	return out.String()
}

// historyLabel cuts at 120 code points after escaping.
func historyLabel(value string) string {
	escaped := historySafe(value)
	count := 0
	for index := range escaped {
		if count == historyTextLimit {
			return escaped[:index]
		}
		count++
	}
	return escaped
}

// historyShortName keeps a basename and never a URL.
func historyShortName(value *string, fallback string) string {
	if value == nil || historyURLLike(*value) {
		return fallback
	}
	name := *value
	if index := strings.LastIndexAny(name, `\/`); index >= 0 {
		name = name[index+1:]
	}
	if name == "" {
		return fallback
	}
	return name
}

func historyLetter(char byte) bool {
	return (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z')
}

func historyDigit(char byte) bool { return char >= '0' && char <= '9' }

// historyURLLike reports a leading scheme followed by "://".
func historyURLLike(value string) bool {
	if value == "" || !historyLetter(value[0]) {
		return false
	}
	index := 1
	for index < len(value) && (historyLetter(value[index]) || historyDigit(value[index]) || strings.IndexByte("+.-", value[index]) >= 0) {
		index++
	}
	return strings.HasPrefix(value[index:], "://")
}

func historyRouteHost(value string) bool {
	if value == "" {
		return false
	}
	for i := 0; i < len(value); i++ {
		if !historyLetter(value[i]) && !historyDigit(value[i]) && strings.IndexByte("._:[]-", value[i]) < 0 {
			return false
		}
	}
	return true
}
