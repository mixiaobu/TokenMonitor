// Package usageevent 是统计提交后 usage_updated 事件的唯一发布路径
// （v1.0.1 契约 §2）：通道A/通道B 的采集提交、清理提交都经此发布。
//
// 设计要点：
//   - revision 为进程内原子计数器（从 1 起单调递增），前端据此丢弃乱序/
//     重复/重启后的旧事件；SSE hello 帧携带同一计数器作为重连基线。
//   - Emit 只在已接监听器时递增 revision：未接线时计数器保持 0，
//     hello 基线与事件序列始终一致。
//   - 发布经 collector.Listener（SSEHub）进入既有的 250ms 同类型合并通道，
//     不另建节流。
//   - NotifyUsageUpdated 适配 api.UsageNotifier（清理发布点），采集器侧
//     用 Emit；两条入口共享同一计数器与监听器。
package usageevent

import (
	"sync"
	"sync/atomic"
	"time"

	"tokenmonitor/internal/api"
	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/model"
)

// EventType 是 SSE 事件名（前端 sse.ts 按此绑定）。
const EventType = "usage_updated"

// UsageUpdatedFields 携带一次发布的事变内容（提交侧已知的事实）；
// revision 与 updated_at 由 Notifier.Emit 自动填充，from_revision 由
// Emit 填为本帧 revision（单事件 from=rev；合并槽的覆盖起点由 SSE hub
// 维护，Notifier 不感知槽）。
type UsageUpdatedFields struct {
	// AffectedDates 是受影响的本地自然日（YYYY-MM-DD）。
	AffectedDates []string
	// Today 是提交后的今日统计；nil → 事件内 today 为 null（不可得）。
	Today *model.TodayStats
	// ChangedBuckets 是本次落库的小时桶；空表示无小时级变化。
	ChangedBuckets []model.UsageBucketKey
	// RequestHistoryChanged 表示 request_log 变化（明细表需要刷新）。
	RequestHistoryChanged bool
	// AggregatesChanged 表示本次提交改动了 daily_usage/usage_hourly
	// （v1.0.2 契约 §2）：通道A 增量提交与清理 history/all = true；
	// 仅明细提交（通道B 行、清理 requests-only）= false。
	AggregatesChanged bool
	// Cleanup 表示本次提交来自清理事务（v1.0.2 §2 追加裁定）：清理删除
	// request_log/聚合行，affected_dates 无法与普通通道提交区分，客户端
	// 据此强制全量重取（不论当前页/排序）。采集器通道提交恒 false。
	Cleanup bool
	// Completeness 是今日完整性（complete | partial | estimated_time）；
	// 空串 → 事件省略该字段。
	Completeness string
}

// Notifier 持有全局 revision 计数器并向监听器发布事件。
// 监听器即 collector.Listener（生产环境为 SSEHub）。
type Notifier struct {
	revision atomic.Int64

	mu       sync.RWMutex
	listener collector.Listener
	// todaySink 是「已提交统计快照」缓存的更新入口（契约 v1.0.5 §6 +
	// v1.0.6 §2）：事件携带的 today/completeness 与权威 DB 值同源（提交
	// 完成后的 aggregateToday 结果），缓存直接采纳即与权威值同口径、零额外
	// DB 读。启动接线一次，之后只读。completeness 空串 = 事件未携带。
	todaySink func(model.TodayStats, string)
	// emitMu 串行化「取号 + 广播」：采集器的 tick 循环与轮询循环可能并发
	// 排空提交队列，若取号与广播分离，并发广播会乱序（客户端看到 31 在 32
	// 之后）。广播为非阻塞发送（select+default），持锁成本可忽略。
	emitMu sync.Mutex
}

// NewNotifier 创建未接线的发布器（revision 从 0 起）。
func NewNotifier() *Notifier {
	return &Notifier{}
}

// SetListener 接线事件目标（SSEHub）；nil 解除接线。
// 通常在启动阶段、采集开始前调用一次。
func (n *Notifier) SetListener(l collector.Listener) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.listener = l
}

