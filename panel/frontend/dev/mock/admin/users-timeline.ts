// 照 Go audit 的 GET /v1/users/:id/timeline：某个用户本人做的操作，加上管理员等对这个账号做的操作（与审计列表同形）。
// 事件按用户 id 现算（同一个用户每次一样），不存状态；类别前缀与 audit/service/timeline.go 一致。虚构邮箱与文档地址段。

import type { MockRoute } from '../types.ts'
import type { User } from './users.ts'
import { mockNow } from '../clock.ts'

const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i

const PREFIXES: Record<string, readonly string[]> = {
  security: ['user.login', 'user.logout', 'user.registered', 'user.password', 'user.email', 'session.', 'auth.', 'telegram.', 'login', 'password'],
  orders: ['order.', 'payment.', 'late_payment.', 'balance.'],
  subscription: ['subscription.', 'traffic.'],
  tickets: ['ticket.'],
  money: ['withdrawal.', 'commission.', 'gift_card.'],
}

type Who = 'user' | 'admin' | 'anon'
interface Tpl {
  action: string
  who: Who
  outcome?: 'success' | 'failure'
  resource?: { type: string; label: string }
  reason?: string
  data?: Record<string, unknown>
}

// 一轮「生活」：循环使用，凑够两页以上，让翻页与类别筛选都有东西可看
const ROUND: readonly Tpl[] = [
  { action: 'user.login', who: 'user', resource: { type: 'session', label: '会话 · a1b2c3d4' } },
  { action: 'order.created', who: 'user', resource: { type: 'order', label: 'ORD20261105-A1' }, data: { plan: '标准月付', amount: '30.00' } },
  { action: 'payment.succeeded', who: 'user', resource: { type: 'order', label: 'ORD20261105-A1' }, data: { provider: 'epay', amount: '30.00' } },
  { action: 'subscription.link_rotated', who: 'user' },
  { action: 'ticket.create', who: 'user', resource: { type: 'ticket', label: '#1042 连不上香港节点' } },
  { action: 'ticket.reply', who: 'user', resource: { type: 'ticket', label: '#1042 连不上香港节点' } },
  { action: 'user.login_failed', who: 'anon', outcome: 'failure', reason: 'invalid_credentials' },
  { action: 'balance.adjusted', who: 'admin', resource: { type: 'user', label: '' }, data: { before: '0.00', after: '5.00', reason: '线路故障补偿' } },
  { action: 'withdrawal.requested', who: 'user', data: { amount: '120.00' } },
  { action: 'gift_card.redeemed', who: 'user', data: { amount: '20.00' } },
  { action: 'user.password_changed', who: 'user', resource: { type: 'user', label: '' } },
  { action: 'user.note_changed', who: 'admin', resource: { type: 'user', label: '' }, data: { note: '长期用户，可优先处理工单' } },
  { action: 'invite.code_created', who: 'user', data: { code: 'K7M2QX' } },
  { action: 'order.cancelled', who: 'user', resource: { type: 'order', label: 'ORD20261103-B7' } },
]
const TOTAL = 70

function parseNonNeg(raw: string | null, min: number): number | null | undefined {
  if (raw === null || raw === '') return undefined
  if (!/^\d+$/.test(raw)) return null
  const n = Number(raw)
  return n < min ? null : n
}

function matches(category: string, e: { action: string; actor_kind: string }): boolean {
  if (category === '') return true
  if (category === 'admin') return e.actor_kind === 'admin'
  return (PREFIXES[category] ?? []).some((p) => e.action.startsWith(p))
}

export function userTimelineRoutes(deps: { users: User[] }): Record<string, MockRoute> {
  return {
    'GET /v1/users/:id/timeline': (ctx) => {
      const id = ctx.params.id ?? ''
      const user = UUID_RE.test(id) ? deps.users.find((u) => u.id === id) : undefined
      if (!user) {
        ctx.fail(404, 'not_found', '资源不存在或无权访问')
        return
      }
      const category = (ctx.query.get('category') ?? '').trim()
      if (category !== '' && category !== 'admin' && !(category in PREFIXES)) {
        ctx.fail(422, 'validation_failed', '请求参数校验未通过', { category: '类别不认识' })
        return
      }
      const limit = parseNonNeg(ctx.query.get('limit'), 1)
      const offset = parseNonNeg(ctx.query.get('offset'), 0)
      if (limit === null || offset === null) {
        ctx.fail(422, 'validation_failed', '请求参数校验未通过', { [limit === null ? 'limit' : 'offset']: '格式不正确' })
        return
      }

      const now = mockNow()
      const all = Array.from({ length: TOTAL }, (_, i) => {
        const t = ROUND[i % ROUND.length]!
        const actorKind = t.who === 'user' ? 'user' : t.who === 'admin' ? 'admin' : 'anonymous'
        const email = t.who === 'user' ? user.email : t.who === 'admin' ? 'ops@example.test' : null
        const ip = t.who === 'admin' ? '10.8.0.12' : `203.0.113.${10 + (i % 5)}`
        return {
          id: `00000000-0000-4000-8000-${String(i + 1).padStart(12, '0')}`,
          // 越靠前越新；每条间隔 37 分钟，跨几天
          occurred_at: new Date(now - (i + 1) * 37 * 60_000).toISOString(),
          actor_kind: actorKind,
          actor_email: email,
          action: t.action,
          resource_type: t.resource?.type ?? null,
          resource_id: t.resource?.type === 'user' ? user.id : t.resource ? `00000000-0000-4000-9000-${String(i + 1).padStart(12, '0')}` : null,
          api_domain: t.who === 'admin' ? 'admin' : 'public',
          outcome: t.outcome ?? 'success',
          reason: t.reason ?? null,
          resource_label: t.resource ? (t.resource.type === 'user' ? user.email : t.resource.label) : null,
          auth_context: t.who === 'anon' ? null : 'session',
          source_ip: ip,
          // 独立生成的历史样本与审计列表不是同一批请求，不为它拼接编号。
          request_id: null,
          data: t.data ?? {},
        }
      }).filter((e) => matches(category, e))

      const lim = Math.min(limit ?? 50, 200)
      const off = offset ?? 0
      ctx.send(200, { events: all.slice(off, off + lim), total: all.length })
    },
  }
}
