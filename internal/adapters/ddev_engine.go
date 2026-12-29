package adapters

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jochenrieger/aid/internal/platform"
)

// EngineProduct is one recognised local engine product: where its API socket
// lives under the home directory (or verified per-user temp directory) and how
// the local listener process is verified. All fields are comparable so endpoint
// and identity values remain comparable.
type EngineProduct struct {
	Name            string
	Socket          string // relative to the home directory
	SocketGlobs     string // optional comma-separated additional relative glob patterns under home
	TempSocketGlobs string // optional comma-separated relative glob patterns under verified per-user temp dir
	BundleID        string // macOS application bundle CFBundleIdentifier, if app-hosted
	BinNames        string // optional comma-separated safe local executable basenames for CLI/VM runtimes
}

// ControlRecognisedProducts is the strict bundle-verified product allowlist
// used by DDEV control admission (plan 025). Expanding read-only observation
// runtimes never widens DDEV control authority.
var ControlRecognisedProducts = []EngineProduct{
	{Name: "orbstack", Socket: ".orbstack/run/docker.sock", BundleID: "dev.kdrag0n.MacVirt"},
}

// RecognisedProducts lists mainstream macOS local container engines checked in
// deterministic auto-detection order for read-only observation. Generic
// forwarders such as ssh are never trusted as local VM proof.
var RecognisedProducts = []EngineProduct{
	{Name: "orbstack", Socket: ".orbstack/run/docker.sock", BundleID: "dev.kdrag0n.MacVirt"},
	{Name: "docker-desktop", Socket: ".docker/run/docker.sock", BundleID: "com.docker.docker"},
	{Name: "colima", Socket: ".colima/default/docker.sock", SocketGlobs: ".colima/*/docker.sock", BinNames: "limactl,colima"},
	{Name: "lima", Socket: ".lima/docker/sock/docker.sock", SocketGlobs: ".lima/*/sock/docker.sock", BinNames: "limactl"},
	{Name: "podman", Socket: ".local/share/containers/podman/machine/podman.sock", SocketGlobs: ".local/share/containers/podman/machine/*/podman.sock,.local/share/containers/podman/machine/podman-machine-default-api.sock", TempSocketGlobs: "podman/podman-machine-default-api.sock,podman/podman-machine-*-api.sock", BinNames: "gvproxy,podman"},
}

// EngineRuntimeNames is the closed set of valid runtime preference values.
var EngineRuntimeNames = []string{"auto", "orbstack", "docker-desktop", "colima", "lima", "podman"}

const (
	// EngineAPIVersion is the preferred Docker Engine API version when supported.
	EngineAPIVersion = "1.54"
	// MinEngineAPIVersion is the minimum supported Docker Engine API floor
	// (Docker 20.10+, covering Docker Desktop, OrbStack, Colima, Lima and Podman).
	MinEngineAPIVersion = "1.41"
	versionPath         = "/version"
	// DDEV's list remains restricted to its platform label.
	containersQuery    = "/containers/json?all=true&filters=%7B%22label%22%3A%5B%22com.ddev.platform%3Dddev%22%5D%7D"
	containersPath     = "/v" + EngineAPIVersion + containersQuery
	allContainersQuery = "/containers/json?all=true"
	allContainersPath  = "/v" + EngineAPIVersion + allContainersQuery

	maxDockerConfig   = 1 << 20
	maxContextMeta    = 64 << 10
	maxBundleInfo     = 64 << 10
	maxVersionBody    = 64 << 10
	maxEngineResponse = 4 << 20
	// One connection carries at most the two answers with their headers.
	maxConnectionBytes = maxVersionBody + maxEngineResponse + 256<<10
	maxLinkHops        = 8
)

// Engine scopes. Unavailable means the endpoint is local as far as it was
// checked but gave no answer; out of scope means it is not a verified local
// engine and gets no request.
const (
	EngineLocal       = "local"
	EngineUnavailable = "unavailable"
	EngineOutOfScope  = "out-of-scope"
)

