import { randomBytes, randomInt, randomUUID } from 'node:crypto'
import type { Json, MockContext, MockModule, MockResult } from '../types.ts'
import { mockNow, mockDate } from '../clock.ts'

// ---------------------------------------------------------------------------
// 工具
// ---------------------------------------------------------------------------
const err = (status: number, code: string, message: string, fields?: Record<string, string>): MockResult => ({ status, body: { error: { code, message, ...(fields ? { fields } : {}) } } })
const invalid = (fields: Record<string, string>) => err(422, 'validation_failed', '请求参数校验未通过', fields)
const failed = (message: string) => err(422, 'validation_failed', message)
const reply = (ctx: MockContext, r: MockResult) => ctx.send(r.status, r.body)
const str = (v: unknown) => (typeof v === 'string' ? v : '')

type Shape = Record<string, 'string' | 'boolean' | 'number' | 'strings' | 'any'>
type Decoded = { ok: true; body: Json } | { ok: false; result: MockResult }
/** httpx.DecodeJSON：非法 JSON、未知字段、类型不符都回 400 */
async function decode(ctx: MockContext, shape: Shape): Promise<Decoded> {
  const bad = (message: string): Decoded => ({ ok: false, result: err(400, 'bad_request', message) })
  const body = await ctx.body()
  if (!body) return bad('请求体不是合法的 JSON')
  for (const [k, v] of Object.entries(body)) {
    const want = shape[k]
    if (!want) return bad(`请求体包含未知字段 "${k}"`)
    if (want === 'any') continue
    const ok = want === 'strings' ? v === null || (Array.isArray(v) && v.every((x) => typeof x === 'string')) : v === null || typeof v === want
    if (!ok) return bad(`字段 "${k}" 类型不正确`)
  }
  return { ok: true, body }
}
const stamp = (offsetMin = 0, seconds = false) => {
  const d = new Date(mockNow() + offsetMin * 60_000)
  const p = (n: number) => String(n).padStart(2, '0')
  const s = `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`
  return seconds ? `${s}:${p(d.getSeconds())}` : s
}

// ---------------------------------------------------------------------------
// 数据保留（settings/service/retention.go 的 RetentionItems 与 ValidateRetention、handler/dto_retention.go）
// ---------------------------------------------------------------------------
const RETENTION_ITEMS: { field: string; default: number; min: number; max: number; tables: string[] }[] = [
  { field: 'traffic_reports_days', default: 7, min: 3, max: 31, tables: ['node_traffic_reports'] },
  { field: 'user_traffic_hourly_days', default: 8, min: 2, max: 63, tables: [] },
  { field: 'user_traffic_daily_days', default: 90, min: 30, max: 400, tables: ['node_user_traffic_hourly'] },
  { field: 'traffic_rollup_days', default: 400, min: 90, max: 800, tables: ['node_traffic_hourly', 'subscription_usage_daily', 'chain_member_usage_hourly'] },
  { field: 'fetch_log_days', default: 31, min: 7, max: 90, tables: ['subscription_fetch_log'] },
  { field: 'access_days', default: 90, min: 7, max: 180, tables: ['access_daily', 'access_packed_daily', 'access_relay_daily', 'access_gaps', 'access_site_daily'] },
  { field: 'profile_days', default: 31, min: 7, max: 90, tables: ['node_usage_daily', 'node_alive_ips'] },
  { field: 'guard_events_days', default: 30, min: 7, max: 90, tables: ['guard_events', 'guard_probe_daily'] },
  { field: 'defense_hourly_days', default: 30, min: 30, max: 365, tables: ['node_defense_hourly'] },
  { field: 'guard_rollup_days', default: 400, min: 90, max: 800, tables: ['guard_hourly', 'guard_pull_daily', 'node_defense_daily', 'guard_gateway_history'] },
  { field: 'delivery_days', default: 90, min: 30, max: 400, tables: ['notification_deliveries', 'notification_inbox', 'plugin_hook_deliveries'] },
  { field: 'metrics_days', default: 31, min: 7, max: 90, tables: ['node_metrics'] },
  { field: 'audit_days', default: 400, min: 180, max: 1825, tables: ['audit_events'] },
  { field: 'audit_session_days', default: 90, min: 30, max: 400, tables: [] },
  { field: 'behavior_days', default: 90, min: 30, max: 400, tables: ['behavior_events'] },
]
const retention = { days: Object.fromEntries(RETENTION_ITEMS.map((it) => [it.field, it.default])) as Record<string, number>, weekly: false }

/** 节点防御小时统计现在留几天（防御总览的窗口上限照它，同 Go 的 defenseHourlyDays） */
export const defenseHourlyDays = (): number => retention.days.defense_hourly_days ?? 30
const retentionJson = () => ({
  items: RETENTION_ITEMS.map((it) => ({ field: it.field, days: retention.days[it.field], default: it.default, min: it.min, max: it.max, tables: it.tables })),
  weekly_full_backup: retention.weekly,
})
async function saveRetention(ctx: MockContext): Promise<MockResult> {
  const d = await decode(ctx, { days: 'any', weekly_full_backup: 'boolean' })
  if (!d.ok) return d.result
  const raw = d.body.days
  if (raw !== undefined && raw !== null && (typeof raw !== 'object' || Array.isArray(raw) || Object.values(raw).some((v) => !Number.isInteger(v)))) {
    return err(400, 'bad_request', '字段 "days" 类型不正确')
  }
  const days = (raw ?? {}) as Record<string, number>
  // handler：未知的项、缺开关
  const fields: Record<string, string> = {}
  for (const k of Object.keys(days)) if (!RETENTION_ITEMS.some((it) => it.field === k)) fields[`days.${k}`] = '没有这一项'
  if (typeof d.body.weekly_full_backup !== 'boolean') fields.weekly_full_backup = '必填'
  if (Object.keys(fields).length) return invalid(fields)
  // service：每项在上下限内，再看两条前后关系
  for (const it of RETENTION_ITEMS) {
    const v = days[it.field]
    if (v === undefined) fields[`days.${it.field}`] = '必填'
    else if (v < it.min || v > it.max) fields[`days.${it.field}`] = `要在 ${it.min} 到 ${it.max} 天之间`
  }
  if (!Object.keys(fields).length) {
    // 走到这里每项都已在上下限内，取值不会是 undefined
    const n = (k: string) => days[k] as number
    if (n('user_traffic_hourly_days') > n('user_traffic_daily_days')) fields['days.user_traffic_hourly_days'] = '按小时的不能比按天的留得久'
    if (n('audit_session_days') > n('audit_days')) fields['days.audit_session_days'] = '登录登出不能比其余审计留得久'
  }
  if (Object.keys(fields).length) return invalid(fields)
  retention.days = { ...days }
  retention.weekly = d.body.weekly_full_backup as boolean
  return { status: 200, body: retentionJson() }
}

