import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { noContent, type ApiClient } from '../../../core/api'
import { useApi } from '../../../shell/runtime'
import { RESELLER_KEY, resellerApplicationSchema } from '../../queries'
import {
  accountsSchema,
  destroyedSchema,
  destroyPreviewSchema,
  openedSchema,
  planChoicesSchema,
  renewedSchema,
  resellerListSchema,
  rotatedSchema,
  statsSchema,
  usageDigestSchema,
  type ResellerItem,
  type ResellerState,
} from './schemas'

// 分销中心的读写（Go reseller handler 的 RegisterPublic）。总览 GET v1/me/reseller 与外框同键，在 queries.ts。
// 开、续、销毁、换链接挂了幂等（作用域 reseller_open / renew / destroy / rotate）：键由调用方按意图给（common/intent）。
// 开、续、销毁动钱：成功后失效总览（余额、份数）、列表、余额与流水。

const LIST_KEY = ['customer', 'reseller', 'list'] as const

export interface ListFilter {
  state: ResellerState | ''
  q: string
  offset: number
}

export const PAGE_SIZE = 20

export function useResellerList(filter: ListFilter, enabled: boolean) {
  const api = useApi()
  return useQuery({
    queryKey: [...LIST_KEY, filter],
    queryFn: ({ signal }) =>
      api.get('v1/me/reseller/subscriptions', resellerListSchema, {
        query: { limit: PAGE_SIZE, offset: filter.offset, ...(filter.state ? { state: filter.state } : {}), ...(filter.q ? { q: filter.q } : {}) },
        signal,
      }),
    enabled,
    placeholderData: keepPreviousData,
    meta: { topics: ['subscriptions.changed', 'orders.changed'] },
  })
}

/** Go ResellerPageMax：列表一页最多几份，导出按它一页页取 */
const EXPORT_PAGE = 500
/** 最多取几页（10000 份），防止总数一直变时停不下来 */
const EXPORT_PAGES = 20

/**
 * 导出用：按筛选一页页取全（新开的在前）；给了 want 就只留这些 id，凑齐即停（刚开的一批都在最前面，通常一页就够）。
 */
export async function fetchResellerItems(api: ApiClient, filter: Omit<ListFilter, 'offset'>, want?: ReadonlySet<string>): Promise<ResellerItem[]> {
  const out: ResellerItem[] = []
  for (let page = 0, seen = 0; page < EXPORT_PAGES; page++) {
    const got = await api.get('v1/me/reseller/subscriptions', resellerListSchema, {
      query: { limit: EXPORT_PAGE, offset: page * EXPORT_PAGE, ...(filter.state ? { state: filter.state } : {}), ...(filter.q ? { q: filter.q } : {}) },
    })
    seen += got.items.length
    out.push(...(want ? got.items.filter((i) => want.has(i.id)) : got.items))
    if ((want && out.length >= want.size) || seen >= got.total || got.items.length === 0) break
  }
  return out
}

export function usePlanChoices(enabled: boolean) {
  const api = useApi()
  return useQuery({
    queryKey: ['customer', 'reseller', 'plans-owned'],
    queryFn: ({ signal }) => api.get('v1/me/reseller/plans-owned', planChoicesSchema, { signal }),
    enabled,
  })
}

export function useUsageDigest(id: string | null) {
  const api = useApi()
  return useQuery({
    queryKey: ['customer', 'reseller', 'usage', id],
    queryFn: ({ signal }) => api.get(`v1/me/reseller/subscriptions/${encodeURIComponent(id!)}/usage`, usageDigestSchema, { signal }),
    enabled: id !== null,
  })
}

export function useDestroyPreview(id: string | null) {
  const api = useApi()
  return useQuery({
    queryKey: ['customer', 'reseller', 'destroy-preview', id],
    queryFn: ({ signal }) => api.get(`v1/me/reseller/subscriptions/${encodeURIComponent(id!)}/destroy-preview`, destroyPreviewSchema, { signal }),
    enabled: id !== null,
    staleTime: 0,
    gcTime: 0,
  })
}

/** 动钱的写成功后：总览（余额、份数）、列表、可选套餐、外框余额 */
function useAfterMoney() {
  const client = useQueryClient()
  return () => {
    void client.invalidateQueries({ queryKey: RESELLER_KEY })
    void client.invalidateQueries({ queryKey: ['customer', 'balance'] })
  }
}

export function useApply() {
  const api = useApi()
  const client = useQueryClient()
  return useMutation({
    mutationFn: (body: { contact: string; channel: string; expected_volume: string }) =>
      api.post('v1/me/reseller/apply', resellerApplicationSchema, { body }),
    onSettled: () => void client.invalidateQueries({ queryKey: RESELLER_KEY, exact: true }),
  })
}

export function useSetBrand() {
  const api = useApi()
  const client = useQueryClient()
  return useMutation({
    mutationFn: (brand: string) => api.post('v1/me/reseller/brand', noContent, { body: { brand_name: brand } }),
    onSuccess: () => void client.invalidateQueries({ queryKey: RESELLER_KEY, exact: true }),
  })
}

export function useOpen() {
  const api = useApi()
  const after = useAfterMoney()
  return useMutation({
    mutationFn: ({ body, key }: { body: { plan_id: string; price_id: string; count: number; labels: string[] }; key: string }) =>
      api.post('v1/me/reseller/open', openedSchema, { body, idempotencyKey: key }),
    onSettled: after,
  })
}

export function useRenew() {
  const api = useApi()
  const after = useAfterMoney()
  return useMutation({
    mutationFn: ({ body, key }: { body: { subscription_ids: string[]; links: string[]; price_id: string | null }; key: string }) =>
      api.post('v1/me/reseller/renew', renewedSchema, { body, idempotencyKey: key }),
    onSettled: after,
  })
}

export function useDestroy() {
  const api = useApi()
  const after = useAfterMoney()
  return useMutation({
    mutationFn: ({ id, key }: { id: string; key: string }) =>
      api.post(`v1/me/reseller/subscriptions/${encodeURIComponent(id)}/destroy`, destroyedSchema, { idempotencyKey: key }),
    onSettled: after,
  })
}

export function useRotate() {
  const api = useApi()
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({ id, key }: { id: string; key: string }) =>
      api.post(`v1/me/reseller/subscriptions/${encodeURIComponent(id)}/rotate`, rotatedSchema, { idempotencyKey: key }),
    onSettled: () => void client.invalidateQueries({ queryKey: LIST_KEY }),
  })
}

export function useResellerStats(enabled: boolean) {
  const api = useApi()
  return useQuery({
    queryKey: ['customer', 'reseller', 'stats'],
    queryFn: ({ signal }) => api.get('v1/me/reseller/stats', statsSchema, { signal }),
    enabled,
    meta: { topics: ['subscriptions.changed', 'orders.changed'] },
  })
}

/** 给还没挂靠账号的分销订阅补建账号（一次一批，可重复点）；成功后刷新总览（未挂份数）与列表（账号邮箱） */
export function useEnsureAccounts() {
  const api = useApi()
  const client = useQueryClient()
  return useMutation({
    mutationFn: () => api.post('v1/me/reseller/accounts', accountsSchema, { body: {} }),
    onSettled: () => void client.invalidateQueries({ queryKey: RESELLER_KEY }),
  })
}
