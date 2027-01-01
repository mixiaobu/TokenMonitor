package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/model"
	"tokenmonitor/internal/usageevent"
)

// SSEHub fans collector events out to SSE clients (contract §2).
//
// Design rules (task + contract):
//   - every client owns a buffered channel; a slow client has frames dropped
//     for it instead of blocking the hub;
//   - a new connection immediately receives hello + snapshot;
//   - a `: ping` comment line goes out every 15s;
//   - same-type events are throttled to at most one per 250ms: the first
//     passes immediately, later ones are coalesced and flushed when the
//     window elapses, so the final state is never lost. Coalescing is
//     latest-wins per frame, EXCEPT usage_updated, whose pending slot keeps
//     a decoded payload that arriving frames MERGE into (contract §2:
//     affected_dates union with full-invalidation stickiness, changed_buckets
//     union, request_history_changed OR, aggregates_changed OR, cleanup OR,
//     latest scalar fields win) — a coalesced window must not drop the
//     dates/buckets of
//     the frames it absorbed. The slot also tracks revision coverage
//     (from_revision): contiguous frames extend coverage, a gap resets the
//     coverage start — the merged frame never fakes continuity.
type SSEHub struct {
	mu        sync.Mutex
	clients   map[chan []byte]struct{}
	closed    bool
	intervals func() (int, int)
	// demoMode reports the current data source for the hello frame (demo_mode
	// is no longer statically true). Nil means "unknown" → false.
	demoMode func() bool
	snapshot func() any
	// usageRevision feeds the hello frame's usage_revision: clients baseline
	// their revision filter from it after (re)connect.
	// Nil → 0. Set once at wiring, read by connection goroutines.
	usageRevision func() int64
	// slotsInterval feeds the hello frame's slots_interval_ms (契约 §5:
	// 前端 requests 新鲜度按请求采集间隔判定)。Nil → hello 省略该字段。
	slotsInterval func() int
	// pingInterval is the heartbeat cadence. Defaults to ssePingInterval
	// (15s, contract §2); tests shorten it to observe heartbeats quickly.
	// Assigned at construction (and by same-package tests before the first
	// connection); read by every connection goroutine afterwards.
	pingInterval time.Duration

	// throttle state (guarded by mu)
	lastEmit map[string]time.Time
	pend     map[string][]byte
	pendAt   map[string]time.Time
	// pendUsage is the usage_updated pending slot's DECODED merged payload
	// (contract §2): OnCollectorEvent merges each arriving frame into it
	// instead of overwriting an encoded frame, and flushPending serializes it
	// exactly once. Its window timing lives in pendAt["usage_updated"] like
	// every other type. Nil = nothing pending.
	pendUsage *model.UsageUpdatedEvent

	quit      chan struct{}
	closeOnce sync.Once
	wg        sync.WaitGroup

	// 连接代数与丢帧计数(稳定性验证钩子,经 GET /api/v1/debug/sse 暴露):
	// connections_total 单调累计每次成功注册(重连 = 新连接,代数 +1);
	// dropped_frames 累计慢客户端溢出丢帧。均为累计值,进程生命周期内
	// 不清零;原子读写,不进 mu 临界区。
	connTotal     atomic.Uint64
	droppedFrames atomic.Uint64
}

const (
	sseThrottle     = 250 * time.Millisecond
	sseClientBuffer = 64
	ssePingInterval = 15 * time.Second
	sseFlushTick    = 50 * time.Millisecond
	// throughputEventName 是吞吐事件的 SSE 类型名(延迟链 emitted_at 注入对象)。
	throughputEventName = "throughput"
)

// NewSSEHub builds a hub. intervals feeds the hello payload; demoMode reports
// the hello frame's demo_mode (nil → false, phase-2 production default);
// snapshot feeds the per-connection snapshot event (contract §2).
func NewSSEHub(intervals func() (int, int), demoMode func() bool, snapshot func() any) *SSEHub {
	h := &SSEHub{
		clients:   map[chan []byte]struct{}{},
		intervals: intervals,
		demoMode:  demoMode,
		snapshot:  snapshot,
		lastEmit:  map[string]time.Time{},
		pend:      map[string][]byte{},
		pendAt:    map[string]time.Time{},
		quit:      make(chan struct{}),
	}
	h.pingInterval = ssePingInterval
	h.wg.Add(1)
	go h.flushLoop()
	return h
}