// ---------------------------------------------------------------------------
// 邮件与注册（mail.go）
// ---------------------------------------------------------------------------
const SITE_NAME = 'Pandora'
const mail = {
  smtp_host: 'smtp.example.test',
  smtp_port: 465,
  encryption: 'ssl',
  smtp_username: 'noreply@example.test',
  password: 'secret',
  from_address: 'noreply@example.test',
  from_name: '',
  email_verification: false,
  registration_mode: 'invite_only',
}
const mailJson = () => ({
  smtp_host: mail.smtp_host,
  smtp_port: mail.smtp_port,
  encryption: mail.encryption,
  smtp_username: mail.smtp_username,
  has_password: mail.password !== '',
  from_address: mail.from_address,
  from_name: mail.from_name.trim() || SITE_NAME,
  email_verification: mail.email_verification,
  registration_mode: mail.registration_mode,
})

async function saveMail(ctx: MockContext): Promise<MockResult> {
  const d = await decode(ctx, { smtp_host: 'string', smtp_port: 'number', encryption: 'string', smtp_username: 'string', smtp_password: 'string', from_address: 'string', from_name: 'string', email_verification: 'boolean', registration_mode: 'string' })
  if (!d.ok) return d.result
  const b = d.body
  const port = typeof b.smtp_port === 'number' ? b.smtp_port : 0
  const fields: Record<string, string> = {}
  if (!Number.isInteger(port) || port < 1 || port > 65535) fields.smtp_port = '端口需在 1 到 65535 之间'
  if (!['ssl', 'tls', 'none'].includes(str(b.encryption))) fields.encryption = '加密方式只能是 ssl / tls / none'
  if (b.registration_mode !== undefined && b.registration_mode !== null && !['closed', 'invite_only', 'open'].includes(str(b.registration_mode))) fields.registration_mode = '注册模式只能是 closed / invite_only / open'
  if (b.email_verification === true && (!str(b.smtp_host) || !str(b.from_address))) fields.email_verification = '开启邮箱验证前请先填好 SMTP 服务器与发件人地址'
  if (Object.keys(fields).length > 0) return invalid(fields)
  Object.assign(mail, { smtp_host: str(b.smtp_host), smtp_port: port, encryption: str(b.encryption), smtp_username: str(b.smtp_username), from_address: str(b.from_address), from_name: str(b.from_name) })
  if (typeof b.registration_mode === 'string') mail.registration_mode = b.registration_mode
  if (typeof b.email_verification === 'boolean') mail.email_verification = b.email_verification
  const pw = str(b.smtp_password)
  if (pw) mail.password = pw === '-' ? '' : pw
  return { status: 200, body: { ok: true } }
}

// ---------------------------------------------------------------------------
// Telegram（telegram.go）
// ---------------------------------------------------------------------------
const telegram = { enabled: true, bot_username: 'pandora_notify_bot', token: '7012345678:AAH-mock', admin_chat_id: -1002231180042 as number | null }

const telegramExtras = {
  sub_command_enabled: false,
  start_message: '',
  admin_paid_notify: false,
  admin_ticket_notify: false,
  admin_daily_report: false,
  admin_topic_paid: 0,
  admin_topic_ticket: 0,
  admin_topic_alert: 0,
  admin_topic_daily: 0,
  join_review_enabled: false,
  user_group_chat_id: null as number | null,
  discuss_link: '',
}

const BIND_TTL_MS = 10 * 60_000
const BIND_AFTER_MS = 5_000
const adminTelegram = { username: null as string | null, pending: null as { code: string; issued: number; expires: number } | null }

function newBindCode(): string {
  const alphabet = 'ABCDEFGHJKMNPQRSTUVWXYZ23456789'
  return Array.from({ length: 8 }, () => alphabet[randomInt(alphabet.length)]).join('')
}

function settleAdminTelegram() {
  const p = adminTelegram.pending
  if (!p) return
  const now = mockNow()
  if (now >= p.expires) adminTelegram.pending = null
  else if (now - p.issued >= BIND_AFTER_MS && telegram.enabled) {
    adminTelegram.username = 'ops_admin_tg'
    adminTelegram.pending = null
  }
}

const extrasJson = () => ({ ...telegramExtras })

const TOPIC_KEYS = ['admin_topic_paid', 'admin_topic_ticket', 'admin_topic_alert', 'admin_topic_daily'] as const
type TopicKey = (typeof TOPIC_KEYS)[number]

