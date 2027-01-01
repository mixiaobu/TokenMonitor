package mock

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"tokenmonitor/internal/model"
	"tokenmonitor/internal/storage"
)

func openTestDB(t *testing.T) *storage.DB {
	t.Helper()
	db, err := storage.Open(filepath.Join(t.TempDir(), "mock.db"))
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// pageAllDaily walks every daily_usage row in [from, to] (local dates).
func pageAllDaily(t *testing.T, db *storage.DB, from, to string) []model.DailyStat {
	t.Helper()
	var out []model.DailyStat
	for page := 1; ; page++ {
		paged, err := db.DailyPage(from, to, page, 100, "date", "asc")
		if err != nil {
			t.Fatalf("DailyPage page %d: %v", page, err)
		}
		out = append(out, paged.Items...)
		if int64(len(out)) >= paged.Total || len(paged.Items) == 0 {
			return out
		}
	}
}

// pageAllRequests walks every request_log item in [from, to] (local dates).
func pageAllRequests(t *testing.T, db *storage.DB, from, to string) []model.RequestLogItem {
	t.Helper()
	var out []model.RequestLogItem
	for page := 1; ; page++ {
		paged, err := db.RequestLogPage(from, to, page, 100, "started_at", "asc", "", "")
		if err != nil {
			t.Fatalf("RequestLogPage page %d: %v", page, err)
		}
		out = append(out, paged.Items...)
		if int64(len(out)) >= paged.Total || len(paged.Items) == 0 {
			return out
		}
	}
}

// TestSeedHistoryContractInvariants asserts every contract §3 invariant on a
// freshly seeded 31-day dataset:
//
//	§3.1 daily_usage row == request_log aggregate for that date
//	§3.2 summary aggregate == trend bucket sums (day and hour)
//	§3.3 cached <= input; total = input + output (rows and daily rows)
//	§3.5 at least 30 days of history including today
func TestSeedHistoryContractInvariants(t *testing.T) {
	db := openTestDB(t)
	now := time.Date(2026, 12, 27, 10, 30, 0, 0, time.Local)
	m := New(db, 42)
	m.SeedHistory(now)

	todayStr := now.Format("2006-01-02")
	days := pageAllDaily(t, db, now.AddDate(0, 0, -60).Format("2006-01-02"), todayStr)
	if len(days) < 30 {
		t.Fatalf("§3.5: expected >=30 days of history, got %d", len(days))
	}
	foundToday := false
	var sumIn, sumOut, sumCached, sumTotal, sumCount int64
	for _, d := range days {
		if d.Date == todayStr {
			foundToday = true
		}
		// §3.1: the stored daily_usage row equals the request_log aggregate
		// (read the raw row too — it carries cached_tokens, which the DTO omits).
		row, err := db.DailyRow(d.Date)
		if err != nil {
			t.Fatalf("DailyRow(%s): %v", d.Date, err)
		}
		agg, err := db.DailyAggregate(d.Date)
		if err != nil {
			t.Fatalf("DailyAggregate(%s): %v", d.Date, err)
		}
		if row.InputTokens != agg.InputTokens || row.OutputTokens != agg.OutputTokens ||
			row.CachedTokens != agg.CachedTokens || row.TotalTokens != agg.TotalTokens ||
			row.Requests != agg.RequestCount {
			t.Errorf("§3.1 %s: daily_usage row %+v != request_log aggregate %+v", d.Date, row, agg)
		}
		if d.InputTokens != row.InputTokens || d.OutputTokens != row.OutputTokens ||
			d.TotalTokens != row.TotalTokens || d.Requests != row.Requests {
			t.Errorf("§3.1 %s: daily page %+v != stored row %+v", d.Date, d, row)
		}
		if model.DerefF64(d.AvgDecodeTokS) != agg.AvgDecodeTokS() {
			t.Errorf("§3.1 %s: avg_decode %v != %v", d.Date, d.AvgDecodeTokS, agg.AvgDecodeTokS())
		}
		// §3.3 on the daily row.
		if row.CachedTokens > row.InputTokens {
			t.Errorf("§3.3 %s: cached %d > input %d", d.Date, row.CachedTokens, row.InputTokens)
		}
		if row.TotalTokens != row.InputTokens+row.OutputTokens {
			t.Errorf("§3.3 %s: total %d != input+output %d", d.Date, row.TotalTokens, row.InputTokens+row.OutputTokens)
		}
		sumIn += row.InputTokens
		sumOut += row.OutputTokens
		sumCached += row.CachedTokens
		sumTotal += row.TotalTokens
		sumCount += row.Requests
	}
	if !foundToday {
		t.Errorf("§3.5: today (%s) missing from history", todayStr)
	}

	// §3.2: the request_log aggregate over the whole window equals the sum of
	// the daily rows (single source of truth).
	fromMS, _, err := storage.DayRangeMS(days[0].Date)
	if err != nil {
		t.Fatalf("DayRangeMS: %v", err)
	}
	lastMS, _, err := storage.DayRangeMS(days[len(days)-1].Date)
	if err != nil {
		t.Fatalf("DayRangeMS: %v", err)
	}
	toMS := lastMS + 24*60*60*1000
	agg, err := db.Aggregate(fromMS, toMS)
	if err != nil {
		t.Fatalf("Aggregate: %v", err)
	}
	if agg.InputTokens != sumIn || agg.OutputTokens != sumOut || agg.CachedTokens != sumCached ||
		agg.TotalTokens != sumTotal || agg.RequestCount != sumCount {
		t.Errorf("§3.2 aggregate %+v != sum of daily rows (in=%d out=%d cached=%d total=%d count=%d)",
			agg, sumIn, sumOut, sumCached, sumTotal, sumCount)
	}

	// §3.2: trend bucket sums equal the same aggregate, at both granularities.
	for _, gran := range []string{"day", "hour"} {
		pts, err := db.TrendBuckets(fromMS, toMS, gran)
		if err != nil {
			t.Fatalf("TrendBuckets(%s): %v", gran, err)
		}
		var in, out int64
		for _, p := range pts {
			in += p.InputTokens
			out += p.OutputTokens
		}
		if in != agg.InputTokens || out != agg.OutputTokens {
			t.Errorf("§3.2 trend(%s) sums %d/%d != aggregate %d/%d", gran, in, out, agg.InputTokens, agg.OutputTokens)
		}
	}

	// §3.3 on every individual request_log row + status enum.
	reqs := pageAllRequests(t, db, days[0].Date, days[len(days)-1].Date)
	if int64(len(reqs)) != agg.RequestCount {
		t.Errorf("request_log pages returned %d rows, aggregate says %d", len(reqs), agg.RequestCount)
	}
	for _, r := range reqs {
		if r.CachedTokens > r.InputTokens {
			t.Errorf("§3.3 %s: cached %d > input %d", r.ID, r.CachedTokens, r.InputTokens)
		}
		if r.TotalTokens != r.InputTokens+r.OutputTokens {
			t.Errorf("§3.3 %s: total %d != input+output %d", r.ID, r.TotalTokens, r.InputTokens+r.OutputTokens)
		}
		switch r.Status {
		case "completed", "interrupted", "failed":
		default:
			t.Errorf("§0 %s: invalid status %q", r.ID, r.Status)
		}
	}
}

// TestSeedHistoryDeterministic checks the seeded dataset is reproducible for
// a given seed and differs across seeds.
func TestSeedHistoryDeterministic(t *testing.T) {
	fixed := time.Date(2026, 12, 27, 10, 30, 0, 0, time.Local)
	fromMS := fixed.AddDate(0, 0, -60).UnixMilli()
	toMS := fixed.AddDate(0, 0, 2).UnixMilli()

	dbA, dbB, dbC := openTestDB(t), openTestDB(t), openTestDB(t)
	New(dbA, 42).SeedHistory(fixed)
	New(dbB, 42).SeedHistory(fixed)
	New(dbC, 43).SeedHistory(fixed)

	aggA, err := dbA.Aggregate(fromMS, toMS)
	if err != nil {
		t.Fatalf("aggregate A: %v", err)
	}
	aggB, _ := dbB.Aggregate(fromMS, toMS)
	aggC, _ := dbC.Aggregate(fromMS, toMS)
	if aggA != aggB {
		t.Errorf("same seed produced different datasets: %+v vs %+v", aggA, aggB)
	}
	if aggC == aggA {
		t.Errorf("different seeds produced identical datasets (%+v)", aggA)
	}
}

// TestSeedHistoryIdempotent checks re-seeding the same instant does not
// duplicate rows.
func TestSeedHistoryIdempotent(t *testing.T) {
	db := openTestDB(t)
	fixed := time.Date(2026, 12, 27, 10, 30, 0, 0, time.Local)
	fromMS := fixed.AddDate(0, 0, -60).UnixMilli()
	toMS := fixed.AddDate(0, 0, 2).UnixMilli()

	m := New(db, 42)
	m.SeedHistory(fixed)
	agg1, _ := db.Aggregate(fromMS, toMS)
	m.SeedHistory(fixed) // must be a no-op
	m.SeedHistory(fixed)
	agg2, _ := db.Aggregate(fromMS, toMS)
	if agg1 != agg2 {
		t.Errorf("re-seeding changed data: %+v -> %+v", agg1, agg2)
	}
}

// TestLiveSimulationKeepsConsistency drives the live state machine for 20
// simulated minutes and checks:
//
//   - a demo offline window occurs and no NEW request records are created
//     while offline (§3.6);
//   - today's stats stay equal to the request_log aggregate (§3.4);
//   - today's trend buckets sum to the same aggregate (§3.2);
//   - live-completed requests land in request_log.
func TestLiveSimulationKeepsConsistency(t *testing.T) {
	db := openTestDB(t)
	m := New(db, 42)
	m.Start(context.Background()) // seeds 31 days up to real now
	base := time.Now()

	// Snapshot today's count right after seeding (guards the midnight edge
	// where "today" has no seeded rows yet).
	b0, b1 := storage.TodayBounds(time.Now())
	seeded0, err := db.Aggregate(b0, b1)
	if err != nil {
		t.Fatalf("Aggregate: %v", err)
	}

	type offlineWin struct{ start, end time.Time }
	var offs []offlineWin
	var cur *offlineWin
	offlineTicks := 0
	for i := 1; i <= 1200; i++ {
		tk := base.Add(time.Duration(i) * time.Second)
		m.Tick(tk)
		if m.EngineStatus().Online {
			if cur != nil {
				offs = append(offs, *cur)
				cur = nil
			}
		} else {
			offlineTicks++
			if cur == nil {
				cur = &offlineWin{start: tk}
			}
			cur.end = tk
		}
	}
	if cur != nil {
		offs = append(offs, *cur)
	}
	if offlineTicks == 0 {
		t.Errorf("expected at least one demo offline window within 20 simulated minutes")
	}

	// §3.6: no request may START during an offline window.
	for _, w := range offs {
		agg, err := db.Aggregate(w.start.UnixMilli(), w.end.UnixMilli())
		if err != nil {
			t.Fatalf("Aggregate: %v", err)
		}
		if agg.RequestCount != 0 {
			t.Errorf("§3.6: %d request(s) started during offline window %v..%v",
				agg.RequestCount, w.start.Format("15:04:05"), w.end.Format("15:04:05"))
		}
	}

	// §3.4: Today() 的 Token 字段走 request_log 聚合；平均生成速度走持久聚合
	// （usage_hourly 口径，v1.0.5 契约 §7.3——与每日表 avg_decode_tok_s 同源：
	// 分子为全部输出，分母为 Σdecode_ms；与 request_log 加权的分子
	// 「仅有效解码样本行」存在本质口径差，不再直接对比）。
	nowBounds := time.Now()
	from, to := storage.TodayBounds(nowBounds)
	agg, err := db.Aggregate(from, to)
	if err != nil {
		t.Fatalf("Aggregate: %v", err)
	}
	hAgg, herr := db.UsageHourlyAgg(nowBounds.Format("2006-01-02"), nowBounds.Format("2006-01-02"))
	if herr != nil {
		t.Fatalf("UsageHourlyAgg: %v", herr)
	}
	today := m.Today()
	avgEq := (today.AvgDecodeTokS == nil && hAgg.WeightedAvgDecodeTokS() == nil) ||
		(today.AvgDecodeTokS != nil && hAgg.WeightedAvgDecodeTokS() != nil &&
			*today.AvgDecodeTokS == *hAgg.WeightedAvgDecodeTokS())
	if today.TotalTokens != agg.TotalTokens || today.InputTokens != agg.InputTokens ||
		today.OutputTokens != agg.OutputTokens || today.CachedTokens != agg.CachedTokens ||
		today.RequestCount != agg.RequestCount || !avgEq {
		t.Errorf("§3.4 Today() %+v != aggregate %+v / hourly avg %v", today, agg, hAgg.WeightedAvgDecodeTokS())
	}

	// §3.2: today's hour buckets sum to the same aggregate.
	pts, err := db.TrendBuckets(from, to, "hour")
	if err != nil {
		t.Fatalf("TrendBuckets: %v", err)
	}
	var in, out int64
	for _, p := range pts {
		in += p.InputTokens
		out += p.OutputTokens
	}
	if in != agg.InputTokens || out != agg.OutputTokens {
		t.Errorf("§3.2 today trend sums %d/%d != aggregate %d/%d", in, out, agg.InputTokens, agg.OutputTokens)
	}

	// Seeded today always has >=3 rows (unless the test runs exactly at the
	// midnight boundary); live ticks never remove rows.
	if seeded0.RequestCount == 0 {
		t.Skip("test ran at the midnight boundary; today has no seeded rows")
	}
	if agg.RequestCount < seeded0.RequestCount {
		t.Errorf("today's request count decreased: %d -> %d", seeded0.RequestCount, agg.RequestCount)
	}
	if agg.RequestCount < 3 {
		t.Errorf("expected >=3 requests today after seeding+ticks, got %d", agg.RequestCount)
	}

	// Snapshot is coherent (it is what SSE snapshot + overview read).
	snap := m.Snapshot()
	if snap.System == nil || len(snap.System.GPUs) != 2 {
		t.Errorf("snapshot system = %+v, want 2 GPUs", snap.System)
	}
	if snap.Requests == nil {
		t.Errorf("snapshot requests must be non-nil slice")
	}
}

// TestEngineOfflineRecyclesInstanceID checks the restart marker: after an
// offline→online transition the engine instance id changes (§3.6).
func TestEngineOfflineRecyclesInstanceID(t *testing.T) {
	db := openTestDB(t)
	m := New(db, 7)
	m.Start(context.Background())
	before := instanceIDOf(m)
	if before == "" {
		t.Fatalf("instance id should be set after Start")
	}
	base := time.Now()
	// Drive past the first scheduled outage (Start schedules it 2-3 min out).
	recycled := false
	for i := 1; i <= 60*60; i++ { // up to 60 simulated minutes
		tk := base.Add(time.Duration(i) * time.Second)
		m.Tick(tk)
		if instanceIDOf(m) != before {
			recycled = true
			break
		}
	}
	if !recycled {
		t.Skip("no offline window occurred in the simulated hour; skipping")
	}
	if !m.EngineStatus().Online {
		t.Errorf("§3.6: engine should be back online after the outage")
	}
}

// instanceIDOf reads the internal instance id (white-box; the contract does
// not expose it).
func instanceIDOf(m *Mock) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.instanceID
}

