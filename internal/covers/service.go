package covers

import (
	"bytes"
	"context"
	"image/jpeg"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jochenrieger/aid/internal/names"
)

const (
	// lookInterval is how often automatic capture looks at the running
	// servers. A server is taken only when two looks in a row found it ready.
	lookInterval = 20 * time.Second
	// retryAfter is the rest after a failure. Another address or a restart
	// ends it early.
	retryAfter = 24 * time.Hour
	// Bounds of a chosen picture.
	maxChosenWidth  = 2560
	maxChosenHeight = 1600
)

// Project is one project of the current catalogue.
type Project struct {
	ID string
	// Covered reports a picture the catalogue supplies.
	Covered bool
}

// Server is one running local server that is proven to belong to a project
// and may be opened.
type Server struct {
	ID        string
	ProjectID string
	Address   string
}

// failure is the last failed capture of a project, with the time each of its
// addresses failed. It is kept in memory only.
type failure struct {
	reason, at string
	tried      map[string]time.Time
}

// Config is application wiring, never HTTP input.
type Config struct {
	// Directory is the private state directory. Empty keeps everything in
	// memory, as fixture mode does.
	Directory string
	HostID    string
	// Projects returns the current catalogue's projects, false without one.
	Projects func() ([]Project, bool)
	Servers  func(context.Context) []Server
	Take     func(context.Context, string) ([]byte, error)
	// Browser reports whether a browser is installed.
	Browser func() bool
	Now     func() time.Time
}

// Service owns the index, the pictures and the one capture at a time.
type Service struct {
	config Config
	core   *core
	images *images
	ctx    context.Context
	cancel context.CancelFunc
	jobs   sync.WaitGroup
	// busy is the project whose picture is being taken; guarded by the core's
	// lock, as every other change is.
	busy   string
	failed map[string]failure
	closed bool
	seen   map[string]string
}

// New opens the store. It never fails: an index that cannot be used leaves
// the thumbnails unavailable with their reason and the file untouched.
func New(config Config) *Service {
	if config.Now == nil {
		config.Now = time.Now
	}
	s := &Service{config: config, images: &images{state: config.Directory, memory: map[string][]byte{}}, failed: map[string]failure{}, seen: map[string]string{}}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	if config.Directory == "" {
		s.core = newMemoryCore()
		return s
	}
	s.core = openCore(config.Directory, config.HostID)
	return s
}

// ProjectView is one project of the current catalogue that something is kept
// for.
type ProjectView struct {
	ID       string  `json:"id"`
	File     *string `json:"file"`
	Source   *string `json:"source"`
	TakenAt  *string `json:"takenAt"`
	Never    bool    `json:"never"`
	Failure  *string `json:"failure"`
	FailedAt *string `json:"failedAt"`
}

// View is a detached copy for the API.
type View struct {
	Available bool
	Writable  bool
	Reason    *names.Reason
	Automatic bool
	Browser   bool
	Busy      string
	Projects  []ProjectView
}