// SetTodaySink 接线「已提交统计快照」缓存更新（契约 v1.0.5 §6 + v1.0.6 §2）：
// 每次发布携带 today 时同步采纳（与 SSE 监听器无关——缓存更新不依赖是否有
// SSE 客户端）。completeness 参数为事件的今日完整性（空串 = 未携带）。
// nil 解除接线。启动阶段调用一次。
func (n *Notifier) SetTodaySink(f func(model.TodayStats, string)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.todaySink = f
}

// CurrentRevision 返回已发布的最大 revision（0 = 尚未发布）。
// SSE hello 帧用它填充 usage_revision。
func (n *Notifier) CurrentRevision() int64 {
	return n.revision.Load()
}

// NotifyUsageUpdated 适配 api.UsageNotifier（清理提交成功后调用，
// 契约 §2 发布点 3）：把 api 层字段转换为权威 UsageUpdatedFields 并发布，
// 返回发布的 revision（0 = 未接线，未发布）。
func (n *Notifier) NotifyUsageUpdated(f api.UsageUpdateFields) int64 {
	return n.Emit(UsageUpdatedFields{
		AffectedDates:         f.AffectedDates,
		Today:                 f.Today,
		ChangedBuckets:        convertBucketKeys(f.ChangedBuckets),
		RequestHistoryChanged: f.RequestHistoryChanged,
		AggregatesChanged:     f.AggregatesChanged,
		Cleanup:               f.Cleanup,
		Completeness:          f.Completeness,
	})
}

// Emit 组装 model.UsageUpdatedEvent（自动填 revision/from_revision/updated_at）
// 并发布 collector.Event{Type: "usage_updated"}，返回发布的 revision。
// 未接监听器时为空操作（不消耗 revision，返回 0）。切片字段为 nil 时
// 规范化为空数组，保证 JSON 侧永远是数组而非 null。
// 取号与广播在同一临界区内：并发调用下 revision 顺序即广播顺序。
func (n *Notifier) Emit(f UsageUpdatedFields) int64 {
	n.mu.RLock()
	l := n.listener
	sink := n.todaySink
	n.mu.RUnlock()
	// 快照缓存更新不依赖监听器接线（无 SSE 客户端时缓存照常推进）。
	if sink != nil && f.Today != nil {
		sink(*f.Today, f.Completeness)
	}
	if l == nil {
		return 0
	}
	n.emitMu.Lock()
	defer n.emitMu.Unlock()
	rev := n.revision.Add(1)
	ev := model.UsageUpdatedEvent{
		Revision: rev,
		// 单事件直通语义：本帧覆盖 from = rev（契约 v1.0.2 §2）。
		// 合并槽的 coveredFrom 由 SSE hub 在合并路径维护。
		FromRevision:          rev,
		UpdatedAt:             time.Now().UnixMilli(),
		AffectedDates:         emptyIfNilStrings(f.AffectedDates),
		Today:                 f.Today,
		ChangedBuckets:        emptyIfNilBuckets(f.ChangedBuckets),
		RequestHistoryChanged: f.RequestHistoryChanged,
		AggregatesChanged:     f.AggregatesChanged,
		Cleanup:               f.Cleanup,
		Completeness:          f.Completeness,
	}
	l.OnCollectorEvent(collector.Event{Type: EventType, Data: ev})
	return rev
}

// convertBucketKeys 把 api 层的小时桶键转换为权威 model 类型。
func convertBucketKeys(keys []api.UsageBucketKey) []model.UsageBucketKey {
	if keys == nil {
		return nil
	}
	out := make([]model.UsageBucketKey, len(keys))
	for i, k := range keys {
		out[i] = model.UsageBucketKey{Day: k.Day, Hour: k.Hour}
	}
	return out
}

func emptyIfNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func emptyIfNilBuckets(b []model.UsageBucketKey) []model.UsageBucketKey {
	if b == nil {
		return []model.UsageBucketKey{}
	}
	return b
}
