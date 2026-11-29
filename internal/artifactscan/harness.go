package artifactscan

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jochenrieger/aid/internal/pathmatch"
)

const (
	harnessMaxDepth            = 16
	harnessMaxFilesPerBucket   = 25000
	harnessMaxEntriesPerBucket = 50000
	harnessMaxProviderEntries  = 180
	maxHarnessRollups          = 200
	harnessMaxTotalSeconds     = 10.0
	harnessTopDirLimit         = 10
	harnessReadDirBatch        = 128
	harnessMaxWarnings         = 100
)

var harnessExcludedDirs = set(".system_generated skills plugins extensions mcp keychain sessions transcripts .ssh .aws .gnupg .config .keychain")
var harnessExcludedFiles = set("auth.json settings.json settings.local.json config.json credentials.json .credentials.json")
var harnessExcludedExts = set(".db .sqlite .sqlite3 .sqlite-wal .sqlite-shm .sqlite-journal .sqlite3-wal .sqlite3-shm .sqlite3-journal .db-wal .db-shm .db-journal .pem .key .p12 .pfx .env")
var harnessBrainMediaExts = set(".png .jpg .jpeg .gif .webp .mp4 .webm .mov")

func inferHarnessName(p string) string {
	low := pyLower(fsDecode(p))
	switch {
	case strings.Contains(low, "/.t3/"):
		return "t3"
	case strings.Contains(low, "/.codex/"):
		return "codex"
	case strings.Contains(low, "/.claude/"):
		return "claude"
	case strings.Contains(low, "/.gemini/"):
		return "gemini"
	case strings.Contains(low, "/.cursor/"):
		return "cursor"
	case p == "/private/tmp" || p == "/tmp":
		return "system-temp"
	default:
		return "harness"
	}
}

func inferHarnessBucketKind(p string) string {
	base := pyLower(filepath.Base(p))
	switch {
	case base == "worktrees":
		return "worktrees"
	case base == "brain":
		return "brain"
	case p == "/private/tmp" || p == "/tmp":
		return "shared-temp"
	default:
		return "bucket"
	}
}

func harnessRollupID(harness, bucket, path string) string {
	h := sha256.Sum256([]byte("harness\x00" + harness + "\x00" + bucket + "\x00" + fsDecode(path)))
	return "hr-" + hex.EncodeToString(h[:8])
}

func harnessEntryAllowed(name string, isDir bool) bool {
	if !safeEntry(name) {
		return false
	}
	low := pyLower(fsDecode(name))
	if isDir {
		if harnessExcludedDirs[low] {
			return false
		}
		for excl := range harnessExcludedDirs {
			if pathmatch.Equal(name, excl) {
				return false
			}
		}
		return true
	}
	if harnessExcludedFiles[low] || strings.Contains(low, "transcript") {
		return false
	}
	for excl := range harnessExcludedFiles {
		if pathmatch.Equal(name, excl) {
			return false
		}
	}
	// Exclude SQLite databases and their WAL/SHM/journal sidecar variants consistently.
	if strings.Contains(low, ".sqlite") {
		return false
	}
	for _, sfx := range []string{".db-wal", ".db-shm", ".db-journal"} {
		if strings.HasSuffix(low, sfx) {
			return false
		}
	}
	ext := suffix(low)
	if harnessExcludedExts[ext] {
		return false
	}
	return true
}

func incompleteHarnessRollup(spec harnessBucketSpec, warnings ...string) object {
	cleaned := uniqueStrings(warnings)
	if len(cleaned) > harnessMaxWarnings {
		cleaned = cleaned[:harnessMaxWarnings]
	}
	rollup := object{
		"id":        harnessRollupID(spec.harness, spec.bucket, spec.path),
		"harness":   spec.harness,
		"bucket":    spec.bucket,
		"path":      fsDecode(spec.path),
		"protected": true,
		"files":     json.Number("0"),
		"bytes":     json.Number("0"),
		"age_buckets": object{
			"under_7d":  object{"files": json.Number("0"), "bytes": json.Number("0")},
			"days_7_30": object{"files": json.Number("0"), "bytes": json.Number("0")},
			"over_30d":  object{"files": json.Number("0"), "bytes": json.Number("0")},
		},
		"top_dirs": []any{},
		"complete": false,
		"warnings": stringsArray(cleaned),
	}
	if spec.kind == "worktrees" {
		rollup["worktrees"] = object{
			"registered":     json.Number("0"),
			"orphaned":       json.Number("0"),
			"unknown":        json.Number("0"),
			"orphaned_bytes": json.Number("0"),
		}
	}
	return rollup
}

