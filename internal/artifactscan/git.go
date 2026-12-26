package artifactscan

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/jochenrieger/aid/internal/toolavailability"
)

func sanitizeGitEnv(environ []string, ceilingDir string) []string {
	out := make([]string, 0, len(environ)+7)
	preserveNoSystem := false
	preserveNullGlobal := false
	for _, entry := range environ {
		key, val, _ := strings.Cut(entry, "=")
		upper := strings.ToUpper(key)
		if strings.HasPrefix(upper, "GIT_") {
			if upper == "GIT_CONFIG_NOSYSTEM" && val == "1" {
				preserveNoSystem = true
			}
			if upper == "GIT_CONFIG_GLOBAL" && val == "/dev/null" {
				preserveNullGlobal = true
			}
			continue
		}
		out = append(out, entry)
	}
	out = append(out,
		"GIT_OPTIONAL_LOCKS=0",
		"GIT_NO_LAZY_FETCH=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ALLOW_PROTOCOL=",
	)
	if preserveNoSystem {
		out = append(out, "GIT_CONFIG_NOSYSTEM=1")
	}
	if preserveNullGlobal {
		out = append(out, "GIT_CONFIG_GLOBAL=/dev/null")
	}
	if ceilingDir != "" {
		out = append(out, "GIT_CEILING_DIRECTORIES="+ceilingDir)
	}
	return out
}

type gitResult struct {
	output []byte
	stderr []byte
	code   int
}
type gitCommand func(context.Context, string, []string, []byte) (gitResult, error)

const gitStderrLimit = 4096

type boundedStderr struct {
	buf bytes.Buffer
}

func (b *boundedStderr) Write(data []byte) (int, error) {
	if rem := gitStderrLimit - b.buf.Len(); rem > 0 {
		if len(data) > rem {
			b.buf.Write(data[:rem])
		} else {
			b.buf.Write(data)
		}
	}
	return len(data), nil
}

func systemGit(ctx context.Context, repository string, args []string, input []byte) (gitResult, error) {
	return systemGitAtDir(ctx, nil, repository, args, input)
}

func systemGitAtDir(ctx context.Context, repoDir *os.File, repository string, args []string, input []byte) (gitResult, error) {
	executable, e := exec.LookPath("git")
	if e != nil {
		return gitResult{}, e
	}
	if runtime.GOOS == "darwin" && !toolavailability.System().Available(executable, os.Getenv("DEVELOPER_DIR")) {
		return gitResult{}, fmt.Errorf("Git is unavailable without a verified developer toolchain")
	}
	ceiling := filepath.Dir(filepath.Clean(repository))
	if ceiling == filepath.Clean(repository) {
		ceiling = ""
	}
	env := sanitizeGitEnv(os.Environ(), ceiling)
	return spawnGitInDir(ctx, repoDir, executable, repository, args, env, input)
}

func spawnGitByPath(ctx context.Context, executable, repository string, args, env []string, input []byte) (gitResult, error) {
	cmd := exec.CommandContext(ctx, executable, append([]string{"-c", "core.fsmonitor=false", "-c", "protocol.allow=never", "-C", repository}, args...)...)
	cmd.Env = env
	cmd.Stdin = bytes.NewReader(input)
	var output gitOutput
	var stderr boundedStderr
	cmd.Stdout = &output
	cmd.Stderr = &stderr
	configureGitProcess(cmd)
	e := cmd.Run()
	if ctx.Err() != nil {
		return gitResult{}, ctx.Err()
	}
	if output.overflow {
		return gitResult{}, errGitOutputLimit
	}
	if x, ok := e.(*exec.ExitError); ok {
		return gitResult{output: output.buffer.Bytes(), stderr: stderr.buf.Bytes(), code: x.ExitCode()}, nil
	}
	if e != nil {
		return gitResult{}, e
	}
	return gitResult{output: output.buffer.Bytes(), stderr: stderr.buf.Bytes(), code: 0}, nil
}

const gitOutputLimit = 16 << 20
const repoGitBudget = 10.0
const maxOpenRepoWalkers = 16

var errGitOutputLimit = errors.New("Git stdout size limit exceeded")

type gitOutput struct {
	buffer   bytes.Buffer
	overflow bool
}

func (b *gitOutput) Write(data []byte) (int, error) {
	if len(data) > gitOutputLimit-b.buffer.Len() {
		b.overflow = true
		return 0, errGitOutputLimit
	}
	return b.buffer.Write(data)
}

