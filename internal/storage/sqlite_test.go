package storage

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func openTestDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func i64Ptr(v int64) *int64     { return &v }
func f64Ptr(v float64) *float64 { return &v }
func strPtr(v string) *string   { return &v }

// TestInsertAggregateRoundTrip checks insert → aggregate → trend → pages all
// agree (contract §3.1/§3.2 mechanics) and nullable fields survive.
func TestInsertAggregateRoundTrip(t *testing.T) {
	db := openTestDB(t)
	day := time.Date(2026, 12, 20, 9, 0, 0, 0, time.Local)
	rows := []RequestLogRow{
		{
			ID: "r1", EngineInstanceID: "inst-1", Model: "m1",
			StartedAt: day.UnixMilli(), EndedAt: i64Ptr(day.Add(5 * time.Second).UnixMilli()),
			Status: "completed", InputTokens: 1000, OutputTokens: 500, CachedTokens: 300,
			TotalTokens: 1500, DurationMs: 5000, DecodeTokS: f64Ptr(150.0), FinishReason: strPtr("stop"),
		},
		{
			ID: "r2", EngineInstanceID: "inst-1", Model: "m1",
			StartedAt: day.Add(time.Hour).UnixMilli(), EndedAt: i64Ptr(day.Add(time.Hour + 2*time.Second).UnixMilli()),
			Status: "interrupted", InputTokens: 800, OutputTokens: 100, CachedTokens: 0,
			TotalTokens: 900, DurationMs: 2000,
		},
		{
			ID: "r3", EngineInstanceID: "inst-2", Model: "m2",
			StartedAt: day.Add(2 * time.Hour).UnixMilli(),
			Status:    "failed", InputTokens: 500, OutputTokens: 0, CachedTokens: 0,
			TotalTokens: 500, DurationMs: 900,
		},
	}
	if err := db.InsertRequests(rows); err != nil {
		t.Fatalf("InsertRequests: %v", err)
	}

	// Aggregate over the day.
	from := day.UnixMilli()
	to := day.AddDate(0, 0, 1).UnixMilli()
	agg, err := db.Aggregate(from, to)
	if err != nil {
		t.Fatalf("Aggregate: %v", err)
	}
	if agg.RequestCount != 3 || agg.InputTokens != 2300 || agg.OutputTokens != 600 ||
		agg.CachedTokens != 300 || agg.TotalTokens != 2900 {
		t.Errorf("aggregate = %+v, want count=3 in=2300 out=600 cached=300 total=2900", agg)
	}
	if got := agg.AvgDecodeTokS(); got != 150.0 { // only r1 carries a decode speed
		t.Errorf("AvgDecodeTokS = %v, want 150", got)
	}

	// DailyAggregate matches.
	dagg, err := db.DailyAggregate("2026-12-20")
	if err != nil || dagg != agg {
		t.Errorf("DailyAggregate = %+v (err %v), want %+v", dagg, err, agg)
	}

	// Trend buckets sum to the aggregate (both granularities). Bounds are
	// day-aligned, exactly like the handlers pass them (DayRangeMS): a
	// one-day window yields 1 day bucket / 24 hour buckets.
	tFrom := time.Date(2026, 12, 20, 0, 0, 0, 0, time.Local).UnixMilli()
	tTo := time.Date(2026, 12, 21, 0, 0, 0, 0, time.Local).UnixMilli()
	for _, gran := range []string{"hour", "day"} {
		pts, err := db.TrendBuckets(tFrom, tTo, gran)
		if err != nil {
			t.Fatalf("TrendBuckets(%s): %v", gran, err)
		}
		var in, out, cached, total, requests int64
		for _, p := range pts {
			in += p.InputTokens
			out += p.OutputTokens
			cached += p.CachedTokens
			total += p.TotalTokens
			requests += p.Requests
			if p.TotalTokens != p.InputTokens+p.OutputTokens {
				t.Errorf("trend(%s) bucket total %d != in+out %d", gran, p.TotalTokens, p.InputTokens+p.OutputTokens)
			}
		}
		if in != agg.InputTokens || out != agg.OutputTokens {
			t.Errorf("trend(%s) sums %d/%d != aggregate %d/%d", gran, in, out, agg.InputTokens, agg.OutputTokens)
		}
		// 扩展字段:cached/total/requests 与聚合对账(cached ⊆ input 不重复计入 total)。
		if cached != agg.CachedTokens || total != agg.TotalTokens || requests != agg.RequestCount {
			t.Errorf("trend(%s) cached/total/requests = %d/%d/%d != aggregate %d/%d/%d",
				gran, cached, total, requests, agg.CachedTokens, agg.TotalTokens, agg.RequestCount)
		}
		want := 24
		if gran == "day" {
			want = 1
		}
		if len(pts) != want {
			t.Errorf("trend(%s) buckets = %d, want %d", gran, len(pts), want)
		}
		if gran == "day" {
			// 单日桶:r1(09 时,in=1000,out=500,cached=300)+ r2 + r3 全部计入。
			p0 := pts[0]
			if p0.CachedTokens != 300 || p0.TotalTokens != 2900 || p0.Requests != 3 {
				t.Errorf("day bucket cached/total/requests = %d/%d/%d, want 300/2900/3",
					p0.CachedTokens, p0.TotalTokens, p0.Requests)
			}
		}
		if gran == "hour" {
			// 09 时桶仅 r1(cached=300,requests=1);10/11 时各 1 请求;空桶全 0。
			hour9 := pts[9]
			if hour9.CachedTokens != 300 || hour9.Requests != 1 || hour9.TotalTokens != 1500 {
				t.Errorf("hour09 bucket = %+v, want cached=300 requests=1 total=1500", hour9)
			}
			hour10 := pts[10]
			if hour10.CachedTokens != 0 || hour10.Requests != 1 || hour10.TotalTokens != 900 {
				t.Errorf("hour10 bucket = %+v, want cached=0 requests=1 total=900", hour10)
			}
			hour0 := pts[0]
			if hour0.CachedTokens != 0 || hour0.Requests != 0 || hour0.TotalTokens != 0 {
				t.Errorf("hour00 empty bucket = %+v, want all zero", hour0)
			}
		}
	}

	// RequestLogPage round-trips fields incl. nullables.
	paged, err := db.RequestLogPage("2026-12-20", "2026-12-20", 1, 10, "started_at", "asc", "", "")
	if err != nil {
		t.Fatalf("RequestLogPage: %v", err)
	}
	if paged.Total != 3 || len(paged.Items) != 3 {
		t.Fatalf("page total=%d items=%d, want 3/3", paged.Total, len(paged.Items))
	}
	r1 := paged.Items[0]
	if r1.ID != "r1" || r1.Status != "completed" || r1.Model != "m1" ||
		r1.InputTokens != 1000 || r1.OutputTokens != 500 || r1.CachedTokens != 300 ||
		r1.TotalTokens != 1500 || r1.DurationMs != 5000 {
		t.Errorf("r1 = %+v", r1)
	}
	if r1.DecodeTokS == nil || *r1.DecodeTokS != 150.0 {
		t.Errorf("r1 decode_tok_s = %v, want 150", r1.DecodeTokS)
	}
	if paged.Items[1].DecodeTokS != nil {
		t.Errorf("r2 decode_tok_s should be nil, got %v", *paged.Items[1].DecodeTokS)
	}

	// InsertRequests is OR REPLACE: re-inserting r1 with new values updates it.
	rows[0].InputTokens = 1234
	rows[0].TotalTokens = 1734
	if err := db.InsertRequests(rows[:1]); err != nil {
		t.Fatalf("re-insert: %v", err)
	}
	agg2, _ := db.Aggregate(from, to)
	if agg2.RequestCount != 3 || agg2.InputTokens != 2534 {
		t.Errorf("after replace: count=%d in=%d, want 3/2534", agg2.RequestCount, agg2.InputTokens)
	}
}

