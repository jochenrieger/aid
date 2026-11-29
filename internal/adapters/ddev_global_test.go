//go:build unix

package adapters

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/platform"
)

// 1.25.5 newly loads this whole glob. Presence alone is outside the reviewed
// lane, regardless of type, readability, size or YAML shape. No override is
// opened and both direct and contained readers lose their identity proof.
func TestDDEVGlobalOverridesRefusedByMetadata(t *testing.T) {
	nativeContained(t)
	for label, create := range map[string]func(*sourceFixture, string) error{
		"fifo": func(f *sourceFixture, p string) error { return syscall.Mkfifo(p, 0600) },
		"yaml": func(f *sourceFixture, p string) error {
			return os.WriteFile(p, []byte("router_bind_all_interfaces: true\n"), 0600)
		},
		"yml":       func(f *sourceFixture, p string) error { return os.WriteFile(p, nil, 0600) },
		"malformed": func(f *sourceFixture, p string) error { return os.WriteFile(p, []byte("[invalid"), 0600) },
		"oversized": func(f *sourceFixture, p string) error {
			return os.WriteFile(p, []byte(strings.Repeat("x", MaxConfigBytes+1)), 0600)
		},
		"unreadable": func(f *sourceFixture, p string) error {
			if err := os.WriteFile(p, nil, 0600); err != nil {
				return err
			}
			return os.Chmod(p, 0)
		},
		"directory":      func(f *sourceFixture, p string) error { return os.Mkdir(p, 0700) },
		"dangling link":  func(f *sourceFixture, p string) error { return os.Symlink("missing", p) },
		"same-file link": func(f *sourceFixture, p string) error { return os.Symlink("global_config.yaml", p) },
	} {
		t.Run(label, func(t *testing.T) {
			f := newSourceFixture(t)
			before := f.read()
			if !before.Decided {
				t.Fatal("fixture not decided")
			}
			name := "global_config.local.yaml"
			if label == "yml" {
				name = "global_config.local.yml"
			}
			p := filepath.Join(f.home, ".ddev", name)
			if err := create(f, p); err != nil {
				t.Fatal(err)
			}
			for _, facts := range []DDEVSourceFacts{f.read(), f.contained()} {
				if facts.Decided || facts.Registered || facts.LocalOnly || facts.HooksAbsent || facts.Digest != "" || facts.GlobalConfigProblem != "global-overrides-unsupported" {
					t.Fatalf("override admitted: %+v", facts)
				}
			}
			if o := f.observe("synthetic-project"); o.Code != "global-overrides-unsupported" || o.LocalOnly || o.HooksAbsent || o.InputDigest != "" || o.Binding.Verified() {
				t.Fatalf("observation: %+v", o)
			}
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			if again := f.read(); !again.Decided || again.Digest != before.Digest {
				t.Fatalf("absence not restored: %+v", again)
			}
		})
	}
}

// A configured hook changing to another configured hook must change source
// freshness even for a declaration that explicitly skips all hooks.
func TestDDEVGlobalHookConfigurationIsFresh(t *testing.T) {
	nativeContained(t)
	f := newSourceFixture(t)
	f.project("config.yaml", "name: synthetic-project\nskip_global_hooks: true\n")
	seen := map[string]bool{}
	for _, hook := range []string{"pre-start", "post-start", "pre-stop", "post-stop", "pre-exec", "post-exec"} {
		f.global("last_started_version: v1.25.5\nhooks:\n  " + hook + ":\n    - exec-host: synthetic\n")
		facts := f.read()
		if !facts.Decided || facts.HooksAbsent || seen[facts.Digest] {
			t.Fatalf("%s: %+v", hook, facts)
		}
		seen[facts.Digest] = true
		f.global("last_started_version: v1.25.5\nhooks:\n  " + hook + ":\n    - exec-host: changed\n")
		if next := f.read(); next.HooksAbsent || next.Digest == facts.Digest {
			t.Fatalf("changed %s not bound", hook)
		}
	}
	f.global("last_started_version: v1.25.5\nhooks: {}\n")
	f.project("config.hooks.yaml", "hooks:\n  pre-start:\n    - exec-host: synthetic\n")
	if f.read().HooksAbsent {
		t.Fatal("skip_global_hooks hid project hooks")
	}
}

type mutatingGlobalSource struct {
	sourceFiles
	mutate func()
}

func (s mutatingGlobalSource) read(name string) ([]byte, string) {
	if name == ".ddev/config.yaml" {
		s.mutate()
	}
	return s.sourceFiles.read(name)
}

