package artifacts

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/jochenrieger/aid/internal/artifactscan"
	"github.com/jochenrieger/aid/internal/toolavailability"
)

const (
	Schema                    = "aid.artifacts/v1"
	PurgeSchema               = "aid.artifacts-purge/v1"
	PurgeResponseSchema       = "aid.artifacts-purge-result/v1"
	BundleMembersSchema       = "aid.artifact-bundle-members/v1"
	BundleMembersDefaultLimit = 1000
	BundleMembersMaxLimit     = 5000
	cooldownChallengeTTL      = 5 * time.Minute
	maxCooldownChallenges     = 32
)

type BundleMemberEntry struct {
	Path         string `json:"path"`
	RelativePath string `json:"relative_path"`
	Type         string `json:"type"`
	Size         int64  `json:"size"`
}

type BundleMembersResult struct {
	Schema         string              `json:"schema"`
	BundleID       string              `json:"bundle_id"`
	Path           string              `json:"path"`
	Kind           string              `json:"kind"`
	MetadataDigest string              `json:"metadata_digest"`
	Offset         int                 `json:"offset"`
	Limit          int                 `json:"limit"`
	HasMore        bool                `json:"has_more"`
	NextOffset     *int                `json:"next_offset"`
	MembersTotal   int                 `json:"members_total"`
	Members        []BundleMemberEntry `json:"members"`
}

var (
	ErrRunning                     = errors.New("scan-already-running")
	ErrUnavailable                 = errors.New("scan-unavailable")
	ErrInvalidProject              = errors.New("invalid-project")
	ErrDecisionsUnavailable        = errors.New("decisions-unavailable")
	ErrDecisionsPartiallyPublished = errors.New("decisions-partially-published")
	ErrScanRunning                 = errors.New("scan-running")
	ErrStateLocked                 = errors.New("state-locked")
	ErrDigestMismatch              = errors.New("digest-mismatch")
	ErrBundleNotFound              = errors.New("bundle-not-found")
	ErrDecisionNotAllowed          = errors.New("decision-not-allowed")
	ErrInvalidDecision             = errors.New("invalid-decision")
	ErrUndoUnavailable             = errors.New("undo-unavailable")
	ErrPurgeUnavailable            = errors.New("purge-unavailable")
	ErrInvalidPurgeRequest         = errors.New("invalid-purge-request")
	ErrCooldownChallengeInvalid    = errors.New("cooldown-override-requires-prior-refusal")
	ErrResponseLimit               = errors.New("response-limit")
)

type PurgeTarget struct {
	ID     string `json:"id"`
	Digest string `json:"digest"`
}

type PurgeRequest struct {
	Targets           []PurgeTarget
	Confirm           bool
	OverrideCooldown  bool
	CooldownChallenge string
}

type PurgeMemberMove struct {
	Source      string `json:"source"`
	Destination string `json:"destination"`
	Bytes       int64  `json:"bytes"`
}

type PurgeMemberRefusal struct {
	Source    string `json:"source"`
	Bytes     int64  `json:"bytes"`
	ErrorCode string `json:"errorCode"`
	Message   string `json:"message,omitempty"`
}

type PurgeBundleOutcome struct {
	ID                  string               `json:"id"`
	Path                string               `json:"path"`
	Digest              string               `json:"digest"`
	Files               int                  `json:"files"`
	Bytes               int64                `json:"bytes"`
	MovedFiles          int                  `json:"movedFiles,omitempty"`
	MovedBytes          int64                `json:"movedBytes,omitempty"`
	Outcome             string               `json:"outcome"`
	ErrorCode           string               `json:"errorCode,omitempty"`
	Message             string               `json:"message,omitempty"`
	Destinations        []string             `json:"destinations,omitempty"`
	AnomalyDestinations []string             `json:"anomalyDestinations,omitempty"`
	MovedMembers        []PurgeMemberMove    `json:"movedMembers,omitempty"`
	RefusedMembers      []PurgeMemberRefusal `json:"refusedMembers,omitempty"`
}

type PurgeResult struct {
	Schema            string               `json:"schema"`
	BatchID           string               `json:"batchId"`
	Timestamp         string               `json:"timestamp"`
	Sink              string               `json:"sink"`
	MovedCount        int                  `json:"movedCount"`
	PartialCount      int                  `json:"partialCount,omitempty"`
	MovedFiles        int                  `json:"movedFiles,omitempty"`
	MovedBytes        int64                `json:"movedBytes"`
	RefusedCount      int                  `json:"refusedCount"`
	Summary           string               `json:"summary"`
	CooldownChallenge string               `json:"cooldownChallenge,omitempty"`
	Results           []PurgeBundleOutcome `json:"results"`
	Envelope          Envelope             `json:"envelope"`
}

type cooldownChallengeEntry struct {
	expiresAt time.Time
	invGen    uint64
	targets   map[string]string // bundle ID -> metadata_digest
}

type DecisionItem struct {
	ID          string
	Digest      string
	Choice      string
	TTLDays     *int
	RevisitDays *int
	Reason      string
	UndoOf      string
}

