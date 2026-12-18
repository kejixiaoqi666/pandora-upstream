import { randomUUID } from 'node:crypto'
import type { MockResult } from '../types.ts'
import { addInterval } from './billing-placement.ts'
import { currentOf, plans, trafficOf } from './plans-store.ts'
import { seedOrders, setOrderSource, userStore, type Sub, type User } from './users.ts'
import { mockNow, mockDate } from '../clock.ts'

/** users.ts 的 Sub 与订单视图现在还带这几个旧字段（币种、流量包），那边删掉后这里一并删；用展开写进去，那边删了也不报多余属性 */
const LEGACY_SUB_FIELDS = { currency: 'CNY' }
const LEGACY_ORDER_FIELDS = { currency: 'CNY' }

const MIN = 60_000
const DAY = 86_400_000
const iso = (msAgo: number) => new Date(mockNow() - msAgo).toISOString()
/** 不早于本地今天零点：渠道卡「今日成交」在凌晨启动时也有数 */
const todayIso = (msAgo: number) => {
  const midnight = mockDate()
  midnight.setHours(0, 0, 1, 0)
  return new Date(Math.min(mockNow(), Math.max(midnight.getTime(), mockNow() - msAgo))).toISOString()
}
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
export const isUuid = (v: string | undefined): v is string => !!v && UUID.test(v)
export const err = (status: number, code: string, message: string, fields?: Record<string, string>): MockResult => ({ status, body: { error: { code, message, ...(fields ? { fields } : {}) } } })
export const invalid = (fields: Record<string, string>) => err(422, 'validation_failed', '请求参数校验未通过', fields)
export const NOT_FOUND = err(404, 'not_found', '资源不存在或无权访问')

