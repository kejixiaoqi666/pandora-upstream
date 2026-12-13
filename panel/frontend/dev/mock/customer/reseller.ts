import { randomUUID } from 'node:crypto'
import { passwordProblem } from '../../../src/core/password.ts'
import type { MockContext, MockModule } from '../types.ts'
import { isUuid, moveBalance, readStrict } from './billing.ts'
import { findPlan, findPrice, GIB, PLANS } from './catalog.ts'
import { customerState, gate, linkUrl, newToken, type CustomerState } from './fixtures.ts'
import { mockNow, mockDate } from '../clock.ts'
import { customLinesCheck } from '../reseller-lines.ts'
import { cardRoutes, type MockCard } from './reseller-cards.ts'

// 分销中心（Go reseller handler 的 RegisterPublic）。形状、错误码、文案照 Go：
//   GET  /v1/me/reseller                         总览 meResponse（外框只读 enabled）
//   POST /v1/me/reseller/apply                   申请（201，applicationDTO）
//   POST /v1/me/reseller/brand                   品牌名（204）
//   POST /v1/me/reseller/telegram                TG 群链接（204，同 Go 的 tglink 校验）
//   POST /v1/me/reseller/custom-lines            自定义线路（204，同 Go 的 customLines 校验）
//   GET  /v1/me/reseller/plans-owned             名下分销订阅用过的套餐
//   GET  /v1/me/reseller/subscriptions           列表（state / q / sort / expiry / account / shared / limit / offset）
//   GET  /v1/me/reseller/subscriptions/:id/usage 用量摘要；…/:id/detail 详情（用量、挂靠账号、最近拉取）
//   POST …/:id/password 改挂靠账号口令（空 = 随机）；POST …/:id/sessions/revoke 踢下线（204）
//   GET  /v1/me/linked-subscription              客户账号看自己挂靠的分销订阅（演示账号没有，回 null）
//   POST /v1/me/reseller/open|renew              批量开 / 续（幂等 reseller_open / reseller_renew）
//   GET  /v1/me/reseller/stats                   统计 statsResponse（今天、近 7 天、本月、累计 + 近 30 天每天）
//   POST /v1/me/reseller/accounts                给没挂靠账号的分销订阅补建账号 {created, remaining}
//   POST /v1/me/reseller/intro 简介与介绍（204）；POST …/cards/open 批量开礼品卡（幂等 reseller_open_cards，不带卡密）
//   GET  …/cards（卡密打码）、…/card-batches 开卡记录、…/card-batches/:id/codes 这批没兑换的完整卡密（reseller-cards.ts）
//   GET  …/:id/destroy-preview、POST …/:id/destroy（幂等 reseller_destroy）、POST …/:id/rotate（幂等 reseller_rotate）
// 演示账号缺省是 active 的分销商、总开关开着；名下三份固定 id 的分销订阅各演示一种退款情形（守卫 tests/mock-customer-reseller.test.ts）。
// 只在假后端里：POST /v1/__mock/reseller {enabled?, status?: '' | 'active' | 'suspended' | 'pending' | 'rejected'} 切开关与身份，切场景复原。

const DAY = 86400
const DAY_MS = DAY * 1000
const BATCH_MAX = 200
const LABEL_MAX = 16

type ItemState = 'pending' | 'live' | 'expired' | 'ended'

interface DestroyPreview {
  rule: 'flat_window' | 'prorated'
  refund: number
  activation_pending: boolean
  window_remaining_seconds: number | null
}

interface ResellerSub {
  id: string
  label: string
  planId: string
  priceId: string
  /** 待激活时 null */
  periodEnd: number | null
  permanent: boolean
  activationPending: boolean
  ended: boolean
  /** 订阅链接暂停（12-08） */
  pausedBy?: 'system' | 'reseller' | 'admin' | null
  token: string
  lastFetchedAt: string | null
  trafficUsed: number
  createdAt: string
  paid: number
  /** 挂靠账号邮箱；'' = 还没建 */
  account: string
  /** 挂靠账号口令；null = 客户已自己改密 */
  password: string | null
  /** 挂靠账号的登录 */
  sessions: { user_agent: string; created_at: string; last_seen_at: string }[]
  destroyedAt?: string
  /** 固定种子的预估；新开的按「待激活原数退回」或按用量 */
  preview?: DestroyPreview
}

interface Application {
  id: string
  contact: string
  channel: string
  expected_volume: string
  status: 'pending' | 'approved' | 'rejected'
  reject_reason: string
  created_at: string
  reviewed_at: string | null
}

interface ResellerState {
  enabled: boolean
  /** '' = 还不是分销商 */
  status: '' | 'active' | 'suspended'
  brand: string
  telegram: string
  customLines: string[]
  intro: string
  about: string
  cards: MockCard[]
  discountBP: number
  dailyLimit: number
  openedToday: number
  /** 下一个挂靠账号编号 */
  nextAccount: number
  /** 销毁退回流水（统计用） */
  refunds: { at: string; amount: number }[]
  application: Application | null
  subs: ResellerSub[]
}

