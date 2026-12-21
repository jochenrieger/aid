package production

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/macho"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jochenrieger/aid/internal/toolavailability"
)

func (o *Operator) trustBinary(binary string) error {
	info, e := os.Lstat(binary)
	if e != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > binaryLimit || info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky|0022) != 0 || info.Mode().Perm()&0100 == 0 || !noLinks(filepath.Dir(binary)) {
		return refusal("release binary is not a bounded trusted executable")
	}
	uid, ok := owner(info)
	if !ok || uid != o.Host.Account.UID {
		return refusal("release binary is not owned by this user")
	}
	file, err := os.OpenFile(binary, os.O_RDONLY|stageOpenFlags(), 0)
	if err != nil {
		return refusal("release binary could not be opened")
	}
	defer file.Close()
	held, err := file.Stat()
	if err != nil || !sameTrustedFile(info, held, o.Host.Account.UID) || !nativeHasNoAllowACL(file) {
		return refusal("release binary changed or permissions/ACLs are unsafe")
	}
	if _, ok := directoryWithoutACLGrants(filepath.Dir(binary)); !ok {
		return refusal("release binary directory has unsafe ACL entries")
	}
	return nil
}
func (o *Operator) probeCapabilities(ctx context.Context, j Job, s Spec) (c Capabilities, result error) {
	probes, close, err := o.installedMetadata(ctx, s, []string{j.Binary()})
	if err != nil {
		return c, err
	}
	defer func() {
		if err := close(); err != nil && result == nil {
			result = err
		}
	}()
	if e := validateVersionResult(probes.command(ctx, o, j.Binary(), "version"), s.Revision()); e != nil {
		return c, e
	}
	env := []string{}
	if j == Control {
		// The legacy supervisor computes its default state path before
		// rejecting unknown commands. Supply only the verified account home,
		// never ambient or definition environment. Path resolution alone does
		// not read or initialize state; the exact usage proof is still required.
		if !cleanAbsolute(o.Host.Account.Home) {
			return c, refusal("capability probe requires a clean absolute account home")
		}
		env = []string{"HOME=" + o.Host.Account.Home}
	}
	r := probes.commandEnv(ctx, o, j.Binary(), "capabilities", env)
	if success(r) {
		// Exactly one JSON line, not arbitrary output around a JSON object.
		line := strings.TrimSuffix(r.Stdout, "\n")
		if strings.ContainsAny(line, "\n\r") || strings.TrimSpace(r.Stderr) != "" || strictJSON([]byte(line), &c) != nil || c.Schema != "aid.capabilities/1" || c.Binary != j.Binary() || c.Revision == nil || *c.Revision != s.Revision() || len(c.DefinitionVersions) == 0 || len(c.DefinitionVersions) > 3 || len(c.CatalogueModes) == 0 || len(c.CatalogueModes) > 3 {
			return c, refusal("invalid release capability response")
		}
		for i, v := range c.DefinitionVersions {
			if (v != 1 && v != 2 && v != 3) || slices.Contains(c.DefinitionVersions[:i], v) {
				return c, refusal("invalid definition capabilities")
			}
		}
		for i, v := range c.CatalogueModes {
			if (v != "none" && v != "external" && v != "bundled") || slices.Contains(c.CatalogueModes[:i], v) {
				return c, refusal("invalid catalogue capabilities")
			}
		}
		if slices.Contains(c.DefinitionVersions, 3) && (!slices.Equal(c.DefinitionVersions, []int{1, 2, 3}) || !slices.Equal(c.CatalogueModes, []string{"none", "external", "bundled"})) {
			return c, refusal("incomplete version 3 capability promise")
		}
		return c, nil
	}
	expectedCode := 1
	expectedUsage := "AID: usage: dashboard serve [options] | history clear [--state-dir DIR] [--yes] | version\n"
	if j == Control {
		expectedCode = 2
		expectedUsage = legacyControlUsage
	}
	if r.Err == nil && r.Code == expectedCode && r.Stdout == "" && r.Stderr == expectedUsage {
		rev := s.Revision()
		return Capabilities{"aid.capabilities/1", j.Binary(), &rev, []int{1}, []string{"external"}, false, false}, nil
	}
	return c, refusal("release capability probe failed; legacy support was not established")
}

