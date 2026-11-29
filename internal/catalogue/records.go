package catalogue

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

func provenance(s Object) Object {
	return nullable(s, "path", "sha256", "mtime_ns", "metadata_at", "checked_at", "revision", "branch", "attempt")
}
func contextFromManifest(m Object) string {
	kind := m["kind"]
	if kind == "personal" {
		return "personal"
	}
	if truth(m["client"]) || kind == "client-website" || kind == "client-app" || kind == "campaign" {
		return "customer"
	}
	if kind == "internal-tool" || kind == "internal-website" || kind == "infra" {
		return "agency_internal"
	}
	return ""
}
func contextFor(m Object, rel string, f *fleet) (string, string) {
	if c := contextFromManifest(m); c != "" {
		return c, "manifest"
	}
	if c := str(f.projects[rel]["work_context"]); c != "" {
		return c, "fleet:projects"
	}
	if c := f.defaultContext(rel); c != "" {
		return c, "fleet:defaults"
	}
	return "unknown", "none"
}

var shellSafe = regexp.MustCompile(`\A[\w@%+=:,./-]+\z`)
var makeTargetRE = regexp.MustCompile(`\A(dev|run|serve|start)[ \t]*:(?:[^=]|$)`)

func quote(s string) string {
	if s == "" {
		return "''"
	}
	if shellSafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

func cleanLine(s string, maxRunes int) string {
	s = trim(s)
	if s == "" || !utf8.ValidString(s) {
		return ""
	}
	for _, r := range s {
		if r == utf8.RuneError || unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Cf, r) {
			return ""
		}
	}
	runes := []rune(s)
	if len(runes) > maxRunes {
		s = trim(string(runes[:maxRunes]))
	}
	return s
}

func (e *Engine) readContained(ctx context.Context, root, rel string) ([]byte, bool) {
	p := filepath.Join(root, rel)
	resolved, err := e.resolve(ctx, p)
	base, baseErr := e.resolve(ctx, root)
	if err != nil || baseErr != nil || !within(base, resolved) {
		return nil, false
	}
	b, err := e.read(ctx, p, FileLimit)
	if err != nil {
		return nil, false
	}
	return b, true
}

// readmeMeta derives an optional clean display title (first H1) and short
// summary paragraph from a contained README.md without requiring any YAML.
func (e *Engine) readmeMeta(ctx context.Context, root string) (title, summary string) {
	b, ok := e.readContained(ctx, root, "README.md")
	if !ok {
		return "", ""
	}
	inCode := false
	for _, raw := range pythonSplitlines(string(b)) {
		line := trim(raw)
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			inCode = !inCode
			continue
		}
		if inCode || line == "" {
			continue
		}
		if title == "" && strings.HasPrefix(line, "# ") {
			candidate := strings.TrimSpace(strings.TrimRight(strings.TrimPrefix(line, "# "), "# \t"))
			candidate = strings.Trim(candidate, "`")
			if candidate != "" && !strings.Contains(candidate, "![") && !strings.Contains(candidate, "<") && !strings.Contains(candidate, "http://") && !strings.Contains(candidate, "https://") {
				if cleaned := cleanLine(candidate, 80); cleaned != "" {
					title = cleaned
				}
			}
			continue
		}
		if summary != "" {
			continue
		}
		if strings.HasPrefix(line, "#") || strings.HasPrefix(line, "![") || strings.HasPrefix(line, "[![") || strings.HasPrefix(line, "<") || strings.HasPrefix(line, ">") || strings.HasPrefix(line, "-") || strings.HasPrefix(line, "*") || strings.HasPrefix(line, "|") || strings.HasPrefix(line, "---") {
			continue
		}
		if cleaned := cleanLine(line, 240); cleaned != "" {
			summary = cleaned
			if title != "" {
				break
			}
		}
	}
	return title, summary
}

