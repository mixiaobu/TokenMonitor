package metrics

// diffbaseline_test.go — v1.0.5R3 §2/§3 边界测试：差分基线对象 + 请求身份
// 判定。每个测试注明**旧实现（v1.0.5R2）会得到的值**，证明旧实现失败、
// 新实现通过（契约 §3 要求）；机制覆盖型测试（旧实现碰巧同值）注明原因。
//
// 旧实现要点（对照用）：lastGenerated 仅 Generated 存在时更新；
// lastSampleMS 每 tick 无条件更新（差分 dt = 上一 tick 时间戳）；身份 =
// /slots activeID 或 "done:<requests[0].ID>" 回退，且 activeID 无新鲜度
// 检查；无实例锚/连续性窗口/多并发归属守卫。

import (
	"fmt"
	"strconv"
	"testing"
	"time"
)

// diffMetricsBody 构造 /metrics 测试体：gen/tokS 传 nil = 字段为 null
// （缺失语义）。totals.since 固定 1000（实例锚已知）。
func diffMetricsBody(gen *int64, tokS *float64) []byte {
	genJSON := "null"
	if gen != nil {
		genJSON = strconv.FormatInt(*gen, 10)
	}
	tokJSON := "null"
	if tokS != nil {
		tokJSON = strconv.FormatFloat(*tokS, 'f', -1, 64)
	}
	return []byte(fmt.Sprintf(`{
      "engine":{"model":"test-model","commit":"abc123"},
      "live":{"state":"generating","generated":%s,"tok_s":%s},
      "requests":[],
      "totals":{"since":1000,"requests":0},
      "started":1767268000
    }`, genJSON, tokJSON))
}

// diffSlotsBody 构造 n 个活动解码槽位（started 从 base 起逐槽 +1s）。
func diffSlotsBody(n int, base float64) []byte {
	s := "["
	for i := 0; i < n; i++ {
		if i > 0 {
			s += ","
		}
		s += fmt.Sprintf(`{"id":%d,"is_processing":true,"state":"decoding","tok_s":null,"generated":0,"started":%v}`, i, base+float64(i))
	}
	return []byte(s + "]")
}

// i64 / f64 助手复用 requests_test.go 的同名实现。

// ringDecodeAt 取环点 idx 的 decode（越界 fatal）。
func ringDecodeAt(t *testing.T, e *Engine, idx int) *float64 {
	t.Helper()
	pts := e.Throughput()
	if idx >= len(pts) {
		t.Fatalf("ring points = %d, want > %d", len(pts), idx)
	}
	return pts[idx].DecodeTokS
}

func assertDecode(t *testing.T, got *float64, want *float64, ctx string) {
	t.Helper()
	if (want == nil) != (got == nil) {
		t.Fatalf("%s: decode = %v, want %v", ctx, got, want)
	}
	if want != nil && *got != *want {
		t.Fatalf("%s: decode = %v, want %v", ctx, *got, *want)
	}
}

// ---------------------------------------------------------------------------
// §3 身份判定：多并发 / slots 过期 / 仅环头身份
// ---------------------------------------------------------------------------

// TestR3_MultiConcurrencyDisablesDiff 多并发归属禁用：新鲜 /slots 显示 2 个
// 活动解码槽位 → live.generated 归属歧义（Lapilli 只跟踪最新请求，见
// generatedDiffLocked 注释）→ 差分回退禁用。
// 旧实现会得：身份串 "0@..|1@.." 跨 tick 稳定 → 差分 (400−100)/1.5s = 200
// tok/s（把最新请求的计数器当成全局速度的近似——错误）。新实现：nil。
func TestR3_MultiConcurrencyDisablesDiff(t *testing.T) {
	e := NewEngine()
	t0, t1 := testNow, testNow.Add(1500*time.Millisecond)
	if _, err := e.OnSlots(diffSlotsBody(2, 1767268700), t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(100), nil), t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(400), nil), t1); err != nil {
		t.Fatal(err)
	}
	assertDecode(t, ringDecodeAt(t, e, 1), nil, "2 decode slots")
}

