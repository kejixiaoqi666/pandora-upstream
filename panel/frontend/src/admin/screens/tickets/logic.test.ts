import { describe, expect, it } from 'vitest'
import { queueSchema } from './queries'
import { CLOSED_REASON_LABELS, dayLabel, filterQuery, insertText, isFilter, messageView, neighbors, queueParams, replyToast, rowFlag, rowShowsStatus, shortNo, slaLines, STATUS_OPTIONS, statusView, systemText, threadDays, waitLabel } from './logic'

const NOW = new Date('2026-09-24T12:00:00')
const ago = (minutes: number) => new Date(NOW.getTime() - minutes * 60_000).toISOString()
const later = (minutes: number) => new Date(NOW.getTime() + minutes * 60_000).toISOString()

describe('分段筛选 → 后端 query', () => {
  it('按契约映射，搜索词去空白后带上', () => {
    expect(queueParams('active', '')).toEqual({ status: 'open' })
    expect(queueParams('todo', '')).toEqual({ status: 'open', awaiting_agent: '1' })
    expect(queueParams('breached', '')).toEqual({ breached: '1' })
    expect(queueParams('resolved', '')).toEqual({ status: 'resolved', sort: 'recent' })
    expect(queueParams('all', '')).toEqual({ sort: 'recent' })
  })

  it('搜索跨所有状态：不带页签的状态条件，按最近动过排序，词去空白', () => {
    for (const f of ['active', 'todo', 'breached', 'resolved', 'all'] as const) {
      expect(queueParams(f, '  TK2026 ')).toEqual({ q: 'TK2026', sort: 'recent' })
    }
  })

  it('地址里的筛选值只认已知的', () => {
    expect(isFilter('todo')).toBe(true)
    expect(isFilter('mine')).toBe(false)
    expect(isFilter('open')).toBe(false)
    expect(isFilter(null)).toBe(false)
  })

  it('默认「待处理」不写进地址，「未解决」要写，否则点了又跳回默认', () => {
    expect(filterQuery('todo')).toBeUndefined()
    expect(filterQuery('active')).toBe('active')
  })
})

describe('状态', () => {
  it('只有未解决与已解决两种', () => {
    expect(statusView('open')).toEqual({ label: '未解决', tone: 'info' })
    expect(statusView('resolved')).toEqual({ label: '已解决', tone: 'ok' })
  })

  it('下拉：两个状态都能选', () => {
    expect(STATUS_OPTIONS()).toEqual([
      { value: 'open', label: '未解决' },
      { value: 'resolved', label: '已解决' },
    ])
  })
})

describe('等待时长与 SLA', () => {
  it('等待 = now − last_reply_at；等用户的给「已回复」；SLA 超时单独标；结束的不算等待', () => {
    expect(waitLabel({ status: 'open', last_reply_at: ago(18) }, NOW)).toEqual({ text: '等 18 分钟', late: false })
    expect(waitLabel({ status: 'open', last_reply_at: ago(184), sla_breached: true, last_message_author_kind: 'user' }, NOW)).toEqual({ text: '等 3 小时 4 分', late: true })
    expect(waitLabel({ status: 'open', last_reply_at: ago(30), sla_breached: true, last_message_author_kind: 'agent' }, NOW)).toEqual({ text: '已回复', late: true })
    // 已解决：写结束时间，不再写「已结束」（状态标签已经写了）
    expect(waitLabel({ status: 'resolved', last_reply_at: ago(5), sla_breached: true }, NOW)).toEqual({ text: '5 分钟前', late: false })
    expect(waitLabel({ status: 'resolved', last_reply_at: ago(5), resolved_at: ago(60) }, NOW)).toEqual({ text: '1 小时前', late: false })
  })

  it('短编号取工单号后 6 位', () => {
    expect(shortNo('TK20261016-0000A4821')).toBe('0A4821')
  })

  it('首次响应：已响应 / 剩余 / 超时；解决时限随状态', () => {
    expect(slaLines({ status: 'open', sla_first_response_due: later(30), sla_resolution_due: later(600), resolved_at: null }, NOW)).toEqual([
      { label: '首次响应', text: '剩 30 分钟', tone: 'warn' },
      { label: '解决时限', text: '剩 10 小时', tone: 'neutral' },
    ])
    expect(slaLines({ status: 'open', sla_first_response_due: ago(125), sla_resolution_due: later(3000), resolved_at: null }, NOW)[0]).toEqual({
      label: '首次响应',
      text: '已超时 2 小时 5 分',
      tone: 'danger',
    })
    expect(slaLines({ status: 'resolved', sla_first_response_due: ago(600), first_responded_at: ago(590), sla_resolution_due: ago(10), resolved_at: ago(30) }, NOW)).toEqual([
      { label: '首次响应', text: '已响应 · 9 小时前', tone: 'ok' },
      { label: '解决时限', text: '已解决 · 30 分钟前', tone: 'ok' },
    ])
  })
})