type Scan struct {
	State      string     `json:"state"`
	StartedAt  *time.Time `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt"`
	Error      *string    `json:"error"`
	Detail     string     `json:"detail,omitempty"` // the collector's own explanation
}
type Envelope struct {
	Schema      string          `json:"schema"`
	Status      string          `json:"status"`
	Reason      *string         `json:"reason"`
	Inventory   json.RawMessage `json:"inventory"`
	Scan        Scan            `json:"scan"`
	CanScan     bool            `json:"canScan"`
	ScanBlocker string          `json:"scanBlocker,omitempty"`
}

// Config is application wiring, never HTTP input or a shell command.
// Fixture returns before resolving home, tool paths or private artifact files.
type Config struct {
	Fixture        string
	StateDirectory string
	ConfigFile     string
	Tool           string
	// WorkspaceRoots returns the current configured Work workspace roots (when
	// available) so first-run defaults and Settings sync follow user workspaces.
	WorkspaceRoots func() []string
	run            func(context.Context, string, []string) error
	// lookup is injected in synthetic tests; availability never executes a tool.
	lookup          func(string) (string, error)
	metadata        toolavailability.Metadata
	environment     []string
	timeout         time.Duration
	now             func() time.Time
	validateProject func(context.Context, string) (string, error)
	applyDecisions  func(context.Context, artifactscan.ApplyDecisionsRequest, artifactscan.Options) error
	purge           func(context.Context, artifactscan.PurgeRequest, artifactscan.Options) (artifactscan.PurgeResult, error)
	purgeSink       artifactscan.PurgeSink
	trashDir        string
}

type Service struct {
	config               Config
	configFileMu         sync.RWMutex
	configFile           string
	useDefaultConfigPath bool
	configMu             sync.Mutex
	fixtureConfig        *ArtifactsConfig
	fixtureRev           int
	decideMu             sync.Mutex
	readMu               sync.Mutex
	identity             os.FileInfo
	supersededInventory  os.FileInfo
	invGen               uint64
	cooldownMu           sync.Mutex
	cooldownChallenges   map[string]cooldownChallengeEntry
	status               string
	reason               *string
	inventory            json.RawMessage
	parsed               object
	hasTimed             bool
	memberIndex          map[string][]indexedMember
	bundleMeta           map[string]bundleMemberMeta
	rootsBytes           []byte
	rootsUID             uint32
	rootsPolicy          previewRootPolicy
	rootsLoaded          bool
	previewCache         *previewCache
	previewSem           chan struct{}
	currentUID           func() uint32
	mu                   sync.Mutex
	scan                 Scan
	deciding             int
	savingConfig         int
	opCtx                context.Context
	opCancel             context.CancelFunc
	opWG                 sync.WaitGroup
	closed               bool
	closedCh             chan struct{}
	closeOnce            sync.Once
	cancel               context.CancelFunc
	done                 chan struct{}
}

func pointer(s string) *string { return &s }

// currentConfigFile returns the active Artifacts config path. When AID manages
// the default path (no explicit ConfigFile flag), it dynamically resolves
// ~/.config/aid/artifacts.json with legacy ~/.config/agent-artifacts/roots.json
// fallback so Settings, scans, previews, decisions, and purge never diverge.
func (s *Service) currentConfigFile() string {
	s.configFileMu.RLock()
	useDefault := s.useDefaultConfigPath
	p := s.configFile
	s.configFileMu.RUnlock()
	if useDefault && s.config.Fixture == "" {
		if home, ok := s.configHomeDir(); ok {
			resolved, _ := artifactscan.ResolveDefaultConfigPath(home)
			return resolved
		}
		return ""
	}
	return p
}

func (s *Service) setConfigFile(p string) {
	s.configFileMu.Lock()
	s.configFile = p
	s.configFileMu.Unlock()
}

func (s *Service) isUsingDefaultConfigPath() bool {
	s.configFileMu.RLock()
	v := s.useDefaultConfigPath
	s.configFileMu.RUnlock()
	return v
}

func New(config Config) *Service {
	opCtx, opCancel := context.WithCancel(context.Background())
	s := &Service{
		config:               config,
		configFile:           config.ConfigFile,
		useDefaultConfigPath: config.ConfigFile == "",
		scan:                 Scan{State: "idle"},
		status:               "missing",
		reason:               pointer("inventory-missing"),
		previewCache:         newPreviewCache(PreviewCacheLimit),
		previewSem:           make(chan struct{}, PreviewMaxConcurrentDecodes),
		opCtx:                opCtx,
		opCancel:             opCancel,
		closedCh:             make(chan struct{}),
		currentUID:           func() uint32 { return uint32(os.Getuid()) },
	}
	if config.Fixture != "" {
		s.inventory, s.memberIndex, s.bundleMeta = fixtureInventoryAndIndex(config.Fixture)
		s.status, s.reason = "ok", nil
		return s
	}
	if config.StateDirectory == "" || config.ConfigFile == "" {
		home := environmentValue(config.environment, "HOME")
		if home == "" {
			var err error
			home, err = os.UserHomeDir()
			if err != nil {
				s.status, s.reason = "unavailable", pointer("artifact-home-unavailable")
				return s
			}
		}
		if config.StateDirectory == "" {
			s.config.StateDirectory = filepath.Join(home, ".local", "share", "agent-artifacts")
		}
		if config.ConfigFile == "" {
			resolved, _ := artifactscan.ResolveDefaultConfigPath(home)
			s.config.ConfigFile = resolved
			s.configFile = resolved
		}
	}
	if config.Tool == "" {
		s.config.Tool = resolveTool()
	}
	if config.environment == nil {
		s.config.environment = os.Environ()
	}
	if config.metadata.Stat == nil {
		s.config.metadata = toolavailability.System()
	}
	if config.run == nil {
		s.config.run = func(ctx context.Context, tool string, args []string) error {
			return runCommandEnvironment(ctx, tool, args, s.config.environment)
		}
	}
	if config.lookup == nil {
		s.config.lookup = func(name string) (string, error) {
			for _, directory := range filepath.SplitList(environmentValue(s.config.environment, "PATH")) {
				if !filepath.IsAbs(directory) {
					// The collector would search this entry relative to its working
					// directory. A later absolute match cannot prove which tool runs.
					return "", exec.ErrNotFound
				}
				candidate := filepath.Join(directory, name)
				if mode, err := s.config.metadata.Stat(candidate); err == nil && mode.IsRegular() && mode.Perm()&0111 != 0 {
					return candidate, nil
				}
			}
			return "", exec.ErrNotFound
		}
	}
	if config.timeout <= 0 {
		s.config.timeout = defaultScanTimeout
	}
	if config.now == nil {
		s.config.now = time.Now
	}
	if config.applyDecisions == nil {
		s.config.applyDecisions = artifactscan.ApplyDecisions
	}
	if config.purge == nil {
		s.config.purge = artifactscan.Purge
	}
	return s
}

