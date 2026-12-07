import { describe, expect, it } from 'vitest'
import {
  DETAIL_TABS,
  GiB,
  KIND_LABELS,
  TIERS,
  activePrices,
  activeTierPrice,
  basicFacts,
  bytesToGb,
  draftVersion,
  formatTraffic,
  isDetailTab,
  kbpsToMbps,
  planBanner,
  parseAmount,
  parseOptionalInt,
  periodLabel,
  planSubtitle,
  poolBindingWarning,
  throttleLabel,
  tierHint,
  tierOf,
  pickPool,
} from './logic'
import { STATUS_FILTER_OPTIONS } from './list-actions'
import { planDetail, price, version } from './testing'

// ---------------------------------------------------------------------------
// 常量与文案
// ---------------------------------------------------------------------------
describe('constants', () => {
  it('exposes kind labels', () => {
    expect(KIND_LABELS.subscription).toBe('订阅套餐')
    expect(KIND_LABELS.one_time).toBe('一次性套餐')
  })

  it('lists status filter options', () => {
    expect(STATUS_FILTER_OPTIONS.map((o) => o.value)).toEqual(['inuse', 'all', 'active', 'draft'])
  })

  it('keeps the four tiers in display order', () => {
    expect(TIERS.map((t) => t.key)).toEqual(['month:1', 'month:3', 'month:6', 'year:1', 'year:2', 'year:3'])
    expect(tierOf('month', 3)).toBe('month:3')
    expect(tierOf('year', 1)).toBe('year:1')
    expect(tierOf('one_time', 1)).toBeNull()
  })

  it('labels periods', () => {
    expect(periodLabel('one_time', 1)).toBe('一次性')
    expect(periodLabel('month', 1)).toBe('每月')
    expect(periodLabel('month', 3)).toBe('每季度')
    expect(periodLabel('month', 6)).toBe('每半年')
    expect(periodLabel('year', 1)).toBe('每年')
    expect(periodLabel('day', 1)).toBe('每天')
    expect(periodLabel('week', 2)).toBe('每 2 周')
    expect(periodLabel('month', 5)).toBe('每 5 个月')
    expect(periodLabel('quarter', 1)).toBe('每个季度')
  })
})

// ---------------------------------------------------------------------------
// 输入解析
// ---------------------------------------------------------------------------
describe('parsing', () => {
  it('parses amounts into cents', () => {
    expect(parseAmount('¥25.5')).toBe(2550)
    expect(parseAmount('0')).toBe(0)
    expect(parseAmount('-1')).toBeNull()
    expect(parseAmount('1.234')).toBeNull()
    expect(parseAmount('')).toBeNull()
  })

  it('parses optional ints', () => {
    expect(parseOptionalInt('  ', 100)).toBeNull()
    expect(parseOptionalInt('5', 100)).toBe(5)
    expect(parseOptionalInt('0', 100)).toBe('bad')
    expect(parseOptionalInt('101', 100)).toBe('bad')
    expect(parseOptionalInt('x', 100)).toBe('bad')
  })

  it('formats traffic and throttle', () => {
    expect(formatTraffic(null)).toBe('不限')
    expect(formatTraffic(2 * GiB)).toBe('2.00 GB')
    expect(kbpsToMbps(null)).toBe('')
    expect(kbpsToMbps(1500)).toBe('1.5')
    expect(throttleLabel(null)).toBe('不限速')
    expect(throttleLabel(2000)).toBe('2 Mbps')
  })

  it('converts bytes to gb text', () => {
    expect(bytesToGb(null)).toBe('')
    expect(bytesToGb(5 * GiB)).toBe('5')
    expect(bytesToGb(1.5 * GiB)).toBe('1.5')
  })
})

describe('activePrices', () => {
  it('sorts live prices by tier with one_time last, archived dropped', () => {
    const live = activePrices([
      price({ id: 'once', billing_interval: 'one_time', interval_count: 1 }),
      price({ id: 'y', billing_interval: 'year', interval_count: 1 }),
      price({ id: 'arch', status: 'archived' }),
      price({ id: 'm1' }),
    ])
    expect(live.map((p) => p.id)).toEqual(['m1', 'y', 'once'])
  })
})

