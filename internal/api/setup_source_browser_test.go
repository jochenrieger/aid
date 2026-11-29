package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	catalogue "github.com/jochenrieger/aid/internal/catalogue"
	"github.com/jochenrieger/aid/internal/platform"
	"github.com/jochenrieger/aid/internal/setupstore"
	"github.com/jochenrieger/aid/internal/web"
	"github.com/jochenrieger/aid/internal/work"
)

// The explicit browser gate serves one native authored source fixture per case.
// Never call Application.Run: neither observation scheduling nor collection is
// part of this gate. Default Go tests do not start Node or a browser.
func TestSourceBrowserIntegration(t *testing.T) {
	if os.Getenv("AID_TEST_SOURCE_BROWSER") != "1" {
		t.Skip("explicit native browser gate: AID_TEST_SOURCE_BROWSER=1")
	}
	native, _ := platform.SystemDirectoryReader()
	if runtime.GOOS != "darwin" || !platform.Supported() || native == nil {
		t.Fatal("explicit source browser gate requires native Darwin/cgo; NOT RUN")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("explicit source browser gate requires Node and pinned Playwright; NOT RUN")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		kind  string
		width int
	}{{"project", 1440}, {"fleet", 1440}, {"both", 1440}, {"both", 390}, {"drift", 1440}, {"expired", 1440}, {"partial", 1440}, {"uncertain", 1440}, {"external", 1440}} {
		t.Run(fmt.Sprintf("%s-%d", tc.kind, tc.width), func(t *testing.T) {
			f := newSourceAPIApp(t, tc.kind == "external")
			initialRevision := f.app.Setup.Store.View().Revision
			f.now = time.Now().UTC() // UI and server agree on the ten-minute lifetime.
			if tc.kind == "partial" {
				f.fault = "fleet-create"
			} else if tc.kind == "uncertain" {
				f.fault = "project-sync"
			}
			// A fixed empty projection is valid authored input, not evidence that
			// the requested source has been collected. No producer runs here.
			empty := work.New(work.Config{Fixture: "empty"})
			projection := empty.View().Directory
			empty.Close()
			if err := os.WriteFile(filepath.Join(f.config.Work.Directory, "directory.json"), projection, 0600); err != nil {
				t.Fatal(err)
			}
			var worker *sourceBrowserWorker
			if f.app.catalogue != nil {
				worker = &sourceBrowserWorker{sourceAPIWorker: f.worker}
				f.app.catalogue.mu.Lock()
				f.app.catalogue.worker = worker
				f.app.catalogue.mu.Unlock()
			}
			config := f.app.server.Handler.(*Handler).config
			config.Assets = web.Assets()
			handler, err := New(config)
			if err != nil {
				t.Fatal(err)
			}
			// Serialize the actual handlers with the test's clock/file boundary.
			// There is no control route, response substitution or ambient fault flag.
			var mu sync.Mutex
			var previews, applies, refreshes int
			var boundaryErr error
			f.app.server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch r.URL.Path {
				case setupSourcePreviewPath:
					previews++
				case setupSourceApplyPath:
					applies++
					if applies == 1 && tc.kind == "drift" {
						boundaryErr = os.WriteFile(filepath.Join(f.physical, "example", "PROJECT.yml"), []byte("# concurrent authored editor\n"), 0644)
					} else if applies == 1 && tc.kind == "expired" {
						f.now = f.now.Add(11 * time.Minute)
					}
				case "/api/v1/work/refresh":
					refreshes++
				}
				handler.ServeHTTP(w, r)
			})
			done := make(chan error, 1)
			go func() { done <- f.app.server.Serve(f.app.listener) }()
			t.Cleanup(func() {
				f.app.shutdown()
				f.app.Close()
				select {
				case err := <-done:
					if err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, os.ErrClosed) {
						t.Error("fixture server shutdown", err)
					}
				case <-time.After(3 * time.Second):
					t.Error("fixture server did not join")
				}
			})
			input, _ := json.Marshal(map[string]any{"base": f.app.URL, "tokenFile": f.app.TokenFile, "scenario": tc.kind, "width": tc.width, "rootId": f.request.RootID, "rootPath": f.logical})
			ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, node, filepath.Join(root, "internal/web/tests/browser/setup-source-native.mjs"))
			cmd.Dir, cmd.Stdin = root, bytes.NewReader(input)
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Run(); err != nil {
				t.Fatalf("native source browser failed: %v\n%s", err, stderr.String())
			}
			var report struct {
				Checks  int                      `json:"checks"`
				Applies []setupstore.SourceApply `json:"applies"`
			}
			if err := json.Unmarshal(stdout.Bytes(), &report); err != nil || report.Checks < 15 {
				t.Fatal("missing browser completion report", err, stdout.String())
			}
			mu.Lock()
			defer mu.Unlock()
			wantPreviews, wantApplies := 1, 2
			if tc.kind == "both" {
				wantPreviews, wantApplies = 2, 3
			} else if tc.kind == "external" {
				wantApplies = 1
			}
			if boundaryErr != nil || previews != wantPreviews || applies != wantApplies || refreshes > 1 {
				t.Fatal("request boundary", boundaryErr, previews, applies, refreshes)
			}
			wantRefresh := tc.kind == "both"
			if refreshes != map[bool]int{true: 1, false: 0}[wantRefresh] || worker != nil && worker.refreshes.Load() != int32(refreshes) {
				t.Fatal("automatic, duplicate or unforwarded refresh", refreshes)
			}
			if f.app.Setup.Store.View().Revision != initialRevision || len(f.app.Setup.Store.View().Setup.Bindings) != 0 {
				t.Fatal("source flow changed private revision or fabricated a binding")
			}
			sourceBrowserDisk(t, f, tc.kind)
			if tc.kind == "partial" || tc.kind == "uncertain" {
				want := []setupstore.SourceResult{{Target: "PROJECT.yml", Outcome: "applied", Visible: true}, {Target: "fleet.yml", Outcome: "failed", Reason: optional("write-failed")}}
				if tc.kind == "uncertain" {
					want[0].Outcome, want[0].Reason = "failed", optional("durability-uncertain")
					want[1].Outcome, want[1].Reason = "refused", optional("earlier-file-failed")
				}
				if len(report.Applies) != 1 || !reflect.DeepEqual(report.Applies[0].Results, want) || report.Applies[0].Refreshed {
					t.Fatal("actual partial/uncertain result", report.Applies)
				}
			}
			t.Logf("%d actual API/UI assertions; preview=%d apply=%d refresh=%d; native disk and retained private-state checks passed", report.Checks, previews, applies, refreshes)
		})
	}
}

