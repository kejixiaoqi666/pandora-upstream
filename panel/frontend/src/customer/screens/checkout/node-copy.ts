import { formatDate } from '../../../core/format'
import { gb } from '../common/catalog'
import type { NodeShopItem } from '../common/node-shop'
import { money, periodLabel, type Naming } from '../common/purchase'
import { RENEWAL_NEEDS_PLAN_TEXT, type QuoteRow } from '../common/quote-schema'
import type { Subscription } from '../common/subscriptions'
import type { ConfirmCopy } from './copy'

// ---------------------------------------------------------------------------
// 买（或续）独立节点的确认页文字（#/checkout?node=<商品>）。金额全取报价行；续费看报价行的 previous_end。
// 买的节点每月流量单独算、按购买日清零、不占订阅的流量，用完只停这个节点（用户 2026-12-02 定）。
// 日期和选购卡、我的独立节点（common/node-shop.ts）一样写 2027-01-12，按站点时区（docs/style/display.md「时间」）。
// ---------------------------------------------------------------------------
interface NodeCopyCtx {
  /** 商品；商店里找不到（刚下架）时为 undefined，名字退回 name */
  item: NodeShopItem | undefined
  name: string
  row: QuoteRow
  /** 节点放进的那份订阅；续费是原来那份，新买是选的那份；还没有可放的为 null */
  place: Subscription | null
  naming: Naming
  /** 站点时区（useSiteTimeZone()） */
  timeZone?: string
}

export function nodeConfirmCopy({ item, name, row, place, naming, timeZone }: NodeCopyCtx): ConfirmCopy {
  const renewal = row.previous_end !== null
  const verb = renewal ? '续费' : '购买'
  const limit = item?.traffic_bytes ?? null
  // 流量怎么算是买节点最容易想错的一处，完整规则只在这里写一次
  const notes: ConfirmCopy['notes'] = [
    limit === null
      ? '流量记在放它的那份订阅上；那份到期或用完，这个节点也跟着停。'
      : renewal
        ? '续费不会清掉这一期已用的流量。'
        : `每月 ${gb(limit)} 单独算，从付款那天起每月清零，不占订阅的流量；用完只停这个节点。`,
    '只能自己用，不能转给别人。',
  ]
  if (row.renewal_needs_plan && row.renewal_needs_plan_reason) notes.unshift(RENEWAL_NEEDS_PLAN_TEXT[row.renewal_needs_plan_reason])
  return {
    title: renewal ? '续费独立节点' : '买独立节点',
    verb,
    item: { name, facts: limit === null ? '流量记在订阅上' : `每月 ${gb(limit)} 流量`, pill: renewal ? `用到 ${formatDate(row.previous_end, timeZone)}` : undefined },
    rows: [
      ...(place ? [{ k: '放进', v: naming.dn(place) }] : []),
      { k: `${name} · ${periodLabel(row.interval, row.interval_count)}`, v: money(row.subtotal) },
      ...(row.period_end ? [{ k: '到期日', v: renewal ? `${formatDate(row.previous_end, timeZone)} → ${formatDate(row.period_end, timeZone)}` : `用到 ${formatDate(row.period_end, timeZone)}` }] : []),
    ],
    notes,
  }
}
