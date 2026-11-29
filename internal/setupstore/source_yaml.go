//go:build !windows

package setupstore

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	catalogue "github.com/jochenrieger/aid/internal/catalogue"
	yaml "go.yaml.in/yaml/v3"
)

var projectKeys = []string{"schema", "name", "kind", "org", "hosting", "phase", "cadence", "importance", "entry"}
var fleetKeys = []string{"classification", "development_state", "note", "work_context"}

type sourceYAML struct {
	raw    []byte
	object catalogue.Object
	node   *yaml.Node
}
type bytePatch struct {
	start, end int
	value      []byte
}

// parseSource always uses the owner constructor before touching its AST. Its
// generic mapping parser bounds depth, events, expanded weight and JSON size.
func parseSource(raw []byte) (*sourceYAML, error) {
	if len(raw) > SourceFileLimit || !utf8.Valid(raw) {
		return nil, ErrSourceUnpatchable
	}
	object, err := catalogue.ParseFleetSource(raw)
	if err != nil {
		return nil, ErrSourceUnpatchable
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return &sourceYAML{raw: bytes.Clone(raw), object: object, node: &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}}, nil
	}
	var doc, extra yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	decodeErr := dec.Decode(&doc)
	if decodeErr == io.EOF {
		return &sourceYAML{raw: bytes.Clone(raw), object: object, node: &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}}, nil
	}
	if decodeErr != nil || dec.Decode(&extra) != io.EOF || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, ErrSourceUnpatchable
	}
	var safe func(*yaml.Node) bool
	safe = func(n *yaml.Node) bool {
		if n.Anchor != "" || n.Kind == yaml.AliasNode || n.Style&yaml.TaggedStyle != 0 {
			return false
		}
		if n.Kind == yaml.MappingNode {
			if n.Tag != "!!map" {
				return false
			}
			seen := map[string]bool{}
			for i := 0; i < len(n.Content); i += 2 {
				k := n.Content[i]
				if k.Kind != yaml.ScalarNode || k.Tag != "!!str" || k.Value == "<<" || seen[k.Value] {
					return false
				}
				seen[k.Value] = true
			}
		}
		if n.Kind == yaml.SequenceNode && n.Tag != "!!seq" {
			return false
		}
		for _, c := range n.Content {
			if !safe(c) {
				return false
			}
		}
		return true
	}
	if !safe(doc.Content[0]) {
		return nil, ErrSourceUnpatchable
	}
	return &sourceYAML{raw: bytes.Clone(raw), object: object, node: doc.Content[0]}, nil
}
func fieldNode(n *yaml.Node, key string) (*yaml.Node, *yaml.Node) {
	for i := 0; i < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i], n.Content[i+1]
		}
	}
	return nil, nil
}
func jsonScalar(v string) string { b, _ := json.Marshal(v); return string(b) }
func newline(raw []byte) (string, error) {
	if bytes.Contains(raw, []byte("\r\n")) {
		if bytes.Contains(bytes.ReplaceAll(raw, []byte("\r\n"), nil), []byte("\n")) {
			return "", ErrSourceUnpatchable
		}
		return "\r\n", nil
	}
	if bytes.ContainsRune(raw, '\r') {
		return "", ErrSourceUnpatchable
	}
	return "\n", nil
}
func lineStart(raw []byte, line int) (int, error) {
	if line < 1 {
		return 0, ErrSourceUnpatchable
	}
	pos := 0
	for i := 1; i < line; i++ {
		at := bytes.IndexByte(raw[pos:], '\n')
		if at < 0 {
			return 0, ErrSourceUnpatchable
		}
		pos += at + 1
	}
	return pos, nil
}
func nodeOffset(raw []byte, n *yaml.Node) (int, error) {
	start, err := lineStart(raw, n.Line)
	if err != nil {
		return 0, err
	}
	for i := 1; i < n.Column; i++ {
		if start >= len(raw) {
			return 0, ErrSourceUnpatchable
		}
		_, size := utf8.DecodeRune(raw[start:])
		start += size
	}
	return start, nil
}
func scalarSpan(raw []byte, n *yaml.Node) (int, int, error) {
	if n.Kind != yaml.ScalarNode || n.Style&(yaml.LiteralStyle|yaml.FoldedStyle|yaml.FlowStyle|yaml.TaggedStyle) != 0 || strings.ContainsAny(n.Value, "\r\n") {
		return 0, 0, ErrSourceUnpatchable
	}
	start, err := nodeOffset(raw, n)
	if err != nil || start >= len(raw) {
		return 0, 0, ErrSourceUnpatchable
	}
	end := start
	if raw[start] == '\'' || raw[start] == '"' {
		quote := raw[start]
		end++
		for end < len(raw) && raw[end] != '\n' && raw[end] != '\r' {
			if quote == '"' && raw[end] == '\\' {
				end += 2
				continue
			}
			if raw[end] == quote {
				if quote == '\'' && end+1 < len(raw) && raw[end+1] == '\'' {
					end += 2
					continue
				}
				return start, end + 1, nil
			}
			end++
		}
		return 0, 0, ErrSourceUnpatchable
	}
	for end < len(raw) && raw[end] != '\n' && raw[end] != '\r' {
		if raw[end] == '#' && (end == start || raw[end-1] == ' ' || raw[end-1] == '\t') {
			break
		}
		end++
	}
	for end > start && (raw[end-1] == ' ' || raw[end-1] == '\t') {
		end--
	}
	if end == start {
		return 0, 0, ErrSourceUnpatchable
	}
	return start, end, nil
}
func nodeLastLine(n *yaml.Node) int {
	last := n.Line
	for _, c := range n.Content {
		last = max(last, nodeLastLine(c))
	}
	if n.Kind == yaml.ScalarNode {
		last += strings.Count(n.Value, "\n")
	}
	return last
}
func afterNode(raw []byte, n *yaml.Node) (int, error) {
	start, err := lineStart(raw, nodeLastLine(n))
	if err != nil {
		return 0, err
	}
	if next := bytes.IndexByte(raw[start:], '\n'); next >= 0 {
		return start + next + 1, nil
	}
	return len(raw), nil
}

