// cleanup_manual.go — 手动清理数据（契约 docs/V1.0.1-CONTRACT.md §3）：
// 用户主动触发的用量数据清理，与 cleanup.go 的 retention 自动过期相互独立。
//
// 三种清理类型：
//   - requests：仅删请求明细（request_log + request_content），聚合/检查点/缺口保留；
//   - history：明细 + 历史聚合（daily_usage / usage_hourly / usage_gaps）；
//   - all：全部用量表清空 + 通道A基线重基 + 请求去重水位推进（核心，见下）。
//
// all 的基线重基是统计正确性的关键：通道A按「引擎累计 totals − 检查点基线」
// 计增量。清空用量表后若把基线清零，重连后首轮采集会把引擎全部历史累计当作
// 增量补回（虚高）。因此：
//   - 引擎累计可得 → 基线重基到清理时刻的引擎当前累计值（不是清零），generation+1；
//   - 引擎离线/不可得 → 保留既有基线（它代表「已计入到这里」），generation+1，
//     置 baseline_pending_confirm 待确认标记；重连后首轮通道A提交推进检查点时
//     标记自然清零（ApplyChannelADelta 构造的新 Checkpoint 该字段为零值，
//     upsertCheckpoint 全行替换），只补清理后新增量。
//
// 请求去重水位：清理删除 request_log 后，引擎环形列表里的旧请求若被明细补全
// 重新投递，不能复活已删行。清理事务内把 collector_checkpoints.last_request_id_seq
// 推进到 MAX(既有水位, 清理时刻已见最大序号)；采集侧据此过滤旧请求
// （ID 复用时以序号 + started_at 双重判断，见 basalt 通道B）。
//
// 事务边界（v1.0.6 契约 §1 裁定）：
//   - type=all（清空全量）：单写事务原子——删除 + 水位推进 + 基线重基一次
//     提交，失败回滚统计不变（1M 级 ~11s 可接受，用户触发低频）；提交后
//     PASSIVE checkpoint + VACUUM（VACUUM 时机裁定见 Vacuum）。
//   - requests/history × 7d/30d/90d（范围清理）：分批 DELETE + 每批独立短
//     事务 + 批间让出 + ctx 可取消 + 进度上报 + 互斥；中断可恢复（谓词幂等、
//     最旧优先，重试续删）。预览一致性用计数校验而非长事务快照（todo §6）。
//
// 清理不触碰：配置/引擎/主题/窗口/网络/硬件设置（本就不在用量表里）；
// engine_instances 是引擎进程注册表（非用量统计），保留；禁止 Basalt totals-reset。
package storage

import (
	"context"
	"database/sql"
	"fmt"
	"runtime"
	"sort"
	"time"
)

// 清理类型与范围（契约 §3 合法组合：requests/history × {7d,30d,90d,all}；
// all 仅 scope=all）。
const (
	CleanupTypeRequests = "requests"
	CleanupTypeHistory  = "history"
	CleanupTypeAll      = "all"

	CleanupScope7d  = "7d"
	CleanupScope30d = "30d"
	CleanupScope90d = "90d"
	CleanupScopeAll = "all"
)

// cleanupBatchSize 单条 DELETE 语句的行数上限（契约 §1 批量区间 2000–5000，
// 与 retention 清理同值调优）。all 路径事务内分批不产生中间提交；范围路径
// 每批一个独立短事务。
const cleanupBatchSize = 2000

// CleanupCounts 是被删行数的分表统计（preview 的 estimated 与清理结果的
// deleted 同构，保证「预览数字 == 实际删除」）。requests 指 request_log 明细
// 行数；request_content 是附属侧表（契约无独立字段，删除数不对外报告）。
type CleanupCounts struct {
	Requests      int64 `json:"requests"`
	HourlyBuckets int64 `json:"hourly_buckets"`
	DailyRows     int64 `json:"daily_rows"`
	Gaps          int64 `json:"gaps"`
}

