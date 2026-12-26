// Package api serves cached observations, retained history and the user's
// saved names, setup choices and personal Work organization. The handler
// reads the cached observations and the in-memory history view through
// provider interfaces. Artifact reads lazily load the collector's saved
// metadata inventory and never scan source roots. Work reads load the
// catalogue service's saved projection and the covers it names. Its only
// writes are the names routes, the save of Work's preferences (the
// favourites, their order, the list form and the opening tab, kept in AID's
// private state), the typed setup and organization writes of setup.json and
// work-organization.json, a bounded bundled catalogue refresh request,
// and an explicit artifact scan request, which starts the existing collector's separate private-inventory scan. The local server
// route forwards one validated action to the control provider and starts or
// stops nothing itself.
package api

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jochenrieger/aid/internal/artifacts"
	"github.com/jochenrieger/aid/internal/buildinfo"
	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/control"
	"github.com/jochenrieger/aid/internal/covers"
	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/privatestore"
	"github.com/jochenrieger/aid/internal/servicesettings"
	"github.com/jochenrieger/aid/internal/work"
	"github.com/jochenrieger/aid/internal/workprefs"
)

const MaxJSON = 8 << 20

// HistorySchemaVersion is the version of the history envelope.
const HistorySchemaVersion = "1"

// HistoryResponseLimit is where a history response is cut. The cut keeps a
// contiguous prefix of the page and sets truncated.
const HistoryResponseLimit = 4 << 20

// A cursor is a sequence, which is a safe integer of at most sixteen digits.
const historyMaxCursor = 1<<53 - 1

type SnapshotProvider interface{ Snapshot() model.Snapshot }
type rawSnapshotProvider interface{ SnapshotJSON() ([]byte, error) }
type readOnlySnapshotProvider interface{ ReadOnlySnapshot() model.Snapshot }

var responseNewline = []byte{'\n'}
var historyEmptyTail = []byte(`,"truncated":false,"entries":[]}`)

type Config struct {
	launchIdentity string // Verified by the service operator on socket-activated starts.
	Store          SnapshotProvider
	// History serves retained history from memory. Without one the route
	// answers as a disabled ledger does.
	History collect.HistoryProvider
	// Names serves and edits the saved names. Without one the names route
	// answers as a disabled store does and every edit is refused.
	Names     *Names
	Artifacts ArtifactProvider
	// Work serves the saved launcher projection. Without one the route
	// answers as an unconfigured catalogue does and no cover is served.
	Work WorkProvider
	// Covers keeps AID's own project thumbnails. Without one the read answers
	// as a disabled store does and every change is refused.
	Covers *covers.Service
	// WorkRefresh queues the existing bundled producer. Without one the
	// explicit refresh action is unavailable; a read never invokes it.
	WorkRefresh WorkRefresher
	// WorkPreferences keeps Work's favourites, their order, the list form and
	// the opening tab. Without one the read answers as a disabled store does
	// and every save is refused.
	WorkPreferences *workprefs.Store
	// ServicesSettings keeps persistent Services observation toggles and
	// preferred container runtime. Without one the read answers as disabled
	// and every save is refused.
	ServicesSettings *servicesettings.Store
	// OnServicesSettingsSaved notifies the live scheduler when Services
	// settings change. runtimeChanged is true when containerRuntime changed.
	OnServicesSettingsSaved func(runtimeChanged bool)
	// Setup keeps the private setup choices and the personal Work
	// organization. Without one the reads answer as disabled stores do and
	// every write is refused.
	Setup *Setup
	// SetupRuntime is this running application's held selection proof.
	SetupRuntime func() SetupRuntime
	// Controls serves the status of the enrolled local servers and takes
	// their actions. Without one the route answers as an absent supervisor
	// does and every action is refused.
	Controls control.Provider
	// Sessions is the private file of signed-in browsers. Without one they
	// are kept in memory and end with the process.
	Sessions         privatestore.Persistence
	Token            string
	Authority        string
	Assets           fs.FS
	MaxResponseBytes int
}
type Handler struct {
	config   Config
	token    [32]byte
	rawToken []byte
	build    buildinfo.Info
	auth     *authStore
	// workPreferencesSaved runs between an accepted save of Work's preferences
	// and its answer. Only tests set it.
	workPreferencesSaved func()
	// servicesSettingsMu serializes Services settings saves with scheduler
	// reconciliation so concurrent saves never reconcile out of commit order.
	servicesSettingsMu sync.Mutex
	// purgeExecTimeout overrides artifactsPurgeExecTimeout in tests only.
	purgeExecTimeout time.Duration
}
type healthResponse struct {
	Status string `json:"status"`
	buildinfo.Info
}

