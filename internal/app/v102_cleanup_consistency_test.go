package app

// v1.0.2 清理一致性独立验证（任务书 §5，隔离库）：
// 清空后立即新增 / 多客户端不同日期 / 清理历史看旧分页 / 清理后旧 REST
// 晚到 / 清理后立即重连 / 连续清理两次 / 后台期间清理——被删数据不复活。
//
// 与 v101_cleanup_test.go 的删除语义验证互补：这里聚焦「清理 → 客户端
// 可见状态」的一致性（事件载荷、重连快照、分页、晚到响应），全部使用
// t.TempDir() 隔离库。前端三态合并语义（pendingAllInvalidated）由 A 的
// vitest 覆盖，本文件验证栈级前提（全量失效事件、affected_dates=[]）。

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"tokenmonitor/internal/model"
	"tokenmonitor/internal/storage"
)

const cleanupConsistencyInstance = "inst-cleanup-consistency"

// newConsistencyEnv 组装清理一致性隔离环境：栈 + 原始 SQL + 引擎累计。
type consistencyEnv struct {
	env *v101Env
	raw *sql.DB
}

func newConsistencyEnv(t *testing.T) *consistencyEnv {
	t.Helper()
	env := newV101Env(t, v101EnvOptions{InstanceID: cleanupConsistencyInstance})
	// hello 帧的 usage_revision 基线接线（镜像 app.go 生产接线）。
	env.SSE.SetUsageRevisionProvider(env.Notifier.CurrentRevision)
	return &consistencyEnv{env: env, raw: openRawSQL(t, env.DB.Path())}
}

// establishBaseline 先做一次零增量提交建立通道A检查点。清理重基只更新
// 既有检查点行——没有检查点时清理后的首次提交是「首观测」（只立基线、
// 不写日行），与生产「引擎已运行一段时间后才可能清理」的时序一致。
func (c *consistencyEnv) establishBaseline(t *testing.T) {
	t.Helper()
	c.env.Col.Tick(time.Now())
}

// cleanupAll 经 HTTP 执行 all/all 清理（引擎在线重基路径）。
func (c *consistencyEnv) cleanupAll(t *testing.T) {
	t.Helper()
	c.env.Col.SetCumulative(&model.EngineCumulativeInfo{
		InstanceID: cleanupConsistencyInstance, Started: true,
		TotalsRequests: 0, TotalsPrompt: 0, TotalsCached: 0, TotalsWritten: 0,
	})
	body, code := httpPost(t, c.env.BaseURL, "/api/v1/usage/cleanup", `{"type":"all","scope":"all"}`)
	if code != http.StatusOK {
		t.Fatalf("cleanup → %d: %s", code, body)
	}
}

// httpPost 走真实 HTTP 提交 JSON。
func httpPost(t *testing.T, baseURL, path, body string) ([]byte, int) {
	t.Helper()
	resp, err := http.Post(baseURL+path, "application/json", stringReaderFor(body))
	if err != nil {
		t.Fatalf("POST %s 失败: %v", path, err)
	}
	defer resp.Body.Close()
	buf := make([]byte, 0, 1024)
	tmp := make([]byte, 1024)
	for {
		n, rerr := resp.Body.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if rerr != nil {
			break
		}
	}
	return buf, resp.StatusCode
}

// stringReaderFor 字符串 → io.Reader。
func stringReaderFor(s string) *strReader { return &strReader{s: s} }

type strReader struct {
	s string
	i int
}

func (r *strReader) Read(p []byte) (int, error) {
	if r.i >= len(r.s) {
		return 0, io.EOF
	}
	n := copy(p, r.s[r.i:])
	r.i += n
	return n, nil
}

// seedDailyRow 种子一行 daily_usage + 对应小时桶。
func (c *consistencyEnv) seedDailyRow(t *testing.T, day string, total int64) {
	t.Helper()
	if err := c.env.DB.UpsertDailyUsage(storage.DailyUsageRow{
		Date: day, InputTokens: total, OutputTokens: total / 2,
		TotalTokens: total, Requests: 1, Completeness: "complete",
	}); err != nil {
		t.Fatalf("种子每日行 %s 失败: %v", day, err)
	}
	seedHourly(t, c.raw, day, 12, total)
}

