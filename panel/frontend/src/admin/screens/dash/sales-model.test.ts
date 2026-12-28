import { describe, expect, it } from 'vitest'
import type { Sales } from './queries'
import { salesView } from './sales-model'

const SALES: Sales = {
  days: 30,
  kinds: [
    { kind: 'new', amount: 30000, orders: 3 },
    { kind: 'renewal', amount: 60000, orders: 6 },
    { kind: 'upgrade', amount: 0, orders: 0 },
  ],
  // 零售 70000 里续费 20000，分销进货 20000 全是续费：合起来 67%，分开是 29% 与 100%
  channels: [
    { channel: 'retail', sales: 70000, renewal: 20000 },
    { channel: 'reseller', sales: 20000, renewal: 20000 },
  ],
  plans: [
    { plan_id: 'p1', name: '月付 100G', amount: 60000, orders: 5 },
    { plan_id: 'p2', name: '年付 1T', amount: 20000, orders: 2 },
    { plan_id: null, name: '其它套餐', amount: 10000, orders: 2 },
  ],
  expiring: [
    { within_days: 3, count: 4, estimate_amount: 0, no_history: 4 },
    { within_days: 7, count: 10, estimate_amount: 123400, no_history: 2 },
  ],
}

describe('salesView', () => {
  it('类型与套餐按金额占比，套餐条以最高的定满宽，金额 0 的类型不画', () => {
    const v = salesView(SALES)
    expect(v.empty).toBe(false)
    expect(v.total).toBe('¥900.00')
    expect(v.kinds.map((k) => [k.label, k.share])).toEqual([
      ['新购', '33%'],
      ['续费', '67%'],
    ])
    expect(v.renewalShare).toEqual({ retail: '29%', reseller: '100%' })
    expect(v.plans[0]).toMatchObject({ name: '月付 100G', share: '67%', barPct: 100 })
    expect(v.plans[2]).toMatchObject({ key: 'other', barPct: expect.closeTo(16.67, 1) })
  })

  it('到期前瞻：没付费记录的不估，写明有几份没算', () => {
    const v = salesView(SALES)
    expect(v.expiring[0]).toMatchObject({ label: '3 天内到期', count: '4', estimate: '—', note: '其中 4 份没有付费记录，没算进去' })
    expect(v.expiring[1]).toMatchObject({ estimate: '¥1,234.00' })
  })

  it('流量加油包单列一类，计入总额', () => {
    const v = salesView({ ...SALES, kinds: [...SALES.kinds, { kind: 'boost', amount: 10000, orders: 4 }] })
    expect(v.total).toBe('¥1,000.00')
    expect(v.kinds.find((k) => k.key === 'boost')).toMatchObject({ label: '流量加油包', share: '10%' })
  })

  it('没有销售：empty，没有续费占比', () => {
    const v = salesView({ days: 7, kinds: [], channels: [], plans: [], expiring: [] })
    expect(v.empty).toBe(true)
    expect(v.renewalShare).toBeNull()
  })

  it('只有零售销售：分销写「没有销售」', () => {
    const v = salesView({ ...SALES, channels: [{ channel: 'retail', sales: 90000, renewal: 60000 }, { channel: 'reseller', sales: 0, renewal: 0 }] })
    expect(v.renewalShare).toEqual({ retail: '67%', reseller: '没有销售' })
  })
})