// 演示账号的挂靠账号：demo-000001@example.com 起（真后端按分销商自己的邮箱拼）
const accountEmail = (n: number) => `demo-${String(n).padStart(6, '0')}@example.com`

const STD = '6f1c2a10-0000-4000-8000-000000000001'
const STD_MONTH = '6f1c2a10-0000-4000-8000-000000000011'
const FOREVER = '6f1c2a10-0000-4000-8000-000000000005'
const FOREVER_PRICE = '6f1c2a10-0000-4000-8000-000000000051'

function seed(): ResellerState {
  const now = mockNow()
  const iso = (t: number) => new Date(t).toISOString()
  const sub = (init: Partial<ResellerSub> & Pick<ResellerSub, 'id' | 'planId' | 'priceId'>): ResellerSub => ({
    label: '',
    periodEnd: null,
    permanent: false,
    activationPending: false,
    ended: false,
    token: newToken(),
    lastFetchedAt: null,
    trafficUsed: 0,
    createdAt: iso(now - 10 * DAY_MS),
    paid: 2400,
    account: '',
    password: null,
    sessions: [],
    ...init,
  })
  return {
    enabled: true,
    status: 'active',
    brand: '',
    telegram: '',
    customLines: [],
    intro: '',
    about: '',
    cards: [],
    discountBP: 2000,
    dailyLimit: 200,
    openedToday: 0,
    nextAccount: 4,
    refunds: [{ at: iso(now - 5 * DAY_MS), amount: 1200 }],
    application: {
      id: '0193a000-0000-7000-8000-00000000a001',
      contact: 'tg: @demo_shop',
      channel: '发卡网',
      expected_volume: '每月 50 份',
      status: 'approved',
      reject_reason: '',
      created_at: iso(now - 20 * DAY_MS),
      reviewed_at: iso(now - 19 * DAY_MS),
    },
    subs: [
      // 永久不限流量，激活第 3 天：全退，窗口还剩 4 天
      sub({
        id: '0193a000-0000-7000-8000-00000000d001', label: 'A20261130', planId: FOREVER, priceId: FOREVER_PRICE, permanent: true, account: accountEmail(1), password: 'k7Rm2xQp9WtA',
        sessions: [{ user_agent: 'Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) Safari/604.1', created_at: iso(now - 2 * DAY_MS), last_seen_at: iso(now - 30 * 60_000) }],
        lastFetchedAt: iso(now - 2 * 3600_000), trafficUsed: 12 * GIB, createdAt: iso(now - 3 * DAY_MS),
        preview: { rule: 'flat_window', refund: 2400, activation_pending: false, window_remaining_seconds: 4 * DAY },
      }),
      // 永久不限流量，激活已过 7 天：不退
      sub({
        id: '0193a000-0000-7000-8000-00000000d002', label: 'A20261118', planId: FOREVER, priceId: FOREVER_PRICE, permanent: true, account: accountEmail(2), password: null,
        lastFetchedAt: iso(now - 26 * 3600_000), trafficUsed: 88 * GIB, createdAt: iso(now - 15 * DAY_MS),
        preview: { rule: 'flat_window', refund: 0, activation_pending: false, window_remaining_seconds: 0 },
      }),
      // 30 天 200G，用掉一部分：按用量折算
      sub({
        id: '0193a000-0000-7000-8000-00000000d003', label: '', planId: STD, priceId: STD_MONTH, periodEnd: now + 18 * DAY_MS, account: accountEmail(3), password: 'Hs4nV8cJe2Lb',
        lastFetchedAt: iso(now - 40 * 60_000), trafficUsed: 63 * GIB, createdAt: iso(now - 12 * DAY_MS),
        preview: { rule: 'prorated', refund: 1376, activation_pending: false, window_remaining_seconds: null },
      }),
      // 还没被客户用过
      sub({ id: '0193a000-0000-7000-8000-00000000d004', label: 'B-0042', planId: STD, priceId: STD_MONTH, activationPending: true, createdAt: iso(now - 1 * DAY_MS) }),
      // 过期还能续
      sub({ id: '0193a000-0000-7000-8000-00000000d005', label: 'B-0007', planId: STD, priceId: STD_MONTH, periodEnd: now - 2 * DAY_MS, trafficUsed: 140 * GIB, lastFetchedAt: iso(now - 3 * DAY_MS), createdAt: iso(now - 33 * DAY_MS) }),
    ],
  }
}

const states = new WeakMap<CustomerState, ResellerState>()
function rs(userId: string): ResellerState {
  const base = customerState(userId)
  let s = states.get(base)
  if (!s) {
    s = seed()
    states.set(base, s)
  }
  return s
}

const PW_CHARS = 'abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789'
const randomPassword = () => Array.from({ length: 12 }, () => PW_CHARS[Math.floor(Math.random() * PW_CHARS.length)]).join('')

function stateOf(s: ResellerSub, now = mockNow()): ItemState {
  if (s.ended) return 'ended'
  if (s.activationPending) return 'pending'
  if (s.permanent || (s.periodEnd !== null && s.periodEnd > now)) return 'live'
  return 'expired'
}

