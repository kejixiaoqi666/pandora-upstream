// 后台假后端：共享 IP 聚类与用户画像（从 security.ts 拆出）

import { createHash } from 'node:crypto'
import type { MockContext, MockResult } from '../types.ts'
import { userDefense } from './defense-user.ts'
import { uaFamily } from '../../../src/admin/screens/security/ua-family.ts'
import { setProfileSource, type User } from './users.ts'
import { mockNow, mockDate } from '../clock.ts'
import { fetches } from './security-access.ts'
import { BROWSER, audit, record } from './security-audit.ts'
import { ADMIN_IP, DAY, NOT_FOUND, UUID, activePlan, decode, findUser, geoOf, invalid, iso, overseasGeo, runes } from './security-shared.ts'

// ---------------------------------------------------------------------------
// 共享 IP 聚类（audit_ip_clusters 视图 + ip_cluster_reviews）
// ---------------------------------------------------------------------------
interface Review {
  decision: 'normal' | 'disabled'
  decided_at: string
  expires_at: string | null
}

interface MockCluster {
  key: string
  hash: string
  ip: string
  members: string[]
  events: number
  first: string
  last: string
  review: Review | null
}

export const NORMAL_TTL = 30 * DAY

const CLUSTER_WINDOW = 90 * DAY

const hashKey = (seed: string) => createHash('sha256').update(seed).digest('hex')

/** ip_cluster_reviews：按 ip_hash 存复核结论；种子与原来的三条一致 */
export const reviews = new Map<string, Review>([
  ['198.51.100.51', { decision: 'normal', decided_at: iso(32 * DAY), expires_at: iso(2 * DAY) }],
  ['198.51.100.61', { decision: 'normal', decided_at: iso(10 * DAY), expires_at: iso(-20 * DAY) }],
  ['198.51.100.31', { decision: 'disabled', decided_at: iso(3 * DAY), expires_at: null }],
])

/** 照 Go audit/repo Clusters：近 90 天多账号同源 IP */
export function computeClusters(): MockCluster[] {
  const since = mockNow() - CLUSTER_WINDOW
  const byHash = new Map<string, { members: Set<string>; events: number; first: string; last: string }>()
  for (const r of audit) {
    if (!r.ip_hash || r.actor_kind !== 'user' || !r.actor_id) continue
    if (Date.parse(r.occurred_at) <= since) continue
    let g = byHash.get(r.ip_hash)
    if (!g) {
      g = { members: new Set(), events: 0, first: r.occurred_at, last: r.occurred_at }
      byHash.set(r.ip_hash, g)
    }
    g.members.add(r.actor_id)
    g.events++
    if (r.occurred_at < g.first) g.first = r.occurred_at
    if (r.occurred_at > g.last) g.last = r.occurred_at
  }
  const out: MockCluster[] = []
  for (const [hash, g] of byHash) {
    if (g.members.size <= 1) continue
    const members = [...g.members].sort()
    let ip = ''
    let ipAt = ''
    for (const r of audit) {
      if (r.ip_hash !== hash || !r.source_ip) continue
      if (!ipAt || r.occurred_at > ipAt) {
        ipAt = r.occurred_at
        ip = r.source_ip
      }
    }
    out.push({
      key: hashKey(hash),
      hash,
      ip,
      members,
      events: g.events,
      first: g.first,
      last: g.last,
      review: reviews.get(hash) ?? null,
    })
  }
  out.sort((a, b) => b.members.length - a.members.length || b.last.localeCompare(a.last) || a.hash.localeCompare(b.hash))
  return out
}

/** clusterRisk：机房出口或账号 ≥ 5 为高，≥ 3 为中 */
const riskOf = (accounts: number, kind: string) => (accounts >= 5 || kind === 'datacenter' ? 'high' : accounts >= 3 ? 'mid' : 'low')

export function clusterJson(c: MockCluster) {
  const users = c.members
    .map(findUser)
    .filter((u): u is User => !!u)
    .map((u) => ({ id: u.id, email: u.email, status: u.status, active_plan: activePlan(u) }))
    .sort((a, b) => a.email.localeCompare(b.email))
  const g = geoOf(c.ip)
  return { ip: c.ip, geo: g.geo, network_kind: g.kind, risk: riskOf(c.members.length, g.kind), registered: c.members.length >= 3 ? c.members.length : 0, shared_egress: false, key: c.key, accounts: c.members.length, events: c.events, first: c.first, last: c.last, emails: users.map((u) => u.email), users, review: c.review }
}

