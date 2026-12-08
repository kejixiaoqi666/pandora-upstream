import { Buffer } from 'node:buffer'
import type { MockContext, MockRoute } from '../types.ts'
import { mockNow } from '../clock.ts'
import { buildAccounts, buildSubscribers } from './security-trace-accounts.ts'
import {
  IP_ACCOUNTS,
  RANK_LIMIT,
  REVEAL_TTL_MS,
  TRACE_ACC_SORTS,
  TRACE_SUB_SORTS,
  inWindow,
  invalid,
  normIP,
  parseWindow,
  regionOf,
  reply,
  traceMaskIp,
} from './security-trace-shared.ts'

// 溯源总览（identity/service/trace.go）的假后端：每次读时由 security.ts 传进来的审计行与订阅拉取日志现算，
// 口径照 trace.go / trace_merge.go 与 audit、subscription 两路的 trace_reads.go；与 Go 的不同处写在 .agents/rules/frontend-mock-security.md。

export interface TraceAuditEvent {
  occurred_at: string
  actor_kind: string
  actor_id: string | null
  action: string
  outcome: string
  source_ip: string | null
  ip_hash: string | null
  user_agent: string | null
}

export interface TraceFetchEvent {
  at: string
  user: { id: string } | null
  ip: string
  ua: string
  result: string
  /** 运维拉取（照 Go 的 subscription_fetch_log.ops）：溯源不算它 */
  ops?: boolean
}

export interface TraceUserInfo {
  id: string
  email: string
  status: string
}

export interface TraceDeps {
  audit: readonly TraceAuditEvent[]
  fetches: readonly TraceFetchEvent[]
  geoOf: (ip: string) => { geo: string; kind: string }
  uaFamily: (ua: string) => string
  users: () => readonly TraceUserInfo[]
  onReveal: (ctx: MockContext) => void
}

interface ClientRow {
  key: string
  fetches: number
  failures: number
  ips: number
  accounts: number
}

/** 客户端排行（照 Go 的 GROUPING SETS：按家族、按结果各汇总，来源与账号在行内去重；次数降序、同次数按 key） */
function buildClients(deps: TraceDeps, sinceMs: number): { families: ClientRow[]; results: ClientRow[]; kinds: ClientRow[] } {
  const group = (keyOf: (f: TraceFetchEvent) => string): ClientRow[] => {
    const m = new Map<string, { n: number; failed: number; ips: Set<string>; users: Set<string> }>()
    for (const f of deps.fetches) {
      if (f.ops || !inWindow(f.at, sinceMs)) continue
      const k = keyOf(f)
      let g = m.get(k)
      if (!g) {
        g = { n: 0, failed: 0, ips: new Set(), users: new Set() }
        m.set(k, g)
      }
      g.n++
      if (f.result !== 'ok') g.failed++
      g.ips.add(f.ip)
      if (f.user) g.users.add(f.user.id)
    }
    return [...m]
      .map(([key, g]) => ({ key, fetches: g.n, failures: g.failed, ips: g.ips.size, accounts: g.users.size }))
      .sort((a, b) => b.fetches - a.fetches || a.key.localeCompare(b.key))
  }
  // 假后端没有分销订阅，拉取一律算零售（Go 按 subscriptions.reseller 分）
  return { families: group((f) => deps.uaFamily(f.ua)), results: group((f) => f.result), kinds: group(() => 'retail') }
}

/** 操作类型（照 audit/repo/trace_actions.go 的 CASE）；支付在假后端没有订单号，挂不上下单 IP，只算「无真实来源」 */
const ACTION_GROUP: Record<string, string> = {
  'user.login': 'login',
  'user.login_failed': 'login_failed',
  'user.registered': 'registered',
  'subscription.link_copied': 'link',
  'subscription.link_rotated': 'link',
  'user.password_changed': 'password',
  'user.password_reset': 'password',
  'user.password_reset_requested': 'password',
  'order.created': 'order',
  'balance.topup_created': 'order',
  'subscription.plan_change_created': 'order',
  'subscription.renewal_created': 'order',
}

