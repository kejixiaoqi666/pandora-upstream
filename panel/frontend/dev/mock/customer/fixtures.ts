import { randomBytes, randomUUID } from 'node:crypto'
import type { AnonContext } from '../types.ts'
import { findPlan, findPrice, GIB, PLANS, type CatalogPrice } from './catalog.ts'
import { buildProto } from './proto.ts'
import { profileName } from './purchase.ts'
import { isProto, onScenarioChange, scenario, SCENARIOS, switchScenario, type Scenario } from './scenario.ts'
import { pastOrders, seedLedger, seedRedemptions } from './seeds.ts'
import { mockNow } from '../clock.ts'

export { GIB, scenario, SCENARIOS }
const DAY_MS = 86_400_000
/** 假后端的「站点时区」（修订 R50 默认值），按日用量按它切日 */
export const MOCK_TIMEZONE = 'Asia/Shanghai'
/** 配置名里的站点名（假后端系统设置的缺省站点名，用户端外观的 site_name 缺省也是它） */
export const MOCK_SITE = 'Pandora'

// ---------------------------------------------------------------------------
// 场景：POST /v1/__mock/customer-scenario {"name": "..."} 切换，切换即重建全部用户状态
//   default  一条生效订阅、一张待支付单、公告（含 critical）
//   empty    无订阅、无订单、无公告
//   multi    两条生效订阅（第二条旧价续费不可用）+ 流量版一次性
//   crowded  同 multi 再多两份（共五份），独立节点十来个、多数已到期：看「东西多了」时我的套餐的排版
//   legacy   同 default，但 Go 带 omitempty 的可缺席字段全部缺席（订单周期、支付方式、优惠码、有效期至），Telegram 站点未启用
//   error    页面读接口一律 500
//   slow     页面读接口延迟 2.5 秒（看骨架）
//   proto-*  购买流程原型的场景（proto.ts），原型三档目录；GET /v1/__mock/proto?s=&to= 切换并跳到页面
// ---------------------------------------------------------------------------
export const setScenario = switchScenario
onScenarioChange(() => states.clear())

/** 页面读接口的共同前置：slow 延迟、error 回 500；返回 false 时响应已写好。 */
export async function gate(ctx: AnonContext): Promise<boolean> {
  const current = scenario()
  if (current === 'slow') await new Promise((r) => setTimeout(r, 2500))
  if (current === 'error') {
    ctx.fail(500, 'internal_error', '服务暂时不可用（假后端 error 场景）')
    return false
  }
  return true
}

// ---------------------------------------------------------------------------
// 夹具
// ---------------------------------------------------------------------------
export interface NodeFixture {
  name: string
  protocol: string
  traffic_rate: number
}

export interface SubFixture {
  id: string
  plan_id: string
  price_id: string
  plan_name: string
  plan_version: number
  status: 'active' | 'expired'
  /** 过期且续费窗口已关（renewal_closed_at 非空）：彻底停用 */
  renewalClosed?: boolean
  /** 用户起的备注名，没起为 null（订阅 label 列） */
  label: string | null
  /** 本期送的流量（礼品卡等），周期结束作废；一次性加在总量上 */
  bonusBytes: number
  /** 本周期（一次性为有效期内）已付费流量重置次数 */
  resetsUsed: number
  /** 用户端换新链接的时刻（毫秒），按份限频用 */
  rotations: number[]
  current_period_start: string
  current_period_end: string
  amount: number
  /** null = 不限流量 */
  limitBytes: number | null
  deviceLimit: number | null
  online: number
  /** null = 没有可用凭据 */
  token: string | null
  fetchCount: number
  lastFetchedAt: string | null
  sources24h: number
  nodes: NodeFixture[]
  /** 每日用量，最后一个是今天；日期为 MOCK_TIMEZONE 的 YYYY-MM-DD */
  days: Array<{ date: string; bytes: number }>
  /** 订阅套餐本期流量清零时刻；一次性套餐不参与 next_reset_at */
  resetAt: string
  /** 这一份锁定的是旧版本时，旧版本的用量；缺席 = 就是套餐当前（目录）的用量 */
  oldUsage?: { trafficBytes: number | null; maxDevices: number | null; throttleKbps: number | null }
  /** 注册试用发的那一份 */
  trial?: boolean
  /** 订阅链接暂停（12-08）：来源；没暂停缺席 */
  pausedBy?: 'system' | 'reseller' | 'admin'
}

