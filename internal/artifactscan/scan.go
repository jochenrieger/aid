package artifactscan

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

type candidate struct {
	path, kind, groupKey string
	members              []any
	complete, protected  bool
	root                 object
}
type priorBranchRecord struct {
	project string
	branch  string
	headOID string
	digest  string
}

func extractPriorBranchEvidence(prevInventory, decisions object) map[string]priorBranchRecord {
	out := map[string]priorBranchRecord{}
	add := func(id, project, branch, headOID, dig string) {
		if id == "" || branch == "" || dig == "" || !isValidLowerGitHexOID(headOID) {
			return
		}
		if _, exists := out[id]; !exists {
			out[id] = priorBranchRecord{
				project: project,
				branch:  branch,
				headOID: headOID,
				digest:  dig,
			}
		}
	}
	if prevInventory != nil {
		for _, v := range arr(prevInventory["bundles"]) {
			b := obj(v)
			if flag(b["protected"]) {
				continue
			}
			prov := obj(b["provenance"])
			if prov == nil {
				continue
			}
			add(text(b["id"]), text(b["project"]), text(prov["branch"]), text(prov["head_oid"]), text(b["metadata_digest"]))
		}
	}
	if decisions != nil {
		for id, v := range obj(decisions["records"]) {
			rec := obj(v)
			if flag(rec["stale"]) {
				continue
			}
			if prov := obj(rec["provenance"]); prov != nil {
				add(id, text(rec["project"]), text(prov["branch"]), text(prov["head_oid"]), text(rec["digest"]))
			}
		}
	}
	return out
}

type scanner struct {
	ctx                 context.Context
	config              config
	fs                  candidateFS
	now                 func() time.Time
	home                string
	sharedTemp          string
	includeSharedTemp   bool
	uid                 uint32
	begin               time.Time
	started             string
	seen                map[string]bool
	candidates          []candidate
	roots               []any
	warnings            []any
	limited             bool
	depthExcluded       int
	git                 *classifier
	attemptedRepos      map[string]bool
	discoveredRepos     map[string]bool
	incompleteRepos     map[string]bool
	refusedRepos        map[string]bool
	priorBranchEvidence map[string]priorBranchRecord
	scopedRepo          string
	activeRepo          string
}

func newScanner(ctx context.Context, c config, o Options) *scanner {
	begin := o.now()
	return &scanner{
		ctx:             ctx,
		config:          c,
		fs:              o.fs,
		now:             o.now,
		home:            o.Home,
		sharedTemp:      o.SharedTemp,
		uid:             *o.UID,
		begin:           begin,
		started:         timestamp(begin),
		seen:            map[string]bool{},
		roots:           []any{},
		warnings:        []any{},
		git:             newClassifier(ctx, o.fs, o.now, begin, c.seconds, *o.UID, o.git),
		attemptedRepos:  map[string]bool{},
		discoveredRepos: map[string]bool{},
		incompleteRepos: map[string]bool{},
		refusedRepos:    map[string]bool{},
	}
}
func (s *scanner) available(root object) (bool, error) {
	if e := s.ctx.Err(); e != nil {
		return false, e
	}
	count := new(big.Int).SetUint64(uint64(len(s.seen)))
	if s.now().Sub(s.begin).Seconds() >= s.config.seconds || count.Cmp(s.config.maxFiles) >= 0 {
		s.markLimited(root)
		return false, nil
	}
	return true, nil
}
func (s *scanner) markLimited(root object) {
	if !s.limited {
		s.warnings = append(s.warnings, "Scan file or time limit reached; inventory is incomplete")
	}
	s.limited = true
	root["status"] = "incomplete"
}
func rootError(root object, p string, e error) {
	root["errors"] = append(arr(root["errors"]), fsDecode(p)+": "+pythonOSError(e))
	root["status"] = "incomplete"
}
func exclude(root object) { root["excluded_count"] = num(intValue(root["excluded_count"]) + 1) }

// Keep at most the remaining file budget, with one batch of headroom for
// excluded entries in small directories. Only a complete read proves coverage.
func (s *scanner) entries(p string, root object) ([]fs.DirEntry, error) {
	ok, e := s.available(root)
	if !ok || e != nil {
		return nil, e
	}
	dir, e := s.fs.OpenDir(s.ctx, p)
	if e != nil {
		if s.ctx.Err() != nil {
			return nil, s.ctx.Err()
		}
		rootError(root, p, e)
		return nil, nil
	}
	defer dir.Close()
	const batchSize = 128
	limit := uint64(math.MaxUint64)
	if s.config.maxFiles.IsUint64() {
		limit = max(batchSize, s.config.maxFiles.Uint64()-uint64(len(s.seen)))
	}
	var entries []fs.DirEntry
	for {
		batch, err := dir.Read(batchSize)
		ok, e = s.available(root)
		if e != nil {
			return nil, e
		}
		if !ok {
			break
		}
		if remaining := limit - uint64(len(entries)); uint64(len(batch)) > remaining {
			entries = append(entries, batch[:remaining]...)
			s.markLimited(root)
			break
		}
		entries = append(entries, batch...)
		if err != nil {
			if err != io.EOF {
				if s.ctx.Err() != nil {
					return nil, s.ctx.Err()
				}
				rootError(root, p, err)
				return nil, nil
			}
			break
		}
	}
	sort.SliceStable(entries, func(i, j int) bool { return pyLess(fsDecode(entries[i].Name()), fsDecode(entries[j].Name())) })
	return entries, s.ctx.Err()
}
func (s *scanner) member(p, base string, root object) (object, error) {
	if !s.seen[p] {
		ok, e := s.available(root)
		if !ok || e != nil {
			return nil, e
		}
	}
	m, e := s.fs.Lstat(s.ctx, p)
	if e != nil {
		if s.ctx.Err() != nil {
			return nil, s.ctx.Err()
		}
		rootError(root, p, e)
		return nil, nil
	}
	if m.UID != s.uid || !m.Mode.IsRegular() {
		exclude(root)
		return nil, nil
	}
	s.seen[p] = true
	if s.activeRepo != "" {
		s.git.nearestCache[filepath.Dir(p)] = s.activeRepo
	}
	rel, e := filepath.Rel(base, p)
	if e != nil {
		return nil, e
	}
	t := strings.TrimLeft(suffix(fsDecode(p)), ".")
	if t == "" {
		t = "other"
	}
	return object{"path": fsDecode(p), "relative_path": fsDecode(rel), "type": t, "dev": json.Number(strconv.FormatUint(m.Dev, 10)), "ino": json.Number(strconv.FormatUint(m.Ino, 10)), "size": json.Number(strconv.FormatInt(m.Size, 10)), "mtime_ns": json.Number(strconv.FormatInt(m.NS, 10))}, nil
}

func (s *scanner) isPruned(name string) bool {
	return prune[name] || s.config.isExcluded(name)
}