// historyResponse is the history envelope. Its entries are encoded one by
// one, so the response can be cut between two of them.
type historyResponse struct {
	HistorySchemaVersion string                            `json:"historySchemaVersion"`
	HostID               string                            `json:"hostId"`
	Mode                 string                            `json:"mode"`
	Available            bool                              `json:"available"`
	Reason               *collect.HistoryUnavailableReason `json:"reason"`
	LedgerID             *string                           `json:"ledgerId"`
	Sequence             uint64                            `json:"sequence"`
	RetainedFrom         *uint64                           `json:"retainedFrom"`
	Dropped              uint64                            `json:"dropped"`
	EntryCount           int                               `json:"entryCount"`
	Truncated            bool                              `json:"truncated"`
	Entries              []json.RawMessage                 `json:"entries"`
}

func New(config Config) (*Handler, error) {
	host, port, err := net.SplitHostPort(config.Authority)
	portNumber, portErr := strconv.Atoi(port)
	if err != nil || portErr != nil || portNumber < 1 || portNumber > 65535 || host != "127.0.0.1" || config.Store == nil || config.Token == "" || config.Assets == nil {
		return nil, errors.New("invalid API configuration")
	}
	if config.MaxResponseBytes <= 0 {
		config.MaxResponseBytes = MaxJSON
	}
	return &Handler{config: config, token: sha256.Sum256([]byte(config.Token)), rawToken: []byte(config.Token), build: buildinfo.Read(), auth: newPersistentAuthStore(nil, config.Sessions, config.Token, config.Authority)}, nil
}

type noStoreResponseWriter struct {
	http.ResponseWriter
}

func (w noStoreResponseWriter) WriteHeader(code int) {
	w.Header().Set("Cache-Control", "no-store")
	w.ResponseWriter.WriteHeader(code)
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' blob:; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	if r.Host != h.config.Authority {
		h.failure(w, http.StatusForbidden, "unexpected-host")
		return
	}
	isAPI := strings.HasPrefix(r.URL.Path, "/api/")
	isSelfAuthedAPI := r.URL.Path == authBootstrapAPIPath ||
		r.URL.Path == authClaimAPIPath ||
		r.URL.Path == authLogoutAPIPath ||
		r.URL.Path == authChallengeAPIPath ||
		r.URL.Path == authResumeAPIPath ||
		r.URL.Path == authRevokeAllAPIPath ||
		(r.URL.Path == setupRuntimePath && len(r.Header.Values(runtimeAuthHeader)) > 0)
	if isAPI && !isSelfAuthedAPI && !h.authorized(r) {
		h.unauthorized(w)
		return
	}
	if origins := r.Header.Values("Origin"); len(origins) > 0 && (len(origins) != 1 || origins[0] != "http://"+h.config.Authority) {
		h.failure(w, http.StatusForbidden, "unexpected-origin")
		return
	}
	if r.URL.Path == "/healthz" {
		if r.Method != http.MethodGet {
			h.methodNotAllowed(w, http.MethodGet)
			return
		}
		h.write(w, http.StatusOK, healthResponse{Status: "ok", Info: h.build})
		return
	}
	if r.URL.Path == authBootstrapWebPath {
		h.serveAuthBootstrap(w, r)
		return
	}
	if isAPI {
		h.serveAPI(w, r)
		return
	}
	// Only existing public files are served. No directory listing or API fallback.
	name := strings.TrimPrefix(r.URL.Path, "/")
	if name == "" {
		name = "index.html"
	}
	info, err := fs.Stat(h.config.Assets, name)
	if err != nil || info.IsDir() {
		h.failure(w, http.StatusNotFound, "route-not-found")
		return
	}
	if r.Method != http.MethodGet {
		h.methodNotAllowed(w, http.MethodGet)
		return
	}
	file, err := h.config.Assets.Open(name)
	if err != nil {
		h.failure(w, http.StatusNotFound, "route-not-found")
		return
	}
	defer file.Close()
	wrapped := noStoreResponseWriter{ResponseWriter: w}
	if seeker, ok := file.(io.ReadSeeker); ok {
		http.ServeContent(wrapped, r, info.Name(), info.ModTime(), seeker)
		return
	}
	data, err := io.ReadAll(file)
	if err != nil {
		h.failure(w, http.StatusNotFound, "route-not-found")
		return
	}
	http.ServeContent(wrapped, r, info.Name(), info.ModTime(), bytes.NewReader(data))
}