// TestDailyUsageUpsert checks upsert-replace and the count/max helpers.
func TestDailyUsageUpsert(t *testing.T) {
	db := openTestDB(t)
	row := DailyUsageRow{Date: "2026-12-20", InputTokens: 100, OutputTokens: 50,
		CachedTokens: 10, TotalTokens: 150, Requests: 5, AvgDecodeTokS: 120.5}
	if err := db.UpsertDailyUsage(row); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	row.InputTokens = 200
	row.TotalTokens = 250
	row.Requests = 7
	if err := db.UpsertDailyUsage(row); err != nil {
		t.Fatalf("upsert 2: %v", err)
	}
	n, err := db.DailyUsageCount("2026-12-20")
	if err != nil || n != 1 {
		t.Fatalf("DailyUsageCount = %d (err %v), want 1", n, err)
	}
	page, err := db.DailyPage("2026-01-01", "2026-12-31", 1, 10, "date", "asc")
	if err != nil {
		t.Fatalf("DailyPage: %v", err)
	}
	if page.Total != 1 || len(page.Items) != 1 {
		t.Fatalf("page = %+v, want 1 row", page)
	}
	if page.Items[0].InputTokens != 200 || page.Items[0].Requests != 7 {
		t.Errorf("row not replaced: %+v", page.Items[0])
	}
	maxDate, err := db.MaxDailyDate()
	if err != nil || maxDate != "2026-12-20" {
		t.Errorf("MaxDailyDate = %q (err %v)", maxDate, err)
	}
}

