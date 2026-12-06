import { describe, expect, it } from 'vitest'
import type { TaskItem } from '../../tasks'
import { nodeTrafficSchema, overviewSchema, type NodeTraffic, type Overview } from './api'
import {
  asOfText,
  formatDuration,
  formatPercent,
  greeting,
  integrityLabel,
  reportingChecks,
  kpiTiles,
  percentChange,
  QUICK_ACTIONS,
  targetPath,
  todoBoard,
} from './model'
import { resolveRoute } from '../../modules'

const REVENUE_ROW = {
  today: 1,
  yesterday: 1,
  last_7_days: 1,
  last_30_days: 1,
  total: 1,
  actual_today: 1,
  actual_7_days: 1,
  actual_30_days: 1,
  actual_total: 1,
  adjustment_today: 0,
  adjustment_7_days: 0,
  adjustment_30_days: 0,
  adjustment_total: 0,
  actual_yesterday: 1,
}

const OVERVIEW: Overview = {
  users: { total: 100, active: 80, today: 2, last_7_days: 10 },
  subscriptions: { active: 50, expiring_7_days: 3, expired: 5, new_7_days: 8 },
  revenue: REVENUE_ROW,
  orders: { paid_today: 4, pending: 1, failed_today: 0 },
  ledger_drift_accounts: 0,
  nodes: { total: 10, online: 9, online_users: 321 },
}

const TRAFFIC_24H: NodeTraffic = {
  range: '24h',
  snapshot_at: '2026-09-24T08:00:00.000000Z',
  from: '2026-09-23T08:00:00.000000Z',
  to: '2026-09-24T08:00:00.000000Z',
  basis: 'strict_raw_report_entries',
  items: [],
  totals: { reported_bytes: '1024000', attributed_bytes: '1024000', unattributed_bytes: '0' },
  ranking: { returned_bytes: '0', other_node_bytes: '0' },
  quality: { invalid_report_count: 0, invalid_entry_count: 0 },
}

describe('格式化', () => {
  it('formatPercent / percentChange', () => {
    expect(formatPercent(0.124)).toBe('+12.4%')
    expect(formatPercent(-0.031)).toBe('−3.1%')
    expect(formatPercent(0.0001)).toBe('0.0%')
    expect(percentChange(110, 100)).toBeCloseTo(0.1)
    expect(percentChange(50, 0)).toBeNull()
    expect(percentChange(-50, -100)).toBeCloseTo(0.5)
  })

  it('formatDuration', () => {
    expect(formatDuration(30)).toBe('不到 1 分钟')
    expect(formatDuration(26 * 60)).toBe('26 分钟')
    expect(formatDuration(3 * 3600 + 540)).toBe('3 小时')
    expect(formatDuration(50 * 3600)).toBe('2 天')
  })
})

describe('QUICK_ACTIONS', () => {
  it('每个入口的地址本身就是规范地址（不靠旧地址改写），key 不重复', () => {
    expect(new Set(QUICK_ACTIONS.map((a) => a.key)).size).toBe(QUICK_ACTIONS.length)
    for (const action of QUICK_ACTIONS) {
      const path = targetPath(action.target)
      expect(resolveRoute(path).canonical, action.key).toBe(path)
    }
  })

  it('8 个入口，凑满 4 列两行', () => {
    expect(QUICK_ACTIONS).toHaveLength(8)
  })
})

