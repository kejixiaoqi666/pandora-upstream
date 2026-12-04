import { describe, expect, it } from 'vitest'
import { ticketDetailSchema, ticketRowSchema, type TicketDetail } from './api'
import { fitSize, pickEncoding, SHRINK_MAX_BYTES, type Encode } from '../../../ui/image-canvas'
import { systemText } from '../../../core/ticket-text'
import { authorLabel, canClose, canWithdraw, dayLabel, listTime, lostMessage, messageText, messageTime, threadItems, ticketRoute, ticketStatus, validateTicket } from './model'

const ROW = {
  id: 't1',
  ticket_no: 'TK20260924-ABCD1234',
  subject: '香港节点晚高峰丢包',
  category: 'slow',
  priority: 'normal',
  status: 'open',
  created_at: '2026-09-24T01:00:00Z',
  updated_at: '2026-09-24T01:00:00Z',
  resolved_at: null,
  message_count: 1,
  last_reply_at: '2026-09-24T01:00:00Z',
  closed_reason: null,
  related_order: null,
}

const MSG = { author_name: null, edited: false, withdrawn: false, version: 1, created_at: ROW.created_at, attachments: [] }

function detail(over: Partial<TicketDetail> = {}): TicketDetail {
  return ticketDetailSchema.parse({
    ...ROW,
    message_count: 0,
    last_reply_at: '0001-01-01T00:00:00Z',
    reply_blocked: false,
    messages: [{ ...MSG, id: 'm1', author_kind: 'user', body: 'x' }],
    ...over,
  })
}

describe('工单 schema', () => {
  it('列表行：related_order 恒为 null；R60 两个字段 Go 不带 omitempty，缺席即不符约定', () => {
    expect(ticketRowSchema.parse(ROW).related_order).toBeNull()
    for (const key of ['closed_reason', 'related_order']) {
      const missing: Record<string, unknown> = { ...ROW }
      delete missing[key]
      expect(ticketRowSchema.safeParse(missing).success).toBe(false)
    }
    expect(ticketRowSchema.safeParse({ ...ROW, status: 'withdrawn' }).success).toBe(false)
  })

  it('详情：related_order 是对象或 null，messages 不收 null，reply_blocked 恒在', () => {
    expect(detail({ related_order: { id: 'o1', order_no: 'PD-1' } }).related_order?.order_no).toBe('PD-1')
    expect(ticketDetailSchema.safeParse({ ...ROW, messages: null }).success).toBe(false)
    expect(ticketDetailSchema.safeParse({ ...detail(), reply_blocked: undefined }).success).toBe(false)
  })
})

describe('子路由', () => {
  const q = (s = '') => new URLSearchParams(s)
  it('列表 / 新建（可带订单）/ 某张工单', () => {
    expect(ticketRoute([], q())).toEqual({ kind: 'list' })
    expect(ticketRoute(['new'], q('order=o1'))).toEqual({ kind: 'new', orderId: 'o1' })
    expect(ticketRoute(['new'], q())).toEqual({ kind: 'new', orderId: null })
    expect(ticketRoute(['t1'], q())).toEqual({ kind: 'ticket', id: 't1' })
  })
})

