// accounting_test.go — contract §7 scenarios 29-30: the accounting red lines.
//
//	S29  cumulative refreshes ONLY on completion — the in-flight surface must
//	     never paint a live peak into today's usage (totals-diff ban, §3.4);
//	     real-time decode throughput stays observable during generation.
//	S30  first connection against a large historical cumulative writes NOTHING
//	     into today (§3.4: engine cumulative is engine state, never today);
//	     long outage retains every snapshot — no zeroing, no re-anchoring.
//
// Today() is a direct DB aggregate over real "today" bounds (collector.go),
// so these assertions are real, not vacuous: every row committed here carries
// a recentEpoch timestamp and therefore lands in today's window.
package basalt

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	"tokenmonitor/internal/model"
	"tokenmonitor/internal/storage"
)

// TestScenario29_TotalsRefreshOnlyOnCompletion — §7-29.
func TestScenario29_TotalsRefreshOnlyOnCompletion(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	start := recentEpoch(-3)

	// Pre-existing engine history: 10 completions before the collector ever
	// connected (written=1200). Engine-side cumulative — per §3.4 it must
	// NEVER leak into today's usage.
	fe.SetMetrics(metricsDoc(
		metricsEngine(1),
		metricsLive("generating", liveBusy(120, 80, 0.8, 100.0, "decode", 5000.0)),
		[]any{}, // ring empty: this collector has observed zero completions
		metricsTotals(fixtureEpoch, 10, 2000, 800, 1200),
		60.0,
	))
	fe.SetSlots([]any{
		slotRow(0, "decoding", true, slotBusy(start, 120, 120, 80, 100.0, 0.05)),
		slotRow(1, "idle", false),
		slotRow(2, "idle", false),
	})

	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)
	driveOnline(t, c, clk)

	// First connection: the historical cumulative is engine state, not usage.
	if today := c.Today(); today.TotalTokens != 0 || today.RequestCount != 0 {
		t.Fatalf("today after first connection = %+v, want zeros (historical cumulative must not leak — totals-diff ban)", today)
	}

	// In-flight decode grows across ticks (generated 80→130→180→230). The
	// live surface is observable, but cumulative must NOT paint the in-flight
	// peak — only a completion refreshes it.
	for i, gen := range []int64{130, 180, 230} {
		clk.Advance(time.Second)
		fe.SetSlots([]any{
			slotRow(0, "decoding", true, slotBusy(start, 120, 120, gen, 100.0, 0.05)),
			slotRow(1, "idle", false),
			slotRow(2, "idle", false),
		})
		tick(t, c, clk.Now())

		reqs := c.RequestList()
		if len(reqs) != 1 {
			t.Fatalf("in-flight tick %d: RequestList len = %d, want 1 (the busy slot is displayed)", i+1, len(reqs))
		}
		if reqs[0].Phase != model.PhaseDecoding && reqs[0].Phase != model.PhasePrefill {
			t.Errorf("in-flight tick %d: phase = %q, want decoding/prefill", i+1, reqs[0].Phase)
		}
		if today := c.Today(); today.TotalTokens != 0 || today.RequestCount != 0 {
			t.Fatalf("in-flight tick %d: today = %+v, want zeros while a request is in flight (cumulative refreshes ONLY on completion)", i+1, today)
		}
		if n := len(requestLogRows(t, db)); n != 0 {
			t.Fatalf("in-flight tick %d: rows = %d, want 0 while in flight", i+1, n)
		}
	}

	// Real-time decode throughput IS observable during generation — the ban
	// is on the cumulative surface only (§4 G).
	sawThroughput := false
	for _, p := range c.ThroughputWindow(ringScanWindow) {
		if p.DecodeTokS != nil && *p.DecodeTokS > 0 {
			sawThroughput = true
			break
		}
	}
	if !sawThroughput {
		t.Errorf("no positive decode-throughput point while a request generates — the live rate surface must stay observable")
	}

	// Completion: exactly one refresh event. Ring entry (input 120 incl. 80
	// reused, output 80) plus a consistent totals step (requests 10→11,
	// prompt 2000→2120, reused 800→880, written 1200→1280).
	entry := metricsRequestEntry("r_0301", 0, start, 2.3, "stop", 120, 80, 80, 230.0, 100.0, 0.05)
	fe.SetMetrics(metricsDoc(
		metricsEngine(0),
		metricsLive("idle"),
		[]any{entry},
		metricsTotals(fixtureEpoch, 11, 2120, 880, 1280),
		60.0,
	))
	fe.SetSlots([]any{slotRow(0, "idle", false), slotRow(1, "idle", false), slotRow(2, "idle", false)})

	rows := driveUntilRows(t, c, clk, db, 1)
	if rows[0].TotalTokens != 200 {
		t.Errorf("row TotalTokens = %d, want 200 (input 120 + output 80, §3.2)", rows[0].TotalTokens)
	}
	today := c.Today()
	if today.TotalTokens != 200 || today.RequestCount != 1 {
		t.Errorf("today after completion = %+v, want TotalTokens=200 RequestCount=1 — exactly the completion, NOT a totals diff (would read 60/80 or 1280) and NOT an in-flight peak", today)
	}
	assertNoNegativeSpeeds(t, c)
	assertNoPrivacyViolations(t, fe)
}

