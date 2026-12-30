// Fake Basalt engine for the collector-level test suite (Agent F).
//
// An httptest.Server that serves the contract §2 measured endpoint shapes with
// fully synthetic fixtures (see fixtures_test.go) and supports injecting every
// failure mode the contract §4 requires the collector to survive:
//
//   - forced status codes (401/403/404/500) per endpoint,
//   - raw bodies with wrong content types (HTML, invalid JSON),
//   - artificial delays (client timeouts),
//   - connection resets ("engine down"),
//   - API-key enforcement per §2/§3.18 (Bearer / x-api-key; /health exempt),
//   - engine restart / counter reset / type corruption on live state.
//
// It also records every request path so tests can assert the privacy red
// line: the collector must NEVER request /status (contract §2 隐私红线 — its
// tail carries live thinking content). /api/monitor IS requested (Phase 3.5
// channel B detail source) but leaks no content to SSE/logs.
//
// NOTE: this fake engine never binds the real engine port; tests run entirely
// against httptest (red line: 严禁访问 http://127.0.0.1:9091).

package basalt

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeEngine is a controllable stand-in for the Basalt engine's HTTP surface.
type fakeEngine struct {
	mu  sync.Mutex
	srv *httptest.Server

	// Live documents served by the endpoints (nil → serve the default fixture).
	metrics    map[string]any
	slots      []any
	models     map[string]any
	props      map[string]any
	health     map[string]any
	v1Status   map[string]any
	metricsRaw []byte // when non-nil, /metrics serves these exact bytes
	metricsCT  string // content type for metricsRaw ("" → application/json)

	// Failure injection.
	forcedStatus map[string]int    // endpoint path → forced status code
	rawBodies    map[string][]byte // endpoint path → raw body override
	rawCT        map[string]string // endpoint path → content type override
	delay        map[string]time.Duration
	delayAll     time.Duration // applied to every endpoint (0 = off)
	down         bool          // reset every connection (engine "offline")
	authKey      string        // when non-empty, protect endpoints per §3.18

	// Request log for assertions (paths in order, query stripped).
	requestLog []string
	// hits counts requests per path (for polling-frequency assertions).
	hits map[string]int
	// recordTimes logs the arrival time of every request per path (for
	// backoff-cadence assertions, scenario 12).
	recordTimes map[string][]time.Time
	// Concurrency tracking for single-flight assertions (scenario 26):
	// how many requests are in flight simultaneously, and the observed max.
	inflight    int
	maxInflight int

	// Phase 3.5 channel B: /api/monitor deque. monitorRecords==nil → the
	// engine has no list capability → 404 (the historical behavior the
	// pre-channel-B tests relied on). A non-nil slice → serve the list /
	// detail views; SetMonitorRecords seeds it.
	monitorRecords  []map[string]any
	monitorInFlight int
	monitorCapacity int
	// monitorContent404IDs forces the ?id= content view to 404 for the listed
	// ids even when the record is present in the deque (simulates a content
	// buffer that was never retained / already evicted). Exercises the
	// collector's 404-tolerant content path (row stands, content absent).
	monitorContent404IDs map[string]bool
}

// newFakeEngine starts a fake engine serving the default idle fixtures.
// t.Cleanup closes it.
func newFakeEngine(t *testing.T) *fakeEngine {
	t.Helper()
	fe := &fakeEngine{
		forcedStatus: map[string]int{},
		rawBodies:    map[string][]byte{},
		rawCT:        map[string]string{},
		delay:        map[string]time.Duration{},
		hits:         map[string]int{},
		recordTimes:  map[string][]time.Time{},

		monitorCapacity: 100,
	}
	fe.srv = httptest.NewServer(http.HandlerFunc(fe.handle))
	t.Cleanup(fe.srv.Close)
	return fe
}

// SetMonitorRecords seeds the /api/monitor deque (newest-first order is the
// caller's responsibility; the fake serves the slice as-is). A non-nil slice
// flips the fake into list-capable mode (capacity defaults to 100 unless a
// prior call set it). inFlight sets the envelope's in_flight count.
func (fe *fakeEngine) SetMonitorRecords(records []map[string]any, inFlight int) {
	fe.mu.Lock()
	defer fe.mu.Unlock()
	fe.monitorRecords = records
	fe.monitorInFlight = inFlight
	if fe.monitorCapacity <= 0 {
		fe.monitorCapacity = 100
	}
}

