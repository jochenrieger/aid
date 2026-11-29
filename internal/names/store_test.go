package names

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/state"
)

const testHost = "synthetic-host"

// memoryDocument is a Persistence that keeps the document in memory.
type memoryDocument struct{ data []byte }

func (m *memoryDocument) Load() ([]byte, bool, error) {
	return m.data, m.data != nil, nil
}

func (m *memoryDocument) Replace(content []byte) error {
	m.data = append([]byte{}, content...)
	return nil
}

// seam puts the faults of a storage layer in front of a Persistence: a write
// that fails before anything changed, a write that is visible but reported
// uncertain, and a document that cannot be read back.
type seam struct {
	Persistence
	before     error
	after      error
	unreadable bool
}

func (s *seam) Load() ([]byte, bool, error) {
	if s.unreadable {
		return nil, false, state.ErrNamesUnreadable
	}
	return s.Persistence.Load()
}

func (s *seam) Replace(content []byte) error {
	if s.before != nil {
		return s.before
	}
	if err := s.Persistence.Replace(content); err != nil {
		return err
	}
	return s.after
}

// namesDirectory is an existing private directory in the test's own
// temporary directory, as the state package leaves one behind.
func namesDirectory(t *testing.T) string {
	t.Helper()
	if !state.NamesPersistent() {
		t.Skip("names persist on darwin only")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "state")
	if err = os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func association(kind Kind, key, binding string) Association {
	return Association{Kind: kind, Key: hexID(key), Binding: hexID(binding)}
}

func expect(t *testing.T, got, want error) {
	t.Helper()
	if got != want {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// errOf is the outcome of an edit for the cases that read the store's state
// through View afterwards. A refused edit must hand out no committed state.
func errOf(committed Committed, err error) error {
	if err != nil && (committed.Subject != "" || committed.View.Available || committed.View.Revision != 0 || len(committed.View.Entries) != 0) {
		panic("a refused edit returned committed state")
	}
	if err == nil && (committed.Subject == "" || !committed.View.Available) {
		panic("an accepted edit returned no committed state")
	}
	return err
}

func entryJSON(nameID, kind, key, binding, name string, revision uint64) string {
	return fmt.Sprintf(`{"nameId":%q,"kind":%q,"key":%q,"binding":%q,"name":%q,"revision":%d,"savedAt":"2026-10-06T09:00:00Z"}`, nameID, kind, key, binding, name, revision)
}

func documentJSON(host string, revision uint64, entries ...string) string {
	return fmt.Sprintf(`{"version":1,"hostId":%q,"revision":%d,"entries":[%s]}`, host, revision, strings.Join(entries, ","))
}

// entryJSON2 and documentJSON2 are the version 2 forms: every entry carries a
// note and a hidden choice.
func entryJSON2(nameID, kind, key, binding, name, note string, revision uint64) string {
	return fmt.Sprintf(`{"nameId":%q,"kind":%q,"key":%q,"binding":%q,"name":%q,"note":%q,"hidden":false,"revision":%d,"savedAt":"2026-10-06T09:00:00Z"}`, nameID, kind, key, binding, name, note, revision)
}

func documentJSON2(host string, revision uint64, entries ...string) string {
	return fmt.Sprintf(`{"version":2,"hostId":%q,"revision":%d,"entries":[%s]}`, host, revision, strings.Join(entries, ","))
}

func sameEntries(a, b []Entry) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].NameID != b[i].NameID || a[i].Kind != b[i].Kind || a[i].Key != b[i].Key || a[i].Binding != b[i].Binding || a[i].Name != b[i].Name || a[i].Note != b[i].Note || a[i].Hidden != b[i].Hidden || a[i].Revision != b[i].Revision || !a[i].SavedAt.Equal(b[i].SavedAt) {
			return false
		}
	}
	return true
}