// TestR3_StaleSlotsIdentityUnknown slots 过期 → 身份未知 → 差分禁用，且
// 旧身份不得长期保留：过期 tick 之后即使 /slots 以同一身份恢复，恢复后的
// 第一个 generated tick 也不差分（过期期间连续性已断）。
// 旧实现会得：activeID 无新鲜度检查 → 过期 tick 仍差分 (1150−100)/10s =
// 105 tok/s；恢复后 tick 继续差分 150 tok/s。新实现：过期 tick nil、恢复
// 后首 tick nil（重基线）、再下一 tick 150。
func TestR3_StaleSlotsIdentityUnknown(t *testing.T) {
	e := NewEngine()
	t0 := testNow
	slots := diffSlotsBody(1, 1767268700)
	if _, err := e.OnSlots(slots, t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(100), nil), t0); err != nil {
		t.Fatal(err)
	}
	// +10s：slots 已过期（窗口 4s）→ 身份未知 → 基线失效，不差分。
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(1150), nil), t0.Add(10*time.Second)); err != nil {
		t.Fatal(err)
	}
	assertDecode(t, ringDecodeAt(t, e, 1), nil, "stale slots")
	// +10.5s：/slots 恢复（同一身份）→ +11s tick 不得差分（过期期间断裂）。
	if _, err := e.OnSlots(slots, t0.Add(10500*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(1300), nil), t0.Add(11*time.Second)); err != nil {
		t.Fatal(err)
	}
	assertDecode(t, ringDecodeAt(t, e, 2), nil, "recovered slots, first tick")
	// +12s：基线 (1300, +11s) → 差分 150/1s = 150。
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(1450), nil), t0.Add(12*time.Second)); err != nil {
		t.Fatal(err)
	}
	assertDecode(t, ringDecodeAt(t, e, 3), f64(150), "post-recovery diff")
}

// TestR3_RingHeadIdentityNoLongerSourcesDiff 仅环头身份禁用：/slots 从未
// 轮询，requests[] 环头稳定（r_0001）——旧实现用 "done:r_0001" 回退证明
// 身份稳定并差分；已完成请求环的环头稳定不能证明活跃请求身份稳定（R3 §3
// 删除该回退）→ 身份未知 → nil。
// 旧实现会得：(1150−100)/1.5s = 700 tok/s。新实现：nil。
func TestR3_RingHeadIdentityNoLongerSourcesDiff(t *testing.T) {
	e := NewEngine()
	body := func(gen int) []byte {
		return []byte(fmt.Sprintf(`{
          "engine":{"model":"test-model","commit":"abc123"},
          "live":{"state":"generating","generated":%d,"tok_s":null},
          "requests":[{"id":"r_0001","slot":0,"time":1767268700,"duration_s":1,"finish":"stop",
                       "prompt_tokens":100,"reused":0,"output_tokens":88}],
          "totals":{"since":1000,"requests":0},
          "started":1767268000
        }`, gen))
	}
	if _, _, err := e.OnMetrics(body(100), testNow); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(body(1150), testNow.Add(1500*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	assertDecode(t, ringDecodeAt(t, e, 1), nil, "ring-head-only identity")
}

// ---------------------------------------------------------------------------
// §2 基线对象：缺失 tick / 首采样 / 连续缺失
// ---------------------------------------------------------------------------

// TestR3_FirstSampleNoDiff 首采样：无上一有效样本 → 不差分（建基线）。
// 旧实现同样 nil（lastSampleMS==0 守卫）——机制覆盖，行为不变。
func TestR3_FirstSampleNoDiff(t *testing.T) {
	e := NewEngine()
	if _, err := e.OnSlots(diffSlotsBody(1, 1767268700), testNow); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(100), nil), testNow); err != nil {
		t.Fatal(err)
	}
	assertDecode(t, ringDecodeAt(t, e, 0), nil, "first sample")
}

