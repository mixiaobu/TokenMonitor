// collector_anomaly_test.go — Agent F: the freeze §19 abnormal-scenario suite
// (task book §19, 35+ assertion cases) driven by MockProvider + a fake
// SysProvider. Every case asserts observable collector behavior: nil-vs-value
// pointers, status.*_ok flags, ring contents, emit events. No NVML, no real
// hardware, no Basalt — fully deterministic.
//
// Scenario → test mapping (numbering follows the task book §19 list):
//
//	1  NVML init failure        → TestNVMLInitFailureNoGPUsButSystemHealthy
//	2  NVML init denied         → TestNVMLInitDeniedErrNoPermission
//	3  single-GPU Sample error  → TestSampleErrorIsolatesSingleGPU (+NeverZeroFill)
//	4  single-GPU StaticInfo    → TestStaticInfoErrorKeepsEntry (+UnaddressableHistory)
//	5  GPU disappear/reappear   → TestGPUDisappearStopsCurveNoShift / TestGPUReappearResumesCurve
//	6  missing sensors          → TestMissingSensorsNeverZeroFilled (+HistoryGapMarker)
//	7  temperature boundaries   → TestTemperatureBoundaryValuesPassThrough
//	8  CPU/mem failure split    → TestCPUPercentErrorIsolatesMemory / TestMemErrorIsolatesCPU / TestCPUInfoErrorFallsBackAndFlags
//	9  memory >128GB            → TestMemoryAbove128GBNoTruncation / TestDisplayMBAndCapacityPctLargeValues
//	10 processor groups         → TestProcessorGroupIdentityFlowsToStatus
//	11 interval hot update      → TestIntervalHotSwapAppliesNextTick / TestIntervalHotSwapKeepsHistoryAndGoroutine
//	12 Reinit re-detection      → TestReinitKeepsHistoryRing / TestReinitRefreshesIdentity / TestReinitWhileNVMLDown
//	13 reconnect (REST refill)  → TestHistoryQueryableAfterIdleGap
//	14 engine offline           → TestHardwareSamplingIndependentOfEngine
//	15 multi-client SSE         → hub_sse_test.go (TestHubPublishEventFanOut / TestHubDelegatesToHardwareSource)
//	16 multi-GPU identity       → TestMultiGPUUUIDKeysSeparateSeries
//	17 downsample ≤600 peaks    → history_test.go (TestDownsample*)
//	18 boundaries               → TestEmptyHistoryQuery / TestZeroGPUsEmptyList / TestUnknownMetricAndWindowAndIndex
//	19 CPU first sample nil     → TestCPUFirstSamplePercentNil
//
// Plus lifecycle/emit checks: TestTickEmitsSystemEvent, TestSystemStatusBeforeFirstTick,
// TestLastErrorReflectsCurrentTickOnly, TestStopIsIdempotentAndReleasable.
package hardware

import (
	"context"
	"errors"
	"fmt"
	"math"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/model"
)

// ---------------------------------------------------------------------------
// Fake SysProvider (Agent F-owned; injectable CPU/memory failures).
// ---------------------------------------------------------------------------

type fakeSysProvider struct {
	mu sync.Mutex

	cpuInfoFn func() (CPUStatic, error)
	cpuPctFn  func() (*float64, error)
	memFn     func() (totalB, usedB, availB *int64, err error)
	swapFn    func() (totalB, usedB *int64, err error)

	cpuInfoCalls int
	cpuPctCalls  int
	memCalls     int
	swapCalls    int
}

var _ SysProvider = (*fakeSysProvider)(nil)

func (s *fakeSysProvider) CPUInfo() (CPUStatic, error) {
	s.mu.Lock()
	s.cpuInfoCalls++
	s.mu.Unlock()
	if s.cpuInfoFn != nil {
		return s.cpuInfoFn()
	}
	name := "Intel Xeon Platinum 8168 2.70GHz"
	return CPUStatic{Name: &name, Sockets: intPtr(2), Cores: intPtr(48), Threads: intPtr(96)}, nil
}

func (s *fakeSysProvider) CPUPercent() (*float64, error) {
	s.mu.Lock()
	s.cpuPctCalls++
	s.mu.Unlock()
	if s.cpuPctFn != nil {
		return s.cpuPctFn()
	}
	v := 42.0
	return &v, nil
}

func (s *fakeSysProvider) MemInfo() (totalB, usedB, availB *int64, err error) {
	s.mu.Lock()
	s.memCalls++
	s.mu.Unlock()
	if s.memFn != nil {
		return s.memFn()
	}
	total, used, avail := int64(16<<30), int64(8<<30), int64(8<<30)
	return &total, &used, &avail, nil
}

func (s *fakeSysProvider) SwapInfo() (totalB, usedB *int64, err error) {
	s.mu.Lock()
	s.swapCalls++
	s.mu.Unlock()
	if s.swapFn != nil {
		return s.swapFn()
	}
	total, used := int64(256<<20), int64(32<<20)
	return &total, &used, nil
}

func intPtr(v int) *int { return &v }

// ---------------------------------------------------------------------------
// Test rig: MockProvider + fakeSys + HardwareCollector with recorded events.
// ---------------------------------------------------------------------------

type eventRecorder struct {
	mu   sync.Mutex
	list []collector.Event
}

func (r *eventRecorder) add(ev collector.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.list = append(r.list, ev)
}

func (r *eventRecorder) systemEvents() []collector.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []collector.Event
	for _, ev := range r.list {
		if ev.Type == "system" {
			out = append(out, ev)
		}
	}
	return out
}

type testRig struct {
	mp  *MockProvider
	sys *fakeSysProvider
	rec *eventRecorder
	hw  *HardwareCollector
	// atomic.Int64 (lead R1): the intervals closure is read by the collector's
	// RUNNING loop (Start.func1 → Tick → tickLocked → currentIntervalMS) while
	// tests write from the test goroutine — plain ints race under -race.
	hwMS   atomic.Int64
	engine atomic.Int64
}

// newRig builds a collector whose NVML is already "initialized" the same way
// Start does (Reinit performs Shutdown→Init and sets the collector's nvmlInit
// flag; with running=false it does not tick). Tests then drive Tick manually
// for deterministic timestamps.
func newRig(t *testing.T, b MockBehavior) *testRig {
	t.Helper()
	r := &testRig{
		mp:  NewMockProvider(b),
		sys: &fakeSysProvider{},
		rec: &eventRecorder{},
	}
	r.hwMS.Store(2000)
	r.engine.Store(1000)
	r.hw = NewHardwareCollector(r.mp, r.sys,
		func() (int, int) { return int(r.engine.Load()), int(r.hwMS.Load()) },
		r.rec.add)
	_ = r.hw.Reinit() // boots NVML (sets nvmlInit on success); errors asserted per test
	return r
}

func (r *testRig) tick() *model.SystemStatus {
	r.hw.Tick(time.Now())
	return r.hw.SystemStatus()
}

func (r *testRig) tickN(n int) *model.SystemStatus {
	var st *model.SystemStatus
	for i := 0; i < n; i++ {
		st = r.tick()
		time.Sleep(time.Millisecond) // keep timestamps strictly increasing
	}
	return st
}