// EngineConfig carries the injection points of the engine transport.
type EngineConfig struct {
	Home     string
	Getenv   func(string) string
	UID      int
	Peers    platform.PeerInspector
	Products []EngineProduct
	// DefaultSocket replaces /var/run/docker.sock in tests.
	DefaultSocket string
	// TempDir overrides the per-user temporary directory (used for Podman's
	// macOS machine socket under $TMPDIR/podman/) in tests.
	TempDir string
	// RuntimePreference optionally returns "auto" or a recognised product name
	// chosen in Services settings.
	RuntimePreference func() string
	// StrictControl disables automatic runtime discovery, settings runtime
	// overrides, and relaxed API version negotiation so DDEV control admission
	// keeps its exact pre-Slice-3 policy (OrbStack + explicit/default endpoint +
	// exact EngineAPIVersion 1.54).
	StrictControl bool
}

// Engine selects the local container engine endpoint, verifies that a
// recognised local product serves it, and sends only the fixed allowlisted GETs.
// It is the transport shared by the product source and the verification
// reference; neither decodes the other's results. One Engine serves one caller
// at a time.
type Engine struct {
	config EngineConfig
	// refused remembers an endpoint whose listener was judged out of scope, so
	// it is not connected to again until the selection rule, the resolved
	// path or the socket's file identity changes.
	refused     *refusal
	refusedCode string
	// compatible remembers the endpoint identity and negotiated API version.
	compatible        *identity
	compatibleVersion string
}

func NewEngine(c EngineConfig) *Engine {
	if c.Getenv == nil {
		c.Getenv = os.Getenv
	}
	if c.Products == nil {
		c.Products = RecognisedProducts
	}
	if c.DefaultSocket == "" {
		c.DefaultSocket = "/var/run/docker.sock"
	}
	return &Engine{config: c}
}

type endpoint struct {
	rule, context, path string
	device, inode       uint64
	product             EngineProduct
}

// refusal is the part of an endpoint that decides whether a refused listener
// is asked again. The context name is not part of it.
type refusal struct {
	rule, path    string
	device, inode uint64
}

func (e endpoint) refusal() refusal {
	return refusal{rule: e.rule, path: e.path, device: e.device, inode: e.inode}
}

type identity struct {
	endpoint
	owner
}

// owner is the process that stands for a running engine; see listener.
type owner struct {
	pid   int
	start int64 // nanoseconds since the epoch
}

// EnginePlan is the outcome of the checks that open no connection.
type EnginePlan struct {
	Scope string
	Code  string
	// Rule is the selection category, never the selected value.
	Rule     string
	endpoint endpoint
}

// EngineResult is the outcome of one cycle's engine read.
type EngineResult struct {
	Scope      string
	Code       string
	Rule       string
	Containers []byte // response body of the list request when Scope is local
	// verifiedIdentity is a private receipt for the most recent locality-verified
	// connection, including when its HTTP/API/list read fails. Sources may derive
	// an opaque namespace from it; the endpoint and listener details must never
	// enter snapshots or diagnostics. An unverified connection supplies no receipt.
	verifiedIdentity *identity
}

// Selection rules of docker/cli v29.7.2 resolveContextName, plus settings/auto-detection.
const (
	ruleSettingsRuntime = "settings-runtime"
	ruleHostVariable    = "docker-host-variable"
	ruleContextVariable = "docker-context-variable"
	ruleConfigured      = "configured-context"
	ruleDefault         = "default-endpoint"
	ruleAutoDetected    = "auto-detected"
)

func (e *Engine) resolvedHome() string {
	home := e.config.Home
	if home == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(home); err == nil {
		return resolved
	}
	return home
}

func (e *Engine) resolvedTempDir() string {
	dir := e.config.TempDir
	if dir == "" {
		dir = os.TempDir()
	}
	if dir == "" {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return ""
	}
	info, err := os.Lstat(resolved)
	if err != nil || !info.IsDir() {
		return ""
	}
	// Accept only a private user-owned temp directory (such as macOS
	// /var/folders/.../T), never a world-writable shared directory like /tmp.
	stat, ok := socketStat(info)
	if !ok || stat.uid != e.config.UID || info.Mode().Perm()&0o022 != 0 {
		return ""
	}
	return resolved
}

