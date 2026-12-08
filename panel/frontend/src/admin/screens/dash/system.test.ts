import { describe, expect, it } from 'vitest'
import { systemStatusSchema, type SystemStatus } from './queries'
import { backupSummary, buildLabel, formatLatency, systemView } from './system'

const STATUS_BASE: SystemStatus = {
  backup: {
    dir: '/var/backups/pandora',
    readable: true,
    count: 2,
    total_bytes: 2048,
    latest: { name: 'a.dump.age', size: 1024, created_at: '2026-09-24T03:15:00Z', has_checksum: true, has_seal: true },
    latest_age_hours: 5,
    stale: false,
    missing_checksum: 0,
    missing_seal: 0,
    recent: [],
    identity_configured: true,
    offsite_configured: true,
  },
  database: { size_bytes: 3 * 1024 ** 3, connections: 23, max_connections: 200 },
  state: 'ok',
  components: [
    { key: 'postgres', state: 'ok', latency_ms: 3.2, metrics: { size_bytes: 3 * 1024 ** 3, connections: 23, max_connections: 200 } },
    { key: 'backup', state: 'ok', metrics: { latest_age_hours: 5, stale: false, identity_configured: true, offsite_configured: true } },
  ],
}

const ALL_OK_COMPONENTS: SystemStatus['components'] = [
  { key: 'postgres', state: 'ok', latency_ms: 3.2, metrics: { size_bytes: 3 * 1024 ** 3, connections: 23, max_connections: 200 } },
  { key: 'redis', state: 'ok', latency_ms: 0.4, metrics: {} },
  { key: 'node_fabric', state: 'ok', metrics: { total: 44, online: 44, config_lagging: 0 } },
  { key: 'payment_callbacks', state: 'ok', metrics: { pending: 0 } },
  { key: 'mail', state: 'ok', metrics: { queued: 0, retrying: 0, failed_total: 0 } },
  { key: 'telegram', state: 'ok', metrics: { queued: 48, retrying: 0, failed_total: 0 } },
  { key: 'sse', state: 'ok', metrics: { connections: 38 } },
  { key: 'backup', state: 'ok', metrics: { latest_age_hours: 5, stale: false, identity_configured: true, offsite_configured: true } },
]

describe('格式化', () => {
  it('formatLatency', () => {
    expect(formatLatency(0.4)).toBe('0.4 ms')
    expect(formatLatency(3.2)).toBe('3 ms')
  })
})