async function saveTelegramExtras(ctx: MockContext): Promise<MockResult> {
  const d = await decode(ctx, {
    sub_command_enabled: 'boolean',
    start_message: 'string',
    admin_paid_notify: 'boolean',
    admin_ticket_notify: 'boolean',
    admin_daily_report: 'boolean',
    admin_topic_paid: 'any',
    admin_topic_ticket: 'any',
    admin_topic_alert: 'any',
    admin_topic_daily: 'any',
    join_review_enabled: 'boolean',
    user_group_chat_id: 'any',
    discuss_link: 'string',
  })
  if (!d.ok) return d.result
  const b = d.body
  const fields: Record<string, string> = {}
  const start = str(b.start_message)
  if ([...start].length > 1000) fields.start_message = '欢迎文案最多 1000 个字'
  const link = str(b.discuss_link).trim()
  if (link && (!link.startsWith('https://') || [...link].length > 200)) fields.discuss_link = '讨论群链接要以 https:// 开头，如 https://t.me/xxx'
  let userChat: number | null | undefined
  if ('user_group_chat_id' in b) {
    if (b.user_group_chat_id === null) userChat = null
    else if (typeof b.user_group_chat_id === 'number' && Number.isInteger(b.user_group_chat_id) && b.user_group_chat_id < 0) userChat = b.user_group_chat_id
    else fields.user_group_chat_id = '用户群 chat id 必须是负数（群组的 chat id 以 - 开头）'
  }
  const join = typeof b.join_review_enabled === 'boolean' ? b.join_review_enabled : telegramExtras.join_review_enabled
  const mergedChat = userChat !== undefined ? userChat : telegramExtras.user_group_chat_id
  if (join && mergedChat === null) fields.user_group_chat_id = '开启入群审核前要填用户群 chat id'
  // 话题 id 照 Go TelegramTopicMax：0 到 2^31-1，0 = 群主线
  const topics: Partial<Record<TopicKey, number>> = {}
  for (const k of TOPIC_KEYS) {
    if (!(k in b)) continue
    const v = b[k]
    if (typeof v === 'number' && Number.isInteger(v) && v >= 0 && v <= 2 ** 31 - 1) topics[k] = v
    else fields[k] = '话题 id 是正整数，留空发到群主线'
  }
  if (Object.keys(fields).length) return invalid(fields)
  Object.assign(telegramExtras, topics)
  if (typeof b.admin_daily_report === 'boolean') telegramExtras.admin_daily_report = b.admin_daily_report
  if (typeof b.sub_command_enabled === 'boolean') telegramExtras.sub_command_enabled = b.sub_command_enabled
  if (b.start_message !== undefined) telegramExtras.start_message = start
  if (typeof b.admin_paid_notify === 'boolean') telegramExtras.admin_paid_notify = b.admin_paid_notify
  if (typeof b.admin_ticket_notify === 'boolean') telegramExtras.admin_ticket_notify = b.admin_ticket_notify
  if (typeof b.join_review_enabled === 'boolean') telegramExtras.join_review_enabled = b.join_review_enabled
  if (userChat !== undefined) telegramExtras.user_group_chat_id = userChat
  if (b.discuss_link !== undefined) telegramExtras.discuss_link = link
  return { status: 200, body: extrasJson() }
}

async function saveTelegram(ctx: MockContext): Promise<MockResult> {
  const d = await decode(ctx, { enabled: 'boolean', bot_username: 'string', bot_token: 'string', admin_chat_id: 'any' })
  if (!d.ok) return d.result
  const b = d.body
  const username = str(b.bot_username).trim().replace(/^@/, '')
  if (b.enabled === true && !username) return invalid({ bot_username: '启用前要填 Bot 用户名，用户要靠它找到你的 bot' })
  let chat: number | null | undefined
  if ('admin_chat_id' in b) {
    if (b.admin_chat_id === null) chat = null
    else if (typeof b.admin_chat_id === 'number' && Number.isInteger(b.admin_chat_id) && b.admin_chat_id < 0) chat = b.admin_chat_id
    else return invalid({ admin_chat_id: '管理员群组 chat id 必须是负数（群组的 chat id 以 - 开头）' })
  }
  telegram.enabled = b.enabled === true
  telegram.bot_username = username
  if (str(b.bot_token).trim()) telegram.token = str(b.bot_token).trim()
  if (chat !== undefined) telegram.admin_chat_id = chat
  return { status: 200, body: { ok: true, enabled: telegram.enabled } }
}

