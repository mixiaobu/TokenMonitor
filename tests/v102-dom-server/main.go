// v102-dom-server 是 DOM 更新时间基准与组件级 E2E 专用服务（Agent D，契约 §9/§11）：
// 与 internal/app 生产接线一致的无头服务，但采集器换为受控假引擎——
// 按固定周期提交通道A统计并发布 usage_updated（与 internal/app 的
// v101/v102 测试夹具同路径），供 Playwright 测量「SSE 帧到达 → DOM
// 变更」的前端渲染延迟，并驱动 v1.0.2 的 11 例组件测试。
//
// 控制端点（/_bench，非业务 API）分三类：
//   - 数据注入：cleanup（清理事件）、burst（连发提交）、seed-requests /
//     complete-requests（通道B明细）、upsert-daily（改写每日行）；
//   - 时钟与计数：now（服务器 unix ms，跨时钟对齐）、querycount（SQLite
//     语句计数，C 的钩子）、commits（revision → DB 提交完成时刻 t2）、
//     framewrites（SSE 帧写出时刻 t3 + revision）；
//   - 采集控制：pause / resume / state。
//
// 用法：go run ./tests/v102-dom-server -addr 127.0.0.1:9310 -data-dir <临时目录> -interval-ms 1000
package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"tokenmonitor/internal/api"
	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/collector/basalt"
	"tokenmonitor/internal/config"
	"tokenmonitor/internal/model"
	"tokenmonitor/internal/server"
	"tokenmonitor/internal/storage"
	"tokenmonitor/internal/usageevent"
)

// domFakeCollector 受控假引擎：每个 Tick 提交一次通道A增量并发布
// usage_updated（发布路径与生产 Basalt 采集器一致）。paused 期间
// Tick 空转（doTick 不受影响——burst 等显式动作照常提交）。
type domFakeCollector struct {
	db         *storage.DB
	instanceID string
	notifier   *usageevent.Notifier

	mu      sync.Mutex
	totals  storage.ChannelATotals
	perTick storage.ChannelATotals
	// commits 记录 revision → t2（DB 提交完成时刻，unix ms）。
	commits map[int64]int64
	paused  atomic.Bool
}

func (c *domFakeCollector) Name() string                       { return "dom-fake" }
func (c *domFakeCollector) Start(_ context.Context)            {}
func (c *domFakeCollector) Stop()                              {}
func (c *domFakeCollector) SetIntervals(_ collector.Intervals) {}

func (c *domFakeCollector) Tick(now time.Time) []collector.Event {
	if c.paused.Load() {
		return nil
	}
	return c.doTick(now)
}

// doTick 提交一次通道A增量并发布事件（忽略 paused——显式动作专用）。
func (c *domFakeCollector) doTick(now time.Time) []collector.Event {
	c.mu.Lock()
	c.totals.Requests += c.perTick.Requests
	c.totals.Prompt += c.perTick.Prompt
	c.totals.Cached += c.perTick.Cached
	c.totals.Written += c.perTick.Written
	c.totals.PromptMS += c.perTick.PromptMS
	c.totals.DecodeMS += c.perTick.DecodeMS
	totals := c.totals
	c.mu.Unlock()

	res, err := c.db.ApplyChannelADelta(storage.ChannelASample{
		InstanceID: c.instanceID, At: now.UnixMilli(), Totals: totals,
	})
	if err != nil {
		log.Printf("dom-fake 提交失败: %v", err)
		return nil
	}
	t2 := time.Now().UnixMilli() // DB 提交完成观测点
	var today *model.TodayStats
	if row, err := c.db.DailyRow(now.Format("2006-01-02")); err == nil {
		today = &model.TodayStats{
			TotalTokens: row.TotalTokens, InputTokens: row.InputTokens,
			OutputTokens: row.OutputTokens, CachedTokens: row.CachedTokens,
			RequestCount: row.Requests,
		}
	}
	// 通道A增量提交改动了聚合表 → aggregates_changed=true（契约 §2）。
	rev := c.notifier.Emit(usageevent.UsageUpdatedFields{
		AffectedDates: res.Days, Today: today, ChangedBuckets: res.ChangedBuckets,
		AggregatesChanged: true, Completeness: "complete",
	})
	if rev > 0 {
		c.mu.Lock()
		if c.commits == nil {
			c.commits = map[int64]int64{}
		}
		c.commits[rev] = t2
		c.mu.Unlock()
	}
	return nil
}

