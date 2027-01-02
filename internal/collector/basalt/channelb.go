// channelb.go — 通道 B:明细行源切换 /api/monitor → request_log +
// request_content(契约 §一/§四/§六/§七)。
//
// 分工红线(与 lead 裁决对齐):
//   - 通道 B 只写 request_log / request_content;绝不写 daily_usage /
//     usage_hourly / collector_checkpoints / usage_gaps(那是通道 A 的)。
//   - 单源切换:auto/on 探测通过 → /api/monitor(每模型 100 条环)是唯一明细
//     行源,requests[](12 条)停产行(OnMetrics 照常维护 seen/lastSeq 供缺口
//     检测);回退(404/401/形状不符/on 不可用)→ requests[] 是行源。deque(100)
//     ⊇ ring(12),首次列表拉取无缝接棒,不丢不重(主键 <instance>:<hex> 幂等)。
//   - 去重(§七):明细主键 = <instance_id>:<hex-id>(compositeRequestID 自动加
//     前缀,幂等)。只提交终态(completed/error)行;进行中(queued/generating)
//     不落库;挤出 deque 的进行中请求计入 gap(deque_overflow)。
//     跨源单行(v1.0.5R3 真缺陷修复):hex 与 r_NNNN 是两个 id 空间,行主键
//     不同,且 started_at 跨源锚点有引擎侧漂移(精确匹配不可靠)——列表源
//     激活期间 requests[] 行缓冲而非直接提交,列表确认/轮询成功 → 结构丢弃
//     (deque ⊇ 环);降级/回退 → 排空提交,辅以 started_at 双向台账
//     (chBHasStart/chBAppendStart)尽力去重:同一请求单行。
//   - 正文(§四):每个新终态 id 拉一次 ?id=X(单飞、每周期 ≤8、404 容忍不重试)
//     → request_content 侧表(UpsertRequestContent);只存 output/reasoning/
//     tool_calls(不存 input 全文)。正文 404 → 行照落、正文缺席。
//   - 自适应频率(§四):唤醒信号免费复用 1s /metrics 的 totals.requests 增量
//     (chBNoticeMetrics)。活跃 3s / 5min 无增量 30s / 30min 120s。通道 B 故障
//     独立退避(连续失败降级回退 requests[]),绝不影响通道 A。
//   - 能力识别(§六,零配置):连接/重连/实例变更探测 GET /api/monitor,按响应
//     形状(capacity≥12、必需字段、model 字段)记能力;404→回退;401→带 key
//     重试一次;正文能力一次 ?id= 确认(每会话 ≤1 次成功)。
//   - 隐私:不保存/打印/SSE 转发正文/API Key。日志只记 id/计数/错误。
//
// Ownership: agent-collector。状态在 c.chB(channelBState),guarded by c.mu。
package basalt

import (
	"encoding/json"
	"log"
	"net/url"
	"strconv"
	"time"

	"tokenmonitor/internal/storage"
)

// channelBState holds the channel B (/api/monitor detail channel)
// state. Guarded by c.mu. Storage owns request_log/request_content; this is
// collector-side polling/dedup/capability state.
type channelBState struct {
	mode string // "" | "auto" | "on" | "off" (Options.MonitorListEnabled)

	// capability / mode resolution
	probed      bool // a probe has resolved this session (list or fallback decided)
	probeDue    bool // probe needed at next pollMonitor (connect edge / instance change / recovery)
	listActive  bool // /api/monitor is the confirmed sole detail-row source
	capacity    int  // engine-reported deque capacity (diagnostic)
	contentOn   bool // ?id= content capability confirmed (output/reasoning/tool_calls)
	contentDone bool // content capability probed once (success or refusal) — §六 ≤1 confirmation

	// polling cadence
	lastListAt   time.Time // last successful /api/monitor list fetch (interval gate)
	lastActivity int64     // unix ms of last observed activity (wake signal)
	adaptiveSecs int       // last-computed ladder step (3/30/120), refreshed at list-poll time for ChannelBStatus
	lastTotals   float64   // last /metrics totals.requests (activity delta detection)
	totalsKnown  bool      // lastTotals is valid
	failures     int       // consecutive list-fetch failures (degradation)
	reprobeAfter time.Time // retry the probe at/after this instant (degraded recovery)
	lastError    *string   // last channel-B error (display; nil = healthy)

	// dedup / tracking (keyed by hex id; reset on instance change)
	instanceID  string
	seen        map[string]struct{}     // terminal hex ids already committed/queued
	inProgress  map[string]int64        // in-flight hex id → first-seen unix ms (deque-eviction detection)
	pendingRows []storage.RequestLogRow // requests[] rows buffered while the probe is pending

	// committedStarts / committedStartsRing 是有界跨源去重台账（FIFO，cap
	// chBCrossLedgerCap）：两个 id 空间（列表源 hex / requests[] r_NNNN）行
	// 主键不同，started_at(ms) 是唯一的跨源连接键。列表源提交 → 记
	// committedStarts（requests[] 提交路径消费）；requests[] 提交 → 记
	// committedStartsRing（列表源提交路径消费）。容量 128 ≥ deque 容量 100，
	// 覆盖整个切换重叠窗口。实例变更随 seen 一起重置。
	committedStarts     []int64
	committedStartsRing []int64

	// staleFilteredStarts 记录列表源被清理水位过滤掉的记录 started_at(ms)
	// （有界，cap chBCrossLedgerCap）：requests[] 的孪生行（同 started_at）
	// 经环路径提交时同样抑制——列表源已证明它是清理前的旧请求。环路径**不**
	// 直接套用水位启发式：迟到完成的低序号请求（seq ≤ 水位、started_at 早于
	// 水位时刻，但本会话从未提交过）与清理复活在环侧不可区分，直接套用会
	// 误杀（Scenario09）；只有列表源实际评估并过滤过的记录才可安全抑制。
	staleFilteredStarts []int64

	// 去重水位时间基准（v1.0.1 §3，见 chBWatermarkLocked）：首次成功读取
	// 水位时冻结 checkpoint.UpdatedAt 为本会话基准。实例变更（新 id-space/
	// 新 checkpoint）时随 seen 一起重置。
	watermarkAtMS   int64
	watermarkSeeded bool

	// content queue
	contentQueue    []string // terminal hex ids awaiting a ?id= fetch
	contentInFlight bool
}

