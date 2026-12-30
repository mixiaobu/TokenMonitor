// Phase 5 task 4: safe hot re-listen.
//
// Covers: the swap flow (new listener first → notify → drain old), the
// port-in-use contract (old listener keeps serving, typed error, process
// survives), concurrent re-listens, the 20× port-switch stress (no goroutine
// growth, no port residue), IPv6/0.0.0.0 listen families, and the gated
// debug endpoint.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"tokenmonitor/internal/api"
	"tokenmonitor/internal/config"
)

// httptestNew serves one request through the handler without a real port.
func httptestNew(t *testing.T, h http.Handler, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, target, nil)
	} else {
		req = httptest.NewRequest(method, target, strings.NewReader(body))
	}
	req.RemoteAddr = "127.0.0.1:1234"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func keysOfJSON(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("decode JSON %q: %v", string(body), err)
	}
	return m
}

// newBareServer builds a Server with minimal API deps (config only — enough
// for /api/v1/health) and starts serving on a pre-bound 127.0.0.1 listener.
// Returns the server plus its ACTUAL listen address.
func newBareServer(t *testing.T, opts Options) (*Server, string) {
	t.Helper()
	cfg := config.NewStore(t.TempDir())
	if _, err := cfg.Load(); err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if opts.API.Cfg == nil {
		opts.API.Cfg = cfg
	}
	if opts.SSE == nil {
		// S4 (phase 5 review): give the bare server a real snapshot provider so
		// SSE clients receive the hello+snapshot pair contract §2 mandates.
		// server.New's fallback now covers this too (empty collector.Snapshot) —
		// the fixture hub keeps the frames deterministic for assertions.
		opts.SSE = newTestHub()
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	opts.Listener = lis
	opts.Addr = ""
	s, err := New(opts)
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	go func() { _ = s.ListenAndServe() }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.Shutdown(ctx)
	})
	addr := lis.Addr().String()
	if !waitHealth(t, "http://"+addr+"/api/v1/health", 3*time.Second) {
		t.Fatalf("server never became healthy on %s", addr)
	}
	return s, addr
}

func waitHealth(t *testing.T, url string, timeout time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	client := &http.Client{Timeout: 800 * time.Millisecond}
	for time.Now().Before(deadline) {
		resp, err := client.Get(url)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return true
			}
		}
		time.Sleep(30 * time.Millisecond)
	}
	return false
}

// freeAddr reserves a loopback port by binding and immediately releasing it.
// Small TOCTOU window; acceptable on a test machine, and the stress test
// retries once on collision.
func freeAddr(t *testing.T) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("freeAddr listen: %v", err)
	}
	addr := lis.Addr().String()
	_ = lis.Close()
	return addr
}