func (e *Engine) packageInfo(ctx context.Context, root, stamp string) (string, []any) {
	b, ok := e.readContained(ctx, root, "package.json")
	if !ok {
		return "", []any{}
	}
	var data Object
	if json.Unmarshal(b, &data) != nil {
		return "", []any{}
	}
	desc := cleanLine(str(data["description"]), 240)
	scripts := obj(data["scripts"])
	if len(scripts) == 0 {
		return desc, []any{}
	}
	manager := strings.Split(str(data["packageManager"]), "@")[0]
	valid := map[string]bool{"pnpm": true, "npm": true, "yarn": true, "bun": true}
	if !valid[manager] {
		m := map[string]bool{}
		for name, pm := range map[string]string{"pnpm-lock.yaml": "pnpm", "package-lock.json": "npm", "yarn.lock": "yarn", "bun.lock": "bun", "bun.lockb": "bun"} {
			if e.isFile(filepath.Join(root, name)) {
				m[pm] = true
			}
		}
		if len(m) == 1 {
			for pm := range m {
				manager = pm
			}
		} else {
			manager = "npm"
		}
	}
	out := []any{}
	for _, spec := range []struct {
		key, label string
	}{
		{"dev", "Development server"},
		{"start", "Start server"},
		{"serve", "Serve"},
	} {
		script, ok := scripts[spec.key].(string)
		if !ok || trim(script) == "" {
			continue
		}
		out = append(out, Object{
			"label":       spec.label,
			"command":     "cd " + quote(root) + " && " + manager + " run " + spec.key,
			"source":      "package.json scripts." + spec.key,
			"verified_at": stamp,
			"note":        "Detected package script. Dependencies and runtime must already be installed.",
		})
	}
	return desc, out
}

func (e *Engine) makefileCommands(ctx context.Context, root, stamp string) []any {
	b, ok := e.readContained(ctx, root, "Makefile")
	if !ok {
		return []any{}
	}
	found := map[string]bool{}
	for _, line := range pythonSplitlines(string(b)) {
		if m := makeTargetRE.FindStringSubmatch(line); len(m) == 2 {
			found[m[1]] = true
		}
	}
	out := []any{}
	for _, target := range []string{"dev", "run", "serve", "start"} {
		if !found[target] {
			continue
		}
		out = append(out, Object{
			"label":       "Make " + target,
			"command":     "cd " + quote(root) + " && make " + target,
			"source":      "Makefile",
			"verified_at": stamp,
			"note":        "Detected Makefile target.",
		})
	}
	return out
}

func (e *Engine) ddevCommands(ctx context.Context, root, stamp string) []any {
	p := filepath.Join(root, ".ddev", "config.yaml")
	resolved, err := e.resolve(ctx, p)
	base, baseErr := e.resolve(ctx, root)
	if err != nil || baseErr != nil || !within(base, resolved) || !e.isFile(p) {
		return []any{}
	}
	return []any{Object{
		"label":       "Start DDEV",
		"command":     "cd " + quote(root) + " && ddev start",
		"source":      ".ddev/config.yaml",
		"verified_at": stamp,
		"note":        "Detected DDEV project configuration.",
	}}
}

