package adapters

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ParseServe only parses supplied bytes. Configuration is not reachability.
func ParseServe(r collect.CommandResult, id *model.Identity, at time.Time) collect.Result {
	if r.ExitCode != 0 || r.Code != "" {
		return failed(failureCode(r), at)
	}
	if len(r.Stdout) > collect.MaxStdout {
		return failed("stdout-limit", at)
	}
	out := collect.Result{Availability: model.OK, Complete: true, ObservedAt: at, Exposures: []model.Exposure{}}
	trimmed := bytes.TrimSpace(r.Stdout)
	if bytes.Equal(trimmed, []byte("null")) {
		return serveWarnings(out, r.Stderr)
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &root); err != nil || root == nil {
		return failed("serve-schema-invalid", at)
	}
	p := serveParser{id: id, at: at, out: &out}
	if !p.scope(root, "node", "node", 0, false) {
		return failed("serve-schema-invalid", at)
	}
	if !out.Complete {
		out.Availability = model.Partial
		out.Diagnostics = append(out.Diagnostics, diagnostic("serve-unsupported-configuration"))
	}
	return serveWarnings(out, r.Stderr)
}
func serveWarnings(out collect.Result, stderr []byte) collect.Result {
	if len(stderr) > 0 {
		code := "command-stderr"
		lower := strings.ToLower(string(stderr))
		if strings.Contains(lower, "client version") && strings.Contains(lower, "tailscaled") || strings.Contains(lower, "version mismatch") {
			code = "client-daemon-version-mismatch"
		}
		out.Diagnostics = append(out.Diagnostics, diagnostic(code))
	}
	return out
}

type serveParser struct {
	id  *model.Identity
	at  time.Time
	out *collect.Result
}

