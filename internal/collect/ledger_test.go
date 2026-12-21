package collect

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/state"
)

// Ledger tests drive the Store's public surface with a fake clock and
// synthetic records, in temporary directories only. A long batch interval
// keeps the writer from writing on its own, so every write is a Flush; the
// one test of the interval itself sets a short one.

const ledgerHost = "synthetic-host"

// ledgerDirectory is an empty private directory for a persisted ledger.
func ledgerDirectory(t *testing.T) string {
	t.Helper()
	if !state.LedgerPersistent() {
		t.Skip("the ledger persists on darwin only")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "private")
	if err = os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// ledgerProcess is one collector process: a ledger and the Store feeding it.
type ledgerProcess struct {
	ledger *Ledger
	store  *Store
}

func startLedger(t *testing.T, dir string, clock *testClock, instance string, change ...func(*LedgerConfig)) *ledgerProcess {
	t.Helper()
	config := LedgerConfig{Directory: dir, HostID: ledgerHost, Instance: instance, Mode: "live", Clock: clock, interval: time.Hour}
	for _, apply := range change {
		apply(&config)
	}
	ledger := OpenLedger(config)
	t.Cleanup(ledger.Close)
	specs := []SourceSpec{}
	for _, id := range HistorySourceIDs() {
		specs = append(specs, SourceSpec{ID: id, Interval: 30 * time.Second, Coverage: "synthetic-scope"})
	}
	store := NewStore(model.Host{ID: config.HostID}, config.Mode, instance, specs, clock.Now().Wall, nil)
	if ledger.Recording() {
		store.SetHistoryObserver(ledger.Observe)
	}
	return &ledgerProcess{ledger: ledger, store: store}
}

// apply publishes an accepted complete observation.
func (p *ledgerProcess) apply(id string, at time.Time, result Result) {
	result.Availability, result.Complete, result.ObservedAt = model.OK, true, at
	p.store.Apply(id, result, at, 0)
}

// page writes what is queued and returns the newest page.
func (p *ledgerProcess) page() HistoryPage {
	p.ledger.Flush()
	return p.ledger.History(nil)
}

// since writes what is queued and returns the entries behind a cursor.
func (p *ledgerProcess) since(sequence uint64) []HistoryEntry {
	p.ledger.Flush()
	return p.ledger.History(&sequence).Entries
}

func ledgerClock(at time.Time) *testClock { return &testClock{instant: Instant{Wall: at}} }

func ledgerShape(entries []HistoryEntry) []string {
	shape := []string{}
	for _, entry := range entries {
		text := entry.Source + " " + string(entry.Kind)
		if entry.Reason != nil {
			text += ":" + string(*entry.Reason)
		}
		shape = append(shape, text)
	}
	return shape
}

func ledgerSequences(entries []HistoryEntry) []uint64 {
	sequences := []uint64{}
	for _, entry := range entries {
		sequences = append(sequences, entry.Sequence)
	}
	return sequences
}

// ledgerMarkers is the shape of one marker per history source.
func ledgerMarkers(reason HistoryReason) []string {
	shape := []string{}
	for _, id := range HistorySourceIDs() {
		shape = append(shape, id+" marker:"+string(reason))
	}
	return shape
}

func expectLedger(t *testing.T, step string, entries []HistoryEntry, want ...string) {
	t.Helper()
	if got := ledgerShape(entries); !slices.Equal(got, want) {
		t.Fatalf("%s:\n got %v\nwant %v", step, got, want)
	}
}

func expectSequences(t *testing.T, step string, entries []HistoryEntry, want ...uint64) {
	t.Helper()
	if got := ledgerSequences(entries); !slices.Equal(got, want) {
		t.Fatalf("%s: sequences %v, want %v", step, got, want)
	}
}

func ledgerRange(first, last uint64) []uint64 {
	sequences := []uint64{}
	for sequence := first; sequence <= last; sequence++ {
		sequences = append(sequences, sequence)
	}
	return sequences
}

func expectUnavailable(t *testing.T, ledger *Ledger, reason HistoryUnavailableReason) {
	t.Helper()
	page := ledger.History(nil)
	if page.Available || page.Reason == nil || *page.Reason != reason || page.LedgerID != nil || page.Sequence != 0 || page.RetainedFrom != nil || page.Dropped != 0 ||
		page.EntryCount != 0 || page.Entries == nil || len(page.Entries) != 0 || page.HostID == "" || page.Mode == "" || ledger.Recording() {
		t.Fatalf("want an unavailable history with reason %s, got %+v", reason, page)
	}
}

// ledgerFile reads the persisted bytes: the header and the entry lines.
func ledgerFile(t *testing.T, dir string) (ledgerHeader, []string, []byte) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, state.LedgerName))
	if err != nil || len(data) < state.LedgerHeaderSize {
		t.Fatal("the ledger file has no header", err)
	}
	var header ledgerHeader
	text := strings.TrimRight(string(data[:state.LedgerHeaderSize-1]), " ")
	if data[state.LedgerHeaderSize-1] != '\n' || json.Unmarshal([]byte(text), &header) != nil {
		t.Fatalf("the header is not one padded line: %q", text)
	}
	lines := []string{}
	if body := string(data[state.LedgerHeaderSize:]); body != "" {
		if !strings.HasSuffix(body, "\n") {
			t.Fatal("the ledger file ends inside a line")
		}
		lines = strings.Split(strings.TrimSuffix(body, "\n"), "\n")
	}
	return header, lines, data
}

// ledgerEditHeader replaces text inside the padded header line.
func ledgerEditHeader(t *testing.T, dir, old, replacement string) {
	t.Helper()
	name := filepath.Join(dir, state.LedgerName)
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.TrimRight(string(data[:state.LedgerHeaderSize-1]), " ")
	if !strings.Contains(text, old) {
		t.Fatalf("the header does not hold %s: %s", old, text)
	}
	text = strings.Replace(text, old, replacement, 1)
	copy(data, text+strings.Repeat(" ", state.LedgerHeaderSize-1-len(text))+"\n")
	if err = os.WriteFile(name, data, 0600); err != nil {
		t.Fatal(err)
	}
}

// ledgerEditLines rewrites the entry lines behind an unchanged header.
func ledgerEditLines(t *testing.T, dir string, change func([]string) []string) {
	t.Helper()
	_, lines, data := ledgerFile(t, dir)
	body := strings.Join(change(lines), "\n") + "\n"
	if err := os.WriteFile(filepath.Join(dir, state.LedgerName), append(data[:state.LedgerHeaderSize:state.LedgerHeaderSize], body...), 0600); err != nil {
		t.Fatal(err)
	}
}

func ledgerNative(ports ...int) Result {
	process := model.Process{ID: historyTestID("1"), SourceID: "native", IdentityAuthoritative: true, DisplayLabel: model.Pointer("/fixture/private-tools/worker"), CWD: model.Pointer("/fixture/private-directory")}
	result := Result{Processes: []model.Process{process}}
	for _, port := range ports {
		result.Listeners = append(result.Listeners, model.Listener{ID: fmt.Sprintf("%064x", port), SourceID: "native", ProcessID: model.Pointer(process.ID), Protocol: "tcp", Family: "IPv4", Address: "127.0.0.1", Port: port})
	}
	return result
}

func ledgerExposure(funnel bool) Result {
	return Result{Exposures: []model.Exposure{{ID: historyTestID("4"), SourceID: "tailscale", Host: "fixture.example", Port: 8443, ListenerMode: "https", Target: "http://private-target.invalid/full", Funnel: model.Pointer(funnel)}}}
}

// ledgerSeed leaves a cleanly closed ledger of seven entries: the restart
// markers, a DDEV coverage change and baseline, and one resource change.
func ledgerSeed(t *testing.T) (string, string) {
	t.Helper()
	dir := ledgerDirectory(t)
	first := startLedger(t, dir, ledgerClock(historyStart), "instance-1")
	first.apply("ddev", historyAt(1000), historyProjects(1, "paused"))
	first.apply("ddev", historyAt(2000), historyProjects(1, "running"))
	page := first.page()
	expectLedger(t, "seed", page.Entries, append(ledgerMarkers(HistoryReasonCollectorRestarted), "ddev coverage-changed", "ddev baseline-established", "ddev state-changed")...)
	first.ledger.Close()
	return dir, *page.LedgerID
}

func TestLedgerRecordsPublicationsAndPersistsOnlyBoundedFields(t *testing.T) {
	dir := ledgerDirectory(t)
	clock := ledgerClock(historyStart)
	first := startLedger(t, dir, clock, "instance-1")
	page := first.ledger.History(nil)
	if !page.Available || page.Reason != nil || page.LedgerID == nil || !ledgerIDValid(*page.LedgerID) || page.HostID != ledgerHost || page.Mode != "live" ||
		page.Sequence != 4 || page.RetainedFrom == nil || *page.RetainedFrom != 1 || page.Dropped != 0 || page.EntryCount != 4 {
		t.Fatalf("envelope after open: %+v", page)
	}
	expectLedger(t, "open", page.Entries, ledgerMarkers(HistoryReasonCollectorRestarted)...)
	for _, marker := range page.Entries {
		if *marker.CollectorInstance != "instance-1" || marker.BootID != nil || marker.ObservedAt != nil || marker.PreviousObservedAt != nil || marker.Count != nil ||
			!marker.RecordedAt.Equal(historyStart) || marker.Label != "" || marker.EntityID != nil {
			t.Fatal("restart marker", marker)
		}
	}
	// The restart markers are on disk before any reducer entry exists.
	header, lines, _ := ledgerFile(t, dir)
	if len(lines) != 4 || header.Format != HistoryFormat || header.Rules != HistoryRules || header.HostID != ledgerHost || header.LedgerID != *page.LedgerID ||
		!header.CreatedAt.Equal(historyStart) || header.SequenceFloor != 4 || header.Dropped != 0 {
		t.Fatalf("file after open: %d lines, header %+v", len(lines), header)
	}

	first.apply("native", historyAt(1000), ledgerNative(4317))
	first.apply("tailscale", historyAt(2000), ledgerExposure(false))
	first.apply("ddev", historyAt(3000), historyProjects(1, "paused"))
	first.apply("ddev", historyAt(4000), historyProjects(1, "running"))
	first.apply("native", historyAt(5000), ledgerNative(4317, 4318))
	first.apply("tailscale", historyAt(6000), ledgerExposure(true))
	if first.ledger.History(nil).EntryCount != 4 {
		t.Fatal("entries were served before their batch was written")
	}
	page = first.page()
	want := append(ledgerMarkers(HistoryReasonCollectorRestarted), "native coverage-changed", "native baseline-established", "tailscale coverage-changed", "tailscale baseline-established",
		"ddev coverage-changed", "ddev baseline-established", "ddev state-changed", "native observed-added", "tailscale state-changed")
	expectLedger(t, "first process", page.Entries, want...)
	expectSequences(t, "first process", page.Entries, ledgerRange(1, 13)...)
	if page.Sequence != 13 || page.EntryCount != 13 || page.Dropped != 0 || *page.RetainedFrom != 1 {
		t.Fatalf("envelope: %+v", page)
	}
	for _, entry := range page.Entries {
		if err := entry.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	if added := page.Entries[11]; page.Entries[10].Label != "project-0" || added.Label != "worker (port 4318)" || !added.RecordedAt.Equal(historyAt(5000)) ||
		!added.ObservedAt.Equal(historyAt(5000)) || !added.PreviousObservedAt.Equal(historyAt(1000)) || added.After.Listener.Port != 4318 || added.Before != nil {
		t.Fatal("resource entries", page.Entries[10], added)
	}

	// Pages are detached: changing one does not reach the view.
	*page.Entries[11].EntityID, page.Entries[11].After.Listener.Port, *page.Entries[12].After.Route.Funnel = "mutated", 1, false
	if again := first.ledger.History(nil); *again.Entries[11].EntityID != fmt.Sprintf("%064x", 4318) || again.Entries[11].After.Listener.Port != 4318 || !*again.Entries[12].After.Route.Funnel {
		t.Fatal("a page aliases the view")
	}
	page = first.ledger.History(nil)

	// Persisted bytes hold labels and projections only: no directory, no URL,
	// no target. No field of this ledger contains a slash at all.
	_, lines, data := ledgerFile(t, dir)
	if len(lines) != 13 {
		t.Fatalf("%d persisted lines", len(lines))
	}
	for _, secret := range []string{"/", "private", "target", "invalid"} {
		if bytes.Contains(data, []byte(secret)) {
			t.Fatalf("persisted bytes contain %q", secret)
		}
	}
	if info, err := os.Lstat(filepath.Join(dir, state.LedgerName)); err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		t.Fatal("the ledger is not a private regular file")
	}
	if _, err := os.Lstat(filepath.Join(dir, state.LedgerTempName)); !os.IsNotExist(err) {
		t.Fatal("a temp file was left behind")
	}
	first.ledger.Close()

	// A later process reads the same entries and dates its markers from them.
	clock.set(Instant{Wall: historyStart.Add(time.Hour)})
	second := startLedger(t, dir, clock, "instance-2")
	reread := second.page()
	expectLedger(t, "second process", reread.Entries, append(want, ledgerMarkers(HistoryReasonCollectorRestarted)...)...)
	expectSequences(t, "second process", reread.Entries, ledgerRange(1, 17)...)
	before, _ := json.Marshal(page.Entries)
	after, _ := json.Marshal(reread.Entries[:13])
	if !bytes.Equal(before, after) || *reread.LedgerID != *page.LedgerID {
		t.Fatal("the entries changed on their way through the file")
	}
	for i, previous := range []*time.Time{model.Pointer(historyAt(5000)), model.Pointer(historyAt(6000)), model.Pointer(historyAt(4000)), nil} {
		marker := reread.Entries[13+i]
		if !historySameTime(marker.PreviousObservedAt, previous) || *marker.CollectorInstance != "instance-2" || !marker.RecordedAt.Equal(historyStart.Add(time.Hour)) {
			t.Fatal("restart marker of the second process", marker)
		}
	}
}

