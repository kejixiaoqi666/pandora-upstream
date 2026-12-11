// 后台假后端：访问日志、海外与设备环报表、访问导出（从 security.ts 拆出）

import { randomUUID } from 'node:crypto'
import type { Json, MockContext, MockResult } from '../types.ts'
import { uaFamily } from '../../../src/admin/screens/security/ua-family.ts'
import { userStore, type User } from './users.ts'
import { mockNow } from '../clock.ts'
import { BROWSER, audit, csvCell, csvSafe, emailOf, idsByEmail, record, sessionId, ua } from './security-audit.ts'
import type { AuditRow } from './security-audit.ts'
import {
  ADMIN_IP,
  ATTACK_UA,
  DAY,
  MIN,
  UUID,
  geoOf,
  homeIp,
  indexOf,
  invalid,
  iso,
  mobileIp,
  overseasGeo,
  reply,
  userAt,
} from './security-shared.ts'

// ---------------------------------------------------------------------------
// 访问日志：审计与订阅拉取两路归并（access_log.go）
// ---------------------------------------------------------------------------
type Fetch = ({ request_id: null } | { request_id: string; id: string; subscription_id: string | null; credential_id: string | null }) & {
  at: string
  user: User | null
  ip: string
  ua: string
  result: string
  format: string
  /** 我们自己的运维拉取（带对了运维令牌，照 Go 的 ops 列）：访问日志标「运维」，溯源、画像来源数不算 */
  ops?: boolean
}

export const fetches: Fetch[] = []

const CLIENTS = ['clash-verge/2.0.4', 'sing-box/1.10.1', 'Shadowrocket/2.2.53', 'v2rayN/7.1']

const sharedRequest = '10000000-0000-4000-8000-00001234abcd'

const sameSuffixRequest = '20000000-0000-4000-8000-00001234abcd'

/** 订阅份和凭据在造拉取行时记定，不由查询时的当前订阅或网关身份反推。 */
export function fetchesForRequest(id: string) {
  return fetches.flatMap((f) => f.request_id === id ? [{ id: f.id, at: f.at, user_id: f.user?.id ?? null, email: f.user?.email ?? '',
    subscription_id: f.subscription_id, credential_id: f.credential_id, ua_family: uaFamily(f.ua), result: f.result, format: f.format || null, ops: f.ops ?? false,
  }] : []).sort((a, b) => b.at.localeCompare(a.at) || a.id.localeCompare(b.id))
}

/** 画像复用访问明细的同一条拉取；行为画像不计运维请求。 */
export function recentAccountFetches(userID: string) {
  return fetches.filter((f) => f.user?.id === userID && !f.ops).slice(0, 30)
    .map((f) => ({ at: f.at, request_id: f.request_id, ip: f.ip, user_agent: f.ua, family: uaFamily(f.ua), result: f.result }))
}

function fetchFormat(ua: string): string {
  const fam = uaFamily(ua)
  if (fam === 'clash') return 'clash'
  if (fam === 'sing-box') return 'singbox'
  if (fam === 'surge') return 'surge'
  if (fam === 'quantumult') return 'quantumultx'
  return 'uri'
}

const userHasLiveSub = (u: User) => u.subs.some((s) => s.status === 'active')

;(function seedFetches() {
  const credentials = new Map<string, string>()
  for (let k = 0; k < 120; k++) {
    const scan = k % 11 === 5
    if (scan) {
      fetches.push({ at: iso((k * 37 + 1) * MIN), request_id: null, user: null, ip: '203.0.113.14', ua: 'curl/8.4.0', result: 'not_found', format: '' })
      continue
    }
    const idx = (k * 7 + 1) % 48
    const user = userStore[idx]!
    const ip = k % 3 === 0 ? mobileIp(idx) : homeIp(idx)
    const uaStr = CLIENTS[idx % CLIENTS.length]!
    const live = userHasLiveSub(user)
    const result = !live ? 'expired' : k % 17 === 8 ? 'rate_limited' : k % 23 === 11 ? 'error' : 'ok'
    const row = { at: iso((k * 37 + 1) * MIN), user, ip, ua: uaStr, result, format: fetchFormat(uaStr) }
    const sub = user.subs[0]
    if (k >= 12 || !sub) { fetches.push({ ...row, request_id: null }); continue }
    let credential = credentials.get(sub.id)
    if (!credential) { credential = randomUUID(); credentials.set(sub.id, credential) }
    const request = k === 0 || k === 2 ? sharedRequest : k === 1 ? sameSuffixRequest : randomUUID()
    fetches.push({ ...row, request_id: request, id: randomUUID(), subscription_id: sub.id, credential_id: credential })
  }
  // 一条运维拉取（我们自己的验收脚本）：访问日志能看到并标「运维」，统计不算
  fetches.unshift({ at: iso(2 * MIN), request_id: null, user: userStore[0]!, ip: '198.51.100.250', ua: 'clash.meta', result: 'ok', format: 'clash', ops: true })
})()

