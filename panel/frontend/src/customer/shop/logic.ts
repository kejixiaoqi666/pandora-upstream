import { formatBytes, moneyInput } from '../../core/format'
import type { OrderStatus, PayMethod, ShopPlan, ShopPrice } from './schemas'

// 分站页的纯逻辑：订单回跳地址、本机记的订单、价格与套餐的写法、付款方式的分行。

// ---------------------------------------------------------------------------
// 付款回跳：服务端拼的回跳地址是 <分站地址>/shop[?s=code]#order=<order_id>。不带 token：回跳地址会经过
// 支付渠道，token 能看到订阅链接。token 只在本机的 localStorage 里，按 order_id 取。
// ---------------------------------------------------------------------------
export interface OrderRef {
  id: string
  token: string
}

export function parseOrderHash(hash: string): string | null {
  const m = /^#order=([0-9A-Za-z-]{1,64})$/.exec(hash)
  return m ? m[1]! : null
}

export const orderHash = (id: string) => `#order=${id}`

// ---------------------------------------------------------------------------
// 本机记的订单（localStorage pandora-shop-orders）：下过的单按 order_id 存，只存查看这张单要的凭据与
// 列表上显示的几项，不存订阅链接。最多留 10 张，新的在前。读不了、存不了就当没有。
// ---------------------------------------------------------------------------
export const ORDERS_KEY = 'pandora-shop-orders'
const MAX_ORDERS = 10

export interface SavedOrder extends OrderRef {
  /** 哪个分站（地址里的 s；自有域名上为空串） */
  s: string
  order_no: string
  plan_name: string
  amount: number
  kind: 'new' | 'renewal'
  /** 下单时刻（本机时间，ISO） */
  at: string
  /** 最近一次看到的状态 */
  status: OrderStatus
}

function storage(): Storage | null {
  try {
    return window.localStorage
  } catch {
    return null
  }
}

export function readOrders(store: Pick<Storage, 'getItem'> | null = storage()): SavedOrder[] {
  try {
    const raw: unknown = JSON.parse(store?.getItem(ORDERS_KEY) ?? '[]')
    if (!Array.isArray(raw)) return []
    return raw.filter((o): o is SavedOrder => typeof o === 'object' && o !== null && typeof o.id === 'string' && /^[0-9a-f]{64}$/.test(o.token) && typeof o.plan_name === 'string' && typeof o.amount === 'number')
  } catch {
    return []
  }
}

/** 记下或更新一张单（按 id），新的放最前 */
export function saveOrder(order: SavedOrder, store: Pick<Storage, 'getItem' | 'setItem'> | null = storage()): SavedOrder[] {
  const next = [order, ...readOrders(store).filter((o) => o.id !== order.id)].slice(0, MAX_ORDERS)
  try {
    store?.setItem(ORDERS_KEY, JSON.stringify(next))
  } catch {
    // 存满或被禁用：这张单只在这次打开的页面里
  }
  return next
}

/** 只改已经记着的那张单的状态；没记着的不加 */
export function updateSavedStatus(id: string, status: OrderStatus, store: Pick<Storage, 'getItem' | 'setItem'> | null = storage()): SavedOrder[] {
  const list = readOrders(store)
  const hit = list.find((o) => o.id === id)
  if (!hit || hit.status === status) return list
  const next = list.map((o) => (o.id === id ? { ...o, status } : o))
  try {
    store?.setItem(ORDERS_KEY, JSON.stringify(next))
  } catch {
    // 同 saveOrder
  }
  return next
}

export const ordersOfShop = (list: readonly SavedOrder[], s: string) => list.filter((o) => o.s === s)

export const STATUS_TEXT: Record<OrderStatus, string> = {
  pending: '待付款',
  paid: '开通中',
  fulfilled: '已开通',
  cancelled: '已取消',
  expired: '已过期',
}
export const STATUS_TONE: Record<OrderStatus, 'info' | 'ok' | 'neutral' | 'warn'> = {
  pending: 'warn',
  paid: 'info',
  fulfilled: 'ok',
  cancelled: 'neutral',
  expired: 'neutral',
}

/** 还没定下来的单：要接着轮询 */
export const isOpen = (s: OrderStatus) => s === 'pending' || s === 'paid'

// ---------------------------------------------------------------------------
// 价格与套餐的写法
// ---------------------------------------------------------------------------
/** 价签：整元不带小数（¥30），否则两位（¥42.60） */
export const money = (minor: number) => (minor % 100 === 0 ? `¥${minor / 100}` : `¥${moneyInput(minor)}`)

