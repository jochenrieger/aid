package covers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLocalAddress(t *testing.T) {
	for address, want := range map[string]bool{
		"http://127.0.0.1:3145": true, "http://localhost:3210/": true, "http://[::1]:5173/": true, "https://demo.ddev.site/": true, "http://app.localhost:80/": true,
		"https://example.com/": false, "http://192.168.0.1/": false, "http://ddev.site.example.com/": false, "http://xddev.site/": false, "http://127.0.0.1.example.com/": false,
		"file:///etc/passwd": false, "http://user:pw@localhost/": false, "http://0.0.0.0/": false, "": false, "localhost:3000": false,
	} {
		if got := LocalAddress(address); got != want {
			t.Errorf("%q: got %v, want %v", address, got, want)
		}
	}
}

func TestAccepted(t *testing.T) {
	for _, test := range []struct {
		asked, place string
		status       int
		want         error
	}{
		{"http://127.0.0.1:3000", "http://127.0.0.1:3000/", 200, nil},
		{"http://localhost:3000/", "http://127.0.0.1:3000/en/", 200, nil},
		{"http://demo.ddev.site/", "https://demo.ddev.site/", 200, nil},
		{"http://127.0.0.1:3000/", "http://127.0.0.1:3000/", 0, nil},
		{"http://127.0.0.1:3000/", "http://127.0.0.1:4000/", 200, ErrRedirected},
		{"http://demo.ddev.site/", "http://other.ddev.site/", 200, ErrRedirected},
		{"http://127.0.0.1:3000/", "http://127.0.0.1:3000/", 500, ErrPageError},
		{"http://127.0.0.1:3000/", "chrome-error://chromewebdata/", 0, ErrPageFailed},
		{"http://127.0.0.1:3000/", "", 200, ErrPageFailed},
	} {
		if got := accepted(test.asked, test.place, test.status); got != test.want {
			t.Errorf("%+v: got %v", test, got)
		}
	}
}

func TestBrowserArgumentsAndEnvironment(t *testing.T) {
	arguments := browserArguments("/private/profile")
	for _, wanted := range []string{"--headless", "--remote-debugging-pipe", "--user-data-dir=/private/profile", "--proxy-server=http://127.0.0.1:9"} {
		if !slices.Contains(arguments, wanted) {
			t.Errorf("missing %s", wanted)
		}
	}
	for _, argument := range arguments {
		if strings.HasPrefix(argument, "--no-sandbox") || strings.HasPrefix(argument, "--remote-debugging-port") || strings.HasPrefix(argument, "--ignore-certificate") {
			t.Errorf("unexpected %s", argument)
		}
	}
	environment := browserEnvironment(func(name string) string { return map[string]string{"HOME": "/h", "SECRET": "x"}[name] })
	if !slices.Contains(environment, "HOME=/h") || slices.ContainsFunc(environment, func(v string) bool { return strings.Contains(v, "SECRET") }) {
		t.Errorf("environment %v", environment)
	}
}

func TestBlank(t *testing.T) {
	encode := func(at func(x, y int) color.Color) []byte {
		picture := image.NewRGBA(image.Rect(0, 0, 64, 40))
		for y := range 40 {
			for x := range 64 {
				picture.Set(x, y, at(x, y))
			}
		}
		var out bytes.Buffer
		png.Encode(&out, picture)
		return out.Bytes()
	}
	if !blank(encode(func(int, int) color.Color { return color.White })) || !blank([]byte("no picture")) {
		t.Error("an empty page counts as painted")
	}
	if blank(encode(func(x, _ int) color.Color { return color.RGBA{uint8(x * 4), 0, 0, 255} })) {
		t.Error("a painted page counts as empty")
	}
}

func TestCaptureRefusesBeforeStarting(t *testing.T) {
	if _, err := (Browser{Path: "/nowhere", Profile: "/nowhere"}).Capture(context.Background(), "https://example.com"); err != ErrNotLocal {
		t.Errorf("got %v", err)
	}
	if _, err := (Browser{}).Capture(context.Background(), "http://127.0.0.1:1"); err != ErrNoBrowser {
		t.Errorf("got %v", err)
	}
}

func TestDevtools(t *testing.T) {
	commands, out := io.Pipe()
	in, answers := io.Pipe()
	client := newDevtools(in, out)
	go func() {
		buffer := make([]byte, 4096)
		for {
			n, err := commands.Read(buffer)
			if err != nil {
				return
			}
			var command struct {
				ID     int
				Method string
			}
			json.Unmarshal(bytes.TrimRight(buffer[:n], "\x00"), &command)
			switch command.Method {
			case "Good":
				io.WriteString(answers, "not json\x00{\"method\":\"Event\",\"sessionId\":\"s\"}\x00")
				data, _ := json.Marshal(map[string]any{"id": command.ID, "result": map[string]any{"value": 7}})
				answers.Write(append(data, 0))
			case "Bad":
				data, _ := json.Marshal(map[string]any{"id": command.ID, "error": map[string]any{"message": "private words"}})
				answers.Write(append(data, 0))
			case "End":
				answers.Close()
			}
		}
	}()
	var answer struct{ Value int }
	if err := client.call(context.Background(), "", "Good", nil, &answer); err != nil || answer.Value != 7 {
		t.Fatalf("got %v %v", answer, err)
	}
	if event := <-client.events; event.Method != "Event" || event.Session != "s" {
		t.Errorf("event %+v", event)
	}
	if err := client.call(context.Background(), "", "Bad", nil, nil); err == nil || strings.Contains(err.Error(), "private") {
		t.Errorf("got %v", err)
	}
	short, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := client.call(short, "", "Silent", nil, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v", err)
	}
	if err := client.call(context.Background(), "", "End", nil, nil); err != errBrowserGone {
		t.Errorf("got %v", err)
	}
	<-client.done
	if err := client.call(context.Background(), "", "Good", nil, nil); err != errBrowserGone {
		t.Errorf("got %v", err)
	}
}