function itemView(s: ResellerSub) {
  const plan = findPlan(s.planId)
  const st = stateOf(s)
  return {
    id: s.id,
    label: s.label,
    plan_id: s.planId,
    plan_name: plan?.name ?? '',
    state: st,
    period_end: st === 'pending' || s.permanent || s.periodEnd === null ? null : new Date(s.periodEnd).toISOString(),
    link: s.ended ? '' : linkUrl(s.token),
    last_fetched_at: s.lastFetchedAt,
    traffic_limit: plan?.trafficBytes ?? null,
    traffic_used: s.trafficUsed,
    created_at: s.createdAt,
    account_email: s.account,
    account_id: s.account ? accountId(s) : null,
    account_status: s.account ? 'active' : '',
    account_password: s.account ? s.password : null,
    paused_by: s.ended ? null : (s.pausedBy ?? null),
  }
}

/** 近 7 天不同来源数（假数据）：拉取过的大多 3 个，id 末位能被 5 整除的给 8 个，好看到「疑似分享」 */
const sources7d = (s: ResellerSub) => (!s.lastFetchedAt ? 0 : parseInt(s.id.slice(-1), 16) % 5 === 0 ? 8 : 3)

/** 挂靠账号的 id：由订阅 id 换个前缀（假后端里只用来展示） */
const accountId = (s: ResellerSub) => `0193b000${s.id.slice(8)}`

function linkAccounts(r: ResellerState, only?: readonly string[]): number {
  let n = 0
  for (const s of [...r.subs].reverse()) {
    if (s.account || s.ended || n >= BATCH_MAX || (only && !only.includes(s.id))) continue
    s.account = accountEmail(r.nextAccount++)
    s.password = randomPassword()
    n++
  }
  return n
}

const unlinkedOf = (r: ResellerState) => r.subs.filter((s) => !s.account && !s.ended).length

const unitPrice = (retail: number, bp: number) => Math.trunc((retail * (10000 - Math.min(Math.max(bp, 0), 9000))) / 10000)

const DISABLED = '分销暂未开放'
const NOT_RESELLER = '你还不是分销商，先提交申请'
const SUSPENDED = '你的分销资格已暂停，请联系客服'

class Refuse extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string,
    readonly fields?: Record<string, string>,
  ) {
    super(message)
  }
}
const refuseResult = (e: Refuse) => ({ status: e.status, body: { error: { code: e.code, message: e.message, ...(e.fields ? { fields: e.fields } : {}), request_id: randomUUID().slice(0, 8) } } })

function requireActive(r: ResellerState) {
  if (r.status === '') throw new Refuse(403, 'forbidden', NOT_RESELLER)
  if (r.status !== 'active') throw new Refuse(403, 'forbidden', SUSPENDED)
}

function ownSub(r: ResellerState, id: string | undefined): ResellerSub {
  const s = r.subs.find((x) => x.id === id)
  if (!s) throw new Refuse(404, 'not_found', '资源不存在或无权访问')
  return s
}

function previewOf(s: ResellerSub): DestroyPreview {
  if (s.preview) return s.preview
  if (s.activationPending) {
    const plan = findPlan(s.planId)
    const flat = plan?.kind === 'one_time' && s.permanent
    return { rule: flat ? 'flat_window' : 'prorated', refund: s.paid, activation_pending: true, window_remaining_seconds: flat ? 7 * DAY : null }
  }
  return { rule: 'prorated', refund: Math.trunc(s.paid / 2), activation_pending: false, window_remaining_seconds: null }
}

/** 写接口统一外壳：Refuse 转错误信封；4xx 前不改状态（幂等只重放 2xx） */
async function run(fn: () => { status: number; body?: unknown } | Promise<{ status: number; body?: unknown }>) {
  try {
    return await fn()
  } catch (e) {
    if (e instanceof Refuse) return refuseResult(e)
    throw e
  }
}

/** 读礼品卡的前置：登录、是分销商；不过时已回错误，返回 null */
async function cardOwner(ctx: MockContext): Promise<{ cards: MockCard[] } | null> {
  if (!(await gate(ctx))) return null
  const r = rs(ctx.user.userId)
  if (r.status === '') return (ctx.fail(403, 'forbidden', NOT_RESELLER), null)
  return r
}

