package app

// NVML lifecycle stress (0xc0000005 deep dive): interleaves the three paths
// that race the process-global NVML driver on the REAL production stack:
//
//   - POST /api/v1/system/reinit → hub.ReinitHardware → hw.Reinit
//     (gpu.Shutdown→Init under tickMu, identity re-read, immediate sample)
//   - demo↔real PUT → ensureHardware: Stop+discard (NVML release) /
//     create+Start (NVML acquire) under hwMu
//   - per-iteration reinit fire, alternating direction:
//       even i (real→demo): reinit fired BEFORE the PUT, racing the teardown
//         — the dangerous 0xc0000005 direction (native calls / Reinit's
//         Shutdown→Init overlapping Stop's Release).
//       odd i (demo→real): reinit fired AFTER the PUT, racing the sampler's
//         Tick on the fresh collector — the crash-dump direction (in-flight
//         sample vs Reinit's Shutdown→Init).
//
// Every reinit answer is asserted strictly (no tolerance window needed):
// the handler's ok=false no-op (config flipped to real, hub hardware not
// registered yet — putSettings applies config at handlers.go:1123 but only
// registers the provider at :1193) exists ONLY in the demo→real direction,
// and this test never fires a reinit inside that window.
//
// Invariants:
//   - every request answers 200; every real-view reinit answers ok=true
//   - NVML lifecycle refcount: EXACTLY 1 while the hardware collector is
//     registered, 0 in demo (Stop is synchronous → deterministic right after
//     the PUT), 0 after shutdownStack — no leak, no double shutdown, no
//     orphan ref pinning the driver after exit
//   - hub stays alive, goroutine drift stays flat.
//
// Skips cleanly when the NVML DLL / driver is unavailable (requireNVMLApp);
// pure-logic coverage lives in internal/collector/hardware (mock provider).

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"tokenmonitor/internal/collector/hardware/nvml"
	"tokenmonitor/internal/model"
)

// requireNVMLApp skips the test when NVML is unavailable (no DLL found, or the
// driver refuses to initialize — e.g. a GPU-less VM). The probe drives the
// global lifecycle 0→1→0 once (a real nvmlInit/nvmlShutdown cycle), so the
// test itself still starts from a clean refcount.
//
// Environment gates (same contract as the hardware package's requireNVML):
// TM_NO_GPU=1 forces the skip path (simulated GPU-less host);
// TM_REQUIRE_GPU=1 turns a missing NVML into a failure instead of a skip.
func requireNVMLApp(t *testing.T) {
	t.Helper()
	if os.Getenv("TM_NO_GPU") == "1" {
		t.Skip("TM_NO_GPU=1: real-NVML stress skipped by request (simulated GPU-less host)")
	}
	requireGPU := os.Getenv("TM_REQUIRE_GPU") == "1"
	if _, err := nvml.FindDLL(); err != nil {
		if requireGPU {
			t.Fatalf("TM_REQUIRE_GPU=1 but NVML DLL not found: %v", err)
		}
		t.Skipf("NVML DLL not found (%v) — skipping real-NVML stress", err)
	}
	if _, err := nvml.Acquire(); err != nil {
		if requireGPU {
			t.Fatalf("TM_REQUIRE_GPU=1 but NVML init probe failed: %v", err)
		}
		t.Skipf("NVML init probe failed (%v) — skipping real-NVML stress", err)
	}
	if err := nvml.Release(); err != nil {
		t.Errorf("NVML release probe: %v", err)
	}
}