// TestPruneDeletesOldRows checks retention cleanup: request rows older than
// requestRetentionDays and daily_usage rows older than historyRetentionDays
// are deleted; boundary rows (exactly N days old) survive.
func TestPruneDeletesOldRows(t *testing.T) {
	db := openTestDB(t)
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.Local)
	today := time.Date(2026, 12, 27, 0, 0, 0, 0, time.Local)

	mkRow := func(id string, ts time.Time) RequestLogRow {
		return RequestLogRow{
			ID: id, EngineInstanceID: "inst", Model: "m",
			StartedAt: ts.UnixMilli(), Status: "completed",
			InputTokens: 100, OutputTokens: 50, CachedTokens: 0,
			TotalTokens: 150, DurationMs: 1000,
		}
	}
	var rows []RequestLogRow
	days := []time.Time{
		now.AddDate(0, 0, -40), // too old for a 30-day request retention
		now.AddDate(0, 0, -30), // boundary: exactly 30 days ago → survives
		now.AddDate(0, 0, -1),  // recent
		now,                    // today
	}
	for i, d := range days {
		rows = append(rows, mkRow(string(rune('a'+i)), d.Add(9*time.Hour)))
	}
	if err := db.InsertRequests(rows); err != nil {
		t.Fatalf("insert: %v", err)
	}
	for _, d := range []string{"2026-11-17", "2026-11-27", "2026-12-26", "2026-12-27"} {
		if err := db.UpsertDailyUsage(DailyUsageRow{Date: d, Requests: 1, TotalTokens: 150}); err != nil {
			t.Fatalf("upsert %s: %v", d, err)
		}
	}

	// Retention 30/366: only the 40-day-old request rows go.
	if err := db.Prune(30, 366, now); err != nil {
		t.Fatalf("Prune: %v", err)
	}
	oldFrom := now.AddDate(0, 0, -41).UnixMilli()
	oldTo := now.AddDate(0, 0, -39).UnixMilli()
	agg, _ := db.Aggregate(oldFrom, oldTo)
	if agg.RequestCount != 0 {
		t.Errorf("40-day-old rows survived prune: %d", agg.RequestCount)
	}
	bFrom := now.AddDate(0, 0, -31).UnixMilli()
	bTo := now.AddDate(0, 0, -29).UnixMilli()
	agg, _ = db.Aggregate(bFrom, bTo)
	if agg.RequestCount != 1 {
		t.Errorf("boundary row (exactly 30d) should survive, got %d", agg.RequestCount)
	}
	if n, _ := db.DailyUsageCount("2026-11-17"); n != 1 {
		t.Errorf("daily_usage should survive history retention 366, count=%d", n)
	}

	// History retention 5 days: everything older than 2026-12-22 goes.
	if err := db.Prune(30, 5, now); err != nil {
		t.Fatalf("Prune 2: %v", err)
	}
	if n, _ := db.DailyUsageCount("2026-11-17"); n != 0 {
		t.Errorf("2026-11-17 daily_usage should be pruned (history retention 5)")
	}
	if n, _ := db.DailyUsageCount("2026-12-26"); n != 1 {
		t.Errorf("2026-12-26 daily_usage should survive, count=%d", n)
	}
	_ = today
}

// TestOpenIsIdempotent checks the schema creation can run twice (restart).
func TestOpenIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "twice.db")
	db1, err := Open(path)
	if err != nil {
		t.Fatalf("open 1: %v", err)
	}
	if err := db1.Close(); err != nil {
		t.Fatalf("close 1: %v", err)
	}
	db2, err := Open(path)
	if err != nil {
		t.Fatalf("open 2: %v", err)
	}
	defer db2.Close()
	if _, err := db2.Aggregate(0, time.Now().UnixMilli()); err != nil {
		t.Fatalf("aggregate after reopen: %v", err)
	}
}

