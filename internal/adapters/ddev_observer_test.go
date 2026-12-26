//go:build unix

package adapters

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/adapters/adapterstest"
	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/platform"
)

// Every test works on an authored home directory under /tmp and a fake engine
// socket inside it. No real registry, project or engine socket is read.

var testProduct = EngineProduct{Name: "fixture-engine", Socket: adapterstest.Socket, BundleID: adapterstest.BundleID}

type world struct {
	*adapterstest.World
	t      *testing.T
	source collect.Source
}
type item struct{ site, service, state, health, root string }

func (w *world) containers(items ...item) {
	converted := []adapterstest.Item{}
	for _, it := range items {
		converted = append(converted, adapterstest.Item{Site: it.site, Service: it.service, State: it.state, Health: it.health, Root: it.root})
	}
	w.Containers(converted...)
}

const supported = adapterstest.Supported

func write(t *testing.T, path, content string) { t.Helper(); adapterstest.Write(t, path, content) }

func newWorld(t *testing.T) *world {
	t.Helper()
	base := adapterstest.NewWorld(t)
	w := &world{World: base, t: t}
	w.source = DDEVSource(DDEVConfig{Identity: id(), Home: base.Home, Getenv: base.Getenv, UID: os.Getuid(), Peers: base.Peers, Products: []EngineProduct{testProduct}, DefaultSocket: base.DefaultSocket(), Now: func() time.Time { return at }})
	return w
}

func (w *world) collect() collect.Result {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return w.source.Collect(ctx)
}
func codes(r collect.Result) string {
	out := []string{}
	for _, d := range r.Diagnostics {
		out = append(out, d.Code)
	}
	return strings.Join(out, ",")
}
func byName(t *testing.T, r collect.Result, name string) model.Project {
	t.Helper()
	for _, p := range r.Projects {
		if p.Name == name {
			return p
		}
	}
	t.Fatalf("project %s not published: %+v", name, r.Projects)
	return model.Project{}
}
func reason(p model.Project) string {
	if p.StateReason == nil {
		return ""
	}
	return *p.StateReason
}

func TestDDEVEmptyRegistryIsSuccessfulEmpty(t *testing.T) {
	nativeContained(t)
	w := newWorld(t)
	out := w.collect()
	if out.Availability != model.OK || !out.Complete || len(out.Projects) != 0 || out.Projects == nil || codes(out) != "engine-selected-by-configured-context" {
		t.Fatalf("%+v", out)
	}
	if out.Metadata == nil || *out.Metadata.Version != "v1.25.4" {
		t.Fatal(out.Metadata)
	}
	// Exactly the two allowlisted requests, on one connection.
	seen := w.Engine.Seen()
	if len(seen) != 2 || seen[0] != "GET /version" || seen[1] != "GET "+containersPath || w.Engine.Opened() != 1 {
		t.Fatal(seen)
	}
	query, err := url.ParseQuery(strings.SplitN(containersPath, "?", 2)[1])
	if err != nil || query.Get("all") != "true" || query.Get("filters") != `{"label":["com.ddev.platform=ddev"]}` || len(query) != 2 {
		t.Fatal(query, err)
	}
	// The compatibility answer is kept for the same listener: one request next.
	w.collect()
	if seen = w.Engine.Seen(); len(seen) != 3 || seen[2] != "GET "+containersPath {
		t.Fatal(seen)
	}
}

func TestDDEVStatesFollowTheMapping(t *testing.T) {
	nativeContained(t)
	w := newWorld(t)
	plain := "name: x\n"
	roots := map[string]string{}
	for _, name := range []string{"running", "paused", "stopped", "starting", "mixed", "unhealthy", "restarting", "nodb", "nodb-override", "replaced", "weblost", "dockerpaused", "duplicate", "nohealth", "bare"} {
		roots[name] = w.Project(name, plain)
	}
	write(t, filepath.Join(roots["nodb"], ".ddev", "config.yaml"), "omit_containers: [db]\n")
	write(t, filepath.Join(roots["nodb-override"], ".ddev", "config.local.yaml"), "Omit_Containers:\n  - ddev-ssh-agent\n  - db\n")
	write(t, filepath.Join(roots["replaced"], ".ddev", "config.zz.yml"), "override_config: true\nomit_containers: []\n")
	roots["missing"] = filepath.Join(w.Home, "work", "missing")
	roots["unconfigured"] = filepath.Join(w.Home, "elsewhere", "unconfigured")
	if err := os.MkdirAll(roots["unconfigured"], 0o700); err != nil {
		t.Fatal(err)
	}
	w.Registry(roots)
	pair := func(site, state, health string) []item {
		return []item{{site, "web", state, health, roots[site]}, {site, "db", state, health, roots[site]}}
	}
	items := append(pair("running", "running", "healthy"), pair("paused", "exited", "unhealthy")...)
	items = append(items, pair("starting", "running", "starting")...)
	items = append(items, pair("unhealthy", "running", "unhealthy")...)
	items = append(items, pair("restarting", "restarting", "starting")...)
	items = append(items, pair("dockerpaused", "paused", "healthy")...)
	items = append(items,
		item{"mixed", "web", "running", "starting", roots["mixed"]}, item{"mixed", "db", "running", "healthy", roots["mixed"]},
		item{"nodb", "web", "running", "healthy", roots["nodb"]},
		item{"nodb-override", "web", "exited", "none", roots["nodb-override"]},
		item{"replaced", "web", "running", "healthy", roots["replaced"]},
		item{"weblost", "db", "running", "healthy", roots["weblost"]},
		item{"duplicate", "web", "running", "healthy", roots["duplicate"]}, item{"duplicate", "web", "exited", "none", roots["duplicate"]}, item{"duplicate", "db", "running", "healthy", roots["duplicate"]},
		item{"nohealth", "web", "running", "", roots["nohealth"]}, item{"nohealth", "db", "running", "", roots["nohealth"]},
		// A service without a health check counts as healthy when it runs.
		item{"bare", "web", "running", "none", roots["bare"]}, item{"bare", "db", "running", "none", roots["bare"]},
		// Other services never enter the status.
		item{"running", "solr", "exited", "none", roots["running"]},
	)
	w.containers(items...)
	out := w.collect()
	want := map[string][3]string{ // state, reason, derived DDEV word
		"running":       {"running", "", "running"},
		"bare":          {"running", "", "running"},
		"paused":        {"paused", "", "paused"},
		"stopped":       {"stopped", "", "stopped"},
		"starting":      {"unknown", "starting", "starting"},
		"mixed":         {"unknown", "unhealthy", "unhealthy"},
		"unhealthy":     {"unknown", "unhealthy", "unhealthy"},
		"restarting":    {"unknown", "restarting", "restarting"},
		"nodb":          {"running", "", "running"},
		"nodb-override": {"paused", "", "paused"},
		"weblost":       {"unknown", "unhealthy", "unhealthy"},
		"missing":       {"unknown", "project-directory-missing", "project directory missing"},
		"unconfigured":  {"unknown", "config-missing", ".ddev/config.yaml missing"},
		"replaced":      {"unknown", "db-omission-undetermined", ""},
		"dockerpaused":  {"unknown", "container-state-unmapped", ""},
		"duplicate":     {"unknown", "container-duplicate", ""},
		"nohealth":      {"unknown", "health-unavailable", ""},
	}
	if len(out.Projects) != len(want) {
		t.Fatalf("%d projects: %+v", len(out.Projects), out.Projects)
	}
	for name, expected := range want {
		p := byName(t, out, name)
		if p.State != expected[0] || reason(p) != expected[1] || p.ReportedState != expected[2] {
			t.Errorf("%s: state %q reason %q word %q", name, p.State, reason(p), p.ReportedState)
		}
		// Only a state that came from the engine makes the record local.
		locality := "verified-local"
		if expected[2] == "" || expected[1] == "project-directory-missing" || expected[1] == "config-missing" {
			locality = "unverified"
		}
		if p.Root != roots[name] || len(p.URLs) != 0 || p.URLs == nil || p.Locality != locality || p.Coverage != "derived-registry-engine" || p.SourceID != "ddev" || len(p.ID) != 64 {
			t.Errorf("%s: %+v", name, p)
		}
	}
	// Four records could not be decided, so the source is partial.
	if out.Availability != model.Partial || out.Complete || !strings.Contains(codes(out), "ddev-partial-inventory") {
		t.Fatal(out.Availability, codes(out))
	}
	encoded, _ := json.Marshal(out)
	for _, leaked := range []string{"never-published", "secret.label", "0123456789abcdef", "never-read"} {
		if strings.Contains(string(encoded), leaked) {
			t.Fatal("unexpected field published:", leaked)
		}
	}
}

