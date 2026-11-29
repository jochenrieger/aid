package workorg

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"

	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/privatestore"
	"github.com/jochenrieger/aid/internal/setupstore"
	"github.com/jochenrieger/aid/internal/state"
)

// equalFold compares labels with Unicode simple case folding and no
// normalization: NFC and NFD spellings are distinct labels.
var equalFold = strings.EqualFold

// Persistence is the storage seam of setupstore and workprefs.
type Persistence = setupstore.Persistence

// Bindings is what a write may know of setup.json, read under the shared
// mutation lock: whether a binding exists (retired included) and, for the
// migration, the checked state and current record collection of each.
type Bindings struct {
	Known func(id string) bool
	// State reports a resolved binding and its record's collection.
	State func(id string) (resolved bool, collection string)
	// Initial is the legacy migration state a first write records.
	Initial string
}

var storeReasons = privatestore.Reasons[names.Reason]{
	UnsafeFile:          names.ReasonUnsafeFile,
	Oversize:            names.ReasonOversize,
	Unreadable:          names.ReasonUnreadable,
	DurabilityUncertain: names.ReasonDurabilityUncertain,
}

// Store holds the organization in memory. Its writes run only inside the
// setup store's Exclusive, so a binding they name cannot be forgotten
// meanwhile; core guards memory.
type Store struct {
	core   *privatestore.Core[*Organization, names.Reason]
	hostID string
}

func parseForHost(hostID string) privatestore.ParseFunc[*Organization, names.Reason] {
	return func(data []byte) (uint64, *Organization, names.Reason) {
		parsed, problem := parseDocument(data, hostID)
		if problem != "" {
			return 0, nil, problem
		}
		org := parsed.Organization
		return parsed.Revision, &org, ""
	}
}

// OpenMemory keeps the organization for the life of the process.
func OpenMemory(hostID string) *Store {
	return &Store{core: privatestore.NewMemory[*Organization](storeReasons, nil), hostID: hostID}
}

// Unavailable serves its reason and refuses every write.
func Unavailable(hostID string, reason names.Reason, persistent bool) *Store {
	return &Store{core: privatestore.NewUnavailable[*Organization](storeReasons, nil, reason, persistent), hostID: hostID}
}

// OpenFile opens work-organization.json under the caller's instance lock.
func OpenFile(directory, hostID string) *Store {
	return &Store{
		core: privatestore.OpenFile(func() (*state.NamesFile, error) {
			return state.OpenWorkOrganization(directory)
		}, storeReasons, nil, parseForHost(hostID)),
		hostID: hostID,
	}
}

// Open reads the document once. A missing file is revision 0. Content that
// is unsafe, unreadable, malformed, of another host or of a newer version
// leaves an unavailable store and stays as it is.
func Open(persistence Persistence, hostID string) *Store {
	return &Store{
		core:   privatestore.Open(persistence, storeReasons, nil, parseForHost(hostID)),
		hostID: hostID,
	}
}

// View is a detached copy. Organization is nil while nothing is saved and
// while the store is unavailable.
type View struct {
	Available    bool
	Writable     bool
	Persistent   bool
	Reason       *names.Reason
	Revision     uint64
	Organization *Organization
}

func (s *Store) View() View {
	s.core.Lock()
	defer s.core.Unlock()
	return s.view()
}

func (s *Store) view() View {
	status := s.core.StatusLocked()
	view := View{
		Available:  status.Available,
		Writable:   status.Writable,
		Persistent: status.Persistent,
		Reason:     status.Reason,
		Revision:   status.Revision,
	}
	if status.Available {
		if org := s.core.ValueLocked(); org != nil {
			held := org.clone()
			view.Organization = &held
		}
	}
	return view
}

// References refuses forgetting a binding if the organization is unavailable
// or an assignment names the binding.
func (s *Store) References(bindingID string) bool {
	s.core.Lock()
	defer s.core.Unlock()
	org := s.core.ValueLocked()
	return !s.core.AvailableLocked() || org != nil && slices.ContainsFunc(org.Assignments, func(a Assignment) bool { return a.BindingID == bindingID })
}