// TestScenario30_FirstConnectHistoricalAndLongOutage — §7-30.
func TestScenario30_FirstConnectHistoricalAndLongOutage(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)

	// Part A — first connection against a massive historical cumulative:
	// the engine has served 5000 completions / 1M written tokens since its
	// instance anchor. The collector connects for the first time and must
	// treat all of it as engine state — nothing may be written into today.
	fe.SetTotals(1_000_000, 2_000_000, 500_000, 5_000)

	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)
	driveOnline(t, c, clk)

	if today := c.Today(); today.TotalTokens != 0 || today.RequestCount != 0 ||
		today.InputTokens != 0 || today.OutputTokens != 0 || today.CachedTokens != 0 {
		t.Fatalf("today after first connection with 1M historical tokens = %+v, want zeros (§7-30 / §3.4 red line)", today)
	}
	if n := len(requestLogRows(t, db)); n != 0 {
		t.Fatalf("rows after first connection = %d, want 0 (the ring was empty — this collector never observed the history)", n)
	}
	// The engine's historical state IS still reported (instance anchor).
	st := requireOnline(t, c)
	if st.InstanceSince == nil || *st.InstanceSince != fixtureEpoch {
		t.Errorf("InstanceSince = %v, want fixtureEpoch=%d (historical engine state stays visible; only today's usage stays zero)", st.InstanceSince, fixtureEpoch)
	}

	// One recent completion → today refreshes by exactly that request.
	fe.AddCompletedRequest(metricsRequestEntry("r_0310", 0, recentEpoch(-2), 0.5, "stop", 90, 10, 40, 120.0, 100.0, 0.03))
	rows := driveUntilRows(t, c, clk, db, 1)
	if rows[0].TotalTokens != 130 {
		t.Errorf("row TotalTokens = %d, want 130 (input 90 + output 40)", rows[0].TotalTokens)
	}
	if today := c.Today(); today.TotalTokens != 130 || today.RequestCount != 1 {
		t.Errorf("today after one completion = %+v, want 130/1 — the historical million must not ride along", today)
	}

	// Part B — long outage: retained snapshots, no zeroing.
	reqsBefore := c.RequestList()
	// 保留红线的断言对象是「故障前的点不丢」而非「故障期间不新增」：状态机
	// 标记 down 之前可能有一次 fetch  slip 通过并追加一个点（合法行为），
	// 严格相等会在竞态时序下假失败。
	tpBeforePts := c.ThroughputWindow(ringScanWindow)
	tpBefore := make([]int64, 0, len(tpBeforePts))
	for _, p := range tpBeforePts {
		tpBefore = append(tpBefore, p.TS)
	}
	todayBefore := c.Today()
	sysBefore := c.SystemStatus()

	fe.SetDown(true)
	// ~64s of outage time: walk the backoff ladder repeatedly.
	for i := 0; i < 8; i++ {
		clk.Advance(8 * time.Second)
		tick(t, c, clk.Now())
	}
	requireOffline(t, c, "重连")
	if got := c.Today(); got.TotalTokens != todayBefore.TotalTokens || got.RequestCount != todayBefore.RequestCount {
		t.Errorf("today usage changed during outage (must be retained, not zeroed): %+v → %+v", todayBefore, got)
	}
	if n := len(requestLogRows(t, db)); n != 1 {
		t.Errorf("rows during outage = %d, want 1 (committed history is retained)", n)
	}
	if got := len(c.RequestList()); got != len(reqsBefore) {
		t.Errorf("RequestList during outage = %d, want %d (last-known display retained)", got, len(reqsBefore))
	}
	afterTS := make(map[int64]bool, len(tpBefore))
	for _, p := range c.ThroughputWindow(ringScanWindow) {
		afterTS[p.TS] = true
	}
	lost := 0
	for _, ts := range tpBefore {
		if !afterTS[ts] {
			lost++
		}
	}
	if lost != 0 {
		t.Errorf("throughput ring lost %d pre-outage points during outage (retained red line)", lost)
	}
	if sysAfter := c.SystemStatus(); sysBefore != nil && sysAfter != nil &&
		len(sysBefore.GPUs) != len(sysAfter.GPUs) {
		t.Errorf("system snapshot GPUs during outage = %d, want %d (retained)", len(sysAfter.GPUs), len(sysBefore.GPUs))
	}
	assertNoNegativeSpeeds(t, c)

	// Recovery: cumulative continues on top of the retained usage — no
	// reset, no re-anchoring, no re-commit of the completed ring.
	fe.SetDown(false)
	recoverOnline(t, c, clk)
	requireOnline(t, c)
	if today := c.Today(); today.TotalTokens != 130 || today.RequestCount != 1 {
		t.Errorf("today right after recovery = %+v, want retained 130/1 (disconnection must not zero usage)", today)
	}

	fe.AddCompletedRequest(metricsRequestEntry("r_0311", 1, recentEpoch(-1), 0.4, "stop", 60, 0, 20, 90.0, 90.0, 0.02))
	if rows = driveUntilRows(t, c, clk, db, 2); len(rows) != 2 {
		t.Fatalf("rows after recovery completion = %d, want 2 (old row not re-committed, new row appended)", len(rows))
	}
	if today := c.Today(); today.TotalTokens != 210 || today.RequestCount != 2 {
		t.Errorf("today after a post-recovery completion = %+v, want 210/2 (130 retained + 80 new)", today)
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// Phase 3 accounting layer (accounting.go): gap ledger + instance registry +
// checkpoints. Every scenario asserts on DB state (usage_gaps /
// engine_instances / collector_checkpoints read directly) plus collector
// output — the accounting layer must never fabricate: losses are recorded,
// unknown windows are bounded, and the first connection writes no history.
// ---------------------------------------------------------------------------

// completedEntry builds one requests[] ring entry with a distinct id and
// small, consistent token counts (input incl. reused, output).
func completedEntry(n int, startEpoch float64) map[string]any {
	return metricsRequestEntry(
		fmt.Sprintf("r_%04d", n), 0, startEpoch, 1.0, "stop",
		int64(100+n), int64(20), int64(30), // prompt(incl reused 20), output 30
		200.0, 100.0, 0.1,
	)
}

// gapsOfKind returns the usage_gaps rows of one kind (fresh query per call).
func gapsOfKind(t *testing.T, db *storage.DB, kind string) []model.UsageGap {
	t.Helper()
	all, err := db.RecentGaps(200)
	if err != nil {
		t.Fatalf("RecentGaps: %v", err)
	}
	var out []model.UsageGap
	for _, g := range all {
		if g.Kind == kind {
			out = append(out, g)
		}
	}
	return out
}

// TestAccountingRingOverflowGap — the 12-entry ring dropped completions
// between polls: recorded as ring_overflow with affected = the loss count,
// never fabricated as rows (audit L2).
func TestAccountingRingOverflowGap(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)

	// Phase 1: 12 completions — exactly fills the ring, all observable.
	base := recentEpoch(-60)
	for i := 1; i <= 12; i++ {
		fe.AddCompletedRequest(completedEntry(i, base))
	}
	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)
	driveOnline(t, c, clk)
	driveUntilRows(t, c, clk, db, 12)
	if gaps := gapsOfKind(t, db, "ring_overflow"); len(gaps) != 0 {
		t.Fatalf("first observation (ring full, no loss yet): %d ring_overflow gaps, want 0", len(gaps))
	}

	// Phase 2: 20 more completions — the ring keeps only the newest 12, so
	// 8 completions (r_0013..r_0020) are lost between polls.
	for i := 13; i <= 32; i++ {
		fe.AddCompletedRequest(completedEntry(i, base+float64(i)))
	}
	clk.Advance(time.Second)
	rows := driveUntilRows(t, c, clk, db, 24) // 12 + 12 observable
	if len(rows) != 24 {
		t.Fatalf("committed rows = %d, want 24 (12 + 12; the 8 lost must NOT appear)", len(rows))
	}

	gaps := gapsOfKind(t, db, "ring_overflow")
	if len(gaps) != 1 {
		t.Fatalf("ring_overflow gaps = %d, want 1", len(gaps))
	}
	if gaps[0].AffectedEstimate != 8 {
		t.Errorf("ring_overflow affected = %d, want 8 (20 deltas − 12 observable)", gaps[0].AffectedEstimate)
	}
	assertNoPrivacyViolations(t, fe)
}

