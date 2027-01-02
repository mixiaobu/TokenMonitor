// measure.go — 测量矩阵计划 + 单元测量（冷/暖分报、P50/P95/P99/max、
// 语句数、池等待、内存分配、CPU、错误数）。
package main

import (
	"fmt"
	"net/http"
	"runtime"
	"sort"
	"time"
)

type cellDef struct {
	name string
	url  string
	// base 是 1M 规模空载下的预热迭代基准；实际迭代 = base × 规模系数 ×
	// 负载系数 × itersScale（见 planCells）。
	base int
}

// keyCells 是「关键端点」子集（clients1/clients5/full/collect 负载下复跑用）。
var keyCellNames = map[string]bool{
	"overview":      true,
	"summary_today": true,
	"summary_365d":  true,
	"requests_p1":   true,
	"requests_deep": true,
	"status":        true,
}

func planCells(profile string, load string, rows int64, itersScale float64) []cellDef {
	today := time.Now().Format("2006-01-02")
	d364 := time.Now().AddDate(0, 0, -364).Format("2006-01-02")
	d30 := time.Now().AddDate(0, 0, -29).Format("2006-01-02")
	d7 := time.Now().AddDate(0, 0, -6).Format("2006-01-02")
	dPast := time.Now().AddDate(0, 0, -40).Format("2006-01-02")

	all := []cellDef{
		{"overview", "/api/v1/overview", 20},
		{"summary_today", "/api/v1/usage/summary?range=today", 20},
		{"summary_7d", "/api/v1/usage/summary?range=7d", 12},
		{"summary_30d", "/api/v1/usage/summary?range=30d", 10},
		{"summary_365d", "/api/v1/usage/summary?range=custom&from=" + d364 + "&to=" + today, 6},
		{"daily_today", "/api/v1/usage/daily?from=" + today + "&to=" + today + "&page_size=14", 12},
		{"daily_30d", "/api/v1/usage/daily?from=" + d30 + "&to=" + today + "&page_size=14", 8},
		{"daily_365d", "/api/v1/usage/daily?from=" + d364 + "&to=" + today + "&page_size=14", 6},
		{"hourly_today", "/api/v1/usage/hourly?date=" + today, 12},
		{"hourly_past", "/api/v1/usage/hourly?date=" + dPast, 8},
		{"trend_today", "/api/v1/usage/trend?range=today", 12},
		{"trend_7d", "/api/v1/usage/trend?range=7d", 10},
		{"trend_30d", "/api/v1/usage/trend?range=30d", 8},
		{"trend_365d", "/api/v1/usage/trend?range=custom&from=" + d364 + "&to=" + today, 5},
		{"requests_p1", "/api/v1/usage/requests?from=" + d7 + "&to=" + today + "&page_size=20", 12},
		{"requests_deep", "/api/v1/usage/requests?from=" + d364 + "&to=" + today + "&page_size=20&page=5", 8},
		{"status", "/api/v1/usage/status", 20},
		{"cleanup_preview", "/api/v1/usage/cleanup/preview?type=all&scope=all", 10},
	}

	var cells []cellDef
	switch profile {
	case "key":
		for _, c := range all {
			if keyCellNames[c.name] {
				cells = append(cells, c)
			}
		}
	default: // core / dists / loads / custom 均跑全清单
		cells = all
	}

	// 规模系数：1万 ×6、10万 ×2、100万 ×1（迭代数随单请求成本反向伸缩，
	// 保持各规模墙钟时间可控）。
	scaleFactor := 1.0
	switch {
	case rows <= 10000:
		scaleFactor = 6.0
	case rows <= 100000:
		scaleFactor = 2.0
	}
	loadFactor := 1.0
	if load != "quiet" {
		loadFactor = 0.6
	}
	for i := range cells {
		n := int(float64(cells[i].base) * scaleFactor * loadFactor * itersScale)
		if n < 3 {
			n = 3
		}
		if n > 120 {
			n = 120
		}
		cells[i].base = n
	}
	return cells
}

