// 生成吞吐 KPI 状态语义(契约 v1.0.3 §2/§3)——纯判定函数(可单测),TodaySummary 消费。
// KPI 读 store.live.decode_tok_s(与环最新非 nil 点同 tick 同源;onThroughput 每 tick 同写)。
// 状态语义:生成中→最新有效吞吐;仅预填充→decode 0+标签「预填充」+预填充实际值;
// 在线确认空闲(completed)→0+「空闲」;unavailable/离线/缺失/采样停摆→「—」(不得伪装空闲)。
// 门控独立(契约 v1.0.3 §5):today 未加载不阻塞本列;live 暂不可用不影响今日累计(Token 列)。
import { formatThroughput } from '@/utils/format'
import type { LiveSnapshot } from '@/api/types'

export interface ThroughputKpi {
  /** 显示值(formatThroughput 语汇:「85.6 tok/s」/「0 tok/s」/「—」)。 */
  value: string
  tone: 'default' | 'ok'
  /** 副标(空串→不渲染):空闲/预填充 · N tok/s/排队中/已断开/引擎离线/引擎已断开。 */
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
  // 采样停摆(新鲜度过期,契约 v1.0.3 §3)→ 实时值「—」;历史累计保留。
  if (liveStale) return { value: '—', tone: 'default', sub: '' }
  const state = live.state
  // 生成中 → 最新有效吞吐;decode 缺失(—)不伪装 0。
  if (state === 'decoding') {
    const v = live.decode_tok_s
    if (v === null || v === undefined) return { value: '—', tone: 'default', sub: '' }
    return { value: formatThroughput(v), tone: 'ok', sub: '' }
  }
  // 仅预填充 → decode 0 + 标签「预填充」+ 预填充实际值。
  if (state === 'prefill') {
    const pre = live.prefill_tok_s
    const sub =
      pre !== null && pre !== undefined ? `预填充 · ${formatThroughput(pre)}` : '预填充'
    return { value: formatThroughput(0), tone: 'default', sub }
  }
  if (state === 'waiting') return { value: '—', tone: 'default', sub: '排队中' }
  if (state === 'disconnected') return { value: '—', tone: 'default', sub: '引擎已断开' }
  // 在线确认空闲 → 0 tok/s + 标签「空闲」。
  if (state === 'completed') {
    return { value: formatThroughput(0), tone: 'default', sub: '空闲' }
  }
  // unavailable → 数据缺失 → 「—」;与 completed(空闲)严格区分,不得伪装空闲。
  return { value: '—', tone: 'default', sub: '' }
}