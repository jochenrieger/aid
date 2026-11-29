package production

import (
	"bytes"
	"context"
	"crypto/sha256"
	gobuildinfo "debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jochenrieger/aid/internal/buildinfo"
)

const sourceBuildTimeout = 2 * time.Minute

func (o *Operator) cleanMain(ctx context.Context) (string, error) {
	h := o.Host
	git := func(args ...string) (string, error) {
		r := h.Run(ctx, Command{Binary: "/usr/bin/git", Args: args, Env: []string{"PATH=/usr/bin:/bin", "HOME=" + h.Account.Home, "LANG=C"}, Dir: h.Root, Timeout: probeTimeout})
		if !success(r) {
			return "", refusal("source checkout identity check failed")
		}
		return strings.TrimSpace(r.Stdout), nil
	}
	root, e := git("rev-parse", "--show-toplevel")
	resolvedRoot, ok := resolveDirectory(root)
	if e != nil || !ok {
		return "", refusal("caller is not in a canonical source checkout")
	}
	h.Root = resolvedRoot
	head, e := git("rev-parse", "HEAD")
	if e != nil || !revisionPattern.MatchString(head) {
		return "", refusal("source revision unavailable")
	}
	dirty, e := git("status", "--porcelain")
	if e != nil || dirty != "" {
		return "", refusal("the source checkout has uncommitted changes")
	}
	module, err := readOptional(filepath.Join(h.Root, "go.mod"), 64*1024, h.Account.UID)
	if err != nil || module == nil {
		return "", refusal("source AID module identity is unavailable")
	}
	moduleOK, versionOK := false, false
	for _, line := range strings.Split(string(module), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "module" && fields[1] == aidModulePath {
			moduleOK = true
		}
		if len(fields) == 2 && fields[0] == "go" && goVersionAtLeast(fields[1], minGoMajor, minGoMinor) {
			versionOK = true
		}
	}
	wrapper := filepath.Join(h.Root, "scripts", "go.sh")
	if !moduleOK || !versionOK {
		return "", refusal("source checkout is not the pinned AID module")
	}
	if data, err := readOptional(wrapper, 64*1024, h.Account.UID); err != nil || data == nil || !executable(wrapper) {
		return "", refusal("source pinned Go wrapper is missing or unsafe")
	}
	h.SourceRootVerified = true
	return head, nil
}

