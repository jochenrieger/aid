package collect

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/state"
)

// The ledger retains the reducer's entries and its own markers. It has three
// sides. The observer side runs under the Store lock: it feeds the reducer,
// applies the coverage-churn bound and the boot rule, and hands entries to a
// bounded queue without blocking or I/O. One writer goroutine owns the file
// and the retained content: it assigns sequences, appends and syncs batches,
// compacts and publishes. The serving side reads an immutable view through an
// atomic pointer and never touches the file. Every time comes from the
// injected Clock; real timers only decide when the writer wakes.

const (
	// HistoryFormat and HistoryRules are what this binary writes into a header.
	HistoryFormat = 1
	HistoryRules  = 1
	// The nominal caps. A compaction starts at 110 percent of either and
	// reduces the content to 90 percent.
	HistoryEntryCap = 5000
	HistoryByteCap  = 4 << 20
	// HistoryPageLimit bounds the entries of one response.
	HistoryPageLimit = 1000

	historyQueueLimit     = 1024
	historySyncInterval   = 2 * time.Second
	historyMaintenance    = time.Minute
	historyAgeLimit       = 7 * 24 * time.Hour
	historyAgeDelay       = time.Hour
	historyCoalesceWindow = 10 * time.Minute
	historyChurnLimit     = 20
	historyChurnWindow    = time.Hour
	// A listener recorded as added and, less than a minute of observation
	// time later, as removed is forgotten once its removal lies ten minutes
	// behind the newest retained entry.
	historyBriefLifetime = time.Minute
	historyBriefDelay    = 10 * time.Minute
	// historyPersistLabels is the label persistence switch of plan 012. Its
	// off value stores the placeholder in every new entry and leaves old
	// entries as they are.
	historyPersistLabels = true
	historyLabelWithheld = "label withheld"
)

func ledgerTrigger(limit int) int { return limit + limit/10 }
func ledgerTarget(limit int) int  { return limit - limit/10 }

// HistoryUnavailableReason is the closed set of reasons for an unavailable
// history.
type HistoryUnavailableReason string

const (
	HistoryDisabled    HistoryUnavailableReason = "disabled"
	HistoryForeignHost HistoryUnavailableReason = "foreign-host"
	HistoryNewerFormat HistoryUnavailableReason = "newer-format"
	HistoryOlderFormat HistoryUnavailableReason = "older-format"
	HistoryUnsafeFile  HistoryUnavailableReason = "unsafe-file"
	HistoryOversize    HistoryUnavailableReason = "oversize"
	HistoryUnreadable  HistoryUnavailableReason = "unreadable"
	HistoryWriteFailed HistoryUnavailableReason = "write-failed"
)

// HistoryPage is the data of one history response. Entries ascend by
// sequence, number at most HistoryPageLimit and are detached copies; the
// response size cut and its truncated flag belong to the handler.
// RetainedFrom and EntryCount describe the whole view, not the page.
type HistoryPage struct {
	Available    bool
	Reason       *HistoryUnavailableReason
	LedgerID     *string
	HostID       string
	Mode         string
	Sequence     uint64
	RetainedFrom *uint64
	Dropped      uint64
	EntryCount   int
	Entries      []HistoryEntry
}

// HistoryProvider serves retained history from memory, with no file I/O.
// Without a cursor the newest entries are returned; with one, the oldest
// entries newer than it.
type HistoryProvider interface {
	History(after *uint64) HistoryPage
}

// ledgerStorage is the file side of the ledger, satisfied by state.LedgerFile.
type ledgerStorage interface {
	Append(lines [][]byte) error
	Sync() error
	Replace(content []byte) error
	WriteHeader(header []byte) error
	Close() error
}

type LedgerConfig struct {
	// Directory is the private state directory, whose instance lock the caller
	// holds until after Close. Fixture mode and a disabled ledger never read it.
	Directory string
	HostID    string
	// Instance is the collector instance written into every marker.
	Instance string
	// Mode is "live" or "fixture". The fixture ledger stays in memory.
	Mode string
	// Disabled is --history=off: the file is neither read nor written.
	Disabled bool
	Clock    Clock

	// Test settings: the batch interval, a wrapper around the opened file and
	// the off value of the label persistence switch.
	interval time.Duration
	storage  func(ledgerStorage) ledgerStorage
	withhold bool
}

type ledgerHeader struct {
	Format        int       `json:"format"`
	Rules         int       `json:"rules"`
	HostID        string    `json:"hostId"`
	LedgerID      string    `json:"ledgerId"`
	CreatedAt     time.Time `json:"createdAt"`
	SequenceFloor uint64    `json:"sequenceFloor"`
	Dropped       uint64    `json:"dropped"`
}

// encode pads the header with spaces to one line of fixed width, so it can be
// rewritten in place.
func (h ledgerHeader) encode() ([]byte, error) {
	data, err := json.Marshal(h)
	if err != nil || len(data) >= state.LedgerHeaderSize {
		return nil, state.ErrLedgerWriteFailed
	}
	line := make([]byte, state.LedgerHeaderSize)
	for i := copy(line, data); i < len(line)-1; i++ {
		line[i] = ' '
	}
	line[len(line)-1] = '\n'
	return line, nil
}

func ledgerIDValid(value string) bool {
	if len(value) != 32 {
		return false
	}
	for i := 0; i < len(value); i++ {
		if (value[i] < '0' || value[i] > '9') && (value[i] < 'a' || value[i] > 'f') {
			return false
		}
	}
	return true
}

