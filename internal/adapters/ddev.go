package adapters

import (
	"bufio"
	"bytes"
	"encoding/json"
	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
	"net/url"
	"path/filepath"
	"strings"
	"time"
)

// ParseDDEV is source-derived fixture parsing only. There is no DDEV command path.
func ParseDDEV(r collect.CommandResult, id *model.Identity, at time.Time) collect.Result {
	if r.ExitCode != 0 || r.Code != "" {
		return failed(failureCode(r), at)
	}
	if len(r.Stdout) > collect.MaxStdout {
		return failed("stdout-limit", at)
	}
	scanner := bufio.NewScanner(bytes.NewReader(r.Stdout))
	scanner.Buffer(make([]byte, 4096), collect.MaxStdout)
	var rows []json.RawMessage
	authoritative := 0
	warning := len(r.Stderr) > 0
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var envelope map[string]json.RawMessage
		if json.Unmarshal(line, &envelope) != nil || envelope == nil {
			return failed("ddev-stream-invalid", at)
		}
		var level string
		if json.Unmarshal(envelope["level"], &level) != nil {
			return failed("ddev-schema-invalid", at)
		}
		if level == "warning" || level == "warn" || level == "error" || level == "fatal" || level == "panic" {
			warning = true
		}
		if raw, ok := envelope["raw"]; ok {
			authoritative++
			if authoritative > 1 {
				return failed("ddev-ambiguous-inventory", at)
			}
			if level != "info" || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || json.Unmarshal(raw, &rows) != nil || rows == nil {
				return failed("ddev-schema-invalid", at)
			}
		}
	}
	if scanner.Err() != nil {
		return failed("ddev-stream-invalid", at)
	}
	if authoritative != 1 {
		return failed("ddev-inventory-missing", at)
	}
	out := collect.Result{Availability: model.OK, Complete: !warning, ObservedAt: at, Projects: []model.Project{}}
	seen := map[string]bool{}
	for _, raw := range rows {
		var row map[string]json.RawMessage
		if json.Unmarshal(raw, &row) != nil || row == nil {
			out.Complete = false
			continue
		}
		values := map[string]string{}
		ok := true
		for _, field := range []string{"name", "approot", "status"} {
			var v string
			if json.Unmarshal(row[field], &v) != nil || v == "" {
				ok = false
			}
			values[field] = v
		}
		if !ok || !filepath.IsAbs(values["approot"]) || seen[values["name"]] {
			out.Complete = false
			continue
		}
		seen[values["name"]] = true
		state := values["status"]
		switch state {
		case "running", "paused", "stopped":
		default:
			state = "unknown"
			out.Complete = false
		}
		urls := []string{}
		for _, field := range []string{"primary_url", "httpurl", "httpsurl"} {
			if raw, exists := row[field]; exists {
				var v string
				if json.Unmarshal(raw, &v) != nil {
					out.Complete = false
					continue
				}
				if v != "" {
					urls = append(urls, v)
				}
			}
		}
		out.Projects = append(out.Projects, model.Project{ID: id.ID("project", values["name"], values["approot"]), SourceID: "ddev", Name: values["name"], Root: values["approot"], State: state, ReportedState: values["status"], URLs: urls, Locality: "unverified", Coverage: "source-derived-fixture", ObservedAt: at})
	}
	if !out.Complete {
		out.Availability = model.Partial
		out.Diagnostics = append(out.Diagnostics, diagnostic("ddev-partial-inventory"))
	}
	return out
}

// CanonicalProjectContains accepts an injected canonicalizer. It never walks a
// directory tree and is not a claim that a project owns a router or container.
func CanonicalProjectContains(root, cwd string, canonical func(string) (string, error)) bool {
	if strings.Contains(root, "\\") || strings.Contains(cwd, "\\") || canonical == nil {
		return false
	}
	r, e1 := canonical(root)
	c, e2 := canonical(cwd)
	if e1 != nil || e2 != nil || !filepath.IsAbs(r) || !filepath.IsAbs(c) {
		return false
	}
	rel, err := filepath.Rel(r, c)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// SyntheticLocalEndpoint evaluates supplied metadata only, without Docker calls.
func SyntheticLocalEndpoint(endpoint string, socketOwned bool) bool {
	u, err := url.Parse(endpoint)
	return err == nil && u.Scheme == "unix" && u.Host == "" && u.User == nil && u.Opaque == "" && filepath.IsAbs(u.Path) && u.RawQuery == "" && u.Fragment == "" && socketOwned
}

// SyntheticDockerSelection models the precedence of docker/cli v29.7.2 without
// reading configuration: DOCKER_HOST wins over DOCKER_CONTEXT, which wins over
// the configured context.
func SyntheticDockerSelection(contextOverride, hostOverride, currentContext string) (contextName, endpoint string) {
	if hostOverride != "" {
		return "default", hostOverride
	}
	if contextOverride != "" {
		return contextOverride, ""
	}
	if currentContext == "" {
		currentContext = "default"
	}
	return currentContext, ""
}
