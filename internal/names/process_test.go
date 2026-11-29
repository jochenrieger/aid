package names

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/state"
)

// Everything below is authored: no process, path or directory comes from a
// host, and no test scans one.

// program is a confirmed process as the native source publishes it for the
// owner of a listener.
func program(id, executable, cwd string) model.Process {
	return model.Process{ID: id, SourceID: "native", HostID: "synthetic-host", PID: 101, UID: 501, IdentityAuthoritative: true,
		DisplayLabel: model.Pointer("sentinel-label"), DisplayLabelProvenance: "process-argv0",
		ExecutablePath: model.Pointer(executable), CWD: model.Pointer(cwd), ObservedAt: resolveAt}
}

func listenerOf(index int, processID *string) model.Listener {
	listener := model.Listener{ID: fmt.Sprintf("%064x", 0xabc000+index), SourceID: "native", ProcessID: processID, ReportedName: model.Pointer("sentinel-reported"),
		ReportedNameProvenance: "process-name", Protocol: "tcp", Family: "IPv4", Address: "127.0.0.1", Port: 4000 + index, ObservedAt: resolveAt}
	if processID == nil {
		listener.ProcessReason = model.Pointer("identity-unconfirmed")
	}
	return listener
}

// withProcesses adds a fresh complete native source to a snapshot, the given
// processes and one listener that names each of them as its owner.
func withProcesses(snapshot model.Snapshot, processes ...model.Process) model.Snapshot {
	snapshot.Sources = append(append([]model.SourceState{}, snapshot.Sources...), freshSource("native"))
	snapshot.Processes = processes
	for index := range processes {
		snapshot.Listeners = append(snapshot.Listeners, listenerOf(index, model.Pointer(processes[index].ID)))
	}
	return snapshot
}

func processes(rows ...model.Process) model.Snapshot {
	return withProcesses(snapshotOf(nil, nil), rows...)
}

// nativeSource is the native source of a snapshot built by withProcesses.
func nativeSource(snapshot *model.Snapshot) *model.SourceState {
	return &snapshot.Sources[len(snapshot.Sources)-1]
}

const (
	serverPath = "/synthetic/tools/server"
	workPath   = "/synthetic/work"
)

func processEntry(t *testing.T, resolved *Resolved, recordID string) Entry {
	t.Helper()
	return entryFor(t, resolved, KindProcess, recordID, strings.Repeat("7", 32), 1)
}

// targetsOf returns the process descriptors of a snapshot in their order.
func targetsOf(resolved *Resolved, entries ...Entry) []Target {
	var out []Target
	for _, target := range resolved.Targets(entries) {
		if target.Kind == KindProcess {
			out = append(out, target)
		}
	}
	return out
}

func refusedAs(target Target, reason TargetReason) bool {
	return !target.Nameable && target.Reason != nil && *target.Reason == reason && target.Key == nil && target.Binding == nil && target.Record == nil && target.NameID == nil
}

func TestProcessEntryFollowsItsProgramAcrossObservationIdentities(t *testing.T) {
	resolver := testResolver()
	first := resolver.Resolve(processes(program(hexID("a"), serverPath, workPath)), resolveAt)
	entry := processEntry(t, first, hexID("a"))
	target, _ := first.Find(KindProcess, hexID("a"))
	proof, proven := target.Record.(*ProcessRecord)
	if !proven || *proof != (ProcessRecord{ID: hexID("a"), ExecutablePath: serverPath, CWD: workPath}) || !target.Current {
		t.Fatal("the process proof is not the executable path and the directory")
	}
	// Key and binding hold the same fields under their own domains, and neither is the observation ID.
	if entry.Key == entry.Binding || entry.Key == hexID("a") || !digestPattern.MatchString(entry.Key) || !digestPattern.MatchString(entry.Binding) {
		t.Fatal("the process identity is not two keyed digests of its own")
	}
	// The program, the dashboard or the Mac restarts: a new record ID, PID,
	// start time, collector instance and generation, and the same pair.
	restarted := program(hexID("b"), serverPath, workPath)
	restarted.PID, restarted.StartTime, restarted.BootID = 909, model.Pointer(resolveAt.Add(-time.Minute)), model.Pointer("another-boot")
	later := processes(restarted)
	later.CollectorInstance, later.Generation = "instance-two", 1
	resolved := resolver.Resolve(later, resolveAt)
	row := resolved.Names([]Entry{entry})[0]
	record, _ := row.Record.(*ProcessRecord)
	if row.Resolution != Matched || row.Evidence != EvidenceCurrent || len(row.CandidateIDs) != 0 || record == nil || record.ID != hexID("b") || row.Note != "" || row.Hidden {
		t.Fatal("the entry did not return with its program", row.Resolution)
	}
	if targets := targetsOf(resolved, entry); len(targets) != 1 || targets[0].NameID == nil || *targets[0].NameID != entry.NameID {
		t.Fatal("the restarted process does not carry the entry")
	}
	// Another mode and another installation key are other identities.
	fixture := later
	fixture.Mode = "fixture"
	if row = resolver.Resolve(fixture, resolveAt).Names([]Entry{entry})[0]; row.Resolution != NotPresent {
		t.Fatal("a live process entry attached in fixture mode")
	}
	if row = NewResolver(model.NewIdentity("synthetic-host", [32]byte{8})).Resolve(later, resolveAt).Names([]Entry{entry})[0]; row.Resolution != NotPresent {
		t.Fatal("a process entry attached under another installation key")
	}
}

func TestProcessesOfOneProgramShareTheEntry(t *testing.T) {
	resolver := testResolver()
	entry := processEntry(t, resolver.Resolve(processes(program(hexID("a"), serverPath, workPath)), resolveAt), hexID("a"))

	// Workers, or two scripts run by one runtime from one directory: several
	// candidates with the key are instances of the one program, not an ambiguity.
	both := resolver.Resolve(processes(program(hexID("a"), serverPath, workPath), program(hexID("b"), serverPath, workPath)), resolveAt)
	row := both.Names([]Entry{entry})[0]
	record, _ := row.Record.(*ProcessRecord)
	if row.Resolution != Matched || len(row.CandidateIDs) != 0 || record == nil || record.ID != hexID("a") {
		t.Fatal("two processes of one program are not matched with the first as proof", row.Resolution)
	}
	targets := targetsOf(both, entry)
	if len(targets) != 2 {
		t.Fatal("not every process of the program is described")
	}
	for _, target := range targets {
		if !target.Nameable || target.Reason != nil || target.NameID == nil || *target.NameID != entry.NameID || *target.Key != entry.Key || *target.Binding != entry.Binding {
			t.Fatal("a process of the program does not carry the entry", target.RecordID)
		}
	}
	if targets[0].Record.(*ProcessRecord).ID != hexID("a") || targets[1].Record.(*ProcessRecord).ID != hexID("b") {
		t.Fatal("each descriptor does not prove its own process")
	}
	// Without an entry both stay nameable: a program with workers can be named.
	for _, target := range targetsOf(both) {
		if !target.Nameable || target.NameID != nil {
			t.Fatal("a worker of an unnamed program is not a nameable target")
		}
	}

	// The stated scope, pinned as intended behaviour: the entry was saved for
	// one process, and a later snapshot holds only another process that runs
	// the same executable from the same directory. It takes the settings.
	other := program(hexID("c"), serverPath, workPath)
	other.PID, other.DisplayLabel = 4242, model.Pointer("another-script")
	alone := resolver.Resolve(processes(other), resolveAt)
	if row = alone.Names([]Entry{entry})[0]; row.Resolution != Matched || row.Record.(*ProcessRecord).ID != hexID("c") {
		t.Fatal("another process of the same pair did not take the entry", row.Resolution)
	}
	if targets = targetsOf(alone, entry); *targets[0].NameID != entry.NameID {
		t.Fatal("another process of the same pair is not described with the entry")
	}

	// One executable, two directories: two keys. An entry for one leaves the other unnamed.
	split := resolver.Resolve(processes(program(hexID("a"), serverPath, workPath), program(hexID("d"), serverPath, "/synthetic/other")), resolveAt)
	targets = targetsOf(split, entry)
	if len(targets) != 2 || *targets[0].Key == *targets[1].Key || targets[0].NameID == nil || targets[1].NameID != nil || !targets[1].Nameable {
		t.Fatal("two directories are not two programs")
	}
	// Another path: the old entry is not present, and the process is an unnamed nameable target.
	moved := resolver.Resolve(processes(program(hexID("a"), "/synthetic/tools-2/server", workPath)), resolveAt)
	if row = moved.Names([]Entry{entry})[0]; row.Resolution != NotPresent || row.Evidence != EvidenceCurrent || row.Record != nil || len(row.CandidateIDs) != 0 {
		t.Fatal("an entry followed its program to another path", row.Resolution)
	}
	if targets = targetsOf(moved, entry); len(targets) != 1 || !targets[0].Nameable || targets[0].NameID != nil || *targets[0].Key == entry.Key {
		t.Fatal("the moved program is no unnamed target of its own")
	}
	// Paths are compared as exact bytes: no trimming, case folding or normalisation.
	for _, variant := range [][2]string{{serverPath + "/", workPath}, {strings.ToUpper(serverPath), workPath}, {serverPath, workPath + "/."}, {"/synthetic/tools/../tools/server", workPath}} {
		if row = resolver.Resolve(processes(program(hexID("a"), variant[0], variant[1])), resolveAt).Names([]Entry{entry})[0]; row.Resolution != NotPresent {
			t.Fatal("a path was normalised before it was compared:", variant)
		}
	}
}

