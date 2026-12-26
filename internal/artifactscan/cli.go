package artifactscan

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jochenrieger/aid/internal/buildinfo"
)

const usage = `usage: agent-artifacts [--config PATH] [--state-dir PATH] <command>
commands: scan [--project PATH],
          list [--all] [--json] [--scope needs-review|purge-ready|task|keep|protected|all]
               [--project SUBSTR] [--older-than Nd] [--category CAT],
          show ID [--json], report,
          register PATH --lifespan ephemeral|task|keep --purpose TEXT
                   [--ttl DURATION] [--branch NAME],
          assess (ID (--file PATH | --purpose TEXT --value TEXT --recreation TEXT
                      --basis TEXT --evidence-kind TEXT --source TEXT)
                  | --batch PATH | --stdin),
          decide (ID --choice ephemeral|task|keep|preserve|defer --reason TEXT
                     [--ttl DURATION] [--revisit DURATION] [--branch]
                  | --batch PATH | --stdin),
          purge (--dry-run | --confirm-digest SHA256)
                (--ids ID1,ID2 | --all-purge-ready) [--override-cooldown],
          init-roots (--print | --migrate),
          version
Artifact metadata inventory and explicit live-gated reversible Trash purge.`

type arguments struct {
	command, id                                 string
	values                                      map[string]string
	all, json, help, print, migr, branch, stdin bool
	dryRun, allPurgeReady, overrideCooldown     bool
	purgeIDs                                    []string
	olderThan                                   int
	hasOlderThan                                bool
	ttlDur, revisitDur                          time.Duration
	hasTTL, hasRevisit                          bool
}

func parseArgs(args []string) (arguments, error) {
	a := arguments{values: map[string]string{}}
	for i := 0; i < len(args); i++ {
		s := args[i]
		if s == "--help" || s == "-h" {
			a.help = true
			return a, nil
		}
		if !strings.HasPrefix(s, "-") {
			if a.command == "" {
				a.command = s
				continue
			}
			if (a.command == "show" || a.command == "assess" || a.command == "decide" || a.command == "register") && a.id == "" {
				a.id = fsDecode(s)
				continue
			}
			return a, fmt.Errorf("unexpected argument: %s", s)
		}
		k, value, has := strings.Cut(s, "=")
		if a.command == "" && (k == "--config" || k == "--state-dir") {
		} else if a.command == "scan" && k == "--project" {
		} else if a.command == "init-roots" && (k == "--print" || k == "--migrate") {
			if has {
				return a, fmt.Errorf("%s does not take a value", k)
			}
			if k == "--print" {
				a.print = true
			} else {
				a.migr = true
			}
			continue
		} else if a.command == "list" && (k == "--all" || k == "--json") {
			if has {
				return a, fmt.Errorf("%s does not take a value", k)
			}
			if k == "--all" {
				a.all = true
			} else {
				a.json = true
			}
			continue
		} else if a.command == "list" && set("--scope --project --older-than --category")[k] {
		} else if a.command == "show" && k == "--json" {
			if has {
				return a, fmt.Errorf("--json does not take a value")
			}
			a.json = true
			continue
		} else if a.command == "assess" && k == "--stdin" {
			if has {
				return a, fmt.Errorf("--stdin does not take a value")
			}
			a.stdin = true
			continue
		} else if a.command == "assess" && set("--file --batch --purpose --value --recreation --basis --evidence-kind --source")[k] {
		} else if a.command == "decide" && (k == "--branch" || k == "--stdin") {
			if has {
				return a, fmt.Errorf("%s does not take a value", k)
			}
			if k == "--branch" {
				a.branch = true
			} else {
				a.stdin = true
			}
			continue
		} else if a.command == "decide" && set("--choice --reason --ttl --revisit --batch")[k] {
		} else if a.command == "register" && set("--lifespan --purpose --ttl --branch")[k] {
		} else if a.command == "purge" && (k == "--dry-run" || k == "--all-purge-ready" || k == "--override-cooldown") {
			if has {
				return a, fmt.Errorf("%s does not take a value", k)
			}
			switch k {
			case "--dry-run":
				a.dryRun = true
			case "--all-purge-ready":
				a.allPurgeReady = true
			case "--override-cooldown":
				a.overrideCooldown = true
			}
			continue
		} else if a.command == "purge" && set("--confirm-digest --ids")[k] {
		} else {
			return a, fmt.Errorf("unrecognized argument: %s", s)
		}
		if !has {
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "--") {
				return a, fmt.Errorf("%s requires a value", k)
			}
			i++
			value = args[i]
		}
		a.values[k] = fsDecode(value)
	}
	if !set("scan report list show register assess decide purge init-roots version")[a.command] {
		return a, fmt.Errorf("a valid command is required")
	}
	if a.command == "show" && a.id == "" {
		return a, fmt.Errorf("show requires an ID")
	}
	if a.command == "register" {
		if a.id == "" {
			return a, fmt.Errorf("register requires a target path")
		}
		ls := a.values["--lifespan"]
		if !provenanceLifespans[ls] {
			return a, fmt.Errorf("--lifespan must be ephemeral, task or keep")
		}
		purpose, ok := a.values["--purpose"]
		if !ok || pyBlank(purpose) {
			return a, fmt.Errorf("--purpose is required and must not be empty")
		}
		if !validBoundedProvenanceText(purpose, maxPurposeBytes, false) {
			return a, fmt.Errorf("--purpose exceeds %d UTF-8 bytes or contains invalid characters", maxPurposeBytes)
		}
		if ttlRaw, ok := a.values["--ttl"]; ok {
			d, err := parseDurationSpec(ttlRaw)
			if err != nil {
				return a, err
			}
			a.ttlDur = d
			a.hasTTL = true
		}
		if br, ok := a.values["--branch"]; ok {
			if asciiBlank(br) || hasASCIIEdgeSpace(br) || !validBoundedProvenanceText(br, maxBranchNameBytes, true) {
				return a, fmt.Errorf("--branch must be non-blank UTF-8 within %d bytes without control characters or leading/trailing ASCII whitespace", maxBranchNameBytes)
			}
		}
	}
	if a.command == "init-roots" {
		if a.print == a.migr {
			return a, fmt.Errorf("init-roots requires exactly one of --print or --migrate")
		}
	}
	if a.command == "list" {
		if scope, ok := a.values["--scope"]; ok {
			if !listScopes[scope] {
				return a, fmt.Errorf("--scope must be needs-review, purge-ready, task, keep, protected or all")
			}
		}
		if cat, ok := a.values["--category"]; ok {
			if !signalCategories[cat] {
				return a, fmt.Errorf("invalid --category: %s", cat)
			}
		}
		if older, ok := a.values["--older-than"]; ok {
			days, err := parseOlderThanSpec(older)
			if err != nil {
				return a, err
			}
			a.olderThan = days
			a.hasOlderThan = true
		}
	}
	if a.command == "assess" {
		_, hasBatch := a.values["--batch"]
		isBatch := hasBatch || a.stdin
		if hasBatch && a.stdin {
			return a, fmt.Errorf("assess accepts --batch or --stdin, not both")
		}
		if isBatch {
			if a.id != "" {
				return a, fmt.Errorf("assess batch mode does not take a bundle ID")
			}
			for _, k := range []string{"--file", "--purpose", "--value", "--recreation", "--basis", "--evidence-kind", "--source"} {
				if _, ok := a.values[k]; ok {
					return a, fmt.Errorf("assess batch mode cannot be combined with %s", k)
				}
			}
		} else if a.id == "" {
			return a, fmt.Errorf("assess requires an ID, --batch or --stdin")
		}
	}
	if a.command == "decide" {
		_, hasBatch := a.values["--batch"]
		isBatch := hasBatch || a.stdin
		if hasBatch && a.stdin {
			return a, fmt.Errorf("decide accepts --batch or --stdin, not both")
		}
		if isBatch {
			if a.id != "" {
				return a, fmt.Errorf("decide batch mode does not take a bundle ID")
			}
			if a.branch {
				return a, fmt.Errorf("decide batch mode cannot be combined with --branch")
			}
			for _, k := range []string{"--choice", "--reason", "--ttl", "--revisit"} {
				if _, ok := a.values[k]; ok {
					return a, fmt.Errorf("decide batch mode cannot be combined with %s", k)
				}
			}
		} else {
			if a.id == "" {
				return a, fmt.Errorf("decide requires an ID, --batch or --stdin")
			}
			choice, ok := normalizeChoice(a.values["--choice"])
			if !ok {
				return a, fmt.Errorf("--choice must be ephemeral, task, keep, preserve or defer (cleanup-candidate is a deprecated alias)")
			}
			if _, ok := a.values["--reason"]; !ok {
				return a, fmt.Errorf("--reason is required")
			}
			if ttlRaw, ok := a.values["--ttl"]; ok {
				if choice != "task" {
					return a, fmt.Errorf("--ttl is only valid with --choice task")
				}
				d, err := parseDurationSpec(ttlRaw)
				if err != nil {
					return a, err
				}
				a.ttlDur = d
				a.hasTTL = true
			}
			if a.branch && choice != "task" {
				return a, fmt.Errorf("--branch is only valid with --choice task")
			}
			if revRaw, ok := a.values["--revisit"]; ok {
				if choice != "defer" {
					return a, fmt.Errorf("--revisit is only valid with --choice defer")
				}
				d, err := parseDurationSpec(revRaw)
				if err != nil {
					return a, err
				}
				a.revisitDur = d
				a.hasRevisit = true
			}
		}
	}
	if a.command == "purge" {
		confirmDigest, hasConfirm := a.values["--confirm-digest"]
		if a.dryRun == hasConfirm {
			return a, fmt.Errorf("purge requires exactly one of --dry-run or --confirm-digest")
		}
		if hasConfirm && strings.TrimSpace(confirmDigest) == "" {
			return a, fmt.Errorf("--confirm-digest must not be empty")
		}
		idsRaw, hasIDs := a.values["--ids"]
		if hasIDs == a.allPurgeReady {
			return a, fmt.Errorf("purge requires exactly one of --ids or --all-purge-ready")
		}
		if hasIDs {
			parts := strings.Split(idsRaw, ",")
			seen := make(map[string]bool, len(parts))
			ids := make([]string, 0, len(parts))
			for _, raw := range parts {
				id := strings.TrimSpace(raw)
				if id == "" {
					return a, fmt.Errorf("--ids must be a comma-separated list of non-empty bundle IDs")
				}
				if seen[id] {
					return a, fmt.Errorf("duplicate bundle ID in --ids: %s", id)
				}
				seen[id] = true
				ids = append(ids, id)
			}
			if len(ids) == 0 || len(ids) > maxPurgeBatchItems {
				return a, fmt.Errorf("--ids must contain 1..%d bundle IDs", maxPurgeBatchItems)
			}
			a.purgeIDs = ids
		}
	}
	return a, nil
}

