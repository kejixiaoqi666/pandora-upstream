import { describe, expect, it } from 'vitest'
import {
  capacityMinimum,
  createPoolBody,
  createServerBody,
  deleteServerNotice,
  emptyPoolForm,
  emptyServerForm,
  meterLevel,
  nextServerStatuses,
  nodesByServer,
  patchPoolBody,
  patchServerBody,
  planNamesLabel,
  poolDeleteBlock,
  poolFormFrom,
  poolGroupsChanged,
  poolGroupsLabel,
  poolFlags,
  quickToggle,
  serverStateView,
  serverFormFrom,
  serverMeters,
  serverNodeLines,
  serverNotes,
  serverLink,
  serverNextStep,
  serverPublicIp,
  serverSubtitle,
  wizardServerHint,
  nodeCreatedToast,
  upgradeBlockNote,
  upgradeConfirmBody,
  upgradeOffer,
  upgradeReasonText,
  upgradeResultToast,
  upgradeTarget,
  lastUpgradeDetail,
  lastUpgradeLine,
  pruneUpgradePicks,
  UPGRADE_BATCH_MAX,
  upgradePickFull,
  UPGRADE_REASON_TEXT,
  UPGRADE_STATUS,
  validateServerForm,
  meterEmptyText,
  installCommandWith,
  filterServers,
  parseServerFilter,
  serverMatchesFilter,
  serverFilterCounts,
  serverRowFlag,
  serverCoverageCounts,
  serverCoverageMatches,
  serverTransportCoverage,
  instanceNodesLabel,
  groupHealthLines,
  missingCapabilities,
} from './infra'
import { nodeRowSchema, poolsResponse, serverSchema, serversResponse, UPGRADE_STATUSES, type NodeRow, type Pool, type Server } from './schemas'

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

// Go 的 node/handler serverResponse 原样形状：指针字段全是 null
const server = (over: Partial<Record<string, unknown>> = {}): Server =>
  serverSchema.parse({
    id: 's1',
    name: 'hk-hkg-edge-1',
    status: 'ready',
    status_reason: null,
    row_version: 4,
    region_code: 'HK',
    city: '',
    hostname: null,
    ddns_host: null,
    public_ipv4: '192.0.2.8',
    public_ipv6: null,
    private_ipv4: null,
    architecture: null,
    os_name: null,
    agent_version: 'core r53',
    transport: 'grpc',
    configured_transports: ['grpc'],
    last_heartbeat_at: '2026-09-24T10:00:00Z',
    heartbeat_online: true,
    enrolled: true,
    cpu_cores: 4,
    memory_mb: 4096,
    disk_gb: 80,
    capacity_nodes: 8,
    notes: null,
    node_count: 2,
    active_node_count: 2,
    serving_node_count: 1,
    never_seen_node_count: 1,
    created_at: '2026-09-01T00:00:00Z',
    updated_at: '2026-09-20T00:00:00Z',
    cpu_bp: 6234,
    mem_used_mb: 2600,
    mem_total_mb: 4096,
    disk_used_gb: null,
    disk_total_gb: null,
    metrics_at: '2026-09-24T10:00:00Z',
    binary_sha256: null,
    upgrade: { available: false, target_version: null, reason: 'not_connected' },
    last_upgrade: null,
    ...over,
  })

