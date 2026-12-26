package production

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jochenrieger/aid/internal/artifactscan"
)

const Usage = `usage: aid service install (--bundle DIR | --source) --path LIST [--port PORT] [--catalogue-mode none|external] [--work-catalogue DIR] [--tailscale-path PATH | --no-tailscale]
       aid service update [dashboard|control] (--bundle DIR | --source) [--port PORT] [--path LIST] [--tailscale-path PATH | --no-tailscale]
       aid service rollback dashboard|control
       aid service restart dashboard|control [--port PORT] [--path LIST] [--tailscale-path PATH | --no-tailscale]
       aid service apply-setup --revision N
       aid service remove [--purge]
       aid service status [--json]`

func itoa(n int) string      { return strconv.Itoa(n) }
func boolText(b bool) string { return strconv.FormatBool(b) }

// ParseOptions performs usage validation before account or host reads and
// returns a specific, actionable error when arguments are invalid.
func ParseOptions(args []string) (Options, error) {
	var o Options
	if len(args) == 0 {
		return o, errors.New("missing service subcommand")
	}
	o.Command = args[0]
	args = args[1:]
	if o.Command == "apply-setup" {
		if len(args) != 2 || args[0] != "--revision" || args[1] == "" || args[1][0] == '0' {
			return o, errors.New("apply-setup requires --revision N with a positive integer")
		}
		for _, c := range args[1] {
			if c < '0' || c > '9' {
				return o, errors.New("apply-setup --revision must be a positive decimal integer")
			}
		}
		n, err := strconv.ParseUint(args[1], 10, 53)
		if err != nil || n == 0 {
			return o, errors.New("apply-setup --revision is out of range")
		}
		o.SetupRevision = n
		return o, nil
	}
	allowed := map[string][]string{
		"install":  {"source", "bundle", "path", "port", "catalogue-mode", "work-catalogue", "tailscale-path", "no-tailscale"},
		"update":   {"source", "bundle", "path", "port", "tailscale-path", "no-tailscale"},
		"rollback": {},
		"restart":  {"path", "port", "tailscale-path", "no-tailscale"},
		"remove":   {"purge"},
		"status":   {"json"},
	}
	flags, ok := allowed[o.Command]
	if !ok {
		return o, fmt.Errorf("unknown service subcommand %q", o.Command)
	}
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "--") {
			if o.Job != "" {
				return o, fmt.Errorf("unexpected argument %q", arg)
			}
			if !validJob(Job(arg)) {
				return o, fmt.Errorf("unknown job %q (expected dashboard or control)", arg)
			}
			o.Job = Job(arg)
			continue
		}
		name, value, hasValue := strings.Cut(strings.TrimPrefix(arg, "--"), "=")
		if !slices.Contains(flags, name) {
			return o, fmt.Errorf("unknown flag --%s for aid service %s", name, o.Command)
		}
		if seen[name] {
			return o, fmt.Errorf("duplicate flag --%s", name)
		}
		seen[name] = true
		isBool := name == "source" || name == "no-tailscale" || name == "json" || name == "purge"
		if isBool {
			if hasValue {
				return o, fmt.Errorf("flag --%s does not take a value", name)
			}
		} else {
			if !hasValue {
				i++
				if i >= len(args) {
					return o, fmt.Errorf("flag --%s requires a value", name)
				}
				value = args[i]
			}
			if value == "" || strings.ContainsAny(value, "\x00\r\n") {
				return o, fmt.Errorf("flag --%s value is empty or contains invalid characters", name)
			}
		}
		switch name {
		case "source":
			o.Source = true
		case "bundle":
			o.Bundle = value
		case "path":
			o.Path = value
			o.PathSet = true
		case "port":
			portNum, err := strconv.Atoi(value)
			if err != nil || !validPort(portNum) {
				return o, fmt.Errorf("flag --port must be an integer between 1 and 65535")
			}
			o.Port = portNum
			o.PortSet = true
		case "purge":
			o.Purge = true
		case "catalogue-mode":
			o.Mode = value
		case "work-catalogue":
			o.Catalogue = value
		case "tailscale-path":
			o.Tailscale = value
			o.TailscaleSet = true
		case "no-tailscale":
			o.NoTailscale = true
			o.TailscaleSet = true
		case "json":
			o.JSON = true
		}
	}
	if o.Tailscale != "" && o.NoTailscale {
		return o, errors.New("--tailscale-path and --no-tailscale cannot be used together")
	}
	if o.Bundle != "" {
		normalized, ok := NormalizeDirectoryPath(o.Bundle)
		if !ok {
			return o, errors.New("--bundle must be a clean absolute directory path")
		}
		o.Bundle = normalized
	}
	if o.Tailscale != "" && !cleanAbsolute(o.Tailscale) {
		return o, errors.New("--tailscale-path must be a clean absolute executable path")
	}
	if (o.Command == "restart" || o.Command == "rollback") && o.Job == "" {
		return o, fmt.Errorf("%s requires a job argument (dashboard or control)", o.Command)
	}
	if (o.Command == "install" || o.Command == "remove" || o.Command == "status") && o.Job != "" {
		return o, fmt.Errorf("%s does not take a job argument", o.Command)
	}
	if o.Job == Control && (o.TailscaleSet || o.PortSet) {
		return o, errors.New("Tailscale and port flags apply only to dashboard, not control")
	}
	if o.Command == "install" || o.Command == "update" {
		if o.Source && o.Bundle != "" {
			return o, errors.New("--source and --bundle cannot be used together")
		}
		if !o.Source && o.Bundle == "" {
			return o, fmt.Errorf("%s requires either --bundle DIR or --source", o.Command)
		}
	}
	if o.Command == "install" {
		if !o.PathSet {
			return o, errors.New("install requires --path LIST")
		}
		if o.Mode == "" {
			o.Mode = "none"
		}
		if o.Mode != "none" && o.Mode != "external" {
			return o, fmt.Errorf("invalid --catalogue-mode %q (expected none or external)", o.Mode)
		}
		if o.Mode == "none" && o.Catalogue != "" {
			return o, errors.New("--work-catalogue cannot be used with --catalogue-mode none")
		}
		if o.Mode == "external" {
			normalized, ok := NormalizeDirectoryPath(o.Catalogue)
			if !ok {
				return o, errors.New("--catalogue-mode external requires a clean absolute --work-catalogue directory path")
			}
			o.Catalogue = normalized
		}
	}
	return o, nil
}

func (o *Operator) Run(ctx context.Context, opts Options) error {
	h := o.Host
	o.artifactSourceVerified = false
	if h == nil {
		return refusal("native service host is unavailable")
	}
	o.artifactCallerDirectory = h.Root
	if opts.Command == "status" {
		return o.status(ctx, opts.JSON)
	}
	if h.Platform != "darwin" {
		return refusal("the production runtime is macOS only")
	}
	if h.Account.UID <= 0 {
		return refusal("run as the verified current user, never root")
	}
	if h.Paths != AccountLayout(h.Account) {
		return refusal("operator paths do not match the verified account")
	}
	// Only source releases resolve or require a checkout. A bundle installation
	// and all installed lifecycle operations need no Git, compiler or Tower.
	if opts.Command == "install" || opts.Command == "update" {
		for _, n := range []string{"DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG", "DDEV_XDG_CONFIG_HOME"} {
			if _, set := h.Environment[n]; set {
				o.log("Warning: %s is set in this shell; LaunchAgent jobs run with a clean environment and will not inherit it.", n)
			}
		}
	}
	if opts.Source {
		if _, err := o.cleanMain(ctx); err != nil {
			return err
		}
		o.artifactSourceVerified = true
	}
	var purgePlan *purgeTargets
	if opts.Command == "remove" && opts.Purge {
		var err error
		purgePlan, err = o.preflightPurge()
		if err != nil {
			return err
		}
	}
	if e := o.ensureRuntimeDirectory(opts.Command == "install", opts.Command != "remove"); e != nil {
		return e
	}
	unlock, e := o.takeLock()
	if e != nil {
		return e
	}
	defer unlock()
	defer func() {
		if e := o.removeStage(); e != nil {
			o.log("Stage cleanup failed: %v", e)
		}
	}()
	switch opts.Command {
	case "apply-setup":
		return o.applySetup(ctx, opts.SetupRevision)
	case "install":
		return o.install(ctx, opts)
	case "update":
		return o.update(ctx, opts)
	case "rollback":
		if e = o.activate(ctx, opts.Job, "rollback", Spec{}); e != nil {
			return e
		}
		return o.prune()
	case "restart":
		return o.restart(ctx, opts)
	case "remove":
		return o.remove(ctx, opts.Purge, purgePlan)
	default:
		return errors.New(Usage)
	}
}

