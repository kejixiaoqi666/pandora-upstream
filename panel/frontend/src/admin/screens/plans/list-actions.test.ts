import { describe, expect, it } from 'vitest'
import type { PlanDetail, PlanRow, PriceRow } from './queries'
import {
  canMove,
  copyForm,
  flippedSalesBody,
  movedOrder,
  primaryFlag,
  priceSummary,
  rowFlags,
  rowMenu,
  switchView,
  filterPlans,
  hiddenRetiredCount,
  sortPlans,
  isKindFilter,
  isStatusFilter,
  kindCounts,
  planListView,
} from './list-actions'
import { planRow } from './testing'

const GiB = 1024 ** 3

const price = (over: Partial<PriceRow> = {}): PriceRow => ({
  id: 'p1',
  billing_interval: 'month',
  interval_count: 1,
  unit_amount: 2500,
  validity_days: null,
  status: 'active',
  created_at: '2026-01-02T12:00:00',
  ...over,
})

const row = (over: Partial<PlanRow> = {}): PlanRow => ({
  id: 'plan-1',
  row_version: 7,
  code: 'standard',
  name: '标准版',
  description: '日常浏览与流媒体',
  kind: 'subscription',
  traffic_reset: 'cycle',
  status: 'active',
  visibility: 'public',
  recommended: false,
  allow_new_purchase: true,
  allow_renewal: true,
  prices: [price()],
  traffic_bytes: 200 * GiB,
  max_devices: 3,
  max_conns: 64,
  throttle_kbps: null,
  version: 2,
  draft_version: null,
  draft_version_id: null,
  pool_ids: ['a', 'b', 'c'],
  reset: { price: 1000, limit: 2 },
  boosts: [],
  active_subscriptions: 13,
  node_count: 4,
  ...over,
})

const detail = (over: Partial<PlanDetail> = {}): PlanDetail => ({
  ...row(),
  visible_group_ids: [],
  allow_upgrade: true,
  versions: [],
  ...over,
})

describe('priceSummary', () => {
  it('订阅套餐：主价取最短周期，后面「共 N 档」，重置包只在悬停里', () => {
    const r = row({
      prices: [
        price({ id: 'y', billing_interval: 'year', interval_count: 1, unit_amount: 25000 }),
        price({ id: 'm', unit_amount: 2500 }),
        price({ id: 'q', interval_count: 3, unit_amount: 7000 }),
        price({ id: 'old', interval_count: 6, status: 'archived' }),
      ],
    })
    expect(priceSummary(r)).toEqual({ main: '月付 ¥25.00', more: '共 3 档', all: '月付 ¥25.00　季付 ¥70.00　年付 ¥250.00　重置包 ¥10.00' })
  })

  it('一次性套餐写「一次性」；没定价写「未定价」且不带重置包', () => {
    expect(priceSummary(row({ kind: 'one_time', prices: [price({ billing_interval: 'one_time', unit_amount: 19900, validity_days: 365 })], reset: null }))).toEqual({ main: '一次性 ¥199.00', more: null, all: '一次性 ¥199.00' })
    expect(priceSummary(row({ prices: [] }))).toEqual({ main: '未定价', more: null, all: '未定价' })
  })
})

describe('rowFlags', () => {
  const labels = (over: Partial<PlanRow>) => rowFlags(row(over)).map((f) => f.label)
  it('正常在售、绑了有节点的权限组：一个标签都不写', () => {
    expect(labels({})).toEqual([])
  })
  it('草稿与「有改动待发布」只写一个；没绑权限组或组里没节点写「没有节点」', () => {
    expect(labels({ status: 'draft', draft_version: 1 })).toEqual(['草稿'])
    expect(labels({ status: 'draft', draft_version: null })).toEqual(['草稿'])
    expect(labels({ draft_version: 3 })).toEqual(['v3 待发布'])
    expect(labels({ pool_ids: [] })).toEqual(['没有节点'])
    expect(labels({ node_count: 0 })).toEqual(['没有节点'])
  })
  it('隐藏与推荐；警示排在前面', () => {
    const flags = rowFlags(row({ visibility: 'hidden', recommended: true, node_count: 0 }))
    expect(flags.map((f) => [f.label, f.tone])).toEqual([
      ['没有节点', 'warn'],
      ['隐藏', 'neutral'],
      ['推荐', 'neutral'],
    ])
    // 每个标签都有悬停说明，警示类写明去哪改
    expect(flags[0]!.hint).toContain('权限组')
    expect(flags[1]!.hint).toContain('销售')
    expect(labels({ visibility: 'group' })).toEqual([])
  })
})

describe('primaryFlag', () => {
  it('只留第一个标签，其余写进悬停提示', () => {
    const f = primaryFlag(rowFlags(row({ status: 'draft', node_count: 0 })))
    expect(f?.label).toBe('草稿')
    expect(f?.hint).toContain('没有节点：')
    expect(primaryFlag([])).toBeNull()
  })
})

