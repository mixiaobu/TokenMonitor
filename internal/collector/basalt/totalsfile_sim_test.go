// totalsfile_sim_test.go — Phase 5 需求③(--totals-file)模拟计数器测试。
//
// 问题:若启用 --totals-file,引擎重启后累计计数器跨进程连续(totals.py:64-75
// 加性恢复、since 回拨),而实例 ID = <since>-<commit>-<started> 的 started 段
// 必然变化(metrics/engine.go:421-435 composeInstanceID;service_core.py:456-457
// started_at=time.time() 每次启动都新)——TokenMonitor 会不会把引擎的整段历史
// 再累计一遍(重复累计)?
//
// 三个测试用模拟引擎(fakeEngine,不碰活引擎 http://127.0.0.1:9091)喂数据:
//
//  1. TestTotalsFileRestartContinuousNoDoubleCount — 任务场景 1+2:
//     实例1 totals 0→100(累计=100);模拟「带 --totals-file 重启」:实例2
//     since 回拨=旧值 S1、started=S2 新、totals 连续 100→150 → 断言新实例
//     首观测基线=100(沿用而非归零)、累计=150 而非 250(不重复累计)、
//     无 counter_reset 伪 gap(数值连续)。
//  2. TestTotalsFileNoArchiveRestartRebaseline — 任务场景 3 对照:
//     「无 --totals-file 重启」的真实形状:无文件时 load_totals 提前返回
//     (service_core.py:484-490),totals_since 保持构造时的新启动时间
//     (service_core.py:456-457)→ since==started==新值,totals 归零。
//     断言:实例 ID 变化 → 通道 A 走 first_observation(channela.go:187-209
//     ErrNoRows → 基线=当前 totals,不聚合)重基线;实例1 的 150 已落库不丢;
//     实例2 自身累计从 0 起(=50);不记 counter_reset(重启换实例 ID,
//     不是同实例回退);engine_restart gap 记 1 次(started 变化为真)。
//  3. TestTotalsFileSameInstanceRegressionGap — delta<0 机制本身:
//     同一实例(since/started 不变)totals 回退(fakeEngine.ResetTotals 形状,
//     fakeengine_test.go:362-375;既有 TestAccountingCounterResetGap 同型)→
//     断言 counter_reset gap 恰 1 次、聚合不回减、基线重置到 0。
//
// 关键源码事实(任务书「delta<0→记 gap」预期与真实引擎的出入,测试如实编码):
//   - 通道 A 检查点按 instance_id 键控(storage/channela.go:184 getCheckpointOn);
//     采集器没有任何跨实例基线搬运(polling.go:258-268 instanceChanged 只做
//     refresh/重探测,accounting.go:101-103 实例变更只做注册)。
//   - 真实引擎的任何重启都移动 started 段 → 实例 ID 必变 → 通道 A 对新实例
//     走 first_observation(基线=当前 totals、不聚合)——「不重复累计」由此保证:
//     旧实例的增量已按 delta 落库,新实例只落自己产生的 delta。
//   - delta<0/counter_reset(storage/channela.go:259-272)只在 since+commit+
//     started 全不变而 totals 回退时触发。注意 POST /api/totals-reset 也会把
//     totals_since 置为 time.time()(handler.py:1221)→ 实例 ID 同样变化 →
//     真实引擎上该端点也走 first_observation;counter_reset 是防御性路径
//     (同实例回退:手改文件后重载、未来引擎形状、fake 的保留式复位)。
//   - 防「250」形状的关键:first_observation 绝不把当前 totals 当 delta 应用
//     (channela.go:187-209),writeCheckpointLocked 只在 ErrNoRows 时用零基线、
//     其余错误跳过写(accounting.go:204-219,Phase 3.5 洞c 修复)。
//
// Ownership: totals-audit(Phase 5)。只新增本文件;不改 A 的任何文件。
// 红线:不碰活引擎、不碰 %APPDATA%(newTestDB → t.TempDir())。
package basalt

import (
	"fmt"
	"testing"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/storage"
)

// tfInstanceID 复刻 metrics/engine.go:421-435 composeInstanceID 的
// "<since>-<commit>-<started>" 形状(commit 段用 fixture 常量)。
func tfInstanceID(since, started int64) string {
	return fmt.Sprintf("%d-%s-%d", since, fixtureCommit, started)
}

