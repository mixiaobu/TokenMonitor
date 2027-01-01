// Package server hosts the built-in HTTP service: the embedded frontend
// (SPA), the /api/v1 REST routes and the SSE endpoint (docs/architecture.md
// §4). The same mux serves browsers and the desktop window — the Wails
// assetserver is only used as a redirector so WebView2 traffic reaches this
// service directly (SSE cannot stream through the assetserver on Windows;
// see internal/app/app.go).
package server

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"strings"
	"sync"
	"syscall"
	"time"

	"tokenmonitor/internal/api"
	"tokenmonitor/internal/collector"
)

// Options configures New.
type Options struct {
	// Addr is the listen address ("host:port"). Ignored when Listener is set.
	Addr string
	// Listener is an already-bound TCP listener (the port probe happened in
	// main.go). Optional.
	Listener net.Listener
	// StaticFS is the embedded frontend (frontend/dist contents).
	StaticFS fs.FS
	// API carries the dependencies for the /api/v1 handlers.
	API api.Deps
	// SSE is the hub served at GET /api/v1/events. Built when nil.
	SSE *SSEHub
	// OnAddrChange, when set, is called synchronously after a SUCCESSFUL
	// Relisten with (oldAddr, newAddr) — the app layer uses it to repoint
	// the Wails assetserver reverse proxy at the new port (internal/app/app.go
	// captures the target URL at startup, so without this hook the desktop
	// window would keep proxying to a dead port).
	OnAddrChange func(oldAddr, newAddr string)
	// OnRelisten is the same hook with a newAddr-only signature. When both
	// are set, OnAddrChange runs first, then OnRelisten. app.go only needs
	// one of them.
	OnRelisten func(newAddr string)
	// WindowState, when set, backs GET /api/v1/debug/window: it reports the
	// desktop window state machine —
	// state is "visible" or "hidden", minimized is the Win32 minimized flag.
	// nil → the endpoint answers the placeholder {"state":"unknown"}.
	WindowState func() (state string, minimized bool)
	// WindowControl, when set, backs POST /api/v1/debug/window: it applies
	// "show" / "hide" / "toggle" to the desktop window and returns whether
	// the action was applied (false = rejected, e.g. window exiting).
	// nil → the endpoint answers HTTP 501. Loopback-only, like every other
	// debug route (contract R3 §6).
	WindowControl func(action string) bool
	// SlowLog, when set, backs GET /api/v1/debug/slowlog: it returns the
	// stage-timing ring buffer (summary/overview/collector phases) as a
	// JSON-serializable value. nil → the endpoint answers HTTP 501.
	// Read-only; loopback-only, like the other debug GETs.
	SlowLog func() any
}

// Server wraps http.Server plus its mux.
type Server struct {
	mux *http.ServeMux
	// handler is the full chain the listeners serve: the CORS allow-list
	// wrap around mux. The initial AND every relistened http.Server share it
	// (Relisten must not drop the wrap). Handler() still exposes the raw mux.
	handler http.Handler
	sse     *SSEHub
	// relistenMu serializes Relisten with itself, ListenAndServe and
	// Shutdown, and guards the srv/lis/addr fields below (the listener can be
	// hot-swapped while requests are being served).
	relistenMu sync.Mutex
	srv        *http.Server
	lis        net.Listener
	addr       string // configured Options.Addr fallback (pre-listen)

	onAddrChange func(oldAddr, newAddr string)
	onRelisten   func(newAddr string)

	// Runtime-debug injections (Options.WindowState/WindowControl).
	windowState   func() (state string, minimized bool)
	windowControl func(action string) bool
	// slowLog backs GET /api/v1/debug/slowlog (Options.SlowLog).
	slowLog func() any
}

// relistenDrainGrace is the pause between broadcasting the relisten frame
// and draining the old server: long enough for the frame to reach SSE
// clients and for them to start reconnecting, short enough to keep PUT
// /settings snappy.
const relistenDrainGrace = 150 * time.Millisecond

