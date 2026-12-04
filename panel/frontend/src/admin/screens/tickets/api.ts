import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useCallback } from 'react'
import { z } from 'zod'
import { fetchImageDataUrl } from '../../../core/authImage'
import { useApi } from '../../../shell/runtime'
import { imageUploadForm, type ImageUpload } from '../../../ui/image-drafts'

// ---------------------------------------------------------------------------
// 枚举：后端封闭列表（库 CHECK、support.Categories；分类 11-12 起五类，迁移 00145），未知值判为不符约定
// ---------------------------------------------------------------------------
// 状态只有两个（迁移 00162）：未解决 / 已解决；关闭都是已解决，原因看 closed_reason，升级看 escalated_at
const TICKET_STATUSES = ['open', 'resolved'] as const
const TICKET_PRIORITIES = ['low', 'normal', 'high', 'urgent'] as const
const TICKET_CATEGORIES = ['connect', 'slow', 'billing', 'traffic', 'other'] as const
export type TicketStatus = (typeof TICKET_STATUSES)[number]
/** 「改状态」接口收的动作：两个状态加「升级」（升级不改状态，只记升级时间并把优先级提到至少高） */
export type StatusAction = TicketStatus | 'escalated'
export type TicketPriority = (typeof TICKET_PRIORITIES)[number]
export type TicketCategory = (typeof TICKET_CATEGORIES)[number]

const count = z.number().int().nonnegative()
const time = z.string()

// ---------------------------------------------------------------------------
// Ticket：列表与详情共用一个 Go 结构。带 omitempty 的字段（后端 nil / false / '' 时省略）
// 写 optional；user_id、user_email、两个 sla_*_due 没有 omitempty，恒在；
// closed_reason、related_order 没有 omitempty，恒在、可为 null。
// related_order：队列恒为 null，详情按关联订单联表；详情的 message_count / last_reply_at 与队列同口径（R114）。
// ---------------------------------------------------------------------------
const ticketSchema = z.object({
  id: z.string(),
  ticket_no: z.string(),
  subject: z.string(),
  category: z.enum(TICKET_CATEGORIES),
  priority: z.enum(TICKET_PRIORITIES),
  status: z.enum(TICKET_STATUSES),
  created_at: time,
  updated_at: time,
  resolved_at: time.nullable(),
  user_id: z.string(),
  user_email: z.string(),
  sla_first_response_due: time,
  sla_resolution_due: time,
  first_responded_at: time.optional(),
  escalated_at: time.optional(),
  sla_breached: z.boolean().optional(),
  // R60：队列行有，最后一条非系统消息的作者；为 user 时加粗（代替已读表）
  last_message_author_kind: z.enum(['user', 'agent', 'system']).optional(),
  // R60 / R118：队列与详情都有，当前订阅在用时的套餐名；没有在用订阅时整个键不返回
  user_active_plan: z.string().optional(),
  message_count: count,
  last_reply_at: time,
  closed_reason: z.enum(['user_closed', 'withdrawn', 'agent_closed', 'auto_closed']).nullable(),
  related_order: z.object({ id: z.string(), order_no: z.string() }).nullable(),
})

// 图片附件（support 的 attachmentDTO）：只有元数据，字节经下载接口按 id 取；mime 只会是 JPEG / PNG
const attachmentSchema = z.object({
  id: z.string(),
  mime: z.enum(['image/jpeg', 'image/png']),
  width: z.number().int().positive(),
  height: z.number().int().positive(),
  size: z.number().int().positive(),
  thumb_width: z.number().int().positive(),
  thumb_height: z.number().int().positive(),
})
export type Attachment = z.output<typeof attachmentSchema>

const messageSchema = z.object({
  id: z.string(),
  author_kind: z.enum(['user', 'agent', 'system']),
  author_name: z.string().nullable(),
  body: z.string(),
  edited: z.boolean(),
  withdrawn: z.boolean(),
  version: z.number().int().positive(),
  // Go 里恒在（没有图为空数组）
  attachments: z.array(attachmentSchema),
  created_at: time,
})

// 详情的 messages 在 Go 里是 omitempty 的切片：一条都没有时整个键省略，归一成 []
export const ticketDetailSchema = ticketSchema.extend({
  // 提单时的来源 IP（审计里没有或解不开时整个键省略）
  created_ip: z.string().optional(),
  messages: z
    .array(messageSchema)
    .optional()
    .transform((m) => m ?? []),
})

