// 后台假后端：优惠券（从 marketing.ts 拆出）

import { randomInt, randomUUID } from 'node:crypto'
import type { Json, MockResult } from '../types.ts'
import { PLAN_IDS } from './users.ts'
import { UUID, days, err, int, invalid, text } from './marketing-shared.ts'

// ---------------------------------------------------------------------------
// 优惠券（契约后台-06 · 优惠券）
// ---------------------------------------------------------------------------
export interface Coupon {
  id: string
  code: string
  name: string
  discount_type: 'percent' | 'fixed'
  discount_value: number
  max_discount: number | null
  min_order_amount: number
  max_redemptions: number | null
  max_redemptions_per_user: number
  redeemed_count: number
  applicable_plan_ids: string[]
  /** promo couponResponse.UserGroupID（*string，无 omitempty） */
  user_group_id: string | null
  valid_from: string | null
  valid_until: string | null
  status: string
  created_at: string
}

export const COUPON_FIELDS = [
  'code',
  'name',
  'discount_type',
  'discount_value',
  'max_discount',
  'min_order_amount',
  'max_redemptions',
  'max_redemptions_per_user',
  'applicable_plan_ids',
  'user_group_id',
  'valid_from',
  'valid_until',
] as const

const coupon = (c: Partial<Coupon> & Pick<Coupon, 'code' | 'discount_type' | 'discount_value'>, ageDays: number): Coupon => ({
  id: randomUUID(),
  name: c.code,
  max_discount: null,
  min_order_amount: 0,
  max_redemptions: null,
  max_redemptions_per_user: 1,
  redeemed_count: 0,
  applicable_plan_ids: [],
  user_group_id: null,
  valid_from: null,
  valid_until: null,
  status: 'active',
  created_at: days(-ageDays),
  ...c,
})

export const coupons: Coupon[] = [
  coupon({ code: 'AUTUMN26', discount_type: 'percent', discount_value: 2000, max_redemptions: 1000, redeemed_count: 412, valid_until: days(13) }, 1),
  coupon({ code: 'PROYEAR', discount_type: 'fixed', discount_value: 10000, applicable_plan_ids: [PLAN_IDS[1]!], max_redemptions: 200, redeemed_count: 38, valid_until: days(98), min_order_amount: 50000 }, 3),
  coupon({ code: 'WELCOME', discount_type: 'percent', discount_value: 1000, max_discount: 3000, redeemed_count: 2204 }, 120),
  coupon({ code: 'KOLA7Q2M8X', name: 'KOL 渠道 09', discount_type: 'percent', discount_value: 1500, max_redemptions: 1, redeemed_count: 1, valid_until: days(38) }, 5),
  coupon({ code: 'KOLB3ZPK4T', name: 'KOL 渠道 09', discount_type: 'percent', discount_value: 1500, max_redemptions: 1, valid_until: days(38) }, 5),
  coupon({ code: 'SUMMER25', discount_type: 'percent', discount_value: 2500, max_redemptions: 1000, redeemed_count: 980, valid_until: days(-24), status: 'paused' }, 90),
  coupon({ code: 'SPRING', discount_type: 'fixed', discount_value: 500, valid_until: days(-150), status: 'expired' }, 200),
  coupon({ code: 'FLASH100', discount_type: 'fixed', discount_value: 2000, max_redemptions: 100, redeemed_count: 100, status: 'exhausted' }, 30),
]

export const redemptions = new Map<string, Array<{ email: string; order_no: string; discount: number; at: string; reverted: boolean }>>()

coupons.forEach((c) => {
  const n = Math.min(c.redeemed_count, 3)
  redemptions.set(
    c.id,
    Array.from({ length: n }, (_, i) => ({
      email: ['zhang.wei@example.net', 'mei.x@mail.example.com', 'tomato@example.test'][i]!,
      order_no: `PD-2609-${3312 + i}`,
      discount: [11980, 1180, 2780][i]!,
      at: days(-i - 0.2),
      reverted: i === 2,
    })),
  )
})

/** normalizeCouponReq 的复刻：返回错误或规范化后的字段 */
export function normalizeCoupon(body: Json, needCode: boolean): MockResult | Omit<Coupon, 'id' | 'redeemed_count' | 'status' | 'created_at'> {
  const code = text(body.code).trim().toUpperCase()
  const fields: Record<string, string> = {}
  if (needCode && code === '') fields.code = '必填'
  const type = body.discount_type
  const value = int(body.discount_value) ?? 0
  if (type === 'percent') {
    if (value < 1 || value > 10000) fields.discount_value = '折扣需在 0.01% 到 100% 之间'
  } else if (type === 'fixed') {
    if (value < 1) fields.discount_value = '立减金额需大于 0'
  } else {
    fields.discount_type = '只支持 percent 或 fixed'
  }
  if (Object.keys(fields).length) return invalid(fields)
  const time = (v: unknown): string | null | 'bad' => {
    const s = text(v).trim()
    if (s === '') return null
    const t = new Date(/Z|[+-]\d\d:\d\d$/.test(s) ? s : `${s}:00`)
    return Number.isNaN(t.getTime()) ? 'bad' : t.toISOString()
  }
  const from = time(body.valid_from)
  const until = time(body.valid_until)
  if (from === 'bad' || until === 'bad') return err(422, 'validation_failed', '时间格式不正确')
  if (from && until && until <= from) return invalid({ valid_until: '结束时间必须晚于开始时间' })
  const perUser = int(body.max_redemptions_per_user)

  let groupId: string | null = null
  if (body.user_group_id !== undefined && body.user_group_id !== null) {
    const g = text(body.user_group_id)
    if (!UUID.test(g)) fields.user_group_id = '格式不正确'
    else groupId = g
  }

  if (Object.keys(fields).length) return invalid(fields)

  return {
    code,
    name: text(body.name) || code,
    discount_type: type as Coupon['discount_type'],
    discount_value: value,
    max_discount: int(body.max_discount),
    min_order_amount: int(body.min_order_amount) ?? 0,
    max_redemptions: int(body.max_redemptions),
    max_redemptions_per_user: perUser && perUser > 0 ? perUser : 1,
    applicable_plan_ids: Array.isArray(body.applicable_plan_ids) ? body.applicable_plan_ids.map(String) : [],
    user_group_id: groupId,
    valid_from: from,
    valid_until: until,
  }
}

const ALPHABET = 'ABCDEFGHJKMNPQRSTUVWXYZ23456789'

export const randomCode = (n: number) => Array.from({ length: n }, () => ALPHABET[randomInt(ALPHABET.length)]).join('')

export const safePrefix = (p: string) => p.length <= 8 && /^[A-Z0-9]*$/.test(p)