// Lstat, rather than DirEntry.Info's cached result, also allows disappearance
// and owner/identity replacement to be exercised through the same test seam.
func (s *scanner) entry(p string, entry fs.DirEntry, root object) (metadata, bool, error) {
	if e := s.ctx.Err(); e != nil {
		return metadata{}, false, e
	}
	if entry.Type()&os.ModeSymlink != 0 || !safeEntry(entry.Name()) || s.isPruned(entry.Name()) {
		exclude(root)
		return metadata{}, false, nil
	}
	m, e := s.fs.Lstat(s.ctx, p)
	if e != nil {
		if s.ctx.Err() != nil {
			return metadata{}, false, s.ctx.Err()
		}
		rootError(root, p, e)
		return metadata{}, false, nil
	}
	if m.Mode&os.ModeSymlink != 0 {
		exclude(root)
		return metadata{}, false, nil
	}
	return m, true, nil
}
func (s *scanner) isNestedRepo(p string, root object) (bool, error) {
	if s.scopedRepo != "" && p == s.scopedRepo {
		return false, nil
	}
	if s.scopedRepo == "" && text(root["mode"]) != "discover" {
		return false, nil
	}
	_, err := s.fs.Lstat(s.ctx, filepath.Join(p, ".git"))
	if err == nil {
		return true, nil
	}
	if s.ctx.Err() != nil {
		return false, s.ctx.Err()
	}
	return false, nil
}
func (s *scanner) walk(p, base string, root object, depth, maximum int, members *[]any) error {
	if s.activeRepo != "" {
		s.git.nearestCache[p] = s.activeRepo
	}
	entries, e := s.entries(p, root)
	if e != nil {
		return e
	}
	for _, entry := range entries {
		child := filepath.Join(p, entry.Name())
		m, ok, e := s.entry(child, entry, root)
		if e != nil {
			return e
		}
		if !ok {
			continue
		}
		switch {
		case m.Mode.IsDir():
			if m.UID != s.uid {
				exclude(root)
				continue
			}
			nested, ne := s.isNestedRepo(child, root)
			if ne != nil {
				return ne
			}
			if nested {
				if s.scopedRepo != "" {
					exclude(root)
					continue
				}
				if depth >= maximum {
					exclude(root)
					s.depthExcluded++
					continue
				}
				if e = s.discover(child, root, depth+1, maximum); e != nil {
					return e
				}
				continue
			}
			if depth >= maximum {
				root["errors"] = append(arr(root["errors"]), fsDecode("Depth limit at "+child))
				root["status"] = "incomplete"
			} else if e = s.walk(child, base, root, depth+1, maximum, members); e != nil {
				return e
			}
		case m.Mode.IsRegular():
			v, e := s.member(child, base, root)
			if e != nil {
				return e
			}
			if v != nil {
				*members = append(*members, v)
			}
		default:
			exclude(root)
		}
	}
	return s.ctx.Err()
}
func (s *scanner) candidate(p string, root object, maximum int, protected bool) error {
	nested, ne := s.isNestedRepo(p, root)
	if ne != nil {
		return ne
	}
	if nested {
		if s.scopedRepo != "" {
			exclude(root)
			return nil
		}
		if maximum <= 0 {
			exclude(root)
			s.depthExcluded++
			return nil
		}
		return s.discover(p, root, 0, maximum)
	}
	if s.activeRepo != "" {
		s.git.nearestCache[p] = s.activeRepo
	}
	members := []any{}
	errorCount := len(arr(root["errors"]))
	m, e := s.fs.Lstat(s.ctx, p)
	if e != nil {
		if s.ctx.Err() != nil {
			return s.ctx.Err()
		}
		rootError(root, p, e)
		return nil
	}
	if !m.Mode.IsDir() || m.UID != s.uid {
		exclude(root)
		return nil
	}
	if e = s.walk(p, p, root, 0, maximum, &members); e != nil {
		return e
	}
	kind := "directory"
	if protected {
		kind = "protected"
	}
	s.candidates = append(s.candidates, candidate{p, kind, "", members, errorCount == len(arr(root["errors"])) && !s.limited, protected, root})
	return nil
}

func memberGroupKind(m object) string {
	switch text(m["type"]) {
	case "png", "jpg", "jpeg", "webp", "gif", "svg":
		return "screenshots"
	case "mp4", "webm", "mov", "har", "trace":
		return "recordings"
	case "mjs", "js", "ts", "py", "sh", "bash", "zsh", "sql":
		return "scripts"
	case "log", "tmp", "jsonl":
		return "logs"
	default:
		return "mixed"
	}
}

func memberDay(m object) string {
	n, ok := integer(m["mtime_ns"])
	if !ok || !n.IsInt64() {
		return "unknown"
	}
	return time.Unix(0, n.Int64()).UTC().Format("2006-01-02")
}

func (s *scanner) memberFromMeta(p, base string, m metadata, root object) (object, error) {
	if !s.seen[p] {
		ok, e := s.available(root)
		if !ok || e != nil {
			return nil, e
		}
	}
	if m.UID != s.uid || !m.Mode.IsRegular() {
		exclude(root)
		return nil, nil
	}
	s.seen[p] = true
	if s.activeRepo != "" {
		s.git.nearestCache[filepath.Dir(p)] = s.activeRepo
	}
	rel, e := filepath.Rel(base, p)
	if e != nil {
		return nil, e
	}
	t := strings.TrimLeft(suffix(fsDecode(p)), ".")
	if t == "" {
		t = "other"
	}
	return object{"path": fsDecode(p), "relative_path": fsDecode(rel), "type": t, "dev": json.Number(strconv.FormatUint(m.Dev, 10)), "ino": json.Number(strconv.FormatUint(m.Ino, 10)), "size": json.Number(strconv.FormatInt(m.Size, 10)), "mtime_ns": json.Number(strconv.FormatInt(m.NS, 10))}, nil
}

func (s *scanner) loose(p string, root object) error {
	m, e := s.member(p, filepath.Dir(p), root)
	if e != nil {
		return e
	}
	if m != nil {
		s.candidates = append(s.candidates, candidate{
			path:      p,
			kind:      "files",
			members:   []any{m},
			complete:  !s.limited,
			protected: protectedReason(p, s.config.protected) != "",
			root:      root,
		})
	}
	return nil
}

func (s *scanner) groupLooseFiles(parentDir string, members []any, root object, splitByDay bool) {
	if len(members) == 0 {
		return
	}
	buckets := map[string][]any{}
	for _, v := range members {
		m := obj(v)
		key := memberGroupKind(m)
		if splitByDay {
			key += ":" + memberDay(m)
		}
		buckets[key] = append(buckets[key], m)
	}
	keys := make([]string, 0, len(buckets))
	for k := range buckets {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		group := buckets[key]
		s.candidates = append(s.candidates, candidate{
			path:      parentDir,
			kind:      "file-group",
			groupKey:  key,
			members:   group,
			complete:  !s.limited,
			protected: protectedReason(parentDir, s.config.protected) != "",
			root:      root,
		})
	}
}

