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
	"database/sql"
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

	// §7.2 null 语义裁定（核心计数器 requests/prompt/cached/written 任一
	// 缺失时，按检查点状态分流）：
	//   - 检查点已存在（基线已建立）→ 本样本整体跳过：缺失字段若以 0 参与，
	//     会被读成相对基线的回退（伪 counter_reset + 基线被 0 拉低），且引擎
	//     再次报告时 [0, 基线] 区间重复计数。与 CleanupBaseline 的既有核心-nil
	//     守卫同一口径。
	//   - 无检查点 → 首观测照常建立：缺失字段以 0 落库（记录在案的残差——
	//     恢复报告时 dump）。优于让 flush 的 writeCheckpointLocked 先行锚定
	//     （它只写 requests/prompt，v3 列写 0）——半基线会在下一轮把
	//     cached/written 的全生命周期质量 dump 进一个窗口。
	// 计时计数器（prompt_ms/decode_ms）缺失按「未知字段」参与：已知字段照常
	// 应用，未知字段不产 delta、基线保持（channelATotalsOf 的掩码）。
	//
	// 机制说明：metrics seam 的 counterField known 位粘滞——字段一旦报告过，
	// 中途缺失时 CounterTotals6 返回最后已知值而非 nil；nil 只出现于「从未
	// 报告」的字段（退化首包 / 引擎 Reset 后）。本门控是防御性的，但语义
	// 必须正确：累计总量下「跳过」永远不丢质量，下一轮完整采样补齐。
	totals, unknown := channelATotalsOf(cae)
	const coreMask = storage.ChannelAFieldRequests | storage.ChannelAFieldPrompt |
		storage.ChannelAFieldCached | storage.ChannelAFieldWritten
	if unknown&coreMask != 0 {
		if _, err := c.db.GetCheckpoint(instanceID); err == nil {
			return // 基线已存在：整体跳过，保护基线（绝不伪造 0）
		} else if err != sql.ErrNoRows {
			// 瞬时读错误：保守跳过，下一轮重试（不误建基线也不误保护）。
			log.Printf("basalt: chATick checkpoint probe: %v (sample skipped)", err)
			return
		}
		// sql.ErrNoRows → 无基线 → 继续首观测（缺失字段 0 落库，残差已注释）。
	}

	sample := storage.ChannelASample{
		InstanceID: instanceID,
		At:         now.UnixMilli(),
		Totals:     totals,
		// Generation: the engine exposes no counter-generation field (audit
		// §3.3), so 0 = "unknown / keep stored" — storage keeps its existing
		// generation and relies on the instance anchor for restart detection.
		Generation: 0,
		// Attribution: channel A samples aggregate totals (no per-request
		// split), so nil — storage attributes the whole delta to the sample's
		// local day/hour and marks touched days estimated_time on a cross-day
		// boundary (contract §三 增量归属).
		Attribution: nil,
		// Unknown: 引擎未报告的计时计数器（核心计数器已在上方门控，此处至多
		// prompt_ms/decode_ms）。storage 对未知字段不产 delta、不动基线。
		Unknown: unknown,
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
		// 混合重置（部分字段回退 + 部分增量，§7.2 字段级）：聚合确有改动
		// （Days 非空）→ 发布 usage_updated 让 UI 刷新；纯重置（全字段回退、
		// 聚合不变）不发布。
		if len(res.Days) > 0 {
			c.queueUsageEmission(usageEmission{
				days:              res.Days,
				buckets:           res.ChangedBuckets,
				aggregatesChanged: true,
			})
		}
	case storage.OutcomeFirstObservation:
		// Baseline established (no aggregation yet); checkpoint advanced.
		c.chALastDeltaAt = now.UnixMilli()
	case storage.OutcomeNoChange, storage.OutcomeStaleIgnored:
		// 幂等重放 / 乱序旧采样被整体忽略——什么都没动；展示锚点保持。
	}
}

// CleanupBaseline 实现清理基线扩展（v1.0.1 契约 §3，形状即
// api.CleanupBaselineProvider）：返回清理时刻的引擎现状——实例锚、六计数器
// 累计 totals、已见最大请求序号——供 all 清理做基线重基与请求去重水位推进。
//
// ok=false（引擎累计不可得，绝不伪造）：引擎离线、引擎 seam 缺通道A/accounting
// 面（测试桩）、totals.since 未观测（无实例锚）、或四个核心计数器从未报告
// （与 chATick 的核心-nil 门控同一口径）。
// 计时计数器（prompt_ms/decode_ms）清理时按 nil→0 落基线（CleanupBaseline
// 接口形状由 hub 固定，无法携带未知掩码）：若引擎事后才报告计时，清理后首轮
// delta 会包含该字段的全部已报告质量——一次性、有界；实例存续期内计数器集合
// 稳定，该情形实际不可达。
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
// a storage.ChannelATotals plus an unknown-field mask (v1.0.5 契约 §7.2 null
// 语义：引擎从未报告的计数器（nil）不得当真实 0 参与 delta)。
//
// 裁定（契约「跳过或仅应用已知字段」二选一的落点）：采集器对**核心**计数器
// 缺失采取整体跳过（见 chATick 的门控注释——0 基线会导致字段级全量 dump），
// 对**计时**计数器缺失采取「仅应用已知字段」：未知字段由掩码标记，storage
// 不产 delta、基线保持；引擎再次报告时相对旧基线的 delta 覆盖整个缺失窗口
// （累计总量下精确）。实例锚（totals.since）门控下六计数器通常同报，nil 仅
// 出现于退化首包或旧版引擎缺计时字段——两条路径都已诚实处理。
//
// 浮点→整数精度：<2^53 时 float64→int64 精确（整数间隔 ≤1 ulp）；超界按
// 字符串表示尽力而为（见 int64Of 注释）。引擎计数器（请求数/Token/毫秒）
// 现实量级远低于 2^53。
func channelATotalsOf(cae channelAEngine) (storage.ChannelATotals, storage.ChannelAKnownMask) {
	req, prompt, reused, written, promptMS, decodeMS := cae.CounterTotals6()
	var unknown storage.ChannelAKnownMask
	if req == nil {
		unknown |= storage.ChannelAFieldRequests
	}
	if prompt == nil {
		unknown |= storage.ChannelAFieldPrompt
	}
	if reused == nil {
		unknown |= storage.ChannelAFieldCached
	}
	if written == nil {
		unknown |= storage.ChannelAFieldWritten
	}
	if promptMS == nil {
		unknown |= storage.ChannelAFieldPromptMS
	}
	if decodeMS == nil {
		unknown |= storage.ChannelAFieldDecodeMS
	}
	return storage.ChannelATotals{
		Requests: int64Of(req),
		Prompt:   int64Of(prompt),
		Cached:   int64Of(reused),
		Written:  int64Of(written),
		PromptMS: int64Of(promptMS),
		DecodeMS: int64Of(decodeMS),
	}, unknown
}
