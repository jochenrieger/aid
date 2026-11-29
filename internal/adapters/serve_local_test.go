//go:build unix

package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/platform"
)

// The local API tests use an authored application bundle, an authored service
// inspector and a loopback server of their own. No Tailscale process, file or
// port is read.

var fixtureTailscale = LocalAPIProduct{Process: "FixtureExtension", BundleID: "example.fixture.tailscale", Marker: ".fixture.tailscale/sameuserproof-"}

const fixtureToken = "0123456789abcdefTOKEN"

type fakeServices struct {
	mu         sync.Mutex
	pids       []int
	uid        int64
	start      time.Time
	executable string
	path       string
	pathResult platform.Outcome
	port       int
	name       string
	namedCalls int
	portCalls  int
	// namedResult and portResult replace the outcome of those reads;
	// portGoneAfter makes the listener disappear from that read on.
	namedResult, portResult platform.Outcome
	portGoneAfter           int
	// restartAfter makes the identity report a new start from that read on.
	identityReads, restartAfter int
}

func (f *fakeServices) Named(name string, uid int) ([]int, platform.Outcome) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.namedCalls++
	if name != fixtureTailscale.Process || int64(uid) != int64(os.Getuid()) {
		return nil, platform.Found
	}
	return append([]int(nil), f.pids...), f.namedResult
}
func (f *fakeServices) Identity(int) (platform.RawIdentity, platform.Outcome) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.identityReads++
	start := f.start
	if f.restartAfter > 0 && f.identityReads >= f.restartAfter {
		start = start.Add(time.Hour)
	}
	return platform.RawIdentity{UID: f.uid, Start: start, Name: []byte(f.name)}, platform.Found
}
func (f *fakeServices) Executable(int) ([]byte, platform.Outcome) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return []byte(f.executable), platform.Found
}
func (f *fakeServices) OpenPath(_ int, marker string) ([]byte, platform.Outcome) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if marker != fixtureTailscale.Marker {
		return nil, platform.Gone
	}
	return []byte(f.path), f.pathResult
}
func (f *fakeServices) ListensOn(_ int, family, address string, port int) (bool, platform.Outcome) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.portCalls++
	if f.portGoneAfter > 0 && f.portCalls >= f.portGoneAfter {
		return false, platform.Found
	}
	return family == "IPv4" && address == "127.0.0.1" && port == f.port, f.portResult
}

type localAPI struct {
	mu          sync.Mutex
	requests    []*http.Request
	headerBytes int // extra response header bytes
	body        string
	status      int
	token       string
	delay       time.Duration
	port        int
}

func (a *localAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	a.requests = append(a.requests, r.Clone(context.Background()))
	body, status, token, delay, headerBytes := a.body, a.status, a.token, a.delay, a.headerBytes
	a.mu.Unlock()
	time.Sleep(delay)
	for i := 0; i < headerBytes/1024; i++ {
		w.Header().Add("X-Fixture-"+strconv.Itoa(i), strings.Repeat("h", 1000))
	}
	_, password, ok := r.BasicAuth()
	switch {
	case status != 0:
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(status)
	case !ok:
		w.WriteHeader(http.StatusUnauthorized)
	case password != token:
		w.WriteHeader(http.StatusForbidden)
	default:
		w.Write([]byte(body))
	}
}
func (a *localAPI) seen() []*http.Request {
	time.Sleep(10 * time.Millisecond)
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]*http.Request(nil), a.requests...)
}

const serveBody = `{"TCP":{"443":{"HTTPS":true}},"Web":{"fixture.ts.net:443":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:8080"}}}}}`

type localWorld struct {
	t        *testing.T
	api      *localAPI
	services *fakeServices
	runner   *injectedRunner
	source   collect.Source
	root     string
}

