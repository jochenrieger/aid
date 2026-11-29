//go:build darwin || linux

package artifactscan

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/jochenrieger/aid/internal/pathmatch"
)

type dirIdentity struct {
	dev uint64
	ino uint64
}

type lsofEntry struct {
	pid     string
	cmd     string
	fd      string
	hasDev  bool
	dev     uint64
	hasIno  bool
	ino     uint64
	path    string
	rawName string
	escaped bool
}

type lsofSnapshot struct {
	startedAt    time.Time
	fetchedAt    time.Time
	openPaths    []string
	escapedPaths []string
	devInos      map[dirIdentity]bool
}

type verifiedPurgePlan struct {
	bundleKind         string
	bundlePath         string
	targets            []PurgeTargetSpec
	identities         map[dirIdentity]bool
	expectedDirMembers map[string]expectedMemberMeta
	newestNS           int64
	anchors            []*dirAnchor
}

func (p *verifiedPurgePlan) Close() {
	if p == nil {
		return
	}
	for _, a := range p.anchors {
		if a != nil {
			a.Close()
		}
	}
	p.anchors = nil
	for i := range p.targets {
		p.targets[i].parentAnchor = nil
	}
}

// TrashSink moves verified targets into a verified non-symlink UID-owned
// macOS Trash directory (or synthetic temp Trash dir in tests) with
// collision-safe naming and zero copy-then-delete or overwrite-capable fallback.
type TrashSink struct {
	trashDir string
	uid      uint32
	now      func() time.Time
	renameAt func(*dirAnchor, string, string, *dirAnchor, string, string) error
}

// NewTrashSink creates a reversible Trash sink targeting trashDir for uid.
func NewTrashSink(trashDir string, uid uint32) *TrashSink {
	return &TrashSink{trashDir: trashDir, uid: uid, now: time.Now}
}

func (s *TrashSink) Name() string { return "trash" }

func (s *TrashSink) MoveToTrash(ctx context.Context, target PurgeTargetSpec) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if s == nil || s.trashDir == "" || !filepath.IsAbs(s.trashDir) || filepath.Clean(s.trashDir) != s.trashDir {
		return "", fmt.Errorf("%w: invalid Trash directory", ErrPurgeUnavailable)
	}
	if !singleCleanName(target.EntryName) {
		return "", fmt.Errorf("%w: invalid target entry name", ErrInvalidPurgeRequest)
	}
	trashAnchor, err := openAnchoredDir(s.trashDir)
	if err != nil {
		return "", fmt.Errorf("%w: cannot open Trash directory: %v", ErrPurgeUnavailable, err)
	}
	defer trashAnchor.Close()
	tm, err := fileMetadata(trashAnchor.info)
	if err != nil || !tm.Mode.IsDir() || tm.UID != s.uid || tm.Mode.Perm()&0022 != 0 {
		return "", fmt.Errorf("%w: Trash directory must be a non-symlink directory owned by the current user without group or other write permission", ErrPurgeUnavailable)
	}

	renameFn := s.renameAt
	if renameFn == nil {
		renameFn = renameNoReplaceAnchored
	}
	nowFn := s.now
	if nowFn == nil {
		nowFn = time.Now
	}
	tsCompact := nowFn().UTC().Format("20060102T150405Z")

	// If no per-attempt reverifyBeforeRename hook was supplied (direct TrashSink
	// callers), fall back to target.parentAnchor or opening target.ParentPath.
	var fallbackSrcAnchor *dirAnchor
	ownFallbackSrc := false
	if target.reverifyBeforeRename == nil {
		fallbackSrcAnchor = target.parentAnchor
		if fallbackSrcAnchor == nil {
			if target.ParentPath == "" || !filepath.IsAbs(target.ParentPath) || filepath.Clean(target.ParentPath) != target.ParentPath {
				return "", fmt.Errorf("%w: invalid source parent path", ErrInvalidPurgeRequest)
			}
			opened, err := openAnchoredDir(target.ParentPath)
			if err != nil {
				if errors.Is(err, errExcludedComponent) {
					return "", errTargetSymlink
				}
				return "", errBundleChanged
			}
			fallbackSrcAnchor = opened
			ownFallbackSrc = true
		}
		if ownFallbackSrc {
			defer fallbackSrcAnchor.Close()
		}
	}

	for attempt := 0; attempt < 64; attempt++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		// Step 1: Select candidate collision-safe Trash destination name.
		dstName, err := collisionSafeTrashName(target.EntryName, target.IsDir, tsCompact, attempt)
		if err != nil {
			return "", err
		}
		// Step 2: Persist & fsync durable pre-move WAL intent with exact dstName
		// BEFORE re-verifying live gates and executing the atomic rename.
		if target.beforeRenameAttempt != nil {
			if err := target.beforeRenameAttempt(ctx, dstName); err != nil {
				if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
					return "", err
				}
				return "", fmt.Errorf("%w: %v", errPreMoveIntentFailed, err)
			}
		}
		// Step 3: Immediately AFTER WAL fsync and right BEFORE renameFn (on EVERY
		// attempt, including collision retries!), enforce lsof 2s freshness, live
		// Git/lockfile safety, and re-open fresh source ancestry + full directory
		// walk so ZERO WAL fsync, lsof, or Git work occurs between the final
		// ancestry/walk check and the atomic rename!
		attemptSrcAnchor := fallbackSrcAnchor
		closeAttemptSrc := false
		if target.reverifyBeforeRename != nil {
			freshAnchor, rerr := target.reverifyBeforeRename(dstName, &target)
			if rerr != nil {
				return "", rerr
			}
			attemptSrcAnchor = freshAnchor
			closeAttemptSrc = true
		}
		// Re-verify fstatat(srcParentFD, srcName, AT_SYMLINK_NOFOLLOW) and
		// identity right before the atomic rename syscall.
		if err := verifyEntryBeforeMove(ctx, attemptSrcAnchor, target); err != nil {
			if closeAttemptSrc {
				attemptSrcAnchor.Close()
			}
			return "", err
		}
		if target.afterVerifyEntry != nil {
			target.afterVerifyEntry()
		}
		// Zero-I/O freshness & execution deadline check immediately before renameFn.
		if target.assertFreshBeforeRename != nil {
			if err := target.assertFreshBeforeRename(); err != nil {
				if closeAttemptSrc {
					attemptSrcAnchor.Close()
				}
				return "", err
			}
		} else if err := ctx.Err(); err != nil {
			if closeAttemptSrc {
				attemptSrcAnchor.Close()
			}
			return "", err
		}
		err = renameFn(attemptSrcAnchor, target.ParentPath, target.EntryName, trashAnchor, s.trashDir, dstName)
		if err == nil {
			// Share ONE bounded post-move deadline across post-move fsyncs,
			// destination identity verification, completed audit append, and
			// decisions/inventory/report publication.
			var pCtx context.Context
			var localCancel context.CancelFunc
			if target.postMoveContext != nil {
				pCtx = target.postMoveContext()
			} else {
				pCtx, localCancel = context.WithTimeout(context.WithoutCancel(ctx), postMoveTotalBudget)
			}
			if pCtx.Err() == nil {
				_ = attemptSrcAnchor.file.Sync()
			}
			if closeAttemptSrc {
				attemptSrcAnchor.Close()
			}
			if pCtx.Err() == nil {
				_ = trashAnchor.file.Sync()
			}
			// Step 4: Immediately verify fstatat(dstDirFD, dstName, AT_SYMLINK_NOFOLLOW)
			// and (for directory bundles) full moved directory walk inside dstDirFD.
			verr := verifyMovedEntryInTrash(pCtx, trashAnchor, s.trashDir, dstName, target)
			if localCancel != nil {
				localCancel()
			}
			if verr != nil {
				return dstName, verr
			}
			return dstName, nil
		}
		if closeAttemptSrc {
			attemptSrcAnchor.Close()
		}
		if errors.Is(err, syscall.EXDEV) {
			return "", ErrCrossVolume
		}
		if errors.Is(err, ErrAtomicRenameUnsupported) || errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.ENOSYS) {
			return "", fmt.Errorf("%w: %v", ErrAtomicRenameUnsupported, err)
		}
		if os.IsExist(err) || errors.Is(err, syscall.EEXIST) {
			continue
		}
		return "", err
	}
	return "", fmt.Errorf("%w: could not allocate unique Trash name for %s", ErrPurgeUnavailable, target.EntryName)
}

