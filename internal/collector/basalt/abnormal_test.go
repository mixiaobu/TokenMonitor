// abnormal_test.go — Scenarios 11–23 (contract §7 异常): offline, reconnect
// recovery with the 1/2/5/10/15s-capped backoff ladder, engine restart (new
// instance anchor, no negative deltas), counter zeroing/rollback (保留式复位),
// missing counters (null ≠ 0), HTTP 401/403/404/500, timeout, invalid JSON,
// HTML response, field-type drift (能力降级不全盘失败).
//
// State/wording assertions follow the verbatim mapping in reconnect.go
// (statusFields) and client.go (FetchError kinds):
//   - first-connection failure  → 引擎不可达:…   (StateUnavailable)
//   - 401/403                   → 认证失败(401/403):请检查 API Key (StateAuthFailed)
//   - deadline exceeded         → 连接超时                  (StateTimeout)
//   - bad shape/JSON/Content-Type → 接口不兼容:响应结构异常:… (StateIncompatible)
//   - failure after ever online → 连接断开,正在重连…:…      (StateReconnecting)
//
// Backoff eligibility is judged against the SYNTHETIC clock (reconnect.go:
// eligible ⇔ now ≥ nextTry), so failure phases advance clk by exact ladder
// gaps and assert one fetch per eligible tick — zero fetches in between.

package basalt

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/model"
)

// ---------------------------------------------------------------------------
// Shared helpers for the abnormal suite
// ---------------------------------------------------------------------------

// driveFailure drives ticks until the collector surfaces the expected failure
// reason, then asserts the offline shape. The ready condition requires the
// marker in LastError so the initial "正在连接引擎…" placeholder (also
// offline, also error-bearing) never satisfies it.
func driveFailure(t *testing.T, c collector.Collector, clk *clock, whyContains string) model.EngineStatus {
	t.Helper()
	driveUntil(t, c, clk, "failure state containing "+whyContains, func() bool {
		st := c.EngineStatus()
		return !st.Online && strings.Contains(lastErrorString(st), whyContains)
	})
	return requireOffline(t, c, whyContains)
}

// startCollector starts + auto-stops a collector (test-scoped context).
func startCollector(t *testing.T, c collector.Collector) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	c.Start(ctx)
	t.Cleanup(c.Stop)
}

// assertNoNegativeSpeeds: no throughput point may carry a negative rate, and
// Today stats may not go negative (contract §4: 负增量禁令 / 保留式复位).
func assertNoNegativeSpeeds(t *testing.T, c collector.Collector) {
	t.Helper()
	for _, p := range c.ThroughputWindow(ringScanWindow) {
		if p.DecodeTokS != nil && *p.DecodeTokS < 0 {
			t.Errorf("negative decode speed in throughput ring: %v", *p.DecodeTokS)
		}
		if p.PrefillTokS != nil && *p.PrefillTokS < 0 {
			t.Errorf("negative prefill speed in throughput ring: %v", *p.PrefillTokS)
		}
	}
	today := c.Today()
	if today.TotalTokens < 0 || today.InputTokens < 0 || today.OutputTokens < 0 ||
		today.CachedTokens < 0 || today.RequestCount < 0 {
		t.Errorf("negative today stats: %+v", today)
	}
	for _, r := range c.RequestList() {
		if r.DecodeTokS != nil && *r.DecodeTokS < 0 {
			t.Errorf("negative decode speed on request %s: %v", r.ID, *r.DecodeTokS)
		}
	}
}

// ---------------------------------------------------------------------------
// Scenario 11: 离线 (engine unreachable from first connection)
// ---------------------------------------------------------------------------

