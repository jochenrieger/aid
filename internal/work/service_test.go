//go:build darwin || linux

package work

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

var syntheticNow = time.Date(2026, 10, 13, 9, 0, 0, 0, time.UTC)

var syntheticPNG = fixtureCover()
var syntheticJPEG = []byte{0xff, 0xd8, 0xff, 0xe0, 0, 0}
var syntheticWebP = []byte("RIFF\x04\x00\x00\x00WEBPVP8 ")

// syntheticProjection names the given covers, one entry each.
func syntheticProjection(covers ...string) []byte {
	stamp := syntheticNow.Format(time.RFC3339)
	entries := []any{object{"id": "plain", "record_key": "project:plain", "name": "Plain", "kind": "project", "synthetic_extension": object{"kept": true}}}
	for _, cover := range covers {
		entries = append(entries, object{"id": cover, "record_key": "project:" + cover, "name": cover, "kind": "project", "cover": object{"file": cover, "captured_at": stamp}})
	}
	data, _ := json.MarshalIndent(object{"schema": DirectorySchema, "generated_at": stamp, "metadata_at": stamp, "last_attempt": object{"success": true}, "projects": entries, "synthetic_top": 1}, "", " ")
	return data
}

// catalogue is a synthetic catalogue directory in a private temp directory.
type catalogue struct {
	t          *testing.T
	base, dir  string
	thumbnails string
	stages     []string
	hook       func(stage string)
	now        time.Time
}

func newCatalogue(t *testing.T) *catalogue {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := &catalogue{t: t, base: base, dir: filepath.Join(base, "nest", "catalogue"), now: syntheticNow}
	c.thumbnails = filepath.Join(c.dir, "service", "thumbnails")
	if err := os.MkdirAll(c.thumbnails, 0700); err != nil {
		t.Fatal(err)
	}
	c.chmod(c.dir, 0755)
	return c
}

func (c *catalogue) service() *Service {
	return trackedNew(c.t, Config{DirectoryReader: &proofReader{birth: syntheticNow.Add(-time.Hour)}, Directory: c.dir, now: func() time.Time { return c.now }, hook: func(stage string) {
		c.stages = append(c.stages, stage)
		if c.hook != nil {
			c.hook(stage)
		}
	}})
}
func (c *catalogue) chmod(name string, mode os.FileMode) {
	c.t.Helper()
	if err := os.Chmod(name, mode); err != nil {
		c.t.Fatal(err)
	}
}

// write replaces a file atomically, as the catalogue service does.
func (c *catalogue) write(name string, data []byte, mode os.FileMode) {
	c.t.Helper()
	temp := name + ".tmp"
	if err := os.WriteFile(temp, data, mode); err != nil {
		c.t.Fatal(err)
	}
	c.chmod(temp, mode)
	if err := os.Rename(temp, name); err != nil {
		c.t.Fatal(err)
	}
}
func (c *catalogue) projection(data []byte) {
	c.write(filepath.Join(c.dir, projectionName), data, 0600)
}
func (c *catalogue) cover(name string, data []byte) {
	c.write(filepath.Join(c.thumbnails, name), data, 0600)
}
func (c *catalogue) parses() int {
	return strings.Count(strings.Join(c.stages, " "), "projection")
}

func expect(t *testing.T, e Envelope, status, reason, state string) {
	t.Helper()
	got := "null"
	if e.Reason != nil {
		got = *e.Reason
	}
	if e.Schema != Schema || e.Status != status || got != reason || e.Connection.State != state || e.Connection.Message == "" || (status == "ok") != (e.Directory != nil) {
		t.Fatalf("envelope %s %s %s, directory %t; expected %s %s %s", e.Status, got, e.Connection.State, e.Directory != nil, status, reason, state)
	}
}

func TestUnconfiguredAndMissing(t *testing.T) {
	s := trackedNew(t, Config{})
	expect(t, s.View(), "unconfigured", "work-unconfigured", "error")
	if _, _, ok := s.Thumbnail("cover.png"); ok {
		t.Fatal("unconfigured service served a cover")
	}
	if data, _ := json.Marshal(s.View()); !strings.Contains(string(data), `"directory":null`) || !strings.Contains(string(data), `"reason":"work-unconfigured"`) {
		t.Fatal("unconfigured envelope shape", string(data))
	}
	c := newCatalogue(t)
	expect(t, c.service().View(), "missing", "projection-missing", "error")
	expect(t, trackedNew(t, Config{Directory: filepath.Join(c.base, "absent", "nest", "catalogue")}).View(), "missing", "projection-missing", "error")
	for _, directory := range []string{"relative/catalogue", c.dir + "/", c.dir + "/../catalogue"} {
		expect(t, trackedNew(t, Config{Directory: directory}).View(), "unsafe", "projection-unsafe", "error")
	}
}

