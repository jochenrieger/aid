// Package artifactscan implements the standalone metadata inventory and
// explicit private review workflow. Candidate contents are never opened.
package artifactscan

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jochenrieger/aid/internal/pathmatch"
)

const (
	rootSchema               = "agent-artifacts.roots/v1"
	inventorySchemaV1        = "agent-artifacts.inventory/v1"
	inventorySchema          = "agent-artifacts.inventory/v2"
	decisionSchemaV1         = "agent-artifacts.decisions/v1"
	decisionSchema           = "agent-artifacts.decisions/v2"
	assessmentSchema         = "agent-artifacts.assessment/v1"
	decisionBatchSchema      = "agent-artifacts.decision-batch/v1"
	assessmentBatchSchema    = "agent-artifacts.assessment-batch/v1"
	provenanceManifestSchema = "agent-artifacts.provenance/v1"
	provenanceManifestFile   = ".artifact.json"
	purgeSchema              = "agent-artifacts.purge/v1"
	purgeLogSchema           = "agent-artifacts.purge-log/v1"

	maxReasonBytes             = 1024
	maxStateStringBytes        = 64 << 10
	maxDurationSpecBytes       = 64
	maxBatchItems              = 200
	maxProvenanceManifestBytes = 4096
	maxPurposeBytes            = 512
	maxBranchNameBytes         = 256
	maxPurgeBatchItems         = 100
	maxBundleMembers           = 5000 // a longer file list is not stored, so AID cannot move that bundle
	sampleMembers              = 25   // files kept as examples when the list is shortened
	purgeCooldown              = 5 * time.Minute
	purgeLogRotateBytes        = 16 << 20
	lsofTimeout                = 5 * time.Second
	lsofOutputLimit            = 16 << 20
	maxProcessSnapshotAge      = 2 * time.Second
	postMoveTotalBudget        = 20 * time.Second
	postMoveAccountingReserve  = 5 * time.Second
)

var (
	// ErrStateLocked indicates another writer holds the state .lock flock.
	ErrStateLocked = errors.New("state-locked")
	// ErrNoInventory indicates no saved inventory exists yet.
	ErrNoInventory = errors.New("no-inventory")
	// ErrBundleNotFound indicates a requested bundle ID is absent from the current inventory.
	ErrBundleNotFound = errors.New("bundle-not-found")
	// ErrDigestMismatch indicates a caller's expected metadata_digest disagrees with the saved inventory.
	ErrDigestMismatch = errors.New("digest-mismatch")
	// ErrDecisionNotAllowed indicates the requested choice is refused by protection, tracked or completeness gates.
	ErrDecisionNotAllowed = errors.New("decision-not-allowed")
	// ErrInvalidDecision indicates a malformed or out-of-bounds decision payload.
	ErrInvalidDecision = errors.New("invalid-decision")
	// ErrUndoUnavailable indicates an undo request no longer matches the
	// bundle's current decision, or the decision has no recorded predecessor.
	ErrUndoUnavailable = errors.New("undo-unavailable")
	// ErrInvalidProject indicates a scoped project path failed confinement or repository verification.
	ErrInvalidProject = errors.New("invalid-project")
	// ErrConfigUnavailable indicates the roots configuration could not be safely read.
	ErrConfigUnavailable = errors.New("config-unavailable")
	// ErrStateUnavailable indicates the private state directory is unavailable or unsafe.
	ErrStateUnavailable = errors.New("state-unavailable")
	// ErrPartialPublication indicates decisions.json was already durably committed
	// or candidate files were already moved to Trash before a subsequent audit or
	// publication file (purge-log.jsonl, decisions.json, inventory.json or report.html) failed.
	ErrPartialPublication = errors.New("decisions-partially-published")
	// ErrPurgeUnavailable indicates reversible purge is unavailable on this platform or state.
	ErrPurgeUnavailable = errors.New("purge-unavailable")
	// ErrAtomicRenameUnsupported indicates the host/build cannot execute an
	// atomic non-overwriting rename (RENAME_EXCL / RENAME_NOREPLACE) into Trash.
	ErrAtomicRenameUnsupported = errors.New("trash-atomic-rename-unsupported")
	// ErrInvalidPurgeRequest indicates a malformed, unconfirmed or out-of-bounds purge request.
	ErrInvalidPurgeRequest = errors.New("invalid-purge-request")
	// ErrCrossVolume indicates a cross-volume move was refused without copy-then-delete.
	ErrCrossVolume = errors.New("cross-volume-refused")
	// ErrConfirmDigestMismatch indicates the CLI --confirm-digest disagrees with live eligible targets.
	ErrConfirmDigestMismatch = errors.New("confirm-digest-mismatch")
)

