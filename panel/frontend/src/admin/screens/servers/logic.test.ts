import { describe, expect, it } from 'vitest'
import {
  deleteServerNotice,
  meterLevel,
  nextServerStatuses,
  nodesByServer,
  quickToggle,
  serverStateView,
  serverMeters,
  serverNodeLines,
  serverNotes,
  serverLink,
  serverNextStep,
  serverPublicIp,
  serverSubtitle,
  wizardServerHint,
  meterEmptyText,
  filterServers,
  parseServerFilter,
  serverMatchesFilter,
  serverFilterCounts,
  serverRowFlag,
  serverCoverageCounts,
  serverCoverageMatches,
  serverTransportCoverage,
  instanceNodesLabel,
  missingCapabilities,
} from './logic'
import { nodeCreatedToast } from '../nodes/logic'
import { upgradeBlockNote } from './upgrade'
import { poolsResponse } from '../nodes/schemas'
import { serverSchema, serversResponse } from './schemas'
import { node, server } from './testing'

describe('instanceNodesLabel', () => {
  const zero = { expected: 0, running: 0, degraded: 0, down: 0, config_current: 0, config_lagging: 0, config_failed: 0 }
  it('没有要跑的节点时不写', () => {
    expect(instanceNodesLabel(zero)).toBe('')
  })
  it('全部正常只写运行数', () => {
    expect(instanceNodesLabel({ ...zero, expected: 3, running: 3, config_current: 3 })).toBe('节点 运行 3/3')
  })
  it('异常各项非零才写，按运行、降级、没起来、落后、装不上排', () => {
    expect(
      instanceNodesLabel({ expected: 4, running: 1, degraded: 1, down: 1, config_current: 2, config_lagging: 2, config_failed: 1 }),
    ).toBe('节点 运行 1/4 · 降级 1 · 没起来 1 · 配置落后 2 · 装不上 1')
  })
})

describe('missingCapabilities', () => {
  const cap = (code: string, supported: boolean) => ({ code, label: code, supported, reason: supported ? '' : `缺 ${code}` })
  it('离线或没有会话不猜', () => {
    expect(missingCapabilities({ online: false, capabilities: [cap('hy2_hop', false)] })).toBeNull()
    expect(missingCapabilities({ online: true, capabilities: [] })).toBeNull()
  })
  it('全部支持返回空数组', () => {
    expect(missingCapabilities({ online: true, capabilities: [cap('defense_v1', true)] })).toEqual([])
  })
  it('只留不支持的，顺序照后端', () => {
    const got = missingCapabilities({
      online: true,
      capabilities: [cap('defense_v1', true), cap('hy2_hop', false), cap('dns_providers', false)],
    })
    expect(got?.map((c) => c.code)).toEqual(['hy2_hop', 'dns_providers'])
  })
})

describe('升级与通道覆盖', () => {
  it('分开统计可升级、异常、仅 gRPC 与备用通道接管', () => {
    const list = [
      server({ upgrade: { available: true, target_version: 'v2', reason: null } }),
      server({ configured_transports: [], last_upgrade: { status: 'rolled_back', target_version: 'v2', reason_code: 'confirm_timeout', updated_at: '2026-11-10T00:00:00Z' } }),
      server({ configured_transports: ['grpc', 'websocket'], transport: 'websocket' }),
      server({ heartbeat_online: false, transport: '' }),
    ]
    expect(serverCoverageCounts(list)).toEqual({ upgrade: 1, upgrade_issue: 1, grpc_only: 1, backup_active: 1 })
    expect(list.filter((s) => serverCoverageMatches(s, 'grpc_only'))).toHaveLength(1)
    expect(list.filter((s) => serverCoverageMatches(s, 'upgrade_issue'))).toHaveLength(1)
    expect(serverTransportCoverage(list[0]!)?.label).toBe('仅 gRPC')
    expect(serverTransportCoverage(list[1]!)?.label).toBe('通道配置未上报')
    expect(serverTransportCoverage(list[2]!)?.label).toBe('备用通道接管中')
    expect(serverTransportCoverage(list[3]!)).toBeNull()
  })

  it('已配置备用地址不等于切换已验收', () => {
    const s = server({ configured_transports: ['grpc', 'https'] })
    expect(serverCoverageMatches(s, 'grpc_only')).toBe(false)
    expect(serverTransportCoverage(s)?.hint).toContain('不等于每条通道都验收过')
  })
})

