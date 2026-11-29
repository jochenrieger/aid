package collect

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

func cleanupCommand(cmd *exec.Cmd) (bool, error) {
	err := terminateCommand(cmd, 250*time.Millisecond)
	if errors.Is(err, os.ErrProcessDone) {
		return false, nil
	}
	return true, err
}

func configureCommand(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }
func terminateCommand(cmd *exec.Cmd, grace time.Duration) error {
	if cmd.Process == nil {
		return os.ErrProcessDone
	}
	pid := cmd.Process.Pid
	// Only a group created by this runner is addressed, never a name or PID scan.
	err := syscall.Kill(-pid, syscall.SIGTERM)
	if err == syscall.ESRCH {
		return os.ErrProcessDone
	}
	if err != nil {
		return err
	}
	if grace > 0 {
		deadline := time.Now().Add(grace)
		const poll = 10 * time.Millisecond
		for {
			if syscall.Kill(-pid, 0) == syscall.ESRCH {
				return nil
			}
			remaining := time.Until(deadline)
			if remaining <= 0 {
				break
			}
			time.Sleep(min(poll, remaining))
		}
	}
	err = syscall.Kill(-pid, syscall.SIGKILL)
	if err == syscall.ESRCH {
		return nil
	}
	return err
}
func childRSS(state *os.ProcessState) (int64, string) {
	if usage, ok := state.SysUsage().(*syscall.Rusage); ok {
		return usage.Maxrss, "bytes"
	}
	return 0, "unavailable"
}
func ReadParentMetrics() ParentMetrics {
	var usage syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &usage) != nil {
		return ParentMetrics{PeakRSSUnit: "unavailable"}
	}
	return ParentMetrics{UserCPU: time.Duration(usage.Utime.Sec)*time.Second + time.Duration(usage.Utime.Usec)*time.Microsecond, SystemCPU: time.Duration(usage.Stime.Sec)*time.Second + time.Duration(usage.Stime.Usec)*time.Microsecond, PeakRSS: usage.Maxrss, PeakRSSUnit: "bytes"}
}
