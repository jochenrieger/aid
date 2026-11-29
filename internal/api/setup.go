package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"

	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/setupstore"
	"github.com/jochenrieger/aid/internal/workorg"
)

const (
	setupPath                     = "/api/v1/setup"
	setupRootValidatePath         = "/api/v1/setup/root/validate"
	setupRootRegisterPath         = "/api/v1/setup/root/register"
	setupRootAddPath              = "/api/v1/setup/root/add"
	setupRootRemovePath           = "/api/v1/setup/root/remove"
	setupDirectoryListPath        = "/api/v1/setup/directory/list"
	setupDirectoryResolvePath     = "/api/v1/setup/directory/resolve"
	setupDirectorySearchPath      = "/api/v1/setup/directory/search"
	setupFoldersAddPath           = "/api/v1/setup/folders/add"
	setupFoldersRemovePath        = "/api/v1/setup/folders/remove"
	setupCheckoutsRegisterPath    = "/api/v1/setup/checkouts/register"
	setupCheckoutsRegisterAllPath = "/api/v1/setup/checkouts/register-all"
	setupRecordsRegisterPath      = "/api/v1/setup/checkouts/register-records"
	setupReassociatePath          = "/api/v1/setup/checkouts/reassociate"
	setupMainPath                 = "/api/v1/setup/checkouts/main"
	setupRetirePath               = "/api/v1/setup/checkouts/retire"
	setupForgetPath               = "/api/v1/setup/checkouts/forget"
	setupWorkspaceSavePath        = "/api/v1/setup/workspace/save"
	setupProviderStagePath        = "/api/v1/setup/provider/stage"
	setupSourcePreviewPath        = "/api/v1/setup/source/preview"
	setupSourceApplyPath          = "/api/v1/setup/source/apply"
)

// SetupSchema names the setup envelope.
const SetupSchema = "aid.setup/1"

// Body limits of the setup routes: the small names-route limit unless the
// contract states another.
const (
	SetupBodyLimit         = NamesBodyLimit
	SetupRegisterBodyLimit = 16 << 10
	SetupRecordsBodyLimit  = 1 << 20
	// maxRegisterCandidates bounds one checkout registration.
	maxRegisterCandidates = 256
)

// setupRoutes are the POST-only setup operations with their body limits.
var setupRoutes = map[string]int64{
	setupRootValidatePath: SetupBodyLimit, setupRootRegisterPath: SetupBodyLimit,
	setupRootAddPath: SetupBodyLimit, setupRootRemovePath: SetupBodyLimit,
	setupDirectoryListPath: SetupBodyLimit, setupDirectoryResolvePath: SetupBodyLimit, setupDirectorySearchPath: SetupBodyLimit,
	setupFoldersAddPath: SetupBodyLimit, setupFoldersRemovePath: SetupBodyLimit,
	setupCheckoutsRegisterPath: SetupRegisterBodyLimit, setupCheckoutsRegisterAllPath: SetupBodyLimit, setupRecordsRegisterPath: SetupRecordsBodyLimit,
	setupMainPath: SetupBodyLimit, setupReassociatePath: SetupBodyLimit, setupRetirePath: SetupBodyLimit, setupForgetPath: SetupBodyLimit,
	setupWorkspaceSavePath: SetupBodyLimit, setupProviderStagePath: SetupBodyLimit,
	setupSourcePreviewPath: SetupSourcePreviewBodyLimit, setupSourceApplyPath: SetupSourceApplyBodyLimit,
	workOrganizationSavePath: WorkOrganizationBodyLimit, workOrganizationCreatePath: WorkOrganizationBodyLimit, workOrganizationMigratePath: WorkOrganizationBodyLimit,
}

// setupEdit reports a setup or organization path that takes POST alone.
func setupEdit(path string) bool {
	_, ok := setupRoutes[path]
	return ok
}

// Setup is what the setup and organization routes need: the two private
// stores. Every write of either runs under the setup store's shared
// mutation lock.
type Setup struct {
	Store              *setupstore.Store
	Organization       *workorg.Store
	OnWorkspaceChanged func(context.Context)
	// Admission and cancellation are separate from the store's mutation lock.
	sourceMu     sync.Mutex
	sourceClosed bool
	sourceCalls  map[*sourceCall]struct{}
	sourceWG     sync.WaitGroup
}

