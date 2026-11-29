package adapters

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func controlRow(id, state string, labels map[string]string) string {
	pairs := []string{}
	for name, value := range labels {
		pairs = append(pairs, `"`+name+`":"`+value+`"`)
	}
	return `{"Id":"` + strings.Repeat(id, 64) + `","State":"` + state + `","Labels":{` + strings.Join(pairs, ",") + `}}`
}

func TestControlAdmissionMatchesEveryProjectContainer(t *testing.T) {
	const name, root = "synthetic-project", "/synthetic/checkout"
	service := func(id, service string) string {
		return controlRow(id, "running", map[string]string{"com.ddev.platform": "ddev", "com.ddev.site-name": name, "com.ddev.approot": root, "com.docker.compose.service": service, "com.docker.compose.oneoff": "False"})
	}
	other := controlRow("9", "running", map[string]string{"com.ddev.platform": "ddev", "com.ddev.site-name": "other", "com.ddev.approot": "/synthetic/other", "com.docker.compose.service": "web", "com.docker.compose.oneoff": "False"})
	unrelated := `{"Id":"` + strings.Repeat("8", 64) + `","State":"running","Labels":null}`
	// The web and db summary would call this project stopped; the auxiliary
	// and the one-off containers still belong to it.
	auxiliary := controlRow("3", "exited", map[string]string{"com.docker.compose.project": "ddev-" + name, "com.docker.compose.project.working_dir": root + "/.ddev", "com.docker.compose.service": "solr"})
	oneOff := controlRow("4", "exited", map[string]string{"com.ddev.site-name": name, "com.ddev.approot": root, "com.docker.compose.oneoff": "True"})
	matched, conflict, code := matchControlContainers([]byte("["+strings.Join([]string{other, unrelated, auxiliary, oneOff}, ",")+"]"), name, root)
	if code != "" || conflict || len(matched) != 2 || !matched[1].OneOff || matched[0].Service != "solr" {
		t.Fatalf("auxiliary and one-off: %+v conflict=%v code=%q", matched, conflict, code)
	}
	matched, conflict, code = matchControlContainers([]byte("["+service("1", "web")+","+service("2", "db")+","+other+"]"), name, root)
	if code != "" || conflict || len(matched) != 2 || matched[0].Service != "web" {
		t.Fatalf("services: %+v conflict=%v code=%q", matched, conflict, code)
	}
	if matched, _, code = matchControlContainers([]byte("["+other+","+unrelated+"]"), name, root); code != "" || len(matched) != 0 {
		t.Fatalf("absence: %+v %q", matched, code)
	}
	// The same directory under another name, and the same name elsewhere.
	for label, row := range map[string]string{
		"root under another name": controlRow("5", "running", map[string]string{"com.ddev.site-name": "renamed", "com.ddev.approot": root}),
		"name on another root":    controlRow("6", "running", map[string]string{"com.ddev.site-name": name, "com.ddev.approot": "/synthetic/copy"}),
		"name without directory":  controlRow("7", "running", map[string]string{"com.ddev.site-name": name}),
	} {
		if matched, conflict, code = matchControlContainers([]byte("["+row+"]"), name, root); code != "" || !conflict || len(matched) != 1 {
			t.Errorf("%s: %+v conflict=%v code=%q", label, matched, conflict, code)
		}
	}
	// A row that cannot be decided leaves the whole inventory undecided.
	for label, body := range map[string]string{
		"row without an ID":   `[{"State":"running","Labels":{}}]`,
		"row of another type": `["text"]`,
		"no list":             `{"message":"error"}`,
		"null":                `null`,
	} {
		if _, _, code = matchControlContainers([]byte(body), name, root); code == "" {
			t.Errorf("%s: accepted as complete", label)
		}
	}
}