/** 最近一条冲着 k.liu 的匿名登录失败是否在 10 分钟内 */
function recentKlLoginFailed(): boolean {
  const kl = userStore[1]!
  for (const r of audit) {
    if (
      r.action === 'user.login_failed' &&
      r.actor_id === null &&
      r.resource_type === 'user' &&
      r.resource_id === kl.id
    ) {
      return mockNow() - Date.parse(r.occurred_at) < 10 * MIN
    }
  }
  return false
}

/** 实时监控要看得到新行：每次读按流逝时间补事件，约 6 秒一条，一次最多 3 条 */
let lastTick = mockNow()

export function tick() {
  const due = Math.min(3, Math.floor((mockNow() - lastTick) / 6000))
  for (let i = 0; i < due; i++) {
    const n = audit.length + fetches.length
    const u = userAt(n * 7)
    const ui = indexOf(u)
    const ip = homeIp(ui)
    const at = new Date(mockNow() - (due - 1 - i) * 1000).toISOString()
    if (n % 3 === 0) {
      if (ui === 1) {
        const kl = userStore[1]!
        if (!recentKlLoginFailed()) {
          record({
            at,
            actor_kind: 'anonymous',
            actor_id: null,
            actor_email: null,
            action: 'user.login_failed',
            resource_type: 'user',
            resource_id: kl.id,
            resource_label: null,
            api_domain: 'public',
            outcome: 'failure',
            reason: 'invalid_credentials',
            auth_context: null,
            source_ip: n % 2 === 0 ? '203.0.113.48' : '203.0.113.19',
            user_agent: ATTACK_UA,
          })
        } else {
          const uaStr = CLIENTS[ui % CLIENTS.length]!
          fetches.unshift({ at, request_id: null, user: u, ip, ua: uaStr, result: 'ok', format: fetchFormat(uaStr) })
        }
      } else if (u.status === 'active') {
        // Go 只让 active 账号登录成功：停用、待激活的这一拍什么都不写
        record({
          at,
          actor_kind: 'user',
          actor_id: u.id,
          actor_email: u.email,
          action: 'user.login',
          resource_type: 'session',
          resource_id: sessionId(),
          resource_label: null,
          api_domain: 'public',
          outcome: 'success',
          reason: null,
          auth_context: 'session',
          source_ip: ip,
          user_agent: ua(ui),
        })
        u.last_login_at = at
      }
    } else {
      const uaStr = CLIENTS[ui % CLIENTS.length]!
      fetches.unshift({ at, request_id: null, user: u, ip, ua: uaStr, result: 'ok', format: fetchFormat(uaStr) })
    }
  }
  if (due > 0) lastTick = mockNow()
}

/** accessCategoryRules：先命中者胜，admin 排在 payment 前面 */
const CATEGORY_RULES: ReadonlyArray<readonly [string, readonly string[]]> = [
  ['login', ['user.login', 'auth.quick_login', 'auth.mail_link_login']],
  ['register', ['user.registered']],
  ['reset_password', ['user.password', 'user.reset']],
  ['order', ['order.']],
  ['admin', ['node.', 'route_group.', 'admin.', 'server.', 'plan.', 'payment_provider.']],
  ['payment', ['payment']],
  ['ticket', ['ticket.']],
]

const categoryOf = (action: string) => CATEGORY_RULES.find(([, ps]) => ps.some((p) => action.startsWith(p)))?.[0] ?? 'other'

