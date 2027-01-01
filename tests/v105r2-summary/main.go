// Command v105r2-summary — v1.0.5 R2 契约 §4：summary/overview 延迟 harness
// （Agent E）。
//
// 隔离库（默认 tmp\v105r2-summary\）注入 N 条 request_log（默认 10 万，-rows
// 1000000 跑百万）+ 365 天通道A日行/小时行 + 365 天前首观测的引擎实例，然后
// 在真实 server.New 栈（api.Handler + SSEHub + slowlog 接线）上测量：
//
//   - 端点矩阵：overview / summary / trend / daily / requests / status ×
//     today/7d/30d/365d，静默与带载两轮，P50/P95/P99/max + allocs/op +
//     语句数/op（端点级计时——slowlog 未接线前的占位口径）；
//   - 并发负载：采集写入 goroutine（通道A增量 + 通道B明细 + usage_updated
//     事件）+ 3 条 SSE 客户端 + 4 路 HTTP 客户端，测量期间持续运行；
//   - slowlog 阶段归因：GET /api/v1/debug/slowlog（A 已接线）按 scope+phase
//     聚合 max/avg；未接线（501）时报告标注占位口径；
//   - 95s 卡顿复现尝试：最重路径（365d summary / 30d trend / overview）带载
//     多轮，记录全部时延，报告 >5s/>30s/>95s 越阈次数；
//   - 清理阶段：cleanup preview + execute 计时与删除量。
//
// 用法（仓库根目录）：
//
//	$env:Path = "C:\Go\bin;" + $env:Path
//	go run ./tests/v105r2-summary -rows 100000 -tag v105r2 -out shots\v105r2-stability\summary-latency-100k.json
//
// 输出：控制台表格 + JSON 报告。-reuse-db 复用已种子库；-skip-load/-skip-
// cleanup/-stall-iters 可裁剪阶段。package main，无测试（harness 命令）。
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
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"tokenmonitor/internal/api"
	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/config"
	"tokenmonitor/internal/model"
	"tokenmonitor/internal/server"
	"tokenmonitor/internal/storage"
	"tokenmonitor/internal/usageevent"
)

