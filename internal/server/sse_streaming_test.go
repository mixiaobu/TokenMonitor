// Regression tests for the Wails-window SSE streaming fix.
//
// Root cause (see internal/app/app.go + pkg/assetserver/webview/responsewriter_windows.go):
// on Windows the Wails assetserver's webview responseWriter buffers the WHOLE
// response into a bytes.Buffer and only hands it to WebView2 on Finish(). An
// SSE stream never finishes, so nothing reached the window and the UI sat on
// 「连接中」. The fix:
//   - server.go serveIndex injects window.__TM_BASE_URL__ (the canonical
//     http://host:port origin) into index.html so the frontend can open the
//     EventSource DIRECTLY at this service, bypassing the buffering proxy;
//   - server.go newCORSHandler reflects the wails.localhost origins (exact
//     allow-list, no wildcard) so that direct connection (cross-origin from
//     the wails.localhost window origin) is allowed;
//   - sse.go NotifyRelisten canonicalizes base_url the same way, so a port
//     change reconnects to a routable origin.
package server

import (
	"bufio"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"tokenmonitor/internal/api"
	"tokenmonitor/internal/config"
)

// TestIndexInjectsBaseURL pins the index.html injection: GET / must embed
// window.__TM_BASE_URL__ set to the canonical origin, placed before </head> so
// it runs before the deferred app bundle. This is what lets the desktop window
// (and any browser) dial the SSE endpoint straight at the built-in service.
func TestIndexInjectsBaseURL(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html": &fstest.MapFile{Data: []byte(`<!doctype html><html><head><meta charset="utf-8"><title>T</title></head><body><div id="app"></div></body></html>`)},
	}
	cfg := config.NewStore(t.TempDir())
	if _, err := cfg.Load(); err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	// No listener is started: CurrentAddr() falls back to the configured Addr,
	// which is exactly what baseURL() should canonicalize here.
	s, err := New(Options{Addr: "127.0.0.1:9191", StaticFS: fsys, API: api.Deps{Cfg: cfg}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	w := httptestNew(t, s.Handler(), http.MethodGet, "/", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Errorf("Content-Type = %q, want text/html", ct)
	}
	body := w.Body.String()
	want := `window.__TM_BASE_URL__="http://127.0.0.1:9191"`
	if !strings.Contains(body, want) {
		t.Fatalf("index.html missing injection %q; body = %s", want, body)
	}
	// The injection must precede </head> so the inline script runs before the
	// app's deferred module bundle reads the global.
	headClose := strings.Index(body, "</head>")
	injectAt := strings.Index(body, "__TM_BASE_URL__")
	if headClose >= 0 && injectAt > headClose {
		t.Errorf("injection at %d is after </head> at %d; it must run before the app bundle", injectAt, headClose)
	}
}

// TestBaseURLFromAddr pins the origin canonicalization shared by index.html
// injection and the SSE relisten frame: wildcard binds resolve to 127.0.0.1
// (the window is local), specific IPs are kept, IPv6 stays bracketed.
func TestBaseURLFromAddr(t *testing.T) {
	cases := []struct{ addr, want string }{
		{"0.0.0.0:9191", "http://127.0.0.1:9191"},
		{"[::]:9191", "http://127.0.0.1:9191"},
		{":9191", "http://127.0.0.1:9191"},
		{"127.0.0.1:9191", "http://127.0.0.1:9191"},
		{"192.168.1.5:9191", "http://192.168.1.5:9191"},
		{"[fe80::1]:9191", "http://[fe80::1]:9191"},
		// IPv6 loopback stays ::1 (bracketed): a ::1-only bind is NOT
		// reachable via 127.0.0.1, so mapping would break the desktop window.
		{"[::1]:9191", "http://[::1]:9191"},
		// Unbracketed multi-colon addresses cannot be parsed → "" (no injection).
		{"::1:9191", ""},
		// Missing port → "" (no injection).
		{"[::1]:", ""},
		{"127.0.0.1:", ""},
		{"", ""},
		{"not-an-address", ""},
	}
	for _, c := range cases {
		if got := baseURLFromAddr(c.addr); got != c.want {
			t.Errorf("baseURLFromAddr(%q) = %q, want %q", c.addr, got, c.want)
		}
	}
}

// TestIndexInjectionBinds pins the injection for the bind-address families:
// a wildcard bind injects the loopback canonical origin (the desktop window's
// view), a specific NIC bind injects that address verbatim (a phone/LAN page
// IGNORES the global anyway — sse.ts uses relative URLs there), and a
// pre-listen empty Addr injects nothing.
func TestIndexInjectionBinds(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html": &fstest.MapFile{Data: []byte(`<!doctype html><html><head><meta charset="utf-8"><title>T</title></head><body></body></html>`)},
	}
	cfg := config.NewStore(t.TempDir())
	if _, err := cfg.Load(); err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	cases := []struct {
		name, addr, want string // want "" = no injection expected
	}{
		{"wildcard v4", "0.0.0.0:9191", `window.__TM_BASE_URL__="http://127.0.0.1:9191"`},
		{"wildcard v6", "[::]:9191", `window.__TM_BASE_URL__="http://127.0.0.1:9191"`},
		{"specific NIC", "192.168.102.5:9191", `window.__TM_BASE_URL__="http://192.168.102.5:9191"`},
		{"ipv6 loopback", "[::1]:9191", `window.__TM_BASE_URL__="http://[::1]:9191"`},
		{"pre-listen", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, err := New(Options{Addr: c.addr, StaticFS: fsys, API: api.Deps{Cfg: cfg}})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			w := httptestNew(t, s.Handler(), http.MethodGet, "/", "")
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", w.Code)
			}
			body := w.Body.String()
			if c.want == "" {
				if strings.Contains(body, "__TM_BASE_URL__") {
					t.Errorf("unexpected injection for Addr %q: %s", c.addr, body)
				}
				return
			}
			if !strings.Contains(body, c.want) {
				t.Errorf("Addr %q: body missing %q; body = %s", c.addr, c.want, body)
			}
		})
	}
}

