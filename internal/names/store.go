package names

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"time"

	"github.com/jochenrieger/aid/internal/privatestore"
	"github.com/jochenrieger/aid/internal/state"
)

// Kind is what a name is given to.
type Kind string

const (
	KindScheduled Kind = "scheduled"
	KindRoute     Kind = "route"
	// KindProcess is one program: every process that runs the same executable
	// from the same working directory. Its entry holds at least one of a name,
	// a note and a hidden choice.
	KindProcess Kind = "process"
)

// Kinds is the closed set of kinds in the order the contract lists it.
var Kinds = []Kind{KindScheduled, KindRoute, KindProcess}

// MaxPerKind bounds the saved names of one kind.
const MaxPerKind = 2048

// fileVersion is the version of the names file this build writes. It reads
// version 1 as well, whose entries have neither a note nor a hidden choice.
const fileVersion = 2

// Reason says why the store is not fully usable. With available names it
// says why no edit is taken; without them, why there are none to serve.
type Reason string

const (
	// ReasonDisabled is a handler without a names store.
	ReasonDisabled Reason = "disabled"
	// ReasonUnsafeFile is a names file, temp file or state directory that is
	// not private to this user.
	ReasonUnsafeFile Reason = "unsafe-file"
	// ReasonUnreadable is a names file that could not be read.
	ReasonUnreadable Reason = "unreadable"
	// ReasonOversize is a names file beyond its size limit.
	ReasonOversize Reason = "oversize"
	// ReasonMalformed is content outside the file format, a duplicate entry
	// or member included.
	ReasonMalformed Reason = "malformed"
	// ReasonForeignHost is a names file of another installation.
	ReasonForeignHost Reason = "foreign-host"
	// ReasonNewerVersion is a names file of a later format.
	ReasonNewerVersion Reason = "newer-version"
	// ReasonDurabilityUncertain follows a write whose rename happened and
	// whose directory sync failed. The names stay readable where the file
	// could be read back; no edit is taken until the service restarts.
	ReasonDurabilityUncertain Reason = "durability-uncertain"
)

// Reasons is the closed set of reasons in the order the contract lists it.
var Reasons = []Reason{ReasonDisabled, ReasonUnsafeFile, ReasonUnreadable, ReasonOversize, ReasonMalformed, ReasonForeignHost, ReasonNewerVersion, ReasonDurabilityUncertain}

// The outcomes of a refused edit. Their texts are the API's error codes.
var (
	// ErrUnavailable is a store that takes no edit.
	ErrUnavailable = errors.New("names-unavailable")
	// ErrNameInvalid is a name ValidateName refuses.
	ErrNameInvalid = errors.New("name-invalid")
	// ErrNoteInvalid is a note ValidateNote refuses.
	ErrNoteInvalid = errors.New("note-invalid")
	// ErrSettingsEmpty is a save that would leave a process entry without a
	// name, without a note and without a hidden choice. A save never removes
	// an entry.
	ErrSettingsEmpty = errors.New("settings-empty")
	// ErrConflict is an expected revision that is not the entry's: the entry
	// changed, went, or exists where a create expected none.
	ErrConflict = errors.New("revision-conflict")
	// ErrNeedsReassociation is a save for a key whose stored binding is not
	// the target's. The name is never moved without an explicit choice.
	ErrNeedsReassociation = errors.New("needs-reassociation")
	// ErrTargetNamed is a reassociation to a target another entry names.
	ErrTargetNamed = errors.New("target-named")
	// ErrKindMismatch is a reassociation to a target of another kind, a name
	// alone for a process entry, or process settings for an entry of another
	// kind.
	ErrKindMismatch = errors.New("kind-mismatch")
	// ErrEntryLimit is a create beyond MaxPerKind or beyond the file limit.
	ErrEntryLimit = errors.New("entry-limit")
	// ErrRevisionLimit is an edit at MaxRevision.
	ErrRevisionLimit = errors.New("revision-limit")
	// ErrWriteFailed is a write that failed before its rename: nothing
	// changed on disk or in memory.
	ErrWriteFailed = errors.New("names-write-failed")
	// ErrWriteUncertain is a write whose rename happened and whose directory
	// sync failed: neither success nor an unchanged store may be claimed.
	ErrWriteUncertain = errors.New("names-write-uncertain")
)

