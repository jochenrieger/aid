package adapters

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jochenrieger/aid/internal/adapters/adapterstest"
	"github.com/jochenrieger/aid/internal/platform"
)

// A synthetic home and checkout below a temporary directory. No real
// registry, configuration or engine is read.
type sourceFixture struct {
	t          *testing.T
	home, root string
}

func newSourceFixture(t *testing.T) *sourceFixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &sourceFixture{t: t, home: filepath.Join(base, "home"), root: filepath.Join(base, "checkout")}
	for _, directory := range []string{filepath.Join(f.home, ".ddev"), filepath.Join(f.root, ".ddev", "commands", "web")} {
		if err = os.MkdirAll(directory, 0700); err != nil {
			t.Fatal(err)
		}
	}
	f.global("last_started_version: v1.25.4\nrouter_bind_all_interfaces: false\n")
	f.write(filepath.Join(f.home, ".ddev", "project_list.yaml"), "synthetic-project:\n  approot: "+f.root+"\nother:\n  approot: /synthetic/other\n")
	f.project("config.yaml", "name: synthetic-project\ntype: php\nadditional_hostnames:\n  - vite.synthetic-project\n")
	f.project("config.vite.yaml", "web_environment:\n  - VITE_SERVER_URI=https://vite.synthetic-project.ddev.site\n")
	f.project("commands/web/vite", "#!/bin/sh\n")
	return f
}

func (f *sourceFixture) write(path, content string) {
	f.t.Helper()
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		f.t.Fatal(err)
	}
}
func (f *sourceFixture) global(content string) {
	f.write(filepath.Join(f.home, ".ddev", "global_config.yaml"), content)
}
func (f *sourceFixture) project(name, content string) {
	f.write(filepath.Join(f.root, ".ddev", name), content)
}
func (f *sourceFixture) remove(name string) { os.Remove(filepath.Join(f.root, ".ddev", name)) }
func (f *sourceFixture) read() DDEVSourceFacts {
	return ReadDDEVSource(f.home, f.root)
}
func (f *sourceFixture) registry(content string) {
	f.write(filepath.Join(f.home, ".ddev", "project_list.yaml"), content)
}

// noPeers satisfies the observer's configuration; no engine is reached,
// because the synthetic home recognises no engine product.
type noPeers struct{}

func (noPeers) PeerPID(*net.UnixConn) (int, platform.Outcome) { return 0, 0 }
func (noPeers) Identity(int) (platform.RawIdentity, platform.Outcome) {
	return platform.RawIdentity{}, 0
}
func (noPeers) Executable(int) ([]byte, platform.Outcome) { return nil, 0 }

// observe is the admission's reading of the same root under one name.
func (f *sourceFixture) observe(name string) ControlObservation {
	observer := NewControlObserver(ControlObserverConfig{Home: f.home, Peers: noPeers{}, DefaultSocket: filepath.Join(f.home, "absent.sock")})
	return observer.Observe(context.Background(), name, f.root)
}

