import { z } from 'zod'

// ---------------------------------------------------------------------------
// 封闭枚举（迁移里的 CHECK）：未知值判为不符约定
// ---------------------------------------------------------------------------
// 库里 5 态（00013_order.sql）
const ORDER_STATUSES = ['pending_payment', 'paid', 'fulfilled', 'cancelled', 'expired'] as const
// 库里 8 种（00052、00108、00119）
const ORDER_KINDS = ['new', 'renewal', 'upgrade', 'topup', 'traffic_reset', 'stack', 'node', 'boost'] as const
// 下单来源（00237）：空串是记来源之前的旧单
const ORDER_SOURCES = ['', 'web', 'client', 'api', 'admin', 'reseller'] as const
export type OrderSource = (typeof ORDER_SOURCES)[number]
const INTENT_STATUSES = ['requires_action', 'succeeded', 'cancelled', 'expired'] as const
const PAYMENT_STATUSES = ['succeeded'] as const
const LATE_STATUSES = ['suspense', 'applied', 'refunded'] as const
const LATE_KINDS = ['released_order', 'excess_capture', 'ineligible_subscription', 'archived_plan', 'refund_before_success'] as const
export type OrderStatus = (typeof ORDER_STATUSES)[number]
export type LateStatus = (typeof LATE_STATUSES)[number]
export type LateKind = (typeof LATE_KINDS)[number]

const int = z.number().int()
const count = int.nonnegative()
const time = z.string()

// ---------------------------------------------------------------------------
// GET v1/orders：列表行（R63 加 balance_applied 与渠道；plan_name / interval 是首项快照）
// ---------------------------------------------------------------------------
export const orderRowSchema = z.object({
  id: z.string(),
  order_no: z.string(),
  user_email: z.string(),
  kind: z.enum(ORDER_KINDS),
  status: z.enum(ORDER_STATUSES),
  total_amount: int,
  payable_amount: int,
  paid_amount: int,
  balance_applied: int,
  created_at: time,
  paid_at: time.nullable(),
  provider_code: z.string().nullable(),
  provider_name: z.string().nullable(),
  // 成功那笔收款的支付方式：alipay / wxpay / offline…，没有收款为 null
  method: z.string().nullable(),
  plan_name: z.string(),
  interval: z.string(),
  interval_count: int,
  item_count: int,
  // R95 / R114：manual_reason 非空即人工单（开单人仍只在详情里）
  manual: z.boolean(),
  // 下单来源与明细（客户端是 UA 规则名、网页是来源页域名；其余为空）
  source: z.enum(ORDER_SOURCES),
  source_detail: z.string(),
})
export const ordersSchema = z.object({ orders: z.array(orderRowSchema), total: count })
export type OrderRow = z.output<typeof orderRowSchema>

// ---------------------------------------------------------------------------
// GET v1/orders/{id}：详情（列表同一份查询 + 快照与开单人，R63）
// ---------------------------------------------------------------------------
const orderItemSchema = z.object({
  id: z.string(),
  price_id: z.string().nullable(),
  plan_id: z.string().nullable(),
  plan_version_id: z.string().nullable(),
  product_name: z.string(),
  plan_name: z.string().nullable(),
  plan_version: int.nullable(),
  interval: z.string().nullable(),
  interval_count: int.nullable(),
  snapshot_entitlements: z.unknown(),
  snapshot_quotas: z.unknown(),
  quantity: int,
  unit_amount: int,
  line_amount: int,
  created_at: time,
})
export const orderDetailSchema = orderRowSchema.extend({
  user_id: z.string(),
  state_version: int,
  subtotal_amount: int,
  discount_amount: int,
  coupon_id: z.string().nullable(),
  manual_reason: z.string().nullable(),
  created_by: z.string().nullable(),
  created_by_email: z.string().nullable(),
  subscription_id: z.string().nullable(),
  expires_at: time.nullable(),
  fulfilled_at: time.nullable(),
  cancelled_at: time.nullable(),
  expired_at: time.nullable(),
  cancel_reason: z.string().nullable(),
  updated_at: time,
  items: z.array(orderItemSchema),
})
export const orderResponseSchema = z.object({ order: orderDetailSchema })
export type OrderDetail = z.output<typeof orderDetailSchema>