describe('状态与按钮', () => {
  it('状态文案：未解决「处理中」，已解决按 closed_reason 分', () => {
    const label = (status: string, closed_reason: 'withdrawn' | 'user_closed' | 'agent_closed' | 'auto_closed' | null = null) =>
      ticketStatus(ticketRowSchema.parse({ ...ROW, status, closed_reason })).label
    expect(label('open')).toBe('处理中')
    expect(label('resolved', 'agent_closed')).toBe('已解决')
    expect(label('resolved', 'user_closed')).toBe('已解决')
    expect(label('resolved', 'withdrawn')).toBe('已撤回')
    expect(label('resolved', 'auto_closed')).toBe('已自动解决')
    expect(ticketStatus({ status: 'resolved', closed_reason: null }).label).toBe('已解决')
  })

  it('旧的六状态不再被接受', () => {
    for (const old of ['pending_user', 'pending_agent', 'escalated', 'closed']) {
      expect(ticketRowSchema.safeParse({ ...ROW, status: old }).success, old).toBe(false)
    }
  })

  it('撤回只在未解决且客服没回复过时出现；问题已解决按钮需客服已回复', () => {
    const agent = { ...MSG, id: 'm2', author_kind: 'agent' as const, body: 'y' }
    expect(canWithdraw(detail())).toBe(true)
    expect(canWithdraw(detail({ messages: [...detail().messages, agent] }))).toBe(false)
    expect(canWithdraw(detail({ status: 'resolved' }))).toBe(false)
    expect(canClose(detail())).toBe(false)
    expect(canClose(detail({ messages: [...detail().messages, agent] }))).toBe(true)
    expect(canClose(detail({ status: 'resolved', messages: [...detail().messages, agent] }))).toBe(false)
  })

  it('消息正文：撤回的写一句话；只发图的没有正文（图另画）；附件元数据收全', () => {
    const image = { id: 'a1', mime: 'image/png' as const, width: 10, height: 10, size: 100, thumb_width: 10, thumb_height: 10 }
    const [plain, withdrawn, imageOnly, both] = detail({
      messages: [
        { ...MSG, id: 'm1', author_kind: 'agent', body: '试试重新导入' },
        { ...MSG, id: 'm2', author_kind: 'agent', body: '', withdrawn: true },
        { ...MSG, id: 'm3', author_kind: 'agent', body: '', attachments: [image] },
        { ...MSG, id: 'm4', author_kind: 'agent', body: '照这两张图设置', attachments: [image, { ...image, id: 'a2' }] },
      ],
    }).messages
    expect(messageText(plain!)).toBe('试试重新导入')
    expect(messageText(withdrawn!)).toBe('客服已撤回这条消息')
    expect(messageText(imageOnly!)).toBeNull()
    expect(messageText(both!)).toBe('照这两张图设置')
    expect(both!.attachments.map((a) => [a.id, a.thumb_width])).toEqual([['a1', 10], ['a2', 10]])
    // 面板重新编码后只回 JPEG / PNG；缺缩略图尺寸不收
    expect(ticketDetailSchema.safeParse({ ...detail(), messages: [{ ...MSG, id: 'x', author_kind: 'agent', body: '', attachments: [{ ...image, mime: 'image/webp' }] }] }).success).toBe(false)
    expect(ticketDetailSchema.safeParse({ ...detail(), messages: [{ ...MSG, id: 'x', author_kind: 'agent', body: '', attachments: [{ id: 'a1' }] }] }).success).toBe(false)
  })

  it('作者：客服不显示姓名（D-F-2 已决）', () => {
    expect(authorLabel({ author_kind: 'user' })).toBe('我')
    expect(authorLabel({ author_kind: 'agent' })).toBe('客服')
  })
})

describe('消息时间', () => {
  const now = new Date(2026, 8, 24, 15, 0)
  it('今天只写时分，今年写月-日，更早带年', () => {
    expect(messageTime(new Date(2026, 8, 24, 9, 5).toISOString(), now)).toBe('09:05')
    expect(messageTime(new Date(2026, 8, 12, 20, 0).toISOString(), now)).toBe('09-12 20:00')
    expect(messageTime(new Date(2025, 11, 31, 8, 0).toISOString(), now)).toBe('2025-12-31 08:00')
  })

  it('列表时间：今天时分，今年月-日，更早年-月-日', () => {
    expect(listTime(new Date(2026, 8, 24, 9, 40).toISOString(), now)).toBe('09:40')
    expect(listTime(new Date(2026, 8, 14, 18, 3).toISOString(), now)).toBe('09-14')
    expect(listTime(new Date(2025, 11, 31, 8, 0).toISOString(), now)).toBe('2025-12-31')
  })
})

describe('新建表单校验（与 support.create 同口径）', () => {
  const category = 'slow'
  it('标题 4–120 字、正文 10–5000 字，去首尾空白按字数计；分类必选', () => {
    expect(validateTicket({ category, subject: '', body: '' })).toEqual({ subject: '请填写标题', body: '至少写 10 个字，客服才好判断' })
    expect(validateTicket({ category, subject: '丢包', body: '晚上很卡' }).subject).toBe('标题需在 4–120 字之间')
    expect(validateTicket({ category, subject: '节点丢包', body: '  晚上很卡  ' }).body).toBe('至少写 10 个字，客服才好判断')
    expect(validateTicket({ category, subject: '节点丢包严重', body: '每天晚上九点到十一点丢包' })).toEqual({})
    expect(validateTicket({ category: '', subject: '节点丢包严重', body: '每天晚上九点到十一点丢包' })).toEqual({ category: '请选择问题分类' })
  })
})