// SetUsageRevisionProvider wires the hello frame's usage_revision source
// : the current revision of the usageevent counter. Clients use it as the
// baseline for discarding stale/out-of-order usage_updated events after
// (re)connect. Nil-safe: without a provider hello reports 0.
func (h *SSEHub) SetUsageRevisionProvider(f func() int64) {
	h.mu.Lock()
	h.usageRevision = f
	h.mu.Unlock()
}

// SetSlotsIntervalProvider wires the hello frame's slots_interval_ms source
// (契约 §5): the request-collection interval (collection.
// slots_interval_ms), which the frontend uses for the requests-freshness
// threshold instead of the engine interval. Nil-safe: without a provider the
// hello frame omits the field and clients keep their fallback.
func (h *SSEHub) SetSlotsIntervalProvider(f func() int) {
	h.mu.Lock()
	h.slotsInterval = f
	h.mu.Unlock()
}

// flushLoop releases coalesced events once their 250ms window elapsed.
func (h *SSEHub) flushLoop() {
	defer h.wg.Done()
	t := time.NewTicker(sseFlushTick)
	defer t.Stop()
	for {
		select {
		case <-h.quit:
			return
		case <-t.C:
			h.flushPending()
		}
	}
}

func (h *SSEHub) flushPending() {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	now := time.Now()
	var frames [][]byte
	for typ, at := range h.pendAt {
		if now.Sub(at) >= sseThrottle {
			frames = append(frames, h.drainPendingLocked(typ)...)
			h.lastEmit[typ] = now
		}
	}
	clients := h.clientListLocked()
	// Broadcast UNDER mu: sends are non-blocking (select+default), so holding
	// mu cannot deadlock, and Shutdown closes the client channels in the SAME
	// critical section as h.closed — a broadcast either ran before the close
	// or observes closed=true, so "send on closed channel" is impossible.
	for _, f := range frames {
		h.broadcastLocked(clients, f)
	}
	h.mu.Unlock()
}

// ServeHTTP implements GET /api/v1/events.
func (h *SSEHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ch := make(chan []byte, sseClientBuffer)
	// Refuse registration once the hub is shut down — otherwise the channel
	// is orphaned in a map nobody closes again, keeping the connection
	// goroutine alive until the client hung up.
	if !h.register(ch) {
		http.Error(w, "SSE hub closed", http.StatusServiceUnavailable)
		return
	}
	defer h.unregister(ch)

	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	_ = rc.Flush()

	// Connection immediately receives hello + snapshot (contract §2).
	engineMS, hardwareMS := 0, 0
	if h.intervals != nil {
		engineMS, hardwareMS = h.intervals()
	}
	demo := false
	if h.demoMode != nil {
		demo = h.demoMode()
	}
	h.mu.Lock()
	usageRev := h.usageRevision
	slotsInterval := h.slotsInterval
	h.mu.Unlock()
	rev := int64(0)
	if usageRev != nil {
		rev = usageRev()
	}
	// One instant for both server_time and server_today: near midnight the two
	// fields must not come from different calendar days.
	now := time.Now()
	hello := map[string]any{
		"server_time": now.UnixMilli(),
		// server_today: the statistics-day authority is the host's local
		// calendar day (contract §4). Same value source as GET /api/v1/health's
		// server_today (time.Now().Format in host timezone) — clients use it to
		// recompute sliding preset ranges across midnight without a client clock.
		"server_today":         now.Format("2006-01-02"),
		"demo_mode":            demo,
		"engine_interval_ms":   engineMS,
		"hardware_interval_ms": hardwareMS,
		"usage_revision":       rev,
	}
	// slots_interval_ms (契约 §5): requests 新鲜度按请求采集间隔判定。
	// 未接线 provider 时省略字段,前端保持兜底默认。
	if slotsInterval != nil {
		if ms := slotsInterval(); ms > 0 {
			hello["slots_interval_ms"] = ms
		}
	}
	if data, err := json.Marshal(hello); err == nil {
		_, _ = fmt.Fprint(w, encodeFrame("hello", data))
	}
	if h.snapshot != nil {
		if data, err := json.Marshal(h.snapshot()); err == nil {
			_, _ = fmt.Fprint(w, encodeFrame("snapshot", data))
		}
	}
	_ = rc.Flush()

	ping := time.NewTicker(h.pingInterval)
	defer ping.Stop()
	for {
		select {
		case frame, ok := <-ch:
			if !ok {
				return
			}
			if _, err := fmt.Fprint(w, string(frame)); err != nil {
				return
			}
			_ = rc.Flush()
		case <-ping.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			_ = rc.Flush()
		case <-r.Context().Done():
			return
		}
	}
}

