import { describe, expect, it } from 'vitest'
import { ApiError } from '../../../core/api-error'
import { classifyFailure } from '../../actions'
import {
  batchConfirmBody,
  batchPlan,
  copyBlock,
  copyBody,
  copyNameProblem,
  nodeCopiedToast,
  canTransition,
  certAttention,
  filterNodes,
  nodeRowEntries,
  regionLead,
  revokeScope,
  serverSearchTerm,
  heartbeatLabel,
  moveItem,
  nodeCounts,
  nodeState,
  onlineDevicesLabel,
  onlineUsersView,
  orderItems,
  parseNodeFilter,
  NODE_LINE_FIELDS,
  sameNodeLine,
  tagOptions,
  batchEditBody,
  batchEditError,
} from './logic'
import type { NodeDetail, NodeRow } from './schemas'
import { row } from './testing'

describe('node line memo', () => {
  it('ignores fields the line does not show and catches the ones it does', () => {
    const a = row()
    const beat: NodeDetail = { ...a, last_heartbeat_at: '2026-09-24T10:00:30Z', agent_version: 'core r54' }
    expect(sameNodeLine(a, beat)).toBe(true)
    for (const k of NODE_LINE_FIELDS) {
      const changed = { ...a, [k]: k === 'stale' || k === 'delivered_to_users' ? !a[k] : `${String(a[k])}-x` }
      expect(sameNodeLine(a, changed)).toBe(false)
    }
  })
})

describe('state', () => {
  it('maps serving status and staleness onto the design states', () => {
    expect(nodeState({ serving_status: 'active', stale: false })).toMatchObject({ label: '在线', filter: 'online' })
    expect(nodeState({ serving_status: 'active', stale: true })).toMatchObject({ label: '离线', filter: 'offline' })
    expect(nodeState({ serving_status: 'draft', stale: true })).toMatchObject({ label: '已隐藏', filter: 'disabled' })
    expect(nodeState({ serving_status: 'retired', stale: true })).toMatchObject({ label: '已下线', filter: 'retired' })
  })

  it('filters by state and searches name, server, country, protocol, address and number', () => {
    const rows = [row(), row({ id: 'n2', node_no: 102, name: '东京 03', serving_status: 'disabled', country_code: 'JP', node_type: 'trojan', server_name: 'jp-tyo' })]
    expect(filterNodes(rows, 'disabled', '').map((n) => n.id)).toEqual(['n2'])
    expect(filterNodes(rows, 'all', 'jp').map((n) => n.id)).toEqual(['n2'])
    expect(filterNodes(rows, 'all', 'VLESS').map((n) => n.id)).toEqual(['n1'])
    expect(filterNodes(rows, 'all', '102').map((n) => n.id)).toEqual(['n2'])
    expect(filterNodes(rows, 'online', 'hk1.example').map((n) => n.id)).toEqual(['n1'])
    const withRetired = [...rows, row({ id: 'n3', serving_status: 'retired' })]
    expect(filterNodes(withRetired, 'all', '').map((n) => n.id)).toEqual(['n1', 'n2'])
    expect(filterNodes(withRetired, 'retired', '').map((n) => n.id)).toEqual(['n3'])
  })

  it('finds a node by the Chinese region name even when its name does not say it', () => {
    // 东京 03 的名称里没有「日本」：12-06 之前只搜代码 JP，搜「日本」得 0 条
    const rows = [row(), row({ id: 'n2', name: '东京 03', country_code: 'JP' }), row({ id: 'n3', name: '大阪 01', country_code: 'JP' })]
    expect(filterNodes(rows, 'all', '日本').map((n) => n.id)).toEqual(['n2', 'n3'])
    expect(filterNodes(rows, 'all', '韩国')).toEqual([])
    // 服务端只认代码：整词是已有地区的中文名才换，其余原样
    expect(serverSearchTerm(' 日本 ', rows)).toBe('JP')
    expect(serverSearchTerm('日', rows)).toBe('日')
    expect(serverSearchTerm('韩国', rows)).toBe('韩国')
  })

  it('draws the region once per row', () => {
    expect(regionLead('东京 03')).toBe('flag')
    expect(regionLead('香港 01 · 原生')).toBe('flag')
    // 真站的命名：前缀 + 国旗 emoji + 地区名
    expect(regionLead('独立 | 🇯🇵日本家宽')).toBe('flag')
    expect(regionLead('🇸🇬 新加坡 T1')).toBe('none')
  })

  it('points the row menu at what the ops tab still does', () => {
    const labels = nodeRowEntries({ node_type: 'vless', serving_status: 'active', allow_standalone_sale: false }).map((e) => e.label)
    expect(labels).toContain('打开详情')
    expect(labels.join()).not.toContain('退役')
    // 删除不用先进详情（对比实验 P4）
    expect(labels).toContain('删除…')
  })

  it('labels heartbeats', () => {
    const now = new Date('2026-09-24T10:05:00Z')
    expect(heartbeatLabel(null)).toBe('从未')
    expect(heartbeatLabel('2026-09-24T10:04:30Z', now)).toBe('刚刚')
    expect(heartbeatLabel('2026-09-24T10:00:00Z', now)).toBe('5 分钟前')
  })
})

