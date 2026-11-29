//go:build !windows

package catalogueworker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func preparedTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	entries, e := os.ReadDir(dir)
	if e != nil {
		t.Fatal(e)
	}
	for _, entry := range entries {
		file := filepath.Join(dir, entry.Name())
		i, e := os.Lstat(file)
		if e != nil {
			t.Fatal(e)
		}
		v := i.Mode().String()
		if i.Mode().IsRegular() {
			b, e := os.ReadFile(file)
			if e != nil {
				t.Fatal(e)
			}
			v += string(b)
		}
		out[entry.Name()] = v
	}
	return out
}
func TestInspectPreparedReadOnlyEmptyMarkerCoherentAndInterrupted(t *testing.T) {
	for _, kind := range []string{"empty", "marker", "coherent", "missing-projection", "old-projection"} {
		t.Run(kind, func(t *testing.T) {
			cfg, deps := fixture(t)
			if kind != "empty" {
				w := openWorker(t, cfg, deps)
				if kind != "marker" {
					collectOnce(t, w)
				}
				w.Close()
			}
			switch kind {
			case "missing-projection":
				if e := os.Remove(filepath.Join(cfg.CatalogueDirectory, directoryName)); e != nil {
					t.Fatal(e)
				}
			case "old-projection":
				write(t, filepath.Join(cfg.CatalogueDirectory, directoryName), "old interrupted projection")
			}
			before := preparedTree(t, cfg.CatalogueDirectory)
			deps.Fault = func(string) error { t.Fatal("inspection attempted publication"); return errors.New("unexpected") }
			if e := InspectPrepared(context.Background(), cfg, deps); e != nil {
				t.Fatal(e)
			}
			if after := preparedTree(t, cfg.CatalogueDirectory); !reflect.DeepEqual(before, after) {
				t.Fatal("inspection claimed/reconciled state")
			}
			// Inspection retained no lock. The real worker can subsequently claim or
			// recover the same child under its established mutation rules.
			deps.Fault = nil
			w := openWorker(t, cfg, deps)
			if kind != "empty" && kind != "marker" {
				collectOnce(t, w)
			}
			w.Close()
		})
	}
}
func TestInspectPreparedRefusesUnknownIncompleteAndWrongNativeState(t *testing.T) {
	for _, kind := range []string{"unknown", "projection-only", "state-only", "wrong-marker", "wrong-native", "corrupt-native", "native-mode", "native-link", "orphan"} {
		t.Run(kind, func(t *testing.T) {
			cfg, deps := fixture(t)
			w := openWorker(t, cfg, deps)
			collectOnce(t, w)
			w.Close()
			switch kind {
			case "unknown":
				write(t, filepath.Join(cfg.CatalogueDirectory, "unknown"), "untouched")
			case "orphan":
				write(t, filepath.Join(cfg.CatalogueDirectory, ".native-inert.tmp"), "untouched")
			case "projection-only":
				os.Remove(filepath.Join(cfg.CatalogueDirectory, ownerName))
				os.Remove(filepath.Join(cfg.CatalogueDirectory, stateName))
			case "state-only":
				os.Remove(filepath.Join(cfg.CatalogueDirectory, ownerName))
				os.Remove(filepath.Join(cfg.CatalogueDirectory, directoryName))
			case "wrong-marker":
				other := cfg
				other.RootID = "rt_AQAAAAAAAAAAAAAAAAAAAA"
				b, _ := json.Marshal(owner{ownerSchema, other})
				write(t, filepath.Join(cfg.CatalogueDirectory, ownerName), string(b))
			case "wrong-native":
				b, e := os.ReadFile(filepath.Join(cfg.CatalogueDirectory, stateName))
				if e != nil {
					t.Fatal(e)
				}
				var record envelope
				if e = json.Unmarshal(b, &record); e != nil {
					t.Fatal(e)
				}
				record.Registration.RootID = "rt_AQAAAAAAAAAAAAAAAAAAAA"
				b, _ = json.Marshal(record)
				write(t, filepath.Join(cfg.CatalogueDirectory, stateName), string(b))
			case "corrupt-native":
				write(t, filepath.Join(cfg.CatalogueDirectory, stateName), "{}")
			case "native-mode":
				os.Chmod(filepath.Join(cfg.CatalogueDirectory, stateName), 0644)
			case "native-link":
				os.Remove(filepath.Join(cfg.CatalogueDirectory, stateName))
				os.Symlink("directory.json", filepath.Join(cfg.CatalogueDirectory, stateName))
			}
			before := preparedTree(t, cfg.CatalogueDirectory)
			if e := InspectPrepared(t.Context(), cfg, deps); e == nil {
				t.Fatal("invalid prepared content admitted")
			}
			if !reflect.DeepEqual(before, preparedTree(t, cfg.CatalogueDirectory)) {
				t.Fatal("refusal mutated unknown files")
			}
		})
	}
}
func TestInspectPreparedDoesNotAcquireOrDisturbWorkerLock(t *testing.T) {
	cfg, deps := fixture(t)
	w := openWorker(t, cfg, deps)
	defer w.Close()
	if e := InspectPrepared(t.Context(), cfg, deps); e != nil {
		t.Fatal(e)
	}
	if second, e := Open(t.Context(), cfg, deps); e == nil {
		second.Close()
		t.Fatal("inspection disturbed existing lock")
	}
}