// parseLedgerHeader reads the versions first, so a newer file is recognised
// whatever else its header holds.
func parseLedgerHeader(line []byte, hostID string) (ledgerHeader, HistoryUnavailableReason) {
	var header ledgerHeader
	if len(line) != state.LedgerHeaderSize || line[len(line)-1] != '\n' {
		return header, HistoryUnreadable
	}
	text := line[:len(line)-1]
	for len(text) > 0 && text[len(text)-1] == ' ' {
		text = text[:len(text)-1]
	}
	var versions struct {
		Format *int `json:"format"`
		Rules  *int `json:"rules"`
	}
	if json.Unmarshal(text, &versions) != nil || versions.Format == nil || versions.Rules == nil {
		return header, HistoryUnreadable
	}
	if *versions.Format > HistoryFormat || *versions.Rules > HistoryRules {
		return header, HistoryNewerFormat
	}
	if *versions.Format < HistoryFormat {
		return header, HistoryOlderFormat
	}
	if historyDecode(text, &header) != nil || header.Rules < 0 || header.HostID == "" || !historyBounded(header.HostID) || !ledgerIDValid(header.LedgerID) ||
		!historyValidTime(header.CreatedAt) || header.SequenceFloor > historyMaxSafeInteger || header.Dropped > historyMaxSafeInteger {
		return ledgerHeader{}, HistoryUnreadable
	}
	if header.HostID != hostID {
		return header, HistoryForeignHost
	}
	return header, ""
}

func newLedgerID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(id[:]), nil
}

func ledgerReason(err error) HistoryUnavailableReason {
	switch {
	case errors.Is(err, state.ErrLedgerUnsafe):
		return HistoryUnsafeFile
	case errors.Is(err, state.ErrLedgerOversize):
		return HistoryOversize
	case errors.Is(err, state.ErrLedgerWriteFailed):
		return HistoryWriteFailed
	}
	return HistoryUnreadable
}

func ledgerRestartMarker(entry HistoryEntry) bool {
	return entry.Kind == HistoryKindMarker && entry.Reason != nil && ledgerRestartRank(*entry.Reason) > 0
}

// ledgerRestartRank orders the reasons of restart markers by precedence.
func ledgerRestartRank(reason HistoryReason) int {
	switch reason {
	case HistoryReasonLedgerRepaired:
		return 3
	case HistoryReasonRulesChanged:
		return 2
	case HistoryReasonCollectorRestarted:
		return 1
	}
	return 0
}

// ledgerCoalescible returns where the trailing run of the previous open
// starts, or -1 when nothing is coalesced: no restart markers are retained, a
// resource entry follows them, or they are ten minutes old or dated ahead of
// this open. The last is the conservative rule after a backward clock step:
// an age that cannot be measured does not coalesce.
func ledgerCoalescible(entries []HistoryEntry, at time.Time) int {
	last := -1
	for i := len(entries) - 1; i >= 0 && last < 0; i-- {
		if entries[i].Domain != HistoryDomainSourceCoverage {
			return -1
		}
		if ledgerRestartMarker(entries[i]) {
			last = i
		}
	}
	if last < 0 {
		return -1
	}
	start := last
	for start > 0 && ledgerRestartMarker(entries[start-1]) && *entries[start-1].CollectorInstance == *entries[last].CollectorInstance {
		start--
	}
	if age := at.Sub(entries[start].RecordedAt); age < 0 || age >= historyCoalesceWindow {
		return -1
	}
	return start
}

func (p *HistoryProjection) clone() *HistoryProjection {
	if p == nil {
		return nil
	}
	out := HistoryProjection{Listener: historyCopy(p.Listener), Project: historyCopy(p.Project)}
	if p.Route != nil {
		route := *p.Route
		route.Funnel = historyCopy(route.Funnel)
		out.Route = &route
	}
	if p.Container != nil {
		container := *p.Container
		container.State = historyCopy(container.State)
		container.Ports = make([]HistoryPortValue, len(p.Container.Ports))
		for i, tuple := range p.Container.Ports {
			tuple.PublicPort, tuple.BindAddress = historyCopy(tuple.PublicPort), historyCopy(tuple.BindAddress)
			container.Ports[i] = tuple
		}
		out.Container = &container
	}
	if p.Coverage != nil {
		out.Coverage = p.Coverage.clone()
	}
	return &out
}

func (e HistoryEntry) clone() HistoryEntry {
	e.EntityID, e.Reason, e.Count = historyCopy(e.EntityID), historyCopy(e.Reason), historyCopy(e.Count)
	e.CollectorInstance, e.BootID = historyCopy(e.CollectorInstance), historyCopy(e.BootID)
	e.ObservedAt, e.PreviousObservedAt = historyCopy(e.ObservedAt), historyCopy(e.PreviousObservedAt)
	e.Before, e.After = e.Before.clone(), e.After.clone()
	return e
}

// ledgerView is what the API serves: the retained content minus age-excluded
// entries. It is never changed after publication.
type ledgerView struct {
	reason   HistoryUnavailableReason
	ledgerID string
	sequence uint64
	dropped  uint64
	entries  []HistoryEntry
}

