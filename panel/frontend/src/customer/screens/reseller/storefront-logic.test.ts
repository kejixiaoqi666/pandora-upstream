import { describe, expect, it } from 'vitest'
import type { StorefrontItem } from './schemas'
import { byPlan, dirty, draftOf, fillRetail, parseYuan, pricesBody, profitOf, yuanText } from './storefront-logic'

const item = (price_id: string, amount: number | null, plan = 'std'): StorefrontItem => ({
  plan_id: plan, plan_name: plan === 'std' ? '标准版' : '专业版', kind: 'subscription', price_id, interval: 'month', interval_count: 1, validity_days: null,
  list_amount: 2900, cost: 2320, amount,
})

describe('分销中心 · 分站售价', () => {
  it('元与分互转：空是不上架，最多两位小数', () => {
    expect(yuanText(2400)).toBe('24')
    expect(yuanText(2450)).toBe('24.50')
    expect(yuanText(null)).toBe('')
    expect(parseYuan('24')).toEqual({ cents: 2400 })
    expect(parseYuan(' ¥24.5 ')).toEqual({ cents: 2450 })
    expect(parseYuan('0.07')).toEqual({ cents: 7 })
    expect(parseYuan('')).toEqual({ cents: null })
    expect(parseYuan('24.555')).toHaveProperty('error')
    expect(parseYuan('-1')).toHaveProperty('error')
    expect(parseYuan('abc')).toHaveProperty('error')
  })

  it('利润 = 售价 − 拿货价；没上架为 null', () => {
    expect(profitOf(item('a', null), '35')).toBe(1180)
    expect(profitOf(item('a', null), '20')).toBe(-320)
    expect(profitOf(item('a', null), '')).toBeNull()
    expect(profitOf(item('a', null), 'x')).toBeNull()
  })

  it('保存是全量：留空的不列，填错的标到那一行', () => {
    const items = [item('a', 3500), item('b', null), item('c', 3000)]
    expect(pricesBody(items, { a: '35', b: '', c: '30.5' })).toEqual({ prices: [{ price_id: 'a', amount: 3500 }, { price_id: 'c', amount: 3050 }], errors: {} })
    expect(pricesBody(items, { a: '35', b: '1.234', c: '' }).errors).toEqual({ 'prices.b': '填金额，最多两位小数' })
  })

  it('空着的按零售价填，已填的不动', () => {
    const items = [item('a', 3500), item('b', null)]
    expect(fillRetail(items, draftOf(items))).toEqual({ a: '35', b: '29' })
  })

  it('有没有没存的改动', () => {
    const items = [item('a', 3500), item('b', null)]
    const saved = { enabled: true, title: '小蓝' }
    expect(dirty(items, draftOf(items), true, '小蓝', saved)).toBe(false)
    expect(dirty(items, draftOf(items), true, ' 小蓝 ', saved)).toBe(false)
    expect(dirty(items, draftOf(items), false, '小蓝', saved)).toBe(true)
    expect(dirty(items, { a: '35.00', b: '' }, true, '小蓝', saved)).toBe(false)
    expect(dirty(items, { a: '36', b: '' }, true, '小蓝', saved)).toBe(true)
    expect(dirty(items, { a: '35', b: 'x' }, true, '小蓝', saved)).toBe(true)
  })

  it('按套餐分组，顺序不变', () => {
    expect(byPlan([item('a', null), item('p', null, 'pro'), item('b', null)]).map((g) => [g.plan_name, g.items.map((i) => i.price_id)])).toEqual([
      ['标准版', ['a', 'b']],
      ['专业版', ['p']],
    ])
  })
})
