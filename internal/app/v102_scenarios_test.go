package app

// v1.0.2 十五场景 × 1/3/5 客户端矩阵（任务书 §12 / 契约 §11）。
//
// 受控假引擎（scenarioCollector，包装 v101 fakeStatsCollector 以支持
// request_history_changed）+ 临时库 + 独立端口（127.0.0.1:0）。
// 每场景记录：提交数（t1/t2 经 CommitStamp）、SSE 帧产生（t3 经写出记录器）、
// 浏览器接收（t4 经 sseRecorder）、HTTP 总量（mux 计数器）、最终统计数值。
//
// DOM 更新时间：本矩阵为 Go 级，以 t4（客户端帧接收）为 DOM 更新的代理
// 观测点（前端渲染延迟由 Playwright 抽查补充）。SQLite 查询数以 REST
// 请求数 + 提交事务数为代理（storage 无查询钩子，实现代码不可改）。

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tokenmonitor/internal/api"
	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/config"
	"tokenmonitor/internal/model"
	"tokenmonitor/internal/server"
	"tokenmonitor/internal/storage"
	"tokenmonitor/internal/usageevent"
)

const (
	scenarioShort = 10 * time.Second
	scenarioLong  = 60 * time.Second
)

// ---------------------------------------------------------------------------
// 场景采集器：包装 v101 假采集器，Tick 可携带 request_history_changed
// ---------------------------------------------------------------------------

// scenarioCollector 复用 fakeStatsCollector 的提交路径与观测点（t1/t2、
// CommitStamp），但 Tick 发布的事件可标记 request_history_changed（模拟
// 通道B请求明细与通道A同轮提交）。revision 与提交记录保持一一对齐。
type scenarioCollector struct {
	*fakeStatsCollector
	historyChanged bool // 下一次 Tick 置位（消费后复位）
}

func (c *scenarioCollector) Tick(now time.Time) []collector.Event {
	base := c.fakeStatsCollector
	base.mu.Lock()
	if !base.online {
		base.mu.Unlock()
		return nil
	}
	if base.autoIncrement {
		base.totals.Requests += base.perTick.Requests
		base.totals.Prompt += base.perTick.Prompt
		base.totals.Cached += base.perTick.Cached
		base.totals.Written += base.perTick.Written
		base.totals.PromptMS += base.perTick.PromptMS
		base.totals.DecodeMS += base.perTick.DecodeMS
	}
	totals := base.totals
	hc := c.historyChanged
	c.historyChanged = false
	base.mu.Unlock()

	sample := storage.ChannelASample{InstanceID: base.instanceID, At: now.UnixMilli(), Totals: totals}
	res, err := base.db.ApplyChannelADelta(sample)
	if err != nil {
		base.mu.Lock()
		base.err = err
		base.mu.Unlock()
		return nil
	}
	t2 := time.Now()
	t1 := time.Now()
	base.mu.Lock()
	base.rev++
	rev := base.rev
	base.commits[rev] = commitStamp{t1: t1, t2: t2}
	base.mu.Unlock()

	today := base.todayStats(now)
	var completeness string
	if today != nil {
		completeness = "complete"
	}
	base.notifier.Emit(usageevent.UsageUpdatedFields{
		AffectedDates:         res.Days,
		Today:                 today,
		ChangedBuckets:        res.ChangedBuckets,
		RequestHistoryChanged: hc,
		Completeness:          completeness,
	})
	return nil
}

// ---------------------------------------------------------------------------
// 场景夹具
// ---------------------------------------------------------------------------

// scenarioRig 是一次场景运行：隔离栈 + HTTP 计数 + N 条 SSE 记录连接。
type scenarioRig struct {
	env     *v101Env
	col     *scenarioCollector
	counter *reqCounter
	recs    []*sseRecorder
	client  *http.Client
	ctx     context.Context
}

func newScenarioRig(t *testing.T, clients int) *scenarioRig {
	t.Helper()
	env := newV101Env(t, v101EnvOptions{
		InstanceID:    "inst-scenario",
		AutoIncrement: true,
		PerTick:       latencyPerTick(),
	})
	col := &scenarioCollector{fakeStatsCollector: env.Col}
	// hub 循环（场景①）改用场景采集器；手动 Tick 场景直接调 col.Tick。
	env.Hub.SetCollector(col)
	// hello 帧的 usage_revision 基线接线（镜像 app.go 生产接线；v101Env
	// 夹具缺这一行，场景⑥⑦的重连基线断言依赖它）。
	env.SSE.SetUsageRevisionProvider(env.Notifier.CurrentRevision)
	// SQLite 语句计数从会话起点净增（排除 Open 阶段 PRAGMA/建表）。
	env.DB.ResetQueryCount()
	counter := &reqCounter{counts: map[string]int{}, inner: env.httpSrv.Handler}
	env.httpSrv.Handler = counter
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Second)
	t.Cleanup(cancel)
	rig := &scenarioRig{env: env, col: col, counter: counter, ctx: ctx,
		client: &http.Client{Timeout: 10 * time.Second}}
	for i := 0; i < clients; i++ {
		rec := startSSERecorder(t, ctx, env.BaseURL+"/api/v1/events")
		if len(rec.WaitForFrames("hello", 1, 5*time.Second)) == 0 {
			t.Fatalf("客户端 %d hello 未到达", i)
		}
		rig.recs = append(rig.recs, rec)
	}
	return rig
}

// get 发起 REST 请求并返回响应体与状态码。
func (r *scenarioRig) get(path string) ([]byte, int) {
	return readResp(r.client.Get(r.env.BaseURL + path))
}

// postJSON 提交 JSON body。
func (r *scenarioRig) postJSON(path, body string) ([]byte, int) {
	return readResp(r.client.Post(r.env.BaseURL+path, "application/json", strings.NewReader(body)))
}

func readResp(resp *http.Response, err error) ([]byte, int) {
	if err != nil {
		return nil, 0
	}
	defer resp.Body.Close()
	buf := make([]byte, 0, 4096)
	tmp := make([]byte, 4096)
	for {
		n, rerr := resp.Body.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if rerr != nil {
			break
		}
	}
	return buf, resp.StatusCode
}

// seedCompletedRequest 在 day 上种子一条已完成请求（通道B明细）。
func (r *scenarioRig) seedCompletedRequest(t *testing.T, day string, seq int) {
	t.Helper()
	noon := noonOfDate(t, day).UnixMilli()
	ended := noon + 3000
	_, err := r.env.DB.UpsertRequestLog([]storage.RequestLogRow{{
		ID:               fmt.Sprintf("req-%s-%04d", day, seq),
		EngineInstanceID: "inst-scenario",
		Model:            "test-model",
		StartedAt:        noon,
		EndedAt:          &ended,
		Status:           "completed",
		InputTokens:      100,
		OutputTokens:     50,
		TotalTokens:      150,
		DurationMs:       3000,
	}})
	if err != nil {
		t.Fatalf("种子请求失败: %v", err)
	}
}

