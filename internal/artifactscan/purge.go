package artifactscan

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jochenrieger/aid/internal/pathmatch"
)

var (
	errTargetSymlink           = errors.New("target-symlink")
	errHardLinkRefused         = errors.New("hard-link-refused")
	errUIDMismatch             = errors.New("uid-mismatch")
	errPathProtected           = errors.New("path-protected")
	errPathOutsideRoot         = errors.New("path-outside-root")
	errBundleChanged           = errors.New("bundle-changed-since-scan")
	errDisqualifiedMember      = errors.New("refuse-disqualified-member")
	errRepoGitLocked           = errors.New("repo-git-locked")
	errProcessCheckFailed      = errors.New("process-check-unavailable")
	errTargetInUse             = errors.New("target-in-use")
	errPreMoveIntentFailed     = errors.New("pre-move-intent-failed")
	errPostMoveIdentityAnomaly = errors.New("post-move-identity-mismatch")
)

// PurgeTarget identifies one bundle and the exact metadata_digest observed by
// the caller prior to confirming purge.
type PurgeTarget struct {
	ID     string `json:"id"`
	Digest string `json:"digest"`
}

// PurgeRequest configures one execution of the single live-gated purge executor.
type PurgeRequest struct {
	ConfigPath            string
	StateDir              string
	Targets               []PurgeTarget
	AllPurgeReady         bool
	Confirm               bool
	DryRun                bool
	OverrideCooldown      bool
	ExpectedConfirmDigest string
	Actor                 string
	Now                   func() time.Time
}

type purgeGateError struct {
	code string
	msg  string
}

func (e *purgeGateError) Error() string { return e.code + ": " + e.msg }

// PurgeTargetSpec describes one verified filesystem entry ready to be moved by
// a PurgeSink.
type PurgeTargetSpec struct {
	SourcePath              string
	ParentPath              string
	EntryName               string
	IsDir                   bool
	Dev                     uint64
	Ino                     uint64
	Size                    int64
	MtimeNS                 int64
	UID                     uint32
	parentAnchor            *dirAnchor
	expectedDirMembers      map[string]expectedMemberMeta
	expectedDirs            []expectedDirSnapshot
	beforeRenameAttempt     func(ctx context.Context, dstName string) error
	reverifyBeforeRename    func(dstName string, spec *PurgeTargetSpec) (*dirAnchor, error)
	afterMemberSweep        func()
	afterVerifyEntry        func()
	assertFreshBeforeRename func() error
	postMoveContext         func() context.Context
}

// PurgeSink moves verified artifact targets into a reversible destination.
type PurgeSink interface {
	Name() string
	MoveToTrash(ctx context.Context, target PurgeTargetSpec) (string, error)
}

// PurgeMemberMove records the exact source-to-Trash destination mapping for a
// moved member or directory unit.
type PurgeMemberMove struct {
	Source      string `json:"source"`
	Destination string `json:"destination"`
	Bytes       int64  `json:"bytes"`
}

// PurgeMemberRefusal records a specific member that failed or was skipped
// during a partial file-group move.
type PurgeMemberRefusal struct {
	Source    string `json:"source"`
	Bytes     int64  `json:"bytes"`
	ErrorCode string `json:"error_code"`
	Message   string `json:"message,omitempty"`
}

// PurgeBundleOutcome reports the exact outcome for one target bundle.
type PurgeBundleOutcome struct {
	ID                  string               `json:"id"`
	Path                string               `json:"path"`
	Kind                string               `json:"kind,omitempty"`
	Digest              string               `json:"digest"`
	Files               int                  `json:"files"`
	Bytes               int64                `json:"bytes"`
	MemberPaths         []string             `json:"member_paths,omitempty"`
	Choice              string               `json:"choice,omitempty"`
	Reason              string               `json:"reason,omitempty"`
	GitVerified         bool                 `json:"git_verified,omitempty"`
	MovedFiles          int                  `json:"moved_files,omitempty"`
	MovedBytes          int64                `json:"moved_bytes,omitempty"`
	Destinations        []string             `json:"destinations,omitempty"`
	AnomalyDestinations []string             `json:"anomaly_destinations,omitempty"`
	MovedMembers        []PurgeMemberMove    `json:"moved_members,omitempty"`
	RefusedMembers      []PurgeMemberRefusal `json:"refused_members,omitempty"`
	Outcome             string               `json:"outcome"` // "moved", "partial", "eligible" (dry-run), or "refused"
	ErrorCode           string               `json:"error_code,omitempty"`
	Message             string               `json:"message,omitempty"`
}

// PurgeResult summarizes a dry-run or executed purge batch.
type PurgeResult struct {
	Schema        string               `json:"schema"`
	BatchID       string               `json:"batch_id,omitempty"`
	Timestamp     string               `json:"timestamp"`
	Actor         string               `json:"actor"`
	Sink          string               `json:"sink"`
	DryRun        bool                 `json:"dry_run"`
	ConfirmDigest string               `json:"confirm_digest,omitempty"`
	EligibleCount int                  `json:"eligible_count,omitempty"`
	EligibleBytes int64                `json:"eligible_bytes,omitempty"`
	MovedCount    int                  `json:"moved_count"`
	PartialCount  int                  `json:"partial_count,omitempty"`
	MovedFiles    int                  `json:"moved_files,omitempty"`
	MovedBytes    int64                `json:"moved_bytes"`
	RefusedCount  int                  `json:"refused_count"`
	Summary       string               `json:"summary"`
	Eligible      []PurgeBundleOutcome `json:"eligible,omitempty"`
	Refused       []PurgeBundleOutcome `json:"refused,omitempty"`
	Results       []PurgeBundleOutcome `json:"results"`
}

var (
	purgeDisqualifiedExact = []string{
		".git", ".ssh", ".aws", ".gnupg", ".config", ".keychain",
		"credentials", "credentials.json", "settings.json", "auth.json",
		".netrc", ".npmrc", ".pypirc", ".lock",
		"package-lock.json", "pnpm-lock.yaml", "yarn.lock", "composer.lock",
		"go.sum", "cargo.lock", "poetry.lock", "gemfile.lock",
	}
	purgeDisqualifiedPrefixes = []string{
		".env", "credentials", "id_rsa", "id_ed25519",
	}
	purgeDisqualifiedSuffixes = []string{
		".pem", ".key", ".p12", ".pfx", ".kdbx", ".cookies", ".lock",
	}
	purgeDisqualifiedSubstrings = []string{
		"secret", "token", "credential", "private_key", "private-key",
	}
)

// isPurgeDisqualifiedName enforces rule-level disqualifiers (refuseWhenPresent):
// any sensitive, credential, .env*, .git, lock, key, or secret filename inside
// a scan root structurally disqualifies the entire bundle.
func isPurgeDisqualifiedName(seg string) bool {
	if seg == "" {
		return false
	}
	if !safeEntry(seg) {
		return true
	}
	lower := strings.ToLower(seg)
	for _, name := range purgeDisqualifiedExact {
		if lower == name || strings.EqualFold(seg, name) || pathmatch.Equal(seg, name) {
			return true
		}
	}
	for _, prefix := range purgeDisqualifiedPrefixes {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
		if len(seg) >= len(prefix) && (strings.EqualFold(seg[:len(prefix)], prefix) || pathmatch.Equal(seg[:len(prefix)], prefix)) {
			return true
		}
	}
	for _, suffix := range purgeDisqualifiedSuffixes {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
		if len(seg) >= len(suffix) && (strings.EqualFold(seg[len(seg)-len(suffix):], suffix) || pathmatch.Equal(seg[len(seg)-len(suffix):], suffix)) {
			return true
		}
	}
	for _, sub := range purgeDisqualifiedSubstrings {
		if strings.Contains(lower, sub) {
			return true
		}
	}
	return false
}

// formatPurgeBytes formats logical bytes cleanly using IEC units.
func formatPurgeBytes(value int64) string {
	if value < 0 {
		value = 0
	}
	units := []string{"B", "KiB", "MiB", "GiB", "TiB"}
	n := float64(value)
	i := 0
	for n >= 1024 && i < len(units)-1 {
		n /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d B", value)
	}
	rounded := math.Round(n*10) / 10
	if rounded == math.Trunc(rounded) {
		return fmt.Sprintf("%.0f %s", rounded, units[i])
	}
	return fmt.Sprintf("%.1f %s", rounded, units[i])
}

func formatPurgeSummary(movedCount, partialCount, movedFiles int, movedBytes int64, dryRun bool) string {
	if dryRun {
		return "Moved 0 items to Trash (dry run)"
	}
	if partialCount > 0 {
		fileNoun := "files"
		if movedFiles == 1 {
			fileNoun = "file"
		}
		partialNoun := "partial bundles"
		if partialCount == 1 {
			partialNoun = "partial bundle"
		}
		if movedCount == 0 {
			return fmt.Sprintf("Moved %d %s (%s) from %d %s to Trash", movedFiles, fileNoun, formatPurgeBytes(movedBytes), partialCount, partialNoun)
		}
		itemNoun := "items"
		if movedCount == 1 {
			itemNoun = "item"
		}
		return fmt.Sprintf("Moved %d %s and %d %s (%s total, %d %s) to Trash", movedCount, itemNoun, movedFiles, fileNoun, formatPurgeBytes(movedBytes), partialCount, partialNoun)
	}
	noun := "items"
	if movedCount == 1 {
		noun = "item"
	}
	return fmt.Sprintf("Moved %d %s (%s) to Trash", movedCount, noun, formatPurgeBytes(movedBytes))
}