// ledgerMeta accompanies one retained entry: the bytes of its line and, while
// it is behind the age cutoff, the running time at which it first fell behind.
type ledgerMeta struct {
	size   int
	behind bool
	since  time.Duration
}

// ledgerChurn is the coverage-churn state of one source. The window is
// anchored at its first counted entry.
type ledgerChurn struct {
	anchored   bool
	start      time.Duration
	count      int
	active     bool
	suppressed int
	previous   *time.Time
}

// ledgerPressure is the writer-side flag of one source whose queued entries
// were dropped or whose entry the writer refused.
type ledgerPressure struct {
	at   time.Time
	boot *string
}

type ledgerRequestKind int

const (
	ledgerFlush ledgerRequestKind = iota
	ledgerMaintain
	ledgerClose
	ledgerAbandon
)

type ledgerRequest struct {
	kind ledgerRequestKind
	done chan struct{}
}

type Ledger struct {
	clock    Clock
	mode     string
	hostID   string
	instance string
	withhold bool
	interval time.Duration
	running  bool

	view      atomic.Pointer[ledgerView]
	discarded atomic.Uint64

	// mu guards the observer side and the queue. No I/O happens under it.
	mu       sync.Mutex
	closed   bool
	reducer  *HistoryReducer
	churn    map[string]*ledgerChurn
	queue    []HistoryEntry
	pressure map[string]ledgerPressure
	// recorded is the last recorded boot ID, verified the one of this process.
	recorded *string
	verified *string

	wake      chan struct{}
	requests  chan ledgerRequest
	done      chan struct{}
	closeOnce sync.Once

	// The rest belongs to the open and then to the writer goroutine.
	file     ledgerStorage
	header   ledgerHeader
	base     uint64
	trimmed  uint64
	rejected uint64
	next     uint64
	entries  []HistoryEntry
	meta     []ledgerMeta
	bytes    int
	observed map[string]time.Time
	written  time.Duration
	aged     time.Duration
	failed   bool
}

// OpenLedger opens the ledger for this process and writes its restart
// markers. It always returns a ledger: one that cannot be used serves its
// reason and records nothing, so serving never depends on it.
func OpenLedger(config LedgerConfig) *Ledger {
	l := &Ledger{clock: config.Clock, mode: config.Mode, hostID: config.HostID, instance: config.Instance,
		withhold: !historyPersistLabels || config.withhold, interval: config.interval,
		reducer: NewHistoryReducer(), churn: make(map[string]*ledgerChurn), pressure: make(map[string]ledgerPressure), observed: make(map[string]time.Time),
		wake: make(chan struct{}, 1), requests: make(chan ledgerRequest), done: make(chan struct{})}
	if l.clock == nil {
		l.clock = NewSystemClock()
	}
	if l.mode == "" {
		l.mode = "live"
	}
	if l.interval <= 0 {
		l.interval = historySyncInterval
	}
	reason := HistoryDisabled
	if !config.Disabled {
		reason = l.open(config)
	}
	if reason != "" {
		l.closed = true
		l.entries, l.meta, l.bytes = nil, nil, 0
		l.view.Store(&ledgerView{reason: reason})
		close(l.done)
		return l
	}
	l.running = true
	go l.run()
	return l
}