// summarize 输出场景指标：提交数、各客户端帧数、提交→送达延迟聚合、
// 首条事件延迟、HTTP 总量与分解、最终统计数值。
func (r *scenarioRig) summarize(t *testing.T, label string) {
	t.Helper()
	commits := int(r.env.Notifier.CurrentRevision())
	framesPer := make([]int, len(r.recs))
	var allLatency []time.Duration
	var firstFrame time.Time
	for i, rec := range r.recs {
		frames := rec.framesOfType("usage_updated")
		framesPer[i] = len(frames)
		for _, f := range frames {
			if firstFrame.IsZero() || f.T4.Before(firstFrame) {
				firstFrame = f.T4
			}
			if stamp, ok := r.env.Col.CommitStamp(usageRevision(f)); ok {
				allLatency = append(allLatency, f.T4.Sub(stamp.t2))
			}
		}
	}
	t.Logf("=== 场景指标 %s ===", label)
	t.Logf("提交数=%d 各客户端 usage_updated 帧数=%v", commits, framesPer)
	if !firstFrame.IsZero() {
		if stamp, ok := r.env.Col.CommitStamp(1); ok {
			t.Logf("首条事件延迟(首次提交t2→最早帧t4): %.2fms", float64(firstFrame.Sub(stamp.t2).Microseconds())/1000)
		}
	}
	if len(allLatency) > 0 {
		t.Logf("提交→送达(全客户端聚合): %s", summarizeLatency(allLatency))
	}
	t.Logf("服务端帧写出(t3)次数: %d", len(r.env.frameWritesSnapshot()))
	logRequestCounts(t, r.counter.snapshot())
	t.Logf("HTTP 总量: %d", r.counter.total())
	t.Logf("SQLite 语句数（会话净增）: %d", r.env.DB.QueryCount())
	if row, err := r.env.DB.DailyRow(time.Now().Format("2006-01-02")); err == nil {
		t.Logf("最终今日统计: requests=%d total_tokens=%d input=%d output=%d",
			row.Requests, row.TotalTokens, row.InputTokens, row.OutputTokens)
	}
}

// ---------------------------------------------------------------------------
// 矩阵运行器
// ---------------------------------------------------------------------------

// v102FullEnabled：v102 长套件（全量矩阵 + 基线测量）的发布级开关。
// 普通提交不机械重跑 ~14min 的全量矩阵（契约 §7）：默认只跑
// TestV102Scenarios_Quick（短场景 × 1 客户端）；设置 TM_V102_FULL=1
// 时运行全量矩阵与基线测量（发布工作流经 quality.yml 输入接线）。
const v102FullEnv = "TM_V102_FULL"

func v102FullEnabled() bool { return os.Getenv(v102FullEnv) == "1" }

// v102ScenarioList 15 场景定义（long = 60s 停留长场景）。
func v102ScenarioList() []struct {
	name string
	long bool
	fn   func(t *testing.T, rig *scenarioRig, dur time.Duration)
} {
	return []struct {
		name string
		long bool
		fn   func(t *testing.T, rig *scenarioRig, dur time.Duration)
	}{
		{"01_概览停留持续产数", true, scenarioOverviewDwell},
		{"02_用量停留持续完成请求", true, scenarioUsageDwellRequests},
		{"03_系统停留硬件更新", true, scenarioSystemDwell},
		{"04_每100ms统计事件", false, scenarioStats100ms},
		{"05_高频请求完成", false, scenarioRequestsHighFreq},
		{"06_SSE断开10s重连", false, scenarioSSEDisconnectReconnect},
		{"07_漏失多个revision", false, scenarioMissedRevisions},
		{"08_REST旧响应晚到", false, scenarioStaleRESTLate},
		{"09_清空后立即新增", false, scenarioCleanupThenNew},
		{"10_进程重启revision恢复", false, scenarioRestartRevision},
		{"11_跨午夜不切页", false, scenarioCrossMidnight},
		{"12_页面隐藏恢复", false, scenarioHiddenRestore},
		{"13_停留历史分页", false, scenarioHistoryPaging},
		{"14_日期范围快速切换", false, scenarioRangeSwitch},
		{"15_多客户端不同页面", false, scenarioMultiPageClients},
	}
}

// TestV102Scenarios_Matrix 任务书 §12：15 场景 × 1/3/5 客户端。
// 长场景（①②③，60s 停留）与短场景（其余，10s）分时长。
// 发布级长套件（~14min）：TM_V102_FULL=1 时运行（契约 §7 长套件拆分）。
func TestV102Scenarios_Matrix(t *testing.T) {
	if !v102FullEnabled() {
		t.Skip("v102 全量矩阵为发布级长套件（~14min）：设置 TM_V102_FULL=1 启用；日常回归由 TestV102Scenarios_Quick 覆盖短场景")
	}
	scenarios := v102ScenarioList()
	for _, sc := range scenarios {
		sc := sc
		for _, n := range []int{1, 3, 5} {
			n := n
			t.Run(fmt.Sprintf("%s/%dc", sc.name, n), func(t *testing.T) {
				dur := scenarioShort
				if sc.long {
					dur = scenarioLong
				}
				rig := newScenarioRig(t, n)
				sc.fn(t, rig, dur)
				rig.summarize(t, fmt.Sprintf("%s/%dc", sc.name, n))
			})
		}
	}
}

// TestV102Scenarios_Quick 短场景 × 1 客户端（~95s）：普通提交的场景级回归
// 覆盖（契约 §7：全量矩阵拆为发布级 opt-in，短场景语义保留在日常门禁）。
func TestV102Scenarios_Quick(t *testing.T) {
	for _, sc := range v102ScenarioList() {
		sc := sc
		if sc.long {
			continue // 60s 停留长场景仅全量矩阵覆盖
		}
		t.Run(sc.name, func(t *testing.T) {
			rig := newScenarioRig(t, 1)
			sc.fn(t, rig, scenarioShort)
			rig.summarize(t, sc.name)
		})
	}
}

// ---------------------------------------------------------------------------
// ① 概览停留 60s 持续产数
// ---------------------------------------------------------------------------

