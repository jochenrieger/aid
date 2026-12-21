package setupstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/pathmatch"
	"github.com/jochenrieger/aid/internal/privatestore"
	"github.com/jochenrieger/aid/internal/state"
)

const (
	// CheckDeadline bounds one binding check.
	CheckDeadline = 2 * time.Second
	// CandidateLifetime is how long a candidate or cursor ID stays valid.
	CandidateLifetime = 10 * time.Minute
	// PageEntries bounds one directory page.
	PageEntries = 200
	// DirectoryEntries bounds the names read of one directory.
	DirectoryEntries = 4096
	// maxCandidates and maxCursors bound the memory-only IDs.
	maxCandidates = 16384
	maxCursors    = 64
)

// Running is the running dashboard's own parsed serve configuration: the
// applied topology. It is never read from a LaunchAgent file.
type Running struct {
	ProducerID         string
	Mode               string
	CatalogueDirectory string
	WorkspaceRoot      string
}

// Record is one project row of the running catalogue projection.
type Record struct {
	Key        string
	ProjectID  *string
	Path       string
	Collection string
}

// Records is the running projection's project rows. Available means the rows
// may participate in binding proof and association, independently of collector
// health. Version changes with the projection or its registration availability.
type Records struct {
	Available bool
	Version   string
	Rows      []Record
}

// Persistence is the storage seam: the whole document, read once and
// replaced whole. Replace reports state.ErrNamesUncertain when the new
// content is visible and its durability is not known.
type Persistence = privatestore.Persistence

var storeReasons = privatestore.Reasons[names.Reason]{
	UnsafeFile:          names.ReasonUnsafeFile,
	Oversize:            names.ReasonOversize,
	Unreadable:          names.ReasonUnreadable,
	DurabilityUncertain: names.ReasonDurabilityUncertain,
}

// Config is application wiring, never HTTP input.
type Config struct {
	HostID   string
	Platform Platform
	Policy   Policy
	Running  Running
	// Records reads the current project rows of the running catalogue.
	Records func() Records
	Now     func() time.Time
	// Deadline bounds one binding check; zero is CheckDeadline.
	Deadline time.Duration
}

func (c *Config) defaults() {
	if c.Platform == nil {
		c.Platform = Unsupported()
	}
	if c.Records == nil {
		c.Records = func() Records { return Records{} }
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Deadline <= 0 {
		c.Deadline = CheckDeadline
	}
}

// Store holds setup.json in memory. Every mutation of this store and of the
// Work organization runs under one serialized mutation lock (Exclusive);
// memory is guarded separately, so reads never wait for a filesystem check.
type Store struct {
	mutation  sync.Mutex
	runningMu sync.RWMutex
	core      *privatestore.Core[Setup, names.Reason]
	config    Config

	candidates candidates
	checker    checker
	surveys    atomic.Int32 // counts of suggested folders in flight
}

func (s *Store) running() Running {
	s.runningMu.RLock()
	defer s.runningMu.RUnlock()
	return s.config.Running
}

// SetRunning updates the dashboard's active running catalogue topology in-process
// (for example when bundled discovery activates without a process restart) and
// invalidates cached binding check results.
func (s *Store) SetRunning(next Running) {
	s.runningMu.Lock()
	s.config.Running = next
	s.runningMu.Unlock()
	s.checker.mu.Lock()
	s.checker.has = false
	s.checker.mu.Unlock()
}

func parseForHost(hostID string) privatestore.ParseFunc[Setup, names.Reason] {
	return func(data []byte) (uint64, Setup, names.Reason) {
		parsed, problem := parseDocument(data, hostID)
		if problem != "" {
			return 0, emptySetup(), problem
		}
		return parsed.Revision, parsed.Setup, ""
	}
}

func newStore(config Config, core *privatestore.Core[Setup, names.Reason]) *Store {
	config.defaults()
	return &Store{
		core:       core,
		config:     config,
		candidates: candidates{byID: map[string]*candidate{}, cursors: map[string]*cursor{}},
	}
}

// OpenMemory is the store of fixture mode and of platforms without
// persistence. It reads, stats and creates no file.
func OpenMemory(config Config) *Store {
	return newStore(config, privatestore.NewMemory(storeReasons, emptySetup))
}

// Unavailable serves its reason and refuses every write.
func Unavailable(config Config, reason names.Reason, persistent bool) *Store {
	return newStore(config, privatestore.NewUnavailable(storeReasons, emptySetup, reason, persistent))
}

// OpenFile opens setup.json in the private state directory under the
// caller's instance lock. A file or directory that cannot be used leaves an
// unavailable store with its reason and is not touched.
func OpenFile(directory string, config Config) *Store {
	core := privatestore.OpenFile(func() (*state.NamesFile, error) {
		return state.OpenSetup(directory)
	}, storeReasons, emptySetup, parseForHost(config.HostID))
	return newStore(config, core)
}

// Open reads the document once. A missing file is revision 0.
func Open(persistence Persistence, config Config) *Store {
	return newStore(config, privatestore.Open(persistence, storeReasons, emptySetup, parseForHost(config.HostID)))
}

// View is a detached copy of what the store holds. Setup is nil while the
// store is unavailable.
type View struct {
	Available  bool
	Writable   bool
	Persistent bool
	Reason     *names.Reason
	Revision   uint64
	Setup      *Setup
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
		setup := s.core.ValueLocked().clone()
		view.Setup = &setup
	}
	return view
}

// Close ends writes and waits for one in flight, so the caller may release
// the instance lock afterwards.
func (s *Store) Close() {
	s.mutation.Lock()
	defer s.mutation.Unlock()
	s.core.Close(nil)
}

// Exclusive runs fn under the mutation lock shared with the Work
// organization, with the setup as it is now. A binding write never runs
// while fn does, so references fn validates stay valid until it returns.
func (s *Store) Exclusive(fn func(View)) {
	s.mutation.Lock()
	defer s.mutation.Unlock()
	fn(s.View())
}

// HasBinding reports a binding ID of the setup, retired or not.
func (v View) HasBinding(id string) bool {
	if v.Setup == nil {
		return false
	}
	for _, b := range v.Setup.Bindings {
		if b.BindingID == id {
			return true
		}
	}
	return false
}

// mutate is every write: the shared mutation lock, the revision check, the
// change on a copy, the equal-write rule and the commit.
func (s *Store) mutate(ifRevision uint64, change func(*Setup) error) (View, error) {
	s.mutation.Lock()
	defer s.mutation.Unlock()
	return s.mutateLocked(ifRevision, change)
}

func (s *Store) mutateLocked(ifRevision uint64, change func(*Setup) error) (View, error) {
	s.core.Lock()
	if !s.core.WritableLocked() {
		s.core.Unlock()
		return View{}, ErrUnavailable
	}
	if ifRevision != s.core.RevisionLocked() {
		s.core.Unlock()
		return View{}, ErrConflict
	}
	current := s.core.ValueLocked().clone()
	s.core.Unlock()
	next := current.clone()
	if err := change(&next); err != nil {
		return View{}, err
	}
	return s.commit(current, next)
}

// commit writes next under the next revision unless it equals current. The
// write is confirmed only after temp write, sync, rename and directory sync:
// memory changes after that sequence and never before it.
func (s *Store) commit(current, next Setup) (View, error) {
	before, _ := json.Marshal(current)
	after, _ := json.Marshal(next)
	s.core.Lock()
	defer s.core.Unlock()
	if bytes.Equal(before, after) {
		return s.view(), nil
	}
	if s.core.RevisionLocked() >= names.MaxRevision {
		return View{}, ErrRevisionLimit
	}
	nextRevision := s.core.RevisionLocked() + 1
	data, err := encodeDocument(s.config.HostID, nextRevision, next)
	if err != nil {
		return View{}, ErrWriteFailed
	}
	if err := s.core.CommitLocked(data, state.SetupSizeLimit, nextRevision, next, parseForHost(s.config.HostID), privatestore.CommitErrors{
		LimitExceeded:  ErrWriteFailed,
		WriteFailed:    ErrWriteFailed,
		WriteUncertain: ErrWriteUncertain,
	}); err != nil {
		return View{}, err
	}
	return s.view(), nil
}

func (s *Store) now() string { return s.config.Now().UTC().Format(time.RFC3339Nano) }

func advance(setup *Setup, step string) {
	if slices.Index(Steps, setup.Progress.LastStep) < slices.Index(Steps, step) {
		setup.Progress.LastStep = step
	}
}

// ValidateRoot checks a root input and writes nothing.
func (s *Store) ValidateRoot(input string) (canonical *string, refusal string) {
	path, _, refusal := CheckRoot(input, s.config.Platform, s.config.Policy)
	if path == "" {
		return nil, refusal
	}
	return &path, refusal
}

// MaxSuggestions bounds the suggested workspace folders of one answer.
const MaxSuggestions = 6

