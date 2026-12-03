import { describe, expect, it } from 'vitest'
import { legacyPeriodLabel } from '../../../core/legacy-orders'
import { legacyAmountNotes, legacyPlanLine } from './legacy'

describe('迁入的旧站订单', () => {
  it('周期中文名，不认识的原样显示', () => {
    expect(legacyPeriodLabel('half_yearly')).toBe('半年付')
    expect(legacyPeriodLabel('weird')).toBe('weird')
  })

  it('套餐 · 周期；流量重置单只写套餐，没有套餐名写破折号', () => {
    expect(legacyPlanLine({ plan_name: '年卡', period: 'yearly' })).toBe('年卡 · 年付')
    expect(legacyPlanLine({ plan_name: '年卡', period: 'reset_traffic' })).toBe('年卡')
    expect(legacyPlanLine({ plan_name: null, period: 'monthly' })).toBe('— · 月付')
  })

  it('金额明细只列有的项', () => {
    expect(legacyAmountNotes({ discount_amount: 0, handling_amount: 0, balance_amount: 0 })).toEqual([])
    expect(legacyAmountNotes({ discount_amount: 500, handling_amount: 0, balance_amount: 1200 })).toEqual(['优惠 ¥5.00', '余额抵扣 ¥12.00'])
    expect(legacyAmountNotes({ discount_amount: 0, handling_amount: 30, balance_amount: 0 })).toEqual(['手续费 ¥0.30'])
  })
})