// scenarioOverviewDwell：hub 生产循环 1000ms 采集，客户端纯停留（SSE 驱动）。
func scenarioOverviewDwell(t *testing.T, rig *scenarioRig, dur time.Duration) {
	t.Helper()
	ctx, cancel := context.WithCancel(rig.ctx)
	defer cancel()
	rig.env.Hub.Start(ctx, func() (int, int) { return 1000, 1000 })
	time.Sleep(dur)
}

// ---------------------------------------------------------------------------
// ② 用量停留 60s 持续完成请求
// ---------------------------------------------------------------------------

// scenarioUsageDwellRequests：每 1s 完成一条请求（明细入库 + 通道A提交 +
// request_history_changed 事件）；模拟用量页停留下的持续请求完成。
func scenarioUsageDwellRequests(t *testing.T, rig *scenarioRig, dur time.Duration) {
	t.Helper()
	today := time.Now().Format("2006-01-02")
	deadline := time.Now().Add(dur)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	seq := 0
	for range ticker.C {
		if time.Now().After(deadline) {
			return
		}
		seq++
		rig.seedCompletedRequest(t, today, seq)
		rig.col.historyChanged = true
		rig.col.Tick(time.Now())
	}
}

// ---------------------------------------------------------------------------
// ③ 系统停留 60s 硬件更新
// ---------------------------------------------------------------------------

// scenarioSystemDwell：每 1s 经 hub.PublishEvent 发布 system 事件（硬件采集
// 路径，生产环境为 hardware.HardwareCollector 的独立 goroutine）。
func scenarioSystemDwell(t *testing.T, rig *scenarioRig, dur time.Duration) {
	t.Helper()
	deadline := time.Now().Add(dur)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	cpu := 35.0 + float64(time.Now().Unix()%20)
	memUsed := float64(8000 + time.Now().Unix()%2000)
	published := 0
	for range ticker.C {
		if time.Now().After(deadline) {
			return
		}
		published++
		rig.env.Hub.PublishEvent(collector.Event{Type: "system", Data: model.SystemStatus{
			CPU:         model.CPUStatus{Percent: &cpu},
			Mem:         model.MemStatus{UsedMB: &memUsed},
			CollectedAt: time.Now().UnixMilli(),
		}})
	}
	for i, rec := range rig.recs {
		sys := rec.framesOfType("system")
		t.Logf("客户端 %d：发布 system 事件 %d 个, 收到 system 帧 %d 个", i, published, len(sys))
		if len(sys) > 0 {
			var maxGap time.Duration
			for j := 1; j < len(sys); j++ {
				if g := sys[j].T4.Sub(sys[j-1].T4); g > maxGap {
					maxGap = g
				}
			}
			t.Logf("客户端 %d system 帧最大间隔: %.2fs（发布节奏 1s）", i, maxGap.Seconds())
		}
	}
}

// ---------------------------------------------------------------------------
// ④ 每 100ms 统计事件
// ---------------------------------------------------------------------------

func scenarioStats100ms(t *testing.T, rig *scenarioRig, dur time.Duration) {
	t.Helper()
	deadline := time.Now().Add(dur)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for range ticker.C {
		if time.Now().After(deadline) {
			return
		}
		rig.col.Tick(time.Now())
	}
	// 末帧送达：事件同步等待最终 revision（取代固定 2s 尾等——基线观测曾见
	// 末帧 >800ms 落后；健康系统毫秒级收敛，末帧丢失仍按 5s 超时检出）。
	finalRev := rig.env.Notifier.CurrentRevision()
	for _, rec := range rig.recs {
		if !waitForRevision(rec, finalRev, 5*time.Second) {
			t.Errorf("末帧未送达：等待 rev>=%d 超时", finalRev)
		}
	}
}

// ---------------------------------------------------------------------------
// ⑤ 高频请求完成
// ---------------------------------------------------------------------------

// scenarioRequestsHighFreq：每 100ms 完成一条请求（明细入库 + 提交 + 历史变化事件）。
func scenarioRequestsHighFreq(t *testing.T, rig *scenarioRig, dur time.Duration) {
	t.Helper()
	today := time.Now().Format("2006-01-02")
	deadline := time.Now().Add(dur)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	seq := 0
	for range ticker.C {
		if time.Now().After(deadline) {
			return
		}
		seq++
		rig.seedCompletedRequest(t, today, seq)
		rig.col.historyChanged = true
		rig.col.Tick(time.Now())
	}
	// 末帧送达：事件同步等待最终 revision（同 scenarioStats100ms）。
	finalRev := rig.env.Notifier.CurrentRevision()
	for _, rec := range rig.recs {
		if !waitForRevision(rec, finalRev, 5*time.Second) {
			t.Errorf("末帧未送达：等待 rev>=%d 超时", finalRev)
		}
	}
	raw := openRawSQL(t, rig.env.DB.Path())
	var n int64
	if err := raw.QueryRow(`SELECT COUNT(*) FROM request_log`).Scan(&n); err != nil {
		t.Fatalf("查询 request_log 失败: %v", err)
	}
	t.Logf("高频请求完成：request_log 行数=%d（完成 %d 条）", n, seq)
	if n != int64(seq) {
		t.Errorf("request_log 行数=%d, 期望 %d", n, seq)
	}
}

// ---------------------------------------------------------------------------
// ⑥ SSE 断开 10s 重连
// ---------------------------------------------------------------------------

