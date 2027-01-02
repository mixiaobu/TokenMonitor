// 用量页事件驱动刷新的合并/去重原语(纯逻辑,不依赖 Vue/网络;契约 §2/§3/§5/§6)。
// 独立关注点,各自可单测:
// 1. createInvalidationBuffer —— 全量失效三态合并(粘滞,不被后续普通事件降级)
//    + 聚合标志合并(aggregates_changed:任一事件非显式 false → 聚合有变);
// 2. createMergeScheduler    —— 带最大等待的合并(首事件定截止,后续事件不推迟;
//    cancel 供强制校准取消待合并窗口,校准与增量去重);
// 3. createDedupRunner       —— 单资源在途去重(在途中再触发→置脏,完成后用最新状态补发;
//    whenIdle 供校准等待「全部在途+脏补发」结束;cancel/dispose 经 onCancel 钩子中止在途
//    请求(AbortController),任务须识别中止静默返回,不写错误态——契约 §3 请求 hygiene)。
// 4. 更新类型判定(契约 §3):七类更新 → 强制类/增量类;
// 5. planAggregationRefresh —— 聚合标志门控矩阵(契约 §2 消费侧);
// 6. clampPageToTotal        —— 强制重取后的页码钳制。

/** usage_updated 事件中本模块消费的字段子集(结构兼容契约 UsageUpdatedEvent)。 */
export interface UsageUpdatedLike {
  /** 受影响日期(空数组 = 全量失效);仅做合并,不在此判交集。 */
  affected_dates: string[]
  request_history_changed: boolean
  /** 本次提交是否改动 daily_usage/usage_hourly 聚合(契约 §2,B 生产)。
   *  缺省(旧后端/未上线)→ 视为有变(保守刷新);显式 false → 聚合未变
   *  (如仅清理请求记录:明细变了,每日/小时聚合不变)。 */
  aggregates_changed?: boolean
  /** 本帧覆盖范围内是否发生过清理(§3 用例③裁定,B 生产;
   *  合并帧 OR 语义:窗口内任一帧为清理即 true)。缺省(旧后端)→ 视为非清理。
   *  true → 强制类(无论第几页/何种排序重取,与「②清理失效」字面一致)。 */
  cleanup?: boolean
}

/** take() 返回的合并结果(已复位缓冲)。 */
export interface InvalidationSnapshot {
  /** 窗口内任一事件 affected_dates 为空 → 粘滞置位(flush 前不被降级)。 */
  allInvalidated: boolean
  /** 窗口内累加的具体日期(仅非全量事件贡献)。 */
  affectedDates: string[]
  /** 窗口内 request_history_changed 取或。 */
  historyChanged: boolean
  /** 窗口内聚合是否有变:任一事件 aggregates_changed !== false(缺省视为有变)。
   *  仅当窗口内全部事件显式 false → false(聚合未变,不刷 summary/trend/hourly/daily)。 */
  aggregatesChanged: boolean
}

/**
 * 全量失效三态合并缓冲(契约 §5):
 * - pendingAllInvalidated:任一事件 affected_dates 为空即置位,窗口内粘滞;
 * - pendingAffectedDates:非全量事件的具体日期累加;
 * - pendingHistoryChanged:request_history_changed 取或。
 * 另合并聚合标志 aggregates_changed(契约 §2):任一事件非显式 false → 聚合有变;
 * 全部事件显式 false → 聚合未变(即使 allInvalidated——如仅清理请求记录,
 * affected_dates 可为空,但每日/小时聚合未被删除,不得清空每日汇总)。
 * take() 取走并复位三者;后续普通日期事件不会把全量失效降级为具体日期
 * (粘滞位只在此处复位)。
 */
