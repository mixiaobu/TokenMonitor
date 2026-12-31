// channela.go — Phase 3.5 通道 A:增量统计与重启恢复(契约 §三)。
//
// Ownership: lead(主代理,代 agent-collector 落盘——子代理写入两次未持久化)。
// 调用点全部在 c.mu 持锁下(polling.go applyMetricsResultLocked)。
//
// 分工红线(与 agent-storage internal/storage/channela.go 对齐):
//   - storage.ApplyChannelADelta 全包办:checkpoint 基线读取、delta 计算、
//     首观测(只建基线不计聚合)、计数器回退(Δ<0 → 记 usage_gaps(counter_reset)
//   - 重置基线,不回减聚合)、无变化(幂等 no_change)、daily_usage/usage_hourly
//     加性 upsert、gap ledger、checkpoint 推进——全在一个事务里。
//   - 采集器**不算 delta、不管 checkpoint**:每 tick 只采样引擎当前六计数器
//     总量 → 组 ChannelASample → 调 ApplyChannelADelta。
//   - 通道 A 只写 daily_usage/usage_hourly/collector_checkpoints/usage_gaps,
//     **不写 request_log**(request_log 由通道 B UpsertRequestLog 负责)。
//   - 绝不伪造:引擎 seam 未实现 CounterTotals6(测试桩)→ 通道 A 静默跳过;
//     totals.since 未观测(无实例锚)→ 跳过;db==nil(无状态)→ 跳过。
package basalt

import (
	"log"
	"time"

	"tokenmonitor/internal/storage"
)

// channelAEngine is the OPTIONAL Phase 3.5 channel-A extension of the engine
// seam. *metrics.Engine satisfies it (CounterTotals6); a test stub that does
// not simply opts out of channel A (skip, never fabricate) — the same optional-
// seam pattern as accountingEngine, so existing stubs keep compiling.
type channelAEngine interface {
	// CounterTotals6 returns all six cumulative totals as last observed
	// (nil = never reported — null semantics). Extends accountingEngine's
	// CounterBaselines (4 counters) with prompt_ms / decode_ms.
	CounterTotals6() (requests, prompt, reused, written, promptMS, decodeMS *float64)
}

// chATick runs one channel-A reconciliation pass under c.mu: samples the
// engine's six cumulative totals and hands them to storage.ApplyChannelADelta,
// then records collector-side display state for ChannelAStatus(). Called from
// applyMetricsResultLocked after a successful /metrics apply (same cadence as
// the engine interval). Skipped silently — never fabricated — when db is nil,
// the engine seam lacks CounterTotals6, or no instance anchor exists yet.
func (c *BasaltCollector) chATick(now time.Time) {
	if !c.chAEnabled {
		return // Options.ChannelA=false: channel A sampling disabled
	}
	if c.db == nil {
		return
	}
	cae, ok := c.eng.(channelAEngine)
	if !ok {
		return // stub without the channel-A surface: skip, never fabricate
	}
	var instanceID string
	if ae, ok := c.eng.(accountingEngine); ok {
		instanceID = ae.InstanceID()
	}
	if instanceID == "" {
		return // totals.since never observed — no instance anchor to key on
	}

	sample := storage.ChannelASample{
		InstanceID: instanceID,
		At:         now.UnixMilli(),
		Totals:     channelATotalsOf(cae),
		// Generation: the engine exposes no counter-generation field (audit
		// §3.3), so 0 = "unknown / keep stored" — storage keeps its existing
		// generation and relies on the instance anchor for restart detection.
		Generation: 0,
		// Attribution: channel A samples aggregate totals (no per-request
		// split), so nil — storage attributes the whole delta to the sample's
		// local day/hour and marks touched days estimated_time on a cross-day
		// boundary (contract §三 增量归属).
		Attribution: nil,
	}

	res, err := c.db.ApplyChannelADelta(sample)
	if err != nil {
		msg := err.Error()
		c.chALastError = &msg
		log.Printf("basalt: ApplyChannelADelta(%s): %v", instanceID, err)
		return
	}
	c.chALastError = nil

	switch res.Outcome {
	case storage.OutcomeApplied:
		reqs := res.Delta.Requests
		c.chALastDeltaReqs = &reqs
		c.chALastDeltaAt = now.UnixMilli()
		// 通道A 有实际增量落库（daily_usage/usage_hourly 已提交）→
		// usage_updated：changed_buckets=本次落库的小时桶，
		// affected_dates=涉及日，request_history_changed=false，
		// aggregates_changed=true（聚合表确有改动，v1.0.2 契约 §2）。
		// first_observation/no_change 无聚合变化，不发布。
		c.queueUsageEmission(usageEmission{
			days:              res.Days,
			buckets:           res.ChangedBuckets,
			aggregatesChanged: true,
		})
	case storage.OutcomeCounterReset:
		// storage recorded a usage_gaps(counter_reset) and re-baselined; the
		// checkpoint advanced, so this is a meaningful continuity event.
		c.chAGapCount++
		c.chALastDeltaAt = now.UnixMilli()
	case storage.OutcomeFirstObservation:
		// Baseline established (no aggregation yet); checkpoint advanced.
		c.chALastDeltaAt = now.UnixMilli()
	case storage.OutcomeNoChange:
		// Idempotent replay — nothing moved; leave the anchors untouched.
	}
}