func TestLedgerBootVerification(t *testing.T) {
	dir := ledgerDirectory(t)
	clock := ledgerClock(historyStart)
	// run starts a process an hour after the previous one and returns what a
	// native result with the given verified boot ID adds.
	hour := 0
	run := func(instance string, boot *string) (*ledgerProcess, []HistoryEntry) {
		at := historyStart.Add(time.Duration(hour) * time.Hour)
		hour++
		clock.set(Instant{Wall: at})
		process := startLedger(t, dir, clock, instance)
		opened := process.ledger.History(nil)
		for _, marker := range opened.Entries[len(opened.Entries)-4:] {
			if marker.BootID != nil || *marker.Reason != HistoryReasonCollectorRestarted {
				t.Fatal("a restart marker claims a boot ID before verification", marker)
			}
		}
		process.apply("native", at.Add(time.Second), Result{VerifiedBootID: boot})
		return process, process.since(opened.Sequence)
	}
	expectBoot := func(step string, entries []HistoryEntry, reason HistoryReason, instance, boot string) {
		t.Helper()
		expectLedger(t, step, entries, append([]string{"native coverage-changed", "native baseline-established"}, ledgerMarkers(reason)...)...)
		for _, marker := range entries[2:] {
			if *marker.BootID != boot || *marker.CollectorInstance != instance || marker.ObservedAt != nil || marker.PreviousObservedAt != nil || marker.Count != nil {
				t.Fatal(step, marker)
			}
		}
	}

	first, entries := run("instance-1", model.Pointer("boot-a"))
	expectBoot("no recorded value", entries, HistoryReasonBootRecorded, "instance-1", "boot-a")
	// One verification per process: a later result adds no marker, and a
	// boot change cannot occur inside one running process.
	sequence := first.ledger.History(nil).Sequence
	first.apply("native", historyAt(2000), Result{VerifiedBootID: model.Pointer("boot-a")})
	first.apply("native", historyAt(3000), Result{VerifiedBootID: model.Pointer("boot-b")})
	if later := first.since(sequence); len(later) != 0 {
		t.Fatal("a second verification wrote entries", ledgerShape(later))
	}
	first.ledger.Close()

	second, entries := run("instance-2", model.Pointer("boot-a"))
	expectBoot("equal recorded value", entries, HistoryReasonBootRecorded, "instance-2", "boot-a")
	second.ledger.Close()

	third, entries := run("instance-3", model.Pointer("boot-b"))
	expectBoot("differing recorded value", entries, HistoryReasonBootChanged, "instance-3", "boot-b")
	third.ledger.Close()

	// Verification never arrives: no boot claim at all.
	fourth, entries := run("instance-4", nil)
	expectLedger(t, "never verified", entries, "native coverage-changed", "native baseline-established")
	fourth.ledger.Close()

	fifth, entries := run("instance-5", model.Pointer("boot-b"))
	expectBoot("the recorded value outlives a process without verification", entries, HistoryReasonBootRecorded, "instance-5", "boot-b")
	if page := fifth.page(); page.Dropped != 0 {
		t.Fatal("entries were dropped", page.Dropped)
	}
}

func TestLedgerThreeRestartsCoalesceWithABootChange(t *testing.T) {
	dir := ledgerDirectory(t)
	clock := ledgerClock(historyStart)
	first := startLedger(t, dir, clock, "instance-1")
	first.apply("ddev", historyAt(1000), historyProjects(1, "paused"))
	first.apply("ddev", historyAt(2000), historyProjects(1, "running"))
	first.apply("native", historyAt(3000), Result{VerifiedBootID: model.Pointer("boot-a")})
	page := first.page()
	expectSequences(t, "first process", page.Entries, ledgerRange(1, 13)...)
	ledgerID := *page.LedgerID
	first.ledger.Close()

	// An hour later the first run is neither recent nor free of resource
	// entries: nothing is coalesced.
	restart := historyStart.Add(time.Hour)
	clock.set(Instant{Wall: restart})
	second := startLedger(t, dir, clock, "instance-2")
	page = second.page()
	expectSequences(t, "first restart", page.Entries, ledgerRange(1, 17)...)
	for i, previous := range []*time.Time{model.Pointer(historyAt(3000)), nil, model.Pointer(historyAt(2000)), nil} {
		if marker := page.Entries[13+i]; !historySameTime(marker.PreviousObservedAt, previous) || *marker.Reason != HistoryReasonCollectorRestarted {
			t.Fatal("marker of the first restart", marker)
		}
	}
	second.ledger.Close()

	// The second restart follows within ten minutes and includes a reboot.
	// It replaces the first restart's markers and inherits their times.
	reboot := restart.Add(5 * time.Minute)
	clock.set(Instant{Wall: reboot})
	third := startLedger(t, dir, clock, "instance-3")
	third.apply("native", reboot.Add(time.Second), Result{VerifiedBootID: model.Pointer("boot-b")})
	page = third.page()
	expectSequences(t, "second restart", page.Entries, append(ledgerRange(1, 13), ledgerRange(18, 27)...)...)
	expectLedger(t, "second restart", page.Entries[13:], append(append(ledgerMarkers(HistoryReasonCollectorRestarted), "native coverage-changed", "native baseline-established"), ledgerMarkers(HistoryReasonBootChanged)...)...)
	inherited := []time.Time{historyAt(3000), restart, historyAt(2000), restart}
	for i, previous := range inherited {
		if marker := page.Entries[13+i]; !marker.PreviousObservedAt.Equal(previous) || *marker.CollectorInstance != "instance-3" || !marker.RecordedAt.Equal(reboot) {
			t.Fatal("marker of the second restart", marker)
		}
	}
	third.ledger.Close()

	// The third restart removes the boot-changed markers with their run. The
	// reboot label is lost, the restart gap and its start remain, and the same
	// boot ID is recorded without a second claim.
	last := reboot.Add(4 * time.Minute)
	clock.set(Instant{Wall: last})
	fourth := startLedger(t, dir, clock, "instance-4")
	fourth.apply("native", last.Add(time.Second), Result{VerifiedBootID: model.Pointer("boot-b")})
	page = fourth.page()
	expectSequences(t, "third restart", page.Entries, append(ledgerRange(1, 13), ledgerRange(28, 37)...)...)
	expectLedger(t, "third restart", page.Entries[13:], append(append(ledgerMarkers(HistoryReasonCollectorRestarted), "native coverage-changed", "native baseline-established"), ledgerMarkers(HistoryReasonBootRecorded)...)...)
	for i, previous := range inherited {
		if marker := page.Entries[13+i]; !marker.PreviousObservedAt.Equal(previous) || *marker.CollectorInstance != "instance-4" || marker.BootID != nil {
			t.Fatal("marker of the third restart", marker)
		}
	}
	for _, marker := range page.Entries[19:] {
		if *marker.BootID != "boot-b" {
			t.Fatal("the carried boot ID", marker)
		}
	}
	if *page.LedgerID != ledgerID || page.Sequence != 37 || *page.RetainedFrom != 1 || page.EntryCount != 23 || page.Dropped != 0 {
		t.Fatalf("coalescing rotated the ledger, reused a sequence or counted a drop: %+v", page)
	}
	if _, lines, _ := ledgerFile(t, dir); len(lines) != 23 {
		t.Fatalf("%d persisted lines, want 23", len(lines))
	}
}

func TestLedgerDevReloadRestartsDoNotFillTheLedger(t *testing.T) {
	dir := ledgerDirectory(t)
	clock := ledgerClock(historyStart)
	var ledgerID string
	var highest uint64
	at := historyStart
	var process *ledgerProcess
	for restart := range 6 {
		at = historyStart.Add(time.Duration(restart) * 30 * time.Second)
		clock.set(Instant{Wall: at})
		process = startLedger(t, dir, clock, fmt.Sprintf("instance-%d", restart))
		process.apply("ddev", at.Add(time.Second), historyProjects(1, "paused"))
		page := process.page()
		expectLedger(t, "reload", page.Entries, append(ledgerMarkers(HistoryReasonCollectorRestarted), "ddev coverage-changed", "ddev baseline-established")...)
		if restart == 0 {
			ledgerID = *page.LedgerID
		}
		if *page.LedgerID != ledgerID || page.EntryCount != 6 || *page.RetainedFrom <= highest || page.Dropped != 0 {
			t.Fatalf("reload %d: %+v", restart, page)
		}
		highest = page.Sequence
		for _, marker := range page.Entries[:4] {
			// The first open knows no observation. Every later one carries the
			// first restart time forward as the start of the unobserved interval.
			if restart == 0 && marker.PreviousObservedAt != nil || restart > 0 && !marker.PreviousObservedAt.Equal(historyStart) {
				t.Fatalf("reload %d: marker %+v", restart, marker)
			}
		}
		if restart < 5 {
			process.ledger.Close()
		}
	}
	if _, lines, _ := ledgerFile(t, dir); len(lines) != 6 {
		t.Fatalf("six reloads left %d lines", len(lines))
	}

	// A resource entry behind the markers ends coalescing: the run stays.
	process.apply("ddev", at.Add(2*time.Second), historyProjects(1, "running"))
	process.page()
	process.ledger.Close()
	at = at.Add(30 * time.Second)
	clock.set(Instant{Wall: at})
	process = startLedger(t, dir, clock, "instance-kept")
	page := process.page()
	if page.EntryCount != 11 || !page.Entries[9].PreviousObservedAt.Equal(at.Add(-28*time.Second)) || page.Entries[8].PreviousObservedAt != nil {
		t.Fatal("a run with a resource entry was coalesced or misdated", ledgerShape(page.Entries))
	}
	process.ledger.Close()

	// Markers that are ten minutes old stay as well.
	at = at.Add(10 * time.Minute)
	clock.set(Instant{Wall: at})
	process = startLedger(t, dir, clock, "instance-late")
	if page = process.page(); page.EntryCount != 15 {
		t.Fatal("ten-minute-old markers were coalesced", ledgerShape(page.Entries))
	}
}

func TestLedgerRestartAfterABackwardClockStepDoesNotCoalesce(t *testing.T) {
	dir := ledgerDirectory(t)
	ahead := historyStart.Add(time.Hour)
	clock := ledgerClock(ahead)
	first := startLedger(t, dir, clock, "instance-1")
	ledgerID := *first.ledger.History(nil).LedgerID
	first.ledger.Close()

	// The wall clock is set back five minutes before the restart. Only restart
	// markers are retained and they are less than ten minutes away, but they
	// are dated ahead of this open: their age cannot be measured and they stay.
	back := ahead.Add(-5 * time.Minute)
	clock.set(Instant{Wall: back})
	second := startLedger(t, dir, clock, "instance-2")
	page := second.page()
	expectSequences(t, "after the step", page.Entries, ledgerRange(1, 8)...)
	expectLedger(t, "after the step", page.Entries, append(ledgerMarkers(HistoryReasonCollectorRestarted), ledgerMarkers(HistoryReasonCollectorRestarted)...)...)
	for i, marker := range page.Entries {
		instance, at := "instance-1", ahead
		if i >= 4 {
			instance, at = "instance-2", back
		}
		// Nothing is inherited either: no observation is known.
		if *marker.CollectorInstance != instance || !marker.RecordedAt.Equal(at) || marker.PreviousObservedAt != nil {
			t.Fatalf("marker %d after the step: %+v", i, marker)
		}
	}
	if *page.LedgerID != ledgerID || page.EntryCount != 8 || *page.RetainedFrom != 1 || page.Dropped != 0 {
		t.Fatalf("after the step: %+v", page)
	}
	if _, lines, _ := ledgerFile(t, dir); len(lines) != 8 {
		t.Fatalf("%d persisted lines, want 8", len(lines))
	}
	second.ledger.Close()

	// A restart on the corrected clock coalesces as usual, with the markers of
	// the process before it and no further back.
	last := back.Add(time.Minute)
	clock.set(Instant{Wall: last})
	page = startLedger(t, dir, clock, "instance-3").page()
	expectSequences(t, "restart after the step", page.Entries, 1, 2, 3, 4, 9, 10, 11, 12)
	for _, marker := range page.Entries[4:] {
		if *marker.CollectorInstance != "instance-3" || !marker.RecordedAt.Equal(last) || !marker.PreviousObservedAt.Equal(back) {
			t.Fatalf("marker of the restart after the step: %+v", marker)
		}
	}
	if *page.LedgerID != ledgerID || page.Dropped != 0 {
		t.Fatalf("restart after the step: %+v", page)
	}
}

func TestLedgerMarkersAreDurableWithTheOpenTimeCompaction(t *testing.T) {
	dir := ledgerDirectory(t)
	clock := ledgerClock(historyStart)
	persisted := func(step, instance string, sequences ...uint64) {
		t.Helper()
		header, lines, _ := ledgerFile(t, dir)
		entries := []HistoryEntry{}
		for _, line := range lines {
			var entry HistoryEntry
			if err := json.Unmarshal([]byte(line), &entry); err != nil || entry.Validate() != nil {
				t.Fatalf("%s: persisted line %s: %v", step, line, err)
			}
			if *entry.CollectorInstance != instance {
				t.Fatalf("%s: a marker of %s is on disk", step, *entry.CollectorInstance)
			}
			entries = append(entries, entry)
		}
		expectLedger(t, step, entries, ledgerMarkers(HistoryReasonCollectorRestarted)...)
		expectSequences(t, step, entries, sequences...)
		if header.SequenceFloor != sequences[3] {
			t.Fatalf("%s: sequence floor %d", step, header.SequenceFloor)
		}
		if _, err := os.Lstat(filepath.Join(dir, state.LedgerTempName)); !os.IsNotExist(err) {
			t.Fatalf("%s: the temp file outlived the compaction", step)
		}
	}
	// The creating open is a compaction: its markers are inside the renamed file.
	first := startLedger(t, dir, clock, "instance-1")
	persisted("creation", "instance-1", 1, 2, 3, 4)
	first.ledger.abandon()

	// So is a coalescing open. The process dies at once and its markers stay.
	clock.set(Instant{Wall: historyStart.Add(time.Minute)})
	second := startLedger(t, dir, clock, "instance-2")
	second.ledger.abandon()
	persisted("coalescing open after an unclean exit", "instance-2", 5, 6, 7, 8)

	clock.set(Instant{Wall: historyStart.Add(2 * time.Minute)})
	third := startLedger(t, dir, clock, "instance-3")
	page := third.ledger.History(nil)
	expectSequences(t, "third open", page.Entries, 9, 10, 11, 12)
	for _, marker := range page.Entries {
		if !marker.PreviousObservedAt.Equal(historyStart) {
			t.Fatal("the start of the unobserved interval was lost", marker)
		}
	}
}