func TestScenario11_Offline(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)

	fe.SetDown(true) // connection refused from the very first fetch

	st := driveFailure(t, c, clk, "不可达")
	// First-connection failure is Unavailable (never Reconnecting — we were
	// never online); the reason must name unreachability.
	if strings.Contains(lastErrorString(st), "重连") {
		t.Errorf("first-connection failure must not claim 重连: %q", lastErrorString(st))
	}
	if st.InstanceSince != nil {
		t.Errorf("InstanceSince = %v on a never-connected engine, want nil", *st.InstanceSince)
	}
	// Nothing fabricated while offline.
	if n := len(requestLogRows(t, db)); n != 0 {
		t.Errorf("request_log rows on offline engine: %d, want 0", n)
	}
	if got := len(c.RequestList()); got != 0 {
		t.Errorf("RequestList on offline engine: %d, want 0", got)
	}

	// Backoff gates retries: a tick at the same synthetic time must not
	// re-fetch (first failure arms nextTry = now + 1s).
	before := fe.Hits("/metrics")
	tick(t, c, clk.Now())
	if after := fe.Hits("/metrics"); after != before {
		t.Errorf("tick at same instant re-fetched /metrics (%d→%d): backoff not gating", before, after)
	}
	// Advance exactly past the 1s backoff → one retry, still failing.
	clk.Advance(time.Second)
	tick(t, c, clk.Now())
	if fe.Hits("/metrics") != before+1 {
		t.Errorf("after 1s backoff: /metrics hits = %d, want %d", fe.Hits("/metrics"), before+1)
	}
	driveFailure(t, c, clk, "不可达") // still down
	assertNoNegativeSpeeds(t, c)
}

// ---------------------------------------------------------------------------
// Scenario 12: 重连恢复 (backoff ladder 1/2/5/10/15s capped, then recovery)
// ---------------------------------------------------------------------------

func TestScenario12_ReconnectBackoff(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)

	driveOnline(t, c, clk) // ever online

	// Engine drops. After ever-online, failures surface as 连接断开,正在重连…
	fe.SetDown(true)
	clk.Advance(time.Second) // step past the interval anchor for a clean fail tick
	tick(t, c, clk.Now())
	st := requireOffline(t, c, "重连")
	if !strings.Contains(lastErrorString(st), "连接断开") {
		t.Errorf("post-online failure should say 连接断开,正在重连…, got %q", lastErrorString(st))
	}

	// Ladder walk: each failure re-arms nextTry = now + backoff[f]; assert
	// exactly one fetch per eligible tick and zero fetches inside the gap.
	ladder := []time.Duration{
		1 * time.Second, // fail#1 → next gap 1s? no: fail#1 armed 1s BEFORE this
		2 * time.Second,
		5 * time.Second,
		10 * time.Second,
		15 * time.Second,
		15 * time.Second, // capped
	}
	hits := fe.Hits("/metrics")
	for i, gap := range ladder {
		// Inside the gap: not eligible → no fetch.
		half := gap / 2
		if half > 0 {
			clk.Advance(half)
			tick(t, c, clk.Now())
			if got := fe.Hits("/metrics"); got != hits {
				t.Fatalf("ladder step %d: fetch inside the %v gap (hits %d→%d, want %d)",
					i+1, gap, hits, got, hits)
			}
		}
		clk.Advance(gap - half)
		tick(t, c, clk.Now())
		got := fe.Hits("/metrics")
		if got != hits+1 {
			t.Fatalf("ladder step %d at +%v: hits = %d, want %d (one retry per eligible tick)",
				i+1, gap, got, hits+1)
		}
		hits = got
	}
	// Cap proof: after the last (capped) failure the next retry waits 15s —
	// 14.9s is still gated, the full 15s is eligible.
	clk.Advance(14900 * time.Millisecond)
	tick(t, c, clk.Now())
	if got := fe.Hits("/metrics"); got != hits {
		t.Fatalf("cap violation: retry at 14.9s (hits %d→%d, want %d)", hits, got, hits)
	}
	clk.Advance(100 * time.Millisecond)
	tick(t, c, clk.Now())
	if got := fe.Hits("/metrics"); got != hits+1 {
		t.Fatalf("cap violation: no retry at 15s (hits %d→%d, want %d)", hits, got, hits+1)
	}

	// Recovery: engine back; advance past the cap and drive online.
	fe.SetDown(false)
	st = recoverOnline(t, c, clk)
	if !st.Online {
		t.Fatalf("collector not online after engine recovery")
	}
	if le := lastErrorString(st); le != "" {
		t.Errorf("LastError should clear on recovery, got %q", le)
	}
	// Post-recovery data flows again: a completion commits a row.
	fe.AddCompletedRequest(metricsRequestEntry("r_0001", 0, recentEpoch(-5), 1.0, "stop",
		90, 10, 40, 500.0, 80.0, 0.05))
	driveUntilRows(t, c, clk, db, 1)
	assertNoNegativeSpeeds(t, c)
}

