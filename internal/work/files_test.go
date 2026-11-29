//go:build darwin || linux

package work

import (
	"bytes"
	"context"
	"os"
	"runtime"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/platform"
	"github.com/jochenrieger/aid/internal/setupstore"
)

// Synthetic birth evidence on real held descriptors of authored temp trees.
// This exercises descriptor matching on no-cgo builds too. Production uses
// only the unchanged native bridge, with real fstat/fstatfs birth evidence.
type proofReader struct {
	birth   time.Time
	handles atomic.Int32
	calls   atomic.Int32
}
type proofDirectory struct {
	platform.CatalogueDirectory
	reader *proofReader
	file   *os.File
}

func (r *proofReader) OpenRoot(_ context.Context, p string) (platform.Directory, platform.Outcome) {
	r.calls.Add(1)
	if _, err := inspectPath(p); err != nil {
		if os.IsNotExist(err) {
			return nil, platform.Gone
		}
		return nil, platform.Denied
	}
	f, err := openDirectory(p)
	if err != nil {
		return nil, platform.Failed
	}
	r.handles.Add(1)
	return &proofDirectory{reader: r, file: f}, platform.Found
}
func (d *proofDirectory) Identity() (platform.DirectoryIdentity, platform.Outcome) {
	info, err := d.file.Stat()
	if err != nil {
		return platform.DirectoryIdentity{}, platform.Failed
	}
	st := info.Sys().(*syscall.Stat_t)
	device := uint64(st.Dev)
	if runtime.GOOS == "darwin" {
		device = uint64(uint32(st.Dev))
	}
	return platform.DirectoryIdentity{Device: device, Inode: st.Ino, Birth: d.reader.birth, UID: st.Uid, Perm: uint32(info.Mode().Perm()), Local: true}, platform.Found
}
func (d *proofDirectory) Close() { d.file.Close(); d.reader.handles.Add(-1) }
func (r *proofReader) evidence(t *testing.T, p string) setupstore.Evidence {
	t.Helper()
	d, o := r.OpenRoot(context.Background(), p)
	if o != platform.Found {
		t.Fatal("synthetic proof", o)
	}
	i, o := d.(platform.CatalogueDirectory).Identity()
	d.Close()
	if o != platform.Found {
		t.Fatal(o)
	}
	return setupstore.Evidence{Device: i.Device, Inode: i.Inode, Birth: i.Birth.UTC().Format(time.RFC3339Nano)}
}
func (c *catalogue) bundledConfig() Config {
	reader := &proofReader{birth: syntheticNow.Add(-time.Hour)}
	evidence := reader.evidence(c.t, c.dir)
	c.t.Cleanup(func() {
		if reader.handles.Load() != 0 {
			c.t.Error("registered proof descriptor leaked", reader.handles.Load())
		}
	})
	return Config{Directory: c.dir, CatalogueEvidence: &evidence, DirectoryReader: reader, now: func() time.Time { return c.now }, Provider: func() Provider { return Provider{Mode: "bundled", RefreshAvailable: true} }}
}
func (c *catalogue) replaceDirectory() {
	c.t.Helper()
	if err := os.Rename(c.dir, c.dir+"-old"); err != nil {
		c.t.Fatal(err)
	}
	if err := os.MkdirAll(c.thumbnails, 0700); err != nil {
		c.t.Fatal(err)
	}
	c.projection(bytes.Replace(syntheticProjection("cover.png"), []byte(`"Plain"`), []byte(`"Unregistered replacement"`), 1))
	c.cover("cover.png", append(bytes.Clone(syntheticPNG), []byte("unregistered-cover")...))
}
func (c *catalogue) restoreDirectory() {
	c.t.Helper()
	if err := os.RemoveAll(c.dir); err != nil {
		c.t.Fatal(err)
	}
	if err := os.Rename(c.dir+"-old", c.dir); err != nil {
		c.t.Fatal(err)
	}
}
func assertRegisteredRefusal(t *testing.T, s *Service, original []byte) {
	t.Helper()
	got := s.View()
	if got.Provider.RefreshAvailable || got.Provider.Reason == nil || *got.Provider.Reason != "catalogue-unavailable" || got.Connection.State != "offline" || !bytes.Equal(got.Directory, original) {
		t.Fatal("unregistered projection or misleading availability", got.Provider, got.Status, got.Connection)
	}
	if _, _, ok := s.Thumbnail("cover.png"); ok {
		t.Fatal("thumbnail read after terminal registration failure")
	}
}

