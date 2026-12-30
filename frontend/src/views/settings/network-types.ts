// 网络地址结构化类型 — Phase 1.5 §8:GET /api/v1/settings 的 network.addresses
// 为结构化条目(kind/url/label/iface/virtual),recommended 为推荐 LAN IPv4。
// 旧版服务无这些字段:前端必须回落 local_urls/lan_urls(兼容展示)。
import type { Settings } from '@/api/types'

export interface NetAddress {
  /** loopback | lan_ipv4 | ipv6 | virtual | vpn */
  kind: string
  /** 裸 IP 文本 */
  address: string
  /** http 访问 URL;"" 表示监听地址族不支持或不可标记为可访问(只展示地址) */
  url: string
  /** 展示用网卡名 */
  label: string
  /** 网卡名(与 label 同源,保留契约字段) */
  iface: string
  virtual: boolean
}

// 注意:interface 不能 extends 索引访问类型,用交叉类型别名。
export type NetworkExt = Settings['network'] & {
  addresses?: NetAddress[]
  recommended?: NetAddress | null
}

/** 分类展示顺序与中文名(不得无差别标记可访问)。 */
export const KIND_ORDER = ['loopback', 'lan_ipv4', 'ipv6', 'virtual', 'vpn'] as const

export const KIND_LABELS: Record<string, string> = {
  loopback: '本机',
  lan_ipv4: '局域网 IPv4',
  ipv6: 'IPv6',
  virtual: '虚拟网卡',
  vpn: 'VPN',
}

export function kindLabel(kind: string): string {
  return KIND_LABELS[kind] ?? kind
}

/** 安全取 network 扩展字段(旧服务返回 undefined 时回落)。 */
export function networkExt(s: Settings | null): NetworkExt | null {
  return (s?.network ?? null) as NetworkExt | null
}

/** 把地址按分类分组(保持 KIND_ORDER 顺序;未知 kind 归入末尾)。 */
export function groupByKind(addrs: NetAddress[]): { kind: string; items: NetAddress[] }[] {
  const groups: { kind: string; items: NetAddress[] }[] = []
  const seen = new Set<string>()
  for (const kind of KIND_ORDER) {
    const items = addrs.filter((a) => a.kind === kind)
    if (items.length > 0) {
      groups.push({ kind, items })
      seen.add(kind)
    }
  }
  for (const a of addrs) {
    if (!seen.has(a.kind)) {
      seen.add(a.kind)
      let g = groups.find((x) => x.kind === a.kind)
      if (!g) {
        g = { kind: a.kind, items: [] }
        groups.push(g)
      }
      g.items.push(a)
    }
  }
  return groups
}