func verifyMovedEntryInTrash(ctx context.Context, trashAnchor *dirAnchor, trashDir, dstName string, target PurgeTargetSpec) error {
	info, err := trashAnchor.root.Lstat(dstName)
	if err != nil {
		return fmt.Errorf("%w: cannot stat moved Trash entry %q: %v", errPostMoveIdentityAnomaly, dstName, err)
	}
	m, err := fileMetadata(info)
	if err != nil {
		return fmt.Errorf("%w: cannot inspect moved Trash entry %q: %v", errPostMoveIdentityAnomaly, dstName, err)
	}
	if m.Mode&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: moved Trash entry %q is a symlink", errPostMoveIdentityAnomaly, dstName)
	}
	if m.Mode.IsDir() != target.IsDir {
		return fmt.Errorf("%w: moved Trash entry %q type changed", errPostMoveIdentityAnomaly, dstName)
	}
	if m.Dev != target.Dev || m.Ino != target.Ino {
		return fmt.Errorf("%w: moved Trash entry %q identity (%d:%d) disagrees with verified source (%d:%d)", errPostMoveIdentityAnomaly, dstName, m.Dev, m.Ino, target.Dev, target.Ino)
	}
	if !target.IsDir {
		return nil
	}
	// For directory bundles, re-walk the moved directory inside dstDirFD to
	// verify every descendant matches exact expected (dev, ino, size, mtime_ns)
	// with zero extra files, empty subdirectories, symlinks, or .git directories.
	return verifyMovedDirectoryInTrash(ctx, trashAnchor, trashDir, dstName, target)
}

func verifyMovedDirectoryInTrash(ctx context.Context, trashAnchor *dirAnchor, trashDir, dstName string, target PurgeTargetSpec) error {
	dirRoot, dirInfo, err := stepAnchoredChild(trashAnchor.root, dstName)
	if err != nil {
		return fmt.Errorf("%w: cannot open moved directory %q in Trash: %v", errPostMoveIdentityAnomaly, dstName, err)
	}
	defer dirRoot.Close()
	dm, err := fileMetadata(dirInfo)
	if err != nil || !dm.Mode.IsDir() || dm.UID != target.UID || dm.Dev != target.Dev || dm.Ino != target.Ino {
		return fmt.Errorf("%w: moved directory %q identity drifted during post-move open", errPostMoveIdentityAnomaly, dstName)
	}
	if _, gerr := dirRoot.Lstat(".git"); gerr == nil {
		return fmt.Errorf("%w: unexpected .git entry inside moved directory %q", errPostMoveIdentityAnomaly, dstName)
	} else if !os.IsNotExist(gerr) {
		return fmt.Errorf("%w: cannot verify absence of .git in moved directory %q: %v", errPostMoveIdentityAnomaly, dstName, gerr)
	}
	liveFiles := make(map[string]metadata, len(target.expectedDirMembers))
	identities := map[dirIdentity]bool{}
	walkErr := walkLiveDirectoryAnchored(ctx, dirRoot, filepath.Join(trashDir, dstName), "", 0, target.UID, config{}, nil, nil, liveFiles, identities, nil)
	if walkErr != nil {
		return fmt.Errorf("%w: moved directory %q failed post-move walk: %v", errPostMoveIdentityAnomaly, dstName, walkErr)
	}
	if len(liveFiles) != len(target.expectedDirMembers) {
		return fmt.Errorf("%w: moved directory %q file count (%d) disagrees with verified inventory (%d)", errPostMoveIdentityAnomaly, dstName, len(liveFiles), len(target.expectedDirMembers))
	}
	for rel, exp := range target.expectedDirMembers {
		got, ok := liveFiles[rel]
		if !ok {
			return fmt.Errorf("%w: moved directory %q missing expected member %q", errPostMoveIdentityAnomaly, dstName, rel)
		}
		if got.Dev != exp.dev || got.Ino != exp.ino || got.Size != exp.size || got.NS != exp.ns {
			return fmt.Errorf("%w: moved directory %q member %q metadata changed during move", errPostMoveIdentityAnomaly, dstName, rel)
		}
	}
	return nil
}

func verifyEntryBeforeMove(ctx context.Context, srcAnchor *dirAnchor, target PurgeTargetSpec) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := srcAnchor.root.Lstat(target.EntryName)
	if err != nil {
		return errBundleChanged
	}
	m, err := fileMetadata(info)
	if err != nil {
		return errBundleChanged
	}
	if m.Mode&os.ModeSymlink != 0 {
		return errTargetSymlink
	}
	if m.UID != target.UID {
		return errUIDMismatch
	}
	if target.IsDir {
		if !m.Mode.IsDir() {
			return errBundleChanged
		}
		if m.Dev != target.Dev || m.Ino != target.Ino {
			return errBundleChanged
		}
		if len(target.expectedDirs) > 0 {
			if !dirSnapshotMatches(m, target.expectedDirs[0]) {
				return errBundleChanged
			}
			if len(target.expectedDirs) > 1 || len(target.expectedDirMembers) > 0 {
				dirRoot, dirInfo, serr := stepAnchoredChild(srcAnchor.root, target.EntryName)
				if serr != nil {
					if errors.Is(serr, errExcludedComponent) {
						return errTargetSymlink
					}
					return errBundleChanged
				}
				defer dirRoot.Close()
				dm, dmErr := fileMetadata(dirInfo)
				if dmErr != nil || !dirSnapshotMatches(dm, target.expectedDirs[0]) {
					return errBundleChanged
				}
				// 1. Verify every expected member regular file FIRST via anchored
				// O_NOFOLLOW Lstat so in-place file edits are caught.
				for rel, memExp := range target.expectedDirMembers {
					if err := ctx.Err(); err != nil {
						return err
					}
					memMeta, serr := statAnchoredRelNoFollow(dirRoot, rel)
					if serr != nil {
						return serr
					}
					if !memMeta.Mode.IsRegular() {
						return errBundleChanged
					}
					if memMeta.UID != target.UID {
						return errUIDMismatch
					}
					if memMeta.Nlink != 1 {
						return errHardLinkRefused
					}
					if memMeta.Dev != memExp.dev || memMeta.Ino != memExp.ino || memMeta.Size != memExp.size || memMeta.NS != memExp.ns || (memExp.ctimeNS != 0 && memMeta.CtimeNS != memExp.ctimeNS) {
						return errBundleChanged
					}
				}
				if target.afterMemberSweep != nil {
					target.afterMemberSweep()
				}
				// 2. Recheck ALL visited subdirectory snapshots AND the target
				// root directory AFTER the member sweep (immediately before
				// assertFreshBeforeRename and renameFn) so any new file or .git
				// added during the member sweep is caught before renameFn!
				for _, subExp := range target.expectedDirs[1:] {
					if err := ctx.Err(); err != nil {
						return err
					}
					subMeta, serr := statAnchoredRelNoFollow(dirRoot, subExp.rel)
					if serr != nil {
						return serr
					}
					if !dirSnapshotMatches(subMeta, subExp) {
						return errBundleChanged
					}
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				rootInfoAfter, rerr := srcAnchor.root.Lstat(target.EntryName)
				if rerr != nil {
					return errBundleChanged
				}
				if rootInfoAfter.Mode()&os.ModeSymlink != 0 {
					return errTargetSymlink
				}
				rootMetaAfter, rerr := fileMetadata(rootInfoAfter)
				if rerr != nil || !dirSnapshotMatches(rootMetaAfter, target.expectedDirs[0]) {
					return errBundleChanged
				}
			}
		}
		return nil
	}
	// Regular file: open atomically with O_NOFOLLOW and fstat.
	f, err := srcAnchor.openChildReadNoFollow(target.EntryName)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return errTargetSymlink
		}
		return errBundleChanged
	}
	held, err := f.Stat()
	_ = f.Close()
	if err != nil {
		return errBundleChanged
	}
	hm, err := fileMetadata(held)
	if err != nil {
		return errBundleChanged
	}
	if !hm.Mode.IsRegular() {
		return errBundleChanged
	}
	if hm.UID != target.UID {
		return errUIDMismatch
	}
	if hm.Nlink != 1 {
		return errHardLinkRefused
	}
	if hm.Dev != target.Dev || hm.Ino != target.Ino || hm.Size != target.Size || hm.NS != target.MtimeNS {
		return errBundleChanged
	}
	return nil
}

