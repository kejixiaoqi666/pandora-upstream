import { describe, expect, it } from 'vitest'
import type { TaskItem } from '../../tasks'
import { overviewSchema, type Overview } from './queries'
import {
  asOfText,
  formatDuration,
  greeting,
  certProblem,
  integrityLabel,
  integrityProblem,
  reportingChecks,
  kpiTiles,
  percentChange,
  targetPath,
  todoBoard,
} from './logic'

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

describe('格式化', () => {
  it('percentChange', () => {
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
  it('undefined → 四格 0、没有待处理的事', () => {
    const board = todoBoard(undefined)
    expect(board.cards).toHaveLength(4)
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

  it('只放有人在等的事：证书与巡检不出现；分销申请在；紧急的排前面，同级保持原顺序', () => {
    const at = '2026-12-24T08:00:00Z'
    const board = todoBoard([
      { kind: 'withdrawals_pending', count: 2, amount: 100 },
      { kind: 'reseller_applications', count: 3 },
      { kind: 'node_certs', count: 1, failing: 1, expiring: 0, sample: [] },
      { kind: 'integrity', checks: [{ code: 'ledger_drift', count: 2, checked_at: at, failing_since: null, acked_at: null }] },
      { kind: 'tickets_open', count: 1, high_priority: 0, oldest_wait_seconds: 60 },
    ])
    expect(board.shown.map((c) => [c.key, c.count])).toEqual([
      ['tickets_open', 1],
      ['withdrawals_pending', 2],
      ['reseller_applications', 3],
    ])
    expect(board.shown[2]!.target).toEqual({ module: 'reseller', tab: 'applications' })
  })

  it('integrity：全为 0 不算问题；有违例算紧急、列中文名', () => {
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
    expect(integrityProblem([...base, clean])).toBeNull()
    expect(integrityProblem(base)).toBeNull()

    const failing: TaskItem = {
      kind: 'integrity',
      checks: [
        { code: 'order_paid_unfulfilled', count: 1, checked_at: at, failing_since: null, acked_at: null },
        { code: 'ledger_drift', count: 2, checked_at: at, failing_since: null, acked_at: null },
        { code: 'giftcard_redemption_mismatch', count: 0, checked_at: at, failing_since: null, acked_at: null },
      ],
    }
    expect(integrityProblem([...base, failing])).toEqual({
      count: 2,
      meta: '账本漂移 2 · 已付订单没落地 1',
      hot: true,
      target: { module: 'billing', tab: null },
    })
  })

  it('integrity：已确认的项不算问题，全确认时为空；巡检明细照样列出', () => {
    const at = '2026-11-14T08:00:00Z'
    const item: TaskItem = {
      kind: 'integrity',
      checks: [
        { code: 'server_offline_long', count: 2, checked_at: at, failing_since: at, acked_at: at },
        { code: 'plan_name_traffic_mismatch', count: 5, checked_at: at, failing_since: at, acked_at: null },
        { code: 'ledger_drift', count: 0, checked_at: at, failing_since: null, acked_at: null },
      ],
    }
    const card = integrityProblem([item])
    expect(card).toMatchObject({ count: 1, meta: '套餐名里的流量与额度不符 5', target: { module: 'plans', tab: null } })
    expect(reportingChecks(item).map((c) => c.code)).toEqual(['server_offline_long', 'plan_name_traffic_mismatch'])

    const allAcked: TaskItem = { ...item, checks: item.checks.map((c) => ({ ...c, acked_at: c.count > 0 ? at : null })) }
    expect(integrityProblem([allAcked])).toBeNull()
    expect(reportingChecks(allAcked)).toHaveLength(2)
  })

  it('integrity：超过两项写「等 N 项」，去处跟第一项走，不认识的代号原样显示、排最后', () => {
    const at = '2026-10-20T08:00:00Z'
    const problem = integrityProblem([
      {
        kind: 'integrity',
        checks: [
          { code: 'future_check', count: 4, checked_at: at, failing_since: null, acked_at: null },
          { code: 'subscription_expire_overdue', count: 1, checked_at: at, failing_since: null, acked_at: null },
          { code: 'commission_unpaid_order', count: 2, checked_at: at, failing_since: null, acked_at: null },
        ],
      },
    ])
    expect(problem).toMatchObject({
      count: 3,
      meta: '佣金挂在没付的订单上 2 · 订阅到期没停 1 等 3 项',
      target: { module: 'payment', tab: 'review' },
    })
    expect(integrityLabel('future_check')).toBe('future_check')
    expect(integrityLabel('payment_unsettled')).toBe('收款了订单却没付')
  })

  it('integrity：批 3 的三项只报警检查有中文名与去处，排在原九项之后', () => {
    const at = '2026-11-12T08:00:00Z'
    const problem = integrityProblem([
      {
        kind: 'integrity',
        checks: [
          { code: 'plan_name_traffic_mismatch', count: 2, checked_at: at, failing_since: null, acked_at: null },
          { code: 'subscription_no_serving_node', count: 9, checked_at: at, failing_since: null, acked_at: null },
          { code: 'node_retired_runtime', count: 1, checked_at: at, failing_since: null, acked_at: null },
        ],
      },
    ], at)
    expect(problem).toMatchObject({
      count: 3,
      meta: '已退役节点还有运行状态 1 · 有效订阅的线路里没有可服务节点 9 等 3 项',
      target: { module: 'nodes', tab: 'nodes' },
    })
    expect(integrityLabel('plan_name_traffic_mismatch')).toBe('套餐名里的流量与额度不符')
  })

  it('integrity：某项超过 2 小时没更新也算紧急（巡检没在跑），时间按接口的 as_of 算', () => {
    const fresh = '2026-10-20T08:00:00Z'
    const old = '2026-10-20T05:59:00Z'
    const item: TaskItem = {
      kind: 'integrity',
      checks: [
        { code: 'ledger_drift', count: 0, checked_at: old, failing_since: null, acked_at: null },
        { code: 'payment_unsettled', count: 0, checked_at: fresh, failing_since: null, acked_at: null },
      ],
    }
    const problem = integrityProblem([item], fresh)
    expect(problem).toMatchObject({
      count: 1,
      meta: '巡检没在跑：1 项超过 2 小时没更新',
      hot: true,
      target: { module: 'billing', tab: null },
    })
    // 不到 2 小时、没给 as_of：都不算
    expect(integrityProblem([item], '2026-10-20T07:58:00Z')).toBeNull()
    expect(integrityProblem([item])).toBeNull()

    // 既有违例又有没更新的：分开写，数字是出问题的项数
    const both: TaskItem = {
      kind: 'integrity',
      checks: [
        { code: 'ledger_drift', count: 2, checked_at: old, failing_since: null, acked_at: null },
        { code: 'payment_unsettled', count: 1, checked_at: fresh, failing_since: null, acked_at: null },
      ],
    }
    expect(integrityProblem([both], fresh)).toMatchObject({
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
    expect(todoBoard(items).shown).toEqual([])
  })

  it('数字为 0 的行不列，全是 0 时一行都没有（页面写「都处理完了」）', () => {
    expect(todoBoard([{ kind: 'withdrawals_pending', count: 0, amount: 0 }, { kind: 'reseller_applications', count: 0 }]).shown).toEqual([])
  })
})

describe('certProblem', () => {
  const sample = [{ id: 'n1', name: 'JP-TYO-03' }, { id: 'n2', name: 'US-LAX-01' }]
  const certs = (over: Partial<Extract<TaskItem, { kind: 'node_certs' }>>) => certProblem([{ kind: 'node_certs', count: 3, failing: 1, expiring: 2, sample, ...over }])

  it('没有异常为空；申请失败算紧急，只是快到期不算', () => {
    expect(certs({ count: 0, failing: 0, expiring: 0, sample: [] })).toBeNull()
    expect(certProblem(undefined)).toBeNull()
    expect(certs({})).toEqual({ count: 3, meta: '申请失败 1 个 · 快到期 2 个 · 如 JP-TYO-03、US-LAX-01', hot: true, target: { module: 'nodes', tab: 'nodes', query: { f: 'cert' } } })
    expect(certs({ count: 2, failing: 0 })).toMatchObject({ hot: false })
  })

  it('只有一个且知道是谁时直接打开那个节点，否则去证书筛选', () => {
    const one = { count: 1, failing: 1, expiring: 0 }
    expect(certs({ ...one, sample: [{ id: 'n9', name: '香港 02' }] })).toMatchObject({ meta: '申请失败 1 个 · 香港 02', target: { module: 'nodes', tab: 'nodes', id: 'n9' } })
    expect(certs({ ...one, sample: [] })).toMatchObject({ target: { module: 'nodes', tab: 'nodes', query: { f: 'cert' } } })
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
    expect(asOfText(new Date(2026, 9, 16, 9, 5))).toBe('数据截至 09:05')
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
})