// prepareRelease verifies input in full before publication. Source preparation
// uses the same manifest verifier and activation engine as prebuilt input.
func (o *Operator) prepareRelease(ctx context.Context, opts Options) (string, string, error) {
	var m Manifest
	var err error
	var fullRevision string
	var input *releaseStage
	if opts.Source {
		fullRevision, err = o.cleanMain(ctx)
		if err != nil {
			return "", "", err
		}
	} else {
		var closeInput func()
		input, closeInput, err = o.openReleaseInput(opts.Bundle, nil)
		if err != nil {
			return "", "", err
		}
		defer closeInput()
		m, err = o.verifyReleaseAccess(ctx, releaseAccess{stage: input, untrusted: true}, false, false)
		if err != nil {
			return "", "", err
		}
	}
	resolvedRuntime, ok := resolveDirectory(o.Host.Paths.Runtime)
	if !ok {
		return "", "", refusal("release runtime directory is unavailable")
	}
	boundRuntime, err := openReleaseDirectory(resolvedRuntime, nil)
	if err != nil {
		return "", "", err
	}
	defer boundRuntime.close()
	if !privateDirectory(resolvedRuntime, o.Host.Account.UID) || !nativeHasNoAllowACL(boundRuntime.file) {
		return "", "", refusal("release runtime directory ownership, permissions or ACLs are unsafe")
	}
	if err = o.removeStage(); err != nil {
		return "", "", err
	}
	d, err := createStageDirectory(boundRuntime.root, "stage")
	if err != nil {
		return "", "", refusal("stage creation failed")
	}
	prepared := newReleaseStage(d, o.Host.Paths.Stage())
	defer prepared.close()
	releaseParent, err := openStageDirectory(boundRuntime.root, "releases")
	if err != nil {
		return "", "", err
	}
	defer releaseParent.close()
	if !nativeHasNoAllowACL(releaseParent.file) {
		return "", "", refusal("releases directory has unsafe ACL entries")
	}
	publishedName := ""
	prepared.guard = func() error {
		current, e := os.Lstat(resolvedRuntime)
		if e != nil || !os.SameFile(boundRuntime.identity, current) || !privateDirectory(resolvedRuntime, o.Host.Account.UID) || !releaseParent.attached() {
			return refusal("release runtime identity or permissions changed")
		}
		if publishedName != "" {
			atRelease, e := releaseParent.root.Lstat(publishedName)
			if e != nil || !os.SameFile(prepared.identity, atRelease) {
				return refusal("published release identity changed; release retained")
			}
		} else if !prepared.attached() {
			return refusal("release stage identity changed")
		}
		return nil
	}
	if err = prepared.check(ctx); err != nil {
		return "", "", err
	}
	if err = prepared.makeStructure(!opts.Source && !m.nativeArtifacts()); err != nil {
		return "", "", err
	}
	if opts.Source {
		m, err = o.buildSourceStageInto(ctx, fullRevision, prepared)
		if err != nil {
			return "", "", err
		}
	} else {
		for _, file := range m.Files {
			if err = input.check(ctx); err != nil {
				return "", "", err
			}
			data, e := input.read(file.Path, binaryLimit, o.Host.Account.UID)
			if e != nil {
				return "", "", e
			}
			mode := os.FileMode(0600)
			if file.Mode == "0755" {
				mode = 0700
			}
			if err = prepared.check(ctx); err != nil {
				return "", "", err
			}
			if err = prepared.write(file.Path, data, mode); err != nil {
				return "", "", err
			}
		}
		if err = input.check(ctx); err != nil {
			return "", "", err
		}
		data, e := input.read("manifest.json", manifestLimit, o.Host.Account.UID)
		if e != nil {
			return "", "", e
		}
		if err = prepared.write("manifest.json", data, 0600); err != nil {
			return "", "", err
		}
	}
	// Keep the same complete verifier/private-copy metadata route for both
	// source and bundle input, now without reopening the stage by its label.
	if _, err = o.verifyReleaseAccess(ctx, releaseAccess{stage: prepared, untrusted: true}, false, true); err != nil {
		return "", "", err
	}
	for _, name := range []string{"bin", "tools/agent-artifacts", "tools", "."} {
		if d := prepared.dirs[name]; d != nil && d.file.Sync() != nil {
			return "", "", refusal("staged release directory sync failed")
		}
	}
	revision := m.Revision[:12]
	name := revision + "." + o.Host.Now().UTC().Format("20060102T150405Z")
	release := filepath.Join(o.Host.Paths.Releases(), name)
	if _, e := releaseParent.root.Lstat(name); !errors.Is(e, os.ErrNotExist) {
		return "", "", refusal("release already exists or is unreadable; retry in a second")
	}
	if err = o.fault("release-rename"); err != nil {
		return "", "", err
	}
	if err = prepared.check(ctx); err != nil {
		return "", "", err
	}
	if err = exclusiveRenameFrom(boundRuntime.file, "stage", releaseParent.file, name); err != nil {
		return "", "", refusal("release publication failed")
	}
	publishedName = name
	if err = prepared.check(ctx); err != nil {
		return "", "", refusal("release was published and retained; %v", err)
	}
	if releaseParent.file.Sync() != nil {
		return "", "", refusal("release was published; directory durability is uncertain")
	}
	if err = prepared.check(ctx); err != nil {
		return "", "", refusal("release was published and retained; %v", err)
	}
	o.log("Release: %s", release)
	return release, revision, nil
}