// TestCommitRequestsAtomicRefresh: CommitRequests inserts request_log rows AND
// refreshes the daily_usage rows in ONE transaction — after it returns, the
// stored rows equal the aggregates for every refreshed date (§3.1; lead
// finding A). A late completion for the previous day refreshes only that day.
func TestCommitRequestsAtomicRefresh(t *testing.T) {
	db := openTestDB(t)
	day := time.Date(2026, 12, 20, 9, 0, 0, 0, time.Local)
	rows := []RequestLogRow{
		{
			ID: "c1", EngineInstanceID: "inst-1", Model: "m1",
			StartedAt: day.UnixMilli(), EndedAt: i64Ptr(day.Add(5 * time.Second).UnixMilli()),
			Status: "completed", InputTokens: 1000, OutputTokens: 500, CachedTokens: 300,
			TotalTokens: 1500, DurationMs: 5000, DecodeTokS: f64Ptr(150.0), FinishReason: strPtr("stop"),
		},
		{
			ID: "c2", EngineInstanceID: "inst-1", Model: "m1",
			StartedAt: day.Add(time.Hour).UnixMilli(),
			Status:    "interrupted", InputTokens: 800, OutputTokens: 100, CachedTokens: 0,
			TotalTokens: 900, DurationMs: 2000,
		},
	}
	if err := db.CommitRequests(rows, []string{"2026-12-20"}); err != nil {
		t.Fatalf("CommitRequests: %v", err)
	}
	agg, err := db.DailyAggregate("2026-12-20")
	if err != nil {
		t.Fatalf("DailyAggregate: %v", err)
	}
	row, err := db.DailyRow("2026-12-20")
	if err != nil {
		t.Fatalf("DailyRow: %v", err)
	}
	if row.InputTokens != agg.InputTokens || row.OutputTokens != agg.OutputTokens ||
		row.CachedTokens != agg.CachedTokens || row.TotalTokens != agg.TotalTokens ||
		row.Requests != agg.RequestCount || row.AvgDecodeTokS != agg.AvgDecodeTokS() {
		t.Errorf("daily row %+v != aggregate %+v", row, agg)
	}
	if row.Requests != 2 || row.TotalTokens != 2400 {
		t.Errorf("daily row = (req=%d total=%d), want (2, 2400)", row.Requests, row.TotalTokens)
	}

	// A late completion for the previous day (started 2026-12-19 23:00,
	// finished after midnight) refreshes only that day's row.
	prevKey := "2026-12-19"
	lateRows := []RequestLogRow{{
		ID: "c3", EngineInstanceID: "inst-0", Model: "m1",
		StartedAt: time.Date(2026, 12, 19, 23, 0, 0, 0, time.Local).UnixMilli(),
		EndedAt:   i64Ptr(day.Add(10 * time.Second).UnixMilli()),
		Status:    "completed", InputTokens: 100, OutputTokens: 50, CachedTokens: 0,
		TotalTokens: 150, DurationMs: 3000, DecodeTokS: f64Ptr(120.0), FinishReason: strPtr("stop"),
	}}
	if err := db.CommitRequests(lateRows, []string{prevKey, "2026-12-20"}); err != nil {
		t.Fatalf("CommitRequests late: %v", err)
	}
	prow, err := db.DailyRow(prevKey)
	if err != nil {
		t.Fatalf("DailyRow(%s): %v", prevKey, err)
	}
	pagg, err := db.DailyAggregate(prevKey)
	if err != nil {
		t.Fatalf("DailyAggregate(%s): %v", prevKey, err)
	}
	if prow.Requests != pagg.RequestCount || prow.TotalTokens != pagg.TotalTokens ||
		prow.InputTokens != pagg.InputTokens || prow.OutputTokens != pagg.OutputTokens {
		t.Errorf("%s: row %+v != aggregate %+v", prevKey, prow, pagg)
	}
	if prow.Requests != 1 || prow.TotalTokens != 150 {
		t.Errorf("%s row = (req=%d total=%d), want (1, 150)", prevKey, prow.Requests, prow.TotalTokens)
	}
	// 2026-12-20 untouched by the late commit.
	row2, err := db.DailyRow("2026-12-20")
	if err != nil {
		t.Fatalf("DailyRow: %v", err)
	}
	if row2.Requests != 2 || row2.TotalTokens != 2400 {
		t.Errorf("2026-12-20 changed by late commit: (req=%d total=%d)", row2.Requests, row2.TotalTokens)
	}
}

