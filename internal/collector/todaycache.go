// todaycache.go — 「已提交统计快照」共享缓存(v1.0.5 契约 §6:托盘零 DB)。
//
// 背景:托盘 tooltip 每 2s 刷新,旧实现直接 hub.Today() → aggregateToday →
// DB 全链,空闲期也持续打 DB。本缓存把「今日统计」的权威读取收敛到触发点:
//
//   - 统计事务提交(usageevent 路径):事件本身携带提交后 aggregateToday 结果,
//     Set 直接采纳——与权威 DB 值同口径、单一计算源,零额外 DB 读;
//   - 跨天:缓存记录所属统计日,Get 发现日键不符 → 同步走权威口径刷新;
//   - Collector 热重建 / 清理 / 软件启动 / 数据库恢复:Invalidate 标记后
//     由下一次 Get 惰性刷新(或启动期直接 Set 种子值)。
//
// 读取路径(托盘)只读内存:零 DB/HTTP/NVML/历史重算。REST/SSE 的权威读取
// 不受影响,可继续查 DB。缓存无后台 goroutine——刷新全部由触发点同步驱动,
// 生命周期随宿主(stack),无需 Stop。
package collector

import (
	"sync"
	"time"

	"tokenmonitor/internal/model"
)

// TodayStatsDayLayout 是统计日键的格式(与 storage/聚合侧的本地日口径一致)。
const TodayStatsDayLayout = "2006-01-02"

// TodayCache 是「已提交统计快照」的共享缓存(契约 §6)。
// 并发安全:Set/Invalidate/Get 可从任意 goroutine 调用;刷新串行化
// (refreshMu),读取路径无锁竞争热点。
type TodayCache struct {
	mu    sync.RWMutex
	stats model.TodayStats
	day   string // 快照所属统计日(TodayStatsDayLayout)
	ready bool
	// refresh 是唯一的权威计算口径(生产接线 hub.Today → aggregateToday)。
	// 仅在触发点被调用:Get 发现跨天/未就绪、或外部显式刷新;读取路径不调用。
	refresh func(now time.Time) model.TodayStats
	// refreshMu 串行化权威刷新:跨天瞬间多个读者并发 Get 时只做一次 DB 刷新。
	refreshMu sync.Mutex
}

// NewTodayCache 创建缓存。refresh 为权威统计口径(接收时刻,返回今日统计);
// nil 时 Get 恒返回 ok=false(调用方自行回退),Set/Invalidate 仍可用。
func NewTodayCache(refresh func(now time.Time) model.TodayStats) *TodayCache {
	return &TodayCache{refresh: refresh}
}

// Set 由提交侧直接更新(usageevent 事件的 today 字段 / 启动种子值)。
// 事件 today 与权威 DB 值同源(都是提交完成后的 aggregateToday 结果),
// 因此本调用零额外 DB 读。now 决定快照的统计日归属。
func (c *TodayCache) Set(stats model.TodayStats, now time.Time) {
	c.mu.Lock()
	c.stats = stats
	c.day = now.Format(TodayStatsDayLayout)
	c.ready = true
	c.mu.Unlock()
}

// Invalidate 标记快照失效(采集器热重建、保留期清理等改变权威值的场景)。
// 下一次 Get 走权威口径惰性刷新;刷新前的读取方应自行回退(如 hub 快照)。
func (c *TodayCache) Invalidate() {
	c.mu.Lock()
	c.ready = false
	c.mu.Unlock()
}

// Get 返回缓存快照。日键与 now 所属统计日一致且已就绪 → 纯内存读取。
// 未就绪或跨天 → 同步走权威口径刷新(触发点,非读取路径常态);刷新未接线
// 返回 ok=false,调用方回退。
//
// 刷新与 Set 的竞态说明:权威刷新读 DB 期间若有更新的提交 Set 进来,刷新
// 结果可能略旧于该 Set——但 Set 的值必然来自已提交的事务,下一次触发点
// (提交事件/下一次跨天检查)即纠正,托盘 2s 轮询下不可观测。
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
	// 双检:并发读者中可能已有人完成刷新。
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