// patchMapping edits scalar byte spans only. Unknown subtrees are never encoded.
func patchMapping(y *sourceYAML, n *yaml.Node, keys []string, values map[string]*string, indent int) ([]bytePatch, error) {
	if n.Kind != yaml.MappingNode || n.Style&yaml.FlowStyle != 0 {
		return nil, ErrSourceUnpatchable
	}
	nl, err := newline(y.raw)
	if err != nil {
		return nil, err
	}
	out := []bytePatch{}
	var appendText strings.Builder
	for _, key := range keys {
		value := values[key]
		k, v := fieldNode(n, key)
		if v == nil {
			if value != nil {
				appendText.WriteString(strings.Repeat(" ", indent) + key + ": " + jsonScalar(*value) + nl)
			}
			continue
		}
		if value == nil {
			// Remove precisely this member; leave standalone comments in place.
			if k.Line != v.Line {
				return nil, ErrSourceUnpatchable
			}
			_, valueEnd, err := scalarSpan(y.raw, v)
			if err != nil {
				return nil, err
			}
			start, _ := lineStart(y.raw, k.Line)
			end, err := afterNode(y.raw, v)
			if err != nil {
				return nil, err
			}
			if bytes.ContainsRune(y.raw[valueEnd:end], '#') {
				end = valueEnd
			}
			out = append(out, bytePatch{start, end, nil})
			continue
		}
		if old, ok := yScalar(n, key); ok && old == *value {
			continue
		}
		start, end, err := scalarSpan(y.raw, v)
		if err != nil || k.Line != v.Line {
			return nil, ErrSourceUnpatchable
		}
		out = append(out, bytePatch{start, end, []byte(jsonScalar(*value))})
	}
	if appendText.Len() > 0 {
		at := len(y.raw)
		if len(n.Content) > 0 {
			at, err = afterNode(y.raw, n)
			if err != nil {
				return nil, err
			}
		}
		text := appendText.String()
		if at > 0 && y.raw[at-1] != '\n' {
			// Empty/comment-only mappings have no member at which to insert.
			// Refuse the unterminated layout without changing its bytes or
			// including the unrelated last line in the handoff patch.
			if len(n.Content) == 0 {
				return nil, ErrSourceUnpatchable
			}
			// Inserting after an unrelated unterminated line would include its bytes
			// in the handoff hunk. Insert within the same mapping before that line.
			if n == y.node {
				at, err = lineStart(y.raw, n.Content[0].Line)
			} else {
				at, err = afterNode(y.raw, n.Content[1])
				if at == len(y.raw) {
					return nil, ErrSourceUnpatchable
				}
			}
			if err != nil {
				return nil, err
			}
		}
		out = append(out, bytePatch{at, at, []byte(text)})
	}
	return out, nil
}
func yScalar(n *yaml.Node, key string) (string, bool) {
	_, v := fieldNode(n, key)
	if v == nil || v.Kind != yaml.ScalarNode {
		return "", false
	}
	return v.Value, true
}
func applyBytePatches(raw []byte, patches []bytePatch) ([]byte, error) {
	sort.SliceStable(patches, func(i, j int) bool { return patches[i].start < patches[j].start })
	out := []byte{}
	cursor := 0
	for _, p := range patches {
		if p.start < cursor || p.end < p.start || p.end > len(raw) {
			return nil, ErrSourceUnpatchable
		}
		out = append(out, raw[cursor:p.start]...)
		out = append(out, p.value...)
		cursor = p.end
	}
	out = append(out, raw[cursor:]...)
	if len(out) > SourceFileLimit {
		return nil, ErrSourceUnpatchable
	}
	return out, nil
}