func (c *domFakeCollector) Snapshot() collector.Snapshot {
	// GPUs 给空数组而非 nil：Go nil slice 序列化为 null，前端 SystemView 直接
	// 读 system.gpus.length（demo/mock 路径同样可能发 null——已报 lead 加空值守卫）。
	emptyGPUs := &model.SystemStatus{GPUs: []model.GPUStatus{}}
	return collector.Snapshot{System: emptyGPUs}
}
func (c *domFakeCollector) EngineStatus() model.EngineStatus { return model.EngineStatus{} }
func (c *domFakeCollector) RequestList() []model.RequestInfo { return nil }
func (c *domFakeCollector) SystemStatus() *model.SystemStatus {
	return &model.SystemStatus{GPUs: []model.GPUStatus{}}
}
func (c *domFakeCollector) LiveState() model.LiveState { return model.LiveState{} }
func (c *domFakeCollector) Today() model.TodayStats    { return model.TodayStats{} }
func (c *domFakeCollector) ThroughputWindow(_ time.Duration) []model.ThroughputPoint {
	return nil
}
func (c *domFakeCollector) SystemHistory(_ string, _ time.Duration, _ int) []model.HistPoint {
	return nil
}

// commitStamps 返回 revision → t2(unix ms) 的副本。
func (c *domFakeCollector) commitStamps() map[int64]int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[int64]int64, len(c.commits))
	for k, v := range c.commits {
		out[k] = v
	}
	return out
}

// snapshotProvider 构造 SSE hub 的快照提供者。live 模式镜像 app.go 生产接线：
// Today/System 用实时读取覆盖（hub 缓存只在 tick 事件时刷新，离线/无事件时
// 缓存可能停在零值）。dom 模式保持原行为（hub 缓存原样）。
func snapshotProvider(hub *collector.CollectorHub, liveMode bool) func() any {
	if !liveMode {
		return func() any { return hub.Snapshot() }
	}
	return func() any {
		snap := hub.Snapshot()
		snap.Today = hub.Today()
		snap.System = hub.SystemStatus()
		return snap
	}
}

// ---------------------------------------------------------------------------
// 基准服务器：数据注入 + 帧写出记录 + 计数端点
// ---------------------------------------------------------------------------

// frameWriteRec 是一次 SSE 帧写出观测（t3）。
type frameWriteRec struct {
	Name string `json:"name"`
	Rev  int64  `json:"rev,omitempty"`
	T3   int64  `json:"t3"` // unix ms
}

type benchServer struct {
	db       *storage.DB
	notifier *usageevent.Notifier
	col      *domFakeCollector
	instance string
	// live 非 nil = v1.0.3 实时链路模式（/_bench/live/* 控制假引擎；
	// burst/complete-requests 改由假引擎的完成请求驱动通道A/B）。
	live *liveEngine

	mu          sync.Mutex
	frameWrites []frameWriteRec
	// sseConns 当前存活的 SSE 连接写出器（/_bench/drop-sse 逐个断开）。
	sseConns map[*frameWriteRecorder]struct{}
}

func (b *benchServer) registerSSEConn(r *frameWriteRecorder) {
	b.mu.Lock()
	if b.sseConns == nil {
		b.sseConns = map[*frameWriteRecorder]struct{}{}
	}
	b.sseConns[r] = struct{}{}
	b.mu.Unlock()
}