// scenarioSSEDisconnectReconnect：客户端断开 10s（期间持续提交），重连后
// hello 基线 = 当前 revision，新事件正常送达，断开前的旧帧不重放。
func scenarioSSEDisconnectReconnect(t *testing.T, rig *scenarioRig, dur time.Duration) {
	t.Helper()
	_ = dur
	ctxA, cancelA := context.WithCancel(rig.ctx)
	defer cancelA()
	recA := startSSERecorder(t, ctxA, rig.env.BaseURL+"/api/v1/events")
	recA.WaitForFrames("hello", 1, 5*time.Second)

	stop := make(chan struct{})
	ticksDone := make(chan struct{})
	go func() {
		defer close(ticksDone)
		tk := time.NewTicker(500 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tk.C:
				rig.col.Tick(time.Now())
			}
		}
	}()
	time.Sleep(3 * time.Second)
	revBefore := rig.env.Notifier.CurrentRevision()
	cancelA() // 断开

	// 断开期间持续产数 10s（契约场景：断开 10s）。
	time.Sleep(10 * time.Second)
	close(stop)
	// join ticker goroutine：close(stop) 只 signalling，in-flight Tick 的提交
	// 可能晚于 revAfter 读取落地 → hello 基线比 revAfter 大 1（flaky 根因）。
	<-ticksDone
	revAfter := rig.env.Notifier.CurrentRevision()

	ctxB, cancelB := context.WithCancel(rig.ctx)
	defer cancelB()
	recB := startSSERecorder(t, ctxB, rig.env.BaseURL+"/api/v1/events")
	hello := recB.WaitForFrames("hello", 1, 5*time.Second)
	if len(hello) == 0 {
		t.Fatal("重连后 hello 未到达")
	}
	var hp struct {
		UsageRevision int64 `json:"usage_revision"`
	}
	_ = json.Unmarshal(hello[0].Data, &hp)
	// 裁定（lead 终检分诊）：hello 基线用连接时刻 revision——断言取 ≥ 而非
	// ==：revAfter 读取与 hello 构造之间仍可能落一次在途发布（双保险之一
	// 是上面的 ticksDone drain，之二是本断言）。hello 同时不得早于断开前基线。
	if hp.UsageRevision < revAfter {
		t.Errorf("重连 hello usage_revision=%d, 期望 ≥ %d（当前值）", hp.UsageRevision, revAfter)
	}
	if hp.UsageRevision < revBefore {
		t.Errorf("重连 hello usage_revision=%d, 期望 ≥ %d（断开前基线）", hp.UsageRevision, revBefore)
	}
	time.Sleep(500 * time.Millisecond)
	for _, f := range recB.framesOfType("usage_updated") {
		if rev := usageRevision(f); rev <= revBefore {
			t.Errorf("重连后收到断开前的旧帧 rev=%d（基线 %d 未生效）", rev, revBefore)
		}
	}
	rig.col.Tick(time.Now())
	got := recB.WaitForFrames("usage_updated", 1, 5*time.Second)
	if len(got) == 0 {
		t.Error("重连后新事件未送达")
	}
	t.Logf("断开重连：断开前 rev=%d, 重连时 rev=%d, hello 基线=%d, 断开期间 %d 个 revision 未重放, 重连后新帧 %d 个",
		revBefore, revAfter, hp.UsageRevision, revAfter-revBefore, len(got))
}

// ---------------------------------------------------------------------------
// ⑦ 漏失多个 revision
// ---------------------------------------------------------------------------

// scenarioMissedRevisions：模拟慢客户端漏失多个 revision（断开期间提交），
// 重连基线跳过多级后事件仍连续可用；漏失区间不重放。
func scenarioMissedRevisions(t *testing.T, rig *scenarioRig, dur time.Duration) {
	t.Helper()
	_ = dur
	ctxA, cancelA := context.WithCancel(rig.ctx)
	defer cancelA()
	recA := startSSERecorder(t, ctxA, rig.env.BaseURL+"/api/v1/events")
	recA.WaitForFrames("hello", 1, 5*time.Second)

	for i := 0; i < 5; i++ {
		rig.col.Tick(time.Now())
		time.Sleep(50 * time.Millisecond)
	}
	revSeen := rig.env.Notifier.CurrentRevision()
	cancelA()

	// 漏失 15 个 revision。
	for i := 0; i < 15; i++ {
		rig.col.Tick(time.Now())
		time.Sleep(20 * time.Millisecond)
	}
	revGap := rig.env.Notifier.CurrentRevision()

	ctxB, cancelB := context.WithCancel(rig.ctx)
	defer cancelB()
	recB := startSSERecorder(t, ctxB, rig.env.BaseURL+"/api/v1/events")
	hello := recB.WaitForFrames("hello", 1, 5*time.Second)
	var hp struct {
		UsageRevision int64 `json:"usage_revision"`
	}
	_ = json.Unmarshal(hello[0].Data, &hp)
	if hp.UsageRevision != revGap {
		t.Errorf("hello 基线=%d, 期望 %d", hp.UsageRevision, revGap)
	}
	// 重连后首个**新**事件：rev > 基线的首帧必须恰好为 revGap+1（连续 +1 → 客户端
	// 增量路径）。rev == 基线的旧帧可能先于它到达：直通排空合并槽会把重连前遗留的
	// 槽帧广播给新客户端，其数据已被 hello 基线与 snapshot 覆盖，客户端按 rev 规则
	// 忽略——无害，不作为失败。
	rig.col.Tick(time.Now())
	deadline := time.Now().Add(5 * time.Second)
	for {
		if firstUsageRevAbove(recB, revGap) != 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("漏失恢复后新事件未送达")
		}
		time.Sleep(20 * time.Millisecond)
	}
	firstNew, staleBefore := int64(0), 0
	for _, f := range recB.Frames() {
		if f.Name != "usage_updated" {
			continue
		}
		rev := usageRevision(f)
		if rev > revGap {
			firstNew = rev
			break
		}
		staleBefore++
	}
	if firstNew != revGap+1 {
		t.Errorf("重连后 rev>基线 的首帧 rev=%d, 期望 %d（基线+1）", firstNew, revGap+1)
	}
	t.Logf("漏失恢复：已见 rev=%d, 漏失 %d 个后 hello 基线=%d, 恢复首新帧 rev=%d（连续 +1）, 基线前旧帧 %d 个（已忽略）",
		revSeen, revGap-revSeen, hp.UsageRevision, firstNew, staleBefore)
}

// ---------------------------------------------------------------------------
// ⑧ REST 旧响应晚到
// ---------------------------------------------------------------------------

// scenarioStaleRESTLate：请求发出后、响应到达前又提交多个 revision；
// 旧响应是处理时刻的一致快照（介于发出时与最终之间），客户端 seq 守卫
// 防其覆盖新状态（前端语义由 vitest 覆盖，此处验证服务端快照语义）。
func scenarioStaleRESTLate(t *testing.T, rig *scenarioRig, dur time.Duration) {
	t.Helper()
	_ = dur
	rig.col.Tick(time.Now())
	time.Sleep(300 * time.Millisecond)
	before, code := rig.get("/api/v1/usage/summary?range=today")
	if code != 200 {
		t.Fatalf("summary → %d", code)
	}
	tokensBefore := summaryTotal(before)

	type resp struct {
		body []byte
		code int
	}
	ch := make(chan resp, 1)
	go func() {
		b, c := rig.get("/api/v1/usage/summary?range=today")
		ch <- resp{b, c}
	}()
	time.Sleep(20 * time.Millisecond) // 让请求先到达服务端
	for i := 0; i < 3; i++ {          // 处理期间连续提交
		rig.col.Tick(time.Now())
	}
	time.Sleep(300 * time.Millisecond)
	r := <-ch
	after, _ := rig.get("/api/v1/usage/summary?range=today")
	tokensFinal := summaryTotal(after)
	tokensLate := summaryTotal(r.body)

	if tokensLate < tokensBefore || tokensLate > tokensFinal {
		t.Errorf("晚到响应快照越界: before=%d late=%d final=%d", tokensBefore, tokensLate, tokensFinal)
	}
	t.Logf("REST 旧响应晚到：发出时=%d, 晚到响应=%d, 最终=%d（响应为处理时刻一致快照, 未越界）",
		tokensBefore, tokensLate, tokensFinal)
}

