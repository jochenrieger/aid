//go:build !darwin

package production

import "context"

func nativeProcessExists(int) bool { return true }

func probePortAddress(ctx context.Context, addr string) bool {
	return probePortBindAddress(ctx, addr)
}
