import { describe, expect, it } from 'vitest'
import { bandwidthAxis, bandwidthBuckets, bandwidthPeak, bandwidthPeakLabel, bucketRangeLabel } from './bandwidth'

describe('bandwidth', () => {
  it('averages (rx+tx)*8/1e6 per hour over the last 24 hours returning start timestamps', () => {
    const now = new Date(2026, 8, 24, 10, 30)
    const at = (h: number, m: number) => new Date(2026, 8, 24, h, m).toISOString()
    const p = (iso: string, rx: number, tx: number) => ({ at: iso, cpu_percent: 0, mem_percent: 0, load1: 0, rx_speed: rx, tx_speed: tx, tcp_conns: 0 })
    const b = bandwidthBuckets([p(at(10, 5), 1e6, 0), p(at(10, 20), 3e6, 0), p(at(9, 0), 125000, 0), p(at(8, 0), 0, 0)], now)
    expect(b).toHaveLength(24)
    expect(b[23]).toEqual({ start: new Date(2026, 8, 24, 10, 0).getTime(), mbps: 16 })
    expect(b[22]).toEqual({ start: new Date(2026, 8, 24, 9, 0).getTime(), mbps: 1 })
    expect(b[0]!.mbps).toBeNull()
    expect(b[0]!.start).toBe(new Date(2026, 8, 23, 11, 0).getTime())
  })

  it('bandwidthPeak picks max mbps and earliest start timestamp on tie', () => {
    expect(bandwidthPeak([{ start: 1000, mbps: null }, { start: 2000, mbps: null }])).toBeNull()
    expect(bandwidthPeak([{ start: 3000, mbps: 0 }])).toBeNull()
    expect(bandwidthPeak([{ start: 5000, mbps: 2 }, { start: 8000, mbps: 10 }, { start: 3000, mbps: 10 }])).toEqual({ mbps: 10, start: 3000 })
  })

  it('bucketRangeLabel formats today, yesterday, and 24:00 ending correctly', () => {
    const now = new Date(2026, 9, 21, 15, 30)
    // 今天 14:00–15:00
    const todayStart = new Date(2026, 9, 21, 14, 0).getTime()
    expect(bucketRangeLabel(todayStart, now)).toBe('今天 14:00–15:00')
    // 昨天 10:00–11:00
    const yesterdayStart = new Date(2026, 9, 20, 10, 0).getTime()
    expect(bucketRangeLabel(yesterdayStart, now)).toBe('昨天 10:00–11:00')
    // 24:00 结束整点（昨天 23:00–24:00）
    const yesterday23 = new Date(2026, 9, 20, 23, 0).getTime()
    expect(bucketRangeLabel(yesterday23, now)).toBe('昨天 23:00–24:00')
    // 更早日期 M月D日
    const olderStart = new Date(2026, 9, 15, 8, 0).getTime()
    expect(bucketRangeLabel(olderStart, now)).toBe('10月15日 08:00–09:00')
  })

  it('bandwidthPeakLabel formats peak string with day and hour or returns null', () => {
    const now = new Date(2026, 9, 21, 15, 30)
    const peak = { mbps: 393.1, start: new Date(2026, 9, 20, 23, 0).getTime() }
    expect(bandwidthPeakLabel(peak, now)).toBe('峰值 393.1 Mbps · 昨天 23:00')
    expect(bandwidthPeakLabel(null, now)).toBeNull()
  })

  it('bandwidthAxis returns 5 ticks at indices 0, 6, 12, 18, 23 with HH:00 labels', () => {
    const now = new Date(2026, 9, 21, 14, 30)
    const buckets = bandwidthBuckets([], now)
    const axis = bandwidthAxis(buckets)
    expect(axis).toHaveLength(5)
    expect(axis.map((a) => a.index)).toEqual([0, 6, 12, 18, 23])
    expect(axis[4]!.label).toBe('14:00')
    expect(axis[3]!.label).toBe('09:00')
    expect(axis[2]!.label).toBe('03:00')
    expect(axis[1]!.label).toBe('21:00')
    expect(axis[0]!.label).toBe('15:00')
  })
})
