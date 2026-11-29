package catalogue

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

type fleet struct {
	projects          map[string]Object
	exclude, defaults []any
	source            *FleetSource
}

func trim(s string) string {
	return strings.TrimFunc(s, func(r rune) bool {
		return r >= '\x1c' && r <= '\x1f' || strings.ContainsRune(" \t\n\v\f\r\u0085\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000", r)
	})
}
func norm(s string) string { return strings.Trim(trim(s), "/") }
func glob(s, pattern string) bool {
	runes := []rune(pattern)
	var b strings.Builder
	b.WriteString("(?s)\\A")
	for i := 0; i < len(runes); i++ {
		switch runes[i] {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		case '[':
			start := i + 1
			j := start
			if j < len(runes) && runes[j] == '!' {
				j++
			}
			if j < len(runes) && runes[j] == ']' {
				j++
			}
			for j < len(runes) && runes[j] != ']' {
				j++
			}
			if j == len(runes) {
				b.WriteString(`\[`)
			} else {
				b.WriteString(fnmatchClass(runes, start, j))
				i = j
			}
		default:
			b.WriteString(regexp.QuoteMeta(string(runes[i])))
		}
	}
	b.WriteString("\\z")
	r, err := regexp.Compile(b.String())
	return err == nil && r.MatchString(s)
}
func matches(rel, p string) bool {
	p = norm(p)
	return rel == p || strings.HasPrefix(rel, p+"/") || glob(rel, p)
}
func (f *fleet) isExcluded(rel string) bool {
	for _, x := range f.exclude {
		if matches(rel, str(obj(x)["path"])) {
			return true
		}
	}
	return false
}
func (f *fleet) paths() []string {
	m := Object{}
	for rel, x := range f.projects {
		m[rel] = true
		if s := str(x["canonical_project"]); s != "" {
			m[filepath.Clean(s)] = true
		}
	}
	return keys(m)
}
func (f *fleet) defaultContext(rel string) string {
	for _, d := range f.defaults {
		x := obj(d)
		p := arr(x["match"])
		if s, ok := x["match"].(string); ok {
			p = vals(s)
		}
		for _, s := range p {
			if matches(rel, str(s)) || glob(filepath.Base(rel), norm(str(s))) {
				return str(x["work_context"])
			}
		}
	}
	return ""
}
func validRel(s string) bool {
	return !filepath.IsAbs(s) && s != "" && !strings.Contains("/"+s+"/", "/../")
}
func (e *Engine) fleet(ctx context.Context, r Request) *fleet {
	f := &fleet{projects: map[string]Object{}, exclude: []any{}, defaults: []any{}, source: r.FleetSource}
	if r.Fleet == nil {
		return f
	}
	raw := obj(r.Fleet)
	copy := obj(clone(raw))
	for _, entry := range arr(copy["defaults"]) {
		m := obj(entry)
		if s, ok := m["match"].(string); ok {
			m["match"] = vals(s)
		}
	}
	di, err := e.validator.Validate("fleet", copy, "fleet.yml")
	if err != nil {
		fail("validator-unavailable")
	}
	if len(di) > 0 {
		fail("fleet-invalid")
	}
	// Schema alone does not replace the owner loader's semantic guards.
	for _, section := range []string{"hosts", "defaults"} {
		for _, d := range arr(raw[section]) {
			if !truth(obj(d)["match"]) {
				fail("fleet-invalid")
			}
		}
	}
	seen := map[string]bool{}
	former := map[string]string{}
	trusted := map[string]bool{}
	for _, section := range []string{"exclude", "exempt", "trusted_runners"} {
		for _, d := range arr(raw[section]) {
			p := norm(str(obj(d)["path"]))
			if !validRel(p) {
				fail("fleet-invalid")
			}
			if section == "trusted_runners" {
				if trusted[p] || strings.ContainsAny(p, "*?[]") || !truth(obj(d)["reason"]) {
					fail("fleet-invalid")
				}
				trusted[p] = true
			}
		}
	}
	for _, d := range arr(raw["projects"]) {
		x := obj(d)
		rel := norm(str(x["path"]))
		if !validRel(rel) || seen[rel] || !truth(x["note"]) {
			fail("fleet-invalid")
		}
		seen[rel] = true
		for _, v := range arr(x["former_paths"]) {
			p := norm(str(v))
			if !validRel(p) || strings.ContainsAny(p, "*?[]") || p == rel || former[p] != "" && former[p] != rel {
				fail("fleet-invalid")
			}
			former[p] = rel
		}
		if x["focus"] != nil && e.isFile(filepath.Join(r.WorkspaceRoot, rel, "PROJECT.yml")) {
			fail("fleet-invalid")
		}
		if x["classification"] == "reference" && (truth(x["analysis_batch"]) || !truth(x["canonical_project"])) {
			fail("fleet-invalid")
		}
		entry := obj(clone(x))
		delete(entry, "path")
		entry["relative_path"] = rel
		f.projects[rel] = entry
	}
	for p := range former {
		if seen[p] {
			fail("fleet-invalid")
		}
	}
	f.exclude = arr(raw["exclude"])
	f.defaults = arr(raw["defaults"])
	return f
}
func (e *Engine) relative(ctx context.Context, root, p string) string {
	v, err := e.resolve(ctx, p)
	if err != nil || !within(root, v) {
		return ""
	}
	rel, _ := filepath.Rel(root, v)
	return rel
}
func (e *Engine) excluded(ctx context.Context, root string, f *fleet, p string, id Object) bool {
	rel := e.relative(ctx, root, p)
	if rel != "" && f.isExcluded(rel) {
		return true
	}
	relationships := []string{rel}
	explicit := false
	for _, r := range f.paths() {
		if r == rel {
			explicit = true
		}
	}
	if id != nil && !explicit {
		c := e.relative(ctx, root, str(get(id, "canonical_path", p)))
		if c != "" && f.isExcluded(c) {
			return true
		}
		relationships = append(relationships, c)
	}
	for _, rel := range relationships {
		seen := map[string]bool{}
		for rel != "" && !seen[rel] {
			seen[rel] = true
			rel = str(f.projects[rel]["canonical_project"])
			if rel != "" && f.isExcluded(rel) {
				return true
			}
		}
	}
	return false
}