// chBWantsList reports whether channel B should try the /api/monitor list
// source (mode auto/on and a DB is wired). off / no-DB → requests[] rows only.
func (c *BasaltCollector) chBWantsList() bool {
	return c.db != nil && c.chB.mode != "off"
}

// chBNoteError records the latest channel-B error for display (ChannelBStatus).
func (c *BasaltCollector) chBNoteError(err error) {
	msg := err.Error()
	c.chB.lastError = &msg
}

// chBAdaptiveSecs computes the current adaptive list-poll interval (contract
// §四): active 3s / quiet(≥5min no increment) 30s / idle(≥30min) 120s.
func (c *BasaltCollector) chBAdaptiveSecs(now time.Time) int {
	if c.chB.lastActivity == 0 {
		return 120 // no activity ever observed → idle
	}
	idleMS := now.UnixMilli() - c.chB.lastActivity
	switch {
	case idleMS < 5*60*1000:
		return 3
	case idleMS < 30*60*1000:
		return 30
	default:
		return 120
	}
}

// chBAdaptiveReport renders the adaptive interval for ChannelBStatus: the real
// 3/30/120 ladder while the list is the source; the /metrics cadence (the
// effective detail cadence) when channel B fell back to requests[]. Caller
// holds c.mu.
func (c *BasaltCollector) chBAdaptiveReport() int {
	if c.chB.listActive {
		return c.chB.adaptiveSecs
	}
	return int(c.engineMS / 1000)
}

// chBNoticeMetrics feeds the /metrics totals.requests cumulative value into
// channel B's activity wake signal (contract §四: 唤醒信号免费复用 1s /metrics
// 的 totals.requests 增量). Called from applyMetricsResultLocked under c.mu.
// A rising counter (or the first observation) refreshes lastActivity → the
// adaptive ladder snaps back to the 3s active step; a quiet engine decays to
// 30s/120s on its own. Channel A reads the same counter via its own path; this
// only touches chB state.
func (c *BasaltCollector) chBNoticeMetrics(now time.Time) {
	ae, ok := c.eng.(accountingEngine)
	if !ok {
		return
	}
	req, _, _, _ := ae.CounterBaselines()
	if req == nil {
		return
	}
	if !c.chB.totalsKnown || *req > c.chB.lastTotals {
		c.chB.lastActivity = now.UnixMilli() // activity → active ladder
	}
	c.chB.lastTotals = *req
	c.chB.totalsKnown = true
}

// ---------------------------------------------------------------------------
// Tick stage
// ---------------------------------------------------------------------------

// pollMonitor runs the channel B pass: capability probe (when due),
// adaptive-interval list poll, and bounded content fetches. Fetches run outside
// c.mu (same single-flight pattern as pollMetrics); state mutation re-locks.
// Channel B failures are isolated — they never touch the connection state
// machine or channel A (contract §四: 通道 B 故障独立退避).
func (c *BasaltCollector) pollMonitor(now time.Time) {
	c.mu.Lock()
	if !c.chBWantsList() || c.monitorInFlight {
		c.mu.Unlock()
		return
	}
	probeDue := c.chB.probeDue
	c.monitorInFlight = true
	c.monitorDone = make(chan struct{})
	c.mu.Unlock()

	c.chBRunPass(now, probeDue)

	c.mu.Lock()
	c.monitorInFlight = false
	close(c.monitorDone)
	c.mu.Unlock()
}

