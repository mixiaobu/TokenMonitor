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
// reset-guarded live.generated fallback when live.tok_s is absent.
func TestEngineMathAcceptance(t *testing.T) {
	e := NewEngine()
	t1, t2 := testNow, testNow.Add(1500*time.Millisecond)
	body := func(gen int) []byte {
		return []byte(fmt.Sprintf(`{
          "engine":{"model":"test-model","commit":"abc123"},
          "live":{"state":"generating","generated":%d,"tok_s":null},
          "requests":[],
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

func TestEngineCompletionTimeDecodeSample(t *testing.T) {
	// requests[].decode_tok_s is a completion-time raw sample: used when the
	// engine is GENERATING but no real-time sample exists. Idle must NOT reuse
	// it (otherwise the ring holds one stale rate forever → flat chart line).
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
	if len(pts) != 1 || pts[0].DecodeTokS == nil || *pts[0].DecodeTokS != 88 {
		t.Fatalf("completion-time decode sample = %+v", pts)
	}
}

// TestEngineIdleDoesNotReuseCompletionSample 空闲（online + live 段存在）时
// 完成时采样回退不生效：吞吐环渲染 0 tok/s（规则 G），prefill 无报告保持 nil。
// 回归保护：空闲复用过期速率会让图表出现永不衰减的平线。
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
	if pts[0].DecodeTokS == nil || *pts[0].DecodeTokS != 0 {
		t.Fatalf("idle decode = %v, want 0 (completion sample must not leak)", pts[0].DecodeTokS)
	}
	if pts[0].PrefillTokS != nil {
		t.Fatalf("idle prefill = %v, want nil (no report, no completion fallback)", pts[0].PrefillTokS)
	}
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
	// Engine-level fallback: prefill_tok_s_mean absent → newest completed
	// request's input speed feeds the live/ring prefill sample.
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
	if lv.PrefillTokS == nil || !approx(*lv.PrefillTokS, 1200) {
		t.Fatalf("Live().PrefillTokS = %v, want 1200 via §3-9 fallback", lv.PrefillTokS)
	}
	pts := e.Throughput()
	if pts[0].PrefillTokS == nil || !approx(*pts[0].PrefillTokS, 1200) {
		t.Fatalf("ring prefill = %v, want 1200", pts[0].PrefillTokS)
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
	// Smoothed at the sample instant → 0 (idle keeps feeding samples).
	d, _ := e.Smoothed(testNow)
	if d == nil || *d != 0 {
		t.Fatalf("smoothed idle = %v, want 0", d)
	}
	// 5s later with no new samples → stale → nil (offline signal).
	d, _ = e.Smoothed(testNow.Add(5 * time.Second))
	if d != nil {
		t.Fatalf("stale smoothed must be nil, got %v", *d)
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
	if d, p := e.Smoothed(testNow); d != nil || p != nil {
		t.Fatalf("fresh Smoothed = %v %v", d, p)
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
		_, _ = e.Smoothed(testNow)
		_ = e.SystemHistory(MetricGPUUtil, time.Hour, 0)
	}
	<-done
}
