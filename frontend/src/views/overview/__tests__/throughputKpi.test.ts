// 生成吞吐 KPI 状态语义测试(契约 v1.0.3 §2/§3)——纯函数,无 DOM 依赖。
// 覆盖:生成中→最新有效吞吐;仅预填充→0+「预填充」+实际值;在线空闲→0+「空闲」;
// unavailable/离线/缺失/停摆→「—」(不得伪装空闲);completed 与 unavailable 严格区分。
import { describe, expect, it } from 'vitest'
import { resolveThroughputKpi, type ThroughputKpiInput } from '../throughputKpi'
import type { LiveSnapshot } from '@/api/types'

function live(partial: Partial<LiveSnapshot>): LiveSnapshot {
  return {
    state: 'completed',
    decode_tok_s: null,
    prefill_tok_s: null,
    queued: null,
    ...partial,
  }
}

function input(partial: Partial<ThroughputKpiInput> = {}): ThroughputKpiInput {
  return {
    streamConnected: true,
    engineOnline: true,
    live: live({}),
    liveStale: false,
    ...partial,
  }
}

describe('resolveThroughputKpi(生成吞吐状态语义,契约 v1.0.3 §2/§3)', () => {
  it('生成中 → 最新有效吞吐(ok 色,无副标)', () => {
    const r = resolveThroughputKpi(input({ live: live({ state: 'decoding', decode_tok_s: 120.5, running: 1 }) }))
    expect(r.value).toBe('120.5 tok/s')
    expect(r.tone).toBe('ok')
    expect(r.sub).toBe('')
  })

  it('生成中但 decode 缺失(null)→ 「—」,不伪装 0', () => {
    const r = resolveThroughputKpi(input({ live: live({ state: 'decoding', decode_tok_s: null }) }))
    expect(r.value).toBe('—')
    expect(r.tone).toBe('default')
  })

  it('仅预填充 → decode 0 + 标签「预填充」+ 预填充实际值', () => {
    const r = resolveThroughputKpi(input({ live: live({ state: 'prefill', decode_tok_s: 0, prefill_tok_s: 245.8 }) }))
    expect(r.value).toBe('0 tok/s')
    expect(r.sub).toBe('预填充 · 245.8 tok/s')
  })

  it('仅预填充且预填充速率不可得 → 「0 tok/s」+ 副标仅「预填充」', () => {
    const r = resolveThroughputKpi(input({ live: live({ state: 'prefill', decode_tok_s: 0, prefill_tok_s: null }) }))
    expect(r.value).toBe('0 tok/s')
    expect(r.sub).toBe('预填充')
  })

  it('在线确认空闲(completed)→ 「0 tok/s」+ 标签「空闲」', () => {
    const r = resolveThroughputKpi(input({ live: live({ state: 'completed', decode_tok_s: 0 }) }))
    expect(r.value).toBe('0 tok/s')
    expect(r.sub).toBe('空闲')
  })

  it('unavailable → 「—」,与 completed(空闲)严格区分,不得伪装空闲', () => {
    const r = resolveThroughputKpi(input({ live: live({ state: 'unavailable', decode_tok_s: null }) }))
    expect(r.value).toBe('—')
    expect(r.sub).toBe('')
  })

  it('排队中(waiting)→ 「—」+ 副标「排队中」', () => {
    const r = resolveThroughputKpi(input({ live: live({ state: 'waiting', queued: 2 }) }))
    expect(r.value).toBe('—')
    expect(r.sub).toBe('排队中')
  })

  it('引擎已断开(disconnected)→ 「—」+ 副标「引擎已断开」', () => {
    const r = resolveThroughputKpi(input({ live: live({ state: 'disconnected' }) }))
    expect(r.value).toBe('—')
    expect(r.sub).toBe('引擎已断开')
  })

  it('SSE 断开 → 「—」+ 副标「已断开」(优先于其余门控)', () => {
    const r = resolveThroughputKpi(input({ streamConnected: false, live: live({ state: 'decoding', decode_tok_s: 99 }) }))
    expect(r.value).toBe('—')
    expect(r.sub).toBe('已断开')
  })

  it('引擎离线 → 「—」+ 副标「引擎离线」(今日累计由 Token 列承载,不受影响)', () => {
    const r = resolveThroughputKpi(input({ engineOnline: false, live: live({ state: 'decoding', decode_tok_s: 99 }) }))
    expect(r.value).toBe('—')
    expect(r.sub).toBe('引擎离线')
  })

  it('数据缺失(live=null,尚未采样)→ 「—」,不得伪装空闲', () => {
    const r = resolveThroughputKpi(input({ live: null }))
    expect(r.value).toBe('—')
    expect(r.sub).toBe('')
  })

  it('采样停摆(liveStale)→ 「—」(历史累计保留,由消费方承载)', () => {
    const r = resolveThroughputKpi(input({ liveStale: true, live: live({ state: 'decoding', decode_tok_s: 99 }) }))
    expect(r.value).toBe('—')
    expect(r.sub).toBe('')
  })
})