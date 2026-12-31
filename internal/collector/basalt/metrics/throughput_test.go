package metrics

import (
	"math"
	"testing"
	"time"

	"tokenmonitor/internal/model"
)

func approx(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

// TestSampleRateMathAcceptance is the contract-mandated math acceptance:
// cumulative 1000 → 1150 over 1.5s = 100 tok/s (NOT 150).
func TestSampleRateMathAcceptance(t *testing.T) {
	rate, ok := SampleRate(1000, 1150, 1500*time.Millisecond)
	if !ok {
		t.Fatal("expected ok")
	}
	if !approx(rate, 100) {
		t.Fatalf("rate = %v, want exactly 100 tok/s", rate)
	}
}

func TestSampleRateGuards(t *testing.T) {
	cases := []struct {
		name      string
		prev, cur float64
		dt        time.Duration
		wantOK    bool
	}{
		{"zero span", 100, 200, 0, false},
		{"negative span (non-monotonic clock)", 100, 200, -time.Second, false},
		{"counter reset (cur < prev)", 500, 20, time.Second, false},
		{"no growth", 100, 100, time.Second, true},
		{"fractional", 0, 1, 500 * time.Millisecond, true}, // 1/0.5 = 2
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rate, ok := SampleRate(tc.prev, tc.cur, tc.dt)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if tc.name == "fractional" && !approx(rate, 2) {
				t.Fatalf("rate = %v, want 2", rate)
			}
			if tc.name == "no growth" && rate != 0 {
				t.Fatalf("rate = %v, want 0", rate)
			}
		})
	}
}

func TestRingAppendKeepsRealTimestamps(t *testing.T) {
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	var r throughputRing
	d100 := 100.0
	p50 := 50.0
	// Non-uniform ticks, real timestamps, no interpolation.
	r.append(base, &d100, nil)
	r.append(base.Add(7*time.Second), &d100, &p50) // 7s later: no synthesized points
	r.append(base.Add(7500*time.Millisecond), nil, nil)

	pts := r.points(nil)
	if len(pts) != 3 {
		t.Fatalf("len = %d, want 3", len(pts))
	}
	if pts[0].TS != base.UnixMilli() || pts[1].TS != base.Add(7*time.Second).UnixMilli() ||
		pts[2].TS != base.Add(7500*time.Millisecond).UnixMilli() {
		t.Fatalf("timestamps not real: %v", pts)
	}
	if pts[0].DecodeTokS == nil || *pts[0].DecodeTokS != 100 {
		t.Fatalf("decode = %v", pts[0].DecodeTokS)
	}
	if pts[0].PrefillTokS != nil {
		t.Fatal("missing prefill must stay nil, not 0")
	}
	if pts[2].DecodeTokS != nil || pts[2].PrefillTokS != nil {
		t.Fatal("nil values must stay nil")
	}
}

func TestRingPruneOneHour(t *testing.T) {
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	var r throughputRing
	d1 := 1.0
	d2 := 2.0
	// Point older than the ring window must be pruned on the next append.
	r.append(base.Add(-2*time.Hour), &d1, nil)
	r.append(base, &d2, nil)
	pts := r.points(nil)
	if len(pts) != 1 || *pts[0].DecodeTokS != 2 {
		t.Fatalf("ring not pruned to 1h: %+v", pts)
	}
}

func TestRingWindow(t *testing.T) {
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	var r throughputRing
	for i := 0; i < 10; i++ {
		v := float64(i)
		r.append(base.Add(time.Duration(i)*time.Minute), &v, nil)
	}
	// window measured back from the MOST RECENT sample (t=9m): cutoff 4m,
	// points with TS >= 4m survive → 4m..9m = 6 points.
	got := r.window(5 * time.Minute)
	if len(got) != 6 {
		t.Fatalf("window(5m) len = %d, want 6", len(got))
	}
	if all := r.window(0); len(all) != 10 {
		t.Fatalf("window(<=0) must return everything, got %d", len(all))
	}
	var empty throughputRing
	if got := empty.window(time.Hour); len(got) != 0 {
		t.Fatalf("empty ring window = %d, want 0", len(got))
	}
	if got := empty.points(nil); len(got) != 0 || got == nil {
		t.Fatalf("empty ring points must be an empty non-nil slice, got %v", got)
	}
}

func TestSystemRings(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	hw := &hardwareDoc{
		GPUs: []hardwareGPU{
			{Index: model.I(0), Util: model.F64(0.5), MemUsed: model.F64(2 * 1024 * 1024 * 1024)},
			{Index: model.I(1), Util: model.F64(0.25), MemUsed: model.F64(1024 * 1024 * 1024)},
		},
		CPU:     model.F64(0.33),
		RAMUsed: model.F64(4 * 1024 * 1024 * 1024),
	}
	var s systemRings
	s.append(hw, now)

	got := s.history(MetricGPUUtil, time.Hour, 0)
	if len(got) != 1 || got[0].Value == nil || !approx(*got[0].Value, 0.5) {
		t.Fatalf("gpu_util[0] = %+v", got)
	}
	got = s.history(MetricGPUUtil, time.Hour, 1)
	if len(got) != 1 || !approx(*got[0].Value, 0.25) {
		t.Fatalf("gpu_util[1] = %+v (gpu index must key separately)", got)
	}
	got = s.history(MetricGPUMem, time.Hour, 0)
	if len(got) != 1 || !approx(*got[0].Value, 2048) {
		t.Fatalf("gpu_mem must be stored in MB: %+v", got)
	}
	got = s.history(MetricCPU, time.Hour, 0)
	if len(got) != 1 || !approx(*got[0].Value, 0.33) {
		t.Fatalf("cpu flat metric = %+v", got)
	}
	got = s.history(MetricMem, time.Hour, 0)
	if len(got) != 1 || !approx(*got[0].Value, 4096) {
		t.Fatalf("mem must be stored in MB: %+v", got)
	}
	// unknown metric → empty, never nil-panic
	if got := s.history("nope", time.Hour, 0); len(got) != 0 {
		t.Fatalf("unknown metric = %+v", got)
	}
}

func TestSystemRingsNullSemantics(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	var s systemRings
	// nil hardware → no panic, no points.
	s.append(nil, now)
	if got := s.history(MetricGPUUtil, time.Hour, 0); len(got) != 0 {
		t.Fatalf("nil hardware must add no points, got %+v", got)
	}
	// null util / mem → those metrics get no point (never 0).
	s.append(&hardwareDoc{
		GPUs: []hardwareGPU{{Index: model.I(0)}}, // util/mem nil
		CPU:  nil,
	}, now)
	if got := s.history(MetricGPUUtil, time.Hour, 0); len(got) != 0 {
		t.Fatalf("null util must not produce a point, got %+v", got)
	}
	if got := s.history(MetricCPU, time.Hour, 0); len(got) != 0 {
		t.Fatalf("null cpu must not produce a point, got %+v", got)
	}
	if got := s.history(MetricGPUMem, time.Hour, 0); len(got) != 0 {
		t.Fatalf("null gpu mem must not produce a point, got %+v", got)
	}
}
