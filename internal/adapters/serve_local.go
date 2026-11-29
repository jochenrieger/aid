package adapters

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/platform"
)

// LocalServeConfig configures reading the Serve configuration from Tailscale's
// local API (Mac App Store, standalone macOS, or Homebrew/system tailscaled
// Unix socket) instead of spawning the tailscale CLI on every poll.
type LocalServeConfig struct {
	UID      int
	Services platform.ServiceInspector
	// Peers verifies the connected daemon UID, PID, start time, and executable
	// on local tailscaled Unix sockets before sending GET /localapi/v0/serve-config.
	Peers platform.PeerInspector
	// Budget bounds one read, so that the command can still run within the
	// source's deadline when the local API does not answer. Default 1 s.
	Budget time.Duration
	// Product replaces the recognised macOS application in tests (and disables
	// default Unix socket probing unless UnixSockets is also provided).
	Product *LocalAPIProduct
	// Products overrides the list of macOS application variants to inspect.
	Products []LocalAPIProduct
	// UnixSockets overrides the local tailscaled Unix sockets to probe.
	UnixSockets []string
	// ProbeUnixSockets enables probing default Homebrew/system tailscaled sockets
	// even when Services is nil.
	ProbeUnixSockets bool
}

// LocalAPIProduct describes where a Tailscale variant exposes its local API.
type LocalAPIProduct struct {
	Process  string // kernel name of the process that serves the local API
	BundleID string // identifier of the application bundle that contains it
	Marker   string // path fragment before "<port>-<token>" of the open file
}

var (
	appStoreTailscale    = LocalAPIProduct{Process: "IPNExtension", BundleID: "io.tailscale.ipn.macos", Marker: ".tailscale.ipn.macos/sameuserproof-"}
	defaultTailscaleApps = []LocalAPIProduct{appStoreTailscale}
	// Standard macOS tailscaled Unix sockets: Homebrew/daemon default
	// (/var/run/tailscaled.socket) plus common .sock and Homebrew prefix paths.
	defaultTailscaleSocks = []string{
		"/var/run/tailscaled.socket",
		"/var/run/tailscaled.sock",
		"/opt/homebrew/var/run/tailscaled.socket",
		"/opt/homebrew/var/run/tailscaled.sock",
		"/usr/local/var/run/tailscaled.socket",
		"/usr/local/var/run/tailscaled.sock",
	}
)

const (
	// The only request. The host name is the one the local API requires.
	localServeRequest = "GET /localapi/v0/serve-config HTTP/1.1\r\nHost: local-tailscaled.sock\r\nAccept: application/json\r\nConnection: close\r\n"
	maxTokenLength    = 128
	maxLocalHeaders   = 64 << 10
)

// Outcomes of a local read besides success.
const (
	// localAbsent: no recognised Tailscale application serves a local API
	// here. The command is used and nothing is wrong.
	localAbsent = "local-api-not-present"
)

type localEndpoint struct {
	pid     int
	start   int64
	port    int
	token   string
	process string
}

type localServe struct {
	config      LocalServeConfig
	products    []LocalAPIProduct
	unixSockets []string
	mu          sync.Mutex
	cached      *localEndpoint
}

func (l *localServe) clearCached(expected *localEndpoint) {
	l.mu.Lock()
	if l.cached == expected {
		l.cached = nil
	}
	l.mu.Unlock()
}

func newLocalServe(c LocalServeConfig) *localServe {
	if c.Services == nil && len(c.UnixSockets) == 0 && !c.ProbeUnixSockets {
		return nil
	}
	if c.Budget <= 0 {
		c.Budget = time.Second
	}
	var products []LocalAPIProduct
	var unixSockets []string
	switch {
	case c.Product != nil:
		products = []LocalAPIProduct{*c.Product}
		unixSockets = append([]string(nil), c.UnixSockets...)
	case len(c.Products) > 0:
		products = append([]LocalAPIProduct(nil), c.Products...)
		unixSockets = append([]string(nil), c.UnixSockets...)
	default:
		products = append([]LocalAPIProduct(nil), defaultTailscaleApps...)
		if c.UnixSockets != nil {
			unixSockets = append([]string(nil), c.UnixSockets...)
		} else {
			unixSockets = append([]string(nil), defaultTailscaleSocks...)
		}
	}
	return &localServe{config: c, products: products, unixSockets: unixSockets}
}