describe('上传前缩图', () => {
  it('与面板 imagesafe 同口径：短边 ≤ 2000、长边 ≤ 10000，横竖不颠倒，不放大', () => {
    // 照片按短边缩
    expect(fitSize(4032, 3024)).toEqual({ width: 2667, height: 2000 })
    expect(fitSize(3024, 4032)).toEqual({ width: 2000, height: 2667 })
    // 手机长截图：短边在限内，长边超了才缩，宽度保得住（只按长边 2560 缩会剩约 275 宽）
    expect(fitSize(1290, 12000)).toEqual({ width: 1075, height: 10000 })
    expect(fitSize(1170, 6000)).toEqual({ width: 1170, height: 6000 })
    // 两条都超时取更紧的那条
    expect(fitSize(3000, 20000)).toEqual({ width: 1500, height: 10000 })
    expect(fitSize(2000, 10000)).toEqual({ width: 2000, height: 10000 })
    expect(fitSize(800, 600)).toEqual({ width: 800, height: 600 })
  })

  // 假编码器：体积 = 像素数 × 每像素字节（PNG 固定，JPEG 随质量变），记下每次调用
  function fake(pngBpp: number, jpegBpp: (q: number) => number) {
    const calls: { width: number; height: number; type: string; quality?: number }[] = []
    const encode: Encode = async (width, height, type, quality) => {
      calls.push({ width, height, type, quality })
      const size = Math.round(width * height * (type === 'image/png' ? pngBpp : jpegBpp(quality!)))
      return { size, type } as Blob
    }
    return { calls, encode }
  }
  const MB = 1024 * 1024

  it('尺寸与体积都在限内：原文件原样传，不重新编码', async () => {
    const f = fake(1, () => 1)
    expect(await pickEncoding({ width: 1170, height: 2532, type: 'image/png', size: 900 * 1024 }, f.encode)).toBeNull()
    expect(f.calls).toHaveLength(0)
  })

  it('体积小但尺寸超了照样缩（只看体积会漏）', async () => {
    const f = fake(0.1, () => 0.1)
    const out = await pickEncoding({ width: 6000, height: 4000, type: 'image/jpeg', size: 1 * MB }, f.encode)
    expect(out?.type).toBe('image/jpeg')
    expect(f.calls[0]).toMatchObject({ width: 3000, height: 2000 })
  })

  it('尺寸在限内但体积超了：不缩尺寸，降质量压进 1.5 MB', async () => {
    // 2000×1500 = 3 MP；q=0.9 时 0.6 B/px ≈ 1.72 MB 超，q=0.82 时 0.45 B/px ≈ 1.29 MB 过
    const f = fake(2, (q) => (q >= 0.9 ? 0.6 : 0.45))
    const out = await pickEncoding({ width: 2000, height: 1500, type: 'image/jpeg', size: 4 * MB }, f.encode)
    expect(out!.size).toBeLessThanOrEqual(SHRINK_MAX_BYTES)
    expect(f.calls.map((c) => [c.width, c.height, c.quality])).toEqual([
      [2000, 1500, 0.9],
      [2000, 1500, 0.82],
    ])
  })

  it('PNG 截图先试 PNG，放得下就保持 PNG；放不下改 JPEG', async () => {
    const shot = { width: 1290, height: 2796, type: 'image/png', size: 2.5 * MB }
    const fits = fake(0.35, () => 0.2)
    expect((await pickEncoding(shot, fits.encode))!.type).toBe('image/png')
    const tooBig = fake(1.2, () => 0.2)
    const out = await pickEncoding(shot, tooBig.encode)
    expect(out!.type).toBe('image/jpeg')
    expect(tooBig.calls.map((c) => c.type)).toEqual(['image/png', 'image/jpeg'])
  })

  it('最低质量还超就继续缩，每次尝试短边都不超过 2000，结果在限内', async () => {
    // 噪点很多的照片：q 无论多低都要 0.5 B/px，2667×2000 ≈ 2.54 MB，要再缩几轮才放得下
    const f = fake(3, () => 0.5)
    const out = await pickEncoding({ width: 8000, height: 6000, type: 'image/jpeg', size: 20 * MB }, f.encode)
    expect(out!.size).toBeLessThanOrEqual(SHRINK_MAX_BYTES)
    expect(Math.max(...f.calls.map((c) => Math.min(c.width, c.height)))).toBe(2000)
    expect(f.calls.at(-1)!.height).toBeLessThan(2000)
  })

  it('超长截图：尺寸在限内只按体积压，不缩窄', async () => {
    // 1170×6000 的 PNG 3 MB；PNG 重编码 0.3 B/px ≈ 2 MB 超，JPEG 0.9 档 0.2 B/px ≈ 1.34 MB 过
    const f = fake(0.3, () => 0.2)
    const out = await pickEncoding({ width: 1170, height: 6000, type: 'image/png', size: 3 * MB }, f.encode)
    expect(out!.type).toBe('image/jpeg')
    expect(f.calls.every((c) => c.width === 1170 && c.height === 6000)).toBe(true)
  })

  it('怎么都压不进：回最小的一次（比原文件小才回），编码失败的不算', async () => {
    const huge = fake(50, () => 50)
    const src = { width: 4000, height: 3000, type: 'image/jpeg', size: 6 * MB }
    expect(await pickEncoding(src, huge.encode)).toBeNull()
    const near = fake(1, () => 0.4)
    const out = await pickEncoding({ ...src, size: 9 * MB }, async (w, h, t, q) => (h >= 2000 ? near.encode(w, h, t, q) : null))
    expect(out!.size).toBeGreaterThan(SHRINK_MAX_BYTES)
    expect(out!.size).toBeLessThan(9 * MB)
  })
})

