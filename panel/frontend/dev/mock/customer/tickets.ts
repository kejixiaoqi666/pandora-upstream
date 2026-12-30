import { randomBytes, randomUUID } from 'node:crypto'
import type { MockContext, MockModule } from '../types.ts'
import { BillingError, isUuid, readStrict } from './billing.ts'
import { gate, customerState, scenario, type CustomerState } from './fixtures.ts'
import { CLASH_TICKET_ID, markTicketRepliesRead } from './messages.ts'
import { attachmentView, IMAGE_MAX_BYTES, imageById, imageInfo, imagesOfMessage, imagesWhere, multipartFile, seedImage, storeImage } from '../ticket-images.ts'
import { mockNow, mockDate } from '../clock.ts'

const DAY_MS = 86_400_000
const ZERO_TIME = '0001-01-01T00:00:00Z'
/** 后台「须等客服回复」开关：multi 场景当作开着，页面上能看到回复框换成那句话；其余场景关着 */
/** 新工单自动回复（后台「工单设置」里填的示例文字）；存法同 Go：系统消息加固定开头 */
const AUTO_REPLY = '自动回复：请先检查是哪里出的问题，再补充：\n1. 完整的报错截图；\n2. 用的设备和客户端；\n3. 什么时候开始的，做过哪些操作。'
const waitForReply = () => scenario() === 'multi'

// support/service Categories 的固定顺序
const CATEGORIES: ReadonlyArray<[string, string]> = [
  ['connect', '连不上'],
  ['slow', '速度慢'],
  ['billing', '支付'],
  ['traffic', '流量'],
  ['other', '其他'],
]
const CATEGORY_CODES = new Set(CATEGORIES.map(([c]) => c))

// 迁移 00162：只有未解决 / 已解决；关闭、撤回、自动解决都是 resolved，原因在 closed_reason
type Status = 'open' | 'resolved'
type ClosedReason = 'user_closed' | 'withdrawn' | 'agent_closed' | 'auto_closed'

interface MessageFixture {
  id: string
  author_kind: 'user' | 'agent' | 'system'
  body: string
  created_at: string
}

interface TicketFixture {
  id: string
  ticket_no: string
  subject: string
  category: string
  priority: string
  status: Status
  created_at: string
  updated_at: string
  resolved_at: string | null
  closed_reason: ClosedReason | null
  order: { id: string; order_no: string } | null
  messages: MessageFixture[]
}

// ---------------------------------------------------------------------------
// 状态：挂在 CustomerState 上（WeakMap），切场景重建 CustomerState 时跟着重建
// ---------------------------------------------------------------------------
const states = new WeakMap<CustomerState, TicketFixture[]>()

function ticketsOf(userId: string): TicketFixture[] {
  const customer = customerState(userId)
  let list = states.get(customer)
  if (!list) {
    list = build(customer, userId)
    states.set(customer, list)
  }
  return list
}

const ago = (ms: number) => new Date(mockNow() - ms).toISOString()
const ticketNo = () => `TK${mockDate().toISOString().slice(0, 10).replaceAll('-', '')}-${randomBytes(5).toString('hex').toUpperCase().slice(0, 8)}`
const priorityOf = (category: string) => (category === 'billing' ? 'high' : 'normal')
const msg = (author_kind: MessageFixture['author_kind'], body: string, at: string): MessageFixture => ({ id: randomUUID(), author_kind, body, created_at: at })

function seed(init: Omit<TicketFixture, 'id' | 'ticket_no' | 'priority' | 'updated_at' | 'resolved_at'> & { resolved_at?: string | null; id?: string }): TicketFixture {
  return { id: randomUUID(), ticket_no: ticketNo(), priority: priorityOf(init.category), updated_at: init.messages.at(-1)!.created_at, resolved_at: init.resolved_at ?? null, ...init }
}