func collisionSafeTrashName(base string, isDir bool, tsCompact string, attempt int) (string, error) {
	if attempt == 0 && len(base) <= 255 {
		return base, nil
	}
	var nonce [4]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	tag := "-" + tsCompact + "-" + hex.EncodeToString(nonce[:])
	ext := ""
	stem := base
	if !isDir {
		if dot := strings.LastIndex(base, "."); dot > 0 && dot < len(base)-1 && len(base)-dot <= 32 {
			stem = base[:dot]
			ext = base[dot:]
		}
	}
	maxStem := 255 - len(tag) - len(ext)
	if maxStem < 1 {
		maxStem = 1
	}
	if len(stem) > maxStem {
		stem = truncateUTF8(stem, maxStem)
		if stem == "" {
			stem = "item"
		}
	}
	return stem + tag + ext, nil
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	for maxBytes > 0 && !utf8.RuneStart(s[maxBytes]) {
		maxBytes--
	}
	return s[:maxBytes]
}

type boundedOutput struct {
	limit    int
	buffer   bytes.Buffer
	overflow bool
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.buffer.Len() {
		b.overflow = true
		return 0, io.ErrShortWrite
	}
	return b.buffer.Write(p)
}

func findLsofBinary() (string, error) {
	if p, err := exec.LookPath("lsof"); err == nil {
		return p, nil
	}
	for _, candidate := range []string{"/usr/sbin/lsof", "/usr/bin/lsof", "/sbin/lsof"} {
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0 {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("lsof not found")
}

func runSystemLsof(ctx context.Context, uid uint32) ([]byte, error) {
	bin, err := findLsofBinary()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errProcessCheckFailed, err)
	}
	lsofCtx, cancel := context.WithTimeout(ctx, lsofTimeout)
	defer cancel()
	cmd := exec.CommandContext(lsofCtx, bin, "-n", "-P", "-w", "-F", "pcfnDi", "-u", strconv.FormatUint(uint64(uid), 10))
	out := &boundedOutput{limit: lsofOutputLimit}
	cmd.Stdout = out
	cmd.Stderr = io.Discard
	configureGitProcess(cmd)
	err = cmd.Run()
	if out.overflow {
		return nil, fmt.Errorf("%w: lsof output cap exceeded", errProcessCheckFailed)
	}
	if lsofCtx.Err() != nil {
		return nil, fmt.Errorf("%w: %v", errProcessCheckFailed, lsofCtx.Err())
	}
	if err != nil {
		return nil, fmt.Errorf("%w: lsof exited with error: %v", errProcessCheckFailed, err)
	}
	return out.buffer.Bytes(), nil
}

func hasLsofEscape(raw string) bool {
	return strings.Contains(raw, `\x`) || strings.Contains(raw, `\\`) || strings.Contains(raw, `\n`) || strings.Contains(raw, `\r`) || strings.Contains(raw, `\t`)
}

func parseLsofOutput(raw []byte, startedAt, fetchedAt time.Time) (lsofSnapshot, error) {
	if len(raw) == 0 || bytes.IndexByte(raw, 0) >= 0 {
		return lsofSnapshot{}, fmt.Errorf("%w: empty or binary lsof output", errProcessCheckFailed)
	}
	snap := lsofSnapshot{
		startedAt: startedAt,
		fetchedAt: fetchedAt,
		devInos:   map[dirIdentity]bool{},
	}
	seenPath := map[string]bool{}
	seenEscaped := map[string]bool{}
	seenProc := false
	procCount := 0
	usableFileEvidence := 0

	var cur lsofEntry
	hasCur := false
	flush := func() {
		if !hasCur {
			return
		}
		if cur.hasDev && cur.hasIno {
			snap.devInos[dirIdentity{dev: cur.dev, ino: cur.ino}] = true
			snap.devInos[dirIdentity{dev: uint64(uint32(cur.dev)), ino: cur.ino}] = true
			usableFileEvidence++
		}
		if cur.path != "" {
			if !seenPath[cur.path] {
				seenPath[cur.path] = true
				snap.openPaths = append(snap.openPaths, cur.path)
			}
			if cur.escaped && !seenEscaped[cur.rawName] {
				seenEscaped[cur.rawName] = true
				snap.escapedPaths = append(snap.escapedPaths, cur.rawName)
			}
			if !(cur.hasDev && cur.hasIno) {
				usableFileEvidence++
			}
		}
		cur = lsofEntry{}
		hasCur = false
	}

	lines := bytes.Split(raw, []byte{'\n'})
	curPID := ""
	curCmd := ""
	for _, line := range lines {
		if len(line) == 0 {
			continue
		}
		if line[len(line)-1] == '\r' {
			line = line[:len(line)-1]
		}
		if len(line) == 0 {
			continue
		}
		tag := line[0]
		val := string(line[1:])
		switch tag {
		case 'p':
			flush()
			if len(val) == 0 {
				return lsofSnapshot{}, fmt.Errorf("%w: malformed lsof pid", errProcessCheckFailed)
			}
			for i := 0; i < len(val); i++ {
				if val[i] < '0' || val[i] > '9' {
					return lsofSnapshot{}, fmt.Errorf("%w: malformed lsof pid", errProcessCheckFailed)
				}
			}
			seenProc = true
			procCount++
			curPID = val
			curCmd = ""
		case 'c':
			if !seenProc {
				return lsofSnapshot{}, fmt.Errorf("%w: lsof command before process header", errProcessCheckFailed)
			}
			curCmd = val
		case 'f':
			if !seenProc {
				return lsofSnapshot{}, fmt.Errorf("%w: lsof fd before process header", errProcessCheckFailed)
			}
			flush()
			cur = lsofEntry{pid: curPID, cmd: curCmd, fd: val}
			hasCur = true
		case 'D':
			if !seenProc {
				return lsofSnapshot{}, fmt.Errorf("%w: lsof device before process header", errProcessCheckFailed)
			}
			if !hasCur {
				cur = lsofEntry{pid: curPID, cmd: curCmd}
				hasCur = true
			}
			devVal, err := strconv.ParseUint(val, 0, 64)
			if err != nil {
				return lsofSnapshot{}, fmt.Errorf("%w: malformed lsof device %q", errProcessCheckFailed, val)
			}
			cur.hasDev = true
			cur.dev = devVal
		case 'i':
			if !seenProc {
				return lsofSnapshot{}, fmt.Errorf("%w: lsof inode before process header", errProcessCheckFailed)
			}
			if !hasCur {
				cur = lsofEntry{pid: curPID, cmd: curCmd}
				hasCur = true
			}
			inoVal, err := strconv.ParseUint(val, 10, 64)
			if err != nil {
				return lsofSnapshot{}, fmt.Errorf("%w: malformed lsof inode %q", errProcessCheckFailed, val)
			}
			cur.hasIno = true
			cur.ino = inoVal
		case 'n':
			if !seenProc {
				return lsofSnapshot{}, fmt.Errorf("%w: lsof name before process header", errProcessCheckFailed)
			}
			if !hasCur {
				cur = lsofEntry{pid: curPID, cmd: curCmd}
				hasCur = true
			}
			if strings.HasPrefix(val, "/") {
				cur.rawName = val
				cur.escaped = hasLsofEscape(val)
				cur.path = filepath.Clean(val)
			}
		case 't', 'g', 'R', 'u', 'L', 'K', 'a', 'd', 'k', 'l', 'o', 's', 'P', 'T', 'G', 'M', 'S', 'Z':
			if !seenProc {
				return lsofSnapshot{}, fmt.Errorf("%w: lsof field before process header", errProcessCheckFailed)
			}
		default:
			return lsofSnapshot{}, fmt.Errorf("%w: unrecognized lsof field tag %q", errProcessCheckFailed, tag)
		}
	}
	flush()
	if procCount == 0 || usableFileEvidence == 0 {
		return lsofSnapshot{}, fmt.Errorf("%w: lsof output lacked usable open-file identity or path evidence", errProcessCheckFailed)
	}
	return snap, nil
}