type devInoKey struct {
	dev uint64
	ino uint64
}

const maxTrackedAliasStatCap = 2048

func hasNonASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return true
		}
	}
	return false
}

type gitState struct {
	state           string
	reasons, errors []string
}
type gitRepo struct {
	tracked            map[string]bool
	trackedFold        map[string][]string
	nonASCII           []string
	nonASCIIReady      bool
	nonASCIIInodes     map[devInoKey]bool
	nonASCIIStatFailed bool
	byDepth            map[int][]string
	aliasStats         int
	aliasStatCapped    bool
	worktree           bool
}
type repoBranchRefs struct {
	ok                bool
	heads             map[string]string
	remotes           map[string]string
	configuredRemotes []string
}
type classifier struct {
	ctx            context.Context
	fs             candidateFS
	now            func() time.Time
	begin          time.Time
	seconds        float64
	uid            uint32
	run            gitCommand
	nearestCache   map[string]string
	states         map[string]gitState
	repos          map[string]*gitRepo
	branchRefs     map[string]repoBranchRefs
	repoSpent      map[string]float64
	verifiedRepos  map[string]bool
	repoWalkers    map[string]anchoredWalker
	repoWalkerList []string
	repoPinned     map[string]int
	pausedRepos    int     // closed walkers of roots waiting for their turn
	until          float64 // seconds into the scan at which the time of the current root ends
	repoIdentities map[string]os.FileInfo
}

func newClassifier(ctx context.Context, f candidateFS, now func() time.Time, begin time.Time, seconds float64, uid uint32, run gitCommand) *classifier {
	return &classifier{
		ctx:            ctx,
		fs:             f,
		now:            now,
		begin:          begin,
		seconds:        seconds,
		until:          seconds,
		uid:            uid,
		run:            run,
		nearestCache:   map[string]string{},
		states:         map[string]gitState{},
		repos:          map[string]*gitRepo{},
		repoSpent:      map[string]float64{},
		verifiedRepos:  map[string]bool{},
		repoWalkers:    map[string]anchoredWalker{},
		repoPinned:     map[string]int{},
		repoIdentities: map[string]os.FileInfo{},
	}
}

func (g *classifier) Close() {
	for repo, w := range g.repoWalkers {
		_ = w.Close()
		delete(g.repoWalkers, repo)
	}
	g.repoWalkerList = nil
	g.repoPinned = map[string]int{}
}

func (g *classifier) touchRepoLRU(repo string) {
	for i, name := range g.repoWalkerList {
		if name == repo {
			g.repoWalkerList = append(g.repoWalkerList[:i], g.repoWalkerList[i+1:]...)
			break
		}
	}
	g.repoWalkerList = append(g.repoWalkerList, repo)
}

func (g *classifier) evictUnpinnedLRU() {
	for len(g.repoWalkers) >= maxOpenRepoWalkers+g.pausedRepos {
		evicted := false
		for i, name := range g.repoWalkerList {
			if g.repoPinned[name] > 0 {
				continue
			}
			g.repoWalkerList = append(g.repoWalkerList[:i], g.repoWalkerList[i+1:]...)
			if old, ok := g.repoWalkers[name]; ok {
				_ = old.Close()
				delete(g.repoWalkers, name)
			}
			evicted = true
			break
		}
		if !evicted {
			return
		}
	}
}

func (g *classifier) pinRepo(repo string) {
	g.repoPinned[repo]++
}

func (g *classifier) unpinRepo(repo string) {
	if g.repoPinned[repo] > 1 {
		g.repoPinned[repo]--
		g.repoWalkers[repo].Pause() // only a waiting root still needs it
		return
	}
	delete(g.repoPinned, repo)
	g.evictUnpinnedLRU()
}

