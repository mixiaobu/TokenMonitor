// Phase 5 task 3: HTTP endpoint latency benchmark.
//
// Measures P50/P95/P99/max/failures for the nine contract endpoints at
// concurrency K=1/3/5 against a REAL TCP server (httptest.NewServer over the
// production mux), separating COLD (first 25 samples — lazy caches, first
// SQLite page-ins) from HOT (steady state). Also:
//   - asserts /api/v1/engine/throughput?window=1h stays size-bounded (the
//     "no repeating 1h history per second" rule), and
//   - if the real monitoring app is running on :9191 (phase-4 binary),
//     re-measures the same endpoints there for a before/after comparison.
//
// Targets (phase-5 plan, engineering goals not hard asserts except the size
// bound): health P95<30ms, overview/engine-status/system/system-history
// P95<100ms, usage-summary/settings P95<150ms, paginated usage P95<200ms.
package api

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sort"
	"sync"
	"testing"
	"time"
)

type benchStats struct {
	samples  int
	failures int
	p50      time.Duration
	p95      time.Duration
	p99      time.Duration
	max      time.Duration
}

func (b benchStats) String() string {
	return fmt.Sprintf("n=%d fail=%d P50=%v P95=%v P99=%v max=%v",
		b.samples, b.failures, b.p50.Round(10*time.Microsecond),
		b.p95.Round(10*time.Microsecond), b.p99.Round(10*time.Microsecond),
		b.max.Round(10*time.Microsecond))
}

func pctile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(math.Ceil(p*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

// runBench fires `total` GETs through `concurrency` workers and returns the
// latency distribution. Any non-200 or transport error counts as a failure
// and is excluded from the latency percentiles (recorded separately).
func runBench(client *http.Client, url string, total, concurrency int) benchStats {
	if concurrency > total {
		concurrency = total
	}
	per := total / concurrency
	var mu sync.Mutex
	var durs []time.Duration
	failures := 0
	var wg sync.WaitGroup
	for w := 0; w < concurrency; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			local := make([]time.Duration, 0, per)
			localFail := 0
			for i := 0; i < per; i++ {
				start := time.Now()
				resp, err := client.Get(url)
				dur := time.Since(start)
				if err != nil {
					localFail++
					continue
				}
				_, _ = io.ReadAll(resp.Body) // drain for keep-alive reuse
				resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					localFail++
					continue
				}
				local = append(local, dur)
			}
			mu.Lock()
			durs = append(durs, local...)
			failures += localFail
			mu.Unlock()
		}()
	}
	wg.Wait()
	sort.Slice(durs, func(i, j int) bool { return durs[i] < durs[j] })
	return benchStats{
		samples:  len(durs),
		failures: failures,
		p50:      pctile(durs, 0.50),
		p95:      pctile(durs, 0.95),
		p99:      pctile(durs, 0.99),
		max:      pctile(durs, 1.00),
	}
}

var benchTargets = map[string]time.Duration{
	"/api/v1/health":        30 * time.Millisecond,
	"/api/v1/overview":      100 * time.Millisecond,
	"/api/v1/engine/status": 100 * time.Millisecond,
	"/api/v1/system":        100 * time.Millisecond,
	"/api/v1/system/history?metric=gpu_util&window=15m": 100 * time.Millisecond,
	"/api/v1/usage/summary?range=7d":                    150 * time.Millisecond,
	"/api/v1/usage/daily":                               200 * time.Millisecond,
	"/api/v1/usage/requests":                            200 * time.Millisecond,
	"/api/v1/settings":                                  150 * time.Millisecond,
}