// twoGPUHealthy mirrors the reference box: V100 (TCC, fan=nil, power present)
// + T400 (WDDM, fan present, power=nil).
func twoGPUHealthy() MockBehavior {
	return MockBehavior{
		DeviceCount: 2,
		Devices: []MockDevice{
			{
				Info: DeviceInfo{
					Index: 0, Name: str("Tesla V100-PCIE-32GB"), UUID: str("GPU-aaa-111"),
					PCIBusID: str("00000000:3B:00.0"), DriverVersion: str("582.99"), DriverMode: str("TCC"),
				},
				Sample: GPUSample{
					UtilPct: f64(10), MemUtilPct: f64(5),
					MemTotalB: i64(34359738368), MemUsedB: i64(568229888), MemFreeB: i64(33791508480),
					TempC: f64(37), CoreClockMHZ: f64(1380), MemClockMHZ: f64(877),
					FanPct: nil, PowerW: f64(45.18), PerfState: str("P0"),
				},
			},
			{
				Info: DeviceInfo{
					Index: 1, Name: str("NVIDIA T400 4GB"), UUID: str("GPU-bbb-222"),
					PCIBusID: str("00000000:AF:00.0"), DriverVersion: str("582.99"), DriverMode: str("WDDM"),
				},
				Sample: GPUSample{
					UtilPct: f64(1), MemUtilPct: f64(2),
					MemTotalB: i64(4294967296), MemUsedB: i64(2620575744), MemFreeB: i64(1674391552),
					TempC: f64(43), CoreClockMHZ: f64(675), MemClockMHZ: f64(5000),
					FanPct: f64(38), PowerW: nil, PerfState: str("P0"),
				},
			},
		},
	}
}

// ---------------------------------------------------------------------------
// §19-1/2: NVML init failure / denial → no GPUs, nvml_available=false,
// CPU+memory unaffected.
// ---------------------------------------------------------------------------

func TestNVMLInitFailureNoGPUsButSystemHealthy(t *testing.T) {
	b := twoGPUHealthy()
	b.InitErr = errors.New("nvml: dll not found")
	r := newRig(t, b)

	st := r.tick()
	if len(st.GPUs) != 0 {
		t.Fatalf("GPUs = %d entries, want 0 when NVML init fails", len(st.GPUs))
	}
	if st.Status == nil {
		t.Fatal("Status block nil")
	}
	if st.Status.NVMLAvailable {
		t.Error("NVMLAvailable = true, want false after Init failure")
	}
	if !st.Status.CPUOK || !st.Status.MemOK {
		t.Errorf("cpu_ok/mem_ok = %v/%v, want true/true (system independent of NVML)", st.Status.CPUOK, st.Status.MemOK)
	}
	// LastError carries the FIRST error of THIS tick (noteErr, first-wins).
	// With per-tick NVML retry (phase 5 task 4) a down init surfaces here as
	// "gpu: init: …"; the down state itself is signalled by NVMLAvailable=
	// false. Tolerate either shape.
	if st.Status.LastError != nil && !strings.Contains(*st.Status.LastError, "dll not found") {
		t.Errorf("LastError = %v, want nil or the init error", *st.Status.LastError)
	}
	// CPU/memory still produce values.
	if st.CPU.Percent == nil || st.Mem.TotalMB == nil {
		t.Errorf("CPU/Mem not sampled despite NVML down: cpu=%v mem=%v", st.CPU.Percent, st.Mem.TotalMB)
	}
	// GPU history is unaddressable while NVML is down.
	if pts := r.hw.SystemHistory(MetricGPUUtil, 5*time.Minute, 0); pts != nil {
		t.Errorf("gpu history = %d points, want nil while NVML down", len(pts))
	}
	// CPU/mem history still works.
	if pts := r.hw.SystemHistory(MetricCPU, 5*time.Minute, 0); len(pts) == 0 {
		t.Error("cpu history empty, want 1 point despite NVML down")
	}
}

func TestNVMLInitDeniedErrNoPermission(t *testing.T) {
	b := twoGPUHealthy()
	b.InitErr = ErrNoPermission
	r := newRig(t, b)

	st := r.tick()
	if len(st.GPUs) != 0 {
		t.Fatalf("GPUs = %d, want 0 on permission denial", len(st.GPUs))
	}
	if st.Status.NVMLAvailable {
		t.Error("NVMLAvailable = true, want false on ErrNoPermission")
	}
	// Per-tick LastError semantics (see TestNVMLInitFailure note): the sticky
	// ErrNoPermission lives in h.lastErr; tolerate nil or its text here.
	if st.Status.LastError != nil && !strings.Contains(*st.Status.LastError, ErrNoPermission.Error()) {
		t.Errorf("LastError = %v, want nil or ErrNoPermission text", *st.Status.LastError)
	}
	if !st.Status.CPUOK || !st.Status.MemOK {
		t.Error("cpu_ok/mem_ok must stay true when only NVML is denied")
	}
	// Phase 5 task 4 (§D2/§D7) + contract v1.0.6 §4: a FAILED init is retried
	// AUTOMATICALLY (async init goroutine, hardware-interval cadence) and ticks
	// NEVER block on the failing Init — CPU/memory keep sampling meanwhile.
	callsBefore := r.mp.Calls().Init
	ticksStart := time.Now()
	r.tickN(3)
	if elapsed := time.Since(ticksStart); elapsed > 500*time.Millisecond {
		t.Errorf("3 ticks took %s with a failing Init, want <500ms (ticks must not block on NVML)", elapsed)
	}
	if got := r.mp.Calls().Init; got < callsBefore+1 {
		t.Errorf("Init calls %d → %d across 3 ticks, want ≥+1 (retry in flight)", callsBefore, got)
	}
	// The provider recovers on its own: the retry loop latches and samples GPUs
	// again, no manual Reinit. Speed the retry cadence for the test.
	r.hwMS.Store(20)
	r.mp.SetBehavior(twoGPUHealthy())
	deadline := time.Now().Add(3 * time.Second)
	st = r.tick()
	for (!st.Status.NVMLAvailable || len(st.GPUs) != 2) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		st = r.tick()
	}
	if !st.Status.NVMLAvailable {
		t.Error("NVMLAvailable = false after the provider recovered on its own — retry loop never latched")
	}
	if len(st.GPUs) != 2 {
		t.Errorf("GPUs = %d after self-recovery, want 2", len(st.GPUs))
	}
	if st.Status.LastError != nil {
		t.Errorf("LastError = %q after self-recovery, want nil", *st.Status.LastError)
	}
}

// ---------------------------------------------------------------------------
// §19-3: single-GPU Sample failure → that GPU's dynamic fields null + Error;
// the other GPU is untouched (fault isolation, freeze §D7).
// ---------------------------------------------------------------------------