/** 「操作」排行（照 Go TraceActions）：各类型合计，加操作最多的前 N 个来源 IP */
function buildActions(deps: TraceDeps, w: { window: string; since: string; sinceMs: number }, adminId: string) {
  const rows = auditTraceRows(deps, w.sinceMs).filter((r) => r.source_ip && ACTION_GROUP[r.action] && (r.action !== 'user.login' || r.outcome === 'success'))
  const groups = new Map<string, { events: number; ips: Set<string>; accounts: Set<string> }>()
  const perIP = new Map<string, { counts: Record<string, number>; accounts: Map<string, Set<string>>; last: string }>()
  for (const r of rows) {
    const grp = ACTION_GROUP[r.action] as string
    const ip = normIP(r.source_ip ?? '')
    const g = groups.get(grp) ?? { events: 0, ips: new Set<string>(), accounts: new Set<string>() }
    g.events++
    g.ips.add(ip)
    if (r.actor_kind === 'user' && r.actor_id) g.accounts.add(r.actor_id)
    groups.set(grp, g)
    const p = perIP.get(ip) ?? { counts: {}, accounts: new Map<string, Set<string>>(), last: r.occurred_at }
    p.counts[grp] = (p.counts[grp] ?? 0) + 1
    const acc = p.accounts.get(grp) ?? new Set<string>()
    if (r.actor_kind === 'user' && r.actor_id) acc.add(r.actor_id)
    p.accounts.set(grp, acc)
    if (r.occurred_at > p.last) p.last = r.occurred_at
    perIP.set(ip, p)
  }
  const ips = [...perIP]
    .map(([ip, p]) => {
      const geo = deps.geoOf(ip)
      return {
        token: traceTokenFor(ip, adminId),
        ip_masked: traceMaskIp(ip),
        geo: geo.geo,
        network_kind: geo.kind,
        counts: p.counts,
        total: Object.values(p.counts).reduce((s, n) => s + n, 0),
        accounts: Math.max(0, ...[...p.accounts.values()].map((s) => s.size)),
        last: p.last,
      }
    })
    .sort((a, b) => b.total - a.total || a.ip_masked.localeCompare(b.ip_masked))
    .slice(0, 200)
  const unmatched = deps.audit.filter((r) => r.action === 'payment.succeeded' && inWindow(r.occurred_at, w.sinceMs)).length
  return {
    window: w.window,
    since: w.since,
    groups: [...groups]
      .map(([group, g]) => ({ group, events: g.events, ips: g.ips.size, accounts: g.accounts.size }))
      .sort((a, b) => b.events - a.events || a.group.localeCompare(b.group)),
    ips,
    unmatched_payments: unmatched,
  }
}

function auditTraceRows(deps: TraceDeps, sinceMs: number): TraceAuditEvent[] {
  return deps.audit.filter(
    (r) =>
      r.ip_hash !== null &&
      (r.actor_kind === 'user' || r.actor_kind === 'anonymous') &&
      inWindow(r.occurred_at, sinceMs),
  )
}

interface AuditIPBucket {
  events: number
  ua: Set<string>
  accountIds: string[]
  accounts: number
  last: string
  ip: string
}

