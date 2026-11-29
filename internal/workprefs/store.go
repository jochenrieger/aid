// Package workprefs keeps what the user chose in the Work area: the
// favourites and their order, the list form and the opening tab. It holds
// these preferences only. It never reads the catalogue, so a favourite is an
// opaque identifier, and it stores no catalogue record, thumbnail, token or
// path. The catalogue reader (internal/work) gains no write path through it.
package workprefs

import (
	"bytes"
	"encoding/json"
	"errors"
	"unicode"
	"unicode/utf8"

	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/privatestore"
	"github.com/jochenrieger/aid/internal/state"
)

const (
	// MaxPins bounds the favourites.
	MaxPins = 256
	// MaxPinBytes bounds one favourite's identifier in UTF-8 bytes.
	MaxPinBytes = 200
	// CollectionsVersion is the one layout version of the preferences.
	CollectionsVersion = 2
	// fileVersion is the version of the preferences file.
	fileVersion = 1
)

// Views and Groups are the closed sets of the list form and the opening tab,
// in the order the contract lists them.
var (
	Views  = []string{"compact", "cards"}
	Groups = []string{"favourites", "helper", "projects", "skills", "unassigned", "all"}
)

// The outcomes of a refused save. Their texts are the API's error codes.
var (
	// ErrUnavailable is a store that takes no edit.
	ErrUnavailable = errors.New("work-preferences-unavailable")
	// ErrInvalid is preferences of the right shape that break a value rule.
	// They are refused whole and never cut.
	ErrInvalid = errors.New("preferences-invalid")
	// ErrConflict is an expected revision that is not the store's.
	ErrConflict = errors.New("revision-conflict")
	// ErrRevisionLimit is a save that would change a store at MaxRevision.
	ErrRevisionLimit = errors.New("revision-limit")
	// ErrWriteFailed is a write that failed before its rename: nothing
	// changed on disk or in memory.
	ErrWriteFailed = errors.New("work-preferences-write-failed")
	// ErrWriteUncertain is a write whose rename happened and whose directory
	// sync failed: neither success nor an unchanged store may be claimed.
	ErrWriteUncertain = errors.New("work-preferences-write-uncertain")
)

// Filters is the opening tab.
type Filters struct {
	Group string `json:"group"`
}

// Preferences is the stored value, in the shape the page's launcher uses.
// Pins are catalogue identifiers in the favourites' order.
type Preferences struct {
	Pins               []string `json:"pins"`
	View               string   `json:"view"`
	Filters            Filters  `json:"filters"`
	CollectionsVersion uint64   `json:"collectionsVersion"`
}

func (p Preferences) clone() Preferences {
	p.Pins = append([]string{}, p.Pins...)
	return p
}

// Equal reports whether two sets of preferences are the same, pin for pin in
// order.
func (p Preferences) Equal(other Preferences) bool {
	if p.View != other.View || p.Filters != other.Filters || p.CollectionsVersion != other.CollectionsVersion || len(p.Pins) != len(other.Pins) {
		return false
	}
	for i, pin := range p.Pins {
		if pin != other.Pins[i] {
			return false
		}
	}
	return true
}

// Decode reads preferences of exactly their shape: the four members, filters
// with exactly group, and the JSON type of each. It judges no value. The file
// and the request share it.
func Decode(raw json.RawMessage) (Preferences, bool) {
	members, err := names.StrictObject(raw)
	if err != nil || !names.HasMembers(members, "pins", "view", "filters", "collectionsVersion") {
		return Preferences{}, false
	}
	filters, err := names.StrictObject(members["filters"])
	if err != nil || !names.HasMembers(filters, "group") {
		return Preferences{}, false
	}
	view, viewOK := names.StrictString(members["view"])
	group, groupOK := names.StrictString(filters["group"])
	version, versionOK := names.StrictRevision(members["collectionsVersion"])
	var rows []json.RawMessage
	list := bytes.TrimSpace(members["pins"])
	if !viewOK || !groupOK || !versionOK || len(list) == 0 || list[0] != '[' || json.Unmarshal(list, &rows) != nil {
		return Preferences{}, false
	}
	pins := make([]string, 0, len(rows))
	for _, row := range rows {
		pin, ok := names.StrictString(row)
		if !ok {
			return Preferences{}, false
		}
		pins = append(pins, pin)
	}
	return Preferences{Pins: pins, View: view, Filters: Filters{Group: group}, CollectionsVersion: version}, true
}