func TestDDEVDecidedRecordsKeepTheSourceComplete(t *testing.T) {
	nativeContained(t)
	w := newWorld(t)
	roots := map[string]string{"up": w.Project("up", "name: up\n"), "starting": w.Project("starting", ""), "gone": filepath.Join(w.Home, "work", "gone")}
	w.Registry(roots)
	w.containers(item{"up", "web", "running", "healthy", roots["up"]}, item{"up", "db", "running", "healthy", roots["up"]}, item{"starting", "web", "running", "starting", roots["starting"]}, item{"starting", "db", "running", "starting", roots["starting"]})
	out := w.collect()
	// DDEV's own words (starting, a missing directory) are complete observations.
	if out.Availability != model.OK || !out.Complete || len(out.Projects) != 3 {
		t.Fatalf("%v %s %+v", out.Availability, codes(out), out.Projects)
	}
	if reason(byName(t, out, "gone")) != "project-directory-missing" || byName(t, out, "starting").State != "unknown" {
		t.Fatal(out.Projects)
	}
	// The registry was not changed by the read.
	data, _ := os.ReadFile(filepath.Join(w.Home, ".ddev", "project_list.yaml"))
	if !strings.Contains(string(data), "gone:") {
		t.Fatal("registry entry removed")
	}
}

func TestDDEVIdentityConflictsAndEngineOnlyProjects(t *testing.T) {
	nativeContained(t)
	w := newWorld(t)
	roots := map[string]string{"alpha": w.Project("alpha", ""), "beta": w.Project("beta", ""), "twin-a": w.Project("twin", ""), "gamma": w.Project("gamma", "")}
	roots["twin-b"] = roots["twin-a"]
	w.Registry(roots)
	loose := filepath.Join(w.Home, "work", "loose")
	w.containers(
		// alpha's container claims another directory.
		item{"alpha", "web", "running", "healthy", filepath.Join(w.Home, "work", "moved")}, item{"alpha", "db", "running", "healthy", filepath.Join(w.Home, "work", "moved")},
		// beta's directory is also used under another name.
		item{"renamed", "web", "running", "healthy", roots["beta"]}, item{"renamed", "db", "running", "healthy", roots["beta"]},
		item{"gamma", "web", "running", "healthy", roots["gamma"]}, item{"gamma", "db", "running", "healthy", roots["gamma"]},
		// Unregistered: listed only with a running web container.
		item{"loose", "web", "running", "healthy", loose}, item{"loose", "db", "running", "healthy", loose},
		item{"loose-mixed", "web", "running", "healthy", loose + "-mixed"},
		item{"loose-paused", "web", "exited", "none", loose + "-paused"}, item{"loose-paused", "db", "exited", "none", loose + "-paused"},
		item{"loose-db", "db", "running", "healthy", loose + "-db"},
		item{"bad\x01name", "web", "running", "healthy", loose + "-bad"},
	)
	out := w.collect()
	for _, name := range []string{"alpha", "beta", "twin-a", "twin-b"} {
		if p := byName(t, out, name); reason(p) != "identity-conflict" || p.Locality != "unverified" || p.State != "unknown" {
			t.Errorf("%s: %+v", name, p)
		}
	}
	if p := byName(t, out, "gamma"); p.State != "running" || p.Locality != "verified-local" {
		t.Error(p)
	}
	if p := byName(t, out, "loose"); p.State != "running" || p.Coverage != "engine-only" || p.Root != loose {
		t.Error(p)
	}
	// Web and db differ and an unregistered project's files are never read.
	if p := byName(t, out, "loose-mixed"); reason(p) != "db-omission-undetermined" || p.Coverage != "engine-only" || p.Locality != "unverified" {
		t.Error(p)
	}
	for _, p := range out.Projects {
		if p.Name == "renamed" || p.Name == "loose-paused" || p.Name == "loose-db" || strings.HasPrefix(p.Name, "bad") {
			t.Error("published:", p.Name)
		}
	}
	if out.Availability != model.Partial {
		t.Fatal(out.Availability)
	}
}