/** 批量开分销订阅（开通与开礼品卡共用，同 Go 的 OpenResellerBatch）：校验、扣余额、补挂靠账号；不合格抛 Refuse */
function openBatch(userId: string, body: Record<string, unknown>, note: (n: number) => string) {
  const r = rs(userId)
  const state = customerState(userId)
  requireActive(r)
  if (!isUuid(body.plan_id) || !isUuid(body.price_id)) throw new Refuse(422, 'validation_failed', '请求参数校验未通过', { price_id: '请选择套餐与时长' })
  const count = body.count
  if (typeof count !== 'number' || !Number.isInteger(count) || count < 1 || count > BATCH_MAX) {
    throw new Refuse(422, 'validation_failed', '请求参数校验未通过', { count: `一次开 1–${BATCH_MAX} 份` })
  }
  if (!r.enabled) throw new Refuse(403, 'forbidden', DISABLED)
  const labels = (Array.isArray(body.labels) ? body.labels : []).slice(0, count).map((l) => (typeof l === 'string' ? l.trim() : ''))
  const long = labels.findIndex((l) => [...l].length > LABEL_MAX)
  if (long >= 0) throw new Refuse(422, 'validation_failed', '请求参数校验未通过', { labels: `第 ${long + 1} 份的备注不合格（最多 ${LABEL_MAX} 个字）` })
  if (r.openedToday + count > r.dailyLimit) throw new Refuse(409, 'conflict', `每天最多开 ${r.dailyLimit} 份，今天还能开 ${Math.max(r.dailyLimit - r.openedToday, 0)} 份`)
  const plan = PLANS.find((p) => p.id === body.plan_id)
  const price = plan && findPrice(plan, body.price_id)
  if (!plan || !price || !plan.allowNew) throw new Refuse(404, 'not_found', '资源不存在或无权访问')
  const unit = unitPrice(price.unit_amount, r.discountBP)
  const total = unit * count
  if (state.balance < total) throw new Refuse(409, 'conflict', '余额不够，请先充值')
  const now = mockDate().toISOString()
  const ids: string[] = []
  for (let i = 0; i < count; i++) {
    const id = randomUUID()
    ids.push(id)
    r.subs.unshift({
      id, label: labels[i] ?? '', planId: plan.id, priceId: price.id, periodEnd: null,
      permanent: price.billing_interval === 'one_time' && price.validity_days === null,
      activationPending: true, ended: false, token: newToken(), lastFetchedAt: null, trafficUsed: 0, createdAt: now, paid: unit, account: '', password: null, sessions: [],
    })
  }
  r.openedToday += count
  linkAccounts(r, ids)
  moveBalance(state, 'balance_hold', -total, note(count))
  return { ids, unit, total, plan, count }
}

