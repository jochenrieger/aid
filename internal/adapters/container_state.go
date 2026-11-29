package adapters

import (
	"bytes"
	"encoding/json"
	"net/netip"
	"time"
	"unicode/utf8"

	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
)

const (
	MaxContainers        = 2048
	maxContainerScanRows = 4096
	maxContainerNames    = 16
	maxContainerName     = 256 // UTF-8 bytes, not characters
	maxContainerPorts    = 256
)

func containerHexID(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, char := range value {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}

func containerString(raw json.RawMessage) (string, bool) {
	var value *string
	if len(raw) == 0 || json.Unmarshal(raw, &value) != nil || value == nil {
		return "", false
	}
	return *value, utf8.ValidString(*value)
}

func containerObject(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	var row map[string]json.RawMessage
	err := json.Unmarshal(raw, &row)
	return row, err == nil && row != nil
}

func containerNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func containerArray(raw json.RawMessage) ([]json.RawMessage, bool) {
	var rows []json.RawMessage
	err := json.Unmarshal(raw, &rows)
	return rows, err == nil && rows != nil
}

// ParseContainers projects only the inventory whitelist from authored or
// transport-bounded JSON. engineID must be an opaque verified-engine namespace;
// callers must not supply a raw endpoint, path or process identity.
func ParseContainers(data []byte, identity *model.Identity, engineID string, at time.Time) collect.Result {
	fail := func(code string) collect.Result {
		return collect.Result{Availability: model.Unavailable, ObservedAt: at, Diagnostics: []model.Diagnostic{note(code, "The engine response could not establish a bounded container inventory.")}}
	}
	if len(data) > maxEngineResponse {
		return fail("containers-response-limit")
	}
	if identity == nil || !containerHexID(engineID) {
		return fail("containers-identity-unavailable")
	}
	rows, ok := containerArray(data)
	if !ok || !utf8.Valid(data) {
		return fail("containers-response-invalid")
	}
	out := collect.Result{Availability: model.OK, Complete: true, ObservedAt: at, ObservationScopeID: model.Pointer(engineID), Containers: []model.Container{}}
	partial := false
	seen := map[string]bool{}
	ambiguous := map[string]bool{}
	for i, raw := range rows {
		if i >= maxContainerScanRows {
			partial = true
			break
		}
		row, valid := containerObject(raw)
		if !valid {
			partial = true
			continue
		}
		sourceID, valid := containerString(row["Id"])
		if !valid || !containerHexID(sourceID) {
			partial = true
			continue
		}
		if seen[sourceID] {
			ambiguous[sourceID], partial = true, true
			continue
		}
		if len(seen) >= MaxContainers {
			partial = true
			continue // Still detect a later duplicate of any retained candidate.
		}
		seen[sourceID] = true
		container := model.Container{ID: identity.ID("container", engineID, sourceID), SourceID: "containers", EngineID: engineID, ContainerID: sourceID, Names: []string{}, Ports: []model.ContainerPort{}, ObservedAt: at}
		state, valid := containerString(row["State"])
		switch state {
		case "created", "running", "paused", "restarting", "exited", "removing", "dead":
			if valid {
				container.State = model.Pointer(state)
			}
		}
		if container.State == nil {
			partial = true
		}
		if raw, present := row["Health"]; present && !containerNull(raw) {
			health, valid := containerObject(raw)
			status, known := containerString(health["Status"])
			switch status {
			case "none", "starting", "healthy", "unhealthy":
				if valid && known {
					container.ReportedHealth = model.Pointer(status)
				}
			}
			if container.ReportedHealth == nil {
				partial = true
			}
		}
		names, valid := containerArray(row["Names"])
		if !valid || len(names) > maxContainerNames {
			partial = true
		}
		for j, raw := range names {
			if j == maxContainerNames {
				break
			}
			name, valid := containerString(raw)
			if !valid || len(name) > maxContainerName {
				partial = true
				continue
			}
			container.Names = append(container.Names, name)
		}
		ports, valid := containerArray(row["Ports"])
		if !valid || len(ports) > maxContainerPorts {
			partial = true
		}
		for j, raw := range ports {
			if j == maxContainerPorts {
				break
			}
			port, valid := decodeContainerPort(raw)
			if !valid {
				partial = true
				continue
			}
			container.Ports = append(container.Ports, port)
		}
		out.Containers = append(out.Containers, container)
	}
	if len(ambiguous) != 0 {
		unambiguous := out.Containers[:0]
		for _, container := range out.Containers {
			if !ambiguous[container.ContainerID] {
				unambiguous = append(unambiguous, container)
			}
		}
		out.Containers = unambiguous
	}
	if partial {
		out.Availability, out.Complete = model.Partial, false
		out.Diagnostics = []model.Diagnostic{note("containers-partial-inventory", "Some container fields or records were invalid, ambiguous or outside inventory bounds.")}
	}
	return out
}

func containerPortNumber(raw json.RawMessage) (int, bool) {
	var value int
	err := json.Unmarshal(raw, &value)
	return value, err == nil && value >= 1 && value <= 65535
}

func decodeContainerPort(raw json.RawMessage) (model.ContainerPort, bool) {
	var port model.ContainerPort
	row, ok := containerObject(raw)
	if !ok {
		return port, false
	}
	port.PrivatePort, ok = containerPortNumber(row["PrivatePort"])
	if !ok {
		return port, false
	}
	port.Protocol, ok = containerString(row["Type"])
	if !ok || (port.Protocol != "tcp" && port.Protocol != "udp" && port.Protocol != "sctp") {
		return port, false
	}
	if raw, present := row["PublicPort"]; present && !containerNull(raw) {
		public, ok := containerPortNumber(raw)
		if !ok {
			return port, false
		}
		port.PublicPort = model.Pointer(public)
	}
	if raw, present := row["IP"]; present && !containerNull(raw) {
		address, ok := containerString(raw)
		if !ok || len(address) > 64 {
			return port, false
		}
		if address != "" {
			if port.PublicPort == nil {
				return port, false
			}
			parsed, err := netip.ParseAddr(address)
			if err != nil || parsed.Zone() != "" {
				return port, false
			}
			port.BindAddress = model.Pointer(address)
		}
	}
	return port, true
}