func TestLedgerRecovery(t *testing.T) {
	later := historyStart.Add(time.Hour)
	t.Run("stale temp file", func(t *testing.T) {
		dir, ledgerID := ledgerSeed(t)
		temp := filepath.Join(dir, state.LedgerTempName)
		if err := os.WriteFile(temp, []byte("interrupted compaction"), 0600); err != nil {
			t.Fatal(err)
		}
		page := startLedger(t, dir, ledgerClock(later), "instance-2").page()
		if _, err := os.Lstat(temp); !os.IsNotExist(err) {
			t.Fatal("the stale temp file stayed")
		}
		expectSequences(t, "stale temp", page.Entries, ledgerRange(1, 11)...)
		expectLedger(t, "stale temp", page.Entries[7:], ledgerMarkers(HistoryReasonCollectorRestarted)...)
		if *page.LedgerID != ledgerID {
			t.Fatal("a stale temp file rotated the ledger")
		}
	})
	t.Run("torn final line", func(t *testing.T) {
		dir, ledgerID := ledgerSeed(t)
		name := filepath.Join(dir, state.LedgerName)
		file, err := os.OpenFile(name, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			t.Fatal(err)
		}
		file.WriteString(`{"sequence":8,"kind":"mark`)
		file.Close()
		page := startLedger(t, dir, ledgerClock(later), "instance-2").page()
		// Not a repair: plain restart markers and the same ledgerId.
		expectSequences(t, "torn line", page.Entries, ledgerRange(1, 11)...)
		expectLedger(t, "torn line", page.Entries[7:], ledgerMarkers(HistoryReasonCollectorRestarted)...)
		if *page.LedgerID != ledgerID || page.Dropped != 0 {
			t.Fatal("a torn final line was treated as a repair")
		}
		_, lines, _ := ledgerFile(t, dir)
		if len(lines) != 11 {
			t.Fatalf("%d lines after the cut", len(lines))
		}
		for _, line := range lines {
			if !json.Valid([]byte(line)) {
				t.Fatal("the torn line was not cut in place")
			}
		}
	})
	for _, row := range []struct {
		name   string
		change func([]string) []string
		kept   []uint64
	}{
		{"garbage", func(lines []string) []string { return slices.Insert(lines, 5, "not json") }, ledgerRange(1, 5)},
		{"source outside the closed set", func(lines []string) []string {
			lines[5] = strings.Replace(lines[5], `"source":"ddev"`, `"source":"launchd-runtime"`, 1)
			return lines
		}, ledgerRange(1, 5)},
		{"kind outside the closed set", func(lines []string) []string {
			lines[5] = strings.Replace(lines[5], `"kind":"baseline-established"`, `"kind":"unlisted"`, 1)
			return lines
		}, ledgerRange(1, 5)},
		{"reason outside the closed set", func(lines []string) []string {
			lines[5] = strings.Replace(lines[5], `"reason":null`, `"reason":"identity-limit"`, 1)
			return lines
		}, ledgerRange(1, 5)},
		{"unknown field", func(lines []string) []string {
			lines[5] = strings.Replace(lines[5], `{"sequence"`, `{"detectedAt":null,"sequence"`, 1)
			return lines
		}, ledgerRange(1, 5)},
		{"line beyond the limit", func(lines []string) []string { return slices.Insert(lines, 5, strings.Repeat("x", 9000)) }, ledgerRange(1, 5)},
		{"sequence regression", func(lines []string) []string {
			lines[5], lines[6] = lines[6], lines[5]
			return lines
		}, []uint64{1, 2, 3, 4, 5, 7}},
		{"terminated bad final line", func(lines []string) []string { return append(lines, "not json") }, ledgerRange(1, 7)},
	} {
		t.Run("bad line: "+row.name, func(t *testing.T) {
			dir, ledgerID := ledgerSeed(t)
			ledgerEditLines(t, dir, row.change)
			clock := ledgerClock(later)
			second := startLedger(t, dir, clock, "instance-2")
			page := second.page()
			// The readable prefix is compacted into a new file that ends with
			// this open's restart markers, and the ledgerId rotates because
			// the dropped lines may have been served.
			expectSequences(t, "repair", page.Entries, append(slices.Clone(row.kept), 8, 9, 10, 11)...)
			expectLedger(t, "repair", page.Entries[len(row.kept):], ledgerMarkers(HistoryReasonLedgerRepaired)...)
			if page.LedgerID == nil || *page.LedgerID == ledgerID || !ledgerIDValid(*page.LedgerID) || page.Dropped != 0 || page.Sequence != 11 {
				t.Fatalf("repair did not rotate the ledger: %+v", page)
			}
			header, lines, data := ledgerFile(t, dir)
			if len(lines) != len(row.kept)+4 || bytes.Contains(data, []byte("not json")) || bytes.Contains(data, []byte("xxxx")) || bytes.Contains(data, []byte("launchd-runtime")) ||
				header.LedgerID != *page.LedgerID || !header.CreatedAt.Equal(later) || header.SequenceFloor != 11 || header.Dropped != 0 {
				t.Fatalf("the repaired file: %d lines, header %+v", len(lines), header)
			}
			second.ledger.Close()

			// A restart within ten minutes keeps the repair visible and the
			// rotated ledgerId.
			clock.set(Instant{Wall: later.Add(time.Minute)})
			third := startLedger(t, dir, clock, "instance-3").page()
			expectLedger(t, "restart after repair", third.Entries[len(row.kept):], ledgerMarkers(HistoryReasonLedgerRepaired)...)
			if *third.LedgerID != *page.LedgerID || third.Entries[len(row.kept)].Sequence != 12 {
				t.Fatal("the restart after a repair", ledgerSequences(third.Entries))
			}
		})
	}
}

func TestLedgerUnusableFilesReportTheirReason(t *testing.T) {
	for _, row := range []struct {
		name   string
		reason HistoryUnavailableReason
		spoil  func(t *testing.T, dir string)
		host   string
	}{
		{"wrong mode", HistoryUnsafeFile, func(t *testing.T, dir string) {
			if err := os.Chmod(filepath.Join(dir, state.LedgerName), 0644); err != nil {
				t.Fatal(err)
			}
		}, ledgerHost},
		{"symlink", HistoryUnsafeFile, func(t *testing.T, dir string) {
			name, target := filepath.Join(dir, state.LedgerName), filepath.Join(filepath.Dir(dir), "elsewhere")
			if err := os.Rename(name, target); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, name); err != nil {
				t.Fatal(err)
			}
		}, ledgerHost},
		{"symlinked temp file", HistoryUnsafeFile, func(t *testing.T, dir string) {
			if err := os.Symlink(filepath.Join(dir, state.LedgerName), filepath.Join(dir, state.LedgerTempName)); err != nil {
				t.Fatal(err)
			}
		}, ledgerHost},
		{"foreign host", HistoryForeignHost, func(*testing.T, string) {}, "another-host"},
		{"newer rules", HistoryNewerFormat, func(t *testing.T, dir string) { ledgerEditHeader(t, dir, `"rules":1`, `"rules":2`) }, ledgerHost},
		{"newer format", HistoryNewerFormat, func(t *testing.T, dir string) { ledgerEditHeader(t, dir, `"format":1`, `"format":2`) }, ledgerHost},
		{"newer format of a foreign host", HistoryNewerFormat, func(t *testing.T, dir string) { ledgerEditHeader(t, dir, `"format":1`, `"format":2`) }, "another-host"},
		{"older format", HistoryOlderFormat, func(t *testing.T, dir string) { ledgerEditHeader(t, dir, `"format":1`, `"format":0`) }, ledgerHost},
		{"oversize", HistoryOversize, func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, state.LedgerName), make([]byte, state.LedgerSizeLimit+1), 0600); err != nil {
				t.Fatal(err)
			}
		}, ledgerHost},
		{"short header", HistoryUnreadable, func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, state.LedgerName), []byte("short"), 0600); err != nil {
				t.Fatal(err)
			}
		}, ledgerHost},
		{"header that is no JSON", HistoryUnreadable, func(t *testing.T, dir string) { ledgerEditHeader(t, dir, `{"format":1`, `{"format":1 `+"x") }, ledgerHost},
		{"header with an unknown field", HistoryUnreadable, func(t *testing.T, dir string) { ledgerEditHeader(t, dir, `{"format":1`, `{"extra":true,"format":1`) }, ledgerHost},
		{"header without its ledgerId", HistoryUnreadable, func(t *testing.T, dir string) { ledgerEditHeader(t, dir, `"ledgerId":"`, `"ledgerId":"x`) }, ledgerHost},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir, _ := ledgerSeed(t)
			row.spoil(t, dir)
			name := filepath.Join(dir, state.LedgerName)
			before, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			info, err := os.Lstat(name)
			if err != nil {
				t.Fatal(err)
			}
			temp, tempErr := os.Lstat(filepath.Join(dir, state.LedgerTempName))
			process := startLedger(t, dir, ledgerClock(historyStart.Add(time.Hour)), "instance-2", func(config *LedgerConfig) { config.HostID = row.host })
			expectUnavailable(t, process.ledger, row.reason)

			// Nothing is repaired, removed or written, and serving continues.
			process.apply("ddev", historyStart.Add(time.Hour+time.Second), historyProjects(1, "paused"))
			process.ledger.Flush()
			process.ledger.Close()
			expectUnavailable(t, process.ledger, row.reason)
			if len(process.store.Snapshot().Projects) != 1 {
				t.Fatal("an unusable ledger blocked the Store")
			}
			after, err := os.ReadFile(name)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("an unusable ledger was changed")
			}
			if again, err := os.Lstat(name); err != nil || again.Mode() != info.Mode() || again.Size() != info.Size() {
				t.Fatal("an unusable ledger was repaired")
			}
			if again, err := os.Lstat(filepath.Join(dir, state.LedgerTempName)); (err == nil) != (tempErr == nil) || (err == nil && again.Mode() != temp.Mode()) {
				t.Fatal("the temp entry was created, removed or changed")
			}
		})
	}
}

func TestLedgerRulesUpgrade(t *testing.T) {
	dir, ledgerID := ledgerSeed(t)
	ledgerEditHeader(t, dir, `"rules":1`, `"rules":0`)
	clock := ledgerClock(historyStart.Add(time.Hour))
	second := startLedger(t, dir, clock, "instance-2")
	page := second.page()
	// Older entries stay as read-only history behind a header that declares
	// the current rules.
	expectSequences(t, "upgrade", page.Entries, ledgerRange(1, 11)...)
	expectLedger(t, "upgrade", page.Entries[7:], ledgerMarkers(HistoryReasonRulesChanged)...)
	header, lines, _ := ledgerFile(t, dir)
	if *page.LedgerID != ledgerID || header.Rules != HistoryRules || header.Format != HistoryFormat || header.LedgerID != ledgerID || header.SequenceFloor != 11 ||
		!header.CreatedAt.Equal(historyStart) || len(lines) != 11 {
		t.Fatalf("the upgraded file: %d lines, header %+v", len(lines), header)
	}
	second.ledger.Close()

	// The rules change survives a restart within ten minutes.
	clock.set(Instant{Wall: historyStart.Add(time.Hour + time.Minute)})
	third := startLedger(t, dir, clock, "instance-3").page()
	expectSequences(t, "restart after the upgrade", third.Entries, append(ledgerRange(1, 7), 12, 13, 14, 15)...)
	expectLedger(t, "restart after the upgrade", third.Entries[7:], ledgerMarkers(HistoryReasonRulesChanged)...)
}

func TestLedgerHeaderAtShutdownAndDroppedAfterUncleanExit(t *testing.T) {
	dir := ledgerDirectory(t)
	clock := ledgerClock(historyStart)
	// limit writes a baseline and then one observation past the change limit.
	limit := func(process *ledgerProcess, at time.Time) {
		process.apply("ddev", at.Add(time.Second), Result{})
		process.apply("ddev", at.Add(2*time.Second), historyProjects(HistoryChangeLimit+1, "running"))
	}
	first := startLedger(t, dir, clock, "instance-1")
	limit(first, historyStart)
	page := first.page()
	expectLedger(t, "change limit", page.Entries[4:], "ddev coverage-changed", "ddev baseline-established", "ddev observation-gap:change-limit")
	if gap := page.Entries[6]; page.Dropped != HistoryChangeLimit+1 || page.Sequence != 7 || gap.Count != nil || !gap.RecordedAt.Equal(historyAt(2000)) || gap.Before != nil || gap.After != nil {
		t.Fatalf("change limit: dropped %d, sequence %d, entry %+v", page.Dropped, page.Sequence, gap)
	}
	ledgerID := *page.LedgerID
	// Appends do not touch the header: it still holds the values of creation.
	if header, lines, _ := ledgerFile(t, dir); header.Dropped != 0 || header.SequenceFloor != 4 || len(lines) != 7 {
		t.Fatalf("header before shutdown: %+v", header)
	}
	first.ledger.abandon()

	// The running count was only in memory. The sequence continues from the
	// last entry, which is ahead of the header's floor.
	clock.set(Instant{Wall: historyStart.Add(time.Hour)})
	second := startLedger(t, dir, clock, "instance-2")
	if page = second.page(); page.Dropped != 0 || page.Sequence != 11 || *page.LedgerID != ledgerID {
		t.Fatalf("after an unclean exit: %+v", page)
	}
	limit(second, historyStart.Add(time.Hour))
	if page = second.page(); page.Dropped != HistoryChangeLimit+1 || page.Sequence != 14 {
		t.Fatalf("second change limit: dropped %d, sequence %d", page.Dropped, page.Sequence)
	}
	_, _, before := ledgerFile(t, dir)
	second.ledger.Close()

	// A clean shutdown rewrites the header in place and nothing else.
	header, lines, after := ledgerFile(t, dir)
	if header.Dropped != HistoryChangeLimit+1 || header.SequenceFloor != 14 || header.LedgerID != ledgerID || !header.CreatedAt.Equal(historyStart) || len(lines) != 14 ||
		len(after) != len(before) || !bytes.Equal(after[state.LedgerHeaderSize:], before[state.LedgerHeaderSize:]) || bytes.Equal(after[:state.LedgerHeaderSize], before[:state.LedgerHeaderSize]) {
		t.Fatalf("header after a clean shutdown: %+v", header)
	}
	clock.set(Instant{Wall: historyStart.Add(2 * time.Hour)})
	third := startLedger(t, dir, clock, "instance-3")
	if page = third.page(); page.Dropped != HistoryChangeLimit+1 || page.Sequence != 18 {
		t.Fatalf("after a clean shutdown: %+v", page)
	}
}

