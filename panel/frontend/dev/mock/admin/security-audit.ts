// 后台假后端：审计日志的存储、种子与查询（从 security.ts 拆出）

import { randomUUID } from 'node:crypto'
import type { MockContext, MockResult } from '../types.ts'
import { plans } from './plans-store.ts'
import { userStore } from './users.ts'
import { mockNow, mockDate } from '../clock.ts'
import {
  ADMIN_IP,
  ATTACK_UA,
  DAY,
  LEGACY_MS,
  MIN,
  MOBILE_UA,
  findUser,
  homeIp,
  invalid,
  iso,
  mobileIp,
  regIp,
  userAt,
} from './security-shared.ts'

// ---------------------------------------------------------------------------
// 审计日志（audit/handler auditEventResponse；按时间倒序存）
// ---------------------------------------------------------------------------
export interface AuditRow {
  id: string
  occurred_at: string
  actor_kind: string
  actor_id: string | null
  actor_email: string | null
  action: string
  resource_type: string | null
  resource_id: string | null
  resource_label: string | null
  api_domain: string | null
  outcome: string
  reason: string | null
  auth_context: 'session' | 'api_token' | null
  source_ip: string | null
  user_agent: string | null
  /** 同一来源 IP 的稳定键（Go 是 HMAC，这里直接用 IP 串）；存量行 source_ip 为 null 但 ip_hash 仍在；不出现在任何响应里 */
  ip_hash: string | null
  /** 请求关联键；旧审计行没有请求级关联。 */
  request_id?: string | null
  /** 审计的 data（reason 之外的键）；列表回 data 时并上 reason，与 Go 的 data->>'reason' 同源 */
  data?: Record<string, unknown>
}

export const audit: AuditRow[] = []

/** 写过审计的其它操作者（当前登录的管理员等）：id → 邮箱 */
const seenActors = new Map<string, string>()

export function emailOf(id: string | null): string | null {
  if (!id) return null
  return userStore.find((u) => u.id === id)?.email ?? STAFF.find((s) => s.id === id)?.email ?? seenActors.get(id) ?? null
}

/** IDsByEmailLike：邮箱包含 q（不分大小写）的账号 id */
export function idsByEmail(q: string): Set<string> {
  const needle = q.toLowerCase()
  const out = new Set<string>()
  for (const u of userStore) if (u.email.toLowerCase().includes(needle)) out.add(u.id)
  for (const s of STAFF) if (s.email.toLowerCase().includes(needle)) out.add(s.id)
  for (const [id, email] of seenActors) if (email.toLowerCase().includes(needle)) out.add(id)
  return out
}

/** 对象可读名：与 Go 登记的解析器一致——用户（邮箱）、工单（工单号）、套餐（套餐名）、套餐版本（套餐名 · v版本号），其余为 null */
export function labelOf(r: AuditRow): string | null {
  if (r.resource_type === 'user') return emailOf(r.resource_id)
  if (r.resource_type === 'ticket') return r.resource_label
  if (r.resource_type === 'plan') return plans.find((p) => p.id === r.resource_id)?.name ?? null
  if (r.resource_type === 'plan_version') {
    for (const p of plans) {
      const v = p.versions.find((x) => x.id === r.resource_id)
      if (v) return `${p.name} · v${v.version}`
    }
    return null
  }
  return null
}

type AuditSeedInput = Omit<AuditRow, 'id' | 'occurred_at' | 'ip_hash'> & { at?: string; ip_hash?: string | null }

export function record(row: AuditSeedInput): AuditRow {
  const { at, ip_hash, actor_id, actor_email, ...rest } = row
  const hash = ip_hash !== undefined ? ip_hash : rest.source_ip
  const r: AuditRow = {
    id: randomUUID(),
    occurred_at: at ?? mockDate().toISOString(),
    actor_id,
    actor_email,
    ip_hash: hash,
    ...rest,
  }
  if (actor_id && actor_email) seenActors.set(actor_id, actor_email)
  audit.unshift(r)
  audit.sort((a, b) => b.occurred_at.localeCompare(a.occurred_at))
  return r
}

const seedRows: AuditRow[] = []

function seed(row: AuditSeedInput): void {
  const { at, ip_hash, actor_id, actor_email, ...rest } = row
  const occurred_at = at ?? mockDate().toISOString()
  const hash = ip_hash !== undefined ? ip_hash : rest.source_ip
  const legacy = mockNow() - Date.parse(occurred_at) > LEGACY_MS
  const r: AuditRow = {
    id: randomUUID(),
    occurred_at,
    actor_id,
    actor_email,
    ip_hash: hash,
    ...rest,
    request_id: legacy || rest.actor_kind === 'system' ? null : randomUUID(),
    source_ip: legacy ? null : rest.source_ip,
    auth_context: legacy ? null : rest.auth_context,
  }
  if (actor_id && actor_email) seenActors.set(actor_id, actor_email)
  seedRows.push(r)
}