/** ParseClusterKey：不是非空 hex 即 404；视图里没有也是 404 */
export const clusterBy = (key: string) => {
  const k = key.trim().toLowerCase()
  if (!/^([0-9a-f]{2})+$/i.test(k)) return undefined
  return computeClusters().find((c) => c.key === k)
}

export async function disableAccounts(ctx: MockContext): Promise<MockResult> {
  const d = await decode(ctx, { user_ids: 'strings', reason: 'string' })
  if (!d.ok) return d.result
  if (!/^([0-9a-f]{2})+$/i.test(ctx.params.key!)) return NOT_FOUND
  const reason = String(d.body.reason ?? '').trim()
  const raw = Array.isArray(d.body.user_ids) ? (d.body.user_ids as string[]) : []
  const fields: Record<string, string> = {}
  if (runes(reason) < 5 || runes(reason) > 500) fields.reason = '原因必须为 5 到 500 字'
  if (raw.some((id) => !UUID.test(id.trim()))) fields.user_ids = '包含无效的账号 ID'
  const ids = [...new Set(raw.map((id) => id.trim().toLowerCase()))].sort()
  if (!fields.user_ids && (ids.length === 0 || ids.length > 200)) fields.user_ids = '请选择 1 到 200 个账号'
  if (Object.keys(fields).length > 0) return invalid(fields)
  const c = clusterBy(ctx.params.key!)
  if (!c) return NOT_FOUND

  const skipped: Array<{ user_id: string; reason: string }> = []
  const done: User[] = []
  for (const id of ids) {
    const u = findUser(id)
    if (id === ctx.user.userId) skipped.push({ user_id: id, reason: 'self' })
    else if (!c.members.includes(id) || !u) skipped.push({ user_id: id, reason: 'not_member' })
    else if (u.is_admin) skipped.push({ user_id: id, reason: 'administrator' })
    else if (u.status === 'suspended' || u.status === 'banned') skipped.push({ user_id: id, reason: 'already_disabled' })
    else done.push(u)
  }
  const actor = { actor_kind: 'admin', actor_id: ctx.user.userId, actor_email: ctx.user.email, api_domain: 'admin', auth_context: 'session' as const, source_ip: ADMIN_IP, user_agent: BROWSER }
  for (const u of done) {
    u.status = 'suspended'
    record({ ...actor, action: 'user.status_change', resource_type: 'user', resource_id: u.id, resource_label: null, outcome: 'success', reason })
  }
  if (done.length > 0) reviews.set(c.hash, { decision: 'disabled', decided_at: mockDate().toISOString(), expires_at: null })
  record({ ...actor, action: 'risk.ip_cluster.disable', resource_type: done.length ? 'ip_cluster_review' : null, resource_id: null, resource_label: null, outcome: done.length === 0 ? 'failure' : skipped.length ? 'partial' : 'success', reason })
  return { status: 200, body: { disabled: done.length, skipped } }
}

// ---------------------------------------------------------------------------
// 用户画像（GET /v1/users/:id/profile，照 identity/service UserProfile）
// ---------------------------------------------------------------------------
const riskRank = (r: string) => (r === 'high' ? 3 : r === 'mid' ? 2 : r === 'low' ? 1 : 0)

const higherRisk = (a: string, b: string) => (riskRank(a) >= riskRank(b) ? a : b)

/** 近窗内同一 ip_hash 上出现过的不重复用户 id */
function coAccountIds(ipHash: string, sinceMs: number): Set<string> {
  const ids = new Set<string>()
  for (const r of audit) {
    if (r.ip_hash !== ipHash || r.actor_kind !== 'user' || !r.actor_id) continue
    if (Date.parse(r.occurred_at) <= sinceMs) continue
    ids.add(r.actor_id)
  }
  return ids
}