func TestLedgerSequenceSurvivesAFullPrune(t *testing.T) {
	dir, ledgerID := ledgerSeed(t)
	// Only the header is left, as after a prune of every entry.
	if err := os.Truncate(filepath.Join(dir, state.LedgerName), state.LedgerHeaderSize); err != nil {
		t.Fatal(err)
	}
	page := startLedger(t, dir, ledgerClock(historyStart.Add(time.Hour)), "instance-2").page()
	expectSequences(t, "after a full prune", page.Entries, 8, 9, 10, 11)
	if *page.LedgerID != ledgerID || page.Sequence != 11 || *page.RetainedFrom != 8 || page.EntryCount != 4 || page.Entries[2].PreviousObservedAt != nil {
		t.Fatalf("the header did not carry the sequence: %+v", page)
	}
}

// ledgerFaultyStorage records the writer's calls, fails one kind of call on
// demand and gates syncs.
type ledgerFaultyStorage struct {
	ledgerStorage
	failing atomic.Pointer[string]
	gate    atomic.Bool
	entered chan struct{}
	release chan struct{}
	closed  atomic.Bool
	calls   atomic.Pointer[[]string]
}

func newFaultyStorage() *ledgerFaultyStorage {
	return &ledgerFaultyStorage{entered: make(chan struct{}), release: make(chan struct{})}
}

// install wraps the file the ledger opens.
func (s *ledgerFaultyStorage) install(config *LedgerConfig) {
	config.storage = func(inner ledgerStorage) ledgerStorage {
		s.ledgerStorage = inner
		return s
	}
}

// failAt makes every later append, sync, replace or header call fail before
// it reaches the file.
func (s *ledgerFaultyStorage) failAt(call string) { s.failing.Store(&call) }

func (s *ledgerFaultyStorage) recorded() []string {
	if calls := s.calls.Load(); calls != nil {
		return *calls
	}
	return nil
}

// call records a call and returns the failure set for it.
func (s *ledgerFaultyStorage) call(name string) error {
	calls := append(slices.Clone(s.recorded()), name)
	s.calls.Store(&calls)
	if failing := s.failing.Load(); failing != nil && *failing == name {
		return state.ErrLedgerWriteFailed
	}
	return nil
}

func (s *ledgerFaultyStorage) Append(lines [][]byte) error {
	if err := s.call("append"); err != nil {
		return err
	}
	return s.ledgerStorage.Append(lines)
}

func (s *ledgerFaultyStorage) Sync() error {
	if err := s.call("sync"); err != nil {
		return err
	}
	if s.gate.Load() {
		s.entered <- struct{}{}
		<-s.release
	}
	return s.ledgerStorage.Sync()
}

func (s *ledgerFaultyStorage) Replace(content []byte) error {
	if err := s.call("replace"); err != nil {
		return err
	}
	return s.ledgerStorage.Replace(content)
}

func (s *ledgerFaultyStorage) WriteHeader(header []byte) error {
	if err := s.call("header"); err != nil {
		return err
	}
	return s.ledgerStorage.WriteHeader(header)
}

func (s *ledgerFaultyStorage) Close() error {
	s.call("close")
	s.closed.Store(true)
	return s.ledgerStorage.Close()
}

func startFaultyLedger(t *testing.T, dir string, clock *testClock, change ...func(*LedgerConfig)) (*ledgerProcess, *ledgerFaultyStorage) {
	t.Helper()
	storage := newFaultyStorage()
	return startLedger(t, dir, clock, "instance-1", append(change, storage.install)...), storage
}

func TestLedgerWriteFailureClosesTheLedgerAndServingContinues(t *testing.T) {
	// A failed append leaves the batch unwritten. A failed sync leaves its line
	// in the file: it was never served, and a later open reads it as written.
	for _, row := range []struct {
		call  string
		lines int
	}{{"append", 6}, {"sync", 7}} {
		t.Run(row.call, func(t *testing.T) {
			dir := ledgerDirectory(t)
			clock := ledgerClock(historyStart)
			process, storage := startFaultyLedger(t, dir, clock)
			process.apply("ddev", historyAt(1000), historyProjects(1, "paused"))
			if page := process.page(); page.EntryCount != 6 || !process.ledger.Recording() {
				t.Fatal("the ledger did not record before the failure")
			}
			storage.failAt(row.call)
			process.apply("ddev", historyAt(2000), historyProjects(1, "running"))
			process.ledger.Flush()
			expectUnavailable(t, process.ledger, HistoryWriteFailed)
			if !storage.closed.Load() {
				t.Fatal("the failed ledger kept its file open")
			}
			// The Store keeps publishing and the ledger ignores it.
			process.apply("ddev", historyAt(3000), historyProjects(2, "running"))
			process.ledger.Flush()
			process.ledger.Close()
			if len(process.store.Snapshot().Projects) != 2 {
				t.Fatal("a write failure blocked the Store")
			}
			expectUnavailable(t, process.ledger, HistoryWriteFailed)
			if _, lines, _ := ledgerFile(t, dir); len(lines) != row.lines {
				t.Fatalf("%d lines after the failure", len(lines))
			}
			// The file is still a readable ledger and no sequence is reused.
			clock.set(Instant{Wall: historyStart.Add(time.Hour)})
			page := startLedger(t, dir, clock, "instance-2").page()
			expectSequences(t, "after the failure", page.Entries, ledgerRange(1, uint64(row.lines+4))...)
			expectLedger(t, "after the failure", page.Entries[row.lines:], ledgerMarkers(HistoryReasonCollectorRestarted)...)
		})
	}
}

func TestLedgerCompactionFailure(t *testing.T) {
	untouched := func(t *testing.T, dir string) {
		t.Helper()
		if _, err := os.Lstat(filepath.Join(dir, state.LedgerTempName)); !os.IsNotExist(err) {
			t.Fatal("the failed compaction left a temp file")
		}
	}
	t.Run("at open", func(t *testing.T) {
		dir := ledgerDirectory(t)
		clock := ledgerClock(historyStart)
		storage := newFaultyStorage()
		storage.failAt("replace")
		// The creating open is a compaction. Without it there is neither a
		// header nor a restart marker, so the ledger never records.
		process := startLedger(t, dir, clock, "instance-1", storage.install)
		expectUnavailable(t, process.ledger, HistoryWriteFailed)
		if calls := storage.recorded(); !slices.Equal(calls, []string{"replace", "close"}) {
			t.Fatal("the failed open", calls)
		}
		process.apply("ddev", historyAt(1000), historyProjects(1, "paused"))
		process.ledger.Flush()
		process.ledger.Close()
		expectUnavailable(t, process.ledger, HistoryWriteFailed)
		if len(process.store.Snapshot().Projects) != 1 {
			t.Fatal("a failed open blocked the Store")
		}
		if info, err := os.Lstat(filepath.Join(dir, state.LedgerName)); err != nil || info.Size() != 0 {
			t.Fatal("the failed open wrote to the ledger", err)
		}
		untouched(t, dir)
		// The next start finds the empty file and creates the ledger.
		page := startLedger(t, dir, clock, "instance-2").page()
		expectSequences(t, "after the failed open", page.Entries, 1, 2, 3, 4)
		expectLedger(t, "after the failed open", page.Entries, ledgerMarkers(HistoryReasonCollectorRestarted)...)
	})
	t.Run("age compaction", func(t *testing.T) {
		dir := ledgerDirectory(t)
		clock := ledgerClock(historyStart)
		process, storage := startFaultyLedger(t, dir, clock)
		process.apply("ddev", historyAt(1000), Result{})
		if page := process.page(); page.EntryCount != 6 {
			t.Fatal("before the jump", ledgerShape(page.Entries))
		}
		// Six entries fall behind the cutoff at ten seconds of running time.
		jump := historyStart.Add(8 * 24 * time.Hour)
		clock.set(Instant{Wall: jump, Monotonic: 10 * time.Second})
		process.store.Refresh(jump, true)
		if page := process.page(); page.EntryCount != 2 || *page.RetainedFrom != 7 {
			t.Fatal("after the jump", ledgerShape(page.Entries))
		}
		_, _, before := ledgerFile(t, dir)
		// An hour later their removal is due, and its compaction fails.
		storage.failAt("replace")
		clock.set(Instant{Wall: jump, Monotonic: time.Hour + 10*time.Second})
		process.ledger.request(ledgerMaintain)
		expectUnavailable(t, process.ledger, HistoryWriteFailed)
		if calls := storage.recorded(); !storage.closed.Load() || !slices.Equal(calls[len(calls)-2:], []string{"replace", "close"}) {
			t.Fatal("the failed compaction kept its file open", calls)
		}
		process.ledger.Flush()
		process.ledger.Close()
		// The old ledger is as it was, and a later open reads all of it.
		_, lines, after := ledgerFile(t, dir)
		if len(lines) != 8 || !bytes.Equal(before, after) {
			t.Fatalf("the failed compaction changed the ledger: %d lines", len(lines))
		}
		untouched(t, dir)
		clock.set(Instant{Wall: jump.Add(time.Hour)})
		page := startLedger(t, dir, clock, "instance-2").page()
		expectSequences(t, "after the failed compaction", page.Entries, ledgerRange(7, 12)...)
		if _, lines, _ = ledgerFile(t, dir); len(lines) != 12 || page.Dropped != 0 {
			t.Fatalf("after the failed compaction: %d lines, %d dropped", len(lines), page.Dropped)
		}
	})
}

func TestLedgerHeaderFailureAtShutdown(t *testing.T) {
	dir := ledgerDirectory(t)
	clock := ledgerClock(historyStart)
	process, storage := startFaultyLedger(t, dir, clock)
	process.apply("ddev", historyAt(1000), historyProjects(1, "paused"))
	page := process.page()
	if page.EntryCount != 6 {
		t.Fatal("before shutdown", ledgerShape(page.Entries))
	}
	ledgerID := *page.LedgerID
	storage.failAt("header")
	process.apply("ddev", historyAt(2000), historyProjects(1, "running"))
	storage.calls.Store(nil)
	process.ledger.Close()
	// The queue is flushed and the file closes. Only the header keeps the
	// values of its last write, and the failure is served as the reason.
	if calls := storage.recorded(); !slices.Equal(calls, []string{"append", "sync", "header", "close"}) {
		t.Fatal("shutdown order", calls)
	}
	expectUnavailable(t, process.ledger, HistoryWriteFailed)
	header, lines, _ := ledgerFile(t, dir)
	if len(lines) != 7 || header.SequenceFloor != 4 || header.Dropped != 0 || header.LedgerID != ledgerID {
		t.Fatalf("after the failed header write: %d lines, header %+v", len(lines), header)
	}
	// The next open continues behind the last entry, as after an unclean exit.
	clock.set(Instant{Wall: historyStart.Add(time.Hour)})
	reopened := startLedger(t, dir, clock, "instance-2").page()
	expectSequences(t, "after the failed header write", reopened.Entries, ledgerRange(1, 11)...)
	if *reopened.LedgerID != ledgerID || reopened.Dropped != 0 {
		t.Fatalf("after the failed header write: %+v", reopened)
	}
}

func TestLedgerWritesBurstsInsideTheBatchIntervalWithOneSync(t *testing.T) {
	const interval = 250 * time.Millisecond
	dir := ledgerDirectory(t)
	clock := ledgerClock(historyStart)
	process, storage := startFaultyLedger(t, dir, clock, func(config *LedgerConfig) { config.interval = interval })
	storage.calls.Store(nil)
	// awaited polls the view. Nothing in this test calls Flush.
	awaited := func(step string, count int) HistoryPage {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			page := process.ledger.History(nil)
			if page.EntryCount == count {
				return page
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: %d entries without a flush, want %d", step, page.EntryCount, count)
			}
			time.Sleep(time.Millisecond)
		}
	}

	// Two bursts at 10 and 20 milliseconds of running time, both inside the
	// interval that began with the write of the open.
	started := time.Now()
	clock.set(Instant{Wall: historyAt(1000), Monotonic: 10 * time.Millisecond})
	process.apply("ddev", historyAt(1000), historyProjects(1, "paused"))
	clock.set(Instant{Wall: historyAt(2000), Monotonic: 20 * time.Millisecond})
	process.apply("ddev", historyAt(2000), historyProjects(1, "running"))
	early, calls := process.ledger.History(nil), storage.recorded()
	// The writer waits out the rest of the interval in real time, which is at
	// least this long. A test that stalled for as long shows nothing about it.
	if time.Since(started) >= interval-20*time.Millisecond {
		t.Skip("the test was descheduled for the length of the batch interval")
	}
	if early.EntryCount != 4 || len(calls) != 0 {
		t.Fatal("a burst was written before the interval had passed", early.EntryCount, calls)
	}
	page := awaited("both bursts", 7)
	expectLedger(t, "both bursts", page.Entries[4:], "ddev coverage-changed", "ddev baseline-established", "ddev state-changed")
	if calls = storage.recorded(); !slices.Equal(calls, []string{"append", "sync"}) {
		t.Fatal("two bursts inside one interval", calls)
	}

	// The interval is measured on the injected clock. Once it has passed
	// there, the next burst needs no further wait.
	clock.set(Instant{Wall: historyAt(3000), Monotonic: 20*time.Millisecond + interval})
	process.apply("ddev", historyAt(3000), historyProjects(2, "running"))
	page = awaited("the next burst", 8)
	if calls = storage.recorded(); page.Sequence != 8 || !slices.Equal(calls, []string{"append", "sync", "append", "sync"}) {
		t.Fatal("the burst after the interval", page.Sequence, calls)
	}
	if _, lines, _ := ledgerFile(t, dir); len(lines) != 8 {
		t.Fatalf("%d persisted lines", len(lines))
	}
}

