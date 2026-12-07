import { formatMoney, formatBytes, formatCount } from '../../../core/format'
import type { PlanDetail, PlanRow } from './queries'
import { activePrices, bytesToGb, periodLabel, strOrNull, tierOf, yuanText, type TierKey, trafficSuffix } from './logic'
import { emptyCreate, salesBody, salesForm, type CreateForm } from './form'
import type { PlanKind, PlanStatus } from './schemas'

// ---------------------------------------------------------------------------
// 套餐列表的行内操作：价格标签、权限组名、新购 / 续费开关、待发布提示、行菜单、复制成新套餐；
// 文件末尾是列表的筛选、排序、计数与额度一格（12-07 从 logic.ts 并进来，只搬不改）。
// 全是纯函数，配单测；调接口与弹窗在 PlanList.tsx。
// ---------------------------------------------------------------------------

/** 订阅套餐各档的叫法：照 Xboard 列表的「月付 / 季付 / 半年付 / 年付」 */
const TIER_LABEL: Readonly<Record<TierKey, string>> = {
  'month:1': '月付',
  'month:3': '季付',
  'month:6': '半年付',
  'year:1': '年付',
  'year:2': '两年付',
  'year:3': '三年付',
}

/** 价格列的小标签：每个在售周期一枚，最后是重置包；没定价写「未定价」 */
export function priceChips(row: Pick<PlanRow, 'kind' | 'prices' | 'reset'>): string[] {
  const live = activePrices(row.prices)
  const chips: string[] = []
  for (const p of live) {
    if (p.billing_interval === 'one_time') {
      chips.push(`一次性 ${formatMoney(p.unit_amount)}`)
      continue
    }
    const key = tierOf(p.billing_interval, p.interval_count)
    chips.push(`${key ? TIER_LABEL[key] : periodLabel(p.billing_interval, p.interval_count)} ${formatMoney(p.unit_amount)}`)
  }
  if (chips.length === 0) return ['未定价']
  if (row.reset) chips.push(`重置包 ${formatMoney(row.reset.price)}`)
  return chips
}

/**
 * 价格列一行（12-06 减法：重置包那一行删掉，平时不看，详情与悬停里有）：
 * 最短周期的价格（一次性就是那一个价）+「共 N 档」；全部价格连同重置包放进悬停提示。
 */
export function priceSummary(row: Pick<PlanRow, 'kind' | 'prices' | 'reset'>): { main: string; more: string | null; all: string } {
  const chips = priceChips(row)
  const tiers = row.reset && chips[0] !== '未定价' ? chips.slice(0, -1) : chips
  return { main: tiers[0]!, more: tiers.length > 1 ? `共 ${tiers.length} 档` : null, all: chips.join('　') }
}

export interface RowFlag {
  label: string
  tone: 'warn' | 'neutral'
  /** 悬停说明：这是什么意思、去哪改（12-06：说明放在会产生疑问的标签上，不常驻） */
  hint: string
}

/**
 * 名称旁的标签（12-06 减法：删掉「状态」「权限组」两列，正常状态不写，只把例外标出来）：
 * 草稿 / 有改动待发布、没有可下发的节点（没绑权限组或组里没节点，买了是空订阅）、用户端隐藏、推荐。
 */
export function rowFlags(row: Pick<PlanRow, 'status' | 'draft_version' | 'pool_ids' | 'node_count' | 'visibility' | 'recommended'>): RowFlag[] {
  const out: RowFlag[] = []
  if (row.status === 'draft') out.push({ label: '草稿', tone: 'warn', hint: '还没上架：在详情里勾「保存后上架」再保存' })
  else if (row.draft_version !== null) out.push({ label: `v${row.draft_version} 待发布`, tone: 'warn', hint: '改过的用量还没发布，老用户仍按旧版本' })
  if (row.pool_ids.length === 0 || row.node_count === 0) out.push({ label: '没有节点', tone: 'warn', hint: '买了是空订阅：在详情「权限组」里选一个有节点的组' })
  if (row.visibility === 'hidden') out.push({ label: '隐藏', tone: 'neutral', hint: '用户端不显示：在详情「销售」里改' })
  if (row.recommended) out.push({ label: '推荐', tone: 'neutral', hint: '用户端排在前面并标「推荐」' })
  return out
}

/** 名称旁只画一个标签（12-06 列表行规则）：取最要紧的第一个，其余连同说明放进悬停提示；没有例外返回 null */
export function primaryFlag(flags: readonly RowFlag[]): RowFlag | null {
  const [first] = flags
  if (!first) return null
  return { ...first, hint: flags.map((f) => `${f.label}：${f.hint}`).join('\n') }
}

export type SwitchKey = 'new' | 'renewal'

export interface SwitchView {
  checked: boolean
  disabled: boolean
  /** 灰着时的原因，悬停显示；能点为 null */
  reason: string | null
}

