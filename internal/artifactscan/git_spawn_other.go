//go:build !linux && !(darwin && cgo)

package artifactscan

import (
	"context"
	"errors"
	"os"
)

var errAnchoredGitUnavailable = errors.New("descriptor-anchored Git execution is unavailable on this build")

func anchoredGitSupported() bool { return false }

func spawnGitInDir(ctx context.Context, repoDir *os.File, executable, repository string, args, env []string, input []byte) (gitResult, error) {
	if repoDir != nil {
		// Fail closed rather than running a pathname-based -C fallback that can
		// race against a concurrent directory swap.
		return gitResult{}, errAnchoredGitUnavailable
	}
	return spawnGitByPath(ctx, executable, repository, args, env, input)
}