// Source preparation is explicit contributor work only. The pinned wrapper
// verifies Go, vendor mode prevents dependency downloads, and clean revision
// labels are checked before any release binary is trusted or activated.
func (o *Operator) buildSourceStage(ctx context.Context, revision, path string) (Manifest, error) {
	boundParent, err := openReleaseDirectory(filepath.Dir(path), nil)
	if err != nil {
		return Manifest{}, err
	}
	defer boundParent.close()
	parent := boundParent.root
	directory, err := openStageDirectory(parent, filepath.Base(path))
	if err != nil {
		return Manifest{}, err
	}
	stage := newReleaseStage(directory, path)
	defer stage.close()
	if err := stage.makeStructure(false); err != nil {
		return Manifest{}, err
	}
	return o.buildSourceStageInto(ctx, revision, stage)
}

func (o *Operator) buildSourceStageInto(ctx context.Context, revision string, stage *releaseStage) (m Manifest, result error) {
	h := o.Host
	if err := stage.check(ctx); err != nil {
		return m, err
	}
	if h.Platform != "darwin" || h.Arch != "arm64" && h.Arch != "amd64" {
		return m, refusal("source build requires a supported native macOS host architecture")
	}
	m.Schema = "aid.release/1"
	m.Revision = revision
	stamp := h.Run(ctx, Command{Binary: "/usr/bin/git", Args: []string{"show", "-s", "--format=%cI", "HEAD"}, Env: []string{"PATH=/usr/bin:/bin", "HOME=" + h.Account.Home, "LANG=C"}, Dir: h.Root, Timeout: probeTimeout})
	timestamp, stampErr := time.Parse(time.RFC3339, strings.TrimSpace(stamp.Stdout))
	if !success(stamp) || stampErr != nil {
		return m, refusal("source commit timestamp is unavailable")
	}
	m.BuiltAt = timestamp.UTC().Format(time.RFC3339)
	m.Platform.OS = "darwin"
	m.Platform.Arch = h.Arch
	m.Platform.MinimumMacOS = MinimumMacOS
	proof := buildinfo.ReadCatalogue()
	m.Provenance.CatalogueEngine = proof.Engine()
	m.Provenance.SchemaValidator = proof.SchemaValidator
	goBin, err := o.resolveSourceGo()
	if err != nil {
		return m, err
	}
	buildEnv := []string{
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin",
		"HOME=" + h.Account.Home,
		"USER=" + h.Account.Name,
		"LOGNAME=" + h.Account.Name,
		"LANG=C",
		"GOTOOLCHAIN=local",
		"GOENV=off",
		"GOWORK=off",
		"GOOS=darwin",
		"GOARCH=" + h.Arch,
		"CGO_ENABLED=1",
		"MACOSX_DEPLOYMENT_TARGET=" + MinimumMacOS,
		"CGO_CFLAGS=-mmacosx-version-min=" + MinimumMacOS,
		"CGO_LDFLAGS=-mmacosx-version-min=" + MinimumMacOS,
	}
	if goBin != "" {
		buildEnv = append(buildEnv, "AID_GO="+goBin)
	}
	cacheBases, err := o.sourceCaches()
	if err != nil {
		return m, err
	}
	caches, err := o.freshSourceCaches(ctx, cacheBases)
	if err != nil {
		return m, err
	}
	defer func() {
		// A full compiler cache can take as long to verify and unlink as a
		// build under load. A short metadata probe deadline strands the cache.
		cleanupCtx, cancel := context.WithTimeout(context.Background(), sourceBuildTimeout)
		defer cancel()
		if err := caches.cleanup(cleanupCtx, h.Account.UID); err != nil {
			if result == nil {
				result = refusal("compiler cache retained after incomplete cleanup")
			} else {
				result = refusal("%v; compiler cache retained after incomplete cleanup", result)
			}
		}
		caches.close()
	}()
	scratch, err := o.sourceScratch(ctx)
	if err != nil {
		return m, err
	}
	defer func() {
		// Compiler scratch is not AID's recorded payload. Only remove its empty
		// matching root; partial/unknown contents and observed drift are retained.
		cleanupCtx, cancel := context.WithTimeout(context.Background(), probeTimeout)
		defer cancel()
		if err := scratch.check(cleanupCtx, h.Account.UID); err != nil || scratch.removeEmpty() != nil {
			if result == nil {
				result = refusal("compiler scratch retained after incomplete cleanup")
			} else {
				result = refusal("%v; compiler scratch retained after incomplete cleanup", result)
			}
		}
		scratch.close()
	}()
	buildEnv = append(buildEnv, "TMPDIR="+scratch.path)
	buildEnv = append(buildEnv, caches.env...)
	for _, name := range nativeBinaries {
		if err := stage.check(ctx); err != nil {
			return m, err
		}
		if err := scratch.check(ctx, h.Account.UID); err != nil {
			return m, err
		}
		if err := caches.check(ctx, h.Account.UID); err != nil {
			return m, err
		}
		output, err := stage.create("bin/"+name, 0600)
		if err != nil {
			return m, err
		}
		o.log("Building %s of %s", name, revision[:12])
		r := h.Run(ctx, Command{Binary: filepath.Join(h.Root, "scripts", "go.sh"), Args: []string{"build", "-mod=readonly", "-buildvcs=true", "-trimpath", "-o", "/dev/fd/3", "./cmd/" + name}, Env: buildEnv, Dir: h.Root, Timeout: sourceBuildTimeout, ExtraFiles: []*os.File{output}})
		if err := stage.check(ctx); err != nil {
			return m, err
		}
		if err := scratch.check(ctx, h.Account.UID); err != nil {
			return m, err
		}
		if err := caches.check(ctx, h.Account.UID); err != nil {
			return m, err
		}
		if !success(r) {
			return m, commandFailure("source build of "+name, r)
		}
		if err := output.Chmod(0700); err != nil {
			return m, refusal("source binary mode could not be set")
		}
		if err := output.Sync(); err != nil {
			return m, refusal("source binary sync failed")
		}
	}
	if err := o.verifyNativeHeadersAccess(releaseAccess{stage: stage}); err != nil {
		return m, err
	}
	label := stage.command(ctx, o, "aid", "version")
	match := labelPattern.FindStringSubmatch(strings.TrimSpace(label.Stdout))
	if !success(label) || label.Stderr != "" || len(match) != 2 || match[1] != revision[:12] {
		return m, refusal("source operator does not report the expected clean revision")
	}
	m.Version = strings.Fields(label.Stdout)[0]
	for i, name := range []string{"aid", "dashboard", "aid-control"} {
		caps, err := parsePayloadCapabilities(stage.command(ctx, o, name, "capabilities"), name, revision[:12])
		if err != nil {
			return m, err
		}
		if i == 0 {
			m.Capabilities.DefinitionVersions = slices.Clone(caps.DefinitionVersions)
			m.Capabilities.CatalogueModes = slices.Clone(caps.CatalogueModes)
		} else if !slices.Equal(m.Capabilities.DefinitionVersions, caps.DefinitionVersions) || !slices.Equal(m.Capabilities.CatalogueModes, caps.CatalogueModes) {
			return m, refusal("source binaries disagree on release capabilities")
		}
	}

	for _, binary := range nativeBinaries {
		name := "bin/" + binary
		data, err := stage.read(name, binaryLimit, h.Account.UID)
		if err != nil || data == nil {
			return m, refusal("source release file unavailable")
		}
		info, err := gobuildinfo.Read(bytes.NewReader(data))
		if err != nil || !goVersionAtLeast(info.GoVersion, minGoMajor, minGoMinor) {
			return m, refusal("source release compiler metadata is missing or unsupported (%s)", name)
		}
		if m.Go != "" && m.Go != info.GoVersion {
			return m, refusal("source binaries disagree on the Go compiler version (%s)", name)
		}
		m.Go = info.GoVersion
		sum := sha256.Sum256(data)
		mode := "0644"
		if strings.HasPrefix(name, "bin/") || strings.HasSuffix(name, "/agent-artifacts") {
			mode = "0755"
		}
		m.Files = append(m.Files, ManifestFile{name, hex.EncodeToString(sum[:]), int64(len(data)), mode})
	}
	data, err := json.Marshal(m)
	if err != nil {
		return m, refusal("source manifest encoding failed")
	}
	if err := o.fault("source-manifest-rename"); err != nil {
		return m, err
	}
	if err := stage.check(ctx); err != nil {
		return m, err
	}
	if err := stage.write("manifest.json", data, 0600); err != nil {
		return m, err
	}
	if err := o.fault("source-manifest-sync"); err != nil {
		return m, err
	}
	if err := stage.check(ctx); err != nil {
		return m, err
	}
	if err := stage.file.Sync(); err != nil {
		return m, refusal("source manifest directory sync failed")
	}
	// Compilation must not have dirtied or raced a change to source main.
	checked, err := o.cleanMain(ctx)
	if err != nil || checked != revision {
		return m, refusal("source checkout changed during preparation")
	}
	return m, nil
}