// PathIssue records one PATH entry rejected by declaredPath rules.
type PathIssue struct {
	Entry  string `json:"entry"`
	Reason string `json:"reason"`
}

func (i PathIssue) String() string {
	if i.Entry == "" {
		return i.Reason
	}
	return i.Reason + ": " + i.Entry
}

// PathInspection is the read-only preflight result of checking a PATH list
// against declaredPath rules. Valid keeps the declared spelling, so a stable
// Homebrew symlink survives the upgrade that deletes its versioned target.
type PathInspection struct {
	Valid     []string
	resolved  []string // targets of Valid, by index
	Sanitized string
	Skipped   []PathIssue
	Issues    []PathIssue
	Overflow  bool
}

// resolveForbiddenRoots returns each root as spelled and as resolved.
func resolveForbiddenRoots(roots []string) []string {
	resolved := make([]string, 0, 2*len(roots))
	for _, p := range roots {
		if p == "" {
			continue
		}
		cleaned := filepath.Clean(p)
		resolved = append(resolved, cleaned)
		if canonical, err := filepath.EvalSymlinks(p); err == nil && canonical != cleaned {
			resolved = append(resolved, canonical)
		}
	}
	return resolved
}

func hasControlChar(value string) bool {
	return strings.IndexFunc(value, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0
}

func isStandardPackagePrefix(resolved string) bool {
	return containsPath("/opt/homebrew", resolved) || containsPath("/usr/local", resolved)
}

func validPathText(path string) bool {
	return cleanAbsolute(path) && !hasControlChar(path) && !strings.ContainsRune(path, ':') && !strings.ContainsRune(path, os.PathListSeparator)
}

// maxSymlinks is the macOS kernel limit for one lookup.
const maxSymlinks = 32

// followPath resolves an absolute path one component at a time, as the kernel
// does. pivots are the symlinks it followed and the directories it left through
// "..": replacing any of them changes the result. A missing path is returned
// with os.ErrNotExist and the part that could not be followed.
func followPath(path string) (resolved string, pivots []string, err error) {
	resolved = "/"
	links := 0
	for path != "" {
		var part string
		part, path, _ = strings.Cut(path, "/")
		switch part {
		case "", ".":
			continue
		case "..":
			pivots = append(pivots, resolved)
			resolved = filepath.Dir(resolved)
			continue
		}
		next := filepath.Join(resolved, part)
		info, err := os.Lstat(next)
		if err != nil {
			return next, pivots, err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			if !info.IsDir() && path != "" {
				return next, pivots, errors.New("not a directory")
			}
			resolved = next
			continue
		}
		pivots = append(pivots, next)
		if links++; links > maxSymlinks {
			return next, pivots, errors.New("too many symlinks")
		}
		target, err := os.Readlink(next)
		if err != nil {
			return next, pivots, err
		}
		if filepath.IsAbs(target) {
			resolved = "/"
		}
		path = target + "/" + path
	}
	return resolved, pivots, nil
}

func trustedPathOwner(path string, info os.FileInfo, uid int) bool {
	got, ok := owner(info)
	return isStandardPackagePrefix(path) || ok && (got == 0 || got == uid)
}

// writableByOthers applies one ownership and mode policy to PATH targets, tools
// and the directories above them. The administrators' group may write to the
// package prefixes and to /Applications, which macOS ships as root:admin 0775.
func writableByOthers(path string, info os.FileInfo, uid int) string {
	perm := info.Mode().Perm()
	got, _ := owner(info)
	adminWritable := isStandardPackagePrefix(path) || path == "/Applications" && got == 0
	switch {
	case perm&0002 != 0:
		return "is world-writable"
	case !trustedPathOwner(path, info, uid) || perm&0020 != 0 && !adminWritable:
		return "has unsafe ownership or write permissions"
	}
	return ""
}

// replaceable reports whether an untrusted account could put something else
// at path, because it can write to an existing directory above it.
func replaceable(path string, uid int) bool {
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		info, err := os.Lstat(dir)
		if !errors.Is(err, os.ErrNotExist) && (err != nil || !info.IsDir() || writableByOthers(dir, info, uid) != "") {
			return true
		}
		if dir == filepath.Dir(dir) {
			return false
		}
	}
}

// followTrustedPath resolves path and checks everything on the way that decides
// where it leads. The caller checks the target itself. A missing path is still
// returned, so that its place can be judged.
func followTrustedPath(path string, uid int, forbidden []string) (resolved string, problem string, missing bool) {
	if !filepath.IsAbs(path) {
		return "", "is not absolute", false
	}
	// Lexical cleaning of ".." after a symlink would name another directory.
	if slices.Contains(strings.Split(path, "/"), "..") {
		return "", "contains '..'", false
	}
	declared := filepath.Clean(path)
	if !validPathText(declared) {
		return "", "is an invalid path", false
	}
	resolved, pivots, e := followPath(declared)
	for _, pivot := range pivots {
		info, err := os.Lstat(pivot)
		if err != nil || !trustedPathOwner(pivot, info, uid) || replaceable(pivot, uid) {
			return "", "follows a symlink that another account could replace", false
		}
	}
	for _, path := range append(pivots, declared, resolved) {
		if slices.ContainsFunc(forbidden, func(root string) bool { return containsPath(root, path) }) {
			return "", "is inside the checkout, runtime or a temporary directory", false
		}
	}
	if errors.Is(e, os.ErrNotExist) {
		return resolved, "does not exist", true
	}
	if e != nil {
		return "", "could not be resolved", false
	}
	if !validPathText(resolved) {
		return "", "resolves to an invalid path", false
	}
	return resolved, "", false
}

// inspectPathEntry validates one PATH entry. Missing and empty entries are
// skippable (skipped=true), unlike unsafe ones.
func inspectPathEntry(entry string, uid int, forbidden []string) (resolved string, problem string, skipped bool) {
	if entry == "" {
		return "", "empty PATH entry", true
	}
	resolved, problem, skipped = followTrustedPath(entry, uid, forbidden)
	if problem == "" {
		if info, err := os.Lstat(resolved); err != nil || !info.IsDir() {
			problem = "is not a directory"
		} else {
			problem = writableByOthers(resolved, info, uid)
		}
	}
	if problem != "" {
		problem = "PATH entry " + problem
	}
	return resolved, problem, skipped
}

// inspectTool applies the PATH policy to one executable file and every
// directory above it.
func (h *Host) inspectTool(path string) (resolved string, problem string) {
	uid := h.Account.UID
	resolved, problem, _ = followTrustedPath(path, uid, resolveForbiddenRoots(h.forbiddenRoots(false)))
	if problem != "" {
		return "", problem
	}
	info, err := os.Lstat(resolved)
	switch {
	case err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0:
		return "", "is not an executable file"
	case info.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0:
		return "", "changes the account or group it runs as"
	case replaceable(resolved, uid):
		return "", "is in a directory that another account could change"
	}
	return resolved, writableByOthers(resolved, info, uid)
}

