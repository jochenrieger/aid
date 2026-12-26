package artifactscan

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jochenrieger/aid/internal/pathmatch"
)

const (
	// DefaultMaxFiles is the default scanned-file ceiling for initial profiles.
	DefaultMaxFiles = 100000
	// DefaultMaxSeconds is the default wall-clock ceiling for initial profiles.
	DefaultMaxSeconds = 90
	// PrimaryConfigRelativePath is AID's default Artifacts config location under $HOME.
	PrimaryConfigRelativePath = ".config/aid/artifacts.json"
	// LegacyConfigRelativePath is the legacy standalone agent-artifacts config location.
	LegacyConfigRelativePath = ".config/agent-artifacts/roots.json"
	// MaxExcludeEntries bounds user-configured scan exclusion entries.
	MaxExcludeEntries = 100
	// MaxExcludePatternBytes bounds each exclusion pattern in UTF-8 bytes.
	MaxExcludePatternBytes = 256
)

// BuiltInHarnesses is the closed set of built-in agent harness preset IDs.
var BuiltInHarnesses = []string{"claude", "codex", "cursor", "gemini", "t3", "system-temp"}

// CommonWorkspaceDirNames are the conventional project directories auto-detected
// under $HOME on first run when no Work workspace roots are configured yet.
var CommonWorkspaceDirNames = []string{"dev", "Projects", "code", "src"}

// PrimaryConfigPath returns ~/.config/aid/artifacts.json for home.
func PrimaryConfigPath(home string) string {
	return filepath.Join(home, ".config", "aid", "artifacts.json")
}

// LegacyConfigPath returns ~/.config/agent-artifacts/roots.json for home.
func LegacyConfigPath(home string) string {
	return filepath.Join(home, ".config", "agent-artifacts", "roots.json")
}

// ResolveDefaultConfigPath selects ~/.config/aid/artifacts.json when present,
// falls back to ~/.config/agent-artifacts/roots.json when only the legacy file
// exists, and otherwise returns ~/.config/aid/artifacts.json for new profiles.
func ResolveDefaultConfigPath(home string) (path string, isLegacy bool) {
	primary := PrimaryConfigPath(home)
	if _, err := os.Lstat(primary); err == nil {
		return primary, false
	}
	legacy := LegacyConfigPath(home)
	if _, err := os.Lstat(legacy); err == nil {
		return legacy, true
	}
	return primary, false
}

// ValidHarnessID reports whether id is in BuiltInHarnesses.
func ValidHarnessID(id string) bool {
	for _, known := range BuiltInHarnesses {
		if id == known {
			return true
		}
	}
	return false
}

// ValidExcludePattern validates one directory/entry exclusion name or basename glob.
func ValidExcludePattern(pattern string) bool {
	if pattern == "" || len(pattern) > MaxExcludePatternBytes || !utf8.ValidString(pattern) {
		return false
	}
	if pattern == "." || pattern == ".." || strings.ContainsAny(pattern, "/\\") {
		return false
	}
	for _, r := range pattern {
		if r == utf8.RuneError || unicode.IsControl(r) {
			return false
		}
	}
	if _, err := filepath.Match(pattern, "sample"); err != nil {
		return false
	}
	return true
}

// DefaultRoot describes one entry in an initial agent-artifacts roots.json.
type DefaultRoot struct {
	Path     string `json:"path"`
	Mode     string `json:"mode"`
	MaxDepth int    `json:"max_depth"`
}

// DefaultProtectedRelativePaths are the home-relative protected roots written
// into initial profiles and always included in protectedLocations.
var DefaultProtectedRelativePaths = []string{
	".t3/userdata/browser-artifacts",
	".t3/userdata/attachments",
	".codex/generated_images",
	".codex/visualizations",
	".codex/.tmp",
	".claude/file-history",
}

// DefaultRoots builds the canonical initial scan roots for home and an optional
// already-resolved caller temporary directory. It auto-detects existing common
// workspace directories under home rather than hardcoding personal folders.
func DefaultRoots(home, resolvedTemp string) []DefaultRoot {
	return DefaultRootsForWorkspaces(home, resolvedTemp, nil)
}