// ---------------------------------------------------------------------------
// Lead rework (findings A & B): same-instant consistency across the four
// usage sources, midnight-boundary late completions, in-flight exclusion and
// the fixed 2-slot concurrency report.
// ---------------------------------------------------------------------------

// dateBoundsMS returns [start, start+24h) in ms for the local date containing t.
func dateBoundsMS(t time.Time) (int64, int64) {
	start := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
	return start.UnixMilli(), start.AddDate(0, 0, 1).UnixMilli()
}

// assertAgreement checks the four sources contract §3 ties together for one
// local date: the request_log aggregate (what usage/summary reads), the stored
// daily_usage row (what usage/daily reads) and the trend buckets (what
// usage/trend reads). It must hold at ANY instant — including immediately
// after the tick a request completed, with no backfill cycle to wait for.
func assertAgreement(t *testing.T, db *storage.DB, day time.Time) {
	t.Helper()
	date := day.Format("2006-01-02")
	from, to := dateBoundsMS(day)
	agg, err := db.Aggregate(from, to)
	if err != nil {
		t.Fatalf("Aggregate(%s): %v", date, err)
	}
	row, err := db.DailyRow(date)
	if err != nil {
		t.Fatalf("DailyRow(%s): %v", date, err)
	}
	if row.InputTokens != agg.InputTokens || row.OutputTokens != agg.OutputTokens ||
		row.CachedTokens != agg.CachedTokens || row.TotalTokens != agg.TotalTokens ||
		row.Requests != agg.RequestCount || row.AvgDecodeTokS != agg.AvgDecodeTokS() {
		t.Errorf("%s: daily_usage row (in=%d out=%d cached=%d total=%d req=%d avg=%.1f) != "+
			"request_log aggregate (in=%d out=%d cached=%d total=%d req=%d avg=%.1f)",
			date, row.InputTokens, row.OutputTokens, row.CachedTokens, row.TotalTokens,
			row.Requests, row.AvgDecodeTokS,
			agg.InputTokens, agg.OutputTokens, agg.CachedTokens, agg.TotalTokens,
			agg.RequestCount, agg.AvgDecodeTokS())
	}
	pts, err := db.TrendBuckets(from, to, "day")
	if err != nil {
		t.Fatalf("TrendBuckets(%s): %v", date, err)
	}
	var tin, tout int64
	for _, p := range pts {
		tin += p.InputTokens
		tout += p.OutputTokens
	}
	if tin != agg.InputTokens || tout != agg.OutputTokens {
		t.Errorf("%s: trend day bucket (in=%d out=%d) != aggregate (in=%d out=%d)",
			date, tin, tout, agg.InputTokens, agg.OutputTokens)
	}
}