// setupErrorCodes is the closed set of codes the setup routes answer with
// besides the general ones of every route.
var setupErrorCodes = []string{"bad-request", "origin-required", "body-limit", "unsupported-media-type",
	setupstore.ErrConflict.Error(), setupstore.ErrRevisionLimit.Error(),
	setupstore.ErrUnavailable.Error(), setupstore.ErrWriteFailed.Error(), setupstore.ErrWriteUncertain.Error(), names.ErrResponseLimit.Error(),
	setupstore.ErrRootRefused.Error(), setupstore.ErrConfirmMismatch.Error(), setupstore.ErrRootExists.Error(), setupstore.ErrRootUnknown.Error(),
	setupstore.ErrRootChanged.Error(), setupstore.ErrCandidateUnknown.Error(), setupstore.ErrCursorUnknown.Error(), setupstore.ErrPathInvalid.Error(),
	setupstore.ErrCandidateRefused.Error(), setupstore.ErrBindingLimit.Error(), setupstore.ErrBindingUnknown.Error(), setupstore.ErrBindingRetired.Error(),
	setupstore.ErrBindingNotRetired.Error(), setupstore.ErrBindingReferenced.Error(), setupstore.ErrAlreadyBound.Error(), setupstore.ErrRecordAbsent.Error(),
	setupstore.ErrTitleInvalid.Error(), setupstore.ErrProviderInvalid.Error(), setupstore.ErrRootRequired.Error(), setupstore.ErrCatalogueRefused.Error(),
	setupstore.ErrRootLimit.Error(), setupstore.ErrRootOverlap.Error(), setupstore.ErrFolderExists.Error(), setupstore.ErrFolderUnknown.Error(), setupstore.ErrFolderLimit.Error(),
	setupstore.ErrSourceFields.Error(), setupstore.ErrSourceUnpatchable.Error(), setupstore.ErrSourceUnavailable.Error(), setupstore.ErrSourceUnsafe.Error(),
	setupstore.ErrSourceOwner.Error(), setupstore.ErrExternalOwner.Error(), setupstore.ErrPreviewDrift.Error(), setupstore.ErrPreviewExpired.Error(), setupstore.ErrPreviewCapacity.Error()}

type setupRoot struct {
	RootID   string `json:"rootId"`
	Path     string `json:"path"`
	Identity string `json:"identity"`
}

type setupExplicitFolder struct {
	RootID       string `json:"rootId"`
	RelativePath string `json:"relativePath"`
	Path         string `json:"path"`
}

type setupWorkspace struct {
	SuggestedRoots  []string              `json:"suggestedRoots,omitempty"`
	Title           *string               `json:"title"`
	Root            *setupRoot            `json:"root"`
	Roots           []setupRoot           `json:"roots,omitempty"`
	ExplicitFolders []setupExplicitFolder `json:"explicitFolders,omitempty"`
}

type setupDesired struct {
	ProducerID         *string `json:"producerId"`
	Mode               string  `json:"mode"`
	CatalogueDirectory *string `json:"catalogueDirectory"`
	RootID             *string `json:"rootId"`
}

type setupApplied struct {
	Mode               string  `json:"mode"`
	CatalogueDirectory *string `json:"catalogueDirectory"`
	WorkspaceRoot      *string `json:"workspaceRoot"`
}

type setupProvider struct {
	Desired *setupDesired `json:"desired"`
	Applied setupApplied  `json:"applied"`
	State   string        `json:"state"`
}

type setupBinding struct {
	Main      bool    `json:"main"`
	BindingID string  `json:"bindingId"`
	RecordKey string  `json:"recordKey"`
	ProjectID *string `json:"projectId"`
	Path      string  `json:"path"`
	State     string  `json:"state"`
	Reason    *string `json:"reason"`
}

type setupBody struct {
	Workspace setupWorkspace      `json:"workspace"`
	Provider  setupProvider       `json:"provider"`
	Bindings  []setupBinding      `json:"bindings"`
	Progress  setupstore.Progress `json:"progress"`
}