// trustedDefinition verifies the release, definition and account identity used
// for stopping and recovery. Old optional runtime paths need not still exist.
func (o *Operator) trustedDefinition(ctx context.Context, j Job, s Spec, chooseVersion bool) (Spec, error) {
	if e := o.verifyInstalledRelease(ctx, s); e != nil {
		return s, e
	}
	c, e := o.probeCapabilities(ctx, j, s)
	if e != nil {
		return s, e
	}
	if !slices.Contains(c.CatalogueModes, s.Mode) {
		return s, refusal("target release does not support catalogue mode %s", s.Mode)
	}
	if chooseVersion && s.Version < 3 {
		s.Version = 1
		if slices.Contains(c.DefinitionVersions, 2) {
			s.Version = 2
		}
	}
	if !slices.Contains(c.DefinitionVersions, s.Version) || validateSpec(o.Host.Paths, j, s) != nil || j == Dashboard && s.Tailscale == "" && !c.OptionalTailscale || j == Dashboard && s.Version == 3 && !c.MutualAuth {
		return s, refusal("target release does not support the required definition")
	}
	if e = o.validateEnvironmentIdentity(s.Env); e != nil {
		return s, e
	}
	return s, nil
}

func (o *Operator) preflight(ctx context.Context, j Job, s Spec, chooseVersion bool) (Spec, error) {
	s, e := o.trustedDefinition(ctx, j, s, chooseVersion)
	if e != nil {
		return s, e
	}
	if e = o.validateEnvironment(s.Env); e != nil {
		return s, e
	}
	if s.Mode == "external" {
		if !noLinks(s.Catalogue) {
			return s, refusal("catalogue directory is missing or has symbolic links")
		}
	}
	if j == Dashboard && s.Tailscale != "" && !executable(s.Tailscale) {
		return s, refusal("Tailscale CLI is not executable")
	}
	if j == Dashboard && s.Version == 3 && s.Mode != "none" {
		selection, err := o.openSelected(ctx, s)
		if err != nil {
			return s, err
		}
		selection.Close()
	}
	if j == Dashboard {
		o.optionalCollector(ctx, s)
	}
	return s, nil
}
func executable(p string) bool {
	info, e := os.Stat(p)
	return e == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0
}
func (o *Operator) optionalCollector(ctx context.Context, s Spec) {
	o.optionalCollectorWithMetadata(ctx, s, toolavailability.System())
}

func (o *Operator) optionalCollectorWithMetadata(ctx context.Context, s Spec, metadata toolavailability.Metadata) {
	// Missing interpreters or Git disable this optional capability. No package
	// install, collector scan, or user inventory read is performed.
	tool := filepath.Join(s.Release, "tools", "agent-artifacts", "agent-artifacts")
	ready := true
	names := []string{"python3", "git"}
	native := exists(filepath.Join(s.Release, "bin", "agent-artifacts"))
	if native {
		tool = filepath.Join(s.Release, "bin", "agent-artifacts")
		names = []string{"git"}
		ready = o.trustBinary(tool) == nil
	}
	for _, n := range collectorFiles {
		if native {
			break
		}
		p := filepath.Join(s.Release, "tools", "agent-artifacts", n)
		data, e := readOptional(p, 4*1024*1024, o.Host.Account.UID)
		if e != nil || data == nil {
			ready = false
		}
	}
	if !executable(tool) {
		ready = false
	}
	for _, name := range names {
		path := ""
		for _, directory := range strings.Split(s.Env["PATH"], ":") {
			candidate := filepath.Join(directory, name)
			if !cleanAbsolute(directory) {
				continue
			}
			if mode, err := metadata.Stat(candidate); err == nil && mode.IsRegular() && mode.Perm()&0111 != 0 {
				path = candidate
				break
			}
		}
		// The collector receives exactly s.Env, without DEVELOPER_DIR. Do not
		// use the operator caller's environment to prove its backing tools.
		if !metadata.Available(path, "") {
			ready = false
		}
	}
	if ready {
		r := o.Host.Run(ctx, Command{Binary: tool, Args: []string{"--help"}, Env: envList(s.Env), Dir: "/", Timeout: probeTimeout})
		ready = success(r)
	}
	if !ready {
		o.log("Artifacts scanning unavailable under this job's environment; core activation continues")
	}
}