/** 本地日期 YYYY-MM-DD（假后端把本机时区当租户时区） */
export function todayLocal(at = mockDate()): string {
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${at.getFullYear()}-${pad(at.getMonth() + 1)}-${pad(at.getDate())}`
}

// ===========================================================================
// 渠道：后端适配器只有 epay，外加系统内置的 offline
// ===========================================================================
export interface Provider {
  id: string
  code: string
  adapter: string
  display_name: string
  enabled: boolean
  accepting_new: boolean
  routing_role: 'primary' | 'normal' | 'backup'
  has_credentials: boolean
  base_url: string
  notify_domain: string
  // 非机密配置（Go 无 omitempty）：methods 是 config.methods 原样，没配为空数组
  submit_path: string
  api_path: string
  methods: string[]
  default_method: string
  allow_private_host: boolean
  // 最低付款额（分，渠道 config 的 min_amount）：epay 默认 100；offline 没有这个概念，回 0
  min_amount: number
  fee_fixed: number
  fee_percent: string
}
export const paymentSettings = { notify_base_url: '' }
export const PUBLIC_BASE_URL = 'http://panel.example.test'

function effectiveNotifyBase(): string {
  const v = paymentSettings.notify_base_url.trim().replace(/\/+$/, '')
  return v || PUBLIC_BASE_URL
}

export { effectiveNotifyBase }

export function notifyUrlForProvider(code: string): string {
  if (code === 'offline') return ''
  return `${effectiveNotifyBase()}/v1/webhooks/payments/${code}`
}
const epayPaths = { notify_domain: '', submit_path: '/submit.php', api_path: '/api.php', allow_private_host: false, min_amount: 100 }
const noConfig = { notify_domain: '', submit_path: '', api_path: '', methods: [], default_method: '', allow_private_host: false, min_amount: 0 }
export const providers: Provider[] = [
  { id: randomUUID(), code: 'epay', adapter: 'epay', display_name: '聚合收银台', routing_role: 'primary', enabled: true, accepting_new: true, has_credentials: true, base_url: 'https://pay.example.com', ...epayPaths, methods: ['alipay', 'wxpay'], default_method: 'alipay', fee_fixed: 0, fee_percent: '0.00' },
  // payctl 早期建的渠道：只有 default_method、没有 methods
  { id: randomUUID(), code: 'epay_backup', adapter: 'epay', display_name: '易支付二号', routing_role: 'backup', enabled: true, accepting_new: false, has_credentials: false, base_url: 'https://pay2.example.com', ...epayPaths, methods: [], default_method: 'alipay', fee_fixed: 0, fee_percent: '0.00' },
  { id: randomUUID(), code: 'btcpay', adapter: 'btcpay', display_name: 'BTCPay', routing_role: 'normal', enabled: true, accepting_new: false, has_credentials: true, base_url: 'https://btcpay.example.com', notify_domain: '', submit_path: '', api_path: '', methods: [], default_method: '', allow_private_host: false, min_amount: 100, fee_fixed: 0, fee_percent: '1.00' },
  { id: randomUUID(), code: 'offline', adapter: 'offline', display_name: '线下收款', routing_role: 'normal', enabled: true, accepting_new: false, has_credentials: true, base_url: '', ...noConfig, fee_fixed: 0, fee_percent: '0.00' },
]
/** 站点最低付款额（分，billing.minPaymentSQL）：启用且收新单的渠道里最小的 min_amount；一个都没有为 0 */
export function siteMinPayment(): number {
  const mins = providers.filter((p) => p.enabled && p.accepting_new).map((p) => p.min_amount)
  return mins.length ? Math.min(...mins) : 0
}
/** 凭据单独存：密钥与 Webhook 密钥只写不读，providerView 只回显商户号和 has_* 标记（与 Go 的列表一致） */
export const providerSecrets = new Map<string, { merchant_id: string; key: string; webhook_secret?: string }>([
  [providers[0]!.id, { merchant_id: '1001', key: 'mock-key-epay' }],
  [providers[2]!.id, { merchant_id: 'STORE1', key: 'mock-api-key', webhook_secret: 'mock-hook' }],
])
/** 密钥与 Webhook 密钥最近一次由谁、何时改（Go 与凭据一起封存的 *_changed_at / *_changed_by）；种子里 BTCPay 的两项早于这项记录，没有 */
export const providerSecretMeta = new Map<string, Partial<Record<'key' | 'webhook_secret', { at: string; by: string }>>>([
  [providers[0]!.id, { key: { at: iso(3 * DAY), by: 'admin@example.test' } }],
])
/** 记一次密钥修改：只记真改了的那项 */
export function stampSecrets(id: string, before: { key?: string; webhook_secret?: string }, after: { key?: string; webhook_secret?: string }, by: string) {
  const meta = providerSecretMeta.get(id) ?? {}
  const at = mockDate().toISOString()
  if (after.key !== before.key) meta.key = { at, by }
  if (after.webhook_secret !== before.webhook_secret) meta.webhook_secret = { at, by }
  providerSecretMeta.set(id, meta)
}
/** 同 Go crypto.SecretTail：不足 8 个字符不回末位 */
const secretTail = (s: string) => ([...s].length < 8 ? '' : [...s].slice(-4).join(''))
const secretInfo = (plain: string | undefined, meta: { at: string; by: string } | undefined) =>
  plain ? { last4: secretTail(plain), updated_at: meta?.at ?? null, updated_by: meta?.by ?? null } : null
const providerName = (code: string) => providers.find((p) => p.code === code)?.display_name ?? code

// ===========================================================================
// 订单
// ===========================================================================
interface Intent {
  id: string
  provider_code: string
  method: string
  amount: number
  surcharge_amount: number
  status: string
  provider_ref: string | null
  expires_at: string | null
  created_at: string
  updated_at: string
}
interface Payment {
  id: string
  payment_intent_id: string | null
  provider_code: string
  provider_payment_id: string
  amount: number
  surcharge_amount: number
  fee_amount: number
  status: string
  method: string | null
  paid_at: string
}
interface Item {
  id: string
  plan_id: string | null
  price_id: string | null
  product_name: string
  plan_name: string | null
  plan_version: number | null
  interval: string | null
  interval_count: number | null
  quantity: number
  unit_amount: number
}

export interface Order {
  id: string
  order_no: string
  user_id: string
  user_email: string
  kind: string
  status: string
  subtotal_amount: number
  discount_amount: number
  total_amount: number
  balance_applied: number
  payable_amount: number
  paid_amount: number
  state_version: number
  manual_reason: string | null
  created_by: string | null
  created_by_email: string | null
  subscription_id: string | null
  /** 下单来源（00237）：'' 是旧单 */
  source: string
  source_detail: string
  created_at: string
  updated_at: string
  paid_at: string | null
  expires_at: string | null
  fulfilled_at: string | null
  cancelled_at: string | null
  expired_at: string | null
  cancel_reason: string | null
  items: Item[]
  intents: Intent[]
  payments: Payment[]
}

let seq = 3300
export const nextOrderNo = () => `PD${todayLocal().slice(2).replaceAll('-', '')}${String(++seq).padStart(4, '0')}`

function blank(u: User, over: Partial<Order>): Order {
  const at = over.created_at ?? iso(0)
  return {
    id: randomUUID(),
    order_no: nextOrderNo(),
    user_id: u.id,
    user_email: u.email,
    kind: 'new',
    status: 'pending_payment',
    subtotal_amount: 0,
    discount_amount: 0,
    total_amount: 0,
    balance_applied: 0,
    payable_amount: 0,
    paid_amount: 0,
    state_version: 1,
    manual_reason: null,
    created_by: null,
    created_by_email: null,
    subscription_id: null,
    source: '',
    source_detail: '',
    created_at: at,
    updated_at: at,
    paid_at: null,
    expires_at: null,
    fulfilled_at: null,
    cancelled_at: null,
    expired_at: null,
    cancel_reason: null,
    items: [],
    intents: [],
    payments: [],
    ...over,
  }
}

export function intentFor(o: Order, code: string, status: string, at: string, over: Partial<Intent> = {}): Intent {
  const defaultMethod = code === 'epay' || code === 'epay_backup' ? 'alipay' : ''
  return { id: randomUUID(), provider_code: code, amount: o.payable_amount, surcharge_amount: 0, status, provider_ref: `${code.toUpperCase()}${o.order_no.slice(2)}`, expires_at: new Date(Date.parse(at) + 30 * MIN).toISOString(), created_at: at, updated_at: at, ...over, method: over.method ?? defaultMethod }
}

export function paymentFor(o: Order, code: string, intent: Intent | null, at: string, ref?: string): Payment {
  const surcharge = intent?.surcharge_amount ?? 0
  const amount = intent?.amount ?? o.payable_amount
  const method = code === 'offline' ? 'offline' : intent ? intent.method || null : 'alipay'
  return { id: randomUUID(), payment_intent_id: intent?.id ?? null, provider_code: code, provider_payment_id: ref ?? `${code}:${o.order_no}`, amount, surcharge_amount: surcharge, fee_amount: code === 'offline' ? 0 : Math.round(amount * 0.006), status: 'succeeded', method, paid_at: at }
}

const planItem = (planId: string | null, name: string, amount: number, interval = 'month', count = 1): Item => ({
  id: randomUUID(),
  plan_id: planId,
  price_id: null,
  product_name: name,
  plan_name: planId ? name : null,
  plan_version: planId ? 2 : null,
  interval: planId ? interval : null,
  interval_count: planId ? count : null,
  quantity: 1,
  unit_amount: amount,
})


export const orders: Order[] = []

// ---- 种子一：users.ts 的每条订阅一张订单（同 id，用户抽屉的深链落在这里）---------------
for (const u of userStore) {
  for (const s of seedOrders(u)) {
    const expired = s.status === 'expired'
    const o = blank(u, {
      id: s.id,
      order_no: s.order_no,
      kind: s.kind,
      status: s.status,
      subtotal_amount: s.total_amount,
      total_amount: s.total_amount,
      payable_amount: s.payable_amount,
      paid_amount: s.paid_amount,
      created_at: s.created_at,
      updated_at: s.paid_at ?? s.created_at,
      paid_at: s.paid_at,
      fulfilled_at: s.paid_at,
      expires_at: new Date(Date.parse(s.created_at) + 30 * MIN).toISOString(),
      expired_at: expired ? new Date(Date.parse(s.created_at) + 30 * MIN).toISOString() : null,
      subscription_id: expired ? null : s.sub_id,
      state_version: expired ? 2 : 3,
      items: [planItem(s.plan_id, s.plan_name, s.total_amount)],
    })
    if (s.provider_code) {
      const intent = intentFor(o, s.provider_code, expired ? 'expired' : 'succeeded', s.created_at)
      o.intents.push(intent)
      if (s.paid_at) o.payments.push(paymentFor(o, s.provider_code, intent, s.paid_at))
    }
    orders.push(o)
  }
}

// ---- 种子二：设计稿要看的各种情形，挂在固定的种子用户上 --------------------------------
const U = (i: number) => userStore[i]!
const std = plans[0]!
const pro = plans[1] ?? std
const OPS = { created_by: randomUUID(), created_by_email: 'ops@example.test' }

function add(u: User, over: Partial<Order>, then?: (o: Order) => void): Order {
  const o = blank(u, { subtotal_amount: over.total_amount ?? 0, ...over })
  if (o.items.length === 0 && o.kind !== 'topup') o.items.push(planItem(pro.id, pro.name, o.subtotal_amount))
  then?.(o)
  orders.push(o)
  return o
}
const paidVia = (code: string, method?: string) => (o: Order) => {
  const i = intentFor(o, code, 'succeeded', o.created_at, method ? { method } : {})
  o.intents.push(i)
  o.payments.push(paymentFor(o, code, i, o.created_at))
}
const done = (at: string) => ({ created_at: at, updated_at: at, paid_at: at, fulfilled_at: at, state_version: 3 })

// 待支付：等回调、首笔失败、人工开的待用户支付（还没发起支付）
add(U(7), { total_amount: 2500, payable_amount: 2500, created_at: iso(4 * MIN), expires_at: iso(-26 * MIN), items: [planItem(std.id, std.name, 2500)] }, (o) =>
  o.intents.push(intentFor(o, 'epay', 'requires_action', iso(3 * MIN))),
)
add(U(7), { kind: 'topup', total_amount: 10000, payable_amount: 10000, created_at: iso(9 * MIN), expires_at: iso(-21 * MIN) }, (o) =>
  o.intents.push(intentFor(o, 'epay', 'cancelled', iso(8 * MIN))),
)
add(U(3), { total_amount: 4500, payable_amount: 4500, created_at: iso(15 * MIN), expires_at: iso(-15 * MIN), manual_reason: '对公转账客户，先开单再付款', ...OPS })
// 超时未支付（仪表盘「超时未支付订单」数的就是这两张）：创建超过 30 分钟、过期作业还没处理，像是回调丢了
add(U(9), { total_amount: 4500, payable_amount: 4500, created_at: iso(2 * 60 * MIN), expires_at: iso(90 * MIN), items: [planItem(pro.id, pro.name, 4500)] }, (o) =>
  o.intents.push(intentFor(o, 'epay', 'requires_action', iso(2 * 60 * MIN - MIN))),
)
add(U(6), { total_amount: 2500, payable_amount: 2500, created_at: iso(6 * 60 * MIN), expires_at: iso(5 * 60 * MIN + 30 * MIN), items: [planItem(std.id, std.name, 2500)] }, (o) =>
  o.intents.push(intentFor(o, 'epay_backup', 'requires_action', iso(6 * 60 * MIN - 2 * MIN))),
)
add(U(11), { total_amount: 69000, payable_amount: 69000, created_at: iso(22 * MIN), expires_at: iso(-8 * MIN), state_version: 2, items: [planItem(pro.id, pro.name, 69000, 'year')] }, (o) =>
  o.intents.push(intentFor(o, 'epay', 'requires_action', iso(21 * MIN))),
)
// 已支付：余额全额、微信、叠加、流量重置、充值
add(U(5), { status: 'fulfilled', total_amount: 6900, balance_applied: 6900, ...done(iso(3 * 60 * MIN)), items: [planItem(std.id, std.name, 6900, 'month', 3)] })
add(U(4), { status: 'fulfilled', total_amount: 8900, payable_amount: 8900, paid_amount: 8900, ...done(iso(5 * 60 * MIN)), items: [planItem(pro.id, pro.name, 8900)] }, paidVia('epay_backup'))
add(U(1), { kind: 'stack', status: 'fulfilled', total_amount: 9900, payable_amount: 9900, paid_amount: 9900, ...done(todayIso(8 * 60 * MIN)), items: [planItem(std.id, std.name, 9900)] }, paidVia('epay'))
add(
  U(1),
  {
    kind: 'traffic_reset',
    status: 'fulfilled',
    total_amount: 1800,
    payable_amount: 1800,
    paid_amount: 1800,
    ...done(todayIso(6 * 60 * MIN)),
    items: [
      {
        id: randomUUID(),
        plan_id: std.id,
        price_id: null,
        product_name: `流量重置 · ${std.name}`,
        plan_name: std.name,
        plan_version: null,
        interval: null,
        interval_count: null,
        quantity: 1,
        unit_amount: 1800,
      },
    ],
  },
  paidVia('epay'),
)
// 独立节点购买单（后台「订单 › 独立节点」页签看这一类）：订单项是节点商品，不挂套餐
add(
  U(1),
  {
    kind: 'node',
    status: 'fulfilled',
    total_amount: 3000,
    payable_amount: 3000,
    paid_amount: 3000,
    ...done(todayIso(4 * 60 * MIN)),
    items: [
      {
        id: randomUUID(),
        plan_id: null,
        price_id: null,
        product_name: '独享日本家宽',
        plan_name: '独享日本家宽',
        plan_version: null,
        interval: 'month',
        interval_count: 1,
        quantity: 1,
        unit_amount: 3000,
      },
    ],
  },
  paidVia('epay'),
)
add(U(13), { status: 'fulfilled', total_amount: 4500, payable_amount: 4500, paid_amount: 4500, ...done(iso(20 * 60 * MIN)), items: [planItem(std.id, std.name, 4500)] }, paidVia('epay'))
add(U(9), { kind: 'topup', status: 'paid', total_amount: 20000, payable_amount: 20000, paid_amount: 20000, ...done(iso(DAY)), fulfilled_at: null, state_version: 2 }, (o) => {
  o.intents.push(intentFor(o, 'epay', 'cancelled', iso(DAY + 2 * MIN)))
  paidVia('epay', 'wxpay')(o)
})
// 人工：赠送（全额减免）、线下已收款（offline 入账没有支付尝试）
add(U(2), { status: 'fulfilled', subtotal_amount: 4500, discount_amount: 4500, total_amount: 0, ...done(iso(2 * DAY)), manual_reason: '工单 TK20260920 补偿一个月', ...OPS })
add(
  U(6),
  { status: 'fulfilled', total_amount: 69000, payable_amount: 69000, paid_amount: 69000, ...done(iso(3 * DAY)), manual_reason: '企业客户对公转账，年付', ...OPS, items: [planItem(pro.id, pro.name, 69000, 'year')] },
  (o) => o.payments.push(paymentFor(o, 'offline', null, o.created_at, 'offline:ICBC-20260921-0088')),
)
// 已取消
add(U(8), { status: 'cancelled', total_amount: 2500, payable_amount: 2500, created_at: iso(4 * DAY), cancelled_at: iso(4 * DAY - 10 * MIN), cancel_reason: '用户重复下单，保留另一张', state_version: 2 }, (o) =>
  o.intents.push(intentFor(o, 'epay', 'cancelled', o.created_at)),
)
// 已过期：用户没在 30 分钟内付款，之后钱才到（挂账「订单取消后到账」的来源）
for (const [i, days, amount] of [[14, 12, 4500], [15, 40, 6800]] as const)
  add(U(i), { status: 'expired', total_amount: amount, payable_amount: amount, created_at: iso(days * DAY + 60 * MIN), expires_at: iso(days * DAY + 30 * MIN), expired_at: iso(days * DAY + 30 * MIN), state_version: 2 }, (o) =>
    o.intents.push(intentFor(o, 'epay', 'expired', o.created_at)),
  )
// 续费单付款时订阅已结束（R117，只有手工 SQL 造得出）：一张已过期、钱早进了挂账；
// 一张还待支付，标记已付会进挂账并回 409
const ineligibleRenewal = add(U(16), { kind: 'renewal', status: 'expired', total_amount: 4500, payable_amount: 4500, created_at: iso(6 * DAY + 60 * MIN), expires_at: iso(6 * DAY + 30 * MIN), expired_at: iso(6 * DAY + 30 * MIN), state_version: 2 }, (o) =>
  o.intents.push(intentFor(o, 'epay', 'expired', o.created_at)),
)
const endedRenewal = add(U(17), { kind: 'renewal', total_amount: 4500, payable_amount: 4500, created_at: iso(12 * MIN), expires_at: iso(-18 * MIN) })
/** 订阅已结束的待支付续费 / 变更单（假后端没有订阅状态机，用这张名单代替） */
export const subscriptionEnded = new Set<string>([endedRenewal.id])

/** 仪表盘 orders_pending_stale 的口径（契约后台-01）：pending_payment 且创建超过 thresholdMs 仍未被过期作业处理 */
export const stalePendingCount = (thresholdMs: number, now = mockNow()) => orders.filter((o) => o.status === 'pending_payment' && now - Date.parse(o.created_at) > thresholdMs).length

// ---- 种子的下单来源：人工单记后台；其余按序轮到网页、客户端、接口，最早的几张当记来源之前的旧单 ----
{
  const looks: Array<[string, string]> = [
    ['web', 'panel.example.com'],
    ['client', 'Clash Verge'],
    ['web', 'panel.example.com'],
    ['client', 'Shadowrocket'],
    ['api', ''],
  ]
  const byTime = [...orders].sort((a, b) => a.created_at.localeCompare(b.created_at))
  byTime.forEach((o, i) => {
    if (o.manual_reason !== null) {
      o.source = 'admin'
      return
    }
    if (i < 3) return
    const [source, detail] = looks[i % looks.length]!
    o.source = source
    o.source_detail = detail
  })
}

export const findOrder = (id: string | undefined) => (isUuid(id) ? orders.find((o) => o.id === id) : undefined)

// ---------------------------------------------------------------------------
// 视图：列表行（首项快照）、详情、支付记录
// ---------------------------------------------------------------------------
export function orderRow(o: Order) {
  const first = o.items[0]
  const pay = o.payments.at(-1) ?? null
  const code = pay?.provider_code ?? o.intents.at(-1)?.provider_code ?? null
  return {
    id: o.id,
    order_no: o.order_no,
    user_email: o.user_email,
    kind: o.kind,
    status: o.status,
    total_amount: o.total_amount,
    payable_amount: o.payable_amount,
    paid_amount: o.paid_amount,
    balance_applied: o.balance_applied,
    created_at: o.created_at,
    paid_at: o.paid_at,
    provider_code: code,
    provider_name: code ? providerName(code) : null,
    method: pay?.method ?? null,
    plan_name: first ? (first.plan_name ?? first.product_name) : '',
    interval: first?.interval ?? '',
    interval_count: first?.interval_count ?? 0,
    item_count: o.items.length,
    // R95 / R114：manual_reason 非空即人工单，与详情「来源」同口径
    manual: o.manual_reason !== null,
    source: o.source,
    source_detail: o.source_detail,
  }
}

export function orderDetail(o: Order) {
  return {
    ...orderRow(o),
    user_id: o.user_id,
    state_version: o.state_version,
    subtotal_amount: o.subtotal_amount,
    discount_amount: o.discount_amount,
    coupon_id: null,
    manual_reason: o.manual_reason,
    created_by: o.created_by,
    created_by_email: o.created_by_email,
    subscription_id: o.subscription_id,
    expires_at: o.expires_at,
    fulfilled_at: o.fulfilled_at,
    cancelled_at: o.cancelled_at,
    expired_at: o.expired_at,
    cancel_reason: o.cancel_reason,
    updated_at: o.updated_at,
    items: o.items.map((i) => ({
      ...i,
      plan_version_id: i.plan_id ? randomUUIDFor(`${i.plan_id}-v${i.plan_version}`) : null,
      snapshot_entitlements: [],
      snapshot_quotas: [],
      line_amount: i.unit_amount * i.quantity,
      created_at: o.created_at,
    })),
  }
}

export function orderHistory(o: Order) {
  return {
    payment_intents: o.intents.map((i) => ({ ...i, method: i.method || null, provider_name: providerName(i.provider_code) })),
    payments: o.payments.map((p) => ({ ...p, provider_name: providerName(p.provider_code) })),
  }
}

/** 稳定的伪 uuid（订单项的 product / 版本 id 只是展示用） */
function randomUUIDFor(seed: string): string {
  let h = 2166136261
  for (const ch of seed) h = Math.imul(h ^ ch.charCodeAt(0), 16777619) >>> 0
  const hex = (n: number) => (n >>> 0).toString(16).padStart(8, '0')
  const a = hex(h)
  const b = hex(Math.imul(h, 2654435761))
  return `${a}-${b.slice(0, 4)}-4${b.slice(5, 8)}-8${a.slice(1, 4)}-${b}${a.slice(0, 4)}`
}

// 用户抽屉的「最近订单」与统计取这份订单表（users.ts 的详情按它出）
setOrderSource((userId) =>
  orders
    .filter((o) => o.user_id === userId)
    .sort((a, b) => b.created_at.localeCompare(a.created_at))
    .map((o) => ({ ...orderRow(o), ...LEGACY_ORDER_FIELDS })),
)

// ---------------------------------------------------------------------------
// 履约：赠送、线下已收款、标记已支付之后给用户开一条订阅（与后端开通同一时刻）。
// 后台开单落在已有订阅上（续费 / 换套餐）时，建单处先在 pendingEffects 里登记落点，履约时按它办：
// 续费把那份往后推，换套餐就地改成新套餐（链接不变）并把没用完的价值退进余额
// ---------------------------------------------------------------------------
export interface PlacementEffect {
  kind: 'renew' | 'stack' | 'change'
  subscriptionId: string
  /** change：原套餐没用完的部分与退进余额的部分 */
  credit: number
  refund: number
}
export const pendingEffects = new Map<string, PlacementEffect>()

function applyEffect(o: Order, u: User, fx: PlacementEffect, at: string): void {
  const sub = u.subs.find((x) => x.id === fx.subscriptionId)
  const item = o.items[0]
  if (!sub || !item) return
  const interval = item.interval ?? 'month'
  const count = item.interval_count ?? 1
  const now = Date.parse(at)
  const live = sub.status === 'active'
  const plan = plans.find((p) => p.id === item.plan_id)
  const version = plan ? currentOf(plan) : undefined
  if (fx.kind === 'renew' || fx.kind === 'stack') {
    // 生效中的接在原到期日后；过期 30 天内的从付款起算（恢复使用）
    const from = live && sub.current_period_end ? Date.parse(sub.current_period_end) : now
    sub.current_period_end = addInterval(from, interval, count).toISOString()
    if (!live) Object.assign(sub, { status: 'active', current_period_start: at, traffic_used: 0 })
    if (fx.kind === 'stack' && version) {
      const add = trafficOf(version)
      if (add) sub.traffic_limit = (sub.traffic_limit ?? 0) + add
    }
  } else {
    if (plan) {
      Object.assign(sub, {
        plan_id: plan.id,
        plan_name: plan.name,
        plan_version: version?.version ?? 1,
        amount: item.unit_amount,
        traffic_limit: version ? trafficOf(version) : null,
        plan_max_devices: version?.max_devices ?? null,
      })
    }
    Object.assign(sub, { status: 'active', current_period_start: at, current_period_end: addInterval(now, interval, count).toISOString(), traffic_used: 0 })
    u.balance += fx.refund
  }
  o.subscription_id = sub.id
}

export function fulfil(o: Order, at: string): void {
  const u = userStore.find((x) => x.id === o.user_id)
  const item = o.items[0]
  const plan = plans.find((p) => p.id === item?.plan_id)
  o.status = 'fulfilled'
  o.fulfilled_at = at
  const fx = pendingEffects.get(o.id)
  if (fx && u) {
    pendingEffects.delete(o.id)
    applyEffect(o, u, fx, at)
    return
  }
  if (!u || !item || !plan) return
  const version = currentOf(plan)
  const traffic = version ? trafficOf(version) : null
  const sub: Sub = {
    id: randomUUID(),
    label: null,
    plan_id: plan.id,
    plan_name: plan.name,
    plan_version: version?.version ?? 1,
    status: 'active',
    current_period_start: at,
    current_period_end: new Date(Date.parse(at) + (item.interval === 'year' ? 365 : 30 * (item.interval_count ?? 1)) * DAY).toISOString(),
    permanent: false,
    amount: o.total_amount,
    traffic_limit: traffic,
    traffic_used: 0,
    device_limit_override: null,
    plan_max_devices: version?.max_devices ?? null,
    online_devices: 0,
    created_at: at,
    token: `tk-manual-${o.order_no}`,
    ...LEGACY_SUB_FIELDS,
  }
  u.subs.push(sub)
  o.subscription_id = sub.id
}

// ===========================================================================
// 待处理到账（保留规则 6）：订单取消后才到账、续费或变更时订阅已结束、或超额扣款的钱，挂在 suspense 科目
// ===========================================================================
export interface LateCase {
  id: string
  case_kind: 'released_order' | 'excess_capture' | 'ineligible_subscription' | 'archived_plan' | 'refund_before_success'
  status: 'suspense' | 'applied' | 'refunded'
  amount: number
  order: Order
  received_at: string
  resolved_at?: string
  resolution_reason?: string
}
const cancelledOrder = orders.find((o) => o.status === 'cancelled')!
// 种子二里的两张过期单（种子一里的过期单都是随订阅生成的，不一定有）
const expiredOrders = orders.filter((o) => o.status === 'expired').slice(-2)
const lateSeed = (kind: LateCase['case_kind'], o: Order, amount: number, days: number, over: Partial<LateCase> = {}): LateCase => ({
  id: randomUUID(),
  case_kind: kind,
  status: 'suspense',
  amount,
  order: o,
  received_at: iso(days * DAY + 37 * MIN),
  ...over,
})
export const lateCases: LateCase[] = [
  lateSeed('released_order', cancelledOrder, 2500, 4),
  lateSeed('released_order', expiredOrders[0] ?? cancelledOrder, 4500, 12),
  lateSeed('excess_capture', cancelledOrder, 1200, 33),
  lateSeed('released_order', expiredOrders[1] ?? cancelledOrder, 6800, 40),
  lateSeed('ineligible_subscription', ineligibleRenewal, 4500, 6),
  lateSeed('excess_capture', orders.find((o) => o.kind === 'topup' && o.status === 'paid') ?? cancelledOrder, 1000, 21, {
    status: 'applied',
    resolved_at: iso(20 * DAY),
    resolution_reason: '用户确认多付，转入余额',
  }),
]

export function lateView(c: LateCase) {
  return {
    id: c.id,
    case_kind: c.case_kind,
    status: c.status,
    amount: c.amount,
    order_no: c.order.order_no,
    order_status: c.order.status,
    user_id: c.order.user_id,
    user_email: c.order.user_email,
    received_at: c.received_at,
    // omitempty：没处理的不带这两个键
    ...(c.resolved_at ? { resolved_at: c.resolved_at } : {}),
    ...(c.resolution_reason ? { resolution_reason: c.resolution_reason } : {}),
  }
}

// 方式健康按独立用户取样，不从包含未支付的渠道终态统计推算。
const routeSamples = new Map([
  ['epay:alipay', { state: 'healthy', reason: '', weight: 100, samples: 19, successes: 18 }],
  ['epay:wxpay', { state: 'degraded', reason: '渠道响应超时', weight: 25, samples: 9, successes: 3, last_issue_at: iso(6 * MIN) }],
  ['epay_backup:alipay', { state: 'paused', reason: '连续下单失败', weight: 0, samples: 5, successes: 0, last_issue_at: iso(15 * MIN) }],
  ['btcpay:btc', { state: 'recovering', reason: '渠道暂时不可用', weight: 10, samples: 4, successes: 2, last_issue_at: iso(32 * MIN) }],
])

// ===========================================================================
// 渠道卡统计（R66）：今日成交按币种、近 24 小时成功率、最近回调
// ===========================================================================
export function providerView(p: Provider) {
  const methods = p.adapter === 'btcpay' ? ['btc'] : p.methods.length ? p.methods : [p.default_method]
  const today = todayLocal()
  const pays = orders.flatMap((o) => o.payments).filter((x) => x.provider_code === p.code)
  let todayTotal = 0
  for (const x of pays) if (x.status === 'succeeded' && todayLocal(new Date(x.paid_at)) === today) todayTotal += x.amount
  const since = mockNow() - DAY
  const terminal = orders
    .flatMap((o) => o.intents)
    .filter((i) => i.provider_code === p.code && Date.parse(i.created_at) >= since && ['succeeded', 'cancelled', 'expired'].includes(i.status))
  const last = pays.map((x) => x.paid_at).sort().at(-1) ?? null
  const sec = providerSecrets.get(p.id)
  const has_webhook_secret = (p.adapter === 'btcpay' || p.adapter === 'coinbase') && !!sec?.webhook_secret
  const fee_percent = /^\d+(\.\d{1,2})?$/.test(p.fee_percent) ? Number(p.fee_percent).toFixed(2) : p.fee_percent
  return {
    ...p,
    fee_percent,
    has_webhook_secret,
    key_info: p.adapter === 'offline' ? null : secretInfo(sec?.key, providerSecretMeta.get(p.id)?.key),
    webhook_secret_info: has_webhook_secret ? secretInfo(sec?.webhook_secret, providerSecretMeta.get(p.id)?.webhook_secret) : null,
    merchant_id: sec?.merchant_id ?? '',
    notify_url: notifyUrlForProvider(p.code),
    today: todayTotal,
    success_rate_24h: terminal.length ? terminal.filter((i) => i.status === 'succeeded').length / terminal.length : null,
    last_callback_at: p.code === 'offline' ? null : last,
    routes: p.adapter === 'offline' ? undefined : methods.filter(Boolean).map((method) => ({
      method,
      ...(routeSamples.get(`${p.code}:${method}`) ?? { state: 'healthy', reason: '', weight: 100, samples: 0, successes: 0 }),
    })),
  }
}

// ===========================================================================
// 收入调整（报表口径，只追加）
// ===========================================================================
export interface Adjustment {
  id: string
  amount: number
  reason: string
  effective_on: string
  reversal_of?: string
  created_by: string
  created_by_email: string | null
  created_at: string
}
const adjSeed = (amount: number, reason: string, days: number, email: string | null): Adjustment => ({
  id: randomUUID(),
  amount,
  reason,
  effective_on: todayLocal(new Date(mockNow() - days * DAY)),
  created_by: randomUUID(),
  created_by_email: email,
  created_at: iso(days * DAY),
})
export const adjustments: Adjustment[] = [
  adjSeed(240000, '线下对公转账补录 · 9 月', 12, 'admin@example.test'),
  adjSeed(-1200, '重复扣款退回，渠道已原路退款', 6, 'ops@example.test'),
  adjSeed(31240, '渠道手续费返还 · 8 月', 3, null),
]

export function adjustmentView(a: Adjustment) {
  const { reversal_of, ...rest } = a
  return { ...rest, ...(reversal_of ? { reversal_of } : {}), reversed: adjustments.some((x) => x.reversal_of === a.id) }
}

export const chars = (v: unknown) => (typeof v === 'string' ? [...v.trim()].length : 0)

export const str = (v: unknown) => (typeof v === 'string' ? v : '')
