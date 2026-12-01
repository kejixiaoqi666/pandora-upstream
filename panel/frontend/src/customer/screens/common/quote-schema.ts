import { z } from 'zod'

// POST v1/me/checkout/quote 的 schema（纯 zod）：报价钩子 quote.ts 转出，tests/ 的假后端测试也直接用它
const balanceSplitSchema = z.object({
  /** 用掉的余额 */
  applied: z.number().int(),
  /** 还需在线支付 */
  payable: z.number().int(),
  /** 为了凑够支付最低额少用、留在余额里的钱 */
  kept: z.number().int(),
  /** 应付本身低于最低额且余额够付：只能全用余额，开关锁成打开 */
  forced: z.boolean(),
  /** 用尽余额后剩下的钱低于在线支付最低额：这一单下不了（按钮置灰，先充值或换更长的时长） */
  below_minimum: z.boolean(),
  /** 只出现在换套餐：抵扣后剩的零头（≤ ¥0.99）已免掉，payable 归零 */
  small_due: z.boolean(),
  /** 免掉的零头（分） */
  waived: z.number().int(),
})
export type BalanceSplit = z.output<typeof balanceSplitSchema>

const creditDetailSchema = z.object({
  paid: z.number().int(),
  days_left: z.number().int(),
  days_total: z.number().int(),
  traffic_left: z.number().int(),
  traffic_total: z.number().int(),
  ratio_ppm: z.number().int(),
  /** 本期付费合计不是本站实付（转过来的套餐）：按现价估的，或 legacy_paid 时取自原来系统的实付 */
  estimated: z.boolean(),
  /** paid 是原来系统里最近一次实付（只在 estimated 时可能为 true） */
  legacy_paid: z.boolean(),
  /** 估算时按比例算出的抵扣（封顶前）；非估算为 0，实际抵的是行上的 credit */
  worth: z.number().int(),
})

const quoteRowSchema = z.object({
  subscription_id: z.string().nullable(),
  plan_id: z.string().nullable(),
  price_id: z.string().nullable(),
  /** month / year / one_time；流量重置是 one_time */
  interval: z.string(),
  interval_count: z.number().int(),
  /** 一次性套餐这一档的有效天数，null = 永久或不适用（订阅套餐、流量重置） */
  validity_days: z.number().int().nullable(),
  subtotal: z.number().int(),
  /** 优惠码优惠（没有会员折扣） */
  discount: z.number().int(),
  coupon: z.object({ code: z.string() }).nullable(),
  coupon_error: z.string().nullable(),
  /** 原套餐没用完的部分（只有换套餐非零） */
  credit: z.number().int(),
  credit_detail: creditDetailSchema.nullable(),
  /** 抵扣比新价还多时，多出的部分折成的天数（已含在 period_end 里，不退钱）；没有为 0 */
  extend_days: z.number().int(),
  /** max(小计 − 优惠 − 原套餐没用完的部分, 0) */
  total: z.number().int(),
  /** 换便宜套餐时退进余额的差额 */
  refund: z.number().int(),
  with_balance: balanceSplitSchema,
  without_balance: balanceSplitSchema,
  period_start: z.string().nullable(),
  period_end: z.string().nullable(),
  previous_end: z.string().nullable(),
  /** 只在独立节点续费上可能为真：原来放的那一份到期且流量用完、又没有正在用的那份，结算处提示「先续套餐，否则续了也用不上」 */
  renewal_needs_plan: z.boolean(),
})
export type QuoteRow = z.output<typeof quoteRowSchema>

export const quoteSchema = z.object({
  /** 报价时刻：建单时原样带回，剩余价值的时间比例按它算（服务端只收 10 分钟内的） */
  as_of: z.string(),
  balance: z.number().int(),
  /** 支付最低额（分）：所有启用渠道里最大的那个 */
  min_payment: z.number().int(),
  quotes: z.array(quoteRowSchema),
})
export type Quote = z.output<typeof quoteSchema>