var skipDirs = map[string]bool{".git": true, ".idea": true, ".vscode": true, ".cache": true, ".next": true, ".nuxt": true, ".output": true, "node_modules": true, "vendor": true, "dist": true, "build": true, "public/build": true, "var": true, ".venv": true, "coverage": true, "tmp": true, "temp": true}

func (e *Engine) discover(ctx context.Context, root string, f *fleet) ([]string, int) {
	count := 0
	out := []string{}
	pruned := map[string]bool{}
	var walk func(string)
	walk = func(p string) {
		e.check(ctx)
		count++
		if count > e.limits.Directories {
			fail("discovery-budget")
		}
		rel, _ := filepath.Rel(root, p)
		if f.isExcluded(rel) {
			pruned[rel] = true
			return
		}
		entries, err := e.fs.ReadDir(ctx, p)
		if errors.Is(err, errDirectoryEntries) || len(entries) > DirectoryEntryLimit {
			fail("discovery-budget")
		}
		if err != nil {
			fail("collection-failed")
		}
		for _, d := range entries {
			e.check(ctx)
			if !utf8.ValidString(d.Name()) {
				fail("collection-failed")
			}
			if d.Name() == ".git" {
				out = append(out, p)
				return
			}
		}
		for _, d := range entries {
			e.check(ctx)
			next := filepath.Join(p, d.Name())
			isdir := d.IsDir()
			if d.Type()&fs.ModeSymlink != 0 {
				isdir = e.isDir(next)
			}
			if !isdir || skipDirs[d.Name()] {
				continue
			}
			rel, _ := filepath.Rel(root, next)
			if f.isExcluded(rel) {
				pruned[rel] = true
				continue
			}
			if e.symlink(next) {
				continue
			}
			walk(next)
		}
	}
	walk(root)
	sort.Strings(out)
	return out, len(pruned)
}

// Mirror the pinned CPython fnmatch class translation, including removal of
// descending ranges before escaping literal hyphens/backslashes/set operators.
// The emitted regexp uses only RE2 syntax; an empty range matches no rune.
func fnmatchClass(pattern []rune, start, end int) string {
	stuff := string(pattern[start:end])
	if !strings.ContainsRune(stuff, '-') {
		stuff = strings.ReplaceAll(stuff, `\`, `\\`)
	} else {
		chunks := []string{}
		search := start + 1
		if pattern[start] == '!' {
			search = start + 2
		}
		cursor := start
		for {
			at := -1
			for j := search; j < end; j++ {
				if pattern[j] == '-' {
					at = j
					break
				}
			}
			if at < 0 {
				break
			}
			chunks = append(chunks, string(pattern[cursor:at]))
			cursor = at + 1
			search = at + 3
		}
		tail := string(pattern[cursor:end])
		if tail != "" {
			chunks = append(chunks, tail)
		} else {
			chunks[len(chunks)-1] += "-"
		}
		for j := len(chunks) - 1; j > 0; j-- {
			left, right := []rune(chunks[j-1]), []rune(chunks[j])
			if left[len(left)-1] > right[0] {
				chunks[j-1] = string(left[:len(left)-1]) + string(right[1:])
				chunks = append(chunks[:j], chunks[j+1:]...)
			}
		}
		for j, s := range chunks {
			chunks[j] = strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), "-", `\-`)
		}
		stuff = strings.Join(chunks, "-")
	}
	if stuff == "" {
		return `[^\x{0}-\x{10FFFF}]`
	}
	if stuff == "!" {
		return "."
	}
	for _, operator := range []string{"&", "~", "|"} {
		stuff = strings.ReplaceAll(stuff, operator, `\`+operator)
	}
	if strings.HasPrefix(stuff, "!") {
		stuff = "^" + stuff[1:]
	} else if strings.HasPrefix(stuff, "^") || strings.HasPrefix(stuff, "[") {
		stuff = `\` + stuff
	}
	return "[" + stuff + "]"
}