// suggestedNames are common project folders directly below the home folder.
// Documents, Desktop and Downloads are left out on purpose: macOS asks the
// user for permission when a program reads them.
var suggestedNames = []string{"Developer", "dev", "Projects", "projects", "code", "src", "repos", "git", "workspace"}

// SuggestedRoots checks only common workspace locations against the same policy
// as ValidateRoot. Compare filesystem identities because two names on APFS
// can identify the same directory.
func (s *Store) SuggestedRoots(workspace Workspace) []string {
	var paths []string
	for _, suggestion := range s.suggestedRootProofs(workspace) {
		paths = append(paths, suggestion.path)
	}
	return paths
}

// suggestedRoot is a suggestion with the proof its check accepted.
type suggestedRoot struct {
	path  string
	proof Proof
}

func (s *Store) suggestedRootProofs(workspace Workspace) []suggestedRoot {
	home, err := s.config.Platform.Home()
	if err != nil || !filepath.IsAbs(home) {
		return nil
	}
	registered := workspace.AllRoots()
	if len(registered) >= MaxRoots {
		return nil
	}
	seen := make(map[Evidence]bool)
	var suggestions []suggestedRoot
	for _, name := range suggestedNames {
		if len(suggestions) == MaxSuggestions {
			break
		}
		path, proof, refusal := CheckRoot(filepath.Join(home, name), s.config.Platform, s.config.Policy)
		if refusal != "" || seen[proof.Evidence()] {
			continue
		}
		seen[proof.Evidence()] = true
		if slices.ContainsFunc(registered, func(root Root) bool {
			return pathmatch.Contains(root.Path, path) || pathmatch.Contains(path, root.Path) ||
				belowIdentity(root.Path, path, s.config.Platform) || belowIdentity(path, root.Path, s.config.Platform)
		}) {
			continue
		}
		suggestions = append(suggestions, suggestedRoot{path: path, proof: proof})
	}
	return suggestions
}

// RegisterRoot registers the first root (replace nil) or replaces the
// current one. The client must confirm the canonical path it was shown. A
// replacement issues a new root ID; a staged bundled provider follows it
// under a new producer ID.
func (s *Store) RegisterRoot(ifRevision uint64, input, confirm string, replace *string) (View, error) {
	return s.mutate(ifRevision, func(setup *Setup) error {
		root := setup.Workspace.Root
		switch {
		case root == nil && replace != nil, root != nil && replace != nil && *replace != root.RootID:
			return ErrRootUnknown
		case root != nil && replace == nil:
			return ErrRootExists
		}
		path, proof, refusal := CheckRoot(input, s.config.Platform, s.config.Policy)
		if refusal != "" {
			return refused(ErrRootRefused, refusal)
		}
		if confirm != path {
			return ErrConfirmMismatch
		}
		id, err := NewID(PrefixRoot)
		if err != nil {
			return ErrWriteFailed
		}
		newRoot := Root{RootID: id, Path: path, Evidence: proof.Evidence(), RegisteredAt: s.now()}
		if len(setup.Workspace.Roots) > 1 {
			for _, extra := range setup.Workspace.Roots[1:] {
				if pathmatch.Overlaps(extra.Path, path) {
					return ErrRootOverlap
				}
			}
			setup.Workspace.Roots[0] = newRoot
		}
		if replace != nil {
			kept := make([]ExplicitFolder, 0, len(setup.ExplicitFolders))
			for _, f := range setup.ExplicitFolders {
				if f.RootID != *replace {
					kept = append(kept, f)
				}
			}
			if len(kept) == 0 {
				kept = nil
			}
			setup.ExplicitFolders = kept
		}
		setup.Workspace.Root = &newRoot
		if p := setup.Provider; p != nil && p.Mode == ModeBundled {
			producer, err := NewID(PrefixProducer)
			if err != nil {
				return ErrWriteFailed
			}
			p.ProducerID, p.RootID, p.StagedAt = &producer, &id, s.now()
		}
		advance(setup, "workspace")
		return nil
	})
}

// AddRoot registers a workspace folder. When no root is registered yet, it
// becomes the primary root; otherwise it is appended as an additional root so
// users can discover projects across multiple folders without rotating the
// primary producer ID.
func (s *Store) AddRoot(ifRevision uint64, input, confirm string) (View, Root, error) {
	var added Root
	view, err := s.mutate(ifRevision, func(setup *Setup) error {
		path, proof, refusal := CheckRoot(input, s.config.Platform, s.config.Policy)
		if refusal != "" {
			return refused(ErrRootRefused, refusal)
		}
		if confirm != path {
			return ErrConfirmMismatch
		}
		existing := setup.Workspace.AllRoots()
		if len(existing) >= MaxRoots {
			return ErrRootLimit
		}
		for _, rt := range existing {
			if pathmatch.Overlaps(rt.Path, path) {
				return ErrRootOverlap
			}
		}
		id, err := NewID(PrefixRoot)
		if err != nil {
			return ErrWriteFailed
		}
		added = Root{RootID: id, Path: path, Evidence: proof.Evidence(), RegisteredAt: s.now()}
		if len(existing) == 0 {
			r := added
			setup.Workspace.Root = &r
			setup.Workspace.Roots = nil
		} else {
			setup.Workspace.Roots = append(existing, added)
			r := setup.Workspace.Roots[0]
			setup.Workspace.Root = &r
		}
		advance(setup, "workspace")
		return nil
	})
	return view, added, err
}

// RemoveRoot removes a registered workspace root and any explicit folders under
// it. Removing an extra root keeps the primary root and producer ID intact.
// Removing the primary root promotes the first remaining root if one exists.
func (s *Store) RemoveRoot(ifRevision uint64, rootID string) (View, error) {
	return s.mutate(ifRevision, func(setup *Setup) error {
		existing := setup.Workspace.AllRoots()
		index := slices.IndexFunc(existing, func(r Root) bool { return r.RootID == rootID })
		if index < 0 {
			return ErrRootUnknown
		}
		keptFolders := make([]ExplicitFolder, 0, len(setup.ExplicitFolders))
		for _, f := range setup.ExplicitFolders {
			if f.RootID != rootID {
				keptFolders = append(keptFolders, f)
			}
		}
		if len(keptFolders) == 0 {
			keptFolders = nil
		}
		setup.ExplicitFolders = keptFolders

		remaining := slices.Delete(existing, index, index+1)
		switch len(remaining) {
		case 0:
			setup.Workspace.Root = nil
			setup.Workspace.Roots = nil
			if setup.Provider != nil && setup.Provider.Mode == ModeBundled {
				setup.Provider = nil
			}
		case 1:
			r := remaining[0]
			setup.Workspace.Root = &r
			setup.Workspace.Roots = nil
		default:
			r := remaining[0]
			setup.Workspace.Root = &r
			setup.Workspace.Roots = remaining
		}
		if index == 0 {
			// Removing or promoting past the primary root invalidates any earlier
			// applied bundled registration so it can never be resumed or accepted
			// by readiness checks for the removed root.
			if setup.AppliedProvider != nil && setup.AppliedProvider.Mode == ModeBundled {
				setup.AppliedProvider = nil
			}
			if setup.Workspace.Root != nil && setup.Provider != nil && setup.Provider.Mode == ModeBundled {
				producer, err := NewID(PrefixProducer)
				if err != nil {
					return ErrWriteFailed
				}
				rid := setup.Workspace.Root.RootID
				setup.Provider.ProducerID, setup.Provider.RootID, setup.Provider.StagedAt = &producer, &rid, s.now()
			}
		}
		return nil
	})
}

// AddExplicitFolder adds a non-Git (or any contained) folder inside a
// registered root so bundled discovery surfaces it as a project.
func (s *Store) AddExplicitFolder(ifRevision uint64, rootID, relativePath string) (View, ExplicitFolder, error) {
	var added ExplicitFolder
	view, err := s.mutate(ifRevision, func(setup *Setup) error {
		root, err := s.verifiedRoot(setup, rootID)
		if err != nil {
			return err
		}
		parts, ok := RelativePath(relativePath)
		if !ok {
			return ErrPathInvalid
		}
		proof, err := s.confined(root, parts)
		if err != nil {
			return err
		}
		normRel := strings.Join(parts, "/")
		fullPath := strings.TrimSuffix(root.Path, "/") + "/" + normRel
		for _, existing := range setup.ExplicitFolders {
			if existing.Path == fullPath {
				return ErrFolderExists
			}
		}
		if len(setup.ExplicitFolders) >= MaxExplicitFolders {
			return ErrFolderLimit
		}
		added = ExplicitFolder{
			RootID:       root.RootID,
			RelativePath: normRel,
			Path:         fullPath,
			Evidence:     proof.Evidence(),
			AddedAt:      s.now(),
		}
		setup.ExplicitFolders = append(setup.ExplicitFolders, added)
		return nil
	})
	return view, added, err
}

