import { describe, expect, it, vi } from 'vitest'
import type { ApiClient } from '../../../core/api'
import { fetchResellerItems, filterFromUrl, filterToUrl, listQuery } from './queries'
import {
  csvRows,
  destroyConsequence,
  discountText,
  exportName,
  exportTxt,
  inOpenOrder,
  isPicked,
  itemActions,
  NO_SELECTION,
  noLinksText,
  parseLinks,
  parseOpen,
  pickedCount,
  refundRule,
  remainText,
  cardText,
  resellerUnitPrice,
  togglePick,
  renewUntil,
  remainTone,
  shortId,
  pauseAction,
  listTag,
  pausedTag,
  trafficRatio,
} from './logic'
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
  account_id: null,
  account_status: '',
  account_password: null,
  paused_by: null,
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

  it('导出 txt：一张卡一行，内容与分隔符自选；缺密码或缺链接的跳过', () => {
    const list = [
      item({ account_email: 'a-000001@x.test', account_password: 'pw1', link: 'https://s/1' }),
      item({ account_email: 'a-000002@x.test', account_password: null, link: 'https://s/2' }),
      item({ account_email: 'a-000003@x.test', account_password: 'pw3', link: '' }),
    ]
    expect(exportTxt(list, 'account', '----')).toEqual({ text: 'a-000001@x.test----pw1\na-000003@x.test----pw3\n', lines: 2, skipped: 1 })
    expect(exportTxt(list, 'link', '|')).toEqual({ text: 'https://s/1\nhttps://s/2\n', lines: 2, skipped: 1 })
    expect(exportTxt(list, 'both', ' ').text).toBe('a-000001@x.test pw1 https://s/1\n')
    expect(exportTxt([], 'both', '|')).toEqual({ text: '', lines: 0, skipped: 0 })
  })

  it('卡片复制：账号、密码（客户改过就没有）、链接各一行；剩余时间', () => {
    expect(cardText(item({ account_email: 'a@x', account_password: 'pw', link: 'https://s/1' }))).toBe('账号：a@x\n密码：pw\n订阅链接：https://s/1')
    expect(cardText(item({ account_email: 'a@x', account_password: null, link: '' }))).toBe('账号：a@x')
    const now = Date.parse('2026-12-04T00:00:00Z')
    expect(remainText(item({ state: 'pending' }), now)).toBe('首次使用起算')
    expect(remainText(item({ state: 'live', period_end: null }), now)).toBe('永久')
    expect(remainText(item({ state: 'live', period_end: '2026-12-22T12:00:00Z' }), now)).toBe('剩 18 天')
    expect(remainText(item({ state: 'live', period_end: '2026-12-04T05:00:00Z' }), now)).toBe('不到 1 天')
    expect(remainText(item({ state: 'expired', period_end: '2026-12-01T00:00:00Z' }), now)).toBe('已过期 3 天')
    expect(remainText(item({ state: 'ended' }), now)).toBe('已停用')
  })

  it('导出表格：全部字段；待激活写开始算、永久写永久有效、不限流量写不限、改过密写客户已改密', () => {
    const day = (iso: string) => iso.slice(0, 10)
    const rows = csvRows(
      [
        item({ label: 'A001', traffic_used: 3 * G, account_email: 'shop-000001@example.test', account_password: 'pw1' }),
        item({ state: 'live', period_end: '2027-01-05T00:00:00Z', traffic_limit: null, account_email: 'shop-000002@example.test' }),
        item({ state: 'live', period_end: null }),
        item({ state: 'ended', link: '' }),
      ],
      day,
    )
    expect(rows[0]).toEqual(['备注', '订阅ID', '客户账号', '密码', '链接', '套餐', '状态', '到期', '已用流量', '总流量', '开通时间', '最近更新'])
    expect(rows[1]).toEqual(['A001', 'x', 'shop-000001@example.test', 'pw1', 'https://s.example/a/1', '小杯80G', '待激活', '客户第一次用时开始算', '3G', '80G', '2026-12-01', ''])
    expect(rows[2]?.slice(3, 4)).toEqual(['客户已改密'])
    expect(rows[2]?.slice(6, 10)).toEqual(['使用中', '2027-01-05', '0M', '不限'])
    expect(rows[3]?.[7]).toBe('永久有效')
    expect(rows[4]?.slice(2, 7)).toEqual(['', '', '', '小杯80G', '已停用'])
  })

  it('文件名按本机时间补零', () => {
    expect(exportName(new Date(2026, 0, 5, 9, 7), '卡密.txt')).toBe('分销-20260105-0907-卡密.txt')
  })

  it('没有链接的原因：一份都没有、全是已停用，否则是没配分销域名', () => {
    expect(noLinksText([item({ state: 'ended', link: '' })])).toContain('都已停用')
    expect(noLinksText([item({ state: 'pending', link: '' }), item({ state: 'ended', link: '' })])).toContain('分销专用的域名')
    expect(noLinksText([])).toBe('没有符合条件的订阅。')
  })

  it('列表查询参数：缺省排序不带 sort；快捷筛选对到 expiry=3 / shared=1', () => {
    const base = { state: '' as const, q: '', sort: 'new' as const, quick: '' as const }
    expect(listQuery(base)).toEqual({})
    expect(listQuery({ ...base, sort: 'traffic' })).toEqual({ sort: 'traffic' })
    expect(listQuery({ ...base, quick: 'soon' })).toEqual({ expiry: '3' })
    expect(listQuery({ ...base, state: 'live', q: 'x', quick: 'shared', sort: 'expire' })).toEqual({ state: 'live', q: 'x', shared: '1', sort: 'expire' })
  })

  it('筛选与地址互转：缺省不写，不认识的值按缺省；搜索词（可能是订阅链接）不进地址', () => {
    const from = (s: string) => filterFromUrl(new URLSearchParams(s))
    expect(from('')).toEqual({ state: '', quick: '', sort: 'new', offset: 0 })
    expect(from('state=expired&only=shared&sort=traffic&page=3')).toEqual({ state: 'expired', quick: 'shared', sort: 'traffic', offset: 100 })
    expect(from('state=bogus&only=x&sort=&page=-2')).toEqual({ state: '', quick: '', sort: 'new', offset: 0 })
    expect(filterToUrl({ state: 'paused', quick: '', sort: 'new', offset: 0 })).toEqual({ state: 'paused', only: '', sort: '', page: '' })
    expect(filterToUrl({ state: '', quick: 'soon', sort: 'expire', offset: 50 })).toEqual({ state: '', only: 'soon', sort: 'expire', page: '2' })
    const searched = { state: '' as const, quick: '' as const, sort: 'new' as const, offset: 0, q: 'https://sub.example.test/s/secret' }
    expect(JSON.stringify(filterToUrl(searched))).not.toContain('secret')
  })

  it('导出取数：按筛选翻页取全；按 id 取时凑齐即停', async () => {
    const all = Array.from({ length: 1203 }, (_, i) => item({ id: `s${i}` }))
    const get = vi.fn(async (_path: string, _schema: unknown, opts?: { query?: Record<string, unknown> }) => {
      const q = opts?.query ?? {}
      const off = Number(q.offset)
      return { items: all.slice(off, off + Number(q.limit)), total: all.length }
    })
    const api = { get } as unknown as ApiClient
    const got = await fetchResellerItems(api, { state: 'pending', q: 'A0', sort: 'expire', quick: 'shared' })
    expect(got).toHaveLength(1203)
    expect(get).toHaveBeenCalledTimes(3)
    expect(get.mock.calls[0]?.[2]?.query).toEqual({ limit: 500, offset: 0, state: 'pending', q: 'A0', sort: 'expire', shared: '1' })

    get.mockClear()
    const some = await fetchResellerItems(api, { state: '', q: '', sort: 'new', quick: '' }, new Set(['s2', 's0', 's9']))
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

  it('卡片：短 ID 取末 8 位；剩余时间提醒色；流量比例', () => {
    expect(shortId('0193a000-0000-7000-8000-00000000d001')).toBe('0000d001')
    const now = Date.parse('2026-12-04T00:00:00Z')
    expect(remainTone(item({ state: 'expired' }), now)).toBe('bad')
    expect(remainTone(item({ state: 'live', period_end: '2026-12-06T00:00:00Z' }), now)).toBe('warn')
    expect(remainTone(item({ state: 'live', period_end: '2026-12-20T00:00:00Z' }), now)).toBe('')
    expect(remainTone(item({ state: 'live', period_end: null }), now)).toBe('')
    expect(remainTone(item({ state: 'pending' }), now)).toBe('')
    expect(trafficRatio(item({ traffic_limit: null }))).toBeNull()
    expect(trafficRatio(item({ traffic_limit: 100, traffic_used: 25 }))).toBe(0.25)
    expect(trafficRatio(item({ traffic_limit: 100, traffic_used: 300 }))).toBe(1)
  })
})