func (o *Operator) verifyBundle(ctx context.Context, root string) (Manifest, error) {
	return o.verifyReleaseMode(ctx, root, false, false)
}
func (o *Operator) verifyRelease(ctx context.Context, root string, allowSourceProvenance bool) (Manifest, error) {
	installed := filepath.Dir(root) == o.Host.Paths.Releases()
	return o.verifyReleaseMode(ctx, root, allowSourceProvenance && installed, root == o.Host.Paths.Stage() || installed)
}
func (o *Operator) verifyReleaseMode(ctx context.Context, root string, allowSourceProvenance, private bool) (Manifest, error) {
	input, close, err := o.openReleaseInputMode(root, nil, private)
	if err != nil {
		return Manifest{}, err
	}
	defer close()
	return o.verifyReleaseAccess(ctx, releaseAccess{stage: input, untrusted: true}, allowSourceProvenance, private)
}
func safeBundleFileMode(perm os.FileMode, executable, private bool) bool {
	if private {
		if perm&0077 != 0 {
			return false
		}
		if executable {
			return perm&0500 == 0500
		}
		return perm&0111 == 0 && perm&0400 != 0
	}
	if perm&0022 != 0 {
		return false
	}
	if executable {
		return perm&0500 == 0500
	}
	return perm&0111 == 0 && perm&0400 != 0
}

func safeBundleDirMode(perm os.FileMode, private bool) bool {
	if private {
		return perm&0077 == 0 && perm&0500 == 0500
	}
	return perm&0022 == 0 && perm&0500 == 0500
}

func isBenignBundleFile(relativePath string, isDir, isSymlink bool) bool {
	if isDir || isSymlink {
		return false
	}
	if filepath.Base(relativePath) == ".DS_Store" {
		return true
	}
	return relativePath == "README.md" || slices.Contains(licenseFiles, relativePath)
}