// SetMonitorCapacity overrides the advertised deque capacity (capability
// detection: capacity<12 → still list-capable but flagged).
func (fe *fakeEngine) SetMonitorCapacity(n int) {
	fe.mu.Lock()
	defer fe.mu.Unlock()
	fe.monitorCapacity = n
}

// SetMonitorContent404 forces the ?id= content view to 404 for the given ids
// even when the record is present in the deque (content buffer never retained /
// already evicted). Exercises the collector's 404-tolerant content path.
func (fe *fakeEngine) SetMonitorContent404(ids ...string) {
	fe.mu.Lock()
	defer fe.mu.Unlock()
	if fe.monitorContent404IDs == nil {
		fe.monitorContent404IDs = map[string]bool{}
	}
	for _, id := range ids {
		fe.monitorContent404IDs[id] = true
	}
}

// URL is the fake engine base URL (pass to the collector as engine.base_url).
func (fe *fakeEngine) URL() string { return fe.srv.URL }

// ---------------------------------------------------------------------------
// State mutation helpers (call between collector ticks)
// ---------------------------------------------------------------------------

// SetMetrics replaces the whole /metrics document.
func (fe *fakeEngine) SetMetrics(doc map[string]any) {
	fe.mu.Lock()
	defer fe.mu.Unlock()
	fe.metrics = doc
	fe.metricsRaw = nil
}

// GetMetrics returns the currently served /metrics document (for assertions on
// what the fake is serving).
func (fe *fakeEngine) GetMetrics() map[string]any {
	fe.mu.Lock()
	defer fe.mu.Unlock()
	if fe.metrics != nil {
		return fe.metrics
	}
	return fe.defaultMetrics()
}

// metricsLocked is GetMetrics for callers that ALREADY hold fe.mu. Calling
// GetMetrics under the lock self-deadlocks (sync.Mutex is not reentrant);
// defaultMetrics is a pure constructor and needs no lock.
//
// Returns a DEEP COPY of the live document so callers can mutate it freely
// without racing the HTTP server goroutine: handle() snapshots `metrics :=
// fe.metrics` under fe.mu but only json.Marshal's it AFTER releasing the lock
// (fakeengine_test.go:473/549), so an in-place mutation by a mutator running
// concurrently would be a data race on the shared map (caught by -race in
// TestScenario30: AddCompletedRequest writes vs writeJSON reads). Copy-on-write
// keeps the published map immutable; mutators reassign fe.metrics instead.
func (fe *fakeEngine) metricsLocked() map[string]any {
	if fe.metrics != nil {
		return deepCopyMetricsDoc(fe.metrics)
	}
	return fe.defaultMetrics()
}

// deepCopyMetricsDoc recursively copies the JSON-shaped document (map[string]any
// / []any / scalars) so no nested map or slice is shared with the source.
func deepCopyMetricsDoc(v any) map[string]any {
	src, _ := v.(map[string]any)
	dst := make(map[string]any, len(src))
	for k, val := range src {
		dst[k] = deepCopyMetricsValue(val)
	}
	return dst
}

func deepCopyMetricsValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		return deepCopyMetricsDoc(t)
	case []any:
		s := make([]any, len(t))
		for i, e := range t {
			s[i] = deepCopyMetricsValue(e)
		}
		return s
	default:
		return v
	}
}

// SetSlots replaces the /slots array.
func (fe *fakeEngine) SetSlots(rows []any) {
	fe.mu.Lock()
	defer fe.mu.Unlock()
	fe.slots = rows
}

// SetV1Status replaces the /v1/status document.
func (fe *fakeEngine) SetV1Status(doc map[string]any) {
	fe.mu.Lock()
	defer fe.mu.Unlock()
	fe.v1Status = doc
}