func checkLockfilesInGitRoot(gitRoot *os.Root) error {
	for _, lockName := range []string{"index.lock", "HEAD.lock"} {
		_, err := gitRoot.Lstat(lockName)
		if err == nil {
			return fmt.Errorf("%w: %s is present", errRepoGitLocked, lockName)
		}
		if !os.IsNotExist(err) {
			return fmt.Errorf("%w: cannot inspect %s: %v", errRepoGitLocked, lockName, err)
		}
	}
	return nil
}

func verifyGitLockfiles(repo string, uid uint32) error {
	anchor, err := openAnchoredDir(repo)
	if err != nil {
		return fmt.Errorf("%w: cannot open repository %s: %v", errRepoGitLocked, repo, err)
	}
	defer anchor.Close()
	info, err := anchor.root.Lstat(".git")
	if err != nil {
		return fmt.Errorf("%w: cannot inspect .git in %s: %v", errRepoGitLocked, repo, err)
	}
	gm, err := fileMetadata(info)
	if err != nil || gm.Mode&os.ModeSymlink != 0 || gm.UID != uid {
		return fmt.Errorf("%w: unsafe .git in %s", errRepoGitLocked, repo)
	}
	var gitRoot *os.Root
	var gitDirPath string
	if gm.Mode.IsDir() {
		gr, _, err := stepAnchoredChild(anchor.root, ".git")
		if err != nil {
			return fmt.Errorf("%w: cannot open .git directory in %s: %v", errRepoGitLocked, repo, err)
		}
		defer gr.Close()
		gitRoot = gr
		gitDirPath = filepath.Join(repo, ".git")
	} else if gm.Mode.IsRegular() {
		data, err := readSmallRootFile(anchor.root, ".git", uid, 4096)
		if err != nil {
			return fmt.Errorf("%w: cannot read .git pointer in %s: %v", errRepoGitLocked, repo, err)
		}
		line := strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
		if !strings.HasPrefix(line, "gitdir: ") {
			return fmt.Errorf("%w: malformed .git pointer in %s", errRepoGitLocked, repo)
		}
		rawTarget := line[len("gitdir: "):]
		ga, gp, err := openAnchoredRawPath(repo, rawTarget, uid)
		if err != nil {
			return fmt.Errorf("%w: unsafe .git pointer target in %s: %v", errRepoGitLocked, repo, err)
		}
		defer ga.Close()
		gitRoot = ga.root
		gitDirPath = gp
	} else {
		return fmt.Errorf("%w: invalid .git entry in %s", errRepoGitLocked, repo)
	}
	if err := checkLockfilesInGitRoot(gitRoot); err != nil {
		return err
	}
	if _, cerr := gitRoot.Lstat("commondir"); cerr == nil {
		commonData, err := readSmallRootFile(gitRoot, "commondir", uid, 4096)
		if err != nil {
			return fmt.Errorf("%w: invalid commondir in %s: %v", errRepoGitLocked, repo, err)
		}
		line := strings.TrimSuffix(strings.TrimSuffix(string(commonData), "\n"), "\r")
		ca, _, err := openAnchoredRawPath(gitDirPath, line, uid)
		if err != nil {
			return fmt.Errorf("%w: unsafe commondir in %s: %v", errRepoGitLocked, repo, err)
		}
		defer ca.Close()
		if err := checkLockfilesInGitRoot(ca.root); err != nil {
			return err
		}
	} else if !os.IsNotExist(cerr) {
		return fmt.Errorf("%w: cannot inspect commondir in %s: %v", errRepoGitLocked, repo, cerr)
	}
	return nil
}

func collectPurgeBlockedDirIDs(paths []string) map[dirIdentity]bool {
	blocked := make(map[dirIdentity]bool, len(paths))
	add := func(info os.FileInfo) {
		if info == nil || !info.IsDir() {
			return
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			blocked[dirIdentity{dev: uint64(st.Dev), ino: st.Ino}] = true
		}
	}
	for _, p := range paths {
		if p == "" {
			continue
		}
		if info, err := os.Stat(p); err == nil {
			add(info)
		}
		if info, err := os.Lstat(p); err == nil {
			add(info)
		}
	}
	return blocked
}

func statPathIdentity(p string) (dirIdentity, bool, error) {
	info, err := os.Lstat(p)
	if err != nil {
		return dirIdentity{}, false, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return dirIdentity{}, false, errTargetSymlink
	}
	m, err := fileMetadata(info)
	if err != nil {
		return dirIdentity{}, false, err
	}
	return dirIdentity{dev: m.Dev, ino: m.Ino}, m.Mode.IsDir(), nil
}

func openVerifiedPurgeRoot(rootPath string, uid uint32, sharedTemp string, blocked map[dirIdentity]bool) (dirIdentity, error) {
	anchor, err := openAnchoredDir(rootPath)
	if err != nil {
		if errors.Is(err, errExcludedComponent) {
			return dirIdentity{}, errTargetSymlink
		}
		return dirIdentity{}, errPathOutsideRoot
	}
	defer anchor.Close()
	m, err := fileMetadata(anchor.info)
	if err != nil || !m.Mode.IsDir() {
		return dirIdentity{}, errPathOutsideRoot
	}
	if m.UID != uid && !(rootPath == sharedTemp && m.UID == 0) {
		return dirIdentity{}, errUIDMismatch
	}
	id := dirIdentity{dev: m.Dev, ino: m.Ino}
	if blocked[id] {
		return dirIdentity{}, errPathProtected
	}
	return id, nil
}