func discoverAntigravityBrainBuckets(ctx context.Context, agProviders string, uid uint32, nowFn func() time.Time, deadline time.Time, maxProviders int) ([]harnessBucketSpec, object) {
	if maxProviders <= 0 {
		maxProviders = harnessMaxProviderEntries
	}
	agSpec := harnessBucketSpec{
		harness: "t3",
		bucket:  "antigravity-brain",
		path:    agProviders,
		kind:    "brain",
	}
	if ctx.Err() != nil {
		return nil, nil
	}
	if nowFn().After(deadline) {
		if _, err := os.Lstat(agProviders); err == nil || !errors.Is(err, os.ErrNotExist) {
			return nil, incompleteHarnessRollup(agSpec, "Harness scan time budget exhausted before provider discovery")
		}
		return nil, nil
	}
	provAnchor, err := openAnchoredDir(agProviders)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, incompleteHarnessRollup(agSpec, fmt.Sprintf("Harness provider directory could not be opened: %v", err))
	}
	defer provAnchor.Close()
	provMeta, err := fileMetadata(provAnchor.info)
	if err != nil || !provMeta.Mode.IsDir() || provMeta.UID != uid {
		return nil, incompleteHarnessRollup(agSpec, "Harness provider directory failed ownership or directory verification")
	}

	var provNames []string
	var warnings []string
	addWarn := func(msg string) {
		if len(warnings) < harnessMaxWarnings {
			warnings = append(warnings, msg)
		}
	}
	seenCount := 0
	incomplete := false
	for {
		if ctx.Err() != nil {
			incomplete = true
			addWarn("Harness provider discovery cancelled before completion")
			break
		}
		if nowFn().After(deadline) {
			incomplete = true
			addWarn("Harness scan time budget exhausted during provider discovery")
			break
		}
		batchSize := harnessReadDirBatch
		if rem := maxProviders - seenCount + 1; rem < batchSize {
			batchSize = rem
		}
		batch, rerr := provAnchor.readDirEntries(batchSize)
		for _, entry := range batch {
			if seenCount >= maxProviders {
				incomplete = true
				addWarn("Harness provider discovery entry cap reached; some provider brains may be omitted")
				break
			}
			seenCount++
			name := entry.Name()
			if entry.Type()&os.ModeSymlink != 0 || !safeEntry(name) {
				continue
			}
			m, lerr := provAnchor.lstatChild(name)
			if lerr != nil {
				if !errors.Is(lerr, os.ErrNotExist) {
					incomplete = true
					addWarn("Harness provider discovery encountered unreadable entries")
				}
				continue
			}
			if !m.Mode.IsDir() || m.UID != uid {
				continue
			}
			provNames = append(provNames, name)
		}
		if incomplete {
			break
		}
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) {
				incomplete = true
				addWarn(fmt.Sprintf("Harness provider directory read failed: %v", rerr))
			}
			break
		}
	}
	sort.SliceStable(provNames, func(i, j int) bool { return pyLess(fsDecode(provNames[i]), fsDecode(provNames[j])) })
	out := make([]harnessBucketSpec, 0, len(provNames))
	for _, name := range provNames {
		if ctx.Err() != nil {
			incomplete = true
			addWarn("Harness provider discovery cancelled before inspecting all brains")
			break
		}
		if nowFn().After(deadline) {
			incomplete = true
			addWarn("Harness scan time budget exhausted during provider brain discovery")
			break
		}
		brainPath := filepath.Join(agProviders, name, "antigravity-acp", "brain")
		ba, berr := openAnchoredDir(brainPath)
		if berr == nil {
			ba.Close()
			out = append(out, harnessBucketSpec{
				harness: "t3",
				bucket:  "antigravity-brain",
				path:    brainPath,
				kind:    "brain",
			})
		} else if !errors.Is(berr, os.ErrNotExist) {
			incomplete = true
			addWarn(fmt.Sprintf("Harness provider brain directory could not be opened: %v", berr))
		}
	}
	var partialRollup object
	if incomplete {
		partialRollup = incompleteHarnessRollup(agSpec, warnings...)
	}
	return out, partialRollup
}

func defaultHarnessBuckets(ctx context.Context, home, sharedTemp string, includeSharedTemp bool, enabled map[string]bool, uid uint32, nowFn func() time.Time, deadline time.Time) ([]harnessBucketSpec, object) {
	allow := func(name string) bool { return enabled == nil || enabled[name] }
	var out []harnessBucketSpec
	var partialRollup object
	if allow("t3") {
		out = append(out,
			harnessBucketSpec{harness: "t3", bucket: "browser-artifacts", path: filepath.Join(home, ".t3/userdata/browser-artifacts"), kind: "bucket"},
			harnessBucketSpec{harness: "t3", bucket: "attachments", path: filepath.Join(home, ".t3/userdata/attachments"), kind: "bucket"},
			harnessBucketSpec{harness: "t3", bucket: "worktrees", path: filepath.Join(home, ".t3/worktrees"), kind: "worktrees"},
		)
		// Expand ~/.t3/userdata/providers/antigravity/*/antigravity-acp/brain using
		// bounded chunked ReadDir without following symlinks, respecting the shared deadline.
		agProviders := filepath.Join(home, ".t3/userdata/providers/antigravity")
		var brainSpecs []harnessBucketSpec
		brainSpecs, partialRollup = discoverAntigravityBrainBuckets(ctx, agProviders, uid, nowFn, deadline, harnessMaxProviderEntries)
		out = append(out, brainSpecs...)
	}
	if allow("codex") {
		out = append(out,
			harnessBucketSpec{harness: "codex", bucket: "tmp", path: filepath.Join(home, ".codex/.tmp"), kind: "bucket"},
			harnessBucketSpec{harness: "codex", bucket: "generated-images", path: filepath.Join(home, ".codex/generated_images"), kind: "bucket"},
			harnessBucketSpec{harness: "codex", bucket: "visualizations", path: filepath.Join(home, ".codex/visualizations"), kind: "bucket"},
			harnessBucketSpec{harness: "codex", bucket: "worktrees", path: filepath.Join(home, ".codex/worktrees"), kind: "worktrees"},
		)
	}
	if allow("claude") {
		out = append(out,
			harnessBucketSpec{harness: "claude", bucket: "file-history", path: filepath.Join(home, ".claude/file-history"), kind: "bucket"},
			harnessBucketSpec{harness: "claude", bucket: "worktrees", path: filepath.Join(home, ".claude/worktrees"), kind: "worktrees"},
		)
	}
	if allow("gemini") {
		out = append(out,
			harnessBucketSpec{harness: "gemini", bucket: "tmp", path: filepath.Join(home, ".gemini/tmp"), kind: "bucket"},
			harnessBucketSpec{harness: "gemini", bucket: "antigravity-brain", path: filepath.Join(home, ".gemini/antigravity/brain"), kind: "brain"},
		)
	}
	if allow("cursor") {
		out = append(out,
			harnessBucketSpec{harness: "cursor", bucket: "tmp", path: filepath.Join(home, ".cursor/tmp"), kind: "bucket"},
			harnessBucketSpec{harness: "cursor", bucket: "browser-logs", path: filepath.Join(home, ".cursor/browser-logs"), kind: "bucket"},
		)
	}
	if allow("system-temp") && includeSharedTemp && sharedTemp != "" {
		out = append(out, harnessBucketSpec{
			harness: "system-temp",
			bucket:  "shared-tmp",
			path:    sharedTemp,
			kind:    "shared-temp",
		})
	}
	return out, partialRollup
}

