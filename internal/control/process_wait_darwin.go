package control

import (
	"errors"
	"syscall"
)

// Register while the leader is unreaped. The kernel notification is tied
// to that process, while Wait4 and signalling remain serialized by c.mu.
func (c *systemChild) waitExitEvent() bool {
	syscall.ForkLock.RLock()
	fd, err := syscall.Kqueue()
	if err == nil {
		syscall.CloseOnExec(fd)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return false
	}
	defer syscall.Close(fd)
	c.mu.Lock()
	c.reap()
	if c.reaped {
		c.mu.Unlock()
		return true
	}
	var event syscall.Kevent_t
	syscall.SetKevent(&event, c.pid, syscall.EVFILT_PROC, syscall.EV_ADD|syscall.EV_ONESHOT)
	event.Fflags = syscall.NOTE_EXIT
	_, err = syscall.Kevent(fd, []syscall.Kevent_t{event}, nil, nil)
	c.mu.Unlock()
	if err != nil {
		return false
	}
	for {
		n, err := syscall.Kevent(fd, nil, []syscall.Kevent_t{event}, nil)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil || n != 1 {
			return false
		}
		c.mu.Lock()
		c.reap()
		done := c.reaped
		c.mu.Unlock()
		return done
	}
}
