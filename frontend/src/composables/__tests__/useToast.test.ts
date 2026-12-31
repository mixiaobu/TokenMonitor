// useToast 单测(v1.0.4 §十一):时长分类/长文案延长与封顶/相同内容合并/同屏上限 3/
// 手动关闭清定时器/悬停暂停与恢复/卸载清理。
// node 环境:最小 window 桩(useToast 只用 window.setTimeout/clearTimeout)+ 假时钟。
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest'

beforeAll(() => {
  const g = globalThis as unknown as Record<string, unknown>
  if (!g.window) {
    g.window = {
      setTimeout: (fn: () => void, ms: number) => setTimeout(fn, ms),
      clearTimeout: (id: number) => clearTimeout(id),
    }
  }
})

describe('useToast', () => {
  beforeEach(() => {
    vi.useFakeTimers()
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  /** 动态导入被测模块并清空模块级单例状态(测试间隔离)。 */
  async function loadToast() {
    const mod = await import('@/composables/useToast')
    mod.clearAllToasts()
    return mod
  }

  it('时长分类:success 2500 / info 3000 / warning 4000 / error 5000', async () => {
    const { toastDuration } = await loadToast()
    expect(toastDuration('success', '已保存')).toBe(2500)
    expect(toastDuration('info', '提示')).toBe(3000)
    expect(toastDuration('warning', '注意')).toBe(4000)
    expect(toastDuration('error', '失败')).toBe(5000)
  })

  it('长文案按时长基准延长(60 字符起 +60ms/字符),封顶 10s', async () => {
    const { toastDuration } = await loadToast()
    expect(toastDuration('success', 'x'.repeat(60))).toBe(2500)
    expect(toastDuration('success', 'x'.repeat(70))).toBe(2500 + 10 * 60)
    expect(toastDuration('error', 'x'.repeat(1000))).toBe(10_000)
  })

  it('closable:error 恒可关闭;≥60 字符长文案可关闭;短文案不可', async () => {
    const { toastClosable } = await loadToast()
    expect(toastClosable('error', '失败')).toBe(true)
    expect(toastClosable('success', 'x'.repeat(60))).toBe(true)
    expect(toastClosable('success', '已保存')).toBe(false)
    expect(toastClosable('info', 'x'.repeat(59))).toBe(false)
  })

  it('到时自动关闭(success 2500ms)', async () => {
    const { useToast } = await loadToast()
    const t = useToast()
    t.success('已保存')
    expect(t.toasts.value).toHaveLength(1)
    vi.advanceTimersByTime(2499)
    expect(t.toasts.value).toHaveLength(1)
    vi.advanceTimersByTime(1)
    expect(t.toasts.value).toHaveLength(0)
  })

  it('相同内容合并:不新增条目,计时重置', async () => {
    const { useToast } = await loadToast()
    const t = useToast()
    t.success('已保存')
    vi.advanceTimersByTime(2000)
    t.success('已保存') // 合并:计时重置为 2500ms
    vi.advanceTimersByTime(2499)
    // 若未重置,2000+2499 > 2500 早已消失;此处仍在 → 重置生效。
    expect(t.toasts.value).toHaveLength(1)
    vi.advanceTimersByTime(1)
    expect(t.toasts.value).toHaveLength(0)
  })

  it('不同 kind 的同内容不合并', async () => {
    const { useToast } = await loadToast()
    const t = useToast()
    t.success('同步完成')
    t.info('同步完成')
    expect(t.toasts.value).toHaveLength(2)
  })

  it('同屏最多 3 条:超出挤掉最旧', async () => {
    const { useToast } = await loadToast()
    const t = useToast()
    t.success('1')
    t.info('2')
    t.warning('3')
    t.error('4')
    expect(t.toasts.value).toHaveLength(3)
    expect(t.toasts.value.map((item) => item.message)).toEqual(['2', '3', '4'])
  })

  it('手动关闭:列表移除且 clearTimeout 被调用', async () => {
    const { useToast } = await loadToast()
    const t = useToast()
    const clearSpy = vi.spyOn(window, 'clearTimeout')
    t.error('失败')
    expect(t.toasts.value[0]?.closable).toBe(true)
    const id = t.toasts.value[0]?.id ?? -1
    t.dismiss(id)
    expect(t.toasts.value).toHaveLength(0)
    expect(clearSpy).toHaveBeenCalledTimes(1)
    clearSpy.mockRestore()
  })

  it('悬停暂停/恢复:暂停期间不倒计时,恢复后按剩余时间关闭', async () => {
    const { useToast, pauseToast, resumeToast } = await loadToast()
    const t = useToast()
    t.success('已保存')
    vi.advanceTimersByTime(1000) // 剩余 1500ms
    pauseToast(t.toasts.value[0]?.id ?? -1)
    vi.advanceTimersByTime(5000) // 未暂停则早已消失
    expect(t.toasts.value).toHaveLength(1)
    resumeToast(t.toasts.value[0]?.id ?? -1)
    vi.advanceTimersByTime(1499)
    expect(t.toasts.value).toHaveLength(1)
    vi.advanceTimersByTime(1)
    expect(t.toasts.value).toHaveLength(0)
  })

  it('clearAllToasts:清空列表与全部定时器', async () => {
    const mod = await loadToast()
    const t = mod.useToast()
    t.success('a')
    t.error('b')
    mod.clearAllToasts()
    expect(t.toasts.value).toHaveLength(0)
    vi.advanceTimersByTime(10_000) // 无残留回调副作用
    expect(t.toasts.value).toHaveLength(0)
  })
})