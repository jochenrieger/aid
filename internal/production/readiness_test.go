package production

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/catalogueprovider"
	"github.com/jochenrieger/aid/internal/control"
	"github.com/jochenrieger/aid/internal/platform"
	"github.com/jochenrieger/aid/internal/setupstore"
	"github.com/jochenrieger/aid/internal/work"
)

type runtimeRoundTrip func(*http.Request) (*http.Response, error)

func (f runtimeRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRuntimeRequestIsFixedBoundedAuthenticatedAndHasNoProxyOrRedirect(t *testing.T) {
	client := runtimeHTTPClient()
	defer client.CloseIdleConnections()
	transport, ok := client.Transport.(*http.Transport)
	if !ok || transport.Proxy != nil || client.Timeout != 2*time.Second || client.CheckRedirect(&http.Request{}, nil) == nil {
		t.Fatal("runtime HTTP policy changed")
	}
	for _, scenario := range []string{"valid", "tampered-launch", "unauthorized", "bad-proof", "redirect", "too-large", "malformed", "transport"} {
		t.Run(scenario, func(t *testing.T) {
			calls := 0
			client.Transport = runtimeRoundTrip(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.String() != runtimeURL || r.Method != http.MethodGet || r.URL.RawQuery != "" || r.URL.ForceQuery || r.Body != nil || r.Header.Get("Authorization") != "" {
					t.Fatal("runtime request contract changed or leaked Authorization header")
				}
				parts := strings.Split(r.Header.Get("X-AID-Auth"), ".")
				if len(parts) != 4 || parts[0] != "v1" {
					t.Fatal("runtime request missing X-AID-Auth mutual HMAC header")
				}
				wantReqProof := base64.RawURLEncoding.EncodeToString(
					computeRuntimeHMAC("synthetic-token-in-memory", "aid-setup-runtime-v1", "127.0.0.1:3140", parts[1], parts[2]),
				)
				if parts[3] != wantReqProof {
					t.Fatal("runtime request HMAC proof mismatch")
				}
				deadline, ok := r.Context().Deadline()
				if !ok || time.Until(deadline) > 2*time.Second || time.Until(deadline) <= 0 {
					t.Fatal("readiness deadline missing")
				}
				status := http.StatusOK
				none := work.NoneContext()
				raw, _ := json.Marshal(RuntimeProof{Schema: "aid.setup-runtime/1", Mode: "none", CatalogueContext: &none, RegistrationConfirmed: true})
				if scenario == "unauthorized" {
					status = http.StatusUnauthorized
				}
				if scenario == "redirect" {
					status = http.StatusFound
				}
				if scenario == "too-large" {
					raw = []byte(strings.Repeat("x", runtimeLimit+1))
				}
				if scenario == "malformed" {
					raw = []byte("{")
				}
				if scenario == "transport" {
					return nil, errors.New("synthetic-token-in-memory private transport")
				}
				bodySum := sha256.Sum256(bytes.TrimSpace(raw))
				replyProof := base64.RawURLEncoding.EncodeToString(
					computeRuntimeHMAC("synthetic-token-in-memory", "aid-setup-runtime-ok-v1", "127.0.0.1:3140", parts[1], hex.EncodeToString(bodySum[:])),
				)
				if scenario == "bad-proof" {
					replyProof = base64.RawURLEncoding.EncodeToString(make([]byte, 32))
				}
				hdr := http.Header{}
				hdr.Set("Location", "https://example.invalid/")
				hdr.Set("X-AID-Auth-Proof", replyProof)
				if scenario == "tampered-launch" {
					hdr.Set("X-AID-Launch", "aaaaaaaaaaaa.123")
				}
				return &http.Response{
					StatusCode: status,
					Body:       io.NopCloser(strings.NewReader(string(raw))),
					Header:     hdr,
					Request:    r,
				}, nil
			})
			_, err := fetchRuntime(t.Context(), "synthetic-token-in-memory", client)
			if (err == nil) != (scenario == "valid") || calls != 1 {
				t.Fatal("response policy or retry changed", err, calls)
			}
			if err != nil && strings.Contains(err.Error(), "synthetic-token-in-memory") {
				t.Fatal("credential appeared in diagnostics")
			}
		})
	}
}