func TestProcessWithoutAReadableIdentityHasNoKey(t *testing.T) {
	resolver := testResolver()
	entry := processEntry(t, resolver.Resolve(processes(program(hexID("a"), serverPath, workPath)), resolveAt), hexID("a"))
	missing := func(change func(*model.Process)) model.Process {
		row := program(hexID("a"), serverPath, workPath)
		change(&row)
		return row
	}
	long := "/" + strings.Repeat("p", maxFieldBytes)
	for _, test := range []struct {
		name   string
		row    model.Process
		reason TargetReason
	}{
		{"executable null", missing(func(p *model.Process) {
			p.ExecutablePath, p.ExecutablePathReason = nil, model.Pointer("executable-denied")
		}), TargetExecutableUnknown},
		{"executable empty", missing(func(p *model.Process) { p.ExecutablePath = model.Pointer("") }), TargetExecutableUnknown},
		{"directory null", missing(func(p *model.Process) { p.CWD, p.CWDReason = nil, model.Pointer("cwd-denied") }), TargetDirectoryUnknown},
		{"both null", missing(func(p *model.Process) { p.ExecutablePath, p.CWD = nil, nil }), TargetExecutableUnknown},
		{"a path over 512 bytes", missing(func(p *model.Process) { p.ExecutablePath = model.Pointer(long) }), TargetUnrepresentable},
		{"a directory over 512 bytes", missing(func(p *model.Process) { p.CWD = model.Pointer(long) }), TargetUnrepresentable},
		{"invalid UTF-8 in the path", missing(func(p *model.Process) { p.ExecutablePath = model.Pointer("/synthetic/\xff") }), TargetUnrepresentable},
		{"invalid UTF-8 in the directory", missing(func(p *model.Process) { p.CWD = model.Pointer("/synthetic/\xff") }), TargetUnrepresentable},
		{"a record ID that is no opaque ID", missing(func(p *model.Process) { p.ID = "pid-101" }), TargetUnrepresentable},
	} {
		t.Run(test.name, func(t *testing.T) {
			resolved := resolver.Resolve(processes(test.row), resolveAt)
			targets := targetsOf(resolved, entry)
			if len(targets) != 1 || !refusedAs(targets[0], test.reason) {
				t.Fatal("the process is not refused with its reason and without any part of an identity")
			}
			if len(resolved.byKey[KindProcess]) != 0 {
				t.Fatal("a process without a readable identity got a key")
			}
			// The program may be the process that could not be read: nothing is
			// concluded, and no candidate is named.
			if row := resolved.Names([]Entry{entry})[0]; row.Resolution != Unverified || row.Record != nil || len(row.CandidateIDs) != 0 || row.Evidence != EvidenceCurrent {
				t.Fatal("the stored entry is not unverified", row.Resolution, row.Evidence)
			}
		})
	}
	// A path of exactly the bound is keyed whole; one byte more is never keyed by a prefix.
	exact := "/" + strings.Repeat("p", maxFieldBytes-1)
	if target := targetsOf(resolver.Resolve(processes(program(hexID("a"), exact, workPath)), resolveAt))[0]; !target.Nameable {
		t.Fatal("a path of exactly the bound was refused")
	}

	// A listener without a confirmed process is no candidate, and an entry
	// that finds no keyed candidate beside it is unverified.
	unconfirmed := processes(program(hexID("b"), "/synthetic/tools/other", workPath))
	unconfirmed.Listeners = append(unconfirmed.Listeners, listenerOf(9, nil))
	resolved := resolver.Resolve(unconfirmed, resolveAt)
	if row := resolved.Names([]Entry{entry})[0]; row.Resolution != Unverified || len(row.CandidateIDs) != 0 {
		t.Fatal("an unconfirmed listener left the entry", row.Resolution)
	}
	if len(targetsOf(resolved, entry)) != 1 {
		t.Fatal("an unconfirmed listener got a descriptor")
	}
	// While its own program is listed, the entry stays matched beside the unreadable one.
	unconfirmed.Processes = append(unconfirmed.Processes, program(hexID("a"), serverPath, workPath))
	unconfirmed.Listeners = append(unconfirmed.Listeners, listenerOf(10, model.Pointer(hexID("a"))))
	if row := resolver.Resolve(unconfirmed, resolveAt).Names([]Entry{entry})[0]; row.Resolution != Matched {
		t.Fatal("an unconfirmed listener elsewhere withheld a matched entry", row.Resolution)
	}

	// A process without a listener is not observed for this purpose: it gets
	// no descriptor and matches nothing.
	silent := processes(program(hexID("b"), "/synthetic/tools/other", workPath))
	silent.Processes = append(silent.Processes, program(hexID("a"), serverPath, workPath))
	resolved = resolver.Resolve(silent, resolveAt)
	if targets := targetsOf(resolved, entry); len(targets) != 1 || targets[0].RecordID != hexID("b") {
		t.Fatal("a process without a listener got a descriptor")
	}
	if _, found := resolved.Find(KindProcess, hexID("a")); found {
		t.Fatal("a process without a listener can be selected")
	}
	if row := resolved.Names([]Entry{entry})[0]; row.Resolution != NotPresent {
		t.Fatal("a process without a listener matched an entry", row.Resolution)
	}
	// A record of another source that a listener names is no candidate either.
	foreign := processes(program(hexID("a"), serverPath, workPath))
	foreign.Processes[0].SourceID = "containers"
	if len(targetsOf(resolver.Resolve(foreign, resolveAt), entry)) != 0 {
		t.Fatal("a process of another source got a descriptor")
	}
}

func TestProcessEntryWithoutAKeyedCandidateIsQualifiedBySourceState(t *testing.T) {
	resolver := testResolver()
	entry := processEntry(t, resolver.Resolve(processes(program(hexID("a"), serverPath, workPath)), resolveAt), hexID("a"))
	late := resolveAt.Add(2 * time.Minute)
	for _, test := range []struct {
		name     string
		change   func(*model.Snapshot)
		now      time.Time
		evidence Evidence
	}{
		{"a complete fresh observation", func(*model.Snapshot) {}, resolveAt, EvidenceCurrent},
		{"a partial observation", func(s *model.Snapshot) {
			nativeSource(s).Availability, nativeSource(s).Complete = model.Partial, false
		}, resolveAt, EvidencePartial},
		{"an observation that has aged", func(*model.Snapshot) {}, late, EvidenceDated},
		{"an unavailable source with retained records", func(s *model.Snapshot) {
			nativeSource(s).Availability, nativeSource(s).Freshness, nativeSource(s).Complete = model.Unavailable, model.Stale, false
		}, resolveAt, EvidenceDated},
		{"no observation", func(s *model.Snapshot) {
			s.Processes, s.Listeners = nil, nil
			nativeSource(s).ObservationTime, nativeSource(s).Freshness, nativeSource(s).Availability = nil, model.Unknown, model.Initializing
		}, resolveAt, EvidenceUnknown},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Everything is readable and every listener confirmed: another program runs, and this one does not.
			snapshot := processes(program(hexID("b"), "/synthetic/tools/other", workPath))
			test.change(&snapshot)
			row := resolver.Resolve(snapshot, test.now).Names([]Entry{entry})[0]
			if row.Resolution != NotPresent || row.Evidence != test.evidence || row.Record != nil || len(row.CandidateIDs) != 0 || row.Name != entry.Name {
				t.Fatalf("got %s on %s evidence", row.Resolution, row.Evidence)
			}
		})
	}
	// A matched entry on an aged observation is dated, and its process no target for an edit.
	resolved := resolver.Resolve(processes(program(hexID("a"), serverPath, workPath)), late)
	if row := resolved.Names([]Entry{entry})[0]; row.Resolution != Matched || row.Evidence != EvidenceDated {
		t.Fatal("an aged observation was served as current", row.Evidence)
	}
	if target, _ := resolved.Find(KindProcess, hexID("a")); target.Current || !target.Nameable {
		t.Fatal("a process of an aged observation is a current target")
	}
}

