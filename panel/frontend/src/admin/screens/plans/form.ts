// 套餐表单：详情页分块表单（基本、用量、销售、重置、加速、一次性）与整张表单的保存，新建表单；校验键名 = 后端 422 的 fields 键（12-07 从 logic.ts 拆出，只搬不改）

import { formatCount, GIB as GiB } from '../../../core/format'
import type { PlanDetail, PlanKind, TrafficReset, Visibility } from './schemas'
import {
  TIERS,
  activePrices,
  activeTierPrice,
  bytesToGb,
  draftVersion,
  kbpsToMbps,
  parseAmount,
  parseOptionalInt,
  strOrNull,
  yuanText,
} from './logic'
import type { Fields, TierKey } from './logic'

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
  // 页面上不再写「改价只影响之后的购买」，保存后在这里说一次
  return '已保存，只影响之后的购买'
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

export function createdToast(publish: boolean): string {
  return publish ? '已创建并上架' : '已保存，还没上架'
}