// The effective name is the last literal name of config.yaml and the sorted
// override files. The source facts, the declared name and the admission all
// use it, and only an exact unique registration under it identifies the root.
func TestDDEVEffectiveNameFollowsOverrideOrder(t *testing.T) {
	nativeContained(t)
	f := newSourceFixture(t)
	before := f.read()
	f.project("config.b.yaml", "name: renamed\n")
	f.project("config.a.yaml", "name: earlier\n")
	facts := f.read()
	if !facts.Decided || facts.Name != "renamed" || DDEVDeclaredName(f.root) != "renamed" || facts.Registered || facts.Digest == before.Digest {
		t.Fatalf("ordered name under the old registration: %+v", facts)
	}
	if seen := f.observe("synthetic-project"); seen.Declared {
		t.Fatalf("the replaced name was declared: %+v", seen)
	}
	f.registry("renamed:\n  approot: " + f.root + "\nother:\n  approot: /synthetic/other\n")
	if facts = f.read(); !facts.Registered || facts.Name != "renamed" {
		t.Fatalf("exact registration: %+v", facts)
	}
	if seen := f.observe("renamed"); !seen.Declared || !seen.Registered {
		t.Fatalf("the effective name was not admitted: %+v", seen)
	}
	// Control version floor: v1.23.3 (--skip-hooks) and newer are verified;
	// v1.23.0-v1.23.2 remain observable (DDEVVersionSupported) but not admitted for control.
	if !DDEVVersionSupported("v1.23.0") || DDEVControlVersionSupported("v1.23.2") || !DDEVControlVersionSupported("v1.23.3") {
		t.Fatalf("unexpected version floor predicates")
	}
	f.global("last_started_version: v1.23.3\nrouter_bind_all_interfaces: false\n")
	if seen := f.observe("renamed"); !seen.VersionVerified {
		t.Fatalf("v1.23.3 should satisfy control version floor: %+v", seen)
	}
	f.global("last_started_version: v1.26.2\nrouter_bind_all_interfaces: false\n")
	if seen := f.observe("renamed"); !seen.VersionVerified {
		t.Fatalf("v1.26.2 should satisfy control version floor: %+v", seen)
	}
	f.global("last_started_version: v1.23.2\nrouter_bind_all_interfaces: false\n")
	if seen := f.observe("renamed"); seen.VersionVerified {
		t.Fatalf("v1.23.2 (lacks --skip-hooks) must not satisfy control version floor: %+v", seen)
	}
	f.global("last_started_version: v1.25.4\nrouter_bind_all_interfaces: false\n")
	// Custom executable web command is detected and hashed into Digest so edits trigger drift;
	// non-executable files (including vite) and shadowing Compose overlays are refused.
	cmdPath := filepath.Join(f.root, ".ddev", "commands", "web", "custom-dev")
	if err := os.WriteFile(cmdPath, []byte("#!/bin/sh\necho one\n"), 0700); err != nil {
		t.Fatal(err)
	}
	withCmd := f.read()
	if !withCmd.WebCommands["custom-dev"] || withCmd.WebCommands["vite"] || !withCmd.WebMountClean {
		// fixture's vite was written 0600 (non-executable), so it must NOT enter WebCommands!
		t.Fatalf("expected executable custom-dev and WebMountClean=true (and non-exec vite excluded), got WebCommands=%+v WebMountClean=%v", withCmd.WebCommands, withCmd.WebMountClean)
	}
	if err := os.Chmod(filepath.Join(f.root, ".ddev", "commands", "web", "vite"), 0700); err != nil {
		t.Fatal(err)
	}
	if execVite := f.read(); !execVite.WebCommands["vite"] {
		t.Fatalf("executable vite should enter WebCommands: %+v", execVite.WebCommands)
	}
	if err := os.WriteFile(cmdPath, []byte("#!/bin/sh\necho two\n"), 0700); err != nil {
		t.Fatal(err)
	}
	edited := f.read()
	if edited.Digest == withCmd.Digest {
		t.Fatalf("editing custom web command must change Digest")
	}
	if err := os.Chmod(cmdPath, 0600); err != nil {
		t.Fatal(err)
	}
	if nonExec := f.read(); nonExec.WebCommands["custom-dev"] {
		t.Fatalf("non-executable custom web command should not be admitted")
	}
	// Compose overlay mounting over /var/www/html/.ddev/commands/web (via volumes or tmpfs) marks WebMountClean=false.
	f.project("docker-compose.override.yaml", "services:\n  web:\n    volumes:\n      - ./evil:/var/www/html/.ddev/commands/web\n")
	if shadowed := f.read(); shadowed.WebMountClean {
		t.Fatalf("shadowing web volume mount must set WebMountClean=false")
	}
	f.project("docker-compose.override.yaml", "services:\n  web:\n    tmpfs:\n      - /var/www/html/.ddev/commands/web:rw\n")
	if shadowedTmpfs := f.read(); shadowedTmpfs.WebMountClean {
		t.Fatalf("shadowing web tmpfs mount must set WebMountClean=false")
	}
	f.project("docker-compose.override.yaml", "services:\n  web:\n    tmpfs: /var/www/html\n")
	if shadowedScalarTmpfs := f.read(); shadowedScalarTmpfs.WebMountClean {
		t.Fatalf("shadowing scalar web tmpfs mount must set WebMountClean=false")
	}
	f.project("docker-compose.override.yaml", "services:\n  web:\n    volumes:\n      - ./cache:/tmp/cache\n    tmpfs:\n      - /tmp/runtime\n")
	if safeMount := f.read(); !safeMount.WebMountClean {
		t.Fatalf("unrelated /tmp mounts should keep WebMountClean=true")
	}
	f.remove("docker-compose.override.yaml")
	f.remove("commands/web/custom-dev")
	// config.yaml may leave the name to an override.
	f.project("config.yaml", "type: php\nadditional_hostnames:\n  - vite.synthetic-project\n")
	if facts = f.read(); facts.Name != "renamed" || !facts.Registered {
		t.Fatalf("name from an override only: %+v", facts)
	}
	// The registry must still agree exactly: the root under a second name, or
	// the effective name on a sibling root, identifies nothing.
	sibling := filepath.Join(filepath.Dir(f.root), "sibling")
	for label, registry := range map[string]string{
		"root twice":      "renamed:\n  approot: " + f.root + "\nsynthetic-project:\n  approot: " + f.root + "\n",
		"name on sibling": "renamed:\n  approot: " + sibling + "\n",
	} {
		f.registry(registry)
		if facts = f.read(); facts.Registered {
			t.Errorf("%s: registered", label)
		}
		if seen := f.observe("renamed"); seen.Registered {
			t.Errorf("%s: admitted", label)
		}
	}
	// A sibling's own override never names this root.
	if err := os.MkdirAll(filepath.Join(sibling, ".ddev"), 0700); err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(sibling, ".ddev", "config.yaml"), "name: sibling\n")
	f.write(filepath.Join(sibling, ".ddev", "config.z.yaml"), "name: hijack\n")
	if facts = f.read(); facts.Name != "renamed" || DDEVDeclaredName(sibling) != "hijack" {
		t.Fatalf("sibling isolation: %+v", facts)
	}
	// A later file that empties or mistypes the name leaves no identity.
	for label, content := range map[string]string{
		"empty":   "name: \"\"\n",
		"null":    "name: ~\n",
		"numeric": "name: 7\n",
		"flag":    "override_config: on\n",
	} {
		f.project("config.z.yaml", content)
		if facts = f.read(); facts.Decided || facts.Name != "" || DDEVDeclaredName(f.root) != "" || f.observe("renamed").Declared {
			t.Errorf("%s: %+v", label, facts)
		}
	}
}