func openAnchoredPurgeParent(targetDir string, matchedRoot rootSpec, wantRootID dirIdentity, blocked map[dirIdentity]bool, uid uint32, sharedTemp string) (*dirAnchor, error) {
	if !filepath.IsAbs(targetDir) || filepath.Clean(targetDir) != targetDir || targetDir == "/" {
		return nil, errPathOutsideRoot
	}
	dirSegs := strings.Split(strings.TrimPrefix(targetDir, "/"), "/")
	rootSegs := strings.Split(strings.TrimPrefix(matchedRoot.path, "/"), "/")
	if len(rootSegs) == 0 || len(dirSegs) < len(rootSegs) {
		return nil, errPathOutsideRoot
	}

	curRoot, err := os.OpenRoot("/")
	if err != nil {
		return nil, errBundleChanged
	}
	rootFile, err := curRoot.Open(".")
	if err != nil {
		curRoot.Close()
		return nil, errBundleChanged
	}
	rootInfo, err := rootFile.Stat()
	rootFile.Close()
	if err != nil || !rootInfo.IsDir() {
		curRoot.Close()
		return nil, errBundleChanged
	}
	ancestors := []os.FileInfo{rootInfo}
	matchedRootSeen := false
	curPath := ""

	for i, seg := range dirSegs {
		if !singleCleanName(seg) {
			curRoot.Close()
			return nil, errPathOutsideRoot
		}
		curPath += "/" + seg
		linfo, lerr := curRoot.Lstat(seg)
		if lerr != nil {
			curRoot.Close()
			return nil, errBundleChanged
		}
		if linfo.Mode()&os.ModeSymlink != 0 {
			curRoot.Close()
			return nil, errTargetSymlink
		}
		if !linfo.IsDir() {
			curRoot.Close()
			return nil, errBundleChanged
		}
		nextRoot, nextInfo, err := stepAnchoredChild(curRoot, seg)
		curRoot.Close()
		if err != nil {
			if errors.Is(err, errExcludedComponent) {
				return nil, errTargetSymlink
			}
			return nil, errBundleChanged
		}
		curRoot = nextRoot
		m, err := fileMetadata(nextInfo)
		if err != nil || !m.Mode.IsDir() {
			curRoot.Close()
			return nil, errBundleChanged
		}
		curID := dirIdentity{dev: m.Dev, ino: m.Ino}
		if blocked[curID] {
			curRoot.Close()
			return nil, errPathProtected
		}
		if i < len(rootSegs)-1 {
			if !safeDirComponentOwner(m, uid) {
				curRoot.Close()
				return nil, errUIDMismatch
			}
		} else if i == len(rootSegs)-1 {
			if curID != wantRootID {
				curRoot.Close()
				return nil, errPathOutsideRoot
			}
			if m.UID != uid && !(curPath == sharedTemp && m.UID == 0) {
				curRoot.Close()
				return nil, errUIDMismatch
			}
			matchedRootSeen = true
		} else {
			if m.UID != uid {
				curRoot.Close()
				return nil, errUIDMismatch
			}
		}
		ancestors = append(ancestors, nextInfo)
	}
	if !matchedRootSeen {
		curRoot.Close()
		return nil, errPathOutsideRoot
	}
	f, err := curRoot.Open(".")
	if err != nil {
		curRoot.Close()
		return nil, errBundleChanged
	}
	info, err := f.Stat()
	if err != nil || !info.IsDir() || !os.SameFile(info, ancestors[len(ancestors)-1]) {
		f.Close()
		curRoot.Close()
		return nil, errBundleChanged
	}
	return &dirAnchor{root: curRoot, file: f, info: info, ancestors: ancestors}, nil
}

func mapFilesystemErr(err error) (string, string) {
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return mapMoveErr(err)
	case errors.Is(err, errTargetSymlink):
		return "target-symlink", "symlink detected in target path or inside target directory"
	case errors.Is(err, errHardLinkRefused):
		return "hard-link-refused", "refused hard-linked file (link count > 1)"
	case errors.Is(err, errUIDMismatch):
		return "uid-mismatch", "target or ancestor directory is not owned by the current user"
	case errors.Is(err, errPathProtected):
		return "path-protected", "target overlaps a protected, owner-managed, scan root, or repository root location"
	case errors.Is(err, errPathOutsideRoot):
		return "path-outside-root", "target lies outside authorized non-protected scan roots"
	case errors.Is(err, errDisqualifiedMember):
		return "refuse-disqualified-member", "bundle contains a sensitive, credential, lock, or Git metadata entry"
	default:
		return "bundle-changed-since-scan", "live filesystem contents or metadata changed since last scan"
	}
}

type expectedMemberMeta struct {
	path    string
	rel     string
	dev     uint64
	ino     uint64
	size    int64
	ns      int64
	ctimeNS int64
}

type expectedDirSnapshot struct {
	rel     string
	dev     uint64
	ino     uint64
	uid     uint32
	mode    os.FileMode
	nlink   uint64
	mtimeNS int64
	ctimeNS int64
}

func dirSnapshotMatches(got metadata, exp expectedDirSnapshot) bool {
	return got.Mode.IsDir() &&
		got.Dev == exp.dev &&
		got.Ino == exp.ino &&
		got.UID == exp.uid &&
		got.Mode == exp.mode &&
		got.Nlink == exp.nlink &&
		got.NS == exp.mtimeNS &&
		got.CtimeNS == exp.ctimeNS
}

func statAnchoredRelNoFollow(baseRoot *os.Root, rel string) (metadata, error) {
	parts := strings.Split(rel, "/")
	cur := baseRoot
	var opened []*os.Root
	defer func() {
		for i := len(opened) - 1; i >= 0; i-- {
			_ = opened[i].Close()
		}
	}()
	for i := 0; i < len(parts)-1; i++ {
		if !singleCleanName(parts[i]) {
			return metadata{}, errBundleChanged
		}
		nextRoot, _, err := stepAnchoredChild(cur, parts[i])
		if err != nil {
			if errors.Is(err, errExcludedComponent) {
				return metadata{}, errTargetSymlink
			}
			return metadata{}, errBundleChanged
		}
		opened = append(opened, nextRoot)
		cur = nextRoot
	}
	leaf := parts[len(parts)-1]
	if !singleCleanName(leaf) {
		return metadata{}, errBundleChanged
	}
	info, err := cur.Lstat(leaf)
	if err != nil {
		return metadata{}, errBundleChanged
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return metadata{}, errTargetSymlink
	}
	m, err := fileMetadata(info)
	if err != nil {
		return metadata{}, errBundleChanged
	}
	return m, nil
}

func parseInventoryMembers(b object) ([]expectedMemberMeta, error) {
	rawMembers := arr(b["members"])
	if len(rawMembers) == 0 {
		return nil, fmt.Errorf("empty bundle members")
	}
	out := make([]expectedMemberMeta, 0, len(rawMembers))
	for _, mv := range rawMembers {
		m := obj(mv)
		p, err := fsEncode(text(m["path"]))
		if err != nil || p == "" {
			return nil, fmt.Errorf("invalid member path")
		}
		rel, err := fsEncode(text(m["relative_path"]))
		if err != nil || rel == "" {
			return nil, fmt.Errorf("invalid member relative_path")
		}
		devZ, ok1 := integer(m["dev"])
		inoZ, ok2 := integer(m["ino"])
		sizeZ, ok3 := integer(m["size"])
		nsZ, ok4 := integer(m["mtime_ns"])
		if !ok1 || !ok2 || !ok3 || !ok4 || !devZ.IsUint64() || !inoZ.IsUint64() || !sizeZ.IsInt64() || !nsZ.IsInt64() || sizeZ.Int64() < 0 {
			return nil, fmt.Errorf("invalid member metadata")
		}
		out = append(out, expectedMemberMeta{
			path: p,
			rel:  rel,
			dev:  devZ.Uint64(),
			ino:  inoZ.Uint64(),
			size: sizeZ.Int64(),
			ns:   nsZ.Int64(),
		})
	}
	return out, nil
}

