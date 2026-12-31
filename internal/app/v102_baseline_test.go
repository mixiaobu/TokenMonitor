package app

// v1.0.2 基线测量（契约 §11 第一步）：在优化落地前的当前树上记录
// 实时性/高频事件/HTTP 请求量/采集频率基线，结果写入 tests/baseline-v102.md。
//
// 测量手法与 v101 延迟测试一致（t1/t2 提交观测点 + t4 客户端帧接收），
// 高频场景用手动 Tick 驱动以精确控制事件产生速率（hub 循环的 ticker
// 精度受 Tick 自身耗时影响，不适合 ≤100ms 的受控速率）。
//
// 集成完成（lead 信号）后同一套测试复测，输出前后对比表。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"sync"
	"testing"
	"time"

	"tokenmonitor/internal/storage"
)

// ---------------------------------------------------------------------------
// HTTP 请求计数器（包装 mux，按路径统计）
// ---------------------------------------------------------------------------

// reqCounter 包装 http.Handler，按请求路径计数（SSE 长连接按建立次数计 1）。
type reqCounter struct {
	mu     sync.Mutex
	counts map[string]int
	inner  http.Handler
}

func (c *reqCounter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	c.counts[r.URL.Path]++
	c.mu.Unlock()
	c.inner.ServeHTTP(w, r)
}

func (c *reqCounter) snapshot() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]int, len(c.counts))
	for k, v := range c.counts {
		out[k] = v
	}
	return out
}

func (c *reqCounter) total() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, v := range c.counts {
		n += v
	}
	return n
}

// logRequestCounts 按路径排序输出请求计数表。
func logRequestCounts(t *testing.T, counts map[string]int) {
	t.Helper()
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		t.Logf("  %-42s %d", k, counts[k])
	}
}

// ---------------------------------------------------------------------------
// 基线 1：高频 usage_updated 事件（100ms/50ms/10ms 持续产生）
// ---------------------------------------------------------------------------

const hfPerTick = 1 // 每 Tick 的增量（与延迟测试同口径）

// TestV102Base_HighFrequencyUsageEvents 契约 §11：100ms×30s / 50ms×30s /
// 10ms×10s 持续产生 usage_updated，记录客户端刷新次数（SSE 帧数）、
// 首条事件延迟、最大等待（相邻帧最大间隔）与最终数据一致性。
//
// 记录型测试：结果写入 tests/baseline-v102.md，硬断言只保留
// 「最终 revision 收敛 + DB 与事件一致」这类正确性底线。
//
// 发布级长套件（~85s）：TM_V102_FULL=1 时运行（契约 §7）；高频正确性
// 底线由日常门禁的 TestV102Scenarios_Quick（场景 04/05）覆盖。
func TestV102Base_HighFrequencyUsageEvents(t *testing.T) {
	if !v102FullEnabled() {
		t.Skip("v102 基线测量为发布级长套件：设置 TM_V102_FULL=1 启用")
	}
	cases := []struct {
		name     string
		interval time.Duration
		duration time.Duration
	}{
		{"100ms_x_30s", 100 * time.Millisecond, 30 * time.Second},
		{"50ms_x_30s", 50 * time.Millisecond, 30 * time.Second},
		{"10ms_x_10s", 10 * time.Millisecond, 10 * time.Second},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			runHighFrequencyCase(t, tc.interval, tc.duration)
		})
	}
}