// validCandidateSocket reports whether candidatePath resolves to an owned Unix
// socket that belongs specifically to product.
func (e *Engine) validCandidateSocket(home, tempDir, candidatePath string, product EngineProduct) bool {
	final, missing, ok := resolve(candidatePath)
	if !ok || missing {
		return false
	}
	if !matchesProductSocket(home, tempDir, final, product) {
		return false
	}
	info, err := os.Lstat(final)
	if err != nil || info.Mode()&os.ModeSocket == 0 {
		return false
	}
	stat, isStat := socketStat(info)
	return isStat && stat.uid == e.config.UID
}

// productSocketCandidate finds a valid, user-owned Unix socket path belonging
// to product under home or the verified per-user temp directory, falling back
// to its primary relative socket path when none exists.
func (e *Engine) productSocketCandidate(home, tempDir string, p EngineProduct) (string, bool) {
	if home == "" {
		return "", false
	}
	primary := filepath.Join(home, p.Socket)
	if e.validCandidateSocket(home, tempDir, primary, p) {
		return primary, true
	}
	if p.SocketGlobs != "" {
		for _, pattern := range strings.Split(p.SocketGlobs, ",") {
			if pattern == "" {
				continue
			}
			matches, err := filepath.Glob(filepath.Join(home, pattern))
			if err != nil {
				continue
			}
			for _, m := range matches {
				if e.validCandidateSocket(home, tempDir, m, p) {
					return m, true
				}
			}
		}
	}
	if tempDir != "" && p.TempSocketGlobs != "" {
		for _, pattern := range strings.Split(p.TempSocketGlobs, ",") {
			if pattern == "" {
				continue
			}
			matches, err := filepath.Glob(filepath.Join(tempDir, pattern))
			if err != nil {
				continue
			}
			for _, m := range matches {
				if e.validCandidateSocket(home, tempDir, m, p) {
					return m, true
				}
			}
		}
	}
	return primary, false
}

func matchesGlobUnderBase(base, final, globs string) bool {
	if base == "" || final == "" || globs == "" {
		return false
	}
	rel, err := filepath.Rel(base, final)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return false
	}
	rel = filepath.ToSlash(rel)
	for _, pattern := range strings.Split(globs, ",") {
		if pattern == "" {
			continue
		}
		if matched, err := filepath.Match(pattern, rel); err == nil && matched {
			return true
		}
	}
	return false
}

func matchesProductSocket(home, tempDir, final string, candidate EngineProduct) bool {
	if final == "" {
		return false
	}
	if home != "" {
		if final == filepath.Join(home, candidate.Socket) {
			return true
		}
		if matchesGlobUnderBase(home, final, candidate.SocketGlobs) {
			return true
		}
	}
	if tempDir != "" && matchesGlobUnderBase(tempDir, final, candidate.TempSocketGlobs) {
		return true
	}
	return false
}

// contextDirectory names a context's metadata directory as docker/cli does.
func contextDirectory(name string) string {
	digest := sha256.Sum256([]byte(name))
	return hex.EncodeToString(digest[:])
}

