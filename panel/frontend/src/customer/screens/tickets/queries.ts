import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { z } from 'zod'
import { fetchImageDataUrl } from '../../../core/auth-image'
import { useApi } from '../../../shell/runtime'
import { ordersPageSchema } from '../common/orders'

// ---------------------------------------------------------------------------
// 读形状（module/support 的 service.Ticket）。三个列表 Go 端都以空切片初始化，不收 null。
// 修订 R60 的 closed_reason / related_order 在 Go 里是无 omitempty 的指针：恒在，未关闭 / 无关联为 null
// ---------------------------------------------------------------------------
// 状态只有未解决 / 已解决两个；关闭、撤回、自动解决都是 resolved，原因看 closed_reason
const TICKET_STATUSES = ['open', 'resolved'] as const

const ticketBase = {
  id: z.string(),
  ticket_no: z.string(),
  subject: z.string(),
  category: z.string(),
  priority: z.string(),
  status: z.enum(TICKET_STATUSES),
  created_at: z.string(),
  updated_at: z.string(),
  resolved_at: z.string().nullable(),
  message_count: z.number().int(),
  last_reply_at: z.string(),
  closed_reason: z.enum(['user_closed', 'withdrawn', 'agent_closed', 'auto_closed']).nullable(),
}

/** 列表行：related_order 只在详情里填，列表恒为 null */
export const ticketRowSchema = z.object({ ...ticketBase, related_order: z.null() })
export type TicketRow = z.output<typeof ticketRowSchema>

// 图片附件（support 的 attachmentDTO）：只有元数据，字节经下载接口按 id 取；面板重新编码后只会是 JPEG / PNG
const attachmentSchema = z.object({
  id: z.string(),
  mime: z.enum(['image/jpeg', 'image/png']),
  width: z.number().int().positive(),
  height: z.number().int().positive(),
  size: z.number().int().nonnegative(),
  thumb_width: z.number().int().positive(),
  thumb_height: z.number().int().positive(),
})
export type Attachment = z.output<typeof attachmentSchema>

const ticketMessageSchema = z.object({
  id: z.string(),
  author_kind: z.enum(['user', 'agent', 'system']),
  // 非 user 恒为 null（客服真实姓名不给用户，D-F-2 已决）；user 是自己的 display_name，也可能为 null
  author_name: z.string().nullable(),
  // 被撤回的消息正文为空
  body: z.string(),
  edited: z.boolean(),
  withdrawn: z.boolean(),
  created_at: z.string(),
  // Go 里恒在，没有图为空数组
  attachments: z.array(attachmentSchema),
})
export type TicketMessage = z.output<typeof ticketMessageSchema>

/** 详情：message_count 为 0、last_reply_at 为零值（详情不填），以 messages 为准 */
export const ticketDetailSchema = z.object({
  ...ticketBase,
  related_order: z.object({ id: z.string(), order_no: z.string() }).nullable(),
  messages: z.array(ticketMessageSchema),
  reply_blocked: z.boolean(),
})
export type TicketDetail = z.output<typeof ticketDetailSchema>

const TOPICS = ['ticket.updated', 'tickets.changed'] as const
const LIST_KEY = ['customer', 'tickets', 'list'] as const
const detailKey = (id: string) => ['customer', 'tickets', 'detail', id] as const

// ---------------------------------------------------------------------------
// 读
// ---------------------------------------------------------------------------
// 分类与建单页提示同一个接口下发；notice 缺字段（旧后端）按空串，不显示提示
const categoriesSchema = z.object({
  categories: z.array(z.object({ code: z.string(), name: z.string() })),
  notice: z.string().optional().default(''),
})

function useCategoriesQuery<T>(select: (d: z.output<typeof categoriesSchema>) => T) {
  const api = useApi()
  return useQuery({
    queryKey: ['customer', 'tickets', 'categories'],
    queryFn: ({ signal }) => api.get('v1/support/categories', categoriesSchema, { signal }),
    select,
    staleTime: 60 * 60_000,
  })
}

export function useCategories() {
  return useCategoriesQuery((d) => d.categories)
}

/** 新建工单表单顶部的自查提示（后台「工单设置」里填）；空串表示不显示 */
export function useTicketNotice() {
  return useCategoriesQuery((d) => d.notice.trim())
}

/** 最多 100 条，按 updated_at 倒序，不分页 */
export function useTickets() {
  const api = useApi()
  return useQuery({
    queryKey: LIST_KEY,
    queryFn: ({ signal }) => api.get('v1/support/tickets', z.object({ tickets: z.array(ticketRowSchema) }), { signal }),
    select: (d) => d.tickets,
    meta: { topics: TOPICS },
  })
}