/** 履约效果：支付完成（或 0 元当场）时对订阅 / 余额做的事 */
export type OrderEffect =
  | { type: 'new'; planId: string; priceId: string; label: string | null }
  | { type: 'renewal'; subId: string; priceId: string }
  | { type: 'upgrade'; subId: string; planId: string; priceId: string; credit: number; refund: number }
  | { type: 'stack'; subId: string; priceId: string }
  | { type: 'reset'; subId: string }
  | { type: 'boost'; subId: string; bytes: number }
  | { type: 'topup'; amount: number }
  /** 买（或续）独立节点：subId 是放进的那份（续费沿用原来那份） */
  | { type: 'node'; productId: string; priceId: string; subId: string | null }
  | { type: 'none' }

export interface OrderFixture {
  id: string
  order_no: string
  kind: 'new' | 'renewal' | 'topup' | 'stack' | 'upgrade' | 'traffic_reset' | 'boost' | 'node'
  status: string
  plan_name?: string
  item_name?: string
  interval?: string
  interval_count?: number
  /** 小计（目录价） */
  subtotal: number
  /** 优惠后（变更套餐另减折算） */
  total_amount: number
  discount_amount: number
  balance_applied: number
  payable_amount: number
  paid_amount: number
  coupon_code?: string
  subscription_id?: string
  created_at: string
  paid_at?: string
  cancelled_at?: string
  cancel_reason?: string
  expires_at?: string
  payMethod?: string
  payProvider?: string
  payTotal?: number
  /** 发起过支付（POST v1/orders/{id}/pay 过）；行上的 has_payment_intent 取它或已付渠道 */
  hasIntent?: boolean
  effect: OrderEffect
}

export interface AnnouncementFixture {
  id: string
  title: string
  body: string
  severity: 'info' | 'notice' | 'warning' | 'critical'
  pinned: boolean
  published_at: string | null
}

export interface CustomerState {
  subs: SubFixture[]
  /** 余额（分）；下单抵扣当场扣，订单过期或取消时退回 */
  balance: number
  /** 余额流水（契约用户端-05 history），新的在前 */
  ledger: LedgerEntry[]
  orders: OrderFixture[]
  announcements: AnnouncementFixture[]
  /** 我的礼品卡兑换记录，新的在前 */
  redemptions: RedemptionFixture[]
  /** 已兑换过的卡码（大写），再兑回 422 */
  usedCodes: Set<string>
  /** 每人份数上限（Go settings purchase.max_subscriptions）；缺席或 0 = 不限。测试直接改 customerState(userId).maxSubscriptions，或调 POST /v1/__mock/purchase-limits */
  maxSubscriptions?: number
}

export interface LedgerEntry {
  kind: string
  delta: number
  memo: string
  at: string
}

export interface RedemptionFixture {
  template_name: string
  type: string
  code_hint: string
  prize_label?: string
  balance?: number
  traffic_bytes?: number
  expire_days?: number
  redeemed_at: string
}

const states = new Map<string, CustomerState>()

export function customerState(userId: string): CustomerState {
  let state = states.get(userId)
  if (!state) {
    state = build(scenario())
    states.set(userId, state)
  }
  return state
}

export const newToken = (tail = '') => randomBytes(18).toString('base64url').slice(0, 24 - tail.length) + tail
export const linkUrl = (token: string) => `https://sub.example.test/s/${token}`