// CleanupPreviewResult 是 GET /api/v1/usage/cleanup/preview 的响应体（契约 §3）。
// From/To 为被删日期范围（本地自然日闭区间，无数据时为 nil → JSON null）。
type CleanupPreviewResult struct {
	Type      string        `json:"type"`
	Scope     string        `json:"scope"`
	From      *string       `json:"from"`
	To        *string       `json:"to"`
	Estimated CleanupCounts `json:"estimated"`
	// KeepsSummary：requests=true（保留聚合）；history/all=false。
	KeepsSummary bool `json:"keeps_summary"`
	// RebasesBaseline：all 且引擎累计可得时 true（会重基到当前累计值）。
	RebasesBaseline bool `json:"rebases_baseline"`
}

// CleanupResult 是 POST /api/v1/usage/cleanup 的存储层结果。
type CleanupResult struct {
	Deleted CleanupCounts
	// RebasedBaseline：all 且引擎累计可得（重基到当前累计值）时 true；
	// 离线保留基线的重基同样发生（generation+1 + 待确认标记），定义与
	// preview 保持一致，便于前端文案统一。
	RebasedBaseline bool
	// AffectedDates 是被删数据覆盖的本地自然日（升序去重）；all 为空。
	AffectedDates []string
}

// CleanupOptions 是清理的可选输入（均由调用方/handler 从采集器现状解析）。
type CleanupOptions struct {
	// EngineTotals 清理时刻的引擎累计 totals（六计数器）。nil 或全零 =
	// 不可得（引擎离线）→ all 清理走「保留基线 + 待确认标记」路径。
	EngineTotals *ChannelATotals
	// RequestSeqWatermark 清理时刻引擎已见的最大请求序号（0 = 未知，
	// 保留既有水位）。用于防止环形列表旧请求在明细补全时复活。
	RequestSeqWatermark int64
}

// ValidateCleanupCombo 校验清理类型/范围的合法组合（契约 §3）。
// requests/history 允许全部 4 个 scope；all 仅允许 scope=all。
func ValidateCleanupCombo(typ, scope string) error {
	switch typ {
	case CleanupTypeRequests, CleanupTypeHistory:
		switch scope {
		case CleanupScope7d, CleanupScope30d, CleanupScope90d, CleanupScopeAll:
			return nil
		}
	case CleanupTypeAll:
		if scope == CleanupScopeAll {
			return nil
		}
	}
	return fmt.Errorf("非法清理组合 type=%q scope=%q(合法: requests/history × 7d|30d|90d|all,all 仅 all)", typ, scope)
}

// cleanupWindow 把 scope 解析成本地自然日删除边界：
// 删除 day < cutoffDate 的数据（保留最近 N 个自然日含今天）；
// cutoffDate 为空 = 删除全部日期。cutoffMS 是 cutoffDate 的本地零点对应
// unix ms（request_log 按 started_at 毫秒比较，与 retention 清理同边界语义）。
type cleanupWindow struct {
	all        bool
	cutoffDate string
	cutoffMS   int64
}

func resolveCleanupWindow(scope string, now time.Time) (cleanupWindow, error) {
	switch scope {
	case CleanupScopeAll:
		return cleanupWindow{all: true}, nil
	case CleanupScope7d:
		return resolveCleanupWindowDays(7, now)
	case CleanupScope30d:
		return resolveCleanupWindowDays(30, now)
	case CleanupScope90d:
		return resolveCleanupWindowDays(90, now)
	}
	return cleanupWindow{}, fmt.Errorf("scope 无效 %q", scope)
}

// resolveCleanupWindowDays 保留最近 N 个自然日（含今天）→ 删除 day < today−(N−1)。
func resolveCleanupWindowDays(days int, now time.Time) (cleanupWindow, error) {
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	cutoff := today.AddDate(0, 0, -(days - 1))
	return cleanupWindow{cutoffDate: cutoff.Format("2006-01-02"), cutoffMS: cutoff.UnixMilli()}, nil
}

