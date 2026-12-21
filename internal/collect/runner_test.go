package collect

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestOwnedCommandHelper(t *testing.T) {
	index := -1
	for i, arg := range os.Args {
		if arg == "aid-owned-helper" {
			index = i
			break
		}
	}
	if index < 0 {
		return
	}
	mode := os.Args[index+1]
	switch mode {
	case "arguments":
		fmt.Print(strings.Join(os.Args[index+2:], "|"))
	case "environment":
		for _, value := range os.Environ() {
			fmt.Println(strings.SplitN(value, "=", 2)[0])
		}
	case "stdout":
		os.Stdout.Write(bytes.Repeat([]byte("x"), MaxStdout+4096))
	case "stderr":
		os.Stderr.Write(bytes.Repeat([]byte("x"), MaxStderr+4096))
	case "hang":
		time.Sleep(time.Hour)
	case "nonzero":
		os.Exit(7)
	case "child":
		cmd := exec.Command(os.Args[0], "-test.run=TestOwnedCommandHelper", "--", "aid-owned-helper", "hang")
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if cmd.Start() != nil {
			os.Exit(8)
		}
		fmt.Println(cmd.Process.Pid)
		cmd.Wait()
	case "pipe-child", "nonzero-pipe-child", "closed-child", "nonzero-closed-child":
		cmd := exec.Command(os.Args[0], "-test.run=TestOwnedCommandHelper", "--", "aid-owned-helper", "hang")
		if mode == "pipe-child" || mode == "nonzero-pipe-child" {
			cmd.Stdout = os.Stdout
			cmd.Stderr = os.Stderr
		}
		if cmd.Start() != nil {
			os.Exit(8)
		}
		fmt.Println(cmd.Process.Pid)
		if strings.HasPrefix(mode, "nonzero-") {
			os.Exit(1)
		}
	}
	os.Exit(0)
}

func helperCommand(t *testing.T, mode string, args ...string) Command {
	t.Helper()
	binary, err := ResolveBinary(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	// The race runtime deliberately delays test-binary exit by about one second.
	return Command{Binary: binary, Args: append([]string{"-test.run=TestOwnedCommandHelper", "--", "aid-owned-helper", mode}, args...), Timeout: 4 * time.Second}
}
func TestRunnerExactArgumentsEnvironmentAndMetrics(t *testing.T) {
	runner := NewRunner()
	result := runner.Run(context.Background(), helperCommand(t, "arguments", "a; echo forbidden", "$(literal)", "with spaces"))
	if result.Code != "" || string(result.Stdout) != "a; echo forbidden|$(literal)|with spaces" {
		t.Fatal(result.Code, string(result.Stdout))
	}
	result = runner.Run(context.Background(), helperCommand(t, "environment"))
	fields := strings.Fields(string(result.Stdout))
	if result.Code != "" || len(fields) != 4 {
		t.Fatal(result.Code, fields)
	}
	wanted := map[string]bool{"HOME": true, "PATH": true, "LC_ALL": true, "TZ": true}
	for _, field := range fields {
		if !wanted[field] {
			t.Fatal("unexpected environment key", field)
		}
	}
	result = runner.Run(context.Background(), helperCommand(t, "nonzero"))
	if result.Code != "command-exit" || result.ExitCode != 7 {
		t.Fatal(result)
	}
	metrics := runner.Metrics()
	if metrics.SpawnCount != 3 || metrics.Failures != 1 || metrics.Duration <= 0 {
		t.Fatal(metrics)
	}
	if runtime.GOOS == "darwin" && (metrics.PeakRSSUnit != "bytes" || metrics.MaxChildPeakRSS <= 0 || ReadParentMetrics().PeakRSSUnit != "bytes") {
		t.Fatal(metrics)
	}
}
func TestRunnerBoundsDeadlineAndForbiddenSource(t *testing.T) {
	runner := NewRunner()
	for _, mode := range []string{"stdout", "stderr", "hang"} {
		command := helperCommand(t, mode)
		// Only the hanging command is meant to meet its deadline. The other two
		// must be stopped by their output limit, so they keep the helper's roomy
		// deadline: a slow machine needs longer than 100 ms to start the helper.
		if mode == "hang" {
			command.Timeout = 100 * time.Millisecond
		}
		result := runner.Run(context.Background(), command)
		wanted := map[string]string{"stdout": "stdout-limit", "stderr": "stderr-limit", "hang": "command-timeout"}[mode]
		if result.Code != wanted || len(result.Stdout) > MaxStdout || len(result.Stderr) > MaxStderr || result.Duration >= 4*time.Second {
			t.Fatalf("%s: code=%s bytes=%d/%d duration=%s", mode, result.Code, len(result.Stdout), len(result.Stderr), result.Duration)
		}
	}
	result := runner.Run(context.Background(), Command{Binary: Binary{Path: "/fixture/ddev", ResolvedPath: "/fixture/ddev"}, Args: []string{"list"}})
	if result.Code != "disabled-unsafe-side-effects" || runner.Metrics().SpawnCount != 3 {
		t.Fatal(result.Code, runner.Metrics())
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if result := runner.Run(ctx, helperCommand(t, "hang")); result.Code != "command-canceled" || runner.Metrics().SpawnCount != 3 {
		t.Fatal(result.Code)
	}
}

func TestOwnedProcessGroupCancellationAndPipeWait(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("owned process groups are macOS-only")
	}
	for _, mode := range []string{"child", "pipe-child", "nonzero-pipe-child", "closed-child", "nonzero-closed-child"} {
		t.Run(mode, func(t *testing.T) {
			runner := NewRunner()
			command := helperCommand(t, mode)
			if mode == "child" {
				command.Timeout = 300 * time.Millisecond
			}
			result := runner.Run(context.Background(), command)
			pid, err := strconv.Atoi(strings.TrimSpace(string(result.Stdout)))
			if err != nil {
				t.Fatal("owned child PID missing")
			}
			// Register cleanup before any assertions on the runner's result, including
			// cases where a regression leaves the exact owned descendant alive.
			t.Cleanup(func() { cleanupOwnedChild(pid) })
			if mode == "child" && result.Code != "command-timeout" {
				t.Fatal(result.Code)
			}
			if mode == "pipe-child" && result.Code != "pipe-wait-limit" {
				t.Fatal(result.Code)
			}
			if mode != "child" && mode != "pipe-child" && result.Code != "owned-descendant-terminated" {
				t.Fatal("descendant output treated as clean:", result.Code)
			}
			if strings.HasPrefix(mode, "nonzero-") && result.ExitCode != 1 {
				t.Fatal("nonzero leader exit lost")
			}
			if !ownedChildStopped(pid, time.Second) {
				t.Fatalf("owned child %d survived group cleanup", pid)
			}
		})
	}
}
