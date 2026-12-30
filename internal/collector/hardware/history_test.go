// history_test.go — Agent F: bounded-ring + downsample unit tests (freeze
// §D9, task book §19-17): 1h retention, per-series cap, ≤600-point query
// downsample with peak preservation, gap markers never 0-filled, window
// filtering, empty-series nil.
package hardware

import (
	"testing"
	"time"
)

// fp boxes a float (local helper; provider_test.go's f64 is also in scope but
// this keeps the ring tests self-contained).
func fp(v float64) *float64 { return &v }

func TestDownsamplePeaksPreservesPeakAndBound(t *testing.T) {
	// 5000 points across 1 hour (2000ms cadence would be 1800; this exceeds
	// the 600 budget), with one unmistakable peak at index 2500.
	now := time.Now()
	pts := make([]histPoint, 0, 5000)
	base := now.Add(-time.Hour).UnixMilli()
	for i := 0; i < 5000; i++ {
		v := 10.0
		if i == 2500 {
			v = 99.5 // the peak that MUST survive
		}
		pts = append(pts, histPoint{ts: base + int64(i)*720, value: fp(v)})
	}
	out := downsamplePeaks(pts, histMaxPoints)
	if len(out) > histMaxPoints {
		t.Fatalf("downsampled to %d points, want ≤ %d", len(out), histMaxPoints)
	}
	if len(out) < histMaxPoints/2 {
		t.Errorf("downsampled to only %d points, want close to the %d budget", len(out), histMaxPoints)
	}
	found := false
	for _, p := range out {
		if p.value != nil && *p.value == 99.5 {
			found = true
			break
		}
	}
	if !found {
		t.Error("peak value 99.5 lost in downsample (peak preservation broken)")
	}
	// Order preserved, timestamps monotonic.
	for i := 1; i < len(out); i++ {
		if out[i].ts < out[i-1].ts {
			t.Fatalf("downsample broke ts order at %d", i)
		}
	}
}

func TestDownsampleKeepsGapWhenBucketAllNull(t *testing.T) {
	// 2000 points; every 5th is nil. A whole-null bucket must keep ONE null
	// point (gap preserved), never a 0 and never dropped silently.
	now := time.Now()
	pts := make([]histPoint, 0, 2000)
	base := now.Add(-30 * time.Minute).UnixMilli()
	for i := 0; i < 2000; i++ {
		var v *float64
		if i%5 != 0 {
			v = fp(float64(i % 100))
		}
		pts = append(pts, histPoint{ts: base + int64(i)*900, value: v})
	}
	out := downsamplePeaks(pts, 100) // force heavy reduction
	if len(out) == 0 || len(out) > 100 {
		t.Fatalf("downsampled to %d, want 1..100", len(out))
	}
	// With values present in most buckets, peaks (max per bucket) win; the
	// invariant that matters: no point's value is fabricated — every emitted
	// point is either a real sample or a real null.
	for _, p := range out {
		if p.value != nil {
			iv := *p.value
			if iv < 0 || iv >= 100 {
				t.Errorf("fabricated value %v (must be a real sample 0..99)", iv)
			}
		}
	}
	// An all-null series downsamples to nulls only.
	nulls := make([]histPoint, 0, 2000)
	for i := 0; i < 2000; i++ {
		nulls = append(nulls, histPoint{ts: base + int64(i)*900, value: nil})
	}
	outN := downsamplePeaks(nulls, 100)
	for _, p := range outN {
		if p.value != nil {
			t.Fatalf("all-null series produced a valued point %+v", p)
		}
	}
	if len(outN) == 0 {
		t.Error("all-null series downsampled to nothing, want gap markers kept")
	}
}

func TestRingRetentionPrunesOldPoints(t *testing.T) {
	r := newHistoryRing()
	now := time.Now()
	// Point 90 minutes old + point now.
	r.Append("k", now.Add(-90*time.Minute).UnixMilli(), fp(1))
	r.Append("k", now.UnixMilli(), fp(2))
	pts := r.Query("k", 2*time.Hour, now)
	if len(pts) != 1 {
		t.Fatalf("query = %d points, want 1 (90-min-old point pruned by 1h retention)", len(pts))
	}
	if *pts[0].Value != 2 {
		t.Errorf("kept point = %v, want 2", *pts[0].Value)
	}
}

func TestRingPerSeriesCapBoundsMemory(t *testing.T) {
	r := newHistoryRing()
	base := time.Now().Add(-2 * time.Hour).UnixMilli()
	// Append more than the per-series cap with monotonic ts; the cap (16384)
	// must drop the oldest, keeping the series bounded (freeze §D9 <5MB).
	for i := 0; i < histMaxPerSeries+600; i++ {
		r.Append("k", base+int64(i), fp(float64(i%100)))
	}
	r.mu.Lock()
	n := len(r.series["k"])
	r.mu.Unlock()
	if n != histMaxPerSeries {
		t.Fatalf("series length = %d, want capped at %d", n, histMaxPerSeries)
	}
}

func TestQueryWindowFilterAndEmptySeries(t *testing.T) {
	r := newHistoryRing()
	now := time.Now()
	// Old point (10m ago) + recent point (now). NOTE: Query PRUNES expired
	// points from the ring, so query the wide window FIRST (both points
	// survive), then the narrow one (old point dropped).
	r.Append("k", now.Add(-10*time.Minute).UnixMilli(), fp(1))
	r.Append("k", now.UnixMilli(), fp(2))
	// Window covering everything returns both, oldest first.
	all := r.Query("k", time.Hour, now)
	if len(all) != 2 || all[0].TS > all[1].TS {
		t.Fatalf("1h query = %+v, want 2 points oldest-first", all)
	}
	// A 1m window excludes the 10-min-old point.
	pts := r.Query("k", time.Minute, now)
	if len(pts) != 1 || *pts[0].Value != 2 {
		t.Fatalf("1m-window query = %+v, want only the recent point", pts)
	}
	// Unknown key → nil (empty history).
	if pts := r.Query("never-written", time.Hour, now); pts != nil {
		t.Errorf("unknown key = %+v, want nil", pts)
	}
}

func TestGapMarkerSurvivesQueryUnfilled(t *testing.T) {
	// End-to-end through the ring: nil append → nil query value (never 0).
	r := newHistoryRing()
	now := time.Now()
	r.Append("k", now.Add(-time.Second).UnixMilli(), nil)
	pts := r.Query("k", time.Minute, now)
	if len(pts) != 1 || pts[0].Value != nil {
		t.Fatalf("gap query = %+v, want one nil-valued point", pts)
	}
}