export function useTicket(id: string | undefined) {
  const api = useApi()
  return useQuery({
    queryKey: detailKey(id ?? ''),
    queryFn: ({ signal }) => api.get(`v1/support/tickets/${encodeURIComponent(id!)}`, ticketDetailSchema, { signal }),
    enabled: Boolean(id),
    meta: { topics: TOPICS },
  })
}

/** 新建表单「关联订单」的候选：最近 20 张，不分状态（契约用户端-07 待补·前端） */
export function useRecentOrders() {
  const api = useApi()
  return useQuery({
    queryKey: ['customer', 'orders', { recent: 20 }],
    queryFn: ({ signal }) => api.get('v1/orders', ordersPageSchema, { query: { limit: 20 }, signal }),
    select: (d) => d.orders,
    meta: { topics: ['orders.changed'] },
  })
}

/** 一张工单图片的 data: URL（thumb 取缩略图）。图片不会变，取一次就够；退出登录时随查询缓存一起清掉 */
export function useTicketImage(ticketId: string, attachmentId: string, thumb: boolean) {
  const api = useApi()
  return useQuery({
    // 单独一组键：工单详情刷新时图片不跟着重下
    queryKey: ['customer', 'ticket-images', ticketId, attachmentId, thumb],
    queryFn: ({ signal }) =>
      fetchImageDataUrl(api, `v1/support/tickets/${encodeURIComponent(ticketId)}/attachments/${encodeURIComponent(attachmentId)}`, {
        query: thumb ? { thumb: '1' } : undefined,
        signal,
      }),
    staleTime: Infinity,
    gcTime: 10 * 60_000,
  })
}

// ---------------------------------------------------------------------------
// 写：成功后失效列表与这张工单（失败也失效：409 往往说明状态已被别处改了）
// ---------------------------------------------------------------------------
function useRefresh() {
  const client = useQueryClient()
  return (id?: string) => {
    void client.invalidateQueries({ queryKey: LIST_KEY })
    if (id) void client.invalidateQueries({ queryKey: detailKey(id) })
  }
}

interface NewTicket {
  subject: string
  category: string
  body: string
  order_id?: string
  attachment_ids: string[]
}

const uploadSchema = attachmentSchema.extend({ remaining: z.number().int() })

/**
 * 上传一张图：ticketId 为 null 是建单前暂存，建单时随 attachment_ids 挂上。
 * 文件已由 useImageDrafts 在进框时压好（ui/image-compress）。
 * 不幂等：重复上传只是多一张没发出的图，一小时后由后台删掉
 */
export function useUploadImage(ticketId: string | null) {
  const api = useApi()
  return useMutation({
    mutationFn: async (file: File) => {
      const form = new FormData()
      form.append('file', file)
      const path = ticketId ? `v1/support/tickets/${encodeURIComponent(ticketId)}/attachments` : 'v1/support/attachments'
      return api.post(path, uploadSchema, { body: form })
    },
  })
}

export function useCreateTicket() {
  const api = useApi()
  const refresh = useRefresh()
  return useMutation({
    mutationFn: ({ body, key }: { body: NewTicket; key: string }) => api.post('v1/support/tickets', ticketRowSchema, { body, idempotencyKey: key }),
    onSuccess: () => refresh(),
  })
}

export function useReplyTicket(id: string) {
  const api = useApi()
  const refresh = useRefresh()
  return useMutation({
    mutationFn: ({ body, key }: { body: { body: string; attachment_ids: string[] }; key: string }) =>
      api.post(`v1/support/tickets/${encodeURIComponent(id)}/reply`, z.object({ ok: z.literal(true) }), { body, idempotencyKey: key }),
    onSettled: () => refresh(id),
  })
}

export function useCloseTicket(id: string) {
  const api = useApi()
  const refresh = useRefresh()
  return useMutation({
    mutationFn: (key: string) => api.post(`v1/support/tickets/${encodeURIComponent(id)}/close`, z.object({ ok: z.literal(true) }), { idempotencyKey: key }),
    onSettled: () => refresh(id),
  })
}

/** 撤回不幂等；后端用 DecodeJSON，空体 400，所以至少带 {} */
export function useWithdrawTicket(id: string) {
  const api = useApi()
  const refresh = useRefresh()
  return useMutation({
    mutationFn: () => api.post(`v1/support/tickets/${encodeURIComponent(id)}/withdraw`, z.object({ withdrawn: z.literal(true) }), { body: {} }),
    onSettled: () => refresh(id),
  })
}
