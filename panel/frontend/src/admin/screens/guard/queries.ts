import { keepPreviousData, useQuery, useQueryClient } from '@tanstack/react-query'
import { useCallback } from 'react'
import { useApi } from '../../../shell/runtime'
import { analysisResponse, probesResponse, eventsResponse, overviewResponse, insidersResponse, rulesResponse, settingsSchema, topHitsResponse, type RuleAction, type RuleKind, type RuleScope } from './schemas'

export { useFailure, useIntentKey } from '../../actions'

export const GK = ['admin', 'guard'] as const

/** 统计是进程内 10 秒落一次库，页面 30 秒拉一次足够 */
const OVERVIEW_POLL_MS = 30_000

export function useGuardOverview(hours: number) {
  const api = useApi()
  return useQuery({
    queryKey: [...GK, 'overview', hours],
    queryFn: ({ signal }) => api.get('v1/guard/overview', overviewResponse, { query: { hours }, signal }),
    placeholderData: keepPreviousData,
    refetchInterval: OVERVIEW_POLL_MS,
  })
}

export function useGuardTop(hours: number) {
  const api = useApi()
  return useQuery({
    queryKey: [...GK, 'top', hours],
    queryFn: ({ signal }) => api.get('v1/guard/top', topHitsResponse, { query: { hours }, signal }),
    placeholderData: keepPreviousData,
    refetchInterval: OVERVIEW_POLL_MS,
  })
}

export function useGuardSettings() {
  const api = useApi()
  return useQuery({
    queryKey: [...GK, 'settings'],
    queryFn: ({ signal }) => api.get('v1/guard/settings', settingsSchema, { signal }),
  })
}

export interface RuleQuery {
  kind?: RuleKind
  action?: RuleAction
  scope?: RuleScope
  q?: string
  limit: number
  offset: number
}

export function useGuardRules(params: RuleQuery) {
  const api = useApi()
  return useQuery({
    queryKey: [...GK, 'rules', params],
    queryFn: ({ signal }) => api.get('v1/guard/rules', rulesResponse, { query: { ...params }, signal }),
    placeholderData: keepPreviousData,
  })
}

export interface InsiderQuery {
  kind?: string
  q?: string
  limit: number
  offset: number
}

/** 内鬼名单：只读，只增不删，不参与任何判定 */
export function useGuardInsiders(params: InsiderQuery) {
  const api = useApi()
  return useQuery({
    queryKey: [...GK, 'insiders', params],
    queryFn: ({ signal }) => api.get('v1/guard/insiders', insidersResponse, { query: { ...params }, signal }),
    placeholderData: keepPreviousData,
  })
}

export interface EventQuery {
  scope?: string
  verdict?: string
  limit: number
  offset: number
}

export function useGuardEvents(params: EventQuery) {
  const api = useApi()
  return useQuery({
    queryKey: [...GK, 'events', params],
    queryFn: ({ signal }) => api.get('v1/guard/events', eventsResponse, { query: { ...params }, signal }),
    placeholderData: keepPreviousData,
    refetchInterval: OVERVIEW_POLL_MS,
  })
}

export function useInvalidateGuard() {
  const client = useQueryClient()
  return useCallback((...scope: string[]) => client.invalidateQueries({ queryKey: [...GK, ...scope] }), [client])
}

export function useGuardAnalysis(days: number) {
  const api = useApi()
  return useQuery({
    queryKey: [...GK, 'analysis', days],
    queryFn: ({ signal }) => api.get('v1/guard/ip-analysis', analysisResponse, { query: { days }, signal }),
    placeholderData: keepPreviousData,
    staleTime: 5 * 60_000,
  })
}

export function useGuardProbes(days: number) {
  const api = useApi()
  return useQuery({
    queryKey: [...GK, 'probes', days],
    queryFn: ({ signal }) => api.get('v1/guard/probes', probesResponse, { query: { days }, signal }),
    placeholderData: keepPreviousData,
    refetchInterval: OVERVIEW_POLL_MS,
  })
}