describe('系统状态', () => {
  it('备份摘要：读不到是未知、不是没有；多个问题一起列', () => {
    expect(backupSummary({ dir: '/x', readable: false, message: '读不到' })).toEqual({ state: 'unknown', meta: '读不到备份目录' })
    expect(backupSummary({ dir: '/x', readable: true, count: 0, stale: true, recent: [] })).toEqual({ state: 'warn', meta: '还没有备份' })
    expect(backupSummary(STATUS_BASE.backup)).toEqual({ state: 'ok', meta: '最近一份 5 小时前' })
    expect(backupSummary({ ...STATUS_BASE.backup, stale: true, identity_configured: false, offsite_configured: true, offsite_problem: '异地备份连续 4 天没传成', missing_checksum: 2 }).meta).toBe(
      '过期 · 未配解密私钥 · 异地备份出了问题 · 2 份缺校验',
    )
    // 异地是可选的：没配不算问题
    expect(backupSummary({ ...STATUS_BASE.backup, offsite_configured: false })).toEqual({ state: 'ok', meta: '最近一份 5 小时前' })
    expect(backupSummary({ ...STATUS_BASE.backup, latest_age_hours: 72 }).meta).toBe('最近一份 3 天前')
  })

  it('备份摘要：缺封条的单独说出来；有文件却没有能恢复的一份，不说「还没有」', () => {
    expect(backupSummary({ ...STATUS_BASE.backup, missing_seal: 1 })).toEqual({ state: 'warn', meta: '1 份缺封条' })
    expect(backupSummary({ ...STATUS_BASE.backup, missing_checksum: 1, missing_seal: 2 }).meta).toBe('1 份缺校验 · 2 份缺封条')
    const none = { dir: '/x', readable: true, count: 3, stale: true, missing_seal: 3, recent: [] }
    expect(backupSummary(none)).toEqual({ state: 'warn', meta: '3 份都恢复不了（缺封条或校验）' })
  })

  it('行来自 components，备份行排最后、8 行与排序（attention 在前）', () => {
    const view = systemView(STATUS_BASE)
    expect(view.rows).toHaveLength(2)
    expect(view.rows.map((r) => r.key)).toEqual(['postgres', 'backup'])
    expect(view.rows[0]).toMatchObject({ key: 'postgres', tone: 'ok', why: '正常', metric: '3 ms · 23/200 连接' })
    expect(view.rows[1]).toMatchObject({ key: 'backup', tone: 'ok', why: '正常', metric: '5 小时前', action: { kind: 'backup' } })
    expect(view).toMatchObject({ label: '全部正常', tone: 'neutral', attention: 0 })
  })

  it('attention / label / tone / action / why / metric：node_fabric、mail、backup 三项 warn', () => {
    const status: SystemStatus = {
      ...STATUS_BASE,
      backup: { ...STATUS_BASE.backup, offsite_configured: false, missing_checksum: 1 },
      state: 'degraded',
      components: [
        { key: 'backup', state: 'warn', metrics: { latest_age_hours: 5, stale: false, identity_configured: true, offsite_configured: false }, message: '1 份缺校验' },
        { key: 'postgres', state: 'ok', latency_ms: 3.2, metrics: { size_bytes: 1024 ** 3, connections: 23, max_connections: 200 } },
        { key: 'redis', state: 'ok', latency_ms: 0.4, metrics: {} },
        { key: 'node_fabric', state: 'warn', metrics: { total: 44, online: 41, config_lagging: 2 } },
        { key: 'payment_callbacks', state: 'ok', metrics: { pending: 0 } },
        { key: 'mail', state: 'down', metrics: { queued: 214, retrying: 21, failed_total: 9 } },
        { key: 'telegram', state: 'ok', metrics: { queued: 48, retrying: 0, failed_total: 0 } },
        { key: 'sse', state: 'unknown', metrics: { connections: 38 } },
      ],
    }
    const view = systemView(status)
    expect(view.rows).toHaveLength(8)
    expect(view.attention).toBe(4)
    expect(view).toMatchObject({ label: '4 项需要关注', tone: 'warn' })

    const attentionKeys = view.rows.filter((r) => r.attention).map((r) => r.key)
    expect(attentionKeys).toEqual(['node_fabric', 'mail', 'sse', 'backup'])
    // 备份行排在所属组（要关注）的最后，后面才是正常的组件
    expect(view.rows.map((r) => r.key).indexOf('backup')).toBe(3)

    expect(view.rows.find((r) => r.key === 'node_fabric')).toMatchObject({
      tone: 'warn',
      why: '3 个节点离线 · 2 个节点配置未同步',
      metric: '41/44 在线',
      action: { kind: 'go', target: { module: 'nodes', tab: 'nodes', query: { f: 'offline' } } },
    })
    expect(view.rows.find((r) => r.key === 'mail')).toMatchObject({
      tone: 'bad',
      why: '9 封失败',
      metric: '214 排队',
      action: { kind: 'go', target: { module: 'system', tab: 'notify' } },
    })
    expect(view.rows.find((r) => r.key === 'backup')).toMatchObject({
      tone: 'warn',
      why: '1 份缺校验',
      metric: '5 小时前',
      action: { kind: 'backup' },
    })
    expect(view.rows.find((r) => r.key === 'postgres')!.action).toBeUndefined()
  })

  it('全部 ok 时「全部正常」', () => {
    const status: SystemStatus = { ...STATUS_BASE, components: ALL_OK_COMPONENTS }
    const view = systemView(status)
    expect(view.rows).toHaveLength(8)
    expect(view.attention).toBe(0)
    expect(view.label).toBe('全部正常')
    expect(view.tone).toBe('neutral')
    expect(view.rows.every((r) => r.why === '正常')).toBe(true)
    expect(view.rows.map((r) => r.key).at(-1)).toBe('backup')
  })

  it('node_fabric 调度：无离线时去 nodes 列表且不带 query；有离线时文案说明且带 f=offline 筛选', () => {
    const laggingOnly: SystemStatus = {
      ...STATUS_BASE,
      state: 'degraded',
      components: [
        { key: 'node_fabric', state: 'warn', metrics: { total: 44, online: 44, config_lagging: 2 } },
        { key: 'backup', state: 'ok', metrics: { latest_age_hours: 5, stale: false, identity_configured: true, offsite_configured: true } },
      ],
    }
    const lagging = systemView(laggingOnly).rows.find((r) => r.key === 'node_fabric')!
    expect(lagging.why).toBe('2 个节点配置未同步')
    // toEqual：没有离线时 target 不带 query
    expect(lagging.action).toEqual({ kind: 'go', target: { module: 'nodes', tab: 'nodes' } })

    const offlineOnly: SystemStatus = {
      ...STATUS_BASE,
      state: 'degraded',
      components: [
        { key: 'node_fabric', state: 'warn', metrics: { total: 44, online: 40, config_lagging: 0 } },
        { key: 'backup', state: 'ok', metrics: { latest_age_hours: 5, stale: false, identity_configured: true, offsite_configured: true } },
      ],
    }
    const viewOffline = systemView(offlineOnly)
    expect(viewOffline.rows.find((r) => r.key === 'node_fabric')).toMatchObject({
      why: '4 个节点离线',
      action: { kind: 'go', target: { module: 'nodes', tab: 'nodes', query: { f: 'offline' } } },
    })
    // 待办给了离线节点名就点名，名字比离线数少时写「等」
    expect(systemView(offlineOnly, ['新加坡 02', '东京 03']).rows.find((r) => r.key === 'node_fabric')!.why).toBe('4 个节点离线：新加坡 02、东京 03 等')
    const one: SystemStatus = { ...offlineOnly, components: [{ key: 'node_fabric', state: 'warn', metrics: { total: 7, online: 6, config_lagging: 0 } }, offlineOnly.components[1]!] }
    expect(systemView(one, ['新加坡 02']).rows.find((r) => r.key === 'node_fabric')!.why).toBe('1 个节点离线：新加坡 02')
  })
})