func runHighFrequencyCase(t *testing.T, interval, duration time.Duration) {
	t.Helper()
	env := newV101Env(t, v101EnvOptions{
		InstanceID:    "inst-hf-baseline",
		AutoIncrement: true,
		PerTick:       storage.ChannelATotals{Requests: hfPerTick, Prompt: 100, Written: 50, Cached: 20, PromptMS: 80, DecodeMS: 400},
	})

	ctx, cancel := context.WithTimeout(context.Background(), duration+60*time.Second)
	defer cancel()
	rec := startSSERecorder(t, ctx, env.BaseURL+"/api/v1/events")
	if got := rec.WaitForFrames("hello", 1, 5*time.Second); len(got) == 0 {
		t.Fatal("SSE hello 帧未到达")
	}

	// 手动 Tick 驱动：受控速率产生提交与事件。
	deadline := time.Now().Add(duration)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	ticks := 0
	for {
		select {
		case <-ticker.C:
			if time.Now().After(deadline) {
				goto done
			}
			env.Col.Tick(time.Now())
			ticks++
		case <-ctx.Done():
			goto done
		}
	}
done:
	// 末帧送达：事件同步等待最终 revision（取代固定 2s 尾等——50ms 基线曾见
	// 末帧落后最终提交 1 个 revision；健康系统毫秒级收敛，末帧丢失仍按 5s 超时检出）。
	finalRev := env.Notifier.CurrentRevision()
	if !waitForRevision(rec, finalRev, 5*time.Second) {
		t.Logf("注意: 等待末帧 rev=%d 超时（5s）", finalRev)
	}

	frames := rec.framesOfType("usage_updated")

	// 首条事件延迟：首次提交（rev=1 的 t2）→ 首帧 t4。
	var firstLatency string
	if len(frames) > 0 {
		if stamp, ok := env.Col.CommitStamp(1); ok {
			firstLatency = fmt.Sprintf("%.2fms", float64(frames[0].T4.Sub(stamp.t2).Microseconds())/1000)
		} else {
			firstLatency = "rev=1 无提交记录"
		}
	} else {
		firstLatency = "运行期间无帧（饿死）"
	}

	// 最大等待：运行窗口内相邻 usage_updated 帧的最大间隔；≤1 帧时以
	// 事件持续时长为最大等待（帧一直未到达）。
	var maxWait time.Duration
	gaps := 0
	for i := 1; i < len(frames); i++ {
		g := frames[i].T4.Sub(frames[i-1].T4)
		if g > maxWait {
			maxWait = g
		}
		gaps++
	}
	if len(frames) <= 1 {
		maxWait = duration
	}

	// 每帧的提交→送达延迟（revision 可映射的部分）。
	var commitToRecv []time.Duration
	revs := make([]int64, 0, len(frames))
	for _, f := range frames {
		rev := usageRevision(f)
		revs = append(revs, rev)
		if stamp, ok := env.Col.CommitStamp(rev); ok {
			commitToRecv = append(commitToRecv, f.T4.Sub(stamp.t2))
		}
	}

	// 最终一致性：最后一帧 revision == 最终提交 revision；DB 今日行 ==
	// 每 Tick 增量 × (Tick 数 − 1)。首次提交建立通道A基线（delta=0，
	// 实测三组均差 1），故 DB 增量比 Tick 数少一次。
	lastRev := int64(0)
	if len(revs) > 0 {
		lastRev = revs[len(revs)-1]
	}
	today, err := env.DB.DailyRow(time.Now().Format("2006-01-02"))
	if err != nil {
		t.Fatalf("读取今日行失败: %v", err)
	}
	wantReqs := int64(ticks)
	wantInput := int64(ticks) * 100
	wantOutput := int64(ticks) * 50
	if ticks > 0 {
		// 首提交建基线（delta=0）：DB 只含后续 ticks-1 次的增量。
		wantReqs = int64(ticks - 1)
		wantInput = int64(ticks-1) * 100
		wantOutput = int64(ticks-1) * 50
	}

	t.Logf("=== 高频基线 %v ===", interval)
	t.Logf("提交(Tick)次数: %d, 最终 revision: %d", ticks, finalRev)
	t.Logf("客户端刷新次数(usage_updated 帧数): %d", len(frames))
	t.Logf("首条事件延迟(首次提交t2→首帧t4): %s", firstLatency)
	t.Logf("最大等待(相邻帧最大间隔, 无帧时=事件持续时长): %.2fs（帧间隔样本 %d 个）",
		maxWait.Seconds(), gaps)
	if len(commitToRecv) > 0 {
		t.Logf("提交→送达(可映射帧 %d/%d): %s", len(commitToRecv), len(frames), summarizeLatency(commitToRecv))
	}
	t.Logf("revision 序列(前 10): %v ... 末帧 rev=%d", revs[:min(10, len(revs))], lastRev)
	t.Logf("最终一致性: DB 今日 requests=%d(期望 %d) input=%d(期望 %d) output=%d(期望 %d)",
		today.Requests, wantReqs, today.InputTokens, wantInput, today.OutputTokens, wantOutput)
	if lastRev != finalRev {
		t.Logf("注意: 末帧 rev=%d 落后最终提交 rev=%d（事件等待 5s 后仍未送达）", lastRev, finalRev)
	}

	if len(frames) == 0 {
		t.Errorf("高频饿死：持续产数期间客户端 0 帧（末帧事件等待 5s 后仍无帧？）")
	}
	if lastRev != finalRev {
		t.Errorf("最终 revision 不收敛: 末帧=%d, 最终提交=%d（事件等待 5s 内未送达末事件）", lastRev, finalRev)
	}
	if today.Requests != wantReqs || today.InputTokens != wantInput || today.OutputTokens != wantOutput {
		t.Errorf("DB 与提交序列不一致: got %d/%d/%d, want %d/%d/%d",
			today.Requests, today.InputTokens, today.OutputTokens, wantReqs, wantInput, wantOutput)
	}
}

// ---------------------------------------------------------------------------
// 基线 2：典型停留会话的 HTTP 请求总量
// ---------------------------------------------------------------------------