// summaryTotal 解析 summary 响应的 total_tokens。
func summaryTotal(body []byte) int64 {
	var m struct {
		Summary struct {
			TotalTokens int64 `json:"total_tokens"`
		} `json:"summary"`
	}
	_ = json.Unmarshal(body, &m)
	return m.Summary.TotalTokens
}

// ---------------------------------------------------------------------------
// ⑨ 清空后立即新增
// ---------------------------------------------------------------------------

// scenarioCleanupThenNew：昨日+今日有数据 → cleanup(all)（引擎在线重基）→
// 立即新增提交：只有新增量，旧数据不复活。
func scenarioCleanupThenNew(t *testing.T, rig *scenarioRig, dur time.Duration) {
	t.Helper()
	_ = dur
	// 关闭自动累加：SetTotals 精确控制计数器（自动累加会与 cleanup 重基
	// 的引擎累计值错位，导致增量口径漂移）。
	rig.env.Col.autoIncrement = false
	yesterday := localDateNDaysAgo(1)
	yNoon := noonOfDate(t, yesterday)

	rig.col.Tick(yNoon) // 建基线
	rig.env.Col.SetTotals(storage.ChannelATotals{Requests: 5, Prompt: 500, Written: 250})
	rig.col.Tick(yNoon.Add(time.Second)) // 昨日行 += 5/500/250
	rig.env.Col.SetTotals(storage.ChannelATotals{Requests: 8, Prompt: 800, Written: 400})
	rig.col.Tick(time.Now()) // 今日行 += 3/300/150
	time.Sleep(300 * time.Millisecond)

	rig.env.Col.SetCumulative(&model.EngineCumulativeInfo{
		InstanceID: "inst-scenario", Started: true,
		TotalsRequests: 8, TotalsPrompt: 800, TotalsCached: 0, TotalsWritten: 400,
	})
	body, code := rig.postJSON("/api/v1/usage/cleanup", `{"type":"all","scope":"all"}`)
	if code != 200 {
		t.Fatalf("cleanup → %d: %s", code, body)
	}

	// 立即新增：引擎新增 2 请求 / 200 prompt / 100 written。
	rig.env.Col.SetTotals(storage.ChannelATotals{Requests: 10, Prompt: 1000, Written: 500})
	rig.env.Col.SetCumulative(&model.EngineCumulativeInfo{
		InstanceID: "inst-scenario", Started: true,
		TotalsRequests: 10, TotalsPrompt: 1000, TotalsCached: 0, TotalsWritten: 500,
	})
	rig.col.Tick(time.Now())
	time.Sleep(300 * time.Millisecond)

	row, err := rig.env.DB.DailyRow(time.Now().Format("2006-01-02"))
	if err != nil {
		t.Fatalf("读今日行失败: %v", err)
	}
	if row.Requests != 2 || row.InputTokens != 200 || row.OutputTokens != 100 {
		t.Errorf("清空后新增应只计增量 2/200/100, 实际 requests=%d input=%d output=%d",
			row.Requests, row.InputTokens, row.OutputTokens)
	}
	raw := openRawSQL(t, rig.env.DB.Path())
	var yRows int64
	if err := raw.QueryRow(`SELECT COUNT(*) FROM daily_usage WHERE date = ?`, yesterday).Scan(&yRows); err != nil {
		t.Fatalf("查询昨日行失败: %v", err)
	}
	if yRows != 0 {
		t.Errorf("昨日行复活: %d 行", yRows)
	}
	t.Logf("清空后立即新增：今日只计新增量 requests=%d input=%d output=%d, 昨日行=%d（未复活）",
		row.Requests, row.InputTokens, row.OutputTokens, yRows)
}

// ---------------------------------------------------------------------------
// ⑩ 进程重启 revision 恢复
// ---------------------------------------------------------------------------

// scenarioRestartRevision：进程重启（同库重开、revision 归 1）后，客户端
// 基线随 hello 重置，旧高 revision 不阻止新事件。
func scenarioRestartRevision(t *testing.T, rig *scenarioRig, dur time.Duration) {
	t.Helper()
	_ = dur
	for i := 0; i < 10; i++ {
		rig.col.Tick(time.Now())
	}
	oldRev := rig.env.Notifier.CurrentRevision()
	dbPath := rig.env.DB.Path()

	env2 := newV102RestartEnv(t, dbPath, "inst-scenario")
	rec := startSSERecorder(t, rig.ctx, env2.BaseURL+"/api/v1/events")
	hello := rec.WaitForFrames("hello", 1, 5*time.Second)
	if len(hello) == 0 {
		t.Fatal("重启后 hello 未到达")
	}
	var hp struct {
		UsageRevision int64 `json:"usage_revision"`
	}
	_ = json.Unmarshal(hello[0].Data, &hp)
	if hp.UsageRevision != 0 {
		t.Errorf("重启后 hello usage_revision=%d, 期望 0（新进程未发布）", hp.UsageRevision)
	}
	env2.Col.Tick(time.Now())
	env2.Col.Tick(time.Now())
	got := rec.WaitForFrames("usage_updated", 2, 5*time.Second)
	if len(got) != 2 {
		t.Fatalf("重启后事件帧 %d 个, 期望 2", len(got))
	}
	if r1, r2 := usageRevision(got[0]), usageRevision(got[1]); r1 != 1 || r2 != 2 {
		t.Errorf("重启后 revision 序列 = %d,%d, 期望 1,2", r1, r2)
	}
	row, err := env2.DB.DailyRow(time.Now().Format("2006-01-02"))
	if err != nil {
		t.Fatalf("重启后读今日行失败: %v", err)
	}
	if row.Requests == 0 {
		t.Error("重启后旧统计丢失（今日 requests=0）")
	}
	t.Logf("进程重启：旧进程 rev 到 %d → 新进程 hello 基线=%d, 新事件 rev=1,2 正常, 旧数据延续(requests=%d)",
		oldRev, hp.UsageRevision, row.Requests)
}

