package artifactscan

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	maxLooseRemoteWalkDepth   = 16
	maxLooseRemoteWalkEntries = 4096
)

type repoBranchSnapshot struct {
	verified          bool
	errReason         string
	defaultRef        string
	defaultShort      string
	heads             map[string]string
	remoteRefs        map[string]string
	configuredRemotes []string
	probeRemoteNames  []string
	looseRemoteRefs   []string
}

func verifyAnchoredDirOwned(anc *dirAnchor, uid uint32, label string) error {
	if anc == nil || anc.info == nil {
		return fmt.Errorf("%s metadata unavailable", label)
	}
	m, err := fileMetadata(anc.info)
	if err != nil {
		return fmt.Errorf("cannot inspect %s ownership: %w", label, err)
	}
	if !m.Mode.IsDir() || m.Mode&os.ModeSymlink != 0 || m.UID != uid {
		return fmt.Errorf("%s failed directory ownership verification", label)
	}
	return nil
}

func collectOwnedLooseRemoteRefs(ctx context.Context, commonDir string, uid uint32, addRemote func(string), looseRefs *[]string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cleanCommon := filepath.Clean(commonDir)
	if cleanCommon == "" || !filepath.IsAbs(cleanCommon) {
		return fmt.Errorf("common Git directory path is invalid")
	}
	commonAnc, err := openAnchoredDir(cleanCommon)
	if err != nil {
		return fmt.Errorf("cannot open common Git directory: %w", err)
	}
	defer commonAnc.Close()
	if err := verifyAnchoredDirOwned(commonAnc, uid, "common Git directory"); err != nil {
		return err
	}
	refsAnc, err := commonAnc.openChildDir("refs")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("cannot open loose refs directory: %w", err)
	}
	defer refsAnc.Close()
	if err := verifyAnchoredDirOwned(refsAnc, uid, "loose refs directory"); err != nil {
		return err
	}
	remAnc, err := refsAnc.openChildDir("remotes")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("cannot open loose remote refs directory: %w", err)
	}
	defer remAnc.Close()
	if err := verifyAnchoredDirOwned(remAnc, uid, "loose remote refs directory"); err != nil {
		return err
	}
	seenEntries := 0
	return walkLooseRemoteRefs(ctx, remAnc, "", 0, uid, &seenEntries, addRemote, looseRefs)
}

func walkLooseRemoteRefs(ctx context.Context, anc *dirAnchor, relPrefix string, depth int, uid uint32, seenEntries *int, addRemote func(string), looseRefs *[]string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if depth > maxLooseRemoteWalkDepth {
		return fmt.Errorf("loose remote refs directory exceeded depth budget")
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		batch, rerr := anc.readDirEntries(128)
		for _, entry := range batch {
			*seenEntries++
			if *seenEntries > maxLooseRemoteWalkEntries {
				return fmt.Errorf("loose remote refs directory exceeded entry budget")
			}
			name := entry.Name()
			if name == "" || name == "." || name == ".." {
				continue
			}
			if entry.Type()&os.ModeSymlink != 0 {
				return fmt.Errorf("symlink inside loose remote refs directory: %s", name)
			}
			m, lerr := anc.lstatChild(name)
			if lerr != nil {
				return fmt.Errorf("cannot stat loose remote ref entry %s: %w", name, lerr)
			}
			if m.Mode&os.ModeSymlink != 0 || m.UID != uid {
				return fmt.Errorf("unsafe loose remote ref entry: %s", name)
			}
			rel := name
			if relPrefix != "" {
				rel = relPrefix + "/" + name
			}
			if m.Mode.IsDir() {
				addRemote(rel)
				childAnc, oerr := anc.openChildDir(name)
				if oerr != nil {
					return fmt.Errorf("cannot open loose remote refs subdirectory %s: %w", rel, oerr)
				}
				if verr := verifyAnchoredDirOwned(childAnc, uid, "loose remote refs subdirectory "+rel); verr != nil {
					childAnc.Close()
					return verr
				}
				werr := walkLooseRemoteRefs(ctx, childAnc, rel, depth+1, uid, seenEntries, addRemote, looseRefs)
				childAnc.Close()
				if werr != nil {
					return werr
				}
			} else if m.Mode.IsRegular() {
				*looseRefs = append(*looseRefs, rel)
			} else {
				return fmt.Errorf("unexpected non-regular loose remote ref entry: %s", rel)
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return nil
			}
			return fmt.Errorf("cannot read loose remote refs directory: %w", rerr)
		}
	}
}

