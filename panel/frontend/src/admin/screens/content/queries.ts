import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useCallback } from 'react'
import { useApi } from '../../../shell/runtime'
import { planOptionsKey } from '../plans/queries'
import type { Kind } from './schemas'
import { announcementsResponse, pageResponse, pagesResponse, planCatalogResponse, slotsResponse, themesResponse } from './schemas'

export { useFailure, useIntentKey } from '../../actions'
export { useSiteSettings } from '../../site'

const CK = ['admin', 'content'] as const

export function useAnnouncements() {
  const api = useApi()
  return useQuery({
    queryKey: [...CK, 'announcements'],
    queryFn: ({ signal }) => api.get('v1/announcements', announcementsResponse, { signal }),
    meta: { topics: ['announcements.changed'] },
  })
}

/**
 * 某类内容的全部版本（每个版本一行）：一次取到后端上限 500 条，搜索在前端做——
 * 后端 q 只按行匹配，标题改过的文章会只命中旧版本，按 slug 聚合时就拿错了「最新版」
 */
export function useContentPages(kind: Kind) {
  const api = useApi()
  return useQuery({
    queryKey: [...CK, 'pages', kind],
    queryFn: ({ signal }) => api.get('v1/content-pages', pagesResponse, { signal, query: { kind, limit: 500 } }).then((r) => r.pages),
    placeholderData: (prev, prevQuery) => (prevQuery?.queryKey[3] === kind ? prev : undefined),
  })
}

/**
 * 单个版本（含正文）；版本一旦写下就不再变，归档只改状态，所以可以长缓存。
 * 同一篇文章出了新版本时先留着上一版的数据，编辑区不因重新加载而卸载、丢掉输入；换了文章则不留
 */
export function useContentPage(id: string, slug: string) {
  const api = useApi()
  return useQuery({
    queryKey: [...CK, 'page', id],
    queryFn: ({ signal }) => api.get(`v1/content-pages/${id}`, pageResponse, { signal }).then((r) => r.page),
    staleTime: 60_000,
    placeholderData: (prev) => (prev?.slug === slug ? prev : undefined),
  })
}

/** 知识库「限定套餐」的候选与名字 */
export function usePlanCatalog() {
  const api = useApi()
  return useQuery({
    // 挂在套餐的键前缀下：套餐页写后按前缀失效会一并刷新
    queryKey: planOptionsKey('content'),
    queryFn: ({ signal }) => api.get('v1/plans', planCatalogResponse, { signal }).then((r) => r.plans),
    staleTime: 5 * 60_000,
    meta: { topics: ['plans.changed'] },
  })
}

export function useThemes() {
  const api = useApi()
  return useQuery({
    queryKey: [...CK, 'themes'],
    queryFn: ({ signal }) => api.get('v1/themes', themesResponse, { signal }).then((r) => r.themes ?? []),
  })
}

export function useSlots() {
  const api = useApi()
  return useQuery({ queryKey: [...CK, 'slots'], queryFn: ({ signal }) => api.get('v1/slots', slotsResponse, { signal }).then((r) => r.slots) })
}

export function useInvalidateContent() {
  const client = useQueryClient()
  return useCallback((...scope: string[]) => client.invalidateQueries({ queryKey: [...CK, ...scope] }), [client])
}
