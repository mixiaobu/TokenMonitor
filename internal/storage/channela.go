// channela.go — Phase 3.5 channel A storage (contract
// docs/PHASE3.5-CONTRACT.md §三): the engine-totals delta channel that drives
// daily_usage / usage_hourly / collector_checkpoints / usage_gaps.
//
// Channel A never touches request_log, and channel B never touches the
// aggregate tables — the two channels are strictly separated (contract §一).
// The whole delta application (aggregate upserts + gap ledger + checkpoint
// baseline advance) runs in ONE transaction, so a crash mid-apply leaves the
// database exactly at the previous baseline and the next poll replays the
// same delta cleanly (restart recovery / replay idempotency).
package storage

import (
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"

	"tokenmonitor/internal/model"
)

// Channel A delta outcomes (ChannelADeltaResult.Outcome).
const (
	// OutcomeFirstObservation: no checkpoint existed for the instance — the
	// sample's totals became the baseline; NO aggregates were applied (the
	// engine's history predates the monitor; counting it would double-count).
	OutcomeFirstObservation = "first_observation"
	// OutcomeApplied: the delta was applied to the aggregate tables and the
	// checkpoint baseline advanced to the sample totals.
	OutcomeApplied = "applied"
	// OutcomeCounterReset: at least one counter went backwards — a gap row
	// (kind=counter_reset) was recorded, the baseline re-based to the current
	// totals, and NO aggregate was decremented (contract §三).
	OutcomeCounterReset = "counter_reset"
	// OutcomeNoChange: the sample totals equal the baseline — nothing to
	// apply (duplicate sample / steady state). The checkpoint updated_at
	// still advances to the sample time.
	OutcomeNoChange = "no_change"
)

// ChannelATotals is one engine /metrics totals snapshot (the six counters
// channel A reconciles; counter matrix docs/PHASE3.5-COUNTER-MATRIX.md §2:
// Written is the OUTPUT token counter, PromptMS/DecodeMS are real engine
// milliseconds).
type ChannelATotals struct {
	Requests int64
	Prompt   int64
	Cached   int64
	Written  int64
	PromptMS int64
	DecodeMS int64
}

// IsZero reports whether every counter is zero.
func (t ChannelATotals) IsZero() bool {
	return t.Requests == 0 && t.Prompt == 0 && t.Cached == 0 &&
		t.Written == 0 && t.PromptMS == 0 && t.DecodeMS == 0
}

// sub returns a − b component-wise.
func (t ChannelATotals) sub(o ChannelATotals) ChannelATotals {
	return ChannelATotals{
		Requests: t.Requests - o.Requests,
		Prompt:   t.Prompt - o.Prompt,
		Cached:   t.Cached - o.Cached,
		Written:  t.Written - o.Written,
		PromptMS: t.PromptMS - o.PromptMS,
		DecodeMS: t.DecodeMS - o.DecodeMS,
	}
}

// add returns a + b component-wise.
func (t ChannelATotals) add(o ChannelATotals) ChannelATotals {
	return ChannelATotals{
		Requests: t.Requests + o.Requests,
		Prompt:   t.Prompt + o.Prompt,
		Cached:   t.Cached + o.Cached,
		Written:  t.Written + o.Written,
		PromptMS: t.PromptMS + o.PromptMS,
		DecodeMS: t.DecodeMS + o.DecodeMS,
	}
}

// anyNegative reports whether any counter regressed against the baseline.
func (t ChannelATotals) anyNegative() bool {
	return t.Requests < 0 || t.Prompt < 0 || t.Cached < 0 ||
		t.Written < 0 || t.PromptMS < 0 || t.DecodeMS < 0
}

// positiveTokenSum is the token mass of the positive components (the
// affected_estimate for gap rows): prompt + written, clamped at zero.
func (t ChannelATotals) positiveTokenSum() int64 {
	var sum int64
	if t.Prompt > 0 {
		sum += t.Prompt
	}
	if t.Written > 0 {
		sum += t.Written
	}
	return sum
}

// ChannelAAttribution is an exact per-(local-day, local-hour) split of a
// channel-A delta, supplied by the collector when it can attribute the
// window (contract §三: cross-midnight windows the collector cannot split
// are marked estimated_time instead of being dumped wholly into the sample
// day). Day is local YYYY-MM-DD; Hour is 0-23.
type ChannelAAttribution struct {
	Day    string
	Hour   int
	Totals ChannelATotals
}