// chBRunPass performs the probe (when due) + list poll + content poll. The
// probe's list response doubles as the first list poll; content runs after.
func (c *BasaltCollector) chBRunPass(now time.Time, probeDue bool) {
	if probeDue {
		c.chBProbe(now)
	}
	c.chBListPoll(now)
	c.chBContentPoll(now)
}

// ---------------------------------------------------------------------------
// capability probe (§六)
// ---------------------------------------------------------------------------

// chBProbe probes GET /api/monitor shape (connect/reconnect/instance-change/
// recovery). 200 + valid envelope → list source active (the response doubles as
// the first list poll). 404 → fall back to requests[]. 401 → retry once with
// the key (client already sends it; a second 401 means the key is rejected).
// Transient errors → keep the current source and retry after reprobeAfter.
func (c *BasaltCollector) chBProbe(now time.Time) {
	c.mu.Lock()
	c.chB.probeDue = false
	c.chB.reprobeAfter = time.Time{}
	c.mu.Unlock()

	res := c.fetchSync(c.ctx, "/api/monitor")

	c.mu.Lock()
	defer c.mu.Unlock()
	if res.err != nil {
		if res.err.Kind == ErrAuth && c.chB.mode != "on" {
			// 401 → retry once with the key (the client already attaches it;
			// a second attempt covers a transient auth-state race).
			c.mu.Unlock()
			res2 := c.fetchSync(c.ctx, "/api/monitor")
			c.mu.Lock()
			if res2.err == nil {
				c.chBProbeAccepted(res2, now)
				return
			}
			res = res2
		}
		if res.err.Status == 404 {
			c.chBProbeFallback("engine has no /api/monitor (404)", now)
			return
		}
		if res.err.Kind == ErrAuth {
			c.chBProbeFallback("engine rejected the API key for /api/monitor (401)", now)
			return
		}
		// Transient (network/5xx/timeout): keep the current source, retry later.
		c.chB.failures++
		c.chB.reprobeAfter = now.Add(60 * time.Second)
		c.chBNoteError(res.err)
		return
	}
	c.chBProbeAccepted(res, now)
}

// chBProbeAccepted validates the probe envelope and activates the list source.
// Caller holds c.mu.
func (c *BasaltCollector) chBProbeAccepted(res *fetchResult, now time.Time) {
	env, ok := chBShapeCheck(res.body)
	if !ok {
		c.chBProbeFallback("GET /api/monitor shape mismatch (missing requests/capacity/in_flight)", now)
		return
	}
	c.chB.probed = true
	c.chB.listActive = true
	c.chB.capacity = int(*env.Capacity) // shape check guarantees non-nil
	c.chB.failures = 0
	c.chB.lastError = nil
	c.chB.adaptiveSecs = c.chBAdaptiveSecs(now)
	// 列表源接棒为唯一行源：缓冲的 requests[] 行**丢弃**（deque(100) ⊇
	// 环(12)，列表首轮即覆盖同批请求——环行直接提交会因两个 id 空间落
	// 双行，E 9203 缺陷；started_at 跨源锚点存在引擎侧漂移（requests[].time
	// 与 started_at 非同刻），精确匹配不可靠，故用结构丢弃而非匹配去重）。
	// 残余损失：探测未决窗口内完成且已被 deque 挤出的请求（需一个窗口内
	// ≥100 次完成的突发，罕见）。缓冲仅服务于降级窗口（chBListFailure 排空）。
	c.chB.pendingRows = nil
	// The probe's list response IS the first list poll — consume it now.
	c.chBApplyList(env, now)
	c.chB.lastListAt = now // the probe already fetched this window; don't re-poll
	log.Printf("basalt: channel B list source active (/api/monitor capacity=%d)", c.chB.capacity)
}

// chBProbeFallback degrades channel B to the requests[] row source. In "on"
// mode a definitive 404/401/shape failure is fatal (stay on requests[]); a
// transient error keeps probing. Caller holds c.mu.
func (c *BasaltCollector) chBProbeFallback(reason string, now time.Time) {
	c.chB.probed = true
	c.chB.listActive = false
	c.chB.failures++
	c.chB.reprobeAfter = now.Add(60 * time.Second)
	c.chBNoteError(errString(reason))
	log.Printf("basalt: channel B fallback to requests[]: %s", reason)
	// 排空缓冲行 → requests[] 行源（跨源去重：此前列表源激活过并已提交的
	// 请求不重落）。
	c.chBDrainPendingLocked()
}