func runCommand(ctx context.Context, tool string, args []string) error {
	return runCommandEnvironment(ctx, tool, args, os.Environ())
}

func environmentValue(environment []string, name string) string {
	value := ""
	for _, item := range environment {
		if strings.HasPrefix(item, name+"=") {
			value = strings.TrimPrefix(item, name+"=")
		}
	}
	return value
}

// collectorError carries the explanation the collector printed when it failed.
type collectorError struct {
	error
	detail string
}

// tailBuffer keeps the last bytes written to it.
type tailBuffer []byte

func (b *tailBuffer) Write(p []byte) (int, error) {
	const limit = 8 << 10
	*b = append(*b, p...)
	*b = (*b)[max(0, len(*b)-limit):]
	return len(p), nil
}

// failureDetail returns the collector's final error message as one bounded line
// of plain text. Any other output is not meant for people and is dropped.
func failureDetail(stderr []byte) string {
	const prefix, limit = "\nagent-artifacts: ", 500
	raw := "\n" + string(stderr)
	idx := strings.LastIndex(raw, prefix)
	if idx < 0 {
		return ""
	}
	message := raw[idx+len(prefix):]
	if nl := strings.IndexByte(message, '\n'); nl >= 0 {
		message = message[:nl]
	}
	message = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(message, " "))
	message = strings.Join(strings.Fields(message), " ")
	if runes := []rune(message); len(runes) > limit {
		message = string(runes[:limit]) + "..."
	}
	return message
}

func runCommandEnvironment(ctx context.Context, tool string, args, environment []string) error {
	cmd := exec.CommandContext(ctx, tool, args...)
	cmd.Env = environment
	var stderr tailBuffer
	cmd.Stdout, cmd.Stderr = io.Discard, &stderr
	// Let the native collector unwind and remove only its owned atomic temp
	// file. WaitDelay still kills an unresponsive process after 1s.
	cmd.Cancel = func() error {
		if err := cmd.Process.Signal(os.Interrupt); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return collectorError{err, failureDetail(stderr)}
	}
	return nil
}

func (s *Service) scanBlocker() string {
	if s.config.Fixture != "" {
		return "fixture"
	}
	if !trustedTool(s.config.Tool) {
		return "collector-unavailable"
	}
	cfgPath := s.currentConfigFile()
	if cfgPath == "" {
		return "config-unavailable"
	}
	if err := checkAncestors(filepath.Dir(cfgPath), false); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "config-missing"
		}
		return "config-unavailable"
	}
	info, err := os.Lstat(cfgPath)
	if errors.Is(err, os.ErrNotExist) {
		return "config-missing"
	}
	if err != nil || !info.Mode().IsRegular() || !owned(info) || info.Mode().Perm()&0022 != 0 {
		return "config-unavailable"
	}
	path, err := s.config.lookup("git")
	if err != nil || !s.config.metadata.Available(path, environmentValue(s.config.environment, "DEVELOPER_DIR")) {
		return "git-unavailable"
	}
	return ""
}

func (s *Service) currentTime() time.Time {
	if s.config.now != nil {
		return s.config.now().UTC()
	}
	return time.Now().UTC()
}

// ScanStatus returns the collector's progress without opening the saved inventory.
func (s *Service) ScanStatus() Scan {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.scan
}

// View checks the identity of the atomic private inventory replacement. It
// scans no roots and reads no member file. Encoding occurs after its IO lock.
func (s *Service) View() Envelope {
	now := s.currentTime()
	s.readMu.Lock()
	if s.config.Fixture == "" && s.config.StateDirectory != "" {
		s.load(now)
	}
	if s.status == "ok" && s.hasTimed && s.parsed != nil {
		if refreshLifecycleStates(s.parsed, now) {
			if out, err := json.Marshal(s.parsed); err == nil && len(out) <= ResponseLimit {
				s.inventory = out
			}
		}
	}
	e := Envelope{Schema: Schema, Status: s.status, Reason: s.reason, Inventory: bytes.Clone(s.inventory)}
	s.readMu.Unlock()
	e.ScanBlocker = s.scanBlocker()
	s.mu.Lock()
	if s.closed {
		e.ScanBlocker = "service-closed"
	}
	e.Scan, e.CanScan = s.scan, e.ScanBlocker == ""
	s.mu.Unlock()
	return e
}