// DefaultRootsForWorkspaces builds initial scan roots derived from configured
// Work workspace roots (when supplied), otherwise auto-detecting existing
// conventional project directories under home (~/dev, ~/Projects, ~/code, ~/src).
func DefaultRootsForWorkspaces(home, resolvedTemp string, workspaceRoots []string) []DefaultRoot {
	var roots []DefaultRoot
	seen := map[string]bool{}
	add := func(p, mode string, depth int) {
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		if seen[clean] {
			return
		}
		seen[clean] = true
		roots = append(roots, DefaultRoot{Path: clean, Mode: mode, MaxDepth: depth})
	}
	if len(workspaceRoots) > 0 {
		for _, ws := range workspaceRoots {
			ws = strings.TrimSpace(ws)
			if ws == "" || !filepath.IsAbs(ws) || strings.ContainsRune(ws, 0) {
				continue
			}
			clean := filepath.Clean(ws)
			if info, err := os.Lstat(clean); err == nil && info.Mode()&os.ModeSymlink != 0 {
				continue
			}
			add(clean, "discover", 7)
		}
	} else if home != "" {
		for _, dirName := range CommonWorkspaceDirNames {
			cand := filepath.Join(home, dirName)
			if info, err := os.Lstat(cand); err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
				add(cand, "discover", 7)
			}
		}
	}
	if home != "" {
		runsDir := filepath.Join(home, ".agent-runtime", "runs")
		if info, err := os.Lstat(runsDir); err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
			add(runsDir, "bundles", 8)
		}
	}
	add("/private/tmp", "bundles", 4)
	if resolvedTemp != "" && resolvedTemp != "/private/tmp" {
		add(resolvedTemp, "shallow", 0)
	}
	for _, relative := range DefaultProtectedRelativePaths {
		add(filepath.Join(home, relative), "protected", 12)
	}
	return roots
}

// DefaultProfileJSON renders the canonical initial artifacts.json payload.
func DefaultProfileJSON(home, resolvedTemp string) ([]byte, error) {
	return DefaultProfileJSONForWorkspaces(home, resolvedTemp, nil)
}