function ymdInZone(t: number): string {
  return new Intl.DateTimeFormat('en-CA', { timeZone: MOCK_TIMEZONE, year: 'numeric', month: '2-digit', day: '2-digit' }).format(new Date(t))
}

/** 设计稿的走势：周末高一截，按 total 归一，今天只算到现在的一部分 */
export function usageDays(count: number, total: number, now = mockNow()): Array<{ date: string; bytes: number }> {
  const raw = Array.from({ length: count }, (_, i) => {
    const t = now - (count - 1 - i) * DAY_MS
    const wk = [0, 6].includes(new Date(t).getDay())
    const base = (wk ? 1.45 : 1) * (0.75 + 0.5 * Math.abs(Math.sin(i * 1.7 + 0.4)))
    return { date: ymdInZone(t), weight: i === count - 1 ? base * 0.45 : base }
  })
  const sum = raw.reduce((s, d) => s + d.weight, 0)
  const days = raw.map((d) => ({ date: d.date, bytes: Math.round((d.weight / sum) * total) }))
  const drift = total - days.reduce((n, d) => n + d.bytes, 0)
  days[days.length - 1]!.bytes += drift
  return days
}

/** 某个 YYYY-MM-DD 在 MOCK_TIMEZONE（+08:00，无夏令时）的零点 */
const zoneMidnight = (ymd: string) => new Date(`${ymd}T00:00:00+08:00`).toISOString()

const DESIGN_NODES: NodeFixture[] = [
  { name: '香港 01 · 原生', protocol: 'vless', traffic_rate: 1 },
  { name: '香港 02 · IPLC', protocol: 'hysteria2', traffic_rate: 1.5 },
  { name: '东京 03', protocol: 'hysteria2', traffic_rate: 1 },
  { name: '新加坡 02', protocol: 'vless', traffic_rate: 1 },
  { name: '洛杉矶 01 · 流媒体', protocol: 'trojan', traffic_rate: 2 },
  { name: '台北 01', protocol: 'vmess', traffic_rate: 0.5 },
  { name: '法兰克福 01', protocol: 'shadowsocks', traffic_rate: 1 },
]

export function makeSub(init: {
  planId: string
  priceId: string
  status: SubFixture['status']
  usedGiB: number
  elapsedDays: number
  resetInDays: number
  expiresInDays: number
  online: number
  sources: number
  label?: string | null
  bonusGiB?: number
  resetsUsed?: number
  /** 链接尾号（原型的 ····a3f9） */
  tail?: string
}): SubFixture {
  const plan = findPlan(init.planId)!
  const price = findPrice(plan, init.priceId)
  const now = mockNow()
  const periodStart = new Date(now - init.elapsedDays * DAY_MS)
  const days = usageDays(Math.max(1, init.elapsedDays), init.usedGiB * GIB, now)
  const resetDay = ymdInZone(now + init.resetInDays * DAY_MS)
  // 一次性：到期按价格 validity_days；null 为永久（+100 年哨兵）。订阅仍用 expiresInDays。
  let periodEnd: Date
  if (plan.kind === 'one_time') {
    const vd = price?.validity_days
    if (vd === null) periodEnd = new Date(addInterval(periodStart.getTime(), { billing_interval: 'one_time', interval_count: 1 }))
    else if (vd != null) periodEnd = new Date(periodStart.getTime() + vd * DAY_MS)
    else periodEnd = new Date(now + init.expiresInDays * DAY_MS)
  } else {
    periodEnd = new Date(now + init.expiresInDays * DAY_MS)
  }
  return {
    id: randomUUID(),
    plan_id: plan.id,
    price_id: init.priceId,
    plan_name: plan.name,
    plan_version: 2,
    status: init.status,
    label: init.label ?? null,
    bonusBytes: (init.bonusGiB ?? 0) * GIB,
    resetsUsed: init.resetsUsed ?? 0,
    rotations: [],
    current_period_start: periodStart.toISOString(),
    current_period_end: periodEnd.toISOString(),
    amount: price?.unit_amount ?? 2500,
    limitBytes: plan.trafficBytes,
    deviceLimit: plan.max_devices,
    online: init.online,
    token: newToken(init.tail),
    fetchCount: init.sources ? 128 : 0,
    lastFetchedAt: init.sources ? new Date(now - 6 * 60_000).toISOString() : null,
    sources24h: init.sources,
    nodes: DESIGN_NODES,
    days,
    resetAt: zoneMidnight(resetDay),
  }
}