// isUnmountedVolumePath reports whether absPath targets an external /Volumes/<name>
// volume whose mount point is absent or an empty unmounted placeholder.
func isUnmountedVolumePath(absPath string) bool {
	if !strings.HasPrefix(absPath, "/Volumes/") {
		return false
	}
	rest := strings.TrimPrefix(absPath, "/Volumes/")
	volName, _, _ := strings.Cut(rest, "/")
	if volName == "" {
		return false
	}
	volPath := "/Volumes/" + volName
	volInfo, err := os.Lstat(volPath)
	if err != nil {
		return true
	}
	if volInfo.Mode()&os.ModeSymlink != 0 {
		return false
	}
	if !volInfo.IsDir() {
		return true
	}
	volsRoot, err := os.Lstat("/Volumes")
	if err == nil {
		vm, err1 := fileMetadata(volInfo)
		rm, err2 := fileMetadata(volsRoot)
		if err1 == nil && err2 == nil && vm.Dev == rm.Dev {
			if entries, rerr := os.ReadDir(volPath); rerr == nil && len(entries) == 0 {
				return true
			}
		}
	}
	return false
}

// splitRawFilePath splits a raw (uncleaned) file path into its raw parent
// directory expression and exact leaf filename without calling filepath.Dir or
// filepath.Clean (which would collapse intermediate "symlink/.." segments).
func splitRawFilePath(raw string) (parentRaw, leaf string, ok bool) {
	if raw == "" || strings.HasSuffix(raw, "/") {
		return "", "", false
	}
	idx := strings.LastIndexByte(raw, '/')
	if idx < 0 {
		if raw == "." || raw == ".." {
			return "", "", false
		}
		return ".", raw, true
	}
	leaf = raw[idx+1:]
	if leaf == "" || leaf == "." || leaf == ".." {
		return "", "", false
	}
	if idx == 0 {
		return "/", leaf, true
	}
	return raw[:idx], leaf, true
}

// verifyWorktreeAdminGitDir verifies that canonicalGitdir is a genuine
// administrative worktree gitdir (<main-git-dir>/worktrees/<id>) whose
// grandparent is an owned real Git common dir containing valid HEAD and objects,
// AND whose own admin directory contains valid owned regular HEAD and commondir
// files with commondir resolving back to that same Git common dir.
func verifyWorktreeAdminGitDir(ctx context.Context, gitdirAnchor *dirAnchor, canonicalGitdir string, uid uint32) bool {
	segs := strings.Split(strings.TrimPrefix(canonicalGitdir, "/"), "/")
	if len(segs) < 3 {
		return false
	}
	if segs[len(segs)-2] != "worktrees" {
		return false
	}
	commonDir := "/" + strings.Join(segs[:len(segs)-2], "/")
	commonAnchor, err := openAnchoredDir(commonDir)
	if err != nil {
		return false
	}
	defer commonAnchor.Close()
	if !verifyGitCommonDirAnchor(commonAnchor, uid) {
		return false
	}
	// Verify the linked worktree admin dir itself has a valid owned regular HEAD
	// using parseGitHead (must be a valid refs/... target or 40/64-char hex OID).
	headData, _, headFound, headErr := gitdirAnchor.readBoundedRegular(ctx, "HEAD", uid, 4096)
	if !headFound || headErr != nil {
		return false
	}
	if _, err := parseGitHead(headData); err != nil {
		return false
	}
	// Verify the linked worktree admin dir has a valid owned regular commondir
	// that resolves back to the verified common Git directory without symlinks.
	commonData, _, commonFound, commonErr := gitdirAnchor.readBoundedRegular(ctx, "commondir", uid, 4096)
	if !commonFound || commonErr != nil {
		return false
	}
	rawCommon := strings.TrimSuffix(string(commonData), "\n")
	rawCommon = strings.TrimSuffix(rawCommon, "\r")
	if rawCommon == "" || strings.ContainsAny(rawCommon, "\r\n\x00") || strings.TrimSpace(rawCommon) != rawCommon {
		return false
	}
	resolvedCommon, _, rerr := openAnchoredRawPath(canonicalGitdir, rawCommon, uid)
	if rerr != nil {
		return false
	}
	defer resolvedCommon.Close()
	return os.SameFile(resolvedCommon.info, commonAnchor.info)
}