// endpointFromPath reads "<port>-<token>" after the marker. The token is
// accepted only as a short run of letters and digits with nothing after it.
func endpointFromPath(path, marker string) (port int, token string, ok bool) {
	_, after, found := strings.Cut(path, marker)
	if !found {
		return 0, "", false
	}
	number, token, found := strings.Cut(after, "-")
	if !found || len(number) == 0 || len(number) > 5 || len(token) == 0 || len(token) > maxTokenLength {
		return 0, "", false
	}
	port, err := strconv.Atoi(number)
	if err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != number {
		return 0, "", false
	}
	for i := 0; i < len(token); i++ {
		c := token[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return 0, "", false
		}
	}
	return port, token, true
}

// discover finds the one process that serves the local API and reads its port
// and token. The process must carry the product's name, run as the current
// user from the recognised application bundle, hold exactly one such file
// open, and itself listen on the loopback port the file names. Its identity is
// read before and after. A canceled context stops the search between reads.
func (l *localServe) discover(ctx context.Context) (*localEndpoint, string) {
	services := l.config.Services
	if services == nil {
		return nil, localAbsent
	}
	if ctx.Err() != nil {
		return nil, "local-api-deadline"
	}
	var found *localEndpoint
	for _, product := range l.products {
		if ctx.Err() != nil {
			return nil, "local-api-deadline"
		}
		pids, outcome := services.Named(product.Process, l.config.UID)
		// A list that may be incomplete cannot establish "exactly one".
		if outcome != platform.Found {
			return nil, "local-api-discovery-failed"
		}
		for _, pid := range pids {
			if ctx.Err() != nil {
				return nil, "local-api-deadline"
			}
			before, outcome := services.Identity(pid)
			if outcome != platform.Found || before.Start.IsZero() || before.UID != int64(l.config.UID) || string(before.Name) != product.Process {
				continue
			}
			executable, outcome := services.Executable(pid)
			if outcome != platform.Found || !withinBundle(string(executable), product.BundleID) {
				continue
			}
			// From here on the process is the recognised application; anything
			// that does not fit is a failure, not an absence.
			path, outcome := services.OpenPath(pid, product.Marker)
			if outcome != platform.Found {
				return nil, "local-api-credentials-unreadable"
			}
			port, token, ok := endpointFromPath(string(path), product.Marker)
			if !ok {
				return nil, "local-api-credentials-unreadable"
			}
			candidate := &localEndpoint{pid: pid, start: before.Start.UnixNano(), port: port, token: token, process: product.Process}
			if ctx.Err() != nil {
				return nil, "local-api-deadline"
			}
			if code := l.confirm(candidate); code != "" {
				return nil, code
			}
			if found != nil {
				return nil, "local-api-ambiguous"
			}
			found = candidate
		}
	}
	if found == nil {
		return nil, localAbsent
	}
	return found, ""
}

// confirm reports whether the endpoint's process is still the examined one
// and itself listens on the endpoint's loopback port.
func (l *localServe) confirm(endpoint *localEndpoint) string {
	listens, outcome := l.config.Services.ListensOn(endpoint.pid, "IPv4", "127.0.0.1", endpoint.port)
	if outcome != platform.Found || !listens {
		return "local-api-port-not-owned"
	}
	wantProcess := endpoint.process
	if wantProcess == "" && len(l.products) > 0 {
		wantProcess = l.products[0].Process
	}
	identity, outcome := l.config.Services.Identity(endpoint.pid)
	if outcome != platform.Found || identity.Start.UnixNano() != endpoint.start || identity.UID != int64(l.config.UID) || string(identity.Name) != wantProcess {
		return "local-api-process-changed"
	}
	return ""
}

// current returns the remembered endpoint if its process is still the same
// one and still listens on the port; otherwise it discovers again.
func (l *localServe) current(ctx context.Context) (*localEndpoint, string) {
	if ctx.Err() != nil {
		return nil, "local-api-deadline"
	}
	l.mu.Lock()
	c := l.cached
	l.mu.Unlock()
	if c != nil {
		if l.confirm(c) == "" {
			return c, ""
		}
		l.clearCached(c)
	}
	endpoint, code := l.discover(ctx)
	l.mu.Lock()
	l.cached = endpoint
	l.mu.Unlock()
	return endpoint, code
}

// read returns the Serve configuration as the local API gives it. A code of
// localAbsent means that this way of reading does not apply here; any other
// code is a failure of it. The caller then runs the command.
func (l *localServe) read(ctx context.Context) ([]byte, string) {
	limit := time.Now().Add(l.config.Budget)
	if deadline, bounded := ctx.Deadline(); bounded && deadline.Before(limit) {
		limit = deadline
	}
	ctx, cancel := context.WithDeadline(ctx, limit)
	defer cancel()
	for attempt := 0; ; attempt++ {
		endpoint, code := l.current(ctx)
		if endpoint == nil {
			if code == localAbsent && len(l.unixSockets) > 0 {
				return l.readUnixSockets(ctx)
			}
			return nil, code
		}
		body, status, code := l.get(ctx, endpoint)
		// A refused token means that the application restarted between the
		// identity check and the request: look once more.
		if (status == http.StatusUnauthorized || status == http.StatusForbidden) && attempt == 0 {
			l.clearCached(endpoint)
			continue
		}
		if code != "" {
			l.clearCached(endpoint)
		}
		return body, code
	}
}