describe('switchView', () => {
  it('在售订阅套餐两个开关都能点，值照库里的', () => {
    expect(switchView(row({ allow_new_purchase: false }), 'new')).toEqual({ checked: false, disabled: false, reason: null })
    expect(switchView(row(), 'renewal')).toEqual({ checked: true, disabled: false, reason: null })
  })
  it('一次性套餐没有续费开关；还没发布的灰着并说原因', () => {
    expect(switchView(row({ kind: 'one_time' }), 'renewal')).toBeNull()
    expect(switchView(row({ kind: 'one_time' }), 'new')?.disabled).toBe(false)
    expect(switchView(row({ status: 'draft' }), 'new')).toMatchObject({ disabled: true })
  })
})

describe('flippedSalesBody', () => {
  it('只翻转点的那一项，其余（可见范围、变更、推荐、行版本）原样带回', () => {
    const d = detail({ visibility: 'group', visible_group_ids: ['g1'], allow_upgrade: false, recommended: true, row_version: 9 })
    expect(flippedSalesBody(d, 'new')).toEqual({
      expected_row_version: 9,
      visibility: 'group',
      visible_group_ids: ['g1'],
      allow_new_purchase: false,
      allow_renewal: true,
      allow_upgrade: false,
      recommended: true,
    })
    expect(flippedSalesBody(d, 'renewal')).toMatchObject({ allow_new_purchase: true, allow_renewal: false })
  })
  it('一次性套餐的续费恒为 false', () => {
    expect(flippedSalesBody(detail({ kind: 'one_time', allow_renewal: false }), 'new')).toMatchObject({ allow_new_purchase: false, allow_renewal: false })
  })
})

describe('rowMenu', () => {
  it('菜单五项，没有归档，最后是删除', () => {
    expect(rowMenu().map((m) => m.key)).toEqual(['edit', 'copy', 'delete'])
  })
})

describe('copyForm', () => {
  it('订阅套餐：带上在售价格、额度、权限组与重置包，名字加「副本」，默认直接上架', () => {
    const f = copyForm(
      detail({
        prices: [price({ unit_amount: 2500 }), price({ id: 'y', billing_interval: 'year', unit_amount: 25000 }), price({ id: 'x', interval_count: 3, status: 'archived', unit_amount: 1 })],
        traffic_reset: 'month',
      }),
    )
    expect(f).toMatchObject({
      kind: 'subscription',
      trafficReset: 'month',
      name: '标准版 副本',
      description: '日常浏览与流媒体',
      gb: '200',
      devices: '3',
      conns: '64',
      poolIds: ['a', 'b', 'c'],
      resetOn: true,
      resetPrice: '10',
      resetLimit: '2',
      publish: true,
    })
    expect(f.tiers['month:1']).toBe('25')
    expect(f.tiers['year:1']).toBe('250')
    expect(f.tiers['month:3']).toBe('')
  })

  it('一次性套餐：金额与有效天数；不限流量与设备留空；永久有效天数留空', () => {
    const f = copyForm(
      detail({ kind: 'one_time', traffic_bytes: null, max_devices: null, reset: null, prices: [price({ billing_interval: 'one_time', unit_amount: 19900, validity_days: null })] }),
    )
    expect(f).toMatchObject({ kind: 'one_time', trafficReset: 'cycle', amount: '199', days: '', gb: '', devices: '', resetOn: false })
  })

  it('名字截到 120 个字', () => {
    expect([...copyForm(detail({ name: '字'.repeat(119) })).name]).toHaveLength(120)
  })
})

describe('movedOrder', () => {
  const all = ['a', 'b', 'c', 'd', 'e']
  it('全量可见时上移、下移各动一位', () => {
    expect(movedOrder(all, all, 'c', 'up')).toEqual(['a', 'c', 'b', 'd', 'e'])
    expect(movedOrder(all, all, 'c', 'down')).toEqual(['a', 'b', 'd', 'c', 'e'])
  })
  it('头不能再上移，尾不能再下移', () => {
    expect(movedOrder(all, all, 'a', 'up')).toBeNull()
    expect(movedOrder(all, all, 'e', 'down')).toBeNull()
  })
  it('筛选后按可见邻居算，被筛掉的留在原处', () => {
    // 只看 a、c、e：把 e 上移 = 排到 c 前面（b、d 不动相对位置）
    expect(movedOrder(all, ['a', 'c', 'e'], 'e', 'up')).toEqual(['a', 'b', 'e', 'c', 'd'])
    expect(movedOrder(all, ['a', 'c', 'e'], 'a', 'down')).toEqual(['b', 'c', 'a', 'd', 'e'])
  })
  it('不在可见列表里返回 null', () => {
    expect(movedOrder(all, ['a', 'b'], 'e', 'up')).toBeNull()
  })
})