// ---------------------------------------------------------------------------
// 通知模板（种子与 Go 的迁移 / defaultTemplates 一致）
// ---------------------------------------------------------------------------
interface Tpl {
  code: string
  channel: string
  category: string
  version: number
  subject: string
  body: string
  vars: string[]
  updated_at: string
}
const DEFAULTS: Record<string, { subject: string; body: string }> = {
  'subscription.expiring|inapp': { subject: '套餐即将到期', body: '你的「{{plan}}」将在 {{days}} 天后（{{expires_at}}）到期。到期后节点会停止服务，记得及时续费。' },
  'subscription.expiring|email': { subject: '【{{site}}】你的套餐 {{days}} 天后到期', body: '你好，\n\n你的「{{plan}}」将在 {{days}} 天后到期（{{expires_at}}）。\n到期后节点将停止服务，请及时续费以免影响使用。\n\n{{site}}' },
  'quota.warning|inapp': { subject: '流量即将用尽', body: '你的「{{plan}}」已使用 {{percent}}% 流量（剩余 {{remaining}}）。用尽后将无法连接节点。' },
  'quota.warning|email': { subject: '【{{site}}】流量已使用 {{percent}}%', body: '你好，\n\n你的「{{plan}}」已使用 {{percent}}% 流量，剩余 {{remaining}}。\n流量用尽后将无法连接节点，可在面板重置流量或更换套餐。\n\n{{site}}' },
  'order.paid|inapp': { subject: '支付成功', body: '订单 {{order_no}} 已支付成功，「{{plan}}」已开通，有效期至 {{expires_at}}。' },
  'ticket.replied|inapp': { subject: '工单有新回复', body: '你的工单「{{subject}}」有新回复，点击查看。' },
  'auth.email_verify|email': { subject: '【{{site}}】注册验证码 {{code}}', body: '你好，\n\n你正在注册 {{site}}，验证码是：\n\n{{code}}\n\n验证码 {{minutes}} 分钟内有效。如果这不是你本人的操作，忽略这封邮件即可。\n\n{{site}}' },
  // 后台换链接、后台开待付单（与 Go 的 registry_admin_ops.go、迁移 00063 逐字一致）
  'subscription.link_rotated|inapp': { subject: '链接已更换', body: '管理员给你的「{{plan}}」换了新链接，旧链接已失效，用它的设备会连不上。请到「我的套餐」复制新链接，在 App 里重新添加；原来那条可以删掉。到期日和流量不变。' },
  'subscription.link_rotated|email': { subject: '【{{site}}】你的套餐链接已更换', body: '你好，\n\n管理员给你的「{{plan}}」换了新链接，旧链接已失效，用它的设备会连不上。\n请登录后到「我的套餐」复制新链接，在 App 里重新添加；原来那条可以删掉。到期日和流量不变。\n\n{{subs_url}}\n\n{{site}}' },
  'subscription.link_rotated|telegram': { subject: '链接已更换', body: '管理员给你的「{{plan}}」换了新链接，旧链接已失效。请到「我的套餐」复制新链接，在 App 里重新添加：{{subs_url}}' },
  'order.pending_created|inapp': { subject: '有一张待付款订单', body: '管理员给你开了一张订单 {{order_no}}（「{{plan}}」），应付 {{amount}}。请在 {{expires_at}} 前到「订单」页付款，过期自动取消。' },
  'order.pending_created|email': { subject: '【{{site}}】你有一张待付款订单 {{order_no}}', body: '你好，\n\n管理员给你开了一张订单，等你付款：\n订单号：{{order_no}}\n套餐：{{plan}}\n应付：{{amount}}\n付款期限：{{expires_at}}\n\n过期自动取消。登录后到「订单」页付款：\n{{order_url}}\n\n{{site}}' },
  'order.pending_created|telegram': { subject: '有一张待付款订单', body: '管理员给你开了一张订单 {{order_no}}（「{{plan}}」），应付 {{amount}}，请在 {{expires_at}} 前付款，过期自动取消。去付款：{{order_url}}' },
}
const DESCRIPTION: Record<string, string> = {
  'subscription.expiring': '套餐到期前提醒（由定时扫描触发，每个订阅每个提醒窗口只发一次）',
  'quota.warning': '流量用量预警（用量越过阈值时触发）',
  'order.paid': '订单支付成功后发给下单用户',
  'ticket.replied': '工单被管理员回复后通知提单人',
  'auth.email_verify': '注册第 1 步发给注册邮箱的验证码（开启邮箱验证时；邮箱已注册则不发）',
  'subscription.link_rotated': '管理员在后台给用户的某一份换链接后发给属主（用户自己在用户端换不发）',
  'order.pending_created': '管理员在后台人工开单、选「待用户支付」后发给这个用户（赠送、线下已收款不发）',
  'admin.order_paid': '订单支付成功后发一条到管理员群组（后台「Telegram · 机器人与群组」的收款提醒开着时；随支付成功通知的扫描写入）',
  'admin.ticket_opened': '用户新建工单后发一条到管理员群组（后台「Telegram · 机器人与群组」的工单提醒开着时）；绑定了 Telegram 的管理员回复这条消息即回复工单',
  'admin.ticket_replied': '用户回复工单后发一条到管理员群组（后台「Telegram · 机器人与群组」的工单提醒开着时）；绑定了 Telegram 的管理员回复这条消息即回复工单',
}
const SAMPLE: Record<string, string> = { site: '潘多拉面板', plan: '旗舰套餐', days: '3', expires_at: '2026-08-31 23:59', percent: '85', remaining: '3.2 GB', order_no: 'AO20260804-XXXXXX', subject: '无法连接节点', amount: '29.90 CNY', email: 'us***@example.com', ticket_no: 'TK20260804-ABCDEFGH', body: '节点连不上了，麻烦看一下。', traffic: '12.5 GB', balance: '88.00 CNY', subs_url: 'https://panel.example.test/#/subs', order_url: 'https://panel.example.test/#/orders' }
const tpl = (code: string, channel: string, category: string, vars: string[], override?: { subject: string; body: string }): Tpl => {
  const d = override ?? DEFAULTS[`${code}|${channel}`]!
  return { code, channel, category, version: override ? 3 : 1, subject: d.subject, body: d.body, vars, updated_at: new Date(mockNow() - 86_400_000 * 20).toISOString() }
}
const templates: Tpl[] = [
  tpl('admin.broadcast', 'email', 'marketing', ['subject', 'body'], { subject: '{{subject}}', body: '{{body}}' }),
  tpl('auth.email_verify', 'email', 'transactional', ['site', 'code', 'minutes']),
  tpl('order.pending_created', 'email', 'transactional', ['site', 'order_no', 'plan', 'amount', 'expires_at', 'order_url']),
  tpl('order.pending_created', 'inapp', 'transactional', ['order_no', 'plan', 'amount', 'expires_at']),
  tpl('order.pending_created', 'telegram', 'transactional', ['order_no', 'plan', 'amount', 'expires_at', 'order_url']),
  tpl('subscription.link_rotated', 'email', 'transactional', ['site', 'plan', 'subs_url']),
  tpl('subscription.link_rotated', 'inapp', 'transactional', ['plan']),
  tpl('subscription.link_rotated', 'telegram', 'transactional', ['plan', 'subs_url']),
  tpl('order.paid', 'inapp', 'transactional', ['order_no', 'plan', 'expires_at'], { subject: '支付成功 🎉', body: '订单 {{order_no}} 已支付，「{{plan}}」已开通，有效期至 {{expires_at}}。感谢支持！' }),
  tpl('order.paid', 'telegram', 'transactional', ['order_no', 'plan', 'expires_at'], { subject: '支付成功', body: '订单 {{order_no}} 已支付，「{{plan}}」已开通，有效期至 {{expires_at}}。' }),
  tpl('quota.warning', 'email', 'service', ['site', 'plan', 'percent', 'remaining']),
  tpl('quota.warning', 'inapp', 'service', ['plan', 'percent', 'remaining']),
  tpl('quota.warning', 'telegram', 'service', ['plan', 'percent', 'remaining'], { subject: '流量预警', body: '你的「{{plan}}」已使用 {{percent}}% 流量，剩余 {{remaining}}。' }),
  tpl('subscription.expiring', 'email', 'service', ['site', 'plan', 'days', 'expires_at']),
  tpl('subscription.expiring', 'inapp', 'service', ['plan', 'days', 'expires_at']),
  tpl('subscription.expiring', 'telegram', 'service', ['plan', 'days', 'expires_at'], { subject: '套餐即将到期', body: '你的「{{plan}}」将在 {{days}} 天后（{{expires_at}}）到期，记得续费。' }),
  tpl('ticket.replied', 'inapp', 'service', ['subject']),
  tpl('ticket.replied', 'telegram', 'service', ['subject'], { subject: '工单有新回复', body: '你的工单「{{subject}}」有新回复。' }),
  tpl('admin.order_paid', 'telegram', 'transactional', ['order_no', 'amount', 'plan', 'email'], {
    subject: '收款通知',
    body: '订单号：{{order_no}}\n金额：{{amount}}\n套餐：{{plan}}\n用户：{{email}}',
  }),
  tpl('admin.ticket_opened', 'telegram', 'transactional', ['ticket_no', 'subject', 'body', 'email', 'plan', 'traffic', 'expires_at', 'balance'], {
    subject: '新工单 {{ticket_no}}',
    body: '用户：{{email}}\n套餐：{{plan}}\n剩余流量：{{traffic}}\n到期：{{expires_at}}\n余额：{{balance}}\n\n主题：{{subject}}\n{{body}}\n\n直接回复这条消息即可回复工单。',
  }),
  tpl('admin.ticket_replied', 'telegram', 'transactional', ['ticket_no', 'subject', 'body', 'email', 'plan', 'traffic', 'expires_at', 'balance'], {
    subject: '工单 {{ticket_no}} 有新回复',
    body: '用户：{{email}}\n套餐：{{plan}}\n剩余流量：{{traffic}}\n到期：{{expires_at}}\n余额：{{balance}}\n\n主题：{{subject}}\n{{body}}\n\n直接回复这条消息即可回复工单。',
  }),
]