describe('schemas', () => {
  it('accepts Go shapes and stays strict about the rest', () => {
    expect(serversResponse.parse({ servers: [server()], total: 1 }).servers[0]!.disk_used_gb).toBeNull()
    expect(() => serversResponse.parse({ servers: null, total: 0 })).toThrow()
    expect(() => serverSchema.parse({ ...server(), status: 'online' })).toThrow()
    const pools = poolsResponse.parse({ pools: [{ id: 'p', code: 'asia', name: '亚太', region: '', status: 'active', nodes: 0, active_nodes: 0, plans: 0, members: [], plan_names: [], allowed_user_groups: [] }] })
    expect(pools.pools[0]!.members).toEqual([])
    expect(() => poolsResponse.parse({ pools: [{ ...pools.pools[0], plan_names: null }] })).toThrow()
  })
})

describe('server status', () => {
  it('界面只说在线 / 离线 / 未接入，存量已退役另标', () => {
    expect(serverStateView(server())).toEqual({ label: '在线', tone: 'ok' })
    expect(serverStateView(server({ heartbeat_online: false }))).toEqual({ label: '离线', tone: 'danger' })
    expect(serverStateView(server({ enrolled: false }))).toMatchObject({ label: '未接入' })
    expect(serverStateView(server({ status: 'draining', last_heartbeat_at: null }))).toMatchObject({ label: '离线' })
    expect(serverStateView(server({ status: 'retired' }))).toMatchObject({ label: '已退役' })
  })

  it('不再有「标记维护」；存量维护中的只留「恢复服务」', () => {
    expect(quickToggle('ready')).toBeNull()
    expect(quickToggle('draining')).toMatchObject({ to: 'ready', label: '恢复服务' })
    expect(quickToggle('maintenance')).toMatchObject({ to: 'ready' })
    expect(quickToggle('draft')).toBeNull()
    expect(quickToggle('retired')).toBeNull()
    for (const from of ['draining', 'maintenance'] as const) expect(nextServerStatuses(from)).toContain(quickToggle(from)!.to)
  })

  it('状态边表与后端 serverStatusTransitions 逐边一致', () => {
    expect(nextServerStatuses('draft')).toEqual(['ready', 'maintenance', 'retired'])
    expect(nextServerStatuses('ready')).toEqual(['draining', 'maintenance'])
    expect(nextServerStatuses('draining')).toEqual(['ready', 'maintenance', 'retired'])
    expect(nextServerStatuses('maintenance')).toEqual(['ready', 'draining', 'retired'])
    expect(nextServerStatuses('retired')).toEqual([])
  })

  it('deleteServerNotice says what happens to the nodes', () => {
    expect(deleteServerNotice(server({ node_count: 3 }))).toContain('名下 3 个节点一起处理')
    expect(deleteServerNotice(server({ node_count: 0 }))).toContain('名下没有节点')
  })

  it('serverSubtitle, serverNotes and serverNodeLines', () => {
    expect(serverSubtitle({ public_ipv4: '192.0.2.8', public_ipv6: '2001:db8::8', agent_version: '1.8.2', transport: 'grpc' })).toBe('192.0.2.8 · agent 1.8.2 · 经 gRPC')
    expect(serverSubtitle({ public_ipv4: '192.0.2.8', public_ipv6: null, agent_version: '1.8.2', transport: 'websocket' })).toBe('192.0.2.8 · agent 1.8.2 · 经 WebSocket')
    expect(serverSubtitle({ public_ipv4: null, public_ipv6: '2001:db8::8', agent_version: null, transport: '' })).toBe('2001:db8::8 · 未连接')
    expect(serverSubtitle({ public_ipv4: null, public_ipv6: null, agent_version: null, transport: '' })).toBe('未连接')
    // 只有 IPv6 的机器（双栈接入时面板看到的是 v6）也要能预填节点地址
    expect(serverPublicIp({ public_ipv4: ' 192.0.2.8 ', public_ipv6: '2001:db8::8' })).toBe('192.0.2.8')
    expect(serverPublicIp({ public_ipv4: null, public_ipv6: '2001:db8::8' })).toBe('2001:db8::8')
    expect(serverPublicIp({ public_ipv4: '', public_ipv6: null })).toBe('')
    const now = new Date('2026-09-24T10:05:00Z')
    const notes = serverNotes(
      {
        status: 'ready',
        status_reason: '磁盘告警',
        heartbeat_online: false,
        last_heartbeat_at: '2026-09-24T10:00:00Z',
        never_seen_node_count: 2,
      },
      now,
    )
    expect(notes).toEqual(['原因：磁盘告警', '心跳 5 分钟前，可能已断开', '这台服务器从未上报心跳，名下 2 个在役节点不会下发（多半还没装节点端）'])
    expect(serverNotes({ status: 'ready', status_reason: null, heartbeat_online: false, last_heartbeat_at: null, never_seen_node_count: 0 }, now)).toEqual([
      '还没有收到心跳',
    ])
    const lines = serverNodeLines(
      [node({ id: 'a', server_id: 's1' }), node({ id: 'b', server_id: 's1', serving_status: 'retired' }), node({ id: 'c', server_id: 's2' })],
      's1',
    )
    expect(lines.map((n) => n.id)).toEqual(['a'])
  })

  it('serverNextStep for draft servers', () => {
    const now = new Date('2026-09-24T10:05:00Z')
    expect(serverNextStep(server({ status: 'ready' }), now)).toBeNull()
    expect(serverNextStep(server({ status: 'draft', enrolled: false }), now)).toBe('还没接入：签发安装令牌，在机器上用 root 执行')
    // 草稿的 heartbeat_online 恒为 false（后端只对 ready 算），按心跳时间判
    expect(
      serverNextStep(server({ status: 'draft', enrolled: true, heartbeat_online: false, last_heartbeat_at: '2026-09-24T10:04:30Z' }), now),
    ).toBe('已接入：新建节点或把节点绑到这台，节点上线时这台自动投入服务')
    expect(serverNextStep(server({ status: 'draft', enrolled: true, last_heartbeat_at: null }), now)).toBe('已接入，但节点端还没连上面板：先在机器上检查节点端服务')
    expect(
      serverNextStep(
        server({ status: 'draft', enrolled: true, heartbeat_online: false, last_heartbeat_at: '2026-09-24T10:00:00Z' }),
        now,
      ),
    ).toBe(
      '已接入，但节点端没连着面板（心跳 5 分钟前）：先在机器上检查节点端服务，再新建或绑定节点并上线',
    )
  })
})

