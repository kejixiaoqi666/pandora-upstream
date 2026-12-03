import { z } from 'zod'

const iso = z.string()
const uuid = z.string()
/** Go 的 nil 切片序列化成 null：统一归一成空数组 */
const ids = z
  .array(uuid)
  .nullable()
  .transform((v) => v ?? [])

// ---------------------------------------------------------------------------
// 套餐目录子集（GET v1/plans）：只收营销页要的名字、类型与价格（10-16 起只有人民币，没有币种）
// ---------------------------------------------------------------------------
const planSchema = z.object({
  id: uuid,
  name: z.string(),
  /** subscription 订阅套餐按时间（月 / 季 / 半年 / 年四档价）；one_time 一次性套餐只有一个价 */
  kind: z.enum(['subscription', 'one_time']),
  status: z.enum(['draft', 'active', 'archived']),
  prices: z.array(
    z.object({
      id: uuid,
      unit_amount: z.number(),
      billing_interval: z.string(),
      interval_count: z.number(),
      status: z.enum(['active', 'archived']),
    }),
  ),
})
export const plansResponse = z.object({ plans: z.array(planSchema) })
export type Plan = z.output<typeof planSchema>

// ---------------------------------------------------------------------------
// 优惠券
// ---------------------------------------------------------------------------
export const couponSchema = z.object({
  id: uuid,
  code: z.string(),
  name: z.string(),
  discount_type: z.enum(['percent', 'fixed']),
  discount_value: z.number(),
  max_discount: z.number().nullable(),
  min_order_amount: z.number(),
  max_redemptions: z.number().nullable(),
  max_redemptions_per_user: z.number(),
  redeemed_count: z.number(),
  applicable_plan_ids: ids,
  valid_from: iso.nullable(),
  valid_until: iso.nullable(),
  status: z.string(),
  created_at: iso,
  discounted_total: z.number(),
})
export const couponsResponse = z.object({ coupons: z.array(couponSchema), total: z.number() })
export type Coupon = z.output<typeof couponSchema>

export const redemptionsResponse = z.object({
  redemptions: z
    .array(z.object({ email: z.string(), order_no: z.string(), discount: z.number(), at: iso, reverted: z.boolean() }))
    .nullable()
    .transform((v) => v ?? []),
})

export const couponCreated = z.object({ id: uuid, code: z.string() })
export const couponBatchCreated = z.object({ count: z.number(), codes: z.array(z.string()), name: z.string() })
export const okResponse = z.object({ ok: z.literal(true) })

// ---------------------------------------------------------------------------
// 礼品卡
// ---------------------------------------------------------------------------
const prizeSchema = z.object({
  label: z.string(),
  weight: z.number(),
  balance: z.number().optional(),
  traffic_bytes: z.number().optional(),
  expire_days: z.number().optional(),
})
const rewardsSchema = z.object({
  balance: z.number().optional(),
  traffic_bytes: z.number().optional(),
  expire_days: z.number().optional(),
  reset_quota: z.boolean().optional(),
  plan_id: uuid.optional(),
  price_id: uuid.optional(),
  pool: z.array(prizeSchema).optional(),
})

const templateSchema = z.object({
  id: uuid,
  name: z.string(),
  type: z.enum(['general', 'plan', 'mystery']),
  status: z.enum(['active', 'paused', 'archived']),
  rewards: rewardsSchema,
  conditions: z.object({
    new_user_only: z.boolean().optional(),
    paid_user_only: z.boolean().optional(),
  }),
  limits: z.object({ max_use_per_user: z.number().optional() }),
  code_total: z.number(),
  code_used: z.number(),
  /** 套餐卡的价格档已下架：兑换会被拒，模板行标出来 */
  price_archived: z.boolean(),
  created_at: iso,
})
export const templatesResponse = z.object({
  templates: z
    .array(templateSchema)
    .nullable()
    .transform((v) => v ?? []),
})
export const templateSaved = z.object({ template: templateSchema })
export type GiftTemplate = z.output<typeof templateSchema>

/** balance_issued：已发行通用卡面额合计（giftcard.Stats，无 omitempty，恒返回） */
export const giftStatsSchema = z.object({
  templates: z.number(),
  codes_total: z.number(),
  codes_used: z.number(),
  codes_unused: z.number(),
  balance_out: z.number(),
  traffic_out: z.number(),
  balance_issued: z.number(),
})
export type GiftStats = z.output<typeof giftStatsSchema>

const batchSchema = z.object({
  id: uuid,
  template_id: uuid,
  template_name: z.string(),
  prefix: z.string(),
  count: z.number(),
  used: z.number(),
  disabled: z.number(),
  expires_at: iso.nullable(),
  created_by_email: z.string().nullable(),
  created_at: iso,
  exported_at: iso.nullable(),
  exported_by_email: z.string().nullable(),
})
export const batchesResponse = z.object({
  items: z
    .array(batchSchema)
    .nullable()
    .transform((v) => v ?? []),
  total: z.number(),
})
export type Batch = z.output<typeof batchSchema>