// ChannelASample is one engine-totals observation handed to
// ApplyChannelADelta. At is the observation instant (unix ms, local day/hour
// derived from it); Totals is the CURRENT engine totals (not a delta — the
// storage computes the delta against the persisted checkpoint); Generation
// is the engine counter generation (0 = unknown/preserve the stored one);
// Attribution is an optional exact split of the delta across days/hours.
type ChannelASample struct {
	InstanceID  string
	At          int64
	Totals      ChannelATotals
	Generation  int64
	Attribution []ChannelAAttribution
}

// ChannelADeltaResult is what ApplyChannelADelta did.
type ChannelADeltaResult struct {
	// Outcome: applied | first_observation | counter_reset | no_change.
	Outcome string
	// Delta is the raw totals difference (current − baseline) — possibly
	// negative on counter_reset, zero on first_observation/no_change.
	Delta ChannelATotals
	// Days lists the local dates whose daily_usage/usage_hourly rows changed
	// (sorted; empty for first_observation/counter_reset/no_change).
	Days []string
	// ChangedBuckets lists the usage_hourly (day, hour) buckets written by
	// this apply (sorted; empty for outcomes without aggregate writes).
	// v1.0.1 contract §2: the collector fills usage_updated.changed_buckets
	// from it.
	ChangedBuckets []model.UsageBucketKey
	// CrossDay reports that the window since the previous checkpoint spans a
	// local midnight (the attribution-uncertain case).
	CrossDay bool
}

