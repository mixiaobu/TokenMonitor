// channelb_test.go — Phase 3.5 通道 B (/api/monitor detail source) tests.
//
// Covers contract §四/§六/§七 and §十 tests 1/11:
//   - 单源切换: /api/monitor list is the sole detail-row source when the probe
//     confirms it; requests[] is the fallback.
//   - 去重 (§七): only terminal (completed/error) rows commit; the seen-set makes
//     replays idempotent; in-progress ids are tracked, never committed.
//   - 正文 (§四): one ?id= per new terminal id, ≤8/tick, 404 tolerated (row
//     stands, content absent); only output/reasoning/tool_calls are stored.
//   - 自适应频率 (§四): the 3s/30s/120s ladder keyed off activity.
//   - 能力识别 (§六): 404 → fallback; capacity/shape recorded.
//   - deque 溢出 (§七): an in-progress id evicted before completing → gap.
//   - mapMonitorRecord 字段映射 (含 TTFT 秒→毫秒)。
//
// All tests run against the fake engine + a temp-file DB; the user monitor.db is
// never touched.

package basalt

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"tokenmonitor/internal/storage"
)

// chBRec builds one /api/monitor record in the engine's _detail shape (the fake
// serves the same map for the list view and the ?id= content view). Terminal
// states (completed/error) carry output/reasoning/tool_calls; non-queued records
// carry input so the content-capability probe (?id= carries "input") confirms.
func chBRec(id, state string) map[string]any {
	rec := map[string]any{
		"id":            id,
		"model":         fixtureModel,
		"state":         state,
		"started_at":    float64(fixtureEpoch),
		"finished_at":   float64(fixtureEpoch + 2),
		"wallclock_s":   2.0,
		"first_token_s": 0.5,
		"http_status":   float64(200),
		"usage": map[string]any{
			"prompt_tokens":         float64(90),
			"completion_tokens":     float64(10),
			"total_tokens":          float64(100),
			"prompt_tokens_details": map[string]any{"cached_tokens": float64(40)},
		},
		"timings": map[string]any{
			"cache_n":              float64(40),
			"prompt_n":             float64(50),
			"prompt_ms":            float64(500),
			"predicted_ms":         float64(80),
			"predicted_per_second": float64(125.0),
		},
	}
	if state == "completed" || state == "error" {
		rec["output"] = "answer-" + id
		rec["reasoning"] = "think-" + id
		rec["tool_calls"] = []any{map[string]any{"name": "fn", "arguments": map[string]any{"x": 1}}}
	}
	if state != "queued" {
		rec["input"] = "prompt-" + id
	}
	return rec
}

// chBInstanceID renders the composite instance anchor the fake /metrics produces
// (since == started == fixtureEpoch; see reqID's contract note).
func chBInstanceID() string {
	return instanceID(fixtureEpoch, fixtureCommit, fixtureEpoch)
}

// chBStart boots a collector against a fake engine seeded with the given
// /api/monitor deque, starts it, and drives it online (the connect-edge probe
// fires on the first successful /metrics). Returns the concrete collector and
// the synthetic clock so the caller can keep driving.
func chBStart(t *testing.T, fe *fakeEngine, db *storage.DB, records []map[string]any, inFlight int) (*BasaltCollector, *clock) {
	t.Helper()
	if records != nil {
		fe.SetMonitorRecords(records, inFlight)
	}
	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)
	driveOnline(t, c, clk)
	bc, ok := c.(*BasaltCollector)
	if !ok {
		t.Fatalf("collector concrete type = %T, want *BasaltCollector", c)
	}
	return bc, clk
}

// ---------------------------------------------------------------------------
// §七 去重: only terminal rows commit; replays are idempotent.
// ---------------------------------------------------------------------------