// PublicationError reports a state publication failure and whether files were
// already moved or decisions.json and inventory.json were already durably committed.
type PublicationError struct {
	DecisionsCommitted  bool
	InventoryCommitted  bool
	FilesMoved          bool
	SupersededInventory os.FileInfo
	Written             []string
	Failed              string
	Err                 error
}

func (e *PublicationError) Error() string {
	return fmt.Sprintf("publication stopped after [%s]; %s: %v", strings.Join(e.Written, ", "), e.Failed, e.Err)
}

func (e *PublicationError) Unwrap() error {
	if e.DecisionsCommitted || e.FilesMoved {
		return errors.Join(ErrPartialPublication, e.Err)
	}
	return e.Err
}

func set(s string) map[string]bool {
	m := map[string]bool{}
	for _, v := range strings.Fields(s) {
		m[v] = true
	}
	return m
}

var modes = set("discover bundles shallow protected")
var canonicalChoices = set("ephemeral task keep preserve defer")
var choices = set("ephemeral task keep preserve defer cleanup-candidate")
var lifecycleStates = set("needs_review purge_ready expiring_soon active_task kept preserve deferred protected")
var staleReasons = set("members-added members-removed member-modified bundle-absent scan-incomplete bundle-protected")
var assessmentLifespans = set("ephemeral task keep preserve defer review")
var listScopes = set("needs-review purge-ready task keep protected all")
var recreations = set("verified-deterministic programmatically-repeatable recoverable-copy unique-or-unknown")
var evidence = set("project-source tool-event assistant-report user-judgment filename-inference no-evidence")
var bundleKinds = set("files file-group directory protected")
var signalCategories = set("screenshots recordings scripts playwright runtime-logs task-bundle temp mixed")
var signalGitSummaries = set("all-untracked all-ignored mixed-untracked-ignored has-tracked outside-repo uncertain")
var signalLifespans = set("ephemeral task review protected")
var provenanceSources = set("agent-tmp-layout manifest register")
var provenanceLifespans = set("ephemeral task keep")
var branchStatuses = set("open merged-or-gone unknown")
var worktreeStatuses = set("registered orphaned unknown")
var harnessBucketKinds = set("bucket worktrees brain shared-temp")
var prune = set(".git node_modules vendor .venv venv __pycache__ .next .browsers build dist .cache .ddev .pnpm-store .pytest_cache .ruff_cache .phpunit.cache .nuxt .svelte-kit .turbo .parcel-cache target coverage")
var sensitive = set(".ssh .aws .gnupg .config .keychain credentials credentials.json settings.json auth.json")
var artifactDirs = set("artifacts .artifacts outputs output screenshots test-results playwright-report tmp .tmp generated generated_images visualizations .agent-output .agent-runtime runs _temp .playwright-cli .playwright-mcp .agent-tmp .agent-scratch .runtime")
var collections = set(".agent-runtime runs .agent-tmp test-results tmp .tmp")
var mediaExtensions = set(".png .jpg .jpeg .webp .gif .svg .mp4 .webm .mov .har .trace .pdf .html")
var scriptDumpExtensions = set(".mjs .js .ts .py .sh .bash .zsh .sql .log .tmp .jsonl .md")
var extensions = set(".py .sh .bash .zsh .js .mjs .ts .sql .log .tmp .jsonl .png .jpg .jpeg .webp .gif .svg .mp4 .webm .mov .har .trace .pdf .html")
var narrow = set(".sql .log .tmp .png .jpg .jpeg .webp .gif .mp4 .webm .mov .har .trace .pdf")
var scratchDirNames = set("scratch temp _temp tmp .tmp debug verify verification playwright captures capture screenshots screenshot traces trace artifact artifacts .artifacts test-results playwright-report .playwright-cli .playwright-mcp .agent-tmp .agent-scratch .agent-output .agent-runtime .runtime outputs output runs generated generated_images visualizations")
var tempVerificationPrefixes = []string{"tmp", "scratch", "debug", "verify", "check-", "check_", "capture", "screenshot", "probe", "test-", "test_"}
var zipArtifactKeywords = []string{"trace", "playwright", "scratch", "tmp", "temp", "debug", "verify", "verification", "capture", "screenshot", "artifact"}
var gitKinds = []string{"tracked", "ignored", "untracked", "not_repo", "unknown"}
var assessmentKeys = []string{"purpose", "value", "recreation", "basis", "evidence_kind", "source"}

