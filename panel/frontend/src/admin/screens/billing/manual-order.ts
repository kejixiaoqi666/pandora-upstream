// 人工开单：选套餐与价格、结算方式、校验与请求体、低于最低额的提示、开单后的提示（12-07 从 logic.ts 拆出，只搬不改）

import { formatMoney } from '../../../core/format'
import { periodLabel } from '../plans/logic'
import type { PlanRow } from '../plans/schemas'
import type { PlacementChoice } from './placement'
import type { ManualCreated, Placement } from './schemas'
import { reasonProblem, referenceProblem } from './logic'
import type { Fields } from './logic'

// ===========================================================================
// 人工开单：POST v1/orders/manual（R64 / R74；balance 按 D-C-3（已决，5.A.2）不提供）
// ===========================================================================
export type Settlement = 'grant' | 'pending' | 'offline'

export const SETTLEMENTS: ReadonlyArray<{ value: Settlement; label: string; hint: string }> = [
  { value: 'pending', label: '待用户支付', hint: '生成一张待支付订单，系统会通知用户到用户端「订单」里付款；30 分钟内不付自动过期' },
  { value: 'offline', label: '线下已收款', hint: '已通过转账等方式收到钱：填凭证号，当场入账并开通，同时计收入与佣金' },
  { value: 'grant', label: '赠送（0 元）', hint: '全额减免、当场开通，不计收入' },
]

export interface ManualForm {
  user: { id: string; email: string } | null
  /** `${plan_id}:${price_id}` */
  choice: string
  settlement: Settlement
  reference: string
  reason: string
}

export const emptyManual = (user: ManualForm['user'] = null): ManualForm => ({ user, choice: '', settlement: 'pending', reference: '', reason: '' })

export interface PriceChoice {
  value: string
  label: string
  amount: number
  planId: string
  planName: string
  planKind: PlanRow['kind']
  period: string
}

export interface PlanChoiceGroup {
  planId: string
  planName: string
  planKind: PlanRow['kind']
  prices: PriceChoice[]
}

function pricePeriod(x: PlanRow['prices'][number]): string {
  if (x.billing_interval !== 'one_time') return periodLabel(x.billing_interval, x.interval_count)
  if (x.validity_days === null) return '永久有效'
  return `${x.validity_days} 天有效`
}

/** 在售套餐（已发布、有当前版本）的价格候选，按套餐分组、组内按周期排序。 */
export function planChoiceGroups(plans: readonly PlanRow[]): PlanChoiceGroup[] {
  return plans
    .filter((p) => p.status === 'active' && p.version !== null)
    .map((p) => ({
      planId: p.id,
      planName: p.name,
      planKind: p.kind,
      prices: p.prices
        .filter((x) => x.status === 'active')
        .toSorted((a, b) => {
          if (p.kind === 'one_time') return a.unit_amount - b.unit_amount
          const months = (x: typeof a) => x.billing_interval === 'year' ? x.interval_count * 12 : x.interval_count
          return months(a) - months(b)
        })
        .map((x) => ({
          value: `${p.id}:${x.id}`,
          label: `${pricePeriod(x)} ${formatMoney(x.unit_amount)}`,
          amount: x.unit_amount,
          planId: p.id,
          planName: p.name,
          planKind: p.kind,
          period: pricePeriod(x),
        })),
    }))
    .filter((p) => p.prices.length > 0)
}

/** 兼容调用方：平铺同一批分组后的候选，保留旧的完整显示文案。 */
export function priceChoices(plans: readonly PlanRow[]): PriceChoice[] {
  return planChoiceGroups(plans).flatMap((p) => p.prices.map((x) => ({ ...x, label: `${p.planName} · ${x.period} ${formatMoney(x.amount)}` })))
}

/** 前端预检，键名与后端 fields 一致（user_id / price_id / target / reference / reason） */
export function manualProblems(f: ManualForm, target: PlacementChoice | null): Fields {
  const out: Fields = {}
  if (!f.user) out.user_id = '先搜索并选中一位用户'
  if (!f.choice) out.price_id = '选择套餐与周期'
  else if (f.user && !target) out.target = '先选这单落到哪一份'
  if (f.settlement === 'offline') {
    const r = referenceProblem(f.reference)
    if (r) out.reference = r
  }
  const reason = reasonProblem(f.reason, '开单原因')
  if (reason) out.reason = reason
  return out
}