// ---------------------------------------------------------------------------
// GET v1/orders/{id}/payments：支付尝试与入账
// ---------------------------------------------------------------------------
const intentSchema = z.object({
  id: z.string(),
  provider_code: z.string(),
  provider_name: z.string(),
  method: z.string().nullable(),
  amount: int,
  surcharge_amount: int,
  status: z.enum(INTENT_STATUSES),
  provider_ref: z.string().nullable(),
  expires_at: time.nullable(),
  created_at: time,
  updated_at: time,
})
const paymentSchema = z.object({
  id: z.string(),
  payment_intent_id: z.string().nullable(),
  provider_code: z.string(),
  provider_name: z.string(),
  provider_payment_id: z.string(),
  amount: int,
  surcharge_amount: int,
  fee_amount: int,
  status: z.enum(PAYMENT_STATUSES),
  method: z.string().nullable(),
  paid_at: time,
})
export const paymentHistorySchema = z.object({ payment_intents: z.array(intentSchema), payments: z.array(paymentSchema) })
export type PaymentHistory = z.output<typeof paymentHistorySchema>

// ---------------------------------------------------------------------------
// 订单写接口的响应
// ---------------------------------------------------------------------------
/** POST v1/orders/{id}/cancel：billing.ReleaseOrderOutput，cancelled_at / cancel_reason 是 omitempty */
export const cancelledSchema = z.object({
  order: z.object({
    order_id: z.string(),
    status: z.enum(ORDER_STATUSES),
    state_version: int,
    cancelled_at: time.optional(),
    cancel_reason: z.string().optional(),
    already_terminal: z.boolean(),
  }),
  already_terminal: z.boolean(),
})
/** POST v1/orders/manual：201，业务层预写进幂等记录的那一份（billing.CreateOrderOutput） */
export const manualCreatedSchema = z.object({
  discount_amount: int,
  order_id: z.string(),
  order_no: z.string(),
  total_amount: int,
  balance_applied: int,
  payable_amount: int,
  status: z.enum(ORDER_STATUSES),
  // 用户已有别的套餐的订阅时落成原订阅上的变更单（2026-10-07），多这两项：原套餐的剩余价值与退进余额的部分
  proration_credit: int.optional(),
  balance_refund: int.optional(),
})
export type ManualCreated = z.output<typeof manualCreatedSchema>

