// todaycache.go — 「已提交统计快照」共享缓存（v1.0.5 契约 §6：托盘零 DB；
// v1.0.6 契约 §2：扩展为概览级已提交快照）。
//
// 背景：托盘 tooltip 每 2s 刷新，旧实现直接 hub.Today() → aggregateToday →
// DB 全链，空闲期也持续打 DB。本缓存把「今日统计」的权威读取收敛到触发点：
//
//   - 统计事务提交（usageevent 路径）：事件本身携带提交后 aggregateToday 结果，
//     Adopt 直接采纳——与权威 DB 值同口径、单一计算源，零额外 DB 读；
//   - 跨天：缓存记录所属统计日，Get 发现日键不符 → 同步走权威口径刷新；
//   - Collector 热重建 / 清理 / 软件启动 / 数据库恢复：Invalidate 标记后
//     由下一次 Get 惰性刷新（或启动期直接 Set 种子值）。
//
// 读取路径（托盘/SSE snapshot/REST overview）只读内存：零 DB/HTTP/NVML/历史
// 重算。缓存无后台 goroutine——刷新全部由触发点同步驱动，生命周期随宿主
// （stack），无需 Stop。
//
// v1.0.6 概览级快照（UsageSnapshot）：在 TodayStats 之上携带 overview 端点
// 需要的完整已提交事实（今日完整性/今日缺口/first_recorded/聚合可信标记/
// 发布 revision）。发布分两层：
//
//   - Adopt（usageevent sink，提交成功后）：纯内存采纳事件的 today+completeness
//     ——SSE snapshot 的 Today 块与托盘今日用量即时跟随提交，零 DB 读；
//     revision 置 0（sink 不感知 revision），REST overview 的命中判定
//     依赖 handler 发布的完整快照（见下）。
//   - PublishSnapshot（REST overview 权威重建后）：携带完整字段与发布时
//     revision——同 revision 契约：前端收到 usage_updated(rev N) 后重取
//     overview，命中的快照必然反映 ≤ N 的全部提交。
//
// 失效：Invalidate 同时作废今日统计与概览快照（清理/热重建/DB 恢复）；
// 跨天由日键检查天然作废概览快照（GetSnapshot 日键不符 → 不命中）。
package collector

import (
	"sync"
	"time"

	"tokenmonitor/internal/model"
)

// TodayStatsDayLayout 是统计日键的格式（与 storage/聚合侧的本地日口径一致）。
const TodayStatsDayLayout = "2006-01-02"

// UsageSnapshot 是概览级已提交快照（v1.0.6 契约 §2）：overview 端点与
// SSE snapshot 的同 revision 数据源。完整发布由 PublishSnapshot 完成并置
// snapPublished；Adopt（提交采纳）只更新 Today/Completeness 并作废完整
// 发布标记——REST overview 经 GetPublishedSnapshot 命中（要求完整发布且
// Revision 与当前 usage revision 一致），SSE snapshot 经 GetSnapshot 命中
// （Today 块即时性优先，不要求完整发布）。
type UsageSnapshot struct {
	// Revision 是发布时刻的 usageevent revision（0 = 未完整发布）。
	Revision int64
	// Day 是快照所属统计日（TodayStatsDayLayout）。
	Day string
	// Today 是提交后的今日统计（与 usage_updated 事件 / 托盘同源）。
	Today model.TodayStats
	// Completeness 是今日完整性（complete | partial | estimated_time；
	// 空 = 不可得）。
	Completeness string
	// TodayGaps 是今日缺口明细（空数组 = 无缺口）。
	TodayGaps []model.UsageGap
	// FirstRecordedAt 是统计开始时间（unix ms；0 = 暂无记录）。
	FirstRecordedAt int64
	// AggregatesOK 报告权威聚合查询是否全部成功（false = 数字不可信）。
	AggregatesOK bool
	// PublishedAtMS 是快照发布时刻（unix ms）。
	PublishedAtMS int64
}

// TodayCache 是「已提交统计快照」的共享缓存（契约 §6 + v1.0.6 §2）。
// 并发安全：Set/Adopt/PublishSnapshot/Invalidate/Get 可从任意 goroutine 调用；
// 刷新串行化（refreshMu），读取路径无锁竞争热点。
type TodayCache struct {
	mu    sync.RWMutex
	stats model.TodayStats
	day   string // 快照所属统计日（TodayStatsDayLayout）
	ready bool
	// snap/snapReady 是概览级快照（v1.0.6 §2）。snapReady=true 且日键相符
	// 时 GetSnapshot 命中（纯内存）。
	snap      UsageSnapshot
	snapReady bool
	// snapPublished 标记 snap 是完整发布（PublishSnapshot）且未被更新的
	// 提交（Adopt）作废。REST overview 的命中判定专用：Adopt 后归 false
	// ——否则「无 SSE 客户端 → revision 恒 0」场景下 Adopt 的半份快照
	// （gaps/first_recorded 过期）会冒充完整命中。
	snapPublished bool
	// refresh 是唯一的权威计算口径（生产接线 hub.Today → aggregateToday）。
	// 仅在触发点被调用：Get 发现跨天/未就绪、或外部显式刷新；读取路径不调用。
	refresh func(now time.Time) model.TodayStats
	// refreshMu 串行化权威刷新：跨天瞬间多个读者并发 Get 时只做一次 DB 刷新。
	refreshMu sync.Mutex
}

