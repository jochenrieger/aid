package catalogue

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestSourceConfinement(t *testing.T) {
	root := rootRequest(t).WorkspaceRoot
	outside := rootRequest(t).WorkspaceRoot
	writeTest(t, outside+"/secret", "keep private")
	if err := os.Symlink(outside+"/secret", root+"/PROJECT.yml"); err != nil {
		t.Fatal(err)
	}
	e := testEngine(t, Options{})
	s := e.source(context.Background(), root, "PROJECT.yml", nil, e.stamp(), false)
	if got := texts(s["errors"]); len(got) != 1 || got[0] != "PROJECT.yml: source escapes project root" {
		t.Fatalf("containment=%v", got)
	}
	if _, ok := s["attempt"]; ok {
		t.Fatal("external source fingerprinted")
	}
}
func TestReadStopsAtStatusFrontmatter(t *testing.T) {
	root := rootRequest(t).WorkspaceRoot
	writeTest(t, root+"/docs/STATUS.md", "---\nball: me\nupdated: 2026-01-12\n---\n"+strings.Repeat("PRIVATE_BODY\n", 100000))
	e := testEngine(t, Options{})
	s := e.source(context.Background(), root, "docs/STATUS.md", nil, e.stamp(), true)
	if truth(s["errors"]) {
		t.Fatal(s["errors"])
	}
	if intNumber(obj(s["attempt"])["size"]) > 100 {
		t.Fatal("status body included")
	}
	if obj(s["candidate"])["ball"] != "me" {
		t.Fatal("pulse absent")
	}
}
func TestYAMLStringSemanticsAndBounds(t *testing.T) {
	value, err := parseYAML([]byte("id: 003\nboolean: yes\ntrue: true\ndate: 2026-01-12\nmissing: null\nquoted: 'null'\n"))
	if err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]any{"id": "003", "boolean": "yes", "true": "true", "date": "2026-01-12", "missing": nil, "quoted": "null"} {
		if value[k] != want {
			t.Fatalf("scalar%s=%v", k, value[k])
		}
	}
	for _, raw := range []string{"x: &self {again: *self}", "x: " + strings.Repeat("[", 40) + "x" + strings.Repeat("]", 40), "x: [broken", "{}\n---\n{}"} {
		if _, err := parseYAML([]byte(raw)); err == nil {
			t.Fatal("invalid/bounded YAML accepted")
		}
	}
	m, err := parseYAML([]byte("<<: &base {id: old, name: base}\nid: new\n"))
	if err != nil || m["id"] != "new" || m["name"] != "base" {
		t.Fatal("merge precedence")
	}
}

type changingInfo struct{ fs.FileInfo }

func (i changingInfo) ModTime() time.Time { return i.FileInfo.ModTime().Add(time.Second) }

type changingFS struct {
	OSFileSystem
	path  string
	calls int
}

