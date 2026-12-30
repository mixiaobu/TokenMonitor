// v102-dom-server 是 DOM 更新时间基准专用服务（Agent F，契约 §11）：
// 与 internal/app 生产接线一致的无头服务，但采集器换为受控假引擎——
// 按固定周期提交通道A统计并发布 usage_updated（与 internal/app 的
// v101/v102 测试夹具同路径），供 Playwright 测量「SSE 帧到达 → DOM
// 变更」的前端渲染延迟。
//
// 用法：go run ./tests/v102-dom-server -addr 127.0.0.1:9310 -data-dir <临时目录> -interval-ms 1000
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"tokenmonitor/internal/api"
	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/config"
	"tokenmonitor/internal/model"
	"tokenmonitor/internal/server"
	"tokenmonitor/internal/storage"
	"tokenmonitor/internal/usageevent"
)

// domFakeCollector 受控假引擎：每个 Tick 提交一次通道A增量并发布
// usage_updated（发布路径与生产 Basalt 采集器一致）。
type domFakeCollector struct {
	db         *storage.DB
	instanceID string
	notifier   *usageevent.Notifier

	mu         sync.Mutex
	totals     storage.ChannelATotals
	perTick    storage.ChannelATotals
	startedAt  time.Time
	seededSnap collector.Snapshot
}

func (c *domFakeCollector) Name() string                       { return "dom-fake" }
func (c *domFakeCollector) Start(_ context.Context)            { c.startedAt = time.Now() }
func (c *domFakeCollector) Stop()                              {}
func (c *domFakeCollector) SetIntervals(_ collector.Intervals) {}

func (c *domFakeCollector) Tick(now time.Time) []collector.Event {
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
	var today *model.TodayStats
	if row, err := c.db.DailyRow(now.Format("2006-01-02")); err == nil {
		today = &model.TodayStats{
			TotalTokens: row.TotalTokens, InputTokens: row.InputTokens,
			OutputTokens: row.OutputTokens, CachedTokens: row.CachedTokens,
			RequestCount: row.Requests,
		}
	}
	c.notifier.Emit(usageevent.UsageUpdatedFields{
		AffectedDates: res.Days, Today: today, ChangedBuckets: res.ChangedBuckets,
		Completeness: "complete",
	})
	return nil
}

func (c *domFakeCollector) Snapshot() collector.Snapshot      { return c.seededSnap }
func (c *domFakeCollector) EngineStatus() model.EngineStatus  { return model.EngineStatus{} }
func (c *domFakeCollector) RequestList() []model.RequestInfo  { return nil }
func (c *domFakeCollector) SystemStatus() *model.SystemStatus { return &model.SystemStatus{} }
func (c *domFakeCollector) LiveState() model.LiveState        { return model.LiveState{} }
func (c *domFakeCollector) Today() model.TodayStats           { return model.TodayStats{} }
func (c *domFakeCollector) ThroughputWindow(_ time.Duration) []model.ThroughputPoint {
	return nil
}
func (c *domFakeCollector) SystemHistory(_ string, _ time.Duration, _ int) []model.HistPoint {
	return nil
}

func main() {
	addr := flag.String("addr", "127.0.0.1:9310", "监听地址")
	dataDir := flag.String("data-dir", filepath.Join(os.TempDir(), "tokenmonitor-v102-dom"), "数据目录（隔离）")
	intervalMS := flag.Int("interval-ms", 1000, "采集周期（毫秒）")
	seedDays := flag.Int("seed-days", 7, "种子历史天数")
	staticDir := flag.String("static-dir", "frontend/dist", "前端静态资源目录（HTTP 对比基准切换 v1.0.1/当前 dist）")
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

	// 种子历史：最近 N 天每日行（页面有数据可渲染）。
	today := time.Now()
	for d := *seedDays; d >= 1; d-- {
		day := today.AddDate(0, 0, -d).Format("2006-01-02")
		_ = db.UpsertDailyUsage(storage.DailyUsageRow{
			Date: day, InputTokens: 5000, OutputTokens: 2500,
			TotalTokens: 7500, Requests: 5, Completeness: "complete",
		})
	}

	notifier := usageevent.NewNotifier()
	col := &domFakeCollector{
		db: db, instanceID: "inst-dom-server", notifier: notifier,
		perTick: storage.ChannelATotals{Requests: 1, Prompt: 100, Written: 50, Cached: 20, PromptMS: 80, DecodeMS: 400},
	}
	hub := collector.NewCollectorHub(col)
	sse := server.NewSSEHub(
		func() (int, int) { return *intervalMS, *intervalMS },
		func() bool { return false },
		func() any { return hub.Snapshot() },
	)
	notifier.SetListener(sse)
	hub.AddListener(sse)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hub.Start(ctx, func() (int, int) { return *intervalMS, *intervalMS })

	srv, err := server.New(server.Options{
		Addr:     *addr,
		StaticFS: os.DirFS(*staticDir),
		API: api.Deps{
			Cfg: store, DB: db, RealDB: db, Hub: hub, SSE: sse,
			UsageNotifier: notifier,
			ProbeURL:      "http://" + *addr + "/api/v1/health",
		},
		SSE: sse,
	})
	if err != nil {
		log.Fatalf("创建 HTTP 服务失败: %v", err)
	}
	// 基准控制端点（非业务 API）：清理事件 + 高频 burst，供 HTTP 前后对比
	// 脚本注入受控会话阶段。
	mux := http.NewServeMux()
	mux.HandleFunc("POST /_bench/cleanup", func(w http.ResponseWriter, r *http.Request) {
		res, err := db.CleanupUsage("all", "all", time.Now(), storage.CleanupOptions{})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		rev := notifier.NotifyUsageUpdated(api.UsageUpdateFields{
			AffectedDates: res.AffectedDates, // all 为空 = 全量失效
			Completeness:  "complete",
		})
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"ok":true,"revision":%d}`, rev)
	})
	mux.HandleFunc("POST /_bench/burst", func(w http.ResponseWriter, r *http.Request) {
		n := 10
		if s := r.URL.Query().Get("n"); s != "" {
			fmt.Sscanf(s, "%d", &n)
		}
		for i := 0; i < n; i++ {
			col.Tick(time.Now())
		}
		fmt.Fprintf(w, `{"ok":true,"ticks":%d}`, n)
	})
	fmt.Printf("READY %s\n", *addr)
	log.Printf("v102-dom-server 监听 http://%s（周期 %dms，数据目录 %s）", *addr, *intervalMS, *dataDir)
	// server.New 已注册业务路由 + SSE；包装一层注入 _bench 端点。
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/_bench/cleanup" || r.URL.Path == "/_bench/burst" {
			mux.ServeHTTP(w, r)
			return
		}
		srv.Handler().ServeHTTP(w, r)
	})
	if err := http.ListenAndServe(*addr, wrapped); err != nil && err != http.ErrServerClosed {
		log.Fatalf("HTTP 服务失败: %v", err)
	}
}