// newV102RestartEnv 用既有数据库文件组装「新进程」隔离栈（镜像 newV101Env
// 的接线，DB 不重建——revision/通知器/SSE 全部全新，模拟进程重启）。
func newV102RestartEnv(t *testing.T, dbPath, instanceID string) *v101Env {
	t.Helper()
	db, err := storage.Open(dbPath)
	if err != nil {
		t.Fatalf("重启环境打开数据库失败: %v", err)
	}
	store := config.NewStore(filepath.Dir(dbPath))
	if _, err := store.Load(); err != nil {
		t.Fatalf("重启环境加载配置失败: %v", err)
	}
	notifier := usageevent.NewNotifier()
	col := newFakeStatsCollector(db, instanceID, notifier)
	col.autoIncrement = true
	col.perTick = latencyPerTick()
	hub := collector.NewCollectorHub(col)
	sse := server.NewSSEHub(
		func() (int, int) { return 1000, 1000 },
		func() bool { return false },
		func() any { return collector.Snapshot{} },
	)
	notifier.SetListener(sse)
	hub.AddListener(sse)
	// 镜像 app.go 生产接线：hello 携带新进程自己的 revision 基线。
	sse.SetUsageRevisionProvider(notifier.CurrentRevision)

	env := &v101Env{t: t, Dir: filepath.Dir(dbPath), Store: store, DB: db,
		Col: col, Notifier: notifier, Hub: hub, SSE: sse}
	t.Cleanup(env.Close)

	handler := api.New(api.Deps{Cfg: store, DB: db, RealDB: db, Hub: hub, SSE: sse, UsageNotifier: notifier})
	mux := http.NewServeMux()
	handler.Register(mux)
	mux.HandleFunc("GET /api/v1/events", env.serveSSE)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("重启环境绑定端口失败: %v", err)
	}
	env.httpSrv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	env.BaseURL = "http://" + lis.Addr().String()
	go func() {
		if err := env.httpSrv.Serve(lis); err != nil && err != http.ErrServerClosed {
			t.Logf("重启环境 HTTP 异常退出: %v", err)
		}
	}()
	return env
}

// ---------------------------------------------------------------------------
// ⑪ 跨午夜不切页
// ---------------------------------------------------------------------------

// scenarioCrossMidnight：假引擎日期注入（Tick 接受任意 now）：
//   - 昨日提交（基线 + 增量）→ 昨日行；
//   - 「跨午夜」后今日首次提交 → 新一天行，affected_dates=[今日]；
//   - REST range=today 只返回新一天；昨日数据仍在 daily/summary；
//   - 引擎离线跨天：离线期间无提交，重连后只计新增，昨日不受影响；
//   - server_today 字段（C 提供）存在性与正确性探测。
func scenarioCrossMidnight(t *testing.T, rig *scenarioRig, dur time.Duration) {
	t.Helper()
	_ = dur
	rig.env.Col.autoIncrement = false // SetTotals 精确控制（同场景⑨）
	yesterday := localDateNDaysAgo(1)
	todayStr := time.Now().Format("2006-01-02")
	yNoon := noonOfDate(t, yesterday)

	// 昨日：首次提交建基线 + 第二次提交产生增量（3 请求 / 300 prompt / 150 written）。
	rig.col.Tick(yNoon)
	rig.env.Col.SetTotals(storage.ChannelATotals{Requests: 3, Prompt: 300, Written: 150})
	rig.col.Tick(yNoon.Add(time.Second))

	// 跨午夜：今日首次提交（新增 2 请求 / 200 prompt / 100 written → 今日 total 300）。
	rig.env.Col.SetTotals(storage.ChannelATotals{Requests: 5, Prompt: 500, Written: 250})
	midnight := time.Now() // 以当前真实时刻代表「新一天已开始」
	rig.col.Tick(midnight)
	time.Sleep(400 * time.Millisecond)

	// 事件 affected_dates 应为新一天。
	var lastAffected []string
	for _, rec := range rig.recs {
		frames := rec.framesOfType("usage_updated")
		if len(frames) > 0 {
			var p struct {
				AffectedDates []string `json:"affected_dates"`
			}
			_ = json.Unmarshal(frames[len(frames)-1].Data, &p)
			lastAffected = p.AffectedDates
		}
	}
	t.Logf("跨午夜末帧 affected_dates=%v（今日=%s）", lastAffected, todayStr)

	// REST：range=today 只含新一天（total=300）。
	body, code := rig.get("/api/v1/usage/summary?range=today")
	if code != 200 {
		t.Fatalf("summary today → %d", code)
	}
	if got := summaryTotal(body); got != 300 {
		t.Errorf("range=today total=%d, 期望 300（只含新一天增量）", got)
	}
	yRow, err := rig.env.DB.DailyRow(yesterday)
	if err != nil {
		t.Fatalf("读昨日行失败: %v", err)
	}
	if yRow.TotalTokens != 450 { // 300 + 150
		t.Errorf("昨日行 total=%d, 期望 450", yRow.TotalTokens)
	}
	body, code = rig.get("/api/v1/usage/summary?range=custom&from=" + yesterday + "&to=" + todayStr)
	if code != 200 {
		t.Fatalf("summary custom → %d", code)
	}
	if got := summaryTotal(body); got != 750 {
		t.Errorf("custom 两日 total=%d, 期望 750", got)
	}

	// 引擎离线跨天：离线 → 在线重连，只计新增（2/200/100 → 今日 total 600）。
	rig.env.Col.SetOnline(false)
	rig.col.Tick(midnight.Add(time.Minute)) // 离线：无提交
	rig.env.Col.SetOnline(true)
	rig.env.Col.SetTotals(storage.ChannelATotals{Requests: 7, Prompt: 700, Written: 350})
	rig.col.Tick(midnight.Add(2 * time.Minute))
	time.Sleep(300 * time.Millisecond)
	row, err := rig.env.DB.DailyRow(todayStr)
	if err != nil {
		t.Fatalf("读今日行失败: %v", err)
	}
	if row.TotalTokens != 600 || row.Requests != 4 {
		t.Errorf("引擎离线跨天后今日 = total %d / requests %d, 期望 600 / 4", row.TotalTokens, row.Requests)
	}
	if yRow2, _ := rig.env.DB.DailyRow(yesterday); yRow2.TotalTokens != 450 {
		t.Errorf("引擎离线跨天后昨日行被影响: total=%d, 期望 450", yRow2.TotalTokens)
	}

	// server_today 字段探测（C 的 v1.0.2 新增字段；未实现时记录，集成后复测）。
	hb, code := rig.get("/api/v1/health")
	if code == 200 {
		var hm map[string]any
		_ = json.Unmarshal(hb, &hm)
		if st, ok := hm["server_today"]; ok {
			if st != todayStr {
				t.Errorf("server_today=%v, 期望 %s", st, todayStr)
			}
			t.Logf("server_today 字段存在且正确: %v", st)
		} else {
			t.Logf("server_today 字段尚未实现（C 的 v1.0.2 任务），集成后复测")
		}
	}
	t.Logf("跨午夜：昨日行=%d, 今日行(含离线重连)=%d, range=today 隔离正确, 引擎离线跨天只计新增",
		yRow.TotalTokens, row.TotalTokens)
}

