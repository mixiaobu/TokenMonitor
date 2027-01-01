// Command v105-perf100k — v1.0.5 契约 §6/§12（Agent F）：10 万条请求记录
// 性能 harness。
//
// 用途：向隔离 SQLite 库注入 N（默认 100000）条 request_log 明细 + 30 天
// 通道A 日行，然后测量托盘/概览/用量各读路径的耗时、分配、CPU 与语句数。
// 同一 harness 在优化前（v1.0.4 代码）与优化后（§6 快照缓存 / SQL 聚合落地）
// 各跑一次即得对比——harness 本身不随被测代码变化。
//
// 关键背景（v1.0.4 代码形态）：storage.Aggregate 不是 SQL 端 SUM——
// rowsBetween 把窗口内全部 request_log 行读进内存、Go 侧 sumRows 求和。
// v1.0.4 托盘每 2s 的 updateTooltip 经 hub.Today() 跑一遍 aggregateToday
// （= 本 harness 的 tray_today_pair：Aggregate 全窗口扫描 + DailyRow）；
// hub.Snapshot() 是 hub 层缓存快照，不付 DB。v1.0.5 §6 TodayCache 落地后
// 托盘热路径 0 条，但缓存失效/跨天的惰性刷新仍走 tray_today_pair 形态。
// 今日行数大时全窗口扫描是托盘/概览的主要 DB 成本（量级随 rows 线性）。
//
// 用法（仓库根目录）：
//
//	$env:Path = "C:\Go\bin;" + $env:Path
//	go run ./tests/v105-perf100k -tag v104-baseline -out shots\v105-verify\perf-v104.json
//
// 输出：人类可读表格 + JSON 报告（-out）。JSON 含 seed 耗时/库大小/每路径
// P50/P95/max、allocs/op、CPU ms/op、语句数/op，供前后两次运行 diff。
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"math/rand"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"syscall"
	"time"

	"tokenmonitor/internal/api"
	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/config"
	"tokenmonitor/internal/model"
	"tokenmonitor/internal/storage"
)

