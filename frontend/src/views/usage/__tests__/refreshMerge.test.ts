// 用量页刷新合并原语测试(契约 v1.0.2 §2/§5/§6):
// 全量失效粘滞、最大等待合并(高频不无限推迟)、在途去重(脏补发/不重叠/不饿死)。
// 事件注入用假时钟模拟,不请求真实后端。
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  createDedupRunner,
  createInvalidationBuffer,
  createMergeScheduler,
  intersectsQueryRange,
  type UsageUpdatedLike,
  type InvalidationSnapshot,
} from '../refreshMerge'

function ev(dates: string[], historyChanged = false): UsageUpdatedLike {
  return { affected_dates: dates, request_history_changed: historyChanged }
}

describe('createInvalidationBuffer(全量失效三态合并,契约 §5)', () => {
  it('全量失效粘滞:后续普通日期事件不得降级', () => {
    const buf = createInvalidationBuffer()
    buf.merge(ev([])) // 全量失效(清理类事件)
    buf.merge(ev(['2026-12-30'])) // 后续普通事件
    buf.merge(ev(['2026-12-29'], true))
    const snap = buf.take()
    expect(snap.allInvalidated).toBe(true) // 粘滞,未被降级
    expect(snap.affectedDates.sort()).toEqual(['2026-12-29', '2026-12-30'])
    expect(snap.historyChanged).toBe(true)
  })

  it('take 后三态复位;清空后立即新增只产生新的全量', () => {
    const buf = createInvalidationBuffer()
    buf.merge(ev([], true))
    const first = buf.take()
    expect(first).toEqual({ allInvalidated: true, affectedDates: [], historyChanged: true })
    // 复位后:清空后立即新增 → 新的具体日期事件,不携带旧全量
    buf.merge(ev(['2027-01-01']))
    const second = buf.take()
    expect(second.allInvalidated).toBe(false)
    expect(second.affectedDates).toEqual(['2027-01-01'])
    expect(second.historyChanged).toBe(false)
  })

  it('具体日期取并集去重', () => {
    const buf = createInvalidationBuffer()
    buf.merge(ev(['2026-12-30', '2026-12-29']))
    buf.merge(ev(['2026-12-30']))
    const snap = buf.take()
    expect(snap.affectedDates.sort()).toEqual(['2026-12-29', '2026-12-30'])
  })

  it('reset 丢弃未 flush 内容', () => {
    const buf = createInvalidationBuffer()
    buf.merge(ev([], true))
    buf.reset()
    expect(buf.hasPending).toBe(false)
    expect(buf.take()).toEqual({ allInvalidated: false, affectedDates: [], historyChanged: false })
  })

  it('intersectsQueryRange:全量恒交集;具体日期按字典序判交集', () => {
    expect(intersectsQueryRange({ allInvalidated: true, affectedDates: [], historyChanged: false }, '2026-12-01', '2026-12-31')).toBe(true)
    expect(intersectsQueryRange({ allInvalidated: false, affectedDates: ['2026-12-25'], historyChanged: false }, '2026-12-01', '2026-12-31')).toBe(true)
    expect(intersectsQueryRange({ allInvalidated: false, affectedDates: ['2026-11-30'], historyChanged: false }, '2026-12-01', '2026-12-31')).toBe(false)
    expect(intersectsQueryRange({ allInvalidated: false, affectedDates: [], historyChanged: false }, '2026-12-01', '2026-12-31')).toBe(false)
  })
})