func TestSampleErrorIsolatesSingleGPU(t *testing.T) {
	b := twoGPUHealthy()
	b.Devices[1].SampleErr = errors.New("nvml: sample failed on device 1")
	r := newRig(t, b)

	st := r.tick()
	if len(st.GPUs) != 2 {
		t.Fatalf("GPUs = %d, want 2 (failed GPU keeps its entry)", len(st.GPUs))
	}
	g0, g1 := st.GPUs[0], st.GPUs[1]
	// GPU 0 healthy.
	if g0.Error != nil || g0.Util == nil || *g0.Util != 10 || g0.PowerW == nil {
		t.Errorf("GPU0 not healthy: error=%v util=%v power=%v", g0.Error, g0.Util, g0.PowerW)
	}
	// GPU 1: identity kept, dynamic fields null, Error set.
	if g1.Error == nil || !strings.Contains(*g1.Error, "sample failed") {
		t.Errorf("GPU1.Error = %v, want the sample error", g1.Error)
	}
	if g1.Name == nil || *g1.Name != "NVIDIA T400 4GB" || g1.UUID == nil || *g1.UUID != "GPU-bbb-222" {
		t.Errorf("GPU1 identity lost on sample error: name=%v uuid=%v", g1.Name, g1.UUID)
	}
	if g1.Util != nil || g1.TempC != nil || g1.MemUsedMB != nil || g1.PowerW != nil || g1.MemPercent != nil {
		t.Errorf("GPU1 dynamic fields not null: %+v", g1)
	}
	// Global status still healthy-ish: subsystems other than this GPU fine.
	if !st.Status.CPUOK || !st.Status.MemOK {
		t.Error("cpu_ok/mem_ok flipped by a single-GPU failure")
	}
	if st.Status.LastError == nil || !strings.Contains(*st.Status.LastError, "gpu 1") {
		t.Errorf("LastError = %v, want gpu 1 attribution", st.Status.LastError)
	}
}

func TestSampleErrorNeverZeroFilled(t *testing.T) {
	b := twoGPUHealthy()
	b.Devices[0].SampleErr = ErrUnknownDevice
	r := newRig(t, b)

	st := r.tick()
	g := st.GPUs[0]
	// Every dynamic field must be nil — a 0 would be a lie (freeze §D6).
	checks := []struct {
		name string
		nil_ bool
	}{
		{"util", g.Util == nil}, {"mem_util", g.MemUtil == nil},
		{"temp_c", g.TempC == nil}, {"core_clock", g.CoreClockMHZ == nil},
		{"mem_clock", g.MemClockMHZ == nil}, {"fan", g.FanPercent == nil},
		{"power", g.PowerW == nil}, {"perf_state", g.PerfState == nil},
		{"mem_total", g.MemTotalMB == nil}, {"mem_used", g.MemUsedMB == nil},
		{"mem_free", g.MemFreeMB == nil}, {"mem_percent", g.MemPercent == nil},
	}
	for _, c := range checks {
		if !c.nil_ {
			t.Errorf("GPU0.%s must be nil after sample error (never 0)", c.name)
		}
	}
	// History for that GPU records a gap marker, not 0.
	pts := r.hw.SystemHistory(MetricGPUUtil, 5*time.Minute, 0)
	if len(pts) != 1 || pts[0].Value != nil {
		t.Errorf("gpu_util history = %+v, want one nil-valued gap point", pts)
	}
}

// ---------------------------------------------------------------------------
// §19-4: single-GPU StaticInfo failure → entry kept (identity nil) + error;
// dynamic fields still flow when Sample works; history unaddressable.
// ---------------------------------------------------------------------------

func TestStaticInfoErrorKeepsEntry(t *testing.T) {
	b := twoGPUHealthy()
	b.Devices[1].InfoErr = errors.New("nvml: static info denied")
	r := newRig(t, b)

	st := r.tick()
	if len(st.GPUs) != 2 {
		t.Fatalf("GPUs = %d, want 2 (entry kept on static-info failure)", len(st.GPUs))
	}
	g1 := st.GPUs[1]
	if g1.Index != 1 {
		t.Errorf("GPU1.Index = %d, want 1", g1.Index)
	}
	if g1.Name != nil || g1.UUID != nil || g1.PciBusID != nil || g1.DriverMode != nil {
		t.Errorf("GPU1 identity should be nil on InfoErr: %+v", g1)
	}
	// Sample still works → dynamic fields filled even without identity.
	if g1.Util == nil || *g1.Util != 1 {
		t.Errorf("GPU1.Util = %v, want 1 (sample independent of static info)", g1.Util)
	}
	if st.Status.LastError == nil || !strings.Contains(*st.Status.LastError, "static identity") {
		t.Errorf("LastError = %v, want static-identity attribution", st.Status.LastError)
	}
	// GPU0 untouched.
	if st.GPUs[0].UUID == nil || *st.GPUs[0].UUID != "GPU-aaa-111" {
		t.Errorf("GPU0 identity corrupted: %v", st.GPUs[0].UUID)
	}
}

func TestStaticInfoErrorMakesGPUUnaddressableInHistory(t *testing.T) {
	b := twoGPUHealthy()
	b.Devices[0].InfoErr = ErrNotSupported
	r := newRig(t, b)

	st := r.tick()
	if st.GPUs[0].UUID != nil {
		t.Fatalf("GPU0.UUID = %v, want nil", *st.GPUs[0].UUID)
	}
	// No stable identity → no history series (freeze §D4: UUID is the key).
	if pts := r.hw.SystemHistory(MetricGPUUtil, 5*time.Minute, 0); pts != nil {
		t.Errorf("gpu history = %d points, want nil (no UUID key)", len(pts))
	}
	// The healthy GPU is still addressable at its own index.
	if pts := r.hw.SystemHistory(MetricGPUUtil, 5*time.Minute, 1); len(pts) != 1 || pts[0].Value == nil {
		t.Errorf("GPU1 history = %+v, want 1 valued point", pts)
	}
}

// ---------------------------------------------------------------------------
// §19-5: GPU disappears → curve stops (old points kept, gaps appended, no
// index shift); reappears → curve resumes. History is UUID-keyed (freeze §D4).
// ---------------------------------------------------------------------------

func TestGPUDisappearStopsCurveNoShift(t *testing.T) {
	r := newRig(t, twoGPUHealthy())

	// Three healthy samples for both GPUs.
	r.tickN(3)
	before0 := r.hw.SystemHistory(MetricGPUUtil, 5*time.Minute, 0)
	before1 := r.hw.SystemHistory(MetricGPUUtil, 5*time.Minute, 1)
	if len(before0) != 3 || len(before1) != 3 {
		t.Fatalf("pre-disappear history = %d/%d points, want 3/3", len(before0), len(before1))
	}

	// GPU 1 vanishes (DeviceCount still 2; Sample/StaticInfo → ErrUnknownDevice).
	r.mp.SetDevice(1, MockDevice{Present: BoolPtr(false)})
	r.tickN(2)

	st := r.hw.SystemStatus()
	if len(st.GPUs) != 2 {
		t.Fatalf("GPUs = %d after vanish, want 2 (entry kept with error)", len(st.GPUs))
	}
	if st.GPUs[1].Error == nil {
		t.Error("vanished GPU1 has no Error set")
	}
	if st.GPUs[1].Util != nil {
		t.Error("vanished GPU1 still reports dynamic values")
	}
	// Index NOT shifted: GPU0 keeps its identity and its series.
	if st.GPUs[0].UUID == nil || *st.GPUs[0].UUID != "GPU-aaa-111" {
		t.Fatalf("GPU0 identity shifted after GPU1 vanished: %v", st.GPUs[0].UUID)
	}
	after0 := r.hw.SystemHistory(MetricGPUUtil, 5*time.Minute, 0)
	if len(after0) != 5 {
		t.Fatalf("GPU0 history = %d points, want 5 (unaffected)", len(after0))
	}
	for i, p := range after0[:3] {
		if p.Value == nil || *p.Value != 10 {
			t.Errorf("GPU0 point %d = %+v, want valued 10", i, p)
		}
	}
	// GPU1: old 3 valued points KEPT, then 2 gap markers (curve stopped).
	after1 := r.hw.SystemHistory(MetricGPUUtil, 5*time.Minute, 1)
	if len(after1) != 5 {
		t.Fatalf("GPU1 history = %d points, want 5 (old points kept + gaps)", len(after1))
	}
	for i, p := range after1[:3] {
		if p.Value == nil || *p.Value != 1 {
			t.Errorf("GPU1 old point %d = %+v, want valued 1 (not dropped)", i, p)
		}
	}
	for i, p := range after1[3:] {
		if p.Value != nil {
			t.Errorf("GPU1 gap point %d = %+v, want nil (curve stopped)", i, p)
		}
	}
}

