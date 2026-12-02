import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useCallback } from 'react'
import { z } from 'zod'
import type { ApiClient } from '../../../core/api'
import { useApi } from '../../../shell/runtime'
import { resellerApplicationSchema } from '../../reseller-entry'
import { PAGE_MAX, STATES, type ItemState } from './model'

export { useResellerMe, type ResellerMe } from '../../reseller-entry'

// ---------------------------------------------------------------------------
// 分销中心（reseller/handler 的 RegisterPublic）。金额一律分。
// 开、续、销毁、换链接都挂了幂等中间件，带一次意图一把的键。
// ---------------------------------------------------------------------------

export const itemSchema = z.object({
  id: z.string(),
  label: z.string(),
  plan_id: z.string(),
  plan_name: z.string(),
  state: z.enum(STATES),
  /** 待激活与永久的为 null */
  period_end: z.string().nullable(),
  /** 已停用的、站点没配分销专用域名时为空串 */
  link: z.string(),
  last_fetched_at: z.string().nullable(),
  traffic_limit: z.number().int().nullable(),
  traffic_used: z.number().int(),
  created_at: z.string(),
})
export type Item = z.output<typeof itemSchema>

export const listSchema = z.object({ items: z.array(itemSchema), total: z.number().int() })
export const openedSchema = z.object({ subscription_ids: z.array(z.string()), unit_price: z.number().int(), total: z.number().int() })
export const renewedSchema = z.object({ count: z.number().int(), total: z.number().int() })
export const destroyedSchema = z.object({ refund: z.number().int() })
export const rotatedSchema = z.object({ link: z.string() })

export interface ListFilter {
  q: string
  state: ItemState | ''
  kind?: string
  plan_id?: string
  expiry?: string
  offset: number
}

/** 列表每页份数 */
export const LIST_PAGE = 50

const RK = ['portal', 'reseller'] as const

function listParams(f: Omit<ListFilter, 'offset'>) {
  return { q: f.q.trim() || undefined, state: f.state || undefined, kind: f.kind || undefined, plan_id: f.plan_id || undefined, expiry: f.expiry || undefined }
}

const plansSchema = z.array(z.object({ id: z.string(), name: z.string(), kind: z.string() }))
export function useOwnedPlans() {
  const api = useApi()
  return useQuery({ queryKey: [...RK, 'owned-plans'], queryFn: ({ signal }) => api.get('v1/me/reseller/plans-owned', plansSchema, { signal }) })
}

export function useResellerList(f: ListFilter, enabled: boolean) {
  const api = useApi()
  return useQuery({
    queryKey: [...RK, 'list', f],
    queryFn: ({ signal }) =>
      api.get('v1/me/reseller/subscriptions', listSchema, {
        signal,
        query: { ...listParams(f), limit: LIST_PAGE, offset: f.offset },
      }),
    enabled,
    placeholderData: (prev) => prev,
  })
}

/** 导出用：按筛选一页 500 份翻完（最多 20 页 = 1 万份） */
export async function fetchAll(api: ApiClient, f: Omit<ListFilter, 'offset'>): Promise<Item[]> {
  const out: Item[] = []
  for (let page = 0; page < 20; page++) {
    const got = await api.get('v1/me/reseller/subscriptions', listSchema, {
      query: { ...listParams(f), limit: PAGE_MAX, offset: page * PAGE_MAX },
    })
    out.push(...got.items)
    if (out.length >= got.total || got.items.length === 0) break
  }
  return out
}

/** 开、续、销毁、换链接、改品牌名之后：总览（余额、份数）与列表一起刷新，余额也刷新 */
export function useInvalidateReseller() {
  const qc = useQueryClient()
  return useCallback(
    () => Promise.all([qc.invalidateQueries({ queryKey: RK }), qc.invalidateQueries({ queryKey: ['portal', 'balance'] })]),
    [qc],
  )
}

export function useApply() {
  const api = useApi()
  return useMutation({
    mutationFn: (body: { contact: string; channel: string; expected_volume: string }) => api.post('v1/me/reseller/apply', resellerApplicationSchema, { body }),
  })
}

export function useSetBrand() {
  const api = useApi()
  return useMutation({ mutationFn: (brand_name: string) => api.post('v1/me/reseller/brand', z.undefined(), { body: { brand_name } }) })
}

export interface OpenBody {
  plan_id: string
  price_id: string
  count: number
  labels: string[]
}

export function useOpen() {
  const api = useApi()
  return useMutation({ mutationFn: ({ body, key }: { body: OpenBody; key: string }) => api.post('v1/me/reseller/open', openedSchema, { body, idempotencyKey: key }) })
}

export interface RenewBody {
  subscription_ids: string[]
  links: string[]
}

export function useRenew() {
  const api = useApi()
  return useMutation({ mutationFn: ({ body, key }: { body: RenewBody; key: string }) => api.post('v1/me/reseller/renew', renewedSchema, { body, idempotencyKey: key }) })
}

export function useDestroy() {
  const api = useApi()
  return useMutation({
    mutationFn: ({ id, key }: { id: string; key: string }) => api.post(`v1/me/reseller/subscriptions/${id}/destroy`, destroyedSchema, { idempotencyKey: key }),
  })
}

export function useRotate() {
  const api = useApi()
  return useMutation({
    mutationFn: ({ id, key }: { id: string; key: string }) => api.post(`v1/me/reseller/subscriptions/${id}/rotate`, rotatedSchema, { idempotencyKey: key }),
  })
}