/** 行内「新购」「续费」开关：一次性套餐没有续费（不画开关，为 null）；还没发布的灰着并说原因 */
export function switchView(row: Pick<PlanRow, 'status' | 'kind' | 'allow_new_purchase' | 'allow_renewal'>, key: SwitchKey): SwitchView | null {
  const checked = key === 'new' ? row.allow_new_purchase : row.allow_renewal
  if (key === 'renewal' && row.kind === 'one_time') return null
  if (row.status === 'draft') return { checked, disabled: true, reason: '还没发布：发布后才会上架，再来开' }
  return { checked, disabled: false, reason: null }
}

/**
 * 点开关要提交的销售设置：以最新取到的详情为底（可见范围、变更、推荐都原样带回），只翻转点的那一个。
 * 销售接口是整体替换，所以不能只发一个字段；带的是详情里的 row_version，别人刚改过会 409，由调用方提示刷新。
 */
export function flippedSalesBody(detail: PlanDetail, key: SwitchKey) {
  const form = salesForm(detail)
  if (key === 'new') form.allowNew = !form.allowNew
  else form.allowRenewal = !form.allowRenewal
  return salesBody(form, detail.kind, detail.row_version)
}

export type RowMenuKey = 'edit' | 'copy' | 'delete'

export interface RowMenuItem {
  key: RowMenuKey
  label: string
  separator?: boolean
}

/** 行末「⋯」菜单：编辑（价格、权限组都在详情的一张表单里）、复制成新套餐、删除（没用过的物理删除、用过的转为已删除，后端判） */
export function rowMenu(): RowMenuItem[] {
  return [
    { key: 'edit', label: '查看与编辑' },
    { key: 'copy', label: '复制成新套餐', separator: true },
    { key: 'delete', label: '删除套餐…' },
  ]
}

/** 复制成新套餐：用现有套餐的类型、说明、在售价格、额度、权限组和重置包预填新建表单，名字加「副本」。限速新建表单没有，不带。 */
export function copyForm(detail: PlanDetail): CreateForm {
  const f = emptyCreate(detail.kind)
  f.trafficReset = detail.kind === 'subscription' ? detail.traffic_reset : 'cycle'
  f.name = [...`${detail.name} 副本`].slice(0, 120).join('')
  f.description = detail.description ?? ''
  for (const p of activePrices(detail.prices)) {
    if (p.billing_interval === 'one_time') {
      f.amount = yuanText(p.unit_amount)
      f.days = p.validity_days === null ? '' : String(p.validity_days)
      continue
    }
    const key = tierOf(p.billing_interval, p.interval_count)
    if (key) f.tiers[key] = yuanText(p.unit_amount)
  }
  f.gb = bytesToGb(detail.traffic_bytes)
  f.devices = strOrNull(detail.max_devices)
  f.conns = strOrNull(detail.max_conns)
  f.poolIds = [...detail.pool_ids]
  if (detail.reset) {
    f.resetOn = true
    f.resetPrice = yuanText(detail.reset.price)
    f.resetLimit = strOrNull(detail.reset.limit)
  }
  return f
}

/**
 * 把一个套餐在完整顺序里上移或下移一位，返回新的完整 id 顺序。
 * 「一位」按筛选后看到的邻居算：被筛掉的套餐留在原处，被移动的那个紧挨在可见邻居的前面或后面。
 * 已经在可见列表的头（尾）时返回 null。
 */
export function movedOrder(all: readonly string[], visible: readonly string[], id: string, dir: 'up' | 'down'): string[] | null {
  const at = visible.indexOf(id)
  if (at < 0) return null
  const neighbor = visible[dir === 'up' ? at - 1 : at + 1]
  if (neighbor === undefined) return null
  const out = all.filter((x) => x !== id)
  const pos = out.indexOf(neighbor)
  if (pos < 0 || !all.includes(id)) return null
  out.splice(dir === 'up' ? pos : pos + 1, 0, id)
  return out
}

/** 表里这一行还能不能上移 / 下移：头尾不行；隐藏组整体排在末尾，跨过组界移动看不出变化，也不行 */
export function canMove(rows: readonly PlanRow[], id: string, dir: 'up' | 'down'): boolean {
  const at = rows.findIndex((r) => r.id === id)
  const neighbor = rows[dir === 'up' ? at - 1 : at + 1]
  return at >= 0 && neighbor !== undefined && (neighbor.visibility === 'hidden') === (rows[at]!.visibility === 'hidden')
}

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

/** 列表卡片的全部文案 */
/** 列表「额度」一格：流量（订阅按周期或每月、一次性是总量）与设备数，写成一行；「有效订阅」列的数字 */
export function planListView(row: PlanRow): { quota: string; devices: string; subs: string } {
  const quota =
    row.traffic_bytes === null
      ? '不限流量'
      : row.kind === 'subscription'
        ? `${formatBytes(row.traffic_bytes)} / ${trafficSuffix(row.traffic_reset)}`
        : `${formatBytes(row.traffic_bytes)} 总量`
  return { quota, devices: row.max_devices === null ? '设备不限' : `${row.max_devices} 台`, subs: formatCount(row.active_subscriptions) }
}