func matchUntrackedRepoFile(segments []string) bool {
	if len(segments) == 0 {
		return false
	}
	base := pyLower(fsDecode(segments[len(segments)-1]))
	ext := suffix(base)
	if mediaExtensions[ext] {
		return true
	}
	inArtifactDir := false
	for _, seg := range segments[:len(segments)-1] {
		low := pyLower(fsDecode(seg))
		if artifactDirs[seg] || scratchDirNames[low] {
			inArtifactDir = true
			break
		}
	}
	if ext == ".zip" {
		if inArtifactDir {
			return true
		}
		for _, kw := range zipArtifactKeywords {
			if strings.Contains(base, kw) {
				return true
			}
		}
		return false
	}
	if scriptDumpExtensions[ext] {
		if inArtifactDir || len(segments) == 1 {
			return true
		}
		for _, prefix := range tempVerificationPrefixes {
			if strings.HasPrefix(base, prefix) {
				return true
			}
		}
	}
	return false
}

func (s *scanner) discoverGitUntracked(repo string, root object) error {
	ok, e := s.available(root)
	if e != nil {
		return e
	}
	if !ok {
		s.incompleteRepos[repo] = true
		return nil
	}
	walker, e := s.git.repoWalker(repo)
	if e != nil {
		if s.ctx.Err() != nil {
			return s.ctx.Err()
		}
		s.incompleteRepos[repo] = true
		rootError(root, repo, e)
		return nil
	}
	defer walker.EvictDirs()
	paths, e := s.git.untracked(repo)
	if e != nil {
		if s.ctx.Err() != nil {
			return s.ctx.Err()
		}
		s.incompleteRepos[repo] = true
		rootError(root, repo, e)
		return nil
	}
	s.discoveredRepos[repo] = true
	byDir := map[string][]any{}
	for _, rel := range paths {
		ok, e := s.available(root)
		if e != nil {
			return e
		}
		if !ok {
			s.incompleteRepos[repo] = true
			break
		}
		segments := strings.Split(rel, "/")
		blocked := false
		for _, seg := range segments {
			if !safeEntry(seg) || s.isPruned(seg) {
				blocked = true
				break
			}
		}
		if blocked {
			exclude(root)
			continue
		}
		hasNested, he := walker.HasGitAncestor(s.ctx, segments, s.uid)
		if he != nil {
			if s.ctx.Err() != nil {
				return s.ctx.Err()
			}
			s.incompleteRepos[repo] = true
			rootError(root, filepath.Join(repo, rel), he)
			continue
		}
		if hasNested {
			exclude(root)
			continue
		}
		if !matchUntrackedRepoFile(segments) {
			continue
		}
		meta, ok, le := walker.LstatAt(s.ctx, segments, s.uid)
		if le != nil {
			if s.ctx.Err() != nil {
				return s.ctx.Err()
			}
			s.incompleteRepos[repo] = true
			rootError(root, filepath.Join(repo, rel), le)
			continue
		}
		if !ok {
			exclude(root)
			continue
		}
		full := filepath.Join(repo, rel)
		parent := filepath.Dir(full)
		m, e := s.memberFromMeta(full, parent, meta, root)
		if e != nil {
			return e
		}
		if m != nil {
			byDir[parent] = append(byDir[parent], m)
		}
	}
	dirs := make([]string, 0, len(byDir))
	for d := range byDir {
		dirs = append(dirs, d)
	}
	sort.Slice(dirs, func(i, j int) bool { return pyLess(fsDecode(dirs[i]), fsDecode(dirs[j])) })
	for _, d := range dirs {
		s.groupLooseFiles(d, byDir[d], root, false)
	}
	return nil
}

func (s *scanner) collection(p string, root object, maximum int) error {
	nested, ne := s.isNestedRepo(p, root)
	if ne != nil {
		return ne
	}
	if nested {
		if s.scopedRepo != "" {
			exclude(root)
			return nil
		}
		if maximum <= 0 {
			exclude(root)
			s.depthExcluded++
			return nil
		}
		return s.discover(p, root, 0, maximum)
	}
	if s.activeRepo != "" {
		s.git.nearestCache[p] = s.activeRepo
	}
	entries, e := s.entries(p, root)
	if e != nil {
		return e
	}
	looseMembers := []any{}
	for _, entry := range entries {
		child := filepath.Join(p, entry.Name())
		m, ok, e := s.entry(child, entry, root)
		if e != nil {
			return e
		}
		if !ok {
			continue
		}
		if m.Mode.IsDir() {
			if m.UID != s.uid {
				exclude(root)
				continue
			}
			childNested, ne := s.isNestedRepo(child, root)
			if ne != nil {
				return ne
			}
			if childNested {
				if s.scopedRepo != "" {
					exclude(root)
					continue
				}
				if maximum <= 0 {
					exclude(root)
					s.depthExcluded++
					continue
				}
				if e = s.discover(child, root, 0, maximum); e != nil {
					return e
				}
				continue
			}
			if (collections[entry.Name()] || isAgentTmpSubCollection(filepath.Base(p), entry.Name())) && maximum > 0 && ownerManagedProtectedReason(child, s.config.protected) == "" {
				e = s.collection(child, root, maximum-1)
			} else {
				e = s.candidate(child, root, maximum, protectedReason(child, s.config.protected) != "")
			}
		} else if m.Mode.IsRegular() {
			member, err := s.member(child, p, root)
			if err != nil {
				return err
			}
			if member != nil {
				looseMembers = append(looseMembers, member)
			}
		} else {
			exclude(root)
		}
		if e != nil {
			return e
		}
	}
	s.groupLooseFiles(p, looseMembers, root, false)
	return nil
}

func (s *scanner) artifactFolder(p string, root object, maximum int) error {
	nested, ne := s.isNestedRepo(p, root)
	if ne != nil {
		return ne
	}
	if nested {
		if s.scopedRepo != "" {
			exclude(root)
			return nil
		}
		if maximum <= 0 {
			exclude(root)
			s.depthExcluded++
			return nil
		}
		return s.discover(p, root, 0, maximum)
	}
	if s.activeRepo != "" {
		s.git.nearestCache[p] = s.activeRepo
	}
	entries, e := s.entries(p, root)
	if e != nil {
		return e
	}
	type subEntry struct {
		path string
		name string
	}
	subdirs := []subEntry{}
	looseMembers := []any{}
	for _, entry := range entries {
		child := filepath.Join(p, entry.Name())
		m, ok, e := s.entry(child, entry, root)
		if e != nil {
			return e
		}
		if !ok {
			continue
		}
		if m.Mode.IsDir() {
			if m.UID != s.uid {
				exclude(root)
				continue
			}
			childNested, ne := s.isNestedRepo(child, root)
			if ne != nil {
				return ne
			}
			if childNested {
				if s.scopedRepo != "" {
					exclude(root)
					continue
				}
				if maximum <= 0 {
					exclude(root)
					s.depthExcluded++
					continue
				}
				if e = s.discover(child, root, 0, maximum); e != nil {
					return e
				}
				continue
			}
			subdirs = append(subdirs, subEntry{path: child, name: entry.Name()})
		} else if m.Mode.IsRegular() {
			member, err := s.member(child, p, root)
			if err != nil {
				return err
			}
			if member != nil {
				looseMembers = append(looseMembers, member)
			}
		} else {
			exclude(root)
		}
	}
	for _, sub := range subdirs {
		var err error
		if collections[sub.name] && maximum > 0 && ownerManagedProtectedReason(sub.path, s.config.protected) == "" {
			err = s.collection(sub.path, root, maximum-1)
		} else {
			err = s.candidate(sub.path, root, maximum, protectedReason(sub.path, s.config.protected) != "")
		}
		if err != nil {
			return err
		}
	}
	s.groupLooseFiles(p, looseMembers, root, false)
	return nil
}