func sameInventoryFile(a, b os.FileInfo) bool {
	return a != nil && b != nil && os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime() == b.ModTime()
}

// BundleMembers returns a paginated, response-size-bounded slice of the
// in-memory indexed member list for one bundle so the purge confirmation dialog
// can display every exact member path even for very large file-groups.
func (s *Service) BundleMembers(bundleID string, offset, limit int) (BundleMembersResult, error) {
	if !ValidBundleID(bundleID) {
		return BundleMembersResult{}, ErrBundleNotFound
	}
	if offset < 0 {
		offset = 0
	}
	if limit <= 0 {
		limit = BundleMembersDefaultLimit
	}
	if limit > BundleMembersMaxLimit {
		limit = BundleMembersMaxLimit
	}
	s.readMu.Lock()
	defer s.readMu.Unlock()
	if s.config.Fixture == "" && s.config.StateDirectory != "" {
		s.load(s.currentTime())
	}
	if s.status != "ok" {
		return BundleMembersResult{}, ErrBundleNotFound
	}
	indexed, ok := s.memberIndex[bundleID]
	meta, hasMeta := s.bundleMeta[bundleID]
	if !ok || !hasMeta {
		return BundleMembersResult{}, ErrBundleNotFound
	}
	total := len(indexed)
	if offset >= total {
		return BundleMembersResult{
			Schema:         BundleMembersSchema,
			BundleID:       bundleID,
			Path:           meta.path,
			Kind:           meta.kind,
			MetadataDigest: meta.metadataDigest,
			Offset:         offset,
			Limit:          limit,
			HasMore:        false,
			NextOffset:     nil,
			MembersTotal:   total,
			Members:        []BundleMemberEntry{},
		}, nil
	}
	end := offset + limit
	if end > total {
		end = total
	}
	// Dynamically cap the page using exact json.Marshal byte lengths for BOTH
	// the header envelope and every appended member (accounting for JSON
	// escaping of quotes, backslashes, control chars, and Unicode, plus
	// comma/bracket/newline overhead) so final encoded bytes are strictly
	// <= ResponseLimit (8 MiB).
	maxNext := total
	headerResp := BundleMembersResult{
		Schema:         BundleMembersSchema,
		BundleID:       bundleID,
		Path:           meta.path,
		Kind:           meta.kind,
		MetadataDigest: meta.metadataDigest,
		Offset:         offset,
		Limit:          limit,
		HasMore:        true,
		NextOffset:     &maxNext,
		MembersTotal:   total,
		Members:        []BundleMemberEntry{},
	}
	headerJSON, merr := json.Marshal(headerResp)
	if merr != nil {
		return BundleMembersResult{}, ErrUnavailable
	}
	// Reserve 16 bytes for `"false"` (1 byte longer than `"true"`), `"null"` vs
	// integer width variance, and the trailing newline written by JSON encoders.
	const envelopeMargin = 16
	usedBytes := len(headerJSON) + envelopeMargin
	if usedBytes > ResponseLimit {
		return BundleMembersResult{}, ErrResponseLimit
	}
	members := make([]BundleMemberEntry, 0, end-offset)
	for i := offset; i < end; i++ {
		m := indexed[i]
		entry := BundleMemberEntry{
			Path:         m.path,
			RelativePath: m.relativePath,
			Type:         m.fileType,
			Size:         m.size,
		}
		entryJSON, merr := json.Marshal(entry)
		if merr != nil {
			return BundleMembersResult{}, ErrUnavailable
		}
		sep := 0
		if len(members) > 0 {
			sep = 1
		}
		if usedBytes+sep+len(entryJSON) > ResponseLimit {
			if len(members) == 0 {
				return BundleMembersResult{}, ErrResponseLimit
			}
			break
		}
		usedBytes += sep + len(entryJSON)
		members = append(members, entry)
	}
	buildRes := func(slice []BundleMemberEntry) BundleMembersResult {
		hasMore := offset+len(slice) < total
		var nextOffset *int
		if hasMore {
			next := offset + len(slice)
			nextOffset = &next
		}
		return BundleMembersResult{
			Schema:         BundleMembersSchema,
			BundleID:       bundleID,
			Path:           meta.path,
			Kind:           meta.kind,
			MetadataDigest: meta.metadataDigest,
			Offset:         offset,
			Limit:          limit,
			HasMore:        hasMore,
			NextOffset:     nextOffset,
			MembersTotal:   total,
			Members:        slice,
		}
	}
	res := buildRes(members)
	// Final authoritative size check: guarantee len(encoded)+1 (trailing \n) <= ResponseLimit.
	for {
		finalJSON, merr := json.Marshal(res)
		if merr != nil {
			return BundleMembersResult{}, ErrUnavailable
		}
		if len(finalJSON)+1 <= ResponseLimit {
			return res, nil
		}
		if len(members) <= 1 {
			return BundleMembersResult{}, ErrResponseLimit
		}
		members = members[:len(members)-1]
		res = buildRes(members)
	}
}