// RemoveExplicitFolder removes a previously selected folder from explicit discovery.
func (s *Store) RemoveExplicitFolder(ifRevision uint64, rootID, relativePath string) (View, error) {
	parts, ok := RelativePath(relativePath)
	if !ok {
		return View{}, ErrPathInvalid
	}
	normRel := strings.Join(parts, "/")
	return s.mutate(ifRevision, func(setup *Setup) error {
		index := slices.IndexFunc(setup.ExplicitFolders, func(f ExplicitFolder) bool {
			return f.RootID == rootID && f.RelativePath == normRel
		})
		if index < 0 {
			return ErrFolderUnknown
		}
		setup.ExplicitFolders = slices.Delete(setup.ExplicitFolders, index, index+1)
		if len(setup.ExplicitFolders) == 0 {
			setup.ExplicitFolders = nil
		}
		return nil
	})
}

// RegisterAllDiscovered binds every currently discovered, unbound, unambiguous
// project record whose path lies inside any registered workspace root.
func (s *Store) RegisterAllDiscovered(ifRevision uint64) (Registration, error) {
	out := Registration{Registered: []string{}, Skipped: []Skip{}}
	view, err := s.mutate(ifRevision, func(setup *Setup) error {
		roots := setup.Workspace.AllRoots()
		if len(roots) == 0 {
			return ErrRootRequired
		}
		verified := make([]*Root, 0, len(roots))
		for _, r := range roots {
			vr, err := s.verifiedRoot(setup, r.RootID)
			if err != nil {
				return err
			}
			verified = append(verified, vr)
		}
		producer, rows, ok := s.currentRecords(*setup)
		if !ok {
			return nil
		}
		paths := indexRecords(rows, func(r Record) string { return r.Path })
		byKey := indexRecords(rows, func(r Record) string { return r.Key })
		bound := boundRecords(setup, producer)
		seenSkipped := map[string]bool{}
		addSkip := func(key, reason string) {
			if key == "" || seenSkipped[key] {
				return
			}
			seenSkipped[key] = true
			out.Skipped = append(out.Skipped, Skip{key, reason})
		}
		for _, row := range rows {
			if bound[row.Key] {
				addSkip(row.Key, SkipAlreadyBound)
				continue
			}
			if !usableRecord(row) {
				addSkip(row.Key, SkipRecordAbsent)
				continue
			}
			if len(byKey[row.Key]) > 1 || len(paths[row.Path]) > 1 {
				addSkip(row.Key, SkipRecordAmbiguous)
				continue
			}
			var matchedRoot *Root
			var parts []string
			for _, rt := range verified {
				if rel, inside := strings.CutPrefix(row.Path, strings.TrimSuffix(rt.Path, "/")+"/"); inside {
					if p, valid := RelativePath(rel); valid {
						matchedRoot, parts = rt, p
						break
					}
				}
			}
			if matchedRoot == nil {
				addSkip(row.Key, SkipOutsideRoot)
				continue
			}
			proof, err := s.confined(matchedRoot, parts)
			if err != nil {
				addSkip(row.Key, SkipOutsideRoot)
				continue
			}
			if len(setup.Bindings) >= MaxBindings {
				return ErrBindingLimit
			}
			if err := s.newBinding(setup, producer, row, row.Path, proof.Evidence()); err != nil {
				return err
			}
			bound[row.Key] = true
			out.Registered = append(out.Registered, setup.Bindings[len(setup.Bindings)-1].BindingID)
		}
		if len(out.Registered) > 0 {
			advance(setup, "projects")
		}
		return nil
	})
	out.View = view
	return out, err
}

// SaveWorkspace sets the private workspace title; null is the default.
func (s *Store) SaveWorkspace(ifRevision uint64, title *string) (View, error) {
	if title != nil && !ValidText(*title, MaxTitleBytes) {
		return View{}, ErrTitleInvalid
	}
	return s.mutate(ifRevision, func(setup *Setup) error {
		setup.Workspace.Title = cloneString(title)
		return nil
	})
}

// sameDesired compares two staged providers without their staging time.
func sameDesired(a, b *Provider) bool {
	if a == nil || b == nil {
		return a == b
	}
	x, y := *a, *b
	x.StagedAt, y.StagedAt = "", ""
	left, _ := json.Marshal(x)
	right, _ := json.Marshal(y)
	return bytes.Equal(left, right)
}

func equalString(a, b *string) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }

func equalEvidence(a, b *Evidence) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

// StageProvider stages the desired catalogue provider. It never overwrites
// the applied registration and changes no job. A provider whose path and
// evidence equal the staged or applied one keeps its producer ID; any other
// registration gets a new one. Only ConfirmApplied at startup may confirm
// the staged provider against this dashboard's running configuration.
func (s *Store) StageProvider(ifRevision uint64, mode string, directory *string) (View, error) {
	if !slices.Contains(Modes, mode) || (mode == ModeExternal) != (directory != nil) {
		return View{}, ErrProviderInvalid
	}
	return s.mutate(ifRevision, func(setup *Setup) error {
		desired := &Provider{Mode: mode, StagedAt: s.now()}
		reuse := func(match func(mode string, dir *string, evidence *Evidence, root *string) bool) (*string, error) {
			if p := setup.Provider; p != nil && p.ProducerID != nil && match(p.Mode, p.CatalogueDirectory, p.CatalogueEvidence, p.RootID) {
				return cloneString(p.ProducerID), nil
			}
			if a := setup.AppliedProvider; a != nil && a.ProducerID != nil && match(a.Mode, a.CatalogueDirectory, a.CatalogueEvidence, a.RootID) {
				return cloneString(a.ProducerID), nil
			}
			id, err := NewID(PrefixProducer)
			if err != nil {
				return nil, ErrWriteFailed
			}
			return &id, nil
		}
		var err error
		switch mode {
		case ModeExternal:
			path, proof, refusal := CheckCatalogue(*directory, s.config.Platform, s.config.Policy)
			if refusal != "" {
				return refused(ErrCatalogueRefused, refusal)
			}
			evidence := proof.Evidence()
			desired.CatalogueDirectory, desired.CatalogueEvidence = &path, &evidence
			desired.ProducerID, err = reuse(func(m string, dir *string, e *Evidence, _ *string) bool {
				return m == ModeExternal && equalString(dir, &path) && equalEvidence(e, &evidence)
			})
		case ModeBundled:
			if setup.Workspace.Root == nil {
				return ErrRootRequired
			}
			root := setup.Workspace.Root.RootID
			desired.RootID = &root
			desired.ProducerID, err = reuse(func(m string, _ *string, _ *Evidence, r *string) bool {
				return m == ModeBundled && equalString(r, &root)
			})
		}
		if err != nil {
			return err
		}
		if !sameDesired(setup.Provider, desired) {
			setup.Provider = desired
		}
		advance(setup, "workspace")
		return nil
	})
}

// CatalogueRegistration is a detached, read-proved bundled registration. Host identity
// comes separately from the application's locked private state. This package
// deliberately has no dependency on the collector.
type CatalogueRegistration struct {
	ProducerID         string
	RootID             string
	WorkspaceRoot      string
	CatalogueDirectory string
	RootEvidence       Evidence
	CatalogueEvidence  Evidence
}

// sameTopology compares argv, without treating argv as identity proof.
func (s *Store) sameTopology(a *AppliedProvider) bool {
	r := s.running()
	if a == nil || a.Mode != r.Mode || (r.ProducerID != "" && (a.ProducerID == nil || *a.ProducerID != r.ProducerID)) {
		return false
	}
	switch r.Mode {
	case ModeNone:
		return r.CatalogueDirectory == "" && r.WorkspaceRoot == "" && r.ProducerID == ""
	case ModeExternal:
		return a.CatalogueDirectory != nil && *a.CatalogueDirectory == r.CatalogueDirectory && r.WorkspaceRoot == ""
	case ModeBundled:
		return ValidID(PrefixProducer, r.ProducerID) && a.CatalogueDirectory != nil && a.WorkspaceRoot != nil && *a.CatalogueDirectory == r.CatalogueDirectory && *a.WorkspaceRoot == r.WorkspaceRoot
	}
	return false
}

func (s *Store) directoryMatches(path string, expected *Evidence) bool {
	if expected == nil {
		return false
	}
	p, err := s.config.Platform.Inspect(path)
	return err == nil && proofRefusal(p, s.config.Platform.UID()) == "" && p.Evidence() == *expected
}