func TestDDEVGlobalOverrideAppearingDuringSourceReadRefusesFreshness(t *testing.T) {
	nativeContained(t)
	f := newSourceFixture(t)
	directory := filepath.Join(f.home, ".ddev")
	files := mutatingGlobalSource{sourceFiles: pathSource{root: f.root}, mutate: func() { f.write(filepath.Join(directory, "global_config.new.yaml"), "") }}
	facts := readDDEVSourceFiles(directory, files)
	if facts.Decided || facts.Digest != "" || facts.GlobalConfigProblem != "global-overrides-unsupported" {
		t.Fatalf("late override: %+v", facts)
	}
}

func TestDDEVGlobalEnumerationRefusesUnsafeOrIncompleteDirectories(t *testing.T) {
	nativeContained(t)
	for label, mutate := range map[string]func(*sourceFixture){
		"linked directory": func(f *sourceFixture) {
			p := filepath.Join(f.home, ".ddev")
			if err := os.Rename(p, p+"-saved"); err != nil {
				f.t.Fatal(err)
			}
			if err := os.Symlink(p+"-saved", p); err != nil {
				f.t.Fatal(err)
			}
		},
		"unreadable directory": func(f *sourceFixture) {
			if os.Geteuid() == 0 {
				f.t.Skip("root cannot establish denial")
			}
			p := filepath.Join(f.home, ".ddev")
			f.t.Cleanup(func() { os.Chmod(p, 0700) })
			if err := os.Chmod(p, 0); err != nil {
				f.t.Fatal(err)
			}
		},
		"entry budget": func(f *sourceFixture) {
			for i := 0; i <= maxConfigEntries; i++ {
				f.write(filepath.Join(f.home, ".ddev", fmt.Sprintf("unrelated-%04d", i)), "")
			}
		},
	} {
		t.Run(label, func(t *testing.T) {
			f := newSourceFixture(t)
			mutate(f)
			if facts := f.read(); facts.Decided || facts.GlobalConfigProblem == "" {
				t.Fatalf("unsafe directory admitted: %+v", facts)
			}
		})
	}
	f := newSourceFixture(t)
	for _, name := range []string{"global_config.yaml.bak", "global_config.yml", "config.local.yaml", "GLOBAL_CONFIG.local.yaml"} {
		f.write(filepath.Join(f.home, ".ddev", name), "")
	}
	if !f.read().Decided {
		t.Fatal("unrelated names refused")
	}
}

// Mutate the namespace while the fake engine answers. Admission must not
// retain a proof read before that request; the next observation may recover
// only after the matching name is removed.
func TestDDEVGlobalOverrideAppearingDuringEngineRead(t *testing.T) {
	nativeContained(t)
	w := newContainerEngineFixture(t)
	root := w.Project("synthetic-project", "name: synthetic-project\nperformance_mode: none\n")
	w.Registry(map[string]string{"synthetic-project": root})
	directory := filepath.Join(w.Home, ".ddev")
	write(t, filepath.Join(directory, "global_config.yaml"), "last_started_version: v1.25.5\nperformance_mode: none\n")
	if err := os.MkdirAll(filepath.Join(directory, "bin"), 0700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(directory, "bin", "docker-compose"), "synthetic")
	if err := os.Chmod(filepath.Join(directory, "bin", "docker-compose"), 0700); err != nil {
		t.Fatal(err)
	}
	observer := NewControlObserver(ControlObserverConfig{Home: w.Home, Getenv: w.Getenv, UID: os.Getuid(), Peers: w.Peers, Products: []EngineProduct{testProduct}, DefaultSocket: w.DefaultSocket()})
	if o := observer.Observe(context.Background(), "synthetic-project", root); o.Code != "" || !o.Binding.Verified() || !o.VersionVerified || !o.LocalOnly {
		t.Fatalf("baseline: %+v", o)
	}
	// The native reader seam deterministically inserts an override on the
	// final metadata pass, after source parsing and engine work.
	original := containedDirectories
	requests := len(w.Engine.Seen())
	containedDirectories = globalMutationReader{DirectoryReader: original, onOpen: func() {
		if len(w.Engine.Seen()) > requests {
			write(t, filepath.Join(directory, "global_config.new.yml"), "")
		}
	}}
	t.Cleanup(func() { containedDirectories = original })
	o := observer.Observe(context.Background(), "synthetic-project", root)
	if o.Code != "global-overrides-unsupported" || o.Binding.Verified() || o.LocalOnly || o.InputDigest != "" {
		t.Fatalf("late override admitted: %+v", o)
	}
}

type globalMutationReader struct {
	platform.DirectoryReader
	onOpen func()
}