describe('copy node', () => {
  it('blocks only nodes that never had a protocol configured', () => {
    expect(copyBlock({ node_type: 'shadowsocks' })).toBeNull()
    expect(copyBlock({ node_type: null })).toBe('这个节点还没有配置协议，没有可复制的内容')
  })

  it('accepts an empty name (the backend picks one) and 64 characters, rejects 65', () => {
    expect(copyNameProblem('')).toBeNull()
    expect(copyNameProblem('   ')).toBeNull()
    expect(copyNameProblem('长'.repeat(64))).toBeNull()
    expect(copyNameProblem('长'.repeat(65))).toBe('名称必须为 1 到 64 个字符')
    // 一个 emoji 是一个字符，不按 UTF-16 码元数
    expect(copyNameProblem('🚀'.repeat(64))).toBeNull()
  })

  it('sends the trimmed name and says what was left behind', () => {
    expect(copyBody('  东京 02  ')).toEqual({ name: '东京 02' })
    expect(copyBody('')).toEqual({ name: '' })
    expect(nodeCopiedToast('东京 01 副本', true)).toContain('「东京 01 副本」')
    expect(nodeCopiedToast('x', true)).toContain('端口自动挑了空的')
    expect(nodeCopiedToast('x', false)).toContain('还没绑服务器')
  })
})

describe('status transitions', () => {
  it('follows the contract edges', () => {
    expect(canTransition('draft', 'active')).toBe(true)
    expect(canTransition('draft', 'disabled')).toBe(false)
    expect(canTransition('draft', 'retired')).toBe(true)
    expect(canTransition('active', 'disabled')).toBe(true)
    expect(canTransition('active', 'draft')).toBe(false)
    expect(canTransition('disabled', 'draft')).toBe(false)
    expect(canTransition('retired', 'active')).toBe(false)
    expect(canTransition('disabled', 'active')).toBe(true)
  })

  it('batches only the nodes that can move and counts the rest', () => {
    const rows = [row({ id: 'a', serving_status: 'disabled' }), row({ id: 'b', serving_status: 'active' }), row({ id: 'c', serving_status: 'retired' })]
    expect(batchPlan(rows, 'active')).toEqual({ items: [{ id: 'a', row_version: 5 }], skipped: 2 })
    expect(batchPlan(rows, 'disabled')).toEqual({ items: [{ id: 'b', row_version: 5 }], skipped: 2 })
  })

  it('batch enable skips disabled nodes that have no server (backend would 409 the whole batch)', () => {
    const rows = [row({ id: 'a', serving_status: 'disabled' }), row({ id: 'u', serving_status: 'disabled', server_id: null })]
    expect(batchPlan(rows, 'active')).toEqual({ items: [{ id: 'a', row_version: 5 }], skipped: 1 })
    expect(batchPlan([row({ id: 'u', serving_status: 'active', server_id: null })], 'disabled').items).toHaveLength(1)
  })

  it('batch confirm counts only nodes that will change, and the people they cut off', () => {
    // 已隐藏的 b 不会变，它的 30 人不算；草稿 d 不在服务，也不算
    const rows = [row({ id: 'a', serving_status: 'active', online_users: 12 }), row({ id: 'b', serving_status: 'disabled', online_users: 30 }), row({ id: 'c', serving_status: 'active', online_users: 0 })]
    expect(batchConfirmBody(rows, 'disabled')).toBe('2 个节点会从用户订阅里消失。上面现在有 12 人在线，会断开。另外 1 个当前状态不能隐藏，会跳过。')
    expect(batchConfirmBody([row({ id: 'c', serving_status: 'active', online_users: 0 })], 'disabled')).toBe('1 个节点会从用户订阅里消失。')
    expect(batchConfirmBody([row({ id: 'r', serving_status: 'retired' })], 'active')).toContain('不会有变化')
  })
})