func main() {
	rows := flag.Int("rows", 100000, "注入的 request_log 行数")
	iters := flag.Int("iters", 100, "每路径测量迭代次数")
	dbPath := flag.String("db", "", "数据库路径（默认：系统临时目录自动分配）")
	fresh := flag.Bool("fresh", true, "重建种子数据（false 且文件存在时跳过注入直接测量）")
	out := flag.String("out", "", "JSON 报告输出路径（空 = 不写）")
	tag := flag.String("tag", "", "报告标签（如 v104-baseline / v105-after）")
	noHTTP := flag.Bool("no-http", false, "跳过 HTTP 端到端测量（仅 DB 直测）")
	flag.Parse()

	if *rows <= 0 || *iters <= 0 {
		fmt.Fprintln(os.Stderr, "rows/iters 必须为正整数")
		os.Exit(2)
	}

	dir, err := os.MkdirTemp("", "v105-perf100k-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "创建临时目录失败:", err)
		os.Exit(1)
	}
	defer os.RemoveAll(dir)

	path := *dbPath
	if path == "" {
		path = filepath.Join(dir, "monitor.db")
	}
	if *fresh {
		for _, p := range []string{path, path + "-wal", path + "-shm"} {
			_ = os.Remove(p)
		}
	}

	report := &perfReport{
		Schema:    1,
		Tag:       *tag,
		Timestamp: time.Now().Format(time.RFC3339),
		GOOS:      runtime.GOOS,
		Arch:      runtime.GOARCH,
		Rows:      *rows,
		Iters:     *iters,
		DBPath:    path,
	}

	db, err := storage.Open(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "打开数据库失败:", err)
		os.Exit(1)
	}
	defer db.Close()

	if *fresh {
		seedStart := time.Now()
		if err := seedRequestLog(db, *rows); err != nil {
			fmt.Fprintln(os.Stderr, "种子 request_log 失败:", err)
			os.Exit(1)
		}
		if err := seedChannelA(db); err != nil {
			fmt.Fprintln(os.Stderr, "种子通道A失败:", err)
			os.Exit(1)
		}
		report.SeedMS = float64(time.Since(seedStart).Microseconds()) / 1000.0
	} else {
		fmt.Fprintln(os.Stderr, "警告: -fresh=false，跳过种子注入（直接测量现有库）")
	}
	if fi, err := os.Stat(path); err == nil {
		report.DBSizeMB = float64(fi.Size()) / (1024 * 1024)
	}

	// ---- DB 直测路径 ----
	now := time.Now()
	today := now.Format("2006-01-02")
	tFrom, tTo := storage.TodayBounds(now)
	d30From := now.AddDate(0, 0, -29).Format("2006-01-02")
	d30FromMS, d30ToMS := dayBoundsFor(d30From, today)

	type namedPath struct {
		name string
		fn   func()
	}
	paths := []namedPath{
		{"tray_today_pair", func() {
			// aggregateToday 的语句形态（通道B Aggregate + 通道A DailyRow）=
			// v1.0.4 托盘每刷新的成本；§6 后为缓存失效/跨天惰性刷新的形态。
			agg, _ := db.Aggregate(tFrom, tTo)
			_ = agg.WeightedAvgDecodeTokS()
			_, _ = db.DailyRow(today)
		}},
		{"summary_today", func() {
			// buildSummary 的今日路径：通道B聚合 + 通道A日窗 + 首记录时刻。
			agg, _ := db.Aggregate(tFrom, tTo)
			_ = agg.RequestCount
			paged, _ := db.DailyPage(today, today, 1, 400, "date", "asc")
			_ = paged.Total
			_, _ = db.FirstRecordedAt()
		}},
		{"requests_page_30d", func() {
			// 用量页明细表第 1 页（30 天窗口）+ 对账覆盖（端点同路径）。
			paged, _ := db.RequestLogPage(d30From, today, 1, 20, "started_at", "desc", "", "")
			_ = paged.Total
			_, _ = db.ReconciliationCoverage(d30FromMS, d30ToMS)
		}},
		{"daily_page_30d", func() {
			paged, _ := db.DailyPage(d30From, today, 1, 14, "date", "desc")
			_ = paged.Total
		}},
		{"trend_30d_day", func() {
			// 用量趋势 30 天：rowsBetween 全量载入内存 + Go 侧分桶（随行数线性）。
			pts, _ := db.TrendBuckets(d30FromMS, d30ToMS, "day")
			_ = len(pts)
		}},
	}

	for _, p := range paths {
		report.Paths = append(report.Paths, measure(db, p.name, *iters, p.fn))
	}

	// ---- HTTP 端到端（真实 api.Handler + 假采集器 + 回环服务）----
	if !*noHTTP {
		baseURL, stop := startHTTPServer(db, dir)
		defer stop()
		client := &http.Client{Timeout: 30 * time.Second}
		httpPaths := []struct {
			name string
			url  string
		}{
			{"http_overview", baseURL + "/api/v1/overview"},
			{"http_summary_today", baseURL + "/api/v1/usage/summary?range=today"},
			{"http_requests_7d", baseURL + "/api/v1/usage/requests?from=" + now.AddDate(0, 0, -6).Format("2006-01-02") + "&to=" + today + "&page=1&page_size=20"},
			{"http_trend_30d", baseURL + "/api/v1/usage/trend?range=30d"},
		}
		for _, hp := range httpPaths {
			report.Paths = append(report.Paths, measureHTTP(client, db, hp.name, *iters, hp.url))
		}
	}

	printTable(report)
	if *out != "" {
		if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
			fmt.Fprintln(os.Stderr, "创建报告目录失败:", err)
			os.Exit(1)
		}
		data, err := json.MarshalIndent(report, "", " ")
		if err != nil {
			fmt.Fprintln(os.Stderr, "序列化报告失败:", err)
			os.Exit(1)
		}
		if err := os.WriteFile(*out, data, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "写报告失败:", err)
			os.Exit(1)
		}
		fmt.Printf("JSON 报告已写入: %s\n", *out)
	}
}

// ---------------------------------------------------------------------------
// 测量
// ---------------------------------------------------------------------------

type pathReport struct {
	Name          string  `json:"name"`
	Iters         int     `json:"iters"`
	P50Ms         float64 `json:"p50_ms"`
	P95Ms         float64 `json:"p95_ms"`
	MaxMs         float64 `json:"max_ms"`
	AllocsPerOpKB float64 `json:"allocs_per_op_kb"`
	CPUMsPerOp    float64 `json:"cpu_ms_per_op"`
	QueriesPerOp  float64 `json:"queries_per_op"`
}