// reinitNow POSTs /api/v1/system/reinit through the REAL handler and decodes
// the {demo_mode, ok, status} contract (freeze §D11). Uses t.Errorf only, so
// it is safe to call from async goroutines.
func reinitNow(t *testing.T, env *stressEnv) (code int, demoMode, ok, hasStatus bool) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/system/reinit", strings.NewReader(""))
	req.RemoteAddr = "127.0.0.1:54321" // loopback → full write permission
	rec := httptest.NewRecorder()
	env.st.srv.Handler().ServeHTTP(rec, req)
	code = rec.Code
	if code != http.StatusOK {
		return code, false, false, false
	}
	var resp struct {
		DemoMode bool                `json:"demo_mode"`
		OK       bool                `json:"ok"`
		Status   *model.SystemStatus `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Errorf("decode reinit response: %v (body=%s)", err, rec.Body.String())
		return code, false, false, false
	}
	return code, resp.DemoMode, resp.OK, resp.Status != nil
}

// waitForNVMLRefs polls the global lifecycle refcount until it equals want
// (the first Tick's NVML Init runs on the collector's goroutine, so a
// demo→real toggle settles asynchronously) or the timeout expires.
func waitForNVMLRefs(t *testing.T, want int, timeout time.Duration) int {
	t.Helper()
	deadline := time.Now().Add(timeout)
	got := nvml.Refs()
	for got != want && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
		got = nvml.Refs()
	}
	return got
}

// TestStressNVMLReinitAndDemoToggle is the NVML-specific companion to
// TestStressHotReload_Mixed: it hammers the reinit endpoint and the demo
// toggle AGAINST EACH OTHER in both directions, which is the interleaving
// family behind the 0xc0000005 access violations.
func TestStressNVMLReinitAndDemoToggle(t *testing.T) {
	requireNVMLApp(t)
	env := newStressEnv(t)
	time.Sleep(300 * time.Millisecond) // let the first hardware ticks land
	base := goroutines()

	// Default config = REAL mode → hardware collector registered, holding
	// EXACTLY ONE reference on the process-global NVML lifecycle.
	if !env.st.hardwareRunning() {
		t.Fatalf("hardware collector not registered at start (default config is REAL mode)")
	}
	if got := waitForNVMLRefs(t, 1, 3*time.Second); got != 1 {
		t.Fatalf("NVML lifecycle refs = %d at start, want exactly 1 (single owner)", got)
	}

	const iters = 24 // even count → the loop ends back in REAL mode
	for i := range iters {
		toDemo := i%2 == 0 // start REAL: even flips go demo, odd back to real

		// Even iterations: fire an ASYNC reinit that races the PUT below —
		// ReinitHardware (Shutdown→Init under tickMu) vs ensureHardware's
		// Stop (join sampler → drain tickMu → Release). Stop drains tickMu
		// before its Shutdown and a Reinit entering afterwards sees
		// running==false and no-ops, so the lifecycle ref can never be
		// re-acquired behind Stop's back and no native call is in flight when
		// the final Release runs.
		var raceCode int
		var raceDemo, raceOK bool
		var raceWg sync.WaitGroup
		raceDone := make(chan struct{}, 1)
		if toDemo {
			raceWg.Add(1)
			go func() {
				defer raceWg.Done()
				raceCode, raceDemo, raceOK, _ = reinitNow(t, env)
				raceDone <- struct{}{}
			}()
		}

		// Toggle demo mode: real→demo Stops the collector + releases the
		// lifecycle ref; demo→real creates a FRESH provider + collector and
		// re-acquires (app.go keeps at most ONE hardware collector).
		env.put(t, model.SettingsPatch{DemoMode: &toDemo})
		if s, code, note := env.last(); code != http.StatusOK {
			t.Fatalf("iteration %d: settings status %d (%s)", i, code, note)
		} else if s.DemoMode != toDemo {
			t.Fatalf("iteration %d: demo mode %v, want %v", i, s.DemoMode, toDemo)
		}

		// ensureHardware settled synchronously inside the PUT.
		// real→demo: Stop() is fully synchronous (joins the sampler, drains
		// tickMu, releases) → refs MUST be exactly 0 the moment the PUT
		// returns — any racing Reinit either finished before Stop's tickMu
		// section (its Init is then followed by Stop's Release) or sees
		// running==false and no-ops. Never 2: only one collector exists.
		// demo→real: the first Tick's Init lands on the collector's
		// goroutine → poll for the ref.
		if toDemo {
			if got := nvml.Refs(); got != 0 {
				t.Errorf("iteration %d: NVML refs = %d right after real→demo, want 0", i, got)
			}
		} else if got := waitForNVMLRefs(t, 1, 3*time.Second); got != 1 {
			t.Errorf("iteration %d: NVML refs = %d after demo→real, want 1", i, got)
		}

		if toDemo {
			// Audit the racing reinit. BOTH config views must answer ok=true:
			// pre-flip real (hardware registered → real Reinit path) or
			// post-flip demo (handler short-circuits before touching the hub).
			// The ok=false no-op window (config real + hub hardware nil) only
			// exists in the demo→real direction, which never races here.
			<-raceDone
			raceWg.Wait()
			if raceCode != http.StatusOK {
				t.Errorf("iteration %d: racing reinit status %d", i, raceCode)
			} else if !raceOK {
				t.Errorf("iteration %d: racing reinit (demo_mode=%v) answered ok=false", i, raceDemo)
			}
		} else {
			// Odd iterations: QUIET reinit on the settled real collector —
			// deterministic view (demo_mode=false, hardware registered),
			// still racing the sampler goroutine's Tick under tickMu.
			code, demoMode, ok, hasStatus := reinitNow(t, env)
			if code != http.StatusOK || demoMode || !ok || !hasStatus {
				t.Errorf("iteration %d: quiet reinit: code=%d demo_mode=%v ok=%v status=%v",
					i, code, demoMode, ok, hasStatus)
			}
			if got := waitForNVMLRefs(t, 1, time.Second); got != 1 {
				t.Errorf("iteration %d: NVML refs = %d after reinit, want 1", i, got)
			}
		}
		time.Sleep(40 * time.Millisecond) // let the new collector tick
	}

	// Settle in REAL mode (even flip count): one final strict reinit.
	code, demoMode, ok, hasStatus := reinitNow(t, env)
	if code != http.StatusOK || demoMode || !ok || !hasStatus {
		t.Errorf("final reinit: code=%d demo_mode=%v ok=%v status=%v", code, demoMode, ok, hasStatus)
	}

	// Final state: real mode, one lifecycle ref, hub alive, no goroutine leak.
	if got := waitForNVMLRefs(t, 1, time.Second); got != 1 {
		t.Errorf("NVML refs = %d after stress, want 1 (real mode, single owner)", got)
	}
	if !env.st.hardwareRunning() {
		t.Errorf("hardware collector not running in final real mode")
	}
	if !env.st.hub.Running() {
		t.Errorf("hub not running after NVML stress (loop died?)")
	}
	if delta := goroutines() - base; delta > 8 || delta < -8 {
		t.Errorf("goroutine drift after NVML stress: %+d (base %d, now %d)", delta, base, goroutines())
	}

	// Program-exit ordering: shutdownStack releases the LAST ref (cancel → hub
	// stop → hardware Stop → NVML release). Cleanup runs LIFO: this fires
	// BEFORE env.close, and shutdownStack is idempotent (env.close runs it
	// again harmlessly). Refs must land on 0 — no leaked ref, no double
	// shutdown (a second Release below the zero point would be a bug).
	t.Cleanup(func() {
		shutdownStack(env.st)
		if got := nvml.Refs(); got != 0 {
			t.Errorf("NVML refs = %d after shutdownStack, want 0 (leaked ref / double-shutdown?)", got)
		}
	})
}
