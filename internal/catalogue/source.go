package catalogue

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var errIdentity = errors.New("invalid Git identity")

func (e *Engine) source(ctx context.Context, root, rel string, previous Object, stamp string, front bool) Object {
	file := filepath.Join(root, rel)
	result := obj(clone(previous))
	result["path"] = file
	result["checked_at"] = stamp
	result["errors"] = []any{}
	read := func() error {
		resolved, err := e.resolve(ctx, file)
		if err != nil {
			return err
		}
		base, err := e.resolve(ctx, root)
		if err != nil {
			return err
		}
		if !within(base, resolved) {
			return fmt.Errorf("%s: source escapes project root", rel)
		}
		before, err := e.fs.Stat(file)
		if err != nil {
			return err
		}
		var data []byte
		if front {
			f, err := e.fs.Open(file)
			if err != nil {
				return err
			}
			defer f.Close()
			info, err := f.Stat()
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("%s: source must be a regular file", filepath.Base(file))
			}
			b := bufio.NewReader(io.LimitReader(f, FileLimit+1))
			first, err := b.ReadBytes('\n')
			if err != nil && err != io.EOF {
				return err
			}
			if strings.Trim(string(first), " \t\r\n\v\f") != "---" {
				return errors.New("STATUS: frontmatter missing")
			}
			data = append(data, first...)
			for {
				line, err := b.ReadBytes('\n')
				data = append(data, line...)
				if len(line) == 0 || len(data) >= FileLimit {
					return errors.New("STATUS: bounded frontmatter terminator missing")
				}
				if strings.Trim(string(line), " \t\r\n\v\f") == "---" {
					break
				}
				if err != nil {
					return errors.New("STATUS: bounded frontmatter terminator missing")
				}
			}
		} else {
			data, err = e.read(ctx, file, FileLimit)
			if err != nil {
				return err
			}
		}
		after, err := e.fs.Stat(file)
		if err != nil {
			return err
		}
		if before.Size() != after.Size() || before.ModTime() != after.ModTime() || !os.SameFile(before, after) {
			return fmt.Errorf("%s: source changed during read", rel)
		}
		fingerprint := Object{"sha256": digest(data), "mtime_ns": before.ModTime().UnixNano(), "size": len(data)}
		result["attempt"] = fingerprint
		if result["sha256"] != fingerprint["sha256"] {
			if front {
				lines := pythonSplitlines(string(data))
				data = []byte(strings.Join(lines[1:len(lines)-1], "\n"))
			}
			value, err := parseYAML(data)
			if err != nil {
				return err
			}
			result["candidate"] = value
		} else {
			result["candidate"] = clone(get(result, "value", Object{}))
		}
		result["candidate_fingerprint"] = fingerprint
		return nil
	}
	if err := read(); err != nil {
		if errors.Is(err, errYAMLCollection) {
			fail("collection-failed")
		}
		message := err.Error()
		if errors.Is(err, fs.ErrNotExist) {
			message = rel + ": missing"
		}
		result["errors"] = short([]string{message})
	}
	return result
}
func acceptSource(source Object, findings []string, stamp string) Object {
	r := obj(clone(source))
	if !truth(r["errors"]) {
		r["errors"] = short(findings)
	}
	if !truth(r["errors"]) {
		fp := obj(r["candidate_fingerprint"])
		if !reflect.DeepEqual(r["sha256"], fp["sha256"]) || fmt.Sprint(r["mtime_ns"]) != fmt.Sprint(fp["mtime_ns"]) {
			r["metadata_at"] = stamp
		}
		for k, v := range fp {
			r[k] = v
		}
		r["value"] = r["candidate"]
	}
	delete(r, "candidate")
	delete(r, "candidate_fingerprint")
	r["stale"] = truth(r["errors"]) && truth(r["value"])
	return r
}
func (e *Engine) collectSources(ctx context.Context, root string, previous Object, stamp string, id Object) Object {
	m := e.source(ctx, root, "PROJECT.yml", obj(previous["manifest"]), stamp, false)
	errs := []string{}
	if _, ok := m["candidate"]; ok {
		errs = e.projectErrors(ctx, obj(m["candidate"]), root)
	}
	m = acceptSource(m, errs, stamp)
	t := e.source(ctx, root, "TOOLS.yml", obj(previous["tools"]), stamp, false)
	errs = []string{}
	if v, ok := t["candidate"]; ok {
		errs = e.toolsErrors(ctx, v, root, obj(m["value"]))
		if truth(m["errors"]) && fmt.Sprint(m["errors"]) != "[PROJECT.yml: missing]" {
			errs = append(errs, "TOOLS.yml: owner PROJECT.yml has errors")
		}
	}
	t = acceptSource(t, errs, stamp)
	s := acceptSource(e.source(ctx, root, "docs/STATUS.md", obj(previous["status"]), stamp, true), nil, stamp)
	sources := Object{"manifest": m, "tools": t, "status": s}
	for _, value := range sources {
		source := obj(value)
		if !truth(source["errors"]) {
			source["revision"] = id["revision"]
			source["branch"] = id["branch"]
		}
	}
	return sources
}
func (e *Engine) projectErrors(ctx context.Context, value Object, root string) []string {
	di, err := e.validator.projectDiagnostics(value, "PROJECT.yml")
	if err != nil {
		fail("validator-unavailable")
	}
	errs := []string{}
	for _, d := range di {
		field := strings.ReplaceAll(strings.TrimPrefix(d.InstancePath, "/"), "/", ".")
		if field == "" {
			field = "PROJECT.yml"
		}
		message := field + ": schema " + d.Category + " violation"
		if d.Category == "pattern" {
			message = field + ": " + display(valueAt(value, d.InstancePath)) + " does not match expected pattern"
		}
		errs = append(errs, message)
		if len(errs) >= 12 {
			break
		}
	}
	if v, ok := value["catalogue"]; ok && v != nil {
		errs = append(errs, e.descriptorErrors(ctx, v, root, false, value)...)
	}
	if entry, ok := value["entry"]; ok && entry != nil {
		path, ok := entry.(string)
		if !ok || path == "" || filepath.IsAbs(path) {
			errs = append(errs, "PROJECT.yml: entry must be a contained relative file")
		} else {
			base, _ := e.resolve(ctx, root)
			target, err := e.resolve(ctx, root+"/"+path)
			if err != nil || !within(base, target) || !e.isFile(filepath.Join(root, path)) {
				errs = append(errs, "PROJECT.yml: entry is missing or escapes project root")
			}
		}
	}
	return texts(short(errs))
}
func valueAt(v any, pointer string) any {
	for _, k := range strings.Split(strings.TrimPrefix(pointer, "/"), "/") {
		k = strings.ReplaceAll(strings.ReplaceAll(k, "~1", "/"), "~0", "~")
		if a, ok := v.([]any); ok {
			i, _ := strconv.Atoi(k)
			if i < 0 || i >= len(a) {
				return nil
			}
			v = a[i]
		} else {
			v = obj(v)[k]
		}
	}
	return v
}