/** R17：只有 code_masked，没有明文 */
const codeSchema = z.object({
  id: uuid,
  code_masked: z.string(),
  status: z.enum(['unused', 'used', 'disabled', 'expired']),
  batch_id: uuid.optional(),
  expires_at: iso.optional(),
  used_email: z.string().optional(),
  used_at: iso.optional(),
  created_at: iso,
  template_id: uuid,
})
export const codesResponse = z.object({
  codes: z
    .array(codeSchema)
    .nullable()
    .transform((v) => v ?? []),
  total: z.number(),
})
export type GiftCode = z.output<typeof codeSchema>

const usageSchema = z.object({
  template_name: z.string(),
  code_masked: z.string(),
  user_email: z.string(),
  granted: z.object({
    balance: z.number().optional(),
    traffic_bytes: z.number().optional(),
    expire_days: z.number().optional(),
    reset_quota: z.boolean().optional(),
  }),
  prize_label: z.string().optional(),
  redeemed_at: iso,
})
export const usagesResponse = z.object({
  usages: z
    .array(usageSchema)
    .nullable()
    .transform((v) => v ?? []),
})
export type Usage = z.output<typeof usageSchema>

/** R17：sample 只有前 4 张明文，完整明文只能一次性导出 */
export const codesGenerated = z.object({ batch_id: uuid, count: z.number(), sample: z.array(z.string()), batch: batchSchema })
export type CodesGenerated = z.output<typeof codesGenerated>
export const toggleResponse = z.object({ disabled: z.boolean() })

// ---------------------------------------------------------------------------
// 佣金与提现
// ---------------------------------------------------------------------------
/** total_earned / invited_users / scope 由 commissionOverview 的 map 字面量恒返回；scope 缺行或非法时后端已兜底成 every_order */
export const overviewSchema = z.object({
  pending: z.number(),
  available: z.number(),
  paid_out: z.number(),
  this_month: z.number(),
  entries: z.number(),
  need_review: z.number(),
  waiting_withdrawals: z.number(),
  rate_percent: z.number(),
  freeze_days: z.number(),
  min_withdraw: z.number(),
  total_earned: z.number(),
  invited_users: z.number(),
  scope: z.enum(['first_order', 'every_order']),
  distribution_enabled: z.boolean(),
  distribution_levels: z.tuple([z.number(), z.number(), z.number()]),
  withdraw_enabled: z.boolean(),
  withdraw_methods: z.array(z.string()),
})
export type CommissionOverview = z.output<typeof overviewSchema>

const withdrawalSchema = z.object({
  id: uuid,
  email: z.string(),
  user_id: uuid,
  amount: z.number(),
  status: z.enum(['requested', 'approved', 'rejected', 'paid']),
  payout_detail: z.string(),
  reject_reason: z.string(),
  requested_at: iso,
  completed_at: iso.nullable(),
  earned_total: z.number(),
  method: z.string(),
  payout_reference: z.string(),
  paid_usdt_amount: z.string().nullable(),
})
export const withdrawalsResponse = z.object({
  withdrawals: z
    .array(withdrawalSchema)
    .nullable()
    .transform((v) => v ?? []),
})
export type Withdrawal = z.output<typeof withdrawalSchema>

export const reviewResponse = z.object({ status: z.enum(['approved', 'rejected']) })
export const paidResponse = z.object({ status: z.literal('paid') })

const reviewEntrySchema = z.object({
  id: uuid,
  order_no: z.string(),
  referrer_email: z.string(),
  referee_email: z.string(),
  amount: z.number().int(),
  review_reason: z.string(),
  /** 由原因归类：underfunded（解冻时待结科目余额不足）的条目通过后仍会解冻失败；account_deleted（受益人已注销）、order_refunded（订单已整单退回余额）只能作废 */
  review_source: z.enum(['same_source', 'source_check', 'underfunded', 'account_deleted', 'order_refunded', 'other']),
  created_at: iso,
  frozen_until: iso,
})
export type ReviewEntry = z.output<typeof reviewEntrySchema>
export const reviewEntriesResponse = z.object({ entries: z.array(reviewEntrySchema), next_cursor: z.string() })
export const entryReviewResponse = z.object({ status: z.enum(['pending', 'voided']) })

const overrideSchema = z.object({
  user_id: uuid,
  email: z.string(),
  rate_percent: z.number().int().nullable(),
  scope: z.enum(['first_order', 'every_order']).nullable(),
  updated_at: iso,
})
export type CommissionOverride = z.output<typeof overrideSchema>
export const overridesResponse = z.object({ overrides: z.array(overrideSchema) })
export const overrideSetResponse = z.object({ override: overrideSchema })