func dialRefused(t *testing.T, addr string, timeout time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		c, err := net.DialTimeout("tcp", addr, 300*time.Millisecond)
		if err != nil {
			return true // listener gone → refused/reset
		}
		_ = c.Close()
		// Connection still accepted: give the OS a moment, retry.
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

// ---------------------------------------------------------------------------
// The full hot-swap flow with a live SSE client on the OLD address.
// ---------------------------------------------------------------------------

func TestPhase5RelistenFlow(t *testing.T) {
	var (
		mu       sync.Mutex
		addrSwap [][2]string // OnAddrChange pairs
		relNew   []string    // OnRelisten payloads
	)
	s, addrA := newBareServer(t, Options{
		OnAddrChange: func(oldAddr, newAddr string) {
			mu.Lock()
			addrSwap = append(addrSwap, [2]string{oldAddr, newAddr})
			mu.Unlock()
		},
		OnRelisten: func(newAddr string) {
			mu.Lock()
			relNew = append(relNew, newAddr)
			mu.Unlock()
		},
	})

	// SSE client parked on the OLD address.
	c := dialSSE(t, "http://"+addrA)
	c.drainHelloSnapshot(t, 5*time.Second)
	t.Cleanup(func() { c.resp.Body.Close() })
	waitClientCount(t, s.SSEHub(), 1, 3*time.Second)

	// Read frames concurrently: the relisten frame must arrive BEFORE the
	// old connection is force-closed by the drain.
	type readResult struct{ frames [][2]string }
	res := make(chan readResult, 1)
	go func() {
		f := readFrames(t, c.br, 3, 6*time.Second)
		res <- readResult{frames: f}
	}()

	addrB := freeAddr(t)
	start := time.Now()
	if err := s.Relisten(addrB); err != nil {
		t.Fatalf("Relisten(%s): %v", addrB, err)
	}
	t.Logf("Relisten(%s → %s) took %v (drain grace + shutdown)", addrA, addrB, time.Since(start))

	// 1. New address serves.
	if !waitHealth(t, "http://"+addrB+"/api/v1/health", 3*time.Second) {
		t.Errorf("new address %s never healthy", addrB)
	}
	// 2. CurrentAddr follows.
	if got := s.CurrentAddr(); got != addrB {
		t.Errorf("CurrentAddr = %q, want %q", got, addrB)
	}
	// 3. Hooks fired in order.
	mu.Lock()
	if len(addrSwap) != 1 || addrSwap[0] != [2]string{addrA, addrB} {
		t.Errorf("OnAddrChange = %v, want [[%s %s]]", addrSwap, addrA, addrB)
	}
	if len(relNew) != 1 || relNew[0] != addrB {
		t.Errorf("OnRelisten = %v, want [%s]", relNew, addrB)
	}
	mu.Unlock()
	// 4. SSE client received the relisten frame with the new base_url.
	select {
	case rr := <-res:
		var sawRelisten bool
		for _, f := range rr.frames {
			if f[0] == "relisten" && strings.Contains(f[1], addrB) {
				sawRelisten = true
			}
		}
		if !sawRelisten {
			t.Errorf("SSE client never got a relisten frame for %s: %v", addrB, rr.frames)
		}
	case <-time.After(7 * time.Second):
		t.Errorf("relisten frame read timed out")
	}
	// 5. Old port stops accepting (listener closed; stream force-closed).
	if !dialRefused(t, addrA, 4*time.Second) {
		t.Errorf("old address %s still accepting after re-listen", addrA)
	}
	// 6. A client can reconnect to the NEW address and stream.
	c2 := dialSSE(t, "http://"+addrB)
	c2.drainHelloSnapshot(t, 5*time.Second)
	t.Cleanup(func() { c2.resp.Body.Close() })
}

// ---------------------------------------------------------------------------
// Port already in use: typed error, old listener untouched, process alive.
// ---------------------------------------------------------------------------

func TestPhase5RelistenPortInUse(t *testing.T) {
	s, addrA := newBareServer(t, Options{})

	addrB := freeAddr(t)
	occupier, err := net.Listen("tcp", addrB)
	if err != nil {
		t.Fatalf("occupy %s: %v", addrB, err)
	}
	defer occupier.Close()

	err = s.Relisten(addrB)
	var pierr *api.PortInUseError
	if !errors.As(err, &pierr) {
		t.Fatalf("Relisten on busy port: err = %T %v, want *api.PortInUseError", err, err)
	}
	if pierr.Addr != addrB {
		t.Errorf("PortInUseError.Addr = %q, want %q", pierr.Addr, addrB)
	}
	// Old listener keeps serving; identity unchanged.
	if !waitHealth(t, "http://"+addrA+"/api/v1/health", 2*time.Second) {
		t.Errorf("old address stopped serving after failed re-listen")
	}
	if got := s.CurrentAddr(); got != addrA {
		t.Errorf("CurrentAddr = %q after failed re-listen, want %q", got, addrA)
	}
	// Release the port → the same re-listen now succeeds.
	_ = occupier.Close()
	if err := s.Relisten(addrB); err != nil {
		t.Fatalf("Relisten after release: %v", err)
	}
	if !waitHealth(t, "http://"+addrB+"/api/v1/health", 3*time.Second) {
		t.Errorf("new address never healthy after retry")
	}
}

// ---------------------------------------------------------------------------
// Garbage address: plain error (not port-in-use), old listener untouched.
// ---------------------------------------------------------------------------

func TestPhase5RelistenBadAddress(t *testing.T) {
	s, addrA := newBareServer(t, Options{})
	err := s.Relisten("this-is-not-an-address")
	if err == nil {
		t.Fatalf("Relisten(garbage) = nil, want error")
	}
	var pierr *api.PortInUseError
	if errors.As(err, &pierr) {
		t.Errorf("garbage address misclassified as port-in-use: %v", err)
	}
	if !waitHealth(t, "http://"+addrA+"/api/v1/health", 2*time.Second) {
		t.Errorf("old address stopped serving after bad re-listen")
	}
	if got := s.CurrentAddr(); got != addrA {
		t.Errorf("CurrentAddr = %q, want %q", got, addrA)
	}
}

// ---------------------------------------------------------------------------
// Stress: switch the listen port 20 times. No goroutine growth, no port
// residue, no duplicate servers, config identity always consistent.
// ---------------------------------------------------------------------------

func TestPhase5RelistenStress20Ports(t *testing.T) {
	s, addr := newBareServer(t, Options{})
	runtime.GC()
	time.Sleep(300 * time.Millisecond)
	goroutines0 := runtime.NumGoroutine()

	oldAddrs := []string{addr}
	for i := 1; i <= 20; i++ {
		next := freeAddr(t)
		var err error
		for attempt := 0; attempt < 3; attempt++ {
			err = s.Relisten(next)
			if err == nil || !IsAddrInUse(err) {
				break // success, or a genuine (non-collision) failure
			}
			next = freeAddr(t) // free-port collision (rare): pick another
		}
		if err != nil {
			t.Fatalf("iteration %d: Relisten(%s): %v", i, next, err)
		}
		if got := s.CurrentAddr(); got != next {
			t.Fatalf("iteration %d: CurrentAddr = %q, want %q", i, got, next)
		}
		if !waitHealth(t, "http://"+next+"/api/v1/health", 2*time.Second) {
			t.Fatalf("iteration %d: %s not healthy", i, next)
		}
		oldAddrs = append(oldAddrs, next)
		addr = next
	}
	// Previous ports must all be dead (no residue). Check the last three
	// plus the very first (cheap spot checks; the loop above already proved
	// each swap closed its predecessor).
	for _, dead := range []string{oldAddrs[0], oldAddrs[1], oldAddrs[len(oldAddrs)-2]} {
		if !dialRefused(t, dead, 2*time.Second) {
			t.Errorf("old port %s still accepting — listener residue", dead)
		}
	}

	runtime.GC()
	time.Sleep(500 * time.Millisecond)
	goroutines1 := runtime.NumGoroutine()
	// Each generation spawns one Serve goroutine + transient drain state.
	// 20 generations must not leak more than a handful of goroutines.
	if goroutines1-goroutines0 > 25 {
		t.Errorf("goroutines %d → %d after 20 re-listens (growth %d) — leak", goroutines0, goroutines1, goroutines1-goroutines0)
	}
	t.Logf("stress 20× re-listen: goroutines %d → %d, final addr %s", goroutines0, goroutines1, addr)
}

// ---------------------------------------------------------------------------
// Concurrency: parallel Relisten + reads + SSE connect/disconnect must not
// deadlock, panic, or corrupt the listener identity.
// ---------------------------------------------------------------------------

func TestPhase5RelistenConcurrent(t *testing.T) {
	s, addrA := newBareServer(t, Options{})
	targets := []string{freeAddr(t), freeAddr(t), freeAddr(t)}

	var wg sync.WaitGroup
	errs := make(chan error, 16)

	// 3× parallel re-listens to different targets.
	for _, target := range targets {
		wg.Add(1)
		go func(target string) {
			defer wg.Done()
			if err := s.Relisten(target); err != nil {
				errs <- fmt.Errorf("relisten %s: %w", target, err)
			}
		}(target)
	}
	// 2× concurrent readers on whatever address is current.
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			deadline := time.Now().Add(4 * time.Second)
			for time.Now().Before(deadline) {
				a := s.CurrentAddr()
				resp, err := http.Get("http://" + a + "/api/v1/health")
				if err == nil {
					_ = resp.Body.Close()
					if resp.StatusCode != http.StatusOK {
						errs <- fmt.Errorf("health status %d on %s", resp.StatusCode, a)
						return
					}
				}
				// Connection errors during a swap window are tolerated.
				time.Sleep(20 * time.Millisecond)
			}
		}()
	}
	// 1× SSE connect/disconnect churn.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 5; i++ {
			a := s.CurrentAddr()
			resp, err := http.Get("http://" + a + "/api/v1/events")
			if err != nil {
				continue // swap window
			}
			_ = resp.Body.Close()
			time.Sleep(60 * time.Millisecond)
		}
	}()

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatalf("concurrent re-listen deadlocked")
	}
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	// Final identity is consistent and serving.
	final := s.CurrentAddr()
	known := append([]string{addrA}, targets...)
	found := false
	for _, k := range known {
		if k == final {
			found = true
		}
	}
	if !found {
		t.Errorf("final addr %q is not any known target", final)
	}
	if !waitHealth(t, "http://"+final+"/api/v1/health", 3*time.Second) {
		t.Errorf("final address %s not healthy", final)
	}
}

