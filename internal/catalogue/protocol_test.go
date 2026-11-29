package catalogue

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func testEngine(t *testing.T, opts Options) *Engine {
	t.Helper()
	if opts.Clock == nil {
		opts.Clock = func() time.Time { return time.Date(2026, 1, 12, 9, 0, 0, 0, time.UTC) }
	}
	e, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	return e
}
func rootRequest(t *testing.T) Request {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return Request{Schema: RequestSchema, WorkspaceRoot: root}
}
func snapshotFor(t *testing.T, e *Engine, r Request) Object {
	t.Helper()
	result, err := e.Collect(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	return result.Snapshot
}
func writeTest(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0600); err != nil {
		t.Fatal(err)
	}
}
func TestProtocolRequestValidationAndRefusals(t *testing.T) {
	e := testEngine(t, Options{})
	base := rootRequest(t)
	previous := snapshotFor(t, e, base)

	// Valid request succeeds.
	wire, _ := json.Marshal(base)
	req, err := DecodeRequest(bytes.NewReader(wire))
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.Collect(context.Background(), req)
	if err != nil || res.Failure != nil || res.Snapshot == nil || res.Directory == nil {
		t.Fatalf("valid request failed: %v %+v", err, res.Failure)
	}

	// Wrong schema, relative root, different-root previous, or invalid extra root are refused (exit 2).
	badRequests := []Request{
		{Schema: "wrong/1", WorkspaceRoot: base.WorkspaceRoot},
		{Schema: RequestSchema, WorkspaceRoot: "relative/path"},
		{Schema: RequestSchema, WorkspaceRoot: base.WorkspaceRoot, ExtraRoots: []string{"relative/extra"}},
		{Schema: RequestSchema, WorkspaceRoot: base.WorkspaceRoot, ExplicitPaths: []string{"/outside/path"}},
	}
	diffRootPrev := obj(clone(previous))
	diffRootPrev["root"] = base.WorkspaceRoot + "-other"
	badRequests = append(badRequests, Request{Schema: RequestSchema, WorkspaceRoot: base.WorkspaceRoot, Previous: diffRootPrev})

	for i, br := range badRequests {
		out, callErr := e.Collect(context.Background(), br)
		if ExitCode(callErr) != 2 || out.Failure == nil || out.Failure.Code != "request-invalid" || out.Snapshot != nil || out.Directory != nil {
			t.Fatalf("case %d: expected refusal exit 2, got exit=%d failure=%+v", i, ExitCode(callErr), out.Failure)
		}
	}

	// Failure result preserves valid same-root previous.
	failed, callErr := e.failure(context.Background(), "collection-failed", previous)
	if ExitCode(callErr) != 1 || failed.Failure == nil || failed.Failure.Code != "collection-failed" || !reflect.DeepEqual(failed.Snapshot, previous) {
		t.Fatalf("failure did not preserve last-good: exit=%d %+v", ExitCode(callErr), failed.Failure)
	}
}
func TestNativeCLIProtocol(t *testing.T) {
	var output bytes.Buffer
	if code := Serve(context.Background(), []string{"capabilities"}, strings.NewReader(""), &output); code != 0 {
		t.Fatal(code)
	}
	var caps Object
	if json.Unmarshal(output.Bytes(), &caps) != nil || caps["binary"] != "aid-catalogue" {
		t.Fatal("capabilities")
	}
	for _, wire := range []string{"", `null`, `[]`, `{}`, `{"schema":"wrong"}`, `{} {}`, `{unterminated`} {
		output.Reset()
		if code := Serve(context.Background(), []string{"collect"}, strings.NewReader(wire), &output); code != 2 {
			t.Fatalf("refusal code=%d", code)
		}
		var result Result
		if json.Unmarshal(output.Bytes(), &result) != nil || result.Failure.Code != "request-invalid" || result.Snapshot != nil {
			t.Fatal("refusal shape")
		}
	}
	for _, args := range [][]string{nil, {"collect", "--root", "/"}, {"start"}, {"refresh"}, {"capabilities", "extra"}} {
		output.Reset()
		if code := Serve(context.Background(), args, strings.NewReader(""), &output); code != 2 {
			t.Fatalf("unexpected command accepted: %v", args)
		}
	}
	r := rootRequest(t)
	wire, _ := json.Marshal(r)
	output.Reset()
	if code := Serve(context.Background(), []string{"collect"}, bytes.NewReader(wire), &output); code != 0 {
		t.Fatalf("collect exit%d: %s", code, output.String())
	}
}
func TestLastGoodGenerationAndCancellation(t *testing.T) {
	e := testEngine(t, Options{})
	r := rootRequest(t)
	first := snapshotFor(t, e, r)
	second := snapshotFor(t, e, r)
	if str(first["generation"])[12] != '4' || !strings.ContainsRune("89ab", rune(str(first["generation"])[16])) {
		t.Fatal("production generation is not UUID4")
	}
	if first["generation"] == second["generation"] {
		t.Fatal("production generation reused")
	}
	r.Previous = first
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err := e.Collect(ctx, r)
	if ExitCode(err) != 1 || !reflect.DeepEqual(first, result.Snapshot) {
		t.Fatal("cancel did not retain last-good")
	}
	r.Previous = obj(clone(first))
	r.Previous["root"] = "/other"
	result, err = e.Collect(context.Background(), r)
	if ExitCode(err) != 2 || result.Snapshot != nil || result.Directory != nil {
		t.Fatal("root mismatch did not refuse")
	}
}

