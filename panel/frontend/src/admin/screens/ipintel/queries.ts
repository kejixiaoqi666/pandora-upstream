import { useQuery } from '@tanstack/react-query'
import { useApi } from '../../../shell/runtime'
import { summaryResponse, sourcesResponse, topResponse } from './schemas'

export const IPK = ['admin', 'defense', 'ip-intel'] as const

/** 封禁每 5 分钟才决策一轮，页面 1 分钟拉一次足够；页面在后台时 react-query 自己停 */
const POLL_MS = 60_000

export function useIPSummary(days: 7 | 30) {
  const api = useApi()
  return useQuery({
    queryKey: [...IPK, 'summary', days],
    queryFn: ({ signal }) => api.get('v1/node-defense/ip-intel/summary', summaryResponse, { query: { days }, signal }),
    placeholderData: (prev) => prev,
    refetchInterval: POLL_MS,
  })
}

export function useIPTop(days: 7 | 30) {
  const api = useApi()
  return useQuery({
    queryKey: [...IPK, 'top', days],
    queryFn: ({ signal }) => api.get('v1/node-defense/ip-intel/top', topResponse, { query: { days }, signal }),
    placeholderData: (prev) => prev,
    refetchInterval: POLL_MS,
  })
}

export interface SourcesQuery {
  status?: string
  kind?: string
  category?: string
  q?: string
  sort?: string
  limit: number
  offset: number
}

export function useIPSources(p: SourcesQuery) {
  const api = useApi()
  return useQuery({
    queryKey: [...IPK, 'sources', p],
    queryFn: ({ signal }) =>
      api.get('v1/node-defense/ip-intel/sources', sourcesResponse, {
        query: { status: p.status, kind: p.kind, category: p.category, q: p.q, sort: p.sort, limit: p.limit, offset: p.offset },
        signal,
      }),
    placeholderData: (prev) => prev,
    refetchInterval: POLL_MS,
  })
}