function build(customer: CustomerState, userId: string): TicketFixture[] {
  const s = scenario()
  if (s === 'empty') return []
  const paid = customer.orders.find((o) => o.status === 'fulfilled' || o.status === 'paid')
  const H = 3_600_000
  const list = [
    seed({
      subject: '香港节点晚高峰丢包严重',
      category: 'slow',
      status: 'open',
      created_at: ago(3 * H),
      closed_reason: null,
      order: null,
      messages: [msg('user', '每天 9 点到 11 点，香港 01 丢包大概 15%，看视频卡顿。换到香港 02 也一样。', ago(3 * H))],
    }),
    // 固定 id：消息页那条未读的「工单有新回复」指向它（messages.ts 的 CLASH_TICKET_ID）
    seed({
      id: CLASH_TICKET_ID,
      subject: '链接添加到 Clash Verge 失败',
      category: 'connect',
      status: 'open',
      created_at: ago(2 * DAY_MS),
      closed_reason: null,
      order: null,
      messages: [
        msg('user', 'Clash Verge 添加链接时提示解析失败，已经更新到最新版本。', ago(2 * DAY_MS)),
        msg('agent', '请在「我的套餐」点「添加到 App」选 Clash Verge；如果仍然失败，把 App 日志截图发上来，我们帮你看。', ago(2 * DAY_MS - 20 * 60_000)),
      ],
    }),
    // 关联了订单、客服还没回复：会话头部有「关联订单 …」，按钮是「撤回」
    seed({
      subject: '续费后到期日没有顺延',
      category: 'billing',
      status: 'open',
      created_at: ago(20 * H),
      closed_reason: null,
      order: paid ? { id: paid.id, order_no: paid.order_no } : null,
      messages: [msg('user', '昨天用支付宝续了一个月，订单显示已支付，但我的套餐里到期日还是原来的日期，没有顺延。', ago(20 * H))],
    }),
    // 已解决：还能回复（回复后重开）
    seed({
      subject: 'iPhone 上怎么添加',
      category: 'other',
      status: 'resolved',
      created_at: ago(6 * DAY_MS),
      resolved_at: ago(6 * DAY_MS - 2 * H),
      closed_reason: 'user_closed',
      order: null,
      messages: [
        msg('user', '买好了，但是不知道 iPhone 上怎么添加，App Store 里搜不到你们的 App。', ago(6 * DAY_MS)),
        // 附件表上线前丢了图的旧消息：空正文、无附件，界面写「图片已失效」
        msg('user', '', ago(6 * DAY_MS - 60_000)),
        msg('agent', '我们没有自己的 App，用 Shadowrocket 就行。在「我的套餐」点「添加到 App」，选 Shadowrocket 会自动打开并添加好。\n帮助中心也有一篇图文说明。', ago(6 * DAY_MS - H)),
        // 同一人几分钟内连发：并成一组，只在组首写「客服 · 时间」
        msg('agent', '添加好以后在 Shadowrocket 首页选一个节点，打开顶部开关即可。', ago(6 * DAY_MS - H + 2 * 60_000)),
        msg('user', '好了，可以用了，谢谢！', ago(6 * DAY_MS - 2 * H)),
        // 迁移前的旧系统消息带英文状态码，界面换成中文
        msg('system', '客服将工单状态改为 resolved', ago(6 * DAY_MS - 2 * H - 60_000)),
      ],
    }),
    seed({
      subject: '年付订单需要开发票',
      category: 'billing',
      status: 'resolved',
      created_at: ago(20 * DAY_MS),
      resolved_at: ago(19 * DAY_MS),
      closed_reason: 'agent_closed',
      order: paid ? { id: paid.id, order_no: paid.order_no } : null,
      messages: [
        msg('user', '上个月的年付订单需要开具电子发票，抬头是个人。', ago(20 * DAY_MS)),
        msg('agent', '电子发票已发送到你的注册邮箱，请查收。', ago(19 * DAY_MS)),
        msg('system', '客服已关闭此工单', ago(19 * DAY_MS - 60_000)),
      ],
    }),
    seed({
      subject: '续费后流量没有重置',
      category: 'traffic',
      status: 'resolved',
      created_at: ago(34 * DAY_MS),
      resolved_at: ago(34 * DAY_MS - 30 * 60_000),
      closed_reason: 'withdrawn',
      order: null,
      messages: [msg('user', '续费成功了，但是本期已用流量还是上个周期的数字。', ago(34 * DAY_MS)), msg('system', '用户已撤回此工单', ago(34 * DAY_MS - 30 * 60_000))],
    }),
    seed({
      subject: '账号登录异常需要核实',
      category: 'other',
      status: 'resolved',
      created_at: ago(40 * DAY_MS),
      resolved_at: ago(39 * DAY_MS),
      closed_reason: 'auto_closed',
      order: null,
      messages: [
        msg('user', '昨天突然提示密码错误，我确定没有改密码，麻烦帮忙看一下账号状态。', ago(40 * DAY_MS)),
        msg('agent', '已核实你的账号正常，建议先退出后重新登录；若仍失败请回复具体报错截图。', ago(39 * DAY_MS)),
        msg('system', '工单 72 小时内没有新消息，已自动标为已解决；如还有问题，直接回复这个工单即可重新打开', ago(38 * DAY_MS)),
      ],
    }),
  ]
  // 带截图的演示：「添加到 Clash Verge 失败」那张的第一条用户消息挂两张图
  const withShot = list[1]!
  seedImage(userId, withShot.id, withShot.messages[0]!.id)
  seedImage(userId, withShot.id, withShot.messages[0]!.id, [46, 125, 80])
  // multi：未结工单凑满 5 个，新建回 409
  if (s === 'multi') {
    for (const [i, subject] of ['节点列表里看不到东京 03', '设备数上限能否临时提高', '支付完成但订单显示处理中'].entries()) {
      list.push(seed({ subject, category: 'other', status: 'open', created_at: ago((5 + i) * DAY_MS), closed_reason: null, order: null, messages: [msg('user', `${subject}，麻烦看一下，谢谢。`, ago((5 + i) * DAY_MS))] }))
    }
  }
  return list.sort((a, b) => b.updated_at.localeCompare(a.updated_at))
}