func (s *scanner) discover(p string, root object, depth, maximum int) error {
	if s.scopedRepo != "" && p != s.scopedRepo {
		nested, ne := s.isNestedRepo(p, root)
		if ne != nil {
			return ne
		}
		if nested {
			// Do not cross into a nested repository during a scoped project scan.
			return nil
		}
	}
	if s.refusedRepos[p] {
		return nil
	}
	_, ge := s.fs.Lstat(s.ctx, filepath.Join(p, ".git"))
	if ge == nil {
		firstVisit := !s.attemptedRepos[p]
		s.attemptedRepos[p] = true
		if walker, we := s.git.repoWalker(p); we == nil {
			s.git.pinRepo(p)
			defer s.git.unpinRepo(p)
			prevRepo := s.activeRepo
			s.activeRepo = p
			defer func() { s.activeRepo = prevRepo }()
			if afs := walker.AnchoredFS(p); afs != nil {
				prevFS, prevGitFS := s.fs, s.git.fs
				s.fs = afs
				s.git.fs = afs
				defer func() {
					s.fs = prevFS
					s.git.fs = prevGitFS
				}()
			}
			s.git.nearestCache[p] = p
			if firstVisit {
				if e := s.discoverGitUntracked(p, root); e != nil {
					return e
				}
			}
		} else if s.ctx.Err() != nil {
			return s.ctx.Err()
		} else {
			s.incompleteRepos[p] = true
			s.refusedRepos[p] = true
			rootError(root, filepath.Join(p, ".git"), we)
			return nil
		}
	} else if s.ctx.Err() != nil {
		return s.ctx.Err()
	} else if !os.IsNotExist(ge) {
		s.attemptedRepos[p] = true
		s.incompleteRepos[p] = true
		s.refusedRepos[p] = true
		rootError(root, filepath.Join(p, ".git"), ge)
		return nil
	}
	if s.activeRepo != "" {
		s.git.nearestCache[p] = s.activeRepo
	}
	entries, e := s.entries(p, root)
	if e != nil {
		return e
	}
	looseMembers := []any{}
	for _, entry := range entries {
		child := filepath.Join(p, entry.Name())
		m, ok, e := s.entry(child, entry, root)
		if e != nil {
			return e
		}
		if !ok {
			continue
		}
		if !m.Mode.IsDir() {
			repo, e := s.git.nearest(p)
			if e != nil {
				if s.ctx.Err() != nil {
					return s.ctx.Err()
				}
				rootError(root, child, e)
				continue
			}
			if repo != "" && s.discoveredRepos[repo] {
				continue
			}
			name := pyLower(fsDecode(entry.Name()))
			scratch := false
			for _, prefix := range tempVerificationPrefixes {
				scratch = scratch || strings.HasPrefix(name, prefix)
			}
			ext := suffix(fsDecode(child))
			if m.Mode.IsRegular() && (repo == p || (repo == "" && depth <= 1)) && (narrow[ext] || (scratch && extensions[ext])) {
				member, err := s.member(child, p, root)
				if err != nil {
					return err
				}
				if member != nil {
					looseMembers = append(looseMembers, member)
				}
			} else {
				exclude(root)
			}
			continue
		}
		if m.UID != s.uid {
			exclude(root)
			continue
		}
		if ownerManagedProtectedReason(child, s.config.protected) != "" {
			e = s.candidate(child, root, maximum-depth, true)
		} else if artifactDirs[entry.Name()] {
			if collections[entry.Name()] {
				e = s.collection(child, root, maximum-depth)
			} else if entry.Name() == "artifacts" || entry.Name() == ".artifacts" {
				e = s.artifactFolder(child, root, maximum-depth)
			} else {
				e = s.candidate(child, root, maximum-depth, protectedReason(child, s.config.protected) != "")
			}
		} else if depth >= maximum {
			exclude(root)
			s.depthExcluded++
		} else {
			e = s.discover(child, root, depth+1, maximum)
		}
		if e != nil {
			return e
		}
	}
	s.groupLooseFiles(p, looseMembers, root, false)
	return nil
}
func (s *scanner) root(spec rootSpec) error {
	// If the user explicitly disabled a built-in harness preset (without custom
	// harness_roots), skip traversing its default protected root while keeping
	// its directory protected in s.config.protected.
	if spec.mode == "protected" && s.config.enabledHarnesses != nil && !s.config.hasCustomHarnessList {
		if h := inferHarnessName(spec.path); ValidHarnessID(h) && !s.config.enabledHarnesses[h] {
			return nil
		}
	}
	r := object{"path": fsDecode(spec.path), "mode": spec.mode, "max_depth": num(spec.depth), "status": "complete", "files": num(0), "errors": []any{}, "excluded_count": num(0)}
	s.roots = append(s.roots, r)
	m, e := s.fs.Lstat(s.ctx, spec.path)
	if e != nil {
		if s.ctx.Err() != nil {
			return s.ctx.Err()
		}
		rootError(r, spec.path, e)
		return nil
	}
	if !m.Mode.IsDir() || (m.UID != s.uid && spec.path != s.config.sharedTemp) {
		rootError(r, spec.path, fmt.Errorf("Root is not a directory owned by the current user or the shared temporary root"))
		return nil
	}
	for _, part := range strings.Split(spec.path, "/") {
		if !safeEntry(part) {
			rootError(r, spec.path, fmt.Errorf("Root is a credentials/settings location"))
			return nil
		}
	}
	switch spec.mode {
	case "protected":
		return s.candidate(spec.path, r, spec.depth, true)
	case "discover":
		return s.discover(spec.path, r, 0, spec.depth)
	}
	entries, e := s.entries(spec.path, r)
	if e != nil {
		return e
	}
	looseMembers := []any{}
	for _, entry := range entries {
		child := filepath.Join(spec.path, entry.Name())
		m, ok, e := s.entry(child, entry, r)
		if e != nil {
			return e
		}
		if !ok {
			continue
		}
		if m.Mode.IsDir() {
			if spec.mode == "bundles" {
				e = s.candidate(child, r, spec.depth, protectedReason(child, s.config.protected) != "")
			} else {
				exclude(r)
			}
		} else if m.Mode.IsRegular() && (spec.mode == "bundles" || extensions[suffix(fsDecode(child))]) {
			if spec.mode == "shallow" {
				e = s.loose(child, r)
			} else {
				member, err := s.member(child, spec.path, r)
				if err != nil {
					return err
				}
				if member != nil {
					looseMembers = append(looseMembers, member)
				}
			}
		} else {
			exclude(r)
		}
		if e != nil {
			return e
		}
	}
	if spec.mode == "bundles" {
		splitByDay := spec.path == "/private/tmp" || (s.config.sharedTemp != "" && spec.path == s.config.sharedTemp)
		s.groupLooseFiles(spec.path, looseMembers, r, splitByDay)
	}
	return nil
}
func digest(ctx context.Context, members []any) (string, error) {
	b, e := encodeJSON(ctx, members, false)
	if e != nil {
		return "", e
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:]), nil
}
func bundleID(kind, p string) string {
	h := sha256.Sum256([]byte(kind + "\x00" + fsDecode(p)))
	return "aa-" + hex.EncodeToString(h[:8])
}
func fileGroupBundleID(parentDir, groupKey string) string {
	h := sha256.Sum256([]byte("file-group\x00" + fsDecode(parentDir) + "\x00" + groupKey))
	return "aa-" + hex.EncodeToString(h[:8])
}
func candidateID(c candidate) string {
	if c.kind == "file-group" {
		return fileGroupBundleID(c.path, c.groupKey)
	}
	return bundleID(c.kind, c.path)
}
func candidateKindPriority(kind string) int {
	switch kind {
	case "protected":
		return 0
	case "directory":
		return 1
	case "file-group":
		return 2
	default:
		return 3
	}
}
func addInts(a, b any) json.Number {
	za, _ := integer(a)
	zb, _ := integer(b)
	return json.Number(new(big.Int).Add(za, zb).String())
}
func physicalSum(m map[string]any) json.Number {
	n := num(0)
	for _, v := range m {
		n = addInts(n, v)
	}
	return n
}
func physicalKey(m object) string {
	return string(m["dev"].(json.Number)) + ":" + string(m["ino"].(json.Number))
}