/** multi 场景第二条订阅用的已下架旧价格：目录里没有，续费时 renewal_price.available=false（续费遇改价） */
export const ARCHIVED_PRICE_ID = '6f1c2a10-0000-4000-8000-0000000000aa'

function build(s: Scenario): CustomerState {
  if (isProto(s)) return buildProto(s)
  if (s === 'empty') return { subs: [], balance: 2650, ledger: [], orders: [], announcements: [], redemptions: [], usedCodes: new Set() }
  const now = mockNow()
  const [std, pro, family, traffic] = [PLANS[0]!, PLANS[1]!, PLANS[2]!, PLANS[3]!]
  const subs = [
    makeSub({
      planId: pro.id,
      priceId: pro.prices[0]!.id,
      status: 'active',
      usedGiB: 312,
      elapsedDays: 28,
      resetInDays: 3,
      expiresInDays: 42,
      online: 3,
      sources: 3,
      bonusGiB: 20,
      resetsUsed: 0,
    }),
  ]
  if (s === 'multi' || s === 'crowded') {
    const second = makeSub({
      planId: std.id,
      priceId: ARCHIVED_PRICE_ID,
      status: 'active',
      usedGiB: 180,
      elapsedDays: 20,
      resetInDays: 10,
      expiresInDays: 5,
      online: 1,
      sources: 7,
    })
    second.nodes = []
    subs.push(second)
    subs.push(
      makeSub({
        planId: traffic.id,
        priceId: traffic.prices[0]!.id,
        status: 'active',
        usedGiB: 30,
        elapsedDays: 10,
        resetInDays: 80,
        expiresInDays: 80,
        online: 1,
        sources: 1,
        label: '备用',
      }),
    )
  }
  if (s === 'crowded') {
    subs.push(
      makeSub({ planId: family.id, priceId: family.prices[0]!.id, status: 'active', usedGiB: 40, elapsedDays: 8, resetInDays: 22, expiresInDays: 152, online: 2, sources: 2, label: '妈妈的 iPad' }),
      // 长期几乎没用、被系统暂停的一份（12-08 不活跃暂停）
      { ...makeSub({ planId: std.id, priceId: std.prices[0]!.id, status: 'active', usedGiB: 0, elapsedDays: 15, resetInDays: 15, expiresInDays: 701, online: 0, sources: 1, label: '工作电脑' }), pausedBy: 'system' as const },
    )
  }
  // 待付的续费单：续第一份（专业版）一个月
  const monthPro = pro.prices[0]!
  return {
    subs,
    balance: 2650,
    ledger: seedLedger(now),
    redemptions: seedRedemptions(now),
    usedCodes: new Set(['GC-0830-B4NC-TRAF']),
    orders: [
      {
        id: randomUUID(),
        order_no: 'PD-2609-3397',
        kind: 'renewal',
        status: 'pending_payment',
        plan_name: pro.name,
        item_name: pro.name,
        subtotal: monthPro.unit_amount,
        total_amount: monthPro.unit_amount,
        discount_amount: 0,
        balance_applied: 0,
        payable_amount: monthPro.unit_amount,
        paid_amount: 0,
        created_at: new Date(now - 12 * 60_000).toISOString(),
        expires_at: new Date(now + 18 * 60_000).toISOString(),
        subscription_id: subs[0]!.id,
        effect: { type: 'renewal', subId: subs[0]!.id, priceId: monthPro.id },
      },
      ...pastOrders(now, subs[0]!),
    ],
    announcements: [
      { id: randomUUID(), title: '9 月 28 日凌晨 2:00–3:00 香港节点维护', body: '维护期间香港 01、02 会短暂中断，其他节点不受影响。', severity: 'critical', pinned: true, published_at: new Date(now - 2 * DAY_MS).toISOString() },
      { id: randomUUID(), title: '新增东京 03 节点，延迟更低', body: '已自动加入所有专业版与家庭版订阅，在客户端里更新订阅即可看到。', severity: 'notice', pinned: false, published_at: new Date(now - 5 * DAY_MS).toISOString() },
      { id: randomUUID(), title: '国庆活动：年付套餐 8 折', body: '10 月 1 日至 7 日，年付套餐下单自动打 8 折。', severity: 'info', pinned: false, published_at: new Date(now - 9 * DAY_MS).toISOString() },
    ],
  }
}