func newLocalWorld(t *testing.T) *localWorld {
	t.Helper()
	root := t.TempDir()
	plist := `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>CFBundleName</key><string>Fixture</string><key>CFBundleIdentifier</key><string>` + fixtureTailscale.BundleID + `</string></dict></plist>`
	if err := os.MkdirAll(filepath.Join(root, "Fixture.app", "Contents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "Fixture.app", "Contents", "Info.plist"), []byte(plist), 0o600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	api := &localAPI{body: serveBody, token: fixtureToken, port: listener.Addr().(*net.TCPAddr).Port}
	server := &http.Server{Handler: api}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close() })
	w := &localWorld{t: t, api: api, root: root}
	w.services = &fakeServices{namedResult: platform.Found, portResult: platform.Found, pids: []int{4711}, uid: int64(os.Getuid()), start: time.Unix(1_790_000_000, 0), pathResult: platform.Found, port: api.port, name: fixtureTailscale.Process,
		executable: filepath.Join(root, "Fixture.app", "Contents", "PlugIns", "Extension.appex", "Contents", "MacOS", "FixtureExtension"),
		path:       "/fixture/Group Containers/TEAM.group" + fixtureTailscale.Marker + strconv.Itoa(api.port) + "-" + fixtureToken}
	// The version command runs once; every further command is the fallback.
	w.runner = &injectedRunner{results: []collect.CommandResult{command("1.102.5\n")}}
	w.source = Sources(Config{Runner: w.runner, Identity: id(), Now: func() time.Time { return at }, Resolve: func(name string) (collect.Binary, error) {
		return collect.Binary{Path: "/fixture/tailscale", ResolvedPath: "/fixture/tailscale"}, nil
	}, TailscaleLocal: &LocalServeConfig{UID: os.Getuid(), Services: w.services, Budget: 400 * time.Millisecond, Product: &fixtureTailscale}})[0]
	return w
}
func (w *localWorld) collect() collect.Result {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return w.source.Collect(ctx)
}

// fallback queues one answer of the tailscale command.
func (w *localWorld) fallback(stdout string) {
	w.runner.results = append(w.runner.results, command(stdout))
}
func (w *localWorld) commands() int { return len(w.runner.calls) - 1 }

func TestServeIsReadFromTheLocalAPIWithOneFixedRequest(t *testing.T) {
	w := newLocalWorld(t)
	out := w.collect()
	want := ParseServe(command(serveBody), id(), at)
	if out.Availability != model.OK || !out.Complete || !reflect.DeepEqual(out.Exposures, want.Exposures) || len(out.Exposures) == 0 {
		t.Fatalf("%+v", out)
	}
	if codes(out) != "serve-read-local-api" || *out.Metadata.Version != "1.102.5" || w.commands() != 0 {
		t.Fatal(codes(out), w.commands())
	}
	requests := w.api.seen()
	if len(requests) != 1 {
		t.Fatal(len(requests))
	}
	r := requests[0]
	user, password, ok := r.BasicAuth()
	if r.Method != http.MethodGet || r.RequestURI != "/localapi/v0/serve-config" || r.Host != "local-tailscaled.sock" || !ok || user != "" || password != fixtureToken {
		t.Fatal(r.Method, r.RequestURI, r.Host, ok, user)
	}
	// The local API rejects a request that carries an Origin or a Referer.
	if r.Header.Get("Origin") != "" || r.Referer() != "" || r.ContentLength > 0 {
		t.Fatal("unexpected request headers")
	}
	// The endpoint is remembered while its process stays the same: the next
	// read looks nothing up by name and still confirms the listener.
	w.collect()
	if w.services.namedCalls != 1 || len(w.api.seen()) != 2 || w.services.portCalls < 2 {
		t.Fatal(w.services.namedCalls, w.services.portCalls)
	}
	// The token never reaches a result, a diagnostic or a command.
	encoded, _ := json.Marshal(out)
	if strings.Contains(string(encoded), fixtureToken) {
		t.Fatal("token published")
	}
	for _, call := range w.runner.calls {
		if strings.Contains(strings.Join(call.Args, " "), fixtureToken) {
			t.Fatal("token in a command")
		}
	}
}

func TestLocalAPIEmptyAndInvalidAnswers(t *testing.T) {
	w := newLocalWorld(t)
	w.api.body = "null"
	if out := w.collect(); out.Availability != model.OK || !out.Complete || len(out.Exposures) != 0 || out.Exposures == nil || codes(out) != "serve-read-local-api" {
		t.Fatalf("%+v", out)
	}
	// An answer of the local API that is not a Serve configuration is a
	// failed read, not a reason to ask the command.
	w.api.body = "<html>"
	if out := w.collect(); out.Availability != model.Unavailable || !strings.Contains(codes(out), "serve-schema-invalid") || w.commands() != 0 {
		t.Fatal(out.Availability, codes(out))
	}
}