func TestControlProjectSettingsAreReadNotAssumed(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".ddev"), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(root, ".ddev", name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("config.yaml", "name: synthetic-project\nperformance_mode: none\n")
	write("config.vite.yaml", "web_extra_exposed_ports: []\n")
	facts, known := projectSettings(root)
	if !known || facts.name != "synthetic-project" || facts.mode != "none" || facts.exposed || DDEVDeclaredName(root) != "synthetic-project" {
		t.Fatalf("settings: %+v %v", facts, known)
	}
	write("config.local.yaml", "bind_all_interfaces: true\nperformance_mode: mutagen\n")
	if facts, known = projectSettings(root); !known || !facts.exposed || facts.mode != "mutagen" {
		t.Fatalf("override: %+v %v", facts, known)
	}
	// override_config replaces lists of its own file only; it keeps the
	// name and flags of earlier files.
	write("config.local.yaml", "override_config: true\n")
	if facts, known = projectSettings(root); !known || facts.name != "synthetic-project" || facts.mode != "none" {
		t.Fatalf("list replacement: %+v %v", facts, known)
	}
	for label, content := range map[string]string{
		"undecided value":       "bind_all_interfaces: [true]\n",
		"not a mapping":         "- a\n",
		"merged bind flag":      "<<: {bind_all_interfaces: true}\n",
		"tagged bind flag":      "bind_all_interfaces: !custom false\n",
		"replacement as text":   "override_config: \"true\"\n",
		"replacement as number": "override_config: 1\n",
		"replacement as yes":    "override_config: yes\n",
		"replacement in a list": "override_config: [true]\n",
		"replacement as null":   "override_config: null\n",
		"replacement as tilde":  "override_config: ~\n",
		"replacement empty":     "override_config:\n",
		"empty final name":      "name: \"\"\n",
		"null name":             "name: ~\n",
		"numeric name":          "name: 123\n",
		"name in a list":        "name: [other]\n",
		"name in two spellings": "name: other\nNAME: other\n",
		"name with a control":   "name: \"other\\u0007\"\n",
	} {
		write("config.local.yaml", content)
		if _, known = projectSettings(root); known || DDEVDeclaredName(root) != "" {
			t.Errorf("%s: decided", label)
		}
	}
	os.Remove(filepath.Join(root, ".ddev", "config.local.yaml"))
	write("config.yaml", "type: php\n")
	if _, known = projectSettings(root); known {
		t.Error("a configuration without a name was decided")
	}
	registry := []registered{{name: "synthetic-project", root: "/a"}, {name: "other", root: "/b"}}
	if !registeredExactly(registry, "synthetic-project", "/a") || registeredExactly(registry, "synthetic-project", "/b") || registeredExactly(append(registry, registered{name: "copy", root: "/a"}), "synthetic-project", "/a") {
		t.Error("registry identity")
	}
}

// DDEV decodes these flags weakly typed, so far more than "true" switches
// them on. Only a plain false, or no key at all, proves a flag off.
func TestControlBindFlagsNeedProvenFalse(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".ddev"), 0700); err != nil {
		t.Fatal(err)
	}
	project := func(line string) (projectFacts, bool) {
		if err := os.WriteFile(filepath.Join(root, ".ddev", "config.yaml"), []byte("name: synthetic-project\n"+line), 0600); err != nil {
			t.Fatal(err)
		}
		return projectSettings(root)
	}
	global := func(line string) (string, bool) {
		entries, ok := sourceMapping([]byte("last_started_version: v1.25.4\n" + line))
		if !ok {
			return "", false
		}
		return setting(entries, "router_bind_all_interfaces")
	}
	for _, value := range []string{"false", "False", "FALSE", "~", "null", ""} {
		if facts, known := project("bind_all_interfaces: " + value + "\n"); !known || facts.exposed {
			t.Errorf("project %q: known=%v exposed=%v", value, known, facts.exposed)
		}
		if found, decided := global("router_bind_all_interfaces: " + value + "\n"); !decided || found == "true" {
			t.Errorf("global %q: %q decided=%v", value, found, decided)
		}
	}
	if facts, known := project(""); !known || facts.exposed {
		t.Error("an absent project flag must be proven off")
	}
	if found, decided := global(""); !decided || found != "" {
		t.Error("an absent global flag must be proven off")
	}
	for _, value := range []string{"true", "True", "TRUE"} {
		if facts, known := project("bind_all_interfaces: " + value + "\n"); !known || !facts.exposed {
			t.Errorf("project %q: known=%v exposed=%v", value, known, facts.exposed)
		}
		if found, decided := global("router_bind_all_interfaces: " + value + "\n"); !decided || found != "true" {
			t.Errorf("global %q: %q decided=%v", value, found, decided)
		}
	}
	// Everything DDEV's decoder would or might read as on, and everything
	// unfamiliar, is undecided and so never local-only.
	for _, value := range []string{"1", "2", "-1", "0.5", "t", "T", "y", "yes", "on", `"1"`, `"T"`, `"true"`, `"false"`, "'true'", "0", "f", "no", "off", "[false]", "{a: false}", "!!str false", "0x1"} {
		if facts, known := project("bind_all_interfaces: " + value + "\n"); known {
			t.Errorf("project %q was decided: exposed=%v", value, facts.exposed)
		}
		if found, decided := global("router_bind_all_interfaces: " + value + "\n"); decided {
			t.Errorf("global %q was decided: %q", value, found)
		}
	}
	// A flag a merge could set is not decided either way.
	if _, decided := global("<<: {router_bind_all_interfaces: true}\n"); decided {
		t.Error("a merged global flag was decided")
	}
	// The same key in two spellings is ambiguous.
	if _, known := project("bind_all_interfaces: false\nBIND_ALL_INTERFACES: false\n"); known {
		t.Error("an ambiguous project flag was decided")
	}
	if _, decided := global("router_bind_all_interfaces: false\nRouter_Bind_All_Interfaces: false\n"); decided {
		t.Error("an ambiguous global flag was decided")
	}
	// The performance mode is text; anything else is undecided.
	if facts, known := project("performance_mode: global\n"); !known || facts.mode != "" {
		t.Errorf("global mode: %+v %v", facts, known)
	}
	if _, known := project("performance_mode: 1\n"); known {
		t.Error("a numeric performance mode was decided")
	}
}