// Owner-specific checks supplement JSON Schema, including explicit RFC3339,
// duplicate local identities, contained authored paths and tool references.
func duplicateIDs(items any, label string) []string {
	seen := map[string]bool{}
	out := []string{}
	for i, item := range arr(items) {
		if i >= 128 {
			break
		}
		sid, ok := obj(item)["id"].(string)
		if ok {
			if seen[sid] {
				out = append(out, fmt.Sprintf("%s: duplicate id %s", label, display(sid)))
			}
			seen[sid] = true
		}
	}
	return out
}
func (e *Engine) pathErrors(ctx context.Context, value any, root, label string, file bool) []string {
	p, ok := value.(string)
	if !ok || p == "" {
		return nil
	}
	if filepath.IsAbs(p) || strings.Contains(p, "\\") || strings.ContainsRune(p, 0) || strings.Contains("/"+p+"/", "/../") {
		return nil
	}
	target, err := e.resolve(ctx, root+"/"+p)
	base, _ := e.resolve(ctx, root)
	if err != nil || !within(base, target) {
		return []string{label + " escapes the repository or cannot be resolved: " + p}
	}
	if file && !e.isFile(target) || !file && !e.isFile(target) && !e.isDir(target) {
		kind := "path"
		if file {
			kind = "file"
		}
		return []string{label + " points at missing " + kind + ": " + p}
	}
	return nil
}
func (e *Engine) descriptorErrors(ctx context.Context, value any, root string, tool bool, manifest Object) []string {
	schema, err := e.validator.SchemaDocument("project")
	if err != nil {
		fail("validator-unavailable")
	}
	shape := obj(obj(schema["properties"])["catalogue"])
	order := e.validator.orders["project"].child("properties", "catalogue")
	label := "catalogue"
	if tool {
		schema, err = e.validator.SchemaDocument("tools")
		if err != nil {
			fail("validator-unavailable")
		}
		shape = obj(obj(obj(schema["properties"])["tools"])["items"])
		label = "tool"
		order = e.validator.orders["tools"].child("properties", "tools", "items")
	}
	out := e.shapeErrors(value, shape, label, order)
	m, ok := value.(map[string]any)
	if !ok {
		return out
	}
	out = append(out, duplicateIDs(m["capabilities"], label+".capabilities")...)
	if cover, ok := m["cover"].(map[string]any); ok {
		out = append(out, e.pathErrors(ctx, cover["path"], root, label+".cover.path", true)...)
	}
	if !tool {
		return limitErrors(out)
	}
	out = append(out, e.pathErrors(ctx, m["path"], root, "tool.path", false)...)
	out = append(out, e.pathErrors(ctx, m["entry"], root, "tool.entry", true)...)
	ids := map[string]bool{}
	for _, s := range arr(manifest["surfaces"]) {
		ids[str(obj(s)["id"])] = true
	}
	for i, v := range arr(m["endpoints"]) {
		if i >= 12 {
			break
		}
		ref := obj(v)
		l := fmt.Sprintf("tool.endpoints[%d]", i)
		kind := ref["kind"]
		_, has := ref["id"]
		if kind == "surface" && !has {
			out = append(out, l+": surface reference requires id")
		}
		if kind == "production" && has {
			out = append(out, l+": production reference has no id")
		}
		if kind == "surface" && !ids[str(ref["id"])] {
			out = append(out, l+": unknown surface id "+display(ref["id"]))
		}
		if kind == "production" && trim(str(manifest["production"])) == "" {
			out = append(out, l+": PROJECT.yml has no production endpoint")
		}
	}
	return limitErrors(out)
}
func limitErrors(a []string) []string {
	if len(a) > 100 {
		return a[:100]
	}
	return a
}
func (e *Engine) toolsErrors(ctx context.Context, value any, root string, manifest Object) []string {
	schema, err := e.validator.SchemaDocument("tools")
	if err != nil {
		fail("validator-unavailable")
	}
	out := e.shapeErrors(value, schema, "TOOLS.yml", e.validator.orders["tools"])
	out = append(out, duplicateIDs(obj(value)["tools"], "TOOLS.yml.tools")...)
	for i, item := range arr(obj(value)["tools"]) {
		if i >= 128 {
			break
		}
		shape := obj(obj(obj(schema["properties"])["tools"])["items"])
		shapeErrors := e.shapeErrors(item, shape, "tool", e.validator.orders["tools"].child("properties", "tools", "items"))
		extra := e.descriptorErrors(ctx, item, root, true, manifest)
		for _, msg := range extra {
			found := false
			for _, s := range shapeErrors {
				if s == msg {
					found = true
				}
			}
			if !found {
				out = append(out, fmt.Sprintf("TOOLS.yml.tools[%d]: %s", i, msg))
			}
		}
		if len(out) >= 100 {
			break
		}
	}
	return limitErrors(out)
}

