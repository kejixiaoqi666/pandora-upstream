import { randomBytes, randomUUID } from 'node:crypto'
import type { AnonContext, MockModule, MockResult } from '../types.ts'
import { readStrict } from './billing.ts'
import { findPlan, PAY_METHODS, PLANS, type CatalogPlan, type CatalogPrice } from './catalog.ts'
import { surchargeOf } from './checkout.ts'
import { gate, linkUrl, newToken } from './fixtures.ts'
import { addShopEarning } from './referral.ts'
import { linkAccounts, requireActive, Refuse, rs, run, setStorefrontReleased, unitPrice, type ResellerState } from './reseller.ts'
import { onScenarioChange } from './scenario.ts'
import { mockDate, mockNow } from '../clock.ts'
import { seedId } from '../ids.ts'

// 分销分站（契约「分销分站」；Go reseller handler 的 storefront）。形状、错误码、文案照契约：
//   分销中心（要登录）：GET/PUT /v1/me/reseller/storefront、GET /v1/me/reseller/storefront/orders；总览的 storefront_released 由这里登记
//   公开（匿名）：GET /v1/shop、POST /v1/shop/renew/lookup、GET /v1/shop/pay-methods、POST /v1/shop/orders（要 Idempotency-Key）、
//                POST /v1/shop/orders/:id/pay、POST /v1/shop/orders/:id（查单，refresh 先向渠道查）
//   只在假后端里：GET /v1/__mock/shop-cashier?order=（假收银台）、…/complete（付款成功并开通）、…/lost-callback（付了但回调丢了，
//                要等「我已付款」refresh 才开通）；POST /v1/__mock/storefront {released?} 切发布开关
// 匿名接口拿不到分销商会话：分站编号 → 分销商的表在模块里，演示账号的分站 k3f9q2xa 一开始就开着；地址里没有 s 时
// 当作在演示分站的自有域名上（这时查单才给 import_url）。开发期页面在用户端 vite 的 /shop/shop.html?s=k3f9q2xa。

const DEMO_CODE = 'k3f9q2xa'
const DEMO_USER = seedId('user:user@example.test')
const SHOP_HOST = 'https://rsub.example.test'
const OWN_DOMAIN = 'https://shop.example.test'
const AMOUNT_MAX = 1_000_000
const TITLE_MAX = 40
const ORDER_TTL_MS = 15 * 60_000
const NOT_FOUND = '没找到这份订阅，请检查链接是否完整'
const GONE = '这个套餐暂时不能买了，请刷新页面'

interface Storefront {
  released: boolean
  enabled: boolean
  code: string
  title: string
  /** price_id → 分站售价（分） */
  prices: Map<string, number>
}

interface ShopOrder {
  id: string
  token: string
  userId: string
  /** 下单时地址里的 s（回跳地址照它拼） */
  s: string
  orderNo: string
  kind: 'new' | 'renewal'
  planId: string
  priceId: string
  amount: number
  cost: number
  /** 续费的那份订阅 */
  subId: string | null
  status: 'pending' | 'paid' | 'fulfilled' | 'cancelled' | 'expired'
  createdAt: string
  paidAt: string | null
  expiresAt: number
  /** 假收银台点了「回调丢失」：钱付了、等查单 */
  channelPaid: boolean
}

const STD = PLANS[0]!
const PRO = PLANS[1]!
const FOREVER = PLANS.find((p) => p.id === '6f1c2a10-0000-4000-8000-000000000005')!

const codes = new Map<string, string>()
const orders = new Map<string, ShopOrder>()
const keys = new Map<string, { fingerprint: string; result: MockResult }>()
const fronts = new WeakMap<ResellerState, Storefront>()
let seq = 4200

function reset() {
  codes.clear()
  orders.clear()
  keys.clear()
  codes.set(DEMO_CODE, DEMO_USER)
}
reset()
onScenarioChange(reset)