type branchExpiryChecker struct {
	ctx   context.Context
	cl    *classifier
	repos map[string]repoBranchSnapshot
}

func newBranchExpiryChecker(ctx context.Context, o Options, seconds float64) *branchExpiryChecker {
	if o.now == nil {
		o.now = time.Now
	}
	if o.fs == nil {
		o.fs = systemFS{}
	}
	if seconds <= 0 {
		seconds = float64(DefaultMaxSeconds)
	}
	begin := o.now()
	return &branchExpiryChecker{
		ctx:   ctx,
		cl:    newClassifier(ctx, o.fs, o.now, begin, seconds, *o.UID, o.git),
		repos: map[string]repoBranchSnapshot{},
	}
}

func (c *branchExpiryChecker) Close() {
	if c != nil && c.cl != nil {
		c.cl.Close()
	}
}

// collectConfiguredRemotes returns the actual configured remote names from
// `git remote` (including remote names containing "/"), failing closed on any
// command error or stderr output.
func collectConfiguredRemotes(cl *classifier, repo string) ([]string, bool) {
	if err := cl.ensureRepoVerified(repo); err != nil {
		return nil, false
	}
	remCfgRes, remCfgErr := cl.command(repo, []string{"remote"}, nil)
	if remCfgErr != nil || remCfgRes.code != 0 || len(bytes.TrimSpace(remCfgRes.stderr)) > 0 {
		return nil, false
	}
	var out []string
	seen := map[string]bool{}
	if rawRem := strings.TrimSuffix(string(remCfgRes.output), "\n"); rawRem != "" {
		for _, line := range strings.Split(rawRem, "\n") {
			rn := strings.TrimSuffix(line, "\r")
			if rn == "" || seen[rn] {
				continue
			}
			if _, perr := parseGitHead([]byte("ref: refs/remotes/" + rn + "/HEAD\n")); perr != nil {
				continue
			}
			seen[rn] = true
			out = append(out, rn)
		}
	}
	return out, true
}

// collectRepoRefs reads all local branch heads and local remote-tracking refs
// in one bounded local Git command (zero network fetches, zero lazy fetches).
// remoteRefs maps full refs/remotes/... refnames to their commit OIDs without
// splitting on the first "/", preserving remote names containing "/". Only
// actual remote HEAD aliases (refs/remotes/origin/HEAD,
// refs/remotes/<configuredRemote>/HEAD, or symbolic refs/remotes/.../HEAD
// aliases) are excluded so valid nested branch refs such as
// refs/remotes/team/upstream/feature/HEAD are never dropped.
func collectRepoRefs(cl *classifier, repo string, configuredRemotes []string) (heads map[string]string, remoteRefs map[string]string, remoteOrigin map[string]string, remotePrefixes []string, originHeadPresent bool, ok bool) {
	heads = map[string]string{}
	remoteRefs = map[string]string{}
	remoteOrigin = map[string]string{}
	if err := cl.ensureRepoVerified(repo); err != nil {
		return nil, nil, nil, nil, false, false
	}
	configuredHeadSet := make(map[string]bool, len(configuredRemotes))
	for _, rn := range configuredRemotes {
		if rn != "" {
			configuredHeadSet["refs/remotes/"+rn+"/HEAD"] = true
		}
	}
	refRes, err := cl.command(repo, []string{"for-each-ref", "--format=%(refname)%09%(objectname)%09%(symref)", "refs/heads", "refs/remotes"}, nil)
	if err != nil || refRes.code != 0 || len(bytes.TrimSpace(refRes.stderr)) > 0 {
		return nil, nil, nil, nil, false, false
	}
	seenPrefix := map[string]bool{}
	addPrefix := func(p string) {
		if p != "" && !seenPrefix[p] {
			seenPrefix[p] = true
			remotePrefixes = append(remotePrefixes, p)
		}
	}
	rawOut := strings.TrimSuffix(string(refRes.output), "\n")
	for _, line := range strings.Split(rawOut, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) != 3 {
			continue
		}
		refName, oid, symref := parts[0], parts[1], parts[2]
		if !isValidLowerGitHexOID(oid) {
			continue
		}
		if refName == "refs/remotes/origin/HEAD" {
			originHeadPresent = true
			continue
		}
		if strings.HasPrefix(refName, "refs/heads/") {
			heads[strings.TrimPrefix(refName, "refs/heads/")] = oid
		} else if strings.HasPrefix(refName, "refs/remotes/") {
			rest := strings.TrimPrefix(refName, "refs/remotes/")
			if rest == "" || !strings.Contains(rest, "/") {
				continue
			}
			if firstSeg, _, cutOK := strings.Cut(rest, "/"); cutOK {
				addPrefix(firstSeg)
			}
			// Exclude ONLY actual remote HEAD aliases:
			// - refs/remotes/<configuredRemote>/HEAD
			// - symbolic refs/remotes/<remote>/HEAD aliases (symref != "")
			// Never drop valid nested branch refs like refs/remotes/team/upstream/feature/HEAD.
			if configuredHeadSet[refName] {
				continue
			}
			if symref != "" && strings.HasSuffix(rest, "/HEAD") {
				prefix := strings.TrimSuffix(rest, "/HEAD")
				if strings.HasPrefix(symref, "refs/remotes/"+prefix+"/") {
					addPrefix(prefix)
					continue
				}
			}
			remoteRefs[refName] = oid
			if strings.HasPrefix(refName, "refs/remotes/origin/") {
				remoteOrigin[refName] = oid
			}
		}
	}
	return heads, remoteRefs, remoteOrigin, remotePrefixes, originHeadPresent, true
}