describe('会话排版', () => {
  const now = new Date(2026, 11, 4, 12, 0)
  const at = (d: number, h: number, m = 0) => new Date(2026, 11, d, h, m).toISOString()
  const m = (id: string, author_kind: 'user' | 'agent' | 'system', created_at: string, body = '内容') => ({
    id,
    author_kind,
    author_name: null,
    body,
    created_at,
    edited: false,
    withdrawn: false,
    version: 1,
    attachments: [],
  })

  it('日期分隔：今天、昨天、今年月-日、往年带年份', () => {
    expect(dayLabel(at(4, 9), now)).toBe('今天')
    expect(dayLabel(at(3, 23), now)).toBe('昨天')
    expect(dayLabel(at(1, 8), now)).toBe('12-01')
    expect(dayLabel(new Date(2025, 0, 2).toISOString(), now)).toBe('2025-01-02')
    expect(dayLabel('坏时间', now)).toBe('')
  })

  it('同一人 10 分钟内连发并成一组；换人、隔太久、跨天、系统消息都重新起头', () => {
    const items = threadItems(
      [
        m('a', 'user', at(3, 10, 0)),
        m('b', 'user', at(3, 10, 5)),
        m('c', 'agent', at(3, 10, 6)),
        m('d', 'agent', at(3, 10, 30)),
        m('e', 'system', at(3, 10, 31), '客服将工单状态改为 resolved'),
        m('f', 'agent', at(3, 10, 32)),
        m('g', 'agent', at(4, 9, 0)),
      ],
      now,
    )
    expect(items.map((it) => (it.kind === 'msg' ? `${it.m.id}${it.head ? '^' : ''}` : it.kind === 'day' ? `[${it.label}]` : `(${it.m.id})`))).toEqual([
      '[昨天]',
      'a^',
      'b',
      'c^',
      'd^',
      '(e)',
      'f^',
      '[今天]',
      'g^',
    ])
  })

  it('图片丢了的旧消息给占位；只发图、撤回的不算', () => {
    expect(lostMessage({ body: '', withdrawn: false, attachments: [] })).toBe(true)
    expect(lostMessage({ body: '', withdrawn: true, attachments: [] })).toBe(false)
    expect(lostMessage({ body: '', withdrawn: false, attachments: [{ id: 'x' }] as never })).toBe(false)
    expect(lostMessage({ body: '文字', withdrawn: false, attachments: [] })).toBe(false)
  })

  it('旧系统消息的英文状态码换成中文，新消息原样', () => {
    expect(systemText('客服将工单状态改为 resolved')).toBe('客服将工单状态改为「已解决」')
    expect(systemText('客服将工单状态改为 closed：用户确认')).toBe('客服将工单状态改为「已关闭」：用户确认')
    expect(systemText('用户已撤回此工单')).toBe('用户已撤回此工单')
  })
})