// The existing worker seam acknowledges one explicit request without collecting
// or publishing a new projection. Queue acceptance cannot invent completion.
type sourceBrowserWorker struct {
	*sourceAPIWorker
	refreshes atomic.Int32
}

func (w *sourceBrowserWorker) Refresh() error { w.refreshes.Add(1); return nil }

func sourceBrowserDisk(t *testing.T, f *sourceAPIApp, kind string) {
	t.Helper()
	wantProject := kind != "fleet" && kind != "external" && kind != "expired"
	wantFleet := kind == "fleet" || kind == "both"
	for _, target := range []struct {
		name string
		want bool
	}{{"example/PROJECT.yml", wantProject}, {"fleet.yml", wantFleet}} {
		raw, err := os.ReadFile(filepath.Join(f.physical, target.name))
		if !target.want {
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatal("unexpected source publication", target.name, err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if kind == "drift" {
			if string(raw) != "# concurrent authored editor\n" {
				t.Fatal("drift overwrote the editor")
			}
			continue
		}
		obj, err := catalogue.ParseFleetSource(raw)
		if err != nil {
			t.Fatal("published YAML invalid", err)
		}
		if target.name == "example/PROJECT.yml" {
			expected := map[string]any{"schema": "cag-project/2", "name": "Example", "kind": "personal", "org": "jr", "hosting": "local", "phase": "build", "cadence": "weekly", "importance": "normal", "entry": "README.md"}
			if !reflect.DeepEqual(map[string]any(obj), expected) {
				t.Fatal("published PROJECT values differ", obj)
			}
		} else {
			projects, ok := obj["projects"].([]any)
			if obj["schema"] != "cag-fleet/1" || !ok || len(projects) != 1 {
				t.Fatal("published fleet", obj)
			}
			expected := map[string]any{"path": "example", "classification": "project", "development_state": "active", "note": "Synthetic authored project"}
			if !reflect.DeepEqual(projects[0], expected) {
				t.Fatal("published fleet values differ", projects)
			}
		}
	}
	entry, err := os.ReadFile(filepath.Join(f.physical, "example", "README.md"))
	if err != nil || string(entry) != "authored entry never read" {
		t.Fatal("entry was changed", err)
	}
	for _, directory := range []string{f.physical, filepath.Join(f.physical, "example")} {
		entries, err := os.ReadDir(directory)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".aid-source-") {
				t.Fatal("owned source temporary leaked", e.Name())
			}
		}
	}
}
