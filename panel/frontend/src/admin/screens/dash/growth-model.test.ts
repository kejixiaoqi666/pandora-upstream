import { describe, expect, it } from 'vitest'
import { renewalsView, sourcesView } from './growth-model'

describe('sourcesView', () => {
  it('空来源按维度起名，付过钱带占注册的比例，合计排最后', () => {
    const v = sourcesView({
      days: 30,
      by: 'referrer',
      rows: [
        { key: 't.me', other: false, signups: 8, paid: 3, revenue_30d: 12_345, visits: 0 },
        { key: '', other: false, signups: 4, paid: 0, revenue_30d: 0, visits: 0 },
        { key: '', other: true, signups: 2, paid: 1, revenue_30d: 500, visits: 0 },
      ],
      total: { key: '', other: false, signups: 14, paid: 4, revenue_30d: 12_845, visits: 0 },
      maturing: 5,
    })
    expect(v.rows.map((r) => [r.label, r.muted, r.paid, r.revenue])).toEqual([
      ['t.me', false, '3 · 38%', '¥123.45'],
      ['直接访问', true, '0 · 0%', '¥0.00'],
      ['其它', true, '1 · 50%', '¥5.00'],
    ])
    expect(new Set([...v.rows.map((r) => r.key), v.total.key]).size).toBe(4)
    expect(v.total).toMatchObject({ label: '合计', signups: '14', paid: '4 · 29%' })
    expect(v.showVisits).toBe(false)
    expect(v.note).toBe('其中 5 人注册还不满 30 天，付的钱还在累计')
  })

  it('按邀请码看才有打开次数一列；没有注册的码付费不写比例', () => {
    const v = sourcesView({
      days: 7,
      by: 'invite',
      rows: [{ key: 'QW8Z', other: false, signups: 0, paid: 0, revenue_30d: 0, visits: 9 }],
      total: { key: '', other: false, signups: 0, paid: 0, revenue_30d: 0, visits: 9 },
      maturing: 0,
    })
    expect(v.showVisits).toBe(true)
    expect(v.rows[0]).toMatchObject({ label: 'QW8Z', paid: '0', visits: '9', mono: true })
    expect(v.note).toBe('')
  })
})

describe('renewalsView', () => {
  it('新的一周在上面，没有到期的周不列，跨月的周标对日子', () => {
    const v = renewalsView({
      batches: [
        { week_start: '2026-11-30', periods: 41, renewed: 16, observing: false },
        { week_start: '2026-12-07', periods: 0, renewed: 0, observing: false },
        { week_start: '2026-12-28', periods: 7, renewed: 1, observing: true },
      ],
    })
    expect(v.rows.map((r) => [r.label, r.periods, r.renewed, r.rate, r.observing])).toEqual([
      ['12-28 – 01-03', '7', '1', '14%', true],
      ['11-30 – 12-06', '41', '16', '39%', false],
    ])
    expect(renewalsView({ batches: [] }).empty).toBe(true)
  })
})
