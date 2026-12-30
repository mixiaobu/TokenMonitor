// channela_test.go — Phase 3.5 通道 A(累计 totals → daily_usage/usage_hourly)
// 采集器侧测试(契约 §三)。
//
// 分工:storage.ApplyChannelADelta 拥有 delta/checkpoint/gap/daily-upsert;
// 采集器(chATick)只采样 + 记录展示状态。这些测试用 fe.SetTotals 直接控制
// 六个累计计数器(不经过 requests[] 环),因此 daily_usage 只由通道 A 写入
// (无 request_log 行 → 无 CommitRequests refresh 干扰),可以干净地断言:
//
//   - 首观测只建基线、不聚合(contract §三:监控前窗口不回填);
//   - delta 加性落入 daily_usage(按采样本地日);
//   - 计数器回退记 counter_reset gap + 重基线,绝不回减聚合;
//   - 幂等重放(no_change)不重复记账;
//   - db==nil / Options.ChannelA=false 静默跳过,绝不伪造;
//   - ChannelAStatus() 展示字段。
//
// Ownership: agent-collector。
package basalt

import (
	"database/sql"
	"testing"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/collector/basalt/metrics"
	"tokenmonitor/internal/model"
	"tokenmonitor/internal/storage"
)

// ---------------------------------------------------------------------------
// 断言辅助(直读 DB 文件,modernc.org/sqlite 支持第二读连接)
// ---------------------------------------------------------------------------

// channelACheckpoint reads the collector_checkpoints row (the test collector
// watches exactly one engine instance). ok=false when no checkpoint exists yet.
func channelACheckpoint(t *testing.T, db *storage.DB) (storage.Checkpoint, bool) {
	t.Helper()
	sqlDB, err := sql.Open("sqlite", db.Path())
	if err != nil {
		t.Fatalf("open db for channel-A checkpoint: %v", err)
	}
	defer sqlDB.Close()
	var cp storage.Checkpoint
	err = sqlDB.QueryRow(`SELECT instance_id, last_request_id_seq, totals_requests_at_checkpoint,
		totals_prompt_at_checkpoint, COALESCE(totals_cached_at_checkpoint,0),
		COALESCE(totals_written_at_checkpoint,0), COALESCE(totals_prompt_ms_at_checkpoint,0),
		COALESCE(totals_decode_ms_at_checkpoint,0), COALESCE(generation,0), updated_at
		FROM collector_checkpoints ORDER BY updated_at DESC LIMIT 1`).
		Scan(&cp.InstanceID, &cp.LastRequestIDSeq, &cp.TotalsRequestsAtCheckpoint,
			&cp.TotalsPromptAtCheckpoint, &cp.TotalsCachedAtCheckpoint,
			&cp.TotalsWrittenAtCheckpoint, &cp.TotalsPromptMSAtCheckpoint,
			&cp.TotalsDecodeMSAtCheckpoint, &cp.Generation, &cp.UpdatedAt)
	if err == sql.ErrNoRows {
		return storage.Checkpoint{}, false
	}
	if err != nil {
		t.Fatalf("query collector_checkpoints: %v", err)
	}
	return cp, true
}

// channelADailyRow is the slice of a daily_usage row channel A drives.
type channelADailyRow struct {
	Requests, Input, Output, Cached int64
}

// channelADaily reads one daily_usage row's channel-A columns (zeros when the
// row does not exist — channel A never writes 'empty' rows).
func channelADaily(t *testing.T, db *storage.DB, date string) channelADailyRow {
	t.Helper()
	sqlDB, err := sql.Open("sqlite", db.Path())
	if err != nil {
		t.Fatalf("open db for channel-A daily: %v", err)
	}
	defer sqlDB.Close()
	var r channelADailyRow
	err = sqlDB.QueryRow(`SELECT requests, input_tokens, output_tokens, cached_tokens
		FROM daily_usage WHERE date = ?`, date).
		Scan(&r.Requests, &r.Input, &r.Output, &r.Cached)
	if err == sql.ErrNoRows {
		return channelADailyRow{}
	}
	if err != nil {
		t.Fatalf("query daily_usage: %v", err)
	}
	return r
}