// appliedMatches proves the running registration independently of desired
// workspace metadata, which may already describe a different staged root.
func (s *Store) appliedMatches(a *AppliedProvider) bool {
	if !s.core.Writable() {
		return false
	}
	if !s.sameTopology(a) {
		return false
	}
	switch a.Mode {
	case ModeNone:
		return a.ProducerID == nil
	case ModeExternal:
		return a.ProducerID != nil && s.directoryMatches(*a.CatalogueDirectory, a.CatalogueEvidence)
	case ModeBundled:
		return a.ProducerID != nil && ValidID(PrefixProducer, *a.ProducerID) && a.RootID != nil && ValidID(PrefixRoot, *a.RootID) &&
			s.fixedBundled(a) &&
			!below(*a.WorkspaceRoot, *a.CatalogueDirectory) && !below(*a.CatalogueDirectory, *a.WorkspaceRoot) &&
			s.directoryMatches(*a.WorkspaceRoot, a.RootEvidence) && s.directoryMatches(*a.CatalogueDirectory, a.CatalogueEvidence)
	}
	return false
}

// confirmable builds only a legacy none/external candidate. Explicit
// selections require ConfirmFrozen and never use mutable desired state.
func (s *Store) confirmable(setup Setup) *AppliedProvider {
	d, r := setup.Provider, s.running()
	if d == nil || d.Mode != r.Mode {
		return nil
	}
	a := &AppliedProvider{ProducerID: cloneString(d.ProducerID), Mode: d.Mode, AppliedAt: s.now()}
	switch d.Mode {
	case ModeExternal:
		a.CatalogueDirectory, a.CatalogueEvidence = cloneString(d.CatalogueDirectory), cloneEvidence(d.CatalogueEvidence)
	}
	if !s.appliedMatches(a) {
		return nil
	}
	return a
}

// ConfirmApplied preserves selector-free legacy none/external behavior.
// It checks an existing registration first. A different desired
// configuration stays pending while the verified old argv remains active.
// Identity drift at the same topology is never silently reconfirmed.
func (s *Store) ConfirmApplied() error {
	// Explicit selections must be confirmed from the held immutable capsule.
	running := s.running()
	if running.ProducerID != "" || running.Mode == ModeBundled {
		return ErrUnavailable
	}
	s.mutation.Lock()
	defer s.mutation.Unlock()
	s.core.Lock()
	writable, revision, current := s.core.WritableLocked(), s.core.RevisionLocked(), s.core.ValueLocked().clone()
	s.core.Unlock()

	if !writable {
		return nil
	}
	if s.sameTopology(current.AppliedProvider) && s.appliedMatches(current.AppliedProvider) {
		return nil
	}
	// Legacy external can confirm only newly staged evidence after replacement.

	_, err := s.mutateLocked(revision, func(setup *Setup) error {
		if a := s.confirmable(*setup); a != nil {
			setup.AppliedProvider = a
		}
		return nil
	})
	return err
}

// BundledRegistration rechecks current identities and refuses uncertain state.
// It never confirms, writes, creates a directory, or consults HTTP input.
func (s *Store) BundledRegistration() (CatalogueRegistration, error) {
	s.mutation.Lock()
	defer s.mutation.Unlock()
	s.core.Lock()
	usable, setup := s.core.WritableLocked(), s.core.ValueLocked().clone()
	s.core.Unlock()
	a := setup.AppliedProvider
	if !usable || a == nil || a.Mode != ModeBundled || !s.appliedMatches(a) {
		return CatalogueRegistration{}, ErrUnavailable
	}
	return CatalogueRegistration{ProducerID: *a.ProducerID, RootID: *a.RootID, WorkspaceRoot: *a.WorkspaceRoot,
		CatalogueDirectory: *a.CatalogueDirectory, RootEvidence: *a.RootEvidence, CatalogueEvidence: *a.CatalogueEvidence}, nil
}

// currentRecords are the applied provider's records, or nil when the running
// catalogue is not the applied provider or its rows are unavailable.
func (s *Store) currentRecords(setup Setup) (producer string, rows []Record, ok bool) {
	if setup.AppliedProvider == nil || setup.AppliedProvider.ProducerID == nil || !s.appliedMatches(setup.AppliedProvider) {
		return "", nil, false
	}
	records := s.config.Records()
	if !records.Available {
		return "", nil, false
	}
	return *setup.AppliedProvider.ProducerID, records.Rows, true
}

func recordsAt(rows []Record, path string) []Record {
	out := []Record{}
	for _, row := range rows {
		if row.Path == path {
			out = append(out, row)
		}
	}
	return out
}

func recordsKeyed(rows []Record, key string) []Record {
	out := []Record{}
	for _, row := range rows {
		if row.Key == key {
			out = append(out, row)
		}
	}
	return out
}

func indexRecords(rows []Record, field func(Record) string) map[string][]Record {
	index := make(map[string][]Record, len(rows))
	for _, row := range rows {
		key := field(row)
		index[key] = append(index[key], row)
	}
	return index
}

func boundRecords(setup *Setup, producer string) map[string]bool {
	keys := make(map[string]bool, len(setup.Bindings))
	for _, b := range setup.Bindings {
		if b.ProducerID == producer {
			keys[b.RecordKey] = true
		}
	}
	return keys
}

func bound(setup *Setup, producer, key, except string) bool {
	for _, b := range setup.Bindings {
		if b.ProducerID == producer && b.RecordKey == key && b.BindingID != except {
			return true
		}
	}
	return false
}

// verifiedRoot is the registered root with the given ID, proved unchanged.
func (s *Store) verifiedRoot(setup *Setup, rootID string) (*Root, error) {
	var found *Root
	for _, r := range setup.Workspace.AllRoots() {
		if r.RootID == rootID {
			copyRoot := r
			found = &copyRoot
			break
		}
	}
	if found == nil {
		return nil, ErrRootUnknown
	}
	proof, err := s.config.Platform.Inspect(found.Path)
	if err != nil || proof.Evidence() != found.Evidence || proofRefusal(proof, s.config.Platform.UID()) != "" {
		return nil, ErrRootChanged
	}
	return found, nil
}

// Skip is a per-item outcome of a registration that wrote nothing for it.
type Skip struct {
	ID     string `json:"-"`
	Reason string `json:"reason"`
}

// Skip reasons.
const (
	SkipRecordAbsent     = "record-absent"
	SkipRecordAmbiguous  = "record-ambiguous"
	SkipAlreadyBound     = "already-bound"
	SkipCandidateUnknown = "candidate-unknown"
	SkipOutsideRoot      = "outside-root"
)

// Registration is the outcome of a checkout registration.
type Registration struct {
	View       View
	Registered []string
	Skipped    []Skip
}

func (s *Store) newBinding(setup *Setup, producer string, record Record, path string, evidence Evidence) error {
	id, err := NewID(PrefixBinding)
	if err != nil {
		return ErrWriteFailed
	}
	setup.Bindings = append(setup.Bindings, Binding{BindingID: id, ProducerID: producer, RecordKey: record.Key, ProjectID: cloneString(record.ProjectID), Path: path, Evidence: evidence, RegisteredAt: s.now()})
	return nil
}

// usableRecord reports a record whose identity text a binding may hold.
func usableRecord(record Record) bool {
	return validRecordText(record.Key) && (record.ProjectID == nil || validRecordText(*record.ProjectID))
}

// RegisterCheckouts binds candidates below the registered root. A candidate
// is bound only to exactly one current record of the applied provider whose
// canonical root is the candidate path, with evidence read again now.
func (s *Store) RegisterCheckouts(ifRevision uint64, rootID string, candidateIDs []string) (Registration, error) {
	out := Registration{Registered: []string{}, Skipped: []Skip{}}
	view, err := s.mutate(ifRevision, func(setup *Setup) error {
		root, err := s.verifiedRoot(setup, rootID)
		if err != nil {
			return err
		}
		producer, rows, ok := s.currentRecords(*setup)
		paths := indexRecords(rows, func(r Record) string { return r.Path })
		bound := boundRecords(setup, producer)
		for _, id := range candidateIDs {
			candidate := s.candidates.lookup(id, rootID, s.config.Now())
			if candidate == nil {
				out.Skipped = append(out.Skipped, Skip{id, SkipCandidateUnknown})
				continue
			}
			matches := paths[candidate.path]
			switch {
			case !ok || len(matches) == 0 || !usableRecord(matches[0]):
				out.Skipped = append(out.Skipped, Skip{id, SkipRecordAbsent})
				continue
			case len(matches) > 1:
				out.Skipped = append(out.Skipped, Skip{id, SkipRecordAmbiguous})
				continue
			case bound[matches[0].Key]:
				out.Skipped = append(out.Skipped, Skip{id, SkipAlreadyBound})
				continue
			}
			proof, err := s.confined(root, candidate.relative)
			if err != nil || proof.Evidence() != candidate.evidence {
				out.Skipped = append(out.Skipped, Skip{id, SkipCandidateUnknown})
				continue
			}
			if len(setup.Bindings) >= MaxBindings {
				return ErrBindingLimit
			}
			if err := s.newBinding(setup, producer, matches[0], candidate.path, proof.Evidence()); err != nil {
				return err
			}
			bound[matches[0].Key] = true
			out.Registered = append(out.Registered, setup.Bindings[len(setup.Bindings)-1].BindingID)
		}
		if len(out.Registered) > 0 {
			advance(setup, "projects")
		}
		return nil
	})
	out.View = view
	return out, err
}

