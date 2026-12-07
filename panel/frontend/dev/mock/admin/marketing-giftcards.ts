// 后台假后端：礼品卡（从 marketing.ts 拆出）

import { randomUUID } from 'node:crypto'
import type { Json } from '../types.ts'
import { plans } from './plans-store.ts'
import { randomCode } from './marketing-coupons.ts'
import { PRO, PRO_MONTH, UUID, days } from './marketing-shared.ts'

// ---------------------------------------------------------------------------
// 礼品卡（契约后台-06 · 礼品卡，R4 R17）
// ---------------------------------------------------------------------------
export interface Rewards {
  balance?: number
  traffic_bytes?: number
  expire_days?: number
  reset_quota?: boolean
  plan_id?: string
  price_id?: string
  pool?: Array<{ label: string; weight: number; balance?: number; traffic_bytes?: number; expire_days?: number }>
}

export interface Template {
  id: string
  name: string
  type: 'general' | 'plan' | 'mystery'
  status: 'active' | 'paused' | 'archived'
  rewards: Rewards
  conditions: { new_user_only?: boolean; paid_user_only?: boolean }
  limits: { max_use_per_user?: number }
  created_at: string
}

export interface Code {
  id: string
  code: string
  status: 'unused' | 'used' | 'disabled' | 'expired'
  batch_id: string
  expires_at?: string
  used_email?: string
  used_at?: string
  created_at: string
  template_id: string
}

interface Batch {
  id: string
  template_id: string
  prefix: string
  count: number
  expires_at: string | null
  created_by_email: string | null
  created_at: string
  exported_at: string | null
  exported_by_email: string | null
}

const GB = 1024 ** 3

export const templates: Template[] = [
  { id: randomUUID(), name: '100 元余额卡', type: 'general', status: 'active', rewards: { balance: 10000 }, conditions: {}, limits: { max_use_per_user: 1 }, created_at: days(-40) },
  { id: randomUUID(), name: '专业版月卡', type: 'plan', status: 'active', rewards: { plan_id: PRO.id, price_id: PRO_MONTH.id }, conditions: { new_user_only: true }, limits: {}, created_at: days(-30) },
  { id: randomUUID(), name: '流量加油包', type: 'general', status: 'active', rewards: { traffic_bytes: 100 * GB }, conditions: {}, limits: {}, created_at: days(-25) },
  {
    id: randomUUID(),
    name: '国庆盲盒',
    type: 'mystery',
    status: 'paused',
    rewards: { pool: [{ label: '¥5 余额', weight: 80, balance: 500 }, { label: '50 GB 流量', weight: 18, traffic_bytes: 50 * GB }, { label: '30 天会员', weight: 2, expire_days: 30 }] },
    conditions: {},
    limits: {},
    created_at: days(-3),
  },
]

export const batches: Batch[] = []

export const codes: Code[] = []

export const usages: Array<{ template_id: string; code_id: string; user_email: string; granted: Json; prize_label?: string; redeemed_at: string }> = []

export const mask = (code: string) => (code.length <= 8 ? '•'.repeat(code.length) : code.slice(0, -8) + '•'.repeat(8))

export function mintBatch(t: Template, count: number, prefix: string, expiresAt: string | null, by: string | null, ageDays = 0): Batch {
  const batch: Batch = { id: randomUUID(), template_id: t.id, prefix, count, expires_at: expiresAt, created_by_email: by, created_at: days(-ageDays), exported_at: null, exported_by_email: null }
  batches.unshift(batch)
  for (let i = 0; i < count; i++) {
    codes.push({ id: randomUUID(), code: prefix + randomCode(12), status: 'unused', batch_id: batch.id, ...(expiresAt ? { expires_at: expiresAt } : {}), created_at: batch.created_at, template_id: t.id })
  }
  return batch
}

// 存量批次按 D-C-4 一律记为已导出；再各兑出几张、停用一张
;[
  [templates[0]!, 40, 'GC', 32],
  [templates[1]!, 24, 'PRO', 12],
  [templates[2]!, 30, '', 5],
].forEach(([t, n, prefix, age]) => {
  const b = mintBatch(t as Template, n as number, prefix as string, null, 'linzhou@example.test', age as number)
  b.exported_at = b.created_at
  b.exported_by_email = 'linzhou@example.test'
  codes
    .filter((c) => c.batch_id === b.id)
    .slice(0, 5)
    .forEach((c, i) => {
      if (i === 4) return void (c.status = 'disabled')
      c.status = 'used'
      c.used_email = ['zhang.wei@example.net', 'grace.h@mail.example.org', 'wu.qing@example.org', 'lin.xiao@mail.example.test'][i]!
      c.used_at = days(-i - 0.4)
      const t2 = t as Template
      usages.push({ template_id: t2.id, code_id: c.id, user_email: c.used_email, granted: grantedOf(t2), redeemed_at: c.used_at })
    })
})