func TestProjectionIsServedUnchangedAndCachedByIdentity(t *testing.T) {
	c := newCatalogue(t)
	first := syntheticProjection()
	c.projection(first)
	s := c.service()
	e := s.View()
	expect(t, e, "ok", "null", "connected")
	if !bytes.Equal(e.Directory, first) || !bytes.Contains(e.Directory, []byte("synthetic_extension")) {
		t.Fatal("the projection bytes were changed")
	}
	e.Directory[0] = 'x'
	expect(t, s.View(), "ok", "null", "connected")
	if c.parses() != 1 || !bytes.Equal(s.View().Directory, first) {
		t.Fatal("an unchanged file was read again or the cache was aliased", c.parses())
	}
	second := syntheticProjection("cover.png")
	c.projection(second)
	if e = s.View(); !bytes.Equal(e.Directory, second) || c.parses() != 2 {
		t.Fatal("a replaced file was not picked up")
	}
	// Permissions are checked before the cached result is reused.
	c.chmod(filepath.Join(c.dir, projectionName), 0640)
	expect(t, s.View(), "unsafe", "projection-unsafe", "error")
	c.chmod(filepath.Join(c.dir, projectionName), 0600)
	expect(t, s.View(), "ok", "null", "connected")
	c.chmod(c.dir, 0775)
	if e := s.View(); e.SourceContext != nil || !bytes.Equal(e.Directory, second) {
		t.Fatal("unsafe directory retained authority", e)
	}
	c.chmod(c.dir, 0700)
	if e := s.View(); e.SourceContext != nil {
		t.Fatal("restoration cleared refusal")
	}
	s = c.service()
	expect(t, s.View(), "ok", "null", "connected")
	if err := os.Remove(filepath.Join(c.dir, projectionName)); err != nil {
		t.Fatal(err)
	}
	expect(t, s.View(), "missing", "projection-missing", "error")
	// An invalid file is remembered by identity too.
	c.projection([]byte(`{"schema":"cag-directory/0"}`))
	before := c.parses()
	expect(t, s.View(), "invalid", "projection-invalid", "error")
	expect(t, s.View(), "invalid", "projection-invalid", "error")
	if c.parses() != before+1 {
		t.Fatal("an unchanged invalid file was read again")
	}
}

func TestUnsafeProjectionFiles(t *testing.T) {
	valid := syntheticProjection()
	name := func(c *catalogue) string { return filepath.Join(c.dir, projectionName) }
	for label, arrange := range map[string]func(c *catalogue){
		"symlinked file": func(c *catalogue) {
			c.write(filepath.Join(c.base, "outside.json"), valid, 0600)
			if err := os.Symlink(filepath.Join(c.base, "outside.json"), name(c)); err != nil {
				c.t.Fatal(err)
			}
		},
		"link inside the directory": func(c *catalogue) {
			c.write(filepath.Join(c.dir, "other.json"), valid, 0600)
			if err := os.Symlink("other.json", name(c)); err != nil {
				c.t.Fatal(err)
			}
		},
		"group readable": func(c *catalogue) { c.write(name(c), valid, 0640) },
		"world readable": func(c *catalogue) { c.write(name(c), valid, 0604) },
		"fifo": func(c *catalogue) {
			if err := syscall.Mkfifo(name(c), 0600); err != nil {
				c.t.Fatal(err)
			}
		},
		"directory": func(c *catalogue) {
			if err := os.Mkdir(name(c), 0700); err != nil {
				c.t.Fatal(err)
			}
		},
		"group writable directory": func(c *catalogue) { c.projection(valid); c.chmod(c.dir, 0770) },
		"world writable directory": func(c *catalogue) { c.projection(valid); c.chmod(c.dir, 0702) },
	} {
		t.Run(label, func(t *testing.T) {
			c := newCatalogue(t)
			arrange(c)
			expect(t, c.service().View(), "unsafe", "projection-unsafe", "error")
		})
	}
	t.Run("symlinked ancestor", func(t *testing.T) {
		c := newCatalogue(t)
		c.projection(valid)
		if err := os.Symlink(c.base, filepath.Join(c.base, "alias")); err != nil {
			t.Fatal(err)
		}
		expect(t, trackedNew(t, Config{Directory: filepath.Join(c.base, "alias", "nest", "catalogue")}).View(), "unsafe", "projection-unsafe", "error")
		if err := os.Symlink(c.dir, filepath.Join(c.base, "direct")); err != nil {
			t.Fatal(err)
		}
		expect(t, trackedNew(t, Config{Directory: filepath.Join(c.base, "direct")}).View(), "unsafe", "projection-unsafe", "error")
	})
	t.Run("too large", func(t *testing.T) {
		c := newCatalogue(t)
		c.projection(valid)
		if err := os.Truncate(name(c), ProjectionLimit+1); err != nil {
			t.Fatal(err)
		}
		expect(t, c.service().View(), "too-large", "projection-size-limit", "error")
		if err := os.Truncate(name(c), ProjectionLimit); err != nil {
			t.Fatal(err)
		}
		expect(t, c.service().View(), "invalid", "projection-invalid", "error")
	})
}