func newestInfo(members []any) (any, int64, bool, error) {
	if len(members) == 0 {
		return nil, 0, false, nil
	}
	var maximum int64 = math.MinInt64
	for _, v := range members {
		n, ok := integer(obj(v)["mtime_ns"])
		if !ok || !n.IsInt64() {
			return nil, 0, false, fmt.Errorf("mtime_ns outside native timestamp range")
		}
		if n.Int64() > maximum {
			maximum = n.Int64()
		}
	}
	f := float64(maximum) / 1e9
	sec := math.Floor(f)
	us := math.RoundToEven((f - sec) * 1e6)
	if us >= 1e6 {
		sec++
		us = 0
	}
	return timestamp(time.Unix(int64(sec), int64(us)*1000)), maximum, true, nil
}

var (
	shotSignalTypes   = set("png jpg jpeg webp gif svg")
	recSignalTypes    = set("mp4 webm mov har trace")
	scriptSignalTypes = set("mjs js ts py sh bash zsh sql")
	logSignalTypes    = set("log jsonl")
	playwrightSegs    = set(".playwright-cli .playwright-mcp playwright-report test-results")
	runSegs           = set("runs .agent-tmp")
	runtimeSegs       = set(".agent-runtime .runtime")
	tempSegs          = set("tmp .tmp _temp .agent-scratch .agent-tmp")
	artifactContSegs  = set("artifacts .artifacts outputs output .agent-output generated generated_images visualizations screenshots")
)

