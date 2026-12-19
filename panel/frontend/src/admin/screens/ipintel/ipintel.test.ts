import { describe, expect, it } from 'vitest'
import { formatCount } from '../../../core/format'
import { deltaText, donutArcs, formatSpan, share, sparkHeights, statusParam, topBarWidths, topDetailText, topOpensArchive, topValue, traceQuery, trendBars, untilText } from './logic'
import { sourcesResponse, summaryResponse, topResponse } from './schemas'

const zero = { scan: 0, probe: 0, auth: 0, datacenter: 0, persistent: 0, manual: 0, other: 0 }

describe('ipintel logic', () => {
  it('formats spans', () => {
    expect(formatSpan(0)).toBe('—')
    expect(formatSpan(30)).toBe('不到 1 分钟')
    expect(formatSpan(45 * 60)).toBe('45 分钟')
    expect(formatSpan(3 * 3600 + 20 * 60)).toBe('3 小时 20 分')
    expect(formatSpan(10 * 3600)).toBe('10 小时')
    expect(formatSpan(2 * 86400 + 4 * 3600)).toBe('2 天 4 小时')
    expect(formatSpan(3 * 86400)).toBe('3 天')
  })

  it('shows deltas and shares without dividing by zero', () => {
    expect(deltaText(5, 5)).toBe('持平')
    expect(deltaText(7, 4)).toBe('+3')
    expect(deltaText(1, 3)).toBe('-2')
    expect(share(1, 3)).toBe(33)
    expect(share(1, 0)).toBe(0)
  })

  it('stacks trend bars bottom-up and scales to the busiest day', () => {
    const { bars, max } = trendBars([
      { day: '2026-11-19', total: 0, by_cat: zero },
      { day: '2026-11-20', total: 4, by_cat: { ...zero, scan: 1, auth: 3 } },
    ])
    expect(max).toBe(4)
    expect(bars[0]!.segs).toEqual([])
    expect(bars[1]!.segs.map((s) => [s.cat, s.from, s.h])).toEqual([
      ['scan', 0, 0.25],
      ['auth', 0.25, 0.75],
    ])
    expect(trendBars([{ day: '2026-11-20', total: 0, by_cat: zero }]).max).toBe(1)
  })

  it('lays donut arcs end to end and skips empty slices', () => {
    const arcs = donutArcs([
      { key: 'datacenter', n: 3 },
      { key: 'tor', n: 0 },
      { key: 'isp', n: 1 },
    ])
    expect(arcs.map((a) => a.key)).toEqual(['datacenter', 'isp'])
    expect(arcs[0]).toMatchObject({ dash: [75, 25], offset: 0 })
    expect(arcs[1]).toMatchObject({ dash: [25, 75], offset: -75 })
    expect(donutArcs([{ key: 'x', n: 0 }])).toEqual([])
  })

  it('normalises sparkline heights', () => {
    expect(sparkHeights([0, 5, 10])).toEqual([0, 0.5, 1])
    expect(sparkHeights([0, 0])).toEqual([0, 0])
  })

  it('scales rank bars to the top value and keeps small ones visible', () => {
    expect(topBarWidths([200, 100, 1, 0])).toEqual([100, 50, 2, 0])
    expect(topBarWidths([0, 0])).toEqual([0, 0])
    expect(topBarWidths([])).toEqual([])
  })

  it('writes the rank detail line and decides where a row opens', () => {
    const e = { bans: 3, events: 1200, throttled: 800, servers: 2 }
    expect(topValue(e, 'bans')).toBe(3)
    expect(topValue(e, 'events')).toBe(1200)
    expect(topDetailText(e, 'bans')).toContain('命中')
    expect(topDetailText(e, 'bans')).toContain('2 台服务器')
    expect(topDetailText(e, 'events')).toBe(`被封 3 次 · 被限速 ${formatCount(800)} · 2 台服务器`)
    expect(topDetailText({ bans: 0, events: 5, throttled: 0, servers: 0 }, 'events')).toBe('被封 0 次')
    expect(topOpensArchive({ bans: 1, prefix: '203.0.113.9/32' })).toBe(true)
    expect(topOpensArchive({ bans: 1, prefix: '2001:db8:1::/64' })).toBe(true)
    expect(topOpensArchive({ bans: 1, prefix: '2001:db8:1::5/128' })).toBe(false)
    expect(topOpensArchive({ bans: 0, prefix: '203.0.113.9/32' })).toBe(false)
  })

  it('maps filters and links', () => {
    expect(statusParam('all')).toBeUndefined()
    expect(statusParam('repeat')).toBe('repeat')
    expect(traceQuery('203.0.113.9/32')).toEqual({ ip: '203.0.113.9' })
    expect(traceQuery('2001:db8:1::/64')).toEqual({ ip: '2001:db8:1::' })
    expect(traceQuery('203.0.113.0/24')).toEqual({ ip: '203.0.113.0/24' })
    expect(untilText({ status: 'live', live_until: '2026-11-21T00:00:00Z' }, () => 'X')).toBe('至 X')
    expect(untilText({ status: 'expired', live_until: null }, () => 'X')).toBe('')
    expect(untilText({ status: 'live', live_until: '9999-12-31T00:00:00Z' }, () => 'X')).toBe('永久')
  })
})

describe('ipintel schemas', () => {
  it('accepts the shapes the Go handler writes', () => {
    const day = { day: '2026-11-20', total: 0, by_cat: zero }
    expect(() =>
      summaryResponse.parse({
        generated_at: '2026-11-20T08:00:00Z',
        days: 7,
        cards: { active: 0, new_today: 0, new_yesterday: 0, repeat: 0, dropped: 0, would_drop: 0, longest_seconds: 0, pending: 0 },
        trend: [day],
        categories: [],
        durations: [],
        kinds: [],
        policy: { mode: 'monitor', prefixes: 0 },
        truncated: false,
      }),
    ).not.toThrow()
    const entry = {
      prefix: '203.0.113.9/32',
      net: { kind: 'datacenter', confidence: 'high', domestic: false, asn: 64500, as_name: 'X', country: 'ZZ', evidence: [] },
      owner: '',
      owner_from: '',
      bans: 1,
      events: 2,
      throttled: 1,
      servers: 1,
      last_seen: null,
      live: false,
    }
    expect(() => topResponse.parse({ generated_at: '2026-11-20T08:00:00Z', days: 7, by_bans: [entry], by_events: [] })).not.toThrow()
    expect(() => sourcesResponse.parse({ total: 0, counts: { all: 0, live: 0, repeat: 0, pending: 0, ended: 0 }, truncated: false, sources: [] })).not.toThrow()
  })
})