// classifyRemoteRefs splits matching remote-tracking refs for branchName into
// two strictly separated sets:
//   - exactMatched / exactNames: ONLY refs/remotes/<configuredRemote>/<branchName>
//     where <configuredRemote> is an actual configured remote from `git remote`
//     (including remotes containing "/").
//   - ambiguousMatched / ambiguousNames: any OTHER refs/remotes/... ref ending
//     with "/"+branchName that does not match a configured remote prefix (for
//     example refs/remotes/origin/release/topic or an unconfigured remote ref).
//
// Only exactMatched may supply an OID or prove a merge; ambiguousMatched may
// only block expiry when unmerged or unverifiable.
func classifyRemoteRefs(remoteRefs map[string]string, configuredRemotes []string, branchName string) (exactMatched map[string]string, exactNames []string, ambiguousMatched map[string]string, ambiguousNames []string) {
	if len(remoteRefs) == 0 || branchName == "" || branchName == "HEAD" {
		return nil, nil, nil, nil
	}
	exactMatched = map[string]string{}
	for _, rn := range configuredRemotes {
		if rn == "" {
			continue
		}
		fullRef := "refs/remotes/" + rn + "/" + branchName
		if oid, exists := remoteRefs[fullRef]; exists && isValidLowerGitHexOID(oid) {
			exactMatched[fullRef] = oid
		}
	}
	ambiguousMatched = map[string]string{}
	suffix := "/" + branchName
	for fullRef, oid := range remoteRefs {
		if _, alreadyExact := exactMatched[fullRef]; alreadyExact {
			continue
		}
		if !strings.HasPrefix(fullRef, "refs/remotes/") || !isValidLowerGitHexOID(oid) {
			continue
		}
		rest := strings.TrimPrefix(fullRef, "refs/remotes/")
		if len(rest) > len(suffix) && strings.HasSuffix(rest, suffix) {
			ambiguousMatched[fullRef] = oid
		}
	}
	if len(exactMatched) > 0 {
		exactNames = make([]string, 0, len(exactMatched))
		for k := range exactMatched {
			exactNames = append(exactNames, k)
		}
		sort.Strings(exactNames)
	}
	if len(ambiguousMatched) > 0 {
		ambiguousNames = make([]string, 0, len(ambiguousMatched))
		for k := range ambiguousMatched {
			ambiguousNames = append(ambiguousNames, k)
		}
		sort.Strings(ambiguousNames)
	}
	return exactMatched, exactNames, ambiguousMatched, ambiguousNames
}

// lookupRepoBranchOID checks whether branchName exists as a local branch or an
// exact configured remote-tracking branch in repo and returns its OID if found
// (zero network). Ambiguous suffix matches never supply an OID.
func lookupRepoBranchOID(ctx context.Context, repo, branchName string, o Options, seconds float64) (oid string, found bool) {
	if repo == "" || branchName == "" || branchName == "HEAD" {
		return "", false
	}
	if seconds <= 0 {
		seconds = float64(DefaultMaxSeconds)
	}
	cl := newClassifier(ctx, o.fs, o.now, o.now(), seconds, *o.UID, o.git)
	defer cl.Close()
	configuredRemotes, cfgOK := collectConfiguredRemotes(cl, repo)
	if !cfgOK {
		return "", false
	}
	heads, remoteRefs, _, _, _, ok := collectRepoRefs(cl, repo, configuredRemotes)
	if !ok {
		return "", false
	}
	if h, exists := heads[branchName]; exists && isValidLowerGitHexOID(h) {
		return h, true
	}
	exactMatched, exactNames, _, _ := classifyRemoteRefs(remoteRefs, configuredRemotes, branchName)
	if len(exactNames) > 0 {
		if h, exists := exactMatched["refs/remotes/origin/"+branchName]; exists {
			return h, true
		}
		return exactMatched[exactNames[0]], true
	}
	return "", false
}