func TestDDEVEngineUnavailableKeepsRegistryWithUnknownState(t *testing.T) {
	nativeContained(t)
	for name, test := range map[string]struct {
		arrange func(*world)
		code    string
	}{
		"socket missing":     {func(w *world) { w.Engine.Server.Close(); os.Remove(filepath.Join(w.Home, testProduct.Socket)) }, "engine-socket-missing"},
		"http error":         {func(w *world) { w.Engine.Status = http.StatusInternalServerError }, "engine-http-error"},
		"redirect":           {func(w *world) { w.Engine.Status = http.StatusFound }, "engine-http-error"},
		"old api":            {func(w *world) { w.Engine.Version = `{"ApiVersion":"1.40","MinAPIVersion":"1.24"}` }, "engine-api-unsupported"},
		"inverted api range": {func(w *world) { w.Engine.Version = `{"ApiVersion":"1.50","MinAPIVersion":"1.55"}` }, "engine-api-unsupported"},
		"version malformed":  {func(w *world) { w.Engine.Version = `<html>` }, "engine-api-unsupported"},
		"list malformed":     {func(w *world) { w.Engine.Containers = `{"message":"no"}` }, "engine-response-invalid"},
		"list null":          {func(w *world) { w.Engine.Containers = `null` }, "engine-response-invalid"},
		"list oversized":     {func(w *world) { w.Engine.Containers = `["` + strings.Repeat("x", maxEngineResponse) + `"]` }, "engine-response-limit"},
		"too many":           {func(w *world) { w.Engine.Containers = "[" + strings.Repeat("{},", MaxEngineContainers) + "{}]" }, "engine-response-limit"},
		"deadline":           {func(w *world) { w.Engine.Delay = 3 * time.Second }, "engine-deadline"},
		"selection missing":  {func(w *world) { os.RemoveAll(filepath.Join(w.Home, ".docker", "contexts")) }, "engine-selection-unreadable"},
		"config malformed":   {func(w *world) { write(w.t, filepath.Join(w.Home, ".docker", "config.json"), "{") }, "engine-selection-unreadable"},
		"listener restarted": {func(w *world) { w.Peers.Restarted = true }, "engine-listener-changed"},
		"listener swapped":   {func(w *world) { w.Peers.Swapped = true }, "engine-listener-changed"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			root := w.Project("kept", "")
			w.Registry(map[string]string{"kept": root})
			w.containers(item{"kept", "web", "running", "healthy", root}, item{"kept", "db", "running", "healthy", root})
			if first := w.collect(); first.Availability != model.OK || byName(t, first, "kept").State != "running" {
				t.Fatal(first.Availability, codes(first))
			}
			w.Engine.Lock()
			test.arrange(w)
			w.Engine.Unlock()
			if strings.HasPrefix(test.code, "engine-api") || name == "version malformed" {
				// Compatibility is asked again only for another listener.
				w.Peers.PID++
			}
			before := len(w.Engine.Seen())
			out := w.collect()
			if name == "redirect" || name == "http error" {
				// One request was answered; nothing followed it.
				if seen := w.Engine.Seen(); len(seen) != before+1 {
					t.Fatal(seen)
				}
			}
			p := byName(t, out, "kept")
			// Engine absence never means stopped, and no earlier state survives.
			if out.Availability != model.Partial || out.Complete || !strings.Contains(codes(out), test.code) || p.State != "unknown" || reason(p) != "engine-unavailable" || p.ReportedState != "" || p.Locality != "unverified" || p.Coverage != "registry-only" {
				t.Fatalf("%v %s %+v", out.Availability, codes(out), p)
			}
		})
	}
}

func TestDDEVOutOfScopeEndpointsGetNoRequest(t *testing.T) {
	nativeContained(t)
	for name, test := range map[string]struct {
		arrange   func(*world)
		code      string
		connected bool
	}{
		"tcp host":            {func(w *world) { w.Env["DOCKER_HOST"] = "tcp://198.51.100.7:2375" }, "engine-endpoint-not-local-socket", false},
		"ssh host":            {func(w *world) { w.Env["DOCKER_HOST"] = "ssh://user@remote.example" }, "engine-endpoint-not-local-socket", false},
		"blank host":          {func(w *world) { w.Env["DOCKER_HOST"] = " " }, "engine-endpoint-not-local-socket", false},
		"unix without path":   {func(w *world) { w.Env["DOCKER_HOST"] = "unix://" }, "engine-endpoint-not-local-socket", false},
		"unix with query":     {func(w *world) { w.Env["DOCKER_HOST"] = "unix://" + filepath.Join(w.Home, testProduct.Socket) + "?x=1" }, "engine-endpoint-not-local-socket", false},
		"remote context":      {func(w *world) { w.Context("fixture", "tcp://198.51.100.7:2376") }, "engine-endpoint-not-local-socket", false},
		"other socket":        {func(w *world) { w.Context("fixture", "unix://"+filepath.Join(w.Home, "forward.sock")) }, "engine-socket-unrecognised", false},
		"missing elsewhere":   {func(w *world) { w.Env["DOCKER_HOST"] = "unix://" + filepath.Join(w.Home, "absent", "engine.sock") }, "engine-socket-unrecognised", false},
		"regular file":        {func(w *world) { w.ReplaceSocket("not a socket") }, "engine-socket-not-owned", false},
		"listener other uid":  {func(w *world) { w.Peers.UID++ }, "engine-listener-unrecognised", true},
		"listener unknown":    {func(w *world) { w.Peers.Outcome = platform.Failed }, "engine-listener-unverified", true},
		"forwarder":           {func(w *world) { w.Peers.Path = "/usr/bin/ssh" }, "engine-listener-unrecognised", true},
		"other bundle":        {func(w *world) { w.Peers.Path = w.OtherBundle(plist("example.other.engine")) }, "engine-listener-unrecognised", true},
		"longer identifier":   {func(w *world) { w.Peers.Path = w.OtherBundle(plist(testProduct.BundleID + ".helper")) }, "engine-listener-unrecognised", true},
		"prefixed identifier": {func(w *world) { w.Peers.Path = w.OtherBundle(plist("not" + testProduct.BundleID)) }, "engine-listener-unrecognised", true},
		"identifier elsewhere": {func(w *world) {
			w.Peers.Path = w.OtherBundle(adapterstest.BinaryPlist([2]string{"CFBundleIdentifier", "example.other.engine"}, [2]string{"Comment", testProduct.BundleID}, [2]string{testProduct.BundleID, "CFBundleIdentifier"}))
		}, "engine-listener-unrecognised", true},
		"raw text plist": {func(w *world) {
			w.Peers.Path = w.OtherBundle([]byte("bplist00 CFBundleIdentifier\x00" + testProduct.BundleID + "\x00"))
		}, "engine-listener-unrecognised", true},
		"truncated plist":  {func(w *world) { w.Peers.Path = w.OtherBundle(plist(testProduct.BundleID)[:40]) }, "engine-listener-unrecognised", true},
		"outside contents": {func(w *world) { w.Peers.Path = filepath.Join(w.Home, "Engine.app", "tool") }, "engine-listener-unrecognised", true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			root := w.Project("kept", "")
			w.Registry(map[string]string{"kept": root})
			test.arrange(w)
			for cycle := 0; cycle < 3; cycle++ {
				out := w.collect()
				if out.Availability != model.OutOfScope || len(out.Projects) != 0 || codes(out) != test.code {
					t.Fatalf("%v %s %+v", out.Availability, codes(out), out.Projects)
				}
			}
			// No request is ever sent, and a refused listener is connected to
			// once, not once per cycle.
			wantConnections := 0
			if test.connected {
				wantConnections = 1
			}
			if opened := w.Engine.Opened(); len(w.Engine.Seen()) != 0 || opened != wantConnections {
				t.Fatal(w.Engine.Seen(), opened)
			}
		})
	}
}

func plist(identifier string) []byte {
	return adapterstest.BinaryPlist([2]string{"CFBundleName", "Other"}, [2]string{"CFBundleIdentifier", identifier})
}