// The hook replaces a file or directory between its inspection and its open.
// Every replacement holds safe content, so only the identity check refuses.
func TestReplacementBetweenInspectionAndOpenIsRefused(t *testing.T) {
	valid := syntheticProjection("cover.png")
	// other is a second directory with the same safe content.
	other := func(c *catalogue, parent, name string) string {
		directory := filepath.Join(parent, name)
		if err := os.Mkdir(directory, 0700); err != nil {
			c.t.Fatal(err)
		}
		return directory
	}
	swap := func(c *catalogue, path, target string) {
		if os.Rename(path, path+".moved") != nil || os.Symlink(target, path) != nil {
			c.t.Fatal("replace", path)
		}
	}
	replacements := map[string]func(c *catalogue){
		"root": func(c *catalogue) {
			directory := other(c, c.base, "other")
			c.write(filepath.Join(directory, projectionName), valid, 0600)
			swap(c, c.dir, directory)
		},
		"projection": func(c *catalogue) { c.projection(valid) },
		"service": func(c *catalogue) {
			directory := other(c, other(c, c.dir, "second"), "thumbnails")
			c.write(filepath.Join(directory, "cover.png"), syntheticPNG, 0600)
			swap(c, filepath.Join(c.dir, "service"), "second")
		},
		"thumbnails": func(c *catalogue) {
			directory := other(c, filepath.Dir(c.thumbnails), "second")
			c.write(filepath.Join(directory, "cover.png"), syntheticPNG, 0600)
			swap(c, c.thumbnails, "second")
		},
		"thumbnail": func(c *catalogue) { c.cover("cover.png", syntheticPNG) },
	}
	for stage, replace := range replacements {
		for _, view := range []bool{false, true} {
			if view && stage != "root" && stage != "projection" {
				continue
			}
			t.Run(stage, func(t *testing.T) {
				c := newCatalogue(t)
				c.projection(valid)
				c.cover("cover.png", syntheticPNG)
				done := false
				c.hook = func(at string) {
					if at == stage && !done {
						done = true
						replace(c)
					}
				}
				s := c.service()
				if view {
					expect(t, s.View(), "unsafe", "projection-unsafe", "error")
				} else if _, _, ok := s.Thumbnail("cover.png"); ok {
					t.Fatal("a replaced path was served")
				}
				if !done {
					t.Fatal("the replacement did not run")
				}
				// Without a replacement the same request is served, unless the
				// directory itself is now a link.
				if stage != "root" && stage != "service" && stage != "thumbnails" {
					if _, _, ok := s.Thumbnail("cover.png"); !ok {
						t.Fatal("the next request was refused")
					}
				}
			})
		}
	}
}