func (e *Engine) detectedRunCommands(ctx context.Context, root, stamp string, pkgCmds []any) []any {
	out := append([]any{}, pkgCmds...)
	out = append(out, e.makefileCommands(ctx, root, stamp)...)
	out = append(out, e.ddevCommands(ctx, root, stamp)...)
	if len(out) > 12 {
		return out[:12]
	}
	return out
}
func (e *Engine) record(ctx context.Context, root, rel, keyRel string, sources, id Object, f *fleet, stamp string, descriptor Object, tool, available bool) Object {
	source := obj(sources["manifest"])
	manifest := obj(source["value"])
	projectDescriptor := obj(manifest["catalogue"])
	if tool {
		source = obj(sources["tools"])
	} else {
		descriptor = projectDescriptor
	}
	provisional := !truth(descriptor["id"])
	stableID := str(fallback(descriptor["id"], "path-"+digest([]byte(root))[:16]))
	var pkgDesc, readmeTitle, readmeSummary string
	var pkgCmds []any
	if !tool && available {
		pkgDesc, pkgCmds = e.packageInfo(ctx, root, stamp)
		if !truth(manifest["name"]) || (!truth(descriptor["summary"]) && !truth(manifest["summary"]) && !truth(manifest["description"]) && pkgDesc == "") {
			readmeTitle, readmeSummary = e.readmeMeta(ctx, root)
		}
	}
	name := stableID
	if !tool {
		name = str(fallback(manifest["name"], fallback(readmeTitle, filepath.Base(root))))
	}
	errs := texts(source["errors"])
	if !tool {
		ts := obj(sources["tools"])
		if truth(ts["errors"]) && (truth(ts["value"]) || fmt.Sprint(ts["errors"]) != "[TOOLS.yml: missing]") {
			errs = append(errs, texts(ts["errors"])...)
		}
	}
	if !available {
		errs = append([]string{"project source unavailable"}, errs...)
	}
	warnings := []string{}
	if len(errs) == 1 && errs[0] == "PROJECT.yml: missing" && !truth(source["value"]) {
		errs = []string{}
	}
	current := obj(sources["manifest"])
	scope, scopeSource := contextFor(obj(current["value"]), rel, f)
	if truth(current["errors"]) && (truth(current["value"]) || fmt.Sprint(current["errors"]) != "[PROJECT.yml: missing]") {
		scope, scopeSource = "unknown", "invalid-manifest"
	}
	if tool && !truth(source["errors"]) && available && truth(descriptor["work_context"]) {
		scope, scopeSource = str(descriptor["work_context"]), "tool"
	}
	if !available {
		scope, scopeSource = "unknown", "unavailable"
	}
	ownerID := "project:" + str(fallback(projectDescriptor["id"], "path-"+digest([]byte(root))[:16]))
	declared := pick(descriptor, "summary", "domains", "capabilities", "aliases", "boundaries", "cover")
	if !tool && !truth(declared["summary"]) {
		if derived := str(fallback(manifest["summary"], fallback(manifest["description"], fallback(pkgDesc, readmeSummary)))); derived != "" {
			declared["summary"] = derived
		}
	}
	declared["entry"] = manifest["entry"]
	kind := "project"
	prefix := "project:"
	var owner any
	if tool {
		declared["entry"] = descriptor["entry"]
		for k, v := range pick(descriptor, "path", "kind", "interfaces", "consumers", "endpoints") {
			declared[k] = v
		}
		kind, prefix, owner = "tool", "tool:", ownerID
	} else {
		for k, v := range pick(descriptor, "status") {
			declared[k] = v
		}
		for k, v := range pick(manifest, "kind", "org", "client", "phase", "surfaces", "production", "staging") {
			declared[k] = v
		}
	}
	status := obj(sources["status"])
	pulse := pick(obj(status["value"]), "ball", "next", "attention", "updated")
	classification := f.projects[rel]
	observed := Object{"available": available, "git": get(id, "git", false), "branch": id["branch"], "revision": id["revision"], "capabilities_verified": false, "endpoint_state": "unchecked", "pulse": pulse, "classification": get(classification, "classification", "project"), "canonical_reference": classification["canonical_project"], "status_errors": get(status, "errors", []any{})}
	if !tool && available {
		observed["run_commands"] = e.detectedRunCommands(ctx, root, stamp, pkgCmds)
	}
	sourcesOut := []any{provenance(source)}
	if tool {
		sourcesOut = append(sourcesOut, provenance(obj(sources["manifest"])))
	}
	validation := "valid"
	if len(errs) > 0 {
		validation = "invalid"
	} else if len(warnings) > 0 {
		validation = "incomplete"
	}
	prov := Object{"project_path": root, "relative_path": rel, "sources": sourcesOut, "discovered_at": stamp, "metadata_at": source["metadata_at"], "source_revision": source["revision"], "source_branch": source["branch"], "work_context_source": scopeSource, "validation": validation, "stale": len(errs) > 0 && truth(source["value"]), "errors": short(errs), "warnings": stringsAny(warnings), "provisional_id": provisional}
	statusSource := provenance(current)
	statusSource["kind"] = "project"
	statusSource["field"] = "catalogue.status"
	_, statusSource["declared"] = projectDescriptor["status"]
	statusSource["stale"] = truth(current["errors"]) || !available
	if tool {
		statusSource["kind"] = "owner-project"
		statusSource["owner_id"] = ownerID
	}
	prov["status_source"] = statusSource
	if len(pulse) > 0 {
		observed["pulse_provenance"] = provenance(status)
		observed["pulse_stale"] = truth(status["errors"])
	}
	return Object{"id": prefix + stableID, "record_key": prefix + stableID + "@" + keyRel, "kind": kind, "name": name, "owner_id": owner, "work_context": scope, "status": projectDescriptor["status"], "declared": declared, "observed": observed, "provenance": prov}
}
func coverage(rows []any) Object {
	c := Object{}
	for _, k := range []string{"projects", "tools", "incomplete", "invalid", "stale", "conflicts", "unknown_scope", "undeclared_status", "undeclared_domains"} {
		c[k] = 0
	}
	add := func(k string) { c[k] = intNumber(c[k]) + 1 }
	for _, r := range rows {
		row := obj(r)
		p := obj(row["provenance"])
		if row["kind"] == "project" {
			add("projects")
		} else {
			add("tools")
		}
		if p["validation"] == "incomplete" {
			add("incomplete")
		}
		if p["validation"] == "invalid" {
			add("invalid")
		}
		if truth(p["stale"]) {
			add("stale")
		}
		if truth(obj(row["observed"])["identity_conflict"]) {
			add("conflicts")
		}
		if row["work_context"] == "unknown" {
			add("unknown_scope")
		}
		if row["status"] == nil {
			add("undeclared_status")
		}
		if !truth(obj(row["declared"])["domains"]) {
			add("undeclared_domains")
		}
	}
	return c
}

