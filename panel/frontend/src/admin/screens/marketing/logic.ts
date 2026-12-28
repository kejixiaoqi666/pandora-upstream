import { formatDate, formatDateTime, formatMoney, GIB as GB, trimDecimals } from '../../../core/format'
import type { Coupon, Plan } from './schemas'

// ---------------------------------------------------------------------------
// 输入换算：界面填元与百分比，接口收分与万分比。只认最多两位小数，
// 否则返回 null 让表单报错——静默四舍五入会让「立减 9.999」变成别的数。
// ---------------------------------------------------------------------------
const DECIMAL = /^\d+(\.\d{1,2})?$/

/** '10' → 1000，'10.5' → 1050；空串、负数、三位小数返回 null */
export function yuanToMinor(input: string): number | null {
  const s = input.trim()
  if (!DECIMAL.test(s)) return null
  const [units, cents = ''] = s.split('.')
  return Number(units) * 100 + Number(cents.padEnd(2, '0'))
}

/** 1050 → '10.50'，1000 → '10' */
export function minorToYuan(minor: number): string {
  const units = Math.trunc(minor / 100)
  const cents = Math.abs(minor % 100)
  return cents ? `${units}.${String(cents).padStart(2, '0')}` : String(units)
}

/** 百分比输入到万分比：'15' → 1500，'15.5' → 1550 */
export const percentToBasisPoints = (input: string): number | null => yuanToMinor(input)

/** 万分比到百分比文字：1550 → '15.5' */
export function basisPointsToPercent(bp: number): string {
  return String(bp / 100)
}

/** 非负整数输入：'' → null（未填），'12' → 12，'1.5' / '-1' → NaN（非法） */
export function parseCount(input: string): number | null {
  const s = input.trim()
  if (s === '') return null
  return /^\d+$/.test(s) ? Number(s) : Number.NaN
}

export { GB }

/** 字节到「100 GB」：整 GB 不带小数，其余保留一位 */
export function formatGB(bytes: number): string {
  const gb = bytes / GB
  return `${trimDecimals(gb, 1)} GB`
}

/** datetime-local 的「YYYY-MM-DDTHH:MM」按浏览器时区转成 RFC3339（带 Z）；空串 → '' */
export function localInputToIso(value: string): string {
  if (!value) return ''
  const t = new Date(value)
  return Number.isNaN(t.getTime()) ? '' : t.toISOString()
}

export const pad = (n: number) => String(n).padStart(2, '0')

export type Tone = import('../../../ui').StatusTagTone

// ---------------------------------------------------------------------------
// 优惠券
// ---------------------------------------------------------------------------

/** percent：discount_value/100 %；fixed：立减金额 */
export function discountLabel(c: Pick<Coupon, 'discount_type' | 'discount_value'>): string {
  return c.discount_type === 'percent' ? `${basisPointsToPercent(c.discount_value)}% 折扣` : `立减 ${formatMoney(c.discount_value)}`
}

/** 用量：「412 / 1000」与进度比例；上限 null 为「不限」、比例 0 */
export function usage(c: Pick<Coupon, 'redeemed_count' | 'max_redemptions'>): { label: string; ratio: number } {
  if (c.max_redemptions === null) return { label: `${c.redeemed_count} / 不限`, ratio: 0 }
  const ratio = c.max_redemptions > 0 ? Math.min(1, c.redeemed_count / c.max_redemptions) : 0
  return { label: `${c.redeemed_count} / ${c.max_redemptions}`, ratio }
}

/** 列表里的短日期：今年的写 MM-DD，别的年份写全（光看「10-21」分不清是哪一年、过没过期） */
function shortDate(iso: string, now: Date): string {
  const full = formatDate(iso)
  return new Date(iso).getFullYear() === now.getFullYear() ? full.slice(5) : full
}

/** 有效期标签：short 用于列表列，full 用于 title 与详情；已过结束时间的直接写「已过期」 */
export function couponPeriodLabel(
  c: Pick<Coupon, 'valid_from' | 'valid_until'>,
  now: Date,
): { short: string; full: string } {
  const fromFuture = c.valid_from ? new Date(c.valid_from).getTime() > now.getTime() : false
  const expired = c.valid_until ? new Date(c.valid_until).getTime() <= now.getTime() : false
  const prefix = fromFuture && c.valid_from ? `${shortDate(c.valid_from, now)} 起 · ` : ''
  const suffix = c.valid_until ? (expired ? '已过期' : `至 ${shortDate(c.valid_until, now)}`) : '长期'
  const short = `${prefix}${suffix}`
  const fromFull = c.valid_from ? formatDate(c.valid_from) : '创建即生效'
  const untilFull = c.valid_until ? formatDate(c.valid_until) : '长期'
  return { short, full: `${fromFull} → ${untilFull}` }
}

/** 适用套餐：空 →「全部套餐」；套餐目录没取到（加载中或失败）时退回「N 个套餐」 */
export function planScopeLabel(ids: readonly string[], plans: readonly Plan[] | undefined): string {
  if (ids.length === 0) return '全部套餐'
  if (!plans) return `${ids.length} 个套餐`
  return ids.map((id) => plans.find((p) => p.id === id)?.name ?? '已删除的套餐').join('、')
}

