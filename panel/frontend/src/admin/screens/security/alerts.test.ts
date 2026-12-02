import { describe, expect, it } from 'vitest'
import { groupAlerts, type AdminAlert } from './alerts'

const base: AdminAlert = {
  id: 'a1',
  source: 'node_defense',
  severity: 'warn',
  title: '断路器触发，规则包被节点拒收',
  server: '节点甲',
  detail: '',
  advice: '',
  trace: '',
  hits: 1,
  first_at: '2026-11-21T16:15:00Z',
  last_at: '2026-11-21T16:15:00Z',
  acked_at: null,
}

describe('groupAlerts', () => {
  it('folds same source, title and server into one group, newest first', () => {
    const list = [
      { ...base, id: 'a3', last_at: '2026-11-21T16:15:00Z' },
      { ...base, id: 'a2', last_at: '2026-11-21T16:14:00Z', first_at: '2026-11-21T16:14:00Z' },
      { ...base, id: 'b1', server: '节点乙', last_at: '2026-11-21T16:13:00Z' },
      { ...base, id: 'a1', last_at: '2026-11-21T16:13:00Z', first_at: '2026-11-21T16:13:00Z', acked_at: '2026-11-21T17:00:00Z' },
    ]
    const groups = groupAlerts(list)
    expect(groups.map((g) => g.latest.id)).toEqual(['a3', 'b1'])
    expect(groups[0]?.items).toHaveLength(3)
    expect(groups[0]?.openIds).toEqual(['a3', 'a2'])
    expect(groups[0]?.firstAt).toBe('2026-11-21T16:13:00Z')
  })

  it('keeps a fully acked group with no open ids', () => {
    const groups = groupAlerts([{ ...base, acked_at: '2026-11-21T17:00:00Z' }])
    expect(groups[0]?.openIds).toEqual([])
  })
})