// hasLocalOrRemoteBranch reports whether slug matches an actual local branch or
// an exact configured remote-tracking Git branch (including remotes containing
// "/") in repo (cached per repo on the scanner classifier). Ambiguous suffix
// matches never match or supply an OID.
func (g *classifier) hasLocalOrRemoteBranch(repo, slug string) (bool, string) {
	if repo == "" || slug == "" || slug == "HEAD" {
		return false, ""
	}
	if g.branchRefs == nil {
		g.branchRefs = map[string]repoBranchRefs{}
	}
	entry, cached := g.branchRefs[repo]
	if !cached {
		configuredRemotes, cfgOK := collectConfiguredRemotes(g, repo)
		if !cfgOK {
			entry = repoBranchRefs{ok: false}
		} else {
			heads, remotes, _, _, _, ok := collectRepoRefs(g, repo, configuredRemotes)
			entry = repoBranchRefs{ok: ok, heads: heads, remotes: remotes, configuredRemotes: configuredRemotes}
		}
		g.branchRefs[repo] = entry
	}
	if !entry.ok {
		return false, ""
	}
	if oid, ok := entry.heads[slug]; ok && isValidLowerGitHexOID(oid) {
		return true, oid
	}
	exactMatched, exactNames, _, _ := classifyRemoteRefs(entry.remotes, entry.configuredRemotes, slug)
	if len(exactNames) > 0 {
		if oid, ok := exactMatched["refs/remotes/origin/"+slug]; ok {
			return true, oid
		}
		return true, exactMatched[exactNames[0]]
	}
	return false, ""
}

