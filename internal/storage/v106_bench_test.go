// v106_bench_test.go — v1.0.6 存储基线实测（契约 §1）：synchronous NORMAL vs
// FULL 对比、读写分离读池规模基线（1写+2/4/8读）、批量清理计时。
// t.Logf 输出供 C 的 1M harness 参照；除正确性断言外不做硬性门禁。
package storage

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"
)

// seedRequestRows 批量写入 n 行明细（过去 days 天内均匀分布），用于基线负载。
func seedRequestRows(t *testing.T, d *DB, n, days int) {
	t.Helper()
	now := time.Now()
	const batch = 2000
	rows := make([]RequestLogRow, 0, batch)
	for i := 0; i < n; i++ {
		// 均匀铺满过去 days 天：第 i 行偏移 = i × (days 秒数) / n。
		offset := time.Duration(int64(i)*int64(days)*86400/int64(n)) * time.Second
		rows = append(rows, RequestLogRow{
			ID:               fmt.Sprintf("seed-%d", i),
			EngineInstanceID: "inst-bench",
			Model:            "m1",
			StartedAt:        now.Add(-offset).UnixMilli(),
			Status:           "completed",
			InputTokens:      1000,
			OutputTokens:     500,
			CachedTokens:     300,
			TotalTokens:      1500,
			DurationMs:       5000,
			DecodeTokS:       ptrBenchF64(100.0),
		})
		if len(rows) == batch || i == n-1 {
			if err := d.InsertRequests(rows); err != nil {
				t.Fatalf("seed batch: %v", err)
			}
			rows = rows[:0]
		}
	}
}

func ptrBenchF64(v float64) *float64 { return &v }

// percentiles 返回排序切分后的 P50/P95/max。
func percentiles(durs []time.Duration) (p50, p95, max time.Duration) {
	if len(durs) == 0 {
		return
	}
	s := append([]time.Duration(nil), durs...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return s[len(s)/2], s[min(len(s)-1, len(s)*95/100)], s[len(s)-1]
}

// TestSynchronousModeComparison 实测 WAL 下 synchronous NORMAL vs FULL
// （契约 §1 裁定依据）：500 次单行提交事务（每次提交 = 一次 WAL fsync 面）。
// 收益 <5% → 保持 FULL（synchronousMode 常量注释已按此裁定，实测数据见
// 测试输出；若 C 的 1M harness 推翻，改常量即可，连接级 PRAGMA 自动生效）。
func TestSynchronousModeComparison(t *testing.T) {
	d := openTestDB(t)
	commitOnce := func(i int) {
		row := RequestLogRow{
			ID: fmt.Sprintf("sync-%d", i), EngineInstanceID: "inst-sync", Model: "m1",
			StartedAt: time.Now().UnixMilli(), Status: "completed",
			InputTokens: 10, OutputTokens: 5, TotalTokens: 15, DurationMs: 100,
		}
		if _, err := d.UpsertRequestLog([]RequestLogRow{row}); err != nil {
			t.Fatalf("commit %d: %v", i, err)
		}
	}
	// 预热（页缓存/语句缓存暖态，与 C harness 冷热分报口径一致）。
	for i := 0; i < 200; i++ {
		commitOnce(-1 - i)
	}
	const n = 500
	start := time.Now()
	for i := 0; i < n; i++ {
		commitOnce(i)
	}
	full := time.Since(start)

	if _, err := d.db.Exec(`PRAGMA synchronous=NORMAL`); err != nil {
		t.Fatalf("switch NORMAL: %v", err)
	}
	for i := 0; i < 200; i++ {
		commitOnce(-201 - i)
	}
	start = time.Now()
	for i := 0; i < n; i++ {
		commitOnce(1000 + i)
	}
	normal := time.Since(start)

	gain := float64(full-normal) / float64(full) * 100
	t.Logf("synchronous 对比（%d 次提交事务，WAL）：FULL=%v NORMAL=%v NORMAL 收益=%.1f%%",
		n, full.Round(time.Millisecond), normal.Round(time.Millisecond), gain)
	if gain < 5 {
		t.Logf("裁定：收益 <5%% → 保持 FULL（持久性优先，synchronousMode 常量）")
	} else {
		t.Logf("注意：收益 ≥5%%，C 复跑 1M 后可裁定切 NORMAL（掉电窗口见 synchronousMode 注释）")
	}
}

// TestReadWriteSeparationBaseline 读写分离基线（契约 §1 + todo §1/§2）：
// 10 万行库，1 个写 goroutine 持续批量写入，R 个读 goroutine 并发跑
// Aggregate（当日窗口）——R ∈ {2,4,8} 对比读延迟与写吞吐。自测选默认读池
// 规模（当前默认 4，契约 §1）；C 以 1M harness 复跑确认。
func TestReadWriteSeparationBaseline(t *testing.T) {
	if testing.Short() {
		t.Skip("短测模式跳过读写分离基线")
	}
	path := filepath.Join(t.TempDir(), "monitor.db")
	seed, err := openDB(path, 1, nil)
	if err != nil {
		t.Fatalf("open seed: %v", err)
	}
	seedRequestRows(t, seed, 100_000, 30)
	_ = seed.Close()

	const (
		loadWindow = 2 * time.Second
		batchRows  = 500
	)
	for _, readConns := range []int{2, 4, 8} {
		db, err := openDB(path, readConns, nil)
		if err != nil {
			t.Fatalf("openDB(%d): %v", readConns, err)
		}
		var (
			wg        sync.WaitGroup
			readMu    sync.Mutex
			readDurs  []time.Duration
			writeMu   sync.Mutex
			writeDurs []time.Duration
			stop      = make(chan struct{})
		)
		// 写 goroutine：持续批量写入（模拟采集提交）。
		wg.Add(1)
		go func() {
			defer wg.Done()
			i := 0
			for {
				select {
				case <-stop:
					return
				default:
				}
				rows := make([]RequestLogRow, 0, batchRows)
				now := time.Now()
				for j := 0; j < batchRows; j++ {
					rows = append(rows, RequestLogRow{
						ID: fmt.Sprintf("live-%d-%d", readConns, i), EngineInstanceID: "inst-live",
						Model: "m1", StartedAt: now.UnixMilli(), Status: "completed",
						InputTokens: 10, OutputTokens: 5, TotalTokens: 15, DurationMs: 100,
					})
				}
				t0 := time.Now()
				if _, err := db.UpsertRequestLog(rows); err != nil {
					t.Errorf("write: %v", err)
					return
				}
				appendDur(&writeMu, &writeDurs, time.Since(t0))
				i++
			}
		}()
		// 读 goroutines：并发 Aggregate（30d 全窗口，10 万+行扫描面——
		// 与 summary 全年/30d 路径同形的重读负载）。
		readFrom := time.Now().AddDate(0, 0, -30).UnixMilli()
		readTo := time.Now().Add(time.Hour).UnixMilli()
		for r := 0; r < readConns; r++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stop:
						return
					default:
					}
					t0 := time.Now()
					if _, err := db.Aggregate(readFrom, readTo); err != nil {
						t.Errorf("read: %v", err)
						return
					}
					appendDur(&readMu, &readDurs, time.Since(t0))
				}
			}()
		}
		time.Sleep(loadWindow)
		close(stop)
		wg.Wait()

		rp50, rp95, rmax := percentiles(snapshot(&readMu, &readDurs))
		wp50, wp95, wpMax := percentiles(snapshot(&writeMu, &writeDurs))
		t.Logf("读池=%d：读 P50=%v P95=%v max=%v（%d 次）；写批 P50=%v P95=%v max=%v（%d 批）",
			readConns, rp50.Round(time.Microsecond), rp95.Round(time.Microsecond), rmax.Round(time.Millisecond),
			len(readDurs), wp50.Round(time.Millisecond), wp95.Round(time.Millisecond), wpMax.Round(time.Millisecond),
			len(writeDurs))
		_ = db.Close()
	}
}

