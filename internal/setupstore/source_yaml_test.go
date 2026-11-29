//go:build !windows

package setupstore

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestSourceYAMLProjectPreservesUnknownBytesAndComments(t *testing.T) {
	raw := []byte("# authored\r\nname: Old # inline\r\nsecret: 'never include this value'\r\nstack: [go, javascript]\r\nnested:\r\n  extension: |\r\n    preserve this exactly\r\n")
	next, patches, err := planProject(raw, validProject())
	if err != nil {
		t.Fatal(err)
	}
	for _, keep := range []string{"# authored\r\n", "# inline\r\n", "secret: 'never include this value'\r\n", "stack: [go, javascript]\r\n", "nested:\r\n  extension: |\r\n    preserve this exactly\r\n"} {
		if !bytes.Contains(next, []byte(keep)) {
			t.Errorf("lost bytes %q", keep)
		}
	}
	if bytes.Contains(bytes.ReplaceAll(next, []byte("\r\n"), nil), []byte("\n")) {
		t.Fatal("mixed newlines")
	}
	patch := minimalPatch("example/PROJECT.yml", raw, next, patches, true)
	if strings.Contains(patch, "never include") || strings.Contains(patch, "extension") || !strings.Contains(patch, "+name: \"Example\" # inline") {
		t.Fatalf("patch contains unrelated source: %s", patch)
	}
}
func TestSourceYAMLConservativeRefusalsAndOwnerBounds(t *testing.T) {
	for _, raw := range []string{
		"name: a\nname: b\n", "a: &n x\nb: *n\n", "a: &n {x: y}\n<<: *n\n", "? [x, y]\n: z\n", "name: !private value\n", "name: A\n---\nname: B\n", "{name: A}\n", "name: |\n  multi\n  line\n", "name: \"line\n  wrapped\"\n", "name: A\r\nunknown: B\n", strings.Repeat("a", SourceFileLimit+1),
	} {
		if _, _, err := planProject([]byte(raw), validProject()); !errors.Is(err, ErrSourceUnpatchable) {
			t.Errorf("accepted unsupported source %q: %v", raw[:min(len(raw), 80)], err)
		}
	}
	for _, raw := range []string{"x: " + strings.Repeat("[", 34) + "a" + strings.Repeat("]", 34), "x: &a [*a]", "x: !!binary SGk="} {
		if _, err := parseSource([]byte(raw)); err == nil {
			t.Errorf("accepted bounded/tagged graph %q", raw)
		}
	}
	// A raw 64 KiB ceiling is independent from the owner's larger parser bound.
	raw := []byte("#" + strings.Repeat("x", SourceFileLimit-2) + "\n")
	if _, err := parseSource(raw); err != nil {
		t.Fatal(err)
	}
}
func TestSourceYAMLStrictProjectFieldsAndCompleteSchema(t *testing.T) {
	cases := []func(*ProjectFields){func(p *ProjectFields) { p.Org = "other" }, func(p *ProjectFields) { p.Schema = "cag-project/1" }, func(p *ProjectFields) { p.Entry = "" }}
	for _, change := range cases {
		p := validProject()
		change(p)
		if _, _, err := planProject(nil, p); !errors.Is(err, ErrSourceFields) {
			t.Fatal("invalid project accepted", err)
		}
	}
	if _, _, err := planProject([]byte("catalogue:\n  status: invalid-status\n"), validProject()); !errors.Is(err, ErrSourceFields) {
		t.Fatal("did not validate complete preserved object", err)
	}
	for _, raw := range []string{"", "# keep comment\n", "unknown: yes"} {
		next, _, err := planProject([]byte(raw), validProject())
		if err != nil {
			t.Fatal(err)
		}
		if raw != "" && !bytes.Contains(next, []byte(raw)) {
			t.Fatal("changed unknown prefix")
		}
	}
}
func TestSourceYAMLFleetScopedUpdateAppendAndRemove(t *testing.T) {
	raw := []byte("schema: cag-fleet/1\noperator: 'private operator'\nprojects:\n  - path: other\n    classification: project\n    development_state: maintenance\n    note: 'private unrelated note'\n  - path: example\n    classification: project # keep\n    development_state: paused\n    note: Before\n    work_context: personal\n    customer: 'private customer'\nexclude:\n  - path: vendor\n")
	next, patches, err := planFleet(raw, "example", validFleet())
	if err != nil {
		t.Fatal(err)
	}
	for _, keep := range []string{"operator: 'private operator'\n", "    customer: 'private customer'\n", "    note: 'private unrelated note'\n", "exclude:\n  - path: vendor\n"} {
		if !bytes.Contains(next, []byte(keep)) {
			t.Fatalf("lost unrelated content: %s", next)
		}
	}
	if bytes.Contains(next, []byte("work_context")) {
		t.Fatal("null context did not remove member")
	}
	patch := minimalPatch("fleet.yml", raw, next, patches, true)
	if strings.Contains(patch, "private") {
		t.Fatal("unrelated bytes in diff", patch)
	}
	for _, raw := range []string{string(raw), "schema: cag-fleet/1\nprojects:\n- path: other\n  classification: project\n  development_state: active\n  note: Other\noperator: private\n", ""} {
		next, _, err := planFleet([]byte(raw), "new", validFleet())
		if err != nil {
			t.Fatalf("append: %v", err)
		}
		if !bytes.Contains(next, []byte("path: \"new\"")) {
			t.Fatal("missing new entry")
		}
		if strings.HasPrefix(raw, "#") && !bytes.Contains(next, []byte(raw)) {
			t.Fatal("comment-only file overwritten")
		}
	}
}
func TestSourceYAMLFleetOwnerSemantics(t *testing.T) {
	prefix := "schema: cag-fleet/1\nprojects:\n"
	for _, entries := range []string{
		"- path: example\n  classification: project\n  development_state: active\n  note: A\n- path: example\n  classification: project\n  development_state: active\n  note: B\n",
		"- path: example\n  classification: reference\n  development_state: active\n  note: A\n",
		"- path: example\n  classification: project\n  development_state: active\n  note: A\n  former_paths: [example]\n",
		"- path: other\n  classification: project\n  development_state: active\n  note: A\n  former_paths: [example]\n- path: example\n  classification: project\n  development_state: active\n  note: B\n",
	} {
		if _, _, err := planFleet([]byte(prefix+entries), "example", validFleet()); !errors.Is(err, ErrSourceFields) {
			t.Fatal("owner semantic violation accepted", err)
		}
	}
	reference := validFleet()
	reference.Classification = "reference"
	if _, _, err := planFleet(nil, "example", reference); !errors.Is(err, ErrSourceFields) {
		t.Fatal("new reference accepted", err)
	}
	raw := []byte(prefix + "- path: example\n  classification: reference\n  canonical_project: canonical\n  development_state: paused\n  note: A\n")
	if _, _, err := planFleet(raw, "example", reference); err != nil {
		t.Fatal("safe existing reference refused", err)
	}
	raw = []byte("schema: cag-fleet/1\ndefaults:\n- match: '**'\n  work_context: personal\n")
	if _, _, err := planFleet(raw, "example", validFleet()); err != nil {
		t.Fatal("owner scalar default normalization", err)
	}
	for _, raw := range []string{"schema: cag-fleet/1\ntrusted_runners:\n- path: x*\n  reason: yes\n", "schema: cag-fleet/1\nhosts:\n- match: ''\n  hosting: github\n"} {
		if _, _, err := planFleet([]byte(raw), "example", validFleet()); !errors.Is(err, ErrSourceFields) {
			t.Fatal("owner guard accepted", err)
		}
	}
}
func TestSourceYAMLCompleteCatalogueSemantics(t *testing.T) {
	for _, raw := range []string{
		"catalogue:\n  id: example\n  summary: Example\n  capabilities:\n  - id: repeated\n    summary: First\n    state: planned\n  - id: repeated\n    summary: Second\n    state: implemented\n",
		"catalogue:\n  id: example\n  summary: Example\n  cover:\n    path: cover.png\n    alt: Example\n    origin: authored\n    captured_at: invalid\n",
	} {
		if _, _, err := planProject([]byte(raw), validProject()); !errors.Is(err, ErrSourceFields) {
			t.Fatal("complete custom owner checks skipped", err)
		}
	}
	for _, value := range []string{"2026-10-16T24:00:00Z", "2026-10-16t10:11:12z", "2026-10-16T10:11:12+23:59"} {
		if !sourceTimestamp(value) {
			t.Fatal("owner timestamp refused", value)
		}
	}
	for _, value := range []string{"0000-01-01T00:00:00Z", "2026-10-16T24:00:01Z", "2026-10-16T10:11:12+24:00", "9999-12-31T24:00:00Z"} {
		if sourceTimestamp(value) {
			t.Fatal("invalid timestamp accepted", value)
		}
	}
}
func TestSourceYAMLUnterminatedUnknownLineDoesNotLeakIntoPatch(t *testing.T) {
	raw := []byte("name: Before\nsecret: 'unrelated secret, do not include'")
	next, patches, err := planProject(raw, validProject())
	if err != nil {
		t.Fatal(err)
	}
	patch := minimalPatch("example/PROJECT.yml", raw, next, patches, true)
	if strings.Contains(patch, "unrelated secret") {
		t.Fatal("unterminated unknown line leaked", patch)
	}
	raw = []byte("schema: cag-fleet/1\noperator: 'unrelated operator secret'")
	next, patches, err = planFleet(raw, "example", validFleet())
	if err != nil {
		t.Fatal(err)
	}
	patch = minimalPatch("fleet.yml", raw, next, patches, true)
	if strings.Contains(patch, "unrelated operator") {
		t.Fatal("unterminated unknown fleet line leaked", patch)
	}
}
func TestSourceYAMLNullContextKeepsInlineComment(t *testing.T) {
	raw := []byte("schema: cag-fleet/1\nprojects:\n- path: example\n  classification: project\n  development_state: active\n  note: Before\n  work_context: personal # retain comment\n")
	next, _, err := planFleet(raw, "example", validFleet())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(next, []byte(" # retain comment\n")) || bytes.Contains(next, []byte("work_context")) {
		t.Fatal("comment lost", string(next))
	}
}
func TestSourceYAMLExpandedGraphBound(t *testing.T) {
	var raw strings.Builder
	raw.WriteString("x0: &n0 [a,a,a,a,a,a,a,a,a,a]\n")
	for i := 1; i < 9; i++ {
		fmt.Fprintf(&raw, "x%d: &n%d [", i, i)
		for j := 0; j < 10; j++ {
			if j > 0 {
				raw.WriteByte(',')
			}
			fmt.Fprintf(&raw, "*n%d", i-1)
		}
		raw.WriteString("]\n")
	}
	if _, err := parseSource([]byte(raw.String())); !errors.Is(err, ErrSourceUnpatchable) {
		t.Fatal("expanded graph bound", err)
	}
}