// ApplyChannelADelta applies one engine-totals observation to the aggregate
// tables and advances the checkpoint baseline — all in ONE transaction
// (contract §三):
//
//   - No checkpoint for the instance → the sample becomes the baseline
//     (outcome first_observation); no aggregates are applied, so the engine
//     history that predates the monitor is never counted.
//   - Any counter Δ<0 → usage_gaps(kind=counter_reset) is recorded, the
//     baseline re-bases to the current totals, and no aggregate is decremented
//     (outcome counter_reset).
//   - All Δ==0 → nothing is applied (outcome no_change); replaying the same
//     sample is therefore idempotent, and ten consecutive restart-replays
//     count the delta exactly once.
//   - Otherwise the delta is applied additively to daily_usage and
//     usage_hourly: by default wholly to the sample's local day/hour; when
//     the collector supplies Attribution, per-bucket instead. A window that
//     spans local midnight with no Attribution is recorded wholly into the
//     sample day BUT flagged completeness='estimated_time' on the touched
//     days and an usage_gaps(kind=unattributed) row is recorded (contract:
//     跨天无法归属标 estimated_time,不全记当日 — the day stays flagged so the
//     UI never presents the dump as exact).
//
// The checkpoint baseline advances to the sample totals in the same commit;
// Generation never regresses and LastRequestIDSeq (channel B's) is preserved.
func (d *DB) ApplyChannelADelta(s ChannelASample) (ChannelADeltaResult, error) {
	var res ChannelADeltaResult
	if s.InstanceID == "" {
		return res, fmt.Errorf("通道A样本缺少 instance_id")
	}
	if s.At <= 0 {
		return res, fmt.Errorf("通道A样本缺少采样时间")
	}
	if err := validateAttribution(s.Attribution); err != nil {
		return res, err
	}

	tx, err := d.db.Begin()
	if err != nil {
		return res, err
	}
	defer tx.Rollback() //nolint:errcheck // rollback after commit is a no-op

	cp, err := getCheckpointOn(tx, s.InstanceID)
	sampleDay := localDateMS(s.At)
	sampleHour := localHourMS(s.At)
	if err == sql.ErrNoRows {
		// 首观测: baseline = current totals, nothing applied.
		err = upsertCheckpoint(tx, Checkpoint{
			InstanceID:                 s.InstanceID,
			TotalsRequestsAtCheckpoint: s.Totals.Requests,
			TotalsPromptAtCheckpoint:   s.Totals.Prompt,
			TotalsCachedAtCheckpoint:   s.Totals.Cached,
			TotalsWrittenAtCheckpoint:  s.Totals.Written,
			TotalsPromptMSAtCheckpoint: s.Totals.PromptMS,
			TotalsDecodeMSAtCheckpoint: s.Totals.DecodeMS,
			Generation:                 s.Generation,
			UpdatedAt:                  s.At,
		})
		if err != nil {
			return res, err
		}
		if err := tx.Commit(); err != nil {
			return res, err
		}
		res.Outcome = OutcomeFirstObservation
		res.CrossDay = false
		return res, nil
	}
	if err != nil {
		return res, err
	}

	// ---- pre-3.5 checkpoint: the row exists but its Phase 3.5 baseline
	// columns are still NULL (the v2→v3 migration added them nullable; a row
	// written before 3.5 has never been diffed by channel A). getCheckpointOn
	// COALESCEs them to 0 — reading "never observed" as "observed zero" would
	// apply the engine's ENTIRE cached/written/timing mass (its whole instance
	// lifetime) as one delta on the first post-upgrade tick: the
	// cache_hit_rate > 1 upgrade shape (Phase 3.5's 2026-12-28 row reached
	// A-cached 236M vs A-input ~143M → rate 1.656: the one-time full-mass dump
	// on top of the v2 request_log-derived row, plus the zeroing bug's
	// re-applications).
	//
	// The v2 columns (requests/prompt) ARE a fresh, valid baseline — channel B
	// advanced them on every flush — so the delta still applies for them. The
	// NULL v3 columns get baseline := sample total (delta 0 for this one
	// window): the unknown Δcached/Δwritten/Δtiming mass is undercounted,
	// never fabricated, and the pre-upgrade cached mass already carried by the
	// v2 request_log-derived daily row is not double-counted. The loss is
	// bounded to the single upgrade window (the v2 baseline was one flush old),
	// the same honesty class as a monitor_restart gap; the next tick diffs
	// against fully-observed baselines.
	unset, err := channelABaselineUnsetOn(tx, s.InstanceID)
	if err != nil {
		return res, err
	}
	base := ChannelATotals{
		Requests: cp.TotalsRequestsAtCheckpoint,
		Prompt:   cp.TotalsPromptAtCheckpoint,
		Cached:   cp.TotalsCachedAtCheckpoint,
		Written:  cp.TotalsWrittenAtCheckpoint,
		PromptMS: cp.TotalsPromptMSAtCheckpoint,
		DecodeMS: cp.TotalsDecodeMSAtCheckpoint,
	}
	if unset {
		base.Cached = s.Totals.Cached
		base.Written = s.Totals.Written
		base.PromptMS = s.Totals.PromptMS
		base.DecodeMS = s.Totals.DecodeMS
	}

	delta := s.Totals.sub(base)
	res.Delta = delta
	res.CrossDay = localDateMS(cp.UpdatedAt) != sampleDay

	// ---- counter reset: any counter backwards → gap + re-baseline, no
	// aggregate change (contract §三: Δ<0 记 usage_gaps,不回减).
	if delta.anyNegative() {
		if err := recordChannelAGapTx(tx, "counter_reset", s.InstanceID, sampleDay,
			cp.UpdatedAt, s.At, delta.positiveTokenSum(), resetGapNote(cp, s.Totals), s.At); err != nil {
			return res, err
		}
		if err := advanceCheckpointTx(tx, cp, s, s.At); err != nil {
			return res, err
		}
		if err := tx.Commit(); err != nil {
			return res, err
		}
		res.Outcome = OutcomeCounterReset
		return res, nil
	}

	// ---- duplicate / steady state: nothing to apply.
	if delta.IsZero() {
		if err := advanceCheckpointTx(tx, cp, s, s.At); err != nil {
			return res, err
		}
		if err := tx.Commit(); err != nil {
			return res, err
		}
		res.Outcome = OutcomeNoChange
		return res, nil
	}

	// ---- applied: bucket the delta and upsert daily_usage + usage_hourly.
	buckets := channelABuckets(s, delta, sampleDay, sampleHour)
	estimated := res.CrossDay && len(s.Attribution) == 0
	if estimated {
		// Cross-midnight window without an exact split: the token mass lands
		// on the sample day but the day is flagged estimated_time and the
		// uncertainty is recorded in the gap ledger.
		if err := recordChannelAGapTx(tx, "unattributed", s.InstanceID, sampleDay,
			cp.UpdatedAt, s.At, delta.positiveTokenSum(),
			"跨天窗口无精确归属,整体记入采样日(estimated_time)", s.At); err != nil {
			return res, err
		}
	}
	// Aggregate the buckets per local day first: one day can receive several
	// hour buckets (exact attribution), and the daily row must get the day's
	// FULL totals, not the first bucket's.
	dayTotals := map[string]ChannelATotals{}
	for _, b := range buckets {
		dayTotals[b.Day] = dayTotals[b.Day].add(b.Totals)
	}
	days := make([]string, 0, len(dayTotals))
	for day := range dayTotals {
		days = append(days, day)
	}
	sort.Strings(days)

	// Hourly rows first: the daily avg_decode_tok_s is derived from the day's
	// Σdecode_ms in usage_hourly (daily_usage has no decode_ms column).
	for _, b := range buckets {
		if err := applyChannelAHourlyTx(tx, b.Day, b.Hour, b.Totals); err != nil {
			return res, err
		}
	}
	for _, day := range days {
		// The estimated_time marker only applies to the sample day, and only
		// when the collector gave no exact split (with Attribution every day
		// is exact). Without Attribution the sole bucket IS the sample day,
		// so the flagged day always carries the dumped delta.
		if err := applyChannelADailyTx(tx, day, dayTotals[day], estimated && day == sampleDay); err != nil {
			return res, err
		}
	}

	if err := advanceCheckpointTx(tx, cp, s, s.At); err != nil {
		return res, err
	}
	if err := tx.Commit(); err != nil {
		return res, err
	}
	res.Outcome = OutcomeApplied
	res.Days = days
	res.ChangedBuckets = channelABucketKeys(buckets)
	return res, nil
}

