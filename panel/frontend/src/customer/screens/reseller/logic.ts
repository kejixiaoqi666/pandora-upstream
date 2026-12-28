import { formatMoney, trimDecimals } from '../../../core/format'
import type { StatusTagTone } from '../../../ui'
import { gb } from '../common/catalog'
import type { DestroyPreview, RenewQuote, ResellerItem, ResellerState } from './schemas'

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
// TG_MAX 是 TG 群链接长度上限，和后端 tglink.MaxLen 一致
export const TG_MAX = 200
// TG_LABEL_MAX 是导入页加群按钮文字的长度上限，和后端 telegramLabelMax、00252 的 CHECK 一致
export const TG_LABEL_MAX = 20
// TG_LABEL_DEFAULT 是没填按钮文字时导入页显示的，与 customer/import/ImportPage.tsx 同字
export const TG_LABEL_DEFAULT = '加入 Telegram 群'
// RENEW_URL_MAX 是续费链接长度上限，和后端 renewURLMax、00255 的 CHECK 一致
export const RENEW_URL_MAX = 500
/** 自定义线路最多几条、每条几个字（Go reseller customLinesMax、customLineMaxLen） */
export const CUSTOM_LINES_MAX = 3
export const CUSTOM_LINE_MAX = 30

/** 自定义线路要提交的内容：每格去掉首尾空白，空格丢掉（同 Go 的规整），顺序不变 */
export function customLinesBody(values: readonly string[]): string[] {
  return values.map((v) => v.trim()).filter((v) => v !== '')
}
/** 折扣上限（Go settings ResellerDiscountBPMax，最多打一折） */
const DISCOUNT_BP_MAX = 9000

export const STATE_TEXT: Readonly<Record<ResellerState, string>> = {
  pending: '待激活',
  live: '使用中',
  expired: '已过期',
  ended: '已停用',
}

// 状态颜色照 design-spec 第 3 节：使用中绿、待激活蓝（等客户第一次用）、已过期红（同「我的套餐」）、已停用灰
export const STATE_TONE: Readonly<Record<ResellerState, StatusTagTone>> = {
  pending: 'info',
  live: 'ok',
  expired: 'danger',
  ended: 'neutral',
}

