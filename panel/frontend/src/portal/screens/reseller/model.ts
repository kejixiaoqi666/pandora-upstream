import { formatMoney } from '../../../core/format'

// ---------------------------------------------------------------------------
// 分销中心的纯函数：分销价、备注、从文件或粘贴里找链接、导出、状态说法。
// 口径照后端：分销价 = 零售价 ×（10000 − 折扣万分比）/ 10000，向下取到分（order/service/reseller.go 的 resellerPrice）；
// 一次最多开 / 续 200 份（ResellerBatchMax）；每份备注最多 16 字（subscription 的 MaxLabelRunes）。
// ---------------------------------------------------------------------------

export const BATCH_MAX = 200
export const LABEL_MAX = 16
export const BRAND_MAX = 40
/** 一次读接口最多 500 份（subscription 的 ResellerPageMax） */
export const PAGE_MAX = 500

export const STATES = ['pending', 'live', 'expired', 'ended'] as const
export type ItemState = (typeof STATES)[number]

export const STATE_VIEW: Readonly<Record<ItemState, { label: string; tone: 'info' | 'ok' | 'warn' | 'neutral'; hint: string }>> = {
  pending: { label: '待激活', tone: 'info', hint: '客户还没用过，第一次在 App 里更新这条链接时才开始计时' },
  live: { label: '在用', tone: 'ok', hint: '' },
  expired: { label: '已到期', tone: 'warn', hint: '到期 30 天内还能续' },
  ended: { label: '已停用', tone: 'neutral', hint: '已销毁或过了续费期，链接不再能用' },
}

/** 分销单价（分）：零售价打统一折扣，向下取到分 */
export function resellerUnit(retailCents: number, discountBP: number): number {
  return Math.floor((retailCents * (10000 - discountBP)) / 10000)
}

/** 「打 8 折」「不打折」 */
export function discountText(bp: number): string {
  if (bp <= 0) return '不打折'
  return `打 ${Number(((10000 - bp) / 1000).toFixed(2))} 折`
}

const runeLen = (s: string) => [...s].length

export type LabelMode = 'none' | 'seq' | 'lines'

/**
 * 一批的备注：none 不写；seq 按「前缀 + 序号」（序号按份数补零）；lines 每行一个（空行留空、行数不能比份数多）。
 * 返回备注数组（长度 = 份数或更少）或错误文案。
 */
export function buildLabels(mode: LabelMode, count: number, prefix: string, lines: string): { labels: string[] } | { error: string } {
  if (mode === 'none') return { labels: [] }
  if (mode === 'seq') {
    const p = prefix.trim()
    const width = String(count).length
    const labels = Array.from({ length: count }, (_, i) => `${p}${String(i + 1).padStart(width, '0')}`)
    const bad = labels.find((l) => runeLen(l) > LABEL_MAX)
    return bad ? { error: `备注最多 ${LABEL_MAX} 个字：前缀太长了` } : { labels }
  }
  const labels = lines.split(/\r?\n/).map((l) => l.trim())
  while (labels.length > 0 && labels[labels.length - 1] === '') labels.pop()
  if (labels.length > count) return { error: `填了 ${labels.length} 行备注，比份数（${count}）多` }
  const i = labels.findIndex((l) => runeLen(l) > LABEL_MAX)
  if (i >= 0) return { error: `第 ${i + 1} 行备注超过 ${LABEL_MAX} 个字` }
  return { labels }
}

/** 份数输入：1–200 的整数，否则回错误 */
export function parseCount(text: string): { count: number } | { error: string } {
  const t = text.trim()
  const n = /^\d+$/.test(t) ? Number(t) : NaN
  if (!Number.isInteger(n) || n < 1 || n > BATCH_MAX) return { error: `一次开 1–${BATCH_MAX} 份` }
  return { count: n }
}