// TestR3_MissingTickUsesRealSpan 契约 §3 指定场景：t0=100 / t1=nil /
// t2=300 → 新实现 100 tok/s（dt = t2−t0 = 2s，两个有效样本的真实时间差）；
// 旧实现 200 tok/s（lastSampleMS 每 tick 无条件推进 → dt = t2−t1 = 1s，
// 把缺失 tick 的时间从分母里丢掉了）。
func TestR3_MissingTickUsesRealSpan(t *testing.T) {
	e := NewEngine()
	t0, t1, t2 := testNow, testNow.Add(time.Second), testNow.Add(2*time.Second)
	if _, err := e.OnSlots(diffSlotsBody(1, 1767268700), t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(100), nil), t0); err != nil {
		t.Fatal(err)
	}
	// t1：generated 缺失 → 基线不更新不失效（保留 (100, t0)）。
	if _, _, err := e.OnMetrics(diffMetricsBody(nil, f64(50)), t1); err != nil {
		t.Fatal(err)
	}
	assertDecode(t, ringDecodeAt(t, e, 1), f64(50), "t1 tok_s authoritative")
	// t2：tok_s 缺失 → 差分 (300−100)/2s = 100（旧实现 (300−100)/1s = 200）。
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(300), nil), t2); err != nil {
		t.Fatal(err)
	}
	assertDecode(t, ringDecodeAt(t, e, 2), f64(100), "real-span diff")
}

// TestR3_ConsecutiveMissingKeepsLastValidSample 连续缺失 tick：基线保留最后
// 一个有效计数器样本；generated 重现时按真实时间差差分（窗口内）。
// 旧实现会得：dt = t3−t2 = 1s → (300−100)/1s = 200 tok/s。
// 新实现：dt = t3−t0 = 3s → 66.67 tok/s。
func TestR3_ConsecutiveMissingKeepsLastValidSample(t *testing.T) {
	e := NewEngine()
	t0 := testNow
	if _, err := e.OnSlots(diffSlotsBody(1, 1767268700), t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(100), nil), t0); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 2; i++ {
		if _, _, err := e.OnMetrics(diffMetricsBody(nil, nil), t0.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	// +3s：窗口 max(5×1s,15s)=15s 内，基线仍有效 → (300−100)/3s。
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(300), nil), t0.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	got := ringDecodeAt(t, e, 3)
	if got == nil || *got < 66 || *got > 67 {
		t.Fatalf("decode = %v, want ~66.67 (200/3s)", got)
	}
}

// TestR3_GeneratedMissingTickDoesNotInvalidate 缺失 tick 不失效：即使缺失
// 期间时钟前进了远超窗口的时间……不——契约规定缺失 tick 不评估失效，但
// 重现 tick 的窗口检查仍然生效（连续性由「身份稳定+实例相同+窗口内」保证，
// 窗口检查发生在 generated 存在的 tick）。旧实现：dt = 重现 tick − 上一
// tick（可能很短）→ 高估。新实现：dt = 重现 tick − 基线样本。
// 场景：t0 基线；t0+1s 与 t0+2s 缺失；t0+20s 重现（>15s 窗口）→ 失效
// 不差分。旧实现会得：dt = 20−2 = 18s → (300−100)/18 ≈ 11.1 tok/s。
func TestR3_GeneratedMissingTickDoesNotInvalidate(t *testing.T) {
	e := NewEngine()
	t0 := testNow
	if _, err := e.OnSlots(diffSlotsBody(1, 1767268700), t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(100), nil), t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(diffMetricsBody(nil, nil), t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(diffMetricsBody(nil, nil), t0.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	// +20s 重现（slots 同时刷新，隔离出连续性规则）：20s > 15s 窗口 →
	// 失效（缺失 tick 本身不失效，但重现 tick 的窗口检查用基线样本时刻）→ nil。
	if _, err := e.OnSlots(diffSlotsBody(1, 1767268700), t0.Add(20*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(300), nil), t0.Add(20*time.Second)); err != nil {
		t.Fatal(err)
	}
	assertDecode(t, ringDecodeAt(t, e, 3), nil, "reappear beyond window")
	// 再下一 tick（窗口内）恢复差分：基线已重建于 +20s（slots 保持新鲜）。
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(400), nil), t0.Add(21*time.Second)); err != nil {
		t.Fatal(err)
	}
	assertDecode(t, ringDecodeAt(t, e, 4), f64(100), "diff restored")
}