func TestRevisionsAreGlobalAndNeverReused(t *testing.T) {
	store := OpenMemory(testHost)
	first := association(KindScheduled, "a", "b")
	expect(t, errOf(store.Save(first, "  Nightly sync ", 0)), nil)
	view := store.View()
	if !view.Available || !view.Writable || view.Persistent || view.Reason != nil || view.Revision != 1 || len(view.Entries) != 1 {
		t.Fatal("the memory store did not take the first name")
	}
	created := view.Entries[0]
	if created.Revision != 1 || created.Name != "Nightly sync" || !nameIDPattern.MatchString(created.NameID) || created.Key != first.Key || created.Binding != first.Binding || created.SavedAt.IsZero() {
		t.Fatal("the created entry is not what was saved", created)
	}
	// A create where an entry exists, a stale revision and the same text.
	expect(t, errOf(store.Save(first, "Other", 0)), ErrConflict)
	expect(t, errOf(store.Save(first, "Other", 7)), ErrConflict)
	expect(t, errOf(store.Save(first, "Nightly sync", 1)), nil)
	if store.View().Revision != 1 {
		t.Fatal("saving the same text advanced the revision")
	}
	expect(t, errOf(store.Save(first, "Renamed", 1)), nil)
	expect(t, errOf(store.Save(first, "Stale", 1)), ErrConflict)
	if view = store.View(); view.Revision != 2 || view.Entries[0].Revision != 2 || view.Entries[0].Name != "Renamed" || view.Entries[0].NameID != created.NameID {
		t.Fatal("the rename did not take the new global revision")
	}
	// Removal advances and keeps the global revision with no entry left.
	expect(t, errOf(store.Remove(created.NameID, 1)), ErrConflict)
	expect(t, errOf(store.Remove(created.NameID, 2)), nil)
	if view = store.View(); view.Revision != 3 || len(view.Entries) != 0 {
		t.Fatal("the removal did not advance the retained revision")
	}
	// The recreated entry cannot be mistaken for the removed one: a form of
	// the old entry is refused whatever it asks for.
	expect(t, errOf(store.Save(first, "Again", 0)), nil)
	recreated := store.View().Entries[0]
	if recreated.Revision != 4 || recreated.NameID == created.NameID {
		t.Fatal("the recreated entry reused a revision or an ID", recreated)
	}
	for _, stale := range []uint64{1, 2, 3} {
		expect(t, errOf(store.Save(first, "Stale", stale)), ErrConflict)
		expect(t, errOf(store.Rename(created.NameID, "Stale", stale)), ErrConflict)
		expect(t, errOf(store.Remove(created.NameID, stale)), ErrConflict)
		expect(t, errOf(store.Reassociate(created.NameID, first, stale)), ErrConflict)
	}
	// Another binding under the key is never taken over by a save.
	changed := association(KindScheduled, "a", "c")
	expect(t, errOf(store.Save(changed, "Again", 4)), ErrNeedsReassociation)
	expect(t, errOf(store.Save(changed, "Again", 0)), ErrConflict)
	expect(t, errOf(store.Reassociate(recreated.NameID, changed, 4)), nil)
	if view = store.View(); view.Revision != 5 || view.Entries[0].Revision != 5 || view.Entries[0].Binding != changed.Binding || view.Entries[0].Name != "Again" {
		t.Fatal("the reassociation did not take the new global revision")
	}
	expect(t, errOf(store.Reassociate(recreated.NameID, changed, 5)), nil)
	if store.View().Revision != 5 {
		t.Fatal("reassociating to the same target advanced the revision")
	}
	// A target another entry names, and a target of another kind.
	second := association(KindScheduled, "d", "e")
	expect(t, errOf(store.Save(second, "Second", 0)), nil)
	expect(t, errOf(store.Reassociate(recreated.NameID, second, 5)), ErrTargetNamed)
	expect(t, errOf(store.Reassociate(recreated.NameID, association(KindRoute, "d", "e"), 5)), ErrKindMismatch)
	expect(t, errOf(store.Reassociate(recreated.NameID, association(KindScheduled, "f", "f"), 5)), nil)
	expect(t, errOf(store.Save(association(KindRoute, "d", "e"), "Line\nbreak", 0)), ErrNameInvalid)
	expect(t, errOf(store.Rename(recreated.NameID, "  ", 7)), ErrNameInvalid)
	if view = store.View(); view.Revision != 7 || len(view.Entries) != 2 {
		t.Fatal("a refused edit changed the store", view.Revision)
	}
	if entry, found := store.Lookup(recreated.NameID); !found || entry.Revision != 7 || entry.Key != hexID("f") {
		t.Fatal("the entry cannot be looked up by its ID")
	}
	store.Close()
	expect(t, errOf(store.Save(second, "Late", 6)), ErrUnavailable)
	if view = store.View(); !view.Available || view.Writable || len(view.Entries) != 2 {
		t.Fatal("a closed store stopped serving its names")
	}
}

