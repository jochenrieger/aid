package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jochenrieger/aid/internal/artifacts"
	"github.com/jochenrieger/aid/internal/names"
)

const (
	artifactsPath                  = "/api/v1/artifacts"
	artifactsScanStatusPath        = "/api/v1/artifacts/scan-status"
	artifactsScanPath              = "/api/v1/artifacts/scan"
	artifactsDecidePath            = "/api/v1/artifacts/decide"
	artifactsPurgePath             = "/api/v1/artifacts/purge"
	artifactsConfigPath            = "/api/v1/artifacts/config"
	artifactsConfigSavePath        = "/api/v1/artifacts/config/save"
	artifactsPreviewPath           = "/api/v1/artifacts/preview/"
	artifactsBundlesPath           = "/api/v1/artifacts/bundles/"
	artifactsDecideSchema          = "aid.artifacts-decide/v1"
	artifactsPurgeSchema           = "aid.artifacts-purge/v1"
	artifactsBodyLimit             = 4 << 10
	artifactsDecideBodyLimit       = 64 << 10
	artifactsPurgeBodyLimit        = 64 << 10
	artifactsConfigBodyLimit       = 64 << 10
	artifactsMaxBatchItems         = 200
	artifactsMaxPurgeItems         = 100
	artifactsMaxReasonBytes        = 1024
	artifactsPurgeExecTimeout      = 35 * time.Second
	artifactsPurgeWriteTimeout     = 65 * time.Second
	artifactsPurgeMinResponseBytes = 1024
)

type ArtifactProvider interface {
	View() artifacts.Envelope
	ScanStatus() artifacts.Scan
	StartScan() (artifacts.Envelope, error)
	StartScanProject(project string) (artifacts.Envelope, error)
	Decide(ctx context.Context, items []artifacts.DecisionItem) (artifacts.Envelope, error)
	Purge(ctx context.Context, req artifacts.PurgeRequest) (artifacts.PurgeResult, error)
	Preview(ctx context.Context, bundleID string, memberIndex int, mode artifacts.PreviewMode) (artifacts.PreviewResult, error)
	BundleMembers(bundleID string, offset, limit int) (artifacts.BundleMembersResult, error)
	ReadConfig(ctx context.Context) artifacts.ConfigView
	SaveConfig(ctx context.Context, ifRevision string, cfg artifacts.ArtifactsConfig) (artifacts.ConfigView, error)
}

func (h *Handler) serveArtifacts(w http.ResponseWriter) {
	if h.config.Artifacts == nil {
		reason := "artifacts-unavailable"
		h.write(w, http.StatusOK, artifacts.Envelope{Schema: artifacts.Schema, Status: "unavailable", Reason: &reason, Scan: artifacts.Scan{State: "idle"}})
		return
	}
	h.write(w, http.StatusOK, h.config.Artifacts.View())
}

func (h *Handler) scanArtifacts(w http.ResponseWriter, r *http.Request) {
	members, ok := h.readJSONPost(w, r, artifactsBodyLimit)
	if !ok {
		return
	}
	project := ""
	switch len(members) {
	case 0:
	case 1:
		raw, exists := members["project"]
		if !exists {
			h.failure(w, http.StatusBadRequest, errBadRequest.Error())
			return
		}
		p, valid := names.StrictString(raw)
		if !valid || p == "" || len(p) > 4096 || strings.ContainsRune(p, 0) {
			h.failure(w, http.StatusBadRequest, errBadRequest.Error())
			return
		}
		project = p
	default:
		h.failure(w, http.StatusBadRequest, errBadRequest.Error())
		return
	}
	if h.config.Artifacts == nil {
		h.failure(w, http.StatusServiceUnavailable, "scan-unavailable")
		return
	}
	var envelope artifacts.Envelope
	var err error
	if project == "" {
		envelope, err = h.config.Artifacts.StartScan()
	} else {
		envelope, err = h.config.Artifacts.StartScanProject(project)
	}
	switch {
	case err == nil:
		h.write(w, http.StatusAccepted, envelope)
	case errors.Is(err, artifacts.ErrRunning):
		h.write(w, http.StatusConflict, envelope)
	case errors.Is(err, artifacts.ErrInvalidProject):
		h.failure(w, http.StatusUnprocessableEntity, "invalid-project")
	default:
		h.failure(w, http.StatusServiceUnavailable, "scan-unavailable")
	}
}