// TestRefreshDailyUsageFixesDrift simulates the restart-same-day drift:
// request_log grows via plain InsertRequests while daily_usage stays stale;
// RefreshDailyUsage re-syncs the summary table from the log. Refreshing an
// empty date creates a zero row (the midnight-rollover guarantee).
func TestRefreshDailyUsageFixesDrift(t *testing.T) {
	db := openTestDB(t)
	day := time.Date(2026, 12, 20, 10, 0, 0, 0, time.Local)
	if err := db.UpsertDailyUsage(DailyUsageRow{
		Date: "2026-12-20", InputTokens: 70, OutputTokens: 30, TotalTokens: 100, Requests: 1,
	}); err != nil {
		t.Fatalf("UpsertDailyUsage: %v", err)
	}
	rows := []RequestLogRow{{
		ID: "d1", EngineInstanceID: "inst-1", Model: "m1",
		StartedAt: day.UnixMilli(), Status: "completed",
		InputTokens: 1000, OutputTokens: 500, CachedTokens: 300, TotalTokens: 1500,
		DurationMs: 5000, DecodeTokS: f64Ptr(150.0),
	}}
	if err := db.InsertRequests(rows); err != nil {
		t.Fatalf("InsertRequests: %v", err)
	}
	stale, err := db.DailyRow("2026-12-20")
	if err != nil {
		t.Fatalf("DailyRow: %v", err)
	}
	if stale.Requests != 1 || stale.TotalTokens != 100 {
		t.Fatalf("precondition: stale row should show (req=1 total=100), got (req=%d total=%d)",
			stale.Requests, stale.TotalTokens)
	}
	if err := db.RefreshDailyUsage([]string{"2026-12-20"}); err != nil {
		t.Fatalf("RefreshDailyUsage: %v", err)
	}
	agg, err := db.DailyAggregate("2026-12-20")
	if err != nil {
		t.Fatalf("DailyAggregate: %v", err)
	}
	fresh, err := db.DailyRow("2026-12-20")
	if err != nil {
		t.Fatalf("DailyRow: %v", err)
	}
	if fresh.Requests != agg.RequestCount || fresh.TotalTokens != agg.TotalTokens ||
		fresh.InputTokens != agg.InputTokens || fresh.OutputTokens != agg.OutputTokens ||
		fresh.CachedTokens != agg.CachedTokens || fresh.AvgDecodeTokS != agg.AvgDecodeTokS() {
		t.Errorf("after refresh: row %+v != aggregate %+v", fresh, agg)
	}
	if fresh.Requests != 1 || fresh.TotalTokens != 1500 {
		t.Errorf("refreshed row = (req=%d total=%d), want (1, 1500)", fresh.Requests, fresh.TotalTokens)
	}

	// Refreshing an empty date creates a zero row.
	if err := db.RefreshDailyUsage([]string{"2026-12-21"}); err != nil {
		t.Fatalf("RefreshDailyUsage empty: %v", err)
	}
	zero, err := db.DailyRow("2026-12-21")
	if err != nil {
		t.Fatalf("zero row should exist: %v", err)
	}
	if zero.Requests != 0 || zero.TotalTokens != 0 || zero.InputTokens != 0 || zero.OutputTokens != 0 {
		t.Errorf("zero row = %+v, want all zeros", zero)
	}
}