func TestRuntimeProofDecoderStrictExactSchema(t *testing.T) {
	none := work.NoneContext()
	valid, _ := json.Marshal(RuntimeProof{Schema: "aid.setup-runtime/1", Mode: "none", CatalogueContext: &none, RegistrationConfirmed: true})
	if _, err := decodeRuntime(valid); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		"duplicate":     []byte(strings.Replace(string(valid), `"mode":"none"`, `"mode":"none","mode":"none"`, 1)),
		"unknown":       []byte(strings.Replace(string(valid), `"mode":"none"`, `"mode":"none","extra":false`, 1)),
		"missing":       []byte(strings.Replace(string(valid), `"workerOwned":false`, `"unused":false`, 1)),
		"trailing":      append(append([]byte{}, valid...), []byte(` {}`)...),
		"oversize":      []byte(strings.Repeat(" ", runtimeLimit) + string(valid)),
		"null bool":     []byte(strings.Replace(string(valid), `"workerOwned":false`, `"workerOwned":null`, 1)),
		"wrong bool":    []byte(strings.Replace(string(valid), `"workerOwned":false`, `"workerOwned":0`, 1)),
		"wrong scalar":  []byte(strings.Replace(string(valid), `"mode":"none"`, `"mode":null`, 1)),
		"wrong schema":  []byte(strings.Replace(string(valid), "aid.setup-runtime/1", "aid.setup-runtime/2", 1)),
		"wrong context": []byte(strings.Replace(string(valid), none, strings.Repeat("F", 64), 1)),
		"wrong mode":    []byte(strings.Replace(string(valid), `"mode":"none"`, `"mode":"unknown"`, 1)),
		"none worker":   []byte(strings.Replace(string(valid), `"workerOwned":false`, `"workerOwned":true`, 1)),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := decodeRuntime(data); err == nil {
				t.Fatal("invalid proof accepted")
			}
		})
	}
}

func TestSelectedDashboardReadinessRequiresEveryLiveProof(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := setupWorld(t, "bundled")
	if err := w.apply(7); err != nil {
		t.Fatal(err)
	}
	s := w.spec(Dashboard)
	base := w.h.Runtime
	wrong := strings.Repeat("b", 64)
	id := producerB
	for name, change := range map[string]func(*RuntimeProof){
		"schema":             func(p *RuntimeProof) { p.Schema = "wrong" },
		"mode":               func(p *RuntimeProof) { p.Mode = "external" },
		"producer":           func(p *RuntimeProof) { p.ProducerID = &id },
		"missing producer":   func(p *RuntimeProof) { p.ProducerID = nil },
		"registration bytes": func(p *RuntimeProof) { p.RegistrationDigest = &wrong },
		"missing digest":     func(p *RuntimeProof) { p.RegistrationDigest = nil },
		"context":            func(p *RuntimeProof) { p.CatalogueContext = &wrong },
		"missing context":    func(p *RuntimeProof) { p.CatalogueContext = nil },
		"confirmation":       func(p *RuntimeProof) { p.RegistrationConfirmed = false },
		"worker ended":       func(p *RuntimeProof) { p.WorkerOwned = false },
	} {
		t.Run(name, func(t *testing.T) {
			w.h.Runtime = func(ctx context.Context, token string) (*RuntimeProof, error) {
				p, err := base(ctx, token)
				if err == nil {
					change(p)
				}
				return p, err
			}
			if ok, err := w.op.selectedReady(t.Context(), Dashboard, s, ""); err != nil || ok {
				t.Fatal("mismatch accepted", ok, err)
			}
		})
	}
	w.h.Runtime = base
	if ok, err := w.op.selectedReady(t.Context(), Dashboard, s, ""); err != nil || !ok {
		t.Fatal("matching worker ownership refused", err)
	}
	// There is deliberately no projection: first collection success is not
	// an ownership requirement, and a missing projection can still prove context.
	if _, err := os.Stat(filepath.Join(s.Catalogue, "directory.json")); !os.IsNotExist(err) {
		t.Fatal("fixture unexpectedly collected")
	}
	w.h.Runtime = func(context.Context, string) (*RuntimeProof, error) { return nil, errors.New("synthetic refusal") }
	if ok, _ := w.op.selectedReady(t.Context(), Dashboard, s, ""); ok {
		t.Fatal("health alone granted readiness")
	}
}