// ---------------------------------------------------------------------------
// §2 基线对象：归零重基线 / 回退重基线 / 请求切换 / 身份变化
// ---------------------------------------------------------------------------

// TestR3_GenDropRebaselinesWithoutDiff 归零重基线：同身份下 gen 下降 =
// 计数器重置（新请求/抢占重跑）→ 重基线为 (gen, now)，本 tick 不差分；
// 下一 tick 从新基线差分。旧实现在下降 tick 同样跳过（SampleRate cur<prev
// 守卫）——行为一致，机制覆盖（新实现显式重基线，不依赖 SampleRate 守卫）。
func TestR3_GenDropRebaselinesWithoutDiff(t *testing.T) {
	e := NewEngine()
	t0, t1, t2 := testNow, testNow.Add(time.Second), testNow.Add(2*time.Second)
	if _, err := e.OnSlots(diffSlotsBody(1, 1767268700), t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(100), nil), t0); err != nil {
		t.Fatal(err)
	}
	// gen 下降（100 → 50）→ 重基线，不差分。
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(50), nil), t1); err != nil {
		t.Fatal(err)
	}
	assertDecode(t, ringDecodeAt(t, e, 1), nil, "gen drop tick")
	// 新基线 (50, t1) → (150−50)/1s = 100。
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(150), nil), t2); err != nil {
		t.Fatal(err)
	}
	assertDecode(t, ringDecodeAt(t, e, 2), f64(100), "post-rebaseline diff")
}

// TestR3_InstanceChangeInvalidatesBaseline 回退重基线（引擎实例变化）：
// totals.since 移动 → 实例锚变化 → 基线失效，本 tick 不差分并重基线。
// 旧实现会得：无实例守卫，身份（槽位）稳定 → 跨重启差分 (250−100)/1.5s =
// 100 tok/s（把重启前后两个实例的计数器当成同一请求）。新实现：nil，且
// 重启后稳定 tick 恢复差分 100。
func TestR3_InstanceChangeInvalidatesBaseline(t *testing.T) {
	e := NewEngine()
	metricsBody := func(since, gen int) []byte {
		return []byte(fmt.Sprintf(`{
          "engine":{"model":"test-model","commit":"abc123"},
          "live":{"state":"generating","generated":%d,"tok_s":null},
          "requests":[],
          "totals":{"since":%d,"requests":0},
          "started":1767268000
        }`, gen, since))
	}
	t0, t1, t2 := testNow, testNow.Add(1500*time.Millisecond), testNow.Add(3*time.Second)
	if _, err := e.OnSlots(diffSlotsBody(1, 1767268700), t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(metricsBody(1000, 100), t0); err != nil {
		t.Fatal(err)
	}
	// 实例锚移动（since 1000 → 2000）→ 基线失效 → nil。
	if _, _, err := e.OnMetrics(metricsBody(2000, 250), t1); err != nil {
		t.Fatal(err)
	}
	assertDecode(t, ringDecodeAt(t, e, 1), nil, "instance change tick")
	// 新实例稳定 tick：(400−250)/1.5s = 100。
	if _, _, err := e.OnMetrics(metricsBody(2000, 400), t2); err != nil {
		t.Fatal(err)
	}
	assertDecode(t, ringDecodeAt(t, e, 2), f64(100), "post-instance-change diff")
}

// TestR3_RequestSwitchSkipsDiff 请求切换：同一槽位被新请求接管（started
// 变化）→ 身份变化 → 基线失效，过渡 tick 不差分。旧实现在身份变化 tick
// 同样跳过（lastActiveID 比较）——行为一致，机制覆盖（新实现经基线对象
// 整体失效）。
func TestR3_RequestSwitchSkipsDiff(t *testing.T) {
	e := NewEngine()
	t0, t1 := testNow, testNow.Add(1500*time.Millisecond)
	if _, err := e.OnSlots(diffSlotsBody(1, 1767268700), t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(100), nil), t0); err != nil {
		t.Fatal(err)
	}
	// 新请求接管槽位（started +10s）→ 身份变化。
	if _, err := e.OnSlots(diffSlotsBody(1, 1767268710), t1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(10), nil), t1); err != nil {
		t.Fatal(err)
	}
	assertDecode(t, ringDecodeAt(t, e, 1), nil, "request switch tick")
}