func parseArtifactPreviewPath(u *url.URL) (string, int, bool) {
	if u == nil || u.Path != u.EscapedPath() {
		return "", 0, false
	}
	rest, ok := strings.CutPrefix(u.Path, artifactsPreviewPath)
	if !ok {
		return "", 0, false
	}
	bundleID, indexStr, found := strings.Cut(rest, "/")
	if !found || strings.Contains(indexStr, "/") {
		return "", 0, false
	}
	if !artifacts.ValidBundleID(bundleID) {
		return "", 0, false
	}
	memberIndex, ok := parseMemberIndex(indexStr)
	if !ok {
		return "", 0, false
	}
	return bundleID, memberIndex, true
}

func parseMemberIndex(s string) (int, bool) {
	if s == "" || len(s) > 9 {
		return 0, false
	}
	if len(s) > 1 && s[0] == '0' {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func parsePreviewMode(raw string, forceQuery bool) (artifacts.PreviewMode, bool) {
	if raw == "" && !forceQuery {
		return "", false
	}
	switch raw {
	case "mode=thumb":
		return artifacts.PreviewModeThumb, true
	case "mode=image":
		return artifacts.PreviewModeImage, true
	case "mode=text":
		return artifacts.PreviewModeText, true
	default:
		return "", false
	}
}

func allowedPreviewImageType(contentType string) bool {
	switch contentType {
	case "image/png", "image/jpeg", "image/gif":
		return true
	default:
		return false
	}
}

func (h *Handler) serveArtifactPreview(w http.ResponseWriter, r *http.Request, bundleID string, memberIndex int) {
	mode, ok := parsePreviewMode(r.URL.RawQuery, r.URL.ForceQuery)
	if !ok {
		h.failure(w, http.StatusBadRequest, "invalid-query")
		return
	}
	if h.config.Artifacts == nil {
		h.failure(w, http.StatusNotFound, "preview-not-found")
		return
	}
	res, err := h.config.Artifacts.Preview(r.Context(), bundleID, memberIndex, mode)
	if err != nil {
		switch {
		case errors.Is(err, artifacts.ErrPreviewChanged):
			h.failure(w, http.StatusConflict, "preview-changed")
		case errors.Is(err, artifacts.ErrPreviewTooLarge):
			h.failure(w, http.StatusRequestEntityTooLarge, "preview-too-large")
		case errors.Is(err, artifacts.ErrPreviewBinary):
			h.failure(w, http.StatusUnsupportedMediaType, "preview-binary")
		case errors.Is(err, artifacts.ErrPreviewUnsupported):
			h.failure(w, http.StatusUnsupportedMediaType, "preview-unsupported")
		default:
			h.failure(w, http.StatusNotFound, "preview-not-found")
		}
		return
	}
	if mode == artifacts.PreviewModeText {
		if res.Text == nil {
			h.failure(w, http.StatusNotFound, "preview-not-found")
			return
		}
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		h.write(w, http.StatusOK, res.Text)
		return
	}
	if len(res.Data) == 0 || len(res.Data) > artifacts.PreviewImageOutputLimit || !allowedPreviewImageType(res.ContentType) {
		h.failure(w, http.StatusNotFound, "preview-not-found")
		return
	}
	w.Header().Set("Content-Type", res.ContentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(res.Data)))
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(http.StatusOK)
	w.Write(res.Data)
}

func strictBoundedInt(raw json.RawMessage, minVal, maxVal int) (int, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] == '-' || trimmed[0] == '+' {
		return 0, false
	}
	for _, b := range trimmed {
		if b < '0' || b > '9' {
			return 0, false
		}
	}
	if len(trimmed) > 1 && trimmed[0] == '0' {
		return 0, false
	}
	v, err := strconv.Atoi(string(trimmed))
	if err != nil || v < minVal || v > maxVal {
		return 0, false
	}
	return v, true
}

func decodeStrictArray(raw json.RawMessage) ([]json.RawMessage, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, false
	}
	d := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := d.Token()
	if err != nil || tok != json.Delim('[') {
		return nil, false
	}
	var items []json.RawMessage
	for d.More() {
		var elem json.RawMessage
		if err := d.Decode(&elem); err != nil {
			return nil, false
		}
		items = append(items, elem)
	}
	tok, err = d.Token()
	if err != nil || tok != json.Delim(']') {
		return nil, false
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, false
	}
	return items, true
}

