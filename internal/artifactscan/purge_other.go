//go:build !darwin && !linux

package artifactscan

import (
	"context"
	"os"
	"time"
)

type dirIdentity struct {
	dev uint64
	ino uint64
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

type lsofSnapshot struct {
	startedAt time.Time
	fetchedAt time.Time
	openPaths []string
}

func (lsofSnapshot) inUse(string, string, []PurgeTargetSpec, map[dirIdentity]bool) bool {
	return false
}

type verifiedPurgePlan struct {
	bundleKind         string
	bundlePath         string
	targets            []PurgeTargetSpec
	anchors            []*dirAnchor
	identities         map[dirIdentity]bool
	expectedDirMembers map[string]expectedMemberMeta
	newestNS           int64
}

func (p *verifiedPurgePlan) Close() {}

func trashAtomicRenameSupported() bool { return false }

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

func (s *TrashSink) MoveToTrash(context.Context, PurgeTargetSpec) (string, error) {
	return "", ErrAtomicRenameUnsupported
}

func runSystemLsof(context.Context, uint32) ([]byte, error) {
	return nil, ErrPurgeUnavailable
}

func parseLsofOutput([]byte, time.Time, time.Time) (lsofSnapshot, error) {
	return lsofSnapshot{}, ErrPurgeUnavailable
}

func verifyGitLockfiles(string, uint32) error {
	return ErrPurgeUnavailable
}

func verifyLiveBundleFilesystem(context.Context, object, string, rootSpec, config, []string, uint32, func(string)) (*verifiedPurgePlan, string, string) {
	return nil, "purge-unavailable", "reversible purge is unavailable on this platform"
}

func appendPurgeAuditLog(context.Context, *dirAnchor, uint32, []byte) error {
	return ErrPurgeUnavailable
}

func findNearestLiveGitRepo(context.Context, string) (string, error) {
	return "", ErrPurgeUnavailable
}

func statPathIdentity(string) (dirIdentity, bool, error) {
	return dirIdentity{}, false, ErrPurgeUnavailable
}

func verifyTrackedAliasesInRepo(context.Context, string, map[string]bool, map[dirIdentity]bool, bool) error {
	return ErrPurgeUnavailable
}

func openFreshMemberParent(string, rootSpec, config, []string, uint32) (*dirAnchor, error) {
	return nil, ErrPurgeUnavailable
}

func lstatAnchoredFileInfo(*dirAnchor, string) (os.FileInfo, error) {
	return nil, ErrPurgeUnavailable
}

func mapFilesystemErr(err error) (string, string) {
	return "purge-unavailable", "reversible purge is unavailable on this platform"
}