describe('ordering', () => {
  it('swaps neighbours and submits only changed sort orders in steps of 10', () => {
    const list = [row({ id: 'a', sort_order: 10 }), row({ id: 'b', sort_order: 20 }), row({ id: 'c', sort_order: 30 })]
    const moved = moveItem(list, 2, -1)
    expect(moved.map((n) => n.id)).toEqual(['a', 'c', 'b'])
    expect(orderItems(moved)).toEqual([
      { id: 'c', row_version: 5, sort_order: 20 },
      { id: 'b', row_version: 5, sort_order: 30 },
    ])
    expect(moveItem(list, 0, -1).map((n) => n.id)).toEqual(['a', 'b', 'c'])
  })
})

describe('onlineUsersView', () => {
  it('formats online node with users, and 0 as 0 (nobody online, not missing data)', () => {
    expect(onlineUsersView({ serving_status: 'active', stale: false, online_users: 12 })).toEqual({ value: '12', note: null })
    expect(onlineUsersView({ serving_status: 'active', stale: false, online_users: 0 })).toEqual({ value: '0', note: null })
  })

  it('shows how many devices the online users hold, only on online nodes with people', () => {
    expect(onlineDevicesLabel({ serving_status: 'active', stale: false, online_users: 12, online_ips: 15 })).toBe('15 台设备')
    expect(onlineDevicesLabel({ serving_status: 'active', stale: false, online_users: 0, online_ips: 0 })).toBeNull()
    expect(onlineDevicesLabel({ serving_status: 'active', stale: true, online_users: 8, online_ips: 9 })).toBeNull()
    expect(onlineDevicesLabel({ serving_status: 'disabled', stale: false, online_users: 5, online_ips: 5 })).toBeNull()
  })

  it('formats offline node with previous online users note or null note when 0', () => {
    expect(onlineUsersView({ serving_status: 'active', stale: true, online_users: 8 })).toEqual({ value: '—', note: '离线前 8 人在线' })
    expect(onlineUsersView({ serving_status: 'active', stale: true, online_users: 0 })).toEqual({ value: '—', note: null })
  })

  it('formats disabled node without offline note', () => {
    expect(onlineUsersView({ serving_status: 'disabled', stale: false, online_users: 5 })).toEqual({ value: '5', note: null })
    expect(onlineUsersView({ serving_status: 'disabled', stale: false, online_users: 0 })).toEqual({ value: '—', note: null })
  })
})

