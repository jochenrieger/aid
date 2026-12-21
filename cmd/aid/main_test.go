package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/jochenrieger/aid/internal/buildinfo"
	"github.com/jochenrieger/aid/internal/prerequisites"
	"github.com/jochenrieger/aid/internal/production"
	"github.com/jochenrieger/aid/internal/setupguide"
)

const home = "/Users/example"

func synthetic(installed bool) *prerequisites.Synthetic {
	dir := prerequisites.Entry{Kind: prerequisites.Directory, Perm: 0755, Owner: 501, OwnerKnown: true}
	host := &prerequisites.Synthetic{
		GOOS: "darwin", GOARCH: "arm64", Version: "26.0",
		User: prerequisites.Account{UID: 501, Home: home},
		Env:  map[string]string{"PATH": "/usr/bin:/bin"},
		Entries: map[string]prerequisites.Entry{
			"/Users": dir, home: dir, home + "/Library": dir, home + "/Library/Application Support": dir, home + "/Library/LaunchAgents": dir,
		},
	}
	if installed {
		file := prerequisites.Entry{Kind: prerequisites.Regular, Perm: 0600, Owner: 501, OwnerKnown: true}
		state := home + "/Library/Application Support/ai-dashboard"
		host.Entries[state] = prerequisites.Entry{Kind: prerequisites.Directory, Perm: 0700, Owner: 501, OwnerKnown: true}
		host.Entries[state+"/auth.token"] = file
		host.Entries[home+"/Library/LaunchAgents/local.aid.dashboard.plist"] = file
		host.Entries[home+"/Library/LaunchAgents/local.aid.control.plist"] = file
	}
	return host
}

// testEnvironment never reaches the real host, operator or browser.
func testEnvironment(host prerequisites.Host, opened *[]string) environment {
	return environment{host: host, operator: setupguide.Unavailable(), input: strings.NewReader(""),
		opener: func(_ context.Context, url string) error { *opened = append(*opened, url); return nil }}
}

func execute(env environment, args ...string) (int, string, string) {
	var out, errout bytes.Buffer
	code := run(context.Background(), args, env, &out, &errout)
	return code, out.String(), errout.String()
}

func TestUsageErrorsExitTwoAndRunNothing(t *testing.T) {
	for _, args := range [][]string{
		nil, {"unknown"}, {"version", "extra"}, {"doctor", "extra"}, {"doctor", "--capability", "contributor"},
		{"doctor", "--capability", "everything"}, {"doctor", "--fix"}, {"setup", "--bundle", "relative/dir"},
		{"setup", "--bundle", "/a/../b"}, {"setup", "now"},
	} {
		host := synthetic(false)
		var opened []string
		code, out, errout := execute(testEnvironment(host, &opened), args...)
		if code != exitUsage || out != "" || !strings.Contains(errout, "usage: aid setup") {
			t.Fatal(args, code, out, errout)
		}
		if len(host.Probed) != 0 || len(opened) != 0 {
			t.Fatal("a usage error ran a check or opened the page", args)
		}
	}
}

func TestVersionAndDeferredCommands(t *testing.T) {
	var opened []string
	env := testEnvironment(synthetic(false), &opened)
	if code, out, _ := execute(env, "version"); code != exitDone || out != buildinfo.Read().Label()+"\n" {
		t.Fatal(code, out)
	}
	for _, args := range [][]string{{"service", "install", "--source", "--path", "/synthetic/bin"}, {"service", "status"}, {"release", "prepare", "--output", "/tmp/x"}} {
		code, out, errout := execute(env, args...)
		if code != exitFailed || out != "" || !strings.Contains(errout, "Nothing was changed") {
			t.Fatal(args, code, errout)
		}
	}
}