// Apply the generated zero-context unified diff to its captured old lines.
// This verifies the external-owner handoff, including CRLF and missing EOF LF.
func applySourcePatch(t *testing.T, raw []byte, patch string) []byte {
	t.Helper()
	if patch == "" {
		return raw
	}
	lines := strings.SplitAfter(patch, "\n")
	old := patchLines(raw)
	out := []string{}
	cursor := 0
	for i := 2; i < len(lines) && lines[i] != ""; {
		var a, ac, b, bc int
		if _, err := fmt.Sscanf(strings.TrimSuffix(lines[i], "\n"), "@@ -%d,%d +%d,%d @@", &a, &ac, &b, &bc); err != nil {
			t.Fatal("malformed hunk", lines[i], err)
		}
		i++
		start := a - 1
		if ac == 0 {
			start = a
		}
		if start < cursor || start > len(old) {
			t.Fatal("invalid hunk offset", start, cursor)
		}
		out = append(out, old[cursor:start]...)
		cursor = start
		removed, added := 0, 0
		for i < len(lines) && lines[i] != "" && !strings.HasPrefix(lines[i], "@@ ") {
			line := lines[i]
			i++
			if line == "\\ No newline at end of file\n" {
				t.Fatal("unattached EOF marker")
			}
			prefix := line[0]
			line = line[1:]
			if i < len(lines) && lines[i] == "\\ No newline at end of file\n" {
				line = strings.TrimSuffix(line, "\n")
				i++
			}
			switch prefix {
			case '-':
				if cursor >= len(old) || old[cursor] != line {
					t.Fatalf("removed line mismatch: %q", line)
				}
				cursor++
				removed++
			case '+':
				out = append(out, line)
				added++
			default:
				t.Fatal("unexpected context line")
			}
		}
		if removed != ac || added != bc {
			t.Fatal("hunk line counts", removed, ac, added, bc)
		}
	}
	out = append(out, old[cursor:]...)
	return []byte(strings.Join(out, ""))
}
func TestSourceYAMLContextFreePatchesReproduceExactProposals(t *testing.T) {
	for _, raw := range []string{"", "# comment\n", "name: Before # inline\nsecret: keep\n", "name: Before\r\nsecret: keep\r\n", "secret: 'unknown unterminated'"} {
		old := []byte(raw)
		next, patches, err := planProject(old, validProject())
		if err != nil {
			t.Fatal(err)
		}
		patch := minimalPatch("example/PROJECT.yml", old, next, patches, raw != "")
		if !bytes.Equal(applySourcePatch(t, old, patch), next) {
			t.Fatal("project handoff does not reproduce proposed bytes", patch)
		}
	}
	for _, raw := range []string{"", "schema: cag-fleet/1\noperator: 'private'\n", "schema: cag-fleet/1\nprojects:\n- path: example\n  classification: project\n  development_state: paused\n  note: Before\n  work_context: personal # keep\n", "schema: cag-fleet/1\nprojects:\n- path: other\n  classification: project\n  development_state: paused\n  note: Before\n"} {
		old := []byte(raw)
		next, patches, err := planFleet(old, "example", validFleet())
		if err != nil {
			t.Fatal(err)
		}
		patch := minimalPatch("fleet.yml", old, next, patches, raw != "")
		if !bytes.Equal(applySourcePatch(t, old, patch), next) {
			t.Fatal("fleet handoff does not reproduce proposed bytes", patch)
		}
	}
}