func (h *Handler) decideArtifacts(w http.ResponseWriter, r *http.Request) {
	members, ok := h.readJSONPost(w, r, artifactsDecideBodyLimit)
	if !ok {
		return
	}
	for key := range members {
		if key != "decisions" && key != "schema" {
			h.failure(w, http.StatusBadRequest, errBadRequest.Error())
			return
		}
	}
	if rawSchema, hasSchema := members["schema"]; hasSchema {
		s, valid := names.StrictString(rawSchema)
		if !valid || s != artifactsDecideSchema {
			h.failure(w, http.StatusBadRequest, errBadRequest.Error())
			return
		}
	}
	rawDecisions, hasDecisions := members["decisions"]
	if !hasDecisions {
		h.failure(w, http.StatusBadRequest, errBadRequest.Error())
		return
	}
	rawItems, validArr := decodeStrictArray(rawDecisions)
	if !validArr || len(rawItems) == 0 || len(rawItems) > artifactsMaxBatchItems {
		h.failure(w, http.StatusBadRequest, errBadRequest.Error())
		return
	}
	seenIDs := make(map[string]bool, len(rawItems))
	items := make([]artifacts.DecisionItem, 0, len(rawItems))
	for _, rawItem := range rawItems {
		fields, err := names.StrictObject(rawItem)
		if err != nil {
			h.failure(w, http.StatusBadRequest, errBadRequest.Error())
			return
		}
		for key := range fields {
			switch key {
			case "id", "digest", "choice", "ttlDays", "revisitDays", "reason", "undoOf":
			default:
				h.failure(w, http.StatusBadRequest, errBadRequest.Error())
				return
			}
		}
		id, idOK := names.StrictString(fields["id"])
		digest, digestOK := names.StrictString(fields["digest"])
		choice, choiceOK := names.StrictString(fields["choice"])
		if !idOK || !digestOK || !choiceOK || id == "" || len(id) > 128 || digest == "" || len(digest) > 128 {
			h.failure(w, http.StatusBadRequest, errBadRequest.Error())
			return
		}
		switch choice {
		case "ephemeral", "task", "keep", "preserve", "defer", "undo":
		default:
			h.failure(w, http.StatusBadRequest, errBadRequest.Error())
			return
		}
		if seenIDs[id] {
			h.failure(w, http.StatusBadRequest, "duplicate-bundle-id")
			return
		}
		seenIDs[id] = true
		item := artifacts.DecisionItem{ID: id, Digest: digest, Choice: choice}
		rawUndoOf, hasUndoOf := fields["undoOf"]
		if hasUndoOf != (choice == "undo") {
			h.failure(w, http.StatusBadRequest, errBadRequest.Error())
			return
		}
		if hasUndoOf {
			undoOf, ok := names.StrictString(rawUndoOf)
			if !ok || undoOf == "" || len(undoOf) > 128 || !utf8.ValidString(undoOf) || strings.ContainsRune(undoOf, 0) {
				h.failure(w, http.StatusBadRequest, errBadRequest.Error())
				return
			}
			if _, hasReason := fields["reason"]; hasReason {
				h.failure(w, http.StatusBadRequest, errBadRequest.Error())
				return
			}
			item.UndoOf = undoOf
		}
		if rawTTL, hasTTL := fields["ttlDays"]; hasTTL {
			days, ok := strictBoundedInt(rawTTL, 1, 365)
			if !ok || choice != "task" {
				h.failure(w, http.StatusBadRequest, errBadRequest.Error())
				return
			}
			item.TTLDays = &days
		}
		if rawRevisit, hasRevisit := fields["revisitDays"]; hasRevisit {
			days, ok := strictBoundedInt(rawRevisit, 1, 365)
			if !ok || choice != "defer" {
				h.failure(w, http.StatusBadRequest, errBadRequest.Error())
				return
			}
			item.RevisitDays = &days
		}
		if rawReason, hasReason := fields["reason"]; hasReason {
			reason, ok := names.StrictString(rawReason)
			if !ok || !utf8.ValidString(reason) || len(reason) > artifactsMaxReasonBytes || strings.ContainsRune(reason, 0) {
				h.failure(w, http.StatusBadRequest, errBadRequest.Error())
				return
			}
			item.Reason = reason
		}
		items = append(items, item)
	}
	if h.config.Artifacts == nil {
		h.failure(w, http.StatusServiceUnavailable, "decisions-unavailable")
		return
	}
	envelope, err := h.config.Artifacts.Decide(r.Context(), items)
	switch {
	case err == nil:
		h.write(w, http.StatusOK, envelope)
	case errors.Is(err, artifacts.ErrBundleNotFound):
		h.failure(w, http.StatusNotFound, "bundle-not-found")
	case errors.Is(err, artifacts.ErrDigestMismatch):
		h.failure(w, http.StatusConflict, "digest-mismatch")
	case errors.Is(err, artifacts.ErrScanRunning):
		h.failure(w, http.StatusConflict, "scan-running")
	case errors.Is(err, artifacts.ErrStateLocked):
		h.failure(w, http.StatusConflict, "state-locked")
	case errors.Is(err, artifacts.ErrDecisionNotAllowed):
		h.failure(w, http.StatusUnprocessableEntity, "decision-not-allowed")
	case errors.Is(err, artifacts.ErrInvalidDecision):
		h.failure(w, http.StatusBadRequest, errBadRequest.Error())
	case errors.Is(err, artifacts.ErrUndoUnavailable):
		h.failure(w, http.StatusConflict, "undo-unavailable")
	case errors.Is(err, artifacts.ErrDecisionsPartiallyPublished):
		h.failure(w, http.StatusServiceUnavailable, "decisions-partially-published")
	default:
		h.failure(w, http.StatusServiceUnavailable, "decisions-unavailable")
	}
}