export const reseller: MockModule = {
  routes: {
    'GET /v1/me/reseller': async (ctx) => {
      if (!(await gate(ctx))) return
      const r = rs(ctx.user.userId)
      const isReseller = r.status !== ''
      const counts = { pending: 0, live: 0, expired: 0, ended: 0, unlinked: 0 }
      if (isReseller) for (const s of r.subs) counts[stateOf(s)]++
      if (isReseller) counts.unlinked = unlinkedOf(r)
      ctx.send(200, {
        enabled: r.enabled,
        application: r.application,
        status: r.status,
        brand_name: isReseller ? r.brand : '',
        telegram_url: isReseller ? r.telegram : '',
        custom_lines: isReseller ? r.customLines : [],
        intro: isReseller ? r.intro : '',
        about: isReseller ? r.about : '',
        discount_bp: r.discountBP,
        daily_limit: r.dailyLimit,
        balance: isReseller ? customerState(ctx.user.userId).balance : 0,
        counts,
      })
    },

    'POST /v1/me/reseller/apply': async (ctx) => {
      const body = await readStrict(ctx, ['contact', 'channel', 'expected_volume'])
      if (!body) return
      const r = rs(ctx.user.userId)
      const str = (v: unknown) => (typeof v === 'string' ? v.trim() : '')
      const contact = str(body.contact)
      const channel = str(body.channel)
      const volume = str(body.expected_volume)
      const fields: Record<string, string> = {}
      if ([...contact].length < 1 || [...contact].length > 100) fields.contact = '联系方式要填 1–100 个字'
      if ([...channel].length > 500) fields.channel = '销售渠道最多 500 个字'
      if ([...volume].length > 100) fields.expected_volume = '预计销量最多 100 个字'
      if (Object.keys(fields).length > 0) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', fields)
      if (!r.enabled) return ctx.fail(403, 'forbidden', DISABLED)
      if (r.status !== '') return ctx.fail(409, 'conflict', '你已经是分销商了')
      if (r.application?.status === 'pending') return ctx.fail(409, 'conflict', '你的申请还在审核中，请耐心等待')
      r.application = { id: randomUUID(), contact, channel, expected_volume: volume, status: 'pending', reject_reason: '', created_at: mockDate().toISOString(), reviewed_at: null }
      ctx.send(201, r.application)
    },

    'POST /v1/me/reseller/brand': async (ctx) => {
      const body = await readStrict(ctx, ['brand_name'])
      if (!body) return
      const r = rs(ctx.user.userId)
      const brand = typeof body.brand_name === 'string' ? body.brand_name.trim() : ''
      if ([...brand].length > 40) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { brand_name: '品牌名最多 40 个字' })
      if (r.status === '') return ctx.fail(403, 'forbidden', NOT_RESELLER)
      r.brand = brand
      ctx.send(204)
    },

    'POST /v1/me/reseller/telegram': async (ctx) => {
      const body = await readStrict(ctx, ['telegram_url'])
      if (!body) return
      const r = rs(ctx.user.userId)
      const link = normalizeTelegram(typeof body.telegram_url === 'string' ? body.telegram_url : '')
      if (link === null) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { telegram_url: '要填 https://t.me/ 开头的群链接，最多 200 个字符' })
      if (r.status === '') return ctx.fail(403, 'forbidden', NOT_RESELLER)
      // 暂停中不能改（同 Go：后台可能刚清掉一条不合适的）
      if (r.status !== 'active') return ctx.fail(403, 'forbidden', SUSPENDED)
      r.telegram = link
      ctx.send(204)
    },

    'POST /v1/me/reseller/custom-lines': async (ctx) => {
      const body = await readStrict(ctx, ['lines'])
      if (!body) return
      const r = rs(ctx.user.userId)
      const checked = customLinesCheck(body.lines ?? [])
      if (checked === null) return ctx.fail(400, 'bad_request', '字段 "lines" 类型不正确')
      if ('problem' in checked) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { lines: checked.problem })
      if (r.status === '') return ctx.fail(403, 'forbidden', NOT_RESELLER)
      if (r.status !== 'active') return ctx.fail(403, 'forbidden', SUSPENDED)
      r.customLines = checked.lines
      ctx.send(204)
    },

    'POST /v1/me/reseller/intro': async (ctx) => {
      const body = await readStrict(ctx, ['intro', 'about'])
      if (!body) return
      const r = rs(ctx.user.userId)
      const intro = typeof body.intro === 'string' ? body.intro.trim() : ''
      const about = typeof body.about === 'string' ? body.about.trim() : ''
      const fields: Record<string, string> = {}
      if ([...intro].length > 30 || /[\r\n]/.test(intro)) fields.intro = '简介一行、最多 30 个字'
      if ([...about].length > 500) fields.about = '介绍最多 500 个字'
      if (Object.keys(fields).length > 0) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', fields)
      if (r.status === '') return ctx.fail(403, 'forbidden', NOT_RESELLER)
      if (r.status !== 'active') return ctx.fail(403, 'forbidden', SUSPENDED)
      r.intro = intro
      r.about = about
      ctx.send(204)
    },

    ...cardRoutes({
      owner: cardOwner,
      open: async (ctx, body) => {
        try {
          return openBatch(ctx.user.userId, body, (n) => `分销开礼品卡 ${n} 张`)
        } catch (e) {
          if (e instanceof Refuse) return refuseResult(e)
          throw e
        }
      },
      cards: (ctx) => rs(ctx.user.userId).cards,
      subView: (ctx, id) => {
        const sub = rs(ctx.user.userId).subs.find((x) => x.id === id)
        return sub ? itemView(sub) : null
      },
    }),

    'GET /v1/me/reseller/plans-owned': async (ctx) => {
      if (!(await gate(ctx))) return
      const r = rs(ctx.user.userId)
      if (r.status === '') return ctx.fail(403, 'forbidden', NOT_RESELLER)
      const ids = [...new Set(r.subs.map((s) => s.planId))]
      ctx.send(200, ids.map((id) => findPlan(id)).filter((p) => p).map((p) => ({ id: p!.id, name: p!.name, kind: p!.kind })))
    },

    'GET /v1/me/reseller/subscriptions': async (ctx) => {
      if (!(await gate(ctx))) return
      const r = rs(ctx.user.userId)
      if (r.status === '') return ctx.fail(403, 'forbidden', NOT_RESELLER)
      const state = ctx.query.get('state') ?? ''
      if (state && !['pending', 'live', 'expired', 'ended', 'paused'].includes(state)) {
        return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { state: '状态只能是 pending、live、expired、ended、paused' })
      }
      const q = (ctx.query.get('q') ?? '').trim()
      const limit = Math.min(Math.max(Number(ctx.query.get('limit') ?? 50) || 50, 1), 500)
      const offset = Math.max(Number(ctx.query.get('offset') ?? 0) || 0, 0)
      const sort = ctx.query.get('sort') ?? ''
      const expiry = ctx.query.get('expiry') ?? ''
      if ((sort && !['new', 'expire', 'traffic'].includes(sort)) || (expiry && !['3', '7', '30', 'permanent'].includes(expiry))) {
        return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { filter: '筛选条件无效' })
      }
      const noAccount = ctx.query.get('account') === 'none'
      const shared = ctx.query.get('shared') === '1'
      const now = mockNow()
      const soon = (s: ResellerSub) =>
        expiry !== '3' && expiry !== '7' && expiry !== '30'
          ? true
          : stateOf(s) === 'live' && !s.permanent && s.periodEnd !== null && s.periodEnd > now && s.periodEnd <= now + Number(expiry) * 86400000
      const hits = r.subs.filter(
        (s) =>
          (!state || (state === 'paused' ? !s.ended && !!s.pausedBy : stateOf(s) === state)) &&
          (!q || s.label.includes(q) || s.account.includes(q) || (!s.ended && linkUrl(s.token).endsWith(q.split('/').pop() ?? q))) &&
          soon(s) &&
          (expiry !== 'permanent' || s.permanent) &&
          (!noAccount || !s.account) &&
          (!shared || sources7d(s) > 5),
      )
      // r.subs 本来就是新开的在前；快到期：有期末的按期末升序，待激活、永久、停用的排最后；流量多：用量降序
      const endKey = (s: ResellerSub) => (stateOf(s) === 'pending' || s.permanent || s.ended || s.periodEnd === null ? Infinity : s.periodEnd)
      if (sort === 'expire') hits.sort((a, b) => endKey(a) - endKey(b))
      else if (sort === 'traffic') hits.sort((a, b) => (b.trafficUsed ?? 0) - (a.trafficUsed ?? 0))
      ctx.send(200, { items: hits.slice(offset, offset + limit).map(itemView), total: hits.length })
    },

    // 暂停 / 恢复订阅链接（12-08）：停用的不行；平台停的分销商恢复不了
    'POST /v1/me/reseller/subscriptions/:id/pause': async (ctx) => {
      if (!(await gate(ctx))) return
      const s = rs(ctx.user.userId).subs.find((x) => x.id === ctx.params.id)
      if (!s || s.ended) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      if (s.pausedBy) return ctx.fail(409, 'conflict', '这份订阅已经是暂停状态')
      s.pausedBy = 'reseller'
      ctx.send(204)
    },
    'POST /v1/me/reseller/subscriptions/:id/resume': async (ctx) => {
      if (!(await gate(ctx))) return
      const s = rs(ctx.user.userId).subs.find((x) => x.id === ctx.params.id)
      if (!s || s.ended) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      if (s.pausedBy !== 'system' && s.pausedBy !== 'reseller') return ctx.fail(409, 'conflict', '这份订阅不是暂停状态，或由平台暂停')
      s.pausedBy = null
      ctx.send(204)
    },

    'GET /v1/me/reseller/subscriptions/:id/usage': async (ctx) => {
      if (!(await gate(ctx))) return
      const r = rs(ctx.user.userId)
      const s = r.subs.find((x) => x.id === ctx.params.id)
      if (r.status === '' || !s) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      const plan = findPlan(s.planId)
      const today = mockDate().toISOString().slice(0, 10)
      const days = s.lastFetchedAt
        ? Array.from({ length: s.activationPending ? 0 : 6 }, (_, i) => {
            const d = new Date(mockNow() - (5 - i) * DAY_MS)
            return { day: d.toISOString().slice(0, 10), count: 3 + i, first: d.toISOString(), last: d.toISOString() }
          })
        : []
      ctx.send(200, {
        online: s.activationPending || stateOf(s) !== 'live' ? 0 : 1,
        limit: plan?.max_devices ?? null,
        first_use: s.activationPending ? null : s.createdAt,
        last_pull: s.lastFetchedAt,
        today,
        days,
      })
    },

    'GET /v1/me/reseller/subscriptions/:id/detail': async (ctx) => {
      if (!(await gate(ctx))) return
      const r = rs(ctx.user.userId)
      const s = r.subs.find((x) => x.id === ctx.params.id)
      if (r.status === '' || !s) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      const plan = findPlan(s.planId)
      const days = s.lastFetchedAt && !s.activationPending
        ? Array.from({ length: 6 }, (_, i) => {
            const d = new Date(mockNow() - (5 - i) * DAY_MS)
            return { day: d.toISOString().slice(0, 10), count: 3 + i, first: d.toISOString(), last: d.toISOString() }
          })
        : []
      const uas = ['clash-verge', 'sing-box', 'shadowrocket']
      const fetches = s.lastFetchedAt
        ? Array.from({ length: 8 }, (_, i) => ({
            at: new Date(Date.parse(s.lastFetchedAt!) - i * 5 * 3600_000).toISOString(),
            ip: `203.0.${113 + (i % 3)}.*`,
            ua_family: uas[i % 3]!,
            ok: i !== 5,
          }))
        : []
      ctx.send(200, {
        usage: {
          online: s.activationPending || stateOf(s) !== 'live' ? 0 : 1,
          limit: plan?.max_devices ?? null,
          first_use: s.activationPending ? null : s.createdAt,
          last_pull: s.lastFetchedAt,
          today: mockDate().toISOString().slice(0, 10),
          days,
        },
        account: s.account
          ? { id: accountId(s), email: s.account, status: 'active', last_login_at: s.sessions[0]?.created_at ?? null, password: s.password, sessions: s.sessions }
          : null,
        fetches,
        sources_7d: sources7d(s),
      })
    },

    'POST /v1/me/reseller/subscriptions/:id/password': async (ctx) => {
      const body = await readStrict(ctx, ['password'])
      if (!body) return
      const res = await run(() => {
        const r = rs(ctx.user.userId)
        requireActive(r)
        const s = ownSub(r, ctx.params.id)
        if (!s.account) throw new Refuse(409, 'conflict', '这份订阅还没有客户账号')
        // 照 Go identity 的 setResellerAccountPassword：空的重新随机，填了的按登录口令规则（validatePassword，非管理员）校验，不去首尾空白
        const pw = typeof body.password === 'string' ? body.password : ''
        const problem = pw === '' ? null : passwordProblem(pw)
        if (problem) throw new Refuse(422, 'validation_failed', '请求参数校验未通过', { password: problem })
        s.password = pw || randomPassword()
        s.sessions = []
        return { status: 200, body: { password: s.password } }
      })
      ctx.send(res.status, res.body)
    },

    'POST /v1/me/reseller/subscriptions/:id/sessions/revoke': async (ctx) => {
      const res = await run(() => {
        const r = rs(ctx.user.userId)
        requireActive(r)
        const s = ownSub(r, ctx.params.id)
        if (!s.account) throw new Refuse(409, 'conflict', '这份订阅还没有客户账号')
        s.sessions = []
        return { status: 204 }
      })
      ctx.send(res.status, res.body)
    },

    'GET /v1/me/linked-subscription': async (ctx) => {
      if (!(await gate(ctx))) return
      ctx.send(200, { subscription: null })
    },

    'POST /v1/me/reseller/open': (ctx) =>
      ctx.idempotent('reseller_open', async () => {
        const body = await ctx.body()
        if (!body) return { status: 400, body: { error: { code: 'bad_request', message: '请求体不是合法的 JSON 对象' } } }
        return run(() => {
          const { ids, unit, total } = openBatch(ctx.user.userId, body, (n) => `分销开通 ${n} 份`)
          return { status: 201, body: { subscription_ids: ids, unit_price: unit, total } }
        })
      }),

    'POST /v1/me/reseller/renew': (ctx) =>
      ctx.idempotent('reseller_renew', async () => {
        const body = await ctx.body()
        if (!body) return { status: 400, body: { error: { code: 'bad_request', message: '请求体不是合法的 JSON 对象' } } }
        return run(() => {
          const r = rs(ctx.user.userId)
          const state = customerState(ctx.user.userId)
          requireActive(r)
          if (!r.enabled) throw new Refuse(403, 'forbidden', DISABLED)
          const ids = (Array.isArray(body.subscription_ids) ? body.subscription_ids : []).filter((x): x is string => typeof x === 'string')
          const links = (Array.isArray(body.links) ? body.links : []).map((l) => (typeof l === 'string' ? l.trim() : '')).filter((l) => l !== '')
          const unknown: string[] = []
          for (const l of links) {
            const s = r.subs.find((x) => !x.ended && (linkUrl(x.token) === l || x.token === l))
            if (s) ids.push(s.id)
            else unknown.push(l)
          }
          if (unknown.length > 0) {
            const tails = unknown.slice(0, 3).map((l) => (l.length > 8 ? `…${l.slice(-8)}` : l))
            throw new Refuse(422, 'validation_failed', '请求参数校验未通过', {
              links: `有 ${unknown.length} 条链接认不出来（不是你的分销订阅，或已换过链接、已销毁）：${tails.join('、')}${unknown.length > 3 ? ' 等' : ''}`,
            })
          }
          const uniq = [...new Set(ids)]
          if (uniq.length < 1 || uniq.length > BATCH_MAX) throw new Refuse(422, 'validation_failed', '请求参数校验未通过', { subscription_ids: `一次续 1–${BATCH_MAX} 份` })
          const subs = uniq.map((id) => ownSub(r, id))
          let total = 0
          for (const s of subs) {
            const plan = findPlan(s.planId)!
            if (s.ended) throw new Refuse(409, 'conflict', '这份订阅已经停用，不能续费')
            if (plan.kind === 'one_time') throw new Refuse(409, 'conflict', '一次性套餐不能续费')
            total += unitPrice(findPrice(plan, s.priceId)!.unit_amount, r.discountBP)
          }
          if (state.balance < total) throw new Refuse(409, 'conflict', '余额不够，请先充值')
          const now = mockNow()
          for (const s of subs) {
            const base = s.periodEnd !== null && s.periodEnd > now ? s.periodEnd : now
            if (!s.activationPending) s.periodEnd = base + 30 * DAY_MS
          }
          moveBalance(state, 'balance_hold', -total, `分销续费 ${subs.length} 份`)
          return { status: 200, body: { count: subs.length, total } }
        })
      }),

    'GET /v1/me/reseller/subscriptions/:id/destroy-preview': async (ctx) => {
      if (!(await gate(ctx))) return
      const r = rs(ctx.user.userId)
      try {
        requireActive(r)
        const s = ownSub(r, ctx.params.id)
        if (s.ended) throw new Refuse(409, 'conflict', '已经终止过了')
        ctx.send(200, previewOf(s))
      } catch (e) {
        if (!(e instanceof Refuse)) throw e
        ctx.fail(e.status, e.code, e.message, e.fields)
      }
    },

    'POST /v1/me/reseller/subscriptions/:id/destroy': (ctx) =>
      ctx.idempotent('reseller_destroy', () =>
        run(() => {
          const r = rs(ctx.user.userId)
          requireActive(r)
          const s = ownSub(r, ctx.params.id)
          if (s.ended) throw new Refuse(409, 'conflict', '已经终止过了')
          const refund = previewOf(s).refund
          s.ended = true
          s.destroyedAt = mockDate().toISOString()
          if (refund > 0) r.refunds.push({ at: mockDate().toISOString(), amount: refund })
          if (refund > 0) moveBalance(customerState(ctx.user.userId), 'reseller_refund', refund, '分销销毁退回')
          return { status: 200, body: { refund } }
        }),
      ),

    'POST /v1/me/reseller/subscriptions/:id/rotate': (ctx) =>
      ctx.idempotent('reseller_rotate', () =>
        run(() => {
          const r = rs(ctx.user.userId)
          requireActive(r)
          const s = ownSub(r, ctx.params.id)
          const st = stateOf(s)
          if (st !== 'live' && st !== 'pending') throw new Refuse(409, 'conflict', '订阅已过期，续费后再换链接')
          s.token = newToken()
          return { status: 200, body: { link: linkUrl(s.token) } }
        }),
      ),

    'GET /v1/me/reseller/stats': async (ctx) => {
      if (!(await gate(ctx))) return
      const r = rs(ctx.user.userId)
      if (r.status === '') return ctx.fail(403, 'forbidden', NOT_RESELLER)
      const zero = () => ({ opened: 0, renewed: 0, spent: 0, refunded: 0, destroyed: 0 })
      const today = mockDate()
      today.setHours(0, 0, 0, 0)
      const key = (d: Date) => `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`
      const days = Array.from({ length: 30 }, (_, i) => ({ date: key(new Date(today.getTime() - (29 - i) * DAY_MS)), ...zero() }))
      const byDay = new Map(days.map((d) => [d.date, d]))
      const out = { today: zero(), week: zero(), month: zero(), all: zero() }
      const add = (at: string, f: (t: ReturnType<typeof zero>) => void) => {
        const d = new Date(at)
        d.setHours(0, 0, 0, 0)
        f(out.all)
        if (d.getFullYear() === today.getFullYear() && d.getMonth() === today.getMonth()) f(out.month)
        if (today.getTime() - d.getTime() < 7 * DAY_MS) f(out.week)
        if (d.getTime() === today.getTime()) f(out.today)
        const row = byDay.get(key(d))
        if (row) f(row)
      }
      for (const s of r.subs) add(s.createdAt, (t) => ((t.opened += 1), (t.spent += s.paid)))
      for (const f of r.refunds) add(f.at, (t) => (t.refunded += f.amount))
      for (const s of r.subs) if (s.destroyedAt) add(s.destroyedAt, (t) => (t.destroyed += 1))
      ctx.send(200, { ...out, days })
    },

    'POST /v1/me/reseller/accounts': (ctx) =>
      run(() => {
        const r = rs(ctx.user.userId)
        requireActive(r)
        const created = linkAccounts(r)
        return { status: 200, body: { created, remaining: unlinkedOf(r) } }
      }).then((res) => ctx.send(res.status, res.body)),

    // 只在假后端里：切分销总开关与演示账号的分销身份（'pending' / 'rejected' 是「还不是分销商、申请待审 / 被驳回」）
    'POST /v1/__mock/reseller': async (ctx) => {
      const body = await readStrict(ctx, ['enabled', 'status'])
      if (!body) return
      const r = rs(ctx.user.userId)
      if (body.enabled !== undefined) {
        if (typeof body.enabled !== 'boolean') return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { enabled: '必须是布尔值' })
        r.enabled = body.enabled
      }
      if (body.status !== undefined) {
        const st = body.status
        if (st !== '' && st !== 'active' && st !== 'suspended' && st !== 'pending' && st !== 'rejected' && st !== 'none') {
          return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { status: '只能是 active / suspended / pending / rejected / none' })
        }
        const now = mockDate().toISOString()
        if (st === 'active' || st === 'suspended') r.status = st
        else {
          r.status = ''
          r.application =
            st === 'pending' || st === 'rejected'
              ? { id: randomUUID(), contact: 'tg: @demo_shop', channel: '', expected_volume: '', status: st, reject_reason: st === 'rejected' ? '请补充销售渠道' : '', created_at: now, reviewed_at: st === 'rejected' ? now : null }
              : null
        }
      }
      ctx.send(200, { enabled: r.enabled, status: r.status })
    },
  },
}

// normalizeTelegram 同 Go 的 tglink.Normalize：空串 = 不显示；只收 https://t.me/… 或 https://telegram.me/…，不合法回 null
function normalizeTelegram(raw: string): string | null {
  const v = raw.trim()
  if (v === '') return ''
  if (v.length > 200) return null
  const [, rawHost, path] = /^https:\/\/([^/?#@:]+)\/([A-Za-z0-9_+/-]+)$/.exec(v) ?? []
  if (rawHost === undefined || path === undefined) return null
  const host = rawHost.toLowerCase()
  if (host !== 't.me' && host !== 'telegram.me') return null
  return `https://${host}/${path}`
}