func (o *Operator) verifyReleaseAccess(ctx context.Context, view releaseAccess, allowSourceProvenance, private bool) (m Manifest, result error) {
	if o.Host.Platform != "darwin" || (o.Host.Arch != "arm64" && o.Host.Arch != "amd64") {
		return m, refusal("release requires a supported native macOS host architecture")
	}
	if view.stage == nil {
		return m, refusal("release input is not anchored")
	}
	if err := view.stage.check(ctx); err != nil {
		return m, err
	}
	data, e := view.read("manifest.json", manifestLimit, o.Host.Account.UID)
	if e != nil || data == nil || strictJSON(data, &m) != nil {
		return m, refusal("bundle manifest is missing or invalid")
	}
	manifestInfo, statErr := view.stat("manifest.json")
	if statErr != nil || !safeBundleFileMode(manifestInfo.Mode().Perm(), false, private) || manifestInfo.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		return m, refusal("bundle manifest mode is unsafe")
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(data, &fields)
	if !bytes.Equal(bytes.TrimSpace(fields["modified"]), []byte("false")) {
		return m, refusal("bundle has no explicit clean modification label")
	}
	if m.Schema != "aid.release/1" || !revisionPattern.MatchString(m.Revision) || m.Modified || m.Version == "" || len(m.Version) > 64 || !goVersionAtLeast(m.Go, minGoMajor, minGoMinor) || m.Platform.OS != "darwin" || m.Platform.Arch != o.Host.Arch || !VersionAtLeast(m.Platform.MinimumMacOS, MinimumMacOS) || (m.Provenance.SchemaValidator != validatorPin && !(allowSourceProvenance && m.Provenance.SchemaValidator == sourceSchemaProvenance)) {
		return m, refusal("bundle identity, platform or provenance is unsupported")
	}
	legacy := allowSourceProvenance && m.Provenance.CatalogueEngine == sourceCatalogueProvenance
	if !legacy && (!validCatalogueProvenance(m.Provenance.CatalogueEngine) || m.Provenance.SchemaValidator != validatorPin) {
		return m, refusal("bundle requires reviewed T2 catalogue provenance; the pre-T2 marker is source-only")
	}
	if _, e = time.Parse(time.RFC3339, m.BuiltAt); e != nil {
		return m, refusal("bundle build timestamp is invalid")
	}
	legacyCapabilities := slices.Equal(m.Capabilities.DefinitionVersions, []int{1, 2}) && slices.Equal(m.Capabilities.CatalogueModes, []string{"none", "external"})
	selectedCapabilities := slices.Equal(m.Capabilities.DefinitionVersions, []int{1, 2, 3}) && slices.Equal(m.Capabilities.CatalogueModes, []string{"none", "external", "bundled"})
	if !legacyCapabilities && !selectedCapabilities {
		return m, refusal("bundle capabilities are unsupported")
	}
	required := map[string]string{"bin/aid": "0755", "bin/dashboard": "0755", "bin/aid-control": "0755", "tools/agent-artifacts/agent-artifacts": "0755", "tools/agent-artifacts/agent_artifacts.py": "0644", "tools/agent-artifacts/report.html": "0644"}
	if m.nativeArtifacts() {
		required = map[string]string{"bin/aid": "0755", "bin/dashboard": "0755", "bin/aid-control": "0755", "bin/agent-artifacts": "0755"}
	}
	if len(m.Files) != len(required) {
		return m, refusal("bundle file set is invalid")
	}
	seen := map[string]bool{"manifest.json": true}
	total := int64(0)
	for _, f := range m.Files {
		mode, ok := required[f.Path]
		if !ok || seen[f.Path] || f.Mode != mode || f.Size <= 0 || f.Size > binaryLimit || len(f.SHA256) != 64 {
			return m, refusal("bundle file record is invalid")
		}
		seen[f.Path] = true
		total += f.Size
		if total > 384*1024*1024 {
			return m, refusal("bundle exceeds size bound")
		}
		info, e := view.stat(f.Path)
		if e != nil || !info.Mode().IsRegular() || !view.directorySafe(filepath.Dir(f.Path)) || info.Size() != f.Size {
			return m, refusal("bundle file metadata mismatch")
		}
		uid, ok := owner(info)
		if !ok || uid != o.Host.Account.UID || !safeBundleFileMode(info.Mode().Perm(), f.Mode == "0755", private) || info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
			return m, refusal("bundle file ownership or mode is unsafe")
		}
		fd, e := view.open(f.Path)
		if e != nil {
			return m, refusal("bundle file is unreadable")
		}
		opened, e := fd.Stat()
		if e != nil || !sameTrustedFile(info, opened, o.Host.Account.UID) {
			fd.Close()
			return m, refusal("bundle file changed or ACLs are unsafe")
		}
		sum := sha256.New()
		n, e := io.Copy(sum, io.LimitReader(fd, f.Size+1))
		fd.Close()
		if e != nil || n != f.Size || hex.EncodeToString(sum.Sum(nil)) != f.SHA256 {
			return m, refusal("bundle file checksum mismatch")
		}
	}
	count := 0
	var inspectDirectory func(string, string) error
	inspectDirectory = func(directory, relative string) error {
		if !view.directorySafe(directory) {
			return errors.New("linked directory")
		}
		info, err := view.stat(directory)
		if err != nil {
			return err
		}
		uid, known := owner(info)
		if !known || uid != o.Host.Account.UID || !safeBundleDirMode(info.Mode().Perm(), private) || info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
			return errors.New("directory ownership or mode")
		}
		file, err := view.open(directory)
		if err != nil {
			return err
		}
		entries, err := file.ReadDir(33)
		_ = file.Close()
		if err != nil && err != io.EOF {
			return err
		}
		if len(entries) > 32 {
			return errors.New("entry count")
		}
		for _, entry := range entries {
			count++
			if count > 32 {
				return errors.New("entry count")
			}
			name := entry.Name()
			if relative != "" {
				name = relative + "/" + name
			}
			if !private && entry.Type().IsRegular() && isBenignBundleFile(name, entry.IsDir(), entry.Type()&os.ModeSymlink != 0) {
				continue
			}
			if entry.IsDir() {
				if name != "bin" && (m.nativeArtifacts() || name != "tools" && name != "tools/agent-artifacts") {
					return errors.New("unlisted directory")
				}
				if err := inspectDirectory(filepath.Join(directory, entry.Name()), name); err != nil {
					return err
				}
			} else if !seen[name] || entry.Type()&os.ModeSymlink != 0 {
				return errors.New("unlisted entry")
			}
		}
		return nil
	}
	if inspectDirectory(".", "") != nil {
		return m, refusal("bundle contains an unlisted, unsafe or unreadable entry")
	}

	if err := o.verifyNativeHeadersAccess(view); err != nil {
		return m, err
	}
	if view.dataOnly {
		return m, nil
	}
	if view.untrusted {
		probes, close, err := o.snapshotBinaries(ctx, view.stage, m.Files)
		if err != nil {
			return m, err
		}
		defer func() {
			if err := close(); err != nil {
				if result == nil {
					result = err
				} else {
					result = refusal("%v; private probe cleanup incomplete", result)
				}
			}
		}()
		view.probes = probes
	}
	// Verify every executable's format before executing any bundle binary.
	for _, name := range m.binaries() {
		label := view.command(ctx, o, name, "version")
		if !success(label) || label.Stderr != "" || !labelPattern.MatchString(strings.TrimSpace(label.Stdout)) || strings.TrimSpace(label.Stdout) != m.Version+" · "+m.Revision[:12] {
			return m, refusal("bundle version label differs from manifest (%s)", name)
		}
		if !legacy || name == "agent-artifacts" {
			if e = o.verifyPayloadMetadataAccess(ctx, view, name, m); e != nil {
				return m, e
			}
		}
	}
	return m, nil
}