/**
 * 已经不能用的券：过了结束时间，或总次数用完（与后端列表排序同一口径，repo/coupons.go 的 couponUnusable）。
 * 真后端的 status 只有 active / paused，过期、用完要从日期和次数看；假后端另有 expired / exhausted 两个状态
 */
export function couponUnusable(c: Pick<Coupon, 'status' | 'valid_until' | 'max_redemptions' | 'redeemed_count'>, now: Date): boolean {
  if (!couponState(c.status).switchable) return true
  if (c.valid_until && new Date(c.valid_until).getTime() <= now.getTime()) return true
  return c.max_redemptions != null && c.redeemed_count >= c.max_redemptions
}

/** 只有 active / paused 能切换；expired、exhausted 在「全部」里显示成标签（契约：设计缺，待补·前端） */
export function couponState(status: string): { switchable: boolean; on: boolean; tag: { label: string; tone: Tone } | null } {
  if (status === 'active') return { switchable: true, on: true, tag: null }
  if (status === 'paused') return { switchable: true, on: false, tag: null }
  if (status === 'expired') return { switchable: false, on: false, tag: { label: '已过期', tone: 'neutral' } }
  if (status === 'exhausted') return { switchable: false, on: false, tag: { label: '已用完', tone: 'neutral' } }
  return { switchable: false, on: false, tag: { label: status, tone: 'neutral' } }
}

/** 批次标签：name 与 code 不同才显示（后端没有 batch 概念，靠同名归批） */
export const couponBatchLabel = (c: Pick<Coupon, 'code' | 'name'>) => (c.name && c.name !== c.code ? c.name : '')

export interface CouponForm {
  code: string
  prefix: string
  count: string
  name: string
  kind: 'percent' | 'fixed'
  value: string
  maxRedemptions: string
  perUser: string
  minOrder: string
  maxDiscount: string
  validFrom: string
  validUntil: string
  planIds: string[]
}

export const emptyCouponForm = (batch: boolean): CouponForm => ({
  code: '',
  prefix: '',
  count: '50',
  name: '',
  kind: 'percent',
  value: batch ? '15' : '10',
  maxRedemptions: batch ? '1' : '',
  perUser: '1',
  minOrder: '',
  maxDiscount: '',
  validFrom: '',
  validUntil: '',
  planIds: [],
})

export type FieldErrors = Record<string, string>
/**
 * 改了一格之后还该留着的报错：已经报出来的里面，按现在的内容仍然不对的。
 * 一次提交报几处错时，改对一处只收掉那一处；全清掉的话其余几处看不见了，弹窗也会一下子矮一截
 */
export function keepErrors(shown: FieldErrors, now: FieldErrors): FieldErrors {
  return Object.fromEntries(Object.entries(now).filter(([k]) => k in shown))
}
export type Built<T> = { ok: true; body: T } | { ok: false; errors: FieldErrors }

/** 券表单上有输入框、能就地标红的字段（错误键与后端 fields 同名）；不在这里的键没有位置显示 */
const COUPON_SHOWN_FIELDS = ['name', 'prefix', 'count', 'code', 'discount_value', 'max_discount', 'max_redemptions', 'max_redemptions_per_user', 'min_order_amount', 'valid_from', 'valid_until', 'applicable_plan_ids'] as const

/**
 * 后端回了表单上没有输入框的字段错误（如 user_group_id）：原来被表单收下却哪里都不显示，点「创建」像没反应。
 * 这些原因在表单顶部逐条列出。
 */
export function unshownCouponErrors(errors: FieldErrors): string[] {
  return Object.entries(errors)
    .filter(([k]) => !(COUPON_SHOWN_FIELDS as readonly string[]).includes(k))
    .map(([, v]) => v)
}

/** 收进「使用限制」的字段：这些有错时要把它展开。名称只有单张券收进去，批量时它是主字段 */
export function hasLimitError(errors: FieldErrors, batch: boolean): boolean {
  return ['max_discount', 'max_redemptions', 'max_redemptions_per_user', 'min_order_amount', 'valid_from', 'applicable_plan_ids', ...(batch ? [] : ['name'])].some((k) => errors[k])
}

/** 「使用限制」收起时的一行现状；填错的项不写，提交时会展开标红 */
export function couponLimitSummary(f: CouponForm, plans: readonly Plan[] | undefined): string {
  const parts: string[] = []
  const perUser = parseCount(f.perUser)
  if (perUser) parts.push(`每人 ${perUser} 次`)
  const max = parseCount(f.maxRedemptions)
  if (max === null) parts.push('总次数不限')
  else if (max) parts.push(`每码共 ${max} 次`)
  const min = yuanToMinor(f.minOrder)
  if (min) parts.push(`满 ${formatMoney(min)}`)
  const cap = f.kind === 'percent' ? yuanToMinor(f.maxDiscount) : null
  if (cap) parts.push(`最多减 ${formatMoney(cap)}`)
  const from = localInputToIso(f.validFrom)
  if (from) parts.push(`${formatDateTime(from)} 起`)
  parts.push(planScopeLabel(f.planIds, plans))
  return parts.join(' · ')
}