func TestDoctorJSONAndExitStatus(t *testing.T) {
	var opened []string
	code, out, _ := execute(testEnvironment(synthetic(false), &opened), "doctor", "--json")
	var report struct {
		Schema string `json:"schema"`
		Checks []struct {
			ID, State string
		} `json:"checks"`
	}
	if code != exitFailed || json.Unmarshal([]byte(out), &report) != nil || report.Schema != "aid.doctor/1" || len(report.Checks) != 8 {
		t.Fatal("a fresh Mac's doctor report", code, out)
	}
	code, out, _ = execute(testEnvironment(synthetic(true), &opened), "doctor", "--capability", "core", "--capability", "ddev", "--capability", "core")
	if code != exitDone || !strings.Contains(out, "nothing was changed") || !strings.Contains(out, "Needs setup  DDEV") || strings.Contains(out, "Python") {
		t.Fatal("optional absence blocked or the selection was ignored", code, out)
	}
	if len(opened) != 0 {
		t.Fatal("doctor opened the page")
	}
}

func TestSetupStopsWithoutAnOperatorAndOpensOnlyWhenInstalled(t *testing.T) {
	var opened []string
	code, out, errout := execute(testEnvironment(synthetic(false), &opened), "setup")
	if code != exitFailed || !strings.Contains(out, "Step 1 of 3") || len(opened) != 0 {
		t.Fatal(code, out, errout)
	}
	code, out, _ = execute(testEnvironment(synthetic(true), &opened), "setup")
	if code != exitDone || len(opened) != 1 || !strings.Contains(out, "Token file: "+home) {
		t.Fatal(code, out, opened)
	}
	opened = nil
	if code, _, _ = execute(testEnvironment(synthetic(true), &opened), "setup", "--no-open"); code != exitDone || len(opened) != 0 {
		t.Fatal("--no-open opened the page")
	}
}

func TestDoctorRefusesUnsafeTokenMetadata(t *testing.T) {
	host := synthetic(true)
	host.Entries[home+"/Library/Application Support/ai-dashboard/auth.token"] = prerequisites.Entry{Kind: prerequisites.Regular, Perm: 0644, OwnerKnown: true, Owner: 501}
	var opened []string
	code, out, _ := execute(testEnvironment(host, &opened), "doctor", "--capability", "core")
	if code != exitFailed || !strings.Contains(out, "token metadata is unsafe") || !strings.Contains(out, "never repairs the token") || len(opened) != 0 {
		t.Fatal(code, out, opened)
	}
}

func TestNativeServiceDispatchAndUsageAreInjected(t *testing.T) {
	var opened []string
	env := testEnvironment(synthetic(false), &opened)
	calls := 0
	env.service = func(_ context.Context, o production.Options, out io.Writer) error {
		calls++
		if o.Command == "update" {
			return errors.New("synthetic activation failure")
		}
		return nil
	}
	for _, args := range [][]string{
		{"service", "install", "--path", "/synthetic/bin"},
		{"service", "install", "--source", "--bundle", "/synthetic/bundle", "--path", "/synthetic/bin"},
		{"service", "install", "--source", "--path", "/synthetic/bin", "--catalogue-mode", "bundled"},
		{"service", "update"}, {"service", "restart"}, {"service", "remove", "dashboard"},
		{"service", "update", "control", "--source", "--no-tailscale"},
	} {
		if code, _, _ := execute(env, args...); code != exitUsage || calls != 0 {
			t.Fatal(args, code, calls)
		}
	}
	for _, args := range [][]string{{"service", "status", "--json"}, {"service", "install", "--source", "--path", "/synthetic/bin"}, {"service", "rollback", "dashboard"}} {
		if code, _, errout := execute(env, args...); code != exitDone {
			t.Fatal(code, errout)
		}
	}
	if calls != 3 {
		t.Fatal(calls)
	}
	if code, _, errout := execute(env, "service", "update", "dashboard", "--bundle", "/synthetic/bundle"); code != exitFailed || !strings.Contains(errout, "synthetic activation failure") {
		t.Fatal(code, errout)
	}
	before := calls
	if code, _, errout := execute(env, "service", "apply-setup", "--setup-revision", "1"); code != exitUsage || calls != before {
		t.Fatal(code, errout, calls)
	}
	if code, _, errout := execute(env, "service", "apply-setup", "--revision", "1"); code != exitDone || calls != before+1 {
		t.Fatal(code, errout, calls)
	}
}
func TestGuideCallsTheSameNativeOperatorWithExplicitNoneTopology(t *testing.T) {
	var got production.Options
	g := guideOperator{path: "/synthetic/bin", out: io.Discard, service: func(_ context.Context, o production.Options, _ io.Writer) error { got = o; return nil }}
	if err := g.Install(context.Background(), setupguide.InstallRequest{Bundle: "/synthetic/bundle"}); err != nil {
		t.Fatal(err)
	}
	if got.Command != "install" || got.Bundle != "/synthetic/bundle" || got.Source || got.Mode != "none" || !got.PathSet || got.Path != "/synthetic/bin" {
		t.Fatal(got)
	}
}

