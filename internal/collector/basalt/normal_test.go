// Scenarios 1–10 (contract §7 正常): idle, single request, dual concurrent,
// prefill, waiting queue, short request (< collection interval), cancellation,
// slot reuse, completion persistence, rate math.
//
// All driven in Mode A: construct via newTestCollector, then drive
// c.Tick(clk.Now()) with the synthetic clock through the drive* helpers
// (C's fetches are synchronous within a tick, but interval/backoff gating
// may suppress any given tick — the helpers poll to a deadline).
//
// Assertions are on Collector-interface output + committed DB rows only.

package basalt

import (
	"context"
	"testing"
	"time"

	"tokenmonitor/internal/model"
)

// ---------------------------------------------------------------------------
// Scenario 1: 空闲 (idle)
// ---------------------------------------------------------------------------

func TestScenario01_Idle(t *testing.T) {
	fe := newFakeEngine(t) // default idle fixtures
	c := newTestCollector(t, fe, newTestDB(t))
	clk := newClock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Start(ctx)
	defer c.Stop()

	st := driveOnline(t, c, clk)

	if st.Model == nil || *st.Model != fixtureModel {
		t.Errorf("engine model = %v, want %q", derefStr(st.Model), fixtureModel)
	}
	if st.MaxContext == nil || *st.MaxContext != 262144 {
		t.Errorf("MaxContext = %v, want 262144 (engine.max_context)", derefI64(st.MaxContext))
	}
	if st.BatchSlots == nil || *st.BatchSlots != 3 {
		t.Errorf("BatchSlots = %v, want 3 (engine.batch_slots)", derefInt(st.BatchSlots))
	}
	if st.InstanceSince == nil || *st.InstanceSince != fixtureEpoch {
		t.Errorf("InstanceSince = %v, want fixtureEpoch %d (totals.since anchor, §2)",
			derefI64(st.InstanceSince), fixtureEpoch)
	}
	// KV: live.kv.used_tokens=4096; capacity_tokens is null in the wild (§2)
	// → nil (unsupported, §3.14) or the engine.max_context fallback are both
	// acceptable; a fabricated 0 or other value is not.
	kv := kvOf(st)
	if kv.Used != 4096 {
		t.Errorf("KV.Used = %d, want 4096 (live.kv.used_tokens)", kv.Used)
	}
	if kv.Capacity != nil && *kv.Capacity != 262144 {
		t.Errorf("KV.Capacity = %d, want nil (null §3.14) or 262144 (max_context fallback), not %d",
			*kv.Capacity, *kv.Capacity)
	}
	// Idle: no requests, no today usage.
	if got := len(c.RequestList()); got != 0 {
		t.Errorf("idle RequestList len = %d, want 0", got)
	}
	today := c.Today()
	if today.TotalTokens != 0 || today.RequestCount != 0 {
		t.Errorf("idle Today = %+v, want zeros", today)
	}
	// No throughput fabricated while idle (§4 G: idle 0/null, no interpolation).
	for _, p := range c.ThroughputWindow(ringScanWindow) {
		if p.DecodeTokS != nil && *p.DecodeTokS > 0.001 {
			t.Errorf("idle throughput point fabricated: %v tok/s", *p.DecodeTokS)
		}
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// Scenario 2: 单请求生成 (single generating request)
// ---------------------------------------------------------------------------

func TestScenario02_SingleRequestGenerating(t *testing.T) {
	fe := newFakeEngine(t)
	start := recentEpoch(-1) // engine-side request start (wall-clock epoch s)

	doc := metricsDoc(
		metricsEngine(1),
		metricsLive("generating", liveBusy(120, 80, 0.8, 100.0, "decode", 5000.0)),
		[]any{},
		metricsTotals(fixtureEpoch, 0, 0, 0, 0),
		60.0,
	)
	fe.SetMetrics(doc)
	fe.SetSlots([]any{
		slotRow(0, "decoding", true, slotBusy(start, 120, 120, 80, 100.0, 0.05)),
		slotRow(1, "idle", false),
		slotRow(2, "idle", false),
	})

	c := newTestCollector(t, fe, newTestDB(t))
	clk := newClock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Start(ctx)
	defer c.Stop()

	// Online comes from the metrics fetch; the active list from the slots
	// fetch — wait for both to land (async pipeline).
	st := c.EngineStatus()
	driveUntil(t, c, clk, "online + 1 active request", func() bool {
		st = c.EngineStatus()
		return st.Online && len(c.RequestList()) == 1
	})
	if conc := concurrencyOf(st); conc.Running != 1 {
		t.Errorf("Concurrency.Running = %d, want 1", conc.Running)
	}

	reqs := c.RequestList()
	if len(reqs) != 1 {
		t.Fatalf("RequestList len = %d, want 1", len(reqs))
	}
	r := reqs[0]
	if r.Phase != model.PhaseDecoding {
		t.Errorf("Phase = %q, want %q", r.Phase, model.PhaseDecoding)
	}
	if r.InputTokens != 120 {
		t.Errorf("InputTokens = %d, want 120 (prompt_tokens incl. reused, §3.1)", r.InputTokens)
	}
	if r.DecodeTokS == nil || absF(*r.DecodeTokS-100.0) > 0.001 {
		t.Errorf("DecodeTokS = %v, want 100 (slot tok_s, §3.10)", derefF(r.DecodeTokS))
	}
	if r.SlotID == nil || *r.SlotID != 0 {
		t.Errorf("SlotID = %v, want 0", derefInt(r.SlotID))
	}
	// §3.10: live counts are the LATEST single request, not aggregates.
	live := c.LiveState()
	if live.State != model.PhaseDecoding {
		t.Errorf("LiveState.State = %q, want decoding", live.State)
	}
	if live.DecodeTokS == nil || absF(*live.DecodeTokS-100.0) > 0.001 {
		t.Errorf("LiveState.DecodeTokS = %v, want 100 (live.tok_s)", derefF(live.DecodeTokS))
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// Scenario 3: 双请求并发 (two concurrent requests)
// ---------------------------------------------------------------------------

func TestScenario03_DualConcurrent(t *testing.T) {
	fe := newFakeEngine(t)
	start := recentEpoch(-2)

	doc := metricsDoc(
		metricsEngine(2),
		metricsLive("generating", func(live *map[string]any) {
			(*live)["prompt_tokens"] = 200
			(*live)["generated"] = 60
			(*live)["elapsed_s"] = 1.2
			(*live)["tok_s"] = 95.0
			(*live)["phase"] = "decode"
			(*live)["slots"] = map[string]any{"total": 3, "active": 2, "queue_depth": 0}
		}),
		[]any{},
		metricsTotals(fixtureEpoch, 0, 0, 0, 0),
		80.0,
	)
	fe.SetMetrics(doc)
	fe.SetSlots([]any{
		slotRow(0, "decoding", true, slotBusy(start, 120, 120, 60, 50.0, 0.05)),
		slotRow(1, "decoding", true, slotBusy(start+0.4, 80, 80, 30, 45.0, 0.06)),
		slotRow(2, "idle", false),
	})

	c := newTestCollector(t, fe, newTestDB(t))
	clk := newClock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Start(ctx)
	defer c.Stop()

	st := c.EngineStatus()
	driveUntil(t, c, clk, "online + 2 active requests", func() bool {
		st = c.EngineStatus()
		return st.Online && len(c.RequestList()) == 2
	})
	// §4 C: concurrent speed = live.tok_s or Σ active slots; running=2 here.
	if conc := concurrencyOf(st); conc.Running != 2 {
		t.Errorf("Concurrency.Running = %d, want 2", conc.Running)
	}
	reqs := c.RequestList()
	if len(reqs) != 2 {
		t.Fatalf("RequestList len = %d, want 2 (one per active slot)", len(reqs))
	}
	for _, r := range reqs {
		if r.Phase != model.PhaseDecoding {
			t.Errorf("request %s Phase = %q, want decoding", r.ID, r.Phase)
		}
		if r.SlotID == nil {
			t.Errorf("request %s SlotID = nil, want the serving slot (§4 slot identity)", r.ID)
		}
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// Scenario 4: 预填充阶段 (prefill phase)
// ---------------------------------------------------------------------------

func TestScenario04_PrefillPhase(t *testing.T) {
	fe := newFakeEngine(t)
	start := recentEpoch(-1)

	doc := metricsDoc(
		metricsEngine(1),
		metricsLive("generating", func(live *map[string]any) {
			(*live)["prompt_tokens"] = 2048
			(*live)["generated"] = 0
			(*live)["elapsed_s"] = 0.2
			(*live)["tok_s"] = nil // prefill: no decode rate yet (§3.10)
			(*live)["phase"] = "prefill"
			(*live)["prefill_tok_s_mean"] = 5000.0 // §3.6/D input-speed source
		}),
		[]any{},
		metricsTotals(fixtureEpoch, 0, 0, 0, 0),
		30.0,
	)
	fe.SetMetrics(doc)
	prefillSlot := slotRow(0, "prefill", true)
	prefillSlot["prompt_tokens"] = 2048
	prefillSlot["prefill_done"] = 1024
	prefillSlot["generated"] = 0
	prefillSlot["started"] = start
	fe.SetSlots([]any{prefillSlot, slotRow(1, "idle", false), slotRow(2, "idle", false)})

	c := newTestCollector(t, fe, newTestDB(t))
	clk := newClock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Start(ctx)
	defer c.Stop()

	driveUntil(t, c, clk, "online + 1 prefill request", func() bool {
		return c.EngineStatus().Online && len(c.RequestList()) == 1
	})

	reqs := c.RequestList()
	if len(reqs) != 1 {
		t.Fatalf("RequestList len = %d, want 1", len(reqs))
	}
	if reqs[0].Phase != model.PhasePrefill {
		t.Errorf("Phase = %q, want prefill (§9.3 slot state mapping)", reqs[0].Phase)
	}
	if reqs[0].InputTokens != 2048 {
		t.Errorf("InputTokens = %d, want 2048", reqs[0].InputTokens)
	}
	// §3.6/D: prefill speed observable via live.prefill_tok_s_mean.
	// v1.0.3 §5 状态语义：仅预填充（无解码槽位 + phase=prefill）→
	// decode=0（标签 预填充）+ prefill 实际值；环点 decode 为 gap（nil）。
	live := c.LiveState()
	if live.PrefillTokS == nil || absF(*live.PrefillTokS-5000.0) > 0.001 {
		t.Errorf("LiveState.PrefillTokS = %v, want 5000 (§3.6)", derefF(live.PrefillTokS))
	}
	if live.DecodeTokS == nil || absF(*live.DecodeTokS) > 0.001 {
		t.Errorf("LiveState.DecodeTokS = %v during prefill-only, want 0 (§5: 标签 预填充)", derefF(live.DecodeTokS))
	}
	if live.State != model.PhasePrefill {
		t.Errorf("LiveState.State = %q during prefill-only, want prefill (§5 标签)", live.State)
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// Scenario 5: 等待队列 (waiting queue)
// ---------------------------------------------------------------------------

func TestScenario05_WaitingQueue(t *testing.T) {
	fe := newFakeEngine(t)
	start := recentEpoch(-1)

	doc := metricsDoc(
		metricsEngine(1),
		metricsLive("generating", func(live *map[string]any) {
			(*live)["prompt_tokens"] = 100
			(*live)["generated"] = 10
			(*live)["elapsed_s"] = 0.3
			(*live)["tok_s"] = 90.0
			(*live)["phase"] = "decode"
			(*live)["queued"] = 2
			(*live)["slots"] = map[string]any{"total": 3, "active": 1, "queue_depth": 2}
			(*live)["queue"] = []any{
				map[string]any{"id": "r_0002", "prompt_tokens": 500},
				map[string]any{"id": "r_0003", "prompt_tokens": 700},
			}
		}),
		[]any{},
		metricsTotals(fixtureEpoch, 0, 0, 0, 0),
		40.0,
	)
	fe.SetMetrics(doc)
	fe.SetSlots([]any{
		slotRow(0, "decoding", true, slotBusy(start, 100, 100, 10, 90.0, 0.04)),
		slotRow(1, "idle", false),
		slotRow(2, "idle", false),
	})

	c := newTestCollector(t, fe, newTestDB(t))
	clk := newClock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Start(ctx)
	defer c.Stop()

	st := c.EngineStatus()
	driveUntil(t, c, clk, "online + queued surface", func() bool {
		st = c.EngineStatus()
		return st.Online && len(c.RequestList()) == 1 &&
			concurrencyOf(st).Queued == 2
	})
	if conc := concurrencyOf(st); conc.Queued != 2 {
		t.Errorf("Concurrency.Queued = %d, want 2 (live.queued)", conc.Queued)
	}
	live := c.LiveState()
	if live.Queued == nil || *live.Queued != 2 {
		t.Errorf("LiveState.Queued = %v, want 2", live.Queued)
	}
	// §4: the active list carries ACTIVE requests only; queued members need
	// not appear (the queue depth above is the observable).
	if len(c.RequestList()) != 1 {
		t.Errorf("RequestList len = %d, want 1 active", len(c.RequestList()))
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// Scenario 6: 短请求 (< 采集间隔) — completes entirely between two ticks
// ---------------------------------------------------------------------------

func TestScenario06_ShortRequestBetweenTicks(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	// Wall-clock timestamps: started 2s ago, finished 1.6s ago — inside the
	// collector's 60s completed-request display window (mapping.go
	// recentDoneWindow).
	t0 := recentEpoch(-2)

	// The request started AND completed between ticks: visible only via the
	// requests[] ring + stepped totals (§2), never via a slot poll.
	entry := metricsRequestEntry("r_0001", 0, t0, 0.4, "stop", 90, 10, 40, 120.0, 100.0, 0.03)
	fe.AddCompletedRequest(entry)

	c := newTestCollector(t, fe, db)
	clk := newClock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Start(ctx)
	defer c.Stop()

	// The tick that picks up the metrics result commits the ring-diff row and
	// flips Online in the same Tick — rows are readable right after.
	driveOnline(t, c, clk)

	// §4 完成检测: ring-diff must still commit it — no request lost.
	rows := requestLogRows(t, db)
	if len(rows) != 1 {
		t.Fatalf("request_log rows = %d, want 1 (short request must not be lost)", len(rows))
	}
	row := rows[0]
	wantID := reqID(fixtureEpoch, fixtureCommit, fixtureEpoch, 1)
	if row.ID != wantID {
		t.Errorf("row ID = %q, want %q (§4: <instance>:r_NNNN)", row.ID, wantID)
	}
	if row.EngineInstanceID != instanceID(fixtureEpoch, fixtureCommit, fixtureEpoch) {
		t.Errorf("EngineInstanceID = %q, want %q", row.EngineInstanceID, instanceID(fixtureEpoch, fixtureCommit, fixtureEpoch))
	}
	if row.Status != "completed" {
		t.Errorf("Status = %q, want completed", row.Status)
	}
	if row.InputTokens != 90 || row.OutputTokens != 40 || row.CachedTokens != 10 {
		t.Errorf("tokens = in%d/out%d/cached%d, want 90/40/10 (§3.1: prompt includes reused)",
			row.InputTokens, row.OutputTokens, row.CachedTokens)
	}
	if row.TotalTokens != 130 {
		t.Errorf("TotalTokens = %d, want 130 (input 90 + output 40, §3.2)", row.TotalTokens)
	}
	// The completed request leaves the active slots and surfaces in the 60s
	// completed-request display window (mapping.go mapCompletedRequests —
	// "<since>-<commit>:r_NNNN" display id, PhaseCompleted, prompt incl. reused).
	reqs := c.RequestList()
	if len(reqs) != 1 {
		t.Fatalf("RequestList len = %d, want 1 (completed request displayed for 60s)", len(reqs))
	}
	if want := displayPrefix() + "r_0001"; reqs[0].ID != want {
		t.Errorf("displayed ID = %q, want %q (polling.go instancePrefixLocked 2-segment display anchor)", reqs[0].ID, want)
	}
	if reqs[0].Phase != model.PhaseCompleted {
		t.Errorf("Phase = %q, want completed (§4 display window)", reqs[0].Phase)
	}
	if reqs[0].InputTokens != 90 || reqs[0].OutputTokens != 40 {
		t.Errorf("displayed tokens = in%d/out%d, want 90/40", reqs[0].InputTokens, reqs[0].OutputTokens)
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// Scenario 7: 取消 (cancellation — partial accounting)
// ---------------------------------------------------------------------------

func TestScenario07_Cancellation(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	t0 := recentEpoch(-3)

	// Cancelled mid-decode (§3.5: partial prompt billed, seen=min(len,reused+read));
	// finish reason distinguishes it from natural completion. NOTE: the
	// finish vocabulary must map to interrupted — "cancelled" per D's
	// mapFinish (engine.go:149); unknown words like "stopped" default to
	// completed and would silently pass a wrong assertion.
	entry := metricsRequestEntry("r_0001", 1, t0, 2.0, "cancelled", 300, 100, 25, 900.0, 0.0, 0.05)
	fe.AddCompletedRequest(entry)

	c := newTestCollector(t, fe, db)
	clk := newClock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Start(ctx)
	defer c.Stop()

	driveOnline(t, c, clk)

	rows := requestLogRows(t, db)
	if len(rows) != 1 {
		t.Fatalf("request_log rows = %d, want 1", len(rows))
	}
	row := rows[0]
	// §3.5: cancellation still bills the seen prompt — never zero, never the
	// full hypothetical prompt.
	if row.InputTokens != 300 {
		t.Errorf("cancelled InputTokens = %d, want 300 (partial prompt billed, §3.5)", row.InputTokens)
	}
	if row.OutputTokens != 25 {
		t.Errorf("cancelled OutputTokens = %d, want 25", row.OutputTokens)
	}
	if row.Status != "interrupted" {
		t.Errorf("cancelled Status = %q, want interrupted (§4 status enum)", row.Status)
	}
	if row.FinishReason == nil || *row.FinishReason != "cancelled" {
		t.Errorf("FinishReason = %v, want \"cancelled\"", derefStr(row.FinishReason))
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// Scenario 8: 槽位复用 (slot reuse — (slot, started, id) disambiguation)
// ---------------------------------------------------------------------------

func TestScenario08_SlotReuse(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	t0 := recentEpoch(-120) // first request finished ~119s ago (outside the 60s display window — DB-only assertion)

	// Two sequential requests on the SAME slot 0 with different starts.
	// Add in engine ring order (oldest first → newest ends up on top).
	first := metricsRequestEntry("r_0001", 0, t0, 1.0, "stop", 100, 0, 50, 500.0, 50.0, 0.05)
	second := metricsRequestEntry("r_0002", 0, recentEpoch(-60), 2.0, "stop", 80, 20, 40, 300.0, 20.0, 0.04)
	fe.AddCompletedRequest(first)
	fe.AddCompletedRequest(second)

	c := newTestCollector(t, fe, db)
	clk := newClock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Start(ctx)
	defer c.Stop()

	driveOnline(t, c, clk)

	rows := requestLogRows(t, db)
	if len(rows) != 2 {
		t.Fatalf("request_log rows = %d, want 2 (slot reuse must not merge/lose)", len(rows))
	}
	ids := map[string]bool{}
	for _, r := range rows {
		ids[r.ID] = true
		if r.EngineInstanceID != instanceID(fixtureEpoch, fixtureCommit, fixtureEpoch) {
			t.Errorf("row %s instance = %q, want one instance", r.ID, r.EngineInstanceID)
		}
	}
	if !ids[reqID(fixtureEpoch, fixtureCommit, fixtureEpoch, 1)] || !ids[reqID(fixtureEpoch, fixtureCommit, fixtureEpoch, 2)] {
		t.Errorf("row ids = %v, want r_0001 and r_0002 (§4)", ids)
	}
	// Totals stepped by both completions (§2).
	doc := fe.GetMetrics()
	totals := doc["totals"].(map[string]any)
	if toInt64(totals["requests"]) != 2 {
		t.Errorf("totals.requests = %v, want 2", totals["requests"])
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// Scenario 9: 完成落库 (completion persistence via CommitRequests)
// ---------------------------------------------------------------------------

func TestScenario09_CompletionPersistence(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	t0 := recentEpoch(-30) // wall-clock rows → same-day aggregation sees them

	// Two completions arrive across two ticks.
	fe.AddCompletedRequest(metricsRequestEntry("r_0002", 0, recentEpoch(-20), 1.0, "stop", 100, 0, 50, 0, 50, 0))
	c := newTestCollector(t, fe, db)
	clk := newClock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Start(ctx)
	defer c.Stop()

	driveOnline(t, c, clk) // the pickup tick commits r_0002
	rows := driveUntilRows(t, c, clk, db, 1)
	if len(rows) != 1 || rows[0].ID != reqID(fixtureEpoch, fixtureCommit, fixtureEpoch, 2) {
		t.Fatalf("phase-1 rows = %+v, want exactly r_0002", rows)
	}

	fe.AddCompletedRequest(metricsRequestEntry("r_0001", 1, t0, 1.0, "stop", 200, 50, 80, 0, 80, 0))
	_ = clk.Advance(time.Second)
	rows = driveUntilRows(t, c, clk, db, 2) // commits r_0001

	if len(rows) != 2 {
		t.Fatalf("request_log rows = %d, want 2", len(rows))
	}
	// aggregateToday prefers the channel-A daily_usage row (today_test.go), and
	// channel A counts only the POST-connection completion: r_0002 was already in
	// the engine totals when the collector first polled, so it is baked into
	// channel A's first-observation baseline and never re-applied as a delta. It IS
	// persisted to request_log (channel B — asserted above), but the daily_usage
	// row exists, so "today" = r_0001 only (prompt 200 + output 80 = 280). The old
	// 430/2 expectation relied on the channel-B fallback firing, which only happened
	// when the fixture-epoch clock left daily_usage[wallToday] empty.
	today := c.Today()
	if today.RequestCount != 1 {
		t.Errorf("Today.RequestCount = %d, want 1", today.RequestCount)
	}
	if today.TotalTokens != 280 { // r_0001: prompt 200 + output 80
		t.Errorf("Today.TotalTokens = %d, want 280", today.TotalTokens)
	}
	if today.InputTokens != 200 || today.OutputTokens != 80 || today.CachedTokens != 50 {
		t.Errorf("Today tokens = in%d/out%d/cached%d, want 200/80/50",
			today.InputTokens, today.OutputTokens, today.CachedTokens)
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// Scenario 10: 速率数学 — cumulative 1000→1150 over 1.5s = 100 tok/s (NOT 150)
// ---------------------------------------------------------------------------

func TestScenario10_RateMath(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)

	c := newTestCollector(t, fe, db)
	clk := newClock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Start(ctx)
	defer c.Stop()

	// t0: cumulative baseline written=1000 (engine history), idle.
	fe.SetTotals(1000, 5000, 1000, 20)
	driveOnline(t, c, clk) // baseline written into D's counters (delta 0, no rows)

	// t0+1.5s: one request completes with output=150 → totals step 1000→1150
	// (§2: totals only step on completion). Engine self-reports
	// decode_tok_s=100.0 (150 tok / 1.5 s duration).
	clk.Advance(1500 * time.Millisecond)
	fe.AddCompletedRequest(metricsRequestEntry("r_0021", 0,
		recentEpoch(-3.5), 1.5, "stop", 150, 0, 150, 0, 100.0, 0.05))
	rows := driveUntilRows(t, c, clk, db, 1)

	// (a) Precise math: the committed request's rate is 100 tok/s — engine
	//     self-report and output÷duration must agree (§3.11/E).
	doc := fe.GetMetrics()
	if got := toInt64(doc["totals"].(map[string]any)["written"]); got != 1150 {
		t.Errorf("fixture sanity: totals.written = %d, want 1150", got)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	if rows[0].DecodeTokS == nil || absF(*rows[0].DecodeTokS-100.0) > 0.5 {
		t.Errorf("committed DecodeTokS = %v, want ≈100 (150 tok / 1.5 s)", derefF(rows[0].DecodeTokS))
	}
	if rows[0].DurationMs != 1500 {
		t.Errorf("DurationMs = %d, want 1500", rows[0].DurationMs)
	}

	// (b) The 150 trap: a naive 150-token "spike" must NEVER appear on any
	//     observable rate surface. Cumulative 1000→1150 over the true 1.5s
	//     span is 100 tok/s (§7 scenario 10; §2: totals diff is not a
	//     real-time rate; §4 G: no fabricated peaks).
	for _, p := range c.ThroughputWindow(ringScanWindow) {
		if p.DecodeTokS != nil && *p.DecodeTokS > 110.0 {
			t.Errorf("throughput point = %.1f tok/s > 110 — the 150-token spike leaked", *p.DecodeTokS)
		}
		if p.PrefillTokS != nil && *p.PrefillTokS > 110.0 {
			t.Errorf("prefill point = %.1f tok/s > 110 — spike leaked into prefill surface", *p.PrefillTokS)
		}
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// Small shared helpers (package-wide)
// ---------------------------------------------------------------------------

func derefStr(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

func derefI64(p *int64) int64 {
	if p == nil {
		return -1
	}
	return *p
}

func derefInt(p *int) int {
	if p == nil {
		return -1
	}
	return *p
}

func derefF(p *float64) float64 {
	if p == nil {
		return -1
	}
	return *p
}

func absF(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}