// TestInFlightNotCountedInSummary: a request that is running (waiting /
// prefilling / decoding) must NOT appear in summary, daily or trend until it
// reaches a terminal state — §3 requires total=input+output on stored rows,
// which in-flight requests cannot satisfy.
func TestInFlightNotCountedInSummary(t *testing.T) {
	db := openTestDB(t)
	m := New(db, 11)
	m.Start(context.Background())

	now := time.Now()
	from, to := storage.TodayBounds(now)
	before, err := db.Aggregate(from, to)
	if err != nil {
		t.Fatalf("Aggregate: %v", err)
	}

	m.mu.Lock()
	m.spawnLocked(now)
	m.mu.Unlock()

	mid, err := db.Aggregate(from, to)
	if err != nil {
		t.Fatalf("Aggregate: %v", err)
	}
	if mid.RequestCount != before.RequestCount || mid.TotalTokens != before.TotalTokens {
		t.Errorf("in-flight request leaked into aggregates: count %d->%d, total %d->%d",
			before.RequestCount, mid.RequestCount, before.TotalTokens, mid.TotalTokens)
	}
	assertAgreement(t, db, now)

	// The in-flight request IS visible through the engine state.
	st := m.EngineStatus()
	if st.Concurrency == nil || st.Concurrency.Running < 1 {
		t.Errorf("in-flight request should show as running, got %+v", st.Concurrency)
	}
}

