import { randomUUID } from 'node:crypto'
import type { Json, MockModule } from '../types.ts'
import { BillingError, isUuid, readStrict, setNodeFulfiller } from './billing.ts'
import { GIB, MIN_PAYMENT, type CatalogPrice } from './catalog.ts'
import { addInterval, customerState, gate, isLiveSub, scenario, type CustomerState } from './fixtures.ts'
import { applyBalance } from './purchase.ts'
import type { QuoteRow } from './quote.ts'
import { mockNow } from '../clock.ts'

// ---------------------------------------------------------------------------
// 独立节点（用户端）：照 Go order/handler/node_shop.go、subscription/handler/node_grants.go 与 order/service/node_order.go
//   GET /v1/me/node-shop · GET /v1/me/node-grants · POST /v1/me/node-grants/:id/bind
//   报价 action=node（quote.ts 调 nodeQuoteRows）、建单 POST /v1/me/node-orders（node-orders.ts）、履约（billing.ts 经 setNodeFulfiller）
// 买的节点单独计流量（00183）：每月按购买时刻 + k 个月清零（与 Go nextGrantTrafficEnd 同为「加月份、日溢出顺延」，1/31 买的第一期到 3/3）。
// 种子只在 default（一个买的、一个后台加的）、multi（买的那个本期已用完）与 crowded（再加十个已到期的）里有，其余场景没有独立节点。
// ---------------------------------------------------------------------------
const DAY_MS = 86_400_000

interface Price {
  id: string
  interval: 'month' | 'year'
  interval_count: number
  amount: number
}

interface Product {
  id: string
  name: string
  description: string
  prices: Price[]
  allow_new_purchase: boolean
  allow_renewal: boolean
  /** 每月流量；null = 不限 */
  traffic_bytes: number | null
}

interface Grant {
  id: string
  product_id: string | null
  node_name: string
  subscription_id: string | null
  source: 'admin' | 'order'
  status: 'active' | 'revoked'
  expires_at: number | null
  /** 带限额的才有（同 Go node_grants 的 traffic_limit / used / anchor / period_end） */
  traffic: { limit: number; used: number; anchor: number; end: number } | null
}

interface NodeState {
  products: Product[]
  grants: Grant[]
}

const states = new WeakMap<CustomerState, NodeState>()

/** 锚点之后第一个晚于 now 的月度边界：anchor + k 个月（同 Go nextGrantTrafficEnd；JS 的 setUTCMonth 与 Go AddDate 一样把溢出的日顺延） */
export function nextTrafficEnd(anchor: number, now: number): number {
  const at = (k: number) => {
    const d = new Date(anchor)
    d.setUTCMonth(d.getUTCMonth() + k)
    return d.getTime()
  }
  const a = new Date(anchor)
  const n = new Date(now)
  let k = Math.max(1, (n.getUTCFullYear() - a.getUTCFullYear()) * 12 + n.getUTCMonth() - a.getUTCMonth())
  while (k > 1 && at(k - 1) > now) k--
  while (at(k) <= now) k++
  return at(k)
}

