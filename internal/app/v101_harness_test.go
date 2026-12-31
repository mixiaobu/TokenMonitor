package app

// v1.0.1 独立验证层的共享夹具：隔离栈组装、假采集器、SSE 客户端记录器、
// 帧写出时间记录器与分位数统计。只依赖契约（docs/V1.0.1-CONTRACT.md）
// 与稳定的内部 API（storage/collector/server/usageevent），不依赖其他
// 代理尚未定稿的中间产物。

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"tokenmonitor/internal/api"
	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/config"
	"tokenmonitor/internal/model"
	"tokenmonitor/internal/server"
	"tokenmonitor/internal/storage"
	"tokenmonitor/internal/usageevent"
)

// ---------------------------------------------------------------------------
// 假采集器：每个 Tick 提交一次真实的通道A统计事务并发布 usage_updated
// ---------------------------------------------------------------------------

// commitStamp 记录一次提交的两个观测点：t1=采集完成（提交后、事件发布前），
// t2=DB 提交完成（ApplyChannelADelta 返回时刻）。
type commitStamp struct {
	t1 time.Time
	t2 time.Time
}

// fakeStatsCollector 实现 collector.Collector：用真实的 storage 提交模拟
// 统计落库，经 usageevent.Notifier 发布 usage_updated（与生产 Basalt
// 采集器的发布路径一致），并可附带发布 system 事件模拟硬件采集。
type fakeStatsCollector struct {
	db         *storage.DB
	instanceID string
	notifier   *usageevent.Notifier

	mu     sync.Mutex
	online bool
	// autoIncrement 为 true 时每个 Tick 自动累加 perTick（延迟测试用）；
	// false 时 Totals 由测试手动控制（清理场景用）。
	autoIncrement bool
	perTick       storage.ChannelATotals
	totals        storage.ChannelATotals

	// emitSystem 为 true 时每个 Tick 附带发布一个 system 事件（硬件延迟用）。
	emitSystem bool

	cumulative          *model.EngineCumulativeInfo
	requests            []model.RequestInfo
	requestSeqWatermark int64

	commits map[int64]commitStamp // revision → 提交时间点
	rev     int64
	err     error
}

func newFakeStatsCollector(db *storage.DB, instanceID string, n *usageevent.Notifier) *fakeStatsCollector {
	return &fakeStatsCollector{
		db:         db,
		instanceID: instanceID,
		notifier:   n,
		online:     true,
		commits:    map[int64]commitStamp{},
	}
}

func (c *fakeStatsCollector) Name() string                       { return "fake-stats" }
func (c *fakeStatsCollector) Start(_ context.Context)            {}
func (c *fakeStatsCollector) Stop()                              {}
func (c *fakeStatsCollector) SetIntervals(_ collector.Intervals) {}

// Tick 提交一次通道A增量并发布事件。手动模式下测试直接调用它驱动提交。
func (c *fakeStatsCollector) Tick(now time.Time) []collector.Event {
	c.mu.Lock()
	if !c.online {
		c.mu.Unlock()
		return nil
	}
	if c.autoIncrement {
		c.totals.Requests += c.perTick.Requests
		c.totals.Prompt += c.perTick.Prompt
		c.totals.Cached += c.perTick.Cached
		c.totals.Written += c.perTick.Written
		c.totals.PromptMS += c.perTick.PromptMS
		c.totals.DecodeMS += c.perTick.DecodeMS
	}
	totals := c.totals
	emitSystem := c.emitSystem
	c.mu.Unlock()

	sample := storage.ChannelASample{
		InstanceID: c.instanceID,
		At:         now.UnixMilli(),
		Totals:     totals,
	}
	res, err := c.db.ApplyChannelADelta(sample)
	if err != nil {
		c.mu.Lock()
		c.err = err
		c.mu.Unlock()
		return nil
	}
	t2 := time.Now() // DB 提交完成观测点（事务已提交）
	t1 := time.Now() // 采集完成观测点（提交之后、事件发布之前）

	c.mu.Lock()
	c.rev++
	rev := c.rev
	c.commits[rev] = commitStamp{t1: t1, t2: t2}
	c.mu.Unlock()

	today := c.todayStats(now)
	var completeness string
	if today != nil {
		completeness = "complete"
	}
	c.notifier.Emit(usageevent.UsageUpdatedFields{
		AffectedDates:  res.Days,
		Today:          today,
		ChangedBuckets: res.ChangedBuckets,
		Completeness:   completeness,
	})

	var events []collector.Event
	if emitSystem {
		events = append(events, collector.Event{Type: "system", Data: model.SystemStatus{}})
	}
	return events
}

