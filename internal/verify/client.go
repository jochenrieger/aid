package verify

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jochenrieger/aid/internal/api"
	"github.com/jochenrieger/aid/internal/model"
)

type apiClient interface {
	snapshot(context.Context) (model.Snapshot, error)
	public(context.Context, string) error
	load(context.Context) error
	close()
}
type client struct {
	base      string
	token     string
	http      *http.Client
	transport *http.Transport
}

func newClient(endpoint, tokenFile, directory string) (*client, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, failure("owned-endpoint-invalid")
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 {
		return nil, failure("owned-endpoint-invalid")
	}
	if filepath.Clean(tokenFile) != filepath.Join(directory, "auth.token") {
		return nil, failure("token-path-not-owned")
	}
	info, err := os.Lstat(tokenFile)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return nil, failure("owned-token-unsafe")
	}
	f, err := os.Open(tokenFile)
	if err != nil {
		return nil, failure("owned-token-unreadable")
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, failure("owned-token-changed")
	}
	data, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil || len(data) > 4096 {
		return nil, failure("owned-token-invalid")
	}
	token := strings.TrimSuffix(string(data), "\n")
	decoded, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(decoded) != 32 {
		return nil, failure("owned-token-invalid")
	}
	transport := &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: 2 * time.Second}).DialContext, MaxIdleConns: 8, MaxIdleConnsPerHost: 8, IdleConnTimeout: 30 * time.Second, ResponseHeaderTimeout: 2 * time.Second}
	return &client{base: endpoint, token: token, transport: transport, http: &http.Client{Transport: transport, Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return failure("redirect-rejected") }}}, nil
}
func (c *client) close() { c.transport.CloseIdleConnections() }
func (c *client) read(ctx context.Context, path string, auth bool) ([]byte, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return nil, failure("api-request-invalid")
	}
	if auth {
		r.Header.Set("Authorization", "Bearer "+c.token)
	}
	response, err := c.http.Do(r)
	if err != nil {
		return nil, failure("api-request-failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, failure("api-response-status")
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, api.MaxJSON+1))
	if err != nil || len(data) > api.MaxJSON {
		return nil, failure("api-response-limit-or-read")
	}
	return data, nil
}
func (c *client) snapshot(ctx context.Context) (model.Snapshot, error) {
	data, err := c.read(ctx, "/api/v1/snapshot", true)
	if err != nil {
		return model.Snapshot{}, err
	}
	var snapshot model.Snapshot
	if json.Unmarshal(data, &snapshot) != nil || snapshot.SchemaVersion != model.SchemaVersion || snapshot.Mode != "live" {
		return model.Snapshot{}, failure("api-snapshot-invalid")
	}
	return snapshot, nil
}
func (c *client) public(ctx context.Context, path string) error {
	data, err := c.read(ctx, path, false)
	if err != nil {
		return err
	}
	if path == "/healthz" {
		var health map[string]json.RawMessage
		var status, version string
		var revision *string
		var modified *bool
		if len(data) > 512 || json.Unmarshal(data, &health) != nil || len(health) != 4 ||
			json.Unmarshal(health["status"], &status) != nil || status != "ok" ||
			json.Unmarshal(health["version"], &version) != nil || version != model.CollectorVersion ||
			json.Unmarshal(health["revision"], &revision) != nil || json.Unmarshal(health["modified"], &modified) != nil ||
			(revision == nil && modified != nil) || (revision != nil && (len(*revision) != 12 || strings.Trim(*revision, "0123456789abcdef") != "")) {
			return failure("health-not-minimal")
		}
	}
	return nil
}
func (c *client) load(ctx context.Context) error {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/api/v1/snapshot", nil)
	if err != nil {
		return failure("api-request-invalid")
	}
	r.Header.Set("Authorization", "Bearer "+c.token)
	response, err := c.http.Do(r)
	if err != nil {
		return failure("api-request-failed")
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return failure("api-response-status")
	}
	n, err := io.Copy(io.Discard, io.LimitReader(response.Body, api.MaxJSON+1))
	if err != nil || n > api.MaxJSON {
		return failure("api-response-limit-or-read")
	}
	return nil
}
