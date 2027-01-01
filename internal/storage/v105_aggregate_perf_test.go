// v105_aggregate_perf_test.go — v1.0.5 契约 §6：request_log 聚合的
// 「优化前（Go 侧全量读入求和）vs 优化后（SQL 端聚合）」等价性与性能验证。
//
// 背景：Aggregate 旧实现把窗口内全部行读进内存再 Go 侧 sumRows——10 万条
// 记录时托盘/概览路径每采集周期全量扫描。v1.0.5 改为 SQL 端 SUM（started_at
// 索引收敛扫描范围）。本文件验证两条路径逐字段等价，并给出耗时/分配对比。
//
// 运行：go test ./internal/storage -run TestV105Aggregate -count=1
//
//	go test ./internal/storage -bench BenchmarkV105Aggregate100k -benchtime=20x -run '^$'
package storage

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// seedV105Requests 批量注入 n 条今日 request_log 终态行（单事务分块多值
// INSERT，10 万条秒级完成）。decode_tok_s 混合 nil/0/正值，覆盖加权平均的
// 全部分支。
func seedV105Requests(t testing.TB, db *DB, n int) {
	t.Helper()
	now := time.Now()
	dayStart, _ := TodayBounds(now)
	// 行在「今日已过去的时间」内均匀分布（避免全部落在同一毫秒）。
	spanMS := now.UnixMilli() - dayStart
	if spanMS < 1 {
		spanMS = 1
	}
	const chunk = 500
	inserted := 0
	for inserted < n {
		end := inserted + chunk
		if end > n {
			end = n
		}
		rows := make([]RequestLogRow, 0, end-inserted)
		for i := inserted; i < end; i++ {
			ended := dayStart + int64(i)%spanMS + 1000
			row := RequestLogRow{
				ID:               fmt.Sprintf("perf-%06d", i),
				EngineInstanceID: "perf-instance",
				Model:            "Qwen4-35B",
				StartedAt:        dayStart + int64(i*7)%spanMS,
				EndedAt:          &ended,
				Status:           "completed",
				InputTokens:      1000 + int64(i%500),
				OutputTokens:     200 + int64(i%150),
				CachedTokens:     300 + int64(i%100),
				TotalTokens:      1200 + int64(i%650),
				DurationMs:       2000 + int64(i%3000),
			}
			switch i % 3 {
			case 0: // nil：无 decode 样本
			case 1: // 0：有列但被过滤（decode_tok_s > 0 不成立）
				zero := 0.0
				row.DecodeTokS = &zero
			default: // 正值：进入加权平均
				v := 10.0 + float64(i%90)/10.0
				row.DecodeTokS = &v
			}
			rows = append(rows, row)
		}
		if err := insertRequestRowsForPerf(db, rows); err != nil {
			t.Fatalf("批量注入 request_log 失败（%d 条起）: %v", inserted, err)
		}
		inserted = end
	}
	// 通道A 今日行（aggregateToday 的权威优先分支）。
	if err := db.UpsertDailyUsage(DailyUsageRow{
		Date: now.Format("2006-01-02"), InputTokens: 1, OutputTokens: 2,
		CachedTokens: 3, TotalTokens: 150000000, Requests: 12345,
		Completeness: "complete",
	}); err != nil {
		t.Fatalf("种子 daily_usage 失败: %v", err)
	}
}