function seed(state: CustomerState): NodeState {
  const s = scenario()
  if (s !== 'default' && s !== 'multi' && s !== 'crowded') return { products: [], grants: [] }
  const now = mockNow()
  const live = state.subs.filter(isLiveSub)
  const products: Product[] = [
    {
      id: '7a1c0d2e-4444-4d00-8000-000000000001',
      name: '东京专线',
      description: '套餐之外单独买，适合看视频与下载',
      prices: [
        { id: '7a1c0d2e-4444-4d00-8000-000000000011', interval: 'month', interval_count: 1, amount: 1500 },
        { id: '7a1c0d2e-4444-4d00-8000-000000000012', interval: 'month', interval_count: 3, amount: 4000 },
        { id: '7a1c0d2e-4444-4d00-8000-000000000013', interval: 'year', interval_count: 1, amount: 14800 },
      ],
      allow_new_purchase: true,
      allow_renewal: true,
      traffic_bytes: 100 * GIB,
    },
    {
      id: '7a1c0d2e-4444-4d00-8000-000000000002',
      name: '香港 IPLC',
      description: '低延迟，适合游戏与通话',
      prices: [
        { id: '7a1c0d2e-4444-4d00-8000-000000000021', interval: 'month', interval_count: 1, amount: 2500 },
        { id: '7a1c0d2e-4444-4d00-8000-000000000022', interval: 'month', interval_count: 3, amount: 6800 },
      ],
      allow_new_purchase: true,
      allow_renewal: true,
      traffic_bytes: 100 * GIB,
    },
    // 再来几个，演示节点多时的列表与搜索；「首尔 01」暂停销售，「新加坡 CN2」不限额
    ...(
      [
        ['新加坡 CN2', '回国线路稳定，晚高峰不卡', 2000, null],
        ['大阪 01', '日本原生 IP，解锁日区流媒体', 1800, 200],
        ['洛杉矶 CN2 GIA', '美西精品线路', 2200, 150],
        ['台北 HiNet', '台湾家宽，适合巴哈姆特', 2800, 50],
        ['首尔 01', '韩国原生 IP', 1600, 100],
        ['法兰克福 01', '欧洲中转，适合跨境办公', 1200, 300],
        ['伦敦 01', '英国原生 IP，解锁 BBC iPlayer', 1500, 100],
      ] as const
    ).map(([name, description, amount, gib], i): Product => {
      const id = (n: number) => `7a1c0d2e-4444-4d00-8000-0000000001${i}${n}`
      return {
        id: id(0),
        name,
        description,
        prices: [{ id: id(1), interval: 'month', interval_count: 1, amount }],
        allow_new_purchase: name !== '首尔 01',
        allow_renewal: true,
        traffic_bytes: gib === null ? null : gib * GIB,
      }
    }),
  ]
  const grants: Grant[] = []
  const bound = live[0]?.id ?? null
  // 18 天前买的香港 IPLC：本期用了 37.4G（multi 里已用完），12 天后清零，一个月后到期
  const anchor = now - 18 * DAY_MS
  grants.push({
    id: '7a1c0d2e-5555-4d00-8000-000000000001',
    product_id: products[1]!.id,
    node_name: '香港 IPLC',
    subscription_id: bound,
    source: 'order',
    status: 'active',
    expires_at: addInterval(anchor, { billing_interval: 'month', interval_count: 1 }),
    traffic: { limit: 100 * GIB, used: s === 'multi' ? 100 * GIB : Math.round(37.4 * GIB), anchor, end: nextTrafficEnd(anchor, now) },
  })
  if (s === 'crowded') {
    // 东西多了的样子：十个已到期的（买过又没续），按到期从近到远
    const names = ['东京专线', '日本家宽', '韩国双 ISP', '泰国曼谷', '新加坡 02', '台湾 HiNet', '美国西岸', '德国法兰克福', '英国伦敦', '香港 HKT']
    names.forEach((name, i) => {
      grants.push({ id: `7a1c0d2e-5555-4d00-8000-0000000001${String(i).padStart(2, '0')}`, product_id: products[0]!.id, node_name: name, subscription_id: bound, source: 'order', status: 'active', expires_at: now - (i + 1) * 3 * DAY_MS, traffic: null })
    })
  }
  if (s === 'default') {
    // 后台加的，长期有效、不限额：流量记在放它的那份订阅上
    grants.push({ id: '7a1c0d2e-5555-4d00-8000-000000000002', product_id: null, node_name: '洛杉矶 01', subscription_id: bound, source: 'admin', status: 'active', expires_at: null, traffic: null })
  }
  return { products, grants }
}

function nodeState(state: CustomerState): NodeState {
  let ns = states.get(state)
  if (!ns) {
    ns = seed(state)
    states.set(state, ns)
  }
  return ns
}

const iso = (t: number | null) => (t === null ? null : new Date(t).toISOString())
const liveGrant = (g: Grant, now: number) => g.status === 'active' && (g.expires_at === null || g.expires_at > now)
/** 能放节点的几份：生效中的，到期晚的在前（同 Go shopTargets） */
const targetsOf = (state: CustomerState) =>
  state.subs
    .filter(isLiveSub)
    .sort((a, b) => Date.parse(b.current_period_end) - Date.parse(a.current_period_end))
    .map((s) => s.id)
const heldOf = (ns: NodeState, productId: string, now: number) => ns.grants.find((g) => g.product_id === productId && liveGrant(g, now))

const needSubscription = () => new BillingError(409, 'conflict', '购买独立节点需要先有一份生效中的套餐订阅，请先购买套餐', { reason: 'need_subscription' })

