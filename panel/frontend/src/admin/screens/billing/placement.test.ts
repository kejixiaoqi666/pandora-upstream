import { describe, expect, it } from 'vitest'
import { badgeLabel, choiceOf, placementResult, placementTitle, previewFailure, priceNote, selectedKey, stateLine, submitGate, subjectOf, unavailableLine } from './placement'
import { manualPreviewSchema, type Placement } from './schemas'

const sub = (over: Partial<Placement>): Placement => ({
  key: 'renew:s1',
  kind: 'renew',
  subscription_id: 's1',
  plan_id: 'p1',
  plan_name: '标准版',
  state: 'live',
  period_end: '2026-10-30T12:00:00Z',
  new_period_end: '2026-11-30T12:00:00Z',
  due: 3000,
  below_minimum: false,
  ...over,
})
const NEW: Placement = { key: 'new', kind: 'new', new_period_end: '2026-11-07T12:00:00Z', due: 3000, below_minimum: false }

describe('落点选项的称呼与结果', () => {
  it('有备注名写「备注名」套餐名，没有只写套餐名', () => {
    expect(subjectOf({ plan_name: '标准版' })).toBe('标准版')
    expect(subjectOf({ plan_name: '标准版', label: '妈妈的 iPad' })).toBe('「妈妈的 iPad」标准版')
    expect(subjectOf({})).toBe('订阅')
  })

  it('续一期：写清这一份的状态与到期日变化，链接不变', () => {
    const p = sub({})
    expect(placementTitle(p, '标准版')).toBe('续一期：标准版')
    expect(placementResult(p, 'pending')).toBe('生效中，2026-10-30 到期；到期 2026-10-30 → 2026-11-30；订阅链接不变')
    expect(stateLine({ state: 'live' })).toBe('生效中，长期有效')
  })

  it('过期 30 天内的同款：恢复并续一期，从现在起算', () => {
    const p = sub({ state: 'revivable' })
    expect(placementTitle(p, '标准版')).toBe('恢复并续一期：标准版')
    expect(placementResult(p, 'grant')).toContain('已过期（2026-10-30 到期），还在 30 天续费窗口内')
    expect(placementResult(p, 'grant')).toContain('从现在起算，到期 2026-11-30')
  })

  it('叠加：总流量加上、到期变化或永久', () => {
    const p = sub({ key: 'stack:s1', kind: 'stack' })
    expect(placementTitle(p, '标准版')).toBe('叠加到标准版')
    expect(placementResult(p, 'pending')).toBe('生效中，2026-10-30 到期；总流量加上这次的量；到期 2026-10-30 → 2026-11-30；订阅链接不变')
    const noEnd = sub({ key: 'stack:s1', kind: 'stack', period_end: undefined, new_period_end: undefined })
    expect(placementResult(noEnd, 'grant')).toBe('生效中，长期有效；总流量加上这次的量；订阅链接不变')
    const onlyNew = sub({ key: 'stack:s1', kind: 'stack', period_end: undefined, new_period_end: '2027-01-01T12:00:00Z' })
    expect(placementResult(onlyNew, 'grant')).toContain('到期 2027-01-01')
  })

  it('换套餐：写明剩余价值的去向，赠送全额退回、别的先抵新价', () => {
    const p = sub({ key: 'change:s1', kind: 'change', plan_name: '基础版', label: '妈妈的 iPad', credit: 1200 })
    expect(placementTitle(p, '进阶版')).toBe('换掉「妈妈的 iPad」基础版，改成进阶版')
    expect(placementResult(p, 'grant')).toContain('没用完的 ¥12.00 全额退到用户余额')
    expect(placementResult(p, 'offline')).toContain('没用完的 ¥12.00 先抵新价，抵不完的退到用户余额')
    expect(placementResult(p, 'grant')).toContain('换后从现在起算，到期 2026-11-30')
    expect(placementResult(p, 'grant')).toContain('订阅链接不变')
    expect(placementResult({ ...p, credit: undefined }, 'pending')).toContain('原套餐没有可抵的剩余价值')
    expect(placementResult(p, 'grant')).not.toContain('赠送的')
    expect(placementResult({ ...p, gift_days_lost: 7 }, 'grant')).toContain('；赠送的 7 天不保留；')
  })

  it('恢复并改成：目标是过期那份', () => {
    const p = sub({ key: 'change:s1', kind: 'change', expired: true, state: 'revivable', plan_name: '基础版' })
    expect(placementTitle(p, '进阶版')).toBe('恢复基础版并改成进阶版')
  })

  it('新开一份：会生成新链接，现有订阅都不动', () => {
    expect(placementTitle(NEW, '进阶版')).toBe('新开一份进阶版')
    expect(placementResult(NEW, 'grant')).toBe('会生成新的订阅链接，用户现有的订阅都不动；到期 2026-11-07')
  })

  it('不可用原因', () => {
    expect(unavailableLine({})).toBeNull()
    expect(unavailableLine({ unavailable_reason: '已有未完结的变更单' })).toBe('开不了：已有未完结的变更单')
  })

  it('徽标与 target', () => {
    expect(badgeLabel('same_plan')).toBe('同款')
    expect(badgeLabel(undefined)).toBeNull()
    expect(choiceOf(sub({}))).toEqual({ kind: 'renew', subscription_id: 's1' })
    expect(choiceOf(NEW)).toEqual({ kind: 'new' })
    expect(choiceOf(sub({ key: 'stack:s1', kind: 'stack' }))).toEqual({ kind: 'stack', subscription_id: 's1' })
  })

  it('价目说明：换套餐有剩余价值时不替服务端算应付', () => {
    expect(priceNote(4500, undefined)).toBe('应付 ¥45.00')
    expect(priceNote(4500, { kind: 'renew' })).toBe('应付 ¥45.00')
    expect(priceNote(4500, { kind: 'change', credit: 0 })).toBe('应付 ¥45.00')
    expect(priceNote(4500, { kind: 'change', credit: 1200 })).toContain('先抵扣原套餐的剩余价值')
  })
})