// measureCell 执行单个测量单元：1 次冷启动请求 + 3 次预热 + iters 次计量。
// 计量样本前段为 cold 段（前 min(5, iters/4) 个），后段为 warm 段。
func measureCell(stack *stack, client *http.Client, def cellDef) (float64, cellReport) {
	url := stack.base + def.url
	iters := def.base
	rep := cellReport{Name: def.name, URL: def.url, Iters: iters}

	// 冷启动首请求（进程级：DB 页缓存/语句准备/路由首次命中）。
	t0 := time.Now()
	coldErr := doGet(client, url)
	rep.ColdFirstMs = float64(time.Since(t0).Microseconds()) / 1000.0
	if coldErr != nil {
		rep.LastErr = "cold: " + coldErr.Error()
	}

	// 预热（不计入样本）。
	for i := 0; i < 3; i++ {
		_ = doGet(client, url)
	}

	coldN := iters / 4
	if coldN > 5 {
		coldN = 5
	}
	if coldN < 1 {
		coldN = 1
	}

	var m0 runtime.MemStats
	runtime.ReadMemStats(&m0)
	q0 := stack.db.QueryCount()
	s0 := stack.db.Stats()
	cpu0 := processCPUMs()
	durs := make([]time.Duration, iters)
	errs := 0
	lastErr := ""
	for i := 0; i < iters; i++ {
		t0 := time.Now()
		err := doGet(client, url)
		durs[i] = time.Since(t0)
		if err != nil {
			errs++
			lastErr = err.Error()
		}
	}
	var m2 runtime.MemStats
	runtime.ReadMemStats(&m2)
	q1 := stack.db.QueryCount()
	s1 := stack.db.Stats()
	cpu1 := processCPUMs()

	cold := durs[:coldN]
	warm := durs[coldN:]
	rep.ColdIters = coldN
	rep.ColdP50Ms = pct(cold, 0.50)
	rep.ColdP95Ms = pct(cold, 0.95)
	rep.ColdMaxMs = pct(cold, 1.0)
	rep.WarmIters = len(warm)
	rep.P50Ms = pct(warm, 0.50)
	rep.P95Ms = pct(warm, 0.95)
	rep.P99Ms = pct(warm, 0.99)
	rep.MaxMs = pct(warm, 1.0)
	if iters <= 60 {
		rep.AllMs = make([]float64, iters)
		for i, d := range durs {
			rep.AllMs[i] = float64(d.Microseconds()) / 1000.0
		}
	}
	rep.AllocsPerOpKB = float64(m2.TotalAlloc-m0.TotalAlloc) / 1024.0 / float64(iters)
	rep.QPerOp = float64(q1-q0) / float64(iters)
	rep.DBWaitMsPerOp = float64(s1.WaitDuration-s0.WaitDuration) / float64(time.Millisecond) / float64(iters)
	rep.DBConnMax = s1.MaxOpenConnections
	rep.DBInUse = s1.InUse
	rep.CPUMsPerOp = float64(cpu1-cpu0) / float64(iters)
	rep.HeapAllocKB = float64(m2.HeapAlloc) / 1024.0
	rep.Errs = errs
	rep.LastErr = lastErr
	return rep.ColdFirstMs, rep
}

func pct(durs []time.Duration, p float64) float64 {
	if len(durs) == 0 {
		return 0
	}
	sorted := make([]time.Duration, len(durs))
	copy(sorted, durs)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	rank := int(p * float64(len(sorted)))
	if rank < 1 {
		rank = 1
	}
	if rank > len(sorted) {
		rank = len(sorted)
	}
	return float64(sorted[rank-1].Microseconds()) / 1000.0
}

func doGet(client *http.Client, url string) error {
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	buf := make([]byte, 32*1024)
	for {
		_, err := resp.Body.Read(buf)
		if err != nil {
			break
		}
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}

func printCell(r cellReport) {
	fmt.Printf("  %-16s n=%-3d cold=%.0fms | p50=%8.1f p95=%9.1f p99=%9.1f max=%9.1f ms | q/op=%5.1f wait/op=%7.1fms cpu/op=%6.1fms alloc/op=%6.1fKB errs=%d\n",
		r.Name, r.WarmIters, r.ColdFirstMs, r.P50Ms, r.P95Ms, r.P99Ms, r.MaxMs,
		r.QPerOp, r.DBWaitMsPerOp, r.CPUMsPerOp, r.AllocsPerOpKB, r.Errs)
}