func (h *Handler) methodNotAllowed(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	h.failure(w, http.StatusMethodNotAllowed, "method-not-allowed")
}

// serveAPI dispatches authenticated /api/* requests. Unknown paths return 404
// regardless of method; known paths enforce their exact allowed methods.
func (h *Handler) serveAPI(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/v1/snapshot", "/api/v1/sources", "/api/v1/history", namesPath, artifactsPath, artifactsScanStatusPath, artifactsConfigPath, workPath, workPreferencesPath, servicesSettingsPath, setupRuntimePath, setupPath, workOrganizationPath:
		if r.Method != http.MethodGet {
			h.methodNotAllowed(w, http.MethodGet)
			return
		}
		if r.URL.Path != "/api/v1/history" && r.URL.Path != setupRuntimePath && (r.URL.RawQuery != "" || r.URL.ForceQuery) {
			h.failure(w, http.StatusBadRequest, errBadRequest.Error())
			return
		}
		switch r.URL.Path {
		case "/api/v1/snapshot":
			if raw, ok := h.config.Store.(rawSnapshotProvider); ok {
				data, err := raw.SnapshotJSON()
				if err != nil {
					h.failure(w, http.StatusServiceUnavailable, "response-limit")
					return
				}
				h.writeRaw(w, http.StatusOK, data)
			} else {
				h.write(w, http.StatusOK, h.config.Store.Snapshot())
			}
		case "/api/v1/sources":
			s := h.readOnlySnapshot()
			h.write(w, http.StatusOK, model.SourcesResponse{SchemaVersion: s.SchemaVersion, CollectorInstance: s.CollectorInstance, Generation: s.Generation, GeneratedAt: s.GeneratedAt, Mode: s.Mode, Sources: s.Sources})
		case "/api/v1/history":
			h.history(w, r)
		case namesPath:
			h.serveNames(w)
		case artifactsScanStatusPath:
			scan := artifacts.Scan{State: "idle"}
			if h.config.Artifacts != nil {
				scan = h.config.Artifacts.ScanStatus()
			}
			h.write(w, http.StatusOK, scan)
		case artifactsPath:
			h.serveArtifacts(w)
		case artifactsConfigPath:
			h.serveArtifactsConfig(w, r)
		case workPath:
			h.serveWork(w)
		case workPreferencesPath:
			h.serveWorkPreferences(w)
		case servicesSettingsPath:
			h.serveServicesSettings(w)
		case setupRuntimePath:
			h.serveSetupRuntime(w, r)
		case setupPath:
			h.serveSetup(w)
		case workOrganizationPath:
			h.serveOrganization(w)
		}
	case controlsPath:
		switch r.Method {
		case http.MethodGet:
			h.serveControls(w, r)
		case http.MethodPost:
			h.actControls(w, r)
		default:
			h.methodNotAllowed(w, http.MethodGet+", "+http.MethodPost)
		}
	case coversPath:
		switch r.Method {
		case http.MethodGet:
			h.serveCovers(w, r)
		case http.MethodPost:
			h.changeCovers(w, r)
		default:
			h.methodNotAllowed(w, http.MethodGet+", "+http.MethodPost)
		}
	case namesSavePath, namesRemovePath, namesReassociatePath:
		if r.Method != http.MethodPost {
			h.methodNotAllowed(w, http.MethodPost)
			return
		}
		h.editNames(w, r)
	case workPreferencesSavePath:
		if r.Method != http.MethodPost {
			h.methodNotAllowed(w, http.MethodPost)
			return
		}
		h.saveWorkPreferences(w, r)
	case servicesSettingsSavePath:
		if r.Method != http.MethodPost {
			h.methodNotAllowed(w, http.MethodPost)
			return
		}
		h.saveServicesSettings(w, r)
	case workRefreshPath:
		if r.Method != http.MethodPost {
			h.methodNotAllowed(w, http.MethodPost)
			return
		}
		h.refreshWork(w, r)
	case artifactsScanPath:
		if r.Method != http.MethodPost {
			h.methodNotAllowed(w, http.MethodPost)
			return
		}
		h.scanArtifacts(w, r)
	case artifactsDecidePath:
		if r.Method != http.MethodPost {
			h.methodNotAllowed(w, http.MethodPost)
			return
		}
		h.decideArtifacts(w, r)
	case authBootstrapAPIPath:
		if r.Method != http.MethodPost {
			h.methodNotAllowed(w, http.MethodPost)
			return
		}
		h.issueAuthBootstrap(w, r)
	case authClaimAPIPath:
		if r.Method != http.MethodPost {
			h.methodNotAllowed(w, http.MethodPost)
			return
		}
		h.claimAuthSession(w, r)
	case authLogoutAPIPath:
		if r.Method != http.MethodPost {
			h.methodNotAllowed(w, http.MethodPost)
			return
		}
		h.logoutAuth(w, r)
	case authChallengeAPIPath:
		if r.Method != http.MethodPost {
			h.methodNotAllowed(w, http.MethodPost)
			return
		}
		h.challengeAuthSession(w, r)
	case authResumeAPIPath:
		if r.Method != http.MethodPost {
			h.methodNotAllowed(w, http.MethodPost)
			return
		}
		h.resumeAuthSession(w, r)
	case authRevokeAllAPIPath:
		if r.Method != http.MethodPost {
			h.methodNotAllowed(w, http.MethodPost)
			return
		}
		h.revokeAllAuthSessions(w, r)
	case artifactsPurgePath:
		if r.Method != http.MethodPost {
			h.methodNotAllowed(w, http.MethodPost)
			return
		}
		h.purgeArtifacts(w, r)
	case artifactsConfigSavePath:
		if r.Method != http.MethodPost {
			h.methodNotAllowed(w, http.MethodPost)
			return
		}
		h.saveArtifactsConfig(w, r)
	default:
		if setupEdit(r.URL.Path) {
			if r.Method != http.MethodPost {
				h.methodNotAllowed(w, http.MethodPost)
				return
			}
			h.editSetup(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, artifactsPreviewPath) {
			bundleID, memberIndex, ok := parseArtifactPreviewPath(r.URL)
			if !ok {
				h.failure(w, http.StatusNotFound, "route-not-found")
				return
			}
			if r.Method != http.MethodGet {
				h.methodNotAllowed(w, http.MethodGet)
				return
			}
			h.serveArtifactPreview(w, r, bundleID, memberIndex)
			return
		}
		if strings.HasPrefix(r.URL.Path, artifactsBundlesPath) {
			bundleID, ok := parseArtifactBundleMembersPath(r.URL)
			if !ok {
				h.failure(w, http.StatusNotFound, "route-not-found")
				return
			}
			if r.Method != http.MethodGet {
				h.methodNotAllowed(w, http.MethodGet)
				return
			}
			h.serveArtifactBundleMembers(w, r, bundleID)
			return
		}
		if strings.HasPrefix(r.URL.Path, workThumbnailsPath) {
			name := strings.TrimPrefix(r.URL.Path, workThumbnailsPath)
			if !work.ValidThumbnailName(name) {
				h.failure(w, http.StatusNotFound, "route-not-found")
				return
			}
			if r.Method != http.MethodGet {
				h.methodNotAllowed(w, http.MethodGet)
				return
			}
			h.serveWorkThumbnail(w, r)
			return
		}
		h.failure(w, http.StatusNotFound, "route-not-found")
	}
}