func (s *Service) load(now time.Time) {
	info, err := inspectInventory(s.config.StateDirectory)
	if s.supersededInventory != nil {
		// NEVER clear s.supersededInventory on inspection error or when the
		// file on disk is still the superseded snapshot. Only clear after a
		// distinct replacement inventory is read and parsed cleanly below.
		if err != nil || sameInventoryFile(info, s.supersededInventory) {
			s.inventory, s.identity, s.parsed, s.hasTimed, s.memberIndex, s.bundleMeta = nil, nil, nil, false, nil, nil
			if s.previewCache != nil {
				s.previewCache.invalidate()
			}
			s.status, s.reason = "unavailable", pointer("decisions-partially-published")
			return
		}
	}
	if err == nil && sameInventoryFile(info, s.identity) {
		return
	}
	s.inventory, s.identity, s.parsed, s.hasTimed, s.memberIndex, s.bundleMeta = nil, nil, nil, false, nil, nil
	if s.previewCache != nil {
		s.previewCache.invalidate()
	}
	if err != nil {
		if os.IsNotExist(err) {
			s.status, s.reason = "missing", pointer("inventory-missing")
		} else {
			s.status, s.reason = "unavailable", pointer(fileReason(err))
		}
		return
	}
	data, err := readInventory(s.config.StateDirectory, info)
	var memberIndex map[string][]indexedMember
	var bundleMeta map[string]bundleMemberMeta
	if err == nil {
		s.parsed, s.inventory, memberIndex, bundleMeta, s.hasTimed, err = compactAtWithIndex(data, now)
	}
	if err != nil {
		s.parsed, s.inventory, s.hasTimed, s.memberIndex, s.bundleMeta = nil, nil, false, nil, nil
		if s.supersededInventory != nil {
			s.status, s.reason = "unavailable", pointer("decisions-partially-published")
		} else {
			s.status, s.reason = "unavailable", pointer(fileReason(err))
		}
		return
	}
	s.supersededInventory = nil
	s.identity = info
	s.memberIndex = memberIndex
	s.bundleMeta = bundleMeta
	s.invGen++
	s.status, s.reason = "ok", nil
}

func fileReason(err error) string {
	if errors.Is(err, errUnsafe) {
		return "inventory-unsafe"
	}
	if errors.Is(err, errInvalid) {
		return "inventory-invalid"
	}
	if err.Error() == "inventory-size-limit" || err.Error() == "inventory-response-limit" {
		return err.Error()
	}
	return "inventory-unreadable"
}

const defaultScanTimeout = 120 * time.Second

// scanTimeout leaves the collector time to save its results after it has used
// the scan time from the settings; otherwise a long limit would lose them all.
func (s *Service) scanTimeout() time.Duration {
	if s.config.timeout != defaultScanTimeout {
		return s.config.timeout
	}
	configured := min(s.ReadConfig(s.opCtx).Config.Limits.MaxSeconds, artifactscan.MaxEditableSeconds)
	return max(defaultScanTimeout, time.Duration(configured*float64(time.Second))+time.Minute)
}

func (s *Service) StartScan() (Envelope, error) {
	return s.StartScanProject("")
}

func (s *Service) StartScanProject(project string) (Envelope, error) {
	// Reserve triage admission before project validation so a concurrent
	// SaveConfig cannot alter the config policy between ValidateProjectPath
	// and launching the collector with that same config file.
	available := s.scanBlocker() == ""
	s.mu.Lock()
	if s.scan.State == "running" || s.deciding > 0 || s.savingConfig > 0 {
		s.mu.Unlock()
		return s.View(), ErrRunning
	}
	if s.closed || !available {
		s.mu.Unlock()
		return s.View(), ErrUnavailable
	}
	cfgPath := s.currentConfigFile()
	if cfgPath == "" {
		s.mu.Unlock()
		return s.View(), ErrUnavailable
	}
	s.deciding++
	s.opWG.Add(1)
	s.mu.Unlock()
	released := false
	releaseAdmission := func() {
		if released {
			return
		}
		released = true
		s.mu.Lock()
		s.deciding--
		s.mu.Unlock()
		s.opWG.Done()
	}
	defer releaseAdmission()

	canonicalProject := ""
	if project != "" {
		valCtx, valCancel := context.WithTimeout(s.opCtx, 5*time.Second)
		var resolved string
		var err error
		if s.config.validateProject != nil {
			resolved, err = s.config.validateProject(valCtx, project)
		} else {
			resolved, err = artifactscan.ValidateProjectPath(valCtx, cfgPath, project, artifactscan.Options{
				Home: environmentValue(s.config.environment, "HOME"),
			})
		}
		valCancel()
		if err != nil {
			releaseAdmission()
			if errors.Is(err, artifactscan.ErrInvalidProject) {
				return s.View(), ErrInvalidProject
			}
			return s.View(), ErrUnavailable
		}
		canonicalProject = resolved
	}

	timeout := s.scanTimeout()
	s.mu.Lock()
	if s.scan.State == "running" || s.savingConfig > 0 {
		s.mu.Unlock()
		releaseAdmission()
		return s.View(), ErrRunning
	}
	if s.closed || s.scanBlocker() != "" {
		s.mu.Unlock()
		releaseAdmission()
		return s.View(), ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	s.cancel = cancel
	s.done = make(chan struct{})
	started := time.Now().UTC()
	s.scan = Scan{State: "running", StartedAt: &started}
	done := s.done
	s.deciding--
	released = true
	s.mu.Unlock()
	s.opWG.Done()

	args := []string{"--config", cfgPath, "--state-dir", s.config.StateDirectory, "scan"}
	if canonicalProject != "" {
		args = append(args, "--project", canonicalProject)
	}
	go func() {
		err := s.config.run(ctx, s.config.Tool, args)
		finished := time.Now().UTC()
		s.mu.Lock()
		s.scan.State, s.scan.FinishedAt = "idle", &finished
		if err != nil || ctx.Err() != nil {
			reason := "scan-failed"
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				reason = "scan-timeout"
			} else if ctx.Err() != nil {
				reason = "scan-cancelled"
			} else if failed, ok := errors.AsType[collectorError](err); ok {
				s.scan.Detail = failed.detail
			}
			s.scan.State, s.scan.Error = "failed", pointer(reason)
		}
		s.cancel = nil
		close(done)
		s.mu.Unlock()
		cancel()
	}()
	return s.View(), nil
}