// replaced runs one request while the hook replaces a path once at its
// stage, and reports the outcome. A request that does not return within the
// limit fails the test; release then lets it end so nothing is left behind.
func replaced(t *testing.T, stage string, view bool, replace func(c *catalogue), release func(c *catalogue)) {
	t.Helper()
	c := newCatalogue(t)
	c.projection(syntheticProjection("cover.png"))
	c.cover("cover.png", syntheticPNG)
	done := false
	c.hook = func(at string) {
		if at == stage && !done {
			done = true
			replace(c)
		}
	}
	s := c.service()
	refused := make(chan bool, 1)
	go func() {
		if view {
			e := s.View()
			refused <- e.Status == "unsafe" && e.Directory == nil
		} else {
			_, _, ok := s.Thumbnail("cover.png")
			refused <- !ok
		}
	}()
	select {
	case ok := <-refused:
		if !ok || !done {
			t.Fatal("a replaced path was served, or the replacement did not run:", stage, done)
		}
	case <-time.After(2 * time.Second):
		if release != nil {
			release(c)
			<-refused
		}
		t.Fatal("the request blocked on a replaced path:", stage)
	}
}

// A FIFO put in place of a directory or file after its inspection is refused
// at once: no open waits for a writer, so the service lock is never held.
func TestReplacementByFIFONeverBlocks(t *testing.T) {
	for stage, target := range map[string]func(c *catalogue) string{
		"root":       func(c *catalogue) string { return c.dir },
		"projection": func(c *catalogue) string { return filepath.Join(c.dir, projectionName) },
		"service":    func(c *catalogue) string { return filepath.Dir(c.thumbnails) },
		"thumbnails": func(c *catalogue) string { return c.thumbnails },
		"thumbnail":  func(c *catalogue) string { return filepath.Join(c.thumbnails, "cover.png") },
	} {
		for _, view := range []bool{false, true} {
			if view && stage != "root" && stage != "projection" {
				continue
			}
			t.Run(stage, func(t *testing.T) {
				replaced(t, stage, view, func(c *catalogue) {
					if os.Rename(target(c), target(c)+".old") != nil || syscall.Mkfifo(target(c), 0600) != nil {
						c.t.Error("replace by a FIFO")
					}
				}, func(c *catalogue) {
					// Opening the other end lets a blocked open return.
					if fd, err := syscall.Open(target(c), syscall.O_RDWR|syscall.O_NONBLOCK, 0); err == nil {
						defer syscall.Close(fd)
						time.Sleep(200 * time.Millisecond)
					}
				})
			})
		}
	}
}

// A link put in place of an inspected name is refused even when it leads to
// the inspected file or directory itself. The root would resolve such a link
// inside itself, so this is the service's own check, not the open's.
func TestLinkToTheInspectedFileOrDirectoryIsRefused(t *testing.T) {
	for label, at := range map[string]struct {
		stage  string
		target func(c *catalogue) string
	}{
		"ancestor":   {"root", func(c *catalogue) string { return filepath.Dir(c.dir) }},
		"root":       {"root", func(c *catalogue) string { return c.dir }},
		"projection": {"projection", func(c *catalogue) string { return filepath.Join(c.dir, projectionName) }},
		"service":    {"service", func(c *catalogue) string { return filepath.Dir(c.thumbnails) }},
		"thumbnails": {"thumbnails", func(c *catalogue) string { return c.thumbnails }},
		"thumbnail":  {"thumbnail", func(c *catalogue) string { return filepath.Join(c.thumbnails, "cover.png") }},
	} {
		for _, view := range []bool{false, true} {
			if view && at.stage != "root" && at.stage != "projection" {
				continue
			}
			t.Run(label, func(t *testing.T) {
				replaced(t, at.stage, view, func(c *catalogue) {
					target := at.target(c)
					if os.Rename(target, target+".old") != nil || os.Symlink(filepath.Base(target)+".old", target) != nil {
						c.t.Error("replace by a link")
					}
				}, nil)
			})
		}
	}
}

func TestConnectionIsComputedAtRequestTime(t *testing.T) {
	c := newCatalogue(t)
	c.projection(syntheticProjection())
	s := c.service()
	expect(t, s.View(), "ok", "null", "connected")
	c.now = syntheticNow.Add(StaleAfter)
	expect(t, s.View(), "ok", "null", "connected")
	c.now = syntheticNow.Add(StaleAfter + time.Second)
	if e := s.View(); e.Connection.State != "offline" || !strings.Contains(e.Connection.Message, "15 minutes") || c.parses() != 1 {
		t.Fatal("stale metadata is not offline, or the file was read again", e.Connection)
	}
	c.now = syntheticNow
	c.projection(bytes.Replace(syntheticProjection(), []byte(`"success": true`), []byte(`"success": false`), 1))
	if e := s.View(); e.Status != "ok" || e.Connection.State != "offline" || !strings.Contains(e.Connection.Message, "last update of the project list failed") {
		t.Fatal("a failed attempt is not offline with last-good data", e.Connection)
	}
}

