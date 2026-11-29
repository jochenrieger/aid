//go:build unix

package control

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jochenrieger/aid/internal/adapters"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestManifestCacheReadsAndInvalidates(t *testing.T) {
	requireNativeCatalogue(t)
	tree := newSourceTree(t)
	original := manifest("site", "  - id: dev\n    url: http://127.0.0.1:39120\n    up: pnpm dev\n")
	root := tree.project("site", original)
	source := tree.source()
	path := filepath.Join(root, manifestName)
	resolve := func(t *testing.T, want int) {
		t.Helper()
		records, err := source.Resolve()
		if err != nil || len(records) != want {
			t.Fatalf("records=%d err=%v", len(records), err)
		}
	}
	write := func(value string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	resolve(t, 1)
	cached := source.manifests[root]
	resolve(t, 1)
	if &cached.parsed.surfaces[0] != &source.manifests[root].parsed.surfaces[0] {
		t.Fatal("unchanged bytes reparsed")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	changed := bytes.Replace([]byte(original), []byte("pnpm dev"), []byte("pnpm run"), 1)
	write(string(changed))
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	resolve(t, 1)
	if source.manifests[root].parsed.surfaces[0].up != "pnpm run" {
		t.Fatal("restored mtime concealed edit")
	}
	for _, kind := range []string{"unsafe", "invalid", "replaced", "removed", "symlink", "oversized"} {
		t.Run(kind, func(t *testing.T) {
			write(original)
			resolve(t, 1)
			switch kind {
			case "unsafe":
				err = os.Chmod(path, 0666)
			case "invalid":
				write("schema: [broken")
			case "replaced":
				replacement := path + ".replacement"
				err = os.WriteFile(replacement, []byte(original), 0666)
				if err == nil {
					err = os.Chmod(replacement, 0666)
					if err == nil {
						err = os.Rename(replacement, path)
					}
				}
			case "removed":
				err = os.Remove(path)
			case "symlink":
				err = os.Remove(path)
				if err == nil {
					err = os.Symlink("missing", path)
				}
			case "oversized":
				write(string(make([]byte, maxManifestBytes+1)))
			}
			if err != nil {
				t.Fatal(err)
			}
			resolve(t, 0)
			if len(source.manifests) != 0 {
				t.Fatal("failed read/validation retained cache")
			}
			if err = os.Remove(path); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			write(original)
			resolve(t, 1)
		})
	}
	// An atomic safe replacement with different bytes is read immediately too.
	if err = os.WriteFile(path+".new", changed, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
	resolve(t, 1)
	if source.manifests[root].parsed.surfaces[0].up != "pnpm run" {
		t.Fatal("replacement concealed edit")
	}
}

func TestManifestCachePrunedAndBounded(t *testing.T) {
	c := &catalogueSource{manifests: map[string]cachedManifest{}}
	rows := []map[string]any{}
	for i := 0; i < maxSourceProjects; i++ {
		root := fmt.Sprintf("/synthetic/project-%d", i)
		rows = append(rows, map[string]any{"id": fmt.Sprintf("project:p-%d", i), "record_key": fmt.Sprintf("project:p-%d@p", i), "repository": root, "kind": "project"})
		c.manifests[root] = cachedManifest{}
	}
	load := func(rows []map[string]any) { data, _ := json.Marshal(map[string]any{"projects": rows}); c.load(data) }
	load(rows)
	if len(c.manifests) != maxSourceProjects {
		t.Fatal("valid current roots pruned")
	}
	load(rows[:1])
	if len(c.manifests) != 1 {
		t.Fatal("old roots retained")
	}
	load(rows)
	rows = append(rows, map[string]any{"id": "project:excess", "record_key": "project:excess@p", "repository": "/synthetic/excess", "kind": "project"})
	load(rows)
	if c.failure == nil || len(c.manifests) != 0 {
		t.Fatal("over-limit catalogue retained cache")
	}
}

func TestDeclarationRefreshSharedThirtySecondClock(t *testing.T) {
	requireNativeCatalogue(t)
	tree := newSourceTree(t)
	root := tree.project("site", manifest("site", "  - id: dev\n    url: http://127.0.0.1:39120\n    up: pnpm dev\n"))
	source := tree.source()
	h := newHarness(t)
	s := h.supervise()
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	s.config.Now = func() time.Time { return now }
	s.config.Source = source
	s.refreshSource(true)
	proof, ok := source.SourceContext()
	if !ok {
		t.Fatal("proof")
	}
	before := s.View(t.Context()).Enrollments[0]
	if err := os.WriteFile(filepath.Join(root, manifestName), []byte(manifest("site", "  - id: dev\n    url: http://127.0.0.1:39120\n    up: pnpm run\n  - id: preview\n    url: http://127.0.0.1:39121\n    up: pnpm preview\n")), 0600); err != nil {
		t.Fatal(err)
	}
	for second := 1; second < 30; second++ {
		now = now.Add(time.Second)
		e, _ := s.ViewBound(t.Context(), proof)
		s.refreshSource(false) // same gate used by background and legacy socket views
		if len(e.Enrollments) != 1 || e.Enrollments[0].Revision != before.Revision {
			t.Fatalf("early refresh at %d", second)
		}
	}
	now = now.Add(time.Second)
	e, _ := s.ViewBound(t.Context(), proof)
	if len(e.Enrollments) != 2 {
		t.Fatal("new declaration missing at 30 seconds")
	}
	for _, item := range e.Enrollments {
		if item.ID == before.ID && item.Revision <= before.Revision {
			t.Fatal("edit missing at 30 seconds")
		}
	}
	// Background refresh resets exactly the same view budget.
	now = now.Add(30 * time.Second)
	s.refreshSource(false)
	at := s.sourceAt
	now = now.Add(29 * time.Second)
	s.ViewBound(t.Context(), proof)
	if !s.sourceAt.Equal(at) {
		t.Fatal("view bypassed background budget")
	}
}

// Real safe manifest/config reads behind injected manager and engine seams.
// No manager executable runs and the only files are authored temporary files.
func refreshDDEVFiles(t *testing.T, h *ddevHarness) (change func(string), cache func()) {
	t.Helper()
	home := filepath.Join(filepath.Dir(h.root), "home")
	write := func(path, value string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	global := filepath.Join(home, ".ddev", "global_config.yaml")
	write(global, "last_started_version: v1.25.5\n")
	write(filepath.Join(home, ".ddev", "project_list.yaml"), "synthetic-project:\n  approot: "+h.root+"\n")
	h.write(".ddev/config.yaml", "name: synthetic-project\ntype: php\nadditional_hostnames: [vite.synthetic-project]\nweb_environment:\n  - VITE_SERVER_URI="+viteValue+"\n", 0600)
	original := manifest("site", "  - id: web\n    url: "+webURL+"\n    up: ddev start && ddev vite\n    health: [/, "+viteURL+"]\n")
	path := filepath.Join(h.root, manifestName)
	write(path, original)
	c := &catalogueSource{}
	h.source.hook(func() {
		c.mu.Lock()
		parsed, err := c.readManifest(h.root)
		c.mu.Unlock()
		if err != nil {
			h.source.set(nil, err)
			return
		}
		h.source.set(h.ddevDeclared(adapters.ReadDDEVSource(home, h.root), parsed.surfaces...), nil)
	})
	h.observer.project = func(_, _ string, o *ddevObservation) {
		facts := adapters.ReadDDEVSource(home, h.root)
		o.Inputs, o.HooksAbsent = facts.Digest, facts.HooksAbsent
		if facts.GlobalConfigProblem != "" {
			o.Code = facts.GlobalConfigProblem
			o.LocalOnly = false
		}
	}
	return func(kind string) {
			switch kind {
			case "manifest":
				write(path, strings.Replace(original, "health: [/", "health: [/changed", 1))
			case "hook":
				write(global, "last_started_version: v1.25.5\nhooks:\n  pre-start:\n    - exec: echo synthetic\n")
			case "override":
				write(filepath.Join(home, ".ddev", "global_config.extra.yaml"), "{}\n")
			}
		}, func() {
			h.s.refreshSource(true)
			at := h.s.sourceAt
			h.s.refreshSource(false)
			if !h.s.sourceAt.Equal(at) {
				t.Fatal("background refresh not cached")
			}
		}
}

func TestCachedRefreshDDEVActionBoundariesReadFiles(t *testing.T) {
	requireNativeCatalogue(t)
	for _, boundary := range []string{"start", "external-stop", "application-phase"} {
		for _, kind := range []string{"manifest", "hook", "override"} {
			t.Run(boundary+"/"+kind, func(t *testing.T) {
				h := newDDEVHarness(t)
				change, cache := refreshDDEVFiles(t, h)
				if boundary == "external-stop" {
					h.runningElsewhere("healthy")
				}
				h.supervise()
				if boundary == "external-stop" {
					h.await(h.web, "external", func(e Entry) bool { return e.State == StateExternal && e.CanStop })
				}
				cache()
				h.s.mu.Lock()
				before := h.s.current[h.web].Snapshot
				h.s.mu.Unlock()
				var stopSawFresh atomic.Bool
				if boundary == "external-stop" {
					h.processes.prepare = func(l launch, child *fakeChild) {
						h.s.mu.Lock()
						changed := h.s.current[h.web].Snapshot != before
						h.s.mu.Unlock()
						stopSawFresh.Store(changed)
						h.observer.set(func(o *ddevObservation) { o.Containers = nil })
						child.exit(true, true)
					}
				}
				if boundary == "application-phase" {
					h.scriptedManager()
					scripted := h.processes.prepare
					h.processes.prepare = func(l launch, c *fakeChild) {
						scripted(l, c)
						if l.Args[len(l.Args)-1] == "start" {
							cache()
							change(kind)
						}
					}
				} else {
					change(kind)
				}
				action := ActionStart
				if boundary == "external-stop" {
					action = ActionStop
				}
				_, err := h.act(h.web, action)
				if err == nil {
					h.await(h.web, "refused", func(e Entry) bool { return e.State != StateStarting && e.State != StateStopping })
				}
				want := 0
				if boundary == "application-phase" {
					want = 1
				}
				// External Stop deliberately skips hooks and retains the exact
				// accepted target across declaration edits. Freshness must not
				// turn those edits into new Stop semantics.
				if boundary == "external-stop" && kind != "override" {
					want = 1
					if !stopSawFresh.Load() {
						t.Fatal("Stop invoked without fresh source facts")
					}
					if got := strings.Join(h.arguments(), "|"); got != "--skip-hooks stop" {
						t.Fatal(got)
					}
				}
				if h.processes.count() != want || h.sessions.count() != 0 {
					t.Fatalf("invocations=%v sessions=%d err=%v", h.arguments(), h.sessions.count(), err)
				}
				if boundary == "application-phase" && !h.receiptExists(h.web) {
					t.Fatal("partial environment lost receipt")
				}
			})
		}
	}
}

func TestCachedRefreshExternalLeafAndTreeReadManifest(t *testing.T) {
	for _, tree := range []bool{false, true} {
		t.Run(fmt.Sprint(tree), func(t *testing.T) {
			var h *leafHarness
			if tree {
				h, _ = newTreeHarness(t)
			} else {
				h = newLeafHarness(t)
				h.serveElsewhere()
			}
			change := refreshCommandFile(t, h.sourceHarness)
			h.supervise()
			h.verified()
			h.s.refreshSource(true)
			h.s.refreshSource(false)
			// Change the actual file after the cached pass, before the worker.
			change()
			if _, err := h.act(h.dev, ActionStop); err != nil {
				t.Fatal(err)
			}
			refused := h.await(h.dev, "refused", func(e Entry) bool { return e.State != StateStopping })
			if refused.Reason != ReasonStaleRequest {
				t.Fatalf("wrong refusal: %+v", refused)
			}
			if len(h.control.signals()) != 0 || h.receiptExists(h.dev) {
				t.Fatal("stale declaration signalled target")
			}
		})
	}
}

func TestCachedRefreshOwnedDDEVStopReadsFiles(t *testing.T) {
	requireNativeCatalogue(t)
	for _, kind := range []string{"manifest", "hook", "override"} {
		t.Run(kind, func(t *testing.T) {
			h := newDDEVHarness(t)
			change, cache := refreshDDEVFiles(t, h)
			h.supervise()
			h.scriptedManager()
			if _, err := h.do(h.web, ActionStart); err != nil {
				t.Fatal(err)
			}
			running := h.await(h.web, "running", settled(StateRunning))
			cache()
			change(kind)
			h.do(h.web, ActionStop)
			if kind == "manifest" {
				h.await(h.web, "stopped", settled(StateStopped))
				if got := strings.Join(h.arguments(), "|"); got != "start|vite|stop" || h.receiptExists(h.web) {
					t.Fatalf("%s", got)
				}
			} else {
				held := h.await(h.web, "held", func(e Entry) bool { return !e.CanStop && e.State != StateStopping })
				if h.processes.count() != 2 || !h.receiptExists(h.web) || held.RunID != running.RunID {
					t.Fatal("unsafe Stop invoked or accepted run lost")
				}
			}
		})
	}
}

func TestLegacyEnrollmentRefreshSharesClock(t *testing.T) {
	h := newHarness(t)
	declaration := h.commandEnrollment()
	id := h.enroll(declaration)
	s := h.supervise()
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	s.config.Now = func() time.Time { return now }
	s.refreshSource(true)
	before := s.View(t.Context()).Enrollments[0]
	declaration.Label = "Changed label"
	h.enroll(declaration)
	for second := 1; second < 30; second++ {
		now = now.Add(time.Second)
		s.refreshSource(false)
		e := s.View(t.Context()).Enrollments[0]
		if e.ID != id || e.Revision != before.Revision {
			t.Fatal("legacy enrollment refreshed early")
		}
	}
	now = now.Add(time.Second)
	s.refreshSource(false)
	if e := s.View(t.Context()).Enrollments[0]; e.Label != declaration.Label || e.Revision <= before.Revision {
		t.Fatal("legacy enrollment missing at interval")
	}
}

// Keep native/process observation injected while exercising the actual safe
// manifest read and parse cache at both command action boundaries.
func refreshCommandFile(t *testing.T, h *sourceHarness) func() {
	t.Helper()
	path := filepath.Join(h.root, manifestName)
	original := manifest("gallery", "  - id: dev\n    url: "+devOpenURL+"\n    up: pnpm dev\n    health: /api/health\n")
	write := func(value string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(original)
	c := &catalogueSource{}
	h.source.hook(func() {
		c.mu.Lock()
		parsed, err := c.readManifest(h.root)
		c.mu.Unlock()
		if err != nil {
			h.source.set(nil, err)
			return
		}
		records := projectRecords(catalogueProject{id: "project:gallery", recordKey: "project:gallery@gallery", root: h.root}, parsed)
		for i := range records {
			records[i].StartSeconds, records[i].StopSeconds = 1, 1
		}
		h.source.set(records, nil)
	})
	return func() { write(strings.Replace(original, "pnpm dev", "pnpm run", 1)) }
}

func TestCachedRefreshCommandStartReadsManifest(t *testing.T) {
	for _, afterAccept := range []bool{false, true} {
		t.Run(fmt.Sprint(afterAccept), func(t *testing.T) {
			h := newSourceHarness(t)
			change := refreshCommandFile(t, h)
			h.supervise()
			h.s.refreshSource(true)
			h.s.refreshSource(false)
			if afterAccept {
				// The fresh resolution itself reads the edited file immediately before spawn.
				h.source.mu.Lock()
				read := h.source.onResolve
				h.source.mu.Unlock()
				h.source.hook(func() {
					if h.entry(h.dev).State == StateStarting {
						change()
					}
					read()
				})
			} else {
				change()
			}
			_, err := h.act(h.dev, ActionStart)
			if afterAccept {
				if err != nil {
					t.Fatal(err)
				}
				refused := h.await(h.dev, "refused", func(e Entry) bool { return e.State != StateStarting })
				if refused.Reason != ReasonStaleRequest {
					t.Fatalf("wrong refusal: %+v", refused)
				}
			} else if reasonOf(err) != "conflict/stale_request" {
				t.Fatalf("wrong refusal: %v", err)
			}
			if h.sessions.count() != 0 || h.receiptExists(h.dev) {
				t.Fatal("changed manifest executed")
			}
		})
	}
}

type cadenceSource struct {
	fakeSource
	checks int
}

func (c *cadenceSource) SourceContext() (string, bool) { c.checks++; return boundTestContext, true }

func TestBackgroundProofCadenceAndThirtySecondRefresh(t *testing.T) {
	h := newHarness(t)
	s := h.supervise()
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	s.config.Now = func() time.Time { return now }
	source := &cadenceSource{}
	resolutions := 0
	source.hook(func() { resolutions++ })
	s.config.Source = source
	s.refreshSource(true)
	source.checks = 0
	for round := 0; round < 15; round++ {
		now = now.Add(2 * time.Second)
		checks := source.checks
		s.refreshBackground(round)
		want := 0
		if round%3 == 0 || round == 14 {
			want = 1
		}
		if source.checks-checks != want {
			t.Fatalf("round %d: context checks=%d want=%d", round, source.checks-checks, want)
		}
		if resolutions != 1 && round < 14 {
			t.Fatal("early declaration refresh")
		}
	}
	if resolutions != 2 || !s.sourceAt.Equal(now) {
		t.Fatal("background missed the 30-second boundary")
	}
}

// A withdrawn declared entry that settles while declarations are unavailable
// stays visible with its source block; it leaves only after a resolve succeeds.
func TestWithdrawnEntryStaysWhileDeclarationsFail(t *testing.T) {
	h := newDDEVHarness(t, viteSurface(skipVite))
	h.supervise()
	h.scriptedManager()
	h.do(h.web, ActionStart)
	h.await(h.web, "running", settled(StateRunning))
	h.source.set(nil, nil)
	h.s.refreshSource(true)
	h.await(h.web, "removed but stoppable", func(e Entry) bool { return e.CanStop && !e.CanStart })
	h.source.set(nil, errors.New("source-catalogue-missing"))
	h.s.refreshSource(true)
	h.do(h.web, ActionStop)
	h.await(h.web, "stopped under a failing source", func(e Entry) bool {
		return !e.CanStop && e.Reason == ReasonSourceUnavailable
	})
	time.Sleep(20 * h.s.config.Tick)
	if !h.has(h.web) {
		t.Fatal("the entry left while declarations were unavailable")
	}
	h.source.set(nil, nil)
	h.s.refreshSource(true)
	h.awaitThat("the entry leaves once declarations resolve", func() bool { return !h.has(h.web) })
}