describe('schema 守住契约形状', () => {
  it('系统状态：后端读不到备份目录时只有 dir / readable / message', () => {
    const components = [
      { key: 'postgres', state: 'down', metrics: {}, message: '数据库不可达' },
      { key: 'backup', state: 'unknown', metrics: {}, message: '读不到' },
    ]
    const res = systemStatusSchema.safeParse({
      backup: { dir: '/x', readable: false, message: '读不到' },
      database: { error: '读取数据库状态失败' },
      state: 'degraded',
      components,
    })
    expect(res.success).toBe(true)
    expect(systemStatusSchema.safeParse({ backup: { dir: '/x', readable: false }, database: { error: 'x' } }).success).toBe(false)
  })
})

describe('修订 R52：down / unknown 时 metrics 字段可缺', () => {
  it('schema 放行缺字段与空 metrics，界面缺失处显示 —', () => {
    const raw = {
      ...STATUS_BASE,
      state: 'degraded',
      components: [
        { key: 'postgres', state: 'down', metrics: {} },
        { key: 'node_fabric', state: 'unknown', metrics: { total: 44 } },
        { key: 'mail', state: 'down', metrics: { failed_total: 3 } },
        { key: 'sse', state: 'unknown', latency_ms: 2, metrics: {} },
        { key: 'backup', state: 'unknown', metrics: {} },
      ],
    }
    const parsed = systemStatusSchema.safeParse(raw)
    expect(parsed.success).toBe(true)
    const view = systemView(parsed.data!)
    expect(view.rows.map((r) => [r.key, r.metric])).toEqual([
      ['postgres', '—'],
      ['node_fabric', '—/44 在线'],
      ['mail', '— 排队'],
      ['sse', '2 ms'],
      ['backup', '5 小时前'],
    ])
  })

  it('数据库状态读失败而 SELECT 1 成功：postgres ok，三项指标是 null（system_components.go 照抄 database 段）', () => {
    const raw = {
      ...STATUS_BASE,
      database: { error: '读取数据库状态失败' },
      components: [{ key: 'postgres', state: 'ok', latency_ms: 1, metrics: { size_bytes: null, connections: null, max_connections: null } }],
    }
    const parsed = systemStatusSchema.safeParse(raw)
    expect(parsed.success).toBe(true)
    expect(systemView(parsed.data!).rows.find((r) => r.key === 'postgres')?.metric).toBe('1 ms · —/— 连接')
  })
})

describe('node_access 行', () => {
  it('有问题时算 attention、指标写台数；没问题时全部正常', () => {
    const bad: SystemStatus = {
      ...STATUS_BASE,
      components: [{ key: 'node_access', state: 'warn', metrics: { stale: 1, lossy: 2 }, message: '节点访问留证需要关注（很久没上报：甲机）' }],
    }
    const row = systemView(bad).rows.find((r) => r.key === 'node_access')
    expect(row).toMatchObject({ name: '节点访问留证', tone: 'warn', attention: true, metric: '3 台需关注' })
    const ok: SystemStatus = { ...STATUS_BASE, components: [{ key: 'node_access', state: 'ok', metrics: { stale: 0, lossy: 0 } }] }
    expect(systemView(ok).rows.find((r) => r.key === 'node_access')).toMatchObject({ tone: 'ok', attention: false, metric: '全部正常' })
  })
})