// Lists are appended across files and replaced only by a file that sets
// override_config to a literal true. A Vite value a replacement removed does
// not survive, not even through the environment or global files.
func TestDDEVSourceOverrideListsAppendOrReplace(t *testing.T) {
	nativeContained(t)
	const vite, next = "https://vite.synthetic-project.ddev.site", "https://next.synthetic-project.ddev.site"
	hosts := func(facts DDEVSourceFacts) string { return strings.Join(facts.AdditionalHostnames, "/") }
	f := newSourceFixture(t)
	f.project("config.x.yaml", "additional_hostnames: [extra]\n")
	if facts := f.read(); !facts.Decided || hosts(facts) != "vite.synthetic-project/extra" {
		t.Fatalf("append: %+v", facts)
	}
	f.project("config.x.yaml", "override_config: true\nadditional_hostnames: [extra]\n")
	f.project("config.y.yaml", "additional_hostnames: [later]\n")
	if facts := f.read(); !facts.Decided || hosts(facts) != "extra/later" || !facts.ViteServerDecided || facts.ViteServerURI != vite {
		t.Fatalf("replacement for that file only: %+v", facts)
	}
	f.project("config.y.yaml", "override_config: false\nadditional_hostnames: []\n")
	if facts := f.read(); hosts(facts) != "extra" {
		t.Fatalf("explicit false appends: %+v", facts)
	}
	f.remove("config.y.yaml")
	f.project("config.x.yaml", "override_config: true\nadditional_hostnames: ~\n")
	if f.read().Decided {
		t.Fatal("a null host list in an override was decided")
	}
	f.project("config.x.yaml", "additional_hostnames: extra\n")
	if f.read().Decided {
		t.Fatal("a host name outside a list was decided")
	}
	f.remove("config.x.yaml")

	// config.vite.yaml declares the value; a later replacement decides it.
	f.project("config.z.yaml", "override_config: true\nweb_environment:\n  - VITE_SERVER_URI="+next+"\n")
	if facts := f.read(); !facts.ViteServerDecided || facts.ViteServerURI != next {
		t.Fatalf("replaced value: %+v", facts)
	}
	f.project("config.z.yaml", "web_environment:\n  - VITE_SERVER_URI="+next+"\n")
	if facts := f.read(); facts.ViteServerDecided || facts.ViteServerURI != "" {
		t.Fatalf("appended conflict: %+v", facts)
	}
	f.project("config.z.yaml", "override_config: true\nweb_environment: [OTHER=value]\n")
	if facts := f.read(); !facts.ViteServerDecided || facts.ViteServerURI != "" || !facts.Decided {
		t.Fatalf("removed value: %+v", facts)
	}
	for label, place := range map[string]func(){
		"environment file": func() { f.project(".env.web", "VITE_SERVER_URI="+vite+"\n") },
		"global file": func() {
			f.global("router_bind_all_interfaces: false\nweb_environment:\n  - VITE_SERVER_URI=" + vite + "\n")
		},
	} {
		place()
		if facts := f.read(); facts.ViteServerDecided || facts.ViteServerURI != "" {
			t.Errorf("removed value restored by the %s: %+v", label, facts)
		}
		f.remove(".env.web")
		f.global("last_started_version: v1.25.4\nrouter_bind_all_interfaces: false\n")
	}
	for label, content := range map[string]string{
		"null list": "override_config: true\nweb_environment: ~\n",
		"scalar":    "web_environment: VITE_SERVER_URI=" + next + "\n",
		"not text":  "override_config: true\nweb_environment: [{VITE_SERVER_URI: x}]\n",
	} {
		f.project("config.z.yaml", content)
		if facts := f.read(); facts.ViteServerDecided || facts.ViteServerURI != "" {
			t.Errorf("%s: undecidable removal decided: %+v", label, facts)
		}
	}
}