func normalizeChoice(raw string) (string, bool) {
	if raw == "cleanup-candidate" {
		return "ephemeral", true
	}
	if canonicalChoices[raw] {
		return raw, true
	}
	return "", false
}

func defaultDecisionReason(choice string) string {
	switch choice {
	case "ephemeral":
		return "Marked Ephemeral in Artifacts"
	case "task":
		return "Marked Task in Artifacts"
	case "keep":
		return "Marked Keep in Artifacts"
	case "preserve":
		return "Marked Archive in Artifacts"
	case "defer":
		return "Deferred in Artifacts"
	default:
		return "Recorded in Artifacts"
	}
}

// parseDurationSpec parses bounded TTL or revisit durations in "<N>h" (1..8760)
// or "<N>d" (1..365) form.
func parseDurationSpec(raw string) (time.Duration, error) {
	if len(raw) > maxDurationSpecBytes {
		return 0, fmt.Errorf("duration exceeds %d bytes", maxDurationSpecBytes)
	}
	if len(raw) < 2 {
		return 0, fmt.Errorf("duration must be <N>h or <N>d: %q", raw)
	}
	unit := raw[len(raw)-1]
	numStr := raw[:len(raw)-1]
	for i := 0; i < len(numStr); i++ {
		if numStr[i] < '0' || numStr[i] > '9' {
			return 0, fmt.Errorf("duration must be <N>h or <N>d: %q", raw)
		}
	}
	n, err := strconv.Atoi(numStr)
	if err != nil {
		return 0, fmt.Errorf("duration out of range: %q", raw)
	}
	switch unit {
	case 'h':
		if n < 1 || n > 365*24 {
			return 0, fmt.Errorf("hour duration must be between 1h and 8760h: %q", raw)
		}
		return time.Duration(n) * time.Hour, nil
	case 'd':
		if n < 1 || n > 365 {
			return 0, fmt.Errorf("day duration must be between 1d and 365d: %q", raw)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	default:
		return 0, fmt.Errorf("duration must end with h or d: %q", raw)
	}
}

// parseOlderThanSpec parses "<N>d" day thresholds (0..36500) for list --older-than.
func parseOlderThanSpec(raw string) (int, error) {
	if len(raw) > maxDurationSpecBytes {
		return 0, fmt.Errorf("--older-than exceeds %d bytes", maxDurationSpecBytes)
	}
	if len(raw) < 2 || raw[len(raw)-1] != 'd' {
		return 0, fmt.Errorf("--older-than must be <N>d: %q", raw)
	}
	numStr := raw[:len(raw)-1]
	for i := 0; i < len(numStr); i++ {
		if numStr[i] < '0' || numStr[i] > '9' {
			return 0, fmt.Errorf("--older-than must be <N>d: %q", raw)
		}
	}
	n, err := strconv.Atoi(numStr)
	if err != nil || n < 0 || n > 36500 {
		return 0, fmt.Errorf("--older-than days out of range: %q", raw)
	}
	return n, nil
}

// DecisionBranch captures repository branch context recorded with a decision.
type DecisionBranch struct {
	Repo       string `json:"repo"`
	BranchName string `json:"branch_name"`
	HeadOID    string `json:"head_oid"`
}

// DecisionInput is one validated decision write submitted through ApplyDecisions.
type DecisionInput struct {
	ID          string
	Digest      string
	Choice      string
	TTLDays     *int
	RevisitDays *int
	Reason      string
	Branch      *DecisionBranch
	// UndoOf is set only with Choice "undo": the date of the decision being
	// reverted. The write restores the decision that preceded it (or none).
	UndoOf string
}

// ApplyDecisionsRequest configures an atomic library-level decision write.
type ApplyDecisionsRequest struct {
	ConfigPath string
	StateDir   string
	Decisions  []DecisionInput
	Now        func() time.Time
}

// Options supplies explicit account defaults for embedding. Empty options use
// the current process account. The remaining seams are local to this package,
// so tests cannot accidentally substitute a different product platform layer.
type Options struct {
	Home                       string
	SharedTemp                 string
	UID                        *uint32
	Stdin                      io.Reader
	PurgeSink                  PurgeSink
	TrashDir                   string
	now                        func() time.Time
	fs                         candidateFS
	git                        gitCommand
	publish                    func(context.Context, string, []byte) error
	template                   *string
	fault                      func(string, string) error
	lsof                       func(context.Context, uint32) ([]byte, error)
	targetUID                  *uint32
	renameAt                   func(*dirAnchor, string, string, *dirAnchor, string, string) error
	beforeBundleReverify       func(bundleID string)
	beforeFinalMoveReverify    func(bundleID string)
	afterPlannedMove           func(bundleID, targetPath, dstName string)
	afterGitVerify             func(bundleID string)
	afterDirWalk               func(bundlePath string)
	afterMemberSweep           func(bundlePath string)
	afterVerifyEntryBeforeMove func(bundleID, targetPath string)
	onPostMoveContext          func(stage string, ctx context.Context)
	beforeMove                 func(bundleID, targetPath string) error
	auditAppendFault           func(phase string) error
}
type metadata struct {
	Mode     fs.FileMode
	UID      uint32
	Nlink    uint64
	Dev, Ino uint64
	Size, NS int64
	CtimeNS  int64
}
type directory interface {
	Read(int) ([]fs.DirEntry, error)
	Close() error
}
type anchoredWalker interface {
	LstatAt(ctx context.Context, segments []string, uid uint32) (metadata, bool, error)
	HasGitAncestor(ctx context.Context, segments []string, uid uint32) (bool, error)
	AnchoredFS(base string) candidateFS
	EvictDirs()
	Pause()
	Resume() error
	DirFile() *os.File
	AnchorInfo() os.FileInfo
	VerifyGitMarker(ctx context.Context, repo string, uid uint32) error
	VerifyGitToplevel(ctx context.Context, repo, topPath string, uid uint32) error
	Close() error
}
type candidateFS interface {
	Lstat(context.Context, string) (metadata, error)
	OpenDir(context.Context, string) (directory, error)
	OpenAnchor(context.Context, string) (anchoredWalker, error)
	OpenGitDir(context.Context, string, uint32) (*os.File, error)
	VerifyGitMarker(context.Context, string, uint32) error
	VerifyGitToplevel(context.Context, string, string, uint32) error
}
type systemFS struct{}

func (systemFS) Lstat(ctx context.Context, p string) (metadata, error) {
	if e := ctx.Err(); e != nil {
		return metadata{}, e
	}
	i, e := os.Lstat(p)
	if e != nil {
		return metadata{}, e
	}
	return fileMetadata(i)
}

type osDirectory struct{ *os.File }

func (d osDirectory) Read(n int) ([]fs.DirEntry, error) { return d.ReadDir(n) }
func (systemFS) OpenDir(ctx context.Context, p string) (directory, error) {
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	f, e := openDirectory(p)
	if e != nil {
		return nil, e
	}
	return osDirectory{f}, nil
}
func (systemFS) OpenAnchor(ctx context.Context, p string) (anchoredWalker, error) {
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	return openAnchoredWalker(p)
}
func (systemFS) OpenGitDir(ctx context.Context, repo string, uid uint32) (*os.File, error) {
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	return openGitDirPath(repo, uid)
}
func (systemFS) VerifyGitMarker(ctx context.Context, repo string, uid uint32) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	return verifyGitMarkerPath(repo, uid)
}
func (systemFS) VerifyGitToplevel(ctx context.Context, repo, topPath string, uid uint32) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	return verifyGitToplevelPath(repo, topPath, uid)
}