// TestAccountingCounterResetGap — totals decrease (reset / restart without
// archive / POST /api/totals-reset): recorded as counter_reset; deltas never
// go negative.
func TestAccountingCounterResetGap(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	base := recentEpoch(-30)
	for i := 1; i <= 5; i++ {
		fe.AddCompletedRequest(completedEntry(i, base))
	}
	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)
	driveOnline(t, c, clk)
	driveUntilRows(t, c, clk, db, 5)

	// Engine-side totals reset (e.g. restart without --totals-file archive).
	fe.ResetTotals(0, 0, 0)
	clk.Advance(time.Second)
	driveUntil(t, c, clk, "counter_reset gap", func() bool {
		return len(gapsOfKind(t, db, "counter_reset")) > 0
	})

	gaps := gapsOfKind(t, db, "counter_reset")
	if len(gaps) != 1 {
		t.Fatalf("counter_reset gaps = %d, want 1", len(gaps))
	}
	// No fabricated rows: the reset must not re-emit or duplicate anything.
	if rows := requestLogRows(t, db); len(rows) != 5 {
		t.Errorf("rows after reset = %d, want 5 (reset records a gap, never rows)", len(rows))
	}
	assertNoPrivacyViolations(t, fe)
}

// TestAccountingEngineRestartGap — top-level `started` moves (server process
// restart): engine_restart gap recorded; the new instance registers separately
// (id-space restarts, r_0001 recurs under a fresh instance anchor).
func TestAccountingEngineRestartGap(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)
	driveOnline(t, c, clk)

	// One completion under instance A, then a server restart (started jumps,
	// totals.requests zeroes — no archive in this deployment).
	fe.AddCompletedRequest(completedEntry(1, recentEpoch(-10)))
	clk.Advance(time.Second)
	driveUntilRows(t, c, clk, db, 1)

	fe.RestartServer(int64(recentEpoch(-5)))
	clk.Advance(time.Second)
	driveUntil(t, c, clk, "engine_restart gap", func() bool {
		return len(gapsOfKind(t, db, "engine_restart")) > 0
	})

	gaps := gapsOfKind(t, db, "engine_restart")
	if len(gaps) != 1 {
		t.Fatalf("engine_restart gaps = %d, want 1", len(gaps))
	}
	// The restarted engine's r_0001 must land as a NEW row under the new
	// instance anchor (no id collision with the pre-restart r_0001).
	fe.AddCompletedRequest(completedEntry(1, recentEpoch(-1)))
	clk.Advance(time.Second)
	rows := driveUntilRows(t, c, clk, db, 2)
	instances := map[string]bool{}
	for _, r := range rows {
		instances[r.EngineInstanceID] = true
	}
	if len(instances) != 2 {
		t.Errorf("post-restart rows span %d instances, want 2 (restart must re-anchor ids): %+v", len(instances), rows)
	}
	assertNoPrivacyViolations(t, fe)
}