// ---------------------------------------------------------------------------
// 读形状：列表行不带 messages；closed_reason / related_order 恒在（Go support.Ticket 无 omitempty）
// ---------------------------------------------------------------------------
function rowView(t: TicketFixture) {
  const last = t.messages.reduce((m, x) => (x.created_at > m ? x.created_at : m), t.created_at)
  return { id: t.id, ticket_no: t.ticket_no, subject: t.subject, category: t.category, priority: t.priority, status: t.status, created_at: t.created_at, updated_at: t.updated_at, resolved_at: t.resolved_at, message_count: t.messages.length, last_reply_at: last, closed_reason: t.closed_reason, related_order: null }
}

/** 列表行（handler 的 myTicketRowDTO）：比公共字段多最后一条非系统消息的作者 */
const listView = (t: TicketFixture) => ({ ...rowView(t), last_message_author_kind: lastPublicAuthorKind(t.messages) ?? '' })

/** 最后一条非 system 消息的作者 */
function lastPublicAuthorKind(messages: MessageFixture[]): MessageFixture['author_kind'] | null {
  for (let i = messages.length - 1; i >= 0; i--) {
    const m = messages[i]
    if (m && m.author_kind !== 'system') return m.author_kind
  }
  return null
}

function replyBlocked(t: TicketFixture): boolean {
  // 自动回复之后放行一条补充（同 Go 的 LastReplyKind）
  return waitForReply() && t.messages.filter((m) => m.author_kind !== 'system' || m.body.startsWith('自动回复：')).at(-1)?.author_kind === 'user'
}

function detailView(t: TicketFixture, displayName: string | null) {
  return {
    ...rowView(t),
    message_count: 0,
    last_reply_at: ZERO_TIME,
    related_order: t.order,
    reply_blocked: replyBlocked(t),
    messages: t.messages.map((m) => ({ ...m, edited: false, withdrawn: false, version: 1, author_name: m.author_kind === 'user' ? displayName : null, attachments: imagesOfMessage(m.id) })),
  }
}