const KNOWN_CATEGORIES = new Set([...CATEGORY_RULES.map(([c]) => c), 'other', 'subscribe', 'blocked', 'audit'])

/** 防御中心拦下的请求（访问日志「被拦截」一路，照 Go security 的 HitEvents）：guard.ts 登记，这里不反向 import */
export interface GuardHit {
  at: string
  request_id: string | null
  scope: string
  verdict: string
  reason: string
  ip: string
  user_agent: string
  user_id: string | null
}

let guardHits: () => GuardHit[] = () => []

export function setGuardHitSource(fn: () => GuardHit[]): void {
  guardHits = fn
}

/** 只并真拦下的三种（Go 的 hitVerdicts） */
const HIT_VERDICTS = new Set(['blocked', 'honeypot', 'challenged'])

type AccessItem = Record<string, string | null | boolean>

/** omitempty：空串的键不出现 */
const compact = (o: Record<string, string>): AccessItem => Object.fromEntries(Object.entries(o).filter(([, v]) => v !== ''))

function accessAuditItem(r: AuditRow): AccessItem & { occurred_at: string } {
  const g = geoOf(r.source_ip ?? '')
  const target =
    r.actor_id === null && r.action === 'user.login_failed' && r.resource_type === 'user' && r.resource_id
      ? { target_user_id: r.resource_id, target_user_email: emailOf(r.resource_id) ?? '' }
      : { target_user_id: '', target_user_email: '' }
  return {
    request_id: r.request_id ?? null,
    ...compact({
      category: categoryOf(r.action),
      action: r.action,
      user_id: r.actor_id ?? '',
      user_email: emailOf(r.actor_id) ?? '',
      ...target,
      ip: r.source_ip ?? '',
      geo: g.geo,
      network_kind: g.kind,
      user_agent: r.user_agent ?? '',
      outcome: r.outcome,
    }),
    occurred_at: r.occurred_at,
  }
}

export function accessList(ctx: MockContext, exportAll = false): MockResult {
  const q = ctx.query
  const lim = Number((q.get('limit') ?? '').trim())
  const limit = Number.isInteger(lim) && lim > 0 && lim <= 200 ? lim : 50
  const off = Number((q.get('offset') ?? '').trim())
  const offset = Number.isInteger(off) && off > 0 ? off : 0
  const category = (q.get('category') ?? '').trim().toLowerCase()
  if (category && !KNOWN_CATEGORIES.has(category)) return invalid({ category: '不认识的分类' })
  const outcome = (q.get('outcome') ?? '').trim().toLowerCase()
  if (!['', 'success', 'failure', 'denied', 'partial', 'error'].includes(outcome)) return invalid({ outcome: '只支持 success、failure、denied、partial 或 error' })
  const ip = (q.get('ip') ?? '').trim()
  const who = (q.get('user') ?? '').trim()
  const ids: Set<string> | null = !who ? null : UUID.test(who) ? new Set([who.toLowerCase()]) : idsByEmail(who)
  const auditUserHit = (r: AuditRow) =>
    ids === null || (r.actor_id !== null && ids.has(r.actor_id)) || (r.action === 'user.login_failed' && r.resource_type === 'user' && r.resource_id !== null && ids.has(r.resource_id))
  const fetchUserHit = (userId: string | undefined) => ids === null || (userId !== undefined && ids.has(userId))

  const items: Array<Record<string, string | null | boolean> & { occurred_at: string }> = []
  if (category !== 'subscribe' && category !== 'blocked') {
    for (const r of audit) {
      // audit = 只看审计一路（IP 画像的「最近操作」），不按分类筛
      if (category && category !== 'audit' && categoryOf(r.action) !== category) continue
      if (ip && r.source_ip !== ip) continue
      if (!auditUserHit(r)) continue
      if (outcome && !(outcome === 'error' ? r.outcome !== 'success' : r.outcome === outcome)) continue
      items.push(accessAuditItem(r))
    }
  }
  if ((category === '' || category === 'subscribe') && ['', 'success', 'error'].includes(outcome)) {
    for (const f of fetches) {
      if (ip && f.ip !== ip) continue
      if (!fetchUserHit(f.user?.id)) continue
      if (outcome === 'success' && f.result !== 'ok') continue
      if (outcome === 'error' && f.result === 'ok') continue
      const g = geoOf(f.ip)
      items.push({ request_id: f.request_id, ...compact({ category: 'subscribe', action: 'subscription.fetch', user_id: f.user?.id ?? '', user_email: f.user?.email ?? '', ip: f.ip, geo: g.geo, network_kind: g.kind, user_agent: f.ua, outcome: f.result }), ...(f.ops ? { ops: true } : {}), occurred_at: f.at })
    }
  }
  if ((category === '' || category === 'blocked') && ['', 'error'].includes(outcome)) {
    for (const h of guardHits()) {
      if (!HIT_VERDICTS.has(h.verdict)) continue
      if (ip && h.ip !== ip) continue
      // 按账号筛时只认得出带令牌的（Go 先取账号名下的令牌哈希）
      if (ids !== null && (h.user_id === null || !ids.has(h.user_id))) continue
      const g = geoOf(h.ip)
      items.push({
        request_id: h.request_id,
        ...compact({ category: 'blocked', action: `guard.${h.scope}`, user_id: h.user_id ?? '', user_email: emailOf(h.user_id) ?? '', ip: h.ip, geo: g.geo, network_kind: g.kind, user_agent: h.user_agent, outcome: h.verdict, reason: h.reason }),
        occurred_at: h.at,
      })
    }
  }
  items.sort((a, b) => b.occurred_at.localeCompare(a.occurred_at))
  return { status: 200, body: { items: exportAll ? items.slice(0, ACCESS_EXPORT_MAX) : items.slice(offset, offset + limit) } }
}

