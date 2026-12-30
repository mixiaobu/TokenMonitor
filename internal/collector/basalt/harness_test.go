// Test harness for the Basalt collector-level suite (Agent F, contract §7).
//
// Wiring point (the ONLY place scenario tests touch Agent C's constructor):
// basalt.New(db, metrics.NewEngine(), Options{BaseURL, APIKey, SlotsIntervalMS})
// — C's collector.go and D's metrics.Engine are both landed, so the factory is
// WIRED (no more skip path). D's engine internals are never asserted here:
// assertions are on Collector-interface output only (contract: 断言以采集器
// 对外行为为准).
//
// Driving modes used by the scenarios:
//
//   - Mode A (default): construct the collector, drive c.Tick(now) manually
//     with a synthetic clock. C's Tick fetches are SYNCHRONOUS (one tick →
//     observable state), but scenarios still drive through
//     driveUntil/driveOnline/driveUntilRows/driveHits: the helpers converge in
//     one tick when state is already applied and keep working if the fetch
//     path ever regains async behavior (backoff-gated retries).
//   - Mode B (scenarios 12/24/26): c.Tick(time.Now()) driven on wall-clock
//     cadence against the fake engine; cadence is observed via
//     fakeEngine.HitsAt / Hits / MaxInflight.
//
// All assertions are on the Collector interface's observable output
// (contract: 断言以采集器对外行为为准). D's metrics.Engine internals are
// Agent D's unit-test territory and are never asserted here.

package basalt

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/collector/basalt/metrics"
	"tokenmonitor/internal/model"
	"tokenmonitor/internal/storage"
)

// ---------------------------------------------------------------------------
// THE integration point (Agent C)
// ---------------------------------------------------------------------------

// collectorOpts is the constructor input the scenario tests need. Field set is
// a superset of what C is expected to accept; unused fields are ignored at
// wiring time.
type collectorOpts struct {
	BaseURL            string // fake engine URL (never the real 9091)
	APIKey             string // §3.18: sent as Bearer + x-api-key when non-empty
	DB                 *storage.DB
	EngineIntervalMS   int // 0 → C's default (1000)
	HardwareIntervalMS int // 0 → C's default (2000)
	SlotsIntervalMS    int // 0 → C's default (1000)
	Timeouts           collectorTimeouts
}

// collectorTimeouts mirrors contract §4 HTTP timeouts (0 → C's defaults:
// metrics 3s / slots 3s / props 5s).
type collectorTimeouts struct {
	Metrics time.Duration
	Slots   time.Duration
	Props   time.Duration
	Health  time.Duration
}

// basaltCollectorFactory is THE wiring point for Agent C's constructor: it
// calls basalt.New (collector.go) with D's real metrics.Engine behind the
// frozen metricsEngine seam. Test-file-only wiring — scenario tests never
// touch C/D internals beyond this constructor call.
var basaltCollectorFactory = func(opts collectorOpts) (collector.Collector, error) {
	c := New(opts.DB, metrics.NewEngine(), Options{
		BaseURL:            opts.BaseURL,
		APIKey:             opts.APIKey,
		EngineIntervalMS:   opts.EngineIntervalMS,
		HardwareIntervalMS: opts.HardwareIntervalMS,
		SlotsIntervalMS:    opts.SlotsIntervalMS,
	})
	if c == nil {
		return nil, fmt.Errorf("basalt.New returned a nil collector")
	}
	return c, nil
}

// newTestCollector constructs a collector against the fake engine with a
// temp-file DB (default Options).
func newTestCollector(t *testing.T, fe *fakeEngine, db *storage.DB) collector.Collector {
	t.Helper()
	return newTestCollectorOpts(t, fe, collectorOpts{BaseURL: fe.URL(), DB: db})
}