/** 报价 action=node（同 Go quoteNodeLines）：每个在售价格档一条；续费从原到期日起算 */
export function nodeQuoteRows(state: CustomerState, productId: unknown, coupon: unknown, at: number): QuoteRow[] {
  if (!isUuid(productId)) throw new BillingError(422, 'validation_failed', '参数不合法', { node_product_id: '必填' })
  const ns = nodeState(state)
  const p = ns.products.find((x) => x.id === productId)
  if (!p) throw new BillingError(404, 'not_found', '商品不存在')
  const held = heldOf(ns, p.id, at)
  const hasLive = state.subs.some(isLiveSub)
  if (!held && !hasLive) throw needSubscription()
  if (held && held.expires_at === null) throw new BillingError(409, 'conflict', '这个节点已经长期给你用，不用再买')
  if (held ? !p.allow_renewal : !p.allow_new_purchase) throw new BillingError(409, 'conflict', held ? '这个节点暂时不能续费' : '这个节点暂停销售')
  const pending = state.orders.find((o) => o.kind === 'node' && o.status === 'pending_payment' && o.effect.type === 'node' && o.effect.productId === p.id)
  if (pending) throw new BillingError(409, 'order_pending', `你有一张还没付款的「${p.name}」订单，继续付款或取消后再买`, { order_id: pending.id })
  const couponError = coupon !== undefined && coupon !== null && coupon !== '' ? '购买独立节点暂不支持优惠码' : null
  const base = held?.expires_at && held.expires_at > at ? held.expires_at : at
  return p.prices.map((pr) => {
    const split = (use: number) => applyBalance(pr.amount, state.balance, use, MIN_PAYMENT)
    return {
      subscription_id: held?.subscription_id ?? null,
      plan_id: null,
      price_id: pr.id,
      boost_bytes: null,
      interval: pr.interval,
      interval_count: pr.interval_count,
      validity_days: null,
      subtotal: pr.amount,
      discount: 0,
      coupon: null,
      coupon_error: couponError,
      credit: 0,
      credit_detail: null,
      extend_days: 0,
      total: pr.amount,
      refund: 0,
      with_balance: split(state.balance),
      without_balance: split(0),
      period_start: new Date(base).toISOString(),
      period_end: new Date(addInterval(base, { billing_interval: pr.interval, interval_count: pr.interval_count })).toISOString(),
      previous_end: held ? iso(held.expires_at) : null,
      renewal_needs_plan: !!held && !hasLive,
      renewal_needs_plan_reason: held && !hasLive ? 'no_live_plan' : null,
    }
  })
}

/** 建单用：按价格档找到商品与这次放进哪一份（续费沿用原来那份；新买按用户选的，没选取第一份） */
export function nodeOffer(state: CustomerState, priceId: unknown, subId: unknown, at: number): { productId: string; name: string; price: CatalogPrice; subId: string | null } {
  if (!isUuid(priceId)) throw new BillingError(422, 'validation_failed', '参数不合法', { price_id: '必填' })
  const ns = nodeState(state)
  const p = ns.products.find((x) => x.prices.some((pr) => pr.id === priceId))
  if (!p) throw new BillingError(409, 'conflict', '所选价格已下架，请重新选择', { reason: 'price_gone' })
  const pr = p.prices.find((x) => x.id === priceId)!
  const held = heldOf(ns, p.id, at)
  let target = held?.subscription_id ?? null
  if (!held || target === null) {
    const targets = targetsOf(state)
    if (subId !== undefined && subId !== '' && !targets.includes(String(subId))) {
      throw new BillingError(422, 'validation_failed', '这一份不能放这个节点：要选正在用的、同一个套餐的那份', { subscription_id: '这一份不能放这个节点：要选正在用的、同一个套餐的那份' })
    }
    target = subId ? String(subId) : (targets[0] ?? null)
  }
  return { productId: p.id, name: p.name, price: { id: pr.id, billing_interval: pr.interval, interval_count: pr.interval_count, unit_amount: pr.amount, validity_days: null }, subId: target }
}

/** 履约（同 Go ApplyNodePurchase）：持有就在原到期日上顺延、限额同步到商品现在的（已用与清零日不动）；没有就新建授权，从付款时刻锚定流量 */
setNodeFulfiller((state, e, now) => {
  const ns = nodeState(state)
  const p = ns.products.find((x) => x.id === e.productId)
  const pr = p?.prices.find((x) => x.id === e.priceId)
  if (!p || !pr) return null
  const price = { billing_interval: pr.interval, interval_count: pr.interval_count }
  const held = heldOf(ns, p.id, now)
  if (held && held.expires_at !== null) {
    held.expires_at = addInterval(Math.max(held.expires_at, now), price)
    if (p.traffic_bytes === null) held.traffic = null
    else if (held.traffic) held.traffic.limit = p.traffic_bytes
    else held.traffic = { limit: p.traffic_bytes, used: 0, anchor: now, end: nextTrafficEnd(now, now) }
    return held.subscription_id
  }
  ns.grants.unshift({
    id: randomUUID(),
    product_id: p.id,
    node_name: p.name,
    subscription_id: e.subId,
    source: 'order',
    status: 'active',
    expires_at: addInterval(now, price),
    traffic: p.traffic_bytes === null ? null : { limit: p.traffic_bytes, used: 0, anchor: now, end: nextTrafficEnd(now, now) },
  })
  return e.subId
})