function grantedOf(t: Template): Json {
  if (t.type === 'plan') return {}
  const { balance, traffic_bytes, expire_days, reset_quota } = t.rewards
  return { ...(balance ? { balance } : {}), ...(traffic_bytes ? { traffic_bytes } : {}), ...(expire_days ? { expire_days } : {}), ...(reset_quota ? { reset_quota } : {}) }
}

/** 套餐卡的价格档已不在售（templateDTO.PriceArchived） */
const priceArchived = (t: Template) => {
  if (t.type !== 'plan' || !t.rewards.price_id) return false
  const price = plans.find((p) => p.id === t.rewards.plan_id)?.prices.find((p) => p.id === t.rewards.price_id)
  return !price || price.status !== 'active'
}

export const templateView = (t: Template) => {
  const own = codes.filter((c) => c.template_id === t.id)
  return { ...t, code_total: own.length, code_used: own.filter((c) => c.status === 'used').length, price_archived: priceArchived(t) }
}

export const batchView = (b: Batch) => {
  const own = codes.filter((c) => c.batch_id === b.id)
  return {
    ...b,
    template_name: templates.find((t) => t.id === b.template_id)?.name ?? '',
    used: own.filter((c) => c.status === 'used').length,
    disabled: own.filter((c) => c.status === 'disabled').length,
  }
}

export const codeView = (c: Code) => {
  const { code, ...rest } = c
  return { ...rest, code_masked: mask(code) }
}

/** validateRewards 的复刻 */
export function rewardsError(type: string, r: Rewards): string | null {
  if (type === 'general') {
    if (!(r.balance! > 0) && !(r.traffic_bytes! > 0) && !(r.expire_days! > 0) && !r.reset_quota) return '通用卡至少要送一样东西：余额、流量、延长到期或重置流量'
    if (r.balance! < 0 || r.traffic_bytes! < 0 || r.expire_days! < 0) return '奖励数值不能为负'
    if (r.expire_days! > 3650) return '延长天数不能超过 3650 天'
    return null
  }
  if (type === 'plan') {
    if (!r.plan_id) return '套餐卡必须指定套餐'
    if (!UUID.test(r.plan_id)) return '套餐标识格式不正确'
    // giftcard checkCatalogRefs：套餐卡必须带价格档，且在售、属于该套餐
    const plan = plans.find((p) => p.id === r.plan_id)
    if (!plan) return '套餐不存在'
    const price = plan.prices.find((p) => p.id === r.price_id)
    if (!r.price_id || !price || price.status !== 'active') return '价格档不存在、已停售或不属于该套餐'
    return null
  }
  if (type === 'mystery') {
    const pool = r.pool ?? []
    if (pool.length < 2) return '盲盒至少要有 2 个奖品，否则它就是一张普通卡'
    if (pool.length > 50) return '盲盒奖品不能超过 50 个'
    for (const [i, p] of pool.entries()) {
      if (!p.label?.trim()) return `第 ${i + 1} 个奖品缺少名称 —— 用户中奖后要看到它`
      if (!(p.weight > 0)) return `第 ${i + 1} 个奖品的权重必须大于 0（权重为 0 等于永远抽不到，不如直接删掉）`
      if (!(p.balance! > 0) && !(p.traffic_bytes! > 0) && !(p.expire_days! > 0)) return `第 ${i + 1} 个奖品什么都不送`
    }
    return null
  }
  return '不支持的卡型'
}

export const REWARD_FIELDS = ['balance', 'traffic_bytes', 'expire_days', 'reset_quota', 'plan_id', 'price_id', 'pool']

export const PRIZE_FIELDS = ['label', 'weight', 'balance', 'traffic_bytes', 'expire_days']

export const CONDITION_FIELDS = ['new_user_only', 'paid_user_only']

export const LIMIT_FIELDS = ['max_use_per_user']

export function csvCell(v: string) {
  return /[",\r\n]/.test(v) ? `"${v.replace(/"/g, '""')}"` : v
}
