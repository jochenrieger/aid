//go:build !windows

package catalogueworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	catalogue "github.com/jochenrieger/aid/internal/catalogue"
	"github.com/jochenrieger/aid/internal/platform"
)

func move(t *testing.T, from, to string) {
	t.Helper()
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
}
func remove(t *testing.T, p string) {
	t.Helper()
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
}
func assertIdentity(t *testing.T, f *confinedFS, err error) {
	t.Helper()
	if !errors.Is(err, ErrIdentity) || !errors.Is(f.issue(), ErrIdentity) {
		t.Fatal("continuity failure was not classified as identity drift", err, f.issue())
	}
}
func TestDescendantMoveRecreationAndReplacementBeforeOpen(t *testing.T) {
	for _, kind := range []string{"move", "move-recreate", "ancestor-move", "parent-replace-inside", "file-replace", "move-after-open", "file-replace-after-open"} {
		t.Run(kind, func(t *testing.T) {
			cfg, deps := fixture(t)
			parent := filepath.Join(cfg.WorkspaceRoot, "child")
			leaf := filepath.Join(parent, "nested")
			mkdir(t, leaf)
			source := filepath.Join(leaf, "source")
			write(t, source, "authorized-original")
			outside := filepath.Join(filepath.Dir(cfg.WorkspaceRoot), "outside")
			r := &traceReader{DirectoryReader: deps.Reader}
			f := &confinedFS{ctx: context.Background(), cfg: cfg, reader: r}
			once := false
			mutate := func(p string) {
				if p != source || once {
					return
				}
				once = true
				switch kind {
				case "file-replace", "file-replace-after-open":
					move(t, source, source+"-original")
					write(t, source, "replacement")
				case "parent-replace-inside":
					move(t, leaf, leaf+"-original")
					mkdir(t, leaf)
					write(t, source, "replacement")
				case "ancestor-move":
					move(t, parent, outside)
					remove(t, filepath.Join(outside, "nested", "source"))
					write(t, filepath.Join(outside, "nested", "source"), "OUTSIDE-ONLY-CONTENT")
				default:
					move(t, leaf, outside)
					remove(t, filepath.Join(outside, "source"))
					write(t, filepath.Join(outside, "source"), "OUTSIDE-ONLY-CONTENT")
					if kind == "move-recreate" {
						mkdir(t, leaf)
						write(t, source, "replacement")
					}
				}
			}
			if strings.HasSuffix(kind, "after-open") {
				r.afterOpen = mutate
			} else {
				r.afterInfo = mutate
			}
			file, err := f.Open(source)
			if file != nil {
				file.Close()
				t.Fatal("changed descendant produced a source handle")
			}
			assertIdentity(t, f, err)
			if !once {
				t.Fatal("fault was not exercised")
			}
			if !strings.HasSuffix(kind, "after-open") {
				for _, p := range r.opened {
					if p == source {
						t.Fatal("source was opened after its metadata/lineage had changed")
					}
				}
			}
		})
	}
}
func TestHeldFileReadAndStatRequireOriginalLineageAndFile(t *testing.T) {
	for _, kind := range []string{"move", "move-recreate", "replace-file", "unlink", "stat-after-move", "replace-grandparent"} {
		t.Run(kind, func(t *testing.T) {
			cfg, deps := fixture(t)
			parent := filepath.Join(cfg.WorkspaceRoot, "child")
			leaf := filepath.Join(parent, "nested")
			mkdir(t, leaf)
			source := filepath.Join(leaf, "source")
			write(t, source, "original-file-remainder")
			f := &confinedFS{ctx: context.Background(), cfg: cfg, reader: deps.Reader}
			file, err := f.Open(source)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			first := make([]byte, 3)
			if n, err := file.Read(first); err != nil || n != 3 {
				t.Fatal(n, err)
			}
			outside := filepath.Join(filepath.Dir(cfg.WorkspaceRoot), "outside")
			switch kind {
			case "replace-file":
				move(t, source, source+"-old")
				write(t, source, "new-file")
			case "unlink":
				remove(t, source)
			case "replace-grandparent":
				move(t, parent, outside)
				mkdir(t, leaf)
				write(t, source, "new-file")
			default:
				move(t, leaf, outside)
				write(t, filepath.Join(outside, "source"), "OUTSIDE-ONLY-CONTENT")
				if kind == "move-recreate" {
					mkdir(t, leaf)
					write(t, source, "new-file")
				}
			}
			if kind == "stat-after-move" {
				_, err = file.Stat()
				assertIdentity(t, f, err)
				return
			}
			buf := bytes.Repeat([]byte{'?'}, 64)
			before := bytes.Clone(buf)
			n, err := file.Read(buf)
			assertIdentity(t, f, err)
			if n != 0 || !bytes.Equal(buf, before) {
				t.Fatal("failed read exposed bytes")
			}
		})
	}
}
func TestPostReadContinuityFailureDoesNotModifyCallerBuffer(t *testing.T) {
	cfg, deps := fixture(t)
	child := filepath.Join(cfg.WorkspaceRoot, "child")
	mkdir(t, child)
	source := filepath.Join(child, "source")
	write(t, source, "private-staged-bytes")
	r := &traceReader{DirectoryReader: deps.Reader}
	f := &confinedFS{ctx: context.Background(), cfg: cfg, reader: r}
	file, err := f.Open(source)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	roots := 0
	changed := false
	// checkedFile's pre-read check proves lineage twice. The next fresh-root
	// proof begins only after the native Read returned into its private buffer.
	r.afterRoot = func(p string) {
		if p == cfg.WorkspaceRoot {
			roots++
			if roots == 3 {
				changed = true
				move(t, child, filepath.Join(filepath.Dir(cfg.WorkspaceRoot), "outside"))
			}
		}
	}
	buf := bytes.Repeat([]byte{'?'}, 64)
	before := bytes.Clone(buf)
	n, err := file.Read(buf)
	if !changed {
		t.Fatal("post-read fault not exercised")
	}
	assertIdentity(t, f, err)
	if n != 0 || !bytes.Equal(buf, before) {
		t.Fatal("unverified staged bytes reached caller")
	}
}
func TestDirectoryAndLinkOperationsRejectMovedBindings(t *testing.T) {
	for _, kind := range []string{"list-before", "list-after", "link-before", "link-after"} {
		t.Run(kind, func(t *testing.T) {
			cfg, deps := fixture(t)
			child := filepath.Join(cfg.WorkspaceRoot, "child")
			mkdir(t, child)
			write(t, filepath.Join(child, "inside"), "inside")
			link(t, "inside", filepath.Join(child, "link"))
			r := &traceReader{DirectoryReader: deps.Reader}
			f := &confinedFS{ctx: context.Background(), cfg: cfg, reader: r}
			changed := false
			mutate := func() {
				if changed {
					return
				}
				changed = true
				outside := filepath.Join(filepath.Dir(cfg.WorkspaceRoot), "outside")
				move(t, child, outside)
				write(t, filepath.Join(outside, "OUTSIDE-ONLY-NAME"), "outside")
			}
			switch kind {
			case "list-before":
				r.afterChild = func(p string) {
					if p == child {
						mutate()
					}
				}
			case "list-after":
				r.afterEntries = func(p string) {
					if p == child {
						mutate()
					}
				}
			case "link-before":
				r.afterInfo = func(p string) {
					if p == filepath.Join(child, "link") {
						mutate()
					}
				}
			case "link-after":
				r.afterLink = func(p string) {
					if p == filepath.Join(child, "link") {
						mutate()
					}
				}
			}
			var err error
			if strings.HasPrefix(kind, "list") {
				var entries []fs.DirEntry
				entries, err = f.ReadDir(context.Background(), child)
				if len(entries) != 0 {
					t.Fatal("unverified directory names exposed")
				}
				if kind == "list-before" && len(r.listed) != 0 {
					t.Fatal("detached directory was enumerated")
				}
			} else {
				var target string
				target, err = f.Readlink(filepath.Join(child, "link"))
				if target != "" {
					t.Fatal("unverified link content exposed")
				}
				if kind == "link-before" && len(r.links) != 0 {
					t.Fatal("detached link was read")
				}
			}
			if !changed {
				t.Fatal("fault not exercised")
			}
			assertIdentity(t, f, err)
		})
	}
}
func snapshotBytes(t *testing.T, w *Worker) []byte {
	t.Helper()
	e, err := w.engine(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	state, err := w.load(e)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(state.Snapshot)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func TestWorkerIdentityDriftRetainsWholePreviousAndStops(t *testing.T) {
	cfg, deps := fixture(t)
	child := filepath.Join(cfg.WorkspaceRoot, "demo")
	mkdir(t, filepath.Join(child, ".git"))
	head := filepath.Join(child, ".git", "HEAD")
	write(t, head, strings.Repeat("a", 40)+"\n")
	r := &traceReader{DirectoryReader: deps.Reader}
	deps.Reader = r
	w := openWorker(t, cfg, deps)
	collectOnce(t, w)
	before := snapshotBytes(t, w)
	changed := false
	r.afterInfo = func(p string) {
		if p == head && !changed {
			changed = true
			outside := filepath.Join(filepath.Dir(cfg.WorkspaceRoot), "outside")
			move(t, child, outside)
			remove(t, filepath.Join(outside, ".git", "HEAD"))
			write(t, filepath.Join(outside, ".git", "HEAD"), "OUTSIDE-ONLY-CONTENT")
		}
	}
	if err := w.Run(context.Background()); !errors.Is(err, ErrIdentity) {
		t.Fatal("worker did not stop on descendant drift", err)
	}
	if !changed {
		t.Fatal("fault not exercised")
	}
	reopened := openWorker(t, cfg, deps)
	if !bytes.Equal(before, snapshotBytes(t, reopened)) {
		t.Fatal("drift changed whole previous snapshot/cache")
	}
	e, _ := reopened.engine(context.Background())
	saved, err := reopened.load(e)
	if err != nil || saved.Failure == nil || saved.Failure.Code != "source-containment" || saved.Attempt.Success {
		t.Fatal("identity drift lacked safe retained failure evidence", err)
	}
}
func TestEnumerationBudgetRetainsWholePreviousAndSafeCategory(t *testing.T) {
	for _, actual := range []bool{false, true} {
		t.Run(fmt.Sprint(actual), func(t *testing.T) {
			cfg, deps := fixture(t)
			child := filepath.Join(cfg.WorkspaceRoot, "demo")
			mkdir(t, filepath.Join(child, ".git"))
			write(t, filepath.Join(child, ".git", "HEAD"), strings.Repeat("a", 40)+"\n")
			r := &traceReader{DirectoryReader: deps.Reader}
			deps.Reader = r
			w := openWorker(t, cfg, deps)
			collectOnce(t, w)
			before := snapshotBytes(t, w)
			directoryBefore := objFile(t, filepath.Join(cfg.CatalogueDirectory, directoryName))
			if actual {
				for n := 0; n < catalogue.DirectoryEntryLimit; n++ {
					write(t, filepath.Join(cfg.WorkspaceRoot, fmt.Sprintf("entry-%05d", n)), "")
				}
				// The real existing demo directory is the 50,001st entry. No oversize
				// slice or owner-private error is fabricated; native Entries returns Limited.
			} else {
				r.entriesOutcome = func(p string, limit int) (platform.Outcome, bool) {
					if p == cfg.WorkspaceRoot {
						if limit != 50000 {
							t.Fatal("wrong actual enumeration cap", limit)
						}
						return platform.Limited, true
					}
					return platform.Found, false
				}
			}
			if err := w.runAttempt(context.Background()); !errors.Is(err, ErrCollection) {
				t.Fatal("budget did not fail collection", err)
			}
			if !bytes.Equal(before, snapshotBytes(t, w)) {
				t.Fatal("enumeration overflow changed complete previous/cache")
			}
			e, _ := w.engine(context.Background())
			saved, err := w.load(e)
			if err != nil {
				t.Fatal(err)
			}
			if saved.Failure == nil || saved.Failure.Code != "discovery-budget" {
				t.Fatal("wrong persisted typed adapter failure", saved.Failure)
			}
			after := objFile(t, filepath.Join(cfg.CatalogueDirectory, directoryName))
			if after["metadata_at"] != directoryBefore["metadata_at"] || after["generation"] != directoryBefore["generation"] || !reflect.DeepEqual(after["projects"], directoryBefore["projects"]) {
				t.Fatal("partial or fresh budget projection")
			}
			attempt := after["last_attempt"].(map[string]any)
			if attempt["success"] != false || !reflect.DeepEqual(attempt["errors"], []any{"Discovery directory budget exceeded."}) {
				t.Fatal("safe budget category not published")
			}
		})
	}
}

func TestNonBudgetEnumerationFailureKeepsOwnerCategory(t *testing.T) {
	cfg, deps := fixture(t)
	r := &traceReader{DirectoryReader: deps.Reader}
	deps.Reader = r
	w := openWorker(t, cfg, deps)
	collectOnce(t, w)
	before := snapshotBytes(t, w)
	r.entriesOutcome = func(p string, limit int) (platform.Outcome, bool) { return platform.Failed, p == cfg.WorkspaceRoot }
	if err := w.runAttempt(context.Background()); !errors.Is(err, ErrCollection) {
		t.Fatal(err)
	}
	e, _ := w.engine(context.Background())
	state, err := w.load(e)
	if err != nil {
		t.Fatal(err)
	}
	if state.Failure == nil || state.Failure.Code != "collection-failed" {
		t.Fatal("non-budget error was misclassified", state.Failure)
	}
	if !bytes.Equal(before, snapshotBytes(t, w)) {
		t.Fatal("non-budget failure changed previous")
	}
}
func TestConsumerFailureValidationDoesNotEchoInvalidPrevious(t *testing.T) {
	cfg := syntheticConfig()
	f := &confinedFS{ctx: context.Background(), cfg: cfg, reader: noReads{}}
	f.budgetError()
	engine, err := catalogue.New(catalogue.Options{FileSystem: f})
	if err != nil {
		t.Fatal(err)
	}
	result, err, ok := f.retainedFailure(engine, catalogue.Object{"root": cfg.WorkspaceRoot, "secret": "must-not-echo"})
	if !ok || !errors.Is(err, ErrOwnership) || result.Snapshot != nil || result.Directory != nil || result.Failure == nil || result.Failure.Code != "request-invalid" {
		t.Fatal("invalid previous echoed or reclassified", err)
	}
	result, err, ok = f.retainedFailure(engine, nil)
	if !ok || !errors.Is(err, ErrCollection) || result.Snapshot != nil || result.Directory != nil || result.Failure == nil || result.Failure.Code != "discovery-budget" {
		t.Fatal("budget without previous fabricated data", err)
	}
	// A continuity failure wins over a previously observed budget and is still
	// validated without any source access, even for absent previous state.
	f.identityError()
	result, err, ok = f.retainedFailure(engine, nil)
	if !ok || !errors.Is(err, ErrIdentity) || result.Failure.Code != "source-containment" {
		t.Fatal("identity precedence lost", err)
	}
}

func TestIdentityDriftStopsAccessForRemainderOfAttempt(t *testing.T) {
	cfg, deps := fixture(t)
	child := filepath.Join(cfg.WorkspaceRoot, "child")
	mkdir(t, child)
	source := filepath.Join(child, "source")
	write(t, source, "original")
	r := &traceReader{DirectoryReader: deps.Reader}
	f := &confinedFS{ctx: context.Background(), cfg: cfg, reader: r}
	file, err := f.Open(source)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	move(t, child, filepath.Join(filepath.Dir(cfg.WorkspaceRoot), "outside"))
	mkdir(t, child)
	write(t, source, "replacement")
	_, err = file.Read(make([]byte, 32))
	assertIdentity(t, f, err)
	opens, entries, links, roots := len(r.opened), len(r.listed), len(r.links), 0
	r.afterRoot = func(string) { roots++ }
	if _, err = f.Open(source); !errors.Is(err, ErrIdentity) {
		t.Fatal(err)
	}
	if _, err = f.ReadDir(context.Background(), cfg.WorkspaceRoot); !errors.Is(err, ErrIdentity) {
		t.Fatal(err)
	}
	if _, err = f.Lstat(source); !errors.Is(err, ErrIdentity) {
		t.Fatal(err)
	}
	if _, err = f.Readlink(filepath.Join(child, "link")); !errors.Is(err, ErrIdentity) {
		t.Fatal(err)
	}
	if roots != 0 || len(r.opened) != opens || len(r.listed) != entries || len(r.links) != links {
		t.Fatal("filesystem access resumed after identity failure")
	}
}
func TestIdentityFailureStillStopsRunWhenFailurePublicationFails(t *testing.T) {
	for _, stage := range []string{stateName + ":rename", stateName + ":sync", directoryName + ":write", directoryName + ":sync"} {
		t.Run(stage, func(t *testing.T) {
			cfg, deps := fixture(t)
			child := filepath.Join(cfg.WorkspaceRoot, "demo")
			mkdir(t, filepath.Join(child, ".git"))
			head := filepath.Join(child, ".git", "HEAD")
			write(t, head, strings.Repeat("a", 40)+"\n")
			r := &traceReader{DirectoryReader: deps.Reader}
			deps.Reader = r
			w := openWorker(t, cfg, deps)
			collectOnce(t, w)
			before := readGeneration(cfg)
			changed := false
			r.afterInfo = func(p string) {
				if p == head && !changed {
					changed = true
					move(t, child, filepath.Join(filepath.Dir(cfg.WorkspaceRoot), "outside"))
				}
			}
			w.deps.Fault = func(p string) error {
				if changed && p == stage {
					return errors.New("synthetic fault")
				}
				return nil
			}
			err := w.Run(context.Background())
			if !changed || !errors.Is(err, ErrIdentity) || (!errors.Is(err, ErrPublication) && !errors.Is(err, ErrUncertain)) {
				t.Fatal("publication failure lost terminal identity classification", err)
			}
			if !errors.Is(w.LastError(), ErrIdentity) || readGeneration(cfg) != before {
				t.Fatal("identity failure resumed or changed successful generation")
			}
		})
	}
}