// selectEndpoint returns the rule, the context name and the endpoint string,
// or the code engine-selection-unreadable.
func (e *Engine) selectEndpoint() (rule, name, host, code string) {
	if !e.config.StrictControl && e.config.RuntimePreference != nil {
		pref := strings.TrimSpace(e.config.RuntimePreference())
		if pref != "" && pref != "auto" {
			home := e.resolvedHome()
			tempDir := e.resolvedTempDir()
			for _, candidate := range e.config.Products {
				if candidate.Name == pref {
					sock, _ := e.productSocketCandidate(home, tempDir, candidate)
					if sock == "" {
						return "", "", "", "engine-selection-unreadable"
					}
					return ruleSettingsRuntime, pref, "unix://" + sock, ""
				}
			}
		}
	}
	defaultEndpoint := "unix://" + e.config.DefaultSocket
	if raw := e.config.Getenv("DOCKER_HOST"); raw != "" {
		return ruleHostVariable, "default", strings.TrimSpace(raw), ""
	}
	rule, name = ruleContextVariable, e.config.Getenv("DOCKER_CONTEXT")
	directory := e.config.Getenv("DOCKER_CONFIG")
	if directory == "" {
		directory = filepath.Join(e.config.Home, ".docker")
	}
	if name == "" {
		rule = ruleConfigured
		data, problem := ReadBounded(filepath.Join(directory, "config.json"), maxDockerConfig)
		switch problem {
		case "":
			var file struct {
				CurrentContext string `json:"currentContext"`
			}
			if json.Unmarshal(data, &file) != nil {
				return "", "", "", "engine-selection-unreadable"
			}
			name = file.CurrentContext
		case "missing":
		default:
			return "", "", "", "engine-selection-unreadable"
		}
	}
	if name == "" {
		// In observation mode, if the implicit default socket is absent or not
		// a valid recognised local socket (e.g. a stray file or dangling link),
		// auto-probe recognised local runtime sockets in deterministic order.
		// StrictControl preserves the original default-endpoint-only policy.
		if !e.config.StrictControl {
			home := e.resolvedHome()
			tempDir := e.resolvedTempDir()
			defaultValid := false
			for _, candidate := range e.config.Products {
				if e.validCandidateSocket(home, tempDir, e.config.DefaultSocket, candidate) {
					defaultValid = true
					break
				}
			}
			if !defaultValid {
				for _, candidate := range e.config.Products {
					if sock, exists := e.productSocketCandidate(home, tempDir, candidate); exists {
						return ruleAutoDetected, candidate.Name, "unix://" + sock, ""
					}
				}
			}
		}
		return ruleDefault, "default", defaultEndpoint, ""
	}
	if name == "default" {
		return rule, name, defaultEndpoint, ""
	}
	data, problem := ReadBounded(filepath.Join(directory, "contexts", "meta", contextDirectory(name), "meta.json"), maxContextMeta)
	var meta struct {
		Endpoints map[string]struct {
			Host string `json:"Host"`
		} `json:"Endpoints"`
	}
	if problem != "" || json.Unmarshal(data, &meta) != nil || meta.Endpoints["docker"].Host == "" {
		return "", "", "", "engine-selection-unreadable"
	}
	return rule, name, meta.Endpoints["docker"].Host, ""
}

// socketPath accepts only unix:// with an absolute path and nothing else.
func socketPath(host string) (string, bool) {
	if !strings.HasPrefix(host, "unix://") {
		return "", false
	}
	u, err := url.Parse(host)
	if err != nil || u.Scheme != "unix" || u.Host != "" || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return "", false
	}
	if !filepath.IsAbs(u.Path) || strings.ContainsRune(u.Path, 0) || u.Path != strings.TrimPrefix(host, "unix://") {
		return "", false
	}
	return filepath.Clean(u.Path), true
}

// resolve follows symbolic links of the last path element and resolves the
// directories above it. A missing target is returned with missing set, so its
// location can still be compared.
func resolve(path string) (final string, missing, ok bool) {
	for hop := 0; hop <= maxLinkHops; hop++ {
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			if parent, e := filepath.EvalSymlinks(filepath.Dir(path)); e == nil {
				path = filepath.Join(parent, filepath.Base(path))
			}
			return path, true, true
		}
		if err != nil {
			return "", false, false
		}
		if info.Mode()&os.ModeSymlink == 0 {
			resolved, err := filepath.EvalSymlinks(path)
			return resolved, false, err == nil
		}
		target, err := os.Readlink(path)
		if err != nil {
			return "", false, false
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}
		path = filepath.Clean(target)
	}
	return "", false, false
}

// Plan runs selection and the file checks. It opens no connection.
func (e *Engine) Plan() EnginePlan {
	rule, name, host, code := e.selectEndpoint()
	if code != "" {
		return EnginePlan{Scope: EngineUnavailable, Code: code}
	}
	plan := EnginePlan{Rule: rule}
	path, ok := socketPath(host)
	if !ok {
		plan.Scope, plan.Code = EngineOutOfScope, "engine-endpoint-not-local-socket"
		return plan
	}
	final, missing, ok := resolve(path)
	if !ok {
		plan.Scope, plan.Code = EngineOutOfScope, "engine-socket-unrecognised"
		return plan
	}
	home := e.resolvedHome()
	tempDir := e.resolvedTempDir()
	var product *EngineProduct
	for i, candidate := range e.config.Products {
		// An explicit runtime choice stays bound to that exact product so a
		// symlink cannot silently redirect it to a different runtime.
		if rule == ruleSettingsRuntime && candidate.Name != name {
			continue
		}
		if matchesProductSocket(home, tempDir, final, candidate) {
			product = &e.config.Products[i]
			break
		}
	}
	if product == nil {
		plan.Scope, plan.Code = EngineOutOfScope, "engine-socket-unrecognised"
		return plan
	}
	// Preserve recognised selection facts even when its socket is absent.
	// These are private scope facts, not proof of a verified listener.
	plan.endpoint = endpoint{rule: rule, context: name, path: final, product: *product}
	if missing {
		plan.Scope, plan.Code = EngineUnavailable, "engine-socket-missing"
		return plan
	}
	info, err := os.Lstat(final)
	if errors.Is(err, os.ErrNotExist) {
		plan.Scope, plan.Code = EngineUnavailable, "engine-socket-missing"
		return plan
	}
	stat, isStat := socketStat(info)
	if err != nil || info.Mode()&os.ModeSocket == 0 || !isStat || stat.uid != e.config.UID {
		plan.Scope, plan.Code = EngineOutOfScope, "engine-socket-not-owned"
		return plan
	}
	plan.Scope = EngineLocal
	plan.endpoint.device, plan.endpoint.inode = stat.device, stat.inode
	return plan
}