func computeSignals(path, kind, project string, types, gitCounts object, protected, complete bool, fileCount int, newestNS int64, hasNewest bool, now time.Time, sharedTemp string) object {
	tracked := intValue(gitCounts["tracked"])
	ignored := intValue(gitCounts["ignored"])
	untracked := intValue(gitCounts["untracked"])
	notRepo := intValue(gitCounts["not_repo"])
	unknown := intValue(gitCounts["unknown"])
	gitTotal := tracked + ignored + untracked + notRepo + unknown

	gitSummary := "uncertain"
	switch {
	case unknown > 0:
		gitSummary = "uncertain"
	case tracked > 0:
		gitSummary = "has-tracked"
	case gitTotal == 0:
		if project == "" {
			gitSummary = "outside-repo"
		} else {
			gitSummary = "uncertain"
		}
	case notRepo == gitTotal:
		gitSummary = "outside-repo"
	case untracked == gitTotal:
		gitSummary = "all-untracked"
	case ignored == gitTotal:
		gitSummary = "all-ignored"
	case untracked > 0 && ignored > 0 && notRepo == 0:
		gitSummary = "mixed-untracked-ignored"
	}

	shotCount, recCount, scriptCount, logCount, tmpCount, totalTyped := 0, 0, 0, 0, 0, 0
	singleType := ""
	if len(types) == 1 {
		for k := range types {
			if k != "" && k != "other" {
				singleType = strings.ToUpper(k)
			}
		}
	}
	for k, v := range types {
		c := intValue(v)
		if c <= 0 {
			continue
		}
		totalTyped += c
		if shotSignalTypes[k] {
			shotCount += c
		}
		if recSignalTypes[k] {
			recCount += c
		}
		if scriptSignalTypes[k] {
			scriptCount += c
		}
		if logSignalTypes[k] {
			logCount += c
		}
		if k == "tmp" {
			tmpCount += c
		}
	}

	hasPlaywright, hasRun, hasRuntime, hasTemp, hasArtifactCont := false, false, false, false, false
	notableSeg := ""
	decodedPath := fsDecode(path)
	for _, seg := range strings.Split(decodedPath, "/") {
		low := pyLower(seg)
		if playwrightSegs[low] {
			hasPlaywright = true
			notableSeg = seg
		}
		if runSegs[low] {
			hasRun = true
			if notableSeg == "" {
				notableSeg = seg
			}
		}
		if runtimeSegs[low] {
			hasRuntime = true
			if notableSeg == "" {
				notableSeg = seg
			}
		}
		if tempSegs[low] {
			hasTemp = true
			if notableSeg == "" {
				notableSeg = seg
			}
		}
		if artifactContSegs[low] {
			hasArtifactCont = true
			if notableSeg == "" {
				notableSeg = seg
			}
		}
	}
	inSharedTemp := within(path, "/private/tmp") || (sharedTemp != "" && within(path, sharedTemp))
	if inSharedTemp {
		hasTemp = true
	}

	category := "mixed"
	switch {
	case hasPlaywright:
		category = "playwright"
	case hasRun && kind == "directory":
		category = "task-bundle"
	case totalTyped > 0 && shotCount == totalTyped:
		category = "screenshots"
	case totalTyped > 0 && recCount == totalTyped:
		category = "recordings"
	case totalTyped > 0 && scriptCount == totalTyped:
		category = "scripts"
	case totalTyped > 0 && logCount == totalTyped:
		category = "runtime-logs"
	case hasTemp || (totalTyped > 0 && tmpCount == totalTyped):
		category = "temp"
	case hasRuntime:
		category = "runtime-logs"
	case kind == "directory" && hasArtifactCont:
		switch {
		case totalTyped > 0 && shotCount*4 >= totalTyped*3:
			category = "screenshots"
		case totalTyped > 0 && recCount*4 >= totalTyped*3:
			category = "recordings"
		case totalTyped > 0 && scriptCount*4 >= totalTyped*3:
			category = "scripts"
		default:
			category = "task-bundle"
		}
	}

	ageDays := 0
	if hasNewest {
		diff := now.Sub(time.Unix(0, newestNS))
		if diff > 0 {
			ageDays = int(diff / (24 * time.Hour))
		}
	}

	suggested := "review"
	switch {
	case protected:
		suggested = "protected"
	case !complete || gitSummary == "has-tracked" || gitSummary == "uncertain":
		suggested = "review"
	case gitSummary == "all-untracked" || gitSummary == "all-ignored" || gitSummary == "mixed-untracked-ignored":
		switch category {
		case "screenshots", "recordings", "playwright", "temp", "runtime-logs":
			suggested = "ephemeral"
		case "task-bundle", "scripts":
			suggested = "task"
		default:
			suggested = "review"
		}
	case gitSummary == "outside-repo":
		switch category {
		case "temp", "playwright", "runtime-logs":
			suggested = "ephemeral"
		case "task-bundle":
			suggested = "task"
		default:
			suggested = "review"
		}
	}

	reasons := []any{}
	typePrefix := ""
	if singleType != "" {
		typePrefix = singleType + " "
	}
	noun := "files"
	if fileCount == 1 {
		noun = "file"
	}
	switch {
	case fileCount == 0:
		reasons = append(reasons, "empty directory")
	case gitSummary == "all-untracked":
		reasons = append(reasons, fmt.Sprintf("%d untracked %s%s", fileCount, typePrefix, noun))
	case gitSummary == "all-ignored":
		reasons = append(reasons, fmt.Sprintf("%d ignored %s%s", fileCount, typePrefix, noun))
	case gitSummary == "mixed-untracked-ignored":
		reasons = append(reasons, fmt.Sprintf("%d untracked or ignored %s%s", fileCount, typePrefix, noun))
	case gitSummary == "outside-repo":
		reasons = append(reasons, fmt.Sprintf("%d %s%s outside Git repository", fileCount, typePrefix, noun))
	case gitSummary == "has-tracked":
		reasons = append(reasons, fmt.Sprintf("%d %s%s (%d tracked)", fileCount, typePrefix, noun, tracked))
	default:
		reasons = append(reasons, fmt.Sprintf("%d %s%s with uncertain Git status", fileCount, typePrefix, noun))
	}
	if notableSeg != "" {
		reasons = append(reasons, "inside "+notableSeg)
	} else if inSharedTemp {
		reasons = append(reasons, "inside temporary directory")
	}
	if hasNewest {
		reasons = append(reasons, "newest member "+time.Unix(0, newestNS).UTC().Format("2006-01-02"))
	}
	if protected {
		reasons = append(reasons, "protected bundle")
	}
	if !complete {
		reasons = append(reasons, "incomplete scan coverage")
	}
	if gitSummary == "has-tracked" {
		reasons = append(reasons, "contains Git-tracked members")
	}
	if gitSummary == "uncertain" {
		reasons = append(reasons, "Git classification uncertain")
	}
	if len(reasons) > 8 {
		reasons = reasons[:8]
	}
	return object{
		"category":           category,
		"git_summary":        gitSummary,
		"age_days":           num(ageDays),
		"suggested_lifespan": suggested,
		"suggestion_reasons": reasons,
	}
}

func computeSignalsFromBundle(b object, now time.Time, sharedTemp string) object {
	rawPath, err := fsEncode(text(b["path"]))
	if err != nil {
		rawPath = text(b["path"])
	}
	var maxNS int64 = math.MinInt64
	hasNewest := false
	for _, mv := range arr(b["members"]) {
		if n, ok := integer(obj(mv)["mtime_ns"]); ok && n.IsInt64() {
			if !hasNewest || n.Int64() > maxNS {
				maxNS = n.Int64()
				hasNewest = true
			}
		}
	}
	if !hasNewest {
		if ts := text(b["newest_mtime"]); ts != "" {
			if parsed, err := time.Parse(time.RFC3339Nano, ts); err == nil {
				maxNS = parsed.UnixNano()
				hasNewest = true
			}
		}
	}
	sig := computeSignals(
		rawPath,
		text(b["kind"]),
		text(b["project"]),
		obj(b["types"]),
		obj(b["git"]),
		flag(b["protected"]),
		flag(b["complete"]),
		intValue(b["files"]),
		maxNS,
		hasNewest,
		now,
		sharedTemp,
	)
	applyProvenanceToSignals(sig, obj(b["provenance"]), flag(b["protected"]), flag(b["complete"]))
	return sig
}

func (s *scanner) run(state string) (object, error) {
	inv, err := s.runRoots(state, s.config.roots)
	if err != nil {
		return nil, err
	}
	inv["harness_rollups"] = collectHarnessRollups(s.ctx, s.config, s.home, s.sharedTemp, s.includeSharedTemp, s.uid, s.now, s.begin, s.config.seconds)
	return inv, nil
}

func (s *scanner) runScoped(state, projectPath string, depth int) (object, error) {
	s.scopedRepo = projectPath
	return s.runRoots(state, []rootSpec{{path: projectPath, mode: "discover", depth: depth}})
}

