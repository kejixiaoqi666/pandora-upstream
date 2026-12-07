import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { usersSchema } from '../src/admin/screens/users/schemas'
import type { UserFilterBody } from '../src/admin/screens/users/user-filter'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

// 假后端的 GET /v1/users filter：键名、取值范围、422 的 fields 键与文案照 Go 的 users_filter.go / admin_filter.go
describe('mock api · admin users filter', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  beforeAll(async () => {
    ;({ server, base } = await serve('admin'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
  })
  afterAll(() => close(server))

  const list = async (filter: UserFilterBody | string, extra = '') => {
    const raw = typeof filter === 'string' ? filter : JSON.stringify(filter)
    const res = await mockFetch(base, auth, 'GET', `/v1/users?filter=${encodeURIComponent(raw)}&limit=100${extra}`)
    return { status: res.status, body: await res.json() }
  }
  const rows = async (filter: UserFilterBody) => {
    const r = await list(filter)
    expect(r.status).toBe(200)
    return usersSchema.parse(r.body)
  }
  const fieldsOf = (body: unknown) => (body as { error: { fields: Record<string, string> } }).error.fields

  it('returns the invitation columns on every row, and no filter means everyone', async () => {
    const all = await rows({})
    expect(all.total).toBe(48)
    const root = all.users.find((u) => u.invitee_count > 0 && u.referrer === null)
    expect(root).toBeDefined()
    expect(all.users.some((u) => u.referrer?.id === root!.id)).toBe(true)
  })

  it('the old loose params are gone: only filter selects', async () => {
    const res = await mockFetch(base, auth, 'GET', '/v1/users?q=zzz-no-such&status=banned&sub_state=none&limit=100')
    expect(usersSchema.parse(await res.json()).total).toBe(48)
  })

  it('filters on email verification, domain, never-logged-in and notes', async () => {
    const all = (await rows({})).users
    const unverified = await rows({ email_verified: false })
    expect(unverified.total).toBeGreaterThan(0)
    expect(unverified.total).toBeLessThan(48)
    expect((await rows({ email_verified: true })).total + unverified.total).toBe(48)

    const domain = all[0]!.email.split('@')[1]!
    const byDomain = await rows({ email_domain: `@${domain.toUpperCase()}` })
    expect(byDomain.total).toBe(all.filter((u) => u.email.endsWith(`@${domain}`)).length)

    const never = await rows({ never_logged_in: true })
    expect(never.total).toBe(all.filter((u) => u.last_login_at === null).length)
    expect((await rows({ never_logged_in: false })).total + never.total).toBe(48)

    const noted = await rows({ has_note: true })
    expect(noted.total).toBe(3)
    expect(noted.users.every((u) => (u.admin_note ?? '').trim() !== '')).toBe(true)
    expect((await rows({ note: '对账' })).total).toBe(1)
    expect((await rows({ has_note: false })).total).toBe(45)
  })

  it('filters on referrer and invitee count', async () => {
    const all = (await rows({})).users
    const inviters = all.filter((u) => u.invitee_count >= 2)
    expect(inviters.length).toBeGreaterThanOrEqual(2)
    expect((await rows({ invitees_min: 2 })).total).toBe(inviters.length)
    expect((await rows({ invitees_min: 1000 })).total).toBe(0)

    const withRef = await rows({ has_referrer: true })
    expect(withRef.total).toBe(all.filter((u) => u.referrer !== null).length)
    expect((await rows({ has_referrer: false })).total).toBe(48 - withRef.total)

    const small = inviters.find((u) => u.invitee_count === 2)!
    const byEmail = await rows({ referrer: small.email.slice(0, 6) })
    expect(byEmail.users.length).toBeGreaterThan(0)
    expect(byEmail.users.every((u) => u.referrer !== null)).toBe(true)
    const byId = await rows({ referrer: small.id })
    expect(byId.users.map((u) => u.referrer?.id)).toEqual([small.id, small.id])
  })

  it('date ranges are half-open: from inclusive, to exclusive', async () => {
    const all = (await rows({})).users
    const times = all.map((u) => u.created_at).sort()
    const mid = times[Math.floor(times.length / 2)]!
    const from = await rows({ created_from: mid })
    expect(from.total).toBe(times.filter((t) => t >= mid).length)
    const to = await rows({ created_to: mid })
    expect(to.total).toBe(times.filter((t) => t < mid).length)
    expect(from.total + to.total).toBe(48)

    const login = all.filter((u) => u.last_login_at !== null).map((u) => u.last_login_at!).sort()
    const cut = login[Math.floor(login.length / 2)]!
    expect((await rows({ last_login_from: cut })).total).toBe(login.filter((t) => t >= cut).length)
    // 没登录过的用户不满足任何登录时间区间
    expect((await rows({ last_login_to: '2999-01-01T00:00:00Z' })).total).toBe(login.length)
  })

  it('combines conditions as an intersection with the toolbar fields', async () => {
    const r = await rows({ status: ['active'], email_verified: true, has_referrer: true })
    expect(r.users.every((u) => u.status === 'active' && u.referrer !== null)).toBe(true)
  })

  it('rejects malformed filters with the Go wording and field keys', async () => {
    for (const bad of ['{', '[]', '{"nope":1}', '{"invitees_min":"3"}', '{"email_verified":"yes"}', '{"q":"a"} {"q":"b"}']) {
      const r = await list(bad)
      expect(r.status, bad).toBe(422)
      expect(fieldsOf(r.body), bad).toEqual({ filter: '筛选条件格式不正确' })
    }
    const t = await list({ created_from: 'yesterday', last_login_to: '2026-11-01', group_id: 'bogus' })
    expect(t.status).toBe(422)
    // 格式类的错一次全标出来（Go 的 toFilter 同样不在第一个错处停）
    expect(fieldsOf(t.body)).toEqual({ group_id: '用户组必须是 uuid 或 none', created_from: '时间格式不正确', last_login_to: '时间格式不正确' })
  })

  it('rejects contradictory and out-of-range values', async () => {
    const T = '2026-05-01T00:00:00Z'
    const cases: Array<[UserFilterBody, string]> = [
      [{ created_from: T, created_to: T }, 'created_to'],
      [{ last_login_from: '2026-06-01T00:00:00Z', last_login_to: T }, 'last_login_to'],
      [{ never_logged_in: true, last_login_from: T }, 'never_logged_in'],
      [{ has_referrer: false, referrer: 'x' }, 'referrer'],
      [{ has_note: false, note: 'x' }, 'note'],
      [{ email_domain: 'a b.com' }, 'email_domain'],
      [{ invitees_min: -1 }, 'invitees_min'],
      [{ invitees_min: 1_000_001 }, 'invitees_min'],
      [{ q: '长'.repeat(201) }, 'q'],
      [{ status: ['bogus'] }, 'status'],
      [{ sub_state: 'x' as 'none' }, 'sub_state'],
    ]
    for (const [filter, field] of cases) {
      const r = await list(filter)
      expect(r.status, field).toBe(422)
      expect(Object.keys(fieldsOf(r.body)), field).toEqual([field])
    }
  })
})