/** 境外注册观察（照 Go identity/service/ops_overseas.go）：共用出口阈值、转正门槛、名单上限同值 */
const SHARED_EGRESS = 20

const CONVERTED_BYTES = 2 ** 30

const OVERSEAS_DAYS: Record<string, number> = { '7d': 7, '30d': 30, '90d': 90 }

/** 当前订阅主流量行的已用量：挑法同 users.ts 的 current（生效优先、到期晚、创建晚）；没订阅为 null */
function trafficUsedOf(u: User): number | null {
  const cur = [...u.subs].sort(
    (a, b) =>
      Number(b.status === 'active') - Number(a.status === 'active') ||
      Date.parse(b.current_period_end ?? '') - Date.parse(a.current_period_end ?? '') ||
      b.created_at.localeCompare(a.created_at),
  )[0]
  return cur ? cur.traffic_used : null
}

export function overseasReport(ctx: MockContext): MockResult {
  const window = (ctx.query.get('window') ?? '').trim() || '30d'
  const days = OVERSEAS_DAYS[window]
  if (!days) return invalid({ window: '只支持 7d、30d 或 90d' })
  const since = new Date(mockNow() - days * DAY).toISOString()
  const regs = audit.filter((r) => r.action === 'user.registered' && r.actor_kind === 'user' && r.actor_id !== null)
  const sameIp = new Map<string, Set<string>>()
  for (const r of regs) {
    if (!r.ip_hash) continue
    const s = sameIp.get(r.ip_hash) ?? new Set<string>()
    s.add(r.actor_id!)
    sameIp.set(r.ip_hash, s)
  }
  const inWindow = regs.filter((r) => r.occurred_at > since).sort((a, b) => b.occurred_at.localeCompare(a.occurred_at))
  const seen = new Set<string>()
  let shared = 0
  let unknown = 0
  const items: Json[] = []
  const countries = new Map<string, { country: string; accounts: number; converted: number }>()
  let converted = 0
  for (const r of inWindow) {
    if (seen.has(r.actor_id!)) continue
    seen.add(r.actor_id!)
    const ip = r.source_ip ?? ''
    const { geo, kind } = geoOf(ip)
    if (!ip || !geo) {
      unknown++
      continue
    }
    if (!overseasGeo(geo)) continue
    const same = r.ip_hash ? (sameIp.get(r.ip_hash)?.size ?? 0) : 0
    if (same >= SHARED_EGRESS) {
      shared++
      continue
    }
    const u = userStore.find((x) => x.id === r.actor_id)
    const used = u ? trafficUsedOf(u) : null
    const conv = used !== null && used >= CONVERTED_BYTES
    if (conv) converted++
    const country = geo.split(' ')[0]!
    const c = countries.get(country) ?? { country, accounts: 0, converted: 0 }
    c.accounts++
    if (conv) c.converted++
    countries.set(country, c)
    items.push({
      user_id: r.actor_id!,
      email: u?.email ?? r.actor_email ?? '',
      status: u?.status ?? 'active',
      registered_at: r.occurred_at.replace(/\.\d+Z$/, 'Z'),
      ip,
      geo,
      network_kind: kind,
      same_ip: same,
      traffic_used: used,
      converted: conv,
    })
  }
  const countryList = [...countries.values()].sort((a, b) => b.accounts - a.accounts || a.country.localeCompare(b.country))
  return {
    status: 200,
    body: {
      window,
      since: since.replace(/\.\d+Z$/, 'Z'),
      registered: inWindow.length,
      capped: false,
      overseas: items.length,
      shared_skipped: shared,
      unknown,
      converted,
      countries: countryList,
      items: items.slice(0, 500),
      items_capped: items.length > 500,
    },
  }
}