func TestGPUReappearResumesCurve(t *testing.T) {
	r := newRig(t, twoGPUHealthy())
	r.tickN(2)
	r.mp.SetDevice(1, MockDevice{Present: BoolPtr(false)})
	r.tickN(2)

	// Reappear with a NEW identity value (driver reload can change it).
	neo := twoGPUHealthy()
	neo.Devices[1].Sample.UtilPct = f64(7)
	r.mp.SetDevice(1, neo.Devices[1])
	st := r.tick()

	if st.GPUs[1].Error != nil {
		t.Fatalf("GPU1.Error = %v after reappear, want nil", *st.GPUs[1].Error)
	}
	if st.GPUs[1].Util == nil || *st.GPUs[1].Util != 7 {
		t.Errorf("GPU1.Util = %v after reappear, want 7", st.GPUs[1].Util)
	}
	pts := r.hw.SystemHistory(MetricGPUUtil, 5*time.Minute, 1)
	// 2 valued + 2 gaps + 1 valued again.
	if len(pts) != 5 {
		t.Fatalf("history = %d points, want 5", len(pts))
	}
	if pts[4].Value == nil || *pts[4].Value != 7 {
		t.Errorf("resumed point = %+v, want valued 7", pts[4])
	}
	if pts[2].Value != nil || pts[3].Value != nil {
		t.Error("gap markers during disappearance were lost")
	}
}

func TestDeviceCountChangeReEnumeratesWithoutCrossover(t *testing.T) {
	b := twoGPUHealthy()
	r := newRig(t, b)
	r.tickN(2) // series for GPU-aaa and GPU-bbb exist

	// "Driver reload" changes enumeration: 1 GPU with a different UUID at 0.
	neo := MockBehavior{
		DeviceCount: 1,
		Devices: []MockDevice{{
			Info:   DeviceInfo{Index: 0, Name: str("New GPU"), UUID: str("GPU-ccc-333")},
			Sample: GPUSample{UtilPct: f64(50), TempC: f64(50)},
		}},
	}
	r.mp.SetBehavior(neo)
	st := r.tick()
	if len(st.GPUs) != 1 || st.GPUs[0].UUID == nil || *st.GPUs[0].UUID != "GPU-ccc-333" {
		t.Fatalf("re-enumeration wrong: %+v", st.GPUs)
	}
	// Index 0 now keys the NEW uuid → only its own point, no crossover from
	// the old GPU-aaa series (freeze §D4: no re-indexing).
	pts := r.hw.SystemHistory(MetricGPUUtil, 5*time.Minute, 0)
	if len(pts) != 1 || pts[0].Value == nil || *pts[0].Value != 50 {
		t.Fatalf("new-GPU history = %+v, want exactly one valued 50 (no crossover)", pts)
	}
	// Index 1 no longer enumerated → nil (not the old GPU-bbb series).
	if pts := r.hw.SystemHistory(MetricGPUUtil, 5*time.Minute, 1); pts != nil {
		t.Errorf("index 1 after shrink = %d points, want nil", len(pts))
	}
}

// ---------------------------------------------------------------------------
// §19-6: missing sensors → null, never 0 (reference box: V100 no fan,
// T400 no power).
// ---------------------------------------------------------------------------

func TestMissingSensorsNeverZeroFilled(t *testing.T) {
	r := newRig(t, twoGPUHealthy())
	st := r.tick()

	v100, t400 := st.GPUs[0], st.GPUs[1]
	if v100.FanPercent != nil {
		t.Errorf("V100 (TCC) FanPercent = %v, want nil (no fan sensor)", *v100.FanPercent)
	}
	if v100.PowerW == nil || *v100.PowerW != 45.18 {
		t.Errorf("V100 PowerW = %v, want 45.18", v100.PowerW)
	}
	if t400.PowerW != nil {
		t.Errorf("T400 PowerW = %v, want nil (no power sensor)", *t400.PowerW)
	}
	if t400.FanPercent == nil || *t400.FanPercent != 38 {
		t.Errorf("T400 FanPercent = %v, want 38", t400.FanPercent)
	}
	// A zero-valued sensor reading is DISTINCT from a missing one: build a
	// device that reports fan 0 explicitly and confirm it stays 0.
	b := twoGPUHealthy()
	b.Devices[1].Sample.FanPct = f64(0)
	b.Devices[1].Sample.PowerW = f64(0)
	r2 := newRig(t, b)
	st2 := r2.tick()
	if st2.GPUs[1].FanPercent == nil || *st2.GPUs[1].FanPercent != 0 {
		t.Errorf("explicit fan 0 = %v, want 0 (distinct from nil)", st2.GPUs[1].FanPercent)
	}
	if st2.GPUs[1].PowerW == nil || *st2.GPUs[1].PowerW != 0 {
		t.Errorf("explicit power 0 = %v, want 0", st2.GPUs[1].PowerW)
	}
}

func TestMissingSensorHistoryGapMarker(t *testing.T) {
	b := twoGPUHealthy()
	b.Devices[0].Sample.TempC = nil // temperature sensor absent
	r := newRig(t, b)

	r.tickN(2)
	pts := r.hw.SystemHistory(MetricGPUTemp, 5*time.Minute, 0)
	if len(pts) != 2 {
		t.Fatalf("gpu_temp history = %d points, want 2", len(pts))
	}
	for i, p := range pts {
		if p.Value != nil {
			t.Errorf("gpu_temp point %d = %+v, want nil gap (sensor absent)", i, p)
		}
	}
	// util/temp series are independent: util still valued.
	up := r.hw.SystemHistory(MetricGPUUtil, 5*time.Minute, 0)
	if len(up) != 2 || up[0].Value == nil {
		t.Errorf("gpu_util = %+v, want valued points", up)
	}
}

// ---------------------------------------------------------------------------
// §19-7: temperature boundaries pass through verbatim (0 °C is a READING, not
// a missing sensor; extreme values are not clamped by the collector).
// ---------------------------------------------------------------------------

func TestTemperatureBoundaryValuesPassThrough(t *testing.T) {
	cases := []float64{0, -5, 37, 95, 110}
	for _, tc := range cases {
		b := twoGPUHealthy()
		b.Devices[0].Sample.TempC = f64(tc)
		r := newRig(t, b)
		st := r.tick()
		got := st.GPUs[0].TempC
		if got == nil || *got != tc {
			t.Errorf("TempC %v → status %v, want verbatim passthrough", tc, got)
		}
		pts := r.hw.SystemHistory(MetricGPUTemp, 5*time.Minute, 0)
		if len(pts) != 1 || pts[0].Value == nil || *pts[0].Value != tc {
			t.Errorf("TempC %v → history %+v, want the same value", tc, pts)
		}
	}
}

// ---------------------------------------------------------------------------
// §19-8: CPU/memory failure independence (either fails, the other is fine).
// ---------------------------------------------------------------------------