describe('消息', () => {
  const base = { edited: false, withdrawn: false, version: 1, id: 'm', body: 'x', attachments: [], created_at: ago(5) }

  it('发言人：author_name ?? (user ? 用户邮箱 : 客服)；系统单独成类', () => {
    expect(messageView({ ...base, author_kind: 'user', author_name: null }, 'a@b.c')).toEqual({ kind: 'user', who: 'a@b.c', at: '11:55' })
    expect(messageView({ ...base, author_kind: 'agent', author_name: null }, 'a@b.c').who).toBe('客服')
    expect(messageView({ ...base, author_kind: 'agent', author_name: '林舟' }, 'a@b.c')).toMatchObject({ kind: 'agent', who: '林舟' })
    expect(messageView({ ...base, author_kind: 'system', author_name: null }, 'a@b.c').kind).toBe('system')
  })

  it('同一个人 5 分钟内连着发的成一组；换人、隔久了、跨天、系统消息或撤回的消息插进来都另起一组', () => {
    const at = (id: string, author_kind: 'user' | 'agent' | 'system', author_name: string | null, created_at: string) => ({ ...base, id, author_kind, author_name, created_at })
    const days = threadDays(
      [
        at('a', 'user', null, '2026-09-23T23:58:00'),
        at('b', 'user', null, '2026-09-24T00:01:00'),
        at('c', 'user', null, '2026-09-24T00:06:00'),
        at('d', 'user', null, '2026-09-24T00:11:01'),
        at('e', 'agent', '林舟', '2026-09-24T00:12:00'),
        at('f', 'agent', '周敏', '2026-09-24T00:12:30'),
        at('g', 'system', null, '2026-09-24T00:12:40'),
        at('h', 'agent', '周敏', '2026-09-24T00:13:00'),
        { ...at('i', 'agent', '周敏', '2026-09-24T00:13:10'), withdrawn: true },
        at('j', 'agent', '周敏', '2026-09-24T00:13:20'),
      ],
      NOW,
    )
    expect(days.map((d) => [d.label, d.rows.map((r) => `${r.message.id}${r.first ? '头' : ''}${r.last ? '尾' : ''}`)])).toEqual([
      ['昨天', ['a头尾']],
      ['今天', ['b头', 'c尾', 'd头尾', 'e头尾', 'f头尾', 'g头尾', 'h头尾', 'i头尾', 'j头尾']],
    ])
  })

  it('新系统消息已是中文，原样；迁移前的历史消息里的状态码换成当年的叫法，其余原样', () => {
    expect(systemText('客服将工单标为已解决：已恢复')).toBe('客服将工单标为已解决：已恢复')
    expect(systemText('客服将工单状态改为 resolved')).toBe('客服将工单状态改为「已解决」')
    expect(systemText('客服将工单状态改为 closed：用户确认已恢复')).toBe('客服将工单状态改为「已关闭」：用户确认已恢复')
    expect(systemText('客服将工单状态改为 escalated')).toBe('客服将工单状态改为「已升级」')
    expect(systemText('首次响应超时，系统自动升级')).toBe('首次响应超时，系统自动升级')
  })

  it('日期分隔：今天 / 昨天 / 月日，跨年带年份', () => {
    expect(dayLabel('2026-09-24T00:10:00', NOW)).toBe('今天')
    expect(dayLabel('2026-09-23T23:59:00', NOW)).toBe('昨天')
    expect(dayLabel('2026-09-02T08:00:00', NOW)).toBe('09-02')
    expect(dayLabel('2025-12-31T23:59:00', NOW)).toBe('2025-12-31')
  })
})

