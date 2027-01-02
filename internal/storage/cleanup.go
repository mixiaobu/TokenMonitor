// cleanup.go — retention（契约 docs/PHASE3.5-CONTRACT.md §五）：
// 请求明细 vs 历史聚合的过期清理，两族严格独立。
//
// 两个 retention 族互不干扰：删除 45 天前的请求明细不会触碰任何 180 天的
// 聚合行——因为通道 A（而非 request_log）驱动 daily_usage/usage_hourly，
// 这里没有需要重算的聚合，也永远不会触发重算。
//
// v1.0.6 批量清理改造（契约 §1）：分批 DELETE + 每批独立短事务 + 批间让出 +
// ctx 可取消 + 进度上报 + 互斥（cleanupMu）+ 异常中断可恢复（最旧优先，
// 谓词幂等，重试续删）+ PASSIVE checkpoint 定期折 WAL。禁止每次清理自动
// 全量 VACUUM（VACUUM 时机裁定见 cleanup_manual.go Vacuum）。
package storage

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"time"
)

// Contract §五 retention defaults.
const (
	defaultRequestRetentionDays = 30
	defaultHistoryRetentionDays = 366
)

// 批量清理参数（v1.0.6 契约 §1）。
const (
	// retentionBatchSize 单条 DELETE 语句的行数上限。契约区间 2000–5000：
	// 2000 在「单批持锁时长」（1M 库单批 ~几十 ms）与「提交次数开销」之间
	// 取平衡（v106_bench_test.go TestRetentionBatchThroughput 实测调优）。
	retentionBatchSize = 2000
	// cleanupCheckpointEveryBatches 每 N 批做一次 PASSIVE WAL checkpoint：
	// 大批量删除期间 WAL 有界增长，清理收尾再补一次（checkpointWALPassive）。
	cleanupCheckpointEveryBatches = 16
)

// CleanupProgressFunc 清理进度回调：processed 为本次清理累计已删除行数。
// 回调在清理 goroutine 内同步执行，不得长时间阻塞（契约 §1 进度上报）。
type CleanupProgressFunc func(processed int64)

// ErrCleanupCancelled 标记 ctx 取消导致的清理中断。已提交的批次保留
// （谓词幂等，重试续删）；调用方据 errors.Is 区分取消与真实错误。
var ErrCleanupCancelled = errors.New("清理已取消")

// CleanupExpired deletes expired rows from both retention families:
//
//   - request_log + request_content older than requestRetentionDays
//     (default 30): rows whose started_at/created_at precede the local
//     midnight N days ago survive (same boundary semantics as the phase-3
//     Prune — the boundary day itself is kept); request_content rows with an
//     unknown created_at (NULL) are KEPT — age cannot be proven.
//   - daily_usage + usage_hourly older than historyRetentionDays
//     (default 366): whole local dates before the cutoff.
//
// The families are INDEPENDENT (contract §五): detail deletions never touch
// the aggregate tables and vice versa — no aggregate is ever recomputed
// here. 明细族分批删除（retentionBatchSize，短事务）；聚合族行数有界
// （每日 1 日行 + 24 小时桶），单语句删除。
func (d *DB) CleanupExpired(requestRetentionDays, historyRetentionDays int, now time.Time) error {
	return d.CleanupExpiredContext(context.Background(), requestRetentionDays, historyRetentionDays, now, nil)
}

// CleanupExpiredContext 是 CleanupExpired 的 context/进度变体（v1.0.6 契约 §1
// 批量清理全要素）。互斥：与 CleanupUsage 共享 cleanupMu，重复触发串行化。
// ctx 取消/超时 → 返回包装 ErrCleanupCancelled 的错误，已删批次保留。
func (d *DB) CleanupExpiredContext(ctx context.Context, requestRetentionDays, historyRetentionDays int, now time.Time, prog CleanupProgressFunc) error {
	if requestRetentionDays <= 0 {
		requestRetentionDays = defaultRequestRetentionDays
	}
	if historyRetentionDays <= 0 {
		historyRetentionDays = defaultHistoryRetentionDays
	}
	d.cleanupMu.Lock()
	defer d.cleanupMu.Unlock()

	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	reqCutoff := today.AddDate(0, 0, -requestRetentionDays).UnixMilli()

	var processed int64
	report := func(n int64) {
		processed += n
		if prog != nil {
			prog(processed)
		}
	}

	// ---- detail family: request_log + request_content（分批短事务）。
	// 顺序红线见 deleteRequestDetailsTx 注释（手动清理共用同一语义）。
	if err := d.deleteBatchedLoop(ctx, "request_log", "清理请求日志",
		`DELETE FROM request_log WHERE id IN
			(SELECT id FROM request_log WHERE started_at < ? LIMIT ?)`,
		[]any{reqCutoff}, report); err != nil {
		return err
	}
	if err := d.deleteBatchedLoop(ctx, "request_content", "清理请求内容",
		`DELETE FROM request_content WHERE id IN
			(SELECT id FROM request_content WHERE created_at IS NOT NULL AND created_at < ? LIMIT ?)`,
		[]any{reqCutoff}, report); err != nil {
		return err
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

	// 清理收尾：PASSIVE checkpoint 把删除产生的 WAL 帧折回主库（契约 §1：
	// 定期 PASSIVE；禁止自动全量 VACUUM）。
	d.checkpointWALPassive()
	return nil
}

// deleteBatchedLoop 分批执行单表删除：每批一条 DELETE...LIMIT 语句 = 一个
// 独立自动提交短事务；批间检查 ctx + 让出执行 + 定期 PASSIVE checkpoint。
// 谓词幂等 + 最旧优先 → 中断后重试自动续删（可恢复）。
func (d *DB) deleteBatchedLoop(ctx context.Context, table, errLabel, sqlText string, baseArgs []any, report func(int64)) error {
	batches := 0
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("%s: %w", errLabel, ErrCleanupCancelled)
		}
		args := append(append([]any{}, baseArgs...), retentionBatchSize)
		res, err := d.db.Exec(sqlText, args...)
		if err != nil {
			return fmt.Errorf("%s: %w", errLabel, err)
		}
		n, _ := res.RowsAffected()
		report(n)
		if n < retentionBatchSize {
			return nil
		}
		batches++
		// 批间让出执行（契约 §1）：给采集写入/并发读取插队机会，避免清理
		// 连续占住写连接形成饥饿。
		runtime.Gosched()
		if batches%cleanupCheckpointEveryBatches == 0 {
			d.checkpointWALPassive()
		}
	}
}

// checkpointWALPassive 在写池执行一次 PASSIVE WAL checkpoint：把已提交帧
// 折回主库文件，不阻塞并发读写（仅在恰有写事务进行时让路）。容错：
// checkpoint 失败不影响数据正确性（WAL 仍完整，下次再折），忽略错误。
// 必须在写连接执行（checkpoint 需要写锁）。
func (d *DB) checkpointWALPassive() {
	var busy, walPages, ckptPages int
	_ = d.db.QueryRow(`PRAGMA wal_checkpoint(PASSIVE)`).Scan(&busy, &walPages, &ckptPages)
}