// OnCollectorEvent implements collector.Listener: throttled broadcast.
// usage_updated takes the payload-merge path (contract §2); every other type
// keeps the latest-frame-wins coalescing.
func (h *SSEHub) OnCollectorEvent(ev collector.Event) {
	if ev.Type == usageevent.EventType {
		if next, ok := ev.Data.(model.UsageUpdatedEvent); ok {
			h.onUsageUpdated(ev.Type, next)
			return
		}
		// Unexpected payload shape (pointer / wrong type): degrade to the
		// generic latest-wins path instead of dropping the frame. Production
		// always emits the value form from usageevent.Notifier.Emit.
	}
	h.onGenericEvent(ev)
}

// onGenericEvent is the shared latest-wins broadcast path: the first frame of
// a window passes through, later frames of the same type overwrite the
// pending slot until the window elapses.
func (h *SSEHub) onGenericEvent(ev collector.Event) {
	data, err := json.Marshal(ev.Data)
	if err != nil {
		return
	}
	if ev.Type == throughputEventName {
		data = stampEmittedAt(data)
	}
	frame := []byte(encodeFrame(ev.Type, data))
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	now := time.Now()
	if last, ok := h.lastEmit[ev.Type]; ok && now.Sub(last) < sseThrottle {
		// Coalesce: keep the latest frame of this type until the window ends.
		h.pend[ev.Type] = frame
		h.pendAt[ev.Type] = now
		h.mu.Unlock()
		return
	}
	h.lastEmit[ev.Type] = now
	clients := h.clientListLocked()
	// S1: broadcast under mu (see flushPending for the invariant).
	// Drain the pending slot FIRST: it is OLDER than this frame — delivering
	// it later (at its own window expiry) would invert per-type order and,
	// when the stream ends, leave a stale tail frame whose payload/revision
	// lags the already-delivered passthrough (F's post-stream tail finding).
	for _, f := range h.drainPendingLocked(ev.Type) {
		h.broadcastLocked(clients, f)
	}
	h.broadcastLocked(clients, frame)
	h.mu.Unlock()
}

// drainPendingLocked empties the pending slot of `typ` (pending frame out,
// slot state cleared) and returns the frame to broadcast — nil when the slot
// is empty. usage_updated serializes its merged payload exactly once here;
// every other type keeps its pre-encoded frame. Callers hold mu and broadcast
// the result. A drained window is consumed, never re-flushed.
func (h *SSEHub) drainPendingLocked(typ string) [][]byte {
	if _, ok := h.pendAt[typ]; !ok {
		return nil
	}
	var frames [][]byte
	if typ == usageevent.EventType {
		if p := h.pendUsage; p != nil {
			if data, err := json.Marshal(*p); err == nil {
				frames = append(frames, []byte(encodeFrame(typ, data)))
			}
		}
		h.pendUsage = nil
	} else if f, ok := h.pend[typ]; ok {
		frames = append(frames, f)
	}
	delete(h.pend, typ)
	delete(h.pendAt, typ)
	return frames
}