func computeConfirmDigest(eligible []PurgeTarget, req PurgeRequest) string {
	if len(eligible) == 0 {
		return ""
	}
	sorted := append([]PurgeTarget(nil), eligible...)
	sort.Slice(sorted, func(i, j int) bool {
		return pyLess(sorted[i].ID, sorted[j].ID)
	})
	h := sha256.New()
	h.Write([]byte("agent-artifacts.purge-confirm/v2\n"))
	if req.AllPurgeReady {
		h.Write([]byte("mode=all-purge-ready\n"))
	} else {
		h.Write([]byte("mode=ids\n"))
		reqIDs := make([]string, 0, len(req.Targets))
		for _, t := range req.Targets {
			reqIDs = append(reqIDs, t.ID)
		}
		sort.Slice(reqIDs, func(i, j int) bool { return pyLess(reqIDs[i], reqIDs[j]) })
		for _, id := range reqIDs {
			h.Write([]byte("req="))
			h.Write([]byte(id))
			h.Write([]byte{'\n'})
		}
	}
	if req.OverrideCooldown {
		h.Write([]byte("override_cooldown=true\n"))
	} else {
		h.Write([]byte("override_cooldown=false\n"))
	}
	for _, t := range sorted {
		h.Write([]byte(t.ID))
		h.Write([]byte{0})
		h.Write([]byte(t.Digest))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func newPurgeBatchID(now time.Time) (string, error) {
	var nonce [4]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	return fmt.Sprintf("prg-%s-%s", now.UTC().Format("20060102T150405Z"), hex.EncodeToString(nonce[:])), nil
}

func extractMemberDisplayPaths(b object) []string {
	raw := arr(b["members"])
	out := make([]string, 0, len(raw))
	for _, mv := range raw {
		p := text(obj(mv)["path"])
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Purge is the SINGLE live-gated purge executor for both the CLI and HTTP API.
// Every filesystem move flows exclusively through this function under the
// exclusive private state .lock flock and behind a reversible PurgeSink.
func Purge(ctx context.Context, req PurgeRequest, o Options) (PurgeResult, error) {
	if err := platformAvailable(); err != nil {
		return PurgeResult{}, fmt.Errorf("%w: %v", ErrPurgeUnavailable, err)
	}
	if err := ctx.Err(); err != nil {
		return PurgeResult{}, err
	}
	if !req.DryRun && !req.Confirm && req.ExpectedConfirmDigest == "" {
		return PurgeResult{}, fmt.Errorf("%w: explicit confirmation is required", ErrInvalidPurgeRequest)
	}
	if req.AllPurgeReady && len(req.Targets) > 0 {
		return PurgeResult{}, fmt.Errorf("%w: specify explicit targets or AllPurgeReady, not both", ErrInvalidPurgeRequest)
	}
	if !req.AllPurgeReady && (len(req.Targets) == 0 || len(req.Targets) > maxPurgeBatchItems) {
		return PurgeResult{}, fmt.Errorf("%w: purge batch must contain 1..%d targets", ErrInvalidPurgeRequest, maxPurgeBatchItems)
	}
	seenIDs := make(map[string]bool, len(req.Targets))
	for _, t := range req.Targets {
		if t.ID == "" || len(t.ID) > 128 {
			return PurgeResult{}, fmt.Errorf("%w: invalid target bundle id", ErrInvalidPurgeRequest)
		}
		if seenIDs[t.ID] {
			return PurgeResult{}, fmt.Errorf("%w: duplicate bundle id %s", ErrInvalidPurgeRequest, t.ID)
		}
		seenIDs[t.ID] = true
		if !req.DryRun && req.ExpectedConfirmDigest == "" && (t.Digest == "" || len(t.Digest) > 128) {
			return PurgeResult{}, fmt.Errorf("%w: digest is required for target %s", ErrInvalidPurgeRequest, t.ID)
		}
	}
	actor := req.Actor
	if actor == "" {
		actor = "cli"
	}
	if actor != "cli" && actor != "ui" {
		return PurgeResult{}, fmt.Errorf("%w: invalid purge actor %q", ErrInvalidPurgeRequest, actor)
	}

	if o.Home == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return PurgeResult{}, fmt.Errorf("%w: %v", ErrStateUnavailable, err)
		}
		o.Home = home
	}
	if o.UID == nil {
		uid := uint32(os.Getuid())
		o.UID = &uid
	}
	targetUID := *o.UID
	if o.targetUID != nil {
		targetUID = *o.targetUID
	}
	if req.Now != nil {
		o.now = req.Now
	} else if o.now == nil {
		o.now = time.Now
	}
	if o.fs == nil {
		o.fs = systemFS{}
	}

	resolvedHome, err := resolveMissing(o.Home)
	if err != nil {
		return PurgeResult{}, fmt.Errorf("%w: %v", ErrConfigUnavailable, err)
	}

	// Gate 3 requires a verified artifacts.json / roots.json configuration.
	cfgArg := req.ConfigPath
	if cfgArg == "" {
		cfgArg, _ = ResolveDefaultConfigPath(o.Home)
	}
	cfgPath, err := fsEncode(cfgArg)
	if err != nil {
		return PurgeResult{}, fmt.Errorf("%w: %v", ErrConfigUnavailable, err)
	}
	cfgPath, err = absolute(cfgPath, o.Home)
	if err != nil {
		return PurgeResult{}, fmt.Errorf("%w: %v", ErrConfigUnavailable, err)
	}
	if err := checkAncestors(cfgPath, false); err != nil {
		return PurgeResult{}, fmt.Errorf("%w: %v", ErrConfigUnavailable, err)
	}
	c, err := loadConfig(ctx, cfgPath, o.Home)
	if err != nil {
		return PurgeResult{}, fmt.Errorf("%w: %v", ErrConfigUnavailable, err)
	}

	stateArg := req.StateDir
	if stateArg == "" {
		stateArg = filepath.Join(o.Home, ".local/share/agent-artifacts")
	}
	stateRaw, err := fsEncode(stateArg)
	if err != nil {
		return PurgeResult{}, fmt.Errorf("%w: %v", ErrStateUnavailable, err)
	}
	state, err := validateState(ctx, stateRaw, o.Home, c, *o.UID)
	if err != nil {
		return PurgeResult{}, fmt.Errorf("%w: %v", ErrStateUnavailable, err)
	}
	stateAnchor, err := openAnchoredDir(state)
	if err != nil {
		if os.IsNotExist(err) {
			return PurgeResult{}, ErrNoInventory
		}
		return PurgeResult{}, fmt.Errorf("%w: %v", ErrStateUnavailable, err)
	}
	defer stateAnchor.Close()
	stateMeta, err := fileMetadata(stateAnchor.info)
	if err != nil || !stateMeta.Mode.IsDir() || stateMeta.UID != *o.UID || stateMeta.Mode&(os.ModePerm|os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0700 {
		return PurgeResult{}, fmt.Errorf("%w: state directory must be mode 0700 owned by current user", ErrStateUnavailable)
	}

	// Dry run must be strictly zero-write and never create .lock on disk.
	if !req.DryRun {
		unlock, err := stateAnchor.lockState(*o.UID)
		if err != nil {
			return PurgeResult{}, err
		}
		defer unlock()
	}

	if err := checkAnchoredStateSymlinks(stateAnchor); err != nil {
		return PurgeResult{}, fmt.Errorf("%w: %v", ErrStateUnavailable, err)
	}
	inventory, invInfo, invExists, err := readInventoryAnchored(ctx, stateAnchor, *o.UID)
	if err != nil {
		return PurgeResult{}, fmt.Errorf("%w: %v", ErrStateUnavailable, err)
	}
	if !invExists {
		return PurgeResult{}, ErrNoInventory
	}
	decisions, prevDecisionsRaw, hadPrevDecisions, err := readDecisionsAnchored(ctx, stateAnchor, *o.UID)
	if err != nil {
		return PurgeResult{}, fmt.Errorf("%w: %v", ErrStateUnavailable, err)
	}
	now := o.now().UTC()
	if err := reconcileExisting(ctx, inventory, decisions, now); err != nil {
		return PurgeResult{}, err
	}

	// Build protected roots list (owner-managed + state dir + configured protected roots).
	protectedRoots := append([]string(nil), c.protected...)
	protectedRoots = append(protectedRoots, state)
	for _, r := range c.roots {
		if r.mode == "protected" {
			protectedRoots = append(protectedRoots, r.path)
		}
	}

	// Configure reversible sink.
	sink := o.PurgeSink
	trashDir := o.TrashDir
	if trashDir == "" {
		trashDir = filepath.Join(resolvedHome, ".Trash")
	}
	if sink == nil {
		sink = &TrashSink{
			trashDir: trashDir,
			uid:      *o.UID,
			now:      o.now,
			renameAt: o.renameAt,
		}
	}

	byID := make(map[string]object, len(arr(inventory["bundles"])))
	for _, v := range arr(inventory["bundles"]) {
		b := obj(v)
		byID[text(b["id"])] = b
	}
	records := obj(decisions["records"])

	// Resolve target list.
	targets := req.Targets
	if req.AllPurgeReady {
		targets = nil
		for _, v := range arr(inventory["bundles"]) {
			b := obj(v)
			if computeLifecycleState(b, now) == "purge_ready" {
				targets = append(targets, PurgeTarget{
					ID:     text(b["id"]),
					Digest: text(b["metadata_digest"]),
				})
				if len(targets) >= maxPurgeBatchItems {
					break
				}
			}
		}
	}

	// Bounded lsof snapshot with explicit freshness enforcement (maxProcessSnapshotAge
	// measured from BEFORE lsof starts) and forced refresh after every rename.
	var (
		lsofRan   bool
		lsofDirty bool
		lsofSnap  lsofSnapshot
		lsofErr   error
	)
	ensureLsof := func(callCtx context.Context, forceRefresh bool) (lsofSnapshot, error) {
		curTime := o.now().UTC()
		expired := lsofRan && (curTime.Sub(lsofSnap.startedAt) > maxProcessSnapshotAge || curTime.Before(lsofSnap.startedAt))
		if lsofRan && !forceRefresh && !lsofDirty && !expired {
			return lsofSnap, lsofErr
		}
		lsofRan = true
		lsofDirty = false
		startedAt := o.now().UTC()
		var raw []byte
		if o.lsof != nil {
			raw, lsofErr = o.lsof(callCtx, *o.UID)
		} else {
			raw, lsofErr = runSystemLsof(callCtx, *o.UID)
		}
		finishedAt := o.now().UTC()
		if lsofErr != nil {
			lsofErr = fmt.Errorf("%w: %v", errProcessCheckFailed, lsofErr)
			lsofSnap = lsofSnapshot{startedAt: startedAt, fetchedAt: finishedAt}
			return lsofSnapshot{}, lsofErr
		}
		if finishedAt.Sub(startedAt) > maxProcessSnapshotAge || finishedAt.Before(startedAt) {
			lsofErr = fmt.Errorf("%w: lsof collection took %v (limit %v)", errProcessCheckFailed, finishedAt.Sub(startedAt), maxProcessSnapshotAge)
			lsofSnap = lsofSnapshot{startedAt: startedAt, fetchedAt: finishedAt}
			return lsofSnapshot{}, lsofErr
		}
		lsofSnap, lsofErr = parseLsofOutput(raw, startedAt, finishedAt)
		return lsofSnap, lsofErr
	}

	type preparedBundle struct {
		index         int
		target        PurgeTarget
		bundle        object
		rawBundlePath string
		bundleKind    string
		matchedRoot   rootSpec
		choice        string
		reason        string
		files         int
		bytes         int64
		memberPaths   []string
	}

	results := make([]PurgeBundleOutcome, len(targets))
	prepared := make([]*preparedBundle, 0, len(targets))

	// Phase 1: Re-verify ALL 6 hard refuse gates LIVE for every requested bundle
	// to determine eligibility and compute confirm_digest. Immediately release
	// any opened handles; Phase 2 re-verifies every gate and ancestry fresh
	// right at the move boundary for EACH bundle.
	for i, target := range targets {
		if err := ctx.Err(); err != nil {
			return PurgeResult{}, err
		}
		b := byID[target.ID]
		if b == nil {
			results[i] = PurgeBundleOutcome{
				ID:        target.ID,
				Digest:    target.Digest,
				Outcome:   "refused",
				ErrorCode: "bundle-not-found",
				Message:   "bundle is not present in saved inventory",
			}
			continue
		}
		bundlePathDisplay := text(b["path"])
		bundleKind := text(b["kind"])
		bundleFiles := intValue(b["files"])
		bundleBytes := int64(0)
		if z, ok := integer(b["bytes"]); ok && z.IsInt64() {
			bundleBytes = z.Int64()
		}
		metaDigest := text(b["metadata_digest"])
		memberPaths := extractMemberDisplayPaths(b)
		decChoice := ""
		decReason := ""
		if d := obj(b["decision"]); d != nil {
			decChoice = text(d["choice"])
			decReason = text(d["reason"])
		}
		refuse := func(code, msg string) {
			results[i] = PurgeBundleOutcome{
				ID:          target.ID,
				Path:        bundlePathDisplay,
				Kind:        bundleKind,
				Digest:      metaDigest,
				Files:       bundleFiles,
				Bytes:       bundleBytes,
				MemberPaths: memberPaths,
				Choice:      decChoice,
				Reason:      decReason,
				Outcome:     "refused",
				ErrorCode:   code,
				Message:     msg,
			}
		}

		// Gate 1: Decision eligibility (protection overrides stale ephemeral / v1 cleanup-candidate).
		rec := obj(records[target.ID])
		liveLifecycle := computeLifecycleState(b, now)
		if bundleKind != "files" && bundleKind != "file-group" && bundleKind != "directory" {
			refuse("purge-not-eligible", "protected or unsupported bundle kind cannot be purged")
			continue
		}
		if flag(b["protected"]) || !flag(b["complete"]) || text(b["review_state"]) == "changed" || text(b["review_state"]) == "protected" {
			refuse("purge-not-eligible", "bundle is protected, incomplete, or changed since last review")
			continue
		}
		if rec == nil || flag(rec["stale"]) || rec["purged"] != nil || obj(rec["decision"]) == nil || text(obj(rec["decision"])["digest"]) != metaDigest {
			refuse("purge-not-eligible", "bundle lacks a current non-stale purge-ready decision")
			continue
		}
		if liveLifecycle != "purge_ready" {
			refuse("purge-not-eligible", fmt.Sprintf("bundle lifecycle state %q is not purge_ready", liveLifecycle))
			continue
		}
		gitCounts := obj(b["git"])
		if gitCounts == nil || !zero(gitCounts["tracked"]) || !zero(gitCounts["unknown"]) {
			refuse("purge-not-eligible", "bundle has tracked or uncertain Git status")
			continue
		}
		if len(arr(b["members"])) == 0 {
			refuse("purge-not-eligible", "bundle has no members")
			continue
		}

		// Gate 2: Caller digest confirmation + inventory member digest integrity.
		expectedDigest := target.Digest
		if expectedDigest == "" && (req.DryRun || req.ExpectedConfirmDigest != "") {
			expectedDigest = metaDigest
		}
		if expectedDigest == "" || subtle.ConstantTimeCompare([]byte(expectedDigest), []byte(metaDigest)) != 1 {
			refuse("digest-mismatch", "caller metadata digest does not match saved inventory")
			continue
		}
		recomputedDigest, err := digest(ctx, arr(b["members"]))
		if err != nil || subtle.ConstantTimeCompare([]byte(recomputedDigest), []byte(metaDigest)) != 1 {
			refuse("digest-mismatch", "saved inventory metadata digest disagrees with members")
			continue
		}

		// Gate 3a: Path confinement, root policy (including nested scan roots), protection & disqualifiers.
		rawBundlePath, err := fsEncode(bundlePathDisplay)
		if err != nil || !filepath.IsAbs(rawBundlePath) || filepath.Clean(rawBundlePath) != rawBundlePath || rawBundlePath == "/" {
			refuse("path-outside-root", "bundle path is not a clean absolute path")
			continue
		}
		if pathmatch.Equal(rawBundlePath, resolvedHome) {
			refuse("path-protected", "refusing to target home directory")
			continue
		}
		matchedRoot, confCode, confMsg := verifyPurgePathPolicy(b, rawBundlePath, resolvedHome, c, protectedRoots)
		if confCode != "" {
			refuse(confCode, confMsg)
			continue
		}

		// Gate 3b: Live filesystem identity, hard-link (Nlink == 1), UID, openat no-follow & full dir re-walk.
		plan, fsCode, fsMsg := verifyLiveBundleFilesystem(ctx, b, rawBundlePath, matchedRoot, c, protectedRoots, targetUID, nil)
		if fsCode != "" {
			refuse(fsCode, fsMsg)
			continue
		}

		// Gate 4: Live Git safety (verify .git integrity, linked worktree, case-insensitive APFS git ls-files --cached).
		repo, gitCode, gitMsg := verifyLiveGitSafety(ctx, b, rawBundlePath, bundleKind, plan.identities, c.seconds, o)
		if gitCode != "" {
			plan.Close()
			refuse(gitCode, gitMsg)
			continue
		}

		// Gate 5: Active-work 5-minute cooldown.
		if !req.OverrideCooldown {
			age := now.Sub(time.Unix(0, plan.newestNS))
			if age < purgeCooldown {
				plan.Close()
				refuse("recently-modified", "bundle was modified within the last 5 minutes; wait or explicitly override cooldown")
				continue
			}
		}

		// Gate 6a: Active Git lockfiles (.git/index.lock, .git/HEAD.lock).
		if repo != "" {
			if err := verifyGitLockfiles(repo, *o.UID); err != nil {
				plan.Close()
				refuse("repo-git-locked", "active Git lockfile detected in enclosing repository")
				continue
			}
		}

		// Gate 6b: Fail-closed bounded live open-file & cwd inspection (lsof).
		snap, lerr := ensureLsof(ctx, false)
		if lerr != nil {
			plan.Close()
			refuse("process-check-unavailable", "live open-file process check failed; refusing move (fail-closed)")
			continue
		}
		if snap.inUse(bundleKind, rawBundlePath, plan.targets, plan.identities) {
			plan.Close()
			refuse("target-in-use", "a running process currently holds an open file or working directory inside this target")
			continue
		}

		// Release all directory anchors from Phase 1 immediately; Phase 2 re-opens
		// and re-verifies ancestry, contents, Git, lockfiles, and lsof per bundle.
		plan.Close()

		prepared = append(prepared, &preparedBundle{
			index:         i,
			target:        PurgeTarget{ID: target.ID, Digest: metaDigest},
			bundle:        b,
			rawBundlePath: rawBundlePath,
			bundleKind:    bundleKind,
			matchedRoot:   matchedRoot,
			choice:        decChoice,
			reason:        decReason,
			files:         bundleFiles,
			bytes:         bundleBytes,
			memberPaths:   memberPaths,
		})
		results[i] = PurgeBundleOutcome{
			ID:          target.ID,
			Path:        bundlePathDisplay,
			Kind:        bundleKind,
			Digest:      metaDigest,
			Files:       bundleFiles,
			Bytes:       bundleBytes,
			MemberPaths: memberPaths,
			Choice:      decChoice,
			Reason:      decReason,
			GitVerified: true,
			Outcome:     "eligible",
		}
	}

	eligibleTargets := make([]PurgeTarget, 0, len(prepared))
	var eligibleBytes int64
	for _, p := range prepared {
		eligibleTargets = append(eligibleTargets, p.target)
		eligibleBytes += p.bytes
	}
	confirmDigest := computeConfirmDigest(eligibleTargets, req)
	refusedCount := len(targets) - len(prepared)

	// Dry run makes ZERO filesystem or state changes (and never created .lock).
	if req.DryRun {
		eligibleList := make([]PurgeBundleOutcome, 0, len(prepared))
		refusedList := make([]PurgeBundleOutcome, 0, refusedCount)
		for _, r := range results {
			if r.Outcome == "eligible" {
				eligibleList = append(eligibleList, r)
			} else {
				refusedList = append(refusedList, r)
			}
		}
		return PurgeResult{
			Schema:        purgeSchema,
			Timestamp:     timestamp(now),
			Actor:         actor,
			Sink:          sink.Name(),
			DryRun:        true,
			ConfirmDigest: confirmDigest,
			EligibleCount: len(prepared),
			EligibleBytes: eligibleBytes,
			MovedCount:    0,
			MovedBytes:    0,
			RefusedCount:  refusedCount,
			Summary:       formatPurgeSummary(0, 0, 0, 0, true),
			Eligible:      eligibleList,
			Refused:       refusedList,
			Results:       results,
		}, nil
	}

	// CLI --confirm-digest verification under the same state lock BEFORE any move.
	if req.ExpectedConfirmDigest != "" {
		if confirmDigest == "" || subtle.ConstantTimeCompare([]byte(confirmDigest), []byte(req.ExpectedConfirmDigest)) != 1 {
			return PurgeResult{
				Schema:        purgeSchema,
				Timestamp:     timestamp(now),
				Actor:         actor,
				Sink:          sink.Name(),
				DryRun:        false,
				ConfirmDigest: confirmDigest,
				EligibleCount: len(prepared),
				EligibleBytes: eligibleBytes,
				MovedCount:    0,
				MovedBytes:    0,
				RefusedCount:  refusedCount,
				Summary:       formatPurgeSummary(0, 0, 0, 0, false),
				Results:       results,
			}, fmt.Errorf("%w: live eligible targets digest %q does not match --confirm-digest %q", ErrConfirmDigestMismatch, confirmDigest, req.ExpectedConfirmDigest)
		}
	}

	batchID, err := newPurgeBatchID(now)
	if err != nil {
		return PurgeResult{}, fmt.Errorf("%w: %v", ErrStateUnavailable, err)
	}

	// Pre-move durable intent record: BEFORE executing the first rename, append
	// a planned intent line to purge-log.jsonl. If this write fails, abort
	// cleanly BEFORE moving a single file.
	if len(prepared) > 0 {
		plannedBundles := make([]any, 0, len(prepared))
		for _, p := range prepared {
			plannedBundles = append(plannedBundles, object{
				"id":           p.target.ID,
				"path":         fsDecode(text(p.bundle["path"])),
				"kind":         p.bundleKind,
				"digest":       p.target.Digest,
				"files":        num(p.files),
				"bytes":        jsonNumberInt64(p.bytes),
				"member_paths": stringsArray(p.memberPaths),
			})
		}
		intentObj := object{
			"schema":        purgeLogSchema,
			"phase":         "planned",
			"batch_id":      batchID,
			"timestamp":     timestamp(now),
			"actor":         actor,
			"sink":          sink.Name(),
			"planned_count": num(len(prepared)),
			"planned_bytes": jsonNumberInt64(eligibleBytes),
			"bundles":       plannedBundles,
		}
		intentBytes, ierr := encodeJSON(ctx, intentObj, false)
		if ierr != nil {
			return PurgeResult{}, fmt.Errorf("%w: failed to encode pre-move purge intent: %v", ErrStateUnavailable, ierr)
		}
		if o.auditAppendFault != nil {
			if ferr := o.auditAppendFault("planned"); ferr != nil {
				return PurgeResult{}, fmt.Errorf("%w: failed to write pre-move purge intent: %v", ErrStateUnavailable, ferr)
			}
		}
		if err := appendPurgeAuditLog(ctx, stateAnchor, *o.UID, intentBytes); err != nil {
			return PurgeResult{}, fmt.Errorf("%w: failed to write pre-move purge intent: %v", ErrStateUnavailable, err)
		}
	}

	// Shared post-move deadline across ALL post-move fsyncs, post-move Trash
	// identity verifications, completed audit append, and state publication.
	// When caller ctx carries a deadline D (e.g. HTTP 35s exec cutoff), total
	// runtime is hard-capped at D + postMoveTotalBudget (55s < 65s HTTP write
	// deadline). When caller ctx has no deadline (e.g. CLI context.Background),
	// ALWAYS initialize the single shared 20s deadline on the very first
	// post-move call so post-move work never runs without a deadline.
	var sharedPostCtx context.Context
	var sharedPostCancel context.CancelFunc
	var verifyCancels []context.CancelFunc
	var postMoveWallDeadline time.Time
	var postMoveLogicalDeadline time.Time
	if execDeadline, hasDeadline := ctx.Deadline(); hasDeadline {
		postMoveWallDeadline = execDeadline.Add(postMoveTotalBudget)
		postMoveLogicalDeadline = o.now().UTC().Add(time.Until(execDeadline) + postMoveTotalBudget)
		sharedPostCtx, sharedPostCancel = context.WithDeadline(context.WithoutCancel(ctx), postMoveWallDeadline)
	}
	defer func() {
		for _, c := range verifyCancels {
			c()
		}
		if sharedPostCancel != nil {
			sharedPostCancel()
		}
	}()
	// getPostMoveCtx returns a bounded post-move context sharing ONE 20s
	// deadline. For "verify" (per-move post-rename verification), the deadline
	// is capped at postMoveWallDeadline - postMoveAccountingReserve so slow
	// post-rename verification can never eat into the 5s Phase 3 reserve.
	// For "accounting" (Phase 3 audit + publication), the full postMoveWallDeadline
	// is available.
	getPostMoveCtx := func(stage string) context.Context {
		if sharedPostCtx == nil {
			postMoveWallDeadline = time.Now().Add(postMoveTotalBudget)
			postMoveLogicalDeadline = o.now().UTC().Add(postMoveTotalBudget)
			sharedPostCtx, sharedPostCancel = context.WithDeadline(context.WithoutCancel(ctx), postMoveWallDeadline)
		}
		outCtx := sharedPostCtx
		if stage == "verify" {
			vCtx, vCancel := context.WithDeadline(sharedPostCtx, postMoveWallDeadline.Add(-postMoveAccountingReserve))
			verifyCancels = append(verifyCancels, vCancel)
			outCtx = vCtx
		}
		if o.onPostMoveContext != nil {
			o.onPostMoveContext(stage, outCtx)
		}
		return outCtx
	}
	// phase2ReserveCtx bounds Phase 2 operations (lsof, Git, directory walks,
	// and move attempts) to postMoveWallDeadline - postMoveAccountingReserve
	// once postMoveWallDeadline is active, preventing an in-flight lsof or Git
	// call from consuming the 5s Phase 3 accounting reserve.
	phase2ReserveCtx := func(parent context.Context) (context.Context, context.CancelFunc) {
		if sharedPostCtx == nil || postMoveWallDeadline.IsZero() {
			return parent, func() {}
		}
		return context.WithDeadline(parent, postMoveWallDeadline.Add(-postMoveAccountingReserve))
	}
	// Once a post-move deadline is active (after the first move or on a
	// deadline-bound HTTP call), reserve postMoveAccountingReserve (5s) so
	// Phase 3 completed audit + state publication ALWAYS run with live budget.
	postMoveReserveExceeded := func() bool {
		if sharedPostCtx == nil {
			return false
		}
		if sharedPostCtx.Err() != nil {
			return true
		}
		if !postMoveWallDeadline.IsZero() && time.Now().After(postMoveWallDeadline.Add(-postMoveAccountingReserve)) {
			return true
		}
		if !postMoveLogicalDeadline.IsZero() && o.now().UTC().After(postMoveLogicalDeadline.Add(-postMoveAccountingReserve)) {
			return true
		}
		return false
	}

	// Phase 2: Re-verify every gate per bundle. Source ancestry and full
	// recursive O_NOFOLLOW directory walk are re-verified AFTER Git and lsof
	// pass, immediately before the atomic rename (never reusing a pre-Git or
	// pre-lsof parent descriptor).
	movedIDs := map[string][]PurgeMemberMove{}
	partialFileGroupRemaining := map[string]map[string]bool{}
	partialMemberMoves := map[string][]PurgeMemberMove{}
	movedCount := 0
	partialCount := 0
	movedFiles := 0
	var movedBytes int64
	anyFileMoved := false
	var postMoveAnomaly error
	var preMoveAuditAbortErr error

	for pi, p := range prepared {
		if postMoveAnomaly != nil {
			results[p.index].Outcome = "refused"
			results[p.index].ErrorCode = "batch-halted-after-anomaly"
			results[p.index].Message = "not moved because an earlier item failed post-move identity verification"
			continue
		}
		if preMoveAuditAbortErr != nil {
			results[p.index].Outcome = "refused"
			results[p.index].ErrorCode = "pre-move-intent-failed"
			results[p.index].Message = "not moved because pre-move audit log write failed"
			continue
		}
		if err := ctx.Err(); err != nil {
			if !anyFileMoved {
				return PurgeResult{}, err
			}
			results[p.index].Outcome = "refused"
			if errors.Is(err, context.DeadlineExceeded) {
				results[p.index].ErrorCode = "request-timeout"
				results[p.index].Message = "request execution time budget expired before this bundle moved; earlier moved bundles are recorded"
			} else {
				results[p.index].ErrorCode = "request-cancelled"
				results[p.index].Message = "request was cancelled before this bundle moved; earlier moved bundles are recorded"
			}
			continue
		}
		if anyFileMoved && postMoveReserveExceeded() {
			results[p.index].Outcome = "refused"
			results[p.index].ErrorCode = "request-timeout"
			results[p.index].Message = "post-move accounting reserve reached before this bundle moved; earlier moved bundles are recorded"
			continue
		}
		if o.beforeBundleReverify != nil {
			o.beforeBundleReverify(p.target.ID)
		}
		if anyFileMoved && postMoveReserveExceeded() {
			results[p.index].Outcome = "refused"
			results[p.index].ErrorCode = "request-timeout"
			results[p.index].Message = "post-move accounting reserve reached before this bundle moved; earlier moved bundles are recorded"
			continue
		}

		// Bound ALL Phase 2 checks (filesystem walk, Git, lsof, move attempts)
		// to postMoveDeadline - postMoveAccountingReserve once a post-move
		// deadline is active so an in-progress lsof or Git call cannot consume
		// the 5s Phase 3 accounting reserve.
		bundleCtx, bundleCancel := phase2ReserveCtx(ctx)
		verifyCancels = append(verifyCancels, bundleCancel)

		// Move-boundary Gate 3a/3b: inspect live filesystem identities for Git
		// and lsof, then IMMEDIATELY close handles so no pre-Git/pre-lsof fd
		// is ever reused for rename.
		matchedRoot, confCode, confMsg := verifyPurgePathPolicy(p.bundle, p.rawBundlePath, resolvedHome, c, protectedRoots)
		if confCode != "" {
			results[p.index].Outcome = "refused"
			results[p.index].ErrorCode = confCode
			results[p.index].Message = confMsg
			continue
		}
		preCheckPlan, fsCode, fsMsg := verifyLiveBundleFilesystem(bundleCtx, p.bundle, p.rawBundlePath, matchedRoot, c, protectedRoots, targetUID, nil)
		if fsCode != "" {
			results[p.index].Outcome = "refused"
			results[p.index].ErrorCode = fsCode
			results[p.index].Message = fsMsg
			continue
		}
		preIdentities := preCheckPlan.identities
		preNewestNS := preCheckPlan.newestNS
		preTargets := preCheckPlan.targets
		preCheckPlan.Close()

		// Move-boundary Gate 4: fresh live Git safety check per bundle.
		repo, gitCode, gitMsg := verifyLiveGitSafety(bundleCtx, p.bundle, p.rawBundlePath, p.bundleKind, preIdentities, c.seconds, o)
		if gitCode != "" {
			results[p.index].Outcome = "refused"
			results[p.index].ErrorCode = gitCode
			results[p.index].Message = gitMsg
			continue
		}

		// Move-boundary Gate 5: re-check active-work 5-minute cooldown.
		curNow := o.now().UTC()
		if !req.OverrideCooldown {
			if curNow.Sub(time.Unix(0, preNewestNS)) < purgeCooldown {
				results[p.index].Outcome = "refused"
				results[p.index].ErrorCode = "recently-modified"
				results[p.index].Message = "bundle was modified within the last 5 minutes; wait or explicitly override cooldown"
				continue
			}
		}

		// Move-boundary Gate 6a: fresh Git lockfiles check per bundle.
		if repo != "" {
			if err := verifyGitLockfiles(repo, *o.UID); err != nil {
				results[p.index].Outcome = "refused"
				results[p.index].ErrorCode = "repo-git-locked"
				results[p.index].Message = "active Git lockfile detected in enclosing repository"
				continue
			}
		}

		// Move-boundary Gate 6b: fresh lsof snapshot check (refreshed if stale
		// or after any previous move).
		snap, lerr := ensureLsof(bundleCtx, lsofDirty)
		if lerr != nil {
			results[p.index].Outcome = "refused"
			results[p.index].ErrorCode = "process-check-unavailable"
			results[p.index].Message = "live open-file process check failed; refusing move (fail-closed)"
			continue
		}
		if snap.inUse(p.bundleKind, p.rawBundlePath, preTargets, preIdentities) {
			results[p.index].Outcome = "refused"
			results[p.index].ErrorCode = "target-in-use"
			results[p.index].Message = "a running process currently holds an open file or working directory inside this target"
			continue
		}

		if o.beforeFinalMoveReverify != nil {
			o.beforeFinalMoveReverify(p.target.ID)
		}

		// Final rename-boundary revalidation AFTER Git and lsof pass: re-open
		// full source ancestry from the authorized scan root and re-run the
		// live recursive O_NOFOLLOW directory walk immediately before rename.
		finalPlan, finalFSCode, finalFSMsg := verifyLiveBundleFilesystem(bundleCtx, p.bundle, p.rawBundlePath, matchedRoot, c, protectedRoots, targetUID, nil)
		if finalFSCode != "" {
			results[p.index].Outcome = "refused"
			results[p.index].ErrorCode = finalFSCode
			results[p.index].Message = finalFSMsg
			continue
		}
		if !req.OverrideCooldown && o.now().UTC().Sub(time.Unix(0, finalPlan.newestNS)) < purgeCooldown {
			finalPlan.Close()
			results[p.index].Outcome = "refused"
			results[p.index].ErrorCode = "recently-modified"
			results[p.index].Message = "bundle was modified within the last 5 minutes; wait or explicitly override cooldown"
			continue
		}
		// Ensure lsof snapshot is STILL within maxProcessSnapshotAge right at rename.
		snap, lerr = ensureLsof(bundleCtx, false)
		if lerr != nil {
			finalPlan.Close()
			results[p.index].Outcome = "refused"
			results[p.index].ErrorCode = "process-check-unavailable"
			results[p.index].Message = "live open-file process check failed; refusing move (fail-closed)"
			continue
		}
		if snap.inUse(p.bundleKind, p.rawBundlePath, finalPlan.targets, finalPlan.identities) {
			finalPlan.Close()
			results[p.index].Outcome = "refused"
			results[p.index].ErrorCode = "target-in-use"
			results[p.index].Message = "a running process currently holds an open file or working directory inside this target"
			continue
		}

		// Release all directory anchors immediately; every rename attempt inside
		// MoveToTrash runs its own reverifyBeforeRename hook AFTER WAL fsync and
		// right BEFORE renameFn so ZERO WAL fsync, lsof, or Git work happens
		// between final ancestry/walk verification and the atomic rename!
		targetsToMove := make([]PurgeTargetSpec, len(finalPlan.targets))
		copy(targetsToMove, finalPlan.targets)
		for i := range targetsToMove {
			targetsToMove[i].parentAnchor = nil
		}
		finalPlan.Close()

		rawMembers := arr(p.bundle["members"])
		dests := make([]string, 0, len(targetsToMove))
		memberMoves := make([]PurgeMemberMove, 0, len(targetsToMove))
		movedMemberPaths := map[string]bool{}
		var bundleMovedBytes int64
		var moveErr error
		var anomalyDest string
		failedIdx := -1
		for idx, spec := range targetsToMove {
			if err := ctx.Err(); err != nil {
				moveErr = err
				failedIdx = idx
				break
			}
			if anyFileMoved && postMoveReserveExceeded() {
				moveErr = context.DeadlineExceeded
				failedIdx = idx
				break
			}
			// Durable per-attempt pre-move intent carrying the EXACT collision-safe
			// Trash destination name BEFORE each rename attempt.
			entryBytes := spec.Size
			if spec.IsDir {
				entryBytes = p.bytes
			}
			specCopy := spec
			memberIdx := idx
			specCopy.beforeRenameAttempt = func(attemptCtx context.Context, dstName string) error {
				if err := attemptCtx.Err(); err != nil {
					return err
				}
				moveIntent := object{
					"schema":      purgeLogSchema,
					"phase":       "planned-move",
					"batch_id":    batchID,
					"timestamp":   timestamp(o.now().UTC()),
					"actor":       actor,
					"sink":        sink.Name(),
					"bundle_id":   p.target.ID,
					"digest":      p.target.Digest,
					"source":      fsDecode(specCopy.SourcePath),
					"destination": dstName,
					"bytes":       jsonNumberInt64(entryBytes),
				}
				encoded, encErr := encodeJSON(attemptCtx, moveIntent, false)
				if encErr != nil {
					return encErr
				}
				if o.auditAppendFault != nil {
					if ferr := o.auditAppendFault("planned-move"); ferr != nil {
						return ferr
					}
				}
				if err := appendPurgeAuditLog(attemptCtx, stateAnchor, *o.UID, encoded); err != nil {
					return err
				}
				if o.afterPlannedMove != nil {
					o.afterPlannedMove(p.target.ID, specCopy.SourcePath, dstName)
				}
				return nil
			}

			// Airtight per-attempt reverifyBeforeRename hook: runs IMMEDIATELY
			// AFTER beforeRenameAttempt WAL fsync and right BEFORE renameFn (on
			// EVERY attempt, including every collision retry and EVERY member of
			// a file-group!).
			var activeAttemptSnap lsofSnapshot
			specCopy.reverifyBeforeRename = func(_ string, attemptSpec *PurgeTargetSpec) (*dirAnchor, error) {
				attemptCtx, attemptCancel := phase2ReserveCtx(ctx)
				defer attemptCancel()
				if err := attemptCtx.Err(); err != nil {
					return nil, err
				}
				// 1. Run ensureLsof FIRST to obtain a fresh <= 2s snapshot.
				attemptSnap, alerr := ensureLsof(attemptCtx, lsofDirty)
				if alerr != nil {
					return nil, &purgeGateError{code: "process-check-unavailable", msg: "live open-file process check failed; refusing move (fail-closed)"}
				}
				// 2. Re-verify live Git tracking + live Git lockfiles for THIS
				// bundle or individual file-group member AFTER lsof.
				var gitBundle object
				var gitTargetPath, gitKind string
				var gitIDs map[dirIdentity]bool
				if specCopy.IsDir {
					gitBundle = p.bundle
					gitTargetPath = p.rawBundlePath
					gitKind = "directory"
					gitIDs = preIdentities
				} else {
					singleMembers := []any{}
					if memberIdx < len(rawMembers) {
						singleMembers = []any{rawMembers[memberIdx]}
					}
					gitBundle = object{
						"project": p.bundle["project"],
						"members": singleMembers,
					}
					gitTargetPath = specCopy.SourcePath
					gitKind = "files"
					gitIDs = map[dirIdentity]bool{{dev: specCopy.Dev, ino: specCopy.Ino}: true}
				}
				attemptRepo, aGitCode, aGitMsg := verifyLiveGitSafety(attemptCtx, gitBundle, gitTargetPath, gitKind, gitIDs, c.seconds, o)
				if aGitCode != "" {
					return nil, &purgeGateError{code: aGitCode, msg: aGitMsg}
				}
				if o.afterGitVerify != nil {
					o.afterGitVerify(p.target.ID)
				}
				if attemptRepo != "" {
					if err := verifyGitLockfiles(attemptRepo, *o.UID); err != nil {
						return nil, &purgeGateError{code: "repo-git-locked", msg: "active Git lockfile detected in enclosing repository"}
					}
				}
				// 3. Fail closed immediately if Git + lockfile checks aged the
				// lsof snapshot past 2s; NEVER refresh lsof after Git without
				// re-running Git!
				if o.now().UTC().Sub(attemptSnap.startedAt) > maxProcessSnapshotAge {
					return nil, &purgeGateError{code: "process-check-unavailable", msg: "live open-file snapshot aged past 2s during Git verification; refusing move (fail-closed)"}
				}
				activeAttemptSnap = attemptSnap
				// 4. Re-open fresh source ancestry from authorized scan root
				// (O_NOFOLLOW) and (for directory bundles) re-run full recursive
				// O_NOFOLLOW directory walk + post-walk parent ancestry re-verify!
				if specCopy.IsDir {
					attemptPlan, aFSCode, aFSMsg := verifyLiveBundleFilesystem(attemptCtx, p.bundle, p.rawBundlePath, matchedRoot, c, protectedRoots, targetUID, o.afterDirWalk)
					if aFSCode != "" {
						return nil, &purgeGateError{code: aFSCode, msg: aFSMsg}
					}
					if !req.OverrideCooldown && o.now().UTC().Sub(time.Unix(0, attemptPlan.newestNS)) < purgeCooldown {
						attemptPlan.Close()
						return nil, &purgeGateError{code: "recently-modified", msg: "bundle was modified within the last 5 minutes; wait or explicitly override cooldown"}
					}
					if err := attemptCtx.Err(); err != nil {
						attemptPlan.Close()
						return nil, err
					}
					// Pure clock + in-memory check (zero I/O between final walk and verifyEntryBeforeMove).
					if o.now().UTC().Sub(attemptSnap.startedAt) > maxProcessSnapshotAge {
						attemptPlan.Close()
						return nil, &purgeGateError{code: "process-check-unavailable", msg: "live open-file snapshot expired during final directory walk; refusing move (fail-closed)"}
					}
					if attemptSnap.inUse("directory", p.rawBundlePath, attemptPlan.targets, attemptPlan.identities) {
						attemptPlan.Close()
						return nil, &purgeGateError{code: "target-in-use", msg: "a running process currently holds an open file or working directory inside this target"}
					}
					if len(attemptPlan.targets) != 1 || attemptPlan.targets[0].parentAnchor == nil {
						attemptPlan.Close()
						return nil, &purgeGateError{code: "bundle-changed-since-scan", msg: "missing verified directory parent anchor"}
					}
					freshAnchor := attemptPlan.targets[0].parentAnchor
					if attemptSpec != nil {
						attemptSpec.expectedDirs = attemptPlan.targets[0].expectedDirs
						attemptSpec.expectedDirMembers = attemptPlan.targets[0].expectedDirMembers
					}
					attemptPlan.anchors = nil
					attemptPlan.targets[0].parentAnchor = nil
					return freshAnchor, nil
				}
				// Regular file (files or file-group member): verify in-memory lsof
				// match, then open fresh anchored parent from verified scan root.
				if attemptSnap.inUse("files", specCopy.SourcePath, []PurgeTargetSpec{specCopy}, gitIDs) {
					return nil, &purgeGateError{code: "target-in-use", msg: "a running process currently holds an open file or working directory inside this target"}
				}
				pa, paErr := openFreshMemberParent(specCopy.ParentPath, matchedRoot, c, protectedRoots, targetUID)
				if paErr != nil {
					code, msg := mapFilesystemErr(paErr)
					return nil, &purgeGateError{code: code, msg: msg}
				}
				if err := attemptCtx.Err(); err != nil {
					pa.Close()
					return nil, err
				}
				if o.now().UTC().Sub(attemptSnap.startedAt) > maxProcessSnapshotAge {
					pa.Close()
					return nil, &purgeGateError{code: "process-check-unavailable", msg: "live open-file snapshot expired before rename; refusing move (fail-closed)"}
				}
				return pa, nil
			}
			if o.afterMemberSweep != nil {
				specCopy.afterMemberSweep = func() {
					o.afterMemberSweep(p.rawBundlePath)
				}
			}
			if o.afterVerifyEntryBeforeMove != nil {
				specCopy.afterVerifyEntry = func() {
					o.afterVerifyEntryBeforeMove(p.target.ID, specCopy.SourcePath)
				}
			}
			// Zero-I/O final check immediately AFTER verifyEntryBeforeMove and
			// right BEFORE renameFn: confirm ctx deadline, post-move accounting
			// reserve, and 2s lsof bound.
			specCopy.assertFreshBeforeRename = func() error {
				if err := ctx.Err(); err != nil {
					return err
				}
				if anyFileMoved && postMoveReserveExceeded() {
					return context.DeadlineExceeded
				}
				if !activeAttemptSnap.startedAt.IsZero() && o.now().UTC().Sub(activeAttemptSnap.startedAt) > maxProcessSnapshotAge {
					return &purgeGateError{code: "process-check-unavailable", msg: "live open-file snapshot expired during final leaf check; refusing move (fail-closed)"}
				}
				return nil
			}
			specCopy.postMoveContext = func() context.Context {
				return getPostMoveCtx("verify")
			}

			if o.beforeMove != nil {
				if hookErr := o.beforeMove(p.target.ID, specCopy.SourcePath); hookErr != nil {
					moveErr = hookErr
					failedIdx = idx
					break
				}
			}
			moveCtx, moveCancel := phase2ReserveCtx(ctx)
			dstName, err := sink.MoveToTrash(moveCtx, specCopy)
			moveCancel()
			if err != nil {
				if errors.Is(err, errPostMoveIdentityAnomaly) {
					// STOP IMMEDIATELY: do NOT credit as moved, do NOT remove from
					// inventory or mark purged; record destination for audit receipt!
					anyFileMoved = true
					lsofDirty = true
					postMoveAnomaly = err
					anomalyDest = dstName
				} else if errors.Is(err, errPreMoveIntentFailed) {
					preMoveAuditAbortErr = err
				}
				moveErr = err
				failedIdx = idx
				break
			}
			anyFileMoved = true
			lsofDirty = true
			dests = append(dests, dstName)
			memberMoves = append(memberMoves, PurgeMemberMove{
				Source:      fsDecode(specCopy.SourcePath),
				Destination: dstName,
				Bytes:       entryBytes,
			})
			movedMemberPaths[specCopy.SourcePath] = true
			bundleMovedBytes += entryBytes
		}
		allSpecs := targetsToMove

		// If pre-move per-attempt intent failed before ANY file in the entire
		// batch moved, abort cleanly with ErrStateUnavailable.
		if preMoveAuditAbortErr != nil && !anyFileMoved {
			return PurgeResult{}, fmt.Errorf("%w: failed to write pre-move destination intent: %v", ErrStateUnavailable, preMoveAuditAbortErr)
		}

		if moveErr != nil {
			code, msg := mapMoveErr(moveErr)
			if errors.Is(moveErr, errPostMoveIdentityAnomaly) {
				// Anomaly on this item: record exact Trash destination path in
				// AnomalyDestinations + Destinations, NEVER credit mismatched item
				// in moved_count/moved_files/moved_bytes, NEVER mark bundle purged
				// or remove from inventory!
				var anomalyDests []string
				if anomalyDest != "" {
					dests = append(dests, anomalyDest)
					fullTrashPath := anomalyDest
					if !filepath.IsAbs(anomalyDest) && trashDir != "" {
						fullTrashPath = filepath.Join(trashDir, anomalyDest)
					}
					anomalyDests = append(anomalyDests, fsDecode(fullTrashPath))
				}
				if len(memberMoves) > 0 {
					var refusedMembers []PurgeMemberRefusal
					if failedIdx >= 0 && failedIdx < len(allSpecs) {
						refusedMembers = append(refusedMembers, PurgeMemberRefusal{
							Source:    fsDecode(allSpecs[failedIdx].SourcePath),
							Bytes:     allSpecs[failedIdx].Size,
							ErrorCode: code,
							Message:   msg,
						})
						for rem := failedIdx + 1; rem < len(allSpecs); rem++ {
							refusedMembers = append(refusedMembers, PurgeMemberRefusal{
								Source:    fsDecode(allSpecs[rem].SourcePath),
								Bytes:     allSpecs[rem].Size,
								ErrorCode: "batch-halted-after-anomaly",
								Message:   "not moved because an earlier item failed post-move identity verification",
							})
						}
					}
					results[p.index].Outcome = "partial"
					results[p.index].ErrorCode = code
					results[p.index].Message = msg
					results[p.index].MovedFiles = len(memberMoves)
					results[p.index].MovedBytes = bundleMovedBytes
					results[p.index].Destinations = dests
					results[p.index].AnomalyDestinations = anomalyDests
					results[p.index].MovedMembers = memberMoves
					results[p.index].RefusedMembers = refusedMembers
					partialCount++
					movedFiles += len(memberMoves)
					movedBytes += bundleMovedBytes
				} else {
					results[p.index].Outcome = "refused"
					results[p.index].ErrorCode = code
					results[p.index].Message = msg
					if len(dests) > 0 {
						results[p.index].Destinations = dests
					}
					if len(anomalyDests) > 0 {
						results[p.index].AnomalyDestinations = anomalyDests
					}
				}
				// Mark all remaining prepared bundles halted immediately.
				for remIdx := pi + 1; remIdx < len(prepared); remIdx++ {
					remP := prepared[remIdx]
					results[remP.index].Outcome = "refused"
					results[remP.index].ErrorCode = "batch-halted-after-anomaly"
					results[remP.index].Message = "not moved because an earlier item failed post-move identity verification"
				}
				break
			}
			if len(memberMoves) > 0 {
				var refusedMembers []PurgeMemberRefusal
				if failedIdx >= 0 && failedIdx < len(allSpecs) {
					if !movedMemberPaths[allSpecs[failedIdx].SourcePath] {
						refusedMembers = append(refusedMembers, PurgeMemberRefusal{
							Source:    fsDecode(allSpecs[failedIdx].SourcePath),
							Bytes:     allSpecs[failedIdx].Size,
							ErrorCode: code,
							Message:   msg,
						})
					}
					for rem := failedIdx + 1; rem < len(allSpecs); rem++ {
						refusedMembers = append(refusedMembers, PurgeMemberRefusal{
							Source:    fsDecode(allSpecs[rem].SourcePath),
							Bytes:     allSpecs[rem].Size,
							ErrorCode: "aborted-after-sibling-error",
							Message:   "not moved because an earlier member in this bundle failed",
						})
					}
				}
				if p.bundleKind == "file-group" && len(movedMemberPaths) < len(allSpecs) {
					partialFileGroupRemaining[p.target.ID] = movedMemberPaths
					partialMemberMoves[p.target.ID] = memberMoves
				} else {
					movedIDs[p.target.ID] = memberMoves
				}
				movedFileCount := len(memberMoves)
				if p.bundleKind == "directory" {
					movedFileCount = p.files
				}
				results[p.index].Outcome = "partial"
				results[p.index].ErrorCode = code
				results[p.index].Message = msg
				results[p.index].MovedFiles = movedFileCount
				results[p.index].MovedBytes = bundleMovedBytes
				results[p.index].Destinations = dests
				results[p.index].MovedMembers = memberMoves
				results[p.index].RefusedMembers = refusedMembers
				partialCount++
				movedFiles += movedFileCount
				movedBytes += bundleMovedBytes
				continue
			}
			results[p.index].Outcome = "refused"
			results[p.index].ErrorCode = code
			results[p.index].Message = msg
			continue
		}

		results[p.index].Outcome = "moved"
		results[p.index].MovedFiles = p.files
		results[p.index].MovedBytes = p.bytes
		results[p.index].Destinations = dests
		results[p.index].MovedMembers = memberMoves
		movedIDs[p.target.ID] = memberMoves
		movedCount++
		movedFiles += p.files
		movedBytes += p.bytes
	}

	refusedCount = 0
	for _, r := range results {
		if r.Outcome == "refused" {
			refusedCount++
		}
	}

	summaryText := formatPurgeSummary(movedCount, partialCount, movedFiles, movedBytes, false)
	out := PurgeResult{
		Schema:       purgeSchema,
		BatchID:      batchID,
		Timestamp:    timestamp(now),
		Actor:        actor,
		Sink:         sink.Name(),
		DryRun:       false,
		MovedCount:   movedCount,
		PartialCount: partialCount,
		MovedFiles:   movedFiles,
		MovedBytes:   movedBytes,
		RefusedCount: refusedCount,
		Summary:      summaryText,
		Results:      results,
	}

	// Phase 3: Disconnect-resilient post-move accounting sharing the SAME
	// bounded post-move deadline as post-move fsyncs and Trash verification.
	// Use getPostMoveCtx("accounting") whenever Phase 3 writes the completed
	// audit entry so a request deadline expiring during final pre-rename
	// verification still records the completed audit line and returns the
	// request-timeout receipt cleanly.
	postCtx := getPostMoveCtx("accounting")

	auditBundles := make([]any, 0, len(results))
	for _, r := range results {
		movedArr := make([]any, 0, len(r.MovedMembers))
		for _, mm := range r.MovedMembers {
			movedArr = append(movedArr, object{
				"source":      mm.Source,
				"destination": mm.Destination,
				"bytes":       jsonNumberInt64(mm.Bytes),
			})
		}
		refusedArr := make([]any, 0, len(r.RefusedMembers))
		for _, rm := range r.RefusedMembers {
			refusedArr = append(refusedArr, object{
				"source":     rm.Source,
				"bytes":      jsonNumberInt64(rm.Bytes),
				"error_code": rm.ErrorCode,
				"message":    rm.Message,
			})
		}
		entry := object{
			"id":                   r.ID,
			"path":                 fsDecode(r.Path),
			"kind":                 r.Kind,
			"digest":               r.Digest,
			"files":                num(r.Files),
			"bytes":                jsonNumberInt64(r.Bytes),
			"moved_files":          num(r.MovedFiles),
			"moved_bytes":          jsonNumberInt64(r.MovedBytes),
			"choice":               r.Choice,
			"reason":               r.Reason,
			"destinations":         stringsArray(r.Destinations),
			"anomaly_destinations": stringsArray(r.AnomalyDestinations),
			"moved_members":        movedArr,
			"refused_members":      refusedArr,
			"outcome":              r.Outcome,
			"error_code":           r.ErrorCode,
		}
		auditBundles = append(auditBundles, entry)
	}
	auditLineObj := object{
		"schema":        purgeLogSchema,
		"phase":         "completed",
		"batch_id":      batchID,
		"timestamp":     timestamp(now),
		"actor":         actor,
		"sink":          sink.Name(),
		"moved_count":   num(movedCount),
		"partial_count": num(partialCount),
		"moved_files":   num(movedFiles),
		"moved_bytes":   jsonNumberInt64(movedBytes),
		"refused_count": num(refusedCount),
		"summary":       summaryText,
		"bundles":       auditBundles,
	}
	if postMoveAnomaly != nil {
		auditLineObj["anomaly"] = postMoveAnomaly.Error()
	}
	auditBytes, err := encodeJSON(postCtx, auditLineObj, false)
	if err != nil {
		if anyFileMoved {
			return out, &PublicationError{
				FilesMoved:          true,
				SupersededInventory: invInfo,
				Failed:              "purge-log.jsonl",
				Err:                 err,
			}
		}
		return out, fmt.Errorf("%w: %v", ErrStateUnavailable, err)
	}
	if o.auditAppendFault != nil {
		if ferr := o.auditAppendFault("completed"); ferr != nil {
			if anyFileMoved {
				return out, &PublicationError{
					FilesMoved:          true,
					SupersededInventory: invInfo,
					Failed:              "purge-log.jsonl",
					Err:                 ferr,
				}
			}
			return out, fmt.Errorf("%w: failed to write purge-log.jsonl: %v", ErrStateUnavailable, ferr)
		}
	}
	if err := appendPurgeAuditLog(postCtx, stateAnchor, *o.UID, auditBytes); err != nil {
		if anyFileMoved {
			return out, &PublicationError{
				FilesMoved:          true,
				SupersededInventory: invInfo,
				Failed:              "purge-log.jsonl",
				Err:                 err,
			}
		}
		return out, fmt.Errorf("%w: failed to write purge-log.jsonl: %v", ErrStateUnavailable, err)
	}

	// Only rewrite decisions.json / inventory.json / report.html when at least
	// one verified bundle or partial file-group actually moved cleanly.
	if len(movedIDs) == 0 && len(partialFileGroupRemaining) == 0 {
		if postMoveAnomaly != nil {
			return out, &PublicationError{
				FilesMoved:          true,
				DecisionsCommitted:  false,
				InventoryCommitted:  false,
				SupersededInventory: invInfo,
				Failed:              "post-move-identity",
				Err:                 postMoveAnomaly,
			}
		}
		if preMoveAuditAbortErr != nil && anyFileMoved {
			return out, &PublicationError{
				FilesMoved:          true,
				SupersededInventory: invInfo,
				Failed:              "purge-log.jsonl",
				Err:                 preMoveAuditAbortErr,
			}
		}
		return out, nil
	}

	decisions["schema"] = decisionSchema
	for id, moves := range movedIDs {
		rec := obj(records[id])
		if rec == nil {
			continue
		}
		dests := make([]string, 0, len(moves))
		movedArr := make([]any, 0, len(moves))
		for _, mm := range moves {
			dests = append(dests, mm.Destination)
			movedArr = append(movedArr, object{
				"source":      mm.Source,
				"destination": mm.Destination,
				"bytes":       jsonNumberInt64(mm.Bytes),
			})
		}
		rec["purged"] = object{
			"batch_id":      batchID,
			"timestamp":     timestamp(now),
			"sink":          sink.Name(),
			"destinations":  stringsArray(dests),
			"moved_members": movedArr,
		}
		records[id] = rec
	}

	remainingBundles := make([]any, 0, len(arr(inventory["bundles"])))
	for _, v := range arr(inventory["bundles"]) {
		b := obj(v)
		id := text(b["id"])
		if _, wasMoved := movedIDs[id]; wasMoved {
			continue
		}
		if movedSet, isPartial := partialFileGroupRemaining[id]; isPartial {
			keptMembers := make([]any, 0, len(arr(b["members"])))
			unique := map[string]any{}
			types := object{}
			for _, mv := range arr(b["members"]) {
				m := obj(mv)
				mp, _ := fsEncode(text(m["path"]))
				if movedSet[mp] {
					continue
				}
				keptMembers = append(keptMembers, m)
				unique[physicalKey(m)] = m["size"]
				t := text(m["type"])
				if types[t] == nil {
					types[t] = num(0)
				}
				types[t] = num(intValue(types[t]) + 1)
			}
			if len(keptMembers) == 0 {
				continue
			}
			copied := clone(b)
			copied["members"] = keptMembers
			copied["files"] = num(len(keptMembers))
			copied["bytes"] = physicalSum(unique)
			copied["types"] = types
			if newDig, derr := digest(postCtx, keptMembers); derr == nil {
				copied["metadata_digest"] = newDig
			}
			remainingBundles = append(remainingBundles, copied)
			// Mark record with partial_purge metadata; reconcileExisting below
			// also detects the updated metadata_digest and marks it stale so
			// remaining unmoved members require fresh human review.
			if rec := obj(records[id]); rec != nil {
				if moves := partialMemberMoves[id]; len(moves) > 0 {
					movedArr := make([]any, 0, len(moves))
					for _, mm := range moves {
						movedArr = append(movedArr, object{
							"source":      mm.Source,
							"destination": mm.Destination,
							"bytes":       jsonNumberInt64(mm.Bytes),
						})
					}
					rec["partial_purge"] = object{
						"batch_id":      batchID,
						"timestamp":     timestamp(now),
						"sink":          sink.Name(),
						"moved_members": movedArr,
					}
					records[id] = rec
				}
			}
			continue
		}
		remainingBundles = append(remainingBundles, b)
	}
	inventory["bundles"] = remainingBundles
	recalculateInventoryTotals(inventory)

	if err := reconcileExisting(postCtx, inventory, decisions, now); err != nil {
		return out, &PublicationError{
			FilesMoved:          true,
			SupersededInventory: invInfo,
			Failed:              "reconcile",
			Err:                 err,
		}
	}
	if o.publish == nil {
		o.publish = func(ctx context.Context, p string, data []byte) error {
			return stateAnchor.atomicWriteChecked(ctx, filepath.Base(p), data, o.fault, nil)
		}
	}
	if err := publishState(postCtx, state, inventory, decisions, prevDecisionsRaw, hadPrevDecisions, o); err != nil {
		var pubErr *PublicationError
		if errors.As(err, &pubErr) {
			pubErr.FilesMoved = true
			if !pubErr.InventoryCommitted {
				pubErr.SupersededInventory = invInfo
			}
			return out, pubErr
		}
		return out, &PublicationError{
			FilesMoved:          true,
			SupersededInventory: invInfo,
			Failed:              "state",
			Err:                 err,
		}
	}
	if postMoveAnomaly != nil {
		// Force caller/UI to treat inventory as superseded and rescan/reconcile
		// after a post-move identity anomaly, even if earlier verified bundles
		// were published.
		curInvInfo := invInfo
		if freshInfo, serr := lstatAnchoredFileInfo(stateAnchor, "inventory.json"); serr == nil {
			curInvInfo = freshInfo
		}
		return out, &PublicationError{
			FilesMoved:          true,
			DecisionsCommitted:  true,
			InventoryCommitted:  false,
			SupersededInventory: curInvInfo,
			Failed:              "post-move-identity",
			Err:                 postMoveAnomaly,
		}
	}
	if preMoveAuditAbortErr != nil {
		curInvInfo := invInfo
		if freshInfo, serr := lstatAnchoredFileInfo(stateAnchor, "inventory.json"); serr == nil {
			curInvInfo = freshInfo
		}
		return out, &PublicationError{
			FilesMoved:          true,
			DecisionsCommitted:  true,
			InventoryCommitted:  false,
			SupersededInventory: curInvInfo,
			Failed:              "purge-log.jsonl",
			Err:                 preMoveAuditAbortErr,
		}
	}

	return out, nil
}

func jsonNumberInt64(v int64) json.Number {
	return json.Number(strconv.FormatInt(v, 10))
}

func mapMoveErr(err error) (string, string) {
	var ge *purgeGateError
	if errors.As(err, &ge) {
		return ge.code, ge.msg
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "request-timeout", "request execution time budget expired before this item moved"
	case errors.Is(err, context.Canceled):
		return "request-cancelled", "request was cancelled before this item moved"
	case errors.Is(err, ErrCrossVolume):
		return "cross-volume-refused", "refused cross-volume move to Trash (no copy-then-delete fallback)"
	case errors.Is(err, ErrAtomicRenameUnsupported):
		return "trash-atomic-rename-unsupported", "atomic no-replace rename to Trash is unsupported on this build or filesystem"
	case errors.Is(err, errPostMoveIdentityAnomaly):
		return "post-move-identity-mismatch", fmt.Sprintf("moved Trash entry failed post-move identity verification: %v", err)
	case errors.Is(err, errTargetInUse):
		return "target-in-use", "a running process currently holds an open file or working directory inside this target"
	case errors.Is(err, errProcessCheckFailed):
		return "process-check-unavailable", "live open-file process check failed; refusing move (fail-closed)"
	case errors.Is(err, errPreMoveIntentFailed):
		return "pre-move-intent-failed", fmt.Sprintf("could not record pre-move destination intent in purge-log.jsonl: %v", err)
	case errors.Is(err, errTargetSymlink):
		return "target-symlink", "symlink swap detected immediately before move"
	case errors.Is(err, errHardLinkRefused):
		return "hard-link-refused", "hard link detected immediately before move"
	case errors.Is(err, errUIDMismatch):
		return "uid-mismatch", "ownership mismatch detected immediately before move"
	case errors.Is(err, errBundleChanged):
		return "bundle-changed-since-scan", "target changed immediately before move"
	default:
		return "purge-move-failed", fmt.Sprintf("could not move target to Trash: %v", err)
	}
}

func verifyPurgePathPolicy(b object, rawBundlePath, resolvedHome string, c config, protectedRoots []string) (rootSpec, string, string) {
	kind := text(b["kind"])
	// Check ancestor segments above root with safeEntry.
	for _, seg := range strings.Split(strings.TrimPrefix(rawBundlePath, "/"), "/") {
		if seg != "" && !safeEntry(seg) {
			return rootSpec{}, "refuse-disqualified-member", "bundle path intersects a sensitive location"
		}
	}
	// Check protection on bundlePath itself.
	if protectedReason(rawBundlePath, c.protected) != "" {
		return rootSpec{}, "path-protected", "bundle path is protected or owner-managed"
	}
	for _, prot := range protectedRoots {
		if pathmatch.Contains(prot, rawBundlePath) {
			return rootSpec{}, "path-protected", "bundle lies inside a protected or state location"
		}
		if kind == "directory" && pathmatch.Contains(rawBundlePath, prot) {
			return rootSpec{}, "path-protected", "directory bundle encloses a protected or state location"
		}
	}

	members := arr(b["members"])
	memberPaths := make([]string, 0, len(members))
	for _, mv := range members {
		m := obj(mv)
		mp, err := fsEncode(text(m["path"]))
		if err != nil || !filepath.IsAbs(mp) || filepath.Clean(mp) != mp || mp == "/" {
			return rootSpec{}, "path-outside-root", "member path is not a clean absolute path"
		}
		if pathmatch.Equal(mp, resolvedHome) {
			return rootSpec{}, "path-protected", "member cannot target home directory"
		}
		for _, seg := range strings.Split(strings.TrimPrefix(mp, "/"), "/") {
			if seg != "" && !safeEntry(seg) {
				return rootSpec{}, "refuse-disqualified-member", "member path intersects a sensitive location"
			}
		}
		if protectedReason(mp, c.protected) != "" {
			return rootSpec{}, "path-protected", "member lies in a protected or owner-managed location"
		}
		for _, prot := range protectedRoots {
			if pathmatch.Contains(prot, mp) {
				return rootSpec{}, "path-protected", "member lies inside a protected or state location"
			}
		}
		memberPaths = append(memberPaths, mp)
	}

	// Unconditionally exclude ALL configured scan roots (including nested ones):
	// never purge a configured scan root itself, and never purge a directory
	// bundle that encloses any configured scan root.
	for _, r := range c.roots {
		if kind == "directory" {
			if pathmatch.Equal(rawBundlePath, r.path) {
				return rootSpec{}, "path-protected", "refusing to purge a configured scan root directory"
			}
			if pathmatch.Contains(rawBundlePath, r.path) {
				return rootSpec{}, "path-protected", "directory bundle encloses a configured scan root"
			}
		} else if kind == "files" && pathmatch.Equal(rawBundlePath, r.path) {
			return rootSpec{}, "path-protected", "refusing to purge a configured scan root"
		}
		for _, mp := range memberPaths {
			if pathmatch.Equal(mp, r.path) {
				return rootSpec{}, "path-protected", "member targets a configured scan root"
			}
		}
	}

	// Match an authorized non-protected scan root.
	var matched *rootSpec
	for i := range c.roots {
		r := c.roots[i]
		if r.mode == "protected" {
			continue
		}
		if kind == "directory" {
			if r.mode == "shallow" {
				continue
			}
			rel, ok := pathmatch.Relative(r.path, rawBundlePath)
			if !ok || rel == "" || rel == "." {
				continue
			}
			allInside := true
			for _, mp := range memberPaths {
				mrel, mok := pathmatch.Relative(r.path, mp)
				if !mok || mrel == "" || mrel == "." {
					allInside = false
					break
				}
			}
			if allInside {
				matched = &r
				break
			}
			continue
		}
		if kind == "files" {
			rel, ok := pathmatch.Relative(r.path, rawBundlePath)
			if !ok || rel == "" || rel == "." {
				continue
			}
			if r.mode == "shallow" && strings.Contains(rel, "/") {
				continue
			}
		} else {
			if !pathmatch.Contains(r.path, rawBundlePath) {
				continue
			}
		}
		allInside := true
		for _, mp := range memberPaths {
			mrel, mok := pathmatch.Relative(r.path, mp)
			if !mok || mrel == "" || mrel == "." {
				allInside = false
				break
			}
			if r.mode == "shallow" && strings.Contains(mrel, "/") {
				allInside = false
				break
			}
		}
		if allInside {
			matched = &r
			break
		}
	}
	if matched == nil {
		return rootSpec{}, "path-outside-root", "target lies outside authorized non-protected scan roots"
	}

	// Rule-level disqualifiers (refuseWhenPresent) on every path component
	// strictly inside the matched scan root.
	checkRelDisqualifiers := func(p string) bool {
		rel, ok := pathmatch.Relative(matched.path, p)
		if !ok || rel == "" || rel == "." {
			return false
		}
		for _, seg := range strings.Split(rel, "/") {
			if isPurgeDisqualifiedName(seg) {
				return true
			}
		}
		return false
	}
	if checkRelDisqualifiers(rawBundlePath) {
		return rootSpec{}, "refuse-disqualified-member", "bundle path contains a sensitive, credential, lock, or Git metadata name"
	}
	for _, mp := range memberPaths {
		if checkRelDisqualifiers(mp) {
			return rootSpec{}, "refuse-disqualified-member", "bundle contains a sensitive, credential, lock, or Git metadata member"
		}
	}
	// User-configured scan exclusions must also stop live purge of already-indexed
	// bundles or members before a rescan has occurred.
	checkRelExcluded := func(p string) bool {
		rel, ok := pathmatch.Relative(matched.path, p)
		if !ok || rel == "" || rel == "." {
			return false
		}
		for _, seg := range strings.Split(rel, "/") {
			if c.isExcluded(seg) {
				return true
			}
		}
		return false
	}
	if checkRelExcluded(rawBundlePath) {
		return rootSpec{}, "refuse-excluded-path", "bundle path matches a configured scan exclusion"
	}
	for _, mp := range memberPaths {
		if checkRelExcluded(mp) {
			return rootSpec{}, "refuse-excluded-path", "bundle contains a member matching a configured scan exclusion"
		}
	}
	return *matched, "", ""
}

func repoRelativeSlash(repo, target string) (string, bool) {
	if rel, err := filepath.Rel(repo, target); err == nil && rel != "." && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel) {
		return filepath.ToSlash(rel), true
	}
	if rel, ok := pathmatch.Relative(repo, target); ok && rel != "" && rel != "." {
		return filepath.ToSlash(rel), true
	}
	return "", false
}

func hasNonASCIIBytes(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return true
		}
	}
	return false
}

