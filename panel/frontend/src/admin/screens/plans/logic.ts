import { formatBytes, formatCount, GIB as GiB } from '../../../core/format'
import type { PlanDetail, PlanKind, PlanStatus, PriceRow, TrafficReset, VersionRow, Visibility } from './schemas'

export type Tone = import('../../../ui').StatusTagTone

export type Fields = Record<string, string>

/** 契约：GB = 字节 ÷ 1024³（与后端一致） */
export { GiB }

/** 套餐说明的写法（对照 Xboard 的套餐内容）：用户端与预览用 `ui/rich-text-parse.ts` 排版 */
export const DESCRIPTION_HINT = '每行一条特性，行首写 “- ” 会显示成带对勾的列表；“## ”开头是小标题，**文字** 加粗；最多 2000 字'

// ===========================================================================
// 常量与文案
// ===========================================================================
export const PLAN_STATUS_VIEW: Record<PlanStatus, { label: string; tone: Tone }> = {
  draft: { label: '草稿', tone: 'warn' },
  active: { label: '已发布', tone: 'neutral' },
}

export const KIND_LABELS: Record<PlanKind, string> = {
  subscription: '订阅套餐',
  one_time: '一次性套餐',
}

/** 订阅套餐流量的给法：随计费周期（买一年就是一年一份），或按开通日起算每月一份（年付也每月给） */
export const TRAFFIC_RESET_OPTIONS: ReadonlyArray<{ value: TrafficReset; label: string; hint: string }> = [
  { value: 'cycle', label: '随计费周期', hint: '买一个月给一个月的流量，买一年给一整年的流量，到续费日清零。' },
  { value: 'month', label: '每月重置', hint: '不管买几个月，每个月都给一份流量，按开通日起算，到点自动清零。' },
]

/** 「每周期」「每月」：订阅套餐流量与重置次数的统计口径（一次性套餐不用） */
export const trafficEvery = (reset: TrafficReset): string => (reset === 'month' ? '每月' : '每周期')

/** 额度后缀：「100 GB / 月」「100 GB / 周期」 */
export const trafficSuffix = (reset: TrafficReset): string => (reset === 'month' ? '月' : '周期')

/** 表单与概览里「流量」一栏的名字：订阅套餐「每周期流量」「每月流量」，一次性「总流量」 */
export const trafficFieldLabel = (kind: PlanKind, reset: TrafficReset): string => (kind === 'subscription' ? `${trafficEvery(reset)}流量` : '总流量')

/** 流量重置次数一栏的名字：订阅套餐「每周期最多次数」「每月最多次数」，一次性「有效期内最多次数」 */
export const resetLimitLabel = (kind: PlanKind, reset: TrafficReset): string => (kind === 'subscription' ? `${trafficEvery(reset)}最多次数` : '有效期内最多次数')

export const VISIBILITY_LABELS: Record<Visibility, string> = {
  public: '所有人可见',
  authenticated: '登录用户可见',
  group: '指定用户组可见',
  hidden: '隐藏',
}

export type TierKey = 'month:1' | 'month:3' | 'month:6' | 'year:1' | 'year:2' | 'year:3'

export interface Tier {
  key: TierKey
  interval: string
  count: number
  label: string
  short: string
  months: number
}

/** 订阅套餐的六档周期价，顺序即展示顺序 */
export const TIERS: readonly Tier[] = [
  { key: 'month:1', interval: 'month', count: 1, label: '每月', short: '月', months: 1 },
  { key: 'month:3', interval: 'month', count: 3, label: '每季度', short: '季', months: 3 },
  { key: 'month:6', interval: 'month', count: 6, label: '每半年', short: '半年', months: 6 },
  { key: 'year:1', interval: 'year', count: 1, label: '每年', short: '年', months: 12 },
  { key: 'year:2', interval: 'year', count: 2, label: '每两年', short: '2 年', months: 24 },
  { key: 'year:3', interval: 'year', count: 3, label: '每三年', short: '3 年', months: 36 },
]

/** (interval, count) 是六档之一时给出它的 key，否则 null */
export function tierOf(interval: string, count: number): TierKey | null {
  return TIERS.find((t) => t.interval === interval && t.count === count)?.key ?? null
}

