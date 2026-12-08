import { z } from 'zod'

// 订阅不活跃暂停（2026-12-08）：开启后，判定窗口内节点流量低于门槛的订阅暂停拉取（到期照走、节点名单不动）。
// GET/PUT v1/subscription-inactivity、POST v1/subscription-inactivity/preview 回同一形状。

export const inactivitySchema = z.object({
  enabled: z.boolean(),
  days: z.number().int(),
  threshold_mb: z.number().int(),
  // 按这份策略现在满窗口且用量不足的订阅数（不含管理员、豁免、已暂停）
  would_pause: z.number().int(),
})
export type Inactivity = z.infer<typeof inactivitySchema>

export type PausedBy = 'system' | 'reseller' | 'admin'

export const pausedItemSchema = z.object({
  id: z.string(),
  user_id: z.string(),
  user_email: z.string(),
  plan_id: z.string(),
  plan_name: z.string(),
  label: z.string().nullable(),
  reseller: z.boolean(),
  paused_at: z.string(),
  paused_by: z.enum(['system', 'reseller', 'admin']),
  current_period_end: z.string().nullable(),
})

export const pausedListSchema = z.object({ items: z.array(pausedItemSchema), total: z.number().int() })

export const resumedSchema = z.object({ resumed: z.number().int() })

export const INACTIVITY_DAYS = { min: 7, max: 90 } as const
export const INACTIVITY_MB = { min: 1, max: 102400 } as const

/** 暂停来源的中文 */
export function pausedByText(by: PausedBy): string {
  switch (by) {
    case 'system':
      return '长期未用'
    case 'reseller':
      return '分销商暂停'
    case 'admin':
      return '后台暂停'
  }
}

export interface InactivityForm {
  enabled: boolean
  days: string
  mb: string
}

export type InactivityCheck =
  | { ok: true; body: { enabled: boolean; days: number; threshold_mb: number } }
  | { ok: false; fields: Partial<Record<'days' | 'threshold_mb', string>> }

/** 校验表单：天数 7–90、门槛 1–102400 MB，都是整数 */
export function checkInactivityForm(f: InactivityForm): InactivityCheck {
  const fields: Partial<Record<'days' | 'threshold_mb', string>> = {}
  const days = toInt(f.days)
  const mb = toInt(f.mb)
  if (days === null || days < INACTIVITY_DAYS.min || days > INACTIVITY_DAYS.max) fields.days = '天数需在 7 到 90 之间'
  if (mb === null || mb < INACTIVITY_MB.min || mb > INACTIVITY_MB.max) fields.threshold_mb = '流量门槛需在 1 到 102400 MB 之间'
  if (days === null || mb === null || Object.keys(fields).length > 0) return { ok: false, fields }
  return { ok: true, body: { enabled: f.enabled, days, threshold_mb: mb } }
}

function toInt(s: string): number | null {
  const t = s.trim()
  if (!/^\d{1,6}$/.test(t)) return null
  return Number(t)
}

/** 表单是否和已存的不同 */
export function inactivityDirty(f: InactivityForm, saved: Inactivity): boolean {
  return f.enabled !== saved.enabled || f.days.trim() !== String(saved.days) || f.mb.trim() !== String(saved.threshold_mb)
}

/** 开启时的确认文案：说清会发生什么 */
export function enableConfirmText(would: number, days: number): string {
  if (would === 0) return `按现在的设置没有订阅会被暂停。之后连续 ${days} 天几乎不用的订阅，会先收到预告，3 天后暂停。`
  return `现在有 ${would} 份订阅满足条件。它们会先收到「即将暂停」预告，3 天内仍不使用才暂停；暂停后用户可在用户端自己恢复。`
}
