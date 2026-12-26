//go:build darwin || linux

package artifacts

import (
	"context"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestPrivateOpenRefusesSwappedSymlinkAndFIFO(t *testing.T) {
	for _, fifo := range []bool{false, true} {
		dir := syntheticDirectory(t)
		writeInventory(t, dir, fullInventory(t))
		info, err := inspectInventory(dir)
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.Join(dir, "inventory.json")
		if err = os.Rename(name, filepath.Join(dir, "original.json")); err != nil {
			t.Fatal(err)
		}
		if fifo {
			err = syscall.Mkfifo(name, 0600)
		} else {
			err = os.Symlink(filepath.Join(dir, "original.json"), name)
		}
		if err != nil {
			t.Fatal(err)
		}
		// This open must finish without a FIFO peer and must read no bytes.
		if data, err := readInventory(dir, info); err == nil || data != nil {
			t.Fatal("swapped nonregular inventory was read")
		}
	}
}

// This child is the test binary itself, never the artifact collector. It
// models an owned atomic temp file and either handles or ignores Interrupt.
func TestArtifactSyntheticScanProcess(t *testing.T) {
	dir := os.Getenv("AID_ARTIFACT_TEST_CHILD_DIRECTORY")
	if dir == "" {
		return
	}
	if err := os.WriteFile(filepath.Join(dir, "owned-temp"), []byte("synthetic"), 0600); err != nil {
		os.Exit(2)
	}
	interrupts := make(chan os.Signal, 1)
	if os.Getenv("AID_ARTIFACT_TEST_CHILD_IGNORE") == "yes" {
		signal.Ignore(os.Interrupt)
	} else {
		signal.Notify(interrupts, os.Interrupt)
	}
	if err := os.WriteFile(filepath.Join(dir, "ready"), nil, 0600); err != nil {
		os.Exit(2)
	}
	select {
	case <-interrupts:
		if os.Remove(filepath.Join(dir, "owned-temp")) != nil {
			os.Exit(2)
		}
		os.Exit(0)
	case <-time.After(5 * time.Second):
		os.Exit(2)
	}
}

func TestRunCommandInterruptAndWaitDelayEscalation(t *testing.T) {
	for _, ignore := range []bool{false, true} {
		t.Run(map[bool]string{false: "graceful", true: "escalated"}[ignore], func(t *testing.T) {
			dir := syntheticDirectory(t)
			t.Setenv("AID_ARTIFACT_TEST_CHILD_DIRECTORY", dir)
			t.Setenv("AID_ARTIFACT_TEST_CHILD_IGNORE", "no")
			if ignore {
				t.Setenv("AID_ARTIFACT_TEST_CHILD_IGNORE", "yes")
			}
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- runCommand(ctx, exe, []string{"-test.run=^TestArtifactSyntheticScanProcess$"}) }()
			readyDeadline := time.NewTimer(3 * time.Second)
			defer readyDeadline.Stop()
			ticker := time.NewTicker(5 * time.Millisecond)
			defer ticker.Stop()
		waiting:
			for {
				select {
				case <-ticker.C:
					if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
						break waiting
					}
				case err := <-done:
					t.Fatalf("synthetic child exited before ready: %v", err)
				case <-readyDeadline.C:
					cancel()
					<-done
					t.Fatal("synthetic child not ready")
				}
			}
			started := time.Now()
			cancel()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("cancelled command reported success")
				}
			case <-time.After(3 * time.Second):
				t.Fatal("cancelled command did not finish")
			}
			_, err = os.Stat(filepath.Join(dir, "owned-temp"))
			if ignore {
				if err != nil || time.Since(started) < time.Second {
					t.Fatal("unresponsive child was not killed after WaitDelay")
				}
			} else if !os.IsNotExist(err) {
				t.Fatal("Interrupt did not allow owned temp cleanup")
			}
		})
	}
}

