import { describe, expect, it } from 'vitest'
import { serverBanner } from './server-banner'

const NOW = new Date('2026-11-03T12:00:00Z')
const fresh = '2026-11-03T11:59:30Z'
const stale = '2026-11-03T11:00:00Z'

const base = {
  status: 'ready' as const,
  status_reason: null,
  enrolled: true,
  heartbeat_online: true,
  last_heartbeat_at: fresh,
  never_seen_node_count: 0,
  node_count: 3,
  serving_node_count: 3,
  capacity_nodes: 8,
  agent_version: 'v2026.10.21',
}

describe('serverBanner', () => {
  it('asks a not-enrolled server for an install token', () => {
    const b = serverBanner({ ...base, status: 'draft', enrolled: false, heartbeat_online: false, last_heartbeat_at: null }, NOW)
    expect(b).toMatchObject({ tone: 'info', title: '还没接入', action: { kind: 'token' } })
  })

  it('tells an enrolled server that never reported to check the agent', () => {
    const b = serverBanner({ ...base, status: 'draft', heartbeat_online: false, last_heartbeat_at: null }, NOW)
    expect(b).toMatchObject({ tone: 'warn', title: '节点端还没连上面板', action: null })
  })

  it('shouts when a ready server lost its heartbeat', () => {
    const b = serverBanner({ ...base, heartbeat_online: false, last_heartbeat_at: stale }, NOW)
    expect(b).toMatchObject({ tone: 'danger', title: '心跳超时' })
    expect(b.body).toContain('1 小时前')
  })

  it('suggests creating a node on a connected draft server', () => {
    const b = serverBanner({ ...base, status: 'draft', heartbeat_online: false }, NOW)
    expect(b).toMatchObject({ tone: 'info', title: '已接入，还没投入服务', action: { kind: 'new-node' } })
  })

  it('warns about nodes that will not be delivered', () => {
    const b = serverBanner({ ...base, never_seen_node_count: 2 }, NOW)
    expect(b).toMatchObject({ tone: 'warn', title: '有节点不会下发' })
    expect(b.body).toContain('2 个')
  })

  it('explains maintenance with the reason', () => {
    const b = serverBanner({ ...base, status: 'draining', status_reason: '换硬盘' }, NOW)
    expect(b).toMatchObject({ tone: 'warn', title: '维护中' })
    expect(b.body).toContain('换硬盘')
  })

  it('says all good with the occupancy', () => {
    expect(serverBanner(base, NOW)).toEqual({ tone: 'ok', title: '运行正常', body: '在役 3 / 容量 8 · agent v2026.10.21', action: null })
    expect(serverBanner({ ...base, status: 'retired' }, NOW)).toMatchObject({ tone: 'neutral', title: '已退役', body: expect.stringContaining('先处理名下节点') })
    expect(serverBanner({ ...base, status: 'retired', node_count: 0 }, NOW)).toMatchObject({ body: expect.stringContaining('可以删除空记录') })
  })
})
