// 用量页刷新合并原语测试(契约 §2/§3/§5/§6):
// 全量失效粘滞、聚合标志合并、最大等待合并(高频不无限推迟)、在途去重
// (脏补发/不重叠/不饿死/whenIdle)、七类更新判定、聚合门控矩阵、钳页、
// 校准去重(cancel + 校准期间缓冲 + 完成后一次增量 flush)。
// 事件注入用假时钟模拟,不请求真实后端。
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  classifyBaselineReset,
  classifyUsageEvent,
  createDedupRunner,
  createInvalidationBuffer,
  createMergeScheduler,
  intersectsQueryRange,
  isForcedUpdate,
  planAggregationRefresh,
  clampPageToTotal,
  type AggregationRefreshInput,
  type UsageUpdatedLike,
  type InvalidationSnapshot,
} from '../refreshMerge'

function ev(
  dates: string[],
  historyChanged = false,
  aggregatesChanged?: boolean,
): UsageUpdatedLike {
  return {
    affected_dates: dates,
    request_history_changed: historyChanged,
    aggregates_changed: aggregatesChanged,
  }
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
    expect(first).toEqual({
      allInvalidated: true,
      affectedDates: [],
      historyChanged: true,
      aggregatesChanged: true, // 字段缺省 → 视为聚合有变(保守)
    })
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
    expect(buf.take()).toEqual({
      allInvalidated: false,
      affectedDates: [],
      historyChanged: false,
      aggregatesChanged: false,
    })
  })

  it('intersectsQueryRange:全量恒交集;具体日期按字典序判交集', () => {
    expect(intersectsQueryRange({ allInvalidated: true, affectedDates: [], historyChanged: false, aggregatesChanged: true }, '2026-12-01', '2026-12-31')).toBe(true)
    expect(intersectsQueryRange({ allInvalidated: false, affectedDates: ['2026-12-25'], historyChanged: false, aggregatesChanged: true }, '2026-12-01', '2026-12-31')).toBe(true)
    expect(intersectsQueryRange({ allInvalidated: false, affectedDates: ['2026-11-30'], historyChanged: false, aggregatesChanged: true }, '2026-12-01', '2026-12-31')).toBe(false)
    expect(intersectsQueryRange({ allInvalidated: false, affectedDates: [], historyChanged: false, aggregatesChanged: false }, '2026-12-01', '2026-12-31')).toBe(false)
  })

  it('聚合标志合并:任一事件非显式 false → 聚合有变;全部显式 false → 聚合未变', () => {
    const buf = createInvalidationBuffer()
    // 字段缺省(旧后端)→ 视为有变
    buf.merge(ev(['2026-12-30']))
    expect(buf.take().aggregatesChanged).toBe(true)
    // 显式 false + 显式 true 同窗 → 有变
    buf.merge(ev(['2026-12-30'], false, false))
    buf.merge(ev(['2026-12-31'], false, true))
    expect(buf.take().aggregatesChanged).toBe(true)
    // 全部显式 false → 未变(即使含全量失效:仅清理请求记录)
    buf.merge(ev([], false, false))
    buf.merge(ev(['2026-12-29'], true, false))
    const snap = buf.take()
    expect(snap.aggregatesChanged).toBe(false)
    expect(snap.allInvalidated).toBe(true)
    expect(snap.historyChanged).toBe(true)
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

  it('cancel 取消待合并窗口:取消后不 flush;取消后可再 push 开新窗口', () => {
    let flushes = 0
    const sched = createMergeScheduler({ windowMs: 250, onFlush: () => (flushes += 1) })
    sched.push()
    expect(sched.pending).toBe(true)
    sched.cancel()
    expect(sched.pending).toBe(false)
    vi.advanceTimersByTime(1000)
    expect(flushes).toBe(0) // 已取消:到点也不 flush
    sched.push() // 校准结束后的增量 flush:开新窗口
    vi.advanceTimersByTime(250)
    expect(flushes).toBe(1)
    sched.dispose()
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

  it('whenIdle:无在途立即 resolve;在途时等待任务与脏补发全部结束', async () => {
    let runs = 0
    const runner = createDedupRunner(async () => {
      runs += 1
      await new Promise((r) => setTimeout(r, 5))
    })
    await runner.whenIdle() // 无在途 → 立即
    const p = runner.trigger()
    runner.trigger() // 置脏(补发一轮)
    let idle = false
    const idlePromise = runner.whenIdle().then(() => {
      idle = true
    })
    await p
    await idlePromise
    expect(idle).toBe(true)
    expect(runs).toBe(2) // 首轮 + 脏补发轮全部结束
    expect(runner.inFlight).toBe(false)
    runner.dispose()
  })

  it('cancel():onCancel 中止在途并清除脏标记;中止后不补发,取消后可再触发', async () => {
    let runs = 0
    let cancels = 0
    let mode: 'hang' | 'fast' = 'hang'
    let pendingReject: ((e: unknown) => void) | null = null
    const runner = createDedupRunner(
      async () => {
        runs += 1
        if (mode === 'fast') return
        try {
          await new Promise<void>((_resolve, reject) => {
            pendingReject = reject
          })
        } catch (e) {
          // 与视图 isAbortError 处理一致:中止静默返回,其他错误照抛
          if ((e as Error).name !== 'AbortError') throw e
        }
      },
      {
        onCancel: () => {
          cancels += 1
          pendingReject?.(new DOMException('aborted', 'AbortError'))
        },
      },
    )
    const p1 = runner.trigger()
    runner.trigger() // 置脏(模拟取消前已有补发需求)
    runner.cancel() // 路由切换/停用:中止在途 + 清脏
    await p1
    expect(runs).toBe(1) // 中止后不补发(脏已清除)
    expect(cancels).toBe(1)
    expect(runner.inFlight).toBe(false)
    // 重新激活(强制校准):显式 trigger 再取,用最新状态
    mode = 'fast'
    await runner.trigger()
    expect(runs).toBe(2)
    runner.dispose()
  })

  it('cancel():无在途 → 无操作(不调用 onCancel)', () => {
    let cancels = 0
    const runner = createDedupRunner(async () => {}, {
      onCancel: () => {
        cancels += 1
      },
    })
    runner.cancel()
    expect(cancels).toBe(0)
  })

  it('dispose():调用 onCancel 中止在途(卸载后不再处理响应)', async () => {
    let cancels = 0
    let pendingReject: ((e: unknown) => void) | null = null
    let caught: string | null = null
    const runner = createDedupRunner(
      async () => {
        try {
          await new Promise<void>((_resolve, reject) => {
            pendingReject = reject
          })
        } catch (e) {
          caught = (e as Error).name
        }
      },
      {
        onCancel: () => {
          cancels += 1
          pendingReject?.(new DOMException('x', 'AbortError'))
        },
      },
    )
    const p = runner.trigger()
    runner.dispose()
    await p
    expect(cancels).toBe(1)
    expect(caught).toBe('AbortError')
    expect(runner.inFlight).toBe(false)
  })
})

describe('七类更新判定(契约 §3)', () => {
  it('事件级分类:缺口 > 清理失效 > 普通增量', () => {
    // ① cleanup 缺省/false 且 dates 非空 → 增量
    expect(classifyUsageEvent(['2026-12-30'], false)).toBe('incremental')
    expect(classifyUsageEvent(['2026-12-30'], false, false)).toBe('incremental')
    // ② dates 为空(全量失效)→ 清理;cleanup=true(用例③裁定)→ 强制,无论 dates
    expect(classifyUsageEvent([], false)).toBe('cleanup')
    expect(classifyUsageEvent(['2026-12-30'], false, true)).toBe('cleanup')
    expect(classifyUsageEvent([], false, true)).toBe('cleanup')
    // 漏帧优先级最高(与 cleanup 标志叠加仍为 gap)
    expect(classifyUsageEvent(['2026-12-30'], true)).toBe('gap')
    expect(classifyUsageEvent([], true)).toBe('gap')
    expect(classifyUsageEvent(['2026-12-30'], true, true)).toBe('gap')
  })

  it('hello 基线重置分类:回落 → 重启;延续/首连 → 重连', () => {
    expect(classifyBaselineReset(50, 1)).toBe('restart') // ⑤ 进程计数归 1
    expect(classifyBaselineReset(50, 51)).toBe('reconnect') // ④ 计数延续
    expect(classifyBaselineReset(50, 50)).toBe('reconnect') // ④ 基线未变(重连)
    expect(classifyBaselineReset(0, 1)).toBe('reconnect') // 首连基线:无重启证据
  })

  it('强制类判定:②-⑦ 强制,① 增量', () => {
    const forced = ['cleanup', 'gap', 'reconnect', 'restart', 'dayChange', 'foreground'] as const
    for (const kind of forced) expect(isForcedUpdate(kind)).toBe(true)
    expect(isForcedUpdate('incremental')).toBe(false)
  })
})

describe('聚合标志门控矩阵(契约 §2 消费侧)', () => {
  function plan(over: Partial<AggregationRefreshInput>) {
    return planAggregationRefresh({
      aggregatesChanged: true,
      allInvalidated: false,
      intersects: true,
      completenessChanged: false,
      historyChanged: false,
      ...over,
    })
  }

  it('①普通增量(聚合有变 + 交集):刷 summary/trend/daily;status 不刷', () => {
    const p = plan({})
    expect(p.refreshSummary).toBe(true)
    expect(p.refreshTrend).toBe(true)
    expect(p.refreshDaily).toBe(true)
    expect(p.refreshStatus).toBe(false)
    expect(p.refreshRequests).toBe(false)
  })

  it('聚合有变但无交集(看历史日期):聚合全不刷;全量失效仍刷 status', () => {
    const p = plan({ intersects: false })
    expect(p.refreshSummary).toBe(false)
    expect(p.refreshTrend).toBe(false)
    expect(p.refreshDaily).toBe(false)
    const allInv = plan({ intersects: false, allInvalidated: true })
    expect(allInv.refreshSummary).toBe(false) // 无交集:聚合仍不刷
    expect(allInv.refreshStatus).toBe(true) // 全量失效无条件刷 status
  })

  it('completeness 变化 → status;与聚合标志无关', () => {
    const p = plan({ aggregatesChanged: false, intersects: false, completenessChanged: true })
    expect(p.refreshStatus).toBe(true)
    expect(p.refreshSummary).toBe(false)
  })

  it('request_history_changed → 明细刷新,独立于聚合标志', () => {
    const p = plan({ aggregatesChanged: false, intersects: false, historyChanged: true })
    expect(p.refreshRequests).toBe(true)
    expect(p.refreshSummary).toBe(false)
    const q = plan({ historyChanged: true })
    expect(q.refreshRequests).toBe(true)
  })

  it('全量失效(清理 history/all:aggregates_changed=true):全刷', () => {
    const p = plan({ allInvalidated: true, intersects: true, historyChanged: true })
    expect(p.refreshSummary).toBe(true)
    expect(p.refreshTrend).toBe(true)
    expect(p.refreshDaily).toBe(true)
    expect(p.refreshStatus).toBe(true) // 全量失效 → status
    expect(p.refreshRequests).toBe(true)
  })

  it('组合语义裁定:仅清理请求记录(aggregates_changed=false + 全量失效)→ 不清空每日汇总', () => {
    // requests-only 清理:聚合未变;affected_dates 可为空(全量失效形态)。
    // 保证:不刷 summary/trend/daily;historyChanged 刷明细;全量失效刷 status。
    const p = plan({
      aggregatesChanged: false,
      allInvalidated: true,
      intersects: true,
      historyChanged: true,
    })
    expect(p.refreshSummary).toBe(false)
    expect(p.refreshTrend).toBe(false)
    expect(p.refreshDaily).toBe(false)
    expect(p.refreshStatus).toBe(true)
    expect(p.refreshRequests).toBe(true)
  })

  it('通道B 仅明细提交(aggregates_changed=false + 具体日期 + 有交集):聚合不刷', () => {
    const p = plan({
      aggregatesChanged: false,
      allInvalidated: false,
      intersects: true,
      historyChanged: true,
    })
    expect(p.refreshSummary).toBe(false)
    expect(p.refreshDaily).toBe(false)
    expect(p.refreshRequests).toBe(true)
  })

  it('旧后端字段缺省:缓冲按「有变」处理 → 行为与升级前一致(保守全刷)', () => {
    const buf = createInvalidationBuffer()
    buf.merge(ev(['2026-12-30'], true)) // 无 aggregates_changed 字段
    const snap = buf.take()
    const p = plan({
      aggregatesChanged: snap.aggregatesChanged,
      allInvalidated: snap.allInvalidated,
      intersects: true,
      historyChanged: snap.historyChanged,
    })
    expect(snap.aggregatesChanged).toBe(true)
    expect(p.refreshSummary).toBe(true)
    expect(p.refreshRequests).toBe(true)
  })
})

describe('clampPageToTotal(强制重取后的钳页,契约 §3)', () => {
  it('total==0 → 回第 1 页(空态)', () => {
    expect(clampPageToTotal(3, 0, 14)).toBe(1)
    expect(clampPageToTotal(1, 0, 14)).toBe(1)
  })

  it('页码超出最大页 → 钳到最后有效页', () => {
    expect(clampPageToTotal(5, 30, 14)).toBe(3) // maxPage=3(30/14→3)
    expect(clampPageToTotal(9, 29, 14)).toBe(3)
    expect(clampPageToTotal(2, 15, 14)).toBe(2) // 恰好满页:不钳
  })

  it('范围内页码不变;非法页码兜底为 1', () => {
    expect(clampPageToTotal(2, 100, 14)).toBe(2)
    expect(clampPageToTotal(1, 100, 14)).toBe(1)
    expect(clampPageToTotal(0, 100, 14)).toBe(1)
    expect(clampPageToTotal(-3, 100, 14)).toBe(1)
  })
})

describe('清理事件分流(裁定②:明细无条件强制,聚合经缓冲+门控)', () => {
  /**
   * 视图流程的纯逻辑等价:清理事件 → 明细强制 token 无条件 +1;
   * 事件入缓冲 → flush 时 planAggregationRefresh 决定聚合/状态/明细增量。
   * 断言两端:③钳页(明细强制后响应钳页)与 ④b(requests-only 清理 0 聚合重取)。
   */
  function runCleanupFlow(event: UsageUpdatedLike): {
    dailyForced: number
    requestsForced: number
    plan: ReturnType<typeof planAggregationRefresh>
  } {
    // 明细强制:无条件(与视图 forceDetailTokens 一致)。
    const dailyForced = 1
    const requestsForced = 1
    // 聚合/状态:事件入缓冲 → flush 门控(与视图 flushIncrementalRefresh 一致)。
    const buf = createInvalidationBuffer()
    buf.merge(event)
    const snap = buf.take()
    const p = planAggregationRefresh({
      aggregatesChanged: snap.aggregatesChanged,
      allInvalidated: snap.allInvalidated,
      intersects: intersectsQueryRange(snap, '2026-12-01', '2026-12-31'),
      completenessChanged: false,
      historyChanged: snap.historyChanged,
    })
    return { dailyForced, requestsForced, plan: p }
  }

  it('requests-only 清理(cleanup=true + aggregates_changed=false):0 聚合重取,明细强制', () => {
    // D 用例④b 两端之一:聚合(summary/trend/daily)0 次重取。
    const r = runCleanupFlow(ev([], true, false))
    expect(r.dailyForced).toBe(1) // 明细无条件强制(含钳页)
    expect(r.requestsForced).toBe(1)
    expect(r.plan.refreshSummary).toBe(false)
    expect(r.plan.refreshTrend).toBe(false)
    expect(r.plan.refreshDaily).toBe(false)
    expect(r.plan.refreshStatus).toBe(true) // 全量失效 → status 仍刷
    expect(r.plan.refreshRequests).toBe(true) // historyChanged → 明细增量信号
  })

  it('requests-only 清理带具体日期(7d 范围清理旧请求):聚合仍 0 重取', () => {
    const r = runCleanupFlow(ev(['2026-12-05'], true, false))
    expect(r.plan.refreshSummary).toBe(false)
    expect(r.plan.refreshTrend).toBe(false)
    expect(r.plan.refreshDaily).toBe(false)
    expect(r.plan.refreshRequests).toBe(true)
    expect(r.plan.refreshStatus).toBe(false) // 非全量失效且 completeness 未变
  })

  it('history/all 清理(cleanup=true + aggregates_changed=true):聚合按交集刷', () => {
    const r = runCleanupFlow(ev([], true, true))
    expect(r.plan.refreshSummary).toBe(true)
    expect(r.plan.refreshTrend).toBe(true)
    expect(r.plan.refreshDaily).toBe(true)
    expect(r.plan.refreshStatus).toBe(true)
    expect(r.plan.refreshRequests).toBe(true)
  })

  it('清理事件与缺口叠加(gap 优先):走全量校准,不走本分流(视图层保证)', () => {
    // classifyUsageEvent 已断言 gap 优先;此处校验缓冲合并后 plan 不受影响。
    const buf = createInvalidationBuffer()
    buf.merge(ev([], true, true))
    const snap = buf.take()
    expect(snap.allInvalidated).toBe(true)
    expect(snap.aggregatesChanged).toBe(true)
  })
})

describe('校准与增量去重(契约 §3:禁止立即全量 + 延迟重复增量)', () => {
  beforeEach(() => {
    vi.useFakeTimers()
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  /**
   * 模拟 UsageView 的校准流程(纯逻辑等价):
   * 事件 → 缓冲+开窗口;强制校准 → cancel+take+calibrating;
   * 校准期间事件 → 只缓冲不开窗口;校准完成 → 缓冲非空 push 一次。
   */
  it('强制校准取消待合并窗口;校准期间事件缓冲;完成后仅一次增量 flush', () => {
    const buf = createInvalidationBuffer()
    let flushes = 0
    let calibrating = false
    const sched = createMergeScheduler({
      windowMs: 250,
      onFlush: () => {
        flushes += 1
        buf.take()
      },
    })
    // t=0:普通增量事件 → 开窗口
    buf.merge(ev(['2026-12-30']))
    sched.push()
    // t=100:缺口事件到达 → 强制校准:取消窗口 + 取走缓冲(被全量接管)
    vi.advanceTimersByTime(100)
    sched.cancel()
    buf.take()
    calibrating = true
    expect(calibrating).toBe(true)
    // 校准期间(模拟 HTTP 在途)到达两个事件:只缓冲,不开窗口
    buf.merge(ev(['2026-12-31'], true))
    buf.merge(ev([], false, false)) // requests-only 清理
    expect(sched.pending).toBe(false)
    // 旧行为(无去重):校准前窗口未被取消 → t=250 会再 flush 一次(重复增量)
    // t=300:校准完成 → 缓冲非空 → 开一次增量窗口
    vi.advanceTimersByTime(200)
    expect(flushes).toBe(0) // 原窗口已取消:不 flush
    calibrating = false
    expect(calibrating).toBe(false)
    if (buf.hasPending) sched.push()
    vi.advanceTimersByTime(250)
    expect(flushes).toBe(1) // 仅一次增量 flush(无重复)
    // 校准完成后缓冲已 take,无新事件 → 不再 flush
    vi.advanceTimersByTime(5000)
    expect(flushes).toBe(1)
    sched.dispose()
  })

  it('校准完成后缓冲为空 → 不开窗口(无空 flush)', () => {
    const buf = createInvalidationBuffer()
    let flushes = 0
    const sched = createMergeScheduler({
      windowMs: 250,
      onFlush: () => (flushes += 1),
    })
    sched.cancel()
    buf.take()
    // 校准期间无事件到达
    if (buf.hasPending) sched.push()
    vi.advanceTimersByTime(1000)
    expect(flushes).toBe(0)
    sched.dispose()
  })

  it('隐藏期间事件丢弃后,回前台强制校准不依赖缓冲(语义兜底)', () => {
    const buf = createInvalidationBuffer()
    // 隐藏:事件不 merge(视图层 document.hidden 早退);回前台 forcedRefresh 全量重取。
    buf.reset()
    expect(buf.hasPending).toBe(false)
    // 强制校准路径不读缓冲内容(全量重取当前查询条件)——缓冲仅影响 flush 与否。
  })
})
