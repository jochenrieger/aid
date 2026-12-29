//go:build unix

package adapters

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/adapters/adapterstest"
	"github.com/jochenrieger/aid/internal/platform"
)

const inventoryRequest = "GET /v1.54/containers/json?all=true"

// The existing fixture owns an authored home, bundle and Unix socket. This
// wrapper records the actual wire requests before routing the new fixed path
// to the fixture's existing list-response machinery. No host engine is read.
type containerEngineFixture struct {
	*adapterstest.World
	engine   *Engine
	mu       sync.Mutex
	requests []string
}

func newContainerEngineFixture(t *testing.T) *containerEngineFixture {
	t.Helper()
	f := &containerEngineFixture{World: adapterstest.NewWorld(t)}
	f.installHandler()
	f.engine = NewEngine(EngineConfig{Home: f.Home, Getenv: f.Getenv, UID: os.Getuid(), Peers: f.Peers, Products: []EngineProduct{testProduct}, DefaultSocket: f.DefaultSocket()})
	return f
}

func (f *containerEngineFixture) installHandler() {
	fake := f.Engine
	fake.Server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.requests = append(f.requests, r.Method+" "+r.RequestURI)
		f.mu.Unlock()
		if r.RequestURI == "/v1.54/containers/json?all=true" {
			r = r.Clone(r.Context())
			r.RequestURI = adapterstest.ContainersPath
		}
		fake.ServeHTTP(w, r)
	})
}

func (f *containerEngineFixture) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.requests...)
}

func (f *containerEngineFixture) fetch() EngineResult {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	return f.engine.FetchContainers(ctx, f.engine.Plan())
}

func requireContainerEngineResult(t *testing.T, got EngineResult, scope, code string, verified bool) {
	t.Helper()
	if got.Scope != scope || got.Code != code || (code != "" && len(got.Containers) != 0) {
		t.Fatalf("scope=%q code=%q body bytes=%d, want %q %q", got.Scope, got.Code, len(got.Containers), scope, code)
	}
	if (got.verifiedIdentity != nil) != verified {
		t.Fatalf("verified identity receipt present=%v, want %v", got.verifiedIdentity != nil, verified)
	}
}