func (c *branchExpiryChecker) inspectRepo(repo string) repoBranchSnapshot {
	if snap, ok := c.repos[repo]; ok {
		return snap
	}
	snap := repoBranchSnapshot{
		heads:      map[string]string{},
		remoteRefs: map[string]string{},
	}
	if err := c.cl.ensureRepoVerified(repo); err != nil {
		snap.errReason = "Repository metadata unavailable"
		c.repos[repo] = snap
		return snap
	}
	// Verify HEAD is readable and not detached. Fail closed on unreadable or
	// detached HEAD or any stderr warning so uncertainty never triggers purge_ready.
	headOIDRes, err := c.cl.command(repo, []string{"rev-parse", "--verify", "--quiet", "HEAD"}, nil)
	if err != nil || headOIDRes.code != 0 || len(bytes.TrimSpace(headOIDRes.stderr)) > 0 || !isValidLowerGitHexOID(strings.TrimSpace(string(headOIDRes.output))) {
		snap.errReason = "Repository HEAD is unreadable or unborn"
		c.repos[repo] = snap
		return snap
	}
	headSymRes, err := c.cl.command(repo, []string{"symbolic-ref", "--quiet", "HEAD"}, nil)
	if err != nil || headSymRes.code != 0 || len(bytes.TrimSpace(headSymRes.stderr)) > 0 || !strings.HasPrefix(stripGitLineEnding(headSymRes.output), "refs/heads/") {
		snap.errReason = "Repository HEAD is detached"
		c.repos[repo] = snap
		return snap
	}

	configuredRemotes, cfgOK := collectConfiguredRemotes(c.cl, repo)
	if !cfgOK {
		snap.errReason = "Configured Git remotes unavailable"
		c.repos[repo] = snap
		return snap
	}
	snap.configuredRemotes = configuredRemotes

	heads, remoteRefs, remoteOrigin, remotePrefixes, originHeadPresent, ok := collectRepoRefs(c.cl, repo, configuredRemotes)
	if !ok {
		snap.errReason = "Local Git refs unavailable"
		c.repos[repo] = snap
		return snap
	}
	snap.heads = heads
	snap.remoteRefs = remoteRefs

	// Enumerate ALL candidate remote prefixes strictly for dangling-ref absence
	// probing (configured `git remote` including names with `/`, prefixes seen
	// in `for-each-ref refs/remotes`, recursive loose subdirectories and files
	// under `<common-dir>/refs/remotes`, and "origin"). These probe prefixes are
	// NEVER mixed into snap.configuredRemotes so loose subdirectories like
	// refs/remotes/origin/release/ can never masquerade as configured remotes.
	seenProbeRemotes := map[string]bool{"origin": true}
	snap.probeRemoteNames = []string{"origin"}
	addProbeRemoteName := func(rn string) {
		if rn == "" || seenProbeRemotes[rn] {
			return
		}
		if _, perr := parseGitHead([]byte("ref: refs/remotes/" + rn + "/HEAD\n")); perr != nil {
			return
		}
		seenProbeRemotes[rn] = true
		snap.probeRemoteNames = append(snap.probeRemoteNames, rn)
	}
	for _, rn := range configuredRemotes {
		addProbeRemoteName(rn)
	}
	for _, rn := range remotePrefixes {
		addProbeRemoteName(rn)
	}
	commonRes, commonErr := c.cl.command(repo, []string{"rev-parse", "--path-format=absolute", "--git-common-dir"}, nil)
	if commonErr != nil || commonRes.code != 0 || len(bytes.TrimSpace(commonRes.stderr)) > 0 {
		snap.errReason = "Repository common Git directory unavailable"
		c.repos[repo] = snap
		return snap
	}
	commonDir := stripGitLineEnding(commonRes.output)
	if commonDir == "" || !filepath.IsAbs(commonDir) {
		snap.errReason = "Repository common Git directory path is invalid"
		c.repos[repo] = snap
		return snap
	}
	if werr := collectOwnedLooseRemoteRefs(c.ctx, commonDir, c.cl.uid, addProbeRemoteName, &snap.looseRemoteRefs); werr != nil {
		snap.errReason = "Loose remote refs directory unreadable or untrusted"
		c.repos[repo] = snap
		return snap
	}

	// Resolve ONE authoritative default branch ref:
	// 1. If refs/remotes/origin/HEAD exists as a symbolic ref, use ONLY its
	//    resolved refs/remotes/origin/* tracking ref (failing closed if invalid).
	// 2. If refs/remotes/origin/HEAD exists as a direct (non-symbolic) ref OR any
	//    lookup command errors or emits stderr warnings, fail closed to unknown
	//    (NEVER fall back to local main/master).
	// 3. Only when refs/remotes/origin/HEAD is verified absent with zero errors,
	//    fall back to unambiguous local refs/heads/main OR refs/heads/master.
	sym, symErr := c.cl.command(repo, []string{"symbolic-ref", "--quiet", "refs/remotes/origin/HEAD"}, nil)
	if symErr != nil || len(bytes.TrimSpace(sym.stderr)) > 0 {
		snap.errReason = "Remote origin/HEAD lookup failed"
		c.repos[repo] = snap
		return snap
	}
	switch sym.code {
	case 0:
		target := stripGitLineEnding(sym.output)
		if !strings.HasPrefix(target, "refs/remotes/origin/") || remoteOrigin[target] == "" {
			snap.errReason = "Remote origin/HEAD does not resolve to a valid local tracking ref"
			c.repos[repo] = snap
			return snap
		}
		snap.defaultRef = target
		snap.defaultShort = strings.TrimPrefix(target, "refs/remotes/origin/")
	case 1:
		// symbolic-ref exited 1: either refs/remotes/origin/HEAD is genuinely absent
		// or it is a direct (non-symbolic) ref. Verify absence explicitly before
		// ever falling back to local main/master.
		if originHeadPresent {
			snap.errReason = "Remote origin/HEAD is a direct ref rather than a symbolic ref"
			c.repos[repo] = snap
			return snap
		}
		rev, revErr := c.cl.command(repo, []string{"rev-parse", "--verify", "--quiet", "refs/remotes/origin/HEAD"}, nil)
		if revErr != nil || len(bytes.TrimSpace(rev.stderr)) > 0 {
			snap.errReason = "Remote origin/HEAD verification failed"
			c.repos[repo] = snap
			return snap
		}
		if rev.code == 0 {
			snap.errReason = "Remote origin/HEAD is a direct ref rather than a symbolic ref"
			c.repos[repo] = snap
			return snap
		}
		if rev.code != 1 {
			snap.errReason = "Remote origin/HEAD verification returned an unexpected error"
			c.repos[repo] = snap
			return snap
		}
		hasMain := snap.heads["main"] != ""
		hasMaster := snap.heads["master"] != ""
		if hasMain && hasMaster {
			snap.errReason = "Default branch is ambiguous (both main and master exist without origin/HEAD)"
			c.repos[repo] = snap
			return snap
		}
		if hasMain {
			snap.defaultRef = "refs/heads/main"
			snap.defaultShort = "main"
		} else if hasMaster {
			snap.defaultRef = "refs/heads/master"
			snap.defaultShort = "master"
		}
	default:
		snap.errReason = "Remote origin/HEAD lookup returned an unexpected error"
		c.repos[repo] = snap
		return snap
	}
	if snap.defaultRef == "" {
		snap.errReason = "Default branch could not be determined locally"
		c.repos[repo] = snap
		return snap
	}
	snap.verified = true
	c.repos[repo] = snap
	return snap
}