// Close ends writes and waits for one in flight.
func (s *Store) Close() {
	s.core.Close(nil)
}

// current is the stored organization, or the empty one a first write starts
// from. The caller holds core's lock.
func (s *Store) current(initial string) Organization {
	org := s.core.ValueLocked()
	if org == nil {
		return Empty(initial)
	}
	return org.clone()
}

// begin checks availability and the revision. The caller holds core's lock.
func (s *Store) begin(ifRevision uint64) error {
	if !s.core.WritableLocked() {
		return ErrUnavailable
	}
	if ifRevision != s.core.RevisionLocked() {
		return ErrConflict
	}
	return nil
}

// Save replaces the whole organization. Namespace IDs must already exist;
// every binding must exist in setup.json; the legacy migration state may only
// change from available to dismissed. Delete and reassignment are one save.
func (s *Store) Save(next Organization, ifRevision uint64, bindings Bindings) (View, error) {
	s.core.Lock()
	defer s.core.Unlock()
	if err := s.begin(ifRevision); err != nil {
		return View{}, err
	}
	current := s.current(bindings.Initial)
	next = next.clone()
	if err := validate(next, bindings.Known); err != nil {
		return View{}, err
	}
	for _, space := range next.Namespaces {
		if !slices.ContainsFunc(current.Namespaces, func(n Namespace) bool { return n.ID == space.ID }) {
			return View{}, ErrNamespaceUnknown
		}
	}
	if next.LegacyMigration != current.LegacyMigration && (current.LegacyMigration != MigrationAvailable || next.LegacyMigration != MigrationDismissed) {
		return View{}, ErrInvalid
	}
	normalize(&next)
	return s.commit(current, next)
}

// Create issues one namespace ID and places the namespace after afterID, or
// first when afterID is nil.
func (s *Store) Create(label string, afterID *string, ifRevision uint64, bindings Bindings) (View, string, error) {
	s.core.Lock()
	defer s.core.Unlock()
	if err := s.begin(ifRevision); err != nil {
		return View{}, "", err
	}
	if !setupstore.ValidText(label, setupstore.MaxLabelBytes) {
		return View{}, "", ErrLabelInvalid
	}
	current := s.current(bindings.Initial)
	next := current.clone()
	position := 0
	if afterID != nil {
		index := slices.IndexFunc(next.Namespaces, func(n Namespace) bool { return n.ID == *afterID })
		if index < 0 {
			return View{}, "", ErrNamespaceUnknown
		}
		position = index + 1
	}
	if slices.ContainsFunc(next.Namespaces, func(n Namespace) bool { return equalFold(n.Label, label) }) {
		return View{}, "", ErrLabelDuplicate
	}
	if len(next.Namespaces) >= MaxNamespaces {
		return View{}, "", ErrNamespaceLimit
	}
	id, err := setupstore.NewID(setupstore.PrefixNamespace)
	if err != nil {
		return View{}, "", ErrWriteFailed
	}
	next.Namespaces = slices.Insert(next.Namespaces, position, Namespace{ID: id, Label: label})
	view, err := s.commit(current, next)
	if err != nil {
		return View{}, "", err
	}
	return view, id, nil
}

// Preset is one legacy collection a migration turns into a namespace.
type Preset struct {
	Collection string
	Label      string
}

// Created names a namespace a migration created.
type Created struct {
	Collection  string `json:"collection"`
	NamespaceID string `json:"namespaceId"`
}

// Skipped is a listed binding a migration did not assign.
type Skipped struct {
	BindingID string `json:"bindingId"`
	Reason    string `json:"reason"`
}

// Migration skip reasons.
const (
	SkipUnresolved         = "unresolved"
	SkipCollectionUnmapped = "collection-unmapped"
	SkipAlreadyAssigned    = "already-assigned"
)

