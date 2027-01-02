// todaycache_test.go — 「已提交统计快照」缓存单测(契约 §6 + v1.0.6 §2)。
// 覆盖:Set 采纳/Get 纯内存读取、跨天惰性刷新、Invalidate 失效刷新、
// 并发 Get 单次刷新、未接线 refresh 的 ok=false 回退、
// 概览级快照(Adopt/PublishSnapshot/GetSnapshot/跨天失效/revision 重置)。
package collector

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tokenmonitor/internal/model"
)

func statsOf(total int64) model.TodayStats {
	return model.TodayStats{
		TotalTokens: total, InputTokens: total, OutputTokens: 0,
		CachedTokens: 0, RequestCount: 1,
	}
}

// TestTodayCacheSetGetPureMemory 验证:Set 之后连续 Get 不再触发权威刷新
// (托盘读取路径零 DB 的缓存侧保证)。
func TestTodayCacheSetGetPureMemory(t *testing.T) {
	var refreshes atomic.Int64
	cache := NewTodayCache(func(time.Time) model.TodayStats {
		refreshes.Add(1)
		return statsOf(42)
	})
	now := time.Now()
	cache.Set(statsOf(7), now)

	for i := 0; i < 100; i++ {
		stats, ok := cache.Get(now)
		if !ok {
			t.Fatalf("Get ok=false, want true(已 Set 且同日)")
		}
		if stats.TotalTokens != 7 {
			t.Fatalf("Get TotalTokens = %d, want 7(Set 值未被覆盖)", stats.TotalTokens)
		}
	}
	if n := refreshes.Load(); n != 0 {
		t.Errorf("热路径权威刷新次数 = %d, want 0(Set 后读取不得触发 DB)", n)
	}
}

// TestTodayCacheCrossDayRefresh 验证:跨天后首次 Get 走权威刷新(触发点),
// 刷新结果带新日键;同一天内后续 Get 纯内存。
func TestTodayCacheCrossDayRefresh(t *testing.T) {
	var refreshes atomic.Int64
	cache := NewTodayCache(func(time.Time) model.TodayStats {
		refreshes.Add(1)
		return statsOf(99)
	})
	day1 := time.Date(2026, 12, 30, 12, 0, 0, 0, time.Local)
	day2 := day1.Add(24 * time.Hour)
	cache.Set(statsOf(1), day1)

	if stats, ok := cache.Get(day2); !ok || stats.TotalTokens != 99 {
		t.Fatalf("跨天首刷 = (%+v, %v), want 权威刷新值 99", stats, ok)
	}
	if n := refreshes.Load(); n != 1 {
		t.Errorf("跨天刷新次数 = %d, want 1", n)
	}
	// 同日后续读取:纯内存,且拿到刷新后的值。
	if stats, _ := cache.Get(day2); stats.TotalTokens != 99 {
		t.Errorf("同日后续 Get = %d, want 99", stats.TotalTokens)
	}
	if n := refreshes.Load(); n != 1 {
		t.Errorf("同日后续读取触发刷新 = %d, want 累计仍 1", n)
	}
}

// TestTodayCacheInvalidateRefresh 验证:Invalidate 后首次 Get 权威刷新,
// 之后恢复纯内存(契约 §6:Collector 热重建/清理触发点)。
func TestTodayCacheInvalidateRefresh(t *testing.T) {
	var refreshes atomic.Int64
	cache := NewTodayCache(func(time.Time) model.TodayStats {
		refreshes.Add(1)
		return statsOf(5)
	})
	now := time.Now()
	cache.Set(statsOf(1), now)
	cache.Invalidate()

	if stats, ok := cache.Get(now); !ok || stats.TotalTokens != 5 {
		t.Fatalf("Invalidate 后首刷 = (%+v, %v), want 刷新值 5", stats, ok)
	}
	if _, ok := cache.Get(now); !ok {
		t.Fatalf("Invalidate 刷新后 Get ok=false, want true")
	}
	if n := refreshes.Load(); n != 1 {
		t.Errorf("刷新次数 = %d, want 1", n)
	}
}