func TestBundleIdentifierIsReadExactly(t *testing.T) {
	long := "example." + strings.Repeat("segment.", 20) + "engine"
	for name, test := range map[string]struct {
		data []byte
		want string
		ok   bool
	}{
		"binary":           {plist("example.fixture.engine"), "example.fixture.engine", true},
		"binary long":      {plist(long), long, true},
		"binary other":     {adapterstest.BinaryPlist([2]string{"CFBundleName", "x"}), "", false},
		"xml":              {[]byte(`<?xml version="1.0"?><plist version="1.0"><dict><key>CFBundleName</key><string>x</string><key>CFBundleIdentifier</key><string>example.fixture.engine</string></dict></plist>`), "example.fixture.engine", true},
		"xml nested":       {[]byte(`<plist><dict><key>Other</key><dict><key>CFBundleIdentifier</key><string>example.fixture.engine</string></dict></dict></plist>`), "", false},
		"xml not text":     {[]byte(`<plist><dict><key>CFBundleIdentifier</key><array><string>example.fixture.engine</string></array></dict></plist>`), "", false},
		"xml after nested": {[]byte(`<plist><dict><key>Other</key><array><string>a</string></array><key>CFBundleIdentifier</key><string>example.fixture.engine</string></dict></plist>`), "example.fixture.engine", true},
		"xml duplicate":    {[]byte(`<plist><dict><key>CFBundleIdentifier</key><string>example.fixture.engine</string><key>CFBundleIdentifier</key><string>example.other</string></dict></plist>`), "", false},
		"xml array root":   {[]byte(`<plist><array><key>CFBundleIdentifier</key><string>example.fixture.engine</string></array></plist>`), "", false},
		"xml truncated":    {[]byte(`<plist><dict><key>CFBundleIdentifier</key><string>example.fixture.engine</string>`), "", false},
		"xml stray text":   {[]byte(`<plist><dict><key>X</key><array><key/>CFBundleIdentifier</array><string>example.fixture.engine</string></dict></plist>`), "", false},
		"xml text in dict": {[]byte(`<plist><dict>CFBundleIdentifier<string>example.fixture.engine</string></dict></plist>`), "", false},
		"xml no key":       {[]byte(`<plist><dict><string>example.fixture.engine</string></dict></plist>`), "", false},
		"xml trailing":     {[]byte(`<plist><dict><key>CFBundleIdentifier</key><string>example.fixture.engine</string></dict></plist><plist/>`), "", false},
		"xml mismatched":   {[]byte(`<plist><dict><key>CFBundleIdentifier</key><string>example.fixture.engine</key></dict></plist>`), "", false},
		"binary duplicate": {adapterstest.BinaryPlist([2]string{"CFBundleIdentifier", "example.fixture.engine"}, [2]string{"CFBundleIdentifier", "example.other"}), "", false},
		"empty":            {nil, "", false},
		"header only":      {[]byte("bplist00"), "", false},
		"bad offsets":      {append([]byte("bplist00"), make([]byte, 40)...), "", false},
	} {
		got, ok := bundleIdentifier(test.data)
		if got != test.want || ok != test.ok {
			t.Errorf("%s: %q %v", name, got, ok)
		}
	}
	// Many entries that all point at one long key are compared, not decoded:
	// the reader's work stays proportional to the file.
	started := time.Now()
	if _, ok := bundleIdentifier(repeatedKeyPlist(16000)); ok || time.Since(started) > 500*time.Millisecond {
		t.Fatal("repeated key", ok, time.Since(started))
	}
	// No prefix of a valid list makes the reader read out of bounds.
	whole := plist("example.fixture.engine")
	for cut := range whole {
		bundleIdentifier(whole[:cut])
		damaged := append([]byte(nil), whole...)
		damaged[cut] ^= 0xff
		bundleIdentifier(damaged)
	}
}

// repeatedKeyPlist is a binary property list whose dictionary entries all
// reference one long UTF-16 key and one value.
func repeatedKeyPlist(entries int) []byte {
	key := []byte{0x6f, 0x11, byte(entries >> 8), byte(entries)}
	key = append(key, make([]byte, 2*entries)...)
	dictionary := []byte{0xdf, 0x11, byte(entries >> 8), byte(entries)}
	for i := 0; i < 2*entries; i++ {
		dictionary = append(dictionary, 1)
	}
	out := []byte("bplist00")
	offsets := []int{len(out), len(out) + len(dictionary)}
	out = append(append(out, dictionary...), key...)
	table := len(out)
	for _, offset := range offsets {
		out = append(out, byte(offset>>24), byte(offset>>16), byte(offset>>8), byte(offset))
	}
	trailer := make([]byte, 32)
	trailer[6], trailer[7], trailer[15] = 4, 1, 2
	trailer[28], trailer[29], trailer[30], trailer[31] = byte(table>>24), byte(table>>16), byte(table>>8), byte(table)
	return append(out, trailer...)
}

// The engine's time is what the source has left minus a reserve, even when
// the reads before it were slow, so the partial result is still returned
// before the source's deadline.
func TestEngineBudgetAccountsForSlowSetup(t *testing.T) {
	nativeContained(t)
	w := newWorld(t)
	root := w.Project("kept", "")
	w.Registry(map[string]string{"kept": root})
	w.Engine.Lock()
	w.Engine.Delay = 3 * time.Second
	w.Engine.Unlock()
	slow := func(key string) string {
		if key == "DOCKER_HOST" {
			time.Sleep(300 * time.Millisecond)
		}
		return w.Getenv(key)
	}
	source := DDEVSource(DDEVConfig{Identity: id(), Home: w.Home, Getenv: slow, UID: os.Getuid(), Peers: w.Peers, Products: []EngineProduct{testProduct}, DefaultSocket: w.DefaultSocket(), EngineBudget: 2 * time.Second, PublishReserve: 600 * time.Millisecond})
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	out := source.Collect(ctx)
	if ctx.Err() != nil {
		t.Fatal("the source's deadline passed before the result")
	}
	if out.Availability != model.Partial || !strings.Contains(codes(out), "engine-deadline") || reason(byName(t, out, "kept")) != "engine-unavailable" {
		t.Fatal(out.Availability, codes(out))
	}
	// With no time left for the engine, nothing is connected to.
	before := w.Engine.Opened()
	ctx, cancel = context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()
	if out = source.Collect(ctx); out.Availability != model.Partial || !strings.Contains(codes(out), "engine-deadline") || w.Engine.Opened() != before {
		t.Fatal(out.Availability, codes(out), w.Engine.Opened(), before)
	}
}