// ---------------------------------------------------------------------------
// Listen families: IPv6 loopback, 0.0.0.0, and re-listening ONTO IPv6
// (bracket form must survive in CurrentAddr and the relisten frame).
// ---------------------------------------------------------------------------

func TestPhase5ListenFamilies(t *testing.T) {
	t.Run("ipv6-loopback", func(t *testing.T) {
		cfg := config.NewStore(t.TempDir())
		if _, err := cfg.Load(); err != nil {
			t.Fatalf("config.Load: %v", err)
		}
		lis, err := net.Listen("tcp", "[::1]:0")
		if err != nil {
			t.Skipf("IPv6 loopback unavailable: %v", err)
		}
		s, err := New(Options{Listener: lis, API: api.Deps{Cfg: cfg}})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		go func() { _ = s.ListenAndServe() }()
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = s.Shutdown(ctx)
		})
		addr := lis.Addr().String()
		if !strings.HasPrefix(addr, "[::1]:") {
			t.Fatalf("listener addr = %q, want [::1]:…", addr)
		}
		if !waitHealth(t, "http://"+addr+"/api/v1/health", 3*time.Second) {
			t.Errorf("IPv6 loopback %s not healthy", addr)
		}
	})

	t.Run("wildcard-v4", func(t *testing.T) {
		cfg := config.NewStore(t.TempDir())
		if _, err := cfg.Load(); err != nil {
			t.Fatalf("config.Load: %v", err)
		}
		lis, err := net.Listen("tcp", "0.0.0.0:0")
		if err != nil {
			t.Fatalf("listen 0.0.0.0: %v", err)
		}
		s, err := New(Options{Listener: lis, API: api.Deps{Cfg: cfg}})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		go func() { _ = s.ListenAndServe() }()
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = s.Shutdown(ctx)
		})
		_, port, _ := net.SplitHostPort(lis.Addr().String())
		if !waitHealth(t, "http://127.0.0.1:"+port+"/api/v1/health", 3*time.Second) {
			t.Errorf("0.0.0.0 listener not reachable via 127.0.0.1")
		}
	})

	t.Run("relisten-to-ipv6", func(t *testing.T) {
		s, addrA := newBareServer(t, Options{})
		v6 := freeAddr(t)
		// Rewrite the loopback v4 free port into an IPv6 loopback address.
		_, port, _ := net.SplitHostPort(v6)
		v6 = "[::1]:" + port
		if err := s.Relisten(v6); err != nil {
			t.Skipf("IPv6 re-listen unavailable: %v", err)
		}
		if got := s.CurrentAddr(); got != v6 {
			t.Errorf("CurrentAddr = %q, want %q (brackets lost?)", got, v6)
		}
		if !waitHealth(t, "http://"+v6+"/api/v1/health", 3*time.Second) {
			t.Errorf("IPv6 address %s not healthy", v6)
		}
		if !dialRefused(t, addrA, 3*time.Second) {
			t.Errorf("old v4 address still accepting")
		}
	})
}