describe('任务队列、通知等待、域名解析（11-10 系统健康补缺）', () => {
  const row = (components: SystemStatus['components'], key: string) => systemView({ ...STATUS_BASE, components }).rows.find((r) => r.key === key)

  it('任务队列：没有 worker 直说；积压与最老等待（满一分钟才写）', () => {
    expect(row([{ key: 'task_queues', state: 'down', metrics: { workers: 0, pending: 9 }, message: '没有在运行的 worker' }], 'task_queues')).toMatchObject({
      name: '任务队列',
      tone: 'bad',
      why: '没有在运行的 worker',
      metric: '没有 worker',
    })
    expect(row([{ key: 'task_queues', state: 'ok', metrics: { workers: 1, pending: 3, oldest_wait_seconds: 59 } }], 'task_queues')?.metric).toBe('3 积压')
    expect(row([{ key: 'task_queues', state: 'warn', metrics: { workers: 1, pending: 40, oldest_wait_seconds: 400 } }], 'task_queues')?.metric).toBe('40 积压 · 最老 6 分钟')
  })

  it('邮件：有排队写最老等待，没排队写送达 p95，都没有只写排队', () => {
    expect(row([{ key: 'mail', state: 'warn', metrics: { queued: 5, oldest_wait_minutes: 31, sent_p95_seconds: 8 } }], 'mail')?.metric).toBe('5 排队 · 最老 31 分钟')
    expect(row([{ key: 'mail', state: 'ok', metrics: { queued: 0, oldest_wait_minutes: null, sent_p95_seconds: 8 } }], 'mail')?.metric).toBe('0 排队 · p95 8 秒')
    expect(row([{ key: 'telegram', state: 'ok', metrics: { queued: 0, oldest_wait_minutes: 0, sent_p95_seconds: 150 } }], 'telegram')?.metric).toBe('0 排队 · p95 3 分钟')
    expect(row([{ key: 'telegram', state: 'ok', metrics: { queued: 2, oldest_wait_minutes: null, sent_p95_seconds: null } }], 'telegram')?.metric).toBe('2 排队')
  })

  it('schema：任务队列、逐域名解析、通知的 null 都放行；域名行缺字段拒绝', () => {
    const ok = {
      ...STATUS_BASE,
      components: [
        { key: 'task_queues', state: 'ok', metrics: { workers: 1, pending: 0, active: 0, retry: 0, archived: 0, failed_today: 0, oldest_wait_seconds: 0 } },
        {
          key: 'mail',
          state: 'ok',
          metrics: { queued: 0, retrying: 0, failed_total: 0, failed_24h: 0, sent_24h: 0, oldest_wait_minutes: null, sent_p50_seconds: null, sent_p95_seconds: null },
        },
        {
          key: 'tls_certs',
          state: 'down',
          metrics: { domains: 1, hosts: [{ host: 'a.example.test', addresses: [], days_left: null, error: '解析不到' }] },
          message: '域名解析不到：a.example.test',
        },
      ],
    }
    const parsed = systemStatusSchema.safeParse(ok)
    expect(parsed.success).toBe(true)
    const bad = { ...STATUS_BASE, components: [{ key: 'tls_certs', state: 'ok', metrics: { hosts: [{ host: 'a.example.test' }] } }] }
    expect(systemStatusSchema.safeParse(bad).success).toBe(false)
    if (parsed.success) {
      expect(row(parsed.data.components, 'tls_certs')).toMatchObject({ name: '域名与证书', tone: 'bad', why: '域名解析不到：a.example.test' })
    }
  })
})

describe('geo_db 行', () => {
  it('库太旧时 attention，指标写最旧天数；没加载任何库时状态未知', () => {
    const dbs = [{ name: 'ip2region IPv4 库', built_on: '2026-07-01', days_old: 133 }]
    const old: SystemStatus = {
      ...STATUS_BASE,
      components: [{ key: 'geo_db', state: 'warn', metrics: { oldest_days: 133, dbs }, message: 'IP 库超过 90 天没更新：ip2region IPv4 库（133 天）' }],
    }
    expect(systemView(old).rows.find((r) => r.key === 'geo_db')).toMatchObject({ name: 'IP 归属地库', tone: 'warn', attention: true, metric: '最旧 133 天' })
    const none: SystemStatus = { ...STATUS_BASE, components: [{ key: 'geo_db', state: 'unknown', metrics: {}, message: '没有加载任何 IP 库，归属地留空' }] }
    expect(systemView(none).rows.find((r) => r.key === 'geo_db')).toMatchObject({ metric: '—' })
  })
})