// readUnixSockets probes recognised local tailscaled Unix sockets (Homebrew /
// system tailscaled) with the exact same bounded read-only GET. Both socket
// ownership and the connected peer's UID and executable are verified before
// sending any request. No credentials are transmitted.
func (l *localServe) readUnixSockets(ctx context.Context) ([]byte, string) {
	if l.config.Peers == nil {
		return nil, localAbsent
	}
	lastCode := localAbsent
	for _, candidate := range l.unixSockets {
		if ctx.Err() != nil {
			return nil, "local-api-deadline"
		}
		info, err := os.Lstat(candidate)
		if err != nil {
			continue
		}
		// Never follow symlinks on the socket file itself.
		if info.Mode()&os.ModeSymlink != 0 || info.Mode()&os.ModeSocket == 0 {
			lastCode = "local-api-socket-unsafe"
			continue
		}
		stat, isStat := socketStat(info)
		if !isStat || (stat.uid != 0 && stat.uid != l.config.UID) {
			lastCode = "local-api-socket-unowned"
			continue
		}
		body, code := l.getUnix(ctx, candidate, stat)
		if code == "" {
			return body, ""
		}
		lastCode = code
	}
	return nil, lastCode
}

func isTailscaledExecutable(executable string) bool {
	if !filepath.IsAbs(executable) || filepath.Clean(executable) != executable {
		return false
	}
	if withinBundle(executable, "io.tailscale.ipn.macsys") || withinBundle(executable, "io.tailscale.ipn.macos") {
		return true
	}
	base := filepath.Base(executable)
	if base != "tailscaled" {
		return false
	}
	for _, prefix := range []string{"/opt/homebrew/", "/usr/local/", "/usr/sbin/", "/usr/bin/", "/sbin/", "/bin/"} {
		if strings.HasPrefix(executable, prefix) {
			return true
		}
	}
	return false
}

func (l *localServe) verifyUnixPeer(conn *net.UnixConn) string {
	pid, outcome := l.config.Peers.PeerPID(conn)
	if outcome != platform.Found || pid <= 0 {
		return "local-api-peer-unverified"
	}
	before, outcome := l.config.Peers.Identity(pid)
	if outcome == platform.Gone {
		return "local-api-process-changed"
	}
	if outcome != platform.Found || before.Start.IsZero() || (before.UID != 0 && before.UID != int64(l.config.UID)) {
		return "local-api-peer-unverified"
	}
	executable, outcome := l.config.Peers.Executable(pid)
	if outcome == platform.Gone {
		return "local-api-process-changed"
	}
	if outcome != platform.Found || !isTailscaledExecutable(string(executable)) {
		return "local-api-peer-unverified"
	}
	after, outcome := l.config.Peers.Identity(pid)
	if outcome == platform.Gone || (outcome == platform.Found && !after.Start.Equal(before.Start)) {
		return "local-api-process-changed"
	}
	if outcome != platform.Found || after.UID != before.UID {
		return "local-api-peer-unverified"
	}
	executableAfter, outcome := l.config.Peers.Executable(pid)
	if outcome == platform.Gone {
		return "local-api-process-changed"
	}
	if outcome != platform.Found || string(executableAfter) != string(executable) {
		return "local-api-process-changed"
	}
	if again, outcome := l.config.Peers.PeerPID(conn); outcome != platform.Found || again != pid {
		return "local-api-process-changed"
	}
	return ""
}