/** 审计一路按 ip_hash 聚合（照 audit trace_reads） */
function auditByIPHash(rows: TraceAuditEvent[]): Map<string, AuditIPBucket> {
  const map = new Map<string, AuditIPBucket>()
  for (const r of rows) {
    const hash = r.ip_hash!
    let g = map.get(hash)
    if (!g) {
      g = { events: 0, ua: new Set(), accountIds: [], accounts: 0, last: r.occurred_at, ip: '' }
      map.set(hash, g)
    }
    g.events++
    if (r.user_agent?.trim()) g.ua.add(r.user_agent)
    if (r.occurred_at > g.last) g.last = r.occurred_at
    if (r.source_ip?.trim() && !g.ip) g.ip = r.source_ip.trim()
  }
  for (const [hash, g] of map) {
    const ids = new Set<string>()
    for (const r of rows) {
      if (r.ip_hash !== hash || r.actor_kind !== 'user' || !r.actor_id) continue
      ids.add(r.actor_id)
    }
    const sorted = [...ids].sort()
    g.accounts = sorted.length
    g.accountIds = sorted.slice(0, IP_ACCOUNTS)
    if (!g.ip) {
      for (const r of rows) {
        if (r.ip_hash === hash && r.source_ip?.trim()) {
          g.ip = r.source_ip.trim()
          break
        }
      }
    }
    map.set(hash, g)
  }
  return map
}

interface FetchIPBucket {
  fetches: number
  ua: Set<string>
  accountIds: string[]
  accounts: number
  last: string
}

/** 拉取一路按 IP 聚合 */
function fetchByIP(deps: TraceDeps, sinceMs: number): Map<string, FetchIPBucket> {
  const map = new Map<string, FetchIPBucket>()
  for (const f of deps.fetches) {
    if (f.ops || !inWindow(f.at, sinceMs)) continue
    const ip = normIP(f.ip)
    if (!ip) continue
    let g = map.get(ip)
    if (!g) {
      g = { fetches: 0, ua: new Set(), accountIds: [], accounts: 0, last: f.at }
      map.set(ip, g)
    }
    g.fetches++
    if (f.ua.trim()) g.ua.add(f.ua)
    if (f.at > g.last) g.last = f.at
  }
  for (const [ip, g] of map) {
    const ids = new Set<string>()
    for (const f of deps.fetches) {
      if (f.ops || !inWindow(f.at, sinceMs) || normIP(f.ip) !== ip || !f.user?.id) continue
      ids.add(f.user.id)
    }
    const sorted = [...ids].sort()
    g.accounts = sorted.length
    g.accountIds = sorted.slice(0, IP_ACCOUNTS)
    map.set(ip, g)
  }
  return map
}

interface MergedIP {
  ip: string
  events: number
  fetches: number
  auditAccounts: number
  fetchAccounts: number
  auditUA: number
  fetchUA: number
  ids: Set<string>
  last: string
}

/** 按明文 IP 合并两路（照 mergeTraceIPs） */
function mergeTraceIPs(auditBuckets: Map<string, AuditIPBucket>, fetchBuckets: Map<string, FetchIPBucket>): Map<string, MergedIP> {
  const merged = new Map<string, MergedIP>()
  const seenAudit = new Set<string>()
  for (const g of auditBuckets.values()) {
    const key = normIP(g.ip)
    if (!key || seenAudit.has(key)) continue
    seenAudit.add(key)
    let m = merged.get(key)
    if (!m) {
      m = { ip: key, events: 0, fetches: 0, auditAccounts: 0, fetchAccounts: 0, auditUA: 0, fetchUA: 0, ids: new Set(), last: g.last }
      merged.set(key, m)
    }
    m.events = g.events
    m.auditAccounts = g.accounts
    m.auditUA = g.ua.size
    for (const id of g.accountIds) m.ids.add(id)
    if (g.last > m.last) m.last = g.last
  }
  const seenFetch = new Set<string>()
  for (const [ip, g] of fetchBuckets) {
    const key = normIP(ip)
    if (!key || seenFetch.has(key)) continue
    seenFetch.add(key)
    let m = merged.get(key)
    if (!m) {
      m = { ip: key, events: 0, fetches: 0, auditAccounts: 0, fetchAccounts: 0, auditUA: 0, fetchUA: 0, ids: new Set(), last: g.last }
      merged.set(key, m)
    }
    m.fetches = g.fetches
    m.fetchAccounts = g.accounts
    m.fetchUA = g.ua.size
    for (const id of g.accountIds) m.ids.add(id)
    if (g.last > m.last) m.last = g.last
  }
  return merged
}