// relistenShutdownTimeout bounds the graceful drain of the OLD http.Server.
// SSE streams that never reconnect are force-closed when it elapses; the
// process never exits because of a re-listen.
const relistenShutdownTimeout = 1 * time.Second

// New builds the server (API routes + SSE + static + SPA fallback). It does
// not listen.
func New(opts Options) (*Server, error) {
	if opts.SSE == nil {
		// Contract: hello + snapshot on every new SSE connection. A nil
		// snapshot func would silently drop the snapshot frame, so a bare
		// server (test wiring, minimal embedding) connected but never
		// delivered state. Fall back to an empty collector.Snapshot{} —
		// production (internal/app/app.go) injects the real snapshot
		// provider.
		opts.SSE = NewSSEHub(nil, nil, func() any { return collector.Snapshot{} })
	}
	mux := http.NewServeMux()

	// The listeners serve the CORS-wrapped chain (release hardening: no more
	// wildcard Access-Control-Allow-Origin). Handler() keeps exposing the raw
	// mux so route-introspection tests are unaffected.
	handler := newCORSHandler(mux, wailsDesktopOrigins)

	s := &Server{
		mux:     mux,
		handler: handler,
		sse:     opts.SSE,
		srv: &http.Server{
			Handler:           handler,
			ReadHeaderTimeout: 10 * time.Second,
		},
		lis:           opts.Listener,
		addr:          opts.Addr,
		onAddrChange:  opts.OnAddrChange,
		onRelisten:    opts.OnRelisten,
		windowState:   opts.WindowState,
		windowControl: opts.WindowControl,
		slowLog:       opts.SlowLog,
	}

	// Wire the hot re-listen hooks the API layer needs
	// (PUT /settings → deps.Relisten / deps.CurrentAddr). Explicit values
	// (tests) win; production gets the real listener swap.
	if opts.API.Relisten == nil {
		opts.API.Relisten = s.Relisten
	}
	if opts.API.CurrentAddr == nil {
		opts.API.CurrentAddr = s.CurrentAddr
	}
	if opts.API.SSE == nil {
		// The hub built above must also be the API layer's settings notifier,
		// or PUT /settings silently skips the settings_changed broadcast
		// (nil-guard in putSettings) for any caller that only sets
		// Options.SSE. Explicit wiring (internal/app/app.go) wins.
		opts.API.SSE = opts.SSE
	}
	h := api.New(opts.API)

	// REST routes (contract §1).
	h.Register(mux)

	// SSE endpoint (contract §2).
	mux.Handle("GET /api/v1/events", opts.SSE)

	// Debug surface (contract R3 §6, RELEASE DEFAULT): everything below is
	// loopback-only — remote callers get 403 forbidden_remote. The debug
	// routes carry this machine's runtime counters, window state/control,
	// SSE diagnostics and stage timings; a LAN client has no use for them
	// and they leak local state. /api/v1/debug/stats is additionally gated
	// by TOKENMONITOR_DEBUG (registration), the rest are always registered.
	// usage/status internal info is gated the same way in the api layer.

	// Gated debug endpoint: GET /api/v1/debug/stats, registered only when
	// TOKENMONITOR_DEBUG=1 (debug.go).
	registerDebug(mux, opts.SSE)

	// Runtime debug endpoints: always registered — GET /api/v1/debug/runtime
	// + window state/control (runtime_debug.go).
	registerRuntimeDebug(mux, s.windowState, s.windowControl)

	// Diagnostics: SSE connection/drop counters (sse_debug.go) and the
	// summary stage-timing ring buffer (slowlog_debug.go). Always registered,
	// read-only.
	registerSSEDebug(mux, s.sse)
	registerSlowLogDebug(mux, s.slowLog)

	// Static frontend + SPA fallback.
	static := opts.StaticFS
	if static == nil {
		static = emptyFS{}
	}
	fileServer := http.FileServerFS(static)
	indexHTML := loadIndex(static)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if strings.HasPrefix(p, "/api/") {
			// Unknown API path: contract error shape, not HTML.
			api.WriteError(w, http.StatusNotFound, api.CodeNotFound, "接口不存在: "+p)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			api.WriteError(w, http.StatusMethodNotAllowed, api.CodeBadRequest, "方法不允许")
			return
		}
		if p == "/" || p == "/index.html" {
			serveIndex(w, indexHTML, s.baseURL())
			return
		}
		if f, err := static.Open(strings.TrimPrefix(p, "/")); err == nil {
			_ = f.Close()
			if strings.HasPrefix(p, "/assets/") {
				// Build artifacts are content-hashed: cache forever.
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			}
			fileServer.ServeHTTP(w, r)
			return
		}
		// SPA fallback: any other non-API path renders the app shell.
		serveIndex(w, indexHTML, s.baseURL())
	})

	return s, nil
}

