import { useQuery } from '@tanstack/react-query'
import { z } from 'zod'
import { formatMoney } from '../../../core/format'
import { useApi } from '../../../shell/runtime'
import { planSchema, type Plan, type PlanKind, type Price } from './catalog-schema'

// GET v1/plans 的形状在 catalog-schema.ts（纯 zod，测试也用），这里转出
export { type Plan, type PlanKind, type Price } from './catalog-schema'

export const plansSchema = z.object({ plans: z.array(planSchema) })

/** 套餐卡的限速事实：「限速 N Mbps」，不限速为 null（全程生效的按用户限速） */
export const throttleNote = (kbps: number | null) => (kbps === null ? null : `限速 ${Number((kbps / 1000).toFixed(3))} Mbps`)

/**
 * 选购页列不列这个套餐：接新购的都列；关了新购的只在名下已有、还能续时列（落点只剩续）。
 * 「再买一份」传 heldPlanIds 为空集，只列接新购的。
 */
export const listable = (plan: Pick<Plan, 'id' | 'allow_new_purchase' | 'allow_renewal'>, heldPlanIds: ReadonlySet<string>) =>
  plan.allow_new_purchase || (plan.allow_renewal && heldPlanIds.has(plan.id))

/** 匿名接口但会解析 Bearer：登录后带令牌才看得到 authenticated / group 套餐，所以走默认的带令牌请求。 */
export function usePlans() {
  const api = useApi()
  return useQuery({
    queryKey: ['customer', 'plans'],
    queryFn: ({ signal }) => api.get('v1/plans', plansSchema, { signal }),
    select: (d) => d.plans,
    meta: { topics: ['plans.changed'] },
  })
}

// ---------------------------------------------------------------------------
// GET v1/payment-methods：只有人民币，没有币种字段；fee / total 只在带了 amount 时回（Go omitempty）；
// min_amount 恒在：渠道最低付款额（分），订单应付（不含手续费）低于它这个方式付不了
// ---------------------------------------------------------------------------
export const paymentMethodSchema = z.object({
  provider: z.string(),
  /** 渠道的显示名 */
  provider_name: z.string(),
  method: z.string(),
  label: z.string(),
  fee_fixed: z.number().int().nonnegative(),
  fee_percent: z.string(),
  fee: z.number().int().nonnegative().optional(),
  total: z.number().int().nonnegative().optional(),
  min_amount: z.number().int().nonnegative(),
})
export type PaymentMethod = z.output<typeof paymentMethodSchema>

export const methodKey = (m: Pick<PaymentMethod, 'provider' | 'method'>) => `${m.provider}:${m.method}`

/** 每种方式只展示第一个能付的渠道；都付不了时展示最低门槛。空代号只代表各自的渠道。 */
export function methodRows(list: readonly PaymentMethod[], amount?: number): PaymentMethod[] {
  const rows = new Map<string, PaymentMethod>()
  for (const m of list) {
    const key = m.method || methodKey(m)
    const first = rows.get(key)
    if (!first || (belowMethodMinimum(first, amount) && m.min_amount < first.min_amount)) rows.set(key, m)
  }
  return [...rows.values()]
}

export const isChain = (m: Pick<PaymentMethod, 'method'>) => m.method.startsWith('usdt')

export function alternate(list: readonly PaymentMethod[], current: PaymentMethod, amount: number) {
  if (!current.method) return undefined
  const channels = usableMethods(list, amount).filter((m) => m.method === current.method && m.total !== undefined)
  const index = channels.findIndex((m) => m.provider === current.provider)
  return channels[index + 1] ?? (index > 0 ? channels[0] : undefined)
}

export function paymentQuery(method: PaymentMethod | null): Record<string, string> {
  return method?.total !== undefined ? { m: methodKey(method), expected_total: String(method.total) } : {}
}

/** 付款页只认已确认的精确报价，不能按新的渠道排序重新选。 */
export function confirmedMethod(list: readonly PaymentMethod[], query: URLSearchParams, amount: number) {
  return usableMethods(list, amount).find((m) => methodKey(m) === query.get('m') && m.total !== undefined && String(m.total) === query.get('expected_total'))
}

/** 这个方式付不了这笔钱：应付（分，不含手续费）低于它的最低额。应付未知或为 0 时不算付不了 */
export const belowMethodMinimum = (m: Pick<PaymentMethod, 'min_amount'>, amount: number | undefined): boolean =>
  amount !== undefined && amount > 0 && amount < m.min_amount
/** 付得了这笔钱的方式（顺序不变） */
export const usableMethods = <T extends Pick<PaymentMethod, 'min_amount'>>(list: readonly T[], amount: number | undefined): T[] =>
  list.filter((m) => !belowMethodMinimum(m, amount))

export function usePaymentMethods(amount?: number) {
  const api = useApi()
  const validAmount = amount && amount > 0 ? amount : undefined
  return useQuery({
    queryKey: ['customer', 'payment-methods', validAmount ?? null],
    queryFn: ({ signal }) =>
      api.get('v1/payment-methods', z.object({ methods: z.array(paymentMethodSchema) }), {
        query: validAmount ? { amount: validAmount } : undefined,
        signal,
      }),
    select: (d) => d.methods,
    staleTime: 5 * 60_000,
  })
}

// ---------------------------------------------------------------------------
// 价格档：订阅套餐只有 (month,1) (month,3) (month,6) (year,1) (year,2) (year,3) 六档；一次性套餐只有 (one_time,1)
// ---------------------------------------------------------------------------
export type PeriodKey = '1m' | '3m' | '6m' | '12m' | 'once' | string

