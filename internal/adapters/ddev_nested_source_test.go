//go:build unix

package adapters

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/platform"
)

// The contained reader reads a synthetic nested checkout below a temporary
// directory. No real registry, configuration, project or engine is read.

func (f *sourceFixture) contained() DDEVSourceFacts {
	f.t.Helper()
	nativeContained(f.t)
	info, err := os.Stat(f.root)
	if err != nil {
		f.t.Fatal(err)
	}
	st := info.Sys().(*syscall.Stat_t)
	return ReadContainedDDEVSource(f.home, f.root, int64(st.Dev), uint64(st.Ino))
}

// nativeContained skips where this build has no native directory handles;
// TestContainedSourceWithoutNativeHandlesDecidesNothing covers that case.
func nativeContained(t *testing.T) {
	t.Helper()
	if containedDirectories == nil {
		t.Skip("no native directory reader")
	}
}

// undecided reports facts from which nothing can be started or stopped.
func undecided(facts DDEVSourceFacts) bool {
	return !facts.Decided && !facts.Registered && !facts.LocalOnly && !facts.HooksAbsent && facts.Name == "" && facts.Digest == ""
}

// A contained read of an ordinary tree is the direct read: the same parser,
// bounds, digest and exact registration. Every relevant change moves both
// digests alike, so the observer's digest still confirms the source facts.
func TestContainedSourceReadsWhatTheDirectReadReads(t *testing.T) {
	f := newSourceFixture(t)
	f.project("docker-compose.extra.yaml", "services:\n  web:\n    expose:\n      - 9000\n")
	f.project(".env.web", "VITE_SERVER_URI=https://vite.synthetic-project.ddev.site\n")
	f.project("config.hooks.yaml", "hooks:\n  post-start:\n    - exec: synthetic setup\n")
	direct, contained := f.read(), f.contained()
	if !reflect.DeepEqual(direct, contained) || !contained.Decided || !contained.Registered || contained.HooksAbsent || contained.Name != "synthetic-project" {
		t.Fatalf("contained %+v\ndirect    %+v", contained, direct)
	}
	seen := map[string]bool{contained.Digest: true}
	for label, change := range map[string]func(){
		"modified overlay":    func() { f.project("docker-compose.extra.yaml", "services: {}\n") },
		"added override":      func() { f.project("config.zz.yaml", "additional_hostnames: []\n") },
		"removed env":         func() { f.remove(".env.web") },
		"removed command":     func() { f.remove("commands/web/vite") },
		"added ghost command": func() { f.project("commands/web/ghost-start-prepared", "#!/bin/bash\n") },
	} {
		change()
		direct, contained := f.read(), f.contained()
		if contained.Digest != direct.Digest || seen[contained.Digest] {
			t.Fatalf("%s: contained %s direct %s", label, contained.Digest, direct.Digest)
		}
		seen[contained.Digest] = true
	}
	f.registry("synthetic-project:\n  approot: /synthetic/elsewhere\n")
	if facts := f.contained(); facts.Registered {
		t.Fatal("a registration of another directory identified the child")
	}
}