// RegisterRecords binds existing records of the applied provider whose
// canonical roots lie below the registered root, for migration. Each path is
// proved confined and its evidence read now.
func (s *Store) RegisterRecords(ifRevision uint64, rootID string, keys []string) (Registration, error) {
	out := Registration{Registered: []string{}, Skipped: []Skip{}}
	view, err := s.mutate(ifRevision, func(setup *Setup) error {
		root, err := s.verifiedRoot(setup, rootID)
		if err != nil {
			return err
		}
		producer, rows, ok := s.currentRecords(*setup)
		paths := indexRecords(rows, func(r Record) string { return r.Path })
		bound := boundRecords(setup, producer)
		byKey := indexRecords(rows, func(r Record) string { return r.Key })
		for _, key := range keys {
			matches := byKey[key]
			switch {
			case !ok || len(matches) == 0 || !usableRecord(matches[0]):
				out.Skipped = append(out.Skipped, Skip{key, SkipRecordAbsent})
				continue
			case len(matches) > 1 || len(paths[matches[0].Path]) > 1:
				out.Skipped = append(out.Skipped, Skip{key, SkipRecordAmbiguous})
				continue
			case bound[key]:
				out.Skipped = append(out.Skipped, Skip{key, SkipAlreadyBound})
				continue
			}
			relative, inside := strings.CutPrefix(matches[0].Path, strings.TrimSuffix(root.Path, "/")+"/")
			parts, valid := RelativePath(relative)
			if !inside || !valid {
				out.Skipped = append(out.Skipped, Skip{key, SkipOutsideRoot})
				continue
			}
			proof, err := s.confined(root, parts)
			if err != nil {
				out.Skipped = append(out.Skipped, Skip{key, SkipOutsideRoot})
				continue
			}
			if len(setup.Bindings) >= MaxBindings {
				return ErrBindingLimit
			}
			if err := s.newBinding(setup, producer, matches[0], matches[0].Path, proof.Evidence()); err != nil {
				return err
			}
			bound[matches[0].Key] = true
			out.Registered = append(out.Registered, setup.Bindings[len(setup.Bindings)-1].BindingID)
		}
		if len(out.Registered) > 0 {
			advance(setup, "projects")
		}
		return nil
	})
	out.View = view
	return out, err
}

// Previous is what a reassociation replaced.
type Previous struct {
	Path      string  `json:"path"`
	RecordKey string  `json:"recordKey"`
	ProjectID *string `json:"projectId"`
}

// Reassociate moves one binding's identity to a candidate's single record,
// keeping the binding ID and with it its organization entry. Receipts, runs
// and control ownership never move with it.
func (s *Store) Reassociate(ifRevision uint64, bindingID, rootID, candidateID string) (View, Previous, error) {
	var previous Previous
	view, err := s.mutate(ifRevision, func(setup *Setup) error {
		index := slices.IndexFunc(setup.Bindings, func(b Binding) bool { return b.BindingID == bindingID })
		if index < 0 {
			return ErrBindingUnknown
		}
		if setup.Bindings[index].Retired {
			return ErrBindingRetired
		}
		root, err := s.verifiedRoot(setup, rootID)
		if err != nil {
			return err
		}
		candidate := s.candidates.lookup(candidateID, rootID, s.config.Now())
		if candidate == nil {
			return ErrCandidateUnknown
		}
		producer, rows, ok := s.currentRecords(*setup)
		matches := recordsAt(rows, candidate.path)
		if !ok || len(matches) != 1 || !usableRecord(matches[0]) {
			return ErrRecordAbsent
		}
		if bound(setup, producer, matches[0].Key, bindingID) {
			return ErrAlreadyBound
		}
		proof, err := s.confined(root, candidate.relative)
		if err != nil || proof.Evidence() != candidate.evidence {
			return ErrCandidateUnknown
		}
		b := &setup.Bindings[index]
		// Reassociation is explicit. Keep presentation intent only for the
		// same producer and project; never transfer it to a different project.
		b.Main = b.Main && b.ProducerID == producer && equalString(b.ProjectID, matches[0].ProjectID)
		previous = Previous{Path: b.Path, RecordKey: b.RecordKey, ProjectID: cloneString(b.ProjectID)}
		b.ProducerID, b.RecordKey, b.ProjectID, b.Path, b.Evidence, b.RegisteredAt = producer, matches[0].Key, cloneString(matches[0].ProjectID), candidate.path, proof.Evidence(), s.now()
		return nil
	})
	return view, previous, err
}

// Retire marks a binding removed by the user. Its personal choices stay
// until an explicit forget.
func (s *Store) Retire(ifRevision uint64, bindingID string) (View, error) {
	return s.mutate(ifRevision, func(setup *Setup) error {
		index := slices.IndexFunc(setup.Bindings, func(b Binding) bool { return b.BindingID == bindingID })
		if index < 0 {
			return ErrBindingUnknown
		}
		setup.Bindings[index].Retired = true
		return nil
	})
}

// Forget removes a retired binding that no organization entry names.
// referenced runs under the shared mutation lock.
func (s *Store) Forget(ifRevision uint64, bindingID string, referenced func(string) bool) (View, error) {
	return s.mutate(ifRevision, func(setup *Setup) error {
		index := slices.IndexFunc(setup.Bindings, func(b Binding) bool { return b.BindingID == bindingID })
		switch {
		case index < 0:
			return ErrBindingUnknown
		case !setup.Bindings[index].Retired:
			return ErrBindingNotRetired
		case referenced != nil && referenced(bindingID):
			return ErrBindingReferenced
		}
		setup.Bindings = slices.Delete(setup.Bindings, index, index+1)
		return nil
	})
}

// confined proves each component of a relative path below a root: a
// directory of this user on the root's device, reached through no link.
func (s *Store) confined(root *Root, parts []string) (Proof, error) {
	return s.confinedWith(root, parts, s.config.Platform.Inspect)
}

func (s *Store) confinedWith(root *Root, parts []string, inspectFinal func(string) (Proof, error)) (Proof, error) {
	path, proof := root.Path, Proof{}
	uid := s.config.Platform.UID()
	for index, part := range parts {
		path = strings.TrimSuffix(path, "/") + "/" + part
		inspect := s.config.Platform.Inspect
		if index == len(parts)-1 {
			inspect = inspectFinal
		}
		var err error
		if proof, err = inspect(path); err != nil {
			return Proof{}, refused(ErrCandidateRefused, candidateInspection(err))
		}
		if refusal := candidateRefusal(proof, uid, root.Evidence.Device); refusal != "" {
			return Proof{}, refused(ErrCandidateRefused, refusal)
		}
	}
	return proof, nil
}

func candidateInspection(err error) string {
	switch {
	case errors.Is(err, ErrMissing):
		return RefuseMissing
	case errors.Is(err, ErrSymlink):
		return OmitSymlink
	case errors.Is(err, ErrNotDirectory):
		return OmitNotDirectory
	}
	return OmitUnreadable
}

// Binding states and reasons.
const (
	StateResolved   = "resolved"
	StateUnresolved = "unresolved"
	StateRetired    = "retired"

	ReasonProducerReplaced = "producer-replaced"
	ReasonRecordAbsent     = "record-absent"
	ReasonProjectIDChanged = "project-id-changed"
	ReasonPathMissing      = "path-missing"
	ReasonIdentityChanged  = "identity-changed"
	ReasonUnchecked        = "unchecked"
)

// Identity of the registered root.
const (
	IdentityMatched   = "matched"
	IdentityChanged   = "changed"
	IdentityMissing   = "missing"
	IdentityUnchecked = "unchecked"
)

// BindingState is the checked state of one binding.
type BindingState struct {
	State      string
	Reason     *string
	Collection string
}

// Check is the outcome of one bounded binding check.
type Check struct {
	// PresentationProducerID scopes retained display intent to matching argv.
	// It is not identity proof; only resolved BindingState grants association.
	PresentationProducerID string
	Root                   string
	Roots                  map[string]string
	Bindings               map[string]BindingState
}

// checker serializes binding checks and coalesces reads: a read reuses the
// result of a check that started after it arrived for the same setup and
// projection.
type checker struct {
	mu        sync.Mutex
	arrivals  atomic.Uint64
	lastStart uint64
	lastKey   string
	last      Check
	has       bool
}

