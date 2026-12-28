import { moneyInput } from '../../../core/format'
import type { StorefrontItem } from './schemas'

// 分销中心「分站」标签的纯逻辑：售价输入框（元）与接口（分）互转、按套餐分组、保存的请求体。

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

export type Draft = Record<string, string>

export const draftOf = (items: readonly StorefrontItem[]): Draft => Object.fromEntries(items.map((i) => [i.price_id, yuanText(i.amount)]))

/** 空着的档按零售价填上（已填的不动） */
export const fillRetail = (items: readonly StorefrontItem[], draft: Draft): Draft =>
  Object.fromEntries(items.map((i) => [i.price_id, draft[i.price_id]?.trim() ? draft[i.price_id]! : yuanText(i.list_amount)]))

/** 每份利润（分）：售价 − 拿货价；没上架或填错为 null */
export function profitOf(item: Pick<StorefrontItem, 'cost'>, text: string): number | null {
  const p = parseYuan(text)
  return 'cents' in p && p.cents !== null ? p.cents - item.cost : null
}

/** 保存的请求体（全量：留空的档不列 = 下架）与本地能看出的错（键同服务端的 prices.<price_id>） */
export function pricesBody(items: readonly StorefrontItem[], draft: Draft): { prices: { price_id: string; amount: number }[]; errors: Record<string, string> } {
  const prices: { price_id: string; amount: number }[] = []
  const errors: Record<string, string> = {}
  for (const i of items) {
    const p = parseYuan(draft[i.price_id] ?? '')
    if ('error' in p) errors[`prices.${i.price_id}`] = p.error
    else if (p.cents !== null) prices.push({ price_id: i.price_id, amount: p.cents })
  }
  return { prices, errors }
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

/** 和接口里的现状比，有没有没存的改动 */
export function dirty(items: readonly StorefrontItem[], draft: Draft, enabled: boolean, title: string, saved: { enabled: boolean; title: string }): boolean {
  if (enabled !== saved.enabled || title.trim() !== saved.title) return true
  return items.some((i) => {
    const p = parseYuan(draft[i.price_id] ?? '')
    return !('cents' in p) || p.cents !== i.amount
  })
}