/** traceAccountsOf */
function traceAccountsOf(g: MergedIP): { accounts: number; capped: boolean } {
  const union = g.ids.size
  const capped = g.auditAccounts > IP_ACCOUNTS || g.fetchAccounts > IP_ACCOUNTS
  if (capped) return { accounts: Math.max(union, g.auditAccounts, g.fetchAccounts), capped: true }
  return { accounts: union, capped: false }
}

function traceTokenFor(ip: string, adminId: string): string {
  if (!normIP(ip)) return ''
  const sec = Math.floor(mockNow() / 1000)
  return `mock-${Buffer.from(`${sec}|${adminId}|${ip}`, 'utf8').toString('base64url')}`
}

export function openTraceToken(token: string, adminId: string): string | null {
  const t = token.trim()
  if (!t.startsWith('mock-')) return null
  try {
    const raw = Buffer.from(t.slice(5), 'base64url').toString('utf8')
    const parts = raw.split('|')
    if (parts.length !== 3) return null
    const [secStr, issuer, ip = ''] = parts
    if (issuer !== adminId) return null
    if (!normIP(ip)) return null
    const sec = Number(secStr)
    if (!Number.isFinite(sec)) return null
    const issued = sec * 1000
    const now = mockNow()
    if (issued > now + 60_000) return null
    if (now - issued > REVEAL_TTL_MS) return null
    return ip
  } catch {
    return null
  }
}

function fetchWindowTotals(deps: TraceDeps, sinceMs: number) {
  let fetches = 0
  let failures = 0
  for (const f of deps.fetches) {
    if (f.ops || !inWindow(f.at, sinceMs)) continue
    fetches++
    if (f.result !== 'ok') failures++
  }
  return { fetches, failures }
}

function auditWindowTotals(rows: TraceAuditEvent[]) {
  let logins = 0
  let loginFailures = 0
  for (const r of rows) {
    if (r.action === 'user.login' && r.outcome === 'success') logins++
    if (r.action === 'user.login_failed') loginFailures++
  }
  return { logins, loginFailures }
}

/** traceOverview */
function traceOverview(
  merged: Map<string, MergedIP>,
  auditTotals: ReturnType<typeof auditWindowTotals>,
  fetchTotals: ReturnType<typeof fetchWindowTotals>,
  geoOf: TraceDeps['geoOf'],
) {
  const regionHits = new Map<string, { ips: number; hits: number }>()
  let datacenter_ips = 0
  for (const g of merged.values()) {
    const hits = g.events + g.fetches
    const { geo, kind } = geoOf(g.ip)
    if (kind === 'datacenter') datacenter_ips++
    const region = regionOf(geo)
    const cur = regionHits.get(region) ?? { ips: 0, hits: 0 }
    cur.ips++
    cur.hits += hits
    regionHits.set(region, cur)
  }
  const top_regions = [...regionHits.entries()]
    .map(([region, v]) => ({ region, ips: v.ips, hits: v.hits }))
    .sort((a, b) => b.hits - a.hits || b.ips - a.ips || a.region.localeCompare(b.region))
    .slice(0, 5)
  const n = merged.size
  return {
    distinct_ips: n,
    distinct_ips_approx: false,
    fetches: fetchTotals.fetches,
    fetch_failures: fetchTotals.failures,
    logins: auditTotals.logins,
    login_failures: auditTotals.loginFailures,
    analyzed_ips: n,
    datacenter_ips,
    top_regions,
  }
}

function rankMergedIPs(merged: Map<string, MergedIP>): MergedIP[] {
  return [...merged.values()]
    .sort((a, b) => {
      const ha = a.events + a.fetches
      const hb = b.events + b.fetches
      if (ha !== hb) return hb - ha
      if (a.last !== b.last) return b.last.localeCompare(a.last)
      return a.ip.localeCompare(b.ip)
    })
    .slice(0, RANK_LIMIT)
}

