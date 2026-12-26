package collect

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/jochenrieger/aid/internal/model"
)

// DefaultMaxSnapshotBytes bounds the pre-encoded JSON retained in Store.
const DefaultMaxSnapshotBytes = 8 << 20

// ErrSnapshotTooLarge reports that a published snapshot's JSON encoding
// exceeded the Store's configured response byte limit.
var ErrSnapshotTooLarge = errors.New("snapshot exceeds response byte limit")

type sourceData struct {
	state       model.SourceState
	records     Result
	recordsRev  uint64
	invalidated bool
	// history marks a source inside history. reported is the tuple of its last
	// history event, which holds while known is set.
	history  bool
	reported historyTuple
	known    bool
}

type publishedSnapshot struct {
	snapshot  model.Snapshot
	json      []byte
	oversized bool
}

type correlationSourceKey struct {
	present        bool
	recordsRev     uint64
	generation     uint64
	availability   model.Availability
	freshness      model.Freshness
	complete       bool
	observedUnix   int64
	observedNano   int32
	observedOffset int
	dated          bool
}

type correlationCacheKey struct {
	native    correlationSourceKey
	ddev      correlationSourceKey
	tailscale correlationSourceKey
}

func makeCorrelationSourceKey(d *sourceData, state *model.SourceState, rev uint64, fresh model.Freshness) correlationSourceKey {
	if d == nil {
		return correlationSourceKey{}
	}
	st := d.state
	if state != nil {
		st = *state
	}
	key := correlationSourceKey{
		present:      true,
		recordsRev:   rev,
		generation:   st.ObservationGeneration,
		availability: st.Availability,
		freshness:    fresh,
		complete:     st.Complete,
	}
	if st.ObservationTime != nil {
		_, offset := st.ObservationTime.Zone()
		key.observedUnix = st.ObservationTime.Unix()
		key.observedNano = int32(st.ObservationTime.Nanosecond())
		key.observedOffset = offset
		key.dated = true
	}
	return key
}

// historyTuple is everything a history observer reads from a source besides
// its records and the publication time: the reducer's inputs from the state,
// the invalidated flag and the epoch. The Store replaces records only together
// with the generation or the observation time. A publication that repeats the
// tuple at a valid time therefore shows the observer nothing: the reducer
// would drop it as an unchanged generation with an unchanged coverage tuple.
type historyTuple struct {
	generation   uint64
	observed     time.Time
	dated        bool
	availability model.Availability
	freshness    model.Freshness
	complete     bool
	coverage     string
	version      string
	versioned    bool
	scope        string
	scoped       bool
	ttlMillis    int64
	invalidated  bool
	epoch        uint64
}

// tuple copies values only, so it allocates nothing.
func (d *sourceData) tuple(epoch uint64) historyTuple {
	tuple := historyTuple{generation: d.state.ObservationGeneration, availability: d.state.Availability, freshness: d.state.Freshness, complete: d.state.Complete,
		coverage: d.state.Coverage, ttlMillis: d.state.TTLMillis, invalidated: d.invalidated, epoch: epoch}
	if d.state.ObservationTime != nil {
		tuple.observed, tuple.dated = *d.state.ObservationTime, true
	}
	if d.state.Version != nil {
		tuple.version, tuple.versioned = *d.state.Version, true
	}
	if d.state.ObservationScopeID != nil {
		tuple.scope, tuple.scoped = *d.state.ObservationScopeID, true
	}
	return tuple
}

func (t historyTuple) equal(other historyTuple) bool {
	return t.generation == other.generation && t.dated == other.dated && t.observed.Equal(other.observed) &&
		t.availability == other.availability && t.freshness == other.freshness && t.complete == other.complete &&
		t.coverage == other.coverage && t.versioned == other.versioned && t.version == other.version &&
		t.scoped == other.scoped && t.scope == other.scope && t.ttlMillis == other.ttlMillis &&
		t.invalidated == other.invalidated && t.epoch == other.epoch
}

type StoreOption func(*Store)