// tfDoc 组装一份完整 /metrics 文档:实例锚点(since/started)与 totals 计数
// 完全由参数控制。metricsDoc 硬编码顶层 started=fixtureEpoch,这里覆写为
// started(并同步 engine.started,真实引擎两处同值)。requests[] 恒空——
// daily_usage 只由通道 A 写入(channela_test.go:5-7 同理由),无环/落库干扰。
func tfDoc(since, started, requests, prompt, reused, written int64) map[string]any {
	doc := metricsDoc(
		metricsEngine(0),
		metricsLive("idle"),
		[]any{},
		metricsTotals(since, requests, prompt, reused, written),
		5.0,
	)
	doc["started"] = started
	if eng, ok := doc["engine"].(map[string]any); ok {
		eng["started"] = started
	}
	return doc
}

// tfCheckpoint 读取指定实例的检查点行(不存在即 Fatal——调用点先 driveUntil)。
func tfCheckpoint(t *testing.T, db *storage.DB, instID string) storage.Checkpoint {
	t.Helper()
	cp, err := db.GetCheckpoint(instID)
	if err != nil {
		t.Fatalf("GetCheckpoint(%s): %v", instID, err)
	}
	return cp
}

// tfWaitRequests 驱动采集器直到指定实例的检查点 requests 达到 want。
func tfWaitRequests(t *testing.T, c collector.Collector, db *storage.DB,
	clk *clock, instID string, want int64, what string) {
	t.Helper()
	driveUntil(t, c, clk, what, func() bool {
		cp, err := db.GetCheckpoint(instID)
		return err == nil && cp.TotalsRequestsAtCheckpoint == want
	})
}

// ---------------------------------------------------------------------------
// 1+2. 带 --totals-file 的重启:数值连续 → 基线沿用 → 累计 150 而非 250
// ---------------------------------------------------------------------------