describe('greeting', () => {
  const me = { display_name: '林舟', email: 'lin@example.test' }

  it('下午好 + 周五日期', () => {
    expect(greeting(new Date(2026, 9, 16, 14, 32), me)).toEqual({ date: '10 月 16 日 周五', hello: '下午好，林舟' })
  })

  it('display_name 为 null 时叫管理员，不露邮箱前缀', () => {
    expect(greeting(new Date(2026, 9, 16, 14, 32), { display_name: null }).hello).toBe('下午好，管理员')
  })

  it('me 为 undefined 时只有时段词', () => {
    expect(greeting(new Date(2026, 9, 16, 14, 32), undefined).hello).toBe('下午好')
  })

  it('各时段问候', () => {
    expect(greeting(new Date(2026, 9, 16, 9, 0), me).hello).toBe('早上好，林舟')
    expect(greeting(new Date(2026, 9, 16, 12, 0), me).hello).toBe('中午好，林舟')
    expect(greeting(new Date(2026, 9, 16, 20, 0), me).hello).toBe('晚上好，林舟')
  })
})

describe('todoBoard', () => {
  it('undefined → 三格 0、没有待处理的事', () => {
    const board = todoBoard(undefined)
    expect(board.cards).toHaveLength(3)
    expect(board.cards.every((c) => c.count === 0)).toBe(true)
    expect(board.summary).toBe('没有待处理的事')
  })

  it('工单 + 提现 + 超时订单', () => {
    const items: TaskItem[] = [
      { kind: 'tickets_open', count: 7, high_priority: 2, oldest_wait_seconds: 10800 },
      { kind: 'withdrawals_pending', count: 3, amount: 128000 },
      { kind: 'orders_pending_stale', count: 2, threshold_seconds: 1800 },
    ]
    const board = todoBoard(items)
    expect(board.summary).toBe('3 项 · 1 项紧急')
    expect(board.cards[0]).toMatchObject({
      meta: '高优先级 2 个 · 最久等了 3 小时',
      hot: true,
    })
    expect(board.cards[1]).toMatchObject({ meta: '合计 ¥1,280.00' })
    expect(board.cards[2]).toMatchObject({
      meta: '超过 30 分钟没到账，可能是支付平台的到账通知没送到',
      // 落到「超时未支付」筛选，数目与这张卡相等（第 13 条）；不再是含刚下单的「待支付」
      target: { module: 'billing', tab: 'orders', query: { s: 'stale' } },
    })
  })

  it('integrity：全为 0 不出第四格；有违例出红卡、紧急数 +1、列中文名', () => {
    const base: TaskItem[] = [
      { kind: 'tickets_open', count: 1, high_priority: 0, oldest_wait_seconds: 60 },
      { kind: 'withdrawals_pending', count: 0, amount: 0 },
      { kind: 'orders_pending_stale', count: 0, threshold_seconds: 1800 },
    ]
    const at = '2026-10-20T08:00:00Z'
    const clean: TaskItem = {
      kind: 'integrity',
      checks: [
        { code: 'ledger_drift', count: 0, checked_at: at, failing_since: null, acked_at: null },
        { code: 'order_paid_unfulfilled', count: 0, checked_at: at, failing_since: null, acked_at: null },
      ],
    }
    expect(todoBoard([...base, clean]).cards).toHaveLength(3)
    expect(todoBoard(base).cards).toHaveLength(3)

    const failing: TaskItem = {
      kind: 'integrity',
      checks: [
        { code: 'order_paid_unfulfilled', count: 1, checked_at: at, failing_since: null, acked_at: null },
        { code: 'ledger_drift', count: 2, checked_at: at, failing_since: null, acked_at: null },
        { code: 'giftcard_redemption_mismatch', count: 0, checked_at: at, failing_since: null, acked_at: null },
      ],
    }
    const board = todoBoard([...base, failing])
    expect(board.cards).toHaveLength(4)
    expect(board.summary).toBe('2 项 · 2 项紧急')
    expect(board.cards[3]).toMatchObject({
      key: 'integrity',
      title: '数据巡检',
      count: 2,
      meta: '账本漂移 2 · 已付订单没落地 1',
      hot: true,
      target: { module: 'billing', tab: null },
    })
  })

  it('integrity：已确认的项不进要处理，全确认时不出格；巡检明细照样列出', () => {
    const at = '2026-11-14T08:00:00Z'
    const item: TaskItem = {
      kind: 'integrity',
      checks: [
        { code: 'server_offline_long', count: 2, checked_at: at, failing_since: at, acked_at: at },
        { code: 'plan_name_traffic_mismatch', count: 5, checked_at: at, failing_since: at, acked_at: null },
        { code: 'ledger_drift', count: 0, checked_at: at, failing_since: null, acked_at: null },
      ],
    }
    const card = todoBoard([item]).cards.find((c) => c.key === 'integrity')
    expect(card).toMatchObject({ count: 1, meta: '套餐名里的流量与额度不符 5', target: { module: 'plans', tab: null } })
    expect(reportingChecks(item).map((c) => c.code)).toEqual(['server_offline_long', 'plan_name_traffic_mismatch'])

    const allAcked: TaskItem = { ...item, checks: item.checks.map((c) => ({ ...c, acked_at: c.count > 0 ? at : null })) }
    expect(todoBoard([allAcked]).cards.find((c) => c.key === 'integrity')).toBeUndefined()
    expect(reportingChecks(allAcked)).toHaveLength(2)
  })

  it('integrity：超过两项写「等 N 项」，去处跟第一项走，不认识的代号原样显示、排最后', () => {
    const at = '2026-10-20T08:00:00Z'
    const board = todoBoard([
      {
        kind: 'integrity',
        checks: [
          { code: 'future_check', count: 4, checked_at: at, failing_since: null, acked_at: null },
          { code: 'subscription_expire_overdue', count: 1, checked_at: at, failing_since: null, acked_at: null },
          { code: 'commission_unpaid_order', count: 2, checked_at: at, failing_since: null, acked_at: null },
        ],
      },
    ])
    const card = board.cards.find((c) => c.key === 'integrity')
    expect(card).toMatchObject({
      count: 3,
      meta: '佣金挂在没付的订单上 2 · 订阅到期没停 1 等 3 项',
      target: { module: 'payment', tab: 'commission' },
    })
    expect(integrityLabel('future_check')).toBe('future_check')
    expect(integrityLabel('payment_unsettled')).toBe('收款了订单却没付')
  })

  it('integrity：批 3 的三项只报警检查有中文名与去处，排在原九项之后', () => {
    const at = '2026-11-12T08:00:00Z'
    const board = todoBoard([
      {
        kind: 'integrity',
        checks: [
          { code: 'plan_name_traffic_mismatch', count: 2, checked_at: at, failing_since: null, acked_at: null },
          { code: 'subscription_no_serving_node', count: 9, checked_at: at, failing_since: null, acked_at: null },
          { code: 'node_retired_runtime', count: 1, checked_at: at, failing_since: null, acked_at: null },
        ],
      },
    ], at)
    expect(board.cards.find((c) => c.key === 'integrity')).toMatchObject({
      count: 3,
      meta: '已退役节点还有运行状态 1 · 有效订阅的线路里没有可服务节点 9 等 3 项',
      target: { module: 'nodes', tab: 'nodes' },
    })
    expect(integrityLabel('plan_name_traffic_mismatch')).toBe('套餐名里的流量与额度不符')
  })

  it('integrity：某项超过 2 小时没更新也出红卡（巡检没在跑），时间按接口的 as_of 算', () => {
    const fresh = '2026-10-20T08:00:00Z'
    const old = '2026-10-20T05:59:00Z'
    const item: TaskItem = {
      kind: 'integrity',
      checks: [
        { code: 'ledger_drift', count: 0, checked_at: old, failing_since: null, acked_at: null },
        { code: 'payment_unsettled', count: 0, checked_at: fresh, failing_since: null, acked_at: null },
      ],
    }
    const board = todoBoard([item], fresh)
    expect(board.cards.find((c) => c.key === 'integrity')).toMatchObject({
      count: 1,
      meta: '巡检没在跑：1 项超过 2 小时没更新',
      hot: true,
      target: { module: 'billing', tab: null },
    })
    expect(board.summary).toBe('1 项 · 1 项紧急')
    // 不到 2 小时、没给 as_of：都不算
    expect(todoBoard([item], '2026-10-20T07:58:00Z').cards).toHaveLength(3)
    expect(todoBoard([item]).cards).toHaveLength(3)

    // 既有违例又有没更新的：分开写，数字是出问题的项数
    const both: TaskItem = {
      kind: 'integrity',
      checks: [
        { code: 'ledger_drift', count: 2, checked_at: old, failing_since: null, acked_at: null },
        { code: 'payment_unsettled', count: 1, checked_at: fresh, failing_since: null, acked_at: null },
      ],
    }
    expect(todoBoard([both], fresh).cards.find((c) => c.key === 'integrity')).toMatchObject({
      count: 2,
      meta: '账本漂移 2 · 收款了订单却没付 1 · 巡检没在跑：1 项超过 2 小时没更新',
    })
  })

  it('nodes_offline 与 notifications_backlog 不出卡', () => {
    const items: TaskItem[] = [
      { kind: 'tickets_open', count: 0, high_priority: 0, oldest_wait_seconds: null },
      { kind: 'withdrawals_pending', count: 0, amount: 0 },
      { kind: 'orders_pending_stale', count: 0, threshold_seconds: 1800 },
      { kind: 'nodes_offline', count: 5, sample: [{ id: 'n1', name: '节点' }], longest_offline_seconds: 100 },
      { kind: 'notifications_backlog', queued: 10, failed_total: 0, backlog_state: 'backlogged' },
    ]
    expect(todoBoard(items).cards.map((c) => c.key)).toEqual(['tickets_open', 'withdrawals_pending', 'orders_pending_stale'])
  })

  it('node_certs：count 为 0 不出卡；有违例时出卡、meta 与紧急摘要', () => {
    const zero: TaskItem[] = [
      { kind: 'tickets_open', count: 0, high_priority: 0, oldest_wait_seconds: null },
      { kind: 'withdrawals_pending', count: 0, amount: 0 },
      { kind: 'orders_pending_stale', count: 0, threshold_seconds: 1800 },
      { kind: 'node_certs', count: 0, failing: 0, expiring: 0, sample: [] },
    ]
    expect(todoBoard(zero).cards.map((c) => c.key)).toEqual(['tickets_open', 'withdrawals_pending', 'orders_pending_stale'])

    const certs: TaskItem = {
      kind: 'node_certs',
      count: 3,
      failing: 1,
      expiring: 2,
      sample: [{ id: 'n1', name: 'JP-TYO-03' }, { id: 'n2', name: 'US-LAX-01' }],
    }
    const base: TaskItem[] = [
      { kind: 'tickets_open', count: 0, high_priority: 0, oldest_wait_seconds: null },
      { kind: 'withdrawals_pending', count: 0, amount: 0 },
      { kind: 'orders_pending_stale', count: 0, threshold_seconds: 1800 },
      certs,
    ]
    const board = todoBoard(base)
    expect(board.cards.map((c) => c.key)).toEqual(['tickets_open', 'withdrawals_pending', 'orders_pending_stale', 'node_certs'])
    expect(board.cards.find((c) => c.key === 'node_certs')).toMatchObject({
      title: '证书异常',
      count: 3,
      meta: '申请失败 1 个 · 快到期 2 个 · 如 JP-TYO-03、US-LAX-01',
      hot: true,
      target: { module: 'nodes', tab: 'nodes', query: { f: 'cert' } },
    })
    expect(board.summary).toBe('1 项 · 1 项紧急')

    const noFail: TaskItem[] = [
      ...base.slice(0, -1),
      { kind: 'node_certs', count: 2, failing: 0, expiring: 2, sample: [{ id: 'n1', name: 'JP-TYO-03' }] },
    ]
    expect(todoBoard(noFail).cards.find((c) => c.key === 'node_certs')).toMatchObject({ hot: false })
    expect(todoBoard(noFail).summary).toBe('1 项')

    const single: TaskItem[] = [
      ...base.slice(0, -1),
      { kind: 'node_certs', count: 1, failing: 1, expiring: 0, sample: [{ id: 'n9', name: '香港 02' }] },
    ]
    expect(todoBoard(single).cards.find((c) => c.key === 'node_certs')).toMatchObject({
      meta: '申请失败 1 个 · 香港 02',
      target: { module: 'nodes', tab: 'nodes', id: 'n9' },
    })

    const singleNoSample: TaskItem[] = [
      ...base.slice(0, -1),
      { kind: 'node_certs', count: 1, failing: 1, expiring: 0, sample: [] },
    ]
    expect(todoBoard(singleNoSample).cards.find((c) => c.key === 'node_certs')).toMatchObject({
      target: { module: 'nodes', tab: 'nodes', query: { f: 'cert' } },
    })
  })
})