// classifyWorktreeNoSubprocess classifies a Git linked worktree directory as
// "registered", "orphaned", or "unknown" WITHOUT spawning a git subprocess.
// It uses anchored no-follow traversal on raw path segments (never collapsing
// symlink/.. via filepath.Clean or filepath.Dir), verifies the resolved gitdir
// lives under a genuine <git-common-dir>/worktrees/<id> directory, supports
// absolute and Git 2.48+ relative gitdir/back-pointer paths, treats unmounted
// /Volumes/ and symlinks as "unknown", and checks (dev, ino) via os.SameFile.
func classifyWorktreeNoSubprocess(ctx context.Context, worktreeDir string, uid uint32) string {
	wtAnchor, err := openAnchoredDir(worktreeDir)
	if err != nil {
		return "unknown"
	}
	defer wtAnchor.Close()

	dotGitData, dotGitInfo, found, err := wtAnchor.readBoundedRegular(ctx, ".git", uid, 4096)
	if !found || err != nil || dotGitInfo == nil {
		return "unknown"
	}
	line := strings.TrimSuffix(string(dotGitData), "\n")
	line = strings.TrimSuffix(line, "\r")
	if strings.ContainsAny(line, "\r\n\x00") || !strings.HasPrefix(line, "gitdir: ") {
		return "unknown"
	}
	rawTarget := line[len("gitdir: "):]
	if rawTarget == "" || strings.TrimSpace(rawTarget) != rawTarget {
		return "unknown"
	}
	if strings.HasPrefix(rawTarget, "/Volumes/") && isUnmountedVolumePath(rawTarget) {
		return "unknown"
	}

	gitdirAnchor, canonicalGitdir, err := openAnchoredRawPath(worktreeDir, rawTarget, uid)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && !isPermissionError(err) {
			// Check whether a relative target resolves under an unmounted /Volumes/ path.
			if !strings.HasPrefix(rawTarget, "/") {
				joined := filepath.Clean(filepath.Join(worktreeDir, rawTarget))
				if isUnmountedVolumePath(joined) {
					return "unknown"
				}
			}
			return "orphaned"
		}
		return "unknown"
	}
	defer gitdirAnchor.Close()

	gm, err := fileMetadata(gitdirAnchor.info)
	if err != nil || !gm.Mode.IsDir() || gm.UID != uid {
		return "unknown"
	}
	if !verifyWorktreeAdminGitDir(ctx, gitdirAnchor, canonicalGitdir, uid) {
		return "unknown"
	}

	backData, _, backFound, backErr := gitdirAnchor.readBoundedRegular(ctx, "gitdir", uid, 4096)
	if !backFound {
		return "orphaned"
	}
	if backErr != nil {
		return "unknown"
	}
	backLine := strings.TrimSuffix(string(backData), "\n")
	backLine = strings.TrimSuffix(backLine, "\r")
	if backLine == "" || strings.ContainsAny(backLine, "\r\n\x00") || strings.TrimSpace(backLine) != backLine {
		return "unknown"
	}
	if strings.HasPrefix(backLine, "/Volumes/") && isUnmountedVolumePath(backLine) {
		return "unknown"
	}

	backParentRaw, backBase, ok := splitRawFilePath(backLine)
	if !ok {
		return "unknown"
	}
	backParentAnchor, _, err := openAnchoredRawPath(canonicalGitdir, backParentRaw, uid)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && !isPermissionError(err) {
			if !strings.HasPrefix(backLine, "/") {
				joined := filepath.Clean(filepath.Join(canonicalGitdir, backLine))
				if isUnmountedVolumePath(joined) {
					return "unknown"
				}
			}
			return "orphaned"
		}
		return "unknown"
	}
	defer backParentAnchor.Close()

	backInfo, err := backParentAnchor.lstatChildInfo(backBase)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "orphaned"
		}
		return "unknown"
	}
	if backInfo.Mode()&os.ModeSymlink != 0 || !backInfo.Mode().IsRegular() {
		return "unknown"
	}
	if os.SameFile(dotGitInfo, backInfo) {
		return "registered"
	}
	return "orphaned"
}

type ageBucketCounter struct {
	files int64
	bytes int64
}

type harnessStats struct {
	files   int64
	bytes   int64
	under7  ageBucketCounter
	days730 ageBucketCounter
	over30  ageBucketCounter
	seen    map[string]bool
}

func newHarnessStats() *harnessStats {
	return &harnessStats{seen: map[string]bool{}}
}

func (hs *harnessStats) addFile(m metadata, now time.Time) {
	hs.files++
	age := now.Sub(time.Unix(0, m.NS))
	var bucket *ageBucketCounter
	switch {
	case age < 7*24*time.Hour:
		bucket = &hs.under7
	case age <= 30*24*time.Hour:
		bucket = &hs.days730
	default:
		bucket = &hs.over30
	}
	bucket.files++
	key := strconv.FormatUint(m.Dev, 10) + ":" + strconv.FormatUint(m.Ino, 10)
	if !hs.seen[key] {
		hs.seen[key] = true
		hs.bytes += m.Size
		bucket.bytes += m.Size
	}
}

type harnessTopDir struct {
	name           string
	path           string
	files          int64
	bytes          int64
	worktreeStatus string
	count          int
}

func sharedTempPrefix(name string) string {
	known := []string{
		".aid-cache-", "claude-", "playwright-", "playwright_",
		"t3-", "codex-", "chromium-", "puppeteer-", "agent-artifacts-",
		"go-build", "vitest-", "pytest-",
	}
	for _, p := range known {
		if strings.HasPrefix(name, p) {
			return p + "*"
		}
	}
	if idx := strings.IndexByte(name, '-'); idx > 0 && idx < len(name)-1 {
		return name[:idx+1] + "*"
	}
	return name
}

type harnessWalkBudget struct {
	ctx        context.Context
	uid        uint32
	now        time.Time
	nowFn      func() time.Time
	deadline   time.Time
	maxFiles   int
	maxEntries int
	files      int
	entries    int
	limited    bool
	hadError   bool
	warnings   []string
	warnSeen   map[string]bool
}

func (b *harnessWalkBudget) addWarning(msg string) {
	if msg == "" {
		return
	}
	if b.warnSeen == nil {
		b.warnSeen = map[string]bool{}
	}
	if b.warnSeen[msg] || len(b.warnings) >= harnessMaxWarnings {
		return
	}
	b.warnSeen[msg] = true
	b.warnings = append(b.warnings, msg)
}

func (b *harnessWalkBudget) recordError(msg string) {
	b.hadError = true
	b.addWarning(msg)
}