function frontOf(r: ResellerState): Storefront {
  let f = fronts.get(r)
  if (!f) {
    const demo = r.userId === DEMO_USER
    // 演示分站：标准版三档、专业版两档、永久版一档上架（8 折拿货）
    const priced: [CatalogPrice, number][] = demo
      ? [[STD.prices[0]!, 3500], [STD.prices[1]!, 9500], [STD.prices[3]!, 34900], [PRO.prices[0]!, 6900], [PRO.prices[2]!, 66900], [FOREVER.prices[0]!, 12900]]
      : []
    f = { released: true, enabled: demo, code: demo ? DEMO_CODE : '', title: demo ? '小蓝加速' : '', prices: new Map(priced.map(([p, a]) => [p.id, a])) }
    fronts.set(r, f)
    if (demo) seedOrders(r, f)
  }
  return f
}

setStorefrontReleased((r) => r.status !== '' && frontOf(r).released)

const urlOf = (f: Storefront) => (f.code ? `${SHOP_HOST}/shop?s=${f.code}` : '')
const sellable = (plan: CatalogPlan) => plan.allowNew
const priceOf = (planId: string, priceId: string) => findPlan(planId)?.prices.find((p) => p.id === priceId)
const costOf = (r: ResellerState, p: CatalogPrice) => unitPrice(p.unit_amount, r.discountBP)

function itemsOf(r: ResellerState, f: Storefront) {
  return PLANS.filter(sellable).flatMap((plan) =>
    plan.prices.map((p) => ({
      plan_id: plan.id, plan_name: plan.name, kind: plan.kind, price_id: p.id, interval: p.billing_interval, interval_count: p.interval_count,
      validity_days: p.validity_days, list_amount: p.unit_amount, cost: costOf(r, p), amount: f.prices.get(p.id) ?? null,
    })),
  )
}

const viewOf = (r: ResellerState, f: Storefront) => ({ enabled: f.enabled, code: f.code, title: f.title, url: urlOf(f), items: itemsOf(r, f) })

/** 分站上卖的价格档（只列标了价、主站还在卖、不低于拿货价的） */
const shopPrice = (r: ResellerState, f: Storefront, p: CatalogPrice) => {
  const amount = f.prices.get(p.id)
  return amount === undefined || amount < costOf(r, p) ? null : { price_id: p.id, interval: p.billing_interval, interval_count: p.interval_count, validity_days: p.validity_days, amount }
}
const plansOf = (r: ResellerState, f: Storefront, only?: CatalogPlan) =>
  (only ? [only] : PLANS.filter(sellable)).flatMap((plan) => {
    const prices = plan.prices.flatMap((p) => shopPrice(r, f, p) ?? [])
    return prices.length ? [{ plan_id: plan.id, name: plan.name, kind: plan.kind, traffic_bytes: plan.trafficBytes, device_limit: plan.max_devices, prices }] : []
  })

/** 地址里的 s → 分销商与分站；关着、暂停、开关没开都当不存在。没有 s 当作在演示分站的自有域名上 */
function resolve(s: unknown): { r: ResellerState; f: Storefront; own: boolean } | null {
  const code = typeof s === 'string' && s !== '' ? s : DEMO_CODE
  const userId = codes.get(code)
  if (!userId) return null
  const r = rs(userId)
  const f = frontOf(r)
  if (!f.enabled || !f.released || !r.enabled || r.status !== 'active' || f.code !== code) return null
  return { r, f, own: typeof s !== 'string' || s === '' }
}

const findSub = (r: ResellerState, link: unknown) => {
  const l = typeof link === 'string' ? link.trim() : ''
  return l ? r.subs.find((x) => !x.ended && (linkUrl(x.token) === l || x.token === l)) : undefined
}
const subEnd = (sub: ResellerState['subs'][number]) => (sub.activationPending || sub.permanent || sub.periodEnd === null ? null : new Date(sub.periodEnd).toISOString())

function sweep(o: ShopOrder) {
  if (o.status === 'pending' && o.expiresAt <= mockNow() && !o.channelPaid) o.status = 'expired'
}

