import { formatMoney } from '../../../core/format'
import { gb } from '../common/catalog'
import type { DestroyPreview, ResellerItem, ResellerState } from './schemas'

// ---------------------------------------------------------------------------
// 分销中心的纯逻辑（数字口径照 Go，文案照用户端叫法：卖出去的叫「订阅」，地址叫「链接」）
// ---------------------------------------------------------------------------

/** 一次开、续最多几份（Go order ResellerBatchMax） */
export const BATCH_MAX = 200
/** 一次最多认几条链接（Go subscription ResellerResolveMax） */
export const LINKS_MAX = 500
/** 备注最多几个字（Go subscription MaxLabelRunes） */
export const LABEL_MAX = 16
/** 品牌名最多几个字（Go reseller brandMax） */
export const BRAND_MAX = 40
/** 折扣上限（Go settings ResellerDiscountBPMax，最多打一折） */
const DISCOUNT_BP_MAX = 9000

export const STATE_TEXT: Readonly<Record<ResellerState, string>> = {
  pending: '待激活',
  live: '使用中',
  expired: '已过期',
  ended: '已停用',
}

export const STATE_TONE: Readonly<Record<ResellerState, 'brand' | 'ok' | 'warn' | 'neutral'>> = {
  pending: 'brand',
  live: 'ok',
  expired: 'warn',
  ended: 'neutral',
}

/** 生效折扣的说法：0 是「按零售价」，1500 是「8.5 折」 */
export function discountText(bp: number): string {
  if (bp <= 0) return '按零售价'
  const zhe = (10000 - Math.min(bp, DISCOUNT_BP_MAX)) / 1000
  return `${Number(zhe.toFixed(2))} 折`
}

/** 分销单价（分）：零售价 ×（10000 − 折扣）÷ 10000，向零截断到分（Go order resellerPrice 的 Truncate(2)） */
export function resellerUnitPrice(retail: number, bp: number): number {
  const off = Math.min(Math.max(bp, 0), DISCOUNT_BP_MAX)
  return Math.trunc((retail * (10000 - off)) / 10000)
}

/** 粘贴来的多行文字：按行拆、去空白、去空行 */
const lines = (text: string) =>
  text
    .split(/\r?\n/)
    .map((l) => l.trim())
    .filter((l) => l !== '')

/**
 * 批量开的份数与备注：备注每行一个，按顺序给每一份。
 * 份数要 1–200 的整数；备注行数不能多于份数、每行不超过 16 个字（Go 多出的会忽略，这里先拦下免得白写）。
 */
export function parseOpen(countText: string, labelsText: string): { count: number; labels: string[] } | { error: { count?: string; labels?: string } } {
  const count = Number(countText.trim())
  if (!Number.isInteger(count) || count < 1 || count > BATCH_MAX) return { error: { count: `一次开 1–${BATCH_MAX} 份` } }
  const labels = lines(labelsText)
  if (labels.length > count) return { error: { labels: `备注有 ${labels.length} 行，比份数多；每行对应一份` } }
  const long = labels.findIndex((l) => [...l].length > LABEL_MAX)
  if (long >= 0) return { error: { labels: `第 ${long + 1} 行备注超过 ${LABEL_MAX} 个字` } }
  return { count, labels }
}

/** 按链接续费：每行一条（也认空格、逗号分隔），去重；最多 500 条 */
export function parseLinks(text: string): { links: string[] } | { error: string } {
  const links = [...new Set(text.split(/[\s,，]+/).filter((l) => l !== ''))]
  if (links.length === 0) return { error: '贴上要续费的链接，每行一条' }
  if (links.length > LINKS_MAX) return { error: `一次最多 ${LINKS_MAX} 条链接` }
  return { links }
}

/** 列表里一份的流量：「已用 3.2G / 100G」，不限写「已用 3.2G · 不限流量」 */
export function trafficText(item: Pick<ResellerItem, 'traffic_limit' | 'traffic_used'>): string {
  return item.traffic_limit === null ? `已用 ${gb(item.traffic_used)} · 不限流量` : `已用 ${gb(item.traffic_used)} / ${gb(item.traffic_limit)}`
}

/** 链接末尾 8 位（列表上认链接用，不整条露出） */
export const linkTail = (link: string) => (link.length > 8 ? `…${link.slice(-8)}` : link)

/**
 * 销毁前的预估怎么说（Go order PreviewResellerDestroy）：
 * 还没被客户用过的原数退回；flat_window 激活后 7 天内全退、之后不退，写还剩几天；prorated 按没用完的部分退。
 */
export function refundRule(p: DestroyPreview): string {
  if (p.activation_pending) return '客户还没用过，原数退回'
  if (p.rule === 'prorated') return '按没用完的部分退'
  const secs = p.window_remaining_seconds ?? 0
  if (secs <= 0) return '激活已超过 7 天，销毁不退钱'
  return `激活后 7 天内全退，还剩 ${Math.ceil(secs / 86400)} 天`
}

/** 销毁确认弹窗的后果一句：写明退多少到余额 */
export function destroyConsequence(p: DestroyPreview): string {
  return p.refund > 0
    ? `链接马上失效，客户不能再用。预计退回 ${formatMoney(p.refund)} 到余额（${refundRule(p)}）。`
    : `链接马上失效，客户不能再用。这一份不退钱（${refundRule(p)}）。`
}

/** 这一份还能不能做这些事：已停用的什么都不能；一次性套餐不能续；过期的不能换链接（Go ResellerRotate 只许在用的，待激活也算） */
export function itemActions(item: Pick<ResellerItem, 'state' | 'plan_id'>, oneTimePlans: ReadonlySet<string>) {
  const alive = item.state !== 'ended'
  return {
    renew: alive && !oneTimePlans.has(item.plan_id),
    rotate: item.state === 'live' || item.state === 'pending',
    destroy: alive,
  }
}