// onUsageUpdated implements the usage_updated branch of OnCollectorEvent
// (contract §2): the first frame of a window passes straight through; frames
// arriving inside the window are MERGED into the pending slot's decoded
// payload (latest-wins would drop the absorbed frames' affected_dates /
// changed_buckets — the 101–104 date-loss bug). The merged payload is
// serialized once by flushPending. All state transitions happen under mu, so
// OnCollectorEvent and flushPending never observe a half-merged slot.
func (h *SSEHub) onUsageUpdated(typ string, next model.UsageUpdatedEvent) {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	now := time.Now()
	if last, ok := h.lastEmit[typ]; ok && now.Sub(last) < sseThrottle {
		if h.pendUsage == nil {
			h.pendUsage = &model.UsageUpdatedEvent{
				AffectedDates:  append([]string(nil), next.AffectedDates...),
				ChangedBuckets: append([]model.UsageBucketKey(nil), next.ChangedBuckets...),
				Today:          next.Today,
				Completeness:   next.Completeness,
				// coveredFrom = 首帧 revision：槽的覆盖起点。生产路径单事件
				// 恒 from=rev（Notifier.Emit 统一填），此处显式取 Revision
				// 以免依赖上游填值。
				FromRevision:      next.Revision,
				AggregatesChanged: next.AggregatesChanged,
				Cleanup:           next.Cleanup,
				Revision:          next.Revision,
				UpdatedAt:         next.UpdatedAt,
			}
		} else {
			mergeUsageUpdated(h.pendUsage, next)
		}
		h.pendAt[typ] = now
		h.mu.Unlock()
		return
	}
	h.lastEmit[typ] = now
	clients := h.clientListLocked()
	// S1: broadcast under mu (see flushPending for the invariant).
	// Drain the pending slot first (same ordering/tail rationale as
	// onGenericEvent): the slot is older than this passthrough frame.
	for _, f := range h.drainPendingLocked(typ) {
		h.broadcastLocked(clients, f)
	}
	if data, err := json.Marshal(next); err == nil {
		h.broadcastLocked(clients, []byte(encodeFrame(typ, data)))
	}
	h.mu.Unlock()
}

// mergeUsageUpdated folds one arriving usage_updated frame into the pending
// merged payload (contract §2 rules):
//   - affected_dates: union, deduplicated, ascending; an EMPTY array on ANY
//     frame means full invalidation and is sticky — the merged result stays
//     empty (a later date-specific frame must not downgrade it);
//   - changed_buckets: union, deduplicated by (day, hour);
//   - request_history_changed: logical OR;
//   - aggregates_changed: logical OR — a window may absorb both
//     aggregate-changing (channel-A / history-all) and detail-only (channel-B
//     / requests-only) commits; "any frame changed aggregates" is exactly
//     what the client needs to know to refresh aggregates. Latest-wins would
//     wrongly report false for an A-then-B ordering (aggregates DID change
//     inside the window), while OR is never wrong in the other direction:
//     false only when NO frame in the window touched aggregates;
//   - cleanup: logical OR — a window that absorbed any
//     cleanup commit must stay flagged as cleanup, or clients on a non-first
//     page would keep showing deleted records (same policy as
//     aggregates_changed);
//   - from_revision: next.Revision == pending.Revision+1 extends
//     coverage (coveredFrom stays); otherwise the coverage start RESETS to
//     next.Revision — the gap in between is real and must not be faked into
//     continuity by min/max, so clients can tell "merged contiguous" from
//     "frames lost" via from_revision vs their applied revision;
//   - today / completeness / revision / updated_at: the arriving (latest)
//     frame wins (the Notifier serializes emission under emitMu, so frames
//     reach the hub in ascending revision order).
//
// The caller holds mu; `pending` is never aliased by the incoming frame's
// slices (the pending slot copies on creation, unions allocate fresh).
func mergeUsageUpdated(pending *model.UsageUpdatedEvent, next model.UsageUpdatedEvent) {
	switch {
	case len(pending.AffectedDates) == 0 || len(next.AffectedDates) == 0:
		// Full invalidation on either side → the merged frame stays full.
		pending.AffectedDates = []string{}
	default:
		pending.AffectedDates = mergeSortedStrings(pending.AffectedDates, next.AffectedDates)
	}
	pending.ChangedBuckets = mergeUsageBuckets(pending.ChangedBuckets, next.ChangedBuckets)
	pending.RequestHistoryChanged = pending.RequestHistoryChanged || next.RequestHistoryChanged
	pending.AggregatesChanged = pending.AggregatesChanged || next.AggregatesChanged
	// cleanup 取 OR（与 aggregates_changed 同策略）：
	// 窗口内任一帧来自清理事务，合并帧即 cleanup=true——客户端据此强制
	// 全量重取，漏报会让已删记录留在非首页视图中。
	pending.Cleanup = pending.Cleanup || next.Cleanup
	if next.Revision == pending.Revision+1 {
		// 连续覆盖：延展，coveredFrom 不变（合并帧 from=首帧、rev=最新）。
	} else {
		// 真实缺口（如 next.Revision > pending.Revision+1）：覆盖起点重置为
		// 新帧 revision——缺口不靠 min/max 伪装连续，序列化 from=coveredFrom、
		// rev=最新，客户端按 from > applied+1 判定真缺口。
		pending.FromRevision = next.Revision
	}
	pending.Today = next.Today
	pending.Completeness = next.Completeness
	pending.Revision = next.Revision
	pending.UpdatedAt = next.UpdatedAt
}

