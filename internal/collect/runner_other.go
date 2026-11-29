//go:build !darwin

package collect

import (
	"os"
	"os/exec"
	"time"
)

// Other operating systems run fixtures only. Live command groups/metrics are
// deliberately unsupported rather than pretending to provide macOS semantics.
func configureCommand(cmd *exec.Cmd)                            {}
func terminateCommand(cmd *exec.Cmd, grace time.Duration) error { return cmd.Process.Kill() }
func cleanupCommand(cmd *exec.Cmd) (bool, error)                { return false, nil }
func childRSS(state *os.ProcessState) (int64, string)           { return 0, "unavailable" }
func ReadParentMetrics() ParentMetrics                          { return ParentMetrics{PeakRSSUnit: "unavailable"} }
