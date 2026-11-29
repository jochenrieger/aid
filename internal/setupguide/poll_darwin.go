//go:build darwin

package setupguide

import (
	"context"
	"errors"
	"os"
	"syscall"
)

// waitFileReadable blocks until f is readable or ctx is cancelled, using
// Darwin kqueue (no FD_SETSIZE ceiling) without leaving a blocked read
// goroutine behind on cancellation.
func waitFileReadable(ctx context.Context, f *os.File) (bool, error) {
	if err := ctx.Err(); err != nil {
		return true, err
	}
	if info, err := f.Stat(); err == nil && info.Mode().IsRegular() {
		// Regular files never block on Read; return immediately so EOF is observed.
		return true, ctx.Err()
	}
	kq, err := syscall.Kqueue()
	if err != nil {
		return false, nil
	}
	defer syscall.Close(kq)

	cr, cw, err := os.Pipe()
	if err != nil {
		return false, nil
	}
	done := make(chan struct{})
	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		select {
		case <-ctx.Done():
			_ = cw.Close()
		case <-done:
		}
	}()
	defer func() {
		close(done)
		<-watcherDone
		_ = cw.Close()
		_ = cr.Close()
	}()

	rawInput, err := f.SyscallConn()
	if err != nil {
		return false, nil
	}
	rawCancel, err := cr.SyscallConn()
	if err != nil {
		return false, nil
	}

	var handled bool
	var waitErr error
	ctrlErr := rawInput.Control(func(inFD uintptr) {
		cancelErr := rawCancel.Control(func(cancelFD uintptr) {
			changes := []syscall.Kevent_t{
				{Ident: uint64(inFD), Filter: syscall.EVFILT_READ, Flags: syscall.EV_ADD},
				{Ident: uint64(cancelFD), Filter: syscall.EVFILT_READ, Flags: syscall.EV_ADD},
			}
			var events [2]syscall.Kevent_t
			registered := false
			for {
				var ch []syscall.Kevent_t
				if !registered {
					ch = changes
				}
				n, err := syscall.Kevent(kq, ch, events[:], nil)
				if errors.Is(err, syscall.EINTR) {
					if ctx.Err() != nil {
						handled = true
						waitErr = ctx.Err()
						return
					}
					continue
				}
				if err != nil {
					return
				}
				registered = true
				for i := 0; i < n; i++ {
					if events[i].Flags&syscall.EV_ERROR != 0 {
						// Unsupported descriptor type (for example /dev/null).
						if events[i].Ident == uint64(inFD) {
							return
						}
						continue
					}
				}
				handled = true
				if ctx.Err() != nil {
					waitErr = ctx.Err()
				}
				return
			}
		})
		if cancelErr != nil {
			handled = false
		}
	})
	if ctrlErr != nil {
		return false, nil
	}
	return handled, waitErr
}