/** 付款到账：新买开一份分销订阅（待激活），续费顺延；利润记进分销商的佣金（分站收益） */
function fulfill(o: ShopOrder) {
  if (o.status !== 'pending') return
  const r = rs(o.userId)
  const price = priceOf(o.planId, o.priceId)!
  const at = mockDate().toISOString()
  o.paidAt = at
  if (o.kind === 'renewal') {
    const sub = r.subs.find((x) => x.id === o.subId)
    if (sub && !sub.activationPending && !sub.permanent) {
      const from = new Date(Math.max(sub.periodEnd ?? 0, mockNow()))
      if (price.billing_interval === 'year') from.setFullYear(from.getFullYear() + price.interval_count)
      else from.setMonth(from.getMonth() + price.interval_count)
      sub.periodEnd = from.getTime()
    }
  } else {
    const id = randomUUID()
    r.subs.unshift({
      id, label: '', planId: o.planId, priceId: o.priceId, periodEnd: null, permanent: price.billing_interval === 'one_time' && price.validity_days === null,
      activationPending: true, ended: false, token: newToken(), lastFetchedAt: null, trafficUsed: 0, createdAt: at, paid: o.cost, account: '', password: null, sessions: [],
    })
    linkAccounts(r, [id])
    o.subId = id
  }
  o.status = 'fulfilled'
  addShopEarning(o.userId, o.amount - o.cost, o.orderNo)
}

function orderView(o: ShopOrder, own: boolean) {
  const sub = o.status === 'fulfilled' ? rs(o.userId).subs.find((x) => x.id === o.subId) : undefined
  return {
    order_no: o.orderNo, kind: o.kind, plan_name: findPlan(o.planId)?.name ?? '', amount: o.amount, status: o.status, expires_at: new Date(o.expiresAt).toISOString(),
    // 同 Go：续费单不回链接（也就没有导入地址），只回续上的结果
    subscription: sub ? { link: o.kind === 'renewal' ? '' : linkUrl(sub.token), import_url: own && o.kind !== 'renewal' ? `${OWN_DOMAIN}/import` : '', expires_at: subEnd(sub), activation_pending: sub.activationPending } : null,
  }
}

function newOrder(r: ResellerState, init: Pick<ShopOrder, 's' | 'kind' | 'planId' | 'priceId' | 'amount' | 'cost' | 'subId'>, ageMs = 0): ShopOrder {
  const created = mockNow() - ageMs
  const o: ShopOrder = {
    ...init, id: randomUUID(), token: randomBytes(32).toString('hex'), userId: r.userId, orderNo: `SF-2${seq++}`, status: 'pending',
    createdAt: new Date(created).toISOString(), paidAt: null, expiresAt: created + ORDER_TTL_MS, channelPaid: false,
  }
  orders.set(o.id, o)
  return o
}

/** 演示分站的几张历史单：开通了一张新买、一张续费，另有一张过期没付的 */
function seedOrders(r: ResellerState, f: Storefront) {
  const std = STD.prices[0]!
  const mk = (kind: ShopOrder['kind'], p: CatalogPrice, plan: CatalogPlan, ageH: number, done: boolean, subId: string | null = null) => {
    const o = newOrder(r, { s: f.code, kind, planId: plan.id, priceId: p.id, amount: f.prices.get(p.id)!, cost: costOf(r, p), subId }, ageH * 3600_000)
    if (done) {
      o.status = 'fulfilled'
      o.paidAt = new Date(mockNow() - ageH * 3600_000 + 60_000).toISOString()
      o.subId ??= r.subs[0]?.id ?? null
    } else o.status = 'expired'
  }
  mk('new', PRO.prices[0]!, PRO, 60, false)
  mk('renewal', std, STD, 30, true, r.subs.find((s) => s.priceId === std.id)?.id ?? null)
  mk('new', std, STD, 5, true)
}

const fail = (status: number, code: string, message: string, fields?: Record<string, string>): MockResult => ({
  status, body: { error: { code, message, ...(fields ? { fields } : {}), request_id: randomUUID().slice(0, 8) } },
})

/** 匿名下单的幂等（同 Go 中间件：只重放 2xx，同键换请求回 409 idempotency_key_reuse） */
async function idempotent(ctx: AnonContext, fingerprint: string, exec: () => MockResult) {
  const key = String(ctx.req.headers['idempotency-key'] ?? '')
  if (!key) return ctx.fail(400, 'bad_request', '缺少 Idempotency-Key')
  const prev = keys.get(key)
  if (prev && prev.fingerprint !== fingerprint) return ctx.fail(409, 'idempotency_key_reuse', '同一个幂等键不能用于不同的请求')
  if (prev) return ctx.send(prev.result.status, prev.result.body)
  const result = exec()
  if (result.status < 300) keys.set(key, { fingerprint, result })
  ctx.send(result.status, result.body)
}

