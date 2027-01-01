// today_test.go — regression test for the Phase 6 B-audit fix to aggregateToday.
//
// aggregateToday is the source of the SSE overview page's "today" surface
// (collector.Collector.Today → the snapshot the overview store paints). REST
// /api/v1/usage/summary and /api/v1/overview go through buildSummary instead.
//
// The two channels are written from DIFFERENT engine sources, so they diverge:
//   - 通道A daily_usage   ← additive /metrics totals deltas (channel A, polling.go)
//   - 通道B request_log   ← /api/monitor completed-request rows (channel B)
//
// Before the fix, aggregateToday read 通道B (db.Aggregate over request_log) while
// buildSummary read 通道A (db.DailyRow over daily_usage) — so the SSE overview
// and the REST usage pages showed different "today" numbers whenever the
// channels disagreed (invariant I1 broken). The fix makes aggregateToday prefer
// 通道A, so overview.today == summary.today by construction.
//
// This test pins the fix: when daily_usage (通道A) and request_log (通道B) hold
// different values for today, aggregateToday must return the 通道A values. A
// revert to 通道B would make it return the request_log aggregate instead.
package basalt

import (
	"testing"
	"time"

	"tokenmonitor/internal/storage"
)

func TestAggregateTodayPrefersChannelA(t *testing.T) {
	db := newTestDB(t)
	today := time.Now().Format("2006-01-02")
	// ~1 minute ago, inside today's local window (same convention as the
	// accounting scenarios — recentEpoch keeps rows out of the "not today" trap).
	startMs := int64(recentEpoch(-60) * 1000)

	// Commit rows1 through 通道A+B: daily_usage[today] = sum(rows1) AND
	// request_log = rows1. One completion, 150 total tokens.
	rows1 := []storage.RequestLogRow{
		{
			ID: "ra-1", EngineInstanceID: "inst-a", Model: "m",
			StartedAt: startMs, Status: "completed",
			InputTokens: 100, OutputTokens: 50, CachedTokens: 20,
			TotalTokens: 150, DurationMs: 1000,
		},
	}
	if err := db.CommitRequests(rows1, []string{today}); err != nil {
		t.Fatalf("CommitRequests(rows1): %v", err)
	}

	// Append rows2 to request_log ONLY (通道B write path, UpsertRequestLog does
	// not refresh daily_usage). Now the channels diverge:
	//   通道B request_log    = rows1 + rows2 → 3 requests, 1515 total tokens
	//   通道A daily_usage[today] = rows1     → 1 request,  150 total tokens
	rows2 := []storage.RequestLogRow{
		{
			ID: "rb-1", EngineInstanceID: "inst-a", Model: "m",
			StartedAt: startMs, Status: "completed",
			InputTokens: 900, OutputTokens: 450, CachedTokens: 0,
			TotalTokens: 1350, DurationMs: 2000,
		},
		{
			ID: "rb-2", EngineInstanceID: "inst-a", Model: "m",
			StartedAt: startMs, Status: "completed",
			InputTokens: 10, OutputTokens: 5, CachedTokens: 0,
			TotalTokens: 15, DurationMs: 500,
		},
	}
	if _, err := db.UpsertRequestLog(rows2); err != nil {
		t.Fatalf("UpsertRequestLog(rows2): %v", err)
	}

	// Precondition sanity: the divergence is real — 通道B sees 3 requests / 1515.
	from, to := storage.TodayBounds(time.Now())
	agg, err := db.Aggregate(from, to)
	if err != nil {
		t.Fatalf("Aggregate: %v", err)
	}
	if agg.RequestCount != 3 || agg.TotalTokens != 1515 {
		t.Fatalf("precondition: 通道B aggregate = %d requests / %d tokens, want 3 / 1515",
			agg.RequestCount, agg.TotalTokens)
	}

	// THE regression assertion: aggregateToday returns 通道A (daily_usage), not
	// 通道B. Pre-fix this returned RequestCount=3 / TotalTokens=1515.
	stats, _ := aggregateToday(db)
	if stats.RequestCount != 1 {
		t.Errorf("aggregateToday RequestCount = %d, want 1 (通道A daily_usage; 通道B would give 3)",
			stats.RequestCount)
	}
	if stats.TotalTokens != 150 {
		t.Errorf("aggregateToday TotalTokens = %d, want 150 (通道A; 通道B would give 1515)",
			stats.TotalTokens)
	}
	if stats.InputTokens != 100 || stats.OutputTokens != 50 || stats.CachedTokens != 20 {
		t.Errorf("aggregateToday token fields = in=%d out=%d cached=%d, want 100/50/20 (通道A rows1)",
			stats.InputTokens, stats.OutputTokens, stats.CachedTokens)
	}
}