func (b *harnessWalkBudget) ok() bool {
	if b.ctx.Err() != nil {
		b.limited = true
		return false
	}
	if b.files >= b.maxFiles {
		b.addWarning("Harness rollup file budget reached; totals reflect observed files only")
		b.limited = true
		return false
	}
	if b.maxEntries > 0 && b.entries >= b.maxEntries {
		b.addWarning("Harness rollup entry budget reached; totals reflect observed files only")
		b.limited = true
		return false
	}
	if !b.deadline.IsZero() && !b.nowFn().Before(b.deadline) {
		b.addWarning("Harness rollup time budget reached; totals reflect observed files only")
		b.limited = true
		return false
	}
	return true
}

// forEachDirEntryChunked streams directory entries in bounded chunks of
// harnessReadDirBatch while enforcing entry/file/time budgets during enumeration
// and marking the rollup incomplete on any read error.
func forEachDirEntryChunked(anchor *dirAnchor, budget *harnessWalkBudget, visit func(fs.DirEntry)) {
	for {
		if !budget.ok() {
			return
		}
		batch, err := anchor.readDirEntries(harnessReadDirBatch)
		for _, entry := range batch {
			if !budget.ok() {
				return
			}
			budget.entries++
			visit(entry)
		}
		if err != nil {
			if err != io.EOF {
				budget.recordError("Harness rollup encountered unreadable directory entries; totals reflect observed files only")
			}
			return
		}
	}
}

func walkHarnessSubtree(anchor *dirAnchor, depth int, brainMode, inScratch bool, budget *harnessWalkBudget, bucketStats *harnessStats, dirFiles *int64, dirBytes *int64, dirSeen map[string]bool) {
	if !budget.ok() {
		return
	}
	if depth > harnessMaxDepth {
		budget.addWarning("Harness rollup depth limit reached; totals reflect observed files only")
		budget.limited = true
		return
	}
	forEachDirEntryChunked(anchor, budget, func(entry fs.DirEntry) {
		name := entry.Name()
		if entry.Type()&os.ModeSymlink != 0 {
			return
		}
		m, err := anchor.lstatChild(name)
		if err != nil {
			if !os.IsNotExist(err) {
				budget.recordError("Harness rollup encountered unreadable entries; totals reflect observed files only")
			}
			return
		}
		if m.Mode&os.ModeSymlink != 0 || m.UID != budget.uid {
			return
		}
		if m.Mode.IsDir() {
			if !harnessEntryAllowed(name, true) {
				return
			}
			childScratch := inScratch || (brainMode && pathmatch.Equal(name, "scratch"))
			childAnchor, err := anchor.openChildDir(name)
			if err != nil {
				if !os.IsNotExist(err) {
					budget.recordError("Harness rollup encountered unreadable subdirectories; totals reflect observed files only")
				}
				return
			}
			walkHarnessSubtree(childAnchor, depth+1, brainMode, childScratch, budget, bucketStats, dirFiles, dirBytes, dirSeen)
			childAnchor.Close()
		} else if m.Mode.IsRegular() {
			if !harnessEntryAllowed(name, false) {
				return
			}
			if brainMode && !inScratch {
				ext := suffix(pyLower(fsDecode(name)))
				if !harnessBrainMediaExts[ext] {
					return
				}
			}
			budget.files++
			bucketStats.addFile(m, budget.now)
			if dirFiles != nil {
				*dirFiles++
			}
			if dirBytes != nil && dirSeen != nil {
				key := strconv.FormatUint(m.Dev, 10) + ":" + strconv.FormatUint(m.Ino, 10)
				if !dirSeen[key] {
					dirSeen[key] = true
					*dirBytes += m.Size
				}
			}
		}
	})
}

func collectSingleHarnessBucket(ctx context.Context, spec harnessBucketSpec, uid uint32, nowFn func() time.Time, deadline time.Time) (object, bool) {
	return collectSingleHarnessBucketWithLimits(ctx, spec, uid, nowFn, deadline, harnessMaxFilesPerBucket, harnessMaxEntriesPerBucket)
}

