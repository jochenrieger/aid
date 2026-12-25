// Package covers takes, keeps and serves AID's own project thumbnails (plan
// 035). A picture is taken only of a running local server that the control
// supervisor attributes to the project, with an installed browser that can
// reach this Mac only. The catalogue and its covers are never written.
package covers

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/privatestore"
	"github.com/jochenrieger/aid/internal/state"
)

const (
	// MaxProjects bounds the kept projects.
	MaxProjects  = 1024
	maxTextBytes = 2048
	fileVersion  = 1
)

// Sources of a picture.
const (
	SourceTaken  = "taken"
	SourceChosen = "chosen"
)

// The outcomes of a refused change. Their texts are the API's codes.
var (
	ErrUnavailable    = errors.New("covers-unavailable")
	ErrInvalid        = errors.New("cover-invalid")
	ErrUnknownProject = errors.New("project-unknown")
	ErrNotRunning     = errors.New("server-not-running")
	ErrBusy           = errors.New("capture-busy")
	ErrNever          = errors.New("cover-switched-off")
	ErrLimit          = errors.New("cover-limit")
	ErrWriteFailed    = errors.New("covers-write-failed")
	ErrWriteUncertain = errors.New("covers-write-uncertain")
)

// failures is the closed set of reasons a failed capture is shown with.
var failures = []string{ErrNoBrowser.Error(), ErrBrowser.Error(), ErrNotLocal.Error(), ErrPageFailed.Error(), ErrPageError.Error(), ErrRedirected.Error(),
	ErrSignIn.Error(), ErrBlank.Error(), ErrTooLarge.Error(), ErrTimeout.Error(), ErrWriteFailed.Error()}

// entry is what is kept for one project.
type entry struct {
	ID      string `json:"id"`
	File    string `json:"file"`
	Source  string `json:"source"`
	TakenAt string `json:"takenAt"`
	Never   bool   `json:"never"`
}

func (e entry) empty() bool { return e.File == "" && !e.Never }

type document struct {
	Version   int     `json:"version"`
	HostID    string  `json:"hostId"`
	Revision  uint64  `json:"revision"`
	Automatic bool    `json:"automatic"`
	Projects  []entry `json:"projects"`
}

type content struct {
	automatic bool
	projects  []entry
}

func (c content) clone() content {
	c.projects = slices.Clone(c.projects)
	return c
}

func (c content) names(file string) bool {
	return slices.ContainsFunc(c.projects, func(e entry) bool { return e.File == file })
}

func (e entry) valid() bool {
	if e.ID == "" || len(e.ID) > maxTextBytes || e.empty() {
		return false
	}
	if e.File == "" {
		return e.Source == "" && e.TakenAt == ""
	}
	_, err := time.Parse(time.RFC3339, e.TakenAt)
	return err == nil && !e.Never && ValidName(e.File) && (e.Source == SourceTaken || e.Source == SourceChosen)
}

var storeReasons = privatestore.Reasons[names.Reason]{UnsafeFile: names.ReasonUnsafeFile, Oversize: names.ReasonOversize, Unreadable: names.ReasonUnreadable, DurabilityUncertain: names.ReasonDurabilityUncertain}

type core = privatestore.Core[content, names.Reason]

func parseFor(hostID string) privatestore.ParseFunc[content, names.Reason] {
	return func(data []byte) (uint64, content, names.Reason) {
		var version struct {
			Version int `json:"version"`
		}
		if _, err := names.StrictObject(data); err != nil || json.Unmarshal(data, &version) != nil || version.Version < 1 {
			return 0, content{}, names.ReasonMalformed
		}
		if version.Version > fileVersion {
			return 0, content{}, names.ReasonNewerVersion
		}
		var held document
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&held) != nil || held.Revision == 0 || held.Revision > names.MaxRevision || len(held.Projects) > MaxProjects {
			return 0, content{}, names.ReasonMalformed
		}
		if held.HostID != hostID {
			return 0, content{}, names.ReasonForeignHost
		}
		seen := map[string]bool{}
		for _, e := range held.Projects {
			if !e.valid() || seen[e.ID] {
				return 0, content{}, names.ReasonMalformed
			}
			seen[e.ID] = true
		}
		return held.Revision, content{automatic: held.Automatic, projects: held.Projects}, ""
	}
}

func openCore(directory, hostID string) *core {
	return privatestore.OpenFile(func() (*state.NamesFile, error) { return state.OpenWorkCovers(directory) }, storeReasons, nil, parseFor(hostID))
}

func commit(c *core, hostID string, next content) error {
	if !c.WritableLocked() || c.RevisionLocked() >= names.MaxRevision {
		return ErrUnavailable
	}
	if len(next.projects) > MaxProjects {
		return ErrLimit
	}
	revision := c.RevisionLocked() + 1
	projects := next.projects
	if projects == nil {
		projects = []entry{}
	}
	data, err := json.Marshal(document{Version: fileVersion, HostID: hostID, Revision: revision, Automatic: next.automatic, Projects: projects})
	if err != nil {
		return ErrWriteFailed
	}
	return c.CommitLocked(data, state.WorkCoversSizeLimit, revision, next, parseFor(hostID), privatestore.CommitErrors{LimitExceeded: ErrLimit, WriteFailed: ErrWriteFailed, WriteUncertain: ErrWriteUncertain})
}

func newMemoryCore() *core { return privatestore.NewMemory[content](storeReasons, nil) }

// Failures lists every reason a failed capture is shown with.
func Failures() []string { return slices.Clone(failures) }