// open reads and recovers the file, decides whether this open compacts, and
// writes one restart marker per history source: inside the compaction's temp
// file when it compacts, appended and synced otherwise.
func (l *Ledger) open(config LedgerConfig) HistoryUnavailableReason {
	now := l.clock.Now()
	at := now.Wall.UTC()
	var header ledgerHeader
	var last uint64
	fresh, repaired := true, false
	if l.mode != "fixture" && state.LedgerPersistent() {
		file, err := state.OpenLedger(config.Directory)
		if err != nil {
			return ledgerReason(err)
		}
		var reason HistoryUnavailableReason
		scan, err := file.Scan(func(line []byte) bool {
			header, reason = parseLedgerHeader(line, l.hostID)
			return reason == ""
		}, func(line []byte) bool {
			// Decoding checks the shape only. Every line must also pass the
			// closed sets and carry an ascending sequence.
			var entry HistoryEntry
			if json.Unmarshal(line, &entry) != nil || entry.Validate() != nil || entry.Sequence <= last {
				return false
			}
			last = entry.Sequence
			l.entries = append(l.entries, entry)
			l.meta = append(l.meta, ledgerMeta{size: len(line) + 1})
			l.bytes += len(line) + 1
			return true
		})
		// A file that is not this installation's usable ledger stays untouched,
		// its temp file included.
		if err == nil && reason == "" {
			_, err = file.RemoveStaleTemp()
		}
		// A torn final line was never synced or served. Cutting it is not a repair.
		if err == nil && reason == "" && scan.Torn {
			err = file.Truncate(scan.End)
		}
		if err != nil || reason != "" {
			file.Close()
			if reason == "" {
				reason = ledgerReason(err)
			}
			return reason
		}
		fresh, repaired = scan.Header == nil, scan.Bad
		l.file = file
		if config.storage != nil {
			l.file = config.storage(file)
		}
	}
	own := HistoryReasonCollectorRestarted
	compact := fresh || repaired || header.Rules < HistoryRules
	if fresh || repaired {
		id, err := newLedgerID()
		if err != nil {
			l.release()
			return HistoryWriteFailed
		}
		if fresh {
			header = ledgerHeader{Format: HistoryFormat, Rules: HistoryRules, HostID: l.hostID}
		} else {
			// The bad line and what followed it may have been served. A new
			// ledgerId makes clients reset instead of meeting reused sequences.
			own = HistoryReasonLedgerRepaired
		}
		header.LedgerID, header.CreatedAt, header.Dropped = id, at, 0
	} else if header.Rules < HistoryRules {
		own = HistoryReasonRulesChanged
	}
	l.header, l.base = header, header.Dropped
	l.next = max(header.SequenceFloor, last) + 1

	// The last recorded boot ID is read before coalescing removes anything.
	for i := len(l.entries) - 1; i >= 0; i-- {
		if entry := l.entries[i]; entry.Kind == HistoryKindMarker && entry.BootID != nil {
			l.recorded = historyCopy(entry.BootID)
			break
		}
	}
	inherited := make(map[string]HistoryEntry)
	if start := ledgerCoalescible(l.entries, at); start >= 0 {
		for _, entry := range l.entries[start:] {
			if _, seen := inherited[entry.Source]; !seen && ledgerRestartMarker(entry) {
				inherited[entry.Source] = entry
			}
		}
		for _, meta := range l.meta[start:] {
			l.bytes -= meta.size
		}
		l.entries, l.meta = l.entries[:start], l.meta[:start]
		compact = true
	}
	// A collector restarted more often than once an hour never reaches the
	// hourly timer, so brief listener pairs are forgotten at the open as well.
	if brief := ledgerBrief(l.entries); brief != nil {
		kept := 0
		for i := range l.entries {
			if brief[i] {
				l.bytes -= l.meta[i].size
				continue
			}
			l.entries[kept], l.meta[kept] = l.entries[i], l.meta[i]
			kept++
		}
		l.entries, l.meta = l.entries[:kept], l.meta[:kept]
		compact = true
	}
	l.renote()
	markers := make([]HistoryEntry, 0, len(historySourceOrder))
	for _, source := range historySourceOrder {
		reason, previous := own, l.newest(source)
		if removed, found := inherited[source]; found {
			// The start of the unobserved interval and a repair or rules
			// change survive consecutive restarts.
			previous = removed.PreviousObservedAt
			if previous == nil {
				previous = &removed.RecordedAt
			}
			if ledgerRestartRank(*removed.Reason) > ledgerRestartRank(reason) {
				reason = *removed.Reason
			}
		}
		markers = append(markers, l.marker(source, reason, at, previous, nil))
	}
	records, lines := l.stage(markers, at)
	if err := l.commit(records, lines, compact); err != nil {
		l.release()
		return HistoryWriteFailed
	}
	l.written, l.aged = now.Monotonic, now.Monotonic
	l.publish(now)
	return ""
}

func (l *Ledger) release() {
	if l.file != nil {
		l.file.Close()
		l.file = nil
	}
}

func (l *Ledger) marker(source string, reason HistoryReason, at time.Time, previous *time.Time, boot *string) HistoryEntry {
	return HistoryEntry{Kind: HistoryKindMarker, Domain: HistoryDomainSourceCoverage, Source: source, Reason: model.Pointer(reason),
		CollectorInstance: model.Pointer(l.instance), BootID: historyCopy(boot), PreviousObservedAt: historyTime(previous), RecordedAt: at.UTC()}
}

// note keeps the newest observation time the retained entries hold for a
// source. Restart markers do not count, because under coalescing their time
// can be a restart time, and boot markers carry none.
func (l *Ledger) note(entry HistoryEntry) {
	if at, noted := ledgerNoted(entry); noted && at.After(l.observed[entry.Source]) {
		l.observed[entry.Source] = at
	}
}

// ledgerNoted returns the newest observation time note keeps for an entry.
func ledgerNoted(entry HistoryEntry) (time.Time, bool) {
	if entry.Kind == HistoryKindMarker && *entry.Reason != HistoryReasonLedgerBackpressure && *entry.Reason != HistoryReasonCoverageChurn {
		return time.Time{}, false
	}
	var at time.Time
	known := false
	for _, value := range []*time.Time{entry.ObservedAt, entry.PreviousObservedAt} {
		if value != nil && (!known || value.After(at)) {
			at, known = *value, true
		}
	}
	return at, known
}

