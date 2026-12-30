// cleanup.go — Phase 3.5 retention (contract docs/PHASE3.5-CONTRACT.md §五):
// expiry of request details vs. history aggregates, strictly INDEPENDENT.
//
// The two retention families never interfere: deleting 45-day-old request
// details leaves every 180-day aggregate row untouched, because channel A
// (not request_log) drives daily_usage/usage_hourly — there is nothing to
// recompute and no recompute is ever triggered here.
package storage

import (
	"fmt"
	"time"
)

// Contract §五 retention defaults.
const (
	defaultRequestRetentionDays = 30
	defaultHistoryRetentionDays = 366
)

// CleanupExpired deletes expired rows from both retention families:
//
//   - request_log + request_content older than requestRetentionDays
//     (default 30): rows whose started_at/created_at precedes the local
//     midnight N days ago survive (same boundary semantics as the phase-3
//     Prune — the boundary day itself is kept); request_content rows with an
//     unknown created_at (NULL) are KEPT — age cannot be proven.
//   - daily_usage + usage_hourly older than historyRetentionDays
//     (default 366): whole local dates before the cutoff.
//
// The families are INDEPENDENT (contract §五): detail deletions never touch
// the aggregate tables and vice versa — no aggregate is ever recomputed
// here. Deletions run in batches of ≤1000 rows so large tables never lock
// the writer for long (freeze doc §5.3).
func (d *DB) CleanupExpired(requestRetentionDays, historyRetentionDays int, now time.Time) error {
	if requestRetentionDays <= 0 {
		requestRetentionDays = defaultRequestRetentionDays
	}
	if historyRetentionDays <= 0 {
		historyRetentionDays = defaultHistoryRetentionDays
	}
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	reqCutoff := today.AddDate(0, 0, -requestRetentionDays).UnixMilli()

	// ---- detail family: request_log (batched) + request_content (batched).
	for {
		res, err := d.db.Exec(`DELETE FROM request_log WHERE id IN
			(SELECT id FROM request_log WHERE started_at < ? LIMIT 1000)`, reqCutoff)
		if err != nil {
			return fmt.Errorf("清理请求日志: %w", err)
		}
		n, _ := res.RowsAffected()
		if n < 1000 {
			break
		}
	}
	for {
		res, err := d.db.Exec(`DELETE FROM request_content WHERE id IN
			(SELECT id FROM request_content WHERE created_at IS NOT NULL AND created_at < ? LIMIT 1000)`,
			reqCutoff)
		if err != nil {
			return fmt.Errorf("清理请求内容: %w", err)
		}
		n, _ := res.RowsAffected()
		if n < 1000 {
			break
		}
	}

	// ---- history family: whole local dates before the cutoff. Never
	// recomputed from request_log — channel A drives these tables.
	histCutoffDate := today.AddDate(0, 0, -historyRetentionDays).Format("2006-01-02")
	if _, err := d.db.Exec(`DELETE FROM daily_usage WHERE date < ?`, histCutoffDate); err != nil {
		return fmt.Errorf("清理每日统计: %w", err)
	}
	if _, err := d.db.Exec(`DELETE FROM usage_hourly WHERE day < ?`, histCutoffDate); err != nil {
		return fmt.Errorf("清理小时统计: %w", err)
	}
	return nil
}
