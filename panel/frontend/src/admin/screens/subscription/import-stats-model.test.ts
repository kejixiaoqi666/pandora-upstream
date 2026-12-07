import { describe, expect, it } from 'vitest'
import { actionRateText, dayTotals, IMPORT_APP_LABEL, shareRows, type ImportStats } from './import-stats-model'

const days: ImportStats['days'] = [
  { date: '2026-11-03', views: { ios: 6, windows: 3, other: 1 }, copies: 2, opens: { stash: 3, shadowrocket: 1 } },
  { date: '2026-11-02', views: { ios: 4 }, copies: 0, opens: { shadowrocket: 2, unknown: 1 } },
]

describe('导入页统计', () => {
  it('某天合计', () => {
    expect(dayTotals(days[0]!)).toEqual({ views: 10, copies: 2, opens: 4 })
  })

  it('来源按次数从多到少，占比按合计，认不出的 App 原样显示', () => {
    const rows = shareRows(days, (d) => d.opens, IMPORT_APP_LABEL)
    expect(rows.map((r) => [r.label, r.n, r.pct])).toEqual([
      ['Shadowrocket', 3, 43],
      ['Stash', 3, 43],
      ['unknown', 1, 14],
    ])
  })

  it('点击率 = (一键导入 + 复制) / 打开，没打开写「—」', () => {
    expect(actionRateText(days)).toBe('64%')
    expect(actionRateText([])).toBe('—')
    expect(actionRateText([{ date: 'x', views: {}, copies: 0, opens: {} }])).toBe('—')
  })
})
