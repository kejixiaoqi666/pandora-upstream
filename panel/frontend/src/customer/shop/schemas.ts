import { z } from 'zod'

// 分销分站的公开接口形状（契约「分销分站」1–6；Go reseller handler 的 storefront 公开接口）。
// 金额一律整数分，时间 RFC3339。只依赖 zod：页面、单测与假后端守卫共用。

const PLAN_KINDS = ['subscription', 'one_time'] as const
const INTERVALS = ['month', 'year', 'one_time'] as const

/** 分站上的一个价格档：amount 是分站售价；validity_days 只对一次性套餐有意义，null = 永久 */
export const shopPriceSchema = z.object({
  price_id: z.string(),
  interval: z.enum(INTERVALS),
  interval_count: z.number().int(),
  validity_days: z.number().int().nullable(),
  amount: z.number().int(),
})
export type ShopPrice = z.output<typeof shopPriceSchema>

/** GET v1/shop：分站首页数据。plans 可以是空数组（店主还没上架） */
export const shopSchema = z.object({
  code: z.string(),
  title: z.string(),
  tagline: z.string(),
  intro: z.string(),
  telegram_url: z.string(),
  telegram_label: z.string(),
  plans: z.array(
    z.object({
      plan_id: z.string(),
      name: z.string(),
      kind: z.enum(PLAN_KINDS),
      // 每期流量（订阅）或总流量（一次性），null = 不限
      traffic_bytes: z.number().int().nullable(),
      device_limit: z.number().int().nullable(),
      prices: z.array(shopPriceSchema),
    }),
  ),
})
export type Shop = z.output<typeof shopSchema>
export type ShopPlan = Shop['plans'][number]

/** POST v1/shop/renew/lookup：renewable 为假（一次性套餐、本店没标续费价）时 prices 为空数组 */
export const lookupSchema = z.object({
  plan_name: z.string(),
  expires_at: z.string().nullable(),
  activation_pending: z.boolean(),
  renewable: z.boolean(),
  prices: z.array(shopPriceSchema),
})
export type Lookup = z.output<typeof lookupSchema>

/** GET v1/shop/pay-methods：与用户端 GET v1/payment-methods 同形（common/catalog.ts 的 paymentMethodSchema）。只有在线渠道 */
export const payMethodSchema = z.object({
  provider: z.string(),
  provider_name: z.string(),
  method: z.string(),
  label: z.string(),
  fee_fixed: z.number().int().nonnegative(),
  fee_percent: z.string(),
  fee: z.number().int().nonnegative().optional(),
  total: z.number().int().nonnegative().optional(),
  min_amount: z.number().int().nonnegative(),
})
export type PayMethod = z.output<typeof payMethodSchema>
export const payMethodsSchema = z.object({ methods: z.array(payMethodSchema) })

const ORDER_KINDS = ['new', 'renewal'] as const

/** POST v1/shop/orders（201）：token 是这张单的查看凭据，64 位十六进制 */
export const createdSchema = z.object({
  order_id: z.string(),
  token: z.string().regex(/^[0-9a-f]{64}$/),
  order_no: z.string(),
  kind: z.enum(ORDER_KINDS),
  plan_name: z.string(),
  amount: z.number().int(),
  expires_at: z.string(),
})

/** POST v1/shop/orders/:id/pay（201）：与用户端 POST v1/orders/:id/pay 同形（common/PayPanel.tsx 的 intentSchema） */
export const intentSchema = z.object({
  intent_id: z.string(),
  http_method: z.enum(['GET', 'POST']),
  redirect_url: z.string(),
  form_fields: z.record(z.string(), z.string()),
  amount: z.number().int(),
  surcharge: z.number().int().nonnegative(),
  reused: z.boolean(),
  display: z
    .object({
      address: z.string(),
      amount: z.string(),
      token: z.string(),
      network: z.string(),
      expires_at: z.string().optional(),
      expired: z.boolean(),
      qr: z.string().optional(),
    })
    .optional(),
})
export type Intent = z.output<typeof intentSchema>

export const ORDER_STATUSES = ['pending', 'paid', 'fulfilled', 'cancelled', 'expired'] as const
export type OrderStatus = (typeof ORDER_STATUSES)[number]

/** POST v1/shop/orders/:id：订单状态；subscription 只在 fulfilled 时有。import_url 只在自有域名上非空 */
export const orderSchema = z.object({
  order_no: z.string(),
  kind: z.enum(ORDER_KINDS),
  plan_name: z.string(),
  amount: z.number().int(),
  status: z.enum(ORDER_STATUSES),
  expires_at: z.string(),
  subscription: z
    .object({
      link: z.string(),
      import_url: z.string(),
      expires_at: z.string().nullable(),
      activation_pending: z.boolean(),
    })
    .nullable(),
})
export type ShopOrder = z.output<typeof orderSchema>