describe('订阅链接暂停（12-08）', () => {
  it('能做的动作：没暂停可停，长期未用和自己停的可恢复，平台停的和已停用的不行', () => {
    expect(pauseAction(item({ state: 'live' }))).toBe('pause')
    expect(pauseAction(item({ state: 'live', paused_by: 'system' }))).toBe('resume')
    expect(pauseAction(item({ state: 'expired', paused_by: 'reseller' }))).toBe('resume')
    expect(pauseAction(item({ state: 'live', paused_by: 'admin' }))).toBeNull()
    expect(pauseAction(item({ state: 'ended' }))).toBeNull()
  })
  it('标签文字', () => {
    expect(pausedTag(item({}))).toBeNull()
    expect(pausedTag(item({ paused_by: 'system' }))).toContain('长期未用')
    expect(pausedTag(item({ paused_by: 'admin' }))).toBe('平台暂停')
  })
  it('列表里只挂一个标签：暂停的写暂停，停用后不再提暂停', () => {
    expect(listTag(item({ state: 'expired' })).text).toBe('已过期')
    expect(listTag(item({ state: 'expired', paused_by: 'system' }))).toEqual({ tone: 'warn', text: '已暂停' })
    expect(listTag(item({ state: 'live', paused_by: 'admin' })).text).toBe('平台暂停')
    expect(listTag(item({ state: 'ended', paused_by: 'reseller' })).text).toBe('已停用')
  })
})

describe('续费报价：续到哪天', () => {
  const day = (iso: string) => iso.slice(0, 10)
  const q = { count: 3, pending: 0, earliest_end: '2027-01-24T01:00:00Z', latest_end: '2027-01-24T09:00:00Z' }
  it('同一天写一个日期，不同天写一段；没用过的另写一句；全没用过不编日期', () => {
    expect(renewUntil(q, day)).toEqual({ main: '2027-01-24', more: undefined })
    expect(renewUntil({ ...q, latest_end: '2027-02-11T00:00:00Z', pending: 1 }, day)).toEqual({ main: '2027-01-24 至 2027-02-11', more: '另有 1 份没用过，第一次用时起算' })
    expect(renewUntil({ count: 2, pending: 2, earliest_end: null, latest_end: null }, day)).toEqual({ main: '加一期，第一次用时起算' })
  })
})
