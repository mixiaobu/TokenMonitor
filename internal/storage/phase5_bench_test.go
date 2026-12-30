package storage

// Phase 5 task ④ — SQLite long-term stability at scale.
//
// Pins the contract that the operational (small-window) tests cannot: with
// 100,000 request_log rows spread across 365 days, the real read paths
// (Aggregate / RequestLogPage / UsageHourly) stay fast and the query planner
// uses the started_at index for range scans instead of falling back to a full
// table SCAN. Also re-verifies at scale that pruning expired request detail
// keeps the daily/hourly aggregates (contract §五).
//
// Temp DB only (t.TempDir) — never touches the user's %APPDATA% monitor.db.

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestPhase5LargeNScale(t *testing.T) {
	if testing.Short() {
		t.Skip("large-N scale benchmark skipped in short mode")
	}
	db, err := Open(t.TempDir() + "/bench.db")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	const n = 100_000
	const days = 365
	baseDay := time.Date(2026, 1, 1, 0, 0, 0, 0, time.Local)

	// --- seed 100k request_log rows (raw SQL, one transaction) ---
	// Bypasses CommitRequests' ring/refresh logic so we can exceed the ~100-row
	// operational window and measure genuine scale.
	txB, err := db.db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	ins, err := txB.Prepare(`INSERT INTO request_log
		(id, engine_instance_id, model, started_at, ended_at, status,
		 input_tokens, output_tokens, cached_tokens, prefill_tokens, total_tokens,
		 duration_ms, decode_tok_s, finish_reason, ttft_ms)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	start := time.Now()
	for i := 0; i < n; i++ {
		dayOff := i % days
		started := baseDay.AddDate(0, 0, dayOff).Add(time.Duration(i%86400) * time.Second).UnixMilli()
		in := int64(500 + i%1500)
		out := int64(100 + i%400)
		cached := int64(i % 300)
		if cached > in {
			cached = in
		}
		dur := int64(1000 + i%5000)
		decode := float64(20 + i%60)
		status := "completed"
		if i%17 == 0 {
			status = "interrupted"
		}
		if _, err := ins.Exec(fmt.Sprintf("req-%08d", i), "inst-bench", "bench-model",
			started, started+dur, status, in, out, cached, in-cached, in+out,
			dur, decode, "stop", float64(50+i%100)); err != nil {
			t.Fatalf("insert %d: %v", i, err)
		}
	}
	if err := txB.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	insElapsed := time.Since(start)
	t.Logf("SEED inserted %d request_log rows across %d days in %v (%.0f rows/s)",
		n, days, insElapsed.Round(time.Millisecond), float64(n)/insElapsed.Seconds())

	// --- seed usage_hourly (365×24) + daily_usage (365) so aggregate reads have data ---
	seedHourlyAndDaily(t, db, baseDay, days)

	// --- (a) single-day Aggregate: range scan via idx_request_log_started (~274 rows) ---
	d0 := baseDay.Format("2006-01-02")
	from0, to0, err := dayRangeMS(d0)
	if err != nil {
		t.Fatalf("dayRangeMS: %v", err)
	}
	ta := time.Now()
	agg, err := db.Aggregate(from0, to0)
	if err != nil {
		t.Fatalf("Aggregate(day): %v", err)
	}
	t.Logf("READ Aggregate(single day %s): %v requests=%d", d0, time.Since(ta).Round(time.Microsecond), agg.RequestCount)

	// --- (b) full-range Aggregate (all 100k rows) ---
	allFrom := baseDay.UnixMilli()
	allTo := baseDay.AddDate(0, 0, days).UnixMilli()
	tb := time.Now()
	aggAll, err := db.Aggregate(allFrom, allTo)
	if err != nil {
		t.Fatalf("Aggregate(full): %v", err)
	}
	t.Logf("READ Aggregate(full %dd, %d rows): %v total_tokens=%d", days, aggAll.RequestCount, time.Since(tb).Round(time.Millisecond), aggAll.TotalTokens)
	if aggAll.RequestCount != n {
		t.Errorf("full Aggregate requests = %d, want %d", aggAll.RequestCount, n)
	}

	// --- (c) RequestLogPage: COUNT(*) over 100k + paginated SELECT ---
	tc := time.Now()
	page, err := db.RequestLogPage("", "", 1, 50, "started_at", "desc", "", "")
	if err != nil {
		t.Fatalf("RequestLogPage: %v", err)
	}
	t.Logf("READ RequestLogPage(COUNT+page1/50 of %d): %v total=%d items=%d",
		aggAll.RequestCount, time.Since(tc).Round(time.Millisecond), page.Total, len(page.Items))
	if page.Total != n {
		t.Errorf("RequestLogPage total = %d, want %d", page.Total, n)
	}

	// --- (d) UsageHourly (24 buckets for one day) ---
	td := time.Now()
	hours, err := db.UsageHourly(d0)
	if err != nil {
		t.Fatalf("UsageHourly: %v", err)
	}
	t.Logf("READ UsageHourly(%s): %v buckets=%d", d0, time.Since(td).Round(time.Microsecond), len(hours))

	// --- (e) EXPLAIN QUERY PLAN: range scan MUST use idx_request_log_started ---
	midFrom, midTo, err := dayRangeMS(baseDay.AddDate(0, 0, 180).Format("2006-01-02"))
	if err != nil {
		t.Fatalf("dayRangeMS(mid): %v", err)
	}
	plan := explain(t, db, fmt.Sprintf(
		`SELECT id, started_at FROM request_log WHERE started_at >= %d AND started_at < %d ORDER BY started_at`,
		midFrom, midTo))
	t.Logf("EXPLAIN range scan: %s", plan)
	if !strings.Contains(plan, "idx_request_log_started") {
		t.Errorf("range scan does not use idx_request_log_started:\n%s", plan)
	}
	if strings.Contains(plan, "SCAN TABLE request_log") {
		t.Errorf("range scan fell back to full table SCAN (index not used):\n%s", plan)
	}

	// --- (f) EXPLAIN: usage_hourly WHERE day=? uses the (day,hour) PRIMARY KEY ---
	planH := explain(t, db, `SELECT hour, requests FROM usage_hourly WHERE day = '2026-06-01' ORDER BY hour`)
	t.Logf("EXPLAIN usage_hourly: %s", planH)
	if !strings.Contains(planH, "PRIMARY") && !strings.Contains(planH, "USING INDEX") {
		t.Errorf("usage_hourly query does not use a PK/index:\n%s", planH)
	}

	// --- (g) prune at scale: 30-day request retention keeps daily/hourly (§五) ---
	te := time.Now()
	now := baseDay.AddDate(0, 0, days) // "now" = end of the 365-day window
	if err := db.CleanupExpired(30, 366, now); err != nil {
		t.Fatalf("CleanupExpired: %v", err)
	}
	t.Logf("PRUNE CleanupExpired(30d request / 366d history) at 100k scale: %v", time.Since(te).Round(time.Millisecond))
	var remain, dailyRows, hourlyRows int64
	_ = db.db.QueryRow("SELECT COUNT(*) FROM request_log").Scan(&remain)
	_ = db.db.QueryRow("SELECT COUNT(*) FROM daily_usage").Scan(&dailyRows)
	_ = db.db.QueryRow("SELECT COUNT(*) FROM usage_hourly").Scan(&hourlyRows)
	t.Logf("PRUNE after cleanup: request_log=%d (≈30d kept of %d) daily_usage=%d usage_hourly=%d",
		remain, n, dailyRows, hourlyRows)
	if dailyRows != days {
		t.Errorf("daily_usage rows after cleanup = %d, want %d (history within 366d must survive)", dailyRows, days)
	}
	if hourlyRows != days*24 {
		t.Errorf("usage_hourly rows after cleanup = %d, want %d", hourlyRows, days*24)
	}
	if remain >= n {
		t.Errorf("request_log not pruned: remain=%d, want < %d", remain, n)
	}
}

// seedHourlyAndDaily fills usage_hourly (days×24) and daily_usage (days) so the
// hourly/daily read paths and the §五 prune-survival check have data at scale.
func seedHourlyAndDaily(t *testing.T, db *DB, baseDay time.Time, days int) {
	t.Helper()
	tx, err := db.db.Begin()
	if err != nil {
		t.Fatalf("begin seed: %v", err)
	}
	hStmt, err := tx.Prepare(`INSERT OR REPLACE INTO usage_hourly
		(day, hour, input_tokens, output_tokens, cached_tokens, total_tokens,
		 requests, decode_ms, completeness, prefill_tokens)
		VALUES (?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		t.Fatalf("prepare hourly: %v", err)
	}
	dStmt, err := tx.Prepare(`INSERT OR REPLACE INTO daily_usage
		(date, input_tokens, output_tokens, cached_tokens, total_tokens, requests,
		 avg_decode_tok_s, completeness, gap_count, prefill_tokens)
		VALUES (?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		t.Fatalf("prepare daily: %v", err)
	}
	for d := 0; d < days; d++ {
		day := baseDay.AddDate(0, 0, d).Format("2006-01-02")
		var dayIn, dayOut, dayCached, dayTotal, dayReq int64
		for h := 0; h < 24; h++ {
			req := int64(5 + h%10)
			in := req * 800
			out := req * 200
			cached := in / 2
			if _, err := hStmt.Exec(day, h, in, out, cached, in+out, req, req*1000, "complete", in-cached); err != nil {
				t.Fatalf("seed hourly %s %d: %v", day, h, err)
			}
			dayIn += in
			dayOut += out
			dayCached += cached
			dayTotal += in + out
			dayReq += req
		}
		if _, err := dStmt.Exec(day, dayIn, dayOut, dayCached, dayTotal, dayReq, 45.0, "complete", 0, dayIn-dayCached); err != nil {
			t.Fatalf("seed daily %s: %v", day, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit seed: %v", err)
	}
}

// explain runs EXPLAIN QUERY PLAN and returns the joined detail lines.
func explain(t *testing.T, db *DB, query string) string {
	t.Helper()
	rows, err := db.db.Query("EXPLAIN QUERY PLAN " + query)
	if err != nil {
		t.Fatalf("EXPLAIN %q: %v", query, err)
	}
	defer rows.Close()
	var sb strings.Builder
	for rows.Next() {
		var id, parent int
		var notused, detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatalf("scan explain row: %v", err)
		}
		sb.WriteString(detail)
		sb.WriteString("; ")
	}
	return sb.String()
}