// A link at .ddev, a command directory or a source file, or a directory
// that is not the proven one, decides nothing, even where the link leads to
// identical content.
func TestContainedSourceRefusesLinksAndReplacedDirectories(t *testing.T) {
	nativeContained(t)
	link := func(f *sourceFixture, name string) {
		path := filepath.Join(f.root, ".ddev", name)
		if name == "" {
			path = filepath.Join(f.root, ".ddev")
		}
		moved := filepath.Join(filepath.Dir(f.root), "moved-"+filepath.Base(path))
		if err := os.Rename(path, moved); err != nil {
			f.t.Fatal(err)
		}
		if err := os.Symlink(moved, path); err != nil {
			f.t.Fatal(err)
		}
	}
	for label, change := range map[string]func(f *sourceFixture){
		".ddev":             func(f *sourceFixture) { link(f, "") },
		"config.yaml":       func(f *sourceFixture) { link(f, "config.yaml") },
		"override file":     func(f *sourceFixture) { link(f, "config.vite.yaml") },
		"command directory": func(f *sourceFixture) { link(f, "commands") },
		"command":           func(f *sourceFixture) { link(f, "commands/web/vite") },
		"compose overlay": func(f *sourceFixture) {
			f.project("docker-compose.extra.yaml", "services: {}\n")
			link(f, "docker-compose.extra.yaml")
		},
		"environment file": func(f *sourceFixture) {
			f.project(".env", "SYNTHETIC=1\n")
			link(f, ".env")
		},
		"fifo environment file": func(f *sourceFixture) {
			if err := syscall.Mkfifo(filepath.Join(f.root, ".ddev", ".env"), 0600); err != nil {
				f.t.Fatal(err)
			}
		},
	} {
		t.Run(label, func(t *testing.T) {
			f := newSourceFixture(t)
			if facts := f.contained(); !facts.Decided || !facts.Registered {
				t.Fatalf("before: %+v", facts)
			}
			change(f)
			if facts := f.contained(); !undecided(facts) {
				t.Fatalf("after: %+v", facts)
			}
		})
	}
	t.Run("replaced root", func(t *testing.T) {
		f := newSourceFixture(t)
		info, _ := os.Stat(f.root)
		st := info.Sys().(*syscall.Stat_t)
		if err := os.Rename(f.root, f.root+"-old"); err != nil {
			t.Fatal(err)
		}
		if err := os.CopyFS(f.root, os.DirFS(f.root+"-old")); err != nil {
			t.Fatal(err)
		}
		if facts := ReadContainedDDEVSource(f.home, f.root, int64(st.Dev), uint64(st.Ino)); !undecided(facts) {
			t.Fatalf("a directory other than the proven one was read: %+v", facts)
		}
	})
	t.Run("root not clean or absent", func(t *testing.T) {
		f := newSourceFixture(t)
		info, _ := os.Stat(f.root)
		st := info.Sys().(*syscall.Stat_t)
		for _, root := range []string{f.root + "/", f.root + "/.ddev/..", "relative", filepath.Join(f.root, "absent")} {
			if facts := ReadContainedDDEVSource(f.home, root, int64(st.Dev), uint64(st.Ino)); !undecided(facts) {
				t.Fatalf("%q: %+v", root, facts)
			}
		}
	})
}

// identity is the device and inode of the fixture's root.
func (f *sourceFixture) identity() (int64, uint64) {
	f.t.Helper()
	info, err := os.Stat(f.root)
	if err != nil {
		f.t.Fatal(err)
	}
	st := info.Sys().(*syscall.Stat_t)
	return int64(st.Dev), uint64(st.Ino)
}

// metadataOnly is a reader whose directories cannot read files.
type metadataOnly struct{ platform.DirectoryReader }

type metadataDirectory struct{ platform.Directory }

func (m metadataOnly) OpenRoot(ctx context.Context, path string) (platform.Directory, platform.Outcome) {
	d, outcome := m.DirectoryReader.OpenRoot(ctx, path)
	if outcome != platform.Found {
		return nil, outcome
	}
	return metadataDirectory{d}, outcome
}

// Without the native handles, or with handles that cannot read files,
// nothing is decided: there is no path-based fallback.
func TestContainedSourceWithoutNativeHandlesDecidesNothing(t *testing.T) {
	f := newSourceFixture(t)
	device, inode := f.identity()
	if facts := readContainedDDEVSource(nil, f.home, f.root, device, inode); !undecided(facts) {
		t.Fatalf("no reader: %+v", facts)
	}
	nativeContained(t)
	if facts := readContainedDDEVSource(metadataOnly{containedDirectories}, f.home, f.root, device, inode); !undecided(facts) {
		t.Fatalf("metadata-only reader: %+v", facts)
	}
}

// swapReader wraps the native reader so that the entry at target is
// replaced once, right before the open that reads it: after every earlier
// read of the tree and before the open itself.
type swapReader struct {
	target string
	swap   func(path string)
	done   bool
}

type swapDirectory struct {
	platform.SourceDirectory
	path   string
	reader *swapReader
}

func (r *swapReader) before(path string) {
	if path == r.target && !r.done {
		r.done = true
		r.swap(path)
	}
}

func (r *swapReader) OpenRoot(ctx context.Context, path string) (platform.Directory, platform.Outcome) {
	d, outcome := containedDirectories.OpenRoot(ctx, path)
	if outcome != platform.Found {
		return nil, outcome
	}
	return swapDirectory{d.(platform.SourceDirectory), path, r}, outcome
}

