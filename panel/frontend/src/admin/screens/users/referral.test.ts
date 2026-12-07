import { describe, expect, it } from 'vitest'
import type { UserCommission } from './queries'
import { commissionStats, entryStateLabel, levelLabel, termsLabel, withdrawalLabel } from './referral'

const NOW = new Date('2026-11-07T12:00:00Z')

describe('entryStateLabel', () => {
  const e = (over: Partial<Parameters<typeof entryStateLabel>[0]>) => ({ status: 'pending', under_review: false, frozen_until: '2026-11-10T00:00:00Z', ...over })

  it('冻结中写到哪天，冻结期已过但还没解冻写即将解冻', () => {
    expect(entryStateLabel(e({}), NOW)).toMatch(/^冻结至 2026-11-1\d$/)
    expect(entryStateLabel(e({ frozen_until: '2026-11-06T00:00:00Z' }), NOW)).toBe('即将解冻')
  })

  it('待复核压过冻结期，已解冻与已作废各一句，不认识的状态原样给', () => {
    expect(entryStateLabel(e({ under_review: true }), NOW)).toBe('待复核')
    expect(entryStateLabel(e({ status: 'available' }), NOW)).toBe('已解冻')
    expect(entryStateLabel(e({ status: 'voided' }), NOW)).toBe('已作废')
    expect(entryStateLabel(e({ status: 'weird' }), NOW)).toBe('weird')
  })
})

describe('levelLabel / termsLabel / withdrawalLabel', () => {
  it('第 1 级整份时只写直接邀请，分成时带份额，第 2、3 级写级别与份额', () => {
    expect(levelLabel(1, 100)).toBe('直接邀请')
    expect(levelLabel(1, 70)).toBe('直接邀请 · 70%')
    expect(levelLabel(2, 20)).toBe('第 2 级 · 20%')
  })

  it('比例为 0 是不计佣，否则写比例与范围', () => {
    expect(termsLabel({ rate_percent: 0, scope: 'every_order' })).toBe('不计佣（比例 0%）')
    expect(termsLabel({ rate_percent: 10, scope: 'every_order' })).toBe('10% · 每笔订单')
    expect(termsLabel({ rate_percent: 15, scope: 'first_order' })).toBe('15% · 只算首单')
  })

  it('提现状态叫法与营销页同一份', () => {
    expect(withdrawalLabel('requested')).toBe('待审核')
    expect(withdrawalLabel('paid')).toBe('已打款')
  })
})

describe('commissionStats', () => {
  it('七格，金额按分换成元', () => {
    const s: UserCommission['summary'] = {
      pending: 150, available: 2000, withdrawing: 0, settled: 1000, invitees: 5, orders: 9, paid_invitees: 3, total_earned: 3150,
      rate_percent: 10, min_withdraw: 10000, scope: 'every_order', direct_rate_bp: 1000, withdraw_enabled: true, withdraw_methods: ['alipay'],
    }
    expect(commissionStats(s)).toEqual([
      { label: '邀请人数', value: '5' },
      { label: '付费好友', value: '3' },
      { label: '累计佣金', value: '¥31.50' },
      { label: '冻结中', value: '¥1.50' },
      { label: '可提现', value: '¥20.00' },
      { label: '提现中', value: '¥0.00' },
      { label: '已提现', value: '¥10.00' },
    ])
  })
})
