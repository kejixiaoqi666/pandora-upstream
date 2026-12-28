import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { noContent, type ApiClient } from '../../../core/api'
import { useApi } from '../../../shell/runtime'
import { RESELLER_KEY, resellerApplicationSchema } from '../../queries'
import {
  accountsSchema,
  destroyedSchema,
  detailSchema,
  passwordSchema,
  destroyPreviewSchema,
  openedSchema,
  planChoicesSchema,
  renewedSchema,
  renewQuoteSchema,
  resellerListSchema,
  rotatedSchema,
  statsSchema,
  domainSchema,
  giftLookupSchema,
  giftBatchesSchema,
  giftCardsSchema,
  giftOpenedSchema,
  giftVoidedSchema,
  giftRevealedSchema,
  storefrontOrdersSchema,
  storefrontSchema,
  RESELLER_STATES,
  type GiftStatus,
  type ResellerItem,
  type ListState,
} from './schemas'

// 分销中心的读写（Go reseller handler 的 RegisterPublic）。总览 GET v1/me/reseller 与外框同键，在 queries.ts。
// 开、续、销毁、换链接挂了幂等（作用域 reseller_open / renew / destroy / rotate）：键由调用方按意图给（common/intent）。
// 开、续、销毁动钱：成功后失效总览（余额、份数）、列表、余额与流水。

const LIST_KEY = ['customer', 'reseller', 'list'] as const

/** 排序：新开的在前（缺省）、快到期的在前、本期用量多的在前 */
export type ListSort = 'new' | 'expire' | 'traffic'
/** 快捷筛选：3 天内到期、还没客户账号、疑似分享（近 7 天来源超过 5 个） */
export type QuickFilter = '' | 'soon' | 'noacct' | 'shared'

export interface ListFilter {
  state: ListState | ''
  q: string
  sort: ListSort
  quick: QuickFilter
  offset: number
}

export const PAGE_SIZE = 50

/** 列表与导出共用的查询参数（Go reseller handler subscriptions：state、q、sort、expiry、account、shared） */
export function listQuery(filter: Omit<ListFilter, 'offset'>): Record<string, string> {
  const q: Record<string, string> = {}
  if (filter.state) q.state = filter.state
  if (filter.q) q.q = filter.q
  if (filter.sort !== 'new') q.sort = filter.sort
  if (filter.quick === 'soon') q.expiry = '3'
  else if (filter.quick === 'noacct') q.account = 'none'
  else if (filter.quick === 'shared') q.shared = '1'
  return q
}

const LIST_STATES: readonly (ListState | '')[] = ['', ...RESELLER_STATES, 'paused']
const QUICKS: readonly QuickFilter[] = ['', 'soon', 'noacct', 'shared']
const SORTS: readonly ListSort[] = ['new', 'expire', 'traffic']
const oneOf = <T extends string>(all: readonly T[], v: string | null, fallback: T): T => all.find((x) => x === v) ?? fallback

/** 列表的筛选、排序、页码写在地址里；不认识的值按缺省。搜索词不写：分销商常贴整条订阅链接来搜，链接就是口令，不能留在浏览记录里 */
export function filterFromUrl(query: URLSearchParams): Omit<ListFilter, 'q'> {
  const page = Number(query.get('page') ?? '1')
  return {
    state: oneOf(LIST_STATES, query.get('state'), ''),
    quick: oneOf(QUICKS, query.get('only'), ''),
    sort: oneOf(SORTS, query.get('sort'), 'new'),
    offset: Number.isInteger(page) && page > 1 ? (page - 1) * PAGE_SIZE : 0,
  }
}

/** filterFromUrl 的反向；缺省值不写（空串由 core/router 的 href 丢掉） */
export function filterToUrl(filter: Omit<ListFilter, 'q'>): Record<'state' | 'only' | 'sort' | 'page', string> {
  return {
    state: filter.state,
    only: filter.quick,
    sort: filter.sort === 'new' ? '' : filter.sort,
    page: filter.offset > 0 ? String(filter.offset / PAGE_SIZE + 1) : '',
  }
}

