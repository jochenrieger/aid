package artifacts

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/jochenrieger/aid/internal/artifactscan"
	"github.com/jochenrieger/aid/internal/pathmatch"
)

const (
	rootsConfigSchema = "agent-artifacts.roots/v1"
	rootsConfigLimit  = 1 << 20
)

type previewRoot struct {
	path string
	mode string
}

type previewRootPolicy struct {
	valid           bool
	allowedRoots    []previewRoot
	protectedRoots  []string
	excludePatterns []string
}

func (p previewRootPolicy) clone() previewRootPolicy {
	if !p.valid {
		return previewRootPolicy{}
	}
	return previewRootPolicy{
		valid:           true,
		allowedRoots:    append([]previewRoot(nil), p.allowedRoots...),
		protectedRoots:  append([]string(nil), p.protectedRoots...),
		excludePatterns: append([]string(nil), p.excludePatterns...),
	}
}

func (p previewRootPolicy) isExcludedSegment(name string) bool {
	if len(p.excludePatterns) == 0 || name == "" {
		return false
	}
	lowName := strings.ToLower(name)
	for _, pat := range p.excludePatterns {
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

func (p previewRootPolicy) matchMember(member indexedMember) (previewRoot, bool) {
	if !p.valid {
		return previewRoot{}, false
	}
	for _, prot := range p.protectedRoots {
		if pathmatch.Contains(prot, member.path) || pathmatch.Contains(prot, member.bundlePath) {
			return previewRoot{}, false
		}
	}
	for _, root := range p.allowedRoots {
		rel, ok := pathmatch.Relative(root.path, member.path)
		if !ok || rel == "" || rel == "." {
			continue
		}
		if _, okBundle := pathmatch.Relative(root.path, member.bundlePath); !okBundle {
			continue
		}
		if root.mode == "shallow" && strings.Contains(rel, "/") {
			continue
		}
		excluded := false
		for _, seg := range strings.Split(rel, "/") {
			if p.isExcludedSegment(seg) {
				excluded = true
				break
			}
		}
		if excluded {
			continue
		}
		return root, true
	}
	return previewRoot{}, false
}

func (s *Service) previewHomeDir() (string, bool) {
	home := environmentValue(s.config.environment, "HOME")
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return "", false
		}
	}
	if !isCleanAbsolutePOSIX(home) {
		home = filepath.Clean(home)
		if !strings.HasPrefix(home, "/") || strings.ContainsRune(home, 0) || !utf8.ValidString(home) {
			return "", false
		}
	}
	resolved, err := resolvePreviewMissing(home)
	if err != nil || !strings.HasPrefix(resolved, "/") {
		return "", false
	}
	return filepath.Clean(resolved), true
}

func resolvePreviewMissing(p string) (string, error) {
	r, err := filepath.EvalSymlinks(p)
	if err == nil {
		return r, nil
	}
	if !os.IsNotExist(err) {
		return "", err
	}
	parent := filepath.Dir(p)
	if parent == p {
		return p, nil
	}
	r, err = resolvePreviewMissing(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(r, filepath.Base(p)), nil
}

// loadPreviewRoots reads and verifies the configured artifacts.json / roots.json
// bytes under s.readMu. Comparing exact file bytes guarantees that even an
// in-place edit preserving size and mtime immediately invalidates the policy
// and preview cache generation.
func (s *Service) loadPreviewRoots(currentUID uint32) previewRootPolicy {
	cfgPath := s.currentConfigFile()
	if !previewLiveSupported || cfgPath == "" || !filepath.IsAbs(cfgPath) || filepath.Clean(cfgPath) != cfgPath {
		s.resetPreviewRoots()
		return previewRootPolicy{}
	}
	f, info, err := openVerifiedRootsFile(cfgPath, currentUID)
	if err != nil {
		s.resetPreviewRoots()
		return previewRootPolicy{}
	}
	defer f.Close()

	if info.Size() > rootsConfigLimit {
		s.resetPreviewRoots()
		return previewRootPolicy{}
	}
	data, err := io.ReadAll(io.LimitReader(f, rootsConfigLimit+1))
	if err != nil || len(data) > rootsConfigLimit {
		s.resetPreviewRoots()
		return previewRootPolicy{}
	}
	after, err := f.Stat()
	if err != nil || !os.SameFile(info, after) || after.Size() != info.Size() || after.ModTime() != info.ModTime() {
		s.resetPreviewRoots()
		return previewRootPolicy{}
	}

	if s.rootsLoaded && s.rootsUID == currentUID && bytes.Equal(data, s.rootsBytes) {
		return s.rootsPolicy.clone()
	}

	s.resetPreviewRoots()
	home, ok := s.previewHomeDir()
	if !ok {
		return previewRootPolicy{}
	}
	policy, ok := parsePreviewRootsPolicy(data, home, s.config.StateDirectory)
	if !ok {
		return previewRootPolicy{}
	}
	s.rootsBytes = bytes.Clone(data)
	s.rootsUID = currentUID
	s.rootsPolicy = policy
	s.rootsLoaded = true
	return policy.clone()
}

func (s *Service) resetPreviewRoots() {
	if s.rootsLoaded || len(s.rootsBytes) > 0 {
		if s.previewCache != nil {
			s.previewCache.invalidate()
		}
	}
	s.rootsBytes = nil
	s.rootsUID = 0
	s.rootsPolicy = previewRootPolicy{}
	s.rootsLoaded = false
}

// parsePreviewRootsPolicy delegates policy parsing directly to artifactscan so
// previews enforce exact parity with the scanner and live purge (including all
// protectedLocations, custom harness_roots, inline category=="harness" entries,
// and custom scan exclusions).
func parsePreviewRootsPolicy(data []byte, home, stateDir string) (previewRootPolicy, bool) {
	if len(data) == 0 || len(data) > rootsConfigLimit || !utf8.Valid(data) {
		return previewRootPolicy{}, false
	}
	spec, err := artifactscan.ParsePreviewPolicy(context.Background(), data, home, stateDir)
	if err != nil {
		return previewRootPolicy{}, false
	}
	allowed := make([]previewRoot, 0, len(spec.AllowedRoots))
	for _, r := range spec.AllowedRoots {
		allowed = append(allowed, previewRoot{path: r.Path, mode: r.Mode})
	}
	return previewRootPolicy{
		valid:           true,
		allowedRoots:    allowed,
		protectedRoots:  spec.ProtectedRoots,
		excludePatterns: spec.Exclude,
	}, true
}