// ledgerBrief marks the brief listener pairs to forget, or returns nil when
// there is none. A pair is a listener's observed-added entry and the
// observed-removed entry that follows it with no other entry of that listener
// between them, less than a minute of observation time apart. It is forgotten
// once the removal was recorded ten minutes before the newest retained entry,
// which is a relative age like the age rule's. Two things stay as they are:
// the reducer, so the page's session list still shows such a listener, and
// the newest observation time the entries hold for the native source, which
// dates the start of an unobserved interval in a later marker; a pair that
// alone carries that time is kept until another native entry does.
func ledgerBrief(entries []HistoryEntry) []bool {
	if len(entries) == 0 {
		return nil
	}
	cutoff := entries[len(entries)-1].RecordedAt.Add(-historyBriefDelay)
	last := make(map[string]int)
	type pair struct{ added, removed int }
	var pairs []pair
	paired := make([]bool, len(entries))
	for i, entry := range entries {
		if entry.Source != "native" || entry.Domain != HistoryDomainListener || entry.EntityID == nil {
			continue
		}
		id := *entry.EntityID
		previous, seen := last[id]
		if seen && entry.Kind == HistoryKindObservedRemoved && entries[previous].Kind == HistoryKindObservedAdded &&
			entry.ObservedAt != nil && entries[previous].ObservedAt != nil && !entry.RecordedAt.After(cutoff) {
			if lived := entry.ObservedAt.Sub(*entries[previous].ObservedAt); lived >= 0 && lived < historyBriefLifetime {
				pairs = append(pairs, pair{previous, i})
				paired[previous], paired[i] = true, true
				delete(last, id)
				continue
			}
		}
		last[id] = i
	}
	if len(pairs) == 0 {
		return nil
	}
	// The newest native time outside the candidate pairs, and the newest a
	// candidate pair carries in either entry. A candidate goes when an entry
	// that stays is at least as new: one outside the candidates, or the
	// newest candidate, which then stays.
	carried := func(pair pair) (time.Time, bool) {
		at, known := ledgerNoted(entries[pair.added])
		if other, noted := ledgerNoted(entries[pair.removed]); noted && (!known || other.After(at)) {
			at, known = other, true
		}
		return at, known
	}
	var kept, newest time.Time
	keptKnown, newestKnown := false, false
	for i, entry := range entries {
		if entry.Source != "native" || paired[i] {
			continue
		}
		if at, noted := ledgerNoted(entry); noted && (!keptKnown || at.After(kept)) {
			kept, keptKnown = at, true
		}
	}
	for _, pair := range pairs {
		if at, noted := carried(pair); noted && (!newestKnown || at.After(newest)) {
			newest, newestKnown = at, true
		}
	}
	brief := make([]bool, len(entries))
	found := false
	for _, pair := range pairs {
		at, _ := carried(pair)
		if (keptKnown && !at.After(kept)) || (newestKnown && at.Before(newest)) {
			brief[pair.added], brief[pair.removed], found = true, true, true
		}
	}
	if !found {
		return nil
	}
	return brief
}

func (l *Ledger) renote() {
	clear(l.observed)
	for _, entry := range l.entries {
		l.note(entry)
	}
}

func (l *Ledger) newest(source string) *time.Time {
	if at, known := l.observed[source]; known {
		return &at
	}
	return nil
}

func (l *Ledger) dropped() uint64 {
	return l.base + l.trimmed + l.rejected + l.discarded.Load()
}

// flag marks a source whose reducer entries were dropped: it moves behind a
// barrier so a new baseline follows, and the next write starts with its
// ledger-backpressure marker. The caller holds mu.
func (l *Ledger) flag(source string, at time.Time) {
	l.reducer.Barrier(source)
	if _, flagged := l.pressure[source]; !flagged {
		l.pressure[source] = ledgerPressure{at: at, boot: l.verified}
	}
}

// stage gives entries their sequences and lines. Sequences are assigned here,
// at append, so a dropped batch leaves no hole. An entry outside the schema or
// the line limit is never written and counts as dropped. A reducer entry
// refused this way raises the flag of backpressure for its source, dated at,
// and wakes the writer for the marker. Entries already queued behind a refused
// one are written as they are, and a refusal in the final write of Close is
// recorded by dropped alone; the next open's restart markers cover that gap.
func (l *Ledger) stage(entries []HistoryEntry, at time.Time) ([]HistoryEntry, [][]byte) {
	records := make([]HistoryEntry, 0, len(entries))
	lines := make([][]byte, 0, len(entries))
	refused := make(map[string]bool)
	for _, entry := range entries {
		entry.Sequence = l.next
		if l.withhold && entry.Kind != HistoryKindMarker {
			entry.Label = historyLabelWithheld
		}
		line, err := json.Marshal(entry)
		if err != nil || entry.Validate() != nil || len(line)+1 > state.LedgerLineLimit {
			l.rejected++
			if entry.Kind != HistoryKindMarker {
				refused[entry.Source] = true
			}
			continue
		}
		l.next++
		records = append(records, entry)
		lines = append(lines, line)
	}
	if len(refused) > 0 {
		l.mu.Lock()
		for _, source := range historySourceOrder {
			if refused[source] {
				l.flag(source, at)
			}
		}
		l.mu.Unlock()
		select {
		case l.wake <- struct{}{}:
		default:
		}
	}
	return records, lines
}

// commit adds staged entries to the retained content. This is the append-time
// check: when the addition would pass 110 percent of a cap, or the caller
// asks for it, the content is compacted with the entries inside the new file,
// so the file never grows past its trigger; otherwise the lines are appended
// and synced. The caller publishes afterwards.
func (l *Ledger) commit(added []HistoryEntry, lines [][]byte, compact bool) error {
	size := 0
	for _, line := range lines {
		size += len(line) + 1
	}
	over := len(l.entries)+len(added) > ledgerTrigger(HistoryEntryCap) || l.bytes+size > ledgerTrigger(HistoryByteCap)
	if !compact && !over {
		if l.file != nil && len(lines) > 0 {
			if err := l.file.Append(lines); err != nil {
				return err
			}
			if err := l.file.Sync(); err != nil {
				return err
			}
		}
		for i, entry := range added {
			l.entries = append(l.entries, entry)
			l.meta = append(l.meta, ledgerMeta{size: len(lines[i]) + 1})
			l.note(entry)
		}
		l.bytes += size
		return nil
	}
	entries := make([]HistoryEntry, 0, len(l.entries)+len(added))
	entries = append(append(entries, l.entries...), added...)
	meta := make([]ledgerMeta, 0, len(entries))
	meta = append(meta, l.meta...)
	for _, line := range lines {
		meta = append(meta, ledgerMeta{size: len(line) + 1})
	}
	cut := 0
	if over {
		for total := l.bytes + size; cut < len(entries) && (len(entries)-cut > ledgerTarget(HistoryEntryCap) || total > ledgerTarget(HistoryByteCap)); cut++ {
			total -= meta[cut].size
		}
	}
	// The removal is counted at the compaction that performs it.
	l.trimmed += uint64(cut)
	existing := len(l.entries)
	keptExisting := max(0, existing-cut)
	addedOffset := max(0, cut-existing)
	return l.rewrite(entries[cut:], meta[cut:], keptExisting, lines[addedOffset:])
}