// DefaultProfileJSONForWorkspaces renders an initial artifacts.json payload
// seeded from configured Work workspace roots (or detected home folders).
func DefaultProfileJSONForWorkspaces(home, resolvedTemp string, workspaceRoots []string) ([]byte, error) {
	data, err := json.MarshalIndent(struct {
		Schema string         `json:"schema"`
		Roots  []DefaultRoot  `json:"roots"`
		Limits map[string]int `json:"limits"`
	}{
		Schema: rootSchema,
		Roots:  DefaultRootsForWorkspaces(home, resolvedTemp, workspaceRoots),
		Limits: map[string]int{"max_files": DefaultMaxFiles, "max_seconds": DefaultMaxSeconds},
	}, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

type rootSpec struct {
	path, mode string
	depth      int
}
type harnessBucketSpec struct {
	harness    string
	bucket     string
	path       string
	kind       string
	configured bool
}
type config struct {
	roots                []rootSpec
	harnessRoots         []harnessBucketSpec
	hasCustomHarnessList bool
	enabledHarnesses     map[string]bool // nil means all built-in harnesses auto-detected
	exclude              []string
	maxFiles             *big.Int
	seconds              float64
	protected            []string
	sharedTemp           string
}

func (c config) isExcluded(name string) bool {
	if len(c.exclude) == 0 || name == "" {
		return false
	}
	lowName := strings.ToLower(name)
	for _, pat := range c.exclude {
		if pathmatch.Equal(name, pat) {
			return true
		}
		if matched, err := filepath.Match(pat, name); err == nil && matched {
			return true
		}
		if matched, err := filepath.Match(strings.ToLower(pat), lowName); err == nil && matched {
			return true
		}
	}
	return false
}

func absolute(p, home string) (string, error) {
	if p == "~" {
		p = home
	} else if strings.HasPrefix(p, "~/") {
		p = filepath.Join(home, p[2:])
	} else if strings.HasPrefix(p, "~") {
		name, rest, _ := strings.Cut(p[1:], "/")
		account, err := user.Lookup(name)
		if err == nil {
			p = filepath.Join(account.HomeDir, rest)
		}
	}
	if strings.ContainsRune(p, 0) {
		return "", fmt.Errorf("path contains NUL")
	}
	return filepath.Abs(p)
}

// Non-strict resolution follows /tmp's platform alias and preserves nonexistent
// suffixes. All other root/state aliases are refused before traversal.
func resolveMissing(p string) (string, error) {
	r, e := filepath.EvalSymlinks(p)
	if e == nil {
		return r, nil
	}
	if !os.IsNotExist(e) {
		return "", e
	}
	parent := filepath.Dir(p)
	if parent == p {
		return p, nil
	}
	r, e = resolveMissing(parent)
	if e != nil {
		return "", e
	}
	return filepath.Join(r, filepath.Base(p)), nil
}
func checkAncestors(p string, tmp bool) error {
	for {
		v, e := os.Lstat(p)
		if e == nil && v.Mode()&os.ModeSymlink != 0 && (!tmp || p != "/tmp") {
			return fmt.Errorf("Refusing symlink in path: %s", p)
		}
		if e != nil && !os.IsNotExist(e) {
			return e
		}
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
		p = parent
	}
	return nil
}
func protectedLocations(home string) []string {
	result := []string{}
	seen := map[string]bool{}
	addPath := func(p string) {
		if !seen[p] {
			seen[p] = true
			result = append(result, p)
		}
	}
	add := func(parts ...string) { addPath(filepath.Join(append([]string{home}, parts...)...)) }
	for _, relative := range DefaultProtectedRelativePaths {
		addPath(filepath.Join(home, relative))
	}
	add(".claude", "projects")
	add(".claude", "worktrees")
	for _, s := range []string{"sessions", "runtime", "worktrees", "browser", "browser-profiles"} {
		add(".codex", s)
	}
	add(".gemini", "tmp")
	add(".gemini", "antigravity", "brain")
	add(".cursor", "tmp")
	add(".cursor", "browser-logs")
	for _, app := range []string{".t3", ".t3code", ".t3-code"} {
		for _, prefix := range []string{"", "userdata"} {
			for _, s := range []string{"attachments", "databases", "browser", "browser-profile", "browser-profiles", "browser-artifacts"} {
				add(app, prefix, s)
			}
		}
		add(app, "userdata")
		add(app, "worktrees")
	}
	return result
}

const ownerManagedReason = "owner-managed application storage"

func ownerManagedProtectedReason(p string, locations []string) string {
	for _, prefix := range locations {
		if within(p, prefix) {
			return ownerManagedReason
		}
	}
	return ""
}
func protectedReason(p string, locations []string) string {
	if reason := ownerManagedProtectedReason(p, locations); reason != "" {
		return reason
	}
	for _, part := range strings.Split(p, "/") {
		for _, name := range []string{"baselines", "baseline", "references", "reference"} {
			if pathmatch.Equal(part, name) {
				return "retained baseline or reference"
			}
		}
	}
	return ""
}

// memberProtectedReason is protectedReason for a file, checking each folder
// only once per scan.
func memberProtectedReason(p string, locations []string, dirs map[string]string) string {
	dir := filepath.Dir(p)
	reason, known := dirs[dir]
	if !known {
		reason = protectedReason(dir, locations)
		dirs[dir] = reason
	}
	if reason != "" {
		return reason
	}
	for _, location := range locations {
		if pathmatch.Equal(location, p) {
			return ownerManagedReason
		}
	}
	return protectedReason("/"+filepath.Base(p), nil)
}
func loadConfig(ctx context.Context, p, home string) (config, error) {
	value, e := readJSON(ctx, p, rootSchema)
	if e != nil {
		return config{}, e
	}
	return parseConfig(ctx, value, home)
}
func parseConfig(ctx context.Context, value object, home string) (config, error) {
	c := config{}
	var e error
	if text(value["schema"]) != rootSchema {
		return c, fmt.Errorf("Invalid schema; expected %s", rootSchema)
	}
	roots, ok := value["roots"].([]any)
	if !ok || len(roots) == 0 {
		return c, fmt.Errorf("Config must contain a nonempty roots list")
	}
	home, e = resolveMissing(home)
	if e != nil {
		return c, e
	}
	c.protected = protectedLocations(home)
	c.sharedTemp, e = resolveMissing("/tmp")
	if e != nil {
		return c, e
	}
	seen := map[string]int{}
	for _, v := range roots {
		if e = ctx.Err(); e != nil {
			return c, e
		}
		r := obj(v)
		path, ok := r["path"].(string)
		mode := text(r["mode"])
		if !ok || !modes[mode] {
			return c, fmt.Errorf("Each root needs a path and valid mode")
		}
		d, exists := r["max_depth"]
		if !exists {
			d = num(8)
		}
		z, ok := integer(d)
		if !ok || !z.IsInt64() || z.Sign() < 0 || z.Int64() > 100 {
			return c, fmt.Errorf("max_depth must be an integer from 0 to 100")
		}
		raw, e := fsEncode(path)
		if e != nil {
			return c, e
		}
		raw, e = absolute(raw, home)
		if e != nil {
			return c, e
		}
		for _, part := range strings.Split(raw, "/") {
			if !safeEntry(part) {
				return c, fmt.Errorf("Root is within a credentials/settings location: %s", raw)
			}
		}
		if i, e := os.Lstat(raw); e == nil && i.Mode()&os.ModeSymlink != 0 && raw != "/tmp" {
			return c, fmt.Errorf("Refusing symlink scan root: %s", raw)
		}
		canonical, e := resolveMissing(raw)
		if e != nil {
			return c, e
		}
		if e = checkAncestors(raw, true); e != nil {
			return c, e
		}
		if protectedReason(canonical, c.protected) != "" {
			mode = "protected"
		}
		for _, location := range c.protected {
			if pathmatch.ContainsDirectory(location, canonical) {
				mode = "protected"
				break
			}
		}
		if text(r["category"]) == "harness" {
			harnessName := strings.TrimSpace(text(r["harness"]))
			if harnessName == "" {
				harnessName = inferHarnessName(canonical)
			}
			bucketName := strings.TrimSpace(text(r["bucket"]))
			if bucketName == "" {
				bucketName = filepath.Base(canonical)
			}
			kind := strings.TrimSpace(text(r["kind"]))
			if kind == "" {
				kind = inferHarnessBucketKind(canonical)
			}
			if !harnessBucketKinds[kind] {
				return c, fmt.Errorf("Invalid harness bucket kind: %s", kind)
			}
			c.harnessRoots = append(c.harnessRoots, harnessBucketSpec{
				harness: harnessName,
				bucket:  bucketName,
				path:    canonical,
				kind:    kind,
			})
			c.hasCustomHarnessList = true
			addProtectedLocation(&c, canonical)
			// Harness entries stay exclusively in harness_roots + protected locations
			// and are never fed into the ordinary bundle scanner roots.
			continue
		}
		if i, ok := seen[canonical]; ok {
			if mode == "protected" {
				c.roots[i].mode = mode
			}
			continue
		}
		seen[canonical] = len(c.roots)
		c.roots = append(c.roots, rootSpec{canonical, mode, int(z.Int64())})
	}
	if hrVal, exists := value["harness_roots"]; exists && hrVal != nil {
		hrList, ok := hrVal.([]any)
		if !ok || len(hrList) > 100 {
			return c, fmt.Errorf("harness_roots must be an array of at most 100 entries")
		}
		c.hasCustomHarnessList = true
		for _, entry := range hrList {
			if e = ctx.Err(); e != nil {
				return c, e
			}
			m, ok := entry.(object)
			if !ok {
				return c, fmt.Errorf("Each harness_roots entry must be an object")
			}
			pathStr, ok := m["path"].(string)
			if !ok || pyBlank(pathStr) {
				return c, fmt.Errorf("Each harness_roots entry requires a path")
			}
			raw, err := fsEncode(pathStr)
			if err != nil {
				return c, err
			}
			raw, err = absolute(raw, home)
			if err != nil {
				return c, err
			}
			for _, part := range strings.Split(raw, "/") {
				if !safeEntry(part) {
					return c, fmt.Errorf("Harness root is within a credentials/settings location: %s", raw)
				}
			}
			if info, lerr := os.Lstat(raw); lerr == nil && info.Mode()&os.ModeSymlink != 0 && raw != "/tmp" {
				return c, fmt.Errorf("Refusing symlink harness root: %s", raw)
			}
			canonical, err := resolveMissing(raw)
			if err != nil {
				return c, err
			}
			if err = checkAncestors(raw, true); err != nil {
				return c, err
			}
			harnessName := strings.TrimSpace(text(m["harness"]))
			if harnessName == "" {
				harnessName = inferHarnessName(canonical)
			}
			bucketName := strings.TrimSpace(text(m["bucket"]))
			if bucketName == "" {
				bucketName = filepath.Base(canonical)
			}
			kind := strings.TrimSpace(text(m["kind"]))
			if kind == "" {
				kind = inferHarnessBucketKind(canonical)
			}
			if !harnessBucketKinds[kind] {
				return c, fmt.Errorf("Invalid harness_roots kind: %s", kind)
			}
			c.harnessRoots = append(c.harnessRoots, harnessBucketSpec{
				harness: harnessName,
				bucket:  bucketName,
				path:    canonical,
				kind:    kind,
			})
			addProtectedLocation(&c, canonical)
		}
	}
	if exVal, exists := value["exclude"]; exists && exVal != nil {
		exList, ok := exVal.([]any)
		if !ok || len(exList) > MaxExcludeEntries {
			return c, fmt.Errorf("exclude must be an array of at most %d patterns", MaxExcludeEntries)
		}
		seenEx := map[string]bool{}
		for _, entry := range exList {
			pat, ok := entry.(string)
			if !ok || !ValidExcludePattern(pat) {
				return c, fmt.Errorf("Invalid exclude pattern")
			}
			if !seenEx[pat] {
				seenEx[pat] = true
				c.exclude = append(c.exclude, pat)
			}
		}
	}
	if hVal, exists := value["harnesses"]; exists && hVal != nil {
		hList, ok := hVal.([]any)
		if !ok || len(hList) > len(BuiltInHarnesses) {
			return c, fmt.Errorf("harnesses must be an array of built-in harness names")
		}
		c.enabledHarnesses = make(map[string]bool, len(hList))
		for _, entry := range hList {
			name, ok := entry.(string)
			if !ok || !ValidHarnessID(name) || c.enabledHarnesses[name] {
				return c, fmt.Errorf("Invalid or duplicate harness name")
			}
			c.enabledHarnesses[name] = true
		}
	}
	// Re-apply effective protected set (including configured harness_roots) across
	// every ordinary scan root so overlapping roots always stay protected.
	for i := range c.roots {
		if c.roots[i].mode == "protected" {
			continue
		}
		if protectedReason(c.roots[i].path, c.protected) != "" {
			c.roots[i].mode = "protected"
			continue
		}
		for _, location := range c.protected {
			if pathmatch.ContainsDirectory(location, c.roots[i].path) {
				c.roots[i].mode = "protected"
				break
			}
		}
	}
	l := object{}
	if v, exists := value["limits"]; exists {
		var ok bool
		l, ok = v.(object)
		if !ok {
			return c, fmt.Errorf("limits must be an object")
		}
	}
	maximum, exists := l["max_files"]
	if !exists {
		maximum = num(DefaultMaxFiles)
	}
	c.maxFiles, ok = integer(maximum)
	if !ok || c.maxFiles.Sign() <= 0 {
		return c, fmt.Errorf("max_files must be a positive integer")
	}
	seconds, exists := l["max_seconds"]
	if !exists {
		seconds = num(DefaultMaxSeconds)
	}
	n, ok := seconds.(interface{ String() string })
	if !ok {
		return c, fmt.Errorf("max_seconds must be positive")
	}
	c.seconds, e = strconv.ParseFloat(n.String(), 64)
	if e != nil || c.seconds <= 0 || math.IsNaN(c.seconds) || math.IsInf(c.seconds, 0) {
		return c, fmt.Errorf("max_seconds must be positive and finite")
	}
	return c, nil
}
func addProtectedLocation(c *config, p string) {
	if p == "" {
		return
	}
	for _, existing := range c.protected {
		if pathmatch.Equal(existing, p) {
			return
		}
	}
	c.protected = append(c.protected, p)
}

func validateState(ctx context.Context, p, home string, c config, uid uint32) (string, error) {
	directory, e := absolute(p, home)
	if e != nil {
		return "", e
	}
	if e = ctx.Err(); e != nil {
		return "", e
	}
	if e = checkAncestors(directory, false); e != nil {
		return "", fmt.Errorf("Refusing symlink state directory or parent: %w", e)
	}
	for _, r := range c.roots {
		if pathmatch.ContainsDirectory(directory, r.path) || (r.mode != "shallow" && pathmatch.ContainsDirectory(r.path, directory)) {
			return "", fmt.Errorf("State directory overlaps traversed scan root: %s", r.path)
		}
	}
	for _, hr := range c.harnessRoots {
		if pathmatch.ContainsDirectory(directory, hr.path) || pathmatch.ContainsDirectory(hr.path, directory) {
			return "", fmt.Errorf("State directory overlaps configured harness root: %s", hr.path)
		}
	}
	if reason := ownerManagedProtectedReason(directory, c.protected); reason != "" {
		return "", fmt.Errorf("State directory overlaps protected storage (%s): %s", reason, directory)
	}
	i, e := (systemFS{}).Lstat(ctx, directory)
	if e == nil {
		if !i.Mode.IsDir() || i.UID != uid || i.Mode&(os.ModePerm|os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0700 {
			return "", fmt.Errorf("State directory must be a mode 0700 directory owned by the current user")
		}
	} else if !os.IsNotExist(e) {
		return "", e
	}
	return directory, nil
}

// PreviewPolicySpec is the validated read-only policy derived directly from
// parseConfig so artifact previews share exact parity with the scanner and
// purge policy (including full protectedLocations, harness_roots, inline
// category=="harness" entries, and custom exclusions).
type PreviewPolicySpec struct {
	AllowedRoots   []DefaultRoot
	ProtectedRoots []string
	Exclude        []string
}

// ParsePreviewPolicy validates raw artifacts.json / roots.json bytes with
// exact scanner parity and rejects foreign-user tilde expansions.
func ParsePreviewPolicy(ctx context.Context, raw []byte, home, stateDir string) (PreviewPolicySpec, error) {
	decoded, err := decodeJSON(ctx, raw)
	if err != nil {
		return PreviewPolicySpec{}, err
	}
	m, ok := decoded.(object)
	if !ok {
		return PreviewPolicySpec{}, fmt.Errorf("expected JSON object")
	}
	// Reject foreign-user tilde expansions (~other/...) in root and harness_roots paths.
	if rootsList, ok := m["roots"].([]any); ok {
		for _, v := range rootsList {
			if p, ok := obj(v)["path"].(string); ok && strings.HasPrefix(p, "~") && p != "~" && !strings.HasPrefix(p, "~/") {
				return PreviewPolicySpec{}, fmt.Errorf("foreign tilde expansion refused")
			}
		}
	}
	if hrList, ok := m["harness_roots"].([]any); ok {
		for _, v := range hrList {
			if p, ok := obj(v)["path"].(string); ok && strings.HasPrefix(p, "~") && p != "~" && !strings.HasPrefix(p, "~/") {
				return PreviewPolicySpec{}, fmt.Errorf("foreign tilde expansion refused")
			}
		}
	}
	c, err := parseConfig(ctx, m, home)
	if err != nil {
		return PreviewPolicySpec{}, err
	}
	protected := append([]string{}, c.protected...)
	if stateDir != "" && filepath.IsAbs(stateDir) {
		protected = append(protected, filepath.Clean(stateDir))
	}
	allowed := make([]DefaultRoot, 0, len(c.roots))
	for _, r := range c.roots {
		if r.mode == "protected" {
			protected = append(protected, r.path)
		} else {
			allowed = append(allowed, DefaultRoot{Path: r.path, Mode: r.mode, MaxDepth: r.depth})
		}
	}
	return PreviewPolicySpec{
		AllowedRoots:   allowed,
		ProtectedRoots: protected,
		Exclude:        append([]string{}, c.exclude...),
	}, nil
}

// EditableConfig is the typed representation of artifacts.json / roots.json
// exposed to the authenticated Settings API.
type EditableConfig struct {
	Roots                 []DefaultRoot
	Exclude               []string
	Harnesses             []string
	MaxFiles              int
	MaxSeconds            float64
	HasCustomHarnessRoots bool
}

const (
	// MaxEditableFiles and MaxEditableSeconds define the matching read/write
	// bounds for Settings-editable scan limits.
	MaxEditableFiles   = 10000000
	MaxEditableSeconds = 3600.0
)

// ParseEditableConfig parses and validates raw artifacts.json bytes into an
// EditableConfig. Omitted harnesses default to all BuiltInHarnesses.
func ParseEditableConfig(ctx context.Context, raw []byte, home string) (EditableConfig, error) {
	decoded, err := decodeJSON(ctx, raw)
	if err != nil {
		return EditableConfig{}, err
	}
	m, ok := decoded.(object)
	if !ok {
		return EditableConfig{}, fmt.Errorf("expected JSON object")
	}
	c, err := parseConfig(ctx, m, home)
	if err != nil {
		return EditableConfig{}, err
	}
	if c.maxFiles == nil || !c.maxFiles.IsInt64() || c.maxFiles.Int64() < 1 || c.maxFiles.Int64() > MaxEditableFiles {
		return EditableConfig{}, fmt.Errorf("max_files outside editable range (1..%d)", MaxEditableFiles)
	}
	if math.IsNaN(c.seconds) || math.IsInf(c.seconds, 0) || c.seconds <= 0 || c.seconds > MaxEditableSeconds {
		return EditableConfig{}, fmt.Errorf("max_seconds outside editable range (0..%g]", MaxEditableSeconds)
	}
	out := EditableConfig{
		Roots:                 make([]DefaultRoot, 0, len(c.roots)),
		Exclude:               append([]string{}, c.exclude...),
		MaxFiles:              int(c.maxFiles.Int64()),
		MaxSeconds:            c.seconds,
		HasCustomHarnessRoots: c.hasCustomHarnessList,
	}
	for _, r := range c.roots {
		out.Roots = append(out.Roots, DefaultRoot{Path: fsDecode(r.path), Mode: r.mode, MaxDepth: r.depth})
	}
	if c.enabledHarnesses == nil {
		out.Harnesses = append([]string{}, BuiltInHarnesses...)
	} else {
		out.Harnesses = make([]string, 0, len(c.enabledHarnesses))
		for _, id := range BuiltInHarnesses {
			if c.enabledHarnesses[id] {
				out.Harnesses = append(out.Harnesses, id)
			}
		}
	}
	return out, nil
}

// ValidateAndEncodeConfig validates an EditableConfig with the full scanner
// config and state-overlap rules, preserves any existing custom harness_roots
// and inline category=="harness" entries from existingRaw, and returns
// canonical JSON bytes ready for atomic write.
func ValidateAndEncodeConfig(ctx context.Context, cfg EditableConfig, existingRaw []byte, home, stateDir string, uid uint32) ([]byte, error) {
	if len(cfg.Roots) == 0 || len(cfg.Roots) > 200 {
		return nil, fmt.Errorf("roots must contain between 1 and 200 entries")
	}
	if len(cfg.Exclude) > MaxExcludeEntries {
		return nil, fmt.Errorf("exclude exceeds %d entries", MaxExcludeEntries)
	}
	if cfg.MaxFiles < 1 || cfg.MaxFiles > MaxEditableFiles {
		return nil, fmt.Errorf("maxFiles must be between 1 and %d", MaxEditableFiles)
	}
	if math.IsNaN(cfg.MaxSeconds) || math.IsInf(cfg.MaxSeconds, 0) || cfg.MaxSeconds <= 0 || cfg.MaxSeconds > MaxEditableSeconds {
		return nil, fmt.Errorf("maxSeconds must be > 0 and <= %g", MaxEditableSeconds)
	}
	seenHarness := map[string]bool{}
	harnesses := make([]any, 0, len(cfg.Harnesses))
	for _, h := range cfg.Harnesses {
		if !ValidHarnessID(h) || seenHarness[h] {
			return nil, fmt.Errorf("invalid or duplicate harness %q", h)
		}
		seenHarness[h] = true
		harnesses = append(harnesses, h)
	}
	seenEx := map[string]bool{}
	excludes := make([]any, 0, len(cfg.Exclude))
	for _, ex := range cfg.Exclude {
		if !ValidExcludePattern(ex) {
			return nil, fmt.Errorf("invalid exclude pattern %q", ex)
		}
		if !seenEx[ex] {
			seenEx[ex] = true
			excludes = append(excludes, ex)
		}
	}
	rootsArr := make([]any, 0, len(cfg.Roots))
	for _, r := range cfg.Roots {
		rootsArr = append(rootsArr, object{
			"path":      r.Path,
			"mode":      r.Mode,
			"max_depth": num(r.MaxDepth),
		})
	}
	var preservedInlineHarness []any
	var preservedHarnessRoots any
	if len(existingRaw) > 0 {
		if decoded, err := decodeJSON(ctx, existingRaw); err == nil {
			if m, ok := decoded.(object); ok {
				if hr, exists := m["harness_roots"]; exists && hr != nil {
					preservedHarnessRoots = hr
				}
				if oldRoots, ok := m["roots"].([]any); ok {
					for _, rv := range oldRoots {
						if text(obj(rv)["category"]) == "harness" {
							preservedInlineHarness = append(preservedInlineHarness, rv)
						}
					}
				}
			}
		}
	}
	rootsArr = append(rootsArr, preservedInlineHarness...)
	var maxSecVal any
	if math.Trunc(cfg.MaxSeconds) == cfg.MaxSeconds {
		maxSecVal = num(int(cfg.MaxSeconds))
	} else {
		maxSecVal = json.Number(strconv.FormatFloat(cfg.MaxSeconds, 'f', -1, 64))
	}
	doc := object{
		"schema":    rootSchema,
		"roots":     rootsArr,
		"exclude":   excludes,
		"harnesses": harnesses,
		"limits": object{
			"max_files":   num(cfg.MaxFiles),
			"max_seconds": maxSecVal,
		},
	}
	if preservedHarnessRoots != nil {
		doc["harness_roots"] = preservedHarnessRoots
	}
	parsed, err := parseConfig(ctx, doc, home)
	if err != nil {
		return nil, err
	}
	if stateDir != "" {
		if _, err := validateState(ctx, stateDir, home, parsed, uid); err != nil {
			return nil, err
		}
	}
	// Encode normalized ordinary roots plus any preserved inline legacy harness entries.
	normRoots := make([]any, 0, len(parsed.roots)+len(preservedInlineHarness))
	for _, r := range parsed.roots {
		normRoots = append(normRoots, object{
			"path":      fsDecode(r.path),
			"mode":      r.mode,
			"max_depth": num(r.depth),
		})
	}
	normRoots = append(normRoots, preservedInlineHarness...)
	doc["roots"] = normRoots
	outBytes, err := encodeJSON(ctx, doc, true)
	if err != nil {
		return nil, err
	}
	if len(outBytes) > 1<<20 {
		return nil, fmt.Errorf("encoded config exceeds 1 MiB limit")
	}
	return outBytes, nil
}