// chBShapeCheck validates the /api/monitor list envelope AND the per-record
// capability shape (contract §六:133: capacity≥12, required field set, model
// field). An empty list (len==0) is legal — the engine is up with no requests
// yet — so it passes without any record checks. A non-empty list must carry, on
// every record, a non-empty id/state/model; terminal records (completed/error)
// additionally must carry usage/timings/started_at/finished_at (in-progress
// records legitimately lack those, so they are not checked for them).
func chBShapeCheck(body []byte) (chBEnvelope, bool) {
	var env chBEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return env, false
	}
	if env.Requests == nil {
		return env, false
	}
	if env.Capacity == nil || env.InFlight == nil {
		return env, false
	}
	// capacity≥12 hard gate: a deque smaller than the 12-entry requests[] ring
	// has no advantage → shape mismatch → fall back to requests[].
	if *env.Capacity < 12 {
		return env, false
	}
	for _, rec := range env.Requests {
		if strOf(rec["id"]) == "" || strOf(rec["state"]) == "" || strOf(rec["model"]) == "" {
			return env, false // every record needs a non-empty id/state/model
		}
		if isRecordTerminal(rec) {
			// Terminal records must carry the full row-source field set.
			if _, ok := rec["usage"]; !ok {
				return env, false
			}
			if _, ok := rec["timings"]; !ok {
				return env, false
			}
			if _, ok := rec["started_at"]; !ok {
				return env, false
			}
			if _, ok := rec["finished_at"]; !ok {
				return env, false
			}
		}
	}
	return env, true
}

// chBEnvelope is the /api/monitor list response (monitor.py:697-705). Fields
// are exported so encoding/json populates them.
type chBEnvelope struct {
	Requests []map[string]any `json:"requests"`
	InFlight *float64         `json:"in_flight"`
	Capacity *float64         `json:"capacity"`
}

// ---------------------------------------------------------------------------
// adaptive list poll (§四)
// ---------------------------------------------------------------------------

