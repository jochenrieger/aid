package covers

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type desk struct {
	projects []Project
	known    bool
	servers  []Server
	take     func(context.Context, string) ([]byte, error)
	now      time.Time
	browser  bool
}

func webp(fill byte) []byte { return append([]byte("RIFF\x00\x00\x00\x00WEBP"), fill) }

func newDesk() *desk {
	return &desk{known: true, browser: true, now: time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC),
		projects: []Project{{ID: "alpha"}, {ID: "beta"}},
		servers:  []Server{{ID: "en-a", ProjectID: "alpha", Address: "http://127.0.0.1:3000/"}},
		take:     func(context.Context, string) ([]byte, error) { return webp(1), nil }}
}

func (d *desk) open(directory string) *Service {
	return New(Config{Directory: directory, HostID: "host",
		Projects: func() ([]Project, bool) { return d.projects, d.known },
		Servers:  func(context.Context) []Server { return d.servers },
		Take:     func(ctx context.Context, address string) ([]byte, error) { return d.take(ctx, address) },
		Browser:  func() bool { return d.browser }, Now: func() time.Time { return d.now }})
}

func only(t *testing.T, s *Service, id string) ProjectView {
	t.Helper()
	for _, p := range s.View().Projects {
		if p.ID == id {
			return p
		}
	}
	return ProjectView{}
}