func TestLedgerPublishesOnlyAfterSyncAndFlushesAtShutdown(t *testing.T) {
	dir := ledgerDirectory(t)
	process, storage := startFaultyLedger(t, dir, ledgerClock(historyStart))
	process.apply("ddev", historyAt(1000), historyProjects(1, "paused"))
	storage.gate.Store(true)
	flushed := make(chan struct{})
	go func() {
		process.ledger.Flush()
		close(flushed)
	}()
	select {
	case <-storage.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the batch was never synced")
	}
	// The lines are appended and the sync has not returned: nothing is served.
	if page := process.ledger.History(nil); page.EntryCount != 4 || page.Sequence != 4 {
		t.Fatal("entries were published before their batch was synced")
	}
	storage.gate.Store(false)
	storage.release <- struct{}{}
	<-flushed
	if page := process.ledger.History(nil); page.EntryCount != 6 || page.Sequence != 6 {
		t.Fatal("the synced batch was not published")
	}

	// Shutdown writes what is queued, rewrites the header and closes, in that
	// order, before Close returns.
	process.apply("ddev", historyAt(2000), historyProjects(1, "running"))
	storage.calls.Store(nil)
	process.ledger.Close()
	if calls := *storage.calls.Load(); !slices.Equal(calls, []string{"append", "sync", "header", "close"}) {
		t.Fatal("shutdown order", calls)
	}
	header, lines, _ := ledgerFile(t, dir)
	if len(lines) != 7 || header.SequenceFloor != 7 || !strings.Contains(lines[6], `"kind":"state-changed"`) {
		t.Fatalf("shutdown did not flush: %d lines, header %+v", len(lines), header)
	}
	// Publications after Close are ignored.
	process.apply("ddev", historyAt(3000), historyProjects(2, "running"))
	process.ledger.Flush()
	if _, lines, _ = ledgerFile(t, dir); len(lines) != 7 {
		t.Fatal("a closed ledger wrote")
	}
}

func TestLedgerShutdownCompletesBeforeTheLockIsReleased(t *testing.T) {
	if !state.LedgerPersistent() {
		t.Skip("the ledger persists on darwin only")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "private")
	private, err := state.Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	defer private.Close()
	process := startLedger(t, dir, ledgerClock(historyStart), "instance-1", func(config *LedgerConfig) { config.HostID = private.HostID })
	process.apply("ddev", historyAt(1000), historyProjects(1, "paused"))
	process.ledger.Close()
	// The instance lock is still held and the ledger is already complete.
	if _, err = state.LockLedger(dir); !errors.Is(err, state.ErrStateDirectoryInUse) {
		t.Fatal("the lock was released before the ledger closed", err)
	}
	if header, lines, _ := ledgerFile(t, dir); len(lines) != 6 || header.SequenceFloor != 6 || header.HostID != private.HostID {
		t.Fatalf("the ledger was not flushed before the lock release: %d lines, header %+v", len(lines), header)
	}
	if err = private.Close(); err != nil {
		t.Fatal(err)
	}
	lock, err := state.LockLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	removed, err := lock.Clear()
	if err != nil || len(removed) != 1 || removed[0].Name != state.LedgerName {
		t.Fatal("clear after shutdown", removed, err)
	}
	lock.Close()
}

func TestLedgerBackpressure(t *testing.T) {
	dir := ledgerDirectory(t)
	clock := ledgerClock(historyStart)
	process := startLedger(t, dir, clock, "instance-1")
	process.apply("ddev", historyAt(1000), Result{})
	if page := process.page(); page.EntryCount != 6 {
		t.Fatal("baseline", ledgerShape(page.Entries))
	}
	// Two observations of 500 changes each fit the queue of 1,024. The third
	// does not: the pending batch is dropped.
	process.apply("ddev", historyAt(2000), historyProjects(HistoryChangeLimit, "running"))
	process.apply("ddev", historyAt(3000), Result{})
	clock.set(Instant{Wall: historyAt(4000)})
	process.apply("ddev", historyAt(4000), historyProjects(HistoryChangeLimit, "running"))
	clock.set(Instant{Wall: historyAt(4500)})
	page := process.page()
	expectLedger(t, "backpressure", page.Entries[6:], "ddev marker:ledger-backpressure")
	marker := page.Entries[6]
	if page.Dropped != 3*HistoryChangeLimit || page.Sequence != 7 || marker.Sequence != 7 || marker.ObservedAt != nil || !marker.PreviousObservedAt.Equal(historyAt(1000)) ||
		!marker.RecordedAt.Equal(historyAt(4000)) || *marker.CollectorInstance != "instance-1" || marker.BootID != nil || marker.Count != nil {
		t.Fatalf("backpressure: dropped %d, marker %+v", page.Dropped, marker)
	}
	// The source is behind a barrier: the next observation is a new baseline
	// and claims no change across the dropped batch.
	process.apply("ddev", historyAt(5000), historyProjects(HistoryChangeLimit, "paused"))
	page = process.page()
	expectLedger(t, "after backpressure", page.Entries[6:], "ddev marker:ledger-backpressure", "ddev baseline-established")
	process.apply("ddev", historyAt(6000), historyProjects(1, "paused"))
	page = process.page()
	if page.EntryCount != 8+HistoryChangeLimit-1 || page.Dropped != 3*HistoryChangeLimit || page.Entries[len(page.Entries)-1].Kind != HistoryKindObservedRemoved {
		t.Fatal("tracking did not resume behind the new baseline", page.EntryCount)
	}
	if _, lines, _ := ledgerFile(t, dir); len(lines) != page.EntryCount {
		t.Fatalf("%d persisted lines for %d entries", len(lines), page.EntryCount)
	}
}

func TestLedgerBackpressureKeepsQueuedMarkersBehindItsOwn(t *testing.T) {
	dir := ledgerDirectory(t)
	clock := ledgerClock(historyStart)
	process := startLedger(t, dir, clock, "instance-1")
	process.apply("ddev", historyAt(1000), Result{})
	if page := process.page(); page.EntryCount != 6 {
		t.Fatal("baseline", ledgerShape(page.Entries))
	}
	// The boot markers of this process are queued behind two native entries
	// when the third observation of 500 changes passes the queue limit.
	boot := Result{VerifiedBootID: model.Pointer("boot-a")}
	clock.set(Instant{Wall: historyAt(1500)})
	process.apply("native", historyAt(1500), boot)
	process.apply("ddev", historyAt(2000), historyProjects(HistoryChangeLimit, "running"))
	process.apply("ddev", historyAt(3000), Result{})
	clock.set(Instant{Wall: historyAt(4000)})
	process.apply("ddev", historyAt(4000), historyProjects(HistoryChangeLimit, "running"))
	clock.set(Instant{Wall: historyAt(4500)})
	page := process.page()
	// Reducer entries are dropped and markers are kept: the write starts with
	// one backpressure marker per affected source, in source order, and the
	// queued boot markers follow in the order they were queued.
	expectLedger(t, "backpressure", page.Entries[6:], append([]string{"native marker:ledger-backpressure", "ddev marker:ledger-backpressure"}, ledgerMarkers(HistoryReasonBootRecorded)...)...)
	expectSequences(t, "backpressure", page.Entries, ledgerRange(1, 12)...)
	if page.Dropped != 3*HistoryChangeLimit+2 || page.Sequence != 12 {
		t.Fatalf("backpressure: dropped %d, sequence %d", page.Dropped, page.Sequence)
	}
	for i, previous := range []*time.Time{nil, model.Pointer(historyAt(1000))} {
		// The flag carries the boot ID that was verified when it was raised.
		if marker := page.Entries[6+i]; !historySameTime(marker.PreviousObservedAt, previous) || !marker.RecordedAt.Equal(historyAt(4000)) || marker.BootID == nil || *marker.BootID != "boot-a" || marker.Count != nil {
			t.Fatalf("backpressure marker %+v", marker)
		}
	}
	for _, marker := range page.Entries[8:] {
		if *marker.BootID != "boot-a" || !marker.RecordedAt.Equal(historyAt(1500)) || *marker.CollectorInstance != "instance-1" {
			t.Fatalf("kept boot marker %+v", marker)
		}
	}
	// Both affected sources are behind a barrier and start again with a
	// baseline. The boot ID is not verified a second time.
	process.apply("native", historyAt(5000), boot)
	process.apply("ddev", historyAt(5000), Result{})
	page = process.page()
	expectLedger(t, "after backpressure", page.Entries[12:], "native baseline-established", "ddev baseline-established")
	if _, lines, _ := ledgerFile(t, dir); len(lines) != 14 || page.Dropped != 3*HistoryChangeLimit+2 {
		t.Fatalf("%d persisted lines, %d dropped", len(lines), page.Dropped)
	}
}

func TestLedgerRefusedEntryRaisesTheBackpressureFlag(t *testing.T) {
	dir := ledgerDirectory(t)
	clock := ledgerClock(historyStart)
	process := startLedger(t, dir, clock, "instance-1")
	process.apply("ddev", historyAt(1000), historyProjects(1, "paused"))
	if page := process.page(); page.EntryCount != 6 {
		t.Fatal("baseline", ledgerShape(page.Entries))
	}
	// The reducer emits nothing the schema refuses, so an entry with a label
	// beyond its bound is queued directly, ahead of a valid one.
	refused := HistoryEntry{Kind: HistoryKindBaselineEstablished, Domain: HistoryDomainSourceCoverage, Source: "ddev", Label: strings.Repeat("x", historyTextLimit+1), RecordedAt: historyAt(2000)}
	if refused.Validate() == nil {
		t.Fatal("the synthetic entry is valid")
	}
	clock.set(Instant{Wall: historyAt(2000)})
	process.ledger.mu.Lock()
	process.ledger.enqueue([]HistoryEntry{refused}, clock.Now())
	process.ledger.mu.Unlock()
	process.apply("ddev", historyAt(2000), historyProjects(1, "running"))
	page := process.page()
	// The refused entry is counted and takes no sequence. The rest of its
	// batch is written.
	expectLedger(t, "the refusing write", page.Entries[6:], "ddev state-changed")
	if page.Dropped != 1 || page.Sequence != 7 {
		t.Fatalf("the refusing write: dropped %d, sequence %d", page.Dropped, page.Sequence)
	}
	// The next write starts with the marker and needs no publication. The
	// marker is dated when the entry was refused.
	clock.set(Instant{Wall: historyAt(2500)})
	page = process.page()
	expectLedger(t, "the next write", page.Entries[6:], "ddev state-changed", "ddev marker:ledger-backpressure")
	if marker := page.Entries[7]; page.Dropped != 1 || marker.Sequence != 8 || !marker.RecordedAt.Equal(historyAt(2000)) || !marker.PreviousObservedAt.Equal(historyAt(2000)) ||
		*marker.CollectorInstance != "instance-1" || marker.BootID != nil || marker.Count != nil {
		t.Fatalf("the marker of the refusal: dropped %d, marker %+v", page.Dropped, marker)
	}
	if page = process.page(); page.EntryCount != 8 {
		t.Fatal("the flag was raised twice", ledgerShape(page.Entries[6:]))
	}
	// The source is behind a barrier: its next observation is a new baseline
	// and claims no change across the refused entry.
	process.apply("ddev", historyAt(3000), historyProjects(1, "paused"))
	page = process.page()
	expectLedger(t, "after the refusal", page.Entries[6:], "ddev state-changed", "ddev marker:ledger-backpressure", "ddev baseline-established")
	expectSequences(t, "after the refusal", page.Entries, ledgerRange(1, 9)...)
	if _, lines, _ := ledgerFile(t, dir); len(lines) != 9 || page.Dropped != 1 {
		t.Fatalf("%d persisted lines, %d dropped", len(lines), page.Dropped)
	}
}

