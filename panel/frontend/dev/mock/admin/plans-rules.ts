// 后台假后端：套餐的校验规则与文案、自动生成套餐代码（从 plans-store.ts 拆出）

import type { Json } from '../types.ts'
import { activeNodesInPool } from './nodes-infra.ts'
import { GROUPS } from './users.ts'
import { setPlanSource } from './users-sub-edit.ts'
import { UUID, currentOf, find, isInt, livePool, str, trafficOf } from './plans-store.ts'
import type { Price } from './plans-store.ts'

// ---------------------------------------------------------------------------
// 校验规则与文案（同 Go rules.go）
// ---------------------------------------------------------------------------
const maxInt32 = 2147483647

const maxTrafficBytes = 1024 ** 5 // 1 PiB

const maxValidityDays = 36500

const maxResetLimit = 1000

const maxPlanPools = 500

const maxNameRunes = 120

const maxDescRunes = 2000

const maxAmountCents = 1_000_000 * 100 // 1,000,000 元 = 100,000,000 分

const isSubTier = (interval: string, count: number) =>
  (interval === 'month' && [1, 3, 6].includes(count)) || (interval === 'year' && [1, 2, 3].includes(count))

const tierKey = (interval: string, count: number) => `${interval}/${count}`

export function checkAmount(key: string, v: unknown, positive: boolean, fields: Record<string, string>) {
  if (typeof v !== 'number' || !Number.isInteger(v)) {
    fields[key] = '最多两位小数'
    return
  }
  if (v < 0) {
    fields[key] = '不能为负数'
    return
  }
  if (positive && v === 0) {
    fields[key] = '必须大于 0'
    return
  }
  if (v > maxAmountCents) {
    fields[key] = '不能超过 1000000 元'
  }
}

export function prepareBasic(nameIn: unknown, descIn: unknown, fields: Record<string, string>): { name: string; description: string | null } {
  const name = str(nameIn).trim()
  const nameRunes = [...name].length
  if (nameRunes === 0 || nameRunes > maxNameRunes || name.includes('\0')) {
    fields.name = `必填，最多 ${maxNameRunes} 个字符，且不能包含非法字符`
  }
  let description: string | null = null
  if (descIn !== undefined && descIn !== null) {
    const d = str(descIn).trim()
    if (d === '') {
      description = null
    } else if (d.includes('\0') || [...d].length > maxDescRunes) {
      fields.description = `最多 ${maxDescRunes} 个字符，且不能包含非法字符`
      description = d
    } else {
      description = d
    }
  }
  return { name, description }
}

export function validateUsage(inUsage: { traffic_bytes?: unknown; max_devices?: unknown; max_conns?: unknown; throttle_kbps?: unknown }, fields: Record<string, string>) {
  if (inUsage.traffic_bytes !== undefined && inUsage.traffic_bytes !== null) {
    const tb = inUsage.traffic_bytes
    if (!isInt(tb) || tb <= 0 || tb > maxTrafficBytes) {
      fields.traffic_bytes = '必须大于 0 且不超过 1 PiB；不限流量请留空'
    }
  }
  if (inUsage.max_devices !== undefined && inUsage.max_devices !== null) {
    const md = inUsage.max_devices
    if (!isInt(md) || md <= 0 || md > maxInt32) {
      fields.max_devices = '必须为正整数；不限设备请留空'
    }
  }
  if (inUsage.max_conns !== undefined && inUsage.max_conns !== null) {
    const mc = inUsage.max_conns
    if (!isInt(mc) || mc <= 0 || mc > maxInt32) {
      fields.max_conns = '必须为正整数；不限连接数请留空'
    }
  }
  if (inUsage.throttle_kbps !== undefined && inUsage.throttle_kbps !== null) {
    const tk = inUsage.throttle_kbps
    if (!isInt(tk) || tk <= 0 || tk > maxInt32) {
      fields.throttle_kbps = '必须为正整数；不限速请留空'
    }
  }
}