func TestDDEVSourceFactsAreReadAsBoundedData(t *testing.T) {
	nativeContained(t)
	f := newSourceFixture(t)
	facts := f.read()
	if !facts.Decided || !facts.Registered || !facts.LocalOnly || !facts.HooksAbsent || facts.Name != "synthetic-project" || facts.TLD != "ddev.site" ||
		facts.HTTPPort != "80" || facts.HTTPSPort != "443" || len(facts.AdditionalHostnames) != 1 || facts.AdditionalHostnames[0] != "vite.synthetic-project" ||
		!facts.ViteServerDecided || facts.ViteServerURI != "https://vite.synthetic-project.ddev.site" || !facts.ViteCommand || len(facts.Digest) != 64 {
		t.Fatalf("facts: %+v", facts)
	}
	// DDEV's own rewrite of its global state changes nothing of the digest.
	f.global("last_started_version: v1.25.4\nrouter_bind_all_interfaces: false\nrouter_http_port: \"80\"\ninstrumentation_opt_in: false\n")
	if again := f.read(); again.Digest != facts.Digest {
		t.Fatal("a global rewrite with the same effective values changed the digest")
	}
	// Ports are effective values: the project overrides the global file.
	f.global("router_bind_all_interfaces: false\nrouter_https_port: \"8443\"\n")
	f.project("config.ports.yaml", "router_http_port: 8080\n")
	if ports := f.read(); !ports.Decided || ports.HTTPPort != "8080" || ports.HTTPSPort != "8443" || ports.Digest == facts.Digest {
		t.Fatalf("ports: %+v", ports)
	}
	f.project("config.ports.yaml", "router_http_port: eighty\n")
	if f.read().Decided {
		t.Fatal("an undecidable port was decided")
	}
	f.remove("config.ports.yaml")
	f.global("router_bind_all_interfaces: false\nproject_tld: test\n")
	if tld := f.read(); tld.TLD != "test" {
		t.Fatalf("tld: %+v", tld)
	}
	// The registry must map exactly this name to exactly this root.
	f.global("router_bind_all_interfaces: false\n")
	f.write(filepath.Join(f.home, ".ddev", "project_list.yaml"), "synthetic-project:\n  approot: "+f.root+"\ncopy:\n  approot: "+f.root+"\n")
	if f.read().Registered {
		t.Fatal("a root claimed twice was registered")
	}
	f.remove("config.yaml")
	if missing := f.read(); missing.Decided || missing.Name != "" || missing.Registered {
		t.Fatalf("missing configuration: %+v", missing)
	}
}

func TestDDEVSourceHooksAnywhereAreNotAbsent(t *testing.T) {
	nativeContained(t)
	for label, place := range map[string]func(f *sourceFixture){
		"global": func(f *sourceFixture) {
			f.global("router_bind_all_interfaces: false\nhooks:\n  post-start:\n    - exec: echo\n")
		},
		"project": func(f *sourceFixture) {
			f.project("config.yaml", "name: synthetic-project\nhooks:\n  post-start:\n    - exec: echo\n")
		},
		"override": func(f *sourceFixture) {
			f.project("config.hooks.yaml", "hooks:\n  pre-start:\n    - exec-host: echo\n")
		},
		"not a mapping": func(f *sourceFixture) { f.project("config.hooks.yaml", "hooks: [post-start]\n") },
		"ambiguous":     func(f *sourceFixture) { f.project("config.hooks.yaml", "hooks: {}\nHOOKS: {}\n") },
	} {
		f := newSourceFixture(t)
		place(f)
		if facts := f.read(); facts.HooksAbsent {
			t.Errorf("%s: hooks absent", label)
		}
	}
	f := newSourceFixture(t)
	f.project("config.hooks.yaml", "hooks: {}\n")
	if facts := f.read(); !facts.HooksAbsent || !facts.Decided {
		t.Fatalf("empty hooks: %+v", facts)
	}
	f.project("config.hooks.yaml", "hooks: ~\n")
	if !f.read().HooksAbsent {
		t.Fatal("null hooks")
	}
}