func (b *benchServer) unregisterSSEConn(r *frameWriteRecorder) {
	b.mu.Lock()
	delete(b.sseConns, r)
	b.mu.Unlock()
}

// dropSSEConns 断开全部存活 SSE 连接：每个连接的下次 Write 返回错误 →
// SSE hub 的连接循环退出 → 客户端 EventSource 收到 EOF → onerror → 退避重连。
// 比浏览器离线模拟更确定（无需等 TCP 重传超时）。返回断开数。
func (b *benchServer) dropSSEConns() int {
	b.mu.Lock()
	conns := make([]*frameWriteRecorder, 0, len(b.sseConns))
	for r := range b.sseConns {
		conns = append(conns, r)
	}
	b.mu.Unlock()
	for _, r := range conns {
		r.dropped.Store(true)
	}
	return len(conns)
}

func (b *benchServer) recordFrameWrite(name string, rev int64) {
	b.mu.Lock()
	b.frameWrites = append(b.frameWrites, frameWriteRec{Name: name, Rev: rev, T3: time.Now().UnixMilli()})
	b.mu.Unlock()
}

func (b *benchServer) frameWritesSnapshot() []frameWriteRec {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]frameWriteRec, len(b.frameWrites))
	copy(out, b.frameWrites)
	return out
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// seedRequests 注入 n 条已完成请求明细（通道B口径）。
// spreadDays>0：在最近 spreadDays 天内轮转分布（每天多条）；=0：全部落在今天。
func (b *benchServer) seedRequests(n, spreadDays int, prefix string) int {
	now := time.Now()
	rows := make([]storage.RequestLogRow, 0, n)
	for i := 0; i < n; i++ {
		var started time.Time
		if spreadDays > 0 {
			dayOff := i % spreadDays
			day := now.AddDate(0, 0, -dayOff)
			started = time.Date(day.Year(), day.Month(), day.Day(), 8+i%12, (i*7)%60, 0, 0, time.Local)
		} else {
			// 全部今天：按序号错开分钟，started_at 降序即「新完成在前」。
			started = now.Add(-time.Duration(n-i) * time.Minute)
		}
		endedMS := started.Add(3 * time.Second).UnixMilli()
		rows = append(rows, storage.RequestLogRow{
			ID:               fmt.Sprintf("req-%s-%04d", prefix, i),
			EngineInstanceID: b.instance,
			Model:            "test-model",
			StartedAt:        started.UnixMilli(),
			EndedAt:          &endedMS,
			Status:           "completed",
			InputTokens:      100,
			OutputTokens:     50,
			TotalTokens:      150,
			DurationMs:       3000,
		})
	}
	if _, err := b.db.UpsertRequestLog(rows); err != nil {
		log.Printf("seed-requests 失败: %v", err)
		return 0
	}
	return n
}

// completeRequests 模拟 n 条请求快速连续完成：每条 = 明细入库 + 一次
// usage_updated（request_history_changed=true、aggregates_changed=false，
// 与生产通道B仅明细提交语义一致），条间隔 15ms（落在服务端 250ms 合并窗内）。
func (b *benchServer) completeRequests(n int) int {
	for i := 0; i < n; i++ {
		now := time.Now()
		startedMS := now.UnixMilli() - int64(i)
		endedMS := startedMS + 2500
		row := storage.RequestLogRow{
			ID:               fmt.Sprintf("req-bench-%d-%04d", now.UnixNano(), i),
			EngineInstanceID: b.instance,
			Model:            "test-model",
			StartedAt:        startedMS,
			EndedAt:          &endedMS,
			Status:           "completed",
			InputTokens:      120,
			OutputTokens:     60,
			TotalTokens:      180,
			DurationMs:       2500,
		}
		if _, err := b.db.UpsertRequestLog([]storage.RequestLogRow{row}); err != nil {
			log.Printf("complete-requests 明细失败: %v", err)
			return i
		}
		t2 := time.Now().UnixMilli()
		var today *model.TodayStats
		if r, err := b.db.DailyRow(now.Format("2006-01-02")); err == nil {
			today = &model.TodayStats{
				TotalTokens: r.TotalTokens, InputTokens: r.InputTokens,
				OutputTokens: r.OutputTokens, CachedTokens: r.CachedTokens,
				RequestCount: r.Requests,
			}
		}
		rev := b.notifier.Emit(usageevent.UsageUpdatedFields{
			AffectedDates:         []string{now.Format("2006-01-02")},
			Today:                 today,
			RequestHistoryChanged: true,
			AggregatesChanged:     false, // 仅明细提交不改聚合表
			Completeness:          "complete",
		})
		if rev > 0 {
			b.col.mu.Lock()
			if b.col.commits == nil {
				b.col.commits = map[int64]int64{}
			}
			b.col.commits[rev] = t2
			b.col.mu.Unlock()
		}
		time.Sleep(15 * time.Millisecond)
	}
	return n
}