// Handler exposes the mux (tests).
func (s *Server) Handler() http.Handler { return s.mux }

// SSE exposes the hub (tests / app wiring).
func (s *Server) SSEHub() *SSEHub { return s.sse }

// ListenAndServe starts serving. When Options.Listener was provided it is
// used as-is; otherwise the server listens on Options.Addr.
func (s *Server) ListenAndServe() error {
	s.relistenMu.Lock()
	lis := s.lis
	if lis == nil {
		l, err := net.Listen("tcp", s.addr)
		if err != nil {
			s.relistenMu.Unlock()
			return err
		}
		lis = l
		s.lis = l
	}
	srv := s.srv
	s.relistenMu.Unlock()
	return srv.Serve(lis)
}

// Addr returns the listener address once listening started ("" before).
func (s *Server) Addr() string { return s.CurrentAddr() }

// CurrentAddr returns the address the service is ACTUALLY listening on
// ("host:port") — it follows hot re-listens. Before the first bind it
// returns the configured Options.Addr fallback.
func (s *Server) CurrentAddr() string {
	s.relistenMu.Lock()
	defer s.relistenMu.Unlock()
	return s.addrLocked()
}

// addrLocked returns the current listener address. Caller holds relistenMu.
func (s *Server) addrLocked() string {
	if s.lis != nil {
		return s.lis.Addr().String()
	}
	return s.addr
}

// Relisten hot-swaps the listening address. Flow:
//
//  1. bind the NEW listener first — on failure (port in use, bad address)
//     the old listener keeps serving and the old configuration stays valid;
//     the caller decides what to roll back (api.putSettings maps an
//     EADDRINUSE failure to HTTP 409 + code port_in_use);
//  2. swap in a fresh http.Server sharing the same mux — new connections
//     are served from this instant;
//  3. notify: SSE clients on the OLD address receive a relisten frame
//     (reconnect to base_url), the OnAddrChange hook repoints the desktop
//     proxy, and the loopback latency probe follows the new port;
//  4. drain the old server IN THE BACKGROUND: close its listener (old port
//     refuses new dials immediately, synchronously), then wait up to
//     relistenShutdownTimeout for in-flight requests and reconnecting SSE
//     streams before force-closing whatever is left. The shutdown is async so
//     the request that triggered this Relisten (PUT /settings port/bind change)
//     is still able to write its response on the old server instead of having
//     its connection force-closed mid-response (see the drain block below).
//
// A failed re-listen NEVER tears the process down: the old listener, its
// connections and the persisted configuration all remain intact.
// Concurrent calls are serialized; the mux, SSE hub and collectors are
// shared across listener generations (no duplicate collection loops).
func (s *Server) Relisten(addr string) error {
	s.relistenMu.Lock()
	defer s.relistenMu.Unlock()

	newLis, err := net.Listen("tcp", addr)
	if err != nil {
		if IsAddrInUse(err) {
			// Typed so the api layer can classify without importing server
			// (putSettings → HTTP 409 + code port_in_use).
			return &api.PortInUseError{Addr: addr, Err: err}
		}
		return err
	}
	oldSrv, oldLis, oldAddr := s.srv, s.lis, s.addrLocked()

	newSrv := &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: oldSrv.ReadHeaderTimeout,
	}
	s.srv, s.lis = newSrv, newLis
	newAddr := newLis.Addr().String()
	go func() { _ = newSrv.Serve(newLis) }()

	// Notify BEFORE draining: the relisten frame must reach old-address
	// clients while their connections are still alive.
	if s.sse != nil {
		s.sse.NotifyRelisten(newAddr)
	}
	if s.onAddrChange != nil {
		s.onAddrChange(oldAddr, newAddr)
	}
	if s.onRelisten != nil {
		s.onRelisten(newAddr)
	}

	// Drain the old generation. oldLis may be nil only if Relisten somehow
	// runs before the first bind — guard anyway. Closing the old listener is
	// synchronous (the old port refuses new dials immediately), but the
	// http.Server shutdown runs in the BACKGROUND: the request that triggered
	// this Relisten (PUT /settings changing port/bind) is still in flight on
	// the OLD server, so shutting down synchronously here would wait for that
	// very request to finish, hit relistenShutdownTimeout, and force-close the
	// connection before the handler writes its response — the client sees
	// ECONNRESET and every relisten pays the full timeout. Draining async lets
	// that response flush on the old server while the generation winds down.
	if oldLis != nil {
		_ = oldLis.Close()
	}
	go func() {
		time.Sleep(relistenDrainGrace)
		ctx, cancel := context.WithTimeout(context.Background(), relistenShutdownTimeout)
		defer cancel()
		if err := oldSrv.Shutdown(ctx); err != nil {
			// Timeout: stale SSE streams / hung keep-alives are force-closed.
			_ = oldSrv.Close()
		}
	}()
	return nil
}