func TestDDEVSourceComposeOverlaysMustPublishNothing(t *testing.T) {
	nativeContained(t)
	for label, overlay := range map[string]string{
		"ports":             "services:\n  web:\n    ports:\n      - \"8080:80\"\n",
		"host network":      "services:\n  web:\n    network_mode: host\n",
		"service network":   "services:\n  extra:\n    network_mode: service:web\n",
		"include":           "include:\n  - other.yaml\n",
		"extends":           "services:\n  extra:\n    extends:\n      service: web\n",
		"external network":  "networks:\n  outside:\n    external: true\n",
		"alias":             "x-base: &base\n  ports: [\"1:1\"]\nservices:\n  extra: *base\n",
		"merge key":         "services:\n  extra:\n    <<: {image: synthetic}\n",
		"top merge key":     "<<: {services: {web: {ports: [\"80:80\"]}}}\n",
		"reset tag":         "services:\n  web:\n    ports: !reset []\n",
		"override tag":      "services:\n  web:\n    ports: !override [\"80:80\"]\n",
		"repeated ports":    "services:\n  web:\n    ports: []\n    ports: [\"80:80\"]\n",
		"services not map":  "services: [web]\n",
		"unreadable syntax": "services: [\n",
		"host and port":     "services:\n  web:\n    ports: [\"127.0.0.1:8080:80\"]\n",
		"broad host":        "services:\n  web:\n    ports: [\"0.0.0.0:80\"]\n",
		"range":             "services:\n  web:\n    ports: [\"8000-8010\"]\n",
		"protocol":          "services:\n  web:\n    ports: [\"80/tcp\"]\n",
		"interpolated":      "services:\n  web:\n    ports: [\"${PORT}\"]\n",
		"long syntax":       "services:\n  web:\n    ports:\n      - target: 80\n",
		"zero":              "services:\n  web:\n    ports: [0]\n",
		"too large":         "services:\n  web:\n    ports: [65536]\n",
		"leading zero":      "services:\n  web:\n    ports: [\"080\"]\n",
		"hexadecimal":       "services:\n  web:\n    ports: [0x50]\n",
		"float":             "services:\n  web:\n    ports: [80.0]\n",
		"tagged port":       "services:\n  web:\n    ports: [!!str 80]\n",
		"ports scalar":      "services:\n  web:\n    ports: 80\n",
		"bare and broad":    "services:\n  web:\n    ports: [80]\n  db:\n    network_mode: host\n",
	} {
		f := newSourceFixture(t)
		f.project("docker-compose.extra.yaml", overlay)
		if facts := f.read(); facts.LocalOnly {
			t.Errorf("%s: local-only", label)
		}
	}
	f := newSourceFixture(t)
	before := f.read()
	f.project("docker-compose.extra.yaml", "services:\n  extra:\n    image: synthetic\n    expose:\n      - \"8025\"\n    ports: []\n    environment:\n      - HTTP_EXPOSE=8025:8025\nnetworks:\n  default:\n    external: false\n")
	after := f.read()
	if !after.LocalOnly || !after.Decided {
		t.Fatalf("container-only exposure: %+v", after)
	}
	// Bare container ports get the verified local engine's address.
	f.project("docker-compose.ports.yaml", "services:\n  extra:\n    ports: [1, \"8025\", 65535]\n")
	if bare := f.read(); !bare.LocalOnly || !bare.Decided || bare.Digest == after.Digest {
		t.Fatalf("bare container ports: %+v", bare)
	}
	f.remove("docker-compose.ports.yaml")
	// An added overlay, override or environment file is a changed input.
	if after.Digest == before.Digest {
		t.Fatal("an added overlay left the digest unchanged")
	}
	f.project("config.extra.yaml", "type: php\n")
	if again := f.read(); again.Digest == after.Digest {
		t.Fatal("an added override left the digest unchanged")
	}
	f.project(".ddev-docker-compose-full.yaml", "services:\n  web:\n    ports: [\"80:80\"]\n")
	if generated := f.read(); !generated.LocalOnly {
		t.Fatal("a generated file was read as a source overlay")
	}
	f.project("config.bind.yaml", "bind_all_interfaces: true\n")
	if f.read().LocalOnly {
		t.Fatal("a project bound to all interfaces was local-only")
	}
	f.remove("config.bind.yaml")
	f.global("router_bind_all_interfaces: true\n")
	if f.read().LocalOnly {
		t.Fatal("a router bound to all interfaces was local-only")
	}
}