func strictBool(raw json.RawMessage) (bool, bool) {
	trimmed := bytes.TrimSpace(raw)
	if bytes.Equal(trimmed, []byte("true")) {
		return true, true
	}
	if bytes.Equal(trimmed, []byte("false")) {
		return false, true
	}
	return false, false
}

func parseArtifactBundleMembersPath(u *url.URL) (string, bool) {
	if u == nil || u.Path != u.EscapedPath() {
		return "", false
	}
	rest, ok := strings.CutPrefix(u.Path, artifactsBundlesPath)
	if !ok {
		return "", false
	}
	bundleID, suffix, found := strings.Cut(rest, "/")
	if !found || suffix != "members" {
		return "", false
	}
	if !artifacts.ValidBundleID(bundleID) {
		return "", false
	}
	return bundleID, true
}

func parseBundleMembersQuery(u *url.URL) (int, int, bool) {
	offset := 0
	limit := artifacts.BundleMembersDefaultLimit
	if u == nil {
		return 0, 0, false
	}
	if u.ForceQuery && u.RawQuery == "" {
		return 0, 0, false
	}
	if u.RawQuery == "" {
		return offset, limit, true
	}
	seenOffset := false
	seenLimit := false
	for _, part := range strings.Split(u.RawQuery, "&") {
		if part == "" {
			return 0, 0, false
		}
		k, v, ok := strings.Cut(part, "=")
		if !ok || v == "" {
			return 0, 0, false
		}
		switch k {
		case "offset":
			if seenOffset {
				return 0, 0, false
			}
			n, valid := parseMemberIndex(v)
			if !valid || n < 0 || n > 10_000_000 {
				return 0, 0, false
			}
			offset = n
			seenOffset = true
		case "limit":
			if seenLimit {
				return 0, 0, false
			}
			n, valid := parseMemberIndex(v)
			if !valid || n < 1 || n > artifacts.BundleMembersMaxLimit {
				return 0, 0, false
			}
			limit = n
			seenLimit = true
		default:
			return 0, 0, false
		}
	}
	return offset, limit, true
}

func (h *Handler) serveArtifactBundleMembers(w http.ResponseWriter, r *http.Request, bundleID string) {
	offset, limit, ok := parseBundleMembersQuery(r.URL)
	if !ok {
		h.failure(w, http.StatusBadRequest, errBadRequest.Error())
		return
	}
	if h.config.Artifacts == nil {
		h.failure(w, http.StatusServiceUnavailable, "artifacts-unavailable")
		return
	}
	res, err := h.config.Artifacts.BundleMembers(bundleID, offset, limit)
	if err != nil {
		if errors.Is(err, artifacts.ErrBundleNotFound) {
			h.failure(w, http.StatusNotFound, "bundle-not-found")
			return
		}
		if errors.Is(err, artifacts.ErrResponseLimit) {
			h.failure(w, http.StatusServiceUnavailable, "response-limit")
			return
		}
		h.failure(w, http.StatusServiceUnavailable, "artifacts-unavailable")
		return
	}
	h.write(w, http.StatusOK, res)
}