func TestCPUPercentErrorIsolatesMemory(t *testing.T) {
	r := newRig(t, twoGPUHealthy())
	r.sys.cpuPctFn = func() (*float64, error) { return nil, errors.New("cpu times: access denied") }

	st := r.tick()
	if st.Status.CPUOK {
		t.Error("cpu_ok = true, want false on CPUPercent error")
	}
	if !st.Status.MemOK {
		t.Error("mem_ok = false, want true (memory independent of CPU)")
	}
	if st.CPU.Percent != nil {
		t.Errorf("cpu.percent = %v, want nil on error", *st.CPU.Percent)
	}
	if st.Mem.TotalMB == nil || st.Mem.Percent == nil {
		t.Errorf("mem not sampled: %+v", st.Mem)
	}
	// Static identity still cached/available even when percent fails.
	if st.CPU.Name == nil || st.CPU.Threads == nil || *st.CPU.Threads != 96 {
		t.Errorf("cpu identity lost: %+v", st.CPU)
	}
	if st.Status.LastError == nil || !strings.Contains(*st.Status.LastError, "cpu") {
		t.Errorf("LastError = %v, want cpu attribution", st.Status.LastError)
	}
	// cpu history records a gap; mem history keeps values.
	cpuPts := r.hw.SystemHistory(MetricCPU, 5*time.Minute, 0)
	if len(cpuPts) != 1 || cpuPts[0].Value != nil {
		t.Errorf("cpu history = %+v, want nil-valued gap", cpuPts)
	}
	memPts := r.hw.SystemHistory(MetricMem, 5*time.Minute, 0)
	if len(memPts) != 1 || memPts[0].Value == nil {
		t.Errorf("mem history = %+v, want valued point", memPts)
	}
}

func TestMemErrorIsolatesCPU(t *testing.T) {
	r := newRig(t, twoGPUHealthy())
	r.sys.memFn = func() (*int64, *int64, *int64, error) {
		return nil, nil, nil, errors.New("memory: GlobalMemoryStatusEx failed")
	}

	st := r.tick()
	if st.Status.MemOK {
		t.Error("mem_ok = true, want false on MemInfo error")
	}
	if !st.Status.CPUOK {
		t.Error("cpu_ok = false, want true (CPU independent of memory)")
	}
	if st.Mem.TotalMB != nil || st.Mem.UsedMB != nil || st.Mem.Percent != nil {
		t.Errorf("mem fields not nil: %+v", st.Mem)
	}
	if st.CPU.Percent == nil || *st.CPU.Percent != 42 {
		t.Errorf("cpu.percent = %v, want 42", st.CPU.Percent)
	}
	memPts := r.hw.SystemHistory(MetricMem, 5*time.Minute, 0)
	if len(memPts) != 1 || memPts[0].Value != nil {
		t.Errorf("mem history = %+v, want gap marker", memPts)
	}
}

func TestCPUInfoErrorFallsBackAndFlags(t *testing.T) {
	r := newRig(t, twoGPUHealthy())
	// First a successful identity read, then CPUInfo starts failing.
	r.tick()
	r.sys.cpuInfoFn = func() (CPUStatic, error) { return CPUStatic{}, errors.New("cpu info: registry denied") }

	st := r.tick()
	// Cached identity must survive the failed re-read (UI keeps the model).
	if st.CPU.Name == nil || *st.CPU.Name == "" {
		t.Errorf("cpu identity not served from cache: %+v", st.CPU)
	}
	// Percent still fine → cpu_ok stays true; the info error surfaces in
	// LastError only.
	if !st.Status.CPUOK {
		t.Error("cpu_ok = false although CPUPercent succeeded")
	}
	if st.Status.LastError == nil || !strings.Contains(*st.Status.LastError, "cpu: info") {
		t.Errorf("LastError = %v, want cpu info error", st.Status.LastError)
	}
}

// ---------------------------------------------------------------------------
// §19-9: memory >128GB — the 255.66 GiB reference box must not truncate
// (GlobalMemoryStatusEx 64-bit cleanliness, freeze §D5).
// ---------------------------------------------------------------------------

func TestMemoryAbove128GBNoTruncation(t *testing.T) {
	const totalB = int64(274518802432) // reference box TotalPhysicalMemory
	const availB = int64(240000000000) // 240 GB available → 34.5 GB used
	r := newRig(t, twoGPUHealthy())
	r.sys.memFn = func() (*int64, *int64, *int64, error) {
		total, used, avail := totalB, totalB-availB, availB
		return &total, &used, &avail, nil
	}

	st := r.tick()
	m := st.Mem
	if m.TotalMB == nil {
		t.Fatal("mem.total_mb nil")
	}
	// 274518802432 / 1048576 = 261801.53125 MiB exactly → one-decimal rounding
	// (math.Round) gives 261801.5. A 32-bit-truncated byte path would produce a
	// different (negative/wrapped) value — the point is it survives unharmed.
	wantTotal := 261801.5
	if *m.TotalMB != wantTotal {
		t.Errorf("mem.total_mb = %v, want %v (raw MiB = %v)",
			*m.TotalMB, wantTotal, float64(totalB)/1048576)
	}
	// used = total − available (freeze §D5), in bytes → MB.
	wantUsed := float64(totalB-availB) / 1048576
	if m.UsedMB == nil || diff(*m.UsedMB, round1(wantUsed)) > 0.05 {
		t.Errorf("mem.used_mb = %v, want ≈%v", m.UsedMB, round1(wantUsed))
	}
	wantPct := float64(totalB-availB) / float64(totalB) * 100
	if m.Percent == nil || diff(*m.Percent, round1(wantPct)) > 0.05 {
		t.Errorf("mem.percent = %v, want ≈%v", m.Percent, round1(wantPct))
	}
	// A 32-bit overflow would show up as a negative or wrapped value — assert
	// the raw byte path survives into history too.
	pts := r.hw.SystemHistory(MetricMem, 5*time.Minute, 0)
	if len(pts) != 1 || pts[0].Value == nil || diff(*pts[0].Value, round1(wantPct)) > 0.05 {
		t.Errorf("mem history = %+v, want the capacity percent", pts)
	}
}

func TestDisplayMBAndCapacityPctLargeValues(t *testing.T) {
	// Direct unit checks of the conversion helpers at >2^31 byte scale.
	big := int64(274518802432)
	got := toDisplayMB(&big)
	if got == nil || diff(*got, 261801.5) > 0.05 {
		v := "<nil>"
		if got != nil {
			v = fmt.Sprint(*got)
		}
		t.Errorf("toDisplayMB(274518802432) = %s, want 261801.5 (261801.53125 rounded)", v)
	}
	if toDisplayMB(nil) != nil {
		t.Error("toDisplayMB(nil) must stay nil")
	}
	used := int64(137259401216) // exactly half
	pct := capacityPct(&used, &big)
	if pct == nil || diff(*pct, 50.0) > 0.0001 {
		t.Errorf("capacityPct(half, big) = %v, want 50", pct)
	}
	zero := int64(0)
	if capacityPct(&zero, &big) == nil {
		t.Error("capacityPct(0, big) must be 0, not nil (0 used is a reading)")
	}
	if capacityPct(nil, &big) != nil || capacityPct(&used, nil) != nil {
		t.Error("capacityPct with a nil side must be nil")
	}
	if capacityPct(&used, new(int64)) != nil {
		t.Error("capacityPct(total=0) must be nil (division guard)")
	}
}