func TestContainerEngineFixedRequestsAndSharedCompatibility(t *testing.T) {
	f := newContainerEngineFixture(t)
	body := `[{"Id":"synthetic-container","State":"exited"}]`
	f.Engine.Lock()
	f.Engine.Containers = body
	f.Engine.Unlock()
	for i := 0; i < 2; i++ {
		out := f.fetch()
		requireContainerEngineResult(t, out, EngineLocal, "", true)
		if string(out.Containers) != body {
			t.Fatal("transport did not return the raw authored response")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	requireContainerEngineResult(t, f.engine.Fetch(ctx, f.engine.Plan()), EngineLocal, "", true)
	want := []string{"GET /version", inventoryRequest, inventoryRequest, "GET " + adapterstest.ContainersPath}
	if got := f.seen(); !reflect.DeepEqual(got, want) {
		t.Fatalf("requests=%v, want %v", got, want)
	}
}

func TestContainerEngineCompatibilityTracksListenerIdentity(t *testing.T) {
	for _, change := range []string{"pid", "start", "socket"} {
		t.Run(change, func(t *testing.T) {
			f := newContainerEngineFixture(t)
			initial := f.fetch()
			requireContainerEngineResult(t, initial, EngineLocal, "", true)
			switch change {
			case "pid":
				f.Peers.PID++
			case "start":
				f.Peers.Start = f.Peers.Start.Add(time.Second)
			case "socket":
				// Keep the old inode allocated so replacement cannot reuse it.
				socket := filepath.Join(f.Home, testProduct.Socket)
				if err := os.Rename(socket, socket+".old"); err != nil {
					t.Fatal(err)
				}
				f.ResetEngine()
				f.installHandler()
			}
			out := f.fetch()
			requireContainerEngineResult(t, out, EngineLocal, "", true)
			if *out.verifiedIdentity == *initial.verifiedIdentity || out.verifiedIdentity.pid != f.Peers.PID || out.verifiedIdentity.start != f.Peers.Start.UnixNano() {
				t.Fatal("receipt did not track the verified connection identity")
			}
			want := []string{"GET /version", inventoryRequest, "GET /version", inventoryRequest}
			if got := f.seen(); !reflect.DeepEqual(got, want) {
				t.Fatalf("requests=%v, want %v", got, want)
			}
		})
	}
}

func TestContainerEngineRejectsUnknownOperation(t *testing.T) {
	f := newContainerEngineFixture(t)
	ctx := context.Background()
	requireContainerEngineResult(t, f.engine.fetch(ctx, f.engine.Plan(), engineRequest(255)), EngineUnavailable, "engine-request-invalid", false)
	// An invalid operation is rejected even without a usable connection.
	if body, keep, code := (&connection{}).get(ctx, engineRequest(255), ""); body != nil || keep || code != "engine-request-invalid" {
		t.Fatal("unknown connection operation was not rejected")
	}
	if got := f.seen(); len(got) != 0 || f.Engine.Opened() != 0 {
		t.Fatal(got)
	}
}

func TestContainerEngineUnsupportedVersionGetsNoList(t *testing.T) {
	f := newContainerEngineFixture(t)
	f.Engine.Lock()
	f.Engine.Version = `{"ApiVersion":"1.40","MinAPIVersion":"1.24"}`
	f.Engine.Unlock()
	for i := 0; i < 2; i++ {
		requireContainerEngineResult(t, f.fetch(), EngineUnavailable, "engine-api-unsupported", true)
	}
	if got := f.seen(); !reflect.DeepEqual(got, []string{"GET /version", "GET /version"}) {
		t.Fatal(got)
	}
}

func TestContainerEngineFailedReadReceiptsTrackNewListener(t *testing.T) {
	for name, test := range map[string]struct {
		arrange func(*adapterstest.Engine)
		code    string
	}{
		"version http failure": {func(e *adapterstest.Engine) { e.Status = http.StatusInternalServerError }, "engine-http-error"},
		"version unsupported": {func(e *adapterstest.Engine) {
			e.Version = `{"ApiVersion":"1.40","MinAPIVersion":"1.24"}`
		}, "engine-api-unsupported"},
		"list response limit": {func(e *adapterstest.Engine) {
			e.Containers = strings.Repeat("x", maxEngineResponse+1)
		}, "engine-response-limit"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newContainerEngineFixture(t)
			initial := f.fetch()
			requireContainerEngineResult(t, initial, EngineLocal, "", true)
			f.Peers.PID++
			f.Engine.Lock()
			test.arrange(f.Engine)
			f.Engine.Unlock()
			out := f.fetch()
			requireContainerEngineResult(t, out, EngineUnavailable, test.code, true)
			if out.verifiedIdentity.pid != f.Peers.PID || *out.verifiedIdentity == *initial.verifiedIdentity {
				t.Fatal("failed read retained the previous listener's identity")
			}
		})
	}
}

// Each connection has two peer reads. The second connection is consistently
// served by another verified synthetic process, without changing shared fields.
type changedReconnectPeers struct {
	*adapterstest.Peers
	reads int
}

func (p *changedReconnectPeers) PeerPID(conn *net.UnixConn) (int, platform.Outcome) {
	p.reads++
	pid, outcome := p.Peers.PeerPID(conn)
	if p.reads > 2 {
		pid++
	}
	return pid, outcome
}

func TestContainerEngineChangedReconnectReturnsNewVerifiedReceipt(t *testing.T) {
	f := newContainerEngineFixture(t)
	f.engine.config.Peers = &changedReconnectPeers{Peers: f.Peers}
	f.Engine.Lock()
	f.Engine.CloseAfter = true
	f.Engine.Unlock()
	out := f.fetch()
	requireContainerEngineResult(t, out, EngineUnavailable, "engine-listener-changed", true)
	if out.verifiedIdentity.pid != f.Peers.PID+1 {
		t.Fatal("reconnect failure omitted the newly verified identity")
	}
	if got := f.seen(); !reflect.DeepEqual(got, []string{"GET /version"}) {
		t.Fatal(got)
	}
}

// treePeers is an authored process table. Each peer read of a connection
// takes the next PID of peers, and the last one repeats.
type treePeers struct {
	table map[int]treeProcess
	peers []int
	// onExecutable runs before the executable of a process is read.
	onExecutable func(pid int)
}

type treeProcess struct {
	ppid  int
	uid   int64
	start int64
	path  string
}

func (p *treePeers) PeerPID(*net.UnixConn) (int, platform.Outcome) {
	pid := p.peers[0]
	if len(p.peers) > 1 {
		p.peers = p.peers[1:]
	}
	return pid, platform.Found
}

func (p *treePeers) Identity(pid int) (platform.RawIdentity, platform.Outcome) {
	row, found := p.table[pid]
	if !found {
		return platform.RawIdentity{}, platform.Gone
	}
	return platform.RawIdentity{PPID: row.ppid, UID: row.uid, Start: time.Unix(row.start, 0)}, platform.Found
}

func (p *treePeers) Executable(pid int) ([]byte, platform.Outcome) {
	if p.onExecutable != nil {
		p.onExecutable(pid)
	}
	row, found := p.table[pid]
	if !found {
		return nil, platform.Gone
	}
	return []byte(row.path), platform.Found
}

// OrbStack's main helper accepts a connection and its child, the network
// helper, takes it over at any moment. Both are one engine.
func TestEngineIdentityFollowsTheOwnerOfTheListener(t *testing.T) {
	nativeContained(t)
	const mainHelper, networkHelper, secondHelper = 100, 101, 102
	f := newContainerEngineFixture(t)
	root := f.Project("alpha", "name: alpha\n")
	f.Registry(map[string]string{"alpha": root})
	bundle := filepath.Join(f.Home, "Engine.app", "Contents", "Frameworks", "Helper.app", "Contents")
	other := f.OtherBundle(plist("example.other.engine"))
	uid := int64(os.Getuid())
	observe := func(arrange func(*treePeers), peers ...int) ControlObservation {
		t.Helper()
		tree := &treePeers{peers: peers, table: map[int]treeProcess{
			mainHelper:    {1, uid, 1000, filepath.Join(bundle, "MacOS", "Helper")},
			networkHelper: {mainHelper, uid, 1001, filepath.Join(bundle, "Frameworks", "Network.app", "Contents", "MacOS", "Network")},
			secondHelper:  {1, uid, 1002, filepath.Join(bundle, "MacOS", "Helper")},
		}}
		if arrange != nil {
			arrange(tree)
		}
		observer := NewControlObserver(ControlObserverConfig{Home: f.Home, Getenv: f.Getenv, UID: os.Getuid(), Peers: tree, Products: []EngineProduct{testProduct}, DefaultSocket: f.DefaultSocket()})
		return observer.Observe(t.Context(), "alpha", root)
	}
	set := func(pid int, change func(*treeProcess)) func(*treePeers) {
		return func(p *treePeers) {
			row := p.table[pid]
			change(&row)
			p.table[pid] = row
		}
	}
	first := observe(nil, mainHelper)
	if first.Code != "" || !first.Binding.Verified() {
		t.Fatalf("baseline: %+v", first)
	}
	for name, test := range map[string]struct {
		arrange func(*treePeers)
		peers   []int
		same    bool
		code    string
	}{
		"handover before the first read": {nil, []int{networkHelper}, true, ""},
		"handover between the reads":     {nil, []int{mainHelper, networkHelper}, true, ""},
		"parent outside the bundle": {func(p *treePeers) {
			set(mainHelper, func(p *treeProcess) { p.ppid = 50 })(p)
			p.table[50] = treeProcess{1, uid, 900, other}
		}, []int{networkHelper}, true, ""},
		"parent of another user": {func(p *treePeers) {
			set(mainHelper, func(p *treeProcess) { p.ppid = 50 })(p)
			p.table[50] = treeProcess{1, uid + 1, 900, filepath.Join(bundle, "MacOS", "Helper")}
		}, []int{networkHelper}, true, ""},
		"engine restarted under the same PID": {set(mainHelper, func(p *treeProcess) { p.start++ }), []int{networkHelper}, false, ""},
		"engine restarted":                    {nil, []int{secondHelper}, false, ""},
		"handover to another engine process":  {nil, []int{mainHelper, secondHelper}, false, "engine-listener-changed"},
		"handover to another product":         {set(networkHelper, func(p *treeProcess) { p.path = other }), []int{mainHelper, networkHelper}, false, "engine-listener-changed"},
		"another product inside the tree":     {set(networkHelper, func(p *treeProcess) { p.path = other }), []int{networkHelper}, false, "engine-listener-unrecognised"},
		"another user inside the tree":        {set(networkHelper, func(p *treeProcess) { p.uid++ }), []int{networkHelper}, false, "engine-listener-unrecognised"},
		"connection never settles":            {nil, []int{mainHelper, networkHelper, mainHelper, networkHelper, mainHelper, networkHelper}, false, "engine-listener-changed"},
		"owner exits while it is examined": {func(p *treePeers) {
			p.onExecutable = func(pid int) {
				if pid == mainHelper {
					set(networkHelper, func(p *treeProcess) { p.ppid = 1 })(p)
				}
			}
		}, []int{networkHelper}, false, "engine-listener-changed"},
		"owner exits before the climb": {func(p *treePeers) {
			p.onExecutable = func(int) { set(networkHelper, func(p *treeProcess) { p.ppid = 1 })(p) }
		}, []int{networkHelper}, false, "engine-listener-changed"},
		"parent is gone": {func(p *treePeers) { delete(p.table, mainHelper) }, []int{networkHelper}, false, "engine-listener-changed"},
	} {
		t.Run(name, func(t *testing.T) {
			got := observe(test.arrange, test.peers...)
			if got.Code != test.code || got.Binding.Verified() != (test.code == "") || (got.Binding == first.Binding) != test.same {
				t.Fatalf("code %q, verified %v, same identity %v", got.Code, got.Binding.Verified(), got.Binding == first.Binding)
			}
		})
	}
}

// A runtime recognised by its binary name stands for itself, also inside an
// application bundle: a restart under a surviving parent is another engine.
func TestEngineRecognisedByBinaryNameIsItsOwnOwner(t *testing.T) {
	nativeContained(t)
	f := newContainerEngineFixture(t)
	root := f.Project("alpha", "name: alpha\n")
	f.Registry(map[string]string{"alpha": root})
	product := testProduct
	product.BundleID, product.BinNames = "", "synthetic-proxy"
	const bundle = "/opt/homebrew/aid-synthetic/Engine.app/Contents/MacOS/"
	observe := func(start int64) ControlObservation {
		tree := &treePeers{peers: []int{101}, table: map[int]treeProcess{
			100: {1, int64(os.Getuid()), 1000, bundle + "manager"},
			101: {100, int64(os.Getuid()), start, bundle + "synthetic-proxy"},
		}}
		return NewControlObserver(ControlObserverConfig{Home: f.Home, Getenv: f.Getenv, UID: os.Getuid(), Peers: tree, Products: []EngineProduct{product}, DefaultSocket: f.DefaultSocket()}).Observe(t.Context(), "alpha", root)
	}
	first, restarted := observe(1001), observe(1002)
	if !first.Binding.Verified() || !restarted.Binding.Verified() || first.Binding == restarted.Binding {
		t.Fatalf("codes %q and %q, same identity %v", first.Code, restarted.Code, first.Binding == restarted.Binding)
	}
}

func TestContainerEngineMissingSocketPreservesSelectedScope(t *testing.T) {
	f := newContainerEngineFixture(t)
	before := f.engine.Plan()
	f.Engine.Server.Close()
	if err := os.Remove(filepath.Join(f.Home, testProduct.Socket)); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	plan := f.engine.Plan()
	if plan.Scope != EngineUnavailable || plan.Code != "engine-socket-missing" || plan.endpoint.rule != before.endpoint.rule || plan.endpoint.context != before.endpoint.context || plan.endpoint.path != before.endpoint.path || plan.endpoint.product != before.endpoint.product || plan.endpoint.device != 0 || plan.endpoint.inode != 0 {
		t.Fatal("missing recognized socket lost its private selection facts")
	}
	requireContainerEngineResult(t, f.engine.FetchContainers(context.Background(), plan), EngineUnavailable, "engine-socket-missing", false)
	if got := f.seen(); len(got) != 0 || f.Engine.Opened() != 0 {
		t.Fatal(got)
	}
}

func TestContainerEngineRejectsBeforeAnyRequest(t *testing.T) {
	for name, test := range map[string]struct {
		arrange func(*containerEngineFixture)
		scope   string
		code    string
	}{
		"remote endpoint": {func(f *containerEngineFixture) { f.Env["DOCKER_HOST"] = "tcp://198.51.100.7:2375" }, EngineOutOfScope, "engine-endpoint-not-local-socket"},
		"socket missing": {func(f *containerEngineFixture) {
			f.Engine.Server.Close()
			if err := os.Remove(filepath.Join(f.Home, testProduct.Socket)); err != nil && !os.IsNotExist(err) {
				f.T.Fatal(err)
			}
		}, EngineUnavailable, "engine-socket-missing"},
		"unverified peer": {func(f *containerEngineFixture) { f.Peers.Outcome = platform.Failed }, EngineOutOfScope, "engine-listener-unverified"},
		"other uid":       {func(f *containerEngineFixture) { f.Peers.UID++ }, EngineOutOfScope, "engine-listener-unrecognised"},
		"other bundle": {func(f *containerEngineFixture) {
			f.Peers.Path = f.OtherBundle(plist("example.other.engine"))
		}, EngineOutOfScope, "engine-listener-unrecognised"},
		"peer restarted": {func(f *containerEngineFixture) { f.Peers.Restarted = true }, EngineUnavailable, "engine-listener-changed"},
		"peer replaced":  {func(f *containerEngineFixture) { f.Peers.Swapped = true }, EngineUnavailable, "engine-listener-changed"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newContainerEngineFixture(t)
			test.arrange(f)
			requireContainerEngineResult(t, f.fetch(), test.scope, test.code, false)
			if got := f.seen(); len(got) != 0 {
				t.Fatal(got)
			}
		})
	}
}