func TestReleasePrepareHasExactFixedShapeAndInjectedHost(t *testing.T) {
	var opened []string
	env := testEnvironment(synthetic(false), &opened)
	calls := 0
	env.prepare = func(_ context.Context, output string, out io.Writer) error {
		calls++
		if output != "/synthetic/output" {
			t.Fatal(output)
		}
		return nil
	}
	for _, args := range [][]string{
		{"release"}, {"release", "prepare"}, {"release", "prepare", "--output"},
		{"release", "prepare", "--output", "relative"},
		{"release", "prepare", "--output", "/a/../b"},
		{"release", "prepare", "--output", "/a//b"},
		{"release", "prepare", "--output", "/a/./b"},
		{"release", "prepare", "--output", "/"},
		{"release", "prepare", "--output", "/synthetic/output", "extra"},
		{"release", "prepare", "--output", "/synthetic/output", "--arch", "amd64"},
		{"release", "prepare", "--output", "/synthetic/output", "--output", "/other"},
		{"release", "prepare", "--source"}, {"release", "other", "--output", "/synthetic/output"},
		{"release", "prepare", "--output", "/bad\npath"},
	} {
		if code, _, _ := execute(env, args...); code != exitUsage || calls != 0 {
			t.Fatal("release usage reached host", args, code, calls)
		}
	}
	for i, args := range [][]string{
		{"release", "prepare", "--output", "/synthetic/output"},
		{"release", "prepare", "--output=/synthetic/output"},
		{"release", "prepare", "--output", "/synthetic/output/"},
		{"release", "prepare", "--output=/synthetic/output/"},
	} {
		if code, _, errout := execute(env, args...); code != exitDone || calls != i+1 {
			t.Fatal(args, code, errout, calls)
		}
	}
	env.prepare = func(context.Context, string, io.Writer) error { return errors.New("synthetic failure") }
	if code, _, errout := execute(env, "release", "prepare", "--output", "/synthetic/output"); code != exitFailed || !strings.Contains(errout, "synthetic failure") {
		t.Fatal(code, errout)
	}
	if len(opened) != 0 {
		t.Fatal("prepare opened browser")
	}
}

func TestImmutableMetadataDoesNotReachAnyHost(t *testing.T) {
	for _, args := range [][]string{{"provenance"}, {"capabilities"}} {
		code, out, errout := execute(environment{}, args...)
		if code != exitDone || !json.Valid([]byte(out)) || errout != "" {
			t.Fatal(args, code, out, errout)
		}
	}
}