const PERIOD_UNITS: Record<string, string> = { day: '天', week: '周', month: '个月', quarter: '个季度', year: '年' }

/** 周期文案：六档给设计稿的 label，其它（订单页会传旧周期）写「每 N 个单位」 */
export function periodLabel(interval: string, count: number): string {
  if (interval === 'one_time') return '一次性'
  const key = tierOf(interval, count)
  if (key) return TIERS.find((t) => t.key === key)!.label
  const unit = PERIOD_UNITS[interval] ?? interval
  if (count === 1 && interval !== 'month') return `每${unit}`
  return `每 ${count} ${unit}`
}

// ===========================================================================
// 输入解析
// ===========================================================================
/** 元 → 分：非负、最多两位小数，「¥」前缀可有可无；不合法为 null */
export function parseAmount(input: string): number | null {
  const text = input.trim().replace(/^[¥$]/, '')
  if (!/^\d+(\.\d{1,2})?$/.test(text)) return null
  const [whole = '0', frac = ''] = text.split('.')
  const cents = Number(whole) * 100 + Number(frac.padEnd(2, '0'))
  return Number.isSafeInteger(cents) ? cents : null
}

/** 去空白后：空串 → null（不限）；正整数且 ≤ max → 数字；否则 'bad' */
export function parseOptionalInt(input: string, max: number): number | null | 'bad' {
  const text = input.trim()
  if (text === '') return null
  if (!/^\d+$/.test(text)) return 'bad'
  const n = Number(text)
  if (!Number.isSafeInteger(n) || n < 1 || n > max) return 'bad'
  return n
}

/** 流量展示：null = 不限 */
export function formatTraffic(bytes: number | null): string {
  return bytes === null ? '不限' : formatBytes(bytes)
}

/** 表单初值：null → ''；整除 GiB 时整数文本，否则至多两位小数去尾零 */
export function bytesToGb(bytes: number | null): string {
  if (bytes === null) return ''
  if (bytes % GiB === 0) return String(bytes / GiB)
  const whole = Math.floor(bytes / GiB)
  const frac = Math.round(((bytes % GiB) * 100) / GiB)
  if (frac === 100) return String(whole + 1)
  return frac === 0 ? String(whole) : `${whole}.${String(frac).padStart(2, '0').replace(/0+$/, '')}`
}

/** kbps → Mbps 表单初值；null → '' */
export function kbpsToMbps(kbps: number | null): string {
  return kbps === null ? '' : String(kbps / 1000)
}

/** 限速文案：null = 不限速 */
export function throttleLabel(kbps: number | null): string {
  return kbps === null ? '不限速' : `${kbps / 1000} Mbps`
}

/** 分 → 元的文本，去掉多余的零（重置价、一次性价的表单初值） */
export const yuanText = (cents: number): string => {
  const whole = Math.floor(cents / 100)
  const frac = String(cents % 100).padStart(2, '0').replace(/0+$/, '')
  return frac ? `${whole}.${frac}` : String(whole)
}

export const strOrNull = (n: number | null): string => (n === null ? '' : String(n))

/** 在售价：按 TIERS 顺序排（one_time 排最后） */
export function activePrices(prices: readonly PriceRow[]): PriceRow[] {
  return prices
    .filter((p) => p.status === 'active')
    .sort((a, b) => {
      const ia = TIERS.findIndex((t) => t.interval === a.billing_interval && t.count === a.interval_count)
      const ib = TIERS.findIndex((t) => t.interval === b.billing_interval && t.count === b.interval_count)
      return (ia === -1 ? TIERS.length : ia) - (ib === -1 ? TIERS.length : ib)
    })
}

// ===========================================================================
// 详情：一张表单一次保存（PUT v1/plans/:id，2026-11-29 照 GVBoard）
// ===========================================================================
export type DetailTab = 'overview' | 'nodes'

/** 旧地址 /prices、/pools、/versions 不再认，落回表单 */
export function isDetailTab(v: string | undefined): v is DetailTab {
  return v === 'overview' || v === 'nodes'
}

export const DETAIL_TABS: ReadonlyArray<{ value: DetailTab; label: string }> = [
  { value: 'overview', label: '编辑套餐' },
  { value: 'nodes', label: '独立节点商品' },
]