describe('payment_channels 行', () => {
  it('有渠道连不上时 attention、指标写几个连不上、点进支付渠道页；没有在线渠道与没测过各有说法', () => {
    const results = [
      { code: 'a', name: '甲', ok: true, reason: '', latency_ms: 120 },
      { code: 'b', name: '乙', ok: false, reason: '渠道在规定时间内没有应答', latency_ms: 10000 },
    ]
    const bad: SystemStatus = {
      ...STATUS_BASE,
      components: [{ key: 'payment_channels', state: 'down', metrics: { providers: 2, failed: 1, last_run_minutes: 3, results }, message: '支付渠道连不通（连续两次）：乙（渠道在规定时间内没有应答）' }],
    }
    expect(systemStatusSchema.parse(bad)).toEqual(bad)
    expect(systemView(bad).rows.find((r) => r.key === 'payment_channels')).toMatchObject({
      name: '支付渠道连通',
      tone: 'bad',
      attention: true,
      why: '支付渠道连不通（连续两次）：乙（渠道在规定时间内没有应答）',
      metric: '1/2 连不上',
      action: { kind: 'go', target: { module: 'payment', tab: 'providers' } },
    })
    const none: SystemStatus = { ...STATUS_BASE, components: [{ key: 'payment_channels', state: 'ok', metrics: { providers: 0, failed: 0, last_run_minutes: 1, results: [] } }] }
    expect(systemView(none).rows.find((r) => r.key === 'payment_channels')).toMatchObject({ tone: 'ok', metric: '没有在线渠道' })
    const pending: SystemStatus = { ...STATUS_BASE, components: [{ key: 'payment_channels', state: 'unknown', metrics: {}, message: '还没有测过' }] }
    expect(systemView(pending).rows.find((r) => r.key === 'payment_channels')).toMatchObject({ tone: 'off', metric: '—' })
  })
})

describe('business_activity 行', () => {
  it('成交空档不可用时 attention、指标写上一笔几小时前；还没有成交为 —', () => {
    const metrics = { paid_14d: 120, paid_last_hours: 13, signups_6h: 20, signups_typical: 22, pulls_6h: 900, pulls_typical: 1000 }
    const bad: SystemStatus = {
      ...STATUS_BASE,
      components: [{ key: 'business_activity', state: 'down', metrics, message: '在线支付已经 13 小时没有成交（近 14 天最长空档 8 小时），检查支付渠道能不能付款、回调有没有到' }],
    }
    expect(systemStatusSchema.parse(bad)).toEqual(bad)
    expect(systemView(bad).rows.find((r) => r.key === 'business_activity')).toMatchObject({ name: '业务指标', tone: 'bad', attention: true, metric: '上一笔成交 13 小时前' })
    const fresh: SystemStatus = { ...STATUS_BASE, components: [{ key: 'business_activity', state: 'ok', metrics: { ...metrics, paid_last_hours: 0 } }] }
    expect(systemView(fresh).rows.find((r) => r.key === 'business_activity')).toMatchObject({ tone: 'ok', metric: '1 小时内有成交' })
    const never: SystemStatus = { ...STATUS_BASE, components: [{ key: 'business_activity', state: 'ok', metrics: { ...metrics, paid_14d: 0, paid_last_hours: null } }] }
    expect(systemView(never).rows.find((r) => r.key === 'business_activity')).toMatchObject({ metric: '—' })
  })
})

describe('系统状态缺省只列要关注的项（12-06 减法）', () => {
  it('全部正常时 shown 为空，rows 仍是全部', () => {
    const view = systemView(STATUS_BASE)
    expect(view.shown).toEqual([])
    expect(view.rows.length).toBeGreaterThan(0)
  })
})

describe('页脚的版本与提交', () => {
  it('提交取前 7 位，完整提交放进 title；拿不到的写未记录，都没有不显示', () => {
    expect(buildLabel({ version: 'v2026.12.18', commit: 'dd53952b3ae6a6e35794c8f3a5979486fa6852fd' })).toEqual({
      text: 'v2026.12.18 · dd53952',
      title: '构建提交 dd53952b3ae6a6e35794c8f3a5979486fa6852fd',
    })
    expect(buildLabel({ version: '', commit: 'abcdef0123' })?.text).toBe('版本未记录 · abcdef0')
    expect(buildLabel({ version: '', commit: '' })).toBeNull()
    expect(buildLabel(undefined)).toBeNull()
  })
})