// readJSONPost enforces the shared boundary checks for every JSON POST route:
// same-origin Origin presence, bearer token before any body read, no query
// (including a bare '?'), application/json content type, bounded body size,
// and one strict JSON object.
func (h *Handler) readJSONPost(w http.ResponseWriter, r *http.Request, limit int64) (map[string]json.RawMessage, bool) {
	if len(r.Header.Values("Origin")) != 1 {
		h.failure(w, http.StatusForbidden, "origin-required")
		return nil, false
	}
	if !h.authorized(r) {
		h.unauthorized(w)
		return nil, false
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		h.failure(w, http.StatusBadRequest, errBadRequest.Error())
		return nil, false
	}
	if !jsonContent(r.Header.Values("Content-Type")) {
		h.failure(w, http.StatusUnsupportedMediaType, "unsupported-media-type")
		return nil, false
	}
	if r.ContentLength > limit {
		h.failure(w, http.StatusRequestEntityTooLarge, "body-limit")
		return nil, false
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		h.failure(w, http.StatusBadRequest, errBadRequest.Error())
		return nil, false
	}
	if int64(len(body)) > limit {
		h.failure(w, http.StatusRequestEntityTooLarge, "body-limit")
		return nil, false
	}
	members, err := names.StrictObject(body)
	if err != nil {
		h.failure(w, http.StatusBadRequest, errBadRequest.Error())
		return nil, false
	}
	return members, true
}