/**
 * 从粘贴的文字或上传的文件（txt、csv、发卡网导出的卡密表）里找出全部链接：每段以 http(s):// 开头、到空白 / 引号 / 逗号为止，
 * 去掉结尾的标点，按出现顺序去重。
 */
export function extractLinks(text: string): string[] {
  const found = text.match(/https?:\/\/[^\s"',;，；<>]+/gi) ?? []
  const out: string[] = []
  const seen = new Set<string>()
  for (const raw of found) {
    const link = raw.replace(/[.)\]}>。]+$/, '')
    if (!seen.has(link)) {
      seen.add(link)
      out.push(link)
    }
  }
  return out
}

export interface ExportItem {
  label: string
  plan_name: string
  state: ItemState
  period_end: string | null
  link: string
  traffic_used: number
  traffic_limit: number | null
  created_at: string
}

/** 发卡网批量添加卡密用：一行一条链接（没有链接的跳过） */
export function linksText(items: readonly ExportItem[]): string {
  const links = items.map((i) => i.link).filter((l) => l !== '')
  return links.length ? `${links.join('\n')}\n` : ''
}

const GIB = 1024 ** 3
const gib = (b: number) => `${Number((b / GIB).toFixed(2))}G`

/** 自己留底用的表：备注、链接、套餐、状态、到期、已用 / 总量、开通时间 */
export function csvRows(items: readonly ExportItem[], dateText: (iso: string) => string): string[][] {
  return [
    ['备注', '链接', '套餐', '状态', '到期', '已用流量', '总流量', '开通时间'],
    ...items.map((i) => [
      i.label,
      i.link,
      i.plan_name,
      STATE_VIEW[i.state].label,
      i.state === 'pending' ? '客户第一次用时开始计时' : i.period_end ? dateText(i.period_end) : '长期有效',
      gib(i.traffic_used),
      i.traffic_limit === null ? '不限' : gib(i.traffic_limit),
      dateText(i.created_at),
    ]),
  ]
}

/** 列表里的流量一句话 */
export function trafficText(used: number, limit: number | null): string {
  return limit === null ? `已用 ${gib(used)} · 不限` : `已用 ${gib(used)} / ${gib(limit)}`
}

/** 开一批的金额说明 */
export function openSummary(unit: number, count: number, balance: number): { total: number; short: number; text: string } {
  const total = unit * count
  const short = Math.max(0, total - balance)
  const text = short > 0 ? `合计 ${formatMoney(total)}，余额还差 ${formatMoney(short)}` : `合计 ${formatMoney(total)}，从余额里扣`
  return { total, short, text }
}

/** 导出文件名：分销-<日期>-<后缀> */
export function exportName(now: Date, suffix: string): string {
  const p = (n: number) => String(n).padStart(2, '0')
  return `分销-${now.getFullYear()}${p(now.getMonth() + 1)}${p(now.getDate())}-${p(now.getHours())}${p(now.getMinutes())}-${suffix}`
}

const LENGTH: Readonly<Record<string, string>> = { '1m': '1 个月', '3m': '3 个月', '6m': '半年', '12m': '1 年', '24m': '2 年', '36m': '3 年' }

/** 价格档的「买多久」：订阅套餐写时长，一次性写有效天数 */
export function priceLength(p: { billing_interval: string; interval_count: number; validity_days: number | null }, periodKey: string): string {
  if (p.billing_interval === 'one_time') return p.validity_days === null ? '一次性 · 永久有效' : `一次性 · 有效 ${p.validity_days} 天`
  return LENGTH[periodKey] ?? `${p.interval_count} ${p.billing_interval === 'year' ? '年' : '个月'}`
}

/** 从上传的备注文件里取每行第一格（txt 一行一个；csv 取第一列，去掉引号） */
export function labelsFromFile(text: string): string {
  return text
    .replace(/^\uFEFF/, '')
    .split(/\r?\n/)
    .map((line) => (line.split(/[,\t]/)[0] ?? '').trim().replace(/^"(.*)"$/, '$1'))
    .join('\n')
}