// frameWriteRecorder 包装 SSE 连接的 ResponseWriter，记录每次帧写出（t3）；
// usage_updated 帧同时解析 revision 用于事件 ID 关联。dropped 置位后 Write
// 返回错误（/_bench/drop-sse 断连机制）。
type frameWriteRecorder struct {
	http.ResponseWriter
	bench   *benchServer
	dropped atomic.Bool
}

var errBenchDropped = errors.New("bench: SSE 连接已断开")

func (r *frameWriteRecorder) Write(p []byte) (int, error) {
	if r.dropped.Load() {
		return 0, errBenchDropped
	}
	name := ""
	if rest, ok := bytes.CutPrefix(p, []byte("event: ")); ok {
		if nl := bytes.IndexByte(rest, '\n'); nl >= 0 {
			name = string(rest[:nl])
		}
	}
	var rev int64
	if name == "usage_updated" {
		// Go json.Marshal 无空格："revision":N。注意 "from_revision": 不含
		// 带引号的 "revision": 子串（前字符是下划线），不会误匹配。
		if i := bytes.Index(p, []byte(`"revision":`)); i >= 0 {
			j := i + len(`"revision":`)
			k := j
			for k < len(p) && (p[k] == ' ' || (p[k] >= '0' && p[k] <= '9')) {
				k++
			}
			rev, _ = strconv.ParseInt(string(p[j:k]), 10, 64)
		}
	}
	r.bench.recordFrameWrite(name, rev)
	return r.ResponseWriter.Write(p)
}

