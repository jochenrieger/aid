//go:build !windows

package setupstore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jochenrieger/aid/internal/platform"
)

type sourceFixture struct {
	store                         *Store
	root, candidate, dir, project string
	request                       SourceRequest
	now                           time.Time
	authority                     SourceAuthority
	reader                        platform.DirectoryReader
}

// The production location policy rejects system temporary directories. Native
// tests inject an explicitly authored logical root and map only that exact
// root to their own temporary tree; all writes still use held native handles.
type sourcePolicyPlatform struct {
	Platform
	logical, physical string
}

func (p sourcePolicyPlatform) Home() (string, error) { return "/Users/synthetic", nil }
func (p sourcePolicyPlatform) Inspect(name string) (Proof, error) {
	if name == p.logical {
		name = p.physical
	}
	return p.Platform.Inspect(name)
}

type sourceMappedReader struct {
	underlying        platform.DirectoryReader
	logical, physical string
}

func (r sourceMappedReader) OpenRoot(ctx context.Context, name string) (platform.Directory, platform.Outcome) {
	if name != r.logical {
		return nil, platform.Failed
	}
	return r.underlying.OpenRoot(ctx, r.physical)
}

func newSourceFixture(t *testing.T) *sourceFixture {
	t.Helper()
	reader, _ := platform.SystemDirectoryReader()
	if reader == nil {
		t.Skip("native metadata reader unavailable")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &sourceFixture{dir: base, root: filepath.Join(base, "workspace"), project: filepath.Join(base, "workspace", "example"), reader: reader, now: time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)}
	if err := os.MkdirAll(f.project, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.project, "README.md"), []byte("synthetic entry, never read"), 0644); err != nil {
		t.Fatal(err)
	}
	rid, pid := must(NewID(PrefixRoot)), must(NewID(PrefixProducer))
	cat := filepath.Join(base, "state", "catalogue-providers", pid, "catalogue")
	if err := os.MkdirAll(cat, 0700); err != nil {
		t.Fatal(err)
	}
	native := SystemPlatform()
	logicalRoot := "/Users/synthetic/workspaces/fixture"
	p := sourcePolicyPlatform{Platform: native, logical: logicalRoot, physical: f.root}
	reader = sourceMappedReader{underlying: reader, logical: logicalRoot, physical: f.root}
	f.reader = reader
	rp, cp := must(p.Inspect(f.root)), must(p.Inspect(cat))
	r, c := rp.Evidence(), cp.Evidence()
	f.authority = SourceAuthority{Mode: ModeBundled, ProducerID: pid, Context: "synthetic-current-selection", Confirmed: true, WorkerOwned: true}
	f.store = OpenMemory(Config{HostID: testHost, Platform: p, Policy: Policy{StateDirectory: filepath.Join(base, "state")}, Running: Running{ProducerID: pid, Mode: ModeBundled, WorkspaceRoot: logicalRoot, CatalogueDirectory: cat}, Now: func() time.Time { return f.now }, Source: &SourceDependencies{Reader: reader, Authority: func(context.Context) (SourceAuthority, error) { return f.authority, nil }}})
	f.store.core.ValuePtrLocked().Workspace.Root = &Root{RootID: rid, Path: logicalRoot, Evidence: r}
	f.store.core.ValuePtrLocked().AppliedProvider = &AppliedProvider{ProducerID: &pid, Mode: ModeBundled, RootID: &rid, WorkspaceRoot: &logicalRoot, RootEvidence: &r, CatalogueDirectory: &cat, CatalogueEvidence: &c}
	proof := must(p.Inspect(f.project))
	id := must(f.store.candidates.issue(rid, []string{"example"}, f.project, proof.Evidence(), f.now))
	f.candidate = id
	f.request = SourceRequest{RootID: rid, CandidateID: id, Project: validProject(), Fleet: validFleet()}
	t.Cleanup(f.store.Close)
	return f
}
func writeSynthetic(t *testing.T, name, text string) {
	t.Helper()
	if err := os.WriteFile(name, []byte(text), 0644); err != nil {
		t.Fatal(err)
	}
}
func readSynthetic(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
func TestSourceNativeApplyOrderedNoPrivateRevisionAndConsumed(t *testing.T) {
	f := newSourceFixture(t)
	revision := f.store.View().Revision
	preview, err := f.store.PreviewSource(context.Background(), f.request)
	if err != nil {
		t.Fatal(err)
	}
	if !preview.ApplyAllowed || len(preview.Files) != 2 || preview.Files[0].RelativePath != "example/PROJECT.yml" || preview.Files[1].RelativePath != "fleet.yml" || preview.Files[0].DigestBefore != nil || !ValidID(PrefixPreview, preview.PreviewID) {
		t.Fatal("preview shape", preview)
	}
	out, err := f.store.ApplySource(context.Background(), preview.PreviewID)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Results) != 2 || out.Results[0].Outcome != "applied" || out.Results[1].Outcome != "applied" || out.Refreshed {
		t.Fatal("ordered apply", out)
	}
	if !strings.Contains(readSynthetic(t, filepath.Join(f.project, "PROJECT.yml")), "Example") || !strings.Contains(readSynthetic(t, filepath.Join(f.root, "fleet.yml")), "example") {
		t.Fatal("not published")
	}
	if f.store.View().Revision != revision {
		t.Fatal("source-only mutation incremented private revision")
	}
	if _, err := f.store.ApplySource(context.Background(), preview.PreviewID); !errors.Is(err, ErrPreviewExpired) {
		t.Fatal("replay accepted", err)
	}
	files, err := os.ReadDir(f.project)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range files {
		if strings.HasPrefix(entry.Name(), ".aid-source-") {
			t.Fatal("temporary left behind")
		}
	}
}
func TestSourceNativeExistingModeAndSameBytesNewInodeDrift(t *testing.T) {
	f := newSourceFixture(t)
	target := filepath.Join(f.project, "PROJECT.yml")
	writeSynthetic(t, target, "name: Before\nsecret: 'do not show'\n")
	if err := os.Chmod(target, 0640); err != nil {
		t.Fatal(err)
	}
	preview := must(f.store.PreviewSource(context.Background(), f.request))
	old := readSynthetic(t, target)
	writeSynthetic(t, target+".replacement", old)
	if err := os.Chmod(target+".replacement", 0640); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(target+".replacement", target); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.ApplySource(context.Background(), preview.PreviewID); !errors.Is(err, ErrPreviewDrift) {
		t.Fatal("new inode with same bytes accepted", err)
	}
	preview = must(f.store.PreviewSource(context.Background(), f.request))
	out := must(f.store.ApplySource(context.Background(), preview.PreviewID))
	if out.Results[0].Outcome != "applied" {
		t.Fatal(out)
	}
	info, err := os.Stat(target)
	if err != nil || info.Mode().Perm() != 0640 {
		t.Fatal("mode not retained", info, err)
	}
}
func TestSourceNativeAllEvidenceReprovedBeforeFirstWrite(t *testing.T) {
	for _, kind := range []string{"root-moved", "candidate-moved", "ancestor-replaced", "entry-replaced", "fleet-created", "git-marker-added", "project-created", "source-edit", "entry-parent-link"} {
		t.Run(kind, func(t *testing.T) {
			f := newSourceFixture(t)
			if kind == "ancestor-replaced" {
				nested := filepath.Join(f.project, "nested")
				if err := os.Mkdir(nested, 0755); err != nil {
					t.Fatal(err)
				}
				writeSynthetic(t, filepath.Join(nested, "README.md"), "entry")
				proof := must(SystemPlatform().Inspect(nested))
				f.request.CandidateID = must(f.store.candidates.issue(f.request.RootID, []string{"example", "nested"}, nested, proof.Evidence(), f.now))
			}
			if kind == "entry-parent-link" {
				if err := os.Mkdir(filepath.Join(f.project, "docs"), 0755); err != nil {
					t.Fatal(err)
				}
				writeSynthetic(t, filepath.Join(f.project, "docs", "README.md"), "entry")
				f.request.Project.Entry = "docs/README.md"
			}
			if kind == "source-edit" {
				writeSynthetic(t, filepath.Join(f.project, "PROJECT.yml"), "name: Before\n")
			}
			preview := must(f.store.PreviewSource(context.Background(), f.request))
			switch kind {
			case "root-moved":
				if err := os.Rename(f.root, f.root+".old"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(f.root, 0755); err != nil {
					t.Fatal(err)
				}
			case "candidate-moved", "ancestor-replaced":
				if err := os.Rename(f.project, f.project+".old"); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Join(f.project, "nested"), 0755); err != nil {
					t.Fatal(err)
				}
			case "entry-replaced":
				writeSynthetic(t, filepath.Join(f.project, "next"), "synthetic entry, never read")
				if err := os.Rename(filepath.Join(f.project, "next"), filepath.Join(f.project, "README.md")); err != nil {
					t.Fatal(err)
				}
			case "fleet-created":
				writeSynthetic(t, filepath.Join(f.root, "fleet.yml"), "schema: cag-fleet/1\n")
			case "git-marker-added":
				writeSynthetic(t, filepath.Join(f.root, ".git"), "never read")
			case "project-created":
				writeSynthetic(t, filepath.Join(f.project, "PROJECT.yml"), "name: concurrent\n")
			case "source-edit":
				writeSynthetic(t, filepath.Join(f.project, "PROJECT.yml"), "name: Edited\n")
			case "entry-parent-link":
				if err := os.Rename(filepath.Join(f.project, "docs"), filepath.Join(f.project, "old-docs")); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("old-docs", filepath.Join(f.project, "docs")); err != nil {
					t.Fatal(err)
				}
			}
			out, err := f.store.ApplySource(context.Background(), preview.PreviewID)
			if !errors.Is(err, ErrPreviewDrift) || len(out.Results) != 0 {
				t.Fatal("evidence drift not refused before writes", kind, out, err)
			}
		})
	}
}
func TestSourceNativeAncestorOwnershipExistingRegistrationOnly(t *testing.T) {
	for _, marker := range []string{"PROJECT.yml", ".git"} {
		t.Run(marker, func(t *testing.T) {
			f := newSourceFixture(t)
			writeSynthetic(t, filepath.Join(f.root, marker), "not read as source")
			if _, err := f.store.PreviewSource(context.Background(), f.request); !errors.Is(err, ErrSourceOwner) {
				t.Fatal("ancestor owner bypassed by requested new fleet registration", err)
			}
			writeSynthetic(t, filepath.Join(f.root, "fleet.yml"), "schema: cag-fleet/1\nprojects:\n- path: example\n  classification: project\n  development_state: active\n  note: Existing exact nested owner\n")
			if _, err := f.store.PreviewSource(context.Background(), f.request); err != nil {
				t.Fatal("explicit existing nested owner refused", err)
			}
		})
	}
}
func TestSourceNativeFocusAndReferenceCannotBeSilentlyChanged(t *testing.T) {
	f := newSourceFixture(t)
	writeSynthetic(t, filepath.Join(f.root, "fleet.yml"), "schema: cag-fleet/1\nprojects:\n- path: example\n  classification: project\n  development_state: active\n  note: Existing\n  focus: [Existing focus]\n")
	if _, err := f.store.PreviewSource(context.Background(), f.request); !errors.Is(err, ErrSourceFields) {
		t.Fatal("PROJECT/focus collision accepted", err)
	}
	f.request.Project = nil
	preview := must(f.store.PreviewSource(context.Background(), f.request))
	writeSynthetic(t, filepath.Join(f.project, "PROJECT.yml"), "name: Concurrent\n")
	if _, err := f.store.ApplySource(context.Background(), preview.PreviewID); !errors.Is(err, ErrPreviewDrift) {
		t.Fatal("focus proof drift accepted", err)
	}
}