// CleanupPreview 统计将删除的行数与被删日期范围（不写库）。数字与
// CleanupUsage 实际删除完全一致（同一窗口解析 + 同一谓词）。
func (d *DB) CleanupPreview(typ, scope string, now time.Time, engineTotals *ChannelATotals) (CleanupPreviewResult, error) {
	var res CleanupPreviewResult
	if err := ValidateCleanupCombo(typ, scope); err != nil {
		return res, err
	}
	win, err := resolveCleanupWindow(scope, now)
	if err != nil {
		return res, err
	}
	res.Type, res.Scope = typ, scope
	res.KeepsSummary = typ == CleanupTypeRequests
	res.RebasesBaseline = typ == CleanupTypeAll && engineTotals != nil && !engineTotals.IsZero()

	counts, from, to, err := d.cleanupWindowStats(win, typ)
	if err != nil {
		return res, err
	}
	res.Estimated = counts
	res.From, res.To = from, to
	return res, nil
}

// CleanupUsage 执行清理（契约 §3），委托 CleanupUsageContext（默认 ctx/无进度）。
//
//   - requests：删范围内 request_log + request_content；聚合/检查点/缺口保留。
//   - history：再删范围内 usage_hourly + daily_usage + usage_gaps。
//   - all（scope 必须 all）：清空全部用量表 + 基线重基 + 去重水位推进。
//
// all 路径任何一步失败 → 事务回滚，统计不变；范围路径中断保留已提交批次
// （谓词幂等，重试续删）。两路径均可安全重试。
// 成功后调用方（API 层）发布 usage_updated；回滚不发布。
func (d *DB) CleanupUsage(typ, scope string, now time.Time, opts CleanupOptions) (CleanupResult, error) {
	return d.CleanupUsageContext(context.Background(), typ, scope, now, opts, nil)
}

// CleanupUsageContext 是 CleanupUsage 的 context/进度/互斥全要素变体
// （v1.0.6 契约 §1 批量清理）。互斥：与 retention 清理共享 cleanupMu。
// prog 在每批删除后同步回调（累计已删行数），nil = 不上报。
func (d *DB) CleanupUsageContext(ctx context.Context, typ, scope string, now time.Time, opts CleanupOptions, prog CleanupProgressFunc) (CleanupResult, error) {
	if err := ValidateCleanupCombo(typ, scope); err != nil {
		return CleanupResult{}, err
	}
	d.cleanupMu.Lock()
	defer d.cleanupMu.Unlock()
	if typ == CleanupTypeAll {
		return d.cleanupAllAtomic(now, opts)
	}
	return d.cleanupScoped(ctx, typ, scope, now, opts, prog)
}