func verifyLiveBundleFilesystem(ctx context.Context, b object, bundlePath string, matchedRoot rootSpec, c config, protectedRoots []string, targetUID uint32, afterDirWalk func(string)) (*verifiedPurgePlan, string, string) {
	kind := text(b["kind"])
	members, err := parseInventoryMembers(b)
	if err != nil {
		return nil, "bundle-changed-since-scan", "bundle member metadata is incomplete or malformed"
	}

	blocked := collectPurgeBlockedDirIDs(protectedRoots)
	wantRootID, err := openVerifiedPurgeRoot(matchedRoot.path, targetUID, c.sharedTemp, blocked)
	if err != nil {
		code, msg := mapFilesystemErr(err)
		return nil, code, msg
	}

	// Collect inode identities of ALL configured scan roots so no directory move
	// can ever carry or target a nested configured scan root.
	allScanRootPaths := make([]string, 0, len(c.roots))
	for _, r := range c.roots {
		allScanRootPaths = append(allScanRootPaths, r.path)
	}
	scanRootIDs := collectPurgeBlockedDirIDs(allScanRootPaths)

	plan := &verifiedPurgePlan{
		bundleKind: kind,
		bundlePath: bundlePath,
		identities: map[dirIdentity]bool{},
		newestNS:   math.MinInt64,
	}

	switch kind {
	case "files", "file-group":
		parentCache := map[string]*dirAnchor{}
		for _, mem := range members {
			if err := ctx.Err(); err != nil {
				plan.Close()
				code, msg := mapFilesystemErr(err)
				return nil, code, msg
			}
			if kind == "files" {
				if mem.path != bundlePath || strings.Contains(mem.rel, "/") || mem.rel != filepath.Base(bundlePath) {
					plan.Close()
					return nil, "bundle-changed-since-scan", "member path disagrees with files bundle"
				}
			} else {
				if filepath.Clean(mem.rel) != mem.rel || mem.rel == "." || mem.rel == ".." || strings.HasPrefix(mem.rel, "../") || strings.HasPrefix(mem.rel, "/") {
					plan.Close()
					return nil, "bundle-changed-since-scan", "invalid relative path in file-group"
				}
				if filepath.Join(bundlePath, mem.rel) != mem.path {
					plan.Close()
					return nil, "bundle-changed-since-scan", "member path disagrees with file-group container"
				}
			}
			parentPath := filepath.Dir(mem.path)
			leaf := filepath.Base(mem.path)
			if !singleCleanName(leaf) {
				plan.Close()
				return nil, "bundle-changed-since-scan", "invalid member filename"
			}
			parentAnchor, ok := parentCache[parentPath]
			if !ok {
				pa, err := openAnchoredPurgeParent(parentPath, matchedRoot, wantRootID, blocked, targetUID, c.sharedTemp)
				if err != nil {
					plan.Close()
					code, msg := mapFilesystemErr(err)
					return nil, code, msg
				}
				parentCache[parentPath] = pa
				plan.anchors = append(plan.anchors, pa)
				parentAnchor = pa
			}
			if linfo, lerr := parentAnchor.root.Lstat(leaf); lerr == nil && linfo.Mode()&os.ModeSymlink != 0 {
				plan.Close()
				return nil, "target-symlink", "symlink detected at target member"
			}
			f, err := parentAnchor.openChildReadNoFollow(leaf)
			if err != nil {
				plan.Close()
				if errors.Is(err, syscall.ELOOP) {
					return nil, "target-symlink", "symlink detected at target member"
				}
				return nil, "bundle-changed-since-scan", "target member missing or unreadable"
			}
			held, statErr := f.Stat()
			_ = f.Close()
			if statErr != nil {
				plan.Close()
				return nil, "bundle-changed-since-scan", "cannot stat target member"
			}
			hm, err := fileMetadata(held)
			if err != nil {
				plan.Close()
				return nil, "bundle-changed-since-scan", "unavailable member identity"
			}
			if !hm.Mode.IsRegular() {
				plan.Close()
				return nil, "bundle-changed-since-scan", "target member is no longer a regular file"
			}
			if hm.UID != targetUID {
				plan.Close()
				return nil, "uid-mismatch", "target member is not owned by the current user"
			}
			if hm.Nlink != 1 {
				plan.Close()
				return nil, "hard-link-refused", "refused hard-linked member (link count > 1)"
			}
			if hm.Dev != mem.dev || hm.Ino != mem.ino || hm.Size != mem.size || hm.NS != mem.ns {
				plan.Close()
				return nil, "bundle-changed-since-scan", "live member metadata disagrees with saved inventory"
			}
			if hm.NS > plan.newestNS {
				plan.newestNS = hm.NS
			}
			plan.identities[dirIdentity{dev: hm.Dev, ino: hm.Ino}] = true
			plan.targets = append(plan.targets, PurgeTargetSpec{
				SourcePath:   mem.path,
				ParentPath:   parentPath,
				EntryName:    leaf,
				IsDir:        false,
				Dev:          hm.Dev,
				Ino:          hm.Ino,
				Size:         hm.Size,
				MtimeNS:      hm.NS,
				UID:          targetUID,
				parentAnchor: parentAnchor,
			})
		}
		return plan, "", ""

	case "directory":
		parentPath := filepath.Dir(bundlePath)
		baseName := filepath.Base(bundlePath)
		if !singleCleanName(baseName) || parentPath == bundlePath {
			return nil, "path-outside-root", "invalid directory bundle path"
		}
		parentAnchor, err := openAnchoredPurgeParent(parentPath, matchedRoot, wantRootID, blocked, targetUID, c.sharedTemp)
		if err != nil {
			code, msg := mapFilesystemErr(err)
			return nil, code, msg
		}
		plan.anchors = append(plan.anchors, parentAnchor)

		linfo, lerr := parentAnchor.root.Lstat(baseName)
		if lerr != nil {
			plan.Close()
			return nil, "bundle-changed-since-scan", "target directory missing or unreadable"
		}
		if linfo.Mode()&os.ModeSymlink != 0 {
			plan.Close()
			return nil, "target-symlink", "target directory is a symlink"
		}
		if !linfo.IsDir() {
			plan.Close()
			return nil, "bundle-changed-since-scan", "target bundle is no longer a directory"
		}
		dirRoot, dirInfo, err := stepAnchoredChild(parentAnchor.root, baseName)
		if err != nil {
			plan.Close()
			code, msg := mapFilesystemErr(err)
			return nil, code, msg
		}
		dirMeta, err := fileMetadata(dirInfo)
		if err != nil {
			dirRoot.Close()
			plan.Close()
			return nil, "bundle-changed-since-scan", "unavailable directory identity"
		}
		if dirMeta.UID != targetUID {
			dirRoot.Close()
			plan.Close()
			return nil, "uid-mismatch", "target directory is not owned by the current user"
		}
		targetDirID := dirIdentity{dev: dirMeta.Dev, ino: dirMeta.Ino}
		if blocked[targetDirID] || scanRootIDs[targetDirID] {
			dirRoot.Close()
			plan.Close()
			return nil, "path-protected", "target directory matches a protected or configured scan root location"
		}
		// Never purge a Git repository root.
		if _, gerr := dirRoot.Lstat(".git"); gerr == nil {
			dirRoot.Close()
			plan.Close()
			return nil, "path-protected", "refusing to purge a Git repository root"
		} else if !os.IsNotExist(gerr) {
			dirRoot.Close()
			plan.Close()
			return nil, "bundle-changed-since-scan", "cannot verify absence of .git in target directory"
		}

		expected := make(map[string]expectedMemberMeta, len(members))
		for _, mem := range members {
			if filepath.Clean(mem.rel) != mem.rel || mem.rel == "." || mem.rel == ".." || strings.HasPrefix(mem.rel, "../") || strings.HasPrefix(mem.rel, "/") {
				dirRoot.Close()
				plan.Close()
				return nil, "bundle-changed-since-scan", "invalid member relative path in directory bundle"
			}
			if filepath.Join(bundlePath, mem.rel) != mem.path {
				dirRoot.Close()
				plan.Close()
				return nil, "bundle-changed-since-scan", "member path disagrees with directory bundle"
			}
			expected[mem.rel] = mem
		}

		plan.identities[targetDirID] = true
		// Capture target root directory snapshot RIGHT BEFORE walking its
		// contents, and capture every visited subdirectory right before walking
		// it, so verifyEntryBeforeMove catches any .git/file/symlink added
		// during the post-walk ancestry recheck.
		visitedDirs := []expectedDirSnapshot{{
			rel:     "",
			dev:     dirMeta.Dev,
			ino:     dirMeta.Ino,
			uid:     dirMeta.UID,
			mode:    dirMeta.Mode,
			nlink:   dirMeta.Nlink,
			mtimeNS: dirMeta.NS,
			ctimeNS: dirMeta.CtimeNS,
		}}
		liveFiles := make(map[string]metadata, len(members))
		walkErr := walkLiveDirectoryAnchored(ctx, dirRoot, bundlePath, "", 0, targetUID, c, blocked, scanRootIDs, liveFiles, plan.identities, &visitedDirs)
		// Close target dirRoot immediately after live re-walk so no fd remains
		// open inside the target directory during lsof or rename.
		dirRoot.Close()
		if walkErr != nil {
			plan.Close()
			code, msg := mapFilesystemErr(walkErr)
			return nil, code, msg
		}
		if len(liveFiles) != len(expected) {
			plan.Close()
			return nil, "bundle-changed-since-scan", "directory contents changed since last scan (files added or removed)"
		}
		for rel, exp := range expected {
			got, ok := liveFiles[rel]
			if !ok {
				plan.Close()
				return nil, "bundle-changed-since-scan", "expected member missing from directory bundle"
			}
			if got.Dev != exp.dev || got.Ino != exp.ino || got.Size != exp.size || got.NS != exp.ns {
				plan.Close()
				return nil, "bundle-changed-since-scan", "member file inside directory bundle changed since last scan"
			}
			exp.ctimeNS = got.CtimeNS
			expected[rel] = exp
			if got.NS > plan.newestNS {
				plan.newestNS = got.NS
			}
		}

		if afterDirWalk != nil {
			afterDirWalk(bundlePath)
		}
		// Re-open and re-verify source parent ancestry from the authorized scan
		// root (O_NOFOLLOW, ancestor segments only) AFTER the directory walk
		// finishes, ensuring parentAnchor did not leave the authorized root
		// during the walk.
		reopenedParent, rerr := openAnchoredPurgeParent(parentPath, matchedRoot, wantRootID, blocked, targetUID, c.sharedTemp)
		if rerr != nil {
			plan.Close()
			code, msg := mapFilesystemErr(rerr)
			return nil, code, msg
		}
		sameParent := os.SameFile(parentAnchor.info, reopenedParent.info)
		reopenedMeta, rmErr := fileMetadata(reopenedParent.info)
		origMeta, omErr := fileMetadata(parentAnchor.info)
		reopenedParent.Close()
		if !sameParent || rmErr != nil || omErr != nil || reopenedMeta.Dev != origMeta.Dev || reopenedMeta.Ino != origMeta.Ino {
			plan.Close()
			return nil, "bundle-changed-since-scan", "source parent directory moved or changed during final directory walk"
		}

		plan.expectedDirMembers = expected
		plan.targets = []PurgeTargetSpec{
			{
				SourcePath:         bundlePath,
				ParentPath:         parentPath,
				EntryName:          baseName,
				IsDir:              true,
				Dev:                dirMeta.Dev,
				Ino:                dirMeta.Ino,
				Size:               dirMeta.Size,
				MtimeNS:            dirMeta.NS,
				UID:                targetUID,
				parentAnchor:       parentAnchor,
				expectedDirMembers: expected,
				expectedDirs:       visitedDirs,
			},
		}
		return plan, "", ""

	default:
		return nil, "purge-not-eligible", "unsupported bundle kind for purge"
	}
}