// ---------------------------------------------------------------------------
// 周期：与 Go period.AddInterval 一致（one_time = +100 年）
// ---------------------------------------------------------------------------
export function addInterval(from: number, p: Pick<CatalogPrice, 'billing_interval' | 'interval_count'>): number {
  const d = new Date(from)
  const n = p.interval_count
  switch (p.billing_interval) {
    case 'year':
      d.setUTCFullYear(d.getUTCFullYear() + n)
      return d.getTime()
    case 'one_time':
      d.setUTCFullYear(d.getUTCFullYear() + 100 * n)
      return d.getTime()
    default:
      d.setUTCMonth(d.getUTCMonth() + n)
      return d.getTime()
  }
}

export const isLiveSub = (s: Pick<SubFixture, 'status'>) => s.status === 'active'
export const isRevivable = (s: SubFixture, now = mockNow()) => s.status === 'expired' && !s.renewalClosed && now - new Date(s.current_period_end).getTime() < 30 * DAY_MS
export const isDead = (s: SubFixture, now = mockNow()) => !isLiveSub(s) && !isRevivable(s, now)
export const usedBytes = (s: SubFixture) => s.days.reduce((n, d) => n + d.bytes, 0)

/** 一次性且 current_period_end 离现在超过 50 年 */
export function subPermanent(sub: SubFixture): boolean {
  const plan = findPlan(sub.plan_id)
  if (plan?.kind !== 'one_time') return false
  return new Date(sub.current_period_end).getTime() - mockNow() > 50 * 365 * DAY_MS
}

export function subPrice(sub: SubFixture): CatalogPrice & { available: boolean } {
  const plan = findPlan(sub.plan_id)
  const listed = plan ? findPrice(plan, sub.price_id) : undefined
  return listed
    ? { ...listed, available: true }
    : {
        id: sub.price_id,
        unit_amount: sub.amount,
        billing_interval: 'month',
        interval_count: 1,
        validity_days: null,
        available: false,
      }
}

export const clientName = (sub: Pick<SubFixture, 'label' | 'plan_name'>) => profileName(MOCK_SITE, sub.label, sub.plan_name)

function subscriptionState(sub: SubFixture, now = mockNow()): 'live' | 'revivable' | 'ended' {
  if (isLiveSub(sub)) return 'live'
  if (isRevivable(sub, now)) return 'revivable'
  return 'ended'
}

