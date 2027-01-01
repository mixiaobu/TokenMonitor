// todaycache_test.go — 「已提交统计快照」缓存单测(契约 §6)。
// 覆盖:Set 采纳/Get 纯内存读取、跨天惰性刷新、Invalidate 失效刷新、
// 并发 Get 单次刷新、未接线 refresh 的 ok=false 回退。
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