func (o *Operator) resolveSourceGo() (string, error) {
	h := o.Host
	forbidden := append([]string{h.Paths.Runtime}, h.TemporaryRoots...)
	if h.SourceRootVerified && h.Root != "" {
		forbidden = append(forbidden, h.Root)
	}
	resolvedForbidden := resolveForbiddenRoots(forbidden)
	trustedGo := func(candidate string) string {
		resolvedDir, problem, _ := inspectPathEntry(filepath.Dir(candidate), h.Account.UID, resolvedForbidden)
		if problem != "" {
			return ""
		}
		joined := filepath.Join(resolvedDir, filepath.Base(candidate))
		resolvedExe, err := filepath.EvalSymlinks(joined)
		if err != nil || !cleanAbsolute(resolvedExe) || hasControlChar(resolvedExe) {
			return ""
		}
		// Re-check resolved executable's directory (e.g. Homebrew Cellar).
		if _, p2, _ := inspectPathEntry(filepath.Dir(resolvedExe), h.Account.UID, resolvedForbidden); p2 != "" {
			return ""
		}
		info, err := os.Lstat(resolvedExe)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 ||
			info.Mode().Perm()&0111 == 0 || info.Mode().Perm()&0002 != 0 ||
			info.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
			return ""
		}
		if !isStandardPackagePrefix(resolvedExe) {
			gotUID, ok := owner(info)
			if !ok || (gotUID != 0 && gotUID != h.Account.UID) || info.Mode().Perm()&0020 != 0 {
				return ""
			}
		}
		return resolvedExe
	}
	if value := h.Environment["AID_GO"]; value != "" {
		if !cleanAbsolute(value) || strings.ContainsAny(value, "\x00\r\n") {
			return "", refusal("source build toolchain path is invalid")
		}
		resolved := trustedGo(value)
		if resolved == "" {
			return "", refusal("source build toolchain path is missing or unsafe")
		}
		return resolved, nil
	}
	fixedCandidates := []string{
		"/opt/homebrew/bin/go",
		"/usr/local/bin/go",
		"/usr/local/go/bin/go",
	}
	for _, candidate := range fixedCandidates {
		if resolved := trustedGo(candidate); resolved != "" {
			return resolved, nil
		}
	}
	if rawPath := h.Environment["PATH"]; rawPath != "" {
		for _, entry := range strings.Split(rawPath, ":") {
			if entry == "" || !filepath.IsAbs(entry) {
				continue
			}
			if resolved := trustedGo(filepath.Join(entry, "go")); resolved != "" {
				return resolved, nil
			}
		}
	}
	return "", refusal("no trusted Go toolchain found; install Go 1.26+ or set AID_GO")
}