func TestRegisteredDirectoryReplacementBeforeFirstOrCachedRead(t *testing.T) {
	for _, warm := range []bool{false, true} {
		for _, operation := range []string{"view", "thumbnail"} {
			t.Run(operation+map[bool]string{true: "-cached", false: "-first"}[warm], func(t *testing.T) {
				c := newCatalogue(t)
				original := syntheticProjection("cover.png")
				c.projection(original)
				c.cover("cover.png", syntheticPNG)
				cfg := c.bundledConfig()
				lost := 0
				cfg.RegistrationLost = func() { lost++ }
				s := trackedNew(t, cfg)
				if warm {
					if !bytes.Equal(s.View().Directory, original) {
						t.Fatal("failed to warm cache")
					}
				}
				c.replaceDirectory()
				if operation == "thumbnail" {
					if _, _, ok := s.Thumbnail("cover.png"); ok {
						t.Fatal("replacement thumbnail served")
					}
				}
				expected := []byte(nil)
				if warm {
					expected = original
				}
				assertRegisteredRefusal(t, s, expected)
				c.restoreDirectory()
				assertRegisteredRefusal(t, s, expected)
				if lost != 1 {
					t.Fatal("registration failure was not latched once", lost)
				}
				// A new reader with the same explicit evidence may recover the original
				// incarnation. The refused instance never reopens itself.
				if got := trackedNew(t, cfg).View(); got.Status != "ok" || !bytes.Equal(got.Directory, original) {
					t.Fatal("verified original could not recover on fresh instance")
				}
			})
		}
	}
}
func TestRegisteredDirectoryReplacementDuringReads(t *testing.T) {
	for _, stage := range []string{"registered", "root", "root-opened", "projection", "read-complete", "cached-read", "service", "thumbnails", "thumbnail", "thumbnail-read"} {
		t.Run(stage, func(t *testing.T) {
			c := newCatalogue(t)
			original := syntheticProjection("cover.png")
			c.projection(original)
			c.cover("cover.png", syntheticPNG)
			cfg := c.bundledConfig()
			s := trackedNew(t, cfg)
			if got := s.View(); got.Status != "ok" {
				t.Fatal("initial projection", got.Status)
			}
			// Force a new valid projection read for the uncached-read hooks.
			if stage == "projection" || stage == "read-complete" {
				c.projection(bytes.Replace(original, []byte(`"Plain"`), []byte(`"Legitimate update"`), 1))
			}
			fired := false
			hook := func(at string) {
				if at == stage && !fired {
					fired = true
					c.replaceDirectory()
				}
			}
			if stage == "registered" || stage == "root" || stage == "root-opened" {
				cfg.hook = hook
				s = trackedNew(t, cfg)
				if !fired {
					t.Fatal("opening replacement hook not reached")
				}
				assertRegisteredRefusal(t, s, nil)
				c.restoreDirectory()
				assertRegisteredRefusal(t, s, nil)
				return
			}
			s.config.hook = hook
			thumbnail := stage == "service" || stage == "thumbnails" || stage == "thumbnail" || stage == "thumbnail-read"
			if thumbnail {
				if _, _, ok := s.Thumbnail("cover.png"); ok {
					t.Fatal("thumbnail served across replacement")
				}
			} else {
				s.View()
			}
			if !fired {
				t.Fatal("replacement hook not reached")
			}
			assertRegisteredRefusal(t, s, original)
			c.restoreDirectory()
			assertRegisteredRefusal(t, s, original)
		})
	}
}
func TestRegisteredDirectoryProofIsNotRunningModeOrMutableInput(t *testing.T) {
	c := newCatalogue(t)
	original := syntheticProjection("cover.png")
	c.projection(original)
	cfg := c.bundledConfig()
	cfg.CatalogueEvidence = nil
	s := trackedNew(t, cfg)
	assertRegisteredRefusal(t, s, nil)
	for _, field := range []string{"device", "inode", "birth"} {
		t.Run(field, func(t *testing.T) {
			cfg := c.bundledConfig()
			switch field {
			case "device":
				cfg.CatalogueEvidence.Device++
			case "inode":
				cfg.CatalogueEvidence.Inode++
			case "birth":
				cfg.CatalogueEvidence.Birth = syntheticNow.Format(time.RFC3339Nano)
			}
			assertRegisteredRefusal(t, trackedNew(t, cfg), nil)
		})
	}
	cfg = c.bundledConfig()
	s = trackedNew(t, cfg)
	// Caller mutation cannot retarget the instance's copied registration.
	cfg.CatalogueEvidence.Inode++
	if got := s.View(); got.Status != "ok" || !bytes.Equal(got.Directory, original) {
		t.Fatal("registration was aliased")
	}
	// Birth drift is refused even with the same device and inode.
	cfg.DirectoryReader.(*proofReader).birth = syntheticNow
	assertRegisteredRefusal(t, s, original)
}
func TestRegisteredProjectionFailureCanRecoverWithoutAdoptingDirectory(t *testing.T) {
	c := newCatalogue(t)
	cfg := c.bundledConfig()
	s := trackedNew(t, cfg)
	if got := s.View(); got.Status != "missing" || !got.Provider.RefreshAvailable {
		t.Fatal("missing projection was treated as directory drift")
	}
	original := syntheticProjection("cover.png")
	c.projection(original)
	if got := s.View(); got.Status != "ok" || !bytes.Equal(got.Directory, original) {
		t.Fatal("projection did not recover")
	}
	c.projection([]byte("{}"))
	if got := s.View(); got.Status != "invalid" || !got.Provider.RefreshAvailable {
		t.Fatal("invalid projection was treated as directory drift")
	}
	c.projection(original)
	if got := s.View(); got.Status != "ok" {
		t.Fatal("safe projection did not recover")
	}
}