interface Staff {
  id: string
  email: string
  ip: string
}

const STAFF: readonly Staff[] = [
  { id: '5a1f0000-0000-4000-8000-000000000001', email: 'linzhou@example.test', ip: '10.8.0.12' },
  { id: '5a1f0000-0000-4000-8000-000000000002', email: 'zhou.min@example.test', ip: '10.8.0.31' },
  { id: '5a1f0000-0000-4000-8000-000000000003', email: 'tang.yiming@example.test', ip: '10.8.0.44' },
  { id: '5a1f0000-0000-4000-8000-000000000004', email: 'ops@example.test', ip: '10.8.0.20' },
  { id: '5a1f0000-0000-4000-8000-000000000005', email: 'support@example.test', ip: '10.8.0.52' },
]

const staffByEmail = (email: string | null) => STAFF.find((s) => s.email === email) ?? STAFF[3]!

export const BROWSER = 'Mozilla/5.0 (Macintosh; Intel Mac OS X 14_6) AppleWebKit/605.1.15 Safari/605.1.15'

export const ua = (i: number) => (i % 3 === 0 ? MOBILE_UA : BROWSER)

/** 别的模块（套餐等）的后台写操作经这里记审计：操作者是当前登录的管理员，来源 IP 与 UA 同本文件的后台写；
 *  审计只归本文件所有，调用方单向 import（本文件不 import 调用方，不成环） */
export function recordAdminAudit(
  ctx: MockContext,
  ev: { action: string; resource_type: string | null; resource_id: string | null; reason?: string | null; outcome?: string; auth_context?: 'session' },
): void {
  record({
    actor_kind: 'admin',
    actor_id: ctx.user.userId,
    actor_email: ctx.user.email,
    action: ev.action,
    resource_type: ev.resource_type,
    resource_id: ev.resource_id,
    resource_label: null,
    api_domain: 'admin',
    outcome: ev.outcome ?? 'success',
    reason: ev.reason ?? null,
    auth_context: ev.auth_context ?? 'session',
    source_ip: ADMIN_IP,
    user_agent: BROWSER,
  })
}

export const sessionId = () => randomUUID()

/** 工单号照迁移 00027 的 CHECK：TK + 8 位日期 + '-' + 8 位 [A-Z2-7] */
const B32 = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'

function ticketNo(k: number, at: number): string {
  let n = k + 1000
  let s = ''
  for (let i = 0; i < 8; i++) {
    s = B32[n % 32] + s
    n = Math.floor(n / 32)
  }
  return `TK${new Date(at).toISOString().slice(0, 10).replace(/-/g, '')}-${s}`
}

/** 共享 IP 场景：成员挑的是真实种子——0 号是管理员（停用时跳过），9 号已停用，24 / 39 已停用、40 已封禁
 *  （停用前登录过）；pending 账号从没登录成功过，不当成员。198.51.100.71 这组全是存量行（没有明文 IP），
 *  聚类里 IP 显示为「无法解密」。风控聚类与用户画像都由这些审计行现算 */
const CLUSTER_SCENES: ReadonlyArray<{ ip: string; members: number[]; lastMin: number; legacy?: boolean }> = [
  { ip: '198.51.100.18', members: [3, 9, 13, 18, 23], lastMin: 6 },
  { ip: '203.0.113.45', members: [5, 25, 45], lastMin: 20 },
  { ip: '198.51.100.24', members: [0, 7, 27], lastMin: 45 },
  { ip: '198.51.100.42', members: [1, 21], lastMin: 3 * 24 * 60 },
  { ip: '198.51.100.51', members: [15, 35], lastMin: 180 },
  { ip: '198.51.100.61', members: [12, 31], lastMin: 300 },
  { ip: '198.51.100.31', members: [24, 39, 40], lastMin: 900 },
  { ip: '198.51.100.71', members: [19, 29], lastMin: 40 * 24 * 60, legacy: true },
]