describe('targetPath', () => {
  it('拼接规范地址与可选的实体 id', () => {
    expect(targetPath({ module: 'nodes', tab: 'nodes', id: 'a b/c' })).toBe('/nodes/nodes/a%20b%2Fc')
    expect(targetPath({ module: 'nodes', tab: 'nodes' })).toBe('/nodes/nodes')
    expect(targetPath({ module: 'tickets', tab: null })).toBe('/tickets')
  })
})

describe('kpiTiles', () => {
  it('五格顺序、收入拆分与 compare', () => {
    const tiles = kpiTiles(OVERVIEW)
    expect(tiles.map((t) => t.key)).toEqual(['revenue', 'orders', 'signups', 'subs', 'online'])
    expect(tiles[0]).toMatchObject({ value: '¥0', cents: '.01', compare: { label: '昨天全天', value: '¥0.01' } })
    expect(tiles[1]).toMatchObject({ compare: { label: '待支付', value: '1' } })
    expect(tiles[2]).toMatchObject({ compare: { label: '近 7 天', value: '10' } })
    expect(tiles[3]).toMatchObject({ compare: { label: '7 天内到期', value: '3' } })
    expect(tiles[4]).toMatchObject({ value: '321', compare: { label: '节点在线', value: '9/10' } })
  })
})