function grantsView(state: CustomerState) {
  const now = mockNow()
  const ns = nodeState(state)
  const live = new Set(state.subs.filter(isLiveSub).map((s) => s.id))
  const held = new Set(state.subs.map((s) => s.id))
  const targets = targetsOf(state)
  const list = ns.grants.map((g) => {
    const ok = liveGrant(g, now)
    // 到点就清零（Go 由巡检任务清；这里读时补上）
    if (g.traffic && g.traffic.end <= now) Object.assign(g.traffic, { used: 0, end: nextTrafficEnd(g.traffic.anchor, now) })
    const exhausted = g.traffic !== null && g.traffic.used >= g.traffic.limit
    const bound = g.subscription_id
    // 带限额的只看自己的流量：放在名下的一份上就能用；不限额的要那份生效中
    const state_ = !ok ? 'ended' : exhausted ? 'paused' : bound && (g.traffic ? held.has(bound) : live.has(bound)) ? 'active' : 'paused'
    const bindTargets = ok ? targets.filter((id) => id !== bound) : []
    return {
      id: g.id,
      node_name: g.node_name,
      subscription_id: bound,
      state: state_,
      source: g.source,
      expires_at: iso(g.expires_at),
      can_rebind: bindTargets.length > 0,
      bind_targets: bindTargets,
      traffic: g.traffic ? { limit_bytes: g.traffic.limit, used_bytes: g.traffic.used, reset_at: new Date(g.traffic.end).toISOString() } : null,
    }
  })
  return { grants: [...list.filter((g) => g.state !== 'ended'), ...list.filter((g) => g.state === 'ended')] }
}

export const nodes: MockModule = {
  routes: {
    'GET /v1/me/node-shop': async (ctx) => {
      if (!(await gate(ctx))) return
      const state = customerState(ctx.user.userId)
      const ns = nodeState(state)
      const now = mockNow()
      const hasLive = state.subs.some(isLiveSub)
      const targets = targetsOf(state)
      const items = ns.products.flatMap((p) => {
        const g = heldOf(ns, p.id, now)
        if (!g && !hasLive) return []
        return [
          {
            id: p.id,
            name: p.name,
            description: p.description,
            prices: p.prices.map(({ id, interval, interval_count, amount }) => ({ id, interval, interval_count, amount })),
            held: !!g,
            held_until: g ? iso(g.expires_at) : null,
            can_buy: !g && p.allow_new_purchase,
            can_renew: !!g && g.expires_at !== null && p.allow_renewal,
            bound_subscription_id: g?.subscription_id ?? null,
            bind_targets: targets,
            traffic_bytes: p.traffic_bytes,
          },
        ]
      })
      ctx.send(200, { items })
    },
    'GET /v1/me/node-grants': async (ctx) => {
      if (!(await gate(ctx))) return
      ctx.send(200, grantsView(customerState(ctx.user.userId)))
    },
    'POST /v1/me/node-grants/:id/bind': async (ctx) => {
      const body = (await readStrict(ctx, ['subscription_id'])) as Json | null
      if (!body) return
      const state = customerState(ctx.user.userId)
      const sub = body.subscription_id
      if (!isUuid(sub)) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { subscription_id: '请选一份套餐' })
      const g = nodeState(state).grants.find((x) => x.id === ctx.params.id)
      if (!g || !liveGrant(g, mockNow())) return ctx.fail(404, 'not_found', '资源不存在')
      if (g.subscription_id === sub) return ctx.send(200, grantsView(state))
      const msg = '这一份不能放这个节点：要选正在用的、同一个套餐的那份'
      if (!targetsOf(state).includes(sub)) return ctx.fail(422, 'validation_failed', msg, { subscription_id: msg })
      g.subscription_id = sub
      ctx.send(200, grantsView(state))
    },
  },
}
