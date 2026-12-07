import { describe, expect, it } from 'vitest'
import { queueSchema } from './queries'
import { CLOSED_REASON_LABELS, dayLabel, isFilter, messageTime, messageView, queueParams, replyToast, rowFlag, rowShowsStatus, shortNo, slaLines, STATUS_OPTIONS, statusView, systemText, waitLabel } from './logic'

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
    expect(waitLabel({ status: 'resolved', last_reply_at: ago(5), sla_breached: true }, NOW)).toEqual({ text: messageTime(ago(5), NOW), late: false })
    expect(waitLabel({ status: 'resolved', last_reply_at: ago(5), resolved_at: ago(60) }, NOW)).toEqual({ text: messageTime(ago(60), NOW), late: false })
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
      { label: '首次响应', text: '已响应 · 02:10', tone: 'ok' },
      { label: '解决时限', text: '已解决 · 11:30', tone: 'ok' },
    ])
  })
})

describe('消息', () => {
  const base = { edited: false, withdrawn: false, version: 1, id: 'm', body: 'x', attachments: [], created_at: ago(5) }

  it('发言人：author_name ?? (user ? 用户邮箱 : 客服)；系统单独成类', () => {
    expect(messageView({ ...base, author_kind: 'user', author_name: null }, 'a@b.c', NOW)).toEqual({ kind: 'user', who: 'a@b.c', at: '11:55' })
    expect(messageView({ ...base, author_kind: 'agent', author_name: null }, 'a@b.c', NOW).who).toBe('客服')
    expect(messageView({ ...base, author_kind: 'agent', author_name: '林舟' }, 'a@b.c', NOW)).toMatchObject({ kind: 'agent', who: '林舟' })
    expect(messageView({ ...base, author_kind: 'system', author_name: null }, 'a@b.c', NOW).kind).toBe('system')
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

  it('时间：今天只给时分，更早给月日，跨年带年份', () => {
    expect(messageTime('2026-09-24T09:05:00', NOW)).toBe('09:05')
    expect(messageTime('2026-09-22T11:20:00', NOW)).toBe('09-22 11:20')
    expect(messageTime('2025-12-31T23:59:00', NOW)).toBe('2025-12-31 23:59')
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