const find = (ctx: MockContext) => (isUuid(ctx.params.id) ? ticketsOf(ctx.user.userId).find((t) => t.id === ctx.params.id) : undefined)
const notFound = () => new BillingError(404, 'not_found', '资源不存在或无权访问').result()
const touch = (t: TicketFixture) => {
  t.updated_at = mockDate().toISOString()
}

// ---------------------------------------------------------------------------
// 图片（照 support 的 attachments.go）：每轮 10 张、每单 50 张、建单前暂存 10 张；挂附件时有一张对不上整笔 422
// ---------------------------------------------------------------------------
const ROUND_LIMIT = 10
const TICKET_LIMIT = 50
const STAGED_LIMIT = 10
const attachGone = () => new BillingError(422, 'validation_failed', '请求参数校验未通过', { attachment_ids: '有图片已失效，请重新上传' }).result()

/** attachment_ids：去重、每条最多 10 张；不是字符串数组回 null（400） */
function attachmentIds(v: unknown): string[] | null {
  if (v === undefined) return []
  if (!Array.isArray(v) || !v.every((x) => typeof x === 'string')) return null
  return [...new Set(v as string[])]
}

/** 这些 id 都是本人上传、还没发出、且在指定位置（ticketId 为 null 是建单前暂存）的才算对得上 */
const attachable = (ids: string[], userId: string, ticketId: string | null) =>
  ids.every((id) => {
    const a = imageById(id)
    return a !== undefined && a.userId === userId && a.ticketId === ticketId && a.messageId === null
  })

function attachTo(ids: string[], ticketId: string, messageId: string) {
  for (const id of ids) {
    const a = imageById(id)!
    a.ticketId = ticketId
    a.messageId = messageId
  }
}

/** 上传：读 file 部分、核格式与体积；ticket 为 null 是暂存 */
async function upload(ctx: MockContext, ticket: TicketFixture | null) {
  const raw = multipartFile(await ctx.bytes(), ctx.req.headers['content-type'])
  if (!ctx.req.headers['content-type']?.startsWith('multipart/form-data')) return ctx.fail(400, 'bad_request', '请用表单上传图片')
  if (!raw) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { file: '请选择图片' })
  if (raw.length > IMAGE_MAX_BYTES) return ctx.fail(413, 'payload_too_large', '图片太大，请压缩后再传')
  const info = imageInfo(raw)
  if (!info) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { file: '只支持 JPG、PNG、WebP 图片' })
  const userId = ctx.user.userId
  let remaining: number
  if (!ticket) {
    const staged = imagesWhere((a) => a.userId === userId && a.ticketId === null).length
    if (staged >= STAGED_LIMIT) return ctx.fail(409, 'conflict', `提交工单最多带 ${STAGED_LIMIT} 张图片`)
    remaining = STAGED_LIMIT - staged - 1
  } else {
    if (replyBlocked(ticket)) return ctx.fail(409, 'conflict', '请等客服回复后再继续发送')
    const lastAgent = ticket.messages.filter((m) => m.author_kind === 'agent').at(-1)
    const since = lastAgent ? Date.parse(lastAgent.created_at) : 0
    const mine = imagesWhere((a) => a.ticketId === ticket.id)
    const round = mine.filter((a) => a.userId === userId && a.createdAt > since).length
    if (round >= ROUND_LIMIT) return ctx.fail(409, 'conflict', `客服回复之前最多发 ${ROUND_LIMIT} 张图片，请等客服回复后再发`)
    if (mine.length >= TICKET_LIMIT) return ctx.fail(409, 'conflict', `这张工单的图片已达 ${TICKET_LIMIT} 张上限`)
    remaining = Math.min(ROUND_LIMIT - round, TICKET_LIMIT - mine.length) - 1
  }
  const a = storeImage({ userId, ticketId: ticket?.id ?? null, messageId: null, ...info, bytes: Buffer.from(raw) })
  ctx.send(201, { ...attachmentView(a), remaining })
}

