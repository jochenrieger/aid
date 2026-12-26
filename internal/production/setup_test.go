package production

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/catalogueprovider"
	"github.com/jochenrieger/aid/internal/control"
	"github.com/jochenrieger/aid/internal/platform"
	"github.com/jochenrieger/aid/internal/setupstore"
	"github.com/jochenrieger/aid/internal/state"
	"github.com/jochenrieger/aid/internal/work"
)

const setupHost = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
const producerA = "pr_AAAAAAAAAAAAAAAAAAAAAA"
const producerB = "pr_AAAAAAAAAAAAAAAAAAAAAQ"

func setupWorld(t *testing.T, mode string) *world {
	t.Helper()
	w := newWorld(t)
	w.selectedCapabilities = true
	w.install()
	id, _ := json.Marshal(state.Installation{HostID: setupHost, Key: [32]byte{1}})
	put(t, filepath.Join(w.h.Paths.State, "installation.json"), id, 0600)
	put(t, filepath.Join(w.h.Paths.State, "auth.token"), []byte(setupHost+"\n"), 0600)
	w.h.Runtime = func(ctx context.Context, token string) (*RuntimeProof, error) {
		if token != setupHost {
			t.Fatal("readiness credential did not remain in memory")
		}
		s := w.spec(Dashboard)
		reader := work.New(work.Config{Directory: s.Catalogue})
		defer reader.Close()
		context, ok := reader.SourceContext()
		if !ok {
			return nil, errors.New("injected unproved source")
		}
		r := &RuntimeProof{Schema: "aid.setup-runtime/1", Mode: s.Mode, CatalogueContext: &context, RegistrationConfirmed: true, WorkerOwned: s.Mode == "bundled"}
		if s.Version == 4 {
			r.Launch = s.Revision() + "." + itoa(w.dashboardPID)
		}
		if s.Producer != "" {
			selected, err := w.op.openSelected(ctx, s)
			if err != nil {
				return nil, err
			}
			defer selected.Close()
			id, digest := s.Producer, selected.Digest()
			r.ProducerID, r.RegistrationDigest = &id, &digest
		}
		return r, nil
	}
	w.h.BoundView = func(ctx context.Context, dir, expected string) (control.Envelope, string) {
		s := w.spec(Control)
		reader := work.New(work.Config{Directory: s.Catalogue})
		defer reader.Close()
		actual, ok := reader.SourceContext()
		if !ok || actual != expected || w.supervisor == nil {
			return control.Envelope{}, ""
		}
		return control.Envelope{Availability: control.AvailabilityOK, Epoch: w.supervisor.Epoch}, actual
	}
	w.stage(t, mode, producerA, 7)
	w.calls = nil
	return w
}

func (w *world) stage(t *testing.T, mode, producer string, revision uint64) {
	t.Helper()
	provider := &setupstore.Provider{Mode: mode, StagedAt: w.time.UTC().Format(time.RFC3339Nano)}
	setup := setupstore.Setup{Provider: provider, Bindings: []setupstore.Binding{}, Progress: setupstore.Progress{LastStep: "workspace"}}
	if mode != "none" {
		reader, reason := platform.SystemDirectoryReader()
		if reader == nil {
			t.Skip(reason)
		}
		h, outcome := reader.OpenRoot(t.Context(), w.catalogue)
		if outcome != platform.Found {
			t.Fatal(outcome)
		}
		identity, outcome := h.(platform.CatalogueDirectory).Identity()
		h.Close()
		if outcome != platform.Found || !identity.Local {
			t.Skip("local native directory fixture required")
		}
		e := setupstore.Evidence{Device: identity.Device, Inode: identity.Inode, Birth: identity.Birth.UTC().Format(time.RFC3339Nano)}
		provider.ProducerID = &producer
		if mode == "external" {
			provider.CatalogueDirectory, provider.CatalogueEvidence = &w.catalogue, &e
		} else {
			rootID := "rt_AAAAAAAAAAAAAAAAAAAAAA"
			provider.RootID = &rootID
			setup.Workspace.Root = &setupstore.Root{RootID: rootID, Path: w.catalogue, Evidence: e, RegisteredAt: provider.StagedAt}
		}
	}
	raw, err := json.Marshal(struct {
		Version  int              `json:"version"`
		Host     string           `json:"hostId"`
		Revision uint64           `json:"revision"`
		Setup    setupstore.Setup `json:"setup"`
	}{1, setupHost, revision, setup})
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(w.h.Paths.State, "setup.json"), raw, 0600)
	if _, err := setupstore.ReadSnapshot(w.h.Paths.State, setupHost); err != nil {
		t.Fatal("invalid authored setup fixture", err)
	}
}