func TestThumbnails(t *testing.T) {
	c := newCatalogue(t)
	names := []string{"cover.png", "photo.jpg", "photo.jpeg", "shot.webp", "wrong.png", "empty.png", "large.png", "open.png", "link.png", "case.png", "absent.png", "fifo.png"}
	c.projection(syntheticProjection(names...))
	c.cover("cover.png", syntheticPNG)
	c.cover("photo.jpg", syntheticJPEG)
	c.cover("photo.jpeg", syntheticJPEG)
	c.cover("shot.webp", syntheticWebP)
	c.cover("wrong.png", syntheticJPEG)
	c.cover("empty.png", nil)
	c.cover("large.png", append(bytes.Clone(syntheticPNG), make([]byte, ThumbnailLimit)...))
	c.write(filepath.Join(c.thumbnails, "open.png"), syntheticPNG, 0644)
	c.cover("unnamed.png", syntheticPNG)
	c.cover("Case.png", syntheticPNG)
	if os.Symlink("cover.png", filepath.Join(c.thumbnails, "link.png")) != nil || syscall.Mkfifo(filepath.Join(c.thumbnails, "fifo.png"), 0600) != nil {
		t.Fatal("arrange link and fifo")
	}
	s := c.service()
	for name, contentType := range map[string]string{"cover.png": "image/png", "photo.jpg": "image/jpeg", "photo.jpeg": "image/jpeg", "shot.webp": "image/webp"} {
		data, got, ok := s.Thumbnail(name)
		if !ok || got != contentType || len(data) == 0 {
			t.Fatal("cover not served", name, got, ok)
		}
	}
	exact := append(bytes.Clone(syntheticPNG), make([]byte, ThumbnailLimit-len(syntheticPNG))...)
	c.cover("large.png", exact)
	if data, _, ok := s.Thumbnail("large.png"); !ok || len(data) != ThumbnailLimit {
		t.Fatal("a cover of exactly the limit was refused")
	}
	c.cover("large.png", append(exact, 0))
	refused := []string{"wrong.png", "empty.png", "large.png", "open.png", "link.png", "case.png", "absent.png", "fifo.png",
		// Present and safe, but no entry of the projection names it.
		"unnamed.png", "Case.png", "COVER.PNG", "", ".png", "cover.gif", "../directory.json", "a/cover.png", "cover.png/", "..png", "cover.png\x00", strings.Repeat("a", 81) + ".png"}
	for _, name := range refused {
		if _, _, ok := s.Thumbnail(name); ok {
			t.Fatal("refused cover served", name)
		}
	}
	if c.parses() != 1 {
		t.Fatal("cover requests read an unchanged projection again", c.parses())
	}

	// The current projection decides on every request.
	if _, _, ok := s.Thumbnail("cover.png"); !ok {
		t.Fatal("cover not served")
	}
	for label, change := range map[string]func(){
		"no longer named": func() { c.projection(syntheticProjection("photo.jpg")) },
		"invalid":         func() { c.projection([]byte("{}")) },
		"unsafe":          func() { c.write(filepath.Join(c.dir, projectionName), syntheticProjection("cover.png"), 0644) },
		"missing":         func() { os.Remove(filepath.Join(c.dir, projectionName)) },
	} {
		change()
		if _, _, ok := s.Thumbnail("cover.png"); ok {
			t.Fatal("a cover was served from an earlier projection:", label)
		}
		c.projection(syntheticProjection("cover.png"))
		if _, _, ok := s.Thumbnail("cover.png"); !ok {
			t.Fatal("cover not served after restoring the projection:", label)
		}
	}
	for label, directory := range map[string]string{"thumbnails": c.thumbnails, "service": filepath.Dir(c.thumbnails)} {
		c.chmod(directory, 0770)
		if _, _, ok := s.Thumbnail("cover.png"); ok {
			t.Fatal("cover served from a group writable directory:", label)
		}
		c.chmod(directory, 0755)
		if _, _, ok := s.Thumbnail("cover.png"); !ok {
			t.Fatal("cover refused from a directory without group or world write:", label)
		}
	}
}