func TestLedgerCoverageChurnBound(t *testing.T) {
	// churn flaps DDEV until the twenty-first coverage entry would be written
	// and three flaps further, and returns the page.
	churn := func(t *testing.T, process *ledgerProcess, clock *testClock) HistoryPage {
		flap := func(second int) {
			at := historyAt(int64(second) * 1000)
			clock.set(Instant{Wall: at})
			if second%2 == 1 {
				process.apply("ddev", at, Result{})
			} else {
				process.store.Apply("ddev", Result{Availability: model.Unavailable}, at, 0)
			}
		}
		for second := 1; second <= 11; second++ {
			flap(second)
		}
		page := process.page()
		coverage := 0
		for _, entry := range page.Entries {
			if entry.Source == "ddev" && entry.Kind != HistoryKindMarker {
				coverage++
				if entry.Domain != HistoryDomainSourceCoverage {
					t.Fatal("a flap wrote a resource entry", entry)
				}
			}
		}
		opening := page.Entries[len(page.Entries)-1]
		if coverage != historyChurnLimit || page.EntryCount != 4+historyChurnLimit+1 || *opening.Reason != HistoryReasonCoverageChurn || opening.Source != "ddev" || opening.Count != nil ||
			opening.ObservedAt != nil || !opening.PreviousObservedAt.Equal(historyAt(11000)) || !opening.RecordedAt.Equal(historyAt(11000)) {
			t.Fatalf("entering churn: %d coverage entries, %d entries, opening %+v", coverage, page.EntryCount, opening)
		}
		// Inside the window the flapping source writes nothing at all.
		for second := 12; second <= 17; second++ {
			flap(second)
		}
		if page = process.page(); page.EntryCount != 4+historyChurnLimit+1 || page.Dropped != 0 {
			t.Fatal("the churn state wrote or dropped entries", page.EntryCount, page.Dropped)
		}
		return page
	}
	t.Run("closed by a later publication", func(t *testing.T) {
		clock := ledgerClock(historyStart)
		process := startLedger(t, t.TempDir(), clock, "instance-1", func(config *LedgerConfig) { config.Mode = "fixture" })
		churn(t, process, clock)
		// One second short of the hour the window is still open.
		clock.set(Instant{Wall: historyAt(18000), Monotonic: time.Hour - time.Second})
		process.apply("ddev", historyAt(18000), Result{})
		if page := process.page(); page.EntryCount != 4+historyChurnLimit+1 {
			t.Fatal("the window closed early", ledgerShape(page.Entries))
		}
		// The closing marker precedes every reducer entry of the publication
		// that follows the window, and only then comes a baseline.
		clock.set(Instant{Wall: historyAt(19000), Monotonic: time.Hour})
		process.apply("ddev", historyAt(19000), Result{})
		page := process.page()
		expectLedger(t, "after the window", page.Entries[4+historyChurnLimit:], "ddev marker:coverage-churn", "ddev marker:coverage-churn", "ddev baseline-established")
		closing := page.Entries[len(page.Entries)-2]
		// One suppressed coverage change at entry and one per flap after it.
		if closing.Count == nil || *closing.Count != 7 || !closing.PreviousObservedAt.Equal(historyAt(11000)) || closing.ObservedAt != nil || !closing.RecordedAt.Equal(historyAt(19000)) || page.Dropped != 0 {
			t.Fatalf("closing marker %+v, dropped %d", closing, page.Dropped)
		}
		// Markers do not count: a new window starts with the baseline.
		process.store.Apply("ddev", Result{Availability: model.Unavailable}, historyAt(20000), 0)
		if page = process.page(); page.EntryCount != 4+historyChurnLimit+3+2 {
			t.Fatal("the new window did not accept coverage entries", ledgerShape(page.Entries[4+historyChurnLimit:]))
		}
	})
	t.Run("closed by the running-time timer", func(t *testing.T) {
		clock := ledgerClock(historyStart)
		process := startLedger(t, t.TempDir(), clock, "instance-1", func(config *LedgerConfig) { config.Mode = "fixture" })
		churn(t, process, clock)
		clock.set(Instant{Wall: historyAt(20000), Monotonic: time.Hour})
		process.ledger.request(ledgerMaintain)
		page := process.page()
		closing := page.Entries[len(page.Entries)-1]
		if page.EntryCount != 4+historyChurnLimit+2 || *closing.Reason != HistoryReasonCoverageChurn || closing.Count == nil || *closing.Count != 7 || !closing.RecordedAt.Equal(historyAt(20000)) {
			t.Fatalf("the timer did not close the window: %+v", closing)
		}
		process.ledger.request(ledgerMaintain)
		if page = process.page(); page.EntryCount != 4+historyChurnLimit+2 {
			t.Fatal("the window was closed twice")
		}
	})
	t.Run("entry tick counts discarded resource entries plus entering coverage change per plan 012", func(t *testing.T) {
		at11 := historyAt(11000)
		at12 := historyAt(12000)
		ledger := &Ledger{
			instance: "instance-1",
			reducer:  NewHistoryReducer(),
			churn: map[string]*ledgerChurn{
				"ddev": {anchored: true, start: 0, count: historyChurnLimit},
			},
		}
		// Seed a prior tracked state in the reducer so Barrier() transitions it.
		ledger.reducer.source("ddev").status = historyTracking
		event11 := &HistoryEvent{
			Source: "ddev",
			State:  model.SourceState{ObservationTime: model.Pointer(at11)},
		}
		// Entering batch contains both the 21st coverage entry (coverage-changed)
		// and a resource entry (observed-added) from the same observation.
		enteringResult := HistoryResult{
			Entries: []HistoryEntry{
				{Kind: HistoryKindCoverageChanged, Domain: HistoryDomainSourceCoverage, Source: "ddev"},
				{Kind: HistoryKindObservedAdded, Domain: HistoryDomainProject, Source: "ddev", EntityID: model.Pointer(strings.Repeat("a", 64))},
			},
		}
		opened := ledger.limit(nil, event11, enteringResult, Instant{Wall: at11, Monotonic: 11 * time.Second})
		if len(opened) != 1 || opened[0].Kind != HistoryKindMarker || opened[0].Reason == nil || *opened[0].Reason != HistoryReasonCoverageChurn || opened[0].Count != nil {
			t.Fatalf("expected single opening coverage-churn marker with nil count, got %+v", opened)
		}
		if !ledger.churn["ddev"].active || ledger.churn["ddev"].suppressed != 2 {
			t.Fatalf("expected active churn with 2 suppressed entries (1 coverage-changed + 1 discarded resource), got %+v", ledger.churn["ddev"])
		}
		if ledger.reducer.source("ddev").status != historyGap {
			t.Fatalf("expected source behind reducer barrier on churn entry, got status %v", ledger.reducer.source("ddev").status)
		}
		// Subsequent active-churn tick counts only coverage-changed entries.
		event12 := &HistoryEvent{
			Source: "ddev",
			State:  model.SourceState{ObservationTime: model.Pointer(at12)},
		}
		activeResult := HistoryResult{
			Entries: []HistoryEntry{
				{Kind: HistoryKindCoverageChanged, Domain: HistoryDomainSourceCoverage, Source: "ddev"},
				{Kind: HistoryKindBaselineEstablished, Domain: HistoryDomainSourceCoverage, Source: "ddev"},
			},
		}
		if during := ledger.limit(nil, event12, activeResult, Instant{Wall: at12, Monotonic: 12 * time.Second}); len(during) != 0 {
			t.Fatalf("expected no emitted entries during active churn, got %+v", during)
		}
		closed := ledger.expire(nil, "ddev", Instant{Wall: historyAt(20000), Monotonic: historyChurnWindow})
		if len(closed) != 1 || closed[0].Kind != HistoryKindMarker || closed[0].Reason == nil || *closed[0].Reason != HistoryReasonCoverageChurn {
			t.Fatalf("expected single closing coverage-churn marker, got %+v", closed)
		}
		if closed[0].Count == nil || *closed[0].Count != 3 || closed[0].PreviousObservedAt == nil || !closed[0].PreviousObservedAt.Equal(at11) {
			t.Fatalf("expected closing count 3 (1 entering coverage-changed + 1 entering resource + 1 active coverage-changed), got %+v", closed[0])
		}
	})
}

func TestLedgerAgeExclusionAndDelayedRemoval(t *testing.T) {
	jump := historyStart.Add(8 * 24 * time.Hour)
	// forward leaves six entries of the first day and two discontinuity
	// entries dated eight days later, written at ten seconds of running time.
	forward := func(t *testing.T) (string, *ledgerProcess, *testClock) {
		dir := ledgerDirectory(t)
		clock := ledgerClock(historyStart)
		process := startLedger(t, dir, clock, "instance-1")
		process.apply("ddev", historyAt(1000), Result{})
		if page := process.page(); page.EntryCount != 6 || *page.RetainedFrom != 1 {
			t.Fatal("before the jump", ledgerShape(page.Entries))
		}
		clock.set(Instant{Wall: jump, Monotonic: 10 * time.Second})
		process.store.Refresh(jump, true)
		page := process.page()
		// Older entries fall behind the relative cutoff at once and leave the
		// view; the file keeps them.
		expectLedger(t, "forward jump", page.Entries, "ddev coverage-changed", "ddev observation-gap:uncertain")
		expectSequences(t, "forward jump", page.Entries, 7, 8)
		if page.EntryCount != 2 || *page.RetainedFrom != 7 || page.Sequence != 8 || !page.Entries[0].RecordedAt.Equal(jump) || page.Dropped != 0 {
			t.Fatalf("view after the forward jump: %+v", page)
		}
		if _, lines, _ := ledgerFile(t, dir); len(lines) != 8 {
			t.Fatalf("%d lines after the forward jump", len(lines))
		}
		return dir, process, clock
	}
	maintain := func(process *ledgerProcess, clock *testClock, wall time.Time, running time.Duration) {
		clock.set(Instant{Wall: wall, Monotonic: running})
		process.ledger.request(ledgerMaintain)
	}
	t.Run("forward jump", func(t *testing.T) {
		dir, process, clock := forward(t)
		// The hourly timer has not come round, then comes round before the
		// entries have been behind for an hour, then is not due again.
		for _, running := range []time.Duration{59 * time.Minute, time.Hour + 5*time.Second, 2 * time.Hour} {
			maintain(process, clock, jump, running)
			if _, lines, _ := ledgerFile(t, dir); len(lines) != 8 {
				t.Fatalf("entries were removed after %s of running time", running)
			}
		}
		maintain(process, clock, jump, 2*time.Hour+5*time.Second)
		header, lines, _ := ledgerFile(t, dir)
		page := process.page()
		if len(lines) != 2 || header.SequenceFloor != 8 || header.Dropped != 0 || page.EntryCount != 2 || *page.RetainedFrom != 7 || page.Sequence != 8 || page.Dropped != 0 {
			t.Fatalf("age compaction: %d lines, header %+v, page %+v", len(lines), header, page)
		}
		process.ledger.Close()
		// The removal is permanent and the sequence continues.
		clock.set(Instant{Wall: jump.Add(time.Hour)})
		expectSequences(t, "after the age compaction", startLedger(t, dir, clock, "instance-2").page().Entries, 7, 8, 9, 10, 11, 12)
	})
	t.Run("corrected clock", func(t *testing.T) {
		dir, process, clock := forward(t)
		back := historyAt(20000)
		clock.set(Instant{Wall: back, Monotonic: 20 * time.Second})
		process.store.Refresh(back, true)
		process.apply("ddev", back, Result{})
		page := process.page()
		// The newest entry is dated in the past again, so the cutoff moves
		// back and the excluded entries return. A lower retainedFrom under
		// the same ledgerId is valid. Entries dated in the future stay.
		expectSequences(t, "corrected clock", page.Entries, ledgerRange(1, 10)...)
		expectLedger(t, "corrected clock", page.Entries[6:], "ddev coverage-changed", "ddev observation-gap:uncertain", "ddev coverage-changed", "ddev baseline-established")
		if page.EntryCount != 10 || *page.RetainedFrom != 1 || !page.Entries[7].RecordedAt.Equal(jump) || !page.Entries[9].RecordedAt.Equal(back) {
			t.Fatalf("view after the correction: %+v", page)
		}
		// A jump backward keeps everything, also after hours of running time.
		for _, running := range []time.Duration{time.Hour + 30*time.Second, 3 * time.Hour} {
			maintain(process, clock, back, running)
		}
		if _, lines, _ := ledgerFile(t, dir); len(lines) != 10 || process.page().EntryCount != 10 {
			t.Fatal("restored entries were removed")
		}
	})
}

func TestLedgerEntryCapAndPaging(t *testing.T) {
	for _, mode := range []string{"live", "fixture"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			if mode == "live" {
				dir = ledgerDirectory(t)
			}
			process := startLedger(t, dir, ledgerClock(historyStart), "instance-1", func(config *LedgerConfig) { config.Mode = mode })
			process.apply("ddev", historyAt(1000), Result{})
			// Each observation adds or removes 500 projects. The view may hold
			// up to ten percent more than the nominal cap before a compaction
			// reduces it to ninety percent.
			var page HistoryPage
			for step := range 11 {
				rows := Result{}
				if step%2 == 0 {
					rows = historyProjects(HistoryChangeLimit, "running")
				}
				process.apply("ddev", historyAt(int64(2+step)*1000), rows)
				page = process.page()
				want, dropped := 6+HistoryChangeLimit*(step+1), 0
				if step == 10 {
					want, dropped = ledgerTarget(HistoryEntryCap), 6+HistoryChangeLimit*11-ledgerTarget(HistoryEntryCap)
				}
				if page.EntryCount != want || page.Dropped != uint64(dropped) || page.Sequence != uint64(6+HistoryChangeLimit*(step+1)) || page.Mode != mode {
					t.Fatalf("step %d: %d entries, %d dropped, sequence %d", step, page.EntryCount, page.Dropped, page.Sequence)
				}
			}
			if *page.RetainedFrom != 1007 || len(page.Entries) != HistoryPageLimit || page.Entries[0].Sequence != 4507 || page.Entries[HistoryPageLimit-1].Sequence != 5506 {
				t.Fatalf("newest page: retained from %d, %d entries from %d", *page.RetainedFrom, len(page.Entries), page.Entries[0].Sequence)
			}
			// With a cursor the oldest entries newer than it come first.
			for _, row := range []struct {
				after       uint64
				first, last uint64
				count       int
			}{{0, 1007, 2006, HistoryPageLimit}, {1006, 1007, 2006, HistoryPageLimit}, {2006, 2007, 3006, HistoryPageLimit}, {5000, 5001, 5506, 506}, {5506, 0, 0, 0}, {1 << 62, 0, 0, 0}} {
				entries := process.ledger.History(&row.after).Entries
				if len(entries) != row.count || entries == nil || (row.count > 0 && (entries[0].Sequence != row.first || entries[len(entries)-1].Sequence != row.last)) {
					t.Fatalf("page after %d: %d entries", row.after, len(entries))
				}
				if !slices.IsSortedFunc(entries, func(a, b HistoryEntry) int { return int(a.Sequence) - int(b.Sequence) }) {
					t.Fatal("a page is not ascending")
				}
			}
			if mode == "fixture" {
				if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
					t.Fatal("the fixture ledger touched the directory")
				}
				return
			}
			header, lines, data := ledgerFile(t, dir)
			if len(lines) != ledgerTarget(HistoryEntryCap) || header.Dropped != page.Dropped || header.SequenceFloor != 5506 || len(data) > state.LedgerSizeLimit {
				t.Fatalf("compacted file: %d lines, header %+v", len(lines), header)
			}
			process.ledger.Close()
			reopened := startLedger(t, dir, ledgerClock(historyStart.Add(time.Hour)), "instance-2").page()
			if reopened.Dropped != page.Dropped || reopened.EntryCount != ledgerTarget(HistoryEntryCap)+4 || *reopened.RetainedFrom != 1007 || reopened.Sequence != 5510 {
				t.Fatalf("after reopening: %+v", reopened.EntryCount)
			}
		})
	}
}

