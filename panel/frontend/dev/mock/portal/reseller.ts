import { randomBytes, randomUUID } from 'node:crypto'
import type { Json, MockContext, MockModule, MockResult } from '../types.ts'
import { moveBalance, readStrict } from './billing.ts'
import { findPlan } from './catalog.ts'
import { gate, portalState, type PortalState } from './fixtures.ts'

// ---------------------------------------------------------------------------
// 门户「分销中心」（镜像 reseller/handler 的 RegisterPublic 与 reseller/service 的 portal.go、center.go）：
// GET /v1/me/reseller、POST …/apply（201）、…/brand（204）、GET …/subscriptions、
// POST …/open（201，幂等 reseller_open）、…/renew（幂等 reseller_renew）、…/subscriptions/:id/destroy|rotate（幂等）。
// 文案照 Go。与 Go 的不同：期末按天数近似（一个月 30 天）；销毁退款按剩余天数比例，不做 Go 的按月折算。
// 后台假后端是另一个进程，审核在这边模拟：POST /v1/__mock/reseller {status: ''|'active'|'suspended', enabled?}
// 直接改本人的分销商状态，balance（分）把余额设成演示用的数（只在假后端里）。
// ---------------------------------------------------------------------------

const DAY_MS = 86_400_000
const BATCH_MAX = 200
const LABEL_MAX = 16
const PREFIX = '0123456789ab'
const LINK_BASE = 'https://r.example.test'

interface Item {
  id: string
  token: string
  label: string
  plan_id: string
  plan_name: string
  price_id: string
  /** 这一份本期付过的钱（分）：开通加待激活期间的续费 */
  paid: number
  /** 待激活时攒下的天数；激活后为 0 */
  pendingDays: number
  pending: boolean
  ended: boolean
  period_start: string | null
  period_end: string | null
  traffic_limit: number | null
  traffic_used: number
  last_fetched_at: string | null
  created_at: string
}

interface ResellerState {
  enabled: boolean
  status: '' | 'active' | 'suspended'
  brand_name: string
  discount_bp: number
  daily_limit: number
  application: Json | null
  items: Item[]
  openedToday: number
}

const states = new WeakMap<PortalState, ResellerState>()

function stateOf(userId: string): { r: ResellerState; ps: PortalState } {
  const ps = portalState(userId)
  let r = states.get(ps)
  if (!r) {
    r = { enabled: true, status: '', brand_name: '', discount_bp: 2000, daily_limit: 200, application: null, items: [], openedToday: 0 }
    states.set(ps, r)
  }
  return { r, ps }
}

const err = (status: number, code: string, message: string, fields?: Record<string, string>): MockResult => ({
  status,
  body: { error: { code, message, ...(fields ? { fields } : {}) } },
})
const invalid = (fields: Record<string, string>) => err(422, 'validation_failed', '请求参数校验未通过', fields)
const NOT_RESELLER = err(403, 'forbidden', '你还不是分销商，先提交申请')
const SUSPENDED = err(403, 'forbidden', '你的分销资格已暂停，请联系客服')
const DISABLED = err(403, 'forbidden', '分销暂未开放')
const NOT_FOUND = err(404, 'not_found', '资源不存在或无权访问')
const reply = (ctx: MockContext, r: MockResult) => ctx.send(r.status, r.body)
const runeLen = (s: string) => [...s].length

const linkOf = (it: Item) => `${LINK_BASE}/${PREFIX}/${it.token}`
const stateName = (it: Item, now: number): 'pending' | 'live' | 'expired' | 'ended' => {
  if (it.ended) return 'ended'
  if (it.pending) return 'pending'
  return it.period_end && Date.parse(it.period_end) > now ? 'live' : 'expired'
}

function view(it: Item, now: number) {
  const st = stateName(it, now)
  return {
    id: it.id,
    label: it.label,
    plan_id: it.plan_id,
    plan_name: it.plan_name,
    state: st,
    period_end: st === 'pending' ? null : it.period_end,
    link: st === 'ended' ? '' : linkOf(it),
    last_fetched_at: it.last_fetched_at,
    traffic_limit: it.traffic_limit,
    traffic_used: it.traffic_used,
    created_at: it.created_at,
  }
}

function priceDays(p: { billing_interval: string; interval_count: number; validity_days: number | null }): number {
  if (p.billing_interval === 'one_time') return p.validity_days ?? 36500
  return p.billing_interval === 'year' ? 365 * p.interval_count : 30 * p.interval_count
}

const unitOf = (retail: number, bp: number) => Math.floor((retail * (10000 - bp)) / 10000)
const newToken = () => randomBytes(18).toString('base64url')

