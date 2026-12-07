import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { PLAN_IDS, userStore } from '../dev/mock/admin/users'
import { userDetailSchema, usersSchema } from '../src/admin/screens/users/schemas'
import type { UserFilterBody } from '../src/admin/screens/users/user-filter'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

// 假后端的 GET /v1/users：订阅与余额类条件、排序。键名、边界与 422 文案照 Go 的 admin_filter.go / admin_sort.go
describe('mock api · admin users subscription filters and sort', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  beforeAll(async () => {
    ;({ server, base } = await serve('admin'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
  })
  afterAll(() => close(server))

  const get = async (filter: UserFilterBody | string, query = '') => {
    const raw = typeof filter === 'string' ? filter : JSON.stringify(filter)
    const res = await mockFetch(base, auth, 'GET', `/v1/users?filter=${encodeURIComponent(raw)}&limit=100${query}`)
    return { status: res.status, body: await res.json() }
  }
  const rows = async (filter: UserFilterBody, query = '') => {
    const r = await get(filter, query)
    expect(r.status).toBe(200)
    return usersSchema.parse(r.body)
  }
  const fieldsOf = (body: unknown) => (body as { error: { fields: Record<string, string> } }).error.fields
  const planOfSub = new Map(userStore.flatMap((u) => u.subs.map((s) => [s.id, s.plan_id] as const)))

  it('filters on the current subscription plan', async () => {
    const all = (await rows({})).users
    const want = all.filter((u) => u.current_subscription && planOfSub.get(u.current_subscription.id) === PLAN_IDS[0]).map((u) => u.id)
    expect(want.length).toBeGreaterThan(0)
    expect(want.length).toBeLessThan(all.length)
    const got = await rows({ plan_id: PLAN_IDS[0]!.toUpperCase() })
    expect(got.users.map((u) => u.id).sort()).toEqual(want.sort())
    expect((await rows({ plan_id: '00000000-0000-4000-8000-000000000000' })).total).toBe(0)
  })

  it('filters on the end of the current subscription, [from, to)', async () => {
    const all = (await rows({})).users
    const ends = all.flatMap((u) => (u.current_subscription?.current_period_end ? [Date.parse(u.current_subscription.current_period_end)] : [])).sort((a, b) => a - b)
    const mid = ends[Math.floor(ends.length / 2)]!
    const from = new Date(mid).toISOString()
    expect((await rows({ expire_from: from })).total).toBe(ends.filter((t) => t >= mid).length)
    expect((await rows({ expire_to: from })).total).toBe(ends.filter((t) => t < mid).length)
    // 右端不含：区间正好止于某人的到期时刻时，他不在里面
    const lo = new Date(ends[0]! - 1000).toISOString()
    expect((await rows({ expire_from: lo, expire_to: new Date(ends[0]!).toISOString() })).total).toBe(0)
    // 没有订阅的人不满足任何到期区间
    expect((await rows({ expire_to: '2999-01-01T00:00:00Z' })).total).toBe(ends.length)
  })

  it('filters on having received the signup trial', async () => {
    const trial = userStore.filter((u) => u.subs.some((s) => s.trial)).map((u) => u.id)
    expect(trial.length).toBeGreaterThan(0)
    expect((await rows({ trial: true })).users.map((u) => u.id).sort()).toEqual(trial.sort())
    expect((await rows({ trial: false })).total).toBe(userStore.length - trial.length)
  })

  it('filters on balance in cents, closed interval', async () => {
    const all = (await rows({})).users
    const bal = all.map((u) => u.balance)
    const mid = [...bal].sort((a, b) => a - b)[Math.floor(bal.length / 2)]!
    expect((await rows({ balance_min: mid })).total).toBe(bal.filter((b) => b >= mid).length)
    expect((await rows({ balance_max: mid })).total).toBe(bal.filter((b) => b <= mid).length)
    expect((await rows({ balance_min: mid, balance_max: mid })).total).toBe(bal.filter((b) => b === mid).length)
    // 余额恰为 0 是有意义的条件
    expect((await rows({ balance_max: 0 })).total).toBe(bal.filter((b) => b === 0).length)
    expect((await rows({ balance_min: 1_000_000_000 })).total).toBe(0)
  })

  it('filters on the current subscription traffic: used bytes, closed interval; no subscription never matches', async () => {
    const all = (await rows({})).users
    const withSub = all.filter((u) => u.current_subscription !== null)
    expect(withSub.length).toBeGreaterThan(0)
    expect(withSub.length).toBeLessThan(all.length)
    const used = withSub.map((u) => u.current_subscription!.traffic.consumed).sort((a, b) => a - b)
    const mid = used[Math.floor(used.length / 2)]!
    expect(mid).toBeGreaterThan(0)
    expect((await rows({ traffic_used_min: mid })).total).toBe(used.filter((n) => n >= mid).length)
    expect((await rows({ traffic_used_max: mid })).total).toBe(used.filter((n) => n <= mid).length)
    expect((await rows({ traffic_used_min: mid, traffic_used_max: mid })).total).toBe(used.filter((n) => n === mid).length)
    // 上限 0 是有意义的条件：只要没用过流量的订阅用户，没有订阅的人不在里面
    expect((await rows({ traffic_used_max: 0 })).total).toBe(used.filter((n) => n === 0).length)
    expect((await rows({ traffic_used_min: 2 ** 50 })).total).toBe(0)
  })

  it('filters on the used share of the traffic limit; unlimited never matches', async () => {
    const all = (await rows({})).users
    const share = (u: (typeof all)[number], pct: number) => {
      const t = u.current_subscription?.traffic
      return t !== undefined && t.limit !== null && t.consumed * 100 >= t.limit * pct
    }
    for (const pct of [1, 50, 90, 100]) {
      const want = all.filter((u) => share(u, pct)).map((u) => u.id).sort()
      expect((await rows({ traffic_pct_min: pct })).users.map((u) => u.id).sort(), String(pct)).toEqual(want)
    }
    // 恰好 50% 的边界：含边界；51% 就不含了（把一份当前订阅的已用量改成上限的一半，测完还原）
    const target = all.find((u) => u.current_subscription?.traffic.limit && u.current_subscription.traffic.limit % 2 === 0)!
    const sub = userStore.flatMap((u) => u.subs).find((x) => x.id === target.current_subscription!.id)!
    const saved = sub.traffic_used
    sub.traffic_used = sub.traffic_limit! / 2
    try {
      expect((await rows({ traffic_pct_min: 50 })).users.map((u) => u.id)).toContain(target.id)
      expect((await rows({ traffic_pct_min: 51 })).users.map((u) => u.id)).not.toContain(target.id)
    } finally {
      sub.traffic_used = saved
    }
    // 种子里没有不限量的订阅，「不限量不满足」由 Go 的真库用例守；这里核对命中的都有上限
    expect((await rows({ traffic_pct_min: 1 })).users.every((u) => u.current_subscription?.traffic.limit != null)).toBe(true)
  })

  it('filters on lifetime payments in cents, closed interval, no orders counts as 0', async () => {
    const all = (await rows({})).users
    const paid = new Map<string, number>()
    for (const u of all) {
      const d = userDetailSchema.parse(await (await mockFetch(base, auth, 'GET', `/v1/users/${u.id}`)).json())
      paid.set(u.id, d.stats.paid_total)
    }
    const vals = [...paid.values()].sort((a, b) => a - b)
    const mid = vals[Math.floor(vals.length / 2)]!
    expect(mid).toBeGreaterThan(0)
    const ids = async (f: UserFilterBody) => (await rows(f)).users.map((u) => u.id).sort()
    const want = (pred: (n: number) => boolean) => all.filter((u) => pred(paid.get(u.id)!)).map((u) => u.id).sort()
    expect(await ids({ paid_min: mid })).toEqual(want((n) => n >= mid))
    expect(await ids({ paid_max: mid })).toEqual(want((n) => n <= mid))
    expect(await ids({ paid_min: mid, paid_max: mid })).toEqual(want((n) => n === mid))
    expect(await ids({ paid_max: 0 })).toEqual(want((n) => n === 0))
    expect(want((n) => n === 0).length).toBeGreaterThan(0)
    expect(await ids({ paid_min: 1_000_000_000 })).toEqual([])
  })

  it('combines subscription, money and identity conditions as an intersection', async () => {
    const all = (await rows({})).users
    const r = await rows({ plan_id: PLAN_IDS[0], balance_min: 1000, email_verified: true })
    const want = all.filter((u) => u.current_subscription && planOfSub.get(u.current_subscription.id) === PLAN_IDS[0] && u.balance >= 1000)
    expect(r.users.every((u) => u.balance >= 1000)).toBe(true)
    expect(r.total).toBeLessThanOrEqual(want.length)
  })

  it('rejects bad values with the Go field keys', async () => {
    const t = '2026-05-01T00:00:00Z'
    const cases: [UserFilterBody | string, string][] = [
      [{ expire_from: t, expire_to: t }, 'expire_to'],
      [{ sub_state: 'none', plan_id: PLAN_IDS[0] }, 'sub_state'],
      [{ sub_state: 'none', expire_to: t }, 'sub_state'],
      [{ balance_min: -1 }, 'balance_min'],
      [{ balance_max: -1 }, 'balance_max'],
      [{ balance_min: 100, balance_max: 99 }, 'balance_max'],
      [{ traffic_used_min: -1 }, 'traffic_used_min'],
      [{ traffic_used_max: -1 }, 'traffic_used_max'],
      [{ traffic_used_min: 2 ** 50 + 1 }, 'traffic_used_min'],
      [{ traffic_used_min: 10, traffic_used_max: 9 }, 'traffic_used_max'],
      [{ traffic_pct_min: 0 }, 'traffic_pct_min'],
      [{ traffic_pct_min: 1001 }, 'traffic_pct_min'],
      [{ paid_min: -1 }, 'paid_min'],
      [{ paid_max: -1 }, 'paid_max'],
      [{ paid_min: 100, paid_max: 99 }, 'paid_max'],
      ['{"traffic_pct_min":1.5}', 'filter'],
      ['{"paid_min":"5"}', 'filter'],
      [{ plan_id: 'bogus' }, 'plan_id'],
      [{ expire_from: 'tomorrow' }, 'expire_from'],
      ['{"balance_min":"5"}', 'filter'],
      ['{"balance_max":1.5}', 'filter'],
      ['{"trial":"yes"}', 'filter'],
    ]
    for (const [filter, field] of cases) {
      const r = await get(filter)
      expect(r.status, JSON.stringify(filter)).toBe(422)
      expect(fieldsOf(r.body)[field], JSON.stringify(filter)).toBeTruthy()
    }
  })

  describe('sort', () => {
    const created = (u: { created_at: string }) => Date.parse(u.created_at)

    it('defaults to registration time, newest first, and asc reverses it', async () => {
      const def = (await rows({})).users
      expect(def.map(created)).toEqual([...def.map(created)].sort((a, b) => b - a))
      const asc = (await rows({}, '&dir=asc')).users
      expect(asc.map((u) => u.id)).toEqual([...def].reverse().map((u) => u.id))
      const explicit = (await rows({}, '&sort=created&dir=desc')).users
      expect(explicit.map((u) => u.id)).toEqual(def.map((u) => u.id))
    })

    it('sorts by balance both ways, ties keep newest registration first', async () => {
      for (const dir of ['desc', 'asc'] as const) {
        const r = (await rows({}, `&sort=balance&dir=${dir}`)).users
        for (let i = 1; i < r.length; i++) {
          const [a, b] = [r[i - 1]!, r[i]!]
          const d = dir === 'desc' ? a.balance - b.balance : b.balance - a.balance
          expect(d).toBeGreaterThanOrEqual(0)
          if (d === 0) expect(created(a)).toBeGreaterThanOrEqual(created(b))
        }
      }
    })

    it('puts users without a value last, whichever the direction', async () => {
      for (const dir of ['desc', 'asc'] as const) {
        const login = (await rows({}, `&sort=last_login&dir=${dir}`)).users
        const firstNull = login.findIndex((u) => u.last_login_at === null)
        expect(firstNull).toBeGreaterThan(0)
        expect(login.slice(firstNull).every((u) => u.last_login_at === null)).toBe(true)
        const times = login.slice(0, firstNull).map((u) => Date.parse(u.last_login_at!))
        expect(times).toEqual([...times].sort((a, b) => (dir === 'desc' ? b - a : a - b)))

        const expire = (await rows({}, `&sort=expire&dir=${dir}`)).users
        const noSub = expire.findIndex((u) => u.current_subscription === null)
        expect(expire.slice(noSub).every((u) => u.current_subscription === null)).toBe(true)
        const ends = expire.slice(0, noSub === -1 ? undefined : noSub).map((u) => Date.parse(u.current_subscription!.current_period_end!))
        expect(ends).toEqual([...ends].sort((a, b) => (dir === 'desc' ? b - a : a - b)))
      }
    })

    it('sorts by invitee count', async () => {
      const r = (await rows({}, '&sort=invitees&dir=desc')).users
      const counts = r.map((u) => u.invitee_count)
      expect(counts[0]).toBeGreaterThan(0)
      expect(counts).toEqual([...counts].sort((a, b) => b - a))
    })

    it('sorts by used traffic and by lifetime payments; no subscription last, no orders count as 0', async () => {
      for (const dir of ['desc', 'asc'] as const) {
        const r = (await rows({}, `&sort=traffic&dir=${dir}`)).users
        const noSub = r.findIndex((u) => u.current_subscription === null)
        expect(noSub).toBeGreaterThan(0)
        expect(r.slice(noSub).every((u) => u.current_subscription === null)).toBe(true)
        const used = r.slice(0, noSub).map((u) => u.current_subscription!.traffic.consumed)
        expect(used).toEqual([...used].sort((a, b) => (dir === 'desc' ? b - a : a - b)))
        // 并列保持注册时间新的在前
        for (let i = 1; i < noSub; i++) if (used[i] === used[i - 1]) expect(created(r[i - 1]!)).toBeGreaterThanOrEqual(created(r[i]!))
      }
      const paidOf = async (id: string) => userDetailSchema.parse(await (await mockFetch(base, auth, 'GET', `/v1/users/${id}`)).json()).stats.paid_total
      for (const dir of ['desc', 'asc'] as const) {
        const r = (await rows({}, `&sort=paid&dir=${dir}`)).users
        const paid = await Promise.all(r.map((u) => paidOf(u.id)))
        expect(paid).toEqual([...paid].sort((a, b) => (dir === 'desc' ? b - a : a - b)))
        expect(paid.includes(0)).toBe(true) // 没订单的按 0 参与排序，不是「没有值」排最后
      }
    })

    it('pages stay consistent under a sort, and the filter still applies', async () => {
      const full = (await rows({}, '&sort=balance&dir=desc')).users.map((u) => u.id)
      const pages: string[] = []
      for (let offset = 0; offset < full.length; offset += 20) {
        const r = usersSchema.parse((await (await mockFetch(base, auth, 'GET', `/v1/users?limit=20&offset=${offset}&sort=balance&dir=desc`)).json()) as unknown)
        expect(r.total).toBe(full.length)
        pages.push(...r.users.map((u) => u.id))
      }
      expect(pages).toEqual(full)
      const filtered = await rows({ balance_min: 5000 }, '&sort=balance&dir=asc')
      expect(filtered.users.every((u) => u.balance >= 5000)).toBe(true)
      expect(filtered.users.map((u) => u.balance)).toEqual([...filtered.users.map((u) => u.balance)].sort((a, b) => a - b))
    })

    it('rejects unknown sort keys and directions', async () => {
      const bad = await get({}, '&sort=email')
      expect(bad.status).toBe(422)
      expect(fieldsOf(bad.body).sort).toBeTruthy()
      const dir = await get({}, '&dir=up')
      expect(dir.status).toBe(422)
      expect(fieldsOf(dir.body).dir).toBeTruthy()
    })
  })
})