export function planSubtitle(p: PlanDetail): string {
  return `${KIND_LABELS[p.kind]} · ${formatCount(p.active_subscriptions)} 个有效订阅`
}

export function draftVersion(p: PlanDetail): VersionRow | undefined {
  return p.versions.find((v) => v.status === 'draft')
}

/**
 * 详情页顶部横幅：只在要人处理或「上架了但没对外卖」时出现（12-06 减法：一切正常时不画，
 * 有效订阅数已在标题下、开关状态在表单「销售」里，横幅再说一遍是重复）。还没上架 → 分组问题 → 没对外卖
 */
export function planBanner(p: PlanDetail): { tone: 'warn' | 'info'; title: string; body: string } | null {
  if (p.status === 'draft') return { tone: 'warn', title: '还没上架', body: '改好后勾「保存后上架」再保存，套餐才开始售卖。' }
  if (p.pool_ids.length === 0) return { tone: 'warn', title: '还没有绑定权限组', body: '买了这个套餐的用户会拿到一份空订阅，在下面「权限组」里选一个。' }
  if (p.node_count === 0) return { tone: 'warn', title: '权限组里没有可下发的节点', body: '这个套餐的订阅里将是 0 个节点。' }
  if (p.allow_new_purchase && p.visibility !== 'hidden') return null
  return { tone: 'info', title: '已上架，未对外售卖', body: p.visibility === 'hidden' ? '用户端不显示，在下面「销售」里改。' : '新购已关闭，在下面「销售」里改。' }
}

/** 右栏：表单里改不了的事实（类型已写在标题下，不再列） */
export function basicFacts(p: PlanDetail): Array<{ k: string; v: string; mono?: boolean; hint?: string }> {
  const out: Array<{ k: string; v: string; mono?: boolean; hint?: string }> = [{ k: '代码', v: p.code, mono: true }]
  if (p.kind === 'subscription') out.push({ k: '流量清零', v: TRAFFIC_RESET_OPTIONS.find((o) => o.value === p.traffic_reset)?.label ?? p.traffic_reset, hint: '建好后不能改' })
  out.push({ k: '当前版本', v: p.version === null ? '未上架' : `v${p.version}`, mono: p.version !== null })
  return out
}

export function activeTierPrice(p: PlanDetail, tier: TierKey): PriceRow | undefined {
  const t = TIERS.find((x) => x.key === tier)!
  return activePrices(p.prices).find((pr) => pr.billing_interval === t.interval && pr.interval_count === t.count)
}

/** 折合每月价与相对月付的折扣提示（金额按元的文本输入） */
export function tierHint(amountText: string, tier: TierKey, monthText: string): string {
  const cents = parseAmount(amountText)
  if (cents === null || cents <= 0) return ''
  const amount = cents / 100
  const months = TIERS.find((t) => t.key === tier)?.months ?? 1
  if (months <= 1) return ''
  const parts = [`折合 ¥${(amount / months).toFixed(2)} / 月`]
  const monthCents = parseAmount(monthText)
  if (monthCents !== null && monthCents > 0) {
    const perMonths = (monthCents / 100) * months
    if (amount < perMonths) parts.push(`省 ${Math.round((1 - amount / perMonths) * 100)}%`)
  }
  return parts.join('，')
}

/**
 * 按所选权限组的可下发节点数给出「0 节点」提示，没问题时返回 null。
 * 可下发数与订阅下载同一口径（后端 subscription.DeliverableNodeSQL）。
 */
export function poolBindingWarning(pools: ReadonlyArray<{ id: string; deliverable_nodes: number }>, picked: readonly string[]): string | null {
  if (picked.length === 0) return '还没绑定权限组：此套餐的订阅里将是 0 个节点。'
  const total = pools.filter((p) => picked.includes(p.id)).reduce((sum, p) => sum + p.deliverable_nodes, 0)
  if (total > 0) return null
  return '所选权限组里没有可下发的节点：此套餐的订阅里将是 0 个节点。检查池里的节点是否在役、上报过心跳、服务器已就绪、协议与地址已配好。'
}

/** 套餐只绑一个服务器分组（照 Xboard）：选定即替换成它 */
export function pickPool(id: string): string[] {
  return id === '' ? [] : [id]
}