export function createInvalidationBuffer() {
  let allInvalidated = false
  let affected = new Set<string>()
  let historyChanged = false
  let aggregatesChanged = false
  return {
    merge(event: UsageUpdatedLike): void {
      if (event.affected_dates.length === 0) {
        allInvalidated = true
      } else {
        for (const day of event.affected_dates) affected.add(day)
      }
      historyChanged = historyChanged || event.request_history_changed
      // 缺省(旧后端)≠ false → 视为聚合有变;显式 false 才标记「聚合未变」。
      aggregatesChanged = aggregatesChanged || event.aggregates_changed !== false
    },
    /** 当前是否已有待合并内容(供调度器判断)。 */
    get hasPending(): boolean {
      return allInvalidated || affected.size > 0 || historyChanged || aggregatesChanged
    },
    /** 取走合并结果并复位全部三态。 */
    take(): InvalidationSnapshot {
      const snap: InvalidationSnapshot = {
        allInvalidated,
        affectedDates: [...affected],
        historyChanged,
        aggregatesChanged,
      }
      allInvalidated = false
      affected = new Set()
      historyChanged = false
      aggregatesChanged = false
      return snap
    },
    /** 丢弃未 flush 的合并内容(卸载/隐藏放弃时使用)。 */
    reset(): void {
      allInvalidated = false
      affected = new Set()
      historyChanged = false
      aggregatesChanged = false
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
    /** 取消当前待合并窗口(强制校准去重,契约 §3):校准全量重取接管缓冲内容,
     *  不再在校准后重复增量 flush。取消后 push 可开新窗口。 */
    cancel(): void {
      if (timerId !== undefined) {
        clearTimer(timerId)
        timerId = undefined
      }
    },
    /** 释放计时器(卸载/隐藏放弃);在途回调即使已排队也不再 flush 状态外的副作用。 */
    dispose(): void {
      this.cancel()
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
 * cancel()(路由切换/停用)与 dispose()(卸载)经 onCancel 钩子中止在途 fetch:
 * 中止后任务静默返回(不写错误态),cancel 不置脏(放弃本轮响应,再取需显式 trigger);
 * dispose 同时停止后续补发。任务闭包须自持 AbortController 并在 onCancel 中 abort。
 */
export interface DedupRunnerOptions {
  /** 取消钩子(cancel/dispose 时调用):典型实现 abort 在途 fetch 的 AbortController。
   *  任务 catch 须识别中止(isAbortError)静默返回,否则取消会写错误态。 */
  onCancel?: () => void
}

export function createDedupRunner(task: () => Promise<void>, opts?: DedupRunnerOptions) {
  let running: Promise<void> | null = null
  let dirty = false
  let disposed = false
  const api = {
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
    /** 取消在途请求(路由切换/keep-alive 停用;契约 §3):onCancel 中止 fetch,
     *  任务识别中止后静默返回;同时清除脏标记(含取消前已置的脏)——取消语义是
     *  「放弃本轮响应」,中止后不补发,再取由调用方显式 trigger(如重新激活的强制校准)。
     *  无在途 → 无操作。 */
    cancel(): void {
      if (disposed || running === null) return
      dirty = false
      opts?.onCancel?.()
    },
    /** 等待空闲:在途任务(含脏补发轮)全部结束后 resolve;无在途立即 resolve。
     *  供强制校准判定「校准完成」(契约 §3:校准完成后缓冲非空 → 一次增量 flush)。 */
    whenIdle(): Promise<void> {
      const p = running
      return p === null ? Promise.resolve() : p.then(() => api.whenIdle())
    },
    /** 当前是否有在途请求。 */
    get inFlight(): boolean {
      return running !== null
    },
    /** 卸载:停止补发并中止在途请求(onCancel);响应即使到达也由 seq 守卫丢弃。 */
    dispose(): void {
      disposed = true
      dirty = false
      opts?.onCancel?.()
    },
  }
  return api
}

// ---------------------------------------------------------------------------
// 更新类型判定(契约 §3):七类更新 → 强制类/增量类。
// ①普通增量 ②清理失效 ③漏帧校准 ④SSE 重连 ⑤服务端重启 ⑥自然日切换 ⑦回前台校准。
// 强制类(②③④⑤⑥⑦):无论当前第几页、何种排序,重取当前查询条件的有效数据;
// 增量类(①):保持「第一页 + 默认最新排序」守卫,不干扰阅读历史。
// ---------------------------------------------------------------------------

export type UsageUpdateKind =
  /** ①普通增量:连续 revision 的具体日期事件。 */
  | 'incremental'
  /** ②清理失效:affected_dates 为空的全量失效事件(清理 history/all)。 */
  | 'cleanup'
  /** ③漏帧校准:revision 缺口(store 置 usageGapPending)。 */
  | 'gap'
  /** ④SSE 重连:hello 基线重置且 revision 未回落(断线重连,计数延续)。 */
  | 'reconnect'
  /** ⑤服务端重启:hello 基线重置且 revision 回落(进程计数归 1)。 */
  | 'restart'
  /** ⑥自然日切换:dayEpoch 变化。 */
  | 'dayChange'
  /** ⑦回前台校准:visibilitychange 回可见(含低频兜底轮询)。 */
  | 'foreground'

/** 强制类判定:除①增量外全部为强制类。 */
export function isForcedUpdate(kind: UsageUpdateKind): boolean {
  return kind !== 'incremental'
}

/**
 * 事件级分类(优先级:漏帧 > 清理失效 > 普通增量)。
 * cleanup 标志(用例③裁定):event.cleanup === true → 强制类,无论 affected_dates
 * 是否带具体日期(带日期的清理同样必须无视分页/排序守卫——如第 3 页清理,
 * 当前页记录被删,仅「第一页」增量守卫会漏刷);合并帧 OR 语义下窗口内发生过
 * 清理即 true → 强制(安全方向)。缺省/false 且 dates 非空 → 普通增量。
 */
export function classifyUsageEvent(
  affectedDates: string[],
  gapPending: boolean,
  cleanup = false,
): UsageUpdateKind {
  if (gapPending) return 'gap'
  if (cleanup || affectedDates.length === 0) return 'cleanup'
  return 'incremental'
}

/** hello 基线重置分类:新基线低于旧基线 → 服务端重启(计数归 1);否则 → SSE 重连。
 *  旧基线不可得(0,如首连/teardown 后)→ 按重连处理(无重启证据)。 */
export function classifyBaselineReset(prevRevision: number, nextRevision: number): UsageUpdateKind {
  return prevRevision > 0 && nextRevision < prevRevision ? 'restart' : 'reconnect'
}

// ---------------------------------------------------------------------------
// 聚合标志门控(契约 §2 消费侧):决定一次增量 flush 刷新哪些资源。
// ---------------------------------------------------------------------------

export interface AggregationRefreshInput {
  /** 窗口内聚合是否有变(缓冲合并结果:任一事件 aggregates_changed !== false)。 */
  aggregatesChanged: boolean
  /** 窗口内是否全量失效(任一事件 affected_dates 为空)。 */
  allInvalidated: boolean
  /** 失效日期(或全量)与查询范围是否有交集。 */
  intersects: boolean
  /** 窗口 completeness 是否与 status 已反映值不同。 */
  completenessChanged: boolean
  /** 窗口 request_history_changed 取或(明细刷新,独立于聚合标志)。 */
  historyChanged: boolean
}

export interface AggregationRefreshPlan {
  refreshSummary: boolean
  refreshTrend: boolean
  refreshStatus: boolean
  refreshDaily: boolean
  refreshRequests: boolean
}

/**
 * 门控矩阵(契约 §2;「仅清理请求记录不清空每日汇总」保证):
 * - 聚合刷新(aggregatesChanged)且与范围有交集 → summary/trend/daily;
 * - status 与聚合标志无关:全量失效或 completeness 变化才刷;
 * - requests 明细与聚合标志无关:historyChanged 即刷。
 * 组合语义裁定(全量失效 × aggregates_changed):
 * - 清理 history/all:aggregates_changed=true + affected_dates=[] → 全刷;
 * - 仅清理请求记录:aggregates_changed=false(affected_dates 可为空)→
 *   聚合不刷(每日汇总保留),historyChanged 驱动明细,status 按全量失效刷;
 * - 旧后端字段缺省(undefined)→ 缓冲按「有变」处理,行为与升级前一致(保守)。
 */
export function planAggregationRefresh(input: AggregationRefreshInput): AggregationRefreshPlan {
  const aggregatesRefresh = input.aggregatesChanged
  return {
    refreshSummary: aggregatesRefresh && input.intersects,
    refreshTrend: aggregatesRefresh && input.intersects,
    refreshStatus: input.allInvalidated || input.completenessChanged,
    refreshDaily: aggregatesRefresh && input.intersects,
    refreshRequests: input.historyChanged,
  }
}

/** 强制重取后的页码钳制:total==0 或页码超出最大页 → 钳到 [1, maxPage](契约 §3)。 */
export function clampPageToTotal(page: number, total: number, pageSize: number): number {
  const maxPage = Math.max(1, Math.ceil(total / pageSize))
  return Math.min(Math.max(1, page), maxPage)
}