func main() {
	rows := flag.Int64("rows", 100000, "注入的 request_log 行数")
	tag := flag.String("tag", "", "报告标签")
	out := flag.String("out", "", "JSON 报告输出路径（空 = 不写）")
	dbPath := flag.String("db", "", "数据库路径（默认 tmp\\v105r2-summary\\monitor-<rows>.db）")
	reuseDB := flag.Bool("reuse-db", false, "库存在且非 fresh 时跳过种子直接测量")
	stallIters := flag.Int("stall-iters", 25, "95s 卡顿复现：最重路径带载轮数")
	skipLoad := flag.Bool("skip-load", false, "跳过带载轮与负载发生器")
	skipCleanup := flag.Bool("skip-cleanup", false, "跳过清理阶段")
	seedOnly := flag.Bool("seed-only", false, "只注入种子数据后退出（为矩阵大数实例准备库，不测量）")
	keepDB := flag.Bool("keep-db", true, "保留数据库文件（默认 true，便于复用）")
	flag.Parse()

	if *rows <= 0 {
		fmt.Fprintln(os.Stderr, "rows 必须为正整数")
		os.Exit(2)
	}

	repoRoot := cdMustBeRepo()
	dir := filepath.Join(repoRoot, "tmp", "v105r2-summary")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "创建目录失败:", err)
		os.Exit(1)
	}
	path := *dbPath
	if path == "" {
		path = filepath.Join(dir, fmt.Sprintf("monitor-%d.db", *rows))
	}
	if !*reuseDB || !fileExists(path) {
		for _, p := range []string{path, path + "-wal", path + "-shm"} {
			_ = os.Remove(p)
		}
	}

	report := &reportType{
		Schema:     2,
		Tag:        *tag,
		Timestamp:  time.Now().Format(time.RFC3339),
		GOOS:       runtime.GOOS,
		Arch:       runtime.GOARCH,
		Rows:       *rows,
		DBPath:     path,
		StallIters: *stallIters,
	}

	db, err := storage.Open(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "打开数据库失败:", err)
		os.Exit(1)
	}
	defer db.Close()

	seeded := fileExists(path) && *reuseDB
	if !seeded {
		seedStart := time.Now()
		if err := seedAll(db, *rows); err != nil {
			fmt.Fprintln(os.Stderr, "种子注入失败:", err)
			os.Exit(1)
		}
		report.SeedMs = float64(time.Since(seedStart).Milliseconds())
		if fi, err := os.Stat(path); err == nil {
			report.DBSizeMB = float64(fi.Size()) / (1024 * 1024)
		}
		fmt.Printf("seed: %d rows in %.1fs (db %.1f MB)\n", *rows, report.SeedMs/1000, report.DBSizeMB)
		if *seedOnly {
			fmt.Println("seed-only: done")
			return
		}
	} else {
		fmt.Println("seed: reusing existing db")
		if fi, err := os.Stat(path); err == nil {
			report.DBSizeMB = float64(fi.Size()) / (1024 * 1024)
		}
	}

	// ---- server 接线（镜像 app.go 生产形态：SSE hub + notifier + slowlog） ----
	store := config.NewStore(dir)
	if _, err := store.Load(); err != nil {
		fmt.Fprintln(os.Stderr, "加载配置失败:", err)
		os.Exit(1)
	}
	instance := fmt.Sprintf("v105r2-summary-%d", *rows)
	notifier := usageevent.NewNotifier()
	hub := collector.NewCollectorHub(&fakeCollector{})
	slowlog := api.NewSlowLogRecorder()
	sse := server.NewSSEHub(
		func() (int, int) { return 1000, 1000 },
		func() bool { return false },
		snapshotProviderFor(hub),
	)
	notifier.SetListener(sse)
	hub.AddListener(sse)
	sse.SetUsageRevisionProvider(notifier.CurrentRevision)
	ctx, cancelHub := context.WithCancel(context.Background())
	defer cancelHub()
	hub.Start(ctx, func() (int, int) { return 1000, 1000 })

	staticDir := filepath.Join(dir, "static")
	_ = os.MkdirAll(staticDir, 0o755)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintln(os.Stderr, "监听失败:", err)
		os.Exit(1)
	}
	srv, err := server.New(server.Options{
		Listener: lis,
		StaticFS: os.DirFS(staticDir),
		API: api.Deps{
			Cfg: store, DB: db, RealDB: db, Hub: hub,
			SSE: sse, UsageNotifier: notifier, SlowLog: slowlog,
		},
		SSE:     sse,
		SlowLog: func() any { return slowlog.Entries() },
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "创建 HTTP 服务失败:", err)
		os.Exit(1)
	}
	go func() { _ = srv.ListenAndServe() }()
	base := "http://" + srv.CurrentAddr()
	defer func() {
		c, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(c)
	}()

	client := &http.Client{Timeout: 300 * time.Second}
	todayStr := time.Now().Format("2006-01-02")
	d364 := time.Now().AddDate(0, 0, -364).Format("2006-01-02")
	d6 := time.Now().AddDate(0, 0, -6).Format("2006-01-02")

	// ---- 矩阵定义（iters=静默, itersLoaded=带载） ----
	paths := []pathDef{
		{"overview", base + "/api/v1/overview", 30, 15},
		{"summary_today", base + "/api/v1/usage/summary?range=today", 30, 15},
		{"summary_7d", base + "/api/v1/usage/summary?range=7d", 20, 10},
		{"summary_30d", base + "/api/v1/usage/summary?range=30d", 12, 6},
		{"summary_365d", base + "/api/v1/usage/summary?range=custom&from=" + d364 + "&to=" + todayStr, 6, 3},
		{"trend_today", base + "/api/v1/usage/trend?range=today", 20, 10},
		{"trend_7d", base + "/api/v1/usage/trend?range=7d", 15, 8},
		{"trend_30d", base + "/api/v1/usage/trend?range=30d", 10, 5},
		{"trend_365d", base + "/api/v1/usage/trend?range=custom&from=" + d364 + "&to=" + todayStr, 6, 3},
		{"daily_365d", base + "/api/v1/usage/daily?from=" + d364 + "&to=" + todayStr + "&page_size=14", 10, 5},
		{"requests_7d", base + "/api/v1/usage/requests?from=" + d6 + "&to=" + todayStr + "&page_size=20", 10, 5},
		{"status", base + "/api/v1/usage/status", 30, 15},
	}

	slowlogAvail := probeSlowlog(client, base)
	report.SlowlogWired = slowlogAvail
	fmt.Printf("slowlog endpoint: wired=%v\n", slowlogAvail)

	// 静默轮
	fmt.Println("== quiet matrix ==")
	for i := range paths {
		r := measurePath(client, db, paths[i].name, paths[i].url, paths[i].iters, false)
		report.Matrix = append(report.Matrix, r)
		printPath(r)
	}

	// 带载轮
	if !*skipLoad {
		load := startLoad(base, db, notifier, instance, todayStr, 3, 4)
		fmt.Println("== loaded matrix ==")
		for i := range paths {
			r := measurePath(client, db, paths[i].name+"[loaded]", paths[i].url, paths[i].itersLoaded, true)
			report.Matrix = append(report.Matrix, r)
			printPath(r)
		}

		// 95s 卡顿复现尝试（带载，全时延记录）
		fmt.Printf("== stall hunt (%d iters, loaded) ==\n", *stallIters)
		stall := stallHunt(client, base, *stallIters)
		report.Stall = stall
		fmt.Printf("stall: max=%.0fms over5s=%d over30s=%d over95s=%d\n",
			stall.MaxMs, stall.Over5s, stall.Over30s, stall.Over95s)

		report.Load = &loadSummary
		stopLoad(load)
		loadSummary.DurationSec = time.Since(loadStart).Seconds()
	}

	// slowlog 阶段归因（矩阵+卡顿跑完后的环形缓冲快照）
	if slowlogAvail {
		report.SlowlogAttribution = fetchSlowlogAttribution(client, base)
		fmt.Println("== slowlog attribution (top phases by max) ==")
		for _, a := range report.SlowlogAttribution {
			if a.MaxMs < 1 {
				continue
			}
			fmt.Printf("  %-28s %-24s n=%-4d avg=%.1fms max=%.1fms\n", a.Scope, a.Phase, a.Samples, a.AvgMs, a.MaxMs)
		}
	}

	// 清理阶段
	if !*skipCleanup {
		fmt.Println("== cleanup phase ==")
		clean := measureCleanup(client, base)
		report.Cleanup = &clean
		fmt.Printf("cleanup: preview=%.0fms execute=%.0fms\n", clean.PreviewMs, clean.ExecuteMs)
	}

	report.Pass = true // harness 本身无断言门禁；错误在矩阵行内体现
	for _, m := range report.Matrix {
		if m.Errs > 0 {
			report.Pass = false
		}
	}
	report.TS = time.Now().Format(time.RFC3339)

	if *out != "" {
		outPath := *out
		if !filepath.IsAbs(outPath) {
			outPath = filepath.Join(repoRoot, outPath)
		}
		if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err == nil {
			data, _ := json.MarshalIndent(report, "", " ")
			_ = os.WriteFile(outPath, data, 0o644)
			fmt.Println("report written:", outPath)
		}
	}
	if !*keepDB {
		_ = os.Remove(path)
	}
}

