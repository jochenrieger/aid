package workprefs

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/state"
)

// Everything below is authored: identifiers are synthetic and files live in
// the test's own temporary directory. No test reads a real state directory.
const testHost = "synthetic-host"

func prefs(pins ...string) Preferences {
	if pins == nil {
		pins = []string{}
	}
	return Preferences{Pins: pins, View: "compact", Filters: Filters{Group: "favourites"}, CollectionsVersion: 2}
}

// memoryDocument is a Persistence that keeps the document in memory and
// counts its replacements.
type memoryDocument struct {
	data   []byte
	writes int
	before error
	after  error
	lost   bool
}

func (m *memoryDocument) Load() ([]byte, bool, error) {
	if m.lost {
		return nil, false, state.ErrNamesUnreadable
	}
	return m.data, m.data != nil, nil
}

func (m *memoryDocument) Replace(content []byte) error {
	if m.before != nil {
		return m.before
	}
	m.writes++
	m.data = append([]byte{}, content...)
	return m.after
}

func stateDirectory(t *testing.T) string {
	t.Helper()
	if !state.NamesPersistent() {
		t.Skip("the preferences persist on darwin only")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "state")
	if err = os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func save(t *testing.T, s *Store, p Preferences, ifRevision uint64) View {
	t.Helper()
	saved, err := s.Save(p, ifRevision)
	if err != nil {
		t.Fatal("the save was refused", err)
	}
	return saved
}

func TestSaveAdvancesOneRevisionAndRefusesAStaleOne(t *testing.T) {
	s := OpenMemory(testHost)
	if view := s.View(); !view.Available || !view.Writable || view.Persistent || view.Reason != nil || view.Revision != 0 || view.Preferences != nil {
		t.Fatal("an empty memory store is not served as nothing saved", view)
	}
	if saved := save(t, s, prefs("synthetic-a"), 0); saved.Revision != 1 || !saved.Preferences.Equal(prefs("synthetic-a")) {
		t.Fatal("the first save did not commit revision 1", saved)
	}
	if saved := save(t, s, prefs("synthetic-a", "synthetic-b"), 1); saved.Revision != 2 {
		t.Fatal("the second save did not commit revision 2", saved)
	}
	for _, stale := range []uint64{0, 1, 3} {
		if _, err := s.Save(prefs("synthetic-c"), stale); !errors.Is(err, ErrConflict) || err.Error() != "revision-conflict" {
			t.Fatal("a save on another revision was not a conflict", stale, err)
		}
	}
	if view := s.View(); view.Revision != 2 || !view.Preferences.Equal(prefs("synthetic-a", "synthetic-b")) {
		t.Fatal("a refused save changed the store", view)
	}
}

func TestIdenticalPreferencesWriteNothing(t *testing.T) {
	document := &memoryDocument{}
	s := Open(document, testHost)
	save(t, s, prefs("synthetic-a"), 0)
	before := string(document.data)
	saved := save(t, s, prefs("synthetic-a"), 1)
	if saved.Revision != 1 || document.writes != 1 || string(document.data) != before || !saved.Preferences.Equal(prefs("synthetic-a")) {
		t.Fatal("identical preferences were written or advanced the revision", saved.Revision, document.writes)
	}
	// Identical content does not excuse a stale revision.
	if _, err := s.Save(prefs("synthetic-a"), 0); !errors.Is(err, ErrConflict) {
		t.Fatal("identical preferences on a stale revision were taken", err)
	}
	// Another order is another document.
	save(t, s, prefs("synthetic-a", "synthetic-b"), 1)
	if saved = save(t, s, prefs("synthetic-b", "synthetic-a"), 2); saved.Revision != 3 || document.writes != 3 {
		t.Fatal("a new order was not saved", saved.Revision, document.writes)
	}
}

func TestAnEmptyFavouritesListIsASavedChoice(t *testing.T) {
	document := &memoryDocument{}
	s := Open(document, testHost)
	save(t, s, prefs("synthetic-a"), 0)
	saved := save(t, s, prefs(), 1)
	if saved.Revision != 2 || saved.Preferences == nil || saved.Preferences.Pins == nil || len(saved.Preferences.Pins) != 0 {
		t.Fatal("an empty list was not saved as such", saved)
	}
	if !strings.Contains(string(document.data), `"pins":[]`) {
		t.Fatal("the file does not hold an empty list", string(document.data))
	}
	again := Open(document, testHost).View()
	if again.Revision != 2 || again.Preferences == nil || len(again.Preferences.Pins) != 0 {
		t.Fatal("the saved empty list did not survive a reopen", again)
	}
	// Nothing saved is another state: revision 0 and no preferences at all.
	if empty := OpenMemory(testHost).View(); empty.Revision != 0 || empty.Preferences != nil {
		t.Fatal("nothing saved is not distinct from an empty list")
	}
	// A nil list from a caller is the same empty choice, never null in the file.
	fresh := &memoryDocument{}
	save(t, Open(fresh, testHost), Preferences{View: "cards", Filters: Filters{Group: "all"}, CollectionsVersion: 2}, 0)
	if !strings.Contains(string(fresh.data), `"pins":[]`) {
		t.Fatal("a nil list was written as null", string(fresh.data))
	}
}

func TestUnknownPinsKeepTheirPlace(t *testing.T) {
	document := &memoryDocument{}
	s := Open(document, testHost)
	// The store never reads a catalogue: every identifier is opaque to it.
	pins := []string{"synthetic-b", "not-in-any-catalogue", "synthetic-a", "tool:with/punctuation <&>", "synth\u00e9tique"}
	saved := save(t, s, prefs(pins...), 0)
	if !reflect.DeepEqual(saved.Preferences.Pins, pins) || !reflect.DeepEqual(Open(document, testHost).View().Preferences.Pins, pins) {
		t.Fatal("pins were dropped, reordered or rewritten")
	}
	// Markup characters stay literal in the file.
	if !strings.Contains(string(document.data), `tool:with/punctuation <&>`) {
		t.Fatal("the file escaped markup characters", string(document.data))
	}
}

func TestEveryValueRuleBreachIsRefused(t *testing.T) {
	many := make([]string, MaxPins+1)
	for i := range many {
		many[i] = fmt.Sprintf("synthetic-%d", i)
	}
	with := func(change func(*Preferences)) Preferences {
		p := prefs("synthetic-a")
		change(&p)
		return p
	}
	for name, refused := range map[string]Preferences{
		"257 pins":               prefs(many...),
		"empty pin":              prefs("synthetic-a", ""),
		"201 bytes":              prefs(strings.Repeat("a", MaxPinBytes+1)),
		"201 bytes of two-byte":  prefs(strings.Repeat("\u00e9", 100) + "a"),
		"control character":      prefs("synthetic\u0000a"),
		"line feed":              prefs("synthetic\na"),
		"C1 control":             prefs("synthetic\u0085a"),
		"delete":                 prefs("synthetic\u007fa"),
		"replacement character":  prefs("synthetic\ufffda"),
		"invalid UTF-8":          prefs("synthetic\xffa"),
		"duplicate":              prefs("synthetic-a", "synthetic-b", "synthetic-a"),
		"other view":             with(func(p *Preferences) { p.View = "table" }),
		"empty view":             with(func(p *Preferences) { p.View = "" }),
		"other group":            with(func(p *Preferences) { p.Filters.Group = "personal" }),
		"collectionsVersion 1":   with(func(p *Preferences) { p.CollectionsVersion = 1 }),
		"collectionsVersion 3":   with(func(p *Preferences) { p.CollectionsVersion = 3 }),
		"collectionsVersion 0":   with(func(p *Preferences) { p.CollectionsVersion = 0 }),
		"view in another letter": with(func(p *Preferences) { p.View = "Cards" }),
	} {
		t.Run(name, func(t *testing.T) {
			document := &memoryDocument{}
			s := Open(document, testHost)
			save(t, s, prefs("kept"), 0)
			if _, err := s.Save(refused, 1); !errors.Is(err, ErrInvalid) || err.Error() != "preferences-invalid" {
				t.Fatal("a value rule breach was taken", err)
			}
			if view := s.View(); view.Revision != 1 || !view.Preferences.Equal(prefs("kept")) || document.writes != 1 {
				t.Fatal("a refused save changed the store")
			}
		})
	}
	// The bounds themselves pass: 256 pins, and 200 bytes of multi-byte text.
	s := OpenMemory(testHost)
	save(t, s, prefs(many[:MaxPins]...), 0)
	wide := strings.Repeat("\u00e9", 100)
	if len(wide) != MaxPinBytes {
		t.Fatal("the synthetic identifier is not 200 bytes")
	}
	if saved := save(t, s, prefs(wide, strings.Repeat("\U0001f600", 50)), 1); saved.Preferences.Pins[0] != wide {
		t.Fatal("200 bytes of multi-byte text were changed")
	}
	for _, view := range Views {
		for _, group := range Groups {
			p := prefs()
			p.View, p.Filters.Group = view, group
			if Validate(p) != nil {
				t.Fatal("a listed view or group was refused", view, group)
			}
		}
	}
}

func lastRevision(t *testing.T) (*Store, *memoryDocument) {
	t.Helper()
	data, err := encodeDocument(testHost, names.MaxRevision, prefs("synthetic-a"))
	if err != nil {
		t.Fatal(err)
	}
	document := &memoryDocument{data: data}
	s := Open(document, testHost)
	if view := s.View(); !view.Writable || view.Revision != names.MaxRevision {
		t.Fatal("a document at the last revision was not opened", view.Reason)
	}
	return s, document
}

func TestAnIdenticalSaveAtTheLastRevisionIsAccepted(t *testing.T) {
	s, document := lastRevision(t)
	saved, err := s.Save(prefs("synthetic-a"), names.MaxRevision)
	if err != nil || saved.Revision != names.MaxRevision || document.writes != 0 {
		t.Fatal("identical preferences at the last revision were refused or written", err)
	}
	if _, err = s.Save(prefs("synthetic-b"), names.MaxRevision); !errors.Is(err, ErrRevisionLimit) || err.Error() != "revision-limit" || document.writes != 0 {
		t.Fatal("a change at the last revision was not refused as the limit", err)
	}
	// A stale revision is still a conflict first.
	if _, err = s.Save(prefs("synthetic-b"), 1); !errors.Is(err, ErrConflict) {
		t.Fatal("a stale revision at the limit was not a conflict", err)
	}
}

func TestConcurrentSavesOnOneRevisionHaveOneWinner(t *testing.T) {
	document := &memoryDocument{}
	s := Open(document, testHost)
	save(t, s, prefs("base"), 0)
	results := make([]error, 16)
	views := make([]View, len(results))
	var group sync.WaitGroup
	for i := range results {
		group.Add(1)
		go func() {
			defer group.Done()
			views[i], results[i] = s.Save(prefs("base", fmt.Sprintf("synthetic-%d", i)), 1)
		}()
	}
	group.Wait()
	winners := 0
	for i, err := range results {
		switch {
		case err == nil:
			winners++
			if views[i].Revision != 2 || !views[i].Preferences.Equal(prefs("base", fmt.Sprintf("synthetic-%d", i))) {
				t.Fatal("the winner was answered with another document", views[i])
			}
		case !errors.Is(err, ErrConflict):
			t.Fatal("a competing save failed otherwise", err)
		}
	}
	if view := s.View(); winners != 1 || view.Revision != 2 || document.writes != 2 {
		t.Fatal("competing saves did not have exactly one winner", winners, view.Revision, document.writes)
	}
}

func TestSaveReturnsTheDocumentItCommitted(t *testing.T) {
	s := OpenMemory(testHost)
	sent := prefs("synthetic-a", "synthetic-b")
	first := save(t, s, sent, 0)
	second := save(t, s, prefs("synthetic-c"), 1)
	if first.Revision != 1 || !first.Preferences.Equal(prefs("synthetic-a", "synthetic-b")) || !first.Available || !first.Writable || first.Reason != nil {
		t.Fatal("the first save was answered with a later document", first)
	}
	if second.Revision != 2 || !second.Preferences.Equal(prefs("synthetic-c")) {
		t.Fatal("the second save was not answered with its own document", second)
	}
	// The returned document is detached from the store and from the caller's slice.
	first.Preferences.Pins[0], sent.Pins[1] = "changed-by-the-caller", "changed-by-the-caller"
	second.Preferences.Pins[0] = "changed-by-the-caller"
	if view := s.View(); !view.Preferences.Equal(prefs("synthetic-c")) {
		t.Fatal("a returned document shares memory with the store")
	}
	// A refused save returns no document.
	if refused, err := s.Save(prefs("synthetic-d"), 1); err == nil || refused.Preferences != nil || refused.Revision != 0 {
		t.Fatal("a refused save returned a document")
	}
}

func TestFilesOutsideTheFormatLeavePreferencesUnavailableAndUnchanged(t *testing.T) {
	valid := `{"pins":["synthetic-a"],"view":"cards","filters":{"group":"all"},"collectionsVersion":2}`
	document := func(version, host, revision, preferences string) string {
		return `{"version":` + version + `,"hostId":"` + host + `","revision":` + revision + `,"preferences":` + preferences + `}`
	}
	for name, test := range map[string]struct {
		content string
		reason  names.Reason
	}{
		"no JSON":                     {"not json", names.ReasonMalformed},
		"array":                       {"[" + document("1", testHost, "1", valid) + "]", names.ReasonMalformed},
		"trailing data":               {document("1", testHost, "1", valid) + "{}", names.ReasonMalformed},
		"repeated member":             {`{"version":1,"version":1,"hostId":"` + testHost + `","revision":1,"preferences":` + valid + `}`, names.ReasonMalformed},
		"unknown member":              {`{"version":1,"hostId":"` + testHost + `","revision":1,"preferences":` + valid + `,"entries":[]}`, names.ReasonMalformed},
		"missing member":              {`{"version":1,"hostId":"` + testHost + `","revision":1}`, names.ReasonMalformed},
		"revision 0":                  {document("1", testHost, "0", valid), names.ReasonMalformed},
		"revision as text":            {document("1", testHost, `"1"`, valid), names.ReasonMalformed},
		"version 0":                   {document("0", testHost, "1", valid), names.ReasonMalformed},
		"null preferences":            {document("1", testHost, "1", "null"), names.ReasonMalformed},
		"invalid preferences":         {document("1", testHost, "1", strings.Replace(valid, "cards", "table", 1)), names.ReasonMalformed},
		"a pin twice":                 {document("1", testHost, "1", strings.Replace(valid, `["synthetic-a"]`, `["synthetic-a","synthetic-a"]`, 1)), names.ReasonMalformed},
		"a pin that is no string":     {document("1", testHost, "1", strings.Replace(valid, `["synthetic-a"]`, `[7]`, 1)), names.ReasonMalformed},
		"unknown preferences member":  {document("1", testHost, "1", strings.Replace(valid, `"view"`, `"theme":"dark","view"`, 1)), names.ReasonMalformed},
		"repeated preferences member": {document("1", testHost, "1", strings.Replace(valid, `"view":"cards"`, `"view":"cards","view":"cards"`, 1)), names.ReasonMalformed},
		"unknown filters member":      {document("1", testHost, "1", strings.Replace(valid, `{"group":"all"}`, `{"group":"all","q":"x"}`, 1)), names.ReasonMalformed},
		"other host":                  {document("1", "another-host", "1", valid), names.ReasonForeignHost},
		"newer version":               {document("2", testHost, "1", valid), names.ReasonNewerVersion},
		"newer version, other shape":  {`{"version":7,"settings":{}}`, names.ReasonNewerVersion},
	} {
		t.Run(name, func(t *testing.T) {
			dir := stateDirectory(t)
			file := filepath.Join(dir, state.WorkPreferencesName)
			if err := os.WriteFile(file, []byte(test.content), 0600); err != nil {
				t.Fatal(err)
			}
			s := OpenFile(dir, testHost)
			view := s.View()
			if view.Available || view.Writable || !view.Persistent || view.Reason == nil || *view.Reason != test.reason || view.Revision != 0 || view.Preferences != nil {
				t.Fatal("the file was not refused with its reason", view.Reason)
			}
			if _, err := s.Save(prefs("synthetic-b"), 0); !errors.Is(err, ErrUnavailable) || err.Error() != "work-preferences-unavailable" {
				t.Fatal("an unavailable store took a save", err)
			}
			if data, err := os.ReadFile(file); err != nil || string(data) != test.content {
				t.Fatal("the refused file was changed")
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
				t.Fatal("something was created beside the refused file")
			}
		})
	}
	// File states the primitive reports: unsafe and oversize.
	t.Run("unsafe file", func(t *testing.T) {
		dir := stateDirectory(t)
		file := filepath.Join(dir, state.WorkPreferencesName)
		if os.WriteFile(file, []byte(document("1", testHost, "1", valid)), 0600) != nil || os.Chmod(file, 0644) != nil {
			t.Fatal("the file could not be placed")
		}
		if view := OpenFile(dir, testHost).View(); view.Available || view.Reason == nil || *view.Reason != names.ReasonUnsafeFile {
			t.Fatal("a file readable by others was used", view.Reason)
		}
	})
	t.Run("oversize file", func(t *testing.T) {
		dir := stateDirectory(t)
		if err := os.WriteFile(filepath.Join(dir, state.WorkPreferencesName), make([]byte, state.WorkPreferencesSizeLimit+1), 0600); err != nil {
			t.Fatal(err)
		}
		if view := OpenFile(dir, testHost).View(); view.Available || view.Reason == nil || *view.Reason != names.ReasonOversize {
			t.Fatal("a file beyond the limit was used", view.Reason)
		}
	})
}

func TestFileStoreSurvivesRestartAndHoldsOnlyTheDocument(t *testing.T) {
	dir := stateDirectory(t)
	s := OpenFile(dir, testHost)
	if view := s.View(); !view.Available || !view.Persistent || view.Revision != 0 || view.Preferences != nil {
		t.Fatal("a missing file is not an empty store", view.Reason)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal("opening created a file")
	}
	save(t, s, prefs("synthetic-a"), 0)
	wanted := Preferences{Pins: []string{"synthetic-b", "synthetic-a"}, View: "cards", Filters: Filters{Group: "projects"}, CollectionsVersion: 2}
	save(t, s, wanted, 1)
	s.Close()
	if _, err := s.Save(prefs(), 2); !errors.Is(err, ErrUnavailable) {
		t.Fatal("a closed store took a save", err)
	}
	if view := s.View(); !view.Available || view.Writable || !view.Preferences.Equal(wanted) {
		t.Fatal("a closed store is not readable")
	}

	again := OpenFile(dir, testHost).View()
	if !again.Available || !again.Writable || !again.Persistent || again.Reason != nil || again.Revision != 2 || !again.Preferences.Equal(wanted) {
		t.Fatal("the reopened store does not serve the saved document", again)
	}
	file := filepath.Join(dir, state.WorkPreferencesName)
	info, err := os.Lstat(file)
	data, readErr := os.ReadFile(file)
	if err != nil || readErr != nil || info.Mode().Perm() != 0600 {
		t.Fatal("the file is not private", err, readErr)
	}
	if string(data) != `{"version":1,"hostId":"synthetic-host","revision":2,"preferences":{"pins":["synthetic-b","synthetic-a"],"view":"cards","filters":{"group":"projects"},"collectionsVersion":2}}`+"\n" {
		t.Fatal("the file is not exactly the document", string(data))
	}
	var members map[string]json.RawMessage
	if json.Unmarshal(data, &members) != nil || len(members) != 4 {
		t.Fatal("the file has other members than the four")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatal("a temp file or another file was left")
	}
}

func TestAWriteThatFailsBeforeItsRenameChangesNothing(t *testing.T) {
	document := &memoryDocument{}
	s := Open(document, testHost)
	save(t, s, prefs("synthetic-a"), 0)
	before := string(document.data)
	document.before = state.ErrNamesWriteFailed
	if _, err := s.Save(prefs("synthetic-b"), 1); !errors.Is(err, ErrWriteFailed) || err.Error() != "work-preferences-write-failed" {
		t.Fatal("a failed write was not reported", err)
	}
	if view := s.View(); !view.Available || !view.Writable || view.Reason != nil || view.Revision != 1 || !view.Preferences.Equal(prefs("synthetic-a")) || string(document.data) != before {
		t.Fatal("a failed write changed memory or the file")
	}
	document.before = nil
	if saved := save(t, s, prefs("synthetic-b"), 1); saved.Revision != 2 {
		t.Fatal("the next save did not succeed")
	}
}

func TestAnUncertainWriteIsReconciledAndStopsEdits(t *testing.T) {
	document := &memoryDocument{}
	s := Open(document, testHost)
	save(t, s, prefs("synthetic-a"), 0)
	document.after = state.ErrNamesUncertain
	saved, err := s.Save(prefs("synthetic-b"), 1)
	if !errors.Is(err, ErrWriteUncertain) || err.Error() != "work-preferences-write-uncertain" || saved.Preferences != nil {
		t.Fatal("an uncertain write was not reported as such", err)
	}
	document.after = nil
	view := s.View()
	if !view.Available || view.Writable || view.Reason == nil || *view.Reason != names.ReasonDurabilityUncertain || view.Revision != 2 || !view.Preferences.Equal(prefs("synthetic-b")) {
		t.Fatal("memory did not take what the file now shows", view)
	}
	if _, err = s.Save(prefs("synthetic-c"), 2); !errors.Is(err, ErrUnavailable) {
		t.Fatal("a save was taken after an uncertain write", err)
	}
	// If the file cannot be read back, the preferences are unavailable as well.
	lost := &memoryDocument{}
	gone := Open(lost, testHost)
	save(t, gone, prefs("synthetic-a"), 0)
	lost.after = state.ErrNamesUncertain
	gone.core.SetPersistence(&unreadableAfter{memoryDocument: lost})
	if _, err = gone.Save(prefs("synthetic-b"), 1); !errors.Is(err, ErrWriteUncertain) {
		t.Fatal("an uncertain write was not reported as such", err)
	}
	if view = gone.View(); view.Available || view.Reason == nil || *view.Reason != names.ReasonDurabilityUncertain || view.Revision != 0 || view.Preferences != nil {
		t.Fatal("preferences that cannot be read back are still served", view)
	}
}

// unreadableAfter loses the document once it was replaced.
type unreadableAfter struct{ *memoryDocument }

func (u *unreadableAfter) Replace(content []byte) error {
	err := u.memoryDocument.Replace(content)
	u.memoryDocument.lost = true
	return err
}