func TestThumbnailListingIsBounded(t *testing.T) {
	c := newCatalogue(t)
	c.projection(syntheticProjection("cover.png"))
	c.cover("cover.png", syntheticPNG)
	for i := range thumbnailEntries - 1 {
		if err := os.WriteFile(filepath.Join(c.thumbnails, "n"+strings.Repeat("0", 4-len(itoa(i)))+itoa(i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	s := c.service()
	if _, _, ok := s.Thumbnail("cover.png"); !ok {
		t.Fatal("a directory at the entry limit was refused")
	}
	if err := os.WriteFile(filepath.Join(c.thumbnails, "one-more"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := s.Thumbnail("cover.png"); ok {
		t.Fatal("a directory over the entry limit was listed")
	}
}

func itoa(i int) string { data, _ := json.Marshal(i); return string(data) }

// A configured directory is never touched in fixture mode.
func TestFixtureOpensNoFile(t *testing.T) {
	c := newCatalogue(t)
	c.projection(syntheticProjection("cover.png"))
	s := trackedNew(t, Config{Fixture: "healthy", Directory: c.dir, hook: func(stage string) { t.Fatal("fixture mode inspected", stage) }})
	e := s.View()
	expect(t, e, "ok", "null", "connected")
	if bytes.Contains(e.Directory, []byte(`"plain"`)) {
		t.Fatal("fixture mode served the configured directory")
	}
	if _, _, ok := s.Thumbnail("cover.png"); ok {
		t.Fatal("fixture mode served a configured cover")
	}
}

func TestBundledTerminalStateRetainsLastGoodWithoutFurtherReads(t *testing.T) {
	c := newCatalogue(t)
	original := syntheticProjection("cover.png")
	c.projection(original)
	available := true
	failedRefresh := false
	config := c.bundledConfig()
	config.Provider = func() Provider {
		if available {
			p := Provider{Mode: "bundled", RefreshAvailable: true}
			if failedRefresh {
				p.Reason = pointer("catalogue-refresh-failed")
			}
			return p
		}
		return Provider{Mode: "bundled", Reason: pointer("catalogue-unavailable")}
	}
	s := trackedNew(t, config)
	first := s.View()
	if first.Status != "ok" || first.Connection.State != "connected" || !first.Provider.RefreshAvailable {
		t.Fatal("healthy projection", first)
	}
	// Failed publication cannot advertise a connected collector merely because
	// its previous successful projection is still fresh.
	failedRefresh = true
	if v := s.View(); v.Connection.State != "offline" || !v.Provider.RefreshAvailable || !bytes.Equal(v.Directory, original) {
		t.Fatal("failed publication hid known failure")
	}
	failedRefresh = false
	// An ordinary failed attempt remains a valid safe projection, with the
	// existing metadata and opaque extension fields unchanged.
	failed := bytes.Replace(original, []byte(`"success": true`), []byte(`"success": false`), 1)
	c.projection(failed)
	ordinary := s.View()
	if ordinary.Status != "ok" || ordinary.Connection.State != "offline" || !ordinary.Provider.RefreshAvailable || !bytes.Equal(ordinary.Directory, failed) {
		t.Fatal("failed attempt lost last good")
	}
	available = false
	c.projection([]byte("{}"))
	held := s.View()
	if held.Status != "ok" || held.Connection.State != "offline" || held.Provider.RefreshAvailable || !bytes.Equal(held.Directory, failed) {
		t.Fatal("terminal state reread or discarded last good")
	}
	if data, _, ok := s.Thumbnail("cover.png"); ok || data != nil {
		t.Fatal("terminal state read thumbnails")
	}
}
func TestWorkProviderAvailabilityDoesNotProveProjectionHealth(t *testing.T) {
	for _, cfg := range []Config{{}, {Directory: filepath.Join(t.TempDir(), "missing")}, {Fixture: "healthy", Directory: "/synthetic/ignored", Provider: func() Provider { t.Fatal("fixture consulted provider"); return Provider{} }}} {
		s := trackedNew(t, cfg)
		v := s.View()
		expected := "none"
		if cfg.Directory != "" {
			expected = "external"
		}
		if cfg.Fixture != "" {
			expected = "fixture"
		}
		if v.Provider.Mode != expected || v.Provider.RefreshAvailable {
			t.Fatal("provider availability", v.Provider)
		}
	}
}