func (r *frameWriteRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func main() {
	addr := flag.String("addr", "127.0.0.1:9310", "监听地址")
	dataDir := flag.String("data-dir", filepath.Join(os.TempDir(), "tokenmonitor-v102-dom"), "数据目录（隔离）")
	intervalMS := flag.Int("interval-ms", 1000, "采集周期（毫秒）")
	seedDays := flag.Int("seed-days", 7, "种子历史天数")
	seedRequestsFlag := flag.Int("seed-requests", 0, "种子请求明细条数")
	seedSpread := flag.Int("seed-requests-spread", 0, "种子明细分布天数（0=全部今天）")
	pauseStart := flag.Bool("pause", false, "启动即暂停采集（受控场景用，显式 resume 恢复）")
	staticDir := flag.String("static-dir", "frontend/dist", "前端静态资源目录（HTTP 对比基准切换 v1.0.1/当前 dist）")
	liveEngineMode := flag.Bool("live-engine", false,
		"v1.0.3 实时链路模式：真实 Basalt 采集器轮询可控假引擎（额外端口 = 主端口+1），场景经 /_bench/live/* 驱动")
	engineURLOverride := flag.String("engine-url", "",
		"live-engine 模式下轮询该引擎地址（真实流量对账用）；置位则不启动本地假引擎")
	flag.Parse()

	if err := os.MkdirAll(*dataDir, 0o755); err != nil {
		log.Fatalf("创建数据目录失败: %v", err)
	}
	store := config.NewStore(*dataDir)
	if _, err := store.Load(); err != nil {
		log.Fatalf("加载配置失败: %v", err)
	}
	db, err := storage.Open(filepath.Join(*dataDir, "monitor.db"))
	if err != nil {
		log.Fatalf("打开数据库失败: %v", err)
	}
	defer db.Close()

	// 种子历史：最近 N 天每日行（含今天，页面有数据可渲染；暂停采集时
	// 通道A不会写今日行，缺今日行会让分页断言错位一天）。
	// v1.0.5 R2（Agent E）：历史日（d>=1）同步种 usage_hourly 桶——
	// TrendBucketsUnified 的小时桶以存储行为权威（case ① 不受 coverageStart
	// 限制），无小时行的历史日在 hour 粒度被整体省略（「未观测桶」），用量页
	// 昨日趋势会与 summary/daily 同屏矛盾（summary 有值、趋势「暂无数据」）。
	// 今天不种：留给实时通道A按真实请求写，避免叠加污染今日断言。
	// 种值按余数前置分配，保证 24 小时和 == 每日行（同屏一致）。
	today := time.Now()
	seedConn, seedErr := sql.Open("sqlite", filepath.Join(*dataDir, "monitor.db"))
	if seedErr == nil {
		seedConn.SetMaxOpenConns(1)
		seedConn.SetMaxIdleConns(1)
		if _, pErr := seedConn.Exec(`PRAGMA busy_timeout=5000`); pErr != nil {
			seedErr = pErr
		}
	}
	if seedErr != nil {
		log.Printf("种子小时桶连接失败（历史日趋势将为空）: %v", seedErr)
	}
	const seedInTotal, seedOutTotal, seedReqTotal = 5000, 2500, 5
	seedInBase, seedInRem := seedInTotal/24, seedInTotal%24
	seedOutBase, seedOutRem := seedOutTotal/24, seedOutTotal%24
	for d := *seedDays; d >= 0; d-- {
		day := today.AddDate(0, 0, -d).Format("2006-01-02")
		_ = db.UpsertDailyUsage(storage.DailyUsageRow{
			Date: day, InputTokens: seedInTotal, OutputTokens: seedOutTotal,
			TotalTokens: seedInTotal + seedOutTotal, Requests: seedReqTotal, Completeness: "complete",
		})
		if d == 0 || seedConn == nil {
			continue
		}
		for h := 0; h < 24; h++ {
			in := seedInBase
			if h < seedInRem {
				in++
			}
			out := seedOutBase
			if h < seedOutRem {
				out++
			}
			req := 0
			if h >= 8 && h < 8+seedReqTotal {
				req = 1
			}
			_, err := seedConn.Exec(`INSERT OR REPLACE INTO usage_hourly
				(day, hour, input_tokens, output_tokens, cached_tokens, total_tokens,
				 requests, decode_ms, completeness, prefill_tokens)
				VALUES (?, ?, ?, ?, 0, ?, ?, 60000, 'complete', NULL)`,
				day, h, in, out, in+out, req)
			if err != nil {
				log.Printf("种子小时桶失败 %s %02d: %v", day, h, err)
				break
			}
		}
	}
	if seedConn != nil {
		_ = seedConn.Close()
	}

	instanceID := "inst-dom-server"
	notifier := usageevent.NewNotifier()
	bench := &benchServer{db: db, notifier: notifier, instance: instanceID}
	var hub *collector.CollectorHub
	var hubCol collector.Collector
	if *liveEngineMode {
		// v1.0.3 实时链路：真实 Basalt 采集器。引擎来源二选一：
		// -engine-url 指定真实引擎（只读对账，不启动假引擎）；否则本地假引擎。
		engineBase := *engineURLOverride
		if engineBase == "" {
			live := newLiveEngine()
			bench.live = live
			_, appPort, err := net.SplitHostPort(*addr)
			if err != nil {
				log.Fatalf("解析监听地址失败: %v", err)
			}
			portNum, _ := strconv.Atoi(appPort)
			engineAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(portNum+1))
			engineLis, err := net.Listen("tcp", engineAddr)
			if err != nil {
				log.Fatalf("假引擎监听失败: %v", err)
			}
			engineSrv := &http.Server{Handler: live, ReadHeaderTimeout: 5 * time.Second}
			go func() {
				if err := engineSrv.Serve(engineLis); err != nil && err != http.ErrServerClosed {
					log.Printf("假引擎服务异常退出: %v", err)
				}
			}()
			defer engineSrv.Close() //nolint:errcheck
			log.Printf("假引擎监听 http://%s（/metrics + /slots，场景经 /_bench/live/* 驱动）", engineAddr)
			engineBase = "http://" + engineAddr
		} else {
			log.Printf("对账模式：轮询真实引擎 %s（只读，不提交推理任务）", engineBase)
		}
		bc, err := basalt.NewBasaltCollector(db, basalt.Options{
			BaseURL:         engineBase,
			SlotsIntervalMS: *intervalMS,
		})
		if err != nil {
			log.Fatalf("创建 Basalt 采集器失败: %v", err)
		}
		if bs, ok := bc.(*basalt.BasaltCollector); ok {
			bs.SetUsageNotifier(notifier)
		}
		hubCol = bc
	} else {
		col := &domFakeCollector{
			db: db, instanceID: instanceID, notifier: notifier,
			perTick: storage.ChannelATotals{Requests: 1, Prompt: 100, Written: 50, Cached: 20, PromptMS: 80, DecodeMS: 400},
		}
		col.paused.Store(*pauseStart)
		bench.col = col
		if *seedRequestsFlag > 0 {
			if n := bench.seedRequests(*seedRequestsFlag, *seedSpread, "seed"); n > 0 {
				log.Printf("种子请求明细 %d 条（分布 %d 天）", n, *seedSpread)
			}
		}
		hubCol = col
	}
	hub = collector.NewCollectorHub(hubCol)
	sse := server.NewSSEHub(
		func() (int, int) { return *intervalMS, *intervalMS },
		func() bool { return false },
		snapshotProvider(hub, *liveEngineMode),
	)
	notifier.SetListener(sse)
	hub.AddListener(sse)
	// hello 帧的 usage_revision 基线接线（镜像 app.go 生产接线）。
	sse.SetUsageRevisionProvider(notifier.CurrentRevision)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hub.Start(ctx, func() (int, int) { return *intervalMS, *intervalMS })

	srv, err := server.New(server.Options{
		Addr:     *addr,
		StaticFS: os.DirFS(*staticDir),
		API: api.Deps{
			Cfg: store, DB: db, RealDB: db, Hub: hub, SSE: sse,
			UsageNotifier: notifier,
		},
		SSE: sse,
	})
	if err != nil {
		log.Fatalf("创建 HTTP 服务失败: %v", err)
	}

	// 控制端点路由表。
	mux := http.NewServeMux()
	mux.HandleFunc("POST /_bench/cleanup", func(w http.ResponseWriter, r *http.Request) {
		typ := r.URL.Query().Get("type")
		scope := r.URL.Query().Get("scope")
		if typ == "" {
			typ, scope = "all", "all" // 兼容旧脚本：缺省 = all/all
		}
		res, err := db.CleanupUsage(typ, scope, time.Now(), storage.CleanupOptions{})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		// 清理事件负载与 api.handlers_cleanup 同构（经 UsageNotifier 适配）。
		aggregates := typ != storage.CleanupTypeRequests
		affected := res.AffectedDates
		if affected == nil {
			affected = []string{}
		}
		if typ == storage.CleanupTypeAll {
			affected = []string{} // 全量失效
		}
		rev := notifier.NotifyUsageUpdated(api.UsageUpdateFields{
			AffectedDates:         affected,
			ChangedBuckets:        []api.UsageBucketKey{},
			RequestHistoryChanged: true,
			AggregatesChanged:     aggregates,
			Cleanup:               true, // 清理事务标记（v1.0.2 §2 追加裁定）
			Completeness:          "complete",
		})
		writeJSON(w, map[string]any{"ok": true, "revision": rev, "affected": affected})
	})
	mux.HandleFunc("POST /_bench/burst", func(w http.ResponseWriter, r *http.Request) {
		n := 10
		if s := r.URL.Query().Get("n"); s != "" {
			fmt.Sscanf(s, "%d", &n)
		}
		if bench.live != nil {
			// live 模式：合成 n 条完成请求（假引擎 totals+环步进，
			// Basalt 下一次轮询提交通道A/B 并发布 usage_updated）。
			bench.live.burstCompleted(n)
			writeJSON(w, map[string]any{"ok": true, "ticks": n, "mode": "live"})
			return
		}
		for i := 0; i < n; i++ {
			bench.col.doTick(time.Now()) // burst 无视 paused
		}
		writeJSON(w, map[string]any{"ok": true, "ticks": n})
	})
	mux.HandleFunc("GET /_bench/now", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"now_ms": time.Now().UnixMilli()})
	})
	mux.HandleFunc("GET /_bench/state", func(w http.ResponseWriter, r *http.Request) {
		out := map[string]any{
			"revision":    notifier.CurrentRevision(),
			"query_count": db.QueryCount(),
		}
		if bench.live != nil {
			out["paused"] = false // live 模式无采集暂停语义
		} else if bench.col != nil {
			out["paused"] = bench.col.paused.Load()
		}
		writeJSON(w, out)
	})
	mux.HandleFunc("POST /_bench/pause", func(w http.ResponseWriter, r *http.Request) {
		if bench.col != nil {
			bench.col.paused.Store(true)
		}
		writeJSON(w, map[string]any{"ok": true, "paused": true})
	})
	mux.HandleFunc("POST /_bench/resume", func(w http.ResponseWriter, r *http.Request) {
		if bench.col != nil {
			bench.col.paused.Store(false)
		}
		writeJSON(w, map[string]any{"ok": true, "paused": false})
	})
	mux.HandleFunc("GET /_bench/querycount", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"count": db.QueryCount()})
	})
	mux.HandleFunc("POST /_bench/querycount/reset", func(w http.ResponseWriter, r *http.Request) {
		db.ResetQueryCount()
		writeJSON(w, map[string]any{"ok": true})
	})
	mux.HandleFunc("GET /_bench/commits", func(w http.ResponseWriter, r *http.Request) {
		var stamps map[int64]int64
		if bench.col != nil {
			stamps = bench.col.commitStamps()
		} else {
			stamps = map[int64]int64{}
		}
		out := make(map[string]int64, len(stamps))
		for rev, ms := range stamps {
			out[strconv.FormatInt(rev, 10)] = ms
		}
		writeJSON(w, map[string]any{"stamps": out})
	})
	mux.HandleFunc("GET /_bench/framewrites", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"writes": bench.frameWritesSnapshot()})
	})
	mux.HandleFunc("POST /_bench/drop-sse", func(w http.ResponseWriter, r *http.Request) {
		n := bench.dropSSEConns()
		writeJSON(w, map[string]any{"ok": true, "dropped": n})
	})
	mux.HandleFunc("POST /_bench/seed-requests", func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		spread, _ := strconv.Atoi(r.URL.Query().Get("spread"))
		if n <= 0 {
			http.Error(w, "n 必须 > 0", http.StatusBadRequest)
			return
		}
		done := bench.seedRequests(n, spread, fmt.Sprintf("rt%d", time.Now().UnixNano()%100000))
		writeJSON(w, map[string]any{"ok": true, "seeded": done})
	})
	mux.HandleFunc("POST /_bench/complete-requests", func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		if n <= 0 {
			http.Error(w, "n 必须 > 0", http.StatusBadRequest)
			return
		}
		if bench.live != nil {
			// live 模式：明细与聚合都由假引擎完成请求驱动（通道B 回退 requests[]）。
			bench.live.burstCompleted(n)
			writeJSON(w, map[string]any{"ok": true, "completed": n, "mode": "live"})
			return
		}
		done := bench.completeRequests(n)
		writeJSON(w, map[string]any{"ok": true, "completed": done})
	})
	// ---- v1.0.3 实时链路控制（仅 -live-engine 模式） ----
	mux.HandleFunc("GET /_bench/live/state", func(w http.ResponseWriter, r *http.Request) {
		if bench.live == nil {
			http.Error(w, "非 live-engine 模式", http.StatusBadRequest)
			return
		}
		writeJSON(w, bench.live.liveStateSnapshot())
	})
	mux.HandleFunc("POST /_bench/live/scenario", func(w http.ResponseWriter, r *http.Request) {
		if bench.live == nil {
			http.Error(w, "非 live-engine 模式", http.StatusBadRequest)
			return
		}
		step := r.URL.Query().Get("step")
		if err := bench.live.scenarioStep(step); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, map[string]any{"ok": true, "step": step, "state": bench.live.liveStateSnapshot()})
	})
	mux.HandleFunc("POST /_bench/live/set", func(w http.ResponseWriter, r *http.Request) {
		if bench.live == nil {
			http.Error(w, "非 live-engine 模式", http.StatusBadRequest)
			return
		}
		var patch map[string]any
		if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
			http.Error(w, "JSON 解析失败: "+err.Error(), http.StatusBadRequest)
			return
		}
		if err := bench.live.applySet(patch); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, map[string]any{"ok": true, "state": bench.live.liveStateSnapshot()})
	})
	mux.HandleFunc("POST /_bench/live/complete", func(w http.ResponseWriter, r *http.Request) {
		if bench.live == nil {
			http.Error(w, "非 live-engine 模式", http.StatusBadRequest)
			return
		}
		slot := -1
		if s := r.URL.Query().Get("slot"); s != "" {
			fmt.Sscanf(s, "%d", &slot)
		}
		bench.live.completeActive(slot)
		writeJSON(w, map[string]any{"ok": true, "state": bench.live.liveStateSnapshot()})
	})
	mux.HandleFunc("POST /_bench/upsert-daily", func(w http.ResponseWriter, r *http.Request) {
		date := r.URL.Query().Get("date")
		total, _ := strconv.ParseInt(r.URL.Query().Get("total"), 10, 64)
		if date == "" || total <= 0 {
			http.Error(w, "date/total 必需", http.StatusBadRequest)
			return
		}
		err := db.UpsertDailyUsage(storage.DailyUsageRow{
			Date: date, InputTokens: total * 2 / 3, OutputTokens: total / 3,
			TotalTokens: total, Requests: 5, Completeness: "complete",
		})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, map[string]any{"ok": true, "date": date, "total": total})
	})

	fmt.Printf("READY %s\n", *addr)
	log.Printf("v102-dom-server 监听 http://%s（周期 %dms，数据目录 %s，暂停启动=%v）",
		*addr, *intervalMS, *dataDir, *pauseStart)
	// server.New 已注册业务路由 + SSE；包装一层注入 _bench 端点与帧写出记录。
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/events" {
			rec := &frameWriteRecorder{ResponseWriter: w, bench: bench}
			bench.registerSSEConn(rec)
			defer bench.unregisterSSEConn(rec)
			srv.Handler().ServeHTTP(rec, r)
			return
		}
		if len(r.URL.Path) >= 7 && r.URL.Path[:7] == "/_bench" {
			mux.ServeHTTP(w, r)
			return
		}
		srv.Handler().ServeHTTP(w, r)
	})
	if err := http.ListenAndServe(*addr, wrapped); err != nil && err != http.ErrServerClosed {
		log.Fatalf("HTTP 服务失败: %v", err)
	}
}