func appendDur(mu *sync.Mutex, durs *[]time.Duration, d time.Duration) {
	mu.Lock()
	*durs = append(*durs, d)
	mu.Unlock()
}

func snapshot(mu *sync.Mutex, durs *[]time.Duration) []time.Duration {
	mu.Lock()
	defer mu.Unlock()
	return append([]time.Duration(nil), *durs...)
}

// TestBatchedCleanupTiming 批量清理计时（契约 §1）：5 万行、30d 范围清理
// （分批短事务 + 批间让出 + checkpoint），输出总耗时与批次数供 C 参照。
func TestBatchedCleanupTiming(t *testing.T) {
	if testing.Short() {
		t.Skip("短测模式跳过清理计时")
	}
	d := openTestDB(t)
	seedRequestRows(t, d, 50_000, 60) // 60 天分布 → 30d 窗口删一半以上
	var batches, total int64
	start := time.Now()
	res, err := d.CleanupUsageContext(context.Background(), CleanupTypeRequests, CleanupScope30d,
		time.Now(), CleanupOptions{}, func(processed int64) {
			batches++
			total = processed
		})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("CleanupUsageContext: %v", err)
	}
	_ = total
	t.Logf("50k 行 30d 范围清理：耗时 %v，删除 requests=%d，进度回调 %d 次",
		elapsed.Round(time.Millisecond), res.Deleted.Requests, batches)
	// 60 天均匀分布 + 30d 窗口 → 约删一半：剩余 >0 且明显少于总数。
	if n := countTable(t, d, "request_log"); n <= 0 || n >= 50_000 {
		t.Errorf("清理后剩余 = %d, 期望部分删除（0 < n < 50000）", n)
	}
}