// readUnauthenticatedJSONObject enforces query, Content-Type, size, and strict
// JSON object checks for self-authenticating POST routes (HMAC bootstrap and
// one-time cookie session claim).
func (h *Handler) readUnauthenticatedJSONObject(w http.ResponseWriter, r *http.Request, limit int64) (map[string]json.RawMessage, bool) {
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		h.failure(w, http.StatusBadRequest, errBadRequest.Error())
		return nil, false
	}
	if !jsonContent(r.Header.Values("Content-Type")) {
		h.failure(w, http.StatusUnsupportedMediaType, "unsupported-media-type")
		return nil, false
	}
	if r.ContentLength > limit {
		h.failure(w, http.StatusRequestEntityTooLarge, "body-limit")
		return nil, false
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		h.failure(w, http.StatusBadRequest, errBadRequest.Error())
		return nil, false
	}
	if int64(len(body)) > limit {
		h.failure(w, http.StatusRequestEntityTooLarge, "body-limit")
		return nil, false
	}
	members, err := names.StrictObject(body)
	if err != nil {
		h.failure(w, http.StatusBadRequest, errBadRequest.Error())
		return nil, false
	}
	return members, true
}

// readEmptyJSONPost enforces readJSONPost and requires an empty JSON object {}.
func (h *Handler) readEmptyJSONPost(w http.ResponseWriter, r *http.Request, limit int64) bool {
	members, ok := h.readJSONPost(w, r, limit)
	if !ok {
		return false
	}
	if len(members) != 0 {
		h.failure(w, http.StatusBadRequest, errBadRequest.Error())
		return false
	}
	return true
}

// authorizedBearer reports whether the request carries the bearer token in
// exactly one Authorization header. The token is never read from a URL.
func (h *Handler) authorizedBearer(r *http.Request) bool {
	values := r.Header.Values("Authorization")
	provided := ""
	if len(values) == 1 && strings.HasPrefix(values[0], "Bearer ") && len(values[0]) <= 256 {
		provided = strings.TrimPrefix(values[0], "Bearer ")
	}
	digest := sha256.Sum256([]byte(provided))
	return subtle.ConstantTimeCompare(digest[:], h.token[:]) == 1
}

// authorized accepts either an explicit Bearer token (if Authorization is
// supplied, only that header is validated) or an active loopback session cookie
// minted through /auth/bootstrap.
func (h *Handler) authorized(r *http.Request) bool {
	if len(r.Header.Values("Authorization")) > 0 {
		return h.authorizedBearer(r)
	}
	return h.authorizedCookie(r)
}

func (h *Handler) unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	h.failure(w, http.StatusUnauthorized, "unauthorized")
}