// Entry is one saved name as the file holds it. Key and Binding are keyed
// digests of the installation: no label, filename, route target, path or
// snapshot is kept. Name and Note are the user's own text and private data.
// A scheduled or route entry has a name, no note and no hidden choice. A
// process entry has at least one of a name, a note and Hidden true: the
// user's lasting choice to hide every process of that program by default in
// the page. The service stores the choice and applies it to no observation.
type Entry struct {
	NameID   string    `json:"nameId"`
	Kind     Kind      `json:"kind"`
	Key      string    `json:"key"`
	Binding  string    `json:"binding"`
	Name     string    `json:"name"`
	Note     string    `json:"note"`
	Hidden   bool      `json:"hidden"`
	Revision uint64    `json:"revision"`
	SavedAt  time.Time `json:"savedAt"`
}

// Settings are what the user says about one program: a name, a note, a hidden
// choice, or any of them together.
type Settings struct {
	Name   string
	Note   string
	Hidden bool
}

// ValidateSettings trims the settings of a process entry as the page does and
// returns them, or the refusal: a name or a note outside its rules, or
// settings with neither of them and no hidden choice.
func ValidateSettings(raw Settings) (Settings, error) {
	name, problem := ValidateName(raw.Name)
	if problem != "" && problem != NameEmpty {
		return Settings{}, ErrNameInvalid
	}
	note, problem := ValidateNote(raw.Note)
	if problem != "" {
		return Settings{}, ErrNoteInvalid
	}
	if name == "" && note == "" && !raw.Hidden {
		return Settings{}, ErrSettingsEmpty
	}
	return Settings{Name: name, Note: note, Hidden: raw.Hidden}, nil
}

// Association is the keyed identity a name is attached to, as the resolver
// derives it from a current record.
type Association struct {
	Kind    Kind
	Key     string
	Binding string
}

// Persistence is the storage seam: the whole document, read once and replaced
// whole. Replace reports state.ErrNamesUncertain when the new content is
// visible and its durability is not known; any other error means the stored
// content is as it was.
type Persistence = privatestore.Persistence

var storeReasons = privatestore.Reasons[Reason]{
	UnsafeFile:          ReasonUnsafeFile,
	Oversize:            ReasonOversize,
	Unreadable:          ReasonUnreadable,
	DurabilityUncertain: ReasonDurabilityUncertain,
}

// document is the names file. The revision is global: it advances with every
// accepted edit, is given to the entry that edit changed, and is kept when
// the last entry goes, so no entry revision is ever used twice.
type document struct {
	Version  int     `json:"version"`
	HostID   string  `json:"hostId"`
	Revision uint64  `json:"revision"`
	Entries  []Entry `json:"entries"`
}