func resolveTempDir(home string) string {
	temp := os.Getenv("TMPDIR")
	if temp == "" {
		return ""
	}
	raw, err := fsEncode(temp)
	if err != nil {
		return ""
	}
	raw, err = absolute(raw, home)
	if err != nil {
		return ""
	}
	resolved, err := resolveMissing(raw)
	if err != nil {
		return ""
	}
	if resolved == "/private/tmp" || resolved == "/tmp" {
		return ""
	}
	return resolved
}

func verifyRootsTargetUnchanged(anchor *dirAnchor, name string, existed bool, expected metadata) error {
	cur, err := anchor.lstatChild(name)
	if !existed {
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		return fmt.Errorf("roots config %s appeared concurrently; refusing to overwrite", name)
	}
	if err != nil {
		return fmt.Errorf("roots config %s changed concurrently during migration: %w", name, err)
	}
	if cur.Mode&os.ModeSymlink != 0 || !cur.Mode.IsRegular() || cur.Dev != expected.Dev || cur.Ino != expected.Ino || cur.Size != expected.Size || cur.NS != expected.NS {
		return fmt.Errorf("roots config %s changed concurrently during migration; refusing to overwrite", name)
	}
	return nil
}

func runInitRoots(ctx context.Context, a arguments, configPath string, out io.Writer, o Options) error {
	resolvedTemp := resolveTempDir(o.Home)
	profileBytes, err := DefaultProfileJSON(o.Home, resolvedTemp)
	if err != nil {
		return err
	}
	if a.print {
		_, err = out.Write(profileBytes)
		return err
	}
	if err := checkAncestors(configPath, false); err != nil {
		return err
	}
	base := filepath.Base(configPath)
	backupName := strings.TrimSuffix(base, ".json") + ".previous.json"
	if backupName == base {
		backupName = base + ".previous.json"
	}
	parent := filepath.Dir(configPath)
	backupPath := filepath.Join(parent, backupName)
	anchor, err := ensureAnchoredDir(parent, *o.UID)
	if err != nil {
		return err
	}
	defer anchor.Close()
	parentMeta, err := fileMetadata(anchor.info)
	if err != nil {
		return err
	}
	if !parentMeta.Mode.IsDir() || parentMeta.UID != *o.UID || parentMeta.Mode.Perm()&0022 != 0 {
		return fmt.Errorf("Config directory must be owned by the current user without group or other write permission: %s", parent)
	}
	unlock, err := anchor.lockFile(".roots.lock", *o.UID)
	if err != nil {
		return err
	}
	defer unlock()
	if info, lerr := anchor.lstatChild(backupName); lerr == nil && info.Mode&os.ModeSymlink != 0 {
		return fmt.Errorf("Refusing symlink output: %s", backupPath)
	} else if lerr != nil && !os.IsNotExist(lerr) {
		return lerr
	}

	_, statErr := anchor.lstatChild(base)
	if os.IsNotExist(statErr) {
		checkAbsent := func() error {
			return verifyRootsTargetUnchanged(anchor, base, false, metadata{})
		}
		if err := anchor.atomicWriteChecked(ctx, base, profileBytes, o.fault, checkAbsent); err != nil {
			return err
		}
		summary := object{
			"config":   fsDecode(configPath),
			"backup":   nil,
			"migrated": true,
			"changed":  true,
			"roots":    num(len(DefaultRoots(o.Home, resolvedTemp))),
		}
		encoded, err := encodeJSON(ctx, summary, true)
		if err != nil {
			return err
		}
		_, err = out.Write(encoded)
		return err
	}
	if statErr != nil {
		return statErr
	}

	existingBytes, beforeMeta, err := anchor.readPrivateMeta(ctx, base, *o.UID)
	if err != nil {
		return fmt.Errorf("Refusing to migrate invalid roots config %s: %w", configPath, err)
	}
	decoded, err := decodeJSON(ctx, existingBytes)
	if err != nil {
		return fmt.Errorf("Refusing to migrate invalid roots config %s: %w", configPath, err)
	}
	existingObj, ok := decoded.(object)
	if !ok {
		return fmt.Errorf("Refusing to migrate invalid roots config %s: expected JSON object", configPath)
	}
	if _, err := parseConfig(ctx, existingObj, o.Home); err != nil {
		return fmt.Errorf("Refusing to migrate invalid roots config %s: %w", configPath, err)
	}

	resolvedHome, err := resolveMissing(o.Home)
	if err != nil {
		return err
	}
	legacyPersonal := map[string]bool{
		resolvedHome:                             true,
		filepath.Join(resolvedHome, "Desktop"):   true,
		filepath.Join(resolvedHome, "Downloads"): true,
		filepath.Join(resolvedHome, "Documents"): true,
	}
	migratedRoots := []any{}
	seenCanonical := map[string]bool{}
	changed := false
	for _, rv := range arr(existingObj["roots"]) {
		r := obj(rv)
		rawPath, err := fsEncode(text(r["path"]))
		if err != nil {
			return err
		}
		absPath, err := absolute(rawPath, resolvedHome)
		if err != nil {
			return err
		}
		canonical, err := resolveMissing(absPath)
		if err != nil {
			return err
		}
		mode := text(r["mode"])
		depthVal := 8
		if dv, exists := r["max_depth"]; exists {
			depthVal = intValue(dv)
		}
		if mode == "shallow" && depthVal == 0 && legacyPersonal[canonical] {
			changed = true
			continue
		}
		migratedRoots = append(migratedRoots, r)
		seenCanonical[canonical] = true
	}
	for _, def := range DefaultRoots(o.Home, resolvedTemp) {
		absPath, err := absolute(def.Path, resolvedHome)
		if err != nil {
			return err
		}
		canonical, err := resolveMissing(absPath)
		if err != nil {
			return err
		}
		if seenCanonical[canonical] {
			continue
		}
		migratedRoots = append(migratedRoots, object{
			"path":      fsDecode(def.Path),
			"mode":      def.Mode,
			"max_depth": num(def.MaxDepth),
		})
		seenCanonical[canonical] = true
		changed = true
	}

	if !changed {
		summary := object{
			"config":   fsDecode(configPath),
			"backup":   nil,
			"migrated": false,
			"changed":  false,
			"roots":    num(len(migratedRoots)),
		}
		encoded, err := encodeJSON(ctx, summary, true)
		if err != nil {
			return err
		}
		_, err = out.Write(encoded)
		return err
	}

	updatedObj := clone(existingObj)
	updatedObj["roots"] = migratedRoots
	if _, exists := updatedObj["limits"]; !exists {
		updatedObj["limits"] = object{"max_files": num(DefaultMaxFiles), "max_seconds": num(DefaultMaxSeconds)}
	}
	updatedBytes, err := encodeJSON(ctx, updatedObj, true)
	if err != nil {
		return err
	}
	checkUnchanged := func() error {
		return verifyRootsTargetUnchanged(anchor, base, true, beforeMeta)
	}
	if err := checkUnchanged(); err != nil {
		return err
	}
	if err := anchor.atomicWriteChecked(ctx, backupName, existingBytes, o.fault, checkUnchanged); err != nil {
		return err
	}
	if err := anchor.atomicWriteChecked(ctx, base, updatedBytes, o.fault, checkUnchanged); err != nil {
		return err
	}
	summary := object{
		"config":   fsDecode(configPath),
		"backup":   fsDecode(backupPath),
		"migrated": true,
		"changed":  true,
		"roots":    num(len(migratedRoots)),
	}
	encoded, err := encodeJSON(ctx, summary, true)
	if err != nil {
		return err
	}
	_, err = out.Write(encoded)
	return err
}