const VAR = /\{\{\s*([a-z_][a-z0-9_]*)\s*\}\}/g
const render = (text: string) => text.replace(VAR, (m, name: string) => SAMPLE[name] ?? m)
const unknownVars = (text: string, allowed: readonly string[]) => [...new Set([...text.matchAll(VAR)].map((m) => m[1]!).filter((n) => !allowed.includes(n)))].sort()
const isDefault = (t: Tpl) => {
  const d = DEFAULTS[`${t.code}|${t.channel}`]
  return !!d && d.subject === t.subject && d.body === t.body
}
const rowJson = (t: Tpl) => ({ code: t.code, channel: t.channel, locale: 'zh-CN', category: t.category, status: 'active', version: t.version, subject: t.subject, body: t.body, allowed_variables: t.vars, is_default: isDefault(t), updated_at: t.updated_at })
const find = (code: string, channel: string) => templates.find((t) => t.code === code && t.channel === channel)

/** SaveTemplate / RenderDraftForTest 同一套校验；返回错误或去空白后的草稿 */
function checkDraft(t: Tpl, subject: string, body: string): MockResult | { subject: string; body: string } {
  const s = subject.trim()
  const b = body.trim()
  if (!s || [...s].length > 200) return invalid({ subject: '主题必填，且不超过 200 字' })
  if (!b || [...b].length > 20000) return invalid({ body: '正文必填，且不超过 20000 字' })
  const bad = unknownVars(`${s}\n${b}`, t.vars)
  if (bad.length > 0) return invalid({ body: `用到了这个模板不提供的变量：${bad.join('、')}。可用变量：${t.vars.join('、')}` })
  return { subject: s, body: b }
}
const isResult = (v: object): v is MockResult => 'status' in v

