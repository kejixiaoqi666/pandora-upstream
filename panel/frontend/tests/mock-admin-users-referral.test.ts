import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { userStore } from '../dev/mock/admin/users'
import { commissionOf } from '../dev/mock/admin/users-referral'
import { inviteesSchema, userCommissionSchema } from '../src/admin/screens/users/schemas'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

// 假后端的 GET /v1/users/:id/invitees 与 /commission：形状照 Go 的 admInviteesResponse / myCommissionResponse
describe('mock api · admin user referral', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  beforeAll(async () => {
    ;({ server, base } = await serve('admin'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
  })
  afterAll(() => close(server))

  const get = async (path: string) => {
    const res = await mockFetch(base, auth, 'GET', path)
    return { status: res.status, body: await res.json() }
  }
  const boss = userStore[0]!
  const kids = userStore.filter((u) => u.referrer === boss.id)

  it('下线名单是 referrer 指向他的人，新的在前，翻页总数不变', async () => {
    expect(kids.length).toBeGreaterThan(3)
    const r = await get(`/v1/users/${boss.id}/invitees?limit=3&offset=0`)
    expect(r.status).toBe(200)
    const page = inviteesSchema.parse(r.body)
    expect(page.total).toBe(kids.length)
    expect(page.invitees).toHaveLength(3)
    const times = page.invitees.map((i) => Date.parse(i.bound_at))
    expect(times).toEqual([...times].sort((a, b) => b - a))
    const next = inviteesSchema.parse((await get(`/v1/users/${boss.id}/invitees?limit=3&offset=3`)).body)
    expect(next.total).toBe(kids.length)
    expect(next.invitees.map((i) => i.id)).not.toContain(page.invitees[0]!.id)
    expect(inviteesSchema.parse((await get(`/v1/users/${boss.id}/invitees?offset=9999`)).body).invitees).toEqual([])
    // 没邀请过人的用户是空名单
    const lonely = userStore.find((u) => !userStore.some((x) => x.referrer === u.id))!
    expect(inviteesSchema.parse((await get(`/v1/users/${lonely.id}/invitees`)).body)).toEqual({ invitees: [], total: 0 })
  })

  it('坏参数照 Go：坏 id 404，坏分页 422', async () => {
    expect((await get('/v1/users/not-a-uuid/invitees')).status).toBe(404)
    expect((await get('/v1/users/not-a-uuid/commission')).status).toBe(404)
    const bad = await get(`/v1/users/${boss.id}/invitees?limit=abc`)
    expect(bad.status).toBe(422)
    expect(bad.body.error.fields.limit).toBeTruthy()
  })

  it('佣金汇总与明细、提现自洽：累计 = 冻结中 + 可提现 + 已提现，来源打码', async () => {
    const r = await get(`/v1/users/${boss.id}/commission`)
    expect(r.status).toBe(200)
    const c = userCommissionSchema.parse(r.body)
    expect(c.summary.invitees).toBe(kids.length)
    expect(c.entries.length).toBeGreaterThan(0)
    expect(c.summary.orders).toBe(c.entries.length)
    expect(c.summary.total_earned).toBe(c.entries.reduce((n, e) => n + e.amount, 0))
    expect(c.summary.total_earned).toBe(c.summary.pending + c.summary.available + c.summary.settled)
    expect(c.entries.every((e) => /^.{2}\*\*\*@/.test(e.from))).toBe(true)
    expect(c.entries.every((e) => e.amount === Math.floor((e.base * c.summary.rate_percent) / 100))).toBe(true)
    const times = c.entries.map((e) => Date.parse(e.created_at))
    expect(times).toEqual([...times].sort((a, b) => b - a))
    expect(c.withdrawals.reduce((n, w) => n + w.amount, 0)).toBe(c.summary.settled)
  })

  it('佣金向零截断到分，除不尽的不进位', () => {
    expect(commissionOf(1999)).toBe(199)
    expect(commissionOf(9)).toBe(0)
    expect(commissionOf(2000)).toBe(200)
  })

  it('没有下线的用户佣金全是 0', async () => {
    const lonely = userStore.find((u) => !userStore.some((x) => x.referrer === u.id))!
    const c = userCommissionSchema.parse((await get(`/v1/users/${lonely.id}/commission`)).body)
    expect(c.entries).toEqual([])
    expect(c.summary).toMatchObject({ invitees: 0, total_earned: 0, available: 0, pending: 0, settled: 0 })
  })
})
