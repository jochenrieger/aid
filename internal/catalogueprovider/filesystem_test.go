package catalogueprovider

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/catalogueworker"
	"github.com/jochenrieger/aid/internal/platform"
	"github.com/jochenrieger/aid/internal/setupstore"
)

type filesystemFixture struct {
	expected  Expectations
	desired   setupstore.Provider
	workspace *setupstore.Root
	deps      FilesystemDependencies
	base      string
}

func fsFixture(t *testing.T, mode string) *filesystemFixture {
	t.Helper()
	r, reason := platform.SystemDirectoryReader()
	if r == nil {
		t.Skip(reason)
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(base, "state")
	source := filepath.Join(base, "source")
	for _, p := range []string{state, source} {
		if err = os.Mkdir(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	h, o := r.OpenRoot(t.Context(), source)
	if o != platform.Found {
		t.Fatal(o)
	}
	identity, o := h.(platform.CatalogueDirectory).Identity()
	h.Close()
	if o != platform.Found || !identity.Local {
		t.Skip("local APFS/HFS fixture required")
	}
	id := "pr_AAAAAAAAAAAAAAAAAAAAAA"
	f := &filesystemFixture{expected: Expectations{HostID: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", StateDirectory: state, ProducerID: id}, desired: setupstore.Provider{Mode: mode, ProducerID: &id}, deps: FilesystemDependencies{Reader: r}, base: base}
	evidence := identityEvidence(identity)
	if mode == setupstore.ModeBundled {
		rootID := "rt_AAAAAAAAAAAAAAAAAAAAAA"
		f.workspace = &setupstore.Root{RootID: rootID, Path: source, Evidence: evidence}
		f.desired.RootID = &rootID
	} else {
		f.desired.CatalogueDirectory = &source
		f.desired.CatalogueEvidence = &evidence
	}
	return f
}
func (f *filesystemFixture) prepare(t *testing.T) *Selection {
	t.Helper()
	s, p, err := Prepare(t.Context(), f.expected, f.desired, f.workspace, f.deps)
	if err != nil {
		t.Fatal(err, p)
	}
	t.Cleanup(s.Close)
	return s
}
func (f *filesystemFixture) running() setupstore.Running {
	r, err := desiredRunning(f.expected, f.desired, f.workspace)
	if err != nil {
		panic(err)
	}
	return r
}
func fileBytes(t *testing.T, p string) []byte {
	t.Helper()
	b, e := os.ReadFile(p)
	if e != nil {
		t.Fatal(e)
	}
	return b
}
func TestCapsuleFreshReuseDetachedAndExternalUnchanged(t *testing.T) {
	for _, mode := range []string{setupstore.ModeExternal, setupstore.ModeBundled} {
		t.Run(mode, func(t *testing.T) {
			f := fsFixture(t, mode)
			external := filepath.Join(f.base, "source", "external.txt")
			if err := os.WriteFile(external, []byte("unchanged"), 0644); err != nil {
				t.Fatal(err)
			}
			order := []string{}
			f.deps.Fault = func(s string) error { order = append(order, s); return nil }
			s := f.prepare(t)
			r := s.Registration()
			want := []string{"parent:mkdir", "state:sync", "stage:mkdir"}
			if mode == setupstore.ModeBundled {
				want = append(want, "catalogue:mkdir")
			}
			want = append(want, "registration:create", "registration:write", "registration:sync")
			if mode == setupstore.ModeBundled {
				want = append(want, "catalogue:sync")
			}
			want = append(want, "stage:sync", "publish", "parent:sync", "state:sync")
			if !reflect.DeepEqual(order, want) {
				t.Fatal(order, want)
			}
			path, _ := RegistrationPath(f.expected.StateDirectory, f.expected.ProducerID)
			original := fileBytes(t, path)
			if bytes.Contains(original, []byte(".prepare-")) {
				t.Fatal("stage path persisted")
			}
			if r.RootID != nil {
				*r.RootID = "mutated"
			}
			if err := s.Revalidate(t.Context()); err != nil {
				t.Fatal(err)
			}
			again, p, e := Prepare(t.Context(), f.expected, f.desired, f.workspace, f.deps)
			if e != nil || !p.Reused {
				t.Fatal(p, e)
			}
			defer again.Close()
			if again.Digest() != s.Digest() || !bytes.Equal(original, fileBytes(t, path)) {
				t.Fatal("reuse rewrote immutable record")
			}
			if string(fileBytes(t, external)) != "unchanged" {
				t.Fatal("external bytes modified")
			}
			if mode == setupstore.ModeBundled && r.CatalogueEvidence == f.workspace.Evidence {
				t.Fatal("child inherited root identity")
			}
		})
	}
}
func TestCapsuleAllPublicationFaultsAndRetry(t *testing.T) {
	stages := []string{"parent:mkdir", "state:sync", "stage:mkdir", "catalogue:mkdir", "registration:create", "registration:write", "registration:sync", "catalogue:sync", "stage:sync", "publish", "parent:sync"}
	for _, stage := range stages {
		t.Run(stage, func(t *testing.T) {
			f := fsFixture(t, setupstore.ModeBundled)
			f.deps.Fault = func(s string) error {
				if s == stage {
					return errors.New("private injected detail")
				}
				return nil
			}
			selection, p, err := Prepare(t.Context(), f.expected, f.desired, f.workspace, f.deps)
			if err == nil || selection != nil {
				t.Fatal("fault hidden", p)
			}
			if err.Error() == "private injected detail" {
				t.Fatal("raw error escaped")
			}
			if (stage == "parent:sync" || stage == "state:sync") && !p.Uncertain {
				t.Fatal("uncertainty hidden", p)
			}
			providerParent := filepath.Join(f.expected.StateDirectory, "catalogue-providers")
			before, _ := os.ReadDir(providerParent)
			f.deps.Fault = nil
			got, retry, e := Prepare(t.Context(), f.expected, f.desired, f.workspace, f.deps)
			if e != nil {
				t.Fatal("retry", retry, e)
			}
			got.Close()
			if stage == "parent:sync" && !retry.Reused {
				t.Fatal("published registration not reused")
			}
			// Every inert sibling from the failed attempt remains at its original name.
			for _, entry := range before {
				if _, e := os.Lstat(filepath.Join(providerParent, entry.Name())); e != nil {
					t.Fatal("orphan removed", e)
				}
			}
		})
	}
}
func TestCapsuleUnknownIncompleteCollisionNeverRepairs(t *testing.T) {
	for _, kind := range []string{"file", "link", "empty", "unknown", "registration-link", "catalogue-link", "unknown-catalogue", "mode", "acl", "root-replacement", "external-replacement"} {
		t.Run(kind, func(t *testing.T) {
			mode := setupstore.ModeBundled
			if kind == "external-replacement" {
				mode = setupstore.ModeExternal
			}
			f := fsFixture(t, mode)
			capsule, _ := CapsuleDirectory(f.expected.StateDirectory, f.expected.ProducerID)
			if kind == "file" || kind == "link" || kind == "empty" {
				if e := os.Mkdir(filepath.Dir(capsule), 0700); e != nil {
					t.Fatal(e)
				}
				switch kind {
				case "file":
					if e := os.WriteFile(capsule, []byte("unknown"), 0600); e != nil {
						t.Fatal(e)
					}
				case "link":
					if e := os.Symlink(filepath.Join(f.base, "source"), capsule); e != nil {
						t.Fatal(e)
					}
				case "empty":
					if e := os.Mkdir(capsule, 0700); e != nil {
						t.Fatal(e)
					}
				}
			} else {
				s := f.prepare(t)
				s.Close()
				switch kind {
				case "unknown":
					os.WriteFile(filepath.Join(capsule, "unknown"), []byte("preserve"), 0600)
				case "registration-link":
					os.Rename(filepath.Join(capsule, "registration.json"), filepath.Join(f.base, "record"))
					os.Symlink(filepath.Join(f.base, "record"), filepath.Join(capsule, "registration.json"))
				case "catalogue-link":
					os.Rename(filepath.Join(capsule, "catalogue"), filepath.Join(f.base, "child"))
					os.Symlink(filepath.Join(f.base, "child"), filepath.Join(capsule, "catalogue"))
				case "unknown-catalogue":
					os.WriteFile(filepath.Join(capsule, "catalogue", "unknown"), []byte("preserve"), 0600)
					f.deps.CheckBundled = func(context.Context, Registration) error { return nil }
				case "mode":
					os.Chmod(capsule, 0755)
				case "acl":
					f.deps.Reader = policyReader{DirectoryReader: f.deps.Reader, alter: func(p string, i platform.DirectoryIdentity) platform.DirectoryIdentity { return i }, aclPath: capsule}
				case "root-replacement", "external-replacement":
					p := filepath.Join(f.base, "source")
					os.Rename(p, p+"-old")
					os.Mkdir(p, 0700)
				}
			}
			before := tree(t, filepath.Join(f.expected.StateDirectory, "catalogue-providers"))
			if s, _, e := Prepare(t.Context(), f.expected, f.desired, f.workspace, f.deps); e == nil {
				s.Close()
				t.Fatal("collision/drift accepted")
			}
			if after := tree(t, filepath.Join(f.expected.StateDirectory, "catalogue-providers")); !reflect.DeepEqual(before, after) {
				t.Fatal("unknown state modified")
			}
		})
	}
}

// Small metadata seam keeps owner/locality/ACL refusal synthetic, with actual
// native inode and file operations retained underneath it.
type policyReader struct {
	platform.DirectoryReader
	alter   func(string, platform.DirectoryIdentity) platform.DirectoryIdentity
	aclPath string
}

func (r policyReader) OpenRoot(ctx context.Context, p string) (platform.Directory, platform.Outcome) {
	d, o := r.DirectoryReader.OpenRoot(ctx, p)
	if o != platform.Found {
		return d, o
	}
	return policyDirectory{ProviderDirectory: d.(platform.ProviderDirectory), reader: r, path: p}, o
}

type policyDirectory struct {
	platform.ProviderDirectory
	reader policyReader
	path   string
}

func (d policyDirectory) Identity() (platform.DirectoryIdentity, platform.Outcome) {
	i, o := d.ProviderDirectory.Identity()
	if d.reader.alter != nil {
		i = d.reader.alter(d.path, i)
	}
	return i, o
}
func (d policyDirectory) Protected() platform.Outcome {
	if d.path == d.reader.aclPath {
		return platform.Denied
	}
	return d.ProviderDirectory.Protected()
}
func (d policyDirectory) OpenChild(n string) (platform.Directory, platform.Outcome) {
	h, o := d.ProviderDirectory.OpenChild(n)
	if o != platform.Found {
		return h, o
	}
	return policyDirectory{h.(platform.ProviderDirectory), d.reader, filepath.Join(d.path, n)}, o
}
func tree(t *testing.T, base string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(base, func(p string, d os.DirEntry, e error) error {
		if e != nil {
			return e
		}
		i, e := os.Lstat(p)
		if e != nil {
			return e
		}
		rel, _ := filepath.Rel(base, p)
		v := i.Mode().String()
		if i.Mode().IsRegular() {
			v += string(fileBytes(t, p))
		}
		if i.Mode()&os.ModeSymlink != 0 {
			target, e := os.Readlink(p)
			if e != nil {
				return e
			}
			v += target
		}
		out[rel] = v
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
func TestSelectionStickyRefusalAndNoReadProvisioning(t *testing.T) {
	f := fsFixture(t, setupstore.ModeBundled)
	if s, e := OpenSelection(t.Context(), f.expected, f.running(), f.deps); e == nil {
		s.Close()
		t.Fatal("missing capsule admitted")
	}
	if _, e := os.Stat(filepath.Join(f.expected.StateDirectory, "catalogue-providers")); !os.IsNotExist(e) {
		t.Fatal("read provisioned parent")
	}
	s := f.prepare(t)
	dir := s.Registration().CatalogueDirectory
	if e := os.Rename(dir, dir+"-old"); e != nil {
		t.Fatal(e)
	}
	if e := os.Mkdir(dir, 0700); e != nil {
		t.Fatal(e)
	}
	if s.Revalidate(t.Context()) == nil {
		t.Fatal("replacement accepted")
	}
	os.Remove(dir)
	os.Rename(dir+"-old", dir)
	if s.Revalidate(t.Context()) == nil {
		t.Fatal("restoration cleared refusal")
	}
}
func TestCapsuleExistingContentRequiresReadonlyCheckerAndExactDesired(t *testing.T) {
	f := fsFixture(t, setupstore.ModeBundled)
	s := f.prepare(t)
	r := s.Registration()
	s.Close()
	if e := os.WriteFile(filepath.Join(r.CatalogueDirectory, "producer.json"), []byte("marker"), 0600); e != nil {
		t.Fatal(e)
	}
	if got, _, e := Prepare(t.Context(), f.expected, f.desired, f.workspace, f.deps); e == nil {
		got.Close()
		t.Fatal("content admitted without checker")
	}
	calls := 0
	f.deps.CheckBundled = func(ctx context.Context, r Registration) error { calls++; return nil }
	got, _, e := Prepare(t.Context(), f.expected, f.desired, f.workspace, f.deps)
	if e != nil {
		t.Fatal(e)
	}
	got.Close()
	if calls != 1 {
		t.Fatal("checker not used")
	}
	root := *f.workspace
	root.Evidence.Inode++
	if got, _, e := Prepare(t.Context(), f.expected, f.desired, &root, f.deps); e == nil {
		got.Close()
		t.Fatal("different frozen root reused capsule")
	}
}
func TestCapsuleOwnerModeLocalityAndCapabilityRefuseWithoutWrites(t *testing.T) {
	for _, kind := range []string{"owner", "mode", "local"} {
		t.Run(kind, func(t *testing.T) {
			f := fsFixture(t, setupstore.ModeExternal)
			f.deps.Reader = policyReader{DirectoryReader: f.deps.Reader, alter: func(p string, i platform.DirectoryIdentity) platform.DirectoryIdentity {
				if p == f.expected.StateDirectory {
					switch kind {
					case "owner":
						i.UID++
					case "mode":
						i.Perm = 0777
					case "local":
						i.Local = false
					}
				}
				return i
			}}
			if s, _, e := Prepare(t.Context(), f.expected, f.desired, nil, f.deps); e == nil {
				s.Close()
				t.Fatal("unsafe state accepted")
			}
			entries, e := os.ReadDir(f.expected.StateDirectory)
			if e != nil || len(entries) != 0 {
				t.Fatal("unsafe state written")
			}
		})
	}
}
func TestNoneBypassesFilesystemAndRejectsProducer(t *testing.T) {
	expected := Expectations{HostID: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", StateDirectory: "/synthetic/state"}
	if s, _, e := Prepare(t.Context(), expected, setupstore.Provider{Mode: setupstore.ModeNone}, nil, FilesystemDependencies{}); e != nil || s != nil {
		t.Fatal(e)
	}
	expected.ProducerID = "pr_AAAAAAAAAAAAAAAAAAAAAA"
	if _, _, e := Prepare(t.Context(), expected, setupstore.Provider{Mode: setupstore.ModeNone}, nil, FilesystemDependencies{}); e == nil {
		t.Fatal("none accepted selector")
	}
}

func TestCapsuleRetryReestablishesEverySyncBeforeSuccess(t *testing.T) {
	for _, point := range []string{"registration:sync", "catalogue:sync", "stage:sync", "parent:sync", "state:sync"} {
		t.Run(point, func(t *testing.T) {
			f := fsFixture(t, setupstore.ModeBundled)
			f.deps.Fault = func(s string) error {
				if s == "parent:sync" {
					return errors.New("uncertain")
				}
				return nil
			}
			if _, p, e := Prepare(t.Context(), f.expected, f.desired, f.workspace, f.deps); !errors.Is(e, ErrUncertain) || !p.Uncertain {
				t.Fatal(p, e)
			}
			capsule, _ := CapsuleDirectory(f.expected.StateDirectory, f.expected.ProducerID)
			before := tree(t, capsule)
			f.deps.Fault = func(s string) error {
				if s == point {
					return errors.New("retry sync")
				}
				return nil
			}
			if selected, p, e := Prepare(t.Context(), f.expected, f.desired, f.workspace, f.deps); selected != nil || !p.Uncertain || e == nil {
				t.Fatal("retry reported durability without sync", p, e)
			}
			if !reflect.DeepEqual(before, tree(t, capsule)) {
				t.Fatal("retry changed capsule")
			}
			f.deps.Fault = nil
			s, p, e := Prepare(t.Context(), f.expected, f.desired, f.workspace, f.deps)
			if e != nil || !p.Reused {
				t.Fatal(p, e)
			}
			s.Close()
		})
	}
}
func TestCapsuleHeldParentStageAndFileReplacementRefusePublication(t *testing.T) {
	for _, kind := range []string{"parent", "stage", "file", "child", "unknown"} {
		t.Run(kind, func(t *testing.T) {
			f := fsFixture(t, setupstore.ModeBundled)
			parent := filepath.Join(f.expected.StateDirectory, "catalogue-providers")
			changed := false
			f.deps.Fault = func(point string) error {
				if point != "publish" {
					return nil
				}
				changed = true
				entries, e := os.ReadDir(parent)
				if e != nil {
					t.Fatal(e)
				}
				var stage string
				for _, entry := range entries {
					if entry.IsDir() {
						stage = filepath.Join(parent, entry.Name())
						break
					}
				}
				target := parent
				switch kind {
				case "stage":
					target = stage
				case "file":
					target = filepath.Join(stage, "registration.json")
				case "child":
					target = filepath.Join(stage, "catalogue")
				case "unknown":
					if e = os.WriteFile(filepath.Join(stage, "unknown"), []byte("preserve"), 0600); e != nil {
						t.Fatal(e)
					}
					return nil
				}
				if e = os.Rename(target, target+"-owned"); e != nil {
					t.Fatal(e)
				}
				if kind == "file" {
					if e = os.WriteFile(target, []byte("unknown"), 0600); e != nil {
						t.Fatal(e)
					}
				} else {
					if e = os.Mkdir(target, 0700); e != nil {
						t.Fatal(e)
					}
					if e = os.WriteFile(filepath.Join(target, "unknown"), []byte("preserve"), 0600); e != nil {
						t.Fatal(e)
					}
				}
				return nil
			}
			if s, _, e := Prepare(t.Context(), f.expected, f.desired, f.workspace, f.deps); e == nil {
				s.Close()
				t.Fatal("replaced held evidence published")
			}
			if !changed {
				t.Fatal("fault not reached")
			}
			if _, e := os.Stat(filepath.Join(parent, f.expected.ProducerID)); !os.IsNotExist(e) {
				t.Fatal("foreign or incomplete capsule published")
			}
			var found bool
			e := filepath.WalkDir(parent, func(p string, d os.DirEntry, e error) error {
				if e != nil {
					return e
				}
				if d.Name() == "unknown" {
					found = true
					if string(fileBytes(t, p)) != "preserve" {
						t.Fatal("foreign bytes changed")
					}
				}
				return nil
			})
			if e != nil {
				t.Fatal(e)
			}
			if kind != "file" && !found {
				t.Fatal("foreign entry removed")
			}
		})
	}
}
func TestSelectionBindsAllRuntimeArgumentsAndExactRegistrationBytes(t *testing.T) {
	f := fsFixture(t, setupstore.ModeBundled)
	s := f.prepare(t)
	s.Close()
	capsule, _ := CapsuleDirectory(f.expected.StateDirectory, f.expected.ProducerID)
	before := tree(t, capsule)
	for _, kind := range []string{"host", "producer", "mode", "root", "path"} {
		expected, running := f.expected, f.running()
		switch kind {
		case "host":
			expected.HostID = "AQAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
		case "producer":
			running.ProducerID = "pr_AQAAAAAAAAAAAAAAAAAAAA"
		case "mode":
			running.Mode = setupstore.ModeExternal
			running.WorkspaceRoot = ""
		case "root":
			running.WorkspaceRoot += "-different"
		case "path":
			running.CatalogueDirectory += "-different"
		}
		if selected, e := OpenSelection(t.Context(), expected, running, f.deps); e == nil {
			selected.Close()
			t.Fatal("argv mismatch accepted", kind)
		}
	}
	if !reflect.DeepEqual(before, tree(t, capsule)) {
		t.Fatal("read refusal changed capsule")
	}
	selected, e := OpenSelection(t.Context(), f.expected, f.running(), f.deps)
	if e != nil {
		t.Fatal(e)
	}
	defer selected.Close()
	path := filepath.Join(capsule, "registration.json")
	original := fileBytes(t, path)
	// Same inode with a semantically equivalent re-encoding is still a change
	// to the exact immutable bytes this running selection accepted.
	if e = os.WriteFile(path, append(append([]byte(nil), original...), '\n'), 0600); e != nil {
		t.Fatal(e)
	}
	if selected.Revalidate(t.Context()) == nil {
		t.Fatal("registration byte mutation accepted")
	}
	if e = os.WriteFile(path, original, 0600); e != nil {
		t.Fatal(e)
	}
	if selected.Revalidate(t.Context()) == nil {
		t.Fatal("byte restoration cleared refusal")
	}
}

func TestCapsuleLeavesUnknownOldFixedCatalogueAndStagingOrphansUntouched(t *testing.T) {
	f := fsFixture(t, setupstore.ModeBundled)
	old := filepath.Join(f.expected.StateDirectory, "catalogue")
	if e := os.Mkdir(old, 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(old, "directory.json"), []byte("unknown old cache"), 0600); e != nil {
		t.Fatal(e)
	}
	before := tree(t, old)
	parent := filepath.Join(f.expected.StateDirectory, "catalogue-providers")
	if e := os.Mkdir(parent, 0700); e != nil {
		t.Fatal(e)
	}
	orphan := filepath.Join(parent, ".prepare-inert")
	if e := os.Mkdir(orphan, 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(orphan, "registration.json"), []byte("incomplete unknown"), 0600); e != nil {
		t.Fatal(e)
	}
	orphanBefore := tree(t, orphan)
	s := f.prepare(t)
	entries, e := os.ReadDir(s.Registration().CatalogueDirectory)
	if e != nil || len(entries) != 0 {
		t.Fatal("old cache was adopted")
	}
	if !reflect.DeepEqual(before, tree(t, old)) || !reflect.DeepEqual(orphanBefore, tree(t, orphan)) {
		t.Fatal("old state or orphan changed")
	}
}

func TestBundledSelectionSurvivesInterruptedAndInFlightPublication(t *testing.T) {
	f := fsFixture(t, setupstore.ModeBundled)
	f.deps.CheckBundled = func(ctx context.Context, reg Registration) error {
		return catalogueworker.InspectPrepared(ctx, workerRegistration(reg), catalogueworker.Dependencies{Reader: f.deps.Reader})
	}
	prepared := f.prepare(t)
	cfg := workerRegistration(prepared.Registration())
	stale := filepath.Join(cfg.CatalogueDirectory, ".native-0123456789abcdef0123456789abcdef.tmp")
	if err := os.WriteFile(stale, []byte("partial synthetic publication"), 0600); err != nil {
		t.Fatal(err)
	}
	open := func() {
		t.Helper()
		s, err := OpenSelection(t.Context(), f.expected, f.running(), f.deps)
		if err != nil {
			t.Fatal("selection was wedged by a valid publication temp", err)
		}
		s.Close()
	}
	open()
	if _, err := os.Stat(stale); err != nil {
		t.Fatal("readiness modified stale evidence", err)
	}

	staged, proceed := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	w, err := catalogueworker.Open(ctx, cfg, catalogueworker.Dependencies{
		Reader: f.deps.Reader,
		Fault: func(stage string) error {
			if stage != "native-state.json:rename" {
				return nil
			}
			close(staged)
			select {
			case <-proceed:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	})
	if err != nil {
		t.Fatal("worker restart failed", err)
	}
	defer func() { cancel(); w.Close() }()
	if _, err = os.Stat(stale); !os.IsNotExist(err) {
		t.Fatal("worker did not remove stale staging file", err)
	}
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	select {
	case <-staged:
	case err := <-done:
		t.Fatal("worker stopped before publication", err)
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not stage publication")
	}
	open()
	close(proceed)
	deadline := time.After(5 * time.Second)
	for {
		open()
		if _, err = os.Stat(filepath.Join(cfg.CatalogueDirectory, "directory.json")); err == nil {
			break
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		select {
		case <-deadline:
			t.Fatal("worker did not publish projection")
		case <-time.After(time.Millisecond):
		}
	}
	cancel()
	if err = <-done; err != nil {
		t.Fatal(err)
	}

	// A lookalike with unsafe permissions must both block selection and stay
	// untouched on worker startup.
	if err = os.WriteFile(stale, nil, 0644); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(stale, 0644); err != nil {
		t.Fatal(err)
	}
	if s, err := OpenSelection(t.Context(), f.expected, f.running(), f.deps); err == nil {
		s.Close()
		t.Fatal("selection accepted unsafe staging file")
	}
	if w, err := catalogueworker.Open(t.Context(), cfg, catalogueworker.Dependencies{Reader: f.deps.Reader}); err == nil {
		w.Close()
		t.Fatal("worker adopted unsafe staging file")
	}
	if _, err = os.Stat(stale); err != nil {
		t.Fatal("worker removed unsafe evidence", err)
	}
	// A hardlinked 0600 staging file (st_nlink > 1) must fail closed and stay untouched.
	if err = os.Chmod(stale, 0600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(filepath.Dir(cfg.CatalogueDirectory), "hardlink-target")
	if err = os.Link(stale, other); err != nil {
		t.Fatal(err)
	}
	if s, err := OpenSelection(t.Context(), f.expected, f.running(), f.deps); err == nil {
		s.Close()
		t.Fatal("selection accepted hardlinked staging file")
	}
	if w, err := catalogueworker.Open(t.Context(), cfg, catalogueworker.Dependencies{Reader: f.deps.Reader}); err == nil {
		w.Close()
		t.Fatal("worker adopted hardlinked staging file")
	}
	if err = os.Remove(other); err != nil {
		t.Fatal(err)
	}
	// An oversized 0600 staging file (> 40 MiB publication cap) must also fail closed.
	if err = os.Truncate(stale, (40<<20)+1); err != nil {
		t.Fatal(err)
	}
	if s, err := OpenSelection(t.Context(), f.expected, f.running(), f.deps); err == nil {
		s.Close()
		t.Fatal("selection accepted oversized staging file")
	}
	if w, err := catalogueworker.Open(t.Context(), cfg, catalogueworker.Dependencies{Reader: f.deps.Reader}); err == nil {
		w.Close()
		t.Fatal("worker adopted oversized staging file")
	}
	if _, err = os.Stat(stale); err != nil {
		t.Fatal("worker removed oversized staging file", err)
	}
}

func workerRegistration(reg Registration) catalogueworker.Config {
	return catalogueworker.Config{HostID: reg.HostID, ProducerID: reg.ProducerID, RootID: *reg.RootID,
		WorkspaceRoot: *reg.WorkspaceRoot, StateDirectory: reg.StateDirectory, CatalogueDirectory: reg.CatalogueDirectory,
		RootEvidence: *reg.RootEvidence, CatalogueEvidence: reg.CatalogueEvidence}
}