func TestSelectedNoneExternalAndControlProofs(t *testing.T) {
	requireNativeReleaseDirectory(t)
	for _, mode := range []string{"none", "external"} {
		t.Run(mode, func(t *testing.T) {
			w := setupWorld(t, mode)
			if err := w.apply(7); err != nil {
				t.Fatal(err)
			}
			s := w.spec(Dashboard)
			base := w.h.Runtime
			w.h.Runtime = func(ctx context.Context, token string) (*RuntimeProof, error) {
				p, err := base(ctx, token)
				if err == nil {
					p.WorkerOwned = true
				}
				return p, err
			}
			if ok, _ := w.op.selectedReady(t.Context(), Dashboard, s, ""); ok {
				t.Fatal("worker owned accepted for nonbundled")
			}
			w.h.Runtime = func(ctx context.Context, token string) (*RuntimeProof, error) {
				p, err := base(ctx, token)
				if err == nil {
					p.RegistrationConfirmed = false
				}
				return p, err
			}
			if ok, _ := w.op.selectedReady(t.Context(), Dashboard, s, ""); ok {
				t.Fatal("unconfirmed registration accepted")
			}
			w.h.Runtime = base
			c := w.spec(Control)
			view := w.h.BoundView
			if ok, _ := w.op.selectedReady(t.Context(), Control, c, w.supervisor.Epoch); ok {
				t.Fatal("unchanged supervisor epoch accepted")
			}
			w.h.BoundView = func(ctx context.Context, dir, expected string) (control.Envelope, string) {
				e, _ := view(ctx, dir, expected)
				return e, ""
			}
			if ok, _ := w.op.selectedReady(t.Context(), Control, c, ""); ok {
				t.Fatal("missing source proof accepted")
			}
			w.h.BoundView = func(ctx context.Context, dir, expected string) (control.Envelope, string) {
				e, _ := view(ctx, dir, expected)
				return e, strings.Repeat("b", 64)
			}
			if ok, _ := w.op.selectedReady(t.Context(), Control, c, ""); ok {
				t.Fatal("wrong source proof accepted")
			}
			w.h.BoundView = func(ctx context.Context, dir, expected string) (control.Envelope, string) {
				return control.Envelope{Availability: control.AvailabilityOK, Epoch: "replacement"}, expected
			}
			if ok, _ := w.op.selectedReady(t.Context(), Control, c, ""); ok {
				t.Fatal("wrong epoch accepted")
			}
			w.h.BoundView = func(ctx context.Context, dir, expected string) (control.Envelope, string) {
				return control.Envelope{Availability: control.AvailabilityUnavailable, Enrollments: []control.Entry{}}, expected
			}
			if ok, err := w.op.selectedReady(t.Context(), Control, c, ""); !ok || err != nil {
				t.Fatal("missing projection lost verified bound context", err)
			}
			w.h.BoundView = func(ctx context.Context, dir, expected string) (control.Envelope, string) {
				put(t, filepath.Join(w.h.Paths.State, "control", "supervisor.json"), []byte(`{"schema":"aid.control.epoch/v1","epoch":"changed-during-exchange","pid":9000}`), 0600)
				return control.Envelope{Availability: control.AvailabilityUnavailable}, expected
			}
			if ok, _ := w.op.selectedReady(t.Context(), Control, c, ""); ok {
				t.Fatal("replacement epoch during exchange accepted")
			}
		})
	}
}