export const queueSchema = z.object({ tickets: z.array(ticketSchema), total: count })
export type Ticket = z.output<typeof ticketSchema>
export type TicketDetail = z.output<typeof ticketDetailSchema>
export type Message = z.output<typeof messageSchema>

const macroSchema = z.object({ id: z.string(), title: z.string(), body: z.string(), sort_order: z.number().int(), updated_at: time })
export const macrosSchema = z.object({ macros: z.array(macroSchema) })
export type Macro = z.output<typeof macroSchema>

// 写接口的响应
export const okSchema = z.object({ ok: z.literal(true) })
export const escalatedSchema = z.object({ escalated: count })
export const macroSavedSchema = z.object({ id: z.string() })

// ---------------------------------------------------------------------------
// 查询
// ---------------------------------------------------------------------------
const TK = ['admin', 'tickets'] as const
const QUEUE_PAGE = 25

/** 队列筛选（已映射成后端 query，见 model.queueParams） */
export interface QueueParams {
  status?: string
  breached?: '1'
  /** 待处理：未解决且最后一条公开消息不是客服发的 */
  awaiting_agent?: '1'
  q?: string
  /** recent = 按最后一条消息时间倒序（已解决、全部、搜索）；缺省是升级优先再按优先级、建单时间 */
  sort?: 'recent'
}

/** 队列按「加载更多」翻页：limit / offset，页尾以 total 判断还有没有 */
export function useTicketQueue(params: QueueParams) {
  const api = useApi()
  return useInfiniteQuery({
    queryKey: [...TK, 'queue', params],
    queryFn: ({ signal, pageParam }) => api.get('v1/tickets', queueSchema, { signal, query: { ...params, limit: QUEUE_PAGE, offset: pageParam } }),
    initialPageParam: 0,
    getNextPageParam: (last, pages) => {
      const loaded = pages.reduce((n, p) => n + p.tickets.length, 0)
      return loaded < last.total && last.tickets.length > 0 ? loaded : undefined
    },
    meta: { topics: ['tickets.changed'] },
    placeholderData: (prev) => prev,
    refetchInterval: 60_000,
  })
}

export function useTicketDetail(id: string | null) {
  const api = useApi()
  return useQuery({
    queryKey: [...TK, 'detail', id],
    queryFn: ({ signal }) => api.get(`v1/tickets/${encodeURIComponent(id!)}`, ticketDetailSchema, { signal }),
    enabled: id !== null,
    meta: { topics: ['tickets.changed'] },
  })
}

const uploadSchema = attachmentSchema.extend({ remaining: count })

/** 客服在这张工单上传一张图（multipart，不幂等：重复上传只是多一张没发出的图，一小时后由后台删掉） */
export function useUploadImage(ticketId: string) {
  const api = useApi()
  return useMutation({
    mutationFn: (img: ImageUpload) => {
      const form = imageUploadForm(img)
      return api.post(`v1/tickets/${encodeURIComponent(ticketId)}/attachments`, uploadSchema, { body: form })
    },
  })
}

/** 一张工单图片的 data: URL（thumb 取缩略图）。图片不会变，取一次就够；退出登录时随查询缓存一起清掉 */
export function useTicketImage(ticketId: string, attachmentId: string, thumb: boolean) {
  const api = useApi()
  return useQuery({
    // 单独一组键：工单详情刷新时图片不跟着重下（图片不会变）
    queryKey: ['admin', 'ticket-images', ticketId, attachmentId, thumb],
    queryFn: ({ signal }) =>
      fetchImageDataUrl(api, `v1/tickets/${encodeURIComponent(ticketId)}/attachments/${encodeURIComponent(attachmentId)}`, {
        query: thumb ? { thumb: '1' } : undefined,
        signal,
      }),
    staleTime: Infinity,
    gcTime: 10 * 60_000,
  })
}

export function useMacros() {
  const api = useApi()
  return useQuery({
    queryKey: [...TK, 'macros'],
    queryFn: ({ signal }) => api.get('v1/ticket-macros', macrosSchema, { signal }).then((r) => r.macros),
    staleTime: 5 * 60_000,
  })
}

/** 写成功后：队列与该工单详情都重拉（实时事件也会到，但本人操作要立刻看到） */
export function useInvalidateTickets() {
  const client = useQueryClient()
  return useCallback(
    (what: 'tickets' | 'macros' = 'tickets') =>
      what === 'macros'
        ? client.invalidateQueries({ queryKey: [...TK, 'macros'] })
        : Promise.all([client.invalidateQueries({ queryKey: [...TK, 'queue'] }), client.invalidateQueries({ queryKey: [...TK, 'detail'] })]),
    [client],
  )
}