func (h *Handler) purgeArtifacts(w http.ResponseWriter, r *http.Request) {
	members, ok := h.readJSONPost(w, r, artifactsPurgeBodyLimit)
	if !ok {
		return
	}
	// Extend the response write deadline to 65s while giving the purge executor
	// a 35s execution cutoff plus one shared 20s post-move budget (55s total),
	// leaving 10s full margin for response writing.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(artifactsPurgeWriteTimeout))
	for key := range members {
		switch key {
		case "schema", "targets", "confirm", "overrideCooldown", "cooldownChallenge":
		default:
			h.failure(w, http.StatusBadRequest, errBadRequest.Error())
			return
		}
	}
	if rawSchema, hasSchema := members["schema"]; hasSchema {
		s, valid := names.StrictString(rawSchema)
		if !valid || s != artifactsPurgeSchema {
			h.failure(w, http.StatusBadRequest, errBadRequest.Error())
			return
		}
	}
	rawConfirm, hasConfirm := members["confirm"]
	confirmVal, validConfirm := strictBool(rawConfirm)
	if !hasConfirm || !validConfirm || !confirmVal {
		h.failure(w, http.StatusBadRequest, errBadRequest.Error())
		return
	}
	overrideCooldown := false
	if rawOverride, hasOverride := members["overrideCooldown"]; hasOverride {
		v, valid := strictBool(rawOverride)
		if !valid {
			h.failure(w, http.StatusBadRequest, errBadRequest.Error())
			return
		}
		overrideCooldown = v
	}
	cooldownChallenge := ""
	if rawChallenge, hasChallenge := members["cooldownChallenge"]; hasChallenge {
		v, valid := names.StrictString(rawChallenge)
		if !valid || v == "" || len(v) > 128 {
			h.failure(w, http.StatusBadRequest, errBadRequest.Error())
			return
		}
		cooldownChallenge = v
	}
	if overrideCooldown && cooldownChallenge == "" {
		h.failure(w, http.StatusBadRequest, artifacts.ErrCooldownChallengeInvalid.Error())
		return
	}
	if !overrideCooldown && cooldownChallenge != "" {
		h.failure(w, http.StatusBadRequest, errBadRequest.Error())
		return
	}
	rawTargets, hasTargets := members["targets"]
	if !hasTargets {
		h.failure(w, http.StatusBadRequest, errBadRequest.Error())
		return
	}
	rawItems, validArr := decodeStrictArray(rawTargets)
	if !validArr || len(rawItems) == 0 || len(rawItems) > artifactsMaxPurgeItems {
		h.failure(w, http.StatusBadRequest, errBadRequest.Error())
		return
	}
	seenIDs := make(map[string]bool, len(rawItems))
	targets := make([]artifacts.PurgeTarget, 0, len(rawItems))
	for _, rawItem := range rawItems {
		fields, err := names.StrictObject(rawItem)
		if err != nil {
			h.failure(w, http.StatusBadRequest, errBadRequest.Error())
			return
		}
		for key := range fields {
			if key != "id" && key != "digest" {
				h.failure(w, http.StatusBadRequest, errBadRequest.Error())
				return
			}
		}
		id, idOK := names.StrictString(fields["id"])
		digest, digestOK := names.StrictString(fields["digest"])
		if !idOK || !digestOK || id == "" || len(id) > 128 || digest == "" || len(digest) > 128 {
			h.failure(w, http.StatusBadRequest, errBadRequest.Error())
			return
		}
		if seenIDs[id] {
			h.failure(w, http.StatusBadRequest, "duplicate-bundle-id")
			return
		}
		seenIDs[id] = true
		targets = append(targets, artifacts.PurgeTarget{ID: id, Digest: digest})
	}
	if h.config.Artifacts == nil {
		h.failure(w, http.StatusServiceUnavailable, "purge-unavailable")
		return
	}
	// Refuse before moving any files if MaxResponseBytes is too small to
	// serialize even a minimal purge receipt or batchId error payload.
	limit := h.config.MaxResponseBytes
	if limit <= 0 {
		limit = artifacts.ResponseLimit
	}
	if limit < artifactsPurgeMinResponseBytes {
		h.failure(w, http.StatusServiceUnavailable, "response-limit")
		return
	}
	execTimeout := h.purgeExecTimeout
	if execTimeout <= 0 {
		execTimeout = artifactsPurgeExecTimeout
	}
	execCtx, cancelExec := context.WithTimeout(r.Context(), execTimeout)
	defer cancelExec()
	res, err := h.config.Artifacts.Purge(execCtx, artifacts.PurgeRequest{
		Targets:           targets,
		Confirm:           true,
		OverrideCooldown:  overrideCooldown,
		CooldownChallenge: cooldownChallenge,
	})
	switch {
	case err == nil:
		h.writePurgeSuccess(w, res)
	case errors.Is(err, artifacts.ErrScanRunning):
		h.failure(w, http.StatusConflict, "scan-running")
	case errors.Is(err, artifacts.ErrStateLocked):
		h.failure(w, http.StatusConflict, "state-locked")
	case errors.Is(err, artifacts.ErrCooldownChallengeInvalid):
		h.failure(w, http.StatusBadRequest, artifacts.ErrCooldownChallengeInvalid.Error())
	case errors.Is(err, artifacts.ErrInvalidPurgeRequest):
		h.failure(w, http.StatusBadRequest, errBadRequest.Error())
	case errors.Is(err, artifacts.ErrDecisionsPartiallyPublished):
		if res.BatchID != "" || len(res.Results) > 0 {
			h.writePurgePartial(w, res)
			return
		}
		h.failure(w, http.StatusServiceUnavailable, "decisions-partially-published")
	default:
		h.failure(w, http.StatusServiceUnavailable, "purge-unavailable")
	}
}