function requireActive(r: ResellerState): MockResult | null {
  if (r.status === '') return NOT_RESELLER
  if (r.status !== 'active') return SUSPENDED
  return null
}

function counts(r: ResellerState, now: number) {
  const c = { pending: 0, live: 0, expired: 0, ended: 0 }
  for (const it of r.items) c[stateName(it, now)]++
  return c
}

/** 种一批演示数据：三份已激活（一份快到期、一份已到期）、两份待激活、一份已销毁 */
function seedItems(r: ResellerState) {
  if (r.items.length) return
  const plan = findPlan('6f1c2a10-0000-4000-8000-000000000001')!
  const price = plan.prices[0]!
  const now = Date.now()
  const mk = (label: string, opts: Partial<Item>): Item => ({
    id: randomUUID(),
    token: newToken(),
    label,
    plan_id: plan.id,
    plan_name: plan.name,
    price_id: price.id,
    paid: unitOf(price.unit_amount, r.discount_bp),
    pendingDays: 0,
    pending: false,
    ended: false,
    period_start: null,
    period_end: null,
    traffic_limit: plan.trafficBytes,
    traffic_used: 0,
    last_fetched_at: null,
    created_at: new Date(now - 10 * DAY_MS).toISOString(),
    ...opts,
  })
  const at = (d: number) => new Date(now + d * DAY_MS).toISOString()
  r.items = [
    mk('订单 1001', { period_start: at(-10), period_end: at(20), traffic_used: 37 * 1024 ** 3, last_fetched_at: at(-0.1) }),
    mk('订单 1002', { period_start: at(-27), period_end: at(3), traffic_used: 150 * 1024 ** 3, last_fetched_at: at(-1) }),
    mk('订单 1003', { period_start: at(-35), period_end: at(-5), traffic_used: 12 * 1024 ** 3 }),
    mk('订单 1004', { pending: true, pendingDays: 30 }),
    mk('', { pending: true, pendingDays: 30 }),
    mk('退款单 0999', { ended: true, period_start: at(-20), period_end: at(-2) }),
  ]
}

async function strict(ctx: MockContext, allowed: readonly string[]): Promise<Json | null> {
  return readStrict(ctx, allowed)
}

