import { describe, expect, it } from 'vitest'
import { timelineNote, timelineTitle, timelineWho, TIMELINE_CATEGORIES } from './timeline'

describe('timelineWho', () => {
  it('本人、管理员、匿名、系统各有说法', () => {
    expect(timelineWho({ actor_kind: 'user', actor_email: 'a@example.test' })).toBe('本人')
    expect(timelineWho({ actor_kind: 'admin', actor_email: 'ops@example.test' })).toBe('管理员 ops@example.test')
    expect(timelineWho({ actor_kind: 'admin', actor_email: null })).toBe('管理员')
    expect(timelineWho({ actor_kind: 'anonymous', actor_email: null })).toBe('未登录的来源')
    expect(timelineWho({ actor_kind: 'system', actor_email: null })).toBe('系统')
  })
})

describe('timelineNote', () => {
  const base = { resource_type: null, resource_id: null, resource_label: null, reason: null }
  it('对象是账号本身时不重复写对象', () => {
    expect(timelineNote({ ...base, resource_type: 'user', resource_id: '018f1234-5678-7abc-8def-0123456789ab' })).toBe('')
  })
  it('别的对象写名字，有原因再接上', () => {
    expect(timelineNote({ ...base, resource_type: 'order', resource_label: 'ORD20261105-A1', reason: 'invalid_credentials' })).toBe('ORD20261105-A1 · 原因：口令错误或账号不存在')
  })
  it('没有对象没有原因是空串', () => {
    expect(timelineNote(base)).toBe('')
  })
})

describe('timelineTitle', () => {
  it('用审计页同一份中文名', () => {
    expect(timelineTitle({ action: 'invite.code_created' })).toBe('生成邀请码')
    expect(timelineTitle({ action: 'order.created' })).not.toBe('order.created')
  })
})

describe('TIMELINE_CATEGORIES', () => {
  it('第一项是全部（空串），其余与后端类别一致', () => {
    expect(TIMELINE_CATEGORIES[0]).toEqual({ value: '', label: '全部' })
    expect(TIMELINE_CATEGORIES.slice(1).map((c) => c.value)).toEqual(['security', 'orders', 'subscription', 'tickets', 'money', 'admin'])
  })
})
