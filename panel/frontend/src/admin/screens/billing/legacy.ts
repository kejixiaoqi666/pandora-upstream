import { z } from 'zod'
import { EMPTY_VALUE, formatMoney } from '../../../core/format'
import { legacyOrderSchema, legacyPeriodLabel } from '../../../core/legacy-orders'

// GET v1/legacy-orders（后台）：共用形状在 core/legacy-orders.ts，后台多带用户（Go adminLegacyOrderRowResponse）。
// 订单页「迁移前订单」与用户详情「历史订单」页签共用；纯 zod 与纯函数，不依赖 React，假后端用例可直接引。
export const legacyRowSchema = legacyOrderSchema.extend({ user_id: z.string(), user_email: z.string() })
export const legacyPageSchema = z.object({ orders: z.array(legacyRowSchema), total: z.number().int() })
export type LegacyRow = z.output<typeof legacyRowSchema>

export const LEGACY_KINDS: Readonly<Record<LegacyRow['kind'], string>> = { new: '新购', renewal: '续费', upgrade: '变更套餐', reset_traffic: '流量重置' }
export const LEGACY_STATUSES: Readonly<Record<LegacyRow['status'], { label: string; tone: 'ok' | 'neutral' }>> = {
  completed: { label: '已完成', tone: 'neutral' },
  offset: { label: '已折抵', tone: 'neutral' },
  cancelled: { label: '已取消', tone: 'neutral' },
}

/** 「套餐 · 周期」：流量重置单没有周期，只写套餐 */
export function legacyPlanLine(o: Pick<LegacyRow, 'plan_name' | 'period'>): string {
  const plan = o.plan_name ?? EMPTY_VALUE
  const cycle = legacyPeriodLabel(o.period)
  return cycle === EMPTY_VALUE ? plan : `${plan} · ${cycle}`
}

/** 金额下面的明细（一项一行）：有优惠、手续费、余额抵扣才列，都没有为空 */
export function legacyAmountNotes(o: Pick<LegacyRow, 'discount_amount' | 'handling_amount' | 'balance_amount'>): string[] {
  const parts: string[] = []
  if (o.discount_amount > 0) parts.push(`优惠 ${formatMoney(o.discount_amount)}`)
  if (o.handling_amount > 0) parts.push(`手续费 ${formatMoney(o.handling_amount)}`)
  if (o.balance_amount > 0) parts.push(`余额抵扣 ${formatMoney(o.balance_amount)}`)
  return parts
}