func TestChannelB_OnlyTerminalAndDedup(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	// One terminal + one in-progress record. Only the terminal row may commit.
	c, clk := chBStart(t, fe, db, []map[string]any{
		chBRec("done1", "completed"),
		chBRec("gen1", "generating"),
	}, 1)

	rows := driveUntilRows(t, c, clk, db, 1)
	if len(rows) != 1 {
		t.Fatalf("committed %d rows, want 1 (only terminal)", len(rows))
	}
	if want := chBInstanceID() + ":done1"; rows[0].ID != want {
		t.Errorf("row ID = %q, want %q", rows[0].ID, want)
	}
	if rows[0].InputTokens != 90 || rows[0].OutputTokens != 10 || rows[0].CachedTokens != 40 {
		t.Errorf("token mapping wrong: in=%d out=%d cached=%d", rows[0].InputTokens, rows[0].OutputTokens, rows[0].CachedTokens)
	}

	// Force several more list polls (replays of the SAME deque). The seen-set
	// must keep the row count at exactly 1 — never double-commit. Advance past
	// the LARGEST ladder step (120s) so a re-poll fires regardless of which
	// clock domain seeded lastActivity (test-harness wall clock vs synthetic).
	for i := 0; i < 3; i++ {
		clk.Advance(121 * time.Second)
		tick(t, c, clk.Now())
	}
	if got := len(requestLogRows(t, db)); got != 1 {
		t.Fatalf("after replays committed %d rows, want 1 (dedup idempotent)", got)
	}
	// The in-progress id must still be uncommitted and NOT counted as a gap
	// (it is still in the deque, not evicted).
	if gaps := gapsOfKind(t, db, "deque_overflow"); len(gaps) != 0 {
		t.Errorf("deque_overflow gaps = %d, want 0 (in-progress still in deque)", len(gaps))
	}
}

// ---------------------------------------------------------------------------
// §四 正文: content stored (output/reasoning/tool_calls), 404 tolerated.
// ---------------------------------------------------------------------------

func TestChannelB_ContentStoredAnd404Tolerant(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	// "gone" is in the deque but its ?id= content view 404s (buffer never kept).
	fe.SetMonitorContent404("gone")
	c, clk := chBStart(t, fe, db, []map[string]any{
		chBRec("keep1", "completed"),
		chBRec("gone", "completed"),
	}, 0)

	// Both rows commit regardless of content availability.
	driveUntilRows(t, c, clk, db, 2)

	// "keep1" content stored (output/reasoning/tool_calls; input NOT stored).
	got, err := db.GetRequestContent(chBInstanceID() + ":keep1")
	if err != nil {
		t.Fatalf("GetRequestContent(keep1): %v", err)
	}
	if got.OutputText != "answer-keep1" || got.ReasoningText != "think-keep1" {
		t.Errorf("content mismatch: output=%q reasoning=%q", got.OutputText, got.ReasoningText)
	}
	if !strings.Contains(got.ToolCallsJSON, "\"fn\"") {
		t.Errorf("tool_calls not stored: %q", got.ToolCallsJSON)
	}

	// "gone" content 404 → row stands, content absent (never retried).
	if _, err := db.GetRequestContent(chBInstanceID() + ":gone"); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("gone content = %v, want sql.ErrNoRows (404 tolerated)", err)
	}
	// The row for "gone" still exists in request_log.
	if rows := requestLogRows(t, db); len(rows) != 2 {
		t.Fatalf("request_log rows = %d, want 2 (404 content does not drop the row)", len(rows))
	}
}

// ---------------------------------------------------------------------------
// §四 自适应频率: the 3s/30s/120s ladder (unit).
// ---------------------------------------------------------------------------

func TestChannelB_AdaptiveLadder(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	c := newTestCollector(t, fe, db).(*BasaltCollector)
	now := time.Unix(fixtureEpoch, 0)

	c.mu.Lock()
	defer c.mu.Unlock()
	c.chB.lastActivity = 0
	if got := c.chBAdaptiveSecs(now); got != 120 {
		t.Errorf("no-activity ladder = %d, want 120 (idle)", got)
	}
	c.chB.lastActivity = now.Add(-10 * time.Second).UnixMilli() // <5min
	if got := c.chBAdaptiveSecs(now); got != 3 {
		t.Errorf("active ladder = %d, want 3", got)
	}
	c.chB.lastActivity = now.Add(-10 * time.Minute).UnixMilli() // ≥5min <30min
	if got := c.chBAdaptiveSecs(now); got != 30 {
		t.Errorf("quiet ladder = %d, want 30", got)
	}
	c.chB.lastActivity = now.Add(-60 * time.Minute).UnixMilli() // ≥30min
	if got := c.chBAdaptiveSecs(now); got != 120 {
		t.Errorf("idle ladder = %d, want 120", got)
	}
}

