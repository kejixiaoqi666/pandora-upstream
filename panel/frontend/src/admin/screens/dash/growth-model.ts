import { formatCount, formatMoney, formatPercent } from '../../../core/format'
import type { Renewals, SourceBy, Sources } from './queries'

/** 每个维度下「没有这一项」的叫法 */
const NONE_LABEL: Record<SourceBy, string> = { channel: '没带标记', referrer: '直接访问', invite: '没带邀请码' }

export interface SourceRowView {
  key: string
  label: string
  /** 没有这一项、其它：灰字 */
  muted: boolean
  /** 邀请码是机器标识，用等宽字 */
  mono: boolean
  signups: string
  paid: string
  revenue: string
  visits: string
}

export interface SourcesView {
  empty: boolean
  rows: SourceRowView[]
  total: SourceRowView
  /** 按邀请码看时才有「打开」一列 */
  showVisits: boolean
  /** 注册不满 30 天的人数提示，没有为空串 */
  note: string
}

const pct = (n: number, d: number) => formatPercent(d > 0 ? n / d : null)

function rowView(r: Sources['rows'][number], by: SourceBy): SourceRowView {
  return {
    key: r.other ? '\u0000other' : r.key,
    label: r.other ? '其它' : r.key || NONE_LABEL[by],
    muted: r.other || r.key === '',
    mono: by === 'invite' && !r.other && r.key !== '',
    signups: formatCount(r.signups),
    paid: r.signups > 0 ? `${formatCount(r.paid)} · ${pct(r.paid, r.signups)}` : formatCount(r.paid),
    revenue: formatMoney(r.revenue_30d),
    visits: formatCount(r.visits),
  }
}

/** 把 `GET v1/dashboard/sources` 变成表格行：付费列带占注册的比例，空来源按维度起名 */
export function sourcesView(s: Sources): SourcesView {
  const total = rowView({ ...s.total, key: '\u0000total' }, s.by)
  return {
    empty: s.rows.length === 0,
    rows: s.rows.map((r) => rowView(r, s.by)),
    total: { ...total, label: '合计', muted: false, mono: false },
    showVisits: s.by === 'invite',
    note: s.maturing > 0 ? `其中 ${formatCount(s.maturing)} 人注册还不满 30 天，付的钱还在累计` : '',
  }
}

export interface RenewalRowView {
  key: string
  label: string
  periods: string
  renewed: string
  rate: string
  observing: boolean
}

/** `week_start`（YYYY-MM-DD，周一）→「12-14 – 12-20」 */
function weekLabel(start: string): string {
  const first = new Date(`${start}T00:00:00Z`)
  const last = new Date(first.getTime() + 6 * 86_400_000)
  const md = (t: Date) => t.toISOString().slice(5, 10)
  return `${md(first)} – ${md(last)}`
}

/** 把 `GET v1/dashboard/renewals` 变成表格行：新的一周在上面；一期都没有的周不列 */
export function renewalsView(r: Renewals): { empty: boolean; rows: RenewalRowView[] } {
  const rows = r.batches
    .filter((b) => b.periods > 0)
    .map((b) => ({
      key: b.week_start,
      label: weekLabel(b.week_start),
      periods: formatCount(b.periods),
      renewed: formatCount(b.renewed),
      rate: pct(b.renewed, b.periods),
      observing: b.observing,
    }))
    .reverse()
  return { empty: rows.length === 0, rows }
}