func TestConcurrentCreatesOfOneKeyYieldOneEntry(t *testing.T) {
	store := OpenMemory(testHost)
	target := association(KindRoute, "a", "b")
	results := make([]error, 16)
	var group sync.WaitGroup
	for i := range results {
		group.Add(1)
		go func() {
			defer group.Done()
			results[i] = errOf(store.Save(target, fmt.Sprintf("Name %d", i), 0))
		}()
	}
	group.Wait()
	created := 0
	for _, err := range results {
		if err == nil {
			created++
		} else if err != ErrConflict {
			t.Fatal(err)
		}
	}
	if view := store.View(); created != 1 || len(view.Entries) != 1 || view.Revision != 1 || view.Entries[0].Revision != 1 {
		t.Fatal("competing creates did not yield exactly one entry", created)
	}
}

func TestLimitsRefuseAnEditAndKeepTheStore(t *testing.T) {
	rows := make([]string, MaxPerKind)
	for i := range rows {
		rows[i] = entryJSON(fmt.Sprintf("%032x", i+1), "scheduled", fmt.Sprintf("%064x", i+1), hexID("b"), "Synthetic name", uint64(i+1))
	}
	full := &memoryDocument{data: []byte(documentJSON(testHost, MaxPerKind, rows...))}
	store := Open(full, testHost)
	if view := store.View(); !view.Available || len(view.Entries) != MaxPerKind || view.Revision != MaxPerKind {
		t.Fatal("a full kind was not read", view.Reason)
	}
	expect(t, errOf(store.Save(association(KindScheduled, "a", "b"), "One more", 0)), ErrEntryLimit)
	expect(t, errOf(store.Save(association(KindRoute, "a", "b"), "Other kind", 0)), nil)
	if view := store.View(); len(view.Entries) != MaxPerKind+1 || view.Revision != MaxPerKind+1 {
		t.Fatal("the other kind was held to the full one's limit")
	}
	// One entry more than the limit in a file is outside the format.
	over := append(rows, entryJSON(fmt.Sprintf("%032x", MaxPerKind+1), "scheduled", fmt.Sprintf("%064x", MaxPerKind+1), hexID("b"), "Synthetic name", MaxPerKind+1))
	if view := Open(&memoryDocument{data: []byte(documentJSON(testHost, MaxPerKind+1, over...))}, testHost).View(); view.Available || *view.Reason != ReasonMalformed {
		t.Fatal("a file beyond the entry limit was read")
	}
	// The last revision is never wrapped or reused.
	exhausted := Open(&memoryDocument{data: []byte(documentJSON(testHost, MaxRevision))}, testHost)
	if view := exhausted.View(); !view.Available || view.Revision != MaxRevision {
		t.Fatal("a document at the last revision was not read")
	}
	expect(t, errOf(exhausted.Save(association(KindRoute, "a", "b"), "Late", 0)), ErrRevisionLimit)
}