func (f *changingFS) Stat(p string) (fs.FileInfo, error) {
	info, err := f.OSFileSystem.Stat(p)
	if p == f.path && err == nil {
		f.calls++
		if f.calls > 1 {
			return changingInfo{info}, nil
		}
	}
	return info, err
}
func TestSourceChangedDuringReadRetainsPrevious(t *testing.T) {
	root := rootRequest(t).WorkspaceRoot
	writeTest(t, root+"/PROJECT.yml", "name: candidate\n")
	f := &changingFS{path: root + "/PROJECT.yml"}
	e := testEngine(t, Options{FileSystem: f})
	previous := Object{"value": Object{"name": "last-good"}, "sha256": "old", "metadata_at": "2026-01-01T00:00:00+00:00"}
	source := acceptSource(e.source(context.Background(), root, "PROJECT.yml", previous, e.stamp(), false), nil, e.stamp())
	if !truth(source["stale"]) || obj(source["value"])["name"] != "last-good" || source["sha256"] != "old" {
		t.Fatal("in-flight source replaced last-good")
	}
}
func TestOwnerCustomChecks(t *testing.T) {
	root := rootRequest(t).WorkspaceRoot
	writeTest(t, root+"/README.md", "entry")
	e := testEngine(t, Options{})
	_, err := parseYAML([]byte("x: value"))
	if err != nil {
		t.Fatal(err)
	}
	descriptor := Object{"id": "tool", "kind": "cli", "path": "tools", "entry": "tools/README.md", "summary": "Bounded example", "endpoints": []any{Object{"kind": "surface", "id": "absent"}}}
	out := e.descriptorErrors(context.Background(), descriptor, root, true, Object{})
	if len(out) < 3 {
		t.Fatalf("path and reference checks missing: %v", out)
	}
	// Same source metadata mtime/hash has unchanged metadata age on a cache hit.
	s := e.source(context.Background(), root, "README.md", nil, e.stamp(), false)
	if !truth(s["errors"]) {
		t.Fatal("nonmapping YAML accepted")
	}
}
func TestCollectionBudgetAndSourceWriteConfinement(t *testing.T) {
	r := rootRequest(t)
	writeTest(t, r.WorkspaceRoot+"/owner/.git/HEAD", "ref: refs/heads/main\n")
	e := testEngine(t, Options{})
	before, err := os.ReadFile(r.WorkspaceRoot + "/owner/.git/HEAD")
	if err != nil {
		t.Fatal(err)
	}
	out, err := e.Collect(context.Background(), r)
	if err != nil || len(arr(out.Snapshot["records"])) != 1 {
		t.Fatal("quiet missing-metadata repository omitted")
	}
	after, _ := os.ReadFile(r.WorkspaceRoot + "/owner/.git/HEAD")
	if string(before) != string(after) {
		t.Fatal("source changed")
	}
	if _, err := os.Stat(filepath.Join(r.WorkspaceRoot, "snapshot.json")); !os.IsNotExist(err) {
		t.Fatal("engine published")
	}
	for _, limits := range []Limits{{0, 4096, 8192, StateLimit}, {50000, 0, 8192, StateLimit}, {50000, 4096, 0, StateLimit}, {50000, 4096, 8192, 1}} {
		limited := testEngine(t, Options{Limits: &limits})
		r.Previous = out.Snapshot
		result, err := limited.Collect(context.Background(), r)
		if ExitCode(err) != 1 || safeSize(result.Snapshot) != safeSize(out.Snapshot) {
			t.Fatal("budget failure lost last-good")
		}
	}
}
func TestDiagnosticProseDoesNotEnterFailure(t *testing.T) {
	r := rootRequest(t)
	r.Fleet = Object{"schema": "secret-not-a-schema", "operator": "secret"}
	r.FleetSource = &FleetSource{r.WorkspaceRoot + "/fleet.yml", strings.Repeat("f", 64)}
	e := testEngine(t, Options{})
	result, err := e.Collect(context.Background(), r)
	if ExitCode(err) != 1 {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(result)
	if strings.Contains(string(encoded), "secret") {
		t.Fatal("failure leaked source data")
	}
}

func TestPythonCacheSizeAccounting(t *testing.T) {
	cases := []struct {
		value any
		size  int
	}{{Object{}, 2}, {Object{"a": "é"}, 15}, {[]any{"x", "y"}, 10}, {"😀", 14}, {"\n", 4}, {Object{"x": nil}, 11}}
	for _, c := range cases {
		if got := pythonJSONSize(c.value); got != c.size {
			t.Fatalf("size(%v)=%d want%d", c.value, got, c.size)
		}
	}
}

func TestOwnerYAMLExplicitTags(t *testing.T) {
	for _, text := range []string{"schema: !unknown cag-project/2", "!unknown {schema: cag-project/2}", "x: !unknown [a,b]", "!unknown schema: cag-project/2", "x: !!merge value", "x: !!value value"} {
		if _, err := parseYAML([]byte(text)); err == nil {
			t.Errorf("unknown/misplaced tag accepted: %q", text)
		}
	}
	for _, text := range []string{"x: !!timestamp 2026-01-12", "x: !!timestamp 2026-01-12T09:00:00Z", "x: !!binary YQ==", "x: !!set {a: null}", "x: !!float .inf", "x: !!float .nan"} {
		if _, err := parseYAML([]byte(text)); err == nil || err.Error() != "declaration is not JSON representable" {
			t.Errorf("non-JSON tag not refused: %q error=%v", text, err)
		}
	}
	cases := []struct{ text, want string }{
		{"x: !!str 003", `{"x":"003"}`},
		{"x: !!null anything", `{"x":null}`},
		{"x: !!bool yes", `{"x":true}`}, {"x: !!bool off", `{"x":false}`},
		{"x: !!int 003", `{"x":3}`}, {"x: !!int -0x10", `{"x":-16}`},
		{"x: !!int 1:20", `{"x":80}`}, {"x: !!int ' 010 '", `{"x":10}`}, {"x: !!float 1:20.5", `{"x":80.5}`}, {"x: !!float ' 1.5 '", `{"x":1.5}`},
		{"x: !!omap [{a: b}, {c: d}]", `{"x":[["a","b"],["c","d"]]}`},
		{"x: !!pairs [{a: b}, {a: c}]", `{"x":[["a","b"],["a","c"]]}`},
	}
	for _, c := range cases {
		value, err := parseYAML([]byte(c.text))
		if err != nil {
			t.Errorf("accepted tag refused: %q %v", c.text, err)
			continue
		}
		wire, err := json.Marshal(value)
		if err != nil || string(wire) != c.want {
			t.Errorf("tag value differs %q: %s %v", c.text, wire, err)
		}
	}
}

func TestExpandedYAMLUsesOwnerJSONByteLimit(t *testing.T) {
	for _, count := range []int{4000, 5000} {
		raw := "next: [&a " + strings.Repeat("🌿", 5) + ", " + strings.Repeat("*a, ", count-1) + "*a]"
		value, err := parseYAML([]byte(raw))
		if count == 5000 {
			if err == nil || !strings.Contains(err.Error(), "expanded declaration exceeds limit") {
				t.Fatalf("expansion accepted/error=%v", err)
			}
			continue
		}
		if err != nil || len(arr(value["next"])) != count+1 {
			t.Fatalf("bounded expansion refused: %v", err)
		}
	}
}
func TestProjectDiagnosticSelectionBeforeSort(t *testing.T) {
	v, err := NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	value := Object{}
	for _, field := range strings.Fields("schema name kind org hosting phase cadence importance entry catalogue production staging client docs surfaces") {
		value[field] = []any{}
	}
	diagnostics, err := v.projectDiagnostics(value, "PROJECT.yml")
	if err != nil {
		t.Fatal(err)
	}
	if len(diagnostics) < 8 {
		t.Fatalf("expected type diagnostics for invalid fields, got %d", len(diagnostics))
	}
}

func TestDiagnosticBoundsRuneLimit(t *testing.T) {
	if got := texts(short([]string{strings.Repeat("🌿", 241) + "\u2028hidden"})); len(got) != 1 || got[0] != strings.Repeat("🌿", 240) {
		t.Fatal("diagnostic character limit became byte bound")
	}
}
func TestFleetRawByteBudgetRemainsBytes(t *testing.T) {
	raw := []byte("schema: cag-fleet/1\n#" + strings.Repeat("é", FileLimit/2))
	if utf8.RuneCount(raw) >= FileLimit || len(raw) <= FileLimit {
		t.Fatal("invalid synthetic byte-budget probe")
	}
	_, err := ParseFleetSource(raw)
	var typed *FleetSourceError
	if !errors.As(err, &typed) || typed.Code != "fleet-source-malformed" {
		t.Fatal("raw byte budget treated as character count")
	}
}

func TestToolsSchemaVersionsAndOptionalDefault(t *testing.T) {
	body := "tools:\n" +
		"  - id: mockup\n" +
		"    summary: Render a page mockup from a short brief.\n" +
		"    kind: script\n" +
		"    path: scripts\n" +
		"    entry: scripts/mockup.py\n" +
		"    interfaces:\n" +
		"      - {kind: command, name: python3 scripts/mockup.py --brief brief.md}\n"

	e := testEngine(t, Options{})

	collectTool := func(t *testing.T, toolsYAML string) (Object, Object) {
		t.Helper()
		req := rootRequest(t)
		repo := filepath.Join(req.WorkspaceRoot, "brand-kit")
		writeTest(t, filepath.Join(repo, ".git/HEAD"), "ref: refs/heads/main\n")
		writeTest(t, filepath.Join(repo, "scripts/mockup.py"), "print('mockup')\n")
		writeTest(t, filepath.Join(repo, "TOOLS.yml"), toolsYAML)

		parsed, err := parseYAML([]byte(toolsYAML))
		if err != nil {
			t.Fatalf("parseYAML failed: %v", err)
		}
		diags, err := e.validator.Validate("tools", parsed, "TOOLS.yml")
		if err != nil || len(diags) != 0 {
			t.Fatalf("Validator.Validate(tools) = %v, err = %v; want valid", diags, err)
		}

		res, err := e.Collect(context.Background(), req)
		if err != nil {
			t.Fatalf("Collect failed: %v", err)
		}
		if warnings := arr(res.Directory["warnings"]); len(warnings) != 0 {
			t.Fatalf("unexpected directory warnings: %v", warnings)
		}
		var snapTool, dirTool Object
		for _, r := range arr(res.Snapshot["records"]) {
			row := obj(r)
			if row["kind"] == "tool" {
				snapTool = row
			}
		}
		for _, r := range arr(res.Directory["projects"]) {
			row := obj(r)
			if row["kind"] == "tool" {
				dirTool = row
			}
		}
		if snapTool == nil || dirTool == nil {
			t.Fatalf("missing tool record in snapshot/directory")
		}
		if str(obj(snapTool["provenance"])["validation"]) != "valid" || len(arr(obj(snapTool["provenance"])["errors"])) != 0 {
			t.Fatalf("unexpected tool provenance: %v", snapTool["provenance"])
		}
		return snapTool, dirTool
	}

	snapAid, dirAid := collectTool(t, "schema: aid-tools/1\n"+body)
	for _, tc := range []struct {
		name string
		yaml string
	}{
		{name: "legacy cag-tools/1", yaml: "schema: cag-tools/1\n" + body},
		{name: "optional omitted schema", yaml: body},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapGot, dirGot := collectTool(t, tc.yaml)
			for _, field := range []string{"id", "record_key", "kind", "name", "declared"} {
				if !reflect.DeepEqual(snapGot[field], snapAid[field]) {
					t.Fatalf("snapshot tool %s differs:\ngot:  %#v\nwant: %#v", field, snapGot[field], snapAid[field])
				}
			}
			for _, field := range []string{"id", "record_key", "kind", "tool_kind", "purpose", "entry_document"} {
				if !reflect.DeepEqual(dirGot[field], dirAid[field]) {
					t.Fatalf("directory tool %s differs:\ngot:  %#v\nwant: %#v", field, dirGot[field], dirAid[field])
				}
			}
		})
	}

	repo := filepath.Join(rootRequest(t).WorkspaceRoot, "brand-kit")
	writeTest(t, filepath.Join(repo, "scripts/mockup.py"), "print('mockup')\n")
	for _, tc := range []struct {
		name string
		yaml string
	}{
		{name: "unknown schema version", yaml: "schema: aid-tools/2\n" + body},
		{name: "empty schema", yaml: "schema: \"\"\n" + body},
		{name: "null schema", yaml: "schema: null\n" + body},
		{name: "non-string schema", yaml: "schema: !!int 1\n" + body},
		{name: "missing tools", yaml: "schema: aid-tools/1\n"},
	} {
		t.Run("rejects "+tc.name, func(t *testing.T) {
			parsed, err := parseYAML([]byte(tc.yaml))
			if err != nil {
				t.Fatalf("parseYAML failed: %v", err)
			}
			diags, err := e.validator.Validate("tools", parsed, "TOOLS.yml")
			if err != nil {
				t.Fatalf("Validator.Validate error: %v", err)
			}
			if len(diags) == 0 {
				t.Fatalf("Validator.Validate accepted invalid TOOLS.yml (%s)", tc.name)
			}
			if errs := e.toolsErrors(context.Background(), parsed, repo, Object{}); len(errs) == 0 {
				t.Fatalf("toolsErrors accepted invalid TOOLS.yml (%s)", tc.name)
			}
		})
	}
}