func TestBlockedOldWorkerCannotBeReplacedBecausePortIsFree(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := setupWorld(t, "bundled")
	// The old worker is still joining despite a free port. Its instance lock
	// remains untouched, and the new runtime never supplies live ownership.
	lock := filepath.Join(w.h.Paths.State, "instance.lock")
	put(t, lock, []byte("synthetic blocked owner"), 0600)
	w.h.ProbePort = func(context.Context) bool { return true }
	w.h.Runtime = func(context.Context, string) (*RuntimeProof, error) {
		return nil, errors.New("old worker still owns state")
	}
	before := w.bytes(w.h.Paths.Definition(Dashboard))
	if err := w.apply(7); err == nil {
		t.Fatal("port freedom granted worker ownership")
	}
	if !bytesEqualFile(w, lock, []byte("synthetic blocked owner")) || !bytesEqualFile(w, w.h.Paths.Definition(Dashboard), before) {
		t.Fatal("lock forced or starting definition lost")
	}
}

func bytesEqualFile(w *world, path string, want []byte) bool {
	return string(w.bytes(path)) == string(want)
}

func TestStatusRemainsTokenFreeAfterSelectedApply(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := setupWorld(t, "none")
	if err := w.apply(7); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(w.h.Paths.State, "auth.token")); err != nil {
		t.Fatal(err)
	}
	w.h.Runtime = func(context.Context, string) (*RuntimeProof, error) {
		t.Fatal("status requested runtime/token")
		return nil, nil
	}
	if err := w.runOpts(Options{Command: "status", JSON: true}); err != nil {
		t.Fatal(err)
	}
}