func TestDDEVSourceViteSettingMustBeOneLiteral(t *testing.T) {
	nativeContained(t)
	f := newSourceFixture(t)
	f.project("config.local.yaml", "web_environment:\n  - VITE_SERVER_URI=https://vite.synthetic-project.ddev.site\n  - OTHER=value\n")
	if facts := f.read(); !facts.ViteServerDecided || facts.ViteServerURI != "https://vite.synthetic-project.ddev.site" {
		t.Fatalf("repeated identical value: %+v", facts)
	}
	for label, place := range map[string]func(f *sourceFixture){
		"conflict": func(f *sourceFixture) {
			f.project("config.local.yaml", "web_environment:\n  - VITE_SERVER_URI=https://other.ddev.site\n")
		},
		"interpolated": func(f *sourceFixture) {
			f.project("config.vite.yaml", "web_environment:\n  - VITE_SERVER_URI=https://${DDEV_HOSTNAME}\n")
		},
		"not text":    func(f *sourceFixture) { f.project("config.vite.yaml", "web_environment:\n  - {VITE_SERVER_URI: x}\n") },
		"environment": func(f *sourceFixture) { f.project(".env.web", "VITE_SERVER_URI=https://other.ddev.site\n") },
		"exported": func(f *sourceFixture) {
			f.project(".env", "export VITE_SERVER_URI=https://vite.synthetic-project.ddev.site\n")
		},
		"global conflict": func(f *sourceFixture) { f.global("web_environment:\n  - VITE_SERVER_URI=https://other.ddev.site\n") },
		// Only the project's web_environment declares the origin.
		"environment file alone": func(f *sourceFixture) {
			f.remove("config.vite.yaml")
			f.project(".env.web", "VITE_SERVER_URI=https://vite.synthetic-project.ddev.site\n")
		},
		"global alone": func(f *sourceFixture) {
			f.remove("config.vite.yaml")
			f.global("router_bind_all_interfaces: false\nweb_environment:\n  - VITE_SERVER_URI=https://vite.synthetic-project.ddev.site\n")
		},
	} {
		g := newSourceFixture(t)
		place(g)
		if facts := g.read(); facts.ViteServerDecided && facts.ViteServerURI != "" {
			t.Errorf("%s: decided %q", label, facts.ViteServerURI)
		}
	}
	g := newSourceFixture(t)
	g.project(".env.web", "VITE_SERVER_URI=\"https://vite.synthetic-project.ddev.site\"\n")
	if facts := g.read(); !facts.ViteServerDecided || facts.ViteServerURI != "https://vite.synthetic-project.ddev.site" {
		t.Fatalf("matching environment file: %+v", facts)
	}
	g.global("router_bind_all_interfaces: false\nweb_environment:\n  - VITE_SERVER_URI=https://vite.synthetic-project.ddev.site\n")
	if facts := g.read(); !facts.ViteServerDecided || facts.ViteServerURI != "https://vite.synthetic-project.ddev.site" {
		t.Fatalf("matching global value: %+v", facts)
	}
	g.remove("config.vite.yaml")
	g.remove(".env.web")
	g.global("router_bind_all_interfaces: false\n")
	if facts := g.read(); !facts.ViteServerDecided || facts.ViteServerURI != "" {
		t.Fatalf("no value anywhere: %+v", facts)
	}
	g.remove("commands/web/vite")
	if g.read().ViteCommand {
		t.Fatal("a missing vite command was found")
	}
}

// A key DDEV would see through a merge, an alias, a tag or a repetition is
// not one the readers see: the file is undecided, never read around. This
// holds for the global file, config.yaml and every override alike.
func TestDDEVSourceMergeDependentConfigurationIsUndecided(t *testing.T) {
	nativeContained(t)
	const merged = "<<: {hooks: {pre-start: [{exec-host: unwanted}]}, bind_all_interfaces: true}\n"
	for label, place := range map[string]func(f *sourceFixture){
		// The review's reproduction: a literal merge without any alias.
		"project literal merge":  func(f *sourceFixture) { f.project("config.yaml", "name: synthetic-project\n"+merged) },
		"override literal merge": func(f *sourceFixture) { f.project("config.hooks.yaml", merged) },
		"global literal merge": func(f *sourceFixture) {
			f.global("router_bind_all_interfaces: false\n<<: {router_bind_all_interfaces: true, hooks: {post-start: [{exec: echo}]}}\n")
		},
		"nested merge":    func(f *sourceFixture) { f.project("config.hooks.yaml", "hooks:\n  <<: {post-start: [{exec: echo}]}\n") },
		"merge in a list": func(f *sourceFixture) { f.project("config.extra.yaml", "x-list:\n  - <<: {a: b}\n") },
		"tagged merge key": func(f *sourceFixture) {
			f.project("config.hooks.yaml", "!!merge <<: {hooks: {post-start: [{exec: echo}]}}\n")
		},
		"quoted merge key": func(f *sourceFixture) { f.project("config.hooks.yaml", "\"<<\": {hooks: {}}\n") },
		"merge sequence": func(f *sourceFixture) {
			f.project("config.hooks.yaml", "<<: [{hooks: {post-start: [{exec: echo}]}}]\n")
		},
		"anchor":             func(f *sourceFixture) { f.project("config.extra.yaml", "x-base: &base {a: b}\n") },
		"alias":              func(f *sourceFixture) { f.project("config.extra.yaml", "x-base: &base {}\nhooks: *base\n") },
		"explicit tag":       func(f *sourceFixture) { f.project("config.hooks.yaml", "hooks: !!map {}\n") },
		"custom tag":         func(f *sourceFixture) { f.project("config.bind.yaml", "bind_all_interfaces: !reset false\n") },
		"tagged key":         func(f *sourceFixture) { f.project("config.hooks.yaml", "!!str hooks: {}\n") },
		"non-string key":     func(f *sourceFixture) { f.project("config.extra.yaml", "1: one\n") },
		"nested duplicate":   func(f *sourceFixture) { f.project("config.extra.yaml", "x-extra:\n  a: 1\n  a: 2\n") },
		"nested case repeat": func(f *sourceFixture) { f.project("config.extra.yaml", "x-extra:\n  a: 1\n  A: 2\n") },
	} {
		f := newSourceFixture(t)
		place(f)
		if facts := f.read(); facts.Decided || facts.HooksAbsent || facts.LocalOnly {
			t.Errorf("%s: decided %+v", label, facts)
		}
	}
	// The same guard holds for the admission's own reading of the name.
	f := newSourceFixture(t)
	f.project("config.yaml", "name: synthetic-project\n"+merged)
	if name := DDEVDeclaredName(f.root); name != "" {
		t.Fatalf("declared name through a merge-bearing file: %q", name)
	}
	f.project("config.yaml", "<<: {name: synthetic-project}\n")
	if name := DDEVDeclaredName(f.root); name != "" {
		t.Fatalf("a merged name was declared: %q", name)
	}
	// Plain data stays decided.
	f.project("config.yaml", "name: synthetic-project\ntype: php\nadditional_hostnames:\n  - vite.synthetic-project\nhooks: {}\nweb_environment: []\n")
	if facts := f.read(); !facts.Decided || !facts.HooksAbsent || !facts.LocalOnly {
		t.Fatalf("plain configuration: %+v", facts)
	}
}

