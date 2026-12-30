// 请求阶段(Phase)显示映射 — 设计系统 §5.1:阶段列用 8px 状态点 + 文字,不用彩色 Badge。
import type { Phase } from '@/api/types'

export const PHASE_LABEL: Record<Phase, string> = {
  waiting: '排队中',
  prefill: '预填充',
  decoding: '生成中',
  completed: '已完成',
  disconnected: '已断开',
  unavailable: '不可用',
}

/** 阶段点颜色(CSS 变量,禁止硬编码)。 */
export const PHASE_DOT: Record<Phase, string> = {
  waiting: 'var(--text-3)',
  prefill: 'var(--brand)',
  decoding: 'var(--ok)',
  completed: 'var(--text-3)',
  disconnected: 'var(--danger)',
  unavailable: 'var(--warn)',
}

// DataTable 插槽作用域的 row 为 any,直接索引 Record<Phase, string> 会触发 TS7053;
// 以下辅助函数接受 string 并对未知阶段安全回退(点用中性色、文字显示原值)。
export function phaseLabel(phase: string): string {
  return (PHASE_LABEL as Record<string, string>)[phase] ?? phase
}

export function phaseDot(phase: string): string {
  return (PHASE_DOT as Record<string, string>)[phase] ?? 'var(--text-3)'
}