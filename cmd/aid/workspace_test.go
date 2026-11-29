package main

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jochenrieger/aid/internal/api"
)

func TestWorkspaceCommandUsageAndHelp(t *testing.T) {
	var out, errout bytes.Buffer
	if code := run(context.Background(), []string{"workspace", "--help"}, environment{}, &out, &errout); code != exitDone || !strings.Contains(out.String(), "usage: aid workspace") {
		t.Fatalf("workspace --help: code=%d out=%q err=%q", code, out.String(), errout.String())
	}
	out.Reset()
	errout.Reset()
	if code := run(context.Background(), []string{"workspace"}, environment{}, &out, &errout); code != exitUsage {
		t.Fatalf("workspace no args: code=%d", code)
	}
	out.Reset()
	errout.Reset()
	if code := run(context.Background(), []string{"workspace", "unknown"}, environment{}, &out, &errout); code != exitUsage {
		t.Fatalf("workspace unknown subcommand: code=%d", code)
	}
}

func TestWorkspaceAddListRemoveAgainstRunningDashboard(t *testing.T) {
	// Uses a fixture-mode Application to test the CLI -> mutual HMAC bootstrap ->
	// session claim -> setup API -> logout flow on an ephemeral loopback port.
	stateDir := t.TempDir()
	if err := os.Chmod(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	app, err := api.NewApplication(api.ApplicationConfig{
		Port:           0,
		StateDirectory: stateDir,
		Fixture:        "healthy",
		Assets:         fstest.MapFS{"index.html": {Data: []byte("ok")}},
	})
	if err != nil {
		t.Fatalf("NewApplication: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- app.Run(ctx) }()
	defer func() {
		cancel()
		<-done
	}()

	_, portStr, err := net.SplitHostPort(strings.TrimPrefix(app.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}

	var out, errout bytes.Buffer
	code := run(context.Background(), []string{"workspace", "list", "--port", strconv.Itoa(port), "--state-dir", stateDir}, environment{}, &out, &errout)
	if code != exitDone || !strings.Contains(out.String(), "No workspace folders registered") {
		t.Fatalf("workspace list empty: code=%d out=%q err=%q", code, out.String(), errout.String())
	}

	// Verify session roundtrip works without error even on a refused path in fixture mode.
	out.Reset()
	errout.Reset()
	fakeDir := filepath.Join(t.TempDir(), "projects")
	code = run(context.Background(), []string{"workspace", "add", fakeDir, "--port", strconv.Itoa(port), "--state-dir", stateDir}, environment{}, &out, &errout)
	if code != exitFailed || !strings.Contains(errout.String(), "folder refused") {
		t.Fatalf("expected clean refusal in fixture mode, got code=%d out=%q err=%q", code, out.String(), errout.String())
	}
}

func TestReorderFlagsFirstPreservesDashDashDelimiter(t *testing.T) {
	got := reorderFlagsFirst([]string{"--port", "3149", "--", "-leading-dash-dir"})
	want := []string{"--port", "3149", "--", "-leading-dash-dir"}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("reorderFlagsFirst lost delimiter: got=%q want=%q", got, want)
	}
	got2 := reorderFlagsFirst([]string{"/tmp/dir", "--port=3149"})
	want2 := []string{"--port=3149", "/tmp/dir"}
	if strings.Join(got2, "\x00") != strings.Join(want2, "\x00") {
		t.Fatalf("reorderFlagsFirst failed: got=%q want=%q", got2, want2)
	}
	got3 := reorderFlagsFirst([]string{"/tmp/dir", "--"})
	want3 := []string{"--", "/tmp/dir"}
	if strings.Join(got3, "\x00") != strings.Join(want3, "\x00") {
		t.Fatalf("reorderFlagsFirst trailing -- failed: got=%q want=%q", got3, want3)
	}
}