type socketFacts struct {
	uid           int
	device, inode uint64
}

// connection is one verified connection to the engine.
type connection struct {
	conn   *net.UnixConn
	reader *bufio.Reader
	who    identity
	stop   func() bool
}

// close ends the connection and its cancellation watch.
func (c *connection) close() {
	c.stop()
	c.conn.Close()
}

// connect performs steps 3 to 5 for one connection: it confirms that the
// socket is still the planned one, opens a connection and, before anything is
// written, establishes that a process of the recognised product listens.
func (e *Engine) connect(ctx context.Context, target endpoint) (*connection, string, string) {
	if e.refused != nil && *e.refused == target.refusal() {
		return nil, EngineOutOfScope, e.refusedCode
	}
	if e.config.Peers == nil {
		return nil, EngineOutOfScope, "engine-listener-unverified"
	}
	// The socket may have been replaced since the plan was made.
	info, err := os.Lstat(target.path)
	stat, isStat := socketStat(info)
	if err != nil || info.Mode()&os.ModeSocket == 0 || !isStat || stat.uid != e.config.UID || stat.device != target.device || stat.inode != target.inode {
		return nil, EngineUnavailable, "engine-socket-changed"
	}
	var dialer net.Dialer
	raw, err := dialer.DialContext(ctx, "unix", target.path)
	if err != nil {
		if ctx.Err() != nil {
			return nil, EngineUnavailable, "engine-deadline"
		}
		return nil, EngineUnavailable, "engine-not-listening"
	}
	conn := raw.(*net.UnixConn)
	refuse := func(code string) (*connection, string, string) {
		conn.Close()
		key := target.refusal()
		e.refused, e.refusedCode = &key, code
		return nil, EngineOutOfScope, code
	}
	changed := func() (*connection, string, string) {
		conn.Close()
		return nil, EngineUnavailable, "engine-listener-changed"
	}
	pid, outcome := e.config.Peers.PeerPID(conn)
	if outcome != platform.Found || pid <= 0 {
		return refuse("engine-listener-unverified")
	}
	served, code := e.listener(pid, target.product)
	again, outcome := e.config.Peers.PeerPID(conn)
	if code == "engine-listener-changed" || outcome != platform.Found || (code != "" && again != pid) {
		return changed()
	}
	if code != "" {
		return refuse(code)
	}
	// The connection must still name an examined process. An engine may hand
	// it to another of its own processes meanwhile, so that one is examined
	// too and must have the same owner.
	for tries := 0; again != pid; tries++ {
		if tries == 2 {
			return changed()
		}
		pid = again
		next, code := e.listener(pid, target.product)
		again, outcome = e.config.Peers.PeerPID(conn)
		if code != "" || next != served || outcome != platform.Found {
			return changed()
		}
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(4 * time.Second)
	}
	conn.SetDeadline(deadline)
	// Cancellation interrupts a blocked read or write at once.
	stop := context.AfterFunc(ctx, func() { conn.SetDeadline(time.Now()) })
	// Headers and bodies together are bounded per connection.
	reader := bufio.NewReader(io.LimitReader(conn, maxConnectionBytes))
	return &connection{conn: conn, reader: reader, stop: stop, who: identity{endpoint: target, owner: served}}, EngineLocal, ""
}