/** 只在 offline 时带 reference（别的结算方式后端忽略，但 DisallowUnknownFields 之外也不该多发） */
export function manualBody(f: ManualForm, target: PlacementChoice | null) {
  const [plan_id = '', price_id = ''] = f.choice.split(':')
  return {
    user_id: f.user?.id ?? '',
    plan_id,
    price_id,
    reason: f.reason.trim(),
    settlement: f.settlement,
    ...(target ? { target } : {}),
    ...(f.settlement === 'offline' ? { reference: f.reference.trim() } : {}),
  }
}

/** 待支付单低于最低付款额：应付与门槛（分），用来在提交前写明原因 */
interface BelowMinimum {
  due: number
  min: number
}

/**
 * 后台待支付单的应付低于站点最低付款额时，用户没法在线付，服务端回 422 fields.settlement。preview 已经按建单
 * 同一个判定给出每个落点的 due（换套餐先抵原套餐没用完的部分）与 below_minimum，顶层给 min_payment，
 * 页面只把它写成人话、不重算。赠送与线下已收款不走在线支付，不受限
 */
export function manualBelowMinimum(
  settlement: Settlement,
  option: Pick<Placement, 'due' | 'below_minimum'> | undefined,
  minPayment: number | undefined,
): BelowMinimum | null {
  if (settlement !== 'pending' || !option?.below_minimum || !minPayment) return null
  return { due: option.due, min: minPayment }
}

export function belowMinimumText(b: BelowMinimum): string {
  return `这单应付 ${formatMoney(b.due)}，低于支付渠道的最低付款额 ${formatMoney(b.min)}，用户没法在线付。请改用「赠送」或「线下已收款」`
}

/** preview 的请求体：用户、套餐、价格都选好才发；入口订阅（从订阅行点「给这份开单」）只影响默认值 */
export function previewParams(f: ManualForm, entrySubscriptionId: string | null) {
  if (!f.user || !f.choice) return null
  const [plan_id = '', price_id = ''] = f.choice.split(':')
  if (!plan_id || !price_id) return null
  return { user_id: f.user.id, plan_id, price_id, ...(entrySubscriptionId ? { entry_subscription_id: entrySubscriptionId } : {}) }
}

/** 开单成功的提示：按落点说清续了、换了还是新开了，换套餐时带上原订阅剩余价值的去向 */
export function manualCreatedToast(r: ManualCreated, settlement: Settlement, kind: PlacementChoice['kind'] = 'new'): string {
  if (kind === 'change') {
    const refund = r.balance_refund !== undefined && r.balance_refund > 0 ? `，原套餐剩余价值 ${formatMoney(r.balance_refund)} 已退回余额` : ''
    return settlement === 'pending'
      ? `订单 ${r.order_no} 已创建（在原订阅上换套餐），等待用户在 30 分钟内支付`
      : `订单 ${r.order_no} 已在原订阅上换套餐，订阅链接不变${refund}`
  }
  if (kind === 'renew') {
    return settlement === 'pending'
      ? `订单 ${r.order_no} 已创建（续费），等待用户在 30 分钟内支付`
      : settlement === 'offline'
        ? `订单 ${r.order_no} 已按线下收款入账，订阅已续期，链接不变`
        : `订单 ${r.order_no} 已赠送续期，订阅链接不变`
  }
  if (kind === 'stack') {
    return settlement === 'pending'
      ? `订单 ${r.order_no} 已创建（叠加到原订阅），等待用户在 30 分钟内支付`
      : settlement === 'offline'
        ? `订单 ${r.order_no} 已按线下收款入账，已叠加到原订阅，链接不变`
        : `订单 ${r.order_no} 已赠送，已叠加到原订阅，链接不变`
  }
  return settlement === 'pending'
    ? `订单 ${r.order_no} 已创建，等待用户在 30 分钟内支付`
    : settlement === 'offline'
      ? `订单 ${r.order_no} 已按线下收款入账，已新开一份订阅`
      : `订单 ${r.order_no} 已赠送开通，已新开一份订阅`
}