// Check computes binding states for a view. It inspects only registered
// directory identities, never discovers, and stops at the deadline: what was
// not reached is unchecked, never assumed resolved.
func (s *Store) Check(view View) Check {
	if view.Setup == nil {
		return Check{Root: IdentityUnchecked, Bindings: map[string]BindingState{}}
	}
	records := s.config.Records()
	key := strconv.FormatUint(view.Revision, 10) + "\x00" + strconv.FormatBool(records.Available) + "\x00" + records.Version
	c := &s.checker
	arrival := c.arrivals.Add(1)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.has && c.lastKey == key && c.lastStart >= arrival {
		return c.last.clone()
	}
	c.lastStart = c.arrivals.Load()
	c.last, c.lastKey, c.has = s.check(*view.Setup, records), key, true
	return c.last.clone()
}

func (c Check) clone() Check {
	c.Roots = maps.Clone(c.Roots)
	c.Bindings = maps.Clone(c.Bindings)
	for id, binding := range c.Bindings {
		binding.Reason = cloneString(binding.Reason)
		c.Bindings[id] = binding
	}
	return c
}

func reason(text string) *string { return &text }

func (s *Store) check(setup Setup, records Records) Check {
	deadline := s.config.Now().Add(s.config.Deadline)
	expired := func() bool { return !s.config.Now().Before(deadline) }
	out := Check{Root: IdentityUnchecked, Roots: map[string]string{}, Bindings: map[string]BindingState{}}
	inspectRoot := func(root Root) string {
		proof, err := s.config.Platform.Inspect(root.Path)
		switch {
		case errors.Is(err, ErrMissing):
			return IdentityMissing
		case err != nil || proof.Evidence() != root.Evidence:
			return IdentityChanged
		default:
			return IdentityMatched
		}
	}
	for i, root := range setup.Workspace.AllRoots() {
		idState := inspectRoot(root)
		out.Roots[root.RootID] = idState
		if i == 0 {
			out.Root = idState
		}
	}
	matches := !expired() && setup.AppliedProvider != nil && setup.AppliedProvider.ProducerID != nil && s.appliedMatches(setup.AppliedProvider)
	if a := setup.AppliedProvider; a != nil && a.ProducerID != nil && s.sameTopology(a) {
		out.PresentationProducerID = *a.ProducerID
	}
	var byKey map[string][]Record
	if matches && records.Available {
		byKey = indexRecords(records.Rows, func(r Record) string { return r.Key })
	}
	limit := min(len(setup.Bindings), MaxBindings)
	for _, b := range setup.Bindings[:limit] {
		state := BindingState{State: StateUnresolved}
		switch {
		case b.Retired:
			state = BindingState{State: StateRetired}
		case expired():
			state.Reason = reason(ReasonUnchecked)
		case !matches || b.ProducerID != *setup.AppliedProvider.ProducerID:
			state.Reason = reason(ReasonProducerReplaced)
		case !records.Available:
			state.Reason = reason(ReasonUnchecked)
		default:
			state = s.checkBinding(b, byKey[b.RecordKey])
		}
		out.Bindings[b.BindingID] = state
	}
	return out
}

func (s *Store) checkBinding(b Binding, keyed []Record) BindingState {
	state := BindingState{State: StateUnresolved}
	if len(keyed) != 1 {
		state.Reason = reason(ReasonRecordAbsent)
		return state
	}
	record := keyed[0]
	state.Collection = record.Collection
	if !equalString(record.ProjectID, b.ProjectID) {
		state.Reason = reason(ReasonProjectIDChanged)
		return state
	}
	if record.Path != b.Path {
		state.Reason = reason(ReasonIdentityChanged)
		return state
	}
	proof, err := s.config.Platform.Inspect(b.Path)
	switch {
	case errors.Is(err, ErrMissing):
		state.Reason = reason(ReasonPathMissing)
	case err != nil || proof.Evidence() != b.Evidence || proof.UID != s.config.Platform.UID():
		state.Reason = reason(ReasonIdentityChanged)
	default:
		state.State = StateResolved
	}
	return state
}

// Provider states.
const (
	ProviderInSync       = "in-sync"
	ProviderApplyPending = "apply-pending"
	ProviderNoneStaged   = "none-staged"
)

// ProviderState compares the staged provider with this dashboard's running
// configuration and its confirmed registration.
func (s *Store) ProviderState(setup Setup) string {
	desired, running, applied := setup.Provider, s.running(), setup.AppliedProvider
	if desired == nil {
		return ProviderNoneStaged
	}
	if desired.Mode != running.Mode {
		return ProviderApplyPending
	}
	switch desired.Mode {
	case ModeExternal:
		if *desired.CatalogueDirectory != running.CatalogueDirectory {
			return ProviderApplyPending
		}
	case ModeBundled:
		if setup.Workspace.Root == nil || setup.Workspace.Root.Path != running.WorkspaceRoot {
			return ProviderApplyPending
		}
	}
	if applied == nil || !equalString(applied.ProducerID, desired.ProducerID) || applied.Mode != desired.Mode {
		return ProviderApplyPending
	}
	return ProviderInSync
}

// candidate is a memory-only directory ID, bound to this process, its root
// and the evidence read when it was issued.
type candidate struct {
	id, rootID string
	relative   []string
	path       string
	evidence   Evidence
	expires    time.Time
	issued     uint64
}

// cursor holds the rest of one directory listing.
type cursor struct {
	id, rootID string
	parent     *string
	entries    []Child
	parentPath string
	parentRel  []string
	listing    Listing
	offset     int
	expires    time.Time
	issued     uint64
}

type candidates struct {
	mu      sync.Mutex
	byID    map[string]*candidate
	cursors map[string]*cursor
	serial  uint64
}

func (c *candidates) lookup(id, rootID string, now time.Time) *candidate {
	c.mu.Lock()
	defer c.mu.Unlock()
	found := c.byID[id]
	if found == nil || found.rootID != rootID || !now.Before(found.expires) {
		return nil
	}
	held := *found
	return &held
}

func (c *candidates) issue(rootID string, relative []string, path string, evidence Evidence, now time.Time) (string, error) {
	id, err := NewID(PrefixCandidate)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, held := range c.byID {
		if !now.Before(held.expires) {
			delete(c.byID, key)
		}
	}
	if len(c.byID) >= maxCandidates {
		oldest := ""
		for key, held := range c.byID {
			if oldest == "" || held.issued < c.byID[oldest].issued {
				oldest = key
			}
		}
		delete(c.byID, oldest)
	}
	c.serial++
	c.byID[id] = &candidate{id: id, rootID: rootID, relative: slices.Clone(relative), path: path, evidence: evidence, expires: now.Add(CandidateLifetime), issued: c.serial}
	return id, nil
}

func (c *candidates) keep(next *cursor, now time.Time) (string, error) {
	id, err := NewID(prefixCursor)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, held := range c.cursors {
		if !now.Before(held.expires) {
			delete(c.cursors, key)
		}
	}
	if len(c.cursors) >= maxCursors {
		oldest := ""
		for key, held := range c.cursors {
			if oldest == "" || held.issued < c.cursors[oldest].issued {
				oldest = key
			}
		}
		delete(c.cursors, oldest)
	}
	c.serial++
	next.id, next.expires, next.issued = id, now.Add(CandidateLifetime), c.serial
	c.cursors[id] = next
	return id, nil
}

func (c *candidates) take(id string, now time.Time) *cursor {
	c.mu.Lock()
	defer c.mu.Unlock()
	found := c.cursors[id]
	delete(c.cursors, id)
	if found == nil || !now.Before(found.expires) {
		return nil
	}
	return found
}

// EntryRecord is the single applied record at a candidate path.
type EntryRecord struct {
	RecordKey string  `json:"recordKey"`
	ProjectID *string `json:"projectId"`
}

// Entry is one candidate directory.
type Entry struct {
	CandidateID string       `json:"candidateId"`
	Display     string       `json:"display"`
	Markers     []string     `json:"markers"`
	Record      *EntryRecord `json:"record"`
}

// Listing is one page of a candidate directory.
type Listing struct {
	RootID     string         `json:"rootId"`
	Parent     *string        `json:"parent"`
	Entries    []Entry        `json:"entries"`
	Omitted    map[string]int `json:"omitted"`
	Truncated  bool           `json:"truncated"`
	Incomplete bool           `json:"incomplete"`
	NextCursor *string        `json:"nextCursor"`
}

func markers(git, projectYML bool) []string {
	out := []string{}
	if git {
		out = append(out, "git")
	}
	if projectYML {
		out = append(out, "project-yml")
	}
	return out
}

// entryRecord is the single applied record at a path, or nil.
func entryRecord(rows []Record, ok bool, path string) *EntryRecord {
	if !ok {
		return nil
	}
	matches := recordsAt(rows, path)
	if len(matches) != 1 || !usableRecord(matches[0]) {
		return nil
	}
	return &EntryRecord{RecordKey: matches[0].Key, ProjectID: cloneString(matches[0].ProjectID)}
}

// Running is this dashboard's parsed serve configuration.
func (s *Store) Running() Running { return s.running() }