describe('certAttention', () => {
  const now = new Date(2026, 9, 21, 12, 0).getTime()

  it('identifies failing certificate on active node', () => {
    const n = {
      serving_status: 'active' as const,
      cert: {
        mode: 'acme' as const,
        identifier: 'test.example.com',
        identifier_kind: 'domain' as const,
        not_after: new Date(now + 30 * 86400_000).toISOString(),
        error_code: 'acme_dns_failed',
        error_detail: 'timeout',
        next_attempt_at: null,
        reported_at: '2026-09-01T00:00:00Z',
      },
    }
    expect(certAttention(n, now)).toBe(true)
  })

  it('identifies IP cert expiring in 1 day (deadline 2 days)', () => {
    const n = {
      serving_status: 'active' as const,
      cert: {
        mode: 'acme' as const,
        identifier: '1.2.3.4',
        identifier_kind: 'ip' as const,
        not_after: new Date(now + 1 * 86400_000).toISOString(),
        error_code: null,
        error_detail: null,
        next_attempt_at: null,
        reported_at: '2026-09-01T00:00:00Z',
      },
    }
    expect(certAttention(n, now)).toBe(true)
  })

  it('identifies domain cert expiring in 10 days (deadline 14 days)', () => {
    const n = {
      serving_status: 'active' as const,
      cert: {
        mode: 'acme' as const,
        identifier: 'sub.example.com',
        identifier_kind: 'domain' as const,
        not_after: new Date(now + 10 * 86400_000).toISOString(),
        error_code: null,
        error_detail: null,
        next_attempt_at: null,
        reported_at: '2026-09-01T00:00:00Z',
      },
    }
    expect(certAttention(n, now)).toBe(true)
  })

  it('does not flag domain cert expiring in 30 days', () => {
    const n = {
      serving_status: 'active' as const,
      cert: {
        mode: 'acme' as const,
        identifier: 'sub.example.com',
        identifier_kind: 'domain' as const,
        not_after: new Date(now + 30 * 86400_000).toISOString(),
        error_code: null,
        error_detail: null,
        next_attempt_at: null,
        reported_at: '2026-09-01T00:00:00Z',
      },
    }
    expect(certAttention(n, now)).toBe(false)
  })

  it('ignores draft, disabled, or missing cert nodes even with failing/expiring status', () => {
    const draft = {
      serving_status: 'draft' as const,
      cert: {
        mode: 'acme' as const,
        identifier: '1.2.3.4',
        identifier_kind: 'ip' as const,
        not_after: new Date(now + 1 * 86400_000).toISOString(),
        error_code: 'failed',
        error_detail: null,
        next_attempt_at: null,
        reported_at: '2026-09-01T00:00:00Z',
      },
    }
    expect(certAttention(draft, now)).toBe(false)

    const disabled = { ...draft, serving_status: 'disabled' as const }
    expect(certAttention(disabled, now)).toBe(false)

    expect(certAttention({ serving_status: 'active', cert: null }, now)).toBe(false)
  })
})

describe('parseNodeFilter and nodeCounts', () => {
  it('parseNodeFilter maps known values and defaults to all', () => {
    expect(parseNodeFilter('online')).toBe('online')
    expect(parseNodeFilter('cert')).toBe('cert')
    expect(parseNodeFilter(null)).toBe('all')
    expect(parseNodeFilter('x')).toBe('all')
  })

  it('nodeCounts counts each filter tab, all excluding retired', () => {
    const rows = [
      row({ serving_status: 'active', stale: false }),
      row({ id: 'n2', serving_status: 'active', stale: true }),
      row({ id: 'n3', serving_status: 'retired', stale: false }),
      row({ id: 'n4', serving_status: 'disabled', stale: false }),
    ]
    expect(nodeCounts(rows)).toEqual({ all: 3, online: 1, offline: 1, disabled: 1, retired: 1 })
  })
})