// SetRawMetrics serves raw bytes for /metrics with the given content type
// (scenario 21 invalid JSON, 22 HTML).
func (fe *fakeEngine) SetRawMetrics(body []byte, contentType string) {
	fe.mu.Lock()
	defer fe.mu.Unlock()
	fe.metricsRaw = body
	fe.metricsCT = contentType
}

// ClearRawMetrics restores JSON serving for /metrics.
func (fe *fakeEngine) ClearRawMetrics() {
	fe.mu.Lock()
	defer fe.mu.Unlock()
	fe.metricsRaw = nil
	fe.metricsCT = ""
}

// ForceStatus makes one endpoint return the given status code (0 clears).
func (fe *fakeEngine) ForceStatus(path string, code int) {
	fe.mu.Lock()
	defer fe.mu.Unlock()
	if code == 0 {
		delete(fe.forcedStatus, path)
		return
	}
	fe.forcedStatus[path] = code
}

// ForceRawBody makes one endpoint return raw bytes with a content type.
func (fe *fakeEngine) ForceRawBody(path string, body []byte, contentType string) {
	fe.mu.Lock()
	defer fe.mu.Unlock()
	fe.rawBodies[path] = body
	fe.rawCT[path] = contentType
}

// SetDelay makes one endpoint block for d before answering (scenario 20).
func (fe *fakeEngine) SetDelay(path string, d time.Duration) {
	fe.mu.Lock()
	defer fe.mu.Unlock()
	if d == 0 {
		delete(fe.delay, path)
		return
	}
	fe.delay[path] = d
}

// SetDelayAll applies a delay to every endpoint.
func (fe *fakeEngine) SetDelayAll(d time.Duration) {
	fe.mu.Lock()
	defer fe.mu.Unlock()
	fe.delayAll = d
}

// SetDown toggles connection-reset behavior for every endpoint (scenario 11:
// engine offline / connection refused).
func (fe *fakeEngine) SetDown(down bool) {
	fe.mu.Lock()
	defer fe.mu.Unlock()
	fe.down = down
}

// SetAuthKey turns on §3.18 API-key enforcement with the given key.
func (fe *fakeEngine) SetAuthKey(key string) {
	fe.mu.Lock()
	defer fe.mu.Unlock()
	fe.authKey = key
}

// RequestPaths returns a copy of the request log (paths, in order).
func (fe *fakeEngine) RequestPaths() []string {
	fe.mu.Lock()
	defer fe.mu.Unlock()
	out := make([]string, len(fe.requestLog))
	copy(out, fe.requestLog)
	return out
}

// Hits returns how many times the given endpoint path was requested.
func (fe *fakeEngine) Hits(path string) int {
	fe.mu.Lock()
	defer fe.mu.Unlock()
	return fe.hits[path]
}

// HitsAt returns the arrival times of every request to the given path (for
// backoff-cadence assertions).
func (fe *fakeEngine) HitsAt(path string) []time.Time {
	fe.mu.Lock()
	defer fe.mu.Unlock()
	out := make([]time.Time, len(fe.recordTimes[path]))
	copy(out, fe.recordTimes[path])
	return out
}

// MaxInflight returns the maximum number of simultaneously in-flight requests
// observed since the last ResetHits (single-flight assertion, scenario 26).
func (fe *fakeEngine) MaxInflight() int {
	fe.mu.Lock()
	defer fe.mu.Unlock()
	return fe.maxInflight
}

// ResetHits zeroes the hit counters (for per-window frequency assertions).
func (fe *fakeEngine) ResetHits() {
	fe.mu.Lock()
	defer fe.mu.Unlock()
	fe.hits = map[string]int{}
	fe.requestLog = nil
	fe.recordTimes = map[string][]time.Time{}
	fe.inflight = 0
	fe.maxInflight = 0
}

// ---------------------------------------------------------------------------
// Engine lifecycle simulation (restart / reset / corruption)
// ---------------------------------------------------------------------------