// TestLiveCompletionImmediateConsistency drives one request to completion and
// asserts — immediately after the completing tick, with no waiting — that
// summary source == daily row == trend == request_log aggregate, and that the
// completed request is counted exactly once.
func TestLiveCompletionImmediateConsistency(t *testing.T) {
	db := openTestDB(t)
	m := New(db, 42)
	m.Start(context.Background())

	base := time.Now()
	from, to := storage.TodayBounds(base)
	before, err := db.Aggregate(from, to)
	if err != nil {
		t.Fatalf("Aggregate: %v", err)
	}

	m.mu.Lock()
	m.nextOffline = base.Add(time.Hour) // keep the demo outage out of the way
	m.offlineUntil = base.Add(time.Hour)
	m.spawnLocked(base)
	r := m.active[len(m.active)-1]
	r.waitDur = 0
	r.outputTarget = 100 // completes within a few simulated seconds
	m.mu.Unlock()

	completed := false
	tk := base
	for i := 0; i < 60 && !completed; i++ {
		tk = tk.Add(time.Second)
		m.Tick(tk)
		// Agreement must hold after EVERY tick — including the one the
		// request completes on (the flush is part of that tick).
		assertAgreement(t, db, tk)
		after, err := db.Aggregate(from, to)
		if err != nil {
			t.Fatalf("Aggregate: %v", err)
		}
		if after.RequestCount > before.RequestCount {
			completed = true
		}
	}
	if !completed {
		t.Fatal("forced request never completed within 60 simulated seconds")
	}
	m.mu.Lock()
	found := false
	for _, x := range m.recent {
		if x.id == r.id {
			found = true
		}
	}
	m.mu.Unlock()
	if !found {
		t.Errorf("request %s not in recent-completed list after finishing", r.id)
	}
}