type perfReport struct {
	Schema    int          `json:"schema"`
	Tag       string       `json:"tag,omitempty"`
	Timestamp string       `json:"timestamp"`
	GOOS      string       `json:"goos"`
	Arch      string       `json:"arch"`
	Rows      int          `json:"rows"`
	Iters     int          `json:"iters"`
	DBPath    string       `json:"db_path"`
	SeedMS    float64      `json:"seed_ms"`
	DBSizeMB  float64      `json:"db_size_mb"`
	Paths     []pathReport `json:"paths"`
}

func measure(db *storage.DB, name string, iters int, fn func()) pathReport {
	for i := 0; i < 3; i++ {
		fn() // 预热：页缓存/分支预测
	}
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	cpu0 := processCPUTime()
	q0 := db.QueryCount()
	durs := make([]time.Duration, iters)
	for i := 0; i < iters; i++ {
		t0 := time.Now()
		fn()
		durs[i] = time.Since(t0)
	}
	runtime.ReadMemStats(&m1)
	cpu1 := processCPUTime()
	q1 := db.QueryCount()
	return summarize(name, iters, durs, m1.TotalAlloc-m0.TotalAlloc, cpuDeltaMS(cpu0, cpu1), float64(q1-q0)/float64(iters))
}

func measureHTTP(client *http.Client, db *storage.DB, name string, iters int, url string) pathReport {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		panic(err)
	}
	for i := 0; i < 3; i++ {
		doHTTP(client, req)
	}
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	cpu0 := processCPUTime()
	q0 := db.QueryCount()
	durs := make([]time.Duration, iters)
	for i := 0; i < iters; i++ {
		t0 := time.Now()
		doHTTP(client, req)
		durs[i] = time.Since(t0)
	}
	runtime.ReadMemStats(&m1)
	cpu1 := processCPUTime()
	q1 := db.QueryCount()
	return summarize(name, iters, durs, m1.TotalAlloc-m0.TotalAlloc, cpuDeltaMS(cpu0, cpu1), float64(q1-q0)/float64(iters))
}

func doHTTP(client *http.Client, req *http.Request) {
	resp, err := client.Do(req)
	if err != nil {
		panic(err)
	}
	defer resp.Body.Close()
	buf := make([]byte, 32*1024)
	for {
		_, err := resp.Body.Read(buf)
		if err != nil {
			break
		}
	}
}

func summarize(name string, iters int, durs []time.Duration, allocBytes uint64, cpuMS, queries float64) pathReport {
	sort.Slice(durs, func(i, j int) bool { return durs[i] < durs[j] })
	pct := func(p float64) float64 {
		rank := int(p * float64(len(durs)))
		if rank < 1 {
			rank = 1
		}
		if rank > len(durs) {
			rank = len(durs)
		}
		return float64(durs[rank-1].Microseconds()) / 1000.0
	}
	return pathReport{
		Name:          name,
		Iters:         iters,
		P50Ms:         pct(0.50),
		P95Ms:         pct(0.95),
		MaxMs:         float64(durs[len(durs)-1].Microseconds()) / 1000.0,
		AllocsPerOpKB: float64(allocBytes) / 1024.0 / float64(iters),
		CPUMsPerOp:    cpuMS / float64(iters),
		QueriesPerOp:  queries,
	}
}

func printTable(r *perfReport) {
	label := r.Tag
	if label == "" {
		label = "(untagged)"
	}
	fmt.Printf("== v105-perf100k %s | rows=%d iters=%d db=%.1fMB seed=%.0fms ==\n",
		label, r.Rows, r.Iters, r.DBSizeMB, r.SeedMS)
	fmt.Printf("%-22s %10s %10s %10s %12s %12s %10s\n",
		"path", "p50(ms)", "p95(ms)", "max(ms)", "alloc(KB/op)", "cpu(ms/op)", "qry/op")
	for _, p := range r.Paths {
		fmt.Printf("%-22s %10.3f %10.3f %10.3f %12.1f %12.3f %10.2f\n",
			p.Name, p.P50Ms, p.P95Ms, p.MaxMs, p.AllocsPerOpKB, p.CPUMsPerOp, p.QueriesPerOp)
	}
}