func (s swapDirectory) OpenChild(name string) (platform.Directory, platform.Outcome) {
	path := filepath.Join(s.path, name)
	s.reader.before(path)
	child, outcome := s.SourceDirectory.OpenChild(name)
	if outcome != platform.Found {
		return nil, outcome
	}
	return swapDirectory{child.(platform.SourceDirectory), path, s.reader}, outcome
}

func (s swapDirectory) ReadFile(name string, limit int64) ([]byte, platform.Outcome) {
	s.reader.before(filepath.Join(s.path, name))
	return s.SourceDirectory.ReadFile(name, limit)
}

// relink moves the entry to a sibling and puts a relative link to it in
// its place: the link names the very file or directory that was there.
func relink(t *testing.T, path string) {
	t.Helper()
	saved := filepath.Join(filepath.Dir(path), "saved-"+filepath.Base(path))
	if err := os.Rename(path, saved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Base(saved), path); err != nil {
		t.Fatal(err)
	}
}

// An entry replaced between the earlier reads and its own open, by a link
// to the same file or directory or by a FIFO, is refused by the open
// itself: the facts are undecided, and the read returns without blocking.
func TestContainedSourceRefusesEntriesReplacedBeforeTheirOpen(t *testing.T) {
	nativeContained(t)
	for label, entry := range map[string]struct {
		name string
		swap func(t *testing.T, path string)
	}{
		".ddev linked to itself":       {".ddev", relink},
		"command directory linked":     {".ddev/commands", relink},
		"config.yaml linked to itself": {".ddev/config.yaml", relink},
		"override linked to itself":    {".ddev/config.vite.yaml", relink},
		"command linked to itself":     {".ddev/commands/web/vite", relink},
		"config.yaml replaced by a FIFO": {".ddev/config.yaml", func(t *testing.T, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(path, 0600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(label, func(t *testing.T) {
			f := newSourceFixture(t)
			device, inode := f.identity()
			if facts := f.contained(); !facts.Decided || !facts.Registered {
				t.Fatalf("before: %+v", facts)
			}
			reader := &swapReader{target: filepath.Join(f.root, entry.name), swap: func(path string) { entry.swap(t, path) }}
			result := make(chan DDEVSourceFacts, 1)
			go func() { result <- readContainedDDEVSource(reader, f.home, f.root, device, inode) }()
			select {
			case facts := <-result:
				if !reader.done {
					t.Fatal("the entry was never opened")
				}
				if !undecided(facts) {
					t.Fatalf("after: %+v", facts)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the read blocked")
			}
		})
	}
}

// A missing, unreadable or oversized source file, or a .ddev with more
// entries than the bound, is answered like the direct read.
func TestContainedSourceBoundsAndProblems(t *testing.T) {
	nativeContained(t)
	t.Run("missing config", func(t *testing.T) {
		f := newSourceFixture(t)
		f.remove("config.yaml")
		if facts := f.contained(); facts.Decided || facts.Registered {
			t.Fatalf("%+v", facts)
		}
	})
	t.Run("missing vite command", func(t *testing.T) {
		f := newSourceFixture(t)
		f.remove("commands/web/vite")
		direct, contained := f.read(), f.contained()
		if !reflect.DeepEqual(direct, contained) || contained.ViteCommand {
			t.Fatalf("contained %+v\ndirect    %+v", contained, direct)
		}
	})
	t.Run("unreadable config", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("permissions do not bind the superuser")
		}
		f := newSourceFixture(t)
		if err := os.Chmod(filepath.Join(f.root, ".ddev", "config.yaml"), 0); err != nil {
			t.Fatal(err)
		}
		if facts := f.contained(); facts.Decided || facts.Registered {
			t.Fatalf("%+v", facts)
		}
	})
	t.Run("oversized config", func(t *testing.T) {
		f := newSourceFixture(t)
		data := make([]byte, MaxConfigBytes+1)
		for i := range data {
			data[i] = '#'
		}
		f.project("config.yaml", string(data))
		if facts := f.contained(); facts.Decided || facts.Registered {
			t.Fatalf("%+v", facts)
		}
	})
	t.Run("entry bound", func(t *testing.T) {
		f := newSourceFixture(t)
		for i := 0; i < maxConfigEntries; i++ {
			f.project("extra-"+strconv.Itoa(i), "")
		}
		if facts := f.contained(); facts.Decided || facts.Registered {
			t.Fatalf("%+v", facts)
		}
	})
}