func collectSingleHarnessBucketWithLimits(ctx context.Context, spec harnessBucketSpec, uid uint32, nowFn func() time.Time, deadline time.Time, maxFiles, maxEntries int) (object, bool) {
	if nowFn().After(deadline) {
		if spec.configured {
			return incompleteHarnessRollup(spec, "Harness scan time budget exhausted"), true
		}
		if _, err := os.Lstat(spec.path); err == nil || !errors.Is(err, os.ErrNotExist) {
			return incompleteHarnessRollup(spec, "Harness scan time budget exhausted"), true
		}
		return nil, false
	}
	anchor, err := openAnchoredDir(spec.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false
		}
		return incompleteHarnessRollup(spec, fmt.Sprintf("Harness bucket could not be opened: %v", err)), true
	}
	defer anchor.Close()
	meta, err := fileMetadata(anchor.info)
	if err != nil || !meta.Mode.IsDir() {
		return incompleteHarnessRollup(spec, "Harness bucket is not an accessible directory"), true
	}
	if spec.kind != "shared-temp" && meta.UID != uid {
		return incompleteHarnessRollup(spec, "Harness bucket is not owned by the current user"), true
	}
	now := nowFn().UTC()
	budget := &harnessWalkBudget{
		ctx:        ctx,
		uid:        uid,
		now:        now,
		nowFn:      nowFn,
		deadline:   deadline,
		maxFiles:   maxFiles,
		maxEntries: maxEntries,
	}
	stats := newHarnessStats()
	topDirs := []harnessTopDir{}
	var wtRegistered, wtOrphaned, wtUnknown int64
	var wtOrphanedBytes int64

	if spec.kind == "shared-temp" {
		groups := map[string]*harnessTopDir{}
		groupSeen := map[string]map[string]bool{}
		forEachDirEntryChunked(anchor, budget, func(entry fs.DirEntry) {
			name := entry.Name()
			if entry.Type()&os.ModeSymlink != 0 {
				return
			}
			m, err := anchor.lstatChild(name)
			if err != nil {
				if !os.IsNotExist(err) {
					budget.recordError("Harness rollup encountered unreadable entries; totals reflect observed files only")
				}
				return
			}
			if m.Mode&os.ModeSymlink != 0 || m.UID != uid {
				return
			}
			prefix := sharedTempPrefix(fsDecode(name))
			g := groups[prefix]
			if g == nil {
				g = &harnessTopDir{name: prefix, path: filepath.Join(spec.path, name)}
				groups[prefix] = g
				groupSeen[prefix] = map[string]bool{}
			}
			g.count++
			if g.count > 1 {
				g.path = spec.path
			}
			if m.Mode.IsDir() {
				if !harnessEntryAllowed(name, true) {
					return
				}
				childAnchor, err := anchor.openChildDir(name)
				if err != nil {
					if !os.IsNotExist(err) {
						budget.recordError("Harness rollup encountered unreadable subdirectories; totals reflect observed files only")
					}
					return
				}
				walkHarnessSubtree(childAnchor, 1, false, false, budget, stats, &g.files, &g.bytes, groupSeen[prefix])
				childAnchor.Close()
			} else if m.Mode.IsRegular() {
				if !harnessEntryAllowed(name, false) {
					return
				}
				budget.files++
				stats.addFile(m, now)
				g.files++
				key := strconv.FormatUint(m.Dev, 10) + ":" + strconv.FormatUint(m.Ino, 10)
				if !groupSeen[prefix][key] {
					groupSeen[prefix][key] = true
					g.bytes += m.Size
				}
			}
		})
		for _, g := range groups {
			if g.files > 0 || g.bytes > 0 {
				topDirs = append(topDirs, *g)
			}
		}
	} else if spec.kind == "worktrees" {
		classifyAndWalk := func(label, wtPath string, wtAnchor *dirAnchor) {
			status := classifyWorktreeNoSubprocess(ctx, wtPath, uid)
			var df, db int64
			dSeen := map[string]bool{}
			walkHarnessSubtree(wtAnchor, 1, false, false, budget, stats, &df, &db, dSeen)
			switch status {
			case "registered":
				wtRegistered++
			case "orphaned":
				wtOrphaned++
				wtOrphanedBytes += db
			default:
				wtUnknown++
			}
			topDirs = append(topDirs, harnessTopDir{
				name:           label,
				path:           wtPath,
				files:          df,
				bytes:          db,
				worktreeStatus: status,
			})
		}
		forEachDirEntryChunked(anchor, budget, func(entry fs.DirEntry) {
			name := entry.Name()
			if entry.Type()&os.ModeSymlink != 0 || !harnessEntryAllowed(name, true) {
				return
			}
			m, err := anchor.lstatChild(name)
			if err != nil {
				if !os.IsNotExist(err) {
					budget.recordError("Harness rollup encountered unreadable entries; totals reflect observed files only")
				}
				return
			}
			if m.Mode&os.ModeSymlink != 0 || !m.Mode.IsDir() || m.UID != uid {
				return
			}
			childAnchor, err := anchor.openChildDir(name)
			if err != nil {
				if !os.IsNotExist(err) {
					budget.recordError("Harness rollup encountered unreadable subdirectories; totals reflect observed files only")
				}
				return
			}
			defer childAnchor.Close()
			childPath := filepath.Join(spec.path, name)
			_, hasDotGit := childAnchor.lstatChild(".git")
			if hasDotGit == nil {
				classifyAndWalk(fsDecode(name), childPath, childAnchor)
				return
			}
			nestedFound := false
			forEachDirEntryChunked(childAnchor, budget, func(sub fs.DirEntry) {
				subName := sub.Name()
				if sub.Type()&os.ModeSymlink != 0 || !harnessEntryAllowed(subName, true) {
					return
				}
				sm, err := childAnchor.lstatChild(subName)
				if err != nil {
					if !os.IsNotExist(err) {
						budget.recordError("Harness rollup encountered unreadable entries; totals reflect observed files only")
					}
					return
				}
				if sm.Mode&os.ModeSymlink != 0 || !sm.Mode.IsDir() || sm.UID != uid {
					return
				}
				subAnchor, err := childAnchor.openChildDir(subName)
				if err != nil {
					if !os.IsNotExist(err) {
						budget.recordError("Harness rollup encountered unreadable subdirectories; totals reflect observed files only")
					}
					return
				}
				if _, gerr := subAnchor.lstatChild(".git"); gerr == nil {
					nestedFound = true
					classifyAndWalk(fsDecode(name)+"/"+fsDecode(subName), filepath.Join(childPath, subName), subAnchor)
				}
				subAnchor.Close()
			})
			if !nestedFound {
				// Reopen childAnchor for clean subtree walk since ReadDir exhausted its cursor.
				if freshAnchor, ferr := anchor.openChildDir(name); ferr == nil {
					classifyAndWalk(fsDecode(name), childPath, freshAnchor)
					freshAnchor.Close()
				} else {
					budget.recordError("Harness rollup encountered unreadable subdirectories; totals reflect observed files only")
				}
			}
		})
	} else {
		brainMode := spec.kind == "brain"
		forEachDirEntryChunked(anchor, budget, func(entry fs.DirEntry) {
			name := entry.Name()
			if entry.Type()&os.ModeSymlink != 0 {
				return
			}
			m, err := anchor.lstatChild(name)
			if err != nil {
				if !os.IsNotExist(err) {
					budget.recordError("Harness rollup encountered unreadable entries; totals reflect observed files only")
				}
				return
			}
			if m.Mode&os.ModeSymlink != 0 || m.UID != uid {
				return
			}
			if m.Mode.IsDir() {
				if !harnessEntryAllowed(name, true) {
					return
				}
				childAnchor, err := anchor.openChildDir(name)
				if err != nil {
					if !os.IsNotExist(err) {
						budget.recordError("Harness rollup encountered unreadable subdirectories; totals reflect observed files only")
					}
					return
				}
				var df, db int64
				dSeen := map[string]bool{}
				childScratch := brainMode && pathmatch.Equal(name, "scratch")
				walkHarnessSubtree(childAnchor, 1, brainMode, childScratch, budget, stats, &df, &db, dSeen)
				childAnchor.Close()
				if df > 0 || db > 0 {
					topDirs = append(topDirs, harnessTopDir{
						name:  fsDecode(name),
						path:  filepath.Join(spec.path, name),
						files: df,
						bytes: db,
					})
				}
			} else if m.Mode.IsRegular() {
				if !harnessEntryAllowed(name, false) {
					return
				}
				if brainMode {
					ext := suffix(pyLower(fsDecode(name)))
					if !harnessBrainMediaExts[ext] {
						return
					}
				}
				budget.files++
				stats.addFile(m, now)
			}
		})
	}

	sort.SliceStable(topDirs, func(i, j int) bool {
		if topDirs[i].bytes != topDirs[j].bytes {
			return topDirs[i].bytes > topDirs[j].bytes
		}
		if topDirs[i].files != topDirs[j].files {
			return topDirs[i].files > topDirs[j].files
		}
		return pyLess(topDirs[i].name, topDirs[j].name)
	})
	if len(topDirs) > harnessTopDirLimit {
		topDirs = topDirs[:harnessTopDirLimit]
	}
	topRows := make([]any, 0, len(topDirs))
	for _, td := range topDirs {
		row := object{
			"name":  td.name,
			"path":  fsDecode(td.path),
			"files": json.Number(strconv.FormatInt(td.files, 10)),
			"bytes": json.Number(strconv.FormatInt(td.bytes, 10)),
		}
		if td.worktreeStatus != "" {
			row["worktree_status"] = td.worktreeStatus
		}
		topRows = append(topRows, row)
	}
	warnings := uniqueStrings(budget.warnings)
	if len(warnings) > harnessMaxWarnings {
		warnings = warnings[:harnessMaxWarnings]
	}
	rollup := object{
		"id":        harnessRollupID(spec.harness, spec.bucket, spec.path),
		"harness":   spec.harness,
		"bucket":    spec.bucket,
		"path":      fsDecode(spec.path),
		"protected": true,
		"files":     json.Number(strconv.FormatInt(stats.files, 10)),
		"bytes":     json.Number(strconv.FormatInt(stats.bytes, 10)),
		"age_buckets": object{
			"under_7d":  object{"files": json.Number(strconv.FormatInt(stats.under7.files, 10)), "bytes": json.Number(strconv.FormatInt(stats.under7.bytes, 10))},
			"days_7_30": object{"files": json.Number(strconv.FormatInt(stats.days730.files, 10)), "bytes": json.Number(strconv.FormatInt(stats.days730.bytes, 10))},
			"over_30d":  object{"files": json.Number(strconv.FormatInt(stats.over30.files, 10)), "bytes": json.Number(strconv.FormatInt(stats.over30.bytes, 10))},
		},
		"top_dirs": topRows,
		"complete": !budget.limited && !budget.hadError,
		"warnings": stringsArray(warnings),
	}
	if spec.kind == "worktrees" {
		rollup["worktrees"] = object{
			"registered":     json.Number(strconv.FormatInt(wtRegistered, 10)),
			"orphaned":       json.Number(strconv.FormatInt(wtOrphaned, 10)),
			"unknown":        json.Number(strconv.FormatInt(wtUnknown, 10)),
			"orphaned_bytes": json.Number(strconv.FormatInt(wtOrphanedBytes, 10)),
		}
	}
	return rollup, true
}

