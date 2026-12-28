import { EMPTY_VALUE, formatCount, formatMoney, formatPercent } from '../../../core/format'
import type { Sales } from './queries'

const KIND_LABEL = { new: '新购', renewal: '续费', upgrade: '换套餐', boost: '流量加油包' } as const

export interface SalesView {
  empty: boolean
  total: string
  /** 订单类型：金额占比，最少画 2% 宽免得看不见 */
  kinds: { key: string; label: string; amount: string; share: string; widthPct: number }[]
  plans: { key: string; name: string; amount: string; share: string; barPct: number }[]
  /** 续费占销售额，零售与分销进货分开算（分销进货是经销商批量开通，混在一起会把零售的续费占比压低）；没有销售为 null */
  renewalShare: { retail: string; reseller: string } | null
  expiring: { key: string; label: string; count: string; estimate: string; note: string }[]
}

/** 把 `GET v1/dashboard/sales` 变成两张卡要画的行；占比按金额，套餐条按最高的那个套餐定满宽 */
export function salesView(s: Sales): SalesView {
  const total = s.kinds.reduce((sum, k) => sum + k.amount, 0)
  const share = (n: number) => formatPercent(total > 0 ? n / total : null)
  const kinds = s.kinds
    .filter((k) => k.amount > 0)
    .map((k) => ({
      key: k.kind,
      label: KIND_LABEL[k.kind],
      amount: formatMoney(k.amount),
      share: share(k.amount),
      widthPct: total > 0 ? Math.max(2, (k.amount / total) * 100) : 0,
    }))
  const top = s.plans.reduce((max, p) => Math.max(max, p.amount), 0)
  const plans = s.plans.map((p) => ({
    key: p.plan_id ?? 'other',
    name: p.name,
    amount: formatMoney(p.amount),
    share: share(p.amount),
    barPct: top > 0 ? (p.amount / top) * 100 : 0,
  }))
  const channelShare = (channel: 'retail' | 'reseller') => {
    const c = s.channels.find((x) => x.channel === channel)
    return c && c.sales > 0 ? formatPercent(c.renewal / c.sales) : '没有销售'
  }
  return {
    empty: total === 0,
    total: formatMoney(total),
    kinds,
    plans,
    renewalShare: total > 0 ? { retail: channelShare('retail'), reseller: channelShare('reseller') } : null,
    expiring: s.expiring.map((b) => ({
      key: String(b.within_days),
      label: `${b.within_days} 天内到期`,
      count: formatCount(b.count),
      estimate: b.estimate_amount > 0 ? formatMoney(b.estimate_amount) : EMPTY_VALUE,
      note: b.no_history > 0 ? `其中 ${formatCount(b.no_history)} 份没有付费记录，没算进去` : '',
    })),
  }
}