// ---------------------------------------------------------------------------
// Scenario 13: 引擎重启 (since 变化 → new instance anchor, no negative deltas)
// ---------------------------------------------------------------------------

func TestScenario13_EngineRestart(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)

	// Instance 1: one completion → one committed row.
	fe.AddCompletedRequest(metricsRequestEntry("r_0001", 0, recentEpoch(-30), 1.5, "stop",
		90, 10, 40, 500.0, 80.0, 0.05))
	driveOnline(t, c, clk)
	rows := driveUntilRows(t, c, clk, db, 1)
	if rows[0].ID != reqID(fixtureEpoch, fixtureCommit, fixtureEpoch, 1) {
		t.Fatalf("instance-1 row ID = %q, want %q", rows[0].ID,
			reqID(fixtureEpoch, fixtureCommit, fixtureEpoch, 1))
	}

	// Engine restarts: totals.since + engine.started move to newSince, the
	// requests counter zeroes, the ring clears, token archives persist.
	newSince := fixtureEpoch + 86400
	fe.Restart(newSince)
	clk.Advance(time.Second)
	tick(t, c, clk.Now())

	st := requireOnline(t, c)
	if st.InstanceSince == nil || *st.InstanceSince != newSince {
		t.Fatalf("InstanceSince after restart = %v, want %d", derefI64(st.InstanceSince), newSince)
	}
	// The restart itself must not fabricate rows (ring cleared, counters
	// archived — 保留式, baseline re-anchored to the new instance).
	if got := requestLogRows(t, db); len(got) != 1 {
		t.Fatalf("rows after restart tick = %d, want 1 (restart must not fabricate)", len(got))
	}
	assertNoNegativeSpeeds(t, c)

	// New instance completes a request reusing ring number r_0001 — the
	// 3-segment DB anchor (since-commit-started) must NOT collide with the
	// previous instance's row: both coexist, neither is replaced.
	fe.AddCompletedRequest(metricsRequestEntry("r_0001", 0, recentEpoch(-5), 1.0, "stop",
		100, 20, 50, 500.0, 60.0, 0.04))
	rows = driveUntilRows(t, c, clk, db, 2)
	wantOld := reqID(fixtureEpoch, fixtureCommit, fixtureEpoch, 1)
	wantNew := reqID(newSince, fixtureCommit, newSince, 1)
	if rows[0].ID != wantOld {
		t.Errorf("old row replaced: rows[0].ID = %q, want %q", rows[0].ID, wantOld)
	}
	if rows[1].ID != wantNew {
		t.Errorf("new row ID = %q, want %q", rows[1].ID, wantNew)
	}
	if rows[0].InputTokens != 90 || rows[0].OutputTokens != 40 {
		t.Errorf("old row tokens mutated: in=%d out=%d, want 90/40",
			rows[0].InputTokens, rows[0].OutputTokens)
	}
	if rows[1].InputTokens != 100 || rows[1].OutputTokens != 50 {
		t.Errorf("new row tokens = %d/%d, want 100/50", rows[1].InputTokens, rows[1].OutputTokens)
	}
	// Display layer re-anchors to the new instance prefix (2-segment form).
	wantDisplay := strconv.FormatInt(newSince, 10) + "-" + fixtureCommit + ":r_0001"
	found := false
	for _, r := range c.RequestList() {
		if r.ID == wantDisplay {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("display list lacks new-instance id %q (have %d entries)", wantDisplay, len(c.RequestList()))
	}
	// No negative deltas across the restart boundary.
	assertNoNegativeSpeeds(t, c)
}

// ---------------------------------------------------------------------------
// Scenario 14: 计数器归零/回退 (保留式复位: baseline = current value)
// ---------------------------------------------------------------------------