// TestTotalsFileRestartContinuousNoDoubleCount 任务场景 1+2:
// 实例1 累计 0→100 后,模拟「带 --totals-file 重启」(since 回拨=旧值、
// started 新、totals 从文件恢复 100),再增长到 150。断言:新实例首观测
// 基线=100(沿用)、累计=150(不是 100+150=250 的重复累计)、无 counter_reset
// 伪 gap(数值连续)、engine_restart gap 恰 1 次(started 变化为真,不是伪 gap)。
func TestTotalsFileRestartContinuousNoDoubleCount(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t) // t.TempDir() — 不碰 %APPDATA%

	s1 := fixtureEpoch       // 实例1: since == started(活引擎实况同形)
	s2 := fixtureEpoch + 600 // 重启后的新 started(service_core.py:456 每次启动都新)
	id1 := tfInstanceID(s1, s1)
	id2 := tfInstanceID(s1, s2) // 带文件重启: since 回拨=旧值(totals.py:72-74), started 新

	// ---- 阶段 A:实例1 首观测(零基线,不聚合) ------------------------------
	fe.SetMetrics(tfDoc(s1, s1, 0, 0, 0, 0))
	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)
	driveOnline(t, c, clk)

	cp1 := tfCheckpoint(t, db, id1)
	if cp1.InstanceID != id1 {
		t.Fatalf("实例1 检查点 instance_id = %q, want %q", cp1.InstanceID, id1)
	}
	if cp1.TotalsRequestsAtCheckpoint != 0 {
		t.Errorf("实例1 首观测基线 requests = %d, want 0", cp1.TotalsRequestsAtCheckpoint)
	}
	if got := channelADaily(t, db, channelAToday(clk)); got != (channelADailyRow{}) {
		t.Errorf("首观测后 daily_usage = %+v, want 全零(首观测不聚合)", got)
	}
	if n := len(gapsOfKind(t, db, "engine_restart")); n != 0 {
		t.Errorf("首观测 engine_restart gaps = %d, want 0(首次见到 started 不是重启,engine.go:115-121)", n)
	}
	if n := len(gapsOfKind(t, db, "counter_reset")); n != 0 {
		t.Errorf("首观测 counter_reset gaps = %d, want 0", n)
	}

	// ---- 阶段 B:实例1 增长 0→100(累计=100) ------------------------------
	// SetTotals(written, prompt, reused, requests)(fakeengine_test.go:378)。
	fe.SetTotals(200, 1000, 400, 100)
	clk.Advance(time.Second) // 过 1s 轮询间隔门
	tfWaitRequests(t, c, db, clk, id1, 100, "实例1 检查点到达 100")

	got := channelADaily(t, db, channelAToday(clk))
	want := channelADailyRow{Requests: 100, Input: 1000, Output: 200, Cached: 400}
	if got != want {
		t.Errorf("实例1 增长后 daily_usage = %+v, want %+v(Δ 加性落库)", got, want)
	}
	if n := len(gapsOfKind(t, db, "counter_reset")); n != 0 {
		t.Errorf("实例1 增长后 counter_reset gaps = %d, want 0", n)
	}
	if _, err := db.GetEngineInstance(id1); err != nil {
		t.Errorf("实例1 应已注册 engine_instances: %v", err)
	}

	// ---- 阶段 C:模拟「带 --totals-file 重启」 ------------------------------
	// totals.py:64-75 加性恢复 + since 回拨;service_core.py:456-457 started 新。
	// 文档:since 仍=S1(旧值),started=S2,totals 从文件恢复(requests=100),
	// requests[] 清空(进程重启)。
	fe.SetMetrics(tfDoc(s1, s2, 100, 1000, 400, 200))
	clk.Advance(time.Second)
	tfWaitRequests(t, c, db, clk, id2, 100, "实例2 检查点基线建立(首观测=100)")

	// 核心断言①:新实例基线=100(沿用的连续值),不是 0——若是 0,下一次增长
	// 会把整段 100 再应用一遍(「250」形状)。
	cp2 := tfCheckpoint(t, db, id2)
	if cp2.TotalsRequestsAtCheckpoint != 100 || cp2.TotalsPromptAtCheckpoint != 1000 ||
		cp2.TotalsCachedAtCheckpoint != 400 || cp2.TotalsWrittenAtCheckpoint != 200 {
		t.Errorf("实例2 首观测基线 = (req %d, prompt %d, cached %d, written %d), want (100,1000,400,200) — 基线必须沿用恢复值而非归零",
			cp2.TotalsRequestsAtCheckpoint, cp2.TotalsPromptAtCheckpoint,
			cp2.TotalsCachedAtCheckpoint, cp2.TotalsWrittenAtCheckpoint)
	}
	// 核心断言②:首观测不聚合 → daily 仍是实例1 落库的 100(不是 200)。
	got = channelADaily(t, db, channelAToday(clk))
	want = channelADailyRow{Requests: 100, Input: 1000, Output: 200, Cached: 400}
	if got != want {
		t.Errorf("带文件重启首观测后 daily_usage = %+v, want %+v(首观测不得把恢复值再应用一遍)", got, want)
	}
	// 核心断言③:数值连续 → 无 counter_reset 伪 gap。
	if n := len(gapsOfKind(t, db, "counter_reset")); n != 0 {
		t.Errorf("带文件重启 counter_reset gaps = %d, want 0(totals 连续 100→100,不得记伪 gap)", n)
	}
	// started 变化为真 → engine_restart gap 恰 1 次(accounting.go:89-94;
	// 这是诚实 gap:进程确实重启,宕机窗口不可观测——不是「伪 gap」)。
	if n := len(gapsOfKind(t, db, "engine_restart")); n != 1 {
		t.Errorf("带文件重启 engine_restart gaps = %d, want 1(started S1→S2 为真)", n)
	}
	// 实例变更被检测到并注册(旧实例行保留,不被覆盖)。
	if _, err := db.GetEngineInstance(id2); err != nil {
		t.Errorf("实例2 应已注册 engine_instances: %v", err)
	}
	if _, err := db.GetEngineInstance(id1); err != nil {
		t.Errorf("实例1 注册行应保留: %v", err)
	}

	// ---- 阶段 D:实例2 增长 100→150 → 累计=150,不是 250 -------------------
	fe.SetTotals(300, 1500, 600, 150)
	clk.Advance(time.Second)
	tfWaitRequests(t, c, db, clk, id2, 150, "实例2 检查点到达 150")

	// 决定性断言:累计 = 100(实例1)+ 50(实例2 Δ)= 150。
	// 若重复累计(新实例基线被当 0),此处会是 100+150=250。
	got = channelADaily(t, db, channelAToday(clk))
	want = channelADailyRow{Requests: 150, Input: 1500, Output: 300, Cached: 600}
	if got != want {
		t.Errorf("带文件重启增长后 daily_usage = %+v, want %+v(累计 150,不是 250 — 不重复累计)", got, want)
	}
	if n := len(gapsOfKind(t, db, "counter_reset")); n != 0 {
		t.Errorf("实例2 增长后 counter_reset gaps = %d, want 0", n)
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// 3. 对照:无 --totals-file 的重启 → 重基线,实例1 的 150 不丢
// ---------------------------------------------------------------------------

// TestTotalsFileNoArchiveRestartRebaseline 任务场景 3(对照):无 --totals-file
// 时引擎重启,totals 全部归零且 since 也重置为新启动时间(service_core.py:456-457
// 构造默认 + :484-490 无文件提前返回 → since==started==新值)。断言:
//   - 实例 ID 变化 → 通道 A first_observation 重基线(基线=0),不是 delta<0;
//   - 实例1 已落库的 150 不丢(daily 不变);
//   - 实例2 自身累计从 0 起(增长到 50 → 台账 150+50=200);
//   - 无 counter_reset gap(重启换实例 ID;回退语义由 first_observation 承担);
//   - engine_restart gap 恰 1 次。
func TestTotalsFileNoArchiveRestartRebaseline(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)

	s1 := fixtureEpoch
	s2 := fixtureEpoch + 600 // 无文件重启:since 与 started 都=新启动时间
	id1 := tfInstanceID(s1, s1)
	id3 := tfInstanceID(s2, s2)

	// ---- 阶段 A+B:实例1 累计到 150 ----------------------------------------
	fe.SetMetrics(tfDoc(s1, s1, 0, 0, 0, 0))
	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)
	driveOnline(t, c, clk)

	fe.SetTotals(300, 1500, 600, 150)
	clk.Advance(time.Second)
	tfWaitRequests(t, c, db, clk, id1, 150, "实例1 检查点到达 150")
	got := channelADaily(t, db, channelAToday(clk))
	want := channelADailyRow{Requests: 150, Input: 1500, Output: 300, Cached: 600}
	if got != want {
		t.Fatalf("实例1 增长后 daily_usage = %+v, want %+v(set up)", got, want)
	}

	// ---- 阶段 C:模拟「无 --totals-file 重启」 ------------------------------
	// 真实形状:无文件 → load_totals 提前返回 → totals_since 保持构造时的
	// time.time()(=started 新值),六计数器全零,requests[] 清空。
	fe.SetMetrics(tfDoc(s2, s2, 0, 0, 0, 0))
	clk.Advance(time.Second)
	tfWaitRequests(t, c, db, clk, id3, 0, "实例3 首观测基线建立(=0)")

	// 断言①:新实例走 first_observation,基线=当前(零)totals——重基线而非回减。
	cp3 := tfCheckpoint(t, db, id3)
	if cp3.TotalsRequestsAtCheckpoint != 0 {
		t.Errorf("实例3 首观测基线 requests = %d, want 0(重基线)", cp3.TotalsRequestsAtCheckpoint)
	}
	// 断言②:实例1 的 150 已落库,不丢(daily 不变;通道 A 绝不回减)。
	got = channelADaily(t, db, channelAToday(clk))
	if got != want {
		t.Errorf("无文件重启首观测后 daily_usage = %+v, want %+v(实例1 的 150 不得丢失/回减)", got, want)
	}
	// 断言③:无 counter_reset——真实重启移动 started(及 since)→ 实例 ID 变化
	// → first_observation 路径;delta<0 只在同实例回退时触发(见测试 3)。
	if n := len(gapsOfKind(t, db, "counter_reset")); n != 0 {
		t.Errorf("无文件重启 counter_reset gaps = %d, want 0(重启换实例 ID,走 first_observation)", n)
	}
	if n := len(gapsOfKind(t, db, "engine_restart")); n != 1 {
		t.Errorf("无文件重启 engine_restart gaps = %d, want 1(started 变化为真)", n)
	}
	if _, err := db.GetEngineInstance(id3); err != nil {
		t.Errorf("实例3 应已注册 engine_instances: %v", err)
	}

	// ---- 阶段 D:实例2 自身累计从 0 起增长到 50 ------------------------------
	fe.SetTotals(100, 500, 200, 50)
	clk.Advance(time.Second)
	tfWaitRequests(t, c, db, clk, id3, 50, "实例3 检查点到达 50")

	// 断言④:台账 = 150(实例1)+ 50(实例2 Δ)= 200;实例2 从 0 起。
	got = channelADaily(t, db, channelAToday(clk))
	want = channelADailyRow{Requests: 200, Input: 2000, Output: 400, Cached: 800}
	if got != want {
		t.Errorf("实例3 增长后 daily_usage = %+v, want %+v(150+50=200;实例2 自身累计从 0 起=50)", got, want)
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// delta<0 机制本身:同实例回退 → counter_reset gap + 重基线 + 不回减
// ---------------------------------------------------------------------------

// TestTotalsFileSameInstanceRegressionGap 验证 storage/channela.go:259-272 的
// delta<0 路径:同一实例(since/started 不变,实例 ID 不变)totals 回退
// (fakeEngine.ResetTotals 形状,fakeengine_test.go:362-375;既有
// TestAccountingCounterResetGap 同型)→ counter_reset gap 恰 1 次、聚合不回减、
// 基线重置到 0;随后增长照常加性落库。
//
// 为什么真实引擎上该路径是防御性的:任何重启都移动 started 段 → 实例 ID 必变;
// 连 POST /api/totals-reset 也把 totals_since 置为 time.time()(handler.py:1221)
// → 实例 ID 同样变化 → 真实引擎上这些形状都走 first_observation。delta<0 兜底
// 「since+commit+started 全不变而 totals 回退」的一切残余形状(手改文件重载、
// 未来引擎版本、保留式复位)。
func TestTotalsFileSameInstanceRegressionGap(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)

	s1 := fixtureEpoch
	id1 := tfInstanceID(s1, s1)

	// ---- 阶段 A+B:实例1 累计到 150 ----------------------------------------
	fe.SetMetrics(tfDoc(s1, s1, 0, 0, 0, 0))
	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)
	driveOnline(t, c, clk)

	fe.SetTotals(300, 1500, 600, 150)
	clk.Advance(time.Second)
	tfWaitRequests(t, c, db, clk, id1, 150, "实例1 检查点到达 150")
	got := channelADaily(t, db, channelAToday(clk))
	want := channelADailyRow{Requests: 150, Input: 1500, Output: 300, Cached: 600}
	if got != want {
		t.Fatalf("回退前 daily_usage = %+v, want %+v(set up)", got, want)
	}

	// ---- 阶段 C:同实例回退(since/started 不变,totals 归零) --------------
	fe.ResetTotals(0, 0, 0)
	clk.Advance(time.Second)
	driveUntil(t, c, clk, "counter_reset gap", func() bool {
		return len(gapsOfKind(t, db, "counter_reset")) > 0
	})

	gaps := gapsOfKind(t, db, "counter_reset")
	if len(gaps) != 1 {
		t.Fatalf("counter_reset gaps = %d, want 1(同实例回退恰记一次)", len(gaps))
	}
	// 断言①:聚合不回减(daily 仍是 150)。
	got = channelADaily(t, db, channelAToday(clk))
	if got != want {
		t.Errorf("回退后 daily_usage = %+v, want %+v(counter_reset 不得回减聚合)", got, want)
	}
	// 断言②:基线重基到 0(当前 totals)。
	cp := tfCheckpoint(t, db, id1)
	if cp.TotalsRequestsAtCheckpoint != 0 || cp.TotalsPromptAtCheckpoint != 0 ||
		cp.TotalsCachedAtCheckpoint != 0 || cp.TotalsWrittenAtCheckpoint != 0 {
		t.Errorf("回退后基线 = (req %d, prompt %d, cached %d, written %d), want 全 0(重基线)",
			cp.TotalsRequestsAtCheckpoint, cp.TotalsPromptAtCheckpoint,
			cp.TotalsCachedAtCheckpoint, cp.TotalsWrittenAtCheckpoint)
	}
	// 断言③:实例 ID 未变(同实例),无 engine_restart。
	if n := len(gapsOfKind(t, db, "engine_restart")); n != 0 {
		t.Errorf("同实例回退 engine_restart gaps = %d, want 0(since/started 未变)", n)
	}
	if _, err := db.GetEngineInstance(id1); err != nil {
		t.Errorf("实例1 注册行应保留: %v", err)
	}

	// ---- 阶段 D:回退后增长照常加性落库 ------------------------------------
	fe.SetTotals(100, 500, 200, 50)
	clk.Advance(time.Second)
	tfWaitRequests(t, c, db, clk, id1, 50, "回退后检查点到达 50")

	got = channelADaily(t, db, channelAToday(clk))
	want = channelADailyRow{Requests: 200, Input: 2000, Output: 400, Cached: 800}
	if got != want {
		t.Errorf("回退后增长 daily_usage = %+v, want %+v(150+50=200,重基线后 Δ 照常应用)", got, want)
	}
	assertNoPrivacyViolations(t, fe)
}
