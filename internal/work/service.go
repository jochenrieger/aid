// Package work serves the catalogue service's saved launcher projection and
// its named covers and optional saved folder evidence. It reads only fixed
// locations below one configured directory, starts no process, opens no
// connection and writes nothing. The
// catalogue producer stays the only collector and writer.
package work

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/jochenrieger/aid/internal/platform"
	"github.com/jochenrieger/aid/internal/setupstore"
)

var emptyDirectoryDigest = func() string {
	sum := sha256.Sum256(nil)
	return hex.EncodeToString(sum[:])
}()

type cachedPresentation struct {
	valid         bool
	name          string
	file          os.FileInfo
	dirIdentity   os.FileInfo
	sourceContext string
	value         *Presentation
}

func sameFileIdentity(a, b os.FileInfo) bool {
	return a != nil && b != nil && os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime()) && a.Mode() == b.Mode()
}

const Schema = "aid.work/v1"

// DirectorySchema is the projection contract the catalogue service writes.
const DirectorySchema = "aid-directory/1"

const ProjectionLimit = 4 << 20
const ThumbnailLimit = 512 << 10

// StaleAfter is the age of the metadata from which the catalogue service is
// reported as possibly stopped.
const StaleAfter = 15 * time.Minute

// Statuses is the closed set of envelope states, in documented order.
var Statuses = []string{"ok", "unconfigured", "missing", "unsafe", "invalid", "too-large"}

// Reasons is the closed set of envelope reasons besides null.
var Reasons = []string{"work-unconfigured", "work-platform-unsupported", "projection-missing", "projection-unsafe", "projection-invalid", "projection-size-limit"}

// ConnectionStates is the closed set of connection states.
var ConnectionStates = []string{"connected", "offline", "error"}

type Connection struct {
	State   string `json:"state"`
	Message string `json:"message"`
}

// Provider describes collection availability, independently of projection health.
type Provider struct {
	Mode             string  `json:"mode"`
	RefreshAvailable bool    `json:"refreshAvailable"`
	Reason           *string `json:"reason"`
}
type Envelope struct {
	SourceContext *string         `json:"sourceContext"`
	Provider      Provider        `json:"provider"`
	Schema        string          `json:"schema"`
	Status        string          `json:"status"`
	Reason        *string         `json:"reason"`
	Connection    Connection      `json:"connection"`
	Directory     json.RawMessage `json:"directory"`
	Presentation  *Presentation   `json:"presentation,omitempty"`
}

// Config is application wiring, never HTTP input. Directory is the absolute
// catalogue state directory that holds directory.json; empty leaves Work
// unconfigured. Fixture returns before any file is inspected or opened.
type Config struct {
	Fixture   string
	Directory string
	// Provider is a local lifecycle view. It never starts or refreshes collection.
	Provider func() Provider
	// CatalogueEvidence binds selected reads to their confirmed registration.
	// DirectoryReader is a synthetic seam; nil selects the native reader.
	// RegistrationLost marks the owning lifecycle unavailable without collecting.
	CatalogueEvidence *setupstore.Evidence
	DirectoryReader   platform.DirectoryReader
	RegistrationLost  func()
	// FixtureContext is explicitly injected synthetic provenance, never host proof.
	FixtureContext string
	now            func() time.Time
	// hook runs between an inspection and the open that follows it. Only
	// tests set it, to replace a file at exactly that moment.
	hook func(stage string)
}

type Service struct {
	config           Config
	mu               sync.Mutex
	registrationLost bool
	root             *catalogueRoot
	closed           bool
	// identity is the inspected projection file the cached result belongs to.
	identity        os.FileInfo
	status          string
	reason          *string
	directory       json.RawMessage
	directoryDigest string
	records         []setupstore.Record
	recordsOK       bool
	pres            cachedPresentation
	view            projection
	cover           []byte
	// created fixes the fixture's connection state for the instance's life.
	created time.Time
}

func pointer(s string) *string { return &s }

func projectSetupRecords(data []byte) (string, []setupstore.Record, bool) {
	if len(data) == 0 {
		return emptyDirectoryDigest, nil, false
	}
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	var projection struct {
		Projects []struct {
			ID         any `json:"id"`
			RecordKey  any `json:"record_key"`
			Kind       any `json:"kind"`
			Repository any `json:"repository"`
			Collection any `json:"collection"`
		} `json:"projects"`
	}
	if json.Unmarshal(data, &projection) != nil {
		return digest, nil, false
	}
	rows := make([]setupstore.Record, 0, len(projection.Projects))
	for _, row := range projection.Projects {
		kind, _ := row.Kind.(string)
		key, _ := row.RecordKey.(string)
		path, _ := row.Repository.(string)
		if kind != "project" || key == "" || path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path {
			continue
		}
		record := setupstore.Record{Key: key, Path: path}
		if id, _ := row.ID.(string); id != "" {
			record.ProjectID = &id
		}
		record.Collection, _ = row.Collection.(string)
		rows = append(rows, record)
	}
	return digest, rows, true
}