// ---------------------------------------------------------------------------
// §19-10: processor groups (96 threads > 64) — identity flows to status.
// ---------------------------------------------------------------------------

func TestProcessorGroupIdentityFlowsToStatus(t *testing.T) {
	r := newRig(t, twoGPUHealthy())
	r.sys.cpuInfoFn = func() (CPUStatic, error) {
		name := "Intel Xeon Platinum 8168 2.70GHz"
		return CPUStatic{Name: &name, Sockets: intPtr(2), Cores: intPtr(48), Threads: intPtr(96)}, nil
	}
	st := r.tick()
	c := st.CPU
	if c.Sockets == nil || *c.Sockets != 2 {
		t.Errorf("sockets = %v, want 2", c.Sockets)
	}
	if c.Cores == nil || *c.Cores != 48 {
		t.Errorf("cores = %v, want 48", c.Cores)
	}
	if c.Threads == nil || *c.Threads != 96 {
		t.Errorf("threads = %v, want 96 (processor groups aggregated)", c.Threads)
	}
	if c.Name == nil || !strings.Contains(*c.Name, "Xeon") {
		t.Errorf("name = %v", c.Name)
	}
	// Reinit re-reads identity too (freeze §D11).
	if err := r.hw.Reinit(); err != nil {
		t.Fatalf("Reinit: %v", err)
	}
	st = r.hw.SystemStatus()
	if st.CPU.Threads == nil || *st.CPU.Threads != 96 {
		t.Errorf("threads after Reinit = %v, want 96", st.CPU.Threads)
	}
}

// ---------------------------------------------------------------------------
// §19-11: interval hot update — applies next tick, no goroutine rebuild,
// history not cleared (freeze §D8).
// ---------------------------------------------------------------------------

func TestIntervalHotSwapAppliesNextTick(t *testing.T) {
	r := newRig(t, twoGPUHealthy())
	st := r.tick()
	if st.Status.IntervalMS != 2000 {
		t.Fatalf("IntervalMS = %d, want 2000", st.Status.IntervalMS)
	}
	// Change the live config; the NEXT tick must report the new interval.
	r.hwMS.Store(500)
	st = r.tick()
	if st.Status.IntervalMS != 500 {
		t.Errorf("IntervalMS = %d after hot swap, want 500", st.Status.IntervalMS)
	}
	r.hwMS.Store(10000)
	st = r.tick()
	if st.Status.IntervalMS != 10000 {
		t.Errorf("IntervalMS = %d after second hot swap, want 10000", st.Status.IntervalMS)
	}
	// Bad config falls back to the freeze default (2000).
	r.hwMS.Store(0)
	st = r.tick()
	if st.Status.IntervalMS != 2000 {
		t.Errorf("IntervalMS = %d for hwMS=0, want fallback 2000", st.Status.IntervalMS)
	}
}

func TestIntervalHotSwapKeepsHistoryAndGoroutine(t *testing.T) {
	r := newRig(t, twoGPUHealthy())
	r.tickN(3)
	ptsBefore := len(r.hw.SystemHistory(MetricCPU, 5*time.Minute, 0))

	// Run the real loop with a fast interval, hot-swap mid-flight, and verify
	// cadence follows AND history/goroutine survive the swap.
	goroutinesBefore := numGoroutines()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.hwMS.Store(20)
	r.hw.Start(ctx)
	defer r.hw.Stop()

	time.Sleep(150 * time.Millisecond) // several ticks at 20ms
	r.hwMS.Store(2000)                 // hot swap to slow
	time.Sleep(120 * time.Millisecond)

	st := r.hw.SystemStatus()
	if st.Status.IntervalMS != 2000 {
		t.Errorf("IntervalMS = %d after running hot swap, want 2000", st.Status.IntervalMS)
	}
	if st.Status.Samples < 4 {
		t.Errorf("Samples = %d, want ≥4 (loop kept ticking through the swap)", st.Status.Samples)
	}
	ptsAfter := len(r.hw.SystemHistory(MetricCPU, 5*time.Minute, 0))
	if ptsAfter < ptsBefore+4 {
		t.Errorf("cpu history %d → %d, want growth (ring never cleared by hot swap)", ptsBefore, ptsAfter)
	}
	// The sampling goroutine was NOT rebuilt: count must not grow (allow +2
	// for runtime noise).
	if g := numGoroutines(); g > goroutinesBefore+2 {
		t.Errorf("goroutines %d → %d, hot swap leaked/rebuilt the loop", goroutinesBefore, g)
	}
}

// ---------------------------------------------------------------------------
// §19-12: Reinit re-detection — history ring KEPT (freeze §D11).
// ---------------------------------------------------------------------------

func TestReinitKeepsHistoryRing(t *testing.T) {
	r := newRig(t, twoGPUHealthy())
	r.tickN(3)
	before := len(r.hw.SystemHistory(MetricGPUUtil, 5*time.Minute, 0))

	calls := r.mp.Calls()
	if err := r.hw.Reinit(); err != nil {
		t.Fatalf("Reinit: %v", err)
	}
	after := r.hw.SystemHistory(MetricGPUUtil, 5*time.Minute, 0)
	if len(after) < before {
		t.Errorf("history %d → %d across Reinit, want kept (ring survives)", before, len(after))
	}
	// Reinit performed Shutdown→Init exactly once more.
	calls2 := r.mp.Calls()
	if calls2.Init != calls.Init+1 || calls2.Shutdown != calls.Shutdown+1 {
		t.Errorf("Init/Shutdown calls = %d/%d → %d/%d, want +1/+1", calls.Init, calls.Shutdown, calls2.Init, calls2.Shutdown)
	}
}

func TestReinitRefreshesIdentity(t *testing.T) {
	r := newRig(t, twoGPUHealthy())
	r.tickN(2)

	// Simulate a driver reload that changes GPU0's identity.
	neo := twoGPUHealthy()
	neo.Devices[0].Info.UUID = str("GPU-aaa-999") // new UUID, same slot
	neo.Devices[0].Info.Name = str("Tesla V100-PCIE-32GB (reload)")
	r.mp.SetDevice(0, neo.Devices[0])

	if err := r.hw.Reinit(); err != nil {
		t.Fatalf("Reinit: %v", err)
	}
	// Reinit only auto-ticks while running; this rig is tick-driven, so take
	// one tick to publish the refreshed identity.
	r.tick()
	st := r.hw.SystemStatus()
	if st.GPUs[0].UUID == nil || *st.GPUs[0].UUID != "GPU-aaa-999" {
		v := "<nil>"
		if st.GPUs[0].UUID != nil {
			v = *st.GPUs[0].UUID
		}
		t.Fatalf("UUID not refreshed by Reinit: %s", v)
	}
	// History is keyed by UUID: the NEW identity starts a fresh series; the
	// old GPU-aaa-111 points are not re-indexed onto it.
	pts := r.hw.SystemHistory(MetricGPUUtil, 5*time.Minute, 0)
	if len(pts) != 1 {
		t.Errorf("new-UUID history = %d points, want 1 (fresh series after identity change)", len(pts))
	}
}