const (
	maxLiveWalkDepth = 100
	maxLiveWalkFiles = 100000
)

func walkLiveDirectoryAnchored(
	ctx context.Context,
	curRoot *os.Root,
	basePath, relPrefix string,
	depth int,
	targetUID uint32,
	c config,
	blocked, scanRootIDs map[dirIdentity]bool,
	liveFiles map[string]metadata,
	identities map[dirIdentity]bool,
	visitedDirs *[]expectedDirSnapshot,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if depth > maxLiveWalkDepth {
		return errBundleChanged
	}
	df, err := curRoot.Open(".")
	if err != nil {
		return errBundleChanged
	}
	curAnchor := &dirAnchor{root: curRoot, file: df}
	defer df.Close()

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, readErr := df.ReadDir(nestedRepoReadDirBatch)
		if readErr != nil && readErr != io.EOF {
			return errBundleChanged
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			name := entry.Name()
			if !singleCleanName(name) {
				return errBundleChanged
			}
			if isPurgeDisqualifiedName(name) {
				return errDisqualifiedMember
			}
			childRel := name
			if relPrefix != "" {
				childRel = relPrefix + "/" + name
			}
			childAbs := filepath.Join(basePath, childRel)
			info, err := curRoot.Lstat(name)
			if err != nil {
				return errBundleChanged
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return errTargetSymlink
			}
			m, err := fileMetadata(info)
			if err != nil {
				return errBundleChanged
			}
			if m.UID != targetUID {
				return errUIDMismatch
			}
			if m.Mode.IsDir() {
				childDirID := dirIdentity{dev: m.Dev, ino: m.Ino}
				if blocked[childDirID] || scanRootIDs[childDirID] || protectedReason(childAbs, c.protected) != "" {
					return errPathProtected
				}
				identities[childDirID] = true
				nextRoot, nextInfo, err := stepAnchoredChild(curRoot, name)
				if err != nil {
					if errors.Is(err, errExcludedComponent) {
						return errTargetSymlink
					}
					return errBundleChanged
				}
				if visitedDirs != nil {
					subMeta, smErr := fileMetadata(nextInfo)
					if smErr != nil || !subMeta.Mode.IsDir() || subMeta.UID != targetUID || subMeta.Dev != m.Dev || subMeta.Ino != m.Ino {
						nextRoot.Close()
						return errBundleChanged
					}
					*visitedDirs = append(*visitedDirs, expectedDirSnapshot{
						rel:     childRel,
						dev:     subMeta.Dev,
						ino:     subMeta.Ino,
						uid:     subMeta.UID,
						mode:    subMeta.Mode,
						nlink:   subMeta.Nlink,
						mtimeNS: subMeta.NS,
						ctimeNS: subMeta.CtimeNS,
					})
				}
				beforeFiles := len(liveFiles)
				werr := walkLiveDirectoryAnchored(ctx, nextRoot, basePath, childRel, depth+1, targetUID, c, blocked, scanRootIDs, liveFiles, identities, visitedDirs)
				nextRoot.Close()
				if werr != nil {
					return werr
				}
				// Refuse any newly added or unexpected empty subdirectory (contains zero
				// matched inventory member descendants).
				if len(liveFiles) == beforeFiles {
					return errBundleChanged
				}
				continue
			}
			if !m.Mode.IsRegular() {
				return errBundleChanged
			}
			if protectedReason(childAbs, c.protected) != "" {
				return errPathProtected
			}
			f, err := curAnchor.openChildReadNoFollow(name)
			if err != nil {
				if errors.Is(err, syscall.ELOOP) {
					return errTargetSymlink
				}
				return errBundleChanged
			}
			held, statErr := f.Stat()
			_ = f.Close()
			if statErr != nil {
				return errBundleChanged
			}
			hm, err := fileMetadata(held)
			if err != nil || !hm.Mode.IsRegular() {
				return errBundleChanged
			}
			if hm.UID != targetUID {
				return errUIDMismatch
			}
			if hm.Nlink != 1 {
				return errHardLinkRefused
			}
			if len(liveFiles) >= maxLiveWalkFiles {
				return errBundleChanged
			}
			identities[dirIdentity{dev: hm.Dev, ino: hm.Ino}] = true
			liveFiles[childRel] = hm
		}
		if readErr == io.EOF {
			return nil
		}
	}
}

func findNearestLiveGitRepo(ctx context.Context, dir string) (string, error) {
	p := filepath.Clean(dir)
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		_, err := os.Lstat(filepath.Join(p, ".git"))
		if err == nil {
			return p, nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(p)
		if parent == p {
			return "", nil
		}
		p = parent
	}
}

var testAppendPurgeAuditLogHook func(stage string)

