import { z } from 'zod'

// ---------------------------------------------------------------------------
// GET v1/legacy-orders：迁入的旧站订单，只读留档（Go order handler/legacy.go 的 legacyOrderResponse，字段都无 omitempty）。
// 后台订单页「迁移前订单」、用户详情「历史订单」页签与用户端订单页「迁移前的订单」共用的形状；文案各写各的。
// 种类与状态是迁入时归一后的取值（Go order/service/legacy.go 的 legacyKinds、legacyStatuses）。
// ---------------------------------------------------------------------------
export const legacyOrderSchema = z.object({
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
})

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

/** 旧站周期的中文名；不认识的原样显示，流量重置单是「—」 */
export const legacyPeriodLabel = (period: string): string => PERIODS[period] ?? period
