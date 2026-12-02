import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useApi } from '../../../shell/runtime'
import { alertSchema, alertsResponse, ackAllResponse, type AlertState } from './alerts'

// 告警中心的查询：挂 alerts.changed，告警一落库或被别的管理员确认就刷新；另 60 秒兜底（SSE 断开时徽标也会动）。
// 外框（侧栏、页签数字）只用 useAlertCount，不把列表组件拉进外框分包。

export const ALERTS_KEY = ['admin', 'alerts'] as const
const ALERTS_META = { topics: ['alerts.changed'] } as const
const ALERT_POLL_MS = 60_000

export function useAlerts(state: AlertState, limit: number, offset: number) {
  const api = useApi()
  return useQuery({
    queryKey: [...ALERTS_KEY, 'list', state, limit, offset],
    meta: ALERTS_META,
    queryFn: ({ signal }) => api.get('v1/alerts', alertsResponse, { query: { state, limit, offset }, signal }),
    placeholderData: (prev) => prev,
  })
}

/** 待确认告警数：侧栏徽标、页签数字、待处理条共用 */
export function useAlertCount(): number | undefined {
  const api = useApi()
  return useQuery({
    queryKey: [...ALERTS_KEY, 'count'],
    meta: ALERTS_META,
    queryFn: ({ signal }) => api.get('v1/alerts', alertsResponse, { query: { state: 'open', limit: 1 }, signal }).then((r) => r.open),
    refetchInterval: ALERT_POLL_MS,
  }).data
}

export function useAckAlert() {
  const api = useApi()
  const client = useQueryClient()
  return useMutation({
    mutationFn: (id: string) => api.post(`v1/alerts/${encodeURIComponent(id)}/ack`, alertSchema),
    onSuccess: () => client.invalidateQueries({ queryKey: ALERTS_KEY }),
  })
}

/** 一组同类告警一起确认：逐条发（后端没有批量接口），每次最多 10 条并发 */
export function useAckAlertGroup() {
  const api = useApi()
  const client = useQueryClient()
  return useMutation({
    mutationFn: async (ids: readonly string[]) => {
      for (let i = 0; i < ids.length; i += 10) {
        await Promise.all(ids.slice(i, i + 10).map((id) => api.post(`v1/alerts/${encodeURIComponent(id)}/ack`, alertSchema)))
      }
    },
    onSettled: () => client.invalidateQueries({ queryKey: ALERTS_KEY }),
  })
}

export function useAckAllAlerts() {
  const api = useApi()
  const client = useQueryClient()
  return useMutation({
    mutationFn: () => api.post('v1/alerts/ack-all', ackAllResponse),
    onSuccess: () => client.invalidateQueries({ queryKey: ALERTS_KEY }),
  })
}