var sourceValidator = sync.OnceValues(catalogue.NewValidator)

func validateSource(name string, obj catalogue.Object) error {
	validator, err := sourceValidator()
	if err != nil {
		return ErrSourceUnpatchable
	}
	di, err := validator.Validate(name, obj, "")
	if err != nil {
		return ErrSourceUnpatchable
	}
	if len(di) > 0 {
		return ErrSourceFields
	}
	return nil
}
func projectValues(p *ProjectFields) map[string]*string {
	return map[string]*string{"schema": &p.Schema, "name": &p.Name, "kind": &p.Kind, "org": &p.Org, "hosting": &p.Hosting, "phase": &p.Phase, "cadence": &p.Cadence, "importance": &p.Importance, "entry": &p.Entry}
}
func planProject(raw []byte, p *ProjectFields) ([]byte, []bytePatch, error) {
	if p.Schema != "cag-project/2" || (p.Org != "connecta" && p.Org != "jr") {
		return nil, nil, ErrSourceFields
	}
	y, err := parseSource(raw)
	if err != nil {
		return nil, nil, err
	}
	values := projectValues(p)
	for _, v := range values {
		if v == nil || *v == "" {
			return nil, nil, ErrSourceFields
		}
	}
	patches, err := patchMapping(y, y.node, projectKeys, values, 0)
	if err != nil {
		return nil, nil, err
	}
	next, err := applyBytePatches(raw, patches)
	if err != nil {
		return nil, nil, err
	}
	parsed, err := parseSource(next)
	if err != nil {
		return nil, nil, err
	}
	expected := cloneObject(y.object)
	for k, v := range values {
		expected[k] = *v
	}
	if !reflect.DeepEqual(parsed.object, expected) {
		return nil, nil, ErrSourceUnpatchable
	}
	if err := validateSource("project", parsed.object); err != nil {
		return nil, nil, err
	}
	if err := projectSemantics(parsed.object); err != nil {
		return nil, nil, err
	}
	return next, patches, nil
}
func cloneObject(obj catalogue.Object) catalogue.Object {
	b, _ := json.Marshal(obj)
	var out catalogue.Object
	_ = json.Unmarshal(b, &out)
	return out
}
func asObject(v any) catalogue.Object {
	if m, ok := v.(map[string]any); ok {
		return catalogue.Object(m)
	}
	if m, ok := v.(catalogue.Object); ok {
		return m
	}
	return catalogue.Object{}
}
func asArray(v any) []any { a, _ := v.([]any); return a }
func sourceNorm(s string) string {
	return strings.Trim(strings.TrimFunc(s, func(r rune) bool {
		return r >= 0x1c && r <= 0x1f || strings.ContainsRune(" \t\n\v\f\r\u0085\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000", r)
	}), "/")
}
func stringField(m catalogue.Object, k string) string { v, _ := m[k].(string); return v }
func safeFleetRel(s string) bool {
	return s != "" && !filepath.IsAbs(s) && !strings.Contains("/"+s+"/", "/../")
}