// WithCorrelationCache opts the Store's correlator into correlation caching
// over the declared dependency sources. Only the built-in dependency IDs
// ("native", "ddev", "tailscale") are supported; any unknown ID disables
// caching. A publication where an undeclared source holds process, listener,
// project or exposure records bypasses the cache for that cycle.
func WithCorrelationCache(sources ...string) StoreOption {
	return func(s *Store) {
		if len(sources) == 0 {
			s.corrCacheEnabled = false
			s.corrDeps = nil
			return
		}
		deps := make(map[string]bool, len(sources))
		for _, id := range sources {
			switch id {
			case "native", "ddev", "tailscale":
				deps[id] = true
			default:
				s.corrCacheEnabled = false
				s.corrDeps = nil
				return
			}
		}
		s.corrDeps = deps
		s.corrCacheEnabled = true
	}
}

// WithMaxSnapshotBytes sets the maximum pre-encoded snapshot wire response
// size (including the trailing newline) that Store retains. An encoding whose
// wire size exceeds limit is dropped instead of retained and SnapshotJSON
// returns ErrSnapshotTooLarge.
func WithMaxSnapshotBytes(limit int) StoreOption {
	return func(s *Store) {
		if limit > 0 {
			s.maxJSONBytes = limit
		}
	}
}

type Store struct {
	mu                 sync.Mutex
	current            atomic.Pointer[publishedSnapshot]
	base               model.Snapshot
	order              []string
	data               map[string]*sourceData
	correlate          Correlator
	corrCacheEnabled   bool
	corrDeps           map[string]bool
	corrCached         bool
	corrKey            correlationCacheKey
	corrRows           []model.Correlation
	maxJSONBytes       int
	lastPublished      time.Time
	epoch              uint64
	definitionsRefresh chan struct{}
	observer           func([]HistoryEvent)
	events             []HistoryEvent
}

// SetHistoryObserver registers the receiver of every later publication and
// hands it the current one whole, so a reducer starts from the same first
// publication as a client. Afterwards a publication reaches the observer as
// one event per history source whose tuple changed since that source's last
// event, in Store order, and not at all when no tuple changed. The observer
// runs under the Store lock, at most once per publication. It must not block,
// do I/O or call the Store, and it must not keep or change the events, whose
// states and records are the Store's own and are passed without a copy.
func (s *Store) SetHistoryObserver(observer func([]HistoryEvent)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.observer = observer
	for _, d := range s.data {
		d.known = false
	}
	s.observe(s.current.Load().snapshot.GeneratedAt)
}

// observe reports the publication that publish just made at the given time.
// With no tuple to report it calls nobody and allocates nothing.
func (s *Store) observe(at time.Time) {
	if s.observer == nil {
		return
	}
	// An invalid publication time is a reducer input of its own, so such a
	// publication is reported whole and so is the one that follows it.
	valid := historyValidTime(at)
	events := s.events[:0]
	for _, id := range s.order {
		d := s.data[id]
		if !d.history {
			continue
		}
		tuple := d.tuple(s.epoch)
		if valid && d.known && tuple.equal(d.reported) {
			continue
		}
		d.reported, d.known = tuple, valid
		events = append(events, HistoryEvent{Source: id, State: d.state, Records: d.records, Invalidated: d.invalidated, Epoch: s.epoch, PublishedAt: at.UTC()})
	}
	if len(events) == 0 {
		return
	}
	s.observer(events)
	// Drop the references so retired records are not kept alive between publications.
	clear(events)
	s.events = events[:0]
}