// SearchEntry is one folder returned by recursive workspace search. Folders are
// addressed by durable (rootId, relativePath) and re-confined on every action.
type SearchEntry struct {
	RootID       string       `json:"rootId"`
	RelativePath string       `json:"relativePath"`
	Display      string       `json:"display"`
	Markers      []string     `json:"markers"`
	Explicit     bool         `json:"explicit"`
	Registered   bool         `json:"registered"`
	Record       *EntryRecord `json:"record"`
}

// SearchResult is a bounded recursive directory search below a registered root.
type SearchResult struct {
	RootID    string        `json:"rootId"`
	Query     string        `json:"query"`
	Entries   []SearchEntry `json:"entries"`
	Truncated bool          `json:"truncated"`
}

const (
	searchMaxDepth     = 5
	searchMaxVisited   = 2000
	searchMaxQueue     = 2000
	searchMaxInspected = 20000
	searchMaxResults   = 100
)

var searchSkipNames = map[string]bool{
	".git":         true,
	"node_modules": true,
	"vendor":       true,
	"dist":         true,
	"build":        true,
	".next":        true,
	".nuxt":        true,
	".venv":        true,
	"venv":         true,
	"__pycache__":  true,
	"target":       true,
	".cache":       true,
	".idea":        true,
	".vscode":      true,
}

// walkedFolder is one folder a bounded walk reached. depth is 1 directly below
// the folder the walk started in.
type walkedFolder struct {
	child    Child
	path     string
	relParts []string
	relPath  string
	depth    int
}

// walkFolders visits the folders below one proven directory breadth first. It
// never follows a link, never reads a file, honors the context and stays within
// the search budgets. visit decides whether the walk enters a folder, and ends
// it with more false. truncated reports that a limit left folders unvisited,
// incomplete that a folder could not be read or lies outside what AID enters
// (another owner or volume), so what is below it is unknown.
func (s *Store) walkFolders(ctx context.Context, start string, evidence Evidence, skip func(name string) bool, visit func(walkedFolder) (descend, more bool)) (truncated, incomplete bool, err error) {
	type queueItem struct {
		path     string
		relParts []string
		expect   Evidence
		depth    int
	}
	type contextLister interface {
		ListContext(ctx context.Context, path string, expect Evidence, limit int) ([]Child, bool, error)
	}
	ctxLister, _ := s.config.Platform.(contextLister)
	queue := []queueItem{{path: start, expect: evidence}}
	uid := s.config.Platform.UID()
	visited, inspected := 0, 0
	for len(queue) > 0 {
		if ctx.Err() != nil {
			return truncated, incomplete, ErrUnavailable
		}
		item := queue[0]
		queue = queue[1:]
		if visited >= searchMaxVisited || inspected >= searchMaxInspected {
			return true, incomplete, nil
		}
		visited++
		limit := min(DirectoryEntries, searchMaxInspected-inspected)
		var children []Child
		var more bool
		if ctxLister != nil {
			children, more, err = ctxLister.ListContext(ctx, item.path, item.expect, limit)
		} else {
			children, more, err = s.config.Platform.List(item.path, item.expect, limit)
		}
		if err != nil {
			if errors.Is(err, ErrUnavailable) && ctx.Err() != nil {
				return truncated, incomplete, ErrUnavailable
			}
			if item.depth == 0 {
				return truncated, incomplete, ErrRootChanged
			}
			incomplete = true
			continue
		}
		truncated = truncated || more
		sort.Slice(children, func(i, j int) bool { return children[i].Name < children[j].Name })
		for _, child := range children {
			if ctx.Err() != nil {
				return truncated, incomplete, ErrUnavailable
			}
			if inspected >= searchMaxInspected {
				return true, incomplete, nil
			}
			inspected++
			if skip(child.Name) {
				continue
			}
			if refusal := childRefusal(child, uid, item.expect.Device); refusal != "" {
				incomplete = incomplete || child.Unreadable || refusal == OmitNotOwned || refusal == OmitMountPoint
				continue
			}
			relParts := append(slices.Clone(item.relParts), child.Name)
			relPath := strings.Join(relParts, "/")
			if _, valid := RelativePath(relPath); !valid {
				incomplete = true
				continue
			}
			folder := walkedFolder{child: child, path: strings.TrimSuffix(item.path, "/") + "/" + child.Name, relParts: relParts, relPath: relPath, depth: item.depth + 1}
			descend, proceed := visit(folder)
			if !proceed {
				return true, incomplete, nil
			}
			if !descend {
				continue
			}
			if len(queue) >= searchMaxQueue || visited+len(queue) >= searchMaxVisited {
				truncated = true
				continue
			}
			queue = append(queue, queueItem{path: folder.path, relParts: relParts, depth: folder.depth,
				expect: Evidence{Device: child.Device, Inode: child.Inode, Birth: birthText(child.Birth)}})
		}
	}
	return truncated, incomplete, nil
}

// surveySkipNames are the folder names bundled discovery does not enter, so a
// count made before a folder is chosen agrees with the projects listed after.
var surveySkipNames = map[string]bool{".git": true, ".idea": true, ".vscode": true, ".cache": true, ".next": true, ".nuxt": true, ".output": true,
	"node_modules": true, "vendor": true, "dist": true, "build": true, "var": true, ".venv": true, "coverage": true, "tmp": true, "temp": true}

// surveyDeadline bounds one count of a suggested folder, and maxSurveys how
// many run at the same time for all pages together.
const (
	surveyDeadline = 3 * time.Second
	maxSurveys     = 2
)

// Survey is the number of Git checkouts (repositories and linked worktrees)
// seen below one suggested folder. Partial means a limit ended the count or a
// folder could not be read, so the number is a lower bound.
type Survey struct {
	Path         string `json:"path"`
	Repositories int    `json:"repositories"`
	Partial      bool   `json:"partial"`
}

// SurveySuggestion counts Git checkouts below a folder SuggestedRoots offers
// now. Any other path is refused: this is no way to probe the filesystem. It
// uses the folder search's walk and budgets, reads no file and writes nothing.
// A cancelled request ends the count without an answer, and a count beyond
// maxSurveys is refused at once.
func (s *Store) SurveySuggestion(ctx context.Context, path string) (Survey, error) {
	if s.surveys.Add(1) > maxSurveys {
		s.surveys.Add(-1)
		return Survey{}, ErrSurveyBusy
	}
	defer s.surveys.Add(-1)
	view := s.View()
	if view.Setup == nil || ctx.Err() != nil {
		return Survey{}, ErrUnavailable
	}
	suggestions := s.suggestedRootProofs(view.Setup.Workspace)
	index := slices.IndexFunc(suggestions, func(r suggestedRoot) bool { return r.path == path })
	if index < 0 {
		return Survey{}, ErrRootUnknown
	}
	// The folder must still be the one the suggestion's check accepted.
	proof, git, _, err := s.config.Platform.InspectMarkers(path)
	if err != nil || proof.Evidence() != suggestions[index].proof.Evidence() || proofRefusal(proof, s.config.Platform.UID()) != "" {
		return Survey{}, ErrRootChanged
	}
	out := Survey{Path: path}
	if git {
		out.Repositories = 1
		return out, nil
	}
	bounded, cancel := context.WithTimeout(ctx, surveyDeadline)
	defer cancel()
	deep := false
	truncated, incomplete, err := s.walkFolders(bounded, path, proof.Evidence(), func(name string) bool { return surveySkipNames[name] }, func(f walkedFolder) (bool, bool) {
		if f.child.Git {
			out.Repositories++
			return false, true
		}
		if f.depth >= searchMaxDepth {
			deep = true
			return false, true
		}
		return true, true
	})
	// Only the deadline leaves a usable lower bound. A cancelled request and a
	// folder that changed do not, even when the deadline passed as well.
	timedOut := errors.Is(err, ErrUnavailable) && ctx.Err() == nil && errors.Is(bounded.Err(), context.DeadlineExceeded)
	if err != nil && !timedOut {
		return Survey{}, err
	}
	out.Partial = truncated || incomplete || deep || timedOut
	return out, nil
}

