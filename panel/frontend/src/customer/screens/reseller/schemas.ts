import { z } from 'zod'

// ---------------------------------------------------------------------------
// 分销中心的接口形状（Go reseller handler 的 DTO，都没有 omitempty；总览 meResponse 在外框 queries.ts）。
// 金额一律整数分；时间是 RFC3339。
// ---------------------------------------------------------------------------

/** 列表里一份的状态：pending 还没被客户用过、live 在用、expired 过期还能续、ended 已停用或已销毁 */
export const RESELLER_STATES = ['pending', 'live', 'expired', 'ended'] as const
export type ResellerState = (typeof RESELLER_STATES)[number]
/** 列表筛选比状态多一个 paused：订阅链接暂停中的（不论状态，已停用的除外） */
export type ListState = ResellerState | 'paused'

// GET v1/me/reseller/subscriptions（itemDTO / listResponse）：period_end 待激活与永久的为 null；
// link 已停用的、没配分销域名时为空串；traffic_limit 为 null 是不限，traffic_used 是本期已用
export const resellerItemSchema = z.object({
  id: z.string(),
  label: z.string(),
  plan_id: z.string(),
  plan_name: z.string(),
  state: z.enum(RESELLER_STATES),
  // 订阅链接暂停（12-08）：system 长期未用 / reseller 你停的 / admin 平台停的（你恢复不了）；没暂停为 null
  paused_by: z.enum(['system', 'reseller', 'admin']).nullable().default(null),
  period_end: z.string().nullable(),
  link: z.string(),
  last_fetched_at: z.string().nullable(),
  traffic_limit: z.number().int().nullable(),
  traffic_used: z.number().int(),
  created_at: z.string(),
  // 挂靠账号：邮箱（还没建为空串）、id、状态（active / suspended…）、登录口令（null = 客户已自己改密，分销商看不到）
  account_email: z.string().default(''),
  account_id: z.string().nullable().default(null),
  account_status: z.string().default(''),
  account_password: z.string().nullable().default(null),
})
export type ResellerItem = z.output<typeof resellerItemSchema>

export const resellerListSchema = z.object({ items: z.array(resellerItemSchema), total: z.number().int() })

// GET v1/me/reseller/plans-owned（subscription ResellerChoice）：名下分销订阅用过的套餐，筛选与「能不能续」用
export const planChoicesSchema = z.array(z.object({ id: z.string(), name: z.string(), kind: z.enum(['subscription', 'one_time']) }))

// GET v1/me/reseller/subscriptions/:id/usage（subscription UsageDigest）：online 取不到时为 null，limit 为 null 是不限台数；
// days 是近 30 天（站点时区）每天拉取的次数与首末时刻，没拉过的日子不出现
export const usageDigestSchema = z.object({
  online: z.number().int().nullable(),
  limit: z.number().int().nullable(),
  first_use: z.string().nullable(),
  last_pull: z.string().nullable(),
  today: z.string(),
  days: z.array(z.object({ day: z.string(), count: z.number().int(), first: z.string(), last: z.string() })),
})

// GET …/:id/detail（detailResponse）：用量、挂靠账号（口令 null = 客户已改密；sessions 是它在用户端的登录）、
// 最近 30 次拉取（IP 打了码）、近 7 天不同来源数。还没挂账号时 account 为 null
export const detailSchema = z.object({
  usage: usageDigestSchema,
  account: z
    .object({
      id: z.string(),
      email: z.string(),
      status: z.string(),
      last_login_at: z.string().nullable(),
      password: z.string().nullable(),
      sessions: z.array(z.object({ user_agent: z.string(), created_at: z.string(), last_seen_at: z.string() })),
    })
    .nullable(),
  fetches: z.array(z.object({ at: z.string(), ip: z.string(), ua_family: z.string(), ok: z.boolean() })),
  sources_7d: z.number().int(),
})
export type ResellerDetail = z.output<typeof detailSchema>
export const passwordSchema = z.object({ password: z.string() })

// 写接口的响应
export const openedSchema = z.object({ subscription_ids: z.array(z.string()), unit_price: z.number().int(), total: z.number().int() })
export const renewedSchema = z.object({ count: z.number().int(), total: z.number().int() })
// POST …/renew/quote（renewQuoteResponse）：pending 是客户还没用过的份数；两个日期只算用过的，全是没用过的为 null
export const renewQuoteSchema = z.object({
  count: z.number().int(),
  total: z.number().int(),
  balance: z.number().int(),
  pending: z.number().int(),
  earliest_end: z.string().nullable(),
  latest_end: z.string().nullable(),
})
export type RenewQuote = z.output<typeof renewQuoteSchema>
export const destroyedSchema = z.object({ refund: z.number().int() })
export const rotatedSchema = z.object({ link: z.string() })

// GET …/destroy-preview（destroyPreviewResponse）：rule 是 flat_window（激活后 7 天内全退、之后不退）或 prorated（按用量）；
// window_remaining_seconds 只有 flat_window 有（大于 0 就还能全额退），prorated 为 null
export const destroyPreviewSchema = z.object({
  rule: z.enum(['flat_window', 'prorated']),
  refund: z.number().int(),
  activation_pending: z.boolean(),
  window_remaining_seconds: z.number().int().nullable(),
})
export type DestroyPreview = z.output<typeof destroyPreviewSchema>