func (l *localServe) getUnix(ctx context.Context, sockPath string, expected socketFacts) ([]byte, string) {
	if ctx.Err() != nil {
		return nil, "local-api-deadline"
	}
	var dialer net.Dialer
	rawConn, err := dialer.DialContext(ctx, "unix", sockPath)
	if err != nil {
		if ctx.Err() != nil {
			return nil, "local-api-deadline"
		}
		return nil, "local-api-not-listening"
	}
	conn, ok := rawConn.(*net.UnixConn)
	if !ok {
		rawConn.Close()
		return nil, "local-api-peer-unverified"
	}
	defer conn.Close()
	// Confirm the socket path did not swap between Lstat and Dial.
	afterInfo, err := os.Lstat(sockPath)
	afterStat, isStat := socketStat(afterInfo)
	if err != nil || afterInfo.Mode()&os.ModeSymlink != 0 || afterInfo.Mode()&os.ModeSocket == 0 || !isStat ||
		afterStat.device != expected.device || afterStat.inode != expected.inode || afterStat.uid != expected.uid {
		return nil, "local-api-socket-changed"
	}
	if code := l.verifyUnixPeer(conn); code != "" {
		return nil, code
	}
	if deadline, ok := ctx.Deadline(); ok {
		conn.SetDeadline(deadline)
	}
	stop := context.AfterFunc(ctx, func() { conn.SetDeadline(time.Now()) })
	defer stop()
	fail := func(code string, err error) ([]byte, string) {
		var timeout net.Error
		if ctx.Err() != nil || (errors.As(err, &timeout) && timeout.Timeout()) {
			code = "local-api-deadline"
		}
		return nil, code
	}
	if _, err = io.WriteString(conn, localServeRequest+"\r\n"); err != nil {
		return fail("local-api-request-failed", err)
	}
	guarded := &headerGuard{source: io.LimitReader(conn, 2*collect.MaxStdout+maxLocalHeaders), limit: maxLocalHeaders}
	response, err := http.ReadResponse(bufio.NewReader(guarded), &http.Request{Method: http.MethodGet})
	if err != nil {
		return fail("local-api-response-invalid", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, "local-api-http-error"
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, collect.MaxStdout+1))
	if err != nil {
		return fail("local-api-response-invalid", err)
	}
	if len(body) > collect.MaxStdout {
		return nil, "local-api-response-limit"
	}
	return body, ""
}

// get sends the one fixed request to the loopback port of the verified
// process. It follows no redirect and reads a bounded answer.
func (l *localServe) get(ctx context.Context, endpoint *localEndpoint) (body []byte, status int, code string) {
	if ctx.Err() != nil {
		return nil, 0, "local-api-deadline"
	}
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(endpoint.port)))
	if err != nil {
		if ctx.Err() != nil {
			return nil, 0, "local-api-deadline"
		}
		return nil, 0, "local-api-not-listening"
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		conn.SetDeadline(deadline)
	}
	stop := context.AfterFunc(ctx, func() { conn.SetDeadline(time.Now()) })
	defer stop()
	// Checked once more with the connection open, directly before the token
	// is written: the port still belongs to the examined process.
	if code := l.confirm(endpoint); code != "" {
		return nil, 0, code
	}
	fail := func(code string, err error) ([]byte, int, string) {
		var timeout net.Error
		if ctx.Err() != nil || (errors.As(err, &timeout) && timeout.Timeout()) {
			code = "local-api-deadline"
		}
		return nil, 0, code
	}
	authorization := "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(":"+endpoint.token)) + "\r\n\r\n"
	if _, err = io.WriteString(conn, localServeRequest+authorization); err != nil {
		return fail("local-api-request-failed", err)
	}
	// Headers and the decoded body have their own bounds below. This outer
	// bound only stops endless chunk framing or trailers; it is wide enough
	// that the body bound is always the one a large answer meets first.
	guarded := &headerGuard{source: io.LimitReader(conn, 2*collect.MaxStdout+maxLocalHeaders), limit: maxLocalHeaders}
	response, err := http.ReadResponse(bufio.NewReader(guarded), &http.Request{Method: http.MethodGet})
	if err != nil {
		return fail("local-api-response-invalid", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, response.StatusCode, "local-api-http-error"
	}
	body, err = io.ReadAll(io.LimitReader(response.Body, collect.MaxStdout+1))
	if err != nil {
		return fail("local-api-response-invalid", err)
	}
	if len(body) > collect.MaxStdout {
		return nil, 0, "local-api-response-limit"
	}
	return body, http.StatusOK, ""
}

// headerGuard fails a read once more than limit bytes have arrived without
// the blank line that ends the response headers.
type headerGuard struct {
	source io.Reader
	limit  int
	seen   int
	tail   [3]byte
	ended  bool
}

var errHeadersTooLarge = errors.New("response headers exceed the bound")

func (g *headerGuard) Read(p []byte) (int, error) {
	n, err := g.source.Read(p)
	if g.ended || n == 0 {
		return n, err
	}
	// Look for the terminator across the boundary with the previous read.
	kept := min(g.seen, len(g.tail))
	window := string(g.tail[:kept]) + string(p[:n])
	if at := strings.Index(window, "\r\n\r\n"); at >= 0 {
		// The headers end here; they count up to and including the blank line.
		if g.seen-kept+at+4 > g.limit {
			return 0, errHeadersTooLarge
		}
		g.ended = true
		return n, err
	}
	g.seen += n
	copy(g.tail[:], window[max(0, len(window)-len(g.tail)):])
	if g.seen > g.limit {
		return 0, errHeadersTooLarge
	}
	return n, err
}
