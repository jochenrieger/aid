package artifacts

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/jochenrieger/aid/internal/artifactscan"
)

const ConfigSchema = "aid.artifacts-config/1"

var (
	ErrConfigUnavailable    = errors.New("artifacts-config-unavailable")
	ErrConfigInvalid        = errors.New("artifacts-config-invalid")
	ErrConfigConflict       = errors.New("artifacts-config-conflict")
	ErrConfigWriteUncertain = errors.New("artifacts-config-write-uncertain")
)

type ConfigRoot struct {
	Path     string `json:"path"`
	Mode     string `json:"mode"`
	MaxDepth int    `json:"maxDepth"`
}

type ConfigLimits struct {
	MaxFiles   int     `json:"maxFiles"`
	MaxSeconds float64 `json:"maxSeconds"`
}

type ArtifactsConfig struct {
	Roots     []ConfigRoot `json:"roots"`
	Exclude   []string     `json:"exclude"`
	Harnesses []string     `json:"harnesses"`
	Limits    ConfigLimits `json:"limits"`
}

type ConfigView struct {
	Schema             string          `json:"schema"`
	Available          bool            `json:"available"`
	Writable           bool            `json:"writable"`
	Persistent         bool            `json:"persistent"`
	Reason             *string         `json:"reason"`
	ConfigPath         string          `json:"configPath"`
	LegacySource       bool            `json:"legacySource"`
	CustomHarnessRoots bool            `json:"customHarnessRoots"`
	Exists             bool            `json:"exists"`
	Revision           string          `json:"revision"`
	BuiltInHarnesses   []string        `json:"builtInHarnesses"`
	WorkspaceRoots     []string        `json:"workspaceRoots"`
	Config             ArtifactsConfig `json:"config"`
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func cloneArtifactsConfig(in ArtifactsConfig) ArtifactsConfig {
	out := ArtifactsConfig{
		Roots:     make([]ConfigRoot, len(in.Roots)),
		Exclude:   make([]string, len(in.Exclude)),
		Harnesses: make([]string, len(in.Harnesses)),
		Limits:    in.Limits,
	}
	copy(out.Roots, in.Roots)
	copy(out.Exclude, in.Exclude)
	copy(out.Harnesses, in.Harnesses)
	return out
}

func editableToArtifactsConfig(in artifactscan.EditableConfig) ArtifactsConfig {
	roots := make([]ConfigRoot, 0, len(in.Roots))
	for _, r := range in.Roots {
		roots = append(roots, ConfigRoot{Path: r.Path, Mode: r.Mode, MaxDepth: r.MaxDepth})
	}
	exclude := append([]string{}, in.Exclude...)
	if exclude == nil {
		exclude = []string{}
	}
	harnesses := append([]string{}, in.Harnesses...)
	if harnesses == nil {
		harnesses = []string{}
	}
	return ArtifactsConfig{
		Roots:     roots,
		Exclude:   exclude,
		Harnesses: harnesses,
		Limits: ConfigLimits{
			MaxFiles:   in.MaxFiles,
			MaxSeconds: in.MaxSeconds,
		},
	}
}

func artifactsConfigToEditable(in ArtifactsConfig) artifactscan.EditableConfig {
	roots := make([]artifactscan.DefaultRoot, 0, len(in.Roots))
	for _, r := range in.Roots {
		roots = append(roots, artifactscan.DefaultRoot{Path: r.Path, Mode: r.Mode, MaxDepth: r.MaxDepth})
	}
	return artifactscan.EditableConfig{
		Roots:      roots,
		Exclude:    append([]string{}, in.Exclude...),
		Harnesses:  append([]string{}, in.Harnesses...),
		MaxFiles:   in.Limits.MaxFiles,
		MaxSeconds: in.Limits.MaxSeconds,
	}
}

func (s *Service) workspaceRootsList() []string {
	if s.config.WorkspaceRoots == nil {
		return []string{}
	}
	raw := s.config.WorkspaceRoots()
	out := make([]string, 0, len(raw))
	seen := map[string]bool{}
	for _, p := range raw {
		p = strings.TrimSpace(p)
		if p == "" || !filepath.IsAbs(p) || strings.ContainsRune(p, 0) {
			continue
		}
		clean := filepath.Clean(p)
		if !seen[clean] {
			seen[clean] = true
			out = append(out, clean)
		}
	}
	return out
}

func (s *Service) configHomeDir() (string, bool) {
	if s.config.Fixture != "" {
		return "/Users/demo", true
	}
	return s.previewHomeDir()
}

func (s *Service) resolveTempForDefaults(home string) string {
	temp := environmentValue(s.config.environment, "TMPDIR")
	if temp == "" {
		return ""
	}
	if !filepath.IsAbs(temp) {
		return ""
	}
	resolved, err := resolvePreviewMissing(filepath.Clean(temp))
	if err != nil || resolved == "/private/tmp" || resolved == "/tmp" {
		return ""
	}
	return resolved
}

func (s *Service) resolveConfigPaths(home string) (readPath, targetPath string, isLegacy bool) {
	if s.isUsingDefaultConfigPath() {
		primary := artifactscan.PrimaryConfigPath(home)
		resolved, legacy := artifactscan.ResolveDefaultConfigPath(home)
		return resolved, primary, legacy
	}
	explicit := s.currentConfigFile()
	return explicit, explicit, false
}

func (s *Service) ensureFixtureConfigLocked() ArtifactsConfig {
	if s.fixtureConfig != nil {
		return cloneArtifactsConfig(*s.fixtureConfig)
	}
	ws := s.workspaceRootsList()
	roots := make([]ConfigRoot, 0, len(ws)+2)
	if len(ws) > 0 {
		for _, r := range ws {
			roots = append(roots, ConfigRoot{Path: r, Mode: "discover", MaxDepth: 7})
		}
	} else {
		roots = append(roots, ConfigRoot{Path: "/Users/demo/Projects", Mode: "discover", MaxDepth: 7})
	}
	roots = append(roots, ConfigRoot{Path: "/private/tmp", Mode: "bundles", MaxDepth: 4})
	cfg := ArtifactsConfig{
		Roots:     roots,
		Exclude:   []string{},
		Harnesses: append([]string{}, artifactscan.BuiltInHarnesses...),
		Limits: ConfigLimits{
			MaxFiles:   artifactscan.DefaultMaxFiles,
			MaxSeconds: float64(artifactscan.DefaultMaxSeconds),
		},
	}
	s.fixtureConfig = &cfg
	return cloneArtifactsConfig(cfg)
}

func (s *Service) fixtureRevisionLocked() string {
	return "fixture-" + strconv.Itoa(s.fixtureRev)
}

func emptyConfigView(ws []string, persistent bool, configPath string, reason string) ConfigView {
	return ConfigView{
		Schema:           ConfigSchema,
		Available:        false,
		Writable:         false,
		Persistent:       persistent,
		Reason:           pointer(reason),
		ConfigPath:       configPath,
		BuiltInHarnesses: append([]string{}, artifactscan.BuiltInHarnesses...),
		WorkspaceRoots:   ws,
		Config: ArtifactsConfig{
			Roots:     []ConfigRoot{},
			Exclude:   []string{},
			Harnesses: []string{},
			Limits: ConfigLimits{
				MaxFiles:   artifactscan.DefaultMaxFiles,
				MaxSeconds: float64(artifactscan.DefaultMaxSeconds),
			},
		},
	}
}

// ReadConfig returns the current Artifacts scan configuration view. In live
// mode, if no config file exists yet, it returns workspace-derived defaults
// with exists=false and revision="empty".
func (s *Service) ReadConfig(ctx context.Context) ConfigView {
	ws := s.workspaceRootsList()
	if s.config.Fixture != "" {
		s.configMu.Lock()
		cfg := s.ensureFixtureConfigLocked()
		rev := s.fixtureRevisionLocked()
		s.configMu.Unlock()
		return ConfigView{
			Schema:           ConfigSchema,
			Available:        true,
			Writable:         true,
			Persistent:       false,
			ConfigPath:       "~/.config/aid/artifacts.json",
			Exists:           true,
			Revision:         rev,
			BuiltInHarnesses: append([]string{}, artifactscan.BuiltInHarnesses...),
			WorkspaceRoots:   ws,
			Config:           cfg,
		}
	}
	if !configFileSupported || s.isClosed() {
		return emptyConfigView(ws, true, s.currentConfigFile(), "artifacts-config-unavailable")
	}
	home, ok := s.configHomeDir()
	if !ok {
		return emptyConfigView(ws, true, s.currentConfigFile(), "artifacts-home-unavailable")
	}
	readPath, targetPath, isLegacy := s.resolveConfigPaths(home)
	if readPath == "" {
		return emptyConfigView(ws, true, "", "artifacts-config-unavailable")
	}
	raw, err := readVerifiedConfigFile(readPath, s.currentUID())
	if errors.Is(err, os.ErrNotExist) {
		defaultRoots := artifactscan.DefaultRootsForWorkspaces(home, s.resolveTempForDefaults(home), ws)
		roots := make([]ConfigRoot, 0, len(defaultRoots))
		for _, r := range defaultRoots {
			roots = append(roots, ConfigRoot{Path: r.Path, Mode: r.Mode, MaxDepth: r.MaxDepth})
		}
		return ConfigView{
			Schema:           ConfigSchema,
			Available:        true,
			Writable:         true,
			Persistent:       true,
			ConfigPath:       targetPath,
			LegacySource:     false,
			Exists:           false,
			Revision:         "empty",
			BuiltInHarnesses: append([]string{}, artifactscan.BuiltInHarnesses...),
			WorkspaceRoots:   ws,
			Config: ArtifactsConfig{
				Roots:     roots,
				Exclude:   []string{},
				Harnesses: append([]string{}, artifactscan.BuiltInHarnesses...),
				Limits: ConfigLimits{
					MaxFiles:   artifactscan.DefaultMaxFiles,
					MaxSeconds: float64(artifactscan.DefaultMaxSeconds),
				},
			},
		}
	}
	if err != nil {
		return emptyConfigView(ws, true, readPath, "artifacts-config-unsafe")
	}
	rev := sha256Hex(raw)
	parsed, err := artifactscan.ParseEditableConfig(ctx, raw, home)
	if err != nil {
		view := emptyConfigView(ws, true, readPath, "artifacts-config-invalid")
		view.Exists = true
		view.LegacySource = isLegacy
		view.Revision = rev
		return view
	}
	return ConfigView{
		Schema:             ConfigSchema,
		Available:          true,
		Writable:           true,
		Persistent:         true,
		ConfigPath:         readPath,
		LegacySource:       isLegacy,
		CustomHarnessRoots: parsed.HasCustomHarnessRoots,
		Exists:             true,
		Revision:           rev,
		BuiltInHarnesses:   append([]string{}, artifactscan.BuiltInHarnesses...),
		WorkspaceRoots:     ws,
		Config:             editableToArtifactsConfig(parsed),
	}
}

// SaveConfig validates and atomically persists the Artifacts scan config using
// descriptor-relative locks and atomic rename. It serializes against scans,
// decisions, purges, and shutdown; coordinates both primary and legacy locks
// during migration; validates the encoded document before rename; and keeps
// service state aligned even if trailing directory sync fails.
func (s *Service) SaveConfig(ctx context.Context, ifRevision string, cfg ArtifactsConfig) (ConfigView, error) {
	if ifRevision == "" {
		return ConfigView{}, ErrConfigInvalid
	}
	ws := s.workspaceRootsList()
	if s.config.Fixture != "" {
		s.configMu.Lock()
		defer s.configMu.Unlock()
		_ = s.ensureFixtureConfigLocked()
		if ifRevision != s.fixtureRevisionLocked() {
			return ConfigView{}, ErrConfigConflict
		}
		encoded, err := artifactscan.ValidateAndEncodeConfig(ctx, artifactsConfigToEditable(cfg), nil, "/Users/demo", "", s.currentUID())
		if err != nil {
			return ConfigView{}, fmt.Errorf("%w: %v", ErrConfigInvalid, err)
		}
		parsed, err := artifactscan.ParseEditableConfig(ctx, encoded, "/Users/demo")
		if err != nil {
			return ConfigView{}, fmt.Errorf("%w: %v", ErrConfigInvalid, err)
		}
		next := editableToArtifactsConfig(parsed)
		s.fixtureConfig = &next
		s.fixtureRev++
		return ConfigView{
			Schema:             ConfigSchema,
			Available:          true,
			Writable:           true,
			Persistent:         false,
			ConfigPath:         "~/.config/aid/artifacts.json",
			CustomHarnessRoots: parsed.HasCustomHarnessRoots,
			Exists:             true,
			Revision:           s.fixtureRevisionLocked(),
			BuiltInHarnesses:   append([]string{}, artifactscan.BuiltInHarnesses...),
			WorkspaceRoots:     ws,
			Config:             cloneArtifactsConfig(next),
		}, nil
	}
	if !configFileSupported {
		return ConfigView{}, ErrConfigUnavailable
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return ConfigView{}, ErrConfigUnavailable
	}
	if s.scan.State == "running" || s.deciding > 0 || s.savingConfig > 0 {
		s.mu.Unlock()
		return ConfigView{}, ErrScanRunning
	}
	s.savingConfig++
	s.opWG.Add(1)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.savingConfig--
		s.mu.Unlock()
		s.opWG.Done()
	}()

	// Merge caller context with service shutdown context so Close() cancels
	// blocked lock waits promptly and admitted saves never outlive Close().
	opCtx, cancelOp := context.WithCancel(ctx)
	defer cancelOp()
	stopWatch := context.AfterFunc(s.opCtx, cancelOp)
	defer stopWatch()

	s.configMu.Lock()
	defer s.configMu.Unlock()

	home, ok := s.configHomeDir()
	if !ok {
		return ConfigView{}, ErrConfigUnavailable
	}
	_, targetPath, _ := s.resolveConfigPaths(home)
	if targetPath == "" || !filepath.IsAbs(targetPath) || filepath.Clean(targetPath) != targetPath {
		return ConfigView{}, ErrConfigUnavailable
	}
	uid := s.currentUID()
	targetDir := filepath.Dir(targetPath)
	primaryAnchor, err := openConfigDirAnchor(targetDir, uid, true)
	if err != nil {
		return ConfigView{}, ErrConfigUnavailable
	}
	defer primaryAnchor.Close()

	unlockPrimary, err := primaryAnchor.lock(opCtx)
	if err != nil {
		return ConfigView{}, ErrConfigUnavailable
	}
	defer unlockPrimary()

	// Re-read current state strictly through the anchored descriptor. When
	// migrating from legacy ~/.config/agent-artifacts/roots.json, also acquire
	// the legacy directory lock (deterministic order: primary then legacy) so
	// concurrent init-roots cannot update the legacy source after revision check.
	var existingRaw []byte
	currentRev := "empty"
	raw, err := primaryAnchor.readFile(filepath.Base(targetPath))
	if err == nil {
		existingRaw = raw
		currentRev = sha256Hex(raw)
	} else if errors.Is(err, os.ErrNotExist) {
		if s.isUsingDefaultConfigPath() {
			legacyPath := artifactscan.LegacyConfigPath(home)
			legacyAnchor, laErr := openConfigDirAnchor(filepath.Dir(legacyPath), uid, false)
			if laErr == nil {
				defer legacyAnchor.Close()
				unlockLegacy, lockErr := legacyAnchor.lock(opCtx)
				if lockErr != nil {
					return ConfigView{}, ErrConfigUnavailable
				}
				defer unlockLegacy()
				legacyRaw, lerr := legacyAnchor.readFile(filepath.Base(legacyPath))
				if lerr == nil {
					existingRaw = legacyRaw
					currentRev = sha256Hex(legacyRaw)
				} else if !errors.Is(lerr, os.ErrNotExist) {
					return ConfigView{}, ErrConfigUnavailable
				}
			} else if !errors.Is(laErr, os.ErrNotExist) {
				return ConfigView{}, ErrConfigUnavailable
			}
		}
	} else {
		return ConfigView{}, ErrConfigUnavailable
	}

	if ifRevision != currentRev {
		return ConfigView{}, ErrConfigConflict
	}

	encoded, err := artifactscan.ValidateAndEncodeConfig(opCtx, artifactsConfigToEditable(cfg), existingRaw, home, s.config.StateDirectory, uid)
	if err != nil {
		return ConfigView{}, fmt.Errorf("%w: %v", ErrConfigInvalid, err)
	}
	if len(encoded) > rootsConfigLimit {
		return ConfigView{}, fmt.Errorf("%w: encoded configuration exceeds %d-byte limit", ErrConfigInvalid, rootsConfigLimit)
	}
	// Pre-parse the committed view BEFORE rename so cancellation or parse errors
	// can never leave a committed write reporting failure.
	parsed, err := artifactscan.ParseEditableConfig(opCtx, encoded, home)
	if err != nil {
		return ConfigView{}, ErrConfigUnavailable
	}
	if opCtx.Err() != nil {
		return ConfigView{}, ErrConfigUnavailable
	}

	uncertain, err := primaryAnchor.writeAtomic(filepath.Base(targetPath), encoded)
	if err != nil && !uncertain {
		return ConfigView{}, ErrConfigUnavailable
	}

	// Rename succeeded on disk (whether or not trailing dir sync succeeded):
	// always switch live config path and invalidate cached preview roots.
	s.setConfigFile(targetPath)
	s.readMu.Lock()
	s.resetPreviewRoots()
	s.readMu.Unlock()

	if uncertain {
		return ConfigView{}, ErrConfigWriteUncertain
	}
	return ConfigView{
		Schema:             ConfigSchema,
		Available:          true,
		Writable:           true,
		Persistent:         true,
		ConfigPath:         targetPath,
		LegacySource:       false,
		CustomHarnessRoots: parsed.HasCustomHarnessRoots,
		Exists:             true,
		Revision:           sha256Hex(encoded),
		BuiltInHarnesses:   append([]string{}, artifactscan.BuiltInHarnesses...),
		WorkspaceRoots:     ws,
		Config:             editableToArtifactsConfig(parsed),
	}, nil
}
