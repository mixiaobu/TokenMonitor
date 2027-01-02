// API 客户端纯函数单测(契约 §3 请求 hygiene / 本机判定)。
import { describe, expect, it } from 'vitest'
import { isAbortError, isLocalHostname, qs } from '../client'

describe('isLocalHostname(本机客户端判定,契约 §3)', () => {
  it('回环族与桌面窗口主机名 → 本机', () => {
    for (const h of ['127.0.0.1', 'localhost', 'wails.localhost', '0.0.0.0', '::1']) {
      expect(isLocalHostname(h)).toBe(true)
    }
  })

  it('大小写不敏感', () => {
    expect(isLocalHostname('LocalHost')).toBe(true)
    expect(isLocalHostname('WAILS.LOCALHOST')).toBe(true)
  })

  it('LAN/公网 IP 与域名 → 远程', () => {
    for (const h of [
      '192.168.102.5',
      '10.0.0.8',
      '172.16.0.1',
      'example.com',
      'myhost.local',
      // 形似回环但非回环:子域伪装不得误判
      '127.0.0.1.evil.com',
      'localhost.example.com',
    ]) {
      expect(isLocalHostname(h)).toBe(false)
    }
  })
})

describe('isAbortError(取消错误识别,契约 §3)', () => {
  it('DOMException name=AbortError → true', () => {
    expect(isAbortError(new DOMException('The user aborted a request.', 'AbortError'))).toBe(true)
  })

  it('普通 Error / 其他 DOMException → false', () => {
    expect(isAbortError(new Error('boom'))).toBe(false)
    expect(isAbortError(new DOMException('nope', 'NotSupportedError'))).toBe(false)
  })

  it('name 匹配的类 Error 对象也识别(跨 realm 兜底)', () => {
    const e = new Error('aborted')
    e.name = 'AbortError'
    expect(isAbortError(e)).toBe(true)
  })

  it('非错误值 → false,不抛出', () => {
    expect(isAbortError(null)).toBe(false)
    expect(isAbortError(undefined)).toBe(false)
    expect(isAbortError('AbortError')).toBe(false)
  })
})

describe('qs(查询参数序列化)', () => {
  it('跳过 undefined/null,其余字符串化', () => {
    expect(qs({ a: 1, b: undefined, c: null, d: 'x' })).toBe('a=1&d=x')
  })
})