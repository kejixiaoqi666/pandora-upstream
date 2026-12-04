import { describe, expect, it } from 'vitest'
import { href } from '../../../core/router'
import { makeNaming } from '../common/purchase'
import { BASIC, GIB, ONCE, STD, sub } from '../common/testing'
import { listable } from '../common/catalog'
import { planCardView, renewOrder } from './labels'

const NOW = new Date('2026-10-07T12:00:00Z')
const one = sub({ current_period_end: '2026-10-19T12:00:00Z', renew_until: '2026-11-19T12:00:00Z' })
const onceHeld = sub({ plan_id: 'once', plan_name: '流量版', plan_kind: 'one_time', renewable: false, stackable: true })

describe('选购页套餐卡', () => {
  it('没有份：?new=，小字今天起到', () => {
    const v = planCardView(STD, [], makeNaming([], undefined), NOW)
    expect(v).toMatchObject({ label: '买这个', cta: `买${STD.name}`, href: href('/checkout', { new: 'std' }), primary: true, tag: { text: '推荐', tone: 'brand' } })
    expect(v.note).toMatch(/^今天起到 11月\d+日$/)
  })

  it('持有同款订阅可续：续费 + ?plan=', () => {
    const v = planCardView(STD, [one], makeNaming([one], undefined), NOW)
    expect(v).toMatchObject({
      label: '续费',
      cta: `续费${STD.name}`,
      href: href('/checkout', { plan: 'std' }),
      primary: true,
      current: true,
      tag: { text: '你在用', tone: 'ok' },
      note: '下一步选：续在原来那份上，或另开一份',
    })
  })

  it('持有同款一次性可叠加：再买一份', () => {
    const v = planCardView(ONCE, [onceHeld], makeNaming([onceHeld], undefined), NOW)
    expect(v).toMatchObject({
      label: '再买一份',
      cta: '再买一份',
      href: href('/checkout', { plan: 'once' }),
      note: '下一步选：叠加到原来那份，或另开一份',
    })
  })

  it('持有同款但不能续：买这个 + 原来那份不能续', () => {
    const dead = sub({ renewable: false, renew_until: null })
    const v = planCardView(STD, [dead], makeNaming([dead], undefined), NOW)
    expect(v).toMatchObject({
      label: '买这个',
      href: href('/checkout', { plan: 'std' }),
      note: '原来那份不能续，会另开一份',
      current: true,
    })
  })

  it('套餐名太长：按钮只写动词，完整读法给 aria-label', () => {
    const long = '企业专线套餐（不可叠加流量）'
    const v = planCardView({ ...STD, id: 'pro', name: long }, [one], makeNaming([one], undefined), NOW)
    expect(v).toMatchObject({ label: '买这个', cta: '购买', ctaAria: `买${long}` })
  })

  it('没持有的套餐：买这个 + ?plan= + 另开或换掉', () => {
    const v = planCardView({ ...STD, id: 'pro', name: '进阶版' }, [one], makeNaming([one], undefined), NOW)
    expect(v).toMatchObject({
      label: '买这个',
      cta: '买进阶版',
      href: href('/checkout', { plan: 'pro' }),
      note: '下一步选：另开一份，或换掉现在的一份',
      current: false,
    })
  })

  it('推荐 tag（没有在用同款时）', () => {
    expect(planCardView(STD, [one], makeNaming([one], undefined), NOW).tag).toEqual({ text: '你在用', tone: 'ok' })
    expect(planCardView(STD, [], makeNaming([], undefined), NOW).tag).toEqual({ text: '推荐', tone: 'brand' })
  })

  describe('planCardView 你在用的用量', () => {
    const naming = makeNaming([], undefined)

    it('持有标准版时 shown 用 usage、nextUsage 写下期变化', () => {
      const s = sub({
        plan_id: 'std',
        usage: { traffic_bytes: 50 * GIB, device_limit: 2, throttle_kbps: null },
        next_usage: { traffic_bytes: 100 * GIB, device_limit: 3, throttle_kbps: null },
      })
      const v = planCardView(STD, [s], naming)
      expect(v.shown.traffic_bytes).toBe(50 * GIB)
      expect(v.shown.max_devices).toBe(2)
      expect(v.nextUsage).toBe('下期起每期 100G，3 台设备同时用')

      const other = planCardView(BASIC, [s], naming)
      expect(other.shown).toBe(BASIC)
      expect(other.nextUsage).toBeNull()
    })

    it('next_usage 为 null 时不写下期、shown 仍用 usage', () => {
      const s = sub({
        plan_id: 'std',
        usage: { traffic_bytes: 50 * GIB, device_limit: 2, throttle_kbps: null },
        next_usage: null,
      })
      const v = planCardView(STD, [s], naming)
      expect(v.nextUsage).toBeNull()
      expect(v.shown.traffic_bytes).toBe(50 * GIB)
    })
  })

  it('同款可续的次序与服务端一致', () => {
    const late = sub({ id: 'late', current_period_end: '2026-12-01T00:00:00Z' })
    const early = sub({ id: 'early', current_period_end: '2026-10-10T00:00:00Z' })
    const gone = sub({ id: 'gone', status: 'expired', current_period_end: '2026-10-01T00:00:00Z' })
    expect(renewOrder([gone, late, early]).map((s) => s.id)).toEqual(['early', 'late', 'gone'])
  })
})

describe('选购页列哪些套餐（listable）', () => {
  const held = new Set(['std'])
  it('接新购的都列', () => expect(listable({ ...STD, id: 'x' }, held)).toBe(true))
  it('关了新购、名下没有：不列', () => expect(listable({ ...STD, id: 'x', allow_new_purchase: false }, held)).toBe(false))
  it('关了新购、名下有且能续：列（只剩续）', () => expect(listable({ ...STD, allow_new_purchase: false }, held)).toBe(true))
  it('关了新购也关了续：名下有也不列', () => expect(listable({ ...STD, allow_new_purchase: false, allow_renewal: false }, held)).toBe(false))
})