describe('new-node hints by server link', () => {
  const now = new Date('2026-09-24T10:05:00Z')

  it('serverLink covers unknown, enrollment, heartbeat and draft timing', () => {
    expect(serverLink(undefined, now)).toBe('unknown')
    expect(serverLink(server({ enrolled: false }), now)).toBe('unenrolled')
    expect(serverLink(server({ enrolled: true, last_heartbeat_at: null }), now)).toBe('never')
    expect(serverLink(server({ status: 'ready', heartbeat_online: true }), now)).toBe('online')
    expect(serverLink(server({ status: 'ready', heartbeat_online: false }), now)).toBe('offline')
    expect(
      serverLink(server({ status: 'draft', heartbeat_online: false, last_heartbeat_at: '2026-09-24T10:04:30Z' }), now),
    ).toBe('online')
    expect(
      serverLink(server({ status: 'draft', heartbeat_online: false, last_heartbeat_at: '2026-09-24T10:00:00Z' }), now),
    ).toBe('offline')
  })

  it('wizardServerHint matches each link', () => {
    expect(wizardServerHint(undefined, now)).toBe('保存后尝试直接显示；显示不了会存为隐藏并说明原因')
    expect(wizardServerHint(server({ enrolled: false }), now)).toBe(
      '还没接入：节点先存为隐藏；到「服务器」页签发安装令牌，在机器上用 root 执行安装命令后，在列表打开「显示」',
    )
    expect(wizardServerHint(server({ enrolled: true, last_heartbeat_at: null }), now)).toBe(
      '已接入，但节点端还没连上面板：保存后会显示，先在机器上检查节点端服务',
    )
    expect(
      wizardServerHint(server({ status: 'ready', heartbeat_online: false, last_heartbeat_at: '2026-09-24T10:00:00Z' }), now),
    ).toBe('已接入，但节点端没连着面板（心跳 5 分钟前）：保存后会显示，先在机器上检查节点端服务')
    expect(
      wizardServerHint(server({ status: 'draft', heartbeat_online: false, last_heartbeat_at: '2026-09-24T10:04:30Z' }), now),
    ).toBe('已接入：保存后直接显示，这台服务器随之投入服务')
    expect(wizardServerHint(server({ status: 'ready', heartbeat_online: true }), now)).toBe('已接入：保存后直接显示')
  })

  it('nodeCreatedToast says shown, hidden, or defers to the backend warning', () => {
    expect(nodeCreatedToast({ serving_status: 'active', warnings: [] })).toBe('节点已保存并显示，用户更新订阅后就能用到')
    expect(nodeCreatedToast({ serving_status: 'draft', warnings: [] })).toBe('节点已保存为隐藏：要显示时在列表打开开关')
    expect(nodeCreatedToast({ serving_status: 'draft', warnings: ['已保存为隐藏，暂未上线：先到「服务器」页签发安装令牌'] })).toBeNull()
  })
})