// Native preparation deliberately does not reuse scripts/go.sh cache defaults
// or caller overrides. Every writable Go endpoint starts in a fresh private
// child of the verified platform-owned base. Direct wrapper use is unchanged.
func (o *Operator) sourceCaches() ([]string, error) {
	for _, key := range []string{"AID_GOCACHE", "AID_GOMODCACHE"} {
		if o.Host.Environment[key] != "" {
			return nil, refusal("native preparation requires empty AID_GOCACHE and AID_GOMODCACHE overrides; it uses private platform temporary caches")
		}
	}
	return []string{"AID_GOCACHE", "AID_GOMODCACHE"}, nil
}

type sourceCacheRoots struct {
	env   []string
	roots []*sourceBuildScratch
}

func (o *Operator) freshSourceCaches(ctx context.Context, bases []string) (*sourceCacheRoots, error) {
	c := &sourceCacheRoots{}
	cleanup := func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), probeTimeout)
		defer cancel()
		_ = c.cleanup(cleanupCtx, o.Host.Account.UID)
		c.close()
	}
	for _, key := range bases {
		if key != "AID_GOCACHE" && key != "AID_GOMODCACHE" {
			cleanup()
			return nil, refusal("unexpected source cache setting")
		}
		s, err := o.privateOperationChild(ctx, ".aid-cache-")
		if err != nil {
			cleanup()
			return nil, err
		}
		c.roots = append(c.roots, s)
		c.env = append(c.env, key+"="+s.path)
	}
	return c, nil
}
func (c *sourceCacheRoots) check(ctx context.Context, uid int) error {
	if ctx.Err() != nil {
		return refusal("release preparation cancelled")
	}
	for _, root := range c.roots {
		if err := root.check(ctx, uid); err != nil {
			return refusal("source compiler cache identity changed")
		}
	}
	return nil
}

