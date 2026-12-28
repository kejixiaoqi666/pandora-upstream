import { describe, expect, it } from 'vitest'
import { withShop } from './api'
import { addHrefOf, defaultMethod, expiryText, headlinePrice, methodRows, monthly, orderHash, ORDERS_KEY, parseOrderHash, periodLabel, perPeriod, planFacts, readOrders, safeUrl, saveOrder, updateSavedStatus, type SavedOrder } from './logic'
import type { PayMethod } from './schemas'

const TOKEN = 'ab'.repeat(32)

function memory(): Pick<Storage, 'getItem' | 'setItem'> & { data: Map<string, string> } {
  const data = new Map<string, string>()
  return { data, getItem: (k) => data.get(k) ?? null, setItem: (k, v) => void data.set(k, v) }
}

const order = (id: string, at: string, s = 'k3f9q2xa'): SavedOrder => ({ id, token: TOKEN, s, order_no: `SF-${id}`, plan_name: '标准版', amount: 3500, kind: 'new', at, status: 'pending' })

describe('分站 · 付款回跳', () => {
  it('地址里只有订单号，不带 token', () => {
    expect(orderHash('0193a000-0000-7000-8000-000000000001')).toBe('#order=0193a000-0000-7000-8000-000000000001')
    expect(parseOrderHash('#order=0193a000-0000-7000-8000-000000000001')).toBe('0193a000-0000-7000-8000-000000000001')
    // 旧写法（带 token）、别的 hash 都不认
    expect(parseOrderHash(`#order=abc.${TOKEN}`)).toBeNull()
    expect(parseOrderHash('#expired')).toBeNull()
    expect(parseOrderHash('')).toBeNull()
  })

  it('分站编号有才带', () => {
    expect(withShop('/v1/shop', 'k3f9q2xa')).toBe('/v1/shop?s=k3f9q2xa')
    expect(withShop('/v1/shop', '')).toBe('/v1/shop')
    expect(withShop('/v1/shop/pay-methods', '', { amount: '3500' })).toBe('/v1/shop/pay-methods?amount=3500')
  })
})

describe('分站 · 本机记的订单', () => {
  it('按 id 记，新的在前，最多 10 张；只认形状对的', () => {
    const store = memory()
    for (let i = 0; i < 12; i++) saveOrder(order(`o${i}`, `2026-12-${String(10 + i).padStart(2, '0')}T00:00:00Z`), store)
    const list = readOrders(store)
    expect(list).toHaveLength(10)
    expect(list[0]!.id).toBe('o11')
    saveOrder({ ...order('o5', '2026-12-30T00:00:00Z'), status: 'paid' }, store)
    expect(readOrders(store)[0]).toMatchObject({ id: 'o5', status: 'paid' })
    expect(readOrders(store).filter((o) => o.id === 'o5')).toHaveLength(1)
    store.setItem(ORDERS_KEY, JSON.stringify([{ id: 'x', token: 'short', plan_name: 'a', amount: 1 }, 'junk']))
    expect(readOrders(store)).toEqual([])
    store.setItem(ORDERS_KEY, '{not json')
    expect(readOrders(store)).toEqual([])
  })

  it('改状态不挪位置，没记着的不加', () => {
    const store = memory()
    saveOrder(order('a', '2026-12-01T00:00:00Z'), store)
    saveOrder(order('b', '2026-12-02T00:00:00Z'), store)
    updateSavedStatus('a', 'fulfilled', store)
    expect(readOrders(store).map((o) => [o.id, o.status])).toEqual([
      ['b', 'pending'],
      ['a', 'fulfilled'],
    ])
    updateSavedStatus('zzz', 'fulfilled', store)
    expect(readOrders(store)).toHaveLength(2)
  })

  it('存的东西里没有订阅链接', () => {
    const store = memory()
    saveOrder(order('a', '2026-12-01T00:00:00Z'), store)
    expect(Object.keys(JSON.parse(store.data.get(ORDERS_KEY)!)[0]).sort()).toEqual(['amount', 'at', 'id', 'kind', 'order_no', 'plan_name', 's', 'status', 'token'])
  })
})

