//go:build darwin && cgo

package control_test

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/control"
	"github.com/jochenrieger/aid/internal/work"
	"github.com/jochenrieger/aid/supervisor"
)

func TestRunFollowsWorkspaceWithRegisteredManifest(t *testing.T) {
	// The operator socket on Darwin requires a short canonical path.
	base, err := os.MkdirTemp("/private/tmp", "aid-ext-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	dir := filepath.Join(base, "state")
	prepare := func(name string) (string, func(), func()) {
		t.Helper()
		root := filepath.Join(base, name)
		project := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Join(project, ".git"), 0700); err != nil {
			t.Fatal(err)
		}
		setup, applied, persist := control.WorkspaceFixture(t, dir, root)
		if err := os.WriteFile(filepath.Join(project, "team.aid.yml"), []byte("preview"), 0600); err != nil {
			t.Fatal(err)
		}
		control.PublishWorkspace(t, dir, root, applied)
		reader := work.New(work.Config{Directory: *applied.CatalogueDirectory, CatalogueEvidence: applied.CatalogueEvidence})
		defer reader.Close()
		proof, ok := reader.SourceContext()
		if !ok {
			t.Fatalf("missing catalogue proof for %s", name)
		}
		return proof, persist, func() {
			setup.AppliedProvider = &applied
			persist()
		}
	}
	first, stage, applyFirst := prepare("first")
	second, _, applySecond := prepare("second")
	if first == second {
		t.Fatal("distinct workspace catalogues returned the same proof")
	}
	stage()
	var calls atomic.Int32
	manifest := supervisor.Manifest{Filename: "team.aid.yml", Decode: func(data []byte) ([]byte, error) {
		calls.Add(1)
		if string(data) != "preview" {
			return nil, errors.New("unexpected custom profile")
		}
		return []byte("servers:\n  - id: preview\n    url: http://127.0.0.1:39197/\n    command: test-preview\n"), nil
	}}
	var log bytes.Buffer
	done := make(chan int, 1)
	go func() { done <- supervisor.Run([]string{"serve", "--state-dir", dir}, io.Discard, &log, &manifest) }()
	operator := control.NewOperator(dir)
	for deadline := time.Now().Add(5 * time.Second); ; {
		select {
		case code := <-done:
			t.Fatalf("serve exited with %d: %s", code, &log)
		default:
		}
		if operator.View(t.Context()).Availability == control.AvailabilityOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("synthetic supervisor did not become available")
		}
		time.Sleep(10 * time.Millisecond)
	}
	defer func() {
		if code := supervisor.Run([]string{"shutdown", "--state-dir", dir}, io.Discard, io.Discard, nil); code != 0 {
			t.Errorf("shutdown returned %d", code)
			return
		}
		select {
		case code := <-done:
			if code != 0 {
				t.Errorf("serve exited with %d: %s", code, &log)
			}
		case <-time.After(5 * time.Second):
			t.Error("serve did not stop")
		}
	}()
	if view, proof := operator.ViewBound(t.Context(), work.NoneContext()); proof != work.NoneContext() || view.Availability != control.AvailabilityOK || len(view.Enrollments) != 0 || calls.Load() != 0 {
		t.Fatalf("staged workspace: proof %q, view %+v, decoder calls %d", proof, view, calls.Load())
	}
	check := func(proof, project string) {
		t.Helper()
		view, got := operator.ViewBound(t.Context(), proof)
		if got != proof || view.Availability != control.AvailabilityOK || len(view.Enrollments) != 1 || !strings.HasSuffix(view.Enrollments[0].RecordKey, "@"+project) || view.Enrollments[0].SurfaceID != "preview" {
			t.Fatalf("expected %s/preview with proof %q, got %q %+v", project, proof, got, view)
		}
	}
	applyFirst()
	check(first, "first")
	applySecond()
	check(second, "second")
}