func TestFilesOutsideTheFormatLeaveNamesUnavailableAndUnchanged(t *testing.T) {
	valid := entryJSON(strings.Repeat("1", 32), "scheduled", hexID("a"), hexID("b"), "Nightly sync", 2)
	if view := Open(&memoryDocument{data: []byte(documentJSON(testHost, 3, valid))}, testHost).View(); !view.Available || view.Reason != nil || view.Revision != 3 || len(view.Entries) != 1 || view.Entries[0].Name != "Nightly sync" {
		t.Fatal("the baseline document was not read")
	}
	other := entryJSON(strings.Repeat("2", 32), "route", hexID("c"), hexID("d"), "Forward", 1)
	for _, test := range []struct {
		name, content string
		reason        Reason
	}{
		{"no JSON", "names", ReasonMalformed},
		{"empty file", "", ReasonMalformed},
		{"array", "[]", ReasonMalformed},
		{"another installation", documentJSON("other-host", 3, valid), ReasonForeignHost},
		{"newer version", `{"version":3,"hostId":"synthetic-host","revision":3,"entries":[],"devices":[]}`, ReasonNewerVersion},
		{"version 2 with an unknown member", `{"version":2,"hostId":"synthetic-host","revision":3,"entries":[],"devices":[]}`, ReasonMalformed},
		{"version zero", `{"version":0,"hostId":"synthetic-host","revision":3,"entries":[]}`, ReasonMalformed},
		{"version as text", `{"version":"1","hostId":"synthetic-host","revision":3,"entries":[]}`, ReasonMalformed},
		{"unknown member", `{"version":1,"hostId":"synthetic-host","revision":3,"entries":[],"token":"x"}`, ReasonMalformed},
		{"missing member", `{"version":1,"hostId":"synthetic-host","entries":[]}`, ReasonMalformed},
		{"repeated member", `{"version":1,"hostId":"synthetic-host","revision":3,"revision":4,"entries":[]}`, ReasonMalformed},
		{"null entries", `{"version":1,"hostId":"synthetic-host","revision":3,"entries":null}`, ReasonMalformed},
		{"unsafe revision", `{"version":1,"hostId":"synthetic-host","revision":9007199254740992,"entries":[]}`, ReasonMalformed},
		{"trailing content", documentJSON(testHost, 3, valid) + "{}", ReasonMalformed},
		{"entry with an unknown member", documentJSON(testHost, 3, strings.Replace(valid, `"kind"`, `"label":"x","kind"`, 1)), ReasonMalformed},
		{"entry with a repeated member", documentJSON(testHost, 3, strings.Replace(valid, `"kind"`, `"name":"x","kind"`, 1)), ReasonMalformed},
		{"repeated name ID", documentJSON(testHost, 3, valid, strings.Replace(other, strings.Repeat("2", 32), strings.Repeat("1", 32), 1)), ReasonMalformed},
		{"repeated key", documentJSON(testHost, 3, valid, entryJSON(strings.Repeat("2", 32), "scheduled", hexID("a"), hexID("d"), "Twice", 1)), ReasonMalformed},
		{"repeated revision", documentJSON(testHost, 3, valid, entryJSON(strings.Repeat("2", 32), "route", hexID("c"), hexID("d"), "Forward", 2)), ReasonMalformed},
		{"entry revision above the global one", documentJSON(testHost, 1, valid), ReasonMalformed},
		{"entry revision zero", documentJSON(testHost, 3, entryJSON(strings.Repeat("1", 32), "scheduled", hexID("a"), hexID("b"), "Nightly sync", 0)), ReasonMalformed},
		{"a process entry in a version 1 file", documentJSON(testHost, 3, entryJSON(strings.Repeat("1", 32), "process", hexID("a"), hexID("b"), "Nightly sync", 2)), ReasonMalformed},
		{"unknown kind", documentJSON(testHost, 3, entryJSON(strings.Repeat("1", 32), "container", hexID("a"), hexID("b"), "Nightly sync", 2)), ReasonMalformed},
		{"key that is no digest", documentJSON(testHost, 3, entryJSON(strings.Repeat("1", 32), "scheduled", "synthetic.sync.plist", hexID("b"), "Nightly sync", 2)), ReasonMalformed},
		{"name with a control character", documentJSON(testHost, 3, entryJSON(strings.Repeat("1", 32), "scheduled", hexID("a"), hexID("b"), "Nightly\nsync", 2)), ReasonMalformed},
		{"name that is not trimmed", documentJSON(testHost, 3, entryJSON(strings.Repeat("1", 32), "scheduled", hexID("a"), hexID("b"), " Nightly sync", 2)), ReasonMalformed},
		{"save time that is no time", documentJSON(testHost, 3, strings.Replace(valid, "2026-10-06T09:00:00Z", "yesterday", 1)), ReasonMalformed},
	} {
		t.Run(test.name, func(t *testing.T) {
			file := &memoryDocument{data: []byte(test.content)}
			store := Open(file, testHost)
			view := store.View()
			if view.Available || view.Writable || !view.Persistent || view.Reason == nil || *view.Reason != test.reason || view.Revision != 0 || len(view.Entries) != 0 {
				t.Fatal("the document was not refused with its reason", view.Reason)
			}
			expect(t, errOf(store.Save(association(KindRoute, "e", "f"), "New", 0)), ErrUnavailable)
			expect(t, errOf(store.Remove(strings.Repeat("1", 32), 2)), ErrUnavailable)
			if string(file.data) != test.content {
				t.Fatal("a refused document was rewritten")
			}
		})
	}
}