// ---------------------------------------------------------------------------
// Webhook 钩子（plugin/hooks.go）
// ---------------------------------------------------------------------------
const EVENTS = [
  { name: 'user.registered', desc: '用户完成注册' },
  { name: 'user.deleted', desc: '用户账号已注销' },
  { name: 'order.created', desc: '订单创建' },
  { name: 'order.paid', desc: '订单支付成功' },
  { name: 'order.cancelled', desc: '订单取消' },
  { name: 'subscription.provisioned', desc: '订阅开通或续期' },
  { name: 'subscription.expiring', desc: '订阅即将到期' },
  { name: 'subscription.expired', desc: '订阅已过期' },
  { name: 'traffic.exhausted', desc: '流量用尽' },
  { name: 'ticket.created', desc: '用户提交工单' },
  { name: 'giftcard.redeemed', desc: '礼品卡兑换' },
]
interface MockDelivery {
  event: string
  status: 'queued' | 'sent' | 'failed'
  attempts: number
  response_code: number
  error_message: string
  created_at: string
  sent_at: string
  duration_ms: number | null
}
interface MockHook {
  id: string
  code: string
  name: string
  description: string
  enabled: boolean
  events: string[]
  endpoint_url: string
  secret: string
  timeout_ms: number
  max_attempts: number
  deliveries: MockDelivery[]
}
const sent = (event: string, min: number, ms: number, attempts = 1): MockDelivery => ({ event, status: 'sent', attempts, response_code: 200, error_message: '', created_at: stamp(-min, true), sent_at: stamp(-min, true), duration_ms: ms })
const lost = (event: string, min: number, code: number, attempts: number): MockDelivery => ({ event, status: 'failed', attempts, response_code: code, error_message: code ? `对方返回 HTTP ${code}` : 'dial tcp: i/o timeout', created_at: stamp(-min, true), sent_at: '', duration_ms: code ? 10000 : null })
const hooks: MockHook[] = [
  { id: randomUUID(), code: 'hook-crm001', name: 'crm.example.com', description: 'CRM 同步新用户', enabled: true, events: ['user.registered'], endpoint_url: 'https://crm.example.com/api/pandora', secret: 'whsec_crm', timeout_ms: 10000, max_attempts: 5, deliveries: [lost('user.registered', 14, 503, 3), sent('user.registered', 40, 240, 3), lost('user.registered', 90, 0, 5), sent('user.registered', 200, 180)] },
  { id: randomUUID(), code: 'hook-ops001', name: 'ops.example.test', description: '', enabled: true, events: ['order.paid', 'order.cancelled'], endpoint_url: 'https://ops.example.test/hooks/orders', secret: 'whsec_ops', timeout_ms: 5000, max_attempts: 5, deliveries: [sent('order.paid', 4, 84), sent('order.paid', 32, 91), sent('order.cancelled', 400, 77), { event: 'order.paid', status: 'queued', attempts: 0, response_code: 0, error_message: '', created_at: stamp(0, true), sent_at: '', duration_ms: null }] },
  { id: randomUUID(), code: 'hook-slack01', name: 'hooks.slack.com', description: '工单提醒', enabled: false, events: ['ticket.created'], endpoint_url: 'https://hooks.slack.com/services/T0/B0/mock', secret: '', timeout_ms: 5000, max_attempts: 3, deliveries: [] },
]
const recent = (d: MockDelivery) => mockNow() - new Date(d.created_at.replace(' ', 'T')).getTime() < 7 * 86_400_000
const hookJson = (h: MockHook) => {
  const last = h.deliveries.filter((d) => d.status === 'sent').map((d) => d.sent_at).sort().pop()
  return {
    id: h.id,
    code: h.code,
    name: h.name,
    description: h.description,
    enabled: h.enabled,
    events: h.events,
    endpoint_url: h.endpoint_url,
    has_secret: h.secret !== '',
    timeout_ms: h.timeout_ms,
    max_attempts: h.max_attempts,
    queued_count: h.deliveries.filter((d) => d.status === 'queued').length,
    failed_count: h.deliveries.filter((d) => d.status === 'failed' && recent(d)).length,
    sent_count_7d: h.deliveries.filter((d) => d.status === 'sent' && recent(d)).length,
    ...(last ? { last_sent_at: last.slice(0, 16) } : {}),
  }
}

const PRIVATE = /^(localhost|127\.|10\.|192\.168\.|169\.254\.|172\.(1[6-9]|2\d|3[01])\.|100\.(6[4-9]|[7-9]\d|1[01]\d|12[0-7])\.|0\.0\.0\.0|\[?::1\]?)/i
function endpointError(raw: string): string | null {
  if (!raw) return '回调地址必填'
  let u: URL
  try {
    u = new URL(raw)
  } catch {
    return '不是合法的地址'
  }
  if (u.protocol !== 'https:') return '必须使用 https'
  if (!u.hostname) return '地址里没有主机名'
  if (PRIVATE.test(u.hostname)) return '不允许指向内网或本机地址'
  return null
}

async function saveHook(ctx: MockContext): Promise<MockResult> {
  const d = await decode(ctx, { code: 'string', name: 'string', description: 'string', enabled: 'boolean', events: 'strings', endpoint_url: 'string', secret: 'string', timeout_ms: 'number', max_attempts: 'number' })
  if (!d.ok) return d.result
  const b = d.body
  const code = str(b.code).trim().toLowerCase()
  const name = str(b.name).trim()
  const url = str(b.endpoint_url).trim()
  const events = Array.isArray(b.events) ? (b.events as string[]) : []
  const enabled = b.enabled === true
  const fields: Record<string, string> = {}
  if (!code) fields.code = '插件标识必填，小写字母开头'
  if (!name) fields.name = '插件名称必填'
  const bad = endpointError(url)
  if (bad) fields.endpoint_url = bad
  for (const e of events) if (!EVENTS.some((x) => x.name === e)) fields.events = `未知事件：${e}`
  if (enabled && events.length === 0) fields.events = '启用前至少要订阅一个事件，否则这个钩子永远不会触发'
  if (Object.keys(fields).length > 0) return invalid(fields)
  const timeout = typeof b.timeout_ms === 'number' && b.timeout_ms !== 0 ? b.timeout_ms : 5000
  const attempts = typeof b.max_attempts === 'number' && b.max_attempts !== 0 ? b.max_attempts : 5
  // Go 不校验范围，靠 DB CHECK：越界就是 500
  if (timeout < 500 || timeout > 30000 || attempts < 1 || attempts > 10) return err(500, 'internal_error', '服务器内部错误')
  const existing = hooks.find((h) => h.code === code)
  let secret = str(b.secret)
  let generated = ''
  if (!secret && !existing) secret = generated = `whsec_${randomBytes(32).toString('base64url')}`
  const patch = { name, description: str(b.description), enabled, events, endpoint_url: url, timeout_ms: timeout, max_attempts: attempts }
  if (existing) Object.assign(existing, patch, secret ? { secret } : {})
  else hooks.push({ id: randomUUID(), code, secret, deliveries: [], ...patch })
  hooks.sort((x, y) => x.code.localeCompare(y.code))
  return { status: 200, body: { saved: true, ...(generated ? { secret: generated, secret_hint: '签名密钥只显示这一次，请立刻填进插件那边的配置' } : {}) } }
}

