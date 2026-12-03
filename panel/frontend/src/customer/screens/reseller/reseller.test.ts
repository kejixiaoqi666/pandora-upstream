import { describe, expect, it } from 'vitest'
import { destroyConsequence, discountText, itemActions, parseLinks, parseOpen, refundRule, resellerUnitPrice } from './model'

describe('reseller model', () => {
  it('分销单价向零截断到分，折扣封顶一折（同 Go resellerPrice）', () => {
    // 2900 × 0.85 = 2465；1999 × 0.85 = 1699.15 → 1699；1990 × 0.6667 = 1326.733 → 1326（四舍五入会是 1327）
    expect(resellerUnitPrice(2900, 1500)).toBe(2465)
    expect(resellerUnitPrice(1999, 1500)).toBe(1699)
    expect(resellerUnitPrice(1990, 3333)).toBe(1326)
    expect(resellerUnitPrice(1000, 9999)).toBe(100)
    expect(resellerUnitPrice(1000, -5)).toBe(1000)
  })

  it('折扣说法：0 按零售价，万分比换成几折', () => {
    expect(discountText(0)).toBe('按零售价')
    expect(discountText(1500)).toBe('8.5 折')
    expect(discountText(2000)).toBe('8 折')
    expect(discountText(9000)).toBe('1 折')
  })

  it('批量开：份数 1–200，备注不能比份数多、每行最多 16 字', () => {
    expect(parseOpen('3', 'a\n\n b \n')).toEqual({ count: 3, labels: ['a', 'b'] })
    expect(parseOpen('0', '')).toEqual({ error: { count: '一次开 1–200 份' } })
    expect(parseOpen('201', '')).toEqual({ error: { count: '一次开 1–200 份' } })
    expect(parseOpen('1.5', '')).toEqual({ error: { count: '一次开 1–200 份' } })
    expect(parseOpen('1', 'a\nb')).toHaveProperty('error.labels')
    expect(parseOpen('2', 'x\n' + '字'.repeat(17))).toEqual({ error: { labels: '第 2 行备注超过 16 个字' } })
    expect(parseOpen('1', '字'.repeat(16))).toEqual({ count: 1, labels: ['字'.repeat(16)] })
  })

  it('按链接续费：按空白与逗号拆、去重', () => {
    expect(parseLinks('https://a/s/1\nhttps://a/s/2, https://a/s/1')).toEqual({ links: ['https://a/s/1', 'https://a/s/2'] })
    expect(parseLinks('  \n ')).toHaveProperty('error')
  })

  it('销毁预估：待激活原数退、7 天窗口写剩几天、过了窗口不退', () => {
    expect(refundRule({ rule: 'flat_window', refund: 2400, activation_pending: false, window_remaining_seconds: 4 * 86400 - 10 })).toBe('激活后 7 天内全退，还剩 4 天')
    expect(refundRule({ rule: 'flat_window', refund: 0, activation_pending: false, window_remaining_seconds: 0 })).toBe('激活已超过 7 天，销毁不退钱')
    expect(refundRule({ rule: 'prorated', refund: 900, activation_pending: true, window_remaining_seconds: null })).toBe('客户还没用过，原数退回')
    expect(destroyConsequence({ rule: 'prorated', refund: 1376, activation_pending: false, window_remaining_seconds: null })).toContain('预计退回 ¥13.76')
    expect(destroyConsequence({ rule: 'flat_window', refund: 0, activation_pending: false, window_remaining_seconds: 0 })).toContain('不退钱')
  })

  it('能做什么：停用的都不能，一次性不能续，过期不能换链接', () => {
    const once = new Set(['p1'])
    expect(itemActions({ state: 'ended', plan_id: 'p2' }, once)).toEqual({ renew: false, rotate: false, destroy: false })
    expect(itemActions({ state: 'live', plan_id: 'p1' }, once)).toEqual({ renew: false, rotate: true, destroy: true })
    expect(itemActions({ state: 'expired', plan_id: 'p2' }, once)).toEqual({ renew: true, rotate: false, destroy: true })
    expect(itemActions({ state: 'pending', plan_id: 'p2' }, once)).toEqual({ renew: true, rotate: true, destroy: true })
  })
})
