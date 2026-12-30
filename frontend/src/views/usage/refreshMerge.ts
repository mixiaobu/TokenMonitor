// 用量页事件驱动刷新的合并/去重原语(纯逻辑,不依赖 Vue/网络;契约 v1.0.2 §2/§5/§6)。
// 三个独立关注点,各自可单测:
// 1. createInvalidationBuffer —— 全量失效三态合并(粘滞,不被后续普通事件降级);
// 2. createMergeScheduler    —— 带最大等待的合并(首事件定截止,后续事件不推迟);
// 3. createDedupRunner       —— 单资源在途去重(在途中再触发→置脏,完成后用最新状态补发)。

/** usage_updated 事件中本模块消费的字段子集(结构兼容契约 UsageUpdatedEvent)。 */
export interface UsageUpdatedLike {
  /** 受影响日期(空数组 = 全量失效);仅做合并,不在此判交集。 */
  affected_dates: string[]
  request_history_changed: boolean
}

/** take() 返回的合并结果(已复位缓冲)。 */
export interface InvalidationSnapshot {
  /** 窗口内任一事件 affected_dates 为空 → 粘滞置位(flush 前不被降级)。 */
  allInvalidated: boolean
  /** 窗口内累加的具体日期(仅非全量事件贡献)。 */
  affectedDates: string[]
  /** 窗口内 request_history_changed 取或。 */
  historyChanged: boolean
}

/**
 * 全量失效三态合并缓冲(契约 §5):
 * - pendingAllInvalidated:任一事件 affected_dates 为空即置位,窗口内粘滞;
 * - pendingAffectedDates:非全量事件的具体日期累加;
 * - pendingHistoryChanged:request_history_changed 取或。
 * take() 取走并复位三者;后续普通日期事件不会把全量失效降级为具体日期
 * (粘滞位只在此处复位)。
 */
export function createInvalidationBuffer() {
  let allInvalidated = false
  let affected = new Set<string>()
  let historyChanged = false
  return {
    merge(event: UsageUpdatedLike): void {
      if (event.affected_dates.length === 0) {
        allInvalidated = true
      } else {
        for (const day of event.affected_dates) affected.add(day)
      }
      historyChanged = historyChanged || event.request_history_changed
    },
    /** 当前是否已有待合并内容(供调度器判断)。 */
    get hasPending(): boolean {
      return allInvalidated || affected.size > 0 || historyChanged
    },
    /** 取走合并结果并复位全部三态。 */
    take(): InvalidationSnapshot {
      const snap: InvalidationSnapshot = {
        allInvalidated,
        affectedDates: [...affected],
        historyChanged,
      }
      allInvalidated = false
      affected = new Set()
      historyChanged = false
      return snap
    },
    /** 丢弃未 flush 的合并内容(卸载/隐藏放弃时使用)。 */
    reset(): void {
      allInvalidated = false
      affected = new Set()
      historyChanged = false
    },
  }
}

/** 合并结果与查询范围是否有交集:全量失效,或任一具体日期落在 [from,to](YYYY-MM-DD 字典序=时间序)。 */
export function intersectsQueryRange(
  snap: InvalidationSnapshot,
  from: string,
  to: string,
): boolean {
  if (snap.allInvalidated) return true
  return snap.affectedDates.some((day) => day >= from && day <= to)
}

export interface MergeSchedulerOptions {
  /** 合并窗口(毫秒):首事件到 flush 的最大等待。 */
  windowMs: number
  onFlush: () => void
  /** 注入定时器(测试用);默认 window.setTimeout/clearTimeout。 */
  setTimer?: (fn: () => void, ms: number) => TimerHandle
  clearTimer?: (id: TimerHandle) => void
}

/** 定时器句柄(DOM=number;Node 类型环境=Timeout;跨环境通用)。 */
export type TimerHandle = ReturnType<typeof setTimeout>

/**
 * 带最大等待的合并调度(契约 §2):首事件建立计时器,后续事件只合并内容、
 * 不重置截止 → 高频持续事件不会无限推迟刷新;flush 后下一事件开新窗口,
 * 最后一条不丢。timer 由 dispose() 释放(卸载安全)。
 */
export function createMergeScheduler(opts: MergeSchedulerOptions) {
  // 全局 setTimeout(浏览器/Node 测试环境通用);DOM lib 下返回 number。
  const setTimer = opts.setTimer ?? ((fn: () => void, ms: number) => setTimeout(fn, ms))
  const clearTimer = opts.clearTimer ?? ((id: TimerHandle) => clearTimeout(id))
  let timerId: TimerHandle | undefined
  return {
    /** 事件到达时调用:无计时器才建立(已有截止则只合并内容,不推迟)。 */
    push(): void {
      if (timerId !== undefined) return
      timerId = setTimer(() => {
        timerId = undefined
        opts.onFlush()
      }, opts.windowMs)
    },
    /** 释放计时器(卸载/隐藏放弃);在途回调即使已排队也不再 flush 状态外的副作用。 */
    dispose(): void {
      if (timerId !== undefined) {
        clearTimer(timerId)
        timerId = undefined
      }
    },
    /** 是否存在已建立的截止计时器。 */
    get pending(): boolean {
      return timerId !== undefined
    },
  }
}

/**
 * 单资源在途去重(契约 §6):同一资源同时只允许一个在途请求。
 * 在途中再触发 → 置脏标记;在途完成后若脏 → 用最新状态(任务闭包自行读取)补发一次。
 * 不取消慢请求、不重叠并发、不饿死(每次完成都重查脏标记)、最后状态不丢。
 */
export function createDedupRunner(task: () => Promise<void>) {
  let running: Promise<void> | null = null
  let dirty = false
  let disposed = false
  return {
    /** 触发一次执行;在途中则置脏并复用同一 promise。 */
    trigger(): Promise<void> {
      if (disposed) return Promise.resolve()
      if (running) {
        dirty = true
        return running
      }
      dirty = false
      const run = async (): Promise<void> => {
        // 脏补发循环:task 闭包读取最新状态,每轮都是「用最新状态再发一次」。
        for (;;) {
          dirty = false
          await task()
          if (!dirty || disposed) break
        }
      }
      running = run().finally(() => {
        running = null
      })
      return running
    },
    /** 当前是否有在途请求。 */
    get inFlight(): boolean {
      return running !== null
    },
    /** 卸载:不再补发(在途响应到达后由 seq 守卫丢弃,无副作用)。 */
    dispose(): void {
      disposed = true
      dirty = false
    },
  }
}