func New(config Config) *Service {
	if config.now == nil {
		config.now = time.Now
	}
	if config.hook == nil {
		config.hook = func(string) {}
	}
	if config.CatalogueEvidence != nil {
		evidence := *config.CatalogueEvidence
		config.CatalogueEvidence = &evidence
	}
	s := &Service{config: config, status: "unconfigured", reason: pointer("work-unconfigured"), directoryDigest: emptyDirectoryDigest}
	if config.Fixture != "" {
		s.created = config.now()
		s.directory, s.cover = fixtureDirectory(config.Fixture, s.created), fixtureCover()
		s.view, _ = validate(s.directory)
		s.directoryDigest, s.records, s.recordsOK = projectSetupRecords(s.directory)
		s.status, s.reason = "ok", nil
	}
	if s.live() {
		var err error
		s.root, err = openWorkCatalogue(config, s.provider().Mode == "bundled")
		if s.root == nil {
			s.loseRegistration()
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errUnsupported) {
				s.fail(err)
			}
		}
	}
	return s
}

// SetupRecords returns the cached projected project records and SHA-256 version
// for the current directory without cloning directory bytes or reading optional
// presentation files. It still refreshes and verifies directory proof on every call.
func (s *Service) SetupRecords() setupstore.Records {
	s.mu.Lock()
	defer s.mu.Unlock()
	provider := s.provider()
	if s.live() && !(provider.Mode == "bundled" && !provider.RefreshAvailable) {
		s.refresh()
	}
	proof := s.sourceContext()
	provider = s.provider()
	if provider.Mode == "bundled" && !provider.RefreshAvailable {
		proof = nil
	}
	version := s.directoryDigest
	if version == "" {
		version = emptyDirectoryDigest
	}
	unavailable := setupstore.Records{Version: "unavailable:" + version}
	if s.status != "ok" || proof == nil || s.registrationLost || (provider.Mode == setupstore.ModeBundled && !provider.RefreshAvailable) || !s.recordsOK {
		return unavailable
	}
	rows := make([]setupstore.Record, len(s.records))
	for i, rec := range s.records {
		if rec.ProjectID != nil {
			id := *rec.ProjectID
			rec.ProjectID = &id
		}
		rows[i] = rec
	}
	return setupstore.Records{Available: true, Version: "available:" + version, Rows: rows}
}

// CatalogueProject is one project entry of the current projection.
type CatalogueProject struct {
	Key string
	ID  string
	// Covered reports a cover the projection names for this project ID.
	Covered bool
}

// Projects returns the project entries of the current projection, or false
// while it is not proven current. It refreshes as SetupRecords does.
func (s *Service) Projects() ([]CatalogueProject, bool) {
	if !s.SetupRecords().Available {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.view.projects), true
}

func (s *Service) live() bool { return s.config.Fixture == "" && s.config.Directory != "" }

// View inspects the saved projection on every call and parses it again only
// when the file was replaced. Optional saved folder evidence is checked
// separately on each view and cannot invalidate a valid projection.
func (s *Service) View() Envelope {
	s.mu.Lock()
	defer s.mu.Unlock()
	provider := s.provider()
	if s.live() && !(provider.Mode == "bundled" && !provider.RefreshAvailable) {
		s.refresh()
	}
	proof := s.sourceContext()
	provider = s.provider()
	// A retained projection skipped after worker refusal is display-only. The
	// independent SourceContext method can still prove configured readiness.
	if provider.Mode == "bundled" && !provider.RefreshAvailable {
		proof = nil
	}
	e := Envelope{SourceContext: proof, Provider: provider, Schema: Schema, Status: s.status, Reason: s.reason, Directory: bytes.Clone(s.directory)}
	e.Presentation = s.presentation(proof)
	// Optional evidence drift also withdraws this response's source proof.
	if s.registrationLost {
		e.SourceContext = nil
		e.Presentation = nil
	}
	switch s.status {
	case "ok":
		now := s.config.now()
		if s.config.Fixture != "" {
			now = s.created
		}
		e.Connection = s.view.connection(now)
	case "unconfigured":
		e.Connection = Connection{State: "error", Message: "No project list is set up for this AID."}
	case "missing":
		e.Connection = Connection{State: "error", Message: "There is no saved project list yet. If this stays, check the source of the list, then choose Reload."}
	default:
		e.Connection = Connection{State: "error", Message: "The saved project list could not be read safely. Check the source of the list, then choose Reload."}
	}
	if provider.Mode == "bundled" || s.registrationLost {
		if !provider.RefreshAvailable && (provider.Mode == "bundled" || s.directory != nil) {
			e.Connection = Connection{State: "offline", Message: "The project list cannot be updated. The saved list may be stale."}
		} else if provider.Reason != nil && *provider.Reason == "catalogue-refresh-failed" {
			e.Connection = Connection{State: "offline", Message: "The last update of the project list failed. Showing the saved list."}
		}
	}
	return e
}
func (s *Service) provider() Provider {
	if s.config.Fixture != "" {
		return Provider{Mode: "fixture", Reason: pointer("refresh-fixture")}
	}
	if s.registrationLost {
		mode := "external"
		if s.config.Provider != nil {
			mode = s.config.Provider().Mode
		}
		return Provider{Mode: mode, Reason: pointer("catalogue-unavailable")}
	}
	if s.config.Provider != nil {
		return s.config.Provider()
	}
	if s.config.Directory != "" {
		return Provider{Mode: "external", Reason: pointer("refresh-external")}
	}
	return Provider{Mode: "none", Reason: pointer("refresh-unconfigured")}
}