func TestLedgerCapCompactionCutsThroughARestartGroup(t *testing.T) {
	dir := ledgerDirectory(t)
	clock := ledgerClock(historyStart)
	// step publishes one DDEV observation a second after the last and writes it.
	tick := 0
	step := func(process *ledgerProcess, rows Result) HistoryPage {
		tick++
		process.apply("ddev", clock.Now().Wall.Add(time.Duration(tick)*time.Second), rows)
		return process.page()
	}
	first := startLedger(t, dir, clock, "instance-1")
	step(first, Result{})
	step(first, historyProjects(HistoryChangeLimit, "running"))
	page := step(first, Result{})
	seeded := 6 + 2*HistoryChangeLimit
	if page.EntryCount != seeded || page.Dropped != 0 {
		t.Fatalf("first process: %d entries, %d dropped", page.EntryCount, page.Dropped)
	}
	ledgerID := *page.LedgerID
	first.ledger.Close()

	// The second process writes its four restart markers behind those entries,
	// a baseline, and then as many changes as put the cut of the entry cap
	// between its second and its third marker.
	restart := historyStart.Add(time.Hour)
	clock.set(Instant{Wall: restart})
	second := startLedger(t, dir, clock, "instance-2")
	step(second, Result{})
	for i := range 8 {
		rows := Result{}
		if i%2 == 0 {
			rows = historyProjects(HistoryChangeLimit, "running")
		}
		if page = step(second, rows); page.EntryCount != seeded+6+HistoryChangeLimit*(i+1) || page.Dropped != 0 {
			t.Fatalf("step %d: %d entries, %d dropped", i, page.EntryCount, page.Dropped)
		}
	}
	page = step(second, historyProjects(HistoryChangeLimit-4, "running"))
	total := seeded + 6 + 9*HistoryChangeLimit - 4
	cut := uint64(total - ledgerTarget(HistoryEntryCap))
	if cut != uint64(seeded)+2 {
		t.Fatalf("the cut at %d does not divide the restart group behind %d entries", cut, seeded)
	}
	if page.EntryCount != ledgerTarget(HistoryEntryCap) || page.Dropped != cut || *page.RetainedFrom != cut+1 || page.Sequence != uint64(total) {
		t.Fatalf("after the compaction: %d entries from %d, %d dropped, sequence %d", page.EntryCount, *page.RetainedFrom, page.Dropped, page.Sequence)
	}
	// Two of the four markers went with the older entries and are counted. The
	// rest of the group stays in front of what its process wrote.
	oldest := func(process *ledgerProcess) []HistoryEntry {
		return process.ledger.History(model.Pointer(uint64(0))).Entries[:4]
	}
	group := oldest(second)
	expectLedger(t, "the cut group", group, "ddev marker:collector-restarted", "containers marker:collector-restarted", "ddev coverage-changed", "ddev baseline-established")
	expectSequences(t, "the cut group", group, cut+1, cut+2, cut+3, cut+4)
	for _, marker := range group[:2] {
		if *marker.CollectorInstance != "instance-2" || !marker.RecordedAt.Equal(restart) {
			t.Fatalf("marker of the cut group: %+v", marker)
		}
	}
	header, lines, _ := ledgerFile(t, dir)
	if len(lines) != ledgerTarget(HistoryEntryCap) || header.Dropped != cut || header.SequenceFloor != uint64(total) || header.LedgerID != ledgerID {
		t.Fatalf("compacted file: %d lines, header %+v", len(lines), header)
	}
	second.ledger.Close()

	// A later open reads the partial group as it is. That is no repair: the
	// ledgerId stays and the open adds a whole group of its own.
	clock.set(Instant{Wall: restart.Add(time.Hour)})
	third := startLedger(t, dir, clock, "instance-3")
	page = third.page()
	if *page.LedgerID != ledgerID || page.EntryCount != ledgerTarget(HistoryEntryCap)+4 || page.Dropped != cut || *page.RetainedFrom != cut+1 || page.Sequence != uint64(total)+4 {
		t.Fatalf("after reopening: %d entries from %d, %d dropped, sequence %d", page.EntryCount, *page.RetainedFrom, page.Dropped, page.Sequence)
	}
	expectLedger(t, "after reopening", page.Entries[len(page.Entries)-4:], ledgerMarkers(HistoryReasonCollectorRestarted)...)
	group = oldest(third)
	expectLedger(t, "the cut group after reopening", group[:2], "ddev marker:collector-restarted", "containers marker:collector-restarted")
	expectSequences(t, "the cut group after reopening", group, cut+1, cut+2, cut+3, cut+4)
}

func TestLedgerByteCapKeepsTheFileBelowTheHardLimit(t *testing.T) {
	dir := ledgerDirectory(t)
	process := startLedger(t, dir, ledgerClock(historyStart), "instance-1")
	scope := historyTestID("e")
	// 250 containers with long names and eight long port tuples: every toggle
	// changes the state and the mappings of each, which is 500 large entries.
	rows := func(toggle bool) Result {
		status, shift := "running", 0
		if toggle {
			status, shift = "exited", 1
		}
		containers := make([]model.Container, 250)
		for i := range containers {
			ports := make([]model.ContainerPort, historyPortDetailLimit)
			for j := range ports {
				ports[j] = model.ContainerPort{PrivatePort: 8000 + 10*j + shift, Protocol: "tcp", PublicPort: model.Pointer(18000 + 10*j + shift), BindAddress: model.Pointer("2001:db8:1111:2222:3333:4444:5555:6666")}
			}
			id := fmt.Sprintf("%064x", i+1)
			containers[i] = model.Container{ID: id, SourceID: "containers", EngineID: scope, ContainerID: id, Names: []string{"/" + strings.Repeat("é", 119)}, State: model.Pointer(status), Ports: ports}
		}
		return Result{ObservationScopeID: model.Pointer(scope), Containers: containers}
	}
	process.apply("containers", historyAt(1000), rows(false))
	process.apply("containers", historyAt(2000), rows(false))
	expectLedger(t, "container baseline", process.page().Entries[4:], "containers coverage-changed", "containers baseline-established")
	name := filepath.Join(dir, state.LedgerName)
	compactions, dropped := 0, uint64(0)
	for step := range 8 {
		process.apply("containers", historyAt(int64(3+step)*1000), rows(step%2 == 0))
		page := process.page()
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		// The append-time check keeps the file at or below 110 percent of the
		// cap, which is below the reader's hard limit.
		if info.Size() > int64(state.LedgerHeaderSize+ledgerTrigger(HistoryByteCap)) || info.Size() > state.LedgerSizeLimit {
			t.Fatalf("step %d: the file grew to %d bytes", step, info.Size())
		}
		if page.Sequence != uint64(6+HistoryChangeLimit*(step+1)) || page.Entries[len(page.Entries)-1].Kind != HistoryKindPortMappingsChanged {
			t.Fatalf("step %d: sequence %d", step, page.Sequence)
		}
		if page.Dropped > dropped {
			compactions++
			if info.Size() > int64(state.LedgerHeaderSize+ledgerTarget(HistoryByteCap)) || page.EntryCount >= HistoryEntryCap {
				t.Fatalf("step %d: compaction left %d bytes and %d entries", step, info.Size(), page.EntryCount)
			}
			if _, lines, _ := ledgerFile(t, dir); len(lines) != page.EntryCount || uint64(page.EntryCount)+page.Dropped != page.Sequence {
				t.Fatalf("step %d: %d lines for %d entries, %d dropped", step, len(lines), page.EntryCount, page.Dropped)
			}
		}
		dropped = page.Dropped
	}
	if compactions == 0 {
		t.Fatal("the byte cap never triggered")
	}
	// Every line is within the line limit.
	_, lines, _ := ledgerFile(t, dir)
	for _, line := range lines {
		if len(line)+1 > state.LedgerLineLimit {
			t.Fatalf("a line of %d bytes", len(line))
		}
	}
}

func TestLedgerFixtureModeCreatesNoFile(t *testing.T) {
	dir := t.TempDir()
	clock := ledgerClock(historyStart)
	process := startLedger(t, dir, clock, "instance-1", func(config *LedgerConfig) { config.Mode = "fixture" })
	process.apply("ddev", historyAt(1000), historyProjects(1, "paused"))
	process.apply("ddev", historyAt(2000), historyProjects(1, "running"))
	page := process.page()
	expectLedger(t, "fixture", page.Entries, append(ledgerMarkers(HistoryReasonCollectorRestarted), "ddev coverage-changed", "ddev baseline-established", "ddev state-changed")...)
	if !page.Available || page.Reason != nil || page.Mode != "fixture" || page.LedgerID == nil || !ledgerIDValid(*page.LedgerID) || page.Sequence != 7 || *page.RetainedFrom != 1 {
		t.Fatalf("fixture envelope: %+v", page)
	}
	process.ledger.Close()
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal("fixture mode created a file")
	}
	// A fixture process never reads a file either: an existing ledger of a
	// live run stays as it is and is not served.
	if err := os.WriteFile(filepath.Join(dir, state.LedgerName), []byte("kept"), 0644); err != nil {
		t.Fatal(err)
	}
	second := startLedger(t, dir, clock, "instance-2", func(config *LedgerConfig) { config.Mode = "fixture" })
	if page = second.page(); !page.Available || page.EntryCount != 4 || *page.RetainedFrom != 1 {
		t.Fatalf("second fixture ledger: %+v", page)
	}
	second.ledger.Close()
	if data, err := os.ReadFile(filepath.Join(dir, state.LedgerName)); err != nil || string(data) != "kept" {
		t.Fatal("fixture mode touched an existing ledger")
	}
}

func TestLedgerOffModeLeavesTheFileUntouched(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, state.LedgerName)
	if err := os.WriteFile(name, []byte("kept"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"live", "fixture"} {
		process := startLedger(t, dir, ledgerClock(historyStart), "instance-1", func(config *LedgerConfig) { config.Mode, config.Disabled = mode, true })
		expectUnavailable(t, process.ledger, HistoryDisabled)
		if page := process.ledger.History(nil); page.Mode != mode || page.HostID != ledgerHost {
			t.Fatalf("disabled envelope: %+v", page)
		}
		process.apply("ddev", historyAt(1000), historyProjects(1, "paused"))
		process.ledger.Flush()
		process.ledger.Close()
		expectUnavailable(t, process.ledger, HistoryDisabled)
	}
	info, err := os.Lstat(name)
	if err != nil || info.Mode().Perm() != 0644 {
		t.Fatal("off mode changed the file's mode")
	}
	if data, err := os.ReadFile(name); err != nil || string(data) != "kept" {
		t.Fatal("off mode read or wrote the file")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatal("off mode created a file")
	}
}

func TestLedgerLabelPersistenceSwitch(t *testing.T) {
	process := startLedger(t, t.TempDir(), ledgerClock(historyStart), "instance-1", func(config *LedgerConfig) { config.Mode, config.withhold = "fixture", true })
	process.apply("ddev", historyAt(1000), historyProjects(1, "paused"))
	process.apply("ddev", historyAt(2000), historyProjects(1, "running"))
	page := process.page()
	if page.EntryCount != 7 || page.Dropped != 0 {
		t.Fatal("entries with withheld labels", ledgerShape(page.Entries))
	}
	for _, entry := range page.Entries {
		if want := map[bool]string{true: "", false: historyLabelWithheld}[entry.Kind == HistoryKindMarker]; entry.Label != want {
			t.Fatalf("label %q of a %s entry", entry.Label, entry.Kind)
		}
	}
}

// ledgerClockReads counts the readings of a ledger's clock. Observe reads it
// on every call, the writer on every wake and write, the timer on every run.
type ledgerClockReads struct {
	*testClock
	count atomic.Int64
}

func (c *ledgerClockReads) Now() Instant {
	c.count.Add(1)
	return c.testClock.Now()
}

func TestLedgerStaysIdleForRepeatedTuples(t *testing.T) {
	reads := &ledgerClockReads{testClock: ledgerClock(historyStart)}
	process := startLedger(t, t.TempDir(), reads.testClock, "instance-1", func(config *LedgerConfig) { config.Mode, config.Clock = "fixture", reads })
	process.apply("ddev", historyAt(1000), historyProjects(1, "paused"))
	process.store.Apply("tailscale", Result{Availability: model.Unavailable}, historyAt(1000), 0)
	page := process.page()
	expectLedger(t, "before the quiet minute", page.Entries[4:], "ddev coverage-changed", "ddev baseline-established", "tailscale coverage-changed")
	// The writer handles one case at a time, so after these flushes it has
	// taken the wake of the entries above and read the clock for it.
	for len(process.ledger.wake) > 0 {
		process.ledger.Flush()
	}
	process.ledger.Flush()

	// A minute of the scheduler's Refresh and of a source that keeps failing
	// publishes 59 generations and repeats every tuple.
	before, generation := reads.count.Load(), process.store.Snapshot().Generation
	for second := int64(2); second <= 60; second++ {
		process.store.Refresh(historyAt(second*1000), false)
		process.store.Apply("tailscale", Result{Availability: model.Unavailable}, historyAt(second*1000), 0)
	}
	if published := process.store.Snapshot().Generation - generation; published != 59 || reads.count.Load() != before || len(process.ledger.wake) != 0 {
		t.Fatalf("%d publications read the ledger's clock %d times, want 59 publications and no reading", published, reads.count.Load()-before)
	}
	if quiet := process.page(); quiet.EntryCount != page.EntryCount || quiet.Sequence != page.Sequence || quiet.Dropped != 0 {
		t.Fatal("repeated tuples wrote entries", ledgerShape(quiet.Entries))
	}
	// The freshness flip of a Refresh is a changed tuple and reaches the ledger.
	process.store.Refresh(historyAt(91000), false)
	expectLedger(t, "a freshness flip", process.page().Entries[page.EntryCount:], "ddev coverage-changed", "ddev observation-gap:not-fresh")
}