// CleanupBaseline 实现清理基线扩展（v1.0.1 契约 §3，形状即
// api.CleanupBaselineProvider）：返回清理时刻的引擎现状——实例锚、六计数器
// 累计 totals、已见最大请求序号——供 all 清理做基线重基与请求去重水位推进。
//
// ok=false（引擎累计不可得，绝不伪造）：引擎离线、引擎 seam 缺通道A/accounting
// 面（测试桩）、totals.since 未观测（无实例锚）、或四个核心计数器从未报告。
// 计时计数器（prompt_ms/decode_ms）与通道A 提交路径同一转换（nil→0），
// 保证清理后首轮通道A 提交的 delta 口径与重基基线一致。
func (c *BasaltCollector) CleanupBaseline() (string, storage.ChannelATotals, int64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.conn.state.Online() {
		return "", storage.ChannelATotals{}, 0, false
	}
	cae, ok := c.eng.(channelAEngine)
	if !ok {
		return "", storage.ChannelATotals{}, 0, false
	}
	ae, ok := c.eng.(accountingEngine)
	if !ok {
		return "", storage.ChannelATotals{}, 0, false
	}
	instanceID := ae.InstanceID()
	if instanceID == "" {
		return "", storage.ChannelATotals{}, 0, false // totals.since 未观测
	}
	req, prompt, reused, written, promptMS, decodeMS := cae.CounterTotals6()
	if req == nil || prompt == nil || reused == nil || written == nil {
		return "", storage.ChannelATotals{}, 0, false // 核心计数器从未报告
	}
	totals := storage.ChannelATotals{
		Requests: int64Of(req),
		Prompt:   int64Of(prompt),
		Cached:   int64Of(reused),
		Written:  int64Of(written),
		PromptMS: int64Of(promptMS),
		DecodeMS: int64Of(decodeMS),
	}
	return instanceID, totals, ae.LastRequestSeq(), true
}

// channelATotalsOf converts the engine's six nullable cumulative counters into
// a storage.ChannelATotals. A counter the engine never reported (nil) renders
// as 0 here — but storage only consumes the delta against its own baseline, and
// the engine reports all six totals together once totals.since is seen (the
// instance anchor gates chATick), so a nil here is the degenerate first-body
// case, never a silent zero on a live instance.
func channelATotalsOf(cae channelAEngine) storage.ChannelATotals {
	req, prompt, reused, written, promptMS, decodeMS := cae.CounterTotals6()
	return storage.ChannelATotals{
		Requests: int64Of(req),
		Prompt:   int64Of(prompt),
		Cached:   int64Of(reused),
		Written:  int64Of(written),
		PromptMS: int64Of(promptMS),
		DecodeMS: int64Of(decodeMS),
	}
}
