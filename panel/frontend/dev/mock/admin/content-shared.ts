// 后台假后端「内容」几个文件共用的小工具与目录（从 content.ts 拆出）

import type { Json, MockContext, MockResult } from '../types.ts'
import { mockNow } from '../clock.ts'

// ---------------------------------------------------------------------------
// 工具
// ---------------------------------------------------------------------------
export const err = (status: number, code: string, message: string, fields?: Record<string, string>): MockResult => ({ status, body: { error: { code, message, ...(fields ? { fields } : {}) } } })

export const invalid = (fields: Record<string, string>) => err(422, 'validation_failed', '请求参数校验未通过', fields)

export const notFound = () => err(404, 'not_found', '资源不存在或无权访问')

export const conflict = (message: string) => err(409, 'conflict', message)

export const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i

export const RFC3339 = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$/

export const runes = (v: string) => [...v].length

export const at = (days: number, hours = 0) => new Date(mockNow() + days * 86_400_000 + hours * 3_600_000).toISOString()

/** 请求体读成对象；非法 JSON、未知字段、类型不符分别按 httpx.DecodeJSON 回 400 */
type Decoded = { ok: true; body: Json } | { ok: false; result: MockResult }

export async function decode(ctx: MockContext, shape: Record<string, 'string' | 'boolean' | 'number' | 'strings' | 'object' | 'array'>): Promise<Decoded> {
  const bad = (message: string): Decoded => ({ ok: false, result: err(400, 'bad_request', message) })
  const body = await ctx.body()
  if (!body) return bad('请求体不是合法的 JSON')
  for (const [k, v] of Object.entries(body)) {
    const want = shape[k]
    if (!want) return bad(`请求体包含未知字段 "${k}"`)
    const ok =
      want === 'strings'
        ? v === null || (Array.isArray(v) && v.every((x) => typeof x === 'string'))
        : want === 'object'
          ? v === null || isObject(v)
          : want === 'array'
            ? v === null || Array.isArray(v)
            : v === null || typeof v === want
    if (!ok) return bad(`字段 "${k}" 类型不正确`)
  }
  return { ok: true, body }
}

export const str = (v: unknown) => (typeof v === 'string' ? v : '')

export const isObject = (v: unknown): v is Record<string, unknown> => typeof v === 'object' && v !== null && !Array.isArray(v)

export const strs = (v: unknown) => (Array.isArray(v) ? (v as string[]) : [])

/** 解析、去重、排序 uuid；有非法值返回 null */
export function normalizeIds(raw: string[]): string[] | null {
  const out = new Set<string>()
  for (const v of raw) {
    if (!UUID.test(v.trim())) return null
    out.add(v.trim().toLowerCase())
  }
  return [...out].sort()
}

// ---------------------------------------------------------------------------
// 目录：套餐与用户组的 id 与 users.ts 的种子一致（公告定向到它们，用户端按它们过滤）
// ---------------------------------------------------------------------------
export const PLANS = [
  { id: '9c0e1a2b-3333-4b00-8000-000000000001', name: '标准版', status: 'active' },
  { id: '9c0e1a2b-3333-4b00-8000-000000000002', name: '专业版', status: 'active' },
  { id: '9c0e1a2b-3333-4b00-8000-000000000003', name: '家庭版', status: 'active' },
  { id: '9c0e1a2b-3333-4b00-8000-000000000004', name: '体验版', status: 'archived' },
]

export const GROUPS = [
  { id: '9c0e1a2b-2222-4b00-8000-000000000001', name: 'VIP' },
  { id: '9c0e1a2b-2222-4b00-8000-000000000002', name: '企业客户' },
  { id: '9c0e1a2b-2222-4b00-8000-000000000003', name: '体验用户' },
]
