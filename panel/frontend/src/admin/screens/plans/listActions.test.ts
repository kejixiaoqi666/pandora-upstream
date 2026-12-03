import { describe, expect, it } from 'vitest'
import type { PlanDetail, PlanRow, PriceRow } from './api'
import { canMove, copyForm, flippedSalesBody, lineLabel, movedOrder, pendingNote, priceSummary, rowMenu, switchView } from './listActions'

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
  it('订阅套餐：主价取最短周期，后面「共 N 档」，重置包另起一行，悬停是全部价格', () => {
    const r = row({
      prices: [
        price({ id: 'y', billing_interval: 'year', interval_count: 1, unit_amount: 25000 }),
        price({ id: 'm', unit_amount: 2500 }),
        price({ id: 'q', interval_count: 3, unit_amount: 7000 }),
        price({ id: 'old', interval_count: 6, status: 'archived' }),
      ],
    })
    expect(priceSummary(r)).toEqual({ main: '月付 ¥25.00', more: '共 3 档', reset: '重置包 ¥10.00', all: '月付 ¥25.00　季付 ¥70.00　年付 ¥250.00　重置包 ¥10.00' })
  })

  it('一次性套餐写「一次性」；没定价写「未定价」且不带重置包', () => {
    expect(priceSummary(row({ kind: 'one_time', prices: [price({ billing_interval: 'one_time', unit_amount: 19900, validity_days: 365 })], reset: null }))).toEqual({ main: '一次性 ¥199.00', more: null, reset: null, all: '一次性 ¥199.00' })
    expect(priceSummary(row({ prices: [] }))).toEqual({ main: '未定价', more: null, reset: null, all: '未定价' })
  })
})

describe('lineLabel', () => {
  const names = new Map([
    ['a', '香港优化'],
    ['b', '日本直连'],
  ])
  it('池名写成「低级 + 企业」时按成员去重列出，超过 4 个写「等 N 项」；其余写池名', () => {
    expect(lineLabel(row({ pool_ids: ['a'] }), names).text).toBe('香港优化')
    expect(lineLabel(row({ pool_ids: ['a', 'b'] }), names).text).toBe('全部权限组')
    expect(lineLabel(row({ pool_ids: ['a'] }), new Map([...names, ['b', '日本直连']])).text).toBe('香港优化')

    expect(lineLabel(row({ pool_ids: ['a', 'b', 'c'] }), names).text).toBe('香港优化、日本直连')
  })
  it('权限组名超过四个时只列前四个并写总数', () => {
    const many = new Map([
      ['p1', '低级'],
      ['p2', '企业'],
      ['p3', '高级'],
      ['p4', '软路由'],
      ['p5', '救济'],
      ['p6', '试用'],
    ])
    expect(lineLabel(row({ pool_ids: ['p1', 'p2'] }), many).text).toBe('低级、企业')
    expect(lineLabel(row({ pool_ids: ['p1', 'p2', 'p3', 'p4', 'p5'] }), many).text).toBe('低级、企业、高级、软路由 等 5 项')
  })
  it('池名没取到时退回个数；没绑权限组与没有可服务节点标警示，没有权限组一律警示', () => {
    expect(lineLabel(row({ pool_ids: ['x', 'y'] }), names).text).toBe('2 个权限组')
    expect(lineLabel(row({ pool_ids: [] }), names)).toEqual({ text: '未绑定', warn: true })
    expect(lineLabel(row({ pool_ids: ['a'], node_count: 0 }), names).warn).toBe(true)
  })
})

describe('switchView', () => {
  it('在售订阅套餐两个开关都能点，值照库里的', () => {
    expect(switchView(row({ allow_new_purchase: false }), 'new')).toEqual({ checked: false, disabled: false, reason: null })
    expect(switchView(row(), 'renewal')).toEqual({ checked: true, disabled: false, reason: null })
  })
  it('一次性套餐的续费、还没发布的灰着并说原因', () => {
    expect(switchView(row({ kind: 'one_time' }), 'renewal')).toMatchObject({ checked: false, disabled: true, reason: '一次性套餐不能续费' })
    expect(switchView(row({ kind: 'one_time' }), 'new').disabled).toBe(false)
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

describe('pendingNote 与 rowMenu', () => {
  it('有草稿给一句话：已上架写「有改动待发布」，还没上架写「还没上架」', () => {
    expect(pendingNote({ status: 'active', draft_version: 3 })).toBe('有改动待发布 v3')
    expect(pendingNote({ status: 'draft', draft_version: 1 })).toBe('还没上架，v1 待发布')
    expect(pendingNote({ status: 'active', draft_version: null })).toBeNull()
  })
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