func validateProjectPath(ctx context.Context, projectArg string, c config, uid uint32) (string, string, int, *dirAnchor, error) {
	if projectArg == "" {
		return "", "", 0, nil, fmt.Errorf("--project path must not be empty")
	}
	raw, err := fsEncode(projectArg)
	if err != nil {
		return "", "", 0, nil, err
	}
	if !filepath.IsAbs(raw) || filepath.Clean(raw) != raw {
		return "", "", 0, nil, fmt.Errorf("--project must be a clean absolute path: %s", projectArg)
	}
	for _, part := range strings.Split(raw, "/") {
		if !safeEntry(part) {
			return "", "", 0, nil, fmt.Errorf("--project is within a credentials/settings location: %s", raw)
		}
	}
	if ownerManagedProtectedReason(raw, c.protected) != "" {
		return "", "", 0, nil, fmt.Errorf("--project cannot target owner-managed storage: %s", raw)
	}
	if err := ctx.Err(); err != nil {
		return "", "", 0, nil, err
	}
	projAnchor, err := openCanonicalAnchoredDir(raw)
	if err != nil {
		return "", "", 0, nil, fmt.Errorf("--project path unavailable or contains symlink: %w", err)
	}
	projMeta, err := fileMetadata(projAnchor.info)
	if err != nil {
		projAnchor.Close()
		return "", "", 0, nil, err
	}
	if !projMeta.Mode.IsDir() || projMeta.UID != uid {
		projAnchor.Close()
		return "", "", 0, nil, fmt.Errorf("--project must be a real directory owned by the current user: %s", raw)
	}
	if err := verifyGitMarkerAnchor(projAnchor, raw, uid); err != nil {
		projAnchor.Close()
		return "", "", 0, nil, fmt.Errorf("--project must be a valid Git repository root owned by the current user: %w", err)
	}
	for _, r := range c.roots {
		if r.mode != "discover" {
			continue
		}
		rootAnchor, err := openAnchoredDir(r.path)
		if err != nil {
			continue
		}
		idx := projAnchor.ancestorIndex(rootAnchor.info)
		rootAnchor.Close()
		if idx >= 0 {
			relSegs := projAnchor.canonicalRelativeFrom(idx)
			for _, seg := range relSegs {
				if !safeEntry(seg) || c.isExcluded(seg) {
					projAnchor.Close()
					return "", "", 0, nil, fmt.Errorf("--project lies inside an excluded or sensitive directory: %s", raw)
				}
			}
			canonicalPath := filepath.Join(append([]string{r.path}, relSegs...)...)
			if ownerManagedProtectedReason(canonicalPath, c.protected) != "" {
				projAnchor.Close()
				return "", "", 0, nil, fmt.Errorf("--project cannot target owner-managed storage: %s", canonicalPath)
			}
			return canonicalPath, r.path, r.depth, projAnchor, nil
		}
	}
	projAnchor.Close()
	return "", "", 0, nil, fmt.Errorf("--project must lie within a configured discover root: %s", raw)
}

