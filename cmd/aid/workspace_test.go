package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jochenrieger/aid/internal/api"
	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/state"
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

func TestRevokeAllAgainstRunningDashboard(t *testing.T) {
	stateDir := t.TempDir()
	if err := os.Chmod(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	app, err := api.NewApplication(api.ApplicationConfig{StateDirectory: stateDir, Fixture: "healthy", Assets: fstest.MapFS{"index.html": {Data: []byte("ok")}}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- app.Run(ctx) }()
	defer func() {
		cancel()
		<-done
	}()
	_, portStr, _ := net.SplitHostPort(strings.TrimPrefix(app.URL, "http://"))
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}
	session, err := openVerifiedDashboardSession(ctx, port, stateDir)
	if err != nil {
		t.Fatal(err)
	}
	status := func() int {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, session.origin+"/api/v1/snapshot", nil)
		req.Header.Set("Cookie", session.cookie)
		req.Header.Set("X-AID-Session", session.sessionKey)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if got := status(); got != http.StatusOK {
		t.Fatalf("signed-in request: %d", got)
	}
	if err := requestRevokeAll(ctx, port, strings.Repeat("w", 43), nil); err == nil || status() != http.StatusOK {
		t.Fatal("a wrong token signed browsers out")
	}
	if err := systemRevokeAll(ctx, port, stateDir); err != nil {
		t.Fatal(err)
	}
	if got := status(); got != http.StatusUnauthorized {
		t.Fatalf("request after --revoke-all: %d", got)
	}
}

// The session file is written in live mode only, so this serves the API over a
// real private state directory without the collectors of a live dashboard.
func TestRevokeAllEmptiesTheSavedSessions(t *testing.T) {
	if !state.NamesPersistent() {
		t.Skip("sessions are saved on darwin only")
	}
	stateDir := filepath.Join(t.TempDir(), "state")
	private, err := state.Open(stateDir, "")
	if err != nil {
		t.Fatal(err)
	}
	defer private.Close()
	sessions, err := state.OpenBrowserSessions(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	handler, err := api.New(api.Config{
		Store:     collect.NewStore(model.Host{ID: private.HostID}, "fixture", "test", nil, time.Now(), nil),
		Sessions:  sessions,
		Token:     private.Token,
		Authority: listener.Addr().String(),
		Assets:    fstest.MapFS{"index.html": {Data: []byte("ok")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler}
	go server.Serve(listener)
	defer server.Close()
	ctx, port, origin := context.Background(), listener.Addr().(*net.TCPAddr).Port, "http://"+listener.Addr().String()

	signInURL, err := systemBootstrapURL(ctx, port, stateDir)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	exchange, err := client.Get(signInURL)
	if err != nil {
		t.Fatal(err)
	}
	exchange.Body.Close()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	point, err := key.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]string{
		"claim":     strings.TrimPrefix(exchange.Header.Get("Location"), "/#aid-claim="),
		"publicKey": base64.RawURLEncoding.EncodeToString(point),
	})
	claim, _ := http.NewRequest(http.MethodPost, origin+"/api/v1/auth/claim", bytes.NewReader(body))
	claim.Header.Set("Origin", origin)
	claim.Header.Set("Content-Type", "application/json")
	claim.AddCookie(exchange.Cookies()[0])
	claimed, err := client.Do(claim)
	if err != nil {
		t.Fatal(err)
	}
	claimed.Body.Close()
	saved := func() int {
		data, err := os.ReadFile(filepath.Join(stateDir, state.BrowserSessionsName))
		var document struct {
			Sessions []json.RawMessage `json:"sessions"`
		}
		if err != nil || json.Unmarshal(data, &document) != nil {
			t.Fatalf("session file: %v %q", err, data)
		}
		return len(document.Sessions)
	}
	if claimed.StatusCode != http.StatusOK || saved() != 1 {
		t.Fatalf("enrolling: HTTP %d, %d saved", claimed.StatusCode, saved())
	}

	file := filepath.Join(stateDir, state.BrowserSessionsName)
	if err := os.Chmod(file, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := systemRevokeAll(ctx, port, stateDir); err == nil || !strings.Contains(err.Error(), "permissions of browser-sessions.json") {
		t.Fatalf("unsafe file: %v", err)
	}
	if err := os.Chmod(file, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := systemRevokeAll(ctx, port, stateDir); err != nil || saved() != 0 {
		t.Fatalf("revoke-all: %v, %d saved", err, saved())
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