type smallFileReader interface {
	ReadSmallFile(ctx context.Context, dir, name string, uid uint32, maxBytes int64) ([]byte, bool, error)
}

func (systemFS) ReadSmallFile(ctx context.Context, dir, name string, uid uint32, maxBytes int64) ([]byte, bool, error) {
	return readBoundedFileAt(ctx, dir, name, uid, maxBytes)
}

var _ io.Closer = osDirectory{}

func safeEntry(s string) bool {
	if sensitive[s] || strings.HasPrefix(s, ".env") {
		return false
	}
	if len(s) >= len(".env") && (pathmatch.Equal(s[:len(".env")], ".env") || strings.EqualFold(s[:len(".env")], ".env")) {
		return false
	}
	if len(s) >= len("credentials") && (pathmatch.Equal(s[:len("credentials")], "credentials") || strings.EqualFold(s[:len("credentials")], "credentials")) {
		return false
	}
	for name := range sensitive {
		if pathmatch.Equal(s, name) {
			return false
		}
	}
	return true
}
func within(child, parent string) bool {
	return pathmatch.Contains(parent, child)
}

// Python str.strip includes the C0 information separators as well as Unicode
// White_Space, but excludes U+200B and U+FEFF.
func pyBlank(s string) bool {
	return strings.TrimFunc(s, func(r rune) bool { return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) }) == ""
}