func TestDDEVSelectionOrderAndEndpointChange(t *testing.T) {
	nativeContained(t)
	w := newWorld(t)
	socket := "unix://" + filepath.Join(w.Home, testProduct.Socket)
	rule := func() string {
		out := w.collect()
		for _, d := range out.Diagnostics {
			if strings.HasPrefix(d.Code, "engine-selected-by-") {
				return strings.TrimPrefix(d.Code, "engine-selected-by-") + "/" + string(out.Availability)
			}
		}
		return codes(out) + "/" + string(out.Availability)
	}
	if got := rule(); got != "configured-context/ok" {
		t.Fatal(got)
	}
	// DOCKER_CONTEXT wins over the configured context.
	w.Context("other", "tcp://198.51.100.7:2375")
	w.Env["DOCKER_CONTEXT"] = "other"
	if got := rule(); got != "engine-endpoint-not-local-socket/out-of-scope" {
		t.Fatal(got)
	}
	// DOCKER_HOST wins over DOCKER_CONTEXT.
	w.Env["DOCKER_HOST"] = socket
	if got := rule(); got != "docker-host-variable/ok" {
		t.Fatal(got)
	}
	delete(w.Env, "DOCKER_HOST")
	w.Env["DOCKER_CONTEXT"] = "fixture"
	if got := rule(); got != "docker-context-variable/ok" {
		t.Fatal(got)
	}
	// A context named default, and no configuration at all, use the default
	// socket, which is not a recognised location here.
	w.Env["DOCKER_CONTEXT"] = "default"
	if got := rule(); got != "engine-socket-unrecognised/out-of-scope" {
		t.Fatal(got)
	}
	delete(w.Env, "DOCKER_CONTEXT")
	os.Remove(filepath.Join(w.Home, ".docker", "config.json"))
	// With no explicit config and no default socket, auto-detection finds the recognised local socket.
	if got := rule(); got != "auto-detected/ok" {
		t.Fatal(got)
	}
	// The default socket may be a link to the product's socket.
	if err := os.MkdirAll(filepath.Join(w.Home, "var", "run"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(w.Home, testProduct.Socket), filepath.Join(w.Home, "var", "run", "docker.sock")); err != nil {
		t.Fatal(err)
	}
	if got := rule(); got != "default-endpoint/ok" {
		t.Fatal(got)
	}
	// DOCKER_CONFIG relocates the configuration directory.
	write(t, filepath.Join(w.Home, "elsewhere", "config.json"), `{"currentContext":"moved"}`)
	body, _ := json.Marshal(map[string]any{"Endpoints": map[string]any{"docker": map[string]any{"Host": socket}}})
	write(t, filepath.Join(w.Home, "elsewhere", "contexts", "meta", adapterstest.ContextDirectory("moved"), "meta.json"), string(body))
	w.Env["DOCKER_CONFIG"] = filepath.Join(w.Home, "elsewhere")
	if got := rule(); got != "configured-context/ok" {
		t.Fatal(got)
	}
	// A symbolic link to the recognised socket is the same endpoint.
	if err := os.Symlink(filepath.Join(w.Home, testProduct.Socket), filepath.Join(w.Home, "link.sock")); err != nil {
		t.Fatal(err)
	}
	w.Env["DOCKER_HOST"] = "unix://" + filepath.Join(w.Home, "link.sock")
	if got := rule(); got != "docker-host-variable/ok" {
		t.Fatal(got)
	}
}

func TestDDEVRefusedListenerIsRetriedOnlyAfterTheSocketChanges(t *testing.T) {
	nativeContained(t)
	w := newWorld(t)
	w.Peers.Path = "/usr/bin/ssh"
	for cycle := 0; cycle < 2; cycle++ {
		if out := w.collect(); out.Availability != model.OutOfScope {
			t.Fatal(out.Availability)
		}
	}
	// The product starts and recreates its socket: a new file identity.
	w.Peers.Path = filepath.Join(w.Home, "Engine.app", "Contents", "MacOS", "engine")
	if out := w.collect(); out.Availability != model.OutOfScope {
		t.Fatal("verdict dropped without an endpoint change")
	}
	w.ResetEngine()
	if out := w.collect(); out.Availability != model.OK {
		t.Fatal(out.Availability, codes(out))
	}
}

func TestDDEVConnectionCloseRepeatsTheListenerChecks(t *testing.T) {
	nativeContained(t)
	w := newWorld(t)
	w.Engine.CloseAfter = true
	out := w.collect()
	if out.Availability != model.OK || w.Engine.Opened() != 2 || len(w.Engine.Seen()) != 2 {
		t.Fatal(out.Availability, codes(out), w.Engine.Seen())
	}
}

func TestDDEVRegistryFailuresAreUnavailable(t *testing.T) {
	for name, test := range map[string]struct {
		content *string
		code    string
	}{
		"missing":   {nil, "registry-missing"},
		"sequence":  {model.Pointer("- a\n- b\n"), "registry-invalid"},
		"scalar":    {model.Pointer("just text\n"), "registry-invalid"},
		"syntax":    {model.Pointer("a: [\n"), "registry-invalid"},
		"alias":     {model.Pointer("a: &x\n  approot: /fixture/a\nb: *x\n"), "registry-invalid"},
		"duplicate": {model.Pointer("a:\n  approot: /fixture/a\na:\n  approot: /fixture/b\n"), "registry-invalid"},
		"flat":      {model.Pointer("a: /fixture/a\n"), "registry-invalid"},
		"oversized": {model.Pointer("a:\n  approot: /fixture/" + strings.Repeat("x", MaxRegistryBytes) + "\n"), "registry-limit"},
		"too many":  {model.Pointer(many(MaxRegistryEntries + 1)), "registry-limit"},
		"too deep":  {model.Pointer("a:\n  approot: /fixture/a\n  deep: " + strings.Repeat("[", 20) + strings.Repeat("]", 20) + "\n"), "registry-invalid"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			path := filepath.Join(w.Home, ".ddev", "project_list.yaml")
			if test.content == nil {
				os.Remove(path)
			} else {
				write(t, path, *test.content)
			}
			out := w.collect()
			if out.Availability != model.Unavailable || codes(out) != test.code || len(out.Projects) != 0 {
				t.Fatalf("%v %s", out.Availability, codes(out))
			}
			// The engine is not contacted in a cycle without a registry.
			if len(w.Engine.Seen()) != 0 || w.Engine.Opened() != 0 {
				t.Fatal(w.Engine.Seen())
			}
		})
	}
}
func many(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		b.WriteString("p" + strings.Repeat("x", i%7) + string(rune('a'+i%26)) + "-" + itoa(i) + ":\n  approot: /fixture/p" + itoa(i) + "\n")
	}
	return b.String()
}
func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	out := ""
	for ; i > 0; i /= 10 {
		out = string(rune('0'+i%10)) + out
	}
	return out
}

func TestDDEVRegistryBoundAndUnusableEntries(t *testing.T) {
	nativeContained(t)
	w := newWorld(t)
	write(t, filepath.Join(w.Home, ".ddev", "project_list.yaml"), many(MaxRegistryEntries))
	if out := w.collect(); out.Availability != model.OK || len(out.Projects) != MaxRegistryEntries {
		t.Fatal(out.Availability, len(out.Projects), codes(out))
	}
	good := w.Project("good", "")
	write(t, filepath.Join(w.Home, ".ddev", "project_list.yaml"), "good:\n  approot: "+good+"\n  used_host_ports: [\"55001\"]\nrelative:\n  approot: work/relative\nnoroot:\n  used_host_ports: []\n\"ctl\\x01\":\n  approot: /fixture/ctl\n")
	out := w.collect()
	if out.Availability != model.Partial || len(out.Projects) != 1 || byName(t, out, "good").State != "stopped" || !strings.Contains(codes(out), "ddev-partial-inventory") {
		t.Fatalf("%v %s %+v", out.Availability, codes(out), out.Projects)
	}
}

