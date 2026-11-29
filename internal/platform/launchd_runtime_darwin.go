//go:build darwin && cgo

package platform

import (
	"context"
	"github.com/jochenrieger/aid/internal/collect"
)

// Construction is lazy. Only an explicitly scheduled Read/VerifiedUID opts in.
func NewSystemLaunchdRuntimeInspector(runner collect.CommandRunner) LaunchdRuntimeInspector {
	return NewLaunchdRuntimeInspector(LaunchdRuntimeConfig{Runner: runner, Resolve: collect.ResolveBinary, Account: func(ctx context.Context) (int64, int64, error) {
		if err := ctx.Err(); err != nil {
			return 0, 0, err
		}
		account, err := currentDefinitionAccount()
		return account.uid, account.euid, err
	}})
}
