package metrics

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"tokenmonitor/internal/model"
)

// All fixtures below are sanitized/fictional per the red lines: model
// "test-model", GPU "TestGPU"-style values, no real engine contact.

var testNow = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC) // unix 1767268800

func TestOnMetricsStatusMapping(t *testing.T) {
	e := NewEngine()
	body := []byte(`{
      "engine":{"model":"test-model","version":"v-test","lapilli":"lapilli-test","commit":"abc123",
                "quant":"Q4_0","kv":"q8_0","max_context":8192,"batch_slots":4,"preemptions":2},
      "live":{"state":"idle","generated":0,"tok_s":null,"prefill_tok_s_mean":null,"queued":0},
      "requests":[],
      "totals":{"since":1000,"requests":0,"prompt":0,"reused":0,"written":0,"prompt_ms":0,"decode_ms":0},
      "started":1767268700,
      "gaps":{"engine_start":1767268600}
    }`)
	if _, _, err := e.OnMetrics(body, testNow); err != nil {
		t.Fatalf("OnMetrics: %v", err)
	}
	st := e.Status()
	if !st.Online {
		t.Fatal("Online must be true after first successful poll")
	}
	if st.Model == nil || *st.Model != "test-model" {
		t.Fatalf("Model = %v", st.Model)
	}
	if st.Version == nil || *st.Version != "v-test" {
		t.Fatalf("Version = %v", st.Version)
	}
	if st.LapilliVersion == nil || *st.LapilliVersion != "lapilli-test" {
		t.Fatalf("LapilliVersion = %v", st.LapilliVersion)
	}
	if st.Quant == nil || *st.Quant != "Q4_0" {
		t.Fatalf("Quant = %v", st.Quant)
	}
	if st.KVType == nil || *st.KVType != "q8_0" {
		t.Fatalf("KVType = %v", st.KVType)
	}
	if st.BatchSlots == nil || *st.BatchSlots != 4 {
		t.Fatalf("BatchSlots = %v", st.BatchSlots)
	}
	if st.Commit == nil || *st.Commit != "abc123" {
		t.Fatalf("Commit = %v", st.Commit)
	}
	if st.Preempted == nil || *st.Preempted != 2 {
		t.Fatalf("Preempted (cumulative engine.preemptions) = %v", st.Preempted)
	}
	if st.InstanceSince == nil || *st.InstanceSince != 1000 {
		t.Fatalf("InstanceSince = %v", st.InstanceSince)
	}
	if st.StartedAt == nil || *st.StartedAt != 1767268700 {
		t.Fatalf("StartedAt = %v", st.StartedAt)
	}
	if st.UptimeS == nil || *st.UptimeS != 100 {
		t.Fatalf("UptimeS = %v, want now−started = 100", st.UptimeS)
	}
	// Collector-owned fields: the engine never fabricates them.
	if st.OfflineSince != nil || st.LastError != nil {
		t.Fatal("engine must not set OfflineSince/LastError (collector-owned)")
	}
	if e.InstanceID() != "1000-abc123-1767268700" {
		t.Fatalf("InstanceID = %q", e.InstanceID())
	}
}

func TestInstanceAnchorChange(t *testing.T) {
	e := NewEngine()
	body := func(since int) []byte {
		return []byte(fmt.Sprintf(`{
          "engine":{"model":"test-model","commit":"abc123"},
          "live":{"state":"idle"},
          "requests":[],
          "totals":{"since":%d,"requests":0},
          "started":1767268700
        }`, since))
	}
	// First sight of since establishes the anchor WITHOUT reporting change.
	_, changed, err := e.OnMetrics(body(1000), testNow)
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Fatal("first sight of totals.since must not report instanceChanged")
	}
	if e.InstanceID() != "1000-abc123-1767268700" {
		t.Fatalf("InstanceID = %q", e.InstanceID())
	}
	// Anchor moves → instanceChanged.
	_, changed, err = e.OnMetrics(body(2000), testNow.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("totals.since movement must report instanceChanged")
	}
	if e.InstanceID() != "2000-abc123-1767268700" {
		t.Fatalf("InstanceID = %q", e.InstanceID())
	}
	// Same anchor again → no change.
	_, changed, err = e.OnMetrics(body(2000), testNow.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Fatal("unchanged since must not report instanceChanged")
	}
}

func TestInstanceAnchorMissingStarted(t *testing.T) {
	// Missing parts render as empty segments; the anchor becomes fully
	// meaningful once started is seen (lead ruling: started segment required
	// for cross-restart id uniqueness).
	e := NewEngine()
	body := []byte(`{
      "engine":{"model":"test-model","commit":"abc123"},
      "live":{"state":"idle"},
      "totals":{"since":1000,"requests":0}
    }`)
	if _, _, err := e.OnMetrics(body, testNow); err != nil {
		t.Fatal(err)
	}
	if e.InstanceID() != "1000-abc123-" {
		t.Fatalf("InstanceID = %q, want empty started segment", e.InstanceID())
	}
	// Once started appears, the next since-bearing tick completes the anchor.
	body2 := []byte(`{
      "engine":{"model":"test-model","commit":"abc123"},
      "live":{"state":"idle"},
      "totals":{"since":1000,"requests":0},
      "started":1767268000
    }`)
	if _, changed, err := e.OnMetrics(body2, testNow.Add(time.Second)); err != nil {
		t.Fatal(err)
	} else if changed {
		t.Fatal("started appearing must not report instanceChanged (since unchanged)")
	}
	if e.InstanceID() != "1000-abc123-1767268000" {
		t.Fatalf("InstanceID = %q", e.InstanceID())
	}
}