func TestNativeProofBindsActualOpenedReadRoot(t *testing.T) {
	reader, _ := platform.SystemDirectoryReader()
	if reader == nil {
		t.Skip("native birth proof is unavailable in this build")
	}
	c := newCatalogue(t)
	original := syntheticProjection("cover.png")
	c.projection(original)
	c.cover("cover.png", syntheticPNG)
	d, o := reader.OpenRoot(context.Background(), c.dir)
	if o != platform.Found {
		t.Fatal(o)
	}
	i, o := d.(platform.CatalogueDirectory).Identity()
	d.Close()
	if o != platform.Found {
		t.Fatal(o)
	}
	evidence := setupstore.Evidence{Device: i.Device, Inode: i.Inode, Birth: i.Birth.UTC().Format(time.RFC3339Nano)}
	cfg := Config{Directory: c.dir, CatalogueEvidence: &evidence, DirectoryReader: reader, Provider: func() Provider { return Provider{Mode: "bundled", RefreshAvailable: true} }, now: func() time.Time { return c.now }}
	s := trackedNew(t, cfg)
	if got := s.View(); got.Status != "ok" {
		t.Fatal("native held proof refused", got.Status)
	}
	c.replaceDirectory()
	assertRegisteredRefusal(t, s, original)
	// Same-path safe replacement cannot recover. A fresh explicit registration
	// can construct a fresh reader, without changing this instance's producer.
	next, o := reader.OpenRoot(context.Background(), c.dir)
	if o != platform.Found {
		t.Fatal(o)
	}
	ni, _ := next.(platform.CatalogueDirectory).Identity()
	next.Close()
	cfg.CatalogueEvidence = &setupstore.Evidence{Device: ni.Device, Inode: ni.Inode, Birth: ni.Birth.UTC().Format(time.RFC3339Nano)}
	if got := trackedNew(t, cfg).View(); got.Status != "ok" || !bytes.Contains(got.Directory, []byte("Unregistered replacement")) {
		t.Fatal("new explicit registration did not use its own proof")
	}
	assertRegisteredRefusal(t, s, original)
}

func TestOpenedReadDescriptorCannotAdoptReplacementThenRestoredPath(t *testing.T) {
	c := newCatalogue(t)
	original := syntheticProjection("cover.png")
	c.projection(original)
	c.cover("cover.png", syntheticPNG)
	cfg := c.bundledConfig()
	// The registered native proof is held first, then the os.Root opens a safe
	// replacement, then the original pathname returns. Path checks alone would
	// accept this ABA case. The actual read descriptor must still be refused.
	moved, restored := false, false
	cfg.hook = func(stage string) {
		if stage == "registered" && !moved {
			moved = true
			c.replaceDirectory()
		}
		if stage == "root-opened" && moved && !restored {
			restored = true
			c.restoreDirectory()
		}
	}
	s := trackedNew(t, cfg)
	assertRegisteredRefusal(t, s, nil)
	if !moved || !restored {
		t.Fatal("descriptor substitution was not exercised")
	}
	if got := trackedNew(t, c.bundledConfig()).View(); got.Status != "ok" {
		t.Fatal("original path was not restored")
	}
}
func TestFixtureDoesNotUseRegisteredDirectoryProof(t *testing.T) {
	c := newCatalogue(t)
	cfg := c.bundledConfig()
	cfg.Fixture = "healthy"
	reader := cfg.DirectoryReader.(*proofReader)
	before := reader.calls.Load()
	cfg.RegistrationLost = func() { t.Fatal("fixture invalidated a real registration") }
	cfg.hook = func(string) { t.Fatal("fixture read configured directory") }
	s := trackedNew(t, cfg)
	s.View()
	s.Thumbnail("cover.png")
	if reader.calls.Load() != before {
		t.Fatal("fixture consulted registered reader")
	}
}