// ---------------------------------------------------------------------------
// §六 能力识别: 404 → fallback to requests[]; status reflects the fallback.
// ---------------------------------------------------------------------------

func TestChannelB_FallbackToRequests(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	// Do NOT seed monitorRecords → /api/monitor 404s → probe falls back.
	fe.AddCompletedRequest(metricsRequestEntry("r_0001", 0, recentEpoch(-5), 1.0, "stop",
		90, 10, 40, 500.0, 80.0, 0.05))
	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)
	driveOnline(t, c, clk)

	rows := driveUntilRows(t, c, clk, db, 1)
	if len(rows) != 1 || !strings.Contains(rows[0].ID, "r_0001") {
		t.Fatalf("fallback rows = %+v, want the requests[] r_0001 row", rows)
	}

	bc := c.(*BasaltCollector)
	st := bc.ChannelBStatus()
	if st.AdaptiveSecs != int(bc.engineMS/1000) {
		t.Errorf("fallback AdaptiveSecs = %d, want /metrics cadence %d", st.AdaptiveSecs, int(bc.engineMS/1000))
	}
	if st.LastError == nil || !strings.Contains(*st.LastError, "404") {
		t.Errorf("fallback LastError = %v, want a 404 note", st.LastError)
	}
}

// ---------------------------------------------------------------------------
// §七 deque 溢出: an in-progress id evicted before completing → gap.
// ---------------------------------------------------------------------------

func TestChannelB_DequeOverflowGap(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	// First poll: one in-progress record (tracked, not committed).
	c, clk := chBStart(t, fe, db, []map[string]any{chBRec("gen1", "generating")}, 1)

	// Second poll: "gen1" is gone from the deque (evicted before completing).
	fe.SetMonitorRecords([]map[string]any{}, 0)
	// Advance past the LARGEST ladder step (120s) so the re-poll fires regardless
	// of which clock domain seeded lastActivity (harness wall clock vs synthetic).
	clk.Advance(121 * time.Second)
	driveUntil(t, c, clk, "deque_overflow gap", func() bool {
		return len(gapsOfKind(t, db, "deque_overflow")) >= 1
	})

	gaps := gapsOfKind(t, db, "deque_overflow")
	if len(gaps) != 1 {
		t.Fatalf("deque_overflow gaps = %d, want 1", len(gaps))
	}
	if gaps[0].AffectedEstimate != 1 {
		t.Errorf("deque_overflow affected = %d, want 1", gaps[0].AffectedEstimate)
	}
}

// ---------------------------------------------------------------------------
// §十 test 1: the list source is NOT capped at the 12-entry requests[] ring.
// 100 completed records in the deque → all 100 commit.
// ---------------------------------------------------------------------------

func TestChannelB_ListNotLimitedToRing100(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	recs := make([]map[string]any, 0, 100)
	for i := 0; i < 100; i++ {
		recs = append(recs, chBRec(fmtHexID(i), "completed"))
	}
	c, clk := chBStart(t, fe, db, recs, 0)

	rows := driveUntilRows(t, c, clk, db, 100)
	if len(rows) != 100 {
		t.Fatalf("committed %d rows, want 100 (deque ⊇ 12-entry ring)", len(rows))
	}
}

// ---------------------------------------------------------------------------
// §十 test 11: capacity auto-detection + replay dedup (capacity 12 deque).
// ---------------------------------------------------------------------------

