//go:build unix

package adapterstest

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/platform"
)

// An authored home directory with a fake engine socket, for tests of the DDEV
// observer and of the verification reference. Nothing here reads a real
// registry, project or engine socket.
const (
	// Socket and BundleID describe the authored engine product.
	Socket   = ".engine/run/docker.sock"
	BundleID = "example.fixture.engine"
	// The two requests the fake engine answers. Any other request is refused.
	VersionPath    = "/version"
	ContainersPath = "/v1.54/containers/json?all=true&filters=%7B%22label%22%3A%5B%22com.ddev.platform%3Dddev%22%5D%7D"
	// Supported is a /version answer that covers the list request's version.
	Supported = `{"ApiVersion":"1.54","MinAPIVersion":"1.40"}`
)

// Peers is an authored platform.PeerInspector.
type Peers struct {
	mu            sync.Mutex
	PID           int
	UID           int64
	Start         time.Time
	Restarted     bool // the second identity read of a pair reports another start
	Swapped       bool // the second peer read of a connection names another process
	Path          string
	Outcome       platform.Outcome
	calls         int
	peerReads     int
	identityReads int
}

func (f *Peers) PeerPID(*net.UnixConn) (int, platform.Outcome) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.peerReads++
	if f.Swapped && f.peerReads%2 == 0 {
		return f.PID + 1, f.Outcome
	}
	return f.PID, f.Outcome
}
func (f *Peers) Identity(int) (platform.RawIdentity, platform.Outcome) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	start := f.Start
	f.identityReads++
	if f.Restarted && f.identityReads%2 == 0 {
		start = start.Add(time.Second)
	}
	return platform.RawIdentity{UID: f.UID, Start: start}, platform.Found
}
func (f *Peers) Executable(int) ([]byte, platform.Outcome) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return []byte(f.Path), platform.Found
}

// Engine is the fake engine: an HTTP server on the authored socket that
// records every request line and every accepted connection.
type Engine struct {
	mu          sync.Mutex
	requests    []string
	connections int
	Version     string
	Containers  string
	Status      int // answer every request with this status when not zero
	CloseAfter  bool
	Delay       time.Duration
	Server      *http.Server
}

// Lock and Unlock guard changes of the exported fields while it serves.
func (e *Engine) Lock()   { e.mu.Lock() }
func (e *Engine) Unlock() { e.mu.Unlock() }

func (e *Engine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	e.requests = append(e.requests, r.Method+" "+r.RequestURI)
	status, version, containers, closeAfter, delay := e.Status, e.Version, e.Containers, e.CloseAfter, e.Delay
	e.mu.Unlock()
	time.Sleep(delay)
	if closeAfter {
		w.Header().Set("Connection", "close")
	}
	if status != 0 {
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(status)
		return
	}
	switch r.RequestURI {
	case VersionPath:
		w.Write([]byte(version))
	case ContainersPath:
		w.Write([]byte(containers))
	default:
		w.WriteHeader(http.StatusTeapot)
	}
}

// Opened returns the number of accepted connections.
func (e *Engine) Opened() int {
	// The server records a connection after accepting it.
	time.Sleep(20 * time.Millisecond)
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.connections
}

// Seen returns the request lines received so far.
func (e *Engine) Seen() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.requests...)
}

type World struct {
	T      testing.TB
	Home   string
	Engine *Engine
	Peers  *Peers
	Env    map[string]string
}

func Write(t testing.TB, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// NewWorld builds a home directory with the engine socket at the product's
// location, a listener inside the product's bundle, a configured context that
// selects the socket, an empty registry and a global configuration that names
// DDEV v1.25.4. The directory lives under /tmp to keep the socket path short.
func NewWorld(t testing.TB) *World {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "aidd")
	if err != nil {
		t.Fatal(err)
	}
	home, err = filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	w := &World{T: t, Home: home, Env: map[string]string{}}
	Write(t, filepath.Join(home, "Engine.app", "Contents", "Info.plist"), string(BinaryPlist([2]string{"CFBundleName", "Fixture Engine"}, [2]string{"CFBundleIdentifier", BundleID}, [2]string{"HelperIdentifier", BundleID + ".helper"})))
	Write(t, filepath.Join(home, ".docker", "config.json"), `{"auths":{"registry.example":{"auth":"never-read"}},"currentContext":"fixture"}`)
	w.Context("fixture", "unix://"+filepath.Join(home, Socket))
	Write(t, filepath.Join(home, ".ddev", "project_list.yaml"), "{}\n")
	Write(t, filepath.Join(home, ".ddev", "global_config.yaml"), "omit_containers: []\nlast_started_version: v1.25.4\n")
	w.Peers = &Peers{PID: 4242, UID: int64(os.Getuid()), Start: time.Unix(1_790_000_000, 0), Path: filepath.Join(home, "Engine.app", "Contents", "Frameworks", "Helper.app", "Contents", "MacOS", "Helper"), Outcome: platform.Found}
	w.ResetEngine()
	return w
}

// Getenv reads the authored environment.
func (w *World) Getenv(key string) string { return w.Env[key] }

// DefaultSocket stands in for /var/run/docker.sock.
func (w *World) DefaultSocket() string { return filepath.Join(w.Home, "var", "run", "docker.sock") }

