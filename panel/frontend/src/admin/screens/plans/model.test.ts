import { describe, expect, it } from 'vitest'
import type { PlanDetail, PlanRow, PriceRow, VersionRow } from './schemas'
import {
  boostProblems,
  boostRows,
  canSyncExisting,
  DETAIL_TABS,
  editBody,
  editDirty,
  editFieldKey,
  editForm,
  editProblems,
  GiB,
  KIND_LABELS,
  savedToast,
  STATUS_FILTER_OPTIONS,
  TIERS,
  TRAFFIC_RESET_OPTIONS,
  activePrices,
  activeTierPrice,
  autoCode,
  basicFacts,
  basicProblems,
  bytesToGb,
  codeHint,
  createBody,
  createFieldKey,
  createProblems,
  createdToast,
  draftVersion,
  emptyCreate,
  filterPlans,
  hiddenRetiredCount,
  sortPlans,
  formatTraffic,
  isDetailTab,
  isKindFilter,
  isStatusFilter,
  kbpsToMbps,
  kindCounts,
  onceForm,
  onceProblems,
  planBanner,
  parseAmount,
  parseOptionalInt,
  periodLabel,
  planListView,
  planSubtitle,
  poolBindingWarning,
  resetForm,
  resetProblems,
  salesBody,
  salesForm,
  salesProblems,
  resetLimitLabel,
  throttleLabel,
  tierHint,
  tierOf,
  pickPool,
  trafficFieldLabel,
  usageForm,
  usageProblems,
} from './model'

// ---------------------------------------------------------------------------
// 夹具：虚构数据，给齐 PlanRow / PlanDetail 全部字段
// ---------------------------------------------------------------------------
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

const version = (over: Partial<VersionRow> = {}): VersionRow => ({
  id: 'v1',
  version: 1,
  status: 'published',
  published_at: '2026-01-03T12:00:00',
  traffic_bytes: 10 * GiB,
  max_devices: 3,
  max_conns: null,
  throttle_kbps: null,
  created_by_email: 'admin@example.com',
  created_at: '2026-01-02T12:00:00',
  ...over,
})

const planRow = (over: Partial<PlanRow> = {}): PlanRow => ({
  id: 'plan-1',
  row_version: 7,
  code: 'standard',
  name: '标准套餐',
  description: null,
  kind: 'subscription',
  traffic_reset: 'cycle',
  status: 'active',
  visibility: 'public',
  recommended: false,
  allow_new_purchase: true,
  allow_renewal: true,
  prices: [price()],
  traffic_bytes: 10 * GiB,
  max_devices: 3,
  max_conns: null,
  throttle_kbps: null,
  version: 1,
  draft_version: null,
  draft_version_id: null,
  pool_ids: ['pool-a'],
  reset: null,
  boosts: [],
  active_subscriptions: 12,
  node_count: 4,
  ...over,
})

const planDetail = (over: Partial<PlanDetail> = {}): PlanDetail => ({
  ...planRow(),
  visible_group_ids: [],
  allow_new_purchase: true,
  allow_renewal: true,
  allow_upgrade: true,
  versions: [version()],
  ...over,
})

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

