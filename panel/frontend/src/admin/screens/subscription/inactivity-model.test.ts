import { describe, expect, it } from 'vitest'
import { checkInactivityForm, enableConfirmText, inactivityDirty, inactivitySchema, pausedByText, pausedListSchema } from './inactivity-model'

describe('inactivity-model', () => {
  it('校验天数与门槛', () => {
    expect(checkInactivityForm({ enabled: true, days: '15', mb: '100' })).toEqual({
      ok: true,
      body: { enabled: true, days: 15, threshold_mb: 100 },
    })
    const bad = checkInactivityForm({ enabled: true, days: '6', mb: '0' })
    expect(bad.ok).toBe(false)
    if (!bad.ok) {
      expect(bad.fields.days).toBeTruthy()
      expect(bad.fields.threshold_mb).toBeTruthy()
    }
    expect(checkInactivityForm({ enabled: false, days: '1.5', mb: '100' }).ok).toBe(false)
    expect(checkInactivityForm({ enabled: false, days: '91', mb: '102401' }).ok).toBe(false)
  })

  it('改动判定', () => {
    const saved = inactivitySchema.parse({ enabled: false, days: 15, threshold_mb: 100, would_pause: 3 })
    expect(inactivityDirty({ enabled: false, days: '15', mb: '100' }, saved)).toBe(false)
    expect(inactivityDirty({ enabled: true, days: '15', mb: '100' }, saved)).toBe(true)
    expect(inactivityDirty({ enabled: false, days: ' 15 ', mb: '200' }, saved)).toBe(true)
  })

  it('来源文案与确认文案', () => {
    expect(pausedByText('system')).toBe('长期未用')
    expect(pausedByText('reseller')).toBe('分销商暂停')
    expect(pausedByText('admin')).toBe('后台暂停')
    expect(enableConfirmText(0, 15)).toContain('没有订阅会被暂停')
    expect(enableConfirmText(12, 15)).toContain('12 份')
  })

  it('列表形状', () => {
    const v = pausedListSchema.parse({
      items: [
        {
          id: 'a', user_id: 'u', user_email: 'a@example.test', plan_id: 'p', plan_name: '月付', label: null, reseller: false,
          paused_at: '2026-12-08T00:00:00Z', paused_by: 'system', current_period_end: null,
        },
      ],
      total: 1,
    })
    expect(v.items[0]?.paused_by).toBe('system')
  })
})