const tokenOk = (o: ShopOrder | undefined, token: unknown): o is ShopOrder => !!o && typeof token === 'string' && token === o.token
const cashierPage = (o: ShopOrder, method: string) => {
  const q = `order=${encodeURIComponent(o.id)}`
  return `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>假收银台</title>
<body style="font-family:sans-serif;max-width:360px;margin:48px auto;padding:0 16px;line-height:1.8">
<h3>假收银台（仅开发环境）</h3><p>分站订单 ${o.orderNo} · ¥${(o.amount / 100).toFixed(2)} · ${method}</p>
<p><a href="/v1/__mock/shop-cashier/complete?${q}">模拟支付成功</a></p><p><a href="/v1/__mock/shop-cashier/lost-callback?${q}">模拟支付成功但回调丢失</a></p><p><a href="${returnUrl(o)}">取消并返回商户</a></p></body>`
}
/** 回跳地址（契约 5）：不带 token；开发期页面在 /shop/shop.html */
const returnUrl = (o: ShopOrder) => `/shop/shop.html${o.s ? `?s=${encodeURIComponent(o.s)}` : ''}#order=${o.id}`
const redirect = (ctx: AnonContext, to: string) => {
  ctx.res.statusCode = 302
  ctx.res.setHeader('Location', to)
  ctx.res.end()
}