func TestChannelB_CapacityAndReplayDedup(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	fe.SetMonitorCapacity(12)
	recs := make([]map[string]any, 0, 12)
	for i := 0; i < 12; i++ {
		recs = append(recs, chBRec(fmtHexID(i), "completed"))
	}
	c, clk := chBStart(t, fe, db, recs, 0)

	driveUntilRows(t, c, clk, db, 12)
	c.mu.Lock()
	cap := c.chB.capacity
	c.mu.Unlock()
	if cap != 12 {
		t.Errorf("capacity = %d, want 12", cap)
	}
	// Replay the identical deque: dedup keeps it at 12. Advance past the largest
	// ladder step (120s) so a re-poll fires regardless of the clock domain that
	// seeded lastActivity (harness wall clock vs synthetic).
	for i := 0; i < 6; i++ {
		clk.Advance(121 * time.Second)
		tick(t, c, clk.Now())
	}
	if got := len(requestLogRows(t, db)); got != 12 {
		t.Fatalf("after replays = %d rows, want 12 (dedup)", got)
	}
}

// ---------------------------------------------------------------------------
// mapMonitorRecord 字段映射 (research §6.6 方案 A), 含 TTFT 秒→毫秒。
// ---------------------------------------------------------------------------

func TestChannelB_MapMonitorRecordFields(t *testing.T) {
	rec := chBRec("abc123", "completed")
	rec["first_token_s"] = 2.168 // live-engine value: seconds
	row := mapMonitorRecord(rec, "inst-1")

	if row.ID != "inst-1:abc123" {
		t.Errorf("ID = %q, want inst-1:abc123", row.ID)
	}
	if row.Status != "completed" {
		t.Errorf("Status = %q, want completed", row.Status)
	}
	if row.InputTokens != 90 || row.OutputTokens != 10 || row.CachedTokens != 40 {
		t.Errorf("tokens wrong: in=%d out=%d cached=%d", row.InputTokens, row.OutputTokens, row.CachedTokens)
	}
	if row.PrefillTokens == nil || *row.PrefillTokens != 50 {
		t.Errorf("prefill = %v, want 50 (90-40)", row.PrefillTokens)
	}
	// total = input + output（E 9203 缺陷：列表源行缺 total → 0）。
	if row.TotalTokens != 100 {
		t.Errorf("TotalTokens = %d, want 100 (90+10)", row.TotalTokens)
	}
	// TTFT: first_token_s=2.168s → 2168ms (±1).
	if row.TTFTMs == nil {
		t.Fatalf("TTFTMs = nil, want ~2168")
	}
	if d := *row.TTFTMs - 2168; d < -1 || d > 1 {
		t.Errorf("TTFTMs = %f, want ~2168 (seconds × 1000)", *row.TTFTMs)
	}
	// wallclock_s=2.0 → duration 2000ms.
	if row.DurationMs != 2000 {
		t.Errorf("duration = %d, want 2000 (wallclock_s × 1000)", row.DurationMs)
	}
	if row.DecodeTokS == nil || *row.DecodeTokS != 125.0 {
		t.Errorf("decode_tok_s = %v, want 125.0", row.DecodeTokS)
	}
	// error state → failed.
	recErr := chBRec("err1", "error")
	if r := mapMonitorRecord(recErr, "inst-1"); r.Status != "failed" {
		t.Errorf("error state Status = %q, want failed", r.Status)
	}
}

// fmtHexID renders a deterministic unique 12-char hex-style id.
func fmtHexID(i int) string {
	const digits = "0123456789abcdef"
	b := []byte("000000000000")
	n := i
	for j := len(b) - 1; j >= 0 && n > 0; j-- {
		b[j] = digits[n%16]
		n /= 16
	}
	return string(b)
}

// chBProbeSettled drives the collector until the channel-B capability probe has
// run (c.chB.probed), then reports whether the /api/monitor list source was
// activated (listActive). A shape-gate failure (capacity<12, missing model,
// terminal record missing usage/timings/started_at/finished_at) falls back to
// requests[] → listActive=false; a legal envelope (incl. an empty list) →
// listActive=true.
func chBProbeSettled(t *testing.T, c *BasaltCollector, clk *clock) bool {
	t.Helper()
	driveUntil(t, c, clk, "channel-B capability probe to settle", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.chB.probed
	})
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.chB.listActive
}