// rewrite replaces the retained content with the given entries, which the
// caller owns. On disk that is one compaction: the header with the current
// rules, sequence floor and dropped count, then every kept line, written to
// the temp file and renamed over the ledger. Pre-encoded lines for entries at
// or after preencodedFrom are reused without marshaling them again.
func (l *Ledger) rewrite(entries []HistoryEntry, meta []ledgerMeta, preencodedFrom int, preencoded [][]byte) error {
	header := l.header
	header.Format, header.Rules = HistoryFormat, HistoryRules
	header.SequenceFloor, header.Dropped = l.next-1, l.dropped()
	if l.file != nil {
		first, err := header.encode()
		if err != nil {
			return err
		}
		content := make([]byte, 0, len(first)+l.bytes+len(entries))
		content = append(content, first...)
		for i := range entries {
			var line []byte
			if i >= preencodedFrom && i-preencodedFrom < len(preencoded) && preencoded[i-preencodedFrom] != nil {
				line = preencoded[i-preencodedFrom]
			} else {
				var err error
				line, err = json.Marshal(entries[i])
				if err != nil {
					return state.ErrLedgerWriteFailed
				}
			}
			meta[i].size = len(line) + 1
			content = append(append(content, line...), '\n')
		}
		if err := l.file.Replace(content); err != nil {
			return err
		}
	}
	l.header, l.entries, l.meta, l.bytes = header, entries, meta, 0
	for _, row := range meta {
		l.bytes += row.size
	}
	l.renote()
	return nil
}

// publish replaces the served view. Age is relative, never wall-clock: the
// cutoff lies seven days before the recordedAt of the entry with the highest
// sequence. Entries behind it leave the view at once and stay in the file,
// so a corrected clock brings them back; entries dated in the future stay.
func (l *Ledger) publish(now Instant) {
	count := len(l.entries)
	view := &ledgerView{ledgerID: l.header.LedgerID, sequence: l.next - 1, dropped: l.dropped(), entries: l.entries[:count:count]}
	if count > 0 {
		cutoff := l.entries[count-1].RecordedAt.Add(-historyAgeLimit)
		excluded, prefix := 0, true
		for i := range l.entries {
			behind := l.entries[i].RecordedAt.Before(cutoff)
			if behind && !l.meta[i].behind {
				l.meta[i].since = now.Monotonic
			}
			l.meta[i].behind = behind
			if behind {
				prefix = prefix && i == excluded
				excluded++
			}
		}
		// The writer only ever appends behind a published slice, so the
		// common view shares the retained array.
		if prefix {
			view.entries = l.entries[excluded:count:count]
		} else {
			view.entries = make([]HistoryEntry, 0, count-excluded)
			for i := range l.entries {
				if !l.meta[i].behind {
					view.entries = append(view.entries, l.entries[i])
				}
			}
		}
	}
	l.view.Store(view)
}

// prune is the hourly compaction. It removes an entry no sooner than one hour
// of running time after the entry first fell behind the age cutoff, and it
// forgets brief listener pairs. Neither removal is counted as dropped.
func (l *Ledger) prune(now Instant) {
	brief := ledgerBrief(l.entries)
	due := func(i int) bool {
		row := l.meta[i]
		return (row.behind && now.Monotonic-row.since >= historyAgeDelay) || (brief != nil && brief[i])
	}
	removed := 0
	for i := range l.meta {
		if due(i) {
			removed++
		}
	}
	if removed == 0 {
		return
	}
	entries := make([]HistoryEntry, 0, len(l.entries)-removed)
	meta := make([]ledgerMeta, 0, len(l.entries)-removed)
	for i, row := range l.meta {
		if !due(i) {
			entries, meta = append(entries, l.entries[i]), append(meta, row)
		}
	}
	if l.rewrite(entries, meta, len(entries), nil) != nil {
		l.fail()
		return
	}
	l.publish(now)
}

// Recording reports whether the ledger accepts publications.
func (l *Ledger) Recording() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return !l.closed
}