func (r globalMutationReader) OpenRoot(ctx context.Context, root string) (platform.Directory, platform.Outcome) {
	r.onOpen()
	return r.DirectoryReader.OpenRoot(ctx, root)
}

type swapOnReadDir struct {
	platform.SourceDirectory
	target   string
	onRead   func(name string)
	onFinish func(name string)
}

func (d swapOnReadDir) ReadFile(name string, limit int64) ([]byte, platform.Outcome) {
	if name == d.target && d.onRead != nil {
		d.onRead(name)
		defer func() {
			if d.onFinish != nil {
				d.onFinish(name)
			}
		}()
	}
	return d.SourceDirectory.ReadFile(name, limit)
}

type swapGlobalReader struct {
	platform.DirectoryReader
	target   string
	onRead   func(name string)
	onFinish func(name string)
}

func (r swapGlobalReader) OpenRoot(ctx context.Context, root string) (platform.Directory, platform.Outcome) {
	dir, outcome := r.DirectoryReader.OpenRoot(ctx, root)
	if outcome != platform.Found {
		return dir, outcome
	}
	src, ok := dir.(platform.SourceDirectory)
	if !ok {
		return dir, outcome
	}
	return swapOnReadDir{SourceDirectory: src, target: r.target, onRead: r.onRead, onFinish: r.onFinish}, outcome
}

// Even if ~/.ddev is temporarily swapped to a replacement directory with
// different global_config.yaml during global_config read and restored before
// final verification, DDEVSource reads global_config.yaml from the held
// directory descriptor rather than by pathname.
func TestDDEVSourceReadsGlobalConfigFromHeldDirectory(t *testing.T) {
	nativeContained(t)
	w := newWorld(t)
	root := w.Project("webonly", "")
	w.Registry(map[string]string{"webonly": root})
	w.containers(item{"webonly", "web", "running", "healthy", root})
	dir := filepath.Join(w.Home, ".ddev")
	write(t, filepath.Join(dir, "global_config.yaml"), "last_started_version: v1.25.4\n")

	alt := filepath.Join(w.Home, ".ddev-alt")
	if err := os.MkdirAll(alt, 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(alt, "global_config.yaml"), "omit_containers: [db]\nlast_started_version: v1.25.4\n")
	saved := filepath.Join(w.Home, ".ddev-saved")

	original := containedDirectories
	swapped := false
	containedDirectories = swapGlobalReader{
		DirectoryReader: original,
		target:          "global_config.yaml",
		onRead: func(string) {
			if err := os.Rename(dir, saved); err != nil {
				t.Errorf("swap out: %v", err)
				return
			}
			if err := os.Rename(alt, dir); err != nil {
				t.Errorf("swap in: %v", err)
				return
			}
			swapped = true
		},
		onFinish: func(string) {
			if !swapped {
				return
			}
			if err := os.Rename(dir, alt); err != nil {
				t.Errorf("restore alt: %v", err)
			}
			if err := os.Rename(saved, dir); err != nil {
				t.Errorf("restore orig: %v", err)
			}
		},
	}
	t.Cleanup(func() { containedDirectories = original })

	out := w.collect()
	if !swapped {
		t.Fatal("global_config.yaml was not read through the held directory handle")
	}
	if out.Availability != model.OK {
		t.Fatalf("unexpected availability: %v (%s)", out.Availability, codes(out))
	}
	p := byName(t, out, "webonly")
	// Original global_config does not omit db, so web-only must remain unhealthy.
	if reason(p) != "unhealthy" || p.State != "unknown" {
		t.Fatalf("replacement directory global_config leaked into derived state: %+v", p)
	}
}

type panicStatDir struct {
	platform.SourceDirectory
	closed *bool
}

func (d panicStatDir) Stat() (platform.DirectoryEntry, platform.Outcome) {
	panic("synthetic stat panic")
}
func (d panicStatDir) Close() { *d.closed = true }

type panicStatReader struct {
	closed *bool
}

func (r panicStatReader) OpenRoot(context.Context, string) (platform.Directory, platform.Outcome) {
	return panicStatDir{closed: r.closed}, platform.Found
}

func TestOpenGlobalDirectoryClosesHandleOnPanic(t *testing.T) {
	closed := false
	original := containedDirectories
	containedDirectories = panicStatReader{closed: &closed}
	t.Cleanup(func() { containedDirectories = original })

	panicked := false
	func() {
		defer func() {
			if recover() != nil {
				panicked = true
			}
		}()
		openGlobalDirectory("/synthetic/ddev")
	}()
	if !panicked || !closed {
		t.Fatalf("expected panic recovery and handle closure, got panicked=%v closed=%v", panicked, closed)
	}
}