func (s *Service) isClosed() bool {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	return closed
}

// Decide applies one or more bundle decisions atomically via internal/artifactscan
// under the private state .lock flock and returns the refreshed envelope.
func (s *Service) Decide(ctx context.Context, items []DecisionItem) (Envelope, error) {
	if s.config.Fixture != "" || s.config.StateDirectory == "" {
		return Envelope{}, ErrDecisionsUnavailable
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return Envelope{}, ErrDecisionsUnavailable
	}
	if s.scan.State == "running" || s.savingConfig > 0 {
		s.mu.Unlock()
		return Envelope{}, ErrScanRunning
	}
	s.deciding++
	s.opWG.Add(1)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.deciding--
		s.mu.Unlock()
		s.opWG.Done()
	}()

	// Serialize in-process decision publications through both the file-locked
	// write and the subsequent cache/supersededInventory update so an earlier
	// successful request can never resume after a later partial publication
	// failure and clear the newer supersededInventory marker.
	s.decideMu.Lock()
	defer s.decideMu.Unlock()

	cfgPath := s.currentConfigFile()
	if cfgPath == "" {
		return Envelope{}, ErrDecisionsUnavailable
	}

	inputs := make([]artifactscan.DecisionInput, 0, len(items))
	for _, item := range items {
		inputs = append(inputs, artifactscan.DecisionInput{
			ID:          item.ID,
			Digest:      item.Digest,
			Choice:      item.Choice,
			TTLDays:     item.TTLDays,
			RevisitDays: item.RevisitDays,
			Reason:      item.Reason,
			UndoOf:      item.UndoOf,
		})
	}
	err := s.config.applyDecisions(ctx, artifactscan.ApplyDecisionsRequest{
		ConfigPath: cfgPath,
		StateDir:   s.config.StateDirectory,
		Decisions:  inputs,
		Now:        s.config.now,
	}, artifactscan.Options{
		Home: environmentValue(s.config.environment, "HOME"),
	})
	if err != nil {
		switch {
		case errors.Is(err, artifactscan.ErrPartialPublication):
			// decisions.json was already durably committed. When inventory.json
			// was NOT committed, record the exact pre-commit inventory file
			// observed under the lock (falling back to the current on-disk file,
			// never a stale cached identity) and refuse to serve it as healthy
			// until a replacement inventory.json appears.
			s.readMu.Lock()
			var pubErr *artifactscan.PublicationError
			if errors.As(err, &pubErr) && pubErr.InventoryCommitted {
				s.supersededInventory = nil
				s.inventory, s.identity, s.parsed, s.hasTimed, s.memberIndex = nil, nil, nil, false, nil
				if s.previewCache != nil {
					s.previewCache.invalidate()
				}
				s.load(s.currentTime())
			} else {
				var superseded os.FileInfo
				if pubErr != nil && pubErr.SupersededInventory != nil {
					superseded = pubErr.SupersededInventory
				} else if info, ierr := inspectInventory(s.config.StateDirectory); ierr == nil {
					superseded = info
				}
				s.supersededInventory = superseded
				s.inventory, s.identity, s.parsed, s.hasTimed, s.memberIndex = nil, nil, nil, false, nil
				if s.previewCache != nil {
					s.previewCache.invalidate()
				}
				s.status, s.reason = "unavailable", pointer("decisions-partially-published")
				s.load(s.currentTime())
			}
			s.readMu.Unlock()
			return Envelope{}, ErrDecisionsPartiallyPublished
		case errors.Is(err, artifactscan.ErrStateLocked):
			return Envelope{}, ErrStateLocked
		case errors.Is(err, artifactscan.ErrDigestMismatch):
			return Envelope{}, ErrDigestMismatch
		case errors.Is(err, artifactscan.ErrBundleNotFound):
			return Envelope{}, ErrBundleNotFound
		case errors.Is(err, artifactscan.ErrDecisionNotAllowed):
			return Envelope{}, ErrDecisionNotAllowed
		case errors.Is(err, artifactscan.ErrInvalidDecision):
			return Envelope{}, ErrInvalidDecision
		case errors.Is(err, artifactscan.ErrUndoUnavailable):
			return Envelope{}, ErrUndoUnavailable
		default:
			return Envelope{}, ErrDecisionsUnavailable
		}
	}
	s.readMu.Lock()
	s.supersededInventory = nil
	s.identity = nil
	s.memberIndex = nil
	if s.previewCache != nil {
		s.previewCache.invalidate()
	}
	s.load(s.currentTime())
	s.readMu.Unlock()
	return s.View(), nil
}

