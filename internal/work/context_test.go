//go:build darwin || linux

package work

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func trackedNew(t *testing.T, config Config) *Service {
	t.Helper()
	// Authored tests use only explicit synthetic native evidence.
	if config.Fixture == "" && config.DirectoryReader == nil {
		config.DirectoryReader = &proofReader{birth: syntheticNow}
	}
	s := New(config)
	t.Cleanup(s.Close)
	return s
}
func TestSourceContextExactEncodingAndNone(t *testing.T) {
	for _, value := range []string{NoneContext(), contextDigest("aid.catalogue-context/1", "catalogue", "/a<&>", "12", "34", "2026-10-13T09:00:00Z")} {
		if !ValidContext(value) {
			t.Fatal(value)
		}
	}
	data := []byte(`["aid.catalogue-context/1","catalogue","/a\u003c\u0026\u003e","12","34","2026-10-13T09:00:00Z"]`)
	sum := sha256.Sum256(data)
	if contextDigest("aid.catalogue-context/1", "catalogue", "/a<&>", "12", "34", "2026-10-13T09:00:00Z") != hex.EncodeToString(sum[:]) {
		t.Fatal("noncontract encoding")
	}
	s := trackedNew(t, Config{})
	if proof, ok := s.SourceContext(); !ok || proof != NoneContext() {
		t.Fatal(proof, ok)
	}
	s.Close()
	if _, ok := s.SourceContext(); ok {
		t.Fatal("closed none proved")
	}
}
func TestActualSourceContextMissingAndStickyExternalAndBundled(t *testing.T) {
	for _, bundled := range []bool{false, true} {
		t.Run(map[bool]string{false: "external", true: "bundled"}[bundled], func(t *testing.T) {
			c := newCatalogue(t)
			cfg := c.bundledConfig()
			if !bundled {
				cfg.CatalogueEvidence = nil
				cfg.Provider = nil
			}
			s := trackedNew(t, cfg)
			proof, ok := s.SourceContext()
			if !ok || proof == NoneContext() {
				t.Fatal("missing projection lost configured proof")
			}
			if e := s.View(); e.Status != "missing" || e.SourceContext == nil || *e.SourceContext != proof {
				t.Fatal(e)
			}
			original := syntheticProjection("cover.png")
			c.projection(original)
			if e := s.View(); e.Status != "ok" || e.SourceContext == nil {
				t.Fatal(e)
			}
			c.replaceDirectory()
			// A proof check without reading the new projection must latch refusal.
			if _, ok := s.SourceContext(); ok {
				t.Fatal("replacement proved")
			}
			c.restoreDirectory()
			e := s.View()
			if e.SourceContext != nil || !bytes.Equal(e.Directory, original) || e.Provider.Mode != map[bool]string{false: "external", true: "bundled"}[bundled] {
				t.Fatal(e)
			}
			if _, ok := s.SourceContext(); ok {
				t.Fatal("restored source regained authority")
			}
		})
	}
}
func TestActualReadRootABAExternalAndBundled(t *testing.T) {
	for _, bundled := range []bool{false, true} {
		t.Run(map[bool]string{false: "external", true: "bundled"}[bundled], func(t *testing.T) {
			c := newCatalogue(t)
			cfg := c.bundledConfig()
			if !bundled {
				cfg.CatalogueEvidence = nil
				cfg.Provider = nil
			}
			moved := false
			cfg.hook = func(stage string) {
				if stage == "registered" && !moved {
					moved = true
					c.replaceDirectory()
				}
				if stage == "root-opened" && moved {
					c.restoreDirectory()
				}
			}
			s := trackedNew(t, cfg)
			if _, ok := s.SourceContext(); ok {
				t.Fatal("unrelated actual read descriptor accepted")
			}
			if e := s.View(); e.Directory != nil || e.SourceContext != nil {
				t.Fatal("replacement bytes accepted")
			}
		})
	}
}
func TestExternalDriftDuringReadOrCachedReuseCannotRestore(t *testing.T) {
	for _, stage := range []string{"projection", "read-complete", "cached-read", "thumbnail-read"} {
		t.Run(stage, func(t *testing.T) {
			c := newCatalogue(t)
			cfg := c.bundledConfig()
			cfg.Provider = nil
			cfg.CatalogueEvidence = nil
			original := syntheticProjection("cover.png")
			c.projection(original)
			c.cover("cover.png", syntheticPNG)
			s := trackedNew(t, cfg)
			s.View()
			if stage == "projection" || stage == "read-complete" {
				c.projection(bytes.Replace(original, []byte("Plain"), []byte("Update"), 1))
			}
			fired := false
			s.config.hook = func(at string) {
				if at == stage && !fired {
					fired = true
					c.replaceDirectory()
				}
			}
			if stage == "thumbnail-read" {
				if _, _, ok := s.Thumbnail("cover.png"); ok {
					t.Fatal("cover across drift")
				}
			} else {
				s.View()
			}
			if !fired {
				t.Fatal("hook not exercised")
			}
			c.restoreDirectory()
			if e := s.View(); e.SourceContext != nil || !bytes.Equal(e.Directory, original) {
				t.Fatal("restored unproved bytes", e)
			}
		})
	}
}
func TestHeldActualRootMismatchRefusesEvenWithRestoredPath(t *testing.T) {
	c := newCatalogue(t)
	s := trackedNew(t, c.bundledConfig())
	proof, ok := s.SourceContext()
	if !ok {
		t.Fatal("initial proof")
	}
	other := filepath.Join(c.base, "other")
	if err := os.Mkdir(other, 0700); err != nil {
		t.Fatal(err)
	}
	unrelated, err := openCatalogue(other, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	s.root.Root.Close()
	s.root.Root = unrelated
	if next, ok := s.SourceContext(); ok || next == proof {
		t.Fatal("path proof hid actual descriptor mismatch")
	}
}

func TestSourceContextRejectsNoncanonicalPathEncoding(t *testing.T) {
	for _, directory := range []string{"/synthetic/invalid\xff", "/synthetic/line\n", "/synthetic/nul\x00"} {
		s := trackedNew(t, Config{Directory: directory})
		if proof, ok := s.SourceContext(); ok || proof != "" {
			t.Fatal("noncanonical path proved")
		}
	}
}