function profileOf(u: User) {
  const sinceMs = mockNow() - CLUSTER_WINDOW
  const mine = audit.filter((r) => r.actor_id === u.id)

  const events = mine.slice(0, 80).map((r) => ({
    action: r.action,
    outcome: r.outcome,
    ip: r.source_ip ?? '',
    ua: r.user_agent ?? '',
    domain: r.api_domain ?? '',
    at: r.occurred_at,
  }))

  let registered_ip = ''
  let regAt = ''
  for (const r of mine) {
    if (r.action !== 'user.registered' || !r.source_ip) continue
    if (!regAt || r.occurred_at < regAt) {
      regAt = r.occurred_at
      registered_ip = r.source_ip
    }
  }

  type IpAgg = { ip_hash: string; count: number; first: string; last: string; ip: string; latestIpAt: string; accountIds: Set<string> }
  const ipMap = new Map<string, IpAgg>()
  for (const r of mine) {
    if (!r.ip_hash) continue
    let g = ipMap.get(r.ip_hash)
    if (!g) {
      g = { ip_hash: r.ip_hash, count: 0, first: r.occurred_at, last: r.occurred_at, ip: '', latestIpAt: '', accountIds: new Set() }
      ipMap.set(r.ip_hash, g)
    }
    g.count++
    if (r.occurred_at < g.first) g.first = r.occurred_at
    if (r.occurred_at > g.last) g.last = r.occurred_at
    if (r.source_ip && (!g.latestIpAt || r.occurred_at > g.latestIpAt)) {
      g.latestIpAt = r.occurred_at
      g.ip = r.source_ip
    }
  }
  for (const g of ipMap.values()) {
    const ids = coAccountIds(g.ip_hash, sinceMs)
    g.accountIds = ids
  }

  const ipRows = [...ipMap.values()].sort(
    (a, b) => b.count - a.count || b.last.localeCompare(a.last) || a.ip_hash.localeCompare(b.ip_hash),
  )
  let risk = ''
  const relatedSet = new Set<string>()
  const ips = ipRows.slice(0, 20).map((g) => {
    const accounts = g.accountIds.size > 1 ? g.accountIds.size : 1
    const { geo, kind } = geoOf(g.ip)
    const ipRisk = accounts > 1 ? riskOf(accounts, kind) : ''
    risk = higherRisk(risk, ipRisk)
    if (accounts > 1) {
      for (const id of g.accountIds) if (id !== u.id) relatedSet.add(id)
    }
    return {
      ip: g.ip,
      count: g.count,
      first: g.first,
      last: g.last,
      accounts,
      geo,
      network_kind: kind,
      risk: ipRisk,
    }
  })

  const related = [...relatedSet]
    .sort()
    .slice(0, 50)
    .map((id) => findUser(id))
    .filter((x): x is User => !!x)
    .map((x) => ({ id: x.id, email: x.email }))
    .sort((a, b) => a.email.localeCompare(b.email))

  const myFetches = fetches.filter((f) => f.user?.id === u.id)
  const fetchesOut = myFetches.slice(0, 50).map((f) => ({
    ip: f.ip,
    request_id: f.request_id,
    ua: f.ua,
    family: uaFamily(f.ua),
    result: f.result,
    format: f.format,
    at: f.at,
    ...(f.ops ? { ops: true } : {}),
  }))

  const weekAgo = mockNow() - 7 * DAY
  const fetch_sources_7d = new Set(myFetches.filter((f) => !f.ops && Date.parse(f.at) > weekAgo).map((f) => f.ip)).size

  // 节点防御：真实后端按「用户出现过的 IP」去 node 侧查（不按用户查，只回 IP 上的事实）。
  // 形状与 node/service/defense_user_view.go 一致；这里复用画像 IP 表里最近的若干个来源
  const defense = userDefense(
    ips.slice(0, 12).map((r) => r.ip),
    geoOf,
  )

  return {
    events,
    ips,
    related,
    fetches: fetchesOut,
    fetch_sources_7d,
    registered_ip,
    registered_geo: geoOf(registered_ip).geo,
    registered_overseas: overseasGeo(geoOf(registered_ip).geo),
    risk,
    defense,
  }
}

setProfileSource(profileOf)
