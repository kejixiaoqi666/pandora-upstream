import { keepPreviousData, useQuery } from '@tanstack/react-query'
import { useApi } from '../../shell/runtime'
import type { TrafficPeriod } from './model'
import { nodeTrafficSchema, siteTrafficSchema, userTrafficSchema } from './schemas'

const REFRESH = 5 * 60_000

/** nodeId 给了就只看这一个节点 */
export function useNodeTraffic(period: TrafficPeriod, nodeId?: string, enabled = true) {
  const api = useApi()
  return useQuery({
    queryKey: ['admin', 'traffic', 'nodes', nodeId ?? null, period],
    queryFn: ({ signal }) => api.get('v1/dashboard/traffic/nodes', nodeTrafficSchema, { signal, query: { ...period, node_id: nodeId } }),
    enabled,
    refetchInterval: REFRESH,
    // 换时间段时先留着上一段的图，不闪占位
    placeholderData: keepPreviousData,
  })
}

export function useUserTraffic(period: TrafficPeriod, enabled: boolean) {
  const api = useApi()
  return useQuery({
    queryKey: ['admin', 'traffic', 'users', period],
    queryFn: ({ signal }) => api.get('v1/dashboard/traffic/users', userTrafficSchema, { signal, query: { ...period } }),
    enabled,
    refetchInterval: REFRESH,
    placeholderData: keepPreviousData,
  })
}

export function useSiteTraffic(period: TrafficPeriod, enabled: boolean) {
  const api = useApi()
  return useQuery({
    queryKey: ['admin', 'traffic', 'sites', period],
    queryFn: ({ signal }) => api.get('v1/dashboard/traffic/sites', siteTrafficSchema, { signal, query: { ...period } }),
    enabled,
    refetchInterval: REFRESH,
    placeholderData: keepPreviousData,
  })
}
