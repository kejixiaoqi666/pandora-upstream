import { describe, expect, it } from 'vitest'
import { notificationSchema } from './queries'
import { groupByDay, matchesFilter, messageTab, noticeFilters, notificationIcon, noticeTime, notificationTarget } from './logic'

describe('消息', () => {
  it('通知 schema：sent_at 与 read_at 可为 null', () => {
    const n = notificationSchema.parse({ id: 'n', code: 'order.paid', subject: 's', body: 'b', sent_at: null, read_at: null })
    expect(n.read_at).toBeNull()
  })

  it('?tab=announcements 直达公告，其余都是通知', () => {
    expect(messageTab(new URLSearchParams('tab=announcements'))).toBe('announcements')
    expect(messageTab(new URLSearchParams('tab=x'))).toBe('notifications')
    expect(messageTab(new URLSearchParams())).toBe('notifications')
  })

  it('按 code 推导去处，不认识的不跳', () => {
    expect(notificationTarget('order.paid')).toBe('/orders')
    expect(notificationTarget('ticket.replied')).toBe('/tickets')
    expect(notificationTarget('subscription.expiring')).toBe('/subs')
    expect(notificationTarget('quota.warning')).toBe('/subs')
    expect(notificationTarget('subscription.link_rotated')).toBe('/subs')
    expect(notificationTarget('order.pending_created')).toBe('/orders')
    expect(notificationTarget('order.late_applied')).toBe('/wallet')
    expect(notificationTarget('security.new_login')).toBeNull()
  })
})

describe('通知列表的分组、时间与图标', () => {
  const now = new Date(2026, 9, 16, 15, 0)
  const at = (d: Date) => d.toISOString()

  it('今天 / 昨天 / 近 7 天 / 更早：按本地日历日分，sent_at 为 null 归更早，空组不出现', () => {
    const list = [
      { id: 'a', sent_at: at(new Date(2026, 9, 16, 0, 5)) },
      { id: 'n', sent_at: null },
      { id: 'y', sent_at: at(new Date(2026, 9, 15, 23, 59)) },
      { id: 'w', sent_at: at(new Date(2026, 9, 10, 1, 0)) },
      { id: 'o', sent_at: at(new Date(2026, 9, 9, 23, 0)) },
    ]
    expect(groupByDay(list, now).map((g) => [g.label, g.items.map((x) => x.id)])).toEqual([
      ['今天', ['a']],
      ['昨天', ['y']],
      ['近 7 天', ['w']],
      ['更早', ['n', 'o']],
    ])
    expect(groupByDay(list.slice(0, 1), now).map((g) => g.label)).toEqual(['今天'])
    expect(groupByDay([], now)).toEqual([])
  })

  it('筛选：全部、未读恒在（只有未读带数），类别按 code 前缀、只列有的', () => {
    const n = (code: string, read: boolean) => ({ code, read_at: read ? 'x' : null })
    const list = [n('order.paid', false), n('order.pending_created', true), n('quota.warning', true), n('subscription.expired', false), n('security.new_login', true), n('telegram.bound', true)]
    expect(noticeFilters(list)).toEqual([
      { value: 'all', label: '全部' },
      { value: 'unread', label: '未读', count: 2 },
      { value: 'order', label: '订单' },
      { value: 'sub', label: '套餐' },
      { value: 'security', label: '安全' },
      { value: 'other', label: '其他' },
    ])
    expect(list.filter((x) => matchesFilter(x, 'sub')).map((x) => x.code)).toEqual(['quota.warning', 'subscription.expired'])
    expect(list.filter((x) => matchesFilter(x, 'unread')).map((x) => x.code)).toEqual(['order.paid', 'subscription.expired'])
    // 只有一类时不列类别（与「全部」一样）
    expect(noticeFilters([n('order.paid', true)]).map((f) => f.value)).toEqual(['all', 'unread'])
  })

  it('相对时间：分钟、小时、天前，一周以外写月-日，跨年带年', () => {
    expect(noticeTime(at(new Date(2026, 9, 16, 14, 59, 30)), now)).toBe('刚刚')
    expect(noticeTime(at(new Date(2026, 9, 16, 14, 54)), now)).toBe('6 分钟前')
    expect(noticeTime(at(new Date(2026, 9, 16, 12, 0)), now)).toBe('3 小时前')
    expect(noticeTime(at(new Date(2026, 9, 11, 15, 0)), now)).toBe('5 天前')
    expect(noticeTime(at(new Date(2026, 9, 9, 8, 0)), now)).toBe('10-09')
    expect(noticeTime(at(new Date(2025, 11, 30, 8, 0)), now)).toBe('2025-12-30')
  })

  it('图标按 code 取，安全类用盾牌，不认识的用铃铛', () => {
    expect(notificationIcon('ticket.replied')).toBe('chat')
    expect(notificationIcon('order.paid')).toBe('orders')
    expect(notificationIcon('quota.warning')).toBe('chart')
    expect(notificationIcon('subscription.expired')).toBe('subs')
    expect(notificationIcon('subscription.link_rotated')).toBe('subs')
    expect(notificationIcon('order.pending_created')).toBe('orders')
    expect(notificationIcon('order.late_applied')).toBe('wallet')
    expect(notificationIcon('security.new_login')).toBe('shield')
    expect(notificationIcon('admin.broadcast')).toBe('bell')
  })
})