// cleanup removes each temporary private compiler cache via fd-anchored
// no-follow traversal while proving directory identity, ownership and empty
// ACLs. Observed drift, symlinks or foreign entries are retained and reported.
func (c *sourceCacheRoots) cleanup(ctx context.Context, uid int) error {
	var first error
	for _, root := range c.roots {
		if err := root.removeTree(ctx, uid); err != nil && first == nil {
			first = err
		}
	}
	return first
}
func (c *sourceCacheRoots) close() {
	for _, root := range c.roots {
		root.close()
	}
}

type sourceBuildScratch struct {
	*stageDirectory
	base           *releaseDirectoryAnchor
	basePath, path string
	baseIdentity   os.FileInfo
	checkBase      func(context.Context) error
}

// The three proofs correspond to /, /private and /private/tmp. Reject ACLs
// rather than trying to interpret effective delete/write grants. With non-root
// credentials, 0755 root-owned ancestors protect the root-owned sticky base
// itself. Generated user-owned child names still require contributor stability.
type temporaryDirectoryProof struct {
	uid      int
	mode     os.FileMode
	aclEmpty bool
}

func validateProtectedTemporaryProof(uid, realUID, effectiveUID int, proof []temporaryDirectoryProof) error {
	if uid <= 0 || uid != realUID || uid != effectiveUID || len(proof) != 3 {
		return refusal("protected temporary base credentials or ancestry unavailable")
	}
	for i, entry := range proof {
		mode := os.ModeDir | 0755
		if i == 2 {
			mode = os.ModeDir | os.ModeSticky | 0777
		}
		if entry.uid != 0 || entry.mode != mode {
			return refusal("protected temporary base ownership or permissions are unsafe")
		}
	}
	return nil
}

func (o *Operator) sourceScratch(ctx context.Context) (*sourceBuildScratch, error) {
	return o.privateOperationChild(ctx, ".aid-build-")
}

