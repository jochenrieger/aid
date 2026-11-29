//go:build unix

package control

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"syscall"
	"time"
)

// occupancy is what a bare TCP connection establishes. Occupied: something
// accepted a connection on the loopback address. Known is false when neither
// occupancy nor vacancy was established (no loopback resolution, a
// timeout). It never says anything about readiness.
type occupancy struct {
	Occupied, Known bool
	// Pinned is the literal loopback address that accepted the connection.
	Pinned string
}

// probeResult is a readiness check: the occupancy it began with, and Ready
// when the pinned listener answered the HTTP request.
type probeResult struct {
	Ready, Occupied, Known bool
	// Pinned is the literal loopback address that accepted the connection.
	// Readiness is attributed to a listener on exactly this address.
	Pinned string
}

// occupier checks whether a local address is held. It sends no HTTP
// request and no TLS handshake: Start conflicts, idle presence, external
// Stop discovery and every vacancy settle on it. An answer says nothing
// about who owns the listener.
type occupier interface {
	Occupy(ctx context.Context, endpoint Endpoint) occupancy
}

// prober adds readiness: one bounded GET, only ever to an explicitly
// declared health address.
type prober interface {
	occupier
	Ready(ctx context.Context, endpoint Endpoint) probeResult
}

type systemProber struct {
	resolver interface {
		LookupIPAddr(context.Context, string) ([]net.IPAddr, error)
	}
}

const probeTimeout = 3 * time.Second

// localhostAddresses are what "localhost" stands for, in dial order.
var localhostAddresses = []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback}

// loopback resolves the host and accepts it only if every address is a
// loopback address. All verified addresses are candidates for dialing.
func (p systemProber) loopback(ctx context.Context, host string) ([]net.IP, bool) {
	if ip := net.ParseIP(host); ip != nil {
		return []net.IP{ip}, ip.IsLoopback()
	}
	if host == "localhost" {
		// Never resolved: the name means the two loopback addresses.
		return localhostAddresses, true
	}
	resolver := p.resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	addresses, err := resolver.LookupIPAddr(ctx, host)
	if err != nil || len(addresses) == 0 {
		return nil, false
	}
	candidates := make([]net.IP, 0, len(addresses))
	for _, address := range addresses {
		if !address.IP.IsLoopback() || address.Zone != "" {
			return nil, false
		}
		candidates = append(candidates, address.IP)
	}
	return candidates, true
}

// dial connects to the first verified loopback address that answers.
func dialLoopback(ctx context.Context, candidates []net.IP, port string) (net.Conn, occupancy, error) {
	var dialer net.Dialer
	var last error
	refused := 0
	for _, candidate := range candidates {
		conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(candidate.String(), port))
		if err == nil {
			return conn, occupancy{Occupied: true, Known: true, Pinned: candidate.String()}, nil
		}
		last = err
		if errors.Is(err, syscall.ECONNREFUSED) {
			refused++
		}
	}
	return nil, occupancy{Known: len(candidates) != 0 && refused == len(candidates)}, last
}

func (p systemProber) Occupy(ctx context.Context, endpoint Endpoint) occupancy {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	target, hostPort, err := endpoint.target()
	if err != nil {
		return occupancy{}
	}
	candidates, ok := p.loopback(ctx, target.Hostname())
	if !ok {
		return occupancy{}
	}
	_, port, _ := net.SplitHostPort(hostPort)
	conn, result, _ := dialLoopback(ctx, candidates, port)
	if conn != nil {
		conn.Close()
	}
	return result
}

type probeDialKey struct{}

type probeDial struct {
	ctx        context.Context
	candidates []net.IP
	port       string
	result     chan occupancy
}

// The transport never keeps connections, redirects or uses a proxy. Its
// dialer takes only the verified addresses of this request. The URL stays
// intact for the Host header and normal TLS hostname verification.
var readinessClient = &http.Client{
	Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			dial, ok := ctx.Value(probeDialKey{}).(probeDial)
			if !ok {
				return nil, errors.New("probe-dial-unverified")
			}
			conn, result, err := dialLoopback(dial.ctx, dial.candidates, dial.port)
			select {
			case dial.result <- result:
			default:
			}
			return conn, err
		},
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: probeTimeout,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func (p systemProber) Ready(ctx context.Context, endpoint Endpoint) probeResult {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	target, hostPort, err := endpoint.target()
	if err != nil {
		return probeResult{}
	}
	candidates, ok := p.loopback(ctx, target.Hostname())
	if !ok {
		return probeResult{}
	}
	_, port, _ := net.SplitHostPort(hostPort)
	observed := make(chan occupancy, 1)
	ctx = context.WithValue(ctx, probeDialKey{}, probeDial{ctx, candidates, port, observed})
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.URL, nil)
	if err != nil {
		return probeResult{}
	}
	response, err := readinessClient.Do(request)
	var result probeResult
	select {
	case occupied := <-observed:
		result = probeResult{Occupied: occupied.Occupied, Known: occupied.Known, Pinned: occupied.Pinned}
	default:
	}
	if err == nil {
		io.Copy(io.Discard, io.LimitReader(response.Body, 4<<10))
		response.Body.Close()
		result.Ready = response.StatusCode >= 200 && response.StatusCode < 400
	}
	return result
}