func TestScenario14_CounterReset(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)

	// Two completions → two rows; totals reflect them.
	fe.AddCompletedRequest(metricsRequestEntry("r_0001", 0, recentEpoch(-30), 1.0, "stop",
		90, 10, 40, 500.0, 80.0, 0.05))
	fe.AddCompletedRequest(metricsRequestEntry("r_0002", 1, recentEpoch(-20), 1.0, "stop",
		100, 20, 60, 500.0, 70.0, 0.04))
	driveOnline(t, c, clk)
	rows := driveUntilRows(t, c, clk, db, 2)
	_ = rows

	// Engine archives the counter IN PLACE (same totals.since → NOT an
	// instance change): written/prompt/reused drop, requests zeroes.
	fe.ResetTotals(50, 100, 10)
	clk.Advance(time.Second)
	tick(t, c, clk.Now())
	requireOnline(t, c)

	// 保留式复位: the drop re-baselines counters — it must NOT fabricate rows
	// (ring unchanged) and must NOT produce negative deltas.
	if got := requestLogRows(t, db); len(got) != 2 {
		t.Fatalf("rows after counter reset = %d, want 2 (reset must not fabricate)", len(got))
	}
	assertNoNegativeSpeeds(t, c)

	// A completion after the reset commits exactly one correct row from the
	// re-anchored baseline.
	fe.AddCompletedRequest(metricsRequestEntry("r_0003", 2, recentEpoch(-10), 1.0, "stop",
		100, 10, 40, 500.0, 90.0, 0.03))
	rows = driveUntilRows(t, c, clk, db, 3)
	last := rows[len(rows)-1]
	if last.InputTokens != 100 || last.OutputTokens != 40 || last.CachedTokens != 10 {
		t.Errorf("post-reset row tokens = %d/%d/%d, want 100/40/10",
			last.InputTokens, last.OutputTokens, last.CachedTokens)
	}
	if last.ID != reqID(fixtureEpoch, fixtureCommit, fixtureEpoch, 3) {
		t.Errorf("post-reset row ID = %q, want %q (same instance, ring number 3)",
			last.ID, reqID(fixtureEpoch, fixtureCommit, fixtureEpoch, 3))
	}
	// Earlier rows intact.
	if rows[0].ID != reqID(fixtureEpoch, fixtureCommit, fixtureEpoch, 1) ||
		rows[1].ID != reqID(fixtureEpoch, fixtureCommit, fixtureEpoch, 2) {
		t.Errorf("earlier rows disturbed: %q / %q", rows[0].ID, rows[1].ID)
	}
	assertNoNegativeSpeeds(t, c)
}

// ---------------------------------------------------------------------------
// Scenario 15: 计数器缺失 (null 语义不当 0 — §3.15)
// ---------------------------------------------------------------------------

func TestScenario15_MissingCounterNull(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)

	// Baseline: two completions committed; totals non-zero.
	fe.AddCompletedRequest(metricsRequestEntry("r_0001", 0, recentEpoch(-30), 1.0, "stop",
		90, 10, 40, 500.0, 80.0, 0.05))
	fe.AddCompletedRequest(metricsRequestEntry("r_0002", 1, recentEpoch(-20), 1.0, "stop",
		100, 20, 60, 500.0, 70.0, 0.04))
	driveOnline(t, c, clk)
	driveUntilRows(t, c, clk, db, 2)

	// A third completion lands, THEN totals.written goes null (missing).
	fe.AddCompletedRequest(metricsRequestEntry("r_0003", 2, recentEpoch(-10), 1.0, "stop",
		100, 10, 40, 500.0, 90.0, 0.03))
	fe.CorruptMetricsField("totals.written", nil) // "written": null
	clk.Advance(time.Second)
	tick(t, c, clk.Now())
	requireOnline(t, c) // null is valid JSON — the endpoint stays healthy

	// null must NOT be read as 0: no false reset storm (no fabricated rows),
	// no negative deltas; the ring-driven completion still commits.
	rows := driveUntilRows(t, c, clk, db, 3)
	last := rows[len(rows)-1]
	if last.ID != reqID(fixtureEpoch, fixtureCommit, fixtureEpoch, 3) {
		t.Errorf("row ID = %q, want r_0003 anchor", last.ID)
	}
	if last.InputTokens != 100 || last.OutputTokens != 40 {
		t.Errorf("row tokens = %d/%d, want 100/40", last.InputTokens, last.OutputTokens)
	}
	assertNoNegativeSpeeds(t, c)

	// Explicit values restored → still no fabrication, still healthy.
	fe.SetTotals(140, 290, 40, 3)
	clk.Advance(time.Second)
	tick(t, c, clk.Now())
	requireOnline(t, c)
	if got := requestLogRows(t, db); len(got) != 3 {
		t.Errorf("rows after restore = %d, want 3 (restore must not fabricate)", len(got))
	}
	assertNoNegativeSpeeds(t, c)
}

