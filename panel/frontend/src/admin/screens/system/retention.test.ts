import { describe, expect, it } from 'vitest'
import { isDirty, itemBytes, retentionBody, retentionErrors, retentionFormFrom, shortenedItems } from './retention'
import type { Retention } from './schemas'

const item = (field: string, days: number, min: number, max: number, tables: string[] = []) => ({ field, days, default: days, min, max, tables })
const saved: Retention = {
  items: [
    item('traffic_reports_days', 7, 3, 31, ['node_traffic_reports']),
    item('user_traffic_hourly_days', 8, 2, 63),
    item('user_traffic_daily_days', 90, 30, 400, ['node_user_traffic_hourly']),
    item('access_days', 90, 7, 180, ['access_daily', 'access_gaps']),
    item('audit_days', 400, 180, 1825, ['audit_events']),
    item('audit_session_days', 90, 30, 400),
  ],
  weekly_full_backup: false,
}

const at = (field: string) => {
  const it = saved.items.find((x) => x.field === field)
  if (!it) throw new Error(field)
  return it
}

describe('retention form', () => {
  it('round-trips the saved values and sends every item as a number', () => {
    const form = retentionFormFrom(saved)
    expect(isDirty(form, saved)).toBe(false)
    form.days.access_days = '30'
    expect(isDirty(form, saved)).toBe(true)
    expect(retentionBody(form, saved.items)).toEqual({
      days: { traffic_reports_days: 7, user_traffic_hourly_days: 8, user_traffic_daily_days: 90, access_days: 30, audit_days: 400, audit_session_days: 90 },
      weekly_full_backup: false,
    })
    expect(isDirty({ ...retentionFormFrom(saved), weekly: true }, saved)).toBe(true)
  })

  it('checks each range on both sides with the same keys and wording as the server', () => {
    const form = retentionFormFrom(saved)
    form.days.traffic_reports_days = '2' // 下限 3
    form.days.access_days = '181' // 上限 180
    form.days.audit_days = ''
    form.days.audit_session_days = '1.5'
    expect(retentionErrors(form, saved.items)).toEqual({
      'days.traffic_reports_days': '要在 3 到 31 天之间',
      'days.access_days': '要在 7 到 180 天之间',
      'days.audit_days': '必填',
      'days.audit_session_days': '填整数天数',
    })
    form.days.traffic_reports_days = '3'
    form.days.access_days = '180'
    form.days.audit_days = '180'
    form.days.audit_session_days = '30'
    expect(retentionErrors(form, saved.items)).toEqual({})
  })

  it('keeps the hourly tier within the daily one and logins within the rest of the audit', () => {
    const form = retentionFormFrom(saved)
    form.days.user_traffic_hourly_days = '40'
    form.days.user_traffic_daily_days = '39'
    form.days.audit_session_days = '200'
    form.days.audit_days = '199'
    expect(retentionErrors(form, saved.items)).toEqual({
      'days.user_traffic_hourly_days': '按小时的不能比按天的留得久',
      'days.audit_session_days': '登录登出不能比其余审计留得久',
    })
    // 相等可以
    form.days.user_traffic_daily_days = '40'
    form.days.audit_days = '200'
    expect(retentionErrors(form, saved.items)).toEqual({})
  })

  it('lists only the items that got shorter, for the confirmation', () => {
    const form = retentionFormFrom(saved)
    form.days.access_days = '31'
    form.days.audit_days = '800' // 调长不用确认
    expect(shortenedItems(form, saved.items)).toEqual([{ field: 'access_days', label: '访问留证', from: 90, to: 31 }])
  })

  it('sums the sizes of the tables an item owns; items without their own tables show nothing', () => {
    const sizes = { tables: [{ name: 'access_daily', bytes: 300 }, { name: 'access_gaps', bytes: 20 }, { name: 'users', bytes: 5 }] }
    expect(itemBytes(at('access_days'), sizes)).toBe(320)
    expect(itemBytes(at('traffic_reports_days'), sizes)).toBe(0) // 表还不存在或读不到：按 0
    expect(itemBytes(at('user_traffic_hourly_days'), sizes)).toBeNull()
    expect(itemBytes(at('access_days'), undefined)).toBeNull()
  })
})