// Restart simulates a server-process restart (§2 引擎重启): started/since jump
// to the new epoch, requests[] clears, request ids restart at r_0001, but
// totals.prompt/reused/written PERSIST via the engine's archive (§3.8: totals
// survive restarts; only requests_done resets). The current document is
// mutated in place (archive merge), never rebuilt from defaults.
func (fe *fakeEngine) Restart(newSince int64) {
	fe.mu.Lock()
	defer fe.mu.Unlock()
	doc := fe.metricsLocked() // preserve archive-persisted counters
	totals, _ := doc["totals"].(map[string]any)
	if totals == nil {
		totals = metricsTotals(newSince, 0, 0, 0, 0)
		doc["totals"] = totals
	}
	totals["since"] = newSince
	totals["requests"] = 0 // requests_done is not persisted (§3.8)
	// prompt/reused/written persist (archive merge) — keep existing values.
	doc["started"] = newSince
	doc["requests"] = []any{}
	engine, _ := doc["engine"].(map[string]any)
	if engine != nil {
		engine["started"] = newSince
		engine["running"] = 0
	}
	fe.metrics = doc
	fe.slots = defaultSlots()
	fe.v1Status = v1StatusDoc(0, 0, 0, nil)
}

// RestartServer simulates a server-process restart where totals.since is KEPT
// at the earliest archived value (§3-8, lead ruling m00200): only the
// top-level `started` anchor moves, since/commit do not. Post-restart rows
// must get a distinct instance id via the started segment — an since+commit-
// only anchor would collide and REPLACE previous-instance history.
func (fe *fakeEngine) RestartServer(newStarted int64) {
	fe.mu.Lock()
	defer fe.mu.Unlock()
	doc := fe.metricsLocked()
	doc["started"] = newStarted
	totals, _ := doc["totals"].(map[string]any)
	if totals != nil {
		totals["requests"] = 0 // requests_done not archived (§3.8)
	}
	doc["requests"] = []any{}
	engine, _ := doc["engine"].(map[string]any)
	if engine != nil {
		engine["started"] = newStarted
		engine["running"] = 0
	}
	fe.metrics = doc
	fe.slots = defaultSlots()
}

// ResetTotals simulates POST /api/totals-reset or a preserved-style restart:
// cumulative counters drop to (near) zero while `since` stays — the collector
// must treat the current value as the new baseline (§4 保留式复位).
func (fe *fakeEngine) ResetTotals(written, prompt, reused int64) {
	fe.mu.Lock()
	defer fe.mu.Unlock()
	doc := fe.metricsLocked()
	totals := doc["totals"].(map[string]any)
	totals["written"] = written
	totals["prompt"] = prompt
	totals["reused"] = reused
	totals["requests"] = 0
	fe.metrics = doc
}

// SetTotals updates just the totals counters (keeps everything else).
func (fe *fakeEngine) SetTotals(written, prompt, reused, requests int64) {
	fe.mu.Lock()
	defer fe.mu.Unlock()
	doc := fe.metricsLocked()
	totals, ok := doc["totals"].(map[string]any)
	if !ok {
		totals = metricsTotals(fixtureEpoch, requests, prompt, reused, written)
		doc["totals"] = totals
	}
	totals["written"] = written
	totals["prompt"] = prompt
	totals["reused"] = reused
	totals["requests"] = requests
	fe.metrics = doc
}

// AddCompletedRequest appends one entry to the requests[] ring (new→old order
// is kept by the engine; the fake prepends) and steps totals accordingly —
// mirroring §2: totals only step on completion.
func (fe *fakeEngine) AddCompletedRequest(entry map[string]any) {
	fe.mu.Lock()
	defer fe.mu.Unlock()
	doc := fe.metricsLocked()
	reqs, _ := doc["requests"].([]any)
	doc["requests"] = append([]any{entry}, reqs...) // newest first, ring cap 12
	if len(doc["requests"].([]any)) > 12 {
		doc["requests"] = doc["requests"].([]any)[:12]
	}
	totals, ok := doc["totals"].(map[string]any)
	if ok {
		asInt := func(v any) int64 {
			switch n := v.(type) {
			case int64:
				return n
			case float64:
				return int64(n)
			case int:
				return int64(n)
			}
			return 0
		}
		totals["requests"] = asInt(totals["requests"]) + 1
		totals["prompt"] = asInt(totals["prompt"]) + asInt(entry["prompt_tokens"])
		totals["reused"] = asInt(totals["reused"]) + asInt(entry["reused"])
		totals["written"] = asInt(totals["written"]) + asInt(entry["output_tokens"])
	}
	fe.metrics = doc
}