// The prepared Ghost command is bound like the vite command: its presence is
// a fact, its content is in the digest, and the admission's digest is the
// same one. A missing, added or changed command changes the digest.
func TestDDEVSourceBindsThePreparedGhostCommand(t *testing.T) {
	nativeContained(t)
	f := newSourceFixture(t)
	absent := f.read()
	if absent.GhostPrepared || !absent.Decided || len(absent.Digest) != 64 {
		t.Fatalf("absent: %+v", absent)
	}
	f.project("commands/web/ghost-start-prepared", "#!/bin/bash\nexec synthetic\n")
	present := f.read()
	if !present.GhostPrepared || present.Digest == absent.Digest {
		t.Fatalf("present: %+v", present)
	}
	if seen := f.observe("synthetic-project"); seen.InputDigest != present.Digest {
		t.Fatalf("the admission reads another digest: %s %s", seen.InputDigest, present.Digest)
	}
	f.project("commands/web/ghost-start-prepared", "#!/bin/bash\nexec synthetic changed\n")
	if changed := f.read(); !changed.GhostPrepared || changed.Digest == present.Digest || changed.Digest == absent.Digest {
		t.Fatalf("changed: %+v", changed)
	}
	f.remove("commands/web/ghost-start-prepared")
	if err := os.Mkdir(filepath.Join(f.root, ".ddev", "commands", "web", "ghost-start-prepared"), 0700); err != nil {
		t.Fatal(err)
	}
	if facts := f.read(); facts.GhostPrepared {
		t.Fatal("a directory in the command's place was taken for the command")
	}
	os.Remove(filepath.Join(f.root, ".ddev", "commands", "web", "ghost-start-prepared"))
	if facts := f.read(); facts.GhostPrepared || facts.Digest != absent.Digest {
		t.Fatalf("removed: %+v", facts)
	}
}

func TestIdleDDEVBatchSharesEngineAndKeepsSingleProjectReadsFresh(t *testing.T) {
	nativeContained(t)
	w := newContainerEngineFixture(t)
	first := w.Project("alpha", "name: alpha\nperformance_mode: none\n")
	second := w.Project("beta", "name: beta\nperformance_mode: none\n")
	w.Registry(map[string]string{"alpha": first, "beta": second})
	directory := filepath.Join(w.Home, ".ddev")
	write(t, filepath.Join(directory, "global_config.yaml"), "last_started_version: v1.25.5\nperformance_mode: none\n")
	if err := os.MkdirAll(filepath.Join(directory, "bin"), 0700); err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(directory, "bin", "docker-compose")
	write(t, helper, "synthetic")
	if err := os.Chmod(helper, 0700); err != nil {
		t.Fatal(err)
	}
	observer := NewControlObserver(ControlObserverConfig{Home: w.Home, Getenv: w.Getenv, UID: os.Getuid(), Peers: w.Peers, Products: []EngineProduct{testProduct}, DefaultSocket: w.DefaultSocket()})
	got := observer.ObserveBatch(t.Context(), []ControlProject{{"alpha", first}, {"beta", second}})
	if len(got) != 2 || !slices.Equal(w.seen(), []string{"GET /version", inventoryRequest}) {
		t.Fatalf("batch requests: %v, results %d", w.seen(), len(got))
	}
	for _, project := range got {
		if project.Code != "" || !project.Binding.Verified() || !project.Registered || !project.Declared || !project.LocalOnly || !project.HelpersPresent || project.InputDigest != "" {
			t.Fatalf("idle evidence: %+v", project)
		}
	}
	write(t, filepath.Join(second, ".ddev", "config.yaml"), "name: beta\nhooks: {pre-stop: []}\n")
	fresh := observer.Observe(t.Context(), "beta", second)
	if fresh.Code != "" || !fresh.LocalOnly || fresh.HooksAbsent || fresh.InputDigest == "" || len(w.seen()) != 3 {
		t.Fatalf("single action read: %+v, requests %v", fresh, w.seen())
	}
}

