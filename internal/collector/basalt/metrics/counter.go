package metrics

// counter.go — reset-safe differencing of the cumulative /metrics totals
// (contract §3 rules 2/8, §4 重启检测, 保留式重启 / /api/totals-reset).
//
// Facts driving the design:
//   - totals.* only steps at request completion (§2 计数器更新时机) — they
//     are NEVER used to draw real-time speed (rule A forbids it); they feed
//     cumulative accounting and completion-count cross-checks only.
//   - totals survives a server process restart via the per-model archive
//     ONLY when --totals-file/--config archiving is configured; without an
//     archive (this deployment, audit §3.2) ALL totals zero on restart.
//     With an archive, requests_done zeroes anyway (§3-8). A "preserving
//     restart" may keep any counter; POST /api/totals-reset zeroes everything.
//   - Rule: current < previous → reset (baseline = current, no negative
//     delta, never treated as overflow). Missing field → null semantics,
//     never 0 (§3-17 degradation).

// counterField is one cumulative counter with reset-safe diff state.
type counterField struct {
	known    bool    // false = never reported (null semantics, never 0)
	baseline float64 // last accepted value
}

// update applies one observation. Returns the delta since the last accepted
// observation and whether the observation looked like a reset.
//
//   - missing observation (ok=false): no state change, no delta — the field
//     keeps its previous baseline (null semantics).
//   - first observation: baseline = value, delta 0.
//   - value < baseline: reset → baseline = value, delta 0, reset=true.
//   - otherwise: delta = value − baseline (>= 0).
func (f *counterField) update(v float64, ok bool) (delta float64, reset bool) {
	if !ok {
		return 0, false
	}
	if !f.known {
		f.known = true
		f.baseline = v
		return 0, false
	}
	if v < f.baseline {
		// Reset (server restart zeroing, /api/totals-reset, preserving
		// restart with a smaller archived value): re-baseline, no negative
		// delta, not an overflow.
		f.baseline = v
		return 0, true
	}
	delta = v - f.baseline
	f.baseline = v
	return delta, false
}

// counterDeltas is the per-tick result of the cumulative-counter update.
// Deltas are >= 0; a Reset flag marks counters that re-baselined this tick.
type counterDeltas struct {
	Requests    float64
	Prompt      float64
	Reused      float64
	Written     float64
	PromptMS    float64
	DecodeMS    float64
	RequestsSet bool // totals.requests was reported this tick
	AnyReset    bool
}

// counterSet holds the six cumulative totals counters.
type counterSet struct {
	requests counterField
	prompt   counterField
	reused   counterField
	written  counterField
	promptMS counterField
	decodeMS counterField
}

// update diffs every totals counter against the previous observation and
// reports the deltas. A nil totals section means "nothing reported" — all
// deltas stay 0 and no baseline changes.
func (cs *counterSet) update(t *totalsSection) counterDeltas {
	var d counterDeltas
	if t == nil {
		return d
	}
	var resetAny bool
	apply := func(dst *float64, field *counterField, out *float64) {
		if dst == nil {
			return // null semantics: field missing → no update, never 0
		}
		delta, reset := field.update(*dst, true)
		*out += delta
		if reset {
			resetAny = true
		}
	}
	apply(t.Requests, &cs.requests, &d.Requests)
	apply(t.Prompt, &cs.prompt, &d.Prompt)
	apply(t.Reused, &cs.reused, &d.Reused)
	apply(t.Written, &cs.written, &d.Written)
	apply(t.PromptMS, &cs.promptMS, &d.PromptMS)
	apply(t.DecodeMS, &cs.decodeMS, &d.DecodeMS)
	d.RequestsSet = t.Requests != nil
	d.AnyReset = resetAny
	return d
}