;(function seedAudit() {
  const base = { resource_type: null as string | null, resource_id: null as string | null, resource_label: null as string | null, outcome: 'success', reason: null as string | null }
  const anonFail = (over: Pick<AuditSeedInput, 'action' | 'at' | 'resource_type' | 'resource_id' | 'reason' | 'source_ip' | 'user_agent'>) =>
    seed({
      ...base,
      actor_kind: 'anonymous',
      actor_id: null,
      actor_email: null,
      api_domain: 'public',
      auth_context: null,
      outcome: 'failure',
      ...over,
    })

  // A. 每个用户
  for (let i = 0; i < 48; i++) {
    const u = userStore[i]!
    seed({
      ...base,
      actor_kind: 'user',
      actor_id: u.id,
      actor_email: u.email,
      action: 'user.registered',
      api_domain: 'public',
      auth_context: null,
      source_ip: regIp(i),
      user_agent: ua(i),
      at: u.created_at,
    })
    // Go 只让 active 账号登录成功：pending 没有登录行（停用、封禁的是停用前登录的）
    if (u.last_login_at && u.status !== 'pending') {
      const lastMs = Date.parse(u.last_login_at)
      const createdMs = Date.parse(u.created_at)
      const loginTimes = [lastMs, lastMs - 3 * DAY, lastMs - 11 * DAY]
      for (let j = 0; j < loginTimes.length; j++) {
        const t = loginTimes[j]!
        if (t < createdMs || t < mockNow() - 90 * DAY) continue
        const ip = j === 1 && i % 3 === 0 ? mobileIp(i) : homeIp(i)
        seed({
          ...base,
          actor_kind: 'user',
          actor_id: u.id,
          actor_email: u.email,
          action: 'user.login',
          resource_type: 'session',
          resource_id: sessionId(),
          api_domain: 'public',
          auth_context: 'session',
          source_ip: ip,
          user_agent: ua(i),
          at: new Date(t).toISOString(),
        })
      }
      if (i % 5 === 2) {
        const pwdAt = Math.min(lastMs + 20 * MIN, mockNow() - MIN)
        if (pwdAt > createdMs) {
          seed({
            ...base,
            actor_kind: 'user',
            actor_id: u.id,
            actor_email: u.email,
            action: 'user.password_changed',
            resource_type: 'user',
            resource_id: u.id,
            api_domain: 'public',
            auth_context: 'session',
            source_ip: homeIp(i),
            user_agent: ua(i),
            at: new Date(pwdAt).toISOString(),
          })
        }
      }
    }
  }

  // B. 后台与系统动作
  for (let k = 0; k < 140; k++) {
    const ago = (k * 137 + 3) * MIN
    const at = iso(ago)
    const atMs = mockNow() - ago
    const s = STAFF[k % 4]!
    const t = userAt(k * 5 + 2)
    const staffRow = {
      actor_kind: 'admin' as const,
      actor_id: s.id,
      actor_email: s.email,
      api_domain: 'admin' as const,
      source_ip: s.ip,
      user_agent: BROWSER,
    }
    const mod = k % 12
    if (mod === 0) {
      seed({ ...base, ...staffRow, action: 'balance.adjusted', resource_type: 'user', resource_id: t.id, reason: '线路故障补偿', auth_context: 'session', at, data: { amount: '20.00', balance_after: `${35 + (k % 5)}.50`, ledger_txn: randomUUID() } })
    } else if (mod === 1) {
      seed({ ...base, actor_kind: 'system', actor_id: null, actor_email: null, api_domain: null, auth_context: null, source_ip: null, user_agent: null, action: 'order.expired', resource_type: 'order', resource_id: randomUUID(), at })
    } else if (mod === 2) {
      seed({ ...base, ...staffRow, action: 'ticket.assign', resource_type: 'ticket', resource_id: randomUUID(), resource_label: ticketNo(k, atMs), auth_context: 'session', at })
    } else if (mod === 3) {
      seed({ ...base, ...staffRow, action: 'node.update', resource_type: 'node', resource_id: randomUUID(), auth_context: 'session', at, data: { before_row_version: 3, name: '香港 02 · IPLC', pool_id: randomUUID(), schema_version: 1, country_code: 'HK', protocol_changed: k % 2 === 0, tags: ['IPLC'], traffic_limit_bytes: null, traffic_reset_day: null, rate_schedule_changed: false, traffic_exceeded: false } })
    } else if (mod === 4) {
      seed({ ...base, ...staffRow, action: 'gift_card.batch_exported', resource_type: 'gift_card_batch', resource_id: randomUUID(), auth_context: 'session', at })
    } else if (mod === 5) {
      seed({ ...base, actor_kind: 'system', actor_id: null, actor_email: null, api_domain: null, auth_context: null, source_ip: null, user_agent: null, action: 'payment.succeeded', resource_type: 'order', resource_id: randomUUID(), at })
    } else if (mod === 6) {
      const sup = STAFF[4]!
      seed({
        ...base,
        actor_kind: 'admin',
        actor_id: sup.id,
        actor_email: sup.email,
        api_domain: 'admin',
        source_ip: sup.ip,
        user_agent: BROWSER,
        action: 'ticket.reply',
        resource_type: 'ticket',
        resource_id: randomUUID(),
        resource_label: ticketNo(k + 500, atMs),
        auth_context: 'session',
        at,
      })
    } else if (mod === 7) {
      seed({ ...base, ...staffRow, action: 'payment_provider.toggle', resource_type: 'payment_provider', resource_id: randomUUID(), reason: '渠道维护', auth_context: 'session', at, data: { before: { enabled: true, accepting_new: true }, after: { enabled: true, accepting_new: false } } })
    } else if (mod === 8) {
      seed({ ...base, ...staffRow, action: 'user.status_change', resource_type: 'user', resource_id: t.id, reason: '多次恶意退单', auth_context: 'session', at, data: { before: 'active', status: 'suspended', sessions_revoked: true, source: 'admin' } })
    } else if (mod === 9) {
      seed({ ...base, ...staffRow, action: 'withdrawal.approve', resource_type: 'withdrawal', resource_id: randomUUID(), auth_context: 'session', outcome: k % 7 === 0 ? 'partial' : 'success', at })
    } else if (mod === 10) {
      seed({ ...base, ...staffRow, action: 'subscription.extended', resource_type: 'subscription', resource_id: randomUUID(), reason: '线路故障补偿', auth_context: 'session', at, data: { user_id: t.id, days: 7, previous_end: iso(ago - 20 * DAY), period_end: iso(ago - 27 * DAY), rescued: false } })
    } else {
      // 溯源「显示」明文 IP（Go 只这一处记 source_ip_viewed，对象为空）
      seed({ ...base, ...staffRow, action: 'security.source_ip_viewed', resource_type: null, resource_id: null, auth_context: 'session', at })
    }
  }

  // C. 套餐
  for (const p of plans) {
    for (const v of p.versions) {
      const op = staffByEmail(v.created_by_email)
      const staffRow = {
        actor_kind: 'admin' as const,
        actor_id: op.id,
        actor_email: op.email,
        api_domain: 'admin' as const,
        source_ip: op.ip,
        user_agent: BROWSER,
      }
      if (v.status === 'published' && v.published_at) {
        seed({
          ...base,
          ...staffRow,
          action: 'plan_version.publish',
          resource_type: 'plan_version',
          resource_id: v.id,
          auth_context: 'session',
          at: v.published_at,
        })
      } else if (v.status === 'draft') {
        seed({
          ...base,
          ...staffRow,
          action: 'plan.usage_update',
          resource_type: 'plan',
          resource_id: p.id,
          auth_context: 'session',
          at: v.created_at,
        })
      }
    }
  }

  // D. k.liu 撞库
  const kl = userStore[1]!
  for (let j = 0; j < 15; j++) {
    anonFail({
      action: 'user.login_failed',
      at: iso((7 + j * 12) * MIN),
      resource_type: 'user',
      resource_id: kl.id,
      reason: 'invalid_credentials',
      source_ip: j % 2 === 0 ? '203.0.113.48' : '203.0.113.19',
      user_agent: ATTACK_UA,
    })
  }
  if (kl.last_login_at) {
    anonFail({
      action: 'user.login_failed',
      at: new Date(Date.parse(kl.last_login_at) - MIN).toISOString(),
      resource_type: 'user',
      resource_id: kl.id,
      reason: 'invalid_credentials',
      source_ip: homeIp(1),
      user_agent: BROWSER,
    })
  }

  // E. 其它登录失败
  for (let k = 0; k < 40; k++) {
    const at = iso((k * 503 + 11) * MIN)
    const target = k % 4 === 0 ? userAt(k * 3 + 13) : null
    const inactive = k % 10 === 7
    anonFail({
      action: 'user.login_failed',
      at,
      resource_type: inactive || target ? 'user' : null,
      resource_id: inactive ? userAt(9).id : target?.id ?? null,
      reason: inactive ? 'account_inactive' : 'invalid_credentials',
      source_ip: '198.51.100.18',
      user_agent: ATTACK_UA,
    })
  }

  // F. 聚类登录行：第 m 个成员在 lastMin + m * 7 分钟前、再早 2 天、再早 9 天各登录一次
  for (const scene of CLUSTER_SCENES) {
    scene.members.forEach((member, m) => {
      const u = userStore[member]!
      for (const extraMin of [0, 2 * 24 * 60, 9 * 24 * 60]) {
        const tMin = scene.lastMin + m * 7 + extraMin
        seed({
          ...base,
          actor_kind: 'user',
          actor_id: u.id,
          actor_email: u.email,
          action: 'user.login',
          resource_type: 'session',
          resource_id: sessionId(),
          api_domain: 'public',
          auth_context: scene.legacy ? null : 'session',
          source_ip: scene.legacy ? null : scene.ip,
          ip_hash: scene.ip,
          user_agent: ua(member),
          at: iso(tMin * MIN),
        })
      }
    })
  }

  // Go 每次登录成功都写 users.last_login_at：聚类场景里的登录比用户种子的 last_login_at 新时跟上
  for (const r of seedRows) {
    if (r.action !== 'user.login' || !r.actor_id) continue
    const u = findUser(r.actor_id)
    if (u && (!u.last_login_at || u.last_login_at < r.occurred_at)) u.last_login_at = r.occurred_at
  }

  audit.push(...seedRows)
  audit.sort((a, b) => b.occurred_at.localeCompare(a.occurred_at))
})()