func TestContainerEngineRechecksSocketAfterPlanning(t *testing.T) {
	f := newContainerEngineFixture(t)
	plan := f.engine.Plan()
	f.ReplaceSocket("authored non-socket")
	requireContainerEngineResult(t, f.engine.FetchContainers(context.Background(), plan), EngineUnavailable, "engine-socket-changed", false)
	if got := f.seen(); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestContainerEngineCachedCompatibilityStillVerifiesPeer(t *testing.T) {
	f := newContainerEngineFixture(t)
	requireContainerEngineResult(t, f.fetch(), EngineLocal, "", true)
	f.Peers.Path = "/usr/bin/ssh"
	for i := 0; i < 2; i++ {
		requireContainerEngineResult(t, f.fetch(), EngineOutOfScope, "engine-listener-unrecognised", false)
	}
	if got := f.seen(); !reflect.DeepEqual(got, []string{"GET /version", inventoryRequest}) {
		t.Fatal(got)
	}
}

func TestContainerEngineConnectionCloseAndBounds(t *testing.T) {
	t.Run("version closes connection", func(t *testing.T) {
		f := newContainerEngineFixture(t)
		f.Engine.Lock()
		f.Engine.CloseAfter = true
		f.Engine.Unlock()
		requireContainerEngineResult(t, f.fetch(), EngineLocal, "", true)
		if got := f.seen(); !reflect.DeepEqual(got, []string{"GET /version", inventoryRequest}) || f.Engine.Opened() != 2 {
			t.Fatal(got, f.Engine.Opened())
		}
	})
	for _, size := range []int{maxEngineResponse, maxEngineResponse + 1} {
		t.Run(itoa(size), func(t *testing.T) {
			f := newContainerEngineFixture(t)
			f.Engine.Lock()
			f.Engine.Containers = strings.Repeat("x", size)
			f.Engine.Unlock()
			out := f.fetch()
			if size == maxEngineResponse {
				requireContainerEngineResult(t, out, EngineLocal, "", true)
				if len(out.Containers) != size {
					t.Fatal(len(out.Containers))
				}
			} else {
				requireContainerEngineResult(t, out, EngineUnavailable, "engine-response-limit", true)
			}
		})
	}
	t.Run("list deadline after cached compatibility", func(t *testing.T) {
		f := newContainerEngineFixture(t)
		requireContainerEngineResult(t, f.fetch(), EngineLocal, "", true)
		f.Engine.Lock()
		f.Engine.Delay = 250 * time.Millisecond
		f.Engine.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		requireContainerEngineResult(t, f.engine.FetchContainers(ctx, f.engine.Plan()), EngineUnavailable, "engine-deadline", true)
		if got := f.seen(); !reflect.DeepEqual(got, []string{"GET /version", inventoryRequest, inventoryRequest}) {
			t.Fatal(got)
		}
	})
	t.Run("expired context", func(t *testing.T) {
		f := newContainerEngineFixture(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		requireContainerEngineResult(t, f.engine.FetchContainers(ctx, f.engine.Plan()), EngineUnavailable, "engine-deadline", false)
		if got := f.seen(); len(got) != 0 || f.Engine.Opened() != 0 {
			t.Fatal(got)
		}
	})
}