func convertPurgeResult(res artifactscan.PurgeResult, envelope Envelope, challenge string) PurgeResult {
	outcomes := make([]PurgeBundleOutcome, 0, len(res.Results))
	for _, r := range res.Results {
		movedMembers := make([]PurgeMemberMove, 0, len(r.MovedMembers))
		for _, mm := range r.MovedMembers {
			movedMembers = append(movedMembers, PurgeMemberMove{
				Source:      mm.Source,
				Destination: mm.Destination,
				Bytes:       mm.Bytes,
			})
		}
		refusedMembers := make([]PurgeMemberRefusal, 0, len(r.RefusedMembers))
		for _, rm := range r.RefusedMembers {
			refusedMembers = append(refusedMembers, PurgeMemberRefusal{
				Source:    rm.Source,
				Bytes:     rm.Bytes,
				ErrorCode: rm.ErrorCode,
				Message:   rm.Message,
			})
		}
		outcomes = append(outcomes, PurgeBundleOutcome{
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
			Destinations:        r.Destinations,
			AnomalyDestinations: r.AnomalyDestinations,
			MovedMembers:        movedMembers,
			RefusedMembers:      refusedMembers,
		})
	}
	return PurgeResult{
		Schema:            PurgeResponseSchema,
		BatchID:           res.BatchID,
		Timestamp:         res.Timestamp,
		Sink:              res.Sink,
		MovedCount:        res.MovedCount,
		PartialCount:      res.PartialCount,
		MovedFiles:        res.MovedFiles,
		MovedBytes:        res.MovedBytes,
		RefusedCount:      res.RefusedCount,
		Summary:           res.Summary,
		CooldownChallenge: challenge,
		Results:           outcomes,
		Envelope:          envelope,
	}
}

func (s *Service) issueCooldownChallenge(now time.Time, invGen uint64, targets map[string]string) string {
	if len(targets) == 0 {
		return ""
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return ""
	}
	token := hex.EncodeToString(raw[:])
	s.cooldownMu.Lock()
	defer s.cooldownMu.Unlock()
	if s.cooldownChallenges == nil {
		s.cooldownChallenges = map[string]cooldownChallengeEntry{}
	}
	for k, v := range s.cooldownChallenges {
		if !now.Before(v.expiresAt) || v.invGen != invGen {
			delete(s.cooldownChallenges, k)
		}
	}
	if len(s.cooldownChallenges) >= maxCooldownChallenges {
		// Evict oldest expiring entry.
		oldestKey := ""
		var oldestExp time.Time
		for k, v := range s.cooldownChallenges {
			if oldestKey == "" || v.expiresAt.Before(oldestExp) {
				oldestKey = k
				oldestExp = v.expiresAt
			}
		}
		if oldestKey != "" {
			delete(s.cooldownChallenges, oldestKey)
		}
	}
	copied := make(map[string]string, len(targets))
	for k, v := range targets {
		copied[k] = v
	}
	s.cooldownChallenges[token] = cooldownChallengeEntry{
		expiresAt: now.Add(cooldownChallengeTTL),
		invGen:    invGen,
		targets:   copied,
	}
	return token
}

func (s *Service) consumeCooldownChallenge(now time.Time, invGen uint64, token string, targets []PurgeTarget) bool {
	if token == "" || len(targets) == 0 {
		return false
	}
	s.cooldownMu.Lock()
	defer s.cooldownMu.Unlock()
	entry, ok := s.cooldownChallenges[token]
	if !ok {
		return false
	}
	// Single-use: always consume on lookup.
	delete(s.cooldownChallenges, token)
	if !now.Before(entry.expiresAt) || entry.invGen != invGen {
		return false
	}
	// Enforce exact 1-to-1 set equality (rejecting both subsets and supersets).
	if len(targets) != len(entry.targets) {
		return false
	}
	seen := make(map[string]bool, len(targets))
	for _, t := range targets {
		if seen[t.ID] {
			return false
		}
		seen[t.ID] = true
		wantDigest, exists := entry.targets[t.ID]
		if !exists || wantDigest != t.Digest {
			return false
		}
	}
	return len(seen) == len(entry.targets)
}