export const reseller: MockModule = {
  routes: {
    'POST /v1/__mock/reseller': async (ctx) => {
      const body = await strict(ctx, ['status', 'enabled', 'balance'])
      if (!body) return
      const { r, ps } = stateOf(ctx.user.userId)
      if (typeof body.balance === 'number' && Number.isInteger(body.balance) && body.balance >= 0) ps.balance = body.balance
      if (body.status === '' || body.status === 'active' || body.status === 'suspended') {
        r.status = body.status
        if (body.status !== '') seedItems(r)
      }
      if (typeof body.enabled === 'boolean') r.enabled = body.enabled
      ctx.send(204)
    },
    'GET /v1/me/reseller': async (ctx) => {
      if (!(await gate(ctx))) return
      const { r, ps } = stateOf(ctx.user.userId)
      const now = Date.now()
      ctx.send(200, {
        enabled: r.enabled,
        application: r.application,
        status: r.status,
        brand_name: r.brand_name,
        discount_bp: r.discount_bp,
        daily_limit: r.daily_limit,
        balance: r.status === '' ? 0 : ps.balance,
        counts: r.status === '' ? { pending: 0, live: 0, expired: 0, ended: 0 } : counts(r, now),
      })
    },
    'POST /v1/me/reseller/apply': async (ctx) => {
      const body = await strict(ctx, ['contact', 'channel', 'expected_volume'])
      if (!body) return
      const contact = String(body.contact ?? '').trim()
      const channel = String(body.channel ?? '').trim()
      const volume = String(body.expected_volume ?? '').trim()
      const fields: Record<string, string> = {}
      if (runeLen(contact) < 1 || runeLen(contact) > 100) fields.contact = '联系方式要填 1–100 个字'
      if (runeLen(channel) > 500) fields.channel = '销售渠道最多 500 个字'
      if (runeLen(volume) > 100) fields.expected_volume = '预计销量最多 100 个字'
      if (Object.keys(fields).length) return reply(ctx, invalid(fields))
      const { r } = stateOf(ctx.user.userId)
      if (!r.enabled) return reply(ctx, DISABLED)
      if (r.status !== '') return reply(ctx, err(409, 'conflict', '你已经是分销商了'))
      if (r.application?.status === 'pending') return reply(ctx, err(409, 'conflict', '你的申请还在审核中，请耐心等待'))
      r.application = { id: randomUUID(), contact, channel, expected_volume: volume, status: 'pending', reject_reason: '', created_at: new Date().toISOString(), reviewed_at: null }
      ctx.send(201, r.application)
    },
    'POST /v1/me/reseller/brand': async (ctx) => {
      const body = await strict(ctx, ['brand_name'])
      if (!body) return
      const brand = String(body.brand_name ?? '').trim()
      if (runeLen(brand) > 40) return reply(ctx, invalid({ brand_name: '品牌名最多 40 个字' }))
      const { r } = stateOf(ctx.user.userId)
      if (r.status === '') return reply(ctx, NOT_RESELLER)
      r.brand_name = brand
      ctx.send(204)
    },
    'GET /v1/me/reseller/subscriptions': async (ctx) => {
      if (!(await gate(ctx))) return
      const { r } = stateOf(ctx.user.userId)
      if (r.status === '') return reply(ctx, NOT_RESELLER)
      const state = ctx.query.get('state') ?? ''
      if (!['', 'pending', 'live', 'expired', 'ended'].includes(state)) return reply(ctx, invalid({ state: '状态只能是 pending、live、expired、ended' }))
      const q = (ctx.query.get('q') ?? '').trim()
      const limit = Math.min(Math.max(Number(ctx.query.get('limit') ?? 50) || 50, 1), 500)
      const offset = Math.max(Number(ctx.query.get('offset') ?? 0) || 0, 0)
      const now = Date.now()
      // 同 Go：搜索词也可以是整条链接或裸令牌，只认当前有效的链接
      const qToken = (q.split('?')[0] ?? '').replace(/\/+$/, '').replace(/\.[a-z]+$/i, '').split('/').pop() ?? ''
      const hit = (it: Item) => it.label.toLowerCase().includes(q.toLowerCase()) || (qToken.length >= 16 && !it.ended && it.token === qToken)
      const rows = r.items
        .filter((it) => (!q || hit(it)) && (!state || stateName(it, now) === state))
        .sort((a, b) => b.created_at.localeCompare(a.created_at))
      ctx.send(200, { items: rows.slice(offset, offset + limit).map((it) => view(it, now)), total: rows.length })
    },
    'POST /v1/me/reseller/open': async (ctx) => {
      const body = await strict(ctx, ['plan_id', 'price_id', 'count', 'labels'])
      if (!body) return
      await ctx.idempotent('reseller_open', () => {
        const { r, ps } = stateOf(ctx.user.userId)
        const denied = requireActive(r)
        if (denied) return denied
        const count = body.count
        if (typeof count !== 'number' || !Number.isInteger(count) || count < 1 || count > BATCH_MAX) return invalid({ count: `一次开 1–${BATCH_MAX} 份` })
        if (!r.enabled) return DISABLED
        const plan = findPlan(body.plan_id)
        const price = plan?.prices.find((p) => p.id === body.price_id)
        if (!plan || !price) return invalid({ price_id: '请选择套餐与时长' })
        const labels = Array.isArray(body.labels) ? (body.labels as unknown[]).map((l) => String(l ?? '').trim()) : []
        const bad = labels.findIndex((l, i) => i < count && runeLen(l) > LABEL_MAX)
        if (bad >= 0) return invalid({ labels: `第 ${bad + 1} 份的备注不合格（最多 ${LABEL_MAX} 个字）` })
        if (r.openedToday + count > r.daily_limit) return err(409, 'conflict', `每天最多开 ${r.daily_limit} 份，今天还能开 ${r.daily_limit - r.openedToday} 份`)
        const unit = unitOf(price.unit_amount, r.discount_bp)
        const total = unit * count
        if (total > ps.balance) return err(409, 'conflict', '余额不够，请先充值')
        const now = new Date().toISOString()
        const ids: string[] = []
        for (let i = 0; i < count; i++) {
          const id = randomUUID()
          ids.push(id)
          r.items.push({
            id,
            token: newToken(),
            label: labels[i] ?? '',
            plan_id: plan.id,
            plan_name: plan.name,
            price_id: price.id,
            paid: unit,
            pendingDays: priceDays(price),
            pending: true,
            ended: false,
            period_start: null,
            period_end: null,
            traffic_limit: plan.trafficBytes,
            traffic_used: 0,
            last_fetched_at: null,
            created_at: now,
          })
        }
        r.openedToday += count
        if (total > 0) moveBalance(ps, 'balance_hold', -total, `分销开通 ${count} 份`)
        return { status: 201, body: { subscription_ids: ids, unit_price: unit, total } }
      })
    },
    'POST /v1/me/reseller/renew': async (ctx) => {
      const body = await strict(ctx, ['subscription_ids', 'links', 'price_id'])
      if (!body) return
      await ctx.idempotent('reseller_renew', () => {
        const { r, ps } = stateOf(ctx.user.userId)
        const denied = requireActive(r)
        if (denied) return denied
        if (!r.enabled) return DISABLED
        const ids = new Set(Array.isArray(body.subscription_ids) ? (body.subscription_ids as string[]) : [])
        const links = (Array.isArray(body.links) ? (body.links as string[]) : []).map((l) => String(l).trim()).filter(Boolean)
        const unknown: string[] = []
        for (const l of links) {
          const token = l.replace(/\.[a-z]+$/i, '').split('/').pop() ?? ''
          const it = r.items.find((x) => !x.ended && x.token === token)
          if (it) ids.add(it.id)
          else unknown.push(l)
        }
        if (unknown.length) {
          const tails = unknown.slice(0, 3).map((l) => (l.length > 8 ? `…${l.slice(-8)}` : l))
          return invalid({ links: `有 ${unknown.length} 条链接认不出来（不是你的分销订阅，或已换过链接、已销毁）：${tails.join('、')}${unknown.length > 3 ? ' 等' : ''}` })
        }
        if (ids.size < 1 || ids.size > BATCH_MAX) return invalid({ subscription_ids: `一次续 1–${BATCH_MAX} 份` })
        const picked = [...ids].map((id) => r.items.find((x) => x.id === id))
        if (picked.some((x) => !x)) return NOT_FOUND
        const items = picked as Item[]
        const now = Date.now()
        if (items.some((x) => stateName(x, now) === 'ended')) return err(409, 'conflict', '有已停用的，不能续费')
        let total = 0
        const plans = items.map((it) => {
          const price = findPlan(it.plan_id)?.prices.find((p) => p.id === it.price_id)
          if (price) total += unitOf(price.unit_amount, r.discount_bp)
          return price
        })
        if (plans.some((p) => !p || p.billing_interval === 'one_time')) return err(409, 'conflict', '一次性套餐不能续费')
        if (total > ps.balance) return err(409, 'conflict', '余额不够，请先充值')
        items.forEach((it, i) => {
          const price = plans[i]!
          const days = priceDays(price)
          const unit = unitOf(price.unit_amount, r.discount_bp)
          if (it.pending) {
            it.pendingDays += days
            it.paid += unit
          } else {
            const base = Math.max(Date.parse(it.period_end ?? new Date(now).toISOString()), now)
            if (Date.parse(it.period_end ?? '') <= now) it.period_start = new Date(now).toISOString()
            it.period_end = new Date(base + days * DAY_MS).toISOString()
            it.paid = unit
          }
        })
        if (total > 0) moveBalance(ps, 'balance_hold', -total, `分销续费 ${items.length} 份`)
        return { status: 200, body: { count: items.length, total } }
      })
    },
    'POST /v1/me/reseller/subscriptions/:id/destroy': async (ctx) => {
      await ctx.idempotent('reseller_destroy', () => {
        const { r, ps } = stateOf(ctx.user.userId)
        const denied = requireActive(r)
        if (denied) return denied
        const it = r.items.find((x) => x.id === ctx.params.id)
        if (!it) return NOT_FOUND
        if (it.ended) return err(409, 'conflict', '这份订阅已经终止过了')
        const now = Date.now()
        let refund = 0
        if (it.pending) refund = it.paid
        else if (it.period_start && it.period_end && Date.parse(it.period_end) > now) {
          const span = Date.parse(it.period_end) - Date.parse(it.period_start)
          refund = Math.floor((it.paid * (Date.parse(it.period_end) - now)) / span)
        }
        it.ended = true
        it.pending = false
        it.period_end = new Date(now).toISOString()
        if (refund > 0) moveBalance(ps, 'reseller_refund', refund, '分销订阅销毁，剩余价值退回余额')
        return { status: 200, body: { refund } }
      })
    },
    'POST /v1/me/reseller/subscriptions/:id/rotate': async (ctx) => {
      await ctx.idempotent('reseller_rotate', () => {
        const { r } = stateOf(ctx.user.userId)
        const denied = requireActive(r)
        if (denied) return denied
        const it = r.items.find((x) => x.id === ctx.params.id)
        if (!it || it.ended) return NOT_FOUND
        it.token = newToken()
        return { status: 200, body: { link: linkOf(it) } }
      })
    },
  },
}
