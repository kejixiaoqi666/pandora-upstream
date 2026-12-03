import { z } from 'zod'
import { requestCorrelation } from './request-correlation'

/** 编号可以粘贴成大写；只接受完整 UUID，永不按尾号、IP 或账号补配。 */
export function lookupNumber(raw: string): string | null {
  return requestCorrelation(raw.trim()).full?.toLowerCase() ?? null
}

const actions = ['allow', 'pass', 'block', 'deny', 'observe', 'challenge', 'honeypot'] as const
const actionNames: Record<typeof actions[number], string> = {
  allow: '放行', pass: '放行', block: '拦截', deny: '拒绝', observe: '观察', challenge: '要求验证', honeypot: '蜜罐',
}
export const recordedAction = (value: typeof actions[number] | null) => value === null ? '无可识别的处置记录' : `${actionNames[value]}（${value}）`

const lookupRows = <T extends z.ZodType>(row: T) => z.object({ rows: z.array(row), has_more: z.boolean() })
const account = { user_id: z.string().nullable(), email: z.string() }
export const requestLookupResponse = z.object({
  request_id: z.string().refine((id) => lookupNumber(id) === id),
  gateway: lookupRows(z.object({ ...account, at: z.string(), source_id: z.string(), kind: z.string(), action: z.enum(actions).nullable() })),
  fetches: lookupRows(z.object({ ...account, at: z.string(), id: z.string(), subscription_id: z.string().nullable(), credential_id: z.string().nullable(),
    ua_family: z.string(), result: z.string(), format: z.string().nullable(), ops: z.boolean(),
  })),
})
export type RequestLookupResult = z.output<typeof requestLookupResponse>
