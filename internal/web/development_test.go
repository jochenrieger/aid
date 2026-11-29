package web_test

import (
	"io/fs"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jochenrieger/aid/internal/api"
	"github.com/jochenrieger/aid/internal/web"
)

func TestDevelopmentOverlayIsExplicitAndKeepsHTTPBoundary(t *testing.T) {
	const revision = "0123456789abcdef0123456789abcdef"
	for _, bad := range []string{"", "secret", strings.Repeat("a", 33), "<script>"} {
		if _, err := web.DevelopmentAssets(bad); err == nil {
			t.Fatal("accepted invalid reload identity")
		}
	}
	assets, err := web.DevelopmentAssets(revision)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := fs.ReadFile(web.Assets(), "index.html")
	if err != nil {
		t.Fatal(err)
	}
	dev, err := fs.ReadFile(assets, "index.html")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain), "/__dev/") || !strings.Contains(string(dev), `src="/__dev/reload.js"`) {
		t.Fatal("reload injection not restricted to development")
	}
	if _, err := fs.ReadFile(assets, "prototype.html"); err == nil {
		t.Fatal("retired prototype exposed in development assets")
	}
	for _, name := range []string{"__dev/revision.json", "__dev/reload.js"} {
		if _, err := fs.ReadFile(web.Assets(), name); err == nil {
			t.Fatal("normal assets expose development route")
		}
	}
	handler, err := api.New(api.Config{Store: syntheticStore{}, Token: "synthetic-test-token", Authority: "127.0.0.1:3141", Assets: assets})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, host, origin, path string
		code                       int
	}{
		{"GET", "127.0.0.1:3141", "", "/__dev/revision.json", 200},
		{"GET", "127.0.0.1:3141", "", "/__dev/reload.js", 200},
		{"POST", "127.0.0.1:3141", "", "/__dev/revision.json", 405},
		{"GET", "evil.example", "", "/__dev/revision.json", 403},
		{"GET", "127.0.0.1:3141", "http://evil.example", "/__dev/revision.json", 403},
		{"GET", "127.0.0.1:3141", "", "/api/v1/snapshot", 401},
		{"GET", "127.0.0.1:3141", "", "/go.mod", 404},
	} {
		req := httptest.NewRequest(tc.method, "http://"+tc.host+tc.path, nil)
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != tc.code {
			t.Fatalf("%s: got %d, want %d", tc.path, res.Code, tc.code)
		}
		if res.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("reload response cached")
		}
		if tc.code == 200 && !strings.Contains(res.Body.String(), revision) {
			t.Fatal("missing build nonce")
		}
		if tc.path == "/__dev/reload.js" && !strings.Contains(res.Header().Get("Content-Type"), "javascript") {
			t.Fatal("invalid script MIME")
		}
		if strings.Contains(res.Body.String(), "synthetic-test-token") || strings.Contains(res.Body.String(), "private-synthetic-host") {
			t.Fatal("private data exposed")
		}
	}
}
