import type { QueryClient } from '@tanstack/react-query'
import type { ApiClient } from '../../../core/api'
import { fetchNodesList, NODES_LIST_KEY } from './queries'

/** 首屏稳定后在后台把节点列表取进缓存：之后点进「节点」直接有数据，不再先画骨架（失败不管，真进页面时照常取） */
export async function prefetchNodes(queryClient: QueryClient, api: ApiClient): Promise<void> {
  await queryClient.prefetchQuery({ queryKey: NODES_LIST_KEY, queryFn: ({ signal }) => fetchNodesList(api, signal) })
}