// setupResponse is the envelope of the read and of an accepted write.
// Unavailable: available false, a reason, revision 0 and no setup. Otherwise
// the setup as committed, revision 0 while nothing is saved. Raw directory
// evidence is never returned.
type setupResponse struct {
	Schema     string        `json:"schema"`
	Available  bool          `json:"available"`
	Persistent bool          `json:"persistent"`
	Reason     *names.Reason `json:"reason"`
	Revision   uint64        `json:"revision"`
	Setup      *setupBody    `json:"setup"`
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func setupEnvelope(store *setupstore.Store, view setupstore.View) setupResponse {
	out := setupResponse{Schema: SetupSchema, Available: view.Available, Persistent: view.Persistent, Reason: view.Reason, Revision: view.Revision}
	if view.Setup == nil {
		return out
	}
	setup := *view.Setup
	check := store.Check(view)
	running := store.Running()
	body := &setupBody{Workspace: setupWorkspace{Title: setup.Workspace.Title, SuggestedRoots: store.SuggestedRoots(setup.Workspace)}, Bindings: []setupBinding{}, Progress: setup.Progress,
		Provider: setupProvider{Applied: setupApplied{Mode: running.Mode, CatalogueDirectory: optional(running.CatalogueDirectory), WorkspaceRoot: optional(running.WorkspaceRoot)}, State: store.ProviderState(setup)}}
	if root := setup.Workspace.Root; root != nil {
		body.Workspace.Root = &setupRoot{RootID: root.RootID, Path: root.Path, Identity: check.Root}
	}
	if allRoots := setup.Workspace.AllRoots(); len(allRoots) > 0 {
		roots := make([]setupRoot, 0, len(allRoots))
		for _, rt := range allRoots {
			idState := check.Roots[rt.RootID]
			if idState == "" {
				idState = setupstore.IdentityUnchecked
			}
			roots = append(roots, setupRoot{RootID: rt.RootID, Path: rt.Path, Identity: idState})
		}
		body.Workspace.Roots = roots
	}
	if len(setup.ExplicitFolders) > 0 {
		folders := make([]setupExplicitFolder, 0, len(setup.ExplicitFolders))
		for _, f := range setup.ExplicitFolders {
			folders = append(folders, setupExplicitFolder{RootID: f.RootID, RelativePath: f.RelativePath, Path: f.Path})
		}
		body.Workspace.ExplicitFolders = folders
	}
	if p := setup.Provider; p != nil {
		body.Provider.Desired = &setupDesired{ProducerID: p.ProducerID, Mode: p.Mode, CatalogueDirectory: p.CatalogueDirectory, RootID: p.RootID}
	}
	for _, b := range setup.Bindings {
		state, ok := check.Bindings[b.BindingID]
		if !ok {
			state = setupstore.BindingState{State: setupstore.StateUnresolved, Reason: optional(setupstore.ReasonUnchecked)}
		}
		body.Bindings = append(body.Bindings, setupBinding{Main: b.Main && b.ProducerID == check.PresentationProducerID, BindingID: b.BindingID, RecordKey: b.RecordKey, ProjectID: b.ProjectID, Path: b.Path, State: state.State, Reason: state.Reason})
	}
	out.Setup = body
	return out
}

// setupStatus is the status of a refused setup operation.
func setupStatus(err error) int {
	switch {
	case errors.Is(err, errBadRequest):
		return http.StatusBadRequest
	case errors.Is(err, setupstore.ErrConflict), errors.Is(err, setupstore.ErrRevisionLimit),
		errors.Is(err, workorg.ErrConflict), errors.Is(err, workorg.ErrRevisionLimit), errors.Is(err, setupstore.ErrPreviewDrift):
		return http.StatusConflict
	case errors.Is(err, setupstore.ErrPreviewExpired):
		return http.StatusGone
	case errors.Is(err, setupstore.ErrUnavailable), errors.Is(err, setupstore.ErrWriteFailed), errors.Is(err, setupstore.ErrWriteUncertain),
		errors.Is(err, workorg.ErrUnavailable), errors.Is(err, workorg.ErrWriteFailed), errors.Is(err, workorg.ErrWriteUncertain),
		errors.Is(err, setupstore.ErrSourceUnavailable), errors.Is(err, setupstore.ErrPreviewCapacity):
		return http.StatusServiceUnavailable
	}
	return http.StatusUnprocessableEntity
}

// setupFailure answers a refusal; a refused path or candidate also names its
// reason. No request value is echoed.
func (h *Handler) setupFailure(w http.ResponseWriter, err error) {
	var refusal *setupstore.Refusal
	if errors.As(err, &refusal) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusUnprocessableEntity)
		json.NewEncoder(w).Encode(map[string]string{"error": refusal.Err.Error(), "reason": refusal.Reason})
		return
	}
	h.failure(w, setupStatus(err), err.Error())
}