func relPathContains(dirRel, childRel string) bool {
	d := strings.Trim(dirRel, "/")
	c := strings.Trim(childRel, "/")
	if d == "" || c == "" {
		return false
	}
	if c == d || strings.EqualFold(c, d) {
		return true
	}
	if len(c) > len(d) && c[len(d)] == '/' && strings.EqualFold(c[:len(d)], d) {
		return true
	}
	return false
}

func gitIndexPathMatchesTarget(trackedPath, relTarget string, isDir bool) bool {
	tp := strings.Trim(trackedPath, "/")
	rt := strings.Trim(relTarget, "/")
	if tp == rt || strings.EqualFold(tp, rt) || pathmatch.Equal(tp, rt) {
		return true
	}
	if isDir {
		return relPathContains(rt, tp)
	}
	return false
}

func verifyLiveGitSafety(ctx context.Context, b object, rawBundlePath, bundleKind string, planIdentities map[dirIdentity]bool, seconds float64, o Options) (string, string, string) {
	checkDir := rawBundlePath
	if bundleKind == "files" {
		checkDir = filepath.Dir(rawBundlePath)
	}
	liveRepo, err := findNearestLiveGitRepo(ctx, checkDir)
	if err != nil {
		return "", "git-tracked-or-uncertain", "could not inspect enclosing Git repository status"
	}
	invProject, _ := fsEncode(text(b["project"]))
	if invProject != "" {
		if liveRepo == "" || !sameRepoProject(invProject, liveRepo) {
			return "", "git-tracked-or-uncertain", "enclosing Git repository changed since last scan"
		}
	}
	if liveRepo == "" {
		return "", "", ""
	}
	if bundleKind == "directory" && sameRepoProject(liveRepo, rawBundlePath) {
		return "", "path-protected", "refusing to purge a Git repository root"
	}
	if seconds <= 0 {
		seconds = float64(DefaultMaxSeconds)
	}
	cl := newClassifier(ctx, o.fs, o.now, o.now(), seconds, *o.UID, o.git)
	defer cl.Close()
	if err := cl.ensureRepoVerified(liveRepo); err != nil {
		return "", "git-tracked-or-uncertain", "Git repository integrity could not be verified live"
	}
	gitDirRes, err := cl.command(liveRepo, []string{"rev-parse", "--absolute-git-dir"}, nil)
	if err != nil || gitDirRes.code != 0 {
		return "", "git-tracked-or-uncertain", "Git directory metadata could not be verified live"
	}
	commonRes, err := cl.command(liveRepo, []string{"rev-parse", "--path-format=absolute", "--git-common-dir"}, nil)
	if err != nil || commonRes.code != 0 {
		return "", "git-tracked-or-uncertain", "Git common directory metadata could not be verified live"
	}
	a := bytes.Trim(gitDirRes.output, " \t\r\n\v\f")
	common := bytes.Trim(commonRes.output, " \t\r\n\v\f")
	if len(a) == 0 || len(common) == 0 || a[0] != '/' || common[0] != '/' {
		return "", "git-tracked-or-uncertain", "Git repository metadata is malformed"
	}
	if !bytes.Equal(a, common) {
		return "", "git-tracked-or-uncertain", "refusing purge inside a protected Git linked worktree"
	}
	trackedRes, err := cl.command(liveRepo, []string{"ls-files", "--cached", "-z"}, nil)
	if err != nil || trackedRes.code != 0 {
		return "", "git-tracked-or-uncertain", "live git ls-files --cached failed"
	}
	trackedSet, err := nulSet(trackedRes.output)
	if err != nil {
		return "", "git-tracked-or-uncertain", "malformed git ls-files --cached output"
	}

	memberRels := make([]string, 0, len(arr(b["members"])))
	for _, mv := range arr(b["members"]) {
		mp, err := fsEncode(text(obj(mv)["path"]))
		if err != nil {
			return "", "git-tracked-or-uncertain", "invalid member path for Git check"
		}
		relSlash, ok := repoRelativeSlash(liveRepo, mp)
		if !ok {
			return "", "git-tracked-or-uncertain", "member lies outside verified Git repository"
		}
		if trackedSet[relSlash] {
			return "", "git-tracked-or-uncertain", "bundle contains a Git-tracked file"
		}
		memberRels = append(memberRels, relSlash)
	}

	relDirSlash := ""
	if bundleKind == "directory" {
		var ok bool
		relDirSlash, ok = repoRelativeSlash(liveRepo, rawBundlePath)
		if !ok {
			return "", "git-tracked-or-uncertain", "directory bundle lies outside verified Git repository"
		}
	}

	// Compare BOTH exact/case-folded repo-relative path membership AND live
	// anchored (dev, ino) filesystem identity across Unicode/APFS aliases
	// (including NFC vs NFD normalization for both files and directory prefixes).
	anyTargetNonASCII := hasNonASCIIBytes(relDirSlash)
	for _, relSlash := range memberRels {
		if hasNonASCIIBytes(relSlash) {
			anyTargetNonASCII = true
			break
		}
	}
	for trackedPath := range trackedSet {
		if err := ctx.Err(); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return "", "request-timeout", "request execution time budget expired during live Git verification"
			}
			return "", "request-cancelled", "request was cancelled during live Git verification"
		}
		if bundleKind == "directory" && gitIndexPathMatchesTarget(trackedPath, relDirSlash, true) {
			return "", "git-tracked-or-uncertain", "directory bundle contains a Git-tracked entry in index (exact or case-folded alias)"
		}
		for _, relSlash := range memberRels {
			if err := ctx.Err(); err != nil {
				if errors.Is(err, context.DeadlineExceeded) {
					return "", "request-timeout", "request execution time budget expired during live Git verification"
				}
				return "", "request-cancelled", "request was cancelled during live Git verification"
			}
			if gitIndexPathMatchesTarget(trackedPath, relSlash, false) {
				if id, _, serr := statPathIdentity(filepath.Join(liveRepo, filepath.FromSlash(trackedPath))); serr != nil || planIdentities[id] {
					return "", "git-tracked-or-uncertain", "bundle contains a Git-tracked file (resolved inode or ambiguous case alias)"
				}
				return "", "git-tracked-or-uncertain", "bundle contains a case-folded alias of a Git-tracked file"
			}
		}
	}
	if err := verifyTrackedAliasesInRepo(ctx, liveRepo, trackedSet, planIdentities, anyTargetNonASCII); err != nil {
		return "", "git-tracked-or-uncertain", fmt.Sprintf("live Git alias check refused purge: %v", err)
	}
	return liveRepo, "", ""
}