// InspectDeclaredPath validates every entry in a colon-separated PATH list
// using the exact same rules as aid service install/update/restart and returns
// both the offending entries and a deduplicated safe subset.
func InspectDeclaredPath(list string, uid int, forbidden []string) PathInspection {
	if list == "" {
		return PathInspection{Issues: []PathIssue{{Entry: "", Reason: "PATH is empty"}}}
	}
	resolvedForbidden := resolveForbiddenRoots(forbidden)
	var out PathInspection
	for _, entry := range strings.Split(list, ":") {
		resolved, problem, skipped := inspectPathEntry(entry, uid, resolvedForbidden)
		if problem != "" {
			if skipped {
				out.Skipped = append(out.Skipped, PathIssue{Entry: entry, Reason: problem})
			} else {
				out.Issues = append(out.Issues, PathIssue{Entry: entry, Reason: problem})
			}
			continue
		}
		declared := filepath.Clean(entry)
		if i := slices.Index(out.resolved, resolved); i < 0 {
			out.Valid = append(out.Valid, declared)
			out.resolved = append(out.resolved, resolved)
		} else if cellarAlternative(out.Valid[i]) != "" && cellarAlternative(declared) == "" {
			out.Valid[i] = declared
		}
	}
	out.Sanitized = strings.Join(out.Valid, ":")
	if len(out.Valid) > 64 || len(out.Sanitized) > 4096 {
		out.Overflow = true
	}
	return out
}

// cellarAlternative names what to declare instead of a directory under
// PREFIX/Cellar/FORMULA/VERSION, which the next Homebrew upgrade deletes. It is
// empty for every other path.
func cellarAlternative(path string) string {
	prefix, keg, _ := strings.Cut(path, "/Cellar/")
	formula, rest, _ := strings.Cut(keg, "/")
	version, dir, _ := strings.Cut(rest, "/")
	if prefix == "" || formula == "" || version == "" {
		return ""
	}
	stable := filepath.Join(prefix, "opt", formula, dir)
	if dir == "bin" || dir == "sbin" {
		return filepath.Join(prefix, dir) + " or " + stable
	}
	return stable
}

// forbiddenRoots lists the directories that no job may take tools from.
func (h *Host) forbiddenRoots(includeCheckout bool) []string {
	roots := append([]string{h.Paths.Runtime}, h.TemporaryRoots...)
	if includeCheckout || h.SourceRootVerified {
		roots = append(roots, h.Root)
	}
	return roots
}

// InspectDeclaredPath checks list against this host's verified account,
// runtime, temporary roots and (optionally) checkout root.
func (h *Host) InspectDeclaredPath(list string, includeCheckout bool) PathInspection {
	return InspectDeclaredPath(list, h.Account.UID, h.forbiddenRoots(includeCheckout))
}

func (o *Operator) declaredPath(list string) (string, error) {
	if list == "" {
		return "", refusal("--path is empty; declare the PATH the jobs get")
	}
	inspection := o.Host.InspectDeclaredPath(list, false)
	for _, skipped := range inspection.Skipped {
		o.log("Warning: skipping %s", skipped)
	}
	if len(inspection.Issues) > 0 {
		return "", refusal("%s", inspection.Issues[0])
	}
	if len(inspection.Valid) == 0 {
		return "", refusal("no usable PATH entries remain")
	}
	if inspection.Overflow {
		return "", refusal("declared PATH exceeds 64 entries or 4096 bytes")
	}
	for i, declared := range inspection.Valid {
		o.log("PATH entry: %s -> %s", declared, inspection.resolved[i])
		if alternative := cellarAlternative(declared); alternative != "" {
			o.log("Warning: %s is versioned and disappears with the next brew upgrade; declare %s instead", declared, alternative)
		}
	}
	return inspection.Sanitized, nil
}

// CheckStartupPath reports missing and unsafe entries in the PATH of a starting
// job and removes the unsafe ones from this process, so that a symlink
// repointed after installation cannot supply its tools. It never stops the job.
func CheckStartupPath(log func(string)) {
	h, err := NewSystem()
	if err != nil {
		log("Warning: PATH was not checked: " + err.Error())
		return
	}
	list := os.Getenv("PATH")
	if safe := h.startupPath(list, log); safe != list {
		if err := os.Setenv("PATH", safe); err != nil {
			log("Warning: unsafe PATH entries could not be removed: " + err.Error())
		}
	}
}

// startupPath keeps a missing entry only where no other account could create
// it; an interrupted brew upgrade then heals without a restart.
func (h *Host) startupPath(list string, log func(string)) string {
	forbidden := resolveForbiddenRoots(h.forbiddenRoots(false))
	kept := []string{}
	for _, entry := range strings.Split(list, ":") {
		resolved, problem, missing := inspectPathEntry(entry, h.Account.UID, forbidden)
		ignored := ""
		if problem == "" || missing && entry != "" && !replaceable(resolved, h.Account.UID) {
			kept = append(kept, filepath.Clean(entry))
		} else {
			ignored = " (ignored)"
		}
		if problem != "" {
			log(safeText(fmt.Sprintf("Warning: %s%s", PathIssue{entry, problem}, ignored)))
		}
	}
	return strings.Join(kept, ":")
}

// CheckStartupTailscale returns the Tailscale CLI a starting dashboard may run
// in place of path. Call it after CheckStartupPath.
func CheckStartupTailscale(path string, log func(string)) string {
	h, err := NewSystem()
	if err != nil {
		log("Warning: Tailscale CLI was not checked: " + err.Error())
		return os.DevNull
	}
	return h.startupTailscale(path, os.Getenv("PATH"), log)
}

// startupTailscale tries path, then PATH, then the application, like the
// dashboard itself. If none is safe it returns a file that is never executable:
// an empty path would make the dashboard search the same places unchecked.
func (h *Host) startupTailscale(path, list string, log func(string)) string {
	for _, candidate := range []string{path, findOnPath(list, "tailscale"), h.TailscaleApplication} {
		if candidate == "" || candidate != path && !executable(candidate) {
			continue
		}
		resolved, problem := h.inspectTool(candidate)
		if problem == "" && candidate == h.TailscaleApplication && candidate != path && resolved != candidate {
			problem = "is a symlink"
		}
		if problem == "" {
			return candidate
		}
		log(safeText(fmt.Sprintf("Warning: Tailscale CLI %s: %s (ignored)", problem, candidate)))
	}
	return os.DevNull
}
func (o *Operator) validateEnvironment(env map[string]string) error {
	if e := o.validateEnvironmentIdentity(env); e != nil {
		return e
	}
	if !privateDirectory(env["TMPDIR"], o.Host.Account.UID) {
		return refusal("job environment does not match the verified private temporary directory")
	}
	return nil
}
func (o *Operator) validateEnvironmentIdentity(env map[string]string) error {
	h := o.Host
	if len(env) != 6 || env["HOME"] != h.Account.Home || env["USER"] != h.Account.Name || env["LOGNAME"] != h.Account.Name {
		return refusal("job environment does not match the verified account")
	}
	for _, n := range envNames {
		if env[n] == "" || strings.ContainsAny(env[n], "\x00\r\n") {
			return refusal("job environment has an invalid value")
		}
	}
	return nil
}
func (o *Operator) composeEnv(ctx context.Context, path string) (map[string]string, error) {
	h := o.Host
	given, e := h.TempDir(ctx)
	if e != nil || !filepath.IsAbs(given) {
		return nil, refusal("DARWIN_USER_TEMP_DIR is unavailable")
	}
	tmp, e := filepath.EvalSymlinks(given)
	if e != nil || !privateDirectory(tmp, h.Account.UID) {
		return nil, refusal("DARWIN_USER_TEMP_DIR is not a private directory of this user")
	}
	lang := h.Environment["LANG"]
	if !localePattern.MatchString(lang) {
		lang = "en_US.UTF-8"
	}
	env := map[string]string{"HOME": h.Account.Home, "USER": h.Account.Name, "LOGNAME": h.Account.Name, "PATH": path, "LANG": lang, "TMPDIR": tmp}
	if e = o.validateEnvironment(env); e != nil {
		return nil, e
	}
	return env, nil
}
func findOnPath(path, name string) string {
	for _, d := range strings.Split(path, ":") {
		if !cleanAbsolute(d) {
			continue
		}
		p := filepath.Join(d, name)
		if executable(p) {
			return p
		}
	}
	return ""
}