func NewStore(host model.Host, mode, instance string, specs []SourceSpec, at time.Time, correlate Correlator, opts ...StoreOption) *Store {
	s := &Store{
		base:         model.Snapshot{SchemaVersion: model.SchemaVersion, CollectorInstance: instance, Host: copyHost(host), Mode: mode},
		data:         make(map[string]*sourceData),
		correlate:    correlate,
		maxJSONBytes: DefaultMaxSnapshotBytes,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	for _, spec := range specs {
		availability := model.Initializing
		diagnostics := []model.Diagnostic{}
		if spec.Disabled != "" {
			availability = spec.Disabled
			diagnostics = append(diagnostics, model.Diagnostic{Code: spec.Reason, Message: "Source is disabled for this runtime."})
		}
		s.order = append(s.order, spec.ID)
		state := copySourceState(model.SourceState{ID: spec.ID, Version: spec.Version, ExecutablePath: spec.ExecutablePath, ResolvedExecutablePath: spec.ResolvedExecutablePath, Availability: availability, Freshness: model.Unknown, Coverage: spec.Coverage, IntervalMillis: spec.Interval.Milliseconds(), TTLMillis: (3 * spec.Interval).Milliseconds(), Diagnostics: diagnostics})
		s.data[spec.ID] = &sourceData{state: state}
		_, s.data[spec.ID].history = historySourceNames[spec.ID]
	}
	s.mu.Lock()
	candidate, key, cacheable := s.buildCandidate(at, s.base.Host, "", nil, nil, 0, false, false)
	var rows []model.Correlation
	if s.correlate != nil {
		rows = normalizeCorrelations(s.correlate(candidate))
		if cacheable {
			s.corrKey = key
			s.corrRows = rows
			s.corrCached = true
		}
	}
	s.commitPublish(at, rows)
	s.mu.Unlock()
	return s
}

// Snapshot returns a detached copy. Neither readers nor source implementations
// can mutate the atomically published generation through a retained pointer.
func (s *Store) Snapshot() model.Snapshot { return copySnapshot(s.current.Load().snapshot) }

// ReadOnlySnapshot returns the atomically published immutable snapshot without
// cloning. Callers must never mutate any slice or pointer target in the result.
func (s *Store) ReadOnlySnapshot() model.Snapshot { return s.current.Load().snapshot }

// SnapshotJSON returns the pre-encoded JSON bytes of the atomically published
// snapshot. If the encoding exceeded the Store's byte limit, SnapshotJSON
// returns nil and ErrSnapshotTooLarge without retaining oversized bytes.
// Callers must treat the returned slice as read-only.
func (s *Store) SnapshotJSON() ([]byte, error) {
	published := s.current.Load()
	if published.oversized {
		return nil, ErrSnapshotTooLarge
	}
	return published.json, nil
}

func (s *Store) Apply(id string, result Result, attempt time.Time, duration time.Duration) {
	s.apply(id, result, attempt, duration, nil)
}

func (s *Store) discontinuityEpoch() uint64 { s.mu.Lock(); defer s.mu.Unlock(); return s.epoch }

func (s *Store) nextExpiry(at time.Time) (time.Duration, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var earliest time.Duration
	found := false
	for _, d := range s.data {
		if d.state.Freshness != model.Fresh || d.state.LastSuccess == nil {
			continue
		}
		remaining := d.state.LastSuccess.Add(time.Duration(d.state.TTLMillis) * time.Millisecond).Sub(at)
		if !found || remaining < earliest {
			earliest, found = remaining, true
		}
	}
	return earliest, found
}

func (s *Store) prepareApply(id string, d *sourceData, result Result, attempt time.Time, duration time.Duration, epoch *uint64) (model.SourceState, Result, uint64, bool, model.Host, time.Time) {
	nextState := copySourceState(d.state)
	nextRecords := d.records
	nextRev := d.recordsRev
	nextInvalidated := d.invalidated
	nextHost := copyHost(s.base.Host)

	nextState.LastAttempt = model.Pointer(attempt)
	nextState.DurationMillis = duration.Milliseconds()
	nextState.Availability = result.Availability
	nextState.Complete = result.Complete && result.Availability == model.OK
	nextState.Diagnostics = boundedDiagnostics(result.Diagnostics)
	if result.Metadata != nil {
		nextState.Version = copyPtr(result.Metadata.Version)
		nextState.ExecutablePath = copyPtr(result.Metadata.ExecutablePath)
		nextState.ResolvedExecutablePath = copyPtr(result.Metadata.ResolvedExecutablePath)
	}
	if result.DiscardPrevious || result.Availability == model.OutOfScope {
		nextRecords = Result{}
		nextRev++
		nextState.RecordCount = 0
		nextState.LastSuccess = nil
		nextState.ObservationTime = nil
		nextState.ObservationScopeID = nil
		nextInvalidated = false
	}
	if result.Availability == model.OK || result.Availability == model.Partial {
		if id == "native" && result.VerifiedBootID != nil {
			nextHost.BootID = copyPtr(result.VerifiedBootID)
			nextHost.BootIDReason = nil
		}
		observed := result.ObservedAt
		if observed.IsZero() {
			observed = attempt
		}
		nextRecords = result
		nextRev++
		nextState.LastSuccess = model.Pointer(observed)
		nextState.ObservationTime = model.Pointer(observed)
		if id == "containers" || id == "launchd-definitions" || id == "launchd-runtime" || id == "launchd-disabled" {
			nextState.ObservationScopeID = copyPtr(result.ObservationScopeID)
		}
		nextState.ObservationGeneration = s.base.Generation + 1
		nextState.RecordCount = len(result.Processes) + len(result.Listeners) + len(result.Projects) + len(result.Exposures) + len(result.Containers) + len(result.LaunchdDefinitions) + len(result.LaunchdRuntime) + len(result.LaunchdDisabled)
		nextInvalidated = epoch != nil && *epoch != s.epoch
	}
	published := attempt.Add(duration)
	// The source can start after the scheduler's attempt reading. Never age a
	// newly accepted local observation against an earlier estimated publication.
	if (result.Availability == model.OK || result.Availability == model.Partial) && result.ObservedAt.After(published) {
		published = result.ObservedAt
	}
	// Concurrent sources can finish out of order. A later writer must not make
	// another accepted observation appear to lie in this generation's future.
	// Discontinuity-invalidated observations are excluded from this clamp.
	for otherID, other := range s.data {
		inv, lastSuccess := other.invalidated, other.state.LastSuccess
		if otherID == id {
			inv, lastSuccess = nextInvalidated, nextState.LastSuccess
		}
		if !inv && lastSuccess != nil && lastSuccess.After(published) {
			published = *lastSuccess
		}
	}
	return nextState, nextRecords, nextRev, nextInvalidated, nextHost, published
}

func (s *Store) apply(id string, result Result, attempt time.Time, duration time.Duration, epoch *uint64) {
	result = copyResult(result)
	normalizeResult(&result)
	if result.Availability == "" {
		result.Availability = model.Unavailable
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if id == "launchd-definitions" {
		defer s.finishDefinitionsRefresh()
	}
	d, exists := s.data[id]
	if !exists {
		return
	}
	var (
		cachedRows  []model.Correlation
		cachedKey   correlationCacheKey
		cachedGen   uint64
		cachedEpoch uint64
		haveRows    bool
	)
	for {
		nextState, nextRecords, nextRev, nextInvalidated, nextHost, published := s.prepareApply(id, d, result, attempt, duration, epoch)
		candidate, key, cacheable := s.buildCandidate(published, nextHost, id, &nextState, &nextRecords, nextRev, nextInvalidated, false)
		var rows []model.Correlation
		if s.correlate != nil {
			if cacheable && s.corrCached && s.corrKey == key {
				rows = s.corrRows
			} else if haveRows && ((cacheable && cachedKey == key) || (!cacheable && cachedGen == s.base.Generation && cachedEpoch == s.epoch)) {
				rows = cachedRows
			} else {
				// Run the correlator (which may call filepath.EvalSymlinks) without holding s.mu.
				genBefore, epochBefore := s.base.Generation, s.epoch
				correlate := s.correlate
				s.mu.Unlock()
				computed := normalizeCorrelations(correlate(candidate))
				s.mu.Lock()
				cachedRows, cachedKey, cachedGen, cachedEpoch, haveRows = computed, key, genBefore, epochBefore, true
				continue
			}
		}
		s.base.Host = nextHost
		d.state = nextState
		d.records = nextRecords
		d.recordsRev = nextRev
		d.invalidated = nextInvalidated
		if s.correlate != nil {
			if cacheable {
				s.corrKey = key
				s.corrRows = rows
				s.corrCached = true
			} else {
				s.corrCached = false
				s.corrRows = nil
			}
		}
		s.commitPublish(published, rows)
		s.observe(published)
		return
	}
}

func boundedDiagnostics(input []model.Diagnostic) []model.Diagnostic {
	output := []model.Diagnostic{}
	for _, d := range input {
		if len(output) == 8 {
			break
		}
		if len(d.Code) > 80 {
			d.Code = d.Code[:80]
		}
		if len(d.Message) > 256 {
			d.Message = d.Message[:256]
		}
		output = append(output, d)
	}
	return output
}

// Refresh expires retained records. Discontinuity forces staleness even when a
// backward wall-clock jump would otherwise make old observations look recent.
func (s *Store) Refresh(at time.Time, discontinuity bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	startEpoch, startGen := s.epoch, s.base.Generation
	var (
		cachedRows  []model.Correlation
		cachedKey   correlationCacheKey
		cachedGen   uint64
		cachedEpoch uint64
		haveRows    bool
	)
	for {
		if !discontinuity && s.base.Generation != startGen {
			if s.epoch != startEpoch {
				return
			}
			// Keep a retried ordinary refresh from publishing an earlier
			// timestamp than a newer observation committed while unlocked.
			if !s.lastPublished.IsZero() && at.Before(s.lastPublished) {
				at = s.lastPublished
			}
		}
		changed := discontinuity
		for _, d := range s.data {
			inv := d.invalidated || (discontinuity && d.state.LastSuccess != nil)
			if d.state.Freshness != freshnessOf(&d.state, inv, at) {
				changed = true
			}
		}
		if !changed {
			return
		}
		candidate, key, cacheable := s.buildCandidate(at, s.base.Host, "", nil, nil, 0, false, discontinuity)
		var rows []model.Correlation
		if s.correlate != nil {
			if cacheable && s.corrCached && s.corrKey == key {
				rows = s.corrRows
			} else if haveRows && ((cacheable && cachedKey == key) || (!cacheable && cachedGen == s.base.Generation && cachedEpoch == s.epoch)) {
				rows = cachedRows
			} else {
				genBefore, epochBefore := s.base.Generation, s.epoch
				correlate := s.correlate
				s.mu.Unlock()
				computed := normalizeCorrelations(correlate(candidate))
				s.mu.Lock()
				cachedRows, cachedKey, cachedGen, cachedEpoch, haveRows = computed, key, genBefore, epochBefore, true
				continue
			}
		}
		if discontinuity {
			s.epoch++
			s.finishDefinitionsRefresh()
			for _, d := range s.data {
				if d.state.LastSuccess != nil {
					d.invalidated = true
				}
			}
		}
		if s.correlate != nil {
			if cacheable {
				s.corrKey = key
				s.corrRows = rows
				s.corrCached = true
			} else {
				s.corrCached = false
				s.corrRows = nil
			}
		}
		s.commitPublish(at, rows)
		s.observe(at)
		return
	}
}

func freshness(d *sourceData, at time.Time) model.Freshness {
	return freshnessOf(&d.state, d.invalidated, at)
}

func freshnessOf(state *model.SourceState, invalidated bool, at time.Time) model.Freshness {
	if state.LastSuccess == nil {
		return model.Unknown
	}
	age := at.Sub(*state.LastSuccess)
	usable := state.Availability == model.OK || state.Availability == model.Partial
	if invalidated || !usable || age < 0 || age >= time.Duration(state.TTLMillis)*time.Millisecond {
		return model.Stale
	}
	return model.Fresh
}

// buildCandidate assembles a read-only candidate snapshot and its correlation
// cache key without mutating s.data. All record slices come from immutable
// Result values; source states are copied.
func (s *Store) buildCandidate(at time.Time, host model.Host, overrideID string, overrideState *model.SourceState, overrideRecords *Result, overrideRev uint64, overrideInv bool, discontinuity bool) (model.Snapshot, correlationCacheKey, bool) {
	snapshot := s.base
	snapshot.Generation = s.base.Generation + 1
	snapshot.Host = copyHost(host)
	snapshot.GeneratedAt = at.UTC()
	snapshot.Sources = make([]model.SourceState, 0, len(s.order))
	snapshot.Processes = []model.Process{}
	snapshot.Listeners = []model.Listener{}
	snapshot.Projects = []model.Project{}
	snapshot.Exposures = []model.Exposure{}
	snapshot.Containers = []model.Container{}
	snapshot.LaunchdDefinitions = []model.LaunchdDefinition{}
	snapshot.LaunchdRuntime = []model.LaunchdRuntime{}
	snapshot.LaunchdDisabled = []model.LaunchdDisabled{}
	snapshot.Correlations = []model.Correlation{}

	var key correlationCacheKey
	cacheable := s.corrCacheEnabled
	for _, id := range s.order {
		d := s.data[id]
		st := d.state
		rec := d.records
		rev := d.recordsRev
		inv := d.invalidated
		if id == overrideID && overrideState != nil {
			st = *overrideState
			rec = *overrideRecords
			rev = overrideRev
			inv = overrideInv
		}
		if discontinuity && st.LastSuccess != nil {
			inv = true
		}
		st = copySourceState(st)
		st.Freshness = freshnessOf(&st, inv, at)
		snapshot.Sources = append(snapshot.Sources, st)
		snapshot.Processes = append(snapshot.Processes, rec.Processes...)
		snapshot.Listeners = append(snapshot.Listeners, rec.Listeners...)
		snapshot.Projects = append(snapshot.Projects, rec.Projects...)
		snapshot.Exposures = append(snapshot.Exposures, rec.Exposures...)
		snapshot.Containers = append(snapshot.Containers, rec.Containers...)
		snapshot.LaunchdDefinitions = append(snapshot.LaunchdDefinitions, rec.LaunchdDefinitions...)
		snapshot.LaunchdRuntime = append(snapshot.LaunchdRuntime, rec.LaunchdRuntime...)
		snapshot.LaunchdDisabled = append(snapshot.LaunchdDisabled, rec.LaunchdDisabled...)
		if s.corrDeps[id] {
			switch id {
			case "native":
				key.native = makeCorrelationSourceKey(d, &st, rev, st.Freshness)
			case "ddev":
				key.ddev = makeCorrelationSourceKey(d, &st, rev, st.Freshness)
			case "tailscale":
				key.tailscale = makeCorrelationSourceKey(d, &st, rev, st.Freshness)
			}
		} else if len(rec.Processes) > 0 || len(rec.Listeners) > 0 || len(rec.Projects) > 0 || len(rec.Exposures) > 0 {
			// Enforce declared source ownership: an undeclared source supplying
			// correlation-domain records bypasses the cache.
			cacheable = false
		}
	}
	return snapshot, key, cacheable
}

// commitPublish finalizes source freshness in s.data, encodes the immutable
// snapshot JSON once, and atomically publishes it. Caller holds s.mu.
func (s *Store) commitPublish(at time.Time, correlations []model.Correlation) {
	s.base.Generation++
	s.lastPublished = at.UTC()
	snapshot := s.base
	snapshot.Host = copyHost(s.base.Host)
	snapshot.GeneratedAt = s.lastPublished
	snapshot.Sources = make([]model.SourceState, 0, len(s.order))
	snapshot.Processes = []model.Process{}
	snapshot.Listeners = []model.Listener{}
	snapshot.Projects = []model.Project{}
	snapshot.Exposures = []model.Exposure{}
	snapshot.Containers = []model.Container{}
	snapshot.LaunchdDefinitions = []model.LaunchdDefinition{}
	snapshot.LaunchdRuntime = []model.LaunchdRuntime{}
	snapshot.LaunchdDisabled = []model.LaunchdDisabled{}
	if correlations == nil {
		snapshot.Correlations = []model.Correlation{}
	} else {
		snapshot.Correlations = correlations
	}
	for _, id := range s.order {
		d := s.data[id]
		d.state.Freshness = freshness(d, at)
		snapshot.Sources = append(snapshot.Sources, copySourceState(d.state))
		snapshot.Processes = append(snapshot.Processes, d.records.Processes...)
		snapshot.Listeners = append(snapshot.Listeners, d.records.Listeners...)
		snapshot.Projects = append(snapshot.Projects, d.records.Projects...)
		snapshot.Exposures = append(snapshot.Exposures, d.records.Exposures...)
		snapshot.Containers = append(snapshot.Containers, d.records.Containers...)
		snapshot.LaunchdDefinitions = append(snapshot.LaunchdDefinitions, d.records.LaunchdDefinitions...)
		snapshot.LaunchdRuntime = append(snapshot.LaunchdRuntime, d.records.LaunchdRuntime...)
		snapshot.LaunchdDisabled = append(snapshot.LaunchdDisabled, d.records.LaunchdDisabled...)
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		panic("invalid internal snapshot model")
	}
	published := &publishedSnapshot{snapshot: snapshot}
	if s.maxJSONBytes > 0 && len(encoded)+1 > s.maxJSONBytes {
		published.oversized = true
	} else {
		published.json = encoded
	}
	s.current.Store(published)
}

// DefinitionSelection contains only bounded label candidates and detached source
// evidence. A failed read may retain its scope but supplies no current candidates.
type DefinitionCandidate struct{ ID, Label string }
type DefinitionSelection struct {
	State       model.SourceState
	Candidates  []DefinitionCandidate
	Invalidated bool
}

// BeginDefinitionRefresh is injected into the definitions source. A terminal
// Apply (including cancellation) or clock discontinuity releases waiting readers.
func (s *Store) BeginDefinitionRefresh() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.definitionsRefresh == nil {
		s.definitionsRefresh = make(chan struct{})
	}
}
func (s *Store) finishDefinitionsRefresh() {
	if s.definitionsRefresh != nil {
		close(s.definitionsRefresh)
		s.definitionsRefresh = nil
	}
}

// endDefinitionRefresh releases waiting definition-selection readers if a
// scheduled definitions refresh is abandoned before Store.apply runs.
func (s *Store) endDefinitionRefresh() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finishDefinitionsRefresh()
}