func (w *world) apply(revision uint64) error {
	return w.runOpts(Options{Command: "apply-setup", SetupRevision: revision})
}

func TestApplySetupBothPreflightsBeforeCapsuleOrJobWrites(t *testing.T) {
	requireNativeReleaseDirectory(t)
	for _, failure := range []string{"unsupported-control", "unsupported-dashboard", "receipt", "busy-hold", "revision"} {
		t.Run(failure, func(t *testing.T) {
			w := setupWorld(t, "bundled")
			beforeD, beforeC := w.bytes(w.h.Paths.Definition(Dashboard)), w.bytes(w.h.Paths.Definition(Control))
			switch failure {
			case "unsupported-control":
				w.badCapabilities = Control
			case "unsupported-dashboard":
				w.badCapabilities = Dashboard
			case "receipt":
				put(t, filepath.Join(w.h.Paths.State, "control", "receipts", "owned.json"), []byte("inert fixture"), 0600)
			case "busy-hold":
				w.supervisor = nil
				w.holdState = "busy"
			case "revision":
				w.stage(t, "bundled", producerA, 8)
			}
			if err := w.apply(7); err == nil || w.launched() {
				t.Fatal("preflight changed jobs", err, w.calls)
			}
			if _, err := os.Lstat(filepath.Join(w.h.Paths.State, "catalogue-providers")); !os.IsNotExist(err) {
				t.Fatal("capsule prepared before both preflights")
			}
			if !bytes.Equal(beforeD, w.bytes(w.h.Paths.Definition(Dashboard))) || !bytes.Equal(beforeC, w.bytes(w.h.Paths.Definition(Control))) {
				t.Fatal("definition changed")
			}
			if _, err := os.Lstat(filepath.Join(w.h.Paths.State, "instance.lock")); !os.IsNotExist(err) {
				t.Fatal("operator provisioned or acquired instance lock")
			}
		})
	}
}

func TestApplySetupFrozenSelectionAndReadOnlySettings(t *testing.T) {
	requireNativeReleaseDirectory(t)
	for _, mode := range []string{"none", "external", "bundled"} {
		t.Run(mode, func(t *testing.T) {
			w := setupWorld(t, mode)
			before := w.bytes(filepath.Join(w.h.Paths.State, "setup.json"))
			if err := w.apply(7); err != nil {
				t.Fatal(err, w.out.String())
			}
			d, c := w.spec(Dashboard), w.spec(Control)
			if d.Version != 3 || c.Version != 3 || d.Mode != mode || c.WorkspaceRoot != "" || c.Producer != "" {
				t.Fatal("wrong selected definitions", d, c)
			}
			if mode != "none" && d.Producer != producerA {
				t.Fatal("missing selector")
			}
			if mode == "bundled" && (d.WorkspaceRoot != w.catalogue || c.Mode != "external" || c.Catalogue != d.Catalogue) {
				t.Fatal("wrong bundled topology")
			}
			if !bytes.Equal(before, w.bytes(filepath.Join(w.h.Paths.State, "setup.json"))) {
				t.Fatal("operator wrote setup or appliedProvider")
			}
			if d.Env["PATH"] != w.tools || d.Tailscale != filepath.Join(w.tools, "tailscale") {
				t.Fatal("validated environment changed")
			}
			if err := w.runOpts(Options{Command: "restart", Job: Dashboard}); err != nil {
				t.Fatal(err)
			}
			if w.spec(Dashboard).Producer != d.Producer {
				t.Fatal("restart dropped selector")
			}
		})
	}
}