// cleanupAllAtomic 清空全量（type=all）：单写事务原子执行（契约 §1「清空
// 全量原子性」）。1M 级实测 ~11s 可接受（用户触发低频）；回滚即统计不变。
// 提交后收尾：PASSIVE checkpoint → VACUUM（裁定见 Vacuum 注释）。
func (d *DB) cleanupAllAtomic(now time.Time, opts CleanupOptions) (CleanupResult, error) {
	var res CleanupResult
	win, err := resolveCleanupWindow(CleanupScopeAll, now)
	if err != nil {
		return res, err
	}
	nowMS := now.UnixMilli()

	tx, err := d.db.Begin()
	if err != nil {
		return res, err
	}
	defer tx.Rollback() //nolint:errcheck // 提交后的回滚是 no-op

	// 删除前先统计：preview 与 deleted 同源自同一谓词，数字必然一致；
	// 受影响日期必须在明细删除前采集（删除后无从查起）。
	counts, err := d.cleanupCountsOn(tx, win, CleanupTypeAll)
	if err != nil {
		return res, err
	}
	res.Deleted = *counts

	// ---- 请求明细族。
	if err := deleteRequestDetailsTx(tx, win); err != nil {
		return res, err
	}

	// ---- 历史聚合族。
	if err := deleteHistoryTx(tx, win); err != nil {
		return res, err
	}

	// ---- 请求去重水位：推进到 MAX(既有, 清理时刻已见最大序号)。
	// 环形列表里的旧请求序号 ≤ 水位 → 采集侧不再写入已删行；清理前已删的
	// 旧请求不复活。序号未知（0）时保持既有水位不回退。
	if err := advanceRequestSeqWatermarkTx(tx, opts.RequestSeqWatermark, nowMS); err != nil {
		return res, err
	}

	// ---- 基线重基：引擎累计可得 → 基线 = 当前累计值；
	// 不可得 → 保留既有基线 + 待确认标记。两种路径 generation 都 +1。
	rebased, err := rebaseCheckpointsTx(tx, opts.EngineTotals, nowMS)
	if err != nil {
		return res, err
	}
	res.RebasedBaseline = rebased

	if err := tx.Commit(); err != nil {
		return res, err
	}
	// 提交后收尾（契约 §1 checkpoint 策略）：先 PASSIVE 折 WAL，再 VACUUM
	// 回收删除留下的空闲页——全量清空是唯一自动 VACUUM 时机（裁定见 Vacuum）。
	d.checkpointWALPassive()
	if err := d.vacuumUnlocked(); err != nil {
		return res, err
	}
	return res, nil
}

// cleanupScoped 范围清理（requests/history × 7d/30d/90d）：分批 DELETE +
// 每批独立短事务 + 批间让出 + ctx 可取消 + 进度上报。中断保留已提交批次
// （谓词幂等、最旧优先），重试续删；预览一致性用计数校验（todo §6）。
func (d *DB) cleanupScoped(ctx context.Context, typ, scope string, now time.Time, opts CleanupOptions, prog CleanupProgressFunc) (CleanupResult, error) {
	var res CleanupResult
	win, err := resolveCleanupWindow(scope, now)
	if err != nil {
		return res, err
	}
	nowMS := now.UnixMilli()

	// 删除前统计（读池）：与 preview 同源同谓词；批量化后不再用长事务快照。
	counts, err := d.cleanupCountsOn(d.rd, win, typ)
	if err != nil {
		return res, err
	}
	res.Deleted = *counts
	dates, err := d.cleanupWindowDatesOn(d.rd, win, typ)
	if err != nil {
		return res, err
	}
	res.AffectedDates = dates

	var processed int64
	report := func(n int64) {
		processed += n
		if prog != nil {
			prog(processed)
		}
	}

	// ---- 请求明细族：分批短事务（content 先于 log，顺序红线见下）。
	if err := d.deleteScopedDetails(ctx, win, report); err != nil {
		return res, err
	}
	// ---- 历史聚合族（history）：行数有界（每日 24 桶 + 1 日行 + 少量缺口），
	// 单语句删除（独立短事务）。
	if typ != CleanupTypeRequests {
		if err := deleteHistoryTx(d.db, win); err != nil {
			return res, err
		}
	}
	// ---- 请求去重水位（单语句，幂等：MAX 保证不回退）。
	if err := advanceRequestSeqWatermarkTx(d.db, opts.RequestSeqWatermark, nowMS); err != nil {
		return res, err
	}
	d.checkpointWALPassive()
	return res, nil
}

