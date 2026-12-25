package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/jochenrieger/aid/internal/control"
	"github.com/jochenrieger/aid/internal/covers"
	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/work"
)

// coversPath serves AID's own project thumbnails on GET and takes one change
// on POST. The pictures themselves come from the thumbnail route.
const coversPath = "/api/v1/work/covers"

// CoversSchema names the envelope.
const CoversSchema = "aid.work-covers/v1"

// CoversBodyLimit bounds the body of a change: a chosen picture of the
// thumbnail limit in base64 and its few other members.
const CoversBodyLimit = 720 << 10

const coversActionCapture, coversActionChoose, coversActionRemove, coversActionNever, coversActionAutomatic = "capture", "choose", "remove", "never", "automatic"

var coversActions = []string{coversActionCapture, coversActionChoose, coversActionRemove, coversActionNever, coversActionAutomatic}

// coversErrorCodes is the closed set of codes a refused change answers with
// besides the general ones of every route.
var coversErrorCodes = []string{"bad-request", "origin-required", "body-limit", "unsupported-media-type",
	covers.ErrInvalid.Error(), covers.ErrUnknownProject.Error(), covers.ErrNotRunning.Error(), covers.ErrNotLocal.Error(), covers.ErrBusy.Error(), covers.ErrNever.Error(),
	covers.ErrLimit.Error(), covers.ErrUnavailable.Error(), covers.ErrWriteFailed.Error(), covers.ErrWriteUncertain.Error()}

// coversResponse is the envelope of the read and of an accepted change. Busy
// is the project whose picture is being taken.
type coversResponse struct {
	Schema    string               `json:"schema"`
	Available bool                 `json:"available"`
	Writable  bool                 `json:"writable"`
	Reason    *names.Reason        `json:"reason"`
	Automatic bool                 `json:"automatic"`
	Browser   bool                 `json:"browser"`
	Busy      *string              `json:"busy"`
	Projects  []covers.ProjectView `json:"projects"`
}

func coversEnvelope(view covers.View) coversResponse {
	return coversResponse{Schema: CoversSchema, Available: view.Available, Writable: view.Writable, Reason: view.Reason, Automatic: view.Automatic, Browser: view.Browser, Busy: optional(view.Busy), Projects: view.Projects}
}

func coversStatus(err error) int {
	switch err {
	case covers.ErrInvalid, covers.ErrNotLocal:
		return http.StatusUnprocessableEntity
	case covers.ErrUnknownProject, covers.ErrNotRunning, covers.ErrBusy, covers.ErrNever, covers.ErrLimit:
		return http.StatusConflict
	}
	return http.StatusServiceUnavailable
}

func (h *Handler) serveCovers(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		h.failure(w, http.StatusBadRequest, errBadRequest.Error())
		return
	}
	if h.config.Covers == nil {
		reason := names.ReasonDisabled
		h.write(w, http.StatusOK, coversEnvelope(covers.View{Reason: &reason, Projects: []covers.ProjectView{}}))
		return
	}
	h.write(w, http.StatusOK, coversEnvelope(h.config.Covers.View()))
}

// changeCovers takes one action with exactly its members. A capture names a
// server of the control view, never an address, and a picture names a project
// of the current catalogue, never a path.
func (h *Handler) changeCovers(w http.ResponseWriter, r *http.Request) {
	members, ok := h.readJSONPost(w, r, CoversBodyLimit)
	if !ok {
		return
	}
	service := h.config.Covers
	if service == nil {
		h.failure(w, http.StatusServiceUnavailable, covers.ErrUnavailable.Error())
		return
	}
	action, actionOK := names.StrictString(members["action"])
	project, projectOK := names.StrictString(members["project"])
	on, onOK := strictBool(members["on"])
	var err error
	status, valid := http.StatusOK, false
	switch action {
	case coversActionCapture:
		var server string
		server, valid = names.StrictString(members["server"])
		if valid = valid && names.HasMembers(members, "action", "server"); valid {
			status, err = http.StatusAccepted, service.Capture(r.Context(), server)
		}
	case coversActionChoose:
		encoded, encodedOK := names.StrictString(members["image"])
		data, decodeErr := base64.StdEncoding.DecodeString(encoded)
		if valid = projectOK && encodedOK && decodeErr == nil && names.HasMembers(members, "action", "project", "image"); valid {
			err = service.Choose(project, data)
		}
	case coversActionRemove:
		if valid = projectOK && names.HasMembers(members, "action", "project"); valid {
			err = service.Remove(project)
		}
	case coversActionNever:
		if valid = projectOK && onOK && names.HasMembers(members, "action", "project", "on"); valid {
			err = service.Never(project, on)
		}
	case coversActionAutomatic:
		if valid = onOK && names.HasMembers(members, "action", "on"); valid {
			err = service.Automatic(on)
		}
	}
	if !actionOK || !valid {
		h.failure(w, http.StatusBadRequest, errBadRequest.Error())
		return
	}
	if err != nil {
		h.failure(w, coversStatus(err), err.Error())
		return
	}
	h.write(w, status, coversEnvelope(service.View()))
}