// repoWalker binds discovery, folder traversal, marker verification, toplevel
// verification and every Git subprocess for a repository to a single verified
// directory inode. Idle child dirfds are evicted after untracked traversal,
// LRU eviction frees descriptors BEFORE opening a new walker, and any reopened
// walker must match the originally observed (dev, ino) identity.
func (g *classifier) repoWalker(repo string) (anchoredWalker, error) {
	if w, ok := g.repoWalkers[repo]; ok {
		g.touchRepoLRU(repo)
		if err := w.Resume(); err != nil {
			return nil, err
		}
		return w, nil
	}
	g.evictUnpinnedLRU()
	if len(g.repoWalkers) >= maxOpenRepoWalkers+g.pausedRepos {
		return nil, fmt.Errorf("Maximum nested repository anchor depth (%d) exceeded at %s", maxOpenRepoWalkers, repo)
	}
	w, err := g.fs.OpenAnchor(g.ctx, repo)
	if err != nil {
		return nil, err
	}
	if err := w.VerifyGitMarker(g.ctx, repo, g.uid); err != nil {
		_ = w.Close()
		return nil, err
	}
	info := w.AnchorInfo()
	if prev, ok := g.repoIdentities[repo]; ok && prev != nil {
		if info == nil || !os.SameFile(prev, info) {
			_ = w.Close()
			return nil, fmt.Errorf("Repository identity changed during scan: %s", repo)
		}
	} else if info != nil {
		g.repoIdentities[repo] = info
	}
	g.repoWalkers[repo] = w
	g.touchRepoLRU(repo)
	return w, nil
}
func (g *classifier) nearest(p string) (string, error) {
	trail := []string{}
	var result string
	for {
		if e := g.ctx.Err(); e != nil {
			return "", e
		}
		if r, ok := g.nearestCache[p]; ok {
			result = r
			break
		}
		trail = append(trail, p)
		_, e := g.fs.Lstat(g.ctx, filepath.Join(p, ".git"))
		if e == nil {
			result = p
			break
		}
		if !os.IsNotExist(e) {
			return "", e
		}
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
		p = parent
	}
	for _, p := range trail {
		g.nearestCache[p] = result
	}
	return result, nil
}

// allot gives Git an equal part of the remaining scan time for one of the
// unfinished roots. Time a root does not use stays available to the others.
func (g *classifier) allot(roots int) {
	used := g.now().Sub(g.begin).Seconds()
	g.until = used + (g.seconds-used)/float64(roots)
}

func (g *classifier) command(repo string, args []string, input []byte) (gitResult, error) {
	w, e := g.repoWalker(repo)
	if e != nil {
		return gitResult{}, e
	}
	if e := w.VerifyGitMarker(g.ctx, repo, g.uid); e != nil {
		return gitResult{}, e
	}
	if e := g.ctx.Err(); e != nil {
		return gitResult{}, e
	}
	used := g.now().Sub(g.begin).Seconds()
	if used >= g.seconds {
		return gitResult{}, fmt.Errorf("Git classification skipped after scan deadline in %s", repo)
	}
	remaining := g.until - used
	if remaining <= 0 {
		return gitResult{}, fmt.Errorf("Git classification skipped in %s: its scan folder used its share of the scan time", repo)
	}
	repoRemaining := repoGitBudget - g.repoSpent[repo]
	if repoRemaining <= 0 {
		return gitResult{}, fmt.Errorf("Git per-repository time budget exceeded in %s", repo)
	}
	if remaining > repoRemaining {
		remaining = repoRemaining
	}
	ctx, cancel := context.WithTimeout(g.ctx, time.Duration(remaining*float64(time.Second)))
	defer cancel()
	callStart := g.now()
	var r gitResult
	if g.run != nil {
		r, e = g.run(ctx, repo, args, input)
	} else {
		r, e = systemGitAtDir(ctx, w.DirFile(), repo, args, input)
	}
	if elapsed := g.now().Sub(callStart).Seconds(); elapsed > 0 {
		g.repoSpent[repo] += elapsed
	}
	if e != nil {
		return r, fmt.Errorf("Git classification failed in %s: %w", repo, e)
	}
	return r, nil
}