func TestRepeatedProcessRecordIDsFailSafe(t *testing.T) {
	resolver := testResolver()
	entry := processEntry(t, resolver.Resolve(processes(program(hexID("a"), serverPath, workPath)), resolveAt), hexID("a"))
	other := processEntry(t, resolver.Resolve(processes(program(hexID("a"), "/synthetic/tools/other", workPath)), resolveAt), hexID("a"))
	other.NameID = strings.Repeat("8", 32)

	// Both records of the repeated ID have the entry's pair.
	resolved := resolver.Resolve(processes(program(hexID("a"), serverPath, workPath), program(hexID("a"), serverPath, workPath)), resolveAt)
	row := resolved.Names([]Entry{entry})[0]
	if row.Resolution != Ambiguous || row.Record != nil || len(row.CandidateIDs) != 2 {
		t.Fatal("a repeated record ID with one pair is not ambiguous", row.Resolution)
	}
	targets := targetsOf(resolved, entry)
	if len(targets) != 2 || !refusedAs(targets[0], TargetAmbiguous) || !refusedAs(targets[1], TargetAmbiguous) {
		t.Fatal("the records of a repeated ID are not both refused as ambiguous")
	}

	// The records of the repeated ID have different pairs: an entry of either pair is unverified.
	resolved = resolver.Resolve(processes(program(hexID("a"), serverPath, workPath), program(hexID("a"), "/synthetic/tools/other", workPath)), resolveAt)
	for _, row := range resolved.Names([]Entry{entry, other}) {
		if row.Resolution != Unverified || row.Record != nil || len(row.CandidateIDs) != 1 || row.CandidateIDs[0] != hexID("a") {
			t.Fatal("a repeated record ID with two pairs is not unverified for each", row.Resolution)
		}
	}
	targets = targetsOf(resolved, entry, other)
	if len(targets) != 2 || !refusedAs(targets[0], TargetAmbiguous) || !refusedAs(targets[1], TargetAmbiguous) {
		t.Fatal("the records of a repeated ID with two pairs are not both refused as ambiguous")
	}

	// A third, sound candidate with the same pair does not rescue the entry:
	// it is matched only when every candidate with its key can be named.
	resolved = resolver.Resolve(processes(program(hexID("a"), serverPath, workPath), program(hexID("a"), serverPath, workPath), program(hexID("c"), serverPath, workPath)), resolveAt)
	if row = resolved.Names([]Entry{entry})[0]; row.Resolution != Ambiguous || len(row.CandidateIDs) != 3 {
		t.Fatal("a sound third candidate matched an entry beside a repeated ID", row.Resolution)
	}
	targets = targetsOf(resolved, entry)
	if len(targets) != 3 {
		t.Fatal("not every record is described")
	}
	for _, target := range targets {
		if target.NameID != nil {
			t.Fatal("a target carries the name of an ambiguous entry", target.RecordID)
		}
		if target.RecordID == hexID("c") && (!target.Nameable || target.Key == nil) {
			t.Fatal("the sound third candidate lost its own identity")
		}
	}
}

// The kind is part of every digest: the same strings never give a scheduled
// and a process entry one key.
func TestKindsNeverShareAKey(t *testing.T) {
	resolver := testResolver()
	snapshot := withProcesses(snapshotOf([]model.LaunchdDefinition{definition(hexID("a"), "shared.plist", "shared.label")}, nil), program(hexID("b"), scheduledScope, "shared.plist"))
	resolved := resolver.Resolve(snapshot, resolveAt)
	job, _ := resolved.Find(KindScheduled, hexID("a"))
	process, _ := resolved.Find(KindProcess, hexID("b"))
	if !job.Nameable || !process.Nameable || *job.Key == *process.Key || *job.Binding == *process.Binding || *job.Key == *process.Binding {
		t.Fatal("a scheduled and a process identity of the same strings collide")
	}
	// The strings are the same: only the kind tells the digests apart.
	if *job.Key != resolver.identity.ID(keyDomain, "live", "scheduled", scheduledScope, "shared.plist") || *process.Key != resolver.identity.ID(keyDomain, "live", "process", scheduledScope, "shared.plist") {
		t.Fatal("the keys were not derived from the same strings")
	}
	// A process entry never resolves against a definition, and the reverse.
	entry := Entry{NameID: strings.Repeat("1", 32), Kind: KindProcess, Key: *job.Key, Binding: *job.Binding, Name: "Synthetic name", Revision: 1, SavedAt: resolveAt}
	if row := resolved.Names([]Entry{entry})[0]; row.Resolution != NotPresent {
		t.Fatal("a process entry with a scheduled key found a record")
	}
}

func TestEnvelopeCutsProcessTargetsWholeAndListsEveryName(t *testing.T) {
	rows := []model.Process{program(hexID("a"), serverPath, workPath), program(hexID("b"), "/synthetic/tools/second", workPath), program(hexID("c"), "/synthetic/tools/third", workPath)}
	resolved := testResolver().Resolve(processes(rows...), resolveAt)
	entry := processEntry(t, resolved, hexID("c"))
	entry.Note, entry.Name = "A <note> of its own", ""
	view := View{Available: true, Writable: true, Persistent: true, Revision: 1, Entries: []Entry{entry}}
	full, err := resolved.Envelope(view, 1<<20)
	if err != nil || full.TargetsTruncated || len(full.Names) != 1 || len(full.Targets) != 3 || full.Targets[0].RecordID != hexID("c") || full.NamesSchemaVersion != "2" ||
		full.Names[0].Kind != KindProcess || full.Names[0].Name != "" || full.Names[0].Note != "A <note> of its own" || full.Names[0].Hidden {
		t.Fatal("the unbounded envelope is not complete", err)
	}
	encoded, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	// The envelope serves the proof, the note and hidden false, and names the kind.
	for _, wanted := range []string{`"kind":"process"`, `"note":"A \u003cnote\u003e of its own"`, `"hidden":false`, `"executablePath":"/synthetic/tools/third"`, `"cwd":"/synthetic/work"`} {
		if !strings.Contains(string(encoded), wanted) {
			t.Fatal("the envelope does not hold", wanted)
		}
	}
	cut, err := resolved.Envelope(view, len(encoded)-1)
	if err != nil || !cut.TargetsTruncated || len(cut.Names) != 1 || len(cut.Targets) != 2 || cut.Targets[0].RecordID != hexID("c") || cut.Targets[0].Record == nil || cut.Targets[1].Record == nil {
		t.Fatal("the bounded envelope did not drop one whole process descriptor behind the named one", err, len(cut.Targets))
	}
	if bounded, err := json.Marshal(cut); err != nil || len(bounded) > len(encoded)-1 {
		t.Fatal("the bounded envelope exceeds its limit")
	}
	if _, err = resolved.Envelope(view, 64); err != ErrResponseLimit {
		t.Fatal("names beyond the limit were not refused", err)
	}
	// The per-kind bound applies to process descriptors as to the others.
	many := make([]model.Process, MaxTargetsPerKind+1)
	for i := range many {
		many[i] = program(fmt.Sprintf("%064x", i+1), fmt.Sprintf("/synthetic/tools/%d", i), workPath)
	}
	bounded, err := testResolver().Resolve(processes(many...), resolveAt).Envelope(View{Available: true}, 64<<20)
	if err != nil || !bounded.TargetsTruncated || len(bounded.Targets) != MaxTargetsPerKind {
		t.Fatal("process descriptors beyond the per-kind bound were listed", err, len(bounded.Targets))
	}
}

// counted counts the writes a store sends to its document.
type counted struct {
	memoryDocument
	writes int
}

func (c *counted) Replace(content []byte) error {
	c.writes++
	return c.memoryDocument.Replace(content)
}