// newTestCollectorOpts constructs a collector with explicit options (APIKey,
// SlotsIntervalMS, …). Zero BaseURL → the fake engine; zero DB → temp DB.
func newTestCollectorOpts(t *testing.T, fe *fakeEngine, opts collectorOpts) collector.Collector {
	t.Helper()
	if opts.BaseURL == "" {
		opts.BaseURL = fe.URL()
	}
	if opts.DB == nil {
		opts.DB = newTestDB(t)
	}
	// The factory is wired to C's constructor (see basaltCollectorFactory
	// above) — no integration skip remains.
	c, err := basaltCollectorFactory(opts)
	if err != nil {
		t.Fatalf("basaltCollectorFactory: %v", err)
	}
	// Privacy red line (§2): whatever the collector does during this test, it
	// must never request /status. /api/monitor is a legitimate detail source
	// (channel B) and is allowed.
	t.Cleanup(func() { assertNoPrivacyViolations(t, fe) })
	return c
}

// newTestDB opens a temp-file SQLite DB for persistence scenarios (9/29/30 and
// the落库 assertions), following the mock test pattern (openTestDB).
func newTestDB(t *testing.T) *storage.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "basalt-test.db")
	db, err := storage.Open(path)
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// ---------------------------------------------------------------------------
// Synthetic clock (Mode A)
// ---------------------------------------------------------------------------

// clock is a deterministic, manually-advanced clock for Tick(now) driving.
// Base sits 1h after the fictional engine epoch so uptimes are positive.
type clock struct {
	mu   sync.Mutex
	t    time.Time
	step time.Duration
}

// newClock starts the synthetic clock at the REAL wall clock, not at
// fixtureEpoch. Channel A attributes each totals delta to the SAMPLE-TIME local
// day (polling.go chATick → storage.ApplyChannelADelta sampleDay), while
// aggregateToday / TodayBounds and the recentEpoch request timestamps are all
// wall-clock based. The collector's internal freshness loop (collector.go Start)
// also ticks on real time.Now(). With the old fixtureEpoch-anchored clock the
// three time sources disagreed by months (fixtureEpoch 2026-09-21 vs wall
// 2026-12-30): a manual Tick would file a delta under the fixture day while the
// freshness loop filed the next one under the wall day, so daily_usage[wallToday]
// ended up partially filled and TestScenario30's today assertions flaked under
// -race. Anchoring at time.Now() keeps manual driving, the freshness loop, and
// the wall-clock aggregates on one calendar day.
func newClock() *clock {
	return &clock{t: time.Now(), step: time.Second}
}

// Now returns the current synthetic time.
func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

// Advance moves the clock forward by d and returns the new time.
func (c *clock) Advance(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
	return c.t
}

