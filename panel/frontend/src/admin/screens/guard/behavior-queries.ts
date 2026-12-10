import { keepPreviousData, useMutation, useQuery } from '@tanstack/react-query'
import { z } from 'zod'
import { useApi } from '../../../shell/runtime'
import { GK } from './queries'
import {
  accountProfileResponse,
  attentionSchema,
  canariesResponse,
  caseDetailResponse,
  casesResponse,
  coUseDisconnectsResponse,
  diffResponse,
  ipProfileResponse,
  reviewQueueResponse,
  ruleCatalogResponse,
  searchResponse,
  subVerdictsResponse,
  verdictsResponse,
} from './behavior-schemas'

/** 待处理数字：侧栏角标和页头条共用，一分钟一拉 */
const ATTENTION_POLL_MS = 60_000

export function useGuardAttention() {
  const api = useApi()
  return useQuery({
    queryKey: [...GK, 'attention'],
    queryFn: ({ signal }) => api.get('v1/guard/attention', attentionSchema, { signal }),
    refetchInterval: ATTENTION_POLL_MS,
  })
}

export function useBehaviorRules() {
  const api = useApi()
  return useQuery({
    queryKey: [...GK, 'behavior-rules'],
    queryFn: ({ signal }) => api.get('v1/guard/behavior/rules', ruleCatalogResponse, { signal }),
  })
}

export interface VerdictQuery {
  verdict?: string
  pending?: boolean
  limit: number
  offset: number
}

export function useVerdicts(p: VerdictQuery) {
  const api = useApi()
  return useQuery({
    queryKey: [...GK, 'verdicts', p],
    queryFn: ({ signal }) =>
      api.get('v1/guard/verdicts', verdictsResponse, {
        query: { ...(p.verdict ? { verdict: p.verdict } : {}), ...(p.pending ? { pending: '1' } : {}), limit: p.limit, offset: p.offset },
        signal,
      }),
    placeholderData: keepPreviousData,
  })
}

export function useSubVerdicts(p: VerdictQuery) {
  const api = useApi()
  return useQuery({
    queryKey: [...GK, 'sub-verdicts', p],
    queryFn: ({ signal }) =>
      api.get('v1/guard/reseller-verdicts', subVerdictsResponse, {
        query: { ...(p.verdict ? { verdict: p.verdict } : {}), ...(p.pending ? { pending: '1' } : {}), limit: p.limit, offset: p.offset },
        signal,
      }),
    placeholderData: keepPreviousData,
  })
}

export function useCases(p: { status?: string; limit: number; offset: number }) {
  const api = useApi()
  return useQuery({
    queryKey: [...GK, 'cases', p],
    queryFn: ({ signal }) => api.get('v1/guard/cases', casesResponse, { query: { ...(p.status ? { status: p.status } : {}), limit: p.limit, offset: p.offset }, signal }),
    placeholderData: keepPreviousData,
  })
}

export function useCaseDetail(id: string | null) {
  const api = useApi()
  return useQuery({
    queryKey: [...GK, 'case', id],
    enabled: id !== null,
    queryFn: ({ signal }) => api.get(`v1/guard/cases/${id}`, caseDetailResponse, { signal }),
  })
}

export function useCaseDiff(caseId: string, a: string | null, b: string | null) {
  const api = useApi()
  return useQuery({
    queryKey: [...GK, 'case-diff', caseId, a, b],
    enabled: a !== null && b !== null && a !== b,
    queryFn: ({ signal }) => api.get(`v1/guard/cases/${caseId}/diff`, diffResponse, { query: { a: a ?? '', b: b ?? '' }, signal }),
  })
}


export function useGuardSearch(q: string) {
  const api = useApi()
  return useQuery({
    queryKey: [...GK, 'search', q],
    enabled: q.length >= 2,
    queryFn: ({ signal }) => api.get('v1/guard/search', searchResponse, { query: { q }, signal }),
  })
}

export function useIPProfile(ip: string | null) {
  const api = useApi()
  return useQuery({
    queryKey: [...GK, 'profile-ip', ip],
    enabled: ip !== null,
    queryFn: ({ signal }) => api.get('v1/guard/profile/ip', ipProfileResponse, { query: { ip: ip ?? '' }, signal }),
  })
}

export function useAccountProfile(userId: string | null) {
  const api = useApi()
  return useQuery({
    queryKey: [...GK, 'profile-account', userId],
    enabled: userId !== null,
    queryFn: ({ signal }) => api.get(`v1/guard/profile/account/${userId}`, accountProfileResponse, { signal }),
  })
}

export function useReviewQueue(p: { limit: number; offset: number }) {
  const api = useApi()
  return useQuery({
    queryKey: [...GK, 'review-queue', p],
    queryFn: ({ signal }) => api.get('v1/guard/review-queue', reviewQueueResponse, { query: { limit: p.limit, offset: p.offset }, signal }),
    placeholderData: keepPreviousData,
  })
}

export interface ApproveWatchVars {
  userId: string
  watchGroupId?: number
  reason?: string
  idempotencyKey: string
}

export function useApproveWatch() {
  const api = useApi()
  return useMutation({
    mutationFn: ({ userId, watchGroupId, reason, idempotencyKey }: ApproveWatchVars) => {
      const body: Record<string, unknown> = {}
      if (watchGroupId && watchGroupId > 0) body.watch_group_id = watchGroupId
      if (reason && reason.trim() !== '') body.reason = reason.trim()
      return api.post(`v1/guard/review-queue/${userId}/approve-watch`, z.unknown(), { body, idempotencyKey })
    },
  })
}

export function useCanaries(p: { status?: string; limit: number; offset: number }) {
  const api = useApi()
  return useQuery({
    queryKey: [...GK, 'canaries', p],
    queryFn: ({ signal }) =>
      api.get('v1/guard/canaries', canariesResponse, {
        query: { ...(p.status ? { status: p.status } : {}), limit: p.limit, offset: p.offset },
        signal,
      }),
    placeholderData: keepPreviousData,
  })
}

export interface RollbackCanaryVars {
  bindingId: string
  reason: string
  idempotencyKey: string
}

export function useRollbackCanary() {
  const api = useApi()
  return useMutation({
    mutationFn: ({ bindingId, reason, idempotencyKey }: RollbackCanaryVars) =>
      api.post(`v1/guard/canaries/${bindingId}/rollback`, z.unknown(), {
        body: { reason: reason.trim() },
        idempotencyKey,
      }),
  })
}

export function useCoUseDisconnects(p: { active_only?: boolean; limit: number; offset: number }, enabled = true) {
  const api = useApi()
  return useQuery({
    queryKey: [...GK, 'co-use-disconnects', p],
    enabled,
    queryFn: ({ signal }) =>
      api.get('v1/guard/co-use/disconnects', coUseDisconnectsResponse, {
        query: { ...(p.active_only ? { active_only: '1' } : {}), limit: p.limit, offset: p.offset },
        signal,
      }),
    placeholderData: keepPreviousData,
  })
}
