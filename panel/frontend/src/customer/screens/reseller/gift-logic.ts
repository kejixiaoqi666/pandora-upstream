import type { GiftCard, GiftStatus } from './schemas'

// 旧卡也可能是兑换时扣款，不能用扣款方式判断管理权或兑换域名。
export function giftGroup(c: Pick<GiftCard, 'shop_managed' | 'pay_on_redeem'>) {
  return c.shop_managed ? '本店管理' : c.pay_on_redeem ? '密码卡（兑换扣款）' : '密码卡（已预付）'
}

export function giftAddress(cards: readonly Pick<GiftCard, 'shop_managed'>[], current: string, platform: string) {
  return cards.every((c) => c.shop_managed) ? current : platform
}

/** 一次开卡、取卡密、退款最多几张（Go ResellerBatchMax、GiftCardPickMax） */
export const GIFT_BATCH_MAX = 200
/** 简介、介绍的字数上限（Go taglineMax、introMax，与库里 CHECK 同值） */
export const TAGLINE_MAX = 60
export const INTRO_MAX = 500

export const GIFT_STATUS_TEXT: Readonly<Record<GiftStatus, string>> = {
  stock: '没取出',
  revealed: '已取出',
  redeemed: '已兑换',
  voided: '已作废',
}

export const giftStatusText = (status: GiftStatus, payOnRedeem: boolean) => status === 'voided' && !payOnRedeem ? '已退款' : GIFT_STATUS_TEXT[status]

export const GIFT_STATUS_TONE: Readonly<Record<GiftStatus, 'brand' | 'warn' | 'neutral' | 'danger'>> = {
  stock: 'brand',
  revealed: 'warn',
  redeemed: 'neutral',
  voided: 'danger',
}

/** 列表上显示的卡号：前缀-…-末尾 4 位（列表里没有完整卡密） */
export const giftMask = (prefix: string, tail: string) => `${prefix ? `${prefix}-` : ''}…-${tail}`

/** 这张卡这一行的时间说明：兑换、取出、退款、开卡哪个最近说哪个 */
export function giftWhen(c: Pick<GiftCard, 'status' | 'created_at' | 'revealed_at' | 'redeemed_at' | 'voided_at' | 'pay_on_redeem'>, fmt: (iso: string) => string): string {
  if (c.status === 'redeemed' && c.redeemed_at) return `兑换于 ${fmt(c.redeemed_at)}`
  if (c.status === 'voided' && c.voided_at) return `${c.pay_on_redeem ? '作废' : '退款'}于 ${fmt(c.voided_at)}`
  if (c.status === 'revealed' && c.revealed_at) return `取出于 ${fmt(c.revealed_at)}`
  return `开于 ${fmt(c.created_at)}`
}

/** 只选未兑换且未作废的卡。 */
export const giftPickable = (s: GiftStatus) => s === 'stock' || s === 'revealed'

export const giftCanCancel = (c: Pick<GiftCard, 'status' | 'pay_on_redeem'>) => c.status === 'stock' || (c.pay_on_redeem && c.status === 'revealed')

/** 卡号末尾的查找词：只留字母数字、转大写、最多取最后 4 位（与 Go GiftCards 的 tail 同口径） */
export function giftTailQuery(raw: string): string {
  const s = raw.toUpperCase().replace(/[^0-9A-Z]/g, '')
  return s.slice(-4)
}

/** 复制与下载的文本：第一行是兑换页地址（有的话），下面一行一张卡密 */
export function giftCodesText(codes: readonly string[], redeemUrl: string): string {
  return [...(redeemUrl ? [`兑换页：${redeemUrl}`] : []), ...codes].join('\n') + '\n'
}

/** 下载时替换套餐名里不能进文件名的字符 */
export function giftFileName(planName: string, n: number): string {
  const safe = planName.replace(/[\\/:*?"<>|\s]+/g, '_').slice(0, 40) || '套餐'
  return `兑换码-${safe}-${n}张.txt`
}

/** 开卡张数：1–200 的整数 */
export function parseGiftCount(text: string): { count: number } | { error: string } {
  const t = text.trim()
  if (!/^\d+$/.test(t)) return { error: `一次开 1–${GIFT_BATCH_MAX} 张` }
  const n = Number(t)
  if (n < 1 || n > GIFT_BATCH_MAX) return { error: `一次开 1–${GIFT_BATCH_MAX} 张` }
  return { count: n }
}

/** 退款确认里的「套餐 张数：尾号 …」，按套餐归在一起 */
export function giftRefundSummary(cards: readonly Pick<GiftCard, 'plan_name' | 'tail'>[]): string {
  const by = new Map<string, string[]>()
  for (const c of cards) by.set(c.plan_name, [...(by.get(c.plan_name) ?? []), c.tail])
  return [...by].map(([plan, tails]) => `${plan} ${tails.length} 张：尾号 ${tails.join('、')}`).join('；')
}