// TestTodayCacheNilRefreshNotReady 验证:refresh 未接线且未 Set 时
// Get 返回 ok=false(调用方回退,不得伪造 0)。
func TestTodayCacheNilRefreshNotReady(t *testing.T) {
	cache := NewTodayCache(nil)
	if _, ok := cache.Get(time.Now()); ok {
		t.Errorf("未接线 refresh 且未 Set:Get ok=true, want false")
	}
	cache.Set(statsOf(3), time.Now())
	if stats, ok := cache.Get(time.Now()); !ok || stats.TotalTokens != 3 {
		t.Errorf("Set 后 Get = (%+v, %v), want (3, true)", stats, ok)
	}
}

// TestTodayCacheConcurrentGetSingleRefresh 验证:并发读者在缓存未就绪时
// 只触发一次权威刷新(双检锁),且全部读到一致结果。
func TestTodayCacheConcurrentGetSingleRefresh(t *testing.T) {
	var refreshes atomic.Int64
	release := make(chan struct{})
	cache := NewTodayCache(func(time.Time) model.TodayStats {
		refreshes.Add(1)
		<-release // 拉长刷新窗口,放大并发竞争
		return statsOf(11)
	})
	now := time.Now()

	const readers = 16
	var wg sync.WaitGroup
	results := make([]int64, readers)
	oks := make([]bool, readers)
	for i := 0; i < readers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			stats, ok := cache.Get(now)
			results[idx], oks[idx] = stats.TotalTokens, ok
		}(i)
	}
	// 等待全部读者进入(至少一个已触发刷新)后放行刷新。
	for {
		if refreshes.Load() > 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	close(release)
	wg.Wait()

	if n := refreshes.Load(); n != 1 {
		t.Errorf("并发刷新次数 = %d, want 1(双检锁失效?)", n)
	}
	for i := 0; i < readers; i++ {
		if !oks[i] || results[i] != 11 {
			t.Errorf("读者 %d = (%d, %v), want (11, true)", i, results[i], oks[i])
		}
	}
}

// TestTodayCacheAdoptSnapshot 验证(v1.0.6 §2):Adopt 纯内存采纳事件的
// today+completeness 并同步概览快照;revision 置 0(handler 命中判定依赖
// 完整发布,Adopt 值不得冒充完整快照)。
func TestTodayCacheAdoptSnapshot(t *testing.T) {
	cache := NewTodayCache(nil)
	now := time.Now()
	cache.Adopt(statsOf(7), "partial", now)

	if stats, ok := cache.Get(now); !ok || stats.TotalTokens != 7 {
		t.Fatalf("Adopt 后 Get = (%+v, %v), want (7, true)", stats, ok)
	}
	snap, ok := cache.GetSnapshot(now)
	if !ok {
		t.Fatal("Adopt 后同日 GetSnapshot ok=false, want true")
	}
	if snap.Today.TotalTokens != 7 || snap.Completeness != "partial" {
		t.Errorf("Adopt 快照 = %+v, want today=7 completeness=partial", snap)
	}
	if snap.Revision != 0 {
		t.Errorf("Adopt 快照 Revision = %d, want 0(sink 不感知 revision)", snap.Revision)
	}
}

// TestTodayCachePublishSnapshotHit 验证:PublishSnapshot 完整发布后
// GetSnapshot 返回全部字段(SSE snapshot 与 REST overview 的同 revision 数据源)。
func TestTodayCachePublishSnapshotHit(t *testing.T) {
	cache := NewTodayCache(nil)
	now := time.Now()
	gaps := []model.UsageGap{{ID: 1, Kind: "timer_miss", Day: now.Format(TodayStatsDayLayout)}}
	cache.PublishSnapshot(UsageSnapshot{
		Revision:        5,
		Day:             now.Format(TodayStatsDayLayout),
		Today:           statsOf(42),
		Completeness:    "complete",
		TodayGaps:       gaps,
		FirstRecordedAt: 123,
		AggregatesOK:    true,
		PublishedAtMS:   now.UnixMilli(),
	})
	snap, ok := cache.GetSnapshot(now)
	if !ok {
		t.Fatal("发布后同日 GetSnapshot ok=false, want true")
	}
	if snap.Revision != 5 || snap.Today.TotalTokens != 42 || snap.Completeness != "complete" ||
		len(snap.TodayGaps) != 1 || snap.FirstRecordedAt != 123 || !snap.AggregatesOK {
		t.Errorf("发布快照 = %+v, want rev=5 today=42 complete gaps=1 first=123 ok=true", snap)
	}
}