// insertRequestRowsForPerf 单事务多值 INSERT（测试专用快速注入）。
func insertRequestRowsForPerf(db *DB, rows []RequestLogRow) error {
	if len(rows) == 0 {
		return nil
	}
	tx, err := db.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // 提交后回滚为 no-op
	stmt, err := tx.Prepare(`INSERT OR REPLACE INTO request_log
		(id, engine_instance_id, model, started_at, ended_at, status,
		 input_tokens, output_tokens, cached_tokens, prefill_tokens, total_tokens,
		 duration_ms, decode_tok_s, finish_reason, ttft_ms)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, r := range rows {
		if _, err := stmt.Exec(r.ID, r.EngineInstanceID, r.Model, r.StartedAt, r.EndedAt,
			r.Status, r.InputTokens, r.OutputTokens, r.CachedTokens, r.PrefillTokens,
			r.TotalTokens, r.DurationMs, r.DecodeTokS, r.FinishReason, r.TTFTMs); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// TestV105AggregateEquivalenceWithLegacySum 验证 SQL 聚合与旧 Go 侧求和
// 逐字段等价（含加权平均三件套与 Round1 结果）——混合 decode 形态的小数据集。
func TestV105AggregateEquivalenceWithLegacySum(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "perf.db"))
	if err != nil {
		t.Fatalf("打开数据库失败: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	seedV105Requests(t, db, 5000)

	now := time.Now()
	from, to := TodayBounds(now)
	newAgg, err := db.Aggregate(from, to)
	if err != nil {
		t.Fatalf("SQL Aggregate 失败: %v", err)
	}
	rows, err := db.rowsBetween(from, to)
	if err != nil {
		t.Fatalf("rowsBetween 失败: %v", err)
	}
	oldAgg := sumRows(rows)

	if newAgg.RequestCount != oldAgg.RequestCount {
		t.Errorf("RequestCount: SQL=%d, 旧=%d", newAgg.RequestCount, oldAgg.RequestCount)
	}
	if newAgg.InputTokens != oldAgg.InputTokens || newAgg.OutputTokens != oldAgg.OutputTokens ||
		newAgg.CachedTokens != oldAgg.CachedTokens || newAgg.TotalTokens != oldAgg.TotalTokens {
		t.Errorf("Token 列不一致: SQL=(%d,%d,%d,%d), 旧=(%d,%d,%d,%d)",
			newAgg.InputTokens, newAgg.OutputTokens, newAgg.CachedTokens, newAgg.TotalTokens,
			oldAgg.InputTokens, oldAgg.OutputTokens, oldAgg.CachedTokens, oldAgg.TotalTokens)
	}
	if newAgg.decodeSamples != oldAgg.decodeSamples {
		t.Errorf("decodeSamples: SQL=%d, 旧=%d", newAgg.decodeSamples, oldAgg.decodeSamples)
	}
	// 加权平均：浮点求和顺序允许最低位差异，Round1 后必须一致。
	newAvg := newAgg.WeightedAvgDecodeTokS()
	oldAvg := oldAgg.WeightedAvgDecodeTokS()
	switch {
	case newAvg == nil && oldAvg == nil:
	case newAvg == nil || oldAvg == nil:
		t.Errorf("加权平均可得性不一致: SQL=%v, 旧=%v", newAvg, oldAvg)
	case *newAvg != *oldAvg:
		t.Errorf("WeightedAvgDecodeTokS: SQL=%v, 旧=%v", *newAvg, *oldAvg)
	}
}

// BenchmarkV105Aggregate100k 对比 10 万条记录下旧路径（全量读入内存求和）
// 与新路径（SQL 端聚合）的耗时与分配。报告数据供契约 §6 验收。
func BenchmarkV105Aggregate100k(b *testing.B) {
	db, err := Open(filepath.Join(b.TempDir(), "perf.db"))
	if err != nil {
		b.Fatalf("打开数据库失败: %v", err)
	}
	defer db.Close()
	seedV105Requests(b, db, 100_000)

	now := time.Now()
	from, to := TodayBounds(now)

	b.ReportAllocs()
	b.Run("legacy-memory-sum", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			rows, err := db.rowsBetween(from, to)
			if err != nil {
				b.Fatal(err)
			}
			_ = sumRows(rows)
		}
	})
	b.Run("sql-aggregate", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, err := db.Aggregate(from, to); err != nil {
				b.Fatal(err)
			}
		}
	})
}