var (
	nameIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
	digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Store holds the saved names in memory and serializes every edit, the write
// of the names file included, under one mutex.
type Store struct {
	core   *privatestore.Core[[]Entry, Reason]
	hostID string
	now    func() time.Time
}

func parseForHost(hostID string) privatestore.ParseFunc[[]Entry, Reason] {
	return func(data []byte) (uint64, []Entry, Reason) {
		parsed, problem := parseDocument(data, hostID)
		if problem != "" {
			return 0, nil, problem
		}
		return parsed.Revision, parsed.Entries, ""
	}
}

// OpenMemory is the store of fixture mode and of platforms without
// persistence. It keeps names for the life of the process and reads, stats
// and creates no file.
func OpenMemory(hostID string) *Store {
	return &Store{core: privatestore.NewMemory[[]Entry](storeReasons, nil), hostID: hostID, now: time.Now}
}

// Unavailable is a store that serves its reason and refuses every edit.
func Unavailable(hostID string, reason Reason, persistent bool) *Store {
	return &Store{core: privatestore.NewUnavailable[[]Entry](storeReasons, nil, reason, persistent), hostID: hostID, now: time.Now}
}

// OpenFile opens the production store on names.json in the private state
// directory, under the caller's instance lock. It never fails: a file or
// directory that cannot be used leaves an unavailable store with its reason
// and is not touched. A platform without persistence gets a memory store.
func OpenFile(directory, hostID string) *Store {
	return &Store{
		core: privatestore.OpenFile(func() (*state.NamesFile, error) {
			return state.OpenNames(directory)
		}, storeReasons, nil, parseForHost(hostID)),
		hostID: hostID,
		now:    time.Now,
	}
}

// Open reads the document once. Content that is unsafe, unreadable,
// malformed, of another host or of a newer version leaves an unavailable
// store and stays as it is.
func Open(persistence Persistence, hostID string) *Store {
	return &Store{
		core:   privatestore.Open(persistence, storeReasons, nil, parseForHost(hostID)),
		hostID: hostID,
		now:    time.Now,
	}
}

// parseDocument validates a names file strictly. The version is read first,
// so a later format is reported as such whatever else it holds. Versions 1
// and 2 are read, each with the members its entries have; the document in
// memory is the current version, and the first accepted edit writes it.
func parseDocument(data []byte, hostID string) (document, Reason) {
	var out document
	members, err := StrictObject(data)
	if err != nil {
		return out, ReasonMalformed
	}
	version, ok := StrictRevision(members["version"])
	if !ok || version < 1 {
		return out, ReasonMalformed
	}
	if version > fileVersion {
		return out, ReasonNewerVersion
	}
	host, hostOK := StrictString(members["hostId"])
	revision, revisionOK := StrictRevision(members["revision"])
	var rows []json.RawMessage
	raw := bytes.TrimSpace(members["entries"])
	if !HasMembers(members, "version", "hostId", "revision", "entries") || !hostOK || !revisionOK || len(raw) == 0 || raw[0] != '[' || json.Unmarshal(raw, &rows) != nil {
		return out, ReasonMalformed
	}
	if host != hostID {
		return out, ReasonForeignHost
	}
	out = document{Version: fileVersion, HostID: host, Revision: revision, Entries: make([]Entry, 0, len(rows))}
	ids, keys, revisions, counts := map[string]bool{}, map[string]bool{}, map[uint64]bool{}, map[Kind]int{}
	for _, row := range rows {
		entry, valid := parseEntry(row, version)
		key := string(entry.Kind) + "/" + entry.Key
		if !valid || entry.Revision > revision || ids[entry.NameID] || keys[key] || revisions[entry.Revision] || counts[entry.Kind] >= MaxPerKind {
			return document{}, ReasonMalformed
		}
		ids[entry.NameID], keys[key], revisions[entry.Revision] = true, true, true
		counts[entry.Kind]++
		out.Entries = append(out.Entries, entry)
	}
	return out, ""
}

// parseEntry reads one entry with the exact member set of its file version.
// A version 1 entry has no note and no hidden choice and is of the scheduled
// or route kind. A version 2 entry carries both members, and both belong to a
// process entry alone: a scheduled or route entry has an empty note and
// hidden false.
func parseEntry(raw json.RawMessage, version uint64) (Entry, bool) {
	members, err := StrictObject(raw)
	if err != nil {
		return Entry{}, false
	}
	note, noteOK, hidden, hiddenOK := "", true, false, true
	if version == 1 {
		if !HasMembers(members, "nameId", "kind", "key", "binding", "name", "revision", "savedAt") {
			return Entry{}, false
		}
	} else {
		if !HasMembers(members, "nameId", "kind", "key", "binding", "name", "note", "hidden", "revision", "savedAt") {
			return Entry{}, false
		}
		note, noteOK = StrictString(members["note"])
		hidden, hiddenOK = StrictBool(members["hidden"])
	}
	nameID, idOK := StrictString(members["nameId"])
	kind, kindOK := StrictString(members["kind"])
	key, keyOK := StrictString(members["key"])
	binding, bindingOK := StrictString(members["binding"])
	name, nameOK := StrictString(members["name"])
	revision, revisionOK := StrictRevision(members["revision"])
	saved, savedOK := StrictString(members["savedAt"])
	if !idOK || !kindOK || !keyOK || !bindingOK || !nameOK || !noteOK || !hiddenOK || !revisionOK || !savedOK {
		return Entry{}, false
	}
	savedAt, err := time.Parse(time.RFC3339Nano, saved)
	if err != nil || revision == 0 || !nameIDPattern.MatchString(nameID) || !digestPattern.MatchString(key) || !digestPattern.MatchString(binding) {
		return Entry{}, false
	}
	switch Kind(kind) {
	case KindScheduled, KindRoute:
		if trimmed, problem := ValidateName(name); problem != "" || trimmed != name || note != "" || hidden {
			return Entry{}, false
		}
	case KindProcess:
		// Stored settings are exactly what a save would store again.
		if settled, err := ValidateSettings(Settings{Name: name, Note: note, Hidden: hidden}); version == 1 || err != nil || settled.Name != name || settled.Note != note {
			return Entry{}, false
		}
	default:
		return Entry{}, false
	}
	return Entry{NameID: nameID, Kind: Kind(kind), Key: key, Binding: binding, Name: name, Note: note, Hidden: hidden, Revision: revision, SavedAt: savedAt.UTC()}, true
}

// encodeDocument writes the file content. Markup characters stay literal, so
// a name costs at most twice its bytes.
func encodeDocument(hostID string, revision uint64, entries []Entry) ([]byte, error) {
	if entries == nil {
		entries = []Entry{}
	}
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(document{Version: fileVersion, HostID: hostID, Revision: revision, Entries: entries}); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

// View is a detached copy of what the store holds.
type View struct {
	Available  bool
	Writable   bool
	Persistent bool
	Reason     *Reason
	Revision   uint64
	Entries    []Entry
}

func (s *Store) View() View {
	s.core.Lock()
	defer s.core.Unlock()
	return s.view()
}

// view is View for a caller that holds the lock.
func (s *Store) view() View {
	status := s.core.StatusLocked()
	return View{
		Available:  status.Available,
		Writable:   status.Writable,
		Persistent: status.Persistent,
		Reason:     status.Reason,
		Revision:   status.Revision,
		Entries:    append([]Entry{}, s.core.ValueLocked()...),
	}
}

// Writable reports whether the store takes an edit now.
func (s *Store) Writable() bool {
	return s.core.Writable()
}

// Lookup returns the entry with the name ID.
func (s *Store) Lookup(nameID string) (Entry, bool) {
	s.core.Lock()
	defer s.core.Unlock()
	entries := s.core.ValueLocked()
	if index := s.byID(nameID); index >= 0 {
		return entries[index], true
	}
	return Entry{}, false
}

// Close ends the store's edits and waits for one in flight, so the caller may
// release the instance lock afterwards. The names stay readable.
func (s *Store) Close() {
	s.core.Close(nil)
}

// Committed is what one accepted edit left in the store. View is a detached
// copy of the document as that edit committed it, taken under the store's
// mutex before any other edit can run, so it holds this edit and no later
// one. Subject is the name ID of the entry the edit wrote, or of the entry it
// removed, which is then no longer among the entries. An edit that changed
// nothing, because the settings or the target were the stored ones, names
// the entry it addressed.
type Committed struct {
	View    View
	Subject string
}

// edit runs one edit under the store's mutex and returns what it committed.
// run returns the subject of the edit. A refused, failed or uncertain edit
// returns its error and no state: nothing may be answered as saved from it.
func (s *Store) edit(run func() (string, error)) (Committed, error) {
	s.core.Lock()
	defer s.core.Unlock()
	subject, err := run()
	if err != nil {
		return Committed{}, err
	}
	return Committed{View: s.view(), Subject: subject}, nil
}

// Save names a scheduled or route target. ifRevision 0 creates the entry and
// is refused when the target's key has one. Any other value must be the
// revision of the key's entry, whose stored binding must be the target's; the
// same text then changes nothing and advances nothing.
func (s *Store) Save(target Association, name string, ifRevision uint64) (Committed, error) {
	return s.edit(func() (string, error) { return s.save(target, Settings{Name: name}, ifRevision, false) })
}

// SaveSettings is Save for a process target: it creates the entry of the
// target's program or replaces all its settings together under one revision,
// the hidden choice with the name and the note.
func (s *Store) SaveSettings(target Association, settings Settings, ifRevision uint64) (Committed, error) {
	return s.edit(func() (string, error) { return s.save(target, settings, ifRevision, true) })
}

// save, replace, remove and reassociate are the edits themselves. Each
// returns the name ID of its subject. The caller holds the lock.
func (s *Store) save(target Association, settings Settings, ifRevision uint64, process bool) (string, error) {
	revision, settings, err := s.begin(settings, process)
	if err != nil {
		return "", err
	}
	if (target.Kind == KindProcess) != process {
		return "", ErrKindMismatch
	}
	entries := s.core.ValueLocked()
	name := settings.Name
	index := s.byKey(target.Kind, target.Key)
	if ifRevision == 0 {
		if index >= 0 {
			return "", ErrConflict
		}
		count := 0
		for _, entry := range entries {
			if entry.Kind == target.Kind {
				count++
			}
		}
		if count >= MaxPerKind {
			return "", ErrEntryLimit
		}
		nameID, err := s.newNameID()
		if err != nil {
			return "", ErrWriteFailed
		}
		created := Entry{NameID: nameID, Kind: target.Kind, Key: target.Key, Binding: target.Binding, Name: name, Note: settings.Note, Hidden: settings.Hidden, Revision: revision, SavedAt: s.stamp()}
		return nameID, s.commit(append(append([]Entry{}, entries...), created))
	}
	if index < 0 || entries[index].Revision != ifRevision {
		return "", ErrConflict
	}
	if entries[index].Binding != target.Binding {
		return "", ErrNeedsReassociation
	}
	nameID := entries[index].NameID
	return nameID, s.rename(index, settings, revision)
}

// Rename changes the text of an existing scheduled or route entry by its name
// ID. It needs no current target, so a name whose target is absent can still
// be renamed. A process entry is refused: its settings are replaced together.
func (s *Store) Rename(nameID, name string, ifRevision uint64) (Committed, error) {
	return s.edit(func() (string, error) { return s.replace(nameID, Settings{Name: name}, ifRevision, false) })
}

// Replace is Rename for a process entry: all its settings are replaced
// together, also while its program is not listed.
func (s *Store) Replace(nameID string, settings Settings, ifRevision uint64) (Committed, error) {
	return s.edit(func() (string, error) { return s.replace(nameID, settings, ifRevision, true) })
}

func (s *Store) replace(nameID string, settings Settings, ifRevision uint64, process bool) (string, error) {
	revision, settings, err := s.begin(settings, process)
	if err != nil {
		return "", err
	}
	entries := s.core.ValueLocked()
	index := s.byID(nameID)
	if index < 0 || entries[index].Revision != ifRevision {
		return "", ErrConflict
	}
	if (entries[index].Kind == KindProcess) != process {
		return "", ErrKindMismatch
	}
	return nameID, s.rename(index, settings, revision)
}

// Remove deletes an entry by its name ID. The global revision advances and
// is kept, also when no entry remains. The committed state names the removed
// entry as its subject and no longer holds it.
func (s *Store) Remove(nameID string, ifRevision uint64) (Committed, error) {
	return s.edit(func() (string, error) { return s.remove(nameID, ifRevision) })
}

func (s *Store) remove(nameID string, ifRevision uint64) (string, error) {
	if _, err := s.next(); err != nil {
		return "", err
	}
	entries := s.core.ValueLocked()
	index := s.byID(nameID)
	if index < 0 || entries[index].Revision != ifRevision {
		return "", ErrConflict
	}
	return nameID, s.commit(append(append([]Entry{}, entries[:index]...), entries[index+1:]...))
}

// Reassociate attaches an existing name to another target of its kind, or to
// the changed binding of its own key. A target another entry names is
// refused: names are never merged or overwritten. The settings of a process
// entry move together, its hidden choice included.
func (s *Store) Reassociate(nameID string, target Association, ifRevision uint64) (Committed, error) {
	return s.edit(func() (string, error) { return s.reassociate(nameID, target, ifRevision) })
}

func (s *Store) reassociate(nameID string, target Association, ifRevision uint64) (string, error) {
	revision, err := s.next()
	if err != nil {
		return "", err
	}
	current := s.core.ValueLocked()
	index := s.byID(nameID)
	if index < 0 || current[index].Revision != ifRevision {
		return "", ErrConflict
	}
	if current[index].Kind != target.Kind {
		return "", ErrKindMismatch
	}
	if owner := s.byKey(target.Kind, target.Key); owner >= 0 && owner != index {
		return "", ErrTargetNamed
	}
	if current[index].Key == target.Key && current[index].Binding == target.Binding {
		return nameID, nil
	}
	entries := append([]Entry{}, current...)
	entries[index].Key, entries[index].Binding, entries[index].Revision, entries[index].SavedAt = target.Key, target.Binding, revision, s.stamp()
	return nameID, s.commit(entries)
}

// next returns the revision an accepted edit would get. The caller holds the
// lock, as for every method below.
func (s *Store) next() (uint64, error) {
	if !s.core.WritableLocked() {
		return 0, ErrUnavailable
	}
	if s.core.RevisionLocked() >= MaxRevision {
		return 0, ErrRevisionLimit
	}
	return s.core.RevisionLocked() + 1, nil
}

// begin is next for an edit that carries settings, which it validates and
// trims: a name for a scheduled or route entry, which takes neither a note
// nor a hidden choice, and at least one of a name, a note and a hidden choice
// for a process entry.
func (s *Store) begin(settings Settings, process bool) (uint64, Settings, error) {
	revision, err := s.next()
	if err != nil {
		return 0, Settings{}, err
	}
	if process {
		settings, err = ValidateSettings(settings)
		return revision, settings, err
	}
	name, problem := ValidateName(settings.Name)
	if problem != "" {
		return 0, Settings{}, ErrNameInvalid
	}
	return revision, Settings{Name: name}, nil
}

// rename replaces the settings of an entry. Identical settings change nothing
// and advance nothing.
func (s *Store) rename(index int, settings Settings, revision uint64) error {
	current := s.core.ValueLocked()
	if current[index].Name == settings.Name && current[index].Note == settings.Note && current[index].Hidden == settings.Hidden {
		return nil
	}
	entries := append([]Entry{}, current...)
	entries[index].Name, entries[index].Note, entries[index].Hidden, entries[index].Revision, entries[index].SavedAt = settings.Name, settings.Note, settings.Hidden, revision, s.stamp()
	return s.commit(entries)
}

func (s *Store) byID(nameID string) int {
	for index, entry := range s.core.ValueLocked() {
		if entry.NameID == nameID {
			return index
		}
	}
	return -1
}

func (s *Store) byKey(kind Kind, key string) int {
	for index, entry := range s.core.ValueLocked() {
		if entry.Kind == kind && entry.Key == key {
			return index
		}
	}
	return -1
}

func (s *Store) stamp() time.Time { return s.now().UTC().Truncate(time.Second) }

func (s *Store) newNameID() (string, error) {
	for {
		var random [16]byte
		if _, err := rand.Read(random[:]); err != nil {
			return "", err
		}
		if nameID := hex.EncodeToString(random[:]); s.byID(nameID) < 0 {
			return nameID, nil
		}
	}
}

// commit makes the entries the stored document under the next revision. The
// write is confirmed only after temp write, sync, rename and directory sync:
// memory changes after that sequence and never before it.
func (s *Store) commit(entries []Entry) error {
	nextRevision := s.core.RevisionLocked() + 1
	data, err := encodeDocument(s.hostID, nextRevision, entries)
	if err != nil {
		return ErrWriteFailed
	}
	return s.core.CommitLocked(data, state.NamesSizeLimit, nextRevision, entries, parseForHost(s.hostID), privatestore.CommitErrors{
		LimitExceeded:  ErrEntryLimit,
		WriteFailed:    ErrWriteFailed,
		WriteUncertain: ErrWriteUncertain,
	})
}
