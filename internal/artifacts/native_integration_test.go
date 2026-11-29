//go:build darwin || linux

package artifacts

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Explicitly opt in with the exact native binary built from this candidate.
// This never scans default roots or reads the user's artifact configuration.
func TestNativeCollectorAttachment(t *testing.T) {
	if os.Getenv("AID_TEST_ARTIFACT_NATIVE") != "1" {
		t.Skip("NOT RUN: set AID_TEST_ARTIFACT_NATIVE=1 and AID_TEST_ARTIFACT_BINARY to the candidate native executable")
	}
	binary := os.Getenv("AID_TEST_ARTIFACT_BINARY")
	if !trustedTool(binary) {
		t.Fatal("NOT RUN: explicit candidate native executable is missing or unsafe")
	}
	data, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	base := syntheticDirectory(t)
	executable, collector := nativeRelease(t, base, "native-integration")
	if err := os.WriteFile(collector, data, 0700); err != nil {
		t.Fatal(err)
	}
	if toolFor(executable) != collector {
		t.Fatal("native sibling did not attach")
	}
	home, roots, state, tools := filepath.Join(base, "home"), filepath.Join(base, "candidates"), filepath.Join(base, "state"), filepath.Join(base, "tools")
	for _, dir := range []string{home, roots, state, tools, filepath.Join(roots, "task"), filepath.Join(roots, ".git"), filepath.Join(roots, ".git", "objects")} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(roots, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0600); err != nil {
		t.Fatal(err)
	}
	candidate := filepath.Join(roots, "task", "evidence.sql")
	payload := []byte("authored candidate bytes must remain unchanged")
	if err := os.WriteFile(candidate, payload, 0600); err != nil {
		t.Fatal(err)
	}
	// Fixed synthetic Git fails conservatively. There is no Python on PATH,
	// no host Git configuration, and nearest-repository discovery stops here.
	if err := os.WriteFile(filepath.Join(tools, "git"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	configFile := filepath.Join(base, "roots.json")
	profile, err := json.Marshal(map[string]any{"schema": "agent-artifacts.roots/v1", "roots": []any{map[string]any{"path": roots, "mode": "bundles", "max_depth": 8}}, "max_files": 100, "max_seconds": 10})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configFile, profile, 0600); err != nil {
		t.Fatal(err)
	}
	environment := []string{"HOME=" + home, "TMPDIR=" + base, "PATH=" + tools, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := runCommandEnvironment(ctx, collector, []string{"version"}, environment); err != nil {
		t.Fatal("native metadata command failed", err)
	}
	service := New(Config{StateDirectory: state, ConfigFile: configFile, Tool: toolFor(executable), environment: environment})
	defer service.Close()
	if view := service.View(); !view.CanScan || view.Status != "missing" {
		t.Fatal("native availability with Git and without Python failed", view)
	}
	if _, err := service.StartScan(); err != nil {
		t.Fatal(err)
	}
	service.mu.Lock()
	done := service.done
	service.mu.Unlock()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("native scan did not finish")
	}
	view := service.View()
	if view.Status != "ok" || view.Scan.State != "idle" || view.Scan.Error != nil || !bytes.Contains(view.Inventory, []byte("evidence.sql")) {
		t.Fatal("native scan did not publish compatible inventory", view.Status, view.Scan, string(view.Inventory))
	}
	for _, name := range []string{"inventory.json", "decisions.json", "report.html"} {
		info, err := os.Lstat(filepath.Join(state, name))
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
			t.Fatal("native private publication missing or unsafe", name, err)
		}
	}
	if after, err := os.ReadFile(candidate); err != nil || !bytes.Equal(payload, after) {
		t.Fatal("native scan modified candidate bytes", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".config")); !os.IsNotExist(err) {
		t.Fatal("explicit profile scan initialized a default home profile")
	}
}