export function validateReset(price: unknown, limit: unknown, fields: Record<string, string>) {
  checkAmount('reset.price', price, true, fields)
  if (limit !== undefined && limit !== null) {
    if (!isInt(limit) || limit < 1 || limit > maxResetLimit) {
      fields['reset.limit'] = `次数上限为 1–${maxResetLimit}，不限请留空`
    }
  }
}

export function validateSales(
  kind: string,
  inSales: {
    visibility?: unknown
    visible_group_ids?: unknown
    allow_new_purchase?: unknown
    allow_renewal?: unknown
    allow_upgrade?: unknown
    recommended?: unknown
  },
  fields: Record<string, string>,
) {
  const vis = str(inSales.visibility) || 'public'
  if (!['public', 'authenticated', 'group', 'hidden'].includes(vis)) {
    fields.visibility = '不支持的可见范围'
  }
  const groups = Array.isArray(inSales.visible_group_ids) ? (inSales.visible_group_ids as unknown[]) : []
  if (
    inSales.visible_group_ids !== undefined &&
    inSales.visible_group_ids !== null &&
    (!Array.isArray(inSales.visible_group_ids) || groups.some((g) => typeof g !== 'string' || !UUID.test(g)) || new Set(groups).size !== groups.length)
  ) {
    fields.visible_group_ids = '必须是无重复的 UUID 列表'
  } else {
    for (const gid of groups) {
      if (!GROUPS.some((g) => g.id === gid)) {
        fields.visible_group_ids = '用户组不存在'
        break
      }
    }
  }
  if (!fields.visible_group_ids) {
    if (vis === 'group' && groups.length === 0) {
      fields.visible_group_ids = '指定用户组可见时至少选一个用户组'
    }
    if (vis !== 'group' && groups.length > 0) {
      fields.visible_group_ids = '只有指定用户组可见时才能选用户组'
    }
  }
  if (kind === 'one_time' && inSales.allow_renewal === true) {
    fields.allow_renewal = '一次性套餐不能续费'
  }
}

export function validateTiers(tiers: unknown, fields: Record<string, string>) {
  if (!Array.isArray(tiers) || tiers.length === 0) {
    fields.prices = '订阅套餐至少设一档价格'
    return
  }
  const seen = new Set<string>()
  tiers.forEach((t: Json, i: number) => {
    const key = `prices.${i}`
    const bi = str(t?.billing_interval)
    const ic = Number(t?.interval_count)
    if (!isSubTier(bi, ic)) {
      fields[key] = '周期只能是月付、季付、半年付或年付'
      return
    }
    const tk = tierKey(bi, ic)
    if (seen.has(tk)) {
      fields[key] = '同一周期只能有一档价格'
      return
    }
    seen.add(tk)
    checkAmount(`${key}.unit_amount`, t?.unit_amount, false, fields)
  })
}

export function validateTierChanges(changes: unknown, fields: Record<string, string>) {
  if (!Array.isArray(changes) || changes.length === 0) {
    fields.prices = '至少给出一档价格'
    return
  }
  const seen = new Set<string>()
  changes.forEach((t: Json, i: number) => {
    const key = `prices.${i}`
    const bi = str(t?.billing_interval)
    const ic = Number(t?.interval_count)
    if (!isSubTier(bi, ic)) {
      fields[key] = '周期只能是月付、季付、半年付或年付'
      return
    }
    const tk = tierKey(bi, ic)
    if (seen.has(tk)) {
      fields[key] = '同一周期只能出现一次'
      return
    }
    seen.add(tk)
    if (t?.unit_amount !== undefined && t?.unit_amount !== null) {
      checkAmount(`${key}.unit_amount`, t.unit_amount, false, fields)
    }
  })
}

export function validateOneTime(inOne: { unit_amount?: unknown; validity_days?: unknown }, fields: Record<string, string>) {
  checkAmount('unit_amount', inOne.unit_amount, false, fields)
  if (inOne.validity_days !== undefined && inOne.validity_days !== null) {
    const vd = inOne.validity_days
    if (!isInt(vd) || vd < 1 || vd > maxValidityDays) {
      fields.validity_days = `有效天数为 1–${maxValidityDays}，永久请留空`
    }
  }
}

