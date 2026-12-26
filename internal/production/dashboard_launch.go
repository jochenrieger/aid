package production

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jochenrieger/aid/internal/state"
)

func (s Spec) definitionMode() os.FileMode {
	if s.Version == 4 {
		return 0600
	}
	return 0644
}

func (p Layout) dashboardEntry() string {
	return filepath.Join(p.Runtime, "definitions", "dashboard")
}

// The link selects the launcher. The private plist selects the entire serve
// command, so even a crash between renames cannot mix two releases' settings.
func (o *Operator) pointDashboard(s Spec) error {
	link := o.Host.Paths.dashboardEntry()
	target := s.Binary(Dashboard)
	if old, err := os.Readlink(link); err == nil {
		if old == target {
			return nil
		}
	} else if !os.IsNotExist(err) {
		return refusal("dashboard entry is not a symlink")
	}
	dir := filepath.Dir(link)
	tmp, err := os.MkdirTemp(dir, ".dashboard-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	next := filepath.Join(tmp, "entry")
	if err := os.Symlink(target, next); err != nil {
		return err
	}
	defer os.Remove(next)
	if err := os.Rename(next, link); err != nil {
		return err
	}
	return syncDir(dir)
}

// LaunchDashboard runs in the launchd job before socket activation. Exec
// retains the job identity and gives the dashboard its clean environment.
func LaunchDashboard() error {
	h, err := NewSystem()
	if err != nil {
		return err
	}
	o := Operator{Host: h}
	s, _, err := o.readDefinition(Dashboard, h.Paths.Definition(Dashboard))
	if err != nil || s.Version != 4 || !privateDirectory(h.Paths.Runtime, h.Account.UID) {
		return refusal("invalid dashboard launch definition")
	}
	if err := o.validateEnvironmentIdentity(s.Env); err != nil {
		return err
	}
	// Activation verifies the immutable release. Recheck the execution path
	// on respawn without rehashing the entire bundle in a crash loop.
	binary := s.Binary(Dashboard)
	for _, dir := range []string{h.Paths.Releases(), s.Release, filepath.Dir(binary)} {
		if !privateDirectory(dir, h.Account.UID) {
			return refusal("unsafe dashboard release directory")
		}
	}
	if err := o.trustBinary(binary); err != nil {
		return err
	}
	info, err := os.Lstat(binary)
	if err != nil || !safeBundleFileMode(info.Mode().Perm(), true, true) {
		return refusal("unsafe dashboard executable mode")
	}
	if err := os.Chdir(s.Release); err != nil {
		return err
	}
	args := serveArguments(Dashboard, s)
	return syscall.Exec(args[0], args, nil)
}

func (o *Operator) dashboardTarget() string {
	return "gui/" + itoa(o.Host.Account.UID) + "/" + Dashboard.Label()
}

// A serving dashboard must forget pending saves before the port is released.
// Kill only a silent v4 process by job label, leaving its socket with launchd.
func (o *Operator) stopDashboard(ctx context.Context, s Spec, recovering bool) error {
	file := filepath.Join(s.State, state.BrowserSessionsName)
	if !recovering && s.Version < 4 && !exists(file) {
		// Older releases without persistent sign-in have no revoke-all endpoint.
		return o.launch(ctx, "bootout", Dashboard)
	}
	lock, err := state.LockLedger(s.State)
	switch {
	case err == nil:
		defer lock.Close()
	case errors.Is(err, state.ErrStateDirectoryInUse):
		revoked := o.revokeLiveSessions(ctx, s)
		if revoked && !recovering {
			break
		}
		if !recovering && o.health(ctx, s.effectivePort()) != nil {
			return refusal("could not revoke live browser sessions; dashboard remains loaded")
		}
		// Unready targets and legacy jobs must exit before their last disk
		// write can be cleared. No replacement may start until that succeeds.
		if recovering || s.Version < 4 {
			if err := o.launch(ctx, "bootout", Dashboard); err != nil {
				return err
			}
			return o.clearStoppedSessions(ctx, s, false)
		}
		return o.clearStoppedSessions(ctx, s, true)
	case errors.Is(err, state.ErrInstanceLockMissing), errors.Is(err, state.ErrStateDirectoryMissing):
	default:
		return refusal("dashboard state is unsafe; browser sessions were not revoked")
	}
	if err := o.deleteSessions(s); err != nil {
		return err
	}
	return o.launch(ctx, "bootout", Dashboard)
}

func (o *Operator) revokeLiveSessions(ctx context.Context, s Spec) bool {
	return o.Host.RevokeAll != nil && o.Host.RevokeAll(ctx, s.effectivePort(), s.State) == nil
}

// A long-running process can respawn immediately and reclaim the lock.
// One more kill within the throttle interval leaves time to acquire it.
// Keep the lock through bootout to prevent another save.
func (o *Operator) clearStoppedSessions(ctx context.Context, s Spec, stillLoaded bool) error {
	kills := 0
	var lock *state.LedgerLock
	ok, err := o.wait(ctx, 10*time.Second, func() (bool, error) {
		var err error
		lock, err = state.LockLedger(s.State)
		if errors.Is(err, state.ErrInstanceLockMissing) || errors.Is(err, state.ErrStateDirectoryMissing) {
			return true, nil
		}
		if !errors.Is(err, state.ErrStateDirectoryInUse) {
			return err == nil, err
		}
		if stillLoaded && kills < 2 {
			if kills > 0 && o.health(ctx, s.effectivePort()) != nil {
				if !o.revokeLiveSessions(ctx, s) {
					return false, refusal("could not revoke live browser sessions; dashboard remains loaded")
				}
				return true, nil
			}
			r := o.command(ctx, "/bin/launchctl", "kill", "SIGKILL", o.dashboardTarget())
			if !success(r) && !jobAbsent(r) {
				return false, commandFailure("launchctl kill of silent dashboard", r)
			}
			kills++
		}
		return false, nil
	})
	if err != nil {
		return err
	}
	if !ok {
		return refusal("cannot lock dashboard state to revoke browser sessions")
	}
	if lock != nil {
		defer lock.Close()
	}
	if err := o.deleteSessions(s); err != nil {
		return err
	}
	if stillLoaded {
		return o.launch(ctx, "bootout", Dashboard)
	}
	return nil
}

func (o *Operator) deleteSessions(s Spec) error {
	file := filepath.Join(s.State, state.BrowserSessionsName)
	if exists(file) {
		if _, err := readOptional(file, state.BrowserSessionsSizeLimit, o.Host.Account.UID, 0600); err != nil || os.Remove(file) != nil || syncDir(s.State) != nil {
			return refusal("could not remove browser sessions")
		}
	}
	return nil
}

func kickstartPID(output string) (string, error) {
	pid := strings.TrimPrefix(strings.TrimSpace(output), "service spawned with pid: ")
	n, err := strconv.ParseUint(pid, 10, 31)
	if err != nil || n == 0 {
		return "", refusal("kickstart did not identify the new dashboard")
	}
	return strconv.FormatUint(n, 10), nil
}

// start returns the identity required for readiness: the previous control
// epoch, or the new PID reported by launchctl for this exact kickstart.
func (o *Operator) start(ctx context.Context, j Job, s Spec, keepSocket bool, epoch string) (string, error) {
	if s.Version == 4 {
		if err := o.pointDashboard(s); err != nil {
			return "", err
		}
	}
	if !keepSocket {
		if j == Dashboard && s.Version < 4 {
			// Legacy v3 binds as non-root and cannot bind over launchd's
			// privileged TIME_WAIT entries (2*MSL = 30s on macOS). Wait so
			// rollback or recovery binds on first start rather than hitting
			// v3's 60s throttle interval; bootstrap anyway if the wait expires.
			_, _ = o.wait(ctx, 35*time.Second, func() (bool, error) { return o.probePortBind(ctx, s.effectivePort()), nil })
		}
		return epoch, o.launch(ctx, "bootstrap", j)
	}
	r := o.command(ctx, "/bin/launchctl", "kickstart", "-k", "-p", o.dashboardTarget())
	if jobAbsent(r) {
		// The on-disk plist outlived its registration. The port was free.
		if err := o.clearStoppedSessions(ctx, s, false); err != nil {
			return "", err
		}
		return "", o.launch(ctx, "bootstrap", Dashboard)
	}
	if !success(r) {
		return "", commandFailure("launchctl kickstart of dashboard", r)
	}
	pid, err := kickstartPID(r.Stdout)
	if err != nil {
		return "", err
	}
	o.log("dashboard: kickstart (pid %s)", pid)
	return pid, nil
}