// Thumbnail returns one cover the current projection names. The projection is
// inspected again on every call: a missing, unsafe or invalid projection
// refuses every name, and membership never comes from an earlier read alone.
func (s *Service) Thumbnail(name string) (data []byte, contentType string, ok bool) {
	if !thumbnailName.MatchString(name) {
		return nil, "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.config.Fixture != "" {
		if _, named := s.view.covers[name]; !named {
			return nil, "", false
		}
		return bytes.Clone(s.cover), "image/png", true
	}
	if p := s.provider(); !s.live() || p.Mode == "bundled" && !p.RefreshAvailable {
		return nil, "", false
	}
	root := s.refresh()
	if root == nil {
		return nil, "", false
	}
	if _, named := s.view.covers[name]; s.status != "ok" || !named {
		return nil, "", false
	}
	data, contentType, err := readThumbnail(root.Root, name, s.config.hook)
	s.config.hook("thumbnail-read")
	if root.verify() != nil {
		s.loseRegistration()
		return nil, "", false
	}
	return data, contentType, err == nil
}

// refresh brings the cached projection up to date and returns the held
// catalogue root, or nil when the directory itself is not usable. Ownership
// and permissions are checked before a cached result is reused.
func (s *Service) refresh() *catalogueRoot {
	root := s.root
	if s.registrationLost || s.closed {
		return nil
	}
	if root == nil || root.verify() != nil {
		s.loseRegistration()
		return nil
	}
	info, err := inspectFile(root.Root, projectionName, ProjectionLimit)
	if err != nil {
		if root.verify() != nil {
			s.loseRegistration()
			return nil
		}
		s.fail(err)
		return root
	}
	if sameFileIdentity(info, s.identity) {
		s.config.hook("cached-read")
		if root.verify() != nil {
			s.loseRegistration()
			return nil
		}
		return root
	}
	s.config.hook("projection")
	data, err := readFile(root.Root, projectionName, ProjectionLimit, info)
	s.config.hook("read-complete")
	if root.verify() != nil {
		s.loseRegistration()
		return nil
	}
	if err != nil {
		s.fail(err)
		return root
	}
	s.identity, s.directory, s.directoryDigest, s.records, s.recordsOK, s.pres = info, nil, emptyDirectoryDigest, nil, false, cachedPresentation{}
	view, valid := validate(data)
	if !valid {
		s.status, s.reason, s.view = "invalid", pointer("projection-invalid"), projection{}
		return root
	}
	s.status, s.reason, s.directory, s.view = "ok", nil, data, view
	s.directoryDigest, s.records, s.recordsOK = projectSetupRecords(data)
	return root
}

// loseRegistration is sticky for this reader instance. Never discard a
// validated cached projection or use a replacement as the old producer.
func (s *Service) loseRegistration() {
	s.pres = cachedPresentation{}
	if s.registrationLost {
		return
	}
	s.registrationLost = true
	if s.directory == nil {
		s.status, s.reason = "unsafe", pointer("projection-unsafe")
	}
	if s.config.RegistrationLost != nil {
		s.config.RegistrationLost()
	}
}

func (s *Service) fail(err error) {
	s.identity, s.directory, s.directoryDigest, s.records, s.recordsOK, s.pres, s.view = nil, nil, emptyDirectoryDigest, nil, false, cachedPresentation{}, projection{}
	switch {
	case errors.Is(err, errUnsupported):
		s.status, s.reason = "unsafe", pointer("work-platform-unsupported")
	case errors.Is(err, errTooLarge):
		s.status, s.reason = "too-large", pointer("projection-size-limit")
	case errors.Is(err, fs.ErrNotExist):
		s.status, s.reason = "missing", pointer("projection-missing")
	default:
		s.status, s.reason = "unsafe", pointer("projection-unsafe")
	}
}