describe('默认值与提交按钮', () => {
  const two = manualPreviewSchema.parse({ options: [sub({}), NEW], default_key: 'renew:s1', min_payment: 100 })
  const noDefault = manualPreviewSchema.parse({ options: [NEW, sub({ key: 'change:s1', kind: 'change' })], default_key: '', min_payment: 100 })

  it('按服务端默认预选；点过且仍在列表里的用点的', () => {
    expect(selectedKey(two, '')).toBe('renew:s1')
    expect(selectedKey(two, 'new')).toBe('new')
    expect(selectedKey(two, 'change:gone')).toBe('renew:s1')
  })

  it('没有默认值时不预选，只有点了才有', () => {
    expect(selectedKey(noDefault, '')).toBe('')
    expect(selectedKey(noDefault, 'new')).toBe('new')
  })

  it('服务端给的默认键不在列表里当作没有默认', () => {
    expect(selectedKey({ options: [NEW, sub({})], default_key: 'renew:other' }, '')).toBe('')
  })

  it('只有一个选项时不让选，直接用它；不可用则空', () => {
    expect(selectedKey({ options: [NEW], default_key: '' }, '')).toBe('new')
    const blocked = { key: 'stack:s1', kind: 'stack' as const, unavailable_reason: '不能叠', due: 0, below_minimum: false }
    expect(selectedKey({ options: [blocked], default_key: '' }, '')).toBe('')
  })

  it('默认项不可用时不预选', () => {
    const opts = manualPreviewSchema.parse({
      options: [sub({ unavailable_reason: '开不了' }), NEW],
      default_key: 'renew:s1',
      min_payment: 100,
    })
    expect(selectedKey(opts, '')).toBe('')
  })

  it('还没取回来时没有选择', () => {
    expect(selectedKey(undefined, 'new')).toBe('')
  })

  it('提交按钮：没默认值灰着写「先选落点」，选了才能点', () => {
    const base = { hasInputs: true, loading: false, failed: false }
    expect(submitGate({ ...base, selected: '' })).toEqual({ ok: false, label: '先选落点' })
    expect(submitGate({ ...base, selected: 'new' })).toEqual({ ok: true })
    expect(submitGate({ ...base, loading: true, selected: '' })).toEqual({ ok: false, label: '读取落点中…' })
    expect(submitGate({ ...base, failed: true, selected: '' })).toEqual({ ok: false, label: '落点读取失败' })
    expect(submitGate({ hasInputs: false, loading: false, failed: false, selected: '' })).toEqual({ ok: true })
    expect(submitGate({ ...base, failed: true, failedLabel: '先换一个价格', selected: '' })).toEqual({ ok: false, label: '先换一个价格' })
    expect(submitGate({ ...base, selected: 'new', blocked: '低于最低付款额' })).toEqual({ ok: false, label: '低于最低付款额' })
    expect(submitGate({ ...base, selected: '', blocked: '低于最低付款额' })).toEqual({ ok: false, label: '先选落点' })
    expect(submitGate({ ...base, selected: 'new', blocked: null })).toEqual({ ok: true })
    expect(submitGate({ ...base, selected: '', unavailable: '已有未完结单' })).toEqual({ ok: false, label: '这单开不了' })
  })

  it('preview 的 422 落到对应的表单项上（F9）', () => {
    expect(previewFailure(null)).toEqual({ fields: {}, entryRejected: null, general: null })
    expect(previewFailure({ status: 422, fields: { price_id: '价格档标识不正确' }, message: '请求参数校验未通过' })).toEqual({ fields: { price_id: '价格档标识不正确' }, entryRejected: null, general: null })
    expect(previewFailure({ status: 422, fields: { entry_subscription_id: '订阅标识不正确' }, message: '请求参数校验未通过' })).toEqual({ fields: {}, entryRejected: '订阅标识不正确', general: null })
    expect(previewFailure({ status: 422, fields: { price_id: 'a', entry_subscription_id: 'b' }, message: 'x' })).toEqual({ fields: { price_id: 'a' }, entryRejected: 'b', general: null })
    expect(previewFailure({ status: 0, fields: {}, message: '网络不通' })).toEqual({ fields: {}, entryRejected: null, general: '网络不通' })
    expect(previewFailure({ status: 404, fields: {}, message: '不存在' }).general).toBe('不存在')
    expect(previewFailure({ status: 502, fields: {}, message: '上游错误', requestId: '0123456789abcdef0123456789abcdef' }).general).toBe('上游错误（排障编号 89abcdef）')
  })
})