// serveSetup answers a read from memory with a bounded, coalesced check of
// the registered directory identities.
func (h *Handler) serveSetup(w http.ResponseWriter) {
	service := h.config.Setup
	if service == nil || service.Store == nil {
		reason := names.ReasonDisabled
		h.write(w, http.StatusOK, setupResponse{Schema: SetupSchema, Reason: &reason})
		return
	}
	h.write(w, http.StatusOK, setupEnvelope(service.Store, service.Store.View()))
}

// requestID reads a member that must be an identifier of the prefix.
func requestID(raw json.RawMessage, prefix string) (string, bool) {
	value, ok := names.StrictString(raw)
	return value, ok && setupstore.ValidID(prefix, value)
}

// nullableRequestID reads an identifier of the prefix or null.
func nullableRequestID(raw json.RawMessage, prefix string) (*string, bool) {
	if string(bytes.TrimSpace(raw)) == "null" {
		return nil, true
	}
	value, ok := requestID(raw, prefix)
	return &value, ok
}

func nullableRequestString(raw json.RawMessage) (*string, bool) {
	if string(bytes.TrimSpace(raw)) == "null" {
		return nil, true
	}
	value, ok := names.StrictString(raw)
	return &value, ok
}

// stringList reads a JSON array of distinct strings, each accepted by valid,
// with between 1 and limit items.
func stringList(raw json.RawMessage, limit int, valid func(string) bool) ([]string, bool) {
	var rows []json.RawMessage
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '[' || json.Unmarshal(raw, &rows) != nil || len(rows) == 0 || len(rows) > limit {
		return nil, false
	}
	out, seen := make([]string, 0, len(rows)), map[string]bool{}
	for _, row := range rows {
		value, ok := names.StrictString(row)
		if !ok || !valid(value) || seen[value] {
			return nil, false
		}
		seen[value] = true
		out = append(out, value)
	}
	return out, true
}

// editSetup serves every POST of the setup and organization routes after the
// shared checks of readJSONPost.
func (h *Handler) editSetup(w http.ResponseWriter, r *http.Request) {
	members, ok := h.readJSONPost(w, r, setupRoutes[r.URL.Path])
	if !ok {
		return
	}
	service := h.config.Setup
	switch r.URL.Path {
	case workOrganizationSavePath, workOrganizationCreatePath, workOrganizationMigratePath:
		h.editOrganization(w, r.URL.Path, members)
		return
	}
	if service == nil || service.Store == nil {
		h.failure(w, http.StatusServiceUnavailable, setupstore.ErrUnavailable.Error())
		return
	}
	if r.URL.Path == setupSourcePreviewPath || r.URL.Path == setupSourceApplyPath {
		h.editSetupSource(w, r, service, members)
		return
	}
	answer, err := h.setupOperation(r.Context(), service, r.URL.Path, members)
	if err != nil {
		h.setupFailure(w, err)
		return
	}
	if answer == nil {
		h.failure(w, http.StatusBadRequest, errBadRequest.Error())
		return
	}
	h.write(w, http.StatusOK, answer)
}

type registrationSkip struct {
	CandidateID string `json:"candidateId"`
	Reason      string `json:"reason"`
}

type recordSkip struct {
	RecordKey string `json:"recordKey"`
	Reason    string `json:"reason"`
}

type setupRegistered struct {
	setupResponse
	Registered []string `json:"registered"`
	Skipped    any      `json:"skipped"`
}

type setupReassociated struct {
	setupResponse
	Previous setupstore.Previous `json:"previous"`
}

type rootVerdict struct {
	CanonicalPath *string `json:"canonicalPath"`
	Verdict       string  `json:"verdict"`
	Reason        *string `json:"reason,omitempty"`
}

