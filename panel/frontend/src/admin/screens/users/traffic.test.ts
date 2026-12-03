import { describe, expect, it } from 'vitest'
import type { SubscriptionTraffic } from './schemas'
import { hourLabel, trafficRows, trafficTotals } from './traffic'

const data: SubscriptionTraffic = {
  daily: [
    { day: '2026-11-08', upload: 1, download: 9, billed: 10 },
    { day: '2026-11-09', upload: 0, download: 0, billed: 0 },
    { day: '2026-11-10', upload: 5, download: 15, billed: 40 },
  ],
  hourly: [
    { at: '2026-11-10T05:00:00Z', upload: 0, download: 0, billed: 0 },
    { at: '2026-11-10T06:00:00Z', upload: 2, download: 8, billed: 20 },
  ],
}

describe('trafficRows', () => {
  it('lists newest first, skips empty buckets, and sizes bars against the largest billed bucket', () => {
    const rows = trafficRows(data, 'day')
    expect(rows.map((r) => r.label)).toEqual(['2026-11-10', '2026-11-08'])
    expect(rows.map((r) => r.percent)).toEqual([100, 25])
  })

  it('handles the hourly view', () => {
    const rows = trafficRows(data, 'hour')
    expect(rows).toHaveLength(1)
    expect(rows[0]).toMatchObject({ key: '2026-11-10T06:00:00Z', upload: 2, download: 8, billed: 20, percent: 100 })
  })

  it('returns no rows when nothing was used', () => {
    const empty: SubscriptionTraffic = { daily: [{ day: '2026-11-10', upload: 0, download: 0, billed: 0 }], hourly: [] }
    expect(trafficRows(empty, 'day')).toEqual([])
    expect(trafficRows(empty, 'hour')).toEqual([])
  })
})

describe('trafficTotals', () => {
  it('sums upload, download and billed', () => {
    expect(trafficTotals(trafficRows(data, 'day'))).toEqual({ upload: 6, download: 24, billed: 50 })
  })
})

describe('hourLabel', () => {
  it('formats the local hour as MM-DD HH:00', () => {
    const iso = '2026-11-10T06:00:00Z'
    const d = new Date(iso)
    const mm = String(d.getMonth() + 1).padStart(2, '0')
    const dd = String(d.getDate()).padStart(2, '0')
    const hh = String(d.getHours()).padStart(2, '0')
    expect(hourLabel(iso)).toBe(`${mm}-${dd} ${hh}:00`)
  })
})
