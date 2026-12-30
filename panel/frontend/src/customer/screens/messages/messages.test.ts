import { describe, expect, it } from 'vitest'
import { notificationSchema } from './queries'
import { groupByDay, messageKind, messageTab, noticeKind, noticeKinds, notificationIcon, noticeTime, notificationTarget } from './logic'

describe('消息', () => {
  it('通知 schema：sent_at 与 read_at 可为 null', () => {
    const n = notificationSchema.parse({ id: 'n', code: 'order.paid', subject: 's', body: 'b', target: null, sent_at: null, read_at: null })
    expect(n.read_at).toBeNull()
  })

  it('页签与类别写在地址里：?tab= 公告、未读，?kind= 类别，不认识的按全部通知', () => {
    expect(messageTab(new URLSearchParams('tab=announcements'))).toBe('announcements')
    expect(messageTab(new URLSearchParams('tab=unread'))).toBe('unread')
    expect(messageKind(new URLSearchParams('kind=sub'))).toBe('sub')
    expect(messageKind(new URLSearchParams('kind=x'))).toBeNull()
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

  it('服务端给了站内路径就去那里（到期提醒直达这一份的续费页），站外地址不认', () => {
    expect(notificationTarget('subscription.expiring', '/checkout?renew=abc')).toBe('/checkout?renew=abc')
    expect(notificationTarget('subscription.expiring', null)).toBe('/subs')
    expect(notificationTarget('subscription.expiring', '//evil.example')).toBe('/subs')
    expect(notificationTarget('subscription.expiring', 'https://evil.example')).toBe('/subs')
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

  it('给了站点时区就按站点的日历日分组、写日期，与浏览器在哪个时区无关', () => {
    // 上海 10-17 00:30（UTC 10-16 16:30）：站点那边已经是 17 日
    const late = new Date('2026-10-16T16:30:00Z')
    const list = [
      { id: 't', sent_at: '2026-10-16T16:10:00Z' }, // 上海 10-17 00:10：今天
      { id: 'y', sent_at: '2026-10-16T15:50:00Z' }, // 上海 10-16 23:50：昨天
    ]
    expect(groupByDay(list, late, 'Asia/Shanghai').map((g) => [g.label, g.items.map((x) => x.id)])).toEqual([
      ['今天', ['t']],
      ['昨天', ['y']],
    ])
    expect(groupByDay(list, late, 'America/Los_Angeles').map((g) => g.label)).toEqual(['今天'])
    // 一周以外的月-日：UTC 10-01 20:00 在上海是 10-02
    expect(noticeTime('2026-10-01T20:00:00Z', late, 'Asia/Shanghai')).toBe('10-02')
    expect(noticeTime('2026-10-01T20:00:00Z', late, 'America/Los_Angeles')).toBe('10-01')
  })

  it('类别按 code 前缀分，只列出现过的，顺序固定', () => {
    const codes = ['telegram.bound', 'security.new_login', 'quota.warning', 'order.paid', 'subscription.expired'].map((code) => ({ code }))
    expect(noticeKinds(codes)).toEqual(['order', 'sub', 'security', 'other'])
    expect(noticeKind('ticket.replied')).toBe('ticket')
    expect(noticeKinds([])).toEqual([])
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
