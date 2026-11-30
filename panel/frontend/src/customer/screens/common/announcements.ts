import { useQuery } from '@tanstack/react-query'
import { z } from 'zod'
import { useApi } from '../../../shell/runtime'

const announcementSchema = z.object({
  id: z.string(),
  title: z.string(),
  body: z.string(),
  severity: z.enum(['info', 'notice', 'warning', 'critical']),
  pinned: z.boolean(),
  // notify/announce.go 把 published_at 扫进 any，列表按 COALESCE(published_at, created_at) 排序，NULL 会编码成 null
  published_at: z.string().nullable(),
})
export type Announcement = z.output<typeof announcementSchema>
type AnnouncementSeverity = Announcement['severity']

/** 级别色点的无障碍名称（契约用户端-08：info 不显示，notice / warning / critical 分别用 --info / --warn / --danger）；后台公告的级别叫法同此（普通 / 提示 / 注意 / 重要） */
export const SEVERITY_LABEL: Readonly<Record<AnnouncementSeverity, string>> = { info: '', notice: '提示', warning: '注意', critical: '重要' }

export const listSchema = z.object({ announcements: z.array(announcementSchema) })

/** 最多 20 条，置顶优先，服务端已按用户组与套餐定向过滤。 */
export function useAnnouncements() {
  const api = useApi()
  return useQuery({
    queryKey: ['customer', 'announcements'],
    queryFn: ({ signal }) => api.get('v1/me/announcements', listSchema, { signal }),
    select: (d) => d.announcements,
    meta: { topics: ['announcements.changed'] },
  })
}