/** 设备特征种子（Go 的 user_device_probes；用户端假后端不存上报，这里只造演示数据）：
 * 第 7、19 位同一台 iPhone 同一个手机出口，第 19、33 位同一台 Windows 同一个宽带——三人连成一伙；
 * 第 40 位与第 7 位同款 iPhone 但不同 IP，不连。 */
const DEVICE_PROBES: ReadonlyArray<{ i: number; device: string; ip: string; ago: number }> = [
  { i: 7, device: 'iPhone|844x390@3|6|Asia/Shanghai', ip: '198.51.100.247', ago: 2 },
  { i: 19, device: 'iPhone|844x390@3|6|Asia/Shanghai', ip: '198.51.100.247', ago: 1 },
  { i: 19, device: 'Win32|1920x1080|8|Asia/Shanghai', ip: '192.0.2.40', ago: 3 },
  { i: 33, device: 'Win32|1920x1080|8|Asia/Shanghai', ip: '192.0.2.40', ago: 5 },
  { i: 40, device: 'iPhone|844x390@3|6|Asia/Shanghai', ip: '198.51.100.240', ago: 1 },
]

/** 关联团伙（照 Go identity/service/rings.go）：同注册 IP、同设备同 IP 连线，并查集合并，共用出口不连 */
export function ringsReport(): MockResult {
  const since = new Date(mockNow() - 90 * DAY).toISOString()
  type Group = { kind: 'signup_ip' | 'device_ip'; ip: string; device: string; users: string[]; last: string }
  const groups = new Map<string, Group>()
  const sharedIps = new Set<string>()
  const regCount = new Map<string, Set<string>>()
  const regs = audit.filter((r) => r.action === 'user.registered' && r.actor_kind === 'user' && r.actor_id !== null)
  for (const r of regs) {
    if (!r.ip_hash) continue
    const s = regCount.get(r.ip_hash) ?? new Set<string>()
    s.add(r.actor_id!)
    regCount.set(r.ip_hash, s)
  }
  for (const r of regs) {
    if (r.occurred_at <= since || !r.source_ip) continue
    if ((regCount.get(r.ip_hash ?? '')?.size ?? 0) >= SHARED_EGRESS) {
      sharedIps.add('s:' + r.source_ip)
      continue
    }
    const key = 's:' + r.source_ip
    const g = groups.get(key) ?? { kind: 'signup_ip' as const, ip: r.source_ip, device: '', users: [], last: '' }
    if (!g.users.includes(r.actor_id!)) g.users.push(r.actor_id!)
    if (r.occurred_at > g.last) g.last = r.occurred_at
    groups.set(key, g)
  }
  for (const p of DEVICE_PROBES) {
    const u = userStore[p.i]
    if (!u) continue
    const key = 'd:' + p.device + '|' + p.ip
    const g = groups.get(key) ?? { kind: 'device_ip' as const, ip: p.ip, device: p.device, users: [], last: '' }
    if (!g.users.includes(u.id)) g.users.push(u.id)
    const at = new Date(mockNow() - p.ago * DAY).toISOString()
    if (at > g.last) g.last = at
    groups.set(key, g)
  }
  const edges = [...groups.values()].filter((g) => g.users.length >= 2)
  const parent = new Map<string, string>()
  const find = (x: string): string => {
    const p = parent.get(x)!
    if (p === x) return x
    const r = find(p)
    parent.set(x, r)
    return r
  }
  const order: string[] = []
  for (const g of edges) {
    for (const u of g.users) {
      if (!parent.has(u)) {
        parent.set(u, u)
        order.push(u)
      }
    }
    for (const u of g.users.slice(1)) {
      const a = find(g.users[0]!)
      const b = find(u)
      if (a !== b) parent.set(b, a)
    }
  }
  const rings = new Map<string, { members: string[]; links: Group[]; last: string }>()
  for (const u of order) {
    const r = find(u)
    const ring = rings.get(r) ?? { members: [], links: [], last: '' }
    ring.members.push(u)
    rings.set(r, ring)
  }
  for (const g of edges) {
    const ring = rings.get(find(g.users[0]!))!
    ring.links.push(g)
    if (g.last > ring.last) ring.last = g.last
  }
  const regAt = new Map<string, string>()
  for (const r of regs) if (!regAt.has(r.actor_id!) || r.occurred_at < regAt.get(r.actor_id!)!) regAt.set(r.actor_id!, r.occurred_at)
  const list = [...rings.values()].sort((a, b) => b.members.length - a.members.length || b.last.localeCompare(a.last))
  const iso = (s: string) => s.replace(/\.\d+Z$/, 'Z')
  return {
    status: 200,
    body: {
      since: iso(since),
      total: list.length,
      accounts: list.reduce((n, r) => n + r.members.length, 0),
      shared_skipped: sharedIps.size,
      capped: false,
      rings: list.slice(0, 100).map((r) => ({
        size: r.members.length,
        last_seen: iso(r.last),
        members: r.members.slice(0, 40).map((id) => {
          const u = userStore.find((x) => x.id === id)
          return { user_id: id, email: u?.email ?? '', status: u?.status ?? 'active', registered_at: iso(regAt.get(id) ?? u?.created_at ?? since) }
        }),
        links: [...r.links].sort((a, b) => b.users.length - a.users.length).map((g) => ({ kind: g.kind, ip: g.ip, device: g.device, accounts: g.users.length })),
      })),
    },
  }
}

