package collect

import (
	"github.com/jochenrieger/aid/internal/model"
	"net/netip"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
)

type proxyTarget struct {
	address         netip.Addr
	port            int
	outcome, reason string
}

func parseProxy(target string) proxyTarget {
	unsupported := proxyTarget{outcome: "unsupported", reason: "Proxy target syntax is unsupported in this slice."}
	if target == "" || strings.TrimSpace(target) != target {
		return unsupported
	}
	expanded := target
	if p, err := strconv.Atoi(target); err == nil {
		if p < 1 || p > 65535 {
			return unsupported
		}
		expanded = "http://127.0.0.1:" + target
	} else if !strings.Contains(target, "://") {
		if strings.HasPrefix(target, "unix:") {
			return unsupported
		}
		if strings.HasPrefix(target, "[") && !strings.Contains(target, "]:") {
			return unsupported
		}
		expanded = "http://" + target
	}
	u, err := url.Parse(expanded)
	if err != nil || u.User != nil || u.Host == "" {
		return unsupported
	}
	if u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "https+insecure" {
		return unsupported
	}
	p := 80
	if u.Scheme != "http" {
		p = 443
	}
	if u.Port() != "" {
		p, err = strconv.Atoi(u.Port())
		if err != nil || p < 1 || p > 65535 {
			return unsupported
		}
	} else if strings.HasSuffix(u.Host, ":") {
		return unsupported
	}
	host := u.Hostname()
	if strings.Contains(host, ":") && !strings.HasPrefix(u.Host, "[") {
		return unsupported
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return proxyTarget{port: p, outcome: "indeterminate", reason: "Hostname target is not resolved by this collector."}
	}
	if addr.Is4In6() {
		return proxyTarget{address: addr, port: p, outcome: "indeterminate", reason: "IPv4-mapped IPv6 target acceptance is not established by address metadata."}
	}
	if addr.Zone() != "" {
		return proxyTarget{address: addr, port: p, outcome: "indeterminate", reason: "Scoped IPv6 target locality is not established."}
	}
	return proxyTarget{address: addr, port: p}
}

// LiveCorrelationDependencies lists the exact source IDs whose states and
// records NewCorrelator consumes.
var LiveCorrelationDependencies = []string{"native", "ddev", "tailscale"}

// NewCorrelator consumes cached observations only. Each publication, including
// freshness changes, recomputes relations without executing commands or probes.
func NewCorrelator(identity *model.Identity) Correlator {
	return newCorrelator(identity, filepath.EvalSymlinks)
}

func newCorrelator(identity *model.Identity, canonical func(string) (string, error)) Correlator {
	return func(s model.Snapshot) []model.Correlation {
		sources := map[string]model.SourceState{}
		for _, source := range s.Sources {
			sources[source.ID] = source
		}
		rows, processProjects := projectAssociations(identity, s, canonical)
		for _, e := range s.Exposures {
			if e.SourceID != "" && e.SourceID != "tailscale" {
				continue
			}
			c := model.Correlation{ID: identity.ID("correlation", e.ID), ExposureID: model.Pointer(e.ID), ListenerIDs: []string{}, ProcessIDs: []string{}, ProjectIDs: []string{}, Method: "literal-address-family-port", Coverage: "current-user-observable", Evidence: []model.Evidence{}}
			for _, id := range []string{"native", "tailscale"} {
				source := sources[id]
				if source.Freshness == "" {
					source.Freshness = model.Unknown
				}
				c.Evidence = append(c.Evidence, model.Evidence{SourceID: id, Generation: source.ObservationGeneration, ObservedAt: source.ObservationTime, Freshness: source.Freshness})
			}
			if !e.Supported {
				c.Outcome = "unsupported"
				c.Explanation = "Configured handler is unsupported in this slice."
				rows = append(rows, c)
				continue
			}
			if e.TargetType != "http-proxy" {
				c.Outcome = "unsupported"
				switch e.TargetType {
				case "path":
					c.Explanation = "Static file path handler (read-only route; no local HTTP listener correlation)."
				case "text":
					c.Explanation = "Static text handler (read-only route; no local HTTP listener correlation)."
				case "redirect":
					c.Explanation = "HTTP redirect handler (read-only route; no local HTTP listener correlation)."
				case "tcp-forward":
					c.Explanation = "TCP forward handler (read-only route; no local HTTP listener correlation)."
				default:
					c.Explanation = "Non-HTTP-proxy handler (read-only route; no local HTTP listener correlation)."
				}
				rows = append(rows, c)
				continue
			}
			target := parseProxy(e.Target)
			if target.outcome != "" {
				c.Outcome = target.outcome
				c.Explanation = target.reason
				rows = append(rows, c)
				continue
			}
			dualStackUnknown := false
			samePort := false
			seenProcess := map[string]bool{}
			for _, l := range s.Listeners {
				if l.SourceID != "native" || l.Protocol != "tcp" || l.Port != target.port {
					continue
				}
				samePort = true
				addr, err := netip.ParseAddr(l.Address)
				if err != nil || addr.Zone() != "" {
					continue
				}
				family := "IPv6"
				if target.address.Is4() {
					family = "IPv4"
				}
				if target.address.Is4() && l.Family == "IPv6" && (addr == netip.IPv6Unspecified() || addr.Is4In6()) {
					dualStackUnknown = true
				}
				compatible := l.Family == family && ((addr == target.address && !addr.IsUnspecified()) || (target.address.IsLoopback() && addr.IsUnspecified()))
				if !compatible {
					continue
				}
				c.ListenerIDs = append(c.ListenerIDs, l.ID)
				if l.ProcessID != nil && !seenProcess[*l.ProcessID] {
					seenProcess[*l.ProcessID] = true
					c.ProcessIDs = append(c.ProcessIDs, *l.ProcessID)
					for _, project := range processProjects[*l.ProcessID] {
						present := false
						for _, existing := range c.ProjectIDs {
							if existing == project {
								present = true
							}
						}
						if !present {
							c.ProjectIDs = append(c.ProjectIDs, project)
						}
					}
				}
			}
			if len(c.ProjectIDs) > 0 {
				source := sources["ddev"]
				c.Evidence = append(c.Evidence, model.Evidence{SourceID: "ddev", Generation: source.ObservationGeneration, ObservedAt: source.ObservationTime, Freshness: source.Freshness})
			}
			freshComplete := true
			for _, id := range []string{"native", "tailscale"} {
				source, exists := sources[id]
				if !exists || source.Availability != model.OK || !source.Complete || source.Freshness != model.Fresh {
					freshComplete = false
				}
			}
			switch {
			case !freshComplete:
				c.Outcome = "indeterminate"
				c.Explanation = "Matching requires fresh complete native and Serve observations; related rows are last observed evidence."
			case len(c.ListenerIDs) > 0:
				c.Outcome = "matched"
				c.Explanation = "A compatible listener was observed among current-user processes; application health and reachability are not tested."
			case !target.address.IsLoopback():
				c.Outcome = "indeterminate"
				c.Explanation = "Non-loopback target locality is unverified without an exact observed specific bind."
			case dualStackUnknown:
				c.Outcome = "indeterminate"
				c.Explanation = "IPv6 wildcard or mapped listener on this port; dual-stack acceptance not observable."
			default:
				c.Outcome = "no-compatible-listener-observed"
				c.Explanation = "No compatible listener observed among current-user processes."
				if samePort {
					c.Explanation += " A listener on the same port has a different address or family."
				}
			}
			rows = append(rows, c)
		}
		return rows
	}
}