// ---------------------------------------------------------------------------
// §六 capability gating (chBShapeCheck): capacity≥12 hard gate, required field
// set, model field. A shape mismatch → fall back to requests[].
// ---------------------------------------------------------------------------

func TestChannelB_ShapeGate_CapacityTooSmall(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	fe.SetMonitorCapacity(11) // deque < 12-entry requests[] ring → no advantage
	c, clk := chBStart(t, fe, db, []map[string]any{chBRec(fmtHexID(0), "completed")}, 0)
	if chBProbeSettled(t, c, clk) {
		t.Errorf("listActive = true, want false (capacity=11 < 12 → fallback to requests[])")
	}
}

func TestChannelB_ShapeGate_MissingModel(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	rec := chBRec(fmtHexID(0), "completed")
	delete(rec, "model") // per-model dedup needs a non-empty model
	c, clk := chBStart(t, fe, db, []map[string]any{rec}, 0)
	if chBProbeSettled(t, c, clk) {
		t.Errorf("listActive = true, want false (record missing model → fallback to requests[])")
	}
}

func TestChannelB_ShapeGate_TerminalMissingUsage(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	rec := chBRec(fmtHexID(0), "completed") // terminal, but usage stripped
	delete(rec, "usage")
	c, clk := chBStart(t, fe, db, []map[string]any{rec}, 0)
	if chBProbeSettled(t, c, clk) {
		t.Errorf("listActive = true, want false (terminal record missing usage → fallback to requests[])")
	}
}

func TestChannelB_ShapeGate_EmptyListPasses(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	c, clk := chBStart(t, fe, db, []map[string]any{}, 0) // legal: engine up, no requests yet
	if !chBProbeSettled(t, c, clk) {
		t.Errorf("listActive = false, want true (empty list is legal → list enabled)")
	}
}

// ---------------------------------------------------------------------------
// R3 真缺陷回归（E 9203）：双源并存单行 + total 正确。
//
// 真实引擎的 /api/monitor 记录 id 是随机 hex，与 /metrics requests[] 的
// r_NNNN 是两个 id 空间——行主键不同。旧实现：列表源激活后 requests[] 完成
// 行仍走直接提交 → 同一请求落两行（r_ 行 total 正确、hex 行 total=0 且
// (in,out) 成对重复）。新实现：列表激活期间缓冲，排空/提交路径按 started_at
// 跨源去重 → 单行。
// ---------------------------------------------------------------------------

func TestChannelB_DualSourceSingleRowAndTotal(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	start := recentEpoch(-3)
	// 列表源记录：hex id（与 requests[] 的 r_0070 同一请求、同一 started_at）。
	hexRec := chBRec("abc80127329", "completed")
	hexRec["started_at"] = start
	hexRec["finished_at"] = start + 2
	c, clk := chBStart(t, fe, db, []map[string]any{hexRec}, 0)
	// 探测已确认列表源（hex 行已提交）。现在同一请求出现在 requests[] 环。
	fe.AddCompletedRequest(metricsRequestEntry("r_0070", 0, start, 2.0, "stop",
		90, 10, 40, 500.0, 80.0, 0.05))
	// 越过最大阶梯档确保列表重轮询（排空缓冲行）。
	clk.Advance(121 * time.Second)
	tick(t, c, clk.Now())

	rows := requestLogRows(t, db)
	if len(rows) != 1 {
		t.Fatalf("行数 = %d, want 1（双源单行；旧实现会得 2：r_0070 行 + hex 行）: %+v", len(rows), rows)
	}
	if want := chBInstanceID() + ":abc80127329"; rows[0].ID != want {
		t.Errorf("row ID = %q, want %q（列表源 hex 行）", rows[0].ID, want)
	}
	if rows[0].TotalTokens != 100 {
		t.Errorf("TotalTokens = %d, want 100（in 90 + out 10；缺陷形状为 total=0）", rows[0].TotalTokens)
	}
	if rows[0].InputTokens != 90 || rows[0].OutputTokens != 10 {
		t.Errorf("in/out = %d/%d, want 90/10", rows[0].InputTokens, rows[0].OutputTokens)
	}
}