describe('meters and node tags', () => {
  it('turns probes into three meters with the design thresholds', () => {
    expect(serverMeters(server())).toEqual([
      { label: 'CPU', percent: 62, level: 'normal' },
      { label: '内存', percent: 63, level: 'normal' },
      { label: '磁盘', percent: null, level: 'normal' },
    ])
    expect([meterLevel(65), meterLevel(66), meterLevel(85), meterLevel(86)]).toEqual(['normal', 'warm', 'warm', 'hot'])
    expect(serverMeters(server({ cpu_bp: null, mem_total_mb: 0 })).map((m) => m.percent)).toEqual([null, null, null])
  })

  it('groups live nodes by server and skips retired ones', () => {
    const map = nodesByServer([node({ id: 'a', name: '香港 01' }), node({ id: 'b', name: '台北', serving_status: 'retired' }), node({ id: 'c', name: '孤儿', server_id: null }), node({ id: 'd', name: '东京', server_id: 's2', node_type: 'hysteria2' })])
    expect(map.get('s1')).toEqual(['香港 01 · VLESS'])
    expect(map.get('s2')).toEqual(['东京 · Hysteria2'])
    expect(map.size).toBe(2)
  })
})

describe('占用说明', () => {
  it('meterEmptyText 已接入时不再叫人去装 agent', () => {
    expect(meterEmptyText({ enrolled: false })).toBe('装好 agent 后这里显示占用')
    expect(meterEmptyText({ enrolled: true })).toBe('还没收到占用数据：agent 每分钟上报一次，稍后再看')
  })
})

