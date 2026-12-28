import { describe, expect, it } from 'vitest'
import { barPct, byteAxis, chartView, comparison, monthFigures, periodFromQuery, periodToQuery, rangeText, regionTraffic, sharePct, sinceNote, splitDeleted, withDay } from './model'
import { nodeTrafficSchema, type NodeTraffic } from './schemas'

const GiB = 1024 ** 3
const b = (up: number, down: number) => ({ upload_bytes: String(up), download_bytes: String(down), total_bytes: String(up + down) })
const traffic = (over: Partial<NodeTraffic> = {}): NodeTraffic => ({
  period: 'custom', from: '2026-12-01', to: '2026-12-03', since: '2026-08-17', unit: 'day', ...b(3 * GiB, 27 * GiB),
  points: [
    { at: '2026-12-01', ...b(0, 0) },
    { at: '2026-12-02', ...b(1 * GiB, 9 * GiB) },
    { at: '2026-12-03', ...b(2 * GiB, 18 * GiB) },
  ],
  items: [],
  ...over,
})

describe('地址上的时间段', () => {
  const read = (q: string) => periodFromQuery(new URLSearchParams(q))
  it('认得的才用，自定义要两头日期都在，否则回到本月', () => {
    expect(read('')).toEqual({ period: 'month' })
    expect(read('flow=last_month&from=2026-01-01')).toEqual({ period: 'last_month' })
    expect(read('flow=custom&from=2026-01-01&to=2026-01-31')).toEqual({ period: 'custom', from: '2026-01-01', to: '2026-01-31' })
    expect(read('flow=custom&from=2026-01-01')).toEqual({ period: 'month' })
    expect(read('flow=24h')).toEqual({ period: 'month' })
  })
  it('从自定义换走时清掉日期', () => {
    expect(periodToQuery({ period: 'all' })).toEqual({ flow: 'all', from: null, to: null })
    expect(periodToQuery({ period: 'month' })).toEqual({ flow: null, from: null, to: null })
  })
})

describe('改自定义日期', () => {
  const range = { from: '2026-12-05', to: '2026-12-10' }
  it('起止颠倒时另一头跟过来；没填完、晚于今天不生效', () => {
    expect(withDay(range, 'from', '2026-12-08', '2026-12-25')).toEqual({ from: '2026-12-08', to: '2026-12-10' })
    expect(withDay(range, 'from', '2026-12-20', '2026-12-25')).toEqual({ from: '2026-12-20', to: '2026-12-20' })
    expect(withDay(range, 'to', '2026-12-01', '2026-12-25')).toEqual({ from: '2026-12-01', to: '2026-12-01' })
    expect(withDay(range, 'to', '', '2026-12-25')).toBeNull()
    expect(withDay(range, 'to', '0002-12-20', '2026-12-25')).toBeNull()
    expect(withDay(range, 'to', '2026-12-26', '2026-12-25')).toBeNull()
  })
})

describe('起止与没有记录的那一截', () => {
  it('记录比所选的晚才开始：从有记录那天写起，并说明', () => {
    const t = { period: 'custom', from: '2026-08-01', to: '2026-09-30', since: '2026-08-17' } as const
    expect(rangeText(t)).toBe('8月17日 – 9月30日')
    expect(sinceNote(t)).toBe('8月17日之前没有记录')
    expect(sinceNote({ ...t, from: '2026-08-17' })).toBeNull()
    expect(sinceNote({ ...t, since: null })).toBeNull()
  })
  it('跨年才写年份，同一天只写一次', () => {
    expect(rangeText({ from: '2025-12-30', to: '2026-01-02', since: '2025-01-01' })).toBe('2025年12月30日 – 2026年1月2日')
    expect(rangeText({ from: '2026-12-25', to: '2026-12-25', since: '2025-01-01' })).toBe('12月25日')
  })
})

describe('图', () => {
  it('纵轴取整刻度，顶不低于最大值', () => {
    expect(byteAxis(20 * GiB)).toEqual({ top: 20 * GiB, labels: ['20 GB', '15 GB', '10 GB', '5 GB', '0'] })
    expect(byteAxis(1.8 * 1024 * GiB)).toEqual({ top: 2 * 1024 * GiB, labels: ['2 TB', '1.5 TB', '1 TB', '0.5 TB', '0'] })
    // 2.52 TB 不跳到 4 TB
    expect(byteAxis(2.52 * 1024 * GiB)).toEqual({ top: 3 * 1024 * GiB, labels: ['3 TB', '2 TB', '1 TB', '0'] })
    expect(byteAxis(45 * GiB).labels).toEqual(['50 GB', '40 GB', '30 GB', '20 GB', '10 GB', '0'])
    expect(byteAxis(0).top).toBeGreaterThan(0)
    for (const v of [1, 999, 1023, 1024, 1023.9 * GiB, 9.5 * GiB]) expect(byteAxis(v).top).toBeGreaterThanOrEqual(v)
  })
  it('柱高、说明与日均（没有流量的日子也算一天）', () => {
    const v = chartView(traffic(), '2026-12-25')
    expect(v.bars.map((x) => [x.upPct, x.downPct])).toEqual([[0, 0], [5, 45], [10, 90]])
    expect(v.bars[2]).toMatchObject({ label: '12月3日 · 20.0 GB', detail: '下行 18.0 GB，上行 2.00 GB' })
    expect(v.average).toBe('10.0 GB')
    expect(v.axis).toEqual(['12月1日', '12月2日', '12月3日'])
  })
  it('今天没过完：标出来，不算进日均；上月和早就结束的自定义没有这一格', () => {
    for (const t of [traffic({ period: 'month' }), traffic({ period: '7d' }), traffic({ to: '2026-12-25' })]) {
      const v = chartView(t, '2026-12-25')
      expect(v.bars.map((x) => x.partial)).toEqual([false, false, true])
      expect(v.bars[2]!.label).toBe('今天到现在 · 20.0 GB')
      expect(v.axis[2]).toBe('今天')
      expect(v.average).toBe('5.00 GB')
    }
    expect(chartView(traffic({ period: 'last_month' }), '2026-12-25').bars.some((x) => x.partial)).toBe(false)
  })
  it('按小时、按月的叫法；没有日均', () => {
    const hour = chartView(traffic({ unit: 'hour', points: [{ at: '2026-12-25T09', ...b(1, 1) }] }), '2026-12-25')
    expect(hour.axis).toEqual(['09:00'])
    expect(hour.average).toBeNull()
    expect(chartView(traffic({ unit: 'month', points: [{ at: '2026-03', ...b(1, 1) }, { at: '2026-04', ...b(1, 1) }] }), '2026-12-25').axis).toEqual(['2026年3月', '2026年4月'])
    expect(chartView(traffic({ points: [] }), '2026-12-25').axis).toEqual([])
  })
})