func liveAgeDays(b object, now time.Time) (int, bool) {
	if ts := text(b["newest_mtime"]); ts != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, ts); err == nil {
			diff := now.Sub(parsed)
			if diff <= 0 {
				return 0, true
			}
			return int(diff / (24 * time.Hour)), true
		}
	}
	var maxNS int64
	has := false
	for _, mv := range arr(b["members"]) {
		if n, ok := integer(obj(mv)["mtime_ns"]); ok && n.IsInt64() {
			if !has || n.Int64() > maxNS {
				maxNS = n.Int64()
				has = true
			}
		}
	}
	if !has {
		return 0, false
	}
	diff := now.Sub(time.Unix(0, maxNS))
	if diff <= 0 {
		return 0, true
	}
	return int(diff / (24 * time.Hour)), true
}

func readBatchInput(ctx context.Context, file string, fromStdin bool, schema string, o Options) (object, error) {
	if fromStdin {
		r := o.Stdin
		if r == nil {
			r = os.Stdin
		}
		var b bytes.Buffer
		bounded := io.LimitReader(r, jsonFileLimit+1)
		buf := make([]byte, 32768)
		for {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			n, err := bounded.Read(buf)
			if n > 0 {
				b.Write(buf[:n])
			}
			if err != nil {
				if err == io.EOF {
					break
				}
				return nil, fmt.Errorf("Cannot read batch JSON from stdin: %w", err)
			}
		}
		if b.Len() > jsonFileLimit {
			return nil, fmt.Errorf("JSON size limit exceeded on stdin")
		}
		v, err := decodeJSON(ctx, b.Bytes())
		if err != nil {
			return nil, fmt.Errorf("Cannot read valid JSON from stdin: %w", err)
		}
		m, ok := v.(object)
		if !ok || text(m["schema"]) != schema {
			return nil, fmt.Errorf("Invalid batch schema on stdin; expected %s", schema)
		}
		return m, nil
	}
	encodedPath, err := fsEncode(file)
	if err != nil {
		return nil, err
	}
	absPath, err := absolute(encodedPath, o.Home)
	if err != nil {
		return nil, err
	}
	return readJSON(ctx, absPath, schema)
}

func matchesListScope(b object, scope string) bool {
	ls := text(b["lifecycle_state"])
	switch scope {
	case "all":
		return true
	case "needs-review":
		return ls == "needs_review" || text(b["review_state"]) == "new" || text(b["review_state"]) == "changed"
	case "purge-ready":
		return ls == "purge_ready"
	case "task":
		return ls == "active_task" || ls == "expiring_soon"
	case "keep":
		return ls == "kept"
	case "protected":
		return ls == "protected" || flag(b["protected"])
	default:
		return false
	}
}