export const storefront: MockModule = {
  routes: {
    'GET /v1/me/reseller/storefront': async (ctx) => {
      if (!(await gate(ctx))) return
      const r = rs(ctx.user.userId)
      if (r.status === '') return ctx.fail(403, 'forbidden', '你还不是分销商，先提交申请')
      ctx.send(200, viewOf(r, frontOf(r)))
    },

    'PUT /v1/me/reseller/storefront': async (ctx) => {
      const body = await readStrict(ctx, ['enabled', 'title', 'prices'])
      if (!body) return
      const res = await run(() => {
        const r = rs(ctx.user.userId)
        requireActive(r)
        const f = frontOf(r)
        if (!f.released) throw new Refuse(404, 'not_found', '资源不存在或无权访问')
        const title = typeof body.title === 'string' ? body.title.trim() : ''
        const fields: Record<string, string> = {}
        if (typeof body.enabled !== 'boolean') fields.enabled = '必填'
        if ([...title].length > TITLE_MAX) fields.title = `分站名最多 ${TITLE_MAX} 个字`
        const list = Array.isArray(body.prices) ? body.prices : null
        if (!list) fields.prices = '必填'
        const next = new Map<string, number>()
        const items = itemsOf(r, f)
        for (const raw of list ?? []) {
          const p = raw as { price_id?: unknown; amount?: unknown }
          const item = items.find((i) => i.price_id === p.price_id)
          const k = `prices.${String(p.price_id)}`
          if (!item) fields[k] = '这个套餐档已经不卖了'
          else if (typeof p.amount !== 'number' || !Number.isInteger(p.amount)) fields[k] = '售价要填金额'
          else if (p.amount < item.cost) fields[k] = `不能低于拿货价 ¥${(item.cost / 100).toFixed(2)}`
          else if (p.amount > AMOUNT_MAX) fields[k] = '不能超过 ¥10000'
          else next.set(item.price_id, p.amount)
        }
        if (Object.keys(fields).length) throw new Refuse(422, 'validation_failed', '请求参数校验未通过', fields)
        f.enabled = body.enabled as boolean
        f.title = title
        f.prices = next
        // 第一次保存时分配分站编号
        if (!f.code) {
          f.code = randomBytes(5).toString('base64url').toLowerCase().replace(/[^a-z0-9]/g, 'x').slice(0, 8)
          codes.set(f.code, r.userId)
        }
        return { status: 200, body: viewOf(r, f) }
      })
      ctx.send(res.status, res.body)
    },

    'GET /v1/me/reseller/storefront/orders': async (ctx) => {
      if (!(await gate(ctx))) return
      const r = rs(ctx.user.userId)
      if (r.status === '') return ctx.fail(403, 'forbidden', '你还不是分销商，先提交申请')
      frontOf(r)
      const limit = Math.min(Math.max(Number(ctx.query.get('limit') ?? 20) || 20, 1), 100)
      const items = [...orders.values()]
        .filter((o) => o.userId === r.userId)
        .map((o) => (sweep(o), o))
        .sort((a, b) => b.createdAt.localeCompare(a.createdAt))
        .slice(0, limit)
        .map((o) => ({
          order_no: o.orderNo, kind: o.kind, plan_name: findPlan(o.planId)?.name ?? '', amount: o.amount, profit: o.amount - o.cost, status: o.status,
          created_at: o.createdAt, paid_at: o.paidAt, subscription_id: o.subId,
        }))
      ctx.send(200, { items })
    },

    'POST /v1/__mock/storefront': async (ctx) => {
      const body = await readStrict(ctx, ['released'])
      if (!body) return
      if (body.released !== undefined && typeof body.released !== 'boolean') return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { released: '必须是布尔值' })
      const f = frontOf(rs(ctx.user.userId))
      if (typeof body.released === 'boolean') f.released = body.released
      ctx.send(200, { released: f.released })
    },
  },

  anonymous: {
    'GET /v1/shop': (ctx) => {
      const shop = resolve(ctx.query.get('s'))
      if (!shop) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      const { r, f } = shop
      ctx.send(200, {
        code: f.code, title: f.title || r.brand || '订阅商店', tagline: r.tagline, intro: r.intro,
        telegram_url: r.telegram, telegram_label: r.telegramLabel, plans: plansOf(r, f),
      })
    },

    'POST /v1/shop/renew/lookup': async (ctx) => {
      const body = await readStrict(ctx, ['s', 'link'])
      if (!body) return
      const shop = resolve(body.s)
      if (!shop) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      const sub = findSub(shop.r, body.link)
      const plan = sub && findPlan(sub.planId)
      if (!sub || !plan) return ctx.fail(404, 'not_found', NOT_FOUND)
      const renewable = plan.kind === 'subscription' && plan.allowRenewal && !sub.permanent
      const prices = renewable ? (plansOf(shop.r, shop.f, plan)[0]?.prices ?? []) : []
      ctx.send(200, { plan_name: plan.name, expires_at: subEnd(sub), activation_pending: sub.activationPending, renewable: renewable && prices.length > 0, prices })
    },

    'GET /v1/shop/pay-methods': (ctx) => {
      if (!resolve(ctx.query.get('s'))) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      const q = ctx.query.get('amount') ?? ''
      const amount = /^\d+$/.test(q) ? Number(q) : NaN
      if (q !== '' && !Number.isSafeInteger(amount)) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { amount: '金额需为非负整数（分）' })
      ctx.send(200, {
        methods: PAY_METHODS.map((m) => ({
          provider: m.provider, provider_name: m.provider_name, method: m.method, label: m.label, fee_fixed: m.fee_fixed, fee_percent: m.fee_percent, min_amount: m.min_amount,
          ...(amount > 0 ? { fee: surchargeOf(amount, m), total: amount + surchargeOf(amount, m) } : {}),
        })),
      })
    },

    'POST /v1/shop/orders': async (ctx) => {
      const body = await readStrict(ctx, ['s', 'price_id', 'link'])
      if (!body) return
      await idempotent(ctx, JSON.stringify([body.s ?? '', body.price_id, body.link ?? '']), () => {
        const shop = resolve(body.s)
        if (!shop) return fail(404, 'not_found', '资源不存在或无权访问')
        const { r, f } = shop
        const link = typeof body.link === 'string' ? body.link.trim() : ''
        const sub = link ? findSub(r, link) : undefined
        if (link && !sub) return fail(404, 'not_found', NOT_FOUND)
        const plan = sub ? findPlan(sub.planId) : PLANS.find((p) => p.prices.some((x) => x.id === body.price_id))
        const price = plan?.prices.find((p) => p.id === body.price_id)
        const offered = plan && price && shopPrice(r, f, price)
        if (!plan || !price || !offered || (sub ? !plan.allowRenewal || plan.kind !== 'subscription' : !plan.allowNew)) return fail(409, 'conflict', GONE)
        const o = newOrder(r, { s: typeof body.s === 'string' ? body.s : '', kind: sub ? 'renewal' : 'new', planId: plan.id, priceId: price.id, amount: offered.amount, cost: costOf(r, price), subId: sub?.id ?? null })
        return { status: 201, body: { order_id: o.id, token: o.token, order_no: o.orderNo, kind: o.kind, plan_name: plan.name, amount: o.amount, expires_at: new Date(o.expiresAt).toISOString() } }
      })
    },

    'POST /v1/shop/orders/:id/pay': async (ctx) => {
      const body = await readStrict(ctx, ['s', 'token', 'provider', 'method'])
      if (!body) return
      const o = orders.get(ctx.params.id ?? '')
      // 同 Go：凭据对、单子属于这个编号（或自有域名）的分站，且分站此刻开着才能付
      const shop = resolve(body.s)
      if (!tokenOk(o, body.token) || !shop || shop.r.userId !== o.userId) return ctx.fail(404, 'not_found', '订单不存在')
      sweep(o)
      const channel = PAY_METHODS.find((m) => m.provider === body.provider && m.method === (body.method ?? ''))
      if (!channel) return ctx.fail(404, 'not_found', '未知的支付渠道')
      if (o.status !== 'pending') return ctx.fail(409, 'conflict', '该订单当前状态不可支付')
      if (o.amount < channel.min_amount) return ctx.fail(409, 'below_method_minimum', `这个付款方式最低付 ¥${(channel.min_amount / 100).toFixed(2)}，请换一种付款方式`)
      const surcharge = surchargeOf(o.amount, channel)
      ctx.send(201, {
        intent_id: randomUUID(), http_method: channel.httpMethod, redirect_url: `http://${ctx.req.headers.host}/v1/__mock/shop-cashier?order=${o.id}&m=${encodeURIComponent(channel.label)}`,
        form_fields: channel.httpMethod === 'POST' ? { out_trade_no: o.orderNo } : {}, amount: o.amount + surcharge, surcharge, reused: false,
      })
    },

    'POST /v1/shop/orders/:id': async (ctx) => {
      const body = await readStrict(ctx, ['s', 'token', 'refresh'])
      if (!body) return
      const o = orders.get(ctx.params.id ?? '')
      // 同 Go：查单只要编号对得上这张单的分站（分站关了也能查已下的单）
      const code = typeof body.s === 'string' ? body.s : ''
      if (!tokenOk(o, body.token) || (code !== '' && code !== frontOf(rs(o.userId)).code)) return ctx.fail(404, 'not_found', '订单不存在')
      if (body.refresh === true && o.channelPaid) fulfill(o)
      sweep(o)
      ctx.send(200, orderView(o, o.s === ''))
    },

    'GET /v1/__mock/shop-cashier': (ctx) => {
      const o = orders.get(ctx.query.get('order') ?? '')
      if (!o) return ctx.sendRaw(404, { contentType: 'text/html; charset=utf-8', text: '<p>收银台链接已失效</p>' })
      ctx.sendRaw(200, { contentType: 'text/html; charset=utf-8', text: cashierPage(o, ctx.query.get('m') ?? '') })
    },
    'GET /v1/__mock/shop-cashier/complete': (ctx) => {
      const o = orders.get(ctx.query.get('order') ?? '')
      if (!o) return ctx.sendRaw(404, { contentType: 'text/html; charset=utf-8', text: '<p>收银台链接已失效</p>' })
      fulfill(o)
      redirect(ctx, returnUrl(o))
    },
    'GET /v1/__mock/shop-cashier/lost-callback': (ctx) => {
      const o = orders.get(ctx.query.get('order') ?? '')
      if (!o) return ctx.sendRaw(404, { contentType: 'text/html; charset=utf-8', text: '<p>收银台链接已失效</p>' })
      o.channelPaid = true
      redirect(ctx, returnUrl(o))
    },
  },
}