func (o *Operator) privateOperationChild(ctx context.Context, prefix string) (*sourceBuildScratch, error) {
	if ctx.Err() != nil || o.Host.ProtectedTempBase == nil {
		return nil, refusal("protected platform temporary base unavailable or preparation cancelled")
	}
	basePath, err := o.Host.ProtectedTempBase(ctx)
	if err != nil || ctx.Err() != nil || !cleanAbsolute(basePath) || !noLinks(basePath) {
		return nil, refusal("protected platform temporary base unavailable")
	}
	excluded := []string{o.Host.Paths.Runtime, o.Host.Paths.State, o.Host.Paths.Agents}
	if o.Host.SourceRootVerified {
		excluded = append(excluded, o.Host.Root)
	}
	for _, root := range excluded {
		if contributorPathsOverlap(basePath, root) {
			return nil, refusal("private operation base overlaps a protected tree")
		}
	}
	checkBase := func(checkCtx context.Context) error {
		if checkCtx.Err() != nil {
			return refusal("protected temporary base check cancelled")
		}
		current, err := o.Host.ProtectedTempBase(checkCtx)
		if err != nil || checkCtx.Err() != nil || current != basePath {
			return refusal("protected temporary base proof changed")
		}
		return nil
	}
	return newPrivateChild(ctx, basePath, prefix, o.Host.Account.UID, checkBase)
}

func newPrivateChild(ctx context.Context, basePath, prefix string, uid int, checkBase func(context.Context) error) (*sourceBuildScratch, error) {
	if checkBase == nil || checkBase(ctx) != nil {
		return nil, refusal("protected private child base unavailable")
	}
	boundBase, err := openReleaseDirectory(basePath, nil)
	if err != nil {
		return nil, err
	}
	if checkBase(ctx) != nil {
		boundBase.close()
		return nil, refusal("protected private child base proof changed")
	}
	base, baseInfo := boundBase.root, boundBase.identity
	name, err := freshStageName(prefix)
	if err != nil {
		boundBase.close()
		return nil, err
	}
	d, err := createStageDirectory(base, name)
	if err != nil {
		boundBase.close()
		return nil, refusal("private operation directory creation failed")
	}
	s := &sourceBuildScratch{stageDirectory: d, base: boundBase, basePath: basePath, path: filepath.Join(basePath, name), baseIdentity: baseInfo, checkBase: checkBase}
	if err := s.check(ctx, uid); err != nil {
		// No cleanup of a namespace already observed to have changed.
		s.close()
		return nil, err
	}
	return s, nil
}

func (s *sourceBuildScratch) check(ctx context.Context, uid int) error {
	current, err := os.Lstat(s.basePath)
	if err != nil || !os.SameFile(s.baseIdentity, current) || current.Mode() != s.baseIdentity.Mode() || s.checkBase == nil || s.checkBase(ctx) != nil || !s.attached() || !privateDirectory(s.path, uid) {
		return refusal("private operation directory identity changed")
	}
	return nil
}

const (
	privateCleanupMaxDepth   = 32
	privateCleanupMaxEntries = 65536
)

// removeTree removes all verified owned regular files and subdirectories inside
// s via held no-follow descriptors, then removes the empty directory itself.
func (s *sourceBuildScratch) removeTree(ctx context.Context, uid int) error {
	if err := s.check(ctx, uid); err != nil {
		return err
	}
	remaining := privateCleanupMaxEntries
	if err := removePrivateChildren(ctx, s.root, s.file, uid, 0, &remaining); err != nil {
		return err
	}
	if err := s.check(ctx, uid); err != nil {
		return err
	}
	return s.removeEmpty()
}