// TestR3_IdentityChangeActiveSetGrows 身份变化：活动集从 1 个解码槽位增长
// 到 2 个（并发请求进入）→ 身份串变化 → 基线失效。旧实现同样跳过
// （身份串比较）——机制覆盖。
func TestR3_IdentityChangeActiveSetGrows(t *testing.T) {
	e := NewEngine()
	t0, t1 := testNow, testNow.Add(time.Second)
	if _, err := e.OnSlots(diffSlotsBody(1, 1767268700), t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(100), nil), t0); err != nil {
		t.Fatal(err)
	}
	if _, err := e.OnSlots(diffSlotsBody(2, 1767268700), t1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(200), nil), t1); err != nil {
		t.Fatal(err)
	}
	assertDecode(t, ringDecodeAt(t, e, 1), nil, "active set grew")
}

// ---------------------------------------------------------------------------
// §2 基线对象：Reset / 时钟回拨 / 重复时间戳 / 长间隔 / 热修改
// ---------------------------------------------------------------------------

// TestR3_ResetRebuildsBaseline 采集器重建（Engine.Reset）：基线整体清空；
// 重建后首 tick 不差分，再下一 tick 恢复。旧实现同样清空三字段——机制
// 覆盖（新实现单对象清空，不可能残留半套状态）。
func TestR3_ResetRebuildsBaseline(t *testing.T) {
	e := NewEngine()
	t0, t1 := testNow, testNow.Add(time.Second)
	if _, err := e.OnSlots(diffSlotsBody(1, 1767268700), t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(100), nil), t0); err != nil {
		t.Fatal(err)
	}
	e.Reset()
	if _, err := e.OnSlots(diffSlotsBody(1, 1767268700), t1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(200), nil), t1); err != nil {
		t.Fatal(err)
	}
	assertDecode(t, ringDecodeAt(t, e, 0), nil, "post-reset first tick")
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(300), nil), t1.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	assertDecode(t, ringDecodeAt(t, e, 1), f64(100), "post-reset diff")
}

// TestR3_ClockRewindInvalidates 时钟回拨（now < sampledAt）→ 基线失效，
// 本 tick 不差分并重基线。旧实现：dt < 0 → SampleRate 守卫跳过——行为
// 一致，机制覆盖（新实现显式失效条件）。
func TestR3_ClockRewindInvalidates(t *testing.T) {
	e := NewEngine()
	t0 := testNow
	if _, err := e.OnSlots(diffSlotsBody(1, 1767268700), t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(100), nil), t0); err != nil {
		t.Fatal(err)
	}
	// 回拨 1s → 失效 → nil。
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(200), nil), t0.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	assertDecode(t, ringDecodeAt(t, e, 1), nil, "clock rewind tick")
	// 重基线于回拨时刻 → 正常 tick 恢复差分。
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(400), nil), t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	assertDecode(t, ringDecodeAt(t, e, 2), f64(100), "post-rewind diff") // (400−200)/2s
}

// TestR3_DuplicateTimestampNoDiff 重复时间戳（now == sampledAt，dt = 0）→
// 失效不差分。旧实现：dt = 0 → SampleRate 守卫跳过——行为一致，机制覆盖。
func TestR3_DuplicateTimestampNoDiff(t *testing.T) {
	e := NewEngine()
	t0 := testNow
	if _, err := e.OnSlots(diffSlotsBody(1, 1767268700), t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(100), nil), t0); err != nil {
		t.Fatal(err)
	}
	// 同一时刻重复 tick → dt = 0 → nil。
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(200), nil), t0); err != nil {
		t.Fatal(err)
	}
	assertDecode(t, ringDecodeAt(t, e, 1), nil, "duplicate timestamp")
}

