package collect

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const MaxStdout = 8 << 20
const MaxStderr = 32 << 10

type Binary struct {
	Path         string
	ResolvedPath string
}

func ResolveBinary(name string) (Binary, error) {
	invocation, err := exec.LookPath(name)
	if err != nil {
		return Binary{}, errors.New("executable-unavailable")
	}
	invocation, err = filepath.Abs(invocation)
	if err != nil {
		return Binary{}, errors.New("executable-path-invalid")
	}
	resolved, err := filepath.EvalSymlinks(invocation)
	if err != nil {
		return Binary{}, errors.New("executable-path-invalid")
	}
	return Binary{Path: invocation, ResolvedPath: resolved}, nil
}

type Command struct {
	Binary  Binary
	Args    []string
	Timeout time.Duration
}
type CommandResult struct {
	Stdout []byte
	// Stderr is private parser input only. Never put it in diagnostics or logs.
	Stderr      []byte
	ExitCode    int
	Code        string
	Duration    time.Duration
	UserCPU     time.Duration
	SystemCPU   time.Duration
	PeakRSS     int64
	PeakRSSUnit string
}
type CommandRunner interface {
	Run(context.Context, Command) CommandResult
}
type RunnerMetrics struct {
	SpawnCount      uint64
	Failures        uint64
	Duration        time.Duration
	UserCPU         time.Duration
	SystemCPU       time.Duration
	MaxChildPeakRSS int64
	PeakRSSUnit     string
}
type ParentMetrics struct {
	UserCPU     time.Duration
	SystemCPU   time.Duration
	PeakRSS     int64
	PeakRSSUnit string
}

type Runner struct {
	environment []string
	mu          sync.Mutex
	metrics     RunnerMetrics
}

// NewRunner passes exactly HOME, PATH, LC_ALL and TZ. Overrides of Docker or
// DDEV configuration are intentionally absent because those sources are disabled.
func NewRunner() *Runner {
	return &Runner{environment: []string{"HOME=" + os.Getenv("HOME"), "PATH=" + os.Getenv("PATH"), "LC_ALL=C", "TZ=UTC"}}
}
func (r *Runner) Metrics() RunnerMetrics { r.mu.Lock(); defer r.mu.Unlock(); return r.metrics }

type boundedOutput struct {
	mu       sync.Mutex
	data     []byte
	limit    int
	exceeded bool
	cancel   context.CancelFunc
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	remaining := b.limit - len(b.data)
	if len(p) > remaining {
		b.data = append(b.data, p[:remaining]...)
		b.exceeded = true
		b.cancel()
		return len(p), nil
	}
	b.data = append(b.data, p...)
	return len(p), nil
}
func (b *boundedOutput) result() ([]byte, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.data...), b.exceeded
}

func (r *Runner) Run(ctx context.Context, command Command) CommandResult {
	result := CommandResult{ExitCode: -1}
	if !filepath.IsAbs(command.Binary.Path) || command.Binary.ResolvedPath == "" {
		result.Code = "executable-path-invalid"
		return result
	}
	// The disabled source cannot accidentally acquire an execution path through
	// the generic runner. This also guards symlink aliases resolved to ddev.
	if strings.EqualFold(filepath.Base(command.Binary.Path), "ddev") || strings.EqualFold(filepath.Base(command.Binary.ResolvedPath), "ddev") {
		result.Code = "disabled-unsafe-side-effects"
		return result
	}
	if ctx.Err() != nil {
		result.Code = "command-canceled"
		return result
	}
	timeout := command.Timeout
	if timeout <= 0 || timeout > 15*time.Second {
		timeout = 4 * time.Second
	}
	bounded, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(bounded, command.Binary.Path, command.Args...)
	cmd.Env = append([]string(nil), r.environment...)
	cmd.WaitDelay = 500 * time.Millisecond
	configureCommand(cmd)
	var canceled atomic.Int32
	cmd.Cancel = func() error {
		if errors.Is(bounded.Err(), context.DeadlineExceeded) {
			canceled.Store(1)
		} else {
			canceled.Store(2)
		}
		return terminateCommand(cmd, 250*time.Millisecond)
	}
	stdout := &boundedOutput{limit: MaxStdout, cancel: cancel}
	stderr := &boundedOutput{limit: MaxStderr, cancel: cancel}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	start := time.Now()
	err := cmd.Start()
	if err != nil {
		result.Code = "executable-unavailable"
		result.Duration = time.Since(start)
		return result
	}
	r.mu.Lock()
	r.metrics.SpawnCount++
	r.mu.Unlock()
	err = cmd.Wait()
	// Wait can hide ErrWaitDelay behind ExitError, and closed child stdio gives
	// no pipe-wait error at all. Always check the owned Darwin group after the
	// leader is reaped. Other platforms must not signal a reaped/reused PID.
	descendants, cleanupErr := cleanupCommand(cmd)
	result.Duration = time.Since(start)
	var stdoutLimit, stderrLimit bool
	result.Stdout, stdoutLimit = stdout.result()
	result.Stderr, stderrLimit = stderr.result()
	if cmd.ProcessState != nil {
		result.ExitCode = cmd.ProcessState.ExitCode()
		result.UserCPU = cmd.ProcessState.UserTime()
		result.SystemCPU = cmd.ProcessState.SystemTime()
		result.PeakRSS, result.PeakRSSUnit = childRSS(cmd.ProcessState)
	}
	switch {
	case stdoutLimit:
		result.Code = "stdout-limit"
	case stderrLimit:
		result.Code = "stderr-limit"
	case canceled.Load() == 1:
		result.Code = "command-timeout"
	case canceled.Load() != 0:
		result.Code = "command-canceled"
	case errors.Is(err, exec.ErrWaitDelay):
		result.Code = "pipe-wait-limit"
	case cleanupErr != nil:
		result.Code = "owned-group-cleanup-failed"
	case descendants:
		result.Code = "owned-descendant-terminated"
	case err != nil:
		result.Code = "command-exit"
	}
	r.mu.Lock()
	r.metrics.Duration += result.Duration
	r.metrics.UserCPU += result.UserCPU
	r.metrics.SystemCPU += result.SystemCPU
	r.metrics.PeakRSSUnit = result.PeakRSSUnit
	if result.PeakRSS > r.metrics.MaxChildPeakRSS {
		r.metrics.MaxChildPeakRSS = result.PeakRSS
	}
	if result.Code != "" {
		r.metrics.Failures++
	}
	r.mu.Unlock()
	return result
}