func TestFailedScanReportsTheCollectorsExplanation(t *testing.T) {
	long := strings.Repeat("x", 600)
	for name, c := range map[string]struct{ stderr, want string }{
		"size limit":     {"agent-artifacts: JSON size limit exceeded in inventory.json. Add exclusions\n", "JSON size limit exceeded in inventory.json. Add exclusions"},
		"unsafe text":    {"warning\nagent-artifacts: Cannot read \x1b[31ma\xffb\u202ec\nnext\n", "Cannot read [31ma b c"},
		"long":           {strings.Repeat("noise\n", 5000) + "agent-artifacts: " + long + "\n", long[:500] + "..."},
		"not for people": {"panic: private agent-artifacts: detail\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			config := syntheticConfig(t)
			output := filepath.Join(config.StateDirectory, "stderr")
			if err := os.WriteFile(output, []byte(c.stderr), 0600); err != nil {
				t.Fatal(err)
			}
			config.run = func(ctx context.Context, _ string, _ []string) error {
				return runCommandEnvironment(ctx, "/bin/sh", []string{"-c", `/bin/cat "$1" >&2; exit 1`, "sh", output}, nil)
			}
			s := New(config)
			defer s.Close()
			if _, err := s.StartScan(); err != nil {
				t.Fatal(err)
			}
			s.mu.Lock()
			done := s.done
			s.mu.Unlock()
			<-done
			scan := s.View().Scan
			if scan.State != "failed" || scan.Error == nil || *scan.Error != "scan-failed" || scan.Detail != c.want {
				t.Fatalf("%+v", scan)
			}
		})
	}
}

func TestScannerChecksNativeExecutableAndConfig(t *testing.T) {
	for _, unsafe := range []string{"missing-tool", "symlink-tool", "writable-tool", "nonexecutable-tool", "writable-parent", "symlink-config"} {
		t.Run(unsafe, func(t *testing.T) {
			config := syntheticConfig(t)
			if !trustedTool(config.Tool) {
				t.Fatal("synthetic trusted tool refused")
			}
			switch unsafe {
			case "missing-tool":
				os.Remove(config.Tool)
			case "symlink-tool":
				os.Rename(config.Tool, config.Tool+".original")
				if err := os.Symlink(config.Tool+".original", config.Tool); err != nil {
					t.Fatal(err)
				}
			case "writable-tool":
				os.Chmod(config.Tool, 0770)
			case "nonexecutable-tool":
				os.Chmod(config.Tool, 0600)
			case "writable-parent":
				os.Chmod(filepath.Dir(config.Tool), 0770)
			case "symlink-config":
				os.Rename(config.ConfigFile, config.ConfigFile+".original")
				if err := os.Symlink(config.ConfigFile+".original", config.ConfigFile); err != nil {
					t.Fatal(err)
				}
			}
			s := New(config)
			defer s.Close()
			if s.View().CanScan {
				t.Fatal("unsafe scanner was enabled")
			}
			if _, err := s.StartScan(); err == nil {
				t.Fatal("unsafe scanner was launched")
			}
		})
	}
}

func TestServiceCloseJoinsOwnedCollector(t *testing.T) {
	config := syntheticConfig(t)
	dir := syntheticDirectory(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	config.run = func(ctx context.Context, _ string, _ []string) error {
		return runCommandEnvironment(ctx, exe, []string{"-test.run=^TestArtifactSyntheticScanProcess$"}, []string{
			"AID_ARTIFACT_TEST_CHILD_DIRECTORY=" + dir,
		})
	}
	service := New(config)
	defer service.Close()
	if _, err := service.StartScan(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("owned child did not become ready")
		}
		time.Sleep(5 * time.Millisecond)
	}
	service.Close()
	if _, err := os.Stat(filepath.Join(dir, "owned-temp")); !os.IsNotExist(err) {
		t.Fatal("Close returned before the child cleaned its owned temporary file")
	}
	if scan := service.View().Scan; scan.Error == nil || *scan.Error != "scan-cancelled" {
		t.Fatal("Close did not record cancellation", scan)
	}
}

// Ownership is checked with the same native stat evidence used by trustedTool;
// no root/chown operation is needed to model another account's file.
type artifactOwnerInfo struct {
	os.FileInfo
	stat syscall.Stat_t
}

func (i artifactOwnerInfo) Sys() any { return &i.stat }

func TestNativeCollectorRequiresCurrentOwner(t *testing.T) {
	config := syntheticConfig(t)
	info, err := os.Lstat(config.Tool)
	if err != nil {
		t.Fatal(err)
	}
	stat := *info.Sys().(*syscall.Stat_t)
	if !owned(artifactOwnerInfo{info, stat}) || !trustedTool(config.Tool) {
		t.Fatal("current owner's native collector refused")
	}
	stat.Uid++
	if owned(artifactOwnerInfo{info, stat}) {
		t.Fatal("foreign collector owner accepted")
	}
}