func (o *Operator) tailscale(env map[string]string, opts Options, kept string) (string, error) {
	if opts.NoTailscale {
		return "", nil
	}
	candidate := kept
	if opts.TailscaleSet {
		candidate = opts.Tailscale
	} else if candidate == "" && opts.Command == "install" {
		candidate = findOnPath(env["PATH"], "tailscale")
		// The application is chosen implicitly, so it must not be a link.
		if app := o.Host.TailscaleApplication; candidate == "" && app != "" {
			if resolved, problem := o.Host.inspectTool(app); problem == "" && resolved == app {
				candidate = app
			}
		}
	}
	if candidate == "" {
		return "", nil
	}
	if !cleanAbsolute(candidate) || !executable(candidate) {
		return "", refusal("Tailscale CLI is not an absolute executable file")
	}
	o.log("Tailscale CLI: %s", candidate)
	if _, problem := o.Host.inspectTool(candidate); problem != "" {
		o.log("Warning: Tailscale CLI %s; the dashboard will not run it", problem)
	}
	return candidate, nil
}
func (o *Operator) preflightControlReadOnly(ctx context.Context, s Spec) error {
	status := o.statusControl(ctx, s.Binary(Control))
	if status.Availability != "ok" {
		return nil
	}
	count, e := o.countReceipts()
	if e != nil {
		return e
	}
	if count > 0 {
		return refusal("%d run receipts exist; stop or reconcile them in Work before retrying. Nothing was changed", count)
	}
	_, epoch, e := o.readEpoch()
	if e != nil || epoch != status.Epoch {
		return refusal("supervisor epoch receipt does not match its answer")
	}
	return nil
}
func (o *Operator) install(ctx context.Context, opts Options) error {
	p := o.Host.Paths
	var survivingJob Job
	var survivingSpec Spec
	var survivingRaw []byte
	existingJobs := []Job{}
	for _, j := range jobs {
		if exists(p.Definition(j)) {
			existingJobs = append(existingJobs, j)
		}
	}
	if len(existingJobs) > 0 {
		if !opts.Repair || len(existingJobs) > 1 {
			return refusal("%s already has a definition; use update or remove after an interrupted installation", existingJobs[0])
		}
		survivingJob = existingJobs[0]
		var e error
		survivingSpec, survivingRaw, e = o.readDefinition(survivingJob, p.Definition(survivingJob))
		if e != nil {
			return e
		}
		if _, e = o.trustedDefinition(ctx, survivingJob, survivingSpec, false); e != nil {
			return e
		}
	}
	port := Port
	if opts.PortSet {
		port = opts.Port
	}
	survivingHoldsPort := survivingJob == Dashboard && survivingSpec.effectivePort() == port && o.health(ctx, port) != nil
	if !survivingHoldsPort && !o.probePort(ctx, port) {
		return refusal("127.0.0.1:%d cannot be bound; nothing was activated", port)
	}
	if opts.Mode == "external" && !noLinks(opts.Catalogue) {
		return refusal("external catalogue directory is missing or unsafe")
	}
	if exists(p.State) && !privateDirectory(p.State, o.Host.Account.UID) {
		return refusal("existing state directory is unsafe")
	}
	path, e := o.declaredPath(opts.Path)
	if e != nil {
		return e
	}
	env, e := o.composeEnv(ctx, path)
	if e != nil {
		return e
	}
	tailscale, e := o.tailscale(env, opts, "")
	if e != nil {
		return e
	}
	release, revision, e := o.prepareRelease(ctx, opts)
	if e != nil {
		return e
	}
	specs := map[Job]Spec{}
	for _, j := range jobs {
		s := Spec{Version: 2, Release: release, Env: env, State: p.State, Mode: opts.Mode, Catalogue: opts.Catalogue}
		if j == Dashboard {
			if port != Port {
				s.Port = port
			}
			s.Tailscale = tailscale
		}
		s, e = o.preflight(ctx, j, s, true)
		if e != nil {
			return e
		}
		specs[j] = s
	}
	// state.Open remains the sole creator of authentication identity/token.
	if !exists(p.State) {
		if e = os.Mkdir(p.State, 0700); e != nil {
			return refusal("private state directory could not be created")
		}
		if e = clearPrivateDirectoryACL(p.State); e != nil {
			return refusal("private state directory ACL cleanup failed")
		}
	}
	survivingRemoved := false
	restoreSurviving := func() string {
		if !survivingRemoved {
			return ""
		}
		restoreCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := o.atomic(p.Definition(survivingJob), survivingRaw, survivingSpec.definitionMode(), "", ""); err != nil {
			return fmt.Sprintf("; failed to restore previous %s definition (%v)", survivingJob, err)
		}
		if _, err := o.start(restoreCtx, survivingJob, survivingSpec, false, ""); err != nil {
			return fmt.Sprintf("; previous %s definition restored but bootstrap failed (%v)", survivingJob, err)
		}
		return fmt.Sprintf("; previous %s job restored", survivingJob)
	}
	if survivingJob != "" {
		if survivingJob == Control {
			rg, err := o.controlGate(ctx, survivingSpec.Binary(Control), false)
			if err != nil {
				return err
			}
			remErr := func() error {
				if err := rg.check(); err != nil {
					return err
				}
				if err := o.launch(ctx, "bootout", Control); err != nil {
					return err
				}
				survivingRemoved = true
				return os.Remove(p.Definition(Control))
			}()
			endErr := rg.release()
			if remErr != nil || endErr != nil {
				restored := restoreSurviving()
				return refusal("could not remove incomplete control definition%s", restored)
			}
		} else {
			if err := o.stopDashboard(ctx, survivingSpec, false); err != nil {
				return err
			}
			survivingRemoved = true
			if err := os.Remove(p.Definition(Dashboard)); err != nil {
				restored := restoreSurviving()
				return refusal("incomplete dashboard stopped but definition removal failed%s", restored)
			}
		}
		if survivingHoldsPort {
			free, _ := o.wait(ctx, 5*time.Second, func() (bool, error) { return o.probePort(ctx, port), nil })
			if !free {
				restored := restoreSurviving()
				return refusal("127.0.0.1:%d is still occupied after stopping incomplete dashboard%s", port, restored)
			}
		}
	}
	status := o.statusControl(ctx, specs[Control].Binary(Control))
	if status.Availability == "ok" || status.Reason != "supervisor_absent" {
		restored := restoreSurviving()
		return refusal("install needs an absent supervisor; nothing was activated%s", restored)
	}
	g, e := o.controlGate(ctx, specs[Control].Binary(Control), true)
	if e != nil {
		restored := restoreSurviving()
		if restored != "" {
			return refusal("%v%s", e, restored)
		}
		return e
	}
	writeErr := func() error {
		if !exists(p.Agents) {
			if e = os.Mkdir(p.Agents, 0755); e != nil {
				return refusal("LaunchAgents directory could not be created")
			}
		}
		resolvedAgents, ok := resolveDirectory(p.Agents)
		if !ok {
			return refusal("LaunchAgents directory path is unsafe")
		}
		info, ok := directoryWithoutACLGrants(resolvedAgents)
		if !ok {
			return refusal("LaunchAgents directory metadata or ACLs are unsafe")
		}
		uid, known := owner(info)
		if !known || uid != o.Host.Account.UID || info.Mode().Perm()&0022 != 0 {
			return refusal("LaunchAgents directory ownership, mode or ACLs are unsafe")
		}
		for _, j := range jobs {
			if e = o.ensureLog(j); e != nil {
				return e
			}
		}
		for _, j := range jobs {
			if e = g.check(); e != nil {
				return e
			}
			data, e := RenderDefinition(p, j, specs[j])
			if e != nil {
				return e
			}
			if e = o.atomic(p.Definition(j), data, specs[j].definitionMode(), "", "install-"+string(j)+"-sync"); e != nil {
				return e
			}
		}
		return nil
	}()
	if writeErr != nil {
		if g.check() == nil {
			for _, j := range jobs {
				_ = os.Remove(p.Definition(j))
			}
		}
		_ = g.release()
		restored := restoreSurviving()
		return refusal("install failed before any job started: %v%s. Inspect status; remove any retained definitions before installing again", writeErr, restored)
	}
	if g.release() != nil {
		if survivingRemoved {
			for _, j := range jobs {
				if j != survivingJob {
					_ = os.Remove(p.Definition(j))
				}
			}
			restored := restoreSurviving()
			return refusal("install hold helper did not end; no new job was bootstrapped%s", restored)
		}
		return refusal("install hold helper did not end; definitions remain, no job was bootstrapped")
	}
	controlBootstrapped := false
	failure := func() error {
		if e = o.launch(ctx, "bootstrap", Control); e != nil {
			return e
		}
		controlBootstrapped = true
		if ok, e := o.ready(ctx, Control, specs[Control], ""); e != nil || !ok {
			return refusal("supervisor did not become ready")
		}
		if _, e = o.start(ctx, Dashboard, specs[Dashboard], false, ""); e != nil {
			return e
		}
		if ok, e := o.ready(ctx, Dashboard, specs[Dashboard], ""); e != nil || !ok {
			return refusal("dashboard did not become ready")
		}
		return nil
	}()
	if failure != nil {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if e = o.stopDashboard(cleanupCtx, specs[Dashboard], true); e != nil {
			return refusal("install failed (%v); dashboard cleanup failed (%v); definitions retained", failure, e)
		}
		if e = os.Remove(p.Definition(Dashboard)); e != nil {
			return refusal("install failed; dashboard down, definition removal failed")
		}
		undo, e := o.controlGate(cleanupCtx, specs[Control].Binary(Control), !controlBootstrapped)
		if e != nil {
			return refusal("install failed (%v). Dashboard removed; supervisor stays under launchd with its definition (%v). Use remove after reconciling it", failure, e)
		}
		cleanupErr := func() error {
			if e = undo.check(); e != nil {
				return e
			}
			if e = o.launch(cleanupCtx, "bootout", Control); e != nil {
				return e
			}
			return os.Remove(p.Definition(Control))
		}()
		releaseErr := undo.release()
		if cleanupErr != nil || releaseErr != nil {
			return refusal("install failed; supervisor cleanup incomplete. Inspect status")
		}
		restored := restoreSurviving()
		return refusal("install failed (%v). Both jobs taken down and definitions removed; release and logs retained%s", failure, restored)
	}
	if e = o.promoteOperator(release); e != nil {
		return e
	}
	if _, e = o.finalizeArtifacts(ctx, specs[Dashboard], ""); e != nil {
		return e
	}
	if e = o.prune(); e != nil {
		return e
	}
	o.log("Installed %s: http://127.0.0.1:%d/", revision, port)
	return nil
}
func (o *Operator) update(ctx context.Context, opts Options) error {
	selected := jobs
	if opts.Job != "" {
		selected = []Job{opts.Job}
	}
	current := map[Job]Spec{}
	// Parse current AND previous of both selected jobs before building or changing
	// either. A malformed recovery target must not be discovered mid-operation.
	for _, j := range selected {
		s, _, e := o.readDefinition(j, o.Host.Paths.Definition(j))
		if e != nil {
			return e
		}
		// An installation this operator does not trust is refused before any
		// repair or release. activate checks again right before each change.
		if _, e = o.trustedDefinition(ctx, j, s, false); e != nil {
			return e
		}
		current[j] = s
		if exists(o.Host.Paths.Previous(j)) {
			if _, _, e = o.readDefinition(j, o.Host.Paths.Previous(j)); e != nil {
				return e
			}
		}
	}
	// Determine which jobs are due before compiling or publishing a release.
	var revision, fullRevision string
	if opts.Source {
		full, err := o.cleanMain(ctx)
		if err != nil {
			return err
		}
		revision = full[:12]
		fullRevision = full
	} else {
		manifest, err := o.verifyBundle(ctx, opts.Bundle)
		if err != nil {
			return err
		}
		revision = manifest.Revision[:12]
		fullRevision = manifest.Revision
	}
	pending := []Job{}
	finalized := false
	for _, job := range selected {
		portChanged := job == Dashboard && opts.PortSet && opts.Port != current[job].effectivePort()
		if current[job].Revision() == revision && !portChanged {
			if job == Dashboard {
				changed, err := o.finalizeArtifacts(ctx, current[job], fullRevision)
				if err != nil {
					return err
				}
				finalized = changed
			}
			o.log("%s: already at %s; restart with a flag changes environment alone", job, revision)
		} else {
			pending = append(pending, job)
		}
	}
	if len(pending) == 0 {
		active := current[selected[0]]
		if dash, ok := current[Dashboard]; ok {
			active = dash
		}
		operatorRepaired, err := o.repairOperator(ctx, active)
		if err != nil {
			return err
		}
		if finalized || operatorRepaired {
			if finalized {
				o.log("Finalized standalone Artifacts installation for dashboard %s; no job was restarted", revision)
			}
			if operatorRepaired {
				o.log("Repaired retained operator binary for %s; no job was restarted", revision)
			}
			return nil
		}
		return refusal("already at %s; nothing was activated", revision)
	}
	selected = pending
	release, preparedRevision, e := o.prepareRelease(ctx, opts)
	if e != nil {
		return e
	}
	if preparedRevision != revision {
		return refusal("release input changed during preparation; nothing was activated")
	}
	due := []Job{}
	specs := map[Job]Spec{}
	var declared string
	if opts.PathSet {
		declared, e = o.declaredPath(opts.Path)
		if e != nil {
			return e
		}
	}
	for _, j := range selected {
		s := current[j]
		path := s.Env["PATH"]
		if opts.PathSet {
			path = declared
		}
		s.Env, e = o.composeEnv(ctx, path)
		if e != nil {
			return e
		}
		s.Release = release
		if j == Dashboard {
			if opts.PortSet {
				if opts.Port == Port {
					s.Port = 0
				} else {
					s.Port = opts.Port
				}
			}
			if s.effectivePort() != current[Dashboard].effectivePort() && !o.probePort(ctx, s.effectivePort()) {
				return refusal("127.0.0.1:%d cannot be bound; nothing was activated", s.effectivePort())
			}
			s.Tailscale, e = o.tailscale(s.Env, opts, s.Tailscale)
			if e != nil {
				return e
			}
		}
		s, e = o.preflight(ctx, j, s, true)
		if e != nil {
			return e
		}
		if j == Control {
			if e = o.preflightControlReadOnly(ctx, current[j]); e != nil {
				return e
			}
		}
		specs[j] = s
		due = append(due, j)
	}
	if len(due) == 0 {
		return refusal("already at %s; nothing was activated", revision)
	}
	for i, j := range due {
		if e = o.activate(ctx, j, "write", specs[j]); e != nil {
			if i > 0 {
				if pe := o.promoteOperator(release); pe != nil {
					return refusal("%v. The updated dashboard stays on %s; operator binary promotion failed (%v); resolve the supervisor and retry update", e, revision, pe)
				}
				return refusal("%v. The updated dashboard stays on %s (retained operator updated); resolve the supervisor and retry update", e, revision)
			}
			if slices.Contains(due, Control) && j == Dashboard {
				return refusal("%v. The supervisor was not updated", e)
			}
			return e
		}
		if j == Dashboard {
			if _, e = o.finalizeArtifacts(ctx, specs[j], fullRevision); e != nil {
				if slices.Contains(due, Control) {
					return refusal("%v. The supervisor was not updated", e)
				}
				return e
			}
		}
	}
	if e = o.promoteOperator(release); e != nil {
		return e
	}
	if e = o.prune(); e != nil {
		return e
	}
	o.log("Updated to %s", revision)
	return nil
}
func (o *Operator) restart(ctx context.Context, opts Options) error {
	if !opts.PathSet && !opts.TailscaleSet && !opts.PortSet {
		return o.activate(ctx, opts.Job, "restart", Spec{})
	}
	s, _, e := o.readDefinition(opts.Job, o.Host.Paths.Definition(opts.Job))
	if e != nil {
		return e
	}
	path := s.Env["PATH"]
	if opts.PathSet {
		path, e = o.declaredPath(opts.Path)
		if e != nil {
			return e
		}
	}
	s.Env, e = o.composeEnv(ctx, path)
	if e != nil {
		return e
	}
	if opts.Job == Dashboard {
		origPort := s.effectivePort()
		if opts.PortSet {
			if opts.Port == Port {
				s.Port = 0
			} else {
				s.Port = opts.Port
			}
		}
		if s.effectivePort() != origPort && !o.probePort(ctx, s.effectivePort()) {
			return refusal("127.0.0.1:%d cannot be bound; nothing was activated", s.effectivePort())
		}
		s.Tailscale, e = o.tailscale(s.Env, opts, s.Tailscale)
		if e != nil {
			return e
		}
	}
	s, e = o.preflight(ctx, opts.Job, s, true)
	if e != nil {
		return e
	}
	if e = o.activate(ctx, opts.Job, "write", s); e != nil {
		return e
	}
	return o.prune()
}
func (o *Operator) remove(ctx context.Context, purge bool, purgePlan *purgeTargets) error {
	p := o.Host.Paths
	if purge && purgePlan == nil {
		var err error
		purgePlan, err = o.preflightPurge()
		if err != nil {
			return err
		}
	}
	specs := map[Job]Spec{}
	for _, j := range jobs {
		if exists(p.Definition(j)) {
			s, _, e := o.readDefinition(j, p.Definition(j))
			if e != nil {
				return e
			}
			if _, e = o.trustedDefinition(ctx, j, s, false); e != nil {
				return e
			}
			specs[j] = s
		}
	}
	if s, ok := specs[Control]; ok {
		g, e := o.controlGate(ctx, s.Binary(Control), false)
		if e != nil {
			return e
		}
		e = func() error {
			if e := g.check(); e != nil {
				return e
			}
			if e := o.launch(ctx, "bootout", Control); e != nil {
				return e
			}
			return os.Remove(p.Definition(Control))
		}()
		endErr := g.release()
		if e != nil {
			return refusal("control removal failed; dashboard unchanged")
		}
		if endErr != nil {
			return refusal("control removed but hold helper did not end; dashboard unchanged")
		}
	} else if s, ok := specs[Dashboard]; ok && o.statusControl(ctx, s.Binary(Control)).Availability == "ok" {
		if purge {
			return refusal("refusing to purge while an unexpected supervisor is still running; stop it first")
		}
		o.log("control: unexpected supervisor without a definition; left untouched")
	}
	if s, ok := specs[Dashboard]; ok {
		if e := o.stopDashboard(ctx, s, false); e != nil {
			return e
		}
		if e := os.Remove(p.Definition(Dashboard)); e != nil {
			return refusal("dashboard down but definition removal failed")
		}
		// launchctl bootout returns asynchronously; wait until no listener
		// remains on the port so an immediate reinstall does not race teardown.
		_, _ = o.wait(ctx, 5*time.Second, func() (bool, error) { return o.probePort(ctx, s.effectivePort()), nil })
	}
	if !purge {
		o.log("Removed the LaunchAgent definitions. State, releases, operator, standalone entries and logs stay.")
		return nil
	}
	if err := o.purgeInstalledFiles(purgePlan); err != nil {
		return err
	}
	o.log("Purged LaunchAgent definitions, private state, runtime, owned CLI links and Artifacts config.")
	return nil
}