func text(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func photograph(t *testing.T, width, height int) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := jpeg.Encode(&out, image.NewGray(image.Rect(0, 0, width, height)), nil); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func capture(t *testing.T, s *Service) {
	t.Helper()
	if err := s.Capture(context.Background(), "en-a"); err != nil {
		t.Fatal(err)
	}
	s.jobs.Wait()
}

func stateDirectory(t *testing.T) string {
	t.Helper()
	directory, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	return directory
}

func TestCaptureKeepsPictureAcrossRestart(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("private documents persist on macOS only")
	}
	d, directory := newDesk(), stateDirectory(t)
	s := d.open(directory)
	capture(t, s)
	held := only(t, s, "alpha")
	if text(held.Source) != SourceTaken || text(held.TakenAt) != "2026-12-25T12:00:00Z" {
		t.Fatalf("view %+v", held)
	}
	s.Close()
	s = d.open(directory)
	defer s.Close()
	data, kind, ok := s.Image(text(only(t, s, "alpha").File))
	if !ok || kind != "image/webp" || !bytes.Equal(data, webp(1)) {
		t.Fatalf("image %v %v", kind, ok)
	}
	// A new picture replaces the file; a damaged one is not served.
	d.take = func(context.Context, string) ([]byte, error) { return webp(2), nil }
	capture(t, s)
	files, _ := os.ReadDir(filepath.Join(directory, "covers"))
	if len(files) != 1 {
		t.Fatalf("%d files", len(files))
	}
	name := text(only(t, s, "alpha").File)
	if err := os.WriteFile(filepath.Join(directory, "covers", name), []byte("<svg/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := s.Image(name); ok {
		t.Error("a file that is no picture was served")
	}
}

func TestPictureFollowsProjectID(t *testing.T) {
	d := newDesk()
	s := d.open("")
	defer s.Close()
	capture(t, s)
	file := text(only(t, s, "alpha").File)
	d.projects = []Project{{ID: "beta"}}
	if len(s.View().Projects) != 0 {
		t.Error("a project outside the catalogue is shown")
	}
	d.known = false
	if text(only(t, s, "alpha").File) != file {
		t.Error("the picture vanished with the catalogue")
	}
}

// Two projects can hold the same picture. It stays until neither does.
func TestSharedPictureStays(t *testing.T) {
	d := newDesk()
	s := d.open("")
	defer s.Close()
	same := photograph(t, 640, 400)
	for _, id := range []string{"alpha", "beta"} {
		if err := s.Choose(id, same); err != nil {
			t.Fatal(err)
		}
	}
	file := text(only(t, s, "beta").File)
	if err := s.Remove("alpha"); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := s.Image(file); !ok {
		t.Error("the other project lost its picture")
	}
	if err := s.Remove("beta"); err != nil || len(s.images.memory) != 0 {
		t.Errorf("%v, %d pictures left", err, len(s.images.memory))
	}
}

func TestFailureKeepsPictureAndSaysWhy(t *testing.T) {
	d := newDesk()
	s := d.open("")
	defer s.Close()
	capture(t, s)
	file := text(only(t, s, "alpha").File)
	d.take = func(context.Context, string) ([]byte, error) { return nil, ErrPageError }
	capture(t, s)
	if held := only(t, s, "alpha"); text(held.File) != file || text(held.Failure) != "page-error-status" {
		t.Errorf("view %+v", held)
	}
	// The server went away while its picture was taken.
	d.take = func(context.Context, string) ([]byte, error) { d.servers = nil; return webp(3), nil }
	capture(t, s)
	if held := only(t, s, "alpha"); text(held.File) != file || text(held.Failure) != "page-failed" {
		t.Errorf("view %+v", held)
	}
	if err := s.Remove("alpha"); err != nil || len(s.View().Projects) != 0 {
		t.Errorf("remove %v %+v", err, s.View().Projects)
	}
}

func TestRefusals(t *testing.T) {
	d := newDesk()
	s := d.open("")
	release := make(chan struct{})
	d.take = func(context.Context, string) ([]byte, error) { <-release; return webp(1), nil }
	if err := s.Capture(context.Background(), "en-x"); err != ErrNotRunning {
		t.Errorf("got %v", err)
	}
	if err := s.Capture(context.Background(), "en-a"); err != nil || s.View().Busy != "alpha" {
		t.Errorf("got %v", err)
	}
	if err := s.Capture(context.Background(), "en-a"); err != ErrBusy {
		t.Errorf("got %v", err)
	}
	// What the user chose while the picture was taken wins.
	if err := s.Never("alpha", true); err != nil {
		t.Fatal(err)
	}
	close(release)
	s.jobs.Wait()
	if held := only(t, s, "alpha"); held.File != nil || !held.Never {
		t.Errorf("view %+v", held)
	}
	if err := s.Capture(context.Background(), "en-a"); err != ErrNever {
		t.Errorf("got %v", err)
	}
	d.servers[0].ProjectID, d.servers[0].Address = "beta", "https://example.com/"
	if err := s.Capture(context.Background(), "en-a"); err != ErrNotLocal {
		t.Errorf("got %v", err)
	}
	if err := s.Choose("gamma", photograph(t, 1280, 800)); err != ErrUnknownProject {
		t.Errorf("got %v", err)
	}
	for _, data := range [][]byte{nil, webp(1), []byte("\xff\xd8\xffrest"), photograph(t, 4000, 10)} {
		if err := s.Choose("beta", data); err != ErrInvalid {
			t.Errorf("got %v", err)
		}
	}
	if err := s.Choose("alpha", photograph(t, 1280, 800)); err != nil || only(t, s, "alpha").Never {
		t.Errorf("a chosen picture did not end never: %v", err)
	}
	s.Close()
	if err := s.Remove("alpha"); err != ErrUnavailable {
		t.Errorf("got %v", err)
	}
}

func TestCloseEndsCapture(t *testing.T) {
	d := newDesk()
	d.take = func(ctx context.Context, _ string) ([]byte, error) { <-ctx.Done(); return nil, ctx.Err() }
	s := d.open("")
	if err := s.Capture(context.Background(), "en-a"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if len(s.View().Projects) != 0 {
		t.Error("an ended capture was recorded as a failure")
	}
}

func TestAutomatic(t *testing.T) {
	d, taken := newDesk(), 0
	d.take = func(context.Context, string) ([]byte, error) { taken++; return nil, ErrBlank }
	s := d.open("")
	defer s.Close()
	look := func(want int, why string) {
		t.Helper()
		s.look(context.Background())
		s.jobs.Wait()
		if taken != want {
			t.Fatalf("%s: %d captures, want %d", why, taken, want)
		}
	}
	look(0, "off")
	look(0, "off")
	if err := s.Automatic(true); err != nil {
		t.Fatal(err)
	}
	look(0, "first look")
	look(1, "second look")
	look(1, "just failed")
	d.servers = []Server{{ID: "en-a", ProjectID: "alpha", Address: "http://127.0.0.1:3001/"}}
	look(1, "new address, first look")
	look(2, "new address")
	// Two failing servers of one project both rest.
	d.servers = append(d.servers, Server{ID: "en-b", ProjectID: "alpha", Address: "http://127.0.0.1:3002/"})
	look(2, "second server, first look")
	look(3, "second server")
	look(3, "both rest")
	look(3, "both rest")
	d.servers = d.servers[:1]
	d.now = d.now.Add(25 * time.Hour)
	d.projects[0].Covered = true
	look(3, "covered by the catalogue")
	d.projects[0].Covered = false
	d.take = func(context.Context, string) ([]byte, error) { taken++; return webp(1), nil }
	look(4, "a day later")
	look(4, "has a picture")
	if err := s.Never("alpha", true); err != nil {
		t.Fatal(err)
	}
	look(4, "never")
	if err := s.Never("alpha", false); err != nil {
		t.Fatal(err)
	}
	// Switched off while its picture is taken: nothing is kept.
	d.take = func(context.Context, string) ([]byte, error) { taken++; return webp(1), s.Automatic(false) }
	look(5, "allowed again")
	if len(s.View().Projects) != 0 {
		t.Error("a picture was kept after automatic capture was switched off")
	}
	d.take = func(context.Context, string) ([]byte, error) { taken++; return webp(1), nil }
	d.servers[0].Address = "https://example.com/"
	if err := s.Automatic(true); err != nil {
		t.Fatal(err)
	}
	look(5, "not local, first look")
	look(5, "not local")
}

func TestUnusableIndexStays(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("private documents persist on macOS only")
	}
	for name, body := range map[string]string{
		"malformed":     `{"version":1}`,
		"newer-version": `{"version":2,"anything":true}`,
		"foreign-host":  `{"version":1,"hostId":"other","revision":1,"automatic":false,"projects":[]}`,
		"empty entry":   `{"version":1,"hostId":"host","revision":1,"automatic":false,"projects":[{"id":"a","file":"","source":"","takenAt":"","never":false}]}`,
		"other file":    `{"version":1,"hostId":"host","revision":1,"automatic":false,"projects":[{"id":"a","file":"../x.jpg","source":"taken","takenAt":"2026-12-25T12:00:00Z","never":false}]}`,
	} {
		directory := stateDirectory(t)
		path := filepath.Join(directory, "work-covers.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		s := newDesk().open(directory)
		if view := s.View(); view.Available || view.Reason == nil {
			t.Errorf("%s: view %+v", name, view)
		}
		if err := s.Automatic(true); err != ErrUnavailable {
			t.Errorf("%s: got %v", name, err)
		}
		s.Close()
		if held, _ := os.ReadFile(path); string(held) != body {
			t.Errorf("%s: the file changed", name)
		}
	}
}

func TestImagesTakePicturesOnly(t *testing.T) {
	if _, err := (&images{state: stateDirectory(t)}).put([]byte(strings.Repeat("x", 20))); err == nil {
		t.Error("something that is no picture was stored")
	}
}