func (s *scanner) runRoots(state string, scanRoots []rootSpec) (object, error) {
	defer s.git.Close()
	for _, r := range scanRoots {
		if e := s.root(r); e != nil {
			return nil, e
		}
	}
	sort.SliceStable(s.candidates, func(i, j int) bool {
		a, b := s.candidates[i], s.candidates[j]
		if a.protected != b.protected {
			return a.protected
		}
		da, db := len(strings.Split(a.path, "/")), len(strings.Split(b.path, "/"))
		if da != db {
			return da < db
		}
		pa, pb := candidateKindPriority(a.kind), candidateKindPriority(b.kind)
		if pa != pb {
			return pa < pb
		}
		if a.path != b.path {
			return pyLess(fsDecode(a.path), fsDecode(b.path))
		}
		return pyLess(a.groupKey, b.groupKey)
	})
	s.candidates = coalesceCandidates(s.candidates)
	all := []any{}
	indices := map[string]int{}
	for _, c := range s.candidates {
		for _, m := range c.members {
			if e := s.ctx.Err(); e != nil {
				return nil, e
			}
			p := text(obj(m)["path"])
			if i, ok := indices[p]; ok {
				all[i] = m
			} else {
				indices[p] = len(all)
				all = append(all, m)
			}
		}
	}
	if _, _, _, e := s.git.classify(all); e != nil {
		return nil, e
	}
	assigned := map[string]bool{}
	physical := map[string]any{}
	bundles := []any{}
	protectedCount := 0
	scanNow := s.now()
	for _, c := range s.candidates {
		if e := s.ctx.Err(); e != nil {
			return nil, e
		}
		members := []any{}
		for _, m := range c.members {
			if !assigned[text(obj(m)["path"])] {
				members = append(members, m)
			}
		}
		if len(members) == 0 && c.kind != "protected" {
			continue
		}
		sort.SliceStable(members, func(i, j int) bool {
			return pyLess(text(obj(members[i])["relative_path"]), text(obj(members[j])["relative_path"]))
		})
		for _, m := range members {
			assigned[text(obj(m)["path"])] = true
		}
		counts, reasons, errors, e := s.git.classify(members)
		if e != nil {
			return nil, e
		}
		_, fullReasons, fullErrors, e := s.git.classify(c.members)
		if e != nil {
			return nil, e
		}
		reasons = append(reasons, fullReasons...)
		errors = uniqueStrings(append(errors, fullErrors...))
		for _, r := range s.config.roots {
			if r.mode == "protected" && (within(c.path, r.path) || (c.kind != "files" && c.kind != "file-group" && within(r.path, c.path))) {
				reasons = append(reasons, "overlaps configured owner-managed storage")
				break
			}
		}
		for _, e := range errors {
			c.root["errors"] = append(arr(c.root["errors"]), fsDecode(e))
		}
		if len(errors) > 0 {
			c.root["status"] = "incomplete"
		}
		if c.protected {
			r := protectedReason(c.path, s.config.protected)
			if r == "" {
				r = "configured owner-managed storage"
			}
			reasons = append(reasons, r)
		}
		for _, m := range c.members {
			p, _ := fsEncode(text(obj(m)["path"]))
			if r := protectedReason(p, s.config.protected); r != "" {
				reasons = append(reasons, r)
			}
		}
		unique := map[string]any{}
		types := object{}
		for _, v := range members {
			if e := s.ctx.Err(); e != nil {
				return nil, e
			}
			m := obj(v)
			key := physicalKey(m)
			unique[key] = m["size"]
			physical[key] = m["size"]
			t := text(m["type"])
			if types[t] == nil {
				types[t] = num(0)
			}
			types[t] = num(intValue(types[t]) + 1)
		}
		d, e := digest(s.ctx, members)
		if e != nil {
			return nil, e
		}
		directory := c.path
		if c.kind == "files" {
			directory = filepath.Dir(directory)
		}
		project, e := s.git.nearest(directory)
		if e != nil {
			if s.ctx.Err() != nil {
				return nil, s.ctx.Err()
			}
			return nil, e
		}
		var projectValue any
		if project != "" {
			projectValue = fsDecode(project)
		}
		protected := len(reasons) > 0
		if protected {
			protectedCount++
		}
		review := "new"
		lifecycle := "needs_review"
		if protected {
			review = "protected"
			lifecycle = "protected"
		}
		date, newestNS, hasNewest, e := newestInfo(members)
		if e != nil {
			return nil, e
		}
		repoIncomplete := project != "" && s.incompleteRepos[project]
		bundleComplete := c.complete && zero(counts["unknown"]) && len(errors) == 0 && !s.limited && !repoIncomplete
		id := candidateID(c)
		prov, layoutDerivedBranch, provWarn := readBundleProvenance(s.ctx, s.fs, c.path, c.kind, project, protected, s.config.protected, s.uid)
		if provWarn != "" {
			s.warnings = append(s.warnings, provWarn)
		}
		if prov != nil && layoutDerivedBranch && text(prov["branch"]) != "" {
			slug := text(prov["branch"])
			if matched, oid := s.git.hasLocalOrRemoteBranch(project, slug); matched {
				if oid != "" {
					prov["head_oid"] = oid
				}
			} else if prior, ok := s.priorBranchEvidence[id]; ok && prior.branch == slug && prior.digest != "" && prior.digest == d && isValidLowerGitHexOID(prior.headOID) && sameRepoProject(fsDecode(project), prior.project) {
				// Preserve previously verified layout branch + head_oid ONLY when
				// the bundle's metadata_digest is unchanged (reusing a task folder
				// for replacement artifacts must never inherit an old merged OID).
				prov["head_oid"] = prior.headOID
			} else {
				delete(prov, "branch")
				delete(prov, "head_oid")
			}
		}
		signals := computeSignals(c.path, c.kind, project, types, counts, protected, bundleComplete, len(members), newestNS, hasNewest, scanNow, s.config.sharedTemp)
		applyProvenanceToSignals(signals, prov, protected, bundleComplete)
		bundleObj := object{
			"id":                 id,
			"path":               fsDecode(c.path),
			"project":            projectValue,
			"kind":               c.kind,
			"files":              num(len(members)),
			"bytes":              physicalSum(unique),
			"newest_mtime":       date,
			"types":              types,
			"git":                counts,
			"protected":          protected,
			"protection_reasons": stringsArray(uniqueStrings(reasons)),
			"complete":           bundleComplete,
			"metadata_digest":    d,
			"members":            members,
			"signals":            signals,
			"assessment":         nil,
			"decision":           nil,
			"review_state":       review,
			"lifecycle_state":    lifecycle,
		}
		if prov != nil {
			bundleObj["provenance"] = prov
		}
		bundles = append(bundles, bundleObj)
	}
	complete := !s.limited
	for _, v := range s.roots {
		r := obj(v)
		count := 0
		p, _ := fsEncode(text(r["path"]))
		for name := range assigned {
			if e := s.ctx.Err(); e != nil {
				return nil, e
			}
			raw, _ := fsEncode(name)
			if text(r["mode"]) == "shallow" {
				if filepath.Dir(raw) == p {
					count++
				}
			} else if within(raw, p) {
				count++
			}
		}
		r["files"] = num(count)
		complete = complete && text(r["status"]) == "complete"
	}
	for _, v := range bundles {
		complete = complete && flag(obj(v)["complete"])
	}
	if s.depthExcluded > 0 {
		s.warnings = append(s.warnings, fmt.Sprintf("%d unrelated directories outside the discovery depth budget were excluded", s.depthExcluded))
	}
	sort.SliceStable(bundles, func(i, j int) bool {
		a, b := obj(bundles[i]), obj(bundles[j])
		pa, pb := text(a["path"]), text(b["path"])
		if pa != pb {
			return pyLess(pa, pb)
		}
		return pyLess(text(a["id"]), text(b["id"]))
	})
	if e := s.ctx.Err(); e != nil {
		return nil, e
	}
	duration := math.RoundToEven(s.now().Sub(s.begin).Seconds()*1000) / 1000
	return object{"schema": inventorySchema, "state_dir": fsDecode(state), "scan": object{"started_at": s.started, "completed_at": timestamp(s.now()), "duration_seconds": json.Number(strconv.FormatFloat(duration, 'f', -1, 64)), "complete": complete, "roots": s.roots, "warnings": s.warnings}, "totals": object{"files": num(len(physical)), "bytes": physicalSum(physical), "bundles": num(len(bundles)), "protected_bundles": num(protectedCount)}, "bundles": bundles}, nil
}