func collectHarnessRollups(ctx context.Context, c config, home, sharedTempOverride string, includeSharedTemp bool, uid uint32, nowFn func() time.Time, begin time.Time, maxScanSeconds float64) []any {
	resolvedHome, err := resolveMissing(home)
	if err != nil {
		return []any{}
	}
	sharedTemp := c.sharedTemp
	if sharedTempOverride != "" {
		if r, err := resolveMissing(sharedTempOverride); err == nil {
			sharedTemp = r
			includeSharedTemp = true
		}
	}
	budgetSec := harnessMaxTotalSeconds
	if rem := maxScanSeconds - nowFn().Sub(begin).Seconds(); rem < budgetSec {
		budgetSec = rem
	}
	deadline := nowFn().Add(time.Duration(budgetSec * float64(time.Second)))

	var specs []harnessBucketSpec
	var partialDiscoveryRollup object
	if c.hasCustomHarnessList {
		for _, hr := range c.harnessRoots {
			hr.configured = true
			specs = append(specs, hr)
		}
	} else {
		specs, partialDiscoveryRollup = defaultHarnessBuckets(ctx, resolvedHome, sharedTemp, includeSharedTemp, c.enabledHarnesses, uid, nowFn, deadline)
	}

	seenPath := map[string]bool{}
	rollups := []any{}
	if partialDiscoveryRollup != nil {
		seenPath[text(partialDiscoveryRollup["path"])] = true
		rollups = append(rollups, partialDiscoveryRollup)
	}
	truncatedRollups := false
	for _, spec := range specs {
		if ctx.Err() != nil {
			break
		}
		if seenPath[spec.path] {
			continue
		}
		seenPath[spec.path] = true
		if row, ok := collectSingleHarnessBucket(ctx, spec, uid, nowFn, deadline); ok {
			if len(rollups) >= maxHarnessRollups {
				truncatedRollups = true
				break
			}
			rollups = append(rollups, row)
		}
	}
	if truncatedRollups {
		limitWarning := fmt.Sprintf("Harness rollup limit (%d) reached; additional harness buckets omitted", maxHarnessRollups)
		if partialDiscoveryRollup != nil {
			ws := []string{}
			for _, w := range arr(partialDiscoveryRollup["warnings"]) {
				ws = append(ws, text(w))
			}
			ws = uniqueStrings(append(ws, limitWarning))
			if len(ws) > harnessMaxWarnings {
				ws = ws[:harnessMaxWarnings]
			}
			partialDiscoveryRollup["warnings"] = stringsArray(ws)
			partialDiscoveryRollup["complete"] = false
		} else {
			if len(rollups) >= maxHarnessRollups {
				rollups = rollups[:maxHarnessRollups-1]
			}
			seenIDs := make(map[string]bool, len(rollups))
			for _, rv := range rollups {
				seenIDs[text(obj(rv)["id"])] = true
			}
			bucketName := "rollup-limit"
			for suffixNum := 1; seenIDs[harnessRollupID("harness", bucketName, resolvedHome)]; suffixNum++ {
				bucketName = fmt.Sprintf("rollup-limit-%d", suffixNum)
			}
			rollups = append(rollups, incompleteHarnessRollup(harnessBucketSpec{
				harness: "harness",
				bucket:  bucketName,
				path:    resolvedHome,
				kind:    "bucket",
			}, limitWarning))
		}
	}
	sort.SliceStable(rollups, func(i, j int) bool {
		a, b := obj(rollups[i]), obj(rollups[j])
		if text(a["harness"]) != text(b["harness"]) {
			return pyLess(text(a["harness"]), text(b["harness"]))
		}
		if text(a["bucket"]) != text(b["bucket"]) {
			return pyLess(text(a["bucket"]), text(b["bucket"]))
		}
		return pyLess(text(a["path"]), text(b["path"]))
	})
	return rollups
}