// ---------------------------------------------------------------------------
// POST v1/orders/manual/preview：这单能落到哪几份、默认哪一份（购买模型统一，设计稿 2.3 / 4.2）。
// 形状取 billing.ManualPlacement 的 json tag：purchase.Placement 内嵌展平（Option 再内嵌，其余全是 omitempty，
// 所以都是 optional），外加 due / below_minimum 两项；顶层另有 min_payment。
// 后台开单会出现 renew / stack / change / new 四种落点；default_key 为空 = 不预选，提交按钮置灰
// ---------------------------------------------------------------------------
const PLACEMENT_KINDS = ['renew', 'stack', 'change', 'new'] as const
const PLACEMENT_BADGES = ['same_plan', 'soonest_expiry', 'most_used', 'least_remaining'] as const
const placementSchema = z.object({
  key: z.string(),
  kind: z.enum(PLACEMENT_KINDS),
  subscription_id: z.string().optional(),
  // 只用在 change 上：目标是过期 30 天内的那份，即「恢复并改成 P」
  expired: z.boolean().optional(),
  badge: z.enum(PLACEMENT_BADGES).optional(),
  // 这一份现在的样子；new 选项这几项为空
  label: z.string().optional(),
  plan_id: z.string().optional(),
  plan_name: z.string().optional(),
  state: z.enum(['live', 'revivable', 'dead']).optional(),
  period_end: time.optional(),
  // 落地之后的到期日（续、换与新开都会给）
  new_period_end: time.optional(),
  // 只用在 change 上：原套餐没用完的部分。赠送全额退到余额，别的结算方式先抵新价
  credit: int.optional(),
  // 只用在 change 上：到期前来自赠送的剩余整天数，换掉时不保留（用户 10-08）
  gift_days_lost: int.optional(),
  traffic_used: int.optional(),
  traffic_cap: int.optional(),
  // 非空表示这一项开不了，内容是建单会回的那句话
  unavailable_reason: z.string().optional(),
  // billing.ManualPlacement（无 omitempty）：按「待用户支付」开这单用户要付多少（分，换套餐已先抵 credit），
  // 以及它是否低于站点最低付款额（与建单 422 同一个判定）。价格档读不到时为 0 / false
  due: int,
  below_minimum: z.boolean(),
})
export const manualPreviewSchema = z.object({
  options: z.array(placementSchema),
  default_key: z.string().default(''),
  // 站点最低付款额（分）：启用且收新单的 CNY 渠道里最小的 min_amount，与报价、建单同一口径；不限为 0
  min_payment: int,
})
export type Placement = z.output<typeof placementSchema>
export type ManualPreview = z.output<typeof manualPreviewSchema>
/** POST v1/orders/{id}/mark-paid：修订 R2 起是 snake_case，不回 signature_failed */
export const markedPaidSchema = z.object({
  processed: z.boolean(),
  already_handled: z.boolean(),
  payment_id: z.string(),
  subscription_id: z.string(),
  ledger_txn_id: z.string(),
})

// POST v1/orders/{id}/query：向渠道查单（PAY-009），Go billing.OrderPaymentQuery；quarantine_kind 带 omitempty
export const orderQueriedSchema = z.object({
  order_id: z.string(),
  order_no: z.string(),
  provider_code: z.string(),
  channel_status: z.enum(['paid', 'unpaid', 'not_found']),
  reconciled: z.boolean(),
  already_recorded: z.boolean(),
  quarantine_kind: z.enum(LATE_KINDS).optional(),
  order_status: z.enum(ORDER_STATUSES),
})
export type OrderQueried = z.output<typeof orderQueriedSchema>

// ---------------------------------------------------------------------------
// GET v1/late-payments：待处理到账（保留规则 6，设计稿的「欠费单」）；待处理合计为分
// ---------------------------------------------------------------------------
const lateCaseSchema = z.object({
  id: z.string(),
  case_kind: z.enum(LATE_KINDS),
  status: z.enum(LATE_STATUSES),
  amount: int.positive(),
  order_no: z.string(),
  order_status: z.enum(ORDER_STATUSES),
  user_id: z.string(),
  user_email: z.string(),
  received_at: time,
  resolved_at: time.optional(),
  resolution_reason: z.string().optional(),
})
export const latePaymentsSchema = z.object({
  cases: z.array(lateCaseSchema),
  total: count,
  pending_amount: count,
})
export type LateCase = z.output<typeof lateCaseSchema>
export const lateAppliedSchema = z.object({ ledger_txn_id: z.string() })