func TestHelpFlagsExitZeroToStdout(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--help"}, "Internal plumbing commands"},
		{[]string{"-h"}, "usage: aid setup"},
		{[]string{"doctor", "--help"}, "usage: aid doctor"},
		{[]string{"doctor", "-h"}, "usage: aid doctor"},
		{[]string{"setup", "--help"}, "usage: aid setup"},
		{[]string{"setup", "-h"}, "usage: aid setup"},
		{[]string{"service", "--help"}, "usage: aid service install"},
		{[]string{"service", "-h"}, "usage: aid service install"},
		{[]string{"service", "install", "--help"}, "usage: aid service install"},
		{[]string{"release", "--help"}, "usage: aid release prepare"},
		{[]string{"release", "prepare", "--help"}, "usage: aid release prepare"},
		{[]string{"release", "prepare", "-h"}, "usage: aid release prepare"},
		{[]string{"version", "--help"}, "usage: aid version"},
		{[]string{"provenance", "--help"}, "internal release verification plumbing"},
		{[]string{"capabilities", "-h"}, "internal release verification plumbing"},
	} {
		host := synthetic(false)
		var opened []string
		code, out, errout := execute(testEnvironment(host, &opened), tc.args...)
		if code != exitDone || errout != "" || !strings.Contains(out, tc.want) {
			t.Fatalf("args %v: code=%d out=%q errout=%q", tc.args, code, out, errout)
		}
		if len(host.Probed) != 0 || len(opened) != 0 {
			t.Fatalf("help ran probes or opened browser for %v", tc.args)
		}
	}
}

func TestServiceParseErrorsPrintSpecificDiagnosticBeforeUsage(t *testing.T) {
	var opened []string
	env := testEnvironment(synthetic(false), &opened)
	code, out, errout := execute(env, "service", "install", "--source", "--bundle", "/synthetic/bundle", "--path", "/usr/bin")
	if code != exitUsage || out != "" {
		t.Fatalf("code=%d out=%q errout=%q", code, out, errout)
	}
	errIdx := strings.Index(errout, "--source and --bundle cannot be used together")
	usageIdx := strings.Index(errout, "usage: aid service install")
	if errIdx < 0 || usageIdx < 0 || errIdx >= usageIdx {
		t.Fatalf("expected specific error before usage, got:\n%s", errout)
	}
}

func TestSetupNormalizesBundleTrailingSlashAndSanitizesPath(t *testing.T) {
	host := synthetic(false)
	host.Env["PATH"] = "relative/bin:/usr/bin:/bin"
	var got production.Options
	var opened []string
	var out, errout bytes.Buffer
	env := testEnvironment(host, &opened)
	env.interactive = true
	env.input = strings.NewReader("y\n")
	env.checkPath = func(raw string, includeCheckout bool) production.PathInspection {
		if includeCheckout {
			t.Fatal("bundle setup should not mark checkout as forbidden")
		}
		return production.PathInspection{
			Valid:     []string{"/usr/bin", "/bin"},
			Sanitized: "/usr/bin:/bin",
			Issues:    []production.PathIssue{{Entry: "relative/bin", Reason: "PATH entry is not absolute"}},
		}
	}
	env.operator = guideOperator{
		path: host.Env["PATH"],
		out:  &out,
		service: func(_ context.Context, o production.Options, _ io.Writer) error {
			got = o
			file := prerequisites.Entry{Kind: prerequisites.Regular, Perm: 0600, Owner: 501, OwnerKnown: true}
			state := home + "/Library/Application Support/ai-dashboard"
			host.Entries[state] = prerequisites.Entry{Kind: prerequisites.Directory, Perm: 0700, Owner: 501, OwnerKnown: true}
			host.Entries[state+"/auth.token"] = file
			host.Entries[home+"/Library/LaunchAgents/local.aid.dashboard.plist"] = file
			host.Entries[home+"/Library/LaunchAgents/local.aid.control.plist"] = file
			return nil
		},
	}
	code := run(context.Background(), []string{"setup", "--bundle", "/synthetic/bundle/", "--no-open", "--verbose"}, env, &out, &errout)
	if code != exitDone || errout.Len() != 0 || !strings.Contains(out.String(), "Setup walkthrough") {
		t.Fatalf("code=%d out=%q errout=%q", code, out.String(), errout.String())
	}
	if !strings.Contains(out.String(), "Declared PATH: /usr/bin:/bin") {
		t.Fatal(out.String())
	}
	if got.Bundle != "/synthetic/bundle" || got.Path != "/usr/bin:/bin" {
		t.Fatalf("unexpected operator options: %+v", got)
	}
}