describe('服务器筛选计数与行标签', () => {
  const now = new Date('2026-12-06T12:00:00Z')
  it('计数与筛选同口径；全部不含已退役', () => {
    const counts = serverFilterCounts(
      [
        server({ status: 'ready', heartbeat_online: true }),
        server({ status: 'ready', heartbeat_online: false }),
        server({ status: 'draft', enrolled: false, heartbeat_online: false }),
        server({ status: 'retired', heartbeat_online: false }),
      ],
      now,
    )
    expect(counts).toEqual({ all: 3, online: 1, offline: 1, unenrolled: 1, retired: 1 })
  })
  it('一行只挂一个短标签，原句都在悬停里', () => {
    const offline = serverRowFlag(server({ status: 'ready', heartbeat_online: false, last_heartbeat_at: '2026-12-06T11:40:00Z' }), now)!
    expect(offline.label).toBe('离线')
    expect(offline.hint).toContain('可能已断开')
    const grpcOnly = serverRowFlag(server({ status: 'ready', heartbeat_online: true, never_seen_node_count: 0, transport: 'grpc', configured_transports: ['grpc'] }), now)!
    expect(grpcOnly.label).toBe('需补备用通道')
    expect(grpcOnly.hint).toContain('当前在线不代表故障时能切换')
    const blocked = serverRowFlag(server({ status: 'ready', heartbeat_online: true, never_seen_node_count: 0, transport: 'grpc', configured_transports: ['grpc'], upgrade: { available: false, target_version: null, reason: 'signature_missing' } }), now)!
    expect(blocked.label).toBe('不能在线升级')
    expect(blocked.hint).toContain('仅 gRPC')
    for (const f of [offline, grpcOnly, blocked]) expect(f.label.length).toBeLessThanOrEqual(8)
  })
  // 12-06：「可升级」不挂在行里；节点端没变时（序号不比这台新）也不算要处理的问题，行里什么都不挂
  it('能升级、或节点端没变的在线服务器，行里不挂标签', () => {
    const healthy = { status: 'ready' as const, heartbeat_online: true, never_seen_node_count: 0, transport: 'grpc' as const, configured_transports: ['grpc', 'ws'] }
    const offered = server({ ...healthy, upgrade: { available: true, target_version: 'v2026.12.14', reason: null } })
    expect(serverRowFlag(offered, now)).toBeNull()
    expect(serverCoverageCounts([offered]).upgrade).toBe(1)
    const unchanged = server({ ...healthy, upgrade: { available: false, target_version: 'v2026.12.14', reason: 'serial_not_newer' } })
    expect(serverRowFlag(unchanged, now)).toBeNull()
    expect(upgradeBlockNote(unchanged)).toBeNull()
    expect(serverCoverageCounts([unchanged]).upgrade).toBe(0)
  })
})

describe('服务器列表筛选与搜索', () => {
  const list = [
    server({ id: 'a', name: 'hk-edge-1', region_code: 'HK', public_ipv4: '192.0.2.8' }),
    server({ id: 'b', name: 'jp-edge-2', region_code: 'JP', city: '东京', public_ipv4: '192.0.2.9', heartbeat_online: false }),
    server({ id: 'c', name: 'sg-new', region_code: null, public_ipv4: null, status: 'draft', heartbeat_online: false, enrolled: false, notes: '新加坡备用' }),
    server({ id: 'd', name: 'us-old', region_code: 'US', public_ipv4: '198.51.100.4', status: 'retired', heartbeat_online: false }),
    server({ id: 'e', name: 'tw-1', region_code: 'TW', public_ipv4: '203.0.113.5', status: 'draining' }),
  ]
  const ids = (f: Parameters<typeof filterServers>[1], q = '') => filterServers(list, f, q).map((s) => s.id)

  it('筛选值认不出时回「全部」', () => {
    expect(parseServerFilter('offline')).toBe('offline')
    expect(parseServerFilter('nope')).toBe('all')
    expect(parseServerFilter(null)).toBe('all')
  })

  it('只分在线 / 离线 / 未接入：维护中的按心跳归在线或离线，已退役单列', () => {
    expect(ids('online')).toEqual(['a'])
    expect(ids('offline')).toEqual(['b', 'e'])
    expect(ids('unenrolled')).toEqual(['c'])
    expect(ids('retired')).toEqual(['d'])
    const now = new Date('2026-09-24T10:00:30Z')
    expect(serverMatchesFilter({ status: 'draft', enrolled: true, heartbeat_online: false, last_heartbeat_at: '2026-09-24T10:00:00Z' }, 'online', now)).toBe(true)
  })

  it('「全部」藏已退役，除非搜索词在找它', () => {
    expect(ids('all')).toEqual(['a', 'b', 'c', 'e'])
    expect(ids('all', 'us-old')).toEqual(['d'])
  })

  it('搜名称、地区、IP、备注，多个词都要命中，不分大小写', () => {
    expect(ids('all', 'HK')).toEqual(['a'])
    expect(ids('all', '日本')).toEqual(['b'])
    expect(ids('all', '东京')).toEqual(['b'])
    expect(ids('all', '192.0.2')).toEqual(['a', 'b'])
    expect(ids('all', '新加坡')).toEqual(['c'])
    expect(ids('all', '192.0.2 日本')).toEqual(['b'])
    expect(ids('all', 'zzz')).toEqual([])
  })
})