func TestProcessSettingsAreSavedTogetherUnderRevisions(t *testing.T) {
	file := &counted{}
	store := Open(file, testHost)
	first, second := association(KindProcess, "a", "b"), association(KindProcess, "c", "d")
	// Name and note both empty: nothing is stored, and a save never removes.
	expect(t, errOf(store.SaveSettings(first, Settings{}, 0)), ErrSettingsEmpty)
	expect(t, errOf(store.SaveSettings(first, Settings{Name: " \t", Note: "\u00a0"}, 0)), ErrSettingsEmpty)
	expect(t, errOf(store.SaveSettings(first, Settings{Name: "a\u202eb", Note: "note"}, 0)), ErrNameInvalid)
	expect(t, errOf(store.SaveSettings(first, Settings{Name: "name", Note: "two\nlines"}, 0)), ErrNoteInvalid)
	expect(t, errOf(store.SaveSettings(first, Settings{Name: "name", Note: strings.Repeat("a", MaxNoteBytes+1)}, 0)), ErrNoteInvalid)
	if view := store.View(); view.Revision != 0 || len(view.Entries) != 0 || file.writes != 0 || file.data != nil {
		t.Fatal("a refused save changed the store or wrote the file")
	}
	// Only a note, and only a name: each is an entry of its own.
	expect(t, errOf(store.SaveSettings(first, Settings{Note: "  Old product <name> & more "}, 0)), nil)
	expect(t, errOf(store.SaveSettings(second, Settings{Name: " VPN client "}, 0)), nil)
	view := store.View()
	noted, named := view.Entries[0], view.Entries[1]
	if view.Revision != 2 || noted.Kind != KindProcess || noted.Name != "" || noted.Note != "Old product <name> & more" || noted.Hidden || noted.Revision != 1 ||
		named.Name != "VPN client" || named.Note != "" || named.Hidden || named.Revision != 2 {
		t.Fatal("a note alone or a name alone was not stored as typed", view.Entries)
	}
	// Identical settings, also untrimmed: no write and no new revision.
	writes := file.writes
	expect(t, errOf(store.SaveSettings(first, Settings{Note: " Old product <name> & more"}, 1)), nil)
	expect(t, errOf(store.Replace(named.NameID, Settings{Name: "VPN client", Note: " "}, 2)), nil)
	if view = store.View(); view.Revision != 2 || file.writes != writes || !sameEntries(view.Entries, []Entry{noted, named}) {
		t.Fatal("identical settings were written or advanced the revision")
	}
	// One field changed: a new revision, and the other field as it was sent with it.
	expect(t, errOf(store.SaveSettings(first, Settings{Name: "Named now", Note: "Old product <name> & more"}, 1)), nil)
	if entry := store.View().Entries[0]; entry.Revision != 3 || entry.Name != "Named now" || entry.Note != "Old product <name> & more" || entry.NameID != noted.NameID || file.writes != writes+1 {
		t.Fatal("a changed name did not keep the note under a new revision", entry)
	}
	expect(t, errOf(store.Replace(noted.NameID, Settings{Name: "Named now", Note: "Another note"}, 3)), nil)
	if entry := store.View().Entries[0]; entry.Revision != 4 || entry.Name != "Named now" || entry.Note != "Another note" {
		t.Fatal("a changed note did not keep the name under a new revision", entry)
	}
	// Clearing one field and saving keeps the other; clearing both is refused and changes nothing.
	expect(t, errOf(store.Replace(noted.NameID, Settings{Note: "Another note"}, 4)), nil)
	expect(t, errOf(store.Replace(noted.NameID, Settings{}, 5)), ErrSettingsEmpty)
	if entry := store.View().Entries[0]; entry.Revision != 5 || entry.Name != "" || entry.Note != "Another note" {
		t.Fatal("clearing the name lost the note, or an empty save changed the entry", entry)
	}
	// A stale revision, and the shapes of the other sort.
	expect(t, errOf(store.Replace(noted.NameID, Settings{Name: "Stale"}, 4)), ErrConflict)
	expect(t, errOf(store.SaveSettings(first, Settings{Name: "Stale"}, 4)), ErrConflict)
	expect(t, errOf(store.SaveSettings(first, Settings{Name: "Second"}, 0)), ErrConflict)
	expect(t, errOf(store.Rename(noted.NameID, "Name alone", 5)), ErrKindMismatch)
	expect(t, errOf(store.Save(first, "Name alone", 5)), ErrKindMismatch)
	job := association(KindScheduled, "e", "f")
	expect(t, errOf(store.Save(job, "Nightly sync", 0)), nil)
	jobID := store.View().Entries[2].NameID
	expect(t, errOf(store.Replace(jobID, Settings{Name: "Nightly sync", Note: "A note"}, 6)), ErrKindMismatch)
	expect(t, errOf(store.SaveSettings(job, Settings{Name: "Nightly sync", Note: "A note"}, 6)), ErrKindMismatch)
	if view = store.View(); view.Revision != 6 || view.Entries[2].Note != "" || view.Entries[0].Revision != 5 {
		t.Fatal("a shape of the other sort changed an entry")
	}
	// Remove takes the whole entry; the program created again cannot be mistaken for it.
	expect(t, errOf(store.Remove(noted.NameID, 5)), nil)
	if view = store.View(); view.Revision != 7 || len(view.Entries) != 2 || view.Entries[0].NameID != named.NameID {
		t.Fatal("the removal did not take the whole entry")
	}
	expect(t, errOf(store.SaveSettings(first, Settings{Name: "Again"}, 0)), nil)
	recreated := store.View().Entries[2]
	if recreated.Revision != 8 || recreated.NameID == noted.NameID || recreated.Note != "" {
		t.Fatal("the recreated entry reused a revision, an ID or the removed note", recreated)
	}
	for _, stale := range []uint64{1, 3, 4, 5, 7} {
		expect(t, errOf(store.SaveSettings(first, Settings{Name: "Stale"}, stale)), ErrConflict)
		expect(t, errOf(store.Replace(noted.NameID, Settings{Name: "Stale"}, stale)), ErrConflict)
		expect(t, errOf(store.Remove(noted.NameID, stale)), ErrConflict)
	}
	// Reassociate: name and note move together, and a program with an entry is never taken over.
	expect(t, errOf(store.Replace(recreated.NameID, Settings{Name: "Again", Note: "Moves along"}, 8)), nil)
	expect(t, errOf(store.Reassociate(recreated.NameID, second, 9)), ErrTargetNamed)
	expect(t, errOf(store.Reassociate(recreated.NameID, association(KindRoute, "9", "8"), 9)), ErrKindMismatch)
	third := association(KindProcess, "9", "8")
	expect(t, errOf(store.Reassociate(recreated.NameID, third, 9)), nil)
	if entry, found := store.Lookup(recreated.NameID); !found || entry.Revision != 10 || entry.Key != third.Key || entry.Binding != third.Binding || entry.Name != "Again" || entry.Note != "Moves along" || entry.Hidden {
		t.Fatal("the settings did not move together to the chosen program", entry)
	}
	// What was written is version 2, with hidden false on every entry, and a reopen is equal.
	before := store.View()
	if !strings.Contains(string(file.data), `"version":2`) || strings.Count(string(file.data), `"hidden":false`) != 3 || strings.Contains(string(file.data), `"hidden":true`) {
		t.Fatal("the stored document is not version 2 with hidden false throughout")
	}
	if after := Open(&file.memoryDocument, testHost).View(); !after.Available || after.Revision != before.Revision || !sameEntries(after.Entries, before.Entries) {
		t.Fatal("the reopened store differs", after.Reason)
	}
}

// The hidden choice is a setting of a process entry: accepted alone, replaced
// together with the name and the note under one revision, moved with them and
// never taken for another kind.
func TestHiddenChoiceIsASettingOfAProcessEntry(t *testing.T) {
	file := &counted{}
	store := Open(file, testHost)
	first, second := association(KindProcess, "a", "b"), association(KindProcess, "c", "d")
	// Name and note empty with hidden false stores nothing.
	expect(t, errOf(store.SaveSettings(first, Settings{Hidden: false}, 0)), ErrSettingsEmpty)
	expect(t, errOf(store.SaveSettings(first, Settings{Name: " ", Note: "\t"}, 0)), ErrSettingsEmpty)
	if file.writes != 0 {
		t.Fatal("a refused save wrote the file")
	}
	// Only a hidden choice: an entry of its own, with an empty name and note.
	expect(t, errOf(store.SaveSettings(first, Settings{Name: " ", Hidden: true}, 0)), nil)
	entry := store.View().Entries[0]
	if entry.Kind != KindProcess || !entry.Hidden || entry.Name != "" || entry.Note != "" || entry.Revision != 1 || file.writes != 1 ||
		!strings.Contains(string(file.data), `"name":"","note":"","hidden":true,"revision":1`) {
		t.Fatal("a hidden choice alone was not stored", entry)
	}
	// Identical settings: no write and no new revision.
	expect(t, errOf(store.SaveSettings(first, Settings{Hidden: true}, 1)), nil)
	expect(t, errOf(store.Replace(entry.NameID, Settings{Note: " ", Hidden: true}, 1)), nil)
	if view := store.View(); view.Revision != 1 || file.writes != 1 {
		t.Fatal("identical settings were written or advanced the revision")
	}
	// A name and a note join the choice; then the choice changes alone, under a
	// new revision each time, and the name and the note are kept.
	expect(t, errOf(store.Replace(entry.NameID, Settings{Name: "VPN client", Note: "Kept note", Hidden: true}, 1)), nil)
	expect(t, errOf(store.Replace(entry.NameID, Settings{Name: "VPN client", Note: "Kept note"}, 2)), nil)
	if shown := store.View().Entries[0]; shown.Revision != 3 || shown.Hidden || shown.Name != "VPN client" || shown.Note != "Kept note" || shown.NameID != entry.NameID || file.writes != 3 {
		t.Fatal("clearing the hidden choice did not keep the name and the note under a new revision", shown)
	}
	expect(t, errOf(store.SaveSettings(first, Settings{Name: "VPN client", Note: "Kept note", Hidden: true}, 3)), nil)
	if hidden := store.View().Entries[0]; hidden.Revision != 4 || !hidden.Hidden || hidden.Name != "VPN client" || hidden.Note != "Kept note" {
		t.Fatal("setting the hidden choice did not keep the name and the note under a new revision", hidden)
	}
	// A stale form changes nothing, and a save never removes the entry.
	expect(t, errOf(store.Replace(entry.NameID, Settings{Name: "VPN client", Note: "Kept note"}, 3)), ErrConflict)
	expect(t, errOf(store.Replace(entry.NameID, Settings{}, 4)), ErrSettingsEmpty)
	// Clearing the name and the note keeps the choice as the entry's one setting.
	expect(t, errOf(store.Replace(entry.NameID, Settings{Hidden: true}, 4)), nil)
	if alone := store.View().Entries[0]; alone.Revision != 5 || !alone.Hidden || alone.Name != "" || alone.Note != "" {
		t.Fatal("a hidden choice did not stay as the only setting", alone)
	}
	expect(t, errOf(store.Replace(entry.NameID, Settings{Name: "VPN client", Note: "Kept note", Hidden: true}, 5)), nil)
	// Reassociate: the hidden choice moves with the name and the note, and a program with an entry is never taken over.
	expect(t, errOf(store.SaveSettings(second, Settings{Name: "Other program"}, 0)), nil)
	expect(t, errOf(store.Reassociate(entry.NameID, second, 6)), ErrTargetNamed)
	third := association(KindProcess, "9", "8")
	expect(t, errOf(store.Reassociate(entry.NameID, third, 6)), nil)
	if moved, found := store.Lookup(entry.NameID); !found || moved.Revision != 8 || moved.Key != third.Key || moved.Binding != third.Binding || !moved.Hidden || moved.Name != "VPN client" || moved.Note != "Kept note" {
		t.Fatal("the hidden choice did not move with the name and the note", moved)
	}
	if other := store.View().Entries[1]; other.Hidden || other.Name != "Other program" {
		t.Fatal("the reassociation changed another entry", other)
	}
	// Another kind takes no hidden choice: its shapes carry none, and the process shapes answer kind-mismatch.
	job := association(KindScheduled, "e", "f")
	expect(t, errOf(store.Save(job, "Nightly sync", 0)), nil)
	jobID := store.View().Entries[2].NameID
	expect(t, errOf(store.Replace(jobID, Settings{Name: "Nightly sync", Hidden: true}, 9)), ErrKindMismatch)
	expect(t, errOf(store.SaveSettings(job, Settings{Name: "Nightly sync", Hidden: true}, 9)), ErrKindMismatch)
	expect(t, errOf(store.Rename(jobID, "Nightly sync again", 9)), nil)
	if renamed := store.View().Entries[2]; renamed.Hidden || renamed.Note != "" || renamed.Revision != 10 {
		t.Fatal("a scheduled entry took a hidden choice", renamed)
	}
	// What was written holds the one choice, and a reopen is equal.
	before := store.View()
	if strings.Count(string(file.data), `"hidden":true`) != 1 || strings.Count(string(file.data), `"hidden":false`) != 2 {
		t.Fatal("the stored document does not hold exactly the one hidden choice")
	}
	if after := Open(&file.memoryDocument, testHost).View(); !after.Available || after.Revision != before.Revision || !sameEntries(after.Entries, before.Entries) {
		t.Fatal("the reopened store differs", after.Reason)
	}
	// Remove deletes the whole entry, the choice with it.
	expect(t, errOf(store.Remove(entry.NameID, 8)), nil)
	if strings.Contains(string(file.data), `"hidden":true`) || len(store.View().Entries) != 2 {
		t.Fatal("the removal left the hidden choice")
	}
}