func TestFileStoreSurvivesRestartAndKeepsNoObservation(t *testing.T) {
	dir := namesDirectory(t)
	file := filepath.Join(dir, state.NamesName)
	resolver := testResolver()
	snapshot := withProcesses(snapshotOf([]model.LaunchdDefinition{definition(hexID("a"), "sentinel-file.plist", "sentinel.label")}, []model.Exposure{route(hexID("b"), "sentinel-host.example", 8443, "http://sentinel-target:8080")}),
		program(hexID("e"), "/sentinel-tools/sentinel-server", "/sentinel-work"))
	resolved := resolver.Resolve(snapshot, resolveAt)
	store := OpenFile(dir, testHost)
	if view := store.View(); !view.Available || !view.Writable || !view.Persistent || view.Revision != 0 || len(view.Entries) != 0 {
		t.Fatal("an empty state directory is no empty store", view.Reason)
	}
	if _, err := os.Lstat(file); !os.IsNotExist(err) {
		t.Fatal("opening the store created the names file")
	}
	for _, kind := range Kinds {
		recordID := map[Kind]string{KindScheduled: hexID("a"), KindRoute: hexID("b"), KindProcess: hexID("e")}[kind]
		target, found := resolved.Find(kind, recordID)
		if !found || !target.Nameable {
			t.Fatal("no target", kind)
		}
		association := Association{Kind: kind, Key: *target.Key, Binding: *target.Binding}
		if kind == KindProcess {
			expect(t, errOf(store.SaveSettings(association, Settings{Name: "My <own> program", Note: "A note & its \"quotes\""}, 0)), nil)
			continue
		}
		expect(t, errOf(store.Save(association, "My <own> name", 0)), nil)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(file); err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		t.Fatal("the names file is not a private regular file")
	}
	if _, err = os.Lstat(filepath.Join(dir, state.NamesTempName)); !os.IsNotExist(err) {
		t.Fatal("a temp file was left behind")
	}
	// Only the user's own text and keyed digests are kept: no label, filename,
	// route field, observation ID or snapshot identity.
	for _, sentinel := range []string{"sentinel", hexID("a"), hexID("b"), hexID("e"), "instance-one", "launchd", "tailscale", "native", "plist", "http", "/"} {
		if bytes.Contains(data, []byte(sentinel)) {
			t.Fatal("an observation entered the names file:", sentinel)
		}
	}
	if !bytes.Contains(data, []byte(`"name":"My <own> name"`)) || !bytes.Contains(data, []byte(`"hostId":"synthetic-host"`)) || !bytes.Contains(data, []byte(`"version":2`)) ||
		!bytes.Contains(data, []byte(`"name":"My <own> program","note":"A note & its \"quotes\"","hidden":false`)) {
		t.Fatal("the names file does not hold the saved name and note as typed")
	}
	// Every entry is written with a note and with hidden false, whatever its kind.
	if bytes.Count(data, []byte(`"hidden":false`)) != len(Kinds) || bytes.Count(data, []byte(`"note":`)) != len(Kinds) || bytes.Contains(data, []byte(`"hidden":true`)) {
		t.Fatal("an entry was written without its note and hidden members")
	}
	before := store.View()
	store.Close()

	// A restart, and a reboot behind it: every observation ID is new.
	reopened := OpenFile(dir, testHost)
	after := reopened.View()
	if !after.Available || !after.Writable || after.Revision != 3 || !sameEntries(before.Entries, after.Entries) || after.Entries[0].Revision != 1 || after.Entries[1].Revision != 2 ||
		after.Entries[2].Name != "My <own> program" || after.Entries[2].Note != `A note & its "quotes"` || after.Entries[2].Hidden {
		t.Fatal("the names did not survive the restart", after.Reason)
	}
	rebooted := withProcesses(snapshotOf([]model.LaunchdDefinition{definition(hexID("c"), "sentinel-file.plist", "sentinel.label")}, []model.Exposure{route(hexID("d"), "sentinel-host.example", 8443, "http://sentinel-target:8080")}),
		program(hexID("f"), "/sentinel-tools/sentinel-server", "/sentinel-work"))
	rebooted.CollectorInstance = "instance-two"
	for _, row := range resolver.Resolve(rebooted, resolveAt).Names(after.Entries) {
		if row.Resolution != Matched || row.Evidence != EvidenceCurrent {
			t.Fatal("a name did not find its record after the reboot", row.Kind, row.Resolution)
		}
	}
	// A snapshot without the records keeps both names and leaves the file alone.
	absent := resolver.Resolve(withProcesses(snapshotOf(nil, nil)), resolveAt).Names(after.Entries)
	if len(absent) != 3 || absent[0].Resolution != NotPresent || absent[1].Resolution != NotPresent || absent[2].Resolution != NotPresent {
		t.Fatal("an absent record dropped its name")
	}
	if unchanged, err := os.ReadFile(file); err != nil || !bytes.Equal(unchanged, data) {
		t.Fatal("reading and resolving rewrote the names file")
	}
	// The revision outlives the last name and the next restart.
	expect(t, errOf(reopened.Remove(after.Entries[0].NameID, 1)), nil)
	expect(t, errOf(reopened.Remove(after.Entries[1].NameID, 2)), nil)
	expect(t, errOf(reopened.Remove(after.Entries[2].NameID, 3)), nil)
	reopened.Close()
	emptied := OpenFile(dir, testHost)
	if view := emptied.View(); !view.Available || view.Revision != 6 || len(view.Entries) != 0 {
		t.Fatal("the revision did not outlive the last name")
	}
	expect(t, errOf(emptied.Save(association(KindRoute, "e", "f"), "Later", 0)), nil)
	if entry := emptied.View().Entries[0]; entry.Revision != 7 {
		t.Fatal("a name created after the restart reused a revision", entry.Revision)
	}
}

