import { moneyInput } from '../../../core/format'
import type { Storefront, StorefrontItem } from './schemas'

// 分销中心「分站」标签的纯逻辑：售价输入框（元）与接口（分）互转、按拿货价加价、按套餐分组、保存的请求体。

/** 分 → 输入框里的元：整元不带小数；没上架为空串 */
export const yuanText = (cents: number | null) => (cents === null ? '' : cents % 100 === 0 ? String(cents / 100) : moneyInput(cents))

/** 输入框里的元 → 分：空 = 不上架（null）；最多两位小数 */
export function parseYuan(raw: string): { cents: number | null } | { error: string } {
  const s = raw.trim().replace(/^¥/, '')
  if (s === '') return { cents: null }
  if (!/^\d{1,6}(\.\d{1,2})?$/.test(s)) return { error: '填金额，最多两位小数' }
  const [int, frac = ''] = s.split('.')
  return { cents: Number(int) * 100 + Number(frac.padEnd(2, '0')) }
}

/** 分站售价上限（分），与服务端同值 */
const PRICE_MAX = 1_000_000

/** 一档的售价框：填好了给分，否则给要显示的原因 */
export function checkPrice(item: Pick<StorefrontItem, 'cost'>, raw: string): { cents: number } | { error: string } {
  const p = parseYuan(raw)
  if ('error' in p) return p
  if (!p.cents) return { error: '填一个价格' }
  if (p.cents < item.cost) return { error: `不能低于拿货价 ¥${moneyInput(item.cost)}` }
  if (p.cents > PRICE_MAX) return { error: '不能超过 ¥10000' }
  return { cents: p.cents }
}

/** 拿货价加 pct%，零头进到整元（进位保证不低于拿货价） */
export const markedUp = (cost: number, pct: number): number => Math.ceil((cost * (100 + pct)) / 10_000) * 100

/** 标了价却低于现在的拿货价（零售价或折扣变过）：客户那边已经不显示这一档 */
export const belowCost = (i: Pick<StorefrontItem, 'cost' | 'amount'>): boolean => i.amount !== null && i.amount < i.cost

/** 要改的部分：prices 是 price_id → 分，null = 下架 */
export interface StorefrontChange {
  enabled?: boolean
  title?: string
  prices?: Record<string, number | null>
}

/**
 * 保存的请求体（全量：没列的档 = 下架）：没提到的照现状。
 * 低于拿货价的档服务端整份拒收，会挡住别的档和开关，而它对客户本来就不显示，所以没提到时不带上（变成没上架）。
 */
export function saveBody(front: Storefront, change: StorefrontChange): { enabled: boolean; title: string; prices: { price_id: string; amount: number }[] } {
  const prices = front.items.flatMap((i) => {
    const next = change.prices?.[i.price_id]
    const amount = next !== undefined ? next : belowCost(i) ? null : i.amount
    return amount === null ? [] : [{ price_id: i.price_id, amount }]
  })
  return { enabled: change.enabled ?? front.enabled, title: (change.title ?? front.title).trim(), prices }
}

/** 按套餐分组，保持接口给的顺序 */
export function byPlan(items: readonly StorefrontItem[]): { plan_id: string; plan_name: string; items: StorefrontItem[] }[] {
  const groups: { plan_id: string; plan_name: string; items: StorefrontItem[] }[] = []
  for (const i of items) {
    const g = groups.find((x) => x.plan_id === i.plan_id)
    if (g) g.items.push(i)
    else groups.push({ plan_id: i.plan_id, plan_name: i.plan_name, items: [i] })
  }
  return groups
}