// Every edit returns what it committed, taken under the store's mutex: the
// document with this edit and no later one, and the entry the edit wrote or
// removed. The answer to an edit is built from that and never from a second
// read, so an edit by another caller cannot appear in it.
func TestEveryEditReturnsTheStateItCommittedAndItsSubject(t *testing.T) {
	store := Open(&memoryDocument{}, testHost)
	job, forward, first := association(KindScheduled, "a", "b"), association(KindRoute, "c", "d"), association(KindProcess, "e", "f")
	same := func(step string, committed Committed) {
		t.Helper()
		now := store.View()
		if !committed.View.Available || !committed.View.Writable || committed.View.Reason != nil || committed.View.Revision != now.Revision || !sameEntries(committed.View.Entries, now.Entries) {
			t.Fatal("the committed state is not the store's state after the edit:", step)
		}
	}
	held := func(view View, nameID string) (Entry, bool) {
		for _, entry := range view.Entries {
			if entry.NameID == nameID {
				return entry, true
			}
		}
		return Entry{}, false
	}
	// A create names the entry it made, for every kind.
	created := map[Kind]Committed{}
	for step, create := range map[Kind]func() (Committed, error){
		KindScheduled: func() (Committed, error) { return store.Save(job, "Nightly sync", 0) },
		KindRoute:     func() (Committed, error) { return store.Save(forward, "Forward", 0) },
		KindProcess:   func() (Committed, error) { return store.SaveSettings(first, Settings{Hidden: true}, 0) },
	} {
		committed, err := create()
		entry, found := held(committed.View, committed.Subject)
		if err != nil || !found || entry.Kind != step || entry.Revision != committed.View.Revision || !nameIDPattern.MatchString(committed.Subject) {
			t.Fatal("a create did not name the entry it made:", step, err)
		}
		same("create "+string(step), committed)
		created[step] = committed
	}
	if created[KindScheduled].Subject == created[KindRoute].Subject || created[KindRoute].Subject == created[KindProcess].Subject {
		t.Fatal("two creates share a subject")
	}
	// The state an edit returned stays what that edit committed: each create added one entry under one revision, and
	// the later creates did not reach into the earlier copies.
	seen := map[uint64]bool{}
	for kind, committed := range created {
		if len(committed.View.Entries) != int(committed.View.Revision) || seen[committed.View.Revision] {
			t.Fatal("a committed state followed a later edit:", kind)
		}
		seen[committed.View.Revision] = true
	}
	if !seen[1] || !seen[2] || !seen[3] {
		t.Fatal("the three creates did not commit three states")
	}
	revisionOf := func(nameID string) uint64 {
		entry, _ := store.Lookup(nameID)
		return entry.Revision
	}
	jobID, forwardID, programID := created[KindScheduled].Subject, created[KindRoute].Subject, created[KindProcess].Subject
	// A change by record, a rename by ID and a replacement of settings name the entry they addressed.
	for step, edit := range map[string]func() (Committed, string, error){
		"save by record": func() (Committed, string, error) {
			c, err := store.Save(job, "Weekly sync", revisionOf(jobID))
			return c, jobID, err
		},
		"rename": func() (Committed, string, error) {
			c, err := store.Rename(forwardID, "Renamed", revisionOf(forwardID))
			return c, forwardID, err
		},
		"settings by record": func() (Committed, string, error) {
			c, err := store.SaveSettings(first, Settings{Name: "VPN client", Hidden: true}, revisionOf(programID))
			return c, programID, err
		},
		"replace": func() (Committed, string, error) {
			c, err := store.Replace(programID, Settings{Name: "VPN client", Note: "A note"}, revisionOf(programID))
			return c, programID, err
		},
	} {
		before := store.View().Revision
		committed, wanted, err := edit()
		entry, found := held(committed.View, committed.Subject)
		if err != nil || committed.Subject != wanted || !found || entry.Revision != before+1 || committed.View.Revision != before+1 {
			t.Fatal("an edit did not name the entry it changed under its own revision:", step, err)
		}
		same(step, committed)
	}
	// An edit that changes nothing commits nothing new and still names the entry it addressed.
	for step, edit := range map[string]func() (Committed, error){
		"identical name": func() (Committed, error) { return store.Rename(forwardID, " Renamed ", revisionOf(forwardID)) },
		"identical settings": func() (Committed, error) {
			stored, _ := store.Lookup(programID)
			return store.Replace(programID, Settings{Name: stored.Name, Note: stored.Note, Hidden: stored.Hidden}, stored.Revision)
		},
		"identical target": func() (Committed, error) { return store.Reassociate(programID, first, revisionOf(programID)) },
	} {
		before := store.View()
		committed, err := edit()
		if _, found := held(committed.View, committed.Subject); err != nil || !found || committed.View.Revision != before.Revision || !sameEntries(committed.View.Entries, before.Entries) {
			t.Fatal("an edit without a change did not return the unchanged state with its subject:", step, err)
		}
		if step != "identical name" && committed.Subject != programID {
			t.Fatal("an edit without a change named another entry:", step)
		}
	}
	// A reassociation names the entry it moved.
	second := association(KindProcess, "9", "8")
	moved, err := store.Reassociate(programID, second, revisionOf(programID))
	if entry, found := held(moved.View, moved.Subject); err != nil || moved.Subject != programID || !found || entry.Key != second.Key || entry.Revision != moved.View.Revision {
		t.Fatal("a reassociation did not name the entry it moved", err)
	}
	same("reassociate", moved)
	// The copy is detached: changing it changes neither the store nor an earlier copy.
	moved.View.Entries[0].Name = "Changed in the copy"
	if entry, _ := store.Lookup(moved.View.Entries[0].NameID); entry.Name == "Changed in the copy" {
		t.Fatal("the committed state shares its entries with the store")
	}
	// A removal names the entry it removed, which the committed state no longer holds.
	before := store.View()
	removed, err := store.Remove(programID, revisionOf(programID))
	if _, found := held(removed.View, removed.Subject); err != nil || removed.Subject != programID || found || len(removed.View.Entries) != len(before.Entries)-1 || removed.View.Revision != before.Revision+1 {
		t.Fatal("a removal did not name the removed entry or still holds it", err)
	}
	same("remove", removed)
	// A refused edit hands out no state and no subject, whatever the refusal.
	for step, edit := range map[string]func() (Committed, error){
		"stale revision":     func() (Committed, error) { return store.Rename(jobID, "Stale", 1) },
		"removed entry":      func() (Committed, error) { return store.Remove(programID, removed.View.Revision) },
		"empty settings":     func() (Committed, error) { return store.SaveSettings(first, Settings{}, 0) },
		"a name of controls": func() (Committed, error) { return store.Save(job, "a\u202eb", revisionOf(jobID)) },
		"another kind": func() (Committed, error) {
			return store.Replace(jobID, Settings{Name: "Nightly", Hidden: true}, revisionOf(jobID))
		},
		"a named target": func() (Committed, error) { return store.Reassociate(jobID, forward, revisionOf(jobID)) },
	} {
		before := store.View()
		committed, err := edit()
		if err == nil || committed.Subject != "" || committed.View.Available || committed.View.Revision != 0 || committed.View.Entries != nil {
			t.Fatal("a refused edit returned committed state:", step, err)
		}
		if after := store.View(); after.Revision != before.Revision || !sameEntries(after.Entries, before.Entries) {
			t.Fatal("a refused edit changed the store:", step)
		}
	}
	// A write that failed before its rename, and one whose durability is not known, return no state either.
	faults := &seam{Persistence: &memoryDocument{}}
	uncertain := Open(faults, testHost)
	if _, err = uncertain.Save(job, "Nightly sync", 0); err != nil {
		t.Fatal(err)
	}
	faults.before = state.ErrNamesWriteFailed
	if committed, err := uncertain.Save(forward, "Forward", 0); err != ErrWriteFailed || committed.Subject != "" || committed.View.Available {
		t.Fatal("a failed write returned committed state", err)
	}
	faults.before, faults.after = nil, state.ErrNamesUncertain
	if committed, err := uncertain.Save(forward, "Forward", 0); err != ErrWriteUncertain || committed.Subject != "" || committed.View.Available {
		t.Fatal("an uncertain write returned committed state", err)
	}
}

