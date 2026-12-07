import { describe, expect, it } from 'vitest'
import type { PlanDetail, PriceRow } from './queries'
import { emptyCreate } from './logic'
import { previewFromForm, previewFromPlan } from './preview-model'

const GiB = 1024 ** 3

const price = (over: Partial<PriceRow> = {}): PriceRow => ({
  id: 'p',
  billing_interval: 'month',
  interval_count: 1,
  unit_amount: 2500,
  validity_days: null,
  status: 'active',
  created_at: '2026-01-02T12:00:00',
  ...over,
})

const plan = (over: Partial<PlanDetail> = {}): PlanDetail => ({
  id: 'plan-1',
  row_version: 7,
  code: 'standard',
  name: '标准版',
  description: '日常浏览与流媒体',
  kind: 'subscription',
  traffic_reset: 'cycle',
  status: 'active',
  visibility: 'public',
  recommended: true,
  allow_new_purchase: true,
  allow_renewal: true,
  prices: [price(), price({ id: 'y', billing_interval: 'year', unit_amount: 25000 })],
  traffic_bytes: 200 * GiB,
  max_devices: 3,
  max_conns: null,
  throttle_kbps: null,
  version: 1,
  draft_version: null,
  draft_version_id: null,
  pool_ids: ['a', 'b'],
  reset: { price: 1000, limit: 2 },
  boosts: [],
  active_subscriptions: 13,
  node_count: 4,
  visible_group_ids: [],
  allow_upgrade: true,
  versions: [],
  ...over,
})

describe('previewFromPlan', () => {
  it('订阅套餐：一句话价格取最短周期，各周期价、额度、设备、重置包都写出来', () => {
    expect(previewFromPlan(plan())).toEqual({
      title: '标准版',
      titleEmpty: false,
      description: '日常浏览与流媒体',
      headline: '¥25.00 / 月',
      cycles: ['月付 ¥25.00', '年付 ¥250.00'],
      facts: ['200 GB / 周期', '3 台设备同时在线', '不限速', '可付费重置已用流量（¥10.00 / 次）'],
      recommended: true,
    })
  })

  it('一次性套餐：价格与有效期；不限设备、限速要说清', () => {
    const p = plan({
      kind: 'one_time',
      prices: [price({ billing_interval: 'one_time', unit_amount: 19900, validity_days: 365 })],
      traffic_bytes: null,
      max_devices: null,
      max_conns: null,
      throttle_kbps: 100_000,
      pool_ids: [],
      reset: null,
      recommended: false,
    })
    const v = previewFromPlan(p)
    expect(v.headline).toBe('¥199.00 一次性 · 有效 365 天')
    expect(v.cycles).toEqual(['一次性 ¥199.00'])
    expect(v.facts).toEqual(['不限流量', '设备数不限', '限速 100 Mbps'])
  })

  it('没定价写「价格待定」', () => {
    expect(previewFromPlan(plan({ pool_ids: ['x', 'y'], prices: [] }))).toMatchObject({ headline: '价格待定', cycles: [] })
  })
})

describe('previewFromForm', () => {
  it('空表单：名称占位、价格待定、不限额度', () => {
    const v = previewFromForm(emptyCreate('subscription'))
    expect(v).toMatchObject({ title: '套餐名称', titleEmpty: true, headline: '价格待定', cycles: [], recommended: false })
    expect(v.facts).toEqual(['不限流量', '设备数不限', '不限速'])
  })

  it('边填边看：只显示填对了的价格档，额度、设备、重置包跟着变', () => {
    const f = emptyCreate('subscription')
    f.name = ' 标准版 '
    f.description = '一句话'
    f.tiers['month:1'] = '25'
    f.tiers['month:3'] = '乱填'
    f.tiers['year:1'] = '250'
    f.gb = '200'
    f.devices = '3'
    f.resetOn = true
    f.resetPrice = '10'
    f.poolIds = ['a']
    const v = previewFromForm(f)
    expect(v).toMatchObject({ title: '标准版', titleEmpty: false, description: '一句话', headline: '¥25.00 / 月', cycles: ['月付 ¥25.00', '年付 ¥250.00'] })
    expect(v.facts).toEqual(['200 GB / 周期', '3 台设备同时在线', '不限速', '可付费重置已用流量（¥10.00 / 次）'])
  })

  it('一次性：金额与有效天数；每月重置的订阅套餐写「每月」', () => {
    const once = emptyCreate('one_time')
    once.amount = '199'
    once.days = '30'
    once.gb = '50'
    expect(previewFromForm(once)).toMatchObject({ headline: '¥199.00 一次性 · 有效 30 天', facts: expect.arrayContaining(['50.0 GB 总量']) })
    const month = emptyCreate('subscription')
    month.trafficReset = 'month'
    month.gb = '100'
    expect(previewFromForm(month).facts[0]).toBe('100 GB / 月')
  })
})