// Observe is the Store's history observer. It runs under the Store lock, in
// publication order, with the events of one publication in Store order, and
// neither blocks nor does I/O: the reducer's entries go to the queue. The
// Store leaves out a source whose tuple repeats, for which the reducer would
// write nothing, so an idle Store does not call at all; a churn window of
// such a source is closed by the running-time timer. Boot markers follow the
// reducer entries of the publication that verified the boot ID.
func (l *Ledger) Observe(events []HistoryEvent) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return
	}
	now := l.clock.Now()
	var batch []HistoryEntry
	verified := false
	for i := range events {
		event := &events[i]
		if _, known := historySourceNames[event.Source]; !known {
			continue
		}
		batch = l.expire(batch, event.Source, now)
		result := l.reducer.Observe(*event)
		if result.Discarded > 0 {
			l.discarded.Add(uint64(result.Discarded))
		}
		batch = l.limit(batch, event, result, now)
		if boot := event.Records.VerifiedBootID; event.Source == "native" && l.verified == nil && boot != nil && *boot != "" && historyBounded(*boot) {
			l.verified, verified = model.Pointer(*boot), true
		}
	}
	if verified {
		// Only a differing recorded value is a boot change. The restart
		// markers of this open already moved every source behind a barrier.
		reason := HistoryReasonBootRecorded
		if l.recorded != nil && *l.recorded != *l.verified {
			reason = HistoryReasonBootChanged
		}
		for _, source := range historySourceOrder {
			batch = append(batch, l.marker(source, reason, now.Wall, nil, l.verified))
		}
		l.recorded = l.verified
	}
	l.enqueue(batch, now)
}

// expire ends a churn window whose hour of running time has passed. A source
// in the churn state gets its closing marker, which therefore precedes every
// reducer entry of a later publication.
func (l *Ledger) expire(batch []HistoryEntry, source string, now Instant) []HistoryEntry {
	churn := l.churn[source]
	if churn == nil || !churn.anchored || now.Monotonic-churn.start < historyChurnWindow {
		return batch
	}
	if churn.active {
		marker := l.marker(source, HistoryReasonCoverageChurn, now.Wall, churn.previous, l.verified)
		marker.Count = model.Pointer(churn.suppressed)
		batch = append(batch, marker)
	}
	*churn = ledgerChurn{}
	return batch
}

// limit applies the coverage-churn bound to the entries of one observation:
// at most twenty reducer source-coverage entries per source and window. The
// observation that would write the twenty-first enters the churn state, which
// writes nothing but the opening marker and keeps the source behind a barrier.
func (l *Ledger) limit(batch []HistoryEntry, event *HistoryEvent, result HistoryResult, now Instant) []HistoryEntry {
	churn := l.churn[event.Source]
	if churn == nil {
		churn = &ledgerChurn{}
		l.churn[event.Source] = churn
	}
	if churn.active {
		for _, entry := range result.Entries {
			if entry.Kind == HistoryKindCoverageChanged {
				churn.suppressed++
			}
		}
		l.reducer.Barrier(event.Source)
		return batch
	}
	entering, counted := -1, churn.count
	for i, entry := range result.Entries {
		if entry.Domain != HistoryDomainSourceCoverage {
			continue
		}
		if counted == historyChurnLimit {
			entering = i
			break
		}
		counted++
	}
	if counted > 0 && !churn.anchored {
		churn.anchored, churn.start = true, now.Monotonic
	}
	churn.count = counted
	if entering < 0 {
		return append(batch, result.Entries...)
	}
	for i, entry := range result.Entries {
		coverage := entry.Domain == HistoryDomainSourceCoverage
		switch {
		case coverage && i < entering:
			batch = append(batch, entry)
		case !coverage || entry.Kind == HistoryKindCoverageChanged:
			churn.suppressed++
		}
	}
	churn.active = true
	if observed := event.State.ObservationTime; observed != nil && historyValidTime(*observed) {
		churn.previous = historyTime(observed)
	}
	l.reducer.Barrier(event.Source)
	return append(batch, l.marker(event.Source, HistoryReasonCoverageChurn, now.Wall, churn.previous, l.verified))
}