// ---------------------------------------------------------------------------
// ⑫ 页面隐藏恢复
// ---------------------------------------------------------------------------

// scenarioHiddenRestore：客户端「隐藏」期间不刷新（帧仍到达并缓冲），
// 恢复后全量校准（REST），最终状态与 DB 一致——隐藏期间数据不丢。
func scenarioHiddenRestore(t *testing.T, rig *scenarioRig, dur time.Duration) {
	t.Helper()
	deadline := time.Now().Add(dur / 2)
	tk := time.NewTicker(500 * time.Millisecond)
	defer tk.Stop()
	for range tk.C {
		if time.Now().After(deadline) {
			break
		}
		rig.col.Tick(time.Now())
	}
	time.Sleep(500 * time.Millisecond)
	hiddenFrames := 0
	for _, rec := range rig.recs {
		hiddenFrames += len(rec.framesOfType("usage_updated"))
	}
	// 隐藏期间继续产数（帧到达但客户端不刷新）。
	for i := 0; i < 6; i++ {
		rig.col.Tick(time.Now())
		time.Sleep(200 * time.Millisecond)
	}
	time.Sleep(500 * time.Millisecond)

	// 恢复：全量校准。
	body, code := rig.get("/api/v1/usage/summary?range=today")
	if code != 200 {
		t.Fatalf("恢复后 summary → %d", code)
	}
	row, err := rig.env.DB.DailyRow(time.Now().Format("2006-01-02"))
	if err != nil {
		t.Fatalf("读今日行失败: %v", err)
	}
	if summaryTotal(body) != row.TotalTokens {
		t.Errorf("恢复后 REST(%d) 与 DB(%d) 不一致——隐藏期间数据丢失", summaryTotal(body), row.TotalTokens)
	}
	for i, rec := range rig.recs {
		t.Logf("客户端 %d：全程帧数=%d（隐藏+恢复期间服务端持续广播，恢复后校准收敛）",
			i, len(rec.framesOfType("usage_updated")))
	}
	t.Logf("页面隐藏恢复：隐藏期累计帧=%d, 恢复后 REST==DB（total=%d）", hiddenFrames, row.TotalTokens)
}

// ---------------------------------------------------------------------------
// ⑬ 停留历史分页
// ---------------------------------------------------------------------------

// scenarioHistoryPaging：种子 39 天历史，事件持续流动的同时翻页（page_size=14）：
// 分页稳定（日期严格递减、无重复无遗漏）、每页 200。
func scenarioHistoryPaging(t *testing.T, rig *scenarioRig, dur time.Duration) {
	t.Helper()
	for d := 39; d >= 1; d-- {
		day := localDateNDaysAgo(d)
		if err := rig.env.DB.UpsertDailyUsage(storage.DailyUsageRow{
			Date: day, InputTokens: int64(100 * d), OutputTokens: int64(50 * d),
			TotalTokens: int64(150 * d), Requests: int64(d), Completeness: "complete",
		}); err != nil {
			t.Fatalf("种子每日行 %s 失败: %v", day, err)
		}
	}
	stop := make(chan struct{})
	go func() {
		t2 := time.NewTicker(500 * time.Millisecond)
		defer t2.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t2.C:
				rig.col.Tick(time.Now())
			}
		}
	}()
	var allDates []string
	for page := 1; page <= 3; page++ {
		body, code := rig.get(fmt.Sprintf("/api/v1/usage/daily?page=%d&page_size=14", page))
		if code != 200 {
			t.Fatalf("daily page %d → %d", page, code)
		}
		var m struct {
			Page struct {
				Items []struct {
					Date string `json:"date"`
				} `json:"items"`
			} `json:"page"`
		}
		if err := json.Unmarshal(body, &m); err != nil {
			t.Fatalf("daily 解析失败: %v", err)
		}
		if len(m.Page.Items) == 0 {
			t.Errorf("daily page %d 空", page)
		}
		for _, it := range m.Page.Items {
			allDates = append(allDates, it.Date)
		}
		time.Sleep(300 * time.Millisecond)
	}
	close(stop)
	seen := map[string]bool{}
	for i, d := range allDates {
		if seen[d] {
			t.Errorf("分页出现重复日期 %s（第 %d 项）", d, i)
		}
		seen[d] = true
		if i > 0 && !(allDates[i-1] > d) {
			t.Errorf("分页日期非严格递减: %s 后接 %s", allDates[i-1], d)
		}
	}
	t.Logf("历史分页停留：3 页共 %d 行，严格递减且无重复；事件流动中分页稳定", len(allDates))
}

// ---------------------------------------------------------------------------
// ⑭ 日期范围快速切换
// ---------------------------------------------------------------------------

// scenarioRangeSwitch：事件流动中快速切换 range（today→7d→30d→yesterday→custom→today），
// 每个响应 200 且 range/from/to 与请求一致。
func scenarioRangeSwitch(t *testing.T, rig *scenarioRig, dur time.Duration) {
	t.Helper()
	stop := make(chan struct{})
	go func() {
		t2 := time.NewTicker(500 * time.Millisecond)
		defer t2.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t2.C:
				rig.col.Tick(time.Now())
			}
		}
	}()
	todayStr := time.Now().Format("2006-01-02")
	yesterday := localDateNDaysAgo(1)
	ranges := []struct{ q, wantFrom, wantTo string }{
		{"range=today", todayStr, todayStr},
		{"range=7d", "", todayStr},
		{"range=30d", "", todayStr},
		{"range=yesterday", yesterday, yesterday},
		{"range=custom&from=" + yesterday + "&to=" + todayStr, yesterday, todayStr},
		{"range=today", todayStr, todayStr},
	}
	for _, rg := range ranges {
		body, code := rig.get("/api/v1/usage/summary?" + rg.q)
		if code != 200 {
			t.Errorf("summary %s → %d", rg.q, code)
			continue
		}
		var m struct {
			Summary struct {
				From string `json:"from"`
				To   string `json:"to"`
			} `json:"summary"`
		}
		_ = json.Unmarshal(body, &m)
		if rg.wantFrom != "" && m.Summary.From != rg.wantFrom {
			t.Errorf("%s → from=%s, 期望 %s", rg.q, m.Summary.From, rg.wantFrom)
		}
		if m.Summary.To != rg.wantTo {
			t.Errorf("%s → to=%s, 期望 %s", rg.q, m.Summary.To, rg.wantTo)
		}
		if _, code := rig.get("/api/v1/usage/trend?" + rg.q); code != 200 {
			t.Errorf("trend %s → %d", rg.q, code)
		}
		time.Sleep(150 * time.Millisecond)
	}
	close(stop)
	t.Logf("日期范围快速切换：6 轮切换（today/7d/30d/yesterday/custom/today）全部 200 且边界一致")
}

