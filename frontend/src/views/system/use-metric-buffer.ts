// 历史指标滚动缓冲 — REST 历史(getSystemHistory)+ SSE 实时点追加,按 ts 去重合并、按窗口裁剪。
// 数据流(fe-foundation 约定):全应用仅 engine store 持有一条 SSE 连接;
// 本组合式只负责「窗口切换/初次进入拉历史」与「store.system 变化时追加点」。
// Phase 4(冻结 §4/§D9):metric 扩展 gpu_temp;metric/window/gpu 一律响应式 ref——
// 序列键(metric+gpu)变化时清空缓冲再拉取(不同设备/指标曲线不混串,§D4),
// 窗口切换仅合并裁剪(保留窗口内旧点,与 REST 历史去重合并)。
import { ref, watch, type Ref } from 'vue'
import { ApiError, getSystemHistory } from '@/api/client'
import type { SystemStatus } from '@/api/types'
import { mergePoints, prunePoints, WINDOW_MS, type HistPoint, type TrendWindow } from './trend-utils'

export type SystemMetric = 'gpu_util' | 'gpu_mem' | 'gpu_temp' | 'cpu' | 'mem'

/** ref 兼容容器:Ref 与 ComputedRef 均可(本 composable 只读 .value,不写入)。 */
export type RefLike<T> = Ref<T> | { readonly value: T }

export interface MetricBufferOptions {
  /** 当前指标(响应式;变化→重载,序列变化时清空缓冲)。 */
  metricRef: RefLike<SystemMetric>
  windowRef: RefLike<TrendWindow>
  /** gpu_* 指标必传:当前 GPU index(响应式);cpu/mem 忽略。 */
  gpuRef?: RefLike<number | undefined>
  /** 可选:序列身份键(如 `${index}:${uuid}`)。参与序列键判定——
   *  重新枚举后同一 index 指向另一台设备(§D4:服务端环按 UUID 组织)时也清缓冲,
   *  避免旧设备点残留混入新曲线。 */
  gpuKeyRef?: RefLike<string>
}

export interface MetricBuffer {
  points: Ref<HistPoint[]>
  loading: Ref<boolean>
  error: Ref<string | null>
  /** 拉取当前窗口历史(合并进现有缓冲);组件 onMounted 调用。 */
  reload: () => Promise<void>
  /** 追加一个实时点(SSE system 事件驱动;value null = 断档,不补 0,§D6/§D9)。 */
  append: (ts: number, value: number | null) => void
}

export function useMetricBuffer(opts: MetricBufferOptions): MetricBuffer {
  const points = ref<HistPoint[]>([])
  const loading = ref(false)
  const error = ref<string | null>(null)
  let seq = 0
  let lastSeriesKey = ''

  /** 序列键:metric + gpu 身份(index 或 uuid 身份键;cpu/mem 恒 -1)。
   *  键变化 = 另一条曲线 → 清缓冲。 */
  function seriesKey(): string {
    const m = opts.metricRef.value
    if (!m.startsWith('gpu_')) return `${m}:-1`
    const idKey = opts.gpuKeyRef?.value
    return `${m}:${idKey ?? opts.gpuRef?.value ?? 0}`
  }

  async function reload(): Promise<void> {
    const my = ++seq
    const key = seriesKey()
    if (key !== lastSeriesKey) {
      // 切换指标/GPU:旧序列点不得混入新曲线(冻结 §D4:不串行、不挪用)
      points.value = []
      lastSeriesKey = key
    }
    loading.value = true
    error.value = null
    try {
      const metric = opts.metricRef.value
      const gpu = metric.startsWith('gpu_') ? opts.gpuRef?.value : undefined
      const res = await getSystemHistory(metric, opts.windowRef.value, gpu)
      if (my !== seq) return // 过期响应:序列/窗口已再次切换
      points.value = prunePoints(
        mergePoints(points.value, res.points),
        WINDOW_MS[opts.windowRef.value],
      )
    } catch (e) {
      if (my !== seq) return
      error.value = e instanceof ApiError ? e.message : '历史数据加载失败'
    } finally {
      if (my === seq) loading.value = false
    }
  }

  function append(ts: number, value: number | null): void {
    points.value = prunePoints(
      mergePoints(points.value, [{ ts, value }]),
      WINDOW_MS[opts.windowRef.value],
    )
  }

  watch(
    [() => opts.metricRef.value, () => opts.windowRef.value, () => opts.gpuRef?.value, () => opts.gpuKeyRef?.value],
    () => {
      void reload()
    },
  )

  return { points, loading, error, reload, append }
}

/** 显存容量占比(gpu_mem 指标口径,§D5):后端 mem_percent 优先,缺失→used/total 派生。 */
function gpuMemPercent(g: {
  mem_percent?: number | null
  mem_used_mb?: number | null
  mem_total_mb?: number | null
}): number | null {
  if (g.mem_percent != null && Number.isFinite(g.mem_percent)) return g.mem_percent
  const u = g.mem_used_mb
  const t = g.mem_total_mb
  if (u != null && t != null && t > 0) return (u / t) * 100
  return null
}

/** 当前指标+所选 GPU 的实时值(SSE 追加点用);不可得→null=断档,不补 0(§D6)。
 *  供各分区内嵌图表(MiniTrend)统一调用;单卡 error 时该卡字段已为 null,天然断档。 */
export function currentMetricValue(system: SystemStatus, metric: SystemMetric, gpuIndex?: number): number | null {
  if (metric.startsWith('gpu_')) {
    const g = system.gpus.find((x) => x.index === gpuIndex)
    if (!g) return null
    if (metric === 'gpu_util') return g.util
    if (metric === 'gpu_mem') return gpuMemPercent(g)
    return g.temp_c
  }
  if (metric === 'cpu') return system.cpu.percent ?? null
  return system.mem.percent ?? null
}