func (g *classifier) ensureRepoVerified(repo string) error {
	if g.verifiedRepos[repo] {
		return nil
	}
	w, e := g.repoWalker(repo)
	if e != nil {
		return e
	}
	top, e := g.command(repo, []string{"rev-parse", "--show-toplevel"}, nil)
	if e != nil {
		return e
	}
	if top.code != 0 {
		return fmt.Errorf("Git could not verify repository root %s", repo)
	}
	topBytes := bytes.Trim(top.output, " \t\r\n\v\f")
	if len(topBytes) == 0 || topBytes[0] != '/' || bytes.IndexByte(topBytes, 0) >= 0 {
		return fmt.Errorf("Git could not verify repository root %s: malformed toplevel", repo)
	}
	topPath := filepath.Clean(string(topBytes))
	if e := w.VerifyGitToplevel(g.ctx, repo, topPath, g.uid); e != nil {
		return e
	}
	g.verifiedRepos[repo] = true
	return nil
}
func nulSet(b []byte) (map[string]bool, error) {
	m := map[string]bool{}
	if len(b) > 0 && b[len(b)-1] != 0 {
		return nil, fmt.Errorf("malformed Git NUL stream")
	}
	for _, p := range bytes.Split(b, []byte{0}) {
		if len(p) > 0 {
			if bytes.Contains(p, []byte("/../")) || bytes.HasPrefix(p, []byte("/")) {
				return nil, fmt.Errorf("malformed Git relative path")
			}
			m[string(p)] = true
		}
	}
	return m, nil
}
func nulPaths(b []byte) ([]string, error) {
	if len(b) > 0 && b[len(b)-1] != 0 {
		return nil, fmt.Errorf("malformed Git NUL stream")
	}
	seen := map[string]bool{}
	paths := []string{}
	for _, raw := range bytes.Split(b, []byte{0}) {
		if len(raw) == 0 {
			continue
		}
		if bytes.HasPrefix(raw, []byte("/")) {
			return nil, fmt.Errorf("malformed Git relative path")
		}
		if raw[len(raw)-1] == '/' {
			// Skip untracked nested repository directory entries.
			continue
		}
		s := string(raw)
		for _, seg := range bytes.Split(raw, []byte{'/'}) {
			if len(seg) == 0 || bytes.Equal(seg, []byte(".")) || bytes.Equal(seg, []byte("..")) {
				return nil, fmt.Errorf("malformed Git relative path")
			}
		}
		if !seen[s] {
			seen[s] = true
			paths = append(paths, s)
		}
	}
	sort.Slice(paths, func(i, j int) bool { return pyLess(fsDecode(paths[i]), fsDecode(paths[j])) })
	return paths, nil
}
func (g *classifier) untracked(repo string) ([]string, error) {
	if e := g.ensureRepoVerified(repo); e != nil {
		return nil, e
	}
	res, e := g.command(repo, []string{"ls-files", "--others", "--exclude-standard", "-z"}, nil)
	if e != nil {
		return nil, e
	}
	if res.code != 0 {
		return nil, fmt.Errorf("Git untracked discovery failed in %s", repo)
	}
	paths, e := nulPaths(res.output)
	if e != nil {
		return nil, fmt.Errorf("Git untracked discovery failed in %s: %w", repo, e)
	}
	return paths, nil
}
func (g *classifier) classify(members []any) (object, []string, []string, error) {
	groups := map[string][]string{}
	order := []string{}
	states := map[string]gitState{}
	for _, v := range members {
		if e := g.ctx.Err(); e != nil {
			return nil, nil, nil, e
		}
		m := obj(v)
		p, e := fsEncode(text(m["path"]))
		if e != nil {
			return nil, nil, nil, e
		}
		if state, ok := g.states[p]; ok {
			states[p] = state
			continue
		}
		repo, e := g.nearest(filepath.Dir(p))
		if e != nil {
			if g.ctx.Err() != nil {
				return nil, nil, nil, g.ctx.Err()
			}
			state := gitState{state: "unknown", errors: []string{fmt.Sprintf("Git classification failed for %s: %v", p, e)}}
			g.states[p] = state
			states[p] = state
			continue
		}
		if repo == "" {
			state := gitState{state: "not_repo"}
			g.states[p] = state
			states[p] = state
		} else {
			if _, ok := groups[repo]; !ok {
				order = append(order, repo)
			}
			groups[repo] = append(groups[repo], p)
		}
	}
	for _, repo := range order {
		paths := groups[repo]
		r, err := g.classifyRepo(repo, paths)
		if e := g.ctx.Err(); e != nil {
			return nil, nil, nil, e
		}
		for _, p := range paths {
			state := r[p]
			if err != nil {
				state = gitState{state: "unknown", errors: []string{err.Error()}}
			}
			g.states[p] = state
			states[p] = state
		}
	}
	counts := object{}
	for _, k := range gitKinds {
		counts[k] = num(0)
	}
	reasons, errors := []string{}, []string{}
	for _, v := range members {
		p, _ := fsEncode(text(obj(v)["path"]))
		s, ok := states[p]
		if !ok {
			continue
		}
		delete(states, p)
		counts[s.state] = num(intValue(counts[s.state]) + 1)
		reasons = append(reasons, s.reasons...)
		errors = append(errors, s.errors...)
	}
	if !zero(counts["tracked"]) {
		reasons = append(reasons, "contains tracked Git members")
	}
	return counts, uniqueStrings(reasons), uniqueStrings(errors), nil
}
func (g *classifier) classifyRepo(repo string, paths []string) (map[string]gitState, error) {
	if e := g.ensureRepoVerified(repo); e != nil {
		return nil, e
	}
	r, ok := g.repos[repo]
	if !ok {
		tracked, e := g.command(repo, []string{"ls-files", "--cached", "-z"}, nil)
		if e != nil {
			return nil, e
		}
		directory, e := g.command(repo, []string{"rev-parse", "--absolute-git-dir"}, nil)
		if e != nil {
			return nil, e
		}
		common, e := g.command(repo, []string{"rev-parse", "--path-format=absolute", "--git-common-dir"}, nil)
		if e != nil {
			return nil, e
		}
		if tracked.code != 0 || directory.code != 0 || common.code != 0 {
			return nil, fmt.Errorf("Git could not classify repository %s", repo)
		}
		set, e := nulSet(tracked.output)
		if e != nil {
			return nil, fmt.Errorf("Git could not classify repository %s: %w", repo, e)
		}
		a, b := bytes.Trim(directory.output, " \t\r\n\v\f"), bytes.Trim(common.output, " \t\r\n\v\f")
		if len(a) == 0 || len(b) == 0 || a[0] != '/' || b[0] != '/' || bytes.IndexByte(a, 0) >= 0 || bytes.IndexByte(b, 0) >= 0 {
			return nil, fmt.Errorf("Git could not classify repository %s: malformed directory metadata", repo)
		}
		trackedFold := make(map[string][]string, len(set))
		var nonASCII []string
		byDepth := map[int][]string{}
		for k := range set {
			lk := strings.ToLower(k)
			trackedFold[lk] = append(trackedFold[lk], k)
			if hasNonASCII(k) {
				nonASCII = append(nonASCII, k)
			}
			depth := strings.Count(k, "/")
			byDepth[depth] = append(byDepth[depth], k)
		}
		r = &gitRepo{
			tracked:     set,
			trackedFold: trackedFold,
			nonASCII:    nonASCII,
			byDepth:     byDepth,
			worktree:    !bytes.Equal(a, b),
		}
		g.repos[repo] = r
	}
	var input bytes.Buffer
	relative := map[string]string{}
	for _, p := range paths {
		if e := g.ctx.Err(); e != nil {
			return nil, e
		}
		rel, e := filepath.Rel(repo, p)
		if e != nil {
			return nil, e
		}
		relative[p] = rel
		input.WriteString(rel)
		input.WriteByte(0)
	}
	ignored, e := g.command(repo, []string{"check-ignore", "-z", "--stdin"}, input.Bytes())
	if e != nil {
		return nil, e
	}
	if ignored.code != 0 && ignored.code != 1 {
		return nil, fmt.Errorf("Git ignore classification failed in %s", repo)
	}
	ign, e := nulSet(ignored.output)
	if e != nil {
		return nil, fmt.Errorf("Git ignore classification failed in %s: %w", repo, e)
	}
	result := map[string]gitState{}
	for _, p := range paths {
		rel := relative[p]
		state := gitState{state: "untracked"}
		if r.tracked[rel] {
			state.state = "tracked"
		} else if g.matchesTrackedAlias(repo, r, p, rel) {
			state.state = "tracked"
		} else if ign[rel] {
			state.state = "ignored"
		}
		if r.worktree {
			state.reasons = []string{"Git linked worktree"}
		}
		result[p] = state
	}
	return result, nil
}