// historyCursor reads ?after=<sequence>. No query is nil; a bare '?' or any
// parameter other than one decimal safe integer 'after' is malformed.
func historyCursor(raw string, forceQuery bool) (*uint64, bool) {
	if raw == "" {
		return nil, !forceQuery
	}
	query, err := url.ParseQuery(raw)
	if err != nil || len(query) != 1 {
		return nil, false
	}
	values, present := query["after"]
	if !present || len(values) != 1 || len(values[0]) > 16 {
		return nil, false
	}
	cursor, err := strconv.ParseUint(values[0], 10, 64)
	if err != nil || cursor > historyMaxCursor {
		return nil, false
	}
	return &cursor, true
}

func (h *Handler) readOnlySnapshot() model.Snapshot {
	if ro, ok := h.config.Store.(readOnlySnapshotProvider); ok {
		return ro.ReadOnlySnapshot()
	}
	return h.config.Store.Snapshot()
}

// history serves one page of the provider's in-memory view. It reads no file
// and logs nothing.
func (h *Handler) history(w http.ResponseWriter, r *http.Request) {
	after, valid := historyCursor(r.URL.RawQuery, r.URL.ForceQuery)
	if !valid {
		h.failure(w, http.StatusBadRequest, "bad-cursor")
		return
	}
	var page collect.HistoryPage
	if h.config.History != nil {
		page = h.config.History.History(after)
	} else {
		s := h.readOnlySnapshot()
		page = collect.HistoryPage{HostID: s.Host.ID, Mode: s.Mode, Reason: model.Pointer(collect.HistoryDisabled)}
	}
	body := historyResponse{HistorySchemaVersion: HistorySchemaVersion, HostID: page.HostID, Mode: page.Mode, Available: page.Available, Reason: page.Reason, LedgerID: page.LedgerID,
		Sequence: page.Sequence, RetainedFrom: page.RetainedFrom, Dropped: page.Dropped, EntryCount: page.EntryCount, Entries: []json.RawMessage{}}
	envelope, err := json.Marshal(body)
	if err != nil {
		h.failure(w, http.StatusInternalServerError, "encoding-failed")
		return
	}
	rows := page.Entries
	truncated := false
	if len(rows) > collect.HistoryPageLimit {
		rows, truncated = rows[:collect.HistoryPageLimit], true
	}
	// The size counts the newline that ends the body and the comma before
	// every entry but the first.
	size, limit := len(envelope)+1, min(HistoryResponseLimit, h.config.MaxResponseBytes)
	lines := make([][]byte, 0, len(rows))
	for i := range rows {
		line, err := json.Marshal(rows[i])
		if err != nil {
			h.failure(w, http.StatusInternalServerError, "encoding-failed")
			return
		}
		next := size + len(line)
		if i > 0 {
			next++
		}
		if next > limit {
			truncated = true
			break
		}
		size = next
		lines = append(lines, line)
	}
	prefix, ok := bytes.CutSuffix(envelope, historyEmptyTail)
	if !ok {
		body.Truncated = truncated
		for _, line := range lines {
			body.Entries = append(body.Entries, line)
		}
		h.write(w, http.StatusOK, body)
		return
	}
	out := make([]byte, 0, size)
	out = append(out, prefix...)
	if truncated {
		out = append(out, `,"truncated":true,"entries":[`...)
	} else {
		out = append(out, `,"truncated":false,"entries":[`...)
	}
	for i, line := range lines {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, line...)
	}
	out = append(out, `]}`...)
	h.writeRaw(w, http.StatusOK, out)
}

func (h *Handler) writeRaw(w http.ResponseWriter, code int, data []byte) {
	if len(data)+len(responseNewline) > h.config.MaxResponseBytes {
		h.failure(w, http.StatusServiceUnavailable, "response-limit")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	w.Write(data)
	w.Write(responseNewline)
}

func (h *Handler) write(w http.ResponseWriter, code int, value any) {
	data, err := json.Marshal(value)
	if err != nil {
		h.failure(w, http.StatusInternalServerError, "encoding-failed")
		return
	}
	h.writeRaw(w, code, data)
}
func (h *Handler) failure(w http.ResponseWriter, code int, reason string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	body := map[string]string{"error": reason}
	if reason == "unexpected-host" || reason == "unexpected-origin" {
		body["message"] = "Open the exact URL printed when AID started."
	}
	json.NewEncoder(w).Encode(body)
}