// Python full lowercase has one unconditional expansion (U+0130) and the
// context-sensitive final sigma. Other mappings use the pinned Go Unicode
// simple-lower table. Surrogates are copied without normalization.
func pyLower(s string) string {
	rs := []rune{}
	for len(s) > 0 {
		r, n := cpAt(s)
		rs = append(rs, r)
		s = s[n:]
	}
	var b strings.Builder
	// Unicode Case_Ignorable is Mn/Me/Cf/Lm/Sk plus the Word_Break
	// punctuation below. These literal interoperability cases were verified by
	// context probes against CPython 3.15.0 / Unicode 17.0.0, not copied tables.
	ignorable := func(r rune) bool {
		if unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Lm, r) || unicode.Is(unicode.Sk, r) {
			return true
		}
		switch r {
		case 0x27, 0x2e, 0x3a, 0xb7, 0x387, 0x55f, 0x5f4, 0x2018, 0x2019, 0x2024, 0x2027, 0xfe13, 0xfe52, 0xfe55, 0xff07, 0xff0e, 0xff1a:
			return true
		}
		return false
	}
	cased := func(r rune) bool {
		return unicode.IsUpper(r) || unicode.IsLower(r) || unicode.IsTitle(r) || unicode.Is(unicode.Other_Lowercase, r) || unicode.Is(unicode.Other_Uppercase, r)
	}

	for i, r := range rs {
		if r == 0x130 {
			b.WriteString("i\u0307")
			continue
		}
		if r == 0x3a3 {
			before, after := false, false
			for j := i - 1; j >= 0; j-- {
				if ignorable(rs[j]) {
					continue
				}
				before = cased(rs[j])
				break
			}
			for j := i + 1; j < len(rs); j++ {
				if ignorable(rs[j]) {
					continue
				}
				after = cased(rs[j])
				break
			}
			if before && !after {
				r = 0x3c2
			} else {
				r = 0x3c3
			}
		} else {
			r = unicode.ToLower(r)
		}
		appendCP(&b, r)
	}
	return b.String()
}
func suffix(p string) string {
	name := p[strings.LastIndex(p, "/")+1:]
	i := strings.LastIndex(name, ".")
	if i < 0 || strings.Trim(name[:i], ".") == "" {
		return ""
	}
	return pyLower(name[i:])
}
func timestamp(t time.Time) string {
	t = t.UTC()
	if t.Nanosecond()/1000 == 0 {
		return t.Format("2006-01-02T15:04:05") + "+00:00"
	}
	return t.Format("2006-01-02T15:04:05.000000") + "+00:00"
}