// Run executes one foreground command. It waits for every Git child and releases
// the flock before returning. External cancellation fails without publishing a
// successful scan; a configured scan budget instead publishes honest coverage.
func Run(ctx context.Context, args []string, out, errOut io.Writer, o Options) int {
	a, e := parseArgs(args)
	if e != nil {
		fmt.Fprintln(errOut, "agent-artifacts:", e)
		fmt.Fprintln(errOut, usage)
		return 2
	}
	if a.help {
		fmt.Fprintln(out, usage)
		return 0
	}
	if a.command == "version" {
		fmt.Fprintln(out, buildinfo.Read().Label())
		return 0
	}
	fail := func(e error) int { fmt.Fprintln(errOut, "agent-artifacts:", e); return 1 }
	if e = platformAvailable(); e != nil {
		return fail(e)
	}
	if e = ctx.Err(); e != nil {
		return fail(e)
	}
	// The standalone developer CLI honors HOME for its configuration and
	// scan defaults. Service authority uses the account database instead.
	explicitHome := o.Home != ""
	if o.Home == "" {
		o.Home, e = os.UserHomeDir()
		if e != nil {
			return fail(e)
		}
	}
	if o.UID == nil {
		uid := uint32(os.Getuid())
		o.UID = &uid
	}
	if o.now == nil {
		o.now = time.Now
	}
	if o.fs == nil {
		o.fs = systemFS{}
	}
	configPath, configSet := a.values["--config"]
	if !configSet {
		resolvedCfg, _ := ResolveDefaultConfigPath(o.Home)
		configPath = fsDecode(resolvedCfg)
	}
	configPath, e = fsEncode(configPath)
	if e != nil {
		return fail(e)
	}
	configPath, e = absolute(configPath, o.Home)
	if e != nil {
		return fail(e)
	}
	if a.command == "init-roots" {
		if e = runInitRoots(ctx, a, configPath, out, o); e != nil {
			return fail(e)
		}
		return 0
	}
	if a.command == "purge" {
		statePath, stateSet := a.values["--state-dir"]
		if !stateSet {
			statePath = fsDecode(filepath.Join(o.Home, ".local/share/agent-artifacts"))
		}
		statePath, e = fsEncode(statePath)
		if e != nil {
			return fail(e)
		}
		targets := make([]PurgeTarget, 0, len(a.purgeIDs))
		for _, id := range a.purgeIDs {
			targets = append(targets, PurgeTarget{ID: id})
		}
		res, err := Purge(ctx, PurgeRequest{
			ConfigPath:            configPath,
			StateDir:              statePath,
			Targets:               targets,
			AllPurgeReady:         a.allPurgeReady,
			Confirm:               !a.dryRun,
			DryRun:                a.dryRun,
			OverrideCooldown:      a.overrideCooldown,
			ExpectedConfirmDigest: a.values["--confirm-digest"],
			Actor:                 "cli",
		}, o)
		// Always emit a non-empty PurgeResult (especially partial results after
		// files have already moved to Trash) BEFORE returning a non-zero exit error.
		if res.Schema != "" || res.BatchID != "" || len(res.Results) > 0 {
			if encoded, merr := json.MarshalIndent(res, "", "  "); merr == nil {
				_, _ = out.Write(append(encoded, '\n'))
			} else if err == nil {
				return fail(merr)
			}
		}
		if err != nil {
			return fail(err)
		}
		return 0
	}
	c, e := loadConfig(ctx, configPath, o.Home)
	if e != nil {
		return fail(e)
	}
	projectArg, projectSet := a.values["--project"]
	var projectPath, projectRootPath string
	var projectDepth int
	var projectAnchor *dirAnchor
	if a.command == "scan" && projectSet {
		projectPath, projectRootPath, projectDepth, projectAnchor, e = validateProjectPath(ctx, projectArg, c, *o.UID)
		if e != nil {
			return fail(e)
		}
		defer projectAnchor.Close()
	}
	_, hasBatch := a.values["--batch"]
	isBatch := hasBatch || a.stdin
	var batchPayload object
	if (a.command == "assess" || a.command == "decide") && isBatch {
		schema := decisionBatchSchema
		if a.command == "assess" {
			schema = assessmentBatchSchema
		}
		batchPayload, e = readBatchInput(ctx, a.values["--batch"], a.stdin, schema, o)
		if e != nil {
			return fail(e)
		}
		if a.command == "assess" {
			items, ok := batchPayload["assessments"].([]any)
			if !ok || len(items) == 0 || len(items) > maxBatchItems {
				return fail(fmt.Errorf("Assessment batch must contain 1..%d assessments", maxBatchItems))
			}
		} else {
			items, ok := batchPayload["decisions"].([]any)
			if !ok || len(items) == 0 || len(items) > maxBatchItems {
				return fail(fmt.Errorf("Decision batch must contain 1..%d decisions", maxBatchItems))
			}
		}
	}
	statePath, stateSet := a.values["--state-dir"]
	if !stateSet {
		statePath = fsDecode(filepath.Join(o.Home, ".local/share/agent-artifacts"))
	}
	statePath, e = fsEncode(statePath)
	if e != nil {
		return fail(e)
	}
	state, e := validateState(ctx, statePath, o.Home, c, *o.UID)
	if e != nil {
		return fail(e)
	}
	if e = ctx.Err(); e != nil {
		return fail(e)
	}
	if e = os.MkdirAll(state, 0700); e != nil {
		return fail(e)
	}
	if _, e = validateState(ctx, state, o.Home, c, *o.UID); e != nil {
		return fail(e)
	}
	stateAnchor, e := openAnchoredDir(state)
	if e != nil {
		return fail(e)
	}
	defer stateAnchor.Close()
	stateMeta, e := fileMetadata(stateAnchor.info)
	if e != nil || !stateMeta.Mode.IsDir() || stateMeta.UID != *o.UID || stateMeta.Mode&(os.ModePerm|os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0700 {
		return fail(fmt.Errorf("State directory must be a mode 0700 directory owned by the current user"))
	}
	if o.publish == nil {
		o.publish = func(ctx context.Context, p string, b []byte) error {
			return stateAnchor.atomicWriteChecked(ctx, filepath.Base(p), b, o.fault, nil)
		}
	}
	unlock, e := stateAnchor.lockState(*o.UID)
	if e != nil {
		return fail(e)
	}
	defer unlock()
	if e = checkAnchoredStateSymlinks(stateAnchor); e != nil {
		return fail(e)
	}
	decisions, prevDecisionsRaw, hadPrevDecisions, e := readDecisionsAnchored(ctx, stateAnchor, *o.UID)
	if e != nil {
		return fail(e)
	}
	inventory, invInfo, invExists, e := readInventoryAnchored(ctx, stateAnchor, *o.UID)
	if e != nil {
		return fail(e)
	}
	if !invExists {
		inventory = nil
	}
	if a.command == "register" {
		if e = runRegister(ctx, a, c, state, inventory, decisions, invInfo, prevDecisionsRaw, hadPrevDecisions, out, o); e != nil {
			return fail(e)
		}
		return 0
	}
	completedScopeProject := ""
	var scopeAnchor *dirAnchor
	var confirmedAbsent map[string]bool
	if a.command == "scan" {
		priorBranchEvidence := extractPriorBranchEvidence(inventory, decisions)
		if projectSet {
			if inventory == nil {
				return fail(fmt.Errorf("No full inventory exists; run scan without --project first"))
			}
			scopedOpts := o
			scopedOpts.fs = newAnchoredCandidateFS(projectPath, projectAnchor)
			sc := newScanner(ctx, c, scopedOpts)
			sc.priorBranchEvidence = priorBranchEvidence
			scoped, err := sc.runScoped(state, projectPath, projectDepth)
			if err != nil {
				return fail(err)
			}
			var absentIDs map[string]bool
			inventory, absentIDs, e = mergeProjectScan(ctx, inventory, scoped, projectPath, projectRootPath, o.now(), c.sharedTemp)
			if e != nil {
				return fail(e)
			}
			if flag(obj(scoped["scan"])["complete"]) {
				completedScopeProject = projectPath
				scopeAnchor = projectAnchor
				confirmedAbsent = absentIDs
			}
		} else {
			sc := newScanner(ctx, c, o)
			sc.priorBranchEvidence = priorBranchEvidence
			includeSharedTmp := !explicitHome || o.SharedTemp != ""
			if !includeSharedTmp && c.sharedTemp != "" {
				for _, r := range c.roots {
					if r.path == c.sharedTemp || r.path == "/private/tmp" {
						includeSharedTmp = true
						break
					}
				}
			}
			sc.includeSharedTemp = includeSharedTmp
			inventory, e = sc.run(state)
			if e != nil {
				return fail(e)
			}
		}
	} else if inventory == nil {
		return fail(fmt.Errorf("No inventory exists; run scan first"))
	}
	now := o.now().UTC()
	reconcileOpts := reconcileOptions{
		markFullAbsent:        a.command == "scan" && !projectSet,
		completedScopeProject: completedScopeProject,
		scopeAnchor:           scopeAnchor,
		confirmedAbsent:       confirmedAbsent,
		clearBranchStatus:     a.command == "scan" && !projectSet,
	}
	if e = reconcileWithOptions(ctx, inventory, decisions, now, reconcileOpts); e != nil {
		return fail(e)
	}
	if a.command == "scan" {
		evaluateTaskBranchExpiry(ctx, inventory, o, c.seconds, now, projectPath)
	}
	printJSON := func(v any) int {
		b, e := encodeJSON(ctx, v, true)
		if e != nil {
			return fail(e)
		}
		if _, e = out.Write(b); e != nil {
			return fail(e)
		}
		return 0
	}
	byID := make(map[string]object, len(arr(inventory["bundles"])))
	for _, v := range arr(inventory["bundles"]) {
		b := obj(v)
		byID[text(b["id"])] = b
	}
	records := obj(decisions["records"])
	var bundle object
	var batchIDs []any
	if a.command == "show" || ((a.command == "assess" || a.command == "decide") && !isBatch) {
		bundle = byID[a.id]
		if bundle == nil {
			if a.command == "show" && records[a.id] != nil {
				return printJSON(object{"id": a.id, "bundle": nil, "retained_record": records[a.id]})
			}
			return fail(fmt.Errorf("Unknown bundle ID: %s", a.id))
		}
	}
	if a.command == "assess" && isBatch {
		items := batchPayload["assessments"].([]any)
		type validatedAssessmentItem struct {
			id         string
			bundle     object
			assessment object
		}
		seen := make(map[string]bool, len(items))
		validated := make([]validatedAssessmentItem, 0, len(items))
		for _, raw := range items {
			m, ok := raw.(object)
			if !ok {
				return fail(fmt.Errorf("Assessment batch entry must be an object"))
			}
			id, ok := m["id"].(string)
			if !ok || id == "" {
				return fail(fmt.Errorf("Assessment batch entry requires non-empty id"))
			}
			if seen[id] {
				return fail(fmt.Errorf("Duplicate bundle ID in assessment batch: %s", id))
			}
			seen[id] = true
			b := byID[id]
			if b == nil {
				return fail(fmt.Errorf("Unknown bundle ID in batch: %s", id))
			}
			if expected, hasDigest := m["digest"]; hasDigest && expected != nil {
				ds, ok := expected.(string)
				if !ok || ds != text(b["metadata_digest"]) {
					return fail(fmt.Errorf("Digest mismatch for bundle %s", id))
				}
			}
			assessment, err := validateAssessment(m, false)
			if err != nil {
				return fail(fmt.Errorf("Bundle %s: %w", id, err))
			}
			if !flag(b["complete"]) || !zero(obj(b["git"])["unknown"]) {
				return fail(fmt.Errorf("Cannot attach an assessment to an incomplete or Git-uncertain bundle %s; rescan first", id))
			}
			validated = append(validated, validatedAssessmentItem{id: id, bundle: b, assessment: assessment})
		}
		for _, item := range validated {
			record := obj(records[item.id])
			if record == nil || flag(record["stale"]) || record["purged"] != nil || record["digest"] != item.bundle["metadata_digest"] {
				record = object{"path": item.bundle["path"], "digest": item.bundle["metadata_digest"], "member_count": item.bundle["files"], "stale": false, "assessment": nil, "decision": nil}
			} else {
				record["member_count"] = item.bundle["files"]
				delete(record, "stale_reason")
				delete(record, "purged")
			}
			if item.bundle["project"] != nil {
				record["project"] = item.bundle["project"]
			}
			item.assessment["date"] = timestamp(now)
			item.assessment["digest"] = item.bundle["metadata_digest"]
			record["assessment"] = item.assessment
			records[item.id] = record
			batchIDs = append(batchIDs, item.id)
		}
		if e = reconcileExisting(ctx, inventory, decisions, now); e != nil {
			return fail(e)
		}
	} else if a.command == "decide" && isBatch {
		items := batchPayload["decisions"].([]any)
		type validatedDecisionItem struct {
			id       string
			bundle   object
			decision object
		}
		seen := make(map[string]bool, len(items))
		validated := make([]validatedDecisionItem, 0, len(items))
		for _, raw := range items {
			m, ok := raw.(object)
			if !ok {
				return fail(fmt.Errorf("Decision batch entry must be an object"))
			}
			id, ok := m["id"].(string)
			if !ok || id == "" {
				return fail(fmt.Errorf("Decision batch entry requires non-empty id"))
			}
			if seen[id] {
				return fail(fmt.Errorf("Duplicate bundle ID in decision batch: %s", id))
			}
			seen[id] = true
			b := byID[id]
			if b == nil {
				return fail(fmt.Errorf("Unknown bundle ID in batch: %s", id))
			}
			if expected, hasDigest := m["digest"]; hasDigest && expected != nil {
				ds, ok := expected.(string)
				if !ok || ds != text(b["metadata_digest"]) {
					return fail(fmt.Errorf("Digest mismatch for bundle %s", id))
				}
			}
			choice, ok := normalizeChoice(text(m["choice"]))
			if !ok {
				return fail(fmt.Errorf("Invalid choice for bundle %s", id))
			}
			reason, ok := m["reason"].(string)
			if !ok || pyBlank(reason) {
				return fail(fmt.Errorf("Decision reason must not be empty for bundle %s", id))
			}
			if !utf8.ValidString(reason) || len(reason) > maxReasonBytes || strings.ContainsRune(reason, 0) {
				return fail(fmt.Errorf("Decision reason exceeds %d UTF-8 bytes for bundle %s", maxReasonBytes, id))
			}
			if !decisionChoiceAllowed(b, choice) {
				return fail(fmt.Errorf("Protected, tracked, incomplete or Git-uncertain bundle %s allows keep/defer only", id))
			}
			dec := object{"choice": choice, "reason": reason, "date": timestamp(now), "digest": b["metadata_digest"]}
			ttlVal, hasTTL := m["ttl"]
			ttlDaysVal, hasDays := m["ttl_days"]
			if hasTTL && ttlVal != nil && hasDays && ttlDaysVal != nil {
				return fail(fmt.Errorf("specify ttl or ttl_days, not both (%s)", id))
			}
			if hasTTL && ttlVal != nil {
				if choice != "task" {
					return fail(fmt.Errorf("ttl is only valid for task decisions (%s)", id))
				}
				ts, ok := ttlVal.(string)
				if !ok {
					return fail(fmt.Errorf("Invalid ttl for bundle %s", id))
				}
				dur, err := parseDurationSpec(ts)
				if err != nil {
					return fail(fmt.Errorf("Bundle %s: %w", id, err))
				}
				dec["expires_at"] = timestamp(now.Add(dur))
			} else if hasDays && ttlDaysVal != nil {
				if choice != "task" {
					return fail(fmt.Errorf("ttl_days is only valid for task decisions (%s)", id))
				}
				z, ok := integer(ttlDaysVal)
				if !ok || !z.IsInt64() || z.Int64() < 1 || z.Int64() > 365 {
					return fail(fmt.Errorf("ttl_days must be 1..365 for bundle %s", id))
				}
				dec["expires_at"] = timestamp(now.Add(time.Duration(z.Int64()) * 24 * time.Hour))
			}
			revVal, hasRev := m["revisit"]
			revDaysVal, hasRevDays := m["revisit_days"]
			if hasRev && revVal != nil && hasRevDays && revDaysVal != nil {
				return fail(fmt.Errorf("specify revisit or revisit_days, not both (%s)", id))
			}
			if hasRev && revVal != nil {
				if choice != "defer" {
					return fail(fmt.Errorf("revisit is only valid for defer decisions (%s)", id))
				}
				rs, ok := revVal.(string)
				if !ok {
					return fail(fmt.Errorf("Invalid revisit for bundle %s", id))
				}
				dur, err := parseDurationSpec(rs)
				if err != nil {
					return fail(fmt.Errorf("Bundle %s: %w", id, err))
				}
				dec["revisit_at"] = timestamp(now.Add(dur))
			} else if hasRevDays && revDaysVal != nil {
				if choice != "defer" {
					return fail(fmt.Errorf("revisit_days is only valid for defer decisions (%s)", id))
				}
				z, ok := integer(revDaysVal)
				if !ok || !z.IsInt64() || z.Int64() < 1 || z.Int64() > 365 {
					return fail(fmt.Errorf("revisit_days must be 1..365 for bundle %s", id))
				}
				dec["revisit_at"] = timestamp(now.Add(time.Duration(z.Int64()) * 24 * time.Hour))
			}
			if brVal, hasBranch := m["branch"]; hasBranch && brVal != nil {
				if choice != "task" {
					return fail(fmt.Errorf("branch is only valid for task decisions (%s)", id))
				}
				brObj, err := validateDecisionBranch(brVal)
				if err != nil {
					return fail(fmt.Errorf("Bundle %s: %w", id, err))
				}
				dec["branch"] = brObj
			}
			validated = append(validated, validatedDecisionItem{id: id, bundle: b, decision: dec})
		}
		for _, item := range validated {
			record := obj(records[item.id])
			if record == nil || flag(record["stale"]) || record["purged"] != nil || record["digest"] != item.bundle["metadata_digest"] {
				record = object{"path": item.bundle["path"], "digest": item.bundle["metadata_digest"], "member_count": item.bundle["files"], "stale": false, "assessment": nil, "decision": nil}
			} else {
				record["member_count"] = item.bundle["files"]
				delete(record, "stale_reason")
				delete(record, "purged")
			}
			if item.bundle["project"] != nil {
				record["project"] = item.bundle["project"]
			}
			record["decision"] = item.decision
			records[item.id] = record
			batchIDs = append(batchIDs, item.id)
		}
		if e = reconcileWithOptions(ctx, inventory, decisions, now, reconcileOptions{
			clearBranchStatusIDs: seen,
		}); e != nil {
			return fail(e)
		}
	} else if a.command == "assess" || a.command == "decide" {
		id := text(bundle["id"])
		record := obj(records[id])
		if record == nil || flag(record["stale"]) || record["purged"] != nil || record["digest"] != bundle["metadata_digest"] {
			record = object{"path": bundle["path"], "digest": bundle["metadata_digest"], "member_count": bundle["files"], "stale": false, "assessment": nil, "decision": nil}
		} else {
			record["member_count"] = bundle["files"]
			delete(record, "stale_reason")
			delete(record, "purged")
		}
		if bundle["project"] != nil {
			record["project"] = bundle["project"]
		}
		if a.command == "assess" {
			v := object{}
			hasFlags := false
			for _, k := range assessmentKeys {
				value, ok := a.values["--"+strings.ReplaceAll(k, "_", "-")]
				hasFlags = hasFlags || ok
				if ok {
					v[k] = value
				} else {
					v[k] = nil
				}
			}
			file := a.values["--file"]
			if file != "" && hasFlags {
				return fail(fmt.Errorf("Use an assessment file or flags, not both"))
			}
			if file != "" {
				file, e = fsEncode(file)
				if e != nil {
					return fail(e)
				}
				file, e = absolute(file, o.Home)
				if e != nil {
					return fail(e)
				}
				v, e = readJSON(ctx, file, assessmentSchema)
				if e != nil {
					return fail(e)
				}
			}
			assessment, e := validateAssessment(v, file != "")
			if e != nil {
				return fail(e)
			}
			if !flag(bundle["complete"]) || !zero(obj(bundle["git"])["unknown"]) {
				return fail(fmt.Errorf("Cannot attach an assessment to an incomplete or Git-uncertain bundle; rescan first"))
			}
			assessment["date"] = timestamp(now)
			assessment["digest"] = bundle["metadata_digest"]
			record["assessment"] = assessment
		} else {
			choice, _ := normalizeChoice(a.values["--choice"])
			reason := a.values["--reason"]
			if pyBlank(reason) {
				return fail(fmt.Errorf("Decision reason must not be empty"))
			}
			if !utf8.ValidString(reason) || len(reason) > maxReasonBytes || strings.ContainsRune(reason, 0) {
				return fail(fmt.Errorf("Decision reason exceeds %d UTF-8 bytes or contains invalid characters", maxReasonBytes))
			}
			if !decisionChoiceAllowed(bundle, choice) {
				return fail(fmt.Errorf("Protected, incomplete or Git-uncertain bundles allow keep/defer only"))
			}
			dec := object{"choice": choice, "reason": reason, "date": timestamp(now), "digest": bundle["metadata_digest"]}
			if a.hasTTL {
				dec["expires_at"] = timestamp(now.Add(a.ttlDur))
			}
			if a.hasRevisit {
				dec["revisit_at"] = timestamp(now.Add(a.revisitDur))
			}
			if a.branch {
				proj := text(bundle["project"])
				if proj == "" {
					return fail(fmt.Errorf("--branch requires a bundle inside a Git repository"))
				}
				repoRaw, err := fsEncode(proj)
				if err != nil {
					return fail(err)
				}
				br, err := captureRepoBranch(ctx, repoRaw, o, c.seconds)
				if err != nil {
					return fail(err)
				}
				dec["branch"] = object{"repo": br.Repo, "branch_name": br.BranchName, "head_oid": br.HeadOID}
			}
			record["decision"] = dec
		}
		records[id] = record
		clearIDs := map[string]bool(nil)
		if a.command == "decide" {
			clearIDs = map[string]bool{id: true}
		}
		if e = reconcileWithOptions(ctx, inventory, decisions, now, reconcileOptions{
			clearBranchStatusIDs: clearIDs,
		}); e != nil {
			return fail(e)
		}
	}
	switch a.command {
	case "scan", "report", "assess", "decide":
		if e = publishState(ctx, state, inventory, decisions, prevDecisionsRaw, hadPrevDecisions, o); e != nil {
			return fail(e)
		}
		if a.command == "scan" {
			summary := object{"state_dir": fsDecode(state), "scan": inventory["scan"], "totals": inventory["totals"]}
			if projectSet {
				summary["project"] = fsDecode(projectPath)
			}
			return printJSON(summary)
		}
		if a.command == "report" {
			_, e = fmt.Fprintln(out, state+"/report.html")
			if e != nil {
				return fail(e)
			}
			return 0
		}
		if isBatch {
			return printJSON(object{"count": num(len(batchIDs)), "ids": batchIDs, "cleanup_authorized": false})
		}
		return printJSON(object{"id": bundle["id"], "record": records[text(bundle["id"])], "cleanup_authorized": false})
	case "list":
		scope := "needs-review"
		if s, ok := a.values["--scope"]; ok {
			scope = s
		} else if a.all {
			scope = "all"
		}
		projFilter := strings.ToLower(a.values["--project"])
		catFilter := a.values["--category"]
		selected := []any{}
		for _, v := range arr(inventory["bundles"]) {
			if e = ctx.Err(); e != nil {
				return fail(e)
			}
			b := obj(v)
			if !matchesListScope(b, scope) {
				continue
			}
			if projFilter != "" {
				proj := strings.ToLower(text(b["project"]))
				if proj == "" || !strings.Contains(proj, projFilter) {
					continue
				}
			}
			if catFilter != "" {
				if text(obj(b["signals"])["category"]) != catFilter {
					continue
				}
			}
			if a.hasOlderThan {
				days, ok := liveAgeDays(b, now)
				if !ok || days < a.olderThan {
					continue
				}
			}
			selected = append(selected, b)
		}
		if a.json {
			outList := make([]any, 0, len(selected))
			for _, v := range selected {
				b := clone(obj(v))
				if sig := obj(b["signals"]); sig != nil {
					sigCopy := clone(sig)
					if days, ok := liveAgeDays(b, now); ok {
						sigCopy["age_days"] = num(days)
					}
					b["signals"] = sigCopy
				}
				outList = append(outList, b)
			}
			return printJSON(outList)
		}
		for _, v := range selected {
			b := obj(v)
			p, e := fsEncode(text(b["path"]))
			if e != nil {
				return fail(e)
			}
			hint := ""
			if sig := obj(b["signals"]); sig != nil && text(sig["suggested_lifespan"]) != "" {
				hint = "\thint:" + text(sig["suggested_lifespan"]) + " (unverified)"
			}
			life := ""
			if ls := text(b["lifecycle_state"]); ls != "" {
				life = "\tlife:" + ls
			}
			age := ""
			if days, ok := liveAgeDays(b, now); ok {
				if days == 0 {
					age = "\tage:<1d"
				} else {
					age = fmt.Sprintf("\tage:%dd", days)
				}
			}
			size := ""
			if flag(b["members_truncated"]) && !flag(b["protected"]) {
				size = "\ttoo large to move to Trash"
			}
			if _, e = fmt.Fprintf(out, "%s\t%s%s%s%s%s\t%s files\t%s bytes\t%s\n", text(b["id"]), text(b["review_state"]), life, hint, age, size, b["files"], b["bytes"], p); e != nil {
				return fail(e)
			}
		}
		return 0
	case "show":
		b := clone(bundle)
		if sig := obj(b["signals"]); sig != nil {
			sigCopy := clone(sig)
			if days, ok := liveAgeDays(b, now); ok {
				sigCopy["age_days"] = num(days)
			}
			b["signals"] = sigCopy
		}
		b["retained_record"] = records[text(bundle["id"])]
		return printJSON(b)
	}
	return fail(fmt.Errorf("unknown command"))
}