/** 契约 GET v1/me/subscriptions 的一行（与 Go mySubscriptionResponse 一致，无 omitempty） */
export function subscriptionView(sub: SubFixture) {
  const consumed = usedBytes(sub)
  const plan = findPlan(sub.plan_id)
  const price = subPrice(sub)
  const now = mockNow()
  const state = subscriptionState(sub, now)
  const changeable = state === 'live' || state === 'revivable'
  const renewable = changeable && plan?.kind === 'subscription' && (plan.allowRenewal ?? false)
  const stackable = changeable && plan?.kind === 'one_time' && (plan.allowNew ?? false)
  const limit = sub.limitBytes
  const bonus = sub.bonusBytes
  const remaining = limit === null ? null : Math.max(0, limit + bonus - consumed)
  const quotaPeriod = plan?.kind === 'one_time' ? 'total' : 'cycle'
  const quotaEnd = plan?.kind === 'one_time' ? sub.current_period_end : sub.resetAt
  const validityDays = plan?.kind === 'one_time' ? (price.validity_days ?? null) : null
  const base = isLiveSub(sub) ? new Date(sub.current_period_end).getTime() : now
  const renewUntil = renewable && price.available ? new Date(addInterval(base, price)).toISOString() : null
  const cur = sub.oldUsage ?? {
    trafficBytes: plan?.trafficBytes ?? null,
    maxDevices: plan?.max_devices ?? null,
    throttleKbps: plan?.throttle_kbps ?? null,
  }
  const usage = {
    traffic_bytes: cur.trafficBytes,
    device_limit: sub.deviceLimit,
    throttle_kbps: cur.throttleKbps,
  }
  // 照 Go nextUsageOf；设备上限假后端没有覆盖的概念，sub.deviceLimit 就是生效值
  let nextUsage: { traffic_bytes: number | null; device_limit: number | null; throttle_kbps: number | null } | null = null
  if (plan?.kind === 'subscription' && sub.oldUsage && state !== 'ended') {
    const candidate = {
      traffic_bytes: plan.trafficBytes,
      device_limit: plan.max_devices,
      throttle_kbps: plan.throttle_kbps,
    }
    const same =
      candidate.traffic_bytes === usage.traffic_bytes &&
      candidate.device_limit === usage.device_limit &&
      candidate.throttle_kbps === usage.throttle_kbps
    nextUsage = same ? null : candidate
  }
  return {
    id: sub.id,
    plan_id: sub.plan_id,
    price_id: sub.price_id,
    plan_name: sub.plan_name,
    plan_kind: plan?.kind ?? 'subscription',
    plan_version: sub.plan_version,
    status: sub.status,
    state,
    current_period_start: sub.current_period_start,
    current_period_end: sub.current_period_end,
    amount: sub.amount,
    validity_days: validityDays,
    quotas: [
      {
        metric: 'traffic.bytes',
        limit,
        bonus_bytes: bonus,
        consumed,
        remaining,
        period: quotaPeriod,
        period_start: zoneMidnight(sub.days[0]!.date),
        period_end: quotaEnd,
      },
    ],
    device_limit: sub.deviceLimit,
    online_devices: sub.online,
    traffic_limit: limit,
    bonus_bytes: bonus,
    traffic_used: consumed,
    permanent: subPermanent(sub),
    resets_used: sub.resetsUsed,
    reset_limit: plan?.reset?.limit ?? null,
    reset_price: plan?.reset?.price ?? null,
    boosts: plan?.kind === 'subscription' ? (plan.boosts ?? []).map((b) => ({ traffic_bytes: b.bytes, price: b.price })) : [],
    next_reset_at: plan?.kind === 'subscription' ? sub.resetAt : null,
    renewable,
    stackable,
    renewal_price:
      plan?.kind === 'subscription'
        ? {
            id: price.id,
            unit_amount: price.unit_amount,
            billing_interval: price.billing_interval,
            interval_count: price.interval_count,
            available: price.available,
          }
        : null,
    label: sub.label,
    client_name: clientName(sub),
    changeable,
    renew_until: renewUntil,
    usage,
    next_usage: nextUsage,
    is_trial: sub.trial ?? false,
    paused_at: sub.pausedBy ? new Date(mockNow() - 2 * 86_400_000).toISOString() : null,
    paused_by: sub.pausedBy ?? null,
  }
}

export { zoneMidnight }