// ---------------------------------------------------------------------------
// Scenario 16: 401 (配置 key → auth_failed)
// ---------------------------------------------------------------------------

func TestScenario16_AuthFailed401(t *testing.T) {
	fe := newFakeEngine(t)
	fe.SetAuthKey(fixtureTestKey) // engine demands a key
	db := newTestDB(t)
	c := newTestCollector(t, fe, db) // collector has NO API key
	clk := newClock()
	startCollector(t, c)

	st := driveFailure(t, c, clk, "认证失败")
	// StateAuthFailed surfaces the fixed verbatim string (client.go ErrAuth
	// carries the HTTP code; reconnect.go's display string is fixed).
	if got := lastErrorString(st); got != "认证失败(401/403):请检查 API Key" {
		t.Errorf("auth-failed LastError = %q, want verbatim 认证失败(401/403):请检查 API Key", got)
	}
	if n := len(requestLogRows(t, db)); n != 0 {
		t.Errorf("rows on auth-failed engine: %d, want 0", n)
	}
	// Backoff still gates auth failures (no hot 401 loop).
	before := fe.Hits("/metrics")
	tick(t, c, clk.Now())
	if after := fe.Hits("/metrics"); after != before {
		t.Errorf("auth failure retried inside backoff window (%d→%d)", before, after)
	}

	// Positive control: the same engine WITH the configured key comes online
	// (proves the Bearer + x-api-key header wiring).
	clk2 := newClock()
	c2 := newTestCollectorOpts(t, fe, collectorOpts{APIKey: fixtureTestKey, DB: newTestDB(t)})
	startCollector(t, c2)
	st2 := driveOnline(t, c2, clk2)
	if le := lastErrorString(st2); le != "" {
		t.Errorf("keyed collector LastError = %q, want empty", le)
	}
}

// ---------------------------------------------------------------------------
// Scenario 17: 403 (auth family)
// ---------------------------------------------------------------------------

func TestScenario17_Forbidden403(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)

	fe.ForceStatus("/metrics", 403)
	st := driveFailure(t, c, clk, "认证失败")
	if got := lastErrorString(st); got != "认证失败(401/403):请检查 API Key" {
		t.Errorf("403 LastError = %q, want verbatim auth-failed string", got)
	}
	// Recovery after the status is lifted.
	fe.ForceStatus("/metrics", 0) // 0 clears the forced status (handle(): forced!=0 serves an error body)
	recoverOnline(t, c, clk)
	if le := lastErrorString(c.EngineStatus()); le != "" {
		t.Errorf("LastError after 403 recovery = %q, want empty", le)
	}
}

// ---------------------------------------------------------------------------
// Scenario 18: 404 (endpoint missing → unreachable family)
// ---------------------------------------------------------------------------

func TestScenario18_NotFound404(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)

	fe.ForceStatus("/metrics", 404)
	st := driveFailure(t, c, clk, "不可达")
	if !strings.Contains(lastErrorString(st), "404") {
		t.Errorf("404 LastError = %q, want it to mention 404", lastErrorString(st))
	}
	// Recovery.
	fe.ForceStatus("/metrics", 0)
	recoverOnline(t, c, clk)
	requireOnline(t, c)
}