// TestV102Base_HTTPRequestVolume 契约 §11：一次 60s 典型停留会话
// （用量页 + 请求记录 tab，引擎 1000ms 采集）的 REST 请求总量。
//
// 模拟客户端镜像当前前端基线规则（UsageView.vue v1.0.1）：
//   - 首屏：engine store seed（overview/system/engine-requests/throughput）
//   - 用量页（summary/trend/hourly/status/daily/requests）；
//   - 每个 usage_updated 帧：revision 守卫 → 250ms 合并窗口 → 与今日
//     范围有交集则重取 summary+trend+hourly+status+daily；
//     request_history_changed 且 tab 激活 → requests；
//   - 60s 低频校准 fullRefresh（summary/trend/hourly/status）。
//
// 集成后复测用同一模拟客户端，保证前后端可对比。
//
// 发布级长套件（~65s）：TM_V102_FULL=1 时运行（契约 §7）。
func TestV102Base_HTTPRequestVolume(t *testing.T) {
	if !v102FullEnabled() {
		t.Skip("v102 基线测量为发布级长套件：设置 TM_V102_FULL=1 启用")
	}
	const sessionDuration = 60 * time.Second
	env := newV101Env(t, v101EnvOptions{
		InstanceID:       "inst-http-baseline",
		AutoIncrement:    true,
		PerTick:          latencyPerTick(),
		EngineIntervalMS: 1000,
	})
	counter := &reqCounter{counts: map[string]int{}, inner: env.httpSrv.Handler}
	env.httpSrv.Handler = counter

	client := &http.Client{Timeout: 10 * time.Second}
	get := func(path string) {
		resp, err := client.Get(env.BaseURL + path)
		if err != nil {
			t.Logf("GET %s 失败: %v", path, err)
			return
		}
		_ = resp.Body.Close()
	}

	// 首屏拉取（engine store seed + 用量页资源）。
	get("/api/v1/overview")
	get("/api/v1/system")
	get("/api/v1/engine/requests")
	get("/api/v1/engine/throughput?window=1h")
	get("/api/v1/usage/summary")
	get("/api/v1/usage/trend")
	get("/api/v1/usage/hourly")
	get("/api/v1/usage/status")
	get("/api/v1/usage/daily")
	get("/api/v1/usage/requests")

	ctx, cancel := context.WithTimeout(context.Background(), sessionDuration+30*time.Second)
	defer cancel()
	rec := startSSERecorder(t, ctx, env.BaseURL+"/api/v1/events")
	rec.WaitForFrames("hello", 1, 5*time.Second)

	// 模拟客户端：轮询记录器帧 → revision 守卫 → 250ms 合并 → 按规则刷新。
	var (
		mu             sync.Mutex
		appliedRev     int64
		pendingDates   = map[string]bool{}
		pendingHistory bool
		flushAt        time.Time // 零值 = 无待 flush
		stopOnce       sync.Once
		stop           = make(chan struct{})
	)
	scheduleFlush := func() { flushAt = time.Now().Add(250 * time.Millisecond) }
	flush := func() {
		mu.Lock()
		dates := make([]string, 0, len(pendingDates))
		for d := range pendingDates {
			dates = append(dates, d)
		}
		history := pendingHistory
		pendingDates = map[string]bool{}
		pendingHistory = false
		flushAt = time.Time{}
		mu.Unlock()
		todayStr := time.Now().Format("2006-01-02")
		// affected 为空 = 全量失效 → 与任何范围相交。
		intersects := len(dates) == 0
		for _, d := range dates {
			if d == todayStr { // 查询范围 = 今日（典型停留默认视图）
				intersects = true
				break
			}
		}
		if intersects {
			get("/api/v1/usage/summary")
			get("/api/v1/usage/trend")
			get("/api/v1/usage/hourly")
			get("/api/v1/usage/status")
			get("/api/v1/usage/daily")
		}
		if history {
			get("/api/v1/usage/requests")
		}
	}

	pollerDone := make(chan struct{})
	go func() {
		defer close(pollerDone)
		processed := 0
		calibration := time.NewTicker(60 * time.Second)
		defer calibration.Stop()
		for {
			select {
			case <-stop:
				return
			case <-calibration.C:
				get("/api/v1/usage/summary")
				get("/api/v1/usage/trend")
				get("/api/v1/usage/hourly")
				get("/api/v1/usage/status")
			case <-time.After(20 * time.Millisecond):
				frames := rec.Frames()
				for ; processed < len(frames); processed++ {
					f := frames[processed]
					if f.Name != "usage_updated" {
						continue
					}
					var payload struct {
						Revision       int64    `json:"revision"`
						AffectedDates  []string `json:"affected_dates"`
						HistoryChanged bool     `json:"request_history_changed"`
					}
					_ = json.Unmarshal(f.Data, &payload)
					mu.Lock()
					if payload.Revision <= appliedRev {
						mu.Unlock()
						continue
					}
					appliedRev = payload.Revision
					if len(payload.AffectedDates) == 0 {
						for _, d := range []string{time.Now().Format("2006-01-02")} {
							pendingDates[d] = true
						}
					} else {
						for _, d := range payload.AffectedDates {
							pendingDates[d] = true
						}
					}
					pendingHistory = pendingHistory || payload.HistoryChanged
					scheduleFlush()
					mu.Unlock()
				}
				mu.Lock()
				if !flushAt.IsZero() && time.Now().After(flushAt) {
					mu.Unlock()
					flush()
				} else {
					mu.Unlock()
				}
			}
		}
	}()

	time.Sleep(sessionDuration)
	stopOnce.Do(func() { close(stop) })
	<-pollerDone

	counts := counter.snapshot()
	commits := env.Notifier.CurrentRevision()
	t.Logf("=== HTTP 请求总量基线（60s 停留会话，引擎 1000ms） ===")
	logRequestCounts(t, counts)
	t.Logf("HTTP 请求总量: %d（其中提交 %d 次）", counter.total(), commits)
	t.Logf("SSE 帧接收总数: %d", len(rec.Frames()))

	// 底线断言：会话期间确有提交与帧；总量为正。
	if commits < 40 {
		t.Errorf("60s 会话提交次数异常偏少: %d", commits)
	}
	if counter.total() < 15 {
		t.Errorf("HTTP 总量异常偏少: %d", counter.total())
	}
}

