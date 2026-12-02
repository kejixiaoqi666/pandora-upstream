import { describe, expect, it } from 'vitest'
import { buildLabels, csvRows, discountText, extractLinks, labelsFromFile, linksText, openSummary, parseCount, priceLength, resellerUnit, type ExportItem } from './model'
import { showResellerEntry } from '../../reseller-entry'

describe('分销价', () => {
  it('零售价打统一折扣，向下取到分（同 Go 的 resellerPrice）', () => {
    expect(resellerUnit(2900, 2000)).toBe(2320)
    expect(resellerUnit(2999, 1500)).toBe(2549) // 25.4915 → 25.49
    expect(resellerUnit(2900, 0)).toBe(2900)
    expect(resellerUnit(1, 9000)).toBe(0)
    expect(discountText(2000)).toBe('打 8 折')
    expect(discountText(0)).toBe('不打折')
  })

  it('合计与余额差额', () => {
    expect(openSummary(2320, 10, 30000)).toMatchObject({ total: 23200, short: 0 })
    expect(openSummary(2320, 10, 20000)).toMatchObject({ total: 23200, short: 3200 })
  })

  it('份数 1–200', () => {
    expect(parseCount('200')).toEqual({ count: 200 })
    expect(parseCount('0')).toHaveProperty('error')
    expect(parseCount('201')).toHaveProperty('error')
    expect(parseCount('')).toHaveProperty('error')
  })
})

describe('备注', () => {
  it('按序号：位数跟份数走，超过 16 字报错', () => {
    expect(buildLabels('seq', 12, 'A-', '')).toEqual({ labels: Array.from({ length: 12 }, (_, i) => `A-${String(i + 1).padStart(2, '0')}`) })
    expect(buildLabels('seq', 3, '字'.repeat(16), '')).toHaveProperty('error')
  })

  it('一行一个：结尾空行去掉，中间空行留空，行数不能多于份数', () => {
    expect(buildLabels('lines', 3, '', '订单 1\n\n订单 3\n\n')).toEqual({ labels: ['订单 1', '', '订单 3'] })
    expect(buildLabels('lines', 1, '', 'a\nb')).toEqual({ error: '填了 2 行备注，比份数（1）多' })
    expect(buildLabels('lines', 2, '', `ok\n${'长'.repeat(17)}`)).toEqual({ error: '第 2 行备注超过 16 个字' })
    expect(buildLabels('none', 5, 'x', 'y')).toEqual({ labels: [] })
  })

  it('从文件读：csv 取第一列、去引号与 BOM', () => {
    expect(labelsFromFile('﻿订单号,金额\r\n"A1001",29\r\nA1002\t29\n')).toBe('订单号\nA1001\nA1002\n')
  })
})

describe('链接', () => {
  it('从粘贴的文字、发卡网卡密表里找出链接，去尾部标点、按顺序去重', () => {
    const text = '卡密,状态\n"https://r.example.test/abc/tok1",未售\nhttps://r.example.test/abc/tok2。\n重复 https://r.example.test/abc/tok1\n无关文字'
    expect(extractLinks(text)).toEqual(['https://r.example.test/abc/tok1', 'https://r.example.test/abc/tok2'])
    expect(extractLinks('没有链接')).toEqual([])
  })

  const item = (over: Partial<ExportItem>): ExportItem => ({
    label: '订单 1',
    plan_name: '标准版',
    state: 'live',
    period_end: '2026-12-01T00:00:00Z',
    link: 'https://r.example.test/abc/t1',
    traffic_used: 1024 ** 3,
    traffic_limit: 200 * 1024 ** 3,
    created_at: '2026-11-01T00:00:00Z',
    ...over,
  })

  it('导出给发卡网：一行一条，没有链接的跳过；全都没有时为空串', () => {
    expect(linksText([item({}), item({ link: '' }), item({ link: 'https://r.example.test/abc/t2' })])).toBe('https://r.example.test/abc/t1\nhttps://r.example.test/abc/t2\n')
    expect(linksText([item({ link: '' })])).toBe('')
  })

  it('留底表格：表头 + 每份一行，待激活写还没计时、不限写不限', () => {
    const rows = csvRows([item({}), item({ state: 'pending', period_end: null, traffic_limit: null })], (iso) => iso.slice(0, 10))
    expect(rows[0]).toEqual(['备注', '链接', '套餐', '状态', '到期', '已用流量', '总流量', '开通时间'])
    expect(rows[1]).toEqual(['订单 1', 'https://r.example.test/abc/t1', '标准版', '在用', '2026-12-01', '1G', '200G', '2026-11-01'])
    expect(rows[2]![3]).toBe('待激活')
    expect(rows[2]![4]).toBe('客户第一次用时开始计时')
    expect(rows[2]![6]).toBe('不限')
  })
})

describe('其它', () => {
  it('买多久', () => {
    expect(priceLength({ billing_interval: 'month', interval_count: 3, validity_days: null }, '3m')).toBe('3 个月')
    expect(priceLength({ billing_interval: 'one_time', interval_count: 1, validity_days: 30 }, 'once')).toBe('一次性 · 有效 30 天')
  })

  it('导航入口：开放了或已是分销商才显示', () => {
    const base = { application: null, brand_name: '', discount_bp: 0, daily_limit: 200, balance: 0, counts: { pending: 0, live: 0, expired: 0, ended: 0 } }
    expect(showResellerEntry(undefined)).toBe(false)
    expect(showResellerEntry({ ...base, enabled: false, status: '' })).toBe(false)
    expect(showResellerEntry({ ...base, enabled: true, status: '' })).toBe(true)
    expect(showResellerEntry({ ...base, enabled: false, status: 'suspended' })).toBe(true)
  })
})