// channelAStatusOf reads the collector-side channel-A status.
func channelAStatusOf(t *testing.T, c collector.Collector) model.ChannelAStatusInfo {
	t.Helper()
	p, ok := c.(collector.ChannelAStatusProvider)
	if !ok {
		t.Fatalf("collector %T does not implement ChannelAStatusProvider", c)
	}
	return p.ChannelAStatus()
}

// channelAToday is the local calendar day the synthetic clock sits on — the
// same key storage.localDateMS derives from the sample instant.
func channelAToday(clk *clock) string {
	return clk.Now().Format("2006-01-02")
}

// ---------------------------------------------------------------------------
// ① 首观测:只建基线,不聚合(监控前窗口不回填)
// ---------------------------------------------------------------------------

func TestChannelAFirstObservationNoAggregate(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	// Engine already at 5 completions BEFORE the monitor connects: the pre-
	// monitor window is unrecoverable, so the first sample only baselines.
	fe.SetTotals(100, 500, 200, 5) // written, prompt, reused, requests
	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)
	driveOnline(t, c, clk)

	cp, ok := channelACheckpoint(t, db)
	if !ok {
		t.Fatalf("no checkpoint after first observation — channel A did not run")
	}
	if cp.TotalsRequestsAtCheckpoint != 5 || cp.TotalsPromptAtCheckpoint != 500 ||
		cp.TotalsCachedAtCheckpoint != 200 || cp.TotalsWrittenAtCheckpoint != 100 {
		t.Errorf("checkpoint baseline = (req %d, prompt %d, cached %d, written %d), want (5,500,200,100)",
			cp.TotalsRequestsAtCheckpoint, cp.TotalsPromptAtCheckpoint,
			cp.TotalsCachedAtCheckpoint, cp.TotalsWrittenAtCheckpoint)
	}
	// First observation must NOT aggregate: today's daily_usage stays zero.
	if got := channelADaily(t, db, channelAToday(clk)); got != (channelADailyRow{}) {
		t.Errorf("daily_usage after first observation = %+v, want all-zero (first observation must not aggregate)", got)
	}
	st := channelAStatusOf(t, c)
	if !st.Enabled {
		t.Errorf("ChannelAStatus.Enabled = false, want true (DB wired, default switch)")
	}
	if st.LastDeltaRequests != nil {
		t.Errorf("LastDeltaRequests after first observation = %d, want nil (no delta committed yet)", *st.LastDeltaRequests)
	}
	if st.LastDeltaAt == 0 {
		t.Errorf("LastDeltaAt after first observation = 0, want >0 (baseline establishment is a commit)")
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// ② delta 应用:加性落入 daily_usage(按采样本地日)
// ---------------------------------------------------------------------------

func TestChannelADeltaApplied(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	fe.SetTotals(100, 500, 200, 5)
	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)
	driveOnline(t, c, clk) // first_obs baseline = (5,500,200,100)

	// Engine advances by Δ(requests+3, prompt+800, reused+400, written+200).
	fe.SetTotals(300, 1300, 600, 8)
	clk.Advance(time.Second) // past the 1s interval gate so the next Tick fetches
	driveUntil(t, c, clk, "channel-A baseline to reach 8", func() bool {
		cp, ok := channelACheckpoint(t, db)
		return ok && cp.TotalsRequestsAtCheckpoint == 8
	})

	cp, _ := channelACheckpoint(t, db)
	if cp.TotalsRequestsAtCheckpoint != 8 || cp.TotalsPromptAtCheckpoint != 1300 ||
		cp.TotalsCachedAtCheckpoint != 600 || cp.TotalsWrittenAtCheckpoint != 300 {
		t.Errorf("checkpoint baseline after delta = (req %d, prompt %d, cached %d, written %d), want (8,1300,600,300)",
			cp.TotalsRequestsAtCheckpoint, cp.TotalsPromptAtCheckpoint,
			cp.TotalsCachedAtCheckpoint, cp.TotalsWrittenAtCheckpoint)
	}
	// The delta is applied additively to today's daily_usage row.
	got := channelADaily(t, db, channelAToday(clk))
	want := channelADailyRow{Requests: 3, Input: 800, Output: 200, Cached: 400}
	if got != want {
		t.Errorf("daily_usage after delta = %+v, want %+v (additive Δ)", got, want)
	}
	st := channelAStatusOf(t, c)
	if st.LastDeltaRequests == nil || *st.LastDeltaRequests != 3 {
		t.Errorf("LastDeltaRequests = %v, want 3", st.LastDeltaRequests)
	}
	if st.GapCount != 0 {
		t.Errorf("GapCount = %d, want 0 (no continuity break)", st.GapCount)
	}
	if st.LastError != nil {
		t.Errorf("LastError = %q, want nil", *st.LastError)
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// ③ 计数器回退:记 counter_reset gap + 重基线,绝不回减聚合
// ---------------------------------------------------------------------------

func TestChannelACounterResetGapNoDecrement(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	fe.SetTotals(100, 500, 200, 5)
	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)
	driveOnline(t, c, clk) // first_obs baseline

	fe.SetTotals(300, 1300, 600, 8)
	clk.Advance(time.Second)
	driveUntil(t, c, clk, "channel-A baseline to reach 8", func() bool {
		cp, ok := channelACheckpoint(t, db)
		return ok && cp.TotalsRequestsAtCheckpoint == 8
	})
	today := channelAToday(clk)
	if got := channelADaily(t, db, today); got.Requests != 3 {
		t.Fatalf("daily_usage requests before reset = %d, want 3 (set up)", got.Requests)
	}

	// Engine totals regress to zero (restart without archive / totals-reset).
	fe.ResetTotals(0, 0, 0) // written, prompt, reused → 0; requests → 0
	clk.Advance(time.Second)
	driveUntil(t, c, clk, "counter_reset gap", func() bool {
		return len(gapsOfKind(t, db, "counter_reset")) > 0
	})

	gaps := gapsOfKind(t, db, "counter_reset")
	if len(gaps) != 1 {
		t.Fatalf("counter_reset gaps = %d, want 1", len(gaps))
	}
	// Baseline re-based to the regressed totals (never decrements the aggregate).
	cp, _ := channelACheckpoint(t, db)
	if cp.TotalsRequestsAtCheckpoint != 0 {
		t.Errorf("checkpoint baseline after reset = %d, want 0 (re-baseline)", cp.TotalsRequestsAtCheckpoint)
	}
	// The aggregate must NOT go backwards: today's daily_usage is untouched.
	if got := channelADaily(t, db, today); got.Requests != 3 || got.Input != 800 ||
		got.Output != 200 || got.Cached != 400 {
		t.Errorf("daily_usage after reset = %+v, want unchanged (req 3, in 800, out 200, cached 400) — reset must not decrement", got)
	}
	st := channelAStatusOf(t, c)
	if st.GapCount != 1 {
		t.Errorf("GapCount = %d, want 1 (the counter reset)", st.GapCount)
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// ④ 幂等重放:no_change 不重复记账
// ---------------------------------------------------------------------------

func TestChannelAIdempotentReplay(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	fe.SetTotals(100, 500, 200, 5)
	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)
	driveOnline(t, c, clk)

	fe.SetTotals(300, 1300, 600, 8)
	clk.Advance(time.Second)
	driveUntil(t, c, clk, "channel-A baseline to reach 8", func() bool {
		cp, ok := channelACheckpoint(t, db)
		return ok && cp.TotalsRequestsAtCheckpoint == 8
	})
	today := channelAToday(clk)
	before := channelADaily(t, db, today)

	// Replay the SAME totals several times: every sample is no_change, so the
	// aggregate must not move (idempotent under restart/retry/re-sampling).
	for i := 0; i < 3; i++ {
		clk.Advance(time.Second)
		tick(t, c, clk.Now())
	}
	after := channelADaily(t, db, today)
	if after != before {
		t.Errorf("daily_usage after 3 replays = %+v, want unchanged %+v (no_change must not re-apply)", after, before)
	}
	cp, _ := channelACheckpoint(t, db)
	if cp.TotalsRequestsAtCheckpoint != 8 {
		t.Errorf("checkpoint baseline after replays = %d, want 8", cp.TotalsRequestsAtCheckpoint)
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// ⑤ db==nil:静默跳过,绝不伪造(无状态模式)
// ---------------------------------------------------------------------------

func TestChannelADbNilSkip(t *testing.T) {
	fe := newFakeEngine(t)
	fe.SetTotals(100, 500, 200, 5)
	// db==nil → stateless: channel A must skip, never panic, never fabricate.
	c := New(nil, metrics.NewEngine(), Options{BaseURL: fe.URL()})
	clk := newClock()
	startCollector(t, c)
	driveOnline(t, c, clk) // must not panic with db==nil

	fe.SetTotals(300, 1300, 600, 8)
	clk.Advance(time.Second)
	driveUntil(t, c, clk, "engine to stay online with db==nil", func() bool {
		return c.EngineStatus().Online
	})

	st := channelAStatusOf(t, c)
	if st.Enabled {
		t.Errorf("ChannelAStatus.Enabled = true, want false (db==nil → channel A cannot commit)")
	}
	if st.LastDeltaAt != 0 {
		t.Errorf("LastDeltaAt = %d, want 0 (channel A skipped with db==nil)", st.LastDeltaAt)
	}
	if st.LastDeltaRequests != nil {
		t.Errorf("LastDeltaRequests = %d, want nil (no delta with db==nil)", *st.LastDeltaRequests)
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// ⑥ Options.ChannelA=false:开关关闭采样,绝不伪造
// ---------------------------------------------------------------------------

func TestChannelADisabledSkip(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	off := false
	fe.SetTotals(100, 500, 200, 5)
	c := New(db, metrics.NewEngine(), Options{BaseURL: fe.URL(), ChannelA: &off})
	clk := newClock()
	startCollector(t, c)
	driveOnline(t, c, clk)

	fe.SetTotals(300, 1300, 600, 8)
	clk.Advance(time.Second)
	// Give the disabled channel several due Ticks; it must stay silent.
	for i := 0; i < 3; i++ {
		clk.Advance(time.Second)
		tick(t, c, clk.Now())
	}

	st := channelAStatusOf(t, c)
	if st.Enabled {
		t.Errorf("ChannelAStatus.Enabled = true, want false (Options.ChannelA=false)")
	}
	if st.LastDeltaAt != 0 {
		t.Errorf("LastDeltaAt = %d, want 0 (channel A disabled)", st.LastDeltaAt)
	}
	// No channel-A aggregation: today's daily_usage stays zero (no rows either).
	if got := channelADaily(t, db, channelAToday(clk)); got != (channelADailyRow{}) {
		t.Errorf("daily_usage with channel A disabled = %+v, want all-zero", got)
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// ⑦ ChannelAStatus 字段形态(完整生命周期)
// ---------------------------------------------------------------------------

func TestChannelAStatusFields(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	fe.SetTotals(100, 500, 200, 5)
	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)
	driveOnline(t, c, clk)

	// Before any delta: enabled, no error, no delta requests yet.
	st := channelAStatusOf(t, c)
	if !st.Enabled {
		t.Errorf("Enabled = false, want true")
	}
	if st.LastError != nil {
		t.Errorf("LastError = %q, want nil", *st.LastError)
	}
	if st.LastDeltaRequests != nil {
		t.Errorf("LastDeltaRequests = %d, want nil before a delta", *st.LastDeltaRequests)
	}

	fe.SetTotals(300, 1300, 600, 8)
	clk.Advance(time.Second)
	driveUntil(t, c, clk, "channel-A baseline to reach 8", func() bool {
		cp, ok := channelACheckpoint(t, db)
		return ok && cp.TotalsRequestsAtCheckpoint == 8
	})

	st = channelAStatusOf(t, c)
	if st.LastDeltaAt == 0 {
		t.Errorf("LastDeltaAt = 0, want >0 after an applied delta")
	}
	if st.LastDeltaRequests == nil || *st.LastDeltaRequests != 3 {
		t.Errorf("LastDeltaRequests = %v, want 3", st.LastDeltaRequests)
	}
	if st.GapCount != 0 {
		t.Errorf("GapCount = %d, want 0", st.GapCount)
	}
	if st.LastError != nil {
		t.Errorf("LastError = %q, want nil", *st.LastError)
	}
	assertNoPrivacyViolations(t, fe)
}