func TestCommandIsUsedWhereNoRecognisedApplicationServesTheLocalAPI(t *testing.T) {
	for name, arrange := range map[string]func(*localWorld){
		"no process":   func(w *localWorld) { w.services.pids = nil },
		"other user":   func(w *localWorld) { w.services.uid++ },
		"other bundle": func(w *localWorld) { w.services.executable = "/usr/local/bin/FixtureExtension" },
		"other name":   func(w *localWorld) { w.services.name = "FixtureExtensionHelper" },
		"other identifier": func(w *localWorld) {
			os.WriteFile(filepath.Join(w.root, "Fixture.app", "Contents", "Info.plist"), []byte(`<plist><dict><key>CFBundleIdentifier</key><string>example.other</string></dict></plist>`), 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newLocalWorld(t)
			arrange(w)
			w.fallback(serveBody)
			out := w.collect()
			if out.Availability != model.OK || len(out.Exposures) == 0 || codes(out) != "serve-read-command" || w.commands() != 1 || len(w.api.seen()) != 0 {
				t.Fatal(out.Availability, codes(out), w.commands(), len(w.api.seen()))
			}
			if !reflect.DeepEqual(w.runner.calls[1].Args, []string{"serve", "status", "--json"}) {
				t.Fatal(w.runner.calls[1].Args)
			}
		})
	}
}

func TestLocalAPIFailuresFallBackToTheCommandAndSayWhy(t *testing.T) {
	for name, test := range map[string]struct {
		arrange  func(*localWorld)
		code     string
		requests int
	}{
		"two such files":    {func(w *localWorld) { w.services.pathResult = platform.Limited }, "local-api-credentials-unreadable", 0},
		"no such file":      {func(w *localWorld) { w.services.pathResult = platform.Gone }, "local-api-credentials-unreadable", 0},
		"list refused":      {func(w *localWorld) { w.services.namedResult = platform.Failed }, "local-api-discovery-failed", 0},
		"list incomplete":   {func(w *localWorld) { w.services.namedResult = platform.Limited }, "local-api-discovery-failed", 0},
		"listeners unknown": {func(w *localWorld) { w.services.portResult = platform.Limited }, "local-api-port-not-owned", 0},
		// The listener is there during discovery and gone when the
		// connection is open: the token is not written.
		"listener lost before the request": {func(w *localWorld) { w.services.portGoneAfter = 2 }, "local-api-port-not-owned", 0},
		"endless headers":                  {func(w *localWorld) { w.api.headerBytes = 2 * maxLocalHeaders }, "local-api-response-invalid", 1},
		"port zero":                        {func(w *localWorld) { w.services.path = "/x" + fixtureTailscale.Marker + "0-" + fixtureToken }, "local-api-credentials-unreadable", 0},
		"port too large":                   {func(w *localWorld) { w.services.path = "/x" + fixtureTailscale.Marker + "70000-" + fixtureToken }, "local-api-credentials-unreadable", 0},
		"port with zeros":                  {func(w *localWorld) { w.services.path = "/x" + fixtureTailscale.Marker + "08080-" + fixtureToken }, "local-api-credentials-unreadable", 0},
		"no token":                         {func(w *localWorld) { w.services.path = "/x" + fixtureTailscale.Marker + "8080" }, "local-api-credentials-unreadable", 0},
		"token with a slash":               {func(w *localWorld) { w.services.path = "/x" + fixtureTailscale.Marker + "8080-abc/def" }, "local-api-credentials-unreadable", 0},
		"token too long": {func(w *localWorld) {
			w.services.path = "/x" + fixtureTailscale.Marker + "8080-" + strings.Repeat("a", maxTokenLength+1)
		}, "local-api-credentials-unreadable", 0},
		"port of another process": {func(w *localWorld) { w.services.port = w.api.port + 1 }, "local-api-port-not-owned", 0},
		"two processes":           {func(w *localWorld) { w.services.pids = []int{4711, 4712} }, "local-api-ambiguous", 0},
		"wrong token":             {func(w *localWorld) { w.api.token = "another" }, "local-api-http-error", 2},
		"redirect":                {func(w *localWorld) { w.api.status = http.StatusFound }, "local-api-http-error", 1},
		"server error":            {func(w *localWorld) { w.api.status = http.StatusInternalServerError }, "local-api-http-error", 1},
		"silent":                  {func(w *localWorld) { w.api.delay = 2 * time.Second }, "local-api-deadline", 1},
		"oversized":               {func(w *localWorld) { w.api.body = `{"x":"` + strings.Repeat("a", collect.MaxStdout) + `"}` }, "local-api-response-limit", 1},
	} {
		t.Run(name, func(t *testing.T) {
			w := newLocalWorld(t)
			w.api.mu.Lock()
			test.arrange(w)
			w.api.mu.Unlock()
			w.fallback(serveBody)
			started := time.Now()
			out := w.collect()
			if out.Availability != model.OK || len(out.Exposures) == 0 || codes(out) != "serve-read-command,"+test.code || w.commands() != 1 {
				t.Fatal(out.Availability, codes(out), w.commands())
			}
			// The token is sent to no port the examined process does not own,
			// nothing follows a redirect, and a silent API costs its budget only.
			if seen := w.api.seen(); len(seen) != test.requests || time.Since(started) > 1500*time.Millisecond {
				t.Fatal(len(seen), time.Since(started))
			}
			encoded, _ := json.Marshal(out)
			if strings.Contains(string(encoded), fixtureToken) || strings.Contains(string(encoded), "another") {
				t.Fatal("token published")
			}
		})
	}
}