// ---------------------------------------------------------------------------
// 基线 3：1/3/5 客户端并发下采集（轮询）次数
// ---------------------------------------------------------------------------

// TestV102Base_ClientCountDoesNotIncreasePolling 契约 §11：客户端数不得
// 增加采集频率。1/3/5 条 SSE 连接下各运行 10s（引擎 500ms），比较
// 假引擎 Tick（=提交=事件发布）次数。
//
// 发布级长套件（~40s）：TM_V102_FULL=1 时运行（契约 §7）；多客户端帧
// 广播一致性由日常门禁的场景 15 覆盖。
func TestV102Base_ClientCountDoesNotIncreasePolling(t *testing.T) {
	if !v102FullEnabled() {
		t.Skip("v102 基线测量为发布级长套件：设置 TM_V102_FULL=1 启用")
	}
	const (
		runDuration = 10 * time.Second
		intervalMS  = 500
	)
	var counts []int
	for _, n := range []int{1, 3, 5} {
		n := n
		t.Run(fmt.Sprintf("%d_clients", n), func(t *testing.T) {
			env := newV101Env(t, v101EnvOptions{
				InstanceID:       fmt.Sprintf("inst-poll-%d", n),
				AutoIncrement:    true,
				PerTick:          latencyPerTick(),
				EngineIntervalMS: intervalMS,
			})
			ctx, cancel := context.WithTimeout(context.Background(), runDuration+10*time.Second)
			defer cancel()
			for i := 0; i < n; i++ {
				rec := startSSERecorder(t, ctx, env.BaseURL+"/api/v1/events")
				if got := rec.WaitForFrames("hello", 1, 5*time.Second); len(got) == 0 {
					t.Fatalf("客户端 %d hello 未到达", i)
				}
			}
			time.Sleep(runDuration)
			revs := int(env.Notifier.CurrentRevision())
			counts = append(counts, revs)
			t.Logf("%d 客户端 × %v：采集(Tick)次数 = %d（期望 ≈ %d）",
				n, runDuration, revs, int(runDuration.Milliseconds())/intervalMS)
		})
	}
	// 期望 ≈ 20 次（10s / 500ms），调度漂移容忍 ±3；且各客户端数之间
	// 差异 ≤ 4（采集频率与客户端数无关）。
	expected := int(runDuration.Milliseconds()) / intervalMS
	for i, c := range counts {
		if c < expected-3 || c > expected+3 {
			t.Errorf("%d 客户端采集次数 %d 偏离期望 %d±3", []int{1, 3, 5}[i], c, expected)
		}
	}
	if len(counts) == 3 {
		lo, hi := counts[0], counts[0]
		for _, c := range counts {
			if c < lo {
				lo = c
			}
			if c > hi {
				hi = c
			}
		}
		t.Logf("客户端数对采集频率的影响: 1c=%d 3c=%d 5c=%d（极差 %d）",
			counts[0], counts[1], counts[2], hi-lo)
		if hi-lo > 4 {
			t.Errorf("采集次数随客户端数显著变化（极差 %d > 4），采集频率被客户端数放大", hi-lo)
		}
	}
}