func (c *branchExpiryChecker) isLocalCommit(repo, oid string) bool {
	if !isValidLowerGitHexOID(oid) {
		return false
	}
	res, err := c.cl.command(repo, []string{"cat-file", "-t", oid}, nil)
	return err == nil && res.code == 0 && strings.TrimSpace(string(res.output)) == "commit"
}

func (c *branchExpiryChecker) isAncestor(repo, commitOID, targetRef string) (merged bool, ok bool) {
	if !isValidLowerGitHexOID(commitOID) {
		return false, false
	}
	res, err := c.cl.command(repo, []string{"merge-base", "--is-ancestor", commitOID, targetRef}, nil)
	if err != nil {
		return false, false
	}
	switch res.code {
	case 0:
		return true, true
	case 1:
		return false, true
	default:
		return false, false
	}
}

func (c *branchExpiryChecker) isMergedIntoDefault(repo, oid string, snap repoBranchSnapshot) (merged bool, ok bool) {
	if !c.isLocalCommit(repo, oid) {
		return false, false
	}
	return c.isAncestor(repo, oid, snap.defaultRef)
}

func (c *branchExpiryChecker) checkBranch(repo, branchName, headOID string) (status, reason string) {
	if repo == "" || branchName == "" || branchName == "HEAD" {
		return "unknown", "Linked branch metadata is incomplete"
	}
	snap := c.inspectRepo(repo)
	if !snap.verified {
		if snap.errReason != "" {
			return "unknown", snap.errReason
		}
		return "unknown", "Repository metadata unavailable"
	}
	if branchName == snap.defaultShort {
		return "open", fmt.Sprintf("Linked branch %s is the default branch", branchName)
	}

	// 1. Local branch exists -> evaluate its tip directly.
	if branchOID, existsLocally := snap.heads[branchName]; existsLocally {
		merged, ok := c.isMergedIntoDefault(repo, branchOID, snap)
		if !ok {
			return "unknown", fmt.Sprintf("Could not determine merge status for branch %s", branchName)
		}
		if merged {
			return "merged-or-gone", fmt.Sprintf("Linked branch %s merged or deleted", branchName)
		}
		return "open", fmt.Sprintf("Linked branch %s is still open", branchName)
	}

	// Shared dangling-ref absence prober: verifies refs/heads/<branch> and every
	// unresolved remote ref (configured remotes including names with "/" plus
	// discovered loose remote refs ending with "/<branch>") do not exist even as
	// dangling symbolic refs (which for-each-ref omits with exit 0 and empty stderr).
	checkRefAbsent := func(fullRef string) (absent bool, reason string) {
		sym, symErr := c.cl.command(repo, []string{"symbolic-ref", "--quiet", fullRef}, nil)
		if symErr != nil || len(bytes.TrimSpace(sym.stderr)) > 0 {
			return false, fmt.Sprintf("Could not verify absence of ref %s", fullRef)
		}
		if sym.code == 0 {
			return false, fmt.Sprintf("Linked branch %s is a dangling symbolic ref (%s)", branchName, fullRef)
		}
		if sym.code != 1 {
			return false, fmt.Sprintf("Could not verify absence of ref %s", fullRef)
		}
		sr, srErr := c.cl.command(repo, []string{"show-ref", "--verify", "--quiet", fullRef}, nil)
		if srErr != nil || len(bytes.TrimSpace(sr.stderr)) > 0 {
			return false, fmt.Sprintf("Could not verify absence of ref %s", fullRef)
		}
		if sr.code == 0 {
			return false, fmt.Sprintf("Linked branch ref %s still exists", fullRef)
		}
		if sr.code != 1 {
			return false, fmt.Sprintf("Could not verify absence of ref %s", fullRef)
		}
		return true, ""
	}
	checkedRefs := map[string]bool{}
	probeAbsent := func(fullRef string) (bool, string) {
		if checkedRefs[fullRef] {
			return true, ""
		}
		checkedRefs[fullRef] = true
		return checkRefAbsent(fullRef)
	}
	branchSuffix := "/" + branchName
	probeUnresolvedRefs := func(resolvedRefs map[string]bool) (bool, string) {
		headRef := "refs/heads/" + branchName
		if !resolvedRefs[headRef] {
			if okAbsent, why := probeAbsent(headRef); !okAbsent {
				return false, why
			}
		}
		for _, remoteName := range snap.probeRemoteNames {
			fullRef := "refs/remotes/" + remoteName + "/" + branchName
			if resolvedRefs[fullRef] {
				continue
			}
			if okAbsent, why := probeAbsent(fullRef); !okAbsent {
				return false, why
			}
		}
		for _, looseRel := range snap.looseRemoteRefs {
			if len(looseRel) > len(branchSuffix) && strings.HasSuffix(looseRel, branchSuffix) {
				fullRef := "refs/remotes/" + looseRel
				if resolvedRefs[fullRef] {
					continue
				}
				if okAbsent, why := probeAbsent(fullRef); !okAbsent {
					return false, why
				}
			}
		}
		return true, ""
	}

	// 2. Local branch absent: classify remote-tracking refs into exact configured
	// remote matches (exactRemoteRefs) and conservative suffix matches
	// (ambiguousSuffixRefs). Only exactRemoteRefs (or a verified recorded head_oid)
	// may prove a merge; ambiguousSuffixRefs may only block expiry when unmerged
	// or unverifiable.
	exactRemoteRefs, exactNames, ambiguousSuffixRefs, ambiguousNames := classifyRemoteRefs(snap.remoteRefs, snap.configuredRemotes, branchName)
	resolvedSet := make(map[string]bool, len(exactNames)+len(ambiguousNames))
	for _, refName := range exactNames {
		resolvedSet[refName] = true
	}
	for _, refName := range ambiguousNames {
		resolvedSet[refName] = true
	}

	if len(exactNames) > 0 {
		allMerged := true
		for _, refName := range exactNames {
			rOID := exactRemoteRefs[refName]
			merged, ok := c.isMergedIntoDefault(repo, rOID, snap)
			if !ok {
				return "unknown", fmt.Sprintf("Could not determine merge status for remote branch %s", branchName)
			}
			if !merged {
				allMerged = false
			}
		}
		if !allMerged {
			return "open", fmt.Sprintf("Linked branch %s still exists on remote", branchName)
		}
	}

	// Conservative block: if any ambiguous suffix-matched remote ref is NOT
	// verified as an ancestor of defaultRef, block expiry as unknown (even if
	// exact remotes or recorded head_oid are merged).
	for _, refName := range ambiguousNames {
		rOID := ambiguousSuffixRefs[refName]
		merged, ok := c.isMergedIntoDefault(repo, rOID, snap)
		if !ok || !merged {
			return "unknown", fmt.Sprintf("Unmerged or unverifiable remote ref %s blocks expiry for branch %s", refName, branchName)
		}
	}

	if len(exactNames) > 0 {
		// Before returning merged-or-gone on the exact remote-only path, probe
		// refs/heads/<branch> and every remaining unresolved remote/loose ref so
		// a merged origin/<branch> beside a dangling team/upstream/<branch> fails
		// closed to unknown.
		if okAbsent, why := probeUnresolvedRefs(resolvedSet); !okAbsent {
			return "unknown", why
		}
		return "merged-or-gone", fmt.Sprintf("Linked branch %s merged or deleted", branchName)
	}

	// 3. Neither local nor exact configured remote ref appeared in for-each-ref
	// (any merged ambiguousSuffixRefs do NOT prove a merge or bypass head_oid).
	// Before relying on recorded head_oid, explicitly verify refs/heads/<branch>
	// and all unresolved remote refs do not exist even as dangling symbolic refs.
	if okAbsent, why := probeUnresolvedRefs(resolvedSet); !okAbsent {
		return "unknown", why
	}

	// Only mark merged-or-gone when a valid recorded head_oid exists locally as a
	// commit AND is verified as an ancestor of the authoritative default branch.
	if !isValidLowerGitHexOID(headOID) {
		return "unknown", fmt.Sprintf("Linked branch %s not found and no verified commit OID is recorded", branchName)
	}
	merged, ok := c.isMergedIntoDefault(repo, headOID, snap)
	if !ok {
		return "unknown", fmt.Sprintf("Linked branch %s not found and commit merge could not be verified locally", branchName)
	}
	if merged {
		return "merged-or-gone", fmt.Sprintf("Linked branch %s merged or deleted", branchName)
	}
	return "unknown", fmt.Sprintf("Linked branch %s is missing locally and recorded commit is not merged into %s", branchName, snap.defaultShort)
}

