import { useQuery } from '@tanstack/react-query'
import { isApiError } from '../../../core/api-error'
import { periodMonths, periodOf } from './catalog'
import type { Subscription } from './subscriptions'
import { useApi } from '../../../shell/runtime'

// ---------------------------------------------------------------------------
// POST v1/me/checkout/quote（购买模型设计稿 2.2）：金额与默认值一律由服务端算，前端只在
// with_balance / without_balance 两组数之间切换，不做任何金额运算。
// 字段与 Go order/handler 的 quoteResponse / quoteRowResponse 一一对应，都没有 omitempty：
// 指针字段（各 id、优惠码、明细、周期）为 null 而不缺席。
// ---------------------------------------------------------------------------
export { type BalanceSplit, type Quote, type QuoteRow } from './quote-schema'
import { quoteSchema, type BalanceSplit, type Quote, type QuoteRow } from './quote-schema'

export interface QuoteRequest {
  action: 'new' | 'renew' | 'stack' | 'change' | 'reset' | 'boost' | 'node'
  /** action=node：买（或续）哪个独立节点商品 */
  node_product_id?: string
  subscription_id?: string
  plan_id?: string
  coupon_code?: string
  new_copy?: boolean
}

/** 报价只读、不幂等；as_of 只在 10 分钟内有效，5 分钟重报一次，订单或订阅变了也重报 */
const QUOTE_REFRESH_MS = 5 * 60_000

/**
 * paused：确认页正在建单或已经下了单。这时再报价只会撞上刚下的那张单（409 order_pending，换套餐后是同一个套餐），
 * 所以停住：键不变、已有的报价照旧显示，建单后的失效与实时事件只把它标成过期，退回确认页重新挂载时才重报。
 */
export function useQuote(req: QuoteRequest | null, paused = false) {
  const api = useApi()
  return useQuery({
    queryKey: ['customer', 'quote', req],
    queryFn: ({ signal }) => api.post('v1/me/checkout/quote', quoteSchema, { body: req, signal }),
    enabled: req !== null && !paused,
    refetchInterval: QUOTE_REFRESH_MS,
    retry: false,
    meta: { topics: ['orders.changed', 'subscriptions.changed'] },
  })
}

/** 余额开关在两组数之间切换（Forced 时只能用余额） */
export const balanceSplit = (row: QuoteRow, useBalance: boolean): BalanceSplit => (useBalance || row.with_balance.forced ? row.with_balance : row.without_balance)

/** 建单时带回的报价：as_of 与 expect，服务端按同一套函数重算，任一项不等回 409 quote_changed */
export function expectation(quote: Quote, row: QuoteRow, split: BalanceSplit) {
  return { as_of: quote.as_of, expect: { total: row.total, balance_applied: split.applied, payable: split.payable } }
}

/** 用户端新开一份到了每人份数上限（409）：报价、建单都回，原话显示，不当加载失败 */
export const isSubscriptionLimit = (e: unknown) => isApiError(e, 'subscription_limit_reached')

/**
 * 建单被拒的几种购买特有情形，都是 409，按码与 fields 认、不按文案：金额变了（httpx.CodeQuoteChanged）、同款有没付的单（CodeOrderPending）、
 * 所选价格下架了（conflict 且 fields.reason = price_gone，Go catalog 的 ReasonPriceGone）。
 */
export function purchaseRefusal(error: unknown): 'quote_changed' | 'order_pending' | 'price_gone' | null {
  if (isApiError(error, 'quote_changed')) return 'quote_changed'
  if (isApiError(error, 'order_pending')) return 'order_pending'
  if (isApiError(error, 'conflict') && error.fields.reason === 'price_gone') return 'price_gone'
  return null
}

/** 确认页建单被拒时显示什么：文案原样，order_pending 另带那张单与它是否已超过付款期限 */
export interface RefusalInfo {
  kind: 'order_pending' | 'other'
  text: string
  /** order_pending 的 fields.order_id：那张还没付款的单 */
  orderId?: string
  /** order_pending 的 fields.lapsed：那张已超过付款期限，只能取消、不能再付 */
  lapsed: boolean
}

export function refusalOf(error: unknown, kind: ReturnType<typeof purchaseRefusal>): RefusalInfo {
  const text = error instanceof Error && error.message ? error.message : '没下成单，请稍后再试'
  if (kind !== 'order_pending' || !isApiError(error)) return { kind: 'other', text, lapsed: false }
  return { kind, text, orderId: error.fields.order_id, lapsed: error.fields.lapsed === 'true' }
}

// ---------------------------------------------------------------------------
// 价格档：报价按（订阅，套餐）展开时每个价格档各一条（A 路实现）。列表里每个组合只显示一档：
// 与这一份现在同样长的那档；确认页「买多久」才把三档都摆出来。
// ---------------------------------------------------------------------------
/** 「买多久」按时长排：1 个月、3 个月、半年、1 年，一次性与其余排后 */
const rowMonths = (r: Pick<QuoteRow, 'interval' | 'interval_count'>) => periodMonths(periodOf({ billing_interval: r.interval, interval_count: r.interval_count })) ?? 999
export const sortTiers = (rows: readonly QuoteRow[]) => [...rows].sort((a, b) => rowMonths(a) - rowMonths(b) || a.subtotal - b.subtotal)

/** 默认的一档：地址点名的 → 续费沿用原价格 → 与这一份现在同样长的 → 第一档 */
export function defaultTier(rows: readonly QuoteRow[], sub: Subscription | undefined, requested: string | null): QuoteRow | null {
  const sorted = sortTiers(rows)
  const hit = (pred: (r: QuoteRow) => boolean) => sorted.find(pred) ?? null
  const rp = sub?.renewal_price
  return (
    (requested ? hit((r) => r.price_id === requested) : null) ??
    (rp?.available ? hit((r) => r.price_id === rp.id) : null) ??
    (rp ? hit((r) => r.interval === rp.billing_interval && r.interval_count === rp.interval_count) : null) ??
    sorted[0] ??
    null
  )
}

/** 与给定那档同样长的在售档：所选价格下架（price_gone）重新报价后，按用户原来选的时长改选，没有再按 defaultTier */
export function sameLengthTier(rows: readonly QuoteRow[], like: Pick<QuoteRow, 'interval' | 'interval_count'>): QuoteRow | null {
  return sortTiers(rows).find((r) => r.interval === like.interval && r.interval_count === like.interval_count) ?? null
}


/** 某个（订阅，套餐）组合在列表里显示的那一档 */
export function tierOf(rows: readonly QuoteRow[], sub: Subscription | undefined, match: (r: QuoteRow) => boolean): QuoteRow | undefined {
  return defaultTier(rows.filter(match), sub, null) ?? undefined
}
