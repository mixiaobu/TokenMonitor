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
	// OutcomeStaleIgnored: 乱序旧采样（s.At 早于检查点 updated_at 且没有任何
	// 计数器超过基线）——整体忽略：不动基线、不加累计、不记 gap、不覆盖检查点
	// 快照，更不触发计数器重置（v1.0.5 契约 §7.1 行 3）。与 no_change 的区别：
	// 被忽略的采样带有严格更低的计数器，单靠墙钟判定会把它误读成计数器回退。
	OutcomeStaleIgnored = "stale_ignored"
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

// ChannelAKnownMask 标记样本中「引擎未报告」的计数器（位 i 对应
// channelAFieldNames[i]；v1.0.5 契约 §7.2 null 语义：字段缺失 ≠ 真实 0）。
// 采集器把引擎 seam 的 nil 翻译成此掩码；零值 = 六计数器全部报告
// （与不跟踪空值的既有调用方向后兼容）。
type ChannelAKnownMask uint8

// 六个计数器位（顺序同 channelAFieldNames）。
const (
	ChannelAFieldRequests ChannelAKnownMask = 1 << iota
	ChannelAFieldPrompt
	ChannelAFieldCached
	ChannelAFieldWritten
	ChannelAFieldPromptMS
	ChannelAFieldDecodeMS
)

// ChannelAKnownAll 是六位全置的掩码（全部计数器已报告）。
const ChannelAKnownAll ChannelAKnownMask = ChannelAFieldRequests | ChannelAFieldPrompt |
	ChannelAFieldCached | ChannelAFieldWritten | ChannelAFieldPromptMS | ChannelAFieldDecodeMS

// channelAFieldBit 返回第 i 个计数器的位。
func channelAFieldBit(i int) ChannelAKnownMask { return ChannelAKnownMask(1) << i }

// isUnknown 报告掩码 mask 是否把第 i 个计数器标记为「引擎未报告」。
func (m ChannelAKnownMask) isUnknown(i int) bool { return m&channelAFieldBit(i) != 0 }

