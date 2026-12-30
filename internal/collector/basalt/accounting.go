// accounting.go — Phase 3 记账覆盖层(freeze doc §4/§5):实例注册、缺口账本
// (usage_gaps)、检查点(collector_checkpoints)。
//
// Ownership: lead(主代理)。调用点全部在 c.mu 持锁下(polling.go)。
//
// 红线(审计 audit-phase3-basalt.md §11 逐条对应):
//   - 绝不伪造:缺口只记录「无法恢复」的部分;环丢失(TakeLostRequests)
//     记 ring_overflow,绝不回填明细(L2)。
//   - 引擎累计 totals 永不写今日用量(用户红线; Today() 只读 monitor.db)。
//   - 监控前窗口不可恢复:首连绝不用引擎累计回填今日(L3/§11-3)。
//   - 冻结的 engineMetrics seam 不修改:本层通过可选类型断言使用具体
//     *metrics.Engine 的扩展访问器;测试桩未实现扩展时记账静默跳过。
//
// 缺口类型(freeze doc §4.2 / storage.RecordGap):
//
//	ring_overflow   — 12 条环在两次轮询间丢弃了完成请求(affected=丢失数)
//	counter_reset   — totals 计数器回退(无存档重启 / /api/totals-reset)
//	engine_restart  — 顶层 started 变化(引擎服务进程重启)
//	monitor_restart — 监控进程重启且引擎 totals 相对检查点回退(宕机窗口
//	                  完成的请求不可观测,affected=差值上界)
package basalt

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"time"

	"tokenmonitor/internal/model"
	"tokenmonitor/internal/storage"
)

// accountingEngine is the OPTIONAL accounting extension of the frozen
// engineMetrics seam. *metrics.Engine satisfies it; a test stub that does not
// simply opts out of accounting (reconcile/checkpoint skip, never fabricate).
type accountingEngine interface {
	// InstanceID returns the current "<since>-<commit>-<started>" anchor.
	InstanceID() string
	// TakeLostRequests returns-and-clears the ring-overflow count.
	TakeLostRequests() int64
	// TakeCountersReset returns-and-clears the totals-decrease latch.
	TakeCountersReset() bool
	// TakeServerRestart returns-and-clears the started-anchor latch.
	TakeServerRestart() bool
	// CounterBaselines returns the cumulative totals as last observed
	// (nil = never reported). reused/written back the engine-cumulative view.
	CounterBaselines() (requests, prompt, reused, written *float64)
	// LastRequestSeq returns the newest observed request-id sequence.
	LastRequestSeq() int64
}

// reconcileLocked runs the Phase 3 accounting pass after a successful
// OnMetrics: gap-ledger writes for ring losses / counter resets / engine
// restarts, then engine-instance registration + monitor-restart
// reconciliation. Called under c.mu from applyMetricsResultLocked.
func (c *BasaltCollector) reconcileLocked(now time.Time) {
	if c.db == nil {
		return
	}
	ae, ok := c.eng.(accountingEngine)
	if !ok {
		return // stub without the accounting surface: skip, never fabricate
	}
	instID := ae.InstanceID()
	day := now.Format("2006-01-02")
	nowMS := now.UnixMilli()

	// ① ring overflow (audit L2): completions the 12-entry ring dropped
	//    between polls — permanent, recorded, never fabricated.
	if lost := ae.TakeLostRequests(); lost > 0 {
		note := fmt.Sprintf("12-entry requests[] ring dropped %d completion(s) between polls (lost, never fabricated)", lost)
		if _, err := c.db.RecordGap("ring_overflow", instID, day, nowMS-60_000, nowMS, lost, note, now); err != nil {
			log.Printf("basalt: record ring_overflow gap: %v", err)
		}
	}
	// ② counter reset: NOT recorded here anymore. Phase 3.5 channel A
	//    (storage.ApplyChannelADelta, channela.go) is the canonical recorder
	//    of counter_reset gaps: it diffs the engine cumulative totals against
	//    the persisted checkpoint baseline inside the same transaction that
	//    advances the baseline, so it catches every reset the engine-latch
	//    view (TakeCountersReset) would see — plus resets that happen while
	//    the monitor is down. Recording here too would double every reset
	//    (TestAccountingCounterResetGap expects exactly 1). The engine's
	//    TakeCountersReset latch is therefore left unconsumed; nothing else
	//    reads it, so that is harmless.
	// ③ engine server restart: top-level started changed → requests[] id
	//    space restarted at r_0001 (D's three-layer detection, contract §4 ①).
	if ae.TakeServerRestart() {
		note := "engine server process restarted (top-level started changed); requests id-space restarted"
		if _, err := c.db.RecordGap("engine_restart", instID, day, 0, nowMS, 0, note, now); err != nil {
			log.Printf("basalt: record engine_restart gap: %v", err)
		}
	}

	// ④ instance registry (freeze doc §4.1) + monitor-restart reconciliation
	//    (§4.2). The anchor only becomes meaningful once totals.since is seen.
	if instID == "" {
		return
	}
	if instID != c.registeredInstance {
		c.registerInstanceLocked(ae, instID, day, now)
	}
}