/** 生效折扣的说法：0 是「按零售价」，1500 是「8.5 折」 */
export function discountText(bp: number): string {
  if (bp <= 0) return '按零售价'
  const zhe = (10000 - Math.min(bp, DISCOUNT_BP_MAX)) / 1000
  return `${trimDecimals(zhe, 2)} 折`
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

/** 续到哪天：用过的写日期（各份不同写一段），没用过的从第一次用时起算 */
export function renewUntil(q: Pick<RenewQuote, 'count' | 'pending' | 'earliest_end' | 'latest_end'>, day: (iso: string) => string): { main: string; more?: string } {
  if (!q.earliest_end || !q.latest_end) return { main: '加一期，第一次用时起算' }
  const from = day(q.earliest_end)
  const to = day(q.latest_end)
  return {
    main: from === to ? from : `${from} 至 ${to}`,
    more: q.pending > 0 ? `另有 ${q.pending} 份没用过，第一次用时起算` : undefined,
  }
}

/** 列表里一份的流量：「已用 3.2G / 100G」，不限写「已用 3.2G · 不限流量」 */
export function trafficText(item: Pick<ResellerItem, 'traffic_limit' | 'traffic_used'>): string {
  return item.traffic_limit === null ? `已用 ${gb(item.traffic_used)} · 不限流量` : `已用 ${gb(item.traffic_used)} / ${gb(item.traffic_limit)}`
}

/** 列表里挨着流量条的短写法：「3.2G / 100G」 */
export function trafficShort(item: Pick<ResellerItem, 'traffic_limit' | 'traffic_used'>): string {
  return `${gb(item.traffic_used)} / ${item.traffic_limit === null ? '不限' : gb(item.traffic_limit)}`
}

/** 卡片上的剩余时间：待激活写「首次使用起算」；永久写「永久」；在用写剩几天（不到一天写不到 1 天）；过期写过期几天；停用写已停用 */
export function remainText(item: Pick<ResellerItem, 'state' | 'period_end'>, now = Date.now()): string {
  if (item.state === 'ended') return '已停用'
  if (item.state === 'pending') return '首次使用起算'
  if (!item.period_end) return '永久'
  const ms = Date.parse(item.period_end) - now
  if (ms <= 0) return `已过期 ${Math.max(1, Math.floor(-ms / 86400000))} 天`
  const days = Math.floor(ms / 86400000)
  return days < 1 ? '不到 1 天' : `剩 ${days} 天`
}

/** 订阅 id 的前 8 位（卡片上认一份用） */
/** 卡片上的短 ID：取末 8 位（UUIDv7 前 8 位是时间戳，同一天开的都一样，分不出来）；详情与导出给完整 ID */
export const shortId = (id: string) => id.slice(-8)

/** 剩余时间的提醒色：过期红、3 天内到期黄 */
export function remainTone(item: Pick<ResellerItem, 'state' | 'period_end'>, now = Date.now()): 'bad' | 'warn' | '' {
  if (item.state === 'expired') return 'bad'
  if (item.state !== 'live' || !item.period_end) return ''
  const ms = Date.parse(item.period_end) - now
  return ms <= 0 ? 'bad' : ms < 3 * 86400000 ? 'warn' : ''
}

/** 流量用掉的比例（0–1）；不限流量为 null */
export function trafficRatio(item: Pick<ResellerItem, 'traffic_limit' | 'traffic_used'>): number | null {
  if (item.traffic_limit === null || item.traffic_limit <= 0) return null
  return Math.min(1, Math.max(0, item.traffic_used / item.traffic_limit))
}

/** 卡片「复制」的内容：账号、密码（客户改过就不给）、链接，一项一行 */
export function cardText(item: Pick<ResellerItem, 'account_email' | 'account_password' | 'link'>): string {
  const out: string[] = []
  if (item.account_email) out.push(`账号：${item.account_email}`)
  if (item.account_email && item.account_password) out.push(`密码：${item.account_password}`)
  if (item.link) out.push(`订阅链接：${item.link}`)
  return out.join('\n')
}

// ---------------------------------------------------------------------------
// 导出：发卡网（独角鲸、异次元等）批量导入卡密用的 txt（一张卡一行，内容和分隔符自选），与带全部字段的 csv
// ---------------------------------------------------------------------------

export type TxtContent = 'account' | 'link' | 'both'
export const TXT_CONTENTS: readonly { value: TxtContent; label: string }[] = [
  { value: 'account', label: '账号+密码' },
  { value: 'link', label: '链接' },
  { value: 'both', label: '账号+密码+链接' },
]
export const TXT_SEPARATORS: readonly { value: string; label: string }[] = [
  { value: '----', label: '----' },
  { value: ' ', label: '空格' },
  { value: '|', label: '|' },
]

/**
 * 一张卡一行：要账号的必须有账号和密码（客户自己改过密码的拿不到，跳过），要链接的必须有链接（已停用的没有）。
 * 返回文本（末尾带换行，没有一行时为空串）与跳过的份数。
 */
export function exportTxt(
  items: readonly Pick<ResellerItem, 'account_email' | 'account_password' | 'link'>[],
  content: TxtContent,
  sep: string,
): { text: string; lines: number; skipped: number } {
  const rows: string[] = []
  for (const i of items) {
    const acct = i.account_email && i.account_password ? [i.account_email, i.account_password] : null
    if (content !== 'link' && !acct) continue
    if (content !== 'account' && !i.link) continue
    rows.push((content === 'link' ? [i.link] : content === 'account' ? acct! : [...acct!, i.link]).join(sep))
  }
  return { text: rows.length ? `${rows.join('\n')}\n` : '', lines: rows.length, skipped: items.length - rows.length }
}

/** 全部字段的表：备注、订阅 id、客户账号、密码、链接、套餐、状态、到期、已用流量、总流量、开通时间、最近更新 */
export function csvRows(items: readonly ResellerItem[], dateText: (iso: string) => string): string[][] {
  return [
    ['备注', '订阅ID', '客户账号', '密码', '链接', '套餐', '状态', '到期', '已用流量', '总流量', '开通时间', '最近更新'],
    ...items.map((i) => [
      i.label,
      i.id,
      i.account_email,
      i.account_email ? (i.account_password ?? '客户已改密') : '',
      i.link,
      i.plan_name,
      STATE_TEXT[i.state],
      i.state === 'pending' ? '客户第一次用时开始算' : i.period_end ? dateText(i.period_end) : '永久有效',
      gb(i.traffic_used),
      i.traffic_limit === null ? '不限' : gb(i.traffic_limit),
      dateText(i.created_at),
      i.last_fetched_at ? dateText(i.last_fetched_at) : '',
    ]),
  ]
}

/** 文件名：分销-20261203-1430-卡密.txt（本机时间） */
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

/** 链接末尾 8 位（重置链接时认旧链接用，不整条露出） */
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

/** 暂停标签的文字（12-08）：没暂停为 null */
export function pausedTag(item: Pick<ResellerItem, 'paused_by'>): string | null {
  switch (item.paused_by) {
    case 'system':
      return '已暂停 · 长期未用'
    case 'reseller':
      return '已暂停'
    case 'admin':
      return '平台暂停'
    default:
      return null
  }
}

/** 列表里一份只挂一个标签：暂停中的写暂停（还剩几天写在旁边，看得出原来是什么状态），其余写状态；两个都挂会把名字挤没 */
export function listTag(item: Pick<ResellerItem, 'state' | 'paused_by'>): { tone: StatusTagTone; text: string } {
  if (item.paused_by && item.state !== 'ended') return { tone: 'warn', text: item.paused_by === 'admin' ? '平台暂停' : '已暂停' }
  return { tone: STATE_TONE[item.state], text: STATE_TEXT[item.state] }
}

/** 这份能做的暂停动作：没停用且没暂停的能暂停；长期未用或自己停的能恢复；平台停的什么都做不了 */
export function pauseAction(item: Pick<ResellerItem, 'state' | 'paused_by'>): 'pause' | 'resume' | null {
  if (item.state === 'ended') return null
  if (!item.paused_by) return 'pause'
  return item.paused_by === 'admin' ? null : 'resume'
}