// processCPUTime 返回本进程累计 CPU 时间（用户+内核，毫秒）。Windows 用
// GetProcessTimes；其他平台退化为单调墙钟近似（harness 目标平台为 Windows）。
func processCPUTime() time.Duration {
	if runtime.GOOS == "windows" {
		var creation, exit, kernel, user syscall.Filetime
		h, _ := syscall.GetCurrentProcess()
		syscall.GetProcessTimes(h, &creation, &exit, &kernel, &user)
		hundredNS := int64(kernel.HighDateTime)<<32 | int64(kernel.LowDateTime)
		hundredNS += int64(user.HighDateTime)<<32 | int64(user.LowDateTime)
		// Filetime 单位为 100ns：×100 即纳秒（time.Duration 底层单位）。
		return time.Duration(hundredNS) * 100
	}
	return time.Since(procStart)
}

var procStart = time.Now()

func cpuDeltaMS(a, b time.Duration) float64 {
	d := b - a
	if d < 0 {
		d = 0
	}
	return float64(d.Microseconds()) / 1000.0
}

// ---------------------------------------------------------------------------
// 种子注入
// ---------------------------------------------------------------------------

// seedRequestLog 注入 rows 条 request_log 终态行：40% 落今日（托盘/概览今日
// 聚合的主负载），60% 均摊到过去 29 天（趋势/每日表/明细分页的负载）。
// 固定随机种子——两次运行数据形态一致，前后对比才有意义。
func seedRequestLog(db *storage.DB, rows int) error {
	rng := rand.New(rand.NewSource(42))
	instance := "v105-perf-instance"
	modelName := "Qwen4-35B-A3B-UD-Q8_K_XL"
	finish := "stop"
	now := time.Now()
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)

	const batch = 1000
	todayCount := rows * 4 / 10
	histCount := rows - todayCount
	perDay := histCount / 29

	makeRow := func(i int, startedMS int64) storage.RequestLogRow {
		input := int64(800 + rng.Intn(4000))
		output := int64(100 + rng.Intn(900))
		cached := int64(rng.Intn(int(input) + 1))
		duration := int64(2000 + rng.Intn(28000))
		decode := 20.0 + rng.Float64()*60.0
		ttft := 50.0 + rng.Float64()*400.0
		ended := startedMS + duration
		return storage.RequestLogRow{
			ID:               fmt.Sprintf("perf-%08d", i),
			EngineInstanceID: instance,
			Model:            modelName,
			StartedAt:        startedMS,
			EndedAt:          &ended,
			Status:           "completed",
			InputTokens:      input,
			OutputTokens:     output,
			CachedTokens:     cached,
			PrefillTokens:    nil,
			TotalTokens:      input + output,
			DurationMs:       duration,
			DecodeTokS:       &decode,
			FinishReason:     &finish,
			TTFTMs:           &ttft,
		}
	}

	idx := 0
	batchRows := make([]storage.RequestLogRow, 0, batch)
	flush := func() error {
		if len(batchRows) == 0 {
			return nil
		}
		if err := db.InsertRequests(batchRows); err != nil {
			return err
		}
		batchRows = batchRows[:0]
		return nil
	}

	// 今日 40%：在 [今日 0 点, now] 内随机分布。
	daySpanMS := now.UnixMilli() - todayStart.UnixMilli()
	if daySpanMS < 1 {
		daySpanMS = 1
	}
	for i := 0; i < todayCount; i++ {
		off := rng.Int63n(daySpanMS)
		batchRows = append(batchRows, makeRow(idx, todayStart.UnixMilli()+off))
		idx++
		if len(batchRows) >= batch {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	// 历史 60%：过去 29 天均摊，每天落在该日 0-24 点内。
	for day := 29; day >= 1; day-- {
		dayStart := todayStart.AddDate(0, 0, -day)
		for j := 0; j < perDay; j++ {
			off := rng.Int63n(24 * 3600 * 1000)
			batchRows = append(batchRows, makeRow(idx, dayStart.UnixMilli()+off))
			idx++
			if len(batchRows) >= batch {
				if err := flush(); err != nil {
					return err
				}
			}
		}
	}
	// 余数补到历史第 1 天（histCount 无法被 29 整除的尾部）。
	dayStart := todayStart.AddDate(0, 0, -1)
	for j := 0; j < histCount-29*perDay; j++ {
		batchRows = append(batchRows, makeRow(idx, dayStart.UnixMilli()+rng.Int63n(24*3600*1000)))
		idx++
		if len(batchRows) >= batch {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	return flush()
}

// seedChannelA 按天注入通道A样本（day-29 → 今日，正午采样，累计值逐日增长），
// 产生 30 天 daily_usage/usage_hourly 行与检查点——通道A 聚合路径有真实数据。
// 首个样本为 first_observation（基线），其后每次应用当日增量。跨天窗口未提供
// Attribution → 行带 estimated_time 标记 + usage_gaps 行（与真实采集器同形态，
// 不影响查询性能口径）。
func seedChannelA(db *storage.DB) error {
	instance := "v105-perf-instance"
	now := time.Now()
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	totals := storage.ChannelATotals{}
	for day := 29; day >= 0; day-- {
		noon := todayStart.AddDate(0, 0, -day).Add(12 * time.Hour)
		// 每日增量：请求 200-500，prompt/cached/written 按合理比例增长。
		d64 := int64(day)
		totals.Requests += 200 + d64%7*37
		totals.Prompt += 4_000_000 + d64%5*500_000
		totals.Cached += 1_200_000 + d64%3*300_000
		totals.Written += 900_000 + d64%4*120_000
		totals.PromptMS += 500_000 + d64%6*60_000
		totals.DecodeMS += 800_000 + d64%5*90_000
		if _, err := db.ApplyChannelADelta(storage.ChannelASample{
			InstanceID: instance,
			At:         noon.UnixMilli(),
			Totals:     totals,
		}); err != nil {
			return fmt.Errorf("day-%d 样本: %w", day, err)
		}
	}
	return nil
}

// dayBoundsFor 返回 [from日 0 点, to日次日 0 点) 的毫秒边界（与端点 rangeBounds
// 的日对齐口径一致）。
func dayBoundsFor(fromDate, toDate string) (int64, int64) {
	loc := time.Local
	f, err := time.ParseInLocation("2006-01-02", fromDate, loc)
	if err != nil {
		panic(err)
	}
	t, err := time.ParseInLocation("2006-01-02", toDate, loc)
	if err != nil {
		panic(err)
	}
	return f.UnixMilli(), t.AddDate(0, 0, 1).UnixMilli()
}

// ---------------------------------------------------------------------------
// HTTP 端到端服务（真实 api.Handler + 假采集器）
// ---------------------------------------------------------------------------

func startHTTPServer(db *storage.DB, dir string) (string, func()) {
	store := config.NewStore(dir)
	if _, err := store.Load(); err != nil {
		panic(err)
	}
	hub := collector.NewCollectorHub(&perfFakeCollector{})
	handler := api.New(api.Deps{Cfg: store, RealDB: db, Hub: hub})
	mux := http.NewServeMux()
	handler.Register(mux)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(lis) }()
	base := "http://" + lis.Addr().String()
	return base, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}
}

// perfFakeCollector：HTTP 端到端测量用的最小采集器（引擎字段空值即可——
// 测的是 DB/JSON 路径，不是引擎状态内容）。
type perfFakeCollector struct{}

func (perfFakeCollector) Name() string                      { return "perf-fake" }
func (perfFakeCollector) Start(context.Context)             {}
func (perfFakeCollector) Stop()                             {}
func (perfFakeCollector) SetIntervals(collector.Intervals)  {}
func (perfFakeCollector) Tick(time.Time) []collector.Event  { return nil }
func (perfFakeCollector) Snapshot() collector.Snapshot      { return collector.Snapshot{} }
func (perfFakeCollector) EngineStatus() model.EngineStatus  { return model.EngineStatus{} }
func (perfFakeCollector) RequestList() []model.RequestInfo  { return nil }
func (perfFakeCollector) SystemStatus() *model.SystemStatus { return nil }
func (perfFakeCollector) LiveState() model.LiveState        { return model.LiveState{} }
func (perfFakeCollector) Today() model.TodayStats           { return model.TodayStats{} }
func (perfFakeCollector) ThroughputWindow(time.Duration) []model.ThroughputPoint {
	return nil
}
func (perfFakeCollector) SystemHistory(string, time.Duration, int) []model.HistPoint {
	return nil
}