// ---------------------------------------------------------------------------
// 种子
// ---------------------------------------------------------------------------

// seedAll 注入 365 天分布的 request_log + 365 天通道A聚合 + 365 天前首观测的
// 引擎实例（coverageStart 覆盖全种子范围，趋势桶不因未观测被省略）。
func seedAll(db *storage.DB, rows int64) error {
	rng := rand.New(rand.NewSource(42))
	instance := "v105r2-summary-seed"
	modelName := "Qwen4-35B-A3B-UD-Q8_K_XL"
	finish := "stop"
	now := time.Now()
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)

	// 今日 10%，其余 364 天均摊（每天确定条数 + 余数补第 1 天）。
	todayCount := rows / 10
	histCount := rows - todayCount
	perDay := histCount / 364
	rem := histCount - perDay*364

	const batch = 2000
	makeRow := func(i int, startedMS int64) storage.RequestLogRow {
		input := int64(800 + rng.Intn(4000))
		output := int64(100 + rng.Intn(900))
		cached := int64(rng.Intn(int(input) + 1))
		duration := int64(2000 + rng.Intn(28000))
		decode := 20.0 + rng.Float64()*60.0
		ttft := 50.0 + rng.Float64()*400.0
		ended := startedMS + duration
		return storage.RequestLogRow{
			ID:               fmt.Sprintf("r2s-%09d", i),
			EngineInstanceID: instance,
			Model:            modelName,
			StartedAt:        startedMS,
			EndedAt:          &ended,
			Status:           "completed",
			InputTokens:      input,
			OutputTokens:     output,
			CachedTokens:     cached,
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
	add := func(startedMS int64) error {
		batchRows = append(batchRows, makeRow(idx, startedMS))
		idx++
		if len(batchRows) >= batch {
			return flush()
		}
		return nil
	}
	daySpanMS := now.UnixMilli() - todayStart.UnixMilli()
	if daySpanMS < 1 {
		daySpanMS = 1
	}
	for i := int64(0); i < todayCount; i++ {
		if err := add(todayStart.UnixMilli() + rng.Int63n(daySpanMS)); err != nil {
			return err
		}
	}
	for day := 364; day >= 1; day-- {
		dayStart := todayStart.AddDate(0, 0, -day)
		n := perDay
		if day == 1 {
			n += rem
		}
		for j := int64(0); j < int64(n); j++ {
			if err := add(dayStart.UnixMilli() + rng.Int63n(24*3600*1000)); err != nil {
				return err
			}
		}
	}
	if err := flush(); err != nil {
		return err
	}

	// 通道A：365 天每日增量样本（累计值逐日增长）→ daily_usage + usage_hourly。
	totals := storage.ChannelATotals{}
	for day := 364; day >= 0; day-- {
		noon := todayStart.AddDate(0, 0, -day).Add(12 * time.Hour)
		d64 := int64(day)
		totals.Requests += 200 + d64%7*37
		totals.Prompt += 4_000_000 + d64%5*500_000
		totals.Cached += 1_200_000 + d64%3*300_000
		totals.Written += 900_000 + d64%4*120_000
		totals.PromptMS += 500_000 + d64%6*60_000
		totals.DecodeMS += 800_000 + d64%5*90_000
		if _, err := db.ApplyChannelADelta(storage.ChannelASample{
			InstanceID: "v105r2-summary-seed",
			At:         noon.UnixMilli(),
			Totals:     totals,
		}); err != nil {
			return fmt.Errorf("day-%d 通道A样本: %w", day, err)
		}
	}

	// 引擎实例：首观测 = 365 天前（coverageStart 覆盖全范围）。
	firstSeen := todayStart.AddDate(0, 0, -365).UnixMilli()
	if err := db.UpsertEngineInstance(model.EngineInstanceInfo{
		InstanceID:  "v105r2-summary-seed",
		EngineSince: firstSeen,
		Commit:      "seed",
		Started:     firstSeen,
		FirstSeenAt: firstSeen,
	}, now); err != nil {
		return fmt.Errorf("引擎实例注册: %w", err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// 测量
// ---------------------------------------------------------------------------

type pathDef struct {
	name        string
	url         string
	iters       int
	itersLoaded int
}

// reportType 是 JSON 报告根结构（schema 2：v1.0.5 R2 §4 延迟 harness）。
type reportType struct {
	Schema             int            `json:"schema"`
	Tag                string         `json:"tag"`
	Timestamp          string         `json:"timestamp"`
	GOOS               string         `json:"goos"`
	Arch               string         `json:"arch"`
	Rows               int64          `json:"rows"`
	DBPath             string         `json:"db_path"`
	DBSizeMB           float64        `json:"db_size_mb"`
	SeedMs             float64        `json:"seed_ms"`
	SlowlogWired       bool           `json:"slowlog_wired"`
	Matrix             []pathReport   `json:"matrix"`
	Load               *loadStatsType `json:"load,omitempty"`
	Stall              stallReport    `json:"stall"`
	SlowlogAttribution []attrEntry    `json:"slowlog_attribution,omitempty"`
	Cleanup            *cleanupReport `json:"cleanup,omitempty"`
	StallIters         int            `json:"stall_iters"`
	Pass               bool           `json:"pass"`
	TS                 string         `json:"ts"`
}

type pathReport struct {
	Name          string  `json:"name"`
	Load          string  `json:"load"`
	Iters         int     `json:"iters"`
	P50Ms         float64 `json:"p50_ms"`
	P95Ms         float64 `json:"p95_ms"`
	P99Ms         float64 `json:"p99_ms"`
	MaxMs         float64 `json:"max_ms"`
	AllocsPerOpKB float64 `json:"allocs_per_op_kb"`
	QueriesPerOp  float64 `json:"queries_per_op"`
	Errs          int     `json:"errs"`
	LastErr       string  `json:"last_err,omitempty"`
}

func measurePath(client *http.Client, db *storage.DB, name, url string, iters int, loaded bool) pathReport {
	load := "quiet"
	if loaded {
		load = "loaded"
	}
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return pathReport{Name: name, Load: load, Iters: iters, Errs: 1, LastErr: err.Error()}
	}
	for i := 0; i < 2; i++ {
		if err := doHTTP(client, req); err != nil {
			return pathReport{Name: name, Load: load, Iters: iters, Errs: 1, LastErr: err.Error()}
		}
	}
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	q0 := db.QueryCount()
	durs := make([]time.Duration, iters)
	errs := 0
	lastErr := ""
	for i := 0; i < iters; i++ {
		t0 := time.Now()
		if err := doHTTP(client, req); err != nil {
			errs++
			lastErr = err.Error()
			durs[i] = time.Since(t0)
			continue
		}
		durs[i] = time.Since(t0)
	}
	runtime.ReadMemStats(&m1)
	q1 := db.QueryCount()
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
		Load:          load,
		Iters:         iters,
		P50Ms:         pct(0.50),
		P95Ms:         pct(0.95),
		P99Ms:         pct(0.99),
		MaxMs:         float64(durs[len(durs)-1].Microseconds()) / 1000.0,
		AllocsPerOpKB: float64(m1.TotalAlloc-m0.TotalAlloc) / 1024.0 / float64(iters),
		QueriesPerOp:  float64(q1-q0) / float64(iters),
		Errs:          errs,
		LastErr:       lastErr,
	}
}

func doHTTP(client *http.Client, req *http.Request) error {
	resp, err := client.Do(req)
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

func printPath(r pathReport) {
	fmt.Printf("  %-28s n=%-3d p50=%8.1f p95=%9.1f p99=%9.1f max=%9.1f ms  q/op=%.1f errs=%d\n",
		r.Name, r.Iters, r.P50Ms, r.P95Ms, r.P99Ms, r.MaxMs, r.QueriesPerOp, r.Errs)
}

// ---------------------------------------------------------------------------
// 并发负载
// ---------------------------------------------------------------------------

type loadCtl struct {
	done       chan struct{}
	wg         sync.WaitGroup
	writerDone atomic.Int64
	sseFrames  [4]atomic.Int64
	sseClients atomic.Int64
	httpOK     atomic.Int64
	httpErr    atomic.Int64
}

var loadStart time.Time
var loadSummary loadStatsType

type loadStatsType struct {
	DurationSec   float64 `json:"duration_sec"`
	WriterCommits int64   `json:"writer_commits"`
	SSEFrames     int64   `json:"sse_frames_total"`
	SSEClients    int64   `json:"sse_clients"`
	HTTP2xx       int64   `json:"http_2xx"`
	HTTPErrs      int64   `json:"http_errs"`
}

func startLoad(base string, db *storage.DB, notifier *usageevent.Notifier, instance, todayStr string, sseN, httpN int) *loadCtl {
	l := &loadCtl{done: make(chan struct{})}
	loadStart = time.Now()

	// 采集写入 goroutine：通道A增量 + usage_updated 事件（500ms）+ 通道B明细（1s）。
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		totals := storage.ChannelATotals{Requests: 5000, Prompt: 20_000_000, Cached: 6_000_000, Written: 4_500_000, PromptMS: 2_500_000, DecodeMS: 4_000_000}
		reqIdx := int64(0)
		tick := time.NewTicker(500 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-l.done:
				return
			case <-tick.C:
			}
			totals.Requests += 3
			totals.Prompt += 30_000
			totals.Cached += 9_000
			totals.Written += 7_500
			totals.PromptMS += 4_000
			totals.DecodeMS += 6_000
			if _, err := db.ApplyChannelADelta(storage.ChannelASample{
				InstanceID: instance, At: time.Now().UnixMilli(), Totals: totals,
			}); err == nil {
				l.writerDone.Add(1)
			}
			notifier.NotifyUsageUpdated(api.UsageUpdateFields{
				AffectedDates:         []string{todayStr},
				ChangedBuckets:        []api.UsageBucketKey{},
				RequestHistoryChanged: reqIdx%2 == 0,
				AggregatesChanged:     true,
			})
			if reqIdx%2 == 0 {
				nowMS := time.Now().UnixMilli()
				started := nowMS - 3000
				_, _ = db.UpsertRequestLog([]storage.RequestLogRow{{
					ID:               fmt.Sprintf("load-%d-%06d", loadStart.UnixNano()/1e6%100000, reqIdx),
					EngineInstanceID: instance,
					Model:            "load-model",
					StartedAt:        started,
					Status:           "completed",
					InputTokens:      1200,
					OutputTokens:     300,
					CachedTokens:     200,
					TotalTokens:      1500,
					DurationMs:       3000,
				}})
			}
			reqIdx++
		}
	}()

	// SSE 客户端。
	for i := 0; i < sseN; i++ {
		l.wg.Add(1)
		go func(idx int) {
			defer l.wg.Done()
			l.sseClients.Add(1)
			for {
				select {
				case <-l.done:
					return
				default:
				}
				frames := l.streamSSE(base, l.done)
				l.sseFrames[idx].Add(frames)
			}
		}(i)
	}

	// HTTP 客户端（多路并发读）。
	loadURLs := []string{
		base + "/api/v1/overview",
		base + "/api/v1/usage/summary?range=7d",
		base + "/api/v1/usage/trend?range=30d",
		base + "/api/v1/usage/daily?page_size=14",
	}
	for i := 0; i < httpN; i++ {
		l.wg.Add(1)
		go func(idx int) {
			defer l.wg.Done()
			c := &http.Client{Timeout: 60 * time.Second}
			tick := time.NewTicker(300 * time.Millisecond)
			defer tick.Stop()
			n := idx
			for {
				select {
				case <-l.done:
					return
				case <-tick.C:
				}
				req, _ := http.NewRequest(http.MethodGet, loadURLs[n%len(loadURLs)], nil)
				n++
				if err := doHTTP(c, req); err != nil {
					l.httpErr.Add(1)
				} else {
					l.httpOK.Add(1)
				}
			}
		}(i)
	}
	return l
}

func (l *loadCtl) streamSSE(base string, done chan struct{}) int64 {
	req, _ := http.NewRequest(http.MethodGet, base+"/api/v1/events", nil)
	req.Header.Set("Accept", "text/event-stream")
	c := &http.Client{Timeout: 0}
	resp, err := c.Do(req)
	if err != nil {
		select {
		case <-done:
			return 0
		case <-time.After(1 * time.Second):
		}
		return 0
	}
	defer resp.Body.Close()
	buf := make([]byte, 8*1024)
	frames := int64(0)
	dataBuf := make([]byte, 0, 64*1024)
	for {
		select {
		case <-done:
			return frames
		default:
		}
		n, err := resp.Body.Read(buf)
		if n > 0 {
			dataBuf = append(dataBuf, buf[:n]...)
			for {
				i := indexDoubleNewline(dataBuf)
				if i < 0 {
					break
				}
				frames++
				dataBuf = dataBuf[i+2:]
			}
			if len(dataBuf) > 256*1024 {
				dataBuf = dataBuf[len(dataBuf)-64*1024:]
			}
		}
		if err != nil {
			return frames
		}
	}
}

func indexDoubleNewline(b []byte) int {
	for i := 0; i+1 < len(b); i++ {
		if b[i] == '\n' && b[i+1] == '\n' {
			return i
		}
	}
	return -1
}

func stopLoad(l *loadCtl) {
	close(l.done)
	l.wg.Wait()
	loadSummary = loadStatsType{
		WriterCommits: l.writerDone.Load(),
		SSEClients:    l.sseClients.Load(),
		HTTP2xx:       l.httpOK.Load(),
		HTTPErrs:      l.httpErr.Load(),
	}
	for i := range l.sseFrames {
		loadSummary.SSEFrames += l.sseFrames[i].Load()
	}
}

// ---------------------------------------------------------------------------
// 95s 卡顿复现尝试
// ---------------------------------------------------------------------------

type stallReport struct {
	Iters    int       `json:"iters"`
	AllMs    []float64 `json:"all_ms"`
	MaxMs    float64   `json:"max_ms"`
	Over5s   int       `json:"over_5s"`
	Over30s  int       `json:"over_30s"`
	Over95s  int       `json:"over_95s"`
	WorstURL string    `json:"worst_url"`
}

func stallHunt(client *http.Client, base string, iters int) stallReport {
	todayStr := time.Now().Format("2006-01-02")
	d364 := time.Now().AddDate(0, 0, -364).Format("2006-01-02")
	d30 := time.Now().AddDate(0, 0, -29).Format("2006-01-02")
	targets := []string{
		base + "/api/v1/usage/summary?range=custom&from=" + d364 + "&to=" + todayStr,
		base + "/api/v1/usage/trend?range=custom&from=" + d30 + "&to=" + todayStr,
		base + "/api/v1/overview",
	}
	rep := stallReport{Iters: iters}
	for i := 0; i < iters; i++ {
		url := targets[i%len(targets)]
		req, _ := http.NewRequest(http.MethodGet, url, nil)
		t0 := time.Now()
		err := doHTTP(client, req)
		ms := float64(time.Since(t0).Microseconds()) / 1000.0
		rep.AllMs = append(rep.AllMs, ms)
		if ms > rep.MaxMs {
			rep.MaxMs = ms
			rep.WorstURL = url
		}
		if ms > 5000 {
			rep.Over5s++
		}
		if ms > 30000 {
			rep.Over30s++
		}
		if ms > 95000 {
			rep.Over95s++
		}
		if err != nil {
			fmt.Printf("  stall iter %d: err %v\n", i, err)
		}
	}
	return rep
}

// ---------------------------------------------------------------------------
// slowlog 消费
// ---------------------------------------------------------------------------

type attrEntry struct {
	Scope   string  `json:"scope"`
	Phase   string  `json:"phase"`
	Samples int     `json:"samples"`
	AvgMs   float64 `json:"avg_ms"`
	MaxMs   float64 `json:"max_ms"`
}

func probeSlowlog(client *http.Client, base string) bool {
	resp, err := client.Get(base + "/api/v1/debug/slowlog")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == 200
}

func fetchSlowlogAttribution(client *http.Client, base string) []attrEntry {
	resp, err := client.Get(base + "/api/v1/debug/slowlog")
	if err != nil || resp.StatusCode != 200 {
		return nil
	}
	defer resp.Body.Close()
	// 端点形状：api.WriteJSON(slowLog()) → 裸数组（Entries() 直接序列化）。
	var entries []struct {
		Scope string  `json:"scope"`
		Phase string  `json:"phase"`
		DurMS float64 `json:"dur_ms"`
		Rows  int64   `json:"rows"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&entries); err != nil {
		return nil
	}
	agg := map[string]*attrEntry{}
	var order []string
	for _, e := range entries {
		key := e.Scope + "|" + e.Phase
		a, ok := agg[key]
		if !ok {
			a = &attrEntry{Scope: e.Scope, Phase: e.Phase}
			agg[key] = a
			order = append(order, key)
		}
		a.Samples++
		a.AvgMs += e.DurMS
		if e.DurMS > a.MaxMs {
			a.MaxMs = e.DurMS
		}
	}
	out := make([]attrEntry, 0, len(order))
	for _, k := range order {
		a := agg[k]
		a.AvgMs = a.AvgMs / float64(a.Samples)
		out = append(out, *a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].MaxMs > out[j].MaxMs })
	return out
}

// ---------------------------------------------------------------------------
// 清理阶段
// ---------------------------------------------------------------------------

type cleanupReport struct {
	PreviewMs float64 `json:"preview_ms"`
	ExecuteMs float64 `json:"execute_ms"`
	Resp      string  `json:"resp,omitempty"`
}

func measureCleanup(client *http.Client, base string) cleanupReport {
	rep := cleanupReport{}
	t0 := time.Now()
	resp, err := client.Get(base + "/api/v1/usage/cleanup/preview?type=all&scope=all")
	if err == nil {
		rep.PreviewMs = float64(time.Since(t0).Microseconds()) / 1000.0
		body := readAll(resp)
		rep.Resp = truncate(body, 400)
	}
	t0 = time.Now()
	// POST /usage/cleanup 读 JSON body（{"type","scope"}），不是 query。
	req, _ := http.NewRequest(http.MethodPost, base+"/api/v1/usage/cleanup", strings.NewReader(`{"type":"all","scope":"all"}`))
	req.Header.Set("Content-Type", "application/json")
	resp2, err := client.Do(req)
	if err == nil {
		rep.ExecuteMs = float64(time.Since(t0).Microseconds()) / 1000.0
		body := readAll(resp2)
		rep.Resp = truncate(body, 400)
	}
	return rep
}

func readAll(resp *http.Response) string {
	defer resp.Body.Close()
	buf := make([]byte, 64*1024)
	n, _ := resp.Body.Read(buf)
	return string(buf[:n])
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// ---------------------------------------------------------------------------
// 假采集器（HTTP/DB 路径测量用；引擎字段空值即可）
// ---------------------------------------------------------------------------

type fakeCollector struct{}

func (fakeCollector) Name() string                      { return "r2-fake" }
func (fakeCollector) Start(context.Context)             {}
func (fakeCollector) Stop()                             {}
func (fakeCollector) SetIntervals(collector.Intervals)  {}
func (fakeCollector) Tick(time.Time) []collector.Event  { return nil }
func (fakeCollector) Snapshot() collector.Snapshot      { return collector.Snapshot{} }
func (fakeCollector) EngineStatus() model.EngineStatus  { return model.EngineStatus{} }
func (fakeCollector) RequestList() []model.RequestInfo  { return nil }
func (fakeCollector) SystemStatus() *model.SystemStatus { return nil }
func (fakeCollector) LiveState() model.LiveState        { return model.LiveState{} }
func (fakeCollector) Today() model.TodayStats           { return model.TodayStats{} }
func (fakeCollector) ThroughputWindow(time.Duration) []model.ThroughputPoint {
	return nil
}
func (fakeCollector) SystemHistory(string, time.Duration, int) []model.HistPoint {
	return nil
}

func snapshotProviderFor(hub *collector.CollectorHub) func() any {
	return func() any {
		snap := hub.Snapshot()
		return snap
	}
}

// ---------------------------------------------------------------------------
// 杂项
// ---------------------------------------------------------------------------

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// cdMustBeRepo 从工作目录向上找 go.mod 推断仓库根（go run 时 cwd=仓库根）。
func cdMustBeRepo() string {
	cwd, err := os.Getwd()
	if err != nil {
		return "."
	}
	dir := cwd
	for i := 0; i < 6; i++ {
		if fileExists(filepath.Join(dir, "go.mod")) {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return cwd
}
