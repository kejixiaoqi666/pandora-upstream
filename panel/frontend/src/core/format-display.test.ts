import { describe, expect, it } from 'vitest'
import { EMPTY_VALUE, formatChange, formatClock, formatDate, formatExpiry, formatFullTime, formatMbps, formatPercent, formatPercentFine, formatRegion, formatRelativeTime, moneyInput, regionLabel, trimDecimals, truncateMiddle } from './format'

// 时间用本地构造，结果与运行机器的时区无关
const now = new Date(2026, 10, 30, 14, 5, 0)
const at = (d: number, h: number, m: number) => new Date(2026, 10, d, h, m, 0)

describe('formatPercent', () => {
  it.each([
    [0.4249, '42%'],
    [0.425, '43%'],
    [0.004, '<1%'],
    [0.0001, '<1%'],
    [0, '0%'],
    [1, '100%'],
    [1.5, '150%'],
    [null, EMPTY_VALUE],
    [Number.NaN, EMPTY_VALUE],
  ])('%s → %s', (input, out) => expect(formatPercent(input)).toBe(out))

  it('never prints 0.0% or a rounded-away tiny share', () => {
    expect(formatPercent(0.000001)).not.toBe('0%')
  })
})

describe('regionLabel / formatRegion', () => {
  it('gives code, short Chinese name and English name', () => {
    expect(regionLabel('my')).toEqual({ code: 'MY', name: '马来西亚', english: 'Malaysia' })
    expect(formatRegion('MY')).toBe('MY 马来西亚')
  })
  it('uses short names for Hong Kong, Macau and Taiwan', () => {
    expect(formatRegion('HK')).toBe('HK 香港')
    expect(formatRegion('MO')).toBe('MO 澳门')
    expect(formatRegion('TW')).toBe('TW 台湾')
  })
  it.each(['', null, undefined, 'XX', 'ZZ', 'Malaysia Kuala Lumpur', 'M', '12'])('%s is not a region', (input) => {
    expect(regionLabel(input)).toBeNull()
    expect(formatRegion(input)).toBe(EMPTY_VALUE)
  })
})

describe('formatRelativeTime', () => {
  it.each([
    [new Date(2026, 10, 30, 14, 4, 31), '刚刚'],
    [at(30, 14, 4), '1 分钟前'],
    [at(30, 14, 2), '3 分钟前'],
    [at(30, 9, 0), '5 小时前'],
    [at(30, 0, 1), '14 小时前'],
    [at(29, 23, 59), '昨天 23:59'],
    [at(29, 14, 5), '昨天 14:05'],
    [at(27, 8, 0), '3 天前'],
    [at(24, 8, 0), '6 天前'],
    [at(23, 14, 6), '2026-11-23 14:06'],
    [at(30, 14, 20), '15 分钟后'],
    [new Date(2026, 11, 1, 9, 30), '明天 09:30'],
    [new Date(2026, 11, 3, 9, 30), '3 天后'],
  ])('%s → %s', (input, out) => expect(formatRelativeTime(input, now)).toBe(out))

  it('returns the empty mark for missing or unparsable input', () => {
    expect(formatRelativeTime(null, now)).toBe(EMPTY_VALUE)
    expect(formatRelativeTime('not a date', now)).toBe(EMPTY_VALUE)
  })
})

describe('formatExpiry', () => {
  it.each([
    [new Date(2027, 0, 7, 0, 0), '38 天后到期'],
    [new Date(2026, 11, 1, 0, 30), '明天到期'],
    [at(30, 23, 59), '今天到期'],
    [at(30, 14, 4), '已到期'],
    [at(27, 23, 0), '已过期 3 天'],
  ])('%s → %s', (input, out) => expect(formatExpiry(input, now)).toBe(out))
})

describe('formatFullTime', () => {
  it('prints seconds and the UTC offset of the local zone', () => {
    const d = new Date(2026, 10, 30, 14, 5, 9)
    const off = -d.getTimezoneOffset()
    const sign = off >= 0 ? '+' : '-'
    const hh = String(Math.floor(Math.abs(off) / 60)).padStart(2, '0')
    const mm = String(Math.abs(off) % 60).padStart(2, '0')
    expect(formatFullTime(d)).toBe(`2026-11-30 14:05:09 UTC${sign}${hh}:${mm}`)
  })
})

describe('truncateMiddle', () => {
  it('keeps head and tail', () => {
    expect(truncateMiddle('0123456789abcdefghij', 4, 3)).toBe('0123…hij')
  })
  it('leaves short text alone, including the exact boundary', () => {
    expect(truncateMiddle('01234567', 4, 3)).toBe('01234567')
    expect(truncateMiddle('012345678', 4, 3)).toBe('0123…678')
  })
})

describe('formatPercentFine', () => {
  it.each([
    [0, '0%'],
    [0.0004, '<0.1%'],
    [0.003, '0.3%'],
    [0.9944, '99.4%'],
    [0.9999, '99.9%'],
    [1, '100%'],
    [null, EMPTY_VALUE],
  ])('%s → %s', (input, out) => expect(formatPercentFine(input)).toBe(out))
})

describe('formatChange', () => {
  it.each([
    [0.124, '+12.4%'],
    [-0.031, '−3.1%'],
    [0.0001, '0.0%'],
  ])('%s → %s', (input, out) => expect(formatChange(input)).toBe(out))
})

describe('纯数字与速率', () => {
  it('moneyInput 不带符号和千分位', () => expect(moneyInput(123_450)).toBe('1234.50'))
  it('trimDecimals 去掉末尾的 0', () => {
    expect(trimDecimals(2.5, 2)).toBe('2.5')
    expect(trimDecimals(10, 2)).toBe('10')
  })
  it('formatMbps 按 1000 换算', () => {
    expect(formatMbps(50_000)).toBe('50 Mbps')
    expect(formatMbps(1_500)).toBe('1.5 Mbps')
  })
})

describe('formatDate / formatClock', () => {
  // UTC 16:30 在上海已是第二天 00:30：时区没用上时日期和时刻都会错
  const at = '2026-11-30T16:30:00Z'
  it('按给的时区算日期和时刻', () => {
    expect(formatDate(at, 'Asia/Shanghai')).toBe('2026-12-01')
    expect(formatClock(at, 'Asia/Shanghai')).toBe('00:30')
    expect(formatDate(at, 'America/New_York')).toBe('2026-11-30')
    expect(formatClock(at, 'America/New_York')).toBe('11:30')
  })
  it('时区名无效时用本地时区，空值回「—」', () => {
    const local = new Date(2026, 10, 30, 9, 5)
    expect(formatDate(local, 'Not/AZone')).toBe('2026-11-30')
    expect(formatClock(local, 'Not/AZone')).toBe('09:05')
    expect(formatDate(null)).toBe(EMPTY_VALUE)
    expect(formatClock('坏的')).toBe(EMPTY_VALUE)
  })
})
