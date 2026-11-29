// Package servicesettings keeps persistent Services observation preferences:
// which optional source families are enabled and which local container runtime
// is preferred. It stores typed booleans and closed runtime names only, never
// filesystem paths, commands, sockets, or tokens.
package servicesettings

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/privatestore"
	"github.com/jochenrieger/aid/internal/state"
)

const fileVersion = 1

// ContainerRuntimes is the closed set of accepted container runtime choices.
var ContainerRuntimes = []string{"auto", "orbstack", "docker-desktop", "colima", "lima", "podman"}

// The outcomes of a refused save. Their texts are the API's error codes.
var (
	ErrUnavailable    = errors.New("services-settings-unavailable")
	ErrInvalid        = errors.New("services-settings-invalid")
	ErrConflict       = errors.New("revision-conflict")
	ErrRevisionLimit  = errors.New("revision-limit")
	ErrWriteFailed    = errors.New("services-settings-write-failed")
	ErrWriteUncertain = errors.New("services-settings-write-uncertain")
)

// Sources toggles optional observation source families in Services.
type Sources struct {
	Containers bool `json:"containers"`
	DDEV       bool `json:"ddev"`
	Tailscale  bool `json:"tailscale"`
	Launchd    bool `json:"launchd"`
}

// Settings is the stored Services configuration.
type Settings struct {
	Sources          Sources `json:"sources"`
	ContainerRuntime string  `json:"containerRuntime"`
}

// Default returns the initial Settings when nothing has been saved yet.
func Default() Settings {
	return Settings{
		Sources: Sources{
			Containers: true,
			DDEV:       true,
			Tailscale:  true,
			Launchd:    true,
		},
		ContainerRuntime: "auto",
	}
}

func strictBool(raw json.RawMessage) (bool, bool) {
	trimmed := bytes.TrimSpace(raw)
	switch string(trimmed) {
	case "true":
		return true, true
	case "false":
		return false, true
	default:
		return false, false
	}
}

// Decode reads Settings of exactly their shape: sources (with exact four
// booleans) and containerRuntime (string). It judges no enum value.
func Decode(raw json.RawMessage) (Settings, bool) {
	members, err := names.StrictObject(raw)
	if err != nil || !names.HasMembers(members, "sources", "containerRuntime") {
		return Settings{}, false
	}
	sourcesObj, err := names.StrictObject(members["sources"])
	if err != nil || !names.HasMembers(sourcesObj, "containers", "ddev", "tailscale", "launchd") {
		return Settings{}, false
	}
	containers, ok1 := strictBool(sourcesObj["containers"])
	ddev, ok2 := strictBool(sourcesObj["ddev"])
	tailscale, ok3 := strictBool(sourcesObj["tailscale"])
	launchd, ok4 := strictBool(sourcesObj["launchd"])
	runtimeName, ok5 := names.StrictString(members["containerRuntime"])
	if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 {
		return Settings{}, false
	}
	return Settings{
		Sources: Sources{
			Containers: containers,
			DDEV:       ddev,
			Tailscale:  tailscale,
			Launchd:    launchd,
		},
		ContainerRuntime: runtimeName,
	}, true
}

func oneOf(values []string, value string) bool {
	for _, known := range values {
		if value == known {
			return true
		}
	}
	return false
}

// Validate checks that decoded Settings use only closed values.
func Validate(s Settings) error {
	if !oneOf(ContainerRuntimes, s.ContainerRuntime) {
		return ErrInvalid
	}
	return nil
}

// Persistence is the whole-document storage seam.
type Persistence = privatestore.Persistence

var storeReasons = privatestore.Reasons[names.Reason]{
	UnsafeFile:          names.ReasonUnsafeFile,
	Oversize:            names.ReasonOversize,
	Unreadable:          names.ReasonUnreadable,
	DurabilityUncertain: names.ReasonDurabilityUncertain,
}

type document struct {
	Version  int      `json:"version"`
	HostID   string   `json:"hostId"`
	Revision uint64   `json:"revision"`
	Settings Settings `json:"settings"`
}

// Store holds Services settings in memory and serializes saves under one mutex.
type Store struct {
	core   *privatestore.Core[*Settings, names.Reason]
	hostID string
}

func parseForHost(hostID string) privatestore.ParseFunc[*Settings, names.Reason] {
	return func(data []byte) (uint64, *Settings, names.Reason) {
		parsed, problem := parseDocument(data, hostID)
		if problem != "" {
			return 0, nil, problem
		}
		settings := parsed.Settings
		return parsed.Revision, &settings, ""
	}
}

// OpenMemory creates an in-memory store for fixture mode or non-persistent platforms.
func OpenMemory(hostID string) *Store {
	return &Store{core: privatestore.NewMemory[*Settings](storeReasons, nil), hostID: hostID}
}

// Unavailable creates a store that reports reason and refuses every save.
func Unavailable(hostID string, reason names.Reason, persistent bool) *Store {
	return &Store{core: privatestore.NewUnavailable[*Settings](storeReasons, nil, reason, persistent), hostID: hostID}
}