var (
	aidStateFileMarkers = []string{"installation.json", "auth.token", "instance.lock", "control.lock", "setup-choice.json", "history.ndjson"}
	aidStateDirMarkers  = []string{"runs", "catalogue", "catalogue-providers", "control"}
)

type purgeTarget struct {
	label     string
	path      string
	canonical string
	info      os.FileInfo
	present   bool
}

type purgeTargets struct {
	state   purgeTarget
	runtime purgeTarget
}

func (o *Operator) hasOwnedRuntimeMarker(canonical string) bool {
	uid := o.Host.Account.UID
	isPrivateSubdir := func(name string) bool {
		info, err := os.Lstat(filepath.Join(canonical, name))
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm() != 0700 || info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
			return false
		}
		got, ok := owner(info)
		return ok && got == uid
	}
	isOwnedRegular := func(rel string, maxPerm os.FileMode) bool {
		info, err := os.Lstat(filepath.Join(canonical, rel))
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&^maxPerm != 0 || info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
			return false
		}
		got, ok := owner(info)
		return ok && got == uid
	}
	// Specific AID runtime payload files.
	if isPrivateSubdir("operator") && isOwnedRegular(filepath.Join("operator", "aid"), 0700) {
		return true
	}
	if isPrivateSubdir("entries") && isOwnedRegular(filepath.Join("entries", "agent-artifacts"), 0700) {
		return true
	}
	if isPrivateSubdir("logs") && (isOwnedRegular(filepath.Join("logs", "dashboard.log"), 0600) || isOwnedRegular(filepath.Join("logs", "aid-control.log"), 0600)) {
		return true
	}
	if isPrivateSubdir("releases") {
		if entries, err := os.ReadDir(filepath.Join(canonical, "releases")); err == nil {
			for _, entry := range entries {
				if releaseName.MatchString(entry.Name()) && isPrivateSubdir(filepath.Join("releases", entry.Name())) {
					return true
				}
			}
		}
	}
	// A freshly initialized AID runtime always has all three private subdirectories.
	return isPrivateSubdir("releases") && isPrivateSubdir("definitions") && isPrivateSubdir("logs")
}