// Set jumps the clock (scenario 28: non-monotonic sampling — move it BACKWARD
// to prove the collector tolerates clock skew without negative rates).
func (c *clock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

// ---------------------------------------------------------------------------
// Shared assertion helpers (all on Collector-interface output)
// ---------------------------------------------------------------------------

// tick drives one collection round.
func tick(t *testing.T, c collector.Collector, now time.Time) []collector.Event {
	t.Helper()
	events := c.Tick(now)
	// Contract red line: Tick must never panic on any fixture state; reaching
	// here at all proves it. Events may be empty when nothing changed.
	return events
}

// startTick drives one round and asserts the collector stayed online.
func requireOnline(t *testing.T, c collector.Collector) model.EngineStatus {
	t.Helper()
	st := c.EngineStatus()
	if !st.Online {
		errStr := ""
		if st.LastError != nil {
			errStr = *st.LastError
		}
		t.Fatalf("engine should be online, got offline (LastError=%q)", errStr)
	}
	return st
}

// lastErrorString returns *LastError or "" when nil.
func lastErrorString(st model.EngineStatus) string {
	if st.LastError == nil {
		return ""
	}
	return *st.LastError
}

// requireOffline asserts Online=false and that an error reason is surfaced.
func requireOffline(t *testing.T, c collector.Collector, whyContains ...string) model.EngineStatus {
	t.Helper()
	st := c.EngineStatus()
	if st.Online {
		t.Fatalf("engine should be offline")
	}
	errStr := strings.ToLower(lastErrorString(st))
	if errStr == "" {
		t.Fatalf("offline engine must surface a LastError reason (contract §4: EngineStatus.Online+LastError)")
	}
	for _, w := range whyContains {
		if !strings.Contains(errStr, strings.ToLower(w)) {
			t.Errorf("LastError %q should mention %q (contract §4 state mapping)", errStr, w)
		}
	}
	return st
}

// reqID builds the collector-side request id for an engine request number:
// contract §4 — ID=`<instance>:r_NNNN`. The instance anchor mirrors D's
// composeInstanceID (engine.go:293): `<since>-<commit>-<started>` — the
// started segment is REQUIRED (lead ruling: a server restart keeps totals.since
// at the earliest archived value, so a since+commit-only anchor would collide
// and REPLACE previous-instance history rows).
func reqID(since int64, commit string, started int64, n int) string {
	return instanceID(since, commit, started) + ":" + engineReqNum(n)
}

func engineReqNum(n int) string {
	return fmt.Sprintf("r_%04d", n)
}

func instanceID(since int64, commit string, started int64) string {
	return strconv.FormatInt(since, 10) + "-" + commit + "-" + strconv.FormatInt(started, 10)
}

// displayPrefix is the collector-side DISPLAY id anchor (polling.go
// instancePrefixLocked): "<since>-<commit>:" — the 2-segment form. DB rows use
// the wider 3-segment anchor (reqID above); polling.go:210-218 notes the lead
// reconciles the two at integration.
func displayPrefix() string {
	return fmt.Sprintf("%d-%s:", fixtureEpoch, fixtureCommit)
}

// ---------------------------------------------------------------------------
// Driving helpers (C's Tick fetches are SYNCHRONOUS: one tick launches,
// applies, and returns — but backoff/interval gating may legitimately
// suppress a fetch on any given tick, so the helpers still poll to a
// deadline rather than assuming a single tick suffices)
// ---------------------------------------------------------------------------

// driveUntil ticks until ready() reports true, giving each in-flight fetch a
// moment to land between ticks. Fails the test on deadline.
func driveUntil(t *testing.T, c collector.Collector, clk *clock, what string, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		tick(t, c, clk.Now())
		if ready() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timeout driving collector: %s never became true (LastError=%q)",
				what, lastErrorString(c.EngineStatus()))
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// driveOnline ticks until the collector reports the engine online and returns
// the enriched status.
func driveOnline(t *testing.T, c collector.Collector, clk *clock) model.EngineStatus {
	t.Helper()
	driveUntil(t, c, clk, "engine online", func() bool { return c.EngineStatus().Online })
	return c.EngineStatus()
}

// driveUntilRows ticks until request_log holds at least want rows and returns
// all rows (completion detection is ring-diff → async fetch → DB commit).
func driveUntilRows(t *testing.T, c collector.Collector, clk *clock, db *storage.DB, want int) []storage.RequestLogRow {
	t.Helper()
	var rows []storage.RequestLogRow
	driveUntil(t, c, clk, fmt.Sprintf("%d request_log rows", want), func() bool {
		rows = requestLogRows(t, db)
		return len(rows) >= want
	})
	return rows
}

// recoverOnline drives the collector back online after a failure phase.
// Backoff eligibility is judged against the synthetic clock (reconnect.go:
// eligible ⇔ now ≥ nextTry, ladder capped at 15s), so recovery REQUIRES
// advancing the clock past the cap first — ticking at the same `now` would
// be gated out and driveUntil would spin to its deadline.
func recoverOnline(t *testing.T, c collector.Collector, clk *clock) model.EngineStatus {
	t.Helper()
	clk.Advance(16 * time.Second) // past the 15s backoff cap
	return driveOnline(t, c, clk)
}

// requestLogRows reads ALL request_log rows directly from the DB file —
// the full view including finish_reason/prefill_tokens/engine_instance_id,
// which the public RequestLogPage projection omits. modernc.org/sqlite is
// pure Go and supports a second read connection alongside storage.DB.
func requestLogRows(t *testing.T, db *storage.DB) []storage.RequestLogRow {
	t.Helper()
	sqlDB, err := sql.Open("sqlite", db.Path())
	if err != nil {
		t.Fatalf("open db for row assertions: %v", err)
	}
	defer sqlDB.Close()
	rows, err := sqlDB.Query(`SELECT id, engine_instance_id, model, started_at, ended_at, status,
		input_tokens, output_tokens, cached_tokens, prefill_tokens, total_tokens,
		duration_ms, decode_tok_s, finish_reason
		FROM request_log ORDER BY started_at ASC, id ASC`)
	if err != nil {
		t.Fatalf("query request_log: %v", err)
	}
	defer rows.Close()
	var out []storage.RequestLogRow
	for rows.Next() {
		var r storage.RequestLogRow
		if err := rows.Scan(&r.ID, &r.EngineInstanceID, &r.Model, &r.StartedAt, &r.EndedAt,
			&r.Status, &r.InputTokens, &r.OutputTokens, &r.CachedTokens, &r.PrefillTokens,
			&r.TotalTokens, &r.DurationMs, &r.DecodeTokS, &r.FinishReason); err != nil {
			t.Fatalf("scan request_log row: %v", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate request_log: %v", err)
	}
	return out
}

// ringScanWindow pierces the Mode A clock-domain mismatch: D's ring points
// carry the Tick `now` parameter (synthetic clock, fixture-epoch domain),
// while collector.ThroughputWindow cuts with REAL time.Now()
// (collector.go throughputWindowLocked). Ring-SCANNING assertions (negative
// rates, spike leaks, retention) must use a window spanning both domains;
// window-FILTERING semantics are covered by D's own unit tests (metrics pkg).
const ringScanWindow = 876000 * time.Hour // ~100 years

// concurrencyOf is nil-safe access to EngineStatus.Concurrency.
func concurrencyOf(st model.EngineStatus) model.Concurrency {
	if st.Concurrency == nil {
		return model.Concurrency{}
	}
	return *st.Concurrency
}

// kvOf is nil-safe access to EngineStatus.KV.
func kvOf(st model.EngineStatus) model.KVStatus {
	if st.KV == nil {
		return model.KVStatus{}
	}
	return *st.KV
}

// ---------------------------------------------------------------------------
// JSON helpers for fake-engine self-checks
// ---------------------------------------------------------------------------

func getJSON(t *testing.T, url string) (int, string) {
	t.Helper()
	return httpGet(t, url)
}

// httpGet performs GET and returns status + body (fails the test on error).
func httpGet(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := httpGetNoFail(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		t.Fatalf("read %s: %v", url, err)
	}
	return resp.StatusCode, string(body)
}

// httpGetNoFail performs GET and surfaces transport errors.
func httpGetNoFail(url string) (*http.Response, error) { return http.Get(url) }

// httpNewRequest builds a request for header-injection checks.
func httpNewRequest(method, url string) (*http.Request, error) {
	return http.NewRequest(method, url, nil)
}

func reqSetHeader(req *http.Request, key, value string) { req.Header.Set(key, value) }

func httpDo(req *http.Request) (*http.Response, error) { return http.DefaultClient.Do(req) }

// parseObject decodes a JSON object body.
func parseObject(t *testing.T, body string) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("decode JSON body (%s): %v", trunc(body), err)
	}
	return doc
}

// toInt64 normalizes JSON numbers (float64/int/int64) for assertions.
func toInt64(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
	case json.Number:
		f, _ := n.Float64()
		return int64(f)
	}
	return -1
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}
	return b
}