// todayStats 从 DB 读今日统计（事件内 today 字段与 REST 同源）。
func (c *fakeStatsCollector) todayStats(now time.Time) *model.TodayStats {
	date := now.Format("2006-01-02")
	row, err := c.db.DailyRow(date)
	if err != nil {
		return nil
	}
	return &model.TodayStats{
		TotalTokens:  row.TotalTokens,
		InputTokens:  row.InputTokens,
		OutputTokens: row.OutputTokens,
		CachedTokens: row.CachedTokens,
		RequestCount: row.Requests,
	}
}

func (c *fakeStatsCollector) SetTotals(t storage.ChannelATotals) {
	c.mu.Lock()
	c.totals = t
	c.mu.Unlock()
}

func (c *fakeStatsCollector) SetOnline(on bool) {
	c.mu.Lock()
	c.online = on
	c.mu.Unlock()
}

// SetCumulative 设置引擎累计信息（nil = 不可得，清理重基走离线路径）。
func (c *fakeStatsCollector) SetCumulative(info *model.EngineCumulativeInfo) {
	c.mu.Lock()
	c.cumulative = info
	c.mu.Unlock()
}

// SetRequestSeqWatermark 设置引擎已见的最大请求序号（清理去重水位）。
func (c *fakeStatsCollector) SetRequestSeqWatermark(seq int64) {
	c.mu.Lock()
	c.requestSeqWatermark = seq
	c.mu.Unlock()
}

// CleanupBaseline 实现 collector.CleanupBaselineProvider：清理重基时返回
// 引擎现状（在线且累计可得才 ok=true；六计数器 + 序号水位）。
func (c *fakeStatsCollector) CleanupBaseline() (string, storage.ChannelATotals, int64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cumulative == nil || !c.cumulative.Started {
		return "", storage.ChannelATotals{}, 0, false
	}
	return c.instanceID, storage.ChannelATotals{
		Requests: c.cumulative.TotalsRequests,
		Prompt:   c.cumulative.TotalsPrompt,
		Cached:   c.cumulative.TotalsCached,
		Written:  c.cumulative.TotalsWritten,
	}, c.requestSeqWatermark, true
}

// EngineCumulative 实现 collector.EngineCumulativeProvider：清理 handler
// 经 hub 回退读取引擎当前累计（四计数器）。
func (c *fakeStatsCollector) EngineCumulative() *model.EngineCumulativeInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cumulative
}

// SetRequests 设置引擎活动请求列表（GET /api/v1/engine/requests 数据源）。
func (c *fakeStatsCollector) SetRequests(items []model.RequestInfo) {
	c.mu.Lock()
	c.requests = items
	c.mu.Unlock()
}

// CommitStamp 返回指定 revision 的提交时间点。
func (c *fakeStatsCollector) CommitStamp(rev int64) (commitStamp, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, ok := c.commits[rev]
	return s, ok
}

// LastError 返回最近一次提交失败原因（帧停滞时用于报因，而非只报超时）。
func (c *fakeStatsCollector) LastError() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *fakeStatsCollector) Snapshot() collector.Snapshot {
	return collector.Snapshot{Today: model.TodayStats{}}
}
func (c *fakeStatsCollector) EngineStatus() model.EngineStatus { return model.EngineStatus{} }
func (c *fakeStatsCollector) RequestList() []model.RequestInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]model.RequestInfo(nil), c.requests...)
}
func (c *fakeStatsCollector) SystemStatus() *model.SystemStatus {
	return &model.SystemStatus{}
}
func (c *fakeStatsCollector) LiveState() model.LiveState { return model.LiveState{} }
func (c *fakeStatsCollector) Today() model.TodayStats    { return model.TodayStats{} }
func (c *fakeStatsCollector) ThroughputWindow(_ time.Duration) []model.ThroughputPoint {
	return nil
}
func (c *fakeStatsCollector) SystemHistory(_ string, _ time.Duration, _ int) []model.HistPoint {
	return nil
}

// ---------------------------------------------------------------------------
// 隔离栈：临时目录 + 真实 storage + 假采集器 + SSE hub + 真实 HTTP 服务
// ---------------------------------------------------------------------------

