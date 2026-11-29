package servicesettings

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/state"
)

func TestStoreMemorySaveAndQuery(t *testing.T) {
	s := OpenMemory("host-1")
	defer s.Close()
	v := s.View()
	if !v.Available || v.Persistent || v.Revision != 0 || v.Settings != nil {
		t.Fatalf("unexpected initial view: %+v", v)
	}
	if cur := s.Current(); cur != Default() {
		t.Fatalf("expected Default(), got %+v", cur)
	}
	if !s.SourceEnabled("ddev") || !s.SourceEnabled("containers") || !s.SourceEnabled("tailscale") || !s.SourceEnabled("launchd-runtime") || !s.SourceEnabled("native") {
		t.Fatal("all sources should default to enabled")
	}

	next := Default()
	next.Sources.DDEV = false
	next.Sources.Tailscale = false
	next.ContainerRuntime = "colima"

	saved, err := s.Save(next, 0)
	if err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	if saved.Revision != 1 || saved.Settings == nil || *saved.Settings != next {
		t.Fatalf("unexpected saved view: %+v", saved)
	}
	if s.SourceEnabled("ddev") || s.SourceEnabled("tailscale") || !s.SourceEnabled("containers") || !s.SourceEnabled("native") {
		t.Fatal("SourceEnabled did not reflect saved settings")
	}
	if got := s.ContainerRuntime(); got != "colima" {
		t.Fatalf("ContainerRuntime = %q, want colima", got)
	}

	// Saving identical settings is a no-op and keeps revision 1.
	same, err := s.Save(next, 1)
	if err != nil || same.Revision != 1 {
		t.Fatalf("idempotent save failed: rev=%d err=%v", same.Revision, err)
	}

	// Stale revision conflicts.
	if _, err := s.Save(Default(), 0); err != ErrConflict {
		t.Fatalf("expected ErrConflict, got %v", err)
	}
	// Invalid runtime fails validation.
	bad := Default()
	bad.ContainerRuntime = "bogus"
	if _, err := s.Save(bad, 1); err != ErrInvalid {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
}

func TestDecodeStrict(t *testing.T) {
	valid := json.RawMessage(`{"sources":{"containers":true,"ddev":false,"tailscale":true,"launchd":false},"containerRuntime":"podman"}`)
	got, ok := Decode(valid)
	if !ok || got.Sources.DDEV || got.Sources.Launchd || !got.Sources.Containers || !got.Sources.Tailscale || got.ContainerRuntime != "podman" {
		t.Fatalf("Decode valid failed: ok=%v got=%+v", ok, got)
	}
	for _, raw := range []string{
		`{}`,
		`{"sources":{"containers":true,"ddev":true,"tailscale":true},"containerRuntime":"auto"}`,
		`{"sources":{"containers":true,"ddev":true,"tailscale":true,"launchd":true,"extra":true},"containerRuntime":"auto"}`,
		`{"sources":{"containers":"true","ddev":true,"tailscale":true,"launchd":true},"containerRuntime":"auto"}`,
		`{"sources":{"containers":true,"ddev":true,"tailscale":true,"launchd":true},"containerRuntime":"auto","extra":1}`,
	} {
		if _, ok := Decode(json.RawMessage(raw)); ok {
			t.Fatalf("expected Decode to reject %s", raw)
		}
	}
}

func TestStoreOpenFilePersistence(t *testing.T) {
	if !state.NamesPersistent() {
		t.Skipf("persistence disabled on %s", runtime.GOOS)
	}
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	s := OpenFile(dir, "host-a")
	want := Default()
	want.Sources.Launchd = false
	want.ContainerRuntime = "docker-desktop"
	if _, err := s.Save(want, 0); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	s.Close()

	reopened := OpenFile(dir, "host-a")
	defer reopened.Close()
	v := reopened.View()
	if !v.Available || !v.Persistent || v.Revision != 1 || v.Settings == nil || *v.Settings != want {
		t.Fatalf("reopened view mismatch: %+v", v)
	}

	// Foreign host marks store unavailable without touching the file.
	foreign := OpenFile(dir, "host-other")
	defer foreign.Close()
	fv := foreign.View()
	if fv.Available || fv.Reason == nil || *fv.Reason != names.ReasonForeignHost {
		t.Fatalf("expected foreign-host unavailable, got %+v", fv)
	}
}
