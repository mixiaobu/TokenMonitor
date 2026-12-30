// Relisten-frame address tests (task 2): the relisten frame is the ONLY
// discovery channel LAN clients have, so its content is pinned per bind
// family:
//   - addr  = the new listener's actual JoinHostPort address (IPv6 bracketed);
//   - base_url = the canonical LOCAL view (baseURLFromAddr): wildcard binds →
//     127.0.0.1, specific IPs verbatim, IPv6 loopback stays [::1].
//
// base_url is deliberately the DESKTOP/window view. Plain browsers must NOT
// adopt its host — frontend/src/api/sse.ts keeps the page hostname and takes
// only the port from addr (a phone on 192.168.102.5 must never be told to
// dial 127.0.0.1). These tests pin the server half of that contract.
package server

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"testing"
	"time"

	"tokenmonitor/internal/api"
	"tokenmonitor/internal/config"
)

type relistenFramePayload struct {
	Addr    string `json:"addr"`
	BaseURL string `json:"base_url"`
}

// startRelistenTestServer boots a Server on the given listener and returns
// it with its HTTP base URL, dialing health through addr.
func startRelistenTestServer(t *testing.T, lis net.Listener) (*Server, string) {
	t.Helper()
	cfg := config.NewStore(t.TempDir())
	if _, err := cfg.Load(); err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	s, err := New(Options{Listener: lis, API: api.Deps{Cfg: cfg}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	go func() { _ = s.ListenAndServe() }()
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	// Dial health through an address the listener actually serves: wildcard
	// binds accept the IPv4 loopback; an ::1-only bind does NOT (that is the
	// whole point of not remapping ::1 → 127.0.0.1).
	dialHost := "127.0.0.1"
	if h, _, err := net.SplitHostPort(lis.Addr().String()); err == nil && h == "::1" {
		dialHost = "::1"
	}
	httpAddr := "http://" + net.JoinHostPort(dialHost, portOf(t, lis.Addr().String()))
	if !waitHealth(t, httpAddr+"/api/v1/health", 5*time.Second) {
		t.Fatalf("health never came up on %s", httpAddr)
	}
	return s, httpAddr
}

func portOf(t *testing.T, addr string) string {
	t.Helper()
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("SplitHostPort(%q): %v", addr, err)
	}
	return port
}

// dialSSEAndHello opens the stream and consumes the connect-time hello +
// snapshot frames, returning the buffered reader for further frames.
func dialSSEAndHello(t *testing.T, httpAddr string) *bufio.Reader {
	t.Helper()
	resp, err := http.Get(httpAddr + "/api/v1/events")
	if err != nil {
		t.Fatalf("SSE connect: %v", err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SSE status = %d, want 200", resp.StatusCode)
	}
	br := bufio.NewReader(resp.Body)
	frames := readFrames(t, br, 2, 5*time.Second) // hello + snapshot
	if frames[0][0] != "hello" || frames[1][0] != "snapshot" {
		t.Fatalf("connect frames = %v, want hello+snapshot", frames)
	}
	return br
}

func readRelistenFrame(t *testing.T, br *bufio.Reader) relistenFramePayload {
	t.Helper()
	frames := readFrames(t, br, 1, 5*time.Second)
	if len(frames) == 0 {
		t.Fatal("no frame within timeout — the relisten frame never reached this connection (was the stream force-closed by an earlier drain? re-dial between relistens)")
	}
	if frames[0][0] != "relisten" {
		t.Fatalf("frame event = %q, want relisten (data %q)", frames[0][0], frames[0][1])
	}
	var p relistenFramePayload
	if err := json.Unmarshal([]byte(frames[0][1]), &p); err != nil {
		t.Fatalf("relisten payload %q: %v", frames[0][1], err)
	}
	return p
}

// freePort grabs a port on the given host by binding and releasing it.
func freePort(t *testing.T, host string) string {
	t.Helper()
	l, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Skipf("cannot bind %s:0: %v", host, err)
	}
	port := portOf(t, l.Addr().String())
	_ = l.Close()
	return port
}

// TestRelistenFrameBaseURL pins the frame across bind families on one server:
// relisten to a specific IPv4 → addr/base_url verbatim; relisten to a wildcard
// bind → addr keeps 0.0.0.0 while base_url maps to the 127.0.0.1 LOCAL view
// (the desktop window's target; LAN clients take only the port).
func TestRelistenFrameBaseURL(t *testing.T) {
	lis, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatalf("listen 0.0.0.0:0: %v", err)
	}
	s, httpAddr := startRelistenTestServer(t, lis)
	br := dialSSEAndHello(t, httpAddr)

	// 1. Relisten to a specific IPv4 loopback address. The frame is broadcast
	//    BEFORE the old server drains, so it reaches this (still-alive)
	//    connection even though Relisten's drain then force-closes streams
	//    that never re-dial.
	specific := "127.0.0.1:" + freePort(t, "127.0.0.1")
	if err := s.Relisten(specific); err != nil {
		t.Fatalf("Relisten(%q): %v", specific, err)
	}
	p := readRelistenFrame(t, br)
	if p.Addr != specific {
		t.Errorf("frame addr = %q, want %q (actual new listener address)", p.Addr, specific)
	}
	if want := "http://" + specific; p.BaseURL != want {
		t.Errorf("frame base_url = %q, want %q (specific bind verbatim)", p.BaseURL, want)
	}
	// Re-dial like a real client would: the first generation's drain already
	// force-closed this stream, and the relisten frame is the only thing a
	// client gets on the OLD connection — the new generation serves fresh
	// connections.
	br = dialSSEAndHello(t, "http://"+specific)

	// 2. Relisten to a WILDCARD bind: the frame addr keeps a wildcard host
	//    (platform-dependent — 0.0.0.0, or [::] on dual-stack Windows where
	//    Go maps the v4 wildcard to a dual-stack socket; a client must never
	//    dial it either way), base_url becomes the loopback local view.
	wildcardPort := freePort(t, "127.0.0.1")
	if err := s.Relisten("0.0.0.0:" + wildcardPort); err != nil {
		t.Fatalf("Relisten(0.0.0.0:%s): %v", wildcardPort, err)
	}
	p = readRelistenFrame(t, br)
	host, addrPort, err := net.SplitHostPort(p.Addr)
	if err != nil {
		t.Fatalf("frame addr = %q, not a host:port form: %v", p.Addr, err)
	}
	if addrPort != wildcardPort {
		t.Errorf("frame addr port = %q, want %q", addrPort, wildcardPort)
	}
	if host != "" && host != "0.0.0.0" && host != "::" {
		t.Errorf("frame addr host = %q, want a wildcard form (\"\", 0.0.0.0 or ::)", host)
	}
	if want := "http://127.0.0.1:" + wildcardPort; p.BaseURL != want {
		t.Errorf("frame base_url = %q, want %q (wildcard → loopback local view)", p.BaseURL, want)
	}
}

// TestRelistenFrameIPv6 pins the IPv6-loopback family: brackets survive in
// BOTH addr and base_url, and ::1 is NOT remapped to 127.0.0.1 (a ::1-only
// bind is unreachable via the IPv4 loopback, so remapping would break the
// very client the frame targets).
func TestRelistenFrameIPv6(t *testing.T) {
	lis, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback unavailable: %v", err)
	}
	// The helper dials health through [::1] for an ::1-only bind.
	s, httpAddr := startRelistenTestServer(t, lis)
	br := dialSSEAndHello(t, httpAddr)

	target := "[::1]:" + freePort(t, "::1")
	if err := s.Relisten(target); err != nil {
		t.Fatalf("Relisten(%q): %v", target, err)
	}
	p := readRelistenFrame(t, br)
	if p.Addr != target {
		t.Errorf("frame addr = %q, want %q", p.Addr, target)
	}
	if want := "http://" + target; p.BaseURL != want {
		t.Errorf("frame base_url = %q, want %q (IPv6 stays bracketed ::1)", p.BaseURL, want)
	}
}
