import { describe, expect, it } from 'vitest'
import { adjustDiff, initialAdjustForm, type AdjustForm } from './adjust'
import type { SubscriptionRow } from './schemas'
import { GiB } from './sub-edit'

const NOW = new Date('2026-11-10T00:00:00Z')
const iso = (days: number) => new Date(NOW.getTime() + days * 86_400_000).toISOString()

function sub(over: Partial<SubscriptionRow> = {}): SubscriptionRow {
  return {
    id: 's1',
    label: null,
    plan_id: 'p1',
    plan_name: '标准版',
    plan_version: 1,
    status: 'active',
    current_period_start: iso(-20),
    current_period_end: iso(10),
    amount: 2500,
    quotas: [{ metric: 'traffic.bytes', period: 'cycle', limit: 100 * GiB, consumed: 7 * GiB, remaining: 93 * GiB }],
    device_limit_override: null,
    plan_max_devices: 3,
    traffic_override: 'plan',
    traffic_override_bytes: null,
    plan_traffic_bytes: 100 * GiB,
    throttle_override_kbps: null,
    plan_throttle_kbps: null,
    online_devices: 0,
    is_trial: false,
    ...over,
  } as SubscriptionRow
}

const ctx = { now: NOW, planName: (id: string) => ({ p1: '标准版', p2: '高级版' })[id] ?? id }

describe('调整表单', () => {
  it('初值：跟随套餐的项为 plan，已用按 GiB，备注取用户的', () => {
    const f = initialAdjustForm(sub({ throttle_override_kbps: 0, device_limit_override: 5 }), '老用户')
    expect(f).toMatchObject({ plan: 'p1', trafficMode: 'plan', trafficGiB: '', usedGiB: '7', speedMode: 'unlimited', devicesMode: 'limit', devices: '5', note: '老用户' })
  })

  it('一次性套餐：流量是总量，没有跟随套餐', () => {
    const f = initialAdjustForm(sub({ quotas: [{ metric: 'traffic.bytes', period: 'total', limit: 50 * GiB, consumed: 0, remaining: 50 * GiB }] }), null)
    expect(f).toMatchObject({ trafficMode: 'limit', trafficGiB: '50', note: '' })
  })

  it('没动就没有改动；字符串不同但值相同也不算改', () => {
    const s = sub()
    const init = initialAdjustForm(s, null)
    expect(adjustDiff(s, init, init, ctx)).toEqual({ body: {}, rows: [], errors: {} })
    expect(adjustDiff(s, init, { ...init, usedGiB: '7.0' }, ctx).rows).toEqual([])
  })

  it('只交改了的项，差异表写改前 → 改后', () => {
    const s = sub()
    const init = initialAdjustForm(s, '旧备注')
    const form: AdjustForm = { ...init, plan: 'p2', trafficMode: 'limit', trafficGiB: '30', usedGiB: '0', speedMode: 'limit', speedMbps: '2.5', devicesMode: 'unlimited', note: ' 新备注 ' }
    const d = adjustDiff(s, init, form, ctx)
    expect(d.errors).toEqual({})
    expect(d.body).toEqual({
      plan_id: 'p2',
      traffic: { mode: 'limit', limit_bytes: 30 * GiB },
      used_bytes: 0,
      speed: { throttle_kbps: 2500 },
      devices: { limit: 0 },
      admin_note: '新备注',
    })
    expect(d.rows.map((r) => [r.label, r.before, r.after])).toEqual([
      ['套餐', '标准版', '高级版'],
      ['每期流量', '跟随套餐（100 GB）', '30.0 GB'],
      ['已用流量', '7.00 GB', '0 B'],
      ['限速', '跟随套餐（不限速）', '2.5 Mbps'],
      ['设备数', '跟随套餐（3 台）', '不限'],
      ['后台备注', '旧备注', '新备注'],
    ])
  })

  it('不合法的项进 errors、不进请求体', () => {
    const s = sub()
    const init = initialAdjustForm(s, null)
    const d = adjustDiff(s, init, { ...init, trafficMode: 'limit', trafficGiB: 'x', usedGiB: '-1', speedMode: 'limit', speedMbps: '0', devicesMode: 'limit', devices: '1001', periodEnd: '2020-01-01T00:00' }, ctx)
    expect(Object.keys(d.errors).sort()).toEqual(['device_limit', 'period_end', 'throttle_kbps', 'traffic', 'used_bytes'])
    expect(d.body).toEqual({})
  })

  it('到期：改成合法时间进请求体；过期的订阅不让改', () => {
    const s = sub()
    const init = initialAdjustForm(s, null)
    const later = new Date(NOW.getTime() + 40 * 86_400_000)
    const pad = (n: number) => String(n).padStart(2, '0')
    const local = `${later.getFullYear()}-${pad(later.getMonth() + 1)}-${pad(later.getDate())}T${pad(later.getHours())}:${pad(later.getMinutes())}`
    expect(adjustDiff(s, init, { ...init, periodEnd: local }, ctx).body.period_end).toBe(later.toISOString())
    const expired = sub({ status: 'expired', current_period_end: iso(-2) })
    const ei = initialAdjustForm(expired, null)
    expect(adjustDiff(expired, ei, { ...ei, periodEnd: local }, ctx).errors.period_end).toBeTruthy()
  })
})