describe('planListView', () => {
  it('shows the first tier plus a hint for multi-tier subscription', () => {
    const v = planListView(planRow({ prices: [price({ id: 'm1' }), price({ id: 'm3', interval_count: 3, unit_amount: 7000 })] }))
    expect(v.kind).toBe('订阅套餐')
    expect(v.price).toBe('¥25.00 / 月')
    expect(v.priceSub).toBe('另有 1 个周期')
    expect(v.quota).toBe('10.0 GB / 周期')
    expect(v.quotaSub).toBe('3 台设备')
    expect(v.lines).toBe('1 个权限组')
    expect(v.linesWarn).toBe(false)
    expect(v.subs).toBe('12')
  })

  it('shows one-time price with validity', () => {
    const forever = planListView(
      planRow({ kind: 'one_time', prices: [price({ id: 'o', billing_interval: 'one_time', unit_amount: 5000 })] }),
    )
    expect(forever.price).toBe('¥50.00')
    expect(forever.priceSub).toBe('一次性 · 永久有效')
    expect(forever.quota).toBe('10.0 GB 总量')
    const days = planListView(
      planRow({ kind: 'one_time', prices: [price({ id: 'o', billing_interval: 'one_time', unit_amount: 5000, validity_days: 30 })] }),
    )
    expect(days.priceSub).toBe('一次性 · 有效 30 天')
  })

  it('falls back to 未定价 and 不限流量', () => {
    const v = planListView(planRow({ prices: [], traffic_bytes: null, max_devices: null }))
    expect(v.price).toBe('未定价')
    expect(v.priceSub).toBe('')
    expect(v.quota).toBe('不限流量')
    expect(v.quotaSub).toBe('设备不限')
  })

  it('marks plans that sell traffic resets', () => {
    expect(planListView(planRow({ reset: { price: 1000, limit: 2 } })).quotaSub).toBe('3 台设备 · 可重置')
  })

  it('writes the quota per cycle or per month by traffic_reset', () => {
    expect(planListView(planRow()).quota).toBe('10.0 GB / 周期')
    expect(planListView(planRow({ traffic_reset: 'month' })).quota).toBe('10.0 GB / 月')
    expect(planListView(planRow({ kind: 'one_time' })).quota).toBe('10.0 GB 总量')
  })

  it('warns when nothing is bound or no node is deliverable', () => {
    expect(planListView(planRow({ pool_ids: [] })).linesWarn).toBe(true)
    expect(planListView(planRow({ node_count: 0 })).linesWarn).toBe(true)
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
  it('订阅套餐：代码、类型、流量清零（建好后不能改）、当前版本', () => {
    expect(basicFacts(planDetail())).toEqual([
      { k: '代码', v: 'standard', mono: true },
      { k: '类型', v: '订阅套餐', hint: '按时间算' },
      { k: '流量清零', v: '随计费周期', hint: '建好后不能改' },
      { k: '当前版本', v: 'v1', mono: true },
    ])
    expect(basicFacts(planDetail({ traffic_reset: 'month' }))[2]).toEqual({ k: '流量清零', v: '每月重置', hint: '建好后不能改' })
  })
  it('一次性套餐没有流量清零；没上架写未上架', () => {
    expect(basicFacts(planDetail({ kind: 'one_time', status: 'draft', version: null }))).toEqual([
      { k: '代码', v: 'standard', mono: true },
      { k: '类型', v: '一次性套餐', hint: '按流量算，用完即止' },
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

// ---------------------------------------------------------------------------
// 表单各块的校验
// ---------------------------------------------------------------------------
describe('basic', () => {
  it('validates name and description lengths', () => {
    expect(basicProblems({ name: '标准套餐', description: '' })).toEqual({})
    expect(basicProblems({ name: '', description: '' })).toEqual({ name: '请填写名称，最多 120 个字' })
    expect(basicProblems({ name: 'x'.repeat(121), description: '' })).toEqual({ name: '请填写名称，最多 120 个字' })
    expect(basicProblems({ name: 'ok', description: 'x'.repeat(2001) })).toEqual({ description: '最多 2000 个字' })
  })
})

describe('usage', () => {
  it('takes draft values when a draft exists', () => {
    const p = planDetail({ versions: [version({ id: 'v2', version: 2, status: 'draft', published_at: null, traffic_bytes: 5 * GiB, max_devices: 9, max_conns: 48, throttle_kbps: 1024 })], max_conns: 64 })
    // 有草稿取草稿的 48，不取当前的 64
    expect(usageForm(p)).toEqual({ gb: '5', devices: '9', conns: '48', mbps: '1.024' })
    expect(usageForm(planDetail())).toEqual({ gb: '10', devices: '3', conns: '', mbps: '' })
    expect(usageForm(planDetail({ max_conns: 64 })).conns).toBe('64')
  })

  it('validates with backend field keys', () => {
    expect(usageProblems({ gb: 'abc', devices: '0', conns: '', mbps: '' })).toEqual({
      traffic_bytes: '填正整数，或留空为不限',
      max_devices: '填正整数，或留空为不限',
    })
    expect(usageProblems({ gb: '', devices: '', conns: '', mbps: 'x' })).toEqual({ throttle_kbps: '填正整数，或留空为不限速' })
    expect(usageProblems({ gb: '1048577', devices: '', conns: '', mbps: '' })).toEqual({ traffic_bytes: '填正整数，或留空为不限' })
    expect(usageProblems({ gb: '100', devices: '5', conns: '', mbps: '50' })).toEqual({})
    // 连接数：0、小数、超 int4 都不收（留空才是不限），正整数收
    expect(usageProblems({ gb: '', devices: '', conns: '0', mbps: '' })).toEqual({ max_conns: '填正整数，或留空为不限' })
    expect(usageProblems({ gb: '', devices: '', conns: '1.5', mbps: '' })).toEqual({ max_conns: '填正整数，或留空为不限' })
    expect(usageProblems({ gb: '', devices: '', conns: '2147483648', mbps: '' })).toEqual({ max_conns: '填正整数，或留空为不限' })
    expect(usageProblems({ gb: '', devices: '', conns: '256', mbps: '' })).toEqual({})
  })
})

describe('sales', () => {
  it('requires a group when visibility is group', () => {
    const f = salesForm(planDetail({ visibility: 'group', visible_group_ids: [] }))
    expect(salesProblems(f)).toEqual({ visible_group_ids: '指定用户组可见时至少选一个用户组' })
    expect(salesProblems({ ...f, groupIds: ['g1'] })).toEqual({})
  })

  it('sends allow_renewal false for one-time plans', () => {
    const f = { visibility: 'public' as const, groupIds: [], allowNew: true, allowRenewal: true, allowUpgrade: true, recommended: false }
    expect(salesBody(f, 'subscription', 3)).toMatchObject({ expected_row_version: 3, allow_renewal: true, visible_group_ids: [] })
    expect(salesBody(f, 'one_time', 3)).toMatchObject({ expected_row_version: 3, allow_renewal: false })
    const g = { ...f, visibility: 'group' as const, groupIds: ['g1'] }
    expect(salesBody(g, 'subscription', 3)).toMatchObject({ visible_group_ids: ['g1'] })
  })
})

describe('reset', () => {
  it('initializes from the plan', () => {
    expect(resetForm(planDetail({ reset: null }))).toEqual({ on: false, price: '', limit: '' })
    expect(resetForm(planDetail({ reset: { price: 2500, limit: null } }))).toEqual({ on: true, price: '25', limit: '' })
    expect(resetForm(planDetail({ reset: { price: 2550, limit: 3 } }))).toEqual({ on: true, price: '25.5', limit: '3' })
  })

  it('validates only when on', () => {
    expect(resetProblems({ on: false, price: '', limit: 'x' })).toEqual({})
    // 次数留空为不限
    expect(resetProblems({ on: true, price: '', limit: '' })).toEqual({
      'reset.price': '填每次价格，大于 0、最多两位小数',
    })
    expect(resetProblems({ on: true, price: '0', limit: '1001' })).toEqual({
      'reset.price': '填每次价格，大于 0、最多两位小数',
      'reset.limit': '填 1–1000 的整数，或留空为不限',
    })
    expect(resetProblems({ on: true, price: '2.5', limit: '10' })).toEqual({})
  })
})

describe('once price', () => {
  it('initializes from the active one-time price', () => {
    expect(onceForm(planDetail({ prices: [] }))).toEqual({ amount: '', days: '' })
    expect(onceForm(planDetail({ prices: [price({ id: 'o', billing_interval: 'one_time', unit_amount: 9900, validity_days: 90 })] }))).toEqual({ amount: '99', days: '90' })
  })

  it('validates amount and days', () => {
    expect(onceProblems({ amount: 'x', days: '40000' })).toEqual({
      unit_amount: '填价格，最多两位小数',
      validity_days: '填 1–36500 的天数，或留空为永久',
    })
    expect(onceProblems({ amount: '9.9', days: '' })).toEqual({})
  })
})

describe('流量加油包档位', () => {
  it('读出档位（字节换 GB、分换元）', () => {
    expect(boostRows(planDetail({ boosts: [{ traffic_bytes: 10 * GiB, price: 550 }] }))).toEqual([{ gb: '10', price: '5.5' }])
    expect(boostRows(planDetail())).toEqual([])
  })

  it('流量必须是 1–10240 的整数且不重复，价格大于 0 且最多两位小数，最多 6 档', () => {
    expect(boostProblems([{ gb: '10', price: '5.5' }])).toEqual({})
    expect(boostProblems([{ gb: '', price: '5' }])['boosts.0.traffic_bytes']).toBeTruthy()
    expect(boostProblems([{ gb: '10241', price: '5' }])['boosts.0.traffic_bytes']).toBeTruthy()
    expect(boostProblems([{ gb: '10', price: '0' }])['boosts.0.price']).toBeTruthy()
    expect(boostProblems([{ gb: '10', price: '5.123' }])['boosts.0.price']).toBeTruthy()
    expect(boostProblems([{ gb: '10', price: '5' }, { gb: '10', price: '6' }])['boosts.1.traffic_bytes']).toBeTruthy()
    const seven = Array.from({ length: 7 }, (_, i) => ({ gb: String(i + 1), price: '1' }))
    expect(boostProblems(seven).boosts).toBeTruthy()
  })
})

// ---------------------------------------------------------------------------
// 整张表单：PUT v1/plans/:id
// ---------------------------------------------------------------------------
describe('editForm / editDirty', () => {
  it('从套餐读出整张表单，六档里没卖的是空串', () => {
    const f = editForm(planDetail({ description: '说明', boosts: [{ traffic_bytes: 5 * GiB, price: 300 }] }))
    expect(f.name).toBe('标准套餐')
    expect(f.description).toBe('说明')
    expect(f.tiers).toEqual({ 'month:1': '25', 'month:3': '', 'month:6': '', 'year:1': '', 'year:2': '', 'year:3': '' })
    expect(f.usage).toEqual({ gb: '10', devices: '3', conns: '', mbps: '' })
    expect(f.poolIds).toEqual(['pool-a'])
    expect(f.boosts).toEqual([{ gb: '5', price: '3' }])
    expect(f.publish).toBe(false)
    expect(f.updateExisting).toBe(false)
  })

  it('一次性套餐的六档全空，价格在 once 里', () => {
    const f = editForm(planDetail({ kind: 'one_time', prices: [price({ id: 'o', billing_interval: 'one_time', unit_amount: 9900, validity_days: 30 })] }))
    expect(Object.values(f.tiers).every((v) => v === '')).toBe(true)
    expect(f.once).toEqual({ amount: '99', days: '30' })
  })

  it('只有内容变了才算改过，两个勾选项不算', () => {
    const p = planDetail()
    const f = editForm(p)
    expect(editDirty(f, p)).toBe(false)
    expect(editDirty({ ...f, publish: true, updateExisting: true }, p)).toBe(false)
    expect(editDirty({ ...f, name: '新名字' }, p)).toBe(true)
    expect(editDirty({ ...f, tiers: { ...f.tiers, 'year:1': '258' } }, p)).toBe(true)
  })

  it('只有已上架的订阅套餐能同时更新老用户', () => {
    expect(canSyncExisting(planDetail())).toBe(true)
    expect(canSyncExisting(planDetail({ status: 'draft' }))).toBe(false)
    expect(canSyncExisting(planDetail({ kind: 'one_time' }))).toBe(false)
  })
})

describe('editProblems', () => {
  it('订阅套餐：至少一档价格，档位写错标到 tier.<周期>，带上各块的错', () => {
    const f = editForm(planDetail())
    expect(editProblems(f, 'subscription')).toEqual({})
    const empty = { ...f, tiers: { ...f.tiers, 'month:1': '' } }
    expect(editProblems(empty, 'subscription')).toEqual({ 'tier.month:1': '至少留一个周期的价格' })
    const bad = { ...f, name: '', tiers: { ...f.tiers, 'year:1': 'abc' }, usage: { ...f.usage, devices: '0' }, boosts: [{ gb: '', price: '1' }] }
    expect(editProblems(bad, 'subscription')).toEqual({
      name: '请填写名称，最多 120 个字',
      'tier.year:1': '填数字，最多两位小数',
      max_devices: '填正整数，或留空为不限',
      'boosts.0.traffic_bytes': '填 1–10240 的整数（GB）',
    })
  })

  it('一次性套餐只校验价格与天数，不看六档', () => {
    const f = editForm(planDetail({ kind: 'one_time', prices: [] }))
    expect(editProblems(f, 'one_time')).toEqual({ unit_amount: '填价格，最多两位小数' })
    expect(editProblems({ ...f, once: { amount: '9.9', days: '' } }, 'one_time')).toEqual({})
  })
})

describe('editBody', () => {
  it('订阅套餐：六档全发（null = 不卖），用量换算成字节与 kbps，带 row_version', () => {
    const p = planDetail()
    const f = { ...editForm(p), usage: { gb: '20', devices: '', conns: '32', mbps: '50' }, reset: { on: true, price: '2.5', limit: '' }, boosts: [{ gb: '10', price: '5.5' }] }
    expect(editBody(f, p)).toEqual({
      expected_row_version: 7,
      visibility: 'public',
      visible_group_ids: [],
      allow_new_purchase: true,
      allow_renewal: true,
      allow_upgrade: true,
      recommended: false,
      name: '标准套餐',
      description: null,
      reset: { price: 250, limit: null },
      traffic_bytes: 20 * GiB,
      max_devices: null,
      max_conns: 32,
      throttle_kbps: 50000,
      pool_ids: ['pool-a'],
      boosts: [{ traffic_bytes: 10 * GiB, price: 550 }],
      publish: false,
      update_existing: false,
      prices: [
        { billing_interval: 'month', interval_count: 1, unit_amount: 2500 },
        { billing_interval: 'month', interval_count: 3, unit_amount: null },
        { billing_interval: 'month', interval_count: 6, unit_amount: null },
        { billing_interval: 'year', interval_count: 1, unit_amount: null },
        { billing_interval: 'year', interval_count: 2, unit_amount: null },
        { billing_interval: 'year', interval_count: 3, unit_amount: null },
      ],
    })
  })

  it('一次性套餐发 unit_amount + validity_days，不发 prices，续费与加油包恒空', () => {
    const p = planDetail({ kind: 'one_time', prices: [] })
    const body = editBody({ ...editForm(p), once: { amount: '9.9', days: '30' } }, p)
    expect(body).toMatchObject({ unit_amount: 990, validity_days: 30, allow_renewal: false, boosts: [] })
    expect('prices' in body).toBe(false)
  })

  it('上架只对草稿生效，同时更新老用户只对已上架的订阅套餐生效', () => {
    const live = planDetail()
    const both = { ...editForm(live), publish: true, updateExisting: true }
    expect(editBody(both, live)).toMatchObject({ publish: false, update_existing: true })
    const draft = planDetail({ status: 'draft', version: null })
    expect(editBody({ ...editForm(draft), publish: true, updateExisting: true }, draft)).toMatchObject({ publish: true, update_existing: false })
    const once = planDetail({ kind: 'one_time' })
    expect(editBody({ ...editForm(once), updateExisting: true }, once)).toMatchObject({ update_existing: false })
  })
})

describe('editFieldKey / savedToast', () => {
  it('prices.<i> 按 TIERS 顺序映射回 tier.<周期>，其它键原样', () => {
    expect(editFieldKey('prices.0')).toBe('tier.month:1')
    expect(editFieldKey('prices.3.unit_amount')).toBe('tier.year:1')
    expect(editFieldKey('prices.9')).toBe('prices.9')
    expect(editFieldKey('reset.price')).toBe('reset.price')
  })

  it('保存提示按发出的勾选项和同步份数', () => {
    expect(savedToast({ publish: true, update_existing: false }, 0)).toBe('已保存并上架')
    expect(savedToast({ publish: false, update_existing: true }, 3)).toBe('已保存，3 份老用户订阅已换成新用量')
    expect(savedToast({ publish: false, update_existing: true }, 0)).toBe('已保存，没有需要更新的老用户')
    expect(savedToast({ publish: false, update_existing: false }, 0)).toBe('已保存')
  })
})

// ---------------------------------------------------------------------------
// 新建
// ---------------------------------------------------------------------------
describe('create', () => {
  it('starts empty per kind', () => {
    expect(emptyCreate()).toEqual(expect.objectContaining({ kind: 'subscription', publish: true }))
    expect(emptyCreate('one_time').kind).toBe('one_time')
  })

  it('validates subscription tiers', () => {
    const f = { ...emptyCreate(), poolIds: ['pool-a'], name: '' }
    expect(createProblems(f)['tier.month:1']).toBe('至少填一个周期的价格')
    const f2 = { ...f, name: '标准', tiers: { ...f.tiers, 'month:1': '25', 'year:1': 'x' } }
    expect(createProblems(f2)).toEqual({ 'tier.year:1': '填数字，最多两位小数' })
  })

  it('连接数上限：0 不收，正整数原样发 max_conns，留空发 null', () => {
    const f = { ...emptyCreate(), poolIds: ['pool-a'], name: '标准', tiers: { ...emptyCreate().tiers, 'month:1': '25' } }
    expect(createProblems({ ...f, conns: '0' })).toEqual({ max_conns: '填正整数，或留空为不限' })
    expect(createBody({ ...f, conns: '128' })).toMatchObject({ max_conns: 128, max_devices: null })
    expect(createBody(f)).toMatchObject({ max_conns: null })
  })

  it('requires a server group', () => {
    const f = { ...emptyCreate(), name: '标准', tiers: { ...emptyCreate().tiers, 'month:1': '25' } }
    expect(createProblems(f)).toEqual({ pool_ids: '请选一个服务器分组' })
    expect(createProblems({ ...f, poolIds: ['pool-a'] })).toEqual({})
  })

  it('validates one-time and usage fields', () => {
    const f = { ...emptyCreate('one_time'), poolIds: ['pool-a'], name: '一次', amount: '', days: '0', gb: 'x', devices: '-1' }
    expect(createProblems(f)).toEqual({
      unit_amount: '填价格，最多两位小数',
      validity_days: '填 1–36500 的天数，或留空为永久',
      traffic_bytes: '填正整数，或留空为不限',
      max_devices: '填正整数，或留空为不限',
    })
  })

  it('accepts a valid one-time validity', () => {
    const f = { ...emptyCreate('one_time'), poolIds: ['pool-a'], name: '年度买断', amount: '199', days: '365' }
    expect(createProblems(f)).toEqual({})
  })

  it('validates reset only when on', () => {
    const off = { ...emptyCreate(), poolIds: ['pool-a'], name: '标准', tiers: { ...emptyCreate().tiers, 'month:1': '25' } }
    expect(createProblems(off)).toEqual({})
    const on = { ...off, resetOn: true, resetPrice: '', resetLimit: '0' }
    expect(createProblems(on)).toEqual({
      'reset.price': '填每次价格，大于 0、最多两位小数',
      'reset.limit': '填 1–1000 的整数，或留空为不限',
    })
  })

  it('builds a subscription body without one-time keys', () => {
    const f = {
      ...emptyCreate(),
      name: ' 标准套餐 ',
      description: '  ',
      tiers: { 'month:1': '25', 'month:3': '', 'month:6': '50', 'year:1': '', 'year:2': '', 'year:3': '' },
      gb: '10',
      devices: '3',
      poolIds: ['pool-a'],
      resetOn: true,
      resetPrice: '3',
      resetLimit: '5',
      publish: false,
    }
    expect(createBody(f)).toEqual({
      kind: 'subscription',
      traffic_reset: 'cycle',
      name: '标准套餐',
      description: null,
      traffic_bytes: 10 * GiB,
      max_devices: 3,
      max_conns: null,
      throttle_kbps: null,
      pool_ids: ['pool-a'],
      reset: { price: 300, limit: 5 },
      visibility: 'public',
      visible_group_ids: [],
      allow_new_purchase: true,
      allow_renewal: true,
      allow_upgrade: true,
      recommended: false,
      publish: false,
      prices: [
        { billing_interval: 'month', interval_count: 1, unit_amount: 2500 },
        { billing_interval: 'month', interval_count: 6, unit_amount: 5000 },
      ],
    })
    expect(createBody(f)).not.toHaveProperty('unit_amount')
    expect(createBody(f)).not.toHaveProperty('validity_days')
  })

  it('sends the chosen traffic reset for subscriptions and forces cycle for one-time plans', () => {
    const sub = { ...emptyCreate(), name: '标准', tiers: { ...emptyCreate().tiers, 'year:1': '258' }, trafficReset: 'month' as const }
    expect(createBody(sub)).toMatchObject({ kind: 'subscription', traffic_reset: 'month' })
    const once = { ...emptyCreate('one_time'), name: '加油包', amount: '30', trafficReset: 'month' as const }
    expect(createBody(once)).toMatchObject({ kind: 'one_time', traffic_reset: 'cycle' })
    expect(emptyCreate().trafficReset).toBe('cycle')
  })

  it('labels the traffic and reset-limit fields by kind and traffic_reset', () => {
    expect(trafficFieldLabel('subscription', 'cycle')).toBe('每周期流量')
    expect(trafficFieldLabel('subscription', 'month')).toBe('每月流量')
    expect(trafficFieldLabel('one_time', 'cycle')).toBe('总流量')
    expect(resetLimitLabel('subscription', 'cycle')).toBe('每周期最多次数')
    expect(resetLimitLabel('subscription', 'month')).toBe('每月最多次数')
    expect(resetLimitLabel('one_time', 'cycle')).toBe('有效期内最多次数')
    expect(TRAFFIC_RESET_OPTIONS.map((o) => o.value)).toEqual(['cycle', 'month'])
  })

  it('builds a one-time body without prices keys', () => {
    const f = { ...emptyCreate('one_time'), name: '加油包', amount: '30', days: '90' }
    const body = createBody(f)
    expect(body).toMatchObject({ kind: 'one_time', unit_amount: 3000, validity_days: 90, allow_renewal: false })
    expect(body).not.toHaveProperty('prices')
    expect(createBody({ ...f, days: '' })).toMatchObject({ validity_days: null })
  })

  it('maps server price keys back to tier keys', () => {
    const f = { ...emptyCreate(), tiers: { 'month:1': '', 'month:3': '30', 'month:6': '', 'year:1': '258', 'year:2': '', 'year:3': '' } }
    expect(createFieldKey('prices.0.unit_amount', f)).toBe('tier.month:3')
    expect(createFieldKey('prices.1', f)).toBe('tier.year:1')
    expect(createFieldKey('prices.2.unit_amount', f)).toBe('prices.2.unit_amount')
    expect(createFieldKey('name', f)).toBe('name')
  })
})

// ---------------------------------------------------------------------------
// 套餐代码
// ---------------------------------------------------------------------------
describe('autoCode', () => {
  it('follows the Go code.go rules', () => {
    expect(autoCode('标准版', [])).toBe('standard')
    expect(autoCode('专业 年付', [])).toBe('pro-yearly')
    expect(autoCode('Pro Max!!', [])).toBe('pro-max')
    expect(autoCode('年', [])).toBe('yearly')
    expect(autoCode('!!', [])).toBe('plan')
    expect(autoCode('a', [])).toBe('plan-a')
  })

  it('skips taken codes', () => {
    expect(autoCode('标准', ['standard', 'standard-2'])).toBe('standard-3')
  })

  it('truncates to 32 and trims trailing dashes', () => {
    const long = autoCode('abcdefghijklmnopqrstuvwxyz0123456789--', [])
    expect(long.length).toBeLessThanOrEqual(32)
    expect(long.endsWith('-')).toBe(false)
    expect(autoCode('abcdefghij'.repeat(4) + '-k', [])).toBe('abcdefghijabcdefghijabcdefghijabcdefghij'.slice(0, 32))
  })

  it('previews via codeHint', () => {
    expect(codeHint('  ', [])).toBe('')
    expect(codeHint('标准', [])).toBe('套餐代码将自动生成为 standard')
  })

  it('tells created toasts', () => {
    expect(createdToast(true)).toBe('已创建并上架')
    expect(createdToast(false)).toBe('已保存，还没上架')
  })
})

describe('planBanner', () => {
  it('在售中：写有效订阅数、新购与续费状态', () => {
    expect(planBanner(planDetail({ active_subscriptions: 13 }))).toEqual({ tone: 'ok', title: '在售中', body: '13 个有效订阅 · 用户端显示 · 新购开放 · 续费开放' })
    expect(planBanner(planDetail({ kind: 'one_time', active_subscriptions: 4 })).body).toBe('4 个有效订阅 · 用户端显示 · 新购开放')
  })

  it('还没上架排最前，提示勾「保存后上架」', () => {
    expect(planBanner(planDetail({ status: 'draft', version: null, pool_ids: [] }))).toMatchObject({ tone: 'warn', title: '还没上架', body: expect.stringContaining('保存后上架') })
  })

  it('没权限组或没节点：黄色；新购关了只是提醒', () => {
    expect(planBanner(planDetail({ pool_ids: [] }))).toMatchObject({ tone: 'warn', title: '还没有绑定权限组' })
    expect(planBanner(planDetail({ node_count: 0 })).title).toBe('权限组里没有可下发的节点')
    expect(planBanner(planDetail({ allow_new_purchase: false }))).toMatchObject({ tone: 'info', title: '已上架，未对外售卖', body: expect.stringContaining('新购已关闭') })
  })
})
