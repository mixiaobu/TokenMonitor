// 生成吞吐率 KPI 状态语义 — 八态纯判定函数(可单测),TodaySummary 消费。
// KPI 读 store.live.decode_tok_s(与环最新非 nil 点同 tick 同源;onThroughput 每 tick 同写)。
// 八态(契约 §2.2):在线确认空闲→0+「空闲」;正在预填充→0+「预填充」+预填充吞吐率(live 均值);
// 生成中且采样有效→最新真实速度;生成中但速度暂缺→「—」+「生成中」;排队→「—」+「排队」;
// 引擎离线→「—」+「引擎离线」;采集超时/数据过期→「—」+ 新鲜度标记「更新停摆」;
// 不可用→「—」+「不可用」。零填充仅「在线确认空闲」触发;generating/queued 缺速度一律 nil(—),
// 不得伪装 0。门控独立:today 未加载不阻塞本列;live 暂不可用不影响今日累计(Token 列)。
import { formatThroughput } from '@/utils/format'
import type { LiveSnapshot } from '@/api/types'

export interface ThroughputKpi {
  /** 显示值(formatThroughput 语汇:「85.6 tok/s」/「0 tok/s」/「—」)。 */
  value: string
  tone: 'default' | 'ok'
  /** 副标(空串→不渲染):空闲/预填充 · N tok/s/生成中/排队/引擎离线/更新停摆/不可用/已断开。 */
  sub: string
}

export interface ThroughputKpiInput {
  /** SSE 传输层连接状态。 */
  streamConnected: boolean
  /** 引擎在线(engine.online)。 */
  engineOnline: boolean
  /** store.live(尚未采样/快照未到达→null)。 */
  live: LiveSnapshot | null
  /** 采样停摆(useFreshness.liveStale;lastLiveSampleAt 超阈值未推进)。 */
  liveStale: boolean
}

export function resolveThroughputKpi(input: ThroughputKpiInput): ThroughputKpi {
  const { streamConnected, engineOnline, live, liveStale } = input
  // SSE 断开 → 实时值不可用(今日累计由 Token 列承载,不受影响)。
  if (!streamConnected) return { value: '—', tone: 'default', sub: '已断开' }
  // 引擎离线 → 「—」;不抹掉今日累计(那是 Token 列的职责)。
  if (!engineOnline) return { value: '—', tone: 'default', sub: '引擎离线' }
  // 数据缺失(尚未采样/快照未到达)→ 「—」;不得伪装空闲。
  if (!live) return { value: '—', tone: 'default', sub: '' }
  // 采集超时/数据过期(新鲜度标记)→ 实时值「—」;历史累计保留。
  if (liveStale) return { value: '—', tone: 'default', sub: '更新停摆' }
  const state = live.state
  // 生成中且采样有效 → 最新真实速度;速度暂缺(nil)→「—」+「生成中」,不伪装 0。
  if (state === 'decoding') {
    const v = live.decode_tok_s
    if (v === null || v === undefined) {
      return { value: '—', tone: 'default', sub: '生成中' }
    }
    return { value: formatThroughput(v), tone: 'ok', sub: '' }
  }
  // 正在预填充 → 0 + 标签「预填充」+ 预填充吞吐率(live 均值;不可得→仅标签)。
  if (state === 'prefill') {
    const pre = live.prefill_tok_s
    const sub =
      pre !== null && pre !== undefined ? `预填充 · ${formatThroughput(pre)}` : '预填充'
    return { value: formatThroughput(0), tone: 'default', sub }
  }
  if (state === 'waiting') return { value: '—', tone: 'default', sub: '排队' }
  if (state === 'disconnected') return { value: '—', tone: 'default', sub: '引擎已断开' }
  // 在线确认空闲 → 0 tok/s + 标签「空闲」(零填充仅此态触发)。
  if (state === 'completed') {
    return { value: formatThroughput(0), tone: 'default', sub: '空闲' }
  }
  // unavailable → 「—」+「不可用」;与 completed(空闲)严格区分,不得伪装空闲。
  return { value: '—', tone: 'default', sub: '不可用' }
}