// briefEntry is one synthetic entry for ledgerBrief: a native listener entry
// by default, observed and recorded at the given seconds.
func briefEntry(kind HistoryKind, id string, observed, recorded int64, change ...func(*HistoryEntry)) HistoryEntry {
	entry := HistoryEntry{Kind: kind, Domain: HistoryDomainListener, Source: "native", EntityID: model.Pointer(historyTestID(id)),
		ObservedAt: model.Pointer(historyAt(observed * 1000)), RecordedAt: historyAt(recorded * 1000)}
	for _, apply := range change {
		apply(&entry)
	}
	return entry
}

func TestLedgerBriefMarksOnlySettledBriefListenerPairs(t *testing.T) {
	added, removed, changed := HistoryKindObservedAdded, HistoryKindObservedRemoved, HistoryKindStateChanged
	// later is a native entry that is no part of a pair and newer than every
	// case's pair: it carries the newest native observation time and lies
	// more than ten minutes behind nothing.
	later := briefEntry(added, "f", 5000, 5000)
	container := func(entry *HistoryEntry) { entry.Domain, entry.Source = HistoryDomainContainer, "containers" }
	unobserved := func(entry *HistoryEntry) { entry.ObservedAt = nil }
	for _, row := range []struct {
		name    string
		entries []HistoryEntry
		want    []int
	}{
		{"a pair that lived 30 s", []HistoryEntry{briefEntry(added, "1", 10, 10), briefEntry(removed, "1", 40, 40), later}, []int{0, 1}},
		{"59 s is brief, 60 s is not", []HistoryEntry{briefEntry(added, "1", 10, 10), briefEntry(removed, "1", 69, 69),
			briefEntry(added, "2", 10, 10), briefEntry(removed, "2", 70, 70), later}, []int{0, 1}},
		{"a removal before its addition's time", []HistoryEntry{briefEntry(added, "1", 40, 40), briefEntry(removed, "1", 10, 41), later}, nil},
		{"another entry of the listener between them", []HistoryEntry{briefEntry(added, "1", 10, 10), briefEntry(changed, "1", 20, 20), briefEntry(removed, "1", 40, 40), later}, nil},
		{"a removal without its addition", []HistoryEntry{briefEntry(removed, "1", 40, 40), later}, nil},
		{"two brief visits and a stay", []HistoryEntry{briefEntry(added, "1", 10, 10), briefEntry(removed, "1", 20, 20), briefEntry(added, "1", 30, 30), briefEntry(removed, "1", 50, 50),
			briefEntry(added, "1", 60, 60), later}, []int{0, 1, 2, 3}},
		{"entries of other listeners between them", []HistoryEntry{briefEntry(added, "1", 10, 10), briefEntry(added, "2", 15, 15), briefEntry(removed, "1", 40, 40), later}, []int{0, 2}},
		{"an entry without an observation time", []HistoryEntry{briefEntry(added, "1", 10, 10, unobserved), briefEntry(removed, "1", 40, 40), later}, nil},
		{"another domain", []HistoryEntry{briefEntry(added, "1", 10, 10, container), briefEntry(removed, "1", 40, 40, container), later}, nil},
		{"recorded less than ten minutes before the newest entry", []HistoryEntry{briefEntry(added, "1", 10, 10), briefEntry(removed, "1", 40, 40), briefEntry(added, "f", 639, 639)}, nil},
		{"recorded exactly ten minutes before the newest entry", []HistoryEntry{briefEntry(added, "1", 10, 10), briefEntry(removed, "1", 40, 40), briefEntry(added, "f", 640, 640)}, []int{0, 1}},
		{"the delay is relative to the newest entry of any source", []HistoryEntry{briefEntry(added, "1", 10, 10), briefEntry(removed, "1", 40, 40), briefEntry(added, "f", 50, 50),
			briefEntry(added, "9", 5000, 5000, container)}, []int{0, 1}},
		{"the pair holds the newest native observation time", []HistoryEntry{briefEntry(added, "f", 5, 5), briefEntry(added, "1", 10, 10), briefEntry(removed, "1", 40, 40),
			briefEntry(added, "9", 5000, 5000, container)}, nil},
		{"only pairs at or behind the newest kept native time go", []HistoryEntry{briefEntry(added, "1", 10, 10), briefEntry(removed, "1", 40, 40), briefEntry(added, "f", 45, 45),
			briefEntry(added, "2", 50, 50), briefEntry(removed, "2", 60, 60), briefEntry(added, "9", 5000, 5000, container)}, []int{0, 1}},
		{"the newest of several pairs stays as evidence for the others", []HistoryEntry{briefEntry(added, "f", 5, 5), briefEntry(added, "1", 10, 10), briefEntry(removed, "1", 40, 40),
			briefEntry(added, "2", 50, 50), briefEntry(removed, "2", 60, 60), briefEntry(added, "9", 5000, 5000, container)}, []int{1, 2}},
		{"pairs sharing the newest native time both stay", []HistoryEntry{briefEntry(added, "1", 10, 10), briefEntry(removed, "1", 40, 40),
			briefEntry(added, "2", 20, 20), briefEntry(removed, "2", 40, 40), briefEntry(added, "9", 5000, 5000, container)}, nil},
		{"an addition that carries the newest native time through its previous observation", []HistoryEntry{briefEntry(added, "f", 5, 5),
			briefEntry(added, "1", 10, 10, func(entry *HistoryEntry) { entry.PreviousObservedAt = model.Pointer(historyAt(900000)) }), briefEntry(removed, "1", 40, 40),
			briefEntry(added, "9", 5000, 5000, container)}, nil},
		{"no entry", nil, nil},
	} {
		got := []int(nil)
		for i, marked := range ledgerBrief(row.entries) {
			if marked {
				got = append(got, i)
			}
		}
		if !slices.Equal(got, row.want) {
			t.Errorf("%s: marked %v, want %v", row.name, got, row.want)
		}
	}
}

func TestLedgerForgetsBriefListenerPairs(t *testing.T) {
	// seed leaves a baseline with one listener, a listener that lived 30
	// seconds (sequences 7 and 8) and one that lived 70 seconds (9 and 10).
	// stay adds the next native observation eleven minutes later, which the
	// reducer records as an observation gap (11).
	seed := func(t *testing.T) (string, *ledgerProcess, *testClock) {
		dir := ledgerDirectory(t)
		clock := ledgerClock(historyStart)
		process := startLedger(t, dir, clock, "instance-1")
		process.apply("native", historyAt(1000), ledgerNative(4317))
		process.apply("native", historyAt(10000), ledgerNative(4317, 4318))
		process.apply("native", historyAt(40000), ledgerNative(4317))
		process.apply("native", historyAt(50000), ledgerNative(4317, 4319))
		process.apply("native", historyAt(120000), ledgerNative(4317))
		return dir, process, clock
	}
	stay := func(process *ledgerProcess) { process.apply("native", historyAt(700000), ledgerNative(4317, 4320)) }
	whole := append(ledgerMarkers(HistoryReasonCollectorRestarted), "native coverage-changed", "native baseline-established",
		"native observed-added", "native observed-removed", "native observed-added", "native observed-removed")
	maintain := func(process *ledgerProcess, clock *testClock, running time.Duration) {
		clock.set(Instant{Wall: historyAt(700000), Monotonic: running})
		process.ledger.request(ledgerMaintain)
	}
	t.Run("hourly", func(t *testing.T) {
		dir, process, clock := seed(t)
		expectLedger(t, "seed", process.page().Entries, whole...)
		// The pair is not ten minutes behind the newest entry yet.
		maintain(process, clock, time.Hour+time.Second)
		if page := process.page(); page.EntryCount != 10 {
			t.Fatal("a pair was forgotten before the delay", ledgerShape(page.Entries))
		}
		stay(process)
		process.page()
		// The hourly timer is not due again, then it is.
		maintain(process, clock, time.Hour+2*time.Second)
		if _, lines, _ := ledgerFile(t, dir); len(lines) != 11 {
			t.Fatalf("%d lines before the timer came round", len(lines))
		}
		maintain(process, clock, 2*time.Hour+time.Second)
		header, lines, _ := ledgerFile(t, dir)
		page := process.page()
		expectSequences(t, "after the hourly compaction", page.Entries, 1, 2, 3, 4, 5, 6, 9, 10, 11)
		if len(lines) != 9 || header.Dropped != 0 || header.SequenceFloor != 11 || page.EntryCount != 9 || page.Dropped != 0 || page.Sequence != 11 || *page.RetainedFrom != 1 {
			t.Fatalf("after the hourly compaction: %d lines, header %+v, page %+v", len(lines), header, page)
		}
		// The listener that lived 70 seconds and the later gap remain.
		expectLedger(t, "after the hourly compaction", page.Entries[6:], "native observed-added", "native observed-removed", "native observation-gap:observation-gap")
		if page.Entries[6].After.Listener.Port != 4319 || page.Entries[7].Before.Listener.Port != 4319 {
			t.Fatal("the wrong entries were forgotten", page.Entries[6:])
		}
		// A cursor into the forgotten range continues behind it.
		expectSequences(t, "cursor", process.since(7), 9, 10, 11)
		// The next run finds nothing and leaves the file alone.
		before, _, _ := ledgerFile(t, dir)
		maintain(process, clock, 3*time.Hour+time.Second)
		if after, _, _ := ledgerFile(t, dir); after != before {
			t.Fatal("a compaction without anything to forget rewrote the header")
		}
	})
	t.Run("at open", func(t *testing.T) {
		dir, process, clock := seed(t)
		stay(process)
		process.page()
		process.ledger.Close()
		clock.set(Instant{Wall: historyAt(800000)})
		second := startLedger(t, dir, clock, "instance-2")
		page := second.page()
		expectSequences(t, "after the open", page.Entries, 1, 2, 3, 4, 5, 6, 9, 10, 11, 12, 13, 14, 15)
		expectLedger(t, "after the open", page.Entries[9:], ledgerMarkers(HistoryReasonCollectorRestarted)...)
		header, lines, _ := ledgerFile(t, dir)
		if len(lines) != 13 || header.Dropped != 0 || page.Dropped != 0 || page.EntryCount != 13 {
			t.Fatalf("after the open: %d lines, header %+v, page %+v", len(lines), header, page)
		}
		// The native restart marker still dates the unobserved interval from
		// the newest native observation, which no forgotten entry carried.
		if marker := page.Entries[9]; marker.Source != "native" || !marker.PreviousObservedAt.Equal(historyAt(700000)) {
			t.Fatal("native restart marker", marker)
		}
	})
	t.Run("another source moves the ledger on", func(t *testing.T) {
		dir, process, clock := seed(t)
		// A DDEV publication fifteen minutes later also records that the
		// native source went stale. Those native entries carry its newest
		// observation time, so the brief pair goes and the 70 second pair,
		// which is no candidate, stays.
		process.apply("ddev", historyAt(900000), historyProjects(1, "running"))
		before := process.page()
		expectSequences(t, "before", before.Entries, ledgerRange(1, uint64(len(before.Entries)))...)
		clock.set(Instant{Wall: historyAt(900000), Monotonic: time.Hour + time.Second})
		process.ledger.request(ledgerMaintain)
		after := process.page()
		if got := ledgerSequences(after.Entries); len(got) != len(before.Entries)-2 || slices.Contains(got, 7) || slices.Contains(got, 8) || !slices.Contains(got, 9) || !slices.Contains(got, 10) {
			t.Fatal("sequences after the compaction", got)
		}
		process.ledger.Close()
		clock.set(Instant{Wall: historyAt(950000)})
		second := startLedger(t, dir, clock, "instance-2")
		// The restart marker still dates the unobserved interval from the
		// last native observation at 120 seconds.
		for _, marker := range second.page().Entries {
			if marker.Kind == HistoryKindMarker && marker.Source == "native" && *marker.CollectorInstance == "instance-2" {
				if marker.PreviousObservedAt == nil || !marker.PreviousObservedAt.Equal(historyAt(120000)) {
					t.Fatal("native restart marker", marker)
				}
				return
			}
		}
		t.Fatal("no native restart marker of the second process")
	})
}

// The page tells a user to delete history.jsonl and restart AID. A running
// ledger keeps the deleted file open: neither its later entries, nor the hourly
// compaction, nor its clean shutdown may bring the earlier ones back.
func TestLedgerDeletedWhileOpenStartsEmptyAfterARestart(t *testing.T) {
	for _, compacted := range []bool{false, true} {
		t.Run(fmt.Sprintf("compacted=%t", compacted), func(t *testing.T) {
			dir := ledgerDirectory(t)
			clock, storage := ledgerClock(historyStart), newFaultyStorage()
			first := startLedger(t, dir, clock, "first", storage.install)
			// A listener that lived 30 seconds is forgotten by the hourly compaction.
			first.apply("native", historyAt(1000), ledgerNative(4317))
			first.apply("native", historyAt(10000), ledgerNative(4317, 4318))
			first.apply("native", historyAt(40000), ledgerNative(4317))
			before := first.page()
			if !before.Available || len(before.Entries) == 0 {
				t.Fatal("no entries to delete", before.Reason)
			}
			name := filepath.Join(dir, state.LedgerName)
			if err := os.Remove(name); err != nil {
				t.Fatal(err)
			}
			first.apply("native", historyAt(700000), ledgerNative(4317, 4320))
			first.page()
			if compacted {
				clock.set(Instant{Wall: historyAt(700000), Monotonic: 2 * time.Hour})
				first.ledger.request(ledgerMaintain)
				if !slices.Contains(storage.recorded(), "replace") {
					t.Fatal("no compaction ran", storage.recorded())
				}
				expectUnavailable(t, first.ledger, HistoryWriteFailed)
			}
			first.ledger.Close()
			for _, left := range []string{state.LedgerName, state.LedgerTempName} {
				if _, err := os.Lstat(filepath.Join(dir, left)); !os.IsNotExist(err) {
					t.Fatal("the deleted history came back as", left, err)
				}
			}
			after := startLedger(t, dir, ledgerClock(historyStart.Add(time.Hour)), "second").page()
			if !after.Available || *after.LedgerID == *before.LedgerID {
				t.Fatal("the restart did not begin a new history", after.Reason)
			}
		})
	}
}