func (o *Operator) validatePurgeDirectory(label, path string, fileMarkers, dirMarkers []string) (purgeTarget, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return purgeTarget{label: label, path: path}, nil
	}
	if err != nil {
		return purgeTarget{}, refusal("could not inspect %s directory for purge", label)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return purgeTarget{}, refusal("refusing to purge symlinked %s directory", label)
	}
	if !privateDirectory(path, o.Host.Account.UID) {
		return purgeTarget{}, refusal("refusing to purge unsafe %s directory", label)
	}
	resolvedParent, ok := resolveDirectory(filepath.Dir(path))
	if !ok {
		return purgeTarget{}, refusal("refusing to purge invalid %s directory", label)
	}
	canonical := filepath.Join(resolvedParent, filepath.Base(path))
	resolvedHome, _ := resolveDirectory(o.Host.Account.Home)
	if canonical == "/" || canonical == o.Host.Account.Home || (resolvedHome != "" && canonical == resolvedHome) {
		return purgeTarget{}, refusal("refusing to purge invalid %s directory", label)
	}
	entries, err := os.ReadDir(canonical)
	if err != nil {
		return purgeTarget{}, refusal("could not inspect %s directory contents for purge", label)
	}
	if len(entries) > 0 {
		recognized := false
		if label == "runtime" {
			recognized = o.hasOwnedRuntimeMarker(canonical)
		} else {
			for _, entry := range entries {
				name := entry.Name()
				isFileMarker := slices.Contains(fileMarkers, name)
				isDirMarker := slices.Contains(dirMarkers, name)
				if !isFileMarker && !isDirMarker {
					continue
				}
				eInfo, statErr := os.Lstat(filepath.Join(canonical, name))
				if statErr != nil || eInfo.Mode()&os.ModeSymlink != 0 {
					continue
				}
				eUID, known := owner(eInfo)
				if !known || eUID != o.Host.Account.UID {
					continue
				}
				if isFileMarker && eInfo.Mode().IsRegular() && eInfo.Mode().Perm()&0077 == 0 && eInfo.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) == 0 {
					recognized = true
					break
				}
				if isDirMarker && eInfo.IsDir() && eInfo.Mode().Perm() == 0700 && eInfo.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) == 0 {
					recognized = true
					break
				}
			}
		}
		if !recognized {
			return purgeTarget{}, refusal("refusing to purge unrecognized %s directory without AID markers", label)
		}
	}
	return purgeTarget{label: label, path: path, canonical: canonical, info: info, present: true}, nil
}

func (o *Operator) preflightPurge() (*purgeTargets, error) {
	p := o.Host.Paths
	st, err := o.validatePurgeDirectory("state", p.State, aidStateFileMarkers, aidStateDirMarkers)
	if err != nil {
		return nil, err
	}
	rt, err := o.validatePurgeDirectory("runtime", p.Runtime, nil, nil)
	if err != nil {
		return nil, err
	}
	return &purgeTargets{state: st, runtime: rt}, nil
}