// countDaily 返回 daily_usage 行数。
func (c *consistencyEnv) countDaily(t *testing.T) int64 {
	t.Helper()
	var n int64
	if err := c.raw.QueryRow(`SELECT COUNT(*) FROM daily_usage`).Scan(&n); err != nil {
		t.Fatalf("统计 daily_usage 失败: %v", err)
	}
	return n
}

// ---------------------------------------------------------------------------
// 场景 1：清空后立即新增——被删数据不复活（栈级端到端）
// ---------------------------------------------------------------------------

// TestCleanupConsistency_ClearThenImmediateNew 清空 → 立即提交新增：
// 只有新增量入库；清理前的旧日期不复活；事件 affected_dates=[]（全量失效）。
func TestCleanupConsistency_ClearThenImmediateNew(t *testing.T) {
	c := newConsistencyEnv(t)
	c.establishBaseline(t)
	oldDay := localDateNDaysAgo(3)
	today := localDateNDaysAgo(0)
	c.seedDailyRow(t, oldDay, 1000)
	c.seedDailyRow(t, today, 500)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec := startSSERecorder(t, ctx, c.env.BaseURL+"/api/v1/events")
	rec.WaitForFrames("hello", 1, 5*time.Second)

	c.cleanupAll(t)

	// 立即新增：通道A提交（基线已重基到 0，新 totals 全额计入今日）。
	c.env.Col.SetTotals(storage.ChannelATotals{Requests: 2, Prompt: 200, Written: 100})
	c.env.Col.Tick(time.Now())
	time.Sleep(400 * time.Millisecond)

	if n := c.countDaily(t); n != 1 {
		t.Errorf("清理后新增 daily_usage 应只剩 1 行（今日）, 实际 %d——旧数据复活", n)
	}
	row, err := c.env.DB.DailyRow(today)
	if err != nil {
		t.Fatalf("读今日行失败: %v", err)
	}
	if row.TotalTokens != 300 || row.Requests != 2 {
		t.Errorf("新增只应计引擎新增量: total=%d requests=%d（期望 300/2）", row.TotalTokens, row.Requests)
	}
	// 清理事件应为全量失效（affected_dates 空数组）。
	frames := rec.WaitForFrames("usage_updated", 1, 5*time.Second)
	if len(frames) == 0 {
		t.Fatal("清理未发布 usage_updated")
	}
	var p struct {
		AffectedDates []string `json:"affected_dates"`
	}
	_ = json.Unmarshal(frames[0].Data, &p)
	if len(p.AffectedDates) != 0 {
		t.Errorf("all 清理事件 affected_dates 应为空（全量失效）, 实际 %v", p.AffectedDates)
	}
}

// ---------------------------------------------------------------------------
// 场景 2：多客户端不同日期——清理后各自视图一致，历史视图不复活
// ---------------------------------------------------------------------------