// mergeSortedStrings unions two date slices into a fresh ascending,
// duplicate-free slice. Producers emit sorted unique output (basalt
// sortedDayKeys / storage res.Days), but the explicit sort keeps the merged
// frame deterministic and correct regardless of input order — a duplicate or
// unordered date would otherwise silently survive into the wire frame.
func mergeSortedStrings(a, b []string) []string {
	out := make([]string, 0, len(a)+len(b))
	out = append(out, a...)
	out = append(out, b...)
	sort.Strings(out)
	if len(out) == 0 {
		return out
	}
	j := 0
	for i := 1; i < len(out); i++ {
		if out[i] != out[j] {
			j++
			out[j] = out[i]
		}
	}
	return out[:j+1]
}

// mergeUsageBuckets unions two bucket-key slices, deduplicating by (day,
// hour). Result order: first-seen order, which keeps the deterministic
// ascending producer order when both inputs are ascending.
func mergeUsageBuckets(a, b []model.UsageBucketKey) []model.UsageBucketKey {
	seen := make(map[model.UsageBucketKey]struct{}, len(a)+len(b))
	out := make([]model.UsageBucketKey, 0, len(a)+len(b))
	for _, src := range [2][]model.UsageBucketKey{a, b} {
		for _, k := range src {
			if _, dup := seen[k]; dup {
				continue
			}
			seen[k] = struct{}{}
			out = append(out, k)
		}
	}
	return out
}

// NotifySettingsChanged broadcasts settings_changed (contract §2). Not
// throttled — it follows a user action and must land immediately.
func (h *SSEHub) NotifySettingsChanged(s model.Settings) {
	data, err := json.Marshal(map[string]any{"settings": s})
	if err != nil {
		return
	}
	frame := []byte(encodeFrame("settings_changed", data))
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.lastEmit["settings_changed"] = time.Now()
	clients := h.clientListLocked()
	// S1: broadcast under mu (see flushPending for the invariant).
	h.broadcastLocked(clients, frame)
	h.mu.Unlock()
}

// NotifyRelisten broadcasts relisten: the built-in HTTP
// service is moving to a new listen address (PUT /settings changed
// network.port / network.bind_address and the hot re-listen succeeded).
// Clients on the OLD address receive this frame while the old server is
// still draining, so they can reconnect to base_url instead of dying on a
// closed socket. Not throttled — it follows a user action.
//
// Payload: {"addr":"host:port","base_url":"http://host:port"}. The addr is
// a JoinHostPort form, so IPv6 hosts keep their brackets.
//
// base_url is the LOCAL view of the new origin (baseURLFromAddr): a wildcard
// bind maps to 127.0.0.1 because the desktop window lives on this machine
// and dials the absolute base_url. It is NOT a universal connect target —
// LAN clients must KEEP their own page hostname and adopt only the new PORT
// from addr (frontend/src/api/sse.ts does exactly that: same-origin
// re-derivation + navigation for plain browsers, absolute base_url for the
// Wails window). See newCORSHandler in server.go for the matching story.
func (h *SSEHub) NotifyRelisten(newAddr string) {
	// Canonicalize the origin the same way index.html injection does
	// (baseURLFromAddr): a wildcard bind (0.0.0.0/::) becomes 127.0.0.1 so the
	// reconnecting EventSource dials a routable loopback origin, not 0.0.0.0.
	baseURL := baseURLFromAddr(newAddr)
	if baseURL == "" {
		baseURL = "http://" + newAddr
	}
	data, err := json.Marshal(map[string]any{
		"addr":     newAddr,
		"base_url": baseURL,
	})
	if err != nil {
		return
	}
	frame := []byte(encodeFrame("relisten", data))
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.lastEmit["relisten"] = time.Now()
	clients := h.clientListLocked()
	// S1: broadcast under mu (see flushPending for the invariant).
	h.broadcastLocked(clients, frame)
	h.mu.Unlock()
}