// Search recursively walks a registered root via Platform.List (bounded depth,
// directory/queue/inspection budget, and result count; honors request context;
// never follows symlinks or reads files) and returns folders whose relative
// path matches query case-insensitively.
func (s *Store) Search(ctx context.Context, rootID, query string) (SearchResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return SearchResult{}, ErrUnavailable
	}
	if len(query) > MaxPathInputBytes {
		return SearchResult{}, ErrPathInvalid
	}
	view := s.View()
	if view.Setup == nil {
		return SearchResult{}, ErrUnavailable
	}
	setup := *view.Setup
	root, err := s.verifiedRoot(&setup, rootID)
	if err != nil {
		return SearchResult{}, err
	}
	trimmedQuery := strings.TrimSpace(query)
	lowerQuery := strings.ToLower(trimmedQuery)
	producer, rows, ok := s.currentRecords(setup)
	explicitSet := map[string]bool{}
	for _, f := range setup.ExplicitFolders {
		explicitSet[f.Path] = true
	}
	boundKeys := map[string]bool{}
	for _, b := range setup.Bindings {
		if !b.Retired && b.ProducerID == producer {
			boundKeys[b.RecordKey] = true
		}
	}

	results := []SearchEntry{}
	skip := func(name string) bool { return searchSkipNames[name] || strings.HasPrefix(name, ".") }
	truncated, _, err := s.walkFolders(ctx, root.Path, root.Evidence, skip, func(f walkedFolder) (descend, more bool) {
		if lowerQuery == "" || strings.Contains(strings.ToLower(f.relPath), lowerQuery) {
			if len(results) >= searchMaxResults {
				return false, false
			}
			rec := entryRecord(rows, ok, f.path)
			registered := rec != nil && boundKeys[rec.RecordKey]
			results = append(results, SearchEntry{
				RootID:       root.RootID,
				RelativePath: f.relPath,
				Display:      Display(f.relPath),
				Markers:      markers(f.child.Git, f.child.ProjectYML),
				Explicit:     explicitSet[f.path],
				Registered:   registered,
				Record:       rec,
			})
		}
		// Do not descend into a Git repository's internal subdirectories
		// unless searching by query (monorepo/nested checkouts still reachable
		// up to searchMaxDepth, while keeping top-level browse clean).
		return f.depth < searchMaxDepth && (!f.child.Git || lowerQuery != ""), true
	})
	if err != nil {
		return SearchResult{}, err
	}
	sort.Slice(results, func(i, j int) bool { return results[i].RelativePath < results[j].RelativePath })
	return SearchResult{
		RootID:    root.RootID,
		Query:     trimmedQuery,
		Entries:   results,
		Truncated: truncated,
	}, nil
}

// LegacyRecords reports whether the applied external provider has records in
// the legacy collections: the condition for offering a migration when the
// organization is first created.
func (s *Store) LegacyRecords(view View) bool {
	if view.Setup == nil || view.Setup.AppliedProvider == nil || view.Setup.AppliedProvider.Mode != ModeExternal {
		return false
	}
	_, rows, ok := s.currentRecords(*view.Setup)
	return ok && slices.ContainsFunc(rows, func(r Record) bool {
		return slices.Contains([]string{"customers", "internal", "personal", "friends"}, r.Collection)
	})
}

// List reads one page of the registered root or of a candidate below it. It
// never descends on its own, never reads file content and never follows a
// link. A cursor continues the listing it was issued for.
func (s *Store) List(rootID string, parent, cursorID *string) (Listing, error) {
	view := s.View()
	if view.Setup == nil {
		return Listing{}, ErrUnavailable
	}
	setup := *view.Setup
	root, err := s.verifiedRoot(&setup, rootID)
	if err != nil {
		return Listing{}, err
	}
	now := s.config.Now()
	var page *cursor
	if cursorID != nil {
		page = s.candidates.take(*cursorID, now)
		if page == nil || page.rootID != rootID || !equalString(page.parent, parent) {
			return Listing{}, ErrCursorUnknown
		}
	} else {
		page, err = s.readListing(root, parent, now)
		if err != nil {
			return Listing{}, err
		}
	}
	_, rows, ok := s.currentRecords(setup)
	listing := page.listing
	listing.Entries = []Entry{}
	end := min(page.offset+PageEntries, len(page.entries))
	for _, child := range page.entries[page.offset:end] {
		relative := append(slices.Clone(page.parentRel), child.Name)
		path := strings.TrimSuffix(page.parentPath, "/") + "/" + child.Name
		id, err := s.candidates.issue(rootID, relative, path, Evidence{Device: child.Device, Inode: child.Inode, Birth: birthText(child.Birth)}, now)
		if err != nil {
			return Listing{}, ErrUnavailable
		}
		listing.Entries = append(listing.Entries, Entry{CandidateID: id, Display: Display(child.Name), Markers: markers(child.Git, child.ProjectYML), Record: entryRecord(rows, ok, path)})
	}
	listing.NextCursor = nil
	if end < len(page.entries) {
		page.offset = end
		id, err := s.candidates.keep(page, now)
		if err != nil {
			return Listing{}, ErrUnavailable
		}
		listing.NextCursor = &id
	}
	return listing, nil
}

func (s *Store) readListing(root *Root, parent *string, now time.Time) (*cursor, error) {
	page := &cursor{rootID: root.RootID, parent: cloneString(parent), parentPath: root.Path}
	expect := root.Evidence
	if parent != nil {
		held := s.candidates.lookup(*parent, root.RootID, now)
		if held == nil {
			return nil, ErrCandidateUnknown
		}
		page.parentPath, page.parentRel, expect = held.path, held.relative, held.evidence
	}
	children, more, err := s.config.Platform.List(page.parentPath, expect, DirectoryEntries)
	if err != nil {
		if parent != nil {
			return nil, ErrCandidateUnknown
		}
		return nil, ErrRootChanged
	}
	sort.Slice(children, func(i, j int) bool { return children[i].Name < children[j].Name })
	page.listing = Listing{RootID: root.RootID, Parent: cloneString(parent), Omitted: map[string]int{}, Truncated: more}
	uid := s.config.Platform.UID()
	for _, child := range children {
		if refusal := childRefusal(child, uid, expect.Device); refusal != "" {
			page.listing.Omitted[refusal]++
			if refusal == OmitUnreadable {
				page.listing.Incomplete = true
			}
			continue
		}
		relative := append(slices.Clone(page.parentRel), child.Name)
		if _, valid := RelativePath(strings.Join(relative, "/")); !valid {
			page.listing.Truncated = true
			continue
		}
		page.entries = append(page.entries, child)
	}
	return page, nil
}

// Resolve proves an exact relative path below the registered root and
// issues its candidate.
func (s *Store) Resolve(rootID, relative string) (Entry, error) {
	view := s.View()
	if view.Setup == nil {
		return Entry{}, ErrUnavailable
	}
	setup := *view.Setup
	root, err := s.verifiedRoot(&setup, rootID)
	if err != nil {
		return Entry{}, err
	}
	parts, ok := RelativePath(relative)
	if !ok {
		return Entry{}, ErrPathInvalid
	}
	var git, projectYML bool
	proof, err := s.confinedWith(root, parts, func(path string) (Proof, error) {
		var proof Proof
		var err error
		proof, git, projectYML, err = s.config.Platform.InspectMarkers(path)
		return proof, err
	})
	if err != nil {
		return Entry{}, err
	}
	path := strings.TrimSuffix(root.Path, "/") + "/" + strings.Join(parts, "/")
	id, err := s.candidates.issue(rootID, parts, path, proof.Evidence(), s.config.Now())
	if err != nil {
		return Entry{}, ErrUnavailable
	}
	_, rows, ok := s.currentRecords(setup)
	return Entry{CandidateID: id, Display: Display(parts[len(parts)-1]), Markers: markers(git, projectYML), Record: entryRecord(rows, ok, path)}, nil
}

// fixedBundled checks the producer-specific layout without importing the
// provider package. Neither a path nor these value checks establish proof.
func (s *Store) fixedBundled(a *AppliedProvider) bool {
	return a != nil && a.ProducerID != nil && a.CatalogueDirectory != nil &&
		s.config.Policy.StateDirectory != "" && *a.CatalogueDirectory == filepath.Join(s.config.Policy.StateDirectory, "catalogue-providers", *a.ProducerID, "catalogue")
}

// SelectMain records explicit presentation intent only after rechecking the
// registered producer, record, path and directory evidence. A disappeared main
// stays selected and unresolved; no other checkout inherits the choice.
func (s *Store) SelectMain(ifRevision uint64, bindingID string) (View, error) {
	return s.mutate(ifRevision, func(setup *Setup) error {
		index := slices.IndexFunc(setup.Bindings, func(b Binding) bool { return b.BindingID == bindingID })
		if index < 0 {
			return ErrBindingUnknown
		}
		b := setup.Bindings[index]
		if b.Retired {
			return ErrBindingRetired
		}
		deadline := s.config.Now().Add(s.config.Deadline)
		applied := setup.AppliedProvider
		if b.ProjectID == nil || applied == nil || applied.ProducerID == nil || b.ProducerID != *applied.ProducerID || !s.appliedMatches(applied) {
			return ErrRecordAbsent
		}
		records := s.config.Records()
		if !records.Available || !s.config.Now().Before(deadline) || s.checkBinding(b, recordsKeyed(records.Rows, b.RecordKey)).State != StateResolved {
			return ErrRecordAbsent
		}
		for i := range setup.Bindings {
			other := &setup.Bindings[i]
			if other.ProducerID == b.ProducerID && equalString(other.ProjectID, b.ProjectID) {
				other.Main = i == index
			}
		}
		return nil
	})
}