// TestAccountingInstanceRegistry — first connection registers the engine
// instance WITHOUT backfilling: first_seen_at = the polling moment (never
// totals.since), totals_requests_at_first_seen = the engine's cumulative at
// that moment, and request_log stays empty (the monitor's recording start).
func TestAccountingInstanceRegistry(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	// Massive pre-monitor history: 500 completions, 1M written tokens.
	fe.SetTotals(1_000_000, 2_000_000, 500_000, 500)

	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)
	driveOnline(t, c, clk)

	// Registry row exists with the three-segment anchor and NO backfill.
	sqlDB, err := sql.Open("sqlite", db.Path())
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer sqlDB.Close()
	var instID string
	var firstSeen, totalsAtFirst, engineSince, started int64
	var commit string
	var restartCount int
	err = sqlDB.QueryRow(`SELECT instance_id, first_seen_at, totals_requests_at_first_seen,
		engine_since, "commit", started, restart_count FROM engine_instances`).
		Scan(&instID, &firstSeen, &totalsAtFirst, &engineSince, &commit, &started, &restartCount)
	if err != nil {
		t.Fatalf("engine_instances not registered: %v", err)
	}
	if totalsAtFirst != 500 {
		t.Errorf("totals_requests_at_first_seen = %d, want 500 (the engine cumulative at registration)", totalsAtFirst)
	}
	if firstSeen < fixtureEpoch*1000 {
		t.Errorf("first_seen_at = %d, want >= since*1000 (no backfill before the polling moment)", firstSeen)
	}
	if firstSeen > clk.Now().UnixMilli()+5000 {
		t.Errorf("first_seen_at = %d, want ≈ now (%d) — registration stamps the polling moment", firstSeen, clk.Now().UnixMilli())
	}
	if engineSince != fixtureEpoch || commit != fixtureCommit || started != fixtureEpoch {
		t.Errorf("registry anchor = since=%d commit=%q started=%d, want fixture values", engineSince, commit, started)
	}
	if restartCount != 0 {
		t.Errorf("restart_count = %d, want 0 for a first registration", restartCount)
	}
	// Red line: the 500-completion history writes NOTHING into request_log.
	if rows := requestLogRows(t, db); len(rows) != 0 {
		t.Errorf("rows after first connection = %d, want 0 (history is engine state, not usage)", len(rows))
	}
	// Checkpoint anchors the instance for restart reconciliation.
	cp, err := db.GetCheckpoint(instID)
	if err != nil {
		t.Fatalf("GetCheckpoint: %v (first connection must checkpoint the anchor)", err)
	}
	if cp.TotalsRequestsAtCheckpoint != 500 {
		t.Errorf("checkpoint totals = %d, want 500", cp.TotalsRequestsAtCheckpoint)
	}
	assertNoPrivacyViolations(t, fe)
}