// channelABucketKeys converts the applied buckets into sorted, deduplicated
// (day, hour) keys for the SSE usage_updated event. Zero-total buckets are
// skipped: applyChannelAHourlyTx never writes them, so they did not change.
func channelABucketKeys(buckets []ChannelAAttribution) []model.UsageBucketKey {
	seen := make(map[model.UsageBucketKey]struct{}, len(buckets))
	out := make([]model.UsageBucketKey, 0, len(buckets))
	for _, b := range buckets {
		if b.Totals.IsZero() {
			continue
		}
		k := model.UsageBucketKey{Day: b.Day, Hour: b.Hour}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Day != out[j].Day {
			return out[i].Day < out[j].Day
		}
		return out[i].Hour < out[j].Hour
	})
	return out
}

// channelABuckets turns a sample + delta into the (day, hour) buckets the
// delta is applied to: the collector's exact Attribution when present, else
// the whole delta on the sample's local day/hour.
func channelABuckets(s ChannelASample, delta ChannelATotals, sampleDay string, sampleHour int) []ChannelAAttribution {
	if len(s.Attribution) > 0 {
		return s.Attribution
	}
	return []ChannelAAttribution{{Day: sampleDay, Hour: sampleHour, Totals: delta}}
}

// validateAttribution rejects malformed collector attribution.
func validateAttribution(attr []ChannelAAttribution) error {
	for i, a := range attr {
		if _, err := time.Parse("2006-01-02", a.Day); err != nil {
			return fmt.Errorf("通道A归属[%d] 日期无效 %q(应为 YYYY-MM-DD)", i, a.Day)
		}
		if a.Hour < 0 || a.Hour > 23 {
			return fmt.Errorf("通道A归属[%d] 小时越界 %d", i, a.Hour)
		}
		t := a.Totals
		if t.Requests < 0 || t.Prompt < 0 || t.Cached < 0 || t.Written < 0 || t.PromptMS < 0 || t.DecodeMS < 0 {
			return fmt.Errorf("通道A归属[%d] 含负计数", i)
		}
	}
	return nil
}

// recordChannelAGapTx inserts one usage_gaps row inside the apply transaction
// (RecordGap's exported sibling — same ledger, same columns).
func recordChannelAGapTx(tx *sql.Tx, kind, instanceID, day string, startTS, endTS, affected int64, note string, recordedAt int64) error {
	if startTS > endTS {
		startTS, endTS = endTS, startTS // keep the ledger interval sane on stale samples
	}
	_, err := tx.Exec(`INSERT INTO usage_gaps
		(kind, instance_id, day, start_ts, end_ts, affected_estimate, note, recorded_at)
		VALUES (?,?,?,?,?,?,?,?)`,
		kind, instanceID, day, startTS, endTS, affected, note, recordedAt)
	if err != nil {
		return fmt.Errorf("记录缺口(%s): %w", kind, err)
	}
	return nil
}

