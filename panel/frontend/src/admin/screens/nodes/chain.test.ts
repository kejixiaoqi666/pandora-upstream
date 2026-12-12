import { describe, expect, it } from 'vitest'
import { moveMember, moveTo, orderMembers, type ChainMember } from './chain'

const member = (id: string): ChainMember => ({ id, code: 1, landing_node_id: `n-${id}`, link_node_id: null, link_port: null, name: null, traffic_rate_factor: 1, enabled: true, sort_order: 0, route_group_id: null, route_rules_off: [], row_version: 1, external: null })

describe('moveTo', () => {
  const ids = ['a', 'b', 'c', 'd']
  it('moves an item down and up, shifting the rest', () => {
    expect(moveTo(ids, 0, 2)).toEqual(['b', 'c', 'a', 'd'])
    expect(moveTo(ids, 3, 1)).toEqual(['a', 'd', 'b', 'c'])
  })
  it('returns a copy unchanged for the same or out-of-range positions', () => {
    expect(moveTo(ids, 1, 1)).toEqual(ids)
    expect(moveTo(ids, -1, 2)).toEqual(ids)
    expect(moveTo(ids, 1, 9)).toEqual(ids)
    expect(moveTo(ids, 1, 1)).not.toBe(ids)
  })
})

describe('orderMembers', () => {
  const ms = [member('a'), member('b'), member('c')]
  it('keeps the original order without a pending order', () => {
    expect(orderMembers(ms, null).map((m) => m.id)).toEqual(['a', 'b', 'c'])
  })
  it('follows the pending order and puts unknown members last', () => {
    expect(orderMembers(ms, ['c', 'a']).map((m) => m.id)).toEqual(['c', 'a', 'b'])
  })
})

describe('moveMember', () => {
  it('swaps with the neighbour and ignores out-of-range moves', () => {
    expect(moveMember(['a', 'b', 'c'], 1, -1)).toEqual(['b', 'a', 'c'])
    expect(moveMember(['a', 'b', 'c'], 0, -1)).toEqual(['a', 'b', 'c'])
  })
})
