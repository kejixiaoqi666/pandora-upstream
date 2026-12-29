import { z } from 'zod'

// ---------------------------------------------------------------------------
// 邮件与注册（mail.go）
// ---------------------------------------------------------------------------
export const ENCRYPTIONS = ['ssl', 'tls', 'none'] as const
export type Encryption = (typeof ENCRYPTIONS)[number]
export const REGISTRATION_MODES = ['closed', 'invite_only', 'open'] as const
export type RegistrationMode = (typeof REGISTRATION_MODES)[number]

export const mailSettingsSchema = z.object({
  smtp_host: z.string(),
  smtp_port: z.number().int(),
  encryption: z.enum(ENCRYPTIONS),
  smtp_username: z.string(),
  has_password: z.boolean(),
  from_address: z.string(),
  from_name: z.string(),
  email_verification: z.boolean(),
  registration_mode: z.enum(REGISTRATION_MODES),
})
export type MailSettings = z.output<typeof mailSettingsSchema>

// ---------------------------------------------------------------------------
// Telegram（telegram.go）
// ---------------------------------------------------------------------------
export const telegramSettingsSchema = z.object({
  enabled: z.boolean(),
  bot_username: z.string(),
  has_token: z.boolean(),
  admin_chat_id: z.number().int().nullable(),
})
export type TelegramSettings = z.output<typeof telegramSettingsSchema>

/** Telegram 扩展设置（/v1/settings/telegram/extras，与主设置分开保存，整份提交 12 个键） */
export const telegramExtrasSchema = z.object({
  sub_command_enabled: z.boolean(),
  start_message: z.string(),
  admin_paid_notify: z.boolean(),
  admin_ticket_notify: z.boolean(),
  admin_daily_report: z.boolean(),
  /** 管理员群组的话题 id（论坛群 message_thread_id），0 = 群主线 */
  admin_topic_paid: z.number().int(),
  admin_topic_ticket: z.number().int(),
  admin_topic_alert: z.number().int(),
  admin_topic_daily: z.number().int(),
  join_review_enabled: z.boolean(),
  user_group_chat_id: z.number().nullable(),
  discuss_link: z.string(),
})
export type TelegramExtras = z.output<typeof telegramExtrasSchema>

export const okResponse = z.object({ ok: z.literal(true) })
export const telegramSaved = z.object({ ok: z.literal(true), enabled: z.boolean() })
export const telegramTested = z.object({ sent: z.literal(true) })
export const mailTested = z.object({ ok: z.literal(true), to: z.string() })

// ---------------------------------------------------------------------------
// 通知模板（notify.TemplateRow；列表另带 has_default / description / preview_*）
// ---------------------------------------------------------------------------
export const CHANNELS = ['email', 'inapp', 'telegram'] as const
export type Channel = (typeof CHANNELS)[number]

const templateRow = z.object({
  code: z.string(),
  channel: z.enum(CHANNELS),
  locale: z.string(),
  category: z.string(),
  status: z.string(),
  version: z.number().int(),
  subject: z.string(),
  body: z.string(),
  allowed_variables: z.array(z.string()),
  is_default: z.boolean(),
  updated_at: z.string(),
})
const templateSchema = templateRow.extend({
  has_default: z.boolean(),
  description: z.string(),
  preview_subject: z.string(),
  preview_body: z.string(),
})
export type Template = z.output<typeof templateSchema>
export type TemplateRow = z.output<typeof templateRow>

export const templatesResponse = z.object({ templates: z.array(templateSchema) })
export const templateSaved = z.object({ template: templateRow, preview_subject: z.string(), preview_body: z.string() })
export const templateReset = z.object({ template: templateRow })
export const templatePreview = z.object({ preview_subject: z.string(), preview_body: z.string(), unknown_variables: z.array(z.string()) })
export const templateTested = z.object({ sent: z.literal(true), subject: z.string() })

// ---------------------------------------------------------------------------
// Webhook 钩子（plugin.Hook；R59 事件目录小写键、hooks 恒为数组）
// ---------------------------------------------------------------------------
const hookSchema = z.object({
  id: z.string().uuid(),
  code: z.string(),
  name: z.string(),
  description: z.string(),
  enabled: z.boolean(),
  events: z.array(z.string()),
  endpoint_url: z.string(),
  has_secret: z.boolean(),
  timeout_ms: z.number().int(),
  max_attempts: z.number().int(),
  queued_count: z.number().int(),
  /** 近 7 天 */
  failed_count: z.number().int(),
  sent_count_7d: z.number().int(),
  /** RFC 3339，从没送达过时没有 */
  last_sent_at: z.string().optional(),
})
export type Hook = z.output<typeof hookSchema>

const hookEventSchema = z.object({ name: z.string(), desc: z.string() })
export type HookEvent = z.output<typeof hookEventSchema>
export const hooksResponse = z.object({ hooks: z.array(hookSchema), events: z.array(hookEventSchema) })

export const hookSaved = z.object({ saved: z.literal(true), secret: z.string().optional(), secret_hint: z.string().optional() })
export const hookDeleted = z.object({ deleted: z.literal(true) })

const DELIVERY_STATUSES = ['queued', 'sent', 'failed'] as const
const deliverySchema = z.object({
  event: z.string(),
  status: z.enum(DELIVERY_STATUSES),
  attempts: z.number().int(),
  /** 0 = 没有响应 */
  response_code: z.number().int(),
  error_message: z.string(),
  /** RFC 3339 */
  created_at: z.string(),
  /** '' = 未送达 */
  sent_at: z.string(),
  /** 请求没发出去时为 null（R45） */
  duration_ms: z.number().int().nullable(),
})
export type Delivery = z.output<typeof deliverySchema>
/** 没有记录（或 code 不存在）时是 null */
export const deliveriesResponse = z.object({ deliveries: z.array(deliverySchema).nullable() })

export const hookTested = z.object({ sent: z.literal(true), response_code: z.number().int(), duration_ms: z.number().int().nullable() })

// ---------------------------------------------------------------------------
// 数据保留（GET/POST v1/settings/retention，settings/handler/dto_retention.go）与各表占用（GET v1/system/table-sizes，report/handler）
// ---------------------------------------------------------------------------
export const retentionItemSchema = z.object({
  field: z.string(),
  days: z.number().int(),
  default: z.number().int(),
  min: z.number().int(),
  max: z.number().int(),
  tables: z.array(z.string()),
})
export type RetentionItem = z.output<typeof retentionItemSchema>
export const retentionSchema = z.object({ items: z.array(retentionItemSchema), weekly_full_backup: z.boolean() })
export type Retention = z.output<typeof retentionSchema>
export const tableSizesSchema = z.object({ tables: z.array(z.object({ name: z.string(), bytes: z.number().int() })) })
export type TableSizes = z.output<typeof tableSizesSchema>

// 过期召回邮件里点的没续原因各几次（GET v1/notify/churn-reasons，三种恒列出）
export const churnReasonStats = z.object({
  reasons: z.array(z.object({ reason: z.enum(['cant_connect', 'not_needed', 'switched']), total: z.number().int(), last_30d: z.number().int() })),
})