func TestDDEVVersionGateAndGlobalOmission(t *testing.T) {
	nativeContained(t)
	w := newWorld(t)
	root := w.Project("webonly", "")
	w.Registry(map[string]string{"webonly": root})
	w.containers(item{"webonly", "web", "running", "healthy", root})
	global := filepath.Join(w.Home, ".ddev", "global_config.yaml")
	// Not omitted anywhere: web running and db stopped is unhealthy.
	if p := byName(t, w.collect(), "webonly"); reason(p) != "unhealthy" {
		t.Fatal(p)
	}
	write(t, global, "omit_containers: [db, ddev-ssh-agent]\nlast_started_version: v1.25.4\n")
	if out := w.collect(); out.Availability != model.OK || byName(t, out, "webonly").State != "running" {
		t.Fatal(out.Availability, codes(out))
	}
	// A reviewed release carries no version notice.
	write(t, global, "omit_containers: [db]\nlast_started_version: v1.25.6\n")
	if out := w.collect(); out.Availability != model.OK || !out.Complete || strings.Contains(codes(out), "ddev-version") || byName(t, out, "webonly").State != "running" {
		t.Fatal(out.Availability, codes(out))
	}
	// Newer DDEV version above the supported floor: stays OK with an informational warning.
	write(t, global, "omit_containers: [db]\nlast_started_version: v1.26.0\n")
	out := w.collect()
	if out.Availability != model.OK || !strings.Contains(codes(out), "ddev-version-untested") || byName(t, out, "webonly").State != "running" || *out.Metadata.Version != "v1.26.0" {
		t.Fatal(out.Availability, codes(out))
	}
	// Version below the minimum supported floor degrades to partial.
	write(t, global, "omit_containers: [db]\nlast_started_version: v1.22.0\n")
	out = w.collect()
	if out.Availability != model.Partial || !strings.Contains(codes(out), "ddev-version-unverified") || byName(t, out, "webonly").State != "running" || *out.Metadata.Version != "v1.22.0" {
		t.Fatal(out.Availability, codes(out))
	}
	// A version text beyond the bound is not published.
	write(t, global, "omit_containers: [db]\nlast_started_version: v1.25.4-"+strings.Repeat("9", 60)+"\n")
	if out = w.collect(); out.Metadata != nil || !strings.Contains(codes(out), "ddev-version-unverified") {
		t.Fatal(out.Metadata, codes(out))
	}
	// Without a readable global configuration the omission is undetermined.
	for _, content := range []string{"", "omit_containers: {a: b}\n", "- list\n"} {
		if content == "" {
			os.Remove(global)
		} else {
			write(t, global, content)
		}
		out = w.collect()
		if out.Availability != model.Partial || !strings.Contains(codes(out), "ddev-version-unverified") || reason(byName(t, out, "webonly")) != "db-omission-undetermined" || out.Metadata != nil {
			t.Fatalf("%q: %v %s", content, out.Availability, codes(out))
		}
	}
}

func TestDDEVRegistryLocationFollowsRelocationVariable(t *testing.T) {
	nativeContained(t)
	w := newWorld(t)
	root := w.Project("moved", "")
	write(t, filepath.Join(w.Home, "config", "ddev", "project_list.yaml"), "moved:\n  approot: "+root+"\n")
	write(t, filepath.Join(w.Home, "config", "ddev", "global_config.yaml"), "last_started_version: v1.25.4\n")
	w.Env["DDEV_XDG_CONFIG_HOME"] = filepath.Join(w.Home, "config")
	if out := w.collect(); out.Availability != model.OK || byName(t, out, "moved").State != "stopped" {
		t.Fatal(out.Availability, codes(out))
	}
	if DDEVGlobalDirectory("/fixture/home", func(string) string { return "~/relocated" }) != "/fixture/home/relocated/ddev" {
		t.Fatal("tilde not expanded")
	}
	if DDEVGlobalDirectory("/fixture/home", func(string) string { return "~" }) != "/fixture/home/ddev" {
		t.Fatal("bare tilde not expanded")
	}
	if got := DDEVGlobalDirectory("/fixture/home", func(string) string { return "~other/dir" }); got != "~other/dir/ddev" {
		t.Fatalf("foreign tilde prefix was rewritten: %q", got)
	}
}

func TestDDEVCancellationIsPrompt(t *testing.T) {
	nativeContained(t)
	w := newWorld(t)
	w.Engine.Delay = 5 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan collect.Result, 1)
	started := time.Now()
	go func() { done <- w.source.Collect(ctx) }()
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case out := <-done:
		if time.Since(started) > 2*time.Second || !strings.Contains(codes(out), "engine-deadline") {
			t.Fatal(time.Since(started), codes(out))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("collection did not stop")
	}
}

func TestDDEVSourceDisabledWithoutListenerIdentification(t *testing.T) {
	for reason, want := range map[string]model.Availability{platform.UnsupportedPlatform: model.Unsupported, "native-bridge-not-built": model.Unavailable} {
		spec := DDEVSource(DDEVConfig{Identity: id(), Home: "/fixture/home", PeersReason: reason}).Spec()
		if spec.Disabled != want || spec.Reason != reason || spec.ID != "ddev" || spec.Interval != 30*time.Second {
			t.Fatal(spec)
		}
	}
}