/** 新建工单页顶部提示（后台「工单设置」里填的示例文字） */
const FORM_NOTICE = '节点连不上？提交前先试试这三步\n1. 不支持校园网，请换手机流量或家里宽带再试；\n2. 客户端请更新到最新版本；\n3. 在客户端点「更新订阅」，看到更新成功后重启内核。'

export const tickets: MockModule = {
  routes: {
    'GET /v1/support/categories': (ctx) => ctx.send(200, { categories: CATEGORIES.map(([code, name]) => ({ code, name })), notice: FORM_NOTICE }),

    'GET /v1/support/tickets': async (ctx) => {
      if (!(await gate(ctx))) return
      const list = [...ticketsOf(ctx.user.userId)].sort((a, b) => b.updated_at.localeCompare(a.updated_at))
      ctx.send(200, { tickets: list.slice(0, 100).map(listView) })
    },

    'GET /v1/support/tickets/:id': async (ctx) => {
      if (!(await gate(ctx))) return
      const t = find(ctx)
      if (!t) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      // 同 Go MyTicket：看过了就把指向这张工单的「工单有新回复」标已读
      markTicketRepliesRead(ctx.user.userId, t.id)
      ctx.send(200, detailView(t, ctx.user.displayName))
    },

    'POST /v1/support/tickets': async (ctx) => {
      const body = await readStrict(ctx, ['subject', 'category', 'body', 'order_id', 'attachment_ids'])
      if (!body) return
      const ids = attachmentIds(body.attachment_ids)
      if (!ids) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON 对象')
      const str = (v: unknown) => (typeof v === 'string' ? v.trim() : '')
      await ctx.idempotent('support_ticket_create', () => {
        const text = str(body.body)
        // 分类必选（同 Go normalizeCreate，11-12）：空的不补默认
        const category = str(body.category)
        let subject = str(body.subject)
        if (!subject) {
          // subjectFromBody：正文首个非空行，截 120 字，短于 4 字加前缀
          const line = text.split('\n').map((l) => l.trim()).find(Boolean) ?? ''
          subject = line ? ([...line].length < 4 ? `用户咨询：${line}` : [...line].slice(0, 120).join('')) : ''
        }
        const fields: Record<string, string> = {}
        if ([...subject].length < 4 || [...subject].length > 120) fields.subject = '标题需在 4–120 字之间'
        if ([...text].length < 10 || [...text].length > 5000) fields.body = '内容需在 10–5000 字之间'
        if (!category) fields.category = '请选择问题类型'
        else if (!CATEGORY_CODES.has(category)) fields.category = '无效的分类'
        if (ids.length > ROUND_LIMIT) fields.attachment_ids = `一次最多带 ${ROUND_LIMIT} 张图片`
        if (Object.keys(fields).length) return new BillingError(422, 'validation_failed', '请求参数校验未通过', fields).result()
        if (!attachable(ids, ctx.user.userId, null)) return attachGone()
        const list = ticketsOf(ctx.user.userId)
        if (list.filter((t) => t.status === 'open').length >= 5) return new BillingError(409, 'conflict', '您有 5 个进行中的工单，请先处理完再提交新的').result()
        let order: TicketFixture['order'] = null
        const orderId = str(body.order_id)
        if (orderId) {
          const o = customerState(ctx.user.userId).orders.find((x) => x.id === orderId)
          if (!o) return new BillingError(422, 'validation_failed', '请求参数校验未通过', { order_id: '订单不存在' }).result()
          order = { id: o.id, order_no: o.order_no }
        }
        const now = mockDate().toISOString()
        const t: TicketFixture = { id: randomUUID(), ticket_no: ticketNo(), subject, category, priority: priorityOf(category), status: 'open', created_at: now, updated_at: now, resolved_at: null, closed_reason: null, order, messages: [msg('user', text, now), msg('system', AUTO_REPLY, now)] }
        attachTo(ids, t.id, t.messages[0]!.id)
        list.unshift(t)
        return { status: 201, body: rowView(t) }
      })
    },

    'POST /v1/support/tickets/:id/reply': async (ctx) => {
      const body = await readStrict(ctx, ['body', 'attachment_ids'])
      if (!body) return
      const ids = attachmentIds(body.attachment_ids)
      if (!ids) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON 对象')
      await ctx.idempotent('support_ticket_user_reply', () => {
        const text = typeof body.body === 'string' ? body.body.trim() : ''
        // 带图时正文可以为空
        if ([...text].length < (ids.length ? 0 : 1) || [...text].length > 5000) return new BillingError(422, 'validation_failed', '请求参数校验未通过', { body: '内容需在 1–5000 字之间' }).result()
        if (ids.length > ROUND_LIMIT) return new BillingError(422, 'validation_failed', '请求参数校验未通过', { attachment_ids: `一次最多带 ${ROUND_LIMIT} 张图片` }).result()
        const t = find(ctx)
        if (!t) return notFound()
        if (replyBlocked(t)) return new BillingError(409, 'conflict', '请等客服回复后再继续发送').result()
        if (!attachable(ids, ctx.user.userId, t.id)) return attachGone()
        const m = msg('user', text, mockDate().toISOString())
        attachTo(ids, t.id, m.id)
        t.messages.push(m)
        // 已解决的被追问即重开（清空解决时间与原因）
        t.status = 'open'
        t.resolved_at = null
        t.closed_reason = null
        touch(t)
        return { status: 200, body: { ok: true } }
      })
    },

    // 图片：上传不幂等（重复上传只是多一张暂存图）；下载只给本人已发出、工单没关的
    'POST /v1/support/attachments': (ctx) => upload(ctx, null),

    'POST /v1/support/tickets/:id/attachments': async (ctx) => {
      const t = find(ctx)
      if (!t) return ctx.fail(404, 'not_found', '工单不存在')
      await upload(ctx, t)
    },

    'GET /v1/support/tickets/:id/attachments/:aid': (ctx) => {
      const t = find(ctx)
      const a = isUuid(ctx.params.aid) ? imageById(ctx.params.aid) : undefined
      if (!t || !a || a.ticketId !== t.id || a.userId !== ctx.user.userId || a.messageId === null)
        return ctx.fail(404, 'not_found', '图片不存在或已删除')
      // 真后端缩略图恒为 JPEG；演示不做缩略，原字节原样回
      ctx.sendRaw(200, { contentType: a.mime, text: a.bytes })
    },

    // 不解码请求体；已解决回 404（不是 409）；图片不随关单删，已解决满 7 天由后台任务统一删
    'POST /v1/support/tickets/:id/close': async (ctx) => {
      await ctx.idempotent('support_ticket_user_close', () => {
        const t = find(ctx)
        if (!t || t.status === 'resolved') return notFound()
        const now = mockDate().toISOString()
        t.status = 'resolved'
        t.resolved_at = now
        t.closed_reason = 'user_closed'
        t.messages.push(msg('system', '用户已关闭此工单', now))
        touch(t)
        return { status: 200, body: { ok: true } }
      })
    },

    // 不幂等；必须带 JSON 体（至少 {}），空体 400
    'POST /v1/support/tickets/:id/withdraw': async (ctx) => {
      if (ctx.req.headers['content-length'] === '0' || !ctx.req.headers['content-length']) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON 对象')
      const body = await readStrict(ctx, ['reason'])
      if (!body) return
      const reason = typeof body.reason === 'string' ? body.reason.trim() : ''
      if ([...reason].length > 500) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { reason: '撤回说明不能超过 500 字' })
      const t = find(ctx)
      if (!t) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      if (t.status === 'resolved') return ctx.fail(409, 'conflict', '这个工单已经解决了')
      if (t.messages.some((m) => m.author_kind === 'agent')) return ctx.fail(409, 'conflict', '客服已经回复过这个工单，不能再撤回。如果问题已解决，请直接关闭')
      t.status = 'resolved'
      t.resolved_at = mockDate().toISOString()
      t.closed_reason = 'withdrawn'
      t.messages.push(msg('system', '用户已撤回此工单', mockDate().toISOString()))
      touch(t)
      ctx.send(200, { withdrawn: true })
    },
  },
}