// LaunchdSelection waits once for an overlapping definitions publication. It
// never holds the Store lock during a wait and never collects or polls. The
// injected clock is read after completion, under the lock, so new observations
// are not compared with a timestamp captured before the wait. It must be pure.
func (s *Store) LaunchdSelection(ctx context.Context, now func() time.Time, expectedScope string) DefinitionSelection {
	if ctx.Err() != nil {
		return s.canceledLaunchdSelection(expectedScope)
	}
	if now == nil {
		return DefinitionSelection{}
	}
	s.mu.Lock()
	pending := s.definitionsRefresh
	s.mu.Unlock()
	if pending != nil {
		select {
		case <-pending:
		case <-ctx.Done():
			return s.canceledLaunchdSelection(expectedScope)
		}
	}
	if ctx.Err() != nil {
		return s.canceledLaunchdSelection(expectedScope)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		return DefinitionSelection{Invalidated: s.launchdSelectionInvalidated(expectedScope)}
	}
	at := now()
	if ctx.Err() != nil {
		return DefinitionSelection{Invalidated: s.launchdSelectionInvalidated(expectedScope)}
	}
	d := s.data["launchd-definitions"]
	if d == nil {
		return DefinitionSelection{}
	}
	out := DefinitionSelection{State: copySourceState(d.state), Candidates: []DefinitionCandidate{}, Invalidated: d.state.Availability == model.OutOfScope || (d.state.ObservationGeneration > 0 && d.state.ObservationScopeID == nil)}
	out.State.Freshness = freshness(d, at)
	if out.State.Freshness != model.Fresh || (out.State.Availability != model.OK && out.State.Availability != model.Partial) || out.State.ObservationScopeID == nil || out.State.ObservationTime == nil {
		return out
	}
	for _, row := range d.records.LaunchdDefinitions {
		if len(out.Candidates) == 2048 {
			break
		}
		if row.SourceID != "launchd-definitions" || row.DefinitionPresent == nil || !*row.DefinitionPresent || row.ParseStatus != "parsed" || row.Label == nil || !row.ObservedAt.Equal(*out.State.ObservationTime) || !validSelectionLabel(*row.Label) {
			continue
		}
		out.Candidates = append(out.Candidates, DefinitionCandidate{ID: row.ID, Label: *row.Label})
	}
	return out
}
func validSelectionLabel(label string) bool {
	if label == "" || len(label) > 256 || !utf8.ValidString(label) {
		return false
	}

	return true
}

// A canceled consumer may learn only that its old namespace was invalidated.
// This never waits or reads the clock, and returns no new observation metadata.
func (s *Store) canceledLaunchdSelection(expectedScope string) DefinitionSelection {
	s.mu.Lock()
	defer s.mu.Unlock()
	return DefinitionSelection{Invalidated: s.launchdSelectionInvalidated(expectedScope)}
}
func (s *Store) launchdSelectionInvalidated(expectedScope string) bool {
	d := s.data["launchd-definitions"]
	if d == nil {
		return false
	}
	if d.state.Availability == model.OutOfScope || (d.state.ObservationGeneration > 0 && d.state.ObservationScopeID == nil) {
		return true
	}
	return expectedScope != "" && d.state.ObservationScopeID != nil && *d.state.ObservationScopeID != expectedScope
}
