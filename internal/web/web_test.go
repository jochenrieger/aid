package web_test

import (
	"io/fs"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/jochenrieger/aid/internal/api"
	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/web"
)

type syntheticStore struct{}

func (syntheticStore) Snapshot() model.Snapshot {
	return model.Snapshot{SchemaVersion: "1", Host: model.Host{ID: "private-synthetic-host"}}
}

func TestEmbeddedShellAndModulesRemainPublicAndCompatibleWithCSP(t *testing.T) {
	assets := web.Assets()
	handler, err := api.New(api.Config{Store: syntheticStore{}, Token: "synthetic-test-token", Authority: "127.0.0.1:8123", Assets: assets})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"index.html", "dashboard.css", "dashboard.js", "dom-helpers.js",
		"services-view.js", "evidence-view.js", "names-manager-view.js",
		"palette-view.js", "history-section-view.js", "model.js",
		"overview-model.js", "hiding-view.js", "history-model.js",
		"history-view.js", "folds.js", "palette-model.js", "trend-model.js",
		"trace-plot-model.js", "names-model.js", "names-view.js",
		"artifacts-model.js", "artifacts-view.js", "artifacts-preview-view.js", "artifacts-triage.js", "artifacts-harness-view.js", "artifacts-purge-dialog.js", "artifacts.css",
		"client.js", "icon.svg",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := fs.ReadFile(assets, name); err != nil {
				t.Fatal(err)
			}
			url := "http://127.0.0.1:8123/" + name
			if name == "index.html" {
				url = "http://127.0.0.1:8123/"
			}
			request := httptest.NewRequest("GET", url, nil)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != 200 {
				t.Fatalf("asset status: %d", response.Code)
			}
			if strings.Contains(response.Body.String(), "private-synthetic-host") || strings.Contains(response.Body.String(), "synthetic-test-token") {
				t.Fatal("private snapshot or credential in public assets")
			}
			if response.Header().Get("Cache-Control") != "no-store" || !strings.Contains(response.Header().Get("Content-Security-Policy"), "form-action 'none'") {
				t.Fatal("asset security headers missing")
			}
			if strings.HasSuffix(name, ".js") && !strings.Contains(response.Header().Get("Content-Type"), "javascript") {
				t.Fatal("module script MIME type unsupported")
			}
		})
	}
	html, err := fs.ReadFile(assets, "index.html")
	if err != nil {
		t.Fatal(err)
	}
	if regexp.MustCompile(`(?i)\son[a-z]+\s*=|<style\b|\sstyle\s*=|<form\b`).Match(html) {
		t.Fatal("inline behavior, styles or a token-submitting form in public shell")
	}
	if !strings.Contains(string(html), `type="password"`) || !strings.Contains(string(html), `aria-live="polite"`) || !strings.Contains(string(html), `type="module" src="/dashboard.js"`) {
		t.Fatal("login or external module entry missing")
	}
	for _, retired := range []string{"prototype.html", "prototype.css", "prototype.js", "prototype-model.js"} {
		if _, err := fs.ReadFile(assets, retired); err == nil {
			t.Fatalf("retired prototype asset %s is still embedded", retired)
		}
		req := httptest.NewRequest("GET", "http://127.0.0.1:8123/"+retired, nil)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != 404 {
			t.Fatalf("retired prototype asset %s returned %d, want 404", retired, res.Code)
		}
	}
	request := httptest.NewRequest("GET", "http://127.0.0.1:8123/api/v1/snapshot", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != 401 || strings.Contains(response.Body.String(), "private-synthetic-host") {
		t.Fatal("public asset access bypassed private API authentication")
	}
}