/** 与 Go 的 service.AccessExportMax 同值 */
const ACCESS_EXPORT_MAX = 5000

const ACCESS_EXPORT_HEAD = '时间（UTC）,分类,动作,结果,来源 IP,归属地,网络类型,账号,账号 ID,被试账号,客户端'

/** 访问日志导出（Go identity/handler/access_export.go 同列同序），写一条 security.access_exported */
export function accessExport(ctx: MockContext): void {
  const r = accessList(ctx, true)
  if (r.status !== 200) return reply(ctx, r)
  const items = (r.body as { items: Array<AccessItem & { occurred_at: string }> }).items
  const s = (v: AccessItem[string] | undefined) => (typeof v === 'string' ? v : '')
  const lines = [
    ACCESS_EXPORT_HEAD,
    ...items.map((it) =>
      [it.occurred_at.replace('T', ' ').replace(/(\.\d+)?Z$/, ''), s(it.category), s(it.action), s(it.outcome), s(it.ip), csvSafe(s(it.geo)), s(it.network_kind), csvSafe(s(it.user_email)), s(it.user_id), csvSafe(s(it.target_user_email)), csvSafe(s(it.user_agent))].map(csvCell).join(','),
    ),
  ]
  record({ actor_kind: 'admin', actor_id: ctx.user.userId, actor_email: ctx.user.email, action: 'security.access_exported', resource_type: 'access_log', resource_id: null, resource_label: null, api_domain: 'admin', outcome: 'success', reason: null, auth_context: 'session', source_ip: ADMIN_IP, user_agent: BROWSER })
  ctx.sendRaw(200, { contentType: 'text/csv; charset=utf-8', text: `\ufeff${lines.join('\n')}\n`, headers: { 'Content-Disposition': 'attachment; filename="access-log.csv"' } })
}