func (g *classifier) aliasBudgetExceeded(r *gitRepo) bool {
	if g.ctx.Err() != nil {
		return true
	}
	if g.now != nil && g.seconds > 0 && g.now().Sub(g.begin).Seconds() >= g.seconds {
		return true
	}
	if r != nil && (r.aliasStatCapped || r.aliasStats >= maxTrackedAliasStatCap) {
		return true
	}
	return false
}

// matchesTrackedAlias detects filesystem filename aliases of Git-tracked index
// entries on case-insensitive or Unicode-normalizing volumes (e.g. macOS APFS
// case-only renames README.md -> README.MD and NFC/NFD aliases café.png vs café.png).
// Respects g.ctx, the scan deadline, and a shared per-repo stat cap, failing
// closed to tracked if any budget is exceeded.
func (g *classifier) matchesTrackedAlias(repo string, r *gitRepo, p, rel string) bool {
	matches := r.trackedFold[strings.ToLower(rel)]
	relNonASCII := hasNonASCII(rel)
	if len(matches) == 0 && !relNonASCII && len(r.nonASCII) == 0 {
		return false
	}
	if g.aliasBudgetExceeded(r) {
		r.aliasStatCapped = true
		return true
	}
	r.aliasStats++
	pMeta, pErr := g.fs.Lstat(g.ctx, p)
	if pErr != nil {
		return runtime.GOOS == "darwin"
	}
	if pMeta.Ino == 0 {
		return false
	}
	pKey := devInoKey{dev: pMeta.Dev, ino: pMeta.Ino}

	// 1. Check ASCII case-folded matches by (Dev, Ino).
	for _, idxRel := range matches {
		if g.aliasBudgetExceeded(r) {
			r.aliasStatCapped = true
			return true
		}
		r.aliasStats++
		iMeta, iErr := g.fs.Lstat(g.ctx, filepath.Join(repo, idxRel))
		if iErr == nil && iMeta.Ino != 0 && pMeta.Dev == iMeta.Dev && pMeta.Ino == iMeta.Ino {
			return true
		}
		if iErr != nil && !os.IsNotExist(iErr) && runtime.GOOS == "darwin" {
			return true
		}
	}

	// 2. Check tracked paths containing non-ASCII bytes (covers NFC/NFD normalization
	//    and Unicode case folding on APFS/HFS+) using a lazy per-repo inode cache.
	if len(r.nonASCII) > 0 {
		if !r.nonASCIIReady {
			r.nonASCIIReady = true
			r.nonASCIIInodes = make(map[devInoKey]bool, len(r.nonASCII))
			for _, idxRel := range r.nonASCII {
				if g.aliasBudgetExceeded(r) {
					r.nonASCIIStatFailed = true
					r.aliasStatCapped = true
					return true
				}
				r.aliasStats++
				iMeta, iErr := g.fs.Lstat(g.ctx, filepath.Join(repo, idxRel))
				if iErr == nil && iMeta.Ino != 0 {
					r.nonASCIIInodes[devInoKey{dev: iMeta.Dev, ino: iMeta.Ino}] = true
				} else if iErr != nil && !os.IsNotExist(iErr) {
					r.nonASCIIStatFailed = true
				}
			}
		}
		if r.nonASCIIInodes[pKey] {
			return true
		}
		if r.aliasStatCapped || (r.nonASCIIStatFailed && runtime.GOOS == "darwin") {
			return true
		}
	}

	// 3. When the candidate path itself contains non-ASCII bytes, also check
	//    tracked paths at matching depth (sharing the per-repo stat cap and
	//    scan deadline) in case a non-ASCII target aliases an ASCII tracked path.
	if relNonASCII {
		depth := strings.Count(rel, "/")
		sameDepth := r.byDepth[depth]
		for _, idxRel := range sameDepth {
			if g.aliasBudgetExceeded(r) {
				r.aliasStatCapped = true
				return true
			}
			r.aliasStats++
			iMeta, iErr := g.fs.Lstat(g.ctx, filepath.Join(repo, idxRel))
			if iErr == nil && iMeta.Ino != 0 && pMeta.Dev == iMeta.Dev && pMeta.Ino == iMeta.Ino {
				return true
			}
			if iErr != nil && !os.IsNotExist(iErr) && runtime.GOOS == "darwin" {
				return true
			}
		}
	}
	return false
}
func uniqueStrings(s []string) []string {
	m := map[string]bool{}
	for _, v := range s {
		m[v] = true
	}
	r := make([]string, 0, len(m))
	for v := range m {
		r = append(r, v)
	}
	sort.Slice(r, func(i, j int) bool { return pyLess(fsDecode(r[i]), fsDecode(r[j])) })
	return r
}
func stringsArray(s []string) []any {
	r := make([]any, 0, len(s))
	for _, v := range s {
		r = append(r, fsDecode(v))
	}
	return r
}