// fleetSemantics mirrors the pinned owner's non-collection semantic guards.
// Focus existence is checked separately using held metadata, not the engine.
func fleetSemantics(obj catalogue.Object) error {
	normalized := cloneObject(obj)
	for _, v := range asArray(normalized["defaults"]) {
		m := asObject(v)
		if s, ok := m["match"].(string); ok {
			m["match"] = []any{s}
		}
	}
	if err := validateSource("fleet", normalized); err != nil {
		return err
	}
	for _, section := range []string{"hosts", "defaults"} {
		for _, v := range asArray(obj[section]) {
			m := asObject(v)
			s, ok := m["match"].(string)
			if ok && s == "" || !ok && len(asArray(m["match"])) == 0 {
				return ErrSourceFields
			}
		}
	}
	trusted := map[string]bool{}
	for _, section := range []string{"exclude", "exempt", "trusted_runners"} {
		for _, v := range asArray(obj[section]) {
			m := asObject(v)
			p := sourceNorm(stringField(m, "path"))
			if !safeFleetRel(p) {
				return ErrSourceFields
			}
			if section == "trusted_runners" {
				if trusted[p] || strings.ContainsAny(p, "*?[]") || stringField(m, "reason") == "" {
					return ErrSourceFields
				}
				trusted[p] = true
			}
		}
	}
	seen, former := map[string]bool{}, map[string]string{}
	for _, v := range asArray(obj["projects"]) {
		m := asObject(v)
		p := sourceNorm(stringField(m, "path"))
		if !safeFleetRel(p) || seen[p] || stringField(m, "note") == "" {
			return ErrSourceFields
		}
		seen[p] = true
		for _, v := range asArray(m["former_paths"]) {
			s, _ := v.(string)
			s = sourceNorm(s)
			if !safeFleetRel(s) || strings.ContainsAny(s, "*?[]") || s == p || former[s] != "" && former[s] != p {
				return ErrSourceFields
			}
			former[s] = p
		}
		if m["classification"] == "reference" && (stringField(m, "analysis_batch") != "" || !safeFleetRel(sourceNorm(stringField(m, "canonical_project")))) {
			return ErrSourceFields
		}
	}
	for p := range former {
		if seen[p] {
			return ErrSourceFields
		}
	}
	return nil
}
func fleetEntry(obj catalogue.Object, rel string) (catalogue.Object, int) {
	found := catalogue.Object{}
	index := -1
	for i, v := range asArray(obj["projects"]) {
		m := asObject(v)
		if sourceNorm(stringField(m, "path")) == rel {
			if index >= 0 {
				return nil, -2
			}
			found, index = m, i
		}
	}
	return found, index
}
func planFleet(raw []byte, rel string, f *FleetFields) ([]byte, []bytePatch, error) {
	y, err := parseSource(raw)
	if err != nil {
		return nil, nil, err
	}
	if len(raw) > 0 {
		if err := fleetSemantics(y.object); err != nil {
			return nil, nil, err
		}
	}
	entry, index := fleetEntry(y.object, rel)
	if index == -2 {
		return nil, nil, ErrSourceFields
	}
	values := map[string]*string{"classification": &f.Classification, "development_state": &f.DevelopmentState, "note": &f.Note, "work_context": f.WorkContext}
	expected := cloneObject(y.object)
	patches := []bytePatch{}
	nl, err := newline(raw)
	if err != nil {
		return nil, nil, err
	}
	if len(expected) == 0 {
		expected["schema"] = "cag-fleet/1"
		prefix := ""
		if len(raw) > 0 && raw[len(raw)-1] != '\n' {
			prefix = nl
		}
		patches = append(patches, bytePatch{len(raw), len(raw), []byte(prefix + "schema: cag-fleet/1" + nl)})
	}
	_, projects := fieldNode(y.node, "projects")
	if index >= 0 {
		if projects == nil || projects.Kind != yaml.SequenceNode || projects.Style&yaml.FlowStyle != 0 || index >= len(projects.Content) {
			return nil, nil, ErrSourceUnpatchable
		}
		node := projects.Content[index]
		indent := node.Column - 1
		patches, err = patchMapping(y, node, fleetKeys, values, indent)
		if err != nil {
			return nil, nil, err
		}
		entry = asObject(asArray(expected["projects"])[index])
	} else {
		entry = catalogue.Object{"path": rel}
		list := asArray(expected["projects"])
		expected["projects"] = append(list, entry)
		var text strings.Builder
		indent := 2
		at := len(raw)
		if projects == nil {
			text.WriteString("projects:" + nl)
		} else {
			if projects.Kind != yaml.SequenceNode || projects.Style&yaml.FlowStyle != 0 || len(projects.Content) == 0 {
				return nil, nil, ErrSourceUnpatchable
			}
			indent = projects.Content[0].Column - 3
			if indent < 0 {
				return nil, nil, ErrSourceUnpatchable
			}
			at, err = afterNode(raw, projects)
			if err != nil {
				return nil, nil, err
			}
		}
		text.WriteString(strings.Repeat(" ", indent) + "- path: " + jsonScalar(rel) + nl)
		for _, k := range fleetKeys {
			if v := values[k]; v != nil {
				text.WriteString(strings.Repeat(" ", indent+2) + k + ": " + jsonScalar(*v) + nl)
			}
		}
		if at > 0 && raw[at-1] != '\n' {
			if projects != nil || len(y.node.Content) == 0 {
				return nil, nil, ErrSourceUnpatchable
			}
			at, err = lineStart(raw, y.node.Content[0].Line)
			if err != nil {
				return nil, nil, err
			}
		}
		patches = append(patches, bytePatch{at, at, []byte(text.String())})
	}
	for k, v := range values {
		if v == nil {
			delete(entry, k)
		} else {
			entry[k] = *v
		}
	}
	next, err := applyBytePatches(raw, patches)
	if err != nil {
		return nil, nil, err
	}
	parsed, err := parseSource(next)
	if err != nil {
		return nil, nil, err
	}
	if !reflect.DeepEqual(parsed.object, expected) {
		return nil, nil, ErrSourceUnpatchable
	}
	if err := fleetSemantics(parsed.object); err != nil {
		return nil, nil, err
	}
	return next, patches, nil
}

