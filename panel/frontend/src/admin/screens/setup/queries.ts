import { useQuery } from '@tanstack/react-query'
import { useApi } from '../../../shell/runtime'
import { setupSchema } from './schemas'

export const SETUP_KEY = ['admin', 'setup'] as const

/** 上线清单；配置改动没有实时事件，所以靠 staleTime 与窗口聚焦重取，用户改完回到本页就是最新的 */
export function useSetupChecklist() {
  const api = useApi()
  return useQuery({
    queryKey: SETUP_KEY,
    queryFn: ({ signal }) => api.get('v1/dashboard/setup', setupSchema, { signal }),
    staleTime: 15_000,
    refetchOnWindowFocus: true,
  })
}