// Incomplete declarations may contain no mapping members. Unterminated empty
// layouts are refused; terminated comments/whitespace are preserved verbatim.
func sourceEmptyMappingCases() []struct {
	name, raw string
	patchable bool
} {
	return []struct {
		name, raw string
		patchable bool
	}{
		{"empty", "", true}, {"lf", "\n", true}, {"crlf", "\r\n", true},
		{"space", " ", false}, {"spaces-lf", "  \n", true}, {"spaces-crlf", "  \r\n", true},
		{"tab", "\t", false}, {"tab-lf", "\t\n", false}, {"tab-crlf", "\t\r\n", false},
		{"comment", "# retained comment", false}, {"comment-lf", "# retained comment\n", true}, {"comment-crlf", "# retained comment\r\n", true},
		{"comments", "# first\n# last", false}, {"comments-lf", "# first\n# last\n", true}, {"comments-crlf", "# first\r\n# last\r\n", true},
		{"comments-crlf-unterminated", "# first\r\n# last", false}, {"trailing-whitespace", "# first\n  ", false},
		{"flow-empty", "{}", false}, {"flow-empty-lf", "{}\n", false}, {"flow-empty-crlf", "{}\r\n", false},
		{"normal-unterminated", "unknown: 'private retained value'", true}, {"normal-lf", "# retained\nunknown: 'private retained value'\n", true},
		{"normal-crlf", "# retained\r\nunknown: 'private retained value'\r\n", true},
	}
}
func TestSourceYAMLEmptyMappingInsertionNeverPanics(t *testing.T) {
	for _, tc := range sourceEmptyMappingCases() {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(tc.raw)
			next, patches, err := planProject(raw, validProject())
			if !tc.patchable {
				if !errors.Is(err, ErrSourceUnpatchable) {
					t.Fatal("unsupported layout did not refuse", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(next, raw) {
				t.Fatal("original comments/unknown bytes changed")
			}
			nl, err := newline(raw)
			if err != nil {
				t.Fatal(err)
			}
			if nl == "\r\n" && bytes.Contains(bytes.ReplaceAll(next, []byte("\r\n"), nil), []byte("\n")) {
				t.Fatal("CRLF convention changed")
			}
			patch := minimalPatch("example/PROJECT.yml", raw, next, patches, true)
			if !bytes.Equal(applySourcePatch(t, raw, patch), next) {
				t.Fatal("patch does not reproduce proposal")
			}
			if strings.Contains(patch, "private retained value") {
				t.Fatal("unrelated value disclosed")
			}
		})
	}
}

func TestSourceYAMLFleetRefusesUnsafeIndentAndEmptyMapping(t *testing.T) {
	zeroIndent := "schema: cag-fleet/1\nprojects:\n-\n path: other\n classification: project\n development_state: active\n note: Other\n"
	if _, _, err := planFleet([]byte(zeroIndent), "new", validFleet()); !errors.Is(err, ErrSourceUnpatchable) {
		t.Errorf("unsafe zero-indent layout: %v", err)
	}
	for _, raw := range []string{"# empty document without a final newline", "{}"} {
		if _, _, err := planFleet([]byte(raw), "new", validFleet()); !errors.Is(err, ErrSourceFields) {
			t.Errorf("invalid existing fleet %q: %v", raw, err)
		}
	}
	if _, _, err := planFleet(nil, "new", validFleet()); err != nil {
		t.Fatal("absent fleet cannot be created", err)
	}
}

func TestSourceYAMLReusesValidator(t *testing.T) {
	first, err := sourceValidator()
	if err != nil || first == nil {
		t.Fatal("validator unavailable", err)
	}
	for range 4 {
		t.Run("concurrent", func(t *testing.T) {
			t.Parallel()
			again, err := sourceValidator()
			if err != nil || first != again {
				t.Fatal("validator was not reused", err)
			}
			if _, _, err := planProject(nil, validProject()); err != nil {
				t.Fatal(err)
			}
		})
	}
}