func compactPurgeOutcomes(results []artifacts.PurgeBundleOutcome, dropDestinations bool) []artifacts.PurgeBundleOutcome {
	compact := make([]artifacts.PurgeBundleOutcome, 0, len(results))
	for _, r := range results {
		c := artifacts.PurgeBundleOutcome{
			ID:                  r.ID,
			Path:                r.Path,
			Digest:              r.Digest,
			Files:               r.Files,
			Bytes:               r.Bytes,
			MovedFiles:          r.MovedFiles,
			MovedBytes:          r.MovedBytes,
			Outcome:             r.Outcome,
			ErrorCode:           r.ErrorCode,
			Message:             r.Message,
			AnomalyDestinations: r.AnomalyDestinations,
		}
		if !dropDestinations {
			c.Destinations = r.Destinations
		}
		if dropDestinations && len(c.Message) > 256 {
			c.Message = c.Message[:256]
		}
		compact = append(compact, c)
	}
	return compact
}

func isAnomalyOutcome(r artifacts.PurgeBundleOutcome) bool {
	return r.ErrorCode == "post-move-identity-mismatch" || len(r.AnomalyDestinations) > 0
}

func truncateString(s string, max int) string {
	if len(s) <= max {
		return s
	}
	if max <= 0 {
		return ""
	}
	// Step back to a valid UTF-8 rune boundary.
	for max > 0 && (s[max]&0xc0) == 0x80 {
		max--
	}
	return s[:max]
}

// fitPurgeResultsTier3 guarantees a payload strictly <= limit when even Tier-2
// compact outcomes exceed MaxResponseBytes. It drops non-anomaly rows first so
// batchId, summary counters, and ALL anomaly outcomes with exact
// anomalyDestinations are preserved. If anomalies exist and even 1 minimal
// anomaly row cannot fit in limit, it returns (nil, false) and NEVER silently
// degrades to results: [].
func fitPurgeResultsTier3(build func([]artifacts.PurgeBundleOutcome) ([]byte, error), results []artifacts.PurgeBundleOutcome, limit int) ([]byte, bool) {
	anomalies := make([]artifacts.PurgeBundleOutcome, 0)
	for _, r := range results {
		if !isAnomalyOutcome(r) {
			continue
		}
		anomalies = append(anomalies, artifacts.PurgeBundleOutcome{
			ID:                  r.ID,
			Path:                r.Path,
			Digest:              r.Digest,
			Files:               r.Files,
			Bytes:               r.Bytes,
			MovedFiles:          r.MovedFiles,
			MovedBytes:          r.MovedBytes,
			Outcome:             r.Outcome,
			ErrorCode:           r.ErrorCode,
			Message:             truncateString(r.Message, 128),
			AnomalyDestinations: r.AnomalyDestinations,
		})
	}
	if len(anomalies) > 0 {
		// Tier 3a: anomaly-only outcomes with full paths and all exact anomalyDestinations.
		if data, err := build(anomalies); err == nil && len(data)+len(responseNewline) <= limit {
			return data, true
		}
		// Tier 3b: minimal OpenAPI-required fields plus movedFiles/movedBytes
		// and exact anomalyDestinations (empty path/digest/message) reserving
		// maximum room for exact anomalyDestinations while preserving partial
		// moved counts.
		minimal := make([]artifacts.PurgeBundleOutcome, len(anomalies))
		for i, a := range anomalies {
			minimal[i] = artifacts.PurgeBundleOutcome{
				ID:                  a.ID,
				Path:                "",
				Digest:              "",
				Files:               a.Files,
				Bytes:               a.Bytes,
				MovedFiles:          a.MovedFiles,
				MovedBytes:          a.MovedBytes,
				Outcome:             a.Outcome,
				ErrorCode:           a.ErrorCode,
				AnomalyDestinations: a.AnomalyDestinations,
			}
		}
		if data, err := build(minimal); err == nil && len(data)+len(responseNewline) <= limit {
			return data, true
		}
		// Tier 3c: retain as many minimal anomaly rows and exact anomalyDestinations
		// as fit <= limit, NEVER silently dropping all anomalies into results: [].
		fitted := make([]artifacts.PurgeBundleOutcome, 0, len(minimal))
		for _, a := range minimal {
			cand := append(fitted, a)
			if data, err := build(cand); err == nil && len(data)+len(responseNewline) <= limit {
				fitted = cand
				continue
			}
			rowCopy := a
			rowCopy.AnomalyDestinations = nil
			for _, dest := range a.AnomalyDestinations {
				nextDests := append(rowCopy.AnomalyDestinations, dest)
				rowTry := rowCopy
				rowTry.AnomalyDestinations = nextDests
				if data, err := build(append(fitted, rowTry)); err == nil && len(data)+len(responseNewline) <= limit {
					rowCopy.AnomalyDestinations = nextDests
				} else {
					break
				}
			}
			if len(rowCopy.AnomalyDestinations) > 0 {
				fitted = append(fitted, rowCopy)
			}
			break
		}
		if len(fitted) > 0 {
			if data, err := build(fitted); err == nil && len(data)+len(responseNewline) <= limit {
				return data, true
			}
		}
		// Anomalies exist but even 1 minimal anomaly row could not fit in limit:
		// refuse to silently omit anomalies into results: []!
		return nil, false
	}
	// No anomalies exist: include as many minimal non-anomaly rows as fit <= limit,
	// down to [] while preserving batchId and summary counters.
	compact := compactPurgeOutcomes(results, true)
	fitted := make([]artifacts.PurgeBundleOutcome, 0, len(compact))
	for _, r := range compact {
		r.Path = truncateString(r.Path, 128)
		r.Message = ""
		cand := append(fitted, r)
		if data, err := build(cand); err == nil && len(data)+len(responseNewline) <= limit {
			fitted = cand
		} else {
			break
		}
	}
	if data, err := build(fitted); err == nil && len(data)+len(responseNewline) <= limit {
		return data, true
	}
	if data, err := build([]artifacts.PurgeBundleOutcome{}); err == nil && len(data)+len(responseNewline) <= limit {
		return data, true
	}
	return nil, false
}