// minimalPatch emits independent context-free line hunks, never unchanged
// declarations between changed members. Patch bytes live only in the preview.
func minimalPatch(target string, raw, next []byte, patches []bytePatch, exists bool) string {
	if bytes.Equal(raw, next) {
		return ""
	}
	// Each byte edit covers at most one scalar line or an insertion. Coalesce
	// overlapping line ranges so hunks remain applicable even on one-line maps.
	type span struct{ start, end int }
	spans := []span{}
	for _, p := range patches {
		start := p.start
		for start > 0 && raw[start-1] != '\n' {
			start--
		}
		end := p.end
		if end > p.start && (end == 0 || raw[end-1] != '\n') {
			for end < len(raw) && raw[end] != '\n' {
				end++
			}
			if end < len(raw) {
				end++
			}
		}
		if p.start == p.end && p.start == len(raw) && p.start > 0 && raw[p.start-1] != '\n' {
			end = p.end
		}
		if len(spans) > 0 && start <= spans[len(spans)-1].end {
			spans[len(spans)-1].end = max(end, spans[len(spans)-1].end)
		} else {
			spans = append(spans, span{start, end})
		}
	}
	var out strings.Builder
	oldTarget := "a/" + target
	if !exists {
		oldTarget = "/dev/null"
	}
	fmt.Fprintf(&out, "--- %s\n+++ b/%s\n", oldTarget, target)
	delta := 0
	for _, s := range spans {
		local := []bytePatch{}
		for _, p := range patches {
			if p.start >= s.start && p.end <= s.end {
				local = append(local, bytePatch{p.start - s.start, p.end - s.start, p.value})
			}
		}
		old := raw[s.start:s.end]
		updated, _ := applyBytePatches(old, local)
		oldLines, newLines := patchLines(old), patchLines(updated)
		oldStart := bytes.Count(raw[:s.start], []byte("\n")) + 1
		newStart := oldStart + delta
		a, b := oldStart, newStart
		if len(oldLines) == 0 {
			a--
		}
		if len(newLines) == 0 {
			b--
		}
		fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n", a, len(oldLines), b, len(newLines))
		for _, item := range []struct {
			prefix string
			lines  []string
		}{{"-", oldLines}, {"+", newLines}} {
			for _, line := range item.lines {
				out.WriteString(item.prefix + line)
				if !strings.HasSuffix(line, "\n") {
					out.WriteString("\n\\ No newline at end of file\n")
				}
			}
		}
		delta += len(newLines) - len(oldLines)
	}
	return out.String()
}
func patchLines(raw []byte) []string {
	if len(raw) == 0 {
		return nil
	}
	lines := strings.SplitAfter(string(raw), "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// These are the pinned owner's PROJECT-specific guards beyond JSON Schema.
// Contained entry and cover existence are proved separately using metadata.
func projectSemantics(obj catalogue.Object) error {
	descriptor := asObject(obj["catalogue"])
	seen := map[string]bool{}
	for _, v := range asArray(descriptor["capabilities"]) {
		id := stringField(asObject(v), "id")
		if seen[id] {
			return ErrSourceFields
		}
		seen[id] = true
	}
	cover := asObject(descriptor["cover"])
	if len(cover) > 0 && !sourceTimestamp(stringField(cover, "captured_at")) {
		return ErrSourceFields
	}
	return nil
}

var sourceRFC3339 = regexp.MustCompile(`\A\d{4}-\d{2}-\d{2}[Tt]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:[Zz]|[+-]\d{2}:\d{2})\z`)

func sourceTimestamp(s string) bool {
	if !sourceRFC3339.MatchString(s) || s[:4] == "0000" {
		return false
	}
	if len(s) >= 6 && (s[len(s)-6] == '+' || s[len(s)-6] == '-') {
		h, _ := strconv.Atoi(s[len(s)-5 : len(s)-3])
		m, _ := strconv.Atoi(s[len(s)-2:])
		if h > 23 || m > 59 {
			return false
		}
	}
	normalized := strings.ReplaceAll(strings.ReplaceAll(s, "t", "T"), "z", "Z")
	rollover := normalized[11:13] == "24"
	if rollover {
		normalized = normalized[:11] + "00" + normalized[13:]
	}
	parsed, err := time.Parse(time.RFC3339Nano, normalized)
	if err != nil {
		return false
	}
	return !rollover || parsed.Minute() == 0 && parsed.Second() == 0 && parsed.Nanosecond()/1000 == 0 && parsed.AddDate(0, 0, 1).Year() <= 9999
}
