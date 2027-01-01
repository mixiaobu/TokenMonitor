// 生成吞吐率 KPI 八态语义测试(契约 §2.2)— 纯函数,无 DOM 依赖。
// 覆盖八态表:空闲/预填充/生成中有效/生成中缺速度/排队/引擎离线/过期/不可用,
// 以及传输层门控(SSE 断开、数据缺失)。completed 与 unavailable 严格区分。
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

describe('resolveThroughputKpi(八态语义,契约 §2.2)', () => {
  it('在线确认空闲 → 「0 tok/s」+ 标签「空闲」(零填充仅此态触发)', () => {
    const r = resolveThroughputKpi(input({ live: live({ state: 'completed', decode_tok_s: 0 }) }))
    expect(r.value).toBe('0 tok/s')
    expect(r.sub).toBe('空闲')
  })

  it('正在预填充 → 「0 tok/s」+ 标签「预填充」+ 预填充吞吐率(live 均值)', () => {
    const r = resolveThroughputKpi(
      input({ live: live({ state: 'prefill', decode_tok_s: 0, prefill_tok_s: 245.8 }) }),
    )
    expect(r.value).toBe('0 tok/s')
    expect(r.sub).toBe('预填充 · 245.8 tok/s')
  })

  it('预填充吞吐率不可得 → 「0 tok/s」+ 副标仅「预填充」', () => {
    const r = resolveThroughputKpi(
      input({ live: live({ state: 'prefill', decode_tok_s: 0, prefill_tok_s: null }) }),
    )
    expect(r.value).toBe('0 tok/s')
    expect(r.sub).toBe('预填充')
  })

  it('生成中且采样有效 → 最新真实速度(ok 色,无副标)', () => {
    const r = resolveThroughputKpi(
      input({ live: live({ state: 'decoding', decode_tok_s: 120.5, running: 1 }) }),
    )
    expect(r.value).toBe('120.5 tok/s')
    expect(r.tone).toBe('ok')
    expect(r.sub).toBe('')
  })

  it('生成中但速度暂缺(nil)→ 「—」+「生成中」,不伪装 0', () => {
    const r = resolveThroughputKpi(
      input({ live: live({ state: 'decoding', decode_tok_s: null }) }),
    )
    expect(r.value).toBe('—')
    expect(r.tone).toBe('default')
    expect(r.sub).toBe('生成中')
  })

  it('排队 → 「—」+「排队」', () => {
    const r = resolveThroughputKpi(input({ live: live({ state: 'waiting', queued: 2 }) }))
    expect(r.value).toBe('—')
    expect(r.sub).toBe('排队')
  })

  it('引擎离线 → 「—」+「引擎离线」(今日累计由 Token 列承载,不受影响)', () => {
    const r = resolveThroughputKpi(
      input({ engineOnline: false, live: live({ state: 'decoding', decode_tok_s: 99 }) }),
    )
    expect(r.value).toBe('—')
    expect(r.sub).toBe('引擎离线')
  })

  it('采集超时/数据过期(liveStale)→ 「—」+ 新鲜度标记「更新停摆」', () => {
    const r = resolveThroughputKpi(
      input({ liveStale: true, live: live({ state: 'decoding', decode_tok_s: 99 }) }),
    )
    expect(r.value).toBe('—')
    expect(r.sub).toBe('更新停摆')
  })

  it('不可用(unavailable)→ 「—」+「不可用」,与 completed(空闲)严格区分', () => {
    const r = resolveThroughputKpi(
      input({ live: live({ state: 'unavailable', decode_tok_s: null }) }),
    )
    expect(r.value).toBe('—')
    expect(r.sub).toBe('不可用')
  })

  it('引擎已断开(disconnected)→ 「—」+「引擎已断开」', () => {
    const r = resolveThroughputKpi(input({ live: live({ state: 'disconnected' }) }))
    expect(r.value).toBe('—')
    expect(r.sub).toBe('引擎已断开')
  })

  it('SSE 断开 → 「—」+「已断开」(优先于其余门控)', () => {
    const r = resolveThroughputKpi(
      input({ streamConnected: false, live: live({ state: 'decoding', decode_tok_s: 99 }) }),
    )
    expect(r.value).toBe('—')
    expect(r.sub).toBe('已断开')
  })

  it('数据缺失(live=null,尚未采样)→ 「—」,不得伪装空闲', () => {
    const r = resolveThroughputKpi(input({ live: null }))
    expect(r.value).toBe('—')
    expect(r.sub).toBe('')
  })

  it('八态全表:值+副标与契约 §2.2 一致', () => {
    const table: Array<[ThroughputKpiInput, string, string]> = [
      [input({ live: live({ state: 'completed', decode_tok_s: 0 }) }), '0 tok/s', '空闲'],
      [
        input({ live: live({ state: 'prefill', decode_tok_s: 0, prefill_tok_s: 100 }) }),
        '0 tok/s',
        '预填充 · 100 tok/s',
      ],
      [
        input({ live: live({ state: 'decoding', decode_tok_s: 88 }) }),
        '88 tok/s',
        '',
      ],
      [input({ live: live({ state: 'decoding', decode_tok_s: null }) }), '—', '生成中'],
      [input({ live: live({ state: 'waiting' }) }), '—', '排队'],
      [input({ engineOnline: false }), '—', '引擎离线'],
      [input({ liveStale: true }), '—', '更新停摆'],
      [input({ live: live({ state: 'unavailable' }) }), '—', '不可用'],
    ]
    for (const [inp, value, sub] of table) {
      const r = resolveThroughputKpi(inp)
      expect(r.value).toBe(value)
      expect(r.sub).toBe(sub)
    }
  })
})