func keys[V any](m map[string]V) []string {
	k := make([]string, 0, len(m))
	for key := range m {
		k = append(k, key)
	}
	sort.Strings(k)
	return k
}
func nonempty(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null" && s != "{}" && s != "[]" && s != "false" && s != "0" && s != `""`
}
func (p *serveParser) add(scope, scopeID, host string, port int, mount, mode, kind, target string, funnel *bool, supported bool, reason string) {
	if len(p.out.Exposures) >= 10000 {
		p.out.Complete = false
		return
	}
	e := model.Exposure{ID: p.id.ID("exposure", scope, scopeID, host, strconv.Itoa(port), mount, kind, target, reason), SourceID: "tailscale", Scope: scope, ScopeID: scopeID, Host: host, Port: port, Mount: mount, ListenerMode: mode, TargetType: kind, Target: target, Funnel: funnel, Supported: supported, ObservedAt: p.at}
	if !supported {
		e.Reason = model.Pointer(reason)
		p.out.Complete = false
	}
	p.out.Exposures = append(p.out.Exposures, e)
}
func (p *serveParser) scope(root map[string]json.RawMessage, scope, scopeID string, depth int, service bool) bool {
	if depth > 8 {
		p.add(scope, scopeID, "", 0, "", "unknown", "unknown", "", nil, false, "nesting-limit")
		return true
	}
	tcp := map[string]json.RawMessage{}
	web := map[string]json.RawMessage{}
	funnel := map[string]bool{}
	for _, item := range []struct {
		name   string
		target any
	}{{"TCP", &tcp}, {"Web", &web}} {
		if raw, ok := root[item.name]; ok && json.Unmarshal(raw, item.target) != nil {
			return false
		}
	}
	if raw, ok := root["AllowFunnel"]; ok {
		if service && nonempty(raw) {
			p.add(scope, scopeID, "", 0, "", "unknown", "unknown", "", nil, false, "service-funnel-unsupported")
		} else if json.Unmarshal(raw, &funnel) != nil {
			return false
		}
	}
	modes := map[int]string{}
	tcpHandled := map[int]bool{}
	funnelHandled := map[string]bool{}
	for _, key := range keys(tcp) {
		port, ok := servePort(key)
		if !ok {
			return false
		}
		var h map[string]json.RawMessage
		if json.Unmarshal(tcp[key], &h) != nil || h == nil {
			return false
		}
		http, https := false, false
		tcpForward := ""
		hasTCPForward := false
		terminateTLS := ""
		proxyProtocol := 0
		bad := false
		for _, k := range keys(h) {
			switch k {
			case "HTTP":
				if json.Unmarshal(h[k], &http) != nil {
					return false
				}
			case "HTTPS":
				if json.Unmarshal(h[k], &https) != nil {
					return false
				}
			case "TCPForward":
				if nonempty(h[k]) {
					if json.Unmarshal(h[k], &tcpForward) != nil || tcpForward == "" {
						bad = true
					} else {
						hasTCPForward = true
					}
				}
			case "TerminateTLS":
				if nonempty(h[k]) {
					if json.Unmarshal(h[k], &terminateTLS) != nil || terminateTLS == "" {
						bad = true
					}
				}
			case "ProxyProtocol":
				if nonempty(h[k]) {
					var ver int
					if json.Unmarshal(h[k], &ver) != nil || (ver != 1 && ver != 2) {
						bad = true
					} else {
						proxyProtocol = ver
					}
				}
			default:
				if nonempty(h[k]) {
					bad = true
				}
			}
		}
		if http != https && !hasTCPForward && terminateTLS == "" && proxyProtocol == 0 && !bad {
			if http {
				modes[port] = "http"
			} else {
				modes[port] = "https"
			}
		} else if hasTCPForward && !http && !https && !bad {
			mode := "tcp"
			if terminateTLS != "" {
				mode = "tls-terminated-tcp"
			}
			target := tcpForward
			if proxyProtocol > 0 {
				target = fmt.Sprintf("%s (PROXY v%d)", tcpForward, proxyProtocol)
			}
			host := terminateTLS
			var flag *bool
			if !service {
				var matches []string
				for _, fk := range keys(funnel) {
					if _, inWeb := web[fk]; inWeb {
						continue
					}
					fHost, fPortText, err := net.SplitHostPort(fk)
					fPort, fOK := servePort(fPortText)
					if err != nil || !fOK || fPort != port {
						continue
					}
					if terminateTLS != "" && fHost != terminateTLS {
						continue
					}
					matches = append(matches, fk)
				}
				if len(matches) == 1 {
					fk := matches[0]
					fHost, _, _ := net.SplitHostPort(fk)
					if host == "" {
						host = fHost
					}
					v := funnel[fk]
					flag = &v
					funnelHandled[fk] = true
				} else if len(matches) == 0 {
					v := false
					flag = &v
				}
			}
			p.add(scope, scopeID, host, port, "", mode, "tcp-forward", target, flag, true, "")
			tcpHandled[port] = true
		} else {
			kind, target := "tcp", ""
			if hasTCPForward {
				kind, target = "tcp-forward", tcpForward
			}
			p.add(scope, scopeID, "", port, "", "tcp", kind, target, nil, false, "unsupported-tcp-handler")
			tcpHandled[port] = true
		}
	}
	for _, key := range keys(web) {
		host, portText, err := net.SplitHostPort(key)
		if err != nil || host == "" {
			return false
		}
		port, ok := servePort(portText)
		if !ok {
			return false
		}
		var server map[string]json.RawMessage
		if json.Unmarshal(web[key], &server) != nil || server == nil {
			return false
		}
		var handlers map[string]json.RawMessage
		if raw, ok := server["Handlers"]; !ok || json.Unmarshal(raw, &handlers) != nil || handlers == nil {
			return false
		}
		var flag *bool
		if !service {
			value := funnel[key]
			flag = &value
		}
		mode := modes[port]
		tcpHandled[port] = true
		if len(handlers) == 0 {
			p.add(scope, scopeID, host, port, "", mode, "unknown", "", flag, false, "web-handler-unobserved")
		}
		for _, mount := range keys(handlers) {
			var handler map[string]json.RawMessage
			if json.Unmarshal(handlers[mount], &handler) != nil || handler == nil {
				return false
			}
			kind, target := "unknown", ""
			supported := mode != ""
			reason := "unsupported-handler"
			count := 0
			for _, k := range keys(handler) {
				if !nonempty(handler[k]) {
					continue
				}
				count++
				switch k {
				case "Proxy":
					kind = "http-proxy"
					if json.Unmarshal(handler[k], &target) != nil || target == "" {
						return false
					}
				case "Path", "Text", "Redirect":
					kind = strings.ToLower(k)
					if json.Unmarshal(handler[k], &target) != nil {
						return false
					}
				default:
					supported = false
				}
			}
			if count != 1 || (kind != "http-proxy" && kind != "path" && kind != "text" && kind != "redirect") {
				supported = false
			}
			if mode == "" {
				reason = "web-listener-mode-unobserved"
			}
			p.add(scope, scopeID, host, port, mount, mode, kind, target, flag, supported, reason)
		}
		for _, k := range keys(server) {
			if k != "Handlers" && nonempty(server[k]) {
				p.add(scope, scopeID, host, port, "", mode, "unknown", k, flag, false, "unknown-web-field")
			}
		}
	}
	ports := make([]int, 0, len(modes))
	for port := range modes {
		ports = append(ports, port)
	}
	sort.Ints(ports)
	for _, port := range ports {
		mode := modes[port]
		if !tcpHandled[port] {
			p.add(scope, scopeID, "", port, "", mode, "unknown", "", nil, false, "web-handler-unobserved")
		}
	}
	for _, key := range keys(funnel) {
		if _, present := web[key]; !present && !funnelHandled[key] {
			host, text, err := net.SplitHostPort(key)
			port, ok := servePort(text)
			if err != nil || !ok {
				return false
			}
			flag := funnel[key]
			p.add(scope, scopeID, host, port, "", "unknown", "unknown", "", &flag, false, "funnel-route-unobserved")
		}
	}
	for _, k := range keys(root) {
		switch k {
		case "TCP", "Web", "AllowFunnel":
			continue
		case "Foreground", "Services":
			var nested map[string]json.RawMessage
			if json.Unmarshal(root[k], &nested) != nil {
				return false
			}
			for _, name := range keys(nested) {
				var child map[string]json.RawMessage
				if json.Unmarshal(nested[name], &child) != nil || child == nil {
					return false
				}
				childScope := "foreground"
				if k == "Services" {
					childScope = "service"
				}
				if !p.scope(child, childScope, fmt.Sprint(scopeID, "/", k, "/", name), depth+1, k == "Services") {
					return false
				}
			}
		default:
			if nonempty(root[k]) {
				p.add(scope, scopeID, "", 0, "", "unknown", "unknown", k, nil, false, "unknown-scope-field")
			}
		}
	}
	return true
}

// Tailscale emits canonical decimal port keys. Alternate spellings can alias a
// route ID and are schema failures rather than another route.
func servePort(text string) (int, bool) {
	port, err := strconv.Atoi(text)
	return port, err == nil && port >= 1 && port <= 65535 && strconv.Itoa(port) == text
}
