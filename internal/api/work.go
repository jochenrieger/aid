package api

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/jochenrieger/aid/internal/covers"
	"github.com/jochenrieger/aid/internal/work"
)

const workPath = "/api/v1/work"
const workThumbnailsPath = "/api/v1/work/thumbnails/"

// WorkProvider serves the saved launcher projection and the covers it names.
// It reads the catalogue service's files and never collects.
type WorkProvider interface {
	View() work.Envelope
	Thumbnail(name string) (data []byte, contentType string, ok bool)
}

func (h *Handler) serveWork(w http.ResponseWriter) {
	if h.config.Work == nil {
		h.write(w, http.StatusOK, work.New(work.Config{}).View())
		return
	}
	envelope := h.config.Work.View()
	if envelope.SourceContext != nil {
		current, proved := h.workContext()
		if !proved || current != *envelope.SourceContext {
			envelope.SourceContext = nil
		}
	}
	if envelope.SourceContext == nil {
		envelope.Presentation = nil
	}
	h.write(w, http.StatusOK, envelope)
}

// serveWorkThumbnail answers one cover by name. Every refusal is the same
// 404, so a response never tells whether a file exists. The name is one path
// segment and a query is refused; the provider checks it against the current
// projection.
func (h *Handler) serveWorkThumbnail(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, workThumbnailsPath)
	if r.URL.RawQuery != "" || r.URL.ForceQuery || name == "" || strings.Contains(name, "/") {
		h.failure(w, http.StatusNotFound, "route-not-found")
		return
	}
	var data []byte
	var contentType string
	ok := false
	// AID's own pictures have names of their own form; the catalogue's are
	// checked against the projection.
	if h.config.Covers != nil && covers.ValidName(name) {
		data, contentType, ok = h.config.Covers.Image(name)
	}
	if !ok && h.config.Work != nil {
		data, contentType, ok = h.config.Work.Thumbnail(name)
	}
	if !ok || len(data) == 0 || len(data) > work.ThumbnailLimit {
		h.failure(w, http.StatusNotFound, "route-not-found")
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	w.WriteHeader(http.StatusOK)
	w.Write(data)
}

const workRefreshPath = "/api/v1/work/refresh"
const workRefreshBodyLimit = 128

// WorkRefresher queues the one confirmed bundled worker. It supplies neither
// paths nor commands and never starts a provider.
type WorkRefresher interface{ Refresh() error }

type WorkRefreshResponse struct {
	Schema   string `json:"schema"`
	Accepted bool   `json:"accepted"`
}

func (h *Handler) refreshWork(w http.ResponseWriter, r *http.Request) {
	if !h.readEmptyJSONPost(w, r, workRefreshBodyLimit) {
		return
	}
	if h.config.WorkRefresh == nil || h.config.WorkRefresh.Refresh() != nil {
		h.failure(w, http.StatusServiceUnavailable, "refresh-unavailable")
		return
	}
	h.write(w, http.StatusAccepted, WorkRefreshResponse{Schema: "aid.work-refresh/v1", Accepted: true})
}