describe('createMergeScheduler(带最大等待的合并,契约 §2)', () => {
  beforeEach(() => {
    vi.useFakeTimers()
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  it('首事件建立截止,后续事件不重置截止(无无限推迟)', () => {
    let flushes = 0
    const sched = createMergeScheduler({
      windowMs: 250,
      onFlush: () => {
        flushes += 1
      },
    })
    sched.push() // t=0
    vi.advanceTimersByTime(200)
    sched.push() // t=200:不得把截止推迟到 450
    vi.advanceTimersByTime(49) // t=249:仍未 flush
    expect(flushes).toBe(0)
    vi.advanceTimersByTime(1) // t=250:首事件截止到达
    expect(flushes).toBe(1)
    sched.dispose()
  })

  it('单事件及时更新:恰在窗口后 flush 一次', () => {
    let flushes = 0
    const sched = createMergeScheduler({ windowMs: 250, onFlush: () => (flushes += 1) })
    sched.push()
    vi.advanceTimersByTime(250)
    expect(flushes).toBe(1)
    vi.advanceTimersByTime(5000)
    expect(flushes).toBe(1) // 无新事件不再 flush
    sched.dispose()
  })

  /**
   * 高频事件注入:每 intervalMs 一个事件,持续 durationMs(假时钟单调推进)。
   * 返回 flush 次数、首条 flush 延迟(相对首事件)、相邻 flush 最大间隔。
   */
  function runHighFrequency(intervalMs: number, durationMs: number): {
    flushes: number
    firstFlushAt: number
    maxGapBetweenFlushes: number
  } {
    let flushes = 0
    let firstFlushAt = -1
    let lastFlushAt = 0
    let maxGap = 0
    const sched = createMergeScheduler({
      windowMs: 250,
      onFlush: () => {
        flushes += 1
        const t = Date.now()
        if (firstFlushAt < 0) firstFlushAt = t
        else maxGap = Math.max(maxGap, t - lastFlushAt)
        lastFlushAt = t
      },
    })
    vi.setSystemTime(0)
    for (let t = 0; t < durationMs; t += intervalMs) {
      sched.push()
      vi.advanceTimersByTime(intervalMs)
    }
    sched.dispose()
    return { flushes, firstFlushAt, maxGapBetweenFlushes: maxGap }
  }

  it('100ms 事件 × 30s:持续刷新、无无限推迟、最大等待有界', () => {
    const r = runHighFrequency(100, 30_000)
    // 旧实现(每事件 clearTimeout+setTimeout)在 100ms 间隔下永不 flush(0 次)。
    // 新实现:窗口 250ms、事件间隔 100ms → 约每 300ms(窗口+间隔)一次 flush。
    expect(r.flushes).toBeGreaterThanOrEqual(90)
    expect(r.flushes).toBeLessThanOrEqual(121)
    expect(r.firstFlushAt).toBeLessThanOrEqual(250) // 首条事件 ≤ 窗口后更新
    // flush 间隔有界:≤ 窗口 + 2×事件间隔(不饿死;旧实现为 Infinity)。
    expect(r.maxGapBetweenFlushes).toBeLessThanOrEqual(250 + 2 * 100)
  })

  it('50ms 事件 × 30s:同上', () => {
    const r = runHighFrequency(50, 30_000)
    expect(r.flushes).toBeGreaterThanOrEqual(90)
    expect(r.flushes).toBeLessThanOrEqual(121)
    expect(r.firstFlushAt).toBeLessThanOrEqual(250)
    expect(r.maxGapBetweenFlushes).toBeLessThanOrEqual(250 + 2 * 50)
  })

  it('10ms 事件 × 10s:同上', () => {
    const r = runHighFrequency(10, 10_000)
    expect(r.flushes).toBeGreaterThanOrEqual(30)
    expect(r.flushes).toBeLessThanOrEqual(40)
    expect(r.firstFlushAt).toBeLessThanOrEqual(250)
    expect(r.maxGapBetweenFlushes).toBeLessThanOrEqual(250 + 2 * 10)
  })

  it('最后一条不丢:flush 后新事件开新窗口', () => {
    const merged: InvalidationSnapshot[] = []
    let flushCount = 0
    const buf = createInvalidationBuffer()
    const sched = createMergeScheduler({
      windowMs: 250,
      onFlush: () => {
        flushCount += 1
        merged.push(buf.take())
      },
    })
    // 高频阶段
    for (let i = 0; i < 100; i += 1) {
      buf.merge(ev([`2026-12-${String((i % 28) + 1).padStart(2, '0')}`]))
      sched.push()
      vi.advanceTimersByTime(100)
    }
    const flushesDuringBurst = flushCount
    expect(flushesDuringBurst).toBeGreaterThan(0)
    // 突发结束后的最后一条:必须在新窗口中 flush,不丢
    buf.merge(ev(['2027-01-01'], true))
    sched.push()
    vi.advanceTimersByTime(250)
    const last = merged[merged.length - 1]
    expect(last).toBeDefined()
    expect(last.affectedDates).toContain('2027-01-01')
    expect(last.historyChanged).toBe(true)
    sched.dispose()
  })

  it('dispose 释放计时器:卸载后不再 flush', () => {
    let flushes = 0
    const sched = createMergeScheduler({ windowMs: 250, onFlush: () => (flushes += 1) })
    sched.push()
    sched.dispose()
    vi.advanceTimersByTime(10_000)
    expect(flushes).toBe(0)
  })
})

describe('createDedupRunner(单资源在途去重,契约 §6)', () => {
  it('在途中再触发:不重叠,完成后用最新状态补发一次', async () => {
    let latest = 'initial'
    let concurrent = 0
    let maxConcurrent = 0
    const seen: string[] = []
    const runner = createDedupRunner(async () => {
      seen.push(latest) // 任务启动即读取当前状态(与真实加载器读取 query/分页一致)
      concurrent += 1
      maxConcurrent = Math.max(maxConcurrent, concurrent)
      await new Promise((r) => setTimeout(r, 10))
      concurrent -= 1
    })
    const p1 = runner.trigger()
    latest = 'update-1'
    const p2 = runner.trigger() // 在途中 → 置脏
    expect(p1).toBe(p2) // 复用同一 promise(不重叠)
    latest = 'update-2'
    runner.trigger() // 再次置脏(单标志,不堆积)
    await Promise.all([p1, p2])
    expect(maxConcurrent).toBe(1) // 永不并发
    // 首轮用触发时状态(initial),脏补发一轮用最新状态(update-2);中间 update-1 被合并。
    expect(seen).toEqual(['initial', 'update-2'])
    runner.dispose()
  })

  it('无新触发时只跑一次;完成后在途标志复位', async () => {
    let runs = 0
    const runner = createDedupRunner(async () => {
      runs += 1
      await new Promise((r) => setTimeout(r, 5))
    })
    await runner.trigger()
    expect(runs).toBe(1)
    expect(runner.inFlight).toBe(false)
    await runner.trigger()
    expect(runs).toBe(2)
    runner.dispose()
  })

  it('不饿死:在途期间高频触发,完成后补发有界(每轮完成只重查一次脏)', async () => {
    let runs = 0
    const runner = createDedupRunner(async () => {
      runs += 1
      await new Promise((r) => setTimeout(r, 5))
    })
    const p = runner.trigger()
    for (let i = 0; i < 50; i += 1) runner.trigger() // 50 次在途触发
    await p
    expect(runs).toBe(2) // 首轮 + 一轮脏补发(50 次触发合并为一次补发)
    runner.dispose()
  })

  it('最后状态不丢:补发轮读取最新闭包状态', async () => {
    let state = 0
    const applied: number[] = []
    const runner = createDedupRunner(async () => {
      applied.push(state)
      await new Promise((r) => setTimeout(r, 5))
    })
    const p = runner.trigger()
    state = 1
    runner.trigger()
    state = 2
    runner.trigger()
    state = 3 // 最终状态
    runner.trigger()
    await p
    expect(applied[applied.length - 1]).toBe(3)
    runner.dispose()
  })

  it('dispose 后不再补发;在途轮仍完成', async () => {
    let runs = 0
    const runner = createDedupRunner(async () => {
      runs += 1
      await new Promise((r) => setTimeout(r, 5))
    })
    const p = runner.trigger()
    runner.trigger() // 置脏
    runner.dispose() // 卸载:取消补发
    await p
    expect(runs).toBe(1)
    await runner.trigger() // dispose 后触发为空操作
    expect(runs).toBe(1)
  })

  it('任务异常: promise 拒绝,在途状态复位,后续可再触发', async () => {
    let fail = true
    const runner = createDedupRunner(async () => {
      await new Promise((r) => setTimeout(r, 5))
      if (fail) throw new Error('boom')
    })
    await expect(runner.trigger()).rejects.toThrow('boom')
    expect(runner.inFlight).toBe(false)
    fail = false
    await runner.trigger() // 恢复
    expect(runner.inFlight).toBe(false)
    runner.dispose()
  })
})