func bundleRecordedBranch(b object) (decRepo, branchName, headOID string, hasDecisionBranch, isTask bool) {
	if d := obj(b["decision"]); d != nil && !flag(d["stale"]) && text(d["digest"]) == text(b["metadata_digest"]) {
		if choice, ok := normalizeChoice(text(d["choice"])); ok && choice == "task" {
			isTask = true
			if br := obj(d["branch"]); br != nil {
				hasDecisionBranch = true
				decRepo = text(br["repo"])
				branchName = text(br["branch_name"])
				headOID = text(br["head_oid"])
			}
		}
	}
	if prov := obj(b["provenance"]); prov != nil {
		if text(prov["declared_lifespan"]) == "task" {
			isTask = true
		}
		if branchName == "" && text(prov["branch"]) != "" {
			branchName = text(prov["branch"])
			if headOID == "" {
				headOID = text(prov["head_oid"])
			}
		} else if headOID == "" && text(prov["branch"]) == branchName && text(prov["head_oid"]) != "" {
			headOID = text(prov["head_oid"])
		}
	}
	return decRepo, branchName, headOID, hasDecisionBranch, isTask
}

// evaluateTaskBranchExpiry inspects local Git metadata for task bundles that
// record a branch (from decision.branch or provenance.branch), updates
// branch_status and branch_status_reason, and recomputes lifecycle_state.
// When scopeProject is non-empty, bundles outside scopeProject keep their
// prior branch_status untouched.
func evaluateTaskBranchExpiry(ctx context.Context, inventory object, o Options, seconds float64, now time.Time, scopeProject string) {
	if inventory == nil {
		return
	}
	bundles := arr(inventory["bundles"])
	if len(bundles) == 0 {
		return
	}
	var checker *branchExpiryChecker
	defer func() {
		if checker != nil {
			checker.Close()
		}
	}()
	for _, v := range bundles {
		if ctx.Err() != nil {
			return
		}
		b := obj(v)
		if b == nil {
			continue
		}
		bundleProjDecoded := text(b["project"])
		bundleProjRaw, _ := fsEncode(bundleProjDecoded)
		if scopeProject != "" && !sameRepoProject(bundleProjRaw, scopeProject) {
			continue
		}
		decRepoDecoded, branchName, headOID, hasDecisionBranch, isTask := bundleRecordedBranch(b)
		if !isTask || branchName == "" {
			delete(b, "branch_status")
			delete(b, "branch_status_reason")
			b["lifecycle_state"] = computeLifecycleState(b, now)
			continue
		}
		// Bundle must belong to an enclosing Git repository, and any recorded
		// decision.branch.repo must match the bundle's canonical project repo.
		if bundleProjRaw == "" {
			b["branch_status"] = "unknown"
			b["branch_status_reason"] = "Bundle is not inside a Git repository"
			b["lifecycle_state"] = computeLifecycleState(b, now)
			continue
		}
		if hasDecisionBranch {
			decRepoRaw, err := fsEncode(decRepoDecoded)
			if err != nil || decRepoRaw == "" || !sameRepoProject(decRepoRaw, bundleProjRaw) {
				b["branch_status"] = "unknown"
				b["branch_status_reason"] = "Recorded branch repository does not match bundle project"
				b["lifecycle_state"] = computeLifecycleState(b, now)
				continue
			}
		}
		if checker == nil {
			checker = newBranchExpiryChecker(ctx, o, seconds)
		}
		status, reason := checker.checkBranch(bundleProjRaw, branchName, headOID)
		b["branch_status"] = status
		if reason != "" {
			b["branch_status_reason"] = reason
		} else {
			delete(b, "branch_status_reason")
		}
		b["lifecycle_state"] = computeLifecycleState(b, now)
	}
}