// The resolver serves a hidden choice with its entry and puts the entry's ID
// on a target only where it would put a name there: on every process of a
// matched program. An entry that is unverified, ambiguous or not present is on
// no target, so the page has no process to hide by it.
func TestHiddenChoiceIsServedAndReachesOnlyProvenTargets(t *testing.T) {
	resolver := testResolver()
	entry := processEntry(t, resolver.Resolve(processes(program(hexID("a"), serverPath, workPath)), resolveAt), hexID("a"))
	entry.Name, entry.Hidden = "", true
	carried := func(resolved *Resolved) int {
		count := 0
		for _, target := range targetsOf(resolved, entry) {
			if target.NameID != nil {
				count++
			}
		}
		return count
	}
	// Matched on two workers: both carry the entry, and the name row serves the choice.
	both := resolver.Resolve(processes(program(hexID("a"), serverPath, workPath), program(hexID("b"), serverPath, workPath), program(hexID("c"), "/synthetic/tools/other", workPath)), resolveAt)
	if row := both.Names([]Entry{entry})[0]; row.Resolution != Matched || !row.Hidden || row.Name != "" || carried(both) != 2 {
		t.Fatal("a hidden entry is not served on every process of its program", row.Resolution, carried(both))
	}
	// A dated source keeps the match on dated evidence; the page pauses hiding by the source state.
	dated := processes(program(hexID("a"), serverPath, workPath))
	nativeSource(&dated).Freshness = model.Stale
	if row := resolver.Resolve(dated, resolveAt).Names([]Entry{entry})[0]; row.Resolution != Matched || row.Evidence != EvidenceDated || !row.Hidden {
		t.Fatal("a hidden entry on a dated source is not served as matched on dated evidence", row.Resolution, row.Evidence)
	}
	// Unverified: a process that cannot be read stands beside no keyed candidate.
	unreadable := program(hexID("a"), serverPath, workPath)
	unreadable.CWD, unreadable.CWDReason = nil, model.Pointer("cwd-denied")
	unverified := resolver.Resolve(processes(unreadable), resolveAt)
	if row := unverified.Names([]Entry{entry})[0]; row.Resolution != Unverified || !row.Hidden || carried(unverified) != 0 {
		t.Fatal("an unverified hidden entry reached a target", row.Resolution)
	}
	// Ambiguous: a repeated record ID with the entry's pair, beside a sound third process of the program.
	ambiguous := resolver.Resolve(processes(program(hexID("a"), serverPath, workPath), program(hexID("a"), serverPath, workPath), program(hexID("b"), serverPath, workPath)), resolveAt)
	if row := ambiguous.Names([]Entry{entry})[0]; row.Resolution != Ambiguous || !row.Hidden || carried(ambiguous) != 0 {
		t.Fatal("an ambiguous hidden entry reached a target", row.Resolution)
	}
	// Not present: the program does not run, and another program takes nothing.
	absent := resolver.Resolve(processes(program(hexID("c"), "/synthetic/tools/other", workPath)), resolveAt)
	if row := absent.Names([]Entry{entry})[0]; row.Resolution != NotPresent || !row.Hidden || carried(absent) != 0 {
		t.Fatal("a hidden entry of a program that is not listed reached a target", row.Resolution)
	}
	// Changed: a stored binding that is not the program's. The entry is applied to no process.
	other := entry
	other.Binding = hexID("0")
	changed := resolver.Resolve(processes(program(hexID("a"), serverPath, workPath)), resolveAt)
	if row := changed.Names([]Entry{other})[0]; row.Resolution != Changed || !row.Hidden {
		t.Fatal("a hidden entry with another binding is not served as changed", row.Resolution)
	}
	for _, target := range changed.Targets([]Entry{other}) {
		if target.Kind == KindProcess && target.NameID != nil {
			t.Fatal("a hidden entry with another binding reached a target")
		}
	}
}

func TestVersionOneFileIsReadAndUpgradedByTheFirstEdit(t *testing.T) {
	job := entryJSON(strings.Repeat("1", 32), "scheduled", hexID("a"), hexID("b"), "Nightly <sync>", 2)
	forward := entryJSON(strings.Repeat("2", 32), "route", hexID("c"), hexID("d"), "Forward", 4)
	old := documentJSON(testHost, 5, job, forward)
	file := &counted{memoryDocument: memoryDocument{data: []byte(old)}}
	store := Open(file, testHost)
	view := store.View()
	if !view.Available || !view.Writable || view.Reason != nil || view.Revision != 5 || len(view.Entries) != 2 {
		t.Fatal("a version 1 file was refused", view.Reason)
	}
	for _, entry := range view.Entries {
		if entry.Note != "" || entry.Hidden {
			t.Fatal("a version 1 entry was read with a note or a hidden choice")
		}
	}
	if view.Entries[0].Name != "Nightly <sync>" || view.Entries[0].Revision != 2 || view.Entries[1].Kind != KindRoute || view.Entries[1].Revision != 4 {
		t.Fatal("the version 1 entries were not read as stored")
	}
	// Opening, reading and a refused or unchanged edit write nothing: the file stays version 1.
	expect(t, errOf(store.Save(association(KindScheduled, "a", "b"), "Nightly <sync>", 2)), nil)
	expect(t, errOf(store.SaveSettings(association(KindProcess, "e", "f"), Settings{}, 0)), ErrSettingsEmpty)
	expect(t, errOf(store.Rename(strings.Repeat("1", 32), "Stale", 1)), ErrConflict)
	if file.writes != 0 || string(file.data) != old {
		t.Fatal("a version 1 file was rewritten without an accepted edit")
	}
	// The first accepted edit writes version 2: every entry gains its two members and keeps the rest.
	expect(t, errOf(store.SaveSettings(association(KindProcess, "e", "f"), Settings{Name: "VPN client", Note: "Old product name"}, 0)), nil)
	written := string(file.data)
	if file.writes != 1 || !strings.HasPrefix(written, `{"version":2,"hostId":"synthetic-host","revision":6,`) || strings.Count(written, `"note":"","hidden":false`) != 2 ||
		!strings.Contains(written, `"name":"VPN client","note":"Old product name","hidden":false,"revision":6`) || !strings.Contains(written, `"name":"Nightly <sync>","note":"","hidden":false,"revision":2,"savedAt":"2026-10-06T09:00:00Z"`) {
		t.Fatal("the first edit did not write version 2:", written)
	}
	upgraded := store.View()
	reopened := Open(&file.memoryDocument, testHost).View()
	if !reopened.Available || reopened.Reason != nil || reopened.Revision != 6 || !sameEntries(reopened.Entries, upgraded.Entries) || len(reopened.Entries) != 3 ||
		!sameEntries(reopened.Entries[:2], view.Entries) {
		t.Fatal("the reopened version 2 file is not equal to the upgraded store", reopened.Reason)
	}
}