// listener examines the process behind a connection and returns its owner: the
// topmost ancestor of the same user inside the same verified application
// bundle, or the process itself. OrbStack's main helper accepts a connection and its network
// helper takes it over, so the peer alone does not identify a running engine.
// The code is engine-listener-unrecognised for a process that is not the
// product and engine-listener-changed when no stable answer was possible.
func (e *Engine) listener(pid int, product EngineProduct) (owner, string) {
	const unrecognised, changed = "engine-listener-unrecognised", "engine-listener-changed"
	before, outcome := e.config.Peers.Identity(pid)
	if outcome == platform.Gone {
		return owner{}, changed
	}
	if outcome != platform.Found || before.Start.IsZero() || before.UID != int64(e.config.UID) {
		return owner{}, unrecognised
	}
	executable, outcome := e.config.Peers.Executable(pid)
	if outcome == platform.Gone {
		return owner{}, changed
	}
	if outcome != platform.Found {
		return owner{}, unrecognised
	}
	after, outcome := e.config.Peers.Identity(pid)
	if outcome == platform.Gone || (outcome == platform.Found && (!after.Start.Equal(before.Start) || after.PPID != before.PPID)) {
		return owner{}, changed
	}
	if outcome != platform.Found || after.UID != before.UID || !servedBy(string(executable), product, e.resolvedHome()) {
		return owner{}, unrecognised
	}
	top := after
	// Only a verified bundle vouches for the processes above the listener. A
	// runtime recognised by its binary name stands for itself.
	if bundle := outerBundle(string(executable)); product.BundleID != "" && withinBundle(string(executable), product.BundleID) {
		for hops := 0; top.PPID > 1; hops++ {
			parent, outcome := e.config.Peers.Identity(top.PPID)
			path, pathOutcome := e.config.Peers.Executable(top.PPID)
			// A child that still names this parent proves that the parent
			// lived during both reads, so its PID was not reused.
			child, childOutcome := e.config.Peers.Identity(pid)
			if hops == maxLinkHops || outcome != platform.Found || parent.Start.IsZero() || childOutcome != platform.Found || !child.Start.Equal(top.Start) || child.PPID != top.PPID {
				return owner{}, changed
			}
			if parent.UID != top.UID {
				break
			}
			if pathOutcome != platform.Found {
				return owner{}, changed
			}
			if outerBundle(string(path)) != bundle {
				break
			}
			pid, top = top.PPID, parent
		}
	}
	return owner{pid: pid, start: top.Start.UnixNano()}, ""
}

// servedBy reports whether the executable matches either the product's
// application bundle identifier or one of its recognised local CLI/VM binary
// names under standard local binary prefixes.
func servedBy(executable string, product EngineProduct, home string) bool {
	if product.BundleID != "" && withinBundle(executable, product.BundleID) {
		return true
	}
	if product.BinNames == "" || !filepath.IsAbs(executable) || filepath.Clean(executable) != executable {
		return false
	}
	allowedPrefixes := []string{"/opt/homebrew/", "/usr/local/", "/usr/bin/", "/bin/"}
	if home != "" {
		allowedPrefixes = append(allowedPrefixes, filepath.Join(home, ".local")+string(filepath.Separator))
	}
	inPrefix := false
	for _, prefix := range allowedPrefixes {
		if strings.HasPrefix(executable, prefix) {
			inPrefix = true
			break
		}
	}
	if !inPrefix {
		return false
	}
	base := filepath.Base(executable)
	for _, want := range strings.Split(product.BinNames, ",") {
		if want != "" && base == want {
			return true
		}
	}
	return false
}

// outerBundle returns the outermost application bundle on the path of an
// executable that lies under its Contents/, or "".
func outerBundle(executable string) string {
	end := strings.Index(executable, ".app"+string(filepath.Separator))
	if !filepath.IsAbs(executable) || end < 0 {
		return ""
	}
	bundle := executable[:end+len(".app")]
	if !strings.HasPrefix(executable, filepath.Join(bundle, "Contents")+string(filepath.Separator)) {
		return ""
	}
	return bundle
}