func TestUnusableNamesFilesAreServedAsUnavailableAndLeftAlone(t *testing.T) {
	valid := documentJSON(testHost, 1, entryJSON(strings.Repeat("1", 32), "scheduled", hexID("a"), hexID("b"), "Nightly sync", 1))
	for _, test := range []struct {
		name    string
		content string
		mode    os.FileMode
		reason  Reason
	}{
		{"malformed", `{"version":1`, 0600, ReasonMalformed},
		{"another installation", documentJSON("other-host", 0), 0600, ReasonForeignHost},
		{"newer version", `{"version":3,"names":{}}`, 0600, ReasonNewerVersion},
		{"readable by others", valid, 0644, ReasonUnsafeFile},
		{"beyond the size limit", strings.Repeat(" ", state.NamesSizeLimit+1), 0600, ReasonOversize},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := namesDirectory(t)
			file := filepath.Join(dir, state.NamesName)
			if err := os.WriteFile(file, []byte(test.content), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(file, test.mode); err != nil {
				t.Fatal(err)
			}
			store := OpenFile(dir, testHost)
			if view := store.View(); view.Available || !view.Persistent || view.Reason == nil || *view.Reason != test.reason || len(view.Entries) != 0 {
				t.Fatal("the file was not refused with its reason", view.Reason)
			}
			expect(t, errOf(store.Save(association(KindRoute, "e", "f"), "New", 0)), ErrUnavailable)
			data, err := os.ReadFile(file)
			info, statErr := os.Lstat(file)
			if err != nil || statErr != nil || string(data) != test.content || info.Mode().Perm() != test.mode {
				t.Fatal("a refused names file was changed or repaired")
			}
			if _, err = os.Lstat(filepath.Join(dir, state.NamesTempName)); !os.IsNotExist(err) {
				t.Fatal("a refused write left a temp file")
			}
		})
	}
	t.Run("symbolic link", func(t *testing.T) {
		dir := namesDirectory(t)
		elsewhere := filepath.Join(filepath.Dir(dir), "elsewhere.json")
		if err := os.WriteFile(elsewhere, []byte(valid), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(elsewhere, filepath.Join(dir, state.NamesName)); err != nil {
			t.Fatal(err)
		}
		store := OpenFile(dir, testHost)
		if view := store.View(); view.Available || *view.Reason != ReasonUnsafeFile {
			t.Fatal("a linked names file was followed")
		}
		expect(t, errOf(store.Save(association(KindRoute, "e", "f"), "New", 0)), ErrUnavailable)
		info, err := os.Lstat(filepath.Join(dir, state.NamesName))
		data, readErr := os.ReadFile(elsewhere)
		if err != nil || readErr != nil || info.Mode()&os.ModeSymlink == 0 || string(data) != valid {
			t.Fatal("the link or its target was changed")
		}
	})
}

