import { gb } from '../common/catalog'
import type { NodeShopItem } from '../common/node-shop'
import { day, money, periodLabel, type Naming } from '../common/purchase'
import { RENEWAL_NEEDS_PLAN_TEXT, type QuoteRow } from '../common/quote-schema'
import type { Subscription } from '../common/subscriptions'
import type { ConfirmCopy } from './copy'

// ---------------------------------------------------------------------------
// 买（或续）独立节点的确认页文字（#/checkout?node=<商品>）。金额全取报价行；续费看报价行的 previous_end。
// 买的节点每月流量单独算、按购买日清零、不占订阅的流量，用完只停这个节点（用户 2026-12-02 定）。
// ---------------------------------------------------------------------------
interface NodeCopyCtx {
  /** 商品；商店里找不到（刚下架）时为 undefined，名字退回 name */
  item: NodeShopItem | undefined
  name: string
  row: QuoteRow
  /** 节点放进的那份订阅；续费是原来那份，新买是选的那份；还没有可放的为 null */
  place: Subscription | null
  naming: Naming
  now: Date
}

export function nodeConfirmCopy({ item, name, row, place, naming, now }: NodeCopyCtx): ConfirmCopy {
  const renewal = row.previous_end !== null
  const verb = renewal ? '续费' : '购买'
  const limit = item?.traffic_bytes ?? null
  const where = place ? naming.who(place) : null
  const traffic =
    limit === null
      ? '用的流量记在放它的那份订阅上；那份订阅到期或流量用完时，这个节点也跟着停，换一份订阅放就能接着用。'
      : `流量单独算：每月 ${gb(limit)}，从付款那天起每月清零，不占订阅的流量；用完只停这个节点，订阅照常用，清零后接着用。`
  const callout = renewal
    ? [
        `续费后到期日往后顺延，还放在${where ?? '原来那份订阅'}里，节点和链接都不变。`,
        ...(limit === null ? [] : [`流量照旧每月按购买日清零，续费不会清掉这一期已用的流量。`]),
      ]
    : [`付款后这个节点放进${where ?? '你的一份订阅'}，只出现在这份订阅的链接里；在 App 里更新一下就能用，到期自动消失。`, traffic]
  const notes: ConfirmCopy['notes'] = ['买独立节点不能用优惠码。', '只能自己用，不能转给别人。']
  if (row.renewal_needs_plan && row.renewal_needs_plan_reason) notes.unshift(RENEWAL_NEEDS_PLAN_TEXT[row.renewal_needs_plan_reason])
  return {
    title: renewal ? '续费独立节点' : '买独立节点',
    verb,
    item: { name, facts: limit === null ? '流量记在订阅上' : `每月 ${gb(limit)} 流量 · 按购买日清零`, pill: renewal ? `用到 ${day(row.previous_end!, now)}` : undefined },
    callout,
    rows: [
      ...(place ? [{ k: '放进', v: naming.dn(place) }] : []),
      { k: `${name} · ${periodLabel(row.interval, row.interval_count)}`, v: money(row.subtotal) },
      ...(row.period_end ? [{ k: '到期日', v: renewal ? `${day(row.previous_end!, now)} → ${day(row.period_end, now)}` : `用到 ${day(row.period_end, now)}` }] : []),
    ],
    notes,
  }
}