// NewTodayCache 创建缓存。refresh 为权威统计口径（接收时刻，返回今日统计）；
// nil 时 Get 恒返回 ok=false（调用方自行回退），Set/Invalidate 仍可用。
func NewTodayCache(refresh func(now time.Time) model.TodayStats) *TodayCache {
	return &TodayCache{refresh: refresh}
}

// Set 由提交侧直接更新（usageevent 事件的 today 字段 / 启动种子值）。
// 事件 today 与权威 DB 值同源（都是提交完成后的 aggregateToday 结果），
// 因此本调用零额外 DB 读。now 决定快照的统计日归属。
// 仅更新今日统计；概览快照的 today/completeness 同步采纳（Adopt 语义）。
func (c *TodayCache) Set(stats model.TodayStats, now time.Time) {
	c.Adopt(stats, "", now)
}

// Adopt 采纳一次已提交事务的今日事实（usageevent sink 入口，v1.0.6 §2）：
// 今日统计 + 今日完整性 + 统计日归属，并同步概览快照的对应字段。
// 提交成功后才允许调用（禁止提交前更新对外缓存）。revision 置 0：
// sink 不感知 revision，REST overview 命中判定依赖 handler 发布的完整快照。
// completeness 空 = 事件未携带（快照保留旧值）。
func (c *TodayCache) Adopt(stats model.TodayStats, completeness string, now time.Time) {
	day := now.Format(TodayStatsDayLayout)
	c.mu.Lock()
	c.stats = stats
	c.day = day
	c.ready = true
	c.snap.Today = stats
	c.snap.Day = day
	c.snap.Revision = 0
	if completeness != "" {
		c.snap.Completeness = completeness
	}
	c.snapReady = true
	// 新提交到达：完整发布作废（REST overview 下次请求惰性重建）。
	c.snapPublished = false
	c.mu.Unlock()
}

// PublishSnapshot 发布一份完整概览快照（REST overview 权威重建后调用，
// v1.0.6 §2）：携带 revision 与全部 overview 字段。调用方保证提交成功后发布。
func (c *TodayCache) PublishSnapshot(snap UsageSnapshot) {
	c.mu.Lock()
	c.snap = snap
	c.snapReady = snap.Revision != 0 || snap.PublishedAtMS != 0
	c.snapPublished = c.snapReady
	c.mu.Unlock()
}

// Invalidate 标记快照失效（采集器热重建、保留期清理等改变权威值的场景）。
// 今日统计与概览快照同时作废：下一次 Get/GetSnapshot 走权威口径惰性刷新，
// REST overview 因 revision 不符重建。刷新前的读取方应自行回退。
func (c *TodayCache) Invalidate() {
	c.mu.Lock()
	c.ready = false
	c.snapReady = false
	c.snapPublished = false
	c.mu.Unlock()
}

// Get 返回缓存快照。日键与 now 所属统计日一致且已就绪 → 纯内存读取。
// 未就绪或跨天 → 同步走权威口径刷新（触发点，非读取路径常态）；刷新未接线
// 返回 ok=false，调用方回退。
//
// 刷新与 Set 的竞态说明：权威刷新读 DB 期间若有更新的提交 Set 进来，刷新
// 结果可能略旧于该 Set——但 Set 的值必然来自已提交的事务，下一次触发点
// （提交事件/下一次跨天检查）即纠正，托盘 2s 轮询下不可观测。
func (c *TodayCache) Get(now time.Time) (stats model.TodayStats, ok bool) {
	day := now.Format(TodayStatsDayLayout)
	c.mu.RLock()
	fresh := c.ready && c.day == day
	stats = c.stats
	c.mu.RUnlock()
	if fresh {
		return stats, true
	}
	if c.refresh == nil {
		return model.TodayStats{}, false
	}
	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()
	// 双检：并发读者中可能已有人完成刷新。
	c.mu.RLock()
	fresh = c.ready && c.day == day
	stats = c.stats
	c.mu.RUnlock()
	if fresh {
		return stats, true
	}
	refreshed := c.refresh(now)
	c.Set(refreshed, now)
	return refreshed, true
}

// GetSnapshot 返回概览级已提交快照（v1.0.6 §2）：snapReady 且日键与 now
// 所属统计日一致 → 纯内存命中。未就绪/跨天 → ok=false（调用方回退权威
// 路径，不在此惰性刷新——概览快照的权威重建由 REST overview handler 驱动）。
// SSE snapshot 只消费返回值的 Today 字段（与 REST overview 同 revision）。
func (c *TodayCache) GetSnapshot(now time.Time) (UsageSnapshot, bool) {
	day := now.Format(TodayStatsDayLayout)
	c.mu.RLock()
	ok := c.snapReady && c.snap.Day == day
	snap := c.snap
	c.mu.RUnlock()
	if !ok {
		return UsageSnapshot{}, false
	}
	return snap, true
}

// GetPublishedSnapshot 返回完整发布的概览快照（REST overview 命中判定，
// v1.0.6 §2）：要求 snapPublished（完整发布且未被新提交作废）且日键相符。
// SSE snapshot 用 GetSnapshot（Today 块即时性优先）；overview 用本方法
// （gaps/first_recorded/revision 完整性优先）。
func (c *TodayCache) GetPublishedSnapshot(now time.Time) (UsageSnapshot, bool) {
	day := now.Format(TodayStatsDayLayout)
	c.mu.RLock()
	ok := c.snapPublished && c.snap.Day == day
	snap := c.snap
	c.mu.RUnlock()
	if !ok {
		return UsageSnapshot{}, false
	}
	return snap, true
}