func TestReinitWhileNVMLDown(t *testing.T) {
	b := twoGPUHealthy()
	b.InitErr = ErrNoPermission
	r := newRig(t, b)
	st := r.tick()
	if st.Status.NVMLAvailable {
		t.Fatal("precondition: NVML should be down")
	}

	// Driver comes back; Reinit must recover.
	b2 := twoGPUHealthy()
	r.mp.SetBehavior(b2)
	if err := r.hw.Reinit(); err != nil {
		t.Fatalf("Reinit after recovery: %v", err)
	}
	st = r.tick()
	if !st.Status.NVMLAvailable {
		t.Error("NVMLAvailable still false after successful Reinit")
	}
	if len(st.GPUs) != 2 {
		t.Errorf("GPUs = %d after recovery, want 2", len(st.GPUs))
	}
	if st.Status.LastError != nil {
		t.Errorf("LastError = %v, want cleared after successful Reinit", *st.Status.LastError)
	}
}

// ---------------------------------------------------------------------------
// §19-13: disconnect/reconnect — the frontend refills via REST; at collector
// level the ring stays queryable across idle gaps (old points inside the
// window are returned; the REST layer is verified against the live app in
// docs/PHASE4-HW-RECONCILIATION.md).
// ---------------------------------------------------------------------------

func TestHistoryQueryableAfterIdleGap(t *testing.T) {
	r := newRig(t, twoGPUHealthy())
	r.tickN(3)
	first := r.hw.SystemHistory(MetricCPU, 5*time.Minute, 0)
	if len(first) != 3 {
		t.Fatalf("pre-gap history = %d, want 3", len(first))
	}

	// Simulate a client disconnect + idle period, then reconnect: queries keep
	// working and old points within the window are still served.
	time.Sleep(50 * time.Millisecond)
	r.tickN(2)
	after := r.hw.SystemHistory(MetricCPU, 5*time.Minute, 0)
	if len(after) != 5 {
		t.Fatalf("post-gap history = %d, want 5 (old points kept within window)", len(after))
	}
	for i := range first {
		if after[i].TS != first[i].TS {
			t.Errorf("point %d ts changed across gap: %d vs %d", i, after[i].TS, first[i].TS)
		}
	}
	// A window narrower than the gap excludes the old points (time-based cut).
	narrow := r.hw.SystemHistory(MetricCPU, 10*time.Millisecond, 0)
	if len(narrow) == 0 {
		t.Error("narrow-window query returned nothing, want the recent points")
	}
	if len(narrow) >= len(after) {
		t.Errorf("narrow window = %d points, want fewer than %d", len(narrow), len(after))
	}
}

// ---------------------------------------------------------------------------
// §19-14: engine offline — hardware sampling never touches Basalt (freeze
// §D12). The rig has no engine at all; this asserts the collector is fully
// self-sufficient and still emits.
// ---------------------------------------------------------------------------

func TestHardwareSamplingIndependentOfEngine(t *testing.T) {
	r := newRig(t, twoGPUHealthy())
	r.hwMS.Store(20) // fast cadence so the 120ms window holds several ticks
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.hw.Start(ctx)
	defer r.hw.Stop()

	time.Sleep(120 * time.Millisecond)
	st := r.hw.SystemStatus()
	if st.Status.Samples < 2 {
		t.Fatalf("Samples = %d, want ≥2 with engine nowhere in sight", st.Status.Samples)
	}
	if st.Status.LastSampleAt == 0 || st.Status.StartedAt == 0 {
		t.Errorf("started/last-sample timestamps not set: %+v", st.Status)
	}
	// Every emit is a "system" event carrying the snapshot.
	evs := r.rec.systemEvents()
	if len(evs) < 2 {
		t.Fatalf("system events = %d, want ≥2", len(evs))
	}
	if evs[len(evs)-1].Data.(model.SystemStatus).CollectedAt == 0 {
		t.Error("emitted event has no CollectedAt")
	}
}

// ---------------------------------------------------------------------------
// §19-16: multi-GPU identity — UUID is the primary key; parallel series never
// cross over (freeze §D4).
// ---------------------------------------------------------------------------

func TestMultiGPUUUIDKeysSeparateSeries(t *testing.T) {
	b := twoGPUHealthy()
	b.Devices[0].Sample.UtilPct = f64(11)
	b.Devices[1].Sample.UtilPct = f64(22)
	r := newRig(t, b)
	r.tickN(2)

	p0 := r.hw.SystemHistory(MetricGPUUtil, 5*time.Minute, 0)
	p1 := r.hw.SystemHistory(MetricGPUUtil, 5*time.Minute, 1)
	if len(p0) != 2 || len(p1) != 2 {
		t.Fatalf("series lengths = %d/%d, want 2/2", len(p0), len(p1))
	}
	for i := range p0 {
		if *p0[i].Value != 11 {
			t.Errorf("GPU0 series point %d = %v, want 11 (crossover?)", i, *p0[i].Value)
		}
		if *p1[i].Value != 22 {
			t.Errorf("GPU1 series point %d = %v, want 22 (crossover?)", i, *p1[i].Value)
		}
	}
	// Status carries both identities distinctly.
	st := r.hw.SystemStatus()
	if *st.GPUs[0].UUID != "GPU-aaa-111" || *st.GPUs[1].UUID != "GPU-bbb-222" {
		t.Errorf("identities crossed: %v / %v", st.GPUs[0].UUID, st.GPUs[1].UUID)
	}
	if *st.GPUs[0].Util != 11 || *st.GPUs[1].Util != 22 {
		t.Errorf("utils crossed: %v / %v", st.GPUs[0].Util, st.GPUs[1].Util)
	}
}

// ---------------------------------------------------------------------------
// §19-18: boundaries — empty history, 0 GPUs, unknown metric/window/index.
// ---------------------------------------------------------------------------

func TestEmptyHistoryQuery(t *testing.T) {
	r := newRig(t, twoGPUHealthy()) // NVML up, but NO tick yet
	for _, m := range HistoryMetrics {
		gpuIdx := 0
		if m == MetricCPU || m == MetricMem {
			gpuIdx = -1 // ignored for sys metrics
		}
		if pts := r.hw.SystemHistory(m, time.Hour, gpuIdx); pts != nil {
			t.Errorf("metric %q before any tick = %d points, want nil", m, len(pts))
		}
	}
}

func TestZeroGPUsEmptyList(t *testing.T) {
	b := MockBehavior{DeviceCount: 0} // NVML works, zero GPUs
	r := newRig(t, b)
	st := r.tick()
	if len(st.GPUs) != 0 {
		t.Fatalf("GPUs = %d, want 0", len(st.GPUs))
	}
	if !st.Status.NVMLAvailable {
		t.Error("NVMLAvailable = false with 0 GPUs, want true (init succeeded)")
	}
	if st.Status.LastError != nil {
		t.Errorf("LastError = %v, want nil (0 GPUs is not an error)", *st.Status.LastError)
	}
	if !st.Status.CPUOK || !st.Status.MemOK {
		t.Error("cpu/mem must be healthy with 0 GPUs")
	}
	if pts := r.hw.SystemHistory(MetricGPUUtil, 5*time.Minute, 0); pts != nil {
		t.Errorf("gpu history with 0 GPUs = %d points, want nil", len(pts))
	}
}