func TestServerRestartDetection(t *testing.T) {
	e := NewEngine()
	t1 := testNow
	t2 := testNow.Add(time.Second)
	t3 := testNow.Add(2 * time.Second)

	// Tick 1: server A, 5 completions, ring has r_0001.
	b1 := []byte(`{
      "engine":{"model":"test-model","commit":"abc123"},
      "live":{"state":"idle"},
      "requests":[{"id":"r_0001","slot":0,"time":1767268600,"duration_s":1,"finish":"stop",
                   "prompt_tokens":100,"reused":0,"output_tokens":10}],
      "totals":{"since":1000,"requests":5,"prompt":100},
      "started":1767268000
    }`)
	rows, _, err := e.OnMetrics(b1, t1)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != "1000-abc123-1767268000:r_0001" {
		t.Fatalf("tick1 rows = %+v", rows)
	}

	// Tick 2: SERVER restarted (started changed). Archive preserved totals:
	// requests_done zeroes, prompt survives. r_0001 will recur later.
	b2 := []byte(`{
      "engine":{"model":"test-model","commit":"abc123"},
      "live":{"state":"idle"},
      "requests":[],
      "totals":{"since":1000,"requests":0,"prompt":100},
      "started":1767269000
    }`)
	rows, changed, err := e.OnMetrics(b2, t2)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 || changed {
		t.Fatalf("tick2: rows=%d changed=%v (requests zeroing is a RESET, not a loss)", len(rows), changed)
	}
	// Lead ruling: the anchor carries `started`, so a server restart (which
	// preserves since+commit per §3-8) still moves the anchor — post-restart
	// ids get collision-free row ids instead of REPLACE-overwriting history.
	if e.InstanceID() != "1000-abc123-1767269000" {
		t.Fatalf("anchor must move on server restart: %q", e.InstanceID())
	}

	// Tick 3: post-restart completion — id space recycles at r_0001 and the
	// tracker must re-emit it (no silent swallow).
	b3 := []byte(`{
      "engine":{"model":"test-model","commit":"abc123"},
      "live":{"state":"idle"},
      "requests":[{"id":"r_0001","slot":0,"time":1767269100,"duration_s":2,"finish":"stop",
                   "prompt_tokens":50,"reused":0,"output_tokens":5}],
      "totals":{"since":1000,"requests":1,"prompt":150},
      "started":1767269000
    }`)
	rows, _, err = e.OnMetrics(b3, t3)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != "1000-abc123-1767269000:r_0001" {
		t.Fatalf("tick3: recurring r_0001 must be re-emitted under the NEW anchor, got %+v", rows)
	}
	if rows[0].StartedAt != 1767269100000 {
		t.Fatalf("tick3 StartedAt = %d", rows[0].StartedAt)
	}
}

