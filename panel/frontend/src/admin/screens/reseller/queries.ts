import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useCallback } from 'react'
import { z } from 'zod'
import { useApi } from '../../../shell/runtime'
import { invalidateWithTasks } from '../../tasks'

export { useFailure } from '../../actions'

// ---------------------------------------------------------------------------
// 后台「分销」：申请审核、分销商（reseller/handler 的 RegisterAdmin）与分销设置（settings 的 v1/settings/reseller）。
// 形状照 Go 的 DTO：后台申请行带 user_id 与 email（omitempty，后台恒有）。
// ---------------------------------------------------------------------------

export const applicationSchema = z.object({
  id: z.string(),
  contact: z.string(),
  channel: z.string(),
  expected_volume: z.string(),
  status: z.enum(['pending', 'approved', 'rejected']),
  reject_reason: z.string(),
  created_at: z.string(),
  reviewed_at: z.string().nullable(),
  user_id: z.string(),
  email: z.string(),
})
export type Application = z.output<typeof applicationSchema>

export const applicationsSchema = z.object({
  items: z.array(applicationSchema),
  total: z.number().int(),
  pending: z.number().int(),
})

/** 一段时间里卖出的份数与金额（分）：spent 是他付给平台的，refunded 是销毁退给他的 */
const salesTotalsSchema = z.object({
  opened: z.number().int(),
  renewed: z.number().int(),
  spent: z.number().int(),
  refunded: z.number().int(),
})
export type SalesTotals = z.output<typeof salesTotalsSchema>

export const resellerSchema = z.object({
  user_id: z.string(),
  email: z.string(),
  status: z.enum(['active', 'suspended']),
  brand_name: z.string(),
  // 分销商填的 TG 群链接（导入页「一键加入 TG 群」）；老版本后端没有这一项，缺省当没填
  telegram_url: z.string().default(''),
  // 加群按钮文字，空 = 缺省文字
  telegram_label: z.string().default(''),
  // 分销商自己店铺的续费页（导入页「去续费」）；老版本后端没有这一项，缺省当没填
  renew_url: z.string().default(''),
  // 分销商填的自定义线路（他卖出的订阅里只显示名字的占位线路）；老版本后端没有这一项，缺省当没填
  custom_lines: z.array(z.string()).default([]),
  // 分销商填的品牌简介与介绍（礼品卡兑换后的导入页显示）；老版本后端没有，缺省当没填
  tagline: z.string().default(''),
  intro: z.string().default(''),
  note: z.string(),
  /** 专属折扣（万分比）；null = 跟统一折扣 */
  discount_bp: z.number().int().nullable(),
  /** 专属每天上限（份）；null = 跟统一上限 */
  daily_limit: z.number().int().nullable(),
  approved_at: z.string(),
  /** 卖出与收入：累计、本月（站点时区） */
  sales: z.object({ all: salesTotalsSchema, month: salesTotalsSchema }),
})
export type Reseller = z.output<typeof resellerSchema>

/** 一位分销商的统计（与他自己分销中心的同一份）：days 是近 30 天，旧的在前，没数的日子全零 */
export const resellerStatsSchema = z.object({
  week: salesTotalsSchema,
  month: salesTotalsSchema,
  all: salesTotalsSchema,
  days: z.array(salesTotalsSchema.extend({ date: z.string() })),
})

export const resellersSchema = z.object({
  items: z.array(resellerSchema),
  total: z.number().int(),
})

export const resellerSettingsSchema = z.object({
  enabled: z.boolean(),
  discount_bp: z.number().int(),
  daily_limit: z.number().int(),
  // 礼品卡卡密前缀（只是显示）；老版本后端没有，缺省没有前缀
  gift_card_prefix: z.string().default(''),
})
export type ResellerSettings = z.output<typeof resellerSettingsSchema>

/** 每页条数（后端上限 100） */
export const PAGE = 20

const RK = ['admin', 'reseller'] as const

export function useApplications(status: string, offset: number) {
  const api = useApi()
  return useQuery({
    queryKey: [...RK, 'applications', status, offset],
    queryFn: ({ signal }) =>
      api.get('v1/reseller/applications', applicationsSchema, { signal, query: { ...(status ? { status } : {}), limit: PAGE, offset } }),
    placeholderData: (prev) => prev,
  })
}

export function useResellers(status: string, offset: number) {
  const api = useApi()
  return useQuery({
    queryKey: [...RK, 'resellers', status, offset],
    queryFn: ({ signal }) => api.get('v1/resellers', resellersSchema, { signal, query: { ...(status ? { status } : {}), limit: PAGE, offset } }),
    placeholderData: (prev) => prev,
  })
}

export function useResellerStats(id: string) {
  const api = useApi()
  return useQuery({
    queryKey: [...RK, 'stats', id],
    queryFn: ({ signal }) => api.get(`v1/resellers/${encodeURIComponent(id)}/stats`, resellerStatsSchema, { signal }),
  })
}

export function useResellerSettings() {
  const api = useApi()
  return useQuery({
    queryKey: [...RK, 'settings'],
    queryFn: ({ signal }) => api.get('v1/settings/reseller', resellerSettingsSchema, { signal }),
  })
}

/** 写后整组失效（申请、分销商、设置都在 RK 下）；审核申请会改侧栏「分销」徽标，待办一起失效 */
export function useInvalidateReseller() {
  const qc = useQueryClient()
  return useCallback(() => invalidateWithTasks(qc, RK), [qc])
}
