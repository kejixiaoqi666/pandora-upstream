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

// ---------------------------------------------------------------------------
// 导出：发卡网用的纯文本（一行一条链接）与自己对账的表格（朋友版原有，12-03 重写分销页时漏掉后补回）
// ---------------------------------------------------------------------------

/** 有链接的才算（已停用的、站点没配分销域名时 link 是空串） */
export const usableLinks = (items: readonly Pick<ResellerItem, 'link'>[]): string[] => items.map((i) => i.link).filter((l) => l !== '')

/** 一行一条链接，末尾带换行；没有能用的链接时是空串 */
export function linksText(items: readonly Pick<ResellerItem, 'link'>[]): string {
  const links = usableLinks(items)
  return links.length ? `${links.join('\n')}\n` : ''
}

/** 自己对账的表：备注、链接、套餐、状态、到期、已用流量、总流量、开通时间（日期按 dateText 显示） */
export function csvRows(items: readonly ResellerItem[], dateText: (iso: string) => string): string[][] {
  return [
    ['备注', '链接', '客户账号', '套餐', '状态', '到期', '已用流量', '总流量', '开通时间'],
    ...items.map((i) => [
      i.label,
      i.link,
      i.account_email,
      i.plan_name,
      STATE_TEXT[i.state],
      i.state === 'pending' ? '客户第一次用时开始算' : i.period_end ? dateText(i.period_end) : '永久有效',
      gb(i.traffic_used),
      i.traffic_limit === null ? '不限' : gb(i.traffic_limit),
      dateText(i.created_at),
    ]),
  ]
}

/** 文件名：分销-20261203-1430-链接.txt（本机时间） */
export function exportName(now: Date, suffix: string): string {
  const p = (n: number) => String(n).padStart(2, '0')
  return `分销-${now.getFullYear()}${p(now.getMonth() + 1)}${p(now.getDate())}-${p(now.getHours())}${p(now.getMinutes())}-${suffix}`
}

/** 一条能用的链接都没有时说为什么：一份都没有、全是已停用的；否则是站点没配分销域名（Go 列表此时 link 为空串） */
export function noLinksText(items: readonly Pick<ResellerItem, 'state'>[]): string {
  if (items.length === 0) return '没有符合条件的订阅。'
  return items.every((i) => i.state === 'ended')
    ? '这些订阅都已停用，没有能用的链接。'
    : '暂时拿不到链接：站点还没配好分销专用的域名，请联系客服。配好后链接会自动出现。'
}

/**
 * 列表的勾选：逐份勾（记着每份能不能续，续费只算能续的）；或「全选」当前筛选的全部份（跨页），再点掉的算排除。
 * 换筛选、换搜索时清空。
 */
export type Selection = { all: false; picked: ReadonlyMap<string, boolean> } | { all: true; excluded: ReadonlySet<string> }

export const NO_SELECTION: Selection = { all: false, picked: new Map() }

export const isPicked = (sel: Selection, id: string) => (sel.all ? !sel.excluded.has(id) : sel.picked.has(id))

/** 点一份的勾选框：逐份时勾上或取消；全选时取消就是排除、再点回来就是不排除 */
export function togglePick(sel: Selection, id: string, renewable: boolean): Selection {
  if (sel.all) {
    const excluded = new Set(sel.excluded)
    if (excluded.has(id)) excluded.delete(id)
    else excluded.add(id)
    return { all: true, excluded }
  }
  const picked = new Map(sel.picked)
  if (picked.has(id)) picked.delete(id)
  else picked.set(id, renewable)
  return { all: false, picked }
}

/** 选了几份：全选时 = 当前筛选的总数 − 排除的 */
export const pickedCount = (sel: Selection, total: number) => (sel.all ? Math.max(total - sel.excluded.size, 0) : sel.picked.size)

/** 刚开的一批按开通时的顺序排（第 1 行对应第 1 个备注）；列表接口是新开的在前、同一批内倒序 */
export function inOpenOrder<T extends { id: string }>(items: readonly T[], ids: readonly string[]): T[] {
  const at = new Map(ids.map((id, i) => [id, i]))
  return [...items].sort((a, b) => (at.get(a.id) ?? 0) - (at.get(b.id) ?? 0))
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