// Every wrapper forwards held component-relative operations. It cannot fall
// back to pathname writing and is used only over authored temporary trees.
type faultReader struct {
	underlying platform.DirectoryReader
	hook       func(string, string, platform.MetadataDirectory) platform.Outcome
}

func (r faultReader) OpenRoot(ctx context.Context, p string) (platform.Directory, platform.Outcome) {
	d, o := r.underlying.OpenRoot(ctx, p)
	if o != platform.Found {
		return d, o
	}
	return &faultDirectory{d.(platform.MetadataDirectory), r}, o
}

type faultDirectory struct {
	platform.MetadataDirectory
	reader faultReader
}

func (d *faultDirectory) OpenChild(n string) (platform.Directory, platform.Outcome) {
	next, o := d.MetadataDirectory.OpenChild(n)
	if o != platform.Found {
		return next, o
	}
	return &faultDirectory{next.(platform.MetadataDirectory), d.reader}, o
}
func (d *faultDirectory) CreateExclusive(n string) (*os.File, platform.Outcome) {
	if o := d.reader.hook("create", n, d.MetadataDirectory); o != platform.Found {
		return nil, o
	}
	return d.MetadataDirectory.CreateExclusive(n)
}
func (d *faultDirectory) Replace(a, b string) platform.Outcome {
	if o := d.reader.hook("replace", b, d.MetadataDirectory); o != platform.Found {
		return o
	}
	return d.MetadataDirectory.Replace(a, b)
}
func (d *faultDirectory) PublishMetadataNoReplace(a, b string) platform.Outcome {
	if o := d.reader.hook("publish", b, d.MetadataDirectory); o != platform.Found {
		return o
	}
	return d.MetadataDirectory.PublishMetadataNoReplace(a, b)
}
func (d *faultDirectory) PrepareMetadata(f *os.File, p platform.MetadataFileProof) platform.Outcome {
	if o := d.reader.hook("prepare", "", d.MetadataDirectory); o != platform.Found {
		return o
	}
	return d.MetadataDirectory.PrepareMetadata(f, p)
}
func (d *faultDirectory) Sync() platform.Outcome {
	if o := d.reader.hook("sync", "", d.MetadataDirectory); o != platform.Found {
		return o
	}
	return d.MetadataDirectory.Sync()
}
func TestSourceNativePublicationFailuresUncertaintyAndPartialResults(t *testing.T) {
	for _, kind := range []string{"create", "publish", "replace", "parent-sync", "second-create", "creation-collision", "late-drift", "cleanup-substitute"} {
		t.Run(kind, func(t *testing.T) {
			f := newSourceFixture(t)
			target := filepath.Join(f.project, "PROJECT.yml")
			if kind == "replace" {
				writeSynthetic(t, target, "name: Old\n")
			}
			creates := 0
			f.store.config.Source.Reader = faultReader{f.reader, func(op, name string, d platform.MetadataDirectory) platform.Outcome {
				if op == "create" {
					creates++
					if kind == "create" || kind == "second-create" && creates == 2 {
						return platform.Failed
					}
					if kind == "late-drift" {
						writeSynthetic(t, filepath.Join(f.project, "README.md"), "changed entry")
					}
				}
				if kind == "parent-sync" && op == "sync" {
					return platform.Failed
				}
				if kind == "publish" && op == "publish" || kind == "replace" && op == "replace" {
					return platform.Failed
				}
				if kind == "creation-collision" && op == "publish" {
					writeSynthetic(t, target, "concurrent source")
				}
				if kind == "cleanup-substitute" && op == "publish" {
					entries, _ := os.ReadDir(f.project)
					for _, e := range entries {
						if strings.HasPrefix(e.Name(), ".aid-source-") {
							if err := os.Rename(filepath.Join(f.project, e.Name()), filepath.Join(f.project, "original-temp")); err != nil {
								t.Fatal(err)
							}
							writeSynthetic(t, filepath.Join(f.project, e.Name()), "foreign temporary")
						}
					}
					return platform.Failed
				}
				return platform.Found
			}}
			preview := must(f.store.PreviewSource(context.Background(), f.request))
			out, err := f.store.ApplySource(context.Background(), preview.PreviewID)
			if kind == "late-drift" || kind == "creation-collision" {
				if !errors.Is(err, ErrPreviewDrift) || len(out.Results) != 0 {
					t.Fatal("first publication drift not a conflict", out, err)
				}
				if kind == "creation-collision" && readSynthetic(t, target) != "concurrent source" {
					t.Fatal("creation collision overwritten")
				}
				return
			}
			if err != nil || len(out.Results) != 2 {
				t.Fatal(out, err)
			}
			if kind == "second-create" {
				if out.Results[0].Outcome != "applied" || out.Results[1].Outcome != "failed" {
					t.Fatal("partial concealed", out)
				}
			} else {
				if out.Results[0].Outcome == "applied" || out.Results[1].Outcome != "refused" {
					t.Fatal(out)
				}
			}
			if kind == "parent-sync" {
				if !out.Results[0].Visible || out.Results[0].Reason == nil || *out.Results[0].Reason != "durability-uncertain" {
					t.Fatal("uncertainty hidden", out)
				}
				if !strings.Contains(readSynthetic(t, target), "Example") {
					t.Fatal("published bytes absent")
				}
			}
			if kind == "creation-collision" && readSynthetic(t, target) != "concurrent source" {
				t.Fatal("creation collision overwritten")
			}
			entries, _ := os.ReadDir(f.project)
			for _, e := range entries {
				if strings.HasPrefix(e.Name(), ".aid-source-") {
					if kind != "cleanup-substitute" || readSynthetic(t, filepath.Join(f.project, e.Name())) != "foreign temporary" {
						t.Fatal("owned temporary leaked or unknown temporary removed")
					}
				}
			}
		})
	}
}
func TestSourceNativeCloseWaitsForApplyAndBlocksLaterWrites(t *testing.T) {
	f := newSourceFixture(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	f.store.config.Source.Reader = faultReader{f.reader, func(op, _ string, _ platform.MetadataDirectory) platform.Outcome {
		if op == "create" {
			once.Do(func() { close(entered); <-release })
		}
		return platform.Found
	}}
	preview := must(f.store.PreviewSource(context.Background(), f.request))
	done := make(chan SourceApply)
	go func() { out, _ := f.store.ApplySource(context.Background(), preview.PreviewID); done <- out }()
	<-entered
	closed := make(chan struct{})
	go func() { f.store.Close(); close(closed) }()
	select {
	case <-closed:
		t.Fatal("Close returned during held apply")
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	out := <-done
	<-closed
	if len(out.Results) != 2 || out.Results[1].Outcome != "applied" {
		t.Fatal(out)
	}
	if _, err := f.store.PreviewSource(context.Background(), f.request); !errors.Is(err, ErrUnavailable) {
		t.Fatal("writes after Close", err)
	}
}
func TestSourceNativeFileProofRejectsUnsupportedMetadata(t *testing.T) {
	for _, kind := range []string{"symlink-source", "hardlink-source", "group-writable-source", "group-writable-parent", "entry-symlink", "entry-directory"} {
		t.Run(kind, func(t *testing.T) {
			f := newSourceFixture(t)
			target := filepath.Join(f.project, "PROJECT.yml")
			switch kind {
			case "symlink-source":
				if err := os.Symlink("README.md", target); err != nil {
					t.Fatal(err)
				}
			case "hardlink-source":
				if err := os.Link(filepath.Join(f.project, "README.md"), target); err != nil {
					t.Fatal(err)
				}
			case "group-writable-source":
				writeSynthetic(t, target, "name: Old\n")
				if err := os.Chmod(target, 0664); err != nil {
					t.Fatal(err)
				}
			case "group-writable-parent":
				if err := os.Chmod(f.project, 0775); err != nil {
					t.Fatal(err)
				}
			case "entry-symlink":
				if err := os.Symlink("README.md", filepath.Join(f.project, "entry")); err != nil {
					t.Fatal(err)
				}
				f.request.Project.Entry = "entry"
			case "entry-directory":
				f.request.Project.Entry = "."
			}
			if _, err := f.store.PreviewSource(context.Background(), f.request); err == nil {
				t.Fatal("unsafe metadata accepted")
			}
		})
	}
}
func TestSourceNativeProofCaptureDoesNotReadEntryBytes(t *testing.T) {
	f := newSourceFixture(t)
	h := must(openSource(context.Background(), f.reader, f.store.core.ValuePtrLocked().Workspace.Root, []string{"example"}, uint32(os.Getuid())))
	defer h.close()
	a := must(captureEntry(h, "README.md"))
	if a.File.Size == 0 || a.Relative != "README.md" {
		t.Fatal(a)
	}
	b := must(captureEntry(h, "README.md"))
	if !reflect.DeepEqual(a, b) {
		t.Fatal("proof changed")
	}
}

func TestSourceNativeWriteSyncModeFailuresDoNotPublish(t *testing.T) {
	for _, kind := range []string{"write", "short-write", "file-sync", "mode"} {
		t.Run(kind, func(t *testing.T) {
			f := newSourceFixture(t)
			switch kind {
			case "write":
				f.store.config.Source.fileIO = &sourceFileIO{write: func(*os.File, []byte) (int, error) { return 0, errors.New("synthetic write fault") }}
			case "short-write":
				f.store.config.Source.fileIO = &sourceFileIO{write: func(_ *os.File, b []byte) (int, error) { return len(b) - 1, nil }}
			case "file-sync":
				f.store.config.Source.fileIO = &sourceFileIO{sync: func(*os.File) error { return errors.New("synthetic sync fault") }}
			case "mode":
				f.store.config.Source.Reader = faultReader{f.reader, func(op, _ string, _ platform.MetadataDirectory) platform.Outcome {
					if op == "prepare" {
						return platform.Failed
					}
					return platform.Found
				}}
			}
			p := must(f.store.PreviewSource(context.Background(), f.request))
			out, err := f.store.ApplySource(context.Background(), p.PreviewID)
			if err != nil || len(out.Results) != 2 || out.Results[0].Outcome != "failed" || out.Results[0].Visible || out.Results[1].Outcome != "refused" {
				t.Fatal("prepublication fault", out, err)
			}
			if _, err := os.Stat(filepath.Join(f.project, "PROJECT.yml")); !os.IsNotExist(err) {
				t.Fatal("failed file published")
			}
			entries, _ := os.ReadDir(f.project)
			for _, e := range entries {
				if strings.HasPrefix(e.Name(), ".aid-source-") {
					t.Fatal("owned temp leaked")
				}
			}
		})
	}
}
func TestSourceNativePartialSuccessFollowedByDriftIsReported(t *testing.T) {
	f := newSourceFixture(t)
	syncs := 0
	f.store.config.Source.Reader = faultReader{f.reader, func(op, _ string, _ platform.MetadataDirectory) platform.Outcome {
		if op == "sync" {
			syncs++
			if syncs == 1 {
				writeSynthetic(t, filepath.Join(f.root, "fleet.yml"), "schema: cag-fleet/1\noperator: concurrent\n")
			}
		}
		return platform.Found
	}}
	p := must(f.store.PreviewSource(context.Background(), f.request))
	out, err := f.store.ApplySource(context.Background(), p.PreviewID)
	if err != nil || len(out.Results) != 2 || out.Results[0].Outcome != "applied" || out.Results[1].Outcome != "refused" || out.Results[1].Reason == nil || *out.Results[1].Reason != "preview-drift" {
		t.Fatal("partial success concealed", out, err)
	}
	if !strings.Contains(readSynthetic(t, filepath.Join(f.root, "fleet.yml")), "concurrent") {
		t.Fatal("external fleet edit overwritten")
	}
}
func TestSourceNativePreviewImmutableUnrelatedTitleDoesNotInvalidate(t *testing.T) {
	f := newSourceFixture(t)
	p := must(f.store.PreviewSource(context.Background(), f.request))
	f.request.Project.Name = "caller-mutated-name"
	f.request.Fleet.Note = "caller-mutated-note"
	title := "Private title"
	f.store.core.ValuePtrLocked().Workspace.Title = &title
	f.store.core.SetRevisionLocked(f.store.core.RevisionLocked() + 1)
	out := must(f.store.ApplySource(context.Background(), p.PreviewID))
	if out.Results[1].Outcome != "applied" {
		t.Fatal(out)
	}
	if strings.Contains(readSynthetic(t, filepath.Join(f.project, "PROJECT.yml")), "caller-mutated") || strings.Contains(readSynthetic(t, filepath.Join(f.root, "fleet.yml")), "caller-mutated") {
		t.Fatal("preview retained caller proposal")
	}
}
func TestSourceNativeEntryBytesNeverCapturedAndCoverProofRevalidated(t *testing.T) {
	f := newSourceFixture(t)
	writeSynthetic(t, filepath.Join(f.project, "README.md"), strings.Repeat("entry data is not declaration YAML\n", 64<<10))
	p := must(f.store.PreviewSource(context.Background(), f.request))
	if f.store.previews[p.PreviewID].bytes > 1<<20 {
		t.Fatal("entry contents retained")
	}
	f = newSourceFixture(t)
	writeSynthetic(t, filepath.Join(f.project, "PROJECT.yml"), "catalogue:\n  id: example\n  summary: Example\n  cover:\n    path: cover.png\n    alt: Example\n    origin: authored\n    captured_at: 2026-10-16T10:11:12Z\n")
	if _, err := f.store.PreviewSource(context.Background(), f.request); err == nil {
		t.Fatal("missing existing owner cover was not validated")
	}
	writeSynthetic(t, filepath.Join(f.project, "cover.png"), "synthetic bitmap placeholder; metadata only")
	p = must(f.store.PreviewSource(context.Background(), f.request))
	writeSynthetic(t, filepath.Join(f.project, "replacement"), "synthetic bitmap placeholder; metadata only")
	if err := os.Rename(filepath.Join(f.project, "replacement"), filepath.Join(f.project, "cover.png")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.ApplySource(context.Background(), p.PreviewID); !errors.Is(err, ErrPreviewDrift) {
		t.Fatal("preserved cover proof drift missed", err)
	}
}

type policyReader struct {
	underlying platform.DirectoryReader
	alter      func(platform.DirectoryIdentity, bool) platform.DirectoryIdentity
	opens      *int
}

func (r policyReader) OpenRoot(ctx context.Context, p string) (platform.Directory, platform.Outcome) {
	d, o := r.underlying.OpenRoot(ctx, p)
	if o != platform.Found {
		return d, o
	}
	return &policyDirectory{d.(platform.MetadataDirectory), r, true}, o
}

type policyDirectory struct {
	platform.MetadataDirectory
	reader policyReader
	root   bool
}

func (d *policyDirectory) Identity() (platform.DirectoryIdentity, platform.Outcome) {
	i, o := d.MetadataDirectory.Identity()
	return d.reader.alter(i, d.root), o
}
func (d *policyDirectory) OpenChild(n string) (platform.Directory, platform.Outcome) {
	next, o := d.MetadataDirectory.OpenChild(n)
	if o != platform.Found {
		return next, o
	}
	return &policyDirectory{next.(platform.MetadataDirectory), d.reader, false}, o
}
func (d *policyDirectory) OpenRegular(n string) (*os.File, platform.Outcome) {
	*d.reader.opens++
	return d.MetadataDirectory.OpenRegular(n)
}
func TestSourceNativeInjectedLocalityOwnershipAndMountDenialBeforeRead(t *testing.T) {
	for _, kind := range []string{"foreign-owner", "nonlocal", "mount", "special-mode"} {
		t.Run(kind, func(t *testing.T) {
			f := newSourceFixture(t)
			opens := 0
			f.store.config.Source.Reader = policyReader{f.reader, func(i platform.DirectoryIdentity, root bool) platform.DirectoryIdentity {
				if !root {
					switch kind {
					case "foreign-owner":
						i.UID++
					case "nonlocal":
						i.Local = false
					case "mount":
						i.Device++
					case "special-mode":
						i.Perm |= 04000
					}
				}
				return i
			}, &opens}
			if _, err := f.store.PreviewSource(context.Background(), f.request); err == nil || opens != 0 {
				t.Fatal("unsafe directory read source", kind, err, opens)
			}
		})
	}
}
func TestSourceNativeRawFileCeilingRefusesBeforeAnyPublication(t *testing.T) {
	f := newSourceFixture(t)
	target := filepath.Join(f.project, "PROJECT.yml")
	original := "#" + strings.Repeat("x", SourceFileLimit) + "\n"
	writeSynthetic(t, target, original)
	if _, err := f.store.PreviewSource(context.Background(), f.request); err == nil {
		t.Fatal("oversized source accepted")
	}
	if readSynthetic(t, target) != original {
		t.Fatal("preview mutated oversized source")
	}
}

func TestSourceNativeAuthorityAndCandidateDenialBeforeSourceRead(t *testing.T) {
	for _, kind := range []string{"unconfirmed", "not-worker-owned", "producer-mismatch", "none", "wrong-applied-root", "wrong-candidate", "missing-authority", "closed"} {
		t.Run(kind, func(t *testing.T) {
			f := newSourceFixture(t)
			r := &denySourceReader{}
			f.store.config.Source.Reader = r
			switch kind {
			case "unconfirmed":
				f.authority.Confirmed = false
			case "not-worker-owned":
				f.authority.WorkerOwned = false
			case "producer-mismatch":
				f.authority.ProducerID = must(NewID(PrefixProducer))
			case "none":
				f.authority.Mode = ModeNone
			case "wrong-applied-root":
				other := must(NewID(PrefixRoot))
				f.store.core.ValuePtrLocked().AppliedProvider.RootID = &other
			case "wrong-candidate":
				f.request.CandidateID = must(NewID(PrefixCandidate))
			case "missing-authority":
				f.store.config.Source.Authority = nil
			case "closed":
				f.store.Close()
			}
			if _, err := f.store.PreviewSource(context.Background(), f.request); err == nil || r.opens != 0 {
				t.Fatal("authority checked after source read", err, r.opens)
			}
		})
	}
}
func TestSourceNativeExternalHandoffContextExpiryAndCapacity(t *testing.T) {
	f := newSourceFixture(t)
	f.authority.Mode = ModeExternal
	f.authority.WorkerOwned = false
	f.store.config.Running.Mode = ModeExternal
	f.store.config.Running.WorkspaceRoot = ""
	f.store.core.ValuePtrLocked().AppliedProvider.Mode = ModeExternal
	p := must(f.store.PreviewSource(context.Background(), f.request))
	if p.ApplyAllowed || len(p.Files) != 2 {
		t.Fatal("external shape", p)
	}
	if _, err := f.store.ApplySource(context.Background(), p.PreviewID); !errors.Is(err, ErrExternalOwner) {
		t.Fatal("external applied", err)
	}
	f = newSourceFixture(t)
	p = must(f.store.PreviewSource(context.Background(), f.request))
	f.authority.Context = "new selection, same producer"
	if _, err := f.store.ApplySource(context.Background(), p.PreviewID); !errors.Is(err, ErrPreviewDrift) {
		t.Fatal("transferred producer context", err)
	}
	f = newSourceFixture(t)
	p = must(f.store.PreviewSource(context.Background(), f.request))
	f.now = f.now.Add(CandidateLifetime)
	if _, err := f.store.ApplySource(context.Background(), p.PreviewID); !errors.Is(err, ErrPreviewExpired) {
		t.Fatal("expiry", err)
	}
	f = newSourceFixture(t)
	for i := 0; i < MaxSourcePreviews; i++ {
		if _, err := f.store.PreviewSource(context.Background(), f.request); err != nil {
			t.Fatal("premature capacity", i, err)
		}
	}
	if _, err := f.store.PreviewSource(context.Background(), f.request); !errors.Is(err, ErrPreviewCapacity) {
		t.Fatal("count cap", err)
	}
	f.now = f.now.Add(CandidateLifetime)
	proof := must(SystemPlatform().Inspect(f.project))
	f.request.CandidateID = must(f.store.candidates.issue(f.request.RootID, []string{"example"}, f.project, proof.Evidence(), f.now))
	if _, err := f.store.PreviewSource(context.Background(), f.request); err != nil || len(f.store.previews) != 1 {
		t.Fatal("expired previews not evicted first", err)
	}
	// The byte budget includes raw captures and diffs; capacity is refused,
	// rather than evicting another live confirmation behind its user's back.
	for _, plan := range f.store.previews {
		plan.bytes = MaxSourcePreviewBytes
	}
	if _, err := f.store.PreviewSource(context.Background(), f.request); !errors.Is(err, ErrPreviewCapacity) {
		t.Fatal("byte cap", err)
	}
}

func TestSourceNativeChooserNamesCannotInjectPatchHeaders(t *testing.T) {
	for _, name := range []string{"line\nbreak", "tab\tname", string([]byte{'x', 0xff})} {
		f := newSourceFixture(t)
		next := filepath.Join(f.root, name)
		if utf8.ValidString(name) {
			if err := os.Rename(f.project, next); err != nil {
				t.Fatal(err)
			}
		} else {
			// APFS rejects invalid UTF-8 names. Inject only the memory candidate
			// spelling to prove denial before the directory reader is reached.
			next = f.project
		}
		proof := must(SystemPlatform().Inspect(next))
		f.request.CandidateID = must(f.store.candidates.issue(f.request.RootID, []string{name}, next, proof.Evidence(), f.now))
		if _, err := f.store.PreviewSource(context.Background(), f.request); !errors.Is(err, ErrSourceUnpatchable) {
			t.Fatal("unsafe handoff header name accepted", err)
		}
	}
}

func TestSourceNativeRootLocationPolicyIsRechecked(t *testing.T) {
	f := newSourceFixture(t)
	r := &denySourceReader{}
	f.store.config.Source.Reader = r
	f.store.config.Policy.StateDirectory = f.store.core.ValuePtrLocked().Workspace.Root.Path
	if _, err := f.store.PreviewSource(context.Background(), f.request); !errors.Is(err, ErrSourceUnsafe) || r.opens != 0 {
		t.Fatal("registered root bypassed current location policy", err, r.opens)
	}
	f = newSourceFixture(t)
	preview := must(f.store.PreviewSource(context.Background(), f.request))
	f.store.config.Policy.RuntimeDirectory = f.store.core.ValuePtrLocked().Workspace.Root.Path
	if _, err := f.store.ApplySource(context.Background(), preview.PreviewID); !errors.Is(err, ErrPreviewDrift) {
		t.Fatal("apply bypassed changed root policy", err)
	}
}

func TestSourceNativeEmptyMappingPreviewAndApply(t *testing.T) {
	for _, tc := range sourceEmptyMappingCases() {
		t.Run(tc.name, func(t *testing.T) {
			f := newSourceFixture(t)
			target := filepath.Join(f.project, "PROJECT.yml")
			writeSynthetic(t, target, tc.raw)
			preview, err := f.store.PreviewSource(context.Background(), f.request)
			if got := readSynthetic(t, target); got != tc.raw {
				t.Fatal("preview changed source bytes")
			}
			if !tc.patchable {
				if !errors.Is(err, ErrSourceUnpatchable) {
					t.Fatal("unsupported layout did not refuse", err)
				}
				if _, err := os.Stat(filepath.Join(f.root, "fleet.yml")); !os.IsNotExist(err) {
					t.Fatal("refused preview wrote fleet")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			out, err := f.store.ApplySource(context.Background(), preview.PreviewID)
			if err != nil || len(out.Results) != 2 || out.Results[0].Outcome != "applied" || out.Results[1].Outcome != "applied" {
				t.Fatal("accepted native preview failed", out, err)
			}
			if !strings.Contains(readSynthetic(t, target), tc.raw) {
				t.Fatal("publication changed original comments/unknown bytes")
			}
		})
	}
}

// Start from a complete owner-valid declaration so replacing its own entry
// or cover is an accepted source dependency, rather than malformed input.
func sourceProjectDependencyFixture(t *testing.T, entry, cover string) *sourceFixture {
	t.Helper()
	f := newSourceFixture(t)
	before := validProject()
	before.Name = "Before"
	before.Entry = entry
	var raw []byte
	if cover != "" {
		raw = []byte("catalogue:\n  id: example\n  summary: Example\n  cover:\n    path: " + jsonScalar(cover) + "\n    alt: Example\n    origin: authored\n    captured_at: 2026-10-16T10:11:12Z\n")
		if cover != "PROJECT.yml" && cover != "README.md" {
			writeSynthetic(t, filepath.Join(f.project, cover), "synthetic related file; metadata only")
		}
	}
	complete, _, err := planProject(raw, before)
	if err != nil {
		t.Fatal(err)
	}
	writeSynthetic(t, filepath.Join(f.project, "PROJECT.yml"), string(complete))
	f.request.Project.Entry = entry
	return f
}
func TestSourceNativeOwnPublicationReconcilesExactEntryAndCover(t *testing.T) {
	for _, tc := range []struct {
		name, entry, cover string
		single             bool
	}{
		{"entry-single", "PROJECT.yml", "", true}, {"entry-two-files", "PROJECT.yml", "", false},
		{"cover-single", "README.md", "PROJECT.yml", true}, {"cover-two-files", "README.md", "PROJECT.yml", false},
		{"both-two-files", "PROJECT.yml", "PROJECT.yml", false}, {"candidate-fleet-is-distinct", "PROJECT.yml", "fleet.yml", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := sourceProjectDependencyFixture(t, tc.entry, tc.cover)
			if tc.single {
				f.request.Fleet = nil
			}
			preview := must(f.store.PreviewSource(context.Background(), f.request))
			out := must(f.store.ApplySource(context.Background(), preview.PreviewID))
			want := 2
			if tc.single {
				want = 1
			}
			if len(out.Results) != want || out.Refreshed {
				t.Fatal(out)
			}
			for _, result := range out.Results {
				if result.Outcome != "applied" || result.Reason != nil || !result.Visible {
					t.Fatal("own publication caused false drift", out)
				}
			}
			if !strings.Contains(readSynthetic(t, filepath.Join(f.project, "PROJECT.yml")), "Example") {
				t.Fatal("name not published")
			}
			if !tc.single && !strings.Contains(readSynthetic(t, filepath.Join(f.root, "fleet.yml")), "example") {
				t.Fatal("fleet not published")
			}
			// An unchanged proposal keeps both original inodes and remains a no-op.
			preview = must(f.store.PreviewSource(context.Background(), f.request))
			out = must(f.store.ApplySource(context.Background(), preview.PreviewID))
			for _, result := range out.Results {
				if result.Outcome != "applied" || result.Reason != nil || result.Visible {
					t.Fatal("no-op dependency handling changed", out)
				}
			}
		})
	}
}
func TestSourceNativeOwnPublicationDoesNotAbsorbExternalDependencyDrift(t *testing.T) {
	for _, kind := range []string{"entry-inode", "cover-inode", "candidate-fleet-inode", "project-mode", "project-mtime", "project-bytes", "project-inode", "fleet-created", "ancestor-marker"} {
		t.Run(kind, func(t *testing.T) {
			entry, cover := "PROJECT.yml", "README.md"
			if kind == "entry-inode" {
				entry, cover = "README.md", "PROJECT.yml"
			}
			if kind == "candidate-fleet-inode" {
				cover = "fleet.yml"
			}
			f := sourceProjectDependencyFixture(t, entry, cover)
			syncs := 0
			f.store.config.Source.Reader = faultReader{f.reader, func(op, _ string, _ platform.MetadataDirectory) platform.Outcome {
				if op != "sync" {
					return platform.Found
				}
				syncs++
				if syncs != 1 {
					return platform.Found
				}
				target := filepath.Join(f.project, "PROJECT.yml")
				switch kind {
				case "entry-inode", "cover-inode", "candidate-fleet-inode":
					relative := "README.md"
					if kind == "candidate-fleet-inode" {
						relative = "fleet.yml"
					}
					target = filepath.Join(f.project, relative)
					old := readSynthetic(t, target)
					writeSynthetic(t, target+".external", old)
					if err := os.Rename(target+".external", target); err != nil {
						t.Fatal(err)
					}
				case "project-mode":
					if err := os.Chmod(target, 0640); err != nil {
						t.Fatal(err)
					}
				case "project-mtime":
					at := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
					if err := os.Chtimes(target, at, at); err != nil {
						t.Fatal(err)
					}
				case "project-bytes":
					writeSynthetic(t, target, "# external replacement after publication\n")
				case "project-inode":
					old := readSynthetic(t, target)
					writeSynthetic(t, target+".external", old)
					if err := os.Rename(target+".external", target); err != nil {
						t.Fatal(err)
					}
				case "fleet-created":
					writeSynthetic(t, filepath.Join(f.root, "fleet.yml"), "schema: cag-fleet/1\noperator: external\n")
				case "ancestor-marker":
					writeSynthetic(t, filepath.Join(f.root, ".git"), "external marker; never read")
				}
				return platform.Found
			}}
			preview := must(f.store.PreviewSource(context.Background(), f.request))
			out, err := f.store.ApplySource(context.Background(), preview.PreviewID)
			if err != nil || len(out.Results) != 2 || !out.Results[0].Visible || out.Results[1].Outcome != "refused" || out.Refreshed {
				t.Fatal("partial publication concealed or later write allowed", out, err)
			}
			if kind == "project-mode" || kind == "project-mtime" || kind == "project-bytes" || kind == "project-inode" {
				if out.Results[0].Outcome != "failed" || out.Results[0].Reason == nil || *out.Results[0].Reason != "preview-drift" {
					t.Fatal("external project mutation adopted as own evidence", out)
				}
			} else if out.Results[0].Outcome != "applied" || out.Results[1].Reason == nil || *out.Results[1].Reason != "preview-drift" {
				t.Fatal("external dependency drift not preserved", out)
			}
			if kind == "fleet-created" {
				if !strings.Contains(readSynthetic(t, filepath.Join(f.root, "fleet.yml")), "external") {
					t.Fatal("external fleet overwritten")
				}
			} else if _, err := os.Stat(filepath.Join(f.root, "fleet.yml")); !os.IsNotExist(err) {
				t.Fatal("fleet published after external drift")
			}
			if _, err := f.store.ApplySource(context.Background(), preview.PreviewID); !errors.Is(err, ErrPreviewExpired) {
				t.Fatal("failed attempt was replayable", err)
			}
		})
	}
}
func TestSourceNativeSelfDependencyKeepsFailureOutcomes(t *testing.T) {
	for _, kind := range []string{"uncertain-first", "failed-second"} {
		t.Run(kind, func(t *testing.T) {
			f := sourceProjectDependencyFixture(t, "PROJECT.yml", "PROJECT.yml")
			creates := 0
			f.store.config.Source.Reader = faultReader{f.reader, func(op, _ string, _ platform.MetadataDirectory) platform.Outcome {
				if op == "create" {
					creates++
					if kind == "failed-second" && creates == 2 {
						return platform.Failed
					}
				}
				if op == "sync" && kind == "uncertain-first" {
					return platform.Failed
				}
				return platform.Found
			}}
			preview := must(f.store.PreviewSource(context.Background(), f.request))
			out, err := f.store.ApplySource(context.Background(), preview.PreviewID)
			if err != nil || len(out.Results) != 2 || !out.Results[0].Visible || out.Refreshed {
				t.Fatal(out, err)
			}
			if kind == "uncertain-first" {
				if out.Results[0].Outcome != "failed" || out.Results[0].Reason == nil || *out.Results[0].Reason != "durability-uncertain" || out.Results[1].Outcome != "refused" {
					t.Fatal("durability uncertainty changed", out)
				}
			} else if out.Results[0].Outcome != "applied" || out.Results[1].Outcome != "failed" || out.Results[1].Reason == nil || *out.Results[1].Reason != "write-failed" {
				t.Fatal("second failure changed", out)
			}
		})
	}
}
