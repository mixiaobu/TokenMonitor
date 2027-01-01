// v105_perf_test.go — v1.0.5 契约 §6：10 万条请求记录下托盘/overview 路径
// 的查询耗时与分配对比（注入 + 计时测试，报告数据供 F 复跑）。
//
// 路径定义：
//   - 旧托盘路径（v1.0.4）：每次刷新 collector.Today() → aggregateToday
//     （通道B Aggregate + 通道A DailyRow）；
//   - 新托盘路径（v1.0.5 §6）：TodayCache.Get——Set/跨天触发之外纯内存；
//   - overview 路径（REST/SSE 权威读取）：db.Aggregate（v1.0.5 起 SQL 端聚合）。
//
// 运行：go test ./internal/app -run TestV105TrayPathPerf100k -count=1 -v -timeout 10m
package app

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/model"
	"tokenmonitor/internal/storage"
)

// seedPerfRequests 用公开 storage API 注入 n 条今日 request_log 终态行
// （InsertRequests 单事务；10 万条秒级）。decode 形态混合，与 storage 侧
// perf 测试同构。
func seedPerfRequests(t *testing.T, db *storage.DB, n int) {
	t.Helper()
	now := time.Now()
	dayStart, _ := storage.TodayBounds(now)
	spanMS := now.UnixMilli() - dayStart
	if spanMS < 1 {
		spanMS = 1
	}
	rows := make([]storage.RequestLogRow, 0, n)
	for i := 0; i < n; i++ {
		ended := dayStart + int64(i)%spanMS + 1000
		row := storage.RequestLogRow{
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
		case 0:
		case 1:
			zero := 0.0
			row.DecodeTokS = &zero
		default:
			v := 10.0 + float64(i%90)/10.0
			row.DecodeTokS = &v
		}
		rows = append(rows, row)
	}
	if err := db.InsertRequests(rows); err != nil {
		t.Fatalf("注入 %d 条 request_log 失败: %v", n, err)
	}
	if err := db.UpsertDailyUsage(storage.DailyUsageRow{
		Date: now.Format("2006-01-02"), InputTokens: 1, OutputTokens: 2,
		CachedTokens: 3, TotalTokens: 150_000_000, Requests: 12_345,
		Completeness: "complete",
	}); err != nil {
		t.Fatalf("种子 daily_usage 失败: %v", err)
	}
}

// TestV105TrayPathPerf100k 计时+分配对比（testing.Benchmark 自动迭代）。
func TestV105TrayPathPerf100k(t *testing.T) {
	dir := t.TempDir()
	db, err := storage.Open(filepath.Join(dir, "monitor.db"))
	if err != nil {
		t.Fatalf("打开数据库失败: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	const records = 100_000
	seedStart := time.Now()
	seedPerfRequests(t, db, records)
	t.Logf("注入 %d 条 request_log 耗时 %v", records, time.Since(seedStart).Round(time.Millisecond))

	col := &v105DBCollector{db: db}
	cache := collector.NewTodayCache(func(time.Time) model.TodayStats { return col.Today() })
	// 模拟生产状态：启动种子/提交采纳后缓存已就绪（托盘热路径）。
	row, err := db.DailyRow(time.Now().Format("2006-01-02"))
	if err != nil {
		t.Fatalf("读取今日 daily_usage 失败: %v", err)
	}
	cache.Set(model.TodayStats{
		TotalTokens: row.TotalTokens, InputTokens: row.InputTokens,
		OutputTokens: row.OutputTokens, CachedTokens: row.CachedTokens,
		RequestCount: row.Requests,
	}, time.Now())

	from, to := storage.TodayBounds(time.Now())

	oldTray := testing.Benchmark(func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			_ = col.Today() // 旧路径：Aggregate(全量读入求和) + DailyRow
		}
	})
	newTray := testing.Benchmark(func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, ok := cache.Get(time.Now()); !ok {
				b.Fatal("缓存未命中")
			}
		}
	})
	overviewAgg := testing.Benchmark(func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, err := db.Aggregate(from, to); err != nil {
				b.Fatal(err)
			}
		}
	})

	f := func(r testing.BenchmarkResult) string {
		return fmt.Sprintf("%v/op, %d B/op, %d allocs/op",
			time.Duration(r.NsPerOp()).Round(time.Microsecond),
			r.AllocedBytesPerOp(), r.AllocsPerOp())
	}
	t.Logf("旧托盘路径 collector.Today()（aggregateToday 全链）: %s", f(oldTray))
	t.Logf("新托盘路径 TodayCache.Get（热路径，零 DB）:        %s", f(newTray))
	t.Logf("overview 路径 db.Aggregate（SQL 端聚合，%d 条）: %s", records, f(overviewAgg))

	// 契约断言：新托盘路径必须比旧路径快一个数量级、分配低两个数量级
	// （热路径纯内存读；残余分配仅为日键格式化的常数开销）。
	if newTray.AllocedBytesPerOp()*100 > oldTray.AllocedBytesPerOp() {
		t.Errorf("新托盘路径分配未显著低于旧路径: %d vs %d B/op",
			newTray.AllocedBytesPerOp(), oldTray.AllocedBytesPerOp())
	}
	if oldTray.NsPerOp() > 0 && float64(newTray.NsPerOp())*10 > float64(oldTray.NsPerOp()) {
		t.Errorf("新托盘路径未显著快于旧路径: %d vs %d ns/op", newTray.NsPerOp(), oldTray.NsPerOp())
	}
}