type denyFS struct {
	OSFileSystem
	denied string
}

func (f denyFS) Open(p string) (File, error) {
	if p == f.denied {
		return nil, fs.ErrPermission
	}
	return f.OSFileSystem.Open(p)
}
func TestFleetProvenanceNeverRead(t *testing.T) {
	r := rootRequest(t)
	r.Fleet = Object{"schema": "cag-fleet/1", "operator": "oper"}
	r.FleetSource = &FleetSource{r.WorkspaceRoot + "/fleet.yml", strings.Repeat("a", 64)}
	e := testEngine(t, Options{FileSystem: denyFS{denied: r.FleetSource.Path}})
	result, err := e.Collect(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	if obj(result.Snapshot["fleet"])["sha256"] != r.FleetSource.SHA256 {
		t.Fatal("raw digest changed")
	}
	r.FleetSource.Path = "/arbitrary"
	if result, err = e.Collect(context.Background(), r); ExitCode(err) != 2 || result.Snapshot != nil {
		t.Fatal("alternate source path accepted")
	}
}
func TestInvalidPreviousRefused(t *testing.T) {
	e := testEngine(t, Options{})
	r := rootRequest(t)
	p := snapshotFor(t, e, r)
	for _, mutate := range []func(Object){func(p Object) { delete(p, "_cache") }, func(p Object) { p["records"] = nil }, func(p Object) { p["generation"] = "bad" }, func(p Object) { p["_cache"] = Object{"/outside": Object{}} }, func(p Object) { p["records"] = []any{Object{"kind": "project"}} }} {
		r.Previous = obj(clone(p))
		mutate(r.Previous)
		out, err := e.Collect(context.Background(), r)
		if ExitCode(err) != 2 || out.Snapshot != nil || out.Directory != nil {
			t.Fatal("invalid previous accepted")
		}
	}
}

func TestLocalhostEndpointLabelCase(t *testing.T) {
	if loopback("LOCALHOſT") {
		t.Fatal("Unicode case-fold alias classified as localhost")
	}
	for _, host := range []string{"localhost", "LOCALHOST", "LocalHost"} {
		raw := "http://" + host + ":1234"
		row := Object{"id": "project:test", "kind": "project", "declared": Object{"surfaces": []any{Object{"id": "web", "url": raw}}}, "provenance": Object{"project_path": "/synthetic"}}
		result := declaredEndpoints(row, nil)
		if len(result) != 1 || obj(result[0])["label"] != "Local" || obj(result[0])["url"] != raw {
			t.Errorf("hostname label changed URL or classification: %s %v", raw, result)
		}
	}
}

type cancelLstatFS struct {
	OSFileSystem
	cancel context.CancelFunc
	at     string
	fired  bool
}

func (f *cancelLstatFS) Lstat(p string) (fs.FileInfo, error) {
	if !f.fired && (f.at == "first" || f.at == p) {
		f.fired = true
		f.cancel()
	}
	return f.OSFileSystem.Lstat(p)
}
func TestCaptureFailureCancellationContainment(t *testing.T) {
	req := rootRequest(t)
	previous := snapshotFor(t, testEngine(t, Options{}), req)
	for _, when := range []string{"none", "before", "during", "last-root"} {
		for _, retained := range []Object{nil, previous} {
			for _, code := range []string{"fleet-source-malformed", "fleet-source-unavailable", "collection-failed"} {
				t.Run(when+code+fmt.Sprint(retained != nil), func(t *testing.T) {
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					fsys := &cancelLstatFS{cancel: cancel}
					if when == "during" {
						fsys.at = "first"
					}
					if when == "last-root" {
						fsys.at = req.WorkspaceRoot
					}
					if when == "before" {
						cancel()
					}
					engine := testEngine(t, Options{FileSystem: fsys})
					result, err := engine.CaptureFailure(ctx, req.WorkspaceRoot, retained, code)
					wantCode := code
					if when != "none" {
						wantCode = "collection-failed"
					}
					if ExitCode(err) != 1 || result.Failure.Code != wantCode {
						t.Fatalf("capture failure=%v code=%s", err, result.Failure.Code)
					}
					wantPrevious := retained
					if when == "during" {
						wantPrevious = nil
					} // request resolution did not finish validation
					if !reflect.DeepEqual(result.Snapshot, wantPrevious) {
						t.Fatal("unvalidated previous echoed or validated previous lost")
					}
					if wantPrevious == nil && result.Directory != nil {
						t.Fatal("failure returned partial directory")
					}
				})
			}
		}
	}
}
func TestCaptureFailureInvalidRequestPrecedesFilesystemAndCancellation(t *testing.T) {
	req := rootRequest(t)
	previous := snapshotFor(t, testEngine(t, Options{}), req)
	for _, bad := range []string{"root", "previous", "code"} {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fsys := &cancelLstatFS{cancel: cancel, at: "first"}
		engine := testEngine(t, Options{FileSystem: fsys})
		root, code := req.WorkspaceRoot, "fleet-source-unavailable"
		p := obj(clone(previous))
		if bad == "root" {
			root = "relative"
		}
		if bad == "previous" {
			p["root"] = "/different"
		}
		if bad == "code" {
			code = "discovery-budget"
		}
		result, err := engine.CaptureFailure(ctx, root, p, code)
		if ExitCode(err) != 2 || result.Failure.Code != "request-invalid" || result.Snapshot != nil || result.Directory != nil || fsys.fired {
			t.Fatal("invalid capture request escaped refusal or touched filesystem")
		}
	}
}

func TestEndpointURLValidationAndNFKC(t *testing.T) {
	if endpoint("https://example.com/app") == nil {
		t.Fatal("valid https URL rejected")
	}
	if endpoint("javascript:alert(1)") != nil {
		t.Fatal("non-http scheme accepted")
	}
	if endpoint("http://local\uff0fhost/") != nil {
		t.Fatal("NFKC authority delimiter accepted")
	}
	longValid := "https://example.com/" + strings.Repeat("é", 2048-20)
	if utf8.RuneCountInString(longValid) != 2048 {
		t.Fatal("invalid test length")
	}
	row := Object{"kind": "project", "declared": Object{"production": longValid}}
	if rows := declaredEndpoints(row, map[string]Object{}); len(rows) != 1 || obj(rows[0])["url"] != longValid {
		t.Fatal("valid 2048-rune URL rejected")
	}
	tooLong := longValid + "x"
	row["declared"] = Object{"production": tooLong}
	if rows := declaredEndpoints(row, map[string]Object{}); len(rows) != 0 {
		t.Fatal("over-limit URL accepted")
	}
}