// withinBundle reports whether the Info.plist of the executable's outermost
// application bundle gives exactly this CFBundleIdentifier.
func withinBundle(executable, identifier string) bool {
	bundle := outerBundle(executable)
	if bundle == "" || identifier == "" {
		return false
	}
	info, problem := ReadBounded(filepath.Join(bundle, "Contents", "Info.plist"), maxBundleInfo)
	if problem != "" {
		return false
	}
	found, ok := bundleIdentifier(info)
	return ok && found == identifier
}

type engineRequest uint8

const (
	versionRequest engineRequest = iota
	ddevContainersRequest
	allContainersRequest
)

// get sends one fixed GET on the verified connection and returns the body of a
// 200 answer within the limit. keep reports whether the connection can serve
// another request.
func (c *connection) get(ctx context.Context, operation engineRequest, apiVer string) (body []byte, keep bool, code string) {
	if apiVer == "" {
		apiVer = EngineAPIVersion
	}
	var path string
	var limit int64
	switch operation {
	case versionRequest:
		path, limit = versionPath, maxVersionBody
	case ddevContainersRequest:
		path, limit = "/v"+apiVer+containersQuery, maxEngineResponse
	case allContainersRequest:
		path, limit = "/v"+apiVer+allContainersQuery, maxEngineResponse
	default:
		return nil, false, "engine-request-invalid"
	}
	// The connection carries the context's deadline, so a timeout on it is
	// the deadline even when the context has not expired yet.
	fail := func(code string, err error) ([]byte, bool, string) {
		var timeout net.Error
		if ctx.Err() != nil || (errors.As(err, &timeout) && timeout.Timeout()) {
			code = "engine-deadline"
		}
		return nil, false, code
	}
	request := "GET " + path + " HTTP/1.1\r\nHost: localhost\r\nUser-Agent: ai-dashboard\r\nAccept: application/json\r\n\r\n"
	if _, err := io.WriteString(c.conn, request); err != nil {
		return fail("engine-request-failed", err)
	}
	response, err := http.ReadResponse(c.reader, &http.Request{Method: http.MethodGet})
	if err != nil {
		return fail("engine-response-invalid", err)
	}
	defer response.Body.Close()
	// No redirect is followed and no other status is interpreted.
	if response.StatusCode != http.StatusOK {
		return fail("engine-http-error", nil)
	}
	body, err = io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return fail("engine-response-invalid", err)
	}
	if int64(len(body)) > limit {
		return fail("engine-response-limit", nil)
	}
	return body, !response.Close, ""
}

// negotiateAPIVersion checks that the engine meets MinEngineAPIVersion and
// selects a canonical major.minor API version string supported by the engine.
// When EngineAPIVersion falls within the engine's supported range it is chosen
// verbatim; otherwise the highest compatible version at or above the floor is
// selected.
func negotiateAPIVersion(body []byte) (string, bool) {
	var answer struct {
		APIVersion    string `json:"ApiVersion"`
		MinAPIVersion string `json:"MinAPIVersion"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return "", false
	}
	floor, okFloor := apiVersion(MinEngineAPIVersion)
	preferred, okPref := apiVersion(EngineAPIVersion)
	highest, okHigh := apiVersion(answer.APIVersion)
	if !okFloor || !okPref || !okHigh || highest < floor {
		return "", false
	}
	lowest := floor
	if answer.MinAPIVersion != "" {
		var okLow bool
		lowest, okLow = apiVersion(answer.MinAPIVersion)
		if !okLow || lowest > highest {
			return "", false
		}
	}
	if lowest <= preferred && preferred <= highest {
		return EngineAPIVersion, true
	}
	if highest < preferred {
		return canonicalAPIVersion(highest), true
	}
	return canonicalAPIVersion(lowest), true
}

// compatibleVersion reports whether the /version answer explicitly supports
// the exact reviewed EngineAPIVersion (1.54), used by StrictControl.
func compatibleVersion(body []byte) bool {
	var answer struct {
		APIVersion    string `json:"ApiVersion"`
		MinAPIVersion string `json:"MinAPIVersion"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return false
	}
	want, okWant := apiVersion(EngineAPIVersion)
	highest, okHigh := apiVersion(answer.APIVersion)
	if !okWant || !okHigh {
		return false
	}
	lowest := highest
	if answer.MinAPIVersion != "" {
		var okLow bool
		lowest, okLow = apiVersion(answer.MinAPIVersion)
		if !okLow || lowest > highest {
			return false
		}
	}
	return lowest <= want && want <= highest
}