func oneOf(values []string, value string) bool {
	for _, known := range values {
		if value == known {
			return true
		}
	}
	return false
}

// Validate judges the values of decoded preferences: the count, each
// identifier's length and characters, a repeated identifier, the list form,
// the tab and the layout version. An identifier is not trimmed or rewritten.
func Validate(p Preferences) error {
	if len(p.Pins) > MaxPins || !oneOf(Views, p.View) || !oneOf(Groups, p.Filters.Group) || p.CollectionsVersion != CollectionsVersion {
		return ErrInvalid
	}
	seen := make(map[string]bool, len(p.Pins))
	for _, pin := range p.Pins {
		if pin == "" || len(pin) > MaxPinBytes || !utf8.ValidString(pin) || seen[pin] {
			return ErrInvalid
		}
		for _, r := range pin {
			// The replacement character is what a decoder puts in place of invalid input.
			if r == utf8.RuneError || unicode.Is(unicode.Cc, r) {
				return ErrInvalid
			}
		}
		seen[pin] = true
	}
	return nil
}

// Persistence is the storage seam: the whole document, read once and replaced
// whole. Replace reports state.ErrNamesUncertain when the new content is
// visible and its durability is not known; any other error means the stored
// content is as it was.
type Persistence = privatestore.Persistence

var storeReasons = privatestore.Reasons[names.Reason]{
	UnsafeFile:          names.ReasonUnsafeFile,
	Oversize:            names.ReasonOversize,
	Unreadable:          names.ReasonUnreadable,
	DurabilityUncertain: names.ReasonDurabilityUncertain,
}

// document is the preferences file. It exists only after the first accepted
// save, so its revision is at least 1.
type document struct {
	Version     int         `json:"version"`
	HostID      string      `json:"hostId"`
	Revision    uint64      `json:"revision"`
	Preferences Preferences `json:"preferences"`
}

// Store holds the preferences in memory and serializes every save, the write
// of the file included, under one mutex.
type Store struct {
	core   *privatestore.Core[*Preferences, names.Reason]
	hostID string
}

func parseForHost(hostID string) privatestore.ParseFunc[*Preferences, names.Reason] {
	return func(data []byte) (uint64, *Preferences, names.Reason) {
		parsed, problem := parseDocument(data, hostID)
		if problem != "" {
			return 0, nil, problem
		}
		prefs := parsed.Preferences
		return parsed.Revision, &prefs, ""
	}
}

// OpenMemory is the store of fixture mode and of platforms without
// persistence. It keeps the preferences for the life of the process and
// reads, stats and creates no file.
func OpenMemory(hostID string) *Store {
	return &Store{core: privatestore.NewMemory[*Preferences](storeReasons, nil), hostID: hostID}
}

// Unavailable is a store that serves its reason and refuses every save.
func Unavailable(hostID string, reason names.Reason, persistent bool) *Store {
	return &Store{core: privatestore.NewUnavailable[*Preferences](storeReasons, nil, reason, persistent), hostID: hostID}
}

// OpenFile opens the production store on work-preferences.json in the private
// state directory, under the caller's instance lock. It never fails: a file
// or directory that cannot be used leaves an unavailable store with its
// reason and is not touched. A platform without persistence gets a memory
// store.
func OpenFile(directory, hostID string) *Store {
	return &Store{
		core: privatestore.OpenFile(func() (*state.NamesFile, error) {
			return state.OpenWorkPreferences(directory)
		}, storeReasons, nil, parseForHost(hostID)),
		hostID: hostID,
	}
}

// Open reads the document once. A missing file is an empty store. Content
// that is unsafe, unreadable, malformed, of another host or of a newer
// version leaves an unavailable store and stays as it is.
func Open(persistence Persistence, hostID string) *Store {
	return &Store{
		core:   privatestore.Open(persistence, storeReasons, nil, parseForHost(hostID)),
		hostID: hostID,
	}
}