func recalculateInventoryTotals(inventory object) {
	physical := map[string]any{}
	assigned := map[string]bool{}
	protectedCount := 0
	bundles := arr(inventory["bundles"])
	for _, v := range bundles {
		b := obj(v)
		if flag(b["protected"]) {
			protectedCount++
		}
		for _, mv := range arr(b["members"]) {
			m := obj(mv)
			physical[physicalKey(m)] = m["size"]
			assigned[text(m["path"])] = true
		}
	}
	inventory["totals"] = object{
		"files":             num(len(physical)),
		"bytes":             physicalSum(physical),
		"bundles":           num(len(bundles)),
		"protected_bundles": num(protectedCount),
	}
	if scan := obj(inventory["scan"]); scan != nil && scan["roots"] != nil {
		rootsOut := make([]any, 0, len(arr(scan["roots"])))
		for _, rv := range arr(scan["roots"]) {
			r := clone(obj(rv))
			count := 0
			p, _ := fsEncode(text(r["path"]))
			for name := range assigned {
				raw, _ := fsEncode(name)
				if text(r["mode"]) == "shallow" {
					if filepath.Dir(raw) == p {
						count++
					}
				} else if within(raw, p) {
					count++
				}
			}
			r["files"] = num(count)
			rootsOut = append(rootsOut, r)
		}
		scan["roots"] = rootsOut
	}
}