func isValidLowerGitHexOID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func isValidGitHexOID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func parseGitHead(data []byte) (refSegs []string, err error) {
	raw := string(data)
	raw = strings.TrimSuffix(raw, "\n")
	raw = strings.TrimSuffix(raw, "\r")
	if raw == "" || strings.ContainsAny(raw, "\r\n\x00") {
		return nil, fmt.Errorf("malformed Git HEAD")
	}
	if isValidGitHexOID(raw) {
		return nil, nil
	}
	if !strings.HasPrefix(raw, "ref:") {
		return nil, fmt.Errorf("malformed Git HEAD reference")
	}
	// Strip only leading ASCII space/tab after "ref:" (matching Git's symref
	// parser). Never call strings.TrimSpace, which strips trailing Unicode
	// whitespace such as U+00A0 that Git preserves verbatim in ref names.
	ref := strings.TrimLeft(raw[len("ref:"):], " \t")
	if !strings.HasPrefix(ref, "refs/") ||
		strings.HasSuffix(ref, "/") ||
		strings.HasSuffix(ref, ".") ||
		strings.Contains(ref, "//") ||
		strings.Contains(ref, "..") ||
		strings.Contains(ref, "@{") {
		return nil, fmt.Errorf("malformed Git HEAD ref target")
	}
	segs := strings.Split(ref, "/")
	if len(segs) < 2 {
		return nil, fmt.Errorf("malformed Git HEAD ref path")
	}
	for _, seg := range segs {
		if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, ".") || strings.HasSuffix(seg, ".lock") {
			return nil, fmt.Errorf("unsafe Git HEAD ref component")
		}
		for i := 0; i < len(seg); i++ {
			b := seg[i]
			if b <= 0x20 || b == 0x7f || b == '~' || b == '^' || b == ':' || b == '?' || b == '*' || b == '[' || b == '\\' {
				return nil, fmt.Errorf("invalid character in Git HEAD ref")
			}
		}
	}
	return segs, nil
}

