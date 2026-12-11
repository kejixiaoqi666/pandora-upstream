import { describe, expect, it } from 'vitest'
import { cutoverDraftErrors, cutoverNodeDrafts, cutoverRequestNodes, cutoverRevokeCandidates, cutoverRevokeIds, cutoverTargetBlock } from './server-cutover'
import type { NodeRow } from '../nodes/schemas'
import type { ServerInstance } from './schemas'

const instance = (patch: Partial<ServerInstance> = {}): ServerInstance => ({
  id: 'i', main: false, remote_ip: '203.0.113.20', remote_via_cdn: false, hostname: 'new', os: 'Debian', arch: 'amd64', version: 'v1',
  online: true, last_heartbeat_at: '2026-11-28T00:00:00Z', transport: 'grpc', configured_transports: ['grpc'],
  identity_status: 'active', identity_expires_at: null, created_at: '2026-11-28T00:00:00Z',
  nodes: { expected: 2, running: 2, degraded: 0, down: 0, config_current: 2, config_lagging: 0, config_failed: 0 },
  capabilities: [], outbound_groups: [], upgrade: { available: false, target_version: null, reason: 'up_to_date' }, last_upgrade: null, ...patch,
})

describe('cutoverTargetBlock', () => {
  it('只把身份、在线与当前配置都满足的机器视为可选', () => {
    expect(cutoverTargetBlock(instance())).toBeNull()
    expect(cutoverTargetBlock(instance({ online: false }))).toBe('机器离线')
    expect(cutoverTargetBlock(instance({ identity_status: 'revoked' }))).toBe('没有有效身份')
    expect(cutoverTargetBlock(instance({ nodes: { ...instance().nodes, config_failed: 1 } }))).toContain('应用失败')
    expect(cutoverTargetBlock(instance({ nodes: { ...instance().nodes, config_current: 1, config_lagging: 1 } }))).toContain('1/2')
  })
})

describe('cutover node request', () => {
  const rows = [
    { id: 'a', server_id: 's', serving_status: 'active', row_version: 3, name: 'A', server_host: 'old-a' },
    { id: 'b', server_id: 's', serving_status: 'disabled', row_version: 4, name: 'B', server_host: 'old-b' },
    { id: 'c', server_id: 's', serving_status: 'retired', row_version: 5, name: 'C', server_host: 'old-c' },
  ] as NodeRow[]

  it('缺省选择在役节点，排除已退役节点', () => {
    const drafts = cutoverNodeDrafts(rows, 's', 'new.example.test')
    expect(drafts.map((n) => [n.id, n.selected])).toEqual([['a', true], ['b', false]])
  })

  it('拒绝空地址和相同地址，只提交选中项并去空白', () => {
    const drafts = cutoverNodeDrafts(rows, 's', 'new.example.test')
    drafts[0]!.to_host = ' old-a '
    expect(cutoverDraftErrors(drafts)).toEqual({ a: '新地址不能与当前地址相同' })
    drafts[0]!.to_host = ' next.example.test '
    expect(cutoverRequestNodes(drafts)).toEqual([{ id: 'a', row_version: 3, from_host: 'old-a', to_host: 'next.example.test' }])
  })
})

describe('cutover old-machine revoke', () => {
  const main = instance({ id: 'main', main: true })
  const target = instance({ id: 't' })
  const spare = instance({ id: 'spare' })

  it('offers only machines other than the target that still hold an active identity', () => {
    const revoked = instance({ id: 'gone', identity_status: 'revoked' })
    expect(cutoverRevokeCandidates([main, target, revoked], 't').map((i) => i.id)).toEqual(['main'])
    expect(cutoverRevokeCandidates([main, target], '')).toEqual([])
  })

  it('revokes nothing unless the admin checks a machine', () => {
    // 只剩一台旧机器、全部节点都切走也不默认勾：验收失败还要切回去
    expect(cutoverRevokeIds([main], {})).toEqual([])
    expect(cutoverRevokeIds([main, spare], { spare: true })).toEqual(['spare'])
    expect(cutoverRevokeIds([main, spare], { main: true, spare: false })).toEqual(['main'])
    // 勾过、后来成了目标（不在候选里）的不带进请求
    expect(cutoverRevokeIds([spare], { main: true })).toEqual([])
  })
})