func TestVersionTwoFilesOutsideTheFormatAreLeftAlone(t *testing.T) {
	job := entryJSON2(strings.Repeat("1", 32), "scheduled", hexID("a"), hexID("b"), "Nightly sync", "", 1)
	forward := entryJSON2(strings.Repeat("2", 32), "route", hexID("c"), hexID("d"), "Forward", "", 2)
	process := entryJSON2(strings.Repeat("3", 32), "process", hexID("e"), hexID("f"), "VPN client", "Old product <name>", 3)
	noted := entryJSON2(strings.Repeat("4", 32), "process", hexID("1"), hexID("2"), "", "A note alone", 4)
	valid := documentJSON2(testHost, 4, job, forward, process, noted)
	view := Open(&memoryDocument{data: []byte(valid)}, testHost).View()
	if !view.Available || view.Reason != nil || view.Revision != 4 || len(view.Entries) != 4 || view.Entries[2].Kind != KindProcess || view.Entries[2].Note != "Old product <name>" ||
		view.Entries[3].Name != "" || view.Entries[3].Note != "A note alone" {
		t.Fatal("the baseline version 2 document was not read", view.Reason)
	}
	hidden := func(entry string) string { return strings.Replace(entry, `"hidden":false`, `"hidden":true`, 1) }
	processWith := func(name, note string) string {
		return entryJSON2(strings.Repeat("3", 32), "process", hexID("e"), hexID("f"), name, note, 3)
	}
	// A hidden choice on a process entry is read and served: beside a name and
	// a note, and alone. Opening writes nothing.
	for name, entries := range map[string][]string{
		"beside a name and a note": {job, forward, hidden(process), noted},
		"alone":                    {job, forward, hidden(processWith("", "")), noted},
	} {
		content := documentJSON2(testHost, 4, entries...)
		file := &counted{memoryDocument: memoryDocument{data: []byte(content)}}
		chosen := Open(file, testHost).View()
		if !chosen.Available || !chosen.Writable || chosen.Reason != nil || chosen.Revision != 4 || len(chosen.Entries) != 4 || !chosen.Entries[2].Hidden || chosen.Entries[2].Kind != KindProcess ||
			chosen.Entries[0].Hidden || chosen.Entries[1].Hidden || chosen.Entries[3].Hidden || file.writes != 0 || string(file.data) != content {
			t.Fatal("a version 2 file with a hidden choice on a process entry was not read as stored:", name, chosen.Reason)
		}
		if name == "alone" && (chosen.Entries[2].Name != "" || chosen.Entries[2].Note != "") {
			t.Fatal("a hidden choice alone was read with a name or a note")
		}
		// The resolver serves the choice with the entry, whatever the entry resolves to.
		envelope, err := testResolver().Resolve(processes(), resolveAt).Envelope(chosen, 1<<20)
		if err != nil || len(envelope.Names) != 4 || !envelope.Names[2].Hidden || envelope.Names[0].Hidden || envelope.Names[1].Hidden || envelope.Names[3].Hidden {
			t.Fatal("the envelope does not serve the hidden choice of the process entry alone:", name, err)
		}
	}
	for _, test := range []struct {
		name, content string
		reason        Reason
	}{
		{"version 3", strings.Replace(valid, `"version":2`, `"version":3`, 1), ReasonNewerVersion},
		{"version 3 of another shape", `{"version":3,"hostId":"synthetic-host","programs":{}}`, ReasonNewerVersion},
		{"version 0", strings.Replace(valid, `"version":2`, `"version":0`, 1), ReasonMalformed},
		// A hidden choice belongs to a process entry alone.
		{"hidden true on a scheduled entry", documentJSON2(testHost, 4, hidden(job), forward, process), ReasonMalformed},
		{"hidden true on a route entry", documentJSON2(testHost, 4, job, hidden(forward), process), ReasonMalformed},
		{"hidden true on a scheduled entry beside a hidden process entry", documentJSON2(testHost, 4, hidden(job), forward, hidden(process)), ReasonMalformed},
		{"hidden as a string", documentJSON2(testHost, 4, strings.Replace(process, `"hidden":false`, `"hidden":"false"`, 1)), ReasonMalformed},
		{"hidden as a number", documentJSON2(testHost, 4, strings.Replace(process, `"hidden":false`, `"hidden":0`, 1)), ReasonMalformed},
		{"hidden as null", documentJSON2(testHost, 4, strings.Replace(process, `"hidden":false`, `"hidden":null`, 1)), ReasonMalformed},
		{"a process entry with name and note empty", documentJSON2(testHost, 4, processWith("", "")), ReasonMalformed},
		{"a scheduled entry with a note", documentJSON2(testHost, 4, entryJSON2(strings.Repeat("1", 32), "scheduled", hexID("a"), hexID("b"), "Nightly sync", "A note", 1)), ReasonMalformed},
		{"a route entry with a note", documentJSON2(testHost, 4, entryJSON2(strings.Repeat("2", 32), "route", hexID("c"), hexID("d"), "Forward", "A note", 2)), ReasonMalformed},
		{"a scheduled entry without a name", documentJSON2(testHost, 4, entryJSON2(strings.Repeat("1", 32), "scheduled", hexID("a"), hexID("b"), "", "", 1)), ReasonMalformed},
		{"an entry with an unknown member", documentJSON2(testHost, 4, strings.Replace(process, `"kind"`, `"path":"/synthetic","kind"`, 1)), ReasonMalformed},
		{"an entry without a note", documentJSON2(testHost, 4, strings.Replace(process, `"note":"Old product <name>",`, "", 1)), ReasonMalformed},
		{"an entry without hidden", documentJSON2(testHost, 4, strings.Replace(process, `"hidden":false,`, "", 1)), ReasonMalformed},
		{"an entry in the version 1 form", documentJSON2(testHost, 4, entryJSON(strings.Repeat("1", 32), "scheduled", hexID("a"), hexID("b"), "Nightly sync", 1)), ReasonMalformed},
		{"a version 1 file with a version 2 entry", documentJSON(testHost, 4, job), ReasonMalformed},
		{"a note as a number", documentJSON2(testHost, 4, strings.Replace(process, `"note":"Old product <name>"`, `"note":7`, 1)), ReasonMalformed},
		{"a note of two lines", documentJSON2(testHost, 4, processWith("VPN client", "two\nlines")), ReasonMalformed},
		{"a note that is not trimmed", documentJSON2(testHost, 4, processWith("VPN client", " padded")), ReasonMalformed},
		{"a note beyond its bytes", documentJSON2(testHost, 4, processWith("VPN client", strings.Repeat("a", MaxNoteBytes+1))), ReasonMalformed},
		{"a note with a direction override", documentJSON2(testHost, 4, processWith("VPN client", "a\u202eb")), ReasonMalformed},
		{"a process name that is not trimmed", documentJSON2(testHost, 4, processWith("VPN client ", "")), ReasonMalformed},
		{"two process entries with one key", documentJSON2(testHost, 4, process, entryJSON2(strings.Repeat("4", 32), "process", hexID("e"), hexID("2"), "Twice", "", 4)), ReasonMalformed},
	} {
		t.Run(test.name, func(t *testing.T) {
			file := &memoryDocument{data: []byte(test.content)}
			store := Open(file, testHost)
			view := store.View()
			if view.Available || view.Writable || !view.Persistent || view.Reason == nil || *view.Reason != test.reason || view.Revision != 0 || len(view.Entries) != 0 {
				t.Fatal("the document was not refused with its reason", view.Reason)
			}
			expect(t, errOf(store.SaveSettings(association(KindProcess, "9", "9"), Settings{Name: "New"}, 0)), ErrUnavailable)
			expect(t, errOf(store.Replace(strings.Repeat("3", 32), Settings{Name: "New"}, 3)), ErrUnavailable)
			expect(t, errOf(store.Remove(strings.Repeat("3", 32), 3)), ErrUnavailable)
			if string(file.data) != test.content {
				t.Fatal("a refused document was rewritten")
			}
		})
	}
	// The same key under two kinds is two entries, as the kind is part of an identity.
	if view = Open(&memoryDocument{data: []byte(documentJSON2(testHost, 4, job, entryJSON2(strings.Repeat("3", 32), "process", hexID("a"), hexID("b"), "Same digits", "", 3)))}, testHost).View(); !view.Available || len(view.Entries) != 2 {
		t.Fatal("entries of two kinds were held to one key", view.Reason)
	}
}

func TestProcessEntriesAreHeldToThePerKindAndTheFileLimit(t *testing.T) {
	// The largest process entry the format takes.
	name, note := strings.Repeat("n", MaxNameBytes), strings.Repeat("o", MaxNoteBytes)
	rows := make([]string, MaxPerKind)
	for i := range rows {
		rows[i] = entryJSON2(fmt.Sprintf("%032x", i+1), "process", fmt.Sprintf("%064x", i+1), hexID("b"), name, note, uint64(i+1))
	}
	full := &memoryDocument{data: []byte(documentJSON2(testHost, MaxPerKind, rows...))}
	if len(full.data) >= state.NamesSizeLimit {
		t.Fatal("a full process kind alone exceeds the file limit")
	}
	store := Open(full, testHost)
	if view := store.View(); !view.Available || len(view.Entries) != MaxPerKind {
		t.Fatal("a full process kind was not read", view.Reason)
	}
	stored := string(full.data)
	expect(t, errOf(store.SaveSettings(association(KindProcess, "a", "b"), Settings{Name: "One more"}, 0)), ErrEntryLimit)
	if view := store.View(); len(view.Entries) != MaxPerKind || view.Revision != MaxPerKind || string(full.data) != stored {
		t.Fatal("a save beyond the per-kind limit changed the store")
	}
	over := append(rows, entryJSON2(fmt.Sprintf("%032x", MaxPerKind+1), "process", fmt.Sprintf("%064x", MaxPerKind+1), hexID("b"), name, note, MaxPerKind+1))
	if view := Open(&memoryDocument{data: []byte(documentJSON2(testHost, MaxPerKind+1, over...))}, testHost).View(); view.Available || *view.Reason != ReasonMalformed {
		t.Fatal("a file beyond the process entry limit was read")
	}

	// The file limit: scheduled entries fill what the process kind leaves, and
	// the next edit that would pass 2 MiB is refused whole.
	revision := uint64(MaxPerKind)
	filler := strings.Repeat("s", MaxNameBytes)
	// The written document ends with a line feed, and each further entry costs its separator.
	size := len(full.data) + 1
	for {
		row := entryJSON2(fmt.Sprintf("%032x", revision+1), "scheduled", fmt.Sprintf("%064x", revision+1), hexID("c"), filler, "", revision+1)
		if size+len(row)+1 > state.NamesSizeLimit {
			break
		}
		rows, revision, size = append(rows, row), revision+1, size+len(row)+1
	}
	if len(rows) >= 2*MaxPerKind || len(rows) == MaxPerKind {
		t.Fatal("the scheduled kind does not fill the file to its limit")
	}
	near := &memoryDocument{data: []byte(documentJSON2(testHost, revision, rows...))}
	store = Open(near, testHost)
	before := store.View()
	if !before.Available || len(before.Entries) != len(rows) || len(near.data)+1 != size {
		t.Fatal("the document near the file limit was not read", before.Reason)
	}
	stored = string(near.data)
	expect(t, errOf(store.Save(association(KindScheduled, "d", "e"), filler, 0)), ErrEntryLimit)
	if view := store.View(); view.Revision != revision || len(view.Entries) != len(rows) || string(near.data) != stored {
		t.Fatal("a save beyond the file limit changed the store")
	}
	// An edit that fits is still taken: removing an entry makes room.
	expect(t, errOf(store.Remove(fmt.Sprintf("%032x", 1), 1)), nil)
	expect(t, errOf(store.SaveSettings(association(KindProcess, "a", "b"), Settings{Name: "Fits now"}, 0)), nil)
	if len(near.data) > state.NamesSizeLimit {
		t.Fatal("the stored document exceeds the file limit")
	}
}