// TestTodayCacheSnapshotCrossDayMiss 验证:跨天后概览快照日键不符 →
// 不命中(SSE/REST 回退权威路径,不得把昨日快照当今日)。
func TestTodayCacheSnapshotCrossDayMiss(t *testing.T) {
	cache := NewTodayCache(nil)
	day1 := time.Date(2026, 12, 30, 12, 0, 0, 0, time.Local)
	day2 := day1.Add(24 * time.Hour)
	cache.PublishSnapshot(UsageSnapshot{Revision: 1, Day: day1.Format(TodayStatsDayLayout),
		Today: statsOf(1), PublishedAtMS: day1.UnixMilli()})

	if _, ok := cache.GetSnapshot(day2); ok {
		t.Error("跨天 GetSnapshot ok=true, want false(日键不符)")
	}
	if _, ok := cache.GetSnapshot(day1); !ok {
		t.Error("同日 GetSnapshot ok=false, want true")
	}
}

// TestTodayCacheInvalidateSnapshot 验证:Invalidate 同时作废今日统计与
// 概览快照(清理/热重建触发点,v1.0.6 §2 失效机制)。
func TestTodayCacheInvalidateSnapshot(t *testing.T) {
	cache := NewTodayCache(nil)
	now := time.Now()
	cache.Adopt(statsOf(7), "partial", now)
	cache.Invalidate()

	if _, ok := cache.GetSnapshot(now); ok {
		t.Error("Invalidate 后 GetSnapshot ok=true, want false")
	}
	if _, ok := cache.Get(now); ok {
		t.Error("Invalidate 后 Get ok=true, want false")
	}
}

// TestTodayCacheAdoptAfterPublishResetsRevision 验证:完整发布后又有提交
// (Adopt)——GetPublishedSnapshot 不再命中(REST overview 强制重建),
// GetSnapshot 仍命中(SSE Today 即时性);禁止把发布前的 revision 冒充到
// 采纳后的新数据上。
func TestTodayCacheAdoptAfterPublishResetsRevision(t *testing.T) {
	cache := NewTodayCache(nil)
	now := time.Now()
	cache.PublishSnapshot(UsageSnapshot{Revision: 9, Day: now.Format(TodayStatsDayLayout),
		Today: statsOf(1), PublishedAtMS: now.UnixMilli()})
	cache.Adopt(statsOf(2), "complete", now)

	snap, ok := cache.GetSnapshot(now)
	if !ok {
		t.Fatal("Adopt 后 GetSnapshot ok=false, want true")
	}
	if snap.Revision != 0 {
		t.Errorf("Adopt 后 Revision = %d, want 0(强制重建)", snap.Revision)
	}
	if snap.Today.TotalTokens != 2 {
		t.Errorf("Adopt 后 Today = %d, want 2(采纳值)", snap.Today.TotalTokens)
	}
	// 旧快照的缺口/first_recorded 保留至下次完整发布(SSE 只读 Today,无碍)。
	if snap.Completeness != "complete" {
		t.Errorf("Adopt completeness = %q, want complete", snap.Completeness)
	}
	if _, ok := cache.GetPublishedSnapshot(now); ok {
		t.Error("Adopt 后 GetPublishedSnapshot ok=true, want false(完整发布已作废)")
	}
}

// TestTodayCachePublishedSnapshotHit 验证:GetPublishedSnapshot 命中要求
// 完整发布——Adopt 的半份快照(today/completeness,gaps/first_recorded 缺失)
// 不得冒充完整命中(无 SSE 客户端 revision 恒 0 的冒充路径)。
func TestTodayCachePublishedSnapshotHit(t *testing.T) {
	cache := NewTodayCache(nil)
	now := time.Now()
	cache.Adopt(statsOf(7), "partial", now)
	if _, ok := cache.GetPublishedSnapshot(now); ok {
		t.Error("仅 Adopt 时 GetPublishedSnapshot ok=true, want false")
	}
	cache.PublishSnapshot(UsageSnapshot{Revision: 3, Day: now.Format(TodayStatsDayLayout),
		Today: statsOf(7), Completeness: "partial", PublishedAtMS: now.UnixMilli()})
	snap, ok := cache.GetPublishedSnapshot(now)
	if !ok || snap.Revision != 3 {
		t.Errorf("发布后 GetPublishedSnapshot = (%+v, %v), want (rev=3, true)", snap, ok)
	}
}