func TestPhase5HTTPBenchmark(t *testing.T) {
	if testing.Short() {
		t.Skip("phase-5 HTTP benchmark: rerun without -short")
	}
	env := newTestEnv(t)
	srv := httptest.NewServer(env.mux)
	defer srv.Close()
	client := &http.Client{Timeout: 15 * time.Second}

	goroutinesBefore := runtime.NumGoroutine()
	var violations int

	for _, ep := range endpointsBench {
		url := srv.URL + ep
		cold := runBench(client, url, 25, 1)
		hot1 := runBench(client, url, 200, 1)
		hot3 := runBench(client, url, 150, 3)
		hot5 := runBench(client, url, 150, 5)

		t.Logf("BENCH %s", ep)
		t.Logf("  cold(K=1)  %s", cold)
		t.Logf("  hot (K=1)  %s", hot1)
		t.Logf("  hot (K=3)  %s", hot3)
		t.Logf("  hot (K=5)  %s", hot5)

		target := benchTargets[ep]
		if target > 0 {
			status := "PASS"
			if hot1.p95 > target {
				status = "MISS"
				violations++
			}
			t.Logf("  target P95<%v: %s (hot K=1 P95=%v, margin %.1fx)",
				target, status, hot1.p95.Round(10*time.Microsecond),
				math.Max(float64(target), 1)/math.Max(float64(hot1.p95), 1))
		}
	}

	// Size-bound check: the throughput event must NOT grow with the window's
	// point count over time — a fixed 60-point window stays flat.
	w := env.do(t, http.MethodGet, "/api/v1/engine/throughput?window=1h", loopback, "")
	if w.Code != http.StatusOK {
		t.Fatalf("throughput → %d", w.Code)
	}
	size := len(w.Body.Bytes())
	t.Logf("SIZE /api/v1/engine/throughput?window=1h body = %d bytes (fixed-window bound)", size)
	if size > 256*1024 {
		t.Errorf("throughput body = %d bytes, exceeds 256KiB bound", size)
	}

	grow := runtime.NumGoroutine() - goroutinesBefore
	t.Logf("GOROUTINES before=%d after=%d (growth=%d)", goroutinesBefore, runtime.NumGoroutine(), grow)
	if grow > 50 {
		t.Errorf("goroutine growth %d during benchmark suggests a leak", grow)
	}

	if violations > 0 {
		t.Logf("NOTE: %d endpoint(s) missed their P95 engineering target (reported, not fatal for cold runs)", violations)
	}

	// Comparison against the real app on :9191 (phase-4 binary, real data).
	// Bounded on purpose: a stalled real app (transient SQLite write-lock
	// contention with the live collector was observed once) must not hang the
	// suite — 2s per-request timeout, 20 samples, 90s wall-clock budget for
	// the whole section, remaining endpoints skipped when the budget runs out.
	if realAppReachable(client) {
		t.Logf("REALAPP comparison vs http://127.0.0.1:9191 (phase-4 binary, real DB):")
		realClient := &http.Client{Timeout: 2 * time.Second}
		deadline := time.Now().Add(90 * time.Second)
		for _, ep := range endpointsBench {
			if time.Now().After(deadline) {
				t.Logf("  REALAPP: 90s budget exhausted — remaining endpoints skipped")
				break
			}
			st := runBench(realClient, "http://127.0.0.1:9191"+ep, 20, 1)
			t.Logf("  REALAPP %s  %s", ep, st)
		}
	} else {
		t.Logf("REALAPP comparison skipped: nothing listening on 127.0.0.1:9191")
	}
}

var endpointsBench = []string{
	"/api/v1/health",
	"/api/v1/overview",
	"/api/v1/engine/status",
	"/api/v1/system",
	"/api/v1/system/history?metric=gpu_util&window=15m",
	"/api/v1/usage/summary?range=7d",
	"/api/v1/usage/daily",
	"/api/v1/usage/requests",
	"/api/v1/settings",
}

func realAppReachable(client *http.Client) bool {
	probe := &http.Client{Timeout: 400 * time.Millisecond}
	resp, err := probe.Get("http://127.0.0.1:9191/api/v1/health")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return resp.StatusCode == http.StatusOK
}

// NOTE: the stream-level size-bound test moved to internal/server
// (phase5_sse_test.go TestPhase5StreamSizeBound): it needs the REAL
// /api/v1/events route + SSE hub, which only server.New wires (the api
// package cannot import server — import cycle — and newTestEnv registers
// neither the route nor a SettingsNotifier, so the old in-api version was
// silently vacuous: the GET 404'd and only the 200-PUT loop ran, each PUT
// paying a full RefreshNetwork ≈1.4s on an 11-adapter machine → 4min hang).