/** 「买多久」：1 个月、3 个月、半年、1 年；一次性套餐是有效天数或「永久」 */
export function periodLabel(p: Pick<ShopPrice, 'interval' | 'interval_count' | 'validity_days'>): string {
  if (p.interval === 'one_time') return p.validity_days === null ? '永久' : `${p.validity_days} 天`
  if (p.interval === 'year') return `${p.interval_count} 年`
  if (p.interval_count % 12 === 0) return `${p.interval_count / 12} 年`
  if (p.interval_count === 6) return '半年'
  return `${p.interval_count} 个月`
}

/** 套餐卡上价签后面那一截：/月、/年、/3 个月；一次性为空串 */
export function perPeriod(p: Pick<ShopPrice, 'interval' | 'interval_count' | 'validity_days'>): string {
  if (p.interval === 'one_time') return ''
  if (p.interval === 'month' && p.interval_count === 1) return '/月'
  if ((p.interval === 'year' && p.interval_count === 1) || (p.interval === 'month' && p.interval_count === 12)) return '/年'
  return `/${periodLabel(p)}`
}

/** 每月折多少（只给多个月的订阅档算，便于对比）；算不了为 null */
export function monthly(p: Pick<ShopPrice, 'interval' | 'interval_count' | 'amount'>): number | null {
  if (p.interval === 'one_time') return null
  const months = p.interval === 'year' ? p.interval_count * 12 : p.interval_count
  return months > 1 ? Math.round(p.amount / months) : null
}

/** 套餐卡的标价档：有 1 个月就标它，否则标最便宜的那档 */
export function headlinePrice(plan: Pick<ShopPlan, 'prices'>): ShopPrice | null {
  return plan.prices.find((p) => p.interval === 'month' && p.interval_count === 1) ?? [...plan.prices].sort((a, b) => a.amount - b.amount)[0] ?? null
}

/** 套餐卡上的两条事实：流量、设备数 */
export function planFacts(plan: Pick<ShopPlan, 'kind' | 'traffic_bytes' | 'device_limit'>): string[] {
  const traffic = plan.traffic_bytes === null ? '流量不限' : plan.kind === 'one_time' ? `共 ${formatBytes(plan.traffic_bytes)} 流量` : `每期 ${formatBytes(plan.traffic_bytes)} 流量`
  const devices = plan.device_limit === null ? '设备数不限' : `${plan.device_limit} 台设备同时用`
  return [traffic, devices]
}

const dateText = (iso: string) => {
  const d = new Date(iso)
  return `${d.getFullYear()}年${d.getMonth() + 1}月${d.getDate()}日`
}

/** 订阅现在到哪天：待激活、长期有效、到期日 */
export function expiryText(sub: { expires_at: string | null; activation_pending: boolean }): string {
  if (sub.activation_pending) return 'App 第一次连上后开始计时'
  if (!sub.expires_at) return '长期有效'
  return `${dateText(sub.expires_at)} 到期`
}

/** 续费前查到的那份订阅已经过期了吗 */
export const isExpired = (expiresAt: string | null, now: Date = new Date()) => expiresAt !== null && new Date(expiresAt).getTime() <= now.getTime()

// ---------------------------------------------------------------------------
// 付款方式：每种方式只列第一个能付的渠道（同 common/catalog.ts 的 methodRows）；都付不了时列最低门槛的那条
// ---------------------------------------------------------------------------
export const belowMinimum = (m: Pick<PayMethod, 'min_amount'>, amount: number) => amount > 0 && amount < m.min_amount
export const methodKey = (m: Pick<PayMethod, 'provider' | 'method'>) => `${m.provider}:${m.method}`

export function methodRows(list: readonly PayMethod[], amount: number): PayMethod[] {
  const rows = new Map<string, PayMethod>()
  for (const m of list) {
    const key = m.method || methodKey(m)
    const first = rows.get(key)
    if (!first || (belowMinimum(first, amount) && m.min_amount < first.min_amount)) rows.set(key, m)
  }
  return [...rows.values()]
}

/** 缺省选中：第一个付得了的非链上方式，没有就第一个付得了的 */
export function defaultMethod(rows: readonly PayMethod[], amount: number): PayMethod | null {
  const usable = rows.filter((m) => !belowMinimum(m, amount))
  return usable.find((m) => !m.method.startsWith('usdt')) ?? usable[0] ?? null
}

/** 只认 https 的绝对地址（Telegram 另认 tg://）；不合格的不出按钮 */
export function safeUrl(raw: string, allowTg = false): string | null {
  const s = raw.trim()
  if (!(/^https:\/\//i.test(s) || (allowTg && /^tg:\/\//i.test(s)))) return null
  try {
    new URL(s)
    return s
  } catch {
    return null
  }
}

/** 「添加到 App」打开的地址：自有域名上服务端给的绝对地址，或同源的 /import 路径；别的不出按钮 */
export const addHrefOf = (raw: string) => (/^\/import(?:[?#]|$)/.test(raw) ? raw : safeUrl(raw))
