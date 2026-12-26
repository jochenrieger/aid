//go:build darwin

package production

import (
	"context"
	"errors"
	"net"
	"syscall"
	"time"
)

// This is an existence probe only. No operator path sends a signal to a
// supervisor or a project process; only its owned hold helper can be killed.
func nativeProcessExists(pid int) bool {
	if pid <= 0 {
		return false
	}
	e := syscall.Kill(pid, 0)
	return e == nil || e == syscall.EPERM
}

// probePortAddress checks whether a loopback port has no active listener.
// After launchd boots out a socket-activated job, accepted connections closed by
// the dashboard can remain in TIME_WAIT under launchd's privileged credentials
// for 2*MSL, causing a non-root bind to return EADDRINUSE even though nothing
// is listening and launchd can immediately rebind the port. A loopback dial
// distinguishes a real listener from leftover TIME_WAIT entries.
func probePortAddress(ctx context.Context, addr string) bool {
	var lc net.ListenConfig
	l, err := lc.Listen(ctx, "tcp4", addr)
	if err == nil {
		return l.Close() == nil
	}
	if !errors.Is(err, syscall.EADDRINUSE) {
		return false
	}
	d := net.Dialer{Timeout: 250 * time.Millisecond}
	c, dialErr := d.DialContext(ctx, "tcp4", addr)
	if dialErr == nil {
		_ = c.Close()
		return false
	}
	return errors.Is(dialErr, syscall.ECONNREFUSED)
}