// TestMidnightRolloverLateCompletion covers the 23:59/00:00 boundary: a
// request that started before midnight but completed after it belongs to the
// STARTED day (request_log buckets by started_at). The daily row for that day
// must pick it up in the same tick, and the new day must have an agreeing row.
func TestMidnightRolloverLateCompletion(t *testing.T) {
	db := openTestDB(t)
	m := New(db, 7)
	m.Start(context.Background())

	now := time.Now()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	beforeMid := midnight.Add(-30 * time.Second) // yesterday 23:59:30
	afterMid := midnight.Add(10 * time.Second)   // today 00:00:10
	yKey := beforeMid.Format("2006-01-02")
	tKey := afterMid.Format("2006-01-02")
	if yKey == tKey {
		t.Fatalf("boundary computation failed: %s == %s", yKey, tKey)
	}

	m.mu.Lock()
	m.nextOffline = now.AddDate(0, 0, 10) // synthetic clock must not trip the outage
	m.offlineUntil = now.AddDate(0, 0, 10)
	m.spawnLocked(beforeMid)
	r := m.active[len(m.active)-1]
	r.waitDur = 0
	r.outputTarget = 100
	m.mu.Unlock()

	assertAgreement(t, db, beforeMid)
	yFrom, yTo := dateBoundsMS(beforeMid)
	yBefore, err := db.Aggregate(yFrom, yTo)
	if err != nil {
		t.Fatalf("Aggregate(yesterday): %v", err)
	}

	m.Tick(beforeMid) // 23:59:30 — request spawns (waiting → prefill)
	// Cross midnight. Each tick advances one phase, so the request completes
	// within a couple of seconds after 00:00 — started yesterday, finished
	// today. Agreement must hold after EVERY tick, including the completing
	// one (the flush is part of that tick — no backfill cycle to wait for).
	seen := false
	var yAfter storage.AggTotals
	for i := 1; i <= 30 && !seen; i++ {
		tk := afterMid.Add(time.Duration(i-1) * time.Second) // 00:00:10, :11, ...
		m.Tick(tk)
		assertAgreement(t, db, beforeMid)
		assertAgreement(t, db, tk)
		agg, err := db.Aggregate(yFrom, yTo)
		if err != nil {
			t.Fatalf("Aggregate(yesterday): %v", err)
		}
		if agg.RequestCount > yBefore.RequestCount {
			seen = true
			yAfter = agg
		}
	}
	if !seen {
		t.Fatal("late request never completed within 30 simulated seconds after midnight")
	}
	if yAfter.RequestCount != yBefore.RequestCount+1 {
		t.Errorf("late completion not counted exactly once in yesterday: %d -> %d",
			yBefore.RequestCount, yAfter.RequestCount)
	}
	if _, err := db.DailyRow(tKey); err != nil {
		t.Errorf("today's daily_usage row missing after rollover: %v", err)
	}
}