func setPurgeBatchHeader(w http.ResponseWriter, batchID string) {
	if batchID != "" {
		w.Header().Set("X-AID-Purge-Batch-ID", batchID)
	}
}

func hasAnyAnomalyOutcome(results []artifacts.PurgeBundleOutcome) bool {
	for _, r := range results {
		if isAnomalyOutcome(r) {
			return true
		}
	}
	return false
}

// writePurgeReceiptLimitError emits an explicit 503 error carrying batchId (in
// both JSON body and X-AID-Purge-Batch-ID header) and hasAnomalies when even a
// minimal receipt cannot fit within MaxResponseBytes, rather than silently
// omitting anomalies into results: [] or dropping batchId.
func (h *Handler) writePurgeReceiptLimitError(w http.ResponseWriter, batchID string, hasAnomalies bool, limit int) {
	setPurgeBatchHeader(w, batchID)
	msg := "Purge completed, but the receipt exceeded response limit; inspect purge-log.jsonl and refresh."
	if hasAnomalies {
		msg = "Purge receipt with identity anomalies exceeded response limit; inspect purge-log.jsonl and macOS Trash."
	}
	full := map[string]any{
		"error":        "purge-receipt-exceeded-response-limit",
		"batchId":      batchID,
		"hasAnomalies": hasAnomalies,
		"message":      msg,
	}
	if data, err := json.Marshal(full); err == nil && len(data)+len(responseNewline) <= limit {
		h.writeRaw(w, http.StatusServiceUnavailable, data)
		return
	}
	slim := map[string]any{
		"error":        "purge-receipt-exceeded-response-limit",
		"batchId":      batchID,
		"hasAnomalies": hasAnomalies,
	}
	if data, err := json.Marshal(slim); err == nil && len(data)+len(responseNewline) <= limit {
		h.writeRaw(w, http.StatusServiceUnavailable, data)
		return
	}
	h.failure(w, http.StatusServiceUnavailable, "purge-receipt-exceeded-response-limit")
}