// v101Env 是手动组装的隔离栈（镜像 app.go 的生产接线，去掉 Wails 窗口/
// 硬件/保留期清理）：全部资源位于 t.TempDir()，绝不触碰用户 %APPDATA%。
type v101Env struct {
	t        *testing.T
	Dir      string
	Store    *config.Store
	DB       *storage.DB
	Col      *fakeStatsCollector
	Notifier *usageevent.Notifier
	Hub      *collector.CollectorHub
	SSE      *server.SSEHub
	BaseURL  string

	// writeTimesMu 保护 frameWrites：SSE 连接上每次帧写出的时刻与帧名
	// （t3 观测）。
	writeTimesMu sync.Mutex
	frameWrites  []frameWriteStamp

	httpSrv *http.Server
	cancel  context.CancelFunc
	closeMu sync.Mutex
	closed  bool
}

// v101EnvOptions 控制栈的采集行为。
type v101EnvOptions struct {
	InstanceID    string
	AutoIncrement bool
	PerTick       storage.ChannelATotals
	EmitSystem    bool
	// EngineIntervalMS 为 hub 采集循环周期；0 = 不启动循环（手动 Tick）。
	EngineIntervalMS int
}

// newV101Env 组装隔离栈并绑定 127.0.0.1 临时端口。
func newV101Env(t *testing.T, opts v101EnvOptions) *v101Env {
	t.Helper()
	dir := t.TempDir()
	store := config.NewStore(dir)
	if _, err := store.Load(); err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}
	db, err := storage.Open(filepath.Join(dir, "monitor.db"))
	if err != nil {
		t.Fatalf("打开数据库失败: %v", err)
	}
	instanceID := opts.InstanceID
	if instanceID == "" {
		instanceID = "inst-v101-test"
	}
	notifier := usageevent.NewNotifier()
	col := newFakeStatsCollector(db, instanceID, notifier)
	col.autoIncrement = opts.AutoIncrement
	col.perTick = opts.PerTick
	col.emitSystem = opts.EmitSystem

	hub := collector.NewCollectorHub(col)
	sse := server.NewSSEHub(
		func() (int, int) { return opts.EngineIntervalMS, opts.EngineIntervalMS },
		func() bool { return false },
		func() any { return collector.Snapshot{} },
	)
	notifier.SetListener(sse)
	hub.AddListener(sse)

	env := &v101Env{
		t: t, Dir: dir, Store: store, DB: db, Col: col,
		Notifier: notifier, Hub: hub, SSE: sse,
	}
	t.Cleanup(env.Close)

	// REST 路由走真实 api.Handler；SSE 端点包一层帧写出时间记录器。
	// usageevent.Notifier 直接实现 api.UsageNotifier（清理发布点）。
	handler := api.New(api.Deps{
		Cfg:           store,
		DB:            db,
		RealDB:        db,
		Hub:           hub,
		SSE:           sse,
		UsageNotifier: notifier,
	})
	mux := http.NewServeMux()
	handler.Register(mux)
	mux.HandleFunc("GET /api/v1/events", env.serveSSE)

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("绑定监听端口失败: %v", err)
	}
	env.httpSrv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	env.BaseURL = "http://" + lis.Addr().String()
	go func() {
		if err := env.httpSrv.Serve(lis); err != nil && err != http.ErrServerClosed {
			t.Logf("HTTP 服务异常退出: %v", err)
		}
	}()

	if opts.EngineIntervalMS > 0 {
		ctx, cancel := context.WithCancel(context.Background())
		env.cancel = cancel
		hub.Start(ctx, func() (int, int) { return opts.EngineIntervalMS, opts.EngineIntervalMS })
	}
	return env
}

// serveSSE 是包了写出时间记录的 SSE 端点：每次帧写出记录一个 t3 观测点。
func (e *v101Env) serveSSE(w http.ResponseWriter, r *http.Request) {
	e.SSE.ServeHTTP(&writeTimeRecorder{ResponseWriter: w, env: e}, r)
}

// frameWriteStamp 是一次帧写出观测：时刻 + 帧名。
type frameWriteStamp struct {
	At   time.Time
	Name string
}

// frameWritesSnapshot 返回已记录的帧写出副本。
func (e *v101Env) frameWritesSnapshot() []frameWriteStamp {
	e.writeTimesMu.Lock()
	defer e.writeTimesMu.Unlock()
	out := make([]frameWriteStamp, len(e.frameWrites))
	copy(out, e.frameWrites)
	return out
}

// writeTimeRecorder 包装 ResponseWriter，记录每次 Write 的时刻与帧名（t3）。
type writeTimeRecorder struct {
	http.ResponseWriter
	env *v101Env
}

