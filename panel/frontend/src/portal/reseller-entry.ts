import { useQuery } from '@tanstack/react-query'
import { z } from 'zod'
import { useApi } from '../shell/runtime'

// ---------------------------------------------------------------------------
// GET v1/me/reseller（reseller/handler 的 meResponse）：分销中心总览，外框据它决定导航里有没有「分销中心」。
// 外框与分销中心页共用这一个查询键、这一份全字段 schema。不放进 queries.ts：那是登录前就加载的文件，
// 首屏预算贴着上限；本文件只被外框与分销中心页 import，随外框分包走。
// 门户的申请行没有 user_id / email（Go omitempty，只在后台有）。
// ---------------------------------------------------------------------------
export const resellerApplicationSchema = z.object({
  id: z.string(),
  contact: z.string(),
  channel: z.string(),
  expected_volume: z.string(),
  status: z.enum(['pending', 'approved', 'rejected']),
  reject_reason: z.string(),
  created_at: z.string(),
  reviewed_at: z.string().nullable(),
})

export const resellerMeSchema = z.object({
  enabled: z.boolean(),
  application: resellerApplicationSchema.nullable(),
  /** 空串 = 还不是分销商 */
  status: z.enum(['', 'active', 'suspended']),
  brand_name: z.string(),
  discount_bp: z.number().int(),
  daily_limit: z.number().int(),
  /** 分；不是分销商时为 0 */
  balance: z.number().int(),
  counts: z.object({ pending: z.number().int(), live: z.number().int(), expired: z.number().int(), ended: z.number().int() }),
})
export type ResellerMe = z.output<typeof resellerMeSchema>

const RESELLER_ME_KEY = ['portal', 'reseller', 'me'] as const

export function useResellerMe() {
  const api = useApi()
  return useQuery({
    queryKey: RESELLER_ME_KEY,
    queryFn: ({ signal }) => api.get('v1/me/reseller', resellerMeSchema, { signal }),
    // 余额与份数随开、续、销毁变：这些操作完成后主动失效；订单推送也会带动余额
    meta: { topics: ['orders.changed'] },
    staleTime: 60_000,
  })
}

/** 导航里显示「分销中心」：后台开放了，或本人已经是分销商（关了以后还能进去看自己卖出的） */
export const showResellerEntry = (me: ResellerMe | undefined): boolean => !!me && (me.enabled || me.status !== '')

/** 外框用：读到之前不显示（多数用户永远不是分销商，不为它闪一下） */
export function useResellerEntry(): boolean {
  return showResellerEntry(useResellerMe().data)
}