func TestApplySetupRevisionBoundaryBeforeAndAfterFirstChange(t *testing.T) {
	requireNativeReleaseDirectory(t)
	t.Run("before", func(t *testing.T) {
		w := setupWorld(t, "bundled")
		fault := w.h.Fault
		w.h.Fault = func(point string) error {
			if point == "setup:before-first-change" {
				w.stage(t, "none", "", 8)
			}
			return fault(point)
		}
		if err := w.apply(7); err == nil || w.launched() {
			t.Fatal("revision drift crossed activation", err)
		}
		// Its complete prepared capsule stays available for exact future retry.
		capsule, _ := catalogueprovider.CapsuleDirectory(w.h.Paths.State, producerA)
		if _, err := os.Stat(capsule); err != nil {
			t.Fatal("prepared capsule not retained")
		}
	})
	t.Run("after", func(t *testing.T) {
		w := setupWorld(t, "bundled")
		run := w.h.Run
		drifted := false
		w.h.Run = func(ctx context.Context, c Command) Result {
			if !drifted && c.Binary == "/bin/launchctl" && c.Args[0] == "bootout" {
				drifted = true
				w.stage(t, "none", "", 8)
			}
			return run(ctx, c)
		}
		if err := w.apply(7); err != nil {
			t.Fatal(err)
		}
		if w.spec(Dashboard).Producer != producerA || w.spec(Dashboard).Mode != "bundled" {
			t.Fatal("newer desired changed frozen target")
		}
		v, err := ReadSetupChoice(w.h.Paths.State)
		if err != nil || v.Revision != 8 || v.Mode != "none" {
			t.Fatal("later edit not pending", err)
		}
	})
}

func TestApplySetupRechecksHeldRootAndTargetBeforeFirstChange(t *testing.T) {
	requireNativeReleaseDirectory(t)
	for _, drift := range []string{"root", "binary"} {
		t.Run(drift, func(t *testing.T) {
			w := setupWorld(t, "bundled")
			fault := w.h.Fault
			w.h.Fault = func(point string) error {
				if point == "setup:before-first-change" {
					if drift == "root" {
						if err := os.Rename(w.catalogue, w.catalogue+"-old"); err != nil {
							t.Fatal(err)
						}
						mkdir(t, w.catalogue, 0700)
					} else {
						s := w.spec(Control)
						put(t, s.Binary(Control), []byte("replaced target"), 0755)
					}
				}
				return fault(point)
			}
			if err := w.apply(7); err == nil || w.launched() {
				t.Fatal("drift crossed first change", drift, err)
			}
		})
	}
}

func TestApplySetupPublicationFaultAndExactRetry(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := setupWorld(t, "bundled")
	w.h.ProviderDependencies.Fault = func(point string) error {
		if point == "parent:sync" {
			return errors.New("injected")
		}
		return nil
	}
	if err := w.apply(7); err == nil || !strings.Contains(err.Error(), "uncertain=true") || w.launched() {
		t.Fatal("uncertain publication activated", err)
	}
	path, _ := catalogueprovider.RegistrationPath(w.h.Paths.State, producerA)
	before := w.bytes(path)
	w.h.ProviderDependencies.Fault = nil
	if err := w.apply(7); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, w.bytes(path)) {
		t.Fatal("retry rewrote immutable capsule")
	}
}