// IsAddrInUse reports whether err means "the address is already bound"
// (another process, or a previous generation of this server). Both the
// syscall errno and the Windows socket message are checked, because
// net.Listen wraps OS errors differently per platform.
func IsAddrInUse(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.EADDRINUSE) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "address already in use") ||
		strings.Contains(msg, "only one usage of each socket address")
}

// ---------------------------------------------------------------------------
// CORS allow-list (release hardening).
// ---------------------------------------------------------------------------

// wailsDesktopOrigins is the precise cross-origin allow-list for this
// service — it REPLACES the old wildcard "Access-Control-Allow-Origin: *".
//
// The only cross-origin client is the Wails desktop window: it loads its
// page from the assetserver at http://wails.localhost/ (wails v2 Windows
// frontend: `const startURL = "http://wails.localhost/"` — no port) but
// dials SSE DIRECTLY at this service (window.__TM_BASE_URL__ injected into
// index.html, see serveIndex), because the Windows assetserver buffers whole
// responses and would never finish an SSE stream. That makes the SSE response
// cross-origin: http://wails.localhost → http://127.0.0.1:9191 (or whatever
// bind is configured). The https and wails:// variants cover other platforms
// / TLS setups; all share the host wails.localhost, which a random website
// cannot forge — matching below is exact string equality, so neither
// "http://wails.localhost.evil.example" nor any suffix trick passes.
//
// Plain browsers (desktop browser + phone/LAN) load the SPA FROM this service
// and use same-origin relative URLs (frontend/src/api/sse.ts), so they never
// need CORS headers at all.
var wailsDesktopOrigins = []string{
	"http://wails.localhost",
	"https://wails.localhost",
	"wails://wails.localhost",
}