// Purge executes a live-gated, explicit, reversible move to Trash via the
// single artifactscan.Purge executor under the exclusive state .lock flock.
func (s *Service) Purge(ctx context.Context, req PurgeRequest) (PurgeResult, error) {
	if s.config.Fixture != "" || s.config.StateDirectory == "" {
		return PurgeResult{}, ErrPurgeUnavailable
	}
	if !req.Confirm || len(req.Targets) == 0 || len(req.Targets) > 100 {
		return PurgeResult{}, ErrInvalidPurgeRequest
	}
	if req.OverrideCooldown && req.CooldownChallenge == "" {
		return PurgeResult{}, ErrCooldownChallengeInvalid
	}
	if !req.OverrideCooldown && req.CooldownChallenge != "" {
		return PurgeResult{}, ErrInvalidPurgeRequest
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return PurgeResult{}, ErrPurgeUnavailable
	}
	if s.scan.State == "running" || s.savingConfig > 0 {
		s.mu.Unlock()
		return PurgeResult{}, ErrScanRunning
	}
	s.deciding++
	s.opWG.Add(1)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.deciding--
		s.mu.Unlock()
		s.opWG.Done()
	}()

	s.decideMu.Lock()
	defer s.decideMu.Unlock()

	cfgPath := s.currentConfigFile()
	if cfgPath == "" {
		return PurgeResult{}, ErrPurgeUnavailable
	}

	// Refuse immediately if the last inventory was superseded by a partial
	// publication and no replacement inventory has been loaded yet.
	now := s.currentTime()
	s.readMu.Lock()
	s.load(now)
	superseded := s.supersededInventory != nil
	invGen := s.invGen
	s.readMu.Unlock()
	if superseded {
		return PurgeResult{}, ErrDecisionsPartiallyPublished
	}

	if req.OverrideCooldown {
		if !s.consumeCooldownChallenge(now, invGen, req.CooldownChallenge, req.Targets) {
			return PurgeResult{}, ErrCooldownChallengeInvalid
		}
	}

	targets := make([]artifactscan.PurgeTarget, 0, len(req.Targets))
	for _, t := range req.Targets {
		targets = append(targets, artifactscan.PurgeTarget{ID: t.ID, Digest: t.Digest})
	}
	res, err := s.config.purge(ctx, artifactscan.PurgeRequest{
		ConfigPath:       cfgPath,
		StateDir:         s.config.StateDirectory,
		Targets:          targets,
		Confirm:          req.Confirm,
		OverrideCooldown: req.OverrideCooldown,
		Actor:            "ui",
		Now:              s.config.now,
	}, artifactscan.Options{
		Home:      environmentValue(s.config.environment, "HOME"),
		PurgeSink: s.config.purgeSink,
		TrashDir:  s.config.trashDir,
	})
	if err != nil {
		switch {
		case errors.Is(err, artifactscan.ErrPartialPublication):
			s.readMu.Lock()
			var pubErr *artifactscan.PublicationError
			if errors.As(err, &pubErr) && pubErr.InventoryCommitted {
				s.supersededInventory = nil
				s.inventory, s.identity, s.parsed, s.hasTimed, s.memberIndex = nil, nil, nil, false, nil
				if s.previewCache != nil {
					s.previewCache.invalidate()
				}
				s.load(s.currentTime())
			} else {
				var supersededInfo os.FileInfo
				if pubErr != nil && pubErr.SupersededInventory != nil {
					supersededInfo = pubErr.SupersededInventory
				} else if info, ierr := inspectInventory(s.config.StateDirectory); ierr == nil {
					supersededInfo = info
				}
				s.supersededInventory = supersededInfo
				s.inventory, s.identity, s.parsed, s.hasTimed, s.memberIndex = nil, nil, nil, false, nil
				if s.previewCache != nil {
					s.previewCache.invalidate()
				}
				s.status, s.reason = "unavailable", pointer("decisions-partially-published")
				s.load(s.currentTime())
			}
			s.readMu.Unlock()
			return convertPurgeResult(res, s.View(), ""), ErrDecisionsPartiallyPublished
		case errors.Is(err, artifactscan.ErrStateLocked):
			return PurgeResult{}, ErrStateLocked
		case errors.Is(err, artifactscan.ErrInvalidPurgeRequest):
			return PurgeResult{}, ErrInvalidPurgeRequest
		default:
			return PurgeResult{}, ErrPurgeUnavailable
		}
	}

	// Only clear supersededInventory and reload when a replacement inventory
	// was actually written (at least one file moved).
	if res.MovedCount > 0 || res.PartialCount > 0 {
		s.readMu.Lock()
		s.supersededInventory = nil
		s.identity = nil
		s.memberIndex = nil
		if s.previewCache != nil {
			s.previewCache.invalidate()
		}
		s.load(s.currentTime())
		invGen = s.invGen
		s.readMu.Unlock()
	}

	// If this was a first-step purge (overrideCooldown == false) and one or more
	// bundles were refused solely with recently-modified, issue a short-lived
	// single-use challenge bound to those exact bundles and current invGen.
	challenge := ""
	if !req.OverrideCooldown {
		cooldownTargets := map[string]string{}
		for _, r := range res.Results {
			if r.Outcome == "refused" && r.ErrorCode == "recently-modified" && r.ID != "" && r.Digest != "" {
				cooldownTargets[r.ID] = r.Digest
			}
		}
		if len(cooldownTargets) > 0 {
			challenge = s.issueCooldownChallenge(s.currentTime(), invGen, cooldownTargets)
		}
	}

	return convertPurgeResult(res, s.View(), challenge), nil
}

func (s *Service) Close() {
	s.mu.Lock()
	s.closed = true
	cancel, done, opCancel := s.cancel, s.done, s.opCancel
	s.mu.Unlock()
	s.closeOnce.Do(func() {
		if s.closedCh != nil {
			close(s.closedCh)
		}
	})
	if opCancel != nil {
		opCancel()
	}
	if s.previewCache != nil {
		s.previewCache.close()
	}
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
	s.opWG.Wait()
}
