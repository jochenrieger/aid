package verify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jochenrieger/aid/internal/model"
)

type buildHealthTransport func(*http.Request) (*http.Response, error)

func (transport buildHealthTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return transport(request)
}

func TestPublicBuildHealthContract(t *testing.T) {
	for _, test := range []struct {
		name    string
		body    map[string]any
		valid   bool
		padding string
	}{
		{"unknown", map[string]any{"status": "ok", "version": model.CollectorVersion, "revision": nil, "modified": nil}, true, ""},
		{"clean", map[string]any{"status": "ok", "version": model.CollectorVersion, "revision": "0123456789ab", "modified": false}, true, ""},
		{"modified", map[string]any{"status": "ok", "version": model.CollectorVersion, "revision": "0123456789ab", "modified": true}, true, ""},
		{"unknown modification", map[string]any{"status": "ok", "version": model.CollectorVersion, "revision": "0123456789ab", "modified": nil}, true, ""},
		{"legacy fields", map[string]any{"status": "ok", "version": model.CollectorVersion}, false, ""},
		{"extra metadata", map[string]any{"status": "ok", "version": model.CollectorVersion, "revision": nil, "modified": nil, "branch": "private"}, false, ""},
		{"wrong version", map[string]any{"status": "ok", "version": "9.9.9", "revision": nil, "modified": nil}, false, ""},
		{"path revision", map[string]any{"status": "ok", "version": model.CollectorVersion, "revision": "/fixture/private", "modified": true}, false, ""},
		{"uppercase revision", map[string]any{"status": "ok", "version": model.CollectorVersion, "revision": "ABCDEF012345", "modified": false}, false, ""},
		{"long revision", map[string]any{"status": "ok", "version": model.CollectorVersion, "revision": strings.Repeat("a", 40), "modified": false}, false, ""},
		{"unconfirmed clean", map[string]any{"status": "ok", "version": model.CollectorVersion, "revision": nil, "modified": false}, false, ""},
		{"coerced modification", map[string]any{"status": "ok", "version": model.CollectorVersion, "revision": "0123456789ab", "modified": "false"}, false, ""},
		{"oversized", map[string]any{"status": "ok", "version": model.CollectorVersion, "revision": nil, "modified": nil}, false, strings.Repeat(" ", 513)},
	} {
		t.Run(test.name, func(t *testing.T) {
			body, err := json.Marshal(test.body)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			c := &client{base: "http://127.0.0.1:8123", token: "must-not-send", http: &http.Client{Transport: buildHealthTransport(func(request *http.Request) (*http.Response, error) {
				calls++
				if request.URL.String() != "http://127.0.0.1:8123/healthz" || request.Method != "GET" || request.Header.Get("Authorization") != "" {
					t.Fatal("public health request exceeded its boundary")
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(body) + test.padding))}, nil
			})}}
			if err := c.public(context.Background(), "/healthz"); (err == nil) != test.valid || calls != 1 {
				t.Fatal("incorrect health validation", err)
			}
		})
	}
}