// TestAccountingInt64Overflow checks token and request counts beyond 2^31
// survive the SQLite round trip without 32-bit truncation (freeze doc §9
// "int64 overflow / large values").
func TestAccountingInt64Overflow(t *testing.T) {
	db := openTestDB(t)
	day := time.Date(2026, 12, 20, 9, 0, 0, 0, time.Local)
	const big = int64(3_000_000_000) // > 2^31-1
	rows := []RequestLogRow{{
		ID: "big1", EngineInstanceID: "inst-1", Model: "m1",
		StartedAt: day.UnixMilli(), EndedAt: i64Ptr(day.Add(10 * time.Second).UnixMilli()),
		Status: "completed", InputTokens: big, OutputTokens: big / 2, CachedTokens: big / 3,
		TotalTokens: big + big/2, DurationMs: 5000, DecodeTokS: f64Ptr(100.0),
	}}
	if err := db.InsertRequests(rows); err != nil {
		t.Fatalf("InsertRequests: %v", err)
	}
	agg, err := db.Aggregate(day.UnixMilli(), day.AddDate(0, 0, 1).UnixMilli())
	if err != nil {
		t.Fatalf("Aggregate: %v", err)
	}
	if agg.InputTokens != big || agg.OutputTokens != big/2 || agg.CachedTokens != big/3 || agg.TotalTokens != big+big/2 {
		t.Errorf("aggregate = %+v, want input=%d out=%d cached=%d (no 32-bit truncation)",
			agg, big, big/2, big/3)
	}
	// daily_usage stores large request counts and token sums.
	if err := db.UpsertDailyUsage(DailyUsageRow{
		Date: "2026-12-20", InputTokens: big * 4, OutputTokens: big * 2, CachedTokens: big,
		TotalTokens: big * 6, Requests: big, AvgDecodeTokS: 100.0,
	}); err != nil {
		t.Fatalf("UpsertDailyUsage: %v", err)
	}
	row, err := db.DailyRow("2026-12-20")
	if err != nil {
		t.Fatalf("DailyRow: %v", err)
	}
	if row.Requests != big || row.InputTokens != big*4 || row.TotalTokens != big*6 {
		t.Errorf("daily row = (req=%d in=%d total=%d), want (req=%d in=%d total=%d)",
			row.Requests, row.InputTokens, row.TotalTokens, big, big*4, big*6)
	}
}

