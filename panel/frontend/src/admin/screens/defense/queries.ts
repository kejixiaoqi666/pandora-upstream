import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useCallback } from 'react'
import { useApi } from '../../../shell/runtime'
import { exemptionsResponse, groupsResponse, overviewResponse, replayResponse, rulesResponse, settingsResponse } from './schemas'

export { useFailure, useIntentKey } from '../../actions'

export const DK = ['admin', 'defense'] as const

/** 节点最慢每 5 分钟上报一次，页面 1 分钟拉一次足够；页面在后台时 react-query 自己停 */
const OVERVIEW_POLL_MS = 60_000

export function useOverview(hours: number) {
  const api = useApi()
  return useQuery({
    queryKey: [...DK, 'overview', hours],
    queryFn: ({ signal }) => api.get('v1/node-defense/overview', overviewResponse, { query: { hours }, signal }),
    placeholderData: (prev) => prev,
    refetchInterval: OVERVIEW_POLL_MS,
  })
}

export function useDefenseSettings() {
  const api = useApi()
  return useQuery({
    queryKey: [...DK, 'settings'],
    queryFn: ({ signal }) => api.get('v1/node-defense/settings', settingsResponse, { signal }),
  })
}

export function useDefenseGroups() {
  const api = useApi()
  return useQuery({
    queryKey: [...DK, 'groups'],
    queryFn: ({ signal }) => api.get('v1/node-defense/groups', groupsResponse, { signal }).then((r) => r.groups),
  })
}

export function useInvalidateDefense() {
  const client = useQueryClient()
  return useCallback((...scope: string[]) => client.invalidateQueries({ queryKey: [...DK, ...scope] }), [client])
}

export function useReplay() {
  const api = useApi()
  return useQuery({
    queryKey: [...DK, 'replay'],
    queryFn: ({ signal }) => api.get('v1/node-defense/replay', replayResponse, { signal }),
  })
}

export function useExemptions() {
  const api = useApi()
  return useQuery({
    queryKey: [...DK, 'exemptions'],
    queryFn: ({ signal }) => api.get('v1/node-defense/exemptions', exemptionsResponse, { signal }),
  })
}

/** 规则、策略、各节点的规则同步情况；节点最慢 5 分钟报一次，1 分钟拉一次足够 */
export function useRules() {
  const api = useApi()
  return useQuery({
    queryKey: [...DK, 'rules'],
    queryFn: ({ signal }) => api.get('v1/node-defense/rules', rulesResponse, { signal }),
    refetchInterval: OVERVIEW_POLL_MS,
  })
}
