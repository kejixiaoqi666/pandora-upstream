import { keepPreviousData, useQuery, useQueryClient } from '@tanstack/react-query'
import { useCallback } from 'react'
import { useApi } from '../../../shell/runtime'
import { usersSchema, type UserRow } from '../users/queries'
import { adjustmentsSchema, latePaymentsSchema, manualPreviewSchema, orderResponseSchema, ordersSchema, paymentHistorySchema, paymentSettingsSchema, providersSchema, providerTestSchema, type LateStatus } from './schemas'

export * from './schemas'

const BK = ['admin', 'billing'] as const
export const ORDERS_PAGE = 25
export const LATE_PAGE = 25
const orderTopics = ['orders.changed'] as const

interface OrdersParams {
  q?: string
  /** 逗号分隔的后端状态（R63 多值白名单） */
  status?: string
  /** 逗号分隔的订单种类 */
  kind?: string
  /** 逗号分隔的下单来源 */
  source?: string
  /** created（缺省）或 amount；dir 缺省 desc */
  sort?: string
  dir?: string
  user_id?: string
  /** created_at 上界（ISO），「超时未支付」筛选用 */
  to?: string
  offset: number
}

export function useOrders(params: OrdersParams) {
  const api = useApi()
  return useQuery({
    queryKey: [...BK, 'orders', params],
    queryFn: ({ signal }) => api.get('v1/orders', ordersSchema, { signal, query: { ...params, limit: ORDERS_PAGE } }),
    meta: { topics: orderTopics },
    placeholderData: keepPreviousData,
  })
}

export function useOrder(id: string | null) {
  const api = useApi()
  return useQuery({
    queryKey: [...BK, 'order', id],
    queryFn: ({ signal }) => api.get(`v1/orders/${encodeURIComponent(id!)}`, orderResponseSchema, { signal }).then((r) => r.order),
    enabled: id !== null,
    meta: { topics: orderTopics },
  })
}

/** 订单的支付记录 */
export function useOrderPayments(id: string | null) {
  const api = useApi()
  return useQuery({
    queryKey: [...BK, 'payments', id],
    queryFn: ({ signal }) => api.get(`v1/orders/${encodeURIComponent(id!)}/payments`, paymentHistorySchema, { signal }),
    enabled: id !== null,
    meta: { topics: orderTopics },
  })
}

/** 人工开单的用户选择器：GET v1/users?q=，只取前 8 个候选 */
export function useUserPick(q: string, enabled: boolean) {
  const api = useApi()
  const term = q.trim()
  return useQuery<UserRow[]>({
    queryKey: [...BK, 'user-pick', term],
    queryFn: ({ signal }) => api.get('v1/users', usersSchema, { signal, query: { filter: JSON.stringify({ q: term }), limit: 8, offset: 0 } }).then((r) => r.users),
    enabled: enabled && term.length > 0,
    placeholderData: keepPreviousData,
    staleTime: 30_000,
  })
}

interface ManualPreviewParams {
  user_id: string
  plan_id: string
  price_id: string
  /** 从订阅行点「给这份开单」进来时带上，只影响默认选哪一份 */
  entry_subscription_id?: string
}

/**
 * 人工开单的落点：POST v1/orders/manual/preview（只读的 POST，不带幂等键、不要重新认证）。
 * 选项和默认值都由服务端按 purchase.Options 给；用户、套餐、价格任何一项变了就是另一次查询。
 * 订阅状态随时会变，所以每次打开都重新取，不复用旧结果
 */
export function useManualPreview(params: ManualPreviewParams | null) {
  const api = useApi()
  return useQuery({
    queryKey: [...BK, 'manual-preview', params],
    queryFn: ({ signal }) => api.post('v1/orders/manual/preview', manualPreviewSchema, { signal, body: params! }),
    enabled: params !== null,
    staleTime: 0,
    gcTime: 0,
  })
}

export function useLatePayments(status: LateStatus | '', offset: number) {
  const api = useApi()
  return useQuery({
    queryKey: [...BK, 'late', status, offset],
    queryFn: ({ signal }) => api.get('v1/late-payments', latePaymentsSchema, { signal, query: { status: status || undefined, limit: LATE_PAGE, offset } }),
    placeholderData: keepPreviousData,
  })
}

/** 渠道列表。人工开单的站点最低付款额改由 preview 的 min_payment 给，不再读它 */
export function useProviders() {
  const api = useApi()
  return useQuery({
    queryKey: [...BK, 'providers'],
    queryFn: ({ signal }) => api.get('v1/payment-providers', providersSchema, { signal }).then((r) => r.providers),
    refetchInterval: 60_000,
  })
}

/** 测试渠道连通：settings 缺席用已保存的值，给了就按 PUT 的形状用表单里没保存的值 */
export function useTestProvider() {
  const api = useApi()
  return (code: string, settings?: Record<string, unknown>) =>
    api.post(`v1/payment-providers/${encodeURIComponent(code)}/test`, providerTestSchema, { body: settings ? { settings } : {} })
}

/** 支付回调地址前缀（GET v1/payment-settings） */
export function usePaymentSettings() {
  const api = useApi()
  return useQuery({
    queryKey: [...BK, 'payment-settings'],
    queryFn: ({ signal }) => api.get('v1/payment-settings', paymentSettingsSchema, { signal }),
  })
}

/** 最多 200 条、无分页（契约）；只有人民币，不再按币种筛 */
export function useAdjustments() {
  const api = useApi()
  return useQuery({
    queryKey: [...BK, 'adjustments'],
    queryFn: ({ signal }) => api.get('v1/revenue/adjustments', adjustmentsSchema, { signal }).then((r) => r.adjustments),
  })
}

/** 写成功（或失败后状态可能已变）时整个前缀重拉：订单状态、待处理到账合计、渠道统计互相牵连 */
export function useInvalidateBilling() {
  const client = useQueryClient()
  return useCallback(() => client.invalidateQueries({ queryKey: BK }), [client])
}