func (o *Operator) isDefaultArtifactsProfile(data []byte) bool {
	if def, err := o.artifactDefaults(); err == nil && bytes.Equal(data, def) {
		return true
	}
	if def, err := artifactscan.DefaultProfileJSON(o.Host.Account.Home, ""); err == nil && bytes.Equal(data, def) {
		return true
	}
	return false
}

func (o *Operator) purgeInstalledFiles(plan *purgeTargets) error {
	h := o.Host
	p := h.Paths
	if plan == nil {
		var err error
		plan, err = o.preflightPurge()
		if err != nil {
			return err
		}
	}
	// Verify every validated purge directory still binds to the exact directory
	// inode inspected before any LaunchAgent or file removal occurs.
	verifyBound := func(t purgeTarget) error {
		if !t.present {
			return nil
		}
		curPath, err1 := os.Lstat(t.path)
		curCanon, err2 := os.Lstat(t.canonical)
		if err1 != nil || err2 != nil ||
			curPath.Mode()&os.ModeSymlink != 0 || curCanon.Mode()&os.ModeSymlink != 0 ||
			!os.SameFile(t.info, curPath) || !os.SameFile(t.info, curCanon) ||
			!privateDirectory(t.path, h.Account.UID) {
			return refusal("refusing to purge %s directory whose identity changed", t.label)
		}
		return nil
	}
	if err := verifyBound(plan.state); err != nil {
		return err
	}
	if err := verifyBound(plan.runtime); err != nil {
		return err
	}
	// Remove owned CLI symlinks in ~/.local/bin without touching foreign files.
	if binDir, ok := resolveDirectory(filepath.Join(h.Account.Home, ".local", "bin")); ok {
		ownedLinks := map[string]string{
			"aid":             filepath.Join(p.Runtime, "operator", "aid"),
			"agent-artifacts": filepath.Join(p.Runtime, "entries", "agent-artifacts"),
		}
		for name, expectedTarget := range ownedLinks {
			link := filepath.Join(binDir, name)
			target, err := os.Readlink(link)
			if err == nil && target == expectedTarget {
				if remErr := os.Remove(link); remErr != nil && !errors.Is(remErr, os.ErrNotExist) {
					return refusal("could not remove owned CLI link %s", link)
				}
			}
		}
	}
	// Remove AID's ~/.config/aid/artifacts.json only when an installation
	// ownership receipt in AID's runtime directory proves the exact installed
	// file (resolved path, device, inode, mode 0600, and SHA-256) remains
	// unmodified. Coordinate via descriptor-relative open, .roots.lock, and
	// pinned-fd Lstat re-verification immediately before unlink; preserve all
	// other profiles.
	receiptPath := filepath.Join(p.Runtime, "artifacts-profile.sha256")
	if rawReceipt, err := readOptional(receiptPath, 4096, h.Account.UID, 0600); err == nil && len(rawReceipt) > 0 {
		lines := strings.Split(strings.TrimSpace(string(rawReceipt)), "\n")
		if cfgDir, ok := resolveDirectory(filepath.Join(h.Account.Home, ".config", "aid")); ok {
			expectedPath := filepath.Join(cfgDir, "artifacts.json")
			if len(lines) == 4 && lines[0] == expectedPath && len(lines[1]) == 64 {
				wantDev, devErr := strconv.ParseUint(lines[2], 10, 64)
				wantIno, inoErr := strconv.ParseUint(lines[3], 10, 64)
				if devErr == nil && inoErr == nil {
					if d, err := openReleaseDirectory(cfgDir, nil); err == nil {
						func() {
							defer d.close()
							lockF, lerr := d.root.OpenFile(".roots.lock", os.O_RDWR|os.O_CREATE|stageOpenFlags(), 0600)
							if lerr != nil {
								return
							}
							defer lockF.Close()
							lockInfo, serr := lockF.Stat()
							if serr != nil || !lockInfo.Mode().IsRegular() || lockInfo.Mode().Perm()&0022 != 0 {
								return
							}
							if luid, known := owner(lockInfo); !known || luid != h.Account.UID {
								return
							}
							if err := flockExclusive(lockF); err != nil {
								return
							}
							defer flockUnlock(lockF)
							f, ferr := d.root.OpenFile("artifacts.json", os.O_RDONLY|stageOpenFlags(), 0)
							if ferr != nil {
								return
							}
							defer f.Close()
							info, serr := f.Stat()
							if serr != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 || info.Size() <= 0 || info.Size() > 64*1024 {
								o.log("Artifacts roots profile mode or size differs from installed file; left untouched")
								return
							}
							fuid, known := owner(info)
							dev, ino, idOK := fileDevIno(info)
							if !known || fuid != h.Account.UID || !idOK || dev != wantDev || ino != wantIno {
								o.log("Artifacts roots profile identity differs from installed file; left untouched")
								return
							}
							data, rerr := io.ReadAll(io.LimitReader(f, 64*1024+1))
							if rerr != nil || len(data) == 0 || len(data) > 64*1024 || sourceHash(data) != lines[1] {
								o.log("Artifacts roots profile differs from installed file; left untouched")
								return
							}
							// Keep f open to pin the inode and re-check the live directory entry
							// identity immediately before unlinking.
							atName, aerr := d.root.Lstat("artifacts.json")
							held, herr := f.Stat()
							if aerr != nil || herr != nil || !os.SameFile(held, atName) || !os.SameFile(info, held) ||
								atName.Mode() != info.Mode() || atName.Size() != info.Size() || !atName.ModTime().Equal(info.ModTime()) {
								o.log("Artifacts roots profile changed concurrently; left untouched")
								return
							}
							if remErr := d.root.Remove("artifacts.json"); remErr != nil && !errors.Is(remErr, os.ErrNotExist) {
								o.log("Artifacts roots profile could not be removed cleanly")
							} else {
								_ = d.file.Sync()
								_ = os.Remove(cfgDir) // only succeeds if empty
							}
						}()
					}
				}
			}
		}
	}
	// Re-check identity binding right before deleting each validated directory.
	for _, target := range []purgeTarget{plan.state, plan.runtime} {
		if !target.present {
			continue
		}
		if err := verifyBound(target); err != nil {
			return err
		}
		if err := os.RemoveAll(target.canonical); err != nil {
			return refusal("could not remove %s directory", target.label)
		}
	}
	return nil
}

// verifiedInstalledOperator verifies the active release through one anchored
// open and returns the exact verified bytes of bin/aid while the handle stays
// open, checking the manifest size and SHA-256 digest directly on those bytes.
func (o *Operator) verifiedInstalledOperator(ctx context.Context, active Spec) ([]byte, error) {
	if !privateDirectory(active.Release, o.Host.Account.UID) {
		return nil, refusal("release is not a private directory of this user")
	}
	input, closeInput, err := o.openPrivateReleaseInput(active.Release, nil)
	if err != nil {
		return nil, err
	}
	defer closeInput()
	if _, statErr := input.stat("manifest.json"); statErr == nil {
		m, err := o.verifyReleaseAccess(ctx, releaseAccess{stage: input, untrusted: true}, true, true)
		if err != nil {
			return nil, err
		}
		if m.Revision[:12] != active.Revision() {
			return nil, refusal("release manifest revision differs from its directory")
		}
		var want *ManifestFile
		for i := range m.Files {
			if m.Files[i].Path == "bin/aid" {
				want = &m.Files[i]
				break
			}
		}
		if want == nil {
			return nil, refusal("active release manifest omits bin/aid")
		}
		data, err := input.read("bin/aid", binaryLimit, o.Host.Account.UID)
		if err != nil || data == nil {
			return nil, refusal("active release operator binary is unavailable")
		}
		sum := sha256.Sum256(data)
		if int64(len(data)) != want.Size || hex.EncodeToString(sum[:]) != want.SHA256 || input.check(ctx) != nil {
			return nil, refusal("active release operator binary changed during verification")
		}
		return data, nil
	}
	if active.Version != 1 {
		return nil, refusal("v2 release manifest is missing")
	}
	if err := o.verifyInstalledRelease(ctx, active); err != nil {
		return nil, err
	}
	info, err := input.stat("bin/aid")
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0700 || info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		return nil, refusal("active release operator binary is unavailable")
	}
	data, err := input.read("bin/aid", binaryLimit, o.Host.Account.UID)
	if err != nil || data == nil || input.check(ctx) != nil {
		return nil, refusal("active release operator binary is unavailable")
	}
	return data, nil
}