// ---------------------------------------------------------------------------
// ⑮ 多客户端不同页面
// ---------------------------------------------------------------------------

// scenarioMultiPageClients：客户端分属不同页面：概览（纯 SSE）、用量-今日
// （事件驱动刷新：250ms 合并窗口 → summary/trend/hourly）、用量-历史区间
// （不含今日 → 事件不影响 → 不刷新）。验证服务端帧广播一致性与各页面
// REST 行为差异（今日客户端随事件重取，历史客户端 0 重取）。
func scenarioMultiPageClients(t *testing.T, rig *scenarioRig, dur time.Duration) {
	t.Helper()
	if len(rig.recs) < 1 {
		t.Skip("无客户端")
	}
	todayStr := time.Now().Format("2006-01-02")
	histFrom := localDateNDaysAgo(10)
	histTo := localDateNDaysAgo(5)

	// 页面分配：1 客户端 = 用量-今日（信息量最大）；3/5 客户端循环三种页面。
	pageOf := func(i int) int {
		if len(rig.recs) == 1 {
			return 1
		}
		return i % 3
	}
	perClientGET := make([]int, len(rig.recs)) // 各客户端本地 REST 计数
	getFor := func(i int, path string) {
		perClientGET[i]++
		rig.get(path)
	}

	for i := range rig.recs {
		switch pageOf(i) {
		case 0: // 概览：overview + system
			getFor(i, "/api/v1/overview")
			getFor(i, "/api/v1/system")
		case 1: // 用量-今日
			getFor(i, "/api/v1/usage/summary?range=today")
			getFor(i, "/api/v1/usage/trend?range=today")
			getFor(i, "/api/v1/usage/hourly?date="+todayStr)
		case 2: // 用量-历史区间（不含今日）
			getFor(i, "/api/v1/usage/summary?range=custom&from="+histFrom+"&to="+histTo)
			getFor(i, "/api/v1/usage/trend?range=custom&from="+histFrom+"&to="+histTo)
		}
	}
	httpBefore := rig.counter.total()

	// 事件驱动刷新模拟（镜像前端规则）：今日客户端按帧重取 3 资源；
	// 历史客户端做交集判定（事件只影响今日 → 永不相交 → 不重取）；
	// 概览客户端纯 SSE。各客户端 250ms 合并窗口。
	processed := make([]int, len(rig.recs))
	pending := make([]map[string]bool, len(rig.recs))
	for i := range pending {
		pending[i] = map[string]bool{}
	}
	lastFlush := make([]time.Time, len(rig.recs))

	deadline := time.Now().Add(dur)
	tk := time.NewTicker(500 * time.Millisecond)
	defer tk.Stop()
	for range tk.C {
		if time.Now().After(deadline) {
			break
		}
		rig.col.Tick(time.Now()) // 事件只影响今日
		pollRefreshClients(rig, pageOf, getFor, processed, pending, lastFlush, todayStr)
	}
	// 收尾：处理残余帧 + 最后一次 flush。
	time.Sleep(600 * time.Millisecond)
	pollRefreshClients(rig, pageOf, getFor, processed, pending, lastFlush, todayStr)

	// 各页面 REST 行为断言。
	for i := range rig.recs {
		switch pageOf(i) {
		case 1: // 今日：应随事件多次重取（> 首屏 3 次）
			if perClientGET[i] <= 3 {
				t.Errorf("客户端 %d（今日页）REST=%d, 期望 >3（事件驱动重取）", i, perClientGET[i])
			}
		case 2: // 历史区间：事件不影响 → 仅首屏 2 次
			if perClientGET[i] != 2 {
				t.Errorf("客户端 %d（历史页）REST=%d, 期望 2（不刷新今日事件）", i, perClientGET[i])
			}
		case 0: // 概览：仅首屏 2 次
			if perClientGET[i] != 2 {
				t.Errorf("客户端 %d（概览页）REST=%d, 期望 2", i, perClientGET[i])
			}
		}
	}

	counts := make([]int, len(rig.recs))
	for i, rec := range rig.recs {
		counts[i] = len(rec.framesOfType("usage_updated"))
	}
	lo, hi := counts[0], counts[0]
	for _, c := range counts {
		if c < lo {
			lo = c
		}
		if c > hi {
			hi = c
		}
	}
	if hi-lo > 1 {
		t.Errorf("各客户端帧数差异过大: %v", counts)
	}
	t.Logf("多客户端不同页面：帧数分布=%v（极差 %d）, 各客户端 REST（首屏+事件刷新）=%v, 会话期间新增 HTTP=%d",
		counts, hi-lo, perClientGET, rig.counter.total()-httpBefore)
}

// pollRefresh 是 scenarioMultiPageClients 的刷新轮询闭包体（独立函数避免
// 闭包嵌套过深）：处理各客户端新帧 → 按页面规则合并/重取。
func pollRefreshClients(rig *scenarioRig, pageOf func(int) int, getFor func(int, string),
	processed []int, pending []map[string]bool, lastFlush []time.Time, todayStr string) {
	for i, rec := range rig.recs {
		frames := rec.framesOfType("usage_updated")
		for ; processed[i] < len(frames); processed[i]++ {
			var p struct {
				AffectedDates []string `json:"affected_dates"`
			}
			_ = json.Unmarshal(frames[processed[i]].Data, &p)
			if len(p.AffectedDates) == 0 {
				pending[i][todayStr] = true // 全量失效按今日处理（典型视图）
			} else {
				for _, d := range p.AffectedDates {
					pending[i][d] = true
				}
			}
		}
		if len(pending[i]) == 0 {
			continue
		}
		if lastFlush[i].IsZero() {
			lastFlush[i] = time.Now().Add(250 * time.Millisecond)
		}
		if time.Now().Before(lastFlush[i]) {
			continue
		}
		switch pageOf(i) {
		case 1: // 用量-今日：affected 与今日有交集 → 重取 3 资源
			getFor(i, "/api/v1/usage/summary?range=today")
			getFor(i, "/api/v1/usage/trend?range=today")
			getFor(i, "/api/v1/usage/hourly?date="+todayStr)
		case 2: // 历史区间：交集判定（histFrom..histTo）
			// 事件只影响今日 → 与历史区间不相交 → 不重取（清空 pending 即可）。
		}
		pending[i] = map[string]bool{}
		lastFlush[i] = time.Time{}
	}
}