// ---------------------------------------------------------------------------
// Scenario 19: 500 (server error — first connection AND post-online)
// ---------------------------------------------------------------------------

func TestScenario19_ServerError500(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)

	// (a) First connection: 500 → 引擎不可达 family, reason names the code.
	fe.ForceStatus("/metrics", 500)
	st := driveFailure(t, c, clk, "500")
	if !strings.Contains(lastErrorString(st), "不可达") {
		t.Errorf("first-connection 500 LastError = %q, want 不可达 family", lastErrorString(st))
	}

	// (b) After ever-online: 500 → 连接断开,正在重连… family.
	fe.ForceStatus("/metrics", 0)
	recoverOnline(t, c, clk)
	requireOnline(t, c)

	fe.ForceStatus("/metrics", 500)
	clk.Advance(time.Second)
	tick(t, c, clk.Now())
	st = requireOffline(t, c, "重连")
	if !strings.Contains(lastErrorString(st), "500") {
		t.Errorf("post-online 500 LastError = %q, want it to mention 500", lastErrorString(st))
	}

	// Recovery.
	fe.ForceStatus("/metrics", 0)
	recoverOnline(t, c, clk)
	requireOnline(t, c)
}

// ---------------------------------------------------------------------------
// Scenario 20: 超时 (client 3s deadline on /metrics → StateTimeout)
// ---------------------------------------------------------------------------

func TestScenario20_Timeout(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)

	// /metrics hangs past the contract §4 3s client deadline. The tick blocks
	// for the real ~3s, then surfaces 连接超时.
	fe.SetDelay("/metrics", 5*time.Second)
	begin := time.Now()
	st := driveFailure(t, c, clk, "超时")
	if elapsed := time.Since(begin); elapsed < 2*time.Second {
		t.Errorf("timeout surfaced after %v — expected the ~3s client deadline to elapse", elapsed)
	}
	if got := lastErrorString(st); got != "连接超时" {
		t.Errorf("timeout LastError = %q, want verbatim 连接超时", got)
	}
	// Slots (untouched, no delay) keep polling — one hung endpoint must not
	// stall the whole collector (能力降级不全盘失败).
	if fe.Hits("/slots") == 0 {
		t.Errorf("/slots never fetched while /metrics hangs")
	}

	// Recovery once the delay is lifted.
	fe.SetDelay("/metrics", 0)
	recoverOnline(t, c, clk)
	requireOnline(t, c)
}

// ---------------------------------------------------------------------------
// Scenario 21: 非法 JSON (2xx but body is not JSON → incompatible)
// ---------------------------------------------------------------------------

func TestScenario21_InvalidJSON(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)

	fe.SetRawMetrics([]byte("{not valid json at all"), "application/json")
	st := driveFailure(t, c, clk, "不合法 JSON")
	if !strings.Contains(lastErrorString(st), "接口不兼容") {
		t.Errorf("invalid-JSON LastError = %q, want 接口不兼容 family", lastErrorString(st))
	}

	// Recovery.
	fe.ClearRawMetrics()
	recoverOnline(t, c, clk)
	st = requireOnline(t, c)
	if le := lastErrorString(st); le != "" {
		t.Errorf("LastError after JSON recovery = %q, want empty", le)
	}
}

// ---------------------------------------------------------------------------
// Scenario 22: HTML 响应 (wrong Content-Type → incompatible, never parsed)
// ---------------------------------------------------------------------------

func TestScenario22_HTMLResponse(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)

	fe.SetRawMetrics([]byte("<html><head><title>502 Bad Gateway</title></head><body>nginx</body></html>"),
		"text/html; charset=utf-8")
	st := driveFailure(t, c, clk, "不是 JSON")
	if !strings.Contains(lastErrorString(st), "接口不兼容") {
		t.Errorf("HTML LastError = %q, want 接口不兼容 family", lastErrorString(st))
	}

	// Recovery.
	fe.ClearRawMetrics()
	recoverOnline(t, c, clk)
	requireOnline(t, c)
}

// ---------------------------------------------------------------------------
// Scenario 23: 字段类型变化 (能力降级不全盘失败)
// ---------------------------------------------------------------------------