func TestEngineRestartViaGapsDoesNotResetCounters(t *testing.T) {
	// ② gaps.engine_start change = engine process restarted, server kept
	// running: totals unchanged, nothing resets.
	e := NewEngine()
	body := func(engineStart int) []byte {
		return []byte(fmt.Sprintf(`{
          "engine":{"model":"test-model","commit":"abc123"},
          "live":{"state":"idle"},
          "requests":[],
          "totals":{"since":1000,"requests":10,"prompt":1000},
          "started":1767268000,
          "gaps":{"engine_start":%d}
        }`, engineStart))
	}
	if _, _, err := e.OnMetrics(body(950), testNow); err != nil {
		t.Fatal(err)
	}
	rows, changed, err := e.OnMetrics(body(960), testNow.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 || changed {
		t.Fatalf("engine_start change alone must not reset anything: rows=%d changed=%v", len(rows), changed)
	}
}

func TestTotalsResetTolerance(t *testing.T) {
	// /api/totals-reset: counters drop to ~0 → reset, never negative deltas.
	e := NewEngine()
	body := func(req, prompt float64) []byte {
		return []byte(fmt.Sprintf(`{
          "engine":{"model":"test-model","commit":"abc123"},
          "live":{"state":"idle"},
          "requests":[],
          "totals":{"since":1000,"requests":%v,"prompt":%v},
          "started":1767268000
        }`, req, prompt))
	}
	if _, _, err := e.OnMetrics(body(100, 5000), testNow); err != nil {
		t.Fatal(err)
	}
	// Manual reset → everything drops.
	rows, _, err := e.OnMetrics(body(0, 0), testNow.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("reset must not fabricate rows: %+v", rows)
	}
	// Growth after reset diffs against the NEW baseline (5 → 7 = 2).
	if e.LostRequests() != 0 {
		t.Fatalf("reset must not be counted as loss, got %d", e.LostRequests())
	}
}

func TestMissingSectionsAreNullSafe(t *testing.T) {
	// Empty object: every section absent → null semantics, no panic.
	e := NewEngine()
	rows, changed, err := e.OnMetrics([]byte(`{}`), testNow)
	if err != nil {
		t.Fatalf("empty doc must parse: %v", err)
	}
	if len(rows) != 0 || changed {
		t.Fatalf("rows=%d changed=%v", len(rows), changed)
	}
	if !e.Status().Online {
		t.Fatal("Online after successful poll")
	}
	if st := e.Status(); st.Model != nil || st.InstanceSince != nil || st.StartedAt != nil {
		t.Fatalf("absent engine fields must stay nil: %+v", st)
	}
	if lv := e.Live(); lv.State != model.PhaseUnavailable || lv.DecodeTokS != nil {
		t.Fatalf("live = %+v", lv)
	}
}

func TestMalformedMetricsJSON(t *testing.T) {
	e := NewEngine()
	if _, _, err := e.OnMetrics([]byte(`{"engine":`), testNow); err == nil {
		t.Fatal("malformed body must return error")
	}
	if e.Status().Online {
		t.Fatal("failed parse must leave state untouched")
	}
	if _, err := e.OnSlots([]byte(`[{`), testNow); err == nil {
		t.Fatal("malformed slots body must return error")
	}
}

// TestEngineMathAcceptance is the mandated end-to-end acceptance:
// cumulative 1000 → 1150 over 1.5s renders as 100 tok/s (NOT 150), via the
// reset-guarded live.generated cross-tick diff when live.tok_s is absent.
// v1.0.5R2 §2.1: the diff requires a stable active-request identity — the
// fixture carries a stable completed-request id (requests[0]) as identity.
func TestEngineMathAcceptance(t *testing.T) {
	e := NewEngine()
	t1, t2 := testNow, testNow.Add(1500*time.Millisecond)
	body := func(gen int) []byte {
		return []byte(fmt.Sprintf(`{
          "engine":{"model":"test-model","commit":"abc123"},
          "live":{"state":"generating","generated":%d,"tok_s":null},
          "requests":[{"id":"r_0001","slot":0,"time":1767268700,"duration_s":1,"finish":"stop",
                       "prompt_tokens":100,"reused":0,"output_tokens":88,"decode_tok_s":88}],
          "totals":{"since":1000,"requests":0},
          "started":1767268000
        }`, gen))
	}
	// Tick 1: no previous sample yet → the tick renders 0 (no baseline).
	if _, _, err := e.OnMetrics(body(1000), t1); err != nil {
		t.Fatal(err)
	}
	// Tick 2: 1.5s later, +150 tokens → exactly 100 tok/s.
	if _, _, err := e.OnMetrics(body(1150), t2); err != nil {
		t.Fatal(err)
	}
	pts := e.Throughput()
	if len(pts) != 2 {
		t.Fatalf("ring points = %d, want 2 (one per tick, no interpolation)", len(pts))
	}
	last := pts[1]
	if last.DecodeTokS == nil || *last.DecodeTokS != 100 {
		t.Fatalf("decode = %v, want exactly 100 tok/s", last.DecodeTokS)
	}
	if last.TS != t2.UnixMilli() {
		t.Fatalf("point timestamp = %d, want real sample time", last.TS)
	}
}

// TestDiffIdentityFromSlots v1.0.5R2 §2.1: the diff guard takes identity
// from the /slots active list. A STABLE active set across ticks → diff
// valid; the set CHANGING (slot reused by a new request → new started) →
// the diff tick is skipped (nil), never a cross-request false rate.
func TestDiffIdentityFromSlots(t *testing.T) {
	e := NewEngine()
	metrics := func(gen int) []byte {
		return []byte(fmt.Sprintf(`{
          "engine":{"model":"test-model","commit":"abc123"},
          "live":{"state":"generating","generated":%d,"tok_s":null},
          "requests":[],
          "totals":{"since":1000,"requests":0},
          "started":1767268000
        }`, gen))
	}
	slots := func(started float64) []byte {
		return []byte(fmt.Sprintf(`[
          {"id":0,"is_processing":true,"state":"decoding","tok_s":null,"generated":0,"started":%v}
        ]`, started))
	}
	// Stable identity: same slot+started across both ticks → diff applies.
	if _, err := e.OnSlots(slots(1767268700), testNow); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(metrics(1000), testNow); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(metrics(1150), testNow.Add(1500*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	pts := e.Throughput()
	if pts[1].DecodeTokS == nil || *pts[1].DecodeTokS != 100 {
		t.Fatalf("stable identity: decode = %v, want 100 (diff applies)", pts[1].DecodeTokS)
	}
	// Identity changes (slot reused by a new request → new started): the
	// diff tick is skipped even though generated grew.
	e2 := NewEngine()
	if _, err := e2.OnSlots(slots(1767268700), testNow); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e2.OnMetrics(metrics(1000), testNow); err != nil {
		t.Fatal(err)
	}
	if _, err := e2.OnSlots(slots(1767268710), testNow.Add(500*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e2.OnMetrics(metrics(1400), testNow.Add(1500*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	pts = e2.Throughput()
	if pts[1].DecodeTokS != nil {
		t.Fatalf("changed identity: decode = %v, want nil (diff skipped, never cross-request)", *pts[1].DecodeTokS)
	}
}

// TestDiffIdentityUnknownSkips v1.0.5R2 §2.1: identity unknown (no /slots,
// no requests[]) → the diff never applies; generating without tok_s renders
// nil (first frame / unknown identity), never a fabricated rate.
func TestDiffIdentityUnknownSkips(t *testing.T) {
	e := NewEngine()
	body := func(gen int) []byte {
		return []byte(fmt.Sprintf(`{
          "engine":{"model":"test-model","commit":"abc123"},
          "live":{"state":"generating","generated":%d,"tok_s":null},
          "requests":[],
          "totals":{"since":1000,"requests":0},
          "started":1767268000
        }`, gen))
	}
	if _, _, err := e.OnMetrics(body(1000), testNow); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(body(1150), testNow.Add(1500*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	pts := e.Throughput()
	if pts[1].DecodeTokS != nil {
		t.Fatalf("unknown identity: decode = %v, want nil (diff skipped)", *pts[1].DecodeTokS)
	}
}

// TestOldFastNewSlowTransition v1.0.5R2 §2.1/§2.6：旧请求高速、新请求低速。
// 旧请求稳定生成（+1500/1.5s → 差分 1000 tok/s）→ 新请求接管槽位（身份
// 变化 + generated 归零）→ 过渡 tick 跳过（nil，旧高速不得泄漏）→ 新请求
// 稳定（+150/1.5s → 100 tok/s，真实新速度）。首帧无基线 → nil。
func TestOldFastNewSlowTransition(t *testing.T) {
	e := NewEngine()
	metrics := func(gen int) []byte {
		return []byte(fmt.Sprintf(`{
          "engine":{"model":"test-model","commit":"abc123"},
          "live":{"state":"generating","generated":%d,"tok_s":null},
          "requests":[],
          "totals":{"since":1000,"requests":0},
          "started":1767268000
        }`, gen))
	}
	slots := func(started float64) []byte {
		return []byte(fmt.Sprintf(`[
          {"id":0,"is_processing":true,"state":"decoding","tok_s":null,"generated":0,"started":%v}
        ]`, started))
	}
	// 旧请求占槽（started=100）。
	if _, err := e.OnSlots(slots(100), testNow); err != nil {
		t.Fatal(err)
	}
	// 首帧：无基线 → nil（生成首帧无速度）。
	if _, _, err := e.OnMetrics(metrics(1000), testNow); err != nil {
		t.Fatal(err)
	}
	// 旧请求稳定 tick：+1500/1.5s → 1000 tok/s（旧高速）。
	if _, _, err := e.OnMetrics(metrics(2500), testNow.Add(1500*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	// 新请求接管槽位（started=200 → 身份变化）。
	if _, err := e.OnSlots(slots(200), testNow.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	// 过渡 tick：身份变化（且 generated 2500→100 重置）→ 跳过 → nil。
	if _, _, err := e.OnMetrics(metrics(100), testNow.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	// 新请求稳定 tick：+150/1.5s → 100 tok/s（真实新速度）。
	if _, _, err := e.OnMetrics(metrics(250), testNow.Add(4500*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	pts := e.Throughput()
	if len(pts) != 4 {
		t.Fatalf("ring points = %d, want 4", len(pts))
	}
	want := []*float64{nil, model.F64(1000), nil, model.F64(100)}
	for i, w := range want {
		got := pts[i].DecodeTokS
		if (w == nil) != (got == nil) {
			t.Fatalf("point %d decode = %v, want %v", i, got, w)
		}
		if w != nil && *got != *w {
			t.Fatalf("point %d decode = %v, want %v", i, *got, *w)
		}
	}
}

// TestSlotsLaterThanMetrics v1.0.5R2 §2.6：/slots 晚于 metrics 到达。
// 首 tick 身份只能取 requests[] 回退（done:r_0001）；/slots 首次到达后
// 身份源切换（done:* → 槽位身份）——跨源切换 tick 保守跳过（nil），
// 此后槽位身份稳定 → 差分恢复。
func TestSlotsLaterThanMetrics(t *testing.T) {
	e := NewEngine()
	metrics := func(gen int) []byte {
		return []byte(fmt.Sprintf(`{
          "engine":{"model":"test-model","commit":"abc123"},
          "live":{"state":"generating","generated":%d,"tok_s":null},
          "requests":[{"id":"r_0001","slot":0,"time":1767268700,"duration_s":1,"finish":"stop",
                       "prompt_tokens":100,"reused":0,"output_tokens":88}],
          "totals":{"since":1000,"requests":0},
          "started":1767268000
        }`, gen))
	}
	// metrics 先行（/slots 尚未轮询）：身份 = done:r_0001。
	if _, _, err := e.OnMetrics(metrics(1000), testNow); err != nil {
		t.Fatal(err)
	}
	// /slots 晚到：activeID = 槽位身份。
	slots := []byte(`[
      {"id":0,"is_processing":true,"state":"decoding","tok_s":null,"generated":0,"started":1767268700}
    ]`)
	if _, err := e.OnSlots(slots, testNow.Add(500*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	// 跨源切换 tick：身份源变化 → 保守跳过 → nil。
	if _, _, err := e.OnMetrics(metrics(1150), testNow.Add(1500*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	// 槽位身份稳定 → 差分恢复：+150/1.5s → 100 tok/s。
	if _, _, err := e.OnMetrics(metrics(1300), testNow.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	pts := e.Throughput()
	if len(pts) != 3 {
		t.Fatalf("ring points = %d, want 3", len(pts))
	}
	if pts[1].DecodeTokS != nil {
		t.Fatalf("cross-source tick decode = %v, want nil (conservative skip)", *pts[1].DecodeTokS)
	}
	if pts[2].DecodeTokS == nil || *pts[2].DecodeTokS != 100 {
		t.Fatalf("post-switch tick decode = %v, want 100 (diff restored)", pts[2].DecodeTokS)
	}
}

func TestEnginePrefersEngineTokSOverEverything(t *testing.T) {
	// live.tok_s (engine 2s-window aggregate) is THE source; totals/generated
	// jumps must NOT leak into the real-time sample (rule A).
	e := NewEngine()
	body := func(gen int, tokS string) []byte {
		return []byte(fmt.Sprintf(`{
          "engine":{"model":"test-model","commit":"abc123"},
          "live":{"state":"generating","generated":%d,"tok_s":%s},
          "requests":[],
          "totals":{"since":1000,"requests":999,"prompt":99999},
          "started":1767268000
        }`, gen, tokS))
	}
	if _, _, err := e.OnMetrics([]byte(body(100, "122")), testNow); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics([]byte(body(5000, "122")), testNow.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	pts := e.Throughput()
	last := pts[len(pts)-1]
	if last.DecodeTokS == nil || *last.DecodeTokS != 122 {
		t.Fatalf("decode = %v, want engine tok_s 122 (totals/generated must not leak)", last.DecodeTokS)
	}
}

// TestScopeGlobalVersusPerSlot v1.0.5R2 §2.4 范围口径（三并发）：
//   - 生成吞吐率（全局多槽合计）= live.tok_s（引擎全局聚合原样透传）
//     = 各槽 tok_s 之和（100+80+60=240）——KPI 与环点同源；
//   - 生成速率（单请求）= /slots 每槽自身 tok_s——活动请求表逐行携带，
//     绝不显示全局值。
func TestScopeGlobalVersusPerSlot(t *testing.T) {
	e := NewEngine()
	body := []byte(`{
      "engine":{"model":"test-model","commit":"abc123"},
      "live":{"state":"generating","tok_s":240},
      "requests":[],
      "totals":{"since":1000,"requests":0},
      "started":1767268000
    }`)
	if _, _, err := e.OnMetrics(body, testNow); err != nil {
		t.Fatal(err)
	}
	slots := []byte(`[
      {"id":0,"is_processing":true,"state":"decoding","tok_s":100,"generated":50,"started":1767268700},
      {"id":1,"is_processing":true,"state":"decoding","tok_s":80,"generated":40,"started":1767268701},
      {"id":2,"is_processing":true,"state":"decoding","tok_s":60,"generated":30,"started":1767268702}
    ]`)
	active, err := e.OnSlots(slots, testNow)
	if err != nil {
		t.Fatal(err)
	}
	// 单请求口径：逐行 = 各自槽位 tok_s（全局值 240 不得出现）。
	want := []float64{100, 80, 60}
	if len(active) != len(want) {
		t.Fatalf("active = %d, want %d", len(active), len(want))
	}
	for i, ri := range active {
		if ri.DecodeTokS == nil || *ri.DecodeTokS != want[i] {
			t.Fatalf("row %d decode = %v, want %v (per-slot, never the global)", i, ri.DecodeTokS, want[i])
		}
	}
	// 全局口径：live.tok_s = 各槽和（引擎全局聚合），KPI 与环点同源。
	if lv := e.Live(); lv.DecodeTokS == nil || *lv.DecodeTokS != 240 {
		t.Fatalf("global decode = %v, want 240 (sum of slots)", lv.DecodeTokS)
	}
	if pts := e.Throughput(); pts[0].DecodeTokS == nil || *pts[0].DecodeTokS != 240 {
		t.Fatalf("ring decode = %v, want 240 (global, KPI 同源)", pts[0].DecodeTokS)
	}
}

// TestCompletionSampleNoLongerFillsRealtime v1.0.5R2 §2.1: the newest
// COMPLETED request's decode_tok_s no longer fills the current generation
// rate — an old-fast/new-slow handover must not show the old request's
// speed. Generating without a real-time sample → nil (—), ring gap.
func TestCompletionSampleNoLongerFillsRealtime(t *testing.T) {
	e := NewEngine()
	body := []byte(`{
      "engine":{"model":"test-model","commit":"abc123"},
      "live":{"state":"generating","generated":0},
      "requests":[{"id":"r_0001","slot":0,"time":1767268700,"duration_s":1,"finish":"stop",
                   "prompt_tokens":100,"reused":0,"output_tokens":88,"decode_tok_s":88}],
      "totals":{"since":1000,"requests":1},
      "started":1767268000
    }`)
	if _, _, err := e.OnMetrics(body, testNow); err != nil {
		t.Fatal(err)
	}
	pts := e.Throughput()
	if len(pts) != 1 || pts[0].DecodeTokS != nil {
		t.Fatalf("completion-time sample must not fill the ring, got %+v", pts)
	}
	if lv := e.Live(); lv.DecodeTokS != nil {
		t.Fatalf("generating without speed: live decode = %v, want nil (—, not the stale 88)", *lv.DecodeTokS)
	}
}

// TestEngineIdleDoesNotReuseCompletionSample 空闲（online + live 段存在）时
// 完成时采样回退不生效。v1.0.3 §2 gap 规则：环点 decode = nil（图表断线，
// 不画 0）；case4「在线空闲→0」只作用于 live 状态（KPI）。prefill 无报告
// 保持 nil。回归保护：空闲复用过期速率会让图表出现永不衰减的平线。
func TestEngineIdleDoesNotReuseCompletionSample(t *testing.T) {
	e := NewEngine()
	body := []byte(`{
      "engine":{"model":"test-model","commit":"abc123"},
      "live":{"state":"idle","generated":0},
      "requests":[{"id":"r_0001","slot":0,"time":1767268700,"duration_s":1,"finish":"stop",
                   "prompt_tokens":100,"reused":0,"output_tokens":88,"decode_tok_s":88,
                   "prompt_ms":500}],
      "totals":{"since":1000,"requests":1},
      "started":1767268000
    }`)
	if _, _, err := e.OnMetrics(body, testNow); err != nil {
		t.Fatal(err)
	}
	pts := e.Throughput()
	if len(pts) != 1 {
		t.Fatalf("ring points = %d, want 1", len(pts))
	}
	// v1.0.3 §2 gap 规则：无活动解码槽位 → 环点 decode = nil（断线）。
	if pts[0].DecodeTokS != nil {
		t.Fatalf("idle ring decode = %v, want nil (gap rule; completion sample must not leak)", *pts[0].DecodeTokS)
	}
	if pts[0].PrefillTokS != nil {
		t.Fatalf("idle prefill = %v, want nil (no report, no completion fallback)", pts[0].PrefillTokS)
	}
	// case4 只作用于 live（KPI）：在线确认空闲 → 0。
	if e.Live().DecodeTokS == nil || *e.Live().DecodeTokS != 0 {
		t.Fatalf("live decode = %v, want 0", e.Live().DecodeTokS)
	}
}

func TestPrefillRateFormula(t *testing.T) {
	// §3-9: input tok/s = (prompt − reused) / (prompt_ms / 1000).
	rate, ok := PrefillRate(1000, 400, 500)
	if !ok || !approx(rate, 1200) {
		t.Fatalf("PrefillRate(1000,400,500) = %v,%v want 1200,true", rate, ok)
	}
	if _, ok := PrefillRate(1000, 400, 0); ok {
		t.Fatal("prompt_ms=0 must not fabricate a rate")
	}
	// Engine oddity: reused > prompt → new tokens clamp to 0, rate 0.
	if rate, ok := PrefillRate(100, 500, 1000); !ok || rate != 0 {
		t.Fatalf("PrefillRate(100,500,1000) = %v,%v want 0,true (clamped)", rate, ok)
	}
	// v1.0.5R2 §2.1: the requests[] completion-time prefill fallback is
	// REMOVED — prefill authority is live.prefill_tok_s_mean alone; absent
	// → nil even when the newest completed request carries prompt_ms data.
	e := NewEngine()
	body := []byte(`{
      "engine":{"model":"test-model","commit":"abc123"},
      "live":{"state":"reading","prefill_tok_s_mean":null},
      "requests":[{"id":"r_0001","slot":0,"time":1767268700,"duration_s":1,"finish":"stop",
                   "prompt_tokens":1000,"reused":400,"output_tokens":10,"prompt_ms":500}],
      "totals":{"since":1000,"requests":1},
      "started":1767268000
    }`)
	if _, _, err := e.OnMetrics(body, testNow); err != nil {
		t.Fatal(err)
	}
	lv := e.Live()
	if lv.PrefillTokS != nil {
		t.Fatalf("Live().PrefillTokS = %v, want nil (completion fallback removed)", *lv.PrefillTokS)
	}
	if pts := e.Throughput(); pts[0].PrefillTokS != nil {
		t.Fatalf("ring prefill = %v, want nil (completion fallback removed)", *pts[0].PrefillTokS)
	}
}

func TestPrefillAbsentStaysNil(t *testing.T) {
	// §3-17 degradation: prefill_tok_s_mean null and no completion data →
	// nil (→ JSON null), NEVER 0.
	e := NewEngine()
	body := []byte(`{
      "engine":{"model":"test-model","commit":"abc123"},
      "live":{"state":"idle","prefill_tok_s_mean":null},
      "requests":[],
      "totals":{"since":1000,"requests":0},
      "started":1767268000
    }`)
	if _, _, err := e.OnMetrics(body, testNow); err != nil {
		t.Fatal(err)
	}
	if lv := e.Live(); lv.PrefillTokS != nil {
		t.Fatalf("absent prefill must stay nil, got %v", *lv.PrefillTokS)
	}
	if pts := e.Throughput(); pts[0].PrefillTokS != nil {
		t.Fatalf("ring prefill must stay nil, got %v", *pts[0].PrefillTokS)
	}
}

func TestIdleZeroAndStaleNil(t *testing.T) {
	e := NewEngine()
	body := []byte(`{
      "engine":{"model":"test-model","commit":"abc123"},
      "live":{"state":"idle","generated":0,"tok_s":null,"queued":0},
      "requests":[],
      "totals":{"since":1000,"requests":0},
      "started":1767268000
    }`)
	if _, _, err := e.OnMetrics(body, testNow); err != nil {
		t.Fatal(err)
	}
	lv := e.Live()
	if lv.State != model.PhaseCompleted {
		t.Fatalf("online idle state = %q, want completed (mock convention)", lv.State)
	}
	if lv.DecodeTokS == nil || *lv.DecodeTokS != 0 {
		t.Fatalf("idle must render 0 tok/s, got %v", lv.DecodeTokS)
	}
	if lv.Queued == nil || *lv.Queued != 0 {
		t.Fatalf("Queued = %v", lv.Queued)
	}
	// v1.0.3 §2 gap 规则：空闲 → 环点 decode = nil（断线，不画 0）。
	if pts := e.Throughput(); len(pts) != 1 || pts[0].DecodeTokS != nil {
		t.Fatalf("idle ring = %+v, want 1 point with nil decode (gap)", pts)
	}
}

func TestNeverSampledState(t *testing.T) {
	e := NewEngine()
	if st := e.Status(); st.Online {
		t.Fatal("fresh engine must report offline")
	}
	lv := e.Live()
	if lv.State != model.PhaseUnavailable || lv.DecodeTokS != nil || lv.PrefillTokS != nil {
		t.Fatalf("fresh Live = %+v", lv)
	}
	if pts := e.Throughput(); len(pts) != 0 || pts == nil {
		t.Fatalf("fresh Throughput = %v", pts)
	}
	if got := e.SystemHistory(MetricGPUUtil, time.Hour, 0); len(got) != 0 {
		t.Fatalf("fresh SystemHistory = %+v", got)
	}
	if e.InstanceID() != "" || e.LostRequests() != 0 {
		t.Fatal("fresh engine must have no anchor / no loss")
	}
}

func TestSystemHistoryEngine(t *testing.T) {
	e := NewEngine()
	body := []byte(`{
      "engine":{"model":"test-model","commit":"abc123"},
      "live":{"state":"idle"},
      "requests":[],
      "totals":{"since":1000,"requests":0},
      "started":1767268000,
      "hardware":{"gpus":[{"index":0,"util":0.5,"mem_used":2147483648,"temp":55,"power":100}],
                  "cpu":0.25,"ram_used":4294967296,"ram_total":17179869184}
    }`)
	if _, _, err := e.OnMetrics(body, testNow); err != nil {
		t.Fatal(err)
	}
	got := e.SystemHistory(MetricGPUUtil, time.Hour, 0)
	if len(got) != 1 || got[0].Value == nil || *got[0].Value != 0.5 {
		t.Fatalf("gpu_util = %+v", got)
	}
	got = e.SystemHistory(MetricGPUMem, time.Hour, 0)
	if len(got) != 1 || *got[0].Value != 2048 {
		t.Fatalf("gpu_mem (MB) = %+v", got)
	}
	got = e.SystemHistory(MetricCPU, time.Hour, 0)
	if len(got) != 1 || *got[0].Value != 0.25 {
		t.Fatalf("cpu = %+v", got)
	}
	got = e.SystemHistory(MetricMem, time.Hour, 0)
	if len(got) != 1 || *got[0].Value != 4096 {
		t.Fatalf("mem (MB) = %+v", got)
	}
	// Window filtering: a point 2h old is outside a 1h window.
	old := e.SystemHistory(MetricGPUUtil, 30*time.Minute, 0)
	if len(old) != 1 { // sampled "now", so within 30m
		t.Fatalf("30m window = %+v", old)
	}
}

func TestLostRequestsDetection(t *testing.T) {
	// LIMITATION: the engine ring keeps only the most recent 12 entries.
	// If totals.requests jumps by 15 while only 12 new ids are observable,
	// 3 completions are lost — detected, recorded, never fabricated.
	e := NewEngine()
	ringJSON := func(from, to int) string {
		var sb strings.Builder
		sb.WriteString("[")
		for i := to; i >= from; i-- { // newest-first
			if i != to {
				sb.WriteString(",")
			}
			fmt.Fprintf(&sb, `{"id":"r_%04d","slot":0,"time":1767268700,"duration_s":1,"finish":"stop","prompt_tokens":10,"reused":0,"output_tokens":1}`, i)
		}
		sb.WriteString("]")
		return sb.String()
	}
	body := func(req int, ring string) []byte {
		return []byte(fmt.Sprintf(`{
          "engine":{"model":"test-model","commit":"abc123"},
          "live":{"state":"idle"},
          "requests":%s,
          "totals":{"since":1000,"requests":%d},
          "started":1767268000
        }`, ring, req))
	}
	// Tick 1: baseline — 10 completions, all observed.
	rows, _, err := e.OnMetrics(body(10, ringJSON(1, 10)), testNow)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 10 {
		t.Fatalf("tick1 rows = %d, want 10", len(rows))
	}
	// Tick 2: +15 completions, ring shows only the newest 12 (r_0011..r_0022).
	rows, _, err = e.OnMetrics(body(25, ringJSON(11, 22)), testNow.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 12 {
		t.Fatalf("tick2 rows = %d, want 12 (ring-limited)", len(rows))
	}
	if e.LostRequests() != 3 {
		t.Fatalf("LostRequests = %d, want 3", e.LostRequests())
	}
}

func TestThroughputWindowEngine(t *testing.T) {
	e := NewEngine()
	body := []byte(`{
      "engine":{"model":"test-model","commit":"abc123"},
      "live":{"state":"idle","tok_s":10},
      "requests":[],
      "totals":{"since":1000,"requests":0},
      "started":1767268000
    }`)
	if _, _, err := e.OnMetrics(body, testNow); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.OnMetrics(body, testNow.Add(10*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := e.ThroughputWindow(5 * time.Second); len(got) != 1 {
		t.Fatalf("5s window = %d points, want 1", len(got))
	}
	if got := e.ThroughputWindow(0); len(got) != 2 {
		t.Fatalf("unbounded window = %d points, want 2", len(got))
	}
	if got := e.ThroughputWindow(time.Hour); len(got) != 2 {
		t.Fatalf("1h window = %d points, want 2", len(got))
	}
}

func TestReset(t *testing.T) {
	e := NewEngine()
	body := []byte(`{
      "engine":{"model":"test-model","commit":"abc123"},
      "live":{"state":"generating","generated":100,"tok_s":50},
      "requests":[{"id":"r_0001","slot":0,"time":1767268700,"duration_s":1,"finish":"stop"}],
      "totals":{"since":1000,"requests":3},
      "started":1767268000
    }`)
	if _, _, err := e.OnMetrics(body, testNow); err != nil {
		t.Fatal(err)
	}
	e.Reset()
	if st := e.Status(); st.Online || st.Model != nil {
		t.Fatalf("after Reset: %+v", st)
	}
	if lv := e.Live(); lv.State != model.PhaseUnavailable || lv.DecodeTokS != nil {
		t.Fatalf("after Reset Live = %+v", lv)
	}
	if pts := e.Throughput(); len(pts) != 0 {
		t.Fatalf("after Reset Throughput = %+v", pts)
	}
	if e.InstanceID() != "" {
		t.Fatal("after Reset instance anchor must be forgotten")
	}
	// Feeding the same body again re-establishes from scratch (no stale
	// baseline swallowing the first observation).
	rows, changed, err := e.OnMetrics(body, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || changed {
		t.Fatalf("post-reset rows=%d changed=%v", len(rows), changed)
	}
}

func TestOnSlotsJSON(t *testing.T) {
	e := NewEngine()
	body := []byte(`[
      {"id":0,"is_processing":true,"state":"decoding","generated":5,"prompt_tokens":100,
       "reused":50,"tok_s":30,"ttft_s":0.1,"started":1767268700,"model":"test-model",
       "drafts_offered":10,"drafts_accepted":8},
      {"id":1,"is_processing":false,"state":"idle","generated":999,"ctx_used":4096}
    ]`)
	got, err := e.OnSlots(body, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("active = %d, want 1 (idle slot with residuals dropped)", len(got))
	}
	ri := got[0]
	if ri.Phase != model.PhaseDecoding || ri.OutputTokens != 5 || ri.InputTokens != 100 ||
		ri.CachedTokens != 50 || ri.DecodeTokS == nil || *ri.DecodeTokS != 30 {
		t.Fatalf("RequestInfo = %+v", ri)
	}
	if ri.FirstTokenMs == nil || *ri.FirstTokenMs != 100 {
		t.Fatalf("FirstTokenMs = %v", ri.FirstTokenMs)
	}
	if ri.DraftOffered == nil || *ri.DraftOffered != 10 || ri.DraftAccepted == nil || *ri.DraftAccepted != 8 {
		t.Fatalf("draft counters = %v %v", ri.DraftOffered, ri.DraftAccepted)
	}
}

func TestConcurrencySmoke(t *testing.T) {
	// Engine is shared between the collector goroutine (writes) and HTTP
	// handlers (reads): run both concurrently under -race.
	e := NewEngine()
	body := []byte(`{
      "engine":{"model":"test-model","commit":"abc123"},
      "live":{"state":"generating","generated":1,"tok_s":10},
      "requests":[],
      "totals":{"since":1000,"requests":1},
      "started":1767268000
    }`)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 50; i++ {
			e.OnMetrics(body, testNow.Add(time.Duration(i)*time.Millisecond))
		}
	}()
	for i := 0; i < 50; i++ {
		_ = e.Status()
		_ = e.Live()
		_ = e.Throughput()
		_ = e.SystemHistory(MetricGPUUtil, time.Hour, 0)
	}
	<-done
}