describe('schema', () => {
  const row = {
    id: 't',
    ticket_no: 'TK20260924-AAAA4821',
    subject: 's',
    category: 'connect',
    priority: 'high',
    status: 'open',
    created_at: ago(10),
    updated_at: ago(10),
    resolved_at: null,
    user_id: 'u',
    user_email: 'a@example.test',
    sla_first_response_due: later(30),
    sla_resolution_due: later(600),
    message_count: 1,
    last_reply_at: ago(10),
    closed_reason: null,
    related_order: null,
  }

  it('omitempty 字段可缺（后端空值时整个键不出现）', () => {
    expect(queueSchema.safeParse({ tickets: [row], total: 1 }).success).toBe(true)
  })

  it('closed_reason 支持 auto_closed，已解决的单带着原因', () => {
    expect(queueSchema.safeParse({ tickets: [{ ...row, status: 'resolved', closed_reason: 'auto_closed' }], total: 1 }).success).toBe(true)
    expect(CLOSED_REASON_LABELS.auto_closed).toContain('自动')
  })

  it('封闭枚举之外的状态（含旧的六个状态）、缺 closed_reason 都判为不符约定', () => {
    expect(queueSchema.safeParse({ tickets: [{ ...row, status: 'withdrawn' }], total: 1 }).success).toBe(false)
    for (const old of ['pending_user', 'pending_agent', 'escalated', 'closed']) {
      expect(queueSchema.safeParse({ tickets: [{ ...row, status: old }], total: 1 }).success, old).toBe(false)
    }
    const missing: Record<string, unknown> = { ...row }
    delete missing.closed_reason
    expect(queueSchema.safeParse({ tickets: [missing], total: 1 }).success).toBe(false)
  })

  it('Go 没有 omitempty 的 user_id、user_email、两个 sla_*_due 缺了判为不符约定', () => {
    for (const key of ['user_id', 'user_email', 'sla_first_response_due', 'sla_resolution_due']) {
      const missing: Record<string, unknown> = { ...row }
      delete missing[key]
      expect(queueSchema.safeParse({ tickets: [missing], total: 1 }).success, key).toBe(false)
    }
  })
})

describe('replyToast', () => {
  it('only names statuses a ticket can have', () => {
    const names = STATUS_OPTIONS().map((o) => o.label)
    for (const mode of ['reply', 'resolve'] as const) {
      const text = replyToast(mode)
      expect(text).not.toContain('等待用户')
      // 提到状态时只用状态下拉里有的词
      const named = names.filter((n) => text.includes(n))
      expect(named.length).toBeGreaterThan(0)
    }
  })
})

describe('队列行', () => {
  it('状态只在「全部」或搜索时写（其余页签已经说了）', () => {
    expect(rowShowsStatus('all', '')).toBe(true)
    expect(rowShowsStatus('active', '  ')).toBe(false)
    expect(rowShowsStatus('resolved', '')).toBe(false)
    expect(rowShowsStatus('todo', '退款')).toBe(true)
  })

  it('最多一个标记：SLA 超时优先于已升级', () => {
    expect(rowFlag(true, true)).toEqual({ label: 'SLA 超时', tone: 'danger' })
    expect(rowFlag(false, true)).toEqual({ label: '已升级', tone: 'warn' })
    expect(rowFlag(false, false)).toBeNull()
  })
})

describe('上一张 / 下一张', () => {
  const list = [{ id: 'a' }, { id: 'b' }, { id: 'c' }]

  it('在列表里取两边，到头的一边没有', () => {
    expect(neighbors(list, 'b', 0)).toEqual({ prev: { id: 'a' }, next: { id: 'c' } })
    expect(neighbors(list, 'a', 0)).toEqual({ prev: undefined, next: { id: 'b' } })
    expect(neighbors(list, 'c', 2)).toEqual({ prev: { id: 'b' }, next: undefined })
  })

  it('刚解决的从列表消失：下一张是补到它原来位置上的那张，不跳过', () => {
    // 原来是 a x b c，解决了 x（位置 1）
    expect(neighbors(list, 'x', 1)).toEqual({ prev: { id: 'a' }, next: { id: 'b' } })
    // 解决的是最后一张：没有下一张
    expect(neighbors(list, 'x', 3)).toEqual({ prev: { id: 'c' }, next: undefined })
  })

  it('从别处点进来、不在这份列表里：下一张是第一张', () => {
    expect(neighbors(list, 'x', -1)).toEqual({ next: { id: 'a' } })
    expect(neighbors([], 'x', -1)).toEqual({ next: undefined })
  })
})

describe('插入快捷回复', () => {
  it('插到光标处，已写的字留着；选中一段就替换那一段', () => {
    expect(insertText('您好，谢谢', '已退款。', 3, 3)).toEqual({ body: '您好，已退款。谢谢', caret: 7 })
    expect(insertText('您好，XX谢谢', '已退款。', 3, 5)).toEqual({ body: '您好，已退款。谢谢', caret: 7 })
    expect(insertText('', '已退款。', 0, 0)).toEqual({ body: '已退款。', caret: 4 })
  })
})