describe('跟上一段比', () => {
  const of = (over: Partial<NodeTraffic>) => comparison(traffic(over))
  it('本月比上月同期、7 天比上周同期，都不算没过完的今天', () => {
    expect(of({ period: 'month' })).toEqual({
      label: '较上月同期', hint: '12月1日 – 12月2日，比 11月1日 – 11月2日', current: BigInt(10 * GiB), against: { period: 'custom', from: '2026-11-01', to: '2026-11-02' },
    })
    expect(of({ period: '7d', from: '2026-12-26', to: '2027-01-01' })!.against).toEqual({ period: 'custom', from: '2026-12-19', to: '2026-12-24' })
    expect(of({ period: 'month', from: '2027-01-01', to: '2027-01-11' })!.against).toEqual({ period: 'custom', from: '2026-12-01', to: '2026-12-10' })
  })
  it('上月比再前一个月，整月都算', () => {
    expect(of({ period: 'last_month', from: '2026-11-01', to: '2026-11-30' })).toMatchObject({ current: BigInt(30 * GiB), against: { from: '2026-10-01', to: '2026-10-31' } })
  })
  it('比不了的不比：1 号、上月没有那么多天、上一段记录不全、别的时间段', () => {
    expect(of({ period: 'month', to: '2026-12-01' })).toBeNull()
    expect(of({ period: 'month', from: '2026-03-01', to: '2026-03-31', since: '2025-01-01' })).toBeNull()
    expect(of({ period: 'month', from: '2026-03-01', to: '2026-03-29', since: '2025-01-01' })).not.toBeNull()
    expect(of({ period: 'month', since: '2026-11-02' })).toBeNull()
    for (const period of ['today', 'all', 'custom'] as const) expect(of({ period })).toBeNull()
  })
})

describe('节点的本月、上月、累计', () => {
  const all = (to: string, points: Array<[string, number]>) =>
    traffic({ period: 'all', unit: 'month', to, ...b(0, 60), points: points.map(([at, n]) => ({ at, ...b(0, n) })) })
  it('跨年时上月是去年 12 月；上月还没有记录是 null', () => {
    expect(monthFigures(all('2027-01-05', [['2026-12', 50], ['2027-01', 10]]))).toEqual({ month: '10', last: '50', total: '60' })
    expect(monthFigures(all('2026-12-05', [['2026-12', 60]]))).toEqual({ month: '60', last: null, total: '60' })
  })
})

describe('排行', () => {
  it('占比取整，不到 1% 写「<1%」；条形照真实比例，不到 5% 不画', () => {
    expect(sharePct(3n * 10n ** 18n, 9n * 10n ** 18n)).toBe('33%')
    expect(sharePct(96n, 55500n)).toBe('<1%')
    expect(sharePct(0n, 0n)).toBe('—')
    expect(barPct(49n, 1000n)).toBe(0)
    expect(barPct(55n, 1000n)).toBe(5.5)
    expect(barPct(0n, 1000n)).toBe(0)
    expect(barPct(500n, 1000n)).toBe(50)
  })
})

it('字节是数字而不是十进制字符串时不收', () => {
  expect(nodeTrafficSchema.safeParse(traffic()).success).toBe(true)
  expect(nodeTrafficSchema.safeParse({ ...traffic(), total_bytes: 30 }).success).toBe(false)
})

it('节点排行：已删除的合成个数与合计，还在的保持原来的顺序，合计不丢精度', () => {
  const node = (node_id: string, deleted: boolean, total: string) => ({
    node_id, name: node_id, display_name: null, country_code: null, deleted, upload_bytes: '0', download_bytes: total, total_bytes: total,
  })
  const [a, b, c, d] = [node('a', true, '9007199254740993'), node('b', false, '50'), node('c', true, '7'), node('d', false, '3')]
  expect(splitDeleted([a, b, c, d])).toEqual({ live: [b, d], deleted: { nodes: 2, total: 9007199254741000n } })
  expect(splitDeleted([b, d])).toEqual({ live: [b, d], deleted: null })
})

it('按地区合并节点流量：从大到小，没设地区的垫底，合计不丢精度', () => {
  const node = (country_code: string | null, total: string) => ({
    node_id: total, name: 'n', display_name: null, country_code, deleted: false, upload_bytes: '0', download_bytes: total, total_bytes: total,
  })
  expect(regionTraffic([node('JP', '5'), node(null, '99'), node('HK', '9007199254740993'), node('JP', '7'), node('HK', '1')])).toEqual([
    { code: 'HK', nodes: 2, total: 9007199254740994n },
    { code: 'JP', nodes: 2, total: 12n },
    { code: null, nodes: 1, total: 99n },
  ])
})