// enqueue hands a batch to the writer. A full queue is backpressure: the
// pending reducer entries, queued and new, are dropped and counted, each
// affected source moves behind a barrier so a new baseline follows, and a
// writer-side flag makes the next write start with one ledger-backpressure
// marker per affected source. Markers stay queued; they are few.
func (l *Ledger) enqueue(batch []HistoryEntry, now Instant) {
	if len(batch) == 0 {
		return
	}
	if len(l.queue)+len(batch) <= historyQueueLimit {
		l.queue = append(l.queue, batch...)
	} else {
		kept := make([]HistoryEntry, 0, len(historySourceOrder))
		affected := make(map[string]bool)
		dropped := 0
		for _, pending := range [][]HistoryEntry{l.queue, batch} {
			for _, entry := range pending {
				if entry.Kind == HistoryKindMarker && len(kept) < historyQueueLimit {
					kept = append(kept, entry)
					continue
				}
				dropped++
				affected[entry.Source] = true
			}
		}
		l.queue = kept
		l.discarded.Add(uint64(dropped))
		for _, source := range historySourceOrder {
			if affected[source] {
				l.flag(source, now.Wall)
			}
		}
	}
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// write takes the batch queued since the last write, appends and syncs it,
// and only then publishes it.
func (l *Ledger) write() {
	now := l.clock.Now()
	l.mu.Lock()
	queue := l.queue
	l.queue = nil
	// The observer keeps writing its map, so the writer takes a flagged one whole.
	var pressure map[string]ledgerPressure
	if len(l.pressure) > 0 {
		pressure, l.pressure = l.pressure, make(map[string]ledgerPressure)
	}
	l.mu.Unlock()
	l.written = now.Monotonic
	if len(queue) == 0 && len(pressure) == 0 {
		return
	}
	pending := make([]HistoryEntry, 0, len(pressure)+len(queue))
	for _, source := range historySourceOrder {
		if flag, flagged := pressure[source]; flagged {
			pending = append(pending, l.marker(source, HistoryReasonLedgerBackpressure, flag.at, l.newest(source), flag.boot))
		}
	}
	records, lines := l.stage(append(pending, queue...), now.Wall)
	if l.commit(records, lines, false) != nil {
		l.fail()
		return
	}
	l.publish(now)
}

// maintain is the running-time timer: it closes churn windows that ended
// without a publication and, once an hour of running time, runs the age
// compaction.
func (l *Ledger) maintain() {
	now := l.clock.Now()
	l.mu.Lock()
	if !l.closed {
		var batch []HistoryEntry
		for _, source := range historySourceOrder {
			batch = l.expire(batch, source, now)
		}
		l.enqueue(batch, now)
	}
	l.mu.Unlock()
	if now.Monotonic-l.aged >= historyAgeDelay {
		l.aged = now.Monotonic
		l.prune(now)
	}
}

// fail closes the ledger after a write failure. History becomes unavailable
// with reason write-failed and serving continues.
func (l *Ledger) fail() {
	l.mu.Lock()
	l.closed, l.queue = true, nil
	l.mu.Unlock()
	l.release()
	l.entries, l.meta, l.bytes, l.failed = nil, nil, 0, true
	l.view.Store(&ledgerView{reason: HistoryWriteFailed})
}

// finish is the clean shutdown after the last flush: the header is rewritten
// in place with the sequence floor and the dropped count, and the file closes.
func (l *Ledger) finish() {
	if l.failed || l.file == nil {
		return
	}
	header := l.header
	header.SequenceFloor, header.Dropped = l.next-1, l.dropped()
	line, err := header.encode()
	if err == nil {
		err = l.file.WriteHeader(line)
	}
	closeErr := l.file.Close()
	l.file = nil
	if err != nil || closeErr != nil {
		l.view.Store(&ledgerView{reason: HistoryWriteFailed})
	}
}

func (l *Ledger) run() {
	defer close(l.done)
	ticker := time.NewTicker(historyMaintenance)
	defer ticker.Stop()
	var timer *time.Timer
	var due <-chan time.Time
	stop := func() {
		if timer != nil {
			timer.Stop()
			timer, due = nil, nil
		}
	}
	defer stop()
	for !l.failed {
		select {
		case <-l.wake:
			if due != nil {
				continue
			}
			// Batches are written and synced at most once per interval.
			wait := min(l.interval, l.interval-(l.clock.Now().Monotonic-l.written))
			if wait <= 0 {
				l.write()
				continue
			}
			timer = time.NewTimer(wait)
			due = timer.C
		case <-due:
			stop()
			l.write()
		case <-ticker.C:
			l.maintain()
		case request := <-l.requests:
			switch request.kind {
			case ledgerFlush:
				stop()
				l.write()
			case ledgerMaintain:
				l.maintain()
			case ledgerClose:
				l.write()
				l.finish()
				close(request.done)
				return
			case ledgerAbandon:
				l.release()
				close(request.done)
				return
			}
			close(request.done)
		}
	}
}

func (l *Ledger) request(kind ledgerRequestKind) {
	if !l.running {
		return
	}
	request := ledgerRequest{kind: kind, done: make(chan struct{})}
	select {
	case l.requests <- request:
		<-request.done
	case <-l.done:
	}
}

// Flush writes and publishes what is queued without waiting for the batch
// interval, and returns when that is done.
func (l *Ledger) Flush() { l.request(ledgerFlush) }

// Close flushes the queue, rewrites the header and closes the file. The
// caller releases the instance lock only afterwards. Later publications are
// ignored.
func (l *Ledger) Close() {
	l.closeOnce.Do(func() {
		l.mu.Lock()
		closed := l.closed
		l.closed = true
		l.mu.Unlock()
		if !closed {
			l.request(ledgerClose)
		}
	})
}

// abandon stops the writer the way a killed process stops: nothing queued is
// written and the header keeps its last written values. Tests use it.
func (l *Ledger) abandon() {
	l.closeOnce.Do(func() {
		l.mu.Lock()
		l.closed = true
		l.mu.Unlock()
		l.request(ledgerAbandon)
	})
}

// History serves the view. It reads memory only.
func (l *Ledger) History(after *uint64) HistoryPage {
	view := l.view.Load()
	page := HistoryPage{HostID: l.hostID, Mode: l.mode, Entries: []HistoryEntry{}}
	if view.reason != "" {
		page.Reason = model.Pointer(view.reason)
		return page
	}
	rows := view.entries
	page.Available, page.LedgerID = true, model.Pointer(view.ledgerID)
	page.Sequence, page.Dropped, page.EntryCount = view.sequence, view.dropped, len(rows)
	if len(rows) == 0 {
		return page
	}
	page.RetainedFrom = model.Pointer(rows[0].Sequence)
	if after == nil {
		rows = rows[max(0, len(rows)-HistoryPageLimit):]
	} else {
		start := sort.Search(len(rows), func(i int) bool { return rows[i].Sequence > *after })
		rows = rows[start:min(len(rows), start+HistoryPageLimit)]
	}
	page.Entries = make([]HistoryEntry, len(rows))
	for i := range rows {
		page.Entries[i] = rows[i].clone()
	}
	return page
}