function traceRowUsers(ids: Set<string>, users: () => readonly TraceUserInfo[]) {
  const out: TraceUserInfo[] = []
  for (const id of ids) {
    const u = users().find((x) => x.id === id)
    if (u) out.push({ id: u.id, email: u.email, status: u.status })
  }
  out.sort((a, b) => a.email.localeCompare(b.email))
  return out
}

function buildIPsResponse(deps: TraceDeps, w: { window: string; since: string; sinceMs: number }, adminId: string) {
  const auditRows = auditTraceRows(deps, w.sinceMs)
  const auditBuckets = auditByIPHash(auditRows)
  const fetchBuckets = fetchByIP(deps, w.sinceMs)
  const merged = mergeTraceIPs(auditBuckets, fetchBuckets)
  const overview = traceOverview(merged, auditWindowTotals(auditRows), fetchWindowTotals(deps, w.sinceMs), deps.geoOf)
  const top = rankMergedIPs(merged)
  const ips = top.map((g) => {
    const { geo, kind } = deps.geoOf(g.ip)
    const { accounts, capped } = traceAccountsOf(g)
    return {
      token: traceTokenFor(g.ip, adminId),
      ip_masked: traceMaskIp(g.ip),
      geo,
      network_kind: kind,
      hits: g.events + g.fetches,
      fetches: g.fetches,
      events: g.events,
      accounts,
      accounts_capped: capped,
      ua_kinds: g.auditUA + g.fetchUA,
      last_seen: g.last,
      users: traceRowUsers(g.ids, deps.users),
    }
  })
  return { window: w.window, since: w.since, overview, ips }
}

export function traceRoutes(deps: TraceDeps): Record<string, MockRoute> {
  return {
    'GET /v1/trace/ips': (ctx) => {
      const w = parseWindow(ctx.query)
      if ('status' in w) return reply(ctx, w)
      ctx.send(200, buildIPsResponse(deps, w, ctx.user.userId))
    },
    'GET /v1/trace/subscribers': (ctx) => {
      const w = parseWindow(ctx.query)
      if ('status' in w) return reply(ctx, w)
      const sort = (ctx.query.get('sort') ?? '').trim() || 'fetches'
      if (!TRACE_SUB_SORTS.has(sort)) return reply(ctx, invalid({ sort: '不支持的排序' }))
      ctx.send(200, buildSubscribers(deps, w, sort))
    },
    'GET /v1/trace/accounts': (ctx) => {
      const w = parseWindow(ctx.query)
      if ('status' in w) return reply(ctx, w)
      const sort = (ctx.query.get('sort') ?? '').trim() || 'linked_ips'
      if (!TRACE_ACC_SORTS.has(sort)) return reply(ctx, invalid({ sort: '不支持的排序' }))
      ctx.send(200, buildAccounts(deps, w, sort))
    },
    'GET /v1/trace/clients': (ctx) => {
      const w = parseWindow(ctx.query)
      if ('status' in w) return reply(ctx, w)
      if (w.window === '30d') return reply(ctx, invalid({ window: '客户端排行最多看 7 天' }))
      ctx.send(200, { window: w.window, since: w.since, ...buildClients(deps, w.sinceMs) })
    },
    'GET /v1/trace/actions': (ctx) => {
      const w = parseWindow(ctx.query)
      if ('status' in w) return reply(ctx, w)
      ctx.send(200, buildActions(deps, w, ctx.user.userId))
    },
    'GET /v1/trace/reveal': (ctx) => {
      const token = (ctx.query.get('token') ?? '').trim()
      const ip = openTraceToken(token, ctx.user.userId)
      if (!ip) return reply(ctx, invalid({ token: '已失效，请刷新列表后再试' }))
      deps.onReveal(ctx)
      const g = deps.geoOf(ip)
      ctx.send(200, { ip, geo: g.geo, network_kind: g.kind })
    },
  }
}
