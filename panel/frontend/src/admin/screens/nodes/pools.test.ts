import { describe, expect, it } from 'vitest'
import {
  createPoolBody,
  emptyPoolForm,
  patchPoolBody,
  planNamesLabel,
  poolDeleteBlock,
  poolFormFrom,
  poolGroupsChanged,
  poolGroupsLabel,
  poolFlags,
} from './pools'
import { poolsResponse, type Pool } from './schemas'

describe('pools', () => {
  const pool = { id: 'p', code: 'asia', name: '亚太', region: 'HK', status: 'active' as const, nodes: 0, active_nodes: 0, plans: 0, members: [], plan_names: [] as string[], allowed_user_groups: [] as Array<{ id: string; name: string }> }

  it('blocks deletion while nodes or plans hang on it', () => {
    expect(poolDeleteBlock(pool)).toBeNull()
    expect(poolDeleteBlock({ ...pool, nodes: 2 })).toBe('还有 2 个节点')
    expect(poolDeleteBlock({ ...pool, plans: 1 })).toBe('绑着 1 个套餐')
    expect(poolDeleteBlock({ ...pool, nodes: 2, plans: 1 })).toBe('还有 2 个节点')
  })

  it('labels bound plans and the R104 user-group restriction', () => {
    expect(planNamesLabel(pool)).toBe('—')
    expect(planNamesLabel({ plan_names: ['专业版', '团队版'] })).toBe('专业版、团队版')
    expect(poolGroupsLabel(pool)).toBeNull()
    expect(poolGroupsLabel({ allowed_user_groups: [{ id: 'g1', name: '内测' }, { id: 'g2', name: 'VIP' }] })).toBe('仅限 内测、VIP')
  })

  it('名称旁只标例外：绑了套餐没在役节点、非启用（没绑套餐由「—」说）', () => {
    const labels = (o: Partial<Pool>) => poolFlags({ ...pool, ...o }).map((f) => f.label)
    expect(labels({ plan_names: ['月付100G'], active_nodes: 2 })).toEqual([])
    expect(labels({ plan_names: ['月付100G'], active_nodes: 0 })).toEqual(['没有节点'])
    expect(labels({ plan_names: [], active_nodes: 3 })).toEqual([])
    expect(labels({ status: 'draining', plan_names: ['a'], active_nodes: 1 })).toEqual(['排空中'])
  })

  it('R104: sends allowed_user_group_ids only when the list changes', () => {
    const limited = { ...pool, allowed_user_groups: [{ id: 'g1', name: '内测' }] }
    expect(poolFormFrom(limited).groupIds).toEqual(['g1'])
    expect(patchPoolBody(limited, poolFormFrom(limited))).toBeNull()
    expect(patchPoolBody(limited, { ...poolFormFrom(limited), groupIds: [] })).toEqual({ allowed_user_group_ids: [] })
    expect(patchPoolBody(pool, { ...poolFormFrom(pool), groupIds: ['g2', 'g1'] })).toEqual({ allowed_user_group_ids: ['g2', 'g1'] })
    expect(poolGroupsChanged({ allowed_user_groups: [{ id: 'a', name: '' }, { id: 'b', name: '' }] }, { groupIds: ['b', 'a'] })).toBe(false)
    expect(createPoolBody({ ...emptyPoolForm(), name: '专线', groupIds: ['g1'] })).toEqual({ name: '专线', allowed_user_group_ids: ['g1'] })
    expect(poolsResponse.parse({ pools: [{ ...pool, allowed_user_groups: null }] }).pools[0]!.allowed_user_groups).toEqual([])
  })

  it('creates and patches with the handler semantics', () => {
    expect(createPoolBody({ name: ' 亚太 ', code: '', region: '', status: 'disabled', groupIds: [] })).toEqual({ name: '亚太' })
    expect(createPoolBody({ name: '欧美', code: 'eu', region: 'EU', status: 'active', groupIds: [] })).toEqual({ name: '欧美', code: 'eu', region: 'EU' })
    expect(patchPoolBody(pool, poolFormFrom(pool))).toBeNull()
    expect(patchPoolBody(pool, { ...poolFormFrom(pool), region: '', status: 'draining', code: 'x' })).toEqual({ status: 'draining' })
    expect(patchPoolBody(pool, { ...poolFormFrom(pool), name: '亚太精选' })).toEqual({ name: '亚太精选' })
  })
})