// stripGitLineEnding removes ONLY a single trailing LF (and optional preceding CR)
// from Git command output without stripping trailing Unicode whitespace (such as
// U+00A0) that Git preserves verbatim in ref and branch names.
func stripGitLineEnding(b []byte) string {
	s := string(b)
	s = strings.TrimSuffix(s, "\n")
	s = strings.TrimSuffix(s, "\r")
	return s
}

func asciiBlank(s string) bool {
	return strings.Trim(s, " \t\r\n") == ""
}

func hasASCIIEdgeSpace(s string) bool {
	return strings.Trim(s, " \t\r\n") != s
}

// captureRepoBranch reads the current branch name and HEAD OID for a verified
// repository using the descriptor-anchored Git classifier.
func captureRepoBranch(ctx context.Context, repo string, o Options, seconds float64) (*DecisionBranch, error) {
	if seconds <= 0 {
		seconds = float64(DefaultMaxSeconds)
	}
	begin := o.now()
	cl := newClassifier(ctx, o.fs, o.now, begin, seconds, *o.UID, o.git)
	defer cl.Close()
	if err := cl.ensureRepoVerified(repo); err != nil {
		return nil, err
	}
	var name string
	sym, err := cl.command(repo, []string{"symbolic-ref", "--quiet", "--short", "HEAD"}, nil)
	if err != nil {
		return nil, err
	}
	if sym.code == 0 {
		name = stripGitLineEnding(sym.output)
	} else {
		ab, err := cl.command(repo, []string{"rev-parse", "--abbrev-ref", "HEAD"}, nil)
		if err != nil {
			return nil, err
		}
		if ab.code != 0 {
			return nil, fmt.Errorf("Git could not determine current branch in %s", repo)
		}
		name = stripGitLineEnding(ab.output)
	}
	if name == "" || strings.ContainsAny(name, "\r\n\x00") {
		return nil, fmt.Errorf("Git returned empty or malformed branch name in %s", repo)
	}
	var headOID string
	oidRes, err := cl.command(repo, []string{"rev-parse", "--verify", "HEAD"}, nil)
	if err != nil {
		return nil, err
	}
	if oidRes.code == 0 {
		headOID = stripGitLineEnding(oidRes.output)
	}
	return &DecisionBranch{
		Repo:       fsDecode(repo),
		BranchName: name,
		HeadOID:    headOID,
	}, nil
}