func validateAgeBucketObj(v any) error {
	m, ok := v.(object)
	if !ok {
		return fmt.Errorf("Malformed harness age bucket")
	}
	for _, k := range []string{"files", "bytes"} {
		z, ok := integer(m[k])
		if !ok || z.Sign() < 0 {
			return fmt.Errorf("Malformed harness age bucket %s", k)
		}
	}
	return nil
}

func validateHarnessRollups(ctx context.Context, v any) error {
	list, ok := v.([]any)
	if !ok || len(list) > 200 {
		return fmt.Errorf("Malformed harness_rollups")
	}
	ids := map[string]bool{}
	for _, item := range list {
		if err := ctx.Err(); err != nil {
			return err
		}
		m, ok := item.(object)
		if !ok {
			return fmt.Errorf("Malformed harness rollup entry")
		}
		for _, k := range []string{"id", "harness", "bucket", "path"} {
			if !isString(m[k]) || text(m[k]) == "" {
				return fmt.Errorf("Malformed harness rollup %s", k)
			}
		}
		id := text(m["id"])
		if ids[id] {
			return fmt.Errorf("Duplicate harness rollup id: %s", id)
		}
		ids[id] = true
		prot, ok := m["protected"].(bool)
		if !ok || !prot {
			return fmt.Errorf("Harness rollup must be protected")
		}
		if _, ok := m["complete"].(bool); !ok {
			return fmt.Errorf("Malformed harness rollup complete flag")
		}
		for _, k := range []string{"files", "bytes"} {
			z, ok := integer(m[k])
			if !ok || z.Sign() < 0 {
				return fmt.Errorf("Malformed harness rollup %s", k)
			}
		}
		ages, ok := m["age_buckets"].(object)
		if !ok {
			return fmt.Errorf("Malformed harness rollup age_buckets")
		}
		for _, ak := range []string{"under_7d", "days_7_30", "over_30d"} {
			if err := validateAgeBucketObj(ages[ak]); err != nil {
				return err
			}
		}
		tds, ok := m["top_dirs"].([]any)
		if !ok || len(tds) > harnessTopDirLimit {
			return fmt.Errorf("Malformed harness rollup top_dirs")
		}
		for _, tdv := range tds {
			td, ok := tdv.(object)
			if !ok || !isString(td["name"]) || !isString(td["path"]) {
				return fmt.Errorf("Malformed harness rollup top_dir")
			}
			for _, k := range []string{"files", "bytes"} {
				z, ok := integer(td[k])
				if !ok || z.Sign() < 0 {
					return fmt.Errorf("Malformed harness rollup top_dir %s", k)
				}
			}
			if ws, exists := td["worktree_status"]; exists && ws != nil {
				if !isString(ws) || !worktreeStatuses[text(ws)] {
					return fmt.Errorf("Malformed harness rollup worktree_status")
				}
			}
		}
		if wtVal, exists := m["worktrees"]; exists && wtVal != nil {
			wt, ok := wtVal.(object)
			if !ok {
				return fmt.Errorf("Malformed harness rollup worktrees")
			}
			for _, k := range []string{"registered", "orphaned", "unknown", "orphaned_bytes"} {
				z, ok := integer(wt[k])
				if !ok || z.Sign() < 0 {
					return fmt.Errorf("Malformed harness rollup worktrees.%s", k)
				}
			}
		}
		warns, ok := m["warnings"].([]any)
		if !ok || len(warns) > harnessMaxWarnings {
			return fmt.Errorf("Malformed harness rollup warnings")
		}
		for _, w := range warns {
			if !isString(w) {
				return fmt.Errorf("Malformed harness rollup warning")
			}
		}
	}
	return nil
}