func TestOverrideFilesAndOmissionEdges(t *testing.T) {
	w := newWorld(t)
	root := w.Project("edges", "omit_containers: db\n")
	if omitted, determined := databaseOmitted(root, nil); !omitted || !determined {
		t.Fatal("scalar list", omitted, determined)
	}
	// override_config in the main file does not replace anything.
	write(t, filepath.Join(root, ".ddev", "config.yaml"), "override_config: true\nomit_containers: [db]\n")
	if omitted, determined := databaseOmitted(root, nil); !omitted || !determined {
		t.Fatal("main override flag", omitted, determined)
	}
	// "yes" is a string for DDEV's loader, not the boolean true.
	write(t, filepath.Join(root, ".ddev", "config.a.yaml"), "override_config: yes\n")
	if omitted, determined := databaseOmitted(root, nil); !omitted || !determined {
		t.Fatal("string flag", omitted, determined)
	}
	for _, content := range []string{"override_config: true\n", "omit_containers: {a: b}\n", "omit_containers: [db]\nOMIT_CONTAINERS: []\n", "x: [\n"} {
		write(t, filepath.Join(root, ".ddev", "config.b.yml"), content)
		if _, determined := databaseOmitted(root, nil); determined {
			t.Fatalf("%q determined", content)
		}
	}
	os.Remove(filepath.Join(root, ".ddev", "config.b.yml"))
	// Files that do not match config.*.y*ml are not read.
	write(t, filepath.Join(root, ".ddev", "config.yaml.bak"), "x: [\n")
	write(t, filepath.Join(root, ".ddev", "docker-compose.extra.yaml"), "x: [\n")
	if _, determined := databaseOmitted(root, nil); !determined {
		t.Fatal("unrelated file read")
	}
	for i := 0; i <= MaxOverrideFiles; i++ {
		write(t, filepath.Join(root, ".ddev", "config.n"+itoa(i)+".yaml"), "")
	}
	if _, determined := databaseOmitted(root, nil); determined {
		t.Fatal("override bound not applied")
	}
	// Override values merge as DDEV merges them: a list is appended to a
	// list, a scalar on either side lets the later value replace the earlier
	// one, and a null value changes nothing.
	for i := 0; i <= MaxOverrideFiles; i++ {
		os.Remove(filepath.Join(root, ".ddev", "config.n"+itoa(i)+".yaml"))
	}
	os.Remove(filepath.Join(root, ".ddev", "config.a.yaml"))
	for name, test := range map[string]struct {
		main, override string
		omitted        bool
	}{
		"list then list":       {"omit_containers: [ddev-ssh-agent]\n", "omit_containers: [db]\n", true},
		"list kept":            {"omit_containers: [db]\n", "name: x\n", true},
		"list then scalar":     {"omit_containers: [db]\n", "omit_containers: ddev-ssh-agent\n", false},
		"scalar then list":     {"omit_containers: db\n", "omit_containers: [ddev-ssh-agent]\n", false},
		"list then null":       {"omit_containers: [db]\n", "omit_containers:\n", true},
		"list then tilde":      {"omit_containers: [db]\n", "omit_containers: ~\n", true},
		"scalar then null":     {"omit_containers: db\n", "omit_containers: null\n", true},
		"null then list":       {"omit_containers:\n", "omit_containers: [db]\n", true},
		"absent then scalar":   {"name: x\n", "omit_containers: db\n", true},
		"scalar then scalar":   {"omit_containers: db\n", "omit_containers: web\n", false},
		"list then empty list": {"omit_containers: [db]\n", "omit_containers: []\n", true},
	} {
		write(t, filepath.Join(root, ".ddev", "config.yaml"), test.main)
		write(t, filepath.Join(root, ".ddev", "config.o.yaml"), test.override)
		if omitted, determined := databaseOmitted(root, nil); !determined || omitted != test.omitted {
			t.Errorf("%s: omitted %v determined %v", name, omitted, determined)
		}
	}
	// Three files: a null between two lists leaves both lists in effect.
	write(t, filepath.Join(root, ".ddev", "config.yaml"), "omit_containers: [db]\n")
	write(t, filepath.Join(root, ".ddev", "config.o.yaml"), "omit_containers:\n")
	write(t, filepath.Join(root, ".ddev", "config.p.yaml"), "omit_containers: [x]\n")
	if omitted, determined := databaseOmitted(root, nil); !determined || !omitted {
		t.Error("list, null, list", omitted, determined)
	}
	os.Remove(filepath.Join(root, ".ddev", "config.p.yaml"))
	os.Remove(filepath.Join(root, ".ddev", "config.o.yaml"))
	write(t, filepath.Join(root, ".ddev", "config.yaml"), "omit_containers: db\n")
	// A configuration found only in a parent directory is not loaded.
	child := filepath.Join(root, "sub")
	os.MkdirAll(child, 0o700)
	if exists, configured := directoryFacts(child); !exists || !configured {
		t.Fatal(exists, configured)
	}
	if omitted, determined := databaseOmitted(child, []string{"db"}); !omitted || !determined {
		t.Fatal(omitted, determined)
	}
}