// TestR3_LongGapBeyondContinuityWindow 长时间未采样：两个有效样本间隔
// 超过 max(5×engine 间隔, 15s) → 连续性不可证 → 失效。为隔离连续性规则
// （而非身份过期），注入 8s slots 间隔把身份新鲜窗口放宽到 24s。
// 旧实现会得：无窗口概念，身份（过期前缓存的 activeID）稳定 → (300−100)/
// 20s = 10 tok/s。新实现：nil。
func TestR3_LongGapBeyondContinuityWindow(t *testing.T) {
	e := NewEngine()
	e.SetSlotsInterval(8 * time.Second) // 身份窗口 = max(24s, 4s) = 24s
	t0 := testNow
	if _, err := e.OnSlots(diffSlotsBody(1, 1767268700), t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(100), nil), t0); err != nil {
		t.Fatal(err)
	}
	// +20s：身份仍新鲜（20 ≤ 24），但 20s > 15s 连续性窗口 → 失效。
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(300), nil), t0.Add(20*time.Second)); err != nil {
		t.Fatal(err)
	}
	assertDecode(t, ringDecodeAt(t, e, 1), nil, "gap beyond continuity window")
}

// TestR3_IntervalHotChangeWidensWindow 间隔热修改：SetEngineInterval 注入
// 大间隔 → 连续性窗口随之放宽（5×间隔 > 15s 底限）；SetEngineInterval(0)
// 恢复默认。旧实现无窗口概念（任意间隔都差分）——本测试钉住注入语义。
func TestR3_IntervalHotChangeWidensWindow(t *testing.T) {
	e := NewEngine()
	e.SetSlotsInterval(8 * time.Second)   // 身份窗口 24s
	e.SetEngineInterval(10 * time.Second) // 连续性窗口 = max(50s, 15s) = 50s
	t0 := testNow
	if _, err := e.OnSlots(diffSlotsBody(1, 1767268700), t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(100), nil), t0); err != nil {
		t.Fatal(err)
	}
	// +20s < 50s 窗口 → 差分 (300−100)/20s = 10。
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(300), nil), t0.Add(20*time.Second)); err != nil {
		t.Fatal(err)
	}
	assertDecode(t, ringDecodeAt(t, e, 1), f64(10), "widened window diff")

	// 恢复默认（SetEngineInterval(0) → 1s → 窗口 15s）：同样的 20s 间隔
	// （基线 +20s → +40s）→ 失效（若未恢复，50s 窗口会差分 10）。
	e.SetEngineInterval(0)
	if _, err := e.OnSlots(diffSlotsBody(1, 1767268700), t0.Add(40*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(500), nil), t0.Add(40*time.Second)); err != nil {
		t.Fatal(err)
	}
	assertDecode(t, ringDecodeAt(t, e, 2), nil, "default window restored")
}

// ---------------------------------------------------------------------------
// tok_s 存在→缺失：基线在 tok_s 时代必须跟随计数器样本
// ---------------------------------------------------------------------------

// TestR3_TokSPresentThenAbsentDiffsFromLastBaseline tok_s 存在→缺失：基线
// 生命周期不因 tok_s 在场而停摆——tok_s 消失后，差分对得上**最近一次**
// 有效计数器样本（而非 tok_s 出现前的旧样本）。
// 错误实现（仅在 tok_s 缺失时更新基线）会得：(350−100)/2s = 125。
// 旧实现：lastGenerated 每 tick（generated 存在即）更新 → 碰巧同值 150。
func TestR3_TokSPresentThenAbsentDiffsFromLastBaseline(t *testing.T) {
	e := NewEngine()
	t0, t1, t2 := testNow, testNow.Add(time.Second), testNow.Add(2*time.Second)
	if _, err := e.OnSlots(diffSlotsBody(1, 1767268700), t0); err != nil {
		t.Fatal(err)
	}
	// t0/t1：tok_s 在场（权威）→ decode = tok_s；基线仍推进到最新 gen。
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(100), f64(50)), t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(200), f64(50)), t1); err != nil {
		t.Fatal(err)
	}
	// t2：tok_s 缺失 → 差分对基线 (200, t1)：(350−200)/1s = 150。
	if _, _, err := e.OnMetrics(diffMetricsBody(i64(350), nil), t2); err != nil {
		t.Fatal(err)
	}
	assertDecode(t, ringDecodeAt(t, e, 2), f64(150), "diff from last baseline")
}