describe('preview 的 schema', () => {
  it('omitempty 的键缺席、default_key 缺席都按空处理', () => {
    const r = manualPreviewSchema.parse({ options: [{ key: 'new', kind: 'new', due: 0, below_minimum: false }], min_payment: 0 })
    expect(r.default_key).toBe('')
    expect(r.options[0]!.new_period_end).toBeUndefined()
  })

  it('应付、是否低于最低额与站点最低额无 omitempty（billing.ManualPlacement / ManualOrderPreview），缺席判为不符', () => {
    expect(manualPreviewSchema.safeParse({ options: [{ key: 'new', kind: 'new' }], min_payment: 0 }).success).toBe(false)
    expect(manualPreviewSchema.safeParse({ options: [{ key: 'new', kind: 'new', due: 2500, below_minimum: true }] }).success).toBe(false)
  })

  it('后台开单只会有 renew / stack / change / new，别的判为不符', () => {
    expect(manualPreviewSchema.safeParse({ options: [{ key: 'reset_traffic:s1', kind: 'reset_traffic', due: 0, below_minimum: false }], default_key: '', min_payment: 0 }).success).toBe(false)
    expect(manualPreviewSchema.safeParse({ options: [{ key: 'stack:s1', kind: 'stack', due: 0, below_minimum: false }], default_key: '', min_payment: 0 }).success).toBe(true)
    expect(manualPreviewSchema.safeParse({ options: [{ key: 'new', kind: 'new', badge: 'cheapest', due: 0, below_minimum: false }], default_key: '', min_payment: 0 }).success).toBe(false)
  })
})