// deleteScopedDetails 分批删除范围内的 request_content + request_log，每批
// 一个独立自动提交短事务；批间检查 ctx + 让出执行 + 定期 PASSIVE checkpoint。
// 顺序红线：content 必须先于 request_log 删除——依据①的 id 子查询要在
// request_log 仍存在时才能匹配到被删请求的行。
func (d *DB) deleteScopedDetails(ctx context.Context, win cleanupWindow, report func(int64)) error {
	contentWhere, contentArgs := contentRangeWhere(win)
	batches := 0
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("清理请求内容: %w", ErrCleanupCancelled)
		}
		res, err := d.db.Exec(`DELETE FROM request_content WHERE id IN
			(SELECT id FROM request_content WHERE `+contentWhere+` LIMIT ?)`,
			append(append([]any{}, contentArgs...), cleanupBatchSize)...)
		if err != nil {
			return fmt.Errorf("清理请求内容: %w", err)
		}
		n, _ := res.RowsAffected()
		report(n)
		if n < cleanupBatchSize {
			break
		}
		batches++
		runtime.Gosched()
		if batches%cleanupCheckpointEveryBatches == 0 {
			d.checkpointWALPassive()
		}
	}
	logWhere, logArgs := requestRangeWhere(win)
	batches = 0
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("清理请求日志: %w", ErrCleanupCancelled)
		}
		res, err := d.db.Exec(`DELETE FROM request_log WHERE id IN
			(SELECT id FROM request_log WHERE `+logWhere+` LIMIT ?)`,
			append(append([]any{}, logArgs...), cleanupBatchSize)...)
		if err != nil {
			return fmt.Errorf("清理请求日志: %w", err)
		}
		n, _ := res.RowsAffected()
		report(n)
		if n < cleanupBatchSize {
			break
		}
		batches++
		runtime.Gosched()
		if batches%cleanupCheckpointEveryBatches == 0 {
			d.checkpointWALPassive()
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// 事务内删除
// ---------------------------------------------------------------------------

// deleteRequestDetailsTx 分批删除范围内的 request_log + request_content
// （单事务内语句级分批，用于 all 原子路径；范围路径走 deleteScopedDetails）。
// request_content 的两类删除依据：① 行属于被删请求（同 id，覆盖 created_at
// 为 NULL 的未知年龄行）；② created_at 可证明过期（孤儿行）。两者都无法证明
// 年龄的行保留（与 retention 清理同语义）。
// 顺序红线：content 必须先于 request_log 删除——依据①的 id 子查询要在
// request_log 仍存在时才能匹配到被删请求的行。
func deleteRequestDetailsTx(tx *sql.Tx, win cleanupWindow) error {
	contentWhere, contentArgs := contentRangeWhere(win)
	for {
		res, err := tx.Exec(`DELETE FROM request_content WHERE id IN
			(SELECT id FROM request_content WHERE `+contentWhere+` LIMIT ?)`,
			append(contentArgs, cleanupBatchSize)...)
		if err != nil {
			return fmt.Errorf("清理请求内容: %w", err)
		}
		n, _ := res.RowsAffected()
		if n < cleanupBatchSize {
			break
		}
	}
	logWhere, logArgs := requestRangeWhere(win)
	for {
		res, err := tx.Exec(`DELETE FROM request_log WHERE id IN
			(SELECT id FROM request_log WHERE `+logWhere+` LIMIT ?)`,
			append(logArgs, cleanupBatchSize)...)
		if err != nil {
			return fmt.Errorf("清理请求日志: %w", err)
		}
		n, _ := res.RowsAffected()
		if n < cleanupBatchSize {
			break
		}
	}
	return nil
}

// deleteHistoryTx 删除范围内的 daily_usage / usage_hourly / usage_gaps。
// 行数有界（每日 24 个小时桶 + 1 个日行 + 少量缺口），单语句删除。
// ex 为 *sql.Tx（all 原子路径）或 *sql.DB（范围路径，自动提交短事务）。
func deleteHistoryTx(ex execer, win cleanupWindow) error {
	deletes := []struct {
		table, column string
	}{
		{"usage_hourly", "day"},
		{"daily_usage", "date"},
		{"usage_gaps", "day"},
	}
	for _, dq := range deletes {
		where, args := dateColumnWhere(dq.column, win)
		if _, err := ex.Exec(`DELETE FROM `+dq.table+` WHERE `+where, args...); err != nil {
			return fmt.Errorf("清理 %s: %w", dq.table, err)
		}
	}
	return nil
}

// requestRangeWhere 返回 request_log 的删除谓词（started_at 毫秒比较）。
func requestRangeWhere(win cleanupWindow) (string, []any) {
	if win.all {
		return `1=1`, nil
	}
	return `started_at < ?`, []any{win.cutoffMS}
}

// contentRangeWhere 返回 request_content 的删除谓词：属于被删请求（id 在
// request_log 删除范围内，覆盖 created_at 未知的行）或 created_at 可证明过期。
func contentRangeWhere(win cleanupWindow) (string, []any) {
	if win.all {
		return `1=1`, nil
	}
	return `(id IN (SELECT id FROM request_log WHERE started_at < ?)
		OR (created_at IS NOT NULL AND created_at < ?))`, []any{win.cutoffMS, win.cutoffMS}
}

// dateColumnWhere 返回按日期列（day/date，TEXT YYYY-MM-DD）删除的谓词。
func dateColumnWhere(column string, win cleanupWindow) (string, []any) {
	if win.all {
		return `1=1`, nil
	}
	return column + ` < ?`, []any{win.cutoffDate}
}

// ---------------------------------------------------------------------------
// 统计（preview 与清理结果共用，保证数字一致）
// ---------------------------------------------------------------------------

// cleanupWindowStats 统计删除窗口内各表行数与被删日期范围（供 preview）。
func (d *DB) cleanupWindowStats(win cleanupWindow, typ string) (CleanupCounts, *string, *string, error) {
	counts, err := d.cleanupCountsOn(d.rd, win, typ)
	if err != nil {
		return CleanupCounts{}, nil, nil, err
	}
	dates, err := d.cleanupWindowDatesOn(d.rd, win, typ)
	if err != nil {
		return CleanupCounts{}, nil, nil, err
	}
	from, to := dateRangeFromDates(dates)
	return *counts, from, to, nil
}

// cleanupCountsOn 统计删除窗口内各表将删除的行数。明细族三种类型都统计；
// 聚合族仅 history/all 统计（requests 类型不删聚合）。
func (d *DB) cleanupCountsOn(q execer, win cleanupWindow, typ string) (*CleanupCounts, error) {
	counts := &CleanupCounts{}
	var err error
	logWhere, logArgs := requestRangeWhere(win)
	if err = q.QueryRow(`SELECT COUNT(*) FROM request_log WHERE `+logWhere, logArgs...).Scan(&counts.Requests); err != nil {
		return nil, fmt.Errorf("统计请求日志: %w", err)
	}
	if typ != CleanupTypeRequests {
		hourlyWhere, hourlyArgs := dateColumnWhere("day", win)
		if err = q.QueryRow(`SELECT COUNT(*) FROM usage_hourly WHERE `+hourlyWhere, hourlyArgs...).Scan(&counts.HourlyBuckets); err != nil {
			return nil, fmt.Errorf("统计小时桶: %w", err)
		}
		dailyWhere, dailyArgs := dateColumnWhere("date", win)
		if err = q.QueryRow(`SELECT COUNT(*) FROM daily_usage WHERE `+dailyWhere, dailyArgs...).Scan(&counts.DailyRows); err != nil {
			return nil, fmt.Errorf("统计每日行: %w", err)
		}
		gapWhere, gapArgs := dateColumnWhere("day", win)
		if err = q.QueryRow(`SELECT COUNT(*) FROM usage_gaps WHERE `+gapWhere, gapArgs...).Scan(&counts.Gaps); err != nil {
			return nil, fmt.Errorf("统计缺口记录: %w", err)
		}
	}
	return counts, nil
}

// cleanupWindowDatesOn 返回删除窗口内实际存在数据的本地自然日集合
// （去重升序；无数据 → 空切片）。preview 取其 min/max 作 from/to，
// CleanupUsage 直接用作 affected_dates。窗口最多 90 天，DISTINCT 有界。
// 明细日期三种类型都采集；聚合日期仅 history/all。
func (d *DB) cleanupWindowDatesOn(q execer, win cleanupWindow, typ string) ([]string, error) {
	seen := map[string]struct{}{}
	var dates []string
	add := func(day string) {
		if _, ok := seen[day]; !ok {
			seen[day] = struct{}{}
			dates = append(dates, day)
		}
	}
	scan := func(query string, args ...any) error {
		rows, err := q.Query(query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var day string
			if err := rows.Scan(&day); err != nil {
				return err
			}
			add(day)
		}
		return rows.Err()
	}
	// request_log 按 started_at 毫秒存储 → 在 Go 侧转本地自然日（与
	// 聚合表的本地日语义一致，不依赖 SQLite 时区修饰符）。
	{
		where, args := requestRangeWhere(win)
		rows, err := q.Query(`SELECT DISTINCT started_at FROM request_log WHERE `+where, args...)
		if err != nil {
			return nil, fmt.Errorf("统计请求日期: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var ms int64
			if err := rows.Scan(&ms); err != nil {
				return nil, err
			}
			add(time.UnixMilli(ms).In(time.Local).Format("2006-01-02"))
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	if typ != CleanupTypeRequests {
		for _, tq := range []struct{ table, column string }{
			{"daily_usage", "date"},
			{"usage_hourly", "day"},
			{"usage_gaps", "day"},
		} {
			where, args := dateColumnWhere(tq.column, win)
			if err := scan(`SELECT DISTINCT `+tq.column+` FROM `+tq.table+` WHERE `+where, args...); err != nil {
				return nil, fmt.Errorf("统计 %s 日期: %w", tq.table, err)
			}
		}
	}
	sort.Strings(dates)
	return dates, nil
}

// dateRangeFromDates 从日期集合取闭区间 [min, max]（无数据 → nil, nil）。
func dateRangeFromDates(dates []string) (*string, *string) {
	if len(dates) == 0 {
		return nil, nil
	}
	from, to := dates[0], dates[len(dates)-1] // 已排序
	return &from, &to
}

// ---------------------------------------------------------------------------
// 检查点：去重水位推进 + 基线重基
// ---------------------------------------------------------------------------

// advanceRequestSeqWatermarkTx 把所有检查点的 last_request_id_seq 推进到
// MAX(既有, watermark)。watermark ≤ 0（未知）时不写，避免把已知水位清零。
// ex 为 *sql.Tx（all 原子路径）或 *sql.DB（范围路径）。
func advanceRequestSeqWatermarkTx(ex execer, watermark, nowMS int64) error {
	if watermark <= 0 {
		return nil
	}
	_, err := ex.Exec(`UPDATE collector_checkpoints
		SET last_request_id_seq = MAX(last_request_id_seq, ?),
		    updated_at = MAX(updated_at, ?)
		WHERE last_request_id_seq < ?`, watermark, nowMS, watermark)
	return err
}

// rebaseCheckpointsTx 对全部检查点执行基线重基（type=all）：
//   - engineTotals 可得（非 nil 且非全零）：六计数器基线 = 当前累计值，
//     清除待确认标记；
//   - 不可得：保留既有基线值（代表「已计入到这里」），置待确认标记——重连后
//     首轮通道A提交推进检查点时标记自然清零（新 Checkpoint 零值 + 全行替换）。
//
// 两种路径 generation 都 +1（经 upsertCheckpoint 的 MAX 保证不回退）。
// 返回是否发生了「重基到当前累计值」（CleanupResult.RebasedBaseline 语义）。
func rebaseCheckpointsTx(tx *sql.Tx, engineTotals *ChannelATotals, nowMS int64) (bool, error) {
	rows, err := tx.Query(`SELECT instance_id, last_request_id_seq,
		totals_requests_at_checkpoint, totals_prompt_at_checkpoint,
		COALESCE(totals_cached_at_checkpoint, 0), COALESCE(totals_written_at_checkpoint, 0),
		COALESCE(totals_prompt_ms_at_checkpoint, 0), COALESCE(totals_decode_ms_at_checkpoint, 0),
		COALESCE(generation, 0), updated_at, COALESCE(baseline_pending_confirm, 0)
		FROM collector_checkpoints`)
	if err != nil {
		return false, fmt.Errorf("读取检查点: %w", err)
	}
	var cps []Checkpoint
	for rows.Next() {
		var cp Checkpoint
		var pending int
		if err := rows.Scan(&cp.InstanceID, &cp.LastRequestIDSeq,
			&cp.TotalsRequestsAtCheckpoint, &cp.TotalsPromptAtCheckpoint,
			&cp.TotalsCachedAtCheckpoint, &cp.TotalsWrittenAtCheckpoint,
			&cp.TotalsPromptMSAtCheckpoint, &cp.TotalsDecodeMSAtCheckpoint,
			&cp.Generation, &cp.UpdatedAt, &pending); err != nil {
			rows.Close()
			return false, err
		}
		cp.BaselinePendingConfirm = pending != 0
		cps = append(cps, cp)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return false, err
	}
	rows.Close()

	available := engineTotals != nil && !engineTotals.IsZero()
	for _, cp := range cps {
		next := cp
		next.Generation = cp.Generation + 1
		next.UpdatedAt = nowMS
		if available {
			next.TotalsRequestsAtCheckpoint = engineTotals.Requests
			next.TotalsPromptAtCheckpoint = engineTotals.Prompt
			next.TotalsCachedAtCheckpoint = engineTotals.Cached
			next.TotalsWrittenAtCheckpoint = engineTotals.Written
			next.TotalsPromptMSAtCheckpoint = engineTotals.PromptMS
			next.TotalsDecodeMSAtCheckpoint = engineTotals.DecodeMS
			next.BaselinePendingConfirm = false
		} else {
			next.BaselinePendingConfirm = true
		}
		if err := upsertCheckpoint(tx, next); err != nil {
			return false, fmt.Errorf("重基检查点 %s: %w", cp.InstanceID, err)
		}
	}
	return available, nil
}

// ---------------------------------------------------------------------------
// VACUUM
// ---------------------------------------------------------------------------

// Vacuum 重写整库回收空闲页（显式触发面）。VACUUM 不能在事务内执行，且
// 长时间持有写锁——仅在显式调用或 type=all 清空提交后自动执行。
func (d *DB) Vacuum() error {
	d.cleanupMu.Lock()
	defer d.cleanupMu.Unlock()
	return d.vacuumUnlocked()
}

// vacuumUnlocked 是 Vacuum 的无锁实现（调用方已持 cleanupMu）：先 TRUNCATE
// checkpoint 把 WAL 折空（VACUUM 需要独占读写窗口），再 VACUUM。
//
// VACUUM 时机裁定（契约 §1「禁止每次清理自动全量 VACUUM；VACUUM 仅清空
// 全量后或显式触发——A 裁定并注释」）：
//   - 自动 VACUUM 唯一时机 = type=all 清空提交后（cleanupAllAtomic）。
//     理由：全量清空是用户触发的低频操作，删空后主库文件大半是空闲页
//     （1M 级 ~200MB），VACUUM 一次性回收磁盘；代价是整库重写数秒，
//     对低频用户操作可接受。
//   - retention 清理与范围清理永不自动 VACUUM：频率高、删除占比小，
//     整库重写不划算；空闲页留给后续 INSERT 复用（SQLite 页复用机制）。
//   - 其余场景经 Vacuum() 显式触发（运维面）。
func (d *DB) vacuumUnlocked() error {
	var busy, walPages, ckptPages int
	if err := d.db.QueryRow(`PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &walPages, &ckptPages); err != nil {
		return fmt.Errorf("VACUUM 前 checkpoint: %w", err)
	}
	if _, err := d.db.Exec(`VACUUM`); err != nil {
		return fmt.Errorf("VACUUM: %w", err)
	}
	return nil
}
