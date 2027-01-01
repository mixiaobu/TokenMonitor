// Gated debug endpoint: GET /api/v1/debug/stats exposes runtime memory /
// goroutine / SSE-client counters that are otherwise only inferable from log
// strings.
//
// Release default (contract R3 §6): TWO independent gates —
//   - TOKENMONITOR_DEBUG=1 controls REGISTRATION (production binaries ship
//     without it, the path does not exist at all);
//   - the loopback gate controls ACCESS: even when registered, remote
//     callers get 403 forbidden_remote (this machine's counters are the
//     only meaningful reading).
package server

import (
	"net/http"
	"os"
	"runtime"
	"time"

	"tokenmonitor/internal/api"
)

// debugStatsEnv gates the endpoint: the route is registered ONLY when this
// environment variable equals "1" (checked once, at server.New). Production
// binaries ship without it set, so the path does not exist at all — an
// unknown /api/ path answers the contract 404 shape, which is the intended
// "not exposed" behavior (no debug surface in release builds).
const debugStatsEnv = "TOKENMONITOR_DEBUG"

// registerDebug mounts the gated debug routes on mux. Called from New;
// no-op unless TOKENMONITOR_DEBUG=1.
//
// Payload (all integers, bytes unless noted):
//
//	heap_alloc  — runtime.MemStats.HeapAlloc (live heap bytes)
//	heap_sys    — runtime.MemStats.HeapSys   (heap bytes obtained from OS)
//	goroutines  — runtime.NumGoroutine()
//	sse_clients — SSEHub.ClientCount() (live /api/v1/events connections)
//	ts          — response time, unix ms
//
// Optional follow-up: per-tick collector success/failure counters are NOT
// included — Collector.Tick(now) []Event has no error channel, so the hub
// cannot observe failures. Suggested home: a monotonic counter pair inside
// CollectorHub's tick loop (collector.go) plus an optional DebugStats()
// provider interface the collectors implement; this handler would then
// aggregate it via an interface assertion.
func registerDebug(mux *http.ServeMux, hub *SSEHub) {
	if os.Getenv(debugStatsEnv) != "1" {
		return
	}
	mux.HandleFunc("GET /api/v1/debug/stats", func(w http.ResponseWriter, r *http.Request) {
		if !requireLoopbackDebug(w, r) {
			return
		}
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		clients := 0
		if hub != nil {
			clients = hub.ClientCount()
		}
		api.WriteJSON(w, http.StatusOK, map[string]any{
			"heap_alloc":  ms.HeapAlloc,
			"heap_sys":    ms.HeapSys,
			"goroutines":  runtime.NumGoroutine(),
			"sse_clients": clients,
			"ts":          time.Now().UnixMilli(),
		})
	})
}