func (r *writeTimeRecorder) Write(p []byte) (int, error) {
	name := ""
	if rest, ok := bytes.CutPrefix(p, []byte("event: ")); ok {
		if nl := bytes.IndexByte(rest, '\n'); nl >= 0 {
			name = string(rest[:nl])
		}
	}
	r.env.writeTimesMu.Lock()
	r.env.frameWrites = append(r.env.frameWrites, frameWriteStamp{At: time.Now(), Name: name})
	r.env.writeTimesMu.Unlock()
	return r.ResponseWriter.Write(p)
}

func (r *writeTimeRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Close 按生产停机顺序释放资源（幂等）。
func (e *v101Env) Close() {
	e.closeMu.Lock()
	defer e.closeMu.Unlock()
	if e.closed {
		return
	}
	e.closed = true
	if e.cancel != nil {
		e.cancel()
	}
	if e.Hub != nil {
		e.Hub.Stop()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if e.httpSrv != nil {
		_ = e.httpSrv.Shutdown(ctx)
	}
	if e.DB != nil {
		_ = e.DB.Close()
	}
}

// ---------------------------------------------------------------------------
// SSE 客户端记录器：逐帧记录事件名/数据/接收时刻（t4）
// ---------------------------------------------------------------------------

// sseFrame 是一个完整接收的 SSE 帧。
type sseFrame struct {
	Name string
	Data []byte
	T4   time.Time // 帧结束符读取完成时刻
}

// sseRecorder 维持一条 SSE 长连接并记录所有帧。
type sseRecorder struct {
	mu     sync.Mutex
	frames []sseFrame
	cancel context.CancelFunc
}

// startSSERecorder 连接 url 并开始记录帧。调用方负责 Cancel。
func startSSERecorder(t *testing.T, ctx context.Context, url string) *sseRecorder {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("构造 SSE 请求失败: %v", err)
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("SSE 连接失败 %s: %v", url, err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	r := &sseRecorder{}
	ctx2, cancel := context.WithCancel(ctx)
	r.cancel = cancel
	go r.pump(resp, ctx2)
	return r
}

func (r *sseRecorder) pump(resp *http.Response, ctx context.Context) {
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	var name string
	var data []byte
	inFrame := false
	for sc.Scan() {
		if ctx.Err() != nil {
			return
		}
		line := sc.Text()
		switch {
		case line == "":
			if inFrame {
				r.mu.Lock()
				r.frames = append(r.frames, sseFrame{Name: name, Data: data, T4: time.Now()})
				r.mu.Unlock()
				inFrame = false
				name, data = "", nil
			}
		case strings.HasPrefix(line, ":"):
			// 心跳注释行，忽略。
		case strings.HasPrefix(line, "event:"):
			name = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			inFrame = true
		case strings.HasPrefix(line, "data:"):
			d := strings.TrimPrefix(line, "data:")
			d = strings.TrimPrefix(d, " ")
			if data == nil {
				data = []byte(d)
			} else {
				data = append(data, '\n')
				data = append(data, d...)
			}
			inFrame = true
		}
	}
}

func (r *sseRecorder) Cancel() { r.cancel() }

// Frames 返回已记录帧的副本。
func (r *sseRecorder) Frames() []sseFrame {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]sseFrame, len(r.frames))
	copy(out, r.frames)
	return out
}

// WaitForFrames 等待至少 n 个指定类型的帧，超时返回已收到的帧。
func (r *sseRecorder) WaitForFrames(name string, n int, timeout time.Duration) []sseFrame {
	deadline := time.Now().Add(timeout)
	for {
		r.mu.Lock()
		got := r.framesOfTypeLocked(name)
		r.mu.Unlock()
		if len(got) >= n {
			return got
		}
		if time.Now().After(deadline) {
			return got
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// framesOfType 返回指定类型的帧副本（自带锁：可与 pump 并发安全使用；
// 已持锁的调用方用 framesOfTypeLocked）。
func (r *sseRecorder) framesOfType(name string) []sseFrame {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.framesOfTypeLocked(name)
}

// framesOfTypeLocked 是 framesOfType 的持锁版本（调用方必须已持有 r.mu）。
func (r *sseRecorder) framesOfTypeLocked(name string) []sseFrame {
	var got []sseFrame
	for _, f := range r.frames {
		if f.Name == name {
			got = append(got, f)
		}
	}
	return got
}

// usageRevision 解析 usage_updated 帧数据中的 revision。
func usageRevision(f sseFrame) int64 {
	var payload struct {
		Revision int64 `json:"revision"`
	}
	_ = json.Unmarshal(f.Data, &payload)
	return payload.Revision
}

// firstUsageRevAbove 返回首个 rev 超过 above 的 usage_updated 帧的 revision
// （没有则 0）。rev <= above 的旧帧（重连前遗留的合并槽帧等）被忽略。
func firstUsageRevAbove(r *sseRecorder, above int64) int64 {
	for _, f := range r.Frames() {
		if f.Name != "usage_updated" {
			continue
		}
		if rev := usageRevision(f); rev > above {
			return rev
		}
	}
	return 0
}

// waitForRevision 事件同步等待：至少一个 usage_updated 帧的 revision ≥ target
// 即返回（取代「固定 sleep 等末帧」——健康系统立即返回，末帧丢失仍按超时检出）。
func waitForRevision(r *sseRecorder, target int64, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		for _, f := range r.framesOfType("usage_updated") {
			if usageRevision(f) >= target {
				return true
			}
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// ---------------------------------------------------------------------------
// 原始 SQL 句柄与数据种子（独立于被测 storage.DB 连接）
// ---------------------------------------------------------------------------

// openRawSQL 打开同一数据库文件的第二个连接，用于种子数据与断言查询
// （WAL 模式下与主连接并发安全）。
func openRawSQL(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("打开原始 SQL 连接失败: %v", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA busy_timeout=5000`); err != nil {
		t.Fatalf("设置 busy_timeout 失败: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// seedHourly 直接写入小时桶（聚合表无导出的单桶写入 API）。
func seedHourly(t *testing.T, raw *sql.DB, day string, hour int, total int64) {
	t.Helper()
	_, err := raw.Exec(`INSERT INTO usage_hourly
		(day, hour, input_tokens, output_tokens, cached_tokens, total_tokens, requests,
		 decode_ms, completeness)
		VALUES (?,?,?,?,?,?,?,0,'complete')
		ON CONFLICT(day, hour) DO UPDATE SET total_tokens = excluded.total_tokens`,
		day, hour, total, total/2, 0, total, 1)
	if err != nil {
		t.Fatalf("种子小时桶 %s %02d 失败: %v", day, hour, err)
	}
}

// countTable 返回表行数。
func countTable(t *testing.T, raw *sql.DB, table string) int64 {
	t.Helper()
	var n int64
	if err := raw.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatalf("统计表 %s 行数失败: %v", table, err)
	}
	return n
}

// localDateNDaysAgo 返回 n 天前的本地日期字符串（YYYY-MM-DD）。
func localDateNDaysAgo(n int) string {
	return time.Now().AddDate(0, 0, -n).Format("2006-01-02")
}

// noonOfDate 返回该日期本地正午时刻（通道A采样的稳定时间点）。
func noonOfDate(t *testing.T, date string) time.Time {
	t.Helper()
	d, err := time.ParseInLocation("2006-01-02", date, time.Local)
	if err != nil {
		t.Fatalf("解析日期失败 %q: %v", date, err)
	}
	return d.Add(12 * time.Hour)
}

// ---------------------------------------------------------------------------
// 分位数统计
// ---------------------------------------------------------------------------

// percentileSorted 返回已升序切片的 P 分位数（最近秩法）。
func percentileSorted(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	rank := int(math.Ceil(p * float64(len(sorted))))
	if rank < 1 {
		rank = 1
	}
	if rank > len(sorted) {
		rank = len(sorted)
	}
	return sorted[rank-1]
}

// latencyStats 汇总一组延迟（毫秒）的 P50/P95/max。
type latencyStats struct {
	N     int
	P50Ms float64
	P95Ms float64
	MaxMs float64
}

func summarizeLatency(samples []time.Duration) latencyStats {
	if len(samples) == 0 {
		return latencyStats{}
	}
	vals := make([]float64, len(samples))
	for i, d := range samples {
		vals[i] = float64(d.Microseconds()) / 1000.0
	}
	sort.Float64s(vals)
	return latencyStats{
		N:     len(vals),
		P50Ms: percentileSorted(vals, 0.50),
		P95Ms: percentileSorted(vals, 0.95),
		MaxMs: vals[len(vals)-1],
	}
}

func (s latencyStats) String() string {
	return fmt.Sprintf("N=%d P50=%.2fms P95=%.2fms max=%.2fms", s.N, s.P50Ms, s.P95Ms, s.MaxMs)
}