export function useResellerList(filter: ListFilter, enabled: boolean) {
  const api = useApi()
  return useQuery({
    queryKey: [...LIST_KEY, filter],
    queryFn: ({ signal }) =>
      api.get('v1/me/reseller/subscriptions', resellerListSchema, {
        query: { limit: PAGE_SIZE, offset: filter.offset, ...listQuery(filter) },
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
 * 导出用：按筛选与排序一页页取全；给了 want 就只留这些 id，凑齐即停（刚开的一批都在最前面，通常一页就够）。
 */
export async function fetchResellerItems(api: ApiClient, filter: Omit<ListFilter, 'offset'>, want?: ReadonlySet<string>): Promise<ResellerItem[]> {
  const out: ResellerItem[] = []
  for (let page = 0, seen = 0; page < EXPORT_PAGES; page++) {
    const got = await api.get('v1/me/reseller/subscriptions', resellerListSchema, {
      query: { limit: EXPORT_PAGE, offset: page * EXPORT_PAGE, ...listQuery(filter) },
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

const DETAIL_KEY = ['customer', 'reseller', 'detail'] as const

/** 详情弹窗：用量、挂靠账号（口令、登录设备）、最近拉取 */
export function useDetail(id: string | null) {
  const api = useApi()
  return useQuery({
    queryKey: [...DETAIL_KEY, id],
    queryFn: ({ signal }) => api.get(`v1/me/reseller/subscriptions/${encodeURIComponent(id!)}/detail`, detailSchema, { signal }),
    enabled: id !== null,
    staleTime: 0,
  })
}

/** 给挂靠账号改口令：password 为空串 = 重新随机；同时踢掉它的登录。成功后刷新详情与列表（列表卡片要复制口令） */
export function useSetAccountPassword() {
  const api = useApi()
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({ id, password }: { id: string; password: string }) => api.post(`v1/me/reseller/subscriptions/${encodeURIComponent(id)}/password`, passwordSchema, { body: { password } }),
    onSettled: () => {
      void client.invalidateQueries({ queryKey: DETAIL_KEY })
      void client.invalidateQueries({ queryKey: LIST_KEY })
    },
  })
}

/** 把挂靠账号踢下线（不改口令） */
export function useRevokeAccountSessions() {
  const api = useApi()
  const client = useQueryClient()
  return useMutation({
    mutationFn: (id: string) => api.post(`v1/me/reseller/subscriptions/${encodeURIComponent(id)}/sessions/revoke`, noContent),
    onSettled: () => void client.invalidateQueries({ queryKey: DETAIL_KEY }),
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

export function useSetTelegram() {
  const api = useApi()
  const client = useQueryClient()
  return useMutation({
    mutationFn: (v: { url: string; label: string }) => api.post('v1/me/reseller/telegram', noContent, { body: { telegram_url: v.url, telegram_label: v.label } }),
    onSuccess: () => void client.invalidateQueries({ queryKey: RESELLER_KEY, exact: true }),
  })
}

export function useSetRenewUrl() {
  const api = useApi()
  const client = useQueryClient()
  return useMutation({
    mutationFn: (url: string) => api.post('v1/me/reseller/renew-url', noContent, { body: { renew_url: url } }),
    onSuccess: () => void client.invalidateQueries({ queryKey: RESELLER_KEY, exact: true }),
  })
}

export function useSetCustomLines() {
  const api = useApi()
  const client = useQueryClient()
  return useMutation({
    mutationFn: (lines: string[]) => api.post('v1/me/reseller/custom-lines', noContent, { body: { lines } }),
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

export type RenewBody = { subscription_ids: string[]; links: string[]; price_id: string | null }

/** 续费前的只读报价；键在 RESELLER_KEY 下，余额或价格变了跟着重算 */
export function useRenewQuote(body: RenewBody | null) {
  const api = useApi()
  return useQuery({
    queryKey: [...RESELLER_KEY, 'renew-quote', body],
    queryFn: ({ signal }) => api.post('v1/me/reseller/renew/quote', renewQuoteSchema, { body: body!, signal }),
    enabled: body !== null,
    staleTime: 0,
    gcTime: 0,
  })
}

export function useRenew() {
  const api = useApi()
  const after = useAfterMoney()
  return useMutation({
    mutationFn: ({ body, key }: { body: RenewBody; key: string }) =>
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

/** 暂停 / 恢复一份的订阅链接（12-08）：POST …/{id}/pause | resume，204；平台停的恢复不了（409） */
export function usePauseLink() {
  const api = useApi()
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({ id, pause }: { id: string; pause: boolean }) =>
      api.post(`v1/me/reseller/subscriptions/${encodeURIComponent(id)}/${pause ? 'pause' : 'resume'}`, noContent),
    onSettled: () => void client.invalidateQueries({ queryKey: LIST_KEY }),
  })
}

// ---- 兑换码 ----
// 开卡、作废与退款挂幂等；取卡密不挂（响应里有完整卡密，不能录进幂等表）。

const GIFT_KEY = ['customer', 'reseller', 'gift'] as const
const DOMAIN_KEY = [...RESELLER_KEY, 'domain'] as const

export function useDomain() {
  const api = useApi()
  return useQuery({
    queryKey: DOMAIN_KEY,
    queryFn: ({ signal }) => api.get('v1/me/reseller/domain', domainSchema, { signal }),
    refetchInterval: (q) => q.state.data?.status === 'issuing' ? 5000 : false,
  })
}

export function useChangeDomain() {
  const api = useApi()
  const client = useQueryClient()
  return useMutation({
    mutationFn: (action: 'verify' | 'remove') =>
      action === 'remove' ? api.delete('v1/me/reseller/domain', domainSchema) : api.post('v1/me/reseller/domain/verify', domainSchema, { body: {} }),
    onSuccess: async (domain) => {
      await client.cancelQueries({ queryKey: DOMAIN_KEY })
      client.setQueryData(DOMAIN_KEY, domain)
      void client.invalidateQueries({ queryKey: GIFT_KEY })
    },
  })
}

export function useGiftLookup() {
  const api = useApi()
  return useMutation({
    gcTime: 0,
    mutationFn: (code: string) => api.post('v1/me/reseller/gift-cards/lookup', giftLookupSchema, { body: { code } }),
  })
}

export const GIFT_PAGE = 200

export function useGiftCards(filter: { status: GiftStatus | ''; tail: string }, enabled: boolean) {
  const api = useApi()
  return useQuery({
    queryKey: [...GIFT_KEY, 'cards', filter],
    queryFn: ({ signal }) =>
      api.get('v1/me/reseller/gift-cards', giftCardsSchema, {
        query: { limit: GIFT_PAGE, ...(filter.status ? { status: filter.status } : {}), ...(filter.tail ? { tail: filter.tail } : {}) },
        signal,
      }),
    enabled,
    placeholderData: keepPreviousData,
  })
}

export function useGiftBatches(enabled: boolean) {
  const api = useApi()
  return useQuery({
    queryKey: [...GIFT_KEY, 'batches'],
    queryFn: ({ signal }) => api.get('v1/me/reseller/gift-card-batches', giftBatchesSchema, { query: { limit: 50 }, signal }),
    enabled,
  })
}

/** 动卡的写之后：卡列表、开卡记录；动钱的另刷总览与余额 */
function useAfterGift(money: boolean) {
  const client = useQueryClient()
  const after = useAfterMoney()
  return () => {
    void client.invalidateQueries({ queryKey: GIFT_KEY })
    if (money) after()
  }
}

export function useGiftOpen() {
  const api = useApi()
  const after = useAfterGift(true)
  return useMutation({
    mutationFn: ({ body, key }: { body: { plan_id: string; price_id: string; count: number; pay_on_redeem: true }; key: string }) =>
      api.post('v1/me/reseller/gift-cards/open', giftOpenedSchema, { body, idempotencyKey: key }),
    onSettled: after,
  })
}

export function useGiftReveal() {
  const api = useApi()
  const after = useAfterGift(false)
  return useMutation({
    mutationFn: (ids: string[]) => api.post('v1/me/reseller/gift-cards/reveal', giftRevealedSchema, { body: { ids } }),
    onSettled: after,
  })
}

export function useGiftVoid() {
  const api = useApi()
  const after = useAfterGift(false)
  return useMutation({
    mutationFn: ({ ids, key }: { ids: string[]; key: string }) => api.post('v1/me/reseller/gift-cards/void', giftVoidedSchema, { body: { ids }, idempotencyKey: key }),
    onSettled: after,
  })
}

export function useSetIntro() {
  const api = useApi()
  const client = useQueryClient()
  return useMutation({
    mutationFn: (body: { tagline: string; intro: string }) => api.post('v1/me/reseller/intro', noContent, { body }),
    onSuccess: () => void client.invalidateQueries({ queryKey: RESELLER_KEY, exact: true }),
  })
}

// ---- 分站（契约「分销分站」8–10）：保存是全量（没列的档 = 下架），保存后连最近订单一起刷 ----
const STOREFRONT_KEY = [...RESELLER_KEY, 'storefront'] as const

export function useStorefront() {
  const api = useApi()
  return useQuery({ queryKey: STOREFRONT_KEY, queryFn: ({ signal }) => api.get('v1/me/reseller/storefront', storefrontSchema, { signal }) })
}

export function useStorefrontOrders() {
  const api = useApi()
  return useQuery({
    queryKey: [...STOREFRONT_KEY, 'orders'],
    queryFn: ({ signal }) => api.get('v1/me/reseller/storefront/orders', storefrontOrdersSchema, { query: { limit: 20 }, signal }),
  })
}

export function useSaveStorefront() {
  const api = useApi()
  const client = useQueryClient()
  return useMutation({
    mutationFn: (body: { enabled: boolean; title: string; prices: { price_id: string; amount: number }[] }) => api.put('v1/me/reseller/storefront', storefrontSchema, { body }),
    onSuccess: (next) => {
      client.setQueryData(STOREFRONT_KEY, next)
      void client.invalidateQueries({ queryKey: [...STOREFRONT_KEY, 'orders'] })
    },
  })
}
