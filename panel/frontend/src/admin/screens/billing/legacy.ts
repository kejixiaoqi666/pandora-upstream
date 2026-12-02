import { z } from 'zod'
import { formatMoney } from '../../../core/format'

// GET v1/legacy-orders：迁入的旧站订单，只读留档（Go order handler/legacy.go 的 adminLegacyOrderRowResponse，字段都无 omitempty）。
// 订单页「迁移前订单」与用户详情「历史订单」页签共用；纯 zod 与纯函数，不依赖 React，假后端用例可直接引。
export const legacyRowSchema = z.object({
  id: z.string(),
  trade_no: z.string(),
  kind: z.enum(['new', 'renewal', 'upgrade', 'reset_traffic']),
  status: z.enum(['completed', 'cancelled', 'offset']),
  plan_name: z.string().nullable(),
  period: z.string(),
  total_amount: z.number().int(),
  discount_amount: z.number().int(),
  handling_amount: z.number().int(),
  balance_amount: z.number().int(),
  payment_name: z.string().nullable(),
  commission_amount: z.number().int(),
  created_at: z.string(),
  paid_at: z.string().nullable(),
  user_id: z.string(),
  user_email: z.string(),
})
export const legacyPageSchema = z.object({ orders: z.array(legacyRowSchema), total: z.number().int() })
export type LegacyRow = z.output<typeof legacyRowSchema>

export const LEGACY_KINDS: Readonly<Record<LegacyRow['kind'], string>> = { new: '新购', renewal: '续费', upgrade: '变更套餐', reset_traffic: '流量重置' }
export const LEGACY_STATUSES: Readonly<Record<LegacyRow['status'], { label: string; tone: 'ok' | 'neutral' }>> = {
  completed: { label: '已完成', tone: 'ok' },
  offset: { label: '已折抵', tone: 'neutral' },
  cancelled: { label: '已取消', tone: 'neutral' },
}
const PERIODS: Readonly<Record<string, string>> = {
  monthly: '月付',
  quarterly: '季付',
  half_yearly: '半年付',
  yearly: '年付',
  two_yearly: '两年付',
  three_yearly: '三年付',
  onetime: '一次性',
  reset_traffic: '—',
}

/** 周期中文名；不认识的原样显示 */
export const legacyPeriodLabel = (period: string): string => PERIODS[period] ?? period

/** 「套餐 · 周期」：流量重置单没有周期，只写套餐 */
export function legacyPlanLine(o: Pick<LegacyRow, 'plan_name' | 'period'>): string {
  const plan = o.plan_name ?? '—'
  const cycle = legacyPeriodLabel(o.period)
  return cycle === '—' ? plan : `${plan} · ${cycle}`
}

/** 金额下面的明细（一项一行）：有优惠、手续费、余额抵扣才列，都没有为空 */
export function legacyAmountNotes(o: Pick<LegacyRow, 'discount_amount' | 'handling_amount' | 'balance_amount'>): string[] {
  const parts: string[] = []
  if (o.discount_amount > 0) parts.push(`优惠 ${formatMoney(o.discount_amount)}`)
  if (o.handling_amount > 0) parts.push(`手续费 ${formatMoney(o.handling_amount)}`)
  if (o.balance_amount > 0) parts.push(`余额抵扣 ${formatMoney(o.balance_amount)}`)
  return parts
}