// parseDocument validates a preferences file strictly. The version is read
// first, so a later format is reported as such whatever else it holds.
func parseDocument(data []byte, hostID string) (document, names.Reason) {
	members, err := names.StrictObject(data)
	if err != nil {
		return document{}, names.ReasonMalformed
	}
	version, ok := names.StrictRevision(members["version"])
	if !ok || version < 1 {
		return document{}, names.ReasonMalformed
	}
	if version > fileVersion {
		return document{}, names.ReasonNewerVersion
	}
	host, hostOK := names.StrictString(members["hostId"])
	revision, revisionOK := names.StrictRevision(members["revision"])
	if !names.HasMembers(members, "version", "hostId", "revision", "preferences") || !hostOK || !revisionOK || revision == 0 {
		return document{}, names.ReasonMalformed
	}
	if host != hostID {
		return document{}, names.ReasonForeignHost
	}
	preferences, shaped := Decode(members["preferences"])
	if !shaped || Validate(preferences) != nil {
		return document{}, names.ReasonMalformed
	}
	return document{Version: fileVersion, HostID: host, Revision: revision, Preferences: preferences}, ""
}

// encodeDocument writes the file content. Markup characters stay literal, so
// an identifier costs at most twice its bytes.
func encodeDocument(hostID string, revision uint64, preferences Preferences) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(document{Version: fileVersion, HostID: hostID, Revision: revision, Preferences: preferences}); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

// View is a detached copy of what the store holds. Preferences is nil while
// nothing is saved and while the store is unavailable.
type View struct {
	Available   bool
	Writable    bool
	Persistent  bool
	Reason      *names.Reason
	Revision    uint64
	Preferences *Preferences
}

func (s *Store) View() View {
	s.core.Lock()
	defer s.core.Unlock()
	return s.view()
}

// view is View for a caller that holds the lock.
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
		if prefs := s.core.ValueLocked(); prefs != nil {
			held := prefs.clone()
			view.Preferences = &held
		}
	}
	return view
}

// Close ends the store's saves and waits for one in flight, so the caller may
// release the instance lock afterwards. The preferences stay readable.
func (s *Store) Close() {
	s.core.Close(nil)
}

// Save replaces the whole document. ifRevision must be the store's revision,
// which is 0 while nothing is saved; an accepted save advances it by one.
// Preferences equal to the stored ones change nothing, write nothing and
// advance nothing, also at MaxRevision.
//
// The returned view is the document this save committed, or the unchanged one
// for identical preferences, taken under the same mutex: a save that follows
// at once never shows in it. After an error it is the zero view.
func (s *Store) Save(preferences Preferences, ifRevision uint64) (View, error) {
	s.core.Lock()
	defer s.core.Unlock()
	if !s.core.WritableLocked() {
		return View{}, ErrUnavailable
	}
	if err := Validate(preferences); err != nil {
		return View{}, err
	}
	if ifRevision != s.core.RevisionLocked() {
		return View{}, ErrConflict
	}
	if current := s.core.ValueLocked(); current != nil && current.Equal(preferences) {
		return s.view(), nil
	}
	if s.core.RevisionLocked() >= names.MaxRevision {
		return View{}, ErrRevisionLimit
	}
	if err := s.commit(preferences.clone()); err != nil {
		return View{}, err
	}
	return s.view(), nil
}

// commit makes the preferences the stored document under the next revision.
// The write is confirmed only after temp write, sync, rename and directory
// sync: memory changes after that sequence and never before it.
func (s *Store) commit(preferences Preferences) error {
	nextRevision := s.core.RevisionLocked() + 1
	data, err := encodeDocument(s.hostID, nextRevision, preferences)
	if err != nil {
		return ErrWriteFailed
	}
	stored := preferences
	return s.core.CommitLocked(data, 0, nextRevision, &stored, parseForHost(s.hostID), privatestore.CommitErrors{
		WriteFailed:    ErrWriteFailed,
		WriteUncertain: ErrWriteUncertain,
	})
}