// newCORSHandler wraps next with the precise allow-list:
//   - an Origin in allowed gets Access-Control-Allow-Origin REFLECTED (never
//     "*") plus Vary: Origin;
//   - any other / absent Origin gets NO allow-origin header — the browser
//     blocks the cross-origin read; same-origin requests need no header;
//   - Vary: Origin is set on EVERY response: whether the allow-origin header
//     is present depends on the request Origin, so caches must key on it —
//     including the "no header" outcome;
//   - a preflight OPTIONS from an allowed origin is answered 204 with the
//     method allow-list and Allow-Headers echoing the requested headers;
//     preflight from any other origin falls through to next (404/405), same
//     as any other request from it.
//
// Headers are set BEFORE next runs, so error responses (404/405/409/500)
// carry the same treatment. The app uses no cookies / no Authorization
// header, so Allow-Credentials is deliberately not sent.
func newCORSHandler(next http.Handler, allowed []string) http.Handler {
	allow := make(map[string]bool, len(allowed))
	for _, o := range allowed {
		allow[o] = true
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Vary", "Origin")
		origin := r.Header.Get("Origin")
		if origin != "" && allow[origin] {
			w.Header().Set("Access-Control-Allow-Origin", origin)
		}
		if r.Method == http.MethodOptions && origin != "" && allow[origin] {
			w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, POST, PUT, OPTIONS")
			if reqHeaders := r.Header.Get("Access-Control-Request-Headers"); reqHeaders != "" {
				w.Header().Set("Access-Control-Allow-Headers", reqHeaders)
			} else {
				w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Shutdown gracefully stops HTTP serving and the SSE hub.
func (s *Server) Shutdown(ctx context.Context) error {
	s.relistenMu.Lock()
	s.sse.Shutdown()
	srv, lis := s.srv, s.lis
	s.relistenMu.Unlock()
	err := srv.Shutdown(ctx)
	if lis != nil {
		_ = lis.Close()
	}
	return err
}

func serveIndex(w http.ResponseWriter, indexHTML []byte, baseURL string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	if len(indexHTML) == 0 {
		return
	}
	// Inject the absolute base URL so the frontend can open the SSE stream
	// DIRECTLY against this service instead of through the Wails assetserver.
	// On Windows the assetserver's webview responseWriter buffers the whole
	// response into a bytes.Buffer and only hands it to WebView2 on Finish()
	// (pkg/assetserver/webview/responsewriter_windows.go) — an SSE stream never
	// finishes, so nothing would ever arrive and the UI would sit on 「连接中」.
	// A same-origin REST call still works through the proxy (bounded responses),
	// so only the streaming endpoint needs the absolute URL. See internal/app/app.go.
	if baseURL != "" {
		inject := []byte(`<script>window.__TM_BASE_URL__="` + baseURL + `";</script>`)
		if i := bytes.LastIndex(indexHTML, []byte("</head>")); i >= 0 {
			out := make([]byte, 0, len(indexHTML)+len(inject))
			out = append(out, indexHTML[:i]...)
			out = append(out, inject...)
			out = append(out, indexHTML[i:]...)
			indexHTML = out
		} else {
			indexHTML = append(indexHTML, inject...)
		}
	}
	_, _ = w.Write(indexHTML)
}

// baseURL returns the absolute origin (http://host:port) this service is
// CURRENTLY listening on, for injecting into index.html so the frontend can
// reach the SSE endpoint directly (bypassing the buffering Wails assetserver).
// It follows hot re-listens (CurrentAddr).
func (s *Server) baseURL() string {
	return baseURLFromAddr(s.CurrentAddr())
}

// baseURLFromAddr builds an absolute origin from a "host:port" listen address.
// Wildcard bind hosts (""/0.0.0.0/::) resolve to 127.0.0.1 because the desktop
// window always lives on this machine; a specific bind IP is used verbatim
// (bracketed for IPv6). Returns "" when the address cannot be parsed
// (pre-listen), in which case no injection happens and the frontend falls back
// to its relative URL. Shared by index.html injection and the SSE relisten
// frame so both always agree on the canonical origin.
func baseURLFromAddr(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		return ""
	}
	if host == "" || host == "0.0.0.0" || host == "::" || host == "[::]" {
		host = "127.0.0.1"
	}
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]"
	}
	return "http://" + host + ":" + port
}

func loadIndex(static fs.FS) []byte {
	if f, err := static.Open("index.html"); err == nil {
		defer f.Close()
		if b, err := io.ReadAll(f); err == nil {
			return b
		}
	}
	return []byte("<!doctype html><html><body>TokenMonitor</body></html>")
}

type emptyFS struct{}

func (emptyFS) Open(string) (fs.File, error) { return nil, fs.ErrNotExist }
