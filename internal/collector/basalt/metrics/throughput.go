package metrics

// throughput.go — decode / input throughput engine (contract §4 吞吐算法
// A–G, §3-15/§3-16).
//
// Hard rules implemented here:
//   - Raw decode samples come from live.tok_s (the engine's own 2s-window
//     aggregate). NEVER from totals diffs — totals only step at completion
//     and would draw false peaks / plateaus (rule A).
//   - The 1h ring stores one point per tick with the REAL timestamp; no
//     interpolation, no synthesized points, no random smoothing (rule G).
//   - Smoothed() is a display-layer recency-weighted average over the last
//     3s only. Online-idle renders 0 tok/s (idle samples keep arriving);
//     offline / stale (>3s without a sample) renders nil → JSON null.
//   - Historical averages from different windows are never summed (rule C).

import (
	"time"

	"tokenmonitor/internal/model"
)

// ringWindow is the bounded retention of the throughput / system rings.
const ringWindow = time.Hour

// SampleRate computes the token rate between two cumulative observations
// separated by dt. It is the math behind every cumulative-diff rate:
//
//	1000 → 1150 over 1.5s = 100 tok/s (NOT 150).
//
// ok=false when dt <= 0 (non-monotonic / zero span) or cur < prev (counter
// reset — the observation is skipped, never a negative rate).
func SampleRate(prev, cur float64, dt time.Duration) (rate float64, ok bool) {
	if dt <= 0 || cur < prev {
		return 0, false
	}
	return (cur - prev) / dt.Seconds(), true
}

// PrefillRate implements the §3-9 input-speed formula:
//
//	input tok/s = (prompt − reused) / (prompt_ms / 1000)
//
// prompt_ms is in MILLISECONDS and counts NEW-read tokens only (§3-9), so
// the numerator is the new-read token count. ok=false when prompt_ms is
// absent/zero — null semantics, never a fabricated 0 rate.
func PrefillRate(promptTokens, reusedTokens int64, promptMS float64) (float64, bool) {
	if promptMS <= 0 {
		return 0, false
	}
	newTokens := promptTokens - reusedTokens
	if newTokens < 0 {
		newTokens = 0 // engine oddity guard: reused > prompt → no negative input speed
	}
	return float64(newTokens) / (promptMS / 1000), true
}

// throughputRing is the bounded, chronologically ordered point ring.
type throughputRing struct {
	pts []model.ThroughputPoint // ts ascending, unix ms
}

// append adds one point (real timestamp). decode/prefill may be nil (never
// reported → null, not 0).
func (r *throughputRing) append(now time.Time, decode, prefill *float64) {
	r.pts = append(r.pts, model.ThroughputPoint{
		TS:          now.UnixMilli(),
		DecodeTokS:  decode,
		PrefillTokS: prefill,
	})
	r.prune(now)
}

// prune drops points older than ringWindow measured back from now.
func (r *throughputRing) prune(now time.Time) {
	cutoff := now.Add(-ringWindow).UnixMilli()
	i := 0
	for i < len(r.pts) && r.pts[i].TS < cutoff {
		i++
	}
	if i > 0 {
		r.pts = append(r.pts[:0:0], r.pts[i:]...)
	}
}

// points returns a copy of all buffered points (or the slice from sinceMS
// onward when sinceMS != nil).
func (r *throughputRing) points(sinceMS *int64) []model.ThroughputPoint {
	start := 0
	if sinceMS != nil {
		start = len(r.pts)
		for i, p := range r.pts {
			if p.TS >= *sinceMS {
				start = i
				break
			}
		}
	}
	out := make([]model.ThroughputPoint, len(r.pts)-start)
	copy(out, r.pts[start:])
	return out
}

// window returns points within window measured back from the most recent
// sample (empty ring → empty slice). window <= 0 returns everything.
func (r *throughputRing) window(window time.Duration) []model.ThroughputPoint {
	if len(r.pts) == 0 || window <= 0 {
		return r.points(nil)
	}
	since := r.pts[len(r.pts)-1].TS - window.Milliseconds()
	return r.points(&since)
}