describe('filterNodes with tag and tagOptions', () => {
  it('filters rows by tag exactly and case-sensitively', () => {
    const n1 = row({ id: '1', tags: ['vip', 'iplc'] })
    const n2 = row({ id: '2', tags: ['VIP', 'direct'] })
    const n3 = row({ id: '3', tags: [] })

    expect(filterNodes([n1, n2, n3], 'all', '', 'vip')).toEqual([n1])
    expect(filterNodes([n1, n2, n3], 'all', '', 'VIP')).toEqual([n2])
    expect(filterNodes([n1, n2, n3], 'all', '', 'direct')).toEqual([n2])
    expect(filterNodes([n1, n2, n3], 'all', '', 'other')).toEqual([])
  })

  it('filters nodes with cert filter using certAttention', () => {
    const now = new Date(2026, 9, 21, 12, 0).getTime()
    const nFailing = row({
      id: 'c1',
      name: 'Failing Node',
      serving_status: 'active',
      cert: {
        mode: 'acme',
        identifier: 'a.com',
        identifier_kind: 'domain',
        not_after: null,
        error_code: 'err',
        error_detail: null,
        next_attempt_at: null,
        reported_at: '2026-09-01T00:00:00Z',
      },
    })
    const nExpiring = row({
      id: 'c2',
      name: 'Expiring Node',
      serving_status: 'active',
      cert: {
        mode: 'acme',
        identifier: '1.1.1.1',
        identifier_kind: 'ip',
        not_after: new Date(now + 86400_000).toISOString(),
        error_code: null,
        error_detail: null,
        next_attempt_at: null,
        reported_at: '2026-09-01T00:00:00Z',
      },
    })
    const nHealthy = row({
      id: 'c3',
      name: 'Healthy Node',
      serving_status: 'active',
      cert: {
        mode: 'acme',
        identifier: 'ok.com',
        identifier_kind: 'domain',
        not_after: new Date(now + 30 * 86400_000).toISOString(),
        error_code: null,
        error_detail: null,
        next_attempt_at: null,
        reported_at: '2026-09-01T00:00:00Z',
      },
    })
    const nDisabled = row({
      id: 'c4',
      name: 'Disabled Node',
      serving_status: 'disabled',
      cert: {
        mode: 'acme',
        identifier: 'a.com',
        identifier_kind: 'domain',
        not_after: null,
        error_code: 'err',
        error_detail: null,
        next_attempt_at: null,
        reported_at: '2026-09-01T00:00:00Z',
      },
    })

    const rows = [nFailing, nExpiring, nHealthy, nDisabled]
    expect(filterNodes(rows, 'cert', '', '', now)).toEqual([nFailing, nExpiring])
    // Still filters by search query
    expect(filterNodes(rows, 'cert', 'expiring', '', now)).toEqual([nExpiring])
  })

  it('search query does not match tags', () => {
    const n1 = row({ id: '1', name: 'HK 01', tags: ['special-route'] })
    expect(filterNodes([n1], 'all', 'special-route')).toEqual([])
  })

  it('tagOptions dedupes case-sensitively and sorts zh-Hans-CN', () => {
    const n1 = row({ tags: ['香港', 'BGP', 'iplc'] })
    const n2 = row({ tags: ['bgp', '香港', '阿里'] })
    const n3 = row({ tags: ['BGP'] })

    // 区分大小写去重；顺序按 zh-Hans-CN 的 localeCompare（具体先后由 ICU 定，这里只钉「排过序」）
    const opts = tagOptions([n1, n2, n3])
    expect([...opts].sort()).toEqual(['BGP', 'bgp', 'iplc', '阿里', '香港'].sort())
    expect(opts).toEqual([...opts].sort((a, b) => a.localeCompare(b, 'zh-Hans-CN')))
  })
})

describe('batchEditBody', () => {
  it('builds body with items row_version and no reason', () => {
    const n1 = row({ id: '10', row_version: 3 })
    const n2 = row({ id: '20', row_version: 7 })
    const set = { traffic_rate: 1.5 }
    const res = batchEditBody([n1, n2], set)

    expect(res).toEqual({
      items: [
        { id: '10', row_version: 3 },
        { id: '20', row_version: 7 },
      ],
      set: { traffic_rate: 1.5 },
    })
  })
})