// TestChannelB_DegradeWindowNoDuplicate 降级窗口与列表重激活的跨源去重：
//  1. 列表源提交 hex 行 → 连续 5 次列表失败降级回 requests[]；
//  2. 新请求同时进入环与 deque → 降级稳态下环行提交（r_ id，跨源台账不
//     误杀）；
//  3. 引擎重连 → 探测重确认列表源 → deque 里该请求的 hex 记录被环台账
//     反向去重（不以 hex id 重落一行）。
//
// 旧实现：步骤 2 的环行与 deque 中既有请求都可能双落（id 空间不同）。
func TestChannelB_DegradeWindowNoDuplicate(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	start1 := recentEpoch(-6)
	start2 := recentEpoch(-3)
	rec1 := chBRec("abc80127329", "completed")
	rec1["started_at"] = start1
	rec1["finished_at"] = start1 + 2
	c, clk := chBStart(t, fe, db, []map[string]any{rec1}, 0)
	if rows := requestLogRows(t, db); len(rows) != 1 {
		t.Fatalf("初始提交行数 = %d, want 1（列表源 hex 行）", len(rows))
	}

	// 连续 5 次列表失败（越过阶梯档逐次触发）→ 降级回 requests[]。
	fe.ForceStatus("/api/monitor", 500)
	for i := 0; i < 5; i++ {
		clk.Advance(4 * time.Second)
		tick(t, c, clk.Now())
	}
	bc := c // chBStart 返回具体 *BasaltCollector
	bc.mu.Lock()
	listActive := bc.chB.listActive
	bc.mu.Unlock()
	if listActive {
		t.Fatalf("5 次列表失败后 listActive = true, want false（应降级）")
	}

	// 新请求 r_0071 同时进入环与 deque → 降级稳态：环行提交一次。
	fe.AddCompletedRequest(metricsRequestEntry("r_0071", 1, start2, 2.0, "stop",
		90, 10, 40, 500.0, 80.0, 0.05))
	rec2 := chBRec("def80127330", "completed")
	rec2["started_at"] = start2
	rec2["finished_at"] = start2 + 2
	fe.SetMonitorRecords([]map[string]any{rec2, rec1}, 0)
	clk.Advance(4 * time.Second)
	tick(t, c, clk.Now())

	rows := requestLogRows(t, db)
	if len(rows) != 2 {
		t.Fatalf("降级稳态行数 = %d, want 2（hex rec1 + 环 r_0071）: %+v", len(rows), rows)
	}
	var r0071 *storage.RequestLogRow
	for i := range rows {
		if strings.Contains(rows[i].ID, "r_0071") {
			r0071 = &rows[i]
		}
	}
	if r0071 == nil {
		t.Fatalf("缺少 r_0071 环行: %+v", rows)
	}
	if r0071.TotalTokens != 130 {
		t.Errorf("r_0071 TotalTokens = %d, want 130 (90+40)", r0071.TotalTokens)
	}

	// 引擎重连 → 连接边沿重武装探测 → 列表源复确认：deque 中 r_0071 的 hex
	// 记录被环台账反向去重 → 仍是 2 行（不得出现 def80127330 行）。
	fe.SetDown(true)
	clk.Advance(2 * time.Second)
	tick(t, c, clk.Now())
	fe.SetDown(false)
	fe.ForceStatus("/api/monitor", 0)
	clk.Advance(2 * time.Second)
	tick(t, c, clk.Now())
	driveUntil(t, c, clk, "list re-activation", func() bool {
		bc.mu.Lock()
		defer bc.mu.Unlock()
		return bc.chB.listActive
	})
	clk.Advance(121 * time.Second)
	tick(t, c, clk.Now())
	rows = requestLogRows(t, db)
	if len(rows) != 2 {
		t.Fatalf("重激活后行数 = %d, want 2（hex rec2 应被环台账去重）: %+v", len(rows), rows)
	}
	for _, r := range rows {
		if strings.Contains(r.ID, "def80127330") {
			t.Errorf("重激活后出现 hex 重复行 %q（r_0071 已提交过）", r.ID)
		}
	}
}
