import { describe, expect, it } from 'vitest'
import type { UserDetail } from './queries'
import { userBanner } from './user-banner'

const NOW = new Date('2026-11-03T12:00:00Z')
const days = (n: number) => new Date(NOW.getTime() + n * 86_400_000).toISOString()
const GiB = 1024 ** 3
const quota = (consumed: number, limit = 100 * GiB) => [{ metric: 'traffic.bytes', period: 'cycle', limit, consumed, remaining: limit - consumed }]

const sub = (over: Record<string, unknown> = {}) => ({
  id: 's1',
  label: null,
  plan_name: '月付100G',
  plan_version: 1,
  status: 'active',
  current_period_start: days(-20),
  current_period_end: days(10),
  amount: 0,
  quotas: quota(10 * GiB),
  device_limit_override: null,
  plan_max_devices: null,
  online_devices: 0,
  is_trial: false,
  ...over,
})

const user = (over: Record<string, unknown> = {}, subs: unknown[] = [sub()]) =>
  ({ id: 'u1', email: 'a@example.com', display_name: null, status: 'active', subscriptions: subs, ...over }) as unknown as UserDetail

describe('userBanner', () => {
  it('已注销：灰色，没有下一步', () => {
    expect(userBanner(user({ status: 'deleted' }), NOW)).toMatchObject({ tone: 'neutral', title: '已注销', action: null })
  })

  it('停用或封禁：红色，下一步是启用账号', () => {
    expect(userBanner(user({ status: 'suspended' }), NOW)).toMatchObject({ tone: 'danger', title: '账号已停用', action: { kind: 'enable' } })
    expect(userBanner(user({ status: 'banned' }), NOW)).toMatchObject({ title: '账号已封禁', action: { kind: 'enable' } })
  })

  it('待验证：蓝色提示，没有下一步', () => {
    expect(userBanner(user({ status: 'pending' }), NOW)).toMatchObject({ tone: 'info', title: '待验证', action: null })
  })

  it('没有任何订阅：下一步是分配订单', () => {
    expect(userBanner(user({}, []), NOW)).toMatchObject({ tone: 'info', title: '还没有套餐', action: { kind: 'order', label: '分配订单' } })
  })

  it('套餐已过期：黄色，下一步是开一单', () => {
    const d = user({}, [sub({ status: 'expired', current_period_end: days(-3) })])
    expect(userBanner(d, NOW)).toMatchObject({ tone: 'warn', title: '套餐已过期', action: { kind: 'order' } })
  })

  it('7 天内到期：提醒续费；8 天以上不提醒', () => {
    expect(userBanner(user({}, [sub({ current_period_end: days(3) })]), NOW)).toMatchObject({ tone: 'warn', title: '套餐 3 天后到期', action: { kind: 'renew' } })
    expect(userBanner(user({}, [sub({ current_period_end: days(8) })]), NOW).tone).toBe('ok')
  })

  it('流量用到 90% 提醒，没有下一步', () => {
    const d = user({}, [sub({ quotas: quota(95 * GiB) })])
    expect(userBanner(d, NOW)).toMatchObject({ tone: 'warn', title: '本期流量已用 95%', action: null })
  })

  it('不限量的订阅不会提示流量', () => {
    const d = user({}, [sub({ quotas: [{ metric: 'traffic.bytes', period: 'cycle', limit: null, consumed: 999 * GiB, remaining: null }] })])
    expect(userBanner(d, NOW).tone).toBe('ok')
  })

  it('一切正常：绿色，写套餐、到期与流量', () => {
    const b = userBanner(user(), NOW)
    expect(b).toMatchObject({ tone: 'ok', title: '账号正常', action: null })
    expect(b.body).toContain('月付100G')
    expect(b.body).toContain('10 天后到期')
    expect(b.body).toContain('流量')
  })

  it('横幅与订阅页签同一个称呼：同款没备注的带编号，有备注名的写备注名', () => {
    expect(userBanner(user({}, [sub({ ordinal: 2 })]), NOW).body).toContain('「月付100G (2)」')
    expect(userBanner(user({}, [sub({ current_period_end: days(3), label: '公司' })]), NOW).body).toBe('「公司」月付100G到期后订阅连接会停止。')
  })

  it('优先级：停用压过过期，过期压过快到期', () => {
    expect(userBanner(user({ status: 'banned' }, [sub({ status: 'expired', current_period_end: days(-1) })]), NOW).title).toBe('账号已封禁')
    expect(userBanner(user({}, [sub({ status: 'expired', current_period_end: days(-1), quotas: quota(99 * GiB) })]), NOW).title).toBe('套餐已过期')
  })
})