export function poolProblems(ids: unknown): string | null {
  if (ids === undefined || ids === null) return null
  if (!Array.isArray(ids) || ids.some((x) => typeof x !== 'string' || !UUID.test(x)) || new Set(ids).size !== ids.length) {
    return '必须是无重复的 UUID 列表'
  }
  if (ids.length > maxPlanPools) {
    return `一个套餐最多绑定 ${maxPlanPools} 个权限组`
  }
  if (ids.some((x) => !livePool(x as string))) {
    return '包含不存在或已停用的权限组'
  }
  return null
}

export function publishProblems(p: { prices: Price[]; pool_ids: string[] }): Record<string, string> | null {
  const activePrices = p.prices.filter((x) => x.status === 'active')
  if (activePrices.length === 0) {
    return { prices: '发布前至少设一档在售价格' }
  }
  if (p.pool_ids.length === 0) {
    return { pool_ids: '发布前至少绑定一个权限组' }
  }
  const assignable = p.pool_ids.filter(livePool)
  if (assignable.length === 0) {
    return { pool_ids: '绑定的权限组都已停用：先在「节点与服务器 › 权限组」里启用，或换绑一个启用中的池' }
  }
  const totalActiveNodes = p.pool_ids.reduce((sum, pid) => sum + activeNodesInPool(pid), 0)
  if (totalActiveNodes === 0) {
    return { pool_ids: '绑定池中至少需要一个可服务节点' }
  }
  return null
}

// ---------------------------------------------------------------------------
// autoCode：逐行移植自 code.go (autoCodeBase + pickCode)
// ---------------------------------------------------------------------------
const codeWords: Record<string, string> = {
  标准: 'standard',
  专业: 'pro',
  高级: 'premium',
  家庭: 'family',
  体验: 'trial',
  试用: 'trial',
  企业: 'enterprise',
  定制: 'custom',
  基础: 'basic',
  旗舰: 'ultimate',
  年: 'yearly',
  季: 'quarterly',
  月: 'monthly',
  旧: 'legacy',
  新: 'new',
  学生: 'student',
  团队: 'team',
  个人: 'personal',
}

const codeWordOrder: string[] = Object.keys(codeWords).sort((a, b) => {
  const la = [...a].length
  const lb = [...b].length
  if (la !== lb) return lb - la
  return a.localeCompare(b)
})

const maxCodeBase = 32

export function autoCodeBase(name: string): string {
  let s = name.trim()
  for (const k of codeWordOrder) {
    s = s.replaceAll(k, ` ${codeWords[k]} `)
  }
  const chars: string[] = []
  let dash = false
  for (const r of s.toLowerCase()) {
    const code = r.charCodeAt(0)
    if (r.length === 1 && ((code >= 97 && code <= 122) || (code >= 48 && code <= 57))) {
      if (dash && chars.length > 0) {
        chars.push('-')
      }
      dash = false
      chars.push(r)
      continue
    }
    dash = true
  }
  let base = chars.join('')
  if (base.length > maxCodeBase) {
    base = base.slice(0, maxCodeBase).replace(/-+$/, '')
  }
  if (base.length === 0) return 'plan'
  if (base.length === 1) return `plan-${base}`
  return base
}

export function pickCode(base: string, taken: string[]): string {
  const used = new Set(taken)
  if (!used.has(base)) return base
  for (let i = 2; ; i++) {
    const c = `${base}-${i}`
    if (!used.has(c)) return c
  }
}

export function autoCode(name: string, taken: string[]): string {
  return pickCode(autoCodeBase(name), taken)
}

// 用户详情「调整」换套餐读套餐：users-sub-edit.ts 不能反过来 import 本文件（本文件 import users.ts，会成环）
setPlanSource((id) => {
  const p = find(id)
  if (!p) return null
  const v = currentOf(p)
  return {
    id: p.id,
    name: p.name,
    kind: p.kind,
    traffic_reset: p.traffic_reset,
    published: v !== undefined,
    version: v?.version ?? 0,
    max_devices: v?.max_devices ?? null,
    traffic_bytes: trafficOf(v),
    throttle_kbps: v?.throttle_kbps ?? null,
  }
})