var rfcRE = regexp.MustCompile(`\A\d{4}-\d{2}-\d{2}[Tt]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:[Zz]|[+-]\d{2}:\d{2})\z`)

func (e *Engine) shapeErrors(value any, schema Object, label string, order *schemaOrder) []string {
	if order == nil {
		fail("validator-unavailable")
	}
	out := []string{}
	expected := str(schema["type"])
	correct := true
	switch expected {
	case "object":
		_, correct = value.(map[string]any)
	case "array":
		_, correct = value.([]any)
	case "string":
		_, correct = value.(string)
	}
	if !correct {
		return []string{label + " must be " + expected}
	}
	if v, ok := schema["const"]; ok && !reflect.DeepEqual(v, value) {
		out = append(out, label+" must be "+display(v))
	}
	if v, ok := schema["enum"]; ok {
		found := false
		for _, c := range arr(v) {
			if reflect.DeepEqual(c, value) {
				found = true
			}
		}
		if !found {
			out = append(out, label+" must be one of owner vocabulary")
		}
	}
	if m, ok := value.(map[string]any); ok && expected == "object" {
		properties := obj(schema["properties"])
		for _, r := range arr(schema["required"]) {
			if _, ok := m[str(r)]; !ok {
				out = append(out, label+": missing "+str(r))
			}
		}
		unknown := []string{}
		for k := range m {
			if _, ok := properties[k]; !ok {
				unknown = append(unknown, k)
			}
		}
		if len(unknown) > 0 {
			out = append(out, label+": unknown keys")
		}
		for _, pair := range order.child("properties").pairs {
			key := pair.key
			if v, ok := m[key]; ok {
				out = append(out, e.shapeErrors(v, obj(properties[key]), label+"."+key, pair.value)...)
			}
		}
	}
	if a, ok := value.([]any); ok && expected == "array" {
		max := intNumber(schema["maxItems"])
		if len(a) > max {
			out = append(out, fmt.Sprintf("%s has %d entries (max %d)", label, len(a), max))
		}
		valid := []any{}
		for i, item := range a {
			if i >= max {
				break
			}
			errs := e.shapeErrors(item, obj(schema["items"]), fmt.Sprintf("%s[%d]", label, i), order.child("items"))
			if len(errs) == 0 {
				for _, prev := range valid {
					if reflect.DeepEqual(item, prev) {
						out = append(out, fmt.Sprintf("%s[%d] duplicates an entry", label, i))
						break
					}
				}
				valid = append(valid, item)
			}
			out = append(out, errs...)
			if len(out) >= 100 {
				return limitErrors(out)
			}
		}
	}
	if s, ok := value.(string); ok && expected == "string" {
		n := utf8.RuneCountInString(s)
		min := intNumber(schema["minLength"])
		max := n
		if v, ok := schema["maxLength"]; ok {
			max = intNumber(v)
		}
		if n < min || n > max {
			out = append(out, label+" length outside owner bounds")
		}
		if pattern, ok := schema["pattern"].(string); ok {
			di, err := e.validator.ValidatePattern(pattern, s)
			if err != nil {
				fail("validator-unavailable")
			}
			if !di {
				out = append(out, label+" has invalid format")
			}
		}
		if schema["format"] == "date-time" {
			if !ownerTimestamp(s) {
				out = append(out, label+" must be an RFC 3339 timestamp with timezone")
			}
		}
	}
	return out
}
func intNumber(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	}
	n, _ := strconv.Atoi(fmt.Sprint(v))
	return n
}

// Match the pinned Python3.15 datetime boundary, including hour24 rollover
// only when minute, second and the first six fractional digits are zero.
func ownerTimestamp(s string) bool {
	if !rfcRE.MatchString(s) || s[:4] == "0000" {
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
	if rollover && (parsed.Minute() != 0 || parsed.Second() != 0 || parsed.Nanosecond()/1000 != 0 || parsed.AddDate(0, 0, 1).Year() > 9999) {
		return false
	}
	return true
}
