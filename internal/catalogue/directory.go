package catalogue

import (
	"fmt"
	"net/netip"
	"strings"
	"unicode/utf8"
)

// endpoint interprets only the fields inspected by the pinned Python urlsplit
// projection. It deliberately does not percent-decode or serialize the URL, and
// grants no network, browser-navigation or control authority.
type parsedEndpoint struct{ hostname string }

func (p *parsedEndpoint) Hostname() string { return p.hostname }

func endpoint(raw any) *parsedEndpoint {
	s, ok := raw.(string)
	if !ok || utf8.RuneCountInString(s) > 2048 {
		return nil
	}
	// urllib strips leading WHATWG C0/space, then removes TAB/LF/CR anywhere.
	s = strings.TrimLeftFunc(s, func(r rune) bool { return r <= 0x20 })
	s = strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(s)
	scheme, rest, found := strings.Cut(s, ":")
	if !found {
		return nil
	}
	scheme = strings.ToLower(scheme)
	if (scheme != "http" && scheme != "https") || !strings.HasPrefix(rest, "//") {
		return nil
	}
	rest = rest[2:]
	end := strings.IndexAny(rest, "/?#")
	if end < 0 {
		end = len(rest)
	}
	netloc, tail := rest[:end], rest[end:]
	if before, fragment, ok := strings.Cut(tail, "#"); ok {
		if fragment != "" {
			return nil
		}
		tail = before
	}
	if _, query, ok := strings.Cut(tail, "?"); ok && query != "" {
		return nil
	}
	if strings.ContainsAny(netloc, "⁇⁈⁉℀℁℅℆⩴︓︖﹕﹖﹟﹫＃／：？＠") {
		return nil
	}
	// This is the complete Unicode 17 NFKC preimage of /?#@: excluding ASCII
	// delimiters themselves. The additive oracle matrix pins all 19 code points.
	hostinfo := netloc
	if at := strings.LastIndexByte(netloc, '@'); at >= 0 {
		userinfo := netloc[:at]
		if userinfo != "" && userinfo != ":" {
			return nil
		}
		hostinfo = netloc[at+1:]
	}
	open, close := strings.Contains(netloc, "["), strings.Contains(netloc, "]")
	if open != close {
		return nil
	}
	var host, port string
	if open {
		before, bracketed, hasOpen := strings.Cut(hostinfo, "[")
		if !hasOpen || before != "" {
			return nil
		}
		var after string
		host, after, _ = strings.Cut(bracketed, "]")
		if after != "" && !strings.HasPrefix(after, ":") {
			return nil
		}
		if !pythonBracketedHost(host) {
			return nil
		}
		_, port, _ = strings.Cut(after, ":")
	} else {
		host, port, _ = strings.Cut(hostinfo, ":")
	}
	if host == "" {
		return nil
	}
	// Python parsed.port accepts ASCII decimal only, including zero. The owner's
	// `port or default` then maps zero (and an absent/empty port) to 80/443.
	n := 0
	for _, c := range port {
		if c < '0' || c > '9' {
			return nil
		}
		n = n*10 + int(c-'0')
		if n > 65535 {
			return nil
		}
	}
	return &parsedEndpoint{hostname: host}
}

