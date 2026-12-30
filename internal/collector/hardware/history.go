// history.go — bounded 1-hour system-history ring + peak-preserving
// downsample (freeze PHASE4 §D9).
//
// Series are keyed by device UUID + metric for GPUs and by the literal keys
// "cpu"/"mem" for system metrics. Points are appended by the collector tick
// and queried by GET /api/v1/system/history. Null values are gaps, never
// 0-filled (freeze §D6): a point whose value is nil records the gap; the
// downsample keeps gap markers when a whole bucket is null.
//
// Memory budget (freeze §D9, <5MB): at the minimum allowed interval (250ms)
// one hour holds 14400 points/series; with ≤8 series (2 GPUs × 3 GPU metrics
// + cpu + mem) the ring stays far under 5MB even before the per-series cap.
package hardware

import (
	"sync"
	"time"

	"tokenmonitor/internal/model"
)

const (
	// histRetention is the bounded ring window (freeze §D9: 1 hour).
	histRetention = time.Hour
	// histMaxPerSeries caps one series even at the minimum interval
	// (250ms → 14400 pts/h; the cap bounds pathological providers).
	histMaxPerSeries = 16384
	// histMaxPoints is the query downsample ceiling (freeze §D9: ≤600).
	histMaxPoints = 600
)

// histPoint is one stored sample. value==nil means the sensor was absent or
// errored at ts (gap marker — never 0-filled, freeze §D6).
type histPoint struct {
	ts    int64 // unix ms
	value *float64
}

// historyRing is a concurrency-safe set of bounded per-key series.
type historyRing struct {
	mu     sync.Mutex
	series map[string][]histPoint
}

func newHistoryRing() *historyRing {
	return &historyRing{series: make(map[string][]histPoint)}
}

// Append records one point for key at ts (unix ms). value==nil stores a gap
// marker. Appends prune everything older than the 1h retention and enforce
// the per-series cap (oldest dropped first).
func (r *historyRing) Append(key string, ts int64, value *float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cutoff := ts - histRetention.Milliseconds()
	pts := r.series[key]
	// Drop expired prefix (points are appended in ts order).
	i := 0
	for i < len(pts) && pts[i].ts < cutoff {
		i++
	}
	if i > 0 {
		pts = pts[i:]
	}
	pts = append(pts, histPoint{ts: ts, value: value})
	if len(pts) > histMaxPerSeries {
		pts = pts[len(pts)-histMaxPerSeries:]
	}
	r.series[key] = pts
}

// Query returns the points for key within [now-window, now], oldest first,
// downsampled to at most histMaxPoints while preserving peaks (freeze §D9).
// Returns nil when the series is empty or fully expired — callers (and the
// API handler) render that as an empty list; gaps inside the window are kept
// as null-value points, never bridged.
func (r *historyRing) Query(key string, window time.Duration, now time.Time) []model.HistPoint {
	r.mu.Lock()
	defer r.mu.Unlock()
	cutoff := now.Add(-window).UnixMilli()
	pts := r.series[key]
	// Drop expired prefix under the lock, then copy the live tail.
	i := 0
	for i < len(pts) && pts[i].ts < cutoff {
		i++
	}
	if i > 0 {
		r.series[key] = pts[i:]
		pts = pts[i:]
	}
	if len(pts) == 0 {
		return nil
	}
	pts = downsamplePeaks(pts, histMaxPoints)
	out := make([]model.HistPoint, 0, len(pts))
	for _, p := range pts {
		if p.ts < cutoff {
			continue
		}
		out = append(out, model.HistPoint{TS: p.ts, Value: p.value})
	}
	return out
}

// downsamplePeaks reduces pts to at most max points by splitting the series
// into equal time-width buckets and keeping each bucket's peak (max value;
// when every value in a bucket is null the bucket keeps a single null point,
// preserving the gap). Returns pts untouched when already within budget.
func downsamplePeaks(pts []histPoint, max int) []histPoint {
	if len(pts) <= max || max <= 0 {
		return pts
	}
	if len(pts) == 0 {
		return pts
	}
	first, last := pts[0].ts, pts[len(pts)-1].ts
	span := last - first
	buckets := max
	if span <= 0 {
		// Degenerate: all points share one timestamp — keep the first max.
		return pts[:max]
	}
	// Bucket width in ms; iterate buckets left→right, track peak per bucket.
	width := span / int64(buckets)
	if width < 1 {
		width = 1
	}
	out := make([]histPoint, 0, buckets)
	bi := 0
	var peak *histPoint
	for _, p := range pts {
		for int64(bi+1)*width+first <= p.ts {
			// Close bucket bi.
			if peak != nil {
				out = append(out, *peak)
			}
			bi++
			peak = nil
		}
		if peak == nil || (p.value != nil && (peak.value == nil || *p.value > *peak.value)) {
			cp := p
			peak = &cp
		}
	}
	if peak != nil {
		out = append(out, *peak)
	}
	if len(out) > max {
		out = out[:max]
	}
	return out
}