// ContextDirectory names a context's metadata directory as docker/cli does.
func ContextDirectory(name string) string {
	digest := sha256.Sum256([]byte(name))
	return hex.EncodeToString(digest[:])
}

// Context writes the metadata of a named context.
func (w *World) Context(name, host string) {
	body, _ := json.Marshal(map[string]any{"Name": name, "Endpoints": map[string]any{"docker": map[string]any{"Host": host}}})
	Write(w.T, filepath.Join(w.Home, ".docker", "contexts", "meta", ContextDirectory(name), "meta.json"), string(body))
}

// ResetEngine replaces the engine with a fresh one on a new socket file.
func (w *World) ResetEngine() {
	w.T.Helper()
	if w.Engine != nil {
		w.Engine.Server.Close()
		os.Remove(filepath.Join(w.Home, Socket))
	}
	w.Engine = &Engine{Version: Supported, Containers: "[]"}
	socket := filepath.Join(w.Home, Socket)
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		w.T.Fatal(err)
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		w.T.Fatal(err)
	}
	// ResetEngine removes the old pathname explicitly. A Serve goroutine
	// that starts after Server.Close must not unlink its replacement when
	// it closes the old listener.
	listener.(*net.UnixListener).SetUnlinkOnClose(false)
	engine := w.Engine
	engine.Server = &http.Server{Handler: engine, ConnState: func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			engine.mu.Lock()
			engine.connections++
			engine.mu.Unlock()
		}
	}}
	go engine.Server.Serve(listener)
	w.T.Cleanup(func() { engine.Server.Close() })
}

// Project creates a project directory with a configuration file and returns
// the directory.
func (w *World) Project(name string, config string) string {
	root := filepath.Join(w.Home, "work", name)
	Write(w.T, filepath.Join(root, ".ddev", "config.yaml"), config)
	return root
}

// Registry writes the registry with the given name to directory entries.
func (w *World) Registry(entries map[string]string) {
	var b strings.Builder
	for name, root := range entries {
		b.WriteString(name + ":\n    approot: " + root + "\n")
	}
	if len(entries) == 0 {
		b.WriteString("{}\n")
	}
	Write(w.T, filepath.Join(w.Home, ".ddev", "project_list.yaml"), b.String())
}

// Item is one container of the fake engine's list answer.
type Item struct{ Site, Service, State, Health, Root string }

// Containers sets the list answer. Every entry also carries fields the
// observer must never publish.
func (w *World) Containers(items ...Item) {
	rows := []map[string]any{}
	for _, it := range items {
		labels := map[string]string{"com.ddev.platform": "ddev", "com.ddev.site-name": it.Site, "com.docker.compose.service": it.Service, "com.docker.compose.oneoff": "False", "secret.label": "never-published"}
		if it.Root != "" {
			labels["com.ddev.approot"] = it.Root
		}
		row := map[string]any{"Id": "0123456789abcdef", "Names": []string{"/never-published"}, "State": it.State, "Status": "ignored", "Labels": labels}
		if it.Health != "" {
			row["Health"] = map[string]any{"Status": it.Health}
		}
		rows = append(rows, row)
	}
	body, _ := json.Marshal(rows)
	w.Engine.mu.Lock()
	w.Engine.Containers = string(body)
	w.Engine.mu.Unlock()
}

// ReplaceSocket stops the engine and puts a regular file at its socket path.
func (w *World) ReplaceSocket(content string) {
	w.Engine.Server.Close()
	os.Remove(filepath.Join(w.Home, Socket))
	Write(w.T, filepath.Join(w.Home, Socket), content)
}

// OtherBundle creates another application bundle with the given Info.plist
// content and returns an executable path inside it.
func (w *World) OtherBundle(plist []byte) string {
	Write(w.T, filepath.Join(w.Home, "Other.app", "Contents", "Info.plist"), string(plist))
	return filepath.Join(w.Home, "Other.app", "Contents", "MacOS", "other")
}

// BinaryPlist encodes a flat dictionary of ASCII strings as a binary property
// list, the format of an application's Info.plist.
func BinaryPlist(pairs ...[2]string) []byte {
	text := func(value string) []byte {
		out := []byte{0x50 | byte(len(value))}
		if len(value) >= 15 {
			out = []byte{0x5f, 0x11, byte(len(value) >> 8), byte(len(value))}
		}
		return append(out, value...)
	}
	n := len(pairs)
	dictionary := []byte{0xd0 | byte(n)}
	for i := 0; i < 2*n; i++ {
		dictionary = append(dictionary, byte(1+i))
	}
	objects := [][]byte{dictionary}
	for _, pair := range pairs {
		objects = append(objects, text(pair[0]))
	}
	for _, pair := range pairs {
		objects = append(objects, text(pair[1]))
	}
	out := []byte("bplist00")
	offsets := []int{}
	for _, object := range objects {
		offsets = append(offsets, len(out))
		out = append(out, object...)
	}
	table := len(out)
	for _, offset := range offsets {
		out = append(out, byte(offset>>8), byte(offset))
	}
	trailer := make([]byte, 32)
	trailer[6], trailer[7] = 2, 1
	binary.BigEndian.PutUint64(trailer[8:], uint64(len(objects)))
	binary.BigEndian.PutUint64(trailer[24:], uint64(table))
	return append(out, trailer...)
}