// coverCatalogue is the catalogue in use now: it can change while AID runs.
type coverCatalogue interface {
	Projects() ([]work.CatalogueProject, bool)
	SourceContext() (string, bool)
}

// applicationCovers wires the thumbnails to the current catalogue, the
// control view and an installed browser.
func applicationCovers(config ApplicationConfig, hostID string, catalogue coverCatalogue, controls control.Provider) *covers.Service {
	wiring := covers.Config{HostID: hostID,
		Projects: func() ([]covers.Project, bool) {
			entries, ok := catalogue.Projects()
			projects := make([]covers.Project, 0, len(entries))
			for _, entry := range entries {
				projects = append(projects, covers.Project{ID: entry.ID, Covered: entry.Covered})
			}
			return projects, ok
		},
		Servers: func(ctx context.Context) []covers.Server { return coverServers(ctx, catalogue, controls) },
	}
	if config.Fixture != "" {
		wiring.Browser = func() bool { return true }
		wiring.Take = fixturePicture
		return covers.New(wiring)
	}
	home, _ := os.UserHomeDir()
	browser := func() string { return covers.FindBrowser(home) }
	wiring.Directory = config.StateDirectory
	wiring.Browser = func() bool { return browser() != "" }
	wiring.Take = func(ctx context.Context, address string) ([]byte, error) {
		return covers.Browser{Path: browser(), Profile: filepath.Join(config.StateDirectory, "covers-browser")}.Capture(ctx, address)
	}
	return covers.New(wiring)
}

// coverServers returns the servers the supervisor offers to open and has
// proven to be a project's own, each with the one catalogue project it belongs
// to. An answer for another catalogue or outside the control contract yields
// none.
func coverServers(ctx context.Context, catalogue coverCatalogue, controls control.Provider) []covers.Server {
	expected, proved := catalogue.SourceContext()
	peer, bound := controls.(control.BoundProvider)
	if !proved || !bound {
		return nil
	}
	envelope, answer := peer.ViewBound(ctx, expected)
	envelope, valid := controlsEnvelope(envelope)
	projects, known := catalogue.Projects()
	if current, live := catalogue.SourceContext(); !live || current != expected || answer != expected || !valid || !known || envelope.Availability != control.AvailabilityOK {
		return nil
	}
	owners := map[string][]string{}
	for _, project := range projects {
		owners[project.Key] = append(owners[project.Key], project.ID)
	}
	servers := []covers.Server{}
	for _, entry := range envelope.Enrollments {
		if owner := owners[entry.RecordKey]; len(owner) == 1 && entry.URL != "" && entry.Readiness == control.ReadinessReady && ownServer(entry) {
			servers = append(servers, covers.Server{ID: entry.ID, ProjectID: owner[0], Address: entry.URL})
		}
	}
	return servers
}

// ownServer reports a server AID started, or one started outside AID whose
// process or containers the supervisor identified. A port that merely answers
// can be another project's: such a command server offers no Stop.
func ownServer(entry control.Entry) bool {
	return entry.State == control.StateRunning || entry.State == control.StateExternal && (entry.CanStop || entry.Manager == control.ManagerDDEV)
}

// fixturePicture is a synthetic picture after a short wait.
func fixturePicture(ctx context.Context, _ string) ([]byte, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(700 * time.Millisecond):
	}
	picture := image.NewRGBA(image.Rect(0, 0, 640, 400))
	for y := range 400 {
		for x := range 640 {
			picture.Set(x, y, color.RGBA{uint8(40 + x/5), uint8(90 + y/4), 150, 255})
		}
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, picture, nil); err != nil {
		return nil, covers.ErrBrowser
	}
	return out.Bytes(), nil
}