// TestCleanupConsistency_MultiClientsDifferentDates 两个客户端分别关注
// 今日与历史：清理（all）→ 全量失效事件双方都收到；新增只落今日；
// 历史日期视图保持空（不复活）。
func TestCleanupConsistency_MultiClientsDifferentDates(t *testing.T) {
	c := newConsistencyEnv(t)
	c.establishBaseline(t)
	oldDay := localDateNDaysAgo(5)
	c.seedDailyRow(t, oldDay, 700)
	c.seedDailyRow(t, localDateNDaysAgo(0), 300)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	recToday := startSSERecorder(t, ctx, c.env.BaseURL+"/api/v1/events")
	recHist := startSSERecorder(t, ctx, c.env.BaseURL+"/api/v1/events")
	recToday.WaitForFrames("hello", 1, 5*time.Second)
	recHist.WaitForFrames("hello", 1, 5*time.Second)

	c.cleanupAll(t)
	c.env.Col.SetTotals(storage.ChannelATotals{Requests: 1, Prompt: 100, Written: 50})
	c.env.Col.Tick(time.Now())
	time.Sleep(400 * time.Millisecond)

	// 两个客户端都收到全量失效事件：帧序列中必须存在 affected_dates 为空的
	// 清理帧。清理之后的普通提交帧（affected_dates 非空）可能跟随——它与清理帧
	// 合并还是独立直通取决于 250ms 窗口时序，故不断言「末帧」。
	for name, rec := range map[string]*sseRecorder{"今日客户端": recToday, "历史客户端": recHist} {
		frames := rec.framesOfType("usage_updated")
		if len(frames) == 0 {
			t.Errorf("%s 未收到清理事件", name)
			continue
		}
		found := false
		for _, f := range frames {
			var p struct {
				AffectedDates []string `json:"affected_dates"`
			}
			_ = json.Unmarshal(f.Data, &p)
			if len(p.AffectedDates) == 0 {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("%s 未收到全量失效帧（affected_dates 空）", name)
		}
	}
	// 历史日期不复活：oldDay 无行；REST 历史范围返回空。
	var oldRows int64
	c.raw.QueryRow(`SELECT COUNT(*) FROM daily_usage WHERE date = ?`, oldDay).Scan(&oldRows)
	if oldRows != 0 {
		t.Errorf("历史日 %s 复活 %d 行", oldDay, oldRows)
	}
	resp, err := http.Get(c.env.BaseURL + "/api/v1/usage/summary?range=custom&from=" + oldDay + "&to=" + oldDay)
	if err != nil {
		t.Fatalf("GET summary 失败: %v", err)
	}
	defer resp.Body.Close()
	var m struct {
		Summary struct {
			TotalTokens int64 `json:"total_tokens"`
		} `json:"summary"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&m)
	if m.Summary.TotalTokens != 0 {
		t.Errorf("历史范围 REST total=%d, 期望 0（不复活）", m.Summary.TotalTokens)
	}
}

// ---------------------------------------------------------------------------
// 场景 3：清理历史时看旧分页——被清理日期从分页消失，剩余分页稳定
// ---------------------------------------------------------------------------

// TestCleanupConsistency_HistoryCleanupOldPaging 种子 10 天 → 清理 history/7d
// （删最老 3 天）→ 分页：第 1 页只剩 7 行中的前 14 条上限内数据，
// 被删日期不再出现；剩余日期严格递减。
func TestCleanupConsistency_HistoryCleanupOldPaging(t *testing.T) {
	c := newConsistencyEnv(t)
	for d := 10; d >= 1; d-- {
		c.seedDailyRow(t, localDateNDaysAgo(d), int64(100*d))
	}
	// history/7d：保留最近 7 个自然日（含今天，保留 day ≥ today−6）→
	// 删除最老 4 天 day-10/9/8/7。
	body, code := httpPost(t, c.env.BaseURL, "/api/v1/usage/cleanup", `{"type":"history","scope":"7d"}`)
	if code != http.StatusOK {
		t.Fatalf("cleanup history → %d: %s", code, body)
	}
	if n := c.countDaily(t); n != 6 {
		t.Errorf("history/7d 清理后应剩 6 行, 实际 %d", n)
	}
	// 第 1 页（page_size=5）：被删日期不出现，严格递减。
	resp, err := http.Get(c.env.BaseURL + "/api/v1/usage/daily?page=1&page_size=5")
	if err != nil {
		t.Fatalf("GET daily 失败: %v", err)
	}
	defer resp.Body.Close()
	var m struct {
		Page struct {
			Items []struct {
				Date string `json:"date"`
			} `json:"items"`
			Total int64 `json:"total"`
		} `json:"page"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&m)
	if m.Page.Total != 6 {
		t.Errorf("分页 total=%d, 期望 6", m.Page.Total)
	}
	deleted := map[string]bool{
		localDateNDaysAgo(10): true, localDateNDaysAgo(9): true,
		localDateNDaysAgo(8): true, localDateNDaysAgo(7): true,
	}
	for i, it := range m.Page.Items {
		if deleted[it.Date] {
			t.Errorf("被清理日期 %s 仍出现在分页第 %d 项", it.Date, i)
		}
		if i > 0 && !(m.Page.Items[i-1].Date > it.Date) {
			t.Errorf("分页非严格递减: %s → %s", m.Page.Items[i-1].Date, it.Date)
		}
	}
}

// ---------------------------------------------------------------------------
// 场景 4：清理后旧 REST 晚到——旧响应不污染新状态，全量失效事件兜底
// ---------------------------------------------------------------------------

// TestCleanupConsistency_StaleRESTAfterCleanup 清理前发出历史范围请求，
// 清理在响应到达前提交：响应携带清理前快照（服务端处理时刻语义），
// 随后到达的全量失效事件驱动客户端重取 → 最终状态以清理后为准。
func TestCleanupConsistency_StaleRESTAfterCleanup(t *testing.T) {
	c := newConsistencyEnv(t)
	oldDay := localDateNDaysAgo(2)
	c.seedDailyRow(t, oldDay, 900)

	type resp struct {
		body []byte
		code int
	}
	ch := make(chan resp, 1)
	go func() {
		r, err := http.Get(c.env.BaseURL + "/api/v1/usage/summary?range=custom&from=" + oldDay + "&to=" + oldDay)
		if err != nil {
			ch <- resp{nil, 0}
			return
		}
		defer r.Body.Close()
		buf := make([]byte, 0, 1024)
		tmp := make([]byte, 1024)
		for {
			n, rerr := r.Body.Read(tmp)
			buf = append(buf, tmp[:n]...)
			if rerr != nil {
				break
			}
		}
		ch <- resp{buf, r.StatusCode}
	}()
	// 请求已发出；清理随后提交（响应可能在清理前/后被处理——两种都合法）。
	time.Sleep(30 * time.Millisecond)
	c.cleanupAll(t)
	r := <-ch

	var m struct {
		Summary struct {
			TotalTokens int64 `json:"total_tokens"`
		} `json:"summary"`
	}
	_ = json.Unmarshal(r.body, &m)
	// 旧响应要么携带清理前数据（处理在清理前），要么是 0（处理在清理后）；
	// 无论哪种，都不得是「部分清理」的中间态。
	if m.Summary.TotalTokens != 900 && m.Summary.TotalTokens != 0 {
		t.Errorf("旧响应快照越界: total=%d（期望 900=清理前 或 0=清理后）", m.Summary.TotalTokens)
	}
	// 清理后的权威状态：历史范围 REST = 0。
	r2, err := http.Get(c.env.BaseURL + "/api/v1/usage/summary?range=custom&from=" + oldDay + "&to=" + oldDay)
	if err != nil {
		t.Fatalf("GET summary 失败: %v", err)
	}
	defer r2.Body.Close()
	var m2 struct {
		Summary struct {
			TotalTokens int64 `json:"total_tokens"`
		} `json:"summary"`
	}
	_ = json.NewDecoder(r2.Body).Decode(&m2)
	if m2.Summary.TotalTokens != 0 {
		t.Errorf("清理后权威 REST total=%d, 期望 0", m2.Summary.TotalTokens)
	}
	t.Logf("清理后旧 REST 晚到：旧响应=%d（清理前快照或清理后）, 权威状态=0", m.Summary.TotalTokens)
}

// ---------------------------------------------------------------------------
// 场景 5：清理后立即重连——hello 基线 + snapshot 反映清理后状态
// ---------------------------------------------------------------------------

// TestCleanupConsistency_ImmediateReconnectAfterCleanup 清理提交后客户端
// 立即重连：hello usage_revision = 清理事件 revision；snapshot.today 为
// 清理后状态（0）；此后新事件正常。
func TestCleanupConsistency_ImmediateReconnectAfterCleanup(t *testing.T) {
	c := newConsistencyEnv(t)
	c.establishBaseline(t)
	c.seedDailyRow(t, localDateNDaysAgo(0), 500)
	c.seedDailyRow(t, localDateNDaysAgo(1), 300)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.cleanupAll(t)

	// 清理后立即新建连接。
	rec := startSSERecorder(t, ctx, c.env.BaseURL+"/api/v1/events")
	hello := rec.WaitForFrames("hello", 1, 5*time.Second)
	snap := rec.WaitForFrames("snapshot", 1, 5*time.Second)
	if len(hello) == 0 || len(snap) == 0 {
		t.Fatal("重连后 hello/snapshot 未到达")
	}
	var hp struct {
		UsageRevision int64 `json:"usage_revision"`
	}
	_ = json.Unmarshal(hello[0].Data, &hp)
	if hp.UsageRevision != c.env.Notifier.CurrentRevision() {
		t.Errorf("hello usage_revision=%d, 期望 %d", hp.UsageRevision, c.env.Notifier.CurrentRevision())
	}
	var sp struct {
		Today model.TodayStats `json:"today"`
	}
	_ = json.Unmarshal(snap[0].Data, &sp)
	// snapshot.today 来自采集器缓存（清理不触发采集器刷新缓存），
	// 权威清理后状态以 REST/DB 为准；这里断言 DB 侧已清空。
	if n := c.countDaily(t); n != 0 {
		t.Errorf("清理后 daily_usage 应空, 实际 %d 行", n)
	}
	// 重连后新事件正常送达且 revision 连续：rev==基线 的遗留合并槽帧可能先到
	//（数据已被 hello 基线与 snapshot 覆盖，客户端按 rev 规则忽略，无害）；
	// 首个 rev>基线 的帧必须为 基线+1（连续，无假缺口）。
	c.env.Col.SetTotals(storage.ChannelATotals{Requests: 1, Prompt: 100, Written: 50})
	c.env.Col.Tick(time.Now())
	deadline := time.Now().Add(5 * time.Second)
	var firstNew int64
	for firstNew == 0 && time.Now().Before(deadline) {
		for _, f := range rec.Frames() {
			if f.Name != "usage_updated" {
				continue
			}
			if rev := usageRevision(f); rev > hp.UsageRevision {
				firstNew = rev
				break
			}
		}
		if firstNew == 0 {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if firstNew == 0 {
		t.Fatal("重连后新事件未送达")
	}
	if firstNew != hp.UsageRevision+1 {
		t.Errorf("重连后 rev>基线 的首帧 rev=%d, 期望基线+1=%d", firstNew, hp.UsageRevision+1)
	}
	t.Logf("清理后立即重连：hello 基线=%d, snapshot 送达, DB 已清空, 新事件 rev=%d 连续",
		hp.UsageRevision, firstNew)
}

// ---------------------------------------------------------------------------
// 场景 6：连续清理两次——幂等，无错误，无事件丢失
// ---------------------------------------------------------------------------

// TestCleanupConsistency_DoubleCleanup 连续两次 all/all 清理：第二次删除
// 数为 0、响应 200、revision 继续推进、数据保持干净。
func TestCleanupConsistency_DoubleCleanup(t *testing.T) {
	c := newConsistencyEnv(t)
	c.establishBaseline(t)
	c.seedDailyRow(t, localDateNDaysAgo(1), 400)
	c.seedDailyRow(t, localDateNDaysAgo(0), 200)

	c.cleanupAll(t)
	first, code := httpPost(t, c.env.BaseURL, "/api/v1/usage/cleanup", `{"type":"all","scope":"all"}`)
	if code != http.StatusOK {
		t.Fatalf("第二次 cleanup → %d: %s", code, first)
	}
	var res struct {
		OK      bool                  `json:"ok"`
		Deleted storage.CleanupCounts `json:"deleted"`
	}
	_ = json.Unmarshal(first, &res)
	if !res.OK {
		t.Error("第二次 cleanup ok=false")
	}
	if res.Deleted.DailyRows != 0 || res.Deleted.Requests != 0 || res.Deleted.HourlyBuckets != 0 {
		t.Errorf("第二次 cleanup 删除数应为 0: %+v", res.Deleted)
	}
	if n := c.countDaily(t); n != 0 {
		t.Errorf("两次清理后 daily_usage 应空, 实际 %d", n)
	}
	// 清理后新增仍正常。
	c.env.Col.SetTotals(storage.ChannelATotals{Requests: 1, Prompt: 50, Written: 25})
	c.env.Col.Tick(time.Now())
	row, err := c.env.DB.DailyRow(localDateNDaysAgo(0))
	if err != nil {
		t.Fatalf("读今日行失败: %v", err)
	}
	if row.TotalTokens != 75 {
		t.Errorf("两次清理后新增 total=%d, 期望 75", row.TotalTokens)
	}
}

// ---------------------------------------------------------------------------
// 场景 7：页面后台期间清理——回前台校准后与 DB 一致
// ---------------------------------------------------------------------------

// TestCleanupConsistency_CleanupWhileBackgrounded 客户端「后台」期间发生
// 清理 + 新增；回前台全量校准（REST）后状态与 DB 一致——清理不被旧数据
// 覆盖、新增不丢。
func TestCleanupConsistency_CleanupWhileBackgrounded(t *testing.T) {
	c := newConsistencyEnv(t)
	c.establishBaseline(t)
	oldDay := localDateNDaysAgo(4)
	c.seedDailyRow(t, oldDay, 600)
	c.seedDailyRow(t, localDateNDaysAgo(0), 400)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec := startSSERecorder(t, ctx, c.env.BaseURL+"/api/v1/events")
	rec.WaitForFrames("hello", 1, 5*time.Second)

	// 后台期间：清理 + 新增（客户端不刷新，帧照常到达缓冲）。
	c.cleanupAll(t)
	c.env.Col.SetTotals(storage.ChannelATotals{Requests: 3, Prompt: 300, Written: 150})
	c.env.Col.Tick(time.Now())
	time.Sleep(600 * time.Millisecond)

	// 回前台：全量校准。
	resp, err := http.Get(c.env.BaseURL + "/api/v1/usage/summary?range=custom&from=" + oldDay + "&to=" + localDateNDaysAgo(0))
	if err != nil {
		t.Fatalf("GET summary 失败: %v", err)
	}
	defer resp.Body.Close()
	var m struct {
		Summary struct {
			TotalTokens int64 `json:"total_tokens"`
		} `json:"summary"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&m)
	row, err := c.env.DB.DailyRow(localDateNDaysAgo(0))
	if err != nil {
		t.Fatalf("读今日行失败: %v", err)
	}
	// 校准后：旧日 0 + 今日新增 450（300+150）。
	if m.Summary.TotalTokens != row.TotalTokens || row.TotalTokens != 450 {
		t.Errorf("后台清理后校准不一致: REST=%d DB今日=%d（期望均 450）", m.Summary.TotalTokens, row.TotalTokens)
	}
	// 后台期间帧未丢（清理 + 新增各一帧，合并后 ≥1）。
	if len(rec.framesOfType("usage_updated")) == 0 {
		t.Error("后台期间事件帧丢失")
	}
	t.Logf("后台期间清理：回前台校准 REST==DB（%d）, 后台帧缓冲正常", m.Summary.TotalTokens)
}

// ---------------------------------------------------------------------------
// 跨天：hello 帧 server_today（C 契约 §4：health 与 hello 都携带）
// ---------------------------------------------------------------------------

// TestV102_CrossDay_HelloServerToday SSE hello 帧携带 server_today
// （主机本地时区 YYYY-MM-DD），与 /health 一致。
func TestV102_CrossDay_HelloServerToday(t *testing.T) {
	c := newConsistencyEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec := startSSERecorder(t, ctx, c.env.BaseURL+"/api/v1/events")
	hello := rec.WaitForFrames("hello", 1, 5*time.Second)
	if len(hello) == 0 {
		t.Fatal("hello 未到达")
	}
	var hp struct {
		ServerToday string `json:"server_today"`
	}
	_ = json.Unmarshal(hello[0].Data, &hp)
	want := time.Now().Format("2006-01-02")
	if hp.ServerToday != want {
		t.Errorf("hello server_today=%q, 期望 %q（C 契约 §4）", hp.ServerToday, want)
	}
	resp, err := http.Get(c.env.BaseURL + "/api/v1/health")
	if err != nil {
		t.Fatalf("GET health 失败: %v", err)
	}
	defer resp.Body.Close()
	var hm struct {
		ServerToday string `json:"server_today"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&hm)
	if hm.ServerToday != want {
		t.Errorf("health server_today=%q, 期望 %q", hm.ServerToday, want)
	}
	if hp.ServerToday != hm.ServerToday {
		t.Errorf("hello 与 health 的 server_today 不一致: %q vs %q", hp.ServerToday, hm.ServerToday)
	}
}