// TestSchemaV1ToV3Migration simulates upgrading a pre-phase-3 (v1) database:
// daily_usage/request_log exist without completeness/gap_count/ttft_ms and the
// phase-3 tables are absent. Open must add the columns (pre-phase-3 defaults),
// create the new tables, keep existing rows, and stamp version 3 (freeze doc
// §5.2, §9 "migration"; contract PHASE3.5-CONTRACT.md §2 raises v2→v3).
func TestSchemaV1ToV3Migration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	// Build a v1 database by hand (no schema_version, no phase-3 tables/columns).
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open legacy: %v", err)
	}
	_, err = raw.Exec(`
		CREATE TABLE daily_usage (
			date TEXT PRIMARY KEY,
			input_tokens INTEGER NOT NULL,
			output_tokens INTEGER NOT NULL,
			cached_tokens INTEGER NOT NULL,
			total_tokens INTEGER NOT NULL,
			requests INTEGER NOT NULL,
			avg_decode_tok_s REAL NOT NULL
		);
		CREATE TABLE request_log (
			id TEXT PRIMARY KEY,
			engine_instance_id TEXT NOT NULL,
			model TEXT NOT NULL,
			started_at INTEGER NOT NULL,
			ended_at INTEGER,
			status TEXT NOT NULL,
			input_tokens INTEGER NOT NULL,
			output_tokens INTEGER NOT NULL,
			cached_tokens INTEGER NOT NULL,
			prefill_tokens INTEGER,
			total_tokens INTEGER NOT NULL,
			duration_ms INTEGER NOT NULL,
			decode_tok_s REAL,
			finish_reason TEXT
		);
		INSERT INTO daily_usage (date, input_tokens, output_tokens, cached_tokens, total_tokens, requests, avg_decode_tok_s)
		VALUES ('2026-12-19', 1000, 500, 300, 1500, 2, 150.0);
		INSERT INTO request_log (id, engine_instance_id, model, started_at, ended_at, status, input_tokens, output_tokens, cached_tokens, prefill_tokens, total_tokens, duration_ms, decode_tok_s, finish_reason)
		VALUES ('legacy1', 'inst-1', 'm1', 1797000000000, 1797000005000, 'completed', 1000, 500, 300, NULL, 1500, 5000, 150.0, 'stop');
	`)
	if err != nil {
		t.Fatalf("seed legacy: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close legacy: %v", err)
	}

	// Open migrates in place.
	db, err := Open(path)
	if err != nil {
		t.Fatalf("Open(legacy): %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	v, err := db.SchemaVersion()
	if err != nil {
		t.Fatalf("SchemaVersion: %v", err)
	}
	if v != 3 {
		t.Errorf("schema version = %d, want 3", v)
	}

	// Existing daily row kept; new columns take pre-phase-3 defaults.
	row, err := db.DailyRow("2026-12-19")
	if err != nil {
		t.Fatalf("DailyRow after migration: %v", err)
	}
	if row.InputTokens != 1000 || row.OutputTokens != 500 || row.CachedTokens != 300 ||
		row.TotalTokens != 1500 || row.Requests != 2 || row.AvgDecodeTokS != 150.0 {
		t.Errorf("legacy daily row changed: %+v", row)
	}
	if row.Completeness != "complete" || row.GapCount != 0 {
		t.Errorf("legacy row defaults = completeness %q gap %d, want complete/0", row.Completeness, row.GapCount)
	}
	if row.PrefillTokens != nil {
		t.Errorf("legacy prefill = %d, want NULL (not tracked before 3.5)", *row.PrefillTokens)
	}

	// Existing request row kept; ttft_ms defaults to NULL.
	rows, err := db.rowsBetween(0, 1<<62)
	if err != nil {
		t.Fatalf("rowsBetween after migration: %v", err)
	}
	if len(rows) != 1 || rows[0].ID != "legacy1" {
		t.Fatalf("legacy request rows = %+v, want [legacy1]", rows)
	}
	if rows[0].TTFTMs != nil {
		t.Errorf("legacy ttft_ms = %v, want NULL", *rows[0].TTFTMs)
	}
}

// TestWeightedAvgAndCacheHitRate pins the §3.3 formulas: weighted-average
// decode speed (Σoutput / Σdecode_time — NOT the mean of per-row speeds) and
// cache hit rate (Σcached / Σinput), including the nil (no-sample) cases.
func TestWeightedAvgAndCacheHitRate(t *testing.T) {
	db := openTestDB(t)
	day := time.Date(2026, 12, 20, 9, 0, 0, 0, time.Local)
	// Two rows with different speeds and output sizes. The weighted average must
	// weight by decode time, so the faster-but-shorter row does NOT dominate.
	rows := []RequestLogRow{
		{ID: "w1", EngineInstanceID: "i", Model: "m", StartedAt: day.UnixMilli(),
			Status: "completed", InputTokens: 1000, OutputTokens: 1000, CachedTokens: 250,
			TotalTokens: 1500, DurationMs: 10000, DecodeTokS: f64Ptr(100.0)}, // decode_time = 1000/100 = 10s
		{ID: "w2", EngineInstanceID: "i", Model: "m", StartedAt: day.Add(time.Minute).UnixMilli(),
			Status: "completed", InputTokens: 1000, OutputTokens: 3000, CachedTokens: 250,
			TotalTokens: 4000, DurationMs: 20000, DecodeTokS: f64Ptr(150.0)}, // decode_time = 3000/150 = 20s
	}
	if err := db.InsertRequests(rows); err != nil {
		t.Fatalf("InsertRequests: %v", err)
	}
	agg, err := db.Aggregate(day.UnixMilli(), day.AddDate(0, 0, 1).UnixMilli())
	if err != nil {
		t.Fatalf("Aggregate: %v", err)
	}
	// Σoutput = 4000; Σdecode_time = 10s + 20s = 30s; weighted avg = 4000/30 = 133.3.
	// (A plain mean of speeds would be 125 — this test distinguishes them.)
	want := 133.3
	got := agg.WeightedAvgDecodeTokS()
	if got == nil || *got != want {
		t.Errorf("WeightedAvgDecodeTokS = %v, want %v (Σoutput/Σdecode, not mean of speeds)", got, want)
	}
	if agg.DecodeSampleCount() != 2 {
		t.Errorf("DecodeSampleCount = %d, want 2", agg.DecodeSampleCount())
	}
	// Cache hit rate = Σcached/Σinput = 500/2000 = 0.25.
	hit := agg.CacheHitRate()
	if hit == nil || *hit != 0.25 {
		t.Errorf("CacheHitRate = %v, want 0.25", hit)
	}
	// No decode samples → nil (callers render "—", not 0).
	empty := AggTotals{}
	if empty.WeightedAvgDecodeTokS() != nil || empty.CacheHitRate() != nil {
		t.Errorf("empty AggTotals should yield nil weighted-avg and nil hit-rate")
	}
}
