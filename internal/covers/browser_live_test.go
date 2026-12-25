package covers

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const painted = `<body style="margin:0;background:linear-gradient(90deg,#c33,#3c3,#33c);height:800px"><h1>Synthetic page</h1>`

// The browser test runs an installed browser against synthetic pages of its
// own loopback server. It is opt-in: AID_TEST_COVERS_BROWSER=1 takes the first
// installed browser, an absolute path takes that one.
func TestInstalledBrowser(t *testing.T) {
	path := os.Getenv("AID_TEST_COVERS_BROWSER")
	if path == "" {
		t.Skip("set AID_TEST_COVERS_BROWSER to run an installed browser")
	}
	if path == "1" {
		home, _ := os.UserHomeDir()
		path = FindBrowser(home)
	}
	if path == "" {
		t.Fatal("no installed browser")
	}
	var mu sync.Mutex
	outside := map[string]string{}
	mux := http.NewServeMux()
	page := func(route, body string) {
		mux.HandleFunc(route, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "<!doctype html>", body) })
	}
	page("/plain", painted)
	page("/cookie", painted+`<div style="position:fixed;inset:0;background:#000"></div><div role=dialog style="position:fixed;inset:0;background:#fff">We use cookies <button>Accept</button></div><script>document.querySelector('button').onclick=()=>fetch('/report?name=pressed&value=yes')</script>`)
	page("/signin", painted+`<input type=password>`)
	page("/blank", `<body>`)
	page("/late", `<body><script>setTimeout(()=>{document.body.style.cssText='background:linear-gradient(90deg,#c33,#3c3,#33c);height:800px'},2500)</script>`)
	page("/alert", painted+`<script>alert('blocked')</script>`)
	page("/leaves", painted+`<script>location='http://other.localhost:'+location.port+'/plain'</script>`)
	page("/reach", painted+`<script>
const t=(name,url)=>fetch(url,{mode:'no-cors'}).then(()=>'reached',()=>'blocked').then(v=>fetch('/report?name='+name+'&value='+v));
t('name','https://example.com/');t('address','https://1.1.1.1/');t('lan','http://192.168.0.1/');t('local','http://localhost:'+location.port+'/plain');t('ddev','http://x.ddev.site:'+location.port+'/plain')</script>`)
	mux.HandleFunc("/gone", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404); fmt.Fprint(w, painted) })
	mux.HandleFunc("/hangs", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "<!doctype html>", painted, `<img src=/slow><img src=/slow?2><img src=/slow?3>`)
	})
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	mux.HandleFunc("/download", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Disposition", "attachment; filename=x.bin")
		fmt.Fprint(w, "data")
	})
	mux.HandleFunc("/report", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		outside[r.URL.Query().Get("name")] = r.URL.Query().Get("value")
		mu.Unlock()
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	_, port, _ := net.SplitHostPort(server.Listener.Addr().String())
	// Four browsers at a time: the group returns when every page is done.
	t.Run("pages", func(t *testing.T) {
		slots := make(chan struct{}, 4)
		for _, test := range []struct {
			name, address string
			want          error
		}{
			{"plain", server.URL + "/plain", nil},
			{"localhost", "http://localhost:" + port + "/plain", nil},
			{"ddev", "http://demo.ddev.site:" + port + "/plain", nil},
			{"cookie", server.URL + "/cookie", nil},
			{"hangs", server.URL + "/hangs", nil},
			{"late", server.URL + "/late", nil},
			{"alert", server.URL + "/alert", nil},
			{"reach", server.URL + "/reach", nil},
			{"signin", server.URL + "/signin", ErrSignIn},
			{"blank", server.URL + "/blank", ErrBlank},
			{"gone", server.URL + "/gone", ErrPageError},
			{"leaves", server.URL + "/leaves", ErrRedirected},
			{"download", server.URL + "/download", ErrPageFailed},
			{"refused", "http://127.0.0.1:1/", ErrPageFailed},
			{"outside", "https://example.com/", ErrNotLocal},
		} {
			t.Run(test.name, func(t *testing.T) {
				t.Parallel()
				slots <- struct{}{}
				defer func() { <-slots }()
				profile := filepath.Join(t.TempDir(), "profile")
				start := time.Now()
				data, err := (Browser{Path: path, Profile: profile}).Capture(context.Background(), test.address)
				t.Logf("%-9s %5d ms %4d KB %v", test.name, time.Since(start).Milliseconds(), len(data)/1024, err)
				if !errors.Is(err, test.want) || (err == nil) != (len(data) > 0) {
					t.Errorf("%s: got %v, want %v", test.name, err, test.want)
				}
				if _, err := os.Lstat(profile); !os.IsNotExist(err) {
					t.Errorf("%s: the profile was left behind", test.name)
				}
				if left, _ := exec.Command("/usr/bin/pgrep", "-f", "--", profile).Output(); len(strings.TrimSpace(string(left))) > 0 {
					t.Errorf("%s: a browser process was left behind", test.name)
				}
			})
		}
	})
	reached := func() map[string]string {
		mu.Lock()
		defer mu.Unlock()
		seen := outside
		outside = map[string]string{}
		return seen
	}
	seen := reached()
	want := map[string]string{"name": "blocked", "address": "blocked", "lan": "blocked", "local": "reached", "ddev": "reached"}
	for name, value := range want {
		if seen[name] != value {
			t.Errorf("a page's request to %s was %q, want %q", name, seen[name], value)
		}
	}
	if seen["pressed"] != "" {
		t.Error("the consent dialog was answered")
	}
	// Each network rule holds alone.
	for _, rule := range []string{"--host-resolver-rules", "--proxy-server"} {
		_, err := (Browser{Path: path, Profile: filepath.Join(t.TempDir(), "profile"), without: rule}).Capture(context.Background(), server.URL+"/reach")
		if seen := reached(); err != nil || seen["name"] != "blocked" || seen["address"] != "blocked" || seen["lan"] != "blocked" || seen["local"] != "reached" {
			t.Errorf("without %s: %v %v", rule, seen, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(1500*time.Millisecond, cancel)
	profile := filepath.Join(t.TempDir(), "profile")
	if _, err := (Browser{Path: path, Profile: profile}).Capture(ctx, server.URL+"/hangs"); err == nil {
		t.Error("a cancelled capture returned a picture")
	}
	if _, err := os.Lstat(profile); !os.IsNotExist(err) {
		t.Error("a cancelled capture left its profile")
	}
	if left, _ := exec.Command("/usr/bin/pgrep", "-f", "--", profile).Output(); len(strings.TrimSpace(string(left))) > 0 {
		t.Error("a cancelled capture left a browser process")
	}
}