func optional(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func find(entries []entry, id string) int {
	return slices.IndexFunc(entries, func(e entry) bool { return e.ID == id })
}

func kept(entries []entry, id string) entry {
	if at := find(entries, id); at >= 0 {
		return entries[at]
	}
	return entry{ID: id}
}

func (s *Service) projects() ([]Project, bool) {
	if s.config.Projects == nil {
		return nil, false
	}
	return s.config.Projects()
}

func (s *Service) View() View {
	projects, known := s.projects()
	s.core.Lock()
	defer s.core.Unlock()
	status := s.core.StatusLocked()
	view := View{Available: status.Available, Writable: status.Writable, Reason: status.Reason, Busy: s.busy, Browser: s.config.Browser != nil && s.config.Browser(), Projects: []ProjectView{}}
	if !status.Available {
		return view
	}
	held := s.core.ValueLocked()
	view.Automatic = held.automatic
	ids := []string{}
	if known {
		for _, project := range projects {
			ids = append(ids, project.ID)
		}
	} else {
		for _, e := range held.projects {
			ids = append(ids, e.ID)
		}
	}
	slices.Sort(ids)
	for _, id := range slices.Compact(ids) {
		if e, last := kept(held.projects, id), s.failed[id]; !e.empty() || last.reason != "" {
			view.Projects = append(view.Projects, ProjectView{ID: id, File: optional(e.File), Source: optional(e.Source), TakenAt: optional(e.TakenAt), Never: e.Never, Failure: optional(last.reason), FailedAt: optional(last.at)})
		}
	}
	return view
}

// Image returns one picture the index names.
func (s *Service) Image(name string) (data []byte, contentType string, ok bool) {
	s.core.Lock()
	defer s.core.Unlock()
	if !s.core.AvailableLocked() || !s.core.ValueLocked().names(name) {
		return nil, "", false
	}
	data, contentType, err := s.images.get(name)
	return data, contentType, err == nil
}

func (s *Service) current(id string) bool {
	projects, known := s.projects()
	return known && slices.ContainsFunc(projects, func(p Project) bool { return p.ID == id })
}

// change edits the entry of one current project and commits the index.
func (s *Service) change(id string, edit func(*entry)) error {
	if !s.current(id) {
		return ErrUnknownProject
	}
	s.core.Lock()
	defer s.core.Unlock()
	return s.changeLocked(id, edit)
}

func (s *Service) changeLocked(id string, edit func(*entry)) error {
	if s.closed || !s.core.WritableLocked() {
		return ErrUnavailable
	}
	next := s.core.ValueLocked().clone()
	before := kept(next.projects, id)
	changed := before
	edit(&changed)
	if changed != before {
		if at := find(next.projects, id); at >= 0 {
			next.projects = slices.Delete(next.projects, at, at+1)
		}
		if !changed.empty() {
			if !changed.valid() {
				return ErrInvalid
			}
			next.projects = append(next.projects, changed)
		}
		if err := commit(s.core, s.config.HostID, next); err != nil {
			return err
		}
		if before.File != "" && !next.names(before.File) {
			s.images.remove(before.File)
		}
	}
	delete(s.failed, id)
	return nil
}

func (s *Service) stamp() string { return s.config.Now().UTC().Format(time.RFC3339) }

// Choose stores a picture the user picked. It is a JPEG the page made from
// their file.
func (s *Service) Choose(id string, data []byte) error {
	size, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || !validImage(data, ".jpg") || len(data) > ImageLimit || size.Width < 1 || size.Height < 1 || size.Width > maxChosenWidth || size.Height > maxChosenHeight {
		return ErrInvalid
	}
	if !s.current(id) {
		return ErrUnknownProject
	}
	s.core.Lock()
	defer s.core.Unlock()
	return s.keepLocked(id, data, SourceChosen)
}

func (s *Service) keepLocked(id string, data []byte, source string) error {
	if s.closed || !s.core.WritableLocked() {
		return ErrUnavailable
	}
	name, err := s.images.put(data)
	if err != nil {
		return ErrWriteFailed
	}
	err = s.changeLocked(id, func(e *entry) {
		*e = entry{ID: id, File: name, Source: source, TakenAt: s.stamp()}
	})
	// After an uncertain write the index may or may not name the picture.
	if err != nil && err != ErrWriteUncertain && !s.core.ValueLocked().names(name) {
		s.images.remove(name)
	}
	return err
}

// Remove forgets a project's picture and its last failure. A picture of the
// catalogue shows again.
func (s *Service) Remove(id string) error {
	return s.change(id, func(e *entry) {
		*e = entry{ID: e.ID, Never: e.Never}
	})
}

// Never switches pictures of a project off, which also removes AID's own, or
// allows them again.
func (s *Service) Never(id string, on bool) error {
	return s.change(id, func(e *entry) {
		if on {
			*e = entry{ID: e.ID}
		}
		e.Never = on
	})
}

// Automatic switches automatic capture.
func (s *Service) Automatic(on bool) error {
	s.core.Lock()
	defer s.core.Unlock()
	if s.closed || !s.core.WritableLocked() {
		return ErrUnavailable
	}
	next := s.core.ValueLocked().clone()
	if next.automatic == on {
		return nil
	}
	next.automatic = on
	return commit(s.core, s.config.HostID, next)
}

// Capture starts taking a picture of one running server and returns at once.
// The view tells when it ended.
func (s *Service) Capture(ctx context.Context, server string) error {
	if s.config.Servers == nil || s.config.Take == nil {
		return ErrUnavailable
	}
	for _, running := range s.config.Servers(ctx) {
		if running.ID == server {
			return s.start(running, false)
		}
	}
	return ErrNotRunning
}

func (s *Service) start(server Server, automatic bool) error {
	if !LocalAddress(server.Address) {
		return ErrNotLocal
	}
	s.core.Lock()
	defer s.core.Unlock()
	held := s.core.ValueLocked()
	if s.closed || !s.core.WritableLocked() || automatic && !held.automatic {
		return ErrUnavailable
	}
	if s.busy != "" {
		return ErrBusy
	}
	before := kept(held.projects, server.ProjectID)
	if before.Never {
		return ErrNever
	}
	s.busy = server.ProjectID
	s.jobs.Add(1)
	go func() {
		defer s.jobs.Done()
		data, err := s.config.Take(s.ctx, server.Address)
		// The address must still belong to the project's own server: another
		// process can have taken the port while the picture was made.
		if err == nil && !slices.Contains(s.config.Servers(s.ctx), server) {
			err = ErrPageFailed
		}
		s.core.Lock()
		defer s.core.Unlock()
		s.busy = ""
		held := s.core.ValueLocked()
		// What the user chose or switched off meanwhile wins.
		if s.ctx.Err() != nil || kept(held.projects, server.ProjectID) != before || automatic && !held.automatic {
			return
		}
		if err == nil {
			err = s.keepLocked(server.ProjectID, data, SourceTaken)
		}
		if err == nil {
			return
		}
		reason := err.Error()
		if !slices.Contains(failures, reason) {
			reason = ErrWriteFailed.Error()
		}
		tried := s.failed[server.ProjectID].tried
		if tried == nil {
			tried = map[string]time.Time{}
		}
		tried[server.Address] = s.config.Now()
		s.failed[server.ProjectID] = failure{reason, s.stamp(), tried}
	}()
	return nil
}

// Start begins to take missing pictures while automatic capture is on. Close
// ends it.
func (s *Service) Start() {
	s.core.Lock()
	defer s.core.Unlock()
	if s.closed {
		return
	}
	s.jobs.Add(1)
	go func() {
		defer s.jobs.Done()
		ticker := time.NewTicker(lookInterval)
		defer ticker.Stop()
		for {
			select {
			case <-s.ctx.Done():
				return
			case <-ticker.C:
				s.look(s.ctx)
			}
		}
	}()
}

// look starts at most one capture: the first ready server of a project that
// has no picture from anywhere.
func (s *Service) look(ctx context.Context) {
	s.core.Lock()
	idle := !s.closed && s.busy == "" && s.core.WritableLocked() && s.core.ValueLocked().automatic
	s.core.Unlock()
	if !idle || s.config.Servers == nil || s.config.Browser == nil || !s.config.Browser() {
		clear(s.seen)
		return
	}
	projects, known := s.projects()
	if !known {
		clear(s.seen)
		return
	}
	servers := s.config.Servers(ctx)
	slices.SortFunc(servers, func(a, b Server) int { return strings.Compare(a.ID, b.ID) })
	seen := map[string]string{}
	var wanted *Server
	for _, server := range servers {
		seen[server.ID] = server.Address
		if wanted == nil && s.seen[server.ID] == server.Address && LocalAddress(server.Address) && s.missing(server, projects) {
			wanted = &server
		}
	}
	s.seen = seen
	if wanted != nil {
		s.start(*wanted, true)
	}
}

func (s *Service) missing(server Server, projects []Project) bool {
	if slices.ContainsFunc(projects, func(p Project) bool { return p.ID == server.ProjectID && p.Covered }) {
		return false
	}
	s.core.Lock()
	defer s.core.Unlock()
	if !kept(s.core.ValueLocked().projects, server.ProjectID).empty() {
		return false
	}
	at, failed := s.failed[server.ProjectID].tried[server.Address]
	return !failed || s.config.Now().Sub(at) >= retryAfter
}

// Close ends a capture in progress, waits for its browser to be gone and
// takes no more changes, so the caller may release the instance lock.
func (s *Service) Close() {
	s.core.Lock()
	s.closed = true
	s.core.Unlock()
	s.cancel()
	s.jobs.Wait()
	s.core.Close(nil)
}