// registerInstanceLocked registers (or refreshes) one engine instance in
// engine_instances and runs the monitor-restart checkpoint comparison. Called
// under c.mu; instID must be non-empty and differ from registeredInstance.
func (c *BasaltCollector) registerInstanceLocked(ae accountingEngine, instID, day string, now time.Time) {
	nowMS := now.UnixMilli()
	reqBaseline, _, _, _ := ae.CounterBaselines()
	totalsAtNow := int64(0)
	if reqBaseline != nil {
		totalsAtNow = int64(*reqBaseline)
	}

	existing, err := c.db.GetEngineInstance(instID)
	if err == nil {
		// Known instance (monitor restarted against the SAME engine process):
		// refresh last_seen only — first_seen_at / totals_requests_at_first_seen
		// are preserved by the upsert's ON CONFLICT clause. The engine provides
		// no counter-generation field (audit §3.3), so restart_count keeps its
		// registry meaning (observations of this instance lifetime).
		existing.LastSeenAt = nowMS
		if uerr := c.db.UpsertEngineInstance(existing, now); uerr != nil {
			log.Printf("basalt: refresh engine instance %s: %v", instID, uerr)
		}
		// Monitor-restart reconciliation (freeze doc §4.2): a checkpoint from
		// the previous monitor run anchors what was already recorded. If the
		// engine advanced past it while the monitor was down, the delta is an
		// upper bound on unobservable completions (the 12-entry ring recovers
		// at most 12 of them on the next poll — noted, never assumed).
		if cp, cerr := c.db.GetCheckpoint(instID); cerr == nil {
			if missed := cp.TotalsRequestsAtCheckpoint - totalsAtNow; missed > 0 {
				// totals REGRESSED vs checkpoint → engine restarted without
				// archive (totals zeroed); the window is unobservable.
				note := fmt.Sprintf("monitor restarted; engine totals.requests regressed vs checkpoint (%d completions unobservable — engine restarted without archive)", missed)
				if _, gerr := c.db.RecordGap("monitor_restart", instID, day, cp.UpdatedAt, nowMS, missed, note, now); gerr != nil {
					log.Printf("basalt: record monitor_restart gap: %v", gerr)
				}
			} else if missed < 0 {
				// Engine advanced while the monitor was down: -missed =
				// completions since the checkpoint. Up to 12 are recoverable
				// from the ring; the rest are an upper-bound estimate.
				unobserved := -missed
				note := fmt.Sprintf("monitor was down; engine completed %d request(s) since the last checkpoint (12-entry ring recovers at most 12; remainder unobservable)", unobserved)
				if _, gerr := c.db.RecordGap("monitor_restart", instID, day, cp.UpdatedAt, nowMS, unobserved, note, now); gerr != nil {
					log.Printf("basalt: record monitor_restart gap: %v", gerr)
				}
			}
		}
		c.registeredInstance = instID
		return
	}

	// First observation of this instance by this monitor: register it.
	// 监控前窗口不回填(用户红线):first_seen_at 即记录起点,
	// first_recorded_at 由 MIN(request_log.started_at) 派生。
	info := model.EngineInstanceInfo{
		InstanceID:                instID,
		FirstSeenAt:               nowMS,
		TotalsRequestsAtFirstSeen: totalsAtNow,
	}
	if st := c.eng.Status(); st.InstanceSince != nil {
		info.EngineSince = *st.InstanceSince
	}
	if st := c.eng.Status(); st.Commit != nil {
		info.Commit = *st.Commit
	}
	if st := c.eng.Status(); st.StartedAt != nil {
		info.Started = *st.StartedAt
	}
	if uerr := c.db.UpsertEngineInstance(info, now); uerr != nil {
		log.Printf("basalt: register engine instance %s: %v", instID, uerr)
	}
	c.registeredInstance = instID
}

// writeCheckpointLocked persists the reconciliation anchor after a successful
// CommitRequests: the newest request-id sequence plus the engine totals at
// that moment. Called under c.mu from flushLocked.
//
// SetCheckpoint is a FULL-ROW replace, so this reads the current checkpoint
// first and modifies only the fields this writer owns (LastRequestIDSeq,
// UpdatedAt, and the requests/prompt totals). The Phase 3.5 channel-A baseline
// columns (cached/written/prompt_ms/decode_ms/generation) that
// ApplyChannelADelta advances are carried forward untouched — without the
// read-modify-write they would be zeroed every flush and channel A would
// re-apply the whole cached/written/timing mass on the next tick.
func (c *BasaltCollector) writeCheckpointLocked(now time.Time) {
	if c.db == nil {
		return
	}
	ae, ok := c.eng.(accountingEngine)
	if !ok {
		return
	}
	instID := ae.InstanceID()
	if instID == "" {
		return
	}
	req, prompt, _, _ := ae.CounterBaselines()
	// Read the stored baseline so the channel-A columns survive this write.
	cp, err := c.db.GetCheckpoint(instID)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			// Transient read failure (e.g. SQLITE_BUSY): never fall back to a
			// zero baseline here. SetCheckpoint is a full-row replace, so zero
			// v3 columns would clobber the channel-A baseline and the next tick
			// would re-apply the engine's whole cached mass as one delta (the
			// cache_hit_rate > 1 shape). Skip this write instead; the next
			// flush re-reads and re-writes.
			log.Printf("basalt: read checkpoint %s: %v (skipping write)", instID, err)
			return
		}
		// ErrNoRows (first observation, channel A has not run yet) → start from
		// a zero baseline; ApplyChannelADelta will establish the real one.
		cp = storage.Checkpoint{InstanceID: instID}
	}
	cp.LastRequestIDSeq = ae.LastRequestSeq()
	cp.UpdatedAt = now.UnixMilli()
	if req != nil {
		cp.TotalsRequestsAtCheckpoint = int64(*req)
	}
	if prompt != nil {
		cp.TotalsPromptAtCheckpoint = int64(*prompt)
	}
	if err := c.db.SetCheckpoint(cp); err != nil {
		log.Printf("basalt: write checkpoint: %v", err)
	}
}