// resetGapNote lists the counters that regressed, baseline → current.
func resetGapNote(cp Checkpoint, cur ChannelATotals) string {
	type pair struct {
		name      string
		base, now int64
	}
	pairs := []pair{
		{"requests", cp.TotalsRequestsAtCheckpoint, cur.Requests},
		{"prompt", cp.TotalsPromptAtCheckpoint, cur.Prompt},
		{"cached", cp.TotalsCachedAtCheckpoint, cur.Cached},
		{"written", cp.TotalsWrittenAtCheckpoint, cur.Written},
		{"prompt_ms", cp.TotalsPromptMSAtCheckpoint, cur.PromptMS},
		{"decode_ms", cp.TotalsDecodeMSAtCheckpoint, cur.DecodeMS},
	}
	var parts []string
	for _, p := range pairs {
		if p.now < p.base {
			parts = append(parts, fmt.Sprintf("%s %d→%d", p.name, p.base, p.now))
		}
	}
	return "计数器回退(基线重置): " + strings.Join(parts, ", ")
}

// channelABaselineUnsetOn reports whether the checkpoint row exists but its
// Phase 3.5 baseline columns are still NULL — a pre-3.5 row that channel A
// has never advanced. getCheckpointOn COALESCEs those columns to 0, which
// hides the distinction; this raw read is the only way to tell "observed
// zero" (a legitimate baseline) from "never observed" (must re-baseline).
func channelABaselineUnsetOn(q execer, instanceID string) (bool, error) {
	var unset bool
	err := q.QueryRow(`SELECT totals_cached_at_checkpoint IS NULL
		OR totals_written_at_checkpoint IS NULL
		OR totals_prompt_ms_at_checkpoint IS NULL
		OR totals_decode_ms_at_checkpoint IS NULL
		FROM collector_checkpoints WHERE instance_id = ?`, instanceID).Scan(&unset)
	if err != nil {
		return false, err
	}
	return unset, nil
}

// advanceCheckpointTx moves the baseline to the sample totals inside the
// apply transaction. Generation never regresses; LastRequestIDSeq (channel
// B's anchor) and the older updated_at are preserved.
func advanceCheckpointTx(tx *sql.Tx, cp Checkpoint, s ChannelASample, at int64) error {
	gen := cp.Generation
	if s.Generation > gen {
		gen = s.Generation
	}
	updatedAt := cp.UpdatedAt
	if at > updatedAt {
		updatedAt = at
	}
	return upsertCheckpoint(tx, Checkpoint{
		InstanceID:                 s.InstanceID,
		LastRequestIDSeq:           cp.LastRequestIDSeq,
		TotalsRequestsAtCheckpoint: s.Totals.Requests,
		TotalsPromptAtCheckpoint:   s.Totals.Prompt,
		TotalsCachedAtCheckpoint:   s.Totals.Cached,
		TotalsWrittenAtCheckpoint:  s.Totals.Written,
		TotalsPromptMSAtCheckpoint: s.Totals.PromptMS,
		TotalsDecodeMSAtCheckpoint: s.Totals.DecodeMS,
		Generation:                 gen,
		UpdatedAt:                  updatedAt,
	})
}

// applyChannelAHourlyTx additively upserts one usage_hourly bucket (full-row
// read-modify-write so no column is lost). Buckets are written with
// completeness 'complete' — channel A only touches buckets with a non-zero
// delta; 'empty' buckets belong to the v2 refresh path.
func applyChannelAHourlyTx(tx *sql.Tx, day string, hour int, t ChannelATotals) error {
	if t.IsZero() {
		return nil // nothing to write
	}
	var in, out, cached, total, reqs, decodeMS int64
	var prefill sql.NullInt64
	err := tx.QueryRow(`SELECT input_tokens, output_tokens, cached_tokens, total_tokens,
		requests, decode_ms, prefill_tokens FROM usage_hourly WHERE day = ? AND hour = ?`,
		day, hour).Scan(&in, &out, &cached, &total, &reqs, &decodeMS, &prefill)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	in += t.Prompt
	out += t.Written
	cached += t.Cached
	reqs += t.Requests
	decodeMS += t.DecodeMS
	p := clampNonNegative(t.Prompt - t.Cached)
	if prefill.Valid {
		p += prefill.Int64
	}
	total = in + out
	_, err = tx.Exec(`INSERT INTO usage_hourly
		(day, hour, input_tokens, output_tokens, cached_tokens, total_tokens, requests,
		 decode_ms, completeness, prefill_tokens)
		VALUES (?,?,?,?,?,?,?,?, 'complete', ?)
		ON CONFLICT(day, hour) DO UPDATE SET
			input_tokens = excluded.input_tokens,
			output_tokens = excluded.output_tokens,
			cached_tokens = excluded.cached_tokens,
			total_tokens = excluded.total_tokens,
			requests = excluded.requests,
			decode_ms = excluded.decode_ms,
			completeness = excluded.completeness,
			prefill_tokens = excluded.prefill_tokens`,
		day, hour, in, out, cached, total, reqs, decodeMS, p)
	if err != nil {
		return fmt.Errorf("写入小时桶 %s %02d(通道A): %w", day, hour, err)
	}
	return nil
}