describe('asOfText', () => {
  it('补零到两位', () => {
    expect(asOfText(new Date(2026, 9, 16, 9, 5))).toBe('截至 09:05')
  })
})

describe('schema 守住契约形状', () => {
  it('概览：Go 必回的字段齐全才过，缺 yesterday / new_7_days / nodes 判为不符', () => {
    const full = {
      users: { total: 1, active: 1, today: 0, last_7_days: 0 },
      subscriptions: { active: 1, expiring_7_days: 0, expired: 0, new_7_days: 0 },
      nodes: { total: 2, online: 1, online_users: 0 },
      revenue: REVENUE_ROW,
      orders: { paid_today: 0, pending: 0, failed_today: 0 },
      ledger_drift_accounts: 0,
    }
    expect(overviewSchema.safeParse(full).success).toBe(true)
    const without = <T extends object>(o: T, key: keyof T) => Object.fromEntries(Object.entries(o).filter(([k]) => k !== key))
    expect(overviewSchema.safeParse({ ...full, revenue: without(REVENUE_ROW, 'yesterday') }).success).toBe(false)
    expect(overviewSchema.safeParse({ ...full, subscriptions: { active: 1, expiring_7_days: 0, expired: 0 } }).success).toBe(false)
    expect(overviewSchema.safeParse(without(full, 'nodes')).success).toBe(false)
  })

  it('数字形态的字节判为不符约定', () => {
    const numeric = {
      ...TRAFFIC_24H,
      totals: { ...TRAFFIC_24H.totals, reported_bytes: 1010 },
    }
    expect(nodeTrafficSchema.safeParse(numeric).success).toBe(false)
  })
})