func appendPurgeAuditLog(ctx context.Context, stateAnchor *dirAnchor, uid uint32, line []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	const logName = "purge-log.jsonl"
	const backupName = "purge-log.jsonl.1"
	for _, name := range []string{logName, backupName} {
		if err := ctx.Err(); err != nil {
			return err
		}
		if m, err := stateAnchor.lstatChild(name); err == nil {
			if m.Mode&os.ModeSymlink != 0 {
				return fmt.Errorf("Refusing symlink purge audit log: %s", name)
			}
			if !m.Mode.IsRegular() || m.UID != uid || m.Nlink != 1 || m.Mode&(os.ModePerm|os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0600 {
				return fmt.Errorf("Unsafe or hard-linked purge audit log file: %s", name)
			}
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if m, err := stateAnchor.lstatChild(logName); err == nil {
		if m.Size+int64(len(line)+1) > purgeLogRotateBytes {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := stateAnchor.root.Rename(logName, backupName); err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := stateAnchor.file.Sync(); err != nil {
				return err
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := stateAnchor.root.OpenFile(logName, os.O_WRONLY|os.O_CREATE|os.O_APPEND|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if testAppendPurgeAuditLogHook != nil {
		testAppendPurgeAuditLogHook("before-fstat")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	held, err := f.Stat()
	if err != nil {
		return err
	}
	if testAppendPurgeAuditLogHook != nil {
		testAppendPurgeAuditLogHook("after-fstat")
	}
	hm, err := fileMetadata(held)
	if err != nil || !hm.Mode.IsRegular() || hm.UID != uid || hm.Nlink != 1 || hm.Mode&(os.ModePerm|os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0600 {
		return fmt.Errorf("Unsafe or hard-linked purge audit log file after open: %s", logName)
	}
	payload := append(bytes.Clone(line), '\n')
	for len(payload) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, werr := f.Write(payload)
		if werr != nil {
			return werr
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		payload = payload[n:]
	}
	if testAppendPurgeAuditLogHook != nil {
		testAppendPurgeAuditLogHook("before-file-sync")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if testAppendPurgeAuditLogHook != nil {
		testAppendPurgeAuditLogHook("before-dir-sync")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return stateAnchor.file.Sync()
}

func darwinPathAliases(p string) []string {
	aliases := []string{p}
	if runtime.GOOS != "darwin" {
		return aliases
	}
	if strings.HasPrefix(p, "/private/") {
		stripped := strings.TrimPrefix(p, "/private")
		if strings.HasPrefix(stripped, "/var/") || stripped == "/var" ||
			strings.HasPrefix(stripped, "/tmp/") || stripped == "/tmp" ||
			strings.HasPrefix(stripped, "/etc/") || stripped == "/etc" {
			aliases = append(aliases, stripped)
		}
	} else if strings.HasPrefix(p, "/var/") || p == "/var" ||
		strings.HasPrefix(p, "/tmp/") || p == "/tmp" ||
		strings.HasPrefix(p, "/etc/") || p == "/etc" {
		aliases = append(aliases, "/private"+p)
	}
	return aliases
}

func (s lsofSnapshot) inUse(kind, bundlePath string, targets []PurgeTargetSpec, identities map[dirIdentity]bool) bool {
	// 1. Live (dev, ino) match across every target entry and directory descendant.
	for id := range identities {
		if s.devInos[id] || s.devInos[dirIdentity{dev: uint64(uint32(id.dev)), ino: id.ino}] {
			return true
		}
	}
	for _, t := range targets {
		if s.devInos[dirIdentity{dev: t.Dev, ino: t.Ino}] || s.devInos[dirIdentity{dev: uint64(uint32(t.Dev)), ino: t.Ino}] {
			return true
		}
	}
	// 2. Canonical path boundary match (with macOS /var <-> /private/var aliasing).
	for _, p := range s.openPaths {
		for _, alias := range darwinPathAliases(p) {
			if kind == "directory" {
				if pathmatch.Contains(bundlePath, alias) {
					return true
				}
				continue
			}
			for _, t := range targets {
				if pathmatch.Equal(t.SourcePath, alias) || pathmatch.Contains(t.SourcePath, alias) {
					return true
				}
			}
		}
	}
	// 3. Conservative refusal if an escaped lsof path (containing \x.., etc.)
	// lives inside the target or shares the target's parent directory where
	// lexical comparison cannot prove safety.
	for _, rawEsc := range s.escapedPaths {
		idx := strings.IndexByte(rawEsc, '\\')
		if idx <= 0 {
			continue
		}
		prefix := rawEsc[:idx]
		prefixDir := filepath.Dir(prefix)
		if strings.HasSuffix(prefix, "/") {
			prefixDir = filepath.Clean(prefix)
		}
		for _, alias := range darwinPathAliases(prefixDir) {
			if kind == "directory" {
				if pathmatch.Contains(bundlePath, alias) || pathmatch.Contains(alias, bundlePath) && pathmatch.Equal(filepath.Dir(bundlePath), alias) {
					return true
				}
			} else {
				for _, t := range targets {
					if pathmatch.Equal(t.ParentPath, alias) || pathmatch.Contains(bundlePath, alias) {
						return true
					}
				}
			}
		}
	}
	return false
}

func openFreshMemberParent(parentPath string, matchedRoot rootSpec, c config, protectedRoots []string, targetUID uint32) (*dirAnchor, error) {
	blocked := collectPurgeBlockedDirIDs(protectedRoots)
	wantRootID, err := openVerifiedPurgeRoot(matchedRoot.path, targetUID, c.sharedTemp, blocked)
	if err != nil {
		return nil, err
	}
	return openAnchoredPurgeParent(parentPath, matchedRoot, wantRootID, blocked, targetUID, c.sharedTemp)
}

func lstatAnchoredFileInfo(anchor *dirAnchor, name string) (os.FileInfo, error) {
	if anchor == nil || anchor.root == nil {
		return nil, ErrStateUnavailable
	}
	return anchor.root.Lstat(name)
}

const maxGitAliasLstatBudget = 4096

// verifyTrackedAliasesInRepo checks Git-tracked paths and their ancestor
// directory prefixes against planIdentities via descriptor-anchored no-follow
// Lstat whenever Unicode/non-ASCII bytes appear in either the tracked index or
// target paths (catching APFS NFC/NFD aliases cleanly). Fails closed if the
// budget is exceeded or an ambiguous symlink/error is encountered.
func verifyTrackedAliasesInRepo(ctx context.Context, liveRepo string, trackedSet map[string]bool, planIdentities map[dirIdentity]bool, anyTargetNonASCII bool) error {
	if len(trackedSet) == 0 || len(planIdentities) == 0 {
		return nil
	}
	var anchor *dirAnchor
	defer func() {
		if anchor != nil {
			anchor.Close()
		}
	}()
	checked := map[string]bool{}
	budget := maxGitAliasLstatBudget

	lstatRel := func(rel string) (dirIdentity, bool, error) {
		if anchor == nil {
			opened, err := openAnchoredDir(liveRepo)
			if err != nil {
				return dirIdentity{}, false, err
			}
			anchor = opened
		}
		segs := strings.Split(rel, "/")
		cur := anchor.root
		var openedRoots []*os.Root
		defer func() {
			for i := len(openedRoots) - 1; i >= 0; i-- {
				openedRoots[i].Close()
			}
		}()
		for i, seg := range segs {
			if !singleCleanName(seg) {
				return dirIdentity{}, false, errBundleChanged
			}
			info, err := cur.Lstat(seg)
			if err != nil {
				if os.IsNotExist(err) {
					return dirIdentity{}, false, nil
				}
				return dirIdentity{}, false, err
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return dirIdentity{}, false, errTargetSymlink
			}
			if i == len(segs)-1 {
				m, merr := fileMetadata(info)
				if merr != nil {
					return dirIdentity{}, false, merr
				}
				return dirIdentity{dev: m.Dev, ino: m.Ino}, true, nil
			}
			if !info.IsDir() {
				return dirIdentity{}, false, nil
			}
			next, _, serr := stepAnchoredChild(cur, seg)
			if serr != nil {
				return dirIdentity{}, false, serr
			}
			openedRoots = append(openedRoots, next)
			cur = next
		}
		return dirIdentity{}, false, nil
	}

	for trackedPath := range trackedSet {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !anyTargetNonASCII && !hasNonASCIIBytes(trackedPath) {
			continue
		}
		cleanRel := strings.Trim(trackedPath, "/")
		if cleanRel == "" {
			continue
		}
		segs := strings.Split(cleanRel, "/")
		prefix := ""
		for _, seg := range segs {
			if prefix == "" {
				prefix = seg
			} else {
				prefix += "/" + seg
			}
			if checked[prefix] {
				continue
			}
			checked[prefix] = true
			budget--
			if budget < 0 {
				return fmt.Errorf("Git Unicode/APFS alias verification budget exceeded")
			}
			id, exists, err := lstatRel(prefix)
			if err != nil {
				return err
			}
			if exists && planIdentities[id] {
				return fmt.Errorf("tracked path %q shares live (dev, ino) with purge target", trackedPath)
			}
		}
	}
	return nil
}