describe('batchEditError', () => {
  const shown = (init: { status: number; code: 'validation_failed' | 'conflict'; message: string; fields: Record<string, string> }) => classifyFailure(batchEditError(new ApiError(init)), false)

  it('names the node and the reason, never the node id', () => {
    expect(shown({ status: 422, code: 'validation_failed', message: '节点「香港 01」：请求参数校验未通过', fields: { node_id: 'a1', pool_ids: '在役节点至少要有一个权限组' } })).toEqual({ kind: 'toast', message: '节点「香港 01」：在役节点至少要有一个权限组' })
  })

  it('a version conflict still reloads', () => {
    expect(shown({ status: 409, code: 'conflict', message: '节点「香港 01」：节点已被其他管理员修改，请刷新后重试', fields: { node_id: 'a1', row_version: 'current=5' } })).toEqual({ kind: 'toast', message: '节点「香港 01」：节点已被其他管理员修改，已载入最新，请再操作一次', reload: true })
  })
})

describe('sameNodeLine with new fields', () => {
  it('returns true when tags and traffic references are unchanged', () => {
    const tags = ['hk']
    const traffic = { limit_bytes: 100, reset_day: 1, used_bytes: 50, reset_at: '2026-10-01T00:00:00Z', exceeded_at: null }
    // row() 经 zod 解析会造新数组与新对象，所以第二行直接浅拷贝第一行，模拟结构共享留下的同一引用
    const a = row({ tags, traffic, relay_count: 2, ech_enabled: true })
    const b = { ...a }

    expect(sameNodeLine(a, b)).toBe(true)
  })

  it('returns false when traffic is replaced by a new object', () => {
    const tags = ['hk']
    const traffic1 = { limit_bytes: 100, reset_day: 1, used_bytes: 50, reset_at: '2026-10-01T00:00:00Z', exceeded_at: null }
    const traffic2 = { limit_bytes: 100, reset_day: 1, used_bytes: 60, reset_at: '2026-10-01T00:00:00Z', exceeded_at: null }
    const a = row({ tags, traffic: traffic1 })
    const b = { ...a, traffic: traffic2 }

    expect(sameNodeLine(a, b)).toBe(false)
  })
})

describe('revokeScope', () => {
  // 接入身份挂在服务器上：吊销一个节点的身份 = 吊销整台服务器，同机节点一起断开（Go RevokeNodeIdentity → revokeServerIdentities）
  const on = (id: string, name: string, server_id: string | null, serving_status: NodeRow['serving_status'] = 'active', online_users = 0) => ({ id, name, server_id, serving_status, online_users })
  const hk01 = { id: 'a', name: '香港 01', server_id: 's1', server_name: 'hk-hkg-edge-1' }
  const all = [on('a', '香港 01', 's1', 'active', 5), on('b', '香港 02', 's1', 'active', 7), on('c', '香港 03', 's1', 'draft', 9), on('d', '东京 03', 's2', 'active', 40), on('e', '旧香港', 's1', 'retired')]

  it('names the server and every node that goes down with it', () => {
    const s = revokeScope(hk01, all)
    expect(s.confirmTitle).toBe('吊销服务器「hk-hkg-edge-1」的接入身份？')
    expect(s.confirmBody).toContain('3 个节点（「香港 01」和「香港 02」、「香港 03」）')
    expect(s.confirmBody).not.toContain('东京 03')
    expect(s.confirmBody).not.toContain('旧香港')
    expect(s.description).toContain('这台上的 3 个节点一起停服')
    expect(s.doneToast).toContain('hk-hkg-edge-1')
  })

  it('counts online users only on serving nodes of the same server', () => {
    // 5 + 7；草稿上的 9 与别的服务器上的 40 不算
    expect(revokeScope(hk01, all).confirmBody).toContain('现在有 12 人在线，会立刻断开')
    expect(revokeScope(hk01, [on('a', '香港 01', 's1')]).confirmBody).not.toContain('在线')
  })

  it('says so when the node is alone, and does not guess before the list loads', () => {
    expect(revokeScope(hk01, [on('a', '香港 01', 's1')]).confirmBody).toContain('1 个节点（只有「香港 01」）')
    expect(revokeScope(hk01, undefined).confirmBody).toContain('这台服务器上的所有节点')
  })
})