func TestProcessEditsAndWriteFailures(t *testing.T) {
	file := &memoryDocument{}
	faulty := &seam{Persistence: file}
	store := Open(faulty, testHost)
	first, second := association(KindProcess, "a", "b"), association(KindProcess, "c", "d")
	expect(t, errOf(store.SaveSettings(first, Settings{Name: "Kept", Note: "Kept note"}, 0)), nil)
	kept := store.View()
	stored := string(file.data)
	// A failure before the rename: nothing changed on disk or in memory.
	faulty.before = state.ErrNamesWriteFailed
	expect(t, errOf(store.SaveSettings(second, Settings{Note: "Lost"}, 0)), ErrWriteFailed)
	expect(t, errOf(store.SaveSettings(first, Settings{Name: "Lost", Note: "Kept note"}, 1)), ErrWriteFailed)
	expect(t, errOf(store.Replace(kept.Entries[0].NameID, Settings{Note: "Lost"}, 1)), ErrWriteFailed)
	expect(t, errOf(store.Reassociate(kept.Entries[0].NameID, second, 1)), ErrWriteFailed)
	expect(t, errOf(store.Remove(kept.Entries[0].NameID, 1)), ErrWriteFailed)
	if view := store.View(); !view.Available || !view.Writable || view.Reason != nil || view.Revision != 1 || !sameEntries(view.Entries, kept.Entries) || string(file.data) != stored {
		t.Fatal("a failed write changed what the store serves or holds")
	}
	faulty.before = nil
	expect(t, errOf(store.SaveSettings(second, Settings{Note: "Next"}, 0)), nil)
	if view := store.View(); view.Revision != 2 || view.Entries[1].Note != "Next" || view.Entries[1].Revision != 2 {
		t.Fatal("the store did not recover after the failed write")
	}
	// An uncertain write: the new content is what the document shows, memory
	// follows it, and no further edit is taken.
	faulty.after = state.ErrNamesUncertain
	expect(t, errOf(store.Replace(kept.Entries[0].NameID, Settings{Name: "Visible", Note: "Kept note"}, 1)), ErrWriteUncertain)
	faulty.after = nil
	view := store.View()
	if !view.Available || view.Writable || view.Reason == nil || *view.Reason != ReasonDurabilityUncertain || view.Revision != 3 || view.Entries[0].Name != "Visible" || view.Entries[0].Note != "Kept note" {
		t.Fatal("memory was not reconciled with the visible document", view.Reason)
	}
	expect(t, errOf(store.SaveSettings(association(KindProcess, "e", "f"), Settings{Name: "Refused"}, 0)), ErrUnavailable)
	expect(t, errOf(store.Replace(kept.Entries[0].NameID, Settings{Name: "Refused"}, 3)), ErrUnavailable)
	expect(t, errOf(store.Remove(kept.Entries[0].NameID, 3)), ErrUnavailable)
	if reopened := Open(file, testHost).View(); !reopened.Writable || reopened.Reason != nil || !sameEntries(reopened.Entries, view.Entries) {
		t.Fatal("a reopened store does not take edits on the visible content")
	}
}

// A names file edited by hand can hold a process entry whose key is a
// program's and whose binding is another valid digest. Key and binding are
// derived from the same two fields, so nothing else produces this. The entry
// then resolves as changed, also while every process is fully identified: it
// is applied to no process, and only an explicit choice repairs it.
func TestProcessEntryWithAnotherBindingIsChangedAndAppliedToNoProcess(t *testing.T) {
	resolver := testResolver()
	snapshot := processes(program(hexID("a"), serverPath, workPath), program(hexID("b"), serverPath, workPath), program(hexID("c"), "/synthetic/tools/other", workPath))
	resolved := resolver.Resolve(snapshot, resolveAt)
	sound := processEntry(t, resolved, hexID("a"))
	edited := sound
	edited.Binding = hexID("9")
	if !digestPattern.MatchString(edited.Binding) || edited.Binding == sound.Binding || edited.Key != sound.Key {
		t.Fatal("the synthetic entry is not the program's key with another valid binding")
	}
	// The file reader takes such an entry: a digest is all it can check.
	file := &memoryDocument{data: []byte(documentJSON2(testHost, 1, entryJSON2(edited.NameID, "process", edited.Key, edited.Binding, "VPN client", "A note", 1)))}
	store := Open(file, testHost)
	view := store.View()
	if !view.Available || len(view.Entries) != 1 || view.Entries[0].Binding != edited.Binding {
		t.Fatal("the hand-edited file was not read", view.Reason)
	}
	row := resolved.Names(view.Entries)[0]
	if row.Resolution != Changed || row.Evidence != EvidenceCurrent || row.Record != nil || len(row.CandidateIDs) != 2 || row.CandidateIDs[0] != hexID("a") || row.CandidateIDs[1] != hexID("b") {
		t.Fatal("an entry with another binding is not changed with the processes at its place", row.Resolution, row.CandidateIDs)
	}
	// Nothing was unreadable here: the entry is not unverified, and no target carries it.
	for _, target := range targetsOf(resolved, view.Entries...) {
		if !target.Nameable || target.Reason != nil || target.NameID != nil || target.Key == nil {
			t.Fatal("a fully identified process lost its identity or took the entry", target.RecordID)
		}
	}
	// One process of the program alone gives the same resolution.
	if row = resolver.Resolve(processes(program(hexID("a"), serverPath, workPath)), resolveAt).Names(view.Entries)[0]; row.Resolution != Changed || len(row.CandidateIDs) != 1 {
		t.Fatal("a single process with another binding is not changed", row.Resolution)
	}
	// The same entry with its own binding is matched: the binding alone decides.
	if row = resolved.Names([]Entry{sound})[0]; row.Resolution != Matched {
		t.Fatal("the sound entry is not matched", row.Resolution)
	}
	// A save for the program is never taken over the mismatch, and no second entry is created beside it.
	target, _ := resolved.Find(KindProcess, hexID("b"))
	association := Association{Kind: KindProcess, Key: *target.Key, Binding: *target.Binding}
	expect(t, errOf(store.SaveSettings(association, Settings{Name: "Taken over"}, 1)), ErrNeedsReassociation)
	expect(t, errOf(store.SaveSettings(association, Settings{Name: "Second"}, 0)), ErrConflict)
	if after := store.View(); after.Revision != 1 || after.Entries[0].Name != "VPN client" || after.Entries[0].Binding != edited.Binding {
		t.Fatal("a refused save changed the hand-edited entry")
	}
	// The user's choice of the program repairs the binding and keeps name and note; the settings can also be replaced or removed by ID.
	expect(t, errOf(store.Replace(edited.NameID, Settings{Name: "VPN client", Note: "Another note"}, 1)), nil)
	expect(t, errOf(store.Reassociate(edited.NameID, association, 2)), nil)
	repaired := store.View().Entries[0]
	if repaired.Binding != sound.Binding || repaired.Key != sound.Key || repaired.Name != "VPN client" || repaired.Note != "Another note" || repaired.Revision != 3 {
		t.Fatal("the explicit choice did not repair the binding", repaired)
	}
	row = resolved.Names([]Entry{repaired})[0]
	targets := targetsOf(resolved, repaired)
	if row.Resolution != Matched || len(row.CandidateIDs) != 0 || targets[0].NameID == nil || targets[1].NameID == nil || targets[2].NameID != nil {
		t.Fatal("the repaired entry is not matched to both processes of its program", row.Resolution)
	}
}