func (h *Handler) writePurgeSuccess(w http.ResponseWriter, res artifacts.PurgeResult) {
	setPurgeBatchHeader(w, res.BatchID)
	limit := h.config.MaxResponseBytes
	if limit <= 0 {
		limit = artifacts.ResponseLimit
	}
	data, err := json.Marshal(res)
	if err != nil {
		h.failure(w, http.StatusInternalServerError, "encoding-failed")
		return
	}
	if len(data)+len(responseNewline) <= limit {
		h.writeRaw(w, http.StatusOK, data)
		return
	}
	// Step 1: Omit oversized per-member arrays while preserving batchId, summary
	// counters, per-bundle outcomes, and ALL anomalyDestinations.
	compact := res
	compact.Results = compactPurgeOutcomes(res.Results, false)
	if data, err = json.Marshal(compact); err == nil && len(data)+len(responseNewline) <= limit {
		h.writeRaw(w, http.StatusOK, data)
		return
	}
	// Step 2: Also drop non-anomaly destinations and compact envelope to
	// unavailable/inventory-response-limit if the refreshed inventory itself
	// pushes the receipt past ResponseLimit.
	compact.Results = compactPurgeOutcomes(res.Results, true)
	if data, err = json.Marshal(compact); err == nil && len(data)+len(responseNewline) <= limit {
		h.writeRaw(w, http.StatusOK, data)
		return
	}
	reason := "inventory-response-limit"
	compact.Envelope = artifacts.Envelope{
		Schema:  artifacts.Schema,
		Status:  "unavailable",
		Reason:  &reason,
		CanScan: res.Envelope.CanScan,
		Scan:    res.Envelope.Scan,
	}
	if data, err = json.Marshal(compact); err == nil && len(data)+len(responseNewline) <= limit {
		h.writeRaw(w, http.StatusOK, data)
		return
	}
	// Step 3: Guaranteed-bounded tier preserving batchId, summary counters,
	// and exact anomalyDestinations strictly <= limit (or explicit error if
	// even 1 minimal anomaly row cannot fit).
	buildCompact := func(rows []artifacts.PurgeBundleOutcome) ([]byte, error) {
		c := compact
		c.Summary = truncateString(c.Summary, 256)
		c.Results = rows
		return json.Marshal(c)
	}
	if fitted, ok := fitPurgeResultsTier3(buildCompact, res.Results, limit); ok {
		h.writeRaw(w, http.StatusOK, fitted)
		return
	}
	h.writePurgeReceiptLimitError(w, res.BatchID, hasAnyAnomalyOutcome(res.Results), limit)
}

func (h *Handler) writePurgePartial(w http.ResponseWriter, res artifacts.PurgeResult) {
	setPurgeBatchHeader(w, res.BatchID)
	limit := h.config.MaxResponseBytes
	if limit <= 0 {
		limit = artifacts.ResponseLimit
	}
	build := func(results []artifacts.PurgeBundleOutcome) map[string]any {
		return map[string]any{
			"error":        "decisions-partially-published",
			"batchId":      res.BatchID,
			"summary":      res.Summary,
			"movedCount":   res.MovedCount,
			"partialCount": res.PartialCount,
			"movedFiles":   res.MovedFiles,
			"movedBytes":   res.MovedBytes,
			"results":      results,
		}
	}
	data, err := json.Marshal(build(res.Results))
	if err != nil {
		h.failure(w, http.StatusInternalServerError, "encoding-failed")
		return
	}
	if len(data)+len(responseNewline) <= limit {
		h.writeRaw(w, http.StatusServiceUnavailable, data)
		return
	}
	// Step 1/2: Omit oversized per-member arrays while preserving batchId,
	// counters, per-bundle id/outcome/errorCode, and ALL anomalyDestinations.
	if data, err = json.Marshal(build(compactPurgeOutcomes(res.Results, false))); err == nil && len(data)+len(responseNewline) <= limit {
		h.writeRaw(w, http.StatusServiceUnavailable, data)
		return
	}
	if data, err = json.Marshal(build(compactPurgeOutcomes(res.Results, true))); err == nil && len(data)+len(responseNewline) <= limit {
		h.writeRaw(w, http.StatusServiceUnavailable, data)
		return
	}
	// Step 3: Guaranteed-bounded tier preserving batchId, summary counters,
	// and exact anomalyDestinations strictly <= limit (or explicit error if
	// even 1 minimal anomaly row cannot fit).
	buildCompact := func(rows []artifacts.PurgeBundleOutcome) ([]byte, error) {
		m := build(rows)
		m["summary"] = truncateString(res.Summary, 256)
		return json.Marshal(m)
	}
	if fitted, ok := fitPurgeResultsTier3(buildCompact, res.Results, limit); ok {
		h.writeRaw(w, http.StatusServiceUnavailable, fitted)
		return
	}
	h.writePurgeReceiptLimitError(w, res.BatchID, hasAnyAnomalyOutcome(res.Results), limit)
}
