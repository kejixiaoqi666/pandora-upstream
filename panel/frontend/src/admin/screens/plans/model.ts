import { formatBytes, formatCount, formatMoney } from '../../../core/format'
import type { PlanDetail, PlanKind, PlanRow, PlanStatus, PriceRow, TrafficReset, VersionRow, Visibility } from './schemas'

export type Tone = 'ok' | 'warn' | 'danger' | 'info' | 'neutral'
export type Fields = Record<string, string>

/** 契约：GB = 字节 ÷ 1024³（与后端一致） */
export const GiB = 1024 ** 3

/** 套餐说明的写法（对照 Xboard 的套餐内容）：用户端与预览用 `ui/richTextParse.ts` 排版 */
export const DESCRIPTION_HINT = '每行一条特性，行首写 “- ” 会显示成带对勾的列表；“## ”开头是小标题，**文字** 加粗；最多 2000 字'

// ===========================================================================
// 常量与文案
// ===========================================================================
export const PLAN_STATUS_VIEW: Record<PlanStatus, { label: string; tone: Tone }> = {
  draft: { label: '草稿', tone: 'warn' },
  active: { label: '已发布', tone: 'ok' },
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
const trafficSuffix = (reset: TrafficReset): string => (reset === 'month' ? '月' : '周期')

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

// ===========================================================================
// 列表
// ===========================================================================
export type KindFilter = 'all' | PlanKind
/** inuse（缺省）= 草稿、还能新购、或还有有效订阅的；把停售且没人用的旧套餐藏起来（2026-11-09 后台 UI 第 1 批） */
export type StatusFilter = 'inuse' | 'all' | PlanStatus

export function isKindFilter(v: string | null): v is KindFilter {
  return v === 'all' || v === 'subscription' || v === 'one_time'
}

export function isStatusFilter(v: string | null): v is StatusFilter {
  return v === 'inuse' || v === 'all' || v === 'draft' || v === 'active'
}

/** 在用：还没上架的草稿、开着新购的、或还有人在用的 */
function isInUse(r: Pick<PlanRow, 'status' | 'allow_new_purchase' | 'active_subscriptions'>): boolean {
  return r.status === 'draft' || r.allow_new_purchase || r.active_subscriptions > 0
}

function statusMatches(r: PlanRow, status: StatusFilter): boolean {
  if (status === 'all') return true
  if (status === 'inuse') return isInUse(r)
  return r.status === status
}

/** 状态筛选：在用、全部、已发布、草稿；类型与搜索词叠加 */
export function filterPlans(rows: readonly PlanRow[], f: { kind: KindFilter; status: StatusFilter; q: string }): PlanRow[] {
  const q = f.q.trim().toLowerCase()
  return rows.filter((r) => {
    if (f.kind !== 'all' && r.kind !== f.kind) return false
    if (!statusMatches(r, f.status)) return false
    if (q && !r.name.toLowerCase().includes(q) && !r.code.toLowerCase().includes(q)) return false
    return true
  })
}

/** 套餐列表排序：后端已经按正式排序号返回；只把用户端隐藏的套餐整体挪到最后，保持每组原有顺序。 */
export function sortPlans(rows: readonly PlanRow[]): PlanRow[] {
  return rows.filter((r) => r.visibility !== 'hidden').concat(rows.filter((r) => r.visibility === 'hidden'))
}

/** 类型页签计数：只按状态筛，不看搜索词（与设计稿一致） */
export function kindCounts(rows: readonly PlanRow[], status: StatusFilter): Record<KindFilter, number> {
  const out: Record<KindFilter, number> = { all: 0, subscription: 0, one_time: 0 }
  for (const r of rows) {
    if (!statusMatches(r, status)) continue
    out.all++
    out[r.kind]++
  }
  return out
}

/** 「在用」筛选藏掉了几个（停售且没人用的）；别的筛选不提示 */
export function hiddenRetiredCount(rows: readonly PlanRow[], status: StatusFilter): number {
  return status === 'inuse' ? rows.filter((r) => !isInUse(r)).length : 0
}

export const STATUS_FILTER_OPTIONS = [
  { value: 'inuse', label: '在用' },
  { value: 'all', label: '全部' },
  { value: 'active', label: '已发布' },
  { value: 'draft', label: '草稿' },
] as const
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

/** 列表卡片的全部文案 */
export function planListView(row: PlanRow): {
  kind: string
  price: string
  priceSub: string
  quota: string
  quotaSub: string
  lines: string
  linesWarn: boolean
  subs: string
} {
  const live = activePrices(row.prices)
  let price = '未定价'
  let priceSub = ''
  if (row.kind === 'subscription') {
    const first = live[0]
    if (first) {
      const tier = TIERS.find((t) => t.interval === first.billing_interval && t.count === first.interval_count)
      price = `${formatMoney(first.unit_amount)} / ${tier?.short ?? periodLabel(first.billing_interval, first.interval_count)}`
      priceSub = live.length > 1 ? `另有 ${live.length - 1} 个周期` : ''
    }
  } else {
    const once = live.find((p) => p.billing_interval === 'one_time')
    if (once) {
      price = formatMoney(once.unit_amount)
      priceSub = once.validity_days === null ? '一次性 · 永久有效' : `一次性 · 有效 ${once.validity_days} 天`
    }
  }
  const quota =
    row.traffic_bytes === null
      ? '不限流量'
      : row.kind === 'subscription'
        ? `${formatBytes(row.traffic_bytes)} / ${trafficSuffix(row.traffic_reset)}`
        : `${formatBytes(row.traffic_bytes)} 总量`
  const quotaSub = `${row.max_devices === null ? '设备不限' : `${row.max_devices} 台设备`}${row.reset ? ' · 可重置' : ''}`
  const lines = row.pool_ids.length === 0 ? '未绑定' : `${row.pool_ids.length} 个权限组`
  const linesWarn = row.pool_ids.length === 0 || row.node_count === 0
  return { kind: KIND_LABELS[row.kind], price, priceSub, quota, quotaSub, lines, linesWarn, subs: formatCount(row.active_subscriptions) }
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

/** 详情页顶部横幅：只说明现状，没有按钮（改都在下面的表单里）。还没上架 → 分组问题 → 在售状态 */
export function planBanner(p: PlanDetail): { tone: 'ok' | 'warn' | 'info'; title: string; body: string } {
  if (p.status === 'draft') return { tone: 'warn', title: '还没上架', body: '改好后勾「保存后上架」再保存，套餐才开始售卖。' }
  if (p.pool_ids.length === 0) return { tone: 'warn', title: '还没有绑定权限组', body: '买了这个套餐的用户会拿到一份空订阅，在下面「权限组」里选一个。' }
  if (p.node_count === 0) return { tone: 'warn', title: '权限组里没有可下发的节点', body: '这个套餐的订阅里将是 0 个节点。' }
  const parts = [`${formatCount(p.active_subscriptions)} 个有效订阅`, p.visibility === 'hidden' ? '用户端不显示' : '用户端显示', p.allow_new_purchase ? '新购开放' : '新购已关闭']
  if (p.kind === 'subscription') parts.push(p.allow_renewal ? '续费开放' : '续费已关闭')
  const selling = p.allow_new_purchase && p.visibility !== 'hidden'
  return { tone: p.allow_new_purchase ? 'ok' : 'info', title: selling ? '在售中' : '已上架，未对外售卖', body: parts.join(' · ') }
}

/** 右栏「基本资料」：表单里改不了的事实 */
export function basicFacts(p: PlanDetail): Array<{ k: string; v: string; mono?: boolean; hint?: string }> {
  const out: Array<{ k: string; v: string; mono?: boolean; hint?: string }> = [
    { k: '代码', v: p.code, mono: true },
    { k: '类型', v: KIND_LABELS[p.kind], hint: p.kind === 'subscription' ? '按时间算' : '按流量算，用完即止' },
  ]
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

// ===========================================================================
// 表单各块（字符串状态）+ 校验；校验键名 = 后端 422 的 fields 键
// ===========================================================================

// --- 基本资料 ---
export interface BasicForm {
  name: string
  description: string
}

export function basicProblems(f: BasicForm): Fields {
  const out: Fields = {}
  const name = [...f.name.trim()].length
  if (name < 1 || name > 120) out.name = '请填写名称，最多 120 个字'
  if ([...f.description.trim()].length > 2000) out.description = '最多 2000 个字'
  return out
}

// --- 用量（流量、设备、连接数、限速） ---
export interface UsageForm {
  gb: string
  devices: string
  /** 同时连接数上限：一份订阅在一台节点机上同时打开的上游连接（TCP 与 UDP 合计），留空为不限 */
  conns: string
  mbps: string
}

/** 有草稿（还没上架，或旧流程留下的待发布改动）取草稿版本的值，否则取套餐当前的四项；保存即生效 */
export function usageForm(p: PlanDetail): UsageForm {
  const draft = draftVersion(p)
  return {
    gb: bytesToGb(draft ? draft.traffic_bytes : p.traffic_bytes),
    devices: strOrNull(draft ? draft.max_devices : p.max_devices),
    conns: strOrNull(draft ? draft.max_conns : p.max_conns),
    mbps: kbpsToMbps(draft ? draft.throttle_kbps : p.throttle_kbps),
  }
}

export function usageProblems(f: UsageForm): Fields {
  const out: Fields = {}
  if (parseOptionalInt(f.gb, 1048576) === 'bad') out.traffic_bytes = '填正整数，或留空为不限'
  if (parseOptionalInt(f.devices, 2147483647) === 'bad') out.max_devices = '填正整数，或留空为不限'
  if (parseOptionalInt(f.conns, 2147483647) === 'bad') out.max_conns = '填正整数，或留空为不限'
  if (parseOptionalInt(f.mbps, 2147483) === 'bad') out.throttle_kbps = '填正整数，或留空为不限速'
  return out
}

// --- 销售（列表行内开关也用：PUT v1/plans/:id/sales） ---
export interface SalesForm {
  visibility: Visibility
  groupIds: string[]
  allowNew: boolean
  allowRenewal: boolean
  allowUpgrade: boolean
  recommended: boolean
}

export function salesForm(p: PlanDetail): SalesForm {
  return {
    visibility: p.visibility,
    groupIds: [...p.visible_group_ids],
    allowNew: p.allow_new_purchase,
    allowRenewal: p.allow_renewal,
    allowUpgrade: p.allow_upgrade,
    recommended: p.recommended,
  }
}

export function salesProblems(f: SalesForm): Fields {
  const out: Fields = {}
  if (f.visibility === 'group' && f.groupIds.length === 0) out.visible_group_ids = '指定用户组可见时至少选一个用户组'
  return out
}

export function salesBody(f: SalesForm, kind: PlanKind, rowVersion: number) {
  return {
    expected_row_version: rowVersion,
    visibility: f.visibility,
    visible_group_ids: f.visibility === 'group' ? f.groupIds : [],
    allow_new_purchase: f.allowNew,
    allow_renewal: kind === 'subscription' ? f.allowRenewal : false,
    allow_upgrade: f.allowUpgrade,
    recommended: f.recommended,
  }
}

// --- 流量重置 ---
export interface ResetForm {
  on: boolean
  price: string
  limit: string
}

export function resetForm(p: PlanDetail): ResetForm {
  if (!p.reset) return { on: false, price: '', limit: '' }
  return { on: true, price: yuanText(p.reset.price), limit: strOrNull(p.reset.limit) }
}

export function resetProblems(f: ResetForm): Fields {
  const out: Fields = {}
  if (!f.on) return out
  const price = parseAmount(f.price)
  if (price === null || price <= 0) out['reset.price'] = '填每次价格，大于 0、最多两位小数'
  const limit = parseOptionalInt(f.limit, 1000)
  if (limit === 'bad') out['reset.limit'] = '填 1–1000 的整数，或留空为不限'
  return out
}

// --- 流量加油包（只有订阅套餐；空 = 不卖） ---
export interface BoostRowForm {
  gb: string
  price: string
}

export const MAX_BOOST_TIERS = 6

export function boostRows(p: PlanDetail): BoostRowForm[] {
  return p.boosts.map((b) => ({ gb: String(b.traffic_bytes / GiB), price: yuanText(b.price) }))
}

/** 每档：流量 1–10240 GB 的整数、价格大于 0 且最多两位小数；档位不重复、至多 MAX_BOOST_TIERS 档。键与后端 fields 一致 */
export function boostProblems(rows: readonly BoostRowForm[]): Fields {
  const out: Fields = {}
  if (rows.length > MAX_BOOST_TIERS) out.boosts = `最多 ${MAX_BOOST_TIERS} 档`
  const seen = new Set<number>()
  rows.forEach((r, i) => {
    const gb = parseOptionalInt(r.gb, 10240)
    if (gb === null || gb === 'bad') out[`boosts.${i}.traffic_bytes`] = '填 1–10240 的整数（GB）'
    else if (seen.has(gb)) out[`boosts.${i}.traffic_bytes`] = '这一档流量重复了'
    else seen.add(gb)
    const price = parseAmount(r.price)
    if (price === null || price <= 0) out[`boosts.${i}.price`] = '填价格，大于 0、最多两位小数'
  })
  return out
}

// --- 一次性价格与有效期 ---
export interface OnceForm {
  amount: string
  days: string
}

export function onceForm(p: PlanDetail): OnceForm {
  const once = activePrices(p.prices).find((pr) => pr.billing_interval === 'one_time')
  return { amount: once ? yuanText(once.unit_amount) : '', days: once?.validity_days === undefined || once.validity_days === null ? '' : String(once.validity_days) }
}

export function onceProblems(f: OnceForm): Fields {
  const out: Fields = {}
  if (parseAmount(f.amount) === null) out.unit_amount = '填价格，最多两位小数'
  const days = parseOptionalInt(f.days, 36500)
  if (days === 'bad') out.validity_days = '填 1–36500 的天数，或留空为永久'
  return out
}

// ===========================================================================
// 整张表单：PUT v1/plans/:id
// ===========================================================================
export interface EditForm {
  name: string
  description: string
  /** 订阅套餐六档，空串 = 这一档不卖 */
  tiers: Record<TierKey, string>
  /** 一次性套餐的价格与有效天数 */
  once: OnceForm
  usage: UsageForm
  poolIds: string[]
  reset: ResetForm
  boosts: BoostRowForm[]
  sales: SalesForm
  /** 还没上架的套餐：保存后上架 */
  publish: boolean
  /** 已上架的订阅套餐：同时更新老用户（在用订阅当场换成新用量） */
  updateExisting: boolean
}

export function editForm(p: PlanDetail): EditForm {
  const tiers = Object.fromEntries(TIERS.map((t) => [t.key, ''])) as Record<TierKey, string>
  if (p.kind === 'subscription') {
    for (const t of TIERS) {
      const pr = activeTierPrice(p, t.key)
      if (pr) tiers[t.key] = yuanText(pr.unit_amount)
    }
  }
  return {
    name: p.name,
    description: p.description ?? '',
    tiers,
    once: onceForm(p),
    usage: usageForm(p),
    poolIds: [...p.pool_ids],
    reset: resetForm(p),
    boosts: boostRows(p),
    sales: salesForm(p),
    publish: false,
    updateExisting: false,
  }
}

/** 能不能勾「同时更新老用户」：只有已上架的订阅套餐（一次性老用户不动，用户 11-29 定） */
export const canSyncExisting = (p: PlanDetail): boolean => p.kind === 'subscription' && p.status === 'active'

/** 表单内容（不含两个勾选项）与套餐现值是否不同 */
export function editDirty(f: EditForm, p: PlanDetail): boolean {
  const strip = (x: EditForm) => ({ ...x, publish: false, updateExisting: false })
  return JSON.stringify(strip(f)) !== JSON.stringify(strip(editForm(p)))
}

export function editProblems(f: EditForm, kind: PlanKind): Fields {
  const out: Fields = { ...basicProblems(f), ...usageProblems(f.usage), ...resetProblems(f.reset), ...salesProblems(f.sales) }
  if (kind === 'subscription') {
    let filled = 0
    for (const t of TIERS) {
      const text = f.tiers[t.key].trim()
      if (text === '') continue
      filled++
      if (parseAmount(text) === null) out[`tier.${t.key}`] = '填数字，最多两位小数'
    }
    if (filled === 0) out['tier.month:1'] = '至少留一个周期的价格'
    Object.assign(out, boostProblems(f.boosts))
  } else {
    Object.assign(out, onceProblems(f.once))
  }
  return out
}

/** 整张表单的请求体：订阅套餐六档全发（null = 不卖这一档），一次性只发 unit_amount + validity_days */
export function editBody(f: EditForm, p: PlanDetail) {
  const gb = parseOptionalInt(f.usage.gb, 1048576)
  const devices = parseOptionalInt(f.usage.devices, 2147483647)
  const conns = parseOptionalInt(f.usage.conns, 2147483647)
  const mbps = parseOptionalInt(f.usage.mbps, 2147483)
  const resetLimit = parseOptionalInt(f.reset.limit, 1000)
  const sales = salesBody(f.sales, p.kind, p.row_version)
  const base = {
    ...sales,
    name: f.name.trim(),
    description: f.description.trim() || null,
    reset: f.reset.on ? { price: parseAmount(f.reset.price) ?? 0, limit: typeof resetLimit === 'number' ? resetLimit : null } : null,
    traffic_bytes: typeof gb === 'number' ? gb * GiB : null,
    max_devices: typeof devices === 'number' ? devices : null,
    max_conns: typeof conns === 'number' ? conns : null,
    throttle_kbps: typeof mbps === 'number' ? mbps * 1000 : null,
    pool_ids: [...f.poolIds],
    boosts: p.kind === 'subscription' ? f.boosts.map((r) => ({ traffic_bytes: Number(r.gb.trim()) * GiB, price: parseAmount(r.price) ?? 0 })) : [],
    publish: p.status === 'draft' && f.publish,
    update_existing: canSyncExisting(p) && f.updateExisting,
  }
  if (p.kind === 'subscription') {
    const prices = TIERS.map((t) => {
      const text = f.tiers[t.key].trim()
      return { billing_interval: t.interval, interval_count: t.count, unit_amount: text === '' ? null : (parseAmount(text) ?? 0) }
    })
    return { ...base, prices }
  }
  const days = parseOptionalInt(f.once.days, 36500)
  return { ...base, unit_amount: parseAmount(f.once.amount) ?? 0, validity_days: typeof days === 'number' ? days : null }
}

/** 后端 422 的 prices.<i> 指发出去的第 i 档（六档全发，顺序同 TIERS），映射回表单的 tier.<周期>；其它键原样 */
export function editFieldKey(serverKey: string): string {
  const m = /^prices\.(\d+)(?:\.unit_amount)?$/.exec(serverKey)
  const tier = m ? TIERS[Number(m[1])] : undefined
  return tier ? `tier.${tier.key}` : serverKey
}

/** 保存成功的提示 */
export function savedToast(sent: { publish: boolean; update_existing: boolean }, synced: number): string {
  if (sent.publish) return '已保存并上架'
  if (sent.update_existing) return synced > 0 ? `已保存，${formatCount(synced)} 份老用户订阅已换成新用量` : '已保存，没有需要更新的老用户'
  return '已保存'
}

// --- 新建：POST v1/plans ---
export interface CreateForm {
  kind: PlanKind
  /** 只有订阅套餐有这一项；一次性套餐发 cycle */
  trafficReset: TrafficReset
  name: string
  description: string
  tiers: Record<TierKey, string>
  amount: string
  days: string
  gb: string
  devices: string
  conns: string
  poolIds: string[]
  resetOn: boolean
  resetPrice: string
  resetLimit: string
  publish: boolean
}

export function emptyCreate(kind: PlanKind = 'subscription'): CreateForm {
  return {
    kind,
    trafficReset: 'cycle',
    name: '',
    description: '',
    tiers: { 'month:1': '', 'month:3': '', 'month:6': '', 'year:1': '', 'year:2': '', 'year:3': '' },
    amount: '',
    days: '',
    gb: '',
    devices: '',
    conns: '',
    poolIds: [],
    resetOn: false,
    resetPrice: '',
    resetLimit: '',
    publish: true,
  }
}

export function createProblems(f: CreateForm): Fields {
  const out: Fields = {}
  const name = [...f.name.trim()].length
  if (name < 1 || name > 120) out.name = '请填写名称，最多 120 个字'
  if (f.poolIds.length === 0) out.pool_ids = '请选一个服务器分组'
  if (f.kind === 'subscription') {
    let filled = 0
    for (const t of TIERS) {
      const text = f.tiers[t.key].trim()
      if (text === '') continue
      filled++
      if (parseAmount(text) === null) out[`tier.${t.key}`] = '填数字，最多两位小数'
    }
    if (filled === 0) out['tier.month:1'] = '至少填一个周期的价格'
  } else {
    if (parseAmount(f.amount) === null) out.unit_amount = '填价格，最多两位小数'
    if (parseOptionalInt(f.days, 36500) === 'bad') out.validity_days = '填 1–36500 的天数，或留空为永久'
  }
  if (parseOptionalInt(f.gb, 1048576) === 'bad') out.traffic_bytes = '填正整数，或留空为不限'
  if (parseOptionalInt(f.devices, 2147483647) === 'bad') out.max_devices = '填正整数，或留空为不限'
  if (parseOptionalInt(f.conns, 2147483647) === 'bad') out.max_conns = '填正整数，或留空为不限'
  if (f.resetOn) {
    const price = parseAmount(f.resetPrice)
    if (price === null || price <= 0) out['reset.price'] = '填每次价格，大于 0、最多两位小数'
    const limit = parseOptionalInt(f.resetLimit, 1000)
    if (limit === 'bad') out['reset.limit'] = '填 1–1000 的整数，或留空为不限'
  }
  return out
}

/** 新建的请求体：只带本类型的键，另一类型的价格键不出现 */
export function createBody(f: CreateForm) {
  const gb = parseOptionalInt(f.gb, 1048576)
  const devices = parseOptionalInt(f.devices, 2147483647)
  const conns = parseOptionalInt(f.conns, 2147483647)
  const resetLimit = f.resetOn ? parseOptionalInt(f.resetLimit, 1000) : null
  const base = {
    kind: f.kind,
    traffic_reset: f.kind === 'subscription' ? f.trafficReset : ('cycle' as const),
    name: f.name.trim(),
    description: f.description.trim() || null,
    traffic_bytes: typeof gb === 'number' ? gb * GiB : null,
    max_devices: typeof devices === 'number' ? devices : null,
    max_conns: typeof conns === 'number' ? conns : null,
    throttle_kbps: null,
    pool_ids: [...f.poolIds],
    reset: f.resetOn ? { price: parseAmount(f.resetPrice) ?? 0, limit: typeof resetLimit === 'number' ? resetLimit : null } : null,
    visibility: 'public' as const,
    visible_group_ids: [] as string[],
    allow_new_purchase: true,
    allow_renewal: f.kind === 'subscription',
    allow_upgrade: true,
    recommended: false,
    publish: f.publish,
  }
  if (f.kind === 'subscription') {
    const prices = TIERS.filter((t) => f.tiers[t.key].trim() !== '').map((t) => ({
      billing_interval: t.interval,
      interval_count: t.count,
      unit_amount: parseAmount(f.tiers[t.key]) ?? 0,
    }))
    return { ...base, prices }
  }
  const days = parseOptionalInt(f.days, 36500)
  return { ...base, unit_amount: parseAmount(f.amount) ?? 0, validity_days: typeof days === 'number' ? days : null }
}

/** 后端 422 的 prices.<i> 指发出去的第 i 档，映射回表单的 tier.<周期>；其它键原样 */
export function createFieldKey(serverKey: string, f: CreateForm): string {
  const m = serverKey.match(/^prices\.(\d+)(?:\.unit_amount)?$/)
  if (m) {
    const filled = TIERS.filter((t) => f.tiers[t.key].trim() !== '')
    const idx = Number(m[1])
    if (idx < filled.length) return `tier.${filled[idx]!.key}`
  }
  return serverKey
}

// ===========================================================================
// 套餐代码预览：与 Go catalog/service/code.go 逐条相同，改一边要改另一边
// ===========================================================================
const CODE_WORDS: Record<string, string> = {
  标准: 'standard', 专业: 'pro', 高级: 'premium', 家庭: 'family', 体验: 'trial', 试用: 'trial',
  企业: 'enterprise', 定制: 'custom', 基础: 'basic', 旗舰: 'ultimate', 年: 'yearly', 季: 'quarterly',
  月: 'monthly', 旧: 'legacy', 新: 'new', 学生: 'student', 团队: 'team', 个人: 'personal',
}

/** 词表替换顺序：长词优先，同长按字典序 */
const CODE_WORD_ORDER = Object.keys(CODE_WORDS).sort((a, b) => {
  const la = [...a].length
  const lb = [...b].length
  if (la !== lb) return lb - la
  return a < b ? -1 : a > b ? 1 : 0
})

const MAX_CODE_BASE = 32

/** 按名称算出代码主体（未查重） */
function autoCodeBase(name: string): string {
  let s = name.trim()
  for (const k of CODE_WORD_ORDER) {
    s = s.split(k).join(` ${CODE_WORDS[k]} `)
  }
  let out = ''
  let dash = false
  for (const ch of s.toLowerCase()) {
    if ((ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9')) {
      if (dash && out.length > 0) out += '-'
      dash = false
      out += ch
      continue
    }
    dash = true
  }
  if (out.length > MAX_CODE_BASE) out = out.slice(0, MAX_CODE_BASE).replace(/-+$/, '')
  if (out.length === 0) return 'plan'
  if (out.length === 1) return `plan-${out}`
  return out
}

/** base 被占用时依次试 -2、-3…… */
export function autoCode(name: string, taken: readonly string[]): string {
  const used = new Set(taken)
  const base = autoCodeBase(name)
  if (!used.has(base)) return base
  for (let i = 2; ; i++) {
    const c = `${base}-${i}`
    if (!used.has(c)) return c
  }
}

/** 新建弹窗里代码字段的预览提示 */
export function codeHint(name: string, taken: readonly string[]): string {
  if (name.trim() === '') return ''
  return `套餐代码将自动生成为 ${autoCode(name, taken)}`
}

export function createdToast(publish: boolean): string {
  return publish ? '已创建并上架' : '已保存，还没上架'
}