func TestSetupWorkspaceFlags(t *testing.T) {
	var opened []string
	env := testEnvironment(synthetic(false), &opened)
	for _, args := range [][]string{{"--workspace="}, {"--workspace", "  "}, {"--workspace", "dir", "--workspace", "other"}} {
		code, _, msg := execute(env, append([]string{"setup"}, args...)...)
		if code != exitUsage || !strings.Contains(msg, "workspace") {
			t.Fatal(code, msg)
		}
	}
	code, help, _ := execute(env, "setup", "--help")
	if code != exitDone || !strings.Contains(help, "--workspace DIR") || !strings.Contains(help, "--verbose") {
		t.Fatal(code, help)
	}
}

func TestSetupRejectsAutomaticApply(t *testing.T) {
	var opened []string
	code, _, errout := execute(testEnvironment(synthetic(false), &opened), "setup", "--apply", "--yes")
	if code != exitUsage || !strings.Contains(errout, "asks you to confirm the exact change") {
		t.Fatalf("code=%d errout=%q", code, errout)
	}
}

func TestSetupRejectsEmptyAndRepeatedBundleFlags(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "empty equals", args: []string{"setup", "--bundle="}},
		{name: "empty arg", args: []string{"setup", "--bundle", ""}},
		{name: "root", args: []string{"setup", "--bundle", "/"}},
		{name: "repeated", args: []string{"setup", "--bundle", "/synthetic/a", "--bundle", "/synthetic/b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var opened []string
			var out, errout bytes.Buffer
			env := testEnvironment(synthetic(false), &opened)
			code := run(context.Background(), tc.args, env, &out, &errout)
			if code != exitUsage {
				t.Fatalf("args %v: code=%d want %d; out=%q errout=%q", tc.args, code, exitUsage, out.String(), errout.String())
			}
		})
	}
}

func TestOpenCommandUsesInstalledPortAndBootstrapURL(t *testing.T) {
	host := synthetic(true)
	dashPlist := home + "/Library/LaunchAgents/local.aid.dashboard.plist"
	host.Definitions = map[string][]string{
		dashPlist: {"/usr/bin/env", "-i", "PATH=/usr/bin", "/dashboard", "serve", "--port", "3145", "--state-dir", home + "/Library/Application Support/ai-dashboard"},
	}
	var gotPort int
	var gotState string
	var opened []string
	env := environment{
		host: host,
		bootstrap: func(_ context.Context, port int, stateDir string) (string, error) {
			gotPort = port
			gotState = stateDir
			return fmt.Sprintf("http://127.0.0.1:%d/auth/bootstrap?code=test-code", port), nil
		},
		opener: func(_ context.Context, u string) error {
			opened = append(opened, u)
			return nil
		},
	}
	var out, errout bytes.Buffer
	if code := run(context.Background(), []string{"open"}, env, &out, &errout); code != exitDone {
		t.Fatalf("aid open failed: code=%d stderr=%s", code, errout.String())
	}
	if gotPort != 3145 || gotState != "" {
		t.Fatalf("expected installed port 3145 and default state, got port=%d state=%q", gotPort, gotState)
	}
	if len(opened) != 1 || opened[0] != "http://127.0.0.1:3145/auth/bootstrap?code=test-code" {
		t.Fatalf("unexpected opened URL: %v", opened)
	}

	out.Reset()
	errout.Reset()
	opened = nil
	if code := run(context.Background(), []string{"open", "--port", "3149", "--no-open"}, env, &out, &errout); code != exitDone {
		t.Fatalf("aid open --no-open failed: code=%d stderr=%s", code, errout.String())
	}
	if len(opened) != 0 || strings.TrimSpace(out.String()) != "http://127.0.0.1:3149/auth/bootstrap?code=test-code" {
		t.Fatalf("unexpected --no-open result: opened=%v out=%q", opened, out.String())
	}
}

