// 后台假后端「营销」几个文件共用的错误信封、字段与时间小工具、套餐引用（从 marketing.ts 拆出）

import type { Json, MockContext, MockResult } from '../types.ts'
import { plans } from './plans-store.ts'
import { PLAN_IDS } from './users.ts'
import { mockNow } from '../clock.ts'

// ---------------------------------------------------------------------------
// 工具：错误信封（幂等表存完整响应，错误也要按信封入表）、未知字段、时间
// ---------------------------------------------------------------------------
export const err = (status: number, code: string, message: string, fields?: Record<string, string>): MockResult => ({
  status,
  body: { error: { code, message, ...(fields ? { fields } : {}) } },
})

export const invalid = (fields: Record<string, string>) => err(422, 'validation_failed', '请求参数校验未通过', fields)

export const notFound = () => err(404, 'not_found', '资源不存在或无权访问')

/** 与后端 DisallowUnknownFields 一致：多一个字段就 400，前端字段拼错能在假后端上暴露 */
export function unknownField(body: Json, allowed: readonly string[]): string | null {
  return Object.keys(body).find((k) => !allowed.includes(k)) ?? null
}

export function reply(ctx: MockContext, result: MockResult) {
  ctx.send(result.status, result.body)
}

export const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i

export const days = (n: number) => new Date(mockNow() + n * 86_400_000).toISOString()

export const int = (v: unknown) => (typeof v === 'number' && Number.isInteger(v) ? v : null)

export const text = (v: unknown) => (typeof v === 'string' ? v : '')

export const page = (q: URLSearchParams, def: number, max: number) => {
  const limit = Number(q.get('limit'))
  const offset = Number(q.get('offset'))
  return { limit: limit >= 1 && limit <= max ? limit : def, offset: offset > 0 ? Math.floor(offset) : 0 }
}

// ---------------------------------------------------------------------------
// 套餐：GET v1/plans 归套餐模块（plans.ts），这里只借它的固定套餐 id 与种子价格，
// 让券的「适用套餐」与套餐卡在营销页上对得上套餐页
// ---------------------------------------------------------------------------
export const PRO = plans.find((p) => p.id === PLAN_IDS[1])!

// 只认在售的月付一档；不看币种与用户组（10-16 起只有人民币，套餐模块的种子正在去掉这两维）
export const PRO_MONTH = PRO.prices.find((p) => p.status === 'active' && p.billing_interval === 'month' && p.interval_count === 1)!