describe('canMove', () => {
  // 表里的显示顺序：隐藏的套餐整体排在末尾
  const rows = [
    row({ id: 'a', visibility: 'public' }),
    row({ id: 'b', visibility: 'authenticated' }),
    row({ id: 'h1', visibility: 'hidden' }),
    row({ id: 'h2', visibility: 'hidden' }),
  ]
  it('组内相邻可以动', () => {
    expect(canMove(rows, 'a', 'down')).toBe(true)
    expect(canMove(rows, 'b', 'up')).toBe(true)
    expect(canMove(rows, 'h1', 'down')).toBe(true)
    expect(canMove(rows, 'h2', 'up')).toBe(true)
  })
  it('头尾不能动', () => {
    expect(canMove(rows, 'a', 'up')).toBe(false)
    expect(canMove(rows, 'h2', 'down')).toBe(false)
  })
  it('不能跨过隐藏组与可见组的交界', () => {
    expect(canMove(rows, 'b', 'down')).toBe(false)
    expect(canMove(rows, 'h1', 'up')).toBe(false)
  })
  it('不在表里不能动', () => {
    expect(canMove(rows, 'x', 'up')).toBe(false)
  })
})

// ---------------------------------------------------------------------------
// 列表
// ---------------------------------------------------------------------------
describe('list filters', () => {
  it('narrows filter values', () => {
    expect(isKindFilter('one_time')).toBe(true)
    expect(isKindFilter('nope')).toBe(false)
    expect(isStatusFilter('draft')).toBe(true)
    expect(isStatusFilter(null)).toBe(false)
  })

  it('filters by kind, status and query', () => {
    const rows = [
      planRow({ id: 'a', name: '标准 Standard', kind: 'subscription', status: 'active' }),
      planRow({ id: 'b', code: 'once-30', kind: 'one_time', status: 'draft' }),
    ]
    expect(filterPlans(rows, { kind: 'all', status: 'all', q: '' })).toHaveLength(2)
    expect(filterPlans(rows, { kind: 'one_time', status: 'all', q: '' }).map((r) => r.id)).toEqual(['b'])
    expect(filterPlans(rows, { kind: 'all', status: 'active', q: '' }).map((r) => r.id)).toEqual(['a'])
    expect(filterPlans(rows, { kind: 'all', status: 'all', q: 'standard' }).map((r) => r.id)).toEqual(['a'])
    expect(filterPlans(rows, { kind: 'all', status: 'all', q: 'ONCE' }).map((r) => r.id)).toEqual(['b'])
  })

  it('moves hidden plans to the end as one group', () => {
    const rows = [
      planRow({ id: 'hidden-a', visibility: 'hidden' }),
      planRow({ id: 'visible-a', visibility: 'public' }),
      planRow({ id: 'hidden-b', visibility: 'hidden' }),
      planRow({ id: 'visible-b', visibility: 'authenticated' }),
    ]
    expect(sortPlans(rows).map((r) => r.id)).toEqual(['visible-a', 'visible-b', 'hidden-a', 'hidden-b'])
  })


  it('counts kinds by status only', () => {
    const rows = [
      planRow({ id: 'a', kind: 'subscription', status: 'active' }),
      planRow({ id: 'b', kind: 'subscription', status: 'draft' }),
      planRow({ id: 'c', kind: 'one_time', status: 'active' }),
    ]
    expect(kindCounts(rows, 'active')).toEqual({ all: 2, subscription: 1, one_time: 1 })
    expect(kindCounts(rows, 'all')).toEqual({ all: 3, subscription: 2, one_time: 1 })
  })

  it('「在用」藏掉停售且没人用的：草稿、开着新购、有有效订阅任一即算在用', () => {
    const rows = [
      planRow({ id: 'sell', allow_new_purchase: true, active_subscriptions: 0 }),
      planRow({ id: 'users', allow_new_purchase: false, active_subscriptions: 2 }),
      planRow({ id: 'draft', status: 'draft', allow_new_purchase: false, active_subscriptions: 0 }),
      planRow({ id: 'dead', kind: 'one_time', allow_new_purchase: false, active_subscriptions: 0 }),
    ]
    expect(isStatusFilter('inuse')).toBe(true)
    expect(filterPlans(rows, { kind: 'all', status: 'inuse', q: '' }).map((r) => r.id)).toEqual(['sell', 'users', 'draft'])
    expect(kindCounts(rows, 'inuse')).toEqual({ all: 3, subscription: 3, one_time: 0 })
    expect(hiddenRetiredCount(rows, 'inuse')).toBe(1)
    expect(hiddenRetiredCount(rows, 'all')).toBe(0)
  })
})

describe('planListView', () => {
  it('额度一格：流量按周期 / 每月 / 总量写，设备数接在后面', () => {
    expect(planListView(planRow())).toEqual({ quota: '10.0 GB / 周期', devices: '3 台', subs: '12' })
    expect(planListView(planRow({ traffic_reset: 'month' })).quota).toBe('10.0 GB / 月')
    expect(planListView(planRow({ kind: 'one_time' })).quota).toBe('10.0 GB 总量')
  })

  it('不限流量、设备不限', () => {
    expect(planListView(planRow({ traffic_bytes: null, max_devices: null }))).toMatchObject({ quota: '不限流量', devices: '设备不限' })
  })
})
