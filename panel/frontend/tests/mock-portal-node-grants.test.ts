import type { Server } from 'node:http'
import { afterAll, beforeAll, beforeEach, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { portalState } from '../dev/mock/portal/fixtures'
import { grantsOf } from '../dev/mock/portal/node-grants'
import { quoteSchema } from '../src/portal/screens/common/quote-schema'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

interface ShopItem {
  id: string
  prices: { id: string }[]
  held: boolean
  bound_subscription_id: string | null
  bind_targets: string[]
  traffic_bytes: number | null
}
interface MyGrant {
  id: string
  node_name: string
  subscription_id: string | null
  state: 'active' | 'paused' | 'ended'
  can_rebind: boolean
  bind_targets: string[]
  traffic: { limit_bytes: number; used_bytes: number; reset_at: string } | null
}

const G100 = 100 * 1024 ** 3
/** 不属于这个用户的一份（格式合法） */
const OTHER = '7d3f1c2a-5b6e-4f80-9a1b-2c3d4e5f6a7b'

// 独立节点放进一份套餐（Go subscription/service/node_grant_bind.go）：multi 场景有两份生效的按时间套餐 + 一份一次性；
// 12-02 起一次性也能放，买的授权带节点自己的每月流量（缺省 100G）
describe('mock api · portal node grants', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  let userId: string
  let n = 0
  const key = () => `key-node-${++n}`
  const call = (method: string, path: string, body?: unknown, idem = false) => mockFetch(base, auth, method, path, body, idem ? key() : undefined)
  const shop = async () => ((await (await call('GET', '/v1/me/node-shop')).json()) as { items: ShopItem[] }).items
  const mine = async () => ((await (await call('GET', '/v1/me/node-grants')).json()) as { grants: MyGrant[] }).grants

  /** 买第一个商品的第一档并付掉，放进 subscriptionId（不给就让后端定） */
  async function buy(subscriptionId?: string) {
    const [item] = await shop()
    const q = quoteSchema.parse(await (await call('POST', '/v1/me/checkout/quote', { action: 'node', node_product_id: item!.id })).json())
    const r = q.quotes[0]!
    const body = { price_id: r.price_id, as_of: q.as_of, expect: { total: r.total, balance_applied: 0, payable: r.total }, ...(subscriptionId ? { subscription_id: subscriptionId } : {}) }
    const res = await call('POST', '/v1/me/node-orders', body, true)
    expect(res.status, await res.clone().text()).toBe(201)
    const order = (await res.json()) as { order_id: string }
    const pay = await call('POST', `/v1/orders/${order.order_id}/pay`, { provider: 'epay', method: 'alipay', return_url: `${base}/#/x` })
    const intent = new URL(((await pay.json()) as { redirect_url: string }).redirect_url).searchParams.get('intent')!
    expect((await fetch(`${base}/v1/__mock/cashier/complete?intent=${intent}`, { redirect: 'manual' })).status).toBe(302)
    return order.order_id
  }

  beforeAll(async () => {
    ;({ server, base } = await serve('portal'))
    const cred = await loginAs(base, MOCK_ACCOUNTS.portal)
    userId = cred.user_id
    auth = bearer(cred.access_token)
  })
  afterAll(() => close(server))
  beforeEach(async () => {
    expect((await call('POST', '/v1/__mock/portal-scenario', { name: 'multi' })).status).toBe(200)
  })

  it('商店：生效的份都可选（一次性也算），到期晚的在前；商品带每月流量', async () => {
    const state = portalState(userId)
    const [item] = await shop()
    expect(item!.bound_subscription_id).toBeNull()
    expect(item!.traffic_bytes).toBe(G100)
    expect(item!.bind_targets).toHaveLength(3)
    expect(item!.bind_targets).toContain(state.subs[2]!.id)
    const ends = item!.bind_targets.map((id) => state.subs.find((s) => s.id === id)!.current_period_end)
    expect([...ends].sort().reverse()).toEqual(ends)
  })

  it('选第二份买：订单与授权都放在那一份；续费不看请求、沿用原来那份', async () => {
    const [item] = await shop()
    const second = item!.bind_targets[1]!
    const orderId = await buy(second)
    const detail = (await (await call('GET', `/v1/orders/${orderId}`)).json()) as { order: { subscription_id: string | null } }
    expect(detail.order.subscription_id).toBe(second)
    const [g] = await mine()
    expect(g).toMatchObject({ subscription_id: second, state: 'active', can_rebind: true, bind_targets: item!.bind_targets.filter((id) => id !== second) })
    expect(g!.traffic).toMatchObject({ limit_bytes: G100, used_bytes: 0 })
    const [held] = await shop()
    expect(held).toMatchObject({ held: true, bound_subscription_id: second })

    await buy(item!.bind_targets[0])
    const after = await mine()
    expect(after).toHaveLength(1)
    expect(after[0]!.subscription_id).toBe(second)
  })

  it('换一份放：只收列表里的；不限额的授权放的那份到期后暂停，换过去又在用', async () => {
    const state = portalState(userId)
    const [item] = await shop()
    const [first, second] = item!.bind_targets as [string, string]
    await buy(first)
    const [g] = await mine()

    const bad = await call('POST', `/v1/me/node-grants/${g!.id}/bind`, { subscription_id: OTHER })
    expect(bad.status).toBe(422)
    expect(((await bad.json()) as { error: { fields: Record<string, string> } }).error.fields.subscription_id).toContain('这一份不能放这个节点')
    expect((await call('POST', `/v1/me/node-grants/${g!.id}/bind`, { subscription_id: second, extra: 1 })).status).toBe(400)
    expect((await call('POST', `/v1/me/node-grants/${g!.id}/bind`, { subscription_id: 'nope' })).status).toBe(422)

    // 计量授权还有余量：那份到期也照常用（grant_only）
    state.subs.find((s) => s.id === first)!.status = 'expired'
    expect((await mine())[0]).toMatchObject({ state: 'active', subscription_id: first })
    // 不限额的（后台送的）流量记在那份上：那份到期就暂停
    grantsOf(state)[0]!.traffic = null
    const [paused] = await mine()
    expect(paused).toMatchObject({ state: 'paused', subscription_id: first, can_rebind: true })
    expect(paused!.bind_targets).toContain(second)

    const ok = await call('POST', `/v1/me/node-grants/${g!.id}/bind`, { subscription_id: second })
    expect(ok.status).toBe(200)
    const [moved] = ((await ok.json()) as { grants: MyGrant[] }).grants
    expect(moved).toMatchObject({ state: 'active', subscription_id: second })
    expect(moved!.bind_targets).not.toContain(second)
  })

  it('套餐流量用完不影响计量节点，节点自己用完才暂停；新买选了不合格的一份回 422', async () => {
    const state = portalState(userId)
    const [item] = await shop()
    await buy(item!.bind_targets[0])
    const sub = state.subs.find((s) => s.id === item!.bind_targets[0])!
    sub.limitBytes = 1
    expect((await mine())[0]!.state).toBe('active')
    const t = grantsOf(state)[0]!.traffic!
    t.used_bytes = t.limit_bytes
    expect((await mine())[0]!.state).toBe('paused')

    expect((await call('POST', '/v1/__mock/portal-scenario', { name: 'multi' })).status).toBe(200)
    const [fresh] = await shop()
    const q = quoteSchema.parse(await (await call('POST', '/v1/me/checkout/quote', { action: 'node', node_product_id: fresh!.id })).json())
    const r = q.quotes[0]!
    const body = { price_id: r.price_id, subscription_id: OTHER, as_of: q.as_of, expect: { total: r.total, balance_applied: 0, payable: r.total } }
    const res = await call('POST', '/v1/me/node-orders', body, true)
    expect(res.status).toBe(422)
  })
})