func TestSelectedNoneReadinessVerifiesDynamicallyActivatedBundledWorkspace(t *testing.T) {
	requireNativeReleaseDirectory(t)
	reader, reason := platform.SystemDirectoryReader()
	if reader == nil {
		t.Skip(reason)
	}
	w := setupWorld(t, "none")
	if err := w.apply(7); err != nil {
		t.Fatal(err)
	}
	s := w.spec(Dashboard)
	if s.Mode != "none" {
		t.Fatalf("expected LaunchAgent spec mode none, got %q", s.Mode)
	}

	// Prepare a real private bundled capsule and persist it as the dynamically
	// applied provider in setup.json, matching ActivateWorkspace behavior.
	h, outcome := reader.OpenRoot(t.Context(), w.catalogue)
	if outcome != platform.Found {
		t.Fatal(outcome)
	}
	identity, outcome := h.(platform.CatalogueDirectory).Identity()
	h.Close()
	if outcome != platform.Found || !identity.Local {
		t.Skip("local native directory fixture required")
	}
	ev := setupstore.Evidence{Device: identity.Device, Inode: identity.Inode, Birth: identity.Birth.UTC().Format(time.RFC3339Nano)}
	rootID := "rt_AAAAAAAAAAAAAAAAAAAAAA"
	prodID := producerA
	now := w.time.UTC().Format(time.RFC3339Nano)
	desired := setupstore.Provider{Mode: setupstore.ModeBundled, ProducerID: &prodID, RootID: &rootID, StagedAt: now}
	root := setupstore.Root{RootID: rootID, Path: w.catalogue, Evidence: ev, RegisteredAt: now}
	selected, _, err := catalogueprovider.Prepare(t.Context(), catalogueprovider.Expectations{
		HostID:         setupHost,
		StateDirectory: w.h.Paths.State,
		ProducerID:     prodID,
	}, desired, &root, w.h.ProviderDependencies)
	if err != nil {
		t.Fatal(err)
	}
	defer selected.Close()

	applied := selected.Applied(w.time)
	setupDoc := setupstore.Setup{
		Workspace:       setupstore.Workspace{Root: &root},
		Provider:        &desired,
		AppliedProvider: &applied,
		Bindings:        []setupstore.Binding{},
		Progress:        setupstore.Progress{LastStep: "workspace"},
	}
	raw, err := json.Marshal(struct {
		Version  int              `json:"version"`
		Host     string           `json:"hostId"`
		Revision uint64           `json:"revision"`
		Setup    setupstore.Setup `json:"setup"`
	}{1, setupHost, 8, setupDoc})
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(w.h.Paths.State, "setup.json"), raw, 0600)

	catReader := work.New(work.Config{Directory: selected.Registration().CatalogueDirectory, DirectoryReader: w.h.ProviderDependencies.Reader})
	defer catReader.Close()
	catCtx, ok := catReader.SourceContext()
	if !ok {
		t.Fatal("unable to prove bundled catalogue context")
	}
	digest := selected.Digest()
	validProof := func() *RuntimeProof {
		p, d, c := prodID, digest, catCtx
		return &RuntimeProof{
			Schema:                "aid.setup-runtime/1",
			Mode:                  "bundled",
			ProducerID:            &p,
			RegistrationDigest:    &d,
			CatalogueContext:      &c,
			RegistrationConfirmed: true,
			WorkerOwned:           true,
		}
	}

	w.h.Runtime = func(context.Context, string) (*RuntimeProof, error) { return validProof(), nil }
	if ok, err := w.op.selectedReady(t.Context(), Dashboard, s, ""); err != nil || !ok {
		t.Fatalf("expected verified dynamic bundled readiness to pass, got ok=%v err=%v", ok, err)
	}

	w.h.BoundView = func(_ context.Context, _ string, expected string) (control.Envelope, string) {
		if expected != catCtx {
			t.Fatalf("control readiness requested %s, want active workspace %s", expected, catCtx)
		}
		return control.Envelope{Availability: control.AvailabilityOK, Epoch: w.supervisor.Epoch}, expected
	}
	if ok, err := w.op.selectedReady(t.Context(), Control, w.spec(Control), ""); err != nil || !ok {
		t.Fatal("dynamic supervisor readiness failed", err)
	}
	wrong := strings.Repeat("b", 64)
	otherProd := producerB
	for name, tamper := range map[string]func(*RuntimeProof){
		"forged digest":    func(p *RuntimeProof) { p.RegistrationDigest = &wrong },
		"forged context":   func(p *RuntimeProof) { p.CatalogueContext = &wrong },
		"forged producer":  func(p *RuntimeProof) { p.ProducerID = &otherProd },
		"unconfirmed":      func(p *RuntimeProof) { p.RegistrationConfirmed = false },
		"worker not owned": func(p *RuntimeProof) { p.WorkerOwned = false },
	} {
		t.Run(name, func(t *testing.T) {
			w.h.Runtime = func(context.Context, string) (*RuntimeProof, error) {
				p := validProof()
				tamper(p)
				return p, nil
			}
			if ok, err := w.op.selectedReady(t.Context(), Dashboard, s, ""); err != nil || ok {
				t.Fatalf("tampered dynamic bundled proof accepted (%s): ok=%v err=%v", name, ok, err)
			}
		})
	}

	// Removing or promoting past the primary root must cause selectedReady to
	// reject a runtime proof still pointing at the old root/producer.
	otherRootID := "rt_AAAAAAAAAAAAAAAAAAAAAQ"
	otherRoot := setupstore.Root{RootID: otherRootID, Path: w.catalogue + "-other", Evidence: ev, RegisteredAt: now}
	staleProd := producerB
	staleDoc := setupstore.Setup{
		Workspace:       setupstore.Workspace{Root: &otherRoot},
		Provider:        &setupstore.Provider{Mode: setupstore.ModeBundled, ProducerID: &staleProd, RootID: &otherRootID, StagedAt: now},
		AppliedProvider: &applied,
		Bindings:        []setupstore.Binding{},
		Progress:        setupstore.Progress{LastStep: "workspace"},
	}
	staleRaw, err := json.Marshal(struct {
		Version  int              `json:"version"`
		Host     string           `json:"hostId"`
		Revision uint64           `json:"revision"`
		Setup    setupstore.Setup `json:"setup"`
	}{1, setupHost, 9, staleDoc})
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(w.h.Paths.State, "setup.json"), staleRaw, 0600)
	w.h.Runtime = func(context.Context, string) (*RuntimeProof, error) { return validProof(), nil }
	if ok, err := w.op.selectedReady(t.Context(), Dashboard, s, ""); err != nil || ok {
		t.Fatalf("stale removed primary root proof must be rejected by selectedReady: ok=%v err=%v", ok, err)
	}
}