func removePrivateChildren(ctx context.Context, root *os.Root, dir *os.File, uid, depth int, remaining *int) error {
	if depth > privateCleanupMaxDepth {
		return refusal("private cache directory exceeds cleanup depth bound")
	}
	dirInfo, err := dir.Stat()
	if err != nil || !dirInfo.IsDir() || dirInfo.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		return refusal("private cache directory metadata is unsafe")
	}
	if dirUID, ok := owner(dirInfo); !ok || dirUID != uid {
		return refusal("private cache directory ownership is unsafe")
	}
	listing, err := root.Open(".")
	if err != nil {
		return refusal("private cache directory could not be listed")
	}
	listingInfo, err := listing.Stat()
	if err != nil || !os.SameFile(dirInfo, listingInfo) {
		_ = listing.Close()
		return refusal("private cache directory identity changed during listing")
	}
	var names []string
	for {
		if err := ctx.Err(); err != nil {
			_ = listing.Close()
			return err
		}
		entries, readErr := listing.ReadDir(256)
		for _, entry := range entries {
			*remaining--
			if *remaining < 0 {
				_ = listing.Close()
				return refusal("private cache directory exceeds cleanup entry bound")
			}
			names = append(names, entry.Name())
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			_ = listing.Close()
			return refusal("private cache directory could not be listed")
		}
	}
	_ = listing.Close()

	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		if name == "" || name == "." || name == ".." || filepath.Base(name) != name {
			return refusal("private cache contains an invalid entry name")
		}
		info, err := root.Lstat(name)
		if err != nil {
			return refusal("private cache entry metadata unavailable")
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return refusal("private cache contains a symbolic link; retained")
		}
		gotUID, ok := owner(info)
		if !ok || gotUID != uid {
			return refusal("private cache entry ownership is unsafe; retained")
		}
		switch {
		case info.IsDir():
			child, err := openReleaseDirectoryChild(root, dir, name, acquireReleaseRoot)
			if err != nil {
				return err
			}
			childUID, childOwnerOK := owner(child.identity)
			if !os.SameFile(info, child.identity) || !child.identity.IsDir() || !childOwnerOK || childUID != uid ||
				child.identity.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
				child.close()
				return refusal("private cache subdirectory identity, ownership or mode is unsafe; retained")
			}
			// Go module cache subdirectories may be created read-only (0555).
			if child.identity.Mode().Perm()&0200 == 0 {
				if err := child.file.Chmod(0700); err != nil {
					child.close()
					return refusal("private cache subdirectory mode could not be relaxed for cleanup")
				}
			}
			err = removePrivateChildren(ctx, child.root, child.file, uid, depth+1, remaining)
			attached := false
			if current, statErr := root.Lstat(name); statErr == nil && current.IsDir() && current.Mode()&os.ModeSymlink == 0 && os.SameFile(child.identity, current) {
				attached = true
			}
			child.close()
			if err != nil {
				return err
			}
			if !attached {
				return refusal("private cache subdirectory identity changed before removal; retained")
			}
			if err := removeStageDirectory(dir, name); err != nil {
				return refusal("private cache subdirectory removal failed")
			}
		case info.Mode().IsRegular():
			f, err := root.OpenFile(name, os.O_RDONLY|stageOpenFlags(), 0)
			if err != nil {
				return refusal("private cache file could not be verified before removal; retained")
			}
			held, statErr := f.Stat()
			heldUID, heldOwnerOK := owner(held)
			attached := false
			if current, lstatErr := root.Lstat(name); lstatErr == nil && current.Mode().IsRegular() && current.Mode()&os.ModeSymlink == 0 && statErr == nil && os.SameFile(held, current) {
				attached = true
			}
			_ = f.Close()
			if statErr != nil || !os.SameFile(info, held) || !held.Mode().IsRegular() || !heldOwnerOK || heldUID != uid ||
				held.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 || !attached {
				return refusal("private cache file identity, ownership or mode is unsafe; retained")
			}
			if err := removeStageFile(dir, name); err != nil {
				return refusal("private cache file removal failed")
			}
		default:
			return refusal("private cache contains an unsupported entry type; retained")
		}
	}
	return nil
}

func (s *sourceBuildScratch) close() { s.stageDirectory.close(); s.base.close() }