// applyChannelADailyTx additively upserts one daily_usage row (full-row
// read-modify-write). avg_decode_tok_s is recomputed from the day's Σdecode_ms
// in usage_hourly (written by the caller just before). completeness:
// 'estimated_time' when the caller flags an unattributed cross-midnight
// window on this day, else 'partial' when gap rows exist for the day, else
// 'complete' — channel A never writes 'empty' (only non-zero deltas create
// rows).
func applyChannelADailyTx(tx *sql.Tx, day string, t ChannelATotals, estimated bool) error {
	if t.IsZero() && !estimated {
		return nil
	}
	var in, out, cached, total, reqs, gapCount int64
	var avg float64
	var comp string
	var prefill sql.NullInt64
	err := tx.QueryRow(`SELECT input_tokens, output_tokens, cached_tokens, total_tokens,
		requests, avg_decode_tok_s, completeness, gap_count, prefill_tokens
		FROM daily_usage WHERE date = ?`, day).
		Scan(&in, &out, &cached, &total, &reqs, &avg, &comp, &gapCount, &prefill)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	in += t.Prompt
	out += t.Written
	cached += t.Cached
	reqs += t.Requests
	p := clampNonNegative(t.Prompt - t.Cached)
	if prefill.Valid {
		p += prefill.Int64
	}
	total = in + out

	// Weighted decode speed from the day's hourly Σdecode_ms (freeze §3.3).
	var dayDecodeMS int64
	if err := tx.QueryRow(`SELECT COALESCE(SUM(decode_ms), 0) FROM usage_hourly WHERE day = ?`,
		day).Scan(&dayDecodeMS); err != nil {
		return err
	}
	avg = 0
	if dayDecodeMS > 0 && out > 0 {
		avg = round1(float64(out) / (float64(dayDecodeMS) / 1000))
	}

	if err := tx.QueryRow(`SELECT COUNT(*) FROM usage_gaps WHERE day = ?`, day).Scan(&gapCount); err != nil {
		return err
	}
	comp = "complete"
	switch {
	case estimated:
		comp = "estimated_time"
	case gapCount > 0:
		comp = "partial"
	}

	_, err = tx.Exec(`INSERT INTO daily_usage
		(date, input_tokens, output_tokens, cached_tokens, total_tokens, requests,
		 avg_decode_tok_s, completeness, gap_count, prefill_tokens)
		VALUES (?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(date) DO UPDATE SET
			input_tokens = excluded.input_tokens,
			output_tokens = excluded.output_tokens,
			cached_tokens = excluded.cached_tokens,
			total_tokens = excluded.total_tokens,
			requests = excluded.requests,
			avg_decode_tok_s = excluded.avg_decode_tok_s,
			completeness = excluded.completeness,
			gap_count = excluded.gap_count,
			prefill_tokens = excluded.prefill_tokens`,
		day, in, out, cached, total, reqs, avg, comp, gapCount, p)
	if err != nil {
		return fmt.Errorf("写入每日统计 %s(通道A): %w", day, err)
	}
	return nil
}

// clampNonNegative guards the prefill derivation (contract frozen rule 1:
// cached ⊆ prompt, so prompt−cached should never go negative — the clamp
// keeps a malformed engine report from poisoning the aggregate).
func clampNonNegative(v int64) int64 {
	if v < 0 {
		return 0
	}
	return v
}

// localDateMS / localHourMS render a unix-ms instant in the local timezone
// (the attribution key for channel A — freeze doc §3.1 local-day semantics).
func localDateMS(ms int64) string {
	return time.UnixMilli(ms).In(time.Local).Format("2006-01-02")
}

func localHourMS(ms int64) int {
	return time.UnixMilli(ms).In(time.Local).Hour()
}
