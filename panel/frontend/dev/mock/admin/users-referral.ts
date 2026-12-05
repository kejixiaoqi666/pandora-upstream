// 用户详情「邀请与佣金」的两个只读接口：GET /v1/users/:id/invitees（identity）与 GET /v1/users/:id/commission（commission）。
// 下线名单取用户表里 referrer 指向他的人；佣金由这些人的已付订单现算（第 1 级、10%、冻结 7 天，早于 7 天的已解冻），
// 并给有可提现佣金的人配一笔已打款提现，好让页面上提现一栏有东西看。形状照 Go 的 admInviteesResponse / myCommissionResponse。

import type { MockRoute } from '../types.ts'
import type { User } from './users.ts'
import { mockNow } from '../clock.ts'

export interface ReferralDeps {
  users: User[]
  /** 用户的订单（订单归 billing，经 users.ts 的 orderSource 取） */
  ordersOf: (u: User) => ReadonlyArray<{ order_no: string; status: string; paid_amount: number; paid_at: string | null }>
}

const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
const DAY = 86_400_000
const RATE_PERCENT = 10
const FREEZE_DAYS = 7

/** 一单的佣金（分）：按比例向零截断到分，与 Go 的领域计算同口径 */
export function commissionOf(paidCents: number): number {
  return Math.floor((paidCents * RATE_PERCENT) / 100)
}

/** 与 Go 的 identitysvc.MaskEmail 同形：本地部分留前两位 */
function mask(email: string): string {
  const [local = '', domain = ''] = email.split('@')
  return `${local.slice(0, 2)}***@${domain}`
}

function nonNeg(raw: string | null, min: number): number | null | undefined {
  if (raw === null || raw === '') return undefined
  if (!/^\d+$/.test(raw)) return null
  const n = Number(raw)
  return n < min ? null : n
}

export function referralRoutes(deps: ReferralDeps): Record<string, MockRoute> {
  const inviteesOf = (id: string) =>
    deps.users
      .filter((u) => u.referrer === id)
      // 同一时刻绑定的，后建的在前（真库按 id 倒序）
      .sort((a, b) => b.created_at.localeCompare(a.created_at))

  return {
    'GET /v1/users/:id/invitees': (ctx) => {
      const id = ctx.params.id ?? ''
      if (!UUID_RE.test(id)) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      const limit = nonNeg(ctx.query.get('limit'), 1)
      const offset = nonNeg(ctx.query.get('offset'), 0)
      if (limit === null) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { limit: '格式不正确' })
      if (offset === null) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { offset: '格式不正确' })
      const all = inviteesOf(id)
      const lim = Math.min(limit ?? 20, 100)
      const off = offset ?? 0
      ctx.send(200, {
        invitees: all.slice(off, off + lim).map((u) => ({
          id: u.id,
          email: u.email,
          display_name: u.display_name,
          status: u.status,
          created_at: u.created_at,
          bound_at: u.created_at,
        })),
        total: all.length,
      })
    },

    'GET /v1/users/:id/commission': (ctx) => {
      const id = ctx.params.id ?? ''
      if (!UUID_RE.test(id)) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      const now = mockNow()
      const invitees = inviteesOf(id)
      const entries = invitees
        .flatMap((u) =>
          deps
            .ordersOf(u)
            .filter((o) => (o.status === 'paid' || o.status === 'fulfilled') && o.paid_amount > 0 && o.paid_at)
            .map((o) => {
              const paid = Date.parse(o.paid_at!)
              const frozenUntil = paid + FREEZE_DAYS * DAY
              return {
                amount: commissionOf(o.paid_amount),
                base: o.paid_amount,
                rate_percent: RATE_PERCENT,
                rate_bp: RATE_PERCENT * 100,
                level: 1,
                share_percent: 100,
                status: frozenUntil > now ? 'pending' : 'available',
                under_review: false,
                frozen_until: new Date(frozenUntil).toISOString(),
                created_at: o.paid_at!,
                order_no: o.order_no,
                from: mask(u.email),
              }
            }),
        )
        .sort((a, b) => b.created_at.localeCompare(a.created_at))
        .slice(0, 100)

      const sum = (status: string) => entries.filter((e) => e.status === status).reduce((n, e) => n + e.amount, 0)
      const unfrozen = sum('available')
      // 有可提现的人，已打款过一半：提现一栏有内容，可提现与已提现也对得上
      const paidOut = Math.floor(unfrozen / 2)
      const lastAt = entries.find((e) => e.status === 'available')?.created_at ?? new Date(now).toISOString()
      const withdrawals =
        paidOut > 0
          ? [{ id: `00000000-0000-4000-8000-${id.slice(-12)}`, amount: paidOut, status: 'paid', method: 'alipay', reject_reason: '', tx_hash: '', requested_at: lastAt, completed_at: lastAt }]
          : []

      ctx.send(200, {
        summary: {
          pending: sum('pending'),
          available: unfrozen - paidOut,
          withdrawing: 0,
          settled: paidOut,
          invitees: invitees.length,
          orders: entries.length,
          paid_invitees: new Set(entries.map((e) => e.from)).size,
          total_earned: sum('pending') + unfrozen,
          rate_percent: RATE_PERCENT,
          min_withdraw: 10000,
          scope: 'every_order',
          direct_rate_bp: RATE_PERCENT * 100,
          withdraw_enabled: true,
          withdraw_methods: ['alipay'],
        },
        entries,
        withdrawals,
        transfers: [],
      })
    },
  }
}