func TestScenario23_FieldTypeDrift(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)

	// Baseline: online, one completion committed, system snapshot cached,
	// display list populated.
	fe.AddCompletedRequest(metricsRequestEntry("r_0001", 0, recentEpoch(-20), 1.0, "stop",
		90, 10, 40, 500.0, 80.0, 0.05))
	driveOnline(t, c, clk)
	driveUntilRows(t, c, clk, db, 1)
	sysBefore := c.SystemStatus()
	if sysBefore == nil {
		t.Fatalf("system status should be cached after the first metrics fetch")
	}
	reqsBefore := len(c.RequestList())

	// Capture the clean doc (JSON round-trip clone — CorruptMetricsField
	// mutates the live map in place) for the recovery phase.
	cleanDoc := parseObject(t, string(mustJSON(t, fe.GetMetrics())))

	// (a) totals.requests drifts to a STRING → D's strict parse fails →
	// /metrics degrades to 接口不兼容. Everything else must survive.
	fe.CorruptMetricsField("totals.requests", "12abc")
	clk.Advance(time.Second)
	tick(t, c, clk.Now())
	requireOffline(t, c, "不兼容")

	// Degradation, not annihilation:
	if c.SystemStatus() == nil {
		t.Errorf("system status wiped by a /metrics parse failure")
	}
	if got := len(c.RequestList()); got != reqsBefore {
		t.Errorf("display request list wiped: %d → %d, want retained", reqsBefore, got)
	}
	if rows := requestLogRows(t, db); len(rows) != 1 {
		t.Errorf("committed rows disturbed by parse failure: %d, want 1", len(rows))
	}
	// Healthy endpoints keep polling (single degraded endpoint ≠ dead collector).
	slotsBefore := fe.Hits("/slots")
	clk.Advance(time.Second)
	tick(t, c, clk.Now())
	if fe.Hits("/slots") <= slotsBefore {
		t.Errorf("/slots polling stopped during /metrics degradation (%d → %d)",
			slotsBefore, fe.Hits("/slots"))
	}
	if rows := requestLogRows(t, db); len(rows) != 1 {
		t.Errorf("rows fabricated/lost during degradation: %d, want 1", len(rows))
	}
	assertNoNegativeSpeeds(t, c)

	// (b) hardware section drifts to a non-array → mapSystemStatus fails →
	// the LAST GOOD system snapshot is retained (polling.go: 保留上次快照),
	// while D's parse still fails (incompatible).
	sysAt := c.SystemStatus()
	fe.CorruptMetricsField("hardware.gpus", "not-an-array")
	clk.Advance(2 * time.Second) // past the 2s backoff armed by fail (a)#2
	tick(t, c, clk.Now())
	requireOffline(t, c, "不兼容")
	sysAfter := c.SystemStatus()
	if sysAt == nil || sysAfter == nil {
		t.Fatalf("system snapshot lost across hardware drift (before=%v after=%v)", sysAt != nil, sysAfter != nil)
	}
	if sysAfter != sysAt || sysAfter.CollectedAt != sysAt.CollectedAt {
		t.Errorf("system snapshot not retained across hardware drift: CollectedAt %d → %d",
			sysAt.CollectedAt, sysAfter.CollectedAt)
	}

	// Recovery: clean doc restored → online again → new completions flow.
	fe.SetMetrics(cleanDoc)
	recoverOnline(t, c, clk)
	st := requireOnline(t, c)
	if le := lastErrorString(st); le != "" {
		t.Errorf("LastError after type-drift recovery = %q, want empty", le)
	}
	fe.AddCompletedRequest(metricsRequestEntry("r_0002", 0, recentEpoch(-5), 1.0, "stop",
		100, 0, 50, 500.0, 60.0, 0.05))
	driveUntilRows(t, c, clk, db, 2)
	assertNoNegativeSpeeds(t, c)
}

// ---------------------------------------------------------------------------
// (no local helpers beyond driveFailure/startCollector/assertNoNegativeSpeeds)
// ---------------------------------------------------------------------------
