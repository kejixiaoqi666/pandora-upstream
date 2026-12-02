import { describe, expect, it } from 'vitest'
import { myGrantExpiry, myGrantStatus, myGrantTraffic, nodeShopTraffic, nodeShopView, type MyNodeGrant, type NodeShopItem } from './nodeShop'
import { orderTitle } from './orders'

function item(over: Partial<NodeShopItem> = {}): NodeShopItem {
  return {
    id: 'p1',
    name: '日本专线',
    description: '',
    prices: [{ id: 'a', interval: 'month', interval_count: 1, amount: 1000 }],
    held: false,
    held_until: null,
    can_buy: true,
    can_renew: true,
    bound_subscription_id: null,
    bind_targets: ['s1'],
    traffic_bytes: 100 * 1024 ** 3,
    ...over,
  }
}

function grant(over: Partial<MyNodeGrant> = {}): MyNodeGrant {
  return {
    id: 'g1',
    node_name: '东京 01',
    subscription_id: 's1',
    state: 'active',
    source: 'order',
    expires_at: '2026-12-05T12:00:00Z',
    can_rebind: false,
    bind_targets: [],
    traffic: null,
    ...over,
  }
}

describe('独立节点自己的流量', () => {
  const t = { limit_bytes: 100 * 1024 ** 3, used_bytes: 12 * 1024 ** 3, reset_at: '2026-12-05T12:00:00Z' }
  it('带限额写已用 / 共与清零日，不限额不写', () => {
    expect(myGrantTraffic(grant({ traffic: t }))).toMatch(/^本月已用 12G \/ 共 100G，2026-12-0[56] 清零$/)
    expect(myGrantTraffic(grant())).toBeNull()
    expect(myGrantTraffic(grant({ traffic: t, state: 'ended' }))).toBeNull()
  })
  it('用完暂停：说清零日，不让换一份', () => {
    const st = myGrantStatus(grant({ state: 'paused', can_rebind: true, traffic: { ...t, used_bytes: t.limit_bytes } }))
    expect(st.label).toBe('暂停')
    expect(st.note).toMatch(/本月的流量用完了，2026-12-0[56] 清零后接着用/)
  })
  it('商品卡流量说明', () => {
    expect(nodeShopTraffic(item())).toBe('每月 100G，按购买日清零，不占套餐流量')
    expect(nodeShopTraffic(item({ traffic_bytes: null }))).toBe('流量算在放它的那份套餐里')
  })
})

describe('我的独立节点', () => {
  it('在用：绿标、写到哪天', () => {
    expect(myGrantStatus(grant())).toEqual({ label: '在用', tone: 'ok', note: null })
    expect(myGrantExpiry(grant())).toMatch(/^用到 2026-12-0[56]$/)
  })
  it('暂停：能换一份就让换，不能就让续费那一份', () => {
    expect(myGrantStatus(grant({ state: 'paused', can_rebind: true, bind_targets: ['s2'] })).note).toContain('换一份放')
    expect(myGrantStatus(grant({ state: 'paused' })).note).toContain('续上或重置')
    expect(myGrantStatus(grant({ state: 'paused', subscription_id: null })).note).toContain('还没放进')
  })
  it('已到期与长期有效', () => {
    expect(myGrantStatus(grant({ state: 'ended' })).label).toBe('已到期')
    expect(myGrantExpiry(grant({ state: 'ended' }))).toMatch(/已到期$/)
    expect(myGrantExpiry(grant({ expires_at: null }))).toBe('长期有效')
  })
})

describe('nodeShopView', () => {
  it('没买过：给购买按钮，没有订阅时写原因', () => {
    expect(nodeShopView(item(), true)).toEqual({ status: '还没买', action: { label: '购买' }, note: null })
    expect(nodeShopView(item(), false).note).toContain('套餐')
  })
  it('关了新购：不给按钮', () => {
    expect(nodeShopView(item({ can_buy: false }), true)).toEqual({ status: '暂不销售', action: null, note: null })
  })
  it('持有且有到期日：给续费按钮，写到期日', () => {
    const v = nodeShopView(item({ held: true, held_until: '2026-12-05T12:00:00Z' }), true)
    expect(v.action).toEqual({ label: '续费' })
    expect(v.status).toMatch(/^用到 2026-12-0[56]$/)
  })
  it('持有但关了续费：不给按钮', () => {
    const v = nodeShopView(item({ held: true, held_until: '2026-12-05T12:00:00Z', can_renew: false }), true)
    expect(v.action).toBeNull()
    expect(v.note).toBe('暂时不能续费')
  })
  it('长期有效（后台赠的）：不用买', () => {
    const v = nodeShopView(item({ held: true, held_until: null }), true)
    expect(v).toMatchObject({ status: '长期有效', action: null })
  })
})

describe('订单标题', () => {
  it('节点购买写商品名与周期', () => {
    const t = orderTitle({ kind: 'node', plan_name: undefined, item_name: '日本专线', interval: 'month', interval_count: 1 })
    expect(t.startsWith('节点购买 · 日本专线')).toBe(true)
  })
})