// supports reports whether the /version answer meets the minimum Docker API floor.
func supports(body []byte) bool {
	_, ok := negotiateAPIVersion(body)
	return ok
}

func canonicalAPIVersion(v int) string {
	return strconv.Itoa(v/1000) + "." + strconv.Itoa(v%1000)
}

func apiVersion(value string) (int, bool) {
	major, minor, found := strings.Cut(value, ".")
	a, e1 := strconv.Atoi(major)
	b, e2 := strconv.Atoi(minor)
	if !found || e1 != nil || e2 != nil || a < 1 || a > 999 || b < 0 || b > 999 || strconv.Itoa(a) != major || strconv.Itoa(b) != minor {
		return 0, false
	}
	return a*1000 + b, true
}

// Fetch performs steps 4 to 6 for the DDEV-filtered list.
func (e *Engine) Fetch(ctx context.Context, plan EnginePlan) EngineResult {
	return e.fetch(ctx, plan, ddevContainersRequest)
}

// FetchContainers reads the separately approved unfiltered container list.
// Like Fetch, it verifies locality and API compatibility before requesting the
// bounded raw body. It neither decodes the inventory nor schedules collection.
func (e *Engine) FetchContainers(ctx context.Context, plan EnginePlan) EngineResult {
	return e.fetch(ctx, plan, allContainersRequest)
}

func (e *Engine) fetch(ctx context.Context, plan EnginePlan, operation engineRequest) EngineResult {
	result := EngineResult{Scope: plan.Scope, Code: plan.Code, Rule: plan.Rule}
	if plan.Scope != EngineLocal {
		return result
	}
	if operation != ddevContainersRequest && operation != allContainersRequest {
		result.Scope, result.Code = EngineUnavailable, "engine-request-invalid"
		return result
	}
	if e.refused != nil && *e.refused != plan.endpoint.refusal() {
		e.refused, e.refusedCode = nil, ""
	}
	fail := func(scope, code string) EngineResult {
		result.Scope, result.Code = scope, code
		return result
	}
	// No time left: nothing is connected to.
	if ctx.Err() != nil {
		return fail(EngineUnavailable, "engine-deadline")
	}
	link, scope, code := e.connect(ctx, plan.endpoint)
	if link == nil {
		return fail(scope, code)
	}
	receipt := link.who
	result.verifiedIdentity = &receipt
	if e.compatible == nil || *e.compatible != link.who {
		e.compatible = nil
		e.compatibleVersion = ""
		body, keep, code := link.get(ctx, versionRequest, "")
		if code != "" {
			link.close()
			return fail(EngineUnavailable, code)
		}
		var negotiated string
		var ok bool
		if e.config.StrictControl {
			if compatibleVersion(body) {
				negotiated, ok = EngineAPIVersion, true
			}
		} else {
			negotiated, ok = negotiateAPIVersion(body)
		}
		if !ok {
			link.close()
			return fail(EngineUnavailable, "engine-api-unsupported")
		}
		who := link.who
		if !keep {
			// A new connection repeats the socket and listener checks.
			link.close()
			link, scope, code = e.connect(ctx, plan.endpoint)
			if link == nil {
				return fail(scope, code)
			}
			receipt = link.who
			if link.who != who {
				link.close()
				return fail(EngineUnavailable, "engine-listener-changed")
			}
		}
		e.compatible = &who
		e.compatibleVersion = negotiated
	}
	defer link.close()
	body, _, code := link.get(ctx, operation, e.compatibleVersion)
	if code != "" {
		return fail(EngineUnavailable, code)
	}
	result.Containers = body
	return result
}

// ReadBounded reads a regular file up to limit bytes. The problem is "" on
// success, else "missing", "denied", "limit" or "invalid". It never blocks on
// a pipe or device and executes nothing.
func ReadBounded(path string, limit int64) ([]byte, string) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, "missing"
	case errors.Is(err, os.ErrPermission):
		return nil, "denied"
	case err != nil:
		return nil, "invalid"
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, "invalid"
	}
	if info.Size() > limit {
		return nil, "limit"
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, "invalid"
	}
	if int64(len(data)) > limit {
		return nil, "limit"
	}
	return data, ""
}