// ---------------------------------------------------------------------------
// 详情
// ---------------------------------------------------------------------------
describe('detail shell', () => {
  it('只认 编辑套餐 / 独立节点商品 两个页签，旧页签地址落回表单', () => {
    expect(isDetailTab('overview')).toBe(true)
    expect(isDetailTab('nodes')).toBe(true)
    expect(isDetailTab('prices')).toBe(false)
    expect(isDetailTab('versions')).toBe(false)
    expect(isDetailTab(undefined)).toBe(false)
    expect(DETAIL_TABS.map((t) => t.value)).toEqual(['overview', 'nodes'])
  })

  it('builds subtitle', () => {
    expect(planSubtitle(planDetail())).toBe('订阅套餐 · 12 个有效订阅')
    expect(draftVersion(planDetail())).toBeUndefined()
    const p = planDetail({ versions: [version({ id: 'v1' }), version({ id: 'v2', version: 2, status: 'draft', published_at: null })] })
    expect(draftVersion(p)?.id).toBe('v2')
  })
})

describe('basicFacts', () => {
  it('订阅套餐：代码、流量清零（建好后不能改）、当前版本；类型已在标题下，不再列', () => {
    expect(basicFacts(planDetail())).toEqual([
      { k: '代码', v: 'standard', mono: true },
      { k: '流量清零', v: '随计费周期', hint: '建好后不能改' },
      { k: '当前版本', v: 'v1', mono: true },
    ])
    expect(basicFacts(planDetail({ traffic_reset: 'month' }))[1]).toEqual({ k: '流量清零', v: '每月重置', hint: '建好后不能改' })
  })
  it('一次性套餐没有流量清零；没上架写未上架', () => {
    expect(basicFacts(planDetail({ kind: 'one_time', status: 'draft', version: null }))).toEqual([
      { k: '代码', v: 'standard', mono: true },
      { k: '当前版本', v: '未上架', mono: false },
    ])
  })
})

describe('price helpers', () => {
  it('finds the active tier price', () => {
    const p = planDetail({ prices: [price({ id: 'y', billing_interval: 'year', interval_count: 1, unit_amount: 25800 })] })
    expect(activeTierPrice(p, 'year:1')?.id).toBe('y')
    expect(activeTierPrice(p, 'month:1')).toBeUndefined()
  })

  it('computes the per-month hint', () => {
    expect(tierHint('258', 'year:1', '25')).toBe('折合 ¥21.50 / 月，省 14%')
    expect(tierHint('258', 'year:1', '258')).toBe('折合 ¥21.50 / 月，省 92%')
    expect(tierHint('258', 'year:1', '')).toBe('折合 ¥21.50 / 月')
    expect(tierHint('300', 'year:1', '25')).toBe('折合 ¥25.00 / 月')
    expect(tierHint('', 'year:1', '25')).toBe('')
    expect(tierHint('25', 'month:1', '25')).toBe('')
  })
})

describe('pools', () => {
  it('picks a single pool', () => {
    expect(pickPool('c')).toEqual(['c'])
    expect(pickPool('')).toEqual([])
  })

  it('warns on bindings without deliverable nodes', () => {
    const pools = [
      { id: 'a', deliverable_nodes: 0 },
      { id: 'b', deliverable_nodes: 2 },
    ]
    expect(poolBindingWarning(pools, [])).toContain('0 个节点')
    expect(poolBindingWarning(pools, ['a'])).toContain('没有可下发的节点')
    expect(poolBindingWarning(pools, ['a', 'b'])).toBeNull()
  })
})

describe('planBanner', () => {
  it('一切正常（在售、用户端显示、有节点）不画横幅', () => {
    expect(planBanner(planDetail({ active_subscriptions: 13 }))).toBeNull()
    expect(planBanner(planDetail({ kind: 'one_time', allow_renewal: false }))).toBeNull()
  })

  it('还没上架排最前，提示勾「保存后上架」', () => {
    expect(planBanner(planDetail({ status: 'draft', version: null, pool_ids: [] }))).toMatchObject({ tone: 'warn', title: '还没上架', body: expect.stringContaining('保存后上架') })
  })

  it('没权限组或没节点：黄色；新购关了只是提醒', () => {
    expect(planBanner(planDetail({ pool_ids: [] }))).toMatchObject({ tone: 'warn', title: '还没有绑定权限组' })
    expect(planBanner(planDetail({ node_count: 0 }))?.title).toBe('权限组里没有可下发的节点')
    expect(planBanner(planDetail({ allow_new_purchase: false }))).toMatchObject({ tone: 'info', title: '已上架，未对外售卖', body: expect.stringContaining('新购已关闭') })
    expect(planBanner(planDetail({ visibility: 'hidden' }))).toMatchObject({ tone: 'info', body: expect.stringContaining('用户端不显示') })
  })
})