// CorruptMetricsField changes a top-level /metrics field to the given value —
// used for scenario 23 (field type change → capability degradation, not total
// failure). path is a dotted key like "totals.requests" or "live.tok_s".
func (fe *fakeEngine) CorruptMetricsField(dotted string, value any) {
	fe.mu.Lock()
	defer fe.mu.Unlock()
	doc := fe.metricsLocked()
	parts := strings.Split(dotted, ".")
	cur := doc
	for i := 0; i < len(parts)-1; i++ {
		next, ok := cur[parts[i]]
		if !ok {
			return
		}
		m, ok := next.(map[string]any)
		if !ok {
			return
		}
		cur = m
	}
	cur[parts[len(parts)-1]] = value
	fe.metrics = doc
}

// ---------------------------------------------------------------------------
// HTTP handling
// ---------------------------------------------------------------------------

func (fe *fakeEngine) handle(w http.ResponseWriter, r *http.Request) {
	fe.mu.Lock()
	path := r.URL.Path
	fe.requestLog = append(fe.requestLog, path)
	fe.hits[path]++
	fe.recordTimes[path] = append(fe.recordTimes[path], time.Now())
	fe.inflight++
	if fe.inflight > fe.maxInflight {
		fe.maxInflight = fe.inflight
	}
	down := fe.down
	authKey := fe.authKey
	forced := fe.forcedStatus[path]
	rawBody := fe.rawBodies[path]
	rawCT := fe.rawCT[path]
	delay := fe.delay[path]
	if fe.delayAll > 0 {
		delay = fe.delayAll
	}
	metrics := fe.metrics
	slots := fe.slots
	models := fe.models
	props := fe.props
	health := fe.health
	v1Status := fe.v1Status
	metricsRaw := fe.metricsRaw
	metricsCT := fe.metricsCT
	fe.mu.Unlock()
	defer func() {
		fe.mu.Lock()
		fe.inflight--
		fe.mu.Unlock()
	}()

	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
	}
	if down {
		// Simulate a dead engine: reset the connection without answering.
		if hj, ok := w.(http.Hijacker); ok {
			conn, _, err := hj.Hijack()
			if err == nil {
				_ = conn.Close()
				return
			}
		}
		http.Error(w, "engine down", http.StatusInternalServerError)
		return
	}

	// §3.18 auth surface: everything except /health (and static pages) requires
	// the key once configured. /health and static pages stay open.
	if authKey != "" && path != "/health" && !fe.authorized(r, authKey) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"error": map[string]any{
				"type":    "authentication_error",
				"message": "missing or wrong API key",
			},
		})
		return
	}

	if forced != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(forced)
		_, _ = w.Write([]byte(fmt.Sprintf(`{"error":{"type":"server_error","message":"forced %d"}}`, forced)))
		return
	}
	if rawBody != nil {
		ct := rawCT
		if ct == "" {
			ct = "application/json"
		}
		w.Header().Set("Content-Type", ct)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(rawBody)
		return
	}

	switch path {
	case "/metrics":
		if metricsRaw != nil {
			ct := metricsCT
			if ct == "" {
				ct = "application/json"
			}
			w.Header().Set("Content-Type", ct)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(metricsRaw)
			return
		}
		writeJSON(w, http.StatusOK, metricsOrDefault(metrics))
	case "/slots":
		if slots == nil {
			slots = defaultSlots()
		}
		writeJSON(w, http.StatusOK, slots)
	case "/v1/models", "/models":
		if models == nil {
			models = modelsDoc()
		}
		writeJSON(w, http.StatusOK, models)
	case "/props":
		if props == nil {
			props = propsDoc()
		}
		writeJSON(w, http.StatusOK, props)
	case "/health", "/api/health":
		if health == nil {
			health = healthDoc()
		}
		writeJSON(w, http.StatusOK, health)
	case "/v1/status":
		if v1Status == nil {
			v1Status = v1StatusDoc(0, 0, 0, nil)
		}
		writeJSON(w, http.StatusOK, v1Status)
	// Phase 3.5 channel B: /api/monitor is the detail-row source (list view,
	// newest-first, no content) or the content view (?id=<hex>). monitorRecords
	// ==nil → the engine has no list capability → 404 (the collector falls back
	// to /metrics requests[]). An unknown id → 404 {"error":{...}} (tolerated,
	// never retried).
	case "/api/monitor":
		fe.monitorLocked(w, r)
	case "/status", "/dashboard", "/api-monitor":
		// Privacy red line: the fake engine serves NOTHING here. If the
		// collector ever requests one of these, the request log assertion
		// fails (and the 404 at least proves no data leaked).
		http.NotFound(w, r)
	default:
		http.NotFound(w, r)
	}
}