// OpenFile opens services-settings.json in the private state directory under
// the caller's instance lock.
func OpenFile(directory, hostID string) *Store {
	return &Store{
		core: privatestore.OpenFile(func() (*state.NamesFile, error) {
			return state.OpenServicesSettings(directory)
		}, storeReasons, nil, parseForHost(hostID)),
		hostID: hostID,
	}
}

// Open reads the document once from persistence.
func Open(persistence Persistence, hostID string) *Store {
	return &Store{
		core:   privatestore.Open(persistence, storeReasons, nil, parseForHost(hostID)),
		hostID: hostID,
	}
}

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
	if !names.HasMembers(members, "version", "hostId", "revision", "settings") || !hostOK || !revisionOK || revision == 0 {
		return document{}, names.ReasonMalformed
	}
	if host != hostID {
		return document{}, names.ReasonForeignHost
	}
	settings, shaped := Decode(members["settings"])
	if !shaped || Validate(settings) != nil {
		return document{}, names.ReasonMalformed
	}
	return document{Version: fileVersion, HostID: host, Revision: revision, Settings: settings}, ""
}

func encodeDocument(hostID string, revision uint64, settings Settings) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(document{Version: fileVersion, HostID: hostID, Revision: revision, Settings: settings}); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

// View is a detached snapshot of the store state.
type View struct {
	Available  bool
	Writable   bool
	Persistent bool
	Reason     *names.Reason
	Revision   uint64
	Settings   *Settings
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
		if stored := s.core.ValueLocked(); stored != nil {
			held := *stored
			view.Settings = &held
		}
	}
	return view
}

func (s *Store) currentLocked() Settings {
	status := s.core.StatusLocked()
	if status.Available {
		if stored := s.core.ValueLocked(); stored != nil {
			return *stored
		}
	}
	return Default()
}

// Current returns the effective settings, falling back to Default() when
// nothing has been saved yet or when the store is unavailable.
func (s *Store) Current() Settings {
	if s == nil {
		return Default()
	}
	s.core.Lock()
	defer s.core.Unlock()
	return s.currentLocked()
}

// SourceEnabled reports whether the given collector source ID is enabled in
// Services settings. Native host observation is always enabled.
func (s *Store) SourceEnabled(sourceID string) bool {
	cur := s.Current()
	switch sourceID {
	case "containers":
		return cur.Sources.Containers
	case "ddev":
		return cur.Sources.DDEV
	case "tailscale":
		return cur.Sources.Tailscale
	case "launchd-definitions", "launchd-runtime", "launchd-disabled":
		return cur.Sources.Launchd
	default:
		return true
	}
}

// ContainerRuntime returns the preferred container runtime name ("auto" or a
// specific recognised runtime).
func (s *Store) ContainerRuntime() string {
	return s.Current().ContainerRuntime
}

// Close ends writes and waits for any in-flight save.
func (s *Store) Close() {
	s.core.Close(nil)
}

// Save replaces the stored settings if ifRevision matches the current revision.
func (s *Store) Save(settings Settings, ifRevision uint64) (View, error) {
	view, _, _, err := s.SaveTransition(settings, ifRevision)
	return view, err
}

// SaveTransition replaces the stored settings and reports, from inside the
// store mutex, whether this call itself changed the effective settings and
// whether containerRuntime changed (including when ErrWriteUncertain adopts
// the written document from disk). Rejected calls always report changed=false.
func (s *Store) SaveTransition(settings Settings, ifRevision uint64) (view View, changed bool, runtimeChanged bool, err error) {
	s.core.Lock()
	defer s.core.Unlock()
	if !s.core.WritableLocked() {
		return View{}, false, false, ErrUnavailable
	}
	if err := Validate(settings); err != nil {
		return View{}, false, false, err
	}
	if ifRevision != s.core.RevisionLocked() {
		return View{}, false, false, ErrConflict
	}
	if current := s.core.ValueLocked(); current != nil && *current == settings {
		return s.view(), false, false, nil
	}
	if s.core.RevisionLocked() >= names.MaxRevision {
		return View{}, false, false, ErrRevisionLimit
	}
	before := s.currentLocked()
	nextRevision := s.core.RevisionLocked() + 1
	data, err := encodeDocument(s.hostID, nextRevision, settings)
	if err != nil {
		return View{}, false, false, ErrWriteFailed
	}
	stored := settings
	commitErr := s.core.CommitLocked(data, 0, nextRevision, &stored, parseForHost(s.hostID), privatestore.CommitErrors{
		WriteFailed:    ErrWriteFailed,
		WriteUncertain: ErrWriteUncertain,
	})
	after := s.currentLocked()
	changed = after != before
	runtimeChanged = after.ContainerRuntime != before.ContainerRuntime
	if commitErr != nil {
		return View{}, changed, runtimeChanged, commitErr
	}
	return s.view(), changed, runtimeChanged, nil
}