func pythonBracketedHost(host string) bool {
	if strings.HasPrefix(host, "v") || strings.HasPrefix(host, "V") {
		version, suffix, ok := strings.Cut(host[1:], ".")
		if !ok || version == "" || suffix == "" {
			return false
		}
		for _, r := range version {
			if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
				return false
			}
		}
		return true
	}
	addr, zone, scoped := strings.Cut(host, "%")
	if scoped && (zone == "" || strings.Contains(zone, "%")) {
		return false
	}
	ip, err := netip.ParseAddr(addr)
	return err == nil && ip.Is6()
}
func loopback(s string) bool {
	return strings.ToLower(s) == "localhost" || s == "127.0.0.1" || s == "::1"
}
func ownerKey(id, path any) string { return str(id) + "\x00" + str(path) }
func declaredEndpoints(row Object, owners map[string]Object) []any {
	d := obj(row["declared"])
	parent := row
	if owner, ok := owners[ownerKey(row["owner_id"], obj(row["provenance"])["project_path"])]; ok {
		parent = owner
	}
	pd := obj(parent["declared"])
	surfaces := map[string]Object{}
	order := []string{}
	for _, s := range arr(pd["surfaces"]) {
		m := obj(s)
		sid := str(m["id"])
		if sid != "" {
			if _, ok := surfaces[sid]; !ok {
				order = append(order, sid)
			}
			surfaces[sid] = m
		}
	}
	selected := arr(d["endpoints"])
	if row["kind"] == "project" {
		selected = []any{}
		for _, sid := range order {
			selected = append(selected, Object{"kind": "surface", "surface": sid})
		}
		if truth(pd["production"]) {
			selected = append(selected, Object{"kind": "production"})
		}
	}
	result := []any{}
	seen := map[string]bool{}
	for i, r := range selected {
		if i >= 12 {
			break
		}
		ref := obj(r)
		var raw, id any
		var label string
		if ref["kind"] == "production" {
			raw, id, label = pd["production"], "production", "Live"
		} else {
			id = get(ref, "surface", ref["id"])
			raw = surfaces[str(id)]["url"]
			label = str(fallback(id, "App"))
			if u := endpoint(raw); u != nil && loopback(u.Hostname()) {
				label = "Local"
			}
		}
		if endpoint(raw) == nil {
			continue
		}
		key := strings.TrimRight(str(raw), "/")
		if seen[key] {
			continue
		}
		seen[key] = true
		result = append(result, Object{"id": id, "label": label, "url": raw, "state": "unknown", "checked_at": nil, "expires_at": nil, "check": "Not enrolled for endpoint checks."})
	}
	return result
}
func validInterface(m Object) bool {
	s, ok := m["name"].(string)
	return ok && len([]rune(trim(s))) > 0 && len([]rune(trim(s))) <= 120 && !strings.ContainsRune(s, 0)
}
func commands(row Object, owners map[string]Object) []any {
	d, p, o := obj(row["declared"]), obj(row["provenance"]), obj(row["observed"])
	if row["kind"] == "tool" && d["kind"] != "app" {
		root := str(p["project_path"])
		out := []any{}
		if root == "" || !truth(o["available"]) {
			return out
		}
		for i, v := range arr(d["interfaces"]) {
			if i >= 12 {
				break
			}
			m := obj(v)
			if m["kind"] == "command" && validInterface(m) {
				out = append(out, Object{"label": "Declared command", "command": "cd " + quote(root) + " && " + str(m["name"]), "source": "TOOLS.yml interfaces.command", "verified_at": p["metadata_at"], "note": "Declared command interface. Copy and review before running; execution is unverified."})
			}
		}
		return out
	}
	owner := row
	if r, ok := owners[ownerKey(row["owner_id"], p["project_path"])]; ok {
		owner = r
	}
	root := str(obj(owner["provenance"])["project_path"])
	if root == "" || !truth(obj(owner["observed"])["available"]) {
		return []any{}
	}
	out := []any{}
	for i, v := range arr(obj(owner["declared"])["surfaces"]) {
		if i >= 12 {
			break
		}
		m := obj(v)
		s, ok := m["up"].(string)
		if !ok || trim(s) == "" || len([]rune(s)) > 4096 || strings.ContainsRune(s, 0) {
			continue
		}
		out = append(out, Object{"label": "Start application", "command": "cd " + quote(root) + " && " + s, "source": "PROJECT.yml surfaces." + str(get(m, "id", "app")) + ".up", "verified_at": obj(owner["provenance"])["metadata_at"], "note": "Declared startup command. Check whether the app is already running before starting it. Production startup may require a previous build."})
	}
	normalize := func(s string) string {
		for _, m := range []string{"pnpm", "npm", "yarn", "bun"} {
			if strings.HasSuffix(s, m+" run dev") {
				return strings.TrimSuffix(s, m+" run dev") + m + " dev"
			}
		}
		return s
	}
	for _, v := range arr(obj(owner["observed"])["run_commands"]) {
		m := obj(v)
		found := false
		for _, old := range out {
			if normalize(str(obj(old)["command"])) == normalize(str(m["command"])) {
				found = true
			}
		}
		if !found && len(m) > 0 {
			out = append(out, m)
		}
	}
	if len(out) > 12 {
		return out[:12]
	}
	return out
}
func (e *Engine) directory(snapshot Object) Object {
	rows := arr(snapshot["records"])
	counts := map[string]int{}
	owners := map[string]Object{}
	for _, v := range rows {
		r := obj(v)
		if r["kind"] == "project" {
			k := ownerKey(r["id"], obj(r["provenance"])["project_path"])
			counts[k]++
			owners[k] = r
		}
	}
	for k, n := range counts {
		if n != 1 {
			delete(owners, k)
		}
	}
	entries := []any{}
	for _, v := range rows {
		r := obj(v)
		d, o, p := obj(r["declared"]), obj(r["observed"]), obj(r["provenance"])
		var tk, owner any
		collection, basis := "unclassified", "unknown"
		if r["kind"] == "tool" {
			tk = d["kind"]
			if tk == "cli" || tk == "script" || tk == "skill" || tk == "workflow" {
				collection, basis = "skills", "declared-kind"
			}
			if own, ok := owners[ownerKey(r["owner_id"], p["project_path"])]; ok {
				owner = pick(own, "id", "name", "record_key")
			}
		}
		scope := r["work_context"]
		if scope == "agency_internal" {
			scope = "agency"
		}
		lifecycle := d["phase"]
		if o["classification"] == "reference" {
			lifecycle = "reference"
		}
		instructions := []any{}
		for i, v := range arr(d["interfaces"]) {
			if i >= 12 {
				break
			}
			m := obj(v)
			if r["kind"] == "tool" && (m["kind"] == "skill" || m["kind"] == "workflow") && validInterface(m) {
				instructions = append(instructions, pick(m, "kind", "name"))
			}
		}
		entries = append(entries, Object{"id": r["id"], "record_key": r["record_key"], "owner_id": r["owner_id"], "name": r["name"], "purpose": get(d, "summary", ""), "aliases": get(d, "aliases", []any{}), "short_description": nil, "cover": nil, "kind": r["kind"], "pinned": false, "collection": collection, "collection_basis": basis, "collection_reason": nil, "tool_kind": tk, "owner": owner, "tool_use": "unknown", "applies_to": []any{}, "organization_basis": "unknown", "organization_reason": nil, "scope": scope, "customer": d["client"], "work_areas": get(d, "domains", []any{}), "involvement": r["status"], "status_source": p["status_source"], "lifecycle": lifecycle, "capabilities": get(d, "capabilities", []any{}), "endpoints": declaredEndpoints(r, owners), "run_commands": commands(r, owners), "entry_instructions": instructions, "metadata_at": p["metadata_at"], "source_revision": p["source_revision"], "provenance": nullable(p, "stale", "validation", "errors", "warnings", "sources"), "evidence_dates": Object{"discovered_at": p["discovered_at"], "pulse_updated": obj(o["pulse"])["updated"]}, "pulse_provenance": o["pulse_provenance"], "pulse_stale": get(o, "pulse_stale", false), "repository": p["project_path"], "entry_document": d["entry"], "next_action": obj(o["pulse"])["next"]})
	}
	warnings := []any{}
	cov := obj(snapshot["coverage"])
	for _, k := range []string{"invalid", "stale", "conflicts"} {
		if n := intNumber(cov[k]); n != 0 {
			warnings = append(warnings, fmt.Sprintf("%d %s record(s).", n, strings.ReplaceAll(k, "_", " ")))
		}
	}
	if attempt := obj(snapshot["last_attempt"]); len(attempt) > 0 && !truth(attempt["success"]) {
		warnings = append(warnings, "Last refresh failed; snapshot retained.")
	}
	return Object{"schema": DirectorySchema, "generated_at": e.stamp(), "metadata_at": snapshot["collected_at"], "generation": snapshot["generation"], "coverage": snapshot["coverage"], "warnings": warnings, "last_attempt": snapshot["last_attempt"], "projects": entries, "involvement_labels": Object{"active": "Active", "parked": "Parked", "to-review": "To review", "retired": "Retired", "not-involved": "Not involved"}}
}