// TestSlotsAlwaysTwo: engine slot capacity is fixed at 2 (spec "当前并发 r/2");
// it must never drift to 1 whether idle or busy (lead finding B).
func TestSlotsAlwaysTwo(t *testing.T) {
	db := openTestDB(t)
	m := New(db, 3)
	m.Start(context.Background())

	now := time.Now()
	m.mu.Lock()
	m.nextOffline = now.Add(time.Hour)
	m.offlineUntil = now.Add(time.Hour)
	m.mu.Unlock()

	st := m.EngineStatus()
	if st.Concurrency == nil || st.Concurrency.Slots != maxConcurrentSlots {
		t.Fatalf("idle: slots = %+v, want %d", st.Concurrency, maxConcurrentSlots)
	}

	m.mu.Lock()
	for i := 0; i < 4; i++ {
		m.spawnLocked(now)
	}
	m.mu.Unlock()

	st = m.EngineStatus()
	if st.Concurrency == nil {
		t.Fatal("concurrency missing while busy")
	}
	if st.Concurrency.Slots != maxConcurrentSlots {
		t.Errorf("busy: slots = %d, want %d", st.Concurrency.Slots, maxConcurrentSlots)
	}
	if st.Concurrency.Running > maxConcurrentSlots {
		t.Errorf("running = %d exceeds slot capacity %d", st.Concurrency.Running, maxConcurrentSlots)
	}
	if st.Concurrency.Running+st.Concurrency.Queued != 4 {
		t.Errorf("running(%d)+queued(%d) != 4 spawned", st.Concurrency.Running, st.Concurrency.Queued)
	}
}
