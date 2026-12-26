package workorg

import (
	"errors"
	"strings"
	"testing"

	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/state"
)

const testHost = "synthetic-host"

type memoryFile struct {
	data     []byte
	exists   bool
	loadErr  error
	fail     error
	replaced int
}

func (m *memoryFile) Load() ([]byte, bool, error) { return m.data, m.exists, m.loadErr }
func (m *memoryFile) Replace(content []byte) error {
	m.replaced++
	if m.fail == nil || errors.Is(m.fail, state.ErrNamesUncertain) {
		m.data, m.exists = append([]byte{}, content...), true
	}
	return m.fail
}

func bindings(ids ...string) Bindings {
	known := map[string]bool{}
	for _, id := range ids {
		known[id] = true
	}
	return Bindings{Known: func(id string) bool { return known[id] }}
}

func TestNamespacesKeepTheirIDsThroughRenameReorderAndDelete(t *testing.T) {
	file := &memoryFile{}
	store := Open(file, testHost)
	refs := bindings(bindingA, bindingB)
	view, work, err := store.Create("Work", nil, 0, refs)
	if err != nil || view.Revision != 1 {
		t.Fatal(err)
	}
	view, personal, err := store.Create("Personal", &work, 1, refs)
	if err != nil || view.Organization.Namespaces[1].ID != personal {
		t.Fatal("afterId did not place the namespace", err)
	}
	if _, _, err := store.Create("work", nil, 2, refs); err != ErrLabelDuplicate {
		t.Fatal("a case-folded duplicate was created", err)
	}
	// Assign, then rename and reorder in one save: IDs stay.
	next := view.Organization.clone()
	next.Namespaces = []Namespace{{ID: personal, Label: "Private"}, {ID: work, Label: "Work"}}
	display := "My site"
	next.Assignments = []Assignment{{BindingID: bindingA, NamespaceID: &work}, {BindingID: bindingB, DisplayName: &display}, {BindingID: "bd_CCCCCCCCCCCCCCCCCCCCCA"}}
	if _, err := store.Save(next, 2, refs); err != ErrBindingUnknown {
		t.Fatal("an unknown binding was assigned", err)
	}
	next.Assignments = next.Assignments[:2]
	view, err = store.Save(next, 2, refs)
	if err != nil || view.Organization.Namespaces[0].ID != personal || view.Organization.Namespaces[0].Label != "Private" {
		t.Fatal("rename and reorder did not keep IDs", err)
	}
	// A save cannot invent a namespace ID.
	invented := view.Organization.clone()
	invented.Namespaces = append(invented.Namespaces, Namespace{ID: "ns_CCCCCCCCCCCCCCCCCCCCCA", Label: "New"})
	if _, err := store.Save(invented, 3, refs); err != ErrNamespaceUnknown {
		t.Fatal("a save invented a namespace", err)
	}
	// Deleting Work without reassigning its binding is refused whole; delete
	// plus reassignment is one save; an empty assignment is normalized away.
	deleted := view.Organization.clone()
	deleted.Namespaces = deleted.Namespaces[:1]
	if _, err := store.Save(deleted, 3, refs); err != ErrNamespaceUnknown {
		t.Fatal("a delete left a dangling assignment", err)
	}
	deleted.Assignments[0].NamespaceID = &personal
	deleted.Assignments[1].DisplayName = nil
	view, err = store.Save(deleted, 3, refs)
	if err != nil || len(view.Organization.Namespaces) != 1 || len(view.Organization.Assignments) != 1 || *view.Organization.Assignments[0].NamespaceID != personal {
		t.Fatal("delete and reassignment were not one save", err)
	}
	if _, err := store.Save(deleted, 3, refs); err != ErrConflict {
		t.Fatal("a stale revision was taken", err)
	}
	if again, err := store.Save(view.Organization.clone(), 4, refs); err != nil || again.Revision != 4 || file.replaced != 4 {
		t.Fatal("an equal save wrote", err)
	}
	if reopened := Open(file, testHost).View(); reopened.Revision != 4 || reopened.Organization.Namespaces[0].ID != personal {
		t.Fatal("the organization did not survive a reopen")
	}
}

