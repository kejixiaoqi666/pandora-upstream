import { formatMoney } from '../../../core/format'
import type { PlanDetail, PlanRow } from './api'
import {
  activePrices,
  bytesToGb,
  emptyCreate,
  periodLabel,
  salesBody,
  salesForm,
  strOrNull,
  tierOf,
  yuanText,
  type CreateForm,
  type TierKey,
} from './model'

// ---------------------------------------------------------------------------
// 套餐列表的行内操作：价格标签、权限组名、新购 / 续费开关、待发布提示、行菜单、复制成新套餐。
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
 * 价格列的两行摘要（2026-11-09 后台 UI 第 1 批：每档一枚标签会堆到 4 行，行高忽高忽低）：
 * 第一行最短周期的价格（一次性就是那一个价）+「共 N 档」，第二行重置包；全部价格放进悬停提示。
 */
export function priceSummary(row: Pick<PlanRow, 'kind' | 'prices' | 'reset'>): { main: string; more: string | null; reset: string | null; all: string } {
  const chips = priceChips(row)
  const resetChip = row.reset && chips[0] !== '未定价' ? chips[chips.length - 1]! : null
  const tiers = resetChip ? chips.slice(0, -1) : chips
  return {
    main: tiers[0]!,
    more: tiers.length > 1 ? `共 ${tiers.length} 档` : null,
    reset: resetChip,
    all: chips.join('　'),
  }
}

/** 权限组列：写权限组名字（最多两个，多的写「等 N 个」）；没绑写「未绑定」并标警示；names 里查不到的是已停用的池 */
export function lineLabel(
  row: Pick<PlanRow, 'pool_ids' | 'node_count'>,
  names: ReadonlyMap<string, string>,
): { text: string; warn: boolean } {
  if (row.pool_ids.length === 0) return { text: '未绑定', warn: true }
  // 绑着全部（未停用的）权限组：写「全部权限组」，不把名字一个个列出来
  if (names.size > 0 && row.pool_ids.length === names.size && row.pool_ids.every((id) => names.has(id))) return { text: '全部权限组', warn: row.node_count === 0 }
  const known = row.pool_ids.map((id) => names.get(id)).filter((n): n is string => n !== undefined)
  const text = known.length === 0 ? `${row.pool_ids.length} 个权限组` : known.length > LINE_SHOWN ? `${known.slice(0, LINE_SHOWN).join('、')} 等 ${known.length} 项` : known.join('、')
  return { text, warn: row.node_count === 0 }
}

const LINE_SHOWN = 4

export type SwitchKey = 'new' | 'renewal'

export interface SwitchView {
  checked: boolean
  disabled: boolean
  /** 灰着时的原因，悬停显示；能点为 null */
  reason: string | null
}

/** 行内「新购」「续费」开关：还没发布、一次性套餐的续费灰着并说原因 */
export function switchView(row: Pick<PlanRow, 'status' | 'kind' | 'allow_new_purchase' | 'allow_renewal'>, key: SwitchKey): SwitchView {
  const checked = key === 'new' ? row.allow_new_purchase : row.allow_renewal
  if (key === 'renewal' && row.kind === 'one_time') return { checked: false, disabled: true, reason: '一次性套餐不能续费' }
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

/** 待发布提示：有未发布的草稿版本时给一句话，没有为 null */
export function pendingNote(row: Pick<PlanRow, 'status' | 'draft_version'>): string | null {
  if (row.draft_version === null) return null
  return row.status === 'draft' ? `还没上架，v${row.draft_version} 待发布` : `有改动待发布 v${row.draft_version}`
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