func TestLocalAPIEndpointIsDiscoveredAgainAfterARestart(t *testing.T) {
	w := newLocalWorld(t)
	if out := w.collect(); codes(out) != "serve-read-local-api" {
		t.Fatal(codes(out))
	}
	// The application restarts: a new process start, a new token.
	w.services.mu.Lock()
	w.services.start = w.services.start.Add(time.Minute)
	w.services.path = "/fixture" + fixtureTailscale.Marker + strconv.Itoa(w.api.port) + "-renewed"
	w.services.mu.Unlock()
	w.api.mu.Lock()
	w.api.token = "renewed"
	w.api.mu.Unlock()
	if out := w.collect(); codes(out) != "serve-read-local-api" || w.services.namedCalls != 2 {
		t.Fatal(codes(out), w.services.namedCalls)
	}
	requests := w.api.seen()
	if _, password, _ := requests[len(requests)-1].BasicAuth(); password != "renewed" || len(requests) != 2 {
		t.Fatal(len(requests))
	}
	// A token the API refuses, with an unchanged process: one new look, then
	// the command.
	w.api.mu.Lock()
	w.api.token = "rotated"
	w.api.mu.Unlock()
	w.fallback(serveBody)
	if out := w.collect(); codes(out) != "serve-read-command,local-api-http-error" || w.services.namedCalls != 3 {
		t.Fatal(codes(out), w.services.namedCalls)
	}
	// A process that changes during the discovery is not used.
	w.services.mu.Lock()
	w.services.restartAfter = w.services.identityReads + 2
	w.services.mu.Unlock()
	w.fallback(serveBody)
	before := len(w.api.seen())
	if out := w.collect(); codes(out) != "serve-read-command,local-api-process-changed" || len(w.api.seen()) != before {
		t.Fatal(codes(out), len(w.api.seen()), before)
	}
}

// A remembered endpoint whose listener is gone is not used: the process is
// looked up again, and without a listener the command runs.
func TestRememberedEndpointIsConfirmedEveryCycle(t *testing.T) {
	w := newLocalWorld(t)
	if out := w.collect(); codes(out) != "serve-read-local-api" || w.services.namedCalls != 1 {
		t.Fatal(codes(out))
	}
	w.services.mu.Lock()
	w.services.port = w.api.port + 1
	w.services.mu.Unlock()
	w.fallback(serveBody)
	if out := w.collect(); codes(out) != "serve-read-command,local-api-port-not-owned" || w.services.namedCalls != 2 || len(w.api.seen()) != 1 {
		t.Fatal(codes(out), w.services.namedCalls, len(w.api.seen()))
	}
}

// The bytes on the wire are exactly the one fixed request and the
// authorization header.
func TestLocalAPIRequestBytes(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	received := make(chan string, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		buffer := make([]byte, 4096)
		n, _ := conn.Read(buffer)
		received <- string(buffer[:n])
		conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 4\r\nConnection: close\r\n\r\nnull"))
	}()
	port := listener.Addr().(*net.TCPAddr).Port
	services := &fakeServices{namedResult: platform.Found, portResult: platform.Found, uid: int64(os.Getuid()), start: time.Unix(1_790_000_000, 0), port: port, name: fixtureTailscale.Process}
	reader := newLocalServe(LocalServeConfig{UID: os.Getuid(), Services: services, Product: &fixtureTailscale})
	body, status, code := reader.get(context.Background(), &localEndpoint{pid: 1, start: services.start.UnixNano(), port: port, token: "abc"})
	if string(body) != "null" || status != http.StatusOK || code != "" {
		t.Fatal(string(body), status, code)
	}
	want := "GET /localapi/v0/serve-config HTTP/1.1\r\nHost: local-tailscaled.sock\r\nAccept: application/json\r\nConnection: close\r\nAuthorization: Basic OmFiYw==\r\n\r\n"
	if got := <-received; got != want {
		t.Fatalf("request bytes differ: %d bytes", len(got))
	}
}