func TestUnknownMetricAndWindowAndIndex(t *testing.T) {
	r := newRig(t, twoGPUHealthy())
	r.tickN(2)

	if pts := r.hw.SystemHistory("gpu_power", time.Hour, 0); pts != nil {
		t.Errorf("unknown metric = %d points, want nil", len(pts))
	}
	if pts := r.hw.SystemHistory("", time.Hour, 0); pts != nil {
		t.Errorf("empty metric = %d points, want nil", len(pts))
	}
	if pts := r.hw.SystemHistory(MetricCPU, 0, 0); pts != nil {
		t.Errorf("window=0 = %d points, want nil", len(pts))
	}
	if pts := r.hw.SystemHistory(MetricCPU, -time.Second, 0); pts != nil {
		t.Errorf("window<0 = %d points, want nil", len(pts))
	}
	if pts := r.hw.SystemHistory(MetricGPUUtil, 5*time.Minute, -1); pts != nil {
		t.Errorf("gpu=-1 = %d points, want nil", len(pts))
	}
	if pts := r.hw.SystemHistory(MetricGPUUtil, 5*time.Minute, 2); pts != nil {
		t.Errorf("gpu=2 (count=2) = %d points, want nil (out of range)", len(pts))
	}
	if pts := r.hw.SystemHistory(MetricGPUUtil, 5*time.Minute, 99); pts != nil {
		t.Errorf("gpu=99 = %d points, want nil", len(pts))
	}
	// cpu/mem ignore the gpu argument (freeze §4).
	if pts := r.hw.SystemHistory(MetricCPU, 5*time.Minute, 7); len(pts) != 2 {
		t.Errorf("cpu with gpu=7 = %d points, want 2 (gpu ignored)", len(pts))
	}
}

// ---------------------------------------------------------------------------
// §19-19: CPU utilization first sample → nil (no previous value, freeze §D6).
// ---------------------------------------------------------------------------

func TestCPUFirstSamplePercentNil(t *testing.T) {
	r := newRig(t, twoGPUHealthy())
	// Stateful provider: first call nil (no previous sample), then values.
	var calls int
	r.sys.cpuPctFn = func() (*float64, error) {
		calls++
		if calls == 1 {
			return nil, nil // first sample: nothing to diff against
		}
		v := 33.0
		return &v, nil
	}

	st1 := r.tick()
	if st1.CPU.Percent != nil {
		t.Errorf("first-sample cpu.percent = %v, want nil", *st1.CPU.Percent)
	}
	// With GPUs present the sample still counts as OK overall, but the CPU
	// subsystem has no fresh reading → cpu_ok false on the first tick.
	if st1.Status.CPUOK {
		t.Error("cpu_ok = true on first sample, want false (nil percent)")
	}
	cpuPts := r.hw.SystemHistory(MetricCPU, 5*time.Minute, 0)
	if len(cpuPts) != 1 || cpuPts[0].Value != nil {
		t.Errorf("first cpu history = %+v, want nil-valued gap", cpuPts)
	}

	st2 := r.tick()
	if st2.CPU.Percent == nil || *st2.CPU.Percent != 33 {
		t.Errorf("second-sample cpu.percent = %v, want 33", st2.CPU.Percent)
	}
	if !st2.Status.CPUOK {
		t.Error("cpu_ok = false on second sample, want true")
	}
	cpuPts = r.hw.SystemHistory(MetricCPU, 5*time.Minute, 0)
	if len(cpuPts) != 2 || cpuPts[0].Value != nil || cpuPts[1].Value == nil || *cpuPts[1].Value != 33 {
		t.Errorf("cpu history = %+v, want [gap, 33]", cpuPts)
	}
}

// ---------------------------------------------------------------------------
// Lifecycle / emit checks.
// ---------------------------------------------------------------------------

func TestTickEmitsSystemEvent(t *testing.T) {
	r := newRig(t, twoGPUHealthy())
	st := r.tick()
	evs := r.rec.systemEvents()
	if len(evs) != 1 {
		t.Fatalf("system events = %d, want 1", len(evs))
	}
	snap, ok := evs[0].Data.(model.SystemStatus)
	if !ok {
		t.Fatalf("event data type %T, want model.SystemStatus", evs[0].Data)
	}
	if snap.CollectedAt != st.CollectedAt {
		t.Errorf("event CollectedAt %d != status %d", snap.CollectedAt, st.CollectedAt)
	}
	if len(snap.GPUs) != 2 {
		t.Errorf("event GPUs = %d, want 2", len(snap.GPUs))
	}
}

func TestSystemStatusBeforeFirstTick(t *testing.T) {
	r := newRig(t, twoGPUHealthy())
	st := r.hw.SystemStatus() // no Tick yet
	if st == nil {
		t.Fatal("SystemStatus nil before first tick")
	}
	if len(st.GPUs) != 0 {
		t.Errorf("GPUs = %d before first tick, want empty", len(st.GPUs))
	}
	if st.Status == nil {
		t.Fatal("Status block nil before first tick")
	}
	if st.Status.IntervalMS != 2000 {
		t.Errorf("IntervalMS = %d, want the configured 2000", st.Status.IntervalMS)
	}
	if st.CPU.Percent != nil || st.Mem.TotalMB != nil {
		t.Error("CPU/Mem must be null before the first sample")
	}
}

func TestLastErrorReflectsCurrentTickOnly(t *testing.T) {
	b := twoGPUHealthy()
	b.Devices[1].SampleErr = errors.New("transient")
	r := newRig(t, b)

	st := r.tick()
	if st.Status.LastError == nil {
		t.Fatal("LastError nil during failure")
	}
	// Recovery: clear the error; the NEXT tick must report no error.
	r.mp.SetDevice(1, twoGPUHealthy().Devices[1])
	st = r.tick()
	if st.Status.LastError != nil {
		t.Errorf("LastError = %q after recovery, want nil (per-tick, not sticky)", *st.Status.LastError)
	}
}

func TestStopIsIdempotentAndReleasable(t *testing.T) {
	r := newRig(t, twoGPUHealthy())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.hw.Start(ctx)
	time.Sleep(60 * time.Millisecond)
	r.hw.Stop()
	r.hw.Stop() // idempotent
	r.hw.Stop() // triple: still fine
	// After Stop the provider was shut down; status still readable.
	st := r.hw.SystemStatus()
	if st == nil || st.Status == nil {
		t.Fatal("status unreadable after Stop")
	}
	if calls := r.mp.Calls(); calls.Shutdown < 1 {
		t.Errorf("Shutdown calls = %d, want ≥1 after Stop", calls.Shutdown)
	}
	// Start again after Stop works (app re-wiring scenario).
	r.hw.Start(ctx)
	time.Sleep(60 * time.Millisecond)
	st = r.hw.SystemStatus()
	if st.Status.Samples < 1 {
		t.Errorf("Samples = %d after restart, want ≥1", st.Status.Samples)
	}
	// Phase 5 task 4: Stop releases NVML and drops the init latch, so the
	// restarted collector re-Inits and samples GPUs again (without the reset
	// every GPU call would fail with ErrUninitialized until a manual Reinit).
	// NVML Init is async (contract v1.0.6 §4): poll for the GPU list instead
	// of sampling it inside the 60ms startup window.
	deadline := time.Now().Add(3 * time.Second)
	for len(st.GPUs) != 2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		st = r.hw.SystemStatus()
	}
	if len(st.GPUs) != 2 {
		t.Errorf("GPUs = %d after restart, want 2 (Stop must reset the init latch)", len(st.GPUs))
	}
	r.hw.Stop()
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

func diff(a, b float64) float64 {
	if a > b {
		return a - b
	}
	return b - a
}

// round1 mirrors the collector's one-decimal display rounding (math.Round).
func round1(v float64) float64 { return math.Round(v*10) / 10 }

func numGoroutines() int { return runtime.NumGoroutine() }