// TestAccountingMonitorRestartGap — the monitor was down while the engine
// kept serving: the checkpoint comparison bounds the unobservable window.
// Advanced (engine ahead) and regressed (engine restarted without archive,
// totals behind) both record monitor_restart with the right bound.
func TestAccountingMonitorRestartGap(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	base := recentEpoch(-120)
	for i := 1; i <= 5; i++ {
		fe.AddCompletedRequest(completedEntry(i, base))
	}

	// Monitor run A: registers the instance, commits 5 rows, checkpoints.
	ca := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, ca)
	driveOnline(t, ca, clk)
	driveUntilRows(t, ca, clk, db, 5)

	// Engine advances by 2 completions while monitor A is "down".
	for i := 6; i <= 7; i++ {
		fe.AddCompletedRequest(completedEntry(i, base+float64(i)))
	}

	// Monitor run B (fresh collector + fresh engine state, same DB): the
	// checkpoint says 5, the engine says 7 → 2 unobservable completions.
	cb := newTestCollector(t, fe, db)
	startCollector(t, cb)
	clk.Advance(time.Second)
	driveOnline(t, cb, clk)
	driveUntilRows(t, cb, clk, db, 7) // 5 re-committed (REPLACE) + 2 new

	gaps := gapsOfKind(t, db, "monitor_restart")
	if len(gaps) != 1 {
		t.Fatalf("monitor_restart gaps = %d, want 1", len(gaps))
	}
	if gaps[0].AffectedEstimate != 2 {
		t.Errorf("monitor_restart affected = %d, want 2 (7 − 5 checkpoint)", gaps[0].AffectedEstimate)
	}
	if rows := requestLogRows(t, db); len(rows) != 7 {
		t.Errorf("rows after monitor restart = %d, want 7 (REPLACE, no duplicates)", len(rows))
	}
	assertNoPrivacyViolations(t, fe)

	// Regressed variant: engine restarted WITHOUT archive → totals fall
	// behind the checkpoint → the downtime window is an upper-bound loss.
	fe2 := newFakeEngine(t)
	db2 := newTestDB(t)
	for i := 1; i <= 3; i++ {
		fe2.AddCompletedRequest(completedEntry(i, base))
	}
	ca2 := newTestCollector(t, fe2, db2)
	clk2 := newClock()
	startCollector(t, ca2)
	driveOnline(t, ca2, clk2)
	driveUntilRows(t, ca2, clk2, db2, 3)

	fe2.ResetTotals(0, 0, 0) // totals.requests 3 → 0, same instance anchor
	cb2 := newTestCollector(t, fe2, db2)
	startCollector(t, cb2)
	clk2.Advance(time.Second)
	driveOnline(t, cb2, clk2)
	driveUntil(t, cb2, clk2, "regressed monitor_restart gap", func() bool {
		return len(gapsOfKind(t, db2, "monitor_restart")) > 0
	})
	gaps2 := gapsOfKind(t, db2, "monitor_restart")
	if len(gaps2) != 1 || gaps2[0].AffectedEstimate != 3 {
		t.Errorf("regressed monitor_restart = %+v, want 1 gap with affected=3 (3 − 0)", gaps2)
	}
}