/** 折扣填的是「减百分之几」，和口头的「打几折」相反：旁边换算出来，免得想打九折却填成 90 */
export function percentHint(input: string): string | undefined {
  const bp = percentToBasisPoints(input)
  if (bp === null || bp < 1 || bp > 10000) return undefined
  return bp === 10000 ? '全免' : `相当于打 ${trimDecimals((10000 - bp) / 1000, 3)} 折`
}

/** 与后端批量生成同一套字符（promo/service/rules.go 的 couponAlphabet）：去掉 I、L、O、0、1，人工抄写易混 */
const CODE_ALPHABET = 'ABCDEFGHJKMNPQRSTUVWXYZ23456789'

/** 随机 8 位优惠码。248 是 31 的倍数，超出的字节丢掉重取，各字符概率相等 */
export function randomCouponCode(): string {
  let code = ''
  while (code.length < 8) {
    for (const b of crypto.getRandomValues(new Uint8Array(16))) {
      if (b < 248 && code.length < 8) code += CODE_ALPHABET[b % CODE_ALPHABET.length]
    }
  }
  return code
}

/** 批量生成前端上限 500（设计），后端 1000 */
export const COUPON_BATCH_MAX = 500

/**
 * 表单 → POST v1/coupons（单张）或 POST v1/coupons/batch 的请求体。错误键与后端 fields 同名
 * （code / prefix / count / name / discount_value …），接口 422 回来时同一处标红。
 */
export function buildCouponRequest(f: CouponForm, batch: boolean): Built<Record<string, unknown>> {
  const errors: FieldErrors = {}
  const body: Record<string, unknown> = {}
  if (batch) {
    const prefix = f.prefix.trim().toUpperCase()
    if (!/^[A-Z0-9]{0,8}$/.test(prefix)) errors.prefix = '只能用大写字母和数字，最多 8 位'
    const count = parseCount(f.count)
    if (count === null || Number.isNaN(count) || count < 1 || count > COUPON_BATCH_MAX) errors.count = `一次生成 1 到 ${COUPON_BATCH_MAX} 张`
    if (!f.name.trim()) errors.name = '必填，之后靠它找回这一批'
    Object.assign(body, { prefix, count, name: f.name.trim() })
  } else {
    const code = f.code.trim().toUpperCase()
    if (!code) errors.code = '请填写优惠码'
    body.code = code
    if (f.name.trim()) body.name = f.name.trim()
  }
  const value = f.kind === 'percent' ? percentToBasisPoints(f.value) : yuanToMinor(f.value)
  if (value === null || value < 1 || (f.kind === 'percent' && value > 10000)) {
    errors.discount_value = f.kind === 'percent' ? '折扣填 0.01 到 100 之间的数' : '立减金额需大于 0，最多两位小数'
  }
  Object.assign(body, { discount_type: f.kind, discount_value: value ?? 0 })

  const max = parseCount(f.maxRedemptions)
  if (Number.isNaN(max) || max === 0) errors.max_redemptions = '填正整数，留空为不限'
  body.max_redemptions = max
  const perUser = parseCount(f.perUser)
  if (perUser === null || Number.isNaN(perUser) || perUser < 1) errors.max_redemptions_per_user = '每人至少可用 1 次'
  else body.max_redemptions_per_user = perUser
  if (f.minOrder.trim()) {
    const min = yuanToMinor(f.minOrder)
    if (min === null) errors.min_order_amount = '填金额，最多两位小数'
    else body.min_order_amount = min
  }
  if (f.kind === 'percent' && f.maxDiscount.trim()) {
    const cap = yuanToMinor(f.maxDiscount)
    if (cap === null || cap < 1) errors.max_discount = '填大于 0 的金额，留空为不封顶'
    else body.max_discount = cap
  }
  if (f.validFrom) {
    const iso = localInputToIso(f.validFrom)
    if (!iso) errors.valid_from = '时间格式不正确'
    else body.valid_from = iso
  }
  if (f.validUntil) {
    const iso = localInputToIso(f.validUntil)
    if (!iso) errors.valid_until = '时间格式不正确'
    else if (new Date(iso).getTime() <= Date.now()) errors.valid_until = '结束时间要晚于现在'
    else body.valid_until = iso
  }
  if (f.validFrom && f.validUntil && !errors.valid_from && !errors.valid_until) {
    if (new Date(body.valid_until as string).getTime() <= new Date(body.valid_from as string).getTime()) {
      errors.valid_until = '结束时间要晚于开始时间'
      delete body.valid_until
    }
  }
  if (f.planIds.length) body.applicable_plan_ids = f.planIds
  return Object.keys(errors).length ? { ok: false, errors } : { ok: true, body }
}
