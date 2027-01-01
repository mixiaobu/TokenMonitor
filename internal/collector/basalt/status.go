// status.go — Phase 3 usage/status reporting for the Basalt collector
// (freeze doc §6.2). Implements the two OPTIONAL collector interfaces declared
// in internal/collector:
//
//   - collector.AccountingStatusProvider → AccountingStatus()
//   - collector.EngineCumulativeProvider → EngineCumulative()
//
// The GET /api/v1/usage/status handler overlays these onto the settings-derived
// response. Engine-side facts live here; monitor-side facts (recorded_requests,
// recorded_since) are filled by the handler from the active DB.
package basalt

import (
	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/model"
)

// Compile-time proof that BasaltCollector satisfies the optional interfaces.
var (
	_ collector.AccountingStatusProvider = (*BasaltCollector)(nil)
	_ collector.EngineCumulativeProvider = (*BasaltCollector)(nil)
	_ collector.ChannelAStatusProvider   = (*BasaltCollector)(nil)
	_ collector.ChannelBStatusProvider   = (*BasaltCollector)(nil)
)

// AccountingStatus implements collector.AccountingStatusProvider: the
// collector-side connection / poll state for GET /api/v1/usage/status.
//
// Mode is the collector's own name ("basalt"); the handler overrides it with
// the user-facing demo/real vocabulary. EngineURL is the address actually
// being polled. Connected / LastError come from the connection state machine;
// LastPollAt / LastMetricsAt are the wall-clock anchors recorded in polling.go.
func (c *BasaltCollector) AccountingStatus() model.CollectorStatusInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	online, lastErr, _ := c.conn.statusFields()
	st := model.CollectorStatusInfo{
		Mode:          c.Name(),
		EngineURL:     c.cli.BaseURL(),
		Connected:     online,
		LastPollAt:    c.lastPollAtMS(),
		LastMetricsAt: c.lastMetricsAtMS(),
		LastError:     lastErr,
	}
	return st
}

// EngineCumulative implements collector.EngineCumulativeProvider: the engine's
// lifetime counters + instance anchor (freeze doc §4.3/§6.2). Returns nil when
// no engine instance has been observed yet (instanceID == "") — the handler
// then emits engine: null ("引擎累计暂不可得").
//
// RecordedRequests / RecordedSince are left zero; the handler fills them from
// the active DB (monitor-side facts, not engine facts).
func (c *BasaltCollector) EngineCumulative() *model.EngineCumulativeInfo {
	c.mu.Lock()
	defer c.mu.Unlock()

	ae, ok := c.eng.(accountingEngine)
	if !ok {
		return nil // test stub without the accounting seam — never fabricate
	}
	instID := ae.InstanceID()
	if instID == "" {
		return nil // totals.since never observed — engine cumulative unavailable
	}

	st := c.eng.Status()
	// Started = current liveness (conn state machine), NOT the sticky
	// eng.Status().Online: a disconnected engine must read 引擎当前未运行.
	online := c.conn.state.Online()

	info := &model.EngineCumulativeInfo{
		InstanceID: instID,
		Commit:     derefString(st.Commit),
		Started:    online,
	}
	if st.InstanceSince != nil {
		// totals.since is unix SECONDS on the engine wire; the UI consumes ms.
		info.Since = *st.InstanceSince * 1000
	}
	req, prompt, reused, written := ae.CounterBaselines()
	info.TotalsRequests = int64Of(req)
	info.TotalsPrompt = int64Of(prompt)
	info.TotalsCached = int64Of(reused)
	info.TotalsWritten = int64Of(written)
	return info
}

// ChannelAStatus implements collector.ChannelAStatusProvider: the channel-A
// (增量统计) reconciliation state for GET /api/v1/usage/status (PHASE3.5
// contract §七). storage owns the checkpoint baseline / delta / gap ledger
// (channela.go); these are collector-side display anchors. Enabled reflects
// whether channel A is actively committing (the Options.ChannelA switch is on
// AND a DB is wired); LastDeltaRequests / GapCount
// track the last applied delta and the channel-A continuity gaps (counter
// resets) seen this run.
func (c *BasaltCollector) ChannelAStatus() model.ChannelAStatusInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	return model.ChannelAStatusInfo{
		Enabled:           c.chAEnabled && c.db != nil,
		LastDeltaAt:       c.chALastDeltaAt,
		LastDeltaRequests: c.chALastDeltaReqs,
		GapCount:          c.chAGapCount,
		LastError:         c.chALastError,
	}
}

// ChannelBStatus implements collector.ChannelBStatusProvider: the channel-B
// (明细采集) recording state for GET /api/v1/usage/status (PHASE3.5 contract
// §七). RecordedTotal counts this engine instance's rows in request_log (0 when
// no anchor / DB yet). AdaptiveSecs reports the current channel-B cadence: the
// real 3s/30s/120s ladder (contract §四) while /api/monitor is the detail
// source, else the effective /metrics cadence (requests[] fallback). LastError
// is the latest channel-B error (probe/list/content/flush); channel-B failures
// are isolated and never touch the connection state machine or channel A.
func (c *BasaltCollector) ChannelBStatus() model.ChannelBStatusInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := model.ChannelBStatusInfo{
		Enabled:      c.db != nil,
		LastPollAt:   c.lastPollAtMS(),
		AdaptiveSecs: c.chBAdaptiveReport(),
		LastError:    c.chB.lastError,
	}
	if c.db != nil {
		if ae, ok := c.eng.(accountingEngine); ok {
			if instID := ae.InstanceID(); instID != "" {
				if n, err := c.db.CountRequestsByInstance(instID); err == nil {
					st.RecordedTotal = n
				}
			}
		}
	}
	return st
}

// lastPollAtMS renders c.lastPollAt as unix ms (0 = never). Caller must hold
// c.mu. Caller-Tick clock domain: wall clock in production.
func (c *BasaltCollector) lastPollAtMS() int64 {
	if c.lastPollAt.IsZero() {
		return 0
	}
	return c.lastPollAt.UnixMilli()
}

// lastMetricsAtMS renders c.lastMetricsAt as unix ms (0 = never). Caller must
// hold c.mu.
func (c *BasaltCollector) lastMetricsAtMS() int64 {
	if c.lastMetricsAt.IsZero() {
		return 0
	}
	return c.lastMetricsAt.UnixMilli()
}

// derefString returns *s or "" when s is nil (null → empty string semantics
// for the cumulative view; the UI renders "" as absent).
func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// int64Of returns int64(*f) or 0 when f is nil (a totals counter the engine
// never reported renders as 0 in the cumulative view — the engine reports all
// six totals together, so this is a degenerate case, never a silent 0).
// 通道A delta 路径不要用本函数吞 nil：未知字段须走 channelATotalsOf 的
// ChannelAKnownMask（§7.2 null 语义），否则 0 基线会在字段重现时全量 dump。
//
// 精度（v1.0.5 契约 §7.2）：|v| < 2^53 时 float64 的整数值间隔 ≤1 ulp，
// float64→int64 转换精确；超界（≥2^53 ≈ 9e15）后间隔 >1，转换按字符串表示
// 尽力而为（截断到最近可表示值）。引擎计数器（请求数/Token/毫秒）现实量级
// 远低于 2^53：9e15 Token ≈ 单实例lifetime 9000 亿亿 Token，不可达。
func int64Of(f *float64) int64 {
	if f == nil {
		return 0
	}
	return int64(*f)
}