func TestHeaderGuardBoundsHeadersOnly(t *testing.T) {
	read := func(input string, limit, chunk int) (int, error) {
		guard := &headerGuard{source: iotest(input, chunk), limit: limit}
		total := 0
		buffer := make([]byte, 64)
		for {
			n, err := guard.Read(buffer)
			total += n
			if err != nil {
				if err == errEndOfFixture {
					err = nil
				}
				return total, err
			}
		}
	}
	// The terminator may be split across reads; a long body after it is fine.
	for _, chunk := range []int{1, 2, 3, 5, 64} {
		input := "H: 1\r\n\r\n" + strings.Repeat("b", 500)
		if n, err := read(input, 16, chunk); err != nil || n != len(input) {
			t.Fatal(chunk, n, err)
		}
		if _, err := read(strings.Repeat("h", 40)+"\r\n\r\n", 16, chunk); err != errHeadersTooLarge {
			t.Fatal(chunk, err)
		}
		// Headers that end exactly at the bound pass; one byte more fails.
		if _, err := read(strings.Repeat("h", 12)+"\r\n\r\nbody", 16, chunk); err != nil {
			t.Fatal("at the bound", chunk, err)
		}
		if _, err := read(strings.Repeat("h", 13)+"\r\n\r\nbody", 16, chunk); err != errHeadersTooLarge {
			t.Fatal("past the bound", chunk, err)
		}
	}
}

// With no time left, nothing is looked up and nothing is connected to.
func TestLocalReadDoesNothingAfterTheDeadline(t *testing.T) {
	w := newLocalWorld(t)
	reader := newLocalServe(LocalServeConfig{UID: os.Getuid(), Services: w.services, Product: &fixtureTailscale})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, code := reader.read(ctx); code != "local-api-deadline" || w.services.namedCalls != 0 || w.services.portCalls != 0 || len(w.api.seen()) != 0 {
		t.Fatal(code, w.services.namedCalls, w.services.portCalls)
	}
	// The remembered endpoint is not confirmed after the deadline either.
	if _, code := reader.read(context.Background()); code != "" {
		t.Fatal(code)
	}
	calls := w.services.portCalls
	if _, code := reader.read(ctx); code != "local-api-deadline" || w.services.portCalls != calls {
		t.Fatal(code, w.services.portCalls, calls)
	}
}

func TestEndpointFromPath(t *testing.T) {
	marker := fixtureTailscale.Marker
	for path, want := range map[string]bool{
		"/a" + marker + "8080-abcDEF012":       true,
		"/a" + marker + "1-a":                  true,
		"/a" + marker + "65535-a":              true,
		"/a" + marker + "65536-a":              false,
		"/a" + marker + "-a":                   false,
		"/a" + marker + "80-":                  false,
		"/a" + marker + "+80-a":                false,
		"/a" + marker + "80-a b":               false,
		"/a" + marker + "80-a-b":               false,
		"/a" + marker + "80-a\nAuthorization:": false,
		"/a/elsewhere/sameuserproof-80-a":      false,
	} {
		port, token, ok := endpointFromPath(path, marker)
		if ok != want || (ok && (port < 1 || token == "")) {
			t.Errorf("%q: %v %d %q", path, ok, port, token)
		}
	}
	if newLocalServe(LocalServeConfig{}) != nil {
		t.Fatal("reader without an inspector")
	}
}

var errEndOfFixture = errors.New("end of fixture")

type chunked struct {
	rest  string
	chunk int
}

func iotest(input string, chunk int) *chunked { return &chunked{rest: input, chunk: chunk} }
func (c *chunked) Read(p []byte) (int, error) {
	if c.rest == "" {
		return 0, errEndOfFixture
	}
	n := min(c.chunk, len(c.rest), len(p))
	copy(p, c.rest[:n])
	c.rest = c.rest[n:]
	return n, nil
}