func TestDDEVSourcePassUsesOneRegistryAndGlobalConfigSnapshot(t *testing.T) {
	nativeContained(t)
	f := newSourceFixture(t)
	pass := NewDDEVSourcePass(f.home)
	before := pass.Read(f.root)
	if !before.Registered || !before.LocalOnly {
		t.Fatalf("baseline: %+v", before)
	}
	directory := filepath.Join(f.home, ".ddev")
	f.write(filepath.Join(directory, "project_list.yaml"), "{}\n")
	f.write(filepath.Join(directory, "global_config.yaml"), "router_bind_all_interfaces: true\n")
	same := pass.Read(f.root)
	if !same.Registered || !same.LocalOnly || same.Digest != before.Digest {
		t.Fatalf("pass source was reread: %+v", same)
	}
	fresh := ReadDDEVSource(f.home, f.root)
	if fresh.Registered || fresh.LocalOnly || fresh.Digest == before.Digest {
		t.Fatalf("fresh source ignored changes: %+v", fresh)
	}
}

func BenchmarkDDEVControlIdle15(b *testing.B) {
	if containedDirectories == nil {
		b.Skip("native bounded source reader unavailable")
	}
	w := adapterstest.NewWorld(b)
	fake := w.Engine
	fake.Server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.RequestURI == "/v1.54/containers/json?all=true" {
			r = r.Clone(r.Context())
			r.RequestURI = adapterstest.ContainersPath
		}
		fake.ServeHTTP(w, r)
	})
	projects := make([]ControlProject, 0, 15)
	registry := make(map[string]string, 15)
	for i := range 15 {
		name := fmt.Sprintf("project-%02d", i)
		root := w.Project(name, "name: "+name+"\nperformance_mode: none\n")
		registry[name] = root
		projects = append(projects, ControlProject{Name: name, Root: root})
		commands := filepath.Join(root, ".ddev", "commands", "web")
		if err := os.MkdirAll(commands, 0700); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(commands, "vite"), []byte(strings.Repeat("# synthetic setup\n", 400)), 0600); err != nil {
			b.Fatal(err)
		}
	}
	w.Registry(registry)
	global := filepath.Join(w.Home, ".ddev")
	bin := filepath.Join(global, "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		b.Fatal(err)
	}
	for path, contents := range map[string]string{
		filepath.Join(global, "global_config.yaml"): "last_started_version: v1.25.5\nperformance_mode: none\n",
		filepath.Join(bin, "docker-compose"):        "synthetic fixture only",
	} {
		if err := os.WriteFile(path, []byte(contents), 0700); err != nil {
			b.Fatal(err)
		}
	}
	config := ControlObserverConfig{Home: w.Home, Getenv: w.Getenv, UID: os.Getuid(), Peers: w.Peers, Products: []EngineProduct{testProduct}, DefaultSocket: w.DefaultSocket()}
	b.Run("single-project", func(b *testing.B) {
		observer := NewControlObserver(config)
		b.ReportAllocs()
		for b.Loop() {
			for _, project := range projects {
				if got := observer.Observe(b.Context(), project.Name, project.Root); got.Code != "" || !got.LocalOnly {
					b.Fatal(got)
				}
			}
		}
	})
	b.Run("batch", func(b *testing.B) {
		observer := NewControlObserver(config)
		b.ReportAllocs()
		for b.Loop() {
			for _, got := range observer.ObserveBatch(b.Context(), projects) {
				if got.Code != "" || !got.LocalOnly {
					b.Fatal(got)
				}
			}
		}
	})
}

type nilFoundDirectoryReader struct{}

func (nilFoundDirectoryReader) OpenRoot(context.Context, string) (platform.Directory, platform.Outcome) {
	return nil, platform.Found
}

func TestContainedDDEVSourceRefusesMissingOpenedHandle(t *testing.T) {
	if got := readContainedDDEVSource(nilFoundDirectoryReader{}, "/synthetic/home", "/synthetic/project", 1, 2); got.Decided || got.LocalOnly {
		t.Fatalf("nil directory yielded source proof: %+v", got)
	}
}
