import { describe, expect, it, vi } from 'vitest'
import type { ApiClient } from '../../../core/api'
import { fetchResellerItems } from './api'
import {
  csvRows,
  destroyConsequence,
  discountText,
  exportName,
  inOpenOrder,
  isPicked,
  itemActions,
  linksText,
  NO_SELECTION,
  noLinksText,
  parseLinks,
  parseOpen,
  pickedCount,
  refundRule,
  resellerUnitPrice,
  togglePick,
} from './model'
import type { ResellerItem } from './schemas'

const G = 1024 ** 3
const item = (over: Partial<ResellerItem>): ResellerItem => ({
  id: 'x',
  label: '',
  plan_id: 'p',
  plan_name: '小杯80G',
  state: 'pending',
  period_end: null,
  link: 'https://s.example/a/1',
  last_fetched_at: null,
  traffic_limit: 80 * G,
  traffic_used: 0,
  created_at: '2026-12-01T00:00:00Z',
  account_email: '',
  ...over,
})

describe('reseller model', () => {
  it('分销单价向零截断到分，折扣封顶一折（同 Go resellerPrice）', () => {
    // 2900 × 0.85 = 2465；1999 × 0.85 = 1699.15 → 1699；1990 × 0.6667 = 1326.733 → 1326（四舍五入会是 1327）
    expect(resellerUnitPrice(2900, 1500)).toBe(2465)
    expect(resellerUnitPrice(1999, 1500)).toBe(1699)
    expect(resellerUnitPrice(1990, 3333)).toBe(1326)
    expect(resellerUnitPrice(1000, 9999)).toBe(100)
    expect(resellerUnitPrice(1000, -5)).toBe(1000)
  })

  it('折扣说法：0 按零售价，万分比换成几折', () => {
    expect(discountText(0)).toBe('按零售价')
    expect(discountText(1500)).toBe('8.5 折')
    expect(discountText(2000)).toBe('8 折')
    expect(discountText(9000)).toBe('1 折')
  })

  it('批量开：份数 1–200，备注不能比份数多、每行最多 16 字', () => {
    expect(parseOpen('3', 'a\n\n b \n')).toEqual({ count: 3, labels: ['a', 'b'] })
    expect(parseOpen('0', '')).toEqual({ error: { count: '一次开 1–200 份' } })
    expect(parseOpen('201', '')).toEqual({ error: { count: '一次开 1–200 份' } })
    expect(parseOpen('1.5', '')).toEqual({ error: { count: '一次开 1–200 份' } })
    expect(parseOpen('1', 'a\nb')).toHaveProperty('error.labels')
    expect(parseOpen('2', 'x\n' + '字'.repeat(17))).toEqual({ error: { labels: '第 2 行备注超过 16 个字' } })
    expect(parseOpen('1', '字'.repeat(16))).toEqual({ count: 1, labels: ['字'.repeat(16)] })
  })

  it('按链接续费：按空白与逗号拆、去重', () => {
    expect(parseLinks('https://a/s/1\nhttps://a/s/2, https://a/s/1')).toEqual({ links: ['https://a/s/1', 'https://a/s/2'] })
    expect(parseLinks('  \n ')).toHaveProperty('error')
  })

  it('销毁预估：待激活原数退、7 天窗口写剩几天、过了窗口不退', () => {
    expect(refundRule({ rule: 'flat_window', refund: 2400, activation_pending: false, window_remaining_seconds: 4 * 86400 - 10 })).toBe('激活后 7 天内全退，还剩 4 天')
    expect(refundRule({ rule: 'flat_window', refund: 0, activation_pending: false, window_remaining_seconds: 0 })).toBe('激活已超过 7 天，销毁不退钱')
    expect(refundRule({ rule: 'prorated', refund: 900, activation_pending: true, window_remaining_seconds: null })).toBe('客户还没用过，原数退回')
    expect(destroyConsequence({ rule: 'prorated', refund: 1376, activation_pending: false, window_remaining_seconds: null })).toContain('预计退回 ¥13.76')
    expect(destroyConsequence({ rule: 'flat_window', refund: 0, activation_pending: false, window_remaining_seconds: 0 })).toContain('不退钱')
  })

  it('能做什么：停用的都不能，一次性不能续，过期不能换链接', () => {
    const once = new Set(['p1'])
    expect(itemActions({ state: 'ended', plan_id: 'p2' }, once)).toEqual({ renew: false, rotate: false, destroy: false })
    expect(itemActions({ state: 'live', plan_id: 'p1' }, once)).toEqual({ renew: false, rotate: true, destroy: true })
    expect(itemActions({ state: 'expired', plan_id: 'p2' }, once)).toEqual({ renew: true, rotate: false, destroy: true })
    expect(itemActions({ state: 'pending', plan_id: 'p2' }, once)).toEqual({ renew: true, rotate: true, destroy: true })
  })

  it('导出链接：一行一条、跳过没有链接的，一条都没有时是空串', () => {
    expect(linksText([item({ link: 'https://s/1' }), item({ link: '' }), item({ link: 'https://s/2' })])).toBe('https://s/1\nhttps://s/2\n')
    expect(linksText([item({ link: '' })])).toBe('')
    expect(linksText([])).toBe('')
  })

  it('导出表格：待激活写开始算、永久写永久有效、不限流量写不限', () => {
    const day = (iso: string) => iso.slice(0, 10)
    const rows = csvRows(
      [
        item({ label: 'A001', traffic_used: 3 * G, account_email: 'shop-000001@example.test' }),
        item({ state: 'live', period_end: '2027-01-05T00:00:00Z', traffic_limit: null }),
        item({ state: 'live', period_end: null }),
        item({ state: 'ended', link: '' }),
      ],
      day,
    )
    expect(rows[0]).toEqual(['备注', '链接', '客户账号', '套餐', '状态', '到期', '已用流量', '总流量', '开通时间'])
    expect(rows[1]).toEqual(['A001', 'https://s.example/a/1', 'shop-000001@example.test', '小杯80G', '待激活', '客户第一次用时开始算', '3G', '80G', '2026-12-01'])
    expect(rows[2]?.slice(4, 8)).toEqual(['使用中', '2027-01-05', '0M', '不限'])
    expect(rows[3]?.[5]).toBe('永久有效')
    expect(rows[4]?.slice(1, 5)).toEqual(['', '', '小杯80G', '已停用'])
  })

  it('文件名按本机时间补零', () => {
    expect(exportName(new Date(2026, 0, 5, 9, 7), '链接.txt')).toBe('分销-20260105-0907-链接.txt')
  })

  it('没有链接的原因：一份都没有、全是已停用，否则是没配分销域名', () => {
    expect(noLinksText([item({ state: 'ended', link: '' })])).toContain('都已停用')
    expect(noLinksText([item({ state: 'pending', link: '' }), item({ state: 'ended', link: '' })])).toContain('分销专用的域名')
    expect(noLinksText([])).toBe('没有符合条件的订阅。')
  })

  it('导出取数：按筛选翻页取全；按 id 取时凑齐即停', async () => {
    const all = Array.from({ length: 1203 }, (_, i) => item({ id: `s${i}` }))
    const get = vi.fn(async (_path: string, _schema: unknown, opts?: { query?: Record<string, unknown> }) => {
      const q = opts?.query ?? {}
      const off = Number(q.offset)
      return { items: all.slice(off, off + Number(q.limit)), total: all.length }
    })
    const api = { get } as unknown as ApiClient
    const got = await fetchResellerItems(api, { state: 'pending', q: 'A0' })
    expect(got).toHaveLength(1203)
    expect(get).toHaveBeenCalledTimes(3)
    expect(get.mock.calls[0]?.[2]?.query).toEqual({ limit: 500, offset: 0, state: 'pending', q: 'A0' })

    get.mockClear()
    const some = await fetchResellerItems(api, { state: '', q: '' }, new Set(['s2', 's0', 's9']))
    expect(some.map((i) => i.id)).toEqual(['s0', 's2', 's9'])
    expect(get).toHaveBeenCalledTimes(1)
    expect(get.mock.calls[0]?.[2]?.query).toEqual({ limit: 500, offset: 0 })
  })

  it('勾选：逐份勾记着能不能续；全选后点掉的是排除，再点回来取消排除，份数按总数减排除', () => {
    let sel = togglePick(togglePick(NO_SELECTION, 'a', true), 'b', false)
    expect(sel.all ? null : [...sel.picked]).toEqual([['a', true], ['b', false]])
    expect(pickedCount(sel, 50)).toBe(2)
    sel = togglePick(sel, 'a', true)
    expect(isPicked(sel, 'a')).toBe(false)

    let all = togglePick({ all: true, excluded: new Set() }, 'x', true)
    expect(isPicked(all, 'x')).toBe(false)
    expect(isPicked(all, 'y')).toBe(true)
    expect(pickedCount(all, 1203)).toBe(1202)
    all = togglePick(all, 'x', true)
    expect(isPicked(all, 'x')).toBe(true)
    expect(pickedCount(all, 1203)).toBe(1203)
  })

  it('刚开的一批按开通顺序导出（列表接口同一批内是倒序）', () => {
    const listed = [item({ id: 'c', label: 'C-3' }), item({ id: 'b', label: 'C-2' }), item({ id: 'a', label: 'C-1' })]
    expect(inOpenOrder(listed, ['a', 'b', 'c']).map((i) => i.label)).toEqual(['C-1', 'C-2', 'C-3'])
  })
})