// Migrate creates the listed collections' namespaces, assigns each listed
// binding by its current record's collection and records completion, in one
// write. It runs only while the migration is available.
func (s *Store) Migrate(presets []Preset, bindingIDs []string, ifRevision uint64, bindings Bindings) (View, []Created, []Skipped, error) {
	s.core.Lock()
	defer s.core.Unlock()
	if err := s.begin(ifRevision); err != nil {
		return View{}, nil, nil, err
	}
	current := s.current(bindings.Initial)
	if current.LegacyMigration != MigrationAvailable {
		return View{}, nil, nil, ErrMigrationUnavailable
	}
	next := current.clone()
	created, skipped := []Created{}, []Skipped{}
	mapped := map[string]string{}
	for _, preset := range presets {
		if !slices.Contains(Collections, preset.Collection) || mapped[preset.Collection] != "" {
			return View{}, nil, nil, ErrInvalid
		}
		if !setupstore.ValidText(preset.Label, setupstore.MaxLabelBytes) {
			return View{}, nil, nil, ErrLabelInvalid
		}
		id, err := setupstore.NewID(setupstore.PrefixNamespace)
		if err != nil {
			return View{}, nil, nil, ErrWriteFailed
		}
		mapped[preset.Collection] = id
		next.Namespaces = append(next.Namespaces, Namespace{ID: id, Label: preset.Label})
		created = append(created, Created{Collection: preset.Collection, NamespaceID: id})
	}
	if len(next.Namespaces) > MaxNamespaces {
		return View{}, nil, nil, ErrNamespaceLimit
	}
	if !labelsDistinct(next.Namespaces) {
		return View{}, nil, nil, ErrLabelDuplicate
	}
	seen := map[string]bool{}
	for _, id := range bindingIDs {
		if !setupstore.ValidID(setupstore.PrefixBinding, id) || seen[id] {
			return View{}, nil, nil, ErrInvalid
		}
		seen[id] = true
		if bindings.Known == nil || !bindings.Known(id) {
			return View{}, nil, nil, ErrBindingUnknown
		}
		resolved, collection := false, ""
		if bindings.State != nil {
			resolved, collection = bindings.State(id)
		}
		index := slices.IndexFunc(next.Assignments, func(a Assignment) bool { return a.BindingID == id })
		switch {
		case !resolved:
			skipped = append(skipped, Skipped{id, SkipUnresolved})
		case mapped[collection] == "":
			skipped = append(skipped, Skipped{id, SkipCollectionUnmapped})
		case index >= 0 && next.Assignments[index].NamespaceID != nil:
			skipped = append(skipped, Skipped{id, SkipAlreadyAssigned})
		case index >= 0:
			namespace := mapped[collection]
			next.Assignments[index].NamespaceID = &namespace
		default:
			namespace := mapped[collection]
			next.Assignments = append(next.Assignments, Assignment{BindingID: id, NamespaceID: &namespace})
		}
	}
	if len(next.Assignments) > MaxAssignments {
		return View{}, nil, nil, ErrAssignmentLimit
	}
	next.LegacyMigration = MigrationCompleted
	view, err := s.commit(current, next)
	if err != nil {
		return View{}, nil, nil, err
	}
	return view, created, skipped, nil
}

// commit writes next under the next revision unless it equals what is
// stored. Memory changes only after the whole replacement sequence. The
// caller holds core's lock.
func (s *Store) commit(current, next Organization) (View, error) {
	if s.core.ValueLocked() != nil {
		before, _ := json.Marshal(current)
		after, _ := json.Marshal(next)
		if bytes.Equal(before, after) {
			return s.view(), nil
		}
	}
	if s.core.RevisionLocked() >= names.MaxRevision {
		return View{}, ErrRevisionLimit
	}
	nextRevision := s.core.RevisionLocked() + 1
	data, err := encodeDocument(s.hostID, nextRevision, next)
	if err != nil {
		return View{}, ErrWriteFailed
	}
	stored := next
	if err := s.core.CommitLocked(data, state.WorkOrganizationSizeLimit, nextRevision, &stored, parseForHost(s.hostID), privatestore.CommitErrors{
		LimitExceeded:  ErrWriteFailed,
		WriteFailed:    ErrWriteFailed,
		WriteUncertain: ErrWriteUncertain,
	}); err != nil {
		return View{}, err
	}
	return s.view(), nil
}