// ---------------------------------------------------------------------------
// 路由
// ---------------------------------------------------------------------------
export const system: MockModule = {
  routes: {
    'GET /v1/settings/retention': (ctx) => {
      ctx.send(200, retentionJson())
    },
    'POST /v1/settings/retention': async (ctx) => {
      reply(ctx, await saveRetention(ctx))
    },
    'GET /v1/settings/mail': (ctx) => {
      ctx.send(200, mailJson())
    },
    'POST /v1/settings/mail/test': async (ctx) => {
      const d = await decode(ctx, { to: 'string' })
      if (!d.ok) return reply(ctx, d.result)
      const to = str(d.body.to)
      if (!to) return reply(ctx, invalid({ to: '请填写收件地址' }))
      if (!mail.smtp_host || !mail.from_address) return reply(ctx, failed('SMTP 还没配置好：服务器地址、端口、发件人地址都要填'))
      if (to.includes('fail')) return reply(ctx, failed('发送失败：550 Mailbox not found'))
      ctx.send(200, { ok: true, to })
    },
    'POST /v1/settings/mail': async (ctx) => {
      reply(ctx, await saveMail(ctx))
    },

    'GET /v1/settings/telegram': (ctx) => {
      ctx.send(200, { enabled: telegram.enabled, bot_username: telegram.bot_username, has_token: telegram.token !== '', admin_chat_id: telegram.admin_chat_id })
    },
    'GET /v1/settings/telegram/extras': (ctx) => {
      ctx.send(200, extrasJson())
    },
    'POST /v1/settings/telegram/extras': async (ctx) => {
      reply(ctx, await saveTelegramExtras(ctx))
    },
    // 管理员自己的订阅链接（账号菜单「我的订阅」）
    'GET /v1/me/subscription-links': (ctx) => {
      ctx.send(200, {
        links: [
          {
            subscription_id: '0198a7c0-0000-7000-8000-00000000a001',
            url: 'https://sub.example.test/0123456789ab/mock-admin-token',
            fetch_count: 12,
            last_fetched_at: new Date(mockNow() - 3_600_000).toISOString(),
            distinct_sources_24h: 2,
            expired: false,
          },
        ],
      })
    },
    'GET /v1/me/telegram': (ctx) => {
      settleAdminTelegram()
      const bound = adminTelegram.username !== null
      const discuss = telegramExtras.discuss_link.trim()
      ctx.send(200, {
        bound,
        ...(bound && adminTelegram.username ? { username: adminTelegram.username } : {}),
        ...(telegram.enabled ? { bot_username: telegram.bot_username } : {}),
        enabled: telegram.enabled,
        discuss_link: discuss || null,
      })
    },
    'POST /v1/me/telegram/bind-code': (ctx) => {
      settleAdminTelegram()
      if (!telegram.enabled) return reply(ctx, failed('站点未启用 Telegram 通知'))
      if (adminTelegram.username !== null) return reply(ctx, err(409, 'conflict', '已经绑定过 Telegram 了'))
      const now = mockNow()
      adminTelegram.pending = { code: newBindCode(), issued: now, expires: now + BIND_TTL_MS }
      ctx.send(200, { code: adminTelegram.pending.code, bot_username: telegram.bot_username, expires_at: new Date(adminTelegram.pending.expires).toISOString() })
    },
    'DELETE /v1/me/telegram': (ctx) => {
      settleAdminTelegram()
      if (adminTelegram.username === null) return reply(ctx, err(404, 'not_found', '你还没有绑定 Telegram'))
      adminTelegram.username = null
      adminTelegram.pending = null
      ctx.send(200, { unbound: true })
    },
    'POST /v1/settings/telegram/test': async (ctx) => {
      const d = await decode(ctx, { chat_id: 'number' })
      if (!d.ok) return reply(ctx, d.result)
      const chat = typeof d.body.chat_id === 'number' && d.body.chat_id !== 0 ? d.body.chat_id : telegram.admin_chat_id
      if (!chat) return reply(ctx, invalid({ chat_id: '请填写要接收测试消息的 chat id，或先保存管理员群组 chat id' }))
      if (!telegram.enabled || !telegram.bot_username || !telegram.token) return reply(ctx, failed('Telegram 还没配置好：启用开关、Bot 用户名、Bot Token 都要有'))
      ctx.send(200, { sent: true })
    },
    'POST /v1/settings/telegram': async (ctx) => {
      reply(ctx, await saveTelegram(ctx))
    },

    // 召回邮件里的没续原因（Go 恒列三种，按邮件里的顺序）
    'GET /v1/notify/churn-reasons': (ctx) => {
      ctx.send(200, { reasons: [ { reason: 'cant_connect', total: 4, last_30d: 2 }, { reason: 'not_needed', total: 9, last_30d: 5 }, { reason: 'switched', total: 3, last_30d: 1 } ] })
    },
    'GET /v1/mail/templates': (ctx) => {
      const list = [...templates].sort((a, b) => a.code.localeCompare(b.code) || a.channel.localeCompare(b.channel))
      ctx.send(200, {
        templates: list.map((t) => ({ ...rowJson(t), has_default: `${t.code}|${t.channel}` in DEFAULTS, description: DESCRIPTION[t.code] ?? '', preview_subject: render(t.subject), preview_body: render(t.body) })),
      })
    },
    'POST /v1/mail/templates/preview': async (ctx) => {
      const d = await decode(ctx, { code: 'string', channel: 'string', subject: 'string', body: 'string' })
      if (!d.ok) return reply(ctx, d.result)
      const b = d.body
      if (!str(b.code) || !str(b.channel)) return reply(ctx, err(400, 'bad_request', 'code 与 channel 必填'))
      const t = find(str(b.code), str(b.channel))
      if (!t) return reply(ctx, err(404, 'not_found', '资源不存在或无权访问'))
      ctx.send(200, { preview_subject: render(str(b.subject)), preview_body: render(str(b.body)), unknown_variables: unknownVars(`${str(b.subject)}\n${str(b.body)}`, t.vars) })
    },
    'POST /v1/mail/templates/reset': async (ctx) => {
      const d = await decode(ctx, { code: 'string', channel: 'string' })
      if (!d.ok) return reply(ctx, d.result)
      const def = DEFAULTS[`${str(d.body.code)}|${str(d.body.channel)}`]
      if (!def) return reply(ctx, err(404, 'not_found', '这个模板没有内置默认内容'))
      const t = find(str(d.body.code), str(d.body.channel))!
      Object.assign(t, { subject: def.subject, body: def.body, version: t.version + 1, updated_at: mockDate().toISOString() })
      ctx.send(200, { template: rowJson(t) })
    },
    'POST /v1/mail/templates/test': async (ctx) => {
      const d = await decode(ctx, { code: 'string', channel: 'string', to: 'string', subject: 'string', body: 'string' })
      if (!d.ok) return reply(ctx, d.result)
      const b = d.body
      if (!str(b.to)) return reply(ctx, invalid({ to: '请填写收件地址' }))
      if (str(b.channel) !== 'email') return reply(ctx, failed('只有邮件模板可以测试发送，站内信请到用户端查看'))
      const t = find(str(b.code), str(b.channel))
      if (!t) return reply(ctx, err(404, 'not_found', '资源不存在或无权访问'))
      let subject = render(t.subject)
      if (b.subject !== undefined || b.body !== undefined) {
        const draft = checkDraft(t, str(b.subject), str(b.body))
        if (isResult(draft)) return reply(ctx, draft)
        subject = render(draft.subject)
      }
      if (!mail.smtp_host || !mail.from_address) return reply(ctx, failed('SMTP 还没配置好：服务器地址、端口、发件人地址都要填'))
      if (str(b.to).includes('fail')) return reply(ctx, failed('发送失败：550 Mailbox not found'))
      ctx.send(200, { sent: true, subject })
    },
    'POST /v1/mail/templates': async (ctx) => {
      const d = await decode(ctx, { code: 'string', channel: 'string', subject: 'string', body: 'string' })
      if (!d.ok) return reply(ctx, d.result)
      const b = d.body
      if (!str(b.code) || !str(b.channel)) return reply(ctx, err(400, 'bad_request', '缺少租户、模板代码或渠道'))
      const t = find(str(b.code), str(b.channel))
      const s = str(b.subject).trim()
      const body = str(b.body).trim()
      if (!s || [...s].length > 200) return reply(ctx, invalid({ subject: '主题必填，且不超过 200 字' }))
      if (!body || [...body].length > 20000) return reply(ctx, invalid({ body: '正文必填，且不超过 20000 字' }))
      if (!t) return reply(ctx, err(404, 'not_found', '资源不存在或无权访问'))
      const draft = checkDraft(t, s, body)
      if (isResult(draft)) return reply(ctx, draft)
      Object.assign(t, { subject: draft.subject, body: draft.body, version: t.version + 1, updated_at: mockDate().toISOString() })
      ctx.send(200, { template: rowJson(t), preview_subject: render(t.subject), preview_body: render(t.body) })
    },

    'GET /v1/plugin-hooks': (ctx) => {
      ctx.send(200, { hooks: hooks.map(hookJson), events: EVENTS })
    },
    'POST /v1/plugin-hooks': async (ctx) => {
      await ctx.idempotent('plugin_hook_save', () => saveHook(ctx))
    },
    'DELETE /v1/plugin-hooks/:code': (ctx) => {
      const i = hooks.findIndex((h) => h.code === ctx.params.code)
      if (i < 0) return reply(ctx, err(404, 'not_found', '插件不存在'))
      hooks.splice(i, 1)
      ctx.send(200, { deleted: true })
    },
    'GET /v1/plugin-hooks/:code/deliveries': (ctx) => {
      const rows = hooks.find((h) => h.code === ctx.params.code)?.deliveries ?? []
      const sorted = [...rows].sort((a, b) => b.created_at.localeCompare(a.created_at)).slice(0, 50)
      ctx.send(200, { deliveries: sorted.length ? sorted : null })
    },
    'POST /v1/plugin-hooks/:code/test': (ctx) => {
      const h = hooks.find((x) => x.code === ctx.params.code)
      if (!h) return reply(ctx, failed('发送失败：插件不存在'))
      if (h.endpoint_url.includes('fail') || h.endpoint_url.includes('crm.')) return reply(ctx, failed('对方返回 HTTP 503，不是 2xx'))
      ctx.send(200, { sent: true, response_code: 200, duration_ms: 60 + Math.floor(Math.random() * 60) })
    },
  },
}