// TestSSEStreamCORSHeaders verifies the SSE endpoint carries the precise
// allow-list (the desktop window connects cross-origin from wails.localhost):
// an allowed Origin is REFLECTED (never "*"), Vary: Origin is present, and
// the stream still delivers a real frame — headers alone would not fix the
// original bug. Same-origin browsers (phone/LAN) send no Origin on the GET
// and need no header; arbitrary origins get none (browser blocks the read).
func TestSSEStreamCORSHeaders(t *testing.T) {
	hub := newTestHub()
	defer hub.Shutdown()
	srv := httptest.NewServer(newCORSHandler(http.HandlerFunc(hub.ServeHTTP), wailsDesktopOrigins))
	defer srv.Close()

	// 1. Allowed origin (Wails window): reflected + Vary + real frames.
	req, err := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/events", nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.Header.Set("Origin", "http://wails.localhost")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "http://wails.localhost" {
		t.Errorf("Access-Control-Allow-Origin = %q, want http://wails.localhost (reflected, not *)", got)
	}
	if got := resp.Header.Get("Vary"); !strings.Contains(got, "Origin") {
		t.Errorf("Vary = %q, want it to contain Origin", got)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("Content-Type = %q, want text/event-stream", ct)
	}
	// The stream must actually deliver frames, not just headers.
	frames := readFrames(t, bufio.NewReader(resp.Body), 1, 5*time.Second)
	if len(frames) < 1 || frames[0][0] != "hello" {
		t.Errorf("expected a hello frame first, got %v", frames)
	}

	// 2. No Origin (same-origin browser GET): no allow-origin header, but
	//    Vary: Origin still set (the outcome depends on Origin).
	resp2, err := http.Get(srv.URL + "/api/v1/events")
	if err != nil {
		t.Fatalf("connect (no origin): %v", err)
	}
	if got := resp2.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("no-Origin Access-Control-Allow-Origin = %q, want empty", got)
	}
	if got := resp2.Header.Get("Vary"); !strings.Contains(got, "Origin") {
		t.Errorf("no-Origin Vary = %q, want it to contain Origin", got)
	}
	resp2.Body.Close()

	// 3. Arbitrary website: no header → the browser blocks the cross-origin read.
	req3, err := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/events", nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req3.Header.Set("Origin", "http://evil.example")
	resp3, err := http.DefaultClient.Do(req3)
	if err != nil {
		t.Fatalf("connect (evil): %v", err)
	}
	if got := resp3.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("evil-Origin Access-Control-Allow-Origin = %q, want empty (wildcard removed)", got)
	}
	resp3.Body.Close()
}