func coalesceCandidates(candidates []candidate) []candidate {
	merged := make([]candidate, 0, len(candidates))
	byID := map[string]int{}
	memberSeen := map[string]map[string]bool{}
	for _, c := range candidates {
		if c.kind != "file-group" {
			merged = append(merged, c)
			continue
		}
		id := candidateID(c)
		if idx, ok := byID[id]; ok {
			dst := &merged[idx]
			seen := memberSeen[id]
			for _, m := range c.members {
				mp := text(obj(m)["path"])
				if !seen[mp] {
					seen[mp] = true
					dst.members = append(dst.members, m)
				}
			}
			dst.complete = dst.complete && c.complete
			dst.protected = dst.protected || c.protected
			continue
		}
		seen := make(map[string]bool, len(c.members))
		dedup := make([]any, 0, len(c.members))
		for _, m := range c.members {
			mp := text(obj(m)["path"])
			if !seen[mp] {
				seen[mp] = true
				dedup = append(dedup, m)
			}
		}
		c.members = dedup
		byID[id] = len(merged)
		memberSeen[id] = seen
		merged = append(merged, c)
	}
	return merged
}

func sameRepoProject(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	ia, errA := os.Lstat(a)
	ib, errB := os.Lstat(b)
	return errA == nil && errB == nil && ia.IsDir() && ib.IsDir() && os.SameFile(ia, ib)
}

func mergeProjectScan(ctx context.Context, existing, scoped object, projectPath, matchedRootPath string, now time.Time, sharedTemp string) (object, map[string]bool, error) {
	merged := clone(existing)
	merged["schema"] = inventorySchema
	scopedScan := obj(scoped["scan"])
	scopedComplete := flag(scopedScan["complete"])

	scopedByID := map[string]object{}
	scopedList := arr(scoped["bundles"])
	for _, v := range scopedList {
		b := clone(obj(v))
		if !scopedComplete {
			b["complete"] = false
			b["signals"] = computeSignalsFromBundle(b, now, sharedTemp)
		}
		scopedByID[text(b["id"])] = b
	}

	kept := []any{}
	emittedIDs := map[string]bool{}
	confirmedAbsent := map[string]bool{}
	for _, v := range arr(existing["bundles"]) {
		if e := ctx.Err(); e != nil {
			return nil, nil, e
		}
		b := obj(v)
		bProj, _ := fsEncode(text(b["project"]))
		if sameRepoProject(bProj, projectPath) {
			id := text(b["id"])
			if !scopedComplete {
				if updated, ok := scopedByID[id]; ok {
					kept = append(kept, updated)
					emittedIDs[id] = true
				} else {
					copied := clone(b)
					copied["complete"] = false
					copied["signals"] = computeSignalsFromBundle(copied, now, sharedTemp)
					kept = append(kept, copied)
					emittedIDs[id] = true
				}
			} else if _, ok := scopedByID[id]; !ok {
				confirmedAbsent[id] = true
			}
			continue
		}
		copied := clone(b)
		if copied["signals"] == nil {
			copied["signals"] = computeSignalsFromBundle(copied, now, sharedTemp)
		}
		kept = append(kept, copied)
		emittedIDs[text(copied["id"])] = true
	}
	for _, v := range scopedList {
		id := text(obj(v)["id"])
		if emittedIDs[id] {
			continue
		}
		kept = append(kept, scopedByID[id])
		emittedIDs[id] = true
	}
	sort.SliceStable(kept, func(i, j int) bool {
		a, b := obj(kept[i]), obj(kept[j])
		pa, pb := text(a["path"]), text(b["path"])
		if pa != pb {
			return pyLess(pa, pb)
		}
		return pyLess(text(a["id"]), text(b["id"]))
	})
	physical := map[string]any{}
	assigned := map[string]bool{}
	protectedCount := 0
	allBundlesComplete := true
	for _, v := range kept {
		if e := ctx.Err(); e != nil {
			return nil, nil, e
		}
		b := obj(v)
		if flag(b["protected"]) {
			protectedCount++
		}
		allBundlesComplete = allBundlesComplete && flag(b["complete"])
		for _, mv := range arr(b["members"]) {
			m := obj(mv)
			physical[physicalKey(m)] = m["size"]
			assigned[text(m["path"])] = true
		}
	}
	merged["bundles"] = kept
	merged["totals"] = object{
		"files":             num(len(physical)),
		"bytes":             physicalSum(physical),
		"bundles":           num(len(kept)),
		"protected_bundles": num(protectedCount),
	}
	scan := clone(obj(existing["scan"]))
	if scan == nil {
		scan = object{}
	}
	projectScans := clone(obj(scan["project_scans"]))
	if projectScans == nil {
		projectScans = object{}
	}
	projectScans[fsDecode(projectPath)] = scopedScan["completed_at"]
	scan["project_scans"] = projectScans

	scopedErrors := []string{}
	for _, rv := range arr(scopedScan["roots"]) {
		for _, ev := range arr(obj(rv)["errors"]) {
			if s := text(ev); s != "" {
				scopedErrors = append(scopedErrors, s)
			}
		}
	}
	rootsOut := []any{}
	allRootsComplete := true
	for _, rv := range arr(scan["roots"]) {
		r := clone(obj(rv))
		count := 0
		p, _ := fsEncode(text(r["path"]))
		for name := range assigned {
			raw, _ := fsEncode(name)
			if text(r["mode"]) == "shallow" {
				if filepath.Dir(raw) == p {
					count++
				}
			} else if within(raw, p) {
				count++
			}
		}
		r["files"] = num(count)
		if !scopedComplete && text(r["mode"]) == "discover" && sameRepoProject(p, matchedRootPath) {
			if len(scopedErrors) > 0 {
				existingErrs := []string{}
				for _, ev := range arr(r["errors"]) {
					existingErrs = append(existingErrs, text(ev))
				}
				r["errors"] = stringsArray(uniqueStrings(append(existingErrs, scopedErrors...)))
			}
			r["status"] = "incomplete"
		}
		allRootsComplete = allRootsComplete && text(r["status"]) == "complete"
		rootsOut = append(rootsOut, r)
	}
	if scan["roots"] != nil {
		scan["roots"] = rootsOut
	}
	if !scopedComplete {
		scan["complete"] = false
		warnings := []string{}
		for _, wv := range arr(scan["warnings"]) {
			warnings = append(warnings, text(wv))
		}
		for _, wv := range arr(scopedScan["warnings"]) {
			warnings = append(warnings, text(wv))
		}
		if len(warnings) > 0 {
			scan["warnings"] = stringsArray(uniqueStrings(warnings))
		}
	} else {
		scan["complete"] = flag(scan["complete"]) && allRootsComplete && allBundlesComplete
	}
	merged["scan"] = scan
	return merged, confirmedAbsent, nil
}