func TestAWriteThatFailsBeforeItsRenameChangesNothing(t *testing.T) {
	dir := namesDirectory(t)
	file, err := state.OpenNames(dir)
	if err != nil {
		t.Fatal(err)
	}
	faulty := &seam{Persistence: file}
	store := Open(faulty, testHost)
	first, second := association(KindScheduled, "a", "b"), association(KindRoute, "c", "d")
	expect(t, errOf(store.Save(first, "Kept", 0)), nil)
	kept := store.View()
	stored, err := os.ReadFile(filepath.Join(dir, state.NamesName))
	if err != nil {
		t.Fatal(err)
	}
	faulty.before = state.ErrNamesWriteFailed
	expect(t, errOf(store.Save(second, "Lost", 0)), ErrWriteFailed)
	expect(t, errOf(store.Rename(kept.Entries[0].NameID, "Lost", 1)), ErrWriteFailed)
	expect(t, errOf(store.Reassociate(kept.Entries[0].NameID, association(KindScheduled, "e", "f"), 1)), ErrWriteFailed)
	expect(t, errOf(store.Remove(kept.Entries[0].NameID, 1)), ErrWriteFailed)
	if view := store.View(); !view.Available || !view.Writable || view.Reason != nil || view.Revision != 1 || !sameEntries(view.Entries, kept.Entries) {
		t.Fatal("a failed write changed what the store serves")
	}
	if unchanged, err := os.ReadFile(filepath.Join(dir, state.NamesName)); err != nil || !bytes.Equal(unchanged, stored) {
		t.Fatal("a failed write changed the names file")
	}
	// The next write succeeds and takes the next revision, not a skipped one.
	faulty.before = nil
	expect(t, errOf(store.Save(second, "Next", 0)), nil)
	if view := OpenFile(dir, testHost).View(); view.Revision != 2 || len(view.Entries) != 2 || view.Entries[1].Name != "Next" || view.Entries[1].Revision != 2 {
		t.Fatal("the store did not recover after the failed write")
	}
}

func TestAnUncertainWriteIsReconciledAndStopsEdits(t *testing.T) {
	dir := namesDirectory(t)
	file, err := state.OpenNames(dir)
	if err != nil {
		t.Fatal(err)
	}
	faulty := &seam{Persistence: file}
	store := Open(faulty, testHost)
	first, second := association(KindScheduled, "a", "b"), association(KindRoute, "c", "d")
	expect(t, errOf(store.Save(first, "Kept", 0)), nil)
	// The rename happened, the directory sync did not: the new content is
	// what the file shows, so memory follows it and nothing is rolled back.
	faulty.after = state.ErrNamesUncertain
	expect(t, errOf(store.Save(second, "Visible", 0)), ErrWriteUncertain)
	faulty.after = nil
	view := store.View()
	if !view.Available || view.Writable || view.Reason == nil || *view.Reason != ReasonDurabilityUncertain || view.Revision != 2 || len(view.Entries) != 2 || view.Entries[1].Name != "Visible" {
		t.Fatal("memory was not reconciled with the visible file", view.Reason)
	}
	stored, err := os.ReadFile(filepath.Join(dir, state.NamesName))
	if err != nil || !bytes.Contains(stored, []byte("Visible")) {
		t.Fatal("the visible file is not the new content")
	}
	// No further edit until the store is opened again.
	expect(t, errOf(store.Save(association(KindRoute, "e", "f"), "Refused", 0)), ErrUnavailable)
	expect(t, errOf(store.Rename(view.Entries[0].NameID, "Refused", 1)), ErrUnavailable)
	expect(t, errOf(store.Remove(view.Entries[0].NameID, 1)), ErrUnavailable)
	if unchanged, err := os.ReadFile(filepath.Join(dir, state.NamesName)); err != nil || !bytes.Equal(unchanged, stored) {
		t.Fatal("a refused edit changed the names file")
	}
	reopened := OpenFile(dir, testHost)
	if after := reopened.View(); !after.Writable || after.Reason != nil || after.Revision != 2 || !sameEntries(after.Entries, view.Entries) {
		t.Fatal("a reopened store does not take edits on the visible content")
	}
	expect(t, errOf(reopened.Save(association(KindRoute, "e", "f"), "Accepted", 0)), nil)

	// When the file cannot be read back either, nothing is claimed about it.
	blind := &seam{Persistence: &memoryDocument{}}
	lost := Open(blind, testHost)
	blind.after, blind.unreadable = state.ErrNamesUncertain, true
	expect(t, errOf(lost.Save(first, "Unknown", 0)), ErrWriteUncertain)
	if view = lost.View(); view.Available || view.Writable || view.Reason == nil || *view.Reason != ReasonDurabilityUncertain || len(view.Entries) != 0 {
		t.Fatal("an unreadable uncertain write still serves names")
	}
}