const node = (over: Partial<Record<string, unknown>>): NodeRow =>
  nodeRowSchema.parse({
    id: 'n',
    node_no: 1,
    row_version: 1,
    allow_standalone_sale: false,
    relay_only: false,
    name: 'n',
    serving_status: 'active',
    server_id: 's1',
    server_name: null,
    pools: [],
    agent_version: null,
    hostname: null,
    public_ipv4: null,
    cpu_cores: null,
    memory_mb: null,
    disk_gb: null,
    last_heartbeat_at: null,
    stale: true,
    delivered_to_users: false,
    delivery_note: '',
    identity_serial: null,
    movable: true,
    created_at: '2026-09-01T00:00:00Z',
    node_type: 'vless',
    server_host: null,
    server_port: null,
    traffic_rate: 1,
    display_name: null,
    country_code: null,
    region_code: null,
    city: '',
    protocol_config: null,
    protocol_schema_version: 1,
    config_validated_at: null,
    sort_order: 0,
    online_users: 0,
    online_ips: 0,
    traffic_bytes_24h: 0,
    cpu_percent: null,
    mem_percent: null,
    metrics_at: null,
    granted_plans: null,
    tags: [],
    traffic: { limit_bytes: null, reset_day: null, used_bytes: 0, reset_at: '2026-10-01T00:00:00Z', exceeded_at: null },
    traffic_rate_schedule: [],
    relay_count: 0,
    ech_enabled: false,
    ...over,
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

describe('server form', () => {
  it('validates like the Go handler', () => {
    expect(validateServerForm({ ...emptyServerForm(), name: 'edge' })).toEqual({})
    const errors = validateServerForm({ ...emptyServerForm(), name: ' ', publicIpv4: '192.0.2.256', privateIpv4: '10.0.0.1', publicIpv6: '192.0.2.4', capacity: '0', architecture: 'x'.repeat(33) })
    expect(errors).toEqual({ name: '名称必须为 1 到 120 个字符', public_ipv4: 'IP 地址格式不正确', public_ipv6: 'IP 地址格式不正确', capacity_nodes: '必须大于 0', architecture: '内容过长，最多允许 32 个字符' })
    expect(validateServerForm({ ...emptyServerForm(), name: 'edge', publicIpv6: '2001:db8::1' })).toEqual({})
  })

  it('creates with only filled fields', () => {
    expect(createServerBody({ ...emptyServerForm(), name: ' new-edge ', notes: '东京机房', capacity: '16' })).toEqual({ name: 'new-edge', capacity_nodes: 16, notes: '东京机房' })
  })

  it('patches only changed fields, clears with empty strings, never clears the name', () => {
    const s = server({ notes: '旧备注' })
    expect(patchServerBody(s, serverFormFrom(s))).toBeNull()
    expect(patchServerBody(s, { ...serverFormFrom(s), notes: '', region: 'JP 东京', capacity: '10' })).toEqual({ row_version: 4, notes: '', region: 'JP 东京', capacity_nodes: 10 })
    // 编辑时地区框预填「代码 城市」，没改就不发
    const my = server({ region_code: 'MY', city: '吉隆坡' })
    expect(serverFormFrom(my).region).toBe('MY 吉隆坡')
    expect(patchServerBody(my, serverFormFrom(my))).toBeNull()
    expect(patchServerBody(s, { ...serverFormFrom(s), name: 'renamed' })).toEqual({ row_version: 4, name: 'renamed' })
  })

  it('reads the capacity conflict minimum', () => {
    expect(capacityMinimum({ capacity_nodes: 'minimum=5' })).toBe(5)
    expect(capacityMinimum({ row_version: 'current=3' })).toBeNull()
  })
})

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

describe('占用说明', () => {
  it('meterEmptyText 已接入时不再叫人去装 agent', () => {
    expect(meterEmptyText({ enrolled: false })).toBe('装好 agent 后这里显示占用')
    expect(meterEmptyText({ enrolled: true })).toBe('还没收到占用数据：agent 每分钟上报一次，稍后再看')
  })
})

describe('在线升级', () => {
  const EXPECTED_REASON_CODES = [
    'apply_failed',
    'arch_unsupported',
    'binary_mismatch',
    'busy',
    'confirm_timeout',
    'download_failed',
    'in_progress',
    'manifest_invalid',
    'manifest_missing',
    'no_upgrade_support',
    'not_connected',
    'not_found',
    'not_ready',
    'rollback_failed',
    'serial_not_newer',
    'sha256_mismatch',
    'signature_invalid',
    'signature_missing',
    'unknown',
    'up_to_date',
  ]

  it('upgradeReasonText maps every code and edge cases', () => {
    for (const [code, text] of Object.entries(UPGRADE_REASON_TEXT)) expect(upgradeReasonText(code)).toBe(text)
    expect(Object.keys(UPGRADE_REASON_TEXT).sort()).toEqual(EXPECTED_REASON_CODES)
    expect(upgradeReasonText('confirm_timeout')).toBe('新版本没能连上面板，已自动装回旧版')
    expect(upgradeReasonText('no_upgrade_support')).toBe('节点端版本太旧或没装升级助手，重装一次后才能在线升级')
    expect(upgradeReasonText('signature_missing')).toBe('面板上没有有效的发布清单签名')
    expect(upgradeReasonText('rollback_failed')).toBe('装回旧版失败，需要登录服务器处理')
    expect(upgradeReasonText(null)).toBe('节点端没有给出原因')
    expect(upgradeReasonText('')).toBe('节点端没有给出原因')
    expect(upgradeReasonText('weird')).toBe('原因码 weird')
  })

  it('UPGRADE_STATUS covers every status', () => {
    for (const st of UPGRADE_STATUSES) expect(UPGRADE_STATUS[st].label).toBeTruthy()
    expect(UPGRADE_STATUS.sent).toEqual({ label: '升级中', tone: 'neutral' })
    expect(UPGRADE_STATUS.staged).toEqual({ label: '升级中', tone: 'neutral' })
  })

  it('upgradeOffer and upgradeBlockNote', () => {
    expect(upgradeOffer({ upgrade: { available: true, target_version: 'v2026.10.21', reason: null } })).toBe('可升级到 v2026.10.21')
    expect(upgradeBlockNote({ upgrade: { available: true, target_version: 'v2026.10.21', reason: null } })).toBeNull()
    expect(upgradeOffer({ upgrade: { available: false, target_version: null, reason: 'signature_missing' } })).toBeNull()
    expect(upgradeBlockNote({ upgrade: { available: false, target_version: null, reason: 'signature_missing' } })).toBe(
      '不能在线升级：面板上没有有效的发布清单签名',
    )
    expect(upgradeBlockNote({ upgrade: { available: false, target_version: null, reason: 'not_connected' } })).toBeNull()
    expect(upgradeBlockNote({ upgrade: { available: false, target_version: null, reason: 'up_to_date' } })).toBeNull()
    expect(upgradeBlockNote({ upgrade: { available: false, target_version: null, reason: 'no_upgrade_support' } })).toBe(
      '不能在线升级：节点端版本太旧或没装升级助手，重装一次后才能在线升级',
    )
  })

  it('upgradeTarget picks first available version', () => {
    const list = [
      { upgrade: { available: false, target_version: null, reason: 'up_to_date' } },
      { upgrade: { available: true, target_version: 'v2026.10.21', reason: null } },
      { upgrade: { available: true, target_version: 'v2026.10.22', reason: null } },
    ]
    expect(upgradeTarget(list)).toBe('v2026.10.21')
    expect(upgradeTarget([list[0]!])).toBeNull()
  })

  it('caps one upgrade batch at the Go limit of 50', () => {
    expect(UPGRADE_BATCH_MAX).toBe(50)
    const full = new Set(Array.from({ length: 50 }, (_, i) => `s${i}`))
    expect(upgradePickFull(full, 'other')).toBe(true)
    expect(upgradePickFull(full, 's3')).toBe(false)
    full.delete('s0')
    expect(upgradePickFull(full, 'other')).toBe(false)
  })

  it('pruneUpgradePicks drops missing and non-upgradeable', () => {
    const list = [
      { id: 'a', upgrade: { available: true, target_version: 'v2026.10.21', reason: null } },
      { id: 'b', upgrade: { available: false, target_version: null, reason: 'up_to_date' } },
    ]
    expect([...pruneUpgradePicks(new Set(['a', 'b', 'c']), list)].sort()).toEqual(['a'])
  })

  it('lastUpgradeLine and lastUpgradeDetail', () => {
    const now = new Date('2026-10-21T12:00:00Z')
    const rolled = {
      last_upgrade: { status: 'rolled_back' as const, target_version: 'v2026.10.21', reason_code: 'confirm_timeout', updated_at: '2026-10-21T11:00:00Z' },
    }
    expect(lastUpgradeLine(rolled, now)).toEqual({
      label: '已装回旧版',
      tone: 'warn',
      text: '升级到 v2026.10.21没成功：新版本没能连上面板，已自动装回旧版',
    })
    const okOld = {
      last_upgrade: { status: 'succeeded' as const, target_version: 'v2026.10.21', reason_code: null, updated_at: '2026-10-19T11:00:00Z' },
    }
    expect(lastUpgradeLine(okOld, now)).toBeNull()
    const okRecent = {
      last_upgrade: { status: 'succeeded' as const, target_version: 'v2026.10.21', reason_code: null, updated_at: '2026-10-21T11:00:00Z' },
    }
    expect(lastUpgradeLine(okRecent, now)).toEqual({ label: '已升级', tone: 'neutral', text: '已升级到 v2026.10.21' })
    expect(lastUpgradeDetail(okOld)).toEqual({ label: '已升级', tone: 'neutral', text: '已升级到 v2026.10.21' })
    const timed = {
      last_upgrade: { status: 'timed_out' as const, target_version: 'v2026.10.21', reason_code: null, updated_at: '2026-10-21T11:00:00Z' },
    }
    expect(lastUpgradeLine(timed, now)?.text).toBe('升级到 v2026.10.21超时：十几分钟内没有结果，请查看节点端日志')
    const staged = {
      last_upgrade: { status: 'staged' as const, target_version: 'v2026.10.21', reason_code: null, updated_at: '2026-10-21T11:00:00Z' },
    }
    expect(lastUpgradeLine(staged, now)).toEqual({ label: '升级中', tone: 'neutral', text: '正在升级到 v2026.10.21' })
  })

  it('upgradeConfirmBody', () => {
    expect(upgradeConfirmBody(2, 'v2026.10.21')).toContain('会重启这 2 台服务器上的全部节点')
    expect(upgradeConfirmBody(2, 'v2026.10.21')).toContain('目标版本 v2026.10.21。')
  })

  it('upgradeResultToast', () => {
    const names = new Map([['s1', 'hk-1'], ['s2', 'hk-2'], ['s3', 'hk-3'], ['s4', 'hk-4']])
    expect(upgradeResultToast({ target_version: 'v2026.10.21', results: [{ server_id: 's1', ok: true, reason: null }] }, names)).toEqual({
      text: '已向 1 台服务器下发升级到 v2026.10.21',
      tone: 'ok',
    })
    expect(
      upgradeResultToast(
        { target_version: 'v2026.10.21', results: [{ server_id: 's1', ok: false, reason: 'busy' }] },
        names,
      ),
    ).toEqual({ text: '没有发起升级：hk-1（这台已有一次升级在进行）', tone: 'danger' })
    expect(
      upgradeResultToast(
        {
          target_version: 'v2026.10.21',
          results: [
            { server_id: 's1', ok: true, reason: null },
            { server_id: 's2', ok: false, reason: 'not_ready' },
          ],
        },
        names,
      ),
    ).toEqual({ text: '已向 1 台下发升级，1 台没有发起：hk-2（服务器不在服务中）', tone: 'ok' })
    const many = [
      { server_id: 's1', ok: false, reason: 'busy' },
      { server_id: 's2', ok: false, reason: 'busy' },
      { server_id: 's3', ok: false, reason: 'busy' },
      { server_id: 's4', ok: false, reason: 'busy' },
    ]
    expect(upgradeResultToast({ target_version: 'v2026.10.21', results: many }, names).text).toContain('等 4 台')
  })

  it('serverSchema rejects unknown last_upgrade.status', () => {
    expect(
      serverSchema.safeParse({
        ...server(),
        last_upgrade: { status: 'unknown', target_version: 'v2026.10.21', reason_code: null, updated_at: '2026-10-21T00:00:00Z' },
      }).success,
    ).toBe(false)
  })
})

describe('安装命令的内核层防御开关', () => {
  const cmd = "curl -fsSL 'https://p.example.com/pdnd/install.sh' | sudo bash -s -- --panel 'p.example.com:9443' --ca-sha256 'ab' --token 'tok'"
  it('adds the flag once at the end and removes it again', () => {
    const on = installCommandWith(cmd, true)
    expect(on).toBe(`${cmd} --kernel-defense`)
    expect(installCommandWith(on, true)).toBe(on)
    expect(installCommandWith(on, false)).toBe(cmd)
    expect(installCommandWith(cmd, false)).toBe(cmd)
  })
  it('leaves the token and every other argument untouched', () => {
    expect(installCommandWith(cmd, true).startsWith(cmd)).toBe(true)
    // 令牌里恰好出现这个词也不会被当成参数去掉：只认命令末尾的独立参数
    const odd = cmd.replace("'tok'", "'a --kernel-defense b'")
    expect(installCommandWith(odd, false)).toBe(odd)
    expect(installCommandWith(`${cmd}\n`, true)).toBe(`${cmd} --kernel-defense`)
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

describe('groupHealthLines', () => {
  const g = (node_id: string, group: string, member: string, up: boolean) => ({ node_id, group, member, up })
  it('离线不显示', () => {
    expect(groupHealthLines({ online: false, outbound_groups: [g('a', 'best', 'jp', false)] })).toEqual([])
  })
  it('按组汇总，任一节点报不通就算被跳过，保持先后', () => {
    const got = groupHealthLines({
      online: true,
      outbound_groups: [g('a', 'best', 'jp', false), g('a', 'best', 'direct', true), g('b', 'best', 'jp', true), g('b', 'cn', 'hk', true)],
    })
    expect(got).toEqual([
      { group: 'best', members: [{ member: 'jp', up: false }, { member: 'direct', up: true }], down: 1 },
      { group: 'cn', members: [{ member: 'hk', up: true }], down: 0 },
    ])
  })
})
