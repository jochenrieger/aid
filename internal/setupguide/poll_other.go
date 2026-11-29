//go:build !darwin

package setupguide

import (
	"context"
	"os"
)

func waitFileReadable(ctx context.Context, _ *os.File) (bool, error) {
	if err := ctx.Err(); err != nil {
		return true, err
	}
	return false, nil
}
