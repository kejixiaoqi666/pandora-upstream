import { describe, expect, it } from 'vitest'
import { convertedRate, filterOverseas, type OverseasItem } from './overseas'

const item = (converted: boolean): OverseasItem => ({
  user_id: converted ? 'a' : 'b',
  email: 'u@example.test',
  status: 'active',
  registered_at: '2026-11-01T00:00:00Z',
  ip: '203.0.113.215',
  geo: '美国',
  network_kind: '',
  same_ip: 1,
  traffic_used: converted ? 2 ** 31 : null,
  converted,
})

describe('境外注册观察', () => {
  it('转正率', () => {
    expect(convertedRate({ overseas: 0, converted: 0 })).toBe('—')
    expect(convertedRate({ overseas: 3, converted: 1 })).toBe('33%')
  })

  it('按是否转正筛选', () => {
    const rows = [item(true), item(false)]
    expect(filterOverseas(rows, 'all')).toHaveLength(2)
    expect(filterOverseas(rows, 'converted').map((r) => r.user_id)).toEqual(['a'])
    expect(filterOverseas(rows, 'idle').map((r) => r.user_id)).toEqual(['b'])
  })
})