// An earlier version wrote and still reads this field. A stored state survives
// every other change, and may only change from available to dismissed.
func TestStoredLegacyMigrationStateIsKept(t *testing.T) {
	open := func(migration string) *Store {
		return Open(&memoryFile{exists: true, data: []byte(`{"version":1,"hostId":"` + testHost + `","revision":1,"organization":{"namespaces":[],"assignments":[],"legacyMigration":"` + migration + `"}}`)}, testHost)
	}
	for _, migration := range Migrations {
		store := open(migration)
		view, _, err := store.Create("Work", nil, 1, bindings())
		if err != nil || view.Organization.LegacyMigration != migration {
			t.Fatal("a new group changed the stored state", migration, err)
		}
		if view, err = store.Save(*view.Organization, 2, bindings()); err != nil || view.Organization.LegacyMigration != migration {
			t.Fatal("a save changed the stored state", migration, err)
		}
	}
	if view, err := open(MigrationAvailable).Save(Organization{LegacyMigration: MigrationDismissed}, 1, bindings()); err != nil || view.Organization.LegacyMigration != MigrationDismissed {
		t.Fatal("an available state could not be dismissed", err)
	}
	if _, err := open(MigrationCompleted).Save(Organization{LegacyMigration: MigrationAvailable}, 1, bindings()); err != ErrInvalid {
		t.Fatal("a completed state became available again", err)
	}
}

func TestLimits(t *testing.T) {
	store := OpenMemory(testHost)
	refs := bindings()
	revision := uint64(0)
	for i := range MaxNamespaces {
		view, _, err := store.Create("N"+strings.Repeat("x", i), nil, revision, refs)
		if err != nil {
			t.Fatal(err)
		}
		revision = view.Revision
	}
	if _, _, err := store.Create("one more", nil, revision, refs); err != ErrNamespaceLimit {
		t.Fatal("a namespace beyond the limit was created", err)
	}
	for _, label := range []string{"", " x", strings.Repeat("x", 81)} {
		if _, _, err := OpenMemory(testHost).Create(label, nil, 0, refs); err != ErrLabelInvalid {
			t.Errorf("label %q: %v", label, err)
		}
	}
}

func TestUnusableFilesAndWriteFailures(t *testing.T) {
	valid := `{"version":1,"hostId":"synthetic-host","revision":1,"organization":{"namespaces":[],"assignments":[],"legacyMigration":"not-applicable"}}`
	for _, test := range []struct {
		name, data string
		loadErr    error
		reason     names.Reason
	}{
		{"unsafe", "", state.ErrNamesUnsafe, names.ReasonUnsafeFile},
		{"malformed", "{", nil, names.ReasonMalformed},
		{"stored empty assignment", strings.Replace(valid, `"assignments":[]`, `"assignments":[{"bindingId":"`+bindingA+`","namespaceId":null,"displayName":null}]`, 1), nil, names.ReasonMalformed},
		{"foreign host", strings.Replace(valid, testHost, "other", 1), nil, names.ReasonForeignHost},
		{"newer version", `{"version":2}`, nil, names.ReasonNewerVersion},
	} {
		file := &memoryFile{data: []byte(test.data), exists: test.data != "", loadErr: test.loadErr}
		store := Open(file, testHost)
		if view := store.View(); view.Available || *view.Reason != test.reason {
			t.Error(test.name, view.Reason)
		}
		if _, _, err := store.Create("Work", nil, 0, bindings()); err != ErrUnavailable || file.replaced != 0 {
			t.Error(test.name, "took a write", err)
		}
	}
	file := &memoryFile{data: []byte(valid), exists: true, fail: errors.New("before rename")}
	store := Open(file, testHost)
	if _, _, err := store.Create("Work", nil, 1, bindings()); err != ErrWriteFailed || store.View().Revision != 1 || len(store.View().Organization.Namespaces) != 0 {
		t.Fatal("a failed write changed memory", err)
	}
	file.fail = state.ErrNamesUncertain
	if _, _, err := store.Create("Work", nil, 1, bindings()); err != ErrWriteUncertain {
		t.Fatal(err)
	}
	if view := store.View(); view.Writable || *view.Reason != names.ReasonDurabilityUncertain || view.Revision != 2 {
		t.Fatal("an uncertain write did not freeze the store on what the file shows")
	}
}

func TestReferencesReflectsAvailabilityAtCallTime(t *testing.T) {
	file := &memoryFile{}
	s := Open(file, testHost)
	if !s.View().Available || s.References(bindingA) {
		t.Fatal("available empty organization should not claim references")
	}
	references := s.References
	file.fail, file.loadErr = state.ErrNamesUncertain, errors.New("synthetic read failure")
	if _, _, err := s.Create("Work", nil, 0, bindings(bindingA)); !errors.Is(err, ErrWriteUncertain) {
		t.Fatal(err)
	}
	if s.View().Available || !references(bindingA) {
		t.Fatal("a reference check obtained before the failure did not fail closed")
	}
}