// A pipe where a file or the .ddev directory is expected must not stall the
// collection.
func TestPipesDoNotBlock(t *testing.T) {
	nativeContained(t)
	w := newWorld(t)
	root := filepath.Join(w.Home, "work", "piped")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(root, ".ddev"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(w.Home, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan string, 1)
	go func() {
		_, determined := databaseOmitted(root, nil)
		_, listed := overrideFiles(root)
		_, problem := ReadBounded(filepath.Join(w.Home, "pipe"), 10)
		done <- problem + "/" + map[bool]string{true: "determined", false: "undetermined"}[determined] + "/" + map[bool]string{true: "listed", false: "refused"}[listed]
	}()
	select {
	case got := <-done:
		if got != "invalid/undetermined/refused" {
			t.Fatal(got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a pipe blocked the read")
	}
	// The same project in a collection: its state stays undecided.
	w.Registry(map[string]string{"piped": root})
	w.containers(item{"piped", "web", "running", "healthy", root})
	if out := w.collect(); reason(byName(t, out, "piped")) != "db-omission-undetermined" && reason(byName(t, out, "piped")) != "config-missing" {
		t.Fatal(out.Projects)
	}
}

func TestEngineRechecksTheSocketBeforeEachConnection(t *testing.T) {
	w := newWorld(t)
	engine := NewEngine(EngineConfig{Home: w.Home, Getenv: w.Getenv, UID: os.Getuid(), Peers: w.Peers, Products: []EngineProduct{testProduct}, DefaultSocket: w.DefaultSocket()})
	plan := engine.Plan()
	if plan.Scope != EngineLocal {
		t.Fatal(plan)
	}
	// The socket is replaced after the plan was made.
	w.ResetEngine()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if out := engine.Fetch(ctx, plan); out.Scope != EngineUnavailable || out.Code != "engine-socket-changed" || w.Engine.Opened() != 0 {
		t.Fatal(out.Scope, out.Code, w.Engine.Opened())
	}
	if out := engine.Fetch(ctx, engine.Plan()); out.Scope != EngineLocal || string(out.Containers) != "[]" {
		t.Fatal(out.Scope, out.Code)
	}
}

func TestRefusedListenerIsNotAskedAgainUnderAnotherContextName(t *testing.T) {
	nativeContained(t)
	w := newWorld(t)
	w.Peers.Path = "/usr/bin/ssh"
	w.Context("second", "unix://"+filepath.Join(w.Home, testProduct.Socket))
	for _, name := range []string{"fixture", "second", "fixture"} {
		write(t, filepath.Join(w.Home, ".docker", "config.json"), `{"currentContext":"`+name+`"}`)
		if out := w.collect(); out.Availability != model.OutOfScope || codes(out) != "engine-listener-unrecognised" {
			t.Fatal(name, out.Availability, codes(out))
		}
	}
	if opened := w.Engine.Opened(); opened != 1 {
		t.Fatal("connections", opened)
	}
}

// Through the scheduler and the store: an engine that accepts but does not
// answer gives this cycle's partial result, and the state of the earlier
// cycle is not carried over.
func TestSilentEngineIsPublishedAsPartialThroughTheScheduler(t *testing.T) {
	nativeContained(t)
	w := newWorld(t)
	root := w.Project("kept", "")
	w.Registry(map[string]string{"kept": root})
	w.containers(item{"kept", "web", "running", "healthy", root}, item{"kept", "db", "running", "healthy", root})
	source := DDEVSource(DDEVConfig{Identity: id(), Home: w.Home, Getenv: w.Getenv, UID: os.Getuid(), Peers: w.Peers, Products: []EngineProduct{testProduct}, DefaultSocket: w.DefaultSocket(), EngineBudget: 150 * time.Millisecond})
	clock := collect.NewSystemClock()
	store := collect.NewStore(model.Host{ID: "fixture-host"}, "live", "instance", []collect.SourceSpec{source.Spec()}, clock.Now().Wall, nil)
	first := source.Collect(context.Background())
	store.Apply("ddev", first, clock.Now().Wall, 0)
	if snapshot := store.Snapshot(); len(snapshot.Projects) != 1 || snapshot.Projects[0].State != "running" {
		t.Fatal(snapshot.Projects)
	}
	w.Engine.Lock()
	w.Engine.Delay = 2 * time.Second
	w.Engine.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- collect.NewScheduler(store, []collect.Source{source}, clock).Run(ctx) }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		snapshot := store.Snapshot()
		state := snapshot.Sources[0]
		if state.Availability == model.Partial {
			if len(snapshot.Projects) != 1 || snapshot.Projects[0].State != "unknown" || *snapshot.Projects[0].StateReason != "engine-unavailable" || snapshot.Projects[0].Locality != "unverified" || state.Freshness != model.Fresh {
				t.Fatalf("%+v %+v", state, snapshot.Projects)
			}
			found := false
			for _, d := range state.Diagnostics {
				found = found || d.Code == "engine-deadline"
			}
			if !found {
				t.Fatal(state.Diagnostics)
			}
			break
		}
		if state.Availability == model.Unavailable || time.Now().After(deadline) {
			t.Fatalf("not published as partial: %+v", state)
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// Cancellation while the second connection of one cycle is in use: no data
// race, and a prompt return.
func TestCancellationDuringReconnect(t *testing.T) {
	nativeContained(t)
	w := newWorld(t)
	w.Engine.Lock()
	w.Engine.CloseAfter, w.Engine.Delay = true, time.Second
	w.Engine.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan collect.Result, 1)
	go func() { done <- w.source.Collect(ctx) }()
	// Cancel once the second connection is open and waiting for its answer.
	// Waiting for the connection, not for a fixed time, holds on a slow machine.
	for deadline := time.Now().Add(10 * time.Second); w.Engine.Opened() < 2; {
		if time.Now().After(deadline) {
			t.Fatal("the source did not reconnect")
		}
	}
	cancel()
	canceled := time.Now()
	select {
	case out := <-done:
		if time.Since(canceled) > 2*time.Second || !strings.Contains(codes(out), "engine-deadline") || w.Engine.Opened() != 2 {
			t.Fatal(time.Since(canceled), codes(out), w.Engine.Opened())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("collection did not stop")
	}
}

func TestReadBoundedRefusesOtherFileKinds(t *testing.T) {
	w := newWorld(t)
	if _, problem := ReadBounded(w.Home, 10); problem != "invalid" {
		t.Fatal(problem)
	}
	if _, problem := ReadBounded(filepath.Join(w.Home, "absent"), 10); problem != "missing" {
		t.Fatal(problem)
	}
	write(t, filepath.Join(w.Home, "eleven"), "12345678901")
	if _, problem := ReadBounded(filepath.Join(w.Home, "eleven"), 10); problem != "limit" {
		t.Fatal(problem)
	}
	if data, problem := ReadBounded(filepath.Join(w.Home, "eleven"), 11); problem != "" || len(data) != 11 {
		t.Fatal(problem)
	}
}

// The authored observation other packages test with has the shape the real
// source publishes for the same situations.
func TestAuthoredObservationMatchesTheSource(t *testing.T) {
	nativeContained(t)
	w := newWorld(t)
	roots := map[string]string{}
	for _, name := range []string{"fixture-running", "fixture-paused", "fixture-stopped", "fixture-starting", "fixture-undecided"} {
		roots[name] = w.Project(name, "")
	}
	roots["fixture-gone"] = filepath.Join(w.Home, "work", "fixture-gone")
	write(t, filepath.Join(roots["fixture-undecided"], ".ddev", "config.local.yaml"), "override_config: true\n")
	w.Registry(roots)
	loose := filepath.Join(w.Home, "work", "fixture-unregistered")
	items := []item{{"fixture-undecided", "web", "running", "healthy", roots["fixture-undecided"]}}
	for site, state := range map[string][2]string{"fixture-running": {"running", "healthy"}, "fixture-paused": {"exited", "none"}, "fixture-starting": {"running", "starting"}, "fixture-unregistered": {"running", "healthy"}} {
		root := roots[site]
		if root == "" {
			root = loose
		}
		items = append(items, item{site, "web", state[0], state[1], root}, item{site, "db", state[0], state[1], root})
	}
	w.containers(items...)
	out := w.collect()
	authored := adapterstest.Result(id(), at)
	if w.source.Spec().Coverage != adapterstest.Coverage || w.source.Spec() != adapterstest.Spec() || DDEVCoverage != adapterstest.Coverage {
		t.Fatal(w.source.Spec())
	}
	if out.Availability != authored.Availability || out.Complete != authored.Complete || len(out.Projects) != len(authored.Projects) || *out.Metadata.Version != *authored.Metadata.Version {
		t.Fatal(out.Availability, codes(out), len(out.Projects))
	}
	if len(out.Diagnostics) != len(authored.Diagnostics) {
		t.Fatal(codes(out))
	}
	for i, d := range authored.Diagnostics {
		if out.Diagnostics[i] != d {
			t.Fatal(out.Diagnostics[i], d)
		}
	}
	for _, want := range authored.Projects {
		got := byName(t, out, want.Name)
		if got.State != want.State || reason(got) != reason(want) || got.ReportedState != want.ReportedState || got.Locality != want.Locality || got.Coverage != want.Coverage || got.SourceID != want.SourceID || len(got.URLs) != 0 || !got.ObservedAt.Equal(want.ObservedAt) {
			t.Errorf("%s: %+v", want.Name, got)
		}
	}
}

// The fake engine answers exactly the requests the transport sends.
func TestFakeEngineMatchesTheTransport(t *testing.T) {
	if versionPath != adapterstest.VersionPath || containersPath != adapterstest.ContainersPath || contextDirectory("fixture") != adapterstest.ContextDirectory("fixture") {
		t.Fatal("request paths differ")
	}
}

// Without native directory evidence, registry rows remain visible, but the
// observer cannot establish project states or contact the synthetic engine.
func TestDDEVWithoutGlobalDirectoryProof(t *testing.T) {
	if containedDirectories != nil {
		t.Skip("requires a build without native directory handles")
	}
	w := newWorld(t)
	w.Registry(map[string]string{"site": w.Project("site", "name: site\n")})
	out := w.collect()
	project := byName(t, out, "site")
	if out.Availability != model.Partial || out.Complete || !strings.Contains(codes(out), "global-directory-unavailable") ||
		project.State != "unknown" || project.Coverage != "registry-only" || len(w.Engine.Seen()) != 0 {
		t.Fatal("global directory proof is required for engine observations", out, w.Engine.Seen())
	}
}