// zeroUnknown 返回把 mask 标记的计数器清零后的副本：未报告字段相对基线的
// 「差值」无意义，不参与乱序判定与 delta 计算（§7.2）。
func (t ChannelATotals) zeroUnknown(mask ChannelAKnownMask) ChannelATotals {
	if mask.isUnknown(0) {
		t.Requests = 0
	}
	if mask.isUnknown(1) {
		t.Prompt = 0
	}
	if mask.isUnknown(2) {
		t.Cached = 0
	}
	if mask.isUnknown(3) {
		t.Written = 0
	}
	if mask.isUnknown(4) {
		t.PromptMS = 0
	}
	if mask.isUnknown(5) {
		t.DecodeMS = 0
	}
	return t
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

// anyPositive reports whether any counter advanced past the baseline.
func (t ChannelATotals) anyPositive() bool {
	return t.Requests > 0 || t.Prompt > 0 || t.Cached > 0 ||
		t.Written > 0 || t.PromptMS > 0 || t.DecodeMS > 0
}

// channelAFieldNames 是六个计数器在字段级判定/回退备注中的固定名称顺序
// （v1.0.5 契约 §7.2：单字段重置只重置该字段基线）。
var channelAFieldNames = [6]string{"requests", "prompt", "cached", "written", "prompt_ms", "decode_ms"}

// field 返回 t 的第 i 个计数器（i 取值 0..5，顺序同 channelAFieldNames）。
func (t ChannelATotals) field(i int) int64 {
	switch i {
	case 0:
		return t.Requests
	case 1:
		return t.Prompt
	case 2:
		return t.Cached
	case 3:
		return t.Written
	case 4:
		return t.PromptMS
	default:
		return t.DecodeMS
	}
}

// withField 返回把第 i 个计数器替换为 v 后的副本（字段级基线推进用）。
func (t ChannelATotals) withField(i int, v int64) ChannelATotals {
	switch i {
	case 0:
		t.Requests = v
	case 1:
		t.Prompt = v
	case 2:
		t.Cached = v
	case 3:
		t.Written = v
	case 4:
		t.PromptMS = v
	default:
		t.DecodeMS = v
	}
	return t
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
	// Unknown 标记引擎本轮未报告的计数器（nil 语义，v1.0.5 契约 §7.2）：
	// 被标记的字段不以真实 0 参与 delta 与乱序判定，基线保持不动；引擎再次
	// 报告该字段时，相对旧基线的 delta 覆盖整个缺失窗口（累计总量保证精确）。
	// 零值 = 全部报告（向后兼容）。
	Unknown ChannelAKnownMask
}

// ChannelADeltaResult is what ApplyChannelADelta did.
type ChannelADeltaResult struct {
	// Outcome: applied | first_observation | counter_reset | no_change |
	// stale_ignored（v1.0.5 契约 §7.1：乱序旧采样整体忽略）。
	Outcome string
	// Delta is the raw totals difference (current − baseline) — possibly
	// negative on counter_reset, zero on first_observation/no_change; on
	// stale_ignored it is the raw (unapplied) difference — the sample moved
	// nothing, but the reported delta stays honest about what it would have
	// been. Unknown-masked fields contribute 0 (never a real 0 difference).
	Delta ChannelATotals
	// Days lists the local dates whose daily_usage/usage_hourly rows changed
	// (sorted; empty for first_observation/no_change/stale_ignored and for a
	// pure counter_reset — a MIXED reset that also applies positive fields
	// lists the days it wrote).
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
// (contract §三 + v1.0.5 契约 §7 乱序安全):
//
//   - No checkpoint for the instance → the sample becomes the baseline
//     (outcome first_observation); no aggregates are applied, so the engine
//     history that predates the monitor is never counted.
//   - 乱序判定表（按 instance_id/采样时刻/累计值三元组，见函数内注释）：
//     旧采样且无字段超基线 → 整体忽略（stale_ignored / 全相等 no_change），
//     不动基线、不加累计、不记 gap；新采样且字段回退 → 字段级计数器重置
//     （counter_reset：仅回退字段重基线并记 gap，其余字段增量照常应用）；
//     旧采样但有字段超基线（时钟回拨）→ 正字段应用、回退字段保持基线、
//     updated_at 不回退。
//   - All Δ==0（新时刻）→ nothing is applied (outcome no_change); replaying
//     the same sample is therefore idempotent, and ten consecutive
//     restart-replays count the delta exactly once.
//   - Otherwise the positive per-field mass is applied additively to
//     daily_usage and usage_hourly: by default wholly to the sample's local
//     day/hour; when the collector supplies Attribution, per-bucket instead.
//     A window that spans local midnight with no Attribution is recorded
//     wholly into the sample day BUT flagged completeness='estimated_time'
//     on the touched days and an usage_gaps(kind=unattributed) row is
//     recorded (contract: 跨天无法归属标 estimated_time,不全记当日 — the day
//     stays flagged so the UI never presents the dump as exact).
//
// The checkpoint baseline advances to the field-level new baseline in the
// same commit; Generation never regresses, LastRequestIDSeq (channel B's) is
// preserved, and updated_at never moves backwards.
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
	// §7.2 null 语义：引擎未报告的字段（Unknown 位）不以真实 0 参与判定——
	// 其 delta 置零，否则「从未报告」会被读成相对基线的回退，触发伪重置。
	delta = delta.zeroUnknown(s.Unknown)
	res.Delta = delta
	res.CrossDay = localDateMS(cp.UpdatedAt) != sampleDay

	// ---- v1.0.5 契约 §7.1 乱序判定表：按 (instance_id, 采样时刻, 累计值)
	// 三元组判定，禁止单靠墙钟拒绝一切。stale = 采样时刻早于检查点：
	//
	//	s.At ≥ cp.UpdatedAt 且无计数器回退    → 正常增量（下方 applied 路径）
	//	s.At ≥ cp.UpdatedAt 且有计数器回退    → 合法计数器重置（字段级，见下）
	//	s.At <  cp.UpdatedAt 且无字段超基线   → 乱序旧采样，整体忽略（本分支）
	//	s.At <  cp.UpdatedAt 且有字段超基线   → 系统时钟回拨：正字段照常应用、
	//	                                       回退字段保持基线（逐字段不回退），
	//	                                       updated_at 取 max 即不回退
	//	不同 instance_id → 各自 checkpoint（instance_id 主键天然隔离）；
	//	Generation 变化 → generation 逻辑不变（只进不退）。
	//
	// 「旧时间较大累计」裁定（10:01/150000 型）：正字段增量应用、基线推进到
	// 样本值、updated_at 不回退；后续 10:03/130000 相对新基线 150000 判定为
	// 字段级重置（不回减聚合），而非相对旧基线 120000 的 +10000。
	stale := s.At < cp.UpdatedAt
	if stale && !delta.anyPositive() {
		// 无字段超过基线：该样本反映的引擎状态不比基线新。整体忽略——不动
		// 基线、不加累计、不记 gap、不覆盖检查点快照，更不触发计数器重置：
		// 旧采样的「回退」计数器只是旧值，若把基线后移到样本值，下一轮增量
		// 会把 [样本, 基线] 区间重复计数一遍。
		if delta.IsZero() {
			res.Outcome = OutcomeNoChange // 重复/稳态采样：幂等重放语义
		} else {
			res.Outcome = OutcomeStaleIgnored
		}
		return res, tx.Rollback() // 什么都没写：回滚空事务
	}

	// ---- 字段级判定（契约 §7.2：单字段重置只重置该字段基线，其余字段的
	// 正常增量不丢）：
	//
	//	Δ_i > 0            → Δ_i 计入聚合；基线_i = 样本值
	//	Δ_i = 0            → 基线_i = 样本值（聚合不变）
	//	Δ_i < 0 且 !stale  → 合法重置：仅该字段重基线、聚合不动，记
	//	                     counter_reset gap（note 列出回退字段）
	//	Δ_i < 0 且 stale   → 时钟回拨/乱序混合：该字段保持基线（逐字段不回退），
	//	                     不记 gap（无数据丢失：正字段增量已照常应用）
	newBase := base
	var applied ChannelATotals // 计入聚合的逐字段正增量
	var resetFields []string   // 回退字段名（gap note 用）
	for i, name := range channelAFieldNames {
		if s.Unknown.isUnknown(i) {
			// §7.2：引擎未报告该字段——基线保持不动（不以 0 重基）。引擎再次
			// 报告时，相对旧基线的 delta 覆盖整个缺失窗口（累计总量下精确）。
			continue
		}
		d := delta.field(i)
		switch {
		case d > 0:
			applied = applied.withField(i, d)
			newBase = newBase.withField(i, s.Totals.field(i))
		case d < 0:
			if !stale {
				newBase = newBase.withField(i, s.Totals.field(i))
				resetFields = append(resetFields, name)
			}
			// stale：保持基线——该字段的样本值比基线旧，逐字段不回退。
		default:
			newBase = newBase.withField(i, s.Totals.field(i))
		}
	}

	// ---- 新时刻的重复/稳态采样：无可应用（幂等重放）。
	if delta.IsZero() {
		if err := advanceCheckpointBaselineTx(tx, cp, s.InstanceID, newBase, s.Generation, s.At); err != nil {
			return res, err
		}
		if err := tx.Commit(); err != nil {
			return res, err
		}
		res.Outcome = OutcomeNoChange
		return res, nil
	}

	// ---- 合法计数器重置（新时刻、有字段回退）：记 gap + 重基线回退字段。
	// 纯回退（全部字段）保持原全量重置形状：聚合不动；混合（部分字段回退、
	// 部分增量）把正字段增量照常应用——其余字段的增量不丢（契约 §7.2）。
	if len(resetFields) > 0 {
		note := resetGapNote(cp, s.Totals)
		if !applied.IsZero() {
			note += "; 其余字段正常增量已应用"
		}
		if err := recordChannelAGapTx(tx, "counter_reset", s.InstanceID, sampleDay,
			cp.UpdatedAt, s.At, delta.positiveTokenSum(), note, s.At); err != nil {
			return res, err
		}
		days, buckets, err := applyChannelADeltaTx(tx, s, applied, sampleDay, sampleHour, res.CrossDay, cp.UpdatedAt, s.At)
		if err != nil {
			return res, err
		}
		if err := advanceCheckpointBaselineTx(tx, cp, s.InstanceID, newBase, s.Generation, s.At); err != nil {
			return res, err
		}
		if err := tx.Commit(); err != nil {
			return res, err
		}
		res.Outcome = OutcomeCounterReset
		res.Days = days
		res.ChangedBuckets = buckets
		return res, nil
	}

	// ---- applied（正常增量或时钟回拨）：把逐字段正增量分桶落库。
	days, buckets, err := applyChannelADeltaTx(tx, s, applied, sampleDay, sampleHour, res.CrossDay, cp.UpdatedAt, s.At)
	if err != nil {
		return res, err
	}
	if err := advanceCheckpointBaselineTx(tx, cp, s.InstanceID, newBase, s.Generation, s.At); err != nil {
		return res, err
	}
	if err := tx.Commit(); err != nil {
		return res, err
	}
	res.Outcome = OutcomeApplied
	res.Days = days
	res.ChangedBuckets = buckets
	return res, nil
}

// applyChannelADeltaTx 把逐字段正增量 mass 分桶加性 upsert 到 daily_usage +
// usage_hourly，返回本次改动的日列表与小时桶键（SSE usage_updated 用）。
// mass 全零时什么都不写。跨天窗口且采集器未给精确归属（Attribution）时，
// 整体记入采样日并把该日标 estimated_time、记 unattributed gap（契约 §三）。
func applyChannelADeltaTx(tx *sql.Tx, s ChannelASample, mass ChannelATotals, sampleDay string, sampleHour int, crossDay bool, startTS, endTS int64) ([]string, []model.UsageBucketKey, error) {
	if mass.IsZero() {
		return nil, nil, nil
	}
	buckets := channelABuckets(s, mass, sampleDay, sampleHour)
	estimated := crossDay && len(s.Attribution) == 0
	if estimated {
		// Cross-midnight window without an exact split: the token mass lands
		// on the sample day but the day is flagged estimated_time and the
		// uncertainty is recorded in the gap ledger.
		if err := recordChannelAGapTx(tx, "unattributed", s.InstanceID, sampleDay,
			startTS, endTS, mass.positiveTokenSum(),
			"跨天窗口无精确归属,整体记入采样日(estimated_time)", endTS); err != nil {
			return nil, nil, err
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
			return nil, nil, err
		}
	}
	for _, day := range days {
		// §7.2 cached > prompt 口径标记：本项目冻结口径为 cached ⊆ prompt
		// （prompt 含 cached），本窗口的增量却 cached > prompt——不静默 clamp
		// 假装正常：记一条可解释的 gap（note 写明口径与 clamp 结果），并让该日
		// completeness 经 gap_count 变为 partial。prefill 仍按 clamp(prompt−cached)
		// 落库（负数会污染聚合，clamp 是落库侧的兜底，gap 是解释侧的诚实）。
		dt := dayTotals[day]
		if dt.Cached > dt.Prompt {
			note := fmt.Sprintf("本窗口增量 cached(%d) > prompt(%d): 口径为 prompt 含 cached(cached ⊆ prompt), "+
				"prefill 按 clamp(prompt−cached)=0 落库", dt.Cached, dt.Prompt)
			if err := recordChannelAGapTx(tx, "scope_anomaly", s.InstanceID, day,
				startTS, endTS, dt.Cached-dt.Prompt, note, endTS); err != nil {
				return nil, nil, err
			}
		}
		// The estimated_time marker only applies to the sample day, and only
		// when the collector gave no exact split (with Attribution every day
		// is exact). Without Attribution the sole bucket IS the sample day,
		// so the flagged day always carries the dumped delta.
		if err := applyChannelADailyTx(tx, day, dt, estimated && day == sampleDay); err != nil {
			return nil, nil, err
		}
	}
	return days, channelABucketKeys(buckets), nil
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

// advanceCheckpointBaselineTx 在 apply 事务内把检查点推进到显式基线。
// 基线由字段级判定算出（契约 §7.2）：正常/重置路径等于样本总量，但乱序
// 旧采样的回退字段保持较新的旧基线（逐字段不回退）。Generation 只进不退；
// LastRequestIDSeq（通道B 锚点）与更旧的 updated_at 保留——时钟回拨样本
// （s.At < cp.UpdatedAt）因此不会把 updated_at 拉回去。
func advanceCheckpointBaselineTx(tx *sql.Tx, cp Checkpoint, instanceID string, base ChannelATotals, sampleGen int64, at int64) error {
	gen := cp.Generation
	if sampleGen > gen {
		gen = sampleGen
	}
	updatedAt := cp.UpdatedAt
	if at > updatedAt {
		updatedAt = at
	}
	return upsertCheckpoint(tx, Checkpoint{
		InstanceID:                 instanceID,
		LastRequestIDSeq:           cp.LastRequestIDSeq,
		TotalsRequestsAtCheckpoint: base.Requests,
		TotalsPromptAtCheckpoint:   base.Prompt,
		TotalsCachedAtCheckpoint:   base.Cached,
		TotalsWrittenAtCheckpoint:  base.Written,
		TotalsPromptMSAtCheckpoint: base.PromptMS,
		TotalsDecodeMSAtCheckpoint: base.DecodeMS,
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
		avg = Round1(float64(out) / (float64(dayDecodeMS) / 1000))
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
// keeps a malformed engine report from poisoning the aggregate). clamp 只是
// 落库侧兜底：触发 clamp 的窗口已由 applyChannelADeltaTx 记 scope_anomaly gap
// 解释（v1.0.5 契约 §7.2），不会静默吞掉口径异常。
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