// chBListPoll polls /api/monitor on the adaptive interval and commits the new
// terminal rows. Gated by the ladder (3/30/120s) keyed off lastActivity.
func (c *BasaltCollector) chBListPoll(now time.Time) {
	c.mu.Lock()
	// monitorInFlight is NOT checked here: pollMonitor already single-flights the
	// whole pass (it sets monitorInFlight before calling chBRunPass → chBListPoll),
	// so it is always true at this point by design.
	if !c.chBWantsList() || !c.chB.listActive {
		c.mu.Unlock()
		return
	}
	c.chB.adaptiveSecs = c.chBAdaptiveSecs(now)
	if !c.chB.lastListAt.IsZero() &&
		now.Sub(c.chB.lastListAt) < time.Duration(c.chB.adaptiveSecs)*time.Second {
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()

	res := c.fetchSync(c.ctx, "/api/monitor")

	c.mu.Lock()
	if res.err != nil {
		c.chBListFailure(res.err, now)
		c.mu.Unlock()
		return
	}
	env, ok := chBShapeCheck(res.body)
	if !ok {
		c.chBListFailure(errString("GET /api/monitor shape mismatch"), now)
		c.mu.Unlock()
		return
	}
	c.chB.failures = 0
	c.chB.lastError = nil
	c.chB.lastListAt = now
	c.chBApplyList(env, now)
	// 列表轮询成功 → 丢弃缓冲：deque ⊇ 环，本轮列表已覆盖缓冲行对应的请求
	// （结构丢弃，见 chBProbeAccepted 注释）。缓冲保留给降级窗口。
	c.chB.pendingRows = nil
	c.mu.Unlock()
}

// chBListFailure records a list-fetch failure and, in auto mode after repeated
// failures, degrades to the requests[] source (channel B failure isolation:
// channel A is untouched). Caller holds c.mu.
func (c *BasaltCollector) chBListFailure(err error, now time.Time) {
	c.chB.failures++
	c.chBNoteError(err)
	if c.chB.mode == "on" {
		return // "on": never auto-degrade, just back off and retry
	}
	if c.chB.failures >= 5 {
		// 列表源→requests[] 降级：排空缓冲行（跨源去重——列表源激活期间
		// 已提交的请求不重落；未覆盖的立即提交，不等待）。
		c.chBDrainPendingLocked()
		c.chB.listActive = false
		c.chB.reprobeAfter = now.Add(60 * time.Second)
		log.Printf("basalt: channel B degrading to requests[] after %d list failures", c.chB.failures)
	}
}

// chBRingCommitLocked 是 requests[] 行的统一提交路径（回退/降级稳态与缓冲
// 排空都走这里）：水位抑制（列表源已过滤为清理前旧请求的记录，其环孪生行
// 不复活）+ 跨源去重（started_at 命中列表源台账 → 列表已提交过同一请求，
// 丢弃），提交的行记入环台账（列表源重新激活后反向消费）。
// started_at=0（无开始时刻）无法跨源判定 → 照常提交不记台账（宁可单请求
// 双行，不可误丢）。调用方持 c.mu。
func (c *BasaltCollector) chBRingCommitLocked(rows []storage.RequestLogRow) {
	if len(rows) == 0 {
		return
	}
	// 水位抑制：列表源已评估并过滤为清理前旧请求的记录（staleFilteredStarts），
	// 其环孪生行不得经环路径复活。环路径不直接套用水位启发式（迟到完成的
	// 低序号请求会被误杀——见 staleFilteredStarts 字段注释）。
	out := rows[:0:0]
	for _, r := range rows {
		if r.StartedAt > 0 && chBHasStart(c.chB.staleFilteredStarts, r.StartedAt) {
			continue // 列表源已证明是清理前的旧请求
		}
		if r.StartedAt > 0 && chBHasStart(c.chB.committedStarts, r.StartedAt) {
			continue // 列表源已提交过同一请求
		}
		out = append(out, r)
		if r.StartedAt > 0 {
			c.chB.committedStartsRing = chBAppendStart(c.chB.committedStartsRing, r.StartedAt)
		}
	}
	c.queueRowsLocked(out)
}

// chBDrainPendingLocked 排空缓冲的 requests[] 行（降级/回退出口；经
// chBRingCommitLocked 跨源去重提交。列表确认/轮询成功走结构丢弃，不排空）。
// 调用方持 c.mu。
func (c *BasaltCollector) chBDrainPendingLocked() {
	if len(c.chB.pendingRows) == 0 {
		return
	}
	rows := c.chB.pendingRows
	c.chB.pendingRows = nil
	c.chBRingCommitLocked(rows)
}

// chBHasStart / chBAppendStart 是有界 started_at 台账的成员判定与追加
// （FIFO 淘汰最旧；cap chBCrossLedgerCap）。n ≤ 128，线性扫描即可。
func chBHasStart(ledger []int64, ms int64) bool {
	for _, v := range ledger {
		if v == ms {
			return true
		}
	}
	return false
}

func chBAppendStart(ledger []int64, ms int64) []int64 {
	ledger = append(ledger, ms)
	if over := len(ledger) - chBCrossLedgerCap; over > 0 {
		ledger = ledger[over:]
	}
	return ledger
}

// chBCrossLedgerCap 是跨源去重台账的容量：deque 容量 100（引擎报告，形状
// 门限 ≥12），切换重叠窗口至多覆盖整个 deque；128 留余量。内存可忽略
// （128×8B×2）。
const chBCrossLedgerCap = 128

// chBApplyList processes one /api/monitor list envelope: commit unseen terminal
// rows, track in-flight ids for deque-eviction detection, enqueue content. The
// probe's first response and every adaptive poll funnel through here. Caller
// holds c.mu.
func (c *BasaltCollector) chBApplyList(env chBEnvelope, now time.Time) {
	// Instance anchor moved → reset the id-space trackers (new id namespace).
	if c.chB.instanceID != c.registeredInstance {
		c.chB.instanceID = c.registeredInstance
		c.chB.seen = map[string]struct{}{}
		c.chB.inProgress = map[string]int64{}
		c.chB.contentQueue = nil
		c.chB.watermarkSeeded = false
		c.chB.watermarkAtMS = 0
		c.chB.committedStarts = nil
		c.chB.committedStartsRing = nil
		c.chB.staleFilteredStarts = nil
	}
	if c.chB.seen == nil {
		c.chB.seen = map[string]struct{}{}
	}
	if c.chB.inProgress == nil {
		c.chB.inProgress = map[string]int64{}
	}
	nowMS := now.UnixMilli()

	// 去重水位过滤（v1.0.1 契约 §3）：checkpoint.last_request_id_seq 是当前
	// 实例的持久化去重水位——清理把它推进到清理时刻，而监控重启后进程内
	// seen 表丢失，只有持久化水位能阻止环形列表里清理前的旧请求复活。
	// 每轮读一次（非每请求）。
	wmSeq, wmAt, hasWatermark := c.chBWatermarkLocked(now)

	// Deque-eviction detection: an in-flight id that vanished from the list was
	// evicted before reaching a terminal state → gap (never fabricated).
	current := make(map[string]struct{}, len(env.Requests))
	var rows []storage.RequestLogRow
	for _, rec := range env.Requests {
		hexID, _ := rec["id"].(string)
		if hexID == "" {
			continue
		}
		current[hexID] = struct{}{}
		if !isRecordTerminal(rec) {
			if _, ok := c.chB.inProgress[hexID]; !ok {
				c.chB.inProgress[hexID] = nowMS
			}
			continue // in-progress: not committed, tracked for eviction
		}
		if _, done := c.chB.seen[hexID]; done {
			continue // already committed (idempotent under replay/restart)
		}
		row := mapMonitorRecord(rec, c.registeredInstance)
		// 跨源去重：该请求已由 requests[] 路径以 r_NNNN id 提交（降级窗口
		// 内完成的请求）→ 列表源不再以 hex id 重落一行。标 seen 防止台账
		// 轮换后再次放行。
		if row.StartedAt > 0 && chBHasStart(c.chB.committedStartsRing, row.StartedAt) {
			c.chB.seen[hexID] = struct{}{}
			delete(c.chB.inProgress, hexID)
			continue
		}
		if hasWatermark && isStaleByWatermark(hexID, int64(fnum(rec["started_at"])*1000), wmSeq, wmAt) {
			// 旧请求：seq ≤ 水位且无法证明晚于水位时间基准（清理前的环形列表
			// 残留 / 监控重启后 seen 丢失）。不标 seen——同 id 若以更新的
			// started_at 再现（引擎 id 复用），仍应放行。已到终态，解除
			// in-progress 跟踪（否则日后被挤出 deque 会误记 eviction gap）。
			delete(c.chB.inProgress, hexID)
			// 环路径孪生行抑制台账：列表源已证明该请求是清理前的旧请求。
			if ms := int64(fnum(rec["started_at"]) * 1000); ms > 0 {
				c.chB.staleFilteredStarts = chBAppendStart(c.chB.staleFilteredStarts, ms)
			}
			continue
		}
		c.chB.seen[hexID] = struct{}{}
		delete(c.chB.inProgress, hexID)
		rows = append(rows, row)
		c.chB.contentQueue = append(c.chB.contentQueue, hexID)
	}
	for hexID, firstSeen := range c.chB.inProgress {
		if _, ok := current[hexID]; !ok {
			c.chBEvictionGap(hexID, firstSeen, now)
			delete(c.chB.inProgress, hexID)
		}
	}
	if len(rows) > 0 {
		for _, r := range rows {
			if r.StartedAt > 0 {
				c.chB.committedStarts = chBAppendStart(c.chB.committedStarts, r.StartedAt)
			}
		}
		c.queueRowsLocked(rows)
	}
	if env.InFlight != nil && *env.InFlight > 0 {
		c.chB.lastActivity = nowMS // in-flight work = activity (wake signal)
	}
}

// chBWatermarkLocked 读取本轮 chBApplyList 的去重水位（当前实例
// checkpoint 的 last_request_id_seq）。无 checkpoint（从未观测）、读取失败
// 或 seq ≤ 0（引擎从未报告过带序号的请求 id）→ hasWatermark=false，
// 不过滤（与「从未观测」行为一致，保守放行）。调用方持 c.mu。
//
// 时间基准（wmAt）= 本会话首次列表评估时刻（now——探测/接棒锚点），冻结
// （watermarkSeeded）：晚于该时刻启动的请求必然晚于会话开始 → 不可能是
// 水位计数过的旧请求 → 放行（引擎 id 复用同样放行）。清理删除了行之后，
// 行级 started_at 基准同样不可得，时间是最强证明。
//
// 注意：wmAt 不得取 cp.UpdatedAt——它随通道A 每轮采样推进（每 tick 的
// flush 都重写 checkpoint），首次读取时刻 ≈ 连接后一个轮询间隔，连接后
// 最初数秒内启动的新请求会被误判为「清理前旧请求」过滤掉（E 核验实测：
// 单请求行丢失的竞态根因）。
func (c *BasaltCollector) chBWatermarkLocked(now time.Time) (seq, at int64, ok bool) {
	if c.db == nil || c.registeredInstance == "" {
		return 0, 0, false
	}
	cp, err := c.db.GetCheckpoint(c.registeredInstance)
	if err != nil || cp.LastRequestIDSeq <= 0 {
		return 0, 0, false
	}
	if !c.chB.watermarkSeeded {
		c.chB.watermarkAtMS = now.UnixMilli()
		c.chB.watermarkSeeded = true
	}
	return cp.LastRequestIDSeq, c.chB.watermarkAtMS, true
}

// isStaleByWatermark 报告一个终态请求是否应按去重水位过滤（双重判断）：
//   - 序号解析失败或 ≤ 0 → 不过滤（保守放行，不误杀）；
//   - seq > 水位 → 放行（水位之后的新请求）；
//   - seq ≤ 水位但 started_at 晚于水位时间基准（watermarkAtMS——本会话
//     首次读到水位时的 checkpoint 时刻，见 chBWatermarkLocked）→ 该请求
//     不可能是水位计数过的那条 → 引擎 id 复用，放行；
//   - 其余（started_at 缺失/更早，无法证明是新的）→ 过滤（清理后行已删
//     的情形按同一策略处理，不依赖 request_log 现存行）。
func isStaleByWatermark(requestID string, startedAtMS, watermarkSeq, watermarkAt int64) bool {
	seq, ok := parseRequestSeq(requestID)
	if !ok || seq <= 0 || seq > watermarkSeq {
		return false
	}
	return startedAtMS <= watermarkAt
}

// parseRequestSeq 解析引擎请求 id 的序号（r_NNNN → NNNN，与
// metrics.Engine.LastRequestSeq 同一 id-space 约定）。id 无数字后缀 → ok=false。
func parseRequestSeq(id string) (int64, bool) {
	i := len(id)
	for i > 0 && id[i-1] >= '0' && id[i-1] <= '9' {
		i--
	}
	if i == len(id) {
		return 0, false
	}
	n, err := strconv.ParseInt(id[i:], 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

// chBEvictionGap records a deque_overflow gap: an in-progress request was
// evicted from the 100-entry deque before completing (contract §七: 挤出
// deque 的进行中请求计入 gap). firstSeenMS is the unix ms the id was first
// observed in flight. Caller holds c.mu.
func (c *BasaltCollector) chBEvictionGap(hexID string, firstSeenMS int64, now time.Time) {
	if c.db == nil {
		return
	}
	day := now.Format("2006-01-02")
	note := "in-progress request evicted from the /api/monitor deque before completing (lost, never fabricated)"
	if _, err := c.db.RecordGap("deque_overflow", c.registeredInstance, day, firstSeenMS, now.UnixMilli(), 1, note, now); err != nil {
		log.Printf("basalt: record deque_overflow gap: %v", err)
	}
}

// ---------------------------------------------------------------------------
// content fetch (§四): one ?id= per new terminal id, single-flight, ≤8/tick
// ---------------------------------------------------------------------------

// chBContentPoll fetches the content (request_content) for queued terminal ids.
// Single-flight, ≤8 per tick, 404 tolerated (never retried — the row stands
// without content). The first successful fetch also confirms the content
// capability (§六: one ?id= confirmation per session). Caller must NOT hold
// c.mu (fetches run unlocked).
func (c *BasaltCollector) chBContentPoll(now time.Time) {
	c.mu.Lock()
	if !c.chBWantsList() || !c.chB.listActive || c.chB.contentInFlight || len(c.chB.contentQueue) == 0 {
		c.mu.Unlock()
		return
	}
	// Dequeue up to 8 ids for this tick.
	n := len(c.chB.contentQueue)
	if n > 8 {
		n = 8
	}
	ids := make([]string, n)
	copy(ids, c.chB.contentQueue[:n])
	c.chB.contentQueue = c.chB.contentQueue[n:]
	c.chB.contentInFlight = true
	c.mu.Unlock()

	for _, hexID := range ids {
		c.chBFetchContent(hexID, now)
	}

	c.mu.Lock()
	c.chB.contentInFlight = false
	c.mu.Unlock()
}

// chBFetchContent fetches one request's content view and upserts it. 404 →
// tolerated (row stands, content absent, never retried). Caller runs unlocked.
func (c *BasaltCollector) chBFetchContent(hexID string, now time.Time) {
	q := url.Values{}
	q.Set("id", hexID)
	res := c.fetchSync(c.ctx, "/api/monitor?"+q.Encode())

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.db == nil {
		return
	}
	if res.err != nil {
		if res.err.Status == 404 {
			// 404: content unavailable (evicted / never buffered). Tolerated,
			// never retried. The list row already stands.
			return
		}
		c.chBNoteError(res.err)
		return
	}
	var rec map[string]any
	if err := json.Unmarshal(res.body, &rec); err != nil {
		c.chBNoteError(err)
		return
	}
	// Content capability confirmation (§六): the detail view carries a top-level
	// "input" key the list view strips. One successful confirmation per session.
	if !c.chB.contentDone {
		c.chB.contentDone = true
		if _, hasInput := rec["input"]; hasInput {
			c.chB.contentOn = true
			log.Printf("basalt: channel B content capability confirmed (?id= carries input)")
		} else {
			log.Printf("basalt: channel B content unavailable (engine ignores ?id=)")
		}
	}
	row := storage.RequestContentRow{
		ID:            c.registeredInstance + ":" + hexID,
		Model:         strOf(rec["model"]),
		OutputText:    strOf(rec["output"]),
		ReasoningText: strOf(rec["reasoning"]),
		ToolCallsJSON: toolCallsJSON(rec["tool_calls"]),
		CreatedAt:     now.UnixMilli(),
	}
	if err := c.db.UpsertRequestContent(row); err != nil {
		c.chBNoteError(err)
	}
}

// ---------------------------------------------------------------------------
// record → request_log row mapping (research §6.6 方案 A)
// ---------------------------------------------------------------------------

// mapMonitorRecord converts one /api/monitor list record into a request_log
// row. id = <instance>:<hex> (compositeRequestID is idempotent). Field mapping
// (research §6.6): usage.prompt_tokens→input, usage.completion_tokens→output,
// usage.prompt_tokens_details.cached_tokens→cached, timings.prompt_ms+
// predicted_ms→duration (end-to-end, semantic note in the report),
// timings.predicted_per_second→decode_tok_s, first_token_s→ttft_ms. state
// error→failed else completed (cancel/disconnect indistinguishable, §6.6).
func mapMonitorRecord(rec map[string]any, instanceID string) storage.RequestLogRow {
	hexID, _ := rec["id"].(string)
	row := storage.RequestLogRow{
		ID:               instanceID + ":" + hexID,
		EngineInstanceID: instanceID,
		Model:            strOf(rec["model"]),
		Status:           "completed",
	}
	if state, _ := rec["state"].(string); state == "error" {
		row.Status = "failed"
	}
	if started := fnum(rec["started_at"]); started > 0 {
		row.StartedAt = int64(started * 1000)
	}
	if finished := fnum(rec["finished_at"]); finished > 0 {
		ms := int64(finished * 1000)
		row.EndedAt = &ms
	}
	usage, _ := rec["usage"].(map[string]any)
	timings, _ := rec["timings"].(map[string]any)
	input := int64(fnum(usage["prompt_tokens"]))
	if input == 0 {
		// usage absent (cancelled request) → fall back to timings token counts.
		input = int64(fnum(timings["cache_n"]) + fnum(timings["prompt_n"]))
	}
	row.InputTokens = input
	row.OutputTokens = int64(fnum(usage["completion_tokens"]))
	// total = input + output（与 requests[] 行 buildRequestRow 同口径；
	// cached ⊆ input 不重复计入）。缺失字段时不得落 total=0（E 9203 缺陷）。
	row.TotalTokens = row.InputTokens + row.OutputTokens
	cached := int64(fnum(mapOf(usage["prompt_tokens_details"])["cached_tokens"]))
	if cached == 0 {
		cached = int64(fnum(timings["cache_n"]))
	}
	row.CachedTokens = cached
	if prefill := input - cached; prefill > 0 {
		row.PrefillTokens = &prefill
	}
	// duration: end-to-end wallclock when present, else prompt_ms+predicted_ms.
	if wall := fnum(rec["wallclock_s"]); wall > 0 {
		row.DurationMs = int64(wall * 1000)
	} else {
		row.DurationMs = int64(fnum(timings["prompt_ms"]) + fnum(timings["predicted_ms"]))
	}
	if pps := fnum(timings["predicted_per_second"]); pps > 0 {
		row.DecodeTokS = &pps
	}
	if ttft := fnum(rec["first_token_s"]); ttft > 0 {
		ms := ttft * 1000 // first_token_s is SECONDS; TTFTMs column is milliseconds
		row.TTFTMs = &ms
	}
	if state, _ := rec["state"].(string); state != "" {
		row.FinishReason = &state
	}
	return row
}

// isRecordTerminal reports whether a /api/monitor record is in a terminal
// state (completed/error). queued/generating are in-progress (not committed).
func isRecordTerminal(rec map[string]any) bool {
	state, _ := rec["state"].(string)
	return state == "completed" || state == "error"
}

// strOf renders a JSON value as a string ("" when absent/not a string).
func strOf(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// mapOf narrows a JSON value to map[string]any (nil when absent/not an object).
func mapOf(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

// fnum renders a JSON number as float64 (0 when absent/not a number).
func fnum(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case json.Number:
		f, _ := n.Float64()
		return f
	}
	return 0
}

// toolCallsJSON renders a tool_calls value as compact JSON ("" when absent/nil).
func toolCallsJSON(v any) string {
	if v == nil {
		return ""
	}
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

// errString adapts a reason string to an error for chBNoteError.
func errString(s string) error { return &chBReasonError{msg: s} }

type chBReasonError struct{ msg string }

func (e *chBReasonError) Error() string { return e.msg }