// POST v1/me/reseller/accounts（accountsResponse）：这次建了几个挂靠账号、还剩几份没挂（一次最多一批，剩的再点一次）
export const accountsSchema = z.object({ created: z.number().int(), remaining: z.number().int() })

// GET v1/me/reseller/stats（statsResponse）：按站点时区的自然日；金额整数分。days 是近 30 天（含今天），旧的在前，没数的日子全零
// destroyed 是这段时间销毁的份数
const statsTotalsSchema = z.object({ opened: z.number().int(), renewed: z.number().int(), spent: z.number().int(), refunded: z.number().int(), destroyed: z.number().int().default(0) })
export type StatsTotals = z.output<typeof statsTotalsSchema>
export const statsSchema = z.object({
  today: statsTotalsSchema,
  week: statsTotalsSchema,
  month: statsTotalsSchema,
  all: statsTotalsSchema,
  days: z.array(statsTotalsSchema.extend({ date: z.string() })),
})

// ---- 兑换码 ----
export const domainSchema = z.object({
  host: z.string(),
  status: z.enum(['none', 'pending', 'issuing', 'active', 'failed']),
  txt_name: z.string(),
  txt_value: z.string(),
  target: z.string(),
  redeem_url: z.string(),
})
export const giftLookupSchema = z.object({ subscription_id: z.string().min(1) })

// voided 是作废；旧密码卡（pay_on_redeem 为假）的作废当年是退款。
export const giftStatusSchema = z.enum(['stock', 'revealed', 'redeemed', 'voided'])
export type GiftStatus = z.output<typeof giftStatusSchema>

// GET v1/me/reseller/gift-cards：列表只有卡号末尾 4 位；redeem_url 是兑换页地址，分销专用域名没配时为空串
export const giftCardsSchema = z.object({
  items: z.array(
    z.object({
      id: z.string(),
      plan_id: z.string(),
      plan_name: z.string(),
      tail: z.string(),
      status: giftStatusSchema,
      created_at: z.string(),
      revealed_at: z.string().nullable(),
      redeemed_at: z.string().nullable(),
      voided_at: z.string().nullable(),
      subscription_id: z.string().optional(),
      pay_on_redeem: z.boolean(),
      unit_price: z.number().int(),
    }),
  ),
  total: z.number().int(),
  counts: z.record(z.string(), z.number().int()),
  prefix: z.string(),
  redeem_url: z.string(),
  platform_redeem_url: z.string(),
})
export type GiftCardPage = z.output<typeof giftCardsSchema>
export type GiftCard = GiftCardPage['items'][number]

// GET v1/me/reseller/gift-card-batches：开卡记录（金额整数分），各状态现在的张数
export const giftBatchesSchema = z.object({
  items: z.array(
    z.object({
      id: z.string(),
      plan_id: z.string(),
      plan_name: z.string(),
      count: z.number().int(),
      pay_on_redeem: z.boolean(),
      unit_price: z.number().int(),
      total: z.number().int(),
      created_at: z.string(),
      stock: z.number().int(),
      revealed: z.number().int(),
      redeemed: z.number().int(),
      voided: z.number().int(),
    }),
  ),
  total: z.number().int(),
})

// card_ids 是这批卡的 id（不含卡密），生成完直接拿去取卡密
export const giftOpenedSchema = z.object({ batch_id: z.string(), card_ids: z.array(z.string()).default([]), count: z.number().int(), unit_price: z.number().int(), total: z.literal(0) })
export const giftRevealedSchema = z.object({ cards: z.array(z.object({ id: z.string(), code: z.string() })) })
export const giftVoidedSchema = z.object({ count: z.number().int() })

// ---- 分站（契约「分销分站」8–10；总览的 storefront_released 在外框 queries.ts） ----
// GET / PUT v1/me/reseller/storefront：items 是主站现在卖给他的全部套餐档；amount 为 null 是没上架。
// code 还没开通过是空串，url 没开通、没配分销域名时空串
export const storefrontSchema = z.object({
  enabled: z.boolean(),
  code: z.string(),
  title: z.string(),
  url: z.string(),
  items: z.array(
    z.object({
      plan_id: z.string(),
      plan_name: z.string(),
      kind: z.enum(['subscription', 'one_time']),
      price_id: z.string(),
      interval: z.enum(['month', 'year', 'one_time']),
      interval_count: z.number().int(),
      validity_days: z.number().int().nullable(),
      list_amount: z.number().int(),
      cost: z.number().int(),
      amount: z.number().int().nullable(),
    }),
  ),
})
export type Storefront = z.output<typeof storefrontSchema>
export type StorefrontItem = Storefront['items'][number]

// GET v1/me/reseller/storefront/orders：最近的分站订单；profit = 售价 − 当时的拿货价
export const storefrontOrdersSchema = z.object({
  items: z.array(
    z.object({
      order_no: z.string(),
      kind: z.enum(['new', 'renewal']),
      plan_name: z.string(),
      amount: z.number().int(),
      profit: z.number().int(),
      status: z.enum(['pending', 'paid', 'fulfilled', 'cancelled', 'expired']),
      created_at: z.string(),
      paid_at: z.string().nullable(),
      subscription_id: z.string().nullable(),
    }),
  ),
})
export type StorefrontOrder = z.output<typeof storefrontOrdersSchema>['items'][number]