export function periodOf(p: { billing_interval: string; interval_count: number }): PeriodKey {
  const { billing_interval: i, interval_count: n } = p
  if (i === 'one_time') return 'once'
  if (i === 'month' && n === 1) return '1m'
  if (i === 'month' && n === 3) return '3m'
  if (i === 'month' && n === 6) return '6m'
  if ((i === 'year' && n === 1) || (i === 'month' && n === 12)) return '12m'
  if ((i === 'year' && n === 2) || (i === 'month' && n === 24)) return '24m'
  if ((i === 'year' && n === 3) || (i === 'month' && n === 36)) return '36m'
  return `${i}:${n}`
}

// [价签后缀里的单位, 折合月数]
const NAMED: Readonly<Record<string, [string, number]>> = {
  '1m': ['月', 1],
  '3m': ['季', 3],
  '6m': ['半年', 6],
  '12m': ['年', 12],
  '24m': ['两年', 24],
  '36m': ['三年', 36],
}

/** 价签后缀「/ 月」「/ 季」「/ 半年」「/ 年」；一次性没有后缀 */
export function periodUnit(key: PeriodKey): string {
  const named = NAMED[key]
  return named ? `/ ${named[0]}` : ''
}

/** 该档折合几个月；一次性与非常规组合为 null */
export const periodMonths = (key: PeriodKey): number | null => NAMED[key]?.[1] ?? null

/** 价格档按时长排：1 个月、3 个月、半年、1 年，一次性与其余排后 */
export const sortPrices = <P extends { billing_interval: string; interval_count: number; unit_amount: number }>(prices: readonly P[]): P[] =>
  [...prices].sort((a, b) => (periodMonths(periodOf(a)) ?? 999) - (periodMonths(periodOf(b)) ?? 999) || a.unit_amount - b.unit_amount)

export function priceFor(plan: Pick<Plan, 'prices'>, key: PeriodKey): Price | undefined {
  return plan.prices.find((p) => periodOf(p) === key)
}

/** 卡片上的大价签：订阅套餐有月付写月付，否则写最短的一档；一次性套餐就是那一个价 */
export function headlinePrice(plan: Pick<Plan, 'prices'>): Price | null {
  return priceFor(plan, '1m') ?? sortPrices(plan.prices)[0] ?? null
}


// ---------------------------------------------------------------------------
// 套餐事实的说法（选购页卡片、换套餐、确认页共用）。「周期」「订阅」是用户端禁用词：
// 订阅套餐的流量说「每期」，两类套餐叫「按时间」「一次性」。
// ---------------------------------------------------------------------------
/** 两类套餐在用户端的叫法 */
export const KIND_NAME: Readonly<Record<PlanKind, string>> = { subscription: '按时间', one_time: '一次性' }

/** 原型的短写法：8G、100G、1.5T；不到 1G 写 MB */
export function gb(bytes: number): string {
  const g = Math.max(0, bytes) / 1024 ** 3
  if (g >= 1024) return `${trim(g / 1024)}T`
  if (g >= 1) return `${trim(g)}G`
  return `${Math.round(Math.max(0, bytes) / 1024 ** 2)}M`
}
const trim = (n: number) => (n >= 10 ? String(Math.round(n)) : String(Math.round(n * 10) / 10))

/** 大数字用：拆成数和单位（样稿 .num.big + .unit「208 GB」）；与 gb 同一取整，单位写 GB / TB / MB */
export function gbParts(bytes: number): { value: string; unit: string } {
  const g = Math.max(0, bytes) / 1024 ** 3
  if (g >= 1024) return { value: trim(g / 1024), unit: 'TB' }
  if (g >= 1) return { value: trim(g), unit: 'GB' }
  return { value: String(Math.round(Math.max(0, bytes) / 1024 ** 2)), unit: 'MB' }
}

/** 流量按什么口径给：订阅套餐「每期」、按月重置的订阅套餐「每月」，一次性套餐「有效期内」 */
export const trafficPeriodWord = (plan: Pick<Plan, 'kind' | 'traffic_reset'>): '每期' | '每月' | '有效期内' =>
  plan.kind === 'one_time' ? '有效期内' : plan.traffic_reset === 'month' ? '每月' : '每期'

/** 流量：订阅套餐「每期 100G」（按月重置的「每月 100G」），一次性「共 50G」，不限「不限流量」 */
export function planTraffic(plan: Pick<Plan, 'kind' | 'traffic_reset' | 'traffic_bytes'>): string {
  if (plan.traffic_bytes === null) return '不限流量'
  return plan.kind === 'one_time' ? `共 ${gb(plan.traffic_bytes)}` : `${trafficPeriodWord(plan)} ${gb(plan.traffic_bytes)}`
}

/** 一次性的有效期：「有效 30 天」「永久有效」 */
export const validityText = (days: number | null) => (days === null ? '永久有效' : `有效 ${days} 天`)

/** 设备数：「3 台」「不限台数」 */
export const devicesText = (n: number | null) => (n === null ? '不限台数' : `${n} 台`)

/** 流量重置的价目：「流量重置 ¥10 / 次，每期最多 2 次」；按月重置的说「每月」，一次性说「有效期内」；没开为 null */
export function resetPriceText(plan: Pick<Plan, 'kind' | 'traffic_reset' | 'reset'>): string | null {
  if (!plan.reset) return null
  const price = `流量重置 ${formatMoney(plan.reset.price)} / 次`
  if (plan.reset.limit === null) return `${price}，不限次数`
  return `${price}，${trafficPeriodWord(plan)}最多 ${plan.reset.limit} 次`
}
