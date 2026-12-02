import { describe, expect, it } from 'vitest'
import type { ScopeStats } from '../guard/schemas'
import { barPct, homeReasons, homeTotals } from './home'

const zero = { pass: 0, would_block: 0, blocked: 0, observe: 0, would_honeypot: 0, honeypot: 0, challenged: 0 }
const stats = (totals: Partial<typeof zero>, reasons: Record<string, number>): ScopeStats => ({ totals: { ...zero, ...totals }, trend: [], reasons })

describe('security home overview', () => {
  const scope = {
    subscription: stats({ blocked: 7, honeypot: 2, challenged: 0, would_block: 1, pass: 99 }, { ip_deny: 6, score_honeypot: 2, datacenter_ip: 1 }),
    site: stats({ blocked: 1, challenged: 3, would_honeypot: 4 }, { rate_ip: 4, ip_deny: 1, score_observe: 0 }),
  }

  it('adds both scopes: real blocks, challenges and would-be actions apart', () => {
    expect(homeTotals(scope)).toEqual({ blocked: 10, challenged: 3, would: 5 })
  })

  it('merges reasons across scopes, drops zeros, sorts by count then code and caps the list', () => {
    const rows = homeReasons(scope, 3)
    expect(rows.map((r) => [r.reason, r.n])).toEqual([
      ['ip_deny', 7],
      ['rate_ip', 4],
      ['score_honeypot', 2],
    ])
    expect(rows[0]).toMatchObject({ label: 'IP 在拦截名单里', pct: 100 })
    expect(homeReasons({ subscription: stats({}, {}), site: stats({}, {}) })).toEqual([])
  })

  it('keeps small bars visible and empty ones empty', () => {
    expect(barPct(1, 1000)).toBe(4)
    expect(barPct(500, 1000)).toBe(50)
    expect(barPct(0, 1000)).toBe(0)
    expect(barPct(3, 0)).toBe(0)
  })
})