func TestSelectedUpdateRestartRollbackAndProviderRetention(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := setupWorld(t, "bundled")
	if err := w.apply(7); err != nil {
		t.Fatal(err)
	}
	original := w.bytes(w.h.Paths.Definition(Dashboard))
	path, _ := catalogueprovider.RegistrationPath(w.h.Paths.State, producerA)
	registration := w.bytes(path)
	if err := w.update(""); err != nil {
		t.Fatal(err)
	}
	if got := w.spec(Dashboard); got.Version != 3 || got.Producer != producerA || got.WorkspaceRoot != w.catalogue {
		t.Fatal("update dropped selection", got)
	}
	if err := w.runOpts(Options{Command: "rollback", Job: Dashboard}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(original, w.bytes(w.h.Paths.Definition(Dashboard))) {
		t.Fatal("rollback did not restore exact selected definition")
	}
	// A later B selection cannot alter or delete A's retained capsule.
	w.stage(t, "external", producerB, 8)
	if err := w.apply(8); err != nil {
		t.Fatal(err)
	}
	if err := w.runOpts(Options{Command: "rollback", Job: Dashboard}); err != nil {
		t.Fatal(err)
	}
	if w.spec(Dashboard).Producer != producerA {
		t.Fatal("rollback consulted desired B")
	}
	if err := w.op.prune(); err != nil {
		t.Fatal(err)
	}
	if err := w.runOpts(Options{Command: "remove"}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(registration, w.bytes(path)) {
		t.Fatal("prune/remove moved or removed catalogue capsule")
	}
}

func TestApplySetupPartialPairKeepsExactSourcesAndCanResume(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := setupWorld(t, "bundled")
	controlBefore := w.bytes(w.h.Paths.Definition(Control))
	w.failBoot = Control
	if err := w.apply(7); err == nil || !strings.Contains(err.Error(), "partially applied") || !strings.Contains(err.Error(), "rerun aid setup --apply") {
		t.Fatal("partial apply not reported", err)
	}
	if w.spec(Dashboard).Producer != producerA || !bytes.Equal(controlBefore, w.bytes(w.h.Paths.Definition(Control))) {
		t.Fatal("partial outcome misrepresented")
	}
	// A login reopens exactly each retained definition; desired settings cannot
	// make the old control select B. The bound source guard refuses that join.
	selected := w.spec(Dashboard)
	reader := work.New(work.Config{Directory: selected.Catalogue})
	defer reader.Close()
	expected, ok := reader.SourceContext()
	_, proof := w.h.BoundView(t.Context(), w.h.Paths.State, expected)
	if !ok || proof != "" {
		t.Fatal("partial A/B sources joined")
	}
	if err := w.apply(7); err != nil {
		t.Fatal("retry failed", err)
	}
}

func TestSelectedRollbackRefusesPhysicalReplacement(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := setupWorld(t, "bundled")
	if err := w.apply(7); err != nil {
		t.Fatal(err)
	}
	w.stage(t, "none", "", 8)
	if err := w.apply(8); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(w.catalogue, w.catalogue+"-old"); err != nil {
		t.Fatal(err)
	}
	mkdir(t, w.catalogue, 0700)
	w.calls = nil
	if err := w.runOpts(Options{Command: "rollback", Job: Dashboard}); err == nil || w.launched() {
		t.Fatal("rollback blessed physical replacement", err)
	}
}

func TestApplySetupOldTargetCapabilityRefusal(t *testing.T) {
	requireNativeReleaseDirectory(t)
	w := newWorld(t)
	w.install()
	id, _ := json.Marshal(state.Installation{HostID: setupHost, Key: [32]byte{1}})
	put(t, filepath.Join(w.h.Paths.State, "installation.json"), id, 0600)
	w.stage(t, "none", "", 7)
	w.calls = nil
	if err := w.apply(7); err == nil || w.launched() || !strings.Contains(err.Error(), "required definition") {
		t.Fatal("old target received v3", err)
	}
}
