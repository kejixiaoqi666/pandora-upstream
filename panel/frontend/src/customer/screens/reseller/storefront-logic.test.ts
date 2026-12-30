import { describe, expect, it } from 'vitest'
import type { Storefront, StorefrontItem } from './schemas'
import { byPlan, checkPrice, markedUp, parseYuan, saveBody, yuanText } from './storefront-logic'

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

  it('一档的售价：不低于拿货价（等于可以），不超过一万元，不能空着', () => {
    const i = item('a', null)
    expect(checkPrice(i, '23.20')).toEqual({ cents: 2320 })
    expect(checkPrice(i, '23.19')).toEqual({ error: '不能低于拿货价 ¥23.20' })
    expect(checkPrice(i, '10000')).toEqual({ cents: 1_000_000 })
    expect(checkPrice(i, '10000.01')).toHaveProperty('error')
    expect(checkPrice(i, '')).toHaveProperty('error')
    expect(checkPrice({ cost: 0 }, '0')).toHaveProperty('error')
  })

  it('按拿货价加价：零头进到整元，不低于拿货价；正好整元不多进', () => {
    expect(markedUp(2320, 50)).toBe(3500) // 34.80
    expect(markedUp(2320, 0)).toBe(2400) // 23.20
    expect(markedUp(2000, 10)).toBe(2200) // 22.00
  })

  it('保存只改提到的：别的档、开关、分站名照现状，null 是下架', () => {
    const front: Storefront = { enabled: true, code: 'c', title: '小蓝', url: '', items: [item('a', 3500), item('b', null), item('c', 3000)] }
    expect(saveBody(front, { prices: { b: 2900, c: null } })).toEqual({ enabled: true, title: '小蓝', prices: [{ price_id: 'a', amount: 3500 }, { price_id: 'b', amount: 2900 }] })
    expect(saveBody(front, { enabled: false, title: ' 小红 ' })).toEqual({ enabled: false, title: '小红', prices: [{ price_id: 'a', amount: 3500 }, { price_id: 'c', amount: 3000 }] })
  })

  it('已经低于拿货价的档不带上，免得挡住别的档保存；改好了照样能存', () => {
    const front: Storefront = { enabled: true, code: 'c', title: '', url: '', items: [item('low', 2000), item('b', 3000)] }
    expect(saveBody(front, { prices: { b: 3100 } }).prices).toEqual([{ price_id: 'b', amount: 3100 }])
    expect(saveBody(front, { prices: { low: 2500 } }).prices).toEqual([{ price_id: 'low', amount: 2500 }, { price_id: 'b', amount: 3000 }])
  })

  it('按套餐分组，顺序不变', () => {
    expect(byPlan([item('a', null), item('p', null, 'pro'), item('b', null)]).map((g) => [g.plan_name, g.items.map((i) => i.price_id)])).toEqual([
      ['标准版', ['a', 'b']],
      ['专业版', ['p']],
    ])
  })
})
