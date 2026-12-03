import { describe, expect, it } from 'vitest'
import { purgeDoneText, purgeSummary } from './purge'

describe('purgeSummary', () => {
  it('splits counts into what is deleted and what is kept, hiding empty lines', () => {
    const s = purgeSummary({ tickets: 2, ticket_messages: 5, subscriptions_deleted: 0, subscriptions_kept: 1, orders_kept: 3, withdrawals_kept: 0 })
    expect(s.deleted).toEqual([
      { label: '工单', count: 2 },
      { label: '工单消息', count: 5 },
    ])
    expect(s.kept).toEqual([
      { label: '订单', count: 3 },
      { label: '被订单引用的订阅（只清掉名称）', count: 1 },
    ])
  })

  it('an account with nothing to clear has two empty lists', () => {
    expect(purgeSummary({})).toEqual({ deleted: [], kept: [] })
  })

  it('sums the deleted rows for the toast', () => {
    expect(purgeDoneText('ab12cd34', { tickets: 2, ticket_messages: 5, orders_kept: 9 })).toBe('已彻底删除 #ab12cd34，清掉 7 条数据')
  })
})