describe('分站 · 价格与套餐的写法', () => {
  const p = (interval: 'month' | 'year' | 'one_time', interval_count: number, amount = 1000, validity_days: number | null = null) => ({ price_id: `${interval}${interval_count}`, interval, interval_count, validity_days, amount })

  it('买多久', () => {
    expect([p('month', 1), p('month', 3), p('month', 6), p('month', 12), p('year', 1), p('one_time', 1, 0, 90), p('one_time', 1)].map(periodLabel)).toEqual(['1 个月', '3 个月', '半年', '1 年', '1 年', '90 天', '永久'])
    expect([p('month', 1), p('year', 1), p('month', 3), p('one_time', 1)].map(perPeriod)).toEqual(['/月', '/年', '/3 个月', ''])
  })

  it('多个月的档折成每月', () => {
    expect(monthly(p('month', 3, 9500))).toBe(3167)
    expect(monthly(p('year', 1, 34800))).toBe(2900)
    expect(monthly(p('month', 1, 3500))).toBeNull()
    expect(monthly(p('one_time', 1, 3500))).toBeNull()
  })

  it('套餐卡标 1 个月的价，没有就标最便宜的', () => {
    expect(headlinePrice({ prices: [p('year', 1, 30000), p('month', 1, 3500)] })?.amount).toBe(3500)
    expect(headlinePrice({ prices: [p('year', 1, 30000), p('month', 3, 9000)] })?.amount).toBe(9000)
    expect(headlinePrice({ prices: [] })).toBeNull()
  })

  it('流量与设备', () => {
    expect(planFacts({ kind: 'subscription', traffic_bytes: 200 * 1024 ** 3, device_limit: 3 })).toEqual(['每期 200 GB 流量', '3 台设备同时用'])
    expect(planFacts({ kind: 'one_time', traffic_bytes: null, device_limit: null })).toEqual(['流量不限', '设备数不限'])
  })

  it('到期写法', () => {
    expect(expiryText({ expires_at: null, activation_pending: true })).toBe('App 第一次连上后开始计时')
    expect(expiryText({ expires_at: null, activation_pending: false })).toBe('长期有效')
    expect(expiryText({ expires_at: '2027-01-28T12:00:00Z', activation_pending: false })).toMatch(/^2027年1月2[89]日 到期$/)
  })
})

describe('分站 · 付款方式', () => {
  const m = (provider: string, method: string, min_amount = 100, label = method): PayMethod => ({ provider, provider_name: provider, method, label, fee_fixed: 0, fee_percent: '0.00', min_amount })

  it('每种方式只列一条；缺省不选链上，付不了的不选', () => {
    const list = [m('epay', 'usdt.tron'), m('epay', 'alipay'), m('backup', 'alipay'), m('btcpay', '', 2000)]
    const rows = methodRows(list, 1500)
    expect(rows.map((r) => `${r.provider}:${r.method}`)).toEqual(['epay:usdt.tron', 'epay:alipay', 'btcpay:'])
    expect(defaultMethod(rows, 1500)?.method).toBe('alipay')
    expect(defaultMethod([m('btcpay', '', 2000)], 1500)).toBeNull()
    expect(defaultMethod([m('epay', 'usdt.tron')], 1500)?.method).toBe('usdt.tron')
  })
})

describe('分站 · 地址检查', () => {
  it('只认 https（TG 另认 tg://）', () => {
    expect(safeUrl('https://t.me/example')).toBe('https://t.me/example')
    expect(safeUrl('tg://resolve?domain=x', true)).toBe('tg://resolve?domain=x')
    expect(safeUrl('tg://resolve?domain=x')).toBeNull()
    expect(safeUrl('javascript:alert(1)', true)).toBeNull()
    expect(safeUrl('http://example.com')).toBeNull()
  })

  it('添加到 App：自有域名的绝对地址或同源 /import', () => {
    expect(addHrefOf('https://shop.example.test/import')).toBe('https://shop.example.test/import')
    expect(addHrefOf('/import?t=abc')).toBe('/import?t=abc')
    expect(addHrefOf('')).toBeNull()
    expect(addHrefOf('//evil.example/import')).toBeNull()
  })
})
