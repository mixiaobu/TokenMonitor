// gaprule_test.go — v1.0.3 契约 §2 环点 gap 规则 + §4 多并发解码槽位判定
// （metrics 包级：环点 decode 的写入权威 = /slots 解码槽位计数 + 新鲜度
// 回退，v1.0.5R2 §2.3）。
//
// 规则回顾（契约 §2，用户实机反馈：空闲时线断掉，不画 0）：
//   - 有活动解码槽位 → 环点 decode = 最新真实采样（live.tok_s 全局聚合）;
//   - 无解码槽位（空闲或仅预填充）→ 环点 decode = nil（gap，图表断线）;
//   - prefill 有值填 prefill;
//   - 旧 case4「在线空闲→0」只作用于 live 状态（KPI），不再写入环；
//     v1.0.5R2 §2.2 起零填充仅「在线确认空闲」触发，generating/queued
//     缺速度一律 nil（→ 前端 —）。
package metrics

import (
	"testing"
	"time"

	"tokenmonitor/internal/model"
)

// TestRingGapRulePrefillOnly 仅预填充（无解码槽位）：环点 decode = nil
// （gap），prefill 有值照填；live decode = 0（在线确认态，KPI 口径）。
func TestRingGapRulePrefillOnly(t *testing.T) {
	e := NewEngine()
	// live.phase 佐证 + tok_s 缺失：state=generating 但仅预填充。
	body := []byte(`{
      "engine":{"model":"test-model","commit":"abc123"},
      "live":{"state":"generating","generated":0,"tok_s":null,"phase":"prefill","prefill_tok_s_mean":5000},
      "requests":[],
      "totals":{"since":1000,"requests":0},
      "started":1767268000
    }`)
	if _, _, err := e.OnMetrics(body, testNow); err != nil {
		t.Fatal(err)
	}
	// /slots 佐证：1 个 prefill 槽位、0 个解码槽位。
	slots := []byte(`[
      {"id":0,"is_processing":true,"state":"prefill","prompt_tokens":2048,"generated":0},
      {"id":1,"is_processing":false,"state":"idle"},
      {"id":2,"is_processing":false,"state":"idle"}
    ]`)
	if _, err := e.OnSlots(slots, testNow); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(body, testNow.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	pts := e.Throughput()
	if len(pts) != 2 {
		t.Fatalf("ring points = %d, want 2", len(pts))
	}
	for i, p := range pts {
		if p.DecodeTokS != nil {
			t.Fatalf("point %d decode = %v, want nil (prefill-only gap rule)", i, *p.DecodeTokS)
		}
		if p.PrefillTokS == nil || *p.PrefillTokS != 5000 {
			t.Fatalf("point %d prefill = %v, want 5000 (prefill 有值填 prefill)", i, p.PrefillTokS)
		}
	}
	lv := e.Live()
	if lv.DecodeTokS != nil {
		t.Fatalf("live decode = %v, want nil (engine 层 state=generating 缺速度 → nil;"+
			"「预填充 → 0」的标签/state 改写在采集器 liveStateLocked)", lv.DecodeTokS)
	}
	// 引擎层 state 仍按 live.state 映射（generating → decoding）；
	// 「标签 预填充」的 state 改写在采集器 liveStateLocked（§5）。
	if lv.State != model.PhaseDecoding {
		t.Fatalf("engine live state = %q, want decoding (标签改写属采集器层)", lv.State)
	}
}

// TestRingGapRuleDecodeSlotsAuthority §4 多并发：A 生成 100 + B 生成 80 +
// C 预填充（live.phase 仍报 "prefill" 的对抗形状）→ 解码槽位计数是权威，
// 全局 decode（引擎 live.tok_s 本即全局聚合 180）不被清空。
func TestRingGapRuleDecodeSlotsAuthority(t *testing.T) {
	e := NewEngine()
	body := []byte(`{
      "engine":{"model":"test-model","commit":"abc123"},
      "live":{"state":"generating","generated":160,"tok_s":180,"phase":"prefill","prefill_tok_s_mean":4000,"queued":1},
      "requests":[],
      "totals":{"since":1000,"requests":0},
      "started":1767268000
    }`)
	if _, _, err := e.OnMetrics(body, testNow); err != nil {
		t.Fatal(err)
	}
	// 槽位列表：2 解码（100+80）+ 1 预填充 → 解码槽位 = 2。
	slots := []byte(`[
      {"id":0,"is_processing":true,"state":"decoding","tok_s":100,"generated":80,"prompt_tokens":100},
      {"id":1,"is_processing":true,"state":"decoding","tok_s":80,"generated":80,"prompt_tokens":80},
      {"id":2,"is_processing":true,"state":"prefill","prompt_tokens":500,"generated":0}
    ]`)
	if _, err := e.OnSlots(slots, testNow); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(body, testNow.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	pts := e.Throughput()
	last := pts[len(pts)-1]
	if last.DecodeTokS == nil || *last.DecodeTokS != 180 {
		t.Fatalf("ring decode = %v, want 180 (解码槽位>0 → 全局聚合不被 phase=prefill 清空)", last.DecodeTokS)
	}
	lv := e.Live()
	if lv.DecodeTokS == nil || *lv.DecodeTokS != 180 {
		t.Fatalf("live decode = %v, want 180", lv.DecodeTokS)
	}
}

// TestDecodeSlotsCountFromSlotsList 解码槽位计数只认 state=decoding 的
// processing 槽位（预填充/排队边缘/残留 idle 槽位不计数）。
func TestDecodeSlotsCountFromSlotsList(t *testing.T) {
	e := NewEngine()
	// is_processing=true + state=idle → PhaseWaiting（排队边缘），不计数。
	slots := []byte(`[
      {"id":0,"is_processing":true,"state":"decoding","tok_s":90},
      {"id":1,"is_processing":true,"state":"prefill","prompt_tokens":100},
      {"id":2,"is_processing":true,"state":"idle"},
      {"id":3,"is_processing":false,"state":"decoding","tok_s":777,"generated":50}
    ]`)
	active, err := e.OnSlots(slots, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if len(active) != 3 {
		t.Fatalf("active = %d, want 3 (残留 idle 槽位丢弃)", len(active))
	}
	// 环点判定：仅 1 个解码槽位 → tok_s 有效采样写入环（非 gap）。
	body := []byte(`{
      "engine":{"model":"test-model","commit":"abc123"},
      "live":{"state":"generating","tok_s":90},
      "requests":[],
      "totals":{"since":1000,"requests":0},
      "started":1767268000
    }`)
	if _, _, err := e.OnMetrics(body, testNow.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	pts := e.Throughput()
	last := pts[len(pts)-1]
	if last.DecodeTokS == nil || *last.DecodeTokS != 90 {
		t.Fatalf("ring decode = %v, want 90 (1 个解码槽位)", last.DecodeTokS)
	}
	// 全部转 idle → 解码槽位 = 0 → 下一 tick 环点 decode = nil（gap）。
	idleSlots := []byte(`[
      {"id":0,"is_processing":false,"state":"idle"},
      {"id":1,"is_processing":false,"state":"idle"},
      {"id":2,"is_processing":false,"state":"idle"}
    ]`)
	if _, err := e.OnSlots(idleSlots, testNow.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	idleBody := []byte(`{
      "engine":{"model":"test-model","commit":"abc123"},
      "live":{"state":"idle","tok_s":0},
      "requests":[],
      "totals":{"since":1000,"requests":0},
      "started":1767268000
    }`)
	if _, _, err := e.OnMetrics(idleBody, testNow.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	pts = e.Throughput()
	last = pts[len(pts)-1]
	if last.DecodeTokS != nil {
		t.Fatalf("ring decode = %v, want nil (0 解码槽位 → gap，即使引擎报 tok_s=0)", *last.DecodeTokS)
	}
	if lv := e.Live(); lv.DecodeTokS == nil || *lv.DecodeTokS != 0 {
		t.Fatalf("live decode = %v, want 0 (case4 只作用 live)", lv.DecodeTokS)
	}
}

// TestRingGapRuleSlotsUnknownFallback /slots 从未成功轮询时，环点 gap 判定
// 回退到引擎 live 自报：generating+phase=decode → 有效；generating+
// phase=prefill / reading / idle → gap。
func TestRingGapRuleSlotsUnknownFallback(t *testing.T) {
	e := NewEngine()
	decodeBody := []byte(`{
      "engine":{"model":"test-model","commit":"abc123"},
      "live":{"state":"generating","tok_s":55,"phase":"decode"},
      "requests":[],
      "totals":{"since":1000,"requests":0},
      "started":1767268000
    }`)
	if _, _, err := e.OnMetrics(decodeBody, testNow); err != nil {
		t.Fatal(err)
	}
	pts := e.Throughput()
	if pts[0].DecodeTokS == nil || *pts[0].DecodeTokS != 55 {
		t.Fatalf("ring decode = %v, want 55 (slots 未知 → live 自报判定)", pts[0].DecodeTokS)
	}
	// Reset 后 phase=prefill 形状 → gap。
	e.Reset()
	prefillBody := []byte(`{
      "engine":{"model":"test-model","commit":"abc123"},
      "live":{"state":"generating","tok_s":null,"phase":"prefill","prefill_tok_s_mean":3000},
      "requests":[],
      "totals":{"since":1000,"requests":0},
      "started":1767268000
    }`)
	if _, _, err := e.OnMetrics(prefillBody, testNow.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	pts = e.Throughput()
	if pts[0].DecodeTokS != nil {
		t.Fatalf("ring decode = %v, want nil (prefill-only fallback gap)", *pts[0].DecodeTokS)
	}
	if pts[0].PrefillTokS == nil || *pts[0].PrefillTokS != 3000 {
		t.Fatalf("ring prefill = %v, want 3000", pts[0].PrefillTokS)
	}
	// v1.0.5R2 §2.2：engine 层 state=generating（phase=prefill 佐证）缺速度
	// → nil；「预填充 → 0」由采集器 liveStateLocked 的 hint 抑制渲染。
	if lv := e.Live(); lv.DecodeTokS != nil {
		t.Fatalf("live decode = %v, want nil (generating 缺速度;预填充 0 属采集器层)", *lv.DecodeTokS)
	}
}

// TestDecodeSlotsFreshness v1.0.5R2 §2.3：槽位计数仅在 slotSampledAt 新鲜
// 窗口（≤ max(3×slots 间隔, 4s)，默认 4s）内权威；过期 → 回退 live 自报。
// 可观测差异形状：tok_s=0 + state=generating——新鲜槽位 0 解码 → 环点
// nil（gap）；过期回退 live（generating 且 phase≠prefill）→ 环点 0。
func TestDecodeSlotsFreshness(t *testing.T) {
	newEngine := func() *Engine {
		e := NewEngine()
		// 0 解码槽位（仅 1 个预填充槽位）：计数权威 = 0。
		slots := []byte(`[{"id":0,"is_processing":true,"state":"prefill","prompt_tokens":100}]`)
		if _, err := e.OnSlots(slots, testNow); err != nil {
			t.Fatal(err)
		}
		return e
	}
	genBody := []byte(`{
       "engine":{"model":"test-model","commit":"abc123"},
       "live":{"state":"generating","tok_s":0},
       "requests":[],
       "totals":{"since":1000,"requests":0},
       "started":1767268000
     }`)
	// 新鲜（+1s ≤ 4s）：槽位计数权威 → 0 解码 → 环点 nil。
	e1 := newEngine()
	if _, _, err := e1.OnMetrics(genBody, testNow.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if pts := e1.Throughput(); pts[0].DecodeTokS != nil {
		t.Fatalf("fresh slots: ring decode = %v, want nil (0 解码槽位权威)", *pts[0].DecodeTokS)
	}
	// 过期（+10s > 4s）：回退 live 自报（generating、phase 缺省）→ 环点 0。
	e2 := newEngine()
	if _, _, err := e2.OnMetrics(genBody, testNow.Add(10*time.Second)); err != nil {
		t.Fatal(err)
	}
	if pts := e2.Throughput(); pts[0].DecodeTokS == nil || *pts[0].DecodeTokS != 0 {
		t.Fatalf("stale slots: ring decode = %v, want 0 (live 自报回退)", pts[0].DecodeTokS)
	}
}

// TestDecodeSlotsSafetyClause v1.0.5R2 §2.3 安全条款：有效 decode 采样
// （>0）存在时活动判定为真——/slots 误报 0 解码不得长期压制曲线。
func TestDecodeSlotsSafetyClause(t *testing.T) {
	e := NewEngine()
	// /slots 误报：0 解码槽位（全部 idle 形状）。
	slots := []byte(`[{"id":0,"is_processing":false,"state":"idle"}]`)
	if _, err := e.OnSlots(slots, testNow); err != nil {
		t.Fatal(err)
	}
	// 引擎真实采样 tok_s=77 > 0 → 活动判定为真。
	body := []byte(`{
       "engine":{"model":"test-model","commit":"abc123"},
       "live":{"state":"generating","tok_s":77},
       "requests":[],
       "totals":{"since":1000,"requests":0},
       "started":1767268000
     }`)
	if _, _, err := e.OnMetrics(body, testNow.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	pts := e.Throughput()
	if pts[0].DecodeTokS == nil || *pts[0].DecodeTokS != 77 {
		t.Fatalf("ring decode = %v, want 77 (decode>0 安全条款压过槽位误报 0)", pts[0].DecodeTokS)
	}
	if lv := e.Live(); lv.DecodeTokS == nil || *lv.DecodeTokS != 77 {
		t.Fatalf("live decode = %v, want 77", lv.DecodeTokS)
	}
}

// TestSlotsFailureKeepsSampledAt v1.0.5R2 §2.3：/slots 失败不更新
// slotSampledAt——失败后新鲜度按上一次成功采样计算。
func TestSlotsFailureKeepsSampledAt(t *testing.T) {
	e := NewEngine()
	// 成功采样 @T：0 解码槽位。
	slots := []byte(`[{"id":0,"is_processing":true,"state":"prefill","prompt_tokens":100}]`)
	if _, err := e.OnSlots(slots, testNow); err != nil {
		t.Fatal(err)
	}
	// 失败采样 @T+3.5s（结构异常）：时刻不得推进。
	if _, err := e.OnSlots([]byte(`[{`), testNow.Add(3500*time.Millisecond)); err == nil {
		t.Fatal("malformed slots must error")
	}
	// metrics @T+4.5s：距上次成功 4.5s > 4s → 过期回退 live（环点 0）。
	// 若失败错误地推进了时刻（距 1s → 新鲜），环点应为 nil——可区分。
	genBody := []byte(`{
       "engine":{"model":"test-model","commit":"abc123"},
       "live":{"state":"generating","tok_s":0},
       "requests":[],
       "totals":{"since":1000,"requests":0},
       "started":1767268000
     }`)
	if _, _, err := e.OnMetrics(genBody, testNow.Add(4500*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	pts := e.Throughput()
	if pts[0].DecodeTokS == nil || *pts[0].DecodeTokS != 0 {
		t.Fatalf("ring decode = %v, want 0 (失败采样未推进时刻 → 过期回退 live)", pts[0].DecodeTokS)
	}
}

// TestSetSlotsIntervalWindow v1.0.5R2 §2.3：新鲜窗口 = max(3×间隔, 4s)。
// 注入 3s 间隔 → 窗口 9s：+8s 的槽位采样仍新鲜（环点 nil，槽位权威）。
func TestSetSlotsIntervalWindow(t *testing.T) {
	e := NewEngine()
	e.SetSlotsInterval(3 * time.Second)
	slots := []byte(`[{"id":0,"is_processing":true,"state":"prefill","prompt_tokens":100}]`)
	if _, err := e.OnSlots(slots, testNow); err != nil {
		t.Fatal(err)
	}
	genBody := []byte(`{
       "engine":{"model":"test-model","commit":"abc123"},
       "live":{"state":"generating","tok_s":0},
       "requests":[],
       "totals":{"since":1000,"requests":0},
       "started":1767268000
     }`)
	if _, _, err := e.OnMetrics(genBody, testNow.Add(8*time.Second)); err != nil {
		t.Fatal(err)
	}
	if pts := e.Throughput(); pts[0].DecodeTokS != nil {
		t.Fatalf("ring decode = %v, want nil (3×3s=9s 窗口内,槽位权威)", *pts[0].DecodeTokS)
	}
	// d<=0 恢复默认窗口（4s）：同一形状 +8s → 过期回退 live → 环点 0。
	e2 := NewEngine()
	e2.SetSlotsInterval(0)
	if _, err := e2.OnSlots(slots, testNow); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e2.OnMetrics(genBody, testNow.Add(8*time.Second)); err != nil {
		t.Fatal(err)
	}
	if pts := e2.Throughput(); pts[0].DecodeTokS == nil || *pts[0].DecodeTokS != 0 {
		t.Fatalf("default window: ring decode = %v, want 0 (4s 窗口外,回退 live)", pts[0].DecodeTokS)
	}
}