// setupOperation decodes one operation's exact members and runs it. A nil
// answer without an error is a request outside its shape.
func (h *Handler) setupOperation(ctx context.Context, service *Setup, path string, m map[string]json.RawMessage) (any, error) {
	store := service.Store
	ifRevision, revisionOK := names.StrictRevision(m["ifRevision"])
	activateAndReply := func(view setupstore.View, err error) (any, error) {
		if err != nil {
			return nil, err
		}
		if service.OnWorkspaceChanged != nil {
			service.OnWorkspaceChanged(ctx)
			view = store.View()
		}
		return setupEnvelope(store, view), nil
	}
	switch path {
	case setupRootValidatePath:
		input, ok := names.StrictString(m["path"])
		if !names.HasMembers(m, "path") || !ok {
			return nil, nil
		}
		canonical, refusal := store.ValidateRoot(input)
		if refusal != "" {
			return rootVerdict{CanonicalPath: canonical, Verdict: "refused", Reason: &refusal}, nil
		}
		return rootVerdict{CanonicalPath: canonical, Verdict: "ok"}, nil
	case setupRootRegisterPath:
		input, inputOK := names.StrictString(m["path"])
		confirm, confirmOK := names.StrictString(m["confirmCanonicalPath"])
		replace, replaceOK := nullableRequestID(m["replaceRootId"], setupstore.PrefixRoot)
		if !names.HasMembers(m, "ifRevision", "path", "confirmCanonicalPath", "replaceRootId") || !revisionOK || !inputOK || !confirmOK || !replaceOK {
			return nil, nil
		}
		view, err := store.RegisterRoot(ifRevision, input, confirm, replace)
		return activateAndReply(view, err)
	case setupRootAddPath:
		input, inputOK := names.StrictString(m["path"])
		confirm, confirmOK := names.StrictString(m["confirmCanonicalPath"])
		if !names.HasMembers(m, "ifRevision", "path", "confirmCanonicalPath") || !revisionOK || !inputOK || !confirmOK {
			return nil, nil
		}
		view, _, err := store.AddRoot(ifRevision, input, confirm)
		return activateAndReply(view, err)
	case setupRootRemovePath:
		rootID, rootOK := requestID(m["rootId"], setupstore.PrefixRoot)
		if !names.HasMembers(m, "ifRevision", "rootId") || !revisionOK || !rootOK {
			return nil, nil
		}
		view, err := store.RemoveRoot(ifRevision, rootID)
		return activateAndReply(view, err)
	case setupDirectoryListPath:
		root, rootOK := requestID(m["rootId"], setupstore.PrefixRoot)
		parent, parentOK := nullableRequestID(m["parent"], setupstore.PrefixCandidate)
		cursor, cursorOK := nullableRequestString(m["cursor"])
		if !names.HasMembers(m, "rootId", "parent", "cursor") || !rootOK || !parentOK || !cursorOK {
			return nil, nil
		}
		listing, err := store.List(root, parent, cursor)
		if err != nil {
			return nil, err
		}
		return listing, nil
	case setupDirectoryResolvePath:
		root, rootOK := requestID(m["rootId"], setupstore.PrefixRoot)
		relative, relativeOK := names.StrictString(m["relativePath"])
		if !names.HasMembers(m, "rootId", "relativePath") || !rootOK || !relativeOK {
			return nil, nil
		}
		entry, err := store.Resolve(root, relative)
		if err != nil {
			return nil, err
		}
		return entry, nil
	case setupDirectorySearchPath:
		root, rootOK := requestID(m["rootId"], setupstore.PrefixRoot)
		query, queryOK := names.StrictString(m["query"])
		if !names.HasMembers(m, "rootId", "query") || !rootOK || !queryOK {
			return nil, nil
		}
		result, err := store.Search(ctx, root, query)
		if err != nil {
			return nil, err
		}
		return result, nil
	case setupFoldersAddPath:
		root, rootOK := requestID(m["rootId"], setupstore.PrefixRoot)
		relative, relativeOK := names.StrictString(m["relativePath"])
		if !names.HasMembers(m, "ifRevision", "rootId", "relativePath") || !revisionOK || !rootOK || !relativeOK {
			return nil, nil
		}
		view, _, err := store.AddExplicitFolder(ifRevision, root, relative)
		return activateAndReply(view, err)
	case setupFoldersRemovePath:
		root, rootOK := requestID(m["rootId"], setupstore.PrefixRoot)
		relative, relativeOK := names.StrictString(m["relativePath"])
		if !names.HasMembers(m, "ifRevision", "rootId", "relativePath") || !revisionOK || !rootOK || !relativeOK {
			return nil, nil
		}
		view, err := store.RemoveExplicitFolder(ifRevision, root, relative)
		return activateAndReply(view, err)
	case setupCheckoutsRegisterAllPath:
		if !names.HasMembers(m, "ifRevision") || !revisionOK {
			return nil, nil
		}
		result, err := store.RegisterAllDiscovered(ifRevision)
		if err != nil {
			return nil, err
		}
		skipped := make([]recordSkip, 0, len(result.Skipped))
		for _, skip := range result.Skipped {
			skipped = append(skipped, recordSkip{RecordKey: skip.ID, Reason: skip.Reason})
		}
		return setupRegistered{setupResponse: setupEnvelope(store, result.View), Registered: result.Registered, Skipped: skipped}, nil
	case setupCheckoutsRegisterPath:
		root, rootOK := requestID(m["rootId"], setupstore.PrefixRoot)
		ids, idsOK := stringList(m["candidateIds"], maxRegisterCandidates, func(id string) bool { return setupstore.ValidID(setupstore.PrefixCandidate, id) })
		if !names.HasMembers(m, "ifRevision", "rootId", "candidateIds") || !revisionOK || !rootOK || !idsOK {
			return nil, nil
		}
		result, err := store.RegisterCheckouts(ifRevision, root, ids)
		if err != nil {
			return nil, err
		}
		skipped := make([]registrationSkip, 0, len(result.Skipped))
		for _, skip := range result.Skipped {
			skipped = append(skipped, registrationSkip{CandidateID: skip.ID, Reason: skip.Reason})
		}
		return setupRegistered{setupResponse: setupEnvelope(store, result.View), Registered: result.Registered, Skipped: skipped}, nil
	case setupRecordsRegisterPath:
		root, rootOK := requestID(m["rootId"], setupstore.PrefixRoot)
		keys, keysOK := stringList(m["recordKeys"], setupstore.MaxBindings, func(key string) bool { return key != "" && len(key) <= 200 })
		if !names.HasMembers(m, "ifRevision", "rootId", "recordKeys") || !revisionOK || !rootOK || !keysOK {
			return nil, nil
		}
		result, err := store.RegisterRecords(ifRevision, root, keys)
		if err != nil {
			return nil, err
		}
		skipped := make([]recordSkip, 0, len(result.Skipped))
		for _, skip := range result.Skipped {
			skipped = append(skipped, recordSkip{RecordKey: skip.ID, Reason: skip.Reason})
		}
		return setupRegistered{setupResponse: setupEnvelope(store, result.View), Registered: result.Registered, Skipped: skipped}, nil
	case setupReassociatePath:
		binding, bindingOK := requestID(m["bindingId"], setupstore.PrefixBinding)
		root, rootOK := requestID(m["rootId"], setupstore.PrefixRoot)
		candidate, candidateOK := requestID(m["candidateId"], setupstore.PrefixCandidate)
		if !names.HasMembers(m, "ifRevision", "bindingId", "rootId", "candidateId") || !revisionOK || !bindingOK || !rootOK || !candidateOK {
			return nil, nil
		}
		view, previous, err := store.Reassociate(ifRevision, binding, root, candidate)
		if err != nil {
			return nil, err
		}
		return setupReassociated{setupResponse: setupEnvelope(store, view), Previous: previous}, nil
	case setupMainPath:
		binding, ok := requestID(m["bindingId"], setupstore.PrefixBinding)
		if !names.HasMembers(m, "ifRevision", "bindingId") || !revisionOK || !ok {
			return nil, nil
		}
		view, err := store.SelectMain(ifRevision, binding)
		return h.committedSetup(store, view, err)
	case setupRetirePath, setupForgetPath:
		binding, bindingOK := requestID(m["bindingId"], setupstore.PrefixBinding)
		if !names.HasMembers(m, "ifRevision", "bindingId") || !revisionOK || !bindingOK {
			return nil, nil
		}
		if path == setupRetirePath {
			view, err := store.Retire(ifRevision, binding)
			return h.committedSetup(store, view, err)
		}
		// Without a usable organization store, whether an entry names the
		// binding is not known: the binding stays.
		referenced := func(string) bool { return true }
		if service.Organization != nil {
			referenced = service.Organization.References
		}
		view, err := store.Forget(ifRevision, binding, referenced)
		return h.committedSetup(store, view, err)
	case setupWorkspaceSavePath:
		title, titleOK := nullableRequestString(m["title"])
		if !names.HasMembers(m, "ifRevision", "title") || !revisionOK || !titleOK {
			return nil, nil
		}
		view, err := store.SaveWorkspace(ifRevision, title)
		return h.committedSetup(store, view, err)
	case setupProviderStagePath:
		mode, modeOK := names.StrictString(m["mode"])
		directory, directoryOK := nullableRequestString(m["catalogueDirectory"])
		if !names.HasMembers(m, "ifRevision", "mode", "catalogueDirectory") || !revisionOK || !modeOK || !directoryOK {
			return nil, nil
		}
		view, err := store.StageProvider(ifRevision, mode, directory)
		return h.committedSetup(store, view, err)
	}
	return nil, nil
}

func (h *Handler) committedSetup(store *setupstore.Store, view setupstore.View, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	return setupEnvelope(store, view), nil
}