func (o *Operator) verifyNativeHeadersAccess(view releaseAccess) error {
	if view.stage == nil {
		return refusal("release input is not anchored")
	}
	names := coreBinaries
	if view.stage.files["bin/agent-artifacts"] != nil {
		names = nativeBinaries
	}
	for _, name := range names {
		if err := o.verifyNativeHeaderAccess(view, name); err != nil {
			return err
		}
	}
	return nil
}
func (o *Operator) verifyNativeHeaderAccess(view releaseAccess, name string) error {
	binary := "bin/" + name
	info, e := view.stat(binary)
	if e != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > binaryLimit || info.Mode().Perm()&0022 != 0 || info.Mode().Perm()&0100 == 0 || !view.directorySafe("bin") {
		return refusal("release binary is not a bounded trusted executable")
	}
	uid, known := owner(info)
	if !known || uid != o.Host.Account.UID {
		return refusal("release binary ownership is unsafe")
	}
	fd, e := view.open(binary)
	if e != nil {
		return refusal("release binary could not be opened")
	}
	opened, e := fd.Stat()
	if e != nil || !os.SameFile(info, opened) {
		fd.Close()
		return refusal("release binary identity changed")
	}
	file, e := macho.NewFile(fd)
	if e != nil {
		fd.Close()
		return refusal("bundle binary is not a native Mach-O executable")
	}
	cpu := macho.CpuArm64
	if o.Host.Arch == "amd64" {
		cpu = macho.CpuAmd64
	}
	valid := file.Cpu == cpu && file.Type == macho.TypeExec
	file.Close()
	fd.Close()
	if !valid {
		return refusal("bundle binary architecture mismatch")
	}
	return nil
}

// v1 releases predate manifests. Their exact definitions, private release
// directory, trusted files and clean version labels form the legacy boundary.
// Every new v2 release must retain its checked manifest and complete file set.
func (o *Operator) verifyInstalledRelease(ctx context.Context, s Spec) (result error) {
	if !privateDirectory(s.Release, o.Host.Account.UID) {
		return refusal("release is not a private directory of this user")
	}
	if exists(filepath.Join(s.Release, "manifest.json")) {
		m, err := o.verifyRelease(ctx, s.Release, true)
		if err != nil {
			return err
		}
		if m.Revision[:12] != s.Revision() {
			return refusal("release manifest revision differs from its directory")
		}
		return nil
	}
	if s.Version != 1 {
		return refusal("v2 release manifest is missing")
	}
	probes, close, err := o.installedMetadata(ctx, s, []string{"dashboard", "aid-control"})
	if err != nil {
		return err
	}
	defer func() {
		if err := close(); err != nil && result == nil {
			result = err
		}
	}()
	for _, j := range jobs {
		if err := validateVersionResult(probes.command(ctx, o, j.Binary(), "version"), s.Revision()); err != nil {
			return err
		}
	}
	return nil
}
