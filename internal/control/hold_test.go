//go:build unix

package control

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The lock proof of plan 022 (units 2 to 4, section 6): a hold keeps every
// supervisor out, a running supervisor makes the hold busy, and a state
// directory without the lock file gains nothing.
func TestHoldIsTheSupervisorsSingletonLock(t *testing.T) {
	h := newHarness(t)
	if _, err := Hold(h.stateDir); !errors.Is(err, ErrHoldMissing) {
		t.Fatalf("hold before any supervisor: %v", err)
	}
	if _, err := os.Lstat(ControlDirectory(h.stateDir)); !os.IsNotExist(err) {
		t.Fatalf("hold created the control directory: %v", err)
	}

	first := h.supervise()
	if _, err := Hold(h.stateDir); !errors.Is(err, ErrHoldBusy) {
		t.Fatalf("hold while a supervisor runs: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	held, err := Hold(h.stateDir)
	if err != nil {
		t.Fatalf("hold after the supervisor ended: %v", err)
	}
	if _, err = NewSupervisor(first.config); err == nil || !strings.Contains(err.Error(), "already-running") {
		t.Fatalf("a supervisor started while held: %v", err)
	}
	held.Close()
	h.supervise().Close()

	// An unsafe lock file is neither missing nor busy.
	lock := filepath.Join(ControlDirectory(h.stateDir), lockName)
	if err = os.Chmod(lock, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err = Hold(h.stateDir); err == nil || errors.Is(err, ErrHoldMissing) || errors.Is(err, ErrHoldBusy) {
		t.Fatalf("hold on an unsafe lock: %v", err)
	}
	if err = os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if _, err = Hold(h.stateDir); !errors.Is(err, ErrHoldMissing) {
		t.Fatalf("hold without the lock file: %v", err)
	}
	if _, err = os.Lstat(lock); !os.IsNotExist(err) {
		t.Fatal("hold created the lock file")
	}
}