// Shutdown closes the hub: pending frames are dropped and every client
// channel is closed so connection goroutines exit.
func (h *SSEHub) Shutdown() {
	h.closeOnce.Do(func() {
		close(h.quit)
		h.mu.Lock()
		h.closed = true
		clients := h.clientListLocked()
		h.clients = map[chan []byte]struct{}{}
		// Drop pending coalescing state with the client set: a flush racing
		// the shutdown must never re-serialize a frame nobody will receive.
		h.pend = map[string][]byte{}
		h.pendAt = map[string]time.Time{}
		h.pendUsage = nil
		// Closing the channels INSIDE the mu critical section makes `closed`
		// and the channel states one atomic transition.
		// Closing them after unlocking would let an event handler copy the
		// client list, get descheduled, and then send on an already-closed
		// channel → panic: send on closed channel (reachable in production —
		// collector events arrive ~1/s and overlap any shutdown window).
		for _, ch := range clients {
			close(ch)
		}
		h.mu.Unlock()
		h.wg.Wait()
	})
}

// ClientCount returns the number of connected clients (tests).
func (h *SSEHub) ClientCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}

// register adds a client channel and reports whether the hub accepted it
// (false = already shut down; S2: ServeHTTP must then drop the connection
// instead of parking the channel in a dead map).
func (h *SSEHub) register(ch chan []byte) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return false
	}
	h.clients[ch] = struct{}{}
	h.connTotal.Add(1)
	return true
}

func (h *SSEHub) unregister(ch chan []byte) {
	h.mu.Lock()
	delete(h.clients, ch)
	h.mu.Unlock()
}

// clientListLocked snapshots the client set. Caller holds mu.
func (h *SSEHub) clientListLocked() []chan []byte {
	out := make([]chan []byte, 0, len(h.clients))
	for ch := range h.clients {
		out = append(out, ch)
	}
	return out
}

// broadcastLocked sends one frame to every client; slow clients drop frames
// instead of blocking the hub.
func (h *SSEHub) broadcastLocked(clients []chan []byte, frame []byte) {
	for _, ch := range clients {
		select {
		case ch <- frame:
		default: // slow client: drop
			h.droppedFrames.Add(1)
		}
	}
}

// SSEStats 是 SSE hub 的验证诊断快照(GET /api/v1/debug/sse)。
type SSEStats struct {
	// Clients 是当前存活的 /api/v1/events 连接数。
	Clients int
	// ConnectionsTotal 是累计成功注册数(连接代数):每次新建/重连 +1,
	// 验证脚本据此断言「每次断线恢复都建立了新连接」。
	ConnectionsTotal uint64
	// DroppedFrames 是累计丢帧数:客户端缓冲(64 帧)满时新帧被丢弃,
	// 验证脚本据此观察高压/慢客户端下的帧丢失。
	DroppedFrames uint64
}

// Stats 返回 hub 的诊断快照(与 ClientCount 同锁读取 clients,
// 两个计数为原子读)。
func (h *SSEHub) Stats() SSEStats {
	return SSEStats{
		Clients:          h.ClientCount(),
		ConnectionsTotal: h.connTotal.Load(),
		DroppedFrames:    h.droppedFrames.Load(),
	}
}

// encodeFrame builds one SSE frame: "event: <name>\ndata: <json>\n\n".
func encodeFrame(name string, data []byte) string {
	return "event: " + name + "\ndata: " + string(data) + "\n\n"
}

// stampEmittedAt 向吞吐帧的 JSON 对象注入 emitted_at(unix ms):SSE hub
// 侧发送时刻,延迟链的第三跳(sampled_at → processed_at → emitted_at →
// 前端接收时刻,契约 R2 §2.5)。各字段以 json.RawMessage 原样保留,数字
// 不经浮点往返(无精度损失);非对象负载或任何失败原样返回(不注入)。
//
// 语义边界:进入 250ms 合并窗口的帧携带首帧到达时刻(flush 延迟不计入);
// 吞吐按采集周期(秒级)发射,实际几乎恒直通,直通时刻即发送时刻。
// 旧后端缺省该字段时,前端以 processed_at 为发送+网络耗时上界。
func stampEmittedAt(data []byte) []byte {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return data
	}
	stamp, err := json.Marshal(time.Now().UnixMilli())
	if err != nil {
		return data
	}
	fields["emitted_at"] = stamp
	out, err := json.Marshal(fields)
	if err != nil {
		return data
	}
	return out
}
