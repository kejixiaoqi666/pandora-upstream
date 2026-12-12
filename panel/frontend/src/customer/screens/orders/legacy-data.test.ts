import { describe, expect, it } from 'vitest'
import { legacyLines, legacyTitle, type LegacyOrder } from './legacy-data'

const base: LegacyOrder = {
  id: 'x', trade_no: '2025090712300011223', kind: 'new', status: 'completed', plan_name: '年卡', period: 'yearly',
  total_amount: 9900, discount_amount: 0, handling_amount: 0, balance_amount: 0, payment_name: '支付宝', commission_amount: 0,
  created_at: '2025-09-07T04:30:00Z', paid_at: '2025-09-07T04:31:00Z',
}

describe('迁移前的订单', () => {
  it('标题与新订单同口径：续费带周期、流量重置不写周期、没有套餐名写「旧站套餐」', () => {
    expect(legacyTitle(base)).toBe('年卡 · 年付')
    expect(legacyTitle({ ...base, kind: 'renewal', period: 'half_yearly' })).toBe('年卡 · 半年付续费')
    expect(legacyTitle({ ...base, kind: 'reset_traffic', period: 'reset_traffic' })).toBe('年卡 · 流量重置')
    expect(legacyTitle({ ...base, kind: 'upgrade', plan_name: null })).toBe('旧站套餐 · 变更套餐')
    expect(legacyTitle({ ...base, period: 'weird' })).toBe('年卡 · weird')
  })

  it('金额行只列有的项，合计在最后；取消的单写「订单金额」', () => {
    expect(legacyLines({ ...base, discount_amount: 1000, balance_amount: 1200 }).map((l) => [l.k, l.minus ?? false, l.total ?? false])).toEqual([
      ['优惠', true, false],
      ['余额支付', false, false],
      ['合计', false, true],
    ])
    expect(legacyLines({ ...base, status: 'cancelled' }).map((l) => l.k)).toEqual(['订单金额'])
  })
})