// monitorLocked serves GET /api/monitor (list view or ?id= content view).
// Caller holds fe.mu. monitorRecords==nil → no list capability → 404 (the
// collector falls back to /metrics requests[]). ?id=<hex> → that record's
// detail view (content), or 404 {"error":{...}} when unknown (tolerated, never
// retried). No id → the list envelope {"requests":[...],"in_flight":N,
// "capacity":C} (newest-first; the fake serves the slice as seeded).
func (fe *fakeEngine) monitorLocked(w http.ResponseWriter, r *http.Request) {
	if fe.monitorRecords == nil {
		http.NotFound(w, r)
		return
	}
	if id := r.URL.Query().Get("id"); id != "" {
		if fe.monitorContent404IDs[id] {
			writeJSON(w, http.StatusNotFound, map[string]any{
				"error": map[string]any{"message": "request not found"},
			})
			return
		}
		for _, rec := range fe.monitorRecords {
			if s, _ := rec["id"].(string); s == id {
				writeJSON(w, http.StatusOK, rec)
				return
			}
		}
		writeJSON(w, http.StatusNotFound, map[string]any{
			"error": map[string]any{"message": "request not found"},
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"requests":  fe.monitorRecords,
		"in_flight": fe.monitorInFlight,
		"capacity":  fe.monitorCapacity,
	})
}

func (fe *fakeEngine) authorized(r *http.Request, key string) bool {
	if r.Header.Get("Authorization") == "Bearer "+key {
		return true
	}
	return r.Header.Get("x-api-key") == key
}

// metricsOrDefault returns the served /metrics document or the default idle
// fixture when none was set.
func metricsOrDefault(m map[string]any) map[string]any {
	if m != nil {
		return m
	}
	return metricsDoc(
		metricsEngine(0),
		metricsLive("idle"),
		[]any{},
		metricsTotals(fixtureEpoch, 0, 0, 0, 0),
		5.0,
	)
}

func (fe *fakeEngine) defaultMetrics() map[string]any {
	return metricsDoc(
		metricsEngine(0),
		metricsLive("idle"),
		[]any{},
		metricsTotals(fixtureEpoch, 0, 0, 0, 0),
		5.0,
	)
}

func defaultSlots() []any {
	return []any{
		slotRow(0, "idle", false),
		slotRow(1, "idle", false),
		slotRow(2, "idle", false),
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(body)
}

// assertNoPrivacyViolations fails the test if the collector ever requested a
// forbidden endpoint (§2 隐私红线: /status tail carries live thinking text and
// is NEVER requested). /api/monitor is now a legitimate detail source
// (Phase 3.5 channel B): the list view carries no content, and the ?id= content
// view's output/reasoning/tool_calls land only in request_content — never in
// SSE forwards or collector logs — so requesting it is not a privacy violation.
func assertNoPrivacyViolations(t *testing.T, fe *fakeEngine) {
	t.Helper()
	forbidden := []string{"/status"}
	for _, p := range fe.RequestPaths() {
		for _, f := range forbidden {
			if p == f {
				t.Errorf("privacy red line: collector requested forbidden endpoint %s (§2: contains conversation/thinking content)", p)
			}
		}
	}
}