// repairOperator checks whether RUNTIME/operator/aid (and its optional user
// CLI link when absent) matches the verified active release bytes and exact
// 0700 executable mode, promoting through the verified bytes when stale,
// non-executable or missing during a same-revision update.
func (o *Operator) repairOperator(ctx context.Context, active Spec) (bool, error) {
	expected, err := o.verifiedInstalledOperator(ctx, active)
	if err != nil {
		return false, err
	}
	return o.promoteOperatorBytes(expected, true)
}

// promoteOperator never moves the only current entry away. Failures after a
// rename report durability uncertainty. Operator retention is outside pruning.
func (o *Operator) promoteOperator(release string) error {
	source := filepath.Join(release, "bin", "aid")
	data, e := readOptional(source, binaryLimit, o.Host.Account.UID, 0700)
	if e != nil || data == nil {
		return refusal("jobs activated; trusted operator binary unavailable")
	}
	_, e = o.promoteOperatorBytes(data, false)
	return e
}

func (o *Operator) promoteOperatorBytes(data []byte, repairOnly bool) (bool, error) {
	directory := filepath.Join(o.Host.Paths.Runtime, "operator")
	if !exists(directory) {
		if os.Mkdir(directory, 0700) != nil {
			return false, refusal("jobs activated; operator directory could not be created")
		}
		if clearPrivateDirectoryACL(directory) != nil {
			return false, refusal("jobs activated; operator directory ACL cleanup failed")
		}
	}
	if !privateDirectory(directory, o.Host.Account.UID) {
		return false, refusal("jobs activated; operator directory is unsafe")
	}
	current := filepath.Join(directory, "aid")
	old, mode, e := readOptionalMode(current, binaryLimit, o.Host.Account.UID, 0700, 0600)
	if e != nil {
		return false, e
	}
	if mode == 0700 && bytes.Equal(old, data) {
		link := filepath.Join(o.Host.Account.Home, ".local", "bin", "aid")
		missing := !exists(link)
		if repairOnly && !missing {
			return false, nil
		}
		return missing, o.ensureOperatorLink()
	}
	// Only retain bytes from a trusted executable. Repair a non-executable
	// entry from the verified release without replacing the prior backup.
	if mode == 0700 {
		if e = o.atomic(current+".previous", old, 0700, "operator-previous-copy", "operator-previous-sync"); e != nil {
			return false, refusal("jobs activated; previous operator replacement failed: %v", e)
		}
	}
	if e = o.atomic(current, data, 0700, "operator-rename", "operator-sync"); e != nil {
		return false, refusal("jobs activated; operator replacement failed: %v", e)
	}
	return true, o.ensureOperatorLink()
}

type JobStatus struct {
	Job               Job            `json:"job"`
	DefinitionVersion int            `json:"definitionVersion,omitempty"`
	Definition        string         `json:"definition"`
	Revision          string         `json:"revision,omitempty"`
	Previous          string         `json:"previous"`
	Binary            string         `json:"binary"`
	Health            *Health        `json:"health,omitempty"`
	Control           *ControlStatus `json:"control,omitempty"`
	LogBytes          *int64         `json:"logBytes,omitempty"`
	PreviousLogBytes  *int64         `json:"previousLogBytes,omitempty"`
	RotatePending     bool           `json:"rotatePending"`
	PathIssues        []PathIssue    `json:"pathIssues,omitempty"`
}
type Status struct {
	Schema   string      `json:"schema"`
	Jobs     []JobStatus `json:"jobs"`
	Receipts *int        `json:"receipts"`
	Releases int         `json:"releases"`
}

func (o *Operator) status(ctx context.Context, asJSON bool) error {
	p := o.Host.Paths
	report := Status{Schema: "aid.service-status/1", Jobs: []JobStatus{}}
	for _, j := range jobs {
		item := JobStatus{Job: j, Definition: "absent", Previous: "none", Binary: "no answer"}
		var spec *Spec
		if exists(p.Definition(j)) {
			s, _, e := o.readDefinition(j, p.Definition(j))
			if e != nil {
				item.Definition = "invalid"
			} else {
				spec = &s
				item.Definition = "valid"
				item.DefinitionVersion = s.Version
				item.Revision = s.Revision()
				inspection := o.Host.InspectDeclaredPath(s.Env["PATH"], false)
				item.PathIssues = append(inspection.Issues, inspection.Skipped...)
				if o.verifyInstalledRelease(ctx, s) == nil && o.version(ctx, s.Binary(j), s.Revision()) == nil {
					item.Binary = "clean matching revision"
				}
			}
		}
		if exists(p.Previous(j)) {
			s, _, e := o.readDefinition(j, p.Previous(j))
			if e != nil {
				item.Previous = "unreadable"
			} else {
				item.Previous = s.Revision()
			}
		}
		if j == Dashboard {
			port := Port
			if spec != nil {
				port = spec.effectivePort()
			}
			item.Health = o.health(ctx, port)
		} else if spec != nil && o.verifyInstalledRelease(ctx, *spec) == nil {
			s := o.statusControl(ctx, spec.Binary(Control))
			item.Control = &s
		}
		if noLinks(filepath.Dir(p.Log(j))) {
			for _, suffix := range []string{"", ".previous"} {
				info, e := os.Lstat(p.Log(j) + suffix)
				if e == nil && info.Mode().IsRegular() {
					size := info.Size()
					if suffix == "" {
						item.LogBytes = &size
						item.RotatePending = size > LogLimit
					} else {
						item.PreviousLogBytes = &size
					}
				}
			}
		}
		report.Jobs = append(report.Jobs, item)
	}
	if n, e := o.countReceipts(); e == nil {
		report.Receipts = &n
	}
	if noLinks(p.Releases()) {
		entries, e := os.ReadDir(p.Releases())
		if e == nil {
			for _, entry := range entries {
				if entry.IsDir() && releaseName.MatchString(entry.Name()) {
					report.Releases++
				}
			}
		}
	}
	if asJSON {
		if json.NewEncoder(o.Out).Encode(report) != nil {
			return refusal("status could not be written")
		}
		return nil
	}
	for _, item := range report.Jobs {
		o.log("%s: definition %s, revision %s, previous %s, binary %s", item.Job, item.Definition, item.Revision, item.Previous, item.Binary)
		if item.DefinitionVersion == 4 {
			o.log("dashboard: launchd socket activation configured (definition v4). Status does not verify that the job is loaded.")
		}
		if len(item.PathIssues) > 0 {
			warnings := make([]string, len(item.PathIssues))
			for i, issue := range item.PathIssues {
				warnings[i] = issue.String()
			}
			o.log("%s: PATH warnings: %s; run aid service restart %s --path \"$PATH\"", item.Job, strings.Join(warnings, "; "), item.Job)
		}
		if item.Control != nil {
			o.log("control: %s (%s)", item.Control.Availability, item.Control.Reason)
		}
		if item.Health != nil {
			o.log("dashboard: /healthz revision %s", item.Health.Revision)
		} else if item.Job == Dashboard {
			o.log("dashboard: /healthz no answer")
		}
		if item.LogBytes != nil {
			o.log("%s: log %d bytes; rotation pending=%t", item.Job, *item.LogBytes, item.RotatePending)
		}
	}
	if report.Receipts != nil {
		o.log("control: %d run receipts", *report.Receipts)
	} else {
		o.log("control: receipt count unavailable")
	}
	o.log("Releases: %d", report.Releases)
	return nil
}
