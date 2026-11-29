//go:build unix

package control

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// The real prober against listeners this test creates on loopback. No
// other address is dialled and no name is resolved.

// silentListener accepts connections and reports how many bytes each one
// carried before it closed.
func silentListener(t *testing.T, network, address string) (port int, received chan int) {
	t.Helper()
	listener, err := net.Listen(network, address)
	if err != nil {
		t.Skipf("no %s loopback listener: %v", network, err)
	}
	t.Cleanup(func() { listener.Close() })
	received = make(chan int, 4)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			n, _ := io.Copy(io.Discard, conn)
			conn.Close()
			received <- int(n)
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port, received
}

func vacantPort(t *testing.T, network, address string) int {
	t.Helper()
	listener, err := net.Listen(network, address)
	if err != nil {
		t.Skipf("no %s loopback listener: %v", network, err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	return port
}

func endpointAt(scheme, host string, port int, path string) Endpoint {
	return Endpoint{ID: "address", URL: scheme + "://" + net.JoinHostPort(host, strconv.Itoa(port)) + path, Phase: PhaseCommand}
}

func TestOccupancySendsNoBytes(t *testing.T) {
	p := systemProber{}
	port, received := silentListener(t, "tcp4", "127.0.0.1:0")
	for _, scheme := range []string{"http", "https"} {
		result := p.Occupy(context.Background(), endpointAt(scheme, "127.0.0.1", port, "/"))
		if !result.Occupied || !result.Known || result.Pinned != "127.0.0.1" {
			t.Fatalf("%s occupancy: %+v", scheme, result)
		}
		// Neither an HTTP request nor a TLS handshake reached the listener.
		if n := <-received; n != 0 {
			t.Fatalf("%s occupancy sent %d bytes", scheme, n)
		}
	}
	vacant := vacantPort(t, "tcp4", "127.0.0.1:0")
	if result := p.Occupy(context.Background(), endpointAt("http", "127.0.0.1", vacant, "/")); result.Occupied || !result.Known {
		t.Fatalf("refused address: %+v", result)
	}
	// A host that is not loopback is unknown and never dialled.
	if result := p.Occupy(context.Background(), endpointAt("http", "192.0.2.1", 80, "/")); result.Occupied || result.Known {
		t.Fatalf("non-loopback address: %+v", result)
	}
}

func TestLocalhostOccupancyCoversBothFamilies(t *testing.T) {
	p := systemProber{}
	port, received := silentListener(t, "tcp6", "[::1]:0")
	// The IPv4 loopback address must refuse on the same port for the
	// IPv6 one to be reached.
	if conn, err := net.Dial("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port))); err == nil {
		conn.Close()
		t.Skip("the IPv4 loopback port is held by something else")
	}
	result := p.Occupy(context.Background(), endpointAt("http", "localhost", port, "/"))
	if !result.Occupied || !result.Known || result.Pinned != "::1" {
		t.Fatalf("localhost on IPv6: %+v", result)
	}
	if n := <-received; n != 0 {
		t.Fatalf("occupancy sent %d bytes", n)
	}
	vacant := vacantPort(t, "tcp6", "[::1]:0")
	if conn, err := net.Dial("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(vacant))); err == nil {
		conn.Close()
		t.Skip("the IPv4 loopback port is held by something else")
	}
	// Vacancy needs a refusal from both families.
	if result := p.Occupy(context.Background(), endpointAt("http", "localhost", vacant, "/")); result.Occupied || !result.Known {
		t.Fatalf("vacant localhost: %+v", result)
	}
}

func TestReadinessRequestsOnlyTheGivenAddress(t *testing.T) {
	var home, health, elsewhere atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/{$}", func(http.ResponseWriter, *http.Request) { home.Add(1) })
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		health.Add(1)
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	})
	mux.HandleFunc("/elsewhere", func(w http.ResponseWriter, _ *http.Request) {
		elsewhere.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	port := server.Listener.Addr().(*net.TCPAddr).Port
	p := systemProber{}
	if result := p.Occupy(context.Background(), endpointAt("http", "127.0.0.1", port, "/")); !result.Occupied || home.Load() != 0 {
		t.Fatalf("occupancy requested the homepage: %+v %d", result, home.Load())
	}
	// The initial answer counts; its redirect is never followed.
	result := p.Ready(context.Background(), endpointAt("http", "127.0.0.1", port, "/api/health"))
	if !result.Ready || !result.Occupied || result.Pinned != "127.0.0.1" || health.Load() != 1 || elsewhere.Load() != 0 || home.Load() != 0 {
		t.Fatalf("readiness: %+v health=%d elsewhere=%d home=%d", result, health.Load(), elsewhere.Load(), home.Load())
	}
	// An occupied address whose health fails is occupied, not ready.
	if result := p.Ready(context.Background(), endpointAt("http", "127.0.0.1", port, "/elsewhere")); result.Ready || !result.Occupied {
		t.Fatalf("failed health: %+v", result)
	}
}

func TestReadinessNeverSkipsCertificateValidation(t *testing.T) {
	var answered atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { answered.Add(1) }))
	t.Cleanup(server.Close)
	port := server.Listener.Addr().(*net.TCPAddr).Port
	// The test certificate is trusted by nothing the prober uses.
	result := systemProber{}.Ready(context.Background(), endpointAt("https", "127.0.0.1", port, "/health"))
	if result.Ready || !result.Occupied || answered.Load() != 0 {
		t.Fatalf("untrusted certificate: %+v answered=%d", result, answered.Load())
	}
}

type fixedProbeResolver []net.IPAddr

func (r fixedProbeResolver) LookupIPAddr(context.Context, string) ([]net.IPAddr, error) {
	return r, nil
}

func TestNamedDualStackProbeUsesReachableLoopbackOnce(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Skipf("no IPv4 loopback listener: %v", err)
	}
	var accepts atomic.Int32
	server := &http.Server{
		ConnState: func(_ net.Conn, state http.ConnState) {
			if state == http.StateNew {
				accepts.Add(1)
			}
		},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			host, _, _ := net.SplitHostPort(r.Host)
			if host != "synthetic.ddev.site" {
				t.Error("HTTP authority differed from the declared hostname")
			}
			w.WriteHeader(http.StatusNoContent)
		}),
	}
	go server.Serve(l)
	t.Cleanup(func() { server.Close() })
	endpoint := endpointAt("http", "synthetic.ddev.site", l.Addr().(*net.TCPAddr).Port, "/ready")
	p := systemProber{resolver: fixedProbeResolver{{IP: net.IPv6loopback}, {IP: net.IPv4(127, 0, 0, 1)}}}
	if result := p.Ready(t.Context(), endpoint); !result.Ready || !result.Known || result.Pinned != "127.0.0.1" || accepts.Load() != 1 {
		t.Fatalf("readiness: %+v, accepted sockets %d", result, accepts.Load())
	}
	if result := p.Occupy(t.Context(), endpoint); !result.Known || !result.Occupied || result.Pinned != "127.0.0.1" {
		t.Fatalf("occupancy: %+v", result)
	}
	p.resolver = fixedProbeResolver{{IP: net.IPv4(127, 0, 0, 1)}, {IP: net.IPv4(192, 0, 2, 1)}}
	if result := p.Occupy(t.Context(), endpoint); result.Known || result.Occupied {
		t.Fatalf("mixed DNS result used: %+v", result)
	}
}
