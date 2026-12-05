import { mockNow } from '../clock.ts'
// 用户画像里的「节点防御」块（GET v1/users/:id/profile 的 defense）
//
// 真实后端（node/service/defense_user_view.go）按用户出现过的 IP 现算：每个来源给一条，
// 带网络归类、画像分、生效中的封禁规则与最近 30 天的事件数。这里照同一形状造数：
// 每个 IP 都会有一行（节点上没出现过的事件数为 0、没有封禁），另有两个出口是「真有事」的，
// 好让详情页的封禁、风险、归类三种状态都能看到。

export interface MockDefenseSource {
  source: string
  kind: string
  domestic: boolean
  asn: number
  as_name: string
  country: string
  confidence: string
  score: number
  band: string
  evidence: Array<{ code: string; points: number; detail: string }>
  blocked: boolean
  level: number
  rule_expires_at: string | null
  events: number
  last_seen: string | null
}

export interface MockDefenseView {
  sources: MockDefenseSource[]
  worst: string
  blocked: number
}

const MIN = 60_000
const BANDS = ['low', 'watch', 'elevated', 'high', 'severe'] as const
const bandOf = (score: number): string =>
  score >= 80 ? 'severe' : score >= 60 ? 'high' : score >= 40 ? 'elevated' : score >= 20 ? 'watch' : 'low'
const at = (msAgo: number) => new Date(mockNow() - msAgo).toISOString()
const soon = (ms: number) => new Date(mockNow() + ms).toISOString()
const ev = (code: string, points: number, detail: string) => ({ code, points, detail })

/**
 * 有防御记录的来源。两个出口都是「共享出口」场景：
 * - 198.51.100.18：5 个账号从这里登录过，也在节点上有探测事件（不在封禁里，只观察）
 * - 203.0.113.45：机房出口，3 个账号共用，画像高、正在 L4 临时封禁
 */
const FACTS: Readonly<Record<string, Omit<MockDefenseSource, 'source'>>> = {
  '198.51.100.18': {
    kind: 'datacenter',
    domestic: false,
    asn: 64500,
    as_name: 'ACME-CUSTOMER-LTD',
    country: 'SG',
    confidence: 'medium',
    score: 45,
    band: bandOf(45),
    evidence: [
      ev('probe_traffic', 10, '握手异常、非协议字节或被拒绝的探测'),
      ev('server_spread', 10, '同时试探 2 台服务器'),
      ev('rate_peak', 15, '最高每小时 96 次'),
      ev('sustained', 10, '连续 7 小时都有活动'),
      ev('panel_shared', 0, '5 个账号从这个地址登录过面板，更像共享出口，不作为真用户的佐证'),
    ],
    blocked: false,
    level: 0,
    rule_expires_at: null,
    events: 1320,
    last_seen: at(9 * MIN),
  },
  '203.0.113.45': {
    kind: 'datacenter',
    domestic: false,
    asn: 14061,
    as_name: 'DIGITALOCEAN-ASN',
    country: 'US',
    confidence: 'high',
    score: 72,
    band: bandOf(72),
    evidence: [
      ev('multi_port', 35, '同一来源碰了本机多个端口'),
      ev('net_overseas_datacenter', 10, '海外机房 / 云网络（把握高）'),
      ev('probe_traffic', 10, '握手异常、非协议字节或被拒绝的探测'),
      ev('sustained', 10, '连续 6 小时都有活动'),
      ev('recurring', 7, '3 天里出现过'),
    ],
    blocked: true,
    level: 4,
    rule_expires_at: soon(37 * MIN),
    events: 2864,
    last_seen: at(4 * MIN),
  },
}

/** 没有防御事件的来源也会有一行：分数只反映网络归类，封禁为空 */
function plain(source: string, kind: string): MockDefenseSource {
  const dc = kind === 'datacenter' || kind === 'scanner'
  const score = dc ? 10 : 0
  return {
    source,
    kind,
    domestic: false,
    asn: 0,
    as_name: '',
    country: '',
    confidence: dc ? 'medium' : '',
    score,
    band: bandOf(score),
    evidence: dc ? [ev('net_overseas_datacenter', 10, '海外机房 / 云网络（把握中）')] : [],
    blocked: false,
    level: 0,
    rule_expires_at: null,
    events: 0,
    last_seen: null,
  }
}

/** 与 Go 的 defenseSourceKey 同口径：IPv4 原样，IPv6 取 /64 */
function sourceKey(raw: string): string {
  const s = raw.trim()
  if (!s.includes(':')) return s
  const groups = s.split(':')
  if (groups.length < 3) return s
  return `${groups.slice(0, 3).join(':')}::/64`
}

/** geoOf 由 security.ts 传入：这里不反向依赖它，避免模块循环 */
export type GeoLookup = (ip: string) => { geo: string; kind: string }

const ipintelKind = (geoKind: string): string => {
  switch (geoKind) {
    case 'residential':
      return 'isp'
    case 'loopback':
      return 'private'
    case 'datacenter':
    case 'scanner':
    case 'education':
    case 'mobile':
    case 'private':
      return geoKind
    default:
      return 'unknown'
  }
}

export function userDefense(ips: readonly string[], geo: GeoLookup): MockDefenseView {
  const seen = new Set<string>()
  const sources: MockDefenseSource[] = []
  for (const raw of ips) {
    const key = sourceKey(raw)
    if (!key || seen.has(key) || sources.length >= 50) continue
    seen.add(key)
    const known = FACTS[key]
    if (known) {
      sources.push({ source: key, ...known })
      continue
    }
    const g = geo(key)
    sources.push(plain(key, ipintelKind(g.kind)))
  }
  let worst = ''
  const rank = (b: string) => BANDS.indexOf(b as (typeof BANDS)[number])
  for (const s of sources) if (rank(s.band) > rank(worst)) worst = s.band
  sources.sort((a, b) => Number(b.blocked) - Number(a.blocked) || b.score - a.score || a.source.localeCompare(b.source))
  return { sources, worst, blocked: sources.filter((s) => s.blocked).length }
}