type unit struct {
	chosen string
	group  []string
}

func reportingGroups(root string, groups map[string][]string, order []string, cache Object, f *fleet) []unit {
	explicit := map[string]bool{}
	targets := map[string]bool{}
	for _, r := range f.paths() {
		explicit[filepath.Join(root, r)] = true
	}
	for _, p := range f.projects {
		if c := str(p["canonical_project"]); c != "" {
			targets[filepath.Join(root, c)] = true
		}
	}
	result := []unit{}
	available := func(p string) bool { return truth(obj(cache[p])["available"]) }
	for _, g := range order {
		group := groups[g]
		owners := []string{}
		for _, p := range group {
			if explicit[p] {
				owners = append(owners, p)
			}
		}
		sort.Strings(owners)
		if len(owners) == 0 {
			chosen := append([]string{}, group...)
			sort.SliceStable(chosen, func(i, j int) bool {
				a, b := chosen[i], chosen[j]
				ac := obj(obj(cache[a])["identity"])["canonical_path"] == a
				bc := obj(obj(cache[b])["identity"])["canonical_path"] == b
				if ac != bc {
					return ac
				}
				if available(a) != available(b) {
					return available(a)
				}
				return a < b
			})
			result = append(result, unit{chosen[0], group})
			continue
		}
		assigned := map[string][]string{}
		for _, o := range owners {
			assigned[o] = []string{o}
		}
		fleetTargets := []string{}
		for _, o := range owners {
			if targets[o] {
				fleetTargets = append(fleetTargets, o)
			}
		}
		for _, p := range group {
			if explicit[p] {
				continue
			}
			canonical := str(obj(obj(cache[p])["identity"])["canonical_path"])
			owner := canonical
			if _, ok := assigned[owner]; !ok {
				if len(fleetTargets) == 1 {
					owner = fleetTargets[0]
				} else {
					ordered := append([]string{}, owners...)
					sort.SliceStable(ordered, func(i, j int) bool {
						if available(ordered[i]) != available(ordered[j]) {
							return available(ordered[i])
						}
						return ordered[i] < ordered[j]
					})
					owner = ordered[0]
				}
			}
			assigned[owner] = append(assigned[owner], p)
		}
		for _, o := range owners {
			result = append(result, unit{o, assigned[o]})
		}
	}
	return result
}
func (e *Engine) build(ctx context.Context, r Request, stamp string) Object {
	root := r.WorkspaceRoot
	roots := r.allRoots()
	for _, rt := range roots {
		if !e.isDir(rt) {
			fail("collection-failed")
		}
	}
	f := e.fleet(ctx, r)
	emptyFleet := &fleet{projects: map[string]Object{}, exclude: []any{}, defaults: []any{}}
	pathSet := Object{}
	pruned := 0
	for i, rt := range roots {
		flt := emptyFleet
		if i == 0 {
			flt = f
		}
		found, pCount := e.discover(ctx, rt, flt)
		pruned += pCount
		for _, p := range found {
			pathSet[p] = true
		}
	}
	for _, p := range f.paths() {
		pathSet[filepath.Join(root, p)] = true
	}
	explicitOnly := map[string]bool{}
	for _, p := range r.ExplicitPaths {
		if _, already := pathSet[p]; !already {
			explicitOnly[p] = true
		}
		pathSet[p] = true
	}
	if len(pathSet) > e.limits.Projects {
		fail("project-budget")
	}
	oldCache := obj(r.Previous["_cache"])
	candidates := Object{}
	excludedCount := 0
	for _, p := range keys(pathSet) {
		resolved, err := e.resolve(ctx, p)
		if err != nil || !withinAny(roots, resolved) {
			fail("source-containment")
		}
		id := e.identity(ctx, p)
		if within(root, resolved) && e.excluded(ctx, root, f, p, id) {
			excludedCount++
		} else {
			candidates[p] = Object{"identity": id, "available": e.isDir(p), "explicit_only": explicitOnly[p]}
		}
	}
	renamed := map[string]string{}
	for rel, entry := range f.projects {
		for _, old := range arr(entry["former_paths"]) {
			renamed[filepath.Join(root, norm(str(old)))] = filepath.Join(root, rel)
		}
	}
	excludedCached, retired := 0, 0
	for _, p := range keys(oldCache) {
		cached := obj(oldCache[p])
		if !withinAny(roots, p) {
			// A removed extra root drops its cached checkouts cleanly.
			retired++
			continue
		}
		if truth(cached["explicit_only"]) {
			// A removed explicit non-Git folder drops cleanly unless it is still
			// explicitly selected or independently discovered in candidates.
			if _, ok := candidates[p]; !ok {
				retired++
			}
			continue
		}
		if within(root, p) && e.excluded(ctx, root, f, p, obj(cached["identity"])) {
			excludedCached++
			continue
		}
		replacement := obj(candidates[renamed[p]])
		if !e.exists(p) && !e.symlink(p) && len(replacement) > 0 && truth(replacement["available"]) {
			retired++
			continue
		}
		if _, ok := candidates[p]; !ok {
			candidates[p] = Object{"identity": cached["identity"], "available": false, "explicit_only": false}
		}
	}
	if len(candidates) > e.limits.Projects {
		fail("project-budget")
	}
	cache := Object{}
	cacheBytes := 0
	groups := map[string][]string{}
	groupOrder := []string{}
	for _, p := range keys(candidates) {
		e.check(ctx)
		c := obj(candidates[p])
		id := obj(c["identity"])
		available := truth(c["available"])
		prior := obj(oldCache[p])
		sources := Object{}
		if available {
			sources = e.collectSources(ctx, p, obj(prior["sources"]), stamp, id)
		} else {
			sources = obj(clone(prior["sources"]))
			if len(sources) == 0 {
				sources = e.collectSources(ctx, p, Object{}, stamp, nil)
			}
		}
		cacheBytes += pythonJSONSize(sources)
		if cacheBytes > e.limits.StateBytes/2 {
			fail("cache-budget")
		}
		discovered := any(stamp)
		if !available {
			discovered = prior["discovered_at"]
		}
		cache[p] = Object{"identity": id, "sources": sources, "available": available, "discovered_at": discovered, "explicit_only": truth(c["explicit_only"])}
		group := str(fallback(id["common_dir"], p))
		if _, ok := groups[group]; !ok {
			groupOrder = append(groupOrder, group)
		}
		groups[group] = append(groups[group], p)
	}
	units := reportingGroups(root, groups, groupOrder, cache, f)
	rows := []any{}
	for _, u := range units {
		item := obj(cache[u.chosen])
		id := obj(item["identity"])
		sources := obj(item["sources"])
		available := truth(item["available"])
		owner := owningRoot(roots, u.chosen)
		if owner == "" {
			owner = root
		}
		rel := e.relative(ctx, owner, u.chosen)
		if rel == "" {
			rel, _ = filepath.Rel(owner, u.chosen)
		}
		keyRel := rel
		if owner != root {
			// Scope extra-root record keys in a disjoint namespace ("@/<digest8>/<rel>")
			// because filepath.Rel of a primary descendant can never start with "/".
			keyRel = "/" + digest([]byte(owner))[:8] + "/" + rel
		}
		items := []any{e.record(ctx, u.chosen, rel, keyRel, sources, id, f, stamp, nil, false, available)}
		for _, descriptor := range arr(obj(obj(sources["tools"])["value"])["tools"]) {
			items = append(items, e.record(ctx, u.chosen, rel, keyRel, sources, id, f, stamp, obj(descriptor), true, available))
		}
		if len(rows)+len(items) > e.limits.Records {
			fail("record-budget")
		}
		checkouts := []any{}
		hashes := map[string]bool{}
		g := append([]string{}, u.group...)
		sort.Strings(g)
		for _, p := range g {
			c := obj(cache[p])
			ident := obj(c["identity"])
			h := Object{}
			for k, s := range obj(c["sources"]) {
				h[k] = obj(s)["sha256"]
			}
			checkouts = append(checkouts, Object{"path": p, "branch": ident["branch"], "revision": ident["revision"], "available": c["available"], "metadata_sha256": h})
			b, _ := json.Marshal(h)
			hashes[string(b)] = true
		}
		for _, v := range items {
			row := obj(v)
			o, p := obj(row["observed"]), obj(row["provenance"])
			o["checkouts"] = checkouts
			p["discovered_at"] = item["discovered_at"]
			if len(hashes) > 1 {
				p["warnings"] = append(arr(p["warnings"]), "incidental checkout declarations differ; reporting unit metadata selected")
			}
			if truth(id["errors"]) {
				p["warnings"] = append(arr(p["warnings"]), "Git revision unavailable")
			}
		}
		rows = append(rows, items...)
	}
	byID := map[string][]any{}
	for _, r := range rows {
		row := obj(r)
		byID[str(row["id"])] = append(byID[str(row["id"])], r)
	}
	for _, dups := range byID {
		if len(dups) > 1 {
			ids := []any{}
			for _, r := range dups {
				ids = append(ids, obj(r)["record_key"])
			}
			for _, r := range dups {
				row := obj(r)
				obj(row["observed"])["identity_conflict"] = ids
				p := obj(row["provenance"])
				p["warnings"] = append(arr(p["warnings"]), "duplicate declared ID; records not merged")
			}
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := obj(rows[i]), obj(rows[j])
		if a["id"] != b["id"] {
			return str(a["id"]) < str(b["id"])
		}
		return str(a["record_key"]) < str(b["record_key"])
	})
	cov := coverage(rows)
	git, nonGit, linked, collapsed, unavailable, missing, refs := 0, 0, 0, 0, 0, 0, 0
	for _, c := range cache {
		m := obj(c)
		if truth(m["available"]) {
			if truth(obj(m["identity"])["git"]) {
				git++
			} else {
				nonGit++
			}
		}
	}
	for _, g := range groups {
		linked += len(g) - 1
	}
	for _, u := range units {
		collapsed += len(u.group) - 1
	}
	for _, r := range rows {
		row := obj(r)
		if row["kind"] == "project" {
			if !truth(obj(row["observed"])["available"]) {
				unavailable++
			}
			if obj(row["observed"])["classification"] == "reference" {
				refs++
			}
		}
		if !truth(obj(row["declared"])["summary"]) {
			missing++
		}
	}
	for k, v := range (Object{"discovered_git_checkouts": git, "registered_non_git": nonGit, "canonical_projects": cov["projects"], "linked_checkouts": linked, "collapsed_worktrees": collapsed, "excluded_candidates": excludedCount, "exclusion_rules": len(f.exclude), "excluded_cached_checkouts": excludedCached, "pruned_excluded_paths": pruned, "retired_former_checkouts": retired, "unavailable_projects": unavailable, "missing_descriptors": missing, "reference_projects": refs}) {
		cov[k] = v
	}
	generation, err := e.generation()
	if err != nil || !generationRE.MatchString(generation) {
		fail("collection-failed")
	}
	var fp, hash any
	if f.source != nil {
		fp = f.source.Path
		hash = f.source.SHA256
	}
	snap := Object{"schema": SnapshotSchema, "generation": generation, "root": root, "collected_at": stamp, "coverage": cov, "fleet": Object{"path": fp, "sha256": hash, "exclusions": len(f.exclude)}, "records": rows, "_cache": cache}
	if len(roots) > 1 {
		rootVals := make([]any, len(roots))
		for i, rt := range roots {
			rootVals[i] = rt
		}
		snap["roots"] = rootVals
	}
	return snap
}