func TestRequestBootstrapURLExchangesTokenOverLoopback(t *testing.T) {
	var serverPort int
	badProof := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/auth/bootstrap" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "" {
			t.Errorf("aid open must never transmit permanent token in Authorization header")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var body struct {
			Nonce     string `json:"nonce"`
			Timestamp string `json:"timestamp"`
			Proof     string `json:"proof"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Nonce == "" || body.Timestamp == "" || body.Proof == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		authority := fmt.Sprintf("127.0.0.1:%d", serverPort)
		wantProof := base64.RawURLEncoding.EncodeToString(
			computeBootstrapProof("test-secret", "aid-auth-bootstrap-v1", authority, body.Nonce, body.Timestamp),
		)
		if body.Proof != wantProof {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		replyProof := base64.RawURLEncoding.EncodeToString(
			computeBootstrapProof("test-secret", "aid-auth-bootstrap-ok-v1", authority, body.Nonce, "one-time-xyz"),
		)
		if badProof {
			replyProof = base64.RawURLEncoding.EncodeToString(make([]byte, 32))
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"code":      "one-time-xyz",
			"expiresAt": "2026-11-25T12:00:00Z",
			"proof":     replyProof,
		})
	}))
	defer srv.Close()
	_, portStr, _ := strings.Cut(strings.TrimPrefix(srv.URL, "http://"), ":")
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}
	serverPort = port

	got, err := requestBootstrapURL(context.Background(), port, "test-secret", srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("http://127.0.0.1:%d/auth/bootstrap?code=one-time-xyz", port)
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	// Forged/unverified server reply proof must be refused.
	badProof = true
	if _, err := requestBootstrapURL(context.Background(), port, "test-secret", srv.Client()); err == nil || !strings.Contains(err.Error(), "identity verification") {
		t.Fatalf("expected identity verification refusal on forged server proof, got %v", err)
	}
}

func TestOpenBrowserFailureDoesNotLeakBootstrapURL(t *testing.T) {
	env := environment{
		host: synthetic(true),
		bootstrap: func(context.Context, int, string) (string, error) {
			return "http://127.0.0.1:3140/auth/bootstrap?code=secret-one-time-code", nil
		},
		opener: func(context.Context, string) error {
			return errors.New("browser exited 1")
		},
	}
	var out, errout bytes.Buffer
	code := run(context.Background(), []string{"open"}, env, &out, &errout)
	if code != exitFailed {
		t.Fatalf("expected exitFailed on opener error, got %d", code)
	}
	if strings.Contains(out.String(), "secret-one-time-code") || strings.Contains(errout.String(), "secret-one-time-code") {
		t.Fatalf("bootstrap URL leaked on browser failure: out=%q err=%q", out.String(), errout.String())
	}
	if !strings.Contains(errout.String(), "--no-open") {
		t.Fatalf("expected --no-open hint on browser failure, got %q", errout.String())
	}
}

func TestSetupDetectsInstalledPortAndRefusesConflictingPortOverride(t *testing.T) {
	host := synthetic(true)
	dashPlist := home + "/Library/LaunchAgents/local.aid.dashboard.plist"
	host.Definitions = map[string][]string{
		dashPlist: {"/usr/bin/env", "-i", "PATH=/usr/bin", "/dashboard", "serve", "--port", "3145", "--state-dir", home + "/Library/Application Support/ai-dashboard"},
	}
	var opened []string
	var bootstrappedPort int
	env := testEnvironment(host, &opened)
	env.bootstrap = func(_ context.Context, port int, _ string) (string, error) {
		bootstrappedPort = port
		return fmt.Sprintf("http://127.0.0.1:%d/auth/bootstrap?code=ok", port), nil
	}
	// Conflicting --port override on an already installed AID must be refused.
	code, _, errout := execute(env, "setup", "--yes", "--port", "3146", "--no-open")
	if code != exitFailed || !strings.Contains(errout, "already installed on port 3145") {
		t.Fatalf("expected refusal for conflicting --port on existing install, got code=%d err=%q", code, errout)
	}
	// Omitting --port uses the installed port 3145.
	code, out, errout := execute(env, "setup", "--yes")
	if code != exitDone || bootstrappedPort != 3145 || !strings.Contains(out, "http://127.0.0.1:3145/") {
		t.Fatalf("expected setup to reuse installed port 3145, got code=%d port=%d out=%q err=%q", code, bootstrappedPort, out, errout)
	}
}

func TestSetupWorkspaceUsesInjectedWorkspaceAdd(t *testing.T) {
	host := synthetic(true)
	dashPlist := home + "/Library/LaunchAgents/local.aid.dashboard.plist"
	host.Definitions = map[string][]string{
		dashPlist: {"/usr/bin/env", "-i", "PATH=/usr/bin", "/dashboard", "serve", "--port", "3145", "--state-dir", home + "/Library/Application Support/ai-dashboard"},
	}
	dir := t.TempDir()
	var opened []string
	// Without an injected workspaceAdd handler, testEnvironment never dials localhost.
	code, _, errout := execute(testEnvironment(host, &opened), "setup", "--yes", "--no-open", "--workspace", dir)
	if code != exitFailed || !strings.Contains(errout, "Workspace setup is unavailable") {
		t.Fatalf("expected unavailable workspaceAdd error, got code=%d err=%q", code, errout)
	}
	var gotPort int
	var gotState, gotDir string
	env := testEnvironment(host, &opened)
	env.workspaceAdd = func(_ context.Context, port int, stateDir, dirPath string, _ io.Writer) error {
		gotPort, gotState, gotDir = port, stateDir, dirPath
		return nil
	}
	code, out, errout := execute(env, "setup", "--yes", "--no-open", "--workspace", dir)
	if code != exitDone || errout != "" || gotPort != 3145 || gotState != home+"/Library/Application Support/ai-dashboard" || gotDir == "" {
		t.Fatalf("code=%d port=%d state=%q dir=%q out=%q err=%q", code, gotPort, gotState, gotDir, out, errout)
	}
	if strings.Contains(out, "ready in the browser") || !strings.Contains(out, "Work is configured.") {
		t.Fatalf("unexpected --no-open workspace message: %q", out)
	}
}

func TestOpenRevokeAllSignsOutBeforeSigningIn(t *testing.T) {
	var calls []string
	var refusal error
	env := environment{
		host: synthetic(true),
		revokeAll: func(_ context.Context, port int, stateDir string) error {
			calls = append(calls, fmt.Sprintf("revoke %d %s", port, stateDir))
			return refusal
		},
		bootstrap: func(_ context.Context, port int, stateDir string) (string, error) {
			calls = append(calls, fmt.Sprintf("sign-in %d %s", port, stateDir))
			return "http://127.0.0.1:3149/auth/bootstrap?code=ok", nil
		},
	}
	args := []string{"open", "--revoke-all", "--no-open", "--port", "3149", "--state-dir", "/private/synthetic"}
	var out, errout bytes.Buffer
	if code := run(context.Background(), args, env, &out, &errout); code != exitDone {
		t.Fatalf("code=%d err=%q", code, errout.String())
	}
	if got := strings.Join(calls, ", "); got != "revoke 3149 /private/synthetic, sign-in 3149 /private/synthetic" {
		t.Fatalf("calls: %s", got)
	}
	if strings.TrimSpace(out.String()) != "http://127.0.0.1:3149/auth/bootstrap?code=ok" || !strings.Contains(errout.String(), "Signed out every browser") {
		t.Fatalf("out=%q err=%q", out.String(), errout.String())
	}
	// A failed sign-out is reported and never followed by a sign-in.
	calls, refusal = nil, errors.New("dashboard is not reachable")
	errout.Reset()
	if code := run(context.Background(), args, env, &out, &errout); code != exitFailed || len(calls) != 1 || strings.Contains(errout.String(), "Signed out") {
		t.Fatalf("code=%d calls=%v err=%q", code, calls, errout.String())
	}
}