// ---------------------------------------------------------------------------
// GET v1/payment-providers：渠道卡（R66 加今日成交、24 小时成功率、最近回调）
// ---------------------------------------------------------------------------
/** 一项密钥的末 4 位与最近一次修改（Go secretInfoResponse）；last4 在密钥不足 8 位时为空串，早于这项记录的密钥 updated_* 为 null */
const secretInfoSchema = z.object({ last4: z.string(), updated_at: time.nullable(), updated_by: z.string().nullable() })
export type SecretInfo = z.output<typeof secretInfoSchema>
const providerSchema = z.object({
  id: z.string(),
  code: z.string(),
  adapter: z.string(),
  display_name: z.string(),
  enabled: z.boolean(),
  accepting_new: z.boolean(),
  routing_role: z.enum(['primary', 'normal', 'backup']),
  has_credentials: z.boolean(),
  base_url: z.string(),
  // 编辑表单回填用的配置
  /** 渠道单独的回调域名；空 = 沿用全局回调前缀 */
  notify_domain: z.string(),
  submit_path: z.string(),
  api_path: z.string(),
  methods: z.array(z.string()),
  default_method: z.string(),
  allow_private_host: z.boolean(),
  // 最低付款额（分，渠道 config 的 min_amount）：低于它的在线支付不发起；线下渠道没有这个概念，回 0
  min_amount: count,
  fee_fixed: count,
  fee_percent: z.string(),
  has_webhook_secret: z.boolean(),
  // 密钥与 Webhook 密钥只写不读：读接口只给 has_credentials、has_webhook_secret 和末 4 位与修改记录；商户号不是秘密，照常回显
  key_info: secretInfoSchema.nullable(),
  webhook_secret_info: secretInfoSchema.nullable(),
  merchant_id: z.string(),
  notify_url: z.string(),
  // 今日成交金额（分）
  today: count,
  success_rate_24h: z.number().min(0).max(1).nullable(),
  last_callback_at: time.nullable(),
  routes: z.array(z.object({
    method: z.string(),
    state: z.enum(['healthy', 'degraded', 'paused', 'recovering']),
    reason: z.string(),
    weight: count,
    samples: count,
    successes: count,
    last_issue_at: time.optional(),
  })).optional(),
})
export const providersSchema = z.object({ providers: z.array(providerSchema) })
export type Provider = z.output<typeof providerSchema>
export const toggledSchema = z.object({ ok: z.literal(true) })
// POST v1/payment-providers/{code}/test：{} 用已保存的值，{ settings } 用表单里没保存的值；连不上也是 200、ok 为 false
export const providerTestSchema = z.object({ ok: z.boolean(), latency_ms: count, gateway_message: z.string(), reason: z.string() })
export type ProviderTest = z.output<typeof providerTestSchema>
// POST v1/payment-providers（201）与 PUT v1/payment-providers/{code}（200）同形；只回凭据是否变更
export const providerWrittenSchema = z.object({ id: z.string(), code: z.string(), credentials_changed: z.boolean() })

export const paymentSettingsSchema = z.object({
  notify_base_url: z.string(),
  effective_base: z.string(),
  public_base_url: z.string(),
})

// ---------------------------------------------------------------------------
// 收入调整（报表口径，只追加）：列表、登记与冲销同形；reversal_of 是 omitempty，R66 登记人
// ---------------------------------------------------------------------------
export const adjustmentSchema = z.object({
  id: z.string(),
  amount: int,
  reason: z.string(),
  effective_on: z.string(),
  reversal_of: z.string().optional(),
  created_by: z.string(),
  created_by_email: z.string().nullable(),
  created_at: time,
  reversed: z.boolean(),
})
export const adjustmentsSchema = z.object({ adjustments: z.array(adjustmentSchema) })
export type Adjustment = z.output<typeof adjustmentSchema>

// 购买限制（GET/POST v1/settings/purchase）：0 = 不限
export const purchaseLimitsSchema = z.object({ max_unpaid_orders: z.number().int(), max_subscriptions: z.number().int() })
export type PurchaseLimits = z.output<typeof purchaseLimitsSchema>

// 客户端 UA 规则（GET/POST v1/settings/order-source）：按顺序不分大小写包含匹配，第一条命中为准
export const clientUARuleSchema = z.object({ name: z.string(), keyword: z.string() })
export const orderSourceSettingsSchema = z.object({ client_ua_rules: z.array(clientUARuleSchema) })
export type ClientUARule = z.output<typeof clientUARuleSchema>
export type OrderSourceSettings = z.output<typeof orderSourceSettingsSchema>
