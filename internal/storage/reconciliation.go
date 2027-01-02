// reconciliation.go — §六 cross-channel reconciliation: the same
// window counted TWICE, once per accounting channel, so the UI can show how
// much of channel A's cumulative truth channel B's detail actually captured.
//
//   - Channel B (numerator): request_log detail sums via Aggregate — the
//     ground truth of what the monitor STORED per request.
//   - Channel A (denominator): daily_usage rows for the covered local days —
//     the engine-cumulative truth applied as deltas.
//
// Coverage = B/A per metric. A nil coverage field means the denominator is
// UNRELIABLE — the window is not local-midnight aligned or some covered day
// has no daily_usage row (the engine may have been down; absence of a row is
// not proof of zero requests). The UI renders "—" there, never 0% or 100%.
// Counts are always populated (even when unaligned) so the panel stays
// informative instead of blank.
package storage

import (
	"time"

	"tokenmonitor/internal/model"
)

// ReconciliationCoverage pairs the two accounting channels over ONE window
// (contract §六). fromMS is inclusive, toMS is exclusive (same convention as
// Aggregate/dayRangeMS). Aligned requires BOTH bounds to be local-midnight
// starts AND every covered local day to carry a daily_usage row; otherwise
// all four coverage fields are nil while the counts stay filled.
func (d *DB) ReconciliationCoverage(fromMS, toMS int64) (*model.ReconciliationCoverage, error) {
	out := &model.ReconciliationCoverage{FromMS: fromMS, ToMS: toMS}
	if toMS <= fromMS {
		// Degenerate window: nothing to align, nothing counted. Not an error —
		// callers get an empty (Aligned=false) struct and render "—".
		return out, nil
	}

	// ---- Numerator: channel B detail totals (request_log). Exact regardless
	// of alignment — the query itself needs no day boundaries.
	bAgg, err := d.Aggregate(fromMS, toMS)
	if err != nil {
		return nil, err
	}
	out.ChannelBRequests = bAgg.RequestCount
	out.ChannelBInput = bAgg.InputTokens
	out.ChannelBOutput = bAgg.OutputTokens
	out.ChannelBCached = bAgg.CachedTokens

	// ---- Alignment: both bounds must be local-midnight starts (toMS is the
	// exclusive right bound, so it must ALSO be a day start — otherwise the
	// window clips a day and per-day sums cannot represent it).
	aligned := fromMS == dayStartMSOf(fromMS) && toMS == dayStartMSOf(toMS)

	// ---- Denominator: channel A daily rows, summed per covered local day.
	// A missing row for any covered day makes the denominator unreliable
	// (engine downtime means "unknown", not "zero") → Aligned=false.
	// v1.0.5 §7.3 附带优化（F 基线 trend_30d 904ms/op）：逐日 N+1 查询改为
	// 一次范围扫描——窗口日数 ≤366，单查询即可取回全部日行，语义不变。
	sums, err := d.dailyWindowSums(fromMS, toMS)
	if err != nil {
		return nil, err
	}
	first := time.UnixMilli(fromMS).In(time.Local)
	last := time.UnixMilli(toMS - 1).In(time.Local) // toMS exclusive
	for day := time.Date(first.Year(), first.Month(), first.Day(), 0, 0, 0, 0, time.Local); !day.After(last); day = day.AddDate(0, 0, 1) {
		s, ok := sums[day.Format("2006-01-02")]
		if !ok {
			aligned = false
			continue // day unknown — counts below stay partial, coverage nil
		}
		out.ChannelARequests += s[0]
		out.ChannelAInput += s[1]
		out.ChannelAOutput += s[2]
		out.ChannelACached += s[3]
	}
	out.Aligned = aligned

	// ---- Coverage ratios (only meaningful when aligned).
	if aligned {
		out.RequestsCoverage = coverageRatio(out.ChannelBRequests, out.ChannelARequests)
		out.InputCoverage = coverageRatio(out.ChannelBInput, out.ChannelAInput)
		out.OutputCoverage = coverageRatio(out.ChannelBOutput, out.ChannelAOutput)
		out.CachedCoverage = coverageRatio(out.ChannelBCached, out.ChannelACached)
	}
	return out, nil
}

// RequestsReconciliation 是 ReconciliationCoverage 的轻量版（v1.0.6 §2
// 聚合下推）：只填请求计数（通道B = request_log 覆盖索引 COUNT，通道A =
// daily_usage 日行和）与对齐标记——GET /usage/requests 的 recorded/
// confirmable 只消费请求数，Token 覆盖字段保持零值（调用方不序列化它们；
// 需要完整覆盖率的消费方用 ReconciliationCoverage）。1M 库 7d 窗口从
// 全量聚合 ~3s 降到覆盖索引 COUNT ~16ms。
func (d *DB) RequestsReconciliation(fromMS, toMS int64) (*model.ReconciliationCoverage, error) {
	out := &model.ReconciliationCoverage{FromMS: fromMS, ToMS: toMS}
	if toMS <= fromMS {
		return out, nil
	}
	var bCount int64
	if err := d.rd.QueryRow(`SELECT COUNT(*) FROM request_log
		WHERE started_at >= ? AND started_at < ?`, fromMS, toMS).Scan(&bCount); err != nil {
		return nil, err
	}
	out.ChannelBRequests = bCount

	aligned := fromMS == dayStartMSOf(fromMS) && toMS == dayStartMSOf(toMS)
	sums, err := d.dailyWindowSums(fromMS, toMS)
	if err != nil {
		return nil, err
	}
	first := time.UnixMilli(fromMS).In(time.Local)
	last := time.UnixMilli(toMS - 1).In(time.Local)
	for day := time.Date(first.Year(), first.Month(), first.Day(), 0, 0, 0, 0, time.Local); !day.After(last); day = day.AddDate(0, 0, 1) {
		s, ok := sums[day.Format("2006-01-02")]
		if !ok {
			aligned = false
			continue
		}
		out.ChannelARequests += s[0]
	}
	out.Aligned = aligned
	if aligned {
		out.RequestsCoverage = coverageRatio(out.ChannelBRequests, out.ChannelARequests)
	}
	return out, nil
}

// dailyWindowSums 读取 [fromMS, toMS-1] 覆盖的本地日范围内的 daily_usage
// 行，返回 date → {requests, input, output, cached}（ReconciliationCoverage
// 与 RequestsReconciliation 共用的单查询原语——窗口日数 ≤366，一次范围
// 扫描取回全部日行）。
func (d *DB) dailyWindowSums(fromMS, toMS int64) (map[string][4]int64, error) {
	sums := map[string][4]int64{}
	first := time.UnixMilli(fromMS).In(time.Local)
	last := time.UnixMilli(toMS - 1).In(time.Local)
	rows, err := d.rd.Query(`SELECT date, requests, input_tokens, output_tokens, cached_tokens
		FROM daily_usage WHERE date >= ? AND date <= ?`,
		first.Format("2006-01-02"), last.Format("2006-01-02"))
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var date string
		var s [4]int64
		if err := rows.Scan(&date, &s[0], &s[1], &s[2], &s[3]); err != nil {
			rows.Close()
			return nil, err
		}
		sums[date] = s
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return sums, nil
}

// coverageRatio = B/A, nil when the denominator is ≤0 (unreliable → "—").
func coverageRatio(b, a int64) *float64 {
	if a <= 0 {
		return nil
	}
	r := float64(b) / float64(a)
	return &r
}

// dayStartMSOf returns the local midnight that starts the day containing ms.
func dayStartMSOf(ms int64) int64 {
	t := time.UnixMilli(ms).In(time.Local)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.Local).UnixMilli()
}
