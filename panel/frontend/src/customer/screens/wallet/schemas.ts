import { z } from 'zod'

// ---------------------------------------------------------------------------
// 落点（购买模型设计稿 2.5，Go purchase.Placement / giftcard.CardPlacement）：这张卡在你名下怎么用。
// 选项字段 Go 都带 omitempty，零值缺席；placement 本身无 omitempty，纯余额卡为 null。
// default_key 为空串表示不预选（不同款套餐卡一律不预选），按钮置灰「先选一种用法」。
// ---------------------------------------------------------------------------
// stack：同款一次性套餐叠加到那一份（总量加上、天数顺延）
const PLACEMENT_KINDS = ['renew', 'stack', 'change', 'new', 'extend_days', 'reset_traffic', 'add_traffic'] as const
export type PlacementKind = (typeof PLACEMENT_KINDS)[number]

const placementOptionSchema = z.object({
  key: z.string(),
  kind: z.enum(PLACEMENT_KINDS),
  subscription_id: z.string().optional(),
  /** change 用在过期 30 天内的那份上：「恢复并改成 X」 */
  expired: z.boolean().optional(),
  badge: z.string().optional(),
  label: z.string().optional(),
  plan_id: z.string().optional(),
  plan_name: z.string().optional(),
  state: z.enum(['live', 'revivable', 'dead']).optional(),
  period_end: z.string().optional(),
  new_period_end: z.string().optional(),
  /** 一次性套餐落到这里后是永久（没有到期日） */
  new_permanent: z.boolean().optional(),
  /** change：原套餐没用完的部分，套餐卡全额退到余额 */
  credit: z.number().int().optional(),
  /** change：这一份到期前来自赠送的剩余整天数，换掉时不保留（用户 10-08） */
  gift_days_lost: z.number().int().optional(),
  traffic_used: z.number().int().optional(),
  traffic_cap: z.number().int().optional(),
})
export type PlacementOption = z.output<typeof placementOptionSchema>

const placementSchema = z.object({ question: z.string(), options: z.array(placementOptionSchema), default_key: z.string() })

// ---------------------------------------------------------------------------
// POST v1/gift-cards/preview（修订 R68：不回发行量，套餐卡补套餐名与周期；设计稿 2.5 加 placement）
// ---------------------------------------------------------------------------
export const giftCardSchema = z.object({
  id: z.string(),
  name: z.string(),
  type: z.enum(['general', 'plan', 'mystery']),
  status: z.string(),
  rewards: z.object({
    balance: z.number().int().optional(),
    traffic_bytes: z.number().int().optional(),
    expire_days: z.number().int().optional(),
    reset_quota: z.boolean().optional(),
    plan_id: z.string().optional(),
    price_id: z.string().optional(),
    pool: z
      .array(
        z.object({
          label: z.string(),
          weight: z.number(),
          balance: z.number().int().optional(),
          traffic_bytes: z.number().int().optional(),
          expire_days: z.number().int().optional(),
        }),
      )
      .optional(),
  }),
  /** 领取条件（Go conditionsDTO，两项都 omitempty、后台只许二选一）：兑换时才校验，预览里先说 */
  conditions: z.object({ new_user_only: z.boolean().optional(), paid_user_only: z.boolean().optional() }),
  /** 每人限兑次数（Go limitsDTO，omitempty：0 = 不限） */
  limits: z.object({ max_use_per_user: z.number().int().optional() }),
  created_at: z.string(),
  plan_name: z.string().optional(),
  plan_kind: z.enum(['subscription', 'one_time']).optional(),
  interval: z.string().optional(),
  interval_count: z.number().int().optional(),
  /** 一次性套餐卡那档的有效天数；缺席 = 永久或订阅套餐 */
  validity_days: z.number().int().optional(),
  placement: placementSchema.nullable(),
})
export type GiftCard = z.output<typeof giftCardSchema>