// smoothed returns the recency-weighted averages of decode / prefill over
// the last `span` (display layer). Weights decay linearly with age: the
// newest sample counts most, a sample exactly `span` old counts zero.
//
// nil results mean "no sample inside the span" → offline / stale (rule G:
// 离线 —(null)). Points whose value is nil (field never reported) are
// skipped for that series but still anchor the span.
func (r *throughputRing) smoothed(now time.Time, span time.Duration) (decode, prefill *float64) {
	var dSum, dW, pSum, pW float64
	spanMS := float64(span.Milliseconds())
	for i := len(r.pts) - 1; i >= 0; i-- {
		p := r.pts[i]
		age := now.UnixMilli() - p.TS
		if age > span.Milliseconds() {
			break // ring is ts-ascending; older points are out of span
		}
		w := 1 - float64(age)/spanMS // linear recency decay
		if w <= 0 {
			continue
		}
		if p.DecodeTokS != nil {
			dSum += w * *p.DecodeTokS
			dW += w
		}
		if p.PrefillTokS != nil {
			pSum += w * *p.PrefillTokS
			pW += w
		}
	}
	if dW > 0 {
		v := dSum / dW
		decode = &v
	}
	if pW > 0 {
		v := pSum / pW
		prefill = &v
	}
	return decode, prefill
}

// ---------------------------------------------------------------------------
// System history rings (gpu_util / gpu_mem / cpu / mem), 1h bounded, one
// real-timestamped point per tick — the backing store for
// Collector.SystemHistory (contract §4: 采集器本地累积环).
// ---------------------------------------------------------------------------

// System-history metric names (passed through Collector.SystemHistory).
const (
	MetricGPUUtil = "gpu_util"
	MetricGPUMem  = "gpu_mem"
	MetricCPU     = "cpu"
	MetricMem     = "mem"
)

type systemRings struct {
	// gpu[metric][gpuIndex] and flat[metric] hold points; gpu metrics are
	// keyed per GPU index, cpu/mem are global.
	gpu  map[string]map[int][]model.HistPoint
	flat map[string][]model.HistPoint
}

func (s *systemRings) append(hw *hardwareDoc, now time.Time) {
	if hw == nil {
		return
	}
	ts := now.UnixMilli()
	if s.gpu == nil {
		s.gpu = map[string]map[int][]model.HistPoint{}
		s.flat = map[string][]model.HistPoint{}
	}
	cutoff := now.Add(-ringWindow).UnixMilli()

	addGPU := func(metric string, idx int, v *float64) {
		if v == nil {
			return // null semantics: not reported → no point, never 0
		}
		m := s.gpu[metric]
		if m == nil {
			m = map[int][]model.HistPoint{}
			s.gpu[metric] = m
		}
		pts := append(m[idx], model.HistPoint{TS: ts, Value: v})
		// prune in place
		i := 0
		for i < len(pts) && pts[i].TS < cutoff {
			i++
		}
		m[idx] = pts[i:]
	}
	addFlat := func(metric string, v *float64) {
		if v == nil {
			return
		}
		pts := append(s.flat[metric], model.HistPoint{TS: ts, Value: v})
		i := 0
		for i < len(pts) && pts[i].TS < cutoff {
			i++
		}
		s.flat[metric] = pts[i:]
	}

	for _, g := range hw.GPUs {
		idx := 0
		if g.Index != nil {
			idx = *g.Index
		}
		addGPU(MetricGPUUtil, idx, g.Util)
		// mem_used is bytes; store MB so the ring matches model.MemStatus
		// units (GPUStatus.MemUsedMB).
		if g.MemUsed != nil {
			mb := *g.MemUsed / (1024 * 1024)
			addGPU(MetricGPUMem, idx, &mb)
		}
	}
	addFlat(MetricCPU, hw.CPU)
	// RAM used MB (ram_used is bytes, §2 hardware).
	if hw.RAMUsed != nil {
		mb := *hw.RAMUsed / (1024 * 1024)
		addFlat(MetricMem, &mb)
	}
}

func (s *systemRings) history(metric string, window time.Duration, gpu int) []model.HistPoint {
	var src []model.HistPoint
	if s.gpu != nil {
		if m, ok := s.gpu[metric]; ok {
			src = m[gpu]
		}
	}
	if src == nil && s.flat != nil {
		// flat metrics (cpu/mem) live in the other map — check it too.
		src = s.flat[metric]
	}
	if len(src) == 0 || window <= 0 {
		out := make([]model.HistPoint, len(src))
		copy(out, src)
		return out
	}
	cutoff := src[len(src)-1].TS - window.Milliseconds()
	i := 0
	for i < len(src) && src[i].TS < cutoff {
		i++
	}
	out := make([]model.HistPoint, len(src)-i)
	copy(out, src[i:])
	return out
}