export const csvSafe = (s: string) => (s && '=+-@\t\r'.includes(s[0]!) ? `'${s}` : s)

export const csvCell = (s: string) => (/[",\r\n]/.test(s) ? `"${s.replace(/"/g, '""')}"` : s)

/** AuditRow 的 JSON：actor_id 与 user_agent 只给访问日志用，审计列表不出 */
export const auditJson = (r: AuditRow) => ({
  id: r.id,
  request_id: r.request_id ?? null,
  occurred_at: r.occurred_at,
  actor_kind: r.actor_kind,
  actor_email: r.actor_email,
  action: r.action,
  resource_type: r.resource_type,
  resource_id: r.resource_id,
  api_domain: r.api_domain,
  outcome: r.outcome,
  reason: r.reason,
  resource_label: labelOf(r),
  auth_context: r.auth_context,
  source_ip: r.source_ip,
  data: { ...(r.reason !== null ? { reason: r.reason } : {}), ...r.data },
})

interface AuditQuery {
  action: string
  actorKind: string
  outcome: string
  q: string
  ids: Set<string>
  from: number | null
  to: number | null
}

export function auditFilter(q: URLSearchParams): AuditQuery {
  const text = (q.get('q') ?? '').trim()
  return {
    action: q.get('action') ?? '',
    actorKind: q.get('actor_kind') ?? '',
    outcome: q.get('outcome') ?? '',
    q: text,
    ids: text ? idsByEmail(text) : new Set(),
    from: null,
    to: null,
  }
}

export function auditMatch(r: AuditRow, f: AuditQuery): boolean {
  const q = f.q.toLowerCase()
  const t = Date.parse(r.occurred_at)
  const searchHit =
    !q ||
    r.action.toLowerCase().includes(q) ||
    (r.actor_id !== null && f.ids.has(r.actor_id)) ||
    (r.resource_type === 'user' && r.resource_id !== null && f.ids.has(r.resource_id)) ||
    r.resource_id === f.q ||
    r.actor_id === f.q
  return (
    (!f.action || r.action.startsWith(f.action)) &&
    (!f.actorKind || r.actor_kind === f.actorKind) &&
    (!f.outcome || r.outcome === f.outcome) &&
    searchHit &&
    (f.from === null || t >= f.from) &&
    (f.to === null || t < f.to)
  )
}

/** atoiDefault：空或非数字取默认；ListAudit 再把 <= 0 或 > 200 的 limit 改回 50 */
export const atoi = (v: string | null, def: number) => {
  if (!v) return def
  const n = Number(v)
  return Number.isInteger(n) ? n : def
}

/** auditExportRange：YYYY-MM-DD，半开区间 [from, to + 1 天)，格式错 422 */
export function exportRange(q: URLSearchParams): { from: number | null; to: number | null } | MockResult {
  const parse = (field: string): number | null | MockResult => {
    const raw = (q.get(field) ?? '').trim()
    if (!raw) return null
    const t = Date.parse(`${raw}T00:00:00Z`)
    if (!/^\d{4}-\d{2}-\d{2}$/.test(raw) || Number.isNaN(t) || !new Date(t).toISOString().startsWith(raw)) return invalid({ [field]: '日期格式应为 YYYY-MM-DD' })
    return t
  }
  const from = parse('from')
  if (from !== null && typeof from === 'object') return from
  const to = parse('to')
  if (to !== null && typeof to === 'object') return to
  const next = to === null ? null : to + DAY
  if (from !== null && next !== null && from >= next) return invalid({ to: '结束日期不能早于开始日期' })
  return { from, to: next }
}