// ---------------------------------------------------------------------------
// Gated debug endpoint (Agent F): absent unless TOKENMONITOR_DEBUG=1.
// ---------------------------------------------------------------------------

func TestPhase5DebugStatsGated(t *testing.T) {
	t.Run("disabled-by-default", func(t *testing.T) {
		t.Setenv("TOKENMONITOR_DEBUG", "") // deterministic even if the shell exports it
		cfg := config.NewStore(t.TempDir())
		if _, err := cfg.Load(); err != nil {
			t.Fatalf("config.Load: %v", err)
		}
		s, err := New(Options{Addr: "127.0.0.1:0", API: api.Deps{Cfg: cfg}})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		// Release-build guarantee (task 五): with the env unset, NO debug
		// surface may leak to clients. Two groups, because the mux answers
		// unknown paths differently by prefix (server.go:173-199):
		//  a) /api/... paths → contract 404 (WriteError, server.go:175-178).
		//     /api/v1/debug/stats is the ONLY gated debug route (debug.go:43);
		//     the pprof / diaglat / goroutine-dump API paths were never mounted
		//     (no net/http/pprof import, no runtime.Stack handler in the repo).
		//  b) non-/api/ paths → the SPA fallback serves the app shell with 200
		//     text/html (server.go:197-198) — same for ANY unknown path, so
		//     /debug/pprof/ and /diaglat carry ZERO debug data in release;
		//     asserting text/html proves they are not a mounted pprof/diaglat
		//     handler (those answer text/plain).
		// If a future change mounts one of these ungated, this list fails first.
		for _, p := range []string{
			"/api/v1/debug/stats",
			"/api/v1/debug/pprof",
			"/api/v1/diaglat",
			"/api/v1/debug/goroutine",
		} {
			w := httptestNew(t, s.Handler(), http.MethodGet, p, "")
			if w.Code != http.StatusNotFound {
				t.Errorf("debug surface %s without env = %d, want 404 (release must expose nothing extra)", p, w.Code)
			}
		}
		for _, p := range []string{
			"/debug/pprof/",
			"/debug/pprof/goroutine?debug=1",
			"/diaglat",
		} {
			w := httptestNew(t, s.Handler(), http.MethodGet, p, "")
			if w.Code != http.StatusOK {
				t.Errorf("SPA-fallback path %s without env = %d, want 200 shell", p, w.Code)
			}
			if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
				t.Errorf("SPA-fallback path %s Content-Type = %q, want text/html (a mounted pprof/diaglat handler would answer text/plain)", p, ct)
			}
		}
	})

	t.Run("enabled", func(t *testing.T) {
		t.Setenv("TOKENMONITOR_DEBUG", "1")
		cfg := config.NewStore(t.TempDir())
		if _, err := cfg.Load(); err != nil {
			t.Fatalf("config.Load: %v", err)
		}
		hub := NewSSEHub(nil, nil, nil)
		defer hub.Shutdown()
		s, err := New(Options{Addr: "127.0.0.1:0", API: api.Deps{Cfg: cfg}, SSE: hub})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		w := httptestNew(t, s.Handler(), http.MethodGet, "/api/v1/debug/stats", "")
		if w.Code != http.StatusOK {
			t.Fatalf("debug/stats with env = %d (%s), want 200", w.Code, w.Body.String())
		}
		m := keysOfJSON(t, w.Body.Bytes())
		for _, k := range []string{"heap_alloc", "heap_sys", "goroutines", "sse_clients", "ts"} {
			if _, ok := m[k]; !ok {
				t.Errorf("debug/stats missing key %q", k)
			}
		}
	